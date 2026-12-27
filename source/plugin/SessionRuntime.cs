using System;
using System.Collections.Generic;
using System.Text;
using BepInEx.Logging;
using Unity.Collections;
using Unity.Netcode;
using UnityEngine;
using Protocol = PlanetCrafterPlayerSync.SessionRuntimePolicy;

namespace PlanetCrafterPlayerSync
{
    // Called on Unity's thread. Runtime checks read the already published
    // snapshots and report drift without changing the live world.
    internal sealed class SessionRuntime : IDisposable
    {
        private const string MessageName = "local.planetcrafter.playersync.runtime.v2";
        private const int PeerLimit = 64;
        private const int ExtrasLimit = 64;
        private const int ProbesPerTick = 4;
        private const double EnrollmentTimeout = 60;

        private sealed class Peer
        {
            internal readonly Protocol.HostExchange Exchange = new Protocol.HostExchange();
            internal double AdmittedAt;
            internal double ResearchProbeAt;
            internal long ResearchGeneration;
            internal bool Connected;
            internal SessionDecision Warning;
            internal SessionIssue[] Extras;
        }

        private readonly ManualLogSource log;
        private readonly Func<SessionManifest> policy;
        private readonly Func<bool> shareManifest;
        private readonly Action<bool, SessionDecision> onStatus;
        private readonly Dictionary<ulong, Peer> peers = new Dictionary<ulong, Peer>();
        private readonly List<ulong> expired = new List<ulong>();
        private NetworkManager manager;
        private CustomMessagingManager messages;
        private Protocol.GuestExchange guest;
        private string lastHostWarning, lastGuestWarning;
        private double guestNoticeExpires, nextHostPoll, nextAudit;
        private int admitted, enrollmentDropped, probes, replies, matched, drift, timeouts;
        private int rejected, sendErrors, notices, resolved, extrasOmitted;
        private bool dirtyAudit, dirtyExtras, disposed;

        internal SessionIssue[] HostExtras { get; private set; } = Array.Empty<SessionIssue>();

        internal SessionRuntime(ManualLogSource log, Func<SessionManifest> policy,
            Func<bool> shareManifest, Action<bool, SessionDecision> onStatus)
        {
            this.log = log;
            this.policy = policy;
            this.shareManifest = shareManifest;
            this.onStatus = onStatus;
        }

        internal void Offer(NetworkManager attempt)
        {
            if (disposed || !attempt)
                return;
            Track(attempt);
            guest = new Protocol.GuestExchange();
        }

        internal void Admit(NetworkManager host, ulong client, SessionIssue[] extras)
        {
            if (disposed || !host || client == NetworkManager.ServerClientId)
                return;
            Track(host);
            if (peers.ContainsKey(client))
                return;
            dirtyAudit = true;
            if (peers.Count >= PeerLimit)
            {
                enrollmentDropped++;
                ResearchMode.Record("compatibility", "enrollment", a: peers.Count, tag: "limit");
                return;
            }
            double now = Time.realtimeSinceStartupAsDouble;
            var peer = new Peer { AdmittedAt = now, Extras = extras };
            peer.Exchange.NextProbe = now + 2;
            peers.Add(client, peer);
            admitted++;
            ResearchMode.Record("compatibility", "enrollment", a: peers.Count, tag: "admitted");
        }

        private void Track(NetworkManager target)
        {
            if (ReferenceEquals(manager, target))
                return;
            Reset();
            manager = target;
        }

        internal void Tick()
        {
            if (disposed)
                return;
            double now = Time.realtimeSinceStartupAsDouble;
            if (manager && ReferenceEquals(manager, NetworkManager.Singleton) && manager.IsListening &&
                !manager.ShutdownInProgress)
            {
                var current = manager.CustomMessagingManager;
                if (current != null && messages == null)
                {
                    messages = current;
                    messages.RegisterNamedMessageHandler(MessageName, Receive);
                    manager.OnClientDisconnectCallback += PeerDisconnected;
                }
                else if (messages != null && !ReferenceEquals(messages, current))
                {
                    Reset();
                    return;
                }

                if (messages != null && manager.IsServer && now >= nextHostPoll)
                {
                    nextHostPoll = now + 0.25;
                    PollHost(now);
                }
                else if (guest != null && (!shareManifest() || now >= guestNoticeExpires))
                    Publish(false, null);
            }
            else if (messages != null || manager && manager.ShutdownInProgress ||
                     !ReferenceEquals(manager, null) && !ReferenceEquals(manager, NetworkManager.Singleton))
            {
                Reset();
            }
            Audit(now);
        }

        private void PollHost(double now)
        {
            var host = policy();
            var connected = manager.ConnectedClientsIds;
            int sent = 0;
            expired.Clear();
            foreach (var row in peers)
            {
                ulong id = row.Key;
                Peer peer = row.Value;
                if (!ContainsClient(connected, id))
                {
                    if (peer.Connected || now - peer.AdmittedAt >= EnrollmentTimeout)
                        expired.Add(id);
                    continue;
                }
                if (!peer.Connected)
                {
                    peer.Connected = true;
                    dirtyExtras = true;
                }
                if (host?.Enforce != true)
                {
                    peer.Exchange.Cancel();
                    peer.Warning = null;
                    SetExtras(peer, null);
                    continue;
                }
                if (peer.Exchange.Expire(now))
                {
                    timeouts++;
                    peer.ResearchProbeAt = 0;
                    ResearchMode.Record("compatibility", "proof-timeout", a: timeouts);
                    dirtyAudit = true;
                    peer.Warning = Unavailable();
                }
                if (host.Ready && sent < ProbesPerTick && now >= peer.Exchange.NextProbe)
                {
                    var challenge = peer.Exchange.Begin(now);
                    sent++;
                    if (Send(id, Protocol.Message.Probe, challenge, Array.Empty<byte>()))
                    {
                        probes++;
                        peer.ResearchProbeAt = now;
                        peer.ResearchGeneration = ResearchMode.Generation;
                        dirtyAudit = true;
                    }
                    else
                    {
                        peer.Exchange.Cancel();
                        peer.Warning = Unavailable();
                    }
                }
            }
            foreach (ulong id in expired)
            {
                peers.Remove(id);
                dirtyAudit = true;
                dirtyExtras = true;
            }
            PublishHost();
        }

        private static bool ContainsClient(IReadOnlyList<ulong> clients, ulong id)
        {
            for (int i = 0; i < clients.Count; i++)
                if (clients[i] == id) return true;
            return false;
        }

        private void Receive(ulong sender, FastBufferReader reader)
        {
            if (!manager || !manager.IsListening || manager.ShutdownInProgress)
                return;

            bool host = manager.IsServer;
            Peer peer = null;
            // Ignore packets from clients outside the managed session and from
            // peers other than the server on the guest side.
            if (host ? !peers.TryGetValue(sender, out peer) || !peer.Connected :
                sender != NetworkManager.ServerClientId || guest == null ||
                !manager.IsConnectedClient || !shareManifest())
            {
                RejectPacket();
                return;
            }

            int length = reader.Length - reader.Position;
            if (length < Protocol.MinBytes || length > Protocol.MaxBytes)
            {
                RejectPacket();
                return;
            }
            int bodyLength = length - Protocol.MinBytes;
            var header = new byte[Protocol.MinBytes];
            try
            {
                reader.ReadBytesSafe(ref header, header.Length);
            }
            catch (OverflowException)
            {
                RejectPacket();
                return;
            }
            if (!Protocol.ReadHeader(header, bodyLength, out var type, out var challenge))
            {
                RejectPacket();
                return;
            }
            ResearchMode.Record("network", "protocol-receive", a: length, tag: MessageTag(type));

            double now = Time.realtimeSinceStartupAsDouble;
            if (!host && type == Protocol.Message.Probe)
            {
                ReceiveProbe(challenge, now);
                return;
            }

            if (!(host && type == Protocol.Message.Proof && peer.Exchange.ExpectsProof(challenge, now) ||
                  !host && type == Protocol.Message.Result && guest.ExpectsResult(challenge, now)))
            {
                RejectPacket();
                return;
            }
            var body = new byte[bodyLength];
            try
            {
                if (bodyLength != 0)
                    reader.ReadBytesSafe(ref body, bodyLength);
            }
            catch (OverflowException)
            {
                RejectPacket();
                return;
            }
            if (host)
                ReceiveProof(sender, peer, challenge, body, now);
            else
                ReceiveResult(challenge, body, now);
        }

        private void ReceiveProbe(Protocol.Challenge challenge, double now)
        {
            if (!guest.AcceptProbe(challenge, now))
            {
                RejectPacket();
                return;
            }
            byte[] proof = SessionPolicy.Build(Protocol.NativeHeader, policy());
            if (Send(NetworkManager.ServerClientId, Protocol.Message.Proof, challenge, proof))
            {
                replies++;
                dirtyAudit = true;
            }
        }

        private void ReceiveProof(ulong client, Peer peer, Protocol.Challenge challenge, byte[] body, double now)
        {
            var host = policy();
            if (host?.Enforce != true || !peer.Exchange.AcceptProof(challenge, now))
            {
                RejectPacket();
                return;
            }
            var decision = SessionPolicy.Check(body, host);
            if (peer.ResearchProbeAt > 0 && peer.ResearchGeneration != 0 &&
                peer.ResearchGeneration == ResearchMode.Generation)
            {
                ResearchMode.Record("network", "proof-rtt", a: (long)((now - peer.ResearchProbeAt) * 1000000),
                    b: decision.Issues?.Length ?? 0, c: decision.Extras?.Length ?? 0,
                    tag: decision.Approved ? "matched" : "difference");
            }
            peer.ResearchProbeAt = 0;
            peer.Warning = decision.Approved ? null : decision;
            SetExtras(peer, decision.Extras);
            if (decision.Approved) matched++;
            else drift++;
            dirtyAudit = true;
            byte[] reason = decision.Approved ? Array.Empty<byte>() :
                Encoding.ASCII.GetBytes(SessionPolicy.FormatReason(decision));
            Send(client, Protocol.Message.Result, challenge, reason);
            PublishHost();
        }

        private void ReceiveResult(Protocol.Challenge challenge, byte[] body, double now)
        {
            var warning = body.Length == 0 ? null : SessionPolicy.ParseReason(Encoding.ASCII.GetString(body));
            if ((body.Length != 0 && warning == null) || !guest.AcceptResult(challenge, now))
            {
                RejectPacket();
                return;
            }
            guestNoticeExpires = now + Protocol.NoticeSeconds;
            Publish(false, warning);
        }

        private bool Send(ulong target, Protocol.Message type, Protocol.Challenge challenge, byte[] body)
        {
            try
            {
                byte[] bytes = Protocol.Encode(type, challenge, body);
                using var writer = new FastBufferWriter(bytes.Length, Allocator.Temp);
                writer.WriteBytesSafe(bytes);
                messages.SendNamedMessage(MessageName, target, writer, NetworkDelivery.ReliableFragmentedSequenced);
                ResearchMode.Record("network", "protocol-send", a: bytes.Length, tag: MessageTag(type));
                return true;
            }
            catch (Exception error)
            {
                ResearchMode.Failure("protocol-send", error);
                sendErrors++;
                dirtyAudit = true;
                return false;
            }
        }

        private static string MessageTag(Protocol.Message type) => type switch
        {
            Protocol.Message.Probe => "probe",
            Protocol.Message.Proof => "proof",
            Protocol.Message.Result => "result",
            _ => "unknown"
        };

        private void PeerDisconnected(ulong client)
        {
            // The network manager's local disconnect ends guest sharing immediately.
            if (manager.IsServer)
            {
                if (peers.Remove(client))
                {
                    ResearchMode.Record("network", "peer-disconnected", a: peers.Count, tag: "host");
                    dirtyExtras = true;
                    PublishHost();
                }
            }
            else if (client == manager.LocalClientId || client == NetworkManager.ServerClientId)
            {
                ResearchMode.Record("network", "peer-disconnected", tag: "guest");
                guest = null;
                Publish(false, null);
            }
        }

        private void PublishHost()
        {
            PublishExtras();
            foreach (Peer peer in peers.Values)
            {
                if (peer.Warning == null)
                    continue;
                Publish(true, peer.Warning);
                return;
            }
            Publish(true, null);
        }

        private void SetExtras(Peer peer, SessionIssue[] extras)
        {
            if ((peer.Extras?.Length ?? 0) == 0 && (extras?.Length ?? 0) == 0)
                return;
            peer.Extras = extras;
            dirtyExtras = true;
        }

        private void PublishExtras()
        {
            if (!dirtyExtras)
                return;
            dirtyExtras = false;
            var shown = new List<SessionIssue>();
            var seen = new HashSet<(string Id, string Version, string Hash)>();
            int omitted = 0;
            foreach (var peer in peers.Values)
            {
                if (!peer.Connected || peer.Extras == null)
                    continue;
                foreach (var issue in peer.Extras)
                {
                    if (!seen.Add((issue.Id.ToUpperInvariant(), issue.Actual, issue.Expected)))
                        continue;
                    if (shown.Count < ExtrasLimit) shown.Add(issue);
                    else omitted++;
                }
            }
            HostExtras = shown.ToArray();
            if (extrasOmitted != omitted)
            {
                extrasOmitted = omitted;
                dirtyAudit = true;
            }
        }

        private void Publish(bool host, SessionDecision decision)
        {
            string next = decision == null ? null : SessionPolicy.FormatReason(decision);
            string previous = host ? lastHostWarning : lastGuestWarning;
            if (string.Equals(next, previous, StringComparison.Ordinal))
                return;
            if (host) lastHostWarning = next;
            else lastGuestWarning = next;
            if (next == null) resolved++;
            else notices++;
            dirtyAudit = true;
            onStatus(host, decision);
        }

        private static SessionDecision Unavailable() => new SessionDecision
        {
            Issues = new[] { new SessionIssue { Kind = "inventory", Id = "", Expected = "", Actual = "" } }
        };

        private void RejectPacket()
        {
            rejected++;
            ResearchMode.Record("network", "protocol-discard", a: rejected);
            dirtyAudit = true;
        }

        private void Audit(double now)
        {
            if (!dirtyAudit || now < nextAudit)
                return;
            dirtyAudit = false;
            nextAudit = now + 30;
            log.LogInfo($"Runtime compatibility admitted={admitted} active={peers.Count} enrollmentDropped={enrollmentDropped} " +
                $"probes={probes} replies={replies} matched={matched} differences={drift} unconfirmed={timeouts} " +
                $"discarded={rejected} sendErrors={sendErrors} notices={notices} resolved={resolved} " +
                $"extras={HostExtras.Length} extrasOmitted={extrasOmitted}.");
        }

        internal void Reset()
        {
            if (messages != null)
            {
                messages.UnregisterNamedMessageHandler(MessageName);
                if (manager)
                    manager.OnClientDisconnectCallback -= PeerDisconnected;
            }
            messages = null;
            manager = null;
            guest = null;
            guestNoticeExpires = 0;
            nextHostPoll = 0;
            peers.Clear();
            HostExtras = Array.Empty<SessionIssue>();
            dirtyExtras = false;
            extrasOmitted = 0;
            Publish(true, null);
            Publish(false, null);
        }

        public void Dispose()
        {
            if (disposed)
                return;
            Reset();
            Audit(double.MaxValue);
            disposed = true;
        }
    }
}
