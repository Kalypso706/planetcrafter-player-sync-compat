using System;
using System.Collections.Generic;
using System.Linq;

namespace PlanetCrafterPlayerSync
{
    [Flags]
    internal enum BindingContext
    {
        World = 1, Building = 2, Driving = 4, Inventory = 8, OtherMenu = 16,
        Gameplay = World | Building | Driving,
        All = Gameplay | Inventory | OtherMenu
    }

    internal enum BindingFormat
    {
        Auto, Key, MainKeyFirst, StackMouse, Gamepad
    }

    internal sealed class BindingChord
    {
        internal string Device = "", Primary = "", Display = "";
        internal int RequiredSides, RequiredGroups;
        internal bool Exact, Unbound, Invalid;

        internal bool MatchesModifiers(int held)
        {
            return (held & RequiredSides) == RequiredSides &&
                BindingPolicy.Groups.All(group => (RequiredGroups & group) == 0 || (held & group) != 0) &&
                (!Exact || (held & ~(RequiredSides | RequiredGroups)) == 0);
        }
    }

    internal sealed class BindingRow
    {
        internal string Id, Guid, Mod, Section, Action, Option, Context, Rebind, Raw;
        internal string Status, Reason, InactiveReason;
        internal BindingChord Input;
        internal BindingContext Areas;
        internal bool Editable, Enabled, Verified, Conditional, RuntimeObserved, BuildingConflict;
        internal string Device => Input.Device;
        internal string Chord => Input.Display;
    }

    internal static class BindingPolicy
    {
        internal const string RoverVersions = "1.1.0|1.2.0";
        internal static bool MatchesVersion(string supported, string loaded) =>
            supported == loaded || (supported.Contains("|") && supported.Split('|').Contains(loaded));

        internal const string StackGuid = "com.frozenshtoldts.inventorystacking";
        internal const string BeaconGuid = "com.meatsack.planetcrafter.deathbeacon";
        internal const string StoreGuid = "aedenthorn.QuickStore";
        internal const string StashGuid = "magicdasao.quickstashnearby";
        internal const string ArchitectGuid = "davemuziek.planetcrafter.architect";
        internal const string ArchitectActivate = "SD_Activate";
        internal const string FreehandGuid = "davemuziek.theplanetcraftermods.freehandplacement";
        internal const string FreehandHold = "HoldKey";
        internal const string ArchitectRebind = "Pause > ARCHITECT Settings > Structured Deployment > Activate";
        internal const string PlacementCompatibilityWarning = "ARCHITECT flags Freehand Placement as incompatible. " +
            "Freehand can override grid snapping even on separate keys. To avoid this, disable Freehand Placement in Mod Manager before launch.";
        private const string PlacementAdvice = "ARCHITECT toggles Structured Deployment and Freehand Placement disables grid snapping on this input. " +
            "Rebind in " + ArchitectRebind + ".";
        internal static bool IsBuildingProvider(string guid) =>
            string.Equals(guid, ArchitectGuid, StringComparison.OrdinalIgnoreCase) ||
            string.Equals(guid, FreehandGuid, StringComparison.OrdinalIgnoreCase);

        internal static bool ReviewedBuildingSource(string guid, string version, string sha256) =>
            (guid == ArchitectGuid && version == "1.6.2" &&
                sha256 == "6c4db6b9c96af981871b3f7360f69808a9cbd6ee562f3e9646ab071d2cbe8d59") ||
            (guid == FreehandGuid && version == "1.0.1" &&
                sha256 == "70abfefa9a9c7cd601a248262a3145719e52b13529f0e04e47a72807729bf845");

        // The compatibility warning follows the verified loaded providers.
        // Unity component activity and individual shortcuts can change separately.
        internal struct BuildingPairEvidence
        {
            private int architectCount, freehandCount;
            private bool architectLoaded, freehandLoaded, architectReviewed, freehandReviewed;

            internal bool Confirmed => architectCount == 1 && freehandCount == 1 &&
                architectLoaded && freehandLoaded && architectReviewed && freehandReviewed;
            internal bool Unresolved => architectLoaded && freehandLoaded && !Confirmed;

            internal void Add(string guid, bool loaded, bool reviewed)
            {
                if (string.Equals(guid, ArchitectGuid, StringComparison.OrdinalIgnoreCase))
                {
                    architectCount++;
                    architectLoaded |= loaded;
                    architectReviewed |= reviewed;
                }
                else if (string.Equals(guid, FreehandGuid, StringComparison.OrdinalIgnoreCase))
                {
                    freehandCount++;
                    freehandLoaded |= loaded;
                    freehandReviewed |= reviewed;
                }
            }
        }

        internal struct FreehandInputEvidence
        {
            internal bool? ComponentEnabled, ActionEnabled, HandlerRegistered;
            internal bool ShortcutActive => ActionEnabled == true && HandlerRegistered == true;

            internal string InactiveReason => ActionEnabled switch
            {
                false => "Freehand Placement's input action is currently disabled.",
                null => "Could not verify whether Freehand Placement's input action is enabled.",
                _ => HandlerRegistered switch
                {
                    false => "The reviewed Freehand Placement hook is currently unregistered.",
                    null => "Could not verify Freehand Placement's input hook.",
                    _ => null
                }
            };
        }

        internal static readonly int[] Groups = { 3, 12, 48, 192 };
        private static readonly string[] Sides =
            { "LeftCtrl", "RightCtrl", "LeftShift", "RightShift", "LeftAlt", "RightAlt", "LeftMeta", "RightMeta" };
        private static readonly string[] GenericModifiers = { "Ctrl", "Shift", "Alt", "Meta" };
        private static readonly string[] NamedKeys =
        {
            "Backspace", "Tab", "Enter", "Pause", "Escape", "Space", "Delete", "Insert", "Home", "End",
            "PageUp", "PageDown", "LeftArrow", "RightArrow", "UpArrow", "DownArrow", "PrintScreen",
            "CapsLock", "ScrollLock", "NumLock", "ContextMenu", "LeftBracket", "RightBracket", "Backquote",
            "Quote", "Semicolon", "Comma", "Period", "Slash", "Backslash", "Minus", "Equals", "AltGr",
            "NumpadEnter", "NumpadDivide", "NumpadMultiply", "NumpadPlus", "NumpadMinus", "NumpadPeriod",
            "NumpadEquals", "OEM1", "OEM2", "OEM3", "OEM4", "OEM5", "MediaPlayPause", "MediaRewind", "MediaForward"
        };
        private static readonly Dictionary<string, string> KeyAliases = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase)
        {
            ["Return"] = "Enter", ["KeypadEnter"] = "NumpadEnter", ["KeypadDivide"] = "NumpadDivide",
            ["KeypadMultiply"] = "NumpadMultiply", ["KeypadPlus"] = "NumpadPlus", ["KeypadMinus"] = "NumpadMinus",
            ["KeypadPeriod"] = "NumpadPeriod", ["KeypadEquals"] = "NumpadEquals",
            ["LeftControl"] = "LeftCtrl", ["RightControl"] = "RightCtrl", ["Control"] = "Ctrl",
            ["LeftCommand"] = "LeftMeta", ["RightCommand"] = "RightMeta", ["LeftWindows"] = "LeftMeta",
            ["RightWindows"] = "RightMeta", ["LeftApple"] = "LeftMeta", ["RightApple"] = "RightMeta",
            ["Command"] = "Meta", ["Windows"] = "Meta", ["Esc"] = "Escape", ["Print"] = "PrintScreen",
            ["["] = "LeftBracket", ["]"] = "RightBracket", ["`"] = "Backquote", ["-"] = "Minus", ["="] = "Equals"
        };
        private static readonly Dictionary<string, string> PadButtons = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase)
        {
            ["RB"] = "RB", ["rightShoulder"] = "RB", ["LB"] = "LB", ["leftShoulder"] = "LB",
            ["RT"] = "RT", ["rightTrigger"] = "RT", ["LT"] = "LT", ["leftTrigger"] = "LT",
            ["RS"] = "RS", ["rightStickPress"] = "RS", ["LS"] = "LS", ["leftStickPress"] = "LS",
            ["A"] = "A", ["buttonSouth"] = "A", ["B"] = "B", ["buttonEast"] = "B",
            ["X"] = "X", ["buttonWest"] = "X", ["Y"] = "Y", ["buttonNorth"] = "Y",
            ["DpadUp"] = "D-pad Up", ["dpad/up"] = "D-pad Up", ["DpadDown"] = "D-pad Down", ["dpad/down"] = "D-pad Down",
            ["DpadLeft"] = "D-pad Left", ["dpad/left"] = "D-pad Left", ["DpadRight"] = "D-pad Right", ["dpad/right"] = "D-pad Right",
            ["start"] = "Start", ["select"] = "Select"
        };
        private static readonly Dictionary<string, string> MouseButtons = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase)
        {
            ["Middle"] = "Middle-click", ["middleButton"] = "Middle-click", ["Mouse2"] = "Middle-click",
            ["Left"] = "Left-click", ["leftButton"] = "Left-click", ["Mouse0"] = "Left-click",
            ["Right"] = "Right-click", ["rightButton"] = "Right-click", ["Mouse1"] = "Right-click",
            ["forwardButton"] = "Mouse forward", ["Mouse4"] = "Mouse forward",
            ["backButton"] = "Mouse back", ["Mouse3"] = "Mouse back",
            ["scroll/up"] = "Wheel up", ["scroll/down"] = "Wheel down"
        };

        internal static bool NamedBinding(string option, string section)
        {
            return option.EndsWith("Key", StringComparison.OrdinalIgnoreCase) ||
                option.EndsWith("Hotkey", StringComparison.OrdinalIgnoreCase) ||
                option.EndsWith("Binding", StringComparison.OrdinalIgnoreCase) ||
                option.EndsWith("Button", StringComparison.OrdinalIgnoreCase) ||
                section.Equals("Keybindings", StringComparison.OrdinalIgnoreCase);
        }

        internal static BindingChord Parse(string raw, BindingFormat format, bool exact)
        {
            string value = (raw ?? "").Trim();
            if (value.Length == 0 || Is(value, "None") || Is(value, "Disabled") || Is(value, "Not set"))
                return new BindingChord { Unbound = true, Display = "Unbound" };
            if (value.StartsWith("<Gamepad>/", StringComparison.OrdinalIgnoreCase))
                return Button("Gamepad", value.Substring(10), PadButtons, raw);
            if (value.StartsWith("<Mouse>/", StringComparison.OrdinalIgnoreCase))
                return Button("Mouse", value.Substring(8), MouseButtons, raw);
            if (format == BindingFormat.Gamepad)
                return Button("Gamepad", value, PadButtons, raw);
            if (format == BindingFormat.StackMouse)
            {
                int index = Array.FindIndex(GenericModifiers, modifier => Is(modifier, value));
                if (index >= 0 && index < 3)
                {
                    var click = Button("Mouse", "Left", MouseButtons, raw);
                    click.RequiredGroups = Groups[index];
                    click.Display = GenericModifiers[index] + " + " + click.Primary;
                    return click;
                }
                return Button("Mouse", value, MouseButtons, raw);
            }
            if (value.StartsWith("<Keyboard>/", StringComparison.OrdinalIgnoreCase))
                value = value.Substring(11);
            else if (value.StartsWith("<", StringComparison.Ordinal))
                return Invalid(raw);
            if (MouseButtons.TryGetValue(value, out string mouse) && value.StartsWith("Mouse", StringComparison.OrdinalIgnoreCase))
                return new BindingChord { Device = "Mouse", Primary = mouse, Display = mouse };

            string[] parts = value.Split('+').Select(part => part.Trim()).ToArray();
            if (format == BindingFormat.Key && parts.Length != 1)
                return Invalid(raw);
            int main = format == BindingFormat.MainKeyFirst ? 0 : parts.Length - 1;
            string primary = KeyName(parts[main]);
            if (primary == null || GenericModifiers.Contains(primary))
                return Invalid(raw);
            var result = new BindingChord { Device = "Keyboard", Primary = primary, Exact = exact };
            for (int i = 0; i < parts.Length; i++)
            {
                if (i == main) continue;
                string modifier = KeyName(parts[i]);
                int side = Array.IndexOf(Sides, modifier);
                int group = Array.IndexOf(GenericModifiers, modifier);
                if (side >= 0 && modifier != primary) result.RequiredSides |= 1 << side;
                else if (group >= 0) result.RequiredGroups |= Groups[group];
                else return Invalid(raw);
            }
            var names = new List<string>();
            for (int i = 0; i < Groups.Length; i++)
            {
                if ((result.RequiredGroups & Groups[i]) != 0 && (result.RequiredSides & Groups[i]) == 0)
                    names.Add(GenericModifiers[i]);
                for (int side = i * 2; side < i * 2 + 2; side++)
                    if ((result.RequiredSides & (1 << side)) != 0) names.Add(Sides[side]);
            }
            names.Add(primary);
            result.Display = string.Join(" + ", names);
            return result;
        }

        private static BindingChord Button(string device, string value, Dictionary<string, string> names, string raw)
        {
            return names.TryGetValue(value, out string name)
                ? new BindingChord { Device = device, Primary = name, Display = name }
                : Invalid(raw, device);
        }

        private static BindingChord Invalid(string raw, string device = "Unknown") =>
            new BindingChord { Device = device, Display = "Unrecognized input", Invalid = true };

        internal static string Limit(string value, int max)
        {
            if (string.IsNullOrEmpty(value)) return "";
            return new string(value.Where(c => !char.IsControl(c)).Take(max).ToArray()).Trim();
        }

        private static bool Is(string first, string second) =>
            string.Equals(first, second, StringComparison.OrdinalIgnoreCase);

        private static string KeyName(string value)
        {
            if (KeyAliases.TryGetValue(value, out string alias)) return alias;
            string modifier = Sides.Concat(GenericModifiers).FirstOrDefault(name => Is(value, name));
            if (modifier != null) return modifier;
            if (value.Length == 1 && (value[0] >= '0' && value[0] <= '9' ||
                value[0] >= 'A' && value[0] <= 'Z' || value[0] >= 'a' && value[0] <= 'z'))
                return value.ToUpperInvariant();
            foreach (string prefix in new[] { "Digit", "Alpha", "Numpad", "Keypad" })
            {
                if (value.Length != prefix.Length + 1 || !value.StartsWith(prefix, StringComparison.OrdinalIgnoreCase) ||
                    value[value.Length - 1] < '0' || value[value.Length - 1] > '9') continue;
                return (prefix == "Numpad" || prefix == "Keypad" ? "Numpad" : "") + value[value.Length - 1];
            }
            if (value.Length >= 2 && value.Length <= 3 && (value[0] == 'f' || value[0] == 'F') &&
                int.TryParse(value.Substring(1), out int function) && function >= 1 && function <= 24)
                return "F" + function;
            return NamedKeys.FirstOrDefault(name => Is(value, name));
        }

        internal static bool CanSharePress(BindingChord first, BindingChord second)
        {
            if (first.Invalid || second.Invalid || first.Unbound || second.Unbound ||
                first.Device != second.Device || first.Primary != second.Primary) return false;
            // Each bit represents one side of Ctrl, Shift, Alt or Meta.
            for (int mask = 0; mask < 256; mask++)
                if (first.MatchesModifiers(mask) && second.MatchesModifiers(mask)) return true;
            return false;
        }

        internal static void Resolve(BindingRow[] rows, bool stashGuard, bool chordGuard, bool descentGuard = false)
        {
            foreach (BindingRow row in rows)
            {
                row.Status = row.Reason = null;
                row.BuildingConflict = false;
                if (!row.Enabled && row.InactiveReason != null) Set(row, "advisory", row.InactiveReason);
                else if (!row.Enabled) Set(row, "disabled", "Disabled in the mod or feature settings.");
                else if (row.Input.Unbound) Set(row, "unbound", "The setting has no active key or button.");
                else if (row.Input.Invalid) Set(row, "advisory", "This binding format needs manual review.");
                else if (!row.Verified) Set(row, "advisory", "The context for this installed handler has not been verified.");
                else Set(row, "unique", "No overlap found among the loaded mod bindings shown here.");
            }
            for (int i = 0; i < rows.Length; i++)
            {
                BindingRow left = rows[i];
                if ((!left.Enabled && !left.RuntimeObserved) || left.Input.Invalid || left.Input.Unbound) continue;
                for (int j = i + 1; j < rows.Length; j++)
                {
                    BindingRow right = rows[j];
                    if (left.Enabled && right.Enabled)
                    {
                        if (CanSharePress(left.Input, right.Input))
                            ResolvePair(left, right, stashGuard, chordGuard, descentGuard);
                    }
                    else if (IsObservedPlacementPair(left, right) && CanSharePress(left.Input, right.Input))
                    {
                        MarkPair(left, right, "advisory",
                            "shares this shortcut when both placement actions are active");
                    }
                }
            }
            foreach (BindingRow row in rows)
            {
                if (!row.BuildingConflict) continue;
                if (Rank(row.Status) < Rank("advisory"))
                {
                    row.Status = "advisory";
                    row.Reason = PlacementAdvice;
                }
                else
                    row.Reason = Limit(PlacementAdvice + " " + row.Reason, 500);
            }
        }

        private static void ResolvePair(BindingRow left, BindingRow right, bool stashGuard, bool chordGuard, bool descentGuard)
        {
            if (!left.Verified || !right.Verified)
            {
                MarkPair(left, right, "advisory", "shares a press with a handler whose context needs review");
                return;
            }
            if ((left.Areas & right.Areas) == 0)
            {
                MarkPair(left, right, "shared", "uses the same input in a separate context");
                return;
            }
            if (IsObservedPlacementPair(left, right))
            {
                left.BuildingConflict = right.BuildingConflict = true;
                return;
            }
            if (stashGuard && (IsEntry(left, StoreGuid, "StoreItemsKey") && IsEntry(right, StashGuid, "StoreItemsKey") ||
                IsEntry(right, StoreGuid, "StoreItemsKey") && IsEntry(left, StashGuid, "StoreItemsKey")))
            {
                Set(IsEntry(left, StoreGuid, "StoreItemsKey") ? left : right, "protected",
                    "The live stash guard gives this shared press to Quick Stash Nearby.");
                Set(IsEntry(left, StashGuid, "StoreItemsKey") ? left : right, "protected",
                    "Quick Stash Nearby receives the shared press through the live stash guard.");
                return;
            }
            if (chordGuard && (IsEntry(left, StackGuid, "QuickTransferKeyboardKey") && IsEntry(right, BeaconGuid, "DismissKey") ||
                IsEntry(right, StackGuid, "QuickTransferKeyboardKey") && IsEntry(left, BeaconGuid, "DismissKey")))
            {
                MarkPair(left, right, "protected", "is covered by the live guard that gives the more specific shortcut priority");
                return;
            }
            if (descentGuard && (IsEntry(left, StackGuid, "NoclipDescendC") && IsEntry(right, "aedenthorn.AutoMine", "ManualCheckKey") ||
                IsEntry(right, StackGuid, "NoclipDescendC") && IsEntry(left, "aedenthorn.AutoMine", "ManualCheckKey")))
            {
                const string reason = "When noclip is enabled, the guard gives C to Auto Mine and leaves Left Ctrl for descent.";
                Set(left, "protected", reason);
                Set(right, "protected", reason);
                return;
            }
            if (left.Conditional || right.Conditional)
            {
                MarkPair(left, right, "advisory", "can overlap when the conditional action is active");
                return;
            }
            MarkPair(left, right, "conflict", "can respond to the same press in an overlapping context");
        }

        private static bool IsEntry(BindingRow row, string guid, string option) => row.Guid == guid && row.Option == option;

        private static bool IsObservedPlacementPair(BindingRow left, BindingRow right) =>
            left.Verified && right.Verified && left.RuntimeObserved && right.RuntimeObserved &&
            (IsEntry(left, ArchitectGuid, ArchitectActivate) && IsEntry(right, FreehandGuid, FreehandHold) ||
             IsEntry(right, ArchitectGuid, ArchitectActivate) && IsEntry(left, FreehandGuid, FreehandHold));

        private static void MarkPair(BindingRow left, BindingRow right, string status, string explanation)
        {
            Set(left, status, right.Mod + " / " + right.Action + " " + explanation + ".");
            Set(right, status, left.Mod + " / " + left.Action + " " + explanation + ".");
        }

        private static void Set(BindingRow row, string status, string reason)
        {
            if (Rank(status) < Rank(row.Status)) return;
            if (row.Status == status && row.Reason != reason)
                row.Reason = Limit(row.Reason + " " + reason, 500);
            else
                row.Reason = reason;
            row.Status = status;
        }

        private static int Rank(string status)
        {
            switch (status)
            {
                case "unique": return 1;
                case "shared": return 2;
                case "protected": return 3;
                case "advisory": return 4;
                case "conflict": return 5;
                case "disabled":
                case "unbound": return 6;
                default: return 0;
            }
        }
    }
}
