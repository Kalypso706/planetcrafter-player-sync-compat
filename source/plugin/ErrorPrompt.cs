using System;
using System.Collections.Generic;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Bootstrap;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using UnityEngine;
using UnityEngine.InputSystem;
using UnityEngine.UI;
using BepLogger = BepInEx.Logging.Logger;
using Stopwatch = System.Diagnostics.Stopwatch;

namespace PlanetCrafterPlayerSync
{
    internal sealed class ErrorPrompt : ILogListener
    {
        private const string PatchId = "local.planetcrafter.playersync.errorprompt";
        private const int RawCapacity = 128;
        private const int RawLimit = 4096;
        private const int RedactionBatchSize = 8;
        private const double RedactionInterval = 0.5;
        private static readonly Color Panel = new Color(0.106f, 0.114f, 0.133f, 0.99f);
        private static readonly Color Amber = new Color(0.91f, 0.71f, 0.31f);

        private enum Choice { Submit, Local, Cancel, Timeout }

        private sealed class ReportingConsent
        {
            private readonly CancellationTokenSource stop = new CancellationTokenSource();
            internal readonly ModDiagnosticsCapture Diagnostics;
            internal readonly CancellationToken Token;
            internal readonly long RuntimeConsentAt;
            internal readonly int RuntimeDropped;

            internal ReportingConsent(ModDiagnosticsCapture diagnostics)
            {
                Diagnostics = diagnostics;
                Token = stop.Token;
                RuntimeConsentAt = Stopwatch.GetTimestamp();
                RuntimeDropped = RuntimeModSampler.Current?.Dropped ?? 0;
            }

            internal void Retire() => _ = Task.Run(() =>
            {
                try { stop.Cancel(); }
                finally { stop.Dispose(); }
            });
        }

        private readonly ManualLogSource log;
        private readonly string root;
        private readonly Func<string> getSession;
        private readonly ErrorCaptureBuffer<RawError> input = new ErrorCaptureBuffer<RawError>(RawCapacity);
        private readonly ErrorPromptPolicy<ErrorPreview> policy = new ErrorPromptPolicy<ErrorPreview>();
        private readonly ErrorDelivery.RetryMetrics reportRetries = new ErrorDelivery.RetryMetrics();
        private readonly Harmony harmony = new Harmony(PatchId);
        private static ErrorPrompt active;
        private Task<(ErrorPreview Preview, int Count, object Consent)[]> redaction;
        private ReportingConsent consent;
        private int autoAttempts, autoSubmitted, autoDrafted, autoFailed;
        private bool automatic, popupEnabled, headless;
        private Task<string> diagnosticWarningDelivery;
        private readonly ModDiagnosticWarningSchedule warnings = new ModDiagnosticWarningSchedule();
        private readonly ModDroneCargoSchedule droneCargoReports = new ModDroneCargoSchedule();
        private readonly ModFailureSchedule failureReports = new ModFailureSchedule();
        private double nextLoadedSnapshot;
        private int warningUnconfirmed, warningChoiceEpoch;
        private int incidentAcknowledged, incidentUnconfirmed, incidentChoices;
        private bool incidentInProgress;
        private int droneCargoInProgress, droneCargoReceipts;
        private long droneCargoRetired, droneCargoDropped, droneCargoAcknowledged, droneCargoUnresolved;
        private int diagnosticsAcknowledged, diagnosticOptOuts;
        private Task<SaveResult> delivery;
        private Task<SaveResult> quietDelivery;
        private long quietOccurrences, quietSubmitted, quietDrafted, quietCovered, quietFailed, quietInProgress;
        private int allowQuietUpload;
        private double nextRedaction, nextAudit, noticeUntil;
        // Odd generations accept captures. A single read binds the enable
        // state and generation to the same settings transition.
        private int generation, captureInProgress;
        private long received, overflow, captureFailures, captureStale;
        private long inactiveNetworkContainers, inactiveTrees, concaveColliders;
        private long gameplayExact, gameplayTemporal, gameplaySuppressed;
        private int shown, submitted, drafted, cancelled, timedOut, failures, blockedClicks;
        private long discarded, redactionCount, redactionFailed;
        private Choice inProgress;
        private bool disposed, renderFailed, canDraw, canDisplay, canBlockPointer, cursorHeld, pointerActive;
        private bool earlierCursorVisible;
        private CursorLockMode earlierLock;
        private Rect screenPanel, releasedPanel;
        private int releaseFrame = -1;
        private GameObject inputShield;
        private RectTransform shieldBlocker;
        private readonly ModMenuInputShield menuInputShield;
        private GUIStyle titleStyle, textStyle, noteStyle;
        private string notice, lastAudit;

        internal ErrorPrompt(ManualLogSource log, string root, Func<string> getSession)
        {
            this.log = log;
            this.root = root;
            this.getSession = getSession;
            menuInputShield = new ModMenuInputShield(log, "error-prompt");
            active = this;
            try
            {
                var action = AccessTools.DeclaredMethod(typeof(PlayerInputDispatcher), "OnActionPerformed",
                    new[] { typeof(InputAction.CallbackContext) });
                if (action == null) throw new MissingMethodException();
                harmony.Patch(action, prefix: new HarmonyMethod(typeof(ErrorPrompt), nameof(BlockPointerAction)));
                canBlockPointer = true;
            }
            catch (Exception)
            {
                failures++;
                log.LogWarning("Error prompt could not install the gameplay click guard. Cursor focus will stay off during gameplay.");
            }
            BepLogger.Listeners.Add(this);
        }

        internal bool Visible => canDisplay && policy.Current != null;
        private bool CaptureEnabled => (Volatile.Read(ref generation) & 1) != 0;
        private ModDiagnosticsCapture Diagnostics => Volatile.Read(ref consent)?.Diagnostics;
        internal ModDiagnosticsCapture CaptureForIncidents() => Diagnostics;
        private bool AwaitingDiagnosticAlert => popupEnabled && Diagnostics != null && policy.Current != null &&
            double.IsNaN(policy.Current.TimeShown) && policy.Current.CanAutoReport(consent, allowUndisplayed: true);

        internal bool ShouldDraw => canDraw && CaptureEnabled &&
            (Visible || (notice != null && Time.realtimeSinceStartupAsDouble < noticeUntil));

        internal void Configure(bool popup, bool autoReport, bool shareDiagnostics)
        {
            if (disposed) return;
            bool attach = autoReport && shareDiagnostics;
            var capture = Diagnostics;
            bool diagnosticsChanged = attach != (capture != null);
            bool previousHeadless = headless;
            popupEnabled = popup && !renderFailed;
            headless = !popupEnabled && attach;
            if (diagnosticsChanged)
            {
                if (attach)
                {
                    capture = new ModDiagnosticsCapture();
                    RefreshLoaded(capture, Time.realtimeSinceStartupAsDouble);
                }
                else
                {
                    capture = null;
                    diagnosticOptOuts++;
                }
                warnings.ResetCapture();
                failureReports.ResetCapture();
            }
            // Publish the capture and auto-report permission together. A log
            // callback cannot pair an old capture with new consent.
            if (diagnosticsChanged || previousHeadless != headless || autoReport != (consent != null))
                ReplaceConsent(autoReport ? new ReportingConsent(capture) : null);
            SetEnabled(popupEnabled || headless);
        }

        private void ReplaceConsent(ReportingConsent next)
        {
            GameplayActivity.SetConsent(next?.Diagnostics);
            var prior = Interlocked.Exchange(ref consent, next);
            var capture = prior?.Diagnostics;
            if (capture != null && !ReferenceEquals(capture, next?.Diagnostics))
            {
                int observed = capture.DroneCargoDestroyed;
                droneCargoReports.ResetCapture(observed);
                droneCargoRetired += observed;
                droneCargoDropped += capture.DroneCargoDropped;
            }
            prior?.Retire();
        }

        private void SetEnabled(bool value)
        {
            if (CaptureEnabled == value) return;
            Interlocked.Increment(ref generation);
            if (value) return;
            Volatile.Write(ref allowQuietUpload, 0);
            discarded += policy.Clear() + input.DiscardPending();
            canDraw = canDisplay = false;
            HideInteraction();
        }

        public void LogEvent(object sender, LogEventArgs eventArgs)
        {
            int receivedGeneration = Volatile.Read(ref generation);
            var capturedConsent = Volatile.Read(ref consent);
            var capture = capturedConsent?.Diagnostics;
            if (eventArgs == null) return;
            bool error = (eventArgs.Level & (LogLevel.Error | LogLevel.Fatal)) != 0;
            long runtimeAt = error ? Stopwatch.GetTimestamp() : 0;
            var runtime = error ? RuntimeModSampler.CaptureError(runtimeAt) : null;
            if (capture == null && ((receivedGeneration & 1) == 0 || !error)) return;
            Interlocked.Increment(ref captureInProgress);
            try
            {
                string source = eventArgs.Source?.SourceName ?? "";
                string original = eventArgs.Data as string;
                bool own = ReferenceEquals(eventArgs.Source, log) || source == log.SourceName;
                if (capture != null && !(own && original?.StartsWith("Error prompt ", StringComparison.Ordinal) == true))
                    capture.Record(source, (ModDiagnosticLevel)eventArgs.Level, original);
                if ((receivedGeneration & 1) == 0 || !error) return;
                Interlocked.Increment(ref received);
                GameplaySample gameplay = capture == null ? default : GameplayActivity.Capture(capture);
                string raw = original ?? (eventArgs.Data is Exception exception ? exception.GetType().Name : "");
                ObserveLifecycleError(source, raw);
                bool complete = original != null && raw.Length <= RawLimit && source.Length <= 128;
                if (raw.Length > RawLimit)
                {
                    // Keep complete lines only. Redaction needs to see the full
                    // first line and a complete stack frame if one is available.
                    int end = raw.LastIndexOf('\n', RawLimit - 1);
                    raw = end >= 0 ? raw.Substring(0, end) : "[Error text exceeded the preview limit.]";
                }
                if (receivedGeneration != Volatile.Read(ref generation))
                    Interlocked.Increment(ref captureStale);
                else if (!input.TryEnqueue(new RawError(source.Length <= 128 ? source : "", raw, receivedGeneration,
                    capturedConsent, complete, capture?.AutomaticSummary(source, (eventArgs.Level & LogLevel.Fatal) != 0),
                    gameplay, capture == null ? null : runtime, runtimeAt)))
                    Interlocked.Increment(ref overflow);
            }
            catch (Exception)
            {
                // Never log from a log listener.
                Interlocked.Increment(ref captureFailures);
                capture?.CountDropped();
            }
            finally
            {
                Interlocked.Decrement(ref captureInProgress);
            }
        }

        private void ObserveLifecycleError(string source, string raw)
        {
            switch (LifecycleErrorObservation.Classify(source, raw))
            {
                case LifecycleError.InactiveNetworkContainer: Interlocked.Increment(ref inactiveNetworkContainers); break;
                case LifecycleError.InactiveTree: Interlocked.Increment(ref inactiveTrees); break;
                case LifecycleError.ConcaveCollider: Interlocked.Increment(ref concaveColliders); break;
            }
        }

        internal void Tick(bool busy)
        {
            if (disposed) return;
            double now = Time.realtimeSinceStartupAsDouble;
            PollDelivery(now);
            PollRedaction(now);
            canDraw = CaptureEnabled && popupEnabled && !busy && Application.isFocused;
            bool canRunHeadless = CaptureEnabled && headless && !busy;
            Volatile.Write(ref allowQuietUpload, (canDraw || canRunHeadless) ? 1 : 0);
            canDisplay = canDraw && delivery == null;
            if (!canDisplay) HideInteraction();
            if (CaptureEnabled)
            {
                policy.PickNext(now, canDisplay || (canRunHeadless && delivery == null));
                if (!canDisplay && !headless && !AwaitingDiagnosticAlert && policy.Current != null)
                    policy.Current.Consent = null;
                bool headlessDue = canRunHeadless && policy.Current != null &&
                    now - policy.Current.TimeReceived >= ErrorPromptPolicy<ErrorPreview>.DisplaySeconds;
                if (delivery == null && (headlessDue || policy.Expired(now, AwaitingDiagnosticAlert)))
                    Complete(Choice.Timeout, now, headlessDue);
            }
            PollQuietDelivery(now);
            PollDiagnosticWarnings(now);
            Audit(now);
        }

        private void RefreshLoaded(ModDiagnosticsCapture capture, double now)
        {
            nextLoadedSnapshot = now + 10;
            int loaded = 0, inspected = 0;
            ulong unique = 0, ambiguous = 0;
            foreach (var plugin in Chainloader.PluginInfos.Values)
            {
                if (++inspected > ModDiagnosticsCapture.LoadedLimit) break;
                if (!plugin.Instance || !plugin.Instance.isActiveAndEnabled) continue;
                ulong bit = ModDiagnosticsCapture.LabelBit(plugin.Metadata.Name);
                ambiguous |= unique & bit;
                unique |= bit;
                loaded++;
            }
            capture.SetLoaded(loaded, unique & ~ambiguous);
        }

        private void PollRedaction(double now)
        {
            if (redaction != null)
            {
                if (!redaction.IsCompleted) return;
                if (redaction.Status == TaskStatus.RanToCompletion)
                {
                    var results = redaction.Result;
                    if (CaptureEnabled && redactionGeneration == generation)
                    {
                        foreach (var result in results)
                            policy.Record(result.Preview.Mod, result.Preview.Summary, result.Preview, now, result.Count, result.Consent);
                    }
                    else
                    {
                        foreach (var result in results) discarded += result.Count;
                    }
                }
                else
                {
                    _ = redaction.Exception;
                    redactionFailed += redactionCount;
                    failures++;
                }
                redaction = null;
                redactionCount = 0;
            }
            if (now < nextRedaction || !CaptureEnabled) return;
            int batchGeneration = generation;
            List<(RawError Item, int Count)> batch = null;
            for (int i = 0; i < RedactionBatchSize && input.TryDequeue(out var raw, out int count); i++)
            {
                if (raw.Generation != batchGeneration)
                {
                    discarded += count;
                    continue;
                }
                if (batch == null) batch = new List<(RawError, int)>(RedactionBatchSize);
                batch.Add((raw, count));
                redactionCount += count;
            }
            if (batch == null) return;
            nextRedaction = now + RedactionInterval;
            redactionGeneration = batchGeneration;
            redaction = Task.Run(() => Prepare(batch));
        }

        private int redactionGeneration;

        private (ErrorPreview, int, object)[] Prepare(List<(RawError Item, int Count)> batch)
        {
            var previews = new (ErrorPreview, int, object)[batch.Count];
            for (int i = 0; i < batch.Count; i++)
            {
                var (raw, count) = batch[i];
                var preview = ErrorDelivery.Preview(raw.Source, raw.Text).WithAutomaticSummary(raw.AutomaticSummary);
                if (raw.Consent is ReportingConsent reporting && reporting.Diagnostics != null)
                {
                    bool permitted = ReferenceEquals(reporting, Volatile.Read(ref consent));
                    var context = permitted
                        ? GameplayContext.Classify(raw.Source, raw.Text, raw.Sample) : null;
                    if (context == null)
                        Interlocked.Add(ref gameplaySuppressed, count);
                    else
                    {
                        if ((context.frames | context.signals) != 0)
                            Interlocked.Add(ref gameplayExact, count);
                        else
                            Interlocked.Add(ref gameplayTemporal, count);
                        preview = preview.WithGameplayContext(context);
                    }
                    if (permitted)
                        preview = preview.WithRuntimeChanges(raw.Runtime?.ForReport(raw.RuntimeAt,
                            reporting.RuntimeConsentAt, reporting.RuntimeDropped));
                }
                previews[i] = (preview, count, raw.Consent);
            }
            return previews;
        }

        private void Complete(Choice choice, double now, bool withoutPopup = false)
        {
            var entry = policy.Current;
            if (entry == null) return;
            var currentConsent = Volatile.Read(ref consent);
            bool canAutoReport = (withoutPopup || (canDisplay && Application.isFocused)) &&
                entry.CanAutoReport(currentConsent, withoutPopup);
            object repeatConsent = canAutoReport && (choice == Choice.Timeout || choice == Choice.Submit)
                ? currentConsent : null;
            policy.Complete(now, repeatConsent, withoutPopup);
            HideInteraction(retainClickGuard: true);
            if ((choice == Choice.Cancel || choice == Choice.Local) && currentConsent?.Diagnostics != null)
            {
                Interlocked.Increment(ref warningChoiceEpoch);
                warnings.SuppressOverlap(now, currentConsent.Diagnostics.ReadIncidents());
                droneCargoReports.SuppressOverlap(now, currentConsent.Diagnostics.DroneCargoDestroyed);
                currentConsent.Diagnostics.Failures.Clear();
                failureReports.ResetCapture();
                incidentChoices++;
            }
            if (choice == Choice.Cancel)
            {
                cancelled++;
                return;
            }
            if (choice == Choice.Timeout) timedOut++;
            automatic = choice == Choice.Timeout && canAutoReport;
            if (automatic)
            {
                autoAttempts++;
                choice = Choice.Submit;
            }
            string id = Guid.NewGuid().ToString("N");
            string session = choice == Choice.Submit ? getSession() : null;
            bool autoSend = automatic;
            int deliveryGeneration = Volatile.Read(ref generation);
            var capture = currentConsent?.Diagnostics;
            var preview = ReferenceEquals(entry.Consent, currentConsent)
                ? entry.Preview : entry.Preview.WithGameplayContext(null).WithRuntimeChanges(null);
            inProgress = choice;
            notice = choice == Choice.Submit ? "Submitting error summary…" : "Saving a local error draft…";
            noticeUntil = now + 6;
            delivery = Task.Run(async () =>
            {
                bool Authorized() => !autoSend || (Volatile.Read(ref allowQuietUpload) != 0 &&
                    deliveryGeneration == Volatile.Read(ref generation) &&
                    ReferenceEquals(currentConsent, Volatile.Read(ref consent)));
                bool DiagnosticAuthorized() => DiagnosticsAuthorized(capture) &&
                    ReferenceEquals(currentConsent, Volatile.Read(ref consent));
                if (choice != Choice.Submit) return ErrorDelivery.SaveLocal(root, id, entry.Preview);
                if (autoSend)
                    return await ErrorDelivery.SubmitAutomaticError(root, id, session, preview, Authorized,
                        () => DiagnosticsForError(capture, preview, true), DiagnosticAuthorized,
                        AcknowledgeDiagnostics, currentConsent.Token, reportRetries).ConfigureAwait(false);
                return ErrorDelivery.SubmitDiagnosticError(root, id, session, preview, Authorized,
                    () => DiagnosticsForError(capture, preview, true), DiagnosticAuthorized, AcknowledgeDiagnostics,
                    automaticForm: false);
            });
        }

        private void PollDelivery(double now)
        {
            if (delivery == null || !delivery.IsCompleted) return;
            SaveResult result = null;
            if (delivery.Status == TaskStatus.RanToCompletion) result = delivery.Result;
            else _ = delivery.Exception;
            delivery = null;
            if (result == null || result.Error != null)
            {
                failures++;
                if (automatic) autoFailed++;
                notice = "The error draft could not be saved. See the BepInEx log for status.";
            }
            else if (!string.IsNullOrEmpty(result.Receipt))
            {
                submitted++;
                if (automatic) autoSubmitted++;
                notice = "Error summary submitted.";
            }
            else
            {
                drafted++;
                if (automatic) autoDrafted++;
                notice = inProgress == Choice.Submit
                    ? "Delivery unavailable. A local draft is ready in Player Sync."
                    : "Local error draft saved. Review it in Player Sync.";
            }
            noticeUntil = now + 7;
        }

        private void PollQuietDelivery(double now)
        {
            if (quietDelivery != null)
            {
                if (!quietDelivery.IsCompleted) return;
                SaveResult result = null;
                if (quietDelivery.Status == TaskStatus.RanToCompletion) result = quietDelivery.Result;
                else _ = quietDelivery.Exception;
                quietDelivery = null;
                bool saved = result != null && result.Error == null && string.IsNullOrEmpty(result.Receipt);
                policy.CompleteQuiet(saved);
                if (result == null || result.Error != null) quietFailed += quietInProgress;
                else if (!string.IsNullOrEmpty(result.Receipt)) quietSubmitted += quietInProgress;
                else if (result.Id == null) quietCovered += quietInProgress;
                else quietDrafted += quietInProgress;
                quietInProgress = 0;
            }
            if (!CaptureEnabled || delivery != null || diagnosticWarningDelivery != null) return;
            var batch = policy.PickQuiet(now, Volatile.Read(ref consent));
            if (batch == null) return;
            string id = Guid.NewGuid().ToString("N");
            string session = batch.Consent == null ? null : getSession();
            int deliveryGeneration = Volatile.Read(ref generation);
            var reporting = batch.Consent as ReportingConsent;
            var capture = reporting?.Diagnostics;
            var automaticPreview = batch.Preview.ForAutomaticReport();
            quietInProgress = batch.Count;
            quietOccurrences += batch.Count;
            quietDelivery = Task.Run(async () =>
            {
                bool Authorized() => session != null && Volatile.Read(ref allowQuietUpload) != 0 &&
                    deliveryGeneration == Volatile.Read(ref generation) &&
                    ReferenceEquals(batch.Consent, Volatile.Read(ref consent));
                if (reporting != null && Authorized())
                {
                    string receipt = await ErrorDelivery.RequestAutomaticReceipt(id, session, automaticPreview, Authorized,
                        () => DiagnosticsForError(capture, automaticPreview, false),
                        () => Authorized() && DiagnosticsAuthorized(capture), AcknowledgeDiagnostics,
                        reporting.Token, reportRetries).ConfigureAwait(false);
                    if (receipt != null) return new SaveResult { Id = id, Receipt = receipt };
                }
                return batch.HasDraft ? new SaveResult() : ErrorDelivery.SaveLocal(root, id, batch.Preview);
            });
        }

        private bool DiagnosticsAuthorized(ModDiagnosticsCapture capture) =>
            capture != null && ReferenceEquals(capture, Diagnostics) &&
            Volatile.Read(ref allowQuietUpload) != 0;

        private static ModDiagnosticsSnapshot DiagnosticsForError(ModDiagnosticsCapture capture, ErrorPreview preview,
            bool first) => capture?.ForError(preview, first);

        private void AcknowledgeDiagnostics() => Interlocked.Increment(ref diagnosticsAcknowledged);

        private void PollDiagnosticWarnings(double now)
        {
            if (diagnosticWarningDelivery?.IsCompleted == true)
            {
                bool completed = diagnosticWarningDelivery.Status == TaskStatus.RanToCompletion;
                if (!completed) _ = diagnosticWarningDelivery.Exception;
                bool acknowledged = completed && diagnosticWarningDelivery.Result != null;
                if (droneCargoInProgress > 0)
                    FinishDroneCargoReport(acknowledged);
                else if (incidentInProgress)
                {
                    if (acknowledged) incidentAcknowledged++;
                    else incidentUnconfirmed++;
                }
                else if (!acknowledged) warningUnconfirmed++;
                incidentInProgress = false;
                diagnosticWarningDelivery = null;
            }
            var reporting = Volatile.Read(ref consent);
            var capture = reporting?.Diagnostics;
            if (capture == null) return;
            if (now >= nextLoadedSnapshot) RefreshLoaded(capture, now);
            bool ready = DiagnosticsAuthorized(capture) && policy.Current == null &&
                delivery == null && quietDelivery == null && diagnosticWarningDelivery == null;
            string session = ready ? getSession() : null;
            bool canSend = DraftWriter.ValidId(session);
            if (canSend && PollFailureReport(now, reporting, session)) canSend = false;
            if (PollDroneCargoReport(now, reporting, session, canSend)) canSend = false;
            var selected = warnings.TryReserve(now, capture.ReadIncidents(), canSend);
            if (!selected.HasValue) return;
            var batch = selected.Value;
            int choiceEpoch = Volatile.Read(ref warningChoiceEpoch);
            string id = Guid.NewGuid().ToString("N");
            bool Authorized() => ReferenceEquals(reporting, Volatile.Read(ref consent)) &&
                DiagnosticsAuthorized(capture) && capture.ErrorSequence == batch.Errors &&
                Volatile.Read(ref warningChoiceEpoch) == choiceEpoch;
            diagnosticWarningDelivery = Task.Run(() => ErrorDelivery.RequestAutomaticReceipt(id, session,
                new ErrorPreview(ModDiagnosticsCapture.WarningReportMod, ModDiagnosticsCapture.WarningReportSummary),
                Authorized, batch.WarningReport, Authorized, AcknowledgeDiagnostics, reporting.Token,
                reportRetries, requireDiagnostics: true));
        }

        private bool PollDroneCargoReport(double now, ReportingConsent reporting, string session, bool ready)
        {
            var capture = reporting.Diagnostics;
            int delta = droneCargoReports.Reserve(now, capture.DroneCargoDestroyed, ready);
            if (delta == 0) return false;
            int choiceEpoch = Volatile.Read(ref warningChoiceEpoch);
            string id = Guid.NewGuid().ToString("N");
            droneCargoInProgress = delta;
            bool Authorized() => ReferenceEquals(reporting, Volatile.Read(ref consent)) &&
                DiagnosticsAuthorized(capture) && session == getSession() &&
                Volatile.Read(ref warningChoiceEpoch) == choiceEpoch;
            diagnosticWarningDelivery = Task.Run(() => ErrorDelivery.RequestDroneCargoReceipt(id, session,
                delta, Authorized, AcknowledgeDiagnostics, reporting.Token, reportRetries));
            return true;
        }

        private void FinishDroneCargoReport(bool acknowledged)
        {
            if (acknowledged)
            {
                droneCargoReceipts++;
                droneCargoAcknowledged += droneCargoInProgress;
            }
            else droneCargoUnresolved += droneCargoInProgress;
            droneCargoInProgress = 0;
        }

        private bool PollFailureReport(double now, ReportingConsent reporting, string session)
        {
            var capture = reporting.Diagnostics;
            var failures = capture.Failures;
            if (failures.Inventory == null && failures.Steam == null) return false;
            var incident = failureReports.Reserve(failures, now, DateTimeOffset.UtcNow.ToUnixTimeSeconds(), out int count);
            if (incident == null) return false;
            int choiceEpoch = Volatile.Read(ref warningChoiceEpoch);
            string id = Guid.NewGuid().ToString("N");
            incidentInProgress = true;
            bool Authorized() => ReferenceEquals(reporting, Volatile.Read(ref consent)) &&
                DiagnosticsAuthorized(capture) && failures.Current(incident) &&
                Volatile.Read(ref warningChoiceEpoch) == choiceEpoch;
            diagnosticWarningDelivery = Task.Run(() => ErrorDelivery.RequestAutomaticReceipt(id, session,
                new ErrorPreview(ModFailureCapture.ReportMod, ModFailureCapture.ReportSummary), Authorized,
                () => incident.Snapshot(count), Authorized, AcknowledgeDiagnostics, reporting.Token, reportRetries,
                requireDiagnostics: true, requireFailure: true));
            return true;
        }

        internal void Draw(bool menuOpen)
        {
            if (disposed || !ShouldDraw) return;
            double now = Time.realtimeSinceStartupAsDouble;
            if (Visible && policy.Expired(now, AwaitingDiagnosticAlert))
            {
                Complete(Choice.Timeout, now);
                return;
            }
            if (!Visible && (notice == null || now >= noticeUntil || !Application.isFocused)) return;
            var matrix = GUI.matrix;
            var color = GUI.color;
            var depth = GUI.depth;
            var guiEnabled = GUI.enabled;
            try
            {
                GUI.depth = -120;
                GUI.color = Color.white;
                EnsureStyles();
                if (Visible) DrawPrompt(now, menuOpen);
                else if (Event.current.type == EventType.Repaint)
                {
                    var rect = new Rect(Mathf.Max(12f, Screen.width / 2f - 279f), 24f,
                        Mathf.Min(558f, Screen.width - 24f), 43f);
                    DrawBox(rect);
                    GUI.Label(new Rect(rect.x + 12f, rect.y + 7f, rect.width - 24f, 32f), notice, textStyle);
                }
            }
            catch (Exception)
            {
                failures++;
                Complete(Choice.Local, now);
                renderFailed = true;
                popupEnabled = false;
                canDraw = canDisplay = false;
                if (Diagnostics == null) SetEnabled(false);
                log.LogWarning("Error prompt rendering failed. The prompt was disabled for this session.");
            }
            finally
            {
                GUI.matrix = matrix;
                GUI.color = color;
                GUI.depth = depth;
                GUI.enabled = guiEnabled;
            }
        }

        private void DrawPrompt(double now, bool menuOpen)
        {
            var entry = policy.Current;
            const float width = 632f;
            float summaryHeight = Mathf.Max(34f, textStyle.CalcHeight(new GUIContent(entry.Preview.Summary), width - 42f));
            float height = 194f + summaryHeight;
            float scale = Mathf.Min(1f, Screen.width / (width + 24f), Screen.height / (height + 32f));
            screenPanel = new Rect((Screen.width - scale * width) / 2f, 20f, scale * width, scale * height);
            if (menuOpen) screenPanel.y = (Screen.height - screenPanel.height) / 2f;
            bool clickable = FocusPointer(menuOpen);
            GUI.matrix = Matrix4x4.TRS(new Vector2(screenPanel.x, screenPanel.y), Quaternion.identity,
                new Vector3(scale, scale, 1f));
            DrawBox(new Rect(0f, 0f, width, height));
            if (Event.current.type == EventType.Repaint && double.IsNaN(entry.TimeShown))
            {
                policy.MarkVisible(now);
                shown++;
            }
            int seconds = double.IsNaN(entry.TimeShown) ? 5 :
                Mathf.CeilToInt((float)Math.Max(0d, ErrorPromptPolicy<ErrorPreview>.DisplaySeconds - (now - entry.TimeShown)));
            GUI.Label(new Rect(18f, 9f, 478f, 32f), "Game error", titleStyle);
            GUI.Label(new Rect(504f, 14f, 72f, 24f), $"{seconds}s left", noteStyle);
            GUI.Label(new Rect(18f, 44f, width - 36f, 23f),
                entry.Count == 1 ? entry.Preview.Mod : $"{entry.Preview.Mod}  ·  {entry.Count} occurrences", textStyle);
            GUI.Label(new Rect(18f, 68f, width - 42f, summaryHeight), entry.Preview.Summary, textStyle);
            float controls = 69f + summaryHeight;
            GUI.Label(new Rect(18f, controls, width - 36f, 26f),
                entry.CanAutoReport(consent)
                    ? $"Auto-report to playersync.active-iq.com in {seconds}s."
                    : "Submit shares this summary with playersync.active-iq.com.", noteStyle);
            GUI.Label(new Rect(18f, controls + 25f, width - 36f, 24f),
                (clickable ? "" : "Hold Right Alt to click. ") + (entry.CanAutoReport(consent)
                    ? "Cancel or save locally to prevent sending." : "Timeout saves locally."), noteStyle);
            GUI.Label(new Rect(18f, controls + 48f, width - 36f, 24f),
                Diagnostics != null
                    ? "Reports can include gameplay activity categories and mod counts."
                    : entry.CanAutoReport(consent)
                    ? (ErrorPromptPolicy<ErrorPreview>.IsMeshFamily(entry.Family)
                        ? "Auto-report also sends repeat mesh errors with their mesh names."
                        : "Auto-report also sends repeats of this summary without another alert.")
                    : "Repeats stay local and skip the popup.", noteStyle);
            GUI.enabled &= clickable;
            if (GUI.Button(new Rect(width - 45f, 10f, 29f, 28f), "×"))
                Complete(Choice.Cancel, now);
            else if (GUI.Button(new Rect(18f, controls + 76f, 135f, 32f), "Submit report"))
                Complete(Choice.Submit, now);
            else if (GUI.Button(new Rect(164f, controls + 76f, 190f, 32f), "Log locally for later report"))
                Complete(Choice.Local, now);
            else if (GUI.Button(new Rect(width - 107f, controls + 76f, 89f, 32f), "Cancel"))
                Complete(Choice.Cancel, now);
            if (Event.current.type == EventType.MouseDown || Event.current.type == EventType.MouseUp ||
                Event.current.type == EventType.ScrollWheel)
            {
                if (clickable && new Rect(0f, 0f, width, height).Contains(Event.current.mousePosition))
                    Event.current.Use();
            }
        }

        private void EnsureStyles()
        {
            if (titleStyle != null) return;
            titleStyle = new GUIStyle(GUI.skin.label) { fontSize = 21, fontStyle = FontStyle.Bold, richText = false };
            textStyle = new GUIStyle(GUI.skin.label) { fontSize = 15, wordWrap = true, richText = false };
            noteStyle = new GUIStyle(textStyle) { fontSize = 13 };
            noteStyle.normal.textColor = new Color(0.79f, 0.83f, 0.88f);
        }

        private static void DrawBox(Rect rect)
        {
            GUI.color = Panel;
            GUI.DrawTexture(rect, Texture2D.whiteTexture);
            GUI.color = Amber;
            GUI.DrawTexture(new Rect(rect.x, rect.y, rect.width, 3f), Texture2D.whiteTexture);
            GUI.color = Color.white;
        }

        private bool FocusPointer(bool menuOpen)
        {
            var keyboard = Keyboard.current;
            bool hold = keyboard != null && keyboard.rightAltKey.isPressed;
            if ((!hold || menuOpen) && cursorHeld) RestoreCursor();
            if (hold && canBlockPointer && !menuOpen &&
                (Cursor.lockState == CursorLockMode.Locked || !Cursor.visible))
            {
                if (!cursorHeld)
                {
                    earlierLock = Cursor.lockState;
                    earlierCursorVisible = Cursor.visible;
                    cursorHeld = true;
                }
                Cursor.lockState = CursorLockMode.None;
                Cursor.visible = true;
            }
            pointerActive = Cursor.lockState != CursorLockMode.Locked && Cursor.visible && (canBlockPointer || menuOpen);
            if (pointerActive && menuOpen)
            {
                if (inputShield && inputShield.activeSelf) inputShield.SetActive(false);
                float width = Mathf.Max(1, Screen.width);
                float height = Mathf.Max(1, Screen.height);
                menuInputShield.Show(
                    new Vector2(screenPanel.x / width, (height - screenPanel.yMax) / height),
                    new Vector2((screenPanel.x + screenPanel.width) / width, (height - screenPanel.y) / height));
            }
            else if (pointerActive)
            {
                menuInputShield.Hide();
                if (!inputShield) BuildShield();
                shieldBlocker.anchoredPosition = new Vector2(screenPanel.x, Screen.height - screenPanel.yMax);
                shieldBlocker.sizeDelta = screenPanel.size;
                inputShield.SetActive(true);
            }
            else
            {
                menuInputShield.Hide();
                if (inputShield && inputShield.activeSelf) inputShield.SetActive(false);
            }
            return pointerActive;
        }

        private void BuildShield()
        {
            inputShield = new GameObject("Player Sync error prompt click guard", typeof(RectTransform),
                typeof(Canvas), typeof(GraphicRaycaster));
            var canvas = inputShield.GetComponent<Canvas>();
            canvas.renderMode = RenderMode.ScreenSpaceOverlay;
            canvas.sortingOrder = short.MaxValue;
            var blocker = new GameObject("Popup pointer area", typeof(RectTransform), typeof(Image));
            shieldBlocker = blocker.GetComponent<RectTransform>();
            shieldBlocker.SetParent(inputShield.transform, false);
            shieldBlocker.anchorMin = shieldBlocker.anchorMax = shieldBlocker.pivot = Vector2.zero;
            var image = blocker.GetComponent<Image>();
            image.color = Color.clear;
            image.canvasRenderer.cullTransparentMesh = false;
            image.raycastTarget = true;
        }

        private static bool BlockPointerAction(InputAction.CallbackContext context)
        {
            var prompt = active;
            if (prompt == null || context.canceled || !(context.control?.device is Mouse mouse) ||
                context.control != mouse.leftButton) return true;
            var position = mouse.position.ReadValue();
            var point = new Vector2(position.x, Screen.height - position.y);
            if ((prompt.pointerActive && prompt.screenPanel.Contains(point)) ||
                (Time.frameCount <= prompt.releaseFrame && prompt.releasedPanel.Contains(point)))
            {
                prompt.blockedClicks++;
                return false;
            }
            return true;
        }

        private void HideInteraction(bool retainClickGuard = false)
        {
            if (retainClickGuard && pointerActive)
            {
                releaseFrame = Time.frameCount + 1;
                releasedPanel = screenPanel;
            }
            pointerActive = false;
            menuInputShield.Hide();
            if (inputShield) inputShield.SetActive(false);
            RestoreCursor();
        }

        private void RestoreCursor()
        {
            if (!cursorHeld) return;
            cursorHeld = false;
            // If the user changed screens and the game set a new cursor
            // state, leave the new screen in control.
            if (Cursor.lockState != CursorLockMode.None || !Cursor.visible) return;
            Cursor.lockState = earlierLock;
            Cursor.visible = earlierCursorVisible;
        }

        private void Audit(double now)
        {
            if (now < nextAudit) return;
            nextAudit = now + 10;
            var capture = Diagnostics;
            string snapshot = $"received={Interlocked.Read(ref received)} overflow={Interlocked.Read(ref overflow)} " +
                $"captureFailures={Interlocked.Read(ref captureFailures)} premerged={input.Merged} " +
                $"rawHighWater={input.HighWater} captureStale={Interlocked.Read(ref captureStale)} " +
                $"captureInProgress={Volatile.Read(ref captureInProgress)} redactionInProgress={redactionCount} " +
                $"redactionFailed={redactionFailed} inactiveNetworkContainers={Interlocked.Read(ref inactiveNetworkContainers)} " +
                $"inactiveTrees={Interlocked.Read(ref inactiveTrees)} concaveColliders={Interlocked.Read(ref concaveColliders)} " +
                $"coalesced={policy.Coalesced} " +
                $"dropped={policy.Dropped} displayed={shown} repeats={policy.RepeatSuppressed} " +
                $"repeatCoalesced={policy.RepeatCoalesced} repeatDropped={policy.RepeatDropped} " +
                $"quietScheduled={quietOccurrences} quietInProgress={quietInProgress} quietSubmitted={quietSubmitted} " +
                $"quietDrafted={quietDrafted} quietDraftCovered={quietCovered + policy.RepeatDraftCovered} quietFailed={quietFailed} " +
                $"submitted={submitted} drafted={drafted} cancelled={cancelled} timedOut={timedOut} " +
                $"autoAttempts={autoAttempts} autoSubmitted={autoSubmitted} autoDrafted={autoDrafted} autoFailed={autoFailed} " +
                $"reportRetries={reportRetries.Attempts} reportRetryPosts={reportRetries.Posted} " +
                $"reportRetryRecovered={reportRetries.Recovered} reportRetryExhausted={reportRetries.Exhausted} " +
                $"reportRetryCancelled={reportRetries.Canceled} " +
                $"discarded={discarded} failures={failures} blockedClicks={blockedClicks} " +
                $"modDiagnostics={capture != null} modDiagnosticsHeadless={headless} " +
                $"modDiagnosticsLoaded={capture?.Loaded ?? 0} modDiagnosticsMapped={capture?.Mapped ?? 0} " +
                $"gameplayContextExact={Interlocked.Read(ref gameplayExact)} " +
                $"gameplayContextTemporal={Interlocked.Read(ref gameplayTemporal)} " +
                $"gameplayContextSuppressed={Interlocked.Read(ref gameplaySuppressed)} {GameplayActivity.Status} " +
                $"modDiagnosticsSources={capture?.ReportingSources ?? 0} modDiagnosticsUnknown={capture?.Unknown ?? 0} " +
                $"modDiagnosticsDropped={capture?.Dropped ?? 0} modDiagnosticsOptOuts={diagnosticOptOuts} " +
                $"modDiagnosticsWarnings={warnings.Attempts} modDiagnosticsWarningSuppressions={warnings.Suppressed} " +
                $"modDiagnosticsUnconfirmed={warningUnconfirmed} modDiagnosticsAcknowledged={Volatile.Read(ref diagnosticsAcknowledged)} " +
                $"modIncidents={capture?.Failures.Recorded ?? 0} modIncidentsAttempted={failureReports.Attempts} " +
                $"modIncidentsAcknowledged={incidentAcknowledged} modIncidentsUnconfirmed={incidentUnconfirmed} " +
                $"modIncidentsExpired={failureReports.Expired} modIncidentsSuppressed={failureReports.Suppressed} " +
                $"droneCargoObserved={droneCargoRetired + (capture?.DroneCargoDestroyed ?? 0)} " +
                $"droneCargoAttempts={droneCargoReports.Attempts} droneCargoReceipts={droneCargoReceipts} " +
                $"droneCargoAcknowledged={droneCargoAcknowledged} droneCargoUnresolved={droneCargoUnresolved} " +
                $"droneCargoPending={droneCargoReports.Pending(capture?.DroneCargoDestroyed ?? 0)} " +
                $"droneCargoInProgress={droneCargoInProgress} droneCargoSuppressed={droneCargoReports.Suppressed} " +
                $"droneCargoDropped={droneCargoDropped + (capture?.DroneCargoDropped ?? 0)} " +
                $"modIncidentChoices={incidentChoices}";
            if (snapshot == lastAudit) return;
            lastAudit = snapshot;
            log.LogInfo("Error prompt " + snapshot);
        }

        public void Dispose()
        {
            if (disposed) return;
            if (droneCargoInProgress > 0)
                FinishDroneCargoReport(diagnosticWarningDelivery?.Status == TaskStatus.RanToCompletion &&
                    diagnosticWarningDelivery.Result != null);
            ReplaceConsent(null);
            SetEnabled(false);
            // Report any redaction that completed before shutdown and account
            // for the buffered occurrences before the final audit.
            PollRedaction(double.PositiveInfinity);
            discarded += input.DiscardPending();
            Audit(double.PositiveInfinity);
            disposed = true;
            BepLogger.Listeners.Remove(this);
            harmony.UnpatchSelf();
            menuInputShield.Dispose();
            if (inputShield) UnityEngine.Object.Destroy(inputShield);
            if (ReferenceEquals(active, this)) active = null;
        }
    }
}
