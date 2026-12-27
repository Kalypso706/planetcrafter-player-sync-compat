using System;
using System.Collections.Generic;
using System.Linq;
using UnityEngine;

namespace PlanetCrafterPlayerSync
{
    internal sealed class SessionWindow
    {
        private const int RowHeight = 33;
        private const int Width = 784;
        private readonly SessionInventory inventory;
        private readonly Dictionary<string, string> minimumEdits =
            new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase);
        private Vector2 scroll;
        private string blockId = "";
        private string message;
        private bool reviewing, reviewingExtras, showIssues = true;

        internal SessionWindow(SessionInventory inventory) => this.inventory = inventory;

        internal void Open()
        {
            reviewing = false;
            reviewingExtras = false;
            showIssues = true;
            scroll = Vector2.zero;
            message = null;
            minimumEdits.Clear();
        }

        internal void Draw(GUIStyle descriptionStyle, bool hooksReady, SessionDecision lastDecision,
            Action retryJoin = null, SessionDecision runtimeHost = null, SessionDecision runtimeGuest = null,
            SessionIssue[] extras = null)
        {
            bool reviewingJoin = lastDecision?.Approved == false;
            SessionDecision decision = reviewingJoin ? lastDecision : runtimeGuest;
            if (reviewing)
            {
                if (GUI.Button(new Rect(650, 16, 118, 30), "Back to session"))
                    reviewing = false;
                else
                {
                    inventory.SettingsReview.Draw(descriptionStyle, decision);
                    return;
                }
            }
            if (reviewingExtras)
            {
                if (GUI.Button(new Rect(650, 16, 118, 30), "Back to session"))
                    reviewingExtras = false;
                else
                {
                    DrawExtras(extras, descriptionStyle);
                    return;
                }
            }

            bool initial = GUI.enabled;
            try
            {
                GUI.enabled = initial && hooksReady && inventory.ReadyToConfigure;
                bool enforce = GUI.Toggle(new Rect(20, 55, 280, 24), inventory.Enforce, "Enable host compatibility checks");
                bool share = GUI.Toggle(new Rect(308, 55, 290, 24), inventory.ShareManifest, "Share mod inventory when joining");
                bool strict = GUI.Toggle(new Rect(622, 55, 191, 24), inventory.Strict, "Strict mod parity");
                if (enforce != inventory.Enforce || share != inventory.ShareManifest || strict != inventory.Strict)
                    inventory.Configure(enforce, share, strict);
                GUI.enabled = initial;
                GUI.Label(new Rect(20, 82, 804, 41),
                    hooksReady
                        ? "When sharing is on, the host receives mod IDs, versions, and fingerprints of DLLs and supported gameplay settings. Turn sharing off here."
                        : "Multiplayer hooks are unavailable on this game build. Check BepInEx logs for details.", descriptionStyle);
                string status = inventory.Status;
                if (runtimeHost?.Approved == false)
                    status += " One or more connected guests need mod review.";
                GUI.Label(new Rect(20, 120, 660, 33), status, descriptionStyle);
                if (GUI.Button(new Rect(680, 120, 142, 28), "Refresh inventory")) inventory.Refresh();

                var issues = decision?.Approved == false ? decision.Issues : null;
                if (issues?.Length > 0 || decision?.Truncated == true)
                    showIssues = GUI.Toggle(new Rect(20, 155, 380, 25), showIssues,
                        reviewingJoin ? "Show last join issues" : "Show current session issues");
                else showIssues = false;
                if (extras?.Length > 0 && GUI.Button(new Rect(346, 151, 153, 30), $"Review extras ({extras.Length})"))
                {
                    reviewingExtras = true;
                    scroll = Vector2.zero;
                    return;
                }
                if ((inventory.SettingsReview.TemporaryInviteSettings != null || inventory.SettingsReview.HasUndo ||
                    issues?.Any(issue => issue.Kind == "settings") == true) &&
                    GUI.Button(new Rect(514, 151, 144, 30), "Review settings"))
                {
                    reviewing = true;
                    return;
                }
                GUI.enabled = initial && !inventory.SettingsReview.Saving;
                bool retry = retryJoin != null && GUI.Button(new Rect(672, 151, 150, 30), "Retry join");
                GUI.enabled = initial;
                if (retry)
                {
                    retryJoin();
                    return;
                }

                if (showIssues)
                    DrawIssues(issues, decision?.Truncated == true, descriptionStyle);
                else
                    DrawRules(descriptionStyle, initial);

                GUI.enabled = initial && inventory.ReadyToConfigure;
                GUI.Label(new Rect(20, 469, 228, 25), "Block plugin by BepInEx ID", descriptionStyle);
                blockId = GUI.TextField(new Rect(247, 468, 375, 28), blockId, 120);
                if (GUI.Button(new Rect(633, 468, 189, 28), "Add prohibited rule"))
                {
                    string candidate = blockId.Trim();
                    if (inventory.SetRule(candidate, SessionRule.Prohibited))
                    {
                        blockId = "";
                        showIssues = false;
                        message = "Prohibited rule saved for this profile.";
                    }
                    else message = "Enter a valid plugin ID. Player Sync always requires an exact match.";
                }
                GUI.enabled = initial;
                GUI.Label(new Rect(20, 499, 802, 30),
                    message ?? "Required uses the host's version as the minimum. Exact also checks the DLL and supported gameplay settings.",
                    descriptionStyle);
            }
            finally
            {
                GUI.enabled = initial;
            }
        }

        private void DrawExtras(SessionIssue[] extras, GUIStyle style)
        {
            GUI.Label(new Rect(20, 60, 802, 54),
                "Guest mods without a matching host policy entry. Review them before adding host rules.",
                style);
            if (extras == null || extras.Length == 0)
            {
                GUI.Label(new Rect(20, 123, 800, 32), "No extra mods to review.", style);
                return;
            }
            const int height = 66;
            scroll = GUI.BeginScrollView(new Rect(18, 120, 804, 376), scroll,
                new Rect(0, 0, Width, Math.Max(376, extras.Length * height)));
            try
            {
                for (int i = 0; i < extras.Length; i++)
                {
                    var row = extras[i];
                    float y = i * height;
                    if (y + height < scroll.y) continue;
                    if (y > scroll.y + 376) break;
                    GUI.Label(new Rect(8, y, Width - 26, 35), row.Id + "   " + row.Actual, style);
                    string fingerprint = string.IsNullOrEmpty(row.Expected)
                        ? "No DLL fingerprint supplied" : "DLL SHA-256 " + row.Expected;
                    GUI.Label(new Rect(8, y + 35, Width - 26, 28), fingerprint, style);
                }
            }
            finally
            {
                GUI.EndScrollView();
            }
        }

        private void DrawIssues(SessionIssue[] issues, bool truncated, GUIStyle style)
        {
            var lines = new List<string>();
            if (issues != null)
                foreach (var issue in issues)
                {
                    string line = string.IsNullOrEmpty(issue.Id) ? "" : inventory.DisplayName(issue.Id) + "   ";
                    line += IssueText(issue.Kind);
                    if (issue.Kind == "missing" || issue.Kind == "version")
                    {
                        if (!string.IsNullOrEmpty(issue.Expected)) line += "\nHost expects " + issue.Expected;
                        if (!string.IsNullOrEmpty(issue.Actual)) line += "   Your version " + issue.Actual;
                    }
                    lines.Add(line);
                }
            if (truncated) lines.Add("More differences remain. Resolve these and retry the join to review the rest.");
            float height = lines.Sum(line => style.CalcHeight(new GUIContent(line), Width - 26) + 10);
            scroll = GUI.BeginScrollView(new Rect(18, 188, 804, 269), scroll,
                new Rect(0, 0, Width, Math.Max(269, height)));
            try
            {
                float y = 0;
                foreach (string line in lines)
                {
                    float row = style.CalcHeight(new GUIContent(line), Width - 26) + 10;
                    GUI.Label(new Rect(10, y, Width - 26, row), line, style);
                    y += row;
                }
            }
            finally
            {
                GUI.EndScrollView();
            }
        }

        private void DrawRules(GUIStyle style, bool initial)
        {
            var entries = inventory.Current.Entries;
            GUI.Label(new Rect(20, 182, 544, 24), "Loaded mod or policy entry", style);
            GUI.Label(new Rect(572, 182, 149, 24), "Host rule", style);
            scroll = GUI.BeginScrollView(new Rect(18, 211, 804, 240), scroll,
                new Rect(0, 0, Width, Math.Max(240, entries.Length * RowHeight)));
            try
            {
                for (int i = 0; i < entries.Length; i++)
                {
                    var row = entries[i];
                    float y = i * RowHeight;
                    if (y + RowHeight < scroll.y) continue;
                    if (y > scroll.y + 240) break;
                    string version = string.IsNullOrEmpty(row.Version) ? "Policy entry" : row.Version;
                    bool minimum = row.Rule == SessionRule.Required;
                    GUI.Label(new Rect(8, y + 4, minimum ? 340 : 450, 25), inventory.DisplayName(row.Id), style);
                    if (minimum)
                    {
                        GUI.enabled = initial && inventory.ReadyToConfigure;
                        GUI.Label(new Rect(354, y + 4, 37, 25), "Min.", style);
                        minimumEdits.TryGetValue(row.Id, out var edit);
                        string old = edit ?? row.MinimumVersion ?? row.Version;
                        string value = GUI.TextField(new Rect(394, y + 2, 117, 28), old, 32);
                        if (value != old) minimumEdits[row.Id] = value;
                        if (GUI.Button(new Rect(516, y + 2, 54, 28), "Set"))
                        {
                            message = inventory.SetMinimum(row.Id, value.Trim())
                                ? "Minimum version updated."
                                : "Use a numeric minimum up to the host's installed version.";
                        }
                    }
                    else GUI.Label(new Rect(468, y + 4, 105, 25), version, style);
                    bool pinned = string.Equals(row.Id, SessionInventory.SyncId, StringComparison.OrdinalIgnoreCase);
                    GUI.enabled = initial && inventory.ReadyToConfigure && !pinned && !inventory.Strict &&
                        !string.IsNullOrEmpty(row.Version);
                    if (GUI.Button(new Rect(577, y + 2, 126, 28), RuleText(row.Rule)))
                    {
                        var next = (SessionRule)(((int)row.Rule + 1) % 5);
                        inventory.SetRule(row.Id, next);
                        minimumEdits.Remove(row.Id);
                    }
                    GUI.enabled = initial && inventory.ReadyToConfigure && !pinned;
                    if (GUI.Button(new Rect(711, y + 2, 66, 28), "Reset"))
                    {
                        inventory.ResetRule(row.Id);
                        minimumEdits.Remove(row.Id);
                    }
                    GUI.enabled = initial;
                }
            }
            finally
            {
                GUI.EndScrollView();
            }
        }

        private static string RuleText(SessionRule rule) => rule == SessionRule.HostOnly ? "Host only" : rule.ToString();

        private static string IssueText(string kind)
        {
            switch (kind)
            {
                case "missing": return "Required mod is missing";
                case "version": return "Mod version differs";
                case "hash": return "DLL differs";
                case "settings": return "Gameplay settings differ";
                case "prohibited": return "Disable this mod before joining";
                case "host-only": return "This mod runs on the host";
                case "extra": return "This mod is outside the host policy";
                case "inventory": return "Mod inventory is still being checked or could not be verified";
                case "no-handshake": return "Use the matching Player Sync add-on and enable inventory sharing";
                case "invalid": return "The host could not read the mod inventory. Check that both sides use matching Player Sync builds.";
                default: return "Review the active mod profile (" + kind + ")";
            }
        }
    }
}
