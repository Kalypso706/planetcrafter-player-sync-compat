using System;
using System.Collections.Generic;
using System.Runtime.InteropServices;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Logging;
using SpaceCraft;
using Steamworks;
using UnityEngine;
using static PlanetCrafterPlayerSync.SteamFriendProtocol;
using static PlanetCrafterPlayerSync.SteamPlayProtocol;
using PlayReply = PlanetCrafterPlayerSync.SteamPlayProtocol.Reply;
using PlayRequest = PlanetCrafterPlayerSync.SteamPlayProtocol.Request;

namespace PlanetCrafterPlayerSync
{
    internal sealed class SteamPlayBridge : IDisposable
    {
        private readonly string session;
        private readonly ManualLogSource log;
        private readonly float expires;
        private readonly CancellationTokenSource stop = new CancellationTokenSource();
        private readonly HashSet<ulong> peers = new HashSet<ulong>();
        private readonly HashSet<ulong> scannedPeers = new HashSet<ulong>();
        private readonly List<Friend> scanning = new List<Friend>();
        private readonly IntPtr[] receiveBuffer = new IntPtr[1];
        private Callback<SteamNetworkingMessagesSessionRequest_t> sessionRequest;
        private Task<PlayReply> worker;
        private PlayRequest sent;
        private Frame incoming;
        private string ack;
        private Friend[] roster;
        private ulong self, boundSelf;
        private EFriendFlags scanFlags;
        private int scanIndex, scanCount;
        private float pollAfter, nativeAfter, scanAfter, leaseUntil;
        private bool finished, nativeError, desktopError, rosterError;
        private int polls, stalled, scans, incomplete, accepted, received, transmitted, dropped, failed;

        internal SteamPlayBridge(string session, ManualLogSource log)
        {
            this.session = session;
            this.log = log;
            expires = Time.realtimeSinceStartup + StartupWindow;
        }

        internal void Tick()
        {
            if (finished) return;
            float now = Time.realtimeSinceStartup;
            if (now >= expires)
            {
                Finish("window closed");
                return;
            }
            if (leaseUntil != 0 && now >= leaseUntil) Disarm();
            if (worker != null && worker.IsCompleted) CompletePoll(now);
            if (leaseUntil != 0)
            {
                if (now >= nativeAfter) RefreshIdentity(now);
                if (self != 0) ScanFriends(now);
            }
            if (now < pollAfter || finished) return;
            if (worker != null)
            {
                stalled++;
                pollAfter = now + 1f;
                return;
            }

            var request = new PlayRequest { session = session };
            if (Online)
            {
                incoming ??= Receive();
                // Native calls can disarm the transport. Check again before posting data.
                if (Online && incoming != null && !Eligible(incoming.peer))
                {
                    dropped++;
                    incoming = null;
                }
                if (Online)
                {
                    request.self = SteamId(self);
                    request.friends = roster;
                    request.rx = incoming == null ? Array.Empty<Frame>() : new[] { incoming };
                    request.ack = ack == null ? Array.Empty<string>() : new[] { ack };
                }
            }
            sent = request;
            pollAfter = now + (leaseUntil == 0 ? 3f : 0.75f);
            polls++;
            var token = stop.Token;
            worker = Task.Run(() => SteamFriendDesktop.PollPlay(request, token), token);
        }

        private bool Online => !finished && leaseUntil > Time.realtimeSinceStartup && self != 0 && roster != null;

        private void CompletePoll(float now)
        {
            var task = worker;
            var request = sent;
            worker = null;
            sent = null;
            if (task.IsFaulted || task.IsCanceled)
            {
                _ = task.Exception;
                DesktopFailure();
                return;
            }
            var reply = task.Result;
            if (reply?.ok != true)
            {
                DesktopFailure();
                return;
            }
            desktopError = false;
            if (!reply.armed)
            {
                Disarm();
                if (reply.tx?.Length > 0) dropped += reply.tx.Length;
                return;
            }

            bool previouslyArmed = leaseUntil != 0;
            leaseUntil = Math.Min(expires, now + 5f);
            if (!previouslyArmed)
            {
                pollAfter = 0;
                log.LogInfo("Steam Play sync armed. " + Counts());
            }
            if (request.IsBootstrap || !Online || request.self != SteamId(self))
            {
                if (reply.tx?.Length > 0) dropped += reply.tx.Length;
                return;
            }
            if (request.rx.Length != 0 && ReferenceEquals(incoming, request.rx[0])) incoming = null;
            if (request.ack.Length != 0 && ack == request.ack[0]) ack = null;
            if (reply.tx?.Length == 1) Send(reply.tx[0]);
            else if (reply.tx?.Length > 1) dropped += reply.tx.Length;
        }

        private void RefreshIdentity(float now)
        {
            nativeAfter = now + 1f;
            try
            {
                bool available = SteamNetworkBackend.IsAvailable() && SteamUser.BLoggedOn() &&
                    SteamUtils.GetAppID().m_AppId == Game;
                ulong id = available ? SteamUser.GetSteamID().m_SteamID : 0;
                if (id == 0)
                {
                    if (self != 0) Disarm();
                    return;
                }
                if (boundSelf != 0 && id != boundSelf)
                {
                    Finish("Steam account changed");
                    return;
                }
                boundSelf = self = id;
                if (sessionRequest == null)
                    sessionRequest = Callback<SteamNetworkingMessagesSessionRequest_t>.Create(OnSessionRequest);
                nativeError = false;
            }
            catch (Exception error) { NativeFailure(error); }
        }

        private void ScanFriends(float now)
        {
            if (now < scanAfter) return;
            try
            {
                if (scanIndex == 0)
                {
                    scanFlags = EFriendFlags.k_EFriendFlagImmediate;
                    scanCount = SteamFriends.GetFriendCount(scanFlags);
                    if (scanCount <= 0)
                    {
                        scanFlags = EFriendFlags.k_EFriendFlagAll;
                        scanCount = SteamFriends.GetFriendCount(scanFlags);
                    }
                    scanning.Clear();
                    scannedPeers.Clear();
                    if (scanCount < 0 || scanCount > MaxFriendsToScan)
                    {
                        CompleteScan(now, false);
                        return;
                    }
                }
                int end = Math.Min(scanCount, scanIndex + FriendsPerFrame);
                for (; scanIndex < end; scanIndex++)
                {
                    var ally = SteamFriends.GetFriendByIndex(scanIndex, scanFlags);
                    ulong id = ally.m_SteamID;
                    if (!Eligible(id) || !scannedPeers.Add(id)) continue;
                    scanning.Add(new Friend { id = SteamId(id), name = DisplayName(SteamFriends.GetFriendPersonaName(ally)), playing = true });
                    if (scanning.Count > MaxRoster)
                    {
                        CompleteScan(now, false);
                        return;
                    }
                }
                if (scanIndex == scanCount)
                    CompleteScan(now, CompleteRoster(SteamFriends.GetFriendCount(scanFlags), scanIndex, scanning.Count));
            }
            catch (Exception error) { NativeFailure(error); }
        }

        private void CompleteScan(float now, bool complete)
        {
            scans++;
            if (!complete)
            {
                incomplete++;
                if (!rosterError) log.LogWarning("Steam Play sync could not verify a complete playing-friend roster. " + Counts());
            }
            rosterError = !complete;
            roster = complete ? scanning.ToArray() : null;
            scanIndex = 0;
            scanAfter = now + 4f;
        }

        private bool Eligible(ulong peer)
        {
            if (peer == 0 || peer == self || self == 0) return false;
            var id = new CSteamID(peer);
            return AllowedPeer(self, peer,
                SteamFriends.GetFriendRelationship(id) == EFriendRelationship.k_EFriendRelationshipFriend,
                SteamFriends.GetFriendGamePlayed(id, out var game) && game.m_gameID.AppID().m_AppId == Game);
        }

        private bool CanOpen(ulong peer) => Online && Eligible(peer) &&
            (peers.Contains(peer) || peers.Count < MaxNativePeers);

        private bool Eligible(string value)
        {
            try { return TrySteamId(value, out var id) && Eligible(id); }
            catch (Exception error) { NativeFailure(error); return false; }
        }

        private void OnSessionRequest(SteamNetworkingMessagesSessionRequest_t data)
        {
            if (!Online) return;
            try
            {
                var identity = data.m_identityRemote;
                ulong peer = identity.GetSteamID64();
                // Steam accepts an underlying session for the peer. Only the
                // gameplay channel below is read or written by this transport.
                if (!CanOpen(peer) || !SteamNetworkingMessages.AcceptSessionWithUser(ref identity))
                {
                    dropped++;
                    return;
                }
                peers.Add(peer);
                accepted++;
            }
            catch (Exception error) { NativeFailure(error); }
        }

        private Frame Receive()
        {
            try
            {
                if (SteamNetworkingMessages.ReceiveMessagesOnChannel(PlayChannel, receiveBuffer, 1) != 1)
                    return null;
                IntPtr pointer = receiveBuffer[0];
                receiveBuffer[0] = IntPtr.Zero;
                if (pointer == IntPtr.Zero)
                {
                    dropped++;
                    return null;
                }
                try
                {
                    var packet = SteamNetworkingMessage_t.FromIntPtr(pointer);
                    ulong peer = packet.m_identityPeer.GetSteamID64();
                    if (packet.m_nChannel != PlayChannel || packet.m_cbSize < 1 || packet.m_cbSize > MaxWire ||
                        packet.m_pData == IntPtr.Zero || !CanOpen(peer))
                    {
                        dropped++;
                        return null;
                    }
                    var bytes = new byte[packet.m_cbSize];
                    Marshal.Copy(packet.m_pData, bytes, 0, bytes.Length);
                    peers.Add(peer);
                    received++;
                    return new Frame { peer = SteamId(peer), data = Convert.ToBase64String(bytes) };
                }
                finally { SteamNetworkingMessage_t.Release(pointer); }
            }
            catch (Exception error) { NativeFailure(error); return null; }
        }

        private void Send(Frame frame)
        {
            try
            {
                if (frame == null || string.IsNullOrEmpty(frame.id) || frame.id.Length > 100 ||
                    !TrySteamId(frame.peer, out var peer) || !CanOpen(peer) || !TryBytes(frame.data, out var bytes))
                {
                    dropped++;
                    return;
                }
                var identity = new SteamNetworkingIdentity();
                identity.SetSteamID64(peer);
                var pinned = GCHandle.Alloc(bytes, GCHandleType.Pinned);
                try
                {
                    var result = SteamNetworkingMessages.SendMessageToUser(ref identity, pinned.AddrOfPinnedObject(),
                        (uint)bytes.Length, Constants.k_nSteamNetworkingSend_ReliableNoNagle, PlayChannel);
                    if (result != EResult.k_EResultOK)
                    {
                        dropped++;
                        return;
                    }
                    peers.Add(peer);
                    ack = frame.id;
                    transmitted++;
                }
                finally { pinned.Free(); }
            }
            catch (Exception error) { NativeFailure(error); }
        }

        private void Disarm()
        {
            leaseUntil = 0;
            self = 0;
            sessionRequest?.Dispose();
            sessionRequest = null;
            foreach (ulong peer in peers)
            {
                try
                {
                    var identity = new SteamNetworkingIdentity();
                    identity.SetSteamID64(peer);
                    SteamNetworkingMessages.CloseChannelWithUser(ref identity, PlayChannel);
                }
                catch (Exception) { failed++; }
            }
            peers.Clear();
            scanning.Clear();
            scannedPeers.Clear();
            roster = null;
            scanIndex = 0;
            scanAfter = nativeAfter = 0;
            if (incoming != null || ack != null) dropped++;
            incoming = null;
            ack = null;
        }

        private void DesktopFailure()
        {
            failed++;
            if (!desktopError && leaseUntil != 0)
                log.LogWarning("Steam Play sync lost contact with the desktop. " + Counts());
            desktopError = true;
            pollAfter = Time.realtimeSinceStartup + 3f;
            Disarm();
        }

        private void NativeFailure(Exception error)
        {
            failed++;
            if (!nativeError)
                log.LogWarning("Steam Play sync transport is unavailable (" + error.GetType().Name + "). " + Counts());
            nativeError = true;
            Disarm();
            pollAfter = Time.realtimeSinceStartup + 3f;
        }

        private string Counts() =>
            $"desktop_polls={polls} delayed_polls={stalled} scans={scans} incomplete_scans={incomplete} " +
            $"requests={accepted} received={received} sent={transmitted} rejected_or_dropped={dropped} failures={failed}";

        private void Finish(string reason)
        {
            if (finished) return;
            finished = true;
            Disarm();
            var pending = worker;
            worker = null;
            sent = null;
            _ = Task.Run(async () =>
            {
                try
                {
                    stop.Cancel();
                    if (pending != null) await pending.ConfigureAwait(false);
                }
                catch (Exception) { /* The bridge is closing and the poll has no consumer. */ }
                finally { stop.Dispose(); }
            });
            if (boundSelf != 0 || polls != 0)
                log.LogInfo("Steam Play sync " + reason + ". " + Counts());
        }

        public void Dispose() => Finish("bridge closed");
    }
}
