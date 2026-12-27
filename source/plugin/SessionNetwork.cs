using System;
using System.Globalization;
using System.Reflection;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using Steamworks;
using Unity.Netcode;
using UnityEngine;
using UnityEngine.SceneManagement;

namespace PlanetCrafterPlayerSync
{
    internal sealed class SessionNetwork : IDisposable
    {
        private static SessionNetwork active;
        private readonly Harmony harmony = new Harmony("local.planetcrafter.playersync.session");
        private readonly ManualLogSource log;
        private readonly Func<SessionManifest> policy;
        private readonly Func<bool> shareManifest;
        private readonly SessionReceiptWriter receipts;
        private readonly SessionRuntime runtime;
        private readonly SteamInviteContext.HostRefusals inviteRefusals = new SteamInviteContext.HostRefusals();
        private readonly SteamInviteContext.WorldEpoch inviteEpoch = new SteamInviteContext.WorldEpoch();
        private readonly SteamInviteContext.Admission inviteAdmission = new SteamInviteContext.Admission();
        private readonly SessionTransportLedger transportLedger = new SessionTransportLedger();
        private readonly SteamTransportOrdering steamTransportOrdering;
        private Callback<SteamNetConnectionStatusChangedCallback_t> steamTransportStatus;
        private float nextTransportRegistration, nextTransportAudit;
        private string lastInvitePhase;
        private string lastReportedAdmission;
        private ulong inviteTargetSelf;
        private string inviteTargetEpoch, inviteTargetDigest, inviteConnectionCode;
        private MethodInfo gameApproval;
        private string popup;
        private float popupExpires;
        private NetworkManager joining;
        private RetryTarget attemptedTarget, retryTarget;
        private float nextLiveReceipt;
        private int offered, unavailable, accepted, denied, malformed, hostStartBlocked, remoteRejections, retried, failures;
        private int nativeRefusals, inviteContextFailures, invitePhaseChanges;

        internal bool HooksReady { get; private set; }
        internal SessionDecision LastRejection { get; private set; }
        internal SessionDecision LastRuntimeHost { get; private set; }
        internal SessionDecision LastRuntimeGuest { get; private set; }
        internal SessionIssue[] HostExtras => runtime.HostExtras;

        internal SessionNetwork(string root, ManualLogSource log, Func<SessionManifest> policy,
            Func<bool> shareManifest, string session)
        {
            this.log = log;
            this.policy = policy;
            this.shareManifest = shareManifest;
            receipts = new SessionReceiptWriter(root, session, log);
            runtime = new SessionRuntime(log, policy, shareManifest, RuntimeStatus);
            try
            {
                gameApproval = RequireMethod(typeof(SessionController), "ApprovalCheck",
                    typeof(NetworkManager.ConnectionApprovalRequest), typeof(NetworkManager.ConnectionApprovalResponse));
                harmony.Patch(RequireMethod(typeof(NetworkManager), nameof(NetworkManager.StartClient)),
                    prefix: Hook(nameof(BeforeClientStart), Priority.Last));
                harmony.Patch(RequireMethod(typeof(NetworkManager), nameof(NetworkManager.StartHost)),
                    prefix: Hook(nameof(BeforeHostStart), Priority.Last));
                harmony.Patch(gameApproval, prefix: Hook(nameof(BeforeApproval), Priority.First),
                    postfix: Hook(nameof(AfterApproval), Priority.Last));
                harmony.Patch(RequireMethod(typeof(SessionController), nameof(SessionController.ClientDisconnected), typeof(bool)),
                    prefix: Hook(nameof(BeforeDisconnect), Priority.First));
                harmony.Patch(RequireMethod(typeof(ConnectionErrorDisplayer), "GetErrorText"),
                    postfix: Hook(nameof(AfterErrorText), Priority.Last));
                HooksReady = true;
                active = this;
                log.LogInfo("Multiplayer compatibility hooks ready.");
            }
            catch (Exception error)
            {
                harmony.UnpatchSelf();
                log.LogWarning("Multiplayer compatibility unavailable. Hook setup failed (" + error.GetType().Name + ").");
            }
            if (HooksReady)
                steamTransportOrdering = new SteamTransportOrdering(transportLedger);
        }

        private static MethodInfo RequireMethod(Type type, string name, params Type[] arguments) =>
            AccessTools.DeclaredMethod(type, name, arguments) ?? throw new MissingMethodException(type.Name, name);

        private static HarmonyMethod Hook(string name, int priority) =>
            new HarmonyMethod(RequireHook(name)) { priority = priority };

        private static MethodInfo RequireHook(string name) =>
            typeof(SessionNetwork).GetMethod(name, BindingFlags.Static | BindingFlags.NonPublic) ??
                throw new MissingMethodException(typeof(SessionNetwork).Name, name);

        private static bool GamePayload(NetworkManager manager)
        {
            var payload = manager.NetworkConfig?.ConnectionData;
            var version = Application.version;
            if (payload == null || string.IsNullOrEmpty(version) || payload.Length <= version.Length ||
                payload[version.Length] != (byte)'|')
                return false;
            for (int i = 0; i < version.Length; i++)
                if (payload[i] != version[i]) return false;
            return true;
        }

        private static bool BeforeClientStart(NetworkManager __instance)
        {
            var network = active;
            if (network == null || __instance.IsListening || !GamePayload(__instance))
                return true;
            string invitation = null;
            RetryTarget attempted = null;
            try
            {
                attempted = CaptureSteamTarget();
                invitation = network.inviteAdmission.Begin(
                    __instance, InviteCode(attempted), Time.realtimeSinceStartup);
            }
            catch (Exception error)
            {
                network.inviteAdmission.Clear();
                network.failures++;
                ResearchMode.Failure("steam-retry-target", error);
                network.Audit("Steam retry information unavailable");
            }
            if (invitation == null) SteamInviteBridge.IndependentStart("client");
            else if (!SteamInviteBridge.TryBeginClient(invitation, __instance)) return false;
            network.inviteEpoch.Reset();
            network.joining = __instance;
            network.attemptedTarget = attempted;
            network.retryTarget = null;
            network.popup = null;
            network.LastRejection = null;
            network.runtime.Reset();
            network.receipts.Stage(null);
            network.ObserveSteamTransport();
            int nativeBytes = __instance.NetworkConfig.ConnectionData?.Length ?? 0;
            if (__instance.NetworkConfig.ConnectionApproval != true || !network.shareManifest())
            {
                network.transportLedger.Add(SessionTransportEvent.ClientStart, nativeBytes, nativeBytes);
                return true;
            }
            try
            {
                var original = __instance.NetworkConfig.ConnectionData;
                var extended = SessionPolicy.Build(original, network.policy());
                if (ReferenceEquals(original, extended))
                {
                    network.unavailable++;
                    ResearchMode.Record("compatibility", "offer", tag: "unavailable");
                    network.Audit("Guest manifest unavailable");
                    return true;
                }
                // Netcode sends ConnectionData after the transport connects.
                __instance.NetworkConfig.ConnectionData = extended;
                network.runtime.Offer(__instance);
                network.offered++;
                ResearchMode.Record("compatibility", "offer", a: extended.Length - original.Length, tag: "guest");
                network.Audit("Guest manifest offered");
            }
            catch (Exception error)
            {
                network.failures++;
                ResearchMode.Failure("guest-manifest", error);
                network.Audit("Guest manifest generation failed");
            }
            finally
            {
                network.transportLedger.Add(SessionTransportEvent.ClientStart, nativeBytes,
                    __instance.NetworkConfig.ConnectionData?.Length ?? 0);
            }
            return true;
        }

        private static bool BeforeHostStart(NetworkManager __instance, ref bool __result)
        {
            var network = active;
            if (network == null || __instance.IsListening)
                return true;
            var callback = __instance.ConnectionApprovalCallback;
            if (!(callback?.Target is SessionController) && !GamePayload(__instance))
                return true;
            bool solo = Managers.GetManager<SavedDataHandler>()?.onlineGame == false;
            network.inviteEpoch.Reset();
            network.inviteAdmission.Clear();
            SteamInviteBridge.IndependentStart(solo ? "solo" : "host");
            network.joining = null;
            network.attemptedTarget = null;
            network.retryTarget = null;
            network.LastRejection = null;
            network.popup = null;
            network.inviteRefusals.SetSession(null);
            network.runtime.Reset();
            network.receipts.Stage(null);
            if (solo)
                return true;
            network.steamTransportOrdering?.Reset();
            network.ObserveSteamTransport();
            network.transportLedger.Add(SessionTransportEvent.HostStart, __instance.NetworkConfig?.ConnectionData?.Length ?? 0,
                __instance.NetworkConfig?.ConnectionApproval == true ? 1 : 0);
            try
            {
                if (network.policy()?.Enforce == false)
                    return true;
            }
            catch (Exception)
            {
                network.failures++;
            }
            if (__instance.NetworkConfig?.ConnectionApproval == true && callback != null &&
                callback.GetInvocationList().Length == 1 && callback.Method.Equals(network.gameApproval))
                return true;
            network.hostStartBlocked++;
            ResearchMode.Record("compatibility", "host-start", tag: "blocked");
            network.Audit("Managed host start blocked because the game approval callback is unavailable");
            __result = false;
            return false;
        }

        private static bool BeforeApproval(NetworkManager.ConnectionApprovalRequest __0,
            NetworkManager.ConnectionApprovalResponse __1)
        {
            var network = active;
            if (network == null || __0.ClientNetworkId == NetworkManager.ServerClientId)
                return true;
            network.transportLedger.Add(SessionTransportEvent.HostApproval, __0.Payload?.Length ?? 0);
            if (SessionPolicy.ValidNative(__0.Payload))
                return true;
            try
            {
                if (network.policy()?.Enforce == false)
                    return true;
            }
            catch (Exception)
            {
                network.failures++;
            }
            Reject(__1, SessionPolicy.ReasonPrefix + "0;invalid,,,");
            network.malformed++;
            network.RecordInviteRefusal("invalid");
            ResearchMode.Record("compatibility", "approval", tag: "malformed");
            network.Audit("Malformed game approval request");
            return false;
        }

        private static void AfterApproval(NetworkManager.ConnectionApprovalRequest __0,
            NetworkManager.ConnectionApprovalResponse __1, bool __runOriginal)
        {
            var network = active;
            if (network == null || __0.ClientNetworkId == NetworkManager.ServerClientId)
                return;
            if (!__1.Approved)
            {
                if (SteamInviteContext.HostRefusals.IsNativeRefusal(__runOriginal, __1.Pending, __1.Reason))
                {
                    if (network.nativeRefusals < int.MaxValue) network.nativeRefusals++;
                    network.RecordInviteRefusal("native");
                    network.Audit("Game declined guest on its version or session check");
                }
                return;
            }
            try
            {
                var manifest = network.policy();
                if (manifest?.Enforce == false)
                {
                    if (!__1.Pending) network.inviteRefusals.Admitted();
                    return;
                }
                if (manifest == null)
                {
                    Reject(__1, InventoryReason());
                    network.denied++;
                    network.RecordInviteRefusal("inventory");
                    ResearchMode.Record("compatibility", "approval", tag: "inventory");
                    network.Audit("Managed guest declined while the host inventory was unavailable");
                    return;
                }
                if (!__1.Pending)
                {
                    var decision = SessionPolicy.Check(__0.Payload, manifest);
                    ResearchMode.Record("compatibility", "approval", a: decision.Issues?.Length ?? 0,
                        b: decision.Truncated ? 1 : 0, c: decision.Extras?.Length ?? 0,
                        tag: decision.Approved ? "accepted" : "denied");
                    ResearchMode.Issues("host", decision);
                    if (decision.Approved)
                    {
                        network.accepted++;
                        network.runtime.Admit(NetworkManager.Singleton, __0.ClientNetworkId, decision.Extras);
                        network.inviteRefusals.Admitted();
                        network.Audit("Managed guest approved");
                        return;
                    }
                    Reject(__1, SessionPolicy.FormatReason(decision));
                    network.RecordInviteRefusal(SteamInviteContext.HostRefusals.Classify(decision));
                }
                else
                {
                    Reject(__1, InventoryReason());
                    network.failures++;
                    network.RecordInviteRefusal("inventory");
                    ResearchMode.Record("compatibility", "approval", tag: "pending");
                }
            }
            catch (Exception error)
            {
                Reject(__1, InventoryReason());
                network.failures++;
                network.RecordInviteRefusal("inventory");
                ResearchMode.Failure("host-approval", error);
            }
            network.denied++;
            network.Audit("Managed guest declined");
        }

        private static string InventoryReason() =>
            SessionPolicy.ReasonPrefix + "0;inventory,,,";

        // Sample only local game state on the Unity thread. The snapshot contains
        // neither the actual session number nor details from the approval request.
        private string ObserveInviteWorld(out string phase, out string epoch)
        {
            phase = "unknown";
            epoch = null;
            try
            {
                var manager = NetworkManager.Singleton;
                var scene = SceneManager.GetActiveScene();
                if (!scene.IsValid()) return "unknown";
                bool intro = scene.name == GameConfig.introSceneName;
                bool loading = SceneLoader.IsIntroLoading || (SceneLoader.Instance && SceneLoader.IsLoadingScene);
                if (!manager || intro || manager.ShutdownInProgress)
                {
                    inviteRefusals.SetSession(null);
                    inviteEpoch.Reset();
                    if (loading || !intro && !manager) phase = "loading";
                    else if (intro) phase = "menu";
                    return "other";
                }
                var saved = Managers.GetManager<SavedDataHandler>();
                bool steam = GamePlatform.IsSteam && NetworkBackendProvider.GetActiveBackend() is SteamNetworkBackend;
                bool steamHost = manager.IsListening && manager.IsHost && manager.IsServer && steam;
                inviteRefusals.SetSession(steamHost && saved?.onlineGame == true ? saved.sessionId : (int?)null);
                bool isClient = manager.IsClient || ReferenceEquals(joining, manager);
                bool playerPresent = !loading &&
                    Managers.GetManager<PlayersManager>()?.GetActivePlayerController() != null;
                phase = SteamInviteContext.WorldPhase(false, loading, manager.IsListening, manager.IsHost,
                    manager.IsServer, isClient, manager.IsConnectedClient, playerPresent, saved?.onlineGame, steam);
                if (phase == "unknown")
                    return steamHost && saved == null ? "unknown" : "other";
                epoch = inviteEpoch.Observe(manager, saved?.sessionId);
                return phase == "hosting" ? "hosting" : "other";
            }
            catch (Exception error)
            {
                if (inviteContextFailures < int.MaxValue) inviteContextFailures++;
                if (inviteContextFailures == 1)
                    log.LogWarning("Could not read Steam host world status (" + error.GetType().Name + ").");
                ResearchMode.Failure("invite-world-status", error);
                return "unknown";
            }
        }

        private void RecordInviteRefusal(string kind)
        {
            if (ObserveInviteWorld(out _, out _) == "hosting") inviteRefusals.Record(kind);
        }

        internal SteamInviteContext.HostContext InviteContext(ulong self)
        {
            string world = ObserveInviteWorld(out string phase, out string epoch);
            if (phase != lastInvitePhase)
            {
                lastInvitePhase = phase;
                if (invitePhaseChanges < int.MaxValue) invitePhaseChanges++;
                ResearchMode.Record("invite", "world-phase", a: invitePhaseChanges, tag: phase);
            }
            var context = inviteRefusals.Snapshot(world);
            context.phase = phase;
            context.epoch = epoch;
            // Report the policy actually used by BeforeClientStart and
            // AfterApproval. No desktop request writes game preferences.
            context.enforce = policy()?.Enforce != false;
            context.share = shareManifest();
            if (phase == "hosting" && (self != inviteTargetSelf || epoch != inviteTargetEpoch))
            {
                var saved = Managers.GetManager<SavedDataHandler>();
                inviteTargetSelf = self;
                inviteTargetEpoch = epoch;
                inviteConnectionCode = saved == null ? null : InviteCode(self, saved.sessionId);
                inviteTargetDigest = SteamInviteContext.TargetDigest(inviteConnectionCode);
            }
            if (phase == "hosting")
            {
                context.target = inviteTargetDigest;
                context.connect = inviteConnectionCode;
            }
            else if (phase == "menu") inviteAdmission.ObserveMenu(Time.realtimeSinceStartup);
            if (phase == "connected")
                context.admitted = inviteAdmission.Confirm(NetworkManager.Singleton, InviteCode(CaptureSteamTarget()),
                    Time.realtimeSinceStartup);
            if (context.admitted != null && context.admitted != lastReportedAdmission)
            {
                lastReportedAdmission = context.admitted;
                ResearchMode.Record("invite", "admitted", a: 1);
            }
            return context;
        }

        internal static void ExpectSteamAdmission(string id, string code, float now) =>
            active?.inviteAdmission.Expect(id, code, now);

        internal static void ClearSteamAdmission(string id) => active?.inviteAdmission.Clear(id);

        internal static bool ManifestSharingEnabled() => active?.shareManifest() == true;

        private static string InviteCode(ulong host, int session) =>
            host == 0 || session < 0 || session > 9999 ? null :
                EncodingHelpers.Encode(host) + session.ToString("0000", CultureInfo.InvariantCulture);

        private static string InviteCode(RetryTarget target) =>
            target != null && ulong.TryParse(target.Host, NumberStyles.None, CultureInfo.InvariantCulture, out ulong host)
                ? InviteCode(host, target.Session) : null;

        private static void Reject(NetworkManager.ConnectionApprovalResponse response, string reason)
        {
            response.Approved = false;
            response.CreatePlayerObject = false;
            response.Pending = false;
            response.Reason = reason;
        }

        private static void BeforeDisconnect(bool __0)
        {
            var network = active;
            var manager = NetworkManager.Singleton;
            if (__0 || network == null || !manager || !ReferenceEquals(manager, network.joining))
                return;
            SteamInviteBridge.ClientDisconnected(manager);
            network.joining = null;
            network.inviteAdmission.Clear();
            var parsed = SessionPolicy.ParseReason(manager.DisconnectReason);
            if (parsed == null || parsed.Approved)
            {
                network.transportLedger.Add(SessionTransportEvent.ClientDisconnected,
                    string.IsNullOrEmpty(manager.DisconnectReason) ? 0 : 1);
                return;
            }
            network.LastRejection = parsed;
            network.retryTarget = network.attemptedTarget;
            if (network.retryTarget != null)
                network.retryTarget.Expires = Time.realtimeSinceStartup + 600f;
            network.popup = BuildPopup(parsed);
            network.popupExpires = Time.realtimeSinceStartup + 60f;
            network.receipts.Stage(parsed);
            network.remoteRejections++;
            ResearchMode.Record("compatibility", "remote-rejection", a: parsed.Issues?.Length ?? 0,
                b: parsed.Truncated ? 1 : 0);
            ResearchMode.Issues("guest", parsed);
            network.Audit("Host compatibility rejection received");
        }

        private static void AfterErrorText(ref string __result)
        {
            var network = active;
            if (network?.popup == null || Time.realtimeSinceStartup > network.popupExpires ||
                ConnectionErrorDisplayer.CurrentDisconnectContext != DisconnectContext.NoInternetConnection)
                return;
            __result = network.popup;
            network.popup = null;
        }

        private sealed class RetryTarget
        {
            internal string Host;
            internal int Session;
            internal float Expires;
        }

        private static RetryTarget CaptureSteamTarget()
        {
            if (!GamePlatform.IsSteam || !(NetworkBackendProvider.GetActiveBackend() is SteamNetworkBackend))
                return null;
            var saved = Managers.GetManager<SavedDataHandler>();
            if (saved == null || !saved.onlineGame || !string.IsNullOrEmpty(saved.GetCurrentSaveFileName()) ||
                !ulong.TryParse(saved.hostId, out ulong target) || target == 0)
                return null;
            return new RetryTarget { Host = saved.hostId, Session = saved.sessionId };
        }

        internal bool CanRetry
        {
            get
            {
                var target = retryTarget;
                if (target == null || Time.realtimeSinceStartup > target.Expires ||
                    SceneManager.GetActiveScene().name != GameConfig.introSceneName || !GamePlatform.IsSteam ||
                    !SteamNetworkBackend.IsAvailable() ||
                    !shareManifest() || policy()?.Ready != true)
                    return false;
                var manager = NetworkManager.Singleton;
                if (manager && (manager.IsListening || manager.ShutdownInProgress))
                    return false;
                if (SceneLoader.IsIntroLoading || (SceneLoader.Instance && SceneLoader.IsLoadingScene))
                    return false;
                var saved = Managers.GetManager<SavedDataHandler>();
                return saved != null && saved.onlineGame && string.IsNullOrEmpty(saved.GetCurrentSaveFileName()) &&
                    string.Equals(saved.hostId, target.Host, StringComparison.Ordinal) && saved.sessionId == target.Session;
            }
        }

        internal void RetryJoin(Action closeMenu)
        {
            if (!CanRetry) return;
            var selector = UnityEngine.Object.FindFirstObjectByType<SaveFilesSelector>(FindObjectsInactive.Include);
            if (!selector || selector.gameObject.scene != SceneManager.GetActiveScene())
                return;
            retryTarget = null;
            inviteAdmission.Clear();
            SteamInviteBridge.IndependentStart("retry");
            closeMenu();
            retried++;
            Audit("Retrying the selected Steam join");
            selector.SelectedSaveFile("");
        }

        private static string BuildPopup(SessionDecision decision)
        {
            string result = "The host declined this join because the mod requirements were not met.";
            if (decision.Issues != null && decision.Issues.Length > 0)
            {
                var first = decision.Issues[0];
                string detail = first.Kind switch
                {
                    "no-handshake" => "Use the host's Player Sync version and enable manifest sharing in ModConfMenu.",
                    "inventory" => "One of the mod inventories is unavailable. Open Player Sync and check both players' installations.",
                    "missing" => "Required mod missing. " + first.Id,
                    "version" => "Required mod version differs. " + first.Id,
                    "hash" => "Required mod build differs. " + first.Id,
                    "settings" => "Gameplay settings differ. " + first.Id,
                    "host-only" => "Mod is restricted to the host. " + first.Id,
                    "prohibited" => "Mod is prohibited by the host. " + first.Id,
                    "extra" => "Mod is outside the host's allowed list. " + first.Id,
                    _ => "The compatibility message was invalid."
                };
                result += "\n" + detail;
            }
            return result + "\nReview details under Session compatibility in ModConfMenu or the Player Sync desktop app.";
        }

        private void RuntimeStatus(bool host, SessionDecision decision)
        {
            ResearchMode.Record("compatibility", "drift", a: decision?.Issues?.Length ?? 0,
                b: decision?.Truncated == true ? 1 : 0, c: decision?.Extras?.Length ?? 0,
                tag: host ? "host" : "guest");
            ResearchMode.Issues(host ? "host" : "guest", decision);
            if (host)
            {
                LastRuntimeHost = decision;
                return;
            }
            if (decision != null)
                retryTarget = null;
            var previous = LastRuntimeGuest;
            LastRuntimeGuest = decision;
            if (LastRejection == null && (previous != null || decision != null))
            {
                receipts.Stage(decision, live: decision != null);
                nextLiveReceipt = Time.realtimeSinceStartup + 600f;
            }
        }

        private void ObserveSteamTransport()
        {
            float now = Time.realtimeSinceStartup;
            if (steamTransportStatus != null || now < nextTransportRegistration)
                return;
            nextTransportRegistration = now + 2f;
            try
            {
                if (GamePlatform.IsSteam && SteamNetworkBackend.IsAvailable())
                {
                    steamTransportStatus = Callback<SteamNetConnectionStatusChangedCallback_t>.Create(OnSteamTransportStatus);
                    transportLedger.Add(SessionTransportEvent.SteamObserverReady);
                }
            }
            catch (Exception)
            {
                transportLedger.Add(SessionTransportEvent.SteamObserverFailed);
            }
        }

        private void OnSteamTransportStatus(SteamNetConnectionStatusChangedCallback_t status)
        {
            transportLedger.Add(SessionTransportEvent.SteamState, (int)status.m_eOldState,
                (int)status.m_info.m_eState, status.m_info.m_eEndReason);
        }

        private void PublishTransportAudit()
        {
            float now = Time.realtimeSinceStartup;
            if (now < nextTransportAudit || !transportLedger.HasPending)
                return;
            nextTransportAudit = now + 1f;
            Audit(transportLedger.Drain());
        }

        internal void Tick()
        {
            if (HooksReady)
            {
                ObserveSteamTransport();
                runtime.Tick();
                PublishTransportAudit();
            }
            if (LastRejection == null && LastRuntimeGuest != null && Time.realtimeSinceStartup >= nextLiveReceipt)
            {
                receipts.Stage(LastRuntimeGuest, live: true);
                nextLiveReceipt = Time.realtimeSinceStartup + 600f;
            }
            receipts.Tick();
        }

        private void Audit(string message) => log.LogInfo($"{message}. offered={offered} unavailable={unavailable} " +
            $"approved={accepted} denied={denied} malformed={malformed} hostStartBlocked={hostStartBlocked} " +
            $"remoteRejections={remoteRejections} retried={retried} errors={failures} " +
            $"nativeRefusals={nativeRefusals} inviteContextFailures={inviteContextFailures} " +
            $"invitePhaseChanges={invitePhaseChanges}");

        public void Dispose()
        {
            if (active == this) active = null;
            if (HooksReady) harmony.UnpatchSelf();
            HooksReady = false;
            steamTransportOrdering?.Dispose();
            steamTransportStatus?.Dispose();
            steamTransportStatus = null;
            if (transportLedger.HasPending)
                Audit(transportLedger.Drain());
            runtime.Dispose();
            receipts.Dispose();
        }
    }
}
