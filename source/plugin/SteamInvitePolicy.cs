using System;
using System.Collections.Generic;

namespace PlanetCrafterPlayerSync
{
    internal sealed class SteamInvitePolicy
    {
        internal const float HoldSeconds = 660f;
        internal const float CandidateSeconds = 30f;
        internal const float StartupCommandSeconds = 120f;
        private const int MaxProofSeconds = 30;
        private const int MaxTerminal = 128;
        private const string PreparedJoinPrefix = "playersync-";
        private readonly Queue<string> terminalOrder = new Queue<string>();
        private readonly HashSet<string> terminal = new HashSet<string>(StringComparer.Ordinal);

        internal static bool CanReadStartupCommand(float now, float deadline, bool readComplete, bool suppressed) =>
            now < deadline && !readComplete && !suppressed;

        internal static string PreparedJoinID(string argument)
        {
            if (argument?.Length != PreparedJoinPrefix.Length + 32 ||
                !argument.StartsWith(PreparedJoinPrefix, StringComparison.Ordinal)) return null;
            string id = argument.Substring(PreparedJoinPrefix.Length);
            return ValidId(id) ? id : null;
        }

        internal static string PreparedJoinFromArguments(string[] arguments)
        {
            int connect = -1;
            for (int i = 1; i < arguments.Length; i++)
            {
                if (arguments[i] != "+connect") continue;
                if (connect != -1 || i + 1 == arguments.Length) return null;
                connect = i;
            }
            return connect == -1 ? null : PreparedJoinID(arguments[connect + 1]);
        }

        internal static (int Initial, int Result, bool Retried, bool RetryDenied) SendWithReconnect(
            Func<bool, int> send, Func<bool> stillAuthorized, int noConnection, int connectFailed)
        {
            int initial = send(false);
            if (initial != noConnection && initial != connectFailed) return (initial, initial, false, false);
            if (!stillAuthorized()) return (initial, initial, false, true);
            return (initial, send(true), true, false);
        }

        // The desktop keeps unacknowledged frames until they expire. Delay
        // repeated native failures across polls without retaining payloads.
        internal sealed class SendBackoff
        {
            private const int MaxPeers = 16;
            private const float RetryDelay = 2f;
            private readonly Dictionary<ulong, float> deadlines = new Dictionary<ulong, float>();

            internal bool Ready(ulong peer, float now) =>
                !deadlines.TryGetValue(peer, out float next) || now >= next;

            internal void Failed(ulong peer, float now)
            {
                if (deadlines.Count >= MaxPeers && !deadlines.ContainsKey(peer))
                {
                    ulong oldest = 0;
                    float earliest = float.MaxValue;
                    foreach (var entry in deadlines)
                    {
                        if (entry.Value >= earliest) continue;
                        oldest = entry.Key;
                        earliest = entry.Value;
                    }
                    deadlines.Remove(oldest);
                }
                deadlines[peer] = now + RetryDelay;
            }

            internal void Clear(ulong peer) => deadlines.Remove(peer);
            internal void Clear() => deadlines.Clear();
        }

        internal sealed class Ticket
        {
            public string id;
            public string peer;
            public string connect;
        }

        // An intercepted command can arrive before Steam exposes local and
        // friend identity. Keep a single candidate until it can be verified.
        internal sealed class Candidate
        {
            internal string Target { get; private set; }
            internal ulong Peer { get; private set; }
            internal ulong Account { get; private set; }
            private float deadline;

            internal bool Exists => Target != null;

            internal bool Stage(string target, ulong peer, ulong? callbackPeer, ulong account, float now)
            {
                if (Exists || !ConnectionShape(target) || peer == 0 || account == peer ||
                    callbackPeer.HasValue && callbackPeer.Value != peer) return false;
                Target = target;
                Peer = peer;
                Account = account;
                deadline = now + CandidateSeconds;
                return true;
            }

            internal bool AcceptAccount(ulong account)
            {
                if (!Exists || account == 0 || account == Peer || Account != 0 && Account != account)
                    return false;
                Account = account;
                return true;
            }

            internal bool Expire(float now) => now >= deadline && Clear();

            internal bool Clear()
            {
                if (!Exists) return false;
                Target = null;
                Peer = Account = 0;
                return true;
            }
        }

        internal sealed class Decision
        {
            public string id = null;
            public string peer = null;
            public string connect = null;
            public string action = null;
            public long proofExpires;
            public string settingsNonce = null;
            public bool requireShare;
        }

        internal Ticket Pending { get; private set; }
        internal Ticket Authorized { get; private set; }
        internal bool AuthorizedRequiresShare { get; private set; }
        private float deadline;
        private long proofUntil;

        private static bool Fresh(long expires, long utc, int maximum) =>
            utc > 0 && expires > utc && expires - utc <= maximum;

        internal static bool FreshProof(Decision decision, long utc) =>
            decision != null && Fresh(decision.proofExpires, utc, MaxProofSeconds);

        internal static bool ConnectionShape(string value)
        {
            if (value == null || value.Length < 5 || value.Length > 16) return false;
            const string alphabet = "ABCDEFGHJKMNPQRSTUVWXYZabcdefghjkmnpqrstuvxyz234";
            int tail = value.Length - 4;
            for (int i = 0; i < tail; i++)
                if (alphabet.IndexOf(value[i]) < 0) return false;
            for (int i = tail; i < value.Length; i++)
                if (value[i] < '0' || value[i] > '9') return false;
            return true;
        }

        internal static bool ValidId(string value)
        {
            if (value == null || value.Length != 32) return false;
            foreach (char c in value)
                if (!(c >= '0' && c <= '9' || c >= 'a' && c <= 'f')) return false;
            return true;
        }

        internal bool Hold(Ticket ticket, float now)
        {
            if (Pending != null || Authorized != null || !ValidId(ticket.id) ||
                terminal.Contains(ticket.id) || !ConnectionShape(ticket.connect)) return false;
            Pending = ticket;
            deadline = now + HoldSeconds;
            return true;
        }

        internal bool Matches(Decision decision, float now) =>
            Pending != null && now < deadline && decision.id == Pending.id &&
            decision.peer == Pending.peer && (decision.connect == null || decision.connect == Pending.connect);

        internal bool IsHeld(Ticket ticket, float now) =>
            ticket != null && ReferenceEquals(ticket, Pending) && now < deadline;

        private void Retire(string id)
        {
            if (!ValidId(id) || !terminal.Add(id)) return;
            terminalOrder.Enqueue(id);
            if (terminalOrder.Count > MaxTerminal) terminal.Remove(terminalOrder.Dequeue());
        }

        internal bool Authorize(Decision decision, float now, long utc)
        {
            if (Authorized != null || decision?.action != "resume" || !ValidId(decision.id) ||
                !Matches(decision, now) || !FreshProof(decision, utc)) return false;
            Authorized = Pending;
            Pending = null;
            proofUntil = decision.proofExpires;
            AuthorizedRequiresShare = decision.requireShare;
            deadline = now + (proofUntil - utc);
            return true;
        }

        internal bool CanConsume(string connect, float now, long utc) =>
            Authorized != null && now < deadline && Fresh(proofUntil, utc, MaxProofSeconds) && Authorized.connect == connect;

        internal string Consume(string connect, float now, long utc)
        {
            if (!CanConsume(connect, now, utc)) return null;
            return End().id;
        }

        internal Ticket Expire(float now) => now >= deadline ? End() : null;

        internal Ticket End()
        {
            Ticket ticket = Pending ?? Authorized;
            Pending = Authorized = null;
            proofUntil = 0;
            AuthorizedRequiresShare = false;
            Retire(ticket?.id);
            return ticket;
        }
    }
}
