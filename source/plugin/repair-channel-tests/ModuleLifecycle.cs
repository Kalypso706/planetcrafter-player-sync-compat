using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Linq;
using System.Threading;
using BepInEx;
using BepInEx.Bootstrap;
using BepInEx.Logging;
using PlanetCrafterPlayerSync;

internal static partial class Program
{
    private static void TestDesktopModuleRoundTrip()
    {
        var snapshot = SteamFriendProtocol.Decode<RepairChannel.Receipt>(Console.ReadLine());
        string root = Environment.GetEnvironmentVariable("PLAYER_SYNC_TEST_MODULE_ROOT");
        string fixtures = Environment.GetEnvironmentVariable("PLAYER_SYNC_TEST_MODULE_FIXTURE");
        Check(snapshot?.kit != null && !string.IsNullOrEmpty(root) && !string.IsNullOrEmpty(fixtures),
            "The module round trip requires a disposable installation and public-key fixture.");
        var pin = LiveModuleVerifier.ReadPin(File.ReadAllText(Path.Combine(fixtures, "public-key.json")));
        var kit = snapshot.kit.Select(row => new LiveRepairBuild { guid = row.guid, version = row.version, sha256 = row.sha256 }).ToArray();
        var storage = AddFixtureTarget("example.inventory", "1.2.3", initial: 3);
        var automation = AddFixtureTarget("example.drones", "2.3.4", initial: 7);
        var runtime = new LiveModuleRuntime(root, (id, version, module) =>
        {
            if (module != typeof(FixtureRepairTarget).Assembly.ManifestModule.ModuleVersionId)
                return null;
            return kit.SingleOrDefault(row => row.guid == id && row.version == version)?.sha256;
        }, new ManualLogSource(), new LiveModuleVerifier(() => pin));
        var activations = new List<RepairChannel.ModuleRevision>();
        int acknowledged = 0, emptyAfterRevoke = 0;
        string Exchange(string path, string payload, string csrf, CancellationToken token)
        {
            token.ThrowIfCancellationRequested();
            Console.WriteLine(SteamFriendProtocol.Encode(new { path, payload, csrf }));
            Console.Out.Flush();
            string raw = Console.ReadLine();
            if (path == RepairChannel.PollPath)
            {
                var input = SteamFriendProtocol.Decode<RepairChannel.PollForm>(payload);
                var reply = SteamFriendProtocol.Decode<RepairChannel.PollReply>(raw);
                if (input.intent == "result" && input.outcome == "applied" &&
                    reply.observedIntent == "result" && reply.observedId == input.commandId)
                    Interlocked.Increment(ref acknowledged);
                if (Volatile.Read(ref acknowledged) == 3 && input.activeModules?.Length == 0)
                    Volatile.Write(ref emptyAfterRevoke, 1);
            }
            return raw;
        }
        using var channel = new RepairChannel(root, snapshot.session, new ManualLogSource(), Exchange);
        channel.ConfigureModules(runtime.Prepare, runtime.LoadApproved, runtime.Withdraw, runtime.GetResult);

        void Until(Func<bool> done)
        {
            var timer = Stopwatch.StartNew();
            while (timer.Elapsed < TimeSpan.FromSeconds(9))
            {
                runtime.Tick(kit, Utc());
                channel.Tick(snapshot);
                if (done()) return;
                Thread.Sleep(10);
            }
            throw new InvalidOperationException("The local module round trip timed out.");
        }

        foreach (var stage in new[] { ("demo-storage", 1, 11, 7), ("demo-automation", 1, 11, 21), ("demo-storage", 2, 12, 21) })
        {
            int count = activations.Count;
            Until(() => channel.Pending != null);
            var request = channel.Pending;
            Check(request.repairId == stage.Item1 && request.revision == stage.Item2 && request.origin == "local",
                "The game received a different module or revision.");
            Check(storage.RepairValue == (count == 0 ? 3 : 11) && automation.RepairValue == (count < 2 ? 7 : 21),
                "A module executed before approval.");
            Check(channel.TryApprove(request, command => channel.BeginModuleCommit(command, kit, Utc(),
                prepared => runtime.Apply(prepared, kit, Utc()))), "The current local request could not be approved.");
            Until(() => Volatile.Read(ref acknowledged) == count + 1);
            Check(storage.RepairValue == stage.Item3 && automation.RepairValue == stage.Item4,
                "The approved module did not apply and verify its expected live value.");
            activations.Add(new RepairChannel.ModuleRevision
            {
                id = request.repairId, revision = request.revision, digest = request.moduleDigest, target = request.module.target
            });
        }
        var replacement = activations[2];
        Check(channel.UndoModule(replacement.id, replacement.revision, replacement.digest) &&
            storage.RepairValue == 3 && automation.RepairValue == 21, "Local Undo affected the wrong target.");
        Until(() => Volatile.Read(ref emptyAfterRevoke) == 1);
        Check(storage.RepairValue == 3 && automation.RepairValue == 7 && channel.ActiveModuleRevisions().Length == 0,
            "Signed revocation did not verify restoration of the remaining target.");
        Console.WriteLine(SteamFriendProtocol.Encode(new { done = true, activations, reverted = true, revoked = true }));
    }

    private static FixtureRepairTarget AddFixtureTarget(string id, string version, int initial)
    {
        var target = new FixtureRepairTarget { RepairValue = initial };
        Chainloader.PluginInfos[id] = new PluginInfo
        {
            Instance = target, Metadata = new PluginMetadata { GUID = id, Version = Version.Parse(version) }
        };
        return target;
    }
}

public sealed class FixtureRepairTarget
{
    public int RepairValue { get; set; }
    public bool isActiveAndEnabled { get; set; } = true;
    public static implicit operator bool(FixtureRepairTarget value) => value != null;
}

namespace BepInEx
{
    internal sealed class PluginInfo
    {
        internal FixtureRepairTarget Instance;
        internal PluginMetadata Metadata;
    }

    internal sealed class PluginMetadata
    {
        internal string GUID;
        internal Version Version;
    }
}

namespace BepInEx.Bootstrap
{
    internal static class Chainloader
    {
        internal static readonly Dictionary<string, PluginInfo> PluginInfos = new Dictionary<string, PluginInfo>();
    }
}
