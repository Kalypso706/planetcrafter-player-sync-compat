using System;
using System.Linq;
using System.Text;
using PlanetCrafterPlayerSync;
using Protocol = PlanetCrafterPlayerSync.SessionRuntimePolicy;

int checks = 0;

void Check(bool condition, string name)
{
    if (!condition)
        throw new Exception(name);
    Console.WriteLine("ok " + name);
    checks++;
}

bool Decode(byte[] packet, out Protocol.Message type, out Protocol.Challenge challenge)
{
    return Protocol.ReadHeader(packet.Take(Protocol.MinBytes).ToArray(), packet.Length - Protocol.MinBytes,
        out type, out challenge);
}

var host = new Protocol.HostExchange();
var guest = new Protocol.GuestExchange();
var first = host.Begin(2);
var probe = Protocol.Encode(Protocol.Message.Probe, first, Array.Empty<byte>());
Check(Decode(probe, out var type, out var challenge) &&
    type == Protocol.Message.Probe && first.Matches(challenge), "probe header round trips");
Check(guest.AcceptProbe(first, 2), "guest accepts first probe");
Check(!guest.AcceptProbe(first, 3), "guest rejects replayed probe");
Check(!guest.AcceptProbe(new Protocol.Challenge(first.Scope, first.Sequence + 1), 4),
    "guest rejects rapid probe");
Check(!guest.AcceptProbe(new Protocol.Challenge(Guid.NewGuid(), 1), 22), "guest rejects scope changes");
Check(host.ExpectsProof(first, 3), "host expects current proof");
Check(!host.AcceptProof(new Protocol.Challenge(Guid.NewGuid(), first.Sequence), 3),
    "host rejects a proof from another connection");
Check(!host.AcceptProof(new Protocol.Challenge(first.Scope, first.Sequence + 1), 3),
    "host rejects an unexpected sequence");

var bridge = new SessionEntry { Id = SessionPolicy.PluginId, Version = SessionPolicy.CurrentVersion, Hash = new string('0', 64), Rule = SessionRule.Exact };
var gameplay = new SessionEntry
{
    Id = "test.gameplay", Version = "1.0.0", Hash = new string('1', 64), Rule = SessionRule.Exact,
    Settings = new string('2', 64)
};
var policy = new SessionManifest { Enforce = true, Ready = true, AllowExtras = true, Entries = new[] { bridge, gameplay } };
var proof = SessionPolicy.Build(Protocol.NativeHeader, policy);
var framedProof = Protocol.Encode(Protocol.Message.Proof, first, proof);
Check(Decode(framedProof, out type, out challenge) && type == Protocol.Message.Proof &&
    first.Matches(challenge), "proof header round trips");
Check(SessionPolicy.Check(framedProof.Skip(Protocol.MinBytes).ToArray(), policy).Approved,
    "matching runtime proof passes the same policy as join");
byte[] oldProof = Encoding.ASCII.GetBytes(Encoding.ASCII.GetString(proof).Replace("PCS2:", "PCS1:"));
Check(!SessionPolicy.Check(oldProof, policy).Approved, "Prior-runtime admission suffix rejected");
Check(host.AcceptProof(first, 3) && !host.AcceptProof(first, 4), "host consumes matching proof once");

var result = Protocol.Encode(Protocol.Message.Result, first, Array.Empty<byte>());
Check(Decode(result, out type, out challenge) && type == Protocol.Message.Result && first.Matches(challenge),
    "successful result header round trips");
Check(guest.AcceptResult(first, 3) && !guest.AcceptResult(first, 4), "guest consumes matching result once");
Check(host.NextProbe == 22, "host waits until next periodic check");
var second = host.Begin(22);
Check(second.Scope == first.Scope && second.Sequence == first.Sequence + 1, "host uses rising sequences within a connection");
Check(!host.AcceptProof(first, 23), "old proof cannot answer a new check");
Check(guest.AcceptProbe(second, 22), "guest accepts later probe");
Check(!guest.AcceptResult(first, 23), "old result cannot answer a new check");

gameplay.Settings = new string('3', 64);
var mismatch = SessionPolicy.Check(proof, policy);
Check(!mismatch.Approved && mismatch.Issues.Single().Kind == "settings", "settings drift changes the result");
byte[] reason = Encoding.ASCII.GetBytes(SessionPolicy.FormatReason(mismatch));
var warning = Protocol.Encode(Protocol.Message.Result, second, reason);
Check(Decode(warning, out type, out challenge) && type == Protocol.Message.Result &&
    second.Matches(challenge) &&
    SessionPolicy.ParseReason(Encoding.ASCII.GetString(warning, Protocol.MinBytes, reason.Length))?.Issues.Single().Kind == "settings",
    "bounded warning round trips with details");
Check(host.AcceptProof(second, 23) && guest.AcceptResult(second, 23), "host and guest accept the second exchange");

var third = host.Begin(42);
Check(guest.AcceptProbe(third, 42), "guest accepts third probe");
Check(!host.AcceptProof(third, 52) && host.Expire(52) && !host.Expire(53), "expired proof times out once");
Check(!guest.AcceptResult(third, 52), "guest rejects an expired result");
var fourth = host.Begin(62);
host.Cancel();
Check(!host.AcceptProof(fourth, 63), "policy changes cancel pending proof");

Check(!Decode(probe.Take(Protocol.MinBytes - 1).ToArray(), out _, out _), "truncated header rejected");
byte[] wrongVersion = probe.ToArray();
wrongVersion[0] = 1;
Check(!Decode(wrongVersion, out _, out _), "old runtime marker rejected");
Check(!Decode(Protocol.Encode(Protocol.Message.Probe, first, new byte[] { 1 }), out _, out _),
    "probe cannot carry payload");
Check(!Decode(Protocol.Encode(Protocol.Message.Proof, first, Array.Empty<byte>()), out _, out _), "empty proof rejected");
Check(!Decode(Protocol.Encode(Protocol.Message.Proof, first, new byte[SessionPolicy.MaxPayloadBytes + 1]), out _, out _),
    "oversized proof rejected");
Check(!Decode(Protocol.Encode(Protocol.Message.Result, first, new byte[SessionPolicy.MaxReasonBytes + 1]), out _, out _),
    "oversized result rejected");
Check(!Decode(Protocol.Encode(Protocol.Message.Probe, new Protocol.Challenge(Guid.Empty, 1), Array.Empty<byte>()), out _, out _),
    "empty connection scope rejected");
Check(!Decode(Protocol.Encode(Protocol.Message.Probe, new Protocol.Challenge(Guid.NewGuid(), 0), Array.Empty<byte>()), out _, out _),
    "zero sequence rejected");
Check(!Decode(Protocol.Encode((Protocol.Message)255, first, Array.Empty<byte>()), out _, out _), "unknown message kind rejected");

var ledger = new SessionTransportLedger();
ledger.Add(SessionTransportEvent.ClientStart, 22, 400);
ledger.Add(SessionTransportEvent.SteamState, 1, 5, 5003);
ledger.Add(SessionTransportEvent.HostApproval, 400);
ledger.Add(SessionTransportEvent.ClientDisconnected, 0);
string transportAudit = ledger.Drain();
Check(transportAudit.Contains("client-start nativeBytes=22 outgoingBytes=400") &&
    transportAudit.Contains("steam old=1 new=5 endReason=5003") &&
    transportAudit.Contains("host-approval payloadBytes=400") &&
    transportAudit.Contains("client-disconnected without compatibility rejection reasonPresent=0"),
    "transport audit records scalar join and approval evidence");
Check(!ledger.HasPending && ledger.Observed == 4 && ledger.Dropped == 0,
    "draining clears pending evidence and preserves totals");
for (int i = 0; i < SessionTransportLedger.Capacity + 3; i++)
    ledger.Add(SessionTransportEvent.SteamState, i);
transportAudit = ledger.Drain();
Check(ledger.Dropped == 3 && ledger.Observed == 4 + SessionTransportLedger.Capacity + 3 &&
    transportAudit.Split('|').Length == SessionTransportLedger.Capacity + 1 &&
    transportAudit.Contains("dropped=3"), "transport event floods are bounded and counted");
ledger.Add(SessionTransportEvent.HostStart, 0, 1);
Check(ledger.Drain().Contains("host-start payloadBytes=0 approvalEnabled=1"),
    "transport audit resumes after an overflow");

var earlySteam = new EarlySteamConnections<int>();
Check(!earlySteam.ShouldDefer(10, 1f, out _),
    "Steam polls keep reading untracked connections");
Check(earlySteam.Add(10, 1f) && earlySteam.ShouldDefer(10, 2f, out bool expired) && !expired &&
    !earlySteam.ShouldDefer(11, 2f, out _), "only the accepted pending Steam socket defers reads");
Check(earlySteam.Complete(10) && !earlySteam.ShouldDefer(10, 3f, out _),
    "the real Steam event releases reads for its socket");
Check(earlySteam.Add(10, 4f) && earlySteam.Add(10, 6f) &&
    earlySteam.ShouldDefer(10, 18f, out _) &&
    !earlySteam.ShouldDefer(10, 4f + EarlySteamConnections<int>.Timeout, out expired) && expired &&
    !earlySteam.ShouldDefer(10, 22f, out expired) && !expired,
    "duplicate accept cannot extend the deadline and expiry is reported once");
for (int i = 0; i < EarlySteamConnections<int>.Capacity; i++)
    earlySteam.Add(i, 23f);
Check(!earlySteam.Add(100, 23f) && !earlySteam.ShouldDefer(100, 23f, out _) &&
    earlySteam.Reset() == EarlySteamConnections<int>.Capacity &&
    !earlySteam.ShouldDefer(10, 24f, out _) && earlySteam.Reset() == 0,
    "deferred socket cap fails open and restart clears pending entries");
Console.WriteLine($"{checks} runtime checks passed.");
