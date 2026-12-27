using System;
using System.Collections.Generic;
using System.Reflection;
using BepInEx.Bootstrap;
using HarmonyLib;
using SpaceCraft;

namespace ExchangeShuttleControl
{
    internal static class ShuttleCargo
    {
        private const string StackingGuid = "com.frozenshtoldts.inventorystacking";
        private const int CargoLimit = 10000;
        private const int DepotLimit = 128;
        private static readonly FieldInfo DepotType = AccessTools.Field(typeof(MachineRocketBackAndForthInterplanetaryExchange), "_interplanetaryDeliveryDepot");
        private static readonly FieldInfo DnaInventory = AccessTools.Field(typeof(Inventory), "_isDnaInventory");
        private static readonly FieldInfo EquipmentInventory = AccessTools.Field(typeof(Inventory), "_isEquipment");
        private static readonly List<Flight> Flights = new List<Flight>();
        private static Assembly stackingAssembly;
        private static Func<Inventory, int> maxItemCapacity;
        private static Func<WorldObject, string> getStackKey;

        internal sealed class Flight : IDisposable
        {
            private readonly int destinationPlanet;
            private readonly HashSet<int> ids;
            private readonly List<Depot> reservation;
            private List<Depot> verificationDepots;
            private bool manifestChanged;

            internal Flight(int destinationPlanet, HashSet<int> ids, List<Depot> reservation)
            {
                this.destinationPlanet = destinationPlanet;
                this.ids = ids;
                this.reservation = reservation;
                verificationDepots = reservation;
            }

            internal bool CanDeliver(MachineRocketBackAndForthInterplanetaryExchange shuttle, Inventory source, out string reason)
            {
                if (!ReadSource(source, out var cargo, out var liveIds, out reason))
                    return false;
                if (!ids.SetEquals(liveIds))
                {
                    manifestChanged = true;
                    reason = "Cargo changed in transit. Check the shuttle before launching again.";
                    return false;
                }
                if (!ReadDepots(shuttle, source, out int planet, out var depots, out reason))
                    return false;
                if (planet != destinationPlanet)
                {
                    reason = "The destination changed in transit.";
                    return false;
                }
                verificationDepots = depots;
                return Plan(cargo, liveIds, depots, this, out reason);
            }

            internal CargoReceipt Reconcile(Inventory source)
            {
                var sourceCounts = new Dictionary<int, int>();
                var receivedCounts = new Dictionary<int, int>();
                if (source != null)
                    CountManifestItems(source, ids, sourceCounts);
                foreach (var depot in verificationDepots)
                    CountManifestItems(depot.Inventory, ids, receivedCounts);
                var receipt = new CargoReceipt { ManifestChanged = manifestChanged };
                foreach (int id in ids)
                {
                    sourceCounts.TryGetValue(id, out int retained);
                    receivedCounts.TryGetValue(id, out int received);
                    switch (retained > 1 ? CargoDisposition.Ambiguous : ShuttleCargoPolicy.Classify(retained == 1, received))
                    {
                        case CargoDisposition.Delivered:
                            receipt.Delivered++;
                            break;
                        case CargoDisposition.Retained:
                            receipt.Retained++;
                            if (receipt.FirstRetainedId == 0) receipt.FirstRetainedId = id;
                            break;
                        case CargoDisposition.Missing:
                            receipt.Missing++;
                            if (receipt.FirstMissingId == 0) receipt.FirstMissingId = id;
                            break;
                        case CargoDisposition.Ambiguous:
                            receipt.Ambiguous++;
                            if (receipt.FirstAmbiguousId == 0) receipt.FirstAmbiguousId = id;
                            break;
                    }
                }
                return receipt;
            }

            internal void IncludeReservations(Inventory inventory, ShuttleCargoPolicy.StackSpace space)
            {
                foreach (var depot in reservation)
                {
                    if (depot.Inventory != inventory)
                        continue;
                    foreach (var item in depot.Assigned)
                        space.Count(item.Key, item.Value);
                }
            }

            public void Dispose() => Flights.Remove(this);
        }

        internal struct CargoReceipt
        {
            internal int Delivered, Retained, Missing, Ambiguous;
            internal int FirstRetainedId, FirstMissingId, FirstAmbiguousId;
            internal bool ManifestChanged;
            internal bool Confirmed => !ManifestChanged && Retained == 0 && Missing == 0 && Ambiguous == 0;
        }

        internal sealed class Depot
        {
            internal Inventory Inventory { get; }
            internal int GroupHash { get; }
            internal Dictionary<string, int> Assigned { get; } = new Dictionary<string, int>(StringComparer.Ordinal);

            internal Depot(Inventory inventory, int groupHash)
            {
                Inventory = inventory;
                GroupHash = groupHash;
            }
        }

        internal static Flight TryPrepare(MachineRocketBackAndForthInterplanetaryExchange shuttle, Inventory source, out string reason)
        {
            if (!ReadSource(source, out var cargo, out var ids, out reason) ||
                !ReadDepots(shuttle, source, out int planet, out var depots, out reason) ||
                !Plan(cargo, ids, depots, null, out reason))
                return null;
            var flight = new Flight(planet, ids, depots);
            Flights.Add(flight);
            return flight;
        }

        private static bool ReadSource(Inventory source, out Dictionary<int, List<WorldObject>> cargo,
            out HashSet<int> ids, out string reason)
        {
            var items = source?.GetInsideWorldObjects();
            cargo = new Dictionary<int, List<WorldObject>>();
            ids = new HashSet<int>();
            if (items == null || items.Count == 0 || items.Count > CargoLimit)
            {
                reason = "There is no verifiable outbound cargo.";
                return false;
            }
            // The game's bulk transfer scans the source inventory from the last item to the first.
            for (int i = items.Count - 1; i >= 0; i--)
            {
                var item = items[i];
                var group = item?.GetGroup();
                if (group == null || item.GetId() <= 0 || !ids.Add(item.GetId()) || item.GetIsLockedInInventory())
                {
                    reason = "The cargo contains a locked item or an invalid world object.";
                    return false;
                }
                if (!cargo.TryGetValue(group.stableHashCode, out var groupItems))
                    cargo.Add(group.stableHashCode, groupItems = new List<WorldObject>());
                groupItems.Add(item);
            }
            reason = null;
            return true;
        }

        private static bool ReadDepots(MachineRocketBackAndForthInterplanetaryExchange shuttle, Inventory source,
            out int planet, out List<Depot> depots, out string reason)
        {
            var linked = shuttle.GetComponent<LinkedPlanetProxy>();
            planet = linked ? linked.GetLinkedPlanet() : 0;
            depots = new List<Depot>();
            var associated = shuttle.GetComponent<WorldObjectAssociated>();
            var shuttleObject = associated ? associated.GetWorldObject() : null;
            var depotData = DepotType?.GetValue(shuttle) as GroupData;
            var depotGroup = depotData != null ? GroupsHandler.GetGroupViaId(depotData.id) : null;
            var inventories = InventoriesHandler.Instance;
            var world = WorldObjectsHandler.Instance;
            if (planet == 0 || shuttleObject == null || shuttleObject.GetPlanetLinkedHash() != planet ||
                world == null || inventories == null || depotGroup == null)
            {
                reason = "The destination planet or its delivery depots could not be verified.";
                return false;
            }

            var seen = new HashSet<int>();
            foreach (var depot in world.GetAllWorldObjectOfGroup(depotGroup, planet))
            {
                var linkedGroups = depot.GetLinkedGroups();
                if (linkedGroups == null || linkedGroups.Count == 0)
                    continue;
                var group = linkedGroups[0];
                var inventory = inventories.GetInventoryById(depot.GetLinkedInventoryId());
                if (group == null || inventory == null || inventory == source ||
                    !seen.Add(inventory.GetId()) || depots.Count >= DepotLimit)
                {
                    reason = "A configured destination depot has an unavailable or ambiguous inventory.";
                    return false;
                }
                depots.Add(new Depot(inventory, group.stableHashCode));
            }
            if (depots.Count == 0)
            {
                reason = "There are no configured delivery depots on the destination planet.";
                return false;
            }
            reason = null;
            return true;
        }

        private static bool Plan(Dictionary<int, List<WorldObject>> cargo, HashSet<int> ids,
            List<Depot> depots, Flight ignoreReservation, out string reason)
        {
            if (!TryBindStacking())
            {
                reason = "The installed Inventory Stacking build could not report the receiving capacity.";
                return false;
            }
            // Verify the game's native destination order with current space, then with other in-flight cargo reserved.
            if (!FitCargo(cargo, ids, depots, ignoreReservation, includeReservations: false, out reason))
                return false;
            return Flights.Count == 0 ||
                FitCargo(cargo, ids, depots, ignoreReservation, includeReservations: true, out reason);
        }

        private static bool FitCargo(Dictionary<int, List<WorldObject>> cargo, HashSet<int> ids, List<Depot> depots,
            Flight ignoreReservation, bool includeReservations, out string reason)
        {
            var remaining = new Dictionary<int, List<WorldObject>>();
            foreach (var group in cargo)
                remaining.Add(group.Key, new List<WorldObject>(group.Value));
            foreach (var depot in depots)
            {
                depot.Assigned.Clear();
                if (!remaining.TryGetValue(depot.GroupHash, out var items) || items.Count == 0)
                    continue;
                var inventory = depot.Inventory;
                int slots = inventory.GetSize();
                int capacity = maxItemCapacity?.Invoke(inventory) ?? slots;
                if (slots <= 0)
                    continue;
                if (capacity < slots || capacity % slots != 0 || DnaInventory == null || EquipmentInventory == null ||
                    (bool)DnaInventory.GetValue(inventory) || (bool)EquipmentInventory.GetValue(inventory))
                {
                    reason = "A receiving inventory uses unsupported capacity rules.";
                    return false;
                }
                int stackSize = capacity / slots;
                var space = new ShuttleCargoPolicy.StackSpace(slots, stackSize);
                var existing = inventory.GetInsideWorldObjects();
                if (existing.Count > CargoLimit)
                {
                    reason = "The receiving inventory exceeds the verifiable cargo limit.";
                    return false;
                }
                foreach (var item in existing)
                {
                    if (item?.GetGroup() == null || ids.Contains(item.GetId()))
                    {
                        reason = "A receiving inventory contains an invalid or duplicate cargo ID.";
                        return false;
                    }
                    space.Count(Key(item), 1);
                }
                if (includeReservations)
                {
                    foreach (var flight in Flights)
                        if (flight != ignoreReservation)
                            flight.IncludeReservations(inventory, space);
                }
                var stillWaiting = new List<WorldObject>();
                foreach (var item in items)
                {
                    string key = Key(item);
                    if (inventory.GetIsAuthorized(item) && space.TryAdd(key))
                    {
                        depot.Assigned.TryGetValue(key, out int count);
                        depot.Assigned[key] = count + 1;
                    }
                    else
                    {
                        stillWaiting.Add(item);
                    }
                }
                remaining[depot.GroupHash] = stillWaiting;
            }
            foreach (var group in remaining.Values)
            {
                if (group.Count == 0) continue;
                string name = group[0].GetGroup().id;
                reason = $"Destination depots cannot accept all outbound {name}. Waiting for space or a matching depot.";
                return false;
            }
            reason = null;
            return true;
        }

        private static string Key(WorldObject item) => getStackKey?.Invoke(item) ?? item.GetGroup().id;

        private static bool TryBindStacking()
        {
            if (!Chainloader.PluginInfos.TryGetValue(StackingGuid, out var stacking))
            {
                stackingAssembly = null;
                maxItemCapacity = null;
                getStackKey = null;
                return true;
            }
            var assembly = stacking.Instance?.GetType().Assembly;
            if (assembly == null)
                return false;
            if (stackingAssembly != assembly)
            {
                stackingAssembly = assembly;
                var type = assembly.GetType("PlanetCrafterInventoryStacking.InventoryPatches");
                var capacity = type != null ? AccessTools.DeclaredMethod(type, "MaxItemCapacity", new[] { typeof(Inventory) }) : null;
                var key = type != null ? AccessTools.DeclaredMethod(type, "StackKey", new[] { typeof(WorldObject) }) : null;
                maxItemCapacity = capacity != null && capacity.IsStatic && capacity.ReturnType == typeof(int)
                    ? (Func<Inventory, int>)Delegate.CreateDelegate(typeof(Func<Inventory, int>), capacity, false) : null;
                getStackKey = key != null && key.IsStatic && key.ReturnType == typeof(string)
                    ? (Func<WorldObject, string>)Delegate.CreateDelegate(typeof(Func<WorldObject, string>), key, false) : null;
            }
            return maxItemCapacity != null && getStackKey != null;
        }

        private static void CountManifestItems(Inventory inventory, HashSet<int> ids, Dictionary<int, int> counts)
        {
            foreach (var item in inventory.GetInsideWorldObjects())
            {
                if (item == null || !ids.Contains(item.GetId()))
                    continue;
                counts.TryGetValue(item.GetId(), out int count);
                counts[item.GetId()] = count + 1;
            }
        }
    }
}
