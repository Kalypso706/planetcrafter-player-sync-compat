using System;
using System.Collections.Generic;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Logging;
using UnityEngine;

namespace PlanetCrafterPlayerSync
{
    internal sealed class CapturedBugWindow
    {
        private const float ListWidth = 804f;
        private const float ListHeight = 300f;
        private const float TextWidth = ListWidth - 57f;
        private readonly string root;
        private readonly ManualLogSource log;
        private readonly CapturedBugSelection selection = new CapturedBugSelection();
        private readonly HashSet<string> confirmed = new HashSet<string>(StringComparer.Ordinal);
        private CapturedBug[] entries = Array.Empty<CapturedBug>();
        private Task<CapturedBugScan> scan;
        private Task<CapturedBugSubmission> submission;
        private CancellationTokenSource cancelSubmission;
        private Vector2 scroll;
        private float[] rowOffsets;
        private string[] rowTitles;
        private GUIStyle sourceStyle;
        private string scanStatus, sendStatus;
        private int sending;

        internal CapturedBugWindow(string root, ManualLogSource log)
        {
            this.root = root;
            this.log = log;
        }

        internal void Open()
        {
            selection.Clear();
            Refresh();
        }

        internal void Close() => selection.Clear();

        internal void StopAfterCurrent() => cancelSubmission?.Cancel();

        private void Refresh()
        {
            if (scan != null || submission != null) return;
            scan = Task.Run(() => CapturedBugs.Scan(root));
        }

        private void Submit(string session)
        {
            if (scan != null || submission != null) return;
            CapturedBug[] selected = selection.Snapshot();
            if (selected.Length == 0 || string.IsNullOrEmpty(session)) return;
            sending = selected.Length;
            sendStatus = null;
            cancelSubmission = new CancellationTokenSource();
            CancellationToken token = cancelSubmission.Token;
            submission = Task.Run(() => CapturedBugs.Submit(root, session, selected, token));
            log.LogInfo($"Captured bug submission started selected={sending}");
        }

        internal void Tick()
        {
            if (scan?.IsCompleted == true)
            {
                var result = scan.Status == TaskStatus.RanToCompletion ? scan.Result : null;
                if (result == null)
                    _ = scan.Exception;
                scan = null;
                var current = new List<CapturedBug>();
                if (result != null)
                    foreach (var entry in result.Entries)
                        if (!confirmed.Contains(entry.Id))
                            current.Add(entry);
                entries = current.ToArray();
                selection.Replace(entries);
                rowOffsets = null;
                scroll = Vector2.zero;
                scanStatus = result == null ? "Could not read captured bugs."
                    : result.Error ?? (result.Truncated ? "Some drafts were outside the scan limit. Find them in Player Sync Reports."
                    : result.Invalid > 0 ? "Some drafts could not be read. Check Player Sync Reports." : null);
                if (result == null)
                    log.LogWarning("Captured bug scan failed.");
                else
                    log.LogInfo($"Captured bug scan displayed={entries.Length} skipped={result.Skipped} " +
                        $"invalid={result.Invalid} truncated={result.Truncated} failed={result.Error != null}");
            }

            if (submission?.IsCompleted != true) return;
            var sent = submission.Status == TaskStatus.RanToCompletion ? submission.Result : null;
            if (sent == null)
                _ = submission.Exception;
            submission = null;
            cancelSubmission.Dispose();
            cancelSubmission = null;
            if (sent == null)
            {
                sendStatus = "Sending was interrupted. Review remaining drafts before retrying.";
                log.LogWarning($"Captured bug submission interrupted selected={sending}");
            }
            else
            {
                foreach (string id in sent.ConfirmedIds)
                    confirmed.Add(id);
                sendStatus = $"{sent.ConfirmedIds.Length} confirmed.";
                if (sent.Failed > 0) sendStatus += $" {sent.Failed} unconfirmed.";
                if (sent.Changed > 0) sendStatus += $" {sent.Changed} changed or missing.";
                if (sent.Cancelled > 0) sendStatus += $" {sent.Cancelled} stopped.";
                if (sent.CleanupFailed > 0) sendStatus += $" {sent.CleanupFailed} could not be removed from Reports.";
                log.LogInfo($"Captured bug submission selected={sending} confirmed={sent.ConfirmedIds.Length} " +
                    $"unconfirmed={sent.Failed} changed={sent.Changed} stopped={sent.Cancelled} cleanupFailed={sent.CleanupFailed}");
            }
            Refresh();
        }

        internal void Draw(GUIStyle descriptionStyle, string session, Action openManual)
        {
            bool enabled = GUI.enabled;
            bool sendingReports = submission != null;
            bool ready = enabled && scan == null && !sendingReports;
            GUI.Label(new Rect(18f, 50f, ListWidth, 28f),
                "Review and select captured bugs to send their source and summary to playersync.active-iq.com.", descriptionStyle);
            GUI.enabled = ready && selection.Count < entries.Length;
            if (GUI.Button(new Rect(18f, 81f, 94f, 28f), "Select all")) selection.SelectAll();
            GUI.enabled = ready && selection.Count > 0;
            if (GUI.Button(new Rect(120f, 81f, 94f, 28f), "Clear all")) selection.Clear();
            GUI.enabled = ready;
            if (GUI.Button(new Rect(222f, 81f, 94f, 28f), "Refresh")) Refresh();
            GUI.enabled = enabled;
            if (GUI.Button(new Rect(655f, 81f, 167f, 28f), "New manual report"))
            {
                openManual();
                return;
            }

            if (entries.Length > 0)
                DrawRows(descriptionStyle, ready);
            else if (scan == null && scanStatus == null)
                GUI.Label(new Rect(18f, 132f, ListWidth, 27f), "No captured bugs waiting to be sent.", descriptionStyle);

            string progress = sendingReports ? $"Sending {sending} selected reports…" :
                scan != null ? "Reading captured bugs…" : scanStatus;
            if (!sendingReports && sendStatus != null)
                progress = progress == null ? sendStatus : sendStatus + " " + progress;
            GUI.Label(new Rect(18f, 431f, ListWidth, 46f), progress ?? "", descriptionStyle);

            if (sendingReports)
            {
                GUI.enabled = enabled && !cancelSubmission.IsCancellationRequested;
                string label = cancelSubmission.IsCancellationRequested ? "Stopping after current" : "Stop after current";
                if (GUI.Button(new Rect(622f, 482f, 200f, 30f), label)) StopAfterCurrent();
            }
            else
            {
                GUI.enabled = ready && selection.Count > 0 && !string.IsNullOrEmpty(session);
                if (GUI.Button(new Rect(622f, 482f, 200f, 30f), $"Send selected ({selection.Count})")) Submit(session);
                GUI.enabled = enabled;
                if (entries.Length > 0 && string.IsNullOrEmpty(session))
                    GUI.Label(new Rect(18f, 483f, 590f, 30f), "Waiting for the Player Sync game session.", descriptionStyle);
            }
            GUI.enabled = enabled;
        }

        private void DrawRows(GUIStyle descriptionStyle, bool interactive)
        {
            if (sourceStyle == null)
                sourceStyle = new GUIStyle(descriptionStyle) { fontStyle = FontStyle.Bold, richText = false };
            if (rowOffsets == null)
            {
                rowOffsets = new float[entries.Length + 1];
                rowTitles = new string[entries.Length];
                for (int i = 0; i < entries.Length; i++)
                {
                    var entry = entries[i];
                    rowTitles[i] = entry.SavedUtc == DateTime.MinValue ? entry.Preview.Mod
                        : $"{entry.Preview.Mod}  ·  {entry.SavedUtc.ToLocalTime():g}";
                    float source = sourceStyle.CalcHeight(new GUIContent(rowTitles[i]), TextWidth);
                    float summary = descriptionStyle.CalcHeight(new GUIContent(entry.Preview.Summary), TextWidth);
                    rowOffsets[i + 1] = rowOffsets[i] + source + summary + 18f;
                }
            }

            scroll = GUI.BeginScrollView(new Rect(18f, 119f, ListWidth, ListHeight), scroll,
                new Rect(0f, 0f, ListWidth - 21f, rowOffsets[entries.Length]));
            try
            {
                for (int i = 0; i < entries.Length; i++)
                {
                    float y = rowOffsets[i];
                    if (rowOffsets[i + 1] < scroll.y) continue;
                    if (y > scroll.y + ListHeight) break;
                    var entry = entries[i];
                    bool previous = selection.Contains(entry.Id);
                    GUI.enabled = interactive;
                    bool selected = GUI.Toggle(new Rect(5f, y + 5f, 23f, 23f), previous, "");
                    if (selected != previous) selection.Set(entry.Id, selected);
                    GUI.enabled = true;
                    float sourceHeight = sourceStyle.CalcHeight(new GUIContent(rowTitles[i]), TextWidth);
                    GUI.Label(new Rect(34f, y + 4f, TextWidth, sourceHeight), rowTitles[i], sourceStyle);
                    GUI.Label(new Rect(34f, y + sourceHeight + 6f, TextWidth, rowOffsets[i + 1] - y - sourceHeight - 9f),
                        entry.Preview.Summary, descriptionStyle);
                }
            }
            finally
            {
                GUI.EndScrollView();
            }
        }
    }
}
