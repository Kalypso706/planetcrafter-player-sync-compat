using System;
using System.Text;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Logging;
using UnityEngine;

namespace PlanetCrafterPlayerSync
{
    internal sealed class AssistantWindow
    {
        private const float PollSeconds = 2.5f;
        private const float RetrySeconds = 5f;
        private const float HistoryHeight = 304f;
        private const float TextWidth = 779f;
        private readonly ManualLogSource log;
        private Task<AssistantDesktop.Update> request;
        private Task closingRequest;
        private CancellationTokenSource stop;
        private AssistantDesktop.Reply reply;
        private string session, csrf, transcript, sendError;
        private string draft = "";
        private Vector2 scroll;
        private float nextPoll, contentHeight;
        private bool visible, sending, refreshScroll, outage;
        private int polls, sent, failed, cancelled;

        internal AssistantWindow(ManualLogSource log) => this.log = log;

        internal void Open(string session)
        {
            this.session = session;
            visible = true;
            csrf = sendError = null;
            reply = null;
            draft = "";
            transcript = "";
            nextPoll = 0f;
            outage = false;
            refreshScroll = true;
        }

        internal void Close()
        {
            if (!visible)
                return;
            visible = false;
            if (request != null && closingRequest == null)
            {
                cancelled++;
                var pending = stop;
                // Abort may close a socket. Keep it off the game thread.
                closingRequest = Task.Run(pending.Cancel);
            }
            log.LogInfo($"AI Assistant closed polls={polls} sent={sent} failed={failed} cancelled={cancelled}");
            session = csrf = transcript = sendError = null;
            reply = null;
            draft = "";
        }

        internal void Tick(float now)
        {
            if (request != null)
            {
                if (!request.IsCompleted || closingRequest?.IsCompleted == false)
                    return;
                var update = request.Status == TaskStatus.RanToCompletion ? request.Result : null;
                _ = request.Exception;
                _ = closingRequest?.Exception;
                request = null;
                stop.Dispose();
                stop = null;
                if (closingRequest != null)
                {
                    closingRequest = null;
                    sending = false;
                    return;
                }
                if (visible)
                    Apply(update, now);
                sending = false;
            }
            if (visible && now >= nextPoll)
                Start("");
        }

        private void Apply(AssistantDesktop.Update update, float now)
        {
            if (update == null)
            {
                failed++;
                csrf = null;
                nextPoll = now + RetrySeconds;
                if (sending)
                    sendError = "Send unconfirmed. Check the conversation before retrying.";
                if (!outage)
                    log.LogWarning("AI Assistant could not confirm the desktop session or response.");
                outage = true;
                return;
            }
            if (sending && update.Conversation.enabled)
            {
                draft = "";
                sent++;
            }
            else if (!sending)
                polls++;
            outage = false;
            csrf = update.Csrf;
            reply = update.Conversation;
            nextPoll = now + PollSeconds;
            var text = new StringBuilder();
            if (reply.enabled && reply.messages != null)
                foreach (var message in reply.messages)
                    text.Append(message.role == "user" ? "You" : "Player Sync").Append('\n')
                        .Append(message.text).Append("\n\n");
            string current = text.ToString().TrimEnd();
            if (!string.Equals(current, transcript, StringComparison.Ordinal))
            {
                transcript = current;
                refreshScroll = true;
            }
        }

        private void Start(string question)
        {
            if (request != null)
                return;
            sending = question.Length != 0;
            if (sending)
                sendError = null;
            string active = session, token = csrf;
            stop = new CancellationTokenSource();
            CancellationToken cancellation = stop.Token;
            request = Task.Run(() => AssistantDesktop.Poll(active, question, token, cancellation));
        }

        internal void Draw(GUIStyle plainText)
        {
            bool previousEnabled = GUI.enabled;
            bool enabled = reply?.enabled == true && !outage;
            bool busy = sending || (enabled && reply?.busy == true);
            string explanation = outage ? "Reconnect to the active game in Player Sync desktop."
                : reply == null ? "Checking the desktop connection…"
                : enabled ? "Ask about mods, errors, or joining a session."
                : "Enable AI Assistant in Player Sync desktop to start.";
            GUI.Label(new Rect(18f, 51f, 804f, 28f), explanation, plainText);

            string history = string.IsNullOrEmpty(transcript) ? "" : transcript;
            if (refreshScroll)
            {
                contentHeight = Mathf.Max(HistoryHeight, plainText.CalcHeight(new GUIContent(history), TextWidth));
                scroll = new Vector2(0f, contentHeight);
                refreshScroll = false;
            }
            scroll = GUI.BeginScrollView(new Rect(18f, 82f, 804f, HistoryHeight), scroll,
                new Rect(0f, 0f, TextWidth, contentHeight));
            try { GUI.Label(new Rect(0f, 0f, TextWidth, contentHeight), history, plainText); }
            finally { GUI.EndScrollView(); }

            GUI.enabled = previousEnabled && enabled && !busy;
            draft = GUI.TextArea(new Rect(18f, 400f, 804f, 68f), draft, AssistantDesktop.QuestionBytes);
            bool fits = Encoding.UTF8.GetByteCount(draft) <= AssistantDesktop.QuestionBytes;
            GUI.enabled = previousEnabled && enabled && !busy && request == null &&
                fits && !string.IsNullOrWhiteSpace(draft);
            if (GUI.Button(new Rect(708f, 479f, 114f, 32f), "Send"))
                Start(draft.Trim());
            GUI.enabled = previousEnabled;
            string status = busy ? "Waiting for the assistant…" : !fits ? "Shorten your question."
                : sendError ?? reply?.error ?? "";
            GUI.Label(new Rect(18f, 476f, 674f, 48f), status, plainText);
        }
    }
}
