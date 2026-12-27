using System;
using PlanetCrafterPlayerSync;

static void Check(bool passed, string description)
{
    if (!passed) throw new InvalidOperationException(description);
    Console.WriteLine("PASS " + description);
}

const string id = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
const string peer = "76561198123456789";
const string connection = "aBC1234";
const long utc = 2_000_000_000;

SteamInvitePolicy.Ticket Ticket() => new() { id = id, peer = peer, connect = connection };
SteamInvitePolicy.Decision Resume(string sender = peer, string target = connection, long expires = utc + 12) =>
    new() { id = id, peer = sender, connect = target, action = "resume", proofExpires = expires };

string marker = "playersync-" + id;
Check(SteamInvitePolicy.PreparedJoinFromArguments(new[] { "Planet Crafter.exe", "+connect", marker }) == id,
    "read one prepared join marker from the Steam command line");
Check(SteamInvitePolicy.PreparedJoinFromArguments(new[] { "Planet Crafter.exe", marker }) == null &&
      SteamInvitePolicy.PreparedJoinFromArguments(new[] { "Planet Crafter.exe", "+connect", connection }) == null,
    "standalone values and native invite codes do not supply a prepared marker");
Check(SteamInvitePolicy.PreparedJoinFromArguments(new[] { "Planet Crafter.exe", "+connect", marker, "+connect", connection }) == null &&
      SteamInvitePolicy.PreparedJoinFromArguments(new[] { "Planet Crafter.exe", "+connect" }) == null &&
      SteamInvitePolicy.PreparedJoinID("playersync-" + id.ToUpperInvariant()) == null,
    "reject ambiguous, incomplete and noncanonical prepared join markers");

var gate = new SteamInvitePolicy();
Check(gate.Hold(Ticket(), 1), "a native invitation starts a hold");
Check(!gate.Hold(Ticket(), 2), "duplicate callback leaves the first hold intact");
Check(!gate.Authorize(Resume("76561198000000000"), 2, utc), "wrong peer cannot release the hold");
Check(!gate.Authorize(Resume(peer, "aBC4321"), 2, utc), "a different world cannot release the hold");
Check(!gate.Authorize(Resume(expires: 0), 2, utc), "a resume without proof cannot release the hold");
Check(!gate.Authorize(Resume(expires: utc), 2, utc), "an expired proof cannot release the hold");
Check(!gate.Authorize(Resume(expires: utc + 31), 2, utc), "an unrestricted proof cannot release the hold");
Check(gate.Authorize(Resume(), 2, utc), "a matching fresh proof permits the native method");
Check(gate.Consume("aBC4321", 3, utc + 1) == null, "a delayed callback for another world is denied");
Check(gate.Consume(connection, 3, utc + 1) == id, "the approved scene-delayed native join consumes the decision");
Check(gate.Consume(connection, 3, utc + 1) == null, "the native join runs at most once");
Check(!gate.Hold(Ticket(), 4) && !gate.Authorize(Resume(), 4, utc + 2),
    "a replay cannot reopen a completed invitation");

var unsolicited = new SteamInvitePolicy();
Check(!unsolicited.Authorize(Resume(), 1, utc), "a resume requires a held native invitation");

var shortProof = new SteamInvitePolicy();
Check(shortProof.Hold(Ticket(), 1) && shortProof.Authorize(Resume(expires: utc + 1), 1, utc),
    "install a short bounded authorization for a held invitation");
Check(shortProof.Consume(connection, 1.1f, utc + 1) == null, "deadline is rechecked immediately before native join");
Check(shortProof.Consume(connection, 2, utc) == null, "a wall-clock rollback cannot extend the local deadline");
Check(shortProof.Expire(2)?.id == id, "authorization timeout emits the ticket cancellation ID");

var expired = new SteamInvitePolicy();
expired.Hold(Ticket(), 1);
Check(!expired.Authorize(Resume(), 1 + SteamInvitePolicy.HoldSeconds, utc),
    "an expired pending invitation cannot be authorized");
Check(expired.Expire(1 + SteamInvitePolicy.HoldSeconds)?.id == id, "the hold timeout produces a cancellation ID");

var canceled = new SteamInvitePolicy();
canceled.Hold(Ticket(), 1);
Check(canceled.End()?.id == id && !canceled.Authorize(Resume(), 2, utc),
    "cancellation emits the pending ID and prevents resuming it");

const float bridgeStartup = 3f;
float startupDeadline = bridgeStartup + SteamInvitePolicy.StartupCommandSeconds;
Check(SteamInvitePolicy.CanReadStartupCommand(bridgeStartup + 60f, startupDeadline, false, false),
    "A slow startup can recover the Steam command after one minute");
Check(SteamInvitePolicy.CanReadStartupCommand(bridgeStartup + 119.75f, startupDeadline, false, false),
    "The startup lookup stays available until the two-minute boundary");
Check(!SteamInvitePolicy.CanReadStartupCommand(bridgeStartup + 120f, startupDeadline, false, false) &&
      !SteamInvitePolicy.CanReadStartupCommand(bridgeStartup + 121f, startupDeadline, false, false),
    "A startup command cannot be recovered at or after the deadline");
Check(!SteamInvitePolicy.CanReadStartupCommand(bridgeStartup + 60f, startupDeadline, true, false) &&
      !SteamInvitePolicy.CanReadStartupCommand(bridgeStartup + 60f, startupDeadline, false, true),
    "A completed or superseded startup command cannot be read again");

var candidate = new SteamInvitePolicy.Candidate();
Check(candidate.Stage(connection, 12, null, 0, 1), "a canonical startup target can wait for local identity");
Check(!candidate.Stage("aBC7654", 32, null, 0, 2), "a second callback cannot displace the startup target");
Check(!candidate.Stage(connection, 12, null, 0, 3), "a duplicate callback cannot prolong the deadline");
Check(!candidate.AcceptAccount(0) && !candidate.AcceptAccount(12) &&
    candidate.AcceptAccount(20) && !candidate.AcceptAccount(22), "bind only to the first verified distinct account");
Check(candidate.Expire(1 + SteamInvitePolicy.CandidateSeconds) && !candidate.Exists, "drop an unverified candidate after its deadline");
Check(!candidate.Stage(connection, 12, 32, 20, 40), "reject a callback from a different decoded host");
Check(!candidate.Stage(connection, 12, 0, 20, 40), "reject a callback without a Steam sender");
Check(candidate.Stage(connection, 12, 12, 20, 40) && candidate.Clear(), "a verified-shape callback can be withdrawn");

var requiresShare = new SteamInvitePolicy();
var shareDecision = Resume();
shareDecision.requireShare = true;
Check(requiresShare.Hold(Ticket(), 1) && requiresShare.Authorize(shareDecision, 2, utc) &&
      requiresShare.AuthorizedRequiresShare, "retain the host sharing requirement until the native call");
Check(requiresShare.Consume(connection, 3, utc + 1) == id && !requiresShare.AuthorizedRequiresShare,
    "clear the completed invitation's sharing requirement");

Check(SteamInvitePolicy.ConnectionShape(connection) && !SteamInvitePolicy.ConnectionShape("aBC+234") &&
    !SteamInvitePolicy.ConnectionShape("!ABC1234") && !SteamInvitePolicy.ConnectionShape("abcdefghijklmn1234"),
    "Steam connection shape bounds the encoded host and four numeric session characters");

const int sentOK = 1, noConnection = 3, connectFailed = 35, otherFailure = 10;
int sends = 0, scopeChecks = 0;
bool CheckScope(bool result)
{
    scopeChecks++;
    return result;
}
int NativeSend(bool reconnect, int first, int second)
{
    Check(reconnect == (sends == 1), "ordinary reliable send precedes any reconnect send");
    sends++;
    return reconnect ? second : first;
}
var attempt = SteamInvitePolicy.SendWithReconnect(
    reconnect => NativeSend(reconnect, sentOK, otherFailure), () => CheckScope(true), noConnection, connectFailed);
Check(attempt.Result == sentOK && attempt.Initial == sentOK && sends == 1 && scopeChecks == 0,
    "an ordinary Steam success sends and acknowledges once");
sends = 0;
attempt = SteamInvitePolicy.SendWithReconnect(
    reconnect => NativeSend(reconnect, otherFailure, sentOK), () => CheckScope(true), noConnection, connectFailed);
Check(attempt.Result == otherFailure && !attempt.Retried && !attempt.RetryDenied && sends == 1 && scopeChecks == 0,
    "an unrelated Steam error cannot reopen a session");
foreach (int broken in new[] { noConnection, connectFailed })
{
    sends = 0;
    scopeChecks = 0;
    attempt = SteamInvitePolicy.SendWithReconnect(
        reconnect => NativeSend(reconnect, broken, sentOK), () => CheckScope(true), noConnection, connectFailed);
    Check(attempt.Initial == broken && attempt.Result == sentOK && attempt.Retried && sends == 2 && scopeChecks == 1,
        $"Steam result {broken} permits one reconnect and retains the initial failure classification");
    sends = 0;
    scopeChecks = 0;
    attempt = SteamInvitePolicy.SendWithReconnect(
        reconnect => NativeSend(reconnect, broken, sentOK), () => CheckScope(false), noConnection, connectFailed);
    Check(attempt.Result == broken && attempt.RetryDenied && !attempt.Retried && sends == 1 && scopeChecks == 1,
        $"Steam result {broken} cannot reopen a session after the ticket or host world changes");
    sends = 0;
    scopeChecks = 0;
    attempt = SteamInvitePolicy.SendWithReconnect(
        reconnect => NativeSend(reconnect, broken, broken), () => CheckScope(true), noConnection, connectFailed);
    Check(attempt.Result == broken && attempt.Retried && sends == 2 && scopeChecks == 1,
        $"A repeated Steam result {broken} leaves the frame unacknowledged");
}

var paced = new SteamInvitePolicy.SendBackoff();
const ulong peerOne = 10, peerTwo = 20;
int nativeCalls = 0;
for (int poll = 0; poll < 8; poll++)
{
    float now = poll * 0.75f;
    if (!paced.Ready(peerOne, now)) continue;
    attempt = SteamInvitePolicy.SendWithReconnect(_ => { nativeCalls++; return connectFailed; },
        () => true, noConnection, connectFailed);
    if (attempt.Result != sentOK) paced.Failed(peerOne, now);
}
Check(nativeCalls == 6 && !paced.Ready(peerOne, 5.9f) && paced.Ready(peerTwo, 5.9f),
    "repeated Steam failures back off across polls without blocking another player");
Check(paced.Ready(peerOne, 6.5f), "Steam sends can resume at the bounded retry deadline");
paced.Clear(peerOne);
Check(paced.Ready(peerOne, 4.6f), "successful delivery or channel retirement clears the peer delay");
paced.Failed(peerOne, 10f);
paced.Failed(peerTwo, 10f);
paced.Clear();
Check(paced.Ready(peerOne, 10f) && paced.Ready(peerTwo, 10f), "disarming clears all native send delays");

var activeSend = new SteamInvitePolicy();
var sendTicket = Ticket();
Check(activeSend.Hold(sendTicket, 1f) && activeSend.IsHeld(sendTicket, 2f) &&
    !activeSend.IsHeld(Ticket(), 2f) && !activeSend.IsHeld(sendTicket, 1f + SteamInvitePolicy.HoldSeconds),
    "the reconnect scope requires the original held ticket before its deadline");
activeSend.End();
Check(!activeSend.IsHeld(sendTicket, 2f), "a retired invitation loses reconnect authority");
SteamInviteSettingsChecks.Run();
