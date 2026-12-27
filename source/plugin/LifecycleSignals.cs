using System;
using System.Threading;

namespace PlanetCrafterPlayerSync
{
    // The Unity callback can run off-thread. Only fixed categories leave this object.
    internal sealed class LifecycleSignals
    {
        private static readonly string[] Targets =
            { "tree-inactive", "container-inactive", "tree-collider", "other-collider" };
        private static readonly string[] Frames = {
            "VegetationTree.UpdateConditions", "VegetationTree.OnEnable", "VegetationTree.OnSectorLoaded",
            "GroupNetworkContainer.StartAndStopPhysicsAfterDelayClientRpc", "GroupNetworkContainer.OnNetworkSpawn",
            "GroupNetworkBase.OnNetworkSpawn", "unknown"
        };
        private readonly int[] counts = new int[Targets.Length * Frames.Length];

        internal void Observe(string message, string stack)
        {
            if (string.IsNullOrEmpty(message)) return;
            const string prefix = "Coroutine couldn't be started because the the game object '";
            int target;
            if (message.StartsWith(prefix + "TreeRoot(Clone)' is inactive!", StringComparison.Ordinal)) target = 0;
            else if (message.StartsWith(prefix + "GroupNetworkContainer(Clone)' is inactive!", StringComparison.Ordinal)) target = 1;
            else if (message.StartsWith("Concave Mesh Colliders are not supported when used with dynamic Rigidbody", StringComparison.Ordinal))
                target = message.IndexOf("GroupNetworkContainer(Clone)/Tree2Seed(Clone)/", StringComparison.Ordinal) >= 0 ? 2 : 3;
            else return;

            int frame = Frames.Length - 1;
            if (!string.IsNullOrEmpty(stack))
            {
                int limit = Math.Min(stack.Length, 8192);
                for (int i = 0; i < Frames.Length - 1; ++i)
                {
                    int at = stack.IndexOf(Frames[i], 0, limit, StringComparison.Ordinal);
                    if (at < 0) at = stack.IndexOf(Frames[i].Replace('.', ':'), 0, limit, StringComparison.Ordinal);
                    if (at >= 0) { frame = i; break; }
                }
            }
            Interlocked.Increment(ref counts[target * Frames.Length + frame]);
        }

        internal void Drain(Action<string, string, int> emit)
        {
            for (int i = 0; i < counts.Length; ++i)
            {
                int n = Interlocked.Exchange(ref counts[i], 0);
                if (n > 0) emit(Targets[i / Frames.Length], Frames[i % Frames.Length], n);
            }
        }
    }
}
