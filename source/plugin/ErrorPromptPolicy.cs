using System;
using System.Collections.Generic;
using System.Threading;

namespace PlanetCrafterPlayerSync
{
    internal readonly struct RawError : IEquatable<RawError>
    {
        internal readonly string Source;
        internal readonly string Text;
        internal readonly int Generation;
        internal readonly object Consent;
        internal readonly string AutomaticSummary;
        internal readonly GameplaySample Sample;
        internal readonly RuntimeModSnapshot Runtime;
        internal readonly long RuntimeAt;
        private readonly object distinction;

        internal RawError(string source, string text, int generation, object consent, bool complete,
            string automaticSummary = null, GameplaySample sample = default,
            RuntimeModSnapshot runtime = null, long runtimeAt = 0)
        {
            Source = source;
            Text = text;
            Generation = generation;
            Consent = consent;
            AutomaticSummary = automaticSummary;
            Sample = sample;
            Runtime = runtime;
            RuntimeAt = runtimeAt;
            // Bounded or synthesized input may hide differences in the original log records.
            distinction = complete ? null : new object();
        }

        public bool Equals(RawError other) =>
            Generation == other.Generation && ReferenceEquals(Consent, other.Consent) &&
            ReferenceEquals(distinction, other.distinction) && Source == other.Source && Text == other.Text &&
            AutomaticSummary == other.AutomaticSummary && Sample.Equals(other.Sample) &&
            ReferenceEquals(Runtime, other.Runtime);
    }

    // The FIFO topology is immutable after publication. Only distinct adds and
    // drains copy it. Repeats update their existing count with a CAS.
    internal sealed class ErrorCaptureBuffer<T>
    {
        private sealed class Bucket
        {
            internal readonly T Item;
            internal int Count = 1;

            internal Bucket(T item) => Item = item;
        }

        private Bucket[] pending = Array.Empty<Bucket>();
        private readonly int capacity;
        private int highWater;
        private long merged;

        internal ErrorCaptureBuffer(int capacity) => this.capacity = capacity;

        internal int HighWater => Volatile.Read(ref highWater);
        internal long Merged => Interlocked.Read(ref merged);

        internal bool TryEnqueue(T item)
        {
            Bucket newBucket = null;
            while (true)
            {
                var snapshot = Volatile.Read(ref pending);
                Bucket match = null;
                for (int i = snapshot.Length - 1; i >= 0; i--)
                {
                    if (!EqualityComparer<T>.Default.Equals(snapshot[i].Item, item)) continue;
                    match = snapshot[i];
                    break;
                }
                if (match != null)
                {
                    int before;
                    while ((before = Volatile.Read(ref match.Count)) > 0)
                    {
                        if (before == int.MaxValue) return false;
                        if (Interlocked.CompareExchange(ref match.Count, before + 1, before) != before) continue;
                        Interlocked.Increment(ref merged);
                        return true;
                    }
                    // The consumer sealed this bucket. Retry against the current FIFO.
                    continue;
                }
                if (snapshot.Length >= capacity)
                {
                    if (ReferenceEquals(snapshot, Volatile.Read(ref pending))) return false;
                    continue;
                }

                if (newBucket == null) newBucket = new Bucket(item);
                var next = new Bucket[snapshot.Length + 1];
                Array.Copy(snapshot, next, snapshot.Length);
                next[snapshot.Length] = newBucket;
                if (Interlocked.CompareExchange(ref pending, next, snapshot) != snapshot) continue;
                int peak;
                while (next.Length > (peak = Volatile.Read(ref highWater)) &&
                    Interlocked.CompareExchange(ref highWater, next.Length, peak) != peak) { }
                return true;
            }
        }

        internal bool TryDequeue(out T item, out int count)
        {
            while (true)
            {
                var snapshot = Volatile.Read(ref pending);
                if (snapshot.Length == 0)
                {
                    item = default;
                    count = 0;
                    return false;
                }
                var next = snapshot.Length == 1 ? Array.Empty<Bucket>() : new Bucket[snapshot.Length - 1];
                Array.Copy(snapshot, 1, next, 0, next.Length);
                if (Interlocked.CompareExchange(ref pending, next, snapshot) != snapshot) continue;
                item = snapshot[0].Item;
                // Seal after removal. A producer that found this bucket before
                // removal either increments before the seal or retries.
                count = Interlocked.Exchange(ref snapshot[0].Count, 0);
                return true;
            }
        }

        internal long DiscardPending()
        {
            long count = 0;
            foreach (var bucket in Interlocked.Exchange(ref pending, Array.Empty<Bucket>()))
                count += Interlocked.Exchange(ref bucket.Count, 0);
            return count;
        }
    }

    // Fixed labels for local observation. Raw hierarchy and asset paths stay
    // on the existing report path and receive its normal redaction.
    internal enum LifecycleError { None, InactiveNetworkContainer, InactiveTree, ConcaveCollider }

    internal static class LifecycleErrorObservation
    {
        private const string InactivePrefix = "Coroutine couldn't be started because the the game object '";
        private const string InactiveSuffix = "' is inactive!";
        internal const string InactiveNetworkContainer = InactivePrefix + "GroupNetworkContainer(Clone)" + InactiveSuffix;
        internal const string InactiveTree = InactivePrefix + "TreeRoot(Clone)" + InactiveSuffix;
        internal const string ConcaveCollider = "Concave Mesh Colliders are not supported when used with dynamic Rigidbody GameObjects.";

        internal static LifecycleError Classify(string source, string text)
        {
            if (source != "Unity Log" && source != "Unity") return LifecycleError.None;
            if (MatchesLine(text, InactiveNetworkContainer)) return LifecycleError.InactiveNetworkContainer;
            if (MatchesLine(text, InactiveTree)) return LifecycleError.InactiveTree;
            if (MatchesLine(text, ConcaveCollider)) return LifecycleError.ConcaveCollider;
            return LifecycleError.None;
        }

        private static bool MatchesLine(string text, string message) =>
            text.StartsWith(message, StringComparison.Ordinal) &&
            (text.Length == message.Length || text[message.Length] == '\r' || text[message.Length] == '\n');
    }

    // Only redacted keys and frozen previews reach this single-threaded policy.
    internal sealed class ErrorPromptPolicy<T>
    {
        internal const double DisplaySeconds = 5;
        internal const double MaximumWaitSeconds = 45;
        internal const double RepeatDeliverySeconds = 45;
        internal const double QuietDeliveryGapSeconds = 6;
        internal const double PromptGapSeconds = 2;
        internal const int PendingCapacity = 8;
        internal const int SeenCapacity = 512;
        internal const int QuietCapacity = 128;

        internal sealed class Entry
        {
            internal readonly (string Source, string Summary) Key;
            internal readonly (string Source, string Summary) Family;
            internal readonly T Preview;
            internal readonly double TimeReceived;
            internal double TimeShown = double.NaN;
            internal int Count;
            internal object Consent;

            internal bool CanAutoReport(object currentConsent, bool allowUndisplayed = false) =>
                Consent != null && ReferenceEquals(Consent, currentConsent) &&
                (allowUndisplayed || !double.IsNaN(TimeShown));

            internal Entry((string, string) key, (string, string) family, T preview, double timeReceived, int count)
            {
                Key = key;
                Family = family;
                Preview = preview;
                TimeReceived = timeReceived;
                Count = count;
            }
        }

        internal sealed class QuietBatch
        {
            internal readonly T Preview;
            internal readonly long Count;
            internal readonly object Consent;
            internal readonly bool HasDraft;

            internal QuietBatch(T preview, long count, object consent, bool hasDraft)
            {
                Preview = preview;
                Count = count;
                Consent = consent;
                HasDraft = hasDraft;
            }
        }

        private sealed class Repeat
        {
            internal T Preview;
            internal (string, string) Family;
            internal long Count;
            internal double Due;
            internal object Consent;
            internal bool HasDraft;
        }

        private readonly List<Entry> pending = new List<Entry>(PendingCapacity);
        private readonly Dictionary<(string, string), Entry> seen = new Dictionary<(string, string), Entry>();
        private readonly Dictionary<(string, string), Repeat> repeats = new Dictionary<(string, string), Repeat>();
        private Repeat delivering;
        private double nextPrompt, nextQuiet;

        internal Entry Current { get; private set; }
        internal long Coalesced, RepeatSuppressed, RepeatCoalesced, RepeatDraftCovered, Dropped, RepeatDropped;

        private static string Normalize(string value) =>
            string.Join(" ", value.Split((char[])null, StringSplitOptions.RemoveEmptyEntries)).ToLowerInvariant();

        private const string MeshPrefix = "runtimenavmeshbuilder: source mesh ";
        private const string MeshReason = " is skipped because it does not allow read access";
        // Redacted summaries cannot contain a NUL, so this marker is
        // distinguishable from a literal mesh name in an error.
        private const string MeshMarker = "\0";

        internal static bool IsMeshFamily((string Source, string Summary) family) =>
            (family.Source == "unity log" || family.Source == "unity") &&
            family.Summary.StartsWith(MeshPrefix + MeshMarker + MeshReason, StringComparison.Ordinal);

        internal static (string, string) FamilyFor(string source, string summary)
        {
            source = Normalize(source);
            summary = Normalize(summary);
            if ((source == "unity log" || source == "unity") && summary.StartsWith(MeshPrefix, StringComparison.Ordinal))
            {
                int end = summary.IndexOf(MeshReason, MeshPrefix.Length, StringComparison.Ordinal);
                if (end > MeshPrefix.Length && end - MeshPrefix.Length <= 128)
                {
                    bool simple = true;
                    for (int i = MeshPrefix.Length; i < end; i++)
                    {
                        char c = summary[i];
                        if ((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.')
                            continue;
                        simple = false;
                        break;
                    }
                    if (simple)
                        summary = MeshPrefix + MeshMarker + summary.Substring(end);
                }
            }
            return (source, summary);
        }

        internal void Record(string source, string summary, T preview, double now, int count, object consent = null)
        {
            var key = (source, summary);
            var family = FamilyFor(source, summary);
            if (Current != null && Current.Family.Equals(family))
            {
                RecordWithAlert(Current, key, preview, now, count, consent);
                return;
            }
            foreach (var entry in pending)
            {
                if (!entry.Family.Equals(family)) continue;
                RecordWithAlert(entry, key, preview, now, count, consent);
                return;
            }
            if (seen.ContainsKey(family))
            {
                RecordQuiet(key, family, preview, now, count, consent);
                return;
            }
            if (seen.Count >= SeenCapacity)
            {
                RecordQuiet(key, family, preview, now, count, null);
                return;
            }
            if (pending.Count >= PendingCapacity)
            {
                Dropped += count;
                return;
            }
            pending.Add(new Entry(key, family, preview, now, count) { Consent = consent });
            Coalesced += count - 1;
        }

        private void RecordWithAlert(Entry entry, (string, string) key, T preview, double now, int count, object consent)
        {
            if (!entry.Key.Equals(key))
            {
                RecordQuiet(key, entry.Family, preview, now, count, consent);
                return;
            }
            entry.Count = (int)Math.Min(int.MaxValue, (long)entry.Count + count);
            Coalesced += count;
        }

        private void RecordQuiet((string, string) key, (string, string) family, T preview, double now, int count, object consent)
        {
            RepeatSuppressed += count;
            if (!repeats.TryGetValue(key, out var repeat))
            {
                if (repeats.Count >= QuietCapacity)
                {
                    RepeatDropped += count;
                    return;
                }
                // Exact repeats keep the original evidence while the same
                // consent is active. Family variants keep their own preview.
                if (consent != null && seen.TryGetValue(family, out var first) && first.Key.Equals(key) &&
                    ReferenceEquals(first.Consent, consent))
                    preview = first.Preview;
                repeat = new Repeat { Family = family, Preview = preview, Due = now };
                repeats.Add(key, repeat);
            }
            if (repeat.Count == 0)
                repeat.Consent = consent;
            else if (!ReferenceEquals(repeat.Consent, consent))
                repeat.Consent = null;
            RepeatCoalesced += repeat.Count == 0 ? count - 1 : count;
            repeat.Count += count;
        }

        internal QuietBatch PickQuiet(double now, object consent)
        {
            if (delivering != null || now < nextQuiet) return null;
            Repeat earliest = null;
            foreach (var pair in repeats)
            {
                var repeat = pair.Value;
                if (repeat.Count == 0 || now < repeat.Due) continue;
                if (!seen.ContainsKey(repeat.Family) &&
                    ((Current != null && Current.Family.Equals(repeat.Family)) ||
                     pending.Exists(entry => entry.Family.Equals(repeat.Family))))
                    continue;
                if (repeat.Consent != null &&
                    (!ReferenceEquals(repeat.Consent, consent) ||
                     !seen.TryGetValue(repeat.Family, out var first) ||
                     !ReferenceEquals(first.Consent, repeat.Consent) ||
                     (!first.Key.Equals(pair.Key) && !IsMeshFamily(repeat.Family))))
                    repeat.Consent = null;
                if (repeat.Consent == null && repeat.HasDraft)
                {
                    RepeatDraftCovered += repeat.Count;
                    repeat.Count = 0;
                    continue;
                }
                if (earliest == null || repeat.Due < earliest.Due) earliest = repeat;
            }
            if (earliest == null) return null;
            delivering = earliest;
            nextQuiet = now + QuietDeliveryGapSeconds;
            var batch = new QuietBatch(earliest.Preview, earliest.Count, earliest.Consent, earliest.HasDraft);
            earliest.Count = 0;
            earliest.Consent = null;
            earliest.Due = now + RepeatDeliverySeconds;
            return batch;
        }

        internal void CompleteQuiet(bool savedLocally)
        {
            if (delivering == null) return;
            delivering.HasDraft |= savedLocally;
            delivering = null;
        }

        internal void PickNext(double now, bool canShow)
        {
            if (Current != null || pending.Count == 0) return;
            // A long-running dialog can defer a choice. Expired entries can be
            // dequeued for a local draft even while display remains unavailable.
            var next = pending[0];
            if (!canShow || now < nextPrompt)
            {
                if (now - next.TimeReceived < MaximumWaitSeconds) return;
            }
            if (seen.Count >= SeenCapacity)
            {
                RecordQuiet(next.Key, next.Family, next.Preview, now, next.Count, null);
                pending.RemoveAt(0);
                return;
            }
            Current = next;
            pending.RemoveAt(0);
        }

        internal bool Expired(double now, bool waitForPresentation = false) => Current != null &&
            (double.IsNaN(Current.TimeShown)
                ? !waitForPresentation && now - Current.TimeReceived >= MaximumWaitSeconds
                : now - Current.TimeShown >= DisplaySeconds);

        internal void MarkVisible(double now)
        {
            if (Current != null && double.IsNaN(Current.TimeShown))
                Current.TimeShown = now;
        }

        internal Entry Complete(double now, object repeatConsent = null, bool reviewedWithoutPopup = false)
        {
            var entry = Current;
            if (entry == null) return null;
            Current = null;
            nextPrompt = now + PromptGapSeconds;
            if (seen.Count < SeenCapacity && (reviewedWithoutPopup || !double.IsNaN(entry.TimeShown)))
                seen.Add(entry.Family, new Entry(entry.Key, entry.Family, entry.Preview, now, 0) { Consent = repeatConsent });
            return entry;
        }

        internal long Clear()
        {
            long count = Current?.Count ?? 0;
            foreach (var entry in pending) count += entry.Count;
            foreach (var repeat in repeats.Values) count += repeat.Count;
            pending.Clear();
            Current = null;
            repeats.Clear();
            foreach (var first in seen.Values) first.Consent = null;
            nextPrompt = 0;
            return count;
        }
    }
}
