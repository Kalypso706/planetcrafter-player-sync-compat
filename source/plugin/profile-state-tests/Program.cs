using System;
using System.Diagnostics;
using System.IO;
using System.Linq;
using System.Threading;
using BepInEx;
using BepInEx.Bootstrap;
using BepInEx.Logging;
using Newtonsoft.Json.Linq;
using PlanetCrafterPlayerSync;

if (args.Length != 1 || !Path.IsPathRooted(args[0]) || !Directory.Exists(args[0]))
    throw new ArgumentException("Supply an existing absolute scratch directory for the fixture.");

const string session = "0123456789abcdef0123456789abcdef";
const string testSecret = "fixture-private-config";
var registry = Chainloader.PluginInfos;
var log = new ManualLogSource();
int checks = 0;
string file = Path.Combine(args[0], "PlayerSync", ProfileStatePublisher.FileName);
if (File.Exists(file))
    throw new IOException("Use a fresh scratch directory.");
using (var writer = new ProfileStatePublisher(args[0], session, log))
{
    var custom = new TestPlugin();
    custom.Config.Set("General", "Enabled", true);
    custom.Config.Set("General", "Secret", testSecret);
    Add("custom", "Custom.Example", "Private custom display title", custom);
    Add("inactive", "custom.inactive", "Inactive", new TestPlugin { isActiveAndEnabled = false });
    Add("unloaded", "custom.unloaded", "Unloaded", null);
    var celestial = new TestPlugin();
    celestial.Config.Set("General", "MasterEnabled", false);
    Add("celestial", "Example.Celestial", "Celestial Cycle", celestial);
    Add("duplicateA", "Duplicate.ID", "Ambiguous", new TestPlugin());
    Add("duplicateB", "duplicate.id", "Ambiguous", new TestPlugin());
    Add("invalid", "invalid/source", "Invalid", new TestPlugin());

    JObject first = WaitForSample(writer, 0);
    Require(first.Properties().Select(property => property.Name).SequenceEqual(
        new[] { "schema", "session", "generated", "sequence", "dropped", "mods" }), "Unexpected document keys.");
    Require((int)first["schema"] == 1 && (string)first["session"] == session &&
        Math.Abs(DateTimeOffset.UtcNow.ToUnixTimeMilliseconds() - (long)first["generated"]) < 5000,
        "The snapshot did not carry the bound game session and sampling time.");
    Require((int)first["dropped"] == 3, "Ambiguous and invalid identities must be counted.");
    var mods = (JArray)first["mods"];
    Require(mods.Select(row => (string)row["guid"]).SequenceEqual(
        new[] { "Custom.Example", "custom.inactive", "custom.unloaded", "Example.Celestial" }),
        "Custom identities were not sorted or ambiguous entries escaped.");
    Require(ReadState(mods[0]) == (2, 2, 2), "Custom plugin state is missing.");
    Require(ReadState(mods[1]) == (2, 1, 0), "Inactive Unity and unknown config were conflated.");
    Require(ReadState(mods[2]) == (1, 0, 0), "A missing instance must remain distinguishable.");
    Require(ReadState(mods[3]) == (2, 2, 1), "Known master switch was not read.");
    Require(mods.Cast<JObject>().All(row => row.Properties().Select(property => property.Name).SequenceEqual(
        new[] { "guid", "version", "loaded", "active", "enabled" })), "Unexpected plugin row keys.");
    Require(!File.ReadAllText(file).Contains(testSecret) && !File.ReadAllText(file).Contains("Private custom display title"),
        "Config contents or display names escaped into the runtime evidence.");

    custom.Config.Set("General", "Enabled", false);
    JObject second = WaitForSample(writer, (int)first["sequence"]);
    Require(ReadState(second["mods"][0]) == (2, 2, 1) && second["mods"][0]["reason"] == null,
        "An in-game config disable was missed or assigned an inferred reason.");
    if (Environment.GetEnvironmentVariable("PLAYER_SYNC_PROFILE_FIXTURE_EXPORT") == "1")
    {
        Console.WriteLine(first.ToString(Newtonsoft.Json.Formatting.None));
        Console.WriteLine(second.ToString(Newtonsoft.Json.Formatting.None));
    }

    Volatile.Write(ref custom.Config.Mutations, 1);
    JObject third = WaitForSample(writer, (int)second["sequence"]);
    Require(ReadState(third["mods"][0]) == (2, 2, 0) && (int)third["dropped"] == 4,
        "An inaccessible config must be audited and leave the runtime evidence available.");

    registry.Clear();
    for (int index = 0; index < ProfileStatePublisher.MaxRows + 2; index++)
        Add(index.ToString(), "example." + index.ToString("D3") + new string('x', 140), "Bounded", null);
    JObject capped = WaitForSample(writer, (int)third["sequence"]);
    Require(((JArray)capped["mods"]).Count == ProfileStatePublisher.MaxRows && (int)capped["dropped"] == 2,
        "The publication limit failed to account for omitted rows.");
    Require(new FileInfo(file).Length < ProfileStatePublisher.MaxBytes, "The byte bound was exceeded.");
}
Require(log.Messages.Any(message => message.Contains("written=4") && message.Contains("omitted=12")),
    "The publication ledger did not record the collected samples.");
Require(!Directory.EnumerateFiles(Path.GetDirectoryName(file), "*.tmp").Any(),
    "An atomic replacement left a temporary file behind.");
Console.WriteLine($"Profile runtime state passed {checks} checks.");

void Add(string key, string guid, string name, TestPlugin instance) =>
    registry.Add(key, new PluginInfo
    {
        Metadata = new PluginMetadata { GUID = guid, Name = name, Version = new Version(1, 2, 3) },
        Instance = instance
    });

JObject WaitForSample(ProfileStatePublisher writer, int previous)
{
    var timer = Stopwatch.StartNew();
    while (timer.Elapsed < TimeSpan.FromSeconds(8))
    {
        writer.Tick();
        if (File.Exists(file))
        {
            using var stream = new FileStream(file, FileMode.Open, FileAccess.Read, FileShare.ReadWrite | FileShare.Delete);
            using var reader = new StreamReader(stream);
            var document = JObject.Parse(reader.ReadToEnd());
            if ((int)document["sequence"] > previous)
            {
                // Give the publisher time to observe the worker's accounting.
                Thread.Sleep(20);
                writer.Tick();
                return document;
            }
        }
        Thread.Sleep(20);
    }
    throw new TimeoutException("The runtime state worker did not publish.");
}

static (int, int, int) ReadState(JToken row) => ((int)row["loaded"], (int)row["active"], (int)row["enabled"]);

void Require(bool condition, string message)
{
    if (!condition)
        throw new InvalidOperationException(message);
    checks++;
}
