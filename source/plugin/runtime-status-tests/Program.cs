using System;
using System.IO;
using System.Linq;
using System.Threading.Tasks;
using BepInEx.Logging;
using Newtonsoft.Json.Linq;
using PlanetCrafterPlayerSync;

if (args.Length != 1 || !Path.IsPathRooted(args[0]) || !Directory.Exists(args[0]))
    throw new ArgumentException("Supply an existing absolute scratch directory for the fixture.");
string root = args[0];
string file = Path.Combine(root, "PlayerSync", RuntimeModPublisher.FileName);
if (File.Exists(file))
    throw new IOException("Use a fresh scratch directory.");
const string session = "0123456789abcdef0123456789abcdef";
const string source = "Inventory Stacking";
var before = new RuntimeModSnapshot(1, 1, 0, 500, 1000,
    new[] { new RuntimeModRow(source, 2, 2) }, Array.Empty<RuntimeModTransition>());
var after = new RuntimeModSnapshot(2, 1, 0, 1000, 1000,
    new[] { new RuntimeModRow(source, 2, 1) }, new[] { new RuntimeModTransition(source, "disable", 500, 950) });
using var publisher = new RuntimeModPublisher(root, session, new ManualLogSource());
publisher.Tick(after, before);
for (int i = 0; i < 100 && !File.Exists(file); i++)
{
    await Task.Delay(20);
    publisher.Tick(after, before);
}
var document = JObject.Parse(File.ReadAllText(file));
var current = (JObject)document["snapshot"];
var error = (JObject)document["lastError"];
ExactKeys(document, "session", "generated", "snapshot", "lastError");
ExactKeys(current, "version", "sequence", "unknown", "dropped", "mods", "changes");
ExactKeys(error, "version", "sequence", "unknown", "dropped", "mods", "changes");
ExactKeys((JObject)current["mods"][0], "source", "active", "enabled");
ExactKeys((JObject)current["changes"][0], "source", "kind", "ageMs");
if ((string)document["session"] != session || (long)document["generated"] < 1000000 ||
    (int)current["sequence"] != 2 || (int)error["sequence"] != 1 ||
    (int)error["mods"][0]["enabled"] != 2 || (int)current["mods"][0]["enabled"] != 1 ||
    (int)current["changes"][0]["ageMs"] != 50)
    throw new Exception("Runtime fixture does not preserve current and last-error state.");
Console.WriteLine(file);

static void ExactKeys(JObject obj, params string[] fields)
{
    if (!obj.Properties().Select(property => property.Name).OrderBy(name => name, StringComparer.Ordinal)
        .SequenceEqual(fields.OrderBy(name => name, StringComparer.Ordinal)))
        throw new Exception("Runtime fixture has an unexpected property.");
}
