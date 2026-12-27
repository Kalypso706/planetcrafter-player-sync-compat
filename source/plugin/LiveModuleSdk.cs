using System;
using System.Reflection;

namespace PlanetCrafterPlayerSync
{
    /// <summary>Contract for a reviewed, signed Player Sync repair module.</summary>
    public interface IPlayerSyncRepairModule
    {
        // These methods run on the game thread. Keep them bounded and
        // synchronous. Capture original state before changing it. Undo must
        // be safe after a partially completed Apply and after target exit.
        void Apply(PlayerSyncRepairContext target);
        bool VerifyApplied(PlayerSyncRepairContext target);
        void Undo(PlayerSyncRepairContext target);
        bool VerifyUndone(PlayerSyncRepairContext target);
    }

    /// <summary>The verified live instance the approved repair may modify.</summary>
    public sealed class PlayerSyncRepairContext
    {
        public string PluginId { get; }
        public string Version { get; }
        public string SHA256 { get; }
        public object TargetInstance { get; }
        public Assembly TargetAssembly { get; }

        internal PlayerSyncRepairContext(string pluginId, string version, string sha256, object instance, Assembly assembly)
        {
            PluginId = pluginId;
            Version = version;
            SHA256 = sha256;
            TargetInstance = instance;
            TargetAssembly = assembly;
        }
    }
}
