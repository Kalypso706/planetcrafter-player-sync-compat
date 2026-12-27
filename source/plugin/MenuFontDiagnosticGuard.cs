using System;
using System.Linq;
using System.Reflection;
using System.Reflection.Emit;
using System.Threading;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using BepInEx.Logging;
using HarmonyLib;
using UnityObject = UnityEngine.Object;

namespace PlanetCrafterPlayerSync
{
    // Only the text printed by ModConfMenu's MaterialInfo changes. The
    // caller keeps its existing TMP font, material, shader and menu settings.
    internal sealed class MenuFontDiagnosticGuard : IDisposable
    {
        private const string Owner = "local.planetcrafter.playersync.menu-font-diagnostic";
        private const string ShaderName = "TextMeshPro/Mobile/Distance Field";
        private const string FontTypeName = "TMPro.TMP_FontAsset";
        private static readonly Guid ReviewedModule = new Guid("6ae3146c-6c8f-4ca2-8959-ac99127950df");
        private static readonly MethodInfo PrefixMethod = AccessTools.DeclaredMethod(
            typeof(MenuFontDiagnosticGuard), nameof(MaterialInfoPrefix));
        private static readonly object[] ColorProperty = { "_Color" };
        private static MenuFontDiagnosticGuard current;

        private readonly Harmony harmony = new Harmony(Owner);
        private readonly ConfigEntry<bool> enabled;
        private readonly ManualLogSource log;
        private readonly int mainThread = Thread.CurrentThread.ManagedThreadId;
        private MethodInfo target, getMaterial, getShader, getName, hasProperty, getMainColor;
        private object[] mainColorAttribute;
        private string reportedFault, callbackFault;
        private int armed, callbackFailed;
        private long checks, interventions, faults;
        private bool disposed;

        internal MenuFontDiagnosticGuard(ConfigFile config, ManualLogSource log)
        {
            this.log = log;
            enabled = config.Bind("Collision guards", "GuardModConfMenuFontDiagnostic", true,
                "Omit the color from a reviewed ModConfMenu diagnostic when its TMP material has no color property.");
            Volatile.Write(ref current, this);
        }

        internal bool Preference => enabled.Value;
        internal bool Active => Volatile.Read(ref armed) != 0 && Preference;
        internal (long Checks, long Interventions, long Faults) Metrics =>
            (Interlocked.Read(ref checks), Interlocked.Read(ref interventions), Interlocked.Read(ref faults));

        // The repair runtime has already matched the deployed digest against
        // the loaded assembly. This check binds the hook to the same module
        // and refuses to layer it over another patch of this diagnostic.
        internal string Reconcile(bool allow)
        {
            if (Thread.CurrentThread.ManagedThreadId != mainThread)
            {
                RecordCallbackFault("Unexpected thread");
                return "hook-failed";
            }
            if (!allow || !Preference || disposed)
                return Withdraw();
            if (Volatile.Read(ref callbackFailed) != 0)
            {
                Audit(Volatile.Read(ref callbackFault));
                Withdraw();
                return "hook-failed";
            }
            try
            {
                if (target == null && !Probe())
                    return "probe-failed";
                if (HasForeignPatch(target))
                {
                    Audit("Another patch owns part of the font diagnostic.");
                    Withdraw();
                    return "hook-failed";
                }
                if (!Registered())
                    harmony.Patch(target, prefix: new HarmonyMethod(PrefixMethod));
                if (!Registered())
                    throw new InvalidOperationException("Harmony did not register the font diagnostic guard.");
                Volatile.Write(ref armed, 1);
                reportedFault = null;
                return null;
            }
            catch (Exception error)
            {
                RecordCallbackFault(error.GetType().Name);
                Audit(error.GetType().Name);
                Withdraw();
                return "hook-failed";
            }
        }

        private bool Probe()
        {
            if (!Chainloader.PluginInfos.TryGetValue("modconfmenu", out var provider) || !provider.Instance)
                return ProbeRejected("ModConfMenu was absent from the loaded plugin registry.");
            if (provider.Metadata.Version.ToString() != "1.0.0")
                return ProbeRejected("The loaded ModConfMenu plugin version differs.");
            var assembly = provider.Instance.GetType().Assembly;
            var identity = assembly.GetName();
            if (identity.Name != "ModConfMenu" || identity.Version?.ToString() != "1.0.0.0")
                return ProbeRejected("The assembly name or version differs.");
            if (assembly.ManifestModule.ModuleVersionId != ReviewedModule)
                return ProbeRejected("The loaded ModConfMenu module differs.");
            var fonts = assembly.GetType("ModConfMenu.Presentation.Fonts", false);
            var method = fonts?.GetMethods(BindingFlags.NonPublic | BindingFlags.Static | BindingFlags.DeclaredOnly)
                .SingleOrDefault(candidate => candidate.Name == "MaterialInfo" && candidate.IsPrivate &&
                    candidate.ReturnType == typeof(string) && candidate.GetParameters().Length == 1 &&
                    candidate.GetParameters()[0].ParameterType.FullName == FontTypeName);
            if (method == null)
                return ProbeRejected("The MaterialInfo signature differs.");
            var code = method.GetMethodBody()?.GetILAsByteArray();
            if (code?.Length != 112)
                return ProbeRejected("The MaterialInfo body size differs.");
            var font = method.GetParameters()[0].ParameterType;
            var asset = font.Assembly.GetType("TMPro.TMP_Asset", false);
            const BindingFlags publicInstance = BindingFlags.Public | BindingFlags.Instance | BindingFlags.DeclaredOnly;
            // Mono can return a different MethodInfo for an inherited view
            // of this getter. Resolve the declaration used by the IL.
            var material = asset?.GetMethod("get_material", publicInstance, null, Type.EmptyTypes, null);
            var materialType = material?.ReturnType;
            if (!typeof(UnityObject).IsAssignableFrom(font) || asset == null || !asset.IsAssignableFrom(font) ||
                materialType?.FullName != "UnityEngine.Material" || !typeof(UnityObject).IsAssignableFrom(materialType))
                return ProbeRejected("The TMP asset material getter differs.");
            var shader = materialType.GetMethod("get_shader", publicInstance, null, Type.EmptyTypes, null);
            var name = typeof(UnityObject).GetMethod("get_name", publicInstance, null, Type.EmptyTypes, null);
            var color = materialType.GetMethod("get_color", publicInstance, null, Type.EmptyTypes, null);
            if (shader?.ReturnType.FullName != "UnityEngine.Shader" || !typeof(UnityObject).IsAssignableFrom(shader.ReturnType) ||
                name?.ReturnType != typeof(string) || color?.ReturnType.FullName != "UnityEngine.Color")
                return ProbeRejected("The Unity material diagnostic getters differ.");
            var property = materialType.GetMethod("HasProperty", publicInstance, null, new[] { typeof(string) }, null);
            if (property?.ReturnType != typeof(bool))
                return ProbeRejected("Unity Material.HasProperty(string) differs.");
            var attribute = materialType?.Assembly.GetType("UnityEngine.Rendering.ShaderPropertyFlags", false);
            var mainColor = attribute == null ? null : materialType.GetMethod("GetFirstPropertyNameIdByAttribute",
                BindingFlags.Instance | BindingFlags.NonPublic | BindingFlags.DeclaredOnly, null, new[] { attribute }, null);
            if (mainColor?.ReturnType != typeof(int) || !Enum.IsDefined(attribute, "MainColor"))
                return ProbeRejected("The Unity main-color attribute query differs.");
            var concat = typeof(string).GetMethod(nameof(string.Concat), new[] { typeof(string), typeof(string), typeof(string) });
            var module = method.Module;
            // These offsets are part of the reviewed 112-byte implementation.
            // Match the actual operand's declaring module and method token
            // without relying on reflection wrapper equality.
            if (!ExpectedCall(module, code, 0x03, OpCodes.Callvirt, material))
                return ProbeRejected("The MaterialInfo material call differs.");
            if (!ExpectedCall(module, code, 0x23, OpCodes.Callvirt, shader) ||
                !ExpectedCall(module, code, 0x36, OpCodes.Callvirt, shader) ||
                !ExpectedCall(module, code, 0x3b, OpCodes.Callvirt, name))
                return ProbeRejected("The MaterialInfo shader calls differ.");
            if (!ExpectedCall(module, code, 0x4d, OpCodes.Callvirt, color))
                return ProbeRejected("The MaterialInfo color call differs.");
            if (!ExpectedCall(module, code, 0x5c, OpCodes.Call, concat) ||
                code[0x47] != OpCodes.Ldstr.Value || module.ResolveString(BitConverter.ToInt32(code, 0x48)) != " color=")
                return ProbeRejected("The MaterialInfo output format differs.");
            getMaterial = material;
            getShader = shader;
            getName = name;
            hasProperty = property;
            getMainColor = mainColor;
            mainColorAttribute = new[] { Enum.Parse(attribute, "MainColor") };
            target = method;
            return true;
        }

        private static bool ExpectedCall(Module module, byte[] code, int offset, OpCode opcode, MethodInfo expected)
        {
            return expected != null && code[offset] == opcode.Value &&
                module.ResolveMethod(BitConverter.ToInt32(code, offset + 1)) is MethodInfo called &&
                called.Module.ModuleVersionId == expected.Module.ModuleVersionId && called.MetadataToken == expected.MetadataToken;
        }

        private bool ProbeRejected(string detail)
        {
            Audit("Probe rejected. " + detail);
            return false;
        }

        private static bool MaterialInfoPrefix(MethodBase __originalMethod, object __0, ref string __result)
        {
            var guard = Volatile.Read(ref current);
            if (guard == null || __originalMethod != guard.target || !guard.Active)
                return true;
            Interlocked.Increment(ref guard.checks);
            if (Thread.CurrentThread.ManagedThreadId != guard.mainThread)
            {
                guard.RecordCallbackFault("Unexpected thread");
                return true;
            }
            try
            {
                if (HasForeignPatch(__originalMethod))
                {
                    guard.RecordCallbackFault("Another patch owns part of the font diagnostic.");
                    return true;
                }
                if (!(__0 is UnityObject font) || !font ||
                    !(guard.getMaterial.Invoke(font, null) is UnityObject material) || !material ||
                    !(guard.getShader.Invoke(material, null) is UnityObject shader) || !shader ||
                    !string.Equals(guard.getName.Invoke(material, null) as string, ShaderName, StringComparison.Ordinal) ||
                    !string.Equals(guard.getName.Invoke(shader, null) as string, ShaderName, StringComparison.Ordinal) ||
                    (int)guard.getMainColor.Invoke(material, guard.mainColorAttribute) >= 0 ||
                    (bool)guard.hasProperty.Invoke(material, ColorProperty))
                    return true;
                __result = ShaderName;
                Interlocked.Increment(ref guard.interventions);
                return false;
            }
            catch (Exception error)
            {
                guard.RecordCallbackFault(error.GetBaseException().GetType().Name);
                return true;
            }
        }

        private static bool HasForeignPatch(MethodBase method)
        {
            var patches = Harmony.GetPatchInfo(method);
            return patches != null &&
                (patches.Prefixes.Any(p => p.owner != Owner || p.PatchMethod != PrefixMethod) ||
                    patches.Transpilers.Count != 0 || patches.Postfixes.Count != 0 ||
                    patches.Finalizers.Count != 0 || patches.ILManipulators.Count != 0);
        }

        private bool Registered() => target != null &&
            Harmony.GetPatchInfo(target)?.Prefixes.Any(p => p.owner == Owner && p.PatchMethod == PrefixMethod) == true;

        private string Withdraw()
        {
            Volatile.Write(ref armed, 0);
            try
            {
                if (Registered())
                    harmony.Unpatch(target, PrefixMethod);
                return Registered() ? "hook-failed" : null;
            }
            catch (Exception error)
            {
                Audit(error.GetType().Name);
                return "hook-failed";
            }
        }

        private void RecordCallbackFault(string detail)
        {
            Volatile.Write(ref armed, 0);
            Volatile.Write(ref callbackFault, detail);
            if (Interlocked.Exchange(ref callbackFailed, 1) == 0)
                Interlocked.Increment(ref faults);
        }

        private void Audit(string detail)
        {
            if (detail == null || detail == reportedFault)
                return;
            reportedFault = detail;
            log.LogWarning("ModConfMenu font diagnostic guard inactive. " + detail);
        }

        public void Dispose()
        {
            disposed = true;
            Reconcile(false);
            Interlocked.CompareExchange(ref current, null, this);
        }
    }
}
