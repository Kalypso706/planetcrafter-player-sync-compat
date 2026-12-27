using System;
using System.Diagnostics;
using System.Globalization;
using System.IO;
using System.Text;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Logging;
using Newtonsoft.Json;

namespace PlanetCrafterPlayerSync
{
    // The Unity thread hands immutable snapshots to one writer. It never
    // serializes or opens files, and a newer sample can replace queued work.
    internal sealed class RuntimeModPublisher : IDisposable
    {
        internal const string FileName = "runtime-mod-status.json";
        private const int MaxBytes = 32 * 1024;
        private static readonly long Heartbeat = Stopwatch.Frequency * 15L;
        private static readonly UTF8Encoding Utf8 = new UTF8Encoding(false, true);
        private static readonly SemaphoreSlim WriterGate = new SemaphoreSlim(1);
        private readonly string root, session;
        private readonly ManualLogSource log;
        private readonly CancellationTokenSource cancellation = new CancellationTokenSource();
        private RuntimeModSnapshot current, lastError;
        private Publication pending;
        private Task writing;
        private long nextHeartbeat;
        private int scheduled, written, coalesced, failed;
        private bool stopped;

        internal RuntimeModPublisher(string root, string session, ManualLogSource log)
        {
            this.root = root;
            this.session = session;
            this.log = log;
        }

        internal void Tick(RuntimeModSnapshot next, RuntimeModSnapshot errorSnapshot)
        {
            if (stopped)
                return;
            if (writing != null && writing.IsCompleted)
            {
                if (writing.IsFaulted)
                {
                    failed++;
                    if (failed == 1 || failed % 4 == 0)
                        log.LogWarning("Runtime mod status could not be written. " + Counts() +
                            " error=" + writing.Exception.GetBaseException().GetType().Name);
                    else
                        _ = writing.Exception;
                }
                else if (!writing.IsCanceled)
                {
                    written++;
                    if (written == 1 || written % 8 == 0)
                        log.LogInfo("Runtime mod status written. " + Counts());
                }
                writing = null;
            }
            if (next == null)
                return;
            if (errorSnapshot != null && errorSnapshot.Sequence > next.Sequence)
                errorSnapshot = lastError;

            long now = Stopwatch.GetTimestamp();
            bool changed = Changed(current, next) || !ReferenceEquals(lastError, errorSnapshot);
            if ((current == null || next.Sequence > current.Sequence) && (changed || now >= nextHeartbeat))
            {
                current = next;
                lastError = errorSnapshot;
                if (pending != null)
                    coalesced++;
                pending = new Publication(next, errorSnapshot, DateTimeOffset.UtcNow.ToUnixTimeMilliseconds());
                nextHeartbeat = now + Heartbeat;
            }
            if (writing == null && pending != null)
            {
                var item = pending;
                pending = null;
                var token = cancellation.Token;
                scheduled++;
                writing = Task.Run(() => Write(item, token), token);
            }
        }

        private static bool Changed(RuntimeModSnapshot before, RuntimeModSnapshot next)
        {
            if (ReferenceEquals(before, next))
                return false;
            if (before == null || before.Unknown != next.Unknown || before.Dropped != next.Dropped ||
                before.Mods.Count != next.Mods.Count || before.Changes.Count != next.Changes.Count)
                return true;
            for (int i = 0; i < next.Mods.Count; i++)
            {
                var old = before.Mods[i];
                var value = next.Mods[i];
                if (old.Source != value.Source || old.Active != value.Active || old.Enabled != value.Enabled)
                    return true;
            }
            for (int i = 0; i < next.Changes.Count; i++)
            {
                var old = before.Changes[i];
                var value = next.Changes[i];
                // Age naturally increases. A younger event of the same kind
                // still represents a change even when the ring is full.
                if (old.Source != value.Source || old.Kind != value.Kind || value.AgeMs < old.AgeMs)
                    return true;
            }
            return false;
        }

        private sealed class Publication
        {
            internal readonly RuntimeModSnapshot Current, LastError;
            internal readonly long Generated;

            internal Publication(RuntimeModSnapshot current, RuntimeModSnapshot lastError, long generated)
            {
                Current = current;
                LastError = lastError;
                Generated = generated;
            }
        }

        private byte[] Encode(Publication item)
        {
            using var text = new StringWriter(CultureInfo.InvariantCulture);
            using var json = new JsonTextWriter(text);
            var serializer = JsonSerializer.Create();
            json.WriteStartObject();
            json.WritePropertyName("session");
            json.WriteValue(session);
            json.WritePropertyName("generated");
            json.WriteValue(item.Generated);
            json.WritePropertyName("snapshot");
            serializer.Serialize(json, item.Current);
            if (item.LastError != null)
            {
                json.WritePropertyName("lastError");
                serializer.Serialize(json, item.LastError);
            }
            json.WriteEndObject();
            json.Flush();
            byte[] payload = Utf8.GetBytes(text.ToString());
            if (payload.Length > MaxBytes)
                throw new IOException("Runtime mod status exceeds the size limit.");
            return payload;
        }

        private void Write(Publication item, CancellationToken token)
        {
            token.ThrowIfCancellationRequested();
            byte[] payload = Encode(item);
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
                temporary = Path.Combine(directory, "runtime-mod-status-" + Guid.NewGuid().ToString("N") + ".tmp");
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

        public void Dispose()
        {
            if (stopped)
                return;
            stopped = true;
            if (pending != null)
                coalesced++;
            pending = null;
            current = lastError = null;
            cancellation.Cancel();
            if (writing == null)
                cancellation.Dispose();
            else
                writing.ContinueWith(completed =>
                {
                    if (completed.IsFaulted)
                        _ = completed.Exception;
                    cancellation.Dispose();
                }, TaskScheduler.Default);
            log.LogInfo("Runtime mod status writer stopped. " + Counts());
        }

        private string Counts() =>
            $"scheduled={scheduled} written={written} coalesced={coalesced} failed={failed}";
    }
}
