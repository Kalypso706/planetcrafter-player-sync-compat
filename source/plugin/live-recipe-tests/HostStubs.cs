using System;
using System.Collections.Generic;
using System.Reflection;

// Model the narrow hook seam. The bridge deployment separately checks the
// real loaded binary and uses the game's Harmony runtime.
namespace BepInEx.Configuration
{
    public sealed class ConfigEntry<T>
    {
        public T Value { get; set; }
    }

    public sealed class ConfigFile
    {
        internal ConfigEntry<bool> Display;

        public ConfigEntry<T> Bind<T>(string category, string key, T value, string description)
        {
            var entry = new ConfigEntry<T> { Value = value };
            Display = (ConfigEntry<bool>)(object)entry;
            return entry;
        }
    }
}

namespace BepInEx.Logging
{
    public sealed class ManualLogSource
    {
        public void LogInfo(string value) { }
        public void LogWarning(string value) { }
    }
}

namespace BepInEx.Bootstrap
{
    internal sealed class PluginInfo
    {
        internal object Instance;
        internal readonly MetadataInfo Metadata = new MetadataInfo();

        internal sealed class MetadataInfo
        {
            internal Version Version = new Version(1, 1, 0);
        }
    }

    internal static class Chainloader
    {
        internal static readonly Dictionary<string, PluginInfo> PluginInfos = new Dictionary<string, PluginInfo>();
    }
}

namespace HarmonyLib
{
    internal static class AccessTools
    {
        internal static MethodInfo Method(Type type, string name) =>
            type.GetMethod(name, BindingFlags.NonPublic | BindingFlags.Public | BindingFlags.Static | BindingFlags.Instance);
    }

    internal sealed class HarmonyMethod
    {
        internal readonly MethodInfo Method;
        internal HarmonyMethod(MethodInfo method) => Method = method;
    }

    internal sealed class Postfix
    {
        internal string owner;
        internal MethodInfo PatchMethod;
    }

    internal sealed class Patches
    {
        internal readonly List<Postfix> Postfixes = new List<Postfix>();
    }

    internal sealed class Harmony
    {
        private readonly string owner;
        private static readonly Dictionary<MethodInfo, Patches> Information = new Dictionary<MethodInfo, Patches>();
        internal Harmony(string owner) => this.owner = owner;

        internal static Patches GetPatchInfo(MethodInfo target) =>
            Information.TryGetValue(target, out var value) ? value : null;

        internal void Patch(MethodInfo target, HarmonyMethod postfix)
        {
            if (!Information.TryGetValue(target, out var value))
                Information[target] = value = new Patches();
            value.Postfixes.Add(new Postfix { owner = owner, PatchMethod = postfix.Method });
        }

        internal void Unpatch(MethodInfo target, MethodInfo after) =>
            GetPatchInfo(target)?.Postfixes.RemoveAll(method => method.PatchMethod == after);

        internal static string Render(MethodInfo target, string original)
        {
            object[] args = { original };
            foreach (var postfix in GetPatchInfo(target)?.Postfixes ?? new List<Postfix>())
                postfix.PatchMethod.Invoke(null, args);
            return (string)args[0];
        }
    }
}

namespace HudMetrics
{
    internal sealed class FixturePlugin { }

    internal static class MetricCatalog
    {
        private static string ReadPower(string text, bool units) => text;
    }
}
