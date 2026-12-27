using System;
using System.Threading;
using BepInEx.Logging;
using PlanetCrafterPlayerSync;

internal static partial class Program
{
    // A private stdio pipe supplies the actual desktop handler's replies.
    // The fixture starts no listener and never touches an installed profile.
    private static void TestDesktopRoundTrip()
    {
        var snapshot = SteamFriendProtocol.Decode<RepairChannel.Receipt>(Console.ReadLine());
        using var dir = new ScratchRoot();
        int acknowledgements = 0, applied = 0;
        string Exchange(string path, string payload, string csrf, CancellationToken token)
        {
            token.ThrowIfCancellationRequested();
            Console.WriteLine(SteamFriendProtocol.Encode(new { path, payload, csrf }));
            Console.Out.Flush();
            string raw = Console.ReadLine();
            if (path == RepairChannel.PollPath)
            {
                var input = SteamFriendProtocol.Decode<RepairChannel.PollForm>(payload);
                var reply = SteamFriendProtocol.Decode<RepairChannel.PollReply>(raw);
                if (input.intent == "result" && input.outcome == "applied" &&
                    reply.observedIntent == "result" && reply.observedId == input.commandId)
                    Interlocked.Increment(ref acknowledgements);
            }
            return raw;
        }
        using var channel = new RepairChannel(dir.Path, snapshot.session, new ManualLogSource(), Exchange);
        Pump(channel, snapshot, () => channel.Pending != null);
        Check(channel.TryApprove(channel.Pending, cmd =>
        {
            if (cmd.repairId != "architect-ghost" || cmd.operation != "withdraw" || cmd.origin != "local")
                return "blocked";
            applied++;
            return "applied";
        }), "The desktop's request could not be approved in the bridge.");
        Pump(channel, snapshot, () => Volatile.Read(ref acknowledgements) == 1);
        Check(applied == 1, "The desktop grant did not apply once.");
        Console.WriteLine(SteamFriendProtocol.Encode(new { done = true }));
    }
}
