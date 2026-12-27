using System.Collections.Generic;
using System.Reflection;
using System.Reflection.Emit;
using HarmonyLib;
using UnityEngine.InputSystem;
using UnityEngine.InputSystem.Controls;

namespace PlanetCrafterPlayerSync
{
    internal static class DescentGuard
    {
        private static readonly MethodInfo CKey = typeof(Keyboard).GetProperty("cKey")?.GetGetMethod();
        private static readonly MethodInfo CtrlKey = typeof(Keyboard).GetProperty("leftCtrlKey")?.GetGetMethod();
        private static readonly MethodInfo IsPressed = typeof(ButtonControl).GetProperty("isPressed")?.GetGetMethod();

        internal static bool Rewrite(List<CodeInstruction> code, MethodInfo filter)
        {
            if (CKey == null || CtrlKey == null || IsPressed == null || filter == null)
                return false;
            int c = -1, ctrl = -1;
            for (int i = 0; i < code.Count; i++)
            {
                if (code[i].Calls(CKey))
                {
                    if (c >= 0) return false;
                    c = i;
                }
                if (code[i].Calls(CtrlKey))
                {
                    if (ctrl >= 0) return false;
                    ctrl = i;
                }
            }
            if (ctrl < 0 || c != ctrl + 4 || c + 2 >= code.Count ||
                !code[ctrl + 1].Calls(IsPressed) || !code[c + 1].Calls(IsPressed) ||
                (code[ctrl + 2].opcode != OpCodes.Brtrue && code[ctrl + 2].opcode != OpCodes.Brtrue_S) ||
                (code[c + 2].opcode != OpCodes.Br && code[c + 2].opcode != OpCodes.Br_S))
                return false;
            // Keep the preceding LeftCtrl short-circuit and the remainder of the
            // movement prefix. Only the boolean read from the fallback C key changes.
            code.Insert(c + 2, new CodeInstruction(OpCodes.Call, filter));
            return true;
        }
    }
}
