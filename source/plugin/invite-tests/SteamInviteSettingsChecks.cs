using System;
using PlanetCrafterPlayerSync;
using static PlanetCrafterPlayerSync.SteamInviteSettingsPolicy;

internal static class SteamInviteSettingsChecks
{
    private const string Before = "I1:100,1,0,1,175";
    private const string After = "I1:200,100,0,1,500";
    private const string ShaAfter = "9e4c077b5f6ec22f48f0fd2a29a06405cf5a9ccd46f0932a6a58b91a615a351e";
    private const long Now = 1_800_000_000;

    private static SteamInviteSettingsCommand Offer() => new SteamInviteSettingsCommand
    {
        action = "apply", nonce = new string('1', 32), id = new string('2', 32), peer = "76561198000000001",
        session = new string('3', 32), target = new string('4', 64), manifest = new string('5', 64),
        generation = new string('6', 32), share = true, expires = Now + 65, before = Before, after = After
    };

    private static void Check(bool condition, string label)
    {
        if (!condition) throw new InvalidOperationException(label);
        Console.WriteLine("PASS " + label);
    }

    internal static void Run()
    {
        var command = Offer();
        Check(CanApply(command, Now, out var values) && (int)values[StackSize] == 200 &&
            (int)values[DroneItems] == 100 && (float)values[CraftRadius] == 500,
            "reviewed Inventory Stacking invitation transfers the three live values");
        Check(Digest(After) == ShaAfter, "the settings proof uses the same canonical digest as the desktop");

        foreach (string bad in new[]
        {
            "I1:200,100,1,1,500", "I1:200,100,0,0,500", "I1:200,100,0,1,500.5",
            "I1:200,100,0,1,499.5", "I1:0200,100,0,1,500", "I1:200,100,0,1,5e2",
            "I1:200,100,0,1,NaN", "I1:10000,100,0,1,500", "I1:200,100001,0,1,500", Before
        })
        {
            var unsupported = Offer();
            unsupported.after = bad;
            if (CanApply(unsupported, Now, out _))
                throw new InvalidOperationException("an unsupported settings change was accepted");
        }
        Console.WriteLine("PASS settings offers reject changed flags, out-of-range and noncanonical values");

        command.expires = Now;
        Check(!CanApply(command, Now, out _), "an expired settings offer cannot be used");
        command.expires = Now + 68;
        Check(!CanApply(command, Now, out _), "settings offers have a bounded lifetime");

        command = Offer();
        var ticket = new SteamInvitePolicy.Ticket { id = command.id, peer = command.peer, connect = "aBC1234" };
        Check(MatchesPoll(command, ticket, command.session, command.target),
            "settings apply only to the exact native invitation and current game");
        Check(!MatchesPoll(command, ticket, new string('7', 32), command.target) &&
            !MatchesPoll(command, ticket, command.session, new string('7', 64)),
            "the settings scope rejects another game session or world");
        ticket.peer = "76561198000000002";
        Check(!MatchesPoll(command, ticket, command.session, command.target),
            "the settings scope rejects another Steam friend");

        var release = Offer();
        release.action = "release";
        release.expires = 0;
        release.before = release.after = null;
        Check(command.SameScope(release) && !command.SameOffer(release),
            "release requires the same nonce and does not reapply an offer");
        release.manifest = new string('7', 64);
        Check(!command.SameScope(release), "another manifest cannot release the current settings");

        var projection = new SteamInviteSettingsProjection(After, ShaAfter);
        foreach (var changed in new[] { "I1:200,100,1,1,500", "I1:200,100,0,0,500", null })
        {
            Check(projection.Observe(changed) == SteamInviteSettingsReadback.Invalidated &&
                !projection.Verified && projection.Vector == null && projection.Digest == null,
                "flag or reference drift withdraws the verified manifest without advertising personal values");
            Check(projection.Observe(changed) == SteamInviteSettingsReadback.Unchanged &&
                projection.Digest == null, "repeated drift does not repeat the transition");
            Check(projection.Observe(After) == SteamInviteSettingsReadback.Recovered &&
                projection.Verified && projection.Vector == After && projection.Digest == ShaAfter &&
                projection.Observe(After) == SteamInviteSettingsReadback.Unchanged,
                "exact readback restores the same signed projection once");
        }
    }
}
