using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Reflection;
using System.Threading;
using HarmonyLib;

namespace PlanetCrafterPlayerSync
{
    internal sealed class ResearchTap : IDisposable
    {
        private const string Owner = "local.planetcrafter.playersync.research";
        private const int PerFrame = 64;
        private const int PerSecond = 256;
        private const int MaxDepth = 16;
        private const int MaxAliases = 16384;
        private const int MaxPatchesPerPhase = 24;
        private static ResearchTap active;

        internal enum Shape
        {
            Call, Inventory, Transfer, TransferAll, TransferRpc, TransferAllRpc,
            WorldDestroy, WorldDestroyRpc, LogisticsState
        }
        internal sealed class Target
        {
            internal readonly string Name;
            internal readonly Shape Shape;
            internal readonly GameplayFamily Family;
            internal readonly Func<object, int> Count;
            internal readonly Func<object, int> InventoryId;
            internal readonly Func<object, int> WorldId;
            internal bool HasCensus;
            internal int Census;

            internal Target(string name, Shape shape, Func<object, int> count, Func<object, int> inventoryId,
                Func<object, int> worldId, GameplayFamily family)
            {
                Name = name;
                Shape = shape;
                Family = family;
                Count = count;
                InventoryId = inventoryId;
                WorldId = worldId;
            }
        }

        private struct Scope
        {
            internal ResearchTap Tap;
            internal Target Target;
            internal long Id, Parent, Started, FirstAlias, SecondAlias, ObjectAlias;
            internal object FirstInventory, SecondInventory;
            internal int FirstBefore, SecondBefore;
        }

        private readonly Harmony harmony = new Harmony(Owner);
        private readonly ResearchRecorder recorder;
        private readonly int mainThread = Thread.CurrentThread.ManagedThreadId;
        private readonly Dictionary<MethodBase, Target> targets = new Dictionary<MethodBase, Target>();
        private readonly List<MethodBase> installed = new List<MethodBase>();
        private readonly Dictionary<long, long> aliases = new Dictionary<long, long>();
        private GameplayFamily captureReady, captureMissing;
        private int role, frameUsed, secondUsed, depth, censusAt, limited, failures, omitted;
        private long parent, nextSecond, nextHealth, nextCensus;
        private bool disposed;
        internal string Status => "targets=" + installed.Count + " limited=" + Volatile.Read(ref limited) +
            " errors=" + failures + " omitted=" + omitted;

        internal ResearchTap(ResearchRecorder recorder)
        {
            this.recorder = recorder;
            active = this;
        }

        internal void Install(MethodInfo method, string name, Shape shape = Shape.Call,
            Func<object, int> count = null, Func<object, int> inventoryId = null, Func<object, int> worldId = null,
            GameplayFamily family = GameplayFamily.None)
        {
            if (method == null || method.GetMethodBody() == null)
            {
                recorder.Emit("hook_status", name, tag: "missing");
                PublishCoverage(family, available: false);
                return;
            }
            try
            {
                string prefix;
                switch (shape)
                {
                    case Shape.Inventory: prefix = nameof(BeforeInventory); break;
                    case Shape.Transfer: prefix = nameof(BeforeTransfer); break;
                    case Shape.TransferAll: prefix = nameof(BeforeTransferAll); break;
                    case Shape.TransferRpc: prefix = nameof(BeforeTransferRpc); break;
                    case Shape.TransferAllRpc: prefix = nameof(BeforeTransferAllRpc); break;
                    case Shape.WorldDestroy: prefix = nameof(BeforeDestroy); break;
                    case Shape.WorldDestroyRpc: prefix = nameof(BeforeDestroyRpc); break;
                    case Shape.LogisticsState: prefix = nameof(BeforeLogisticsState); break;
                    default: prefix = nameof(Before); break;
                }
                string finalizer = method.ReturnType == typeof(bool) ? nameof(AfterBool) :
                    method.ReturnType == typeof(void) || method.ReturnType.IsValueType ? nameof(After) : nameof(AfterReference);
                targets.Add(method, new Target(name, shape, count, inventoryId, worldId, family));
                harmony.Patch(method, prefix: Hook(prefix, Priority.First), finalizer: Hook(finalizer, Priority.First));
                installed.Add(method);
                recorder.Emit("hook_status", name, tag: "installed");
                PublishCoverage(family, available: true);
            }
            catch (Exception)
            {
                targets.Remove(method);
                try { harmony.Unpatch(method, HarmonyPatchType.All, Owner); }
                catch (Exception) { failures++; }
                failures++;
                recorder.Emit("hook_status", name, tag: "failed");
                PublishCoverage(family, available: false);
            }
        }

        private void PublishCoverage(GameplayFamily family, bool available)
        {
            if (available) captureReady |= family;
            else captureMissing |= family;
            GameplayActivity.Hooks(captureReady, captureMissing);
        }

        private static HarmonyMethod Hook(string name, int priority) =>
            new HarmonyMethod(typeof(ResearchTap).GetMethod(name, BindingFlags.Static | BindingFlags.NonPublic))
            { priority = priority };

        internal void Tick(int localRole)
        {
            if (disposed) return;
            role = localRole;
            frameUsed = 0;
            long now = Stopwatch.GetTimestamp();
            if (now >= nextSecond)
            {
                secondUsed = 0;
                nextSecond = now + Stopwatch.Frequency;
            }
            if (now >= nextHealth)
            {
                ReportHealth();
                nextHealth = now + Stopwatch.Frequency * 5;
            }
            if (now < nextCensus || installed.Count == 0) return;
            SnapshotPatches(installed[censusAt++]);
            if (censusAt < installed.Count) return;
            censusAt = 0;
            nextCensus = now + Stopwatch.Frequency * 15;
        }

        private void ReportHealth()
        {
            recorder.Emit("hook_health", "gameplay", a: Interlocked.Exchange(ref limited, 0), b: failures, c: omitted);
            failures = omitted = 0;
        }

        private static void Before(MethodBase __originalMethod, out Scope __state) =>
            __state = active?.Begin(__originalMethod) ?? default;

        private static void BeforeInventory(MethodBase __originalMethod, object __instance, object __0, out Scope __state) =>
            __state = active?.Begin(__originalMethod, __instance, item: __0) ?? default;

        private static void BeforeTransfer(MethodBase __originalMethod, object __0, object __1, object __2, out Scope __state) =>
            __state = active?.Begin(__originalMethod, __0, __1, __2) ?? default;

        private static void BeforeTransferAll(MethodBase __originalMethod, object __0, object __1, out Scope __state) =>
            __state = active?.Begin(__originalMethod, __0, __1) ?? default;

        private static void BeforeTransferRpc(MethodBase __originalMethod, int __0, int __1, int __2, out Scope __state) =>
            __state = active?.Begin(__originalMethod, firstId: __0, secondId: __1, itemId: __2) ?? default;

        private static void BeforeTransferAllRpc(MethodBase __originalMethod, int __0, int __1, out Scope __state) =>
            __state = active?.Begin(__originalMethod, firstId: __0, secondId: __1) ?? default;

        private static void BeforeDestroy(MethodBase __originalMethod, object __0, out Scope __state) =>
            __state = active?.Begin(__originalMethod, item: __0) ?? default;

        private static void BeforeDestroyRpc(MethodBase __originalMethod, int __0, out Scope __state) =>
            __state = active?.Begin(__originalMethod, itemId: __0) ?? default;

        private static void BeforeLogisticsState(MethodBase __originalMethod, object __instance, out Scope __state) =>
            __state = active?.Begin(__originalMethod, first: __instance, item: __instance) ?? default;

        private Scope Begin(MethodBase original, object first = null, object second = null, object item = null,
            int firstId = 0, int secondId = 0, int itemId = 0)
        {
            if (disposed) return default;
            if (Thread.CurrentThread.ManagedThreadId != mainThread || frameUsed >= PerFrame ||
                secondUsed >= PerSecond || depth >= MaxDepth)
            {
                Interlocked.Increment(ref limited);
                GameplayActivity.Drop();
                return default;
            }
            try
            {
                if (!targets.TryGetValue(original, out var target)) return default;
                if (target.Family != GameplayFamily.None)
                    GameplayActivity.Enter(target.Family);
                var scope = new Scope
                {
                    Tap = this, Target = target, Id = recorder.NextId(), Parent = parent,
                    FirstInventory = first, SecondInventory = second,
                    FirstBefore = first == null || target.Count == null ? -1 : target.Count(first),
                    SecondBefore = second == null || target.Count == null ? -1 : target.Count(second),
                    FirstAlias = Alias(false, first == null ? firstId : target.InventoryId?.Invoke(first) ?? 0),
                    SecondAlias = Alias(false, second == null ? secondId : target.InventoryId?.Invoke(second) ?? 0),
                    ObjectAlias = Alias(true, item == null ? itemId : target.WorldId(item))
                };
                frameUsed++;
                secondUsed++;
                depth++;
                parent = scope.Id;
                scope.Started = Stopwatch.GetTimestamp();
                return scope;
            }
            catch (Exception)
            {
                failures++;
                return default;
            }
        }

        private long Alias(bool worldObject, int gameId)
        {
            if (gameId == 0) return 0;
            long key = (worldObject ? 1L << 32 : 0) | (uint)gameId;
            if (aliases.TryGetValue(key, out long alias)) return alias;
            if (aliases.Count >= MaxAliases)
            {
                omitted++;
                return 0;
            }
            alias = recorder.NextId();
            aliases.Add(key, alias);
            return alias;
        }

        private static void After(ref Scope __state, bool __runOriginal, Exception __exception) =>
            EndOnce(ref __state, __runOriginal, __exception, -1);

        private static void AfterBool(ref Scope __state, bool __runOriginal, Exception __exception, bool __result) =>
            EndOnce(ref __state, __runOriginal, __exception, __result ? 1 : 0);

        private static void AfterReference(ref Scope __state, bool __runOriginal, Exception __exception, object __result) =>
            EndOnce(ref __state, __runOriginal, __exception, __result == null ? 0 : 1, __result);

        private static void EndOnce(ref Scope state, bool ran, Exception exception, int result, object resultObject = null)
        {
            Scope captured = state;
            state = default;
            captured.Tap?.End(captured, ran, exception, result, resultObject);
        }

        private void End(Scope scope, bool ran, Exception exception, int result, object resultObject = null)
        {
            long elapsed = (long)((Stopwatch.GetTimestamp() - scope.Started) * (1000000d / Stopwatch.Frequency));
            parent = scope.Parent;
            depth--;
            try
            {
                string tag = exception != null ? "exception" : ran ? "completed" : "suppressed";
                Target target = scope.Target;
                recorder.Emit("operation", target.Name, scope.Id, scope.Parent, elapsed, role,
                    exception == null ? result : -1, tag);
                if (resultObject != null && target.WorldId != null && scope.ObjectAlias == 0)
                    scope.ObjectAlias = Alias(true, target.WorldId(resultObject));
                if (scope.FirstAlias != 0 || scope.SecondAlias != 0 || scope.ObjectAlias != 0)
                {
                    recorder.Emit("objects", target.Name, scope.Id, scope.Parent, scope.FirstAlias,
                        scope.SecondAlias, scope.ObjectAlias, target.Shape == Shape.TransferRpc ||
                            target.Shape == Shape.TransferAllRpc || target.Shape == Shape.WorldDestroyRpc ? "rpc" : "local");
                }
                if (target.Shape == Shape.LogisticsState && scope.FirstBefore != -1)
                    recorder.Emit("logistics_state", target.Name, scope.Id, scope.Parent,
                        scope.ObjectAlias, scope.FirstBefore, target.Count(scope.FirstInventory));
                else if (scope.FirstBefore != -1)
                    recorder.Emit("inventory_count", scope.SecondInventory != null ? "from" : "inventory",
                        scope.Id, scope.Parent, scope.FirstAlias, scope.FirstBefore, target.Count(scope.FirstInventory));
                if (scope.SecondBefore != -1)
                    recorder.Emit("inventory_count", "to", scope.Id, scope.Parent, scope.SecondAlias,
                        scope.SecondBefore, target.Count(scope.SecondInventory));
            }
            catch (Exception) { failures++; }
        }

        private void SnapshotPatches(MethodBase method)
        {
            Target target = targets[method];
            try
            {
                var patches = Harmony.GetPatchInfo(method);
                if (patches == null) return;
                var phases = new[] { patches.Prefixes, patches.Postfixes, patches.Transpilers,
                    patches.Finalizers, patches.ILManipulators };
                int signature = 17;
                int skipped = 0;
                unchecked
                {
                    foreach (var phase in phases)
                    {
                        signature = signature * 31 + phase.Count;
                        skipped += Math.Max(0, phase.Count - MaxPatchesPerPhase);
                        for (int i = 0; i < Math.Min(phase.Count, MaxPatchesPerPhase); i++)
                        {
                            var patch = phase[i];
                            signature = signature * 31 + patch.GetHashCode();
                            signature = signature * 31 + patch.priority;
                        }
                    }
                }
                if (target.HasCensus && signature == target.Census) return;
                target.HasCensus = true;
                target.Census = signature;
                omitted += skipped;
                for (int phase = 0; phase < phases.Length; phase++)
                {
                    var entries = phases[phase];
                    for (int i = 0; i < Math.Min(entries.Count, MaxPatchesPerPhase); i++)
                    {
                        var patch = entries[i];
                        if (patch.owner == Owner) continue;
                        RecordPatch(target, patch, phase + 1);
                    }
                }
            }
            catch (Exception)
            {
                omitted++;
                recorder.Emit("hook_status", target.Name, tag: "census-failed");
            }
        }

        private void RecordPatch(Target target, Patch patch, int phase)
        {
            long id = recorder.NextId();
            recorder.Emit("patch", target.Name, id, a: patch.priority, b: patch.index, c: phase,
                tag: MetadataLabel(patch.owner));
            var method = patch.PatchMethod;
            if (method != null)
                recorder.Emit("patch_method", target.Name, id, tag: MetadataLabel(method.DeclaringType?.Name + "." + method.Name));
            EmitOrdering(target, id, patch.before, "patch_before");
            EmitOrdering(target, id, patch.after, "patch_after");
        }

        private void EmitOrdering(Target target, long id, string[] owners, string kind)
        {
            if (owners == null) return;
            omitted += Math.Max(0, owners.Length - 8);
            for (int i = 0; i < Math.Min(owners.Length, 8); i++)
                recorder.Emit(kind, target.Name, id, tag: MetadataLabel(owners[i]));
        }

        private static string MetadataLabel(string value)
        {
            if (string.IsNullOrEmpty(value)) return "unknown";
            int size = Math.Min(value.Length, 128);
            char[] clean = new char[size];
            for (int index = 0; index < size; index++)
            {
                char c = value[index];
                clean[index] = (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
                    c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') ? c : '_';
            }
            return new string(clean);
        }

        internal void BeginStop()
        {
            if (disposed) return;
            disposed = true;
            if (ReferenceEquals(active, this))
            {
                active = null;
                GameplayActivity.Hooks(GameplayFamily.None, GameplayFamily.None);
            }
        }

        internal bool TickCleanup()
        {
            if (!disposed || installed.Count == 0) return disposed;
            int index = installed.Count - 1;
            MethodBase method = installed[index];
            try { harmony.Unpatch(method, HarmonyPatchType.All, Owner); }
            catch (Exception)
            {
                failures++;
                recorder.Emit("hook_status", targets[method].Name, tag: "unpatch-failed");
                // The observer remains gated even when Harmony cannot remove a wrapper.
            }
            installed.RemoveAt(index);
            if (installed.Count != 0) return false;
            ReportHealth();
            return true;
        }

        public void Dispose()
        {
            BeginStop();
            while (!TickCleanup()) { }
        }
    }
}
