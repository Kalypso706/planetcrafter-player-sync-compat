using System;
using System.IO;
using System.Text;
using System.Text.RegularExpressions;
using UnityEngine;
using UnityEngine.Experimental.Rendering;

namespace PlanetCrafterPlayerSync
{
    internal sealed class DraftInput
    {
        internal readonly string Root;
        internal readonly string Kind;
        internal readonly string Summary;
        internal readonly bool IncludeLog;
        internal readonly string Id;
        internal readonly string Mod;

        internal DraftInput(string root, string kind, string summary, bool includeLog, string id = null, string mod = "")
        {
            Root = root;
            Kind = kind;
            Summary = summary;
            IncludeLog = includeLog;
            Id = id;
            Mod = mod;
        }
    }

    internal sealed class Screenshot
    {
        internal readonly byte[] Rgba;
        internal readonly int Width;
        internal readonly int Height;

        internal Screenshot(byte[] rgba, int width, int height)
        {
            Rgba = rgba;
            Width = width;
            Height = height;
        }
    }

    internal sealed class SaveResult
    {
        internal string Id;
        internal string Note;
        internal string Error;
        internal string Receipt;

        internal static SaveResult Failed(string reason, string id = null) =>
            new SaveResult { Id = id, Error = reason };
    }

    internal static class DraftWriter
    {
        internal const int MaxLogBytes = 24 * 1024;
        internal const int MaxImageBytes = 2 * 1024 * 1024;
        internal const int MaxDraftBytes = 64 * 1024;

        [Serializable]
        private sealed class Draft
        {
            public string id;
            public string kind;
            public string mod;
            public string summary;
            public string log;
            public string screenshot;
        }

        private static readonly TimeSpan RegexTimeout = TimeSpan.FromMilliseconds(100);
        private static readonly Regex Home = new Regex(
            @"(?i)(?:[a-z]:[\\/]+Users[\\/]+|[\\/](?:home|Users)[\\/])[^\\/\r\n""<>]+", RegexOptions.None, RegexTimeout);
        private static readonly Regex Email = new Regex(
            @"(?i)\b[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,}\b", RegexOptions.None, RegexTimeout);
        private static readonly Regex SensitiveLine = new Regex(
            @"(?im)^.*\b(?:authorization|bearer|password|secret|api[_ -]?key|access[_ -]?token|invite[_ -]?code|token)\b.*$", RegexOptions.None, RegexTimeout);

        internal static SaveResult Save(DraftInput input, Screenshot screenshot)
        {
            var id = input.Id ?? Guid.NewGuid().ToString("N");
            if (!ValidId(id))
                return SaveResult.Failed("The draft ID is invalid.");
            var temporarySuffix = "-" + Guid.NewGuid().ToString("N") + ".tmp";
            string partialDraft = null, partialImage = null, imagePath = null;
            bool imagePublished = false;
            try
            {
                var draft = new Draft
                {
                    id = id,
                    kind = input.Kind,
                    mod = input.Mod,
                    summary = input.Summary,
                    log = "",
                    screenshot = ""
                };
                string note = null;
                if (input.IncludeLog)
                {
                    try
                    {
                        draft.log = RecentLog(Path.Combine(input.Root, "LogOutput.log"));
                    }
                    catch (Exception error) when (error is IOException || error is UnauthorizedAccessException ||
                        error is RegexMatchTimeoutException)
                    {
                        note = "The log could not be read or redacted and was omitted.";
                    }
                }
                var outbox = Path.Combine(input.Root, "PlayerSync", "outbox");
                Directory.CreateDirectory(outbox);
                if (screenshot != null)
                {
                    draft.screenshot = draft.id + ".png";
                    imagePath = Path.Combine(outbox, draft.screenshot);
                    partialImage = imagePath + temporarySuffix;
                    var png = Encode(screenshot);
                    WriteNew(partialImage, png);
                    File.Move(partialImage, imagePath);
                    imagePublished = true;
                }
                var draftPath = Path.Combine(outbox, draft.id + ".json");
                partialDraft = draftPath + temporarySuffix;
                var json = Encoding.UTF8.GetBytes(JsonUtility.ToJson(draft));
                if (json.Length > MaxDraftBytes)
                {
                    draft.log = "";
                    note = "The encoded log exceeded the draft size limit and was omitted.";
                    json = Encoding.UTF8.GetBytes(JsonUtility.ToJson(draft));
                }
                WriteNew(partialDraft, json);
                File.Move(partialDraft, draftPath);
                return new SaveResult { Id = draft.id, Note = note };
            }
            catch (Exception error)
            {
                var cleanupFailed = !DeletePartial(partialDraft);
                cleanupFailed |= !DeletePartial(partialImage);
                if (imagePublished)
                    cleanupFailed |= !DeletePartial(imagePath);
                return SaveResult.Failed($"Draft could not be saved ({error.GetType().Name})." +
                    (cleanupFailed ? " The outbox may contain an incomplete attachment." : ""), id);
            }
        }

        internal static bool ValidId(string id)
        {
            if (id == null || id.Length != 32)
                return false;
            foreach (char character in id)
                if ((character < '0' || character > '9') && (character < 'a' || character > 'f'))
                    return false;
            return true;
        }

        private static void WriteNew(string path, byte[] bytes)
        {
            using (var stream = new FileStream(path, FileMode.CreateNew, FileAccess.Write, FileShare.None))
                stream.Write(bytes, 0, bytes.Length);
        }

        private static bool DeletePartial(string path)
        {
            if (path == null)
                return true;
            try { File.Delete(path); return true; }
            catch (IOException) { return false; }
            catch (UnauthorizedAccessException) { return false; }
        }

        private static byte[] Encode(Screenshot screenshot)
        {
            // Unity readback begins at the bottom row. PNG stores the top row first.
            var bytes = new byte[screenshot.Rgba.Length];
            int stride = screenshot.Width * 4;
            for (var row = 0; row < screenshot.Height; row++)
                Buffer.BlockCopy(screenshot.Rgba, row * stride, bytes,
                    (screenshot.Height - 1 - row) * stride, stride);
            var png = ImageConversion.EncodeArrayToPNG(bytes, GraphicsFormat.R8G8B8A8_UNorm,
                (uint)screenshot.Width, (uint)screenshot.Height, (uint)stride);
            if (png == null || png.Length == 0 || png.Length > MaxImageBytes)
                throw new IOException("Screenshot PNG failed or exceeded the size limit.");
            return png;
        }

        internal static string RecentLog(string path)
        {
            using (var stream = new FileStream(path, FileMode.Open, FileAccess.Read, FileShare.ReadWrite | FileShare.Delete))
            {
                long offset = Math.Max(0, stream.Length - MaxLogBytes);
                var bytes = new byte[MaxLogBytes];
                stream.Position = offset;
                int used = 0;
                while (used < bytes.Length)
                {
                    int n = stream.Read(bytes, used, bytes.Length - used);
                    if (n == 0)
                        break;
                    used += n;
                }
                // The first bytes might start in a private value or a UTF-8 code point.
                int start = offset == 0 ? 0 : Array.IndexOf(bytes, (byte)'\n', 0, used) + 1;
                if (offset > 0 && start == 0)
                    return "";
                var log = Encoding.UTF8.GetString(bytes, start, used - start);
                log = SensitiveLine.Replace(log, "<redacted line>");
                log = Home.Replace(log, "<user home>");
                log = Email.Replace(log, "<email>");
                var cleaned = new StringBuilder(log.Length);
                int budget = MaxLogBytes;
                foreach (char letter in log)
                {
                    if (char.IsControl(letter) && letter != '\t' && letter != '\r' && letter != '\n')
                        continue;
                    budget -= letter < 128 ? 1 : letter < 2048 ? 2 : 3;
                    if (budget < 0)
                        break;
                    cleaned.Append(letter);
                }
                return cleaned.ToString();
            }
        }
    }
}
