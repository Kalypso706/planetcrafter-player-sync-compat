using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using Mono.Cecil;
using Mono.Cecil.Cil;

bool watchdog = args.Length == 3 && args[0] == "--inventory-watchdog";
bool lifetime = args.Length == 4 && args[0] == "--lifecycle-guards";
bool menuFont = args.Length == 3 && args[0] == "--menu-font-diagnostic";
bool storageDisplay = args.Length == 3 && args[0] == "--storage-display";
bool storageGeometry = args.Length == 3 && args[0] == "--storage-geometry";
bool droneDelivery = args.Length == 3 && args[0] == "--drone-delivery";
bool emptyGrid = args.Length == 2 && args[0] == "--empty-grid";
if (!watchdog && !lifetime && !menuFont && !storageDisplay && !storageGeometry && !droneDelivery && args.Length != 2)
{
    Console.Error.WriteLine("Usage: ModFabric <BepInEx directory> <Assembly-CSharp.dll>");
    Console.Error.WriteLine("       ModFabric --inventory-watchdog <Inventory Stacking DLL> <Assembly-CSharp.dll>");
    Console.Error.WriteLine("       ModFabric --lifecycle-guards <ARCHITECT DLL> <Inventory Stacking DLL> <Assembly-CSharp.dll>");
    Console.Error.WriteLine("       ModFabric --menu-font-diagnostic <ModConfMenu DLL> <UnityEngine.CoreModule.dll>");
    Console.Error.WriteLine("       ModFabric --storage-display <Storage Customization DLL> <Assembly-CSharp.dll>");
    Console.Error.WriteLine("       ModFabric --storage-geometry <Storage Customization DLL> <Assembly-CSharp.dll>");
    Console.Error.WriteLine("       ModFabric --drone-delivery <ARCHITECT DLL> <Assembly-CSharp.dll>");
    Console.Error.WriteLine("       ModFabric --empty-grid <Assembly-CSharp.dll>");
    return 2;
}

try
{
    if (emptyGrid)
        return EmptyGridContracts.Check(args[1]) ? 0 : 1;
    if (droneDelivery)
        return DroneDeliveryContracts.Check(args[1], args[2]) ? 0 : 1;
    if (storageGeometry)
    {
        bool compatible = PolicyExamples.CheckStorageDisplay(args[1], args[2], geometry: true);
        if (!compatible)
            Console.Error.WriteLine("The reviewed storage display or geometry contract differs.");
        return compatible ? 0 : 1;
    }
    if (storageDisplay)
    {
        bool compatible = PolicyExamples.CheckStorageDisplay(args[1], args[2]);
        Console.WriteLine(compatible ? "Reviewed Storage Customization display iterator, cleanup and game display verified." :
            "The Storage Customization display build or game display differs.");
        return compatible ? 0 : 1;
    }
    if (menuFont)
    {
        bool compatible = PolicyExamples.CheckMenuFontDiagnostic(args[1], args[2]);
        Console.WriteLine(compatible ? "Reviewed ModConfMenu font diagnostic and Unity color queries verified." :
            "The ModConfMenu font diagnostic build or Unity color queries differ.");
        return compatible ? 0 : 1;
    }
    if (lifetime)
    {
        var (architect, prefetch) = PolicyExamples.CheckLifecycleGuards(args[1], args[2], args[3]);
        Console.WriteLine(architect ? "Reviewed ARCHITECT ghost lookup and game predicate verified." :
            "The ARCHITECT ghost lookup or game predicate differs.");
        Console.WriteLine(prefetch ? "Reviewed Inventory Stacking prefetch and player lookup verified." :
            "The Inventory Stacking prefetch or game player lookup differs.");
        return architect && prefetch ? 0 : 1;
    }
    if (watchdog)
    {
        bool compatible = PolicyExamples.CheckInventoryWatchdog(args[1], args[2]);
        Console.WriteLine(compatible ? "Reviewed Inventory Stacking watchdog and game queue verified." :
            "The Inventory Stacking watchdog or game queue differs from the reviewed build.");
        return compatible ? 0 : 1;
    }
    var scanner = new Scanner();
    Console.WriteLine(JsonSerializer.Serialize(scanner.Scan(args[0], args[1]),
        new JsonSerializerOptions { PropertyNamingPolicy = JsonNamingPolicy.CamelCase }));
    return 0;
}
catch (Exception error) when (Scanner.MetadataError(error))
{
    Console.Error.WriteLine($"Could not scan the selected game and plugin metadata ({error.GetType().Name}).");
    return 1;
}

record Dependency(string Id, bool Optional);
record Mod(string Id, string Name, string Guid, string Version, string Dll, string Sha256,
    Dependency[] Dependencies);
record Patch(string Mod, string Handler, string Kind, string Target, bool CanSkip);
record ModPatch(string Mod, string Handler, string Kind, string Target, bool CanSkip, string TargetMod);
record ModCall(string Mod, string Source, string Target);
record GameCall(string Source, string Target);
record Audit(string Mod, string Reason, string Detail);

sealed class Scanner
{
    private const string HarmonyPatch = "HarmonyLib.HarmonyPatch";
    private const string PluginAttribute = "BepInEx.BepInPlugin";
    private const string DependencyAttribute = "BepInEx.BepInDependency";
    private const int MaxPluginPaths = 4096;
    private const int MaxAudit = 60000;

    private readonly List<Mod> mods = new();
    private readonly HashSet<Patch> patches = new();
    private readonly HashSet<ModPatch> modPatches = new();
    private readonly HashSet<ModCall> calls = new();
    private readonly HashSet<GameCall> gameCalls = new();
    private readonly HashSet<Audit> audit = new();
    private readonly HashSet<string> modIds = new(StringComparer.Ordinal);
    private readonly Dictionary<string, TypeDefinition> gameTypes = new(StringComparer.Ordinal);
    private readonly HashSet<string> gameSignatures = new(StringComparer.Ordinal);
    private readonly Dictionary<string, List<ModTypeLocation>> modTypes = new(StringComparer.Ordinal);
    private readonly List<PendingPatch> pendingPatches = new();
    private string gameAssembly = "";
    private int omittedAudit;

    public object Scan(string root, string gamePath)
    {
        using var gameFile = OpenMetadata(gamePath, 192L << 20);
        string gameDigest = Fingerprint(gameFile);
        using (var game = ReadModule(gameFile))
        {
            gameAssembly = game.Assembly.Name.Name;
            if (gameAssembly != "Assembly-CSharp")
                throw new InvalidDataException("A Planet Crafter Assembly-CSharp.dll is required.");
            var types = game.GetTypes().ToArray();
            foreach (var type in types)
                gameTypes.Add(type.FullName, type);
            var methods = types.SelectMany(type => type.Methods).ToArray();
            foreach (var method in methods)
                gameSignatures.Add(method.FullName);
            foreach (var method in methods)
            {
                foreach (var reference in MethodReferences(method))
                {
                    string? destination = GameDestination(reference, "game");
                    if (destination is not null)
                        gameCalls.Add(new GameCall(method.FullName, destination));
                }
            }

            string plugins = Path.Combine(root, "plugins");
            if (IsLink(root) || IsLink(plugins))
                throw new IOException("A linked BepInEx or plugins directory is unsupported.");
            // The iterator inspects entries before descending. It never follows links.
            foreach (string path in PluginFiles(plugins).Order(StringComparer.Ordinal))
                ScanMod(path);
            ResolveModPatches();
        }

        if (omittedAudit > 0)
            audit.Add(new Audit("scan", "audit-limit", $"{omittedAudit} additional audit observations exceeded the report limit."));

        return new
        {
            game = new { assembly = gameAssembly, sha256 = gameDigest, methods = gameSignatures.Count },
            mods = mods.OrderBy(row => row.Id, StringComparer.Ordinal),
            patches = patches.OrderBy(row => row.Target, StringComparer.Ordinal).ThenBy(row => row.Mod, StringComparer.Ordinal)
                .ThenBy(row => row.Handler, StringComparer.Ordinal).ThenBy(row => row.Kind, StringComparer.Ordinal),
            modPatches = modPatches.OrderBy(row => row.TargetMod, StringComparer.Ordinal)
                .ThenBy(row => row.Target, StringComparer.Ordinal).ThenBy(row => row.Mod, StringComparer.Ordinal)
                .ThenBy(row => row.Handler, StringComparer.Ordinal).ThenBy(row => row.Kind, StringComparer.Ordinal),
            calls = calls.OrderBy(row => row.Mod, StringComparer.Ordinal).ThenBy(row => row.Source, StringComparer.Ordinal)
                .ThenBy(row => row.Target, StringComparer.Ordinal),
            gameCalls = gameCalls.OrderBy(row => row.Source, StringComparer.Ordinal).ThenBy(row => row.Target, StringComparer.Ordinal),
            audit = audit.OrderBy(row => row.Mod, StringComparer.Ordinal).ThenBy(row => row.Reason, StringComparer.Ordinal)
                .ThenBy(row => row.Detail, StringComparer.Ordinal),
            policyExamples = PolicyExamples.Evaluate()
        };
    }

    private IEnumerable<string> PluginFiles(string plugins)
    {
        var dirs = new Stack<string>();
        dirs.Push(plugins);
        int inspected = 0;
        while (dirs.TryPop(out string? dir))
        {
            string[] entries;
            try
            {
                entries = Directory.GetFileSystemEntries(dir);
                Array.Sort(entries, StringComparer.Ordinal);
            }
            catch (Exception error) when (MetadataError(error))
            {
                Note("scan", "directory-unreadable", $"Plugin directory could not be read ({error.GetType().Name}).");
                continue;
            }
            foreach (string path in entries)
            {
                if (++inspected > MaxPluginPaths)
                {
                    Note("scan", "entry-limit", $"Stopped after {MaxPluginPaths} entries under plugins.");
                    yield break;
                }
                FileAttributes attributes;
                try
                {
                    attributes = File.GetAttributes(path);
                }
                catch (Exception error) when (MetadataError(error))
                {
                    Note("scan", "entry-unreadable", $"Plugin entry could not be inspected ({error.GetType().Name}).");
                    continue;
                }
                bool directory = (attributes & FileAttributes.Directory) != 0;
                bool dll = Path.GetExtension(path).Equals(".dll", StringComparison.OrdinalIgnoreCase);
                if ((attributes & FileAttributes.ReparsePoint) != 0)
                {
                    if (directory || dll)
                        Note("scan", "linked-entry", directory ? "Skipped a linked plugin directory."
                            : $"Skipped linked file {Path.GetFileName(path)}.");
                    continue;
                }
                if (directory)
                    dirs.Push(path);
                else if (dll)
                    yield return path;
            }
        }
    }

    private void ScanMod(string path)
    {
        string dll = Path.GetFileName(path);
        string stem = Path.GetFileNameWithoutExtension(path).ToLowerInvariant();
        string id = stem;
        for (int ordinal = 2; !modIds.Add(id); ordinal++)
            id = stem + "#" + ordinal;
        if (id != stem)
            Note(id, "duplicate-dll-name", $"More than one file named {dll} exists in the deployment.");

        try
        {
            using var file = OpenMetadata(path, 64L << 20);
            string digest = Fingerprint(file);
            using var module = ReadModule(file);
            var types = module.GetTypes().ToArray();
            var location = new ModTypeLocation(id, module.Assembly?.Name.Name ?? "", path, digest);
            foreach (var type in types)
            {
                if (!modTypes.TryGetValue(type.FullName, out var locations))
                    modTypes.Add(type.FullName, locations = new List<ModTypeLocation>());
                locations.Add(location);
            }
            var pluginHeaders = types.SelectMany(type => Attributes(type, PluginAttribute)).ToArray();
            string name = stem, guid = "", version = module.Assembly?.Name.Version.ToString() ?? "";
            if (pluginHeaders.Length != 0)
            {
                try
                {
                    var header = ReadArguments(pluginHeaders[0]);
                    guid = header[0] as string ?? "";
                    name = header[1] as string ?? name;
                    version = header[2] as string ?? version;
                }
                catch (Exception error) when (MetadataError(error))
                {
                    Note(id, "plugin-identity-unreadable", "Could not decode the BepInEx plugin header.");
                }
            }
            if (pluginHeaders.Length > 1)
                Note(id, "multi-plugin-dll", "Several plugin headers share one DLL. The inventory shows the first identity.");
            if (pluginHeaders.Length == 0)
                Note(id, "no-plugin-header", "This assembly has no BepInEx plugin declaration. It may be a companion library.");

            var dependencies = new List<Dependency>();
            foreach (var attribute in types.SelectMany(type => Attributes(type, DependencyAttribute)))
            {
                try
                {
                    var data = ReadArguments(attribute);
                    if (data[0] is string dependency && dependency.Length > 0)
                        dependencies.Add(new Dependency(dependency, data.Length > 1 && data[1] is int flags && (flags & 2) != 0));
                }
                catch (Exception error) when (MetadataError(error))
                {
                    Note(id, "dependency-unreadable", "Could not decode a BepInEx dependency declaration.");
                }
            }
            mods.Add(new Mod(id, name, guid, version, dll, digest,
                dependencies.GroupBy(dep => dep.Id, StringComparer.Ordinal)
                    .Select(group => new Dependency(group.Key, group.All(item => item.Optional)))
                    .OrderBy(dep => dep.Id, StringComparer.Ordinal).ToArray()));

            foreach (var type in types)
            {
                ScanPatches(id, type);
                foreach (var method in type.Methods)
                {
                    foreach (var reference in MethodReferences(method))
                    {
                        if (reference.DeclaringType.FullName == "HarmonyLib.Harmony" && reference.Name is
                            "Patch" or "ReversePatch" or "CreateReversePatcher")
                            Note(id, "dynamic-harmony-registration", method.FullName);
                        string? destination = GameDestination(reference, id);
                        if (destination is not null)
                            calls.Add(new ModCall(id, method.FullName, destination));
                    }
                }
            }
        }
        catch (Exception error) when (MetadataError(error))
        {
            Note(id, "assembly-unreadable", $"{dll} could not be fully inspected ({error.GetType().Name}).");
        }
    }

    private void ScanPatches(string id, TypeDefinition type)
    {
        var classAttributes = Attributes(type, HarmonyPatch).ToArray();
        bool hasHarmonyPatch = classAttributes.Length != 0 || type.Methods.Any(method => Attributes(method, HarmonyPatch).Any());
        if (!hasHarmonyPatch)
            return;

        bool dynamicTarget = type.Methods.Any(method =>
            ((method.Name is "TargetMethod" or "TargetMethods") && method.IsStatic) ||
            Attributes(method, "HarmonyLib.HarmonyTargetMethod").Any() ||
            Attributes(method, "HarmonyLib.HarmonyTargetMethods").Any());
        if (dynamicTarget)
            Note(id, "dynamic-harmony-target", type.FullName);
        if (Attributes(type, "HarmonyLib.HarmonyPatchAll").Any())
        {
            Note(id, "class-wide-harmony-target", type.FullName);
            return;
        }
        foreach (var handler in type.Methods)
        {
            string? kind = PatchKind(handler);
            if (kind is null)
                continue;
            var handlerAttributes = Attributes(handler, HarmonyPatch).ToArray();
            if (!handler.IsStatic)
            {
                Note(id, "nonstatic-harmony-handler", handler.FullName);
                continue;
            }
            if (dynamicTarget)
                continue;
            try
            {
                var selector = new TargetSelector();
                foreach (var attribute in classAttributes)
                    selector.Accept(attribute);
                // Harmony merges method-level selectors over the class defaults.
                var specific = new TargetSelector();
                foreach (var attribute in handlerAttributes)
                    specific.Accept(attribute);
                selector.Merge(specific);
                bool canSkip = kind == "prefix" && handler.ReturnType.MetadataType == MetadataType.Boolean;
                string hint = handler.FullName;
                if (selector.DeclaringType is null)
                {
                    Note(id, "harmony-target-undetermined", hint);
                    continue;
                }
                string typeName = NormalizeType(selector.DeclaringType, out string? assembly);
                if ((assembly is null || assembly == gameAssembly) && gameTypes.TryGetValue(typeName, out var gameType))
                {
                    string? target = GetPatchTarget(id, hint, gameType, selector);
                    if (target is not null)
                        patches.Add(new Patch(id, hint, kind, target, canSkip));
                }
                else
                    pendingPatches.Add(new PendingPatch(id, hint, kind, canSkip, typeName, assembly, selector));
            }
            catch (Exception error) when (MetadataError(error))
            {
                Note(id, "harmony-selector-unreadable", handler.FullName);
            }
        }
    }

    private static string? PatchKind(MethodDefinition method)
    {
        if (Attributes(method, "HarmonyLib.HarmonyReversePatch").Any())
            return "reverse";
        foreach (string kind in new[] { "Prefix", "Postfix", "Transpiler", "Finalizer" })
        {
            if (method.Name == kind || Attributes(method, "HarmonyLib.Harmony" + kind).Any())
                return kind.ToLowerInvariant();
        }
        return null;
    }

    private sealed record ModTypeLocation(string Id, string Assembly, string Path, string Sha256);
    private sealed record PendingPatch(string Mod, string Handler, string Kind, bool CanSkip, string Type,
        string? Assembly, TargetSelector Selector);

    private void ResolveModPatches()
    {
        foreach (var pending in pendingPatches)
        {
            if (!modTypes.TryGetValue(pending.Type, out var locations))
                locations = new List<ModTypeLocation>();
            var choices = locations.Where(item => pending.Assembly is null || item.Assembly == pending.Assembly).Take(2).ToArray();
            string hint = pending.Handler + " → " + pending.Type;
            if (choices.Length != 1)
            {
                Note(pending.Mod, choices.Length == 0 ? "harmony-target-type-unmapped" : "harmony-target-type-ambiguous", hint);
                continue;
            }
            var location = choices[0];
            try
            {
                using var file = OpenMetadata(location.Path, 64L << 20);
                if (Fingerprint(file) != location.Sha256)
                {
                    Note(pending.Mod, "harmony-target-assembly-changed", hint);
                    continue;
                }
                using var module = ReadModule(file);
                var type = module.GetTypes().Single(item => item.FullName == pending.Type);
                string? target = GetPatchTarget(pending.Mod, pending.Handler, type, pending.Selector);
                if (target is not null)
                    modPatches.Add(new ModPatch(pending.Mod, pending.Handler, pending.Kind, target, pending.CanSkip, location.Id));
            }
            catch (Exception error) when (MetadataError(error))
            {
                Note(pending.Mod, "harmony-target-assembly-unreadable", hint);
            }
        }
    }

    private string? GetPatchTarget(string id, string hint, TypeDefinition type, TargetSelector selector)
    {
        string typeName = type.FullName;
        int methodType = selector.MethodType ?? 0;
        string? methodName = methodType switch
        {
            0 or 5 or 6 => selector.MethodName,
            1 => selector.MethodName is null ? null : "get_" + selector.MethodName,
            2 => selector.MethodName is null ? null : "set_" + selector.MethodName,
            3 => ".ctor",
            4 => ".cctor",
            _ => null
        };
        if (methodName is null)
        {
            Note(id, "harmony-target-member-undetermined", hint);
            return null;
        }

        var candidates = type.Methods.Where(method => method.Name == methodName);
        if (selector.Arguments is not null)
        {
            string[] arguments = selector.Arguments.Select((item, index) =>
            {
                string suffix = (selector.Variations?.ElementAtOrDefault(index) ?? 0) switch
                {
                    0 => "",
                    1 or 2 => "&",
                    3 => "*",
                    _ => throw new InvalidDataException("Unexpected argument modifier.")
                };
                return NormalizeType(item, out _) + suffix;
            }).ToArray();
            candidates = candidates.Where(item => item.Parameters.Select(parameter => parameter.ParameterType.FullName)
                .SequenceEqual(arguments, StringComparer.Ordinal));
        }
        var choices = candidates.Take(2).ToArray();
        if (choices.Length != 1)
        {
            Note(id, choices.Length == 0 ? "harmony-target-missing" : "harmony-overload-ambiguous",
                hint + " → " + typeName + "::" + methodName);
            return null;
        }
        var choice = choices[0];
        if (methodType is 5 or 6)
        {
            string attributeName = methodType == 5 ? "System.Runtime.CompilerServices.IteratorStateMachineAttribute"
                : "System.Runtime.CompilerServices.AsyncStateMachineAttribute";
            var machine = Attributes(choice, attributeName).FirstOrDefault();
            string? stateType = machine is null ? null : ReadArguments(machine).FirstOrDefault() as string;
            string? nestedName = stateType is null ? null : NormalizeType(stateType, out _);
            if (nestedName is null ||
                type.NestedTypes.SingleOrDefault(item => item.FullName == nestedName) is not { } nested ||
                nested.Methods.SingleOrDefault(method => method.Name == "MoveNext" && method.Parameters.Count == 0) is not { } moveNext)
            {
                Note(id, "state-machine-target-undetermined", hint + " → " + choice.FullName);
                return null;
            }
            choice = moveNext;
        }
        return choice.FullName;
    }

    private string? GameDestination(MethodReference reference, string id)
    {
        MethodReference method = reference.GetElementMethod();
        string? declaringAssembly = method.DeclaringType.GetElementType().Scope switch
        {
            AssemblyNameReference assembly => assembly.Name,
            ModuleDefinition module => module.Assembly?.Name.Name,
            _ => null
        };
        if (declaringAssembly != gameAssembly)
            return null;
        if (gameSignatures.Contains(method.FullName))
            return method.FullName;
        // Keep unresolved constructed generic or version-specific calls out of the exact edge set.
        Note(id, "game-call-unresolved", method.FullName);
        return null;
    }

    private static IEnumerable<MethodReference> MethodReferences(MethodDefinition method)
    {
        if (!method.HasBody)
            yield break;
        foreach (var instruction in method.Body.Instructions)
        {
            if ((instruction.OpCode.Code is Code.Call or Code.Callvirt or Code.Newobj or Code.Jmp) &&
                instruction.Operand is MethodReference reference)
                yield return reference;
        }
    }

    private void Note(string mod, string reason, string detail)
    {
        if (audit.Count >= MaxAudit)
            omittedAudit++;
        else
            audit.Add(new Audit(mod, reason, detail));
    }

    private static IEnumerable<CustomAttribute> Attributes(ICustomAttributeProvider provider, string fullName) =>
        provider.CustomAttributes.Where(attribute => attribute.AttributeType.FullName == fullName);

    private static ModuleDefinition ReadModule(Stream stream) =>
        ModuleDefinition.ReadModule(stream, new ReaderParameters { ReadingMode = ReadingMode.Deferred, ReadSymbols = false });

    private static string Fingerprint(Stream stream)
    {
        string hash = Convert.ToHexString(SHA256.HashData(stream)).ToLowerInvariant();
        stream.Position = 0;
        return hash;
    }

    private static FileStream OpenMetadata(string path, long maxBytes)
    {
        if (IsLink(path))
            throw new IOException("Linked assembly inputs are unsupported.");
        var file = new FileStream(path, FileMode.Open, FileAccess.Read, FileShare.Read);
        if (file.Length > 0 && file.Length <= maxBytes)
            return file;
        file.Dispose();
        throw new InvalidDataException("Assembly size is outside the supported range.");
    }

    private static bool IsLink(string path) => (File.GetAttributes(path) & FileAttributes.ReparsePoint) != 0;

    internal static bool MetadataError(Exception error) => error is IOException or InvalidDataException or UnauthorizedAccessException or
        BadImageFormatException or ArgumentException or IndexOutOfRangeException or InvalidOperationException or
        NotSupportedException or AssemblyResolutionException;

    internal static object?[] ReadArguments(CustomAttribute attribute)
    {
        // Decode only fixed arguments. Cecil's convenient ConstructorArguments property
        // can resolve external assemblies while decoding an enum.
        using var reader = new BinaryReader(new MemoryStream(attribute.GetBlob(), writable: false), Encoding.UTF8);
        if (reader.ReadUInt16() != 1)
            throw new InvalidDataException("Malformed custom attribute.");
        object?[] data = attribute.Constructor.Parameters.Select(parameter =>
            ReadArgument(reader, parameter.ParameterType)).ToArray();
        if (reader.ReadUInt16() != 0 || reader.BaseStream.Position != reader.BaseStream.Length)
            throw new InvalidDataException("Named metadata arguments are unsupported.");
        return data;
    }

    private static object? ReadArgument(BinaryReader reader, TypeReference type)
    {
        if (type is ArrayType array)
        {
            int count = reader.ReadInt32();
            if (count == -1)
                return null;
            if (count < 0 || count > 1024)
                throw new InvalidDataException("Unsupported attribute array length.");
            return Enumerable.Range(0, count).Select(_ => ReadArgument(reader, array.ElementType)).ToArray();
        }
        return type.FullName switch
        {
            "System.String" or "System.Type" => ReadString(reader),
            "System.Int32" or "HarmonyLib.MethodType" or "HarmonyLib.ArgumentType" or
                "BepInEx.BepInDependency/DependencyFlags" => reader.ReadInt32(),
            _ => throw new InvalidDataException("Unsupported attribute argument.")
        };
    }

    private static string? ReadString(BinaryReader reader)
    {
        int first = reader.ReadByte();
        if (first == 255)
            return null;
        int count = first switch
        {
            < 128 => first,
            < 192 => ((first & 63) << 8) | reader.ReadByte(),
            < 224 => ((first & 31) << 24) | (reader.ReadByte() << 16) |
                (reader.ReadByte() << 8) | reader.ReadByte(),
            _ => throw new InvalidDataException("Unsupported attribute string.")
        };
        if (count > 64 * 1024)
            throw new InvalidDataException("Attribute string exceeds the supported size.");
        byte[] data = reader.ReadBytes(count);
        if (data.Length != count)
            throw new EndOfStreamException();
        return Encoding.UTF8.GetString(data);
    }

    private static string NormalizeType(string value, out string? assembly)
    {
        string type = value.Trim();
        assembly = null;
        int separator = TypeSeparator(type, 0);
        if (separator < type.Length)
        {
            assembly = type[(separator + 1)..].Split(',', 2)[0].Trim();
            type = type[..separator].TrimEnd();
        }
        int first = type.IndexOf('[');
        if (first < 0 || !type[..first].Contains('`') || first + 1 >= type.Length ||
            type[first + 1] is ']' or ',' or '*')
            return type.Replace('+', '/');

        // Reflection stores constructed types as Name`N[[Argument, Assembly],...].
        // Cecil uses Name`N<Argument,...> in MethodDefinition.FullName.
        var arguments = new List<string>();
        int start = first + 1;
        while (start < type.Length)
        {
            int end = TypeSeparator(type, start);
            string argument = type[start..end].Trim();
            if (argument.StartsWith('[') && argument.EndsWith(']'))
                argument = argument[1..^1];
            if (argument.Length == 0)
                throw new InvalidDataException("A constructed selector type has no argument.");
            arguments.Add(NormalizeType(argument, out _));
            if (end >= type.Length)
                break;
            if (type[end] == ']')
                return type[..first].Replace('+', '/') + "<" + string.Join(",", arguments) + ">" + type[(end + 1)..];
            start = end + 1;
        }
        throw new InvalidDataException("A constructed selector type is incomplete.");
    }

    private static int TypeSeparator(string value, int start)
    {
        int depth = 0;
        for (int index = start; index < value.Length; index++)
        {
            switch (value[index])
            {
                case '[': depth++; break;
                case ',' or ']' when depth == 0: return index;
                case ']': depth--; break;
            }
        }
        return value.Length;
    }

    private sealed class TargetSelector
    {
        public string? DeclaringType, MethodName;
        public int? MethodType;
        public string[]? Arguments;
        public int[]? Variations;

        public void Merge(TargetSelector specific)
        {
            DeclaringType = specific.DeclaringType ?? DeclaringType;
            MethodName = specific.MethodName ?? MethodName;
            MethodType = specific.MethodType ?? MethodType;
            if (specific.Arguments is not null)
            {
                Arguments = specific.Arguments;
                Variations = specific.Variations;
            }
        }

        public void Accept(CustomAttribute attribute)
        {
            var values = ReadArguments(attribute);
            var parameters = attribute.Constructor.Parameters;
            bool hasStringType = parameters.Count >= 2 &&
                parameters[0].ParameterType.FullName == "System.String" &&
                parameters[1].ParameterType.FullName == "System.String";
            for (int index = 0; index < values.Length; index++)
            {
                if (values[index] is null)
                    continue;
                switch (parameters[index].ParameterType.FullName)
                {
                    case "System.String" when hasStringType && index == 0:
                    case "System.Type":
                        DeclaringType = (string)values[index]!;
                        break;
                    case "System.String":
                        MethodName = (string)values[index]!;
                        break;
                    case "HarmonyLib.MethodType":
                        MethodType = (int)values[index]!;
                        break;
                    case "System.Type[]":
                        Arguments = ((object?[])values[index]!).Select(item => item as string ??
                            throw new InvalidDataException("Missing argument type.")).ToArray();
                        Variations = null;
                        break;
                    case "HarmonyLib.ArgumentType[]":
                        Variations = ((object?[])values[index]!).Cast<int>().ToArray();
                        break;
                    default:
                        throw new InvalidDataException("Unsupported Harmony selector.");
                }
            }
        }
    }
}
