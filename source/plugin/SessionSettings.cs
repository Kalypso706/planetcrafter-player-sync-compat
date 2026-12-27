using System;
using System.Collections.Generic;
using System.Threading.Tasks;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using BepInEx.Logging;
using Unity.Netcode;
using UnityEngine;
using Schema = PlanetCrafterPlayerSync.SessionSettingPolicy.Schema;

namespace PlanetCrafterPlayerSync
{
    internal sealed class SessionSettings
    {
        private sealed class Change
        {
            internal Schema Schema;
            internal ConfigFile Config;
            internal ConfigEntryBase[] Entries;
            internal object[] Before, After;
            internal Guid Module;
        }

        private readonly ManualLogSource log;
        private readonly Func<string, string, Guid, string> verifiedHash;
        private readonly Dictionary<string, Change> undo = new Dictionary<string, Change>(StringComparer.Ordinal);
        private readonly List<Change> proposals = new List<Change>();
        private SessionDecision observed;
        private Task saving;
        private Vector2 scroll;
        private string message;
        private int applied, undone, rejected, failures, saved, skipped;

        internal SessionSettings(ManualLogSource log, Func<string, string, Guid, string> verifiedHash)
        {
            this.log = log;
            this.verifiedHash = verifiedHash;
        }

        internal bool HasUndo => undo.Count > 0;
        internal bool Saving => saving != null;
        internal string TemporaryInviteSettings { get; set; }
        internal bool TemporaryInviteSettingsVerified { get; set; }
        internal event Action SettingsChanged;

        private bool InviteOwns(Schema schema) => TemporaryInviteSettings != null &&
            schema == SteamInviteSettingsPolicy.Schema;

        internal static string Vector(string id, string version, ConfigFile config)
        {
            var schema = SessionSettingPolicy.Find(id, version);
            if (schema == null) return null;
            var entries = Entries(schema, config);
            return entries == null ? "" : SessionSettingPolicy.Encode(schema, Values(entries)) ?? "";
        }

        private static ConfigEntryBase[] Entries(Schema schema, ConfigFile config)
        {
            if (config == null) return null;
            var entries = new ConfigEntryBase[schema.Fields.Length];
            for (int i = 0; i < entries.Length; i++)
            {
                var field = schema.Fields[i];
                var definition = new ConfigDefinition(field.Section, field.Key);
                if (field.Type == typeof(bool) && config.TryGetEntry<bool>(definition, out var flag))
                    entries[i] = flag;
                else if (field.Type == typeof(int) && config.TryGetEntry<int>(definition, out var integer))
                    entries[i] = integer;
                else if (field.Type == typeof(float) && config.TryGetEntry<float>(definition, out var number))
                    entries[i] = number;
                else
                    return null;
            }
            return entries;
        }

        private static object[] Values(ConfigEntryBase[] entries)
        {
            var values = new object[entries.Length];
            for (int i = 0; i < entries.Length; i++) values[i] = entries[i].BoxedValue;
            return values;
        }

        private static bool Matches(Change change, object[] expected)
        {
            if (!Chainloader.PluginInfos.TryGetValue(change.Schema.Id, out var plugin) ||
                !plugin.Instance || !plugin.Instance.isActiveAndEnabled ||
                plugin.Metadata.Version.ToString() != change.Schema.Version ||
                plugin.Instance.GetType().Assembly.ManifestModule.ModuleVersionId != change.Module ||
                !ReferenceEquals(plugin.Instance.Config, change.Config))
                return false;
            var current = Entries(change.Schema, change.Config);
            if (current == null) return false;
            for (int i = 0; i < current.Length; i++)
                if (!ReferenceEquals(current[i], change.Entries[i]) || !Equals(current[i].BoxedValue, expected[i]))
                    return false;
            return true;
        }

        private static bool CanApply(Change change, object[] desired)
        {
            for (int i = 0; i < change.Entries.Length; i++)
            {
                var acceptable = change.Entries[i].Description.AcceptableValues;
                if (acceptable != null && !acceptable.IsValid(desired[i])) return false;
            }
            return true;
        }

        private void Review(SessionDecision decision)
        {
            observed = decision;
            proposals.Clear();
            scroll = Vector2.zero;
            if (decision == null || decision.Approved) return;
            var ids = new HashSet<string>(StringComparer.Ordinal);
            foreach (var issue in decision.Issues)
            {
                if (issue.Kind != "settings" || !ids.Add(issue.Id)) continue;
                if (!TryProposal(issue, out var change))
                {
                    skipped++;
                    continue;
                }
                if (!Matches(change, change.After)) proposals.Add(change);
            }
            Audit();
        }

        private bool TryProposal(SessionIssue issue, out Change change)
        {
            change = null;
            if (string.IsNullOrEmpty(issue.Id) || !Chainloader.PluginInfos.TryGetValue(issue.Id, out var plugin) ||
                !plugin.Instance || !plugin.Instance.isActiveAndEnabled)
                return false;
            var schema = SessionSettingPolicy.Find(issue.Id, plugin.Metadata.Version.ToString());
            Guid module = plugin.Instance.GetType().Assembly.ManifestModule.ModuleVersionId;
            if (schema?.AcceptsBinary(verifiedHash(schema.Id, schema.Version, module)) != true) return false;
            var desired = SessionSettingPolicy.Decode(schema, issue.Expected);
            if (desired == null) return false;
            var config = plugin.Instance.Config;
            var entries = Entries(schema, config);
            if (entries == null) return false;
            var before = Values(entries);
            if (SessionSettingPolicy.Encode(schema, before) == null) return false;
            change = new Change { Schema = schema, Config = config, Entries = entries, Before = before, After = desired, Module = module };
            return CanApply(change, desired);
        }

        private static bool Disconnected()
        {
            var network = NetworkManager.Singleton;
            return !network || !(network.IsListening || network.ShutdownInProgress || network.IsClient || network.IsServer);
        }

        private void Set(Change change, bool restore)
        {
            if (saving != null) return;
            if (InviteOwns(change.Schema))
            {
                message = "Inventory Stacking uses temporary host settings. End the session before changing your settings here.";
                return;
            }
            var expected = restore ? change.After : change.Before;
            var desired = restore ? change.Before : change.After;
            bool binaryReady = restore || change.Schema.AcceptsBinary(verifiedHash(change.Schema.Id, change.Schema.Version, change.Module));
            if (!Disconnected() || !binaryReady || !Matches(change, expected) || !CanApply(change, desired))
            {
                rejected++;
                message = "The settings or connection changed. Disconnect and refresh the review before trying again.";
                Audit();
                return;
            }

            bool saveOnSet = change.Config.SaveOnConfigSet;
            change.Config.SaveOnConfigSet = false;
            try
            {
                for (int i = 0; i < change.Entries.Length; i++)
                    if (!Equals(expected[i], desired[i]))
                        change.Entries[i].BoxedValue = desired[i];

                if (!Matches(change, desired)) throw new InvalidOperationException("Settings changed during update.");
            }
            catch (Exception)
            {
                failures++;
                bool rollbackComplete = true;
                for (int i = change.Entries.Length - 1; i >= 0; i--)
                {
                    var entry = change.Entries[i];
                    if (Equals(entry.BoxedValue, expected[i])) continue;
                    if (!Equals(entry.BoxedValue, desired[i]))
                    {
                        rollbackComplete = false;
                        continue;
                    }
                    try { entry.BoxedValue = expected[i]; }
                    catch (Exception) { rollbackComplete = false; }
                }
                message = rollbackComplete ? "The change failed. Your prior values were restored." :
                    "The change was interrupted. Review the current values in ModConfMenu before rejoining.";
                Audit();
                SettingsChanged?.Invoke();
                return;
            }
            finally
            {
                change.Config.SaveOnConfigSet = saveOnSet;
            }

            if (restore)
            {
                undone++;
                undo.Remove(change.Schema.Id);
            }
            else
            {
                applied++;
                if (undo.TryGetValue(change.Schema.Id, out var earlier) && ReferenceEquals(earlier.Config, change.Config) &&
                    SessionSettingPolicy.Encode(change.Schema, earlier.After) == SessionSettingPolicy.Encode(change.Schema, change.Before))
                    change.Before = earlier.Before;
                undo[change.Schema.Id] = change;
            }
            Audit();
            SettingsChanged?.Invoke();
            Review(observed);
            message = "Saving settings…";
            saving = Task.Run(() => change.Config.Save());
        }

        internal void Tick()
        {
            if (saving?.IsCompleted != true) return;
            if (saving.Status == TaskStatus.RanToCompletion)
            {
                saved++;
                message = "Settings saved. Restart the game before retrying the join.";
            }
            else
            {
                _ = saving.Exception;
                failures++;
                message = "The settings changed in memory. The file could not be saved.";
            }
            saving = null;
            Audit();
        }

        private void Audit() =>
            log.LogInfo($"Session settings applied={applied} undone={undone} saves={saved} skipped={skipped} rejected={rejected} failures={failures}");

        internal void Draw(GUIStyle descriptionStyle, SessionDecision decision)
        {
            if (!Saving && !ReferenceEquals(observed, decision)) Review(decision);
            var leasedSchema = SteamInviteSettingsPolicy.Schema;
            var temporary = TemporaryInviteSettingsVerified
                ? SessionSettingPolicy.Decode(leasedSchema, TemporaryInviteSettings) : null;
            GUI.Label(new Rect(18, 57, 660, 42),
                TemporaryInviteSettings == null
                    ? "Review gameplay settings requested by the host. Disconnect before applying changes."
                    : temporary == null
                        ? "Temporary Inventory Stacking settings could not be verified. Your saved values are kept."
                        : "The game is using temporary Inventory Stacking settings from this Steam invitation. Your saved values are kept.",
                descriptionStyle);
            bool guiEnabled = GUI.enabled;
            GUI.enabled = guiEnabled && !Saving;
            if (GUI.Button(new Rect(714, 58, 106, 28), "Refresh")) Review(decision);
            GUI.enabled = guiEnabled;

            if (TemporaryInviteSettings == null && proposals.Count == 0 && undo.Count == 0)
                GUI.Label(new Rect(18, 118, 786, 48), "No supported settings changes to review. Check the other join issues for next steps.",
                    descriptionStyle);

            int height = temporary == null ? 0 : 105;
            foreach (var change in proposals) height += 70 + 24 * change.Entries.Length;
            height += 40 * undo.Count;
            scroll = GUI.BeginScrollView(new Rect(18, 105, 804, 336), scroll, new Rect(0, 0, 780, height));
            Change selected = null;
            bool restore = false;
            int y = 0;
            bool available = !Saving && Disconnected();
            try
            {
                if (temporary != null)
                {
                    GUI.Label(new Rect(0, y, 620, 27), "Inventory Stacking for this session", descriptionStyle);
                    y += 28;
                    foreach (int index in new[] { SteamInviteSettingsPolicy.StackSize, SteamInviteSettingsPolicy.DroneItems,
                        SteamInviteSettingsPolicy.CraftRadius })
                    {
                        var field = leasedSchema.Fields[index];
                        GUI.Label(new Rect(16, y, 700, 23),
                            $"{field.Label}   {field.Display(temporary[index])}", descriptionStyle);
                        y += 24;
                    }
                    y += 5;
                }
                foreach (var change in proposals)
                {
                    GUI.Label(new Rect(0, y, 620, 27), change.Schema.Title, descriptionStyle);
                    y += 28;
                    for (int i = 0; i < change.Entries.Length; i++)
                    {
                        var field = change.Schema.Fields[i];
                        if (Equals(change.Before[i], change.After[i])) continue;
                        GUI.Label(new Rect(16, y, 700, 23),
                            $"{field.Label}   {field.Display(change.Before[i])} → {field.Display(change.After[i])}", descriptionStyle);
                        y += 24;
                    }
                    GUI.enabled = guiEnabled && available && !InviteOwns(change.Schema);
                    if (GUI.Button(new Rect(612, y, 156, 28), "Apply shown changes")) selected = change;
                    GUI.enabled = guiEnabled;
                    y += 42;
                }
                foreach (var earlier in undo.Values)
                {
                    bool unchanged = !Saving && Matches(earlier, earlier.After);
                    string status = Saving ? " pending save" : unchanged ? " changes applied" : " settings changed again";
                    GUI.Label(new Rect(0, y, 600, 28), earlier.Schema.Title + status, descriptionStyle);
                    GUI.enabled = guiEnabled && available && unchanged && !InviteOwns(earlier.Schema);
                    if (GUI.Button(new Rect(612, y, 156, 28), "Undo changes"))
                    {
                        selected = earlier;
                        restore = true;
                    }
                    GUI.enabled = guiEnabled;
                    y += 40;
                }
            }
            finally
            {
                GUI.enabled = guiEnabled;
                GUI.EndScrollView();
            }
            if (selected != null) Set(selected, restore);
            GUI.Label(new Rect(18, 454, 800, 46), message ?? "Undo changes before closing the game if you want to restore your previous values.",
                descriptionStyle);
        }
    }
}
