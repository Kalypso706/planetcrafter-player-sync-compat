using System;
using System.Diagnostics;
using System.Threading;
using BepInEx.Logging;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine;

namespace PlanetCrafterPlayerSync
{
    internal sealed class ResearchMode : IDisposable
    {
        private const int ManifestRowsPerFrame = 8;
        private const double WindowSeconds = 5;
        private static readonly int[] FrameThresholds = { 4000, 8333, 12500, 16667, 25000, 33333, 50000, 100000 };
        private static readonly string[] Severity = { "error", "assert", "warning", "log", "exception" };
        private static ResearchRecorder active;
        private static long generation, emissionFailures;
        private readonly string root;
        private readonly ManualLogSource log;
        private readonly int[] frameCounts = new int[FrameThresholds.Length + 1];
        private readonly int[] faults = new int[Severity.Length];
        private readonly LifecycleSignals lifecycle = new LifecycleSignals();
        private ResearchRecorder recorder, closing;
        private ResearchHooks hooks, retiring;
        private SessionManifest lastManifest, manifest;
        private int row, samples, dllRows, settingRows;
        private long manifestId, frameTotal, framePeak, overheadTotal, overheadPeak;
        private double windowEnd, roleDue;
        private string role, status;
        private int peerCount, onlineMode;

        internal ResearchMode(string root, ManualLogSource log)
        {
            this.root = root;
            this.log = log;
        }

        internal bool Recording => recorder != null;
        internal bool CanStart => retiring == null && (closing == null || closing.Completion.IsCompleted);
        internal string Status => recorder == null
            ? status ?? closing?.Status ?? "Recording is off."
            : recorder.Status + "\n" + hooks.Status + "\n" + GameplayActivity.Status;
        internal static bool Observing => Volatile.Read(ref active) != null;
        internal static long Generation => Observing ? Interlocked.Read(ref generation) : 0;

        internal static void Record(string kind, string target, long id = 0, long parent = 0,
            long a = 0, long b = 0, long c = 0, string tag = "")
        {
            try { Volatile.Read(ref active)?.Emit(kind, target, id, parent, a, b, c, tag); }
            catch (Exception) { Interlocked.Increment(ref emissionFailures); }
        }

        internal static void Failure(string target, Exception error)
            => Record("fault", target, a: 1, tag: error.GetType().Name);

        internal static void Issues(string phase, SessionDecision decision)
        {
            if (!Observing || decision?.Issues == null) return;
            foreach (SessionIssue issue in decision.Issues)
            {
                var label = issue?.Kind;
                var kind = label switch
                {
                    "no-handshake" or "invalid" or "inventory" or "missing" or "version" or "hash" or
                    "settings" or "host-only" or "prohibited" or "extra" => label,
                    _ => "unclassified"
                };
                Record("compatibility", "issue", a: phase == "host" ? 1 : 0, tag: kind);
            }
        }

        internal void SetRecording(bool enabled)
        {
            if (enabled == Recording || enabled && !CanStart) return;
            if (!enabled)
            {
                Stop();
                return;
            }

            try
            {
                recorder = new ResearchRecorder(root, Guid.NewGuid().ToString("N"));
                hooks = new ResearchHooks(recorder);
                Interlocked.Increment(ref generation);
                Volatile.Write(ref active, recorder);
                Application.logMessageReceivedThreaded += UnityLog;
                ResetWindow();
                lastManifest = manifest = null;
                role = null;
                roleDue = 0;
                row = 0;
                status = null;
                windowEnd = Time.realtimeSinceStartupAsDouble + WindowSeconds;
                recorder.Emit("capture", "plugin", tag: PlayerSyncPlugin.PluginVersion);
                log.LogInfo("Player Sync research recording enabled.");
            }
            catch (Exception error)
            {
                Stop();
                status = "Research recording could not start (" + error.GetType().Name + ").";
                log.LogWarning(status);
            }
        }

        internal void Tick(SessionManifest current)
        {
            if (recorder == null)
            {
                if (retiring != null && retiring.TickCleanup())
                {
                    retiring = null;
                    closing?.Dispose();
                }
                return;
            }
            if (recorder.Completion.IsCompleted)
            {
                status = recorder.Status;
                Stop(flush: false);
                log.LogInfo("Player Sync research recording ended. " + status);
                return;
            }
            long start = Stopwatch.GetTimestamp();
            try
            {
                hooks.Tick();
                double now = Time.realtimeSinceStartupAsDouble;
                if (now >= roleDue)
                {
                    CaptureRole();
                    roleDue = now + 0.5;
                }
                CaptureManifest(current);
                long frame = (long)Math.Min(int.MaxValue, Time.unscaledDeltaTime * 1000000.0);
                int bin = 0;
                while (bin < FrameThresholds.Length && frame > FrameThresholds[bin]) bin++;
                frameCounts[bin]++;
                frameTotal += frame;
                framePeak = Math.Max(framePeak, frame);
                samples++;
                if (now >= windowEnd)
                {
                    recorder.Emit("performance", "memory", a: GC.GetTotalMemory(false),
                        b: GC.CollectionCount(0), c: GC.MaxGeneration >= 1 ? GC.CollectionCount(1) : 0);
                    if (GC.MaxGeneration >= 2)
                        recorder.Emit("performance", "gc-gen2", a: GC.CollectionCount(2));
                    RecordOverhead(start);
                    FlushWindow();
                    windowEnd = now + WindowSeconds;
                    return;
                }
                RecordOverhead(start);
            }
            catch (Exception error)
            {
                Failure("research-update", error);
                Stop();
                status = "Research recording stopped (" + error.GetType().Name + ").";
                log.LogWarning(status);
            }
        }

        private void CaptureRole()
        {
            var manager = NetworkManager.Singleton;
            string next = "offline";
            int peers = 0, online = -1;
            if (manager && manager.IsListening && !manager.ShutdownInProgress)
            {
                var saved = Managers.GetManager<SavedDataHandler>();
                if (saved != null) online = saved.onlineGame ? 1 : 0;
                if (manager.IsServer)
                {
                    next = manager.IsHost ? "host" : "server";
                    peers = Math.Max(0, manager.ConnectedClientsIds.Count - (manager.IsHost ? 1 : 0));
                }
                else
                {
                    next = manager.IsConnectedClient ? "guest" : "pending";
                    peers = manager.IsConnectedClient ? 1 : 0;
                }
            }
            if (next == role && peers == peerCount && online == onlineMode) return;
            role = next;
            peerCount = peers;
            onlineMode = online;
            recorder.Emit("network", "role", a: peers, b: online, tag: next);
        }

        private void CaptureManifest(SessionManifest current)
        {
            if (!ReferenceEquals(current, lastManifest) && manifest == null)
            {
                lastManifest = current;
                if (current == null) return;
                manifest = current;
                manifestId = recorder.NextId();
                int verified = 0;
                foreach (var entry in manifest.Entries)
                    if (Digest(entry.Hash)) verified++;
                recorder.Emit("inventory", "manifest", id: manifestId, a: verified,
                    b: manifest.Ready ? 1 : 0, c: (manifest.Enforce ? 1 : 0) | (manifest.AllowExtras ? 2 : 0),
                    tag: role ?? "offline");
                row = dllRows = settingRows = 0;
            }
            if (manifest == null) return;
            int limit = Math.Min(row + ManifestRowsPerFrame, manifest.Entries.Length);
            while (row < limit)
            {
                SessionEntry entry = manifest.Entries[row++];
                if (!Digest(entry.Hash)) continue;
                recorder.Emit("inventory", entry.Id, id: manifestId, a: (long)entry.Rule, b: 1, tag: entry.Hash);
                dllRows++;
                if (Digest(entry.Settings))
                {
                    recorder.Emit("inventory", entry.Id, id: manifestId, b: 2, tag: entry.Settings);
                    settingRows++;
                }
                if (Version.TryParse(entry.Version, out var version))
                    recorder.Emit("inventory", entry.Id, id: manifestId, b: 3, tag: version.ToString());
            }
            if (row == manifest.Entries.Length)
            {
                recorder.Emit("inventory", "manifest-end", id: manifestId, a: dllRows, b: settingRows);
                manifest = null;
            }
        }

        private static bool Digest(string value)
        {
            if (value == null || value.Length != 64) return false;
            foreach (char digit in value)
                if (!(digit >= '0' && digit <= '9' || digit >= 'a' && digit <= 'f' ||
                    digit >= 'A' && digit <= 'F')) return false;
            return true;
        }

        private void UnityLog(string message, string stack, LogType type)
        {
            if (type == LogType.Error) lifecycle.Observe(message, stack);
            int index = (int)type;
            if (index >= 0 && index < faults.Length && type != LogType.Log)
                Interlocked.Increment(ref faults[index]);
        }

        private void RecordOverhead(long start)
        {
            long elapsed = (long)((Stopwatch.GetTimestamp() - start) * (1000000.0 / Stopwatch.Frequency));
            overheadTotal += elapsed;
            overheadPeak = Math.Max(overheadPeak, elapsed);
        }

        private void FlushWindow()
        {
            lifecycle.Drain((target, frame, count) =>
                recorder.Emit("lifecycle", target, a: count, b: Time.frameCount, c: peerCount, tag: frame));
            if (samples > 0)
            {
                long id = recorder.NextId();
                recorder.Emit("performance", "frame-window", id: id, a: samples, b: frameTotal, c: framePeak);
                for (int i = 0; i < frameCounts.Length; i++)
                    recorder.Emit("performance", "frame-bucket", id: id,
                        a: i < FrameThresholds.Length ? FrameThresholds[i] : 0, b: frameCounts[i]);
                recorder.Emit("performance", "research-update", id: id, a: samples, b: overheadTotal, c: overheadPeak);
            }
            for (int i = 0; i < faults.Length; i++)
            {
                int count = Interlocked.Exchange(ref faults[i], 0);
                if (count > 0) recorder.Emit("fault", "unity", a: count, tag: Severity[i]);
            }
            long failed = Interlocked.Exchange(ref emissionFailures, 0);
            if (failed > 0) recorder.Emit("fault", "trace-submit", a: failed);
            ResetWindow();
        }

        private void ResetWindow()
        {
            Array.Clear(frameCounts, 0, frameCounts.Length);
            samples = 0;
            frameTotal = framePeak = overheadTotal = overheadPeak = 0;
        }

        private void Stop(bool flush = true)
        {
            if (recorder == null) return;
            Volatile.Write(ref active, null);
            GameplayActivity.StopMovement();
            Application.logMessageReceivedThreaded -= UnityLog;
            retiring = hooks;
            retiring?.BeginStop();
            hooks = null;
            if (flush)
            {
                FlushWindow();
                if (manifest != null)
                    recorder.Emit("inventory", "interrupted", id: manifestId, a: manifest.Entries.Length - row);
            }
            closing = recorder;
            recorder = null;
            if (retiring == null) closing.Dispose();
        }

        public void Dispose()
        {
            Stop();
            try { retiring?.Dispose(); }
            catch (Exception error) { closing?.Emit("fault", "research-dispose", a: 1, tag: error.GetType().Name); }
            finally
            {
                retiring = null;
                closing?.Dispose();
            }
        }
    }
}
