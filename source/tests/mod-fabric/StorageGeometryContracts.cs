using Mono.Cecil;
using Mono.Cecil.Cil;

// PolicyExamples verifies the exact module, state machine and cleanup before calling these checks.
internal static class StorageGeometryContracts
{
    private const string Component = "UnityEngine.Component";
    private const string Object = "UnityEngine.Object";
    private const string Transform = "UnityEngine.Transform";
    private const string Rect = "UnityEngine.RectTransform";
    private const string Grid = "UnityEngine.UI.GridLayoutGroup";
    private const string Vector2 = "UnityEngine.Vector2";
    private const string Vector3 = "UnityEngine.Vector3";
    private const string Single = "System.Single";
    private const string Str = "System.String";
    private const string Bool = "System.Boolean";
    private const string Void = "System.Void";
    private const string ContainerSize = "<containerSize>5__6";
    private const string GridSize = "<gridSize>5__7";
    private const string Scale = "<scale>5__2";

    internal static bool Check(MethodDefinition move)
    {
        var checks = new (string Name, bool Passed)[]
        {
            ("world X scale captured after the frame yield", CapturesScale(move)),
            ("horizontal scale divisor feeds the grid size write", WritesGridWidth(move)),
            ("scroll creation checks the grid parent's name", AddsScroll(move)),
            ("scroll removal checks the grid parent's name", RemovesScroll(move)),
            ("both scroll checks use the same Unity members", SharedParentAccess(move)),
            ("reject changed scale component", RejectsVerticalScale(move)),
            ("reject changed width arithmetic", Rejects(move, 0x235, WritesGridWidth, opcode: OpCodes.Mul)),
            ("reject missing parent lookup in the removal path",
                Rejects(move, 0x699, RemovesScroll, operand: At(move, 0x694)?.Operand)),
            ("reject changed creation branch direction",
                Rejects(move, 0x363, AddsScroll, opcode: OpCodes.Brtrue)),
            ("original Cecil body restored after negative controls",
                CapturesScale(move) && WritesGridWidth(move) && AddsScroll(move) && RemovesScroll(move))
        };
        foreach (var check in checks)
            Console.WriteLine($"{(check.Passed ? "PASS" : "FAIL")} {check.Name}");
        int passed = checks.Count(check => check.Passed);
        Console.WriteLine($"Storage display geometry metadata: {passed}/{checks.Length} passed.");
        return passed == checks.Length;
    }

    private static bool CapturesScale(MethodDefinition move) =>
        At(move, 0x0d)?.OpCode == OpCodes.Ldc_I4_1 && BranchAt(move, 0x0e, OpCodes.Beq_S, 0x14) &&
        BranchAt(move, 0x14, OpCodes.Br_S, 0x34) && At(move, 0x35)?.OpCode == OpCodes.Ldc_I4_M1 &&
        ClosureField(move, 0x36, OpCodes.Stfld, "<>1__state", "System.Int32") &&
        ClosureField(move, 0x4e, OpCodes.Ldfld, "<rtg>5__1", Rect) &&
        CallAt(move, 0x53, OpCodes.Callvirt, Transform, "get_lossyScale", Vector3, true) &&
        FieldAt(move, 0x58, OpCodes.Ldfld, Vector3, "x", Single) &&
        ClosureField(move, 0x5d, OpCodes.Stfld, Scale, Single);

    private static bool WritesGridWidth(MethodDefinition move) =>
        ClosureField(move, 0x214, OpCodes.Ldfld, Scale, Single) &&
        CallAt(move, 0x219, OpCodes.Call, Vector2, "op_Multiply", Vector2, false, Vector2, Single) &&
        ClosureField(move, 0x21e, OpCodes.Stfld, ContainerSize, Vector2) &&
        ClosureField(move, 0x225, OpCodes.Ldflda, ContainerSize, Vector2) &&
        FieldAt(move, 0x22a, OpCodes.Ldfld, Vector2, "x", Single) &&
        ClosureField(move, 0x230, OpCodes.Ldfld, Scale, Single) &&
        At(move, 0x235)?.OpCode == OpCodes.Div &&
        CallAt(move, 0x269, OpCodes.Newobj, Vector2, ".ctor", Void, true, Single, Single) &&
        ClosureField(move, 0x26e, OpCodes.Stfld, GridSize, Vector2) &&
        ClosureField(move, 0x2aa, OpCodes.Ldfld, "<rtg>5__1", Rect) &&
        ClosureField(move, 0x2b0, OpCodes.Ldfld, GridSize, Vector2) &&
        CallAt(move, 0x2b5, OpCodes.Callvirt, Rect, "set_sizeDelta", Void, true, Vector2) &&
        move.Body.Instructions.Where(instruction => instruction.Offset is >= 0x214 and <= 0x2b5)
            .All(instruction => instruction.OpCode.FlowControl is not (FlowControl.Branch or FlowControl.Cond_Branch));

    private static bool AddsScroll(MethodDefinition move) =>
        HeightOperands(move, 0x328, 0x333) &&
        BranchAt(move, 0x33d, OpCodes.Bge_Un_S, 0x360) &&
        ParentName(move, 0x340) &&
        CallAt(move, 0x359, OpCodes.Call, Str, "op_Inequality", Bool, false, Str, Str) &&
        BranchAt(move, 0x35e, OpCodes.Br_S, 0x361) && At(move, 0x360)?.OpCode == OpCodes.Ldc_I4_0 &&
        BranchAt(move, 0x363, OpCodes.Brfalse, 0x669) &&
        At(move, 0x5a5) is { Operand: GenericInstanceMethod add } instruction &&
        instruction.OpCode == OpCodes.Callvirt && add.HasThis && !add.HasParameters &&
        add.DeclaringType.FullName == "UnityEngine.GameObject" && add.Name == "AddComponent" &&
        add.GenericArguments.Count == 1 && add.GenericArguments[0].FullName == "UnityEngine.UI.ScrollRect" &&
        BranchAt(move, 0x664, OpCodes.Br, 0x721);

    private static bool RemovesScroll(MethodDefinition move) =>
        HeightOperands(move, 0x66a, 0x675) &&
        At(move, 0x67f)?.OpCode == OpCodes.Clt_Un && At(move, 0x681)?.OpCode == OpCodes.Ldc_I4_0 &&
        At(move, 0x682)?.OpCode == OpCodes.Ceq && BranchAt(move, 0x688, OpCodes.Brfalse, 0x721) &&
        ParentName(move, 0x68f) &&
        CallAt(move, 0x6a8, OpCodes.Call, Str, "op_Equality", Bool, false, Str, Str) &&
        BranchAt(move, 0x6b1, OpCodes.Brfalse_S, 0x705) &&
        CallAt(move, 0x6d9, OpCodes.Callvirt, Transform, "SetParent", Void, true, Transform) &&
        CallAt(move, 0x6fe, OpCodes.Call, Object, "Destroy", Void, false, Object);

    private static bool HeightOperands(MethodDefinition move, int container, int grid) =>
        ClosureField(move, container, OpCodes.Ldflda, ContainerSize, Vector2) &&
        FieldAt(move, container + 5, OpCodes.Ldfld, Vector2, "y", Single) &&
        ClosureField(move, grid, OpCodes.Ldflda, GridSize, Vector2) &&
        FieldAt(move, grid + 5, OpCodes.Ldfld, Vector2, "y", Single);

    private static bool ParentName(MethodDefinition move, int grid) =>
        ClosureField(move, grid, OpCodes.Ldfld, "grid", Grid) &&
        CallAt(move, grid + 5, OpCodes.Callvirt, Component, "get_transform", Transform, true) &&
        CallAt(move, grid + 10, OpCodes.Callvirt, Transform, "get_parent", Transform, true) &&
        CallAt(move, grid + 15, OpCodes.Callvirt, Object, "get_name", Str, true) &&
        At(move, grid + 20) is { Operand: "Mask" } mask && mask.OpCode == OpCodes.Ldstr;

    private static bool SharedParentAccess(MethodDefinition move)
    {
        if (!ParentName(move, 0x340) || !ParentName(move, 0x68f))
            return false;
        return SameMember(At(move, 0x345)?.Operand, At(move, 0x694)?.Operand) &&
            SameMember(At(move, 0x34a)?.Operand, At(move, 0x699)?.Operand) &&
            SameMember(At(move, 0x34f)?.Operand, At(move, 0x69e)?.Operand);
    }

    private static bool SameMember(object? first, object? second) =>
        first is MethodReference a && second is MethodReference b && a.FullName == b.FullName &&
        a.DeclaringType.Scope.Name == b.DeclaringType.Scope.Name;

    private static bool RejectsVerticalScale(MethodDefinition move) =>
        At(move, 0x58)?.Operand is FieldReference x &&
        Rejects(move, 0x58, CapturesScale, operand: new FieldReference("y", x.FieldType, x.DeclaringType));

    // Cecil reads a private in-memory image. Change one reviewed fact and restore it after inspection.
    private static bool Rejects(MethodDefinition move, int offset, Func<MethodDefinition, bool> match,
        OpCode? opcode = null, object? operand = null)
    {
        if (!match(move) || At(move, offset) is not Instruction instruction || (opcode is null && operand is null))
            return false;
        var originalOpcode = instruction.OpCode;
        var originalOperand = instruction.Operand;
        try
        {
            instruction.OpCode = opcode ?? originalOpcode;
            instruction.Operand = operand ?? originalOperand;
            return !match(move);
        }
        finally
        {
            instruction.OpCode = originalOpcode;
            instruction.Operand = originalOperand;
        }
    }

    private static Instruction? At(MethodDefinition move, int offset) =>
        move.Body.Instructions.SingleOrDefault(instruction => instruction.Offset == offset);

    private static bool BranchAt(MethodDefinition move, int offset, OpCode code, int target) =>
        At(move, offset) is { Operand: Instruction destination } instruction &&
        instruction.OpCode == code && destination.Offset == target;

    private static bool ClosureField(MethodDefinition move, int offset, OpCode code, string name, string type) =>
        FieldAt(move, offset, code, move.DeclaringType.FullName, name, type);

    private static bool FieldAt(MethodDefinition move, int offset, OpCode code, string owner, string name, string type) =>
        At(move, offset) is { Operand: FieldReference field } instruction && instruction.OpCode == code &&
        field.DeclaringType.FullName == owner && field.FieldType.FullName == type && field.Name == name;

    private static bool CallAt(MethodDefinition move, int offset, OpCode code, string owner, string name, string result,
        bool instance, params string[] args) =>
        At(move, offset) is { Operand: MethodReference call } instruction && instruction.OpCode == code &&
        call.HasThis == instance && call.DeclaringType.FullName == owner && call.Name == name &&
        call.ReturnType.FullName == result &&
        call.Parameters.Select(parameter => parameter.ParameterType.FullName).SequenceEqual(args);
}
