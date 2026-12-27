using System;
using System.Linq;
using System.Reflection;
using System.Threading;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using BepInEx.Logging;
using HarmonyLib;

namespace PlanetCrafterPlayerSync
{
    internal static class HudPowerDisplay
    {
        private const string HookId = "local.planetcrafter.playersync.power";
        private static readonly Harmony Hook = new Harmony(HookId);
        private static readonly MethodInfo After = AccessTools.Method(typeof(HudPowerDisplay), nameof(FormatPower));
        private static MethodInfo target;
        private static ConfigEntry<bool> enabled;
        private static LiveRecipeProgram recipe;
        private static int formatted, skipped;
        private static int recipesApplied, recipesWithdrawn, recipesRejected, recipesExpired, recipeRows, recipeMisses, recipeFaults;

        internal static void StartDisplay(ConfigFile config, ManualLogSource log)
        {
            if (target != null || !Chainloader.PluginInfos.TryGetValue(LiveRecipe.HudTarget, out var info)) return;
            try
            {
                var catalog = info.Instance?.GetType().Assembly.GetType("HudMetrics.MetricCatalog");
                var method = catalog?.GetMethod("ReadPower", BindingFlags.NonPublic | BindingFlags.Static,
                    null, new[] { typeof(string), typeof(bool) }, null);
                if (info.Metadata.Version.ToString() != LiveRecipe.HudVersion || method?.ReturnType != typeof(string))
                {
                    log.LogWarning("Power display skipped an unrecognized HUD Metrics build.");
                    return;
                }
                enabled = config.Bind("Display", "UsedPowerFirst", true,
                    "Allow Player Sync to format the HUD Metrics Power row. The default shows used power / generating capacity. Turn off to restore the original HUD Metrics display.");
                formatted = skipped = 0;
                recipesApplied = recipesWithdrawn = recipesRejected = recipesExpired = recipeRows = recipeMisses = recipeFaults = 0;
                target = method;
                Hook.Patch(target, postfix: new HarmonyMethod(After));
                log.LogInfo("HUD Metrics power display ready. UsedPowerFirst=" + enabled.Value);
            }
            catch (Exception ex)
            {
                log.LogWarning("Power display unavailable. " + ex.GetType().Name);
                StopDisplay(log);
            }
        }

        private static void FormatPower(ref string __result)
        {
            if (enabled?.Value != true || __result == null) return;
            if (Volatile.Read(ref recipe) != null)
            {
                var current = CurrentRecipe(DateTimeOffset.UtcNow.ToUnixTimeSeconds());
                if (current != null)
                {
                    try
                    {
                        string display = current.Format(__result);
                        if (display == __result) Interlocked.Increment(ref recipeMisses);
                        else Interlocked.Increment(ref recipeRows);
                        // An active program may deliberately preserve the
                        // native equation. Never format its result again.
                        __result = display;
                        return;
                    }
                    catch (Exception)
                    {
                        Interlocked.Increment(ref recipeFaults);
                        Interlocked.CompareExchange(ref recipe, null, current);
                    }
                }
            }
            string next = PowerReadout.Format(__result);
            if (next == __result) skipped++;
            else formatted++;
            __result = next;
        }

        // The command coordinator holds current verified mod and approval
        // evidence. At this boundary, verify the installed hook and parse
        // the fixed target's bounded recipe again before changing output.
        internal static bool ApplyRecipe(LiveRecipe update, long utc)
        {
            if (!HookAvailable())
            {
                Interlocked.Increment(ref recipesRejected);
                return false;
            }
            var compiled = update?.Compile(utc);
            if (compiled == null || (CurrentRecipe(utc)?.Revision ?? 0) > compiled.Revision)
            {
                Interlocked.Increment(ref recipesRejected);
                return false;
            }
            Volatile.Write(ref recipe, compiled);
            Interlocked.Increment(ref recipesApplied);
            return true;
        }

        private static bool HookAvailable()
        {
            if (target == null || enabled?.Value != true) return false;
            try
            {
                return Harmony.GetPatchInfo(target)?.Postfixes.Any(patch => patch.owner == HookId && patch.PatchMethod == After) == true;
            }
            catch (Exception) { return false; }
        }

        private static LiveRecipeProgram CurrentRecipe(long utc)
        {
            var current = Volatile.Read(ref recipe);
            if (current == null) return null;
            if (enabled?.Value == true && target != null && current.Current(utc)) return current;
            if (ReferenceEquals(Interlocked.CompareExchange(ref recipe, null, current), current))
            {
                if (!current.Current(utc)) Interlocked.Increment(ref recipesExpired);
                else Interlocked.Increment(ref recipesWithdrawn);
            }
            return null;
        }

        internal static int ActiveRecipeRevision(long utc) => CurrentRecipe(utc)?.Revision ?? 0;

        internal static void WithdrawRecipe()
        {
            if (Interlocked.Exchange(ref recipe, null) != null)
                Interlocked.Increment(ref recipesWithdrawn);
        }

        internal static string Status =>
            $"Power rows formatted {formatted}, unchanged {skipped}. " +
            $"Live HUD revision {ActiveRecipeRevision(DateTimeOffset.UtcNow.ToUnixTimeSeconds())}, " +
            $"applied {recipesApplied}, withdrawn {recipesWithdrawn}, expired {recipesExpired}, rejected {recipesRejected}, " +
            $"rows formatted {recipeRows}, unchanged {recipeMisses}, faults {recipeFaults}.";

        internal static void StopDisplay(ManualLogSource log)
        {
            WithdrawRecipe();
            enabled = null;
            if (target == null) return;
            try { Hook.Unpatch(target, After); }
            catch (Exception ex) { log.LogWarning("Power display hook inactive. " + ex.GetType().Name); }
            log.LogInfo(Status);
            target = null;
        }
    }
}
