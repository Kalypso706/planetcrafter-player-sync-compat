using System;
using System.Collections;
using System.Collections.Generic;
using System.Reflection;
using System.Reflection.Emit;
using System.Runtime.CompilerServices;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine;

internal static class StorageRouting
{
    static readonly ConditionalWeakTable<IEnumerator, object> QuickStackBatches =
        new ConditionalWeakTable<IEnumerator, object>();
    static readonly object QuickStackBatch = new object();
    static readonly Dictionary<Inventory, HashSet<WorldObject>> PendingTransfers =
        new Dictionary<Inventory, HashSet<WorldObject>>();
    static NetworkManager transferSession;
    static InventoriesHandler transferHandler;
    static ManualLogSource log;
    static float nextReport;
    static bool changed;
    static long checkedItems, checkedSupply, blockedSupply, blockedDrones, blockedQuickStore, blockedStash, hiddenDemandGroups;
    static long acceptedTransfers, refusedTransfers;
    [ThreadStatic] static int droneScan;
    [ThreadStatic] static int quickStore;
    [ThreadStatic] static int quickTransfer;
    [ThreadStatic] static int quickStack;

    internal static void Bind(Harmony harmony, ManualLogSource logger)
    {
        log = logger;
        BindPart(harmony, "native logistics", undo =>
        {
            var type = typeof(LogisticManager);
            var scan = IteratorMoveNext(type, "SetLogisticTasks", Type.EmptyTypes);
            var fromInventory = RequireMethod(type, "CreateNewTaskForWorldObject",
                typeof(Inventory), typeof(Inventory), typeof(WorldObject));
            var fromGround = RequireMethod(type, "CreateNewTaskForWorldObjectForSpawnedObject",
                typeof(Inventory), typeof(WorldObject));
            PatchScan(harmony, undo, scan);
            Patch(harmony, undo, fromInventory, prefix: nameof(BeforeNativeSupplyTask));
            Patch(harmony, undo, fromGround, prefix: nameof(BeforeNativeGroundTask));
        });
        var stacking = AccessTools.TypeByName("PlanetCrafterInventoryStacking.InventoryPatches");
        if (stacking != null)
        {
            BindPart(harmony, "Inventory Stacking logistics", undo =>
            {
                var tasks = typeof(Dictionary<int, LogisticTask>);
                var scan = IteratorMoveNext(stacking, "SetLogisticTasksBudgeted", typeof(LogisticManager));
                var fromInventory = RequireMethod(stacking, "CreateNewLogisticTask",
                    tasks, typeof(Inventory), typeof(Inventory), typeof(WorldObject));
                var fromGround = RequireMethod(stacking, "CreateNewLogisticTaskForSpawnedObject",
                    tasks, typeof(Inventory), typeof(WorldObject));
                PatchScan(harmony, undo, scan);
                Patch(harmony, undo, fromInventory, prefix: nameof(BeforeStackingSupplyTask));
                Patch(harmony, undo, fromGround, prefix: nameof(BeforeStackingGroundTask));
            });
        }

        var store = AccessTools.TypeByName("QuickStore.BepInExPlugin");
        if (store != null)
        {
            BindPart(harmony, "Quick Store", undo =>
            {
                Patch(harmony, undo, RequireMethod(typeof(Inventory), nameof(Inventory.AddItem),
                    typeof(WorldObject), typeof(bool)), prefix: nameof(BeforeQuickStoreAdd));
                Patch(harmony, undo, RequireMethod(store, "StoreItems"),
                    prefix: nameof(EnterQuickStore), finalizer: nameof(LeaveQuickStore));
            });
        }
        var stash = AccessTools.TypeByName("QuickStashNearby.BepInExPlugin");
        if (stash != null || stacking != null)
        {
            BindPart(harmony, "automatic transfer gate", undo =>
                Patch(harmony, undo, RequireMethod(typeof(InventoriesHandler), nameof(InventoriesHandler.TransferItem),
                    typeof(Inventory), typeof(Inventory), typeof(WorldObject), typeof(Action<bool>)),
                    prefix: nameof(BeforeQuickTransfer)));
        }
        if (stash != null)
        {
            BindPart(harmony, "Quick Stash Nearby", undo =>
                Patch(harmony, undo, RequireMethod(stash, "StoreItems"),
                    prefix: nameof(EnterQuickTransfer), finalizer: nameof(LeaveQuickTransfer)));
        }
        if (stacking != null)
        {
            BindPart(harmony, "Inventory Stacking Quick Stack", undo =>
            {
                var factory = RequireMethod(stacking, "TransferItemsBatchedCoroutine",
                    typeof(InventoriesHandler), typeof(Inventory), typeof(Inventory), typeof(List<WorldObject>));
                var transfer = IteratorMoveNext(factory);
                var scan = IteratorMoveNext(stacking, "QuickStackCoroutine",
                    typeof(InventoriesHandler), typeof(Inventory),
                    typeof(List<>).MakeGenericType(AccessTools.Inner(stacking, "QuickStackTarget")));
                Patch(harmony, undo, transfer, prefix: nameof(EnterQuickStackBatch), finalizer: nameof(LeaveQuickTransfer));
                Patch(harmony, undo, factory, postfix: nameof(TagQuickStackBatch));
                Patch(harmony, undo, scan, prefix: nameof(EnterQuickStack), finalizer: nameof(LeaveQuickStack));
            });
        }
    }

    static void BindPart(Harmony harmony, string label, Action<List<(MethodBase, MethodInfo)>> bind)
    {
        var undo = new List<(MethodBase, MethodInfo)>();
        try
        {
            bind(undo);
            log.LogInfo("Storage limits bound " + label + ".");
        }
        catch (Exception error)
        {
            foreach (var (target, patch) in undo)
                harmony.Unpatch(target, patch);
            log.LogWarning("Storage limits could not bind " + label + ". " + error.Message);
        }
    }

    static MethodInfo RequireMethod(Type type, string name, params Type[] arguments)
        => AccessTools.Method(type, name, arguments) ?? throw new MissingMethodException(type.FullName, name);

    static MethodInfo IteratorMoveNext(Type owner, string name, params Type[] arguments)
        => IteratorMoveNext(RequireMethod(owner, name, arguments));

    static MethodInfo IteratorMoveNext(MethodInfo factory)
    {
        var iterator = factory.GetCustomAttribute<IteratorStateMachineAttribute>()?.StateMachineType;
        if (iterator == null) throw new MissingMethodException(factory.DeclaringType.FullName, factory.Name + " iterator");
        return RequireMethod(iterator, "MoveNext");
    }

    static void PatchScan(Harmony harmony, List<(MethodBase, MethodInfo)> undo, MethodBase scan)
        => Patch(harmony, undo, scan, prefix: nameof(EnterDroneScan), finalizer: nameof(LeaveDroneScan),
            transpiler: nameof(FilterDemandCalls));

    static void Patch(Harmony harmony, List<(MethodBase, MethodInfo)> undo, MethodBase target,
        string prefix = null, string postfix = null, string transpiler = null, string finalizer = null)
    {
        HarmonyMethod Method(string name)
        {
            if (name == null) return null;
            var method = AccessTools.Method(typeof(StorageRouting), name);
            undo.Add((target, method));
            return new HarmonyMethod(method) { priority = Priority.First };
        }
        harmony.Patch(target, Method(prefix), Method(postfix), Method(transpiler), Method(finalizer), null);
    }

    static bool IsHost()
    {
        var manager = NetworkManager.Singleton;
        return manager && manager.IsListening && manager.IsServer;
    }

    static void EnterDroneScan(out int __state) { __state = droneScan; droneScan++; }
    static void LeaveDroneScan(int __state) => droneScan = __state;
    static void EnterQuickStore(out int __state) { __state = quickStore; quickStore++; }
    static void LeaveQuickStore(int __state) => quickStore = __state;
    static void EnterQuickTransfer(out int __state) { __state = quickTransfer; quickTransfer++; }
    static void LeaveQuickTransfer(int __state) => quickTransfer = __state;
    static void EnterQuickStack(out int __state) { __state = quickStack; quickStack++; }
    static void LeaveQuickStack(int __state) => quickStack = __state;

    static void TagQuickStackBatch(IEnumerator __result)
    {
        if (quickStack != 0 && __result != null)
            QuickStackBatches.GetValue(__result, _ => QuickStackBatch);
    }

    static void EnterQuickStackBatch(IEnumerator __instance, out int __state)
    {
        __state = quickTransfer;
        if (QuickStackBatches.TryGetValue(__instance, out _)) quickTransfer++;
    }

    static IEnumerable<CodeInstruction> FilterDemandCalls(IEnumerable<CodeInstruction> instructions)
    {
        var source = RequireMethod(typeof(LogisticEntity), nameof(LogisticEntity.GetDemandGroups));
        var replacement = RequireMethod(typeof(StorageRouting), nameof(ForScan), typeof(LogisticEntity));
        var code = new List<CodeInstruction>(instructions);
        int replaced = 0;
        foreach (var instruction in code)
        {
            if (!instruction.Calls(source)) continue;
            instruction.opcode = OpCodes.Call;
            instruction.operand = replacement;
            replaced++;
        }
        if (replaced != 1) throw new InvalidOperationException("Expected one logistics scan demand-group read.");
        return code;
    }

    static HashSet<Group> ForScan(LogisticEntity entity)
    {
        var original = entity.GetDemandGroups();
        if (!IsHost() || original.Count == 0) return original;
        var owner = entity.GetWorldObject();
        var handler = InventoriesHandler.Instance;
        if (owner == null || !handler) return original;
        var destination = handler.GetInventoryById(owner.GetLinkedInventoryId());
        if (destination == null || !ReferenceEquals(destination.GetLogisticEntity(), entity) ||
            !StorageLimits.HasLimits(destination)) return original;

        HashSet<Group> filtered = null;
        var tasks = CurrentTasks();
        foreach (var group in original)
        {
            if (!AtLimit(destination, group, tasks)) continue;
            if (filtered == null) filtered = new HashSet<Group>(original, original.Comparer);
            filtered.Remove(group);
            hiddenDemandGroups++;
            changed = true;
        }
        return filtered ?? original;
    }

    static Dictionary<int, LogisticTask> CurrentTasks()
    {
        var manager = Managers.GetManager<LogisticManager>();
        return manager ? manager.GetAllCurrentTasks() : null;
    }

    static bool BeforeNativeSupplyTask(LogisticManager __instance, Inventory supplyInventory, Inventory demandInventory,
        WorldObject worldObject, ref LogisticTask __result)
        => droneScan == 0 || CheckDroneTask(supplyInventory, demandInventory, worldObject,
            __instance.GetAllCurrentTasks(), ref __result);

    static bool BeforeNativeGroundTask(LogisticManager __instance, Inventory demandInventory, WorldObject worldObject,
        ref LogisticTask __result)
        => droneScan == 0 || CheckDroneTask(null, demandInventory, worldObject,
            __instance.GetAllCurrentTasks(), ref __result);

    static bool BeforeStackingSupplyTask(Dictionary<int, LogisticTask> allLogisticTasks, Inventory supplyInventory,
        Inventory demandInventory, WorldObject worldObject, ref LogisticTask __result)
        => droneScan == 0 || CheckDroneTask(supplyInventory, demandInventory, worldObject, allLogisticTasks, ref __result);

    static bool BeforeStackingGroundTask(Dictionary<int, LogisticTask> allLogisticTasks, Inventory demandInventory,
        WorldObject worldObject, ref LogisticTask __result)
        => droneScan == 0 || CheckDroneTask(null, demandInventory, worldObject, allLogisticTasks, ref __result);

    static bool CheckDroneTask(Inventory source, Inventory destination, WorldObject item, Dictionary<int, LogisticTask> tasks,
        ref LogisticTask result)
    {
        if (item == null || !IsHost()) return true;
        var group = item.GetGroup();
        if (!AtLimit(destination, group, tasks) && !AtSupplyLimit(source, group, tasks)) return true;
        blockedDrones++;
        changed = true;
        result = null;
        return false;
    }

    static bool AtSupplyLimit(Inventory source, Group group, Dictionary<int, LogisticTask> tasks)
    {
        if (source == null || group == null || !StorageLimits.TrySupplyRules(source, group, out int reserve, out int batch))
            return false;

        checkedSupply++;
        changed = true;
        int live = 0;
        int stillInSource = 0;
        if (batch != 0 && tasks != null)
        {
            foreach (var task in tasks.Values)
            {
                if (task == null || task.GetTaskState() == LogisticData.TaskState.Done ||
                    !ReferenceEquals(task.GetSupplyInventory(), source)) continue;
                var item = task.GetWorldObjectToMove();
                if (item?.GetGroup() != group) continue;
                live++;
                if (reserve != 0 && source.ContainWorldObject(item)) stillInSource++;
                if (live >= batch) break;
            }
        }

        int stored = 0;
        if (reserve != 0 && live < batch)
        {
            foreach (var item in source.GetInsideWorldObjects())
                if (item?.GetGroup() == group && ++stored - stillInSource > reserve) break;
        }
        if (StorageQuantityPolicy.CanDispatch(stored, stillInSource, live, reserve, batch)) return false;
        blockedSupply++;
        return true;
    }

    static bool BeforeQuickStoreAdd(Inventory __instance, WorldObject worldObject, ref bool __result)
    {
        if (quickStore == 0 || worldObject == null || !IsHost() ||
            !AtLimit(__instance, worldObject.GetGroup(), CurrentTasks())) return true;
        blockedQuickStore++;
        changed = true;
        __result = false;
        return false;
    }

    static bool BeforeQuickTransfer(InventoriesHandler __instance, Inventory fromInventory, Inventory toInventory,
        WorldObject item, ref Action<bool> result)
    {
        if (quickTransfer == 0 || item == null || !IsHost()) return true;
        var group = item.GetGroup();
        if (group == null || !StorageLimits.TryLimit(toInventory, group, out int limit)) return true;
        checkedItems++;
        changed = true;
        if (ReservedAndStored(toInventory, group, limit, CurrentTasks()) >= limit)
        {
            blockedStash++;
            result?.Invoke(false);
            return false;
        }

        var pending = GetPending(toInventory, create: true);
        pending.Add(item);
        var confirm = result;
        result = success =>
        {
            pending.Remove(item);
            if (pending.Count == 0 && PendingTransfers.TryGetValue(toInventory, out var current) &&
                ReferenceEquals(current, pending)) PendingTransfers.Remove(toInventory);
            if (success) acceptedTransfers++;
            else refusedTransfers++;
            changed = true;
            confirm?.Invoke(success);
        };
        return true;
    }

    static HashSet<WorldObject> GetPending(Inventory destination, bool create)
    {
        if (!ReferenceEquals(transferSession, NetworkManager.Singleton) ||
            !ReferenceEquals(transferHandler, InventoriesHandler.Instance))
        {
            PendingTransfers.Clear();
            transferSession = NetworkManager.Singleton;
            transferHandler = InventoriesHandler.Instance;
        }
        if (PendingTransfers.TryGetValue(destination, out var items)) return items;
        if (!create) return null;
        items = new HashSet<WorldObject>();
        PendingTransfers.Add(destination, items);
        return items;
    }

    static bool AtLimit(Inventory destination, Group group, Dictionary<int, LogisticTask> tasks)
    {
        if (destination == null || group == null || !StorageLimits.TryLimit(destination, group, out int limit)) return false;
        checkedItems++;
        changed = true;
        return !StorageQuantityPolicy.CanReceive(ReservedAndStored(destination, group, limit, tasks), limit);
    }

    static int ReservedAndStored(Inventory destination, Group group, int limit, Dictionary<int, LogisticTask> tasks)
    {
        if (limit <= 0) return 0;
        var contents = destination.GetInsideWorldObjects();
        int count = 0;
        for (int i = 0; i < contents.Count; i++)
            if (contents[i]?.GetGroup() == group && ++count >= limit) return count;

        if (destination.GetLogisticEntity()?.waitingDemandSlots > 0 && tasks != null)
        {
            foreach (var task in tasks.Values)
            {
                if (task == null || task.GetTaskState() == LogisticData.TaskState.Done ||
                    !ReferenceEquals(task.GetDemandInventory(), destination)) continue;
                var item = task.GetWorldObjectToMove();
                if (item?.GetGroup() == group && !destination.ContainWorldObject(item) && ++count >= limit) return count;
            }
        }
        var pending = GetPending(destination, create: false);
        if (pending != null)
            foreach (var item in pending)
                if (item.GetGroup() == group && !destination.ContainWorldObject(item) && ++count >= limit) return count;
        return count;
    }

    internal static int AutomaticItemsPending(Inventory destination, Group group)
    {
        int count = 0;
        var pending = GetPending(destination, create: false);
        if (pending == null) return count;
        foreach (var item in pending)
            if ((group == null || item.GetGroup() == group) && !destination.ContainWorldObject(item)) count++;
        return count;
    }

    internal static void Report()
    {
        if (!changed || Time.realtimeSinceStartup < nextReport) return;
        nextReport = Time.realtimeSinceStartup + 15f;
        changed = false;
        log.LogInfo($"Storage limits checked={checkedItems} dronesBlocked={blockedDrones} " +
            $"supplyChecked={checkedSupply} supplyBlocked={blockedSupply} " +
            $"quickStoreBlocked={blockedQuickStore} transfersBlocked={blockedStash} demandGroupsSkipped={hiddenDemandGroups} " +
            $"transfersAccepted={acceptedTransfers} transfersRefused={refusedTransfers}");
    }
}
