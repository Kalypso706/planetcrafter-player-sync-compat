using System;
using System.Globalization;
using System.IO;
using System.Text;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Logging;

namespace PlanetCrafterPlayerSync
{
    internal sealed class SessionReceiptWriter : IDisposable
    {
        private const int MaxReceiptBytes = 8 * 1024;
        private static readonly SemaphoreSlim WriterGate = new SemaphoreSlim(1);
        private readonly string root;
        private readonly string session;
        private readonly ManualLogSource log;
        private readonly CancellationTokenSource stop = new CancellationTokenSource();
        private Task worker;
        private Receipt pending;
        private int scheduled, saved, failed, replaced;

        internal SessionReceiptWriter(string root, string session, ManualLogSource log)
        {
            this.root = root;
            this.session = session;
            this.log = log;
        }

        internal void Stage(SessionDecision decision, bool live = false)
        {
            if (pending != null) replaced++;
            pending = new Receipt(decision, live);
        }

        internal void Tick()
        {
            if (worker != null && worker.IsCompleted)
            {
                if (worker.IsFaulted)
                {
                    failed++;
                    log.LogWarning("Session compatibility receipt could not be written (" +
                        worker.Exception.GetBaseException().GetType().Name + "). " + Counts());
                }
                else if (!worker.IsCanceled)
                {
                    saved++;
                    log.LogInfo("Session compatibility receipt updated. " + Counts());
                }
                worker = null;
            }
            if (worker != null || pending == null)
                return;
            var receipt = pending;
            pending = null;
            var token = stop.Token;
            scheduled++;
            worker = Task.Run(() => Write(receipt, token), token);
        }

        public void Dispose()
        {
            stop.Cancel();
            if (pending != null) replaced++;
            pending = null;
            if (worker != null)
            {
                // Observe shutdown faults after the Unity lifecycle has stopped polling.
                worker.ContinueWith(completed =>
                {
                    if (completed.IsFaulted) _ = completed.Exception;
                    stop.Dispose();
                }, TaskScheduler.Default);
            }
            else
            {
                stop.Dispose();
            }
            log.LogInfo("Session compatibility receipt writer stopped. " + Counts());
        }

        private string Counts() =>
            $"scheduled={scheduled} saved={saved} failed={failed} coalesced={replaced}";

        private void Write(Receipt receipt, CancellationToken token)
        {
            byte[] payload = Encode(receipt);
            if (payload.Length > MaxReceiptBytes)
                throw new IOException("Session compatibility receipt exceeded the size limit.");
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
                string target = Path.Combine(directory, "session-check.json");
                BindingPublisher.ValidateTarget(target);
                temporary = Path.Combine(directory, "session-check-" + Guid.NewGuid().ToString("N") + ".tmp");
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

        private byte[] Encode(Receipt receipt)
        {
            var json = new StringBuilder("{\"version\":1,\"session\":");
            AppendString(json, session);
            json.Append(",\"updated\":").Append(receipt.Updated.ToString(CultureInfo.InvariantCulture))
                .Append(receipt.Truncated ? ",\"truncated\":true" : ",\"truncated\":false")
                .Append(receipt.Live ? ",\"live\":true" : ",\"live\":false")
                .Append(",\"issues\":[");
            for (int index = 0; index < receipt.Issues.Length; index++)
            {
                if (index != 0) json.Append(',');
                var issue = receipt.Issues[index];
                json.Append("{\"id\":");
                AppendString(json, issue.Id);
                json.Append(",\"kind\":");
                AppendString(json, issue.Kind);
                json.Append(",\"expected\":");
                AppendString(json, issue.Expected);
                json.Append(",\"actual\":");
                AppendString(json, issue.Actual);
                json.Append('}');
            }
            return Encoding.UTF8.GetBytes(json.Append("]}").ToString());
        }

        private static void AppendString(StringBuilder json, string value)
        {
            json.Append('"');
            foreach (char letter in value ?? "")
            {
                if (letter == '"' || letter == '\\')
                    json.Append('\\');
                if (letter < 32)
                    json.Append("\\u").Append(((int)letter).ToString("x4", CultureInfo.InvariantCulture));
                else
                    json.Append(letter);
            }
            json.Append('"');
        }

        private sealed class Receipt
        {
            internal readonly long Updated = DateTimeOffset.UtcNow.ToUnixTimeSeconds();
            internal readonly bool Truncated;
            internal readonly bool Live;
            internal readonly SessionIssue[] Issues;

            internal Receipt(SessionDecision decision, bool live)
            {
                Truncated = decision?.Truncated == true;
                Live = live;
                Issues = decision?.Issues ?? Array.Empty<SessionIssue>();
            }
        }
    }
}
