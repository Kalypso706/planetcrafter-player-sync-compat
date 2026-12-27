using System.Security.Cryptography;
using Mono.Cecil;
using Mono.Cecil.Cil;
using PlanetCrafterPlayerSync;

// Compare controlled inputs with the exact code linked into the game plugin.
// The scanner neither invokes another mod nor installs Harmony patches.
internal static class PolicyExamples
{
    public static object Evaluate() => new
    {
        craft = CollisionPolicy.Craft(true, true, true, true, true),
        craftRemoteOff = CollisionPolicy.Craft(true, true, true, true, false),
        shared = CollisionPolicy.Stash(true, true, true, true, 1, 1),
        separate = CollisionPolicy.Stash(true, true, true, true, 1, 2),
        small = CollisionPolicy.GridScale(true, true, 35, 0.75f),
        large = CollisionPolicy.GridScale(true, true, 36, 0.75f),
    };

    // Read method and field metadata without loading or executing either assembly.
    internal static bool CheckInventoryWatchdog(string modPath, string gamePath)
    {
        const string queueType = "System.Collections.Generic.Queue`1<System.Action`1<System.Boolean>>";
        using var mod = ModuleDefinition.ReadModule(modPath);
        using var game = ModuleDefinition.ReadModule(gamePath);
        var plugin = mod.GetType("PlanetCrafterInventoryStacking.Plugin");
        var header = plugin?.CustomAttributes.SingleOrDefault(a => a.AttributeType.FullName == "BepInEx.BepInPlugin");
        var identity = header == null ? Array.Empty<object?>() : Scanner.ReadArguments(header);
        if (identity.Length != 3 || !Equals(identity[0], "com.frozenshtoldts.inventorystacking") || !Equals(identity[2], "2.0.7"))
            return false;

        var handler = game.GetType("SpaceCraft.InventoriesHandler");
        var queue = handler?.Fields.SingleOrDefault(f => f.Name == "_callbackAddOrRemoveQueue");
        var instance = handler?.Fields.SingleOrDefault(f => f.Name == "Instance");
        if (queue == null || queue.IsStatic || queue.FieldType.FullName != queueType ||
            instance == null || !instance.IsStatic || instance.FieldType.FullName != handler!.FullName)
            return false;

        var patches = mod.GetType("PlanetCrafterInventoryStacking.InventoryPatches");
        var providerQueue = patches?.Fields.SingleOrDefault(f => f.Name == "FiCallbackAddOrRemoveQueue");
        var timer = patches?.Fields.SingleOrDefault(f => f.Name == "_secondsSinceQueueEmpty");
        var watchdog = patches?.Methods.SingleOrDefault(m => m.Name == "CheckInventoryQueueWatchdog" && !m.HasParameters);
        var refresh = patches?.Methods.SingleOrDefault(m => m.Name == "RefreshCurrentlyOpenInventoryDisplay" && !m.HasParameters);
        if (providerQueue == null || !providerQueue.IsStatic || providerQueue.FieldType.FullName != "System.Reflection.FieldInfo" ||
            timer == null || !timer.IsStatic || timer.FieldType.FullName != "System.Single" ||
            watchdog == null || !watchdog.IsPrivate || !watchdog.IsStatic || !watchdog.HasBody ||
            watchdog.ReturnType.MetadataType != MetadataType.Void ||
            refresh == null || !refresh.IsStatic || refresh.ReturnType.MetadataType != MetadataType.Void)
            return false;

        var initializer = patches!.Methods.SingleOrDefault(m => m.Name == ".cctor" && m.HasBody);
        var store = initializer?.Body.Instructions.SingleOrDefault(i =>
            i.OpCode == OpCodes.Stsfld && i.Operand is FieldReference field && field.FullName == providerQueue.FullName);
        var fieldLookup = store?.Previous;
        var fieldName = fieldLookup?.Previous?.Previous;
        var typeToken = fieldName?.Previous?.Previous;
        if (fieldLookup?.OpCode != OpCodes.Callvirt ||
            fieldLookup.Operand is not MethodReference lookup || lookup.DeclaringType.FullName != "System.Type" || lookup.Name != "GetField" ||
            fieldName?.OpCode != OpCodes.Ldstr || !Equals(fieldName.Operand, queue.Name) ||
            typeToken?.OpCode != OpCodes.Ldtoken || typeToken.Operand is not TypeReference target || target.FullName != handler!.FullName)
            return false;

        var code = watchdog.Body.Instructions;
        bool QueueCall(Instruction instruction, string name) =>
            instruction.OpCode == OpCodes.Callvirt && instruction.Operand is MethodReference method &&
            method.Name == name && method.DeclaringType.FullName == queueType;
        return CollisionPolicy.ReviewedInventoryWatchdog(watchdog.Body.CodeSize,
            code.Count(i => i.OpCode == OpCodes.Ldsfld && i.Operand is FieldReference field && field.FullName == providerQueue.FullName),
            code.Count(i => QueueCall(i, "get_Count")), code.Count(i => QueueCall(i, "Clear")),
            code.Count(i => i.OpCode == OpCodes.Call && i.Operand is MethodReference method && method.FullName == refresh.FullName));
    }

    internal static (bool Architect, bool Prefetch) CheckLifecycleGuards(string architectPath, string stackingPath,
        string gamePath)
    {
        using var architect = ModuleDefinition.ReadModule(architectPath);
        using var stacking = ModuleDefinition.ReadModule(stackingPath);
        using var game = ModuleDefinition.ReadModule(gamePath);
        var ghostLookup = architect.GetType("ARCHITECT.StructuredDeployment.ReflectionHelper")?.Methods
            .SingleOrDefault(m => m.Name == "GetGhostGameObject" && m.Parameters.Count == 1 &&
                m.Parameters[0].ParameterType.FullName == "SpaceCraft.PlayerBuilder");
        var ghostCheck = game.GetType("SpaceCraft.PlayerBuilder")?.Methods
            .SingleOrDefault(m => m.Name == "GetIsGhostExisting" && !m.HasParameters);
        bool knownArchitect = HasPlugin(architect, "davemuziek.planetcrafter.architect", "1.6.2") &&
            ghostLookup is { IsPublic: true, IsStatic: true, HasBody: true } &&
            ghostLookup.ReturnType.FullName == "UnityEngine.GameObject" &&
            ghostCheck is { IsPublic: true, IsStatic: false, HasBody: true } &&
            ghostCheck.ReturnType.MetadataType == MetadataType.Boolean &&
            CollisionPolicy.ReviewedArchitectGhost(architect.Mvid, ghostLookup.Body.CodeSize, ghostCheck.Body.CodeSize) &&
            VerifyGhostPredicate(ghostCheck);

        var prefetch = stacking.GetType("PlanetCrafterInventoryStacking.InventoryPatches")?.Methods
            .SingleOrDefault(m => m.Name == "PrefetchNearbyContainerInventories" && !m.HasParameters);
        var player = game.GetType("SpaceCraft.PlayersManager")?.Methods
            .SingleOrDefault(m => m.Name == "GetActivePlayerController" && !m.HasParameters);
        bool knownPrefetch = HasPlugin(stacking, "com.frozenshtoldts.inventorystacking", "2.0.7") &&
            prefetch is { IsPrivate: true, IsStatic: true, HasBody: true } &&
            prefetch.ReturnType.MetadataType == MetadataType.Void &&
            player is { IsPublic: true, IsStatic: false } &&
            player.ReturnType.FullName == "SpaceCraft.PlayerMainController" &&
            CollisionPolicy.ReviewedInventoryPrefetch(stacking.Mvid, prefetch.Body.CodeSize) &&
            prefetch.Body.Instructions.Count(i => Calls(i, "SpaceCraft.PlayersManager", "GetActivePlayerController")) == 1 &&
            prefetch.Body.Instructions.Count(i => i.OpCode == OpCodes.Callvirt && Calls(i, "UnityEngine.Component", "get_transform")) == 1;
        return (knownArchitect, knownPrefetch);
    }

    internal static bool CheckMenuFontDiagnostic(string menuPath, string unityPath)
    {
        const string digest = "1b41661ce6b6ab9ea549fe4ace7894369bd55e6a497ab58eb01f495fa23e964e";
        using var input = File.OpenRead(menuPath);
        if (input.Length <= 0 || input.Length > 16 * 1024 * 1024)
            return false;
        var image = new byte[input.Length];
        input.ReadExactly(image);
        if (input.ReadByte() != -1 || !Convert.ToHexString(SHA256.HashData(image)).Equals(digest, StringComparison.OrdinalIgnoreCase))
            return false;
        using var snapshot = new MemoryStream(image, writable: false);
        using var menu = ModuleDefinition.ReadModule(snapshot);
        if (menu.Mvid != new Guid("6ae3146c-6c8f-4ca2-8959-ac99127950df") ||
            menu.Assembly.Name.Name != "ModConfMenu" || menu.Assembly.Name.Version.ToString() != "1.0.0.0" ||
            !HasPlugin(menu, "modconfmenu", "1.0.0"))
            return false;
        var target = menu.GetType("ModConfMenu.Presentation.Fonts")?.Methods.SingleOrDefault(m =>
            m.Name == "MaterialInfo" && m.IsStatic && m.IsPrivate && m.ReturnType.MetadataType == MetadataType.String &&
            m.Parameters.Count == 1 && m.Parameters[0].ParameterType.FullName == "TMPro.TMP_FontAsset");
        if (target?.Body?.CodeSize != 112)
            return false;
        var code = target.Body.Instructions;
        if (code.Count(i => Calls(i, "TMPro.TMP_Asset", "get_material")) != 1 ||
            code.Count(i => Calls(i, "UnityEngine.Material", "get_shader")) != 2 ||
            code.Count(i => Calls(i, "UnityEngine.Object", "get_name")) != 1 ||
            code.Count(i => Calls(i, "UnityEngine.Material", "get_color")) != 1 ||
            code.Count(i => Calls(i, "System.String", "Concat")) != 1 ||
            code.Count(i => i.OpCode == OpCodes.Ldstr && Equals(i.Operand, " color=")) != 1)
            return false;

        using var unity = ModuleDefinition.ReadModule(unityPath);
        const string flag = "UnityEngine.Rendering.ShaderPropertyFlags";
        var material = unity.GetType("UnityEngine.Material");
        var getColor = material?.Methods.SingleOrDefault(m => m.Name == "get_color" && !m.HasParameters);
        return getColor is { IsPublic: true, IsStatic: false, HasBody: true } &&
            getColor.Body.Instructions.Count(i => Calls(i, "UnityEngine.Material", "GetFirstPropertyNameIdByAttribute")) == 1 &&
            material!.Methods.Any(m => m.Name == "GetFirstPropertyNameIdByAttribute" && m.IsPrivate && !m.IsStatic &&
                m.ReturnType.MetadataType == MetadataType.Int32 && m.Parameters.Count == 1 &&
                m.Parameters[0].ParameterType.FullName == flag) &&
            material.Methods.Any(m => m.Name == "HasProperty" && m.IsPublic && !m.IsStatic &&
                m.ReturnType.MetadataType == MetadataType.Boolean && m.Parameters.Count == 1 &&
                m.Parameters[0].ParameterType.MetadataType == MetadataType.String) &&
            unity.GetType(flag)?.Fields.Any(f => f.Name == "MainColor" && f.HasConstant) == true;
    }

    internal static bool CheckStorageDisplay(string modPath, string gamePath, bool geometry = false)
    {
        const string digest = "ec28db9cad183cfd4525b5e853e15a750557981f9a35925cad2c4f5714b06c58";
        const string displayType = "SpaceCraft.InventoryDisplayer";
        const string gridType = "UnityEngine.UI.GridLayoutGroup";
        using var input = File.OpenRead(modPath);
        if (input.Length <= 0 || input.Length > 16 * 1024 * 1024)
            return false;
        var image = new byte[input.Length];
        input.ReadExactly(image);
        if (input.ReadByte() != -1 || !Convert.ToHexString(SHA256.HashData(image)).Equals(digest, StringComparison.OrdinalIgnoreCase))
            return false;
        using var snapshot = new MemoryStream(image, writable: false);
        using var mod = ModuleDefinition.ReadModule(snapshot);
        using var game = ModuleDefinition.ReadModule(gamePath);
        if (mod.Assembly.Name.Name != "StorageCustomization" || game.Mvid != new Guid("40300496-8ff8-4d16-bb4a-13de1143f7b8") ||
            !HasPlugin(mod, "aedenthorn.StorageCustomization", "0.7.2"))
            return false;
        var refresh = game.GetType(displayType)?.Methods.SingleOrDefault(method =>
            method.Name == "TrueRefreshContent" && !method.IsStatic && !method.HasParameters);
        if (refresh?.ReturnType.MetadataType != MetadataType.Void)
            return false;

        var host = mod.GetType("StorageCustomization.BepInExPlugin");
        var patch = host?.NestedTypes.SingleOrDefault(type => type.Name == "InventoryDisplayer_TrueRefreshContent_Patch");
        var machine = patch?.NestedTypes.SingleOrDefault(type => type.Name == "<WaitAndFixDisplay>d__1");
        var iterator = machine?.Methods.SingleOrDefault(method =>
            method.Name == "MoveNext" && !method.IsStatic && !method.HasParameters && method.HasBody);
        var dispose = machine?.Methods.SingleOrDefault(method =>
            method.Name == "System.IDisposable.Dispose" && !method.IsStatic && !method.HasParameters && method.HasBody);
        var factory = patch?.Methods.SingleOrDefault(method =>
            method.Name == "WaitAndFixDisplay" && method.IsStatic && method.HasBody && method.Parameters.Count == 2 &&
            method.Parameters[0].ParameterType.FullName == displayType && method.Parameters[1].ParameterType.FullName == gridType);
        var postfix = patch?.Methods.SingleOrDefault(method =>
            method.Name == "Postfix" && method.IsStatic && method.HasBody && method.Parameters.Count == 1 &&
            method.Parameters[0].ParameterType.FullName == displayType);
        if (iterator?.ReturnType.MetadataType != MetadataType.Boolean || dispose?.ReturnType.MetadataType != MetadataType.Void ||
            factory?.ReturnType.FullName != "System.Collections.IEnumerator" ||
            postfix?.ReturnType.MetadataType != MetadataType.Void ||
            !CollisionPolicy.ReviewedStorageDisplay(mod.Mvid, iterator.Body.CodeSize, factory.Body.CodeSize, postfix.Body.CodeSize) ||
            !iterator.Overrides.Any(method => method.DeclaringType.FullName == "System.Collections.IEnumerator" &&
                method.Name == "MoveNext") ||
            !dispose.Overrides.Any(method => method.DeclaringType.FullName == "System.IDisposable" && method.Name == "Dispose"))
            return false;

        bool FieldAt(MethodDefinition method, int offset, OpCode op, string name, string type) =>
            method.Body.Instructions.Any(instruction => instruction.Offset == offset && instruction.OpCode == op &&
                instruction.Operand is FieldReference field && field.DeclaringType.FullName == machine!.FullName &&
                field.Name == name && field.FieldType.FullName == type);
        if (!FieldAt(iterator, 0x01, OpCodes.Ldfld, "<>1__state", "System.Int32") ||
            !FieldAt(iterator, 0x2d, OpCodes.Stfld, "<>1__state", "System.Int32") ||
            !FieldAt(iterator, 0x36, OpCodes.Stfld, "<>1__state", "System.Int32") ||
            !FieldAt(iterator, 0x3d, OpCodes.Ldfld, "grid", gridType) ||
            !FieldAt(iterator, 0x47, OpCodes.Stfld, "<rtg>5__1", "UnityEngine.RectTransform") ||
            !FieldAt(iterator, 0x4e, OpCodes.Ldfld, "<rtg>5__1", "UnityEngine.RectTransform") ||
            !FieldAt(iterator, 0x722, OpCodes.Ldfld, "displayer", displayType) ||
            !FieldAt(factory, 0x08, OpCodes.Stfld, "displayer", displayType) ||
            !FieldAt(factory, 0x0f, OpCodes.Stfld, "grid", gridType) ||
            !iterator.Body.Instructions.Any(instruction => instruction.Offset == 0x21 &&
                instruction.OpCode == OpCodes.Newobj && instruction.Operand is MethodReference constructor &&
                constructor.DeclaringType.FullName == "UnityEngine.WaitForEndOfFrame") ||
            !iterator.Body.Instructions.Any(instruction => instruction.Offset == 0x42 &&
                instruction.OpCode == OpCodes.Callvirt && Calls(instruction, "UnityEngine.Component", "GetComponent") &&
                instruction.Operand is GenericInstanceMethod getter && getter.Parameters.Count == 0 &&
                getter.GenericArguments.Count == 1 && getter.GenericArguments[0].FullName == "UnityEngine.RectTransform"))
            return false;

        var code = dispose.Body.Instructions;
        if (dispose.Body.CodeSize != 107 || dispose.Body.HasExceptionHandlers || code.Count != 46)
            return false;
        for (int at = 0; at < 42; at += 3)
            if (code[at].OpCode != OpCodes.Ldarg_0 || code[at + 1].OpCode != OpCodes.Ldnull ||
                code[at + 2].OpCode != OpCodes.Stfld || code[at + 2].Operand is not FieldDefinition field ||
                field.DeclaringType != machine || field.FieldType.IsValueType)
                return false;
        bool cleanup = code[42].OpCode == OpCodes.Ldarg_0 && code[43].OpCode == OpCodes.Ldc_I4_S &&
            code[43].Operand is sbyte state && state == -2 &&
            FieldAt(dispose, 0x65, OpCodes.Stfld, "<>1__state", "System.Int32") && code[45].OpCode == OpCodes.Ret;
        return cleanup && (!geometry || StorageGeometryContracts.Check(iterator));
    }

    private static bool HasPlugin(ModuleDefinition mod, string guid, string version) =>
        mod.GetTypes().SelectMany(type => type.CustomAttributes)
            .Where(attribute => attribute.AttributeType.FullName == "BepInEx.BepInPlugin")
            .Select(Scanner.ReadArguments)
            .Any(identity => identity.Length == 3 && Equals(identity[0], guid) && Equals(identity[2], version));

    private static bool VerifyGhostPredicate(MethodDefinition check)
    {
        var code = check.Body.Instructions;
        return code.Count == 5 && code[0].OpCode == OpCodes.Ldarg_0 && code[1].OpCode == OpCodes.Ldfld &&
            code[1].Operand is FieldReference field && field.Name == "_ghost" &&
            field.DeclaringType.FullName == "SpaceCraft.PlayerBuilder" &&
            field.FieldType.FullName == "SpaceCraft.ConstructibleGhost" && code[2].OpCode == OpCodes.Ldnull &&
            Calls(code[3], "UnityEngine.Object", "op_Inequality") && code[4].OpCode == OpCodes.Ret;
    }

    private static bool Calls(Instruction instruction, string type, string name) =>
        (instruction.OpCode == OpCodes.Call || instruction.OpCode == OpCodes.Callvirt) &&
        instruction.Operand is MethodReference call && call.DeclaringType.FullName == type && call.Name == name;
}
