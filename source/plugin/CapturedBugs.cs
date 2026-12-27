using System;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Text;
using System.Threading;
using UnityEngine;

namespace PlanetCrafterPlayerSync
{
    internal sealed class CapturedBug
    {
        internal readonly string Id;
        internal readonly ErrorPreview Preview;
        internal readonly DateTime SavedUtc;
        private readonly byte[] reviewedDraft;

        internal CapturedBug(string id, ErrorPreview preview, DateTime savedUtc, byte[] reviewedDraft)
        {
            Id = id;
            Preview = preview;
            SavedUtc = savedUtc;
            this.reviewedDraft = reviewedDraft;
        }

        internal bool Matches(byte[] bytes) => reviewedDraft.SequenceEqual(bytes);
    }

    internal sealed class CapturedBugScan
    {
        internal CapturedBug[] Entries = Array.Empty<CapturedBug>();
        internal int Skipped, Invalid;
        internal bool Truncated;
        internal string Error;
    }

    internal sealed class CapturedBugSubmission
    {
        internal string[] ConfirmedIds = Array.Empty<string>();
        internal int Failed, Changed, CleanupFailed, Cancelled;
    }

    internal sealed class CapturedBugSelection
    {
        private CapturedBug[] entries = Array.Empty<CapturedBug>();
        private readonly HashSet<string> selected = new HashSet<string>(StringComparer.Ordinal);

        internal int Count => selected.Count;
        internal bool Contains(string id) => selected.Contains(id);

        internal void Replace(CapturedBug[] updated)
        {
            entries = updated;
            Clear();
        }

        internal void Set(string id, bool value)
        {
            if (!value)
                selected.Remove(id);
            else if (entries.Any(entry => entry.Id == id))
                selected.Add(id);
        }

        internal void SelectAll()
        {
            foreach (var entry in entries)
                selected.Add(entry.Id);
        }

        internal void Clear() => selected.Clear();
        internal CapturedBug[] Snapshot() => entries.Where(entry => selected.Contains(entry.Id)).ToArray();
    }

    // Directory reads, parsing, submissions and cleanup run on a worker.
    internal static class CapturedBugs
    {
        private const int MaxScanned = 4096;
        private const int MaxShown = 512;
        private static readonly UTF8Encoding Utf8 = new UTF8Encoding(false, true);
        private const FileAttributes Unsupported = FileAttributes.ReparsePoint | FileAttributes.Device;

        [Serializable]
        private sealed class Draft
        {
            public string id = null;
            public string kind = null;
            public string mod = null;
            public string summary = null;
            public string log = null;
            public string screenshot = null;
        }

        internal static CapturedBugScan Scan(string root)
        {
            var result = new CapturedBugScan();
            var entries = new SortedSet<CapturedBug>(Comparer<CapturedBug>.Create((left, right) =>
            {
                int byDate = right.SavedUtc.CompareTo(left.SavedUtc);
                return byDate == 0 ? StringComparer.Ordinal.Compare(left.Id, right.Id) : byDate;
            }));
            int scanned = 0;
            try
            {
                foreach (string path in Directory.EnumerateFiles(CheckedOutbox(root), "*.json"))
                {
                    if (++scanned > MaxScanned)
                    {
                        result.Truncated = true;
                        break;
                    }
                    string id = Path.GetFileNameWithoutExtension(path);
                    if (!DraftWriter.ValidId(id) || Path.GetExtension(path) != ".json")
                    {
                        result.Skipped++;
                        continue;
                    }
                    try
                    {
                        byte[] bytes = ReadDraft(path);
                        var draft = JsonUtility.FromJson<Draft>(Utf8.GetString(bytes));
                        if (draft == null || draft.id != id)
                        {
                            result.Invalid++;
                            continue;
                        }
                        // Legacy popup drafts carry their logger source. Manual
                        // drafts have an empty source and may carry attachments.
                        if (draft.kind != "bug" || string.IsNullOrWhiteSpace(draft.mod) ||
                            draft.log != "" || draft.screenshot != "")
                        {
                            result.Skipped++;
                            continue;
                        }
                        var preview = ErrorDelivery.Preview(draft.mod, draft.summary);
                        if (preview.Mod != draft.mod || preview.Summary != draft.summary)
                        {
                            result.Invalid++;
                            continue;
                        }
                        entries.Add(new CapturedBug(id, preview, File.GetLastWriteTimeUtc(path), bytes));
                        if (entries.Count > MaxShown)
                        {
                            entries.Remove(entries.Max);
                            result.Truncated = true;
                        }
                    }
                    catch (Exception error) when (FileError(error) || error is ArgumentException || error is InvalidOperationException)
                    {
                        result.Invalid++;
                    }
                }
            }
            catch (Exception error) when (error is FileNotFoundException || error is DirectoryNotFoundException)
            {
                // No captured reports have been saved yet, or the outbox was removed.
            }
            catch (Exception error) when (FileError(error))
            {
                result.Error = "Could not read the local report drafts.";
            }
            result.Entries = entries.ToArray();
            return result;
        }

        internal static CapturedBugSubmission Submit(string root, string session, CapturedBug[] selected,
            CancellationToken cancellation) =>
            Submit(root, session, selected, cancellation, ErrorDelivery.RequestReceipt);

        internal static CapturedBugSubmission Submit(string root, string session, CapturedBug[] selected,
            CancellationToken cancellation, Func<string, string, ErrorPreview, string> requestReceipt)
        {
            var result = new CapturedBugSubmission();
            var confirmed = new List<string>();
            for (int i = 0; i < selected.Length; i++)
            {
                if (cancellation.IsCancellationRequested)
                {
                    result.Cancelled = selected.Length - i;
                    break;
                }
                var bug = selected[i];
                if (!Matches(root, bug, out _))
                {
                    result.Changed++;
                    continue;
                }
                if (cancellation.IsCancellationRequested)
                {
                    result.Cancelled = selected.Length - i;
                    break;
                }
                if (requestReceipt(bug.Id, session, bug.Preview) == null)
                {
                    result.Failed++;
                    continue;
                }
                confirmed.Add(bug.Id);
                if (!Matches(root, bug, out string path))
                {
                    result.CleanupFailed++;
                    continue;
                }
                try
                {
                    // Delete the directory entry. Do not write through or replace
                    // a link whose attributes Wine did not expose.
                    File.Delete(path);
                }
                catch (Exception error) when (FileError(error))
                {
                    result.CleanupFailed++;
                }
            }
            result.ConfirmedIds = confirmed.ToArray();
            return result;
        }

        private static bool Matches(string root, CapturedBug bug, out string path)
        {
            path = null;
            if (!DraftWriter.ValidId(bug.Id))
                return false;
            try
            {
                path = Path.Combine(CheckedOutbox(root), bug.Id + ".json");
                return bug.Matches(ReadDraft(path));
            }
            catch (Exception error) when (FileError(error))
            {
                return false;
            }
        }

        private static string CheckedOutbox(string root)
        {
            CheckDirectory(root);
            var sync = Path.Combine(root, "PlayerSync");
            CheckDirectory(sync);
            var outbox = Path.Combine(sync, "outbox");
            CheckDirectory(outbox);
            return outbox;
        }

        private static void CheckDirectory(string path)
        {
            if ((File.GetAttributes(path) & (FileAttributes.Directory | Unsupported)) != FileAttributes.Directory)
                throw new IOException("The report outbox contains an unsupported directory.");
        }

        private static byte[] ReadDraft(string path)
        {
            if ((File.GetAttributes(path) & (FileAttributes.Directory | Unsupported)) != 0)
                throw new IOException("The report draft is not a regular file.");
            using (var stream = new FileStream(path, FileMode.Open, FileAccess.Read, FileShare.Read))
            {
                long length = stream.Length;
                if (length <= 0 || length > DraftWriter.MaxDraftBytes)
                    throw new IOException("The report draft is outside the size limit.");
                var bytes = new byte[(int)length];
                int offset = 0;
                while (offset < bytes.Length)
                {
                    int read = stream.Read(bytes, offset, bytes.Length - offset);
                    if (read == 0)
                        throw new IOException("The report draft was shortened while being read.");
                    offset += read;
                }
                if (stream.ReadByte() != -1)
                    throw new IOException("The report draft grew while being read.");
                return bytes;
            }
        }

        private static bool FileError(Exception error) =>
            error is IOException || error is UnauthorizedAccessException;
    }
}
