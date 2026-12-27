using System;
using System.IO;
using System.Threading;
using PlanetCrafterPlayerSync;

internal static partial class Program
{
    private sealed class FixtureTransport
    {
        internal volatile bool WrongNonce;
        internal RepairChannel.Command Offered;
        internal ManualResetEventSlim ReleaseGrant;
        internal int Polls, Grants, Results;
        internal long LastSequence;
        internal string LastBridgeNonce;
        internal string Outcome;

        internal string Exchange(string path, string payload, string csrf, CancellationToken stop)
        {
            stop.ThrowIfCancellationRequested();
            if (path == RepairChannel.SessionPath)
                return SteamFriendProtocol.Encode(new RepairChannel.SessionReply
                {
                    schema = 1, session = Session, csrf = Credential,
                });
            if (path != RepairChannel.PollPath || csrf != Credential)
                throw new InvalidOperationException("Request did not use the authenticated repair channel.");
            var f = SteamFriendProtocol.Decode<RepairChannel.PollForm>(payload);
            LastBridgeNonce = f.bridgeNonce;
            Interlocked.Exchange(ref LastSequence, f.sequence);
            var reply = new RepairChannel.PollReply
            {
                schema = f.schema, session = f.session, bridgeNonce = f.bridgeNonce,
                nonce = WrongNonce ? new string('0', 32) : f.nonce, sequence = f.sequence,
                catalogSha256 = f.catalogSha256, kitSha256 = f.kitSha256, role = f.role, generation = f.generation,
                command = Offered,
            };
            if (f.intent == "approve" && Offered?.id == f.commandId)
            {
                Interlocked.Increment(ref Grants);
                ReleaseGrant?.Wait(stop);
                reply.grantId = f.commandId;
                reply.grantUntil = Utc() + 3;
            }
            if (f.intent == "result")
            {
                Outcome = f.outcome;
                reply.observedId = f.commandId;
                reply.observedIntent = f.intent;
                Offered = reply.command = null;
                Interlocked.Increment(ref Results);
            }
            Interlocked.Increment(ref Polls);
            return SteamFriendProtocol.Encode(reply);
        }
    }

    private sealed class ScratchRoot : IDisposable
    {
        internal readonly string Path = System.IO.Path.Combine(System.IO.Path.GetTempPath(), "ps-repair-" + Guid.NewGuid().ToString("N"));
        internal string Receipt => System.IO.Path.Combine(Path, "PlayerSync", "live-repairs.json");
        internal string DummyMod => System.IO.Path.Combine(Path, "mod.dll");

        internal ScratchRoot()
        {
            Directory.CreateDirectory(Path);
            File.WriteAllText(DummyMod, "original binary placeholder");
        }

        public void Dispose() => Directory.Delete(Path, true);
    }
}
