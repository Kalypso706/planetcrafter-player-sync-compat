using System.Collections.Generic;

namespace PlanetCrafterPlayerSync
{
    // A socket is pending only after the game's own AcceptConnection succeeds.
    // Steam retains incoming bytes until the real transport Connect is emitted.
    internal sealed class EarlySteamConnections<T>
    {
        internal const int Capacity = 32;
        internal const float Timeout = 15f;
        private readonly Dictionary<T, float> pending = new Dictionary<T, float>(Capacity);

        internal bool Add(T socket, float now)
        {
            if (pending.ContainsKey(socket))
                return true;
            if (pending.Count == Capacity)
                return false;
            pending.Add(socket, now + Timeout);
            return true;
        }

        internal bool ShouldDefer(T socket, float now, out bool expired)
        {
            expired = false;
            if (!pending.TryGetValue(socket, out float deadline))
                return false;
            if (now < deadline)
                return true;
            expired = pending.Remove(socket);
            return false;
        }

        internal bool Complete(T socket) => pending.Remove(socket);

        internal int Reset()
        {
            int count = pending.Count;
            pending.Clear();
            return count;
        }
    }
}
