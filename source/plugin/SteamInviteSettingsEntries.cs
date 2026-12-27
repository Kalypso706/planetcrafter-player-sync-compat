using System;
using System.IO;
using System.Reflection;
using System.Security.Cryptography;
using BepInEx;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using static PlanetCrafterPlayerSync.SteamInviteSettingsPolicy;

namespace PlanetCrafterPlayerSync
{
    // Only the reviewed Inventory Stacking build reads these three
    // registered entries through mutable static references.
    internal sealed class SteamInviteSettingsEntries
    {
        private static readonly int[] Leased = { StackSize, DroneItems, CraftRadius };
        private static readonly string[] StaticFields =
        {
            "MaxStackSize", "DroneItemsPerTrip", "LaunchPlatformMultiRocket", "RemoteCraftEnabled", "RemoteCraftRadius"
        };
        internal BaseUnityPlugin Instance;
        private ConfigFile config;
        private ConfigEntryBase[] baseline;
        private FieldInfo[] fields;
        private ConfigEntryBase[] detached;

        internal static SteamInviteSettingsEntries Capture(string expected)
        {
            if (!Chainloader.PluginInfos.TryGetValue(PluginId, out var plugin) || !plugin.Instance ||
                !plugin.Instance.isActiveAndEnabled || plugin.Metadata.Version.ToString() != SteamInviteSettingsPolicy.Version)
                return null;
            var type = plugin.Instance.GetType();
            if (!CollisionPolicy.ReviewedInventoryStacking(type.Assembly.ManifestModule.ModuleVersionId))
                return null;
            var config = plugin.Instance.Config;
            var original = new ConfigEntryBase[Schema.Fields.Length];
            for (int i = 0; i < original.Length; i++)
            {
                var key = Schema.Fields[i];
                var definition = new ConfigDefinition(key.Section, key.Key);
                if (config == null || !config.ContainsKey(definition)) return null;
                original[i] = config[definition];
                if (original[i].SettingType != key.Type) return null;
            }
            const BindingFlags declared = BindingFlags.Static | BindingFlags.DeclaredOnly |
                BindingFlags.Public | BindingFlags.NonPublic;
            var fields = new FieldInfo[StaticFields.Length];
            for (int i = 0; i < fields.Length; i++)
            {
                var field = type.GetField(StaticFields[i], declared);
                if (field == null || field.IsInitOnly || field.FieldType != original[i].GetType() ||
                    !ReferenceEquals(field.GetValue(null), original[i])) return null;
                fields[i] = field;
            }
            var entries = new SteamInviteSettingsEntries
            {
                Instance = plugin.Instance, config = config, baseline = original, fields = fields
            };
            return entries.OriginalVector() == expected ? entries : null;
        }

        private bool LoadedOwner() =>
            Instance && Instance.isActiveAndEnabled && Chainloader.PluginInfos.TryGetValue(PluginId, out var plugin) &&
            ReferenceEquals(plugin.Instance, Instance) && ReferenceEquals(Instance.Config, config);

        internal bool CurrentOwner()
        {
            if (!LoadedOwner()) return false;
            foreach (var entry in baseline)
                if (!config.ContainsKey(entry.Definition) || !ReferenceEquals(config[entry.Definition], entry))
                    return false;
            return true;
        }

        internal string OriginalVector()
        {
            var values = new object[baseline.Length];
            for (int i = 0; i < values.Length; i++) values[i] = baseline[i].BoxedValue;
            return SessionSettingPolicy.Encode(Schema, values);
        }

        // Called before a compatibility reader can use the current manifest.
        // Typed getters avoid hashing, string conversion and ConfigFile locks.
        internal bool EffectiveMatches(object[] expected)
        {
            if (detached == null || expected == null || !LoadedOwner()) return false;
            for (int i = 0; i < fields.Length; i++)
                if (!ReferenceEquals(fields[i].GetValue(null), detached[i] ?? baseline[i])) return false;
            return ((ConfigEntry<int>)detached[StackSize]).Value == (int)expected[StackSize] &&
                ((ConfigEntry<int>)detached[DroneItems]).Value == (int)expected[DroneItems] &&
                ((ConfigEntry<float>)detached[CraftRadius]).Value == (float)expected[CraftRadius] &&
                ((ConfigEntry<bool>)baseline[MultiRocket]).Value == (bool)expected[MultiRocket] &&
                ((ConfigEntry<bool>)baseline[RemoteCraft]).Value == (bool)expected[RemoteCraft];
        }

        internal bool Swap(ConfigEntryBase[] replacements)
        {
            for (int i = 0; i < fields.Length; i++)
                if (!ReferenceEquals(fields[i].GetValue(null), baseline[i])) return false;
            // Publish ownership first so a failed partial swap is reversible.
            detached = replacements;
            foreach (int index in Leased) fields[index].SetValue(null, detached[index]);
            return true;
        }

        internal string EffectiveVector()
        {
            if (detached == null || !CurrentOwner()) return null;
            var values = new object[baseline.Length];
            for (int i = 0; i < fields.Length; i++)
            {
                if (!(fields[i].GetValue(null) is ConfigEntryBase current) ||
                    !ReferenceEquals(current, detached[i] ?? baseline[i])) return null;
                values[i] = current.BoxedValue;
            }
            return SessionSettingPolicy.Encode(Schema, values);
        }

        internal bool Restore()
        {
            if (detached == null) return true;
            bool restored = true;
            for (int i = Leased.Length - 1; i >= 0; i--)
            {
                int index = Leased[i];
                try
                {
                    if (ReferenceEquals(fields[index].GetValue(null), detached[index]))
                        fields[index].SetValue(null, baseline[index]);
                }
                catch (Exception) { restored = false; }
            }
            if (restored) detached = null;
            return restored;
        }

        internal static ConfigEntryBase[] Prepare(string path, Guid module, string name,
            string directory, object[] desired)
        {
            using var sha = SHA256.Create();
            string stage = "";
            var binary = LoadedPluginBinary.Verify(path, module, name, null, true, sha, ref stage);
            if (!Schema.AcceptsBinary(binary.Hash)) return null;
            // An existing directory cannot be opened as a settings file.
            // Detached entries never save, reload, or use vendor Config.
            if (string.IsNullOrEmpty(directory) || !Directory.Exists(directory) || File.Exists(directory))
                return null;
            var detached = new ConfigFile(directory, false) { SaveOnConfigSet = false };
            var entries = new ConfigEntryBase[StaticFields.Length];
            entries[StackSize] = Bind(detached, StackSize, (int)desired[StackSize]);
            entries[DroneItems] = Bind(detached, DroneItems, (int)desired[DroneItems]);
            entries[CraftRadius] = Bind(detached, CraftRadius, (float)desired[CraftRadius]);
            return entries;
        }

        private static ConfigEntry<T> Bind<T>(ConfigFile config, int index, T value)
        {
            var field = Schema.Fields[index];
            return config.Bind(field.Section, field.Key, value, "");
        }
    }
}
