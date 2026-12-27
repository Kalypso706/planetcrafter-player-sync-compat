using System;
using System.Collections.Generic;
using BepInEx.Logging;
using UnityEngine;

namespace PlanetCrafterPlayerSync
{
    internal sealed class BindingWindow
    {
        private const float ContentWidth = 780f;
        private const float CapturePeriod = 12f;
        private static readonly Color RowColor = new Color(0.145f, 0.157f, 0.183f);
        private static readonly Color Muted = new Color(0.75f, 0.79f, 0.83f);
        private static readonly Color Amber = new Color(0.98f, 0.78f, 0.40f);
        private static readonly Color Protected = new Color(0.60f, 0.88f, 0.76f);

        private readonly ManualLogSource log;
        private readonly Func<LiveRepairBuild[]> verifiedKit;
        private readonly List<BindingRow> results = new List<BindingRow>();
        private HashSet<string> previousOmissions = new HashSet<string>(StringComparer.Ordinal);
        private BindingRow[] bindings = Array.Empty<BindingRow>();
        private readonly List<float> heights = new List<float>();
        private GUIStyle text, heading, secondary, status, header, warning;
        private Vector2 scroll;
        private string filter = "";
        private bool reviewOnly, capturePending = true, layoutDirty;
        private string error;
        private float contentHeight;
        private float nextCapture;
        private bool reported, placementPairConfirmed;
        private int captures, failures, reviews, omissions;
        private int buildingOverlaps, placementPairCaptures;
        private LiveRepairBuild[] observedKit;
        private BindingPolicy.FreehandInputEvidence freehandInput;

        internal BindingWindow(ManualLogSource log, Func<LiveRepairBuild[]> verifiedKit = null)
        {
            this.log = log;
            this.verifiedKit = verifiedKit;
        }

        internal BindingRow[] CurrentRows => error == null ? bindings : null;

        internal void Open()
        {
            filter = "";
            reviewOnly = false;
            ApplyFilter();
            capturePending = true;
        }

        internal void Tick(CollisionGuards guards, float now)
        {
            var kit = verifiedKit?.Invoke();
            if (!capturePending && now < nextCapture && ReferenceEquals(kit, observedKit)) return;
            observedKit = kit;
            capturePending = false;
            nextCapture = now + CapturePeriod;
            try
            {
                var audit = new HashSet<string>(StringComparer.Ordinal);
                var latest = BindingInventory.Capture(guards?.HasStashGuard == true,
                    guards?.HasActiveChordGuard == true, guards?.HasNoclipDescentGuardConfigured == true,
                    detail => audit.Add(detail), kit, out bool confirmedPair, out var freehand);
                foreach (string detail in audit)
                {
                    if (previousOmissions.Contains(detail)) continue;
                    omissions++;
                    log.LogWarning($"Key bindings source omitted. omissions={omissions} {detail}");
                }
                previousOmissions = audit;
                int reviewCount = Array.FindAll(latest, NeedsReview).Length;
                int overlaps = Array.FindAll(latest, row => row.BuildingConflict).Length;
                if (confirmedPair) placementPairCaptures++;
                bool changed = !reported || error != null || bindings.Length != latest.Length || reviews != reviewCount ||
                    buildingOverlaps != overlaps || placementPairConfirmed != confirmedPair ||
                    freehandInput.ComponentEnabled != freehand.ComponentEnabled ||
                    freehandInput.ActionEnabled != freehand.ActionEnabled ||
                    freehandInput.HandlerRegistered != freehand.HandlerRegistered;
                if (changed)
                    log.LogInfo($"Key bindings captured. captures={captures + 1} bindings={latest.Length} " +
                        $"review={reviewCount} buildingOverlapRows={overlaps} placementPairConfirmed={confirmedPair} " +
                        $"placementPairCaptures={placementPairCaptures} freehandComponentEnabled={Flag(freehand.ComponentEnabled)} " +
                        $"freehandActionEnabled={Flag(freehand.ActionEnabled)} freehandHandlerRegistered={Flag(freehand.HandlerRegistered)} " +
                        $"failures={failures}");
                bool different = changed || RowsDiffer(bindings, latest);
                if (different) bindings = latest;
                reviews = reviewCount;
                buildingOverlaps = overlaps;
                placementPairConfirmed = confirmedPair;
                freehandInput = freehand;
                error = null;
                reported = true;
                captures++;
                if (different) ApplyFilter(resetScroll: false);
            }
            catch (Exception exception)
            {
                failures++;
                if (error == null)
                    log.LogWarning($"Key bindings capture failed. captures={captures} failures={failures} error={exception}");
                bindings = Array.Empty<BindingRow>();
                reviews = 0;
                buildingOverlaps = 0;
                placementPairConfirmed = false;
                freehandInput = default;
                error = "Could not read key bindings. Use Refresh to try again.";
                ApplyFilter();
            }
        }

        private static string Flag(bool? value) => value.HasValue ? value.Value.ToString() : "unknown";

        internal void Draw()
        {
            EnsureStyles();
            GUI.Label(new Rect(19, 57, 60, 28), "Filter", heading);
            var newFilter = GUI.TextField(new Rect(79, 58, 444, 27), filter, 120);
            bool newReviewOnly = GUI.Toggle(new Rect(539, 57, 166, 28), reviewOnly, $"Needs review ({reviews})");
            if (GUI.Button(new Rect(721, 57, 100, 28), "Refresh"))
                capturePending = true;
            if (filter != newFilter || reviewOnly != newReviewOnly)
            {
                filter = newFilter;
                reviewOnly = newReviewOnly;
                ApplyFilter();
            }
            GUI.Label(new Rect(20, 91, 800, 25),
                error ?? (capturePending ? "Reading loaded bindings…" : $"{results.Count} of {bindings.Length} reported bindings. Use Refresh after changing a key."), secondary);
            GUI.Label(new Rect(29, 118, 244, 22), "MOD / ACTION", header);
            GUI.Label(new Rect(286, 118, 273, 22), "KEY / DEVICE", header);
            GUI.Label(new Rect(578, 118, 214, 22), "STATUS", header);
            if (layoutDirty) Layout();

            // The shared kit can become unavailable during a settings save,
            // when the binding capture itself is paused.
            bool showPlacementWarning = placementPairConfirmed && ReferenceEquals(verifiedKit?.Invoke(), observedKit);
            float warningHeight = showPlacementWarning ? Measure(warning, BindingPolicy.PlacementCompatibilityWarning, 797f) : 0f;
            float footerTop = showPlacementWarning ? Mathf.Min(478f, 520f - warningHeight) : 478f;
            var viewport = new Rect(18, 142, 804, footerTop - 151f);
            scroll = GUI.BeginScrollView(viewport, scroll, new Rect(0, 0, ContentWidth, contentHeight));
            try
            {
                if (results.Count == 0 && error == null && !capturePending)
                    GUI.Label(new Rect(9, 3, 749, 24), bindings.Length == 0
                        ? "No bindings reported by the loaded mods."
                        : "No bindings match this filter.", secondary);
                float y = 0f;
                for (int i = 0; i < results.Count; i++)
                {
                    float height = heights[i];
                    if (y + height >= scroll.y && y <= scroll.y + viewport.height)
                        DrawRow(results[i], y, height);
                    y += height + 3f;
                }
            }
            finally { GUI.EndScrollView(); }
            if (showPlacementWarning)
                GUI.Label(new Rect(20, footerTop, 797, warningHeight), BindingPolicy.PlacementCompatibilityWarning, warning);
            else
                GUI.Label(new Rect(20, footerTop, 797, 42),
                    "Use each row’s instructions to rebind. Hardcoded controls require a mod update. " +
                    "This list includes settings reported by loaded mods and supported built-in controls.", secondary);
        }

        private void ApplyFilter(bool resetScroll = true)
        {
            string query = filter.Trim();
            results.Clear();
            foreach (var row in bindings)
                if ((!reviewOnly || NeedsReview(row)) &&
                    (Matches(row.Mod, query) || Matches(row.Action, query) || Matches(row.Option, query) || Matches(row.Device, query) ||
                     Matches(row.Chord, query) || Matches(row.Raw, query) || Matches(row.Context, query) ||
                     Matches(row.Status, query) || Matches(row.Reason, query) || Matches(row.Guid, query) ||
                     Matches(row.Section, query)))
                    results.Add(row);
            if (resetScroll) scroll = Vector2.zero;
            layoutDirty = true;
        }

        private static bool NeedsReview(BindingRow row) => row.Status == "conflict" || row.Status == "advisory";

        private static bool RowsDiffer(BindingRow[] current, BindingRow[] latest)
        {
            for (int i = 0; i < current.Length; i++)
            {
                var a = current[i];
                var b = latest[i];
                if (a.Id != b.Id || a.Action != b.Action || a.Mod != b.Mod || a.Option != b.Option ||
                    a.Raw != b.Raw || a.Chord != b.Chord || a.Device != b.Device || a.Context != b.Context ||
                    a.Status != b.Status || a.Reason != b.Reason || a.Guid != b.Guid || a.Section != b.Section ||
                    a.Rebind != b.Rebind || a.Editable != b.Editable || a.RuntimeObserved != b.RuntimeObserved ||
                    a.BuildingConflict != b.BuildingConflict)
                    return true;
            }
            return false;
        }

        private static bool Matches(string value, string query) =>
            query.Length == 0 || value?.IndexOf(query, StringComparison.OrdinalIgnoreCase) >= 0;

        private void EnsureStyles()
        {
            if (text != null) return;
            text = new GUIStyle(GUI.skin.label) { fontSize = 14, wordWrap = true };
            heading = new GUIStyle(text) { fontStyle = FontStyle.Bold };
            secondary = new GUIStyle(text) { fontSize = 13 };
            secondary.normal.textColor = Muted;
            warning = new GUIStyle(secondary);
            warning.normal.textColor = Amber;
            status = new GUIStyle(heading);
            header = new GUIStyle(heading) { fontSize = 12 };
            header.normal.textColor = Amber;
        }

        private void Layout()
        {
            heights.Clear();
            contentHeight = 0f;
            foreach (var row in results)
            {
                float height = PrimaryHeight(row) + 11f;
                height += Measure(secondary, row.Reason, 758f);
                height += Measure(secondary, row.Rebind, 758f);
                height += Measure(secondary, Identity(row), 758f);
                heights.Add(height);
                contentHeight += height + 3f;
            }
            layoutDirty = false;
        }

        private void DrawRow(BindingRow row, float y, float height)
        {
            var old = GUI.color;
            GUI.color = RowColor;
            GUI.DrawTexture(new Rect(0, y, ContentWidth, height), Texture2D.whiteTexture);
            GUI.color = old;

            float top = y + 6f;
            float actionHeight = Label(heading, Action(row), 11, top, 245);
            Label(secondary, row.Mod, 11, top + actionHeight, 245);
            float chordHeight = Label(heading, Key(row), 268, top, 273);
            Label(secondary, DeviceContext(row), 268, top + chordHeight, 273);
            status.normal.textColor = NeedsReview(row) ? Amber : row.Status == "protected" ? Protected : Muted;
            Label(status, Status(row), 560, top, 208);
            float details = top + PrimaryHeight(row);
            details += Label(secondary, row.Reason, 11, details, 758);
            details += Label(secondary, row.Rebind, 11, details, 758);
            Label(secondary, Identity(row), 11, details, 758);
        }

        private float PrimaryHeight(BindingRow row) => Mathf.Max(
            Measure(heading, Action(row), 245f) + Measure(secondary, row.Mod, 245f),
            Mathf.Max(Measure(heading, Key(row), 273f) + Measure(secondary, DeviceContext(row), 273f),
                Measure(status, Status(row), 208f))) + 2f;

        private static float Label(GUIStyle style, string value, float x, float y, float width)
        {
            float height = Measure(style, value, width);
            if (height > 0f) GUI.Label(new Rect(x, y, width, height), value, style);
            return height;
        }

        private static float Measure(GUIStyle style, string value, float width) => string.IsNullOrWhiteSpace(value)
            ? 0f : style.CalcHeight(new GUIContent(value), width);

        private static string Key(BindingRow row) =>
            string.IsNullOrWhiteSpace(row.Chord) ? (string.IsNullOrWhiteSpace(row.Raw) ? "Unbound" : row.Raw) : row.Chord;

        private static string Action(BindingRow row) => string.IsNullOrWhiteSpace(row.Action) ? row.Option : row.Action;

        private static string Status(BindingRow row)
        {
            string label;
            switch (row.Status)
            {
                case "unique": label = "No known conflict"; break;
                case "shared": label = "Contextual reuse"; break;
                case "protected": label = "Guarded"; break;
                case "conflict": label = "Conflict"; break;
                case "advisory": label = "Review"; break;
                case "disabled": label = "Disabled"; break;
                case "unbound": label = "Unbound"; break;
                default: label = "Unresolved"; break;
            }
            return row.Editable ? label : label + " · Read-only";
        }

        private static string DeviceContext(BindingRow row)
        {
            string context = string.IsNullOrWhiteSpace(row.Device) ? row.Context :
                string.IsNullOrWhiteSpace(row.Context) ? row.Device : row.Device + " · " + row.Context;
            if (!string.IsNullOrWhiteSpace(row.Raw) && !string.IsNullOrWhiteSpace(row.Chord) &&
                !string.Equals(row.Raw, row.Chord, StringComparison.OrdinalIgnoreCase))
            {
                string origin = row.RuntimeObserved ? "Live input " : "Configured as ";
                return string.IsNullOrWhiteSpace(context) ? origin + row.Raw : context + "\n" + origin + row.Raw;
            }
            return context;
        }

        private static string Identity(BindingRow row)
        {
            if (string.IsNullOrWhiteSpace(row.Guid)) return row.Section;
            return string.IsNullOrWhiteSpace(row.Section) ? row.Guid :
                row.Guid + " · [" + row.Section + "] " + row.Option;
        }
    }
}
