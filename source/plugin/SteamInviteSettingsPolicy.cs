using System;
using System.Security.Cryptography;
using System.Text;

namespace PlanetCrafterPlayerSync
{
    internal sealed class SteamInviteSettingsCommand
    {
        public string action, nonce, id, peer, session, target, manifest, generation, before, after;
        public long expires;
        public bool share;

        internal bool SameScope(SteamInviteSettingsCommand other) =>
            other != null && nonce == other.nonce && id == other.id && peer == other.peer &&
            session == other.session && target == other.target && manifest == other.manifest &&
            generation == other.generation && share == other.share;

        internal bool SameOffer(SteamInviteSettingsCommand other) =>
            SameScope(other) && expires == other.expires && before == other.before && after == other.after;
    }

    internal sealed class SteamInviteSettingsProof
    {
        public string nonce, status;
        public string effective;
    }

    internal enum SteamInviteSettingsReadback { Unchanged, Invalidated, Recovered }

    // A signed settings digest is usable only while the live entries still
    // reproduce its pre-admission vector. No digest is computed for drift.
    internal sealed class SteamInviteSettingsProjection
    {
        private readonly string expected, digest;
        internal bool Verified { get; private set; } = true;
        internal string Vector => Verified ? expected : null;
        internal string Digest => Verified ? digest : null;

        internal SteamInviteSettingsProjection(string expected, string digest)
        {
            this.expected = expected;
            this.digest = digest;
        }

        internal SteamInviteSettingsReadback Observe(string actual) => Observe(actual != null && actual == expected);

        internal SteamInviteSettingsReadback Observe(bool current)
        {
            if (current == Verified) return SteamInviteSettingsReadback.Unchanged;
            Verified = current;
            return current ? SteamInviteSettingsReadback.Recovered : SteamInviteSettingsReadback.Invalidated;
        }
    }

    internal static class SteamInviteSettingsPolicy
    {
        internal const string PluginId = "com.frozenshtoldts.inventorystacking";
        internal const string Version = "2.0.7";
        internal static readonly SessionSettingPolicy.Schema Schema = SessionSettingPolicy.Find(PluginId, Version);
        internal const int StackSize = 0, DroneItems = 1, MultiRocket = 2, RemoteCraft = 3, CraftRadius = 4;

        internal static bool CanApply(SteamInviteSettingsCommand offer, long utc, out object[] desired)
        {
            desired = null;
            if (offer?.action != "apply" || offer.expires <= utc || offer.expires - utc > 67)
                return false;
            var original = SessionSettingPolicy.Decode(Schema, offer.before);
            var next = SessionSettingPolicy.Decode(Schema, offer.after);
            if (original == null || next == null || !Equals(original[MultiRocket], next[MultiRocket]) ||
                !Equals(original[RemoteCraft], next[RemoteCraft]) || offer.before == offer.after ||
                (float)next[CraftRadius] % 1f != 0 ||
                SessionSettingPolicy.Encode(Schema, original) != offer.before ||
                SessionSettingPolicy.Encode(Schema, next) != offer.after)
                return false;
            desired = next;
            return true;
        }

        internal static bool MatchesPoll(SteamInviteSettingsCommand offer, SteamInvitePolicy.Ticket ticket,
            string session, string target) =>
            ticket != null && offer != null && offer.id == ticket.id && offer.peer == ticket.peer &&
            offer.session == session && offer.target == target && LowerHex(offer.id, 32) &&
            LowerHex(offer.nonce, 32) && LowerHex(offer.session, 32) && LowerHex(offer.generation, 32) &&
            LowerHex(offer.target, 64) && LowerHex(offer.manifest, 64);

        internal static bool LowerHex(string text, int length)
        {
            if (text?.Length != length) return false;
            foreach (char ch in text)
                if (!(ch >= '0' && ch <= '9') && !(ch >= 'a' && ch <= 'f'))
                    return false;
            return true;
        }

        internal static string Digest(string vector)
        {
            using var sha = SHA256.Create();
            return BitConverter.ToString(sha.ComputeHash(Encoding.UTF8.GetBytes(vector)))
                .Replace("-", "").ToLowerInvariant();
        }
    }
}
