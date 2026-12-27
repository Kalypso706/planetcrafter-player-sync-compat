using System;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Text;
using System.Text.Json;
using System.Threading;
using System.Threading.Tasks;
using PlanetCrafterPlayerSync;

internal static class Program
{
    private const string Id = "0123456789abcdef0123456789abcdef";
    private const string OtherId = "fedcba9876543210fedcba9876543210";
    private const string Session = "abcdef0123456789abcdef0123456789";
    private const string Csrf = "0123456789abcdef0123456789abcdef0123456789abcdef";
    private static readonly string SessionResponse = "{\"csrf\":\"" + Csrf + "\",\"session\":\"" + Session +
        "\",\"server\":\"" + ErrorDelivery.OfficialService + "\"}";
    private static readonly ErrorPreview Sample = ErrorDelivery.Preview("Unity Log",
        "Invalid item for alice@example.org\nStack trace:\n  at SpaceCraft.Inventory.AddItem (token = foo) in /home/alice/test\nOther.Frame ()");

    private static void Require(bool condition, string failure)
    {
        if (!condition) throw new Exception(failure);
    }

    private static void WithDirectory(Action<string> test)
    {
        string dir = Directory.CreateTempSubdirectory("playersync-delivery-tests-").FullName;
        try { test(dir); }
        finally { Directory.Delete(dir, true); }
    }

    private static string Draft(string root, string id = Id) => Path.Combine(root, "PlayerSync", "outbox", id + ".json");

    private static void CheckSafeDraft(string root)
    {
        using var body = JsonDocument.Parse(File.ReadAllText(Draft(root)));
        var data = body.RootElement;
        Require(data.GetProperty("id").GetString() == Id, "Fallback must preserve the request ID.");
        Require(data.GetProperty("kind").GetString() == "bug", "Expected a regular bug draft.");
        Require(data.GetProperty("mod").GetString() == Sample.Mod, "Draft must contain the previewed mod.");
        Require(data.GetProperty("summary").GetString() == Sample.Summary, "Draft must contain the previewed summary.");
        Require(data.GetProperty("log").GetString() == "" && data.GetProperty("screenshot").GetString() == "",
            "The fallback draft cannot contain attachments.");
    }

    private static void PreviewIsRedacted()
    {
        Require(Sample.Mod == "Unity Log", "Expected the logger source.");
        var wrapped = ErrorDelivery.Preview("Unity Log",
            "NullReferenceException\nUnityEngine.Bindings.ThrowHelper.ThrowNullReferenceException()\n" +
            "at System.Object.Equals(Object obj)\nat ARCHITECT.Placement.Build(String name) in /home/player/demo.cs");
        Require(wrapped.Mod == "Unity Log" && wrapped.Summary == "NullReferenceException (ARCHITECT.Placement.Build)",
            "Skip engine wrappers without attributing blame or including arguments or paths.");
        Require(ErrorDelivery.Preview("Unity", "Error\nUnityEngine.Object.Destroy(Object obj)").Summary ==
            "Error (UnityEngine.Object.Destroy)", "Keep an engine-only frame.");
        Require(ErrorDelivery.Preview("Other", "Error\nARCHITECT.Placement.Build()").Summary == "Error",
            "Leave named loggers unchanged.");
        Require(Sample.Summary == "Invalid item for <email> (SpaceCraft.Inventory.AddItem)",
            "Expected only the redacted message and one bare Unity method.");
        Require(ErrorDelivery.Preview("Mod", "Crash at /home/example/test").Summary == "Crash at <user folder>/test",
            "Local user path must be redacted.");
        Require(ErrorDelivery.Preview("Mod", "Bad token = 12345").Summary == "Bad <redacted>",
            "Credentials must be redacted.");
        string clipped = ErrorDelivery.Preview("Mod", new string('é', 2050)).Summary;
        Require(clipped.EndsWith("…", StringComparison.Ordinal) && Encoding.UTF8.GetByteCount(clipped) <= 720,
            "The byte limit must account for UTF-8.");
    }

    private static void PrivateMultiplayerDetails()
    {
        var preview = ErrorDelivery.Preview("Other 12345678901234567",
            "Lobby failed for [U:1:123] / STEAM_0:1:123 at 192.0.2.1:1234 S2-EXAMPLE42");
        Require(preview.Mod == "Other <redacted>" &&
            preview.Summary == "Lobby failed for <redacted> / <redacted> at <redacted> <redacted>",
            "Redact account IDs, endpoints and invitations from the source and summary.");
        foreach (var marker in new[] { "[Chat]", "ChatMessage:", "whisper =", "private message:",
            "session code =", "LobbyID:", "player_id=", "+connect_lobby " })
        {
            var message = ErrorDelivery.Preview("Player Sync", "Join failed " + marker + " hidden text");
            Require(message.Summary == "Join failed <redacted>", "Private multiplayer fields must consume the remaining text.");
        }
        var directory = ErrorDelivery.Preview("Mod", @"Cannot load C:\Users\Guest\profiles\Private Name\BepInEx");
        Require(directory.Summary == @"Cannot load <user folder>\profiles/<profile>\BepInEx",
            "Private profile names include spaces.");
        var frame = ErrorDelivery.Preview("Unity", "InvalidOperationException: Queue empty.\n" +
            "Mod12345678901234567.Private()\nSpaceCraft.InventoriesHandler.AddOrRemoveItemClientRpc()");
        Require(frame.Summary == "InvalidOperationException: Queue empty. (SpaceCraft.InventoriesHandler.AddOrRemoveItemClientRpc)",
            "Skip sensitive Unity method names but preserve useful exception evidence.");
        Require(ErrorDelivery.Preview("AutoMine", "Error code: 121 on 1.1.1").Summary == "Error code: 121 on 1.1.1",
            "Ordinary error numbers and versions must stay useful.");
    }

    private static void SubmitHasExactContract(string root)
    {
        int calls = 0;
        SaveResult result = ErrorDelivery.Submit(root, Id, Session, Sample, (path, json, csrf) =>
        {
            calls++;
            if (calls == 1)
            {
                Require(path == "/api/game-session" && json == null && csrf == null, "Unexpected session request.");
                return SessionResponse;
            }
            Require(path == "/api/game-error" && csrf == Csrf, "Expected the session CSRF token.");
            using var document = JsonDocument.Parse(json);
            var data = document.RootElement;
            int properties = 0;
            foreach (var entry in data.EnumerateObject()) properties++;
            Require(properties == 6 && data.GetProperty("id").GetString() == Id && data.GetProperty("consent").GetBoolean(),
                "Request must include the ID and consent with no extra fields.");
            Require(data.GetProperty("session").GetString() == Session &&
                data.GetProperty("server").GetString() == ErrorDelivery.OfficialService,
                "Expected the matched game session and official service.");
            Require(data.GetProperty("mod").GetString() == Sample.Mod && data.GetProperty("summary").GetString() == Sample.Summary,
                "Payload must match the previewed error.");
            return "{\"ok\":true,\"id\":\"receipt-123\"}";
        });
        Require(calls == 2 && result.Id == Id && result.Receipt == "receipt-123" && !File.Exists(Draft(root)),
            "Confirmed delivery should return the receipt without creating a draft.");
    }

    private static void QuietConsentRevokedDuringSessionLookup()
    {
        bool allowed = true;
        int calls = 0;
        var receipt = ErrorDelivery.RequestReceipt(Id, Session, Sample, (path, json, csrf) =>
        {
            calls++;
            Require(path == "/api/game-session" && json == null, "A revoked batch must never reach the report endpoint.");
            allowed = false;
            return SessionResponse;
        }, () => allowed);
        Require(calls == 1 && receipt == null, "Recheck quiet consent after reading the desktop session.");
    }

    private static void DifferentSessionStaysLocal(string root)
    {
        int calls = 0;
        var result = ErrorDelivery.Submit(root, Id, Session, Sample, (_, _, _) =>
        {
            calls++;
            return SessionResponse.Replace(Session, Id, StringComparison.Ordinal);
        });
        Require(calls == 1 && result.Receipt == null && result.Error == null, "Wrong profile must block submission.");
        CheckSafeDraft(root);
    }

    private static void AlternateServiceStaysLocal(string root)
    {
        int calls = 0;
        var result = ErrorDelivery.Submit(root, Id, Session, Sample, (_, _, _) =>
        {
            calls++;
            return SessionResponse.Replace(ErrorDelivery.OfficialService, "https://example.invalid", StringComparison.Ordinal);
        });
        Require(calls == 1 && result.Receipt == null && result.Error == null, "Unknown service must block submission.");
        CheckSafeDraft(root);
    }

    private static void UncertainReceiptStaysLocal(string root)
    {
        int calls = 0;
        var result = ErrorDelivery.Submit(root, Id, Session, Sample, (_, _, _) =>
        {
            calls++;
            return calls == 1 ? SessionResponse : "{\"ok\":true,\"id\":\"invalid\\nreceipt\"}";
        });
        Require(calls == 2 && result.Receipt == null && result.Note.Contains("unconfirmed"),
            "Uncertain delivery must save a draft without retrying.");
        CheckSafeDraft(root);
    }

    private static void MissingDesktopStaysLocal(string root)
    {
        int calls = 0;
        var result = ErrorDelivery.Submit(root, Id, Session, Sample, (_, _, _) =>
        {
            calls++;
            throw new IOException("No connection");
        });
        Require(calls == 1 && result.Receipt == null && result.Error == null, "Connection failure must save a draft.");
        CheckSafeDraft(root);
    }

    private static void LocalChoiceCreatesDraft(string root)
    {
        var result = ErrorDelivery.SaveLocal(root, Id, Sample);
        Require(result.Receipt == null && result.Error == null, "Local choice should only save a draft.");
        CheckSafeDraft(root);
    }

    private static void OnlyCapturedReportsListed(string root)
    {
        ErrorDelivery.SaveLocal(root, Id, Sample);
        DraftWriter.Save(new DraftInput(root, "bug", "Manual report", false, OtherId), null);
        DraftWriter.Save(new DraftInput(root, "repair", "Repair request", false, new string('a', 32), "Mod"), null);
        string attached = new string('b', 32);
        File.WriteAllText(Draft(root, attached), JsonSerializer.Serialize(new
        {
            id = attached, kind = "bug", mod = "Mod", summary = "Attached report", log = "Additional log", screenshot = ""
        }));
        ErrorDelivery.SaveLocal(root, new string('c', 32), new ErrorPreview("Mod", "token = 123456"));
        File.Copy(Draft(root), Draft(root, new string('d', 32)));
        File.WriteAllText(Draft(root, new string('e', 32)), "{");
        File.WriteAllText(Draft(root, new string('f', 32)), new string('x', DraftWriter.MaxDraftBytes + 1));
        var result = CapturedBugs.Scan(root);
        Require(result.Entries.Length == 1 && result.Entries[0].Id == Id, "Only the captured legacy report should be offered.");
        Require(result.Entries[0].Preview.Summary == Sample.Summary, "Reviewed text must match the original popup preview.");
        Require(result.Invalid == 4 && result.Skipped == 3 && result.Error == null && !result.Truncated,
            "The scan should account for unsafe or ineligible drafts.");
    }

    private static void ReviewedSelectionIsFrozen(string root)
    {
        ErrorDelivery.SaveLocal(root, Id, Sample);
        ErrorDelivery.SaveLocal(root, OtherId, Sample);
        File.SetLastWriteTimeUtc(Draft(root), DateTime.UtcNow.AddMinutes(-1));
        var rows = CapturedBugs.Scan(root).Entries;
        Require(rows[0].Id == OtherId && rows[0].SavedUtc > rows[1].SavedUtc, "Show the newest captured reports first.");
        var selection = new CapturedBugSelection();
        selection.Replace(rows);
        Require(selection.Count == 0, "Newly loaded reports start unselected.");
        selection.Set(Id, true);
        Require(selection.Count == 1 && selection.Contains(Id) && !selection.Contains(OtherId), "One error may be selected.");
        selection.SelectAll();
        var selected = selection.Snapshot();
        Require(selection.Count == 2, "Select all checks every reviewed report.");
        selection.Clear();
        Require(selection.Count == 0 && selected.Select(bug => bug.Id).SequenceEqual(new[] { OtherId, Id }),
            "Clearing the list cannot change an in-flight submission snapshot.");
    }

    private static void ConfirmedSubsetAndRetry(string root)
    {
        ErrorDelivery.SaveLocal(root, Id, Sample);
        ErrorDelivery.SaveLocal(root, OtherId, Sample);
        var rows = CapturedBugs.Scan(root).Entries;
        var sent = CapturedBugs.Submit(root, Session, rows, CancellationToken.None, (id, session, preview) =>
        {
            Require(session == Session && preview.Summary == Sample.Summary, "Submission must send the reviewed text.");
            return id == Id ? "receipt-1" : null;
        });
        Require(sent.ConfirmedIds.SequenceEqual(new[] { Id }) && sent.Failed == 1 && sent.CleanupFailed == 0,
            "A partial acknowledgement distinguishes sent and unconfirmed reports.");
        Require(!File.Exists(Draft(root)) && File.Exists(Draft(root, OtherId)),
            "Only the acknowledged draft may be removed.");
        var retry = CapturedBugs.Scan(root).Entries;
        sent = CapturedBugs.Submit(root, Session, retry, CancellationToken.None, (id, session, preview) =>
        {
            Require(id == OtherId && preview.Summary == Sample.Summary, "Retry must reuse the same ID and reviewed text.");
            return "receipt-2";
        });
        Require(sent.Failed == 0 && sent.ConfirmedIds.SequenceEqual(new[] { OtherId }) && !File.Exists(Draft(root, OtherId)),
            "Retry should clear only the remaining draft.");
    }

    private static void ChangedDraftsStayLocal(string root)
    {
        ErrorDelivery.SaveLocal(root, Id, Sample);
        ErrorDelivery.SaveLocal(root, OtherId, Sample);
        var rows = CapturedBugs.Scan(root).Entries;
        File.AppendAllText(Draft(root), " ");
        var sent = CapturedBugs.Submit(root, Session, rows, CancellationToken.None, (id, session, preview) =>
        {
            Require(id == OtherId, "A draft changed since review cannot be sent.");
            File.AppendAllText(Draft(root, OtherId), " ");
            return "receipt-1";
        });
        Require(sent.Changed == 1 && sent.CleanupFailed == 1 && sent.ConfirmedIds.SequenceEqual(new[] { OtherId }),
            "A change after acknowledgement must preserve both the receipt and changed draft.");
        Require(File.Exists(Draft(root)) && File.Exists(Draft(root, OtherId)), "Changed files must stay available.");
    }

    private static void CancellationStopsRemainingSends(string root)
    {
        ErrorDelivery.SaveLocal(root, Id, Sample);
        ErrorDelivery.SaveLocal(root, OtherId, Sample);
        File.SetLastWriteTimeUtc(Draft(root, OtherId), DateTime.UtcNow.AddMinutes(-1));
        using var stop = new CancellationTokenSource();
        var sent = CapturedBugs.Submit(root, Session, CapturedBugs.Scan(root).Entries, stop.Token, (id, session, preview) =>
        {
            Require(id == Id, "Only the current request can finish after cancellation.");
            stop.Cancel();
            return "receipt-1";
        });
        Require(sent.ConfirmedIds.SequenceEqual(new[] { Id }) && sent.Cancelled == 1 && File.Exists(Draft(root, OtherId)),
            "Cancellation must keep unattempted drafts local.");
    }

    private static void RedirectedDraftsStayLocal(string root)
    {
        ErrorDelivery.SaveLocal(root, Id, Sample);
        var rows = CapturedBugs.Scan(root).Entries;
        string elsewhere = Path.Combine(root, "moved-outbox");
        string outbox = Path.GetDirectoryName(Draft(root));
        Directory.Move(outbox, elsewhere);
        Directory.CreateSymbolicLink(outbox, elsewhere);
        var scan = CapturedBugs.Scan(root);
        Require(scan.Error != null && scan.Entries.Length == 0, "A redirected outbox cannot be scanned.");
        var sent = CapturedBugs.Submit(root, Session, rows, CancellationToken.None,
            (id, session, preview) => throw new Exception("A redirected draft cannot be sent."));
        Require(sent.Changed == 1 && File.Exists(Path.Combine(elsewhere, Id + ".json")),
            "A redirected outbox must be untouched.");
    }

    private static void AssistantReusesVerifiedGameSession()
    {
        int calls = 0;
        string Exchange(string path, string json, string csrf, CancellationToken stop)
        {
            calls++;
            if (calls == 1)
            {
                Require(path == "/api/game-session?assistant=1" && json == null && csrf == null,
                    "Chat must request the active game session at the loopback endpoint.");
                return SessionResponse;
            }
            Require(path == "/api/assistant/bridge" && csrf == Csrf, "Chat must use the desktop CSRF token.");
            using var document = JsonDocument.Parse(json);
            var body = document.RootElement;
            Require(body.EnumerateObject().Count() == 2 && body.GetProperty("session").GetString() == Session,
                "Chat sends only the session and question.");
            Require(body.GetProperty("question").GetString() == (calls == 2 ? "Why did my profile fail?" : ""),
                "Refresh polls must never resend the question.");
            return calls == 2
                ? "{\"enabled\":true,\"busy\":true,\"messages\":[{\"role\":\"user\",\"text\":\"Why did my profile fail?\"}]}"
                : "{\"enabled\":true,\"busy\":false,\"messages\":[{\"role\":\"assistant\",\"text\":\"One build differs.\"}]}";
        }
        var sent = AssistantDesktop.Poll(Session, "Why did my profile fail?", null, CancellationToken.None, Exchange);
        Require(sent?.Csrf == Csrf && sent.Conversation.enabled && sent.Conversation.busy,
            "The first response represents an accepted request in progress.");
        var result = AssistantDesktop.Poll(Session, "", sent.Csrf, CancellationToken.None, Exchange);
        Require(calls == 3 && result?.Conversation.busy == false &&
            result.Conversation.messages[0].text == "One build differs.",
            "The poll uses the existing token and reads the completed reply.");
    }

    private static void AssistantRejectsUnusableSessionAndQuestions()
    {
        var wrongGame = AssistantDesktop.Poll(Session, "Inspect inventory.", null, CancellationToken.None,
            (path, _, _, _) =>
            {
                Require(path == AssistantDesktop.SessionPath, "A stale game session must prevent sending.");
                return SessionResponse.Replace(Session, Id, StringComparison.Ordinal);
            });
        Require(wrongGame == null, "A different binding must fail closed.");
        var tooLong = AssistantDesktop.Poll(Session, new string('é', 601), Csrf, CancellationToken.None,
            (_, _, _, _) => throw new Exception("An oversized question cannot be sent."));
        Require(tooLong == null, "Question limits must use UTF-8 bytes.");
        using var stop = new CancellationTokenSource();
        var cancelled = AssistantDesktop.Poll(Session, "Inspect inventory.", null, stop.Token, (path, _, _, _) =>
        {
            Require(path == AssistantDesktop.SessionPath, "Closing the panel before lookup must cancel any pending send.");
            stop.Cancel();
            return SessionResponse;
        });
        Require(cancelled == null, "A closed panel must discard a stale session lookup.");
    }

    private static void AssistantReportsDisabledAndChecksResponseShape()
    {
        var disabled = AssistantDesktop.Poll(Session, "", Csrf, CancellationToken.None,
            (_, _, _, _) => "{\"enabled\":false,\"busy\":false,\"messages\":[]}");
        Require(disabled?.Conversation.enabled == false, "The panel must detect desktop opt-in state.");
        foreach (string malformed in new[] { "{", "{}", "{\"enabled\":true}",
            "{\"enabled\":true,\"messages\":[{\"role\":\"tool\",\"text\":\"unexpected\"}]}" })
            Require(AssistantDesktop.Poll(Session, "", Csrf, CancellationToken.None,
                (_, _, _, _) => malformed) == null, "Unexpected responses must not render as assistant messages.");
    }

    private static void ModDiagnosticsCaptureKeepsOnlySafeCounts()
    {
        var capture = new ModDiagnosticsCapture();
        capture.SetLoaded(34, ModDiagnosticsCapture.LabelBit("AutoMine") |
            ModDiagnosticsCapture.LabelBit("Guest Inventory Guard") | ModDiagnosticsCapture.LabelBit("Inventory Stacking") |
            ModDiagnosticsCapture.LabelBit("PlanetCrafter Player Sync") | ModDiagnosticsCapture.LabelBit("ModConfMenu"));
        const string privateData = "private payload from /home/player inviteCode=1A2B3C";
        foreach (ModDiagnosticLevel level in Enum.GetValues(typeof(ModDiagnosticLevel)))
            capture.Record("AutoMine", level, privateData);
        capture.Record("Unity Log", ModDiagnosticLevel.Error,
            "InvalidOperationException: Queue empty.\n at InventoriesHandler.AddOrRemoveItemClientRpc\n" + privateData);
        capture.Record("Unity", ModDiagnosticLevel.Error, "InvalidOperationException: Queue empty.\n" + privateData);
        capture.Record("Inventory Stacking", ModDiagnosticLevel.Warning,
            "[QueueWatchdog] InventoriesHandler._callbackAddOrRemoveQueue has not been empty for 1s " + privateData);
        capture.Record("Guest Inventory Guard", ModDiagnosticLevel.Warning, "Mining request timed out. " + privateData);
        capture.Record("PlanetCrafter Player Sync", ModDiagnosticLevel.Error, privateData);
        capture.Record("ModConfMenu.Patcher.Be5", ModDiagnosticLevel.Message, privateData);
        capture.Record("private scanner in /home/player", ModDiagnosticLevel.Debug, privateData);
        capture.Record("Building Upgrade", ModDiagnosticLevel.Info, privateData); // Unmapped in this load.
        capture.Record("unknown", (ModDiagnosticLevel)0, privateData);

        var snapshot = capture.Freeze();
        Require(snapshot.version == 1 && snapshot.loaded == 34 && snapshot.unknown == 2 && snapshot.dropped == 1,
            "The loaded, unmapped and dropped counts must be reported.");
        Require(snapshot.queueWatchdog == 1 && snapshot.queueEmpty == 1 && snapshot.miningTimeout == 1 &&
                capture.ErrorSequence == 5,
            "Only recognized occurrences can increment fixed incident counters.");
        var mine = snapshot.sources.Single(row => row.source == "AutoMine");
        Require(mine.debug == 1 && mine.info == 1 && mine.message == 1 && mine.warning == 1 && mine.error == 1 && mine.fatal == 1,
            "All six levels must be retained for a loaded mod.");
        Require(snapshot.sources.Single(row => row.source == "Unity").error == 2 &&
                snapshot.sources.Single(row => row.source == "PlanetCrafter Player Sync").error == 1 &&
                snapshot.sources.Single(row => row.source == "ModConfMenu").message == 1,
            "The runtime, Player Sync itself, and recognized aliases must count.");
        string json = SteamFriendProtocol.Encode(snapshot);
        Require(!json.Contains(privateData) && !json.Contains("/home/player") && !json.Contains("1A2B3C") &&
                !json.Contains("Building Upgrade"), "Diagnostic context must never expose raw log text or an unmapped name.");
        capture.Record("AutoMine", ModDiagnosticLevel.Debug, null);
        Require(capture.Freeze().sources.Single(row => row.source == "AutoMine").debug == 2 && mine.debug == 1,
            "A frozen report must not change when further observations arrive.");
        var preview = new ErrorPreview("Unknown source", "Private local preview")
            .WithAutomaticSummary(capture.AutomaticSummary("Unknown source", true));
        Require(preview.Mod == "Unknown source" && preview.ForAutomaticReport().Mod == "Other" &&
                preview.ForAutomaticReport().Summary == "A mod with an unrecognized log source reported a fatal error." &&
                capture.AutomaticSummary("Player account 1234", false) == "A mod with an unrecognized log source reported an error." &&
                capture.AutomaticSummary("Unity Log", true) == null,
            "Only an explicit review can send an unmapped logger preview.");
    }

    private static void ModDiagnosticsBoundsReportsAndReusesRepeats()
    {
        var capture = new ModDiagnosticsCapture();
        capture.SetLoaded(500, 0);
        for (int i = 0; i < ModDiagnosticsCapture.CounterLimit + 5; i++)
            capture.Record("Unity Log", ModDiagnosticLevel.Debug, null);
        var bounded = capture.Freeze();
        Require(bounded.loaded == ModDiagnosticsCapture.LoadedLimit && bounded.dropped == 5 &&
                bounded.sources.Single().debug == ModDiagnosticsCapture.CounterLimit,
            "The per-level and loaded counts must saturate, and overflow must be observable.");
        Require(capture.ForError("Unity Log", "First report", false) == null,
            "A quiet repeat cannot allocate its own diagnostic snapshot.");
        var first = capture.ForError("Unity Log", "First report", true);
        Require(first != null && ReferenceEquals(first, capture.ForError("Unity Log", "First report", false)),
            "Reused evidence must have a stable body.");
        int budget = ErrorPromptPolicy<ErrorPreview>.QuietCapacity;
        for (int i = 1; i < budget; i++)
            Require(capture.ForError("Mod", "Distinct report " + i, true) != null,
                "Distinct errors in a burst each get evidence up to the existing quiet repeat capacity.");
        Require(capture.ForError("Mod", "Budget overflow", true) == null &&
                ReferenceEquals(first, capture.ForError("Unity Log", "First report", false)),
            "Bounded evidence must preserve original bodies for already tracked errors.");
        Require(new ModDiagnosticsCapture().ForError("Unity Log", "First report", false) == null,
            "Re-enabled sharing must not reuse evidence from a previous consent.");
    }

    private static void ModDiagnosticWarningsSuppressOnlyOverlaps()
    {
        const string watchdog = "[QueueWatchdog] InventoriesHandler._callbackAddOrRemoveQueue has not been empty";
        const string timeout = "Mining request timed out.";
        var capture = new ModDiagnosticsCapture();
        capture.SetLoaded(2, ModDiagnosticsCapture.LabelBit("Inventory Stacking") |
            ModDiagnosticsCapture.LabelBit("Guest Inventory Guard"));
        var schedule = new ModDiagnosticWarningSchedule();
        capture.Record("Unity Log", ModDiagnosticLevel.Error, "First local error");
        Require(schedule.TryReserve(1, capture.ReadIncidents(), true) == null, "An error begins an overlap window.");
        capture.Record("Inventory Stacking", ModDiagnosticLevel.Warning, watchdog);
        Require(schedule.TryReserve(2, capture.ReadIncidents(), true) == null && schedule.Suppressed == 1,
            "A warning in the same interval stays covered by the error.");
        capture.Record("Inventory Stacking", ModDiagnosticLevel.Warning, watchdog);
        Require(schedule.TryReserve(20, capture.ReadIncidents(), true) == null,
            "A new unrelated warning starts its own interval after the error.");
        capture.Record("Guest Inventory Guard", ModDiagnosticLevel.Warning, timeout);
        Require(schedule.TryReserve(34, capture.ReadIncidents(), true) == null, "Collect nearby warnings into the same report.");
        var selection = schedule.TryReserve(35, capture.ReadIncidents(), true);
        Require(selection.HasValue && selection.Value.Errors == 1 && schedule.Attempts == 1,
            "An earlier unrelated error must not disable future standalone warning uploads.");
        var body = selection.Value.WarningReport();
        Require(body.queueWatchdog == 1 && body.miningTimeout == 1 && body.queueEmpty == 0 &&
                body.loaded == 0 && body.unknown == 0 && body.dropped == 0 &&
                body.sources.Length == 2 && body.sources.All(source => source.warning == 1 && source.error == 0),
            "The report contains only new incident counts and their warning sources.");

        int calls = 0;
        var result = ErrorDelivery.RequestReceipt(Id, Session, Sample, (path, _, _) =>
        {
            calls++;
            Require(path == ErrorDelivery.SessionPath, "An error logged during session lookup must prevent the warning POST.");
            capture.Record("Unity Log", ModDiagnosticLevel.Fatal, "New concurrent error");
            return SessionResponse.Substring(0, SessionResponse.Length - 1) + ",\"modDiagnosticsVersion\":1}";
        }, () => capture.ErrorSequence == selection.Value.Errors, selection.Value.WarningReport,
            () => capture.ErrorSequence == selection.Value.Errors, requireDiagnostics: true);
        Require(result == null && calls == 1, "A scheduled batch cancels when the error sequence advances.");

        capture.Record("Guest Inventory Guard", ModDiagnosticLevel.Warning, timeout);
        schedule.SuppressOverlap(40, capture.ReadIncidents());
        Require(schedule.Suppressed == 2 && schedule.TryReserve(160, capture.ReadIncidents(), true) == null,
            "A cancelled or local alert covers warnings already pending and they must never surface later.");
        capture.Record("Guest Inventory Guard", ModDiagnosticLevel.Warning, timeout);
        Require(schedule.TryReserve(161, capture.ReadIncidents(), false) == null,
            "Missing permission or a busy game must hold the new warning.");
        var afterCancel = schedule.TryReserve(177, capture.ReadIncidents(), true);
        Require(afterCancel.HasValue && afterCancel.Value.QueueWatchdog == 0 && afterCancel.Value.MiningTimeout == 1,
            "A new timeout after cancellation contains no counts from the cancelled interval.");
    }

    private static void ModDiagnosticsDeliveryNegotiatesAndRespectsOptOut()
    {
        string current = SessionResponse.Substring(0, SessionResponse.Length - 1) + ",\"modDiagnosticsVersion\":1}";
        var capture = new ModDiagnosticsCapture();
        capture.SetLoaded(1, ModDiagnosticsCapture.LabelBit("Guest Inventory Guard"));
        capture.Record("Guest Inventory Guard", ModDiagnosticLevel.Warning, "Mining request timed out.");
        int lookedUp = 0, acknowledged = 0;
        Func<ModDiagnosticsSnapshot> Snapshot = () => { lookedUp++; return capture.Freeze(); };
        string Response(string response, bool expectDiagnostics, string id, string session)
        {
            return ErrorDelivery.RequestReceipt(id, session, Sample, (path, json, csrf) =>
            {
                if (path == ErrorDelivery.SessionPath) return response;
                using var document = JsonDocument.Parse(json);
                var form = document.RootElement;
                bool found = form.TryGetProperty("modDiagnostics", out var context);
                Require(found == expectDiagnostics && form.EnumerateObject().Count() == (found ? 7 : 6),
                    "Only a compatible and authorized desktop can receive the extended JSON contract.");
                if (found)
                    Require(context.GetProperty("miningTimeout").GetInt32() == 1 &&
                            context.GetProperty("sources").GetArrayLength() == 1,
                        "The wire object contains the bounded diagnostic evidence.");
                return "{\"ok\":true,\"id\":\"receipt-123\"}";
            }, () => true, Snapshot, () => true, () => acknowledged++);
        }
        Require(Response(SessionResponse, false, Id, Session) == "receipt-123" &&
                Response(current, true, OtherId, Session) == "receipt-123" && lookedUp == 1 && acknowledged == 1,
            "Legacy submissions stay exact and only a confirmed extended receipt is acknowledged.");

        bool share = true;
        var sanitized = ErrorDelivery.RequestReceipt(Id, Session, Sample, (path, json, csrf) =>
        {
            if (path == ErrorDelivery.SessionPath) return current;
            using var document = JsonDocument.Parse(json);
            Require(!document.RootElement.TryGetProperty("modDiagnostics", out _),
                "Revoking attachment consent while preparing its body must preserve only the ordinary error.");
            return "{\"ok\":true,\"id\":\"receipt-123\"}";
        }, () => true, () =>
        {
            share = false;
            return capture.Freeze();
        }, () => share);
        Require(sanitized == "receipt-123", "A normal report can still be sent after attachment opt-out.");

        int standaloneCalls = 0;
        var warning = ErrorDelivery.RequestReceipt(Id, Session, Sample, (path, _, _) =>
        {
            standaloneCalls++;
            Require(path == ErrorDelivery.SessionPath, "A standalone warning cannot fall back to a summary-only post.");
            return SessionResponse;
        }, () => true, Snapshot, () => true, requireDiagnostics: true);
        Require(warning == null && standaloneCalls == 1, "An older desktop does not receive standalone diagnostic reports.");
        WithDirectory(root =>
        {
            var original = new ErrorPreview("Unrecognized logger", "Useful local preview")
                .WithAutomaticSummary(capture.AutomaticSummary("Unrecognized logger", false));
            var saved = ErrorDelivery.SubmitDiagnosticError(root, Id, Session, original, () => true, null,
                () => false, null, automaticForm: true, exchange: (path, json, csrf) =>
                {
                    if (path == ErrorDelivery.SessionPath) return current;
                    using var document = JsonDocument.Parse(json);
                    Require(document.RootElement.GetProperty("mod").GetString() == "Other" &&
                            document.RootElement.GetProperty("summary").GetString() != original.Summary,
                        "An automatic report hides unrecognized source text.");
                    return "{\"ok\":false}";
                });
            using var draft = JsonDocument.Parse(File.ReadAllText(Draft(root)));
            Require(saved.Error == null && saved.Receipt == null &&
                    draft.RootElement.GetProperty("summary").GetString() == original.Summary,
                "An unconfirmed automatic submission keeps the redacted context available for local review.");
        });
    }

    private static void ModFailureReportsPreserveFirstCauseAndCountRepeats()
    {
        const long at = 1798248540;
        var capture = new ModFailureCapture();
        var schedule = new ModFailureSchedule();
        Require(capture.Record(ModFailureCategory.Inventory, "AutoMine", "0.8.6", "InvalidDataException", "settings", 2, at),
            "An initial verification failure must record its reviewed mod, exception and stage.");
        var initial = schedule.Reserve(capture, 0, at, out int count);
        Require(initial != null && count == 2 && initial.Source == "AutoMine" && initial.Version == "0.8.6" &&
                initial.At == at && initial.Reason == "InvalidDataException" && initial.Stage == "settings",
            "The first typed failure must be available immediately.");
        Require(capture.Record(ModFailureCategory.Inventory, "Inventory Stacking", "2.0.7", "IOException", "read", 3, at + 1) &&
                schedule.Reserve(capture, 60, at + 60, out _) == null,
            "A repeated verification increments its count without an immediate second report.");
        Require(capture.Record(ModFailureCategory.SteamInvite, "private source", "1.1.1", "Unconfirmed", "desktopPoll", 1, at + 60),
            "The Steam incident category must retain its own first observation.");
        var steam = schedule.Reserve(capture, 60, at + 60, out int steamCount);
        Require(steam?.Source == "PlanetCrafter Player Sync" && steamCount == 1,
            "A first Steam failure must not wait for an inventory aggregate.");
        var update = schedule.Reserve(capture, 120, at + 120, out int aggregateCount);
        Require(ReferenceEquals(initial, update) && aggregateCount == 5 && update.Snapshot(aggregateCount).incident.at == at &&
                update.Snapshot(aggregateCount).incident.count == 5,
            "Aggregate updates reuse the exact first evidence and count subsequent failures.");
        Require(schedule.Reserve(capture, 240, at + 240, out _) == null,
            "Unchanged evidence must not be submitted again.");
        Require(!capture.Record(ModFailureCategory.Inventory, "mod", "1.0", "IOException", "/private/path", 1, at + 241),
            "Unrecognized stages never enter the report.");
        Require(capture.Record(ModFailureCategory.Inventory, "private source /home/player", "9.9.9",
                "private unexpected error", "worker", 1, at + 700),
            "A much later incident starts a fresh bounded observation.");
        var later = schedule.Reserve(capture, 700, at + 700, out int rotated);
        Require(rotated == 1 && later.Source == "Other" && later.Version == "" && later.Reason == "OtherException" &&
                !capture.Current(initial),
            "Rotation rejects old work and strips unrecognized source, version and exception names.");
        capture.Clear();
        Require(!capture.Current(later) && schedule.Reserve(capture, 701, at + 701, out _) == null,
            "A local-only choice retires pending incident snapshots.");
    }

    private static void ModFailureReportsUseNegotiatedNestedWireData()
    {
        const long at = 1798248540;
        var capture = new ModFailureCapture();
        capture.Record(ModFailureCategory.Inventory, "AutoMine", "0.8.6", "InvalidDataException", "identity", 2, at);
        var incident = capture.Inventory;
        string basic = SessionResponse.Substring(0, SessionResponse.Length - 1) + ",\"modDiagnosticsVersion\":1}";
        string supported = basic.Substring(0, basic.Length - 1) + ",\"modFailureVersion\":1}";
        int posted = 0, acknowledged = 0;
        string Deliver(string response) => ErrorDelivery.RequestFailureReceipt(Id, Session,
            () => capture.Current(incident), () => incident.Snapshot(2), () => acknowledged++, (path, json, csrf) =>
            {
                if (path == ErrorDelivery.SessionPath) return response;
                posted++;
                using var request = JsonDocument.Parse(json);
                var body = request.RootElement;
                var diagnostics = body.GetProperty("modDiagnostics");
                var data = diagnostics.GetProperty("incident");
                Require(csrf == Csrf && body.GetProperty("mod").GetString() == ModFailureCapture.ReportMod &&
                        body.GetProperty("summary").GetString() == ModFailureCapture.ReportSummary &&
                        data.GetProperty("category").GetString() == "inventory" &&
                        data.GetProperty("source").GetString() == "AutoMine" &&
                        data.GetProperty("version").GetString() == "0.8.6" &&
                        data.GetProperty("reason").GetString() == "InvalidDataException" &&
                        data.GetProperty("stage").GetString() == "identity" &&
                        data.GetProperty("count").GetInt32() == 2 && data.GetProperty("at").GetInt64() == at &&
                        diagnostics.GetProperty("sources").GetArrayLength() == 0,
                    "The production Newtonsoft serializer must emit the complete nested failure DTO.");
                return "{\"ok\":true,\"id\":\"confirmed-failure\"}";
            });
        Require(Deliver(basic) == null && posted == 0 && acknowledged == 0,
            "The original diagnostic capability must not send new failure DTOs.");
        Require(Deliver(supported) == "confirmed-failure" && posted == 1 && acknowledged == 1,
            "Both capabilities and a receipt are required.");
        var stale = ErrorDelivery.RequestFailureReceipt(OtherId, Session, () => capture.Current(incident),
            () => incident.Snapshot(2), null, (path, _, _) =>
            {
                Require(path == ErrorDelivery.SessionPath, "A cleared failure cannot reach the report endpoint.");
                capture.Clear();
                return supported;
            });
        Require(stale == null, "Clearing the active capture during negotiation revokes the incident.");
    }

    private const string TransientReport = "{\"ok\":false,\"error\":\"Temporary service failure\",\"retryable\":true";

    private static void AutomaticRetryFreezesItsIncidentAndRechecksTheSession()
    {
        const long at = 1798248540;
        var capture = new ModFailureCapture();
        capture.Record(ModFailureCategory.Inventory, "AutoMine", "0.8.6", "InvalidDataException", "identity", 1, at);
        string sessionReply = SessionResponse.Substring(0, SessionResponse.Length - 1) +
            ",\"modDiagnosticsVersion\":1,\"modFailureVersion\":1}";
        string secondCsrf = new string('d', Csrf.Length);
        var metrics = new ErrorDelivery.RetryMetrics();
        var delays = new List<int>();
        int lookups = 0, posts = 0, snapshots = 0, acknowledgements = 0;
        long clock = 0;
        string frozen = null;
        var receipt = ErrorDelivery.RequestAutomaticReceipt(Id, Session,
            new ErrorPreview(ModFailureCapture.ReportMod, ModFailureCapture.ReportSummary), () => true,
            () =>
            {
                snapshots++;
                var first = capture.Inventory;
                return first.Snapshot(first.Count);
            },
            () => true, () => acknowledgements++, CancellationToken.None, metrics, requireDiagnostics: true,
            requireFailure: true, exchange: (path, body, csrf, deadline, _) =>
            {
                Require(deadline > 0, "Each network request has a positive bounded timeout.");
                if (path == ErrorDelivery.SessionPath)
                {
                    lookups++;
                    return new ErrorDelivery.AttemptResponse(200, lookups == 1 ? sessionReply :
                        sessionReply.Replace(Csrf, secondCsrf, StringComparison.Ordinal));
                }
                posts++;
                frozen ??= body;
                Require(body == frozen && csrf == (posts == 1 ? Csrf : secondCsrf),
                    "Retries must reuse the complete serialized report but accept fresh CSRF from the same binding.");
                using var request = JsonDocument.Parse(body);
                Require(request.RootElement.GetProperty("id").GetString() == Id &&
                        request.RootElement.GetProperty("session").GetString() == Session &&
                        request.RootElement.GetProperty("modDiagnostics").GetProperty("incident").GetProperty("count").GetInt32() == 1,
                    "The operation, session, and incident count must remain frozen.");
                if (posts == 1)
                {
                    capture.Record(ModFailureCategory.Inventory, "Other", "", "IOException", "open", 5, at + 1);
                    return new ErrorDelivery.AttemptResponse(502, TransientReport + ",\"retryAfterSeconds\":60}");
                }
                return posts == 2 ? new ErrorDelivery.AttemptResponse(503) :
                    new ErrorDelivery.AttemptResponse(200, "{\"ok\":true,\"id\":\"retry-confirmed\"}");
            }, elapsedMilliseconds: () => clock, delay: (milliseconds, _) =>
            {
                delays.Add(milliseconds);
                clock += milliseconds;
                return Task.CompletedTask;
            }).GetAwaiter().GetResult();
        Require(receipt == "retry-confirmed" && lookups == 3 && posts == 3 && snapshots == 1 && acknowledgements == 1 &&
                delays.SequenceEqual(new[] { 60000, 5000 }) && metrics.Attempts == 2 && metrics.Posted == 2 && metrics.Recovered == 1,
            "A retry must honor the service's 60 seconds and acknowledge only the final successful receipt.");
    }

    private static void AutomaticRetryStopsOnRevocationAndChangedBinding()
    {
        foreach (string change in new[] { "consent", "attachment", "stop", "server", "session", "capability" })
        {
            using var stop = new CancellationTokenSource();
            var metrics = new ErrorDelivery.RetryMetrics();
            bool consent = true, attachment = true;
            long clock = 0;
            int posts = 0, lookups = 0, snapshots = 0;
            string supported = SessionResponse.Substring(0, SessionResponse.Length - 1) + ",\"modDiagnosticsVersion\":1}";
            var receipt = ErrorDelivery.RequestAutomaticReceipt(Id, Session, Sample, () => consent,
                () =>
                {
                    snapshots++;
                    return new ModDiagnosticsSnapshot { sources = Array.Empty<ModDiagnosticsSource>() };
                },
                () => attachment, () => throw new Exception("An unconfirmed report cannot acknowledge."), stop.Token, metrics,
                exchange: (path, body, csrf, deadline, token) =>
                {
                    if (path == ErrorDelivery.SessionPath)
                    {
                        lookups++;
                        string response = supported;
                        if (lookups > 1)
                        {
                            if (change == "server")
                                response = supported.Replace(ErrorDelivery.OfficialService, "https://example.invalid");
                            if (change == "session") response = supported.Replace(Session, OtherId);
                            if (change == "capability") response = SessionResponse;
                        }
                        return new ErrorDelivery.AttemptResponse(200, response);
                    }
                    posts++;
                    return new ErrorDelivery.AttemptResponse(ErrorDelivery.AttemptResponse.TransportFailure);
                }, elapsedMilliseconds: () => clock, delay: (milliseconds, token) =>
                {
                    clock += milliseconds;
                    if (change == "consent") consent = false;
                    if (change == "attachment") attachment = false;
                    if (change == "stop")
                    {
                        stop.Cancel();
                        return Task.FromCanceled(token);
                    }
                    return Task.CompletedTask;
                }).GetAwaiter().GetResult();
            bool revoked = change is "consent" or "attachment" or "stop";
            Require(receipt == null && posts == 1 && snapshots == 1 && clock == 1000 &&
                    lookups == (revoked ? 1 : 2) && metrics.Posted == 0 && metrics.Canceled == (revoked ? 1 : 0),
                "An automatic retry cannot outlive its authorization or use a changed session, service, or capability.");
        }
    }

    private static void AutomaticRetriesRejectPermanentOrMalformedRepliesAndRespectBudget()
    {
        foreach (var answer in new[]
        {
            new ErrorDelivery.AttemptResponse(400), new ErrorDelivery.AttemptResponse(403),
            new ErrorDelivery.AttemptResponse(502, "{\"error\":\"Permanent upstream failure\"}"),
            new ErrorDelivery.AttemptResponse(502, TransientReport.Replace("true", "\"true\"") + "}"),
            new ErrorDelivery.AttemptResponse(502, TransientReport + ",\"retryAfterSeconds\":\"60\"}"),
            new ErrorDelivery.AttemptResponse(502, TransientReport.Replace("false", "true") + "}"),
            new ErrorDelivery.AttemptResponse(502, TransientReport + "} trailing"),
            new ErrorDelivery.AttemptResponse(200, "{\"ok\":true}")
        })
        {
            int posts = 0;
            var receipt = ErrorDelivery.RequestAutomaticReceipt(Id, Session, Sample, () => true, null, null, null,
                CancellationToken.None, null, exchange: (path, _, _, _, _) =>
                {
                    if (path == ErrorDelivery.SessionPath) return new ErrorDelivery.AttemptResponse(200, SessionResponse);
                    posts++;
                    return answer;
                }, delay: (_, _) => throw new Exception("Permanent or malformed responses cannot retry.")).GetAwaiter().GetResult();
            Require(receipt == null && posts == 1, "Permanent or malformed responses must stop after one POST.");
        }

        var metrics = new ErrorDelivery.RetryMetrics();
        var waits = new List<int>();
        int sends = 0;
        long now = 0;
        var failed = ErrorDelivery.RequestAutomaticReceipt(Id, Session, Sample, () => true, null, null, null,
            CancellationToken.None, metrics, exchange: (path, _, _, _, _) =>
            {
                if (path == ErrorDelivery.SessionPath) return new ErrorDelivery.AttemptResponse(200, SessionResponse);
                sends++;
                return new ErrorDelivery.AttemptResponse(ErrorDelivery.AttemptResponse.TransportFailure);
            }, elapsedMilliseconds: () => now, delay: (milliseconds, _) =>
            {
                waits.Add(milliseconds);
                now += milliseconds;
                return Task.CompletedTask;
            }).GetAwaiter().GetResult();
        Require(failed == null && sends == 3 && waits.SequenceEqual(new[] { 1000, 5000 }) && metrics.Exhausted == 1,
            "Transient failures stop after three attempts and use one and five second backoffs.");

        int attempts = 0;
        now = 35000;
        var overBudget = ErrorDelivery.RequestAutomaticReceipt(OtherId, Session, Sample, () => true, null, null, null,
            CancellationToken.None, metrics, exchange: (path, _, _, _, _) =>
            {
                if (path == ErrorDelivery.SessionPath) return new ErrorDelivery.AttemptResponse(200, SessionResponse);
                attempts++;
                return new ErrorDelivery.AttemptResponse(429, retryAfterSeconds: 60);
            }, elapsedMilliseconds: () => now,
            delay: (_, _) => throw new Exception("The full Retry-After cannot fit the original budget.")).GetAwaiter().GetResult();
        Require(overBudget == null && attempts == 1 && metrics.Exhausted == 2,
            "Do not shorten Retry-After to fit the 90 second budget.");
    }

    private static GameplayContext GameplayFixture(GameplaySample sample = default)
    {
        var context = GameplayContext.Classify("Unity Log",
            "InvalidOperationException: fixture-private-coordinate (14.2, 3, 90)." + DiagnosticRoundTrip.GameplayFrame,
            sample);
        Require(context != null, "The recognized gameplay frame should produce an attachment.");
        return context;
    }

    private static void GameplayEvidencePreservesCaptureAndGrouping()
    {
        var consent = new object();
        var sample = new GameplaySample(8, 8, 8, 0);
        var first = new RawError("Unity Log", "Same raw error", 1, consent, true, sample: sample);
        sample = new GameplaySample(8, 0, 0, 0);
        var later = new RawError("Unity Log", "Same raw error", 1, consent, true, sample: sample);
        Require(first.Sample.Immediate == 8 && !first.Equals(later), "The log listener freezes a by-value sample.");

        var gameplay = GameplayFixture(first.Sample);
        var reviewed = new ErrorPreview("Unity Log", "First redacted detail").WithGameplayContext(gameplay)
            .WithAutomaticSummary("A generic automatic summary.");
        var automatic = reviewed.ForAutomaticReport();
        var other = new ErrorPreview("Unity Log", "Second redacted detail").WithGameplayContext(gameplay)
            .ForAutomaticReport();
        Require(automatic.Mod == "Other" && automatic.Summary == gameplay.AutomaticSummary &&
            automatic.Summary == other.Summary && automatic.Group.Equals(reviewed.Group) &&
            ReferenceEquals(automatic.Gameplay, gameplay) && reviewed.Summary == "First redacted detail",
            "Both preview copies retain their captured evidence and the original redacted grouping key.");
        var capture = new ModDiagnosticsCapture();
        var snapshot = capture.ForError(automatic, true);
        Require(ReferenceEquals(snapshot, capture.ForError(reviewed, false)) &&
            !ReferenceEquals(snapshot, capture.ForError(other, true)),
            "A shared fixed summary cannot alias independent local error snapshots.");

        var policy = new ErrorPromptPolicy<ErrorPreview>();
        policy.Record(reviewed.Mod, reviewed.Summary, reviewed, 0, 1, consent);
        policy.PickNext(0, true);
        policy.MarkVisible(0);
        policy.Complete(5, consent);
        var next = reviewed.WithGameplayContext(GameplayFixture(later.Sample));
        policy.Record(next.Mod, next.Summary, next, 10, 2, consent);
        var repeat = policy.PickQuiet(10, consent);
        Require(repeat?.Count == 2 && ReferenceEquals(repeat.Preview.Gameplay, gameplay),
            "An exact quiet repeat retains the first sample captured for its current consent.");
    }

    private static void GameplayDeliveryNegotiatesOnlyOrdinaryReports()
    {
        var gameplay = GameplayFixture(new GameplaySample(8, 8, 8, 0));
        var reviewed = new ErrorPreview("Unity Log", "Reviewed local detail").WithGameplayContext(gameplay);
        var capture = new ModDiagnosticsCapture();
        string diagnostics = SessionResponse.Substring(0, SessionResponse.Length - 1) + ",\"modDiagnosticsVersion\":1}";
        string current = diagnostics.Substring(0, diagnostics.Length - 1) + ",\"gameplayContextVersion\":1}";
        string Submit(ErrorPreview preview, string session, bool approved, int expected, bool revoke = false)
        {
            bool permitted = approved;
            return ErrorDelivery.RequestReceipt(Id, Session, preview, (path, json, csrf) =>
            {
                if (path == ErrorDelivery.SessionPath) return session;
                using var parsed = JsonDocument.Parse(json);
                var form = parsed.RootElement;
                bool hasGameplay = form.TryGetProperty("gameplayContext", out var attachment);
                Require(form.EnumerateObject().Count() == expected &&
                    form.TryGetProperty("modDiagnostics", out _) == (expected >= 7) &&
                    hasGameplay == (expected == 8),
                    "The report shape must match the negotiated extension and current consent.");
                Require(form.GetProperty("mod").GetString() == preview.Mod &&
                    form.GetProperty("summary").GetString() == preview.Summary,
                    "Manual submissions retain reviewed text and automatic submissions use fixed text.");
                if (expected == 8)
                {
                    var actual = attachment.EnumerateObject().ToDictionary(field => field.Name,
                        field => field.Value.GetInt32());
                    Require(actual.Count == 8 && actual["version"] == 1 && actual["frames"] == 8 &&
                        actual["signals"] == 0 && actual["exception"] == 2 && actual["coverage"] == 8 &&
                        actual["recent"] == 8 && actual["immediate"] == 8 && actual["loading"] == 0 &&
                        !json.Contains("fixture-private"),
                        "The extra attachment has exactly the eight negotiated numeric fields.");
                }
                return "{\"ok\":true,\"id\":\"receipt-123\"}";
            }, () => true, () =>
            {
                if (revoke) permitted = false;
                return capture.Freeze();
            }, () => permitted);
        }
        Require(Submit(reviewed, SessionResponse, true, 6) != null &&
            Submit(reviewed, diagnostics, true, 7) != null &&
            Submit(reviewed, current, false, 6) != null &&
            Submit(reviewed, current, true, 6, revoke: true) != null &&
            Submit(reviewed, current, true, 8) != null &&
            Submit(reviewed.ForAutomaticReport(), current, true, 8) != null &&
            Submit(new ErrorPreview(ModDiagnosticsCapture.WarningReportMod, ModDiagnosticsCapture.WarningReportSummary)
                .WithGameplayContext(gameplay), current, true, 7) != null,
            "Only authorized ordinary reports with both capabilities carry gameplay diagnostics.");
    }

    private static void GameplayRetryPreservesBytesAndStopsOnRevocation()
    {
        string diagnostics = SessionResponse.Substring(0, SessionResponse.Length - 1) + ",\"modDiagnosticsVersion\":1}";
        string current = diagnostics.Substring(0, diagnostics.Length - 1) + ",\"gameplayContextVersion\":1}";
        var preview = new ErrorPreview("Unity Log", "Local reviewed error").WithGameplayContext(GameplayFixture())
            .ForAutomaticReport();
        foreach (int failure in new[] { 0, 1, 2 })
        {
            string firstPayload = null;
            int sessions = 0, posts = 0, snapshots = 0;
            bool attached = true;
            var metrics = new ErrorDelivery.RetryMetrics();
            string result = ErrorDelivery.RequestAutomaticReceipt(Id, Session, preview,
                () => true, () =>
                {
                    snapshots++;
                    return new ModDiagnosticsSnapshot { sources = Array.Empty<ModDiagnosticsSource>() };
                }, () => attached, null, CancellationToken.None, metrics, exchange: (path, payload, _, _, _) =>
                {
                    if (path == ErrorDelivery.SessionPath)
                        return new ErrorDelivery.AttemptResponse(200, ++sessions > 1 && failure == 1 ? diagnostics : current);
                    if (++posts == 1)
                    {
                        firstPayload = payload;
                        Require(firstPayload.Contains("\"gameplayContext\""), "The original body is negotiated.");
                        return new ErrorDelivery.AttemptResponse(503);
                    }
                    Require(firstPayload == payload, "Retry bytes must match the originally posted evidence.");
                    return new ErrorDelivery.AttemptResponse(200, "{\"ok\":true,\"id\":\"receipt-123\"}");
                }, elapsedMilliseconds: () => 0, delay: (_, _) =>
                {
                    if (failure == 2) attached = false;
                    return System.Threading.Tasks.Task.CompletedTask;
                }).GetAwaiter().GetResult();
            Require(snapshots == 1 && sessions == (failure == 2 ? 1 : 2) &&
                (failure == 0 ? result == "receipt-123" && posts == 2 && metrics.Recovered == 1
                    : result == null && posts == 1 && metrics.Canceled == 1),
                "A new capability or consent check must never mutate or replay an unauthorized attachment.");
        }
    }

    private static void DroneCargoSchedulingKeepsIndependentDeltas()
    {
        var capture = new ModDiagnosticsCapture();
        var schedule = new ModDroneCargoSchedule();
        capture.RecordDroneCargoDestroyed();
        capture.RecordDroneCargoDestroyed();
        capture.Record("Unity Log", ModDiagnosticLevel.Error, "An ordinary error.");
        Require(!SteamFriendProtocol.Encode(capture.Freeze()).Contains("droneCargoDestroyed") &&
            !SteamFriendProtocol.Encode(capture.ReadIncidents().WarningReport()).Contains("droneCargoDestroyed"),
            "Cargo evidence must not be part of ordinary or other standalone diagnostic payloads.");
        Require(schedule.Reserve(1, capture.DroneCargoDestroyed, true) == 0 &&
            schedule.Reserve(16, capture.DroneCargoDestroyed, false) == 0 &&
            schedule.Reserve(17, capture.DroneCargoDestroyed, true) == 2,
            "Wait for collection and delivery readiness before claiming the cargo loss batch.");
        capture.RecordDroneCargoDestroyed();
        Require(schedule.Reserve(35, capture.DroneCargoDestroyed, true) == 0 &&
            schedule.Reserve(136, capture.DroneCargoDestroyed, true) == 0 &&
            schedule.Reserve(137, capture.DroneCargoDestroyed, true) == 1,
            "Later reports send only the incremental count after cooldown.");
        capture.RecordDroneCargoDestroyed();
        schedule.SuppressOverlap(150, capture.DroneCargoDestroyed);
        capture.RecordDroneCargoDestroyed();
        Require(schedule.Reserve(151, capture.DroneCargoDestroyed, true) == 0 && schedule.Suppressed == 2,
            "A choice to keep overlapping evidence local suppresses both observed and near-term counts.");
        capture.RecordDroneCargoDestroyed();
        Require(schedule.Pending(capture.DroneCargoDestroyed) == 1, "The next loss remains unsent.");
        schedule.ResetCapture(capture.DroneCargoDestroyed);
        var newConsent = new ModDiagnosticsCapture();
        Require(schedule.Suppressed == 3 && schedule.Pending(newConsent.DroneCargoDestroyed) == 0,
            "Opt-out accounts for unsent evidence and a new consent starts from its own count.");
        Require(schedule.Reserve(1000, 1, true) == 0 && schedule.Reserve(1015, 1, true) == 1 &&
            schedule.Reserve(1136, 2, true) == 0 && schedule.Reserve(1151, 2, true) == 1 &&
            schedule.Reserve(2000, 3, true) == 0 && schedule.Attempts == 4 && schedule.Suppressed == 4,
            "The per-run attempt limit and suppression ledger survive consent changes.");

        for (int i = 0; i <= ModDiagnosticsCapture.CounterLimit; i++)
            newConsent.RecordDroneCargoDestroyed();
        Require(newConsent.DroneCargoDestroyed == ModDiagnosticsCapture.CounterLimit &&
            newConsent.DroneCargoDropped == 1 && newConsent.Dropped == 0,
            "Additional events after the wire limit have a separate drop count.");
    }

    private static string DroneCargoSession(bool capability, bool diagnostics = true)
    {
        string fields = diagnostics ? ",\"modDiagnosticsVersion\":1" : "";
        if (capability) fields += ",\"droneCargoVersion\":1";
        return SessionResponse.Substring(0, SessionResponse.Length - 1) + fields + "}";
    }

    private static void DroneCargoDeliveryUsesOnlyNegotiatedStandaloneShape()
    {
        foreach (var (session, allowed, count, expectedLookups, expectedPosts) in new[] {
            (DroneCargoSession(true), true, 2, 1, 1), (DroneCargoSession(false), true, 2, 1, 0),
            (DroneCargoSession(true, false), true, 2, 1, 0), (DroneCargoSession(true), false, 2, 0, 0),
            (DroneCargoSession(true), true, ModDiagnosticsCapture.CounterLimit + 1, 0, 0),
            (DroneCargoSession(true), true, 0, 0, 0)
        })
        {
            int lookups = 0, posts = 0, acknowledged = 0;
            var receipt = ErrorDelivery.RequestDroneCargoReceipt(Id, Session, count, () => allowed,
                () => acknowledged++, CancellationToken.None, new ErrorDelivery.RetryMetrics(),
                exchange: (path, json, csrf, _, _) =>
                {
                    if (path == ErrorDelivery.SessionPath)
                    {
                        lookups++;
                        return new ErrorDelivery.AttemptResponse(200, session);
                    }
                    posts++;
                    Require(path == "/api/game-error" && csrf == Csrf, "Cargo shares the scoped diagnostic route.");
                    using var document = JsonDocument.Parse(json);
                    var data = document.RootElement;
                    Require(data.EnumerateObject().Count() == 7 && data.GetProperty("id").GetString() == Id &&
                        data.GetProperty("session").GetString() == Session && data.GetProperty("consent").GetBoolean() &&
                        data.GetProperty("mod").GetString() == ModDiagnosticsCapture.DroneCargoReportMod &&
                        data.GetProperty("summary").GetString() == ModDiagnosticsCapture.DroneCargoReportSummary,
                        "The standalone envelope uses fixed labels, no gameplay fields, and the original binding.");
                    var attachment = data.GetProperty("modDiagnostics");
                    Require(attachment.EnumerateObject().Count() == 9 &&
                        attachment.GetProperty("sources").GetArrayLength() == 0 &&
                        attachment.GetProperty("version").GetInt32() == 1 &&
                        attachment.GetProperty("droneCargoDestroyed").GetInt32() == count &&
                        new[] { "loaded", "unknown", "dropped", "queueWatchdog", "queueEmpty", "miningTimeout" }
                            .All(field => attachment.GetProperty(field).GetInt32() == 0),
                        "A drone cargo payload contains only its positive count and the v1 defaults.");
                    return new ErrorDelivery.AttemptResponse(200, "{\"ok\":true,\"id\":\"receipt-123\"}");
                }).GetAwaiter().GetResult();
            Require(lookups == expectedLookups && posts == expectedPosts && acknowledged == expectedPosts &&
                receipt == (expectedPosts == 1 ? "receipt-123" : null),
                "A legacy monitor, invalid count or missing consent must never receive a fallback report.");
        }
    }

    private static void DroneCargoRetriesRequireUnchangedScopeAndPayload()
    {
        foreach (int change in new[] { 0, 1, 2, 3 })
        {
            string body = null;
            int lookups = 0, posts = 0, acknowledged = 0;
            bool authorized = true;
            string result = ErrorDelivery.RequestDroneCargoReceipt(Id, Session, 2, () => authorized,
                () => acknowledged++, CancellationToken.None, new ErrorDelivery.RetryMetrics(),
                exchange: (path, json, _, _, _) =>
                {
                    if (path == ErrorDelivery.SessionPath)
                    {
                        string info = DroneCargoSession(++lookups == 1 || change != 1);
                        if (lookups > 1 && change == 3) info = info.Replace(Session, OtherId, StringComparison.Ordinal);
                        return new ErrorDelivery.AttemptResponse(200, info);
                    }
                    if (++posts == 1)
                    {
                        body = json;
                        return new ErrorDelivery.AttemptResponse(503);
                    }
                    Require(body == json, "Cargo retries reuse the entire original payload.");
                    return new ErrorDelivery.AttemptResponse(200, "{\"ok\":true,\"id\":\"receipt-123\"}");
                }, elapsedMilliseconds: () => 0, delay: (_, _) =>
                {
                    if (change == 2) authorized = false;
                    return System.Threading.Tasks.Task.CompletedTask;
                }).GetAwaiter().GetResult();
            bool delivered = change == 0;
            Require(posts == (delivered ? 2 : 1) && lookups == (change == 2 ? 1 : 2) &&
                acknowledged == (delivered ? 1 : 0) && result == (delivered ? "receipt-123" : null),
                "Loss of monitor capability, consent, or game binding prevents another cargo POST.");
        }
    }

    private static void Main(string[] args)
    {
        if (args.Length == 1 && args[0] == "--test-diagnostic-round-trip")
        {
            DiagnosticRoundTrip.Run();
            return;
        }
        if (args.Length == 2 && args[0] == "--gameplay-context-aggregate")
        {
            Environment.ExitCode = GameplayContextChecks.Aggregate(args[1]);
            return;
        }
        if (args.Length == 2 && args[0] == "--scan-count")
        {
            var scan = CapturedBugs.Scan(args[1]);
            Console.WriteLine($"Captured={scan.Entries.Length} Skipped={scan.Skipped} Invalid={scan.Invalid} Truncated={scan.Truncated} Error={scan.Error != null}");
            Environment.ExitCode = scan.Error == null ? 0 : 1;
            return;
        }
        PreviewIsRedacted();
        PrivateMultiplayerDetails();
        ModDiagnosticsCaptureKeepsOnlySafeCounts();
        ModDiagnosticsBoundsReportsAndReusesRepeats();
        ModDiagnosticWarningsSuppressOnlyOverlaps();
        ModDiagnosticsDeliveryNegotiatesAndRespectsOptOut();
        GameplayEvidencePreservesCaptureAndGrouping();
        GameplayDeliveryNegotiatesOnlyOrdinaryReports();
        GameplayRetryPreservesBytesAndStopsOnRevocation();
        GameplayActivityChecks.Run();
        GameplayContextChecks.Run();
        RuntimeModChecks.Run();
        DroneCargoSchedulingKeepsIndependentDeltas();
        DroneCargoDeliveryUsesOnlyNegotiatedStandaloneShape();
        DroneCargoRetriesRequireUnchangedScopeAndPayload();
        ModFailureReportsPreserveFirstCauseAndCountRepeats();
        ModFailureReportsUseNegotiatedNestedWireData();
        AutomaticRetryFreezesItsIncidentAndRechecksTheSession();
        AutomaticRetryStopsOnRevocationAndChangedBinding();
        AutomaticRetriesRejectPermanentOrMalformedRepliesAndRespectBudget();
        QuietConsentRevokedDuringSessionLookup();
        WithDirectory(SubmitHasExactContract);
        WithDirectory(DifferentSessionStaysLocal);
        WithDirectory(AlternateServiceStaysLocal);
        WithDirectory(UncertainReceiptStaysLocal);
        WithDirectory(MissingDesktopStaysLocal);
        WithDirectory(LocalChoiceCreatesDraft);
        WithDirectory(OnlyCapturedReportsListed);
        WithDirectory(ReviewedSelectionIsFrozen);
        WithDirectory(ConfirmedSubsetAndRetry);
        WithDirectory(ChangedDraftsStayLocal);
        WithDirectory(CancellationStopsRemainingSends);
        AssistantReusesVerifiedGameSession();
        AssistantRejectsUnusableSessionAndQuestions();
        AssistantReportsDisabledAndChecksResponseShape();
        int checks = 35;
        if (!OperatingSystem.IsWindows())
        {
            WithDirectory(RedirectedDraftsStayLocal);
            checks++;
        }
        Console.WriteLine($"{checks} Player Sync delivery checks passed.");
    }
}
