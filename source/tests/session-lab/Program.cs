using System;
using System.Linq;
using System.Text;
using System.Text.Json;
using PlanetCrafterPlayerSync;
using Protocol = PlanetCrafterPlayerSync.SessionRuntimePolicy;

if (args.Length != 1)
{
    Console.Error.WriteLine("Usage: SessionLab <match|wrong-build|settings|missing|no-handshake|extra-ui|malformed|timeout|replay|recovery>");
    return 2;
}

string scenario = args[0];
const string gameplayId = "test.gameplay";
const string uiId = "test.personal-ui";
byte[] empty = Array.Empty<byte>();
byte[] nativeJoin = Encoding.ASCII.GetBytes("2.206|0");
var host = new Protocol.HostExchange();
var guest = new Protocol.GuestExchange();
var hostPolicy = Manifest();

try
{
    switch (scenario)
    {
        case "match":
            Join(Manifest());
            CompleteExchange(Begin(1, Manifest()));
            break;
        case "wrong-build":
            Join(Manifest(gameplayHash: '3'), "hash");
            break;
        case "settings":
            Join(Manifest(settingsHash: '4'), "settings");
            break;
        case "missing":
            Join(Manifest(includeGameplay: false), "missing");
            break;
        case "no-handshake":
            Join(null, "no-handshake");
            break;
        case "extra-ui":
            Join(Manifest(includeUi: true), expectExtra: true);
            CompleteExchange(Begin(1, Manifest(includeUi: true)), expectExtra: true);
            break;
        case "malformed":
            Join(Manifest(), "invalid", truncate: true);
            TestTruncatedPacket();
            break;
        case "timeout":
            Join(Manifest());
            TestTimeout();
            break;
        case "replay":
            Join(Manifest());
            TestReplay();
            break;
        case "recovery":
            Join(Manifest());
            CompleteExchange(Begin(1, Manifest()));
            CompleteExchange(Begin(host.NextProbe, Manifest(settingsHash: '4')), "settings");
            CompleteExchange(Begin(host.NextProbe, Manifest()));
            break;
        default:
            Console.Error.WriteLine("Unknown session lab scenario.");
            return 2;
    }
    Report("host", "guest", "complete", "ok", 0, "All scenario checks passed.");
    return 0;
}
catch (InvalidOperationException error)
{
    Report("host", "guest", "assertion", "error", 0, error.Message);
    return 1;
}

void Report(string from, string to, string name, string outcome, int bytes, string detail) =>
    Console.WriteLine("LAB " + JsonSerializer.Serialize(new { scenario, from, to, @event = name, outcome, bytes, detail }));

static void Require(bool condition, string message)
{
    if (!condition)
        throw new InvalidOperationException(message);
}

SessionManifest Manifest(bool includeGameplay = true, char gameplayHash = '1', char settingsHash = '2', bool includeUi = false)
{
    var bridge = new SessionEntry
    {
        Id = SessionPolicy.PluginId, Version = SessionPolicy.CurrentVersion, Hash = new string('0', 64), Rule = SessionRule.Exact
    };
    var gameplay = new SessionEntry
    {
        Id = gameplayId, Version = "1.0.0", Hash = new string(gameplayHash, 64),
        Settings = new string(settingsHash, 64), Rule = SessionRule.Exact
    };
    SessionEntry[] entries = includeGameplay ? new[] { bridge, gameplay } : new[] { bridge };
    if (includeUi)
    {
        entries = entries.Append(new SessionEntry
        {
            Id = uiId, Version = "1.0.0", Hash = new string('5', 64), Rule = SessionRule.Optional
        }).ToArray();
    }
    return new SessionManifest { Ready = true, Enforce = true, AllowExtras = true, Entries = entries };
}

void CheckDecision(SessionDecision decision, string expectedIssue, bool expectExtra)
{
    Require(decision.Approved == (expectedIssue == null), "The host approval differed from the expected policy.");
    if (expectedIssue != null)
    {
        Require(decision.Issues.Length == 1 && decision.Issues[0].Kind == expectedIssue,
            "The host did not report the expected compatibility issue.");
        if (expectedIssue is "hash" or "settings" or "missing")
            Require(decision.Issues[0].Id == gameplayId, "The host flagged the wrong mod.");
    }
    else
    {
        Require(decision.Issues.Length == 0, "An approved manifest reported policy issues.");
    }
    Require(decision.Extras.Length == (expectExtra ? 1 : 0), "The host did not report the expected number of unlisted mods.");
    if (expectExtra)
        Require(decision.Extras[0].Kind == "unlisted" && decision.Extras[0].Id == uiId,
            "The host did not retain the unlisted guest mod for review.");
}

static void CheckReason(SessionDecision decision, string reason)
{
    SessionDecision parsed = SessionPolicy.ParseReason(reason);
    Require(parsed != null && !parsed.Truncated && parsed.Issues.Length == decision.Issues.Length,
        "The guest could not read the host's complete rejection reason.");
    for (int i = 0; i < decision.Issues.Length; i++)
    {
        SessionIssue sent = decision.Issues[i];
        SessionIssue received = parsed.Issues[i];
        Require(received.Id == sent.Id && received.Kind == sent.Kind &&
            received.Expected == sent.Expected && received.Actual == sent.Actual,
            "The guest's rejection reason differed from what the host sent.");
    }
}

void Join(SessionManifest guestPolicy, string expectedIssue = null, bool expectExtra = false, bool truncate = false)
{
    byte[] payload = guestPolicy == null ? nativeJoin.ToArray() : SessionPolicy.Build(nativeJoin, guestPolicy);
    if (truncate)
        payload = payload[..^1];
    Require(SessionPolicy.ValidNative(payload), "The join payload lost its native field format.");
    var decision = SessionPolicy.Check(payload, hostPolicy);
    CheckDecision(decision, expectedIssue, expectExtra);
    Report("guest", "host", "join-manifest", decision.Approved ? "ok" : "blocked", payload.Length,
        decision.Approved ? "Host accepted the guest mod inventory." : "Host rejected join with reason " + expectedIssue + ".");
    if (decision.Approved)
    {
        Report("host", "guest", "join-decision", "ok", 0, "Host approved join.");
        return;
    }
    byte[] response = Encoding.ASCII.GetBytes(SessionPolicy.FormatReason(decision));
    CheckReason(decision, Encoding.ASCII.GetString(response));
    Report("host", "guest", "join-decision", "blocked", response.Length, "Guest read reason " + expectedIssue + ".");
}

static bool TryDecode(byte[] packet, out Protocol.Message type, out Protocol.Challenge challenge) =>
    Protocol.ReadHeader(packet.Take(Protocol.MinBytes).ToArray(), packet.Length - Protocol.MinBytes,
        out type, out challenge);

static Protocol.Challenge Decode(byte[] packet, Protocol.Message expected)
{
    Require(TryDecode(packet, out var type, out var challenge) && type == expected,
        "An encoded packet did not decode as " + expected + ".");
    return challenge;
}

(byte[] Probe, byte[] Proof, double Time) Begin(double now, SessionManifest guestPolicy)
{
    byte[] probe = Protocol.Encode(Protocol.Message.Probe, host.Begin(now), empty);
    var challenge = Decode(probe, Protocol.Message.Probe);
    Require(guest.AcceptProbe(challenge, now), "Guest rejected the current host probe.");
    Report("host", "guest", "runtime-probe", "ok", probe.Length, "Guest accepted the current compatibility check.");
    byte[] proof = Protocol.Encode(Protocol.Message.Proof, challenge, SessionPolicy.Build(Protocol.NativeHeader, guestPolicy));
    return (probe, proof, now);
}

byte[] CompleteExchange((byte[] Probe, byte[] Proof, double Time) exchange,
    string expectedIssue = null, bool expectExtra = false)
{
    var challenge = Decode(exchange.Proof, Protocol.Message.Proof);
    double now = exchange.Time + 1;
    Require(host.AcceptProof(challenge, now), "The host rejected the proof for the current probe.");
    var decision = SessionPolicy.Check(exchange.Proof[Protocol.MinBytes..], hostPolicy);
    CheckDecision(decision, expectedIssue, expectExtra);
    Report("guest", "host", "runtime-proof", decision.Approved ? "ok" : "blocked", exchange.Proof.Length,
        decision.Approved ? "Host verified the guest snapshot." : "Host detected " + expectedIssue + " drift.");
    byte[] reason = decision.Approved ? empty : Encoding.ASCII.GetBytes(SessionPolicy.FormatReason(decision));
    byte[] result = Protocol.Encode(Protocol.Message.Result, challenge, reason);
    var resultChallenge = Decode(result, Protocol.Message.Result);
    if (!decision.Approved)
        CheckReason(decision, Encoding.ASCII.GetString(result, Protocol.MinBytes, result.Length - Protocol.MinBytes));
    Require(guest.AcceptResult(resultChallenge, now), "The guest rejected the result for the current probe.");
    Report("host", "guest", "runtime-result", decision.Approved ? "ok" : "blocked", result.Length,
        decision.Approved ? "Guest received a matching result." : "Guest received reason " + expectedIssue + ".");
    return result;
}

void TestTruncatedPacket()
{
    byte[] probe = Protocol.Encode(Protocol.Message.Probe, host.Begin(1), empty)[..^1];
    Require(!TryDecode(probe, out _, out _), "The guest decoded a truncated runtime header.");
    Report("host", "guest", "truncated-packet", "blocked", probe.Length, "Guest discarded an incomplete runtime header.");
}

void TestTimeout()
{
    var exchange = Begin(1, Manifest());
    double deadline = exchange.Time + Protocol.TimeoutSeconds;
    var proof = Decode(exchange.Proof, Protocol.Message.Proof);
    Require(!host.AcceptProof(proof, deadline) && host.Expire(deadline) && !host.Expire(deadline + 1),
        "The host did not expire the outstanding probe exactly once.");
    Report("guest", "host", "runtime-timeout", "blocked", exchange.Proof.Length, "Host discarded proof arriving at the deadline.");
    CompleteExchange(Begin(host.NextProbe, Manifest()));
}

void TestReplay()
{
    var first = Begin(1, Manifest());
    byte[] result = CompleteExchange(first);
    var next = Begin(host.NextProbe, Manifest());
    double now = next.Time + 1;
    Require(!guest.AcceptProbe(Decode(first.Probe, Protocol.Message.Probe), now), "Guest accepted an earlier probe.");
    Report("host", "guest", "duplicate-probe", "blocked", first.Probe.Length, "Guest rejected an earlier probe.");
    Require(!host.AcceptProof(Decode(first.Proof, Protocol.Message.Proof), now), "Host accepted proof for an earlier probe.");
    Report("guest", "host", "duplicate-proof", "blocked", first.Proof.Length, "Host rejected proof for an earlier probe.");
    Require(!guest.AcceptResult(Decode(result, Protocol.Message.Result), now), "Guest accepted a result from an earlier probe.");
    Report("host", "guest", "duplicate-result", "blocked", result.Length, "Guest rejected the result from an earlier probe.");
    CompleteExchange(next);
}
