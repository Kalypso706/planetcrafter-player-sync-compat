using System;
using System.Collections;
using System.Reflection;
using System.Reflection.Emit;
using System.Threading;
using BepInEx;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using UnityEngine;
using UnityEngine.UI;

namespace PlanetCrafterPlayerSync
{
    internal sealed class StorageDisplayGuard : IDisposable
    {
        private const string Owner = "local.planetcrafter.playersync.storage-display";
        private const string ProviderId = "aedenthorn.StorageCustomization";
        private const string ProviderType = "StorageCustomization.BepInExPlugin";
        private const BindingFlags Instance = BindingFlags.Public | BindingFlags.NonPublic |
            BindingFlags.Instance | BindingFlags.DeclaredOnly;
        private const BindingFlags Static = BindingFlags.Public | BindingFlags.NonPublic |
            BindingFlags.Static | BindingFlags.DeclaredOnly;
        private static readonly MethodInfo PrefixMethod =
            AccessTools.DeclaredMethod(typeof(StorageDisplayGuard), nameof(MoveNextPrefix));
        private static StorageDisplayGuard current;

        private readonly Harmony harmony = new Harmony(Owner);
        private readonly ManualLogSource log;
        private readonly ConfigEntry<bool> enabled;
        private readonly string gridOwner;
        private readonly MethodInfo gridTranspiler;
        private readonly int mainThread = Thread.CurrentThread.ManagedThreadId;
        private BaseUnityPlugin provider;
        private ConfigEntry<bool> providerEnabled;
        private FieldInfo stateField, displayField, gridField;
        private MethodInfo target, disposeMethod, refreshMethod, providerPostfix;
        private MethodInfo parentMethod, gridTransformMethod, scaleMethod;
        private Func<Transform, Transform> readParent;
        private Func<Transform, float> readScaleX;
        private int armed, failed;
        private long checks, interventions, faults;
        private long lifetime, detached, undefinedScale, unavailableGeometry;
        private int geometryCoverage = -1;
        private bool parentAvailable, scaleAvailable, parentReadFailed, scaleReadFailed;
        private string deferredFault, lastAudit;
        private bool disposed;

        internal StorageDisplayGuard(ConfigFile config, ManualLogSource log, string gridOwner, MethodInfo gridTranspiler)
        {
            this.log = log;
            this.gridOwner = gridOwner;
            this.gridTranspiler = gridTranspiler;
            enabled = config.Bind("Collision guards", "GuardStorageDisplayLifetime", true,
                "End a deferred Storage Customization refresh when its display, grid, or layout geometry is unavailable.");
            Volatile.Write(ref current, this);
        }

        internal bool Preference => enabled.Value;
        internal (long Checks, long Interventions, long Faults) Metrics =>
            (Interlocked.Read(ref checks), Interlocked.Read(ref interventions), Interlocked.Read(ref faults));

        internal (long Lifetime, long Detached, long UndefinedScale, long Unavailable) GeometryMetrics =>
            (Interlocked.Read(ref lifetime), Interlocked.Read(ref detached),
             Interlocked.Read(ref undefinedScale), Interlocked.Read(ref unavailableGeometry));

        internal string Reconcile(bool allow)
        {
            Volatile.Write(ref armed, 0);
            if (Thread.CurrentThread.ManagedThreadId != mainThread)
            {
                RecordFault("The hook was reconciled outside the game thread.");
                return "hook-failed";
            }
            Audit(Volatile.Read(ref deferredFault));
            if (!allow || !Preference || disposed)
                return Withdraw();
            if (Volatile.Read(ref failed) != 0)
                return Fail("hook-failed");
            try
            {
                // The catalog has already matched the verified loaded build digest.
                // The probe binds this hook to the exact loaded module and its members.
                if (!Chainloader.PluginInfos.TryGetValue(ProviderId, out var info) || !info.Instance ||
                    info.Metadata.Version.ToString() != "0.7.2")
                    return Fail("probe-failed", "The reviewed Storage Customization build is unavailable.");
                if (!ReferenceEquals(provider, info.Instance))
                {
                    if (Withdraw() != null)
                        return "hook-failed";
                    if (!Probe(info.Instance))
                        return Fail("probe-failed", "The display iterator or refresh contract differs.");
                }
                if (!ProviderActive())
                    return Fail("condition-inactive");
                if (!ProviderRegistered())
                    return Fail("probe-failed", "The Storage Customization display postfix is unavailable.");
                if (!Compatible(Harmony.GetPatchInfo(target)) || HasPatch(disposeMethod))
                    return Fail("hook-failed", "Another hook changes the display iterator or its cleanup.");

                if (!Registered(Harmony.GetPatchInfo(target)))
                    harmony.Patch(target, prefix: new HarmonyMethod(PrefixMethod));
                var installed = Harmony.GetPatchInfo(target);
                if (!Registered(installed) || !Compatible(installed) || HasPatch(disposeMethod))
                    return Fail("hook-failed", "The registered display hooks differ from the reviewed pair.");
                CheckGeometryCoverage();
                Volatile.Write(ref armed, 1);
                lastAudit = null;
                return null;
            }
            catch (Exception error)
            {
                RecordFault(error.GetType().Name);
                return Fail("hook-failed", Volatile.Read(ref deferredFault));
            }
        }

        private bool Probe(BaseUnityPlugin candidate)
        {
            var actual = candidate.GetType();
            if (actual.FullName != ProviderType || actual.Assembly.GetName().Name != "StorageCustomization" ||
                !candidate.Config.TryGetEntry("General", "Enabled", out ConfigEntry<bool> vendorEnabled))
                return false;
            var option = actual.GetField("modEnabled", Static);
            if (option?.FieldType != typeof(ConfigEntry<bool>) || !ReferenceEquals(option.GetValue(null), vendorEnabled))
                return false;

            var patch = actual.GetNestedType("InventoryDisplayer_TrueRefreshContent_Patch", BindingFlags.NonPublic);
            var machine = patch?.GetNestedType("<WaitAndFixDisplay>d__1", BindingFlags.NonPublic);
            var gridType = typeof(Image).Assembly.GetType("UnityEngine.UI.GridLayoutGroup", false);
            if (machine == null || !machine.IsSealed || !typeof(IEnumerator).IsAssignableFrom(machine) ||
                !typeof(IDisposable).IsAssignableFrom(machine) || gridType == null ||
                !typeof(Component).IsAssignableFrom(gridType))
                return false;
            var state = machine.GetField("<>1__state", Instance);
            var display = machine.GetField("displayer", Instance);
            var grid = machine.GetField("grid", Instance);
            var rect = machine.GetField("<rtg>5__1", Instance);
            var move = machine.GetMethod("MoveNext", Instance, null, Type.EmptyTypes, null);
            var dispose = machine.GetMethod("System.IDisposable.Dispose", Instance, null, Type.EmptyTypes, null);
            var factory = patch.GetMethod("WaitAndFixDisplay", Static, null,
                new[] { typeof(InventoryDisplayer), gridType }, null);
            var postfix = patch.GetMethod("Postfix", Static, null, new[] { typeof(InventoryDisplayer) }, null);
            var refresh = typeof(InventoryDisplayer).GetMethod("TrueRefreshContent", Instance, null, Type.EmptyTypes, null);
            if (state?.FieldType != typeof(int) || display?.FieldType != typeof(InventoryDisplayer) ||
                grid?.FieldType != gridType || rect?.FieldType != typeof(RectTransform) ||
                move?.ReturnType != typeof(bool) || dispose?.ReturnType != typeof(void) ||
                factory?.ReturnType != typeof(IEnumerator) || postfix?.ReturnType != typeof(void) ||
                refresh?.ReturnType != typeof(void))
                return false;
            if (!Implements(machine, typeof(IEnumerator), nameof(IEnumerator.MoveNext), move) ||
                !Implements(machine, typeof(IDisposable), nameof(IDisposable.Dispose), dispose))
                return false;

            byte[] resumeCode = move.GetMethodBody()?.GetILAsByteArray();
            byte[] factoryCode = factory.GetMethodBody()?.GetILAsByteArray();
            byte[] postfixCode = postfix.GetMethodBody()?.GetILAsByteArray();
            var disposeBody = dispose.GetMethodBody();
            if (!CollisionPolicy.ReviewedStorageDisplay(move.Module.ModuleVersionId, resumeCode?.Length ?? 0,
                    factoryCode?.Length ?? 0, postfixCode?.Length ?? 0) || disposeBody == null ||
                disposeBody.ExceptionHandlingClauses.Count != 0 ||
                !CollisionPolicy.ReviewedStorageDispose(disposeBody.GetILAsByteArray(), state.MetadataToken))
                return false;
            if (!Operand(factoryCode, 0x08, OpCodes.Stfld, display.MetadataToken) ||
                !Operand(factoryCode, 0x0f, OpCodes.Stfld, grid.MetadataToken) ||
                !Operand(postfixCode, 0x01, OpCodes.Ldsfld, option.MetadataToken) ||
                !Operand(postfixCode, 0x1b, OpCodes.Call, factory.MetadataToken) ||
                !Operand(resumeCode, 0x01, OpCodes.Ldfld, state.MetadataToken) ||
                resumeCode[0x0d] != OpCodes.Ldc_I4_1.Value || resumeCode[0x2c] != OpCodes.Ldc_I4_1.Value ||
                !Operand(resumeCode, 0x2d, OpCodes.Stfld, state.MetadataToken) ||
                !Operand(resumeCode, 0x36, OpCodes.Stfld, state.MetadataToken) ||
                !Operand(resumeCode, 0x3d, OpCodes.Ldfld, grid.MetadataToken) ||
                !Operand(resumeCode, 0x47, OpCodes.Stfld, rect.MetadataToken) ||
                !Operand(resumeCode, 0x4e, OpCodes.Ldfld, rect.MetadataToken) ||
                !Operand(resumeCode, 0x722, OpCodes.Ldfld, display.MetadataToken) ||
                !ReadsRectTransform(move.Module, resumeCode))
                return false;
            provider = candidate;
            providerEnabled = vendorEnabled;
            stateField = state;
            displayField = display;
            gridField = grid;
            target = move;
            disposeMethod = dispose;
            refreshMethod = refresh;
            providerPostfix = postfix;
            ProbeGeometry(move.Module, resumeCode, machine, grid);
            return true;
        }

        private static bool Implements(Type machine, Type contract, string name, MethodInfo method)
        {
            var map = machine.GetInterfaceMap(contract);
            int index = Array.FindIndex(map.InterfaceMethods, candidate => candidate.Name == name);
            return index >= 0 && map.TargetMethods[index].MetadataToken == method.MetadataToken;
        }

        private static bool Operand(byte[] code, int at, OpCode op, int token) =>
            code[at] == op.Value && BitConverter.ToInt32(code, at + 1) == token;

        private static bool ReadsRectTransform(Module module, byte[] code)
        {
            if (code[0x42] != OpCodes.Callvirt.Value ||
                !(module.ResolveMethod(BitConverter.ToInt32(code, 0x43)) is MethodInfo getter))
                return false;
            return getter.DeclaringType == typeof(Component) && getter.Name == "GetComponent" &&
                getter.ReturnType == typeof(RectTransform) && getter.GetParameters().Length == 0;
        }

        private void ProbeGeometry(Module module, byte[] code, Type machine, FieldInfo grid)
        {
            parentMethod = gridTransformMethod = scaleMethod = null;
            readParent = null;
            readScaleX = null;
            parentReadFailed = scaleReadFailed = false;
            geometryCoverage = -1;
            // Check the scroll creation and removal branches independently of
            // the existing display/rectangle lifetime and disposal contract.
            try
            {
                var transform = GetterAt(module, code, 0x345, typeof(Component), "get_transform", typeof(Transform));
                var parent = GetterAt(module, code, 0x34a, typeof(Transform), "get_parent", typeof(Transform));
                if (Operand(code, 0x340, OpCodes.Ldfld, grid.MetadataToken) &&
                    Operand(code, 0x68f, OpCodes.Ldfld, grid.MetadataToken) &&
                    SameMethod(transform, GetterAt(module, code, 0x694, typeof(Component), "get_transform", typeof(Transform))) &&
                    SameMethod(parent, GetterAt(module, code, 0x699, typeof(Transform), "get_parent", typeof(Transform))) &&
                    GetterAt(module, code, 0x34f, typeof(UnityEngine.Object), "get_name", typeof(string)) != null &&
                    GetterAt(module, code, 0x69e, typeof(UnityEngine.Object), "get_name", typeof(string)) != null)
                {
                    readParent = (Func<Transform, Transform>)parent.CreateDelegate(typeof(Func<Transform, Transform>));
                    parentMethod = parent;
                    gridTransformMethod = transform;
                }
            }
            catch (Exception)
            {
                // Optional geometry verification must keep the established lifetime check available.
                readParent = null;
            }

            try
            {
                var scale = GetterAt(module, code, 0x53, typeof(Transform), "get_lossyScale", typeof(Vector3));
                var x = code[0x58] == OpCodes.Ldfld.Value
                    ? module.ResolveField(BitConverter.ToInt32(code, 0x59)) : null;
                var divisor = machine.GetField("<scale>5__2", Instance);
                if (scale == null || x == null || x.DeclaringType != typeof(Vector3) ||
                    x.Name != "x" || x.FieldType != typeof(float) || x.IsStatic || divisor?.FieldType != typeof(float) ||
                    !Operand(code, 0x5d, OpCodes.Stfld, divisor.MetadataToken) ||
                    !Operand(code, 0x230, OpCodes.Ldfld, divisor.MetadataToken) || code[0x235] != OpCodes.Div.Value)
                    return;

                // Read the same native value and component without boxing every refresh.
                var accessor = new DynamicMethod("ReadStorageGridScaleX", typeof(float),
                    new[] { typeof(Transform) }, typeof(StorageDisplayGuard));
                var il = accessor.GetILGenerator();
                il.Emit(OpCodes.Ldarg_0);
                il.Emit(OpCodes.Callvirt, scale);
                il.Emit(OpCodes.Ldfld, x);
                il.Emit(OpCodes.Ret);
                readScaleX = (Func<Transform, float>)accessor.CreateDelegate(typeof(Func<Transform, float>));
                scaleMethod = scale;
            }
            catch (Exception)
            {
                readScaleX = null;
            }
        }

        private static MethodInfo GetterAt(Module module, byte[] code, int offset, Type type, string name, Type result)
        {
            if (code[offset] != OpCodes.Callvirt.Value ||
                !(module.ResolveMethod(BitConverter.ToInt32(code, offset + 1)) is MethodInfo method))
                return null;
            return method.DeclaringType == type && method.Name == name && method.ReturnType == result &&
                !method.IsStatic && method.GetParameters().Length == 0 ? method : null;
        }

        private static bool SameMethod(MethodInfo first, MethodInfo second) => first != null && second != null &&
            first.Module.ModuleVersionId == second.Module.ModuleVersionId && first.MetadataToken == second.MetadataToken;

        private static bool Available(MethodInfo getter)
        {
            if (getter == null) return false;
            try { return !HasPatch(getter); }
            catch (Exception) { return false; }
        }

        private void CheckGeometryCoverage()
        {
            parentAvailable = !parentReadFailed && readParent != null &&
                Available(parentMethod) && Available(gridTransformMethod);
            scaleAvailable = !scaleReadFailed && readScaleX != null && Available(scaleMethod);
            int coverage = (parentAvailable ? 1 : 0) | (scaleAvailable ? 2 : 0);
            if (geometryCoverage == coverage) return;
            geometryCoverage = coverage;
            if (!parentAvailable)
                log.LogWarning("Storage display geometry. The reviewed grid parent check is unavailable.");
            if (!scaleAvailable)
                log.LogWarning("Storage display geometry. The reviewed world X scale check is unavailable.");
        }

        private StorageDisplayStop GeometryStop(RectTransform rect)
        {
            bool? parentAlive = null;
            float? scaleX = null;
            if (parentAvailable)
            {
                try { parentAlive = readParent(rect) ? true : false; }
                catch (Exception)
                {
                    parentReadFailed = true;
                    parentAvailable = false;
                }
            }
            if (parentAlive == false && (!Available(parentMethod) || !Available(gridTransformMethod)))
            {
                parentAlive = null;
                parentAvailable = false;
            }
            if (parentAlive != false && scaleAvailable)
            {
                try { scaleX = readScaleX(rect); }
                catch (Exception)
                {
                    scaleReadFailed = true;
                    scaleAvailable = false;
                }
            }
            var reason = CollisionPolicy.StorageGeometry(parentAlive, scaleX);
            if (reason == StorageDisplayStop.UndefinedScale && !Available(scaleMethod))
            {
                scaleAvailable = false;
                reason = StorageDisplayStop.None;
            }
            if (!parentAvailable || !scaleAvailable) Interlocked.Increment(ref unavailableGeometry);
            return reason;
        }

        private bool ProviderActive() => provider && provider.isActiveAndEnabled && providerEnabled.Value;

        private bool ProviderRegistered()
        {
            var patches = Harmony.GetPatchInfo(refreshMethod);
            if (patches == null)
                return false;
            foreach (var patch in patches.Postfixes)
                if (patch.PatchMethod == providerPostfix)
                    return true;
            return false;
        }

        private static bool Registered(Patches patches) => patches != null && patches.Prefixes.Count == 1 &&
            patches.Prefixes[0].owner == Owner && patches.Prefixes[0].PatchMethod == PrefixMethod;

        private static bool HasPatch(MethodBase method)
        {
            var patches = Harmony.GetPatchInfo(method);
            return patches != null && (patches.Prefixes.Count != 0 || patches.Postfixes.Count != 0 ||
                patches.Transpilers.Count != 0 || patches.Finalizers.Count != 0 || patches.ILManipulators.Count != 0);
        }

        private bool Compatible(Patches patches)
        {
            if (patches == null)
                return true;
            if ((patches.Prefixes.Count != 0 && !Registered(patches)) || patches.Postfixes.Count != 0 ||
                patches.Finalizers.Count != 0 || patches.ILManipulators.Count != 0 || patches.Transpilers.Count > 1)
                return false;
            return patches.Transpilers.Count == 0 || (patches.Transpilers[0].owner == gridOwner &&
                patches.Transpilers[0].PatchMethod == gridTranspiler);
        }

        private static bool MoveNextPrefix(MethodBase __originalMethod, object __instance, ref bool __result)
        {
            var guard = Volatile.Read(ref current);
            if (guard == null || Volatile.Read(ref guard.armed) == 0 || __originalMethod != guard.target)
                return true;
            if (Thread.CurrentThread.ManagedThreadId != guard.mainThread)
            {
                guard.RecordFault("A display refresh resumed outside the game thread.");
                return true;
            }
            try
            {
                if (!guard.Preference || !guard.ProviderActive() ||
                    !CollisionPolicy.StorageDisplayResume((int)guard.stateField.GetValue(__instance)))
                    return true;
                Interlocked.Increment(ref guard.checks);
                var display = (InventoryDisplayer)guard.displayField.GetValue(__instance);
                var grid = (Component)guard.gridField.GetValue(__instance);
                var rect = display && grid ? grid.gameObject.GetComponent<RectTransform>() : null;
                var stop = CollisionPolicy.SkipStorageDisplay(display, grid, rect)
                    ? StorageDisplayStop.Lifetime : guard.GeometryStop(rect);
                if (stop == StorageDisplayStop.None) return true;
                var patches = Harmony.GetPatchInfo(__originalMethod);
                if (!Registered(patches) || !guard.Compatible(patches) || HasPatch(guard.disposeMethod))
                {
                    guard.RecordFault("A display refresh hook changed before a stale display could be skipped.");
                    return true;
                }
                // The reviewed Dispose only clears iterator references and moves to -2.
                // A later attempt to resume this iterator cannot enter the released layout.
                ((IDisposable)__instance).Dispose();
                __result = false;
                Interlocked.Increment(ref guard.interventions);
                switch (stop)
                {
                    case StorageDisplayStop.Lifetime: Interlocked.Increment(ref guard.lifetime); break;
                    case StorageDisplayStop.Detached: Interlocked.Increment(ref guard.detached); break;
                    case StorageDisplayStop.UndefinedScale: Interlocked.Increment(ref guard.undefinedScale); break;
                }
                return false;
            }
            catch (Exception error)
            {
                guard.RecordFault(error.GetBaseException().GetType().Name);
                return true;
            }
        }

        private string Fail(string reason, string detail = null)
        {
            Audit(detail);
            return Withdraw() ?? reason;
        }

        private string Withdraw()
        {
            Volatile.Write(ref armed, 0);
            if (target == null)
                return null;
            try
            {
                if (OwnPrefixPresent())
                    harmony.Unpatch(target, PrefixMethod);
                if (!OwnPrefixPresent())
                    return null;
                Audit("The display prefix could not be removed.");
            }
            catch (Exception error)
            {
                Audit(error.GetType().Name);
            }
            return "hook-failed";
        }

        private bool OwnPrefixPresent()
        {
            var patches = Harmony.GetPatchInfo(target);
            if (patches == null)
                return false;
            foreach (var patch in patches.Prefixes)
                if (patch.owner == Owner && patch.PatchMethod == PrefixMethod)
                    return true;
            return false;
        }

        private void RecordFault(string detail)
        {
            Volatile.Write(ref armed, 0);
            Volatile.Write(ref deferredFault, detail);
            if (Interlocked.Exchange(ref failed, 1) == 0)
                Interlocked.Increment(ref faults);
        }

        private void Audit(string detail)
        {
            if (detail == null || detail == lastAudit)
                return;
            lastAudit = detail;
            log.LogWarning("Storage display lifetime guard inactive. " + detail);
        }

        public void Dispose()
        {
            disposed = true;
            Reconcile(false);
            Interlocked.CompareExchange(ref current, null, this);
        }
    }
}
