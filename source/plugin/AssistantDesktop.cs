using System;
using System.IO;
using System.Net;
using System.Text;
using System.Threading;
using UnityEngine;

namespace PlanetCrafterPlayerSync
{
    internal static class AssistantDesktop
    {
        internal const int QuestionBytes = 1200;
        private const int ReplyBytes = 64 * 1024;
        private const int MessageCount = 16;
        private const int TextBytes = 12 * 1024;
        private const int DeadlineMilliseconds = 8000;
        internal const string SessionPath = ErrorDelivery.SessionPath + "?assistant=1";
        internal const string BridgePath = "/api/assistant/bridge";

        [Serializable]
        private sealed class Request
        {
            public string session;
            public string question;
        }

        [Serializable]
        internal sealed class Message
        {
            public string role = "";
            public string text = "";
        }

        [Serializable]
        internal sealed class Reply
        {
            public bool enabled = false;
            public bool busy = false;
            public Message[] messages = null;
            public string error = "";
        }

        internal sealed class Update
        {
            internal string Csrf;
            internal Reply Conversation;
        }

        internal static Update Poll(string session, string question, string csrf, CancellationToken stop) =>
            Poll(session, question, csrf, stop, Exchange);

        internal static Update Poll(string session, string question, string csrf, CancellationToken stop,
            Func<string, string, string, CancellationToken, string> exchange)
        {
            if (!DraftWriter.ValidId(session) ||
                (question != "" && (string.IsNullOrWhiteSpace(question) || Encoding.UTF8.GetByteCount(question) > QuestionBytes)))
                return null;
            try
            {
                stop.ThrowIfCancellationRequested();
                if (csrf == null)
                {
                    var info = JsonUtility.FromJson<ErrorDelivery.SessionInfo>(
                        exchange(SessionPath, null, null, stop));
                    if (info?.session != session || !ErrorDelivery.SafeToken(info.csrf, 16, 128))
                        return null;
                    csrf = info.csrf;
                }
                stop.ThrowIfCancellationRequested();
                var payload = JsonUtility.ToJson(new Request { session = session, question = question });
                var reply = JsonUtility.FromJson<Reply>(exchange(BridgePath, payload, csrf, stop));
                stop.ThrowIfCancellationRequested();
                if (!Valid(reply))
                    return null;
                return new Update { Csrf = csrf, Conversation = reply };
            }
            catch (Exception error) when (error is WebException || error is IOException ||
                error is ArgumentException || error is InvalidOperationException || error is OperationCanceledException)
            {
                if (error is WebException web)
                    web.Response?.Dispose();
                return null;
            }
        }

        private static bool Valid(Reply reply)
        {
            if (reply?.messages == null || reply.messages.Length > MessageCount ||
                (reply.error != null && Encoding.UTF8.GetByteCount(reply.error) > TextBytes))
                return false;
            foreach (var message in reply.messages)
                if (message == null || (message.role != "user" && message.role != "assistant") ||
                    string.IsNullOrEmpty(message.text) || Encoding.UTF8.GetByteCount(message.text) > TextBytes)
                    return false;
            return true;
        }

        private static string Exchange(string path, string payload, string csrf, CancellationToken stop) =>
            ErrorDelivery.Exchange(path, payload, csrf, DeadlineMilliseconds,
                payload == null ? 4096 : ReplyBytes, stop, allowAccepted: payload != null);
    }
}
