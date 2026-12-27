using System;
using System.Collections.Generic;
using System.Reflection;
using BepInEx;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine;
using Stopwatch = System.Diagnostics.Stopwatch;

namespace TradeRocketStacks
{
    // Unity owns the inventories and the native completion callback. Resolve and
    // dispatch on its thread in short, bounded batches, with one operation in flight.
    internal sealed class BulkFeed : IDisposable
    {
        private const int ActionsPerUpdate = 8;
        private const int MaxCandidatesInspected = 8192;
        private const int MaxDroneTasksInspected = 16384;
        private const string StorageLimitsId = "local.planetcrafter.storagelimits";
        private static readonly Version MinimumStorageLimits = new Version(1, 0, 2);
        private static readonly FieldInfo RocketInventory = AccessTools.DeclaredField(typeof(MachineRocketBackAndForth), "_inventory");
        private readonly ManualLogSource log;
        private readonly ConfigEntry<int> stackSize;
        private readonly Func<Inventory, int> effectiveCapacity;
        private readonly Dictionary<string, Candidate> stock = new Dictionary<string, Candidate>(StringComparer.Ordinal);
        private readonly Dictionary<string, int> cargo = new Dictionary<string, int>(StringComparer.Ordinal);
        private readonly Dictionary<Group, bool> eligibility = new Dictionary<Group, bool>();
        private readonly Dictionary<(Inventory, Group), int> sentThisBatch = new Dictionary<(Inventory, Group), int>();
        private readonly Dictionary<string, long> audit = new Dictionary<string, long>(StringComparer.Ordinal);

        internal ConfigEntry<bool> Enabled { get; }
        internal ConfigEntry<string> Route { get; }
        internal ConfigEntry<int> ReservePerGroup { get; }
        internal ConfigEntry<int> StartAtAvailable { get; }
        internal ConfigEntry<int> DestinationItemLimit { get; }
        internal ConfigEntry<float> IntervalSeconds { get; }
        internal ConfigEntry<float> IdleLaunchAfterSeconds { get; }
        internal ConfigEntry<int> MinLaunchItems { get; }

        private sealed class RouteState
        {
            internal BulkFeedRoute Rule;
            internal Inventory Destination;
            internal bool Draining;
            internal WorldObject LastMoved;
            internal float MoveTime;
            internal string Status;
        }

        private sealed class Pending
        {
            internal RouteState Route;
            internal Inventory Source, Destination;
            internal WorldObject Item;
            internal float Deadline;
            internal bool? Acknowledged;
        }

        private struct Candidate
        {
            internal WorldObject Item;
            internal int Count;
        }

        private struct Endpoints
        {
            internal Inventory Source, Destination;
            internal MachineRocketBackAndForthTrade Trade;
        }

        private WorldObjectsHandler world;
        private InventoriesHandler inventories;
        private int planetHash;
        private RouteState[] routes = Array.Empty<RouteState>();
        private string routeSetting;
        private bool configured, suspended, disposed;
        private float nextScan, nextReport;
        private int cursor;
        private Pending pending;
        private Func<Inventory, Group, int> automaticItemLimit;
        private Func<Inventory, Group, int> automaticItemReserve;
        private Func<Inventory, Group, int> automaticBatchLimit;
        private Func<Inventory, Group, int> automaticItemsPending;
        private bool storageLimitsChecked;
        private long attempts, moved, rejected, ambiguous, slowBatches, launches;

        internal BulkFeed(ConfigFile config, ManualLogSource log, ConfigEntry<int> stackSize, Func<Inventory, int> effectiveCapacity)
        {
            this.log = log;
            this.stackSize = stackSize;
            this.effectiveCapacity = effectiveCapacity;
            const string section = "Bulk Feed";
            Enabled = config.Bind(section, "Enabled", false, "Move approved sale cargo from configured Exchange Rockets to Trade Rockets on this host.");
            Route = config.Bind(section, "Route", "", "Exchange and Trade world object IDs followed by a filter. Use ExchangeID>TradeID:ItemID,OtherItem or * for all saleable cargo or & for matching Demand. Put one route first for highest priority and separate routes with semicolons.");
            ReservePerGroup = config.Bind(section, "ReservePerGroup", 0, new ConfigDescription("Keep this many eligible items of each group in the exchange.", new AcceptableValueRange<int>(0, 25000)));
            StartAtAvailable = config.Bind(section, "StartAtAvailable", 1, new ConfigDescription("Eligible units above reserves required to start draining an exchange.", new AcceptableValueRange<int>(1, 25000)));
            DestinationItemLimit = config.Bind(section, "DestinationItemLimit", 0, new ConfigDescription("Total loose item limit per Trade Rocket. Zero uses its stacked capacity.", new AcceptableValueRange<int>(0, 25000)));
            IntervalSeconds = config.Bind(section, "IntervalSeconds", 0.25f, new ConfigDescription("Seconds between feed batches.", new AcceptableValueRange<float>(0.1f, 60f)));
            IdleLaunchAfterSeconds = config.Bind(section, "IdleLaunchAfterSeconds", 0f, new ConfigDescription("Seconds without a confirmed transfer before an eligible Trade Rocket can depart in its native Auto mode. Zero disables this option.", new AcceptableValueRange<float>(0f, 600f)));
            MinLaunchItems = config.Bind(section, "MinLaunchItems", 1, new ConfigDescription("Minimum cargo items for an optional idle launch.", new AcceptableValueRange<int>(1, 25000)));
        }

        internal void Tick()
        {
            if (disposed || !Enabled.Value && !configured && pending == null)
                return;

            float now = Time.unscaledTime;
            if (now < nextScan)
                return;
            nextScan = now + IntervalSeconds.Value;

            try
            {
                if (!ObserveWorld())
                    return;

                ResolvePending(now);
                if (pending != null)
                {
                    if (now >= pending.Deadline && !suspended)
                        Suspend("transfer confirmation timed out");
                    return;
                }

                if (!Enabled.Value)
                {
                    configured = false;
                    routes = Array.Empty<RouteState>();
                    cursor = 0;
                    return;
                }

                if (!configured || !string.Equals(routeSetting, Route.Value, StringComparison.Ordinal))
                    LoadRoutes();

                if (suspended || routes.Length == 0)
                    return;

                if (!BindStorageLimits())
                {
                    Record("Storage Limits 1.0.2 API unavailable");
                    return;
                }

                var logistics = Managers.GetManager<LogisticManager>();
                if (!logistics || !logistics.GetIsInited() || logistics.GetPaused() || !logistics.GetGlobalLogisticsEnabled())
                {
                    Record("logistics paused or unavailable");
                    return;
                }

                var tasks = logistics.GetAllCurrentTasks();
                if (tasks == null || tasks.Count > MaxDroneTasksInspected)
                {
                    Record("drone task ledger unavailable or over limit");
                    return;
                }

                long batchStart = Stopwatch.GetTimestamp();
                sentThisBatch.Clear();
                for (int i = 0; i < ActionsPerUpdate && pending == null && !suspended; i++)
                {
                    long rejectionsBeforeAction = rejected;
                    bool dispatched = TryRoute(routes[cursor], tasks, now);
                    if (rejected != rejectionsBeforeAction)
                        break;
                    if (!dispatched)
                    {
                        cursor++;
                        if (cursor >= routes.Length)
                        {
                            cursor = 0;
                            break;
                        }
                    }
                    if (Stopwatch.GetTimestamp() - batchStart >= Stopwatch.Frequency / 500)
                    {
                        slowBatches++;
                        break;
                    }
                }
            }
            catch (Exception ex)
            {
                Suspend("game state or API failed (" + ex.GetType().Name + ")");
            }
            finally
            {
                if (now >= nextReport && audit.Count > 0)
                {
                    nextReport = now + 30f;
                    Report();
                }
            }
        }

        private bool ObserveWorld()
        {
            var network = NetworkManager.Singleton;
            bool host = network && network.IsHost && network.IsListening;
            var nextWorld = host ? WorldObjectsHandler.Instance : null;
            var nextInventories = host ? InventoriesHandler.Instance : null;
            var loader = nextWorld ? Managers.GetManager<PlanetLoader>() : null;
            int nextPlanet = loader ? loader.GetCurrentPlanetData()?.GetPlanetHash() ?? 0 : 0;
            if (nextWorld != world || nextInventories != inventories ||
                !ReferenceEquals(nextWorld, world) || !ReferenceEquals(nextInventories, inventories) || nextPlanet != planetHash)
            {
                if (pending != null)
                {
                    Record("world changed during transfer");
                    if (!ReferenceEquals(nextInventories, inventories) || !nextInventories)
                        pending = null;
                    else
                        Suspend("planet changed during transfer");
                }
                world = nextWorld;
                inventories = nextInventories;
                planetHash = nextPlanet;
                configured = false;
                if (pending == null)
                    suspended = false;
            }
            return world && world.IsSpawned && inventories && inventories.IsSpawned && planetHash != 0;
        }

        private void LoadRoutes()
        {
            configured = true;
            routeSetting = Route.Value;
            cursor = 0;
            var rules = BulkFeedRoute.ParseList(routeSetting);
            if (rules == null)
            {
                routes = Array.Empty<RouteState>();
                Record("route setting missing or invalid");
                log.LogWarning("Bulk feed needs valid Exchange and Trade world object IDs and an item filter.");
                return;
            }

            routes = Array.ConvertAll(rules, rule => new RouteState { Rule = rule });
            Record("routes configured");
            log.LogInfo($"Bulk feed configured for {routes.Length} route(s).");
        }

        private bool BindStorageLimits()
        {
            if (storageLimitsChecked)
                return StorageLimitsReady();

            storageLimitsChecked = true;
            if (Chainloader.PluginInfos.TryGetValue(StorageLimitsId, out PluginInfo limits) &&
                limits.Metadata.Version >= MinimumStorageLimits && limits.Instance != null)
            {
                var api = limits.Instance.GetType().Assembly.GetType("StorageLimits");
                automaticItemLimit = BindLimitApi(api, "AutomaticItemLimit");
                automaticItemReserve = BindLimitApi(api, "AutomaticItemReserve");
                automaticBatchLimit = BindLimitApi(api, "AutomaticBatchLimit");
                automaticItemsPending = BindLimitApi(api, "AutomaticItemsPending");
            }
            if (!StorageLimitsReady())
                log.LogWarning("Bulk feed requires Storage Limits 1.0.2 or newer with automatic limits, reserve, batch size, and pending transfer checks. Update Storage Limits and restart the game.");

            return StorageLimitsReady();
        }

        private bool StorageLimitsReady() =>
            automaticItemLimit != null && automaticItemReserve != null && automaticBatchLimit != null && automaticItemsPending != null;

        private static Func<Inventory, Group, int> BindLimitApi(Type api, string name)
        {
            var method = api?.GetMethod(name, BindingFlags.Public | BindingFlags.Static,
                null, new[] { typeof(Inventory), typeof(Group) }, null);
            return method?.ReturnType == typeof(int)
                ? (Func<Inventory, Group, int>)method.CreateDelegate(typeof(Func<Inventory, Group, int>))
                : null;
        }

        private bool TryRoute(RouteState state, Dictionary<int, LogisticTask> tasks, float now)
        {
            if (!TryGetEndpoints(state, out Endpoints endpoints))
                return false;

            Inventory source = endpoints.Source;
            Inventory destination = endpoints.Destination;
            var sourceEntity = source.GetLogisticEntity();
            var destEntity = destination.GetLogisticEntity();
            if (destEntity.waitingDemandSlots != 0 || DestinationReserved(destination, tasks))
                return Block(state, "Trade Rocket has active drone reservations");
            if (automaticItemsPending(destination, null) != 0)
                return Block(state, "Trade Rocket has pending automatic arrivals or its limits are unavailable");

            int stack = stackSize.Value;
            int slots = destination.GetSize();
            if (!SupportsStacking(source, stack) || !SupportsStacking(destination, stack))
                return Block(state, "Inventory Stacking unavailable for route");

            var destinationItems = destination.GetInsideWorldObjects();
            var sourceItems = source.GetInsideWorldObjects();
            if (destinationItems.Count > MaxCandidatesInspected || sourceItems.Count > MaxCandidatesInspected)
                return Block(state, "rocket cargo exceeds inspection limit");

            var sourceDemand = sourceEntity.GetDemandGroups();
            var destinationDemand = destEntity.GetDemandGroups();
            eligibility.Clear();
            cargo.Clear();
            long cargoValue = 0;
            foreach (WorldObject item in destinationItems)
            {
                if (!SafeCargo(item, state.Rule, sourceDemand, destinationDemand))
                    return Block(state, "Trade Rocket contains unrelated or protected cargo");

                string key = item.GetGroup().id;
                cargo.TryGetValue(key, out int quantity);
                cargo[key] = quantity + 1;
                cargoValue += item.GetGroup().GetTradeValue();
            }
            long slotsUsed = 0;
            foreach (int count in cargo.Values)
                slotsUsed += BulkFeedPolicy.SlotsFor(count, stack);
            if (slotsUsed > slots || cargoValue > int.MaxValue)
                return Block(state, "existing cargo exceeds safe capacity or value");

            if (DestinationItemLimit.Value == 0 || destinationItems.Count < DestinationItemLimit.Value)
            {
                stock.Clear();
                foreach (WorldObject item in sourceItems)
                {
                    if (!SafeCargo(item, state.Rule, sourceDemand, destinationDemand) ||
                        !destination.GetIsAuthorized(item) ||
                        tasks.TryGetValue(item.GetId(), out LogisticTask task) && task.GetTaskState() != LogisticData.TaskState.Done)
                        continue;

                    string key = item.GetGroup().id;
                    if (!stock.TryGetValue(key, out Candidate candidate))
                        candidate.Item = item;
                    candidate.Count++;
                    stock[key] = candidate;
                }

                int available = 0;
                WorldObject selected = null;
                bool batchQuotaReached = false;
                foreach (var row in stock)
                {
                    Group group = row.Value.Item.GetGroup();
                    cargo.TryGetValue(row.Key, out int sameGroupCount);
                    int limit = automaticItemLimit(destination, group);
                    int reserve = Math.Max(ReservePerGroup.Value, automaticItemReserve(source, group));
                    int surplus = BulkFeedPolicy.EligibleQuantity(row.Value.Count, reserve, sameGroupCount, limit);
                    if (surplus <= 0)
                    {
                        if (limit <= sameGroupCount)
                            Record("item cap reached or unavailable");
                        continue;
                    }
                    if (!BulkFeedPolicy.CanAdd(sameGroupCount, stack, slotsUsed, slots, cargoValue, group.GetTradeValue()))
                        continue;
                    int maximumBatch = automaticBatchLimit(source, group);
                    if (maximumBatch <= 0)
                    {
                        Record("supply batch blocked or unavailable");
                        continue;
                    }
                    available += surplus;
                    sentThisBatch.TryGetValue((source, group), out int sent);
                    if (!BulkFeedPolicy.WithinBatch(sent, maximumBatch))
                    {
                        batchQuotaReached = true;
                        continue;
                    }
                    if (selected == null)
                        selected = row.Value.Item;
                }

                if (selected != null && (state.Draining || available >= StartAtAvailable.Value))
                {
                    state.Draining = true;
                    var batchKey = (source, selected.GetGroup());
                    sentThisBatch.TryGetValue(batchKey, out int sent);
                    sentThisBatch[batchKey] = sent + 1;
                    StartTransfer(state, source, destination, selected, now);
                    return true;
                }
                if (batchQuotaReached)
                {
                    Record("source group batch quota reached");
                    return false;
                }
            }

            return TryIdleLaunch(state, endpoints, destinationItems.Count, now) ||
                Block(state, "waiting for stock, capacity, or start threshold");
        }

        private bool TryGetEndpoints(RouteState state, out Endpoints endpoints)
        {
            endpoints = default;
            WorldObject exchangeObject = world.GetWorldObjectViaId(state.Rule.ExchangeId);
            WorldObject tradeObject = world.GetWorldObjectViaId(state.Rule.TradeId);
            if (exchangeObject?.GetGroup()?.id != "InterplanetaryExchangePlatform1" || tradeObject?.GetGroup()?.id != "TradePlatform1" ||
                exchangeObject.GetPlanetHash() != planetHash || tradeObject.GetPlanetHash() != planetHash)
                return Block(state, "waiting for designated rockets on this planet");

            var exchangeView = exchangeObject.GetGameObject();
            var tradeView = tradeObject.GetGameObject();
            var exchange = exchangeView ? exchangeView.GetComponentInChildren<MachineRocketBackAndForthInterplanetaryExchange>() : null;
            var trade = tradeView ? tradeView.GetComponentInChildren<MachineRocketBackAndForthTrade>() : null;
            if (!exchange || !trade || !exchange.isActiveAndEnabled || !trade.isActiveAndEnabled ||
                !exchange.IsRocketOnSite() || !trade.IsRocketOnSite())
            {
                state.LastMoved = null;
                return Block(state, "waiting for both rockets to dock");
            }

            var linkedPlanet = exchange.GetComponent<LinkedPlanetProxy>();
            if (!linkedPlanet || linkedPlanet.GetLinkedPlanet() != 0 || exchangeObject.GetPlanetLinkedHash() != 0)
                return Block(state, "exchange is linked to a destination planet");

            if ((exchange.GetMachineRocketBackAndForthLinkedGroups()?.Count ?? 0) != 0 ||
                (trade.GetMachineRocketBackAndForthLinkedGroups()?.Count ?? 0) != 0)
                return Block(state, "exchange request or Trade Rocket purchase order is queued");

            var source = inventories.GetInventoryById(exchangeObject.GetLinkedInventoryId());
            var destination = inventories.GetInventoryById(tradeObject.GetLinkedInventoryId());
            if (source == null || destination == null || ReferenceEquals(source, destination) ||
                RocketInventory?.GetValue(exchange) != source || RocketInventory?.GetValue(trade) != destination ||
                source.GetLogisticEntity()?.GetWorldObject() != exchangeObject ||
                destination.GetLogisticEntity()?.GetWorldObject() != tradeObject)
                return Block(state, "rocket inventories are not ready");

            if (!ReferenceEquals(state.Destination, destination))
            {
                state.Destination = destination;
                state.LastMoved = null;
                state.Draining = false;
            }
            endpoints = new Endpoints { Source = source, Destination = destination, Trade = trade };
            return true;
        }

        private bool SupportsStacking(Inventory inventory, int stack) =>
            stack > 1 && inventory.GetSize() > 0 && effectiveCapacity(inventory) == (long)inventory.GetSize() * stack;

        private static bool DestinationReserved(Inventory destination, Dictionary<int, LogisticTask> tasks)
        {
            foreach (LogisticTask task in tasks.Values)
                if (ReferenceEquals(task.GetDemandInventory(), destination) && task.GetTaskState() != LogisticData.TaskState.Done)
                    return true;
            return false;
        }

        private bool SafeCargo(WorldObject item, BulkFeedRoute rule, HashSet<Group> sourceDemand, HashSet<Group> destinationDemand)
        {
            if (item == null || item.GetIsPlaced() || item.GetIsLockedInInventory() || (int)item.GetGeneticTraitType() != 0 ||
                !(item.GetGroup() is GroupItem group))
                return false;

            if (eligibility.TryGetValue(group, out bool allowed))
                return allowed;

            allowed = rule.Selects(group.id, sourceDemand.Contains(group), destinationDemand.Contains(group)) &&
                !group.GetCantBeDestroyed() && group.GetTradeValue() > 0 && group.GetTradeCategory() == DataConfig.TradeCategory.Null &&
                group.GetUnlockingInfos()?.GetIsUnlocked(checkIfAvailableOnCurrentPlanet: true) == true;
            eligibility.Add(group, allowed);
            return allowed;
        }

        private void StartTransfer(RouteState route, Inventory source, Inventory destination, WorldObject item, float now)
        {
            var transfer = new Pending { Route = route, Source = source, Destination = destination, Item = item, Deadline = now + 5f };
            pending = transfer;
            attempts++;
            inventories.TransferItem(source, destination, item, success =>
            {
                if (!disposed && ReferenceEquals(pending, transfer))
                    transfer.Acknowledged = success;
                else if (!disposed)
                    Record("late transfer acknowledgement");
            });
            ResolvePending(now);
        }

        private void ResolvePending(float now)
        {
            var transfer = pending;
            if (transfer == null || !transfer.Acknowledged.HasValue)
                return;

            pending = null;
            BulkFeedTransferResult result = BulkFeedPolicy.Classify(transfer.Acknowledged.Value,
                transfer.Source.ContainWorldObject(transfer.Item), transfer.Destination.ContainWorldObject(transfer.Item));
            switch (result)
            {
                case BulkFeedTransferResult.Moved:
                    moved++;
                    transfer.Route.LastMoved = transfer.Item;
                    transfer.Route.MoveTime = now;
                    transfer.Route.Status = "feeding";
                    Record("transfer confirmed");
                    break;
                case BulkFeedTransferResult.Rejected:
                    rejected++;
                    Block(transfer.Route, "native transfer rejected");
                    // Yield after a refusal. A future batch can check fresh inventory state.
                    cursor = (cursor + 1) % Math.Max(1, routes.Length);
                    break;
                default:
                    ambiguous++;
                    Suspend("inventory membership disagrees with native result");
                    break;
            }
        }

        private bool TryIdleLaunch(RouteState state, Endpoints endpoints, int items, float now)
        {
            float delay = IdleLaunchAfterSeconds.Value;
            if (delay <= 0 || items < MinLaunchItems.Value || state.LastMoved == null ||
                now < state.MoveTime + delay || !endpoints.Destination.ContainWorldObject(state.LastMoved))
                return false;

            var setting = endpoints.Trade.GetComponent<SettingProxy>();
            if (!setting || setting.GetSetting() != 1)
                return false;

            // Consume this docking's authorization before requesting a launch. A failed
            // game launch needs another confirmed feed before we can request again.
            state.LastMoved = null;
            state.Draining = false;
            endpoints.Trade.SendBackAndForthRocket();
            launches++;
            Record("idle launch requested");
            return true;
        }

        private bool Block(RouteState state, string reason)
        {
            state.Draining = false;
            Record(reason);
            if (state.Status != reason)
            {
                if (state.Status != "feeding" || reason != "waiting for stock, capacity, or start threshold")
                    log.LogInfo($"Bulk feed route {state.Rule.ExchangeId}>{state.Rule.TradeId} waiting. {reason}.");
                state.Status = reason;
            }
            return false;
        }

        private void Suspend(string reason)
        {
            Record(reason);
            if (!suspended)
                log.LogWarning($"Bulk feed paused because the current world or transfer could not be verified. {reason}.");
            suspended = true;
        }

        private void Record(string status)
        {
            audit.TryGetValue(status, out long count);
            audit[status] = count + 1;
        }

        private void Report()
        {
            var statuses = new List<string>(audit.Count);
            foreach (var entry in audit)
                statuses.Add(entry.Key + "=" + entry.Value);
            log.LogInfo($"Bulk feed attempted={attempts} moved={moved} rejected={rejected} ambiguous={ambiguous} idleLaunches={launches} timeBudgetYields={slowBatches}. {string.Join("; ", statuses)}");
            audit.Clear();
        }

        public void Dispose()
        {
            disposed = true;
            if (pending != null)
                Record("plugin unloaded during transfer");
            pending = null;
            if (audit.Count != 0)
                Report();
        }
    }
}
