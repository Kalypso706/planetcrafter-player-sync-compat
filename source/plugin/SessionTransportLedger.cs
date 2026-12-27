using System.Text;

namespace PlanetCrafterPlayerSync
{
    internal enum SessionTransportEvent
    {
        SteamObserverReady,
        SteamObserverFailed,
        SteamState,
        HostStart,
        HostApproval,
        ClientStart,
        ClientDisconnected,
        SteamOrdering,
        SteamOrderingAccepted,
        SteamOrderingReleased,
        SteamOrderingExpired,
        SteamOrderingReset
    }

    // Only scalar observations cross this boundary. Callbacks append to a
    // bounded in-memory batch, and the regular game tick publishes the audit.
    internal sealed class SessionTransportLedger
    {
        internal const int Capacity = 16;
        private struct Entry
        {
            internal SessionTransportEvent Kind;
            internal int First, Second, Third;
        }

        private readonly Entry[] entries = new Entry[Capacity];
        private int pending;
        internal int Observed { get; private set; }
        internal int Dropped { get; private set; }
        internal bool HasPending => pending != 0;

        internal void Add(SessionTransportEvent kind, int first = 0, int second = 0, int third = 0)
        {
            if (Observed < int.MaxValue)
                Observed++;
            if (pending == entries.Length)
            {
                if (Dropped < int.MaxValue)
                    Dropped++;
                return;
            }
            entries[pending++] = new Entry { Kind = kind, First = first, Second = second, Third = third };
        }

        internal string Drain()
        {
            var message = new StringBuilder("Multiplayer transport");
            message.Append(" events=").Append(Observed).Append(" dropped=").Append(Dropped);
            for (int i = 0; i < pending; i++)
            {
                Entry entry = entries[i];
                message.Append(" | ");
                switch (entry.Kind)
                {
                    case SessionTransportEvent.SteamState:
                        message.Append("steam old=").Append(entry.First).Append(" new=").Append(entry.Second)
                            .Append(" endReason=").Append(entry.Third);
                        break;
                    case SessionTransportEvent.HostStart:
                        message.Append("host-start payloadBytes=").Append(entry.First).Append(" approvalEnabled=").Append(entry.Second);
                        break;
                    case SessionTransportEvent.HostApproval:
                        message.Append("host-approval payloadBytes=").Append(entry.First);
                        break;
                    case SessionTransportEvent.ClientStart:
                        message.Append("client-start nativeBytes=").Append(entry.First).Append(" outgoingBytes=").Append(entry.Second);
                        break;
                    case SessionTransportEvent.ClientDisconnected:
                        message.Append("client-disconnected without compatibility rejection reasonPresent=").Append(entry.First);
                        break;
                    case SessionTransportEvent.SteamObserverReady:
                        message.Append("steam-observer-ready");
                        break;
                    case SessionTransportEvent.SteamObserverFailed:
                        message.Append("steam-observer-unavailable");
                        break;
                    case SessionTransportEvent.SteamOrdering:
                        message.Append("steam-ordering enabled=").Append(entry.First);
                        break;
                    case SessionTransportEvent.SteamOrderingAccepted:
                        message.Append("steam-ordering accepted tracked=").Append(entry.First);
                        break;
                    case SessionTransportEvent.SteamOrderingReleased:
                        message.Append("steam-ordering released state=").Append(entry.First)
                            .Append(" deferredPolls=").Append(entry.Second);
                        break;
                    case SessionTransportEvent.SteamOrderingExpired:
                        message.Append("steam-ordering expired deferredPolls=").Append(entry.First);
                        break;
                    case SessionTransportEvent.SteamOrderingReset:
                        message.Append("steam-ordering reset pending=").Append(entry.First)
                            .Append(" deferredPolls=").Append(entry.Second);
                        break;
                }
            }
            pending = 0;
            return message.ToString();
        }
    }
}
