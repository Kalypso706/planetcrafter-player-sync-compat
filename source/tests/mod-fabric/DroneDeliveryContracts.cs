using System.Security.Cryptography;
using Mono.Cecil;
using Mono.Cecil.Cil;

// These checks read the reviewed assemblies through Cecil. They do not load the game or apply hooks.
internal static class DroneDeliveryContracts
{
    private const string ArchitectDigest = "6c4db6b9c96af981871b3f7360f69808a9cbd6ee562f3e9646ab071d2cbe8d59";
    private const string Updater = "ARCHITECT.MoveObject.MoveObjectUpdater";
    private const string Closure = Updater + "/<>c__DisplayClass22_0";
    private const string ProceedClosure = Updater + "/<>c__DisplayClass22_4";
    private const string Pickup = "<PickUpResolved>g__";
    private const string World = "SpaceCraft.WorldObject";
    private const string Inventory = "SpaceCraft.Inventory";
    private const string Worlds = "SpaceCraft.WorldObjectsHandler";
    private const string Inventories = "SpaceCraft.InventoriesHandler";
    private const string Manager = "SpaceCraft.LogisticManager";
    private const string Task = "SpaceCraft.LogisticTask";
    private const string Drone = "SpaceCraft.Drone";
    private const string State = "SpaceCraft.LogisticData/TaskState";
    private const string Crafter = "SpaceCraft.MachineAutoCrafter";
    private const string Group = "SpaceCraft.Group";
    private const string Void = "System.Void";
    private const string Bool = "System.Boolean";
    private const string Int = "System.Int32";
    private const string Str = "System.String";
    private const string Dictionary = "System.Collections.Generic.Dictionary`2";
    private const string InventoryMap = Dictionary + "<" + Int + "," + Inventory + ">";
    private const string WorldMap = Dictionary + "<" + Int + "," + World + ">";
    private const string TaskMap = Dictionary + "<" + Int + "," + Task + ">";
    private const string Groups = "System.Collections.Generic.List`1<" + Group + ">";
    private const string Items = "System.Collections.Generic.List`1<" + World + ">";
    private const string ReadOnlyItems = "System.Collections.ObjectModel.ReadOnlyCollection`1<" + World + ">";

    internal static bool Check(string architectPath, string gamePath)
    {
        using var source = File.OpenRead(architectPath);
        if (source.Length <= 0 || source.Length > 16 * 1024 * 1024)
        {
            Console.WriteLine("FAIL metadata: ARCHITECT is outside the supported assembly size.");
            return false;
        }
        var image = new byte[source.Length];
        source.ReadExactly(image);
        using var snapshot = new MemoryStream(image, writable: false);
        using var mod = ModuleDefinition.ReadModule(snapshot);
        using var game = ModuleDefinition.ReadModule(gamePath);

        var checks = new (string Name, bool Passed)[]
        {
            ("ARCHITECT identity", source.ReadByte() == -1 && ReviewedArchitect(mod, image)),
            ("game identity", game.Assembly.Name.Name == "Assembly-CSharp" &&
                game.Mvid == new Guid("40300496-8ff8-4d16-bb4a-13de1143f7b8")),
            ("final crate-move continuation", VerifyContinueGrab(mod)),
            ("crate recreation after destruction", VerifyProceedGrab(mod)),
            ("native cancellation and player notice", VerifyAbortGrab(mod)),
            ("live inventory and world lookup", VerifyLookups(game)),
            ("task endpoints and native fleet", VerifyLogisticsAccessors(game)),
            ("task states and Done side effect", VerifyTaskState(game)),
            ("inventory removal invalidates matching tasks", VerifyInventoryRemoval(game)),
            ("remaining first cargo destroyed before reassignment", VerifyDroneEnding(game)),
            ("server destruction removes cargo and registry entry", VerifyWorldDestruction(game)),
            ("auto-crafter creative, missing and normal branches", VerifyCraftBranches(game)),
            ("auto-crafter selection and inventory output", VerifyCraftSelection(game))
        };
        bool metadata = Report("Assembly contracts", checks);
        bool model = Report("Illustrative ingredient model", ModelExamples());
        return metadata && model;
    }

    private static bool ReviewedArchitect(ModuleDefinition mod, byte[] image) =>
        mod.Assembly.Name.Name == "ARCHITECT" &&
        mod.Mvid == new Guid("cc511196-72f9-46f8-83cb-6a365d38a51a") &&
        Convert.ToHexString(SHA256.HashData(image)).Equals(ArchitectDigest, StringComparison.OrdinalIgnoreCase) &&
        mod.GetType("ARCHITECT.Plugin")?.CustomAttributes.Any(attribute =>
            attribute.AttributeType.FullName == "BepInEx.BepInPlugin" &&
            Scanner.ReadArguments(attribute) is [string guid, _, string version] &&
            guid == "davemuziek.planetcrafter.architect" && version == "1.6.2") == true;

    private static bool VerifyContinueGrab(ModuleDefinition mod)
    {
        var body = Method(mod, Closure, Pickup + "ContinueGrab|4", Void, false);
        return body is { IsAssembly: true, Body.CodeSize: 656 } &&
            FieldAt(body, 0x00e, OpCodes.Ldfld, Closure, "anchor", "UnityEngine.GameObject") &&
            FieldAt(body, 0x119, OpCodes.Ldfld, Closure, "wo", World) &&
            FieldAt(body, 0x16c, OpCodes.Ldfld, Closure, "savedItems", Items) &&
            FieldAt(body, 0x188, OpCodes.Ldfld, Closure, "sourceInv", Inventory) &&
            MemberField(mod, Closure, "savedLogistics", "System.Nullable`1<ARCHITECT.MoveObject.LogisticsSnapshot>") &&
            CallAt(body, 0x26b, "ARCHITECT.MP.InvNet", "Remove", Void, World, Inventory, Bool,
                "System.Action`1<System.Boolean>") &&
            CallAt(body, 0x28a, ProceedClosure, Pickup + "ProceedGrab|9", Void) &&
            body.Body.Instructions.Count(instruction => Calls(instruction, "ARCHITECT.MP.InvNet", "Remove")) == 1;
    }

    private static bool VerifyProceedGrab(ModuleDefinition mod)
    {
        var body = Method(mod, ProceedClosure, Pickup + "ProceedGrab|9", Void, false);
        return body is { Body.CodeSize: 389 } &&
            CallAt(body, 0x11, Worlds, "DestroyWorldObject", Void, World, Bool) &&
            CallAt(body, 0x37, "SpaceCraft.PlayerBuilder", "SetNewGhost", Bool, Group, World);
    }

    private static bool VerifyAbortGrab(ModuleDefinition mod)
    {
        var body = Method(mod, Updater, Pickup + "AbortGrab|22_3", Void, true, Str, Str);
        return body is { IsAssembly: true, Body.CodeSize: 82 } &&
            At(body, 0x00)?.OpCode == OpCodes.Ldc_I4_0 &&
            FieldAt(body, 0x01, OpCodes.Stsfld, Updater, "_grabInProgress", Bool) &&
            FieldAt(body, 0x06, OpCodes.Ldsfld, Updater, "_grabToken", Int) &&
            At(body, 0x0b)?.OpCode == OpCodes.Ldc_I4_1 &&
            At(body, 0x0c)?.OpCode == OpCodes.Add &&
            FieldAt(body, 0x0d, OpCodes.Stsfld, Updater, "_grabToken", Int) &&
            At(body, 0x3b) is { Operand: 3f } wait && wait.OpCode == OpCodes.Ldc_R4 &&
            CallAt(body, 0x4c, "SpaceCraft.InformationsDisplayer", "AddInformation", Void,
                "System.Single", Str, "SpaceCraft.DataConfig/UiInformationsType", "UnityEngine.Sprite") &&
            body.Body.Instructions.All(instruction => instruction.Operand is not MethodReference call ||
                call.DeclaringType.FullName is "System.String" or "BepInEx.Logging.ManualLogSource" or
                    "SpaceCraft.Managers" or "SpaceCraft.DisplayersHandler" or "SpaceCraft.InformationsDisplayer");
    }

    private static bool VerifyLookups(ModuleDefinition game)
    {
        var inventoryReader = Method(game, Inventories, "GetInventoryById", Inventory, false, Int);
        var worldReader = Method(game, Worlds, "GetWorldObjectViaId", World, false, Int);
        return MemberField(game, Inventories, "Instance", Inventories, true) &&
            MemberField(game, Worlds, "Instance", Worlds, true) &&
            Lookup(inventoryReader, Inventories, "_allWorldInventories", InventoryMap) &&
            Lookup(worldReader, Worlds, "_allWorldObjects", WorldMap) &&
            Getter(game, World, "GetDontSaveMe", "_dontSaveMe", Bool) &&
            Getter(game, World, "GetLinkedInventoryId", "_linkedInventoryId", Int) &&
            Getter(game, World, "GetSecondaryInventoriesId", "_secondaryInventoriesId",
                "System.Collections.Generic.List`1<System.Int32>");
    }

    private static bool Lookup(MethodDefinition? body, string owner, string field, string map) =>
        body is { IsPublic: true, Body.CodeSize: 20 } &&
        FieldAt(body, 0x01, OpCodes.Ldfld, owner, field, map) &&
        Calls(At(body, 0x09), map, "TryGetValue") &&
        BranchAt(body, 0x0e, OpCodes.Brfalse_S, 0x12) && At(body, 0x12)?.OpCode == OpCodes.Ldnull;

    private static bool VerifyLogisticsAccessors(ModuleDefinition game) =>
        Getter(game, Manager, "GetAllCurrentTasks", "_allLogisticTasks", TaskMap) &&
        MemberField(game, Manager, "_droneFleet", "System.Collections.Generic.HashSet`1<" + Drone + ">") &&
        Getter(game, Task, "GetSupplyInventory", "supplyInventory", Inventory) &&
        Getter(game, Task, "GetDemandInventory", "demandInventory", Inventory) &&
        Getter(game, Task, "GetSupplyInventoryWorldObject", "supplyInventoryWorldObject", World) &&
        Getter(game, Task, "GetDemandInventoryWorldObject", "demandInventoryWorldObject", World) &&
        Getter(game, Task, "GetWorldObjectToMove", "worldObjectToMove", World) &&
        Getter(game, Inventory, "GetLogisticEntity", "_logisticEntity", "SpaceCraft.LogisticEntity") &&
        Getter(game, Drone, "GetDroneInventory", "_droneInventory", Inventory) &&
        Getter(game, Drone, "GetLogisticTask", "_logisticTask", Task);

    private static bool VerifyTaskState(ModuleDefinition game)
    {
        var names = new[] { "NotAttributed", "ToSupply", "ToDemand", "Loading", "Unloading", "Done" };
        var state = game.GetType("SpaceCraft.LogisticData")?.NestedTypes.SingleOrDefault(type => type.Name == "TaskState");
        var setter = Method(game, Task, "SetTaskState", Void, false, State);
        return state is { IsEnum: true } &&
            names.Select((name, value) => state.Fields.Any(field =>
                field is { IsStatic: true, IsLiteral: true, HasConstant: true } &&
                field.Name == name && Equals(field.Constant, value))).All(found => found) &&
            Getter(game, Task, "GetTaskState", "taskState", State) &&
            setter is { IsPublic: true, Body.CodeSize: 77 } &&
            FieldAt(setter, 0x02, OpCodes.Stfld, Task, "taskState", State) &&
            At(setter, 0x0d)?.OpCode == OpCodes.Ldc_I4_5 &&
            BranchAt(setter, 0x0e, OpCodes.Bne_Un_S, 0x28) &&
            CallAt(setter, 0x23, "SpaceCraft.LogisticEntity", "set_waitingDemandSlots", Void, Int);
    }

    private static bool VerifyInventoryRemoval(ModuleDefinition game)
    {
        var destroy = Method(game, Inventories, "DestroyInventory", Void, false, Int, Bool);
        var remove = Method(game, Manager, "RemoveInventoryFromLogistics", Void, false, Inventory);
        return destroy is { Body.CodeSize: 65 } && remove is { Body.CodeSize: 147 } &&
            Calls(At(destroy, 0x17), InventoryMap, "Remove") &&
            CallAt(destroy, 0x34, Manager, "RemoveInventoryFromLogistics", Void, Inventory) &&
            CallAt(remove, 0x37, Task, "GetDemandInventory", Inventory) &&
            BranchAt(remove, 0x3d, OpCodes.Bne_Un_S, 0x4e) &&
            At(remove, 0x46)?.OpCode == OpCodes.Ldc_I4_5 &&
            CallAt(remove, 0x47, Task, "SetTaskState", Void, State) &&
            CallAt(remove, 0x55, Task, "GetSupplyInventory", Inventory) &&
            BranchAt(remove, 0x5b, OpCodes.Bne_Un_S, 0x79) &&
            CallAt(remove, 0x64, Task, "GetTaskState", State) &&
            At(remove, 0x69)?.OpCode == OpCodes.Ldc_I4_1 &&
            BranchAt(remove, 0x6a, OpCodes.Bne_Un_S, 0x79) &&
            CallAt(remove, 0x74, Task, "SetTaskState", Void, State);
    }

    private static bool VerifyDroneEnding(ModuleDefinition game)
    {
        var end = Method(game, Drone, "EndAssignement", Void, false);
        return end is { IsPrivate: true, Body.CodeSize: 126 } &&
            FieldAt(end, 0x01, OpCodes.Ldfld, Drone, "_droneInventory", Inventory) &&
            Calls(At(end, 0x0b), ReadOnlyItems, "get_Count") &&
            BranchAt(end, 0x11, OpCodes.Ble_S, 0x31) &&
            CallAt(end, 0x19, Inventory, "GetInsideWorldObjects", ReadOnlyItems) &&
            At(end, 0x1e)?.OpCode == OpCodes.Ldc_I4_0 &&
            Calls(At(end, 0x1f), ReadOnlyItems, "get_Item") &&
            FieldAt(end, 0x25, OpCodes.Ldsfld, Worlds, "Instance", Worlds) &&
            At(end, 0x2a)?.OpCode == OpCodes.Ldloc_0 && At(end, 0x2b)?.OpCode == OpCodes.Ldc_I4_0 &&
            CallAt(end, 0x2c, Worlds, "DestroyWorldObject", Void, World, Bool) &&
            At(end, 0x3f)?.OpCode == OpCodes.Ldc_I4_5 &&
            CallAt(end, 0x40, Task, "SetTaskState", Void, State) &&
            CallAt(end, 0x58, Manager, "GetANonAttributedTask", Task, Int);
    }

    private static bool VerifyWorldDestruction(ModuleDefinition game)
    {
        var body = Method(game, Worlds, "DestroyWorldObject", Void, false, World, Bool);
        return body is { IsPublic: true, Body.CodeSize: 425 } &&
            CallAt(body, 0x0f, "Unity.Netcode.NetworkBehaviour", "get_IsServer", Bool) &&
            BranchAt(body, 0x14, OpCodes.Brtrue_S, 0x24) &&
            CallAt(body, 0x1e, Worlds, "DestroyWorldObjectServerRpc", Void, Int, Bool) &&
            CallAt(body, 0x2a, Inventories, "RemoveFromInventoryWhenDeleted", Void, World) &&
            CallAt(body, 0x35, "SpaceCraft.WorldObjectsIdHandler", "IsWorldObjectFromScene", Bool, Int) &&
            BranchAt(body, 0x3a, OpCodes.Brtrue, 0x1a8) &&
            FieldAt(body, 0x40, OpCodes.Ldfld, Worlds, "_allWorldObjects", WorldMap) &&
            Calls(At(body, 0x4b), WorldMap, "Remove") &&
            BranchAt(body, 0x50, OpCodes.Brfalse, 0x1a8) &&
            CallAt(body, 0x70, World, "GetDontSaveMe", Bool) &&
            CallAt(body, 0x160, Inventories, "DestroyInventory", Void, Int, Bool) &&
            CallAt(body, 0x18a, Inventories, "DestroyInventory", Void, Int, Bool);
    }

    private static bool VerifyCraftBranches(ModuleDefinition game)
    {
        var body = Method(game, Crafter, "CraftIfPossible", Void, false, Group);
        return body is { Body.CodeSize: 433 } &&
            CallAt(body, 0x0a, "SpaceCraft.JsonableGameState", "GetFreeCraft", Bool) &&
            BranchAt(body, 0x11, OpCodes.Brtrue, 0xd7) &&
            BranchAt(body, 0xd8, OpCodes.Brtrue_S, 0xe9) &&
            FieldAt(body, 0xda, OpCodes.Ldsfld, Crafter, "_recipeCopy", Groups) &&
            Calls(At(body, 0xdf), Groups, "get_Count") &&
            BranchAt(body, 0xe4, OpCodes.Brtrue, 0x1b0) && At(body, 0x1b0)?.OpCode == OpCodes.Ret;
    }

    private static bool VerifyCraftSelection(ModuleDefinition game)
    {
        var body = Method(game, Crafter, "CraftIfPossible", Void, false, Group);
        return body is { Body.CodeSize: 433 } &&
            CallAt(body, 0x1c, "SpaceCraft.Recipe", "GetIngredientsGroupInRecipe", Groups) &&
            Calls(At(body, 0x41), Groups, "Add") &&
            FieldAt(body, 0x5f, OpCodes.Ldsfld, Crafter, "_worldObjectsRecipe", Items) &&
            Calls(At(body, 0x64), Items, "Clear") &&
            FieldAt(body, 0x69, OpCodes.Ldsfld, Crafter, "_worldObjectsInRange",
                "System.Collections.Generic.HashSet`1<" + World + ">") &&
            Calls(At(body, 0x8b), Groups, "Contains") && BranchAt(body, 0x90, OpCodes.Brfalse_S, 0xbe) &&
            Calls(At(body, 0x9e), Groups, "Remove") && Calls(At(body, 0xab), Items, "Add") &&
            Calls(At(body, 0xb5), Groups, "get_Count") && BranchAt(body, 0xba, OpCodes.Brtrue_S, 0xbe) &&
            BranchAt(body, 0xbc, OpCodes.Leave_S, 0xd7) &&
            FieldAt(body, 0xee, OpCodes.Ldsfld, Crafter, "_worldObjectsRecipeRO", ReadOnlyItems) &&
            CallAt(body, 0xf4, Worlds, "DestroyWorldObjects", Void, ReadOnlyItems, Bool) &&
            FieldAt(body, 0x181, OpCodes.Ldfld, Crafter, "_autoCrafterInventory", Inventory) &&
            CallAt(body, 0x187, Inventories, "AddItemToInventory", Void, Group, Inventory,
                "System.Action`2<System.Boolean,System.Int32>");
    }

    // Each example starts with a fresh selection buffer. These cases model selection and intended
    // inventory output only. A live delivery, forced despawn, failed output, or mode switch is outside the model.
    private static (string, bool)[] ModelExamples()
    {
        var ice1 = new Item("ice1", "ice");
        var ice2 = new Item("ice2", "ice");
        var ice3 = new Item("ice3", "ice");
        var iron = new Item("iron1", "iron");
        var cobalt = new Item("cobalt1", "cobalt");
        return
        [
            ("normal one-ingredient output", Example(false, ["ice"], [ice1], true, ice1)),
            ("missing ingredient", Example(false, ["ice"], [iron], false)),
            ("missing second ingredient retains first", Example(false, ["ice", "iron"], [ice1], false)),
            ("duplicate slot requires two objects", Example(false, ["ice", "ice"], [ice1], false)),
            ("same object seen twice cannot fill two slots", Example(false, ["ice", "ice"], [ice1, ice1], false)),
            ("duplicate slots filled by distinct objects", Example(false, ["ice", "ice"], [ice1, ice2], true, ice1, ice2)),
            ("extras left in range", Example(false, ["ice", "ice", "iron"], [cobalt, ice1, ice2, ice3, iron],
                true, ice1, ice2, iron)),
            ("creative retains present ingredients", Example(true, ["ice"], [ice1], true)),
            ("creative permits absent ingredients", Example(true, ["ice", "ice"], [], true))
        ];
    }

    private sealed record Item(string Identity, string Material);

    private static bool Example(bool freeCraft, string[] recipe, Item[] inRange, bool output, params Item[] consumed)
    {
        var result = ModelCraft(freeCraft, recipe, inRange);
        return result.Output == output && result.Consumed.SequenceEqual(consumed);
    }

    private static (bool Output, Item[] Consumed) ModelCraft(bool freeCraft, string[] recipe, Item[] inRange)
    {
        if (freeCraft)
            return (true, []);

        var remaining = recipe.ToList();
        var selected = new List<Item>();
        foreach (var item in inRange.DistinctBy(item => item.Identity))
        {
            if (remaining.Remove(item.Material))
                selected.Add(item);
            if (remaining.Count == 0)
                break;
        }
        return remaining.Count == 0 ? (true, selected.ToArray()) : (false, []);
    }

    private static bool Report(string label, (string Name, bool Passed)[] checks)
    {
        foreach (var check in checks)
            Console.WriteLine($"{(check.Passed ? "PASS" : "FAIL")} {check.Name}");
        int passed = checks.Count(check => check.Passed);
        Console.WriteLine($"{label}: {passed}/{checks.Length} passed.");
        return passed == checks.Length;
    }

    private static MethodDefinition? Method(ModuleDefinition module, string type, string name, string result,
        bool isStatic, params string[] arguments) =>
        module.GetType(type)?.Methods.SingleOrDefault(method => method.Name == name && method.HasBody &&
            method.IsStatic == isStatic && Signature(method, result, arguments));

    private static bool Signature(MethodReference method, string result, string[] arguments) =>
        method.ReturnType.FullName == result &&
        method.Parameters.Select(parameter => parameter.ParameterType.FullName).SequenceEqual(arguments);

    private static Instruction? At(MethodDefinition body, int offset) =>
        body.Body.Instructions.SingleOrDefault(instruction => instruction.Offset == offset);

    private static bool Calls(Instruction? instruction, string owner, string method) =>
        instruction is { Operand: MethodReference call } &&
        (instruction.OpCode == OpCodes.Call || instruction.OpCode == OpCodes.Callvirt) &&
        call.DeclaringType.FullName == owner && call.Name == method;

    private static bool CallAt(MethodDefinition body, int offset, string owner, string method, string result,
        params string[] arguments)
    {
        var instruction = At(body, offset);
        return Calls(instruction, owner, method) && instruction?.Operand is MethodReference call &&
            Signature(call, result, arguments);
    }

    private static bool BranchAt(MethodDefinition body, int offset, OpCode code, int target) =>
        At(body, offset) is { Operand: Instruction destination } instruction &&
        instruction.OpCode == code && destination.Offset == target;

    private static bool FieldAt(MethodDefinition body, int offset, OpCode code, string owner, string name, string type) =>
        At(body, offset) is { Operand: FieldReference field } instruction && instruction.OpCode == code &&
        field.DeclaringType.FullName == owner && field.Name == name && field.FieldType.FullName == type;

    private static bool MemberField(ModuleDefinition module, string owner, string name, string type,
        bool isStatic = false) =>
        module.GetType(owner)?.Fields.Any(field =>
            field.Name == name && field.FieldType.FullName == type && field.IsStatic == isStatic) == true;

    private static bool Getter(ModuleDefinition module, string owner, string name, string field, string type)
    {
        var method = Method(module, owner, name, type, false);
        return method is { IsPublic: true, Body.CodeSize: 7 } &&
            FieldAt(method, 0x01, OpCodes.Ldfld, owner, field, type);
    }
}
