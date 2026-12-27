using System;
using System.IO;
using System.Net;
using System.Text;
using System.Threading;

namespace PlanetCrafterPlayerSync
{
    internal static class SteamFriendDesktop
    {
        private const string Local = "http://127.0.0.1:48120";
        private const int TimeoutMilliseconds = 3000;
        private static readonly Encoding Utf8 = new UTF8Encoding(false, true);

        internal static SteamFriendPollResult Poll(SteamFriendProtocol.Request poll, CancellationToken stop)
        {
            return SteamFriendPolling.Poll(poll, stop, Exchange);
        }

        internal static SteamPlayProtocol.Reply PollPlay(SteamPlayProtocol.Request poll, CancellationToken stop)
        {
            return Poll<SteamPlayProtocol.Reply>("/api/play/bridge", SteamFriendProtocol.Encode(poll), stop);
        }

        internal static SteamInviteBridge.Reply PollInvite(SteamInviteContext.Request poll,
            SteamInviteContext.HostContext context, CancellationToken stop)
        {
            var info = SteamFriendPolling.ReadDesktopInfo(Exchange("/api/desktop-info", null, null, stop));
            string payload = SteamInviteContext.EncodePoll(poll, context, info);
            var reply = SteamFriendProtocol.Decode<SteamInviteBridge.Reply>(Exchange("/api/invite/bridge", payload, info.csrf, stop));
            if (reply?.protocol != SteamFriendPolling.DesktopProtocol)
                throw new SteamFriendPolling.DesktopUpgradeRequired();
            return reply;
        }

        private static T Poll<T>(string endpoint, string payload, CancellationToken stop)
        {
            var info = SteamFriendPolling.ReadDesktopInfo(Exchange("/api/desktop-info", null, null, stop));
            return SteamFriendProtocol.Decode<T>(Exchange(endpoint, payload, info.csrf, stop));
        }

        private static string Exchange(string path, string json, string csrf, CancellationToken stop)
        {
            stop.ThrowIfCancellationRequested();
            var request = (HttpWebRequest)WebRequest.Create(Local + path);
            request.Proxy = null;
            request.AllowAutoRedirect = false;
            request.KeepAlive = false;
            request.Timeout = request.ReadWriteTimeout = TimeoutMilliseconds;
            request.Method = json == null ? "GET" : "POST";
            using (stop.Register(request.Abort))
            using (var timeout = new Timer(_ => request.Abort(), null, TimeoutMilliseconds, Timeout.Infinite))
            {
                try
                {
                    if (json != null)
                    {
                        byte[] data = Utf8.GetBytes(json);
                        if (data.Length > SteamFriendProtocol.MaxBody)
                            throw new IOException("Steam Friends request exceeds its size limit.");
                        request.ContentType = "application/json";
                        request.Headers["Origin"] = Local;
                        request.Headers["X-CSRF-Token"] = csrf;
                        request.ContentLength = data.Length;
                        using (var body = request.GetRequestStream())
                            body.Write(data, 0, data.Length);
                    }
                    using (var response = (HttpWebResponse)request.GetResponse())
                    {
                        int limit = json == null ? 4096 : SteamFriendProtocol.MaxBody;
                        if (response.StatusCode != HttpStatusCode.OK || response.ContentLength > limit)
                            throw new IOException("Unexpected Steam Friends response.");
                        using (var stream = response.GetResponseStream())
                        {
                            if (stream == null)
                                throw new IOException("Steam Friends response is empty.");
                            var data = new byte[limit + 1];
                            int used = 0;
                            while (used < data.Length)
                            {
                                int read = stream.Read(data, used, data.Length - used);
                                if (read == 0) break;
                                used += read;
                            }
                            if (used > limit)
                                throw new IOException("Steam Friends response exceeds its size limit.");
                            return Utf8.GetString(data, 0, used);
                        }
                    }
                }
                catch (WebException error)
                {
                    error.Response?.Dispose();
                    throw;
                }
            }
        }
    }
}
