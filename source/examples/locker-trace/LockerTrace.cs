using System;
using System.Diagnostics;
using System.Linq;
using System.Reflection;
using System.Threading;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using PlanetCrafterPlayerSync;

namespace PlayerSyncExamples
{
    public sealed class LockerTrace : IPlayerSyncRepairModule
    {
        private const string Owner = "local.planetcrafter.playersync.locker-trace";
        private const string Target = "com.frozenshtoldts.inventorystacking";
        private const string TargetVersion = "2.0.7";
        private const string TargetHash = "72d47d883099f72d7c13a6b4359aa9305f4e546c81bd6b626353ba6e770de184";

        private static readonly MethodInfo Deconstruct = typeof(ActionDeconstructible).GetMethod(
            "Deconstruct", BindingFlags.Instance | BindingFlags.NonPublic | BindingFlags.DeclaredOnly,
            null, Type.EmptyTypes, null);
        private static readonly MethodInfo BeforeMethod = Hook(nameof(Before));
        private static readonly MethodInfo AfterMethod = Hook(nameof(After));
        private static readonly MethodInfo CompleteMethod = Hook(nameof(Complete));

        private static Observations active;
        private Observations observations;
        private Harmony harmony;

        public void Apply(PlayerSyncRepairContext target)
        {
            if (!string.Equals(target.PluginId, Target, StringComparison.OrdinalIgnoreCase) ||
                target.Version != TargetVersion || target.SHA256 != TargetHash ||
                Deconstruct == null || Deconstruct.ReturnType != typeof(void))
                throw new InvalidOperationException("Locker trace requires its reviewed Inventory Stacking build and game signature.");
            if (Volatile.Read(ref active) != null || HasOwnerPatch())
                throw new InvalidOperationException("Locker trace already owns a deconstruction hook.");

            harmony = new Harmony(Owner);
            harmony.Patch(Deconstruct,
                prefix: new HarmonyMethod(BeforeMethod) { priority = Priority.First },
                postfix: new HarmonyMethod(AfterMethod) { priority = Priority.Last },
                finalizer: new HarmonyMethod(CompleteMethod) { priority = Priority.Last });
            observations = new Observations();
            Volatile.Write(ref active, observations);
            observations.Start();
        }

        public bool VerifyApplied(PlayerSyncRepairContext target)
        {
            var patches = Harmony.GetPatchInfo(Deconstruct);
            return observations != null && ReferenceEquals(Volatile.Read(ref active), observations) &&
                patches != null && CountHooks(patches.Prefixes, BeforeMethod) == 1 &&
                CountHooks(patches.Postfixes, AfterMethod) == 1 &&
                CountHooks(patches.Finalizers, CompleteMethod) == 1 &&
                patches.Transpilers.All(patch => patch.owner != Owner);
        }

        public void Undo(PlayerSyncRepairContext target)
        {
            if (observations != null)
            {
                Interlocked.CompareExchange(ref active, null, observations);
                observations.Dispose();
                observations = null;
            }
            if (harmony != null)
            {
                harmony.Unpatch(Deconstruct, HarmonyPatchType.All, Owner);
                harmony = null;
            }
        }

        public bool VerifyUndone(PlayerSyncRepairContext target) =>
            observations == null && harmony == null && !HasOwnerPatch();

        private static MethodInfo Hook(string name) =>
            typeof(LockerTrace).GetMethod(name, BindingFlags.Static | BindingFlags.NonPublic);

        private static int CountHooks(System.Collections.Generic.IEnumerable<Patch> patches, MethodInfo method)
        {
            var owned = patches.Where(patch => patch.owner == Owner).ToArray();
            return owned.All(patch => patch.PatchMethod == method) ? owned.Length : -1;
        }

        private static bool HasOwnerPatch() =>
            Deconstruct != null && (Harmony.GetPatchInfo(Deconstruct)?.Owners.Contains(Owner) ?? false);

        private static void Before(ActionDeconstructible __instance, out Observations __state)
        {
            __state = null;
            var current = Volatile.Read(ref active);
            if (current == null)
                return;
            try
            {
                var root = __instance.gameObjectRoot;
                if (!root)
                    return;
                string name = root.name;
                if (name != "Container2(Clone)" && name != "Container2")
                    return;
                __state = current;
                Interlocked.Increment(ref current.entered);
            }
            catch (Exception)
            {
                Interlocked.Increment(ref current.inspectionFailures);
            }
        }

        private static void After(Observations __state)
        {
            if (__state != null)
                Interlocked.Increment(ref __state.postfix);
        }

        // A void finalizer observes the exception and leaves propagation unchanged.
        private static void Complete(Observations __state, Exception __exception)
        {
            if (__state == null)
                return;
            if (__exception != null)
                Interlocked.Increment(ref __state.exceptions);
            Interlocked.Increment(ref __state.finished);
        }

        private sealed class Observations : IDisposable
        {
            private const int PeriodMs = 1000;
            private readonly ManualLogSource log = Logger.CreateLogSource("Player Sync Locker Trace");
            private Timer timer;
            private int stopped, reporting;
            private long skippedReports, reportFailures, firstPendingAt;
            private string lastReport;

            internal long entered, postfix, finished, exceptions, inspectionFailures;

            internal void Start()
            {
                timer = new Timer(Report, null, 0, PeriodMs);
            }

            private void Report(object unused)
            {
                if (Volatile.Read(ref stopped) != 0)
                    return;
                if (Interlocked.Exchange(ref reporting, 1) != 0)
                {
                    Interlocked.Increment(ref skippedReports);
                    return;
                }

                try
                {
                    long exited = Interlocked.Read(ref finished);
                    long after = Interlocked.Read(ref postfix);
                    long before = Interlocked.Read(ref entered);
                    bool pending = before > exited;
                    long now = Stopwatch.GetTimestamp();
                    if (pending && firstPendingAt == 0)
                        firstPendingAt = now;
                    if (!pending)
                        firstPendingAt = 0;
                    bool stalled = pending && now - firstPendingAt >= 2 * Stopwatch.Frequency;
                    string message = $"entered={before} postfix={after} finished={exited} " +
                        $"exceptions={Interlocked.Read(ref exceptions)} " +
                        $"inspectionFailures={Interlocked.Read(ref inspectionFailures)} " +
                        $"reportOverlaps={Interlocked.Read(ref skippedReports)} reportsFailed={reportFailures} " +
                        $"pending={pending} stalled={stalled}";
                    if (message != lastReport && Volatile.Read(ref stopped) == 0)
                    {
                        log.LogInfo(message);
                        lastReport = message;
                    }
                }
                catch (Exception)
                {
                    reportFailures++;
                }
                finally
                {
                    Volatile.Write(ref reporting, 0);
                }
            }

            public void Dispose()
            {
                Volatile.Write(ref stopped, 1);
                timer?.Dispose();
                Logger.Sources.Remove(log);
            }
        }
    }
}
