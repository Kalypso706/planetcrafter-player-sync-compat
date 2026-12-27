using System;
using System.Diagnostics;
using System.Globalization;
using System.IO;
using System.Net;
using System.Net.Sockets;
using System.Text;
using System.Text.RegularExpressions;
using System.Threading;
using System.Threading.Tasks;
using UnityEngine;

namespace PlanetCrafterPlayerSync
{
    internal sealed class ErrorPreview
    {
        internal readonly string Mod;
        internal readonly string Summary;
        internal readonly (string Mod, string Summary) Group;
        internal readonly GameplayContext Gameplay;
        internal readonly RuntimeModSnapshot RuntimeChanges;
        private readonly string automaticSummary;

        internal ErrorPreview(string mod, string summary, string automaticSummary = null)
            : this(mod, summary, (mod, summary), automaticSummary, null, null) { }

        private ErrorPreview(string mod, string summary, (string Mod, string Summary) group,
            string automaticSummary, GameplayContext gameplay, RuntimeModSnapshot runtimeChanges)
        {
            Mod = mod;
            Summary = summary;
            Group = group;
            Gameplay = gameplay;
            RuntimeChanges = runtimeChanges;
            this.automaticSummary = automaticSummary;
        }

        internal ErrorPreview ForAutomaticReport()
        {
            string summary = Gameplay?.AutomaticSummary ?? automaticSummary;
            return summary == null ? this : new ErrorPreview("Other", summary, Group, automaticSummary, Gameplay, RuntimeChanges);
        }

        internal ErrorPreview WithAutomaticSummary(string value) =>
            value == null ? this : new ErrorPreview(Mod, Summary, Group, value, Gameplay, RuntimeChanges);

        internal ErrorPreview WithGameplayContext(GameplayContext value) =>
            ReferenceEquals(Gameplay, value) ? this : new ErrorPreview(Mod, Summary, Group, automaticSummary, value, RuntimeChanges);

        internal ErrorPreview WithRuntimeChanges(RuntimeModSnapshot value) =>
            ReferenceEquals(RuntimeChanges, value) ? this : new ErrorPreview(Mod, Summary, Group, automaticSummary, Gameplay, value);
    }

    // These methods run on a worker with frozen, reviewed report text.
    internal static class ErrorDelivery
    {
        private const string Local = "http://127.0.0.1:48120";
        internal const string OfficialService = "https://playersync.active-iq.com";
        internal const string SessionPath = "/api/game-session";
        private const string ReportPath = "/api/game-error";
        private const int MaxBody = 8192;
        private const int SessionMilliseconds = 6000;
        private const int SubmissionMilliseconds = 20000;
        private const int RetryBudgetMilliseconds = 90000;
        private const int MaximumAttempts = 3;
        private const int SummaryBytes = 720;
        private const int ModBytes = 112;
        private static readonly TimeSpan RedactionTimeout = TimeSpan.FromMilliseconds(100);
        private static readonly UTF8Encoding Utf8 = new UTF8Encoding(false, true);
        private static readonly Regex Home = new Regex(
            @"(?i)(?:[a-z]:[\\/]+Users[\\/]+|/home/|/Users/)[^/\\\r\n]+",
            RegexOptions.None, RedactionTimeout);
        private static readonly Regex Email = new Regex(
            @"(?i)[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}", RegexOptions.None, RedactionTimeout);
        private static readonly Regex LongSecret = new Regex(
            @"(?i)\b(?:authorization\b|(?:password|token|api[-_ ]?key)[ \t]*[:=]).*$",
            RegexOptions.None, RedactionTimeout);
        private static readonly Regex PrivateValue = new Regex(
            @"(?i)(?:\b(?:secret|invite[-_ ]?code)\s*[:=]\s*[^\s,;]+|\b(?:Bearer|Basic)[ \t]+[A-Za-z0-9._+\-/=]{8,})",
            RegexOptions.None, RedactionTimeout);
        // Apply these to both the logger and the message, before clipping. A
        // source can be supplied by a mod and is not necessarily a mod name.
        private static readonly Regex MultiplayerId = new Regex(
            @"[0-9]{15,}|\bSTEAM_[0-9]+:[0-9]+:[0-9]+|\[U:[0-9]+:[0-9]+\]|" +
            @"\bS2-[a-z0-9_+=/-]{6,}|\brun-[0-9a-f]{16,}|\b[0-9a-f]{32,}\b|" +
            @"\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}:[0-9]{1,5}\b|steam://\S+",
            RegexOptions.IgnoreCase | RegexOptions.CultureInvariant, RedactionTimeout);
        private static readonly Regex PrivateMessage = new Regex(
            @"\[(?:chat|whisper|private message)\]|\b(?:chat(?:[-_ ]?message)?|whisper|private message|" +
            @"(?:join|invite|world|session|lobby)[-_ ]?code|(?:steam|account|lobby|player)[-_ ]?id)\b\s*[:=]|" +
            @"\+(?:connect_lobby|connect)\s+",
            RegexOptions.IgnoreCase | RegexOptions.CultureInvariant, RedactionTimeout);
        private static readonly Regex ProfileFolder = new Regex(
            @"\bprofiles[\\/]+[^/\\]+", RegexOptions.IgnoreCase | RegexOptions.CultureInvariant, RedactionTimeout);
        private static readonly Regex UnityFrame = new Regex(
            @"(?m)^[ \t]*(?:at[ \t]+)?([A-Za-z_][A-Za-z0-9_.+]*\.[A-Za-z_][A-Za-z0-9_]*)[ \t]*\(",
            RegexOptions.None, RedactionTimeout);
        private static readonly char[] LineBreaks = { '\r', '\n', '\u0085', '\u2028', '\u2029' };

        [Serializable]
        internal sealed class SessionInfo
        {
            public string csrf = "";
            public string session = "";
            public string server = "";
            public int modDiagnosticsVersion = 0;
            public int modFailureVersion = 0;
            public int gameplayContextVersion = 0;
            public int droneCargoVersion = 0;
            public int runtimeChangesVersion = 0;
        }

        [Serializable]
        private class Report
        {
            public string id;
            public string session;
            public string server;
            public string mod;
            public string summary;
            public bool consent;
        }

        [Serializable]
        private class ReportWithDiagnostics : Report
        {
            public ModDiagnosticsSnapshot modDiagnostics;
        }

        [Serializable]
        private sealed class ReportWithGameplayContext : ReportWithDiagnostics
        {
            public GameplayContext gameplayContext;
        }

        private sealed class ReportWithFailure : Report
        {
            public ModDiagnosticsFailureSnapshot modDiagnostics;
        }

        [Serializable]
        private sealed class Receipt
        {
            public bool ok = false;
            public string id = "";
        }

        private sealed class TransientFailure
        {
            public object ok = null;
            public object error = null;
            public object retryable = null;
            public object retryAfterSeconds = null;
        }

        internal readonly struct AttemptResponse
        {
            internal const int TransportFailure = -1;
            internal readonly int Status, RetryAfterSeconds;
            internal readonly string Body;

            internal AttemptResponse(int status, string body = null, int retryAfterSeconds = 0)
            {
                Status = status;
                Body = body;
                RetryAfterSeconds = retryAfterSeconds;
            }
        }

        internal delegate AttemptResponse AttemptExchange(string path, string body, string csrf,
            int deadline, CancellationToken stop);

        internal sealed class RetryMetrics
        {
            private long attempts, posted, recovered, exhausted, canceled;
            internal long Attempts => Interlocked.Read(ref attempts);
            internal long Posted => Interlocked.Read(ref posted);
            internal long Recovered => Interlocked.Read(ref recovered);
            internal long Exhausted => Interlocked.Read(ref exhausted);
            internal long Canceled => Interlocked.Read(ref canceled);
            internal void Begin(bool retry) { if (retry) Interlocked.Increment(ref attempts); }
            internal void Post(bool retry) { if (retry) Interlocked.Increment(ref posted); }
            internal void Acknowledge(bool retry) { if (retry) Interlocked.Increment(ref recovered); }
            internal void Exhaust() => Interlocked.Increment(ref exhausted);
            internal void Cancel() => Interlocked.Increment(ref canceled);
        }

        private sealed class FrozenReport
        {
            internal readonly string Body;
            internal readonly bool Attached, HasGameplayContext, HasRuntimeChanges;

            internal FrozenReport(string body, bool attached, bool hasGameplayContext = false, bool hasRuntimeChanges = false)
            {
                Body = body;
                Attached = attached;
                HasGameplayContext = hasGameplayContext;
                HasRuntimeChanges = hasRuntimeChanges;
            }
        }

        internal static ErrorPreview Preview(string mod, string summary)
        {
            string suffix = "";
            if (string.Equals(mod, "Unity Log", StringComparison.OrdinalIgnoreCase) ||
                string.Equals(mod, "Unity", StringComparison.OrdinalIgnoreCase))
            {
                string frame = FirstUnityFrame(summary);
                if (frame != null)
                    suffix = " (" + frame + ")";
            }
            return new ErrorPreview(Clean(mod, ModBytes, "Unknown mod"),
                Clean(summary, SummaryBytes - suffix.Length, "An error was logged.") + suffix);
        }

        private static string FirstUnityFrame(string raw)
        {
            if (raw == null || raw.Length > 8192)
                return null;
            int lineBreak = raw.IndexOfAny(LineBreaks);
            if (lineBreak < 0)
                return null;
            try
            {
                var match = UnityFrame.Match(raw, lineBreak + 1);
                string first = null;
                for (int i = 0; match.Success && i < 12; i++, match = match.NextMatch())
                {
                    if (match.Groups[1].Length > 160) continue;
                    string method = match.Groups[1].Value;
                    if (MultiplayerId.IsMatch(method)) continue;
                    if (first == null) first = method;
                    if (!method.StartsWith("UnityEngine.", StringComparison.Ordinal) &&
                        !method.StartsWith("System.", StringComparison.Ordinal))
                        return method;
                }
                return first;
            }
            catch (RegexMatchTimeoutException)
            {
                return null;
            }
        }

        private static string Clean(string raw, int maxBytes, string fallback)
        {
            string text = raw ?? "";
            int end = text.IndexOfAny(LineBreaks);
            if (end >= 0)
                text = text.Substring(0, end);
            end = text.IndexOf("Stack trace:", StringComparison.OrdinalIgnoreCase);
            if (end >= 0)
                text = text.Substring(0, end);
            // A large or partial value may contain part of a credential.
            if (text.Length > 8192)
                return "[Error text exceeded the preview limit.]";
            var normalized = new StringBuilder(text.Length);
            foreach (char character in text)
            {
                if (character == '\t')
                    normalized.Append(' ');
                else if (!char.IsControl(character) && char.GetUnicodeCategory(character) != UnicodeCategory.Format)
                    normalized.Append(character);
            }
            try
            {
                text = LongSecret.Replace(normalized.ToString(), "<redacted>");
                var privateMessage = PrivateMessage.Match(text);
                if (privateMessage.Success)
                    text = text.Substring(0, privateMessage.Index) + "<redacted>";
                text = PrivateValue.Replace(text, "<redacted>");
                text = MultiplayerId.Replace(text, "<redacted>");
                text = ProfileFolder.Replace(text, "profiles/<profile>");
                text = Home.Replace(text, "<user folder>");
                text = Email.Replace(text, "<email>").Trim();
                if (text.Length == 0)
                    return fallback;
                return Clip(text, maxBytes);
            }
            catch (Exception error) when (error is RegexMatchTimeoutException || error is EncoderFallbackException)
            {
                return "[Error text could not be safely prepared.]";
            }
        }

        private static string Clip(string text, int maxBytes)
        {
            if (Utf8.GetByteCount(text) <= maxBytes)
                return text;
            int end = 0;
            int remaining = maxBytes - 3;
            while (end < text.Length)
            {
                char next = text[end];
                int width = char.IsHighSurrogate(next) ? 2 : 1;
                int bytes = width == 2 ? 4 : next < 0x80 ? 1 : next < 0x800 ? 2 : 3;
                if (remaining < bytes)
                    break;
                end += width;
                remaining -= bytes;
            }
            return text.Substring(0, end).TrimEnd() + "…";
        }

        internal static SaveResult SaveLocal(string root, string id, ErrorPreview preview)
        {
            if (!DraftWriter.ValidId(id) || preview == null)
                return SaveResult.Failed("The error report is incomplete.", id);
            var result = DraftWriter.Save(new DraftInput(root, "bug", preview.Summary, false, id, preview.Mod), null);
            if (result.Error == null)
                result.Note = "Local draft saved. Open the desktop app to review it.";
            return result;
        }

        internal static SaveResult Submit(string root, string id, string session, ErrorPreview preview) =>
            Submit(root, id, session, preview, Exchange);

        internal static SaveResult Submit(string root, string id, string session, ErrorPreview preview,
            Func<string, string, string, string> exchange) =>
            Submit(root, id, session, preview, exchange, null, null, null, null);

        internal static SaveResult SubmitDiagnosticError(string root, string id, string session, ErrorPreview preview,
            Func<bool> authorized, Func<ModDiagnosticsSnapshot> diagnostics, Func<bool> diagnosticAuthorized,
            Action diagnosticsAcknowledged, bool automaticForm, Func<string, string, string, string> exchange = null) =>
            Submit(root, id, session, preview, exchange ?? Exchange, authorized, diagnostics, diagnosticAuthorized,
                diagnosticsAcknowledged, automaticForm);

        private static SaveResult Submit(string root, string id, string session, ErrorPreview preview,
            Func<string, string, string, string> exchange, Func<bool> authorized,
            Func<ModDiagnosticsSnapshot> diagnostics, Func<bool> diagnosticAuthorized, Action diagnosticsAcknowledged,
            bool automaticForm = false)
        {
            if (!DraftWriter.ValidId(id) || preview == null)
                return SaveResult.Failed("The error report is incomplete.", id);
            var outgoing = automaticForm ? preview.ForAutomaticReport() : preview;
            string receipt = RequestReceipt(id, session, outgoing, exchange, authorized,
                diagnostics, diagnosticAuthorized, diagnosticsAcknowledged);
            return ConfirmOrDraft(root, id, preview, receipt);
        }

        internal static async Task<SaveResult> SubmitAutomaticError(string root, string id, string session,
            ErrorPreview preview, Func<bool> authorized, Func<ModDiagnosticsSnapshot> diagnostics,
            Func<bool> diagnosticAuthorized, Action diagnosticsAcknowledged, CancellationToken stop,
            RetryMetrics metrics)
        {
            if (!DraftWriter.ValidId(id) || preview == null)
                return SaveResult.Failed("The error report is incomplete.", id);
            string receipt = await RequestAutomaticReceipt(id, session, preview.ForAutomaticReport(), authorized,
                diagnostics, diagnosticAuthorized, diagnosticsAcknowledged, stop, metrics).ConfigureAwait(false);
            return ConfirmOrDraft(root, id, preview, receipt);
        }

        private static SaveResult ConfirmOrDraft(string root, string id, ErrorPreview preview, string receipt)
        {
            if (receipt != null)
                return new SaveResult { Id = id, Receipt = receipt, Note = "Report submitted." };
            var draft = SaveLocal(root, id, preview);
            if (draft.Error == null)
                draft.Note = "The desktop submission was unconfirmed. A local draft was saved.";
            return draft;
        }

        internal static string RequestReceipt(string id, string session, ErrorPreview preview) =>
            RequestReceipt(id, session, preview, Exchange);

        internal static string RequestFailureReceipt(string id, string session, Func<bool> authorized,
            Func<ModDiagnosticsFailureSnapshot> diagnostics, Action diagnosticsAcknowledged,
            Func<string, string, string, string> exchange = null) =>
            RequestReceipt(id, session, new ErrorPreview(ModFailureCapture.ReportMod, ModFailureCapture.ReportSummary),
                exchange ?? Exchange, authorized, diagnostics, authorized, diagnosticsAcknowledged,
                requireDiagnostics: true, requireFailure: true);

        internal static string RequestReceipt(string id, string session, ErrorPreview preview,
            Func<string, string, string, string> exchange, Func<bool> authorized = null,
            Func<ModDiagnosticsSnapshot> diagnostics = null, Func<bool> diagnosticAuthorized = null,
            Action diagnosticsAcknowledged = null, bool requireDiagnostics = false, bool requireFailure = false)
        {
            if (!DraftWriter.ValidId(id) || !DraftWriter.ValidId(session) || preview == null ||
                preview.Mod == ModDiagnosticsCapture.DroneCargoReportMod || authorized?.Invoke() == false)
                return null;
            try
            {
                var info = ReadSession(exchange(SessionPath, null, null), session);
                if (info == null || authorized?.Invoke() == false)
                    return null;
                var report = FreezeReport(id, session, preview, info, diagnostics, diagnosticAuthorized,
                    requireDiagnostics, requireFailure);
                if (report == null) return null;
                if (authorized?.Invoke() == false) return null;
                // Recheck after building the evidence. A declined attachment
                // still leaves an explicitly submitted ordinary report valid.
                if (report.Attached && !diagnosticAuthorized())
                {
                    if (requireDiagnostics) return null;
                    report = new FrozenReport(PlainBody(id, session, preview), false);
                }
                string receipt = ReadReceipt(exchange(ReportPath, report.Body, info.csrf));
                if (receipt != null && report.Attached) diagnosticsAcknowledged?.Invoke();
                return receipt;
            }
            catch (Exception error) when (error is WebException || error is IOException ||
                error is ArgumentException || error is InvalidOperationException || error is Newtonsoft.Json.JsonException)
            {
                if (error is WebException web)
                    web.Response?.Dispose();
                return null;
            }
        }

        private static SessionInfo ReadSession(string body, string session)
        {
            if (string.IsNullOrEmpty(body)) return null;
            var info = JsonUtility.FromJson<SessionInfo>(body);
            return info != null && info.session == session && info.server == OfficialService &&
                SafeToken(info.csrf, 16, 128) ? info : null;
        }

        private static string ReadReceipt(string body)
        {
            if (string.IsNullOrEmpty(body)) return null;
            var receipt = JsonUtility.FromJson<Receipt>(body);
            return receipt != null && receipt.ok && SafeToken(receipt.id, 1, 100) ? receipt.id : null;
        }

        private static string PlainBody(string id, string session, ErrorPreview preview) =>
            JsonUtility.ToJson(new Report
            {
                id = id, session = session, server = OfficialService, mod = preview.Mod,
                summary = preview.Summary, consent = true
            });

        private static bool CanAttach(SessionInfo info, bool requireFailure, bool requireDroneCargo) =>
            info.modDiagnosticsVersion == 1 && (!requireFailure || info.modFailureVersion == 1) &&
            (!requireDroneCargo || info.droneCargoVersion == 1);

        private static FrozenReport FreezeReport(string id, string session, ErrorPreview preview, SessionInfo info,
            Func<ModDiagnosticsSnapshot> diagnostics, Func<bool> diagnosticAuthorized,
            bool requireDiagnostics, bool requireFailure, bool requireDroneCargo = false)
        {
            string body = null;
            bool hasGameplayContext = false;
            bool hasRuntimeChanges = false;
            if (CanAttach(info, requireFailure, requireDroneCargo) &&
                diagnostics != null && diagnosticAuthorized?.Invoke() == true)
            {
                var snapshot = diagnostics();
                if (requireFailure && snapshot is ModDiagnosticsFailureSnapshot failure)
                    body = SteamFriendProtocol.Encode(new ReportWithFailure
                    {
                        id = id, session = session, server = OfficialService, mod = preview.Mod,
                        summary = preview.Summary, consent = true, modDiagnostics = failure
                    });
                else if (!requireFailure && snapshot != null && !(snapshot is ModDiagnosticsFailureSnapshot) &&
                    requireDroneCargo == (snapshot is ModDroneCargoSnapshot))
                {
                    bool ordinary = !requireDroneCargo &&
                        !(preview.Mod == ModDiagnosticsCapture.WarningReportMod &&
                          preview.Summary == ModDiagnosticsCapture.WarningReportSummary) &&
                        preview.Mod != ModFailureCapture.ReportMod;
                    hasGameplayContext = ordinary && info.gameplayContextVersion == 1 && preview.Gameplay != null;
                    hasRuntimeChanges = ordinary && info.runtimeChangesVersion == 1 && preview.RuntimeChanges != null;
                    ReportWithDiagnostics report = hasGameplayContext
                        ? new ReportWithGameplayContext { gameplayContext = preview.Gameplay }
                        : new ReportWithDiagnostics();
                    report.id = id;
                    report.session = session;
                    report.server = OfficialService;
                    report.mod = preview.Mod;
                    report.summary = preview.Summary;
                    report.consent = true;
                    report.modDiagnostics = hasRuntimeChanges
                        ? new ModDiagnosticsRuntimeSnapshot(snapshot, preview.RuntimeChanges)
                        : snapshot;
                    body = SteamFriendProtocol.Encode(report);
                    if (hasRuntimeChanges && Utf8.GetByteCount(body) > MaxBody)
                    {
                        hasRuntimeChanges = false;
                        report.modDiagnostics = snapshot;
                        body = SteamFriendProtocol.Encode(report);
                    }
                }
                if (body != null && diagnosticAuthorized())
                    return new FrozenReport(body, true, hasGameplayContext, hasRuntimeChanges);
            }
            return requireDiagnostics ? null : new FrozenReport(PlainBody(id, session, preview), false);
        }

        internal static Task<string> RequestDroneCargoReceipt(string id, string session, int count,
            Func<bool> authorized, Action diagnosticsAcknowledged, CancellationToken stop, RetryMetrics metrics,
            AttemptExchange exchange = null, Func<long> elapsedMilliseconds = null,
            Func<int, CancellationToken, Task> delay = null)
        {
            if (count < 1 || count > ModDiagnosticsCapture.CounterLimit) return Task.FromResult<string>(null);
            return RequestAutomaticReceipt(id, session,
                new ErrorPreview(ModDiagnosticsCapture.DroneCargoReportMod, ModDiagnosticsCapture.DroneCargoReportSummary),
                authorized, () => new ModDroneCargoSnapshot(count), authorized, diagnosticsAcknowledged,
                stop, metrics, requireDiagnostics: true, exchange: exchange,
                elapsedMilliseconds: elapsedMilliseconds, delay: delay);
        }

        // Called only by automatic workers. Once the first POST is attempted,
        // the entire body stays fixed, including typed attachments. A fresh
        // lookup can update CSRF but cannot change the report or its scope.
        internal static async Task<string> RequestAutomaticReceipt(string id, string session, ErrorPreview preview,
            Func<bool> authorized, Func<ModDiagnosticsSnapshot> diagnostics, Func<bool> diagnosticAuthorized,
            Action diagnosticsAcknowledged, CancellationToken stop, RetryMetrics metrics,
            bool requireDiagnostics = false, bool requireFailure = false, AttemptExchange exchange = null,
            Func<long> elapsedMilliseconds = null, Func<int, CancellationToken, Task> delay = null)
        {
            if (!DraftWriter.ValidId(id) || !DraftWriter.ValidId(session) || preview == null) return null;
            bool requireDroneCargo = preview.Mod == ModDiagnosticsCapture.DroneCargoReportMod;
            if (requireDroneCargo)
            {
                if (requireFailure || preview.Summary != ModDiagnosticsCapture.DroneCargoReportSummary) return null;
                requireDiagnostics = true;
            }
            if (elapsedMilliseconds == null)
            {
                var timer = Stopwatch.StartNew();
                elapsedMilliseconds = () => timer.ElapsedMilliseconds;
            }
            exchange ??= SendAttempt;
            delay ??= (milliseconds, token) => Task.Delay(milliseconds, token);
            FrozenReport report = null;
            bool Active() => !stop.IsCancellationRequested && authorized?.Invoke() == true &&
                (!(report?.Attached == true || requireDiagnostics) || diagnosticAuthorized?.Invoke() == true);
            int Remaining() => (int)Math.Max(0, RetryBudgetMilliseconds - elapsedMilliseconds());
            string Revoked()
            {
                metrics?.Cancel();
                return null;
            }
            string OutOfTime()
            {
                metrics?.Exhaust();
                return null;
            }

            try
            {
                for (int attempt = 0; attempt < MaximumAttempts; attempt++)
                {
                    if (!Active()) return Revoked();
                    int remaining = Remaining();
                    if (remaining == 0) return OutOfTime();
                    bool retry = attempt != 0;
                    metrics?.Begin(retry);
                    var answer = exchange(SessionPath, null, null, Math.Min(SessionMilliseconds, remaining), stop);
                    if (!Active()) return Revoked();
                    if (answer.Status == 200)
                    {
                        var info = ReadSession(answer.Body, session);
                        if (info == null) return null;
                        if ((report?.Attached == true || requireDroneCargo) && !CanAttach(info, requireFailure, requireDroneCargo))
                            return requireDroneCargo ? Revoked() : null;
                        if (report?.HasGameplayContext == true && info.gameplayContextVersion != 1)
                            return Revoked();
                        if (report?.HasRuntimeChanges == true && info.runtimeChangesVersion != 1)
                            return Revoked();
                        report ??= FreezeReport(id, session, preview, info, diagnostics, diagnosticAuthorized,
                            requireDiagnostics, requireFailure, requireDroneCargo);
                        if (report == null) return null;
                        if (!Active()) return Revoked();
                        remaining = Remaining();
                        if (remaining == 0) return OutOfTime();
                        metrics?.Post(retry);
                        answer = exchange(ReportPath, report.Body, info.csrf, Math.Min(SubmissionMilliseconds, remaining), stop);
                        if (answer.Status == 200)
                        {
                            string receipt = ReadReceipt(answer.Body);
                            if (receipt == null) return null;
                            metrics?.Acknowledge(retry);
                            if (report.Attached) diagnosticsAcknowledged?.Invoke();
                            return receipt;
                        }
                    }
                    if (!Active()) return Revoked();
                    if (!TryRetry(answer, out int requestedSeconds)) return null;
                    int wait = Math.Max(attempt == 0 ? 1000 : 5000, requestedSeconds * 1000);
                    if (attempt + 1 == MaximumAttempts || wait >= Remaining()) return OutOfTime();
                    await delay(wait, stop).ConfigureAwait(false);
                }
            }
            catch (OperationCanceledException) when (stop.IsCancellationRequested)
            {
                return Revoked();
            }
            catch (Exception error) when (error is ArgumentException || error is InvalidOperationException ||
                error is IOException || error is Newtonsoft.Json.JsonException)
            {
                // An invalid response never becomes another automatic send.
                return null;
            }
            return null;
        }

        internal static bool TryRetry(AttemptResponse answer, out int waitSeconds)
        {
            waitSeconds = 0;
            if (answer.Status == AttemptResponse.TransportFailure) return true;
            if (answer.Status == 429 || answer.Status == 503 || answer.Status == 504)
            {
                if (answer.RetryAfterSeconds >= 1 && answer.RetryAfterSeconds <= 86400)
                    waitSeconds = answer.RetryAfterSeconds;
                return true;
            }
            // The game-error route also returns 502 for permanent failures
            // and invalid upstream receipts. Require its typed positive signal.
            if (answer.Status != 502 || string.IsNullOrEmpty(answer.Body)) return false;
            try
            {
                var failure = SteamFriendProtocol.Decode<TransientFailure>(answer.Body);
                if (failure?.ok is not bool ok || ok || failure.retryable is not bool retryable || !retryable ||
                    failure.error is not string message || string.IsNullOrWhiteSpace(message))
                    return false;
                if (failure.retryAfterSeconds == null) return true;
                if (failure.retryAfterSeconds is not long seconds || seconds < 1 || seconds > 86400) return false;
                waitSeconds = (int)seconds;
                return true;
            }
            catch (Newtonsoft.Json.JsonException) { return false; }
        }

        internal static bool SafeToken(string text, int min, int max)
        {
            if (text == null || text.Length < min || text.Length > max)
                return false;
            foreach (char character in text)
                if (!(character >= '0' && character <= '9') && !(character >= 'a' && character <= 'z') &&
                    !(character >= 'A' && character <= 'Z') && character != '_' && character != '-')
                    return false;
            return true;
        }

        private static string Exchange(string path, string json, string csrf) =>
            Exchange(path, json, csrf, json == null ? SessionMilliseconds : SubmissionMilliseconds,
                MaxBody, CancellationToken.None);

        internal static string Exchange(string path, string json, string csrf, int deadline, int maxBody,
            CancellationToken stop, bool allowAccepted = false) =>
            ExchangeResponse(path, json, csrf, deadline, maxBody, stop, allowAccepted, acceptErrors: false).Body;

        private static AttemptResponse SendAttempt(string path, string body, string csrf, int deadline, CancellationToken stop)
        {
            try
            {
                return ExchangeResponse(path, body, csrf, deadline, MaxBody, stop, allowAccepted: false, acceptErrors: true);
            }
            catch (WebException error)
            {
                if (error.Response != null)
                {
                    error.Response.Dispose();
                    return default;
                }
                if (stop.IsCancellationRequested) stop.ThrowIfCancellationRequested();
                // A RequestCanceled without the caller token is the overall
                // per-request timer aborting an otherwise active request.
                switch (error.Status)
                {
                    case WebExceptionStatus.ConnectFailure:
                    case WebExceptionStatus.Timeout:
                    case WebExceptionStatus.RequestCanceled:
                    case WebExceptionStatus.ReceiveFailure:
                    case WebExceptionStatus.SendFailure:
                    case WebExceptionStatus.ConnectionClosed:
                    case WebExceptionStatus.KeepAliveFailure:
                        return new AttemptResponse(AttemptResponse.TransportFailure);
                    default:
                        return default;
                }
            }
            catch (IOException error) when (error.InnerException is SocketException)
            {
                stop.ThrowIfCancellationRequested();
                return new AttemptResponse(AttemptResponse.TransportFailure);
            }
        }

        private static AttemptResponse ExchangeResponse(string path, string json, string csrf, int deadline, int maxBody,
            CancellationToken stop, bool allowAccepted, bool acceptErrors)
        {
            stop.ThrowIfCancellationRequested();
            var request = (HttpWebRequest)WebRequest.Create(Local + path);
            request.Proxy = null;
            request.AllowAutoRedirect = false;
            request.KeepAlive = false;
            request.Timeout = deadline;
            request.ReadWriteTimeout = deadline;
            request.Method = json == null ? "GET" : "POST";
            // An overall deadline also bounds a response delivered one byte at a time.
            using (stop.Register(request.Abort))
            using (var timeout = new Timer(_ => request.Abort(), null, deadline, Timeout.Infinite))
            {
                if (json != null)
                {
                    byte[] bytes = Utf8.GetBytes(json);
                    if (bytes.Length > 24000)
                        throw new IOException("Desktop request exceeded its size limit.");
                    request.ContentType = "application/json";
                    request.Headers["Origin"] = Local;
                    request.Headers["X-CSRF-Token"] = csrf;
                    request.ContentLength = bytes.Length;
                    using (var body = request.GetRequestStream())
                        body.Write(bytes, 0, bytes.Length);
                }
                HttpWebResponse response;
                try { response = (HttpWebResponse)request.GetResponse(); }
                catch (WebException error) when (acceptErrors && error.Response is HttpWebResponse protocolResponse)
                {
                    response = protocolResponse;
                }
                using (response)
                {
                    int status = (int)response.StatusCode;
                    bool success = status == 200 || (allowAccepted && status == 202);
                    if (!success && !acceptErrors)
                        throw new IOException("Unexpected desktop response.");
                    if (response.ContentLength > maxBody)
                        throw new IOException("Desktop response exceeded its size limit.");
                    int retryAfter = status == 429 || status == 503 ? ParseRetryAfter(response.Headers["Retry-After"]) : 0;
                    if (!success && status != 502)
                        return new AttemptResponse(status, retryAfterSeconds: retryAfter);
                    using (var stream = response.GetResponseStream())
                    {
                        if (stream == null)
                        {
                            if (!acceptErrors) throw new IOException("The desktop response is empty.");
                            return new AttemptResponse(status);
                        }
                        var bytes = new byte[maxBody + 1];
                        int used = 0;
                        while (used < bytes.Length)
                        {
                            int read = stream.Read(bytes, used, bytes.Length - used);
                            if (read == 0)
                                break;
                            used += read;
                        }
                        if (used > maxBody)
                            throw new IOException("Desktop response exceeded its size limit.");
                        return new AttemptResponse(status, Utf8.GetString(bytes, 0, used), retryAfter);
                    }
                }
            }
        }

        private static int ParseRetryAfter(string text)
        {
            if (text == null) return 0;
            if (int.TryParse(text, NumberStyles.None, CultureInfo.InvariantCulture, out int seconds))
                return seconds >= 1 && seconds <= 86400 ? seconds : 0;
            if (!DateTimeOffset.TryParseExact(text, "r", CultureInfo.InvariantCulture,
                DateTimeStyles.AssumeUniversal, out var until))
                return 0;
            double wait = Math.Ceiling((until - DateTimeOffset.UtcNow).TotalSeconds);
            return wait >= 1 && wait <= 86400 ? (int)wait : 0;
        }
    }
}
