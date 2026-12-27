using System;
using System.Collections.Generic;
using System.Linq;
using System.Reflection;
using System.Reflection.Emit;
using BepInEx.Configuration;
using HarmonyLib;
using UnityEngine;
using UnityEngine.InputSystem;
using UnityEngine.InputSystem.Controls;

namespace PlanetCrafterPlayerSync
{
    internal static class ShortcutGuard
    {
        private static readonly MethodInfo KeyLookup = AccessTools.DeclaredMethod(typeof(Keyboard), "get_Item", new[] { typeof(Key) });
        private static readonly MethodInfo Pressed = typeof(ButtonControl).GetProperty("wasPressedThisFrame")?.GetGetMethod();
        private static readonly MethodInfo IsDown = AccessTools.DeclaredMethod(typeof(KeyboardShortcut), nameof(KeyboardShortcut.IsDown));

        internal static bool Match(string plain, KeyboardShortcut chord)
        {
            if (!Enum.TryParse(plain, true, out Key key) || key == Key.None || !MapMainKey(chord.MainKey, out Key main) || key != main)
                return false;
            bool hasModifier = false;
            foreach (var modifier in chord.Modifiers)
            {
                switch (modifier)
                {
                    case KeyCode.LeftShift:
                    case KeyCode.RightShift:
                    case KeyCode.LeftControl:
                    case KeyCode.RightControl:
                    case KeyCode.LeftAlt:
                    case KeyCode.RightAlt:
                        hasModifier = true;
                        break;
                    default:
                        return false;
                }
            }
            return hasModifier;
        }

        private static bool MapMainKey(KeyCode legacy, out Key main)
        {
            main = Key.None;
            if (legacy >= KeyCode.Alpha0 && legacy <= KeyCode.Alpha9)
                return Enum.TryParse("Digit" + (legacy - KeyCode.Alpha0), out main);
            if ((legacy >= KeyCode.A && legacy <= KeyCode.Z) || (legacy >= KeyCode.F1 && legacy <= KeyCode.F15))
                return Enum.TryParse(legacy.ToString(), out main);
            return false;
        }

        internal static bool ValidWinner(MethodInfo update, FieldInfo dismissKey)
        {
            if (update == null || update.IsStatic || update.GetMethodBody()?.GetILAsByteArray().Length != 83 ||
                dismissKey?.FieldType != typeof(ConfigEntry<KeyboardShortcut>) || IsDown == null)
                return false;
            var code = PatchProcessor.GetOriginalInstructions(update);
            return code.Count(i => i.opcode == OpCodes.Ldsfld && Equals(i.operand, dismissKey)) == 1 &&
                code.Count(i => i.Calls(IsDown)) == 1;
        }

        internal static bool Rewrite(List<CodeInstruction> code, FieldInfo binding, MethodInfo filter)
        {
            if (KeyLookup == null || Pressed == null || filter == null || binding == null)
                return false;
            int field = -1, lookup = -1, pressed = -1;
            for (int i = 0; i < code.Count; i++)
            {
                var instruction = code[i];
                if (instruction.opcode == OpCodes.Ldsfld && Equals(instruction.operand, binding))
                {
                    if (field >= 0) return false;
                    field = i;
                }
                if (instruction.Calls(KeyLookup))
                {
                    if (lookup >= 0) return false;
                    lookup = i;
                }
                if (instruction.Calls(Pressed))
                {
                    if (pressed >= 0) return false;
                    pressed = i;
                }
            }
            if (field < 0 || lookup <= field || pressed <= lookup || pressed + 1 >= code.Count ||
                code[pressed].opcode != OpCodes.Callvirt ||
                (code[pressed + 1].opcode != OpCodes.Br && code[pressed + 1].opcode != OpCodes.Br_S))
                return false;
            // The input boolean remains on the evaluation stack. Only that keyboard
            // result passes through the filter, before the method checks either controller route.
            code.Insert(pressed + 1, new CodeInstruction(OpCodes.Call, filter));
            return true;
        }
    }
}
