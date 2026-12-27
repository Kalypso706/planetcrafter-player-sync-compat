using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Text;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using BepInEx.Logging;
using Newtonsoft.Json;

namespace PlanetCrafterPlayerSync
{
    // Private local evidence for the profile collector. The existing
    // allowlisted diagnostics sampler is independent of this inventory.
    internal sealed class ProfileStatePublisher : IDisposable
    {
        internal const string FileName = "profile-state.json";
        internal const int MaxRows = 512;
        internal const int MaxBytes = 192 * 1024;
        private const int Unknown = 0, No = 1, Yes = 2;
        private static readonly long SampleInterval = Stopwatch.Frequency * 2L;
        private static readonly long Heartbeat = Stopwatch.Frequency * 15L;
        private static readonly UTF8Encoding Utf8 = new UTF8Encoding(false, true);
        private static readonly SemaphoreSlim WriterGate = new SemaphoreSlim(1);
        private readonly string root, session;
        private readonly ManualLogSource log;
        private readonly CancellationTokenSource cancellation = new CancellationTokenSource();
        private Task<Snapshot> sampling;
        private Snapshot published;
        private long nextSample, nextHeartbeat;
        private int sequence;
        private long sampled, written, busy, omitted, captureFailures, workerFailures, abandoned;
        private bool stopped;

        internal ProfileStatePublisher(string root, string session, ManualLogSource log)
        {
            this.root = root;
            this.session = session;
            this.log = log;
        }

        internal void Tick()
        {
            if (stopped)
                return;
            ReadCompletedWork();
            long now = Stopwatch.GetTimestamp();
            if (now < nextSample || sequence == int.MaxValue)
                return;
            nextSample = now + SampleInterval;
            if (sampling != null)
            {
                busy++;
                return;
            }
            try
            {
                // Only this part reads Unity objects. The worker receives
                // copied state and BepInEx's synchronized config handles.
                var observed = Capture(out int dropped);
                var prior = published;
                bool heartbeat = now >= nextHeartbeat;
                int sampleSequence = ++sequence;
                long generated = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
                var token = cancellation.Token;
                sampling = Task.Run(() => Process(observed, dropped, prior, heartbeat, sampleSequence, generated, token), token);
            }
            catch (Exception error)
            {
                // A registry mutation invalidates the capture. Keep the
                // last publication so an incomplete interval implies no unload.
                captureFailures++;
                if (captureFailures == 1 || captureFailures % 4 == 0)
                    log.LogWarning($"Profile runtime capture failed. {Counts()} error={error.GetType().Name}");
            }
        }

        private static Observation[] Capture(out int dropped)
        {
            int total = Chainloader.PluginInfos.Count;
            int limit = Math.Min(total, MaxRows);
            var rows = new List<Observation>(limit);
            int examined = 0;
            dropped = 0;
            foreach (var info in Chainloader.PluginInfos.Values)
            {
                if (examined >= limit)
                    break;
                examined++;
                try
                {
                    string guid = info?.Metadata?.GUID;
                    string version = info?.Metadata?.Version?.ToString();
                    if (!ValidToken(guid, 160, false) || !ValidToken(version, 80, true))
                    {
                        dropped++;
                        continue;
                    }
                    var instance = info.Instance;
                    if (!instance)
                    {
                        rows.Add(new Observation(guid, version, No, Unknown, null));
                        continue;
                    }
                    bool masterSwitch = string.Equals(info.Metadata.Name, "Celestial Cycle", StringComparison.OrdinalIgnoreCase);
                    rows.Add(new Observation(guid, version, Yes, instance.isActiveAndEnabled ? Yes : No,
                        instance.Config, masterSwitch));
                }
                catch (Exception)
                {
                    dropped++;
                }
            }
            dropped += Math.Max(0, total - examined);
            return rows.ToArray();
        }

        private static bool ValidToken(string value, int maxLength, bool acceptsPlus)
        {
            if (string.IsNullOrEmpty(value) || value.Length > maxLength || !AsciiLetterOrDigit(value[0]))
                return false;
            foreach (char letter in value)
                if (!AsciiLetterOrDigit(letter) && letter != '.' && letter != '_' && letter != '-' &&
                    !(acceptsPlus && letter == '+'))
                    return false;
            return true;
        }

        private static bool AsciiLetterOrDigit(char letter) =>
            letter is >= 'a' and <= 'z' or >= 'A' and <= 'Z' or >= '0' and <= '9';

        private Snapshot Process(Observation[] observed, int dropped, Snapshot prior, bool heartbeat,
            int sampleSequence, long generated, CancellationToken token)
        {
            // Duplicate IDs cannot identify a unique installed mod. Exclude
            // all rows for that ID and mark the interval as incomplete.
            var byId = new Dictionary<string, Observation>(StringComparer.OrdinalIgnoreCase);
            var ambiguous = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
            foreach (var value in observed)
            {
                if (ambiguous.Contains(value.Guid))
                {
                    dropped++;
                }
                else if (byId.ContainsKey(value.Guid))
                {
                    byId.Remove(value.Guid);
                    ambiguous.Add(value.Guid);
                    dropped += 2;
                }
                else
                {
                    byId.Add(value.Guid, value);
                }
            }

            var rows = new List<Row>(byId.Count);
            foreach (var value in byId.Values)
            {
                token.ThrowIfCancellationRequested();
                int enabled = Unknown;
                try
                {
                    if (value.Config != null &&
                        (value.Config.TryGetEntry("General", "Enabled", out ConfigEntry<bool> entry) ||
                        value.MasterSwitch &&
                        value.Config.TryGetEntry("General", "MasterEnabled", out entry)))
                        enabled = entry.Value ? Yes : No;
                }
                catch (Exception)
                {
                    dropped++;
                }
                rows.Add(new Row(value, enabled));
            }
            rows.Sort((left, right) => StringComparer.OrdinalIgnoreCase.Compare(left.Guid, right.Guid));
            var snapshot = new Snapshot(rows.ToArray(), dropped);
            if (!heartbeat && prior != null && prior.SameContent(snapshot))
                return null;
            Write(Encode(snapshot, sampleSequence, generated), token);
            return snapshot;
        }

        private byte[] Encode(Snapshot snapshot, int sampleSequence, long generated)
        {
            using var text = new StringWriter(System.Globalization.CultureInfo.InvariantCulture);
            using var json = new JsonTextWriter(text);
            json.WriteStartObject();
            json.WritePropertyName("schema");
            json.WriteValue(1);
            json.WritePropertyName("session");
            json.WriteValue(session);
            json.WritePropertyName("generated");
            json.WriteValue(generated);
            json.WritePropertyName("sequence");
            json.WriteValue(sampleSequence);
            json.WritePropertyName("dropped");
            json.WriteValue(snapshot.Dropped);
            json.WritePropertyName("mods");
            json.WriteStartArray();
            foreach (var row in snapshot.Rows)
            {
                json.WriteStartObject();
                json.WritePropertyName("guid");
                json.WriteValue(row.Guid);
                json.WritePropertyName("version");
                json.WriteValue(row.Version);
                json.WritePropertyName("loaded");
                json.WriteValue(row.Loaded);
                json.WritePropertyName("active");
                json.WriteValue(row.Active);
                json.WritePropertyName("enabled");
                json.WriteValue(row.Enabled);
                json.WriteEndObject();
            }
            json.WriteEndArray();
            json.WriteEndObject();
            json.Flush();
            byte[] payload = Utf8.GetBytes(text.ToString());
            if (payload.Length > MaxBytes)
                throw new IOException("Profile runtime state exceeds its size limit.");
            return payload;
        }

        private void Write(byte[] payload, CancellationToken token)
        {
            WriterGate.Wait(token);
            string basePath = null, directory = null, temporary = null;
            bool created = false;
            try
            {
                basePath = Path.GetFullPath(root);
                if (basePath.Length > Path.GetPathRoot(basePath).Length)
                    basePath = basePath.TrimEnd(Path.DirectorySeparatorChar, Path.AltDirectorySeparatorChar);
                BindingPublisher.ValidateDirectory(basePath);
                directory = Path.Combine(basePath, "PlayerSync");
                Directory.CreateDirectory(directory);
                BindingPublisher.ValidateDirectory(directory);
                string target = Path.Combine(directory, FileName);
                BindingPublisher.ValidateTarget(target);
                temporary = Path.Combine(directory, "profile-state-" + Guid.NewGuid().ToString("N") + ".tmp");
                using (var stream = new FileStream(temporary, FileMode.CreateNew, FileAccess.Write, FileShare.None))
                {
                    created = true;
                    stream.Write(payload, 0, payload.Length);
                    stream.Flush(true);
                }
                BindingPublisher.ValidateDirectory(basePath);
                BindingPublisher.ValidateDirectory(directory);
                BindingPublisher.ValidateTarget(target);
                token.ThrowIfCancellationRequested();
                BindingPublisher.RenameSnapshot(temporary, target);
                created = false;
            }
            finally
            {
                try
                {
                    if (created)
                    {
                        BindingPublisher.ValidateDirectory(basePath);
                        BindingPublisher.ValidateDirectory(directory);
                        File.Delete(temporary);
                    }
                }
                finally
                {
                    WriterGate.Release();
                }
            }
        }

        private void ReadCompletedWork()
        {
            if (sampling == null || !sampling.IsCompleted)
                return;
            var completed = sampling;
            sampling = null;
            if (completed.IsCanceled)
            {
                abandoned++;
                return;
            }
            if (completed.IsFaulted)
            {
                var error = completed.Exception.GetBaseException();
                workerFailures++;
                if (workerFailures == 1 || workerFailures % 4 == 0)
                    log.LogWarning($"Profile runtime worker failed. {Counts()} error={error.GetType().Name}");
                return;
            }
            sampled++;
            var snapshot = completed.GetAwaiter().GetResult();
            if (snapshot == null)
                return;
            published = snapshot;
            nextHeartbeat = Stopwatch.GetTimestamp() + Heartbeat;
            written++;
            omitted += snapshot.Dropped;
            if (written == 1 || written % 8 == 0)
                log.LogInfo($"Profile runtime state written. {Counts()} rows={snapshot.Rows.Length}");
        }

        public void Dispose()
        {
            if (stopped)
                return;
            stopped = true;
            cancellation.Cancel();
            ReadCompletedWork();
            if (sampling == null)
            {
                cancellation.Dispose();
            }
            else
            {
                abandoned++;
                sampling.ContinueWith(completed =>
                {
                    if (completed.IsFaulted)
                        _ = completed.Exception;
                    cancellation.Dispose();
                }, TaskScheduler.Default);
            }
            published = null;
            log.LogInfo("Profile runtime writer stopped. " + Counts());
        }

        private string Counts() =>
            $"scheduled={sequence} sampled={sampled} written={written} busy={busy} omitted={omitted} " +
            $"captureFailures={captureFailures} workerFailures={workerFailures} abandoned={abandoned}";

        private readonly struct Observation
        {
            internal readonly string Guid, Version;
            internal readonly int Loaded, Active;
            internal readonly ConfigFile Config;
            internal readonly bool MasterSwitch;

            internal Observation(string guid, string version, int loaded, int active, ConfigFile config, bool masterSwitch = false)
            {
                Guid = guid;
                Version = version;
                Loaded = loaded;
                Active = active;
                Config = config;
                MasterSwitch = masterSwitch;
            }
        }

        private readonly struct Row
        {
            internal readonly string Guid, Version;
            internal readonly int Loaded, Active, Enabled;

            internal Row(Observation value, int enabled)
            {
                Guid = value.Guid;
                Version = value.Version;
                Loaded = value.Loaded;
                Active = value.Active;
                Enabled = enabled;
            }
        }

        private sealed class Snapshot
        {
            internal readonly Row[] Rows;
            internal readonly int Dropped;

            internal Snapshot(Row[] rows, int dropped)
            {
                Rows = rows;
                Dropped = dropped;
            }

            internal bool SameContent(Snapshot other)
            {
                if (Dropped != other.Dropped || Rows.Length != other.Rows.Length)
                    return false;
                for (int i = 0; i < Rows.Length; i++)
                {
                    var left = Rows[i];
                    var right = other.Rows[i];
                    if (left.Guid != right.Guid || left.Version != right.Version || left.Loaded != right.Loaded ||
                        left.Active != right.Active || left.Enabled != right.Enabled)
                        return false;
                }
                return true;
            }
        }
    }
}
