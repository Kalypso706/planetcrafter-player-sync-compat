using System;
using PlanetCrafterPlayerSync;
using UnityEngine;
using static PlanetCrafterPlayerSync.DroneTaskPhase;

// A private pipe to the Go test replaces the desktop HTTP exchange. This
// harness does not open sockets or read an installed game or live binding.
internal static class DiagnosticRoundTrip
{
    internal const string GameplayFrame = "\n  at (wrapper dynamic-method) " +
        "SpaceCraft.InventoriesHandler.DMD<SpaceCraft.InventoriesHandler::AddOrRemoveItemClientRpc>" +
        "(SpaceCraft.InventoriesHandler,bool,Unity.Netcode.ClientRpcParams)\n";

    internal static void Run()
    {
        var capture = new ModDiagnosticsCapture();
        capture.SetLoaded(3, ModDiagnosticsCapture.LabelBit("AutoMine") |
            ModDiagnosticsCapture.LabelBit("PlanetCrafter Player Sync"));
        capture.Record("AutoMine", ModDiagnosticLevel.Debug, "fixture-private-debug");
        int acknowledged = 0;
        foreach (var source in new[] { "PlanetCrafter Player Sync", "AutoMine", "Unity Log", "fixture-private-logger" })
        {
            var session = Console.ReadLine();
            var info = JsonUtility.FromJson<ErrorDelivery.SessionInfo>(session);
            bool fatal = source == "AutoMine";
            string text = source == "fixture-private-logger" ? "fixture-private-message" :
                "InvalidOperationException: Queue empty. [Chat] fixture-private-chat\n" +
                "SpaceCraft.InventoriesHandler.AddOrRemoveItemClientRpc()";
            capture.Record(source, fatal ? ModDiagnosticLevel.Fatal : ModDiagnosticLevel.Error, text);
            var preview = ErrorDelivery.Preview(source, text)
                .WithAutomaticSummary(capture.AutomaticSummary(source, fatal)).ForAutomaticReport();
            string Exchange(string path, string json, string csrf)
            {
                if (path == ErrorDelivery.SessionPath) return session;
                if (path != "/api/game-error" || csrf != info.csrf)
                    throw new InvalidOperationException("The bridge did not use the negotiated session.");
                Console.WriteLine(json);
                Console.Out.Flush();
                return Console.ReadLine();
            }
            var receipt = ErrorDelivery.RequestReceipt(Guid.NewGuid().ToString("N"), info.session, preview,
                Exchange, () => true, () => capture.ForError(preview, true),
                () => true, () => acknowledged++, requireDiagnostics: true);
            if (!DraftWriter.ValidId(receipt))
                throw new InvalidOperationException("The real service handler did not return a valid receipt.");
        }
        var failures = new ModFailureCapture();
        long at = DateTimeOffset.UtcNow.ToUnixTimeSeconds();
        for (int i = 0; i < 3; i++)
        {
            bool steam = i == 1;
            var session = Console.ReadLine();
            var info = JsonUtility.FromJson<ErrorDelivery.SessionInfo>(session);
            if (!failures.Record(steam ? ModFailureCategory.SteamInvite : ModFailureCategory.Inventory,
                steam ? "fixture-private-source" : "AutoMine", steam ? "1.1.1" : "0.8.6",
                steam ? "Unconfirmed" : "IOException", steam ? "nativeJoin" : "settings", i == 2 ? 4 : 1, at))
                throw new InvalidOperationException("The failure capture did not retain a typed incident.");
            var selected = steam ? failures.Steam : failures.Inventory;
            string Exchange(string path, string json, string csrf)
            {
                if (path == ErrorDelivery.SessionPath) return session;
                if (path != "/api/game-error" || csrf != info.csrf)
                    throw new InvalidOperationException("The incident used the wrong desktop session.");
                Console.WriteLine(json);
                Console.Out.Flush();
                return Console.ReadLine();
            }
            var receipt = ErrorDelivery.RequestFailureReceipt(Guid.NewGuid().ToString("N"), info.session,
                () => true, () => selected.Snapshot(selected.Count), () => acknowledged++, Exchange);
            if (!DraftWriter.ValidId(receipt))
                throw new InvalidOperationException("The service did not return an incident receipt.");
        }
        foreach (bool automatic in new[] { true, false })
        {
            string session = Console.ReadLine();
            var info = JsonUtility.FromJson<ErrorDelivery.SessionInfo>(session);
            const string source = "Unity Log";
            string text = automatic ? "InvalidOperationException: fixture-private-location (14.2, 3, 90)." :
                "InvalidOperationException: Reviewed local symptom.";
            text += GameplayFrame;
            var gameplay = GameplayContext.Classify(source, text, new GameplaySample(8, 8, 8, 0));
            if (gameplay == null)
                throw new InvalidOperationException("The gameplay fixture did not classify.");
            var preview = ErrorDelivery.Preview(source, text).WithGameplayContext(gameplay);
            if (automatic) preview = preview.ForAutomaticReport();
            string Exchange(string path, string json, string csrf)
            {
                if (path == ErrorDelivery.SessionPath) return session;
                if (path != "/api/game-error" || csrf != info.csrf)
                    throw new InvalidOperationException("The gameplay report used an invalid desktop session.");
                Console.WriteLine(json);
                Console.Out.Flush();
                return Console.ReadLine();
            }
            var receipt = ErrorDelivery.RequestReceipt(Guid.NewGuid().ToString("N"), info.session, preview,
                Exchange, () => true, () => capture.ForError(preview, true), () => true, () => acknowledged++,
                requireDiagnostics: true);
            if (!DraftWriter.ValidId(receipt))
                throw new InvalidOperationException("The service did not return a gameplay report receipt.");
        }
        ReportCargo(CollectCargo(ReplayDroneCargo(), expected: 1), () => acknowledged++);
        var batch = new ModDiagnosticsCapture();
        batch.RecordDroneCargoDestroyed();
        batch.RecordDroneCargoDestroyed();
        ReportCargo(CollectCargo(batch, expected: 2), () => acknowledged++);
        ReportRuntimeChanges(capture, () => acknowledged++);
        if (acknowledged != 12)
            throw new InvalidOperationException("Missing a diagnostic acknowledgement.");
    }

    private static void ReportRuntimeChanges(ModDiagnosticsCapture capture, Action acknowledged)
    {
        string session = Console.ReadLine();
        var info = JsonUtility.FromJson<ErrorDelivery.SessionInfo>(session);
        var history = new RuntimeModHistory(1000);
        var identity = new object();
        for (int i = 1; i <= 6; i++)
            history.Observe(new[] { new RuntimeModObservation(identity, "AutoMine", 2, 2, 0), default }, 0, i * 1000);
        var snapshot = history.Observe(new[] { new RuntimeModObservation(identity, "AutoMine", 2, 1, 1), default }, 0, 7000)
            .ForReport(7125, 1000, 0);
        var preview = new ErrorPreview("AutoMine", "Runtime change fixture.").WithRuntimeChanges(snapshot);
        string Exchange(string path, string json, string csrf)
        {
            if (path == ErrorDelivery.SessionPath) return session;
            if (path != "/api/game-error" || csrf != info.csrf)
                throw new InvalidOperationException("The runtime report used an invalid desktop session.");
            Console.WriteLine(json);
            Console.Out.Flush();
            return Console.ReadLine();
        }
        var receipt = ErrorDelivery.RequestReceipt(Guid.NewGuid().ToString("N"), info.session, preview,
            Exchange, () => true, () => capture.ForError(preview, true), () => true, acknowledged,
            requireDiagnostics: true);
        if (!DraftWriter.ValidId(receipt))
            throw new InvalidOperationException("The service did not return a runtime change receipt.");
    }

    private static ModDiagnosticsCapture ReplayDroneCargo()
    {
        var capture = new ModDiagnosticsCapture();
        var trace = new DroneCargoTrace<object, object>(16);
        void Step(object task, object item, DroneTaskPhase from, DroneTaskPhase to) =>
            trace.Transition(task, item, from, to, to, true);

        void Pickup(object task, object item)
        {
            Step(task, item, Unassigned, ToSupply);
            Step(task, item, ToSupply, Loading);
            Step(task, item, Loading, ToDemand);
        }

        bool Finish(object task, object item, bool registeredBefore, bool registryRetains, bool inventoryRetains)
        {
            if (!trace.TakeEnding(task, item, Done)) return false;
            DroneCargoExecution execution = default;
            bool direct = execution.BeginDestroy(registeredBefore);
            bool removed = !registryRetains && !inventoryRetains;
            execution.EndDestroy(direct, removed);
            Step(task, item, Done, Done);
            if (!execution.Confirm(succeeded: true, sameScope: true, stillRemoved: removed)) return false;
            capture.RecordDroneCargoDestroyed();
            return true;
        }

        for (int i = 0; i < 3; i++)
        {
            var task = new object();
            var item = new object();
            Pickup(task, item);
            Step(task, item, ToDemand, Unloading);
            Step(task, item, Unloading, Done);
            if (Finish(task, item, registeredBefore: true, registryRetains: false, inventoryRetains: false))
                throw new InvalidOperationException("The ordinary unload qualified as lost cargo.");
        }

        var failedTask = new object();
        var cargo = new object();
        Pickup(failedTask, cargo);
        Step(failedTask, cargo, ToDemand, Done);
        if (!Finish(failedTask, cargo, registeredBefore: true, registryRetains: false, inventoryRetains: false) ||
            Finish(failedTask, cargo, registeredBefore: true, registryRetains: false, inventoryRetains: false))
            throw new InvalidOperationException("The interrupted delivery did not qualify exactly once.");
        for (int i = 0; i < 4; i++)
        {
            var task = new object();
            var item = new object();
            Step(task, item, Unassigned, Done);
            if (Finish(task, item, registeredBefore: true, registryRetains: false, inventoryRetains: false))
                throw new InvalidOperationException("An unassigned job qualified as lost cargo.");
        }
        if (trace.Candidates != 1)
            throw new InvalidOperationException("The replay did not reproduce exactly one candidate task.");

        foreach (var sample in new[] {
            (Registered: false, RegistryRetains: false, InventoryRetains: false),
            (Registered: true, RegistryRetains: true, InventoryRetains: false),
            (Registered: true, RegistryRetains: false, InventoryRetains: true),
        })
        {
            var task = new object();
            var item = new object();
            Pickup(task, item);
            Step(task, item, ToDemand, Done);
            if (Finish(task, item, sample.Registered, sample.RegistryRetains, sample.InventoryRetains))
                throw new InvalidOperationException("Incomplete removal evidence qualified as lost cargo.");
        }
        return capture;
    }

    private static int CollectCargo(ModDiagnosticsCapture capture, int expected)
    {
        var schedule = new ModDroneCargoSchedule();
        int current = capture.DroneCargoDestroyed;
        if (current != expected || schedule.Reserve(100, current, true) != 0 ||
            schedule.Reserve(114, current, true) != 0)
            throw new InvalidOperationException("Cargo evidence did not wait for the collection window.");
        int count = schedule.Reserve(115, current, true);
        if (count != expected || schedule.Attempts != 1 || schedule.Reserve(235, current, true) != 0)
            throw new InvalidOperationException("The schedule did not select the new cargo evidence exactly once.");
        return count;
    }

    private static void ReportCargo(int count, Action acknowledge)
    {
        string session = Console.ReadLine();
        var info = JsonUtility.FromJson<ErrorDelivery.SessionInfo>(session);
        var receipt = ErrorDelivery.RequestDroneCargoReceipt(Guid.NewGuid().ToString("N"), info.session,
            count, () => true, acknowledge, System.Threading.CancellationToken.None,
            new ErrorDelivery.RetryMetrics(), exchange: (path, json, csrf, _, _) =>
            {
                if (path == ErrorDelivery.SessionPath) return new ErrorDelivery.AttemptResponse(200, session);
                if (path != "/api/game-error" || csrf != info.csrf)
                    throw new InvalidOperationException("The cargo report used an invalid desktop session.");
                Console.WriteLine(json);
                Console.Out.Flush();
                return new ErrorDelivery.AttemptResponse(200, Console.ReadLine());
            }).GetAwaiter().GetResult();
        if (!DraftWriter.ValidId(receipt))
            throw new InvalidOperationException("The service did not return a cargo report receipt.");
    }
}
