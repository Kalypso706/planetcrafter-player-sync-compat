using System;
using System.Collections.Concurrent;
using System.Threading;

namespace PlanetCrafterPlayerSync
{
    internal enum LiveRepairFingerprint
    {
        CallbackEmpty,
        DestroyedGhost,
        DestroyedPrefetch,
        ManualMiningConflict,
        FontMissingColor,
        StorageDisplayRefresh,
        DroneCargoDestroyed,
        InventoryGridEmpty,
        Unknown
    }

    internal readonly struct LiveRepairObservation
    {
        internal readonly long Generation;
        internal readonly LiveRepairFingerprint Fingerprint;

        internal LiveRepairObservation(long generation, LiveRepairFingerprint fingerprint)
        {
            Generation = generation;
            Fingerprint = fingerprint;
        }
    }

    // Fixed categories cross the log-thread boundary. A flood cannot queue
    // more than 128 observations or make the Unity thread drain them all.
    internal sealed class LiveRepairSignals
    {
        internal const int Capacity = 128;
        private const int TextLimit = 8192;
        private const string MissingFontColor = "Material 'TextMeshPro/Mobile/Distance Field' with Shader " +
            "'TextMeshPro/Mobile/Distance Field' doesn't have a color property '_Color'";
        private const string StorageIterator =
            "StorageCustomization.BepInExPlugin+InventoryDisplayer_TrueRefreshContent_Patch+<WaitAndFixDisplay>d__1";
        private const string StorageMoveNext = StorageIterator + ".MoveNext";
        private const string StorageMoveNextWrapper = StorageIterator + ".DMD<" + StorageIterator + "::MoveNext>";
        private const string EmptyGridError = "UnityException: Transform child out of bounds";
        private const string EmptyGridIterator = "SpaceCraft.InventoryDisplayer+<UpdateUiAfterAFrame>d__33.MoveNext";
        internal static readonly string[] Fingerprints =
            { "inventory-callback-empty", "architect-ghost-destroyed", "inventory-prefetch-destroyed",
              "manual-mining-key-conflict", "font-missing-color", "storage-display-refresh", "drone-cargo-destroyed",
              "inventory-grid-empty", "unknown" };
        private readonly ConcurrentQueue<LiveRepairObservation> queue = new ConcurrentQueue<LiveRepairObservation>();
        private long generation, dropped;
        private int used;

        internal long Dropped => Interlocked.Read(ref dropped);
        internal void NoteDropped() => Interlocked.Increment(ref dropped);
        internal static bool KnownFingerprint(string fingerprint) =>
            fingerprint != "unknown" && Array.IndexOf(Fingerprints, fingerprint) >= 0;
        internal void SetGeneration(long value) => Volatile.Write(ref generation, value);

        internal void Observe(string source, string text)
        {
            if (Reserve(out long observed))
                queue.Enqueue(new LiveRepairObservation(observed, Classify(source, text)));
        }

        // Only the typed cargo observer can emit this incident. The log
        // classifier has no route for it.
        internal void ObserveDroneCargoDestroyed()
        {
            if (Reserve(out long observed))
                queue.Enqueue(new LiveRepairObservation(observed, LiveRepairFingerprint.DroneCargoDestroyed));
        }

        private bool Reserve(out long observed)
        {
            observed = Volatile.Read(ref generation);
            if (Interlocked.Increment(ref used) <= Capacity)
                return true;
            Interlocked.Decrement(ref used);
            NoteDropped();
            return false;
        }

        internal bool TryRead(out LiveRepairObservation observation)
        {
            if (!queue.TryDequeue(out observation)) return false;
            Interlocked.Decrement(ref used);
            return true;
        }

        internal static LiveRepairFingerprint Classify(string source, string text)
        {
            if ((source != "Unity Log" && source != "Unity") || string.IsNullOrEmpty(text))
                return LiveRepairFingerprint.Unknown;

            if (text == MissingFontColor ||
                (text.StartsWith(MissingFontColor, StringComparison.Ordinal) &&
                 (text[MissingFontColor.Length] == '\r' || text[MissingFontColor.Length] == '\n')))
                return LiveRepairFingerprint.FontMissingColor;

            if (text.StartsWith("InvalidOperationException: Queue empty.", StringComparison.Ordinal) &&
                Anchor(text, "System.Collections.Generic.Queue") &&
                (Anchor(text, "SpaceCraft.InventoriesHandler::AddOrRemoveItemClientRpc") ||
                 Anchor(text, "SpaceCraft.InventoriesHandler.AddOrRemoveItemClientRpc") ||
                 Anchor(text, "SpaceCraft.InventoriesHandler:AddOrRemoveItemClientRpc")))
                return LiveRepairFingerprint.CallbackEmpty;

            if (text.StartsWith(EmptyGridError, StringComparison.Ordinal) && EmptyGridTrace(text))
                return LiveRepairFingerprint.InventoryGridEmpty;

            if (!text.StartsWith("NullReferenceException:", StringComparison.Ordinal) &&
                !text.StartsWith("MissingReferenceException:", StringComparison.Ordinal))
                return LiveRepairFingerprint.Unknown;

            if (Anchor(text, "ARCHITECT.StructuredDeployment.ReflectionHelper.GetGhostGameObject") &&
                Anchor(text, "ARCHITECT.StructuredDeployment.DeploymentManager.IsPanelConstrained"))
                return LiveRepairFingerprint.DestroyedGhost;
            if (Anchor(text, "PlanetCrafterInventoryStacking.InventoryPatches.PrefetchNearbyContainerInventories") &&
                Anchor(text, "RemoteCraftPrefetchLoop"))
                return LiveRepairFingerprint.DestroyedPrefetch;
            if (Frame(text, "UnityEngine.SetupCoroutine.InvokeMoveNext") &&
                (Frame(text, StorageMoveNext) || Frame(text, StorageMoveNextWrapper)))
                return LiveRepairFingerprint.StorageDisplayRefresh;
            return LiveRepairFingerprint.Unknown;
        }

        private static bool EmptyGridTrace(string text)
        {
            int limit = Math.Min(text.Length, TextLimit), cursor = 0;
            if (!TakeExactLine(text, ref cursor, limit, EmptyGridError)) return false;
            TakeExactLine(text, ref cursor, limit, "Stack trace:");
            TakeNativeFrame(text, ref cursor, limit,
                "(wrapper managed-to-native) UnityEngine.Transform.GetChild_Injected", "intptr,int");
            return TakeNativeFrame(text, ref cursor, limit, "UnityEngine.Transform.GetChild", "System.Int32 index") &&
                TakeNativeFrame(text, ref cursor, limit, EmptyGridIterator, "");
        }

        private static bool TakeExactLine(string text, ref int cursor, int limit, string line)
        {
            int end = FindLineEnd(text, cursor, limit, out int next);
            if (end - cursor != line.Length || !StartsAt(text, cursor, end, line)) return false;
            cursor = next;
            return true;
        }

        private static bool TakeNativeFrame(string text, ref int cursor, int limit, string name, string arguments)
        {
            int end = FindLineEnd(text, cursor, limit, out int next);
            if (end < 0) return false;
            int start = cursor;
            SkipHorizontalSpace(text, ref start, end);
            if (StartsAt(text, start, end, "at ") || StartsAt(text, start, end, "at\t"))
            {
                start += 3;
                SkipHorizontalSpace(text, ref start, end);
            }
            if (!StartsAt(text, start, end, name)) return false;
            start += name.Length;
            SkipHorizontalSpace(text, ref start, end);
            if (start >= end || text[start++] != '(' || !StartsAt(text, start, end, arguments)) return false;
            start += arguments.Length;
            if (start >= end || text[start++] != ')') return false;
            SkipHorizontalSpace(text, ref start, end);
            if (start < end && text[start] != '[' && !StartsAt(text, start, end, "(at ")) return false;
            cursor = next;
            return true;
        }

        private static int FindLineEnd(string text, int start, int limit, out int next)
        {
            int end = text.IndexOf('\n', start, limit - start);
            next = end < 0 ? limit : end + 1;
            if (end < 0)
            {
                if (limit < text.Length) return -1;
                end = limit;
            }
            return end > start && text[end - 1] == '\r' ? end - 1 : end;
        }

        private static bool Frame(string text, string name)
        {
            int limit = Math.Min(text.Length, TextLimit);
            for (int at = text.IndexOf('\n', 0, limit); at >= 0 && at + 1 < limit;)
            {
                int start = at + 1;
                at = text.IndexOf('\n', start, limit - start);
                int end = at < 0 ? limit : at;
                if (at < 0 && limit < text.Length) break;
                SkipHorizontalSpace(text, ref start, end);
                if (StartsAt(text, start, end, "at ") || StartsAt(text, start, end, "at\t"))
                {
                    start += 3;
                    SkipHorizontalSpace(text, ref start, end);
                }
                const string wrapper = "(wrapper dynamic-method) ";
                if (StartsAt(text, start, end, wrapper))
                {
                    start += wrapper.Length;
                    SkipHorizontalSpace(text, ref start, end);
                }
                if (!StartsAt(text, start, end, name)) continue;
                start += name.Length;
                SkipHorizontalSpace(text, ref start, end);
                if (start < end && text[start] == '(' && text.IndexOf(')', start, end - start) > start)
                    return true;
            }
            return false;
        }

        private static bool StartsAt(string text, int start, int end, string value) =>
            end - start >= value.Length && string.CompareOrdinal(text, start, value, 0, value.Length) == 0;

        private static void SkipHorizontalSpace(string text, ref int start, int end)
        {
            while (start < end && (text[start] == ' ' || text[start] == '\t')) start++;
        }

        private static bool Anchor(string text, string anchor) =>
            text.IndexOf(anchor, 0, Math.Min(text.Length, TextLimit), StringComparison.Ordinal) >= 0;
    }
}
