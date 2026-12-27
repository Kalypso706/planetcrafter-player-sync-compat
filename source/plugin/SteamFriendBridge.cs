using System;
using System.Collections.Generic;
using System.Linq;
using System.Runtime.InteropServices;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Configuration;
using BepInEx.Logging;
using SpaceCraft;
using Steamworks;
using UnityEngine;
using static PlanetCrafterPlayerSync.SteamFriendProtocol;

namespace PlanetCrafterPlayerSync
{
    internal sealed class SteamFriendBridge : IDisposable
    {
        private const int MaxNativePeers = 24;
        private const int MaxFriendsToScan = 2048;
        private const int FriendsPerFrame = 12;
        private readonly ConfigEntry<bool> enabled;
        private readonly ManualLogSource log;
        private readonly string session;
        private readonly CancellationTokenSource stop = new CancellationTokenSource();
        private readonly Dictionary<ulong, float> peers = new Dictionary<ulong, float>();
        private readonly IntPtr[] receiveBuffer = new IntPtr[1];
        private readonly List<Friend> scanning = new List<Friend>();
        private Callback<SteamNetworkingMessagesSessionRequest_t> sessionRequest;
        private Task<SteamFriendPollResult> worker;
        private readonly SteamFriendPollSchedule schedule = new SteamFriendPollSchedule();
        private readonly int[] pollOutcomes = new int[(int)SteamFriendPollOutcome.Unexpected + 1];
        private Request sent;
        private Frame incoming;
        private Decision decision;
        private string ack;
        private Friend[] roster = Array.Empty<Friend>();
        private Prompt prompt;
        private ulong self;
        private ulong pendingDisable;
        private ulong announcedSelf;
        private int scanIndex, scanCount;
        private EFriendFlags scanFlags;
        private int immediateCount, lastListed = -1, lastVerified = -1, lastPlaying = -1;
        private float pollAfter, scanAfter, nativeAfter;
        private bool available, nativeError, pollDelayCounted;
        private int accepted, received, transmitted, dropped, polls, failed, stalled;
        private string selection;
        private bool shareLive, shareRelay;
        private string note = "";

        internal SteamFriendBridge(ConfigFile config, string session, ManualLogSource log)
        {
            this.session = session;
            this.log = log;
            enabled = config.Bind("Steam Friends", "Enabled", false,
                "Allow Steam Friends support requests through Player Sync. Each session requires your approval.");
        }

        private bool PromptVisible => enabled.Value && prompt != null && prompt.expires > DateTimeOffset.UtcNow.ToUnixTimeSeconds();
        internal bool HasIncoming => PromptVisible && !prompt.active && !prompt.outgoing && decision == null;

        internal void Tick()
        {
            var now = Time.realtimeSinceStartup;
            if (enabled.Value && now >= nativeAfter)
            {
                nativeAfter = now + 1f;
                UpdateNative();
            }
            if (!enabled.Value && self != 0)
                LoseNative();
            if (available && enabled.Value)
                ReadFriendSlice(now);

            if (worker != null)
            {
                if (!worker.IsCompleted)
                {
                    if (!pollDelayCounted && now >= pollAfter)
                    {
                        stalled++;
                        pollDelayCounted = true;
                    }
                    return;
                }
                CompletePoll(now);
            }
            if (now < pollAfter || (self == 0 && pendingDisable == 0))
                return;
            pollAfter = now + SteamFriendPollSchedule.NormalSeconds;
            bool online = enabled.Value && available && pendingDisable == 0;
            if (online && incoming == null && !schedule.LastKnownUnsupported) incoming = Receive();
            if (online && incoming != null && !IsFriend(incoming.peer))
            {
                dropped++;
                incoming = null;
            }
            var friends = online ? CurrentRoster() : Array.Empty<Friend>();
            // A native API failure during the scan or receive can clear the Steam identity.
            online = available && enabled.Value && pendingDisable == 0;
            if (!online && pendingDisable == 0) return;
            sent = new Request
            {
                session = session,
                self = SteamId(online ? self : pendingDisable),
                enabled = online,
                friends = online ? friends : Array.Empty<Friend>(),
                rx = online && incoming != null ? new[] { incoming } : Array.Empty<Frame>(),
                ack = online && ack != null ? new[] { ack } : Array.Empty<string>(),
                decision = online ? decision : null
            };
            var request = sent;
            var token = stop.Token;
            polls++;
            pollDelayCounted = false;
            worker = Task.Run(() => SteamFriendDesktop.Poll(request, token), token);
        }

        private void UpdateNative()
        {
            try
            {
                bool ready = SteamNetworkBackend.IsAvailable() && SteamUser.BLoggedOn() &&
                    SteamUtils.GetAppID().m_AppId == Game;
                ulong id = ready ? SteamUser.GetSteamID().m_SteamID : 0;
                if (id == 0)
                {
                    if (self != 0) LoseNative();
                    return;
                }
                if (self != 0 && self != id) LoseNative();
                self = id;
                available = true;
                if (sessionRequest == null)
                    sessionRequest = Callback<SteamNetworkingMessagesSessionRequest_t>.Create(OnSessionRequest);
                SweepPeers();
                if (nativeError)
                    log.LogInfo("Steam Friends transport recovered. " + Counts());
                nativeError = false;
            }
            catch (Exception error) { NativeFailure(error); }
        }

        private void OnSessionRequest(SteamNetworkingMessagesSessionRequest_t data)
        {
            if (!enabled.Value || !available || schedule.LastKnownUnsupported) return;
            try
            {
                var identity = data.m_identityRemote;
                ulong peer = identity.GetSteamID64();
                if (!CanOpen(peer) || !SteamNetworkingMessages.AcceptSessionWithUser(ref identity))
                {
                    dropped++;
                    return;
                }
                peers[peer] = Time.realtimeSinceStartup;
                accepted++;
            }
            catch (Exception error) { NativeFailure(error); }
        }

        private bool IsFriend(ulong other) => other != 0 && other != self &&
            SteamFriends.GetFriendRelationship(new CSteamID(other)) == EFriendRelationship.k_EFriendRelationshipFriend;

        private bool IsFriend(string other)
        {
            try { return TrySteamId(other, out var id) && IsFriend(id); }
            catch (Exception error) { NativeFailure(error); return false; }
        }

        private bool CanOpen(ulong other) => IsFriend(other) &&
            (peers.ContainsKey(other) || peers.Count < MaxNativePeers);

        private static bool Playing(CSteamID id) =>
            SteamFriends.GetFriendGamePlayed(id, out var game) && game.m_gameID.AppID().m_AppId == Game;

        private Friend ReadFriend(CSteamID id)
        {
            if (!IsFriend(id.m_SteamID)) return null;
            return new Friend
            {
                id = SteamId(id.m_SteamID),
                name = DisplayName(SteamFriends.GetFriendPersonaName(id)),
                playing = Playing(id)
            };
        }

        private void ReadFriendSlice(float now)
        {
            if (now < scanAfter) return;
            try
            {
                if (scanIndex == 0)
                {
                    scanFlags = EFriendFlags.k_EFriendFlagImmediate;
                    immediateCount = SteamFriends.GetFriendCount(scanFlags);
                    // Some Steam sessions have no immediate roster during login.
                    // ReadFriend checks the current relationship before reading a name.
                    if (immediateCount <= 0) scanFlags = EFriendFlags.k_EFriendFlagAll;
                    scanCount = Mathf.Clamp(immediateCount > 0 ? immediateCount : SteamFriends.GetFriendCount(scanFlags), 0, MaxFriendsToScan);
                    scanning.Clear();
                }
                int end = Math.Min(scanCount, scanIndex + FriendsPerFrame);
                for (; scanIndex < end; scanIndex++)
                {
                    var friend = ReadFriend(SteamFriends.GetFriendByIndex(scanIndex, scanFlags));
                    if (friend != null) scanning.Add(friend);
                }
                if (scanIndex >= scanCount)
                {
                    roster = scanning.OrderByDescending(friend => friend.playing).Take(MaxRoster).ToArray();
                    int playing = roster.Count(friend => friend.playing);
                    if (lastListed != scanCount || lastVerified != roster.Length || lastPlaying != playing)
                    {
                        lastListed = scanCount;
                        lastVerified = roster.Length;
                        lastPlaying = playing;
                        log.LogInfo($"Steam Friends roster immediate={immediateCount} scanned={scanCount} verified={lastVerified} playing={playing}");
                    }
                    scanIndex = 0;
                    scanAfter = now + 4f;
                }
            }
            catch (Exception error) { NativeFailure(error); }
        }

        private Friend[] CurrentRoster()
        {
            if (!available) return Array.Empty<Friend>();
            var ids = new HashSet<string>();
            var friends = new List<Friend>(MaxRoster);
            try
            {
                foreach (var priority in new[] { prompt?.peer, incoming?.peer })
                {
                    if (!TrySteamId(priority, out var peer) || !ids.Add(priority)) continue;
                    var item = ReadFriend(new CSteamID(peer));
                    if (item != null) friends.Add(item);
                }
                foreach (var friend in roster)
                {
                    if (friends.Count == MaxRoster) break;
                    if (ids.Add(friend.id)) friends.Add(friend);
                }
            }
            catch (Exception error) { NativeFailure(error); }
            return friends.ToArray();
        }

        private Frame Receive()
        {
            try
            {
                if (SteamNetworkingMessages.ReceiveMessagesOnChannel(Channel, receiveBuffer, 1) != 1)
                    return null;
                IntPtr pointer = receiveBuffer[0];
                receiveBuffer[0] = IntPtr.Zero;
                if (pointer == IntPtr.Zero) return null;
                try
                {
                    var packet = SteamNetworkingMessage_t.FromIntPtr(pointer);
                    ulong peer = packet.m_identityPeer.GetSteamID64();
                    if (packet.m_nChannel != Channel || packet.m_cbSize < 1 || packet.m_cbSize > MaxWire ||
                        packet.m_pData == IntPtr.Zero || !CanOpen(peer))
                    {
                        dropped++;
                        return null;
                    }
                    var bytes = new byte[packet.m_cbSize];
                    Marshal.Copy(packet.m_pData, bytes, 0, bytes.Length);
                    peers[peer] = Time.realtimeSinceStartup;
                    received++;
                    return new Frame { peer = SteamId(peer), data = Convert.ToBase64String(bytes) };
                }
                finally { SteamNetworkingMessage_t.Release(pointer); }
            }
            catch (Exception error) { NativeFailure(error); return null; }
        }

        private void Send(Frame frame)
        {
            if (frame == null) return;
            try
            {
                if (string.IsNullOrEmpty(frame.id) || frame.id.Length > 100 ||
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
                        (uint)bytes.Length, Constants.k_nSteamNetworkingSend_ReliableNoNagle, Channel);
                    if (result == EResult.k_EResultOK)
                    {
                        peers[peer] = Time.realtimeSinceStartup;
                        ack = frame.id;
                        transmitted++;
                    }
                    else dropped++;
                }
                finally { pinned.Free(); }
            }
            catch (Exception error) { NativeFailure(error); }
        }

        private void CompletePoll(float now)
        {
            var finished = worker;
            var request = sent;
            worker = null;
            sent = null;
            SteamFriendPollResult result;
            if (finished.IsFaulted)
            {
                _ = finished.Exception;
                result = new SteamFriendPollResult(SteamFriendPollOutcome.Unexpected, mayHavePosted: true);
            }
            else if (finished.IsCanceled)
                result = new SteamFriendPollResult(SteamFriendPollOutcome.Cancelled);
            else
                result = finished.Result; // Tick only calls this once the task has completed.
            bool delivered = result.Outcome == SteamFriendPollOutcome.Delivered;
            if (result.MayHavePosted && request.enabled && TrySteamId(request.self, out ulong postedSelf))
            {
                // The desktop may have accepted a roster even if its response was lost.
                if (self == postedSelf && enabled.Value && available)
                    announcedSelf = postedSelf;
                else
                    pendingDisable = postedSelf;
            }
            pollOutcomes[(int)result.Outcome]++;
            var transition = schedule.Record(result.Outcome);
            if (!delivered)
            {
                prompt = null;
                note = "";
                if (result.Outcome != SteamFriendPollOutcome.Unsupported &&
                    result.Outcome != SteamFriendPollOutcome.Cancelled)
                    failed++;
                pollAfter = now + schedule.RetrySeconds;
                if (transition == SteamFriendPollTransition.Unsupported)
                    log.LogInfo("Open Repairs, then Remote support in the Player Sync desktop. " + Counts());
                if (transition == SteamFriendPollTransition.Warn)
                    log.LogWarning($"Steam Friends desktop poll failed repeatedly ({result.Outcome}). " + Counts());
                return;
            }
            if (transition == SteamFriendPollTransition.Recovered)
                log.LogInfo("Steam Friends desktop link available. " + Counts());
            if (!request.enabled)
            {
                if (SteamId(pendingDisable) == request.self) pendingDisable = 0;
                return;
            }
            if (!enabled.Value || !available || SteamId(self) != request.self || pendingDisable != 0)
                return;
            if (request.rx.Length != 0 && ReferenceEquals(incoming, request.rx[0])) incoming = null;
            if (request.ack.Length != 0 && ack == request.ack[0]) ack = null;
            bool cancelledLocally = decision != null && decision != request.decision &&
                (decision.action == "end" || decision.action == "decline");
            if (decision == request.decision) decision = null;
            var reply = result.Reply;
            prompt = reply.prompt != null && IsFriend(reply.prompt.peer) ? reply.prompt : null;
            note = reply.note ?? "";
            if (!cancelledLocally && available && reply.tx != null && reply.tx.Length == 1) Send(reply.tx[0]);
            if (reply.tx != null && reply.tx.Length > 1) dropped += reply.tx.Length;
            if (decision != null) pollAfter = 0;
        }

        private void NativeFailure(Exception error)
        {
            failed++;
            if (!nativeError)
                log.LogWarning("Steam Friends transport is unavailable (" + error.GetType().Name + "). " + Counts());
            nativeError = true;
            LoseNative();
        }

        private void SweepPeers()
        {
            var now = Time.realtimeSinceStartup;
            foreach (var peer in peers.Keys.ToArray())
            {
                if (IsFriend(peer) && now - peers[peer] < 120f) continue;
                CloseChannel(peer);
                peers.Remove(peer);
            }
        }

        private void CloseChannel(ulong peer)
        {
            try
            {
                var identity = new SteamNetworkingIdentity();
                identity.SetSteamID64(peer);
                SteamNetworkingMessages.CloseChannelWithUser(ref identity, Channel);
            }
            catch (Exception) { failed++; }
        }

        private void LoseNative()
        {
            available = false;
            if (announcedSelf != 0) pendingDisable = announcedSelf;
            announcedSelf = self = 0;
            foreach (var peer in peers.Keys) CloseChannel(peer);
            peers.Clear();
            sessionRequest?.Dispose();
            sessionRequest = null;
            roster = Array.Empty<Friend>();
            scanning.Clear();
            scanIndex = 0;
            scanAfter = 0;
            prompt = null;
            if (incoming != null || ack != null || decision != null) dropped++;
            incoming = null;
            ack = null;
            decision = null;
            pollAfter = 0;
        }

        private string ActivityCounts() =>
            $"requests={accepted} received={received} sent={transmitted} rejected_or_dropped={dropped} " +
            $"desktop_polls={polls} failures={failed} delayed_polls={stalled}";

        private string Counts() => ActivityCounts() + " " +
            $"delivered={PollCount(SteamFriendPollOutcome.Delivered)} unsupported={PollCount(SteamFriendPollOutcome.Unsupported)} " +
            $"timeout={PollCount(SteamFriendPollOutcome.Timeout)} connection={PollCount(SteamFriendPollOutcome.Connection)} " +
            $"rejected={PollCount(SteamFriendPollOutcome.Rejected)} invalid={PollCount(SteamFriendPollOutcome.InvalidResponse)} " +
            $"cancelled={PollCount(SteamFriendPollOutcome.Cancelled)} unexpected={PollCount(SteamFriendPollOutcome.Unexpected)} " +
            $"uncollected={(worker == null ? 0 : 1)}";

        private int PollCount(SteamFriendPollOutcome outcome) => pollOutcomes[(int)outcome];

        internal void Draw(GUIStyle style)
        {
            bool chosen = GUI.Toggle(new Rect(20, 54, 760, 26), enabled.Value, "Enable Steam Friends support sessions");
            if (chosen != enabled.Value)
            {
                enabled.Value = chosen;
                nativeAfter = pollAfter = 0;
                if (!chosen) LoseNative();
            }
            bool desktopUsesSupportCodes = schedule.Last == SteamFriendPollOutcome.Unsupported;
            string instructions = desktopUsesSupportCodes
                ? "Open Repairs, then Remote support in the Player Sync desktop."
                : "Select a Steam friend in the Player Sync desktop app. Both players keep the game and Player Sync open, then approve each support session.";
            GUI.Label(new Rect(20, 90, 800, 52), instructions, style);

            if (!PromptVisible)
            {
                string status = !enabled.Value ? "Steam Friends support is off." :
                    !available ? "Waiting for Steam and Planet Crafter." :
                    desktopUsesSupportCodes ? "This desktop pairs for support with a one-time code." :
                    schedule.ConsecutiveFailures != 0 ? "Retrying the Player Sync desktop connection." :
                    schedule.Last == SteamFriendPollOutcome.Waiting ? "Checking Steam Friends support in the Player Sync desktop." :
                    "Ready for a request. Open the desktop app to select a friend.";
                GUI.Label(new Rect(20, 155, 800, 65), status, style);
            }
            else
            {
                DrawSession(style, prompt);
            }
            if (note.Length > 0 && enabled.Value && available)
                GUI.Label(new Rect(20, 450, 800, 42), note, style);
            GUI.Label(new Rect(20, 493, 800, 32), ActivityCounts(), style);
        }

        private void DrawSession(GUIStyle style, Prompt current)
        {
            if (selection != current.invite)
            {
                selection = current.invite;
                shareLive = shareRelay = false;
            }
            string name = DisplayName(current.name);
            string title = current.active ? "Support session with " + name : current.outgoing ?
                "Waiting for " + name : "Support request from " + name;
            GUI.Label(new Rect(20, 150, 800, 34), title, style);
            GUI.Label(new Rect(20, 190, 800, 75),
                "Approval shares mod identifiers, versions and checksums, and recent redacted error summaries with this friend. The session ends when you turn it off or it expires.", style);
            bool previous = GUI.enabled;
            GUI.enabled = previous && decision == null;
            if (current.active || current.outgoing)
            {
                if (current.active)
                    GUI.Label(new Rect(20, 275, 800, 44),
                        $"Live errors {(current.live ? "on" : "off")}. Crash relay {(current.relay ? "on" : "off")}.", style);
                if (GUI.Button(new Rect(20, 365, 166, 32), current.active ? "End session" : "Cancel request"))
                    Choose(current, "end");
            }
            else
            {
                if (current.live)
                    shareLive = GUI.Toggle(new Rect(20, 274, 770, 24), shareLive, "Share new redacted error summaries while connected");
                if (current.relay)
                    shareRelay = GUI.Toggle(new Rect(20, 305, 770, 24), shareRelay, "Relay encrypted diagnostics on disconnect or exit for 10 minutes");
                if (GUI.Button(new Rect(20, 365, 166, 32), "Approve session")) Choose(current, "accept");
                if (GUI.Button(new Rect(199, 365, 145, 32), "Decline")) Choose(current, "decline");
            }
            GUI.enabled = previous;
        }

        private void Choose(Prompt current, string action)
        {
            decision = new Decision
            {
                invite = current.invite,
                action = action,
                live = action == "accept" && current.live && shareLive,
                relay = action == "accept" && current.relay && shareRelay
            };
            pollAfter = 0;
        }

        public void Dispose()
        {
            LoseNative();
            var pending = worker;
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
            if (polls != 0) log.LogInfo("Steam Friends bridge closed. " + Counts());
        }
    }
}
