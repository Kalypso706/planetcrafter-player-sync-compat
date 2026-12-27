using System;
using System.Collections.Generic;
using System.IO;
using System.Reflection;
using System.Threading;
using BepInEx;
using BepInEx.Logging;
using HarmonyLib;
using Mono.Cecil;
using TMPro;

[assembly: AssemblyVersion("0.1.0.0")]

namespace PlayerSync.Companion
{
    public static class ModConfMenuDiagnostics
    {
        private const string Owner = "local.planetcrafter.playersync.modconfmenu-diagnostics";
        private const string TargetName = "ModConfMenu";
        private static ManualLogSource log;
        private static string selfDigest, leaseFile;
        private static int scanning, applied;

        // BepInEx 5 supplies only game Managed DLLs to this contract. ModConfMenu
        // must load normally through Chainloader, with its original assembly path.
        public static IEnumerable<string> TargetDLLs => Array.Empty<string>();
        public static void Patch(AssemblyDefinition _) { }

        public static void Finish()
        {
            log = Logger.CreateLogSource("Player Sync | ModConfMenu diagnostics");
            try
            {
                leaseFile = Path.Combine(Paths.BepInExRootPath, "PlayerSync", "leases", "modconfmenu-diagnostics.txt");
                using (var ownFile = File.OpenRead(typeof(ModConfMenuDiagnostics).Assembly.Location))
                    selfDigest = LeaseGuard.Digest(ownFile);
                if (!HasLease(out var reason))
                {
                    log.LogInfo("Inactive. " + reason);
                    return;
                }

                // Chainloader invokes AddComponent after Assembly.LoadFile. Handling
                // this event synchronously installs the prefix before the plugin's Awake.
                AppDomain.CurrentDomain.AssemblyLoad += OnAssemblyLoad;
                log.LogInfo("Watching for the supported ModConfMenu DLL.");
                foreach (var assembly in AppDomain.CurrentDomain.GetAssemblies())
                    Inspect(assembly);
            }
            catch (Exception error)
            {
                AppDomain.CurrentDomain.AssemblyLoad -= OnAssemblyLoad;
                log.LogWarning("Inactive. Initialization failed (" + error.GetType().Name + ").");
            }
        }

        private static bool HasLease(out string reason) =>
            LeaseGuard.TryRead(leaseFile, selfDigest, DateTimeOffset.UtcNow.ToUnixTimeSeconds(), out reason);

        private static void OnAssemblyLoad(object sender, AssemblyLoadEventArgs args) => Inspect(args.LoadedAssembly);

        private static void Inspect(Assembly assembly)
        {
            if (Volatile.Read(ref applied) != 0 || Interlocked.CompareExchange(ref scanning, 1, 0) != 0)
                return;
            try
            {
                if (assembly.IsDynamic || assembly.GetName().Name != TargetName)
                    return;
                if (!HasLease(out var reason))
                {
                    AppDomain.CurrentDomain.AssemblyLoad -= OnAssemblyLoad;
                    log.LogInfo("Inactive. " + reason);
                    return;
                }
                if (!IsDeployedPlugin(assembly.Location))
                {
                    log.LogInfo("Skipped an assembly outside the deployed plugin folder.");
                    return;
                }
                using (var target = File.OpenRead(assembly.Location))
                {
                    if (LeaseGuard.Digest(target) != LeaseGuard.Original)
                    {
                        log.LogInfo("Inactive for this DLL. Its hash differs from the supported release.");
                        return;
                    }
                    target.Position = 0;
                    using (var original = ModuleDefinition.ReadModule(target))
                        if (original.Mvid != assembly.ManifestModule.ModuleVersionId)
                        {
                            log.LogWarning("Inactive for this DLL. Loaded module identity differs from the file.");
                            return;
                        }
                }
                var fonts = assembly.GetType("ModConfMenu.Presentation.Fonts", false);
                var method = fonts?.GetMethod("MaterialInfo", BindingFlags.NonPublic | BindingFlags.Static,
                    null, new[] { typeof(TMP_FontAsset) }, null);
                if (method == null || method.ReturnType != typeof(string))
                {
                    log.LogWarning("Inactive for this DLL. Font diagnostic method signature differs.");
                    return;
                }
                if (!HasLease(out reason))
                {
                    AppDomain.CurrentDomain.AssemblyLoad -= OnAssemblyLoad;
                    log.LogInfo("Inactive. " + reason);
                    return;
                }
                var prefix = AccessTools.Method(typeof(ModConfMenuDiagnostics), nameof(ShaderNameOnly));
                new Harmony(Owner).Patch(method, prefix: new HarmonyMethod(prefix));
                Volatile.Write(ref applied, 1);
                AppDomain.CurrentDomain.AssemblyLoad -= OnAssemblyLoad;
                log.LogInfo("Active. ModConfMenu font diagnostics use the shader name. The author DLL is unchanged.");
            }
            catch (Exception error)
            {
                log.LogWarning("Font diagnostic patch did not apply (" + error.GetType().Name + ").");
            }
            finally
            {
                Volatile.Write(ref scanning, 0);
            }
        }

        private static bool IsDeployedPlugin(string path)
        {
            if (string.IsNullOrEmpty(path))
                return false;
            var directory = Path.GetFullPath(Paths.PluginPath).TrimEnd(Path.DirectorySeparatorChar, Path.AltDirectorySeparatorChar)
                + Path.DirectorySeparatorChar;
            return Path.GetFullPath(path).StartsWith(directory, Path.DirectorySeparatorChar == '\\'
                ? StringComparison.OrdinalIgnoreCase : StringComparison.Ordinal);
        }

        private static bool ShaderNameOnly(TMP_FontAsset __0, ref string __result)
        {
            try
            {
                var material = __0.material;
                __result = material == null ? "<null material>" :
                    material.shader == null ? "<null shader>" : material.shader.name;
            }
            catch
            {
                __result = "?";
            }
            return false;
        }
    }
}
