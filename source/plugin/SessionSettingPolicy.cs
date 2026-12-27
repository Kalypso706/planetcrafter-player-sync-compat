using System;
using System.Globalization;

namespace PlanetCrafterPlayerSync
{
    internal static class SessionSettingPolicy
    {
        internal sealed class Field
        {
            internal readonly string Section, Key, Label;
            internal readonly Type Type;
            private readonly double minimum, maximum;

            internal Field(string section, string key, string label, Type type, double minimum = 0, double maximum = 1)
            {
                Section = section;
                Key = key;
                Label = label;
                Type = type;
                this.minimum = minimum;
                this.maximum = maximum;
            }

            internal string Format(object value)
            {
                if (Type == typeof(bool) && value is bool flag)
                    return flag ? "1" : "0";
                if (Type == typeof(int) && value is int count && count >= minimum && count <= maximum)
                    return count.ToString(CultureInfo.InvariantCulture);
                if (Type == typeof(float) && value is float number && number >= minimum && number <= maximum)
                    return number.ToString("R", CultureInfo.InvariantCulture);
                return null;
            }

            internal object Parse(string text)
            {
                if (Type == typeof(bool))
                {
                    if (text == "1") return true;
                    if (text == "0") return false;
                }
                if (Type == typeof(int) && int.TryParse(text, NumberStyles.None, CultureInfo.InvariantCulture,
                    out int count) && Format(count) == text)
                    return count;
                if (Type == typeof(float) && float.TryParse(text, NumberStyles.Float, CultureInfo.InvariantCulture,
                    out float number) && Format(number) == text)
                    return number;
                return null;
            }

            internal string Display(object value) =>
                value is bool flag ? (flag ? "On" : "Off") : Format(value);
        }

        internal sealed class Schema
        {
            internal readonly string Id, Version, Tag, Title;
            internal readonly Field[] Fields;
            private readonly string[] reviewedHashes;

            internal Schema(string id, string version, string tag, string title, string sha256, params Field[] fields)
                : this(id, version, tag, title, new[] { sha256 }, fields) { }

            internal Schema(string id, string version, string tag, string title, string[] sha256, params Field[] fields)
            {
                Id = id;
                Version = version;
                Tag = tag;
                Title = title;
                reviewedHashes = sha256;
                Fields = fields;
            }

            internal bool AcceptsBinary(string hash) => Array.IndexOf(reviewedHashes, hash) >= 0;
        }

        // Keep the reviewed builds and ordered fields aligned with the desktop projection.
        internal const int MaxVectorLength = 120;
        internal const string InventoryStackingId = "com.frozenshtoldts.inventorystacking";
        internal const string CraftFromContainersId = "aedenthorn.CraftFromContainers";
        private static readonly Schema Rover = new Schema("local.planetcrafter.rovergears", "1.2.0", "R1", "Rover Gears",
            "a145ed0673e60d2c190159d8e854ea7b70204a60e217f72169237c8eb9e87fa7",
            new Field("General", "Enabled", "Enabled", typeof(bool)),
            new Field("General", "RequireTransmissionChip", "Require transmission chip", typeof(bool)),
            new Field("Speed", "LowPercent", "Low speed percent", typeof(int), 1, 200),
            new Field("Speed", "TrailPercent", "Trail speed percent", typeof(int), 1, 200),
            new Field("Speed", "FullPercent", "Full speed percent", typeof(int), 1, 200),
            new Field("Speed", "OverdrivePercent", "Overdrive speed percent", typeof(int), 1, 200));
        private static Schema Stacking(string version, string tag, string hash, int maximumDroneItems) =>
            new Schema(InventoryStackingId, version, tag, "Inventory Stacking", hash,
            new Field("General", "MaxStackSize", "Maximum stack size", typeof(int), 1, 9999),
            new Field("Drones", "DroneItemsPerTrip", "Drone items per trip", typeof(int), 1, maximumDroneItems),
            new Field("LaunchPlatform", "LaunchPlatformMultiRocket", "Multiple rockets on launch platform", typeof(bool)),
            new Field("RemoteCraft", "RemoteCraftEnabled", "Remote crafting", typeof(bool)),
            new Field("RemoteCraft", "RemoteCraftRadius", "Remote crafting radius in meters", typeof(float), 1, 500));
        private static readonly Schema Stacking207 = Stacking("2.0.7", "I1",
            "72d47d883099f72d7c13a6b4359aa9305f4e546c81bd6b626353ba6e770de184", 100000);
        private static readonly Schema Stacking208 = Stacking("2.0.8", "I2",
            "4bff561c858eb60719e103de3a5f1da32affcf713b8e228bb3d632e8c60b489f", 999);
        private static readonly Schema CraftFromContainers = new Schema(CraftFromContainersId, "0.7.2", "F1", "Craft From Containers",
            "9ef8109f5f8062350e63b837c4fd7c410524ade9cd2428caa3613ea1f2cb8629",
            new Field("General", "Enabled", "Enabled", typeof(bool)));
        private static readonly Schema Equipment = new Schema("deadinternet.planetcrafter.equipmentextend", "2.0.2", "E1", "Equipment Extend",
            "3ca3587995b03e7c9b68e365241c24e3b891908102c818b96ec548662698b863",
            new Field("General", "Enabled", "Enabled", typeof(bool)),
            new Field("Slots", "ExtraEquipmentSlots", "Extra equipment slots", typeof(int), 0, 16),
            new Field("Stacking", "StackBackpacks", "Stack backpacks", typeof(bool)),
            new Field("Stacking", "StackOxygenTanks", "Stack oxygen tanks", typeof(bool)),
            new Field("Stacking", "StackEquipmentExpansions", "Stack equipment expansions", typeof(bool)),
            new Field("Stacking", "StackBoots", "Stack boots", typeof(bool)),
            new Field("Stacking", "StackJetpacks", "Stack jetpacks", typeof(bool)));
        private static readonly string[] AutoCrafterHashes =
        {
            "2723dac54cc5c4bd5f8da915fee9cb62178a1c25bb1cf9286a599b086e841ddf",
            "99e9acb67a1d9d5dba17dd9e39b2f17e8a9915dacf46597fd457488c915b26bc"
        };
        private static readonly Field[] AutoCrafterFields =
        {
            new Field("Defaults", "DefaultOutputLimitWhenEnabled", "Default output limit", typeof(int), 0, 1000000),
            new Field("Defaults", "DefaultInputThresholdWhenEnabled", "Default ingredient limit", typeof(int), 0, 1000000),
            new Field("General", "Range", "Crafting range in meters", typeof(int), 1, 500)
        };
        private static readonly Schema Storage = new Schema("aedenthorn.StorageCustomization", "0.7.2", "S1", "Storage Customization",
            "ec28db9cad183cfd4525b5e853e15a750557981f9a35925cad2c4f5714b06c58",
            new Field("General", "Enabled", "Enabled", typeof(bool)),
            new Field("Options", "IconScale", "Inventory icon scale", typeof(float), 0.25, 2),
            new Field("Options", "ChestStorageSize", "Chest slots", typeof(int), 1, 1000),
            new Field("Options", "LockerStorageSize", "Locker slots", typeof(int), 1, 1000),
            new Field("Options", "Locker2StorageSize", "Large locker slots", typeof(int), 1, 1000),
            new Field("Options", "WaterCollectorStorageSize", "Water collector slots", typeof(int), 1, 1000),
            new Field("Options", "GoldenChestStorageSize", "Golden chest slots", typeof(int), 1, 1000),
            new Field("Options", "Backpack1Adds", "Backpack T1 bonus slots", typeof(int), 0, 1000),
            new Field("Options", "Backpack2Adds", "Backpack T2 bonus slots", typeof(int), 0, 1000),
            new Field("Options", "Backpack3Adds", "Backpack T3 bonus slots", typeof(int), 0, 1000),
            new Field("Options", "Backpack4Adds", "Backpack T4 bonus slots", typeof(int), 0, 1000),
            new Field("Options", "Backpack5Adds", "Backpack T5 bonus slots", typeof(int), 0, 1000),
            new Field("Options", "Backpack6Adds", "Backpack T6 bonus slots", typeof(int), 0, 1000),
            new Field("Options", "Backpack7Adds", "Backpack T7 bonus slots", typeof(int), 0, 1000));
        private static readonly Schema Corridors = new Schema("Tjatja.theplanetcraftermods.CorridorsExtended", "1.0.2", "C1", "Corridors Extended",
            "09fc0f440f6105467343ffb76df823ade8d3ecff72ab461e284f7376cd697fab",
            new Field("General", "Enabled", "Enabled", typeof(bool)));
        private static readonly Schema AutoMine = new Schema("aedenthorn.AutoMine", "0.8.6", "M1", "AutoMine",
            "42c6929bb0c946acf971c4f8f55621c508a516987ee8867db49e0f645ce669c4",
            new Field("General", "Enabled", "Enabled", typeof(bool)),
            new Field("Options", "IntervalCheck", "Periodic mining", typeof(bool)),
            new Field("Options", "CheckInterval", "Mining interval in seconds", typeof(float), 0.1, 3600),
            new Field("Options", "IncludeGrabbables", "Include loose resources", typeof(bool)),
            new Field("Options", "MaxRange", "Mining range in meters", typeof(float), 0.1, 10000));
        private static readonly Schema[] Reviewed =
        {
            Rover, Stacking207, Stacking208, CraftFromContainers, Equipment, Storage, Corridors, AutoMine,
            new Schema("rodikh.planetcrafter.autocrafterlimits", "1.1.0", "A1", "AutoCrafter Limits", AutoCrafterHashes, AutoCrafterFields),
            new Schema("rodikh.planetcrafter.autocrafterlimits", "1.1.1", "A1", "AutoCrafter Limits", AutoCrafterHashes, AutoCrafterFields)
        };

        internal static Schema Find(string id, string version)
        {
            foreach (var schema in Reviewed)
                if (id == schema.Id && version == schema.Version)
                    return schema;
            return null;
        }

        internal static bool RequiresAttestation(string id, string version, string binaryHash)
        {
            var schema = Find(id, version);
            return (schema == Stacking208 || schema == CraftFromContainers) && schema.AcceptsBinary(binaryHash);
        }

        // A refusal does not include a version for settings issues. The tag
        // identifies the field layout, and review checks the loaded version.
        internal static bool ValidSuggestion(string id, string vector)
        {
            foreach (var schema in Reviewed)
                if (id == schema.Id && Decode(schema, vector) != null)
                    return true;
            return false;
        }

        internal static string Encode(Schema schema, object[] values)
        {
            if (schema == null || values == null || schema.Fields.Length != values.Length) return null;
            var parts = new string[values.Length];
            for (int i = 0; i < parts.Length; i++)
            {
                parts[i] = schema.Fields[i].Format(values[i]);
                if (parts[i] == null) return null;
            }
            string vector = schema.Tag + ":" + string.Join(",", parts);
            return vector.Length <= MaxVectorLength ? vector : null;
        }

        internal static object[] Decode(Schema schema, string vector)
        {
            if (schema == null || string.IsNullOrEmpty(vector) || vector.Length > MaxVectorLength ||
                !vector.StartsWith(schema.Tag + ":", StringComparison.Ordinal))
                return null;
            var parts = vector.Substring(schema.Tag.Length + 1).Split(',');
            if (parts.Length != schema.Fields.Length) return null;
            var values = new object[parts.Length];
            for (int i = 0; i < parts.Length; i++)
            {
                values[i] = schema.Fields[i].Parse(parts[i]);
                if (values[i] == null) return null;
            }
            return values;
        }
    }
}
