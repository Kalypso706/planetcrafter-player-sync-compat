using System;
using System.Reflection;
using System.Collections.Generic;
using BepInEx.Bootstrap;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine;
using UnityEngine.SceneManagement;

namespace PlanetCrafterPlayerSync
{
    internal sealed class ResearchHooks : IDisposable
    {
        private const BindingFlags GameMethods = BindingFlags.DeclaredOnly | BindingFlags.Instance |
            BindingFlags.Static | BindingFlags.Public | BindingFlags.NonPublic;
        private static readonly Guid ReviewedGame = new Guid("40300496-8ff8-4d16-bb4a-13de1143f7b8");
        private static readonly Guid ReviewedStacking = new Guid("9d79134e-7ea7-4466-a646-8f9ebbe003d6");
        private readonly ResearchRecorder recorder;
        private readonly ResearchTap taps;
        private readonly Queue<Action> pending = new Queue<Action>();
        private int lastRole = -1, lastScene, lastPeerCount = -1;
        private bool disposed;

        internal ResearchHooks(ResearchRecorder recorder)
        {
            this.recorder = recorder;
            taps = new ResearchTap(recorder);

            Add(GameplayFamily.Build, typeof(PlayerBuilder), "InputOnAction", typeof(bool));
            Add(GameplayFamily.Build, typeof(PlayerBuilder), "OnConstructed", typeof(GameObject));
            Add(GameplayFamily.Build, typeof(ActionDeconstructible), "Deconstruct");
            Add(GameplayFamily.Build, typeof(ActionDeconstructible), "CheckDeconstructOnServer");
            Add(typeof(CraftManager), "TryToCraftInInventory", typeof(ActionCrafter), typeof(PlayerMainController), typeof(GroupItem));
            Add(typeof(CraftManager), "TryToCraftInWorld", typeof(ActionCrafter), typeof(PlayerMainController), typeof(GroupItem), typeof(bool));
            Add(GameplayFamily.AutoCraft, typeof(MachineAutoCrafter), "CraftIfPossible", typeof(Group));
            Add(ResearchTap.Shape.Inventory, GameplayFamily.InventoryMutation, typeof(Inventory), "AddItem", typeof(WorldObject), typeof(bool));
            Add(ResearchTap.Shape.Inventory, GameplayFamily.InventoryMutation, typeof(Inventory), "RemoveItem", typeof(WorldObject));
            Add(ResearchTap.Shape.Transfer, GameplayFamily.InventoryMutation, typeof(InventoriesHandler), "TransferItem",
                typeof(Inventory), typeof(Inventory), typeof(WorldObject), typeof(Action<bool>));
            Add(ResearchTap.Shape.TransferAll, GameplayFamily.InventoryMutation, typeof(InventoriesHandler), "TransferAllItems",
                typeof(Inventory), typeof(Inventory));
            Add(ResearchTap.Shape.TransferAll, GameplayFamily.InventoryMutation, typeof(InventoriesHandler), "TransferAllSameGroup",
                typeof(Inventory), typeof(Inventory), typeof(Group));
            Add(ResearchTap.Shape.TransferRpc, GameplayFamily.InventoryMutation, typeof(InventoriesHandler), "TransferItemServerRpc",
                typeof(int), typeof(int), typeof(int), typeof(RpcParams));
            Add(ResearchTap.Shape.TransferAllRpc, GameplayFamily.InventoryMutation, typeof(InventoriesHandler), "TransferAllItemsServerRpc",
                typeof(int), typeof(int), typeof(RpcParams));
            Add(GameplayFamily.AddOrRemoveRpc, typeof(InventoriesHandler), "AddOrRemoveItemClientRpc", typeof(bool), typeof(ClientRpcParams));
            Add(GameplayFamily.Lifecycle, typeof(WorldObjectsHandler), "CreateNewWorldObject", typeof(Group), typeof(int), typeof(GameObject), typeof(bool));
            Add(ResearchTap.Shape.WorldDestroy, GameplayFamily.Lifecycle, typeof(WorldObjectsHandler), "DestroyWorldObject", typeof(WorldObject), typeof(bool));
            Add(ResearchTap.Shape.WorldDestroyRpc, GameplayFamily.Lifecycle, typeof(WorldObjectsHandler), "DestroyWorldObjectServerRpc", typeof(int), typeof(bool));
            Add(GameplayFamily.Lifecycle, typeof(WorldObjectsHandler), "CreateAndInstantiateWorldObjectServerRpc", typeof(int), typeof(Vector3), typeof(Quaternion),
                typeof(bool), typeof(bool), typeof(bool), typeof(bool), typeof(RpcParams));
            Add(GameplayFamily.Logistics, typeof(LogisticManager), "CreateNewTaskForWorldObject", typeof(Inventory), typeof(Inventory), typeof(WorldObject));
            Add(ResearchTap.Shape.LogisticsState, GameplayFamily.Logistics, typeof(LogisticTask), "SetTaskState", typeof(LogisticData.TaskState));

            AddReviewed(GameplayFamily.AddNewRpc, "SpaceCraft.InventoriesHandler", "AddNewItemClientRpc",
                typeof(bool), typeof(int), typeof(ClientRpcParams));
            AddReviewed(GameplayFamily.RetrieveRpc, "SpaceCraft.InventoriesHandler", "RetrieveInventoryClientRpc",
                typeof(int), typeof(int), typeof(int[]), typeof(int[]), typeof(bool), typeof(ClientRpcParams));
            AddReviewed(GameplayFamily.InventoryLink, "SpaceCraft.InventoryAssociated", "GetInventory", typeof(Action<Inventory>));
            AddReviewed(GameplayFamily.InventoryLink, "SpaceCraft.InventoryAssociatedProxy", "GetInventory", typeof(Action<Inventory, WorldObject>));
            AddReviewed(GameplayFamily.InventoryLink, "SpaceCraft.InventoryAssociatedProxy", "GetRequestedInventoryData");
            AddReviewed(GameplayFamily.InventoryLink, "SpaceCraft.ActionOpenable", "OnAction");
            AddReviewed(GameplayFamily.Drone, "SpaceCraft.Drone", "DroneLoad");
            AddReviewed(GameplayFamily.Drone, "SpaceCraft.Drone", "DroneUnload");
            AddReviewed(GameplayFamily.Drone, "SpaceCraft.Drone", "EndAssignement");
            AddReviewed(GameplayFamily.Ground, "SpaceCraft.PlayerGroundRelation", "UpdateGroundRelation");
            AddReviewed(GameplayFamily.Scene, "SpaceCraft.Sector", "LoadSector");
            pending.Enqueue(ObserveReviewedPrefetch);
        }

        internal string Status => taps.Status;

        private void Add(Type type, string name, params Type[] signature) =>
            Add(ResearchTap.Shape.Call, GameplayFamily.None, type, name, signature);

        private void Add(GameplayFamily family, Type type, string name, params Type[] signature) =>
            Add(ResearchTap.Shape.Call, family, type, name, signature);

        private void AddReviewed(GameplayFamily family, string type, string name, params Type[] signature)
        {
            pending.Enqueue(() =>
            {
                var game = typeof(InventoriesHandler).Assembly;
                Type matched = game.ManifestModule.ModuleVersionId == ReviewedGame ? game.GetType(type, false) : null;
                MethodInfo method = matched?.GetMethod(name, GameMethods, null, signature, null);
                // Missing or changed builds have no hook coverage for this boundary.
                taps.Install(method, type + "." + name, family: family);
            });
        }

        private void Add(ResearchTap.Shape shape, GameplayFamily family, Type type, string name, params Type[] signature)
        {
            pending.Enqueue(() =>
            {
                string target = type.Name + "." + name;
                MethodInfo method = type.GetMethod(name, GameMethods, null, signature, null);
                if (shape == ResearchTap.Shape.LogisticsState)
                {
                    taps.Install(method, target, shape, count: GetTaskState, worldId: GetTaskItemId, family: family);
                    return;
                }
                taps.Install(method, target, shape, InventoryCount, GetInventoryId, GetWorldId, family);
            });
        }

        private void ObserveReviewedPrefetch()
        {
            const string name = "PrefetchNearbyContainerInventories";
            const string type = "PlanetCrafterInventoryStacking.InventoryPatches";
            MethodInfo method = null;
            if (Chainloader.PluginInfos.TryGetValue("com.frozenshtoldts.inventorystacking", out var plugin) &&
                plugin?.Metadata.Version.ToString() == "2.0.7" && plugin.Instance && plugin.Instance.isActiveAndEnabled)
            {
                var assembly = plugin.Instance.GetType().Assembly;
                if (assembly.ManifestModule.ModuleVersionId == ReviewedStacking)
                    method = assembly.GetType(type, false)?.GetMethod(name, GameMethods, null, Type.EmptyTypes, null);
                if (method?.ReturnType != typeof(void) || !method.IsPrivate || !method.IsStatic)
                    method = null;
            }
            taps.Install(method, type + "." + name, family: GameplayFamily.Prefetch);
        }

        private static int InventoryCount(object value) => (value as Inventory)?.GetInsideWorldObjects()?.Count ?? -1;
        private static int GetInventoryId(object value) => (value as Inventory)?.GetId() ?? 0;
        private static int GetWorldId(object value) => (value as WorldObject)?.GetId() ?? 0;
        private static int GetTaskState(object value) => value is LogisticTask task ? (int)task.GetTaskState() : -1;
        private static int GetTaskItemId(object value) => (value as LogisticTask)?.GetWorldObjectToMove()?.GetId() ?? 0;

        internal void Tick()
        {
            if (disposed) return;
            var manager = NetworkManager.Singleton;
            int role = 0, peerCount = -1;
            if (manager && manager.IsListening)
            {
                role = manager.IsHost ? 3 : manager.IsServer ? 2 : manager.IsClient ? 1 : 0;
                if (manager.IsServer)
                    peerCount = manager.ConnectedClientsIds?.Count ?? 0;
            }
            int scene = SceneManager.GetActiveScene().handle;
            if (lastScene != scene || lastRole != role || lastPeerCount != peerCount)
            {
                recorder.Emit("authority_state", "gameplay", a: role, b: peerCount,
                    tag: lastScene != scene ? "scene-changed" : "network-changed");
                lastScene = scene;
                lastRole = role;
                lastPeerCount = peerCount;
            }
            // Harmony compiles each wrapper synchronously. Install one target per game update.
            if (pending.Count != 0) pending.Dequeue()();
            taps.Tick(role);
        }

        internal void BeginStop()
        {
            if (disposed) return;
            disposed = true;
            pending.Clear();
            taps.BeginStop();
        }

        internal bool TickCleanup() => taps.TickCleanup();

        public void Dispose()
        {
            BeginStop();
            taps.Dispose();
        }
    }
}
