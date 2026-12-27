using System;
using System.Linq;
using BepInEx.Bootstrap;
using ExchangeShuttleControl;
using SpaceCraft;

internal static class CargoRuntime
{
    private const string StackingGuid = "com.frozenshtoldts.inventorystacking";
    private static readonly Group Iron = new("Iron", 1);
    private static readonly Group Cobalt = new("Cobalt", 2);
    private static int checks;

    private static void Require(bool passed, string expectation)
    {
        if (!passed)
            throw new InvalidOperationException(expectation);
        checks++;
    }

    private static void Main()
    {
        VerifiesSplitDeliveryAndSeparateReturnCargo();
        GuardsMissingDepotsAndPartialSpace();
        ChecksManifestAndDestinationAgainInTransit();
        HoldsRoomForOtherFlights();
        DistinguishesPartialAndAmbiguousReceipts();
        BindsStackingCapacityAndItemKeys();
        Console.WriteLine($"Passed {checks} cargo checks against the production delivery planner with in-memory game fixtures.");
    }

    private static void VerifiesSplitDeliveryAndSeparateReturnCargo()
    {
        var world = new Fixture();
        var first = world.AddDepot(12, Iron);
        var second = world.AddDepot(13, Iron);
        var third = world.AddDepot(1, Cobalt);
        var cargo = world.AddCargo(Iron, 25);
        var cobalt = world.AddCargo(Cobalt, 1)[0];
        using var flight = ShuttleCargo.TryPrepare(world.Shuttle, world.Source, out var reason);
        Require(flight != null, "The complete load can be split across depots: " + reason);
        Require(flight.CanDeliver(world.Shuttle, world.Source, out reason), "The complete split still fits at arrival: " + reason);
        Require(world.Source.Items.Count == 26 && first.Items.Count == 0 && second.Items.Count == 0,
            "Capacity checks must not modify any inventory.");

        // Model the external native task using the fixture objects so the production receipt checks actual item IDs.
        foreach (var item in cargo.Reverse().Take(12))
            world.Move(item, first);
        foreach (var item in cargo.Reverse().Skip(12))
            world.Move(item, second);
        world.Move(cobalt, third);
        world.AddCargo(Cobalt, 2);
        var receipt = flight.Reconcile(world.Source);
        Require(receipt.Confirmed && receipt.Delivered == 26, "All exact outbound IDs are present once across three depots.");
        Require(world.Source.Items.Count == 2 && receipt.Retained == 0, "Independent return cargo does not count as retained outbound items.");
    }

    private static void GuardsMissingDepotsAndPartialSpace()
    {
        var world = new Fixture();
        world.AddCargo(Iron, 2);
        Require(ShuttleCargo.TryPrepare(world.Shuttle, world.Source, out var reason) == null && reason != null,
            "No receiving depot must hold the shuttle and explain why.");
        var mismatch = world.AddDepot(10, Cobalt);
        Require(ShuttleCargo.TryPrepare(world.Shuttle, world.Source, out reason) == null,
            "A depot receiving a different group cannot absorb outbound Iron.");
        var partial = world.AddDepot(1, Iron);
        Require(ShuttleCargo.TryPrepare(world.Shuttle, world.Source, out reason) == null,
            "One fitting item out of two must not satisfy preflight.");
        Require(partial.Items.Count == 0 && mismatch.Items.Count == 0 && world.Source.Items.Count == 2,
            "A preflight hold must leave both ends untouched.");
        partial.Size = 2;
        partial.Allows = item => item == world.Source.Items[0];
        Require(ShuttleCargo.TryPrepare(world.Shuttle, world.Source, out reason) == null,
            "Authorization for only some source items must hold the flight.");
        partial.Allows = _ => true;
        world.Source.Items[0].Locked = true;
        Require(ShuttleCargo.TryPrepare(world.Shuttle, world.Source, out reason) == null,
            "A locked item must hold the flight even when there is ample space.");
    }

    private static void ChecksManifestAndDestinationAgainInTransit()
    {
        var world = new Fixture();
        var depot = world.AddDepot(2, Iron);
        var outbound = world.AddCargo(Iron, 2);
        using var flight = ShuttleCargo.TryPrepare(world.Shuttle, world.Source, out var reason);
        Require(flight != null, "Initial destination must fit the full load: " + reason);
        depot.Items.Add(world.NewItem(Iron));
        Require(!flight.CanDeliver(world.Shuttle, world.Source, out reason),
            "An independent delivery that filled space during flight must block unloading.");
        Require(flight.Reconcile(world.Source).Retained == 2, "All cargo remains aboard on a capacity hold.");
        depot.Items.Clear();
        world.Source.Items[0] = world.NewItem(Iron);
        Require(!flight.CanDeliver(world.Shuttle, world.Source, out reason),
            "An equal-count replacement with a different ID must not bypass the manifest check.");
        world.Source.Items[0] = outbound[0];
        world.AddDepot(4, Iron, planet: 2);
        world.Redirect(2);
        Require(!flight.CanDeliver(world.Shuttle, world.Source, out reason),
            "A different planet must not take over an existing flight, even with matching depot capacity.");
        world.Redirect(1);
        Require(flight.CanDeliver(world.Shuttle, world.Source, out reason), "The verified original destination can receive the original manifest.");
    }

    private static void HoldsRoomForOtherFlights()
    {
        var world = new Fixture();
        world.AddDepot(1, Iron);
        world.AddCargo(Iron, 1);
        using var first = ShuttleCargo.TryPrepare(world.Shuttle, world.Source, out var reason);
        Require(first != null, "The first flight can reserve the available room: " + reason);
        var secondSource = new Inventory(99, 1);
        secondSource.Items.Add(world.NewItem(Iron));
        Require(ShuttleCargo.TryPrepare(world.Shuttle, secondSource, out reason) == null,
            "A second flight cannot claim the first flight's only receiving slot.");
        Require(first.CanDeliver(world.Shuttle, world.Source, out reason), "A flight does not count its own reservation twice.");
        first.Dispose();
        using var second = ShuttleCargo.TryPrepare(world.Shuttle, secondSource, out reason);
        Require(second != null, "Releasing the reservation leaves the room available again: " + reason);
    }

    private static void DistinguishesPartialAndAmbiguousReceipts()
    {
        var world = new Fixture();
        var depot = world.AddDepot(4, Iron);
        var cargo = world.AddCargo(Iron, 4);
        using var flight = ShuttleCargo.TryPrepare(world.Shuttle, world.Source, out var reason);
        Require(flight != null && flight.CanDeliver(world.Shuttle, world.Source, out reason), "The initial transfer plan has room for all four.");
        world.Move(cargo[0], depot);
        world.Source.Items.Remove(cargo[2]);
        depot.Items.Add(cargo[3]);
        var receipt = flight.Reconcile(world.Source);
        Require(!receipt.Confirmed && receipt.Delivered == 1, "A partial result cannot be confirmed delivered.");
        Require(receipt.Retained == 1 && receipt.FirstRetainedId == cargo[1].GetId(), "Report the specific retained ID.");
        Require(receipt.Missing == 1 && receipt.FirstMissingId == cargo[2].GetId(), "Report the specific missing ID.");
        Require(receipt.Ambiguous == 1 && receipt.FirstAmbiguousId == cargo[3].GetId(), "Report the exact item present in both inventories.");
    }

    private static void BindsStackingCapacityAndItemKeys()
    {
        var world = new Fixture();
        var depot = world.AddDepot(1, Iron);
        depot.StackSize = 200;
        world.AddCargo(Iron, 25);
        Chainloader.PluginInfos.Add(StackingGuid, new PluginInfo { Instance = new object() });
        Require(ShuttleCargo.TryPrepare(world.Shuttle, world.Source, out _) == null,
            "A present but unsupported stacking plugin must block the launch.");
        Chainloader.PluginInfos[StackingGuid] = new PluginInfo { Instance = world };
        depot.Items.Add(world.NewItem(Iron));
        depot.Items[0].StackKey = "Iron-variant";
        Require(ShuttleCargo.TryPrepare(world.Shuttle, world.Source, out _) == null,
            "Same group but a different stacking key must require another slot.");
        depot.Items.Clear();
        using var flight = ShuttleCargo.TryPrepare(world.Shuttle, world.Source, out var reason);
        Require(flight != null && flight.CanDeliver(world.Shuttle, world.Source, out reason),
            "The production capacity reflection accepts 25 stackable items in one empty slot: " + reason);
    }

    private sealed class Fixture
    {
        private readonly Group depotGroup = new("DeliveryDepot", 3);
        private readonly LinkedPlanetProxy link = new() { Planet = 1 };
        private readonly WorldObjectAssociated associated = new();
        private int nextId;

        internal Inventory Source { get; } = new(100, 25);
        internal MachineRocketBackAndForthInterplanetaryExchange Shuttle { get; }

        internal Fixture()
        {
            GroupsHandler.Depot = depotGroup;
            WorldObjectsHandler.Instance = new();
            InventoriesHandler.Instance = new();
            associated.WorldObject = NewItem(depotGroup);
            associated.WorldObject.Planet = 1;
            Shuttle = new(new GroupData(depotGroup.id), link, associated);
        }

        internal WorldObject NewItem(Group group) => new(++nextId, group);

        internal WorldObject[] AddCargo(Group group, int count)
        {
            var cargo = Enumerable.Range(0, count).Select(_ => NewItem(group)).ToArray();
            Source.Items.AddRange(cargo);
            return cargo;
        }

        internal Inventory AddDepot(int slots, Group receivingGroup, int planet = 1)
        {
            var depot = NewItem(depotGroup);
            var inventory = new Inventory(depot.GetId(), slots);
            depot.LinkedInventory = inventory.GetId();
            depot.LinkedGroups.Add(receivingGroup);
            InventoriesHandler.Instance.Inventories.Add(inventory.GetId(), inventory);
            WorldObjectsHandler.Instance.Depots.Add((depotGroup, planet, depot));
            return inventory;
        }

        internal void Move(WorldObject item, Inventory depot)
        {
            depot.Items.Add(item);
            if (!Source.Items.Remove(item))
                throw new InvalidOperationException("The simulated transfer item was absent from the source.");
        }

        internal void Redirect(int destination)
        {
            link.Planet = destination;
            associated.WorldObject.Planet = destination;
        }
    }
}
