using System;
using System.Collections;
using System.Collections.Generic;
using System.Linq;
using System.Reflection;
using System.Reflection.Emit;
using System.Threading;
using BepInEx.Configuration;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using UnityEngine;
using UnityEngine.UI;

namespace PlanetCrafterPlayerSync
{
    internal sealed class EmptyInventoryGridGuard : IDisposable
    {
        private const string Owner = "local.planetcrafter.playersync.inventory-empty-grid";
        private const BindingFlags Instance = BindingFlags.Instance | BindingFlags.Public |
            BindingFlags.NonPublic | BindingFlags.DeclaredOnly;
        private static readonly MethodInfo TranspilerMethod =
            AccessTools.DeclaredMethod(typeof(EmptyInventoryGridGuard), nameof(EmptyGridTranspiler));
        private static readonly MethodInfo ShouldSkipMethod =
            AccessTools.DeclaredMethod(typeof(EmptyInventoryGridGuard), nameof(ShouldSkip));
        private static EmptyInventoryGridGuard current;

        private readonly Harmony harmony = new Harmony(Owner);
        private readonly ManualLogSource log;
        private readonly ConfigEntry<bool> enabled;
        private readonly int gameThread = Thread.CurrentThread.ManagedThreadId;
        private MethodInfo target, readTransform, getChild, readRect, readPosition, writePosition, readChildCount;
        private Func<Transform, int> countChildren;
        private long checks, interventions, faults;
        private bool rewritten, disposed;
        private int armed, failed;
        private string lastAudit, faultDetail;

        internal EmptyInventoryGridGuard(ConfigFile config, ManualLogSource log)
        {
            this.log = log;
            enabled = config.Bind("Collision guards", "GuardEmptyInventoryGrid", true,
                "Skip copying an icon position when the native inventory grid has no child to copy.");
            Volatile.Write(ref current, this);
        }

        internal bool Preference => enabled.Value;
        internal (long Checks, long Interventions, long Faults) Metrics =>
            (Interlocked.Read(ref checks), Interlocked.Read(ref interventions), Interlocked.Read(ref faults));

        internal string Reconcile(bool allow)
        {
            Volatile.Write(ref armed, 0);
            if (Thread.CurrentThread.ManagedThreadId != gameThread)
            {
                Fault("The guard was reconciled outside the game thread.");
                return "hook-failed";
            }
            Audit(Volatile.Read(ref faultDetail));
            if (!allow || !Preference || disposed) return Withdraw();
            if (Volatile.Read(ref failed) != 0) return Fail("hook-failed");
            try
            {
                if (target == null && !Probe())
                    return Fail("probe-failed", "The native inventory layout iterator differs.");
                var before = Harmony.GetPatchInfo(target);
                if (!Compatible(before) || !Compatible(Harmony.GetPatchInfo(readChildCount), false))
                    return Fail("hook-failed", "Another hook changes the layout iterator or child count.");
                if (!Registered(before))
                {
                    rewritten = false;
                    harmony.Patch(target, transpiler: new HarmonyMethod(TranspilerMethod));
                }
                var after = Harmony.GetPatchInfo(target);
                if (!rewritten || !Registered(after) || !Compatible(after))
                    return Fail("hook-failed", "The position copy did not match the reviewed layout.");
                Volatile.Write(ref armed, 1);
                lastAudit = null;
                return null;
            }
            catch (Exception error)
            {
                Fault(error.GetType().Name);
                return Fail("hook-failed", Volatile.Read(ref faultDetail));
            }
        }

        private bool Probe()
        {
            var display = typeof(InventoryDisplayer);
            var machine = display.GetNestedType("<UpdateUiAfterAFrame>d__33", BindingFlags.NonPublic);
            var move = machine?.GetMethod("MoveNext", Instance, null, Type.EmptyTypes, null);
            var body = move?.GetMethodBody();
            var code = body?.GetILAsByteArray();
            if (machine == null || body == null || !machine.IsSealed || !typeof(IEnumerator).IsAssignableFrom(machine) ||
                move?.ReturnType != typeof(bool) || body.ExceptionHandlingClauses.Count != 0 ||
                !CollisionPolicy.ReviewedEmptyInventoryGrid(move.Module.ModuleVersionId, code))
                return false;

            var module = move.Module;
            var state = machine.GetField("<>1__state", Instance);
            var owner = machine.GetField("<>4__this", Instance);
            var icons = display.GetField("iconsContainer", Instance);
            var gridType = typeof(Image).Assembly.GetType("UnityEngine.UI.GridLayoutGroup", false);
            if (state?.FieldType != typeof(int) || owner?.FieldType != display || icons?.FieldType != typeof(GameObject) ||
                gridType == null || !typeof(Component).IsAssignableFrom(gridType) ||
                !FieldAt(code, 0x01, OpCodes.Ldfld, state) || !FieldAt(code, 0x08, OpCodes.Ldfld, owner) ||
                !FieldAt(code, 0x34, OpCodes.Stfld, state) ||
                !FieldAt(code, 0x48, OpCodes.Ldfld, icons) || !FieldAt(code, 0x56, OpCodes.Ldfld, icons))
                return false;
            var firstLookup = CallAt(module, code, 0x3a, OpCodes.Call);
            var secondLookup = CallAt(module, code, 0x61, OpCodes.Call);
            var iconRect = CallAt(module, code, 0x5b, OpCodes.Callvirt);
            var transform = CallAt(module, code, 0x66, OpCodes.Callvirt);
            var child = CallAt(module, code, 0x6c, OpCodes.Callvirt);
            var rect = CallAt(module, code, 0x71, OpCodes.Callvirt);
            var position = CallAt(module, code, 0x76, OpCodes.Callvirt);
            var setPosition = CallAt(module, code, 0x7b, OpCodes.Callvirt);
            if (!Signature(firstLookup, typeof(Component), "GetComponentInChildren", gridType) ||
                !Signature(secondLookup, typeof(Component), "GetComponentInChildren", gridType) ||
                !Signature(iconRect, typeof(GameObject), "GetComponent", typeof(RectTransform)) ||
                !Signature(transform, typeof(Component), "get_transform", typeof(Transform)) ||
                !Signature(child, typeof(Transform), "GetChild", typeof(Transform), typeof(int)) ||
                !Signature(rect, typeof(Component), "GetComponent", typeof(RectTransform)) ||
                !Signature(position, typeof(Transform), "get_position", typeof(Vector3)) ||
                !Signature(setPosition, typeof(Transform), "set_position", typeof(void), typeof(Vector3)))
                return false;

            var count = typeof(Transform).GetMethod("get_childCount", Instance, null, Type.EmptyTypes, null);
            if (!Signature(count, typeof(Transform), "get_childCount", typeof(int))) return false;
            countChildren = (Func<Transform, int>)count.CreateDelegate(typeof(Func<Transform, int>));
            readChildCount = count;
            readTransform = transform;
            getChild = child;
            readRect = rect;
            readPosition = position;
            writePosition = setPosition;
            target = move;
            return true;
        }

        private static bool Signature(MethodInfo method, Type type, string name, Type result, params Type[] arguments)
        {
            if (method == null || method.IsStatic || method.DeclaringType != type || method.Name != name ||
                method.ReturnType != result)
                return false;
            var parameters = method.GetParameters();
            if (parameters.Length != arguments.Length) return false;
            for (int i = 0; i < parameters.Length; i++)
                if (parameters[i].ParameterType != arguments[i]) return false;
            return true;
        }

        private static bool FieldAt(byte[] code, int at, OpCode op, FieldInfo field) =>
            code[at] == op.Value && BitConverter.ToInt32(code, at + 1) == field.MetadataToken;

        private static MethodInfo CallAt(Module module, byte[] code, int at, OpCode op) =>
            code[at] == op.Value ? module.ResolveMethod(BitConverter.ToInt32(code, at + 1)) as MethodInfo : null;

        private static bool SameCall(CodeInstruction instruction, MethodInfo method) =>
            instruction.opcode == OpCodes.Callvirt && instruction.operand is MethodInfo actual &&
            actual.Module.ModuleVersionId == method.Module.ModuleVersionId &&
            actual.MetadataToken == method.MetadataToken && actual.ReturnType == method.ReturnType;

        private static IEnumerable<CodeInstruction> EmptyGridTranspiler(IEnumerable<CodeInstruction> instructions,
            ILGenerator generator, MethodBase original)
        {
            var code = instructions.ToList();
            var guard = Volatile.Read(ref current);
            if (guard == null || original != guard.target) return code;
            guard.rewritten = false;
            int at = code.Count - 8;
            if (at < 0 || !SameCall(code[at], guard.readTransform) || code[at + 1].opcode != OpCodes.Ldc_I4_0 ||
                !SameCall(code[at + 2], guard.getChild) || !SameCall(code[at + 3], guard.readRect) ||
                !SameCall(code[at + 4], guard.readPosition) || !SameCall(code[at + 5], guard.writePosition) ||
                code[at + 6].opcode != OpCodes.Ldc_I4_0 || code[at + 7].opcode != OpCodes.Ret ||
                code.Any(instruction => instruction.blocks.Count != 0))
                return code;
            for (int i = 1; i <= 5; i++)
                if (code[at + i].labels.Count != 0) return code;

            // Stack after the original lookups: icons RectTransform, grid Transform.
            // A zero-child grid takes the same natural return as a missing grid.
            // Otherwise reload the grid and run each original positioning opcode.
            var grid = generator.DeclareLocal(typeof(Transform));
            var copy = generator.DefineLabel();
            var finish = generator.DefineLabel();
            code[at + 6].labels.Add(finish);
            var reload = new CodeInstruction(OpCodes.Ldloc, grid);
            reload.labels.Add(copy);
            code.InsertRange(at + 1, new[]
            {
                new CodeInstruction(OpCodes.Stloc, grid),
                new CodeInstruction(OpCodes.Dup),
                new CodeInstruction(OpCodes.Ldloc, grid),
                new CodeInstruction(OpCodes.Call, ShouldSkipMethod),
                new CodeInstruction(OpCodes.Brfalse_S, copy),
                new CodeInstruction(OpCodes.Pop),
                new CodeInstruction(OpCodes.Br_S, finish),
                reload
            });
            guard.rewritten = true;
            return code;
        }

        private static bool ShouldSkip(RectTransform icons, Transform grid)
        {
            var guard = Volatile.Read(ref current);
            if (guard == null || Volatile.Read(ref guard.armed) == 0) return false;
            if (Thread.CurrentThread.ManagedThreadId != guard.gameThread)
            {
                guard.Fault("The layout iterator resumed outside the game thread.");
                return false;
            }
            try
            {
                if (!guard.Preference || !icons || !grid) return false;
                Interlocked.Increment(ref guard.checks);
                if (!CollisionPolicy.SkipEmptyInventoryPosition(true, true, guard.countChildren(grid))) return false;
                var patches = Harmony.GetPatchInfo(guard.target);
                if (!Registered(patches) || !Compatible(patches) ||
                    !Compatible(Harmony.GetPatchInfo(guard.readChildCount), false))
                {
                    guard.Fault("A layout hook changed before the position copy could be skipped.");
                    return false;
                }
                Interlocked.Increment(ref guard.interventions);
                return true;
            }
            catch (Exception error)
            {
                guard.Fault(error.GetBaseException().GetType().Name);
                return false;
            }
        }

        private static bool Registered(Patches patches) => patches != null && patches.Transpilers.Count == 1 &&
            patches.Transpilers[0].owner == Owner && patches.Transpilers[0].PatchMethod == TranspilerMethod;

        private static bool Compatible(Patches patches, bool allowThisGuard = true) => patches == null ||
            patches.Prefixes.Count == 0 && patches.Postfixes.Count == 0 && patches.Finalizers.Count == 0 &&
            patches.ILManipulators.Count == 0 &&
            (patches.Transpilers.Count == 0 || (allowThisGuard && Registered(patches)));

        private string Fail(string reason, string detail = null)
        {
            Audit(detail);
            return Withdraw() ?? reason;
        }

        private string Withdraw()
        {
            Volatile.Write(ref armed, 0);
            if (target == null) return null;
            try
            {
                if (OwnTranspilerPresent()) harmony.Unpatch(target, TranspilerMethod);
                if (!OwnTranspilerPresent()) return null;
                Audit("The layout transpiler could not be removed.");
            }
            catch (Exception error)
            {
                Audit(error.GetType().Name);
            }
            return "hook-failed";
        }

        private bool OwnTranspilerPresent()
        {
            var patches = Harmony.GetPatchInfo(target);
            if (patches == null) return false;
            foreach (var patch in patches.Transpilers)
                if (patch.owner == Owner && patch.PatchMethod == TranspilerMethod) return true;
            return false;
        }

        private void Fault(string detail)
        {
            Volatile.Write(ref armed, 0);
            Volatile.Write(ref faultDetail, detail);
            if (Interlocked.Exchange(ref failed, 1) == 0) Interlocked.Increment(ref faults);
        }

        private void Audit(string detail)
        {
            if (detail == null || detail == lastAudit) return;
            lastAudit = detail;
            log.LogWarning("Empty inventory grid guard inactive. " + detail);
        }

        public void Dispose()
        {
            disposed = true;
            Reconcile(false);
            Interlocked.CompareExchange(ref current, null, this);
        }
    }
}
