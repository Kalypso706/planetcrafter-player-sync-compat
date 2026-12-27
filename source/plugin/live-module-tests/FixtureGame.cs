using System;
using System.Collections.Generic;

namespace BepInEx
{
    internal sealed class PluginInfo
    {
        internal FixtureGamePlugin Instance;
        internal FixtureMetadata Metadata;
    }

    internal sealed class FixtureMetadata
    {
        internal string GUID;
        internal Version Version;
    }
}

namespace BepInEx.Bootstrap
{
    internal static class Chainloader
    {
        internal static readonly Dictionary<string, BepInEx.PluginInfo> PluginInfos =
            new Dictionary<string, BepInEx.PluginInfo>();
    }
}

namespace BepInEx.Logging
{
    internal sealed class ManualLogSource
    {
        internal void LogInfo(string message) { }
        internal void LogWarning(string message) { }
    }
}

namespace PlanetCrafterPlayerSync
{
    internal sealed class LiveRepairBuild
    {
        internal string guid, version, sha256;
    }
}

internal sealed class FixtureGamePlugin
{
    public bool isActiveAndEnabled { get; set; } = true;
    public int RepairValue { get; set; }
    public int FailApplyValue { get; set; }
    public bool FailUndo { get; set; }
    public static implicit operator bool(FixtureGamePlugin value) => value != null;
}
