using System;
using System.Linq;
using Mono.Cecil;

/// <summary>
/// Checks the shipped DLLs without starting Unity or running third-party code.
/// </summary>
internal static class GameContract
{
    private const string Void = "System.Void";
    private const string Bool = "System.Boolean";
    private const string Int = "System.Int32";
    private const string Inventory = "SpaceCraft.Inventory";
    private const string WorldObject = "SpaceCraft.WorldObject";

    internal static void VerifyGame(string assemblyPath, Action<bool, string> require)
    {
        using var assembly = AssemblyDefinition.ReadAssembly(assemblyPath);
        var nativeRocket = Type(assembly, "SpaceCraft.MachineRocketBackAndForth");
        var exchange = Type(assembly, "SpaceCraft.MachineRocketBackAndForthInterplanetaryExchange");
        require(exchange.BaseType?.FullName == nativeRocket.FullName, "The exchange shuttle still uses the native rocket base.");

        Method(nativeRocket, "OnEnable", Void, require);
        Method(nativeRocket, "OnDestroy", Void, require);
        Method(nativeRocket, "SetInventoryRocketBackAndForth", Void, require, Inventory);
        Method(nativeRocket, "IsRocketOnSite", Bool, require);
        Method(nativeRocket, "SendBackAndForthRocket", Void, require);
        Method(nativeRocket, "SendRocketBackAndForthFromProxy", Bool, require);
        var inventoryChanged = Method(nativeRocket, "OnRocketBackAndForthInventoryModified", Void, require, WorldObject, Bool);
        require(CallIndex(inventoryChanged, Inventory, "IsFull") >= 0, "The native inventory-change hook still tests fullness.");
        require(CallIndex(inventoryChanged, nativeRocket.FullName, "SendBackAndForthRocket") >= 0, "The native inventory-change hook still dispatches the rocket.");

        Method(exchange, "ProcessRocketLanded", Void, require);
        var delivery = Method(exchange, "ProcessRocketTask", Void, require);
        require(exchange.Fields.Any(f => f.Name == "_interplanetaryDeliveryDepot" && f.FieldType.FullName == "SpaceCraft.GroupData"),
            "The exchange shuttle still has its configured delivery depot group.");
        require(nativeRocket.Fields.Any(f => f.Name == "_inventory" && f.FieldType.FullName == Inventory),
            "The rocket still exposes its assigned inventory to the patch.");
        require(CallIndex(delivery, "SpaceCraft.WorldObjectsHandler", "GetAllWorldObjectOfGroup") >= 0,
            "The exchange task still looks up remote depots.");
        int outbound = CallIndex(delivery, "SpaceCraft.InventoriesHandler", "TransferAllSameGroup");
        int inbound = CallIndex(delivery, "SpaceCraft.LogisticInterplanetaryManager", "TransferGroups");
        require(outbound >= 0 && inbound > outbound, "The exchange task still unloads before fetching return orders.");

        var inventories = Type(assembly, "SpaceCraft.InventoriesHandler");
        var nativeTransfer = Method(inventories, "TransferAllSameGroup", Void, require, Inventory, Inventory, "SpaceCraft.Group");
        require(CallIndex(nativeTransfer, inventories.FullName, "TransferAllSameGroupServerRpc") >= 0,
            "The native move still enters the game's transfer RPC.");
        var transfer = Method(inventories, "TransferAllSameGroupServerRpc", Void, require, Int, Int, Int, "Unity.Netcode.RpcParams");
        int lockCheck = CallIndex(transfer, WorldObject, "GetIsLockedInInventory");
        int add = CallIndex(transfer, Inventory, "AddItem");
        int remove = CallIndex(transfer, Inventory, "RemoveItem");
        require(lockCheck >= 0 && add > lockCheck && remove > add,
            "The native transfer still checks lock state and adds before removing cargo from the source.");

        var inventory = Type(assembly, Inventory);
        Method(inventory, "GetSize", Int, require);
        Method(inventory, "GetIsAuthorized", Bool, require, WorldObject);
        Method(Type(assembly, "SpaceCraft.LinkedPlanetProxy"), "GetLinkedPlanet", Int, require);
        Method(Type(assembly, "SpaceCraft.SettingProxy"), "GetSetting", Int, require);
    }

    internal static void VerifyStacking(string assemblyPath, Action<bool, string> require)
    {
        using var assembly = AssemblyDefinition.ReadAssembly(assemblyPath);
        var patches = Type(assembly, "PlanetCrafterInventoryStacking.InventoryPatches");
        var stackKey = Method(patches, "StackKey", "System.String", require, WorldObject);
        var maxCapacity = Method(patches, "MaxItemCapacity", Int, require, Inventory);
        var isFull = Method(patches, "Prefix_IsFull", Bool, require, Inventory, Bool + "&");
        require(stackKey.IsStatic && maxCapacity.IsStatic && isFull.IsStatic, "Stacking still uses static inventory helpers.");
    }

    private static TypeDefinition Type(AssemblyDefinition assembly, string name)
        => assembly.MainModule.GetType(name) ?? throw new InvalidOperationException("Missing installed type " + name);

    private static MethodDefinition Method(TypeDefinition type, string name, string returns, Action<bool, string> require, params string[] parameters)
    {
        var method = type.Methods.SingleOrDefault(m =>
            m.Name == name && m.ReturnType.FullName == returns &&
            m.Parameters.Select(p => p.ParameterType.FullName).SequenceEqual(parameters));
        require(method != null && method.HasBody, $"Missing method or implementation {type.FullName}.{name}({string.Join(", ", parameters)}).");
        return method;
    }

    private static int CallIndex(MethodDefinition method, string declaringType, string name)
    {
        for (int index = 0; index < method.Body.Instructions.Count; index++)
        {
            if (method.Body.Instructions[index].Operand is MethodReference called
                && called.DeclaringType.FullName == declaringType
                && called.Name == name)
                return index;
        }
        return -1;
    }
}
