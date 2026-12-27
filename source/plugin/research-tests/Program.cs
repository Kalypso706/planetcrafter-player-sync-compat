using System;
using System.IO;
using System.Linq;
using System.Text.Json;
using System.Threading;
using System.Threading.Tasks;
using PlanetCrafterPlayerSync;

static void Check(bool passed, string message)
{
    if (!passed) throw new Exception(message);
}

static string CaptureRoot(string root) => Path.Combine(root, "PlayerSync", "Research");

static void Finish(ResearchRecorder recorder)
{
    recorder.Dispose();
    Check(recorder.Completion.Wait(TimeSpan.FromSeconds(5)), "Research writer timed out.");
}

static string[] CaptureParts(string root) =>
    Directory.GetFiles(CaptureRoot(root), "*.jsonl").OrderBy(path => path, StringComparer.Ordinal).ToArray();

static JsonElement[] ReadRows(string root)
{
    var rows = CaptureParts(root).SelectMany(File.ReadLines).Select(line =>
    {
        using var parsed = JsonDocument.Parse(line);
        return parsed.RootElement.Clone();
    }).ToArray();
    long priorTime = 0;
    string session = rows[0].GetProperty("session").GetString();
    for (int index = 0; index < rows.Length; index++)
    {
        var row = rows[index];
        long time = row.GetProperty("us").GetInt64();
        Check(row.GetProperty("seq").GetInt64() == index + 1 && time >= priorTime, "Trace order is inconsistent.");
        Check(row.GetProperty("session").GetString() == session && row.GetProperty("v").GetInt32() == 1,
            "Capture identifiers or schema versions differ.");
        priorTime = time;
    }
    return rows;
}

static string Id() => Guid.NewGuid().ToString("N");

static void Saturation(string root)
{
    using var release = new ManualResetEventSlim();
    using var recorder = new ResearchRecorder(root, Id(), 4, 2048, 4096, () => release.Wait());
    try
    {
        for (int index = 0; index < 4; index++)
            recorder.Emit("inventory", "Inventory.AddItem", id: recorder.NextId());
        Parallel.For(0, 236, _ => recorder.Emit("inventory", "Inventory.AddItem", id: recorder.NextId()));
        recorder.Emit("recorder", "summary");
        recorder.Emit("bad\nlabel");
        recorder.Dispose();
        Check(!recorder.Completion.IsCompleted, "Dispose waited on a blocked writer.");
    }
    finally { release.Set(); }
    Finish(recorder);
    var rows = ReadRows(root);
    var footer = rows[^1];
    Check(rows.Length == 6 && footer.GetProperty("target").GetString() == "summary",
        "The writer did not drain exactly the bounded queue.");
    Check(footer.GetProperty("a").GetInt64() == 4 && footer.GetProperty("b").GetInt64() == 238 &&
        footer.GetProperty("c").GetInt64() == 4, "Producer drops were lost.");
    Check(rows.Skip(1).Take(4).Select(row => row.GetProperty("id").GetInt64()).Distinct().Count() == 4,
        "Concurrent ID allocation repeated an identifier.");
}

static void Rotation(string root)
{
    using var release = new ManualResetEventSlim();
    string session = Id();
    using var recorder = new ResearchRecorder(root, session, 36, 2048, 16384, () => release.Wait());
    try
    {
        for (int index = 1; index <= 36; index++)
            recorder.Emit("operation", "Inventory.AddItem", id: index, parent: index - 1);
        recorder.Dispose();
    }
    finally { release.Set(); }
    Finish(recorder);
    var files = CaptureParts(root);
    Check(files.Length > 2 && Path.GetFileName(files[0]) == $"research-{session}.jsonl" &&
        Path.GetFileName(files[1]) == $"research-{session}.part0002.jsonl" &&
        Path.GetFileName(files[2]) == $"research-{session}.part0003.jsonl",
        "Capture parts are not named in replay order.");
    var rows = ReadRows(root);
    var footer = rows[^1];
    Check(rows.Length == 38 && rows[0].GetProperty("target").GetString() == "start" &&
        footer.GetProperty("target").GetString() == "summary" &&
        rows.Count(row => row.GetProperty("kind").GetString() == "recorder") == 2 &&
        footer.GetProperty("tag").GetString() == "closed" &&
        footer.GetProperty("a").GetInt64() == 36 && footer.GetProperty("b").GetInt64() == 0 &&
        footer.GetProperty("c").GetInt64() == 36,
        "Rotation failed to preserve one session and reconcile every row.");
    for (int index = 1; index <= 36; index++)
    {
        Check(rows[index].GetProperty("id").GetInt64() == index &&
            rows[index].GetProperty("parent").GetInt64() == index - 1,
            "Rotation lost an operation or its parent link.");
    }
    long total = files.Sum(path => new FileInfo(path).Length);
    Check(files.All(path => new FileInfo(path).Length <= 2048) && total <= 16384 &&
        recorder.Status.Contains($"bytes={total} parts={files.Length} rotations={files.Length - 1}"),
        "Rotation size bounds or status counters are inconsistent.");
}

static void Quotas(string root)
{
    using var release = new ManualResetEventSlim();
    using var recorder = new ResearchRecorder(root, Id(), 50, 2048, 4096, () => release.Wait());
    try
    {
        for (int index = 0; index < 50; index++)
            recorder.Emit("inventory", "Inventory.AddItem", id: recorder.NextId());
        recorder.Dispose();
    }
    finally { release.Set(); }
    Finish(recorder);
    var rows = ReadRows(root);
    var footer = rows[^1];
    Check(footer.GetProperty("tag").GetString() == "directory-cap" &&
        footer.GetProperty("a").GetInt64() == 50 && footer.GetProperty("c").GetInt64() == rows.Length - 2 &&
        footer.GetProperty("b").GetInt64() + rows.Length - 2 == 50, "Directory cap loss was not reconciled.");
    string[] originals = CaptureParts(root);
    var previous = originals.Select(File.ReadAllBytes).ToArray();
    Check(originals.Length > 1 && previous.All(bytes => bytes.Length <= 2048) &&
        previous.Sum(bytes => bytes.Length) <= 4096, "Capture exceeded a quota or did not rotate.");
    using var next = new ResearchRecorder(root, Id(), 4, 2048, 4096);
    Finish(next);
    Check(next.Status.StartsWith("state=directory-cap", StringComparison.Ordinal) &&
        CaptureParts(root).SequenceEqual(originals) &&
        originals.Select((path, index) => File.ReadAllBytes(path).SequenceEqual(previous[index])).All(match => match),
        "Directory cap overwrote retained evidence.");
}

static void Collision(string root)
{
    string session = Id();
    string directory = Directory.CreateDirectory(CaptureRoot(root)).FullName;
    string existing = Path.Combine(directory, $"research-{session}.part0002.jsonl");
    const string evidence = "Retained evidence";
    File.WriteAllText(existing, evidence);
    using var release = new ManualResetEventSlim();
    using var recorder = new ResearchRecorder(root, session, 4, 2048, 4096, () => release.Wait());
    try { recorder.Emit("operation", "Inventory.AddItem"); }
    finally { release.Set(); }
    Finish(recorder);
    Check(recorder.Status.StartsWith("state=failed-IOException", StringComparison.Ordinal) &&
        recorder.Status.Contains("abandoned=1") && recorder.Status.Contains("parts=0") &&
        CaptureParts(root).Single() == existing && File.ReadAllText(existing) == evidence,
        "The writer reused the namespace of a retained capture part.");
}

static void ManifestBurst(string root)
{
    using var recorder = new ResearchRecorder(root, Id());
    Check(SpinWait.SpinUntil(() => recorder.Status.StartsWith("state=recording", StringComparison.Ordinal), 3000),
        "Research writer did not start.");
    long manifest = recorder.NextId();
    recorder.Emit("inventory", "manifest", id: manifest, a: 128);
    for (int index = 0; index < 128; index++)
        recorder.Emit("inventory", "Fixture.Plugin." + index, id: manifest, b: 1, tag: new string('a', 64));
    recorder.Emit("inventory", "manifest-end", id: manifest, a: 128);
    Finish(recorder);
    var rows = ReadRows(root);
    var footer = rows[^1];
    Check(rows.Length == 132 && footer.GetProperty("b").GetInt64() == 0,
        "An active writer lost rows in an ordinary inventory burst.");
}

static void Failure(string root)
{
    using var release = new ManualResetEventSlim();
    using var recorder = new ResearchRecorder(root, Id(), 4, 2048, 4096, () => release.Wait());
    try { recorder.Emit("gameplay", "Craft"); }
    finally { release.Set(); }
    Finish(recorder);
    Check(recorder.Status.StartsWith("state=failed-", StringComparison.Ordinal) &&
        recorder.Status.Contains("abandoned=1") && recorder.Status.Contains("written=0"),
        "Writer startup failure omitted the accepted event.");
}

static void ReparsePoint(string root, string sibling)
{
    Directory.CreateSymbolicLink(Path.Combine(root, "PlayerSync"), sibling);
    using var recorder = new ResearchRecorder(root, Id());
    Finish(recorder);
    Check(recorder.Status.StartsWith("state=failed-", StringComparison.Ordinal) &&
        !Directory.EnumerateFileSystemEntries(sibling).Any(), "Recorder followed a directory symlink.");
}

if (args.Length == 2 && args[0] == "--fixture")
{
    Check(!Directory.Exists(args[1]) && !File.Exists(args[1]), "The fixture needs a new destination.");
    var directory = Directory.CreateDirectory(args[1]);
    using var release = new ManualResetEventSlim();
    using var recorder = new ResearchRecorder(directory.FullName, Id(), 8, 4096, 4096, () => release.Wait());
    try
    {
        long manifest = recorder.NextId();
        recorder.Emit("inventory", "manifest", id: manifest, a: 1, b: 1, tag: "host");
        recorder.Emit("inventory", "fixture.plugin", id: manifest, b: 1, tag: new string('a', 64));
        recorder.Emit("inventory", "manifest-end", id: manifest, a: 1);
        recorder.Emit("operation", "Inventory.AddItem", id: recorder.NextId(), a: 550, b: 3, c: 1, tag: "completed");
        recorder.Emit("operation", "Inventory.RemoveItem", id: recorder.NextId(), a: 712, b: 3, c: 1, tag: "completed");
    }
    finally { release.Set(); }
    Finish(recorder);
    Console.WriteLine(Directory.GetFiles(CaptureRoot(directory.FullName), "*.jsonl").Single());
    return;
}

var saturation = Directory.CreateTempSubdirectory("playersync-research-saturation-");
var quotas = Directory.CreateTempSubdirectory("playersync-research-quotas-");
var rotation = Directory.CreateTempSubdirectory("playersync-research-rotation-");
var collision = Directory.CreateTempSubdirectory("playersync-research-collision-");
var burst = Directory.CreateTempSubdirectory("playersync-research-burst-");
var aliases = Directory.CreateTempSubdirectory("playersync-research-aliases-");
var target = Directory.CreateTempSubdirectory("playersync-research-target-");
try
{
    Saturation(saturation.FullName);
    Quotas(quotas.FullName);
    Rotation(rotation.FullName);
    Collision(collision.FullName);
    ManifestBurst(burst.FullName);
    Failure(Path.Combine(quotas.FullName, "missing"));
    int passed = 6;
    if (!OperatingSystem.IsWindows())
    {
        ReparsePoint(aliases.FullName, target.FullName);
        passed++;
    }
    Console.WriteLine($"{passed} research recorder scenarios passed.");
}
finally
{
    saturation.Delete(true);
    quotas.Delete(true);
    rotation.Delete(true);
    collision.Delete(true);
    burst.Delete(true);
    aliases.Delete(true);
    target.Delete(true);
}
