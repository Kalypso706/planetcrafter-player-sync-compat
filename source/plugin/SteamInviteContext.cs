using System;
using System.Security.Cryptography;
using System.Text;
using Newtonsoft.Json;

namespace PlanetCrafterPlayerSync
{
    internal static class SteamInviteContext
    {
        internal sealed class Request
        {
            public int protocol = SteamFriendPolling.DesktopProtocol;
            public string session;
            public string self;
            public string[] loaded;
            public SteamInvitePolicy.Ticket pending;
            public SteamFriendProtocol.Frame[] rx;
            public string[] ack;
            public string[] applied;
            public string[] cancelled;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)]
            public string preparedJoin;
            // The bridge supports the extension before inventory can prove eligibility.
            [JsonProperty(DefaultValueHandling = DefaultValueHandling.Ignore)]
            public bool settingsSupported = true;
            [JsonProperty(DefaultValueHandling = DefaultValueHandling.Ignore)]
            public bool settingsCapable;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)]
            public SteamInviteSettingsProof settings;
            public HostContext context;
        }

        internal sealed class HostContext
        {
            public string world;
            public string refusal;
            public int refusals;
            public bool enforce;
            public bool share;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)]
            public string phase;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)]
            public string epoch;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)]
            public string target;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)]
            public string connect;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)]
            public string admitted;
        }

        // The worker attaches this snapshot. The main thread reads it only after the poll completes successfully.
        internal static string EncodePoll(Request request, HostContext context, SteamFriendPolling.DesktopInfo desktop)
        {
            request.context = context ?? new HostContext { world = "unknown", phase = "unknown", refusal = "" };
            if (desktop?.invitePreparedJoin != true) request.preparedJoin = null;
            // The live code is confined to the authenticated loopback poll and the hosting phase.
            if (desktop?.invitePreparedJoin != true || request.context.phase != "hosting")
                request.context.connect = null;
            if (desktop?.inviteSessionSettings != true)
            {
                request.settingsSupported = false;
                request.settingsCapable = false;
                request.settings = null;
            }
            return SteamFriendProtocol.Encode(request);
        }

        internal static string WorldPhase(bool intro, bool loading, bool listening, bool host,
            bool server, bool client, bool connected, bool player, bool? online, bool steam)
        {
            if (intro) return loading ? "loading" : "menu";
            if (!online.HasValue) return loading ? "loading" : "unknown";
            if (server)
            {
                if (!listening || loading || !player) return "loading";
                if (!online.Value) return "solo";
                return host && steam ? "hosting" : "unknown";
            }
            if (client)
                return listening && connected && player && !loading ? "connected" : "joining";
            return "loading";
        }

        internal static bool CanResume(bool intro, bool loading, bool networkActive) =>
            intro && !loading && !networkActive;

        internal static string TargetDigest(string code)
        {
            if (!SteamInvitePolicy.ConnectionShape(code)) return null;
            using var sha = SHA256.Create();
            byte[] bytes = sha.ComputeHash(Encoding.UTF8.GetBytes(code));
            return BitConverter.ToString(bytes).Replace("-", "").ToLowerInvariant();
        }

        internal sealed class Admission
        {
            private string invite;
            private string expected;
            private float deadline;
            private object manager;
            private bool confirmed;

            internal void Expect(string id, string code, float now)
            {
                Clear();
                if (!SteamInvitePolicy.ValidId(id)) return;
                if (!SteamInvitePolicy.ConnectionShape(code)) return;
                expected = code;
                invite = id;
                deadline = now + 120f;
            }

            internal string Begin(object currentManager, string currentCode, float now)
            {
                if (invite == null) return null;
                if (manager != null || currentManager == null || now >= deadline ||
                    expected != currentCode)
                {
                    Clear();
                    return null;
                }
                manager = currentManager;
                return invite;
            }

            internal string Confirm(object currentManager, string currentCode, float now)
            {
                if (manager == null || !ReferenceEquals(manager, currentManager) ||
                    !confirmed && now >= deadline || expected != currentCode) return null;
                confirmed = true;
                return invite;
            }

            internal void Clear(string id = null)
            {
                if (id != null && invite != id) return;
                invite = null;
                expected = null;
                manager = null;
                confirmed = false;
            }

            internal void ObserveMenu(float now)
            {
                if (manager != null || invite != null && now >= deadline) Clear();
            }
        }

        internal sealed class WorldEpoch
        {
            private object manager;
            private int? session;
            private string epoch;

            internal string Observe(object currentManager, int? currentSession)
            {
                if (currentManager == null)
                {
                    manager = null;
                    session = null;
                    epoch = null;
                }
                else if (!ReferenceEquals(manager, currentManager) || session != currentSession)
                {
                    manager = currentManager;
                    session = currentSession;
                    epoch = Guid.NewGuid().ToString("N");
                }
                return epoch;
            }

            internal void Reset() => Observe(null, null);
        }

        internal sealed class HostRefusals
        {
            private const string NativeReason = "MENU_Network_Error_version_mismatch";
            private int? session;
            private string reason = "";
            private int count;

            internal void SetSession(int? currentSession)
            {
                if (session == currentSession) return;
                session = currentSession;
                reason = "";
                count = 0;
            }

            internal static bool IsNativeRefusal(bool originalRan, bool pending, string rejection) =>
                originalRan && !pending && string.Equals(rejection, NativeReason, StringComparison.Ordinal);

            internal static string Classify(SessionDecision decision)
            {
                if (decision == null || decision.Issues == null || decision.Issues.Length == 0)
                    return "inventory";
                string first = decision.Issues[0].Kind;
                return first == "no-handshake" || first == "inventory" || first == "invalid"
                    ? first : "mismatch";
            }

            internal void Record(string kind)
            {
                if (!session.HasValue) return;
                reason = kind;
                if (count < int.MaxValue) count++;
            }

            internal void Admitted() => reason = "";

            internal HostContext Snapshot(string world) => new HostContext
            {
                world = world,
                refusal = world == "hosting" ? reason : "",
                refusals = world == "hosting" ? count : 0
            };
        }
    }
}
