using System;
using System.Collections.Generic;

namespace PlanetCrafterPlayerSync
{
    [Serializable]
    internal sealed class GameplayContext
    {
        internal const int TextLimit = 8192;
        private const int LineLimit = 32;
        private const int FrameNameLimit = 384;
        private static readonly char[] LineBreaks = { '\r', '\n', '\u0085', '\u2028', '\u2029' };
        private static readonly Dictionary<string, GameplayFamily> FrameFamilies = CreateFrameFamilies();

        private static readonly (string Prefix, GameplayFamily Family)[] UnitySignals =
        {
            ("Coroutine couldn't be started because the the game object 'TreeRoot(Clone)' is inactive!", GameplayFamily.Lifecycle),
            ("Coroutine couldn't be started because the the game object 'GroupNetworkContainer(Clone)' is inactive!", GameplayFamily.Lifecycle),
            ("Concave Mesh Colliders are not supported when used with dynamic Rigidbody", GameplayFamily.Lifecycle)
        };

        private static readonly (string Prefix, GameplayFamily Family)[] StackingSignals =
        {
            ("[AutoCrafterGuard] Auto-Crafter tick failed", GameplayFamily.AutoCraft),
            ("[DroneMultiCarry] Loading extra items failed", GameplayFamily.Drone),
            ("[DroneMultiCarry] Unloading extra items failed", GameplayFamily.Drone),
            ("[DroneMultiCarry] Emptying an overfull drone failed", GameplayFamily.Drone),
            ("[DroneMultiCarry] Releasing extra drone items failed", GameplayFamily.Drone),
            ("[LogisticsScan] Reflection lookup failed", GameplayFamily.Logistics)
        };

        private static readonly (string Prefix, GameplayFamily Family)[] ArchitectSignals =
        {
            ("[MP] PlacementQueue: no reply for a placement", GameplayFamily.Build),
            ("[MO] Grab watchdog fired", GameplayFamily.Build),
            ("[MO] Pickup cancelled", GameplayFamily.Build),
            ("[MO] Restore: DROPPING", GameplayFamily.InventoryMutation),
            ("[MO] Restore: the server refused", GameplayFamily.InventoryMutation),
            ("[MO] Inventory-proxy resolve threw", GameplayFamily.InventoryLink),
            ("[LOGI] confirm callback threw", GameplayFamily.Logistics),
            ("[LOGI] arrival postfix threw", GameplayFamily.Logistics),
            ("[JH] HandleMovement exception", GameplayFamily.Movement),
            ("[JH] SetJetpackEnabled failed", GameplayFamily.Movement)
        };

        public int version = 1;
        public int frames, signals, exception, coverage, recent, immediate, loading;

        private GameplayContext() { }

        // Called on the report preparation worker with the activity frozen at
        // error capture. Only fixed meaning and bounded integers leave here.
        internal static GameplayContext Classify(string source, string text, GameplaySample sample)
        {
            GameplayFamily frameMask = GameplayFamily.None, signalMask = GameplayFamily.None;
            int exceptionKind = 0;
            if (!string.IsNullOrEmpty(text))
            {
                int limit = Math.Min(text.Length, TextLimit);
                int end = FindLineEnd(text, 0, limit);
                if (end < limit || limit == text.Length)
                {
                    int start = SkipHorizontalSpace(text, 0, end);
                    exceptionKind = ExceptionKind(text, start, end);
                    var rules = source switch
                    {
                        "Unity Log" or "Unity" => UnitySignals,
                        "Inventory Stacking" => StackingSignals,
                        "zARCHITECT" => ArchitectSignals,
                        _ => null
                    };
                    signalMask = ClassifySignal(rules, text, start, end);
                    frameMask = ClassifyFrames(text, end, limit, exceptionKind != 0 || signalMask != GameplayFamily.None,
                        ReferenceEquals(rules, UnitySignals), IsStackHeading(text, start, end));
                }
            }
            if ((frameMask | signalMask) == GameplayFamily.None && sample.Recent == 0 && sample.Loading < 2)
                return null;
            return new GameplayContext
            {
                frames = (int)frameMask,
                signals = (int)signalMask,
                exception = exceptionKind,
                coverage = sample.Coverage,
                recent = sample.Recent,
                immediate = sample.Immediate,
                loading = sample.Loading
            };
        }

        internal string AutomaticSummary
        {
            get
            {
                var exact = (GameplayFamily)(frames | signals);
                if (exact == GameplayFamily.None) return "An error was logged during observed gameplay.";
                var family = exact switch
                {
                    GameplayFamily.Build => "construction or a placement preview",
                    GameplayFamily.InventoryLink => "an inventory display or link operation",
                    GameplayFamily.InventoryMutation => "an inventory change or transfer",
                    GameplayFamily.AddOrRemoveRpc => "an add or remove inventory reply",
                    GameplayFamily.AddNewRpc => "a new item inventory reply",
                    GameplayFamily.RetrieveRpc => "an inventory retrieval reply",
                    GameplayFamily.Logistics => "logistics",
                    GameplayFamily.Drone => "a drone operation",
                    GameplayFamily.AutoCraft => "autocrafting",
                    GameplayFamily.Prefetch => "a nearby container inventory lookup",
                    GameplayFamily.Movement => "player movement",
                    GameplayFamily.Ground => "a player ground check",
                    GameplayFamily.Scene => "a scene or terrain sector transition",
                    GameplayFamily.Lifecycle => "an object activation or physics event",
                    _ => null
                };
                if (family == null) return "The error record includes several gameplay operations.";
                string prefix = frames != 0 ? "The stack includes " : "The error log identifies ";
                return prefix + family + ".";
            }
        }

        private static GameplayFamily ClassifySignal((string Prefix, GameplayFamily Family)[] rules,
            string text, int start, int end)
        {
            if (rules == null) return GameplayFamily.None;
            foreach (var (prefix, family) in rules)
            {
                if (!HasPrefix(text, start, end, prefix)) continue;
                int after = start + prefix.Length;
                if (after == end || " \t:(.!".IndexOf(text[after]) >= 0) return family;
            }
            return GameplayFamily.None;
        }

        private static GameplayFamily ClassifyFrames(string text, int previousEnd, int limit, bool stack, bool unity,
            bool explicitStack)
        {
            GameplayFamily result = GameplayFamily.None;
            for (int line = 0; line < LineLimit && previousEnd < limit; line++)
            {
                int first = previousEnd + 1;
                if (text[previousEnd] == '\r' && first < limit && text[first] == '\n') first++;
                int end = FindLineEnd(text, first, limit);
                previousEnd = end;
                if (end == limit && limit < text.Length) break;

                int start = SkipHorizontalSpace(text, first, end);
                if (start == end) continue;
                if (IsStackHeading(text, start, end))
                {
                    explicitStack = true;
                    continue;
                }
                if (!stack && !explicitStack) continue;
                bool markedFrame = HasPrefix(text, start, end, "at ") || HasPrefix(text, start, end, "at\t");
                if (markedFrame) start = SkipHorizontalSpace(text, start + 2, end);
                if (TrySkipWrapper(text, ref start, end)) markedFrame = true;
                if (!markedFrame && !unity && !explicitStack) continue;

                int open = text.IndexOf('(', start, end - start);
                if (open <= start || open - start > FrameNameLimit) continue;
                int close = text.IndexOf(')', open + 1, end - open - 1);
                if (close < 0) continue;
                int suffix = SkipHorizontalSpace(text, close + 1, end);
                if (suffix != end && !HasPrefix(text, suffix, end, "(at ") && !HasPrefix(text, suffix, end, "[0x") &&
                    !HasPrefix(text, suffix, end, "in ") && !HasPrefix(text, suffix, end, "<0x"))
                    continue;

                int nameEnd = open;
                while (nameEnd > start && IsHorizontalSpace(text[nameEnd - 1])) nameEnd--;
                result |= ClassifyFrameName(text.Substring(start, nameEnd - start));
            }
            return result;
        }

        private static bool IsStackHeading(string text, int start, int end)
        {
            const string heading = "Stack trace:";
            return HasPrefix(text, start, end, heading) && SkipHorizontalSpace(text, start + heading.Length, end) == end;
        }

        private static bool TrySkipWrapper(string text, ref int start, int end)
        {
            const string dynamicWrapper = "(wrapper dynamic-method)";
            const string managedWrapper = "(wrapper managed-to-native)";
            int length = HasPrefix(text, start, end, dynamicWrapper) ? dynamicWrapper.Length :
                HasPrefix(text, start, end, managedWrapper) ? managedWrapper.Length : 0;
            if (length == 0 || start + length >= end || !IsHorizontalSpace(text[start + length])) return false;
            start = SkipHorizontalSpace(text, start + length, end);
            return true;
        }

        private static GameplayFamily ClassifyFrameName(string name)
        {
            int wrapper = name.IndexOf(".DMD<", StringComparison.Ordinal);
            if (wrapper >= 0)
            {
                int inner = wrapper + ".DMD<".Length;
                int separator = name.IndexOf("::", inner, StringComparison.Ordinal);
                if (separator - inner != wrapper || name[name.Length - 1] != '>' ||
                    string.CompareOrdinal(name, 0, name, inner, wrapper) != 0)
                    return GameplayFamily.None;
                name = name.Substring(inner, name.Length - inner - 1);
            }
            int colon = name.IndexOf(':');
            if (colon >= 0)
            {
                int separatorLength = colon + 1 < name.Length && name[colon + 1] == ':' ? 2 : 1;
                name = name.Substring(0, colon) + "." + name.Substring(colon + separatorLength);
            }
            return FrameFamilies.TryGetValue(name, out GameplayFamily family) ? family : GameplayFamily.None;
        }

        // Also used by the retained-log fixture reader on complete lines.
        internal static int ExceptionKind(string text, int start, int end)
        {
            int tokenEnd = start, simpleName = start;
            while (tokenEnd < end && text[tokenEnd] != ':')
            {
                char c = text[tokenEnd];
                if (c == '.' || c == '+')
                {
                    if (tokenEnd == simpleName) return 0;
                    simpleName = tokenEnd + 1;
                }
                else if (c != '_' && !(c >= 'A' && c <= 'Z') && !(c >= 'a' && c <= 'z') &&
                         !(c >= '0' && c <= '9')) return 0;
                tokenEnd++;
            }
            int length = tokenEnd - simpleName;
            const string suffix = "Exception";
            if (length < suffix.Length || length > 96 || tokenEnd - start > 192 ||
                string.CompareOrdinal(text, tokenEnd - suffix.Length, suffix, 0, suffix.Length) != 0)
                return 0;
            return text.Substring(start, tokenEnd - start) switch
            {
                "NullReferenceException" or "System.NullReferenceException" => 1,
                "InvalidOperationException" or "System.InvalidOperationException" => 2,
                "MissingReferenceException" or "UnityEngine.MissingReferenceException" => 3,
                "IndexOutOfRangeException" or "System.IndexOutOfRangeException" => 4,
                "ArgumentException" or "ArgumentNullException" or "ArgumentOutOfRangeException" or
                "System.ArgumentException" or "System.ArgumentNullException" or "System.ArgumentOutOfRangeException" => 5,
                _ => 6
            };
        }

        private static int FindLineEnd(string text, int start, int limit)
        {
            int end = text.IndexOfAny(LineBreaks, start, limit - start);
            return end < 0 ? limit : end;
        }

        private static int SkipHorizontalSpace(string text, int start, int end)
        {
            while (start < end && IsHorizontalSpace(text[start])) start++;
            return start;
        }

        private static bool IsHorizontalSpace(char c) => c == ' ' || c == '\t';
        private static bool HasPrefix(string text, int start, int end, string prefix) =>
            prefix.Length <= end - start && string.CompareOrdinal(text, start, prefix, 0, prefix.Length) == 0;

        private static Dictionary<string, GameplayFamily> CreateFrameFamilies()
        {
            var result = new Dictionary<string, GameplayFamily>(StringComparer.Ordinal);
            void Add(GameplayFamily family, string owner, params string[] methods)
            {
                foreach (string method in methods) result.Add(owner + "." + method, family);
            }

            Add(GameplayFamily.Build, "SpaceCraft.PlayerBuilder", "InputOnAction", "OnConstructed");
            Add(GameplayFamily.Build, "SpaceCraft.ConstructibleGhost", "Place");
            Add(GameplayFamily.Build, "SpaceCraft.WorldObjectsHandler", "CreateAndInstantiateWorldObject",
                "CreateAndInstantiateWorldObjectServerRpc", "CreateAndInstantiateWorldObjectClientRpc");
            Add(GameplayFamily.Build, "ARCHITECT.StructuredDeployment.ReflectionHelper", "GetGhostGameObject");
            Add(GameplayFamily.Build, "ARCHITECT.StructuredDeployment.DeploymentManager", "IsPanelConstrained");
            Add(GameplayFamily.Build, "ARCHITECT.BuildModeHud", "RefreshValues");
            Add(GameplayFamily.Build, "ARCHITECT.MP.PlacementQueue", "ExpireInFlight");
            Add(GameplayFamily.Build, "ARCHITECT.MoveObject.MoveObjectUpdater", "TryPickUp", "ResolveThenAim",
                "PickUpResolved", "ProceedGrab");

            const string inventories = "SpaceCraft.InventoriesHandler";
            Add(GameplayFamily.InventoryLink, inventories, "GetOrCreateNewInventory",
                "GetOrCreateNewInventoryFromWoIDServerRpc", "GetOrCreateNewInventoryServerRpc",
                "UpdateOrCreateInventoryFromMessage");
            Add(GameplayFamily.InventoryLink, "SpaceCraft.InventoryAssociated", "GetInventory", "SetInventory");
            Add(GameplayFamily.InventoryLink, "SpaceCraft.InventoryAssociatedProxy", "GetInventory",
                "GetRequestedInventoryData", "GetInventoryIdClientRpc");
            Add(GameplayFamily.InventoryLink, "SpaceCraft.ActionOpenable", "OnAction", "OpenInventories");
            Add(GameplayFamily.InventoryLink, "SpaceCraft.UiWindowContainer", "SetInventories");
            Add(GameplayFamily.InventoryLink, "SpaceCraft.InventoryDisplayer", "TrueRefreshContent");
            Add(GameplayFamily.InventoryLink, "SpaceCraft.InventoryDisplayer+<UpdateUiAfterAFrame>d__33", "MoveNext");
            Add(GameplayFamily.InventoryLink, "StorageCustomization.BepInExPlugin+ActionOpenable_OnAction_Patch",
                "Prefix");
            Add(GameplayFamily.InventoryLink,
                "StorageCustomization.BepInExPlugin+InventoryDisplayer_TrueRefreshContent_Patch+<WaitAndFixDisplay>d__1",
                "MoveNext");

            Add(GameplayFamily.InventoryMutation, "SpaceCraft.Inventory", "AddItem", "RemoveItem");
            Add(GameplayFamily.InventoryMutation, inventories, "TransferItem", "TransferAllItems",
                "TransferAllSameGroup", "TransferItemServerRpc", "TransferAllItemsServerRpc",
                "RemoveWorldObjectFromInventory");
            Add(GameplayFamily.InventoryMutation, "ARCHITECT.MoveObject.MoveObjectHelpers", "RestoreItemsMp");
            Add(GameplayFamily.InventoryMutation, "ARCHITECT.MP.InvNet", "AddExisting", "Remove");
            Add(GameplayFamily.AddOrRemoveRpc, inventories, "AddOrRemoveItemClientRpc");
            Add(GameplayFamily.AddNewRpc, inventories, "AddNewItemClientRpc");
            Add(GameplayFamily.RetrieveRpc, inventories, "RetrieveInventoryClientRpc");

            Add(GameplayFamily.Logistics, "SpaceCraft.LogisticManager", "SetLogisticTasks", "CreateNewTaskForWorldObject");
            Add(GameplayFamily.Logistics, "SpaceCraft.LogisticTask", "SetTaskState");
            Add(GameplayFamily.Logistics, "ARCHITECT.MP.LogiNet", "Push");
            Add(GameplayFamily.Drone, "SpaceCraft.Drone", "UpdateState", "DroneLoad", "DroneUnload", "EndAssignement");
            const string stacking = "PlanetCrafterInventoryStacking.InventoryPatches";
            Add(GameplayFamily.Drone, stacking, "Postfix_DroneLoad", "Prefix_DroneUnload", "Prefix_DroneEndAssignement");
            Add(GameplayFamily.AutoCraft, "SpaceCraft.MachineAutoCrafter", "TryToCraft", "SetItemsInRange",
                "GetInRange", "CraftIfPossible");
            Add(GameplayFamily.AutoCraft, stacking, "Prefix_MachineAutoCrafterTryToCraft", "GuardedAutoCrafterLoop");
            Add(GameplayFamily.Prefetch, stacking, "PrefetchNearbyContainerInventories");
            Add(GameplayFamily.Prefetch, stacking + "+<RemoteCraftPrefetchLoop>d__348", "MoveNext");

            Add(GameplayFamily.Movement, "SpaceCraft.PlayerMovable", "UpdatePlayerMovement");
            Add(GameplayFamily.Movement, "ARCHITECT.JetpackHold.JetpackHoldUpdater", "HandleMovementInternal");
            Add(GameplayFamily.Movement, stacking, "Prefix_NoclipMovement");
            Add(GameplayFamily.Ground, "SpaceCraft.PlayerGroundRelation", "UpdateGroundRelation", "GetGroundDistance");
            Add(GameplayFamily.Scene, "SpaceCraft.SectorEnter", "OnTriggerEnter");
            Add(GameplayFamily.Scene, "SpaceCraft.Sector", "LoadSector");
            Add(GameplayFamily.Scene, "SpaceCraft.SceneLoader", "LoadSceneAsync");
            Add(GameplayFamily.Lifecycle, "SpaceCraft.VegetationTree", "UpdateConditions", "OnEnable", "OnSectorLoaded");
            Add(GameplayFamily.Lifecycle, "SpaceCraft.GroupNetworkContainer", "StartAndStopPhysicsAfterDelayClientRpc",
                "OnNetworkSpawn");
            Add(GameplayFamily.Lifecycle, "SpaceCraft.GroupNetworkBase", "OnNetworkSpawn");
            return result;
        }
    }
}
