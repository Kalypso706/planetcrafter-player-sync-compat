using System;
using System.IO;
using System.Linq;
using System.Reflection;
using System.Runtime.CompilerServices;
using HarmonyLib;
using Newtonsoft.Json.Linq;
using PlanetCrafterPlayerSync;

static void Check(bool ok, string message)
{
    if (!ok) throw new InvalidOperationException(message);
}

static MethodInfo Method(string name) => typeof(FakeGame).GetMethod(name, BindingFlags.Static | BindingFlags.Public)
    ?? throw new MissingMethodException(name);

using var root = new TestRoot();
using var trace = new ResearchRecorder(root.Path, Guid.NewGuid().ToString("N"));
var competing = new Harmony("test.external");
var suppress = Method(nameof(FakeGame.Suppressed));
competing.Patch(suppress, prefix: new HarmonyMethod(Method(nameof(FakeGame.Cancel))));
var consent = new object();
GameplayActivity.SetConsent(consent);
GameplayActivity.World(scopeChanged: true, loadingKnown: false, loading: false, movementKnown: false, moved: false);

using (var tap = new ResearchTap(trace))
{
    tap.Install(Method(nameof(FakeGame.Outer)), nameof(FakeGame.Outer), family: GameplayFamily.Build);
    tap.Install(Method(nameof(FakeGame.Inner)), nameof(FakeGame.Inner), family: GameplayFamily.InventoryMutation);
    tap.Install(Method(nameof(FakeGame.Suppressed)), nameof(FakeGame.Suppressed), family: GameplayFamily.Prefetch);
    tap.Install(Method(nameof(FakeGame.Throws)), nameof(FakeGame.Throws), family: GameplayFamily.AddNewRpc);
    tap.Install(Method(nameof(FakeGame.Reference)), nameof(FakeGame.Reference));
    tap.Install(null, "unavailable", family: GameplayFamily.Ground);
    tap.Install(typeof(FakeInventory).GetMethod(nameof(FakeInventory.Add)), "Inventory.Add", ResearchTap.Shape.Inventory,
        count: target => ((FakeInventory)target).Count, inventoryId: target => ((FakeInventory)target).Id,
        worldId: target => ((FakeItem)target).Id, family: GameplayFamily.InventoryMutation);
    tap.Install(Method(nameof(FakeGame.Transfer)), "Inventory.Transfer", ResearchTap.Shape.TransferRpc);
    for (int count = 0; count < 7; count++) tap.Tick(3);
    FakeGame.BeforeInner = () =>
    {
        var atOuter = GameplayActivity.Capture(consent);
        Check((atOuter.Coverage & (int)GameplayFamily.Ground) == 0 &&
            (atOuter.Immediate & (int)GameplayFamily.Build) != 0 &&
            (atOuter.Immediate & (int)GameplayFamily.InventoryMutation) == 0,
            "The operation entry was not captured before its nested action.");
    };
    Check(FakeGame.Outer(), "Nested original behavior changed.");
    FakeGame.BeforeInner = null;
    Check(!FakeGame.Suppressed(), "The competing patch could no longer skip the original.");
    Check((GameplayActivity.Capture(consent).Recent & (int)GameplayFamily.Prefetch) != 0,
        "A competing suppression erased the attempted operation entry.");
    Check(FakeGame.Reference() == FakeGame.Value, "Reference result changed.");
    try
    {
        FakeGame.Throws();
        throw new InvalidOperationException("The original exception was swallowed.");
    }
    catch (ApplicationException original)
    {
        Check(ReferenceEquals(original, FakeGame.Failure), "The original exception instance changed.");
    }
    var inventory = new FakeInventory();
    var item = new FakeItem();
    Check(inventory.Add(item) && inventory.Count == 1, "Inventory observation changed mutation.");
    FakeGame.Transfer(inventory.Id, 89, item.Id);
    for (int count = 0; count < 80; count++)
        Check(FakeGame.Inner(), "Sample limitation changed the original result.");
    tap.BeginStop();
    Check(FakeGame.Outer(), "Disabling observer changed the original.");
    Check(GameplayActivity.Capture(consent).Coverage == 0, "A stopped observer still supplied hook availability.");
    while (!tap.TickCleanup()) { }
}
Check(!FakeGame.Suppressed(), "The competing patch was removed during cleanup.");
competing.UnpatchSelf();
Check(FakeGame.Suppressed(), "Synthetic method remained patched.");
GameplayActivity.SetConsent(null);

trace.Dispose();
Check(trace.Completion.Wait(TimeSpan.FromSeconds(10)), "Writer did not drain.");
var rows = File.ReadLines(Directory.GetFiles(Path.Combine(root.Path, "PlayerSync", "Research"), "*.jsonl").Single())
    .Select(line => JObject.Parse(line)).ToArray();
static string String(JObject row, string key) => (string)row[key];
static long Number(JObject row, string key) => (long)row[key];
JObject Operation(string target) => rows.First(row =>
    String(row, "kind") == "operation" && String(row, "target") == target);

Check(Number(Operation("Outer"), "id") == Number(Operation("Inner"), "parent"), "Nested operation was not correlated.");
Check(Number(Operation("Outer"), "b") == 3 && Number(Operation("Outer"), "c") == 1, "Role or original result lost.");
Check(String(Operation("Suppressed"), "tag") == "suppressed", "Suppression was not observed.");
Check(String(Operation("Throws"), "tag") == "exception", "Exception was not observed.");
Check(Number(Operation("Reference"), "c") == 1, "Reference outcome was not observed.");
Check(rows.Any(row => String(row, "kind") == "patch" && String(row, "tag") == "test.external"), "Patch census omitted external owner.");
Check(rows.Any(row => String(row, "kind") == "hook_health" && Number(row, "a") > 0), "Limited calls were not counted.");
var inventoryChange = rows.Single(row => String(row, "kind") == "inventory_count");
var rpc = rows.Single(row => String(row, "kind") == "objects" && String(row, "tag") == "rpc");
var add = rows.Single(row => String(row, "kind") == "objects" && String(row, "target") == "Inventory.Add");
Check(Number(inventoryChange, "b") == 0 && Number(inventoryChange, "c") == 1, "Inventory counts did not capture before/after.");
Check(Number(add, "a") == Number(rpc, "a") && Number(add, "c") == Number(rpc, "c"),
    "Local and RPC event aliases differ.");
Check(Number(add, "a") != new FakeInventory().Id && Number(add, "c") != new FakeItem().Id,
    "Raw game IDs were recorded.");
Check(rows.Count(row => String(row, "kind") == "operation" && String(row, "target") == "Outer") == 1,
    "A retired observer recorded a method.");
Console.WriteLine("Harmony observation smoke passed.");

internal static class FakeGame
{
    internal static readonly ApplicationException Failure = new ApplicationException("example");
    internal static readonly object Value = new object();
    internal static Action BeforeInner;
    [MethodImpl(MethodImplOptions.NoInlining)] public static bool Outer()
    {
        BeforeInner?.Invoke();
        return Inner();
    }
    [MethodImpl(MethodImplOptions.NoInlining)] public static bool Inner() => true;
    [MethodImpl(MethodImplOptions.NoInlining)] public static bool Suppressed() => true;
    [MethodImpl(MethodImplOptions.NoInlining)] public static object Reference() => Value;
    [MethodImpl(MethodImplOptions.NoInlining)] public static void Throws() => throw Failure;
    [MethodImpl(MethodImplOptions.NoInlining)] public static void Transfer(int from, int to, int item) { }
    public static bool Cancel() => false;
}

internal sealed class FakeInventory
{
    internal readonly int Id = 9024;
    internal int Count;
    [MethodImpl(MethodImplOptions.NoInlining)]
    public bool Add(FakeItem item)
    {
        if (item == null) return false;
        Count++;
        return true;
    }
}

internal sealed class FakeItem
{
    internal readonly int Id = 9024;
}

internal sealed class TestRoot : IDisposable
{
    internal readonly string Path = System.IO.Path.Combine(System.IO.Path.GetTempPath(), "playersync-hooks-" + Guid.NewGuid().ToString("N"));
    internal TestRoot() => Directory.CreateDirectory(Path);
    public void Dispose() => Directory.Delete(Path, recursive: true);
}
