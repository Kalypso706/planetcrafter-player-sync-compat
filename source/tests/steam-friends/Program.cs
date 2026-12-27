using System;
using System.Net;
using System.Threading;
using Newtonsoft.Json.Linq;
using PlanetCrafterPlayerSync;
using static PlanetCrafterPlayerSync.SteamFriendProtocol;
using Play = PlanetCrafterPlayerSync.SteamPlayProtocol;

int checks = 0;

void Expect(bool condition, string name)
{
    if (!condition) throw new InvalidOperationException(name);
    checks++;
}

const string nativeVersionOrSession = "MENU_Network_Error_version_mismatch";
Expect(SteamInviteContext.HostRefusals.IsNativeRefusal(true, false, nativeVersionOrSession),
    "Recognize the game's version or session refusal");
Expect(!SteamInviteContext.HostRefusals.IsNativeRefusal(false, false, nativeVersionOrSession),
    "Exclude approval callbacks skipped by another hook");
Expect(!SteamInviteContext.HostRefusals.IsNativeRefusal(true, true, nativeVersionOrSession),
    "Exclude unfinished approvals");
Expect(!SteamInviteContext.HostRefusals.IsNativeRefusal(true, false, SessionPolicy.ReasonPrefix + "0;no-handshake,,,"),
    "Keep the native check separate from a Player Sync refusal");
foreach (string reason in new[] { "no-handshake", "inventory", "invalid", "hash", "settings", "missing" })
{
    var refusal = new SessionDecision { Issues = new[] { new SessionIssue { Kind = reason } } };
    string expected = reason == "hash" || reason == "settings" || reason == "missing" ? "mismatch" : reason;
    Expect(SteamInviteContext.HostRefusals.Classify(refusal) == expected, "Classify " + reason);
}

var hostRefusals = new SteamInviteContext.HostRefusals();
hostRefusals.Record("native");
Expect(hostRefusals.Snapshot("other").refusals == 0, "Ignore refusals outside a hosted session");
hostRefusals.SetSession(13451);
hostRefusals.Record("native");
hostRefusals.SetSession(13451);
Expect(hostRefusals.Snapshot("hosting").refusal == "native", "Keep a refusal for the current host world");
hostRefusals.Record("no-handshake");
var context = hostRefusals.Snapshot("hosting");
Expect(context.refusals == 2 && context.refusal == "no-handshake", "Report cumulative refusals and the latest category");
Expect(hostRefusals.Snapshot("unknown").refusals == 0 && hostRefusals.Snapshot("other").refusal == "",
    "Hide refusals until a live host world can be confirmed");
hostRefusals.Admitted();
Expect(hostRefusals.Snapshot("hosting").refusal == "" && hostRefusals.Snapshot("hosting").refusals == 2,
    "Clear the latest refusal after a successful admission");
hostRefusals.SetSession(14590);
Expect(hostRefusals.Snapshot("hosting").refusals == 0, "Clear refusals when the native session changes");
hostRefusals.Record("inventory");
hostRefusals.SetSession(null);
hostRefusals.SetSession(14590);
Expect(hostRefusals.Snapshot("hosting").refusals == 0, "Clear refusals when the host stops");

var inviteRequest = new SteamInviteContext.Request { session = "local", self = "1" };
var inviteDesktop = new SteamFriendPolling.DesktopInfo();
string EncodeInvite(SteamInviteContext.HostContext current) =>
    SteamInviteContext.EncodePoll(inviteRequest, current, inviteDesktop);
var worldEpoch = new SteamInviteContext.WorldEpoch();
var network = new object();
var epoch = worldEpoch.Observe(network, 1111);
Expect(Guid.TryParseExact(epoch, "N", out _) && worldEpoch.Observe(network, 1111) == epoch,
    "Preserve the opaque epoch through polls of the same world");
var nextEpoch = worldEpoch.Observe(network, 2222);
Expect(nextEpoch != epoch && worldEpoch.Observe(new object(), 2222) != nextEpoch,
    "Refresh epoch on session or network manager change");
worldEpoch.Reset();
Expect(worldEpoch.Observe(network, 1111) != epoch && worldEpoch.Observe(null, null) == null,
    "Refresh epoch after leaving a world even if its session ID repeats");
context.phase = "hosting";
context.epoch = epoch;
context.enforce = true;
context.share = false;
const string testInviteCode = "Ab0029";
const string testInviteHash = "4b3681dcd96944b5003a6c6466bf5491255d7768332bba6ff1727ddc707a354d";
Expect(SteamInviteContext.TargetDigest(testInviteCode) == testInviteHash &&
       SteamInviteContext.TargetDigest("ab0029") != testInviteHash &&
       SteamInviteContext.TargetDigest("bad") == null,
    "Hash the exact validated invite code with SHA-256");
context.target = testInviteHash;
var pollBody = JObject.Parse(EncodeInvite(context));
var v2 = (JObject)pollBody["context"];
Expect((int)pollBody["protocol"] == 5 && (string)v2["world"] == "hosting" &&
       (string)v2["refusal"] == "no-handshake" && (int)v2["refusals"] == 2,
    "Publish the current protocol and bounded host snapshot");
Expect(!pollBody.ContainsKey("restartCapable") && !pollBody.ContainsKey("restartConfirm") &&
       !pollBody.ContainsKey("restartQuit"), "Invitation polls omit the retired restart fields");
Expect(v2 is { Count: 8 } && (string)v2["phase"] == "hosting" && (string)v2["epoch"] == epoch &&
       (string)v2["target"] == testInviteHash && (bool)v2["enforce"] && !(bool)v2["share"] &&
       !v2.ToString().Contains(testInviteCode),
    "Publish the phase, opaque epoch and digest without the native invite code");
string preparedJoin = new string('b', 32);
var preparedDesktop = new SteamFriendPolling.DesktopInfo { invitePreparedJoin = true };
var preparedRequest = new SteamInviteContext.Request { preparedJoin = preparedJoin };
context.connect = testInviteCode;
var privatePoll = JObject.Parse(SteamInviteContext.EncodePoll(preparedRequest, context, preparedDesktop));
Expect((string)privatePoll["preparedJoin"] == preparedJoin &&
       (string)privatePoll["context"]["connect"] == testInviteCode,
    "The loopback prepared-join extension carries the marker and live host code");
var legacyPoll = JObject.Parse(SteamInviteContext.EncodePoll(preparedRequest, context, inviteDesktop));
Expect(!legacyPoll.ContainsKey("preparedJoin") && legacyPoll["context"]["connect"] == null,
    "Omit the prepared-join fields when the desktop does not advertise support");
context.phase = "menu";
context.epoch = null;
context.target = null;
context.connect = testInviteCode;
privatePoll = JObject.Parse(SteamInviteContext.EncodePoll(preparedRequest, context, preparedDesktop));
Expect(privatePoll["context"]["connect"] == null, "Omit the live code outside the hosting phase");
v2 = (JObject)JObject.Parse(EncodeInvite(context))["context"];
Expect(!v2.ContainsKey("epoch"), "The menu has no active world epoch");
var unknownContext = (JObject)JObject.Parse(EncodeInvite(null))["context"];
Expect((string)unknownContext["phase"] == "unknown", "Always publish a world phase");
string settingsNonce = new string('c', 32);
var legacyRequest = new SteamInviteContext.Request
{
    session = "local", self = "1",
    settingsCapable = true,
    settings = new SteamInviteSettingsProof { nonce = settingsNonce, status = "released" }
};
var legacyBody = JObject.Parse(SteamInviteContext.EncodePoll(legacyRequest, context,
    new SteamFriendPolling.DesktopInfo()));
Expect(!legacyBody.ContainsKey("settingsSupported") && !legacyBody.ContainsKey("settingsCapable") &&
       !legacyBody.ContainsKey("settings") && !legacyRequest.settingsSupported &&
       !legacyRequest.settingsCapable && (int)legacyBody["protocol"] == 5,
    "Keep the existing poll format when the desktop has not advertised session settings");
var settingsDesktop = new SteamFriendPolling.DesktopInfo { inviteSessionSettings = true };
var loadingRequest = new SteamInviteContext.Request
{
    session = "local", self = "1", loaded = new[] { testInviteHash }
};
var loadingBody = JObject.Parse(SteamInviteContext.EncodePoll(loadingRequest,
    new SteamInviteContext.HostContext { world = "other", phase = "loading" }, settingsDesktop));
Expect((bool)loadingBody["settingsSupported"] && !loadingBody.ContainsKey("settingsCapable") &&
       !loadingBody.ContainsKey("settings") && (string)loadingBody["context"]["phase"] == "loading",
    "Advertise settings support while startup inventory still lacks settings proof");
var settingsRequest = new SteamInviteContext.Request
{
    session = "local", self = "1", settingsCapable = true,
    settings = new SteamInviteSettingsProof { nonce = settingsNonce, status = "active", effective = testInviteHash }
};
var settingsBody = JObject.Parse(SteamInviteContext.EncodePoll(settingsRequest, context, settingsDesktop));
Expect((bool)settingsBody["settingsSupported"] && (bool)settingsBody["settingsCapable"] &&
       (string)settingsBody["settings"]["status"] == "active" &&
       (string)settingsBody["settings"]["effective"] == testInviteHash,
    "Send the verified settings proof when the desktop advertises session settings");
Expect(SteamInviteContext.CanResume(true, false, false), "Resume from an idle menu");
Expect(!SteamInviteContext.CanResume(false, false, false), "Keep any active scene untouched");
Expect(!SteamInviteContext.CanResume(true, true, false), "Wait until the menu is ready");
Expect(!SteamInviteContext.CanResume(true, false, true), "Wait for an active network manager to shut down");

var admission = new SteamInviteContext.Admission();
string approvalId = new string('a', 32);
var connectedContext = new SteamInviteContext.HostContext
{
    world = "other", phase = "connected", epoch = epoch, admitted = approvalId
};
v2 = (JObject)JObject.Parse(EncodeInvite(connectedContext))["context"];
Expect((string)v2["admitted"] == approvalId && !v2.ContainsKey("target"),
    "Report the admitted invitation with no connection target");
admission.Expect(approvalId, testInviteCode, 10);
admission.ObserveMenu(11);
Expect(admission.Confirm(network, testInviteCode, 12) == null, "Invitation acceptance alone does not prove admission");
Expect(new SteamInviteContext.Admission().Begin(network, testInviteCode, 13) == null,
    "A manual join with the same connection code remains independent");
Expect(admission.Begin(network, testInviteCode, 13) == approvalId, "This client start carries the consumed Steam invitation");
Expect(admission.Confirm(network, "Ab0030", 14) == null, "Refuse proof for a different native session");
Expect(admission.Confirm(new object(), testInviteCode, 14) == null, "Refuse proof for a different network client");
Expect(admission.Confirm(network, testInviteCode, 15) == approvalId, "Confirm the exact approved invitation");
admission.ObserveMenu(16);
Expect(admission.Confirm(network, testInviteCode, 17) == null, "Clear admission when exiting a world");
admission.Expect(approvalId, testInviteCode, 20);
Expect(admission.Begin(network, "Ab9999", 21) == null && admission.Begin(network, testInviteCode, 22) == null,
    "An independent client start retires the previous Steam invitation");
Expect(admission.Confirm(network, testInviteCode, 23) == null, "A different join cannot reuse consumed authorization");
admission.Expect(approvalId, testInviteCode, 30);
admission.Begin(network, testInviteCode, 31);
Expect(admission.Confirm(network, testInviteCode, 150) == null, "Unconfirmed admission expires");
admission.Expect(approvalId, testInviteCode, 200);
admission.Begin(network, testInviteCode, 201);
admission.Confirm(network, testInviteCode, 202);
admission.Clear(approvalId);
Expect(admission.Confirm(network, testInviteCode, 203) == null, "Cancel clears matching admission proof");

foreach (var (intro, loading, listening, host, server, client, connected, player, online, steam, expected) in
    new (bool, bool, bool, bool, bool, bool, bool, bool, bool?, bool, string)[]
    {
        (true, false, false, false, false, false, false, false, null, true, "menu"),
        (true, true, false, false, false, false, false, false, null, true, "loading"),
        (false, false, true, true, true, true, true, true, false, false, "solo"),
        (false, false, true, true, true, true, true, true, true, true, "hosting"),
        (false, false, true, true, true, true, true, true, true, false, "unknown"),
        (false, true, true, true, true, true, true, true, true, true, "loading"),
        (false, false, true, false, false, true, false, false, true, true, "joining"),
        (false, false, true, false, false, true, true, false, true, true, "joining"),
        (false, false, true, false, false, true, true, true, true, true, "connected"),
        (false, false, false, false, false, true, true, true, true, true, "joining")
    })
    Expect(SteamInviteContext.WorldPhase(intro, loading, listening, host, server, client, connected,
        player, online, steam) == expected, "World phase " + expected);

Expect(TrySteamId("76561197960265729", out ulong parsed) && SteamId(parsed) == "76561197960265729",
    "Steam ID round trip");
foreach (var bad in new[] { null, "", "0", "00042", " 42", "+42", "-42", "42 ", "18446744073709551616" })
    Expect(!TrySteamId(bad, out _), "Reject malformed Steam ID");

var limit = new byte[MaxWire];
limit[1] = 124;
Expect(TryBytes(Convert.ToBase64String(limit), out var decoded) && decoded.AsSpan().SequenceEqual(limit),
    "Allow maximum wire bytes");
Expect(!TryBytes(Convert.ToBase64String(new byte[MaxWire + 1]), out _), "Reject oversized payload");
foreach (var bad in new[] { null, "", ":", "====", "    " })
    Expect(!TryBytes(bad, out _), "Reject malformed or empty payload");

Expect(DisplayName(" A\n\u202EB\u2028C ") == "ABC", "Strip controls from Steam friend name");
Expect(DisplayName("\ud83d\ude80") == "\ud83d\ude80", "Preserve a valid surrogate pair");
Expect(DisplayName(new string('x', 63) + "\ud83d\ude80").Length == 63,
    "Keep complete Unicode when clipping names");
Expect(DisplayName("\ud83d") == "Steam friend", "Discard broken surrogate");
Expect(DisplayName(new string('x', 200)).Length == 64, "Clip long friend names");
Expect(DisplayName("\t ") == "Steam friend", "Supply an empty-name fallback");

var poll = new Request {
    self = "1", session = "local", enabled = true,
    friends = new[] { new Friend { id = "2", name = "A \"B\" 🚀", playing = true } },
    rx = new[] { new Frame { peer = "2", data = "e30=" } }, ack = new[] { "ack" },
    decision = new Decision { invite = "choice", action = "accept", live = true }
};
var copy = Decode<Request>(Encode(poll));
Expect(copy.friends.Length == 1 && copy.friends[0].name == poll.friends[0].name && copy.friends[0].playing, "Keep the Steam roster");
Expect(copy.rx[0].data == "e30=" && copy.ack[0] == "ack", "Keep frames and acknowledgements");
Expect(copy.decision.live && !copy.decision.relay, "Preserve independent permissions");
var reply = Decode<Reply>("{\"ok\":true,\"prompt\":{\"name\":\"friend\",\"active\":true},\"tx\":[{\"peer\":\"2\",\"data\":\"e30=\"}]}");
Expect(reply.ok && reply.prompt.active && reply.tx[0].peer == "2", "Keep nested desktop responses");
Expect(Play.PlayChannel != Channel, "Play and support use distinct Steam channels");
var bootstrap = JObject.Parse(Encode(new Play.Request { session = "test" }));
Expect(bootstrap.Count == 2 && (int)bootstrap["protocol"] == 5 && (string)bootstrap["session"] == "test",
    "Bootstrap sends only the current protocol and session ID");
var play = new Play.Request {
    session = "test", self = "1", friends = poll.friends, rx = poll.rx, ack = poll.ack
};
string playWire = Encode(play);
var playCopy = Decode<Play.Request>(playWire);
Expect(!playCopy.IsBootstrap && playCopy.friends.Length == 1 && playCopy.friends[0].playing &&
    playCopy.rx.Length == 1 && playCopy.ack.Length == 1, "Keep a gameplay poll round trip");
Expect(!playWire.Contains("\"enabled\"") && !playWire.Contains("\"decision\"") &&
    !playWire.Contains("\"live\"") && !playWire.Contains("\"relay\""), "Exclude support fields");
Expect(!Decode<Play.Reply>("{\"ok\":true}").armed, "Default to disarmed when no lease is supplied");
Expect(Decode<Play.Reply>("{\"ok\":true,\"armed\":true,\"tx\":[]}").armed, "Read the desktop lease");
Expect(Play.AllowedPeer(1, 2, true, true), "Allow a playing Steam friend");
Expect(!Play.AllowedPeer(1, 1, true, true) && !Play.AllowedPeer(1, 0, true, true) &&
    !Play.AllowedPeer(0, 2, true, true), "Reject invalid or local identities");
Expect(!Play.AllowedPeer(1, 2, false, true), "Reject a playing non-friend");
Expect(!Play.AllowedPeer(1, 2, true, false), "Reject a friend outside Planet Crafter");
Expect(Play.CompleteRoster(0, 0, 0) && Play.CompleteRoster(2048, 2048, MaxRoster), "Accept complete bounded rosters");
Expect(!Play.CompleteRoster(8, 7, 1), "Withhold a partial roster");
Expect(!Play.CompleteRoster(2049, 2048, 1), "Withhold a truncated scan");
Expect(!Play.CompleteRoster(512, 512, MaxRoster + 1), "Withhold an over-capacity playing roster");

const string csrf = "0123456789abcdef0123456789abcdef";
string fullInfo = "{\"product\":\"planetcrafter-player-sync\",\"csrf\":\"" + csrf + "\"," +
    "\"protocol\":5,\"version\":\"" + SessionPolicy.CurrentVersion + "\",\"fullAuto\":true,\"edition\":\"player-sync-session\"}";
Expect(SteamFriendPolling.ReadDesktopInfo(fullInfo).csrf == csrf, "Current desktop marker accepted");
var legacyDesktop = SteamFriendPolling.ReadDesktopInfo(fullInfo);
var equippedDesktop = SteamFriendPolling.ReadDesktopInfo(fullInfo[..^1] +
    ",\"inviteRestartConfirmation\":true,\"inviteSessionSettings\":true}");
Expect(!legacyDesktop.inviteSessionSettings && equippedDesktop.inviteSessionSettings,
    "Negotiate session settings even when the desktop advertises a retired capability");
foreach (string mismatch in new[]
{
    fullInfo.Replace("\"protocol\":5,", ""),
    fullInfo.Replace("\"protocol\":5", "\"protocol\":4"),
    fullInfo.Replace(SessionPolicy.CurrentVersion, "0.7.4"),
    fullInfo.Replace(SessionPolicy.CurrentVersion, "1.1.1"),
    fullInfo.Replace(SessionPolicy.CurrentVersion, "1.2.0"),
    fullInfo.Replace("\"fullAuto\":true", "\"fullAuto\":false"),
    fullInfo.Replace("player-sync-session", "player-sync-lean-session")
})
{
    bool blocked = false;
    try { SteamFriendPolling.ReadDesktopInfo(mismatch); }
    catch (SteamFriendPolling.DesktopUpgradeRequired) { blocked = true; }
    Expect(blocked, "Reject absent or incompatible desktop release details");
}
var bootRequest = JObject.Parse(Encode(new Play.Request { session = "local" }));
var liveRequest = JObject.Parse(Encode(new Play.Request { session = "local", self = "1" }));
Expect((int)bootRequest["protocol"] == 5 && (int)liveRequest["protocol"] == 5,
    "Use the current Play protocol for bootstrap and recurring polls");
int exchanges = 0;
var unsupported = SteamFriendPolling.Poll(poll, CancellationToken.None, (path, body, token, _) =>
{
    exchanges++;
    Expect(path == "/api/desktop-info" && body == null && token == null, "Capability probe carries no roster or permissions");
    return fullInfo;
});
Expect(exchanges == 1 && unsupported.Outcome == SteamFriendPollOutcome.Unsupported && !unsupported.MayHavePosted &&
    unsupported.Reply == null, "Current desktop never receives optional Friends payload");

var schedule = new SteamFriendPollSchedule();
Expect(schedule.Record(unsupported.Outcome) == SteamFriendPollTransition.Unsupported &&
    schedule.LastKnownUnsupported && schedule.RetrySeconds == 30f, "First private response switches to a slow probe");
Expect(schedule.Record(unsupported.Outcome) == SteamFriendPollTransition.None &&
    schedule.RetrySeconds == 30f, "Repeated private response does not log another transition");
schedule.Record(SteamFriendPollOutcome.Connection);
Expect(schedule.RetrySeconds == 30f, "A failed capability re-probe keeps the private cadence");

var delivered = new SteamFriendPollResult(SteamFriendPollOutcome.Delivered, true,
    Decode<Reply>("{\"ok\":true,\"tx\":[]}"));
Expect(schedule.Record(delivered.Outcome) == SteamFriendPollTransition.Recovered &&
    schedule.RetrySeconds == 0.75f && schedule.ConsecutiveFailures == 0 && !schedule.LastKnownUnsupported,
    "A synthetic successful delivery resets the retry cadence");

var legacy = SteamFriendPolling.Poll(poll, CancellationToken.None, (path, _, _, _) =>
{
    Expect(path == "/api/desktop-info", "An older desktop never receives a Friends payload");
    return fullInfo.Replace(SessionPolicy.CurrentVersion, "0.7.4");
});
Expect(legacy.Outcome == SteamFriendPollOutcome.Unsupported && !legacy.MayHavePosted,
    "Older desktop releases cannot acknowledge delivery");

var invalid = SteamFriendPolling.Poll(poll, CancellationToken.None, (path, _, _, _) =>
{
    Expect(path == "/api/desktop-info", "An invalid capability response cannot send a roster");
    return fullInfo.Replace(csrf, "invalid");
});
Expect(invalid.Outcome == SteamFriendPollOutcome.InvalidResponse && !invalid.MayHavePosted, "Classify a malformed desktop marker");
var timeout = SteamFriendPolling.Poll(poll, CancellationToken.None, (path, _, _, _) =>
    throw new WebException("test timeout", WebExceptionStatus.RequestCanceled));
Expect(timeout.Outcome == SteamFriendPollOutcome.Timeout && !timeout.MayHavePosted, "Classify a timed out desktop probe");
var cancelled = SteamFriendPolling.Poll(poll, new CancellationToken(true),
    (_, _, _, _) => throw new InvalidOperationException("A cancelled poll must not perform I/O."));
Expect(cancelled.Outcome == SteamFriendPollOutcome.Cancelled && !cancelled.MayHavePosted, "Cancellation exits before the desktop probe");

Expect(schedule.Record(timeout.Outcome) == SteamFriendPollTransition.None && schedule.RetrySeconds == 1.5f,
    "First connection failure schedules a short retry");
Expect(schedule.Record(timeout.Outcome) == SteamFriendPollTransition.None && schedule.RetrySeconds == 3f,
    "Second connection failure increases delay");
Expect(schedule.Record(timeout.Outcome) == SteamFriendPollTransition.Warn && schedule.RetrySeconds == 6f,
    "Sustained failures warn once");
for (int i = 0; i < 10; i++)
    Expect(schedule.Record(timeout.Outcome) == SteamFriendPollTransition.None && schedule.RetrySeconds <= 30f,
        "Unavailability neither repeats the warning nor exceeds the retry cap");
Expect(schedule.RetrySeconds == 30f, "Long outage reaches the retry cap");
Expect(schedule.Record(delivered.Outcome) == SteamFriendPollTransition.Recovered && schedule.ConsecutiveFailures == 0,
    "Successful delivery clears the outage");
Expect(schedule.Record(delivered.Outcome) == SteamFriendPollTransition.None, "Recovery is logged once");
Console.WriteLine($"Passed {checks} Steam Friends protocol checks.");
