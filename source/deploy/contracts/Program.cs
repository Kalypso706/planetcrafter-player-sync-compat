using System.Text.Json;

var options = new JsonSerializerOptions
{
    WriteIndented = true,
    DefaultIgnoreCondition = System.Text.Json.Serialization.JsonIgnoreCondition.WhenWritingDefault,
    PropertyNamingPolicy = JsonNamingPolicy.CamelCase
};
if (args.Length >= 5 && args[0] == "discover")
{
    string pluginDirectory = args[1], output = args[2];
    File.WriteAllText(output, JsonSerializer.Serialize(Discover.Read(pluginDirectory, args[3..]), options) + "\n");
}
else if (args.Length == 3 && args[0] == "emit")
{
    var catalog = JsonSerializer.Deserialize<Catalog>(File.ReadAllText(args[1]), options);
    Emit.Write(catalog, args[2]);
}
else
{
    Console.Error.WriteLine("Contracts discover PLUGIN_DIRECTORY CATALOG_JSON REFERENCE_DLL...");
    Console.Error.WriteLine("Contracts emit CATALOG_JSON OUTPUT_DIRECTORY");
    return 2;
}
return 0;
