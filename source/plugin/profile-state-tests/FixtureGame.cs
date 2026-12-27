using System;
using System.Collections.Generic;
using System.Threading;
using BepInEx.Configuration;

namespace BepInEx
{
    internal sealed class PluginInfo
    {
        internal PluginMetadata Metadata { get; init; }
        internal TestPlugin Instance { get; init; }
    }

    internal sealed class PluginMetadata
    {
        internal string GUID { get; init; }
        internal string Name { get; init; }
        internal Version Version { get; init; }
    }

    internal sealed class TestPlugin
    {
        internal bool isActiveAndEnabled { get; set; } = true;
        internal ConfigFile Config { get; init; } = new();

        public static implicit operator bool(TestPlugin plugin) => plugin != null;
    }
}

namespace BepInEx.Bootstrap
{
    internal static class Chainloader
    {
        internal static Dictionary<string, PluginInfo> PluginInfos { get; } = new(StringComparer.Ordinal);
    }
}

namespace BepInEx.Configuration
{
    internal sealed class ConfigFile
    {
        private readonly Dictionary<(string, string), object> entries = new();
        internal int Mutations;

        internal void Set<T>(string section, string key, T value) => entries[(section, key)] = new ConfigEntry<T> { Value = value };

        internal bool TryGetEntry<T>(string section, string key, out ConfigEntry<T> entry)
        {
            if (Volatile.Read(ref Mutations) != 0)
                throw new InvalidOperationException("Fixture config is temporarily inaccessible.");
            entry = entries.TryGetValue((section, key), out object value) ? value as ConfigEntry<T> : null;
            return entry != null;
        }
    }

    internal sealed class ConfigEntry<T>
    {
        internal T Value { get; set; }
    }
}

namespace BepInEx.Logging
{
    internal sealed class ManualLogSource
    {
        internal readonly List<string> Messages = new();
        internal void LogInfo(object message) => Messages.Add(message.ToString());
        internal void LogWarning(object message) => Messages.Add(message.ToString());
    }
}
