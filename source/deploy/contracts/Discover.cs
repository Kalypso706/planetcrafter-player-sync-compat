using System.Text.Json;
using System.Text.RegularExpressions;
using Microsoft.CodeAnalysis;
using Microsoft.CodeAnalysis.CSharp;
using Microsoft.CodeAnalysis.CSharp.Syntax;
using Mono.Cecil;

sealed class Discover
{
    static readonly HashSet<string> Framework = new(StringComparer.Ordinal)
        { "mscorlib", "System", "System.Core", "netstandard" };
    readonly Dictionary<INamedTypeSymbol, HashSet<ISymbol>> types = new(SymbolEqualityComparer.Default);
    readonly Dictionary<string, AssemblyIdentity> assemblies = new(StringComparer.Ordinal);

    public static Catalog Read(string path, string[] references)
    {
        string build = File.ReadAllText(Path.Combine(path, "build.sh"));
        // Follow the logical compiler command just as build.sh does, including CRLF checkouts.
        string compilerLine = build.ReplaceLineEndings("\n").Replace("\\\n", "")
            .Split('\n').Single(line => line.TrimStart().StartsWith("dotnet \"$compiler\" ", StringComparison.Ordinal));
        var sources = Regex.Matches(compilerLine, @"(?<!\S)[A-Za-z][A-Za-z0-9_]*\.cs(?=\s|$)")
            .Select(match => match.Value).ToArray();
        if (sources.Length == 0 || !sources.Contains("PlayerSyncPlugin.cs") ||
            sources.Length != sources.Distinct(StringComparer.Ordinal).Count() ||
            sources.Length != Regex.Matches(compilerLine, @"\.cs\b").Count)
            throw new InvalidOperationException("Expected the complete list of distinct bridge source files in build.sh.");
        Console.Error.WriteLine($"Discovering bridge contracts from {sources.Length} source files.");
        var trees = sources.Select(source =>
            CSharpSyntaxTree.ParseText(File.ReadAllText(Path.Combine(path, source)), path: source)).ToArray();
        var compilation = CSharpCompilation.Create("PlayerSyncPlugin", trees,
            references.Select(file => MetadataReference.CreateFromFile(file)),
            new CSharpCompilationOptions(OutputKind.DynamicallyLinkedLibrary));
        var errors = compilation.GetDiagnostics().Where(d => d.Severity == DiagnosticSeverity.Error).ToArray();
        if (errors.Length > 0) throw new InvalidOperationException(string.Join("\n", errors.Select(d => d.ToString())));
        var collect = new Discover();
        foreach (var reference in compilation.References)
            collect.NoteAssembly(compilation.GetAssemblyOrModuleSymbol(reference) as IAssemblySymbol);
        foreach (var tree in trees)
        {
            var model = compilation.GetSemanticModel(tree);
            foreach (var node in tree.GetRoot().DescendantNodes())
            {
                if (node is ExpressionSyntax or AttributeSyntax or ConstructorInitializerSyntax)
                {
                    var symbol = model.GetSymbolInfo(node).Symbol;
                    collect.Add(symbol);
                    if (symbol == null && node.Parent is ArgumentSyntax { Parent.Parent: InvocationExpressionSyntax call } &&
                        call.Expression is IdentifierNameSyntax identifier && identifier.Identifier.ValueText == "nameof")
                        foreach (var member in model.GetMemberGroup(node)) collect.Add(member);
                    var type = model.GetTypeInfo(node);
                    collect.ScanType(type.Type);
                    collect.ScanType(type.ConvertedType);
                }
                if (node is ExpressionSyntax expression)
                    collect.Add(model.GetConversion(expression).MethodSymbol);
                if (node is TypeDeclarationSyntax declaration && model.GetDeclaredSymbol(declaration) is INamedTypeSymbol declaringType)
                {
                    if (declaringType.TypeKind == TypeKind.Class && declaringType.BaseType is INamedTypeSymbol baseType)
                        collect.Add(baseType.InstanceConstructors.FirstOrDefault(c => c.Parameters.Length == 0 && Visible(c)));
                    foreach (var iface in declaringType.AllInterfaces)
                        foreach (var member in iface.GetMembers())
                            if (declaringType.FindImplementationForInterfaceMember(member) != null)
                                collect.Add(member);
                }
                if (node is CommonForEachStatementSyntax loop)
                {
                    var info = model.GetForEachStatementInfo(loop);
                    collect.Add(info.GetEnumeratorMethod);
                    collect.Add(info.MoveNextMethod);
                    collect.Add(info.CurrentProperty);
                    collect.Add(info.DisposeMethod);
                }
            }
        }
        return collect.Output();
    }

    void NoteAssembly(IAssemblySymbol assembly)
    {
        if (assembly != null && assembly.Name != "PlayerSyncPlugin")
            assemblies[assembly.Name] = assembly.Identity;
    }

    static bool Visible(ISymbol symbol) => symbol.DeclaredAccessibility is Accessibility.Public or
        Accessibility.Protected or Accessibility.ProtectedOrInternal;

    static bool VisibleType(INamedTypeSymbol type) =>
        Visible(type) && (type.ContainingType == null || VisibleType(type.ContainingType));

    void Add(ISymbol symbol)
    {
        if (symbol is IAliasSymbol alias) symbol = alias.Target;
        if (symbol is INamedTypeSymbol named)
        {
            ScanType(named);
            return;
        }
        if (symbol is IMethodSymbol reduced && reduced.ReducedFrom != null) symbol = reduced.ReducedFrom;
        if (symbol is IMethodSymbol { IsImplicitlyDeclared: true, MethodKind: MethodKind.Constructor, ContainingType.IsValueType: true })
            return;
        if (symbol is not (IMethodSymbol or IFieldSymbol or IPropertySymbol or IEventSymbol)) return;
        symbol = symbol.OriginalDefinition;
        if (symbol.ContainingType == null || !Visible(symbol)) return;
        ScanType(symbol.ContainingType);
        if (!types.TryGetValue(symbol.ContainingType, out var members) || !members.Add(symbol)) return;
        switch (symbol)
        {
            case IFieldSymbol field:
                ScanType(field.Type);
                break;
            case IMethodSymbol method:
                ScanType(method.ReturnType);
                foreach (var p in method.Parameters)
                {
                    ScanType(p.Type);
                    foreach (var modifier in p.CustomModifiers.Concat(p.RefCustomModifiers)) ScanType(modifier.Modifier);
                }
                foreach (var modifier in method.ReturnTypeCustomModifiers.Concat(method.RefCustomModifiers))
                    ScanType(modifier.Modifier);
                foreach (var param in method.TypeParameters) ScanConstraints(param);
                if (method.IsOverride) Add(method.OverriddenMethod);
                break;
            case IPropertySymbol property:
                ScanType(property.Type);
                Add(property.GetMethod);
                Add(property.SetMethod);
                break;
            case IEventSymbol ev:
                ScanType(ev.Type);
                Add(ev.AddMethod);
                Add(ev.RemoveMethod);
                break;
        }
    }

    void ScanConstraints(ITypeParameterSymbol param)
    {
        foreach (var type in param.ConstraintTypes) ScanType(type);
    }

    void ScanType(ITypeSymbol type)
    {
        switch (type)
        {
            case IArrayTypeSymbol array:
                ScanType(array.ElementType);
                return;
            case IPointerTypeSymbol pointer:
                ScanType(pointer.PointedAtType);
                return;
            case INamedTypeSymbol named:
                foreach (var arg in named.TypeArguments) if (arg is not ITypeParameterSymbol) ScanType(arg);
                var def = named.OriginalDefinition;
                var assembly = def.ContainingAssembly;
                NoteAssembly(assembly);
                if (assembly == null || assembly.Name == "PlayerSyncPlugin" || Framework.Contains(assembly.Name) ||
                    !VisibleType(def) || types.ContainsKey(def)) return;
                types.Add(def, new HashSet<ISymbol>(SymbolEqualityComparer.Default));
                ScanType(def.ContainingType);
                ScanType(def.BaseType);
                foreach (var iface in def.Interfaces.Where(VisibleType)) ScanType(iface);
                foreach (var param in def.TypeParameters) ScanConstraints(param);
                if (def.TypeKind == TypeKind.Delegate)
                {
                    Add(def.DelegateInvokeMethod);
                    foreach (var ctor in def.InstanceConstructors) Add(ctor);
                }
                if (def.TypeKind == TypeKind.Enum)
                    Add(def.GetMembers("value__").FirstOrDefault());
                return;
        }
    }

    Catalog Output() => new(
        assemblies.Values.OrderBy(a => a.Name, StringComparer.Ordinal).Select(a =>
            new AssemblyId(a.Name, a.Version.ToString(), a.CultureName,
                Convert.ToHexString(a.PublicKey.AsSpan()), Convert.ToHexString(a.PublicKeyToken.AsSpan()))).ToArray(),
        assemblies.Values.Where(a => !Framework.Contains(a.Name)).OrderBy(a => a.Name, StringComparer.Ordinal).Select(a =>
            new AssemblyDecl(a.Name, types.Where(pair => pair.Key.ContainingAssembly.Name == a.Name)
                .OrderBy(pair => MetadataName(pair.Key), StringComparer.Ordinal)
                .Select(pair => Describe(pair.Key, pair.Value)).ToArray())).ToArray());

    static string MetadataName(INamedTypeSymbol type) => type.ContainingType != null
        ? MetadataName(type.ContainingType) + "/" + type.MetadataName
        : (type.ContainingNamespace.IsGlobalNamespace ? "" : type.ContainingNamespace.ToDisplayString() + ".") + type.MetadataName;

    static IEnumerable<T> Flatten<T>(INamedTypeSymbol type, Func<INamedTypeSymbol, IEnumerable<T>> select)
    {
        if (type.ContainingType != null)
            foreach (var item in Flatten(type.ContainingType, select)) yield return item;
        foreach (var item in select(type)) yield return item;
    }

    static TypeRef Ref(ITypeSymbol type)
    {
        if (type == null) return null;
        switch (type)
        {
            case IArrayTypeSymbol array:
                return new TypeRef("array", Item: Ref(array.ElementType), Rank: array.Rank);
            case IPointerTypeSymbol pointer:
                return new TypeRef("pointer", Item: Ref(pointer.PointedAtType));
            case ITypeParameterSymbol param:
                int position = param.Ordinal;
                if (param.TypeParameterKind == TypeParameterKind.Type)
                    for (var parent = param.ContainingType.ContainingType; parent != null; parent = parent.ContainingType)
                        position += parent.Arity;
                return new TypeRef(param.TypeParameterKind == TypeParameterKind.Method ? "methodParameter" : "typeParameter",
                    Rank: position);
            case INamedTypeSymbol named:
                var def = named.OriginalDefinition;
                var namedArgs = SymbolEqualityComparer.Default.Equals(def, named) ? null :
                    Flatten(named, n => n.TypeArguments.Select(Ref)).ToArray();
                return new TypeRef(MetadataName(def), def.ContainingAssembly.Name, Args: namedArgs, Value: def.IsValueType);
            default:
                throw new InvalidOperationException("Unhandled contract type kind " + type.Kind);
        }
    }

    static TypeRef WithModifiers(TypeRef type, IEnumerable<CustomModifier> modifiers)
    {
        foreach (var modifier in modifiers.Reverse())
            type = new TypeRef(modifier.IsOptional ? "modOpt" : "modReq", Item: type, Args: new[] { Ref(modifier.Modifier) });
        return type;
    }

    static TypeRef Argument(ITypeSymbol symbol, RefKind kind, IEnumerable<CustomModifier> modifiers,
        IEnumerable<CustomModifier> referenceModifiers)
    {
        var type = WithModifiers(Ref(symbol), modifiers);
        if (kind != RefKind.None) type = new TypeRef("byRef", Item: type);
        return WithModifiers(type, referenceModifiers);
    }

    static GenericDecl Generic(ITypeParameterSymbol param)
    {
        var flags = param.Variance switch
        {
            VarianceKind.In => GenericParameterAttributes.Contravariant,
            VarianceKind.Out => GenericParameterAttributes.Covariant,
            _ => GenericParameterAttributes.NonVariant
        };
        if (param.HasReferenceTypeConstraint) flags |= GenericParameterAttributes.ReferenceTypeConstraint;
        if (param.HasValueTypeConstraint) flags |= GenericParameterAttributes.NotNullableValueTypeConstraint;
        if (param.HasConstructorConstraint || param.HasValueTypeConstraint) flags |= GenericParameterAttributes.DefaultConstructorConstraint;
        return new GenericDecl(param.Name, (int)flags, param.ConstraintTypes.Select(Ref).ToArray());
    }

    static JsonElement? Constant(bool has, object value) => has ? JsonSerializer.SerializeToElement(value) : null;

    static TypeDecl Describe(INamedTypeSymbol def, HashSet<ISymbol> members)
    {
        TypeAttributes flags = def.ContainingType == null ? TypeAttributes.Public :
            def.DeclaredAccessibility == Accessibility.Public ? TypeAttributes.NestedPublic : TypeAttributes.NestedFamily;
        if (def.TypeKind == TypeKind.Interface) flags |= TypeAttributes.Interface | TypeAttributes.Abstract;
        if (def.IsStatic || def.IsAbstract) flags |= TypeAttributes.Abstract;
        if (def.IsStatic || def.IsSealed || def.IsValueType) flags |= TypeAttributes.Sealed;
        var fields = members.OfType<IFieldSymbol>().OrderBy(f => f.MetadataName, StringComparer.Ordinal)
            .Select(f =>
            {
                FieldAttributes attrs = f.DeclaredAccessibility == Accessibility.Public ? FieldAttributes.Public : FieldAttributes.Family;
                if (f.IsStatic) attrs |= FieldAttributes.Static;
                if (f.IsReadOnly) attrs |= FieldAttributes.InitOnly;
                if (f.IsConst) attrs |= FieldAttributes.Literal | FieldAttributes.HasDefault;
                return new FieldDecl(f.MetadataName, Ref(f.Type), (int)attrs, Constant(f.HasConstantValue, f.ConstantValue));
            }).ToList();
        if (def.TypeKind == TypeKind.Enum && !fields.Any(f => f.Name == "value__"))
            fields.Add(new FieldDecl("value__", Ref(def.EnumUnderlyingType),
                (int)(FieldAttributes.Public | FieldAttributes.SpecialName | FieldAttributes.RTSpecialName), null));
        return new TypeDecl(MetadataName(def), (int)flags, Ref(def.BaseType),
            def.Interfaces.Where(VisibleType).Select(Ref).ToArray(),
            Flatten(def, d => d.TypeParameters.Select(Generic)).ToArray(), fields.ToArray(),
            members.OfType<IMethodSymbol>().OrderBy(Key, StringComparer.Ordinal).Select(DescribeMethod).ToArray(),
            members.OfType<IPropertySymbol>().OrderBy(Key, StringComparer.Ordinal).Select(p =>
                new PropertyDecl(p.MetadataName, Ref(p.Type), Accessor(p.GetMethod), Accessor(p.SetMethod), p.IsIndexer)).ToArray(),
            members.OfType<IEventSymbol>().OrderBy(Key, StringComparer.Ordinal).Select(e =>
                new EventDecl(e.MetadataName, Ref(e.Type), Accessor(e.AddMethod), Accessor(e.RemoveMethod))).ToArray());
    }

    static string Key(ISymbol symbol) => symbol.GetDocumentationCommentId() ?? symbol.ToDisplayString();
    static string Accessor(IMethodSymbol method) => method != null && Visible(method) ? Key(method) : null;

    static MethodDecl DescribeMethod(IMethodSymbol method)
    {
        MethodAttributes attrs = method.DeclaredAccessibility == Accessibility.Public
            ? MethodAttributes.Public : MethodAttributes.Family;
        attrs |= MethodAttributes.HideBySig;
        if (method.IsStatic) attrs |= MethodAttributes.Static;
        if (method.IsVirtual || method.IsAbstract || method.IsOverride) attrs |= MethodAttributes.Virtual;
        if ((method.IsVirtual || method.IsAbstract) && !method.IsOverride) attrs |= MethodAttributes.NewSlot;
        if (method.IsAbstract) attrs |= MethodAttributes.Abstract;
        if (method.IsSealed) attrs |= MethodAttributes.Final;
        if (method.MethodKind is MethodKind.Constructor or MethodKind.StaticConstructor)
            attrs |= MethodAttributes.SpecialName | MethodAttributes.RTSpecialName;
        if (method.AssociatedSymbol != null || method.MethodKind is MethodKind.UserDefinedOperator or MethodKind.Conversion)
            attrs |= MethodAttributes.SpecialName;
        var impl = method.ContainingType.TypeKind == TypeKind.Delegate
            ? MethodImplAttributes.Runtime : MethodImplAttributes.IL;
        return new MethodDecl(Key(method), method.MetadataName,
            Argument(method.ReturnType, method.RefKind, method.ReturnTypeCustomModifiers, method.RefCustomModifiers),
            (int)attrs, (int)impl, method.TypeParameters.Select(Generic).ToArray(),
            method.Parameters.Select(p => new ParameterDecl(p.Name, Argument(p.Type, p.RefKind, p.CustomModifiers, p.RefCustomModifiers),
                (int)((p.RefKind == RefKind.Out ? ParameterAttributes.Out : p.RefKind == RefKind.In ? ParameterAttributes.In : 0) |
                    (p.IsOptional ? ParameterAttributes.Optional : 0) |
                    (p.HasExplicitDefaultValue ? ParameterAttributes.HasDefault : 0)),
                Constant(p.HasExplicitDefaultValue, p.HasExplicitDefaultValue ? p.ExplicitDefaultValue : null), p.IsParams)).ToArray(),
            method.IsExtensionMethod);
    }
}
