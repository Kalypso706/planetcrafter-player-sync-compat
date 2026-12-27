using System;
using System.Collections.Generic;
using System.Reflection;

namespace BepInEx.Bootstrap
{
    internal static class Chainloader
    {
        internal static readonly Dictionary<string, PluginInfo> PluginInfos = new();
    }

    internal sealed class PluginInfo
    {
        internal object Instance { get; init; }
    }
}

namespace HarmonyLib
{
    internal static class AccessTools
    {
        private const BindingFlags Declared = BindingFlags.Public | BindingFlags.NonPublic |
            BindingFlags.Instance | BindingFlags.Static | BindingFlags.DeclaredOnly;

        internal static FieldInfo Field(Type type, string name) => type.GetField(name, Declared);
        internal static MethodInfo DeclaredMethod(Type type, string name, Type[] parameters)
            => type.GetMethod(name, Declared, null, parameters, null);
    }
}

namespace SpaceCraft
{
    internal sealed class Group
    {
        internal readonly string id;
        internal readonly int stableHashCode;

        internal Group(string id, int stableHashCode)
        {
            this.id = id;
            this.stableHashCode = stableHashCode;
        }
    }

    internal sealed class GroupData
    {
        internal readonly string id;
        internal GroupData(string id) => this.id = id;
    }

    internal static class GroupsHandler
    {
        internal static Group Depot { get; set; }
        internal static Group GetGroupViaId(string id) => Depot.id == id ? Depot : null;
    }

    internal sealed class WorldObject
    {
        private readonly int id;
        private readonly Group group;
        internal bool Locked { get; set; }
        internal string StackKey { get; set; }
        internal int Planet { get; set; }
        internal int LinkedInventory { get; set; }
        internal List<Group> LinkedGroups { get; } = new();

        internal WorldObject(int id, Group group)
        {
            this.id = id;
            this.group = group;
            StackKey = group.id;
        }

        internal int GetId() => id;
        internal Group GetGroup() => group;
        internal bool GetIsLockedInInventory() => Locked;
        internal int GetPlanetLinkedHash() => Planet;
        internal int GetLinkedInventoryId() => LinkedInventory;
        internal List<Group> GetLinkedGroups() => LinkedGroups;
    }

    internal sealed class Inventory
    {
        // The implementation checks these fields before using a normal depot's capacity.
        private bool _isDnaInventory;
        private bool _isEquipment;
        private readonly int id;
        internal int Size { get; set; }
        internal int StackSize { get; set; } = 1;
        internal Predicate<WorldObject> Allows { get; set; } = _ => true;
        internal List<WorldObject> Items { get; } = new();
        internal bool DnaInventory { get => _isDnaInventory; set => _isDnaInventory = value; }
        internal bool EquipmentInventory { get => _isEquipment; set => _isEquipment = value; }

        internal Inventory(int id, int size)
        {
            this.id = id;
            Size = size;
        }

        internal int GetId() => id;
        internal int GetSize() => Size;
        internal bool GetIsAuthorized(WorldObject item) => Allows(item);
        internal bool ContainWorldObject(WorldObject item) => Items.Contains(item);
        internal List<WorldObject> GetInsideWorldObjects() => Items;
    }

    internal sealed class MachineRocketBackAndForthInterplanetaryExchange
    {
        private readonly GroupData _interplanetaryDeliveryDepot;
        private readonly Dictionary<Type, object> components = new();

        internal MachineRocketBackAndForthInterplanetaryExchange(GroupData depot, LinkedPlanetProxy link, WorldObjectAssociated associated)
        {
            _interplanetaryDeliveryDepot = depot;
            components.Add(typeof(LinkedPlanetProxy), link);
            components.Add(typeof(WorldObjectAssociated), associated);
        }

        internal string DepotGroupId => _interplanetaryDeliveryDepot.id;
        internal T GetComponent<T>() where T : class => components.GetValueOrDefault(typeof(T)) as T;
    }

    internal sealed class LinkedPlanetProxy
    {
        internal int Planet { get; set; }
        internal int GetLinkedPlanet() => Planet;
        public static implicit operator bool(LinkedPlanetProxy proxy) => proxy != null;
    }

    internal sealed class WorldObjectAssociated
    {
        internal WorldObject WorldObject { get; set; }
        internal WorldObject GetWorldObject() => WorldObject;
        public static implicit operator bool(WorldObjectAssociated associated) => associated != null;
    }

    internal sealed class WorldObjectsHandler
    {
        internal static WorldObjectsHandler Instance { get; set; } = new();
        internal List<(Group Group, int Planet, WorldObject Depot)> Depots { get; } = new();

        internal IEnumerable<WorldObject> GetAllWorldObjectOfGroup(Group group, int planet)
        {
            foreach (var entry in Depots)
            {
                if (entry.Group == group && entry.Planet == planet)
                    yield return entry.Depot;
            }
        }
    }

    internal sealed class InventoriesHandler
    {
        internal static InventoriesHandler Instance { get; set; } = new();
        internal Dictionary<int, Inventory> Inventories { get; } = new();
        internal Inventory GetInventoryById(int id) => Inventories.GetValueOrDefault(id);
    }
}

namespace PlanetCrafterInventoryStacking
{
    using SpaceCraft;

    // These signatures stand in for the two optional Inventory Stacking helpers.
    internal static class InventoryPatches
    {
        private static int MaxItemCapacity(Inventory inventory) => inventory.Size * inventory.StackSize;
        private static string StackKey(WorldObject item) => item.StackKey;
    }
}
