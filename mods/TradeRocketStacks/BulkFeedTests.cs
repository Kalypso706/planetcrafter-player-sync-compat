using System;
using TradeRocketStacks;

internal static class BulkFeedTests
{
    private static int checks;

    private static void Require(bool ok, string reason)
    {
        if (!ok)
            throw new InvalidOperationException(reason);
        checks++;
    }

    private static void Main()
    {
        var routes = BulkFeedRoute.ParseList("91>41:*; 92>41:&; 93>43:Tradable,Other");
        Require(routes?.Length == 3, "Read all three selection modes");
        Require(routes[0].ExchangeId == 91 && routes[2].TradeId == 43, "Keep configuration priority and endpoint identity");
        Require(routes[0].Selects("Tradable", false, false), "Wildcard admits saleable stock independently of filters");
        Require(!routes[0].Selects("", true, true), "Wildcard does not accept missing group IDs");
        Require(routes[1].Selects("Tradable", true, true), "Overlapping demand admits the group");
        Require(!routes[1].Selects("Tradable", true, false), "Source demand alone is insufficient");
        Require(!routes[1].Selects("Tradable", false, true), "Destination demand alone is insufficient");
        Require(routes[2].Selects("Other", false, false), "Explicit item bypasses demand filters");
        Require(!routes[2].Selects("Unlisted", true, true), "Explicit filter admits only selected items");
        Require(BulkFeedRoute.ParseList("91>91:*") == null, "Reject self-loop");
        Require(BulkFeedRoute.ParseList("91>41:*;91>41:&") == null, "Reject duplicate endpoint pair");
        Require(BulkFeedRoute.ParseList("91>41:Tradable,") == null, "Reject empty list member");
        Require(BulkFeedRoute.ParseList("91>41:Tradable,*") == null, "Reject mixed wildcard");
        Require(BulkFeedRoute.ParseList("0>4:*") == null, "Reject invalid world object ID");
        Require(BulkFeedRoute.ParseList("91>41:Other,Other") == null, "Reject duplicate explicit item");
        Require(BulkFeedRoute.ParseList("91>41:") == null, "Require filter");
        Require(BulkFeedPolicy.SlotsFor(0, 100) == 0, "Zero units take no slot");
        Require(BulkFeedPolicy.SlotsFor(100, 100) == 1, "Full stack");
        Require(BulkFeedPolicy.SlotsFor(101, 100) == 2, "One over full stack");
        Require(BulkFeedPolicy.CanAdd(99, 100, 25, 25, 12345, 50), "Can fill an existing partial stack");
        Require(!BulkFeedPolicy.CanAdd(0, 100, 25, 25, 12345, 50), "A different group needs a free slot");
        Require(!BulkFeedPolicy.CanAdd(100, 100, 25, 25, 0, 50), "Cannot overflow a full stack");
        Require(!BulkFeedPolicy.CanAdd(99, 100, 25, 25, int.MaxValue - 1, 2), "Int32 sale payout must not overflow");
        Require(!BulkFeedPolicy.CanAdd(0, 100, 0, 25, 0, 0), "Zero-value item cannot start cargo");
        Require(!BulkFeedPolicy.CanAdd(0, 1, 0, 25, 0, 1), "Do not use feeder without stacking");
        Require(BulkFeedPolicy.EligibleQuantity(200, 20, 12, 40) == 28, "Allow only remaining room for this group");
        Require(BulkFeedPolicy.EligibleQuantity(29, 20, 12, 40) == 9, "Apply source reserve when it is tighter");
        Require(BulkFeedPolicy.EligibleQuantity(200, 20, 12, int.MaxValue) == 180, "Unconfigured item cap allows the source surplus");
        Require(BulkFeedPolicy.EligibleQuantity(200, 20, 12, 12) == 0, "Do not move a group at its cap");
        Require(BulkFeedPolicy.EligibleQuantity(200, 20, 0, 0) == 0, "No item allowed before Storage Limits is ready");
        Require(BulkFeedPolicy.EligibleQuantity(200, int.MaxValue, 0, int.MaxValue) == 0, "Unverified source reserve blocks automatic dispatch");
        Require(BulkFeedPolicy.WithinBatch(0, 1), "First shipment unit is permitted with a one-unit batch");
        Require(!BulkFeedPolicy.WithinBatch(1, 1), "A second route sharing a one-unit batch must wait");
        Require(!BulkFeedPolicy.WithinBatch(0, 0), "Unverified supply batch blocks automatic dispatch");
        Require(BulkFeedPolicy.Classify(true, false, true) == BulkFeedTransferResult.Moved, "Positive ack agrees with move");
        Require(BulkFeedPolicy.Classify(false, true, false) == BulkFeedTransferResult.Rejected, "Negative ack agrees with no move");
        Require(BulkFeedPolicy.Classify(true, true, true) == BulkFeedTransferResult.Ambiguous, "Duplicate membership stalls");
        Require(BulkFeedPolicy.Classify(true, false, false) == BulkFeedTransferResult.Ambiguous, "Absent cargo stalls");
        Require(BulkFeedPolicy.Classify(false, false, true) == BulkFeedTransferResult.Ambiguous, "Wrong callback stalls");
        Console.WriteLine($"Bulk feed policy passed {checks} checks.");
    }
}
