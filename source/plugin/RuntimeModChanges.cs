using System;
using System.Collections.Generic;
using Newtonsoft.Json;

namespace PlanetCrafterPlayerSync
{
    [JsonObject(MemberSerialization.OptIn)]
    internal sealed class RuntimeModRow
    {
        [JsonProperty("source")] public string Source { get; }
        [JsonProperty("active")] public int Active { get; }
        [JsonProperty("enabled")] public int Enabled { get; }

        internal RuntimeModRow(string source, int active, int enabled)
        {
            Source = source;
            Active = active;
            Enabled = enabled;
        }
    }

    [JsonObject(MemberSerialization.OptIn)]
    internal sealed class RuntimeModChange
    {
        [JsonProperty("source")] public string Source { get; }
        [JsonProperty("kind")] public string Kind { get; }
        [JsonProperty("ageMs")] public int AgeMs { get; }

        internal RuntimeModChange(string source, string kind, int ageMs)
        {
            Source = source;
            Kind = kind;
            AgeMs = ageMs;
        }
    }

    internal readonly struct RuntimeModTransition
    {
        internal readonly string Source, Kind;
        internal readonly long From, At;

        internal RuntimeModTransition(string source, string kind, long from, long at)
        {
            Source = source;
            Kind = kind;
            From = from;
            At = at;
        }
    }

    // This is the only state shared with background threads. None of the
    // observations, live plugin handles or setting values are carried here.
    [JsonObject(MemberSerialization.OptIn)]
    internal sealed class RuntimeModSnapshot
    {
        [JsonProperty("version")] public int Version => 1;
        [JsonProperty("sequence")] public int Sequence { get; }
        [JsonProperty("unknown")] public int Unknown { get; }
        [JsonProperty("dropped")] public int Dropped { get; }
        [JsonProperty("mods")] public IReadOnlyList<RuntimeModRow> Mods { get; }
        [JsonProperty("changes")] public IReadOnlyList<RuntimeModChange> Changes { get; }
        private readonly IReadOnlyList<RuntimeModTransition> timeline;
        private readonly long at, frequency;

        internal RuntimeModSnapshot(int sequence, int unknown, int dropped, long at, long frequency,
            IReadOnlyList<RuntimeModRow> mods, IReadOnlyList<RuntimeModTransition> timeline)
            : this(sequence, unknown, dropped, at, frequency, mods, timeline,
                ChangesAt(timeline, at, frequency, long.MinValue)) { }

        private RuntimeModSnapshot(int sequence, int unknown, int dropped, long at, long frequency,
            IReadOnlyList<RuntimeModRow> mods, IReadOnlyList<RuntimeModTransition> timeline,
            IReadOnlyList<RuntimeModChange> changes)
        {
            Sequence = sequence;
            Unknown = unknown;
            Dropped = dropped;
            this.at = at;
            this.frequency = frequency;
            this.timeline = timeline;
            Mods = mods;
            Changes = changes;
        }

        internal bool IsRecent(long eventAt) => eventAt >= at && eventAt - at <= 3 * frequency;

        // A report cannot inherit transitions from local monitoring before
        // sharing was enabled. When the previous poll predated consent, we
        // cannot time the actual transition and leave it out.
        internal RuntimeModSnapshot ForReport(long eventAt, long consentAt, int consentDropped)
        {
            if (at < consentAt || !IsRecent(eventAt)) return null;
            return new RuntimeModSnapshot(Sequence, Unknown, Math.Max(0, Dropped - consentDropped), at, frequency,
                Mods, Array.Empty<RuntimeModTransition>(), ChangesAt(timeline, eventAt, frequency, consentAt));
        }

        private static IReadOnlyList<RuntimeModChange> ChangesAt(IReadOnlyList<RuntimeModTransition> timeline,
            long eventAt, long frequency, long consentAt)
        {
            var changes = new List<RuntimeModChange>(timeline.Count);
            foreach (var change in timeline)
            {
                if (change.From < consentAt || change.At > eventAt || eventAt - change.At > 60 * frequency)
                    continue;
                int age = (int)((eventAt - change.At) * 1000.0 / frequency);
                changes.Add(new RuntimeModChange(change.Source, change.Kind, age));
            }
            return changes.AsReadOnly();
        }
    }

    internal readonly struct RuntimeModObservation
    {
        internal readonly object Identity;
        internal readonly string Source;
        internal readonly int Active, Enabled;
        internal readonly long ConfigRevision;

        internal RuntimeModObservation(object identity, string source, int active, int enabled, long configRevision)
        {
            Identity = identity;
            Source = source;
            Active = active;
            Enabled = enabled;
            ConfigRevision = configRevision;
        }
    }

    // Main-thread reducer. A first or incomplete poll is a baseline; it
    // must not be mistaken for a set of reloads or unloads.
    internal sealed class RuntimeModHistory
    {
        internal const int ObservationLimit = 128;
        internal const int RowLimit = 64;
        private const int ChangeLimit = 8;
        private const int CounterLimit = 1000000;
        private readonly long frequency;
        private readonly List<RuntimeModTransition> timeline = new List<RuntimeModTransition>(ChangeLimit);
        private Dictionary<string, RuntimeModObservation> previous;
        private HashSet<string> priorAmbiguous;
        private bool lastComplete;
        private long lastAt;
        private int sequence, dropped;

        internal RuntimeModHistory(long frequency) => this.frequency = frequency;

        internal void Drop(int count)
        {
            CountDropped(count);
            lastComplete = false;
        }

        internal void CountDropped(int count) =>
            dropped = (int)Math.Min(CounterLimit, (long)dropped + Math.Max(0, count));

        internal RuntimeModSnapshot Observe(IReadOnlyList<RuntimeModObservation> samples, int omitted, long now)
        {
            int count = Math.Min(samples.Count, ObservationLimit);
            var current = new Dictionary<string, RuntimeModObservation>(StringComparer.Ordinal);
            var ambiguous = new HashSet<string>(StringComparer.Ordinal);
            int unknown = 0;
            for (int i = 0; i < count; i++)
            {
                var row = samples[i];
                if (row.Source == null || ambiguous.Contains(row.Source))
                {
                    unknown++;
                    continue;
                }
                if (current.ContainsKey(row.Source))
                {
                    current.Remove(row.Source);
                    ambiguous.Add(row.Source);
                    unknown += 2;
                    continue;
                }
                current.Add(row.Source, row);
            }

            int skipped = (int)Math.Min(CounterLimit, (long)Math.Max(0, omitted) + samples.Count - count);
            var names = new List<string>(current.Keys);
            names.Sort(StringComparer.Ordinal);
            if (names.Count > RowLimit)
            {
                skipped += names.Count - RowLimit;
                names.RemoveRange(RowLimit, names.Count - RowLimit);
            }
            bool complete = skipped == 0;
            if (!complete) Drop(skipped);

            int expired = timeline.FindIndex(change => now - change.At > 60 * frequency);
            if (expired >= 0) timeline.RemoveRange(expired, timeline.Count - expired);
            if (complete && lastComplete)
            {
                // Ordinal sorting keeps ties at the same observation
                // deterministic across different plugin enumeration orders.
                var oldNames = new List<string>(previous.Keys);
                oldNames.Sort(StringComparer.Ordinal);
                foreach (string name in oldNames)
                    if (!current.ContainsKey(name) && !ambiguous.Contains(name))
                        Add(name, "unload", now);
                foreach (string name in names)
                {
                    var row = current[name];
                    if (!previous.TryGetValue(name, out var old))
                    {
                        if (!priorAmbiguous.Contains(name)) Add(name, "load", now);
                        continue;
                    }
                    if (!ReferenceEquals(old.Identity, row.Identity))
                    {
                        Add(name, "unload", now);
                        Add(name, "load", now);
                        continue;
                    }
                    Detect(old, row, now);
                }
            }

            var mods = new List<RuntimeModRow>(names.Count);
            foreach (string name in names)
            {
                var row = current[name];
                mods.Add(new RuntimeModRow(name, row.Active, row.Enabled));
            }
            previous = current;
            priorAmbiguous = ambiguous;
            lastAt = now;
            lastComplete = complete;
            if (sequence < int.MaxValue) sequence++;
            return new RuntimeModSnapshot(sequence, unknown, dropped, now, frequency, mods.AsReadOnly(),
                Array.AsReadOnly(timeline.ToArray()));
        }

        private void Detect(RuntimeModObservation old, RuntimeModObservation row, long now)
        {
            if (old.Active != 0 && row.Active != 0 && old.Active != row.Active)
                Add(row.Source, row.Active == 2 ? "activate" : "deactivate", now);
            bool changedEnabled = old.Enabled != 0 && row.Enabled != 0 && old.Enabled != row.Enabled;
            if (changedEnabled)
                Add(row.Source, row.Enabled == 2 ? "enable" : "disable", now);
            else if (old.ConfigRevision >= 0 && row.ConfigRevision >= 0 && old.ConfigRevision != row.ConfigRevision)
                Add(row.Source, "config", now);
        }

        private void Add(string name, string kind, long now)
        {
            if (timeline.Count == ChangeLimit)
            {
                timeline.RemoveAt(ChangeLimit - 1);
                if (dropped < CounterLimit) dropped++;
            }
            timeline.Insert(0, new RuntimeModTransition(name, kind, lastAt, now));
        }
    }
}
