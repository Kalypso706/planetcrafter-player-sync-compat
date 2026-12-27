using System;
using TradeRocketStacks;

// Exercise the real filter, slot accounting and transfer outcome policy.
// No game API, item prices, or item ownership changes are simulated as live evidence.
int checks = 0;
void Check(bool pass, string name)
{
    if (!pass) throw new Exception(name);
    ++checks;
}

var rules = BulkFeedRoute.ParseList("10>20:&;10>21:ItemA,ItemB;10>22:*");
Check(rules?.Length == 3, "Three ordered destinations");
Check(rules[0].Selects("ItemA", true, true) &&
    !rules[0].Selects("ItemA", true, false) &&
    !rules[0].Selects("ItemA", false, true), "Demand intersection");
Check(rules[1].Selects("ItemB", false, false) &&
    !rules[1].Selects("ItemC", true, true), "Explicit list");
Check(rules[2].Selects("ItemF", false, false), "All eligible cargo");

const int stack = 100, slots = 25;
long used = 0, value = 0;
int moved = 0;
foreach (var quantity in new[] {399, 200, 600, 400, 400, 500})
{
    for (int i = 0; i < quantity; ++i)
    {
        Check(BulkFeedPolicy.CanAdd(i, stack, used, slots, value, 7), "Rejected a fitting unit");
        used += BulkFeedPolicy.SlotsFor(i + 1, stack) - BulkFeedPolicy.SlotsFor(i, stack);
        value += 7;
        ++moved;
    }
}
Check(used == 25 && moved == 2499 && value == 17493, "Mixed load totals");
Check(!BulkFeedPolicy.CanAdd(0, stack, used, slots, value, 7), "No slot for a new group");
Check(BulkFeedPolicy.CanAdd(399, stack, used, slots, value, 7), "Partial stack has room");
Check(!BulkFeedPolicy.CanAdd(400, stack, used, slots, value + 7, 7), "Full rocket");
Check(!BulkFeedPolicy.CanAdd(399, stack, used, slots, int.MaxValue - 5, 7), "Token overflow");
foreach (bool ack in new[] {false, true})
foreach (bool source in new[] {false, true})
foreach (bool target in new[] {false, true})
{
    var expected = ack && !source && target ? BulkFeedTransferResult.Moved :
        !ack && source && !target ? BulkFeedTransferResult.Rejected : BulkFeedTransferResult.Ambiguous;
    Check(BulkFeedPolicy.Classify(ack, source, target) == expected, "Ownership classification");
}
Console.WriteLine($"{checks} checks passed. {moved} units, {used} slots, {value} synthetic tokens.");
