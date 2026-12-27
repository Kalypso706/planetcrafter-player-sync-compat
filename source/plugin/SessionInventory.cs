using System;
using System.Collections.Generic;
using System.Globalization;
using System.IO;
using System.Linq;
using System.Security.Cryptography;
using System.Text;
using System.Threading.Tasks;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using BepInEx.Logging;
using UnityEngine;

namespace PlanetCrafterPlayerSync
{
    internal sealed class SessionInventory : IDisposable
    {
        internal const string SyncId = "local.planetcrafter.playersync";
        private const int MaxEntries = SessionPolicy.MaxEntries;
        private const float Period = 12f;
        private const string SlotId = "deadinternet.planetcrafter.equipmentextend";
        private static readonly ConfigDefinition[] SlotSettings =
        {
            new ConfigDefinition("General", "Enabled"),
            new ConfigDefinition("Slots", "ExtraEquipmentSlots"),
            new ConfigDefinition("Stacking", "StackBackpacks"),
            new ConfigDefinition("Stacking", "StackOxygenTanks"),
            new ConfigDefinition("Stacking", "StackEquipmentExpansions"),
            new ConfigDefinition("Stacking", "StackBoots"),
            new ConfigDefinition("Stacking", "StackJetpacks")
        };

        private static readonly HashSet<string> GameplayIds = new HashSet<string>(StringComparer.OrdinalIgnoreCase)
        {
            SyncId,
            "local.planetcrafter.rovergears",
            "com.frozenshtoldts.inventorystacking",
            SlotId,
            "local.planetcrafter.guestinventory",
            "local.planetcrafter.launchclearance",
            "local.planetcrafter.meteorpickup",
            "local.planetcrafter.storagelimits",
            "local.planetcrafter.traderocketstacks",
            "butte.planetcrafter.spiralstaircase",
            "Tjatja.theplanetcraftermods.CorridorsExtended",
            "pl.t3vaultstorage",
            "noxie.planetcrafter.quartzextractors"
        };

        private sealed class CaptureRow
        {
            internal string Id, Name, Version, AssemblyPath, AssemblyName, Settings, Suggestion;
            internal Guid LoadedModule;

            internal bool SameSource(CaptureRow other) => Id == other.Id && Version == other.Version
                && AssemblyPath == other.AssemblyPath && LoadedModule == other.LoadedModule
                && Settings == other.Settings && Suggestion == other.Suggestion;
        }

        private sealed class InventoryResult
        {
            internal CaptureRow[] Rows;
            internal string[] Hashes, SettingsHashes;
            internal int Failures;
            internal long FirstFailureAt;
            internal string FirstFailedId, FirstFailureType, FirstFailureStage;
            internal Dictionary<string, LoadedPluginBinary> Verified;
        }

        private readonly ManualLogSource log;
        private readonly Func<ModDiagnosticsCapture> captureForIncidents;
        private readonly string policyPath;
        private readonly Dictionary<string, string> names =
            new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase);
        private Task<SessionCompatibilityConfig> loadingPolicy;
        private Task<bool> savingPolicy;
        private Task<InventoryResult> building;
        private ModDiagnosticsCapture buildDiagnostics;
        private SessionCompatibilityConfig options;
        private InventoryResult cached;
        private LiveRepairBuild[] repairKit;
        private long repairVerificationEpoch, buildingRepairEpoch;
        private Dictionary<string, LoadedPluginBinary> verified =
            new Dictionary<string, LoadedPluginBinary>(StringComparer.Ordinal);
        private CaptureRow[] sources = Array.Empty<CaptureRow>();
        private bool captureRequested = true, forceHash, saveRequested, stopped, hasCapture;
        private bool inviteRefresh;
        private float nextCapture;
        private int captures, failedReads, builds, saved, saveFailures, dropped;
        private int reportedFailures = -1;
        private string reportedFailureMessage;
        private string policyStatus;
        private bool policyReadFailed;

        internal SessionInventory(ConfigFile config, ManualLogSource logger,
            Func<ModDiagnosticsCapture> captureForIncidents)
        {
            log = logger;
            this.captureForIncidents = captureForIncidents;
            SettingsReview = new SessionSettings(logger, VerifiedSettingsHash);
            SettingsReview.SettingsChanged += SettingsChanged;
            policyPath = Path.Combine(Path.GetDirectoryName(config.ConfigFilePath),
                SyncId + ".multiplayer.cfg");
            loadingPolicy = Task.Run(() => LoadOptions(policyPath));
        }

        private SessionManifest baseline = new SessionManifest
        {
            Enforce = true,
            Entries = Array.Empty<SessionEntry>()
        };
        private SessionManifest effectiveInvite;
        private object inviteSettingsOwner;
        private SteamInviteSettingsProjection inviteProjection;
        private Func<bool> inviteSettingsReadback;
        internal SessionManifest Current
        {
            get
            {
                // The Steam compatibility response can run before the
                // invitation polling tick on the same frame.
                inviteSettingsReadback?.Invoke();
                return effectiveInvite ?? baseline;
            }
        }
        internal bool ShareManifest => options?.Share == true;
        internal SessionSettings SettingsReview { get; }
        internal bool ReadyToConfigure => options != null;
        internal bool Strict => options?.Strict == true;
        internal bool Enforce => options?.Enforce ?? true;
        internal LiveRepairBuild[] VerifiedRepairKit => SettingsReview.Saving ? null : repairKit;
        internal string[] VerifiedInviteHashes => !inviteRefresh && !forceHash && !SettingsReview.Saving &&
            baseline.Ready && cached?.Failures == 0 &&
            cached.Rows.Any(row => string.Equals(row.Id, "modconfmenu", StringComparison.OrdinalIgnoreCase)) &&
            cached.Hashes.All(hash => !string.IsNullOrEmpty(hash)) ? cached.Hashes : null;

        private SessionEntry InviteSettingsRow => baseline.Entries.FirstOrDefault(row =>
            row.Id == SteamInviteSettingsPolicy.PluginId && row.Version == SteamInviteSettingsPolicy.Version &&
            SteamInviteSettingsPolicy.Schema.AcceptsBinary(row.Hash) && !string.IsNullOrEmpty(row.Suggestion));

        internal bool InviteSettingsVerified => VerifiedInviteHashes != null && InviteSettingsRow != null;

        internal bool InviteSettingsBaseline(string vector) =>
            VerifiedInviteHashes != null && InviteSettingsRow?.Suggestion == vector && vector != null;

        internal bool SetInviteSettings(object owner, string before, string readback, string digest, Func<bool> verify)
        {
            if (owner == null || inviteSettingsOwner != null || readback == null || digest == null || verify == null ||
                !InviteSettingsBaseline(before)) return false;
            inviteSettingsOwner = owner;
            inviteProjection = new SteamInviteSettingsProjection(readback, digest);
            inviteSettingsReadback = verify;
            SettingsReview.TemporaryInviteSettings = readback;
            ProjectInviteSettings();
            return HasInviteSettings(owner, digest);
        }

        internal bool HasInviteSettings(object owner, string digest) =>
            owner != null && ReferenceEquals(owner, inviteSettingsOwner) && effectiveInvite?.Ready == true &&
            inviteProjection.Digest == digest && VerifiedInviteHashes != null;

        internal SteamInviteSettingsReadback ObserveInviteSettings(object owner, bool actualMatches)
        {
            if (owner == null || !ReferenceEquals(owner, inviteSettingsOwner))
                return SteamInviteSettingsReadback.Unchanged;
            var transition = inviteProjection.Observe(actualMatches);
            if (transition != SteamInviteSettingsReadback.Unchanged) ProjectInviteSettings();
            return transition;
        }

        internal void ClearInviteSettings(object owner)
        {
            if (owner == null || !ReferenceEquals(owner, inviteSettingsOwner)) return;
            effectiveInvite = null;
            inviteSettingsOwner = null;
            inviteProjection = null;
            inviteSettingsReadback = null;
            SettingsReview.TemporaryInviteSettings = null;
            SettingsReview.TemporaryInviteSettingsVerified = false;
        }

        // Keep personal values and binary verification in the normal
        // snapshot. Only the leased row in the session manifest differs.
        private void ProjectInviteSettings()
        {
            effectiveInvite = null;
            if (inviteSettingsOwner == null) return;
            bool ready = inviteProjection.Verified && baseline.Ready && InviteSettingsRow != null;
            var entries = baseline.Entries;
            int index = Array.FindIndex(entries, row => row.Id == SteamInviteSettingsPolicy.PluginId);
            if (index >= 0)
            {
                var row = entries[index];
                entries = (SessionEntry[])entries.Clone();
                entries[index] = new SessionEntry
                {
                    Id = row.Id, Version = row.Version, Hash = row.Hash, Rule = row.Rule,
                    MinimumVersion = row.MinimumVersion, Settings = ready ? inviteProjection.Digest : null,
                    Suggestion = ready ? inviteProjection.Vector : null
                };
            }
            effectiveInvite = new SessionManifest
            {
                Ready = ready, Enforce = baseline.Enforce, AllowExtras = baseline.AllowExtras, Entries = entries
            };
            SettingsReview.TemporaryInviteSettingsVerified = ready;
        }

        internal string Status
        {
            get
            {
                if (policyStatus != null) return policyStatus;
                if (!ReadyToConfigure) return "Reading multiplayer policy…";
                if (reportedFailures > 0) return "Some loaded mods could not be verified. Check the log, restart after changes, or refresh.";
                if (inviteSettingsOwner != null) return effectiveInvite.Ready
                    ? "Inventory Stacking is using temporary settings from your host."
                    : "Temporary Inventory Stacking settings could not be verified.";
                if (Current.Ready) return "Loaded mod inventory is ready.";
                return "Verifying loaded mods…";
            }
        }

        internal string DisplayName(string id) => names.TryGetValue(id, out var name) ? name : id;

        private string VerifiedSettingsHash(string id, string version, Guid module)
        {
            // Applying one mod invalidates the settings snapshot. Other
            // proposals can still use the verified identity of their loaded DLL.
            foreach (var row in sources)
            {
                if (row.Id == id && row.Version == version && row.LoadedModule == module &&
                    !string.IsNullOrEmpty(row.AssemblyPath) &&
                    verified.TryGetValue(row.AssemblyPath, out var binary) && binary.Matches(module, row.AssemblyName))
                    return binary.Hash;
            }
            return null;
        }

        internal string VerifiedModuleHash(string id, string version, Guid module)
        {
            var kit = VerifiedRepairKit;
            if (kit == null || !Array.Exists(kit, row =>
                string.Equals(row.guid, id, StringComparison.OrdinalIgnoreCase) && row.version == version))
                return null;
            string actual = null;
            foreach (var row in sources)
            {
                if (!string.Equals(row.Id, id, StringComparison.OrdinalIgnoreCase))
                    continue;
                if (actual != null || row.LoadedModule != module || row.Version != version)
                    return null;
                actual = row.Id;
            }
            return actual == null ? null : VerifiedSettingsHash(actual, version, module);
        }

        internal static bool ValidRuleId(string id) => SessionPolicy.ValidId(id);

        internal void Refresh()
        {
            captureRequested = true;
            forceHash = true;
        }

        // An explicit repair approval needs its own fresh binary read. It
        // must not reset invite freshness or reuse the periodic hash cache
        // as evidence that the files are still the same.
        internal Task<bool> VerifyRepairApproval(LiveRepairBuild[] expected)
        {
            if (stopped || expected == null || !ReferenceEquals(expected, VerifiedRepairKit))
                return null;
            var captured = sources;
            var previous = verified;
            return Task.Run(() =>
            {
                try
                {
                    if (captured.Length != expected.Length) return false;
                    var result = ReadHashes(captured, previous, true);
                    if (result.Failures != 0) return false;
                    for (int i = 0; i < captured.Length; i++)
                    {
                        if (!string.Equals(captured[i].Id, expected[i].guid, StringComparison.OrdinalIgnoreCase) ||
                            captured[i].Version != expected[i].version || result.Hashes[i] != expected[i].sha256)
                            return false;
                    }
                    return true;
                }
                catch (Exception) { return false; }
            });
        }

        internal void InvalidateRepairApproval(LiveRepairBuild[] expected)
        {
            if (expected != null && ReferenceEquals(repairKit, expected))
            {
                ClearRepairKit();
                captureRequested = true;
            }
        }

        private void ClearRepairKit()
        {
            repairKit = null;
            repairVerificationEpoch++;
        }

        internal void RefreshForInvite()
        {
            inviteRefresh = true;
            Refresh();
        }

        private void SettingsChanged()
        {
            hasCapture = false;
            cached = null;
            ClearRepairKit();
            captureRequested = true;
            Publish();
        }

        internal void Configure(bool enforce, bool share, bool strict)
        {
            if (options == null || stopped) return;
            if (!policyReadFailed && options.Enforce == enforce && options.Share == share && options.Strict == strict) return;
            options.Enforce = enforce;
            options.Share = share;
            options.Strict = strict;
            Changed();
        }

        internal bool SetRule(string id, SessionRule rule)
        {
            if (options == null || stopped || !ValidRuleId(id) ||
                string.Equals(id, SyncId, StringComparison.OrdinalIgnoreCase)) return false;
            if (!options.Rules.ContainsKey(id) && options.Rules.Count >= MaxEntries) return false;
            if (!names.ContainsKey(id) && rule != SessionRule.Prohibited) return false;
            options.Rules[id] = rule;
            if (rule != SessionRule.Required) options.MinimumVersions.Remove(id);
            else if (!options.MinimumVersions.ContainsKey(id))
            {
                var installed = Current.Entries.FirstOrDefault(row => string.Equals(row.Id, id, StringComparison.OrdinalIgnoreCase));
                if (installed != null) options.MinimumVersions[id] = installed.Version;
            }
            Changed();
            return true;
        }

        internal bool SetMinimum(string id, string version)
        {
            if (options == null || stopped || !options.Rules.TryGetValue(id, out var choice) ||
                choice != SessionRule.Required)
                return false;
            var local = Current.Entries.FirstOrDefault(row => string.Equals(row.Id, id, StringComparison.OrdinalIgnoreCase));
            if (local == null || !SessionPolicy.TryVersion(version, out var minimum)
                || !SessionPolicy.TryVersion(local.Version, out var installed) || minimum > installed)
                return false;
            if (options.MinimumVersions.TryGetValue(id, out var previous) && previous == version) return true;
            options.MinimumVersions[id] = version;
            Changed();
            return true;
        }

        internal void ResetRule(string id)
        {
            if (options?.Rules.Remove(id) == true)
            {
                options.MinimumVersions.Remove(id);
                Changed();
            }
        }

        private void Changed()
        {
            policyReadFailed = false;
            saveRequested = true;
            Publish();
        }

        internal void Tick()
        {
            if (stopped) return;
            SettingsReview.Tick();
            PollOptions();
            PollBuild();
            if (options == null || SettingsReview.Saving) return;
            float now = Time.realtimeSinceStartup;
            if (!captureRequested && now < nextCapture && !(forceHash && building == null)) return;
            captureRequested = false;
            nextCapture = now + Period;
            var diagnostics = captureForIncidents();
            try
            {
                CaptureRow[] next = Capture();
                captures++;
                bool changed = !hasCapture || !Same(next, sources);
                hasCapture = true;
                if (changed)
                {
                    sources = next;
                    cached = null;
                    ClearRepairKit();
                    names.Clear();
                    foreach (CaptureRow row in next) names[row.Id] = row.Name;
                    Publish();
                }
                if (building == null)
                {
                    var previous = verified;
                    bool fullScan = forceHash;
                    forceHash = false;
                    building = Task.Run(() => ReadHashes(next, previous, fullScan));
                    buildingRepairEpoch = repairVerificationEpoch;
                    buildDiagnostics = diagnostics;
                }
                else
                {
                    dropped++;
                    ResearchMode.Record("inventory", "verify-deferred", a: dropped, tag: "pending");
                    log.LogInfo($"Multiplayer inventory deferred. pending=1 deferred={dropped}");
                }
            }
            catch (Exception error)
            {
                hasCapture = false;
                cached = null;
                ClearRepairKit();
                diagnostics?.RecordFailure(ModFailureCategory.Inventory, "Other", "", error.GetType().Name, "capture");
                ResearchMode.Failure("inventory-capture", error);
                RecordFailures(1, "Multiplayer inventory capture failed (" + error.GetType().Name + ").");
                Publish();
            }
        }

        private void PollOptions()
        {
            if (loadingPolicy?.IsCompleted == true)
            {
                if (loadingPolicy.Status == TaskStatus.RanToCompletion)
                {
                    options = loadingPolicy.Result;
                    ResearchMode.Record("policy", "multiplayer-load", a: options.Enforce ? 1 : 0,
                        b: options.Share ? 1 : 0, c: options.Strict ? 1 : 0, tag: "loaded");
                }
                else
                {
                    options = new SessionCompatibilityConfig { Enforce = true, Share = false };
                    policyReadFailed = true;
                    _ = loadingPolicy.Exception;
                    policyStatus = "Could not read multiplayer policy. Review the settings here before hosting or joining.";
                    log.LogWarning("Multiplayer policy read failed. Host checks stay enabled and inventory sharing is off.");
                    ResearchMode.Record("policy", "multiplayer-load", a: 1, tag: "invalid");
                }
                loadingPolicy = null;
                Publish();
            }
            if (savingPolicy?.IsCompleted == true)
            {
                bool success = savingPolicy.Status == TaskStatus.RanToCompletion && savingPolicy.Result;
                _ = savingPolicy.Exception;
                savingPolicy = null;
                if (success)
                {
                    saved++;
                    policyStatus = null;
                    log.LogInfo($"Multiplayer policy saved. saved={saved} failures={saveFailures}");
                }
                else
                {
                    saveFailures++;
                    policyStatus = "Multiplayer changes apply now. The policy could not be saved.";
                    log.LogWarning($"Multiplayer policy save failed. saved={saved} failures={saveFailures}");
                }
            }
            if (savingPolicy != null || options == null || !saveRequested) return;
            saveRequested = false;
            var pending = new SessionCompatibilityConfig { Enforce = options.Enforce, Share = options.Share, Strict = options.Strict };
            foreach (var item in options.Rules) pending.Rules.Add(item.Key, item.Value);
            foreach (var item in options.MinimumVersions) pending.MinimumVersions.Add(item.Key, item.Value);
            savingPolicy = Task.Run(() => SaveOptions(policyPath, pending));
        }

        private void PollBuild()
        {
            if (building?.IsCompleted != true) return;
            var diagnostics = ReferenceEquals(buildDiagnostics, captureForIncidents()) ? buildDiagnostics : null;
            if (building.Status == TaskStatus.RanToCompletion)
            {
                InventoryResult result = building.Result;
                builds++;
                verified = result.Verified;
                if (hasCapture && Same(sources, result.Rows))
                {
                    bool different = cached == null || !cached.Hashes.SequenceEqual(result.Hashes) ||
                        !cached.SettingsHashes.SequenceEqual(result.SettingsHashes);
                    cached = result;
                    if (buildingRepairEpoch == repairVerificationEpoch)
                        UpdateRepairKit(result);
                    else
                        captureRequested = true;
                    if (!forceHash) inviteRefresh = false;
                    if (diagnostics != null && result.Failures > 0)
                    {
                        var first = Array.Find(result.Rows, row => row.Id == result.FirstFailedId);
                        diagnostics.RecordFailure(ModFailureCategory.Inventory, first?.Name, first?.Version,
                            result.FirstFailureType, result.FirstFailureStage, result.Failures, result.FirstFailureAt);
                    }
                    RecordFailures(result.Failures, "Could not verify loaded DLLs or gameplay settings. " +
                        $"first={result.FirstFailedId ?? "none"} reason={result.FirstFailureType ?? "none"} " +
                        $"stage={result.FirstFailureStage ?? "none"}");
                    ResearchMode.Record("inventory", "verify-completed", a: sources.Length, b: result.Failures,
                        c: builds, tag: result.FirstFailureStage ?? "");
                    if (different)
                    {
                        int settings = result.SettingsHashes.Count(hash => hash != null);
                        log.LogInfo($"Multiplayer inventory updated. captures={captures} scans={builds} plugins={sources.Length} settings={settings} failures={failedReads}");
                    }
                    Publish();
                }
                else
                {
                    ClearRepairKit();
                    dropped++;
                    ResearchMode.Record("inventory", "verify-deferred", a: dropped, tag: "changed");
                    captureRequested = true;
                    log.LogInfo($"Multiplayer inventory changed during verification. deferred={dropped}");
                }
            }
            else
            {
                var error = building.Exception?.GetBaseException();
                diagnostics?.RecordFailure(ModFailureCategory.Inventory, "Other", "", error?.GetType().Name, "worker");
                cached = null;
                ClearRepairKit();
                RecordFailures(1, "Multiplayer inventory worker failed.");
                ResearchMode.Record("fault", "inventory-worker", a: 1);
                Publish();
            }
            building = null;
            buildDiagnostics = null;
        }

        private void UpdateRepairKit(InventoryResult result)
        {
            // Verified can contain a previous successful read after a current
            // file failure. Repair decisions use only this worker's fresh rows
            // and hashes. Multiplayer policy placeholders never enter here.
            if (result.Failures != 0 || result.Rows.Length > LiveRepairCatalog.MaxKitEntries ||
                !result.Rows.Any(row => string.Equals(row.Id, SyncId, StringComparison.OrdinalIgnoreCase)))
            {
                repairKit = null;
                return;
            }
            var next = new LiveRepairBuild[result.Rows.Length];
            for (int i = 0; i < next.Length; i++)
                next[i] = new LiveRepairBuild
                {
                    guid = result.Rows[i].Id.ToLowerInvariant(),
                    version = result.Rows[i].Version,
                    sha256 = result.Hashes[i]
                };
            if (!LiveRepairCatalog.ValidateKit(next))
                repairKit = null;
            else if (!LiveRepairCatalog.SameKit(repairKit, next))
                repairKit = next;
        }

        private void RecordFailures(int count, string message)
        {
            failedReads += count;
            if (count > 0 && (count != reportedFailures || message != reportedFailureMessage))
                log.LogWarning($"{message} latest={count} total={failedReads}");
            reportedFailures = count;
            reportedFailureMessage = message;
        }

        private void Publish()
        {
            if (options == null) return;
            var seen = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
            var rows = new List<SessionEntry>(sources.Length + options.Rules.Count);
            for (int i = 0; i < sources.Length; i++)
            {
                CaptureRow row = sources[i];
                seen.Add(row.Id);
                var choice = options.ResolveRule(row.Id, row.Version, GameplayIds.Contains(row.Id));
                options.MinimumVersions.TryGetValue(row.Id, out string minimum);
                string settings = cached?.SettingsHashes[i];
                rows.Add(new SessionEntry
                {
                    Id = row.Id, Version = row.Version, Rule = choice, Hash = cached?.Hashes[i],
                    Settings = settings, Suggestion = settings == null ? null : row.Suggestion,
                    MinimumVersion = choice == SessionRule.Required ? minimum ?? row.Version : null
                });
            }
            foreach (var item in options.Rules)
            {
                if (seen.Contains(item.Key) || item.Value == SessionRule.Optional) continue;
                options.MinimumVersions.TryGetValue(item.Key, out string minimum);
                rows.Add(new SessionEntry { Id = item.Key, Rule = item.Value, MinimumVersion = minimum });
            }
            baseline = new SessionManifest
            {
                Enforce = options.Enforce,
                AllowExtras = !options.Strict,
                Ready = !policyReadFailed && hasCapture && cached != null &&
                    rows.All(SessionPolicy.HasRequiredSettings) &&
                    rows.Count <= MaxEntries && seen.Contains(SyncId),
                Entries = rows.OrderBy(row => row.Id, StringComparer.OrdinalIgnoreCase).ToArray()
            };
            ProjectInviteSettings();
        }

        private static bool Same(CaptureRow[] left, CaptureRow[] right)
        {
            if (left.Length != right.Length) return false;
            for (int i = 0; i < left.Length; i++)
                if (!left[i].SameSource(right[i])) return false;
            return true;
        }

        private static CaptureRow[] Capture()
        {
            var rows = new List<CaptureRow>();
            var ids = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
            foreach (var plugin in Chainloader.PluginInfos.Values)
            {
                if (!plugin.Instance || !plugin.Instance.isActiveAndEnabled) continue;
                string id = plugin.Metadata.GUID;
                if (!ValidRuleId(id) || !ids.Add(id) || rows.Count >= MaxEntries)
                    throw new InvalidOperationException("Unsupported plugin inventory.");
                var assembly = plugin.Instance.GetType().Assembly;
                string version = plugin.Metadata.Version.ToString();
                string vector = SessionSettings.Vector(id, version, plugin.Instance.Config);
                string settings = vector;
                if (string.Equals(id, SlotId, StringComparison.OrdinalIgnoreCase))
                    settings = ReadSlotSettings(plugin.Instance.Config);
                rows.Add(new CaptureRow
                {
                    Id = id, Name = plugin.Metadata.Name, Version = version,
                    AssemblyPath = string.IsNullOrEmpty(assembly.Location) ? plugin.Location : assembly.Location,
                    AssemblyName = assembly.GetName().Name,
                    LoadedModule = assembly.ManifestModule.ModuleVersionId,
                    Settings = settings, Suggestion = vector
                });
            }
            return rows.OrderBy(row => row.Id, StringComparer.OrdinalIgnoreCase).ToArray();
        }

        private static string ReadSlotSettings(ConfigFile config)
        {
            var text = new StringBuilder();
            foreach (var key in SlotSettings)
            {
                string value;
                if (!config.ContainsKey(key)) return "";
                object setting = config[key].BoxedValue;
                if (setting is bool enabled) value = enabled ? "true" : "false";
                else if (setting is int number) value = number.ToString(CultureInfo.InvariantCulture);
                else return "";
                text.Append(key.Section).Append('/').Append(key.Key).Append('=').Append(value).Append('\n');
            }
            return text.ToString();
        }

        private static InventoryResult ReadHashes(CaptureRow[] rows, Dictionary<string, LoadedPluginBinary> previous,
            bool fullScan)
        {
            var result = new InventoryResult
            {
                Rows = rows, Hashes = new string[rows.Length], SettingsHashes = new string[rows.Length],
                Verified = new Dictionary<string, LoadedPluginBinary>(StringComparer.Ordinal)
            };
            using (var sha = SHA256.Create())
            {
                for (int i = 0; i < rows.Length; i++)
                {
                    var row = rows[i];
                    string stage = "details";
                    try
                    {
                        LoadedPluginBinary earlier = null;
                        if (!string.IsNullOrEmpty(row.AssemblyPath))
                        {
                            if (!result.Verified.TryGetValue(row.AssemblyPath, out earlier))
                                previous.TryGetValue(row.AssemblyPath, out earlier);
                            // Keep the last good hash for the live assembly even if the
                            // deployed file temporarily becomes unreadable or changes.
                            if (earlier != null && earlier.Matches(row.LoadedModule, row.AssemblyName))
                                result.Verified[row.AssemblyPath] = earlier;
                        }
                        if (string.IsNullOrEmpty(row.AssemblyPath))
                            throw new InvalidDataException("Loaded mod details are incomplete.");
                        var binary = LoadedPluginBinary.Verify(row.AssemblyPath, row.LoadedModule,
                            row.AssemblyName, earlier, fullScan, sha, ref stage);
                        result.Verified[row.AssemblyPath] = binary;
                        result.Hashes[i] = binary.Hash;
                        stage = "settings";
                        var schema = SessionSettingPolicy.Find(row.Id, row.Version);
                        if (schema?.AcceptsBinary(binary.Hash) == true)
                        {
                            if (string.IsNullOrEmpty(row.Settings) ||
                                SessionSettingPolicy.Decode(schema, row.Suggestion) == null)
                                throw new InvalidDataException("Reviewed gameplay settings are incomplete.");
                            result.SettingsHashes[i] = Hex(sha.ComputeHash(Encoding.UTF8.GetBytes(row.Settings)));
                        }
                    }
                    catch (Exception error)
                    {
                        // Keep the verified identity when the settings proof is missing.
                        // Admission can then distinguish missing settings from an unknown build.
                        if (stage != "settings" || !SessionSettingPolicy.RequiresAttestation(
                            row.Id, row.Version, result.Hashes[i]))
                            result.Hashes[i] = null;
                        result.Failures++;
                        if (result.FirstFailedId == null)
                        {
                            result.FirstFailureAt = DateTimeOffset.UtcNow.ToUnixTimeSeconds();
                            result.FirstFailedId = row.Id;
                            result.FirstFailureType = error.GetType().Name;
                            result.FirstFailureStage = stage;
                        }
                    }
                }
            }
            return result;
        }

        private static string Hex(byte[] bytes) =>
            BitConverter.ToString(bytes).Replace("-", "").ToLowerInvariant();

        private static SessionCompatibilityConfig LoadOptions(string path)
        {
            BindingPublisher.ValidateDirectory(Path.GetDirectoryName(path));
            BindingPublisher.ValidateTarget(path);
            try
            {
                using (FileStream stream = File.OpenRead(path))
                    return SessionCompatibilityConfig.Read(stream);
            }
            catch (FileNotFoundException)
            {
                return new SessionCompatibilityConfig();
            }
        }

        private static bool SaveOptions(string path, SessionCompatibilityConfig options)
        {
            BindingPublisher.ValidateDirectory(Path.GetDirectoryName(path));
            BindingPublisher.ValidateTarget(path);
            string temporary = path + "." + Guid.NewGuid().ToString("N") + ".tmp";
            using (new FileStream(temporary, FileMode.CreateNew, FileAccess.Write, FileShare.None)) { }
            try
            {
                var config = new ConfigFile(temporary, false) { SaveOnConfigSet = false };
                config.Bind(SessionCompatibilityConfig.Section, SessionCompatibilityConfig.EnforceKey,
                    SessionCompatibilityConfig.DefaultEnforce, "Require compatible plugins from guests before joining.").Value = options.Enforce;
                config.Bind(SessionCompatibilityConfig.Section, SessionCompatibilityConfig.ShareKey,
                    SessionCompatibilityConfig.DefaultShare, "Share mod identifiers, versions and fingerprints with the host when joining.").Value = options.Share;
                config.Bind(SessionCompatibilityConfig.Section, SessionCompatibilityConfig.StrictKey,
                    SessionCompatibilityConfig.DefaultStrict, "Require exact matches for the host's loaded mods and reject unlisted mods.").Value = options.Strict;
                config.Bind(SessionCompatibilityConfig.RulesSection, SessionCompatibilityConfig.RulesKey, "",
                    "Custom rules keyed by BepInEx plugin ID.").Value = string.Join(";",
                    options.Rules.OrderBy(item => item.Key, StringComparer.OrdinalIgnoreCase)
                        .Select(item => options.MinimumVersions.TryGetValue(item.Key, out var minimum)
                            ? item.Key + ":" + item.Value + ":" + minimum : item.Key + ":" + item.Value));
                config.Save();
                BindingPublisher.ValidateTarget(path);
                BindingPublisher.RenameSnapshot(temporary, path);
                return true;
            }
            finally
            {
                if (File.Exists(temporary)) File.Delete(temporary);
            }
        }

        public void Dispose()
        {
            stopped = true;
            SettingsReview.SettingsChanged -= SettingsChanged;
        }
    }
}
