using Mono.Cecil;
using Mono.Cecil.Cil;

internal static class EmptyGridContracts
{
    private const string Display = "SpaceCraft.InventoryDisplayer";
    private const string Routine = "<UpdateUiAfterAFrame>d__33";
    private const string Component = "UnityEngine.Component";
    private const string GameObject = "UnityEngine.GameObject";
    private const string Object = "UnityEngine.Object";
    private const string Transform = "UnityEngine.Transform";
    private const string Rect = "UnityEngine.RectTransform";
    private const string Grid = "UnityEngine.UI.GridLayoutGroup";
    private const string Vector = "UnityEngine.Vector3";
    private const string Int = "System.Int32";
    private const string Bool = "System.Boolean";
    private const string Void = "System.Void";
    private const int MaxAssemblyBytes = 192 << 20;

    internal static bool Check(string gamePath)
    {
        var snapshot = ReadSnapshot(gamePath);
        using var stream = new MemoryStream(snapshot, writable: false);
        using var game = ModuleDefinition.ReadModule(stream);
        var routine = game.GetType(Display)?.NestedTypes.SingleOrDefault(type => type.Name == Routine);
        var move = routine?.Methods.SingleOrDefault(method => method.Name == "MoveNext" && !method.HasParameters);
        var checks = new (string Name, bool Passed)[]
        {
            ("reviewed game module", game.Assembly?.Name.Name == "Assembly-CSharp" &&
                game.Mvid == new Guid("40300496-8ff8-4d16-bb4a-13de1143f7b8")),
            ("native IEnumerator MoveNext signature and body", ReviewedIterator(move)),
            ("end-of-frame yield and terminal state before layout", HasStateFlow(move)),
            ("native missing-grid and missing-icons branches", HasUnityChecks(move)),
            ("live icon and grid references feed the position copy", HasLookups(move)),
            ("first-child position copy and natural false return", HasCopyTail(move)),
            ("reject changed child index", ChangedOpcodeRejected(move, 0x6b, OpCodes.Ldc_I4_1, HasCopyTail)),
            ("reject changed child lookup", ChangedOperandRejected(move, 0x6c, 0x76, HasCopyTail)),
            ("reject branch entering the copy", ChangedBranchRejected(move)),
            ("reject changed terminal state", ChangedOpcodeRejected(move, 0x33, OpCodes.Ldc_I4_0, HasStateFlow)),
            ("original Cecil body restored after negative controls", HasStateFlow(move) &&
                HasUnityChecks(move) && HasCopyTail(move))
        };
        foreach (var check in checks)
            Console.WriteLine($"{(check.Passed ? "PASS" : "FAIL")} {check.Name}");
        int passed = checks.Count(check => check.Passed);
        Console.WriteLine($"Native empty grid metadata: {passed}/{checks.Length} passed.");
        return passed == checks.Length;
    }

    private static byte[] ReadSnapshot(string path)
    {
        if ((File.GetAttributes(path) & FileAttributes.ReparsePoint) != 0)
            throw new IOException("Linked assembly inputs are unsupported.");
        using var input = File.OpenRead(path);
        if (input.Length <= 0 || input.Length > MaxAssemblyBytes)
            throw new InvalidDataException("Assembly size is outside the supported range.");
        var bytes = new byte[input.Length];
        input.ReadExactly(bytes);
        if (input.ReadByte() != -1)
            throw new InvalidDataException("Assembly size changed while reading.");
        return bytes;
    }

    private static bool ReviewedIterator(MethodDefinition? move) =>
        move is { IsPrivate: true, IsStatic: false, IsFinal: true, HasBody: true } &&
        move.ReturnType.FullName == Bool && move.DeclaringType.IsSealed && move.DeclaringType.IsNestedPrivate &&
        move.DeclaringType.Interfaces.Any(item => item.InterfaceType.FullName == "System.Collections.IEnumerator") &&
        move.Overrides.Any(item => item.DeclaringType.FullName == "System.Collections.IEnumerator" &&
            item.Name == "MoveNext" && !item.HasParameters && item.ReturnType.FullName == Bool) &&
        move.Body is { CodeSize: 130, HasExceptionHandlers: false };

    private static bool HasStateFlow(MethodDefinition? move)
    {
        if (!ReviewedIterator(move) || move is null)
            return false;
        string iterator = move.DeclaringType.FullName;
        return FieldAt(move, 0x01, OpCodes.Ldfld, iterator, "<>1__state", Int) &&
            FieldAt(move, 0x08, OpCodes.Ldfld, iterator, "<>4__this", Display) &&
            BranchAt(move, 0x0f, OpCodes.Brfalse_S, 0x17) &&
            At(move, 0x12)?.OpCode == OpCodes.Ldc_I4_1 && BranchAt(move, 0x13, OpCodes.Beq_S, 0x32) &&
            CallAt(move, 0x1f, OpCodes.Newobj, "UnityEngine.WaitForEndOfFrame", ".ctor", Void) &&
            FieldAt(move, 0x24, OpCodes.Stfld, iterator, "<>2__current", "System.Object") &&
            At(move, 0x2a)?.OpCode == OpCodes.Ldc_I4_1 &&
            FieldAt(move, 0x2b, OpCodes.Stfld, iterator, "<>1__state", Int) &&
            At(move, 0x30)?.OpCode == OpCodes.Ldc_I4_1 && At(move, 0x31)?.OpCode == OpCodes.Ret &&
            At(move, 0x33)?.OpCode == OpCodes.Ldc_I4_M1 &&
            FieldAt(move, 0x34, OpCodes.Stfld, iterator, "<>1__state", Int);
    }

    private static bool HasUnityChecks(MethodDefinition? move) =>
        move is { HasBody: true } &&
        GenericCallAt(move, 0x3a, OpCodes.Call, Component, "GetComponentInChildren", Grid) &&
        At(move, 0x3f)?.OpCode == OpCodes.Ldnull &&
        CallAt(move, 0x40, OpCodes.Call, Object, "op_Inequality", Bool, Object, Object) &&
        BranchAt(move, 0x45, OpCodes.Brfalse_S, 0x80) &&
        FieldAt(move, 0x48, OpCodes.Ldfld, Display, "iconsContainer", GameObject) &&
        At(move, 0x4d)?.OpCode == OpCodes.Ldnull &&
        CallAt(move, 0x4e, OpCodes.Call, Object, "op_Inequality", Bool, Object, Object) &&
        BranchAt(move, 0x53, OpCodes.Brfalse_S, 0x80);

    private static bool HasLookups(MethodDefinition? move) =>
        move is { HasBody: true } &&
        At(move, 0x55)?.OpCode == OpCodes.Ldloc_1 &&
        FieldAt(move, 0x56, OpCodes.Ldfld, Display, "iconsContainer", GameObject) &&
        GenericCallAt(move, 0x5b, OpCodes.Callvirt, GameObject, "GetComponent", Rect) &&
        At(move, 0x60)?.OpCode == OpCodes.Ldloc_1 &&
        GenericCallAt(move, 0x61, OpCodes.Call, Component, "GetComponentInChildren", Grid);

    private static bool HasCopyTail(MethodDefinition? move)
    {
        if (move is not { HasBody: true } || move.Body.HasExceptionHandlers)
            return false;
        var instructions = move.Body.Instructions;
        return instructions.TakeLast(8).Select(instruction => instruction.Offset)
                .SequenceEqual(new[] { 0x66, 0x6b, 0x6c, 0x71, 0x76, 0x7b, 0x80, 0x81 }) &&
            CallAt(move, 0x66, OpCodes.Callvirt, Component, "get_transform", Transform) &&
            At(move, 0x6b)?.OpCode == OpCodes.Ldc_I4_0 &&
            CallAt(move, 0x6c, OpCodes.Callvirt, Transform, "GetChild", Transform, Int) &&
            GenericCallAt(move, 0x71, OpCodes.Callvirt, Component, "GetComponent", Rect) &&
            CallAt(move, 0x76, OpCodes.Callvirt, Transform, "get_position", Vector) &&
            CallAt(move, 0x7b, OpCodes.Callvirt, Transform, "set_position", Void, Vector) &&
            At(move, 0x80)?.OpCode == OpCodes.Ldc_I4_0 && At(move, 0x81)?.OpCode == OpCodes.Ret &&
            instructions.All(instruction => instruction.Operand switch
            {
                Instruction target => !InsideCopy(target),
                Instruction[] targets => targets.All(target => !InsideCopy(target)),
                _ => true
            });
    }

    private static bool InsideCopy(Instruction instruction) => instruction.Offset is >= 0x6b and <= 0x7b;

    // Change one instruction in the in-memory Cecil copy, verify rejection, then restore it.
    private static bool ChangedOpcodeRejected(MethodDefinition? move, int at, OpCode replacement,
        Func<MethodDefinition?, bool> match)
    {
        if (!match(move) || move is null || At(move, at) is not Instruction instruction)
            return false;
        var original = instruction.OpCode;
        try
        {
            instruction.OpCode = replacement;
            return !match(move);
        }
        finally
        {
            instruction.OpCode = original;
        }
    }

    private static bool ChangedOperandRejected(MethodDefinition? move, int at, int from,
        Func<MethodDefinition?, bool> match)
    {
        if (!match(move) || move is null ||
            At(move, at) is not Instruction instruction || At(move, from) is not Instruction source)
            return false;
        return WithChangedOperand(move, instruction, source.Operand, match);
    }

    private static bool ChangedBranchRejected(MethodDefinition? move) =>
        HasCopyTail(move) && move is not null &&
        At(move, 0x45) is Instruction branch && At(move, 0x6b) is Instruction destination &&
        WithChangedOperand(move, branch, destination, HasCopyTail);

    private static bool WithChangedOperand(MethodDefinition move, Instruction instruction, object replacement,
        Func<MethodDefinition?, bool> match)
    {
        var original = instruction.Operand;
        try
        {
            instruction.Operand = replacement;
            return !match(move);
        }
        finally
        {
            instruction.Operand = original;
        }
    }

    private static Instruction? At(MethodDefinition move, int offset) =>
        move.Body.Instructions.SingleOrDefault(instruction => instruction.Offset == offset);

    private static bool BranchAt(MethodDefinition move, int offset, OpCode code, int destination) =>
        At(move, offset) is { Operand: Instruction target } instruction &&
        instruction.OpCode == code && target.Offset == destination;

    private static bool FieldAt(MethodDefinition move, int offset, OpCode code, string owner, string name, string type) =>
        At(move, offset) is { Operand: FieldReference field } instruction && instruction.OpCode == code &&
        field.DeclaringType.FullName == owner && field.FieldType.FullName == type && field.Name == name;

    private static bool CallAt(MethodDefinition move, int offset, OpCode code, string owner, string name,
        string returns, params string[] arguments) =>
        At(move, offset) is { Operand: MethodReference call } instruction && instruction.OpCode == code &&
        call.DeclaringType.FullName == owner && call.Name == name && call.ReturnType.FullName == returns &&
        call.Parameters.Select(parameter => parameter.ParameterType.FullName).SequenceEqual(arguments);

    private static bool GenericCallAt(MethodDefinition move, int offset, OpCode code, string owner, string name,
        string genericArgument) =>
        At(move, offset) is { Operand: GenericInstanceMethod call } instruction && instruction.OpCode == code &&
        call.DeclaringType.FullName == owner && call.Name == name && call.HasThis && !call.HasParameters &&
        call.GenericArguments.Count == 1 && call.GenericArguments[0].FullName == genericArgument;
}
