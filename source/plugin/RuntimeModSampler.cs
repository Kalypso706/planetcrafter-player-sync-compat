using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Threading;
using BepInEx;
using BepInEx.Bootstrap;
using BepInEx.Configuration;

namespace PlanetCrafterPlayerSync
{
    internal static class RuntimeModSampler
    {
        private sealed class Publication
        {
            internal RuntimeModSnapshot Current, LastError;
        }

        private sealed class ConfigWatch : IDisposable
        {
            internal readonly ConfigFile Config;
            private long revision;
            internal long Revision => Interlocked.Read(ref revision);

            internal ConfigWatch(ConfigFile config)
            {
                Config = config;
                Config.SettingChanged += Changed;
            }

            // Mod callbacks can run off the main thread. Keep only a
            // counter. No setting names, values or Unity objects are read.
            private void Changed(object sender, SettingChangedEventArgs args) => Interlocked.Increment(ref revision);

            public void Dispose() => Config.SettingChanged -= Changed;
        }

        private static Publication publication = new Publication();
        private static RuntimeModHistory history = new RuntimeModHistory(Stopwatch.Frequency);
        private static readonly Dictionary<PluginInfo, ConfigWatch> subscriptions = new Dictionary<PluginInfo, ConfigWatch>();
        private static long nextSample;

        internal static RuntimeModSnapshot Current
        {
            get
            {
                var observed = Volatile.Read(ref publication);
                return Volatile.Read(ref observed.Current);
            }
        }

        internal static RuntimeModSnapshot LastError
        {
            get
            {
                var observed = Volatile.Read(ref publication);
                return Volatile.Read(ref observed.LastError);
            }
        }

        // The BepInEx log listener reads only already published evidence.
        // A callback against a retired publication cannot reach a new run.
        internal static RuntimeModSnapshot CaptureError(long eventAt)
        {
            var observed = Volatile.Read(ref publication);
            var current = Volatile.Read(ref observed.Current);
            if (current == null || !current.IsRecent(eventAt)) return null;
            for (int retry = 0; retry < 4; retry++)
            {
                var earlier = Volatile.Read(ref observed.LastError);
                if (earlier != null && earlier.Sequence >= current.Sequence ||
                    ReferenceEquals(Interlocked.CompareExchange(ref observed.LastError, current, earlier), earlier))
                    break;
            }
            return current;
        }

        internal static void Tick()
        {
            long now = Stopwatch.GetTimestamp();
            if (now < nextSample) return;
            nextSample = now + Stopwatch.Frequency;
            try
            {
                var rows = new List<RuntimeModObservation>();
                var observed = new HashSet<PluginInfo>();
                int count = Chainloader.PluginInfos.Count;
                int brokenRows = 0;
                foreach (var info in Chainloader.PluginInfos.Values)
                {
                    if (rows.Count >= RuntimeModHistory.ObservationLimit) break;
                    try
                    {
                        rows.Add(ObservePlugin(info, observed));
                    }
                    catch (Exception)
                    {
                        // Keep the other rows. Missing identity makes this
                        // interval unsuitable for lifecycle inference.
                        rows.Add(default);
                        brokenRows++;
                    }
                }
                foreach (var entry in new List<PluginInfo>(subscriptions.Keys))
                {
                    if (observed.Contains(entry)) continue;
                    subscriptions[entry].Dispose();
                    subscriptions.Remove(entry);
                }
                var snapshot = history.Observe(rows, Math.Max(0, count - rows.Count) + brokenRows, now);
                Volatile.Write(ref publication.Current, snapshot);
            }
            catch (Exception)
            {
                // Registry/config state can change during collection. Suppress
                // lifecycle inference across the gap and audit it in the next
                // successful snapshot. Do not block the game or log recursively.
                history.Drop(1);
            }
        }

        private static RuntimeModObservation ObservePlugin(PluginInfo info, HashSet<PluginInfo> observed)
        {
            string source = ModDiagnosticsCapture.RuntimeLabel(info?.Metadata?.Name);
            if (source == null) return default;
            var instance = info.Instance;
            if (!instance) return new RuntimeModObservation(info, source, 0, 0, -1);
            int active = 0, enabled = 0;
            long revision = -1;
            try { active = instance.isActiveAndEnabled ? 2 : 1; }
            catch (Exception) { history.CountDropped(1); }
            try
            {
                var config = instance.Config;
                if (config != null)
                {
                    if (!subscriptions.TryGetValue(info, out var watch) || !ReferenceEquals(watch.Config, config))
                    {
                        watch?.Dispose();
                        subscriptions[info] = watch = new ConfigWatch(config);
                    }
                    observed.Add(info);
                    revision = watch.Revision;
                    if (config.TryGetEntry("General", "Enabled", out ConfigEntry<bool> entry) ||
                        source == "Celestial Cycle" && config.TryGetEntry("General", "MasterEnabled", out entry))
                        enabled = entry.Value ? 2 : 1;
                }
            }
            catch (Exception)
            {
                // A missing accessor or non-boolean setting is unknown.
                // The plugin's activity flag and other rows stay usable.
                history.CountDropped(1);
            }
            return new RuntimeModObservation(instance, source, active, enabled, revision);
        }

        internal static void Reset()
        {
            Volatile.Write(ref publication, new Publication());
            foreach (var watch in subscriptions.Values) watch.Dispose();
            subscriptions.Clear();
            history = new RuntimeModHistory(Stopwatch.Frequency);
            nextSample = 0;
        }
    }
}
