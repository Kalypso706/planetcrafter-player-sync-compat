using System;
using System.Collections.Generic;
using System.Linq;
using System.Reflection;
using System.Runtime.InteropServices;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using Steamworks;
using Unity.Netcode;
using UnityEngine;
using UnityEngine.SceneManagement;
using Request = PlanetCrafterPlayerSync.SteamInviteContext.Request;
using static PlanetCrafterPlayerSync.SteamFriendProtocol;

namespace PlanetCrafterPlayerSync
{
    internal sealed class SteamInviteBridge : IDisposable
    {
        private const int Channel = 0x5055;
        private const int MaxPeers = 16;
        private const int MaxFrame = 1536;
        private const int MaxCancellations = 16;
        private static SteamInviteBridge active;
        private readonly Harmony harmony = new Harmony("local.planetcrafter.playersync.steaminvite");
        private readonly SteamInvitePolicy gate = new SteamInvitePolicy();
        private readonly SteamInvitePolicy.Candidate nativeCandidate = new SteamInvitePolicy.Candidate();
        private readonly SteamInvitePolicy.SendBackoff sendBackoff = new SteamInvitePolicy.SendBackoff();
        private readonly SteamInviteSettings settings;
        private readonly SessionInventory inventory;
        private readonly Func<ModDiagnosticsCapture> captureForIncidents;
        private readonly ManualLogSource log;
        private readonly string session;
        private readonly CancellationTokenSource stop = new CancellationTokenSource();
        private readonly IntPtr[] buffer = new IntPtr[1];
        private readonly HashSet<ulong> channels = new HashSet<ulong>();
        private readonly Queue<string> cancellations = new Queue<string>();
        private readonly MethodInfo warmJoin, nativeJoin;
        private readonly FieldInfo connection, introScene;
        private Callback<SteamNetworkingMessagesSessionRequest_t> sessionRequest;
        private Task<Reply> worker;
        private ModDiagnosticsCapture pollDiagnostics;
        private float pollStarted;
        private bool pollStallReported;
        private Request sent;
        private SteamRichPresence pendingInstance, authorizedInstance;
        private GameRichPresenceJoinRequested_t? pendingCallback;
        private SteamRichPresence candidateInstance;
        private GameRichPresenceJoinRequested_t? candidateCallback;
        private Frame incoming;
        private string ack, applied, approvedTarget, approvedSettingsNonce;
        private string recordedNativeFailure, preparedJoin;
        private string resumedTarget, resumedTicket;
        private string[] approvedHashes;
        private ulong self, boundSelf;
        private float pollAfter, nativeAfter, leaseUntil, noticeUntil, statusAfter, settingsAfter, duplicateUntil;
        private float suggestionsNoticeUntil;
        private readonly float launchReadUntil = Time.realtimeSinceStartup + SteamInvitePolicy.StartupCommandSeconds;
        private bool launchReadComplete, suppressStartupInvite, discardInviteReply;
        private bool hostActive, started, disposed, replayWarm, desktopFailed, nativeFailed;
        private bool resumeNeedsMenu;
        private bool resumeNeedsShare;
        private bool desktopUpgradeRequired;
        private string notice, suggestionsRevision;
        private int suggestionsPending, suggestionNotices;
        private bool suggestionsDeferred;
        private int held, resumed, expired, canceled, accepted, received, transmitted, dropped, polls, stalled, failures;
        private int resumeDeferred;
        private int proofDenied, scopeDenied, senderDenied, inventoryDenied;
        private int independentStarts, staleReplies, cancellationOverflow;
        private int candidates, candidateExpired, candidateDropped, launchRecovered, preparedJoins;
        private int sendInvalid, sendDenied, sendThrottled, sendRejected, sendLastResult;
        private int sendDisconnected, sendConnectFailed, sendReconnectAttempts, sendReconnects, sendReconnectFailed, sendReconnectDenied;

        internal sealed class Reply
        {
            public int protocol;
            public bool ok = false;
            public bool armed = false;
            public bool hostActive = false;
            public Frame[] tx = null;
            public SteamInvitePolicy.Decision decision = null;
            public SteamInviteSettingsCommand settings = null;
            public string preparedJoin = null, preparedConnect = null;
            public int suggestionsPending;
            public string suggestionsRevision;
            public bool suggestionsDeferred;
        }

        internal SteamInviteBridge(string session, SessionInventory inventory, ManualLogSource log,
            Func<ModDiagnosticsCapture> captureForIncidents)
        {
            this.session = session;
            this.inventory = inventory;
            this.log = log;
            preparedJoin = SteamInvitePolicy.PreparedJoinFromArguments(Environment.GetCommandLineArgs());
            settings = new SteamInviteSettings(inventory, log);
            this.captureForIncidents = captureForIncidents;
            const BindingFlags instance = BindingFlags.Instance | BindingFlags.NonPublic;
            var type = typeof(SteamRichPresence);
            try
            {
                warmJoin = type.GetMethod("OnGameRichPresenceJoinRequested", instance,
                    null, new[] { typeof(GameRichPresenceJoinRequested_t) }, null);
                nativeJoin = type.GetMethod("JoinFriend", instance, null, Type.EmptyTypes, null);
                connection = type.GetField("_currentConnectionString", instance);
                introScene = type.GetField("_introSceneName", instance);
                if (active != null || warmJoin?.ReturnType != typeof(void) || nativeJoin?.ReturnType != typeof(void) ||
                    connection?.FieldType != typeof(string) || introScene?.FieldType != typeof(string))
                    throw new InvalidOperationException("Unexpected Steam rich presence signature.");
                harmony.Patch(warmJoin, prefix: Hook(nameof(WarmPrefix)));
                harmony.Patch(nativeJoin, prefix: Hook(nameof(NativePrefix)), postfix: Hook(nameof(NativePostfix)),
                    finalizer: Hook(nameof(NativeFinalizer)));
                started = true;
                active = this;
                log.LogInfo("Player Sync Steam invitation hooks installed.");
            }
            catch (Exception error)
            {
                RecordIncident(captureForIncidents(), "hookInstall", error.GetType().Name);
                harmony.UnpatchSelf();
                failures++;
                log.LogWarning("Steam invitation hooks could not be installed (" + error.GetType().Name + "). " + Counts());
            }
        }

        private static HarmonyMethod Hook(string name) =>
            new HarmonyMethod(typeof(SteamInviteBridge).GetMethod(name, BindingFlags.Static | BindingFlags.NonPublic))
            { priority = Priority.First };

        private static bool WarmPrefix(SteamRichPresence __instance, GameRichPresenceJoinRequested_t __0)
        {
            var bridge = active;
            if (bridge == null) return true;
            try
            {
                if (!GamePlatform.IsSteam) return true;
                string connect = __0.m_rgchConnect;
                ulong peer = __0.m_steamIDFriend.m_SteamID;
                var allowed = bridge.gate.Authorized;
                if (bridge.replayWarm)
                {
                    if (bridge.authorizedInstance == __instance && allowed != null &&
                        allowed.peer == SteamId(peer) && bridge.gate.CanConsume(connect, Time.realtimeSinceStartup, UtcSeconds()) &&
                        (!bridge.gate.AuthorizedRequiresShare || SessionNetwork.ManifestSharingEnabled()) &&
                        bridge.VerifyPeer(connect, allowed.peer))
                        return true;
                    bridge.DenyResume(ref bridge.scopeDenied, "warm-callback");
                    bridge.Cancel("The Steam invitation changed before joining.");
                    return false;
                }
                bridge.StageNative(__instance, connect, peer, __0);
            }
            catch (Exception error) { bridge.NativeFailure(error); }
            return false;
        }

        private static bool NativePrefix(SteamRichPresence __instance, out string __state)
        {
            __state = null;
            var bridge = active;
            if (bridge == null) return true;
            try
            {
                if (!GamePlatform.IsSteam) return true;
                string target = (string)bridge.connection.GetValue(__instance);
                var authorized = bridge.gate.Authorized;
                float now = Time.realtimeSinceStartup;
                if (authorized != null)
                {
                    long utc = UtcSeconds();
                    if (bridge.authorizedInstance != __instance || authorized.connect != target)
                        bridge.DenyResume(ref bridge.scopeDenied, "native-target");
                    else if (!bridge.gate.CanConsume(target, now, utc))
                        bridge.DenyResume(ref bridge.proofDenied, "native-proof-expired");
                    else if (!bridge.VerifyPeer(target, authorized.peer))
                        bridge.DenyResume(ref bridge.senderDenied, "native-sender");
                    else if (bridge.gate.AuthorizedRequiresShare && !SessionNetwork.ManifestSharingEnabled())
                    {
                        bridge.DenyResume(ref bridge.inventoryDenied, "native-sharing-disabled");
                        bridge.Cancel("Enable sharing your mod inventory before joining this host.");
                    }
                    else if (!bridge.SameLoadedSet(bridge.approvedHashes))
                        bridge.DenyResume(ref bridge.inventoryDenied, "native-loaded-inventory");
                    else if ((bridge.approvedSettingsNonce != null && !bridge.OverlayNativeScope()) ||
                        !bridge.settings.BeginNative(authorized.id, bridge.approvedSettingsNonce, now, utc))
                        bridge.DenyResume(ref bridge.inventoryDenied, "native-settings");
                    else
                        __state = bridge.gate.Consume(target, now, utc);
                    if (__state != null)
                    {
                        bridge.suppressStartupInvite = true;
                        bridge.resumedTarget = target;
                        bridge.resumedTicket = __state;
                        bridge.duplicateUntil = now + 1f;
                        SessionNetwork.ExpectSteamAdmission(__state, target, now);
                        return true;
                    }
                    bridge.Cancel("The Steam invitation changed before joining.");
                }
                bridge.connection.SetValue(__instance, string.Empty);
                if (SteamInvitePolicy.ConnectionShape(target) && authorized == null)
                    bridge.StageNative(__instance, target, null, null);
                else if (SteamInvitePolicy.PreparedJoinID(target) == null)
                    bridge.dropped++;
            }
            catch (Exception error) { bridge.NativeFailure(error); }
            return false;
        }

        private static void NativePostfix(string __state, bool __runOriginal)
        {
            var bridge = active;
            if (bridge == null || __state == null) return;
            if (bridge.recordedNativeFailure == __state) return;
            if (!__runOriginal)
            {
                bridge.NativeJoinFailed(__state, null);
                return;
            }
            bridge.authorizedInstance = null;
            bridge.approvedHashes = null;
            bridge.approvedTarget = null;
            bridge.approvedSettingsNonce = null;
            bridge.applied = __state;
            bridge.resumed++;
            ResearchMode.Record("invite", "native-resume", a: bridge.resumed);
            bridge.SetNotice("Steam invitation passed to Planet Crafter.");
            bridge.log.LogInfo("Player Sync resumed the native Steam join. " + bridge.Counts());
        }

        private static void NativeFinalizer(string __state, Exception __exception)
        {
            if (__state != null && __exception != null) active?.NativeJoinFailed(__state, __exception);
        }

        private void NativeJoinFailed(string id, Exception error)
        {
            RecordNativeFailure(id, error);
            settings.Cancel(id);
            if (resumedTicket == id)
            {
                resumedTicket = resumedTarget = null;
                duplicateUntil = 0;
            }
            SessionNetwork.ClearSteamAdmission(id);
            failures++;
            ResearchMode.Record("invite", "native-failure", a: failures);
            if (applied == id) applied = null;
            QueueCancellation(id);
            ClearNativeTarget();
            SetNotice("Planet Crafter could not resume the Steam invitation.");
            Audit("The native Steam join failed or was skipped.");
        }

        private void RecordNativeFailure(string id, Exception error)
        {
            if (recordedNativeFailure == id) return;
            recordedNativeFailure = id;
            RecordIncident(captureForIncidents(), "nativeJoin", error?.GetBaseException().GetType().Name ?? "Skipped");
        }

        private static void RecordIncident(ModDiagnosticsCapture capture, string stage, string reason) =>
            capture?.RecordFailure(ModFailureCategory.SteamInvite, "PlanetCrafter Player Sync",
                PlayerSyncPlugin.PluginVersion, reason, stage);

        private bool StageNative(SteamRichPresence instance, string target, ulong? callbackPeer,
            GameRichPresenceJoinRequested_t? callback)
        {
            float now = Time.realtimeSinceStartup;
            if ((!callback.HasValue && suppressStartupInvite) || (target == resumedTarget && now < duplicateUntil) ||
                gate.Pending != null || gate.Authorized != null || nativeCandidate.Exists)
            {
                candidateDropped++;
                ResearchMode.Record("invite", "duplicate-callback", a: candidateDropped);
                return false;
            }
            if (!TryHost(target, out ulong host) ||
                !nativeCandidate.Stage(target, host, callbackPeer, boundSelf, now))
            {
                dropped++;
                DenyResume(ref senderDenied, "held-sender");
                SetNotice("Player Sync could not verify the Steam invitation sender.");
                Audit("Rejected a Steam invitation without a verified sender.");
                return false;
            }
            launchReadComplete = true;
            preparedJoin = null;
            candidates++;
            candidateInstance = instance;
            candidateCallback = callback;
            ResearchMode.Record("invite", "candidate", a: candidates, tag: callback.HasValue ? "running" : "startup");
            return true;
        }

        private void VerifyNativeCandidate(float now)
        {
            if (!nativeCandidate.Exists) return;
            if (!CurrentAccount()) return;
            if (!nativeCandidate.AcceptAccount(self))
            {
                DropNativeCandidate("The Steam account changed before the invitation could be verified.");
                return;
            }
            // Steam's friend/game state can arrive after the native callback.
            // Recheck it for the same account and exact canonical target.
            if (!VerifyPeer(nativeCandidate.Target, SteamId(nativeCandidate.Peer))) return;
            if (!candidateInstance)
                candidateInstance = UnityEngine.Object.FindFirstObjectByType<SteamRichPresence>();
            if (!candidateInstance || !gate.Hold(new SteamInvitePolicy.Ticket
                { id = Guid.NewGuid().ToString("N"), peer = SteamId(nativeCandidate.Peer), connect = nativeCandidate.Target }, now))
                return;
            pendingInstance = candidateInstance;
            pendingCallback = candidateCallback;
            ClearNativeCandidate();
            held++;
            ResearchMode.Record("invite", "held", a: held, tag: pendingCallback.HasValue ? "running" : "startup");
            inventory.RefreshForInvite();
            pollAfter = 0;
            Audit(pendingCallback.HasValue ? "Held a running-game Steam invitation." : "Held a startup Steam invitation.");
        }

        private void ReadStartupInvitation(float now)
        {
            if (!SteamInvitePolicy.CanReadStartupCommand(now, launchReadUntil, launchReadComplete, suppressStartupInvite) ||
                !CurrentAccount() || !IdleMenu(GameConfig.introSceneName)) return;
            var instance = UnityEngine.Object.FindFirstObjectByType<SteamRichPresence>();
            if (!instance) return;
            // The game normally reads this in Start, which can run before Steam
            // has initialized. Query the same bounded Steam API after login.
            int length = SteamApps.GetLaunchCommandLine(out string target, 1024);
            if (length <= 0) return;
            launchReadComplete = true;
            if (SteamInvitePolicy.PreparedJoinID(target) != null ||
                target?.StartsWith("+connect ", StringComparison.Ordinal) == true &&
                SteamInvitePolicy.PreparedJoinID(target.Substring(9)) != null) return;
            if (length >= 1024 || !SteamInvitePolicy.ConnectionShape(target))
            {
                DenyResume(ref scopeDenied, "launch-argument");
                return;
            }
            StageNative(instance, target, null, null);
            if (nativeCandidate.Exists)
            {
                launchRecovered++;
                ResearchMode.Record("invite", "launch-argument-recovered", a: launchRecovered);
            }
        }

        private void ClearNativeCandidate()
        {
            nativeCandidate.Clear();
            candidateInstance = null;
            candidateCallback = null;
        }

        private void DropNativeCandidate(string reason)
        {
            if (!nativeCandidate.Exists) return;
            ClearNativeCandidate();
            candidateDropped++;
            SetNotice(reason);
            Audit(reason);
        }

        internal void Tick(SessionNetwork sessionNetwork)
        {
            if (!started || disposed) return;
            float now = Time.realtimeSinceStartup;
            if (nativeCandidate.Expire(now))
            {
                ClearNativeCandidate();
                candidateExpired++;
                SetNotice("Steam could not verify that invitation in time.");
                ResearchMode.Record("invite", "candidate-expired", a: candidateExpired);
                Audit("An unverified Steam invitation expired.");
            }
            var timeout = gate.Expire(now);
            if (timeout != null)
            {
                RecordIncident(captureForIncidents(), "timeout", "Timeout");
                expired++;
                ResearchMode.Record("invite", "expired", a: expired);
                FinishCancel(timeout, "The Steam invitation expired.");
            }
            try
            {
                if (settings.Engaged && now >= settingsAfter)
                {
                    settingsAfter = now + 0.25f;
                    bool authorizedLoading = gate.Authorized != null && approvedSettingsNonce != null &&
                        OverlayNativeScope();
                    settings.Tick(gate.Pending ?? gate.Authorized, sessionNetwork?.InviteContext(self),
                        authorizedLoading || IdleMenu(GameConfig.introSceneName), NetworkManager.Singleton, now, UtcSeconds());
                }
                if (now >= nativeAfter)
                {
                    RefreshIdentity(now);
                    ReadStartupInvitation(now);
                    VerifyNativeCandidate(now);
                }
                if (leaseUntil != 0 && now >= leaseUntil) Disarm();
                if (worker?.IsCompleted == true) CompletePoll(now, sessionNetwork);
                if (self == 0 || now < pollAfter) return;
                if (worker != null)
                {
                    stalled++;
                    if (!pollStallReported && now - pollStarted >= 15f && pollDiagnostics != null &&
                        ReferenceEquals(pollDiagnostics, captureForIncidents()))
                    {
                        pollStallReported = true;
                        RecordIncident(pollDiagnostics, "stall", "Timeout");
                    }
                    pollAfter = now + 0.75f;
                    return;
                }
                var pending = gate.Pending;
                if (pending != null && !VerifyPeer(pending.connect, pending.peer))
                {
                    pending = null;
                }
                if (incoming != null && (!TrySteamId(incoming.peer, out ulong sender) || !CanOpen(sender)))
                {
                    incoming = null;
                    dropped++;
                }
                if (armed && (hostActive || pending != null)) incoming ??= Receive();
                var context = sessionNetwork?.InviteContext(self);
                var settingsProof = settings.Proof;
                var request = new Request
                {
                    session = session,
                    self = SteamId(self),
                    loaded = inventory.VerifiedInviteHashes,
                    pending = pending,
                    rx = incoming == null ? Array.Empty<Frame>() : new[] { incoming },
                    ack = One(ack),
                    applied = One(applied),
                    cancelled = One(cancellations.Count == 0 ? null : cancellations.Peek()),
                    preparedJoin = preparedJoin,
                    settingsCapable = settingsProof != null || settings.Capable,
                    settings = settingsProof
                };
                polls++;
                if (now >= statusAfter)
                {
                    statusAfter = now + 60f;
                    log.LogInfo("Player Sync Steam invitation status. " + Counts());
                    RecordResearchStatus();
                }
                sent = request;
                pollAfter = now + (armed ? 0.75f : 2f);
                // Keep automatic menu polling and ordinary Steam availability
                // out of bug reporting unless an invitation is in progress.
                pollDiagnostics = pending != null || preparedJoin != null || (hostActive && incoming != null)
                    ? captureForIncidents() : null;
                pollStarted = now;
                pollStallReported = false;
                var token = stop.Token;
                worker = Task.Run(() => SteamFriendDesktop.PollInvite(request, context, token), token);
            }
            catch (Exception error) { NativeFailure(error); }
        }

        private static string[] One(string id) => id == null ? Array.Empty<string>() : new[] { id };
        private static long UtcSeconds() => DateTimeOffset.UtcNow.ToUnixTimeSeconds();
        private bool armed => self != 0 && leaseUntil > Time.realtimeSinceStartup;

        private void RefreshIdentity(float now)
        {
            nativeAfter = now + 1f;
            bool available = SteamNetworkBackend.IsAvailable() && SteamUser.BLoggedOn() &&
                SteamUtils.GetAppID().m_AppId == Game;
            ulong id = available ? SteamUser.GetSteamID().m_SteamID : 0;
            if (id == 0 || boundSelf != 0 && boundSelf != id)
            {
                if (id != 0) DropNativeCandidate("The original Steam account is no longer active.");
                if (self != 0)
                {
                    Cancel("Lost the original Steam account.");
                    Disarm();
                }
                self = 0;
                return;
            }
            self = boundSelf = id;
            sessionRequest ??= Callback<SteamNetworkingMessagesSessionRequest_t>.Create(OnSessionRequest);
            nativeFailed = false;
        }

        private void CompletePoll(float now, SessionNetwork sessionNetwork)
        {
            var task = worker;
            var request = sent;
            bool superseded = discardInviteReply;
            discardInviteReply = false;
            var diagnostics = ReferenceEquals(pollDiagnostics, captureForIncidents()) ? pollDiagnostics : null;
            worker = null;
            sent = null;
            pollDiagnostics = null;
            if (task.Status != TaskStatus.RanToCompletion || task.Result?.ok != true)
            {
                desktopUpgradeRequired = task.Exception?.InnerException is SteamFriendPolling.DesktopUpgradeRequired;
                if (task.Status != TaskStatus.Canceled && !pollStallReported)
                    RecordIncident(diagnostics, "desktopPoll", desktopUpgradeRequired ? "UnsupportedDesktop" :
                        task.Exception?.GetBaseException().GetType().Name ?? "Unconfirmed");
                failures++;
                if (!desktopFailed && gate.Pending != null)
                    Audit("Player Sync desktop could not verify the held invitation.");
                desktopFailed = true;
                Disarm();
                pollAfter = now + 2f;
                return;
            }
            desktopFailed = false;
            desktopUpgradeRequired = false;
            var reply = task.Result;
            if (!reply.armed || request.self != SteamId(self) || request.session != session)
            {
                Disarm();
                if (reply.tx?.Length > 0) dropped += reply.tx.Length;
                return;
            }
            leaseUntil = now + 6f;
            if (hostActive != reply.hostActive) sendBackoff.Clear();
            hostActive = reply.hostActive;
            ObserveSuggestions(reply, now);
            if (request.rx.Length != 0 && ReferenceEquals(incoming, request.rx[0])) incoming = null;
            if (request.ack.Length != 0 && ack == request.ack[0]) ack = null;
            if (request.applied.Length != 0 && applied == request.applied[0]) applied = null;
            if (request.cancelled.Length != 0 && cancellations.Count != 0 &&
                cancellations.Peek() == request.cancelled[0]) cancellations.Dequeue();
            if (superseded)
            {
                if (reply.tx?.Length > 0) dropped += reply.tx.Length;
                if (staleReplies < int.MaxValue) staleReplies++;
                ResearchMode.Record("invite", "poll-superseded", a: staleReplies);
                CloseIdleChannels();
                return;
            }
            if (reply.settings != null && request.settingsCapable)
            {
                settings.Receive(reply.settings, request, gate.Pending, OverlayMenu(),
                    SessionNetwork.ManifestSharingEnabled(), now, UtcSeconds());
                settingsAfter = 0;
            }
            if (reply.tx?.Length == 1) Send(reply.tx[0], request, sessionNetwork, now);
            else if (reply.tx?.Length > 1) dropped += reply.tx.Length;
            if (reply.decision != null) Apply(reply.decision, request, now);
            ApplyPreparedJoin(reply, request);
            CloseIdleChannels();
        }

        private void ApplyPreparedJoin(Reply reply, Request request)
        {
            if (reply.preparedJoin == null) return;
            if (preparedJoin == null || preparedJoin != request.preparedJoin ||
                preparedJoin != reply.preparedJoin || !SteamInvitePolicy.ConnectionShape(reply.preparedConnect))
            {
                DenyResume(ref scopeDenied, "prepared-join");
                return;
            }
            if (suppressStartupInvite || gate.Pending != null || gate.Authorized != null || !OverlayMenu()) return;
            var instance = UnityEngine.Object.FindFirstObjectByType<SteamRichPresence>();
            if (!instance || !StageNative(instance, reply.preparedConnect, null, null)) return;
            if (preparedJoins < int.MaxValue) preparedJoins++;
            ResearchMode.Record("invite", "prepared-join", a: preparedJoins);
            Audit("Received the prepared Steam invitation.");
        }

        private void ObserveSuggestions(Reply reply, float now)
        {
            suggestionsDeferred = reply.suggestionsDeferred;
            if (reply.suggestionsPending <= 0 || reply.suggestionsRevision?.Length != 64)
            {
                suggestionsPending = 0;
                suggestionsRevision = null;
                suggestionsNoticeUntil = 0;
                return;
            }
            suggestionsPending = reply.suggestionsPending;
            if (suggestionsRevision == reply.suggestionsRevision) return;
            suggestionsRevision = reply.suggestionsRevision;
            suggestionsNoticeUntil = now + 10f;
            if (suggestionNotices < int.MaxValue) suggestionNotices++;
            ResearchMode.Record("suggestions", "notice", a: suggestionNotices, b: suggestionsPending);
            log.LogInfo($"Suggested Mods and Patches available in Player Sync. pending={suggestionsPending}");
        }

        internal string SuggestionsStatus =>
            leaseUntil <= Time.realtimeSinceStartup ? "Open the Player Sync desktop to check for suggestions." :
            suggestionsPending > 0 ? $"Suggestions awaiting review: {suggestionsPending}." :
            "There are no suggestions awaiting review.";

        private void Apply(SteamInvitePolicy.Decision decision, Request request, float now)
        {
            bool matching = gate.Matches(decision, now);
            long utc = UtcSeconds();
            if (decision.action == "cancel" && matching)
            {
                Cancel("Player Sync cancelled the Steam invitation.");
                return;
            }
            if (decision.action != "resume" || gate.Authorized != null) return;
            if (!SteamInvitePolicy.FreshProof(decision, utc))
            {
                DenyResume(ref proofDenied, "desktop-proof-expired");
                return;
            }
            if (!matching || !ReferenceEquals(request.pending, gate.Pending))
            {
                DenyResume(ref scopeDenied, "desktop-scope");
                return;
            }
            string target = gate.Pending.connect;
            if (!VerifyPeer(target, decision.peer))
            {
                DenyResume(ref senderDenied, "desktop-sender");
                return;
            }
            if (!SameLoadedSet(request.loaded))
            {
                DenyResume(ref inventoryDenied, "desktop-loaded-inventory");
                return;
            }
            if (decision.requireShare && !SessionNetwork.ManifestSharingEnabled())
            {
                if (!resumeNeedsShare)
                    DenyResume(ref inventoryDenied, "desktop-sharing-disabled");
                resumeNeedsShare = true;
                return;
            }
            var instance = pendingInstance ? pendingInstance : UnityEngine.Object.FindFirstObjectByType<SteamRichPresence>();
            if (!instance) return;
            if (!IdleMenu((string)introScene.GetValue(instance)))
            {
                if (!resumeNeedsMenu)
                {
                    resumeNeedsMenu = true;
                    if (resumeDeferred < int.MaxValue) resumeDeferred++;
                    ResearchMode.Record("invite", "resume-deferred", a: resumeDeferred, tag: "active-world");
                    Audit("Steam invitation is waiting for the player to return to the menu.");
                }
                return;
            }
            if ((decision.settingsNonce != null && !OverlayMenu()) ||
                !settings.CanResume(decision, request, gate.Pending, utc))
            {
                DenyResume(ref inventoryDenied, "desktop-settings");
                return;
            }
            if (!gate.Authorize(decision, now, utc))
            {
                DenyResume(ref scopeDenied, "desktop-replayed");
                return;
            }
            resumeNeedsMenu = false;
            resumeNeedsShare = false;
            approvedHashes = request.loaded;
            approvedSettingsNonce = decision.settingsNonce;
            authorizedInstance = instance;
            approvedTarget = target;
            var callback = pendingCallback;
            pendingCallback = null;
            pendingInstance = null;
            try
            {
                if (callback.HasValue)
                {
                    replayWarm = true;
                    warmJoin.Invoke(instance, new object[] { callback.Value });
                }
                else
                {
                    connection.SetValue(instance, target);
                    nativeJoin.Invoke(instance, null);
                }
            }
            catch (Exception error)
            {
                // Harmony may have already observed the same failure in its
                // finalizer before the reflection wrapper reached this catch.
                RecordNativeFailure(decision.id, error);
                Cancel("Planet Crafter could not resume the Steam invitation.");
                NativeFailure(error, recordIncident: false);
            }
            finally { replayWarm = false; }
        }

        private bool OverlayMenu() => !hostActive && !nativeCandidate.Exists && CurrentAccount() &&
            IdleMenu(GameConfig.introSceneName);

        // The exact authorized callback can finish later in the intro
        // scene. A loading flag alone does not establish a different world.
        private bool OverlayNativeScope() => !hostActive && !nativeCandidate.Exists && CurrentAccount() &&
            SceneManager.GetActiveScene().name == GameConfig.introSceneName && !ActiveNetwork();

        private bool SameLoadedSet(string[] expected)
        {
            string[] current = inventory.VerifiedInviteHashes;
            return expected != null && current != null && expected.SequenceEqual(current, StringComparer.Ordinal);
        }

        private static bool TryHost(string target, out ulong host)
        {
            host = 0;
            if (!SteamInvitePolicy.ConnectionShape(target)) return false;
            string prefix = target.Substring(0, target.Length - 4);
            host = EncodingHelpers.Decode(prefix);
            return host != 0 && EncodingHelpers.Encode(host) == prefix;
        }

        private bool VerifyPeer(string target, string peer)
        {
            return TrySteamId(peer, out ulong id) && TryHost(target, out ulong host) && id == host &&
                CurrentAccount() && IsPlayingFriend(id, self);
        }

        private bool CurrentAccount() => self != 0 && self == boundSelf && SteamUser.BLoggedOn() &&
            SteamUtils.GetAppID().m_AppId == Game && self == SteamUser.GetSteamID().m_SteamID;

        private static bool ActiveNetwork()
        {
            var manager = NetworkManager.Singleton;
            return manager &&
                (manager.IsListening || manager.ShutdownInProgress || manager.IsHost || manager.IsServer || manager.IsClient);
        }

        private static bool IdleMenu(string intro)
        {
            bool loading = SceneLoader.IsIntroLoading || (SceneLoader.Instance && SceneLoader.IsLoadingScene);
            return SteamInviteContext.CanResume(SceneManager.GetActiveScene().name == intro, loading, ActiveNetwork());
        }

        private static bool IsPlayingFriend(ulong peer, ulong local)
        {
            if (peer == 0 || local == 0 || peer == local) return false;
            var id = new CSteamID(peer);
            return SteamPlayProtocol.AllowedPeer(local, peer,
                SteamFriends.GetFriendRelationship(id) == EFriendRelationship.k_EFriendRelationshipFriend,
                SteamFriends.GetFriendGamePlayed(id, out var game) && game.m_gameID.AppID().m_AppId == Game);
        }

        private bool CanOpen(ulong peer)
        {
            string identity = SteamId(peer);
            return armed && (hostActive || gate.Pending?.peer == identity) &&
                (channels.Contains(peer) || channels.Count < MaxPeers) && CurrentAccount() && IsPlayingFriend(peer, self);
        }

        private void OnSessionRequest(SteamNetworkingMessagesSessionRequest_t data)
        {
            if (!armed || !hostActive && gate.Pending == null) return;
            try
            {
                var identity = data.m_identityRemote;
                ulong peer = identity.GetSteamID64();
                if (!CanOpen(peer) || !SteamNetworkingMessages.AcceptSessionWithUser(ref identity))
                {
                    dropped++;
                    return;
                }
                channels.Add(peer);
                accepted++;
            }
            catch (Exception error) { NativeFailure(error); }
        }

        private Frame Receive()
        {
            if (SteamNetworkingMessages.ReceiveMessagesOnChannel(Channel, buffer, 1) != 1) return null;
            var pointer = buffer[0];
            buffer[0] = IntPtr.Zero;
            if (pointer == IntPtr.Zero)
            {
                dropped++;
                return null;
            }
            try
            {
                var packet = SteamNetworkingMessage_t.FromIntPtr(pointer);
                ulong peer = packet.m_identityPeer.GetSteamID64();
                if (packet.m_nChannel != Channel || packet.m_cbSize < 1 || packet.m_cbSize > MaxFrame ||
                    packet.m_pData == IntPtr.Zero || !CanOpen(peer))
                {
                    dropped++;
                    return null;
                }
                var bytes = new byte[packet.m_cbSize];
                Marshal.Copy(packet.m_pData, bytes, 0, bytes.Length);
                channels.Add(peer);
                received++;
                return new Frame { peer = SteamId(peer), data = Convert.ToBase64String(bytes) };
            }
            finally { SteamNetworkingMessage_t.Release(pointer); }
        }

        private void Send(Frame frame, Request request, SessionNetwork sessionNetwork, float now)
        {
            if (frame == null || string.IsNullOrEmpty(frame.id) || frame.id.Length > 100 ||
                !TrySteamId(frame.peer, out var peer) || !TryBytes(frame.data, out var bytes) ||
                bytes.Length > MaxFrame)
            {
                CountSendEvent(ref sendInvalid, "send-invalid");
                dropped++;
                return;
            }
            if (!CanOpen(peer))
            {
                CountSendEvent(ref sendDenied, "send-scope-denied");
                dropped++;
                return;
            }
            if (!sendBackoff.Ready(peer, now))
            {
                if (sendThrottled < int.MaxValue) sendThrottled++;
                return;
            }
            ulong account = self;
            string frameId = frame.id;
            bool host = hostActive;
            var ticket = request.pending;
            var identity = new SteamNetworkingIdentity();
            identity.SetSteamID64(peer);
            var pinned = GCHandle.Alloc(bytes, GCHandleType.Pinned);
            try
            {
                // Steam may retain a broken session after the same player
                // leaves and rejoins. Steamworks documents NoConnection,
                // and GameNetworkingSockets can return ConnectFailed for
                // the same state when the session restart flag is absent.
                var attempt = SteamInvitePolicy.SendWithReconnect(reconnect =>
                {
                    int flags = Constants.k_nSteamNetworkingSend_ReliableNoNagle;
                    if (reconnect) flags |= Constants.k_nSteamNetworkingSend_AutoRestartBrokenSession;
                    var target = identity;
                    return (int)SteamNetworkingMessages.SendMessageToUser(ref target, pinned.AddrOfPinnedObject(),
                        (uint)bytes.Length, flags, Channel);
                }, () => CanReconnectSend(peer, account, host, ticket, request.context, sessionNetwork),
                    (int)EResult.k_EResultNoConnection, (int)EResult.k_EResultConnectFailed);
                sendLastResult = attempt.Result;
                if (attempt.Initial == (int)EResult.k_EResultNoConnection)
                    CountSendEvent(ref sendDisconnected, "send-no-connection", attempt.Initial);
                if (attempt.Initial == (int)EResult.k_EResultConnectFailed)
                    CountSendEvent(ref sendConnectFailed, "send-connect-failed", attempt.Initial);
                if (attempt.RetryDenied)
                    CountSendEvent(ref sendReconnectDenied, "send-reconnect-denied", attempt.Initial);
                if (attempt.Retried)
                    CountSendEvent(ref sendReconnectAttempts, "send-reconnect-attempt", attempt.Result);
                if (attempt.Result != (int)EResult.k_EResultOK)
                {
                    sendBackoff.Failed(peer, now);
                    CountSendEvent(ref sendRejected, "send-rejected", attempt.Result);
                    if (attempt.Retried)
                        CountSendEvent(ref sendReconnectFailed, "send-reconnect-failed", attempt.Result);
                    RecordIncident(captureForIncidents(), "send", "Rejected");
                    dropped++;
                    return;
                }
                sendBackoff.Clear(peer);
                if (attempt.Retried)
                    CountSendEvent(ref sendReconnects, "send-reconnected", attempt.Result);
                channels.Add(peer);
                ack = frameId;
                transmitted++;
            }
            finally { pinned.Free(); }
        }

        private bool CanReconnectSend(ulong peer, ulong account, bool host, SteamInvitePolicy.Ticket ticket,
            SteamInviteContext.HostContext polledHost, SessionNetwork sessionNetwork)
        {
            if (disposed || self != account || hostActive != host || !CanOpen(peer)) return false;
            if (host)
            {
                var currentHost = sessionNetwork?.InviteContext(self);
                return polledHost?.phase == "hosting" && currentHost?.phase == "hosting" &&
                    !string.IsNullOrEmpty(polledHost.epoch) && polledHost.epoch == currentHost.epoch &&
                    !string.IsNullOrEmpty(polledHost.target) && polledHost.target == currentHost.target;
            }
            return gate.IsHeld(ticket, Time.realtimeSinceStartup) && ticket.peer == SteamId(peer);
        }

        private static void CountSendEvent(ref int count, string stage, int result = 0)
        {
            if (count < int.MaxValue) count++;
            ResearchMode.Record("invite", stage, a: count, b: result);
        }

        private void CloseIdleChannels(bool all = false)
        {
            if ((!all && hostActive) || channels.Count == 0) return;
            foreach (ulong peer in channels.ToArray())
            {
                if (!all && gate.Pending?.peer == SteamId(peer)) continue;
                try
                {
                    var identity = new SteamNetworkingIdentity();
                    identity.SetSteamID64(peer);
                    SteamNetworkingMessages.CloseChannelWithUser(ref identity, Channel);
                }
                catch (Exception) { failures++; }
                channels.Remove(peer);
                sendBackoff.Clear(peer);
            }
        }

        private void Disarm()
        {
            leaseUntil = 0;
            hostActive = false;
            sendBackoff.Clear();
            if (incoming != null || ack != null) dropped++;
            incoming = null;
            ack = null;
            CloseIdleChannels(all: true);
        }

        private void NativeFailure(Exception error, bool recordIncident = true)
        {
            if (recordIncident && !disposed)
                RecordIncident(captureForIncidents(), "transport", error.GetType().Name);
            failures++;
            if (!nativeFailed)
                Audit("Steam invitation transport failed (" + error.GetType().Name + ").");
            nativeFailed = true;
            Disarm();
            self = 0;
            pollAfter = Time.realtimeSinceStartup + 2f;
        }

        internal static void IndependentStart(string kind)
        {
            var bridge = active;
            if (bridge == null || bridge.disposed) return;
            try { bridge.SupersedeInvitation(kind); }
            catch (Exception error) { bridge.NativeFailure(error); }
        }

        internal static bool TryBeginClient(string invitation, NetworkManager manager)
        {
            var bridge = active;
            if (bridge == null || bridge.disposed) return true;
            if (bridge.settings.BeginClient(invitation, manager, Time.realtimeSinceStartup)) return true;
            bridge.NativeJoinFailed(invitation, null);
            return false;
        }

        internal static void ClientDisconnected(NetworkManager manager)
        {
            var bridge = active;
            if (bridge != null && !bridge.disposed) bridge.settings.ClientDisconnected(manager);
        }

        private void SupersedeInvitation(string kind)
        {
            settings.IndependentStart();
            // A later warm Steam callback can start a new invitation. A
            // repeated startup argument and any outstanding reply belong
            // to the attempt that was pending when this world started.
            launchReadComplete = suppressStartupInvite = true;
            preparedJoin = null;
            discardInviteReply |= worker != null;
            if (!nativeCandidate.Exists && gate.Pending == null && gate.Authorized == null) return;
            if (independentStarts < int.MaxValue) independentStarts++;
            ResearchMode.Record("invite", "independent-start", a: independentStarts, tag: kind);
            Cancel("The pending Steam invitation ended when you started a different game session.");
        }

        private void QueueCancellation(string id)
        {
            if (!SteamInvitePolicy.ValidId(id) || cancellations.Contains(id)) return;
            if (cancellations.Count == MaxCancellations)
            {
                if (cancellationOverflow < int.MaxValue) cancellationOverflow++;
                ResearchMode.Record("invite", "cancellation-overflow", a: cancellationOverflow);
                return;
            }
            cancellations.Enqueue(id);
            pollAfter = 0;
        }

        private void Cancel(string message)
        {
            bool candidate = nativeCandidate.Exists;
            if (candidate)
            {
                ClearNativeCandidate();
                candidateDropped++;
            }
            var ticket = gate.End();
            if (!candidate && ticket == null) return;
            canceled++;
            ResearchMode.Record("invite", "cancelled", a: canceled);
            if (ticket != null) FinishCancel(ticket, message);
            if (ticket == null)
            {
                resumeNeedsShare = false;
                resumeNeedsMenu = false;
                CloseIdleChannels();
                SetNotice(message);
                Audit(message);
            }
        }

        private void FinishCancel(SteamInvitePolicy.Ticket ticket, string message)
        {
            settings.Cancel(ticket.id);
            if (TrySteamId(ticket.peer, out ulong peer)) sendBackoff.Clear(peer);
            resumeNeedsMenu = false;
            resumeNeedsShare = false;
            QueueCancellation(ticket.id);
            pendingInstance = null;
            pendingCallback = null;
            ClearNativeTarget(ticket.connect);
            CloseIdleChannels();
            SetNotice(message);
            Audit(message);
        }

        private void ClearNativeTarget(string target = null)
        {
            if (authorizedInstance)
            {
                try
                {
                    string current = (string)connection.GetValue(authorizedInstance);
                    if (current == (target ?? approvedTarget))
                        connection.SetValue(authorizedInstance, string.Empty);
                }
                catch (Exception) { failures++; }
            }
            authorizedInstance = null;
            approvedHashes = null;
            approvedTarget = null;
            approvedSettingsNonce = null;
        }

        private void SetNotice(string text)
        {
            notice = text;
            noticeUntil = Time.realtimeSinceStartup + 10f;
        }

        internal bool HasNotice => nativeCandidate.Exists || gate.Pending != null || gate.Authorized != null ||
            notice != null && Time.realtimeSinceStartup < noticeUntil ||
            Time.realtimeSinceStartup < suggestionsNoticeUntil;

        internal void DrawNotice()
        {
            const float width = 520;
            float left = (Screen.width - width) / 2f;
            if (!nativeCandidate.Exists && gate.Pending == null && gate.Authorized == null)
            {
                string text = Time.realtimeSinceStartup < noticeUntil ? notice :
                    "Suggested Mods and Patches available in the Player Sync desktop.";
                GUI.Box(new Rect(left, 96, width, 28), text);
                return;
            }
            GUI.Box(new Rect(left, 96, width, 30), GUIContent.none);
            string status = "Checking Steam invitation. See the Player Sync desktop.";
            if (nativeCandidate.Exists) status = "Waiting for Steam to verify the invitation sender.";
            else if (desktopUpgradeRequired) status = "Update the Player Sync desktop to match the game plugin.";
            else if (desktopFailed) status = "Open the Player Sync desktop to verify this invitation.";
            else if (suggestionsDeferred) status = "Waiting for Player Sync to finish an active mod deployment.";
            else if (resumeNeedsShare) status = "Enable mod inventory sharing for this host in Player Sync.";
            else if (resumeNeedsMenu) status = "Save and return to the main menu to continue joining.";
            GUI.Label(new Rect(left + 8, 99, width - 105, 24), status);
            if (GUI.Button(new Rect(left + width - 87, 99, 79, 24), "Cancel"))
                Cancel("Steam invitation cancelled.");
        }

        private string Counts() => $"held={held} resumed={resumed} expired={expired} cancelled={canceled} " +
            $"sessions={accepted} received={received} sent={transmitted} dropped={dropped} polls={polls} " +
            $"delayed_polls={stalled} failures={failures} resume_deferred={resumeDeferred} " +
            $"proof_denied={proofDenied} scope_denied={scopeDenied} sender_denied={senderDenied} inventory_denied={inventoryDenied} " +
            $"candidates={candidates} candidate_expired={candidateExpired} candidate_dropped={candidateDropped} launch_recovered={launchRecovered} " +
            $"prepared_joins={preparedJoins} " +
            $"independent_starts={independentStarts} stale_replies={staleReplies} cancellation_overflow={cancellationOverflow} " +
            $"suggestion_notices={suggestionNotices} send_invalid={sendInvalid} send_denied={sendDenied} " +
            $"send_throttled={sendThrottled} send_rejected={sendRejected} send_last_result={sendLastResult} " +
            $"send_disconnected={sendDisconnected} send_connect_failed={sendConnectFailed} send_reconnect_attempts={sendReconnectAttempts} " +
            $"send_reconnected={sendReconnects} send_reconnect_failed={sendReconnectFailed} send_reconnect_denied={sendReconnectDenied}";

        private void DenyResume(ref int count, string reason)
        {
            if (count < int.MaxValue) count++;
            ResearchMode.Record("invite", "resume-denied", a: count, tag: reason);
        }

        internal void RecordResearchStatus()
        {
            ResearchMode.Record("invite", "hook-status", a: started ? 1 : 0, b: armed ? 1 : 0, c: hostActive ? 1 : 0);
            ResearchMode.Record("invite", "transport", a: transmitted, b: received, c: dropped);
            ResearchMode.Record("invite", "send-outcomes", a: sendRejected, b: sendThrottled, c: sendLastResult);
            ResearchMode.Record("invite", "desktop-polls", a: polls, b: stalled, c: failures);
        }

        private void Audit(string text) => log.LogInfo(text + " " + Counts());

        public void Dispose()
        {
            if (disposed) return;
            disposed = true;
            if (ReferenceEquals(active, this))
            {
                active = null;
                harmony.UnpatchSelf();
            }
            gate.End();
            settings.Dispose();
            ClearNativeCandidate();
            ClearNativeTarget();
            Disarm();
            sessionRequest?.Dispose();
            var pending = worker;
            worker = null;
            _ = Task.Run(async () =>
            {
                try
                {
                    stop.Cancel();
                    if (pending != null) await pending.ConfigureAwait(false);
                }
                catch (Exception) { /* In-flight work has no consumer after shutdown. */ }
                finally { stop.Dispose(); }
            });
            if (started) Audit("Player Sync Steam invitation bridge closed.");
        }
    }
}
