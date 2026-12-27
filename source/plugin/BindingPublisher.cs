using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Runtime.InteropServices;
using System.Text;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Logging;

namespace PlanetCrafterPlayerSync
{
    // Tick and Dispose are called on the Unity thread. The worker receives only
    // copied values and never accesses Unity, the configuration, or the logger.
    internal sealed class BindingPublisher : IDisposable
    {
        private const int MaxRows = 256;
        private const int MaxBytes = 256 * 1024;
        private static readonly long Heartbeat = Stopwatch.Frequency * 15L;
        private static readonly UTF8Encoding Utf8 = new UTF8Encoding(false, true);
        private static readonly SemaphoreSlim WriterGate = new SemaphoreSlim(1);
        private static readonly string[] Keys =
            { "id", "mod", "section", "action", "device", "chord", "context", "status", "reason" };
        private readonly string root;
        private readonly string session = Guid.NewGuid().ToString("N");
        private readonly ManualLogSource log;
        private readonly CancellationTokenSource cancellation = new CancellationTokenSource();
        private IReadOnlyList<BindingRow> observed;
        private Snapshot current, pending;
        private Task<WriteResult> writing;
        private long nextHeartbeat;
        private int scheduled, written, failed, omitted, coalesced;
        private bool stopped;

        internal string Session => session;

        internal BindingPublisher(string root, ManualLogSource log)
        {
            this.root = root;
            this.log = log;
        }

        internal void Tick(IReadOnlyList<BindingRow> rows)
        {
            if (stopped)
                return;
            PollWriter();
            if (rows == null)
            {
                observed = null;
                current = pending = null;
                return;
            }

            var now = Stopwatch.GetTimestamp();
            bool changed = false;
            if (!ReferenceEquals(observed, rows))
            {
                observed = rows;
                var captured = Capture(rows);
                changed = current == null || !current.SameContent(captured);
                current = captured;
            }
            if (changed || now >= nextHeartbeat)
            {
                if (pending != null)
                    coalesced++;
                pending = new Snapshot(current.Rows, current.Omitted, DateTimeOffset.UtcNow.ToUnixTimeSeconds());
                nextHeartbeat = now + Heartbeat;
            }
            if (writing != null || pending == null)
                return;
            var snapshot = pending;
            pending = null;
            var token = cancellation.Token;
            scheduled++;
            writing = Task.Run(() => Write(snapshot, token));
        }

        private void PollWriter()
        {
            if (writing == null || !writing.IsCompleted)
                return;
            var result = writing.IsFaulted
                ? new WriteResult { Error = writing.Exception.GetBaseException().GetType().Name }
                : writing.GetAwaiter().GetResult();
            writing = null;
            if (result.Error != null)
            {
                failed++;
                log.LogWarning($"Binding snapshot write failed. error={result.Error} " +
                    $"failed={failed} scheduled={scheduled} coalesced={coalesced} workerMs={result.Elapsed}");
                return;
            }
            written++;
            omitted += result.Omitted;
            if (written == 1 || written % 4 == 0 || result.Omitted != 0)
                log.LogInfo($"Binding snapshots written={written} scheduled={scheduled} failed={failed} " +
                    $"coalesced={coalesced} omitted={omitted} rows={result.Rows} bytes={result.Bytes} workerMs={result.Elapsed}");
        }

        public void Dispose()
        {
            if (stopped)
                return;
            stopped = true;
            pending = current = null;
            observed = null;
            cancellation.Cancel();
            cancellation.Dispose();
        }

        private sealed class Row
        {
            internal readonly string[] Values;
            internal readonly bool Editable;

            internal Row(string[] values, bool editable)
            {
                Values = values;
                Editable = editable;
            }
        }

        private sealed class Snapshot
        {
            internal readonly Row[] Rows;
            internal readonly int Omitted;
            internal readonly long Generated;

            internal Snapshot(Row[] rows, int omitted, long generated = 0)
            {
                Rows = rows;
                Omitted = omitted;
                Generated = generated;
            }

            internal bool SameContent(Snapshot other)
            {
                if (Rows.Length != other.Rows.Length || Omitted != other.Omitted)
                    return false;
                for (int i = 0; i < Rows.Length; i++)
                {
                    if (Rows[i].Editable != other.Rows[i].Editable)
                        return false;
                    for (int field = 0; field < Keys.Length; field++)
                    {
                        if (Rows[i].Values[field] != other.Rows[i].Values[field])
                            return false;
                    }
                }
                return true;
            }
        }

        private static Snapshot Capture(IReadOnlyList<BindingRow> source)
        {
            int count = Math.Min(source.Count, MaxRows);
            var rows = new List<Row>(count);
            var ids = new HashSet<string>(StringComparer.Ordinal);
            for (int i = 0; i < count; i++)
            {
                var binding = source[i];
                if (binding == null || binding.Input == null)
                    continue;
                var id = Text(binding.Id, 240);
                var mod = Text(binding.Mod, 120);
                var action = Text(binding.Action, 160);
                if (string.IsNullOrWhiteSpace(id) || id != binding.Id || !ValidStatus(binding.Status) ||
                    string.IsNullOrWhiteSpace(mod) || string.IsNullOrWhiteSpace(action) || !ids.Add(id))
                    continue;
                rows.Add(new Row(new[] {
                    id, mod, Text(binding.Section, 100), action,
                    Text(binding.Device, 30), Text(binding.Chord, 100), Text(binding.Context, 96),
                    binding.Status, Text(binding.Reason, 200)
                }, binding.Editable));
            }
            return new Snapshot(rows.ToArray(), source.Count - rows.Count);
        }

        private static bool ValidStatus(string status) =>
            status == "unique" || status == "shared" || status == "protected" || status == "conflict" ||
            status == "advisory" || status == "disabled" || status == "unbound";

        // Hard limits apply to UTF-8 bytes. Keep whole code points and filter
        // control characters without scanning arbitrary-length source strings.
        private static string Text(string value, int limit)
        {
            if (string.IsNullOrEmpty(value))
                return "";
            int scan = Math.Min(value.Length, limit);
            var text = new StringBuilder(scan);
            int budget = limit;
            for (int i = 0; i < scan && budget > 0; i++)
            {
                char letter = value[i];
                if (char.IsControl(letter))
                    continue;
                if (char.IsHighSurrogate(letter) && i + 1 < value.Length && char.IsLowSurrogate(value[i + 1]))
                {
                    if (budget < 4)
                        break;
                    text.Append(letter).Append(value[++i]);
                    budget -= 4;
                    continue;
                }
                if (char.IsSurrogate(letter))
                    continue;
                int width = letter < 128 ? 1 : letter < 2048 ? 2 : 3;
                if (budget < width)
                    break;
                text.Append(letter);
                budget -= width;
            }
            return text.ToString();
        }

        private sealed class WriteResult
        {
            internal int Rows, Omitted, Bytes;
            internal long Elapsed;
            internal string Error;
        }

        private WriteResult Write(Snapshot snapshot, CancellationToken token)
        {
            var timer = Stopwatch.StartNew();
            var result = new WriteResult();
            string basePath = null, directory = null, temporary = null;
            bool created = false, acquired = false;
            try
            {
                token.ThrowIfCancellationRequested();
                var payload = Encode(snapshot, result);
                WriterGate.Wait(token);
                acquired = true;
                basePath = Path.GetFullPath(root);
                if (basePath.Length > Path.GetPathRoot(basePath).Length)
                    basePath = basePath.TrimEnd(Path.DirectorySeparatorChar, Path.AltDirectorySeparatorChar);
                ValidateDirectory(basePath);
                directory = Path.Combine(basePath, "PlayerSync");
                Directory.CreateDirectory(directory);
                ValidateDirectory(directory);
                string target = Path.Combine(directory, "bindings.json");
                ValidateTarget(target);
                temporary = Path.Combine(directory, "bindings-" + Guid.NewGuid().ToString("N") + ".tmp");
                using (var stream = new FileStream(temporary, FileMode.CreateNew, FileAccess.Write, FileShare.None))
                {
                    created = true;
                    stream.Write(payload, 0, payload.Length);
                    stream.Flush(true);
                }
                ValidateDirectory(basePath);
                ValidateDirectory(directory);
                ValidateTarget(target);
                token.ThrowIfCancellationRequested();
                RenameSnapshot(temporary, target);
                created = false;
            }
            catch (Exception error)
            {
                result.Error = error.GetType().Name;
            }
            finally
            {
                if (created)
                {
                    try
                    {
                        ValidateDirectory(basePath);
                        ValidateDirectory(directory);
                        File.Delete(temporary);
                    }
                    catch (Exception)
                    {
                        result.Error += " (temporary file cleanup failed)";
                    }
                }
                if (acquired)
                    WriterGate.Release();
                result.Elapsed = timer.ElapsedMilliseconds;
            }
            return result;
        }

        private byte[] Encode(Snapshot snapshot, WriteResult result)
        {
            var json = new StringBuilder();
            json.Append("{\"schema\":1,\"generated\":")
                .Append(snapshot.Generated.ToString(System.Globalization.CultureInfo.InvariantCulture))
                .Append(",\"session\":\"").Append(session).Append("\",\"rows\":[");
            int remaining = MaxBytes - Utf8.GetByteCount(json.ToString()) - 2;
            foreach (var row in snapshot.Rows)
            {
                var fields = new StringBuilder();
                fields.Append(result.Rows == 0 ? "{" : ",{");
                for (int i = 0; i < Keys.Length; i++)
                {
                    fields.Append('"').Append(Keys[i]).Append("\":");
                    AppendString(fields, row.Values[i]);
                    fields.Append(',');
                }
                fields.Append(row.Editable ? "\"editable\":true}" : "\"editable\":false}");
                var encoded = fields.ToString();
                remaining -= Utf8.GetByteCount(encoded);
                if (remaining < 0)
                    break;
                json.Append(encoded);
                result.Rows++;
            }
            var payload = Utf8.GetBytes(json.Append("]}").ToString());
            result.Bytes = payload.Length;
            result.Omitted = snapshot.Omitted + snapshot.Rows.Length - result.Rows;
            return payload;
        }

        private static void AppendString(StringBuilder json, string value)
        {
            json.Append('"');
            foreach (char letter in value)
            {
                if (letter == '"' || letter == '\\')
                    json.Append('\\');
                json.Append(letter);
            }
            json.Append('"');
        }

        internal static void ValidateDirectory(string path)
        {
            // The BepInEx root is the boundary. Wine can present its drive and
            // host mount directories above the selected root as reparse points.
            var attributes = File.GetAttributes(path);
            if ((attributes & (FileAttributes.Directory | FileAttributes.ReparsePoint | FileAttributes.Device)) !=
                FileAttributes.Directory)
                throw new IOException("The Player Sync snapshot folder contains an unsupported path component.");
        }

        internal static void ValidateTarget(string path)
        {
            try
            {
                var attributes = File.GetAttributes(path);
                if ((attributes & (FileAttributes.Directory | FileAttributes.ReparsePoint | FileAttributes.Device)) != 0)
                    throw new IOException("The existing Player Sync snapshot is not a regular file.");
            }
            catch (FileNotFoundException)
            {
            }
        }

        // Replace only the directory entry. Wine may expose a Unix symlink to
        // a file without the ReparsePoint flag. File.Replace can follow that
        // link when removing the old file, while a same-volume rename does not.
        internal static void RenameSnapshot(string temporary, string target)
        {
            if (Environment.OSVersion.Platform == PlatformID.Win32NT)
            {
                const uint replaceExisting = 1;
                const uint writeThrough = 8;
                if (MoveFileExW(temporary, target, replaceExisting | writeThrough))
                    return;
            }
            else if (RenameUnix(temporary, target) == 0)
                return;

            throw new IOException("Could not rename the Player Sync snapshot.", new System.ComponentModel.Win32Exception());
        }

        [DllImport("kernel32.dll", CharSet = CharSet.Unicode, ExactSpelling = true, SetLastError = true)]
        [return: MarshalAs(UnmanagedType.Bool)]
        private static extern bool MoveFileExW(string existingPath, string newPath, uint flags);

        [DllImport("libc", EntryPoint = "rename", SetLastError = true)]
        private static extern int RenameUnix(string existingPath, string newPath);
    }
}
