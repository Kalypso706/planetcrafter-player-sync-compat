using System.Text.Json;
using Mono.Cecil;
using Mono.Cecil.Cil;

sealed class Emit
{
    readonly AssemblyDefinition assembly;
    readonly ModuleDefinition module;
    readonly Dictionary<string, AssemblyNameReference> refs;
    readonly Dictionary<string, TypeDefinition> types = new(StringComparer.Ordinal);
    readonly HashSet<string> extensionTypes = new(StringComparer.Ordinal);

    Emit(AssemblyDecl shape, AssemblyId[] references)
    {
        var id = references.Single(r => r.Name == shape.Name);
        var name = new AssemblyNameDefinition(id.Name, Version.Parse(id.Version));
        if (!string.IsNullOrEmpty(id.Culture)) name.Culture = id.Culture;
        if (!string.IsNullOrEmpty(id.PublicKey)) name.PublicKey = Convert.FromHexString(id.PublicKey);
        assembly = AssemblyDefinition.CreateAssembly(name, shape.Name, ModuleKind.Dll);
        module = assembly.MainModule;
        refs = references.ToDictionary(r => r.Name, ToReference, StringComparer.Ordinal);
    }

    static AssemblyNameReference ToReference(AssemblyId id)
    {
        var result = new AssemblyNameReference(id.Name, Version.Parse(id.Version));
        if (!string.IsNullOrEmpty(id.Culture)) result.Culture = id.Culture;
        if (!string.IsNullOrEmpty(id.PublicKeyToken)) result.PublicKeyToken = Convert.FromHexString(id.PublicKeyToken);
        return result;
    }

    public static void Write(Catalog catalog, string directory)
    {
        Directory.CreateDirectory(directory);
        foreach (var shape in catalog.Assemblies)
        {
            var output = new Emit(shape, catalog.References);
            output.WriteAssembly(shape, Path.Combine(directory, shape.Name + ".dll"));
        }
    }

    void WriteAssembly(AssemblyDecl shape, string path)
    {
        foreach (var data in shape.Types) Declare(data);
        foreach (var data in shape.Types) Populate(data);
        AddAttribute(assembly, "System.Runtime.CompilerServices.ReferenceAssemblyAttribute");
        if (extensionTypes.Count > 0) AddAttribute(assembly, "System.Runtime.CompilerServices.ExtensionAttribute");
        using var image = new MemoryStream();
        assembly.Write(image, new WriterParameters { DeterministicMvid = true });
        image.Position = 0;
        using var destination = new FileStream(path, FileMode.CreateNew, FileAccess.Write, FileShare.None);
        image.CopyTo(destination);
    }

    static (string Space, string Name) SplitName(string fullName)
    {
        int sep = fullName.LastIndexOf('.');
        return sep < 0 ? ("", fullName) : (fullName[..sep], fullName[(sep + 1)..]);
    }

    void Declare(TypeDecl data)
    {
        int sep = data.Name.LastIndexOf('/');
        TypeDefinition owner = sep < 0 ? null : types[data.Name[..sep]];
        var (space, name) = sep < 0 ? SplitName(data.Name) : ("", data.Name[(sep + 1)..]);
        var def = new TypeDefinition(space, name, (TypeAttributes)data.Flags);
        if (owner == null) module.Types.Add(def);
        else owner.NestedTypes.Add(def);
        AddGenerics(def, data.Generic);
        types[data.Name] = def;
    }

    static void AddGenerics(IGenericParameterProvider owner, GenericDecl[] parameters)
    {
        foreach (var param in parameters)
            owner.GenericParameters.Add(new GenericParameter(param.Name, owner)
                { Attributes = (GenericParameterAttributes)param.Flags });
    }

    void AddConstraints(IGenericParameterProvider owner, GenericDecl[] parameters, TypeDefinition type, MethodDefinition method = null)
    {
        for (int i = 0; i < parameters.Length; i++)
            foreach (var constraint in parameters[i].Constraints)
                owner.GenericParameters[i].Constraints.Add(new GenericParameterConstraint(Ref(constraint, type, method)));
    }

    void Populate(TypeDecl data)
    {
        var type = types[data.Name];
        if (data.Base != null) type.BaseType = Ref(data.Base, type);
        foreach (var iface in data.Interfaces)
            type.Interfaces.Add(new InterfaceImplementation(Ref(iface, type)));
        AddConstraints(type, data.Generic, type);
        foreach (var f in data.Fields)
        {
            var field = new FieldDefinition(f.Name, (FieldAttributes)f.Flags, Ref(f.Type, type));
            if (f.Value.HasValue) field.Constant = Constant(f.Value.Value, field.FieldType);
            type.Fields.Add(field);
        }
        var methods = new Dictionary<string, MethodDefinition>(StringComparer.Ordinal);
        foreach (var m in data.Methods)
        {
            var method = new MethodDefinition(m.Name, (MethodAttributes)m.Flags, module.TypeSystem.Void)
                { ImplAttributes = (MethodImplAttributes)m.Impl };
            type.Methods.Add(method);
            AddGenerics(method, m.Generic);
            AddConstraints(method, m.Generic, type, method);
            method.ReturnType = Ref(m.Type, type, method);
            foreach (var p in m.Parameters)
            {
                var param = new ParameterDefinition(p.Name, (ParameterAttributes)p.Flags, Ref(p.Type, type, method));
                if (p.Default.HasValue) param.Constant = Constant(p.Default.Value, param.ParameterType);
                if (p.Variadic) AddAttribute(param, "System.ParamArrayAttribute");
                method.Parameters.Add(param);
            }
            if (!method.IsAbstract && !method.IsRuntime)
            {
                var il = method.Body.GetILProcessor();
                il.Emit(OpCodes.Ldnull);
                il.Emit(OpCodes.Throw);
            }
            if (m.Extension)
            {
                AddAttribute(method, "System.Runtime.CompilerServices.ExtensionAttribute");
                if (extensionTypes.Add(type.FullName))
                    AddAttribute(type, "System.Runtime.CompilerServices.ExtensionAttribute");
            }
            methods[m.Key] = method;
        }
        foreach (var p in data.Properties)
        {
            var prop = new PropertyDefinition(p.Name, PropertyAttributes.None, Ref(p.Type, type));
            if (p.Get != null) prop.GetMethod = methods[p.Get];
            if (p.Set != null) prop.SetMethod = methods[p.Set];
            type.Properties.Add(prop);
            if (p.Indexer && !type.CustomAttributes.Any(a => a.AttributeType.FullName == "System.Reflection.DefaultMemberAttribute"))
                AddAttribute(type, "System.Reflection.DefaultMemberAttribute", p.Name);
        }
        foreach (var e in data.Events)
        {
            var ev = new EventDefinition(e.Name, EventAttributes.None, Ref(e.Type, type));
            if (e.Add != null) ev.AddMethod = methods[e.Add];
            if (e.Remove != null) ev.RemoveMethod = methods[e.Remove];
            type.Events.Add(ev);
        }
    }

    void AddAttribute(ICustomAttributeProvider provider, string name, string argument = null)
    {
        var type = Ref(new TypeRef(name, "mscorlib"), null);
        var ctor = new MethodReference(".ctor", module.TypeSystem.Void, type) { HasThis = true };
        if (argument != null) ctor.Parameters.Add(new ParameterDefinition(module.TypeSystem.String));
        var attr = new CustomAttribute(ctor);
        if (argument != null) attr.ConstructorArguments.Add(new CustomAttributeArgument(module.TypeSystem.String, argument));
        provider.CustomAttributes.Add(attr);
    }

    TypeReference Ref(TypeRef signature, TypeDefinition type, MethodDefinition method = null)
    {
        if (signature.Item != null)
        {
            var element = Ref(signature.Item, type, method);
            return signature.Name switch
            {
                "array" => new ArrayType(element, signature.Rank),
                "pointer" => new PointerType(element),
                "byRef" => new ByReferenceType(element),
                "modOpt" => new OptionalModifierType(Ref(signature.Args[0], type, method), element),
                "modReq" => new RequiredModifierType(Ref(signature.Args[0], type, method), element),
                _ => throw new InvalidOperationException("Unknown compound type " + signature.Name)
            };
        }
        if (signature.Name == "methodParameter") return method.GenericParameters[signature.Rank];
        if (signature.Name == "typeParameter") return type.GenericParameters[signature.Rank];
        TypeReference result;
        if (signature.Assembly == assembly.Name.Name)
            result = types[signature.Name];
        else if (signature.Assembly == "mscorlib" && Primitive(signature.Name) is TypeReference primitive)
            result = primitive;
        else
        {
            var scope = module.AssemblyReferences.FirstOrDefault(r => r.Name == signature.Assembly);
            if (scope == null)
            {
                scope = refs[signature.Assembly];
                module.AssemblyReferences.Add(scope);
            }
            result = External(signature.Name, scope, signature.Value);
        }
        if (signature.Args != null)
        {
            var generic = new GenericInstanceType(result);
            foreach (var arg in signature.Args) generic.GenericArguments.Add(Ref(arg, type, method));
            result = generic;
        }
        return result;
    }

    TypeReference External(string fullName, AssemblyNameReference scope, bool valueType)
    {
        int sep = fullName.LastIndexOf('/');
        if (sep >= 0)
            return new TypeReference("", fullName[(sep + 1)..], module, scope, valueType)
                { DeclaringType = External(fullName[..sep], scope, false) };
        var (space, name) = SplitName(fullName);
        return new TypeReference(space, name, module, scope, valueType);
    }

    TypeReference Primitive(string name) => name switch
    {
        "System.Void" => module.TypeSystem.Void,
        "System.Object" => module.TypeSystem.Object,
        "System.String" => module.TypeSystem.String,
        "System.Boolean" => module.TypeSystem.Boolean,
        "System.Char" => module.TypeSystem.Char,
        "System.Byte" => module.TypeSystem.Byte,
        "System.SByte" => module.TypeSystem.SByte,
        "System.Int16" => module.TypeSystem.Int16,
        "System.UInt16" => module.TypeSystem.UInt16,
        "System.Int32" => module.TypeSystem.Int32,
        "System.UInt32" => module.TypeSystem.UInt32,
        "System.Int64" => module.TypeSystem.Int64,
        "System.UInt64" => module.TypeSystem.UInt64,
        "System.Single" => module.TypeSystem.Single,
        "System.Double" => module.TypeSystem.Double,
        "System.IntPtr" => module.TypeSystem.IntPtr,
        "System.UIntPtr" => module.TypeSystem.UIntPtr,
        _ => null
    };

    static object Constant(JsonElement value, TypeReference type)
    {
        if (value.ValueKind == JsonValueKind.Null) return null;
        return type.FullName switch
        {
            "System.Boolean" => value.GetBoolean(),
            "System.Char" => value.GetString().Single(),
            "System.String" => value.GetString(),
            "System.Byte" => value.GetByte(),
            "System.SByte" => value.GetSByte(),
            "System.Int16" => value.GetInt16(),
            "System.UInt16" => value.GetUInt16(),
            "System.UInt32" => value.GetUInt32(),
            "System.Int64" => value.GetInt64(),
            "System.UInt64" => value.GetUInt64(),
            "System.Single" => value.GetSingle(),
            "System.Double" => value.GetDouble(),
            _ => value.GetInt32()
        };
    }
}
