using System;
using System.Linq;
using System.Text;
using System.Text.Json;
using System.Threading;
using System.Threading.Tasks;
using PlanetCrafterPlayerSync;

internal static class RuntimeModChecks
{
    private const string Id = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
    private const string Session = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
    private const string Compatible = "{\"csrf\":\"cccccccccccccccccccccccccccccccc\",\"session\":\"" + Session +
        "\",\"server\":\"https://playersync.active-iq.com\",\"modDiagnosticsVersion\":1,\"runtimeChangesVersion\":1}";
    private static readonly string Previous = Compatible.Replace(",\"runtimeChangesVersion\":1", "");

    internal static void Run()
    {
        var history = new RuntimeModHistory(1000);
        var autoMine = new object();
        var menu = new object();
        RuntimeModObservation Auto(int active, int enabled, long revision) =>
            new RuntimeModObservation(autoMine, "AutoMine", active, enabled, revision);
        var menuRow = new RuntimeModObservation(menu, "ModConfMenu", 2, 0, 0);
        var initial = history.Observe(new[] { Auto(2, 2, 0), menuRow, default }, 0, 1000);
        Require(initial.Changes.Count == 0 && initial.Unknown == 1 && initial.Mods.Count == 2,
            "An initial scan describes loaded state without inventing transitions.");
        Require(initial.Mods[1].Enabled == 0 && initial.Mods[1].Active == 2,
            "A missing general switch does not imply the Unity component is disabled.");
        Require(ModDiagnosticsCapture.RuntimeLabel("field terminal") == "Field Terminal" &&
                ModDiagnosticsCapture.CanonicalLabel("Field Terminal") == "Other" &&
                ModDiagnosticsCapture.RuntimeLabel("Arbitrary Config") == null &&
                ModDiagnosticsCapture.RuntimeLabel("Unity Log") == null,
            "Runtime-only aliases stay separate from ordinary logger names.");

        var changed = history.Observe(new[] { Auto(2, 1, 1), menuRow }, 0, 2000);
        Require(changed.Changes.Single().Kind == "disable" && changed.Mods[0].Active == 2,
            "Changing enabled config is independent of Unity activity.");
        var beforeScope = changed.ForReport(2125, 1750, 0);
        Require(beforeScope.Changes.Count == 0 && changed.ForReport(2125, 2100, 0) == null,
            "A report cannot infer pre-consent context or disclose a transition that straddled consent.");
        var atError = history.Observe(new[] { Auto(1, 1, 2) }, 0, 3000);
        var frozen = atError.ForReport(3125, 1750, 0);
        Require(frozen.Changes.All(item => item.AgeMs == 125) &&
                frozen.Changes.Select(item => item.Kind).SequenceEqual(new[] { "config", "deactivate", "unload" }),
            "Changes are fixed at the error time and only include evidence within consent.");
        history.Observe(new[] { Auto(2, 2, 3), menuRow }, 0, 4000);
        var old = history.Observe(new[] { Auto(2, 2, 3), menuRow }, 0, 64001);
        Require(old.Changes.Count == 0 && atError.ForReport(7001, 1000, 0) == null,
            "Expired transitions and stale samples cannot enter an error report.");
        Require(frozen.Mods.Count == 1 && frozen.Mods[0].Active == 1 && frozen.Mods[0].Enabled == 1,
            "A later sample cannot change event-time rows.");

        var duplicate = history.Observe(new[] { Auto(2, 2, 3), Auto(1, 1, 3), menuRow }, 0, 65000);
        Require(duplicate.Unknown == 2 && duplicate.Changes.Count == 0 && duplicate.Mods.Count == 1,
            "Ambiguous aliases count as unknown and do not cause an unload.");
        var partial = history.Observe(new[] { menuRow }, 4, 66000);
        var recovered = history.Observe(new[] { Auto(2, 2, 3), menuRow }, 0, 67000);
        Require(partial.Dropped == 4 && recovered.Changes.Count == 0,
            "Incomplete inventory suppresses lifecycle inference across a missing poll.");
        Delivery(frozen);
    }

    private static void Delivery(RuntimeModSnapshot frozen)
    {
        var preview = new ErrorPreview("AutoMine", "Runtime change fixture.").WithRuntimeChanges(frozen);
        var ordinary = new ModDiagnosticsSnapshot { sources = Array.Empty<ModDiagnosticsSource>() };
        foreach (var (session, share, expects) in new[]
        {
            (Compatible, true, true), (Compatible, false, false), (Previous, true, false)
        })
        {
            string receipt = ErrorDelivery.RequestReceipt(Id, Session, preview, (path, json, _) =>
            {
                if (path == ErrorDelivery.SessionPath) return session;
                using var document = JsonDocument.Parse(json);
                bool attached = document.RootElement.TryGetProperty("modDiagnostics", out var diags);
                JsonElement runtime = default;
                bool hasRuntime = attached && diags.TryGetProperty("runtimeChanges", out runtime);
                Require(attached == share && hasRuntime == expects, "Runtime evidence requires authorization and compatible desktop.");
                if (hasRuntime)
                    Require(runtime.GetProperty("sequence").GetInt32() == frozen.Sequence &&
                            runtime.GetProperty("mods")[0].GetProperty("active").GetInt32() == 1,
                        "Delivery uses the frozen event context even after active mods change.");
                return "{\"ok\":true,\"id\":\"receipt-runtime\"}";
            }, () => true, () => ordinary, () => share);
            Require(receipt == "receipt-runtime", "The runtime capability preserves ordinary reports.");
        }

        // Isolate the size check with synthetic rows. The service independently
        // validates the real allowlist and counts.
        var bulky = new RuntimeModSnapshot(1, 0, 0, 0, 1000, Enumerable.Range(0, 64)
            .Select(i => new RuntimeModRow(new string('X', 60) + i, 2, 1)).ToArray(),
            Array.Empty<RuntimeModTransition>());
        var lotsOfCounts = new ModDiagnosticsSnapshot
        {
            sources = Enumerable.Range(0, 52).Select(i => new ModDiagnosticsSource
            {
                source = "Test counts " + i, debug = 1000000, info = 1000000, message = 1000000,
                warning = 1000000, error = 1000000, fatal = 1000000
            }).ToArray()
        };
        var saved = ErrorDelivery.RequestReceipt(Id, Session, preview.WithRuntimeChanges(bulky), (path, json, csrf) =>
        {
            if (path == ErrorDelivery.SessionPath) return Compatible;
            using var document = JsonDocument.Parse(json);
            Require(Encoding.UTF8.GetByteCount(json) <= 8192 &&
                !document.RootElement.GetProperty("modDiagnostics").TryGetProperty("runtimeChanges", out _),
                "The ordinary report survives size pressure without its optional runtime attachment.");
            return "{\"ok\":true,\"id\":\"receipt-runtime\"}";
        }, () => true, () => lotsOfCounts, () => true);
        Require(saved == "receipt-runtime", "A large optional runtime section does not discard the report.");

        string firstBody = null;
        int posts = 0;
        var result = ErrorDelivery.RequestAutomaticReceipt(Id, Session, preview, () => true, () => ordinary,
            () => true, null, CancellationToken.None, null, exchange: (path, body, _, _, _) =>
            {
                if (path == ErrorDelivery.SessionPath) return new ErrorDelivery.AttemptResponse(200, Compatible);
                if (++posts == 1)
                {
                    firstBody = body;
                    return new ErrorDelivery.AttemptResponse(503);
                }
                Require(body == firstBody && body.Contains("\"runtimeChanges\""),
                    "Automatic retries preserve the original event-time payload byte for byte.");
                return new ErrorDelivery.AttemptResponse(200, "{\"ok\":true,\"id\":\"receipt-runtime\"}");
            }, elapsedMilliseconds: () => 0, delay: (_, _) => Task.CompletedTask).GetAwaiter().GetResult();
        Require(posts == 2 && result == "receipt-runtime", "A transient failure can retry the frozen context.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition) throw new InvalidOperationException(message);
    }
}
