using System;
using System.Reflection;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine.SceneManagement;

namespace PlanetCrafterPlayerSync
{
    internal sealed class DroneCargoObserver : IDisposable
    {
        private const string Owner = "local.planetcrafter.playersync.drone-cargo";
        private static readonly Guid ReviewedGame = new Guid("40300496-8ff8-4d16-bb4a-13de1143f7b8");
        private const BindingFlags Instance = BindingFlags.Instance | BindingFlags.DeclaredOnly |
            BindingFlags.Public | BindingFlags.NonPublic;
        private const BindingFlags Static = BindingFlags.Static | BindingFlags.DeclaredOnly | BindingFlags.Public;
        private const int TargetCount = 3;
        private const int MaxEndings = 8;
        private const int MaxCargoCheck = 256;
        private static DroneCargoObserver active;

        private readonly int mainThread = Thread.CurrentThread.ManagedThreadId;
        private readonly Harmony harmony = new Harmony(Owner);
        private readonly ManualLogSource log;
        private readonly Func<ModDiagnosticsCapture> currentCapture;
        private readonly DroneCargoTrace<LogisticTask, WorldObject> trace = new DroneCargoTrace<LogisticTask, WorldObject>(4096);
        private readonly Ending[] endings = new Ending[MaxEndings];
        private readonly MethodInfo[] targets = new MethodInfo[TargetCount];
        private MethodInfo droneTask, droneInventory;
        private FieldInfo worldObjects;
        private Func<WorldObjectsHandler, int, WorldObject> findItem;
        private Func<WorldObject, bool> dontSave;
        private Func<int, bool> fromScene;
        private World world;
        private int installed, endDepth;
        private long epoch, offThread, seenOffThread, transitions, confirmed, unresolved, scopeChanges, faults, overflow;
        private int auditStalls, auditFailures;
        private volatile bool observing;
        private bool unavailable, disposed;
        private float auditAt;
        private string lastAudit;
        private Task auditWrite;

        private struct World
        {
            internal ModDiagnosticsCapture Capture;
            internal NetworkManager Network;
            internal SceneLoader Loader;
            internal SavedDataHandler Save;
            internal PlayerMainController Player;
            internal string File;
            internal int Scene, Session;
            internal bool Online;

            internal bool Same(World other) => ReferenceEquals(Capture, other.Capture) &&
                ReferenceEquals(Network, other.Network) && ReferenceEquals(Loader, other.Loader) &&
                ReferenceEquals(Save, other.Save) && ReferenceEquals(Player, other.Player) &&
                Session == other.Session && Scene == other.Scene && Online == other.Online &&
                string.Equals(File, other.File, StringComparison.Ordinal);
        }

        private struct Transition
        {
            internal DroneCargoObserver Observer;
            internal WorldObject Item;
            internal DroneTaskPhase From, Requested;
            internal long Epoch;
        }

        private struct Ending
        {
            internal object Drone;
            internal LogisticTask Task;
            internal Inventory Cargo;
            internal WorldObjectsHandler Registry;
            internal WorldObject Item;
            internal int ItemId;
            internal long Epoch;
            internal DroneCargoExecution Execution;
        }

        private struct HookFrame
        {
            internal DroneCargoObserver Observer;
            internal int Index;
            internal bool Matched;
        }

        internal DroneCargoObserver(ManualLogSource log, Func<ModDiagnosticsCapture> currentCapture)
        {
            this.log = log;
            this.currentCapture = currentCapture;
            Volatile.Write(ref active, this);
        }

        internal string Status =>
            $"droneCargoHooks={installed}/{TargetCount} droneCargoUnavailable={unavailable} droneCargoObserving={observing} " +
            $"droneCargoTransitions={transitions} droneCargoCandidates={trace.Candidates} droneCargoConfirmed={confirmed} " +
            $"droneCargoUnresolved={unresolved + trace.Unresolved} droneCargoRetired={trace.Retired} " +
            $"droneCargoDropped={trace.Evicted + overflow + Interlocked.Read(ref offThread)} " +
            $"droneCargoScopeChanges={scopeChanges} droneCargoFaults={faults} " +
            $"droneCargoAuditStalls={auditStalls} droneCargoAuditFailures={auditFailures}";

        internal void Tick(float now)
        {
            if (disposed) return;
            var capture = currentCapture();
            if (capture != null && !unavailable && installed < TargetCount)
                InstallOne();
            try
            {
                SetWorld(capture != null && installed == TargetCount && !unavailable ? ReadWorld(capture) : default);
            }
            catch (Exception) { Fault(); }

            if (now < auditAt) return;
            auditAt = now + 30f;
            if (auditWrite?.IsCompleted == false)
            {
                auditStalls++;
                return;
            }
            if (auditWrite?.IsFaulted == true)
            {
                _ = auditWrite.Exception;
                auditFailures++;
            }
            auditWrite = null;
            string status = Status;
            if (status == lastAudit) return;
            lastAudit = status;
            auditWrite = Task.Run(() => log.LogInfo("Drone cargo observation " + status));
        }

        private void InstallOne()
        {
            try
            {
                if (installed == 0 && !Resolve())
                {
                    unavailable = true;
                    return;
                }
                switch (installed)
                {
                    case 0: Patch(targets[0], nameof(BeforeTransition), nameof(AfterTransition)); break;
                    case 1: Patch(targets[1], nameof(BeforeEnding), nameof(AfterEnding)); break;
                    case 2: Patch(targets[2], nameof(BeforeDestroy), nameof(AfterDestroy)); break;
                }
                installed++;
            }
            catch (Exception)
            {
                unavailable = true;
                Fault();
            }
        }

        private void Patch(MethodInfo target, string prefix, string finalizer) =>
            harmony.Patch(target, prefix: Hook(prefix, Priority.First), finalizer: Hook(finalizer, Priority.First));

        private static HarmonyMethod Hook(string name, int priority) => new HarmonyMethod(
            typeof(DroneCargoObserver).GetMethod(name, BindingFlags.Static | BindingFlags.NonPublic)) { priority = priority };

        private bool Resolve()
        {
            var game = typeof(LogisticTask).Module;
            if (game.ModuleVersionId != ReviewedGame) return false;
            var drone = game.GetType("SpaceCraft.Drone", false);
            targets[0] = Reviewed(typeof(LogisticTask), "SetTaskState", typeof(void), 77, false, typeof(LogisticData.TaskState));
            targets[1] = Reviewed(drone, "EndAssignement", typeof(void), 126, true);
            targets[2] = Reviewed(typeof(WorldObjectsHandler), "DestroyWorldObject", typeof(void), 425, false, typeof(WorldObject), typeof(bool));
            droneTask = Reviewed(drone, "GetLogisticTask", typeof(LogisticTask), 7, false);
            droneInventory = Reviewed(drone, "GetDroneInventory", typeof(Inventory), 7, false);
            worldObjects = typeof(WorldObjectsHandler).GetField("Instance", BindingFlags.Static | BindingFlags.Public);
            var lookup = Reviewed(typeof(WorldObjectsHandler), "GetWorldObjectViaId", typeof(WorldObject), 20, false, typeof(int));
            var saved = Reviewed(typeof(WorldObject), "GetDontSaveMe", typeof(bool), 7, false);
            var idHandler = game.GetType("SpaceCraft.WorldObjectsIdHandler", false);
            var sceneObject = idHandler?.GetMethod("IsWorldObjectFromScene", Static, null, new[] { typeof(int) }, null);
            if (targets[0] == null || targets[1] == null || targets[2] == null || droneTask == null ||
                droneInventory == null || worldObjects?.FieldType != typeof(WorldObjectsHandler) || lookup == null ||
                saved == null || sceneObject?.ReturnType != typeof(bool) ||
                sceneObject.GetMethodBody()?.GetILAsByteArray()?.Length != 11)
                return false;
            findItem = (Func<WorldObjectsHandler, int, WorldObject>)Delegate.CreateDelegate(
                typeof(Func<WorldObjectsHandler, int, WorldObject>), lookup);
            dontSave = (Func<WorldObject, bool>)Delegate.CreateDelegate(typeof(Func<WorldObject, bool>), saved);
            fromScene = (Func<int, bool>)Delegate.CreateDelegate(typeof(Func<int, bool>), sceneObject);
            return true;
        }

        private static MethodInfo Reviewed(Type type, string name, Type returns, int length, bool isPrivate, params Type[] signature)
        {
            var method = type?.GetMethod(name, Instance, null, signature, null);
            return method != null && method.ReturnType == returns && !method.IsStatic &&
                (isPrivate ? method.IsPrivate : method.IsPublic) && method.Module.ModuleVersionId == ReviewedGame &&
                method.GetMethodBody()?.GetILAsByteArray()?.Length == length ? method : null;
        }

        private static World ReadWorld(ModDiagnosticsCapture capture)
        {
            var loader = SceneLoader.Instance;
            var manager = NetworkManager.Singleton;
            if (!loader || !Authority(manager) || SceneLoader.IsIntroLoading || SceneLoader.IsLoadingScene)
                return default;
            var scene = SceneManager.GetActiveScene();
            if (!scene.IsValid() || scene.name == GameConfig.introSceneName) return default;
            var saved = Managers.GetManager<SavedDataHandler>();
            var player = Managers.GetManager<PlayersManager>()?.GetActivePlayerController();
            if (!saved || !player || (saved.onlineGame && !manager.IsHost)) return default;
            string file = saved.GetCurrentSaveFileName();
            return string.IsNullOrEmpty(file) ? default : new World
            {
                Capture = capture, Network = manager, Loader = loader, Save = saved, Player = player,
                File = file, Scene = scene.handle, Session = saved.sessionId, Online = saved.onlineGame
            };
        }

        private static bool Authority(NetworkManager manager) =>
            manager && manager.IsListening && manager.IsServer && !manager.ShutdownInProgress;

        private void SetWorld(World next)
        {
            long dropped = Interlocked.Read(ref offThread);
            if (world.Same(next) && seenOffThread == dropped) return;
            trace.Reset();
            epoch++;
            scopeChanges++;
            seenOffThread = dropped;
            world = next;
            observing = next.Capture != null;
        }

        private bool OnMain()
        {
            if (Thread.CurrentThread.ManagedThreadId == mainThread) return true;
            if (observing) Interlocked.Increment(ref offThread);
            return false;
        }

        private bool Current(bool full = false)
        {
            if (!observing) return false;
            var capture = currentCapture();
            if (ReferenceEquals(capture, world.Capture) && seenOffThread == Interlocked.Read(ref offThread) &&
                ReferenceEquals(world.Loader, SceneLoader.Instance) && world.Loader &&
                ReferenceEquals(world.Network, NetworkManager.Singleton) && Authority(world.Network) &&
                !SceneLoader.IsIntroLoading && !SceneLoader.IsLoadingScene &&
                (!full || world.Same(ReadWorld(capture)))) return true;
            SetWorld(default);
            return false;
        }

        private void Fault()
        {
            faults++;
            SetWorld(default);
        }

        private static void BeforeTransition(LogisticTask __instance, LogisticData.TaskState __0, out Transition __state)
        {
            __state = default;
            var observer = Volatile.Read(ref active);
            if (observer == null || !observer.observing || !observer.OnMain()) return;
            try
            {
                if (!observer.Current()) return;
                __state = new Transition
                {
                    Observer = observer, Epoch = observer.epoch, From = (DroneTaskPhase)__instance.GetTaskState(),
                    Requested = (DroneTaskPhase)__0, Item = __instance.GetWorldObjectToMove()
                };
            }
            catch (Exception) { observer.Fault(); }
        }

        private static void AfterTransition(LogisticTask __instance, Transition __state, bool __runOriginal, Exception __exception)
        {
            var observer = __state.Observer;
            if (observer == null) return;
            try
            {
                if (__state.Epoch != observer.epoch || !observer.Current()) return;
                observer.transitions++;
                observer.trace.Transition(__instance, __state.Item, __state.From, __state.Requested,
                    (DroneTaskPhase)__instance.GetTaskState(), __runOriginal && __exception == null &&
                    ReferenceEquals(__instance.GetWorldObjectToMove(), __state.Item));
            }
            catch (Exception) { observer.Fault(); }
        }

        private static void BeforeEnding(object __instance, out HookFrame __state)
        {
            __state = default;
            var observer = Volatile.Read(ref active);
            if (observer == null || (!observer.observing && observer.endDepth == 0) || !observer.OnMain()) return;
            int index = observer.endDepth++;
            // Track empty and overflow frames to mask an outer ending.
            __state = new HookFrame { Observer = observer, Index = index };
            if (index >= MaxEndings)
            {
                observer.overflow++;
                return;
            }
            try { observer.ProbeEnding(__instance, index); }
            catch (Exception) { observer.Fault(); }
        }

        private void ProbeEnding(object drone, int index)
        {
            if (!Current()) return;
            var task = (LogisticTask)droneTask.Invoke(drone, null);
            if (task == null || !trace.TakeEnding(task, task.GetWorldObjectToMove(), (DroneTaskPhase)task.GetTaskState()))
                return;
            var item = task.GetWorldObjectToMove();
            var inventory = (Inventory)droneInventory.Invoke(drone, null);
            var registry = (WorldObjectsHandler)worldObjects.GetValue(null);
            int itemId = item.GetId();
            if (!Current(full: true) || !FirstCargo(inventory, item) || !registry || itemId == 0 ||
                fromScene(itemId) || dontSave(item) || !ReferenceEquals(findItem(registry, itemId), item))
            {
                unresolved++;
                return;
            }
            endings[index] = new Ending
            {
                Drone = drone, Task = task, Item = item, Cargo = inventory,
                Registry = registry, ItemId = itemId, Epoch = epoch
            };
        }

        private static bool FirstCargo(Inventory inventory, WorldObject item)
        {
            var contents = inventory?.GetInsideWorldObjects();
            return contents != null && contents.Count > 0 && contents.Count <= MaxCargoCheck &&
                ReferenceEquals(contents[0], item);
        }

        private bool Removed(in Ending ending)
        {
            if (!ReferenceEquals(worldObjects.GetValue(null), ending.Registry) || !ending.Registry ||
                findItem(ending.Registry, ending.ItemId) != null) return false;
            var contents = ending.Cargo.GetInsideWorldObjects();
            if (contents == null || contents.Count > MaxCargoCheck) return false;
            for (int i = 0; i < contents.Count; i++)
                if (ReferenceEquals(contents[i], ending.Item)) return false;
            return true;
        }

        private static void BeforeDestroy(WorldObjectsHandler __instance, WorldObject __0, bool __1, out HookFrame __state)
        {
            __state = default;
            var observer = Volatile.Read(ref active);
            if (observer == null || observer.endDepth == 0 || !observer.OnMain()) return;
            int index = observer.endDepth - 1;
            if (index >= MaxEndings) return;
            ref var ending = ref observer.endings[index];
            if (ending.Item == null) return;
            try
            {
                bool exact = ending.Execution.Direct && !__1 && ReferenceEquals(__0, ending.Item) &&
                    ReferenceEquals(__instance, ending.Registry) && ending.Epoch == observer.epoch && observer.Current() &&
                    ReferenceEquals(observer.droneTask.Invoke(ending.Drone, null), ending.Task) &&
                    ReferenceEquals(observer.droneInventory.Invoke(ending.Drone, null), ending.Cargo) &&
                    (DroneTaskPhase)ending.Task.GetTaskState() == DroneTaskPhase.Done &&
                    FirstCargo(ending.Cargo, ending.Item) &&
                    ReferenceEquals(observer.findItem(ending.Registry, ending.ItemId), ending.Item);
                __state = new HookFrame { Observer = observer, Index = index, Matched = ending.Execution.BeginDestroy(exact) };
            }
            catch (Exception) { observer.Fault(); }
        }

        private static void AfterDestroy(HookFrame __state, bool __runOriginal, Exception __exception)
        {
            var observer = __state.Observer;
            if (observer == null) return;
            ref var ending = ref observer.endings[__state.Index];
            bool removed = false;
            try
            {
                removed = __state.Matched && __runOriginal && __exception == null && ending.Epoch == observer.epoch &&
                    observer.Current() && observer.Removed(ending);
            }
            catch (Exception) { observer.Fault(); }
            finally { ending.Execution.EndDestroy(__state.Matched, removed); }
        }

        private static void AfterEnding(HookFrame __state, bool __runOriginal, Exception __exception)
        {
            var observer = __state.Observer;
            if (observer == null) return;
            int index = __state.Index;
            observer.endDepth--;
            if (index >= MaxEndings) return;
            var ending = observer.endings[index];
            observer.endings[index] = default;
            if (ending.Item == null) return;
            try
            {
                bool succeeded = __runOriginal && __exception == null;
                bool sameScope = ending.Epoch == observer.epoch && observer.Current(full: true);
                if (!ending.Execution.Confirm(succeeded, sameScope, sameScope && observer.Removed(ending)))
                {
                    observer.unresolved++;
                    return;
                }
                var capture = observer.world.Capture;
                if (!ReferenceEquals(capture, observer.currentCapture()) ||
                    observer.seenOffThread != Interlocked.Read(ref observer.offThread))
                {
                    observer.unresolved++;
                    return;
                }
                capture.RecordDroneCargoDestroyed();
                observer.confirmed++;
                observer.auditAt = 0;
                LiveRepairRuntime.ObserveDroneCargoDestroyed();
            }
            catch (Exception) { observer.Fault(); }
        }

        public void Dispose()
        {
            if (disposed) return;
            disposed = true;
            SetWorld(default);
            Interlocked.CompareExchange(ref active, null, this);
            foreach (var method in targets)
            {
                if (method == null) continue;
                try { harmony.Unpatch(method, HarmonyPatchType.All, Owner); }
                catch (Exception) { faults++; }
            }
        }
    }
}
