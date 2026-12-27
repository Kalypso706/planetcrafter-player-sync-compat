using System;
using System.Threading;

namespace PlanetCrafterPlayerSync
{
    internal enum ModFailureCategory { Inventory, SteamInvite }

    [Serializable]
    internal sealed class ModDiagnosticsFailure
    {
        public string category, source, version, reason, stage;
        public int count;
        public long at;
    }

    [Serializable]
    internal sealed class ModDiagnosticsFailureSnapshot : ModDiagnosticsSnapshot
    {
        public ModDiagnosticsFailure incident;
    }

    internal sealed class ModFailureObservation
    {
        internal readonly ModFailureCategory Category;
        internal readonly string Source, Version, Reason, Stage;
        internal readonly long At;
        private int count;

        internal ModFailureObservation(ModFailureCategory category, string source, string version,
            string reason, string stage, long at)
        {
            Category = category;
            Source = source;
            Version = version;
            Reason = reason;
            Stage = stage;
            At = at;
        }

        internal int Count => Math.Min(ModDiagnosticsCapture.CounterLimit, Volatile.Read(ref count));

        internal bool TryAdd(int occurrences)
        {
            int previous = Volatile.Read(ref count);
            for (int retries = 0; retries < 4; retries++)
            {
                int next = Math.Min(ModDiagnosticsCapture.CounterLimit, previous + occurrences);
                if (next == previous) return false;
                int observed = Interlocked.CompareExchange(ref count, next, previous);
                if (observed == previous) return true;
                previous = observed;
            }
            return false;
        }

        internal ModDiagnosticsFailureSnapshot Snapshot(int count) =>
            new ModDiagnosticsFailureSnapshot
            {
                sources = Array.Empty<ModDiagnosticsSource>(),
                incident = new ModDiagnosticsFailure
                {
                    category = Category == ModFailureCategory.Inventory ? "inventory" : "steamInvite",
                    source = Source, version = Version, stage = Stage, reason = Reason, count = count, at = At
                }
            };
    }

    // One immutable first observation per failure category. Direct taps
    // record outcomes here without logging or holding the game thread.
    internal sealed class ModFailureCapture
    {
        internal const string ReportMod = "Player Sync Incident Diagnostics";
        internal const string ReportSummary = "Player Sync encountered a multiplayer verification or invitation incident.";
        private const long RotateAfterSeconds = 600;
        private ModFailureObservation inventory, steam;
        private long recorded;

        internal long Recorded => Interlocked.Read(ref recorded);
        internal ModFailureObservation Inventory => Volatile.Read(ref inventory);
        internal ModFailureObservation Steam => Volatile.Read(ref steam);
        internal bool Current(ModFailureObservation incident) =>
            ReferenceEquals(incident, incident.Category == ModFailureCategory.Inventory ? Inventory : Steam);

        internal void Clear()
        {
            Interlocked.Exchange(ref inventory, null);
            Interlocked.Exchange(ref steam, null);
        }

        internal bool Record(ModFailureCategory category, string source, string version, string reason,
            string stage, int count, long utc)
        {
            if (count < 1 || count > ModDiagnosticsCapture.CounterLimit || utc < 1 || !ValidStage(category, stage))
                return false;
            ref ModFailureObservation target = ref (category == ModFailureCategory.Inventory ? ref inventory : ref steam);
            for (int retry = 0; retry < 4; retry++)
            {
                var observation = Volatile.Read(ref target);
                if (observation == null || utc - observation.At >= RotateAfterSeconds)
                {
                    string label = category == ModFailureCategory.SteamInvite
                        ? "PlanetCrafter Player Sync" : ModDiagnosticsCapture.CanonicalLabel(source);
                    string safeVersion = label == "Other" ? "" : BoundedVersion(version);
                    var first = new ModFailureObservation(category, label, safeVersion,
                        BoundedReason(category, reason), stage, utc);
                    if (Interlocked.CompareExchange(ref target, first, observation) != observation) continue;
                    observation = first;
                }
                bool added = observation.TryAdd(count);
                if (added) Interlocked.Add(ref recorded, count);
                return added;
            }
            return false;
        }

        private static string BoundedVersion(string raw) =>
            raw != null && raw.Length <= 23 && Version.TryParse(raw, out var version) &&
            version.Major <= 99999 && version.Minor <= 99999 && version.Build <= 99999 &&
            version.Revision <= 99999 ? version.ToString() : "";

        private static string BoundedReason(ModFailureCategory category, string reason)
        {
            switch (reason)
            {
                case "InvalidDataException": case "FileNotFoundException": case "DirectoryNotFoundException":
                case "UnauthorizedAccessException": case "IOException": case "InvalidOperationException":
                case "MissingMethodException": case "ArgumentException": case "CryptographicException":
                case "SecurityException": case "BadImageFormatException": case "FormatException":
                case "NotSupportedException": case "OverflowException": case "WebException": case "TimeoutException":
                    return reason;
                case "Unconfirmed": case "Skipped": case "Rejected": case "Timeout": case "UnsupportedDesktop":
                    if (category == ModFailureCategory.SteamInvite) return reason;
                    break;
            }
            return "OtherException";
        }

        private static bool ValidStage(ModFailureCategory category, string stage) =>
            category == ModFailureCategory.Inventory
                ? stage is "details" or "open" or "size" or "read" or "hash" or "changed" or "identity" or
                    "settings" or "capture" or "worker"
                : category == ModFailureCategory.SteamInvite &&
                    stage is "hookInstall" or "desktopPoll" or "nativeJoin" or "transport" or "timeout" or "send" or "stall";
    }

    internal sealed class ModFailureSchedule
    {
        private const double UpdateDelay = 120;
        private const int AttemptLimit = 3;
        private const long MaximumSendAge = 840;

        private sealed class Delivery
        {
            internal ModFailureObservation Incident;
            internal double Next;
            internal int AttemptedCount, Attempts;
        }

        private readonly Delivery inventory = new Delivery(), steam = new Delivery();
        internal long Attempts { get; private set; }
        internal long Expired { get; private set; }
        internal long Suppressed { get; private set; }

        internal void ResetCapture()
        {
            inventory.Incident = null;
            steam.Incident = null;
        }

        internal ModFailureObservation Reserve(ModFailureCapture capture, double now, long utc, out int count)
        {
            return Reserve(capture.Inventory, inventory, now, utc, first: true, out count) ??
                Reserve(capture.Steam, steam, now, utc, first: true, out count) ??
                Reserve(capture.Inventory, inventory, now, utc, first: false, out count) ??
                Reserve(capture.Steam, steam, now, utc, first: false, out count);
        }

        private ModFailureObservation Reserve(ModFailureObservation incident, Delivery delivery, double now, long utc,
            bool first, out int count)
        {
            count = 0;
            if (incident == null) return null;
            if (!ReferenceEquals(delivery.Incident, incident))
            {
                delivery.AttemptedCount = delivery.Attempts = 0;
                delivery.Incident = incident;
                delivery.Next = 0;
            }
            int current = incident.Count;
            if (current <= delivery.AttemptedCount) return null;
            if (utc - incident.At >= MaximumSendAge)
            {
                Expired += current - delivery.AttemptedCount;
                delivery.AttemptedCount = current;
                return null;
            }
            if (delivery.Attempts >= AttemptLimit)
            {
                Suppressed += current - delivery.AttemptedCount;
                delivery.AttemptedCount = current;
                return null;
            }
            if (first != (delivery.Attempts == 0) || now < delivery.Next)
                return null;
            delivery.Attempts++;
            delivery.Next = now + UpdateDelay;
            delivery.AttemptedCount = count = current;
            Attempts++;
            return incident;
        }
    }
}
