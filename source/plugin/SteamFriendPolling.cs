using System;
using System.IO;
using System.Net;
using System.Text;
using System.Threading;
using Newtonsoft.Json;
using static PlanetCrafterPlayerSync.SteamFriendProtocol;

namespace PlanetCrafterPlayerSync
{
    internal enum SteamFriendPollOutcome
    {
        Waiting, Delivered, Unsupported, Timeout, Connection, Rejected, InvalidResponse, Cancelled, Unexpected
    }

    internal readonly struct SteamFriendPollResult
    {
        internal readonly SteamFriendPollOutcome Outcome;
        internal readonly Reply Reply;
        internal readonly bool MayHavePosted;

        internal SteamFriendPollResult(SteamFriendPollOutcome outcome, bool mayHavePosted = false, Reply reply = null)
        {
            Outcome = outcome;
            MayHavePosted = mayHavePosted;
            Reply = reply;
        }
    }

    internal static class SteamFriendPolling
    {
        internal const int DesktopProtocol = 5;
        internal const string DesktopEdition = "player-sync-session";

        internal sealed class DesktopUpgradeRequired : IOException
        {
            internal DesktopUpgradeRequired() : base("Update Player Sync desktop and bridge to the same release.") { }
        }

        [Serializable] internal sealed class DesktopInfo
        {
            public string product = "";
            public string csrf = "";
            public string edition = "";
            public string version = "";
            public int protocol;
            public bool fullAuto;
            public bool inviteSessionSettings;
            public bool invitePreparedJoin;
        }

        internal static DesktopInfo ReadDesktopInfo(string json)
        {
            var info = Decode<DesktopInfo>(json);
            if (info == null || info.product != "planetcrafter-player-sync")
                throw new IOException("Player Sync did not return a desktop session.");
            if (info.protocol != DesktopProtocol || info.version != SessionPolicy.CurrentVersion ||
                info.edition != DesktopEdition || !info.fullAuto)
                throw new DesktopUpgradeRequired();
            if (!ValidToken(info.csrf))
                throw new IOException("Player Sync did not return a desktop session.");
            return info;
        }

        private static bool ValidToken(string token)
        {
            if (string.IsNullOrEmpty(token) || token.Length < 32 || token.Length > 128)
                return false;
            foreach (char c in token)
                if (!(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f'))
                    return false;
            return true;
        }

        internal static SteamFriendPollResult Poll(Request request, CancellationToken stop,
            Func<string, string, string, CancellationToken, string> exchange)
        {
            try
            {
                stop.ThrowIfCancellationRequested();
                ReadDesktopInfo(exchange("/api/desktop-info", null, null, stop));
                // This desktop has no Friends endpoint. Never send a roster or approval.
                return new SteamFriendPollResult(SteamFriendPollOutcome.Unsupported);
            }
            catch (OperationCanceledException)
            {
                return new SteamFriendPollResult(SteamFriendPollOutcome.Cancelled);
            }
            catch (DesktopUpgradeRequired)
            {
                return new SteamFriendPollResult(SteamFriendPollOutcome.Unsupported);
            }
            catch (WebException error)
            {
                var outcome = stop.IsCancellationRequested ? SteamFriendPollOutcome.Cancelled :
                    error.Status == WebExceptionStatus.ProtocolError ? SteamFriendPollOutcome.Rejected :
                    error.Status == WebExceptionStatus.Timeout || error.Status == WebExceptionStatus.RequestCanceled ?
                        SteamFriendPollOutcome.Timeout : SteamFriendPollOutcome.Connection;
                return new SteamFriendPollResult(outcome);
            }
            catch (Exception error) when (error is IOException || error is JsonException || error is DecoderFallbackException)
            {
                return new SteamFriendPollResult(SteamFriendPollOutcome.InvalidResponse);
            }
        }
    }

    internal enum SteamFriendPollTransition { None, Warn, Unsupported, Recovered }

    internal sealed class SteamFriendPollSchedule
    {
        internal const float NormalSeconds = 0.75f;
        internal const float ProbeSeconds = 30f;
        internal SteamFriendPollOutcome Last { get; private set; }
        internal int ConsecutiveFailures { get; private set; }
        internal bool LastKnownUnsupported { get; private set; }
        internal float RetrySeconds { get; private set; }

        internal SteamFriendPollTransition Record(SteamFriendPollOutcome outcome)
        {
            Last = outcome;
            if (outcome == SteamFriendPollOutcome.Delivered || outcome == SteamFriendPollOutcome.Unsupported)
            {
                bool unsupported = outcome == SteamFriendPollOutcome.Unsupported;
                bool recovered = LastKnownUnsupported || ConsecutiveFailures >= 3;
                var transition = unsupported ? (LastKnownUnsupported ? SteamFriendPollTransition.None : SteamFriendPollTransition.Unsupported) :
                    (recovered ? SteamFriendPollTransition.Recovered : SteamFriendPollTransition.None);
                LastKnownUnsupported = unsupported;
                ConsecutiveFailures = 0;
                RetrySeconds = unsupported ? ProbeSeconds : NormalSeconds;
                return transition;
            }
            if (outcome == SteamFriendPollOutcome.Cancelled) return SteamFriendPollTransition.None;
            if (ConsecutiveFailures < int.MaxValue) ConsecutiveFailures++;
            RetrySeconds = LastKnownUnsupported ? ProbeSeconds :
                Math.Min(ProbeSeconds, 1.5f * (1 << Math.Min(ConsecutiveFailures - 1, 5)));
            return ConsecutiveFailures == 3 ? SteamFriendPollTransition.Warn : SteamFriendPollTransition.None;
        }
    }
}
