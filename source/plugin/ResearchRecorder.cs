using System;
using System.Collections.Concurrent;
using System.Diagnostics;
using System.Globalization;
using System.IO;
using System.Text;
using System.Threading;
using System.Threading.Tasks;

namespace PlanetCrafterPlayerSync
{
    internal sealed class ResearchRecorder : IDisposable
    {
        internal const int QueueLimit = 4096;
        internal const long CaptureLimit = 32L * 1024 * 1024;
        internal const long DirectoryLimit = 1024L * 1024 * 1024;
        private const int FooterReserve = 1024;
        private const int DirectoryEntries = 2048;
        private static readonly UTF8Encoding Utf8 = new UTF8Encoding(false);

        private readonly string root;
        private readonly string session;
        private readonly int queueLimit;
        private readonly long captureLimit;
        private readonly long directoryLimit;
        private readonly Action beforeOpen;
        private readonly long started = Stopwatch.GetTimestamp();
        private readonly ConcurrentQueue<Row> rows = new ConcurrentQueue<Row>();
        private int closing;
        private int producers;
        private int reserved;
        private long accepted;
        private long rejected;
        private long invalid;
        private long abandoned;
        private long written;
        private long writtenBytes;
        private int parts;
        private long nextId;
        private string state = "opening";

        internal ResearchRecorder(string root, string session) :
            this(root, session, QueueLimit, CaptureLimit, DirectoryLimit)
        {
        }

        internal ResearchRecorder(string root, string session, int queueLimit, long captureLimit,
            long directoryLimit, Action beforeOpen = null)
        {
            if (string.IsNullOrEmpty(root)) throw new ArgumentException("A research root is required.", nameof(root));
            if (!Guid.TryParseExact(session, "N", out Guid captureId) || captureId == Guid.Empty)
                throw new ArgumentException("A local capture identifier is required.", nameof(session));
            if (queueLimit < 1 || queueLimit > QueueLimit || captureLimit < 2 * FooterReserve ||
                captureLimit > CaptureLimit || directoryLimit < captureLimit || directoryLimit > DirectoryLimit)
                throw new ArgumentOutOfRangeException(nameof(queueLimit), "Research capture limits are invalid.");
            this.root = root;
            this.session = captureId.ToString("N");
            this.queueLimit = queueLimit;
            this.captureLimit = captureLimit;
            this.directoryLimit = directoryLimit;
            this.beforeOpen = beforeOpen;
            Completion = Task.Factory.StartNew(Write, CancellationToken.None,
                TaskCreationOptions.LongRunning, TaskScheduler.Default);
        }

        internal Task Completion { get; }
        internal long NextId() => Interlocked.Increment(ref nextId);

        internal string Status
        {
            get
            {
                int partCount = Volatile.Read(ref parts);
                return string.Format(CultureInfo.InvariantCulture,
                    "state={0} accepted={1} written={2} dropped={3} queue_full={4} invalid={5} abandoned={6} bytes={7} parts={8} rotations={9}",
                    Volatile.Read(ref state), Interlocked.Read(ref accepted), Interlocked.Read(ref written), Dropped,
                    Interlocked.Read(ref rejected), Interlocked.Read(ref invalid),
                    Interlocked.Read(ref abandoned), Interlocked.Read(ref writtenBytes),
                    partCount, Math.Max(0, partCount - 1));
            }
        }

        private long Dropped => Interlocked.Read(ref rejected) + Interlocked.Read(ref invalid) +
            Interlocked.Read(ref abandoned);

        // Strings are controlled instrumentation labels. The writer never receives game
        // objects, save names, coordinates, account identifiers or exception messages.
        internal void Emit(string kind, string target = "", long id = 0, long parent = 0,
            long a = 0, long b = 0, long c = 0, string tag = "")
        {
            if (Volatile.Read(ref closing) != 0) return;
            Interlocked.Increment(ref producers);
            try
            {
                if (Volatile.Read(ref closing) != 0) return;
                if (kind == "recorder" || !Label(kind, 48, false) || !Label(target, 192, true) ||
                    !Label(tag, 192, true))
                {
                    Interlocked.Increment(ref invalid);
                    return;
                }
                if (Interlocked.Increment(ref reserved) > queueLimit)
                {
                    Interlocked.Decrement(ref reserved);
                    Interlocked.Increment(ref rejected);
                    return;
                }
                rows.Enqueue(new Row(kind, target, ElapsedMicroseconds(), id, parent, a, b, c, tag));
                Interlocked.Increment(ref accepted);
            }
            finally { Interlocked.Decrement(ref producers); }
        }

        public void Dispose() => Interlocked.Exchange(ref closing, 1);

        private long ElapsedMicroseconds() =>
            (long)((Stopwatch.GetTimestamp() - started) * (1000000.0 / Stopwatch.Frequency));

        private static bool Label(string text, int limit, bool allowEmpty)
        {
            if (text == null || text.Length > limit || (!allowEmpty && text.Length == 0)) return false;
            foreach (char c in text)
            {
                if (!((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
                    c == '.' || c == '_' || c == '+' || c == ':' || c == '/' ||
                    c == '(' || c == ')' || c == '-'))
                    return false;
            }
            return true;
        }

        private void Write()
        {
            try
            {
                beforeOpen?.Invoke();
                string directory = OpenDirectory(root);
                using (AcquireWriter(directory))
                {
                    long limit = AvailableBytes(directory, out int availableEntries);
                    if (limit < 2 * FooterReserve || availableEntries == 0)
                    {
                        StopAndDiscard();
                        Volatile.Write(ref state, "directory-cap");
                        return;
                    }
                    Volatile.Write(ref state, WriteCapture(directory, limit, availableEntries));
                }
            }
            catch (Exception error)
            {
                StopAndDiscard();
                Volatile.Write(ref state, "failed-" + error.GetType().Name);
            }
        }

        private FileStream OpenPart(string directory, int number)
        {
            RequireDirectory(directory);
            string suffix = number == 1 ? "" : ".part" + number.ToString("D4", CultureInfo.InvariantCulture);
            string path = Path.Combine(directory, "research-" + session + suffix + ".jsonl");
            var file = new FileStream(path, FileMode.CreateNew, FileAccess.Write, FileShare.Read);
            Volatile.Write(ref parts, number);
            return file;
        }

        private string WriteCapture(string directory, long limit, int availableEntries)
        {
            int part = 1;
            FileStream file = OpenPart(directory, part);
            try
            {
                long sequence = 1;
                WriteLine(file, Encode(sequence, 0, new Row("recorder", "start", 0)));
                file.Flush();
                Volatile.Write(ref state, "recording");
                long lastTimestamp = 0;
                long flushAfter = Stopwatch.GetTimestamp() + Stopwatch.Frequency;
                string reason = "closed";
                while (true)
                {
                    if (rows.TryDequeue(out Row row))
                    {
                        Interlocked.Decrement(ref reserved);
                        try
                        {
                            // A producer can be suspended between sampling the clock and
                            // publishing its row. The sequence follows queue publication.
                            lastTimestamp = Math.Max(lastTimestamp, row.Us);
                            byte[] bytes = Encode(sequence + 1, lastTimestamp, row);
                            bool rotate = file.Position + bytes.Length > captureLimit - FooterReserve;
                            if (Interlocked.Read(ref writtenBytes) + bytes.Length > limit - FooterReserve ||
                                (rotate && part >= availableEntries))
                            {
                                Interlocked.Increment(ref abandoned);
                                StopAndDiscard();
                                reason = "directory-cap";
                                break;
                            }
                            if (rotate)
                            {
                                file.Flush(true);
                                file.Dispose();
                                file = null;
                                file = OpenPart(directory, ++part);
                                flushAfter = Stopwatch.GetTimestamp() + Stopwatch.Frequency;
                            }
                            WriteLine(file, bytes);
                            Interlocked.Increment(ref written);
                            sequence++;
                        }
                        catch
                        {
                            Interlocked.Increment(ref abandoned);
                            throw;
                        }
                    }
                    else if (Volatile.Read(ref closing) != 0 && Volatile.Read(ref producers) == 0 && rows.IsEmpty)
                        break;
                    else Thread.Sleep(25);

                    if (Stopwatch.GetTimestamp() >= flushAfter)
                    {
                        file.Flush();
                        flushAfter = Stopwatch.GetTimestamp() + Stopwatch.Frequency;
                    }
                }
                WriteLine(file, Encode(sequence + 1, Math.Max(lastTimestamp, ElapsedMicroseconds()),
                    new Row("recorder", "summary", 0, a: Interlocked.Read(ref accepted),
                    b: Dropped, c: Interlocked.Read(ref written), tag: reason)));
                file.Flush(true);
                return reason;
            }
            finally { file?.Dispose(); }
        }

        private void StopAndDiscard()
        {
            Interlocked.Exchange(ref closing, 1);
            // Only the writer waits. Producers already inside Emit have bounded work
            // using the concurrent queue and never wait for storage or the writer.
            var spin = new SpinWait();
            while (Volatile.Read(ref producers) != 0) spin.SpinOnce();
            while (rows.TryDequeue(out _))
            {
                Interlocked.Increment(ref abandoned);
                Interlocked.Decrement(ref reserved);
            }
        }

        private byte[] Encode(long sequence, long us, Row row) => Utf8.GetBytes(string.Format(CultureInfo.InvariantCulture,
            "{{\"v\":1,\"session\":\"{0}\",\"seq\":{1},\"us\":{2},\"kind\":\"{3}\"," +
            "\"target\":\"{4}\",\"id\":{5},\"parent\":{6},\"a\":{7},\"b\":{8},\"c\":{9},\"tag\":\"{10}\"}}\n",
            session, sequence, us, row.Kind, row.Target, row.Id, row.Parent, row.A, row.B, row.C, row.Tag));

        private void WriteLine(FileStream file, byte[] line)
        {
            file.Write(line, 0, line.Length);
            Interlocked.Add(ref writtenBytes, line.Length);
        }

        private long AvailableBytes(string directory, out int availableEntries)
        {
            long available = directoryLimit;
            int visited = 0;
            string prefix = "research-" + session;
            availableEntries = 0;
            foreach (string entry in Directory.EnumerateFileSystemEntries(directory))
            {
                if (++visited > DirectoryEntries) return 0;
                string name = Path.GetFileName(entry);
                if (!name.StartsWith("research-", StringComparison.Ordinal) ||
                    !name.EndsWith(".jsonl", StringComparison.Ordinal)) continue;
                RequireRegular(entry);
                if (name == prefix + ".jsonl" || name.StartsWith(prefix + ".part", StringComparison.Ordinal))
                    throw new IOException("Research capture identifier is already in use.");
                long bytes = new FileInfo(entry).Length;
                if (bytes >= available) return 0;
                available -= bytes;
            }
            availableEntries = DirectoryEntries - visited;
            return available;
        }

        private static string OpenDirectory(string root)
        {
            string selectedRoot = Path.GetFullPath(root);
            RequireDirectory(selectedRoot);
            var area = Path.Combine(selectedRoot, "PlayerSync");
            Directory.CreateDirectory(area);
            RequireDirectory(area);
            var research = Path.Combine(area, "Research");
            Directory.CreateDirectory(research);
            RequireDirectory(research);
            return research;
        }

        private static FileStream AcquireWriter(string directory)
        {
            var lease = Path.Combine(directory, "writer.lock");
            for (int attempt = 0; ; attempt++)
            {
                RequireDirectory(directory);
                try { RequireRegular(lease); }
                catch (FileNotFoundException) { }
                try { return new FileStream(lease, FileMode.OpenOrCreate, FileAccess.ReadWrite, FileShare.None); }
                catch (IOException) when (attempt < 10) { Thread.Sleep(100); }
            }
        }

        private static void RequireDirectory(string path)
        {
            if ((File.GetAttributes(path) & (FileAttributes.Directory | FileAttributes.ReparsePoint |
                FileAttributes.Device)) != FileAttributes.Directory)
                throw new IOException("Unsupported research directory.");
        }

        private static void RequireRegular(string path)
        {
            if ((File.GetAttributes(path) & (FileAttributes.Directory | FileAttributes.ReparsePoint |
                FileAttributes.Device)) != 0)
                throw new IOException("Unsupported research file.");
        }

        private readonly struct Row
        {
            internal readonly string Kind, Target, Tag;
            internal readonly long Us, Id, Parent, A, B, C;

            internal Row(string kind, string target, long us, long id = 0, long parent = 0,
                long a = 0, long b = 0, long c = 0, string tag = "")
            {
                Kind = kind;
                Target = target;
                Tag = tag;
                Us = us;
                Id = id;
                Parent = parent;
                A = a;
                B = b;
                C = c;
            }
        }
    }
}
