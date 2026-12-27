using System;
using System.Collections.Generic;
using System.Threading;

namespace PlanetCrafterPlayerSync
{
    [Serializable]
    internal class ModDiagnosticsSnapshot
    {
        public int version = 1;
        public int loaded, unknown, dropped, queueWatchdog, queueEmpty, miningTimeout;
        public ModDiagnosticsSource[] sources;
    }

    [Serializable]
    internal sealed class ModDiagnosticsRuntimeSnapshot : ModDiagnosticsSnapshot
    {
        public readonly RuntimeModSnapshot runtimeChanges;

        internal ModDiagnosticsRuntimeSnapshot(ModDiagnosticsSnapshot baseline, RuntimeModSnapshot runtimeChanges)
        {
            version = baseline.version;
            loaded = baseline.loaded;
            unknown = baseline.unknown;
            dropped = baseline.dropped;
            queueWatchdog = baseline.queueWatchdog;
            queueEmpty = baseline.queueEmpty;
            miningTimeout = baseline.miningTimeout;
            sources = baseline.sources;
            this.runtimeChanges = runtimeChanges;
        }
    }

    [Serializable]
    internal sealed class ModDroneCargoSnapshot : ModDiagnosticsSnapshot
    {
        public readonly int droneCargoDestroyed;

        internal ModDroneCargoSnapshot(int count)
        {
            droneCargoDestroyed = count;
            sources = Array.Empty<ModDiagnosticsSource>();
        }
    }

    [Serializable]
    internal sealed class ModDiagnosticsSource
    {
        public string source;
        public int debug, info, message, warning, error, fatal;
    }

    // These flags match BepInEx 5 LogLevel. The counter and wire types do
    // not reference BepInEx or Unity, so the delivery tests can exercise them.
    internal enum ModDiagnosticLevel { Fatal = 1, Error = 2, Warning = 4, Message = 8, Info = 16, Debug = 32 }

    internal readonly struct ModDiagnosticIncidents
    {
        internal readonly long Errors;
        internal readonly int QueueWatchdog, MiningTimeout;
        internal bool HasWarnings => QueueWatchdog > 0 || MiningTimeout > 0;

        internal ModDiagnosticIncidents(long errors, int queueWatchdog, int miningTimeout)
        {
            Errors = errors;
            QueueWatchdog = queueWatchdog;
            MiningTimeout = miningTimeout;
        }

        // Standalone warnings include only newly observed issue counters.
        // They cannot carry evidence from an earlier or cancelled error.
        internal ModDiagnosticsSnapshot WarningReport()
        {
            var sources = new List<ModDiagnosticsSource>(2);
            if (QueueWatchdog > 0)
                sources.Add(new ModDiagnosticsSource { source = "Inventory Stacking", warning = QueueWatchdog });
            if (MiningTimeout > 0)
                sources.Add(new ModDiagnosticsSource { source = "Guest Inventory Guard", warning = MiningTimeout });
            return new ModDiagnosticsSnapshot
            {
                queueWatchdog = QueueWatchdog,
                miningTimeout = MiningTimeout,
                sources = sources.ToArray()
            };
        }
    }

    // Runs on the Unity thread. Batch creation uses independent counter
    // deltas, a short overlap window and a per-run send limit.
    internal sealed class ModDiagnosticWarningSchedule
    {
        private const double CollectSeconds = 15;
        private const double CooldownSeconds = 120;
        private const int AttemptLimit = 4;
        private ModDiagnosticIncidents covered;
        private double suppressUntil, due, nextAttempt;
        internal int Attempts { get; private set; }
        internal long Suppressed { get; private set; }

        internal void ResetCapture()
        {
            covered = default;
            suppressUntil = 0;
            due = 0;
        }

        internal void SuppressOverlap(double now, ModDiagnosticIncidents current)
        {
            Skip(current);
            suppressUntil = now + CollectSeconds;
        }

        internal ModDiagnosticIncidents? TryReserve(double now, ModDiagnosticIncidents current, bool ready)
        {
            if (current.Errors != covered.Errors) SuppressOverlap(now, current);
            var delta = new ModDiagnosticIncidents(current.Errors,
                current.QueueWatchdog - covered.QueueWatchdog, current.MiningTimeout - covered.MiningTimeout);
            if (!delta.HasWarnings) return null;
            if (now < suppressUntil || Attempts >= AttemptLimit)
            {
                Skip(current);
                return null;
            }
            if (due == 0) due = now + CollectSeconds;
            if (!ready || now < due || now < nextAttempt) return null;
            Attempts++;
            nextAttempt = now + CooldownSeconds;
            covered = current;
            due = 0;
            return delta;
        }

        private void Skip(ModDiagnosticIncidents current)
        {
            Suppressed += current.QueueWatchdog - covered.QueueWatchdog + current.MiningTimeout - covered.MiningTimeout;
            covered = current;
            due = 0;
        }
    }

    // Cargo events share the warning delivery worker and its pacing.
    // Ordinary errors do not include the cargo count or resolve its delta.
    internal sealed class ModDroneCargoSchedule
    {
        private const double CollectSeconds = 15;
        private const double CooldownSeconds = 120;
        private const int AttemptLimit = 4;
        private int covered;
        private double suppressUntil, due, nextAttempt;
        internal int Attempts { get; private set; }
        internal long Suppressed { get; private set; }

        internal void ResetCapture(int lastCount)
        {
            Suppress(lastCount);
            covered = 0;
            suppressUntil = 0;
        }

        internal void SuppressOverlap(double now, int current)
        {
            Suppress(current);
            suppressUntil = now + CollectSeconds;
        }

        internal int Pending(int current) => Math.Max(0, current - covered);

        internal int Reserve(double now, int current, bool ready)
        {
            int delta = Pending(current);
            if (delta == 0) return 0;
            if (now < suppressUntil || Attempts >= AttemptLimit)
            {
                Suppress(current);
                return 0;
            }
            if (due == 0) due = now + CollectSeconds;
            if (!ready || now < due || now < nextAttempt) return 0;
            Attempts++;
            nextAttempt = now + CooldownSeconds;
            covered = current;
            due = 0;
            return delta;
        }

        private void Suppress(int current)
        {
            Suppressed += Pending(current);
            covered = Math.Max(covered, current);
            due = 0;
        }
    }

    // Each uninterrupted opt-in has its own instance. Threads already in a
    // log callback can finish against the old instance without leaking into
    // the next capture. Only fixed labels and bounded counts reach the wire.
    internal sealed class ModDiagnosticsCapture
    {
        internal const int CounterLimit = 1000000;
        internal const int LoadedLimit = 128;
        internal const string WarningReportMod = "Player Sync Mod Diagnostics";
        internal const string WarningReportSummary = "Mod diagnostics detected a guest inventory callback issue.";
        internal const string DroneCargoReportMod = "Player Sync Logistics Diagnostics";
        internal const string DroneCargoReportSummary = "Drone cargo was removed from the world after a delivery task ended before unloading.";
        private static readonly string[] Labels =
        {
            "Other", "BepInEx", "Unity", "HarmonyX",
            "AutoMine", "BuildRestrictionTweaks", "Craft From Containers", "Quick Store", "Resource Scan",
            "Spawn Object", "Storage Customization", "Spiral Staircase", "Inventory Stacking", "Teleport Tablet",
            "Extra Arm Length", "Death Beacon", "zARCHITECT", "(Build) Freehand Placement", "Equipment Extend",
            "Item Finder", "Machine Outputs", "Recycle Trade", "Half Foundations", "Player Beacon",
            "Guest Inventory Guard", "Inventory Layout", "Launch Clearance", "Meteor Pickup", "ModConfMenu",
            "PlanetCrafter Player Sync", "Rover Gears", "Building Upgrade", "Quartz Extractors", "T2 Vault Storage",
            "AutoCrafter Limits Reworked", "Total Tokens", "CorridorsExtended", "Storage Crate Free Placement",
            "Quick Stash Nearby", "Base Storage Search & Pull", "Architect Preview Guard", "Storage Limits",
            "Copy Building", "HUD Metrics", "Trade Rocket Stacks"
        };
        private static readonly Dictionary<string, int> Known = KnownSources();
        private static readonly string[] RuntimeOnlyLabels =
        {
            "Functional Vending Machine", "Interplanetary Inventory Viewer", "Celestial Cycle",
            "Field Terminal", "Save Keeper", "Warning Sounds", "Weather Impact"
        };
        private readonly int[,] counts = new int[Labels.Length, 6];
        private readonly Dictionary<(string, string), ModDiagnosticsSnapshot> reportSnapshots =
            new Dictionary<(string, string), ModDiagnosticsSnapshot>();
        private readonly object reportsGate = new object();
        internal readonly ModFailureCapture Failures = new ModFailureCapture();
        private long dropped, errors, droneCargoDropped;
        private int loaded, mapped, unknown, queueWatchdog, queueEmpty, miningTimeout, droneCargoDestroyed;
        private ulong activeLabels = CoreLabels;

        // Each mask bit authorizes one of the compiled labels. Core sources
        // also include the bridge itself, whose own audit log is excluded.
        private static readonly ulong CoreLabels = 15UL | LabelBit("PlanetCrafter Player Sync");

        private static Dictionary<string, int> KnownSources()
        {
            var result = new Dictionary<string, int>(StringComparer.OrdinalIgnoreCase);
            for (int i = 1; i < Labels.Length; i++)
                result.Add(Labels[i], i);
            result.Add("Unity Log", result["Unity"]);
            result.Add("ModConfMenu.Patcher.Be5", result["ModConfMenu"]);
            return result;
        }

        internal static ulong LabelBit(string name) =>
            name != null && name.Length <= 64 && Known.TryGetValue(name, out int index) ? 1UL << index : 0;

        internal static string CanonicalLabel(string name) =>
            name != null && name.Length <= 64 && Known.TryGetValue(name, out int index) ? Labels[index] : "Other";

        internal static string RuntimeLabel(string name)
        {
            if (name == null || name.Length > 64) return null;
            if (Known.TryGetValue(name, out int index) && index >= 4) return Labels[index];
            return Array.Find(RuntimeOnlyLabels, label => string.Equals(name, label, StringComparison.OrdinalIgnoreCase));
        }

        internal void RecordFailure(ModFailureCategory category, string source, string version, string reason,
            string stage, int count = 1, long firstAt = 0)
        {
            long utc = firstAt > 0 ? firstAt : DateTimeOffset.UtcNow.ToUnixTimeSeconds();
            if (!Failures.Record(category, source, version, reason, stage, count, utc))
                CountDropped();
        }

        internal bool IsKnown(string name) => (Volatile.Read(ref activeLabels) & LabelBit(name)) != 0;

        internal string AutomaticSummary(string source, bool fatal)
        {
            if (IsKnown(source)) return null;
            return fatal ? "A mod with an unrecognized log source reported a fatal error."
                : "A mod with an unrecognized log source reported an error.";
        }

        // Unity supplies only a count and resolved mask, computed from
        // loaded metadata on its own thread. Unknown names are discarded.
        internal void SetLoaded(int count, ulong uniqueLabels)
        {
            Volatile.Write(ref activeLabels, uniqueLabels | CoreLabels);
            Volatile.Write(ref loaded, Math.Min(LoadedLimit, Math.Max(0, count)));
            int known = 0;
            for (; uniqueLabels != 0; uniqueLabels &= uniqueLabels - 1) known++;
            Volatile.Write(ref mapped, known);
        }

        internal long ErrorSequence => Interlocked.Read(ref errors);
        internal ModDiagnosticIncidents ReadIncidents()
        {
            int watchdog = Volatile.Read(ref queueWatchdog);
            int timeout = Volatile.Read(ref miningTimeout);
            // Read this last so an error concurrent with either count
            // suppresses the selected interval as well.
            return new ModDiagnosticIncidents(ErrorSequence, watchdog, timeout);
        }
        internal int Loaded => Volatile.Read(ref loaded);
        internal int Mapped => Volatile.Read(ref mapped);
        internal int Unknown => Volatile.Read(ref unknown);
        internal long Dropped => Interlocked.Read(ref dropped);
        internal int DroneCargoDestroyed => Volatile.Read(ref droneCargoDestroyed);
        internal long DroneCargoDropped => Interlocked.Read(ref droneCargoDropped);

        internal void RecordDroneCargoDestroyed()
        {
            if (!TryIncrement(ref droneCargoDestroyed))
                Interlocked.Increment(ref droneCargoDropped);
        }

        internal int ReportingSources
        {
            get
            {
                int observed = 0;
                for (int i = 0; i < Labels.Length; i++)
                    for (int level = 0; level < 6; level++)
                        if (Volatile.Read(ref counts[i, level]) != 0)
                        {
                            observed++;
                            break;
                        }
                return observed;
            }
        }

        internal void Record(string name, ModDiagnosticLevel level, string text)
        {
            int levelIndex;
            switch (level)
            {
                case ModDiagnosticLevel.Debug: levelIndex = 0; break;
                case ModDiagnosticLevel.Info: levelIndex = 1; break;
                case ModDiagnosticLevel.Message: levelIndex = 2; break;
                case ModDiagnosticLevel.Warning: levelIndex = 3; break;
                case ModDiagnosticLevel.Error: levelIndex = 4; break;
                case ModDiagnosticLevel.Fatal: levelIndex = 5; break;
                default: CountDropped(); return;
            }
            if (levelIndex >= 4) Interlocked.Increment(ref errors);
            int index = 0;
            if (name != null && name.Length <= 64 && Known.TryGetValue(name, out int known) &&
                (Volatile.Read(ref activeLabels) & (1UL << known)) != 0)
                index = known;
            if (!TryIncrement(ref counts[index, levelIndex]))
            {
                CountDropped();
                return;
            }
            if (index == 0)
            {
                TryIncrement(ref unknown);
                return;
            }
            if (string.IsNullOrEmpty(text)) return;
            switch (Labels[index])
            {
                case "Inventory Stacking" when level == ModDiagnosticLevel.Warning &&
                    text.StartsWith("[QueueWatchdog] InventoriesHandler._callbackAddOrRemoveQueue ", StringComparison.Ordinal):
                    TryIncrement(ref queueWatchdog);
                    break;
                case "Unity" when levelIndex >= 4 &&
                    text.StartsWith("InvalidOperationException: Queue empty.", StringComparison.Ordinal) &&
                    text.Length <= 8192 && text.IndexOf("AddOrRemoveItemClientRpc", StringComparison.Ordinal) >= 0:
                    TryIncrement(ref queueEmpty);
                    break;
                case "Guest Inventory Guard" when level == ModDiagnosticLevel.Warning &&
                    text.StartsWith("Mining request timed out.", StringComparison.Ordinal):
                    TryIncrement(ref miningTimeout);
                    break;
            }
        }

        internal void CountDropped() => Interlocked.Increment(ref dropped);

        private static bool TryIncrement(ref int counter)
        {
            int previous = Volatile.Read(ref counter);
            for (int retry = 0; retry < 4 && previous < CounterLimit; retry++)
            {
                int last = Interlocked.CompareExchange(ref counter, previous + 1, previous);
                if (last == previous) return true;
                previous = last;
            }
            return false;
        }

        // Called on the delivery worker. Only the first ordinary alert for a
        // key gets a fresh snapshot. Quiet repeats reuse that snapshot,
        // keeping the report body stable for grouping and idempotency.
        internal ModDiagnosticsSnapshot ForError(ErrorPreview preview, bool first) =>
            ForError(preview.Group.Mod, preview.Group.Summary, first);

        internal ModDiagnosticsSnapshot ForError(string mod, string summary, bool first)
        {
            lock (reportsGate)
            {
                var key = (mod, summary);
                if (reportSnapshots.TryGetValue(key, out var previous)) return previous;
                if (!first || reportSnapshots.Count >= ErrorPromptPolicy<ErrorPreview>.QuietCapacity) return null;
                var snapshot = Freeze();
                reportSnapshots.Add(key, snapshot);
                return snapshot;
            }
        }

        internal ModDiagnosticsSnapshot Freeze()
        {
            var rows = new List<ModDiagnosticsSource>(Labels.Length);
            for (int i = 0; i < Labels.Length; i++)
            {
                int debug = Volatile.Read(ref counts[i, 0]);
                int info = Volatile.Read(ref counts[i, 1]);
                int message = Volatile.Read(ref counts[i, 2]);
                int warning = Volatile.Read(ref counts[i, 3]);
                int error = Volatile.Read(ref counts[i, 4]);
                int fatal = Volatile.Read(ref counts[i, 5]);
                if (debug + info + message + warning + error + fatal == 0) continue;
                rows.Add(new ModDiagnosticsSource
                {
                    source = Labels[i], debug = debug, info = info, message = message,
                    warning = warning, error = error, fatal = fatal
                });
            }
            return new ModDiagnosticsSnapshot
            {
                loaded = Loaded,
                unknown = Unknown,
                dropped = (int)Math.Min(CounterLimit, Dropped),
                queueWatchdog = Volatile.Read(ref queueWatchdog),
                queueEmpty = Volatile.Read(ref queueEmpty),
                miningTimeout = Volatile.Read(ref miningTimeout),
                sources = rows.ToArray()
            };
        }
    }
}
