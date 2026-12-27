using System;
using System.Threading;
using System.Threading.Tasks;
using PlanetCrafterPlayerSync;

internal static class GameplayActivityChecks
{
    private static int checkedCases;

    internal static void Run()
    {
        checkedCases = 0;
        TimingAndScope();
        ConsentAndCoverage();
        ConcurrentCapture();
        Console.WriteLine($"{checkedCases} gameplay activity checks passed.");
    }

    private static void Check(bool value, string message)
    {
        if (!value) throw new InvalidOperationException(message);
        checkedCases++;
    }

    private static void TimingAndScope()
    {
        var window = new GameplayActivityWindow(1000);
        var token = new object();
        int build = (int)GameplayFamily.Build;
        int scene = (int)GameplayFamily.Scene;
        int movement = (int)GameplayFamily.Movement;
        window.SetConsent(token);
        window.Hooks(GameplayFamily.Build, GameplayFamily.Prefetch);
        window.World(true, true, false, true, false, 100);
        Check(window.Capture(token, 100) == new GameplaySample(build | scene | movement, 0, 0, 1),
            "Available ground-independent sources do not imply any activity.");
        window.Enter(GameplayFamily.Build, 100);
        var frozen = window.Capture(token, 105);
        Check(frozen == new GameplaySample(build | scene | movement, build, build, 1),
            "Capture has separate three-second and half-second masks.");
        Check(window.Capture(token, 600).Immediate == build && window.Capture(token, 601).Immediate == 0,
            "The immediate window ends at 500 ms.");
        window.World(false, true, true, false, false, 700);
        var loading = window.Capture(token, 700);
        Check(loading == new GameplaySample(build | scene, build | scene, scene, 2),
            "A continuing world's loading state preserves recent gameplay without pretending movement is observable.");
        window.World(false, true, false, true, true, 1000);
        Check(window.Capture(token, 1000) == new GameplaySample(build | scene | movement, build | scene | movement, scene | movement, 3),
            "Settling and movement have distinct source bits.");
        string status = window.Status;
        Check(status.Contains("activityMovement=1 ") && status.Contains("activityLoadTransitions=2 ") &&
            status.EndsWith("activityEntries=1", StringComparison.Ordinal),
            "Local status counts sampled displacement, loading transitions and admitted attempts separately.");
        window.World(false, true, false, true, false, 4001);
        Check(window.Capture(token, 4001) == new GameplaySample(build | scene | movement, 0, 0, 1),
            "Recent activity and transitions expire while availability remains.");
        Check(window.Capture(token, 7002) == default, "A stalled Unity observer becomes unavailable after three seconds.");
        Check(frozen == new GameplaySample(build | scene | movement, build, build, 1),
            "An earlier captured sample is immutable after expiry and world changes.");

        window.World(false, true, false, true, true, 8000);
        window.Enter(GameplayFamily.Build, 8000);
        window.World(true, true, false, true, false, 8100);
        Check(window.Capture(token, 8100).Recent == 0, "A new world, player or kit drops the previous observations.");
        window.EndWorld();
        Check(window.Capture(token, 8100) == default, "World teardown cannot leave a usable activity scope.");

        window.Hooks(GameplayFamily.Scene, GameplayFamily.None);
        window.World(true, true, false, false, false, 8200);
        window.Enter(GameplayFamily.Scene, 8201);
        Check(window.Capture(token, 8201).Recent == scene, "An accepted sector entry is available before the load flag changes.");
        window.Hooks(GameplayFamily.None, GameplayFamily.None);
        Check(window.Capture(token, 8202) == new GameplaySample(scene, 0, 0, 1),
            "Stopping research removes sector-attempt history while preserving independent loading availability.");
    }

    private static void ConsentAndCoverage()
    {
        var window = new GameplayActivityWindow(1000);
        var first = new object();
        var second = new object();
        int link = (int)GameplayFamily.InventoryLink;
        window.Hooks(GameplayFamily.InventoryLink, GameplayFamily.InventoryMutation | GameplayFamily.Ground);
        window.Enter(GameplayFamily.InventoryLink, 100);
        Check(window.Capture(first, 100) == default, "Keeping the recorder on does not authorize report correlation.");
        window.SetConsent(first);
        window.World(true, false, false, false, false, 150);
        window.Enter(GameplayFamily.InventoryMutation, 150);
        Check(window.Capture(first, 150) == new GameplaySample(link, 0, 0, 0),
            "Missing hooks and an unavailable loading observation produce no positive evidence.");
        window.Enter(GameplayFamily.InventoryLink, 151);
        window.SetConsent(first);
        Check(window.Capture(first, 152).Recent == link, "An unchanged consent token preserves the current window.");
        window.Hooks(GameplayFamily.None, GameplayFamily.None);
        Check(window.Capture(first, 153) == default, "Stopping the recorder retires hook evidence immediately.");
        window.Hooks(GameplayFamily.InventoryLink, GameplayFamily.None);
        Check(window.Capture(first, 154).Recent == 0, "Restarting the recorder cannot bring back retired entries.");
        window.Enter(GameplayFamily.InventoryLink, 155);
        window.SetConsent(second);
        window.World(true, false, false, false, false, 160);
        Check(window.Capture(first, 160) == default && window.Capture(second, 160).Recent == 0,
            "Replacing the diagnostics consent clears earlier activity and rejects stale callbacks.");
        window.SetConsent(null);
        Check(window.Capture(second, 161) == default && window.Capture(null, 161) == default,
            "Opt-out clears current activity and both off/stale readers are empty.");
    }

    private static void ConcurrentCapture()
    {
        var window = new GameplayActivityWindow(1000);
        var first = new object();
        var second = new object();
        window.Hooks(GameplayFamily.Build, GameplayFamily.None);
        int failed = 0;
        using var ready = new ManualResetEventSlim(false);
        var reader = Task.Run(() =>
        {
            ready.Set();
            for (int i = 0; i < 20000; i++)
            {
                var sample = window.Capture(first, 20000);
                if ((sample.Immediate & ~sample.Recent) != 0 || (sample.Recent & ~sample.Coverage) != 0)
                    Interlocked.Increment(ref failed);
                if (sample.Loading == 2 || (sample.Coverage & (int)GameplayFamily.Movement) != 0)
                    Interlocked.Increment(ref failed);
            }
        });
        ready.Wait();
        for (int i = 0; i < 1000; i++)
        {
            window.SetConsent(first);
            window.World(true, true, false, false, false, 19500);
            window.Enter(GameplayFamily.Build, 19500);
            window.SetConsent(second);
            window.World(true, true, true, true, true, 19500);
        }
        reader.GetAwaiter().GetResult();
        Check(failed == 0, "Concurrent capture cannot mix masks or borrow loading and movement from a different consent.");
    }
}
