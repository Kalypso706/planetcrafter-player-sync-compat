using System;
using System.Collections;
using System.Collections.Generic;
using System.Reflection;
using System.Reflection.Emit;
using System.Threading;
using BepInEx;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine;
using UnityObject = UnityEngine.Object;

namespace PlanetCrafterPlayerSync
{
    internal sealed class DroneDeliveryGuard : IDisposable
    {
        private const string Owner = "local.planetcrafter.playersync.drone-delivery";
        private const string ArchitectId = "davemuziek.planetcrafter.architect";
        private const string StackingId = "com.frozenshtoldts.inventorystacking";
        private static readonly Guid ArchitectModule = new Guid("cc511196-72f9-46f8-83cb-6a365d38a51a");
        private static readonly Guid StackingModule = new Guid("9d79134e-7ea7-4466-a646-8f9ebbe003d6");
        private const BindingFlags Instance = BindingFlags.Public | BindingFlags.NonPublic | BindingFlags.Instance |
            BindingFlags.DeclaredOnly;
        private const BindingFlags Static = BindingFlags.Public | BindingFlags.NonPublic | BindingFlags.Static |
            BindingFlags.DeclaredOnly;
        private static readonly MethodInfo PrefixMethod = AccessTools.DeclaredMethod(
            typeof(DroneDeliveryGuard), nameof(ContinueGrabPrefix));
        private static DroneDeliveryGuard current;

        private readonly Harmony harmony = new Harmony(Owner);
        private readonly ConfigEntry<bool> enabled;
        private readonly ManualLogSource log;
        private readonly int gameThread = Thread.CurrentThread.ManagedThreadId;
        private MoveContract contract;
        private BaseUnityPlugin architect, stacking;
        private string audit, faultDetail;
        private int armed, faulted;
        private long checks, interventions, faults, unresolved;
        private bool disposed;

        internal DroneDeliveryGuard(ConfigFile config, ManualLogSource log)
        {
            this.log = log;
            enabled = config.Bind("Collision guards", "GuardDroneDeliveryMoves", true,
                "Block an ARCHITECT move that would interrupt a verified drone delivery.");
            Volatile.Write(ref current, this);
        }

        internal bool Preference => enabled.Value;
        internal (long Checks, long Interventions, long Faults) Metrics =>
            (Interlocked.Read(ref checks), Interlocked.Read(ref interventions), Interlocked.Read(ref faults));

        internal long Unresolved => Interlocked.Read(ref unresolved);

        internal string Reconcile(bool allow)
        {
            Volatile.Write(ref armed, 0);
            if (Thread.CurrentThread.ManagedThreadId != gameThread)
            {
                Fault("The guard was reconciled outside the game thread.");
                return "hook-failed";
            }
            Audit(Volatile.Read(ref faultDetail));
            if (!allow || !Preference || disposed) return Withdraw();
            if (Volatile.Read(ref faulted) != 0) return Fail("hook-failed");
            try
            {
                // The catalog matches the exact deployed hashes against the loaded mod kit.
                var reviewedArchitect = Loaded(ArchitectId, "1.6.2", ArchitectModule);
                var reviewedStacking = Loaded(StackingId, "2.0.7", StackingModule);
                if (!reviewedArchitect || !reviewedStacking)
                    return Fail("probe-failed", "The reviewed mod pair is unavailable.");
                if (!reviewedArchitect.isActiveAndEnabled || !reviewedStacking.isActiveAndEnabled)
                    return Fail("condition-inactive");
                if (contract == null || !ReferenceEquals(architect, reviewedArchitect) ||
                    !ReferenceEquals(stacking, reviewedStacking))
                {
                    if (Withdraw() != null) return "hook-failed";
                    contract = MoveContract.Read(reviewedArchitect.GetType().Assembly);
                    if (contract == null)
                        return Fail("probe-failed", "The move or logistics method contract differs.");
                    architect = reviewedArchitect;
                    stacking = reviewedStacking;
                }
                var prior = Harmony.GetPatchInfo(contract.Continue);
                if (!Compatible(prior) || HasPatch(contract.Abort))
                    return Fail("hook-failed", "Another hook changes the move checkpoint or its cancellation.");
                if (!Registered(prior)) harmony.Patch(contract.Continue, prefix: new HarmonyMethod(PrefixMethod));
                var live = Harmony.GetPatchInfo(contract.Continue);
                if (!Registered(live) || !Compatible(live) || HasPatch(contract.Abort))
                    return Fail("hook-failed", "The installed hooks differ from the reviewed move checkpoint.");
                Volatile.Write(ref armed, 1);
                audit = null;
                return null;
            }
            catch (Exception error)
            {
                Fault(error.GetType().Name);
                return Fail("hook-failed", Volatile.Read(ref faultDetail));
            }
        }

        private static BaseUnityPlugin Loaded(string id, string version, Guid module) =>
            Chainloader.PluginInfos.TryGetValue(id, out var info) && info.Instance &&
            info.Metadata.Version.ToString() == version && info.Instance.GetType().Assembly.ManifestModule.ModuleVersionId == module
                ? info.Instance : null;

        private static bool ContinueGrabPrefix(MethodBase __originalMethod, object __instance)
        {
            var guard = Volatile.Read(ref current);
            if (guard == null || Volatile.Read(ref guard.armed) == 0 || guard.contract?.Continue != __originalMethod)
                return true;
            if (Thread.CurrentThread.ManagedThreadId != guard.gameThread)
            {
                guard.Fault("A move checkpoint ran outside the game thread.");
                return true;
            }
            try
            {
                if (!guard.Preference || !guard.architect || !guard.architect.isActiveAndEnabled ||
                    !guard.stacking || !guard.stacking.isActiveAndEnabled)
                    return true;
                return guard.CheckMove(__instance);
            }
            catch (Exception error)
            {
                guard.Fault(error.GetBaseException().GetType().Name);
                guard.NoteUnresolved("inspection-failed");
                return true;
            }
        }

        private bool CheckMove(object state)
        {
            var network = NetworkManager.Singleton;
            if (!network || !network.IsListening || network.ShutdownInProgress)
                return true;
            bool guest = CollisionPolicy.RemoteInventoryGuest(network.IsListening, network.IsClient,
                network.IsConnectedClient, network.IsServer, network.ShutdownInProgress);
            if (!network.IsServer && !guest) return true;
            var world = contract.World.GetValue(state) as WorldObject;
            var source = contract.Source.GetValue(state) as Inventory;
            if (world == null || world.GetId() <= 0)
            {
                if (source != null) NoteUnresolved("target-unknown");
                return true;
            }
            var target = new MoveTarget(world, source, contract);
            if (!target.HasInventory) return true;
            Interlocked.Increment(ref checks);
            var anchor = contract.Anchor.GetValue(state) as GameObject;
            var savedItems = contract.SavedItems.GetValue(state) as List<WorldObject>;
            object savedLogistics = contract.SavedLogistics.GetValue(state);
            bool demand = savedLogistics != null &&
                (contract.DemandGroups.GetValue(savedLogistics) as HashSet<Group>)?.Count > 0;
            bool supply = savedLogistics != null &&
                (contract.SupplyGroups.GetValue(savedLogistics) as HashSet<Group>)?.Count > 0;
            var inventories = contract.CurrentInventories();
            var worlds = contract.CurrentWorlds();
            var currentWorld = worlds ? contract.GetWorld(worlds, target.WorldId) : null;
            if (!anchor || (!guest && !ReferenceEquals(currentWorld, world)) ||
                (currentWorld != null && !ReferenceEquals(currentWorld, world)))
                return Cancel(DeliveryMove.SnapshotChanged);

            demand |= contract.HasGroups(source, true);
            supply |= contract.HasGroups(source, false);
            if (inventories)
                ReadLinkedGroups(target, inventories, ref demand, ref supply);
            var currentSource = inventories && target.SourceId > 0 ? contract.GetInventory(inventories, target.SourceId) : null;
            bool snapshotCurrent;
            if (source != null)
            {
                snapshotCurrent = (ReferenceEquals(currentSource, source) || (guest && currentSource == null)) &&
                    DroneDeliveryPolicy.SameSnapshot(savedItems, source.GetInsideWorldObjects());
            }
            else
            {
                snapshotCurrent = savedItems == null || savedItems.Count == 0;
                if (!guest && target.Primary > 0 && inventories)
                {
                    var linked = contract.GetInventory(inventories, target.Primary);
                    snapshotCurrent &= linked != null && DroneDeliveryPolicy.SameSnapshot(savedItems, linked.GetInsideWorldObjects());
                }
            }

            bool related = demand || supply;
            DeliveryEvidence evidence = DeliveryEvidence.Inconclusive;
            if (!guest)
                evidence = ReadTraffic(target, inventories, ref related);
            if (evidence == DeliveryEvidence.Inconclusive)
                NoteUnresolved(guest ? "guest-authority-unavailable" : "traffic-incomplete");
            return Cancel(DroneDeliveryPolicy.Decide(guest, demand, related, snapshotCurrent, evidence));
        }

        private void ReadLinkedGroups(MoveTarget target, InventoriesHandler inventories, ref bool demand, ref bool supply)
        {
            for (int i = 0; i <= target.SecondaryCount && !(demand && supply); i++)
            {
                int id = i == 0 ? target.Primary : target.SecondaryAt(i - 1);
                if (id <= 0 || id == target.SourceId) continue;
                var linked = contract.GetInventory(inventories, id);
                if (linked == null || linked.GetId() != id) continue;
                if (!demand) demand = contract.HasGroups(linked, true);
                if (!supply) supply = contract.HasGroups(linked, false);
            }
        }

        private DeliveryEvidence ReadTraffic(MoveTarget target, InventoriesHandler inventories, ref bool related)
        {
            var manager = Managers.GetManager<LogisticManager>();
            if (!manager || !inventories) return DeliveryEvidence.Inconclusive;
            DeliveryEvidence result = target.IsBounded ? DeliveryEvidence.Idle : DeliveryEvidence.Inconclusive;
            var tasks = contract.Tasks.GetValue(manager) as Dictionary<int, LogisticTask>;
            if (tasks == null)
                result = DeliveryEvidence.Inconclusive;
            else
            {
                var tableResult = ReadTasks(tasks, target, inventories, ref related);
                if (tableResult == DeliveryEvidence.Busy) return tableResult;
                if (tableResult == DeliveryEvidence.Inconclusive) result = tableResult;
            }
            var fleet = contract.Fleet.GetValue(manager) as IEnumerable;
            if (fleet == null) return DeliveryEvidence.Inconclusive;
            var fleetResult = ReadFleet(fleet, target, inventories, ref related);
            return fleetResult == DeliveryEvidence.Idle ? result : fleetResult;
        }

        private DeliveryEvidence ReadTasks(Dictionary<int, LogisticTask> tasks, MoveTarget target,
            InventoriesHandler inventories, ref bool related)
        {
            var result = DeliveryEvidence.Idle;
            int scanned = 0;
            foreach (var task in tasks.Values)
            {
                if (++scanned > DroneDeliveryPolicy.MaxTasks)
                    return DeliveryEvidence.Inconclusive;
                if (task == null) continue;
                int state = (int)task.GetTaskState();
                if (state == 0 || state == 5) continue;
                var endpoint = contract.Endpoint(task, target, inventories);
                related |= endpoint != DeliveryEndpoint.Unrelated;
                var observed = DroneDeliveryPolicy.Task(endpoint, state, null, false);
                if (observed == DeliveryEvidence.Busy) return observed;
                if (observed == DeliveryEvidence.Inconclusive) result = observed;
            }
            return result;
        }

        private DeliveryEvidence ReadFleet(IEnumerable fleet, MoveTarget target,
            InventoriesHandler inventories, ref bool related)
        {
            var result = DeliveryEvidence.Idle;
            int scanned = 0;
            foreach (object member in fleet)
            {
                if (++scanned > DroneDeliveryPolicy.MaxDrones)
                    return DeliveryEvidence.Inconclusive;
                if (!(member is UnityObject drone) || !drone) continue;
                var task = contract.DroneTask.GetValue(drone) as LogisticTask;
                if (task == null) continue;
                var endpoint = contract.Endpoint(task, target, inventories);
                if (endpoint == DeliveryEndpoint.Unrelated) continue;
                related = true;
                var cargo = contract.DroneInventory.GetValue(drone) as Inventory;
                var cargoItems = cargo?.GetInsideWorldObjects();
                bool? hasCargo = cargoItems == null ? (bool?)null : cargoItems.Count > 0;
                var observed = DroneDeliveryPolicy.Task(endpoint, (int)task.GetTaskState(), hasCargo, true);
                if (observed == DeliveryEvidence.Busy) return observed;
                if (observed == DeliveryEvidence.Inconclusive) result = observed;
            }
            return result;
        }

        private bool Cancel(DeliveryMove decision)
        {
            if (decision == DeliveryMove.Permit) return true;
            var patches = Harmony.GetPatchInfo(contract.Continue);
            if (!Registered(patches) || !Compatible(patches) || HasPatch(contract.Abort))
            {
                Fault("The move hooks changed before the guard could cancel.");
                NoteUnresolved("hook-changed");
                return true;
            }
            string reason, message;
            switch (decision)
            {
                case DeliveryMove.Busy:
                    reason = "delivery-in-progress";
                    message = "Wait for the drone to unload.";
                    break;
                case DeliveryMove.HostRequired:
                    reason = "guest-delivery-destination";
                    message = "Ask the host to move this.";
                    break;
                case DeliveryMove.SnapshotChanged:
                    reason = "inventory-changed";
                    message = "Contents changed. Try again.";
                    break;
                default:
                    reason = "delivery-state-unavailable";
                    message = "Drone status unknown. Retry later.";
                    break;
            }
            Interlocked.Increment(ref interventions);
            ResearchMode.Record("guard", "drone-delivery", a: interventions, tag: reason);
            try
            {
                // Cancels before either InvNet.Remove or ProceedGrab. The
                // vendor resets the pending-grab latch and displays the reason.
                contract.AbortMove(reason, message);
            }
            catch (Exception error)
            {
                Fault(error.GetBaseException().GetType().Name);
                NoteUnresolved("cancellation-display-failed");
            }
            return false;
        }

        private void NoteUnresolved(string reason)
        {
            long count = Interlocked.Increment(ref unresolved);
            ResearchMode.Record("guard", "drone-delivery-unresolved", a: count, tag: reason);
        }

        private readonly struct MoveTarget
        {
            internal readonly WorldObject World;
            internal readonly int WorldId, Primary, SourceId;
            private readonly List<int> secondary;

            internal MoveTarget(WorldObject world, Inventory source, MoveContract contract)
            {
                World = world;
                WorldId = world.GetId();
                Primary = contract.Primary(world);
                SourceId = source?.GetId() ?? 0;
                secondary = contract.Secondary(world);
            }

            internal bool IsBounded => secondary == null || secondary.Count <= DroneDeliveryPolicy.MaxLinkedInventories;
            internal int SecondaryCount => Math.Min(secondary?.Count ?? 0, DroneDeliveryPolicy.MaxLinkedInventories);
            internal int SecondaryAt(int index) => secondary[index];
            internal bool HasInventory
            {
                get
                {
                    if (SourceId > 0 || Primary > 0 || !IsBounded) return true;
                    if (secondary == null) return false;
                    foreach (int id in secondary)
                        if (id > 0) return true;
                    return false;
                }
            }

            internal bool Includes(int id)
            {
                if (id <= 0) return false;
                if (id == SourceId || id == Primary) return true;
                int limit = SecondaryCount;
                for (int i = 0; i < limit; i++)
                    if (secondary[i] == id) return true;
                return false;
            }
        }

        private sealed class MoveContract
        {
            private static readonly Guid GameModule = new Guid("40300496-8ff8-4d16-bb4a-13de1143f7b8");
            internal MethodInfo Continue, Abort;
            internal FieldInfo World, Source, Anchor, SavedItems, SavedLogistics, DemandGroups, SupplyGroups;
            internal FieldInfo Tasks, Fleet, DroneTask, DroneInventory;
            internal Func<WorldObject, int> Primary;
            internal Func<WorldObject, List<int>> Secondary;
            internal Func<InventoriesHandler, int, Inventory> GetInventory;
            internal Func<WorldObjectsHandler, int, WorldObject> GetWorld;
            internal Action<string, string> AbortMove;
            private FieldInfo inventoriesInstance, worldsInstance, entity, demandField, supplyField;
            private Func<LogisticTask, Inventory> demandInventory, supplyInventory;
            private Func<LogisticTask, WorldObject> demandWorld, supplyWorld;

            internal InventoriesHandler CurrentInventories() => inventoriesInstance.GetValue(null) as InventoriesHandler;
            internal WorldObjectsHandler CurrentWorlds() => worldsInstance.GetValue(null) as WorldObjectsHandler;

            internal bool HasGroups(Inventory inventory, bool demand)
            {
                object logistic = inventory == null ? null : entity.GetValue(inventory);
                return logistic != null &&
                    ((demand ? demandField : supplyField).GetValue(logistic) as HashSet<Group>)?.Count > 0;
            }

            internal DeliveryEndpoint Endpoint(LogisticTask task, MoveTarget target, InventoriesHandler inventories)
            {
                // A positive ID and matching current ref are required. Same-ID
                // stale references inform coverage without identifying cargo.
                var result = WorldEndpoint(demandWorld(task), target);
                if (result == DeliveryEndpoint.Current) return result;
                result = Max(result, WorldEndpoint(supplyWorld(task), target));
                if (result == DeliveryEndpoint.Current) return result;
                result = Max(result, InventoryEndpoint(demandInventory(task), target, inventories));
                if (result == DeliveryEndpoint.Current) return result;
                return Max(result, InventoryEndpoint(supplyInventory(task), target, inventories));
            }

            private DeliveryEndpoint InventoryEndpoint(Inventory endpoint, MoveTarget target, InventoriesHandler inventories)
            {
                int id = endpoint?.GetId() ?? 0;
                return target.Includes(id)
                    ? DroneDeliveryPolicy.Match(id, GetInventory(inventories, id), id, endpoint)
                    : DeliveryEndpoint.Unrelated;
            }

            private static DeliveryEndpoint WorldEndpoint(WorldObject endpoint, MoveTarget target) =>
                DroneDeliveryPolicy.Match(target.WorldId, target.World, endpoint?.GetId() ?? 0, endpoint);

            private static DeliveryEndpoint Max(DeliveryEndpoint a, DeliveryEndpoint b) => (int)a > (int)b ? a : b;

            internal static MoveContract Read(Assembly provider)
            {
                var game = typeof(LogisticManager).Assembly;
                if (game.ManifestModule.ModuleVersionId != GameModule) return null;
                var updater = provider.GetType("ARCHITECT.MoveObject.MoveObjectUpdater", false);
                var closure = updater?.GetNestedType("<>c__DisplayClass22_0", BindingFlags.NonPublic);
                var snapshot = provider.GetType("ARCHITECT.MoveObject.LogisticsSnapshot", false);
                if (closure?.IsSealed != true || snapshot?.IsValueType != true) return null;
                var move = Method(closure, "<PickUpResolved>g__ContinueGrab|4", Instance, typeof(void));
                var abort = Method(updater, "<PickUpResolved>g__AbortGrab|22_3", Static,
                    typeof(void), typeof(string), typeof(string));
                var world = Field(closure, "wo", Instance, typeof(WorldObject));
                var source = Field(closure, "sourceInv", Instance, typeof(Inventory));
                var anchor = Field(closure, "anchor", Instance, typeof(GameObject));
                var saved = Field(closure, "savedItems", Instance, typeof(List<WorldObject>));
                var logistics = Field(closure, "savedLogistics", Instance, typeof(Nullable<>).MakeGenericType(snapshot));
                var demand = Field(snapshot, "DemandGroups", Instance, typeof(HashSet<Group>));
                var supply = Field(snapshot, "SupplyGroups", Instance, typeof(HashSet<Group>));
                var latch = Field(updater, "_grabInProgress", Static, typeof(bool));
                var token = Field(updater, "_grabToken", Static, typeof(int));
                var code = move?.GetMethodBody()?.GetILAsByteArray();
                var abortCode = abort?.GetMethodBody()?.GetILAsByteArray();
                if (code?.Length != 656 || abortCode?.Length != 82 || logistics == null || demand == null || supply == null ||
                    !Operand(code, 0x0e, OpCodes.Ldfld, anchor) || !Operand(code, 0x119, OpCodes.Ldfld, world) ||
                    !Operand(code, 0x16c, OpCodes.Ldfld, saved) || !Operand(code, 0x188, OpCodes.Ldfld, source) ||
                    !Calls(move.Module, code, 0x26b, OpCodes.Call, "ARCHITECT.MP.InvNet", "Remove") ||
                    !Calls(move.Module, code, 0x28a, OpCodes.Callvirt,
                        "ARCHITECT.MoveObject.MoveObjectUpdater+<>c__DisplayClass22_4", "<PickUpResolved>g__ProceedGrab|9") ||
                    abortCode[0] != OpCodes.Ldc_I4_0.Value || !Operand(abortCode, 0x01, OpCodes.Stsfld, latch) ||
                    !Operand(abortCode, 0x06, OpCodes.Ldsfld, token) || !Operand(abortCode, 0x0d, OpCodes.Stsfld, token) ||
                    !Calls(abort.Module, abortCode, 0x4c, OpCodes.Call, "SpaceCraft.InformationsDisplayer", "AddInformation"))
                    return null;
                var result = new MoveContract
                {
                    Continue = move, Abort = abort, World = world, Source = source, Anchor = anchor, SavedItems = saved,
                    SavedLogistics = logistics, DemandGroups = demand, SupplyGroups = supply,
                    AbortMove = (Action<string, string>)abort.CreateDelegate(typeof(Action<string, string>))
                };
                return result.ReadNative(game) ? result : null;
            }

            private bool ReadNative(Assembly game)
            {
                var drone = game.GetType("SpaceCraft.Drone", false);
                var logistic = game.GetType("SpaceCraft.LogisticEntity", false);
                if (drone == null || logistic == null || !typeof(UnityObject).IsAssignableFrom(drone)) return false;
                Tasks = GetterField(typeof(LogisticManager), "GetAllCurrentTasks", "_allLogisticTasks",
                    typeof(Dictionary<int, LogisticTask>));
                Fleet = Field(typeof(LogisticManager), "_droneFleet", Instance, typeof(HashSet<>).MakeGenericType(drone));
                DroneTask = GetterField(drone, "GetLogisticTask", "_logisticTask", typeof(LogisticTask));
                DroneInventory = GetterField(drone, "GetDroneInventory", "_droneInventory", typeof(Inventory));
                entity = GetterField(typeof(Inventory), "GetLogisticEntity", "_logisticEntity", logistic);
                demandField = GetterField(logistic, "GetDemandGroups", "_demandGroups", typeof(HashSet<Group>));
                supplyField = GetterField(logistic, "GetSupplyGroups", "_supplyGroups", typeof(HashSet<Group>));
                inventoriesInstance = Field(typeof(InventoriesHandler), "Instance", Static, typeof(InventoriesHandler));
                worldsInstance = Field(typeof(WorldObjectsHandler), "Instance", Static, typeof(WorldObjectsHandler));
                if (Tasks == null || Fleet == null || DroneTask == null || DroneInventory == null || entity == null ||
                    demandField == null || supplyField == null || inventoriesInstance == null || worldsInstance == null ||
                    GetterField(typeof(LogisticTask), "GetTaskState", "taskState", typeof(LogisticData.TaskState)) == null)
                    return false;
                Primary = Getter<WorldObject, int>("GetLinkedInventoryId", "_linkedInventoryId");
                Secondary = Getter<WorldObject, List<int>>("GetSecondaryInventoriesId", "_secondaryInventoriesId");
                demandInventory = Getter<LogisticTask, Inventory>("GetDemandInventory", "demandInventory");
                supplyInventory = Getter<LogisticTask, Inventory>("GetSupplyInventory", "supplyInventory");
                demandWorld = Getter<LogisticTask, WorldObject>("GetDemandInventoryWorldObject", "demandInventoryWorldObject");
                supplyWorld = Getter<LogisticTask, WorldObject>("GetSupplyInventoryWorldObject", "supplyInventoryWorldObject");
                GetInventory = Lookup<InventoriesHandler, Inventory>("GetInventoryById");
                GetWorld = Lookup<WorldObjectsHandler, WorldObject>("GetWorldObjectViaId");
                return Primary != null && Secondary != null && demandInventory != null && supplyInventory != null &&
                    demandWorld != null && supplyWorld != null && GetInventory != null && GetWorld != null;
            }

            private static Func<T, R> Getter<T, R>(string name, string field)
            {
                if (GetterField(typeof(T), name, field, typeof(R)) == null) return null;
                return (Func<T, R>)Method(typeof(T), name, Instance, typeof(R)).CreateDelegate(typeof(Func<T, R>));
            }

            private static Func<T, int, R> Lookup<T, R>(string name)
            {
                var method = Method(typeof(T), name, Instance, typeof(R), typeof(int));
                return method?.GetMethodBody()?.GetILAsByteArray()?.Length == 20
                    ? (Func<T, int, R>)method.CreateDelegate(typeof(Func<T, int, R>)) : null;
            }

            private static FieldInfo GetterField(Type type, string name, string id, Type result)
            {
                var field = Field(type, id, Instance, result);
                var method = Method(type, name, Instance, result);
                var code = method?.GetMethodBody()?.GetILAsByteArray();
                return code?.Length == 7 && code[0] == OpCodes.Ldarg_0.Value &&
                    Operand(code, 1, OpCodes.Ldfld, field) && code[6] == OpCodes.Ret.Value ? field : null;
            }

            private static FieldInfo Field(Type type, string name, BindingFlags flags, Type kind)
            {
                var field = type.GetField(name, flags);
                return field?.FieldType == kind ? field : null;
            }

            private static MethodInfo Method(Type type, string name, BindingFlags flags, Type result, params Type[] args)
            {
                var method = type.GetMethod(name, flags, null, args, null);
                return method?.ReturnType == result ? method : null;
            }

            private static bool Operand(byte[] code, int at, OpCode op, MemberInfo member) =>
                member != null && code[at] == op.Value && BitConverter.ToInt32(code, at + 1) == member.MetadataToken;

            private static bool Calls(Module module, byte[] code, int at, OpCode op, string type, string name) =>
                code[at] == op.Value && module.ResolveMethod(BitConverter.ToInt32(code, at + 1)) is MethodInfo method &&
                method.DeclaringType.FullName == type && method.Name == name;
        }

        private static bool HasPatch(MethodBase method)
        {
            var patches = Harmony.GetPatchInfo(method);
            return patches != null && (patches.Prefixes.Count != 0 || patches.Postfixes.Count != 0 ||
                patches.Transpilers.Count != 0 || patches.Finalizers.Count != 0 || patches.ILManipulators.Count != 0);
        }

        private static bool Registered(Patches patches) => patches != null && patches.Prefixes.Count == 1 &&
            patches.Prefixes[0].owner == Owner && patches.Prefixes[0].PatchMethod == PrefixMethod;

        private static bool Compatible(Patches patches) => patches == null ||
            (patches.Prefixes.Count == 0 || Registered(patches)) && patches.Postfixes.Count == 0 &&
            patches.Transpilers.Count == 0 && patches.Finalizers.Count == 0 && patches.ILManipulators.Count == 0;

        private string Fail(string reason, string detail = null)
        {
            Audit(detail);
            return Withdraw() ?? reason;
        }

        private string Withdraw()
        {
            Volatile.Write(ref armed, 0);
            if (contract == null) return null;
            try
            {
                if (OwnPrefixPresent()) harmony.Unpatch(contract.Continue, PrefixMethod);
                if (!OwnPrefixPresent()) return null;
                Audit("The drone delivery prefix could not be removed.");
            }
            catch (Exception error)
            {
                Audit(error.GetType().Name);
            }
            return "hook-failed";
        }

        private bool OwnPrefixPresent()
        {
            var patches = Harmony.GetPatchInfo(contract.Continue);
            if (patches == null) return false;
            foreach (var patch in patches.Prefixes)
                if (patch.owner == Owner && patch.PatchMethod == PrefixMethod) return true;
            return false;
        }

        private void Fault(string detail)
        {
            Volatile.Write(ref armed, 0);
            Volatile.Write(ref faultDetail, detail);
            if (Interlocked.Exchange(ref faulted, 1) == 0) Interlocked.Increment(ref faults);
        }

        private void Audit(string detail)
        {
            if (detail == null || detail == audit) return;
            audit = detail;
            log.LogWarning("Drone delivery move guard inactive. " + detail);
        }

        public void Dispose()
        {
            disposed = true;
            Reconcile(false);
            Interlocked.CompareExchange(ref current, null, this);
        }
    }
}
