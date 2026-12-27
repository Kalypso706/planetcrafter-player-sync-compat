using System;
using System.Collections.Generic;
using ExchangeShuttleControl;

internal static class Program
{
    private static int checks;

    private static int Main(string[] args)
    {
        if (args.Length > 2)
        {
            Console.Error.WriteLine("Usage: ExchangeShuttleControl.Tests [Assembly-CSharp.dll [PlanetCrafterInventoryStacking.dll]]");
            return 2;
        }

        RunLaunchPolicy();
        RunCargoPolicy();
        int policyChecks = checks;
        if (args.Length >= 1)
            GameContract.VerifyGame(args[0], Require);
        if (args.Length == 2)
            GameContract.VerifyStacking(args[1], Require);
        Console.WriteLine($"Passed {policyChecks} policy checks and {checks - policyChecks} installed assembly contract checks.");
        return 0;
    }

    private static void Require(bool passed, string expectation)
    {
        if (!passed)
            throw new InvalidOperationException(expectation);
        checks++;
    }

    private static bool Launch(
        int cargoCount,
        int threshold = 25,
        float secondsDocked = 5f,
        ShuttleLaunchMode mode = ShuttleLaunchMode.ItemCount,
        bool serverReady = true,
        bool docked = true,
        bool autoLaunchEnabled = true)
    {
        return LaunchPolicy.ShouldLaunch(mode, serverReady, docked, autoLaunchEnabled, cargoCount, threshold, secondsDocked);
    }

    private static void RunLaunchPolicy()
    {
        Require(!Launch(24), "24 actual items must wait at threshold 25.");
        Require(Launch(25), "25 actual items must qualify, including one stack of 25.");
        Require(Launch(26), "More cargo than the minimum must still qualify.");
        Require(!Launch(25, threshold: 60), "A configured threshold above 25 must be enforced.");
        Require(Launch(60, threshold: 60), "The configured threshold must be inclusive.");
        Require(!Launch(0, threshold: 0), "A zero setting must not permit an empty outbound auto-launch.");
        Require(Launch(1, threshold: -10), "Invalid negative thresholds clamp to one item.");
        Require(!Launch(9_999, threshold: int.MaxValue), "The threshold clamps at 10,000 without overflow.");
        Require(Launch(10_000, threshold: int.MaxValue), "The maximum threshold must be reachable.");
        Require(!Launch(25, secondsDocked: 4.99f), "Wait through the landing delay.");
        Require(Launch(25, secondsDocked: 8f), "Allow a qualifying shuttle after the landing delay.");
        Require(!Launch(25, mode: ShuttleLaunchMode.Native), "The controller must leave Native mode to the game.");
        Require(!Launch(25, mode: ShuttleLaunchMode.Disabled), "Disabled mode must not auto-launch.");
        Require(!Launch(25, docked: false), "A flying shuttle cannot auto-launch again.");
        Require(!Launch(25, serverReady: false), "Guests and unready sessions cannot dispatch.");
        Require(!Launch(25, autoLaunchEnabled: false), "The shuttle's in-game auto-launch switch remains authoritative.");
    }

    private static Dictionary<string, int> Cargo(params (string group, int count)[] entries)
    {
        var counts = new Dictionary<string, int>(StringComparer.Ordinal);
        foreach (var entry in entries)
            counts.Add(entry.group, entry.count);
        return counts;
    }

    private static void RunCargoPolicy()
    {
        Require(ShuttleCargoPolicy.Fits(1, 200, Cargo(), Cargo(("Iron", 25))), "One supported stack can receive 25 Iron.");
        Require(!ShuttleCargoPolicy.Fits(1, 1, Cargo(), Cargo(("Iron", 25))), "One unstacked slot cannot receive 25 items.");
        Require(ShuttleCargoPolicy.Fits(1, 200, Cargo(("Iron", 175)), Cargo(("Iron", 25))), "A partial matching stack can receive an exact fill.");
        Require(!ShuttleCargoPolicy.Fits(1, 200, Cargo(("Iron", 176)), Cargo(("Iron", 25))), "Space for only part of the load must fail the whole-load check.");
        Require(!ShuttleCargoPolicy.Fits(1, 200, Cargo(("Iron", 1)), Cargo(("Cobalt", 1))), "A different stack key needs another slot.");
        Require(ShuttleCargoPolicy.Fits(2, 200, Cargo(("Iron", 1)), Cargo(("Cobalt", 25))), "A different stack key fits in a free slot.");
        Require(!ShuttleCargoPolicy.Fits(2, 200, Cargo(), Cargo(("Iron", 201), ("Cobalt", 1))), "Mixed cargo must count each stack key's rounded slot demand.");
        Require(ShuttleCargoPolicy.Fits(3, 200, Cargo(), Cargo(("Iron", 201), ("Cobalt", 1))), "Two full-or-partial Iron stacks and one Cobalt stack fit three slots.");
        Require(!ShuttleCargoPolicy.Fits(25, 1, Cargo(("Iron", 1)), Cargo(("Cobalt", 25))), "Existing unstacked stock reduces native depot headroom.");
        Require(!ShuttleCargoPolicy.Fits(1, 200, Cargo(("Iron", int.MaxValue)), Cargo(("Iron", int.MaxValue))), "Cargo sums must not overflow into an available capacity result.");
        Require(ShuttleCargoPolicy.Classify(false, 1) == CargoDisposition.Delivered, "Exactly one receiving inventory contains a departed item.");
        Require(ShuttleCargoPolicy.Classify(true, 0) == CargoDisposition.Retained, "An undelivered item still aboard is retained.");
        Require(ShuttleCargoPolicy.Classify(false, 0) == CargoDisposition.Missing, "An item absent from both ends requires audit.");
        Require(ShuttleCargoPolicy.Classify(true, 1) == CargoDisposition.Ambiguous, "An item present at both ends is ambiguous.");
        Require(ShuttleCargoPolicy.Classify(false, 2) == CargoDisposition.Ambiguous, "Duplicate receiver membership is ambiguous.");
    }
}
