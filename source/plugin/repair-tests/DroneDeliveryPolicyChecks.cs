using System;
using PlanetCrafterPlayerSync;

internal static class DroneDeliveryPolicyChecks
{
    internal static void Run(Action<bool, string> check)
    {
        var source = new object();
        var destination = new object();
        var sameIdDifferentContainer = new object();
        check(DroneDeliveryPolicy.Match(11, source, 11, source) == DeliveryEndpoint.Current,
            "A delivery endpoint needs the same positive ID and live object.");
        check(DroneDeliveryPolicy.Match(12, destination, 12, sameIdDifferentContainer) == DeliveryEndpoint.Ambiguous,
            "A stale endpoint reference remains unverified.");
        check(DroneDeliveryPolicy.Match(12, destination, 11, source) == DeliveryEndpoint.Unrelated,
            "A different container remains unrelated.");
        check(DroneDeliveryPolicy.Match(0, source, 0, source) == DeliveryEndpoint.Unrelated,
            "A placeholder ID identifies no container.");

        for (int state = 1; state <= 4; state++)
        {
            check(DroneDeliveryPolicy.Task(DeliveryEndpoint.Current, state, null, false) == DeliveryEvidence.Busy,
                "An assigned task blocks either matched endpoint.");
            check(DroneDeliveryPolicy.Task(DeliveryEndpoint.Ambiguous, state, true, true) == DeliveryEvidence.Inconclusive,
                "In-flight cargo with an ambiguous endpoint remains unresolved.");
            check(DroneDeliveryPolicy.Task(DeliveryEndpoint.Unrelated, state, true, true) == DeliveryEvidence.Idle,
                "A task cannot block an unrelated container.");
        }
        foreach (int state in new[] { 0, 5 })
        {
            check(DroneDeliveryPolicy.Task(DeliveryEndpoint.Current, state, null, false) == DeliveryEvidence.Idle,
                "A queued or done dictionary entry alone does not block movement.");
            check(DroneDeliveryPolicy.Task(DeliveryEndpoint.Current, state, false, true) == DeliveryEvidence.Idle,
                "A matched drone that has drained its cargo no longer blocks a queued or done entry.");
            check(DroneDeliveryPolicy.Task(DeliveryEndpoint.Current, state, true, true) == DeliveryEvidence.Busy,
                "A drone with cargo can still block a queued or done task.");
            check(DroneDeliveryPolicy.Task(DeliveryEndpoint.Current, state, null, true) == DeliveryEvidence.Inconclusive,
                "A matched drone whose cargo cannot be checked is unresolved.");
        }
        check(DroneDeliveryPolicy.Task(DeliveryEndpoint.Current, 6, false, false) == DeliveryEvidence.Inconclusive,
            "An unknown native task state stays unverified.");

        check(DroneDeliveryPolicy.Decide(false, false, false, true, DeliveryEvidence.Busy) == DeliveryMove.Busy,
            "Verified active cargo outranks empty logistics configuration.");
        check(DroneDeliveryPolicy.Decide(false, false, true, true, DeliveryEvidence.Idle) == DeliveryMove.Permit,
            "A drained requested destination can be moved by the host.");
        check(DroneDeliveryPolicy.Decide(false, false, true, true, DeliveryEvidence.Inconclusive) == DeliveryMove.CheckUnavailable,
            "The host cannot claim an identified logistics container is clear when coverage is incomplete.");
        check(DroneDeliveryPolicy.Decide(false, false, false, true, DeliveryEvidence.Inconclusive) == DeliveryMove.Permit,
            "Incomplete fleet coverage does not block an unrelated ordinary container.");
        check(DroneDeliveryPolicy.Decide(true, true, true, true, DeliveryEvidence.Inconclusive) == DeliveryMove.HostRequired,
            "An identified guest destination requires the host to verify delivery state.");
        check(DroneDeliveryPolicy.Decide(true, false, false, true, DeliveryEvidence.Inconclusive) == DeliveryMove.Permit,
            "Other guest moves retain the underlying game behavior.");
        check(DroneDeliveryPolicy.Decide(false, false, false, false, DeliveryEvidence.Idle) == DeliveryMove.SnapshotChanged,
            "A changed contents snapshot cannot enter the vendor removal loop.");

        check(DroneDeliveryPolicy.SameSnapshot(null, Array.Empty<object>()), "An empty uncaptured inventory is current.");
        check(DroneDeliveryPolicy.SameSnapshot(new[] { source, destination }, new[] { source, destination }),
            "The same stable object references can be moved.");
        check(!DroneDeliveryPolicy.SameSnapshot(new[] { source }, new[] { destination }),
            "A replacement object needs a new move attempt.");
        check(!DroneDeliveryPolicy.SameSnapshot(new[] { source }, new[] { source, destination }),
            "Added items need a fresh move capture.");
        check(!DroneDeliveryPolicy.SameSnapshot(new object[] { null }, new object[] { null }),
            "An invalid inventory entry is never a verified snapshot.");
        check(!DroneDeliveryPolicy.SameSnapshot<object>(null, null), "Unreadable inventory is not an empty inventory.");
        check(!DroneDeliveryPolicy.SameSnapshot(null, new object[DroneDeliveryPolicy.MaxSnapshotItems + 1]),
            "Snapshot verification work is bounded.");
    }
}
