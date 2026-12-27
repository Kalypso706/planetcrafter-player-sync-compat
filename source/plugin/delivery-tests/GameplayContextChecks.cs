using System;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Text;
using System.Text.Json;
using PlanetCrafterPlayerSync;

internal static class GameplayContextChecks
{
    private const string Null = "NullReferenceException: Object reference not set to an instance of an object.";
    private const string GhostFrame = "ARCHITECT.StructuredDeployment.ReflectionHelper.GetGhostGameObject";
    private const string PrefetchFrame =
        "PlanetCrafterInventoryStacking.InventoryPatches.PrefetchNearbyContainerInventories";
    private const string StorageCoroutine =
        "StorageCustomization.BepInExPlugin+InventoryDisplayer_TrueRefreshContent_Patch+<WaitAndFixDisplay>d__1";

    internal static void Run()
    {
        ExactStackFamilies();
        ExactLogSignals();
        RejectLookalikeEvidence();
        ObservedActivityIsSeparate();
        SerializedContextContainsOnlyIntegers();
    }

    private static void ExactStackFamilies()
    {
        var ghost = GameplayContext.Classify("Unity Log", Null + "\r\n" +
            "UnityEngine.Bindings.ThrowHelper.ThrowNullReferenceException (System.Object obj) (at <redacted>:0)\r\n" +
            "UnityEngine.Component.get_gameObject () (at <redacted>:0)\r\n" +
            GhostFrame + " (SpaceCraft.PlayerBuilder builder) (at <redacted>:0)\r\n" +
            "ARCHITECT.StructuredDeployment.DeploymentManager.IsPanelConstrained (System.Int32 id)",
            default);
        Expect(ghost, GameplayFamily.Build, GameplayFamily.None, 1);

        var prefetch = GameplayContext.Classify("Unity", Null + "\n" +
            "UnityEngine.Component.get_transform ()\n" +
            PrefetchFrame + " ()\n" +
            "PlanetCrafterInventoryStacking.InventoryPatches+<RemoteCraftPrefetchLoop>d__348.MoveNext ()", default);
        Expect(prefetch, GameplayFamily.Prefetch, GameplayFamily.None, 1);

        var storage = GameplayContext.Classify("Unity Log", Null + "\n" +
            "  at (wrapper dynamic-method) " + StorageCoroutine + ".DMD<" + StorageCoroutine + "::MoveNext> " +
            "(object) [0x00000] in <redacted>:0\n" + "UnityEngine.SetupCoroutine.InvokeMoveNext ()", default);
        Expect(storage, GameplayFamily.InventoryLink, GameplayFamily.None, 1);
        Expect(FrameError(StorageCoroutine + ":MoveNext"), GameplayFamily.InventoryLink, GameplayFamily.None, 1);

        var display = GameplayContext.Classify("Unity Log", "UnityException: Transform child out of bounds\n" +
            "  at UnityEngine.Transform.GetChild_Injected (System.IntPtr _unity_self, System.Int32 index)\n" +
            "  at UnityEngine.Transform.GetChild (System.Int32 index)\n" +
            "  at SpaceCraft.InventoryDisplayer+<UpdateUiAfterAFrame>d__33.MoveNext () [0x00000] in <redacted>:0\n" +
            "  at UnityEngine.SetupCoroutine.InvokeMoveNext (System.Collections.IEnumerator enumerator, System.IntPtr returnValueAddress)",
            default);
        Expect(display, GameplayFamily.InventoryLink, GameplayFamily.None, 6);

        var queue = GameplayContext.Classify("Unity Log", "System.InvalidOperationException: Queue empty.\n" +
            "  at System.Collections.Generic.Queue`1[T].ThrowForEmptyQueue ()\n" +
            "  (wrapper dynamic-method) SpaceCraft.InventoriesHandler.DMD<" +
            "SpaceCraft.InventoriesHandler::AddOrRemoveItemClientRpc> " +
            "(SpaceCraft.InventoriesHandler,bool,Unity.Netcode.ClientRpcParams)\n", default);
        Expect(queue, GameplayFamily.AddOrRemoveRpc, GameplayFamily.None, 2);
        Require(queue.AutomaticSummary == "The stack includes an add or remove inventory reply.",
            "An inventory RPC should have its own neutral summary.");
        Expect(FrameError("SpaceCraft.InventoriesHandler::AddNewItemClientRpc"),
            GameplayFamily.AddNewRpc, GameplayFamily.None, 1);
        Expect(FrameError("SpaceCraft.InventoriesHandler.RetrieveInventoryClientRpc"),
            GameplayFamily.RetrieveRpc, GameplayFamily.None, 1);

        var nested = GameplayContext.Classify("Unity Log",
            "System.Reflection.TargetInvocationException: outer\n" +
            " ---> System.ArgumentNullException: inner\n" +
            "  at SpaceCraft.MachineAutoCrafter.CraftIfPossible () [0x0000f] in /home/example/private.cs:20\n" +
            "  at SpaceCraft.InventoriesHandler.TransferItem ()\n" +
            "  at SpaceCraft.Drone.DroneUnload ()\n  at ARCHITECT.MP.LogiNet.Push ()\n" +
            "  --- End of inner exception stack trace ---", default);
        Expect(nested, GameplayFamily.AutoCraft | GameplayFamily.InventoryMutation | GameplayFamily.Drone |
            GameplayFamily.Logistics, GameplayFamily.None, 6);
        Require(nested.AutomaticSummary == "The error record includes several gameplay operations.",
            "A multi-family stack should have a neutral summary.");

        var movement = GameplayContext.Classify("Unity Log",
            "UnityEngine.MissingReferenceException: near (1226.4, -49, 837.2)\n" +
            "  at SpaceCraft.PlayerMovable.UpdatePlayerMovement ()\n" +
            "  at SpaceCraft.PlayerGroundRelation.UpdateGroundRelation ()\n" +
            "  at SpaceCraft.SectorEnter.OnTriggerEnter ()", default);
        Expect(movement, GameplayFamily.Movement | GameplayFamily.Ground | GameplayFamily.Scene,
            GameplayFamily.None, 3);
        Expect(GameplayContext.Classify("Another mod", "Callback threw\nStack trace:\n" +
            "  SpaceCraft.SceneLoader.LoadSceneAsync ()", default), GameplayFamily.Scene, GameplayFamily.None, 0);
        Expect(GameplayContext.Classify("Another mod", "Stack trace:\n" +
            "  SpaceCraft.SceneLoader.LoadSceneAsync ()", default), GameplayFamily.Scene, GameplayFamily.None, 0);
        Expect(GameplayContext.Classify("Unity Log", "System.IndexOutOfRangeException: failed\n" +
            "  SpaceCraft.InventoryAssociated.GetInventory ()", default),
            GameplayFamily.InventoryLink, GameplayFamily.None, 4);
        Expect(GameplayContext.Classify("Unity Log", "NullReferenceException: failed\n" +
            "  at SpaceCraft.InventoryAssociatedProxy.GetInventory (System.Action callback)", default),
            GameplayFamily.InventoryLink, GameplayFamily.None, 1);
        Expect(GameplayContext.Classify("Unity Log", "NullReferenceException: failed\n" +
            "  at SpaceCraft.ActionOpenable.OnAction ()", default),
            GameplayFamily.InventoryLink, GameplayFamily.None, 1);
        Expect(GameplayContext.Classify("Unity Log", "System.ArgumentOutOfRangeException: failed\n" +
            "  SpaceCraft.Inventory.AddItem ()", default),
            GameplayFamily.InventoryMutation, GameplayFamily.None, 5);
    }

    private static void ExactLogSignals()
    {
        var samples = new (string Source, string Message, GameplayFamily Family)[]
        {
            ("Inventory Stacking", "[AutoCrafterGuard] Auto-Crafter tick failed", GameplayFamily.AutoCraft),
            ("Inventory Stacking", "[DroneMultiCarry] Loading extra items failed", GameplayFamily.Drone),
            ("Inventory Stacking", "[DroneMultiCarry] Unloading extra items failed", GameplayFamily.Drone),
            ("Inventory Stacking", "[DroneMultiCarry] Emptying an overfull drone failed", GameplayFamily.Drone),
            ("Inventory Stacking", "[DroneMultiCarry] Releasing extra drone items failed", GameplayFamily.Drone),
            ("Inventory Stacking", "[LogisticsScan] Reflection lookup failed", GameplayFamily.Logistics),
            ("zARCHITECT", "[MP] PlacementQueue: no reply for a placement", GameplayFamily.Build),
            ("zARCHITECT", "[MO] Grab watchdog fired", GameplayFamily.Build),
            ("zARCHITECT", "[MO] Pickup cancelled", GameplayFamily.Build),
            ("zARCHITECT", "[MO] Restore: DROPPING", GameplayFamily.InventoryMutation),
            ("zARCHITECT", "[MO] Restore: the server refused", GameplayFamily.InventoryMutation),
            ("zARCHITECT", "[MO] Inventory-proxy resolve threw", GameplayFamily.InventoryLink),
            ("zARCHITECT", "[LOGI] confirm callback threw", GameplayFamily.Logistics),
            ("zARCHITECT", "[LOGI] arrival postfix threw", GameplayFamily.Logistics),
            ("zARCHITECT", "[JH] HandleMovement exception", GameplayFamily.Movement),
            ("zARCHITECT", "[JH] SetJetpackEnabled failed", GameplayFamily.Movement),
            ("Unity Log", "Coroutine couldn't be started because the the game object 'GroupNetworkContainer(Clone)' is inactive!",
                GameplayFamily.Lifecycle),
            ("Unity", "Concave Mesh Colliders are not supported when used with dynamic Rigidbody", GameplayFamily.Lifecycle)
        };
        foreach (var (source, message, family) in samples)
        {
            Expect(GameplayContext.Classify(source, message + ": private test fixture", default),
                GameplayFamily.None, family, 0);
            Require(GameplayContext.Classify("A different logger", message, default) == null,
                "A message carried by another source cannot supply audited signal evidence.");
        }
        Expect(GameplayContext.Classify("Unity",
            "Coroutine couldn't be started because the the game object 'TreeRoot(Clone)' is inactive!\n" +
            "  SpaceCraft.VegetationTree.OnSectorLoaded ()\n  SpaceCraft.Sector.LoadSector ()", default),
            GameplayFamily.Lifecycle | GameplayFamily.Scene, GameplayFamily.Lifecycle, 0);
    }

    private static void RejectLookalikeEvidence()
    {
        foreach (string text in new[]
        {
            Null + " see " + GhostFrame + "()",
            Null + "\n  Example." + GhostFrame + "()",
            Null + "\n  " + GhostFrame + "Preview()",
            Null + "\n  " + GhostFrame + "(unclosed",
            Null + "\n  " + GhostFrame + "() was mentioned",
            Null + "\n  at /home/example/" + GhostFrame + "()",
            Null + "\n  at Other.Owner.DMD<SpaceCraft.InventoriesHandler::AddOrRemoveItemClientRpc>()",
            Null + "\n  at SpaceCraft.InventoriesHandler.DMD<SpaceCraft.InventoriesHandler::AddOrRemoveItemClientRpc>Lookalike()",
            Null + "\n  at SpaceCraft.InventoriesHandler.__rpc_handler_3616099496()",
            "UnityException: Transform child out of bounds\n  at UnityEngine.Transform.GetChild (System.Int32 index)\n" +
            "  at SpaceCraft.InventoryDisplayer+<UpdateUiAfterAFrame>d__33.MoveNextOther ()",
            Null + "\n  at UnityEngine.CharacterController.Move()\n  at UnityEngine.Physics.Raycast()",
            "A chat message about an error\n  " + GhostFrame + "()",
            "A chat message about an error\n  Stack trace: allegedly\n  " + GhostFrame + "()",
            Null + "\n" + new string('x', 8192) + "\n at " + GhostFrame + "()",
            Null + "\n" + string.Concat(Enumerable.Repeat("\n", 33)) + " at " + GhostFrame + "()",
            Null + "\n at " + GhostFrame + "(" + new string('x', 8192) + ")"
        })
        {
            Require(GameplayContext.Classify("Unity Log", text, default) == null,
                "Freeform text, unknown frames, partial lines and rows beyond the scan budget cannot supply evidence.");
        }
        Require(GameplayContext.Classify("Inventory Stacking", "[DroneMultiCarry] Loading extra items failedish",
            default) == null, "A known message must end at a boundary.");
        Require(GameplayContext.Classify("zARCHITECT",
            "[REP] Logistics catalogue CHANGED\n[MO] Restore: DROPPING", default) == null,
            "A later quoted message or an ordinary startup marker is not a known fault.");
        Require(GameplayContext.Classify("Inventory Stacking", "[DroneMultiCarry] Additional items loaded",
            default) == null, "Drone information messages are not faults.");
    }

    private static void ObservedActivityIsSeparate()
    {
        int observed = (int)(GameplayFamily.Build | GameplayFamily.InventoryMutation | GameplayFamily.Drone);
        var sample = new GameplaySample(observed, observed, (int)GameplayFamily.InventoryMutation, 2);
        var recent = GameplayContext.Classify("Unknown", "Error near -66,126.4,332", sample);
        Expect(recent, GameplayFamily.None, GameplayFamily.None, 0);
        Require(recent.coverage == observed && recent.recent == observed &&
            recent.immediate == (int)GameplayFamily.InventoryMutation && recent.loading == 2 &&
            recent.AutomaticSummary == "An error was logged during observed gameplay.",
            "Recent activity stays separate from stack or message evidence in the attachment and summary.");
        var exact = FrameError("SpaceCraft.PlayerBuilder.OnConstructed", sample);
        Expect(exact, GameplayFamily.Build, GameplayFamily.None, 1);
        Require(exact.recent == observed && exact.loading == 2 && exact.AutomaticSummary ==
            "The stack includes construction or a placement preview.",
            "The summary must not credit nearby drone or inventory activity as part of the stack.");
        Require(GameplayContext.Classify("Unity", Null, new GameplaySample(observed, 0, 0, 1)) == null,
            "Coverage and a settled snapshot cannot classify an arbitrary error.");
        Require(GameplayContext.Classify("Unity", null, new GameplaySample(0, 0, 0, 3))?.loading == 3,
            "A recent transition may be the only available context.");
    }

    private static void SerializedContextContainsOnlyIntegers()
    {
        var context = GameplayContext.Classify("zARCHITECT",
            "[MO] Restore: DROPPING at (101.32,-78.1,123) with account [U:1:000] in /home/example/private.txt",
            default);
        Expect(context, GameplayFamily.None, GameplayFamily.InventoryMutation, 0);
        using var document = JsonDocument.Parse(JsonSerializer.Serialize(context,
            new JsonSerializerOptions { IncludeFields = true }));
        var fields = document.RootElement.EnumerateObject().ToArray();
        string[] keys = { "version", "frames", "signals", "exception", "coverage", "recent", "immediate", "loading" };
        Require(fields.Length == keys.Length &&
            fields.All(field => keys.Contains(field.Name) && field.Value.ValueKind == JsonValueKind.Number),
            "The typed diagnostics must serialize to exactly eight integers.");
        Require(context.AutomaticSummary == "The error log identifies an inventory change or transfer.",
            "The automatic summary cannot include the source text or its private arguments.");
    }

    // Optional offline fixture replay. Accept one retained Unity Player.log,
    // parse bounded exception blocks and print only fixed numeric aggregates.
    internal static int Aggregate(string path)
    {
        try
        {
            const int limit = 16 * 1024 * 1024;
            using var file = new FileStream(path, FileMode.Open, FileAccess.Read, FileShare.ReadWrite);
            long bytes = file.Length;
            if (bytes < 1 || bytes > limit) return 2;
            var snapshot = new byte[(int)bytes];
            file.ReadExactly(snapshot);
            using var reader = new StreamReader(new MemoryStream(snapshot));
            var text = new StringBuilder(GameplayContext.TextLimit);
            var groups = new Dictionary<(int Frames, int Signals, int Exception), int>();
            int rows = 0, unclassified = 0;
            bool inBlock = false, textComplete = true;

            void FinishBlock()
            {
                if (!inBlock) return;
                rows++;
                var result = GameplayContext.Classify("Unity Log", text.ToString(), default);
                if (result == null) unclassified++;
                else
                {
                    var key = (result.frames, result.signals, result.exception);
                    groups.TryGetValue(key, out int count);
                    groups[key] = count + 1;
                }
                text.Clear();
                inBlock = false;
                textComplete = true;
            }

            string line;
            while ((line = reader.ReadLine()) != null)
            {
                bool start = GameplayContext.ExceptionKind(line, 0, line.Length) != 0;
                if (start || line.Length == 0) FinishBlock();
                if (start) inBlock = true;
                if (!inBlock) continue;
                if (textComplete && text.Length + line.Length + 1 <= GameplayContext.TextLimit)
                    text.Append(line).Append('\n');
                else textComplete = false;
            }
            FinishBlock();
            if (rows == 0) return 3;
            Console.WriteLine(JsonSerializer.Serialize(new
            {
                rows,
                unclassified,
                groups = groups.OrderBy(pair => pair.Key.Frames).ThenBy(pair => pair.Key.Signals)
                    .ThenBy(pair => pair.Key.Exception).Select(pair => new
                    {
                        frames = pair.Key.Frames, signals = pair.Key.Signals, exception = pair.Key.Exception, count = pair.Value
                    })
            }));
            return 0;
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException or
            ArgumentException or NotSupportedException or System.Security.SecurityException)
        {
            return 2;
        }
    }

    private static GameplayContext FrameError(string method, GameplaySample sample = default) =>
        GameplayContext.Classify("Unity Log", Null + "\n  at " + method + " ()", sample);

    private static void Expect(GameplayContext context, GameplayFamily frames, GameplayFamily signals, int exception) =>
        Require(context != null && context.version == 1 && context.frames == (int)frames &&
            context.signals == (int)signals && context.exception == exception,
            "Unexpected version, frame evidence, signal evidence or exception family.");

    private static void Require(bool condition, string failure)
    {
        if (!condition) throw new Exception(failure);
    }
}
