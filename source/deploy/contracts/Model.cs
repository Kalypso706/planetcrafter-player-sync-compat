using System.Text.Json;

record AssemblyId(string Name, string Version, string Culture, string PublicKey, string PublicKeyToken);
record Catalog(AssemblyId[] References, AssemblyDecl[] Assemblies);
record AssemblyDecl(string Name, TypeDecl[] Types);
record TypeRef(string Name, string Assembly = null, TypeRef Item = null, int Rank = 0, TypeRef[] Args = null,
    bool Value = false);
record GenericDecl(string Name, int Flags, TypeRef[] Constraints);
record ParameterDecl(string Name, TypeRef Type, int Flags, JsonElement? Default, bool Variadic);
record FieldDecl(string Name, TypeRef Type, int Flags, JsonElement? Value);
record MethodDecl(string Key, string Name, TypeRef Type, int Flags, int Impl, GenericDecl[] Generic,
    ParameterDecl[] Parameters, bool Extension);
record PropertyDecl(string Name, TypeRef Type, string Get, string Set, bool Indexer);
record EventDecl(string Name, TypeRef Type, string Add, string Remove);
record TypeDecl(string Name, int Flags, TypeRef Base, TypeRef[] Interfaces, GenericDecl[] Generic,
    FieldDecl[] Fields, MethodDecl[] Methods, PropertyDecl[] Properties, EventDecl[] Events);
