using System;

int passed = 0;
void Check(bool allowed, bool expected, string name)
{
    if (allowed != expected) throw new InvalidOperationException(name);
    passed++;
}

Check(StorageQuantityPolicy.CanReceive(0, 0), false, "Demand zero blocks new deliveries");
Check(StorageQuantityPolicy.CanReceive(19, 20), true, "Demand has room for one item");
Check(StorageQuantityPolicy.CanReceive(20, 20), false, "Demand counts stored and committed items");
Check(StorageQuantityPolicy.CanReceive(30, 20), false, "Manual stock above cap leaves demand closed");
Check(StorageQuantityPolicy.CanDispatch(0, 0, 0, 0, 0), false, "Supply batch zero blocks");
Check(StorageQuantityPolicy.CanDispatch(0, 0, 0, 0, int.MaxValue), true, "Unset rules let the game check supply");
Check(StorageQuantityPolicy.CanDispatch(40, 0, 0, 40, int.MaxValue), false, "Supply reserve holds minimum");
Check(StorageQuantityPolicy.CanDispatch(41, 0, 0, 40, int.MaxValue), true, "Supply above reserve allowed");
Check(StorageQuantityPolicy.CanDispatch(41, 1, 1, 40, int.MaxValue), false, "Committed source item counts against reserve");
Check(StorageQuantityPolicy.CanDispatch(41, 0, 1, 40, int.MaxValue), true, "Departed item does not count twice");
Check(StorageQuantityPolicy.CanDispatch(100, 0, 4, 20, 4), false, "In-flight tasks count toward batch");
Check(StorageQuantityPolicy.CanDispatch(100, 0, 3, 20, 4), true, "Batch can refill when delivery completes");
Check(StorageQuantityPolicy.CanDispatch(22, 2, 3, 20, 4), false, "Reserve can still stop a partial batch");
Console.WriteLine($"{passed} storage quantity policy checks passed.");
