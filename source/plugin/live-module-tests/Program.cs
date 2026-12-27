using System;
using System.IO;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using System.Threading;
using BepInEx;
using BepInEx.Bootstrap;
using BepInEx.Logging;
using PlanetCrafterPlayerSync;

if (args.Length != 3)
    throw new ArgumentException("Provide the built InventoryOne.dll, InventoryTwo.dll and DroneOne.dll test fixtures.");
string root = Path.Combine(Path.GetTempPath(), "playersync-live-module-" + Guid.NewGuid().ToString("N"));
string modules = Path.Combine(root, "PlayerSync", "repair-modules");
Directory.CreateDirectory(modules);
using var signer = RSA.Create(3072);
int checks = 0;
long now = DateTimeOffset.UtcNow.ToUnixTimeSeconds();
string inventoryHash = new string('a', 64), droneHash = new string('b', 64);
const string Inventory = "Example.Inventory", Drones = "example.drones";
const string InventoryRepair = "demo-storage", DroneRepair = "demo-automation";
var inventory = new FixtureGamePlugin { RepairValue = 5 };
var drones = new FixtureGamePlugin { RepairValue = 8 };
Chainloader.PluginInfos["Example.Inventory"] = Plugin(Inventory, "1.2.3", inventory);
Chainloader.PluginInfos[Drones] = Plugin(Drones, "2.3.4", drones);
var kit = new[]
{
    new LiveRepairBuild { guid = "example.inventory", version = "1.2.3", sha256 = inventoryHash },
    new LiveRepairBuild { guid = Drones, version = "2.3.4", sha256 = droneHash }
};
bool verifiedLiveInstance = true;
var capturedModule = inventory.GetType().Assembly.ManifestModule.ModuleVersionId;
string LoadedHash(string guid, string version, Guid module) =>
    !verifiedLiveInstance || module != capturedModule ? null :
    guid == Inventory && version == "1.2.3" ? inventoryHash :
    guid == Drones && version == "2.3.4" ? droneHash : null;
var runtime = new LiveModuleRuntime(root, LoadedHash, new ManualLogSource(),
    new LiveModuleVerifier(() => signer.ExportParameters(false)));

try
{
    string one = Stage(args[0]), two = Stage(args[1]), drone = Stage(args[2]);
    string signedA1 = Signed(InventoryRepair, 1, "example.inventory", "1.2.3", inventoryHash, one, "FixtureModules.InventoryOne");
    string signedA2 = Signed(InventoryRepair, 2, "example.inventory", "1.2.3", inventoryHash, two, "FixtureModules.InventoryTwo");
    string signedB1 = Signed(DroneRepair, 1, Drones, "2.3.4", droneHash, drone, "FixtureModules.DroneOne");

    var unpinned = new LiveModuleRuntime(root, LoadedHash, new ManualLogSource());
    Check(RawPrepare(unpinned, signedA1) == null, "Missing embedded key fails closed");
    byte[] envelope = Convert.FromBase64String(signedA1);
    string edited = Encoding.UTF8.GetString(envelope).Replace("\"signature\":\"", "\"signature\":\"+");
    Check(RawPrepare(runtime, Convert.ToBase64String(Encoding.UTF8.GetBytes(edited))) == null, "Tampered signature rejected");
    string old = Signed(InventoryRepair, 1, "example.inventory", "1.2.3", inventoryHash,
        one, "FixtureModules.InventoryOne", expiry: now - 1);
    Check(RawPrepare(runtime, old) == null, "Expired manifest refused before reading executable");
    File.WriteAllBytes(Path.Combine(modules, one + ".dll"), new byte[] { 1, 2, 3 });
    Check(RawPrepare(runtime, signedA1) == null, "Tampered DLL rejected independently of manifest");
    Stage(args[0]);

    var first = Prepare(signedA1);
    var other = Prepare(signedB1);
    Check(first.Implementation == null && inventory.RepairValue == 5 && drones.RepairValue == 8,
        "Preparing a signed module does not load any code");
    Check(runtime.Apply(first, kit, now).Reason == "module-not-loaded", "Application requires approved loading");
    verifiedLiveInstance = false;
    Check(!Load(first) && runtime.LoadProblem == "target-unverified", "A matching kit alone cannot authorize a different live module");
    verifiedLiveInstance = true;
    Chainloader.PluginInfos["example.INVENTORY"] = Plugin("example.INVENTORY", "1.2.3", inventory);
    Check(!Load(first) && runtime.LoadProblem == "target-unverified", "Case-ambiguous loaded GUID rejected");
    Chainloader.PluginInfos.Remove("example.INVENTORY");

    Check(Load(first) && runtime.Apply(first, kit, now).State == "applied" && inventory.RepairValue == 11,
        "Mixed-case live target resolves to the same verified GUID and modifies its current instance");
    Check(Load(other) && runtime.Apply(other, kit, now).State == "applied" && drones.RepairValue == 21,
        "A second real module changes a separate verified target");
    var busy = Prepare(Signed("second-inventory", 1, "example.inventory", "1.2.3", inventoryHash,
        two, "FixtureModules.InventoryTwo"));
    Check(!Load(busy) && runtime.LoadProblem == "target-busy" && busy.Implementation == null,
        "A competing repair on the same target cannot execute its module");

    var replacement = Prepare(signedA2);
    inventory.FailApplyValue = 12;
    Check(Load(replacement) && runtime.Apply(replacement, kit, now).Reason == "replacement-failed-previous-restored" &&
        inventory.RepairValue == 11 && drones.RepairValue == 21,
        "A failed replacement undoes partial state and restores the previous repair");
    inventory.FailApplyValue = 0;
    Check(Load(replacement) && runtime.Apply(replacement, kit, now).State == "applied" &&
        inventory.RepairValue == 12 && !Load(first), "A new revision replaces live output and retires older approval");
    Check(runtime.Withdraw(InventoryRepair) && inventory.RepairValue == 5 && drones.RepairValue == 21,
        "Local undo restores only the selected target");

    var revoke = Prepare(Signed(DroneRepair, 2, Drones, "2.3.4", droneHash, "", "", revoked: true));
    Check(runtime.Apply(revoke, null, now).Reason == "revoked" && drones.RepairValue == 8 && !Load(other),
        "Signed revocation withdraws the active repair and blocks older reactivation");
    var fresh = Prepare(Signed(InventoryRepair, 3, "example.inventory", "1.2.3", inventoryHash, one, "FixtureModules.InventoryOne"));
    Check(Load(fresh), "Latest signed revision can be loaded against its exact instance");
    var replacementInstance = new FixtureGamePlugin { RepairValue = 9 };
    Chainloader.PluginInfos[Inventory].Instance = replacementInstance;
    Check(runtime.Apply(fresh, kit, now).Reason == "target-unverified" && replacementInstance.RepairValue == 9,
        "Loading approval cannot be transferred to another instance with the same assembly");
    Chainloader.PluginInfos[Inventory].Instance = inventory;
    Check(runtime.Apply(fresh, kit, now).State == "applied", "Exact approved instance remains runnable");
    runtime.Tick(kit, now + 300);
    Check(inventory.RepairValue == 5 && runtime.GetResult(InventoryRepair).Reason == "expired",
        "Signed expiry undoes the live repair");

    var next = Prepare(Signed(InventoryRepair, 4, "example.inventory", "1.2.3", inventoryHash, two, "FixtureModules.InventoryTwo"));
    Check(Load(next) && runtime.Apply(next, kit, now).State == "applied", "Fresh local approval applies after undo");
    inventory.FailUndo = true;
    Check(!runtime.Withdraw(InventoryRepair) && runtime.GetResult(InventoryRepair).State == "quarantined" &&
        !Load(next), "Unresolved cleanup quarantines the target until process restart");
    Check(!runtime.WithdrawAll() && inventory.RepairValue == 12, "Quarantine does not claim rollback or retry arbitrary cleanup");
    Console.WriteLine($"{checks} verified live module checks passed.");
}
finally
{
    Directory.Delete(root, recursive: true);
}

PluginInfo Plugin(string guid, string version, FixtureGamePlugin instance) => new PluginInfo
{
    Metadata = new FixtureMetadata { GUID = guid, Version = Version.Parse(version) },
    Instance = instance
};

string Stage(string path)
{
    var file = File.ReadAllBytes(path);
    string digest = LiveModuleVerifier.Hash(file);
    File.WriteAllBytes(Path.Combine(modules, digest + ".dll"), file);
    return digest;
}

bool Load(LiveModulePrepared artifact) => runtime.LoadApproved(artifact, kit, CancellationToken.None).GetAwaiter().GetResult();
LiveModulePrepared RawPrepare(LiveModuleRuntime loader, string envelope) =>
    loader.Prepare(envelope, CancellationToken.None).GetAwaiter().GetResult();
LiveModulePrepared Prepare(string envelope) =>
    RawPrepare(runtime, envelope) ?? throw new InvalidOperationException("Fixture manifest did not verify.");

string Signed(string id, int revision, string target, string version, string sha256, string moduleSha256,
    string entry, bool revoked = false, long expiry = 0)
{
    var payload = JsonSerializer.SerializeToUtf8Bytes(new
    {
        schema = 1, id, revision, expires = expiry == 0 ? now + 120 : expiry, revoked,
        target, version, sha256, moduleSha256, entry, summary = "Fixture repair"
    });
    using var body = new MemoryStream();
    body.Write(Encoding.UTF8.GetBytes("planetcrafter-player-sync/live-module/v1\n"));
    body.Write(payload);
    byte[] signature = signer.SignData(body.ToArray(), HashAlgorithmName.SHA256, RSASignaturePadding.Pkcs1);
    return Convert.ToBase64String(JsonSerializer.SerializeToUtf8Bytes(new
    {
        payload = Convert.ToBase64String(payload),
        signature = Convert.ToBase64String(signature)
    }));
}

void Check(bool condition, string status)
{
    if (!condition) throw new InvalidOperationException(status);
    checks++;
}
