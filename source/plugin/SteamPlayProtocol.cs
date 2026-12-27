using Newtonsoft.Json;
using static PlanetCrafterPlayerSync.SteamFriendProtocol;

namespace PlanetCrafterPlayerSync
{
    internal static class SteamPlayProtocol
    {
        internal const int PlayChannel = 0x5054;
        internal const int MaxFriendsToScan = 2048;
        internal const int MaxNativePeers = 24;
        internal const int FriendsPerFrame = 12;
        internal const float StartupWindow = 180f;

        internal static bool CompleteRoster(int listed, int scanned, int playing) =>
            listed >= 0 && listed <= MaxFriendsToScan && scanned == listed &&
            playing >= 0 && playing <= scanned && playing <= MaxRoster;

        internal static bool AllowedPeer(ulong self, ulong peer, bool isFriend, bool isPlaying) =>
            self != 0 && peer != 0 && self != peer && isFriend && isPlaying;

        internal sealed class Request
        {
            public int protocol = SteamFriendPolling.DesktopProtocol;
            public string session;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)] public string self;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)] public Friend[] friends;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)] public Frame[] rx;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)] public string[] ack;

            internal bool IsBootstrap => self == null;
        }

        internal sealed class Reply
        {
            public bool ok = false;
            public bool armed = false;
            public Frame[] tx = null;
        }
    }
}
