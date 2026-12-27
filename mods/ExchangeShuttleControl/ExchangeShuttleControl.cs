using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Reflection;
using BepInEx;
using BepInEx.Configuration;
using HarmonyLib;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine;
using Exchange = SpaceCraft.MachineRocketBackAndForthInterplanetaryExchange;
using Rocket = SpaceCraft.MachineRocketBackAndForth;

namespace ExchangeShuttleControl
{
    [BepInPlugin(Id, "Exchange Shuttle Control", "1.0.0")]
    public sealed class ExchangeShuttleControlPlugin : BaseUnityPlugin
    {
        public const string Id = "com.supere989.exchangeshuttlecontrol";
        private const float PollInterval = 0.2f;
        private const float ProbeInterval = 3f;
        private const float RetryAfterArrival = 30f;
        private const float StatusInterval = 60f;

        private sealed class ShuttleState
        {
            internal Exchange Shuttle;
            internal LinkedListNode<ShuttleState> Node;
            internal Inventory Inventory;
            internal ShuttleCargo.Flight Flight;
            internal bool StartApproved;
            internal bool LaunchAccepted;
            internal bool NeedsReview;
            internal float DockedSince = -1f;
            internal float RetryAt;
            internal string LastHold;
            internal float HoldReportedAt;
        }

        private static ExchangeShuttleControlPlugin instance;
        private static AccessTools.FieldRef<Rocket, Inventory> inventoryField;
        private static AccessTools.FieldRef<Rocket, GrowthProxy> growthField;
        private readonly Dictionary<Exchange, ShuttleState> shuttles = new Dictionary<Exchange, ShuttleState>();
        private readonly LinkedList<ShuttleState> schedule = new LinkedList<ShuttleState>();
        private Harmony harmony;
        private ConfigEntry<ShuttleLaunchMode> mode;
        private ConfigEntry<int> threshold;
        private NetworkManager network;
        private bool ownedServer;
        private float pollAt;
        private float statusAt;
        private long checks, held, launched, confirmed, retained, unresolved, slow;

        public string LastStatus { get; private set; } = "Waiting for a shuttle";

        private void Awake()
        {
            mode = Config.Bind("Auto Launch", "Mode", ShuttleLaunchMode.ItemCount,
                "ItemCount uses the number of cargo items, including items in stacks. Native uses the game's full-inventory rule. Disabled turns off automatic launch. In ItemCount and Disabled, switch Auto Launch off on the shuttle to send it manually.");
            threshold = Config.Bind("Auto Launch", "ItemThreshold", 25, new ConfigDescription(
                "Minimum number of individual cargo items in ItemCount mode. Enable Auto Launch on each shuttle you want to automate.",
                new AcceptableValueRange<int>(LaunchPolicy.MinimumThreshold, LaunchPolicy.MaximumThreshold)));

            harmony = new Harmony(Id);
            try
            {
                inventoryField = AccessTools.FieldRefAccess<Rocket, Inventory>("_inventory");
                growthField = AccessTools.FieldRefAccess<Rocket, GrowthProxy>("_growthProxy");
                Patch(typeof(Rocket), "OnEnable", postfix: nameof(Observe));
                Patch(typeof(Rocket), nameof(Rocket.SetInventoryRocketBackAndForth), postfix: nameof(Observe));
                Patch(typeof(Rocket), "OnDestroy", prefix: nameof(Forget));
                Patch(typeof(Rocket), "OnRocketBackAndForthInventoryModified", prefix: nameof(InventoryChanged));
                Patch(typeof(Exchange), "ProcessRocketLanded", prefix: nameof(Landed));
                Patch(typeof(Rocket), nameof(Rocket.SendRocketBackAndForthFromProxy),
                    prefix: nameof(BeforeSend), postfix: nameof(AfterSend));
                Patch(typeof(Exchange), "ProcessRocketTask", prefix: nameof(BeforeDelivery), finalizer: nameof(AfterDelivery));
                instance = this;
                Logger.LogInfo("Exchange Shuttle Control is ready. ItemCount reads stack contents and verifies delivery plans on the host.");
            }
            catch (Exception error)
            {
                harmony.UnpatchSelf();
                Logger.LogError($"Shuttle hooks are unavailable. The game's launch rules are active. {error}");
            }
        }

        private void Patch(Type type, string name, string prefix = null, string postfix = null, string finalizer = null)
        {
            var target = AccessTools.DeclaredMethod(type, name) ?? throw new MissingMethodException(type.FullName, name);
            harmony.Patch(target, Hook(prefix), Hook(postfix), finalizer: Hook(finalizer));
        }

        private static HarmonyMethod Hook(string name)
        {
            if (name == null)
                return null;
            var method = typeof(ExchangeShuttleControlPlugin).GetMethod(name, BindingFlags.Static | BindingFlags.NonPublic);
            return new HarmonyMethod(method);
        }

        private static bool IsHost()
        {
            var current = NetworkManager.Singleton;
            return current != null && current.IsListening && current.IsServer;
        }

        private static bool IsAutomatic(Exchange shuttle)
        {
            var setting = shuttle.GetComponent<SettingProxy>();
            return setting != null && setting.GetSetting() == 1;
        }

        private static void Observe(Rocket __instance)
        {
            if (instance != null && __instance is Exchange shuttle)
                instance.GetState(shuttle);
        }

        private static void Forget(Rocket __instance)
        {
            if (instance != null && __instance is Exchange shuttle &&
                instance.shuttles.TryGetValue(shuttle, out var state))
                instance.Remove(state);
        }

        private static bool InventoryChanged(Rocket __instance)
        {
            var owner = instance;
            if (owner == null || owner.mode.Value == ShuttleLaunchMode.Native || !IsHost() ||
                !(__instance is Exchange shuttle))
                return true;
            // Guests may still send stock requests. BeforeSend enforces the host's policy.
            owner.GetState(shuttle);
            return false;
        }

        private static bool Landed(Exchange __instance)
        {
            var owner = instance;
            if (owner == null || owner.mode.Value == ShuttleLaunchMode.Native || !IsHost())
                return true;
            owner.GetState(__instance).DockedSince = Time.time;
            return false;
        }

        private static bool BeforeSend(Rocket __instance, ref bool __result)
        {
            var owner = instance;
            if (owner == null || !(__instance is Exchange shuttle) || !IsHost() ||
                owner.mode.Value == ShuttleLaunchMode.Native || !IsAutomatic(shuttle))
                return true;
            var state = owner.GetState(shuttle);
            if (state.StartApproved && state.Flight != null)
                return true;
            __result = false;
            owner.ReportHold(state, "Automatic launch is controlled by the host. Switch Auto Launch off for a manual trip.");
            return false;
        }

        private static void AfterSend(Rocket __instance, bool __result)
        {
            var owner = instance;
            if (owner == null || !(__instance is Exchange shuttle) || !IsHost() || !__result ||
                !owner.shuttles.TryGetValue(shuttle, out var state))
                return;
            state.DockedSince = -1f;
            if (state.StartApproved && state.Flight != null)
            {
                state.LaunchAccepted = true;
                owner.launched++;
                owner.Report(state, $"Launched with {state.Inventory.GetInsideWorldObjects().Count} cargo items.");
            }
        }

        private static bool BeforeDelivery(Exchange __instance, ref ShuttleState __state)
        {
            var owner = instance;
            if (owner == null || !IsHost())
                return true;
            var state = owner.GetState(__instance);
            bool recovering = state.Flight == null;
            if (recovering && (owner.mode.Value != ShuttleLaunchMode.ItemCount || !IsAutomatic(__instance)))
                return true;

            __state = state;
            try
            {
                if (state.NeedsReview)
                {
                    owner.ReportHold(state, "The cargo needs review. Destination transfer skipped.");
                    return false;
                }
                if (state.Inventory == null)
                {
                    owner.ReportHold(state, "Shuttle inventory is unavailable. The destination transfer was skipped.");
                    return false;
                }
                if (recovering)
                {
                    if (state.Inventory.GetInsideWorldObjects().Count == 0)
                    {
                        __state = null;
                        return true;
                    }
                    owner.Report(state, "Rechecking cargo on an in-progress automatic trip without a departure record.");
                    state.Flight = ShuttleCargo.TryPrepare(__instance, state.Inventory, out var reason);
                    if (state.Flight == null)
                    {
                        owner.ReportHold(state, $"Destination transfer skipped. {reason} Cargo stays aboard.");
                        return false;
                    }
                }
                if (state.Flight.CanDeliver(__instance, state.Inventory, out var blocked))
                    return true;
                owner.ReportHold(state, $"Destination transfer skipped. {blocked} Cargo stays aboard.");
                return false;
            }
            catch (Exception error)
            {
                owner.ReportHold(state, $"Could not verify arrival. Cargo stays aboard. {error.GetType().Name}");
                return false;
            }
        }

        private static Exception AfterDelivery(ShuttleState __state, Exception __exception)
        {
            var owner = instance;
            if (__state == null || owner == null)
                return __exception;
            var state = __state;
            try
            {
                if (state.Flight != null && state.Inventory != null)
                {
                    var audit = state.Flight.Reconcile(state.Inventory);
                    owner.confirmed += audit.Delivered;
                    owner.retained += audit.Retained;
                    bool unresolvedReceipt = audit.Missing > 0 || audit.Ambiguous > 0 || audit.ManifestChanged;
                    if (unresolvedReceipt)
                    {
                        owner.unresolved += audit.Missing + audit.Ambiguous + (audit.ManifestChanged ? 1 : 0);
                        state.NeedsReview = true;
                    }
                    owner.Report(state, $"Cargo receipt: {audit.Delivered} delivered, {audit.Retained} retained, " +
                        $"{audit.Missing} missing, {audit.Ambiguous} ambiguous." +
                        (audit.Retained > 0 ? $" First retained ID {audit.FirstRetainedId}." : "") +
                        (audit.Missing > 0 ? $" First missing ID {audit.FirstMissingId}." : "") +
                        (audit.Ambiguous > 0 ? $" First ambiguous ID {audit.FirstAmbiguousId}." : "") +
                        (audit.ManifestChanged ? " The source contains unlisted cargo." : "") +
                        (state.NeedsReview ? " Automatic launch paused for review." : ""), unresolvedReceipt);
                    if (audit.Retained > 0)
                        state.RetryAt = Time.time + RetryAfterArrival;
                }
                else
                {
                    owner.retained += state.Inventory?.GetInsideWorldObjects().Count ?? 0;
                    state.RetryAt = Time.time + RetryAfterArrival;
                }
            }
            catch (Exception error)
            {
                owner.unresolved++;
                state.NeedsReview = true;
                owner.Logger.LogError($"Shuttle cargo receipt could not be checked. Automatic launch paused for review. {error}");
            }
            finally
            {
                ReleaseFlight(state);
            }
            if (__exception != null)
            {
                owner.unresolved++;
                state.NeedsReview = true;
                owner.Logger.LogError($"Shuttle cargo processing failed. Check the source and destination. {__exception}");
            }
            // The stock coroutine must continue to land with any retained cargo.
            return null;
        }

        private ShuttleState GetState(Exchange shuttle)
        {
            if (!shuttles.TryGetValue(shuttle, out var state))
            {
                state = new ShuttleState { Shuttle = shuttle };
                state.Node = schedule.AddLast(state);
                shuttles.Add(shuttle, state);
            }
            var current = inventoryField(shuttle);
            if (state.Inventory != current)
            {
                if (state.Flight != null)
                {
                    state.NeedsReview = true;
                    unresolved++;
                    ReleaseFlight(state);
                    Report(state, "The inventory changed during flight. Automatic launch paused for review.");
                }
                state.Inventory = current;
                state.DockedSince = -1f;
            }
            return state;
        }

        private void Update()
        {
            if (instance != this)
                return;
            var now = Time.time;
            if (now < pollAt)
                return;
            pollAt = now + PollInterval;
            var current = NetworkManager.Singleton;
            var host = IsHost();
            if (ownedServer && (!host || network != current))
            {
                int interrupted = 0;
                foreach (var state in schedule)
                {
                    if (state.Flight != null)
                        interrupted++;
                    ReleaseFlight(state);
                }
                if (interrupted > 0)
                {
                    unresolved += interrupted;
                    Logger.LogWarning($"The host session ended with {interrupted} unreconciled shuttle flights.");
                }
                shuttles.Clear();
                schedule.Clear();
            }
            network = current;
            ownedServer = host;
            if (!host || schedule.First == null)
                return;

            if (now >= statusAt)
            {
                statusAt = now + StatusInterval;
                Logger.LogInfo($"Shuttle status: {schedule.Count} tracked, {checks} preflight checks, {held} holds, " +
                    $"{launched} launches, {confirmed} delivered items, {retained} retained items across trips, " +
                    $"{unresolved} audit issues, {slow} slow preflight checks.");
            }

            var node = schedule.First;
            var shuttle = node.Value.Shuttle;
            if (shuttle == null)
            {
                Remove(node.Value);
                return;
            }
            schedule.RemoveFirst();
            schedule.AddLast(node);
            var stateForPoll = node.Value;
            var started = Stopwatch.GetTimestamp();
            try
            {
                Poll(stateForPoll, now);
            }
            catch (Exception error)
            {
                stateForPoll.RetryAt = now + RetryAfterArrival;
                if (stateForPoll.Flight != null && !stateForPoll.LaunchAccepted)
                {
                    // The native launch may have thrown after committing some state.
                    stateForPoll.NeedsReview = true;
                    unresolved++;
                    ReleaseFlight(stateForPoll);
                }
                ReportHold(stateForPoll, $"Unable to check or launch the shuttle. {error.GetType().Name}");
            }
            finally
            {
                var elapsed = (Stopwatch.GetTimestamp() - started) * 1000d / Stopwatch.Frequency;
                if (elapsed > 10d)
                {
                    slow++;
                    if (slow == 1 || slow % 60 == 0)
                        Logger.LogWarning($"Shuttle poll took {elapsed:F1} ms. Slow shuttle polls: {slow}.");
                }
            }
        }

        private void Poll(ShuttleState state, float now)
        {
            var shuttle = state.Shuttle;
            if (state.Inventory == null || growthField(shuttle) == null)
                return;
            if (!shuttle.IsRocketOnSite())
            {
                state.DockedSince = -1f;
                return;
            }
            if (state.Flight != null)
            {
                // Catch arrivals that skipped the delivery callback, for example after another mod intervened.
                ReleaseFlight(state);
                state.NeedsReview = true;
                unresolved++;
                Report(state, "Shuttle returned without a cargo receipt. Automatic launch paused for review.");
            }
            if (state.DockedSince < 0f)
                state.DockedSince = now;
            if (mode.Value != ShuttleLaunchMode.ItemCount || !IsAutomatic(shuttle))
            {
                state.NeedsReview = false;
                state.LastHold = null;
                return;
            }
            if (state.NeedsReview || now < state.RetryAt)
                return;

            var logistics = Managers.GetManager<LogisticManager>();
            var proxy = shuttle.GetComponent<ConstructibleProxy>();
            bool ready = logistics != null && logistics.GetIsInited() && proxy != null && proxy.IsSpawned;
            var count = state.Inventory.GetInsideWorldObjects().Count;
            if (!LaunchPolicy.ShouldLaunch(mode.Value, ready, true, true, count, threshold.Value, now - state.DockedSince))
                return;

            checks++;
            state.RetryAt = now + ProbeInterval;
            state.Flight = ShuttleCargo.TryPrepare(shuttle, state.Inventory, out var reason);
            if (state.Flight == null)
            {
                ReportHold(state, reason);
                return;
            }

            state.StartApproved = true;
            state.LaunchAccepted = false;
            try
            {
                shuttle.SendBackAndForthRocket();
            }
            finally
            {
                state.StartApproved = false;
            }
            if (state.LaunchAccepted)
            {
                state.LastHold = null;
                return;
            }
            ReleaseFlight(state);
            ReportHold(state, "The game did not accept the automatic launch.");
        }

        private void ReportHold(ShuttleState state, string reason)
        {
            held++;
            if (state.LastHold == reason && Time.time < state.HoldReportedAt + RetryAfterArrival)
                return;
            state.LastHold = reason;
            state.HoldReportedAt = Time.time;
            Report(state, reason);
        }

        private void Report(ShuttleState state, string message, bool error = false)
        {
            LastStatus = $"Shuttle inventory {state.Inventory?.GetId() ?? 0}. {message}";
            if (error)
                Logger.LogError(LastStatus);
            else
                Logger.LogInfo(LastStatus);
        }

        private static void ReleaseFlight(ShuttleState state)
        {
            var flight = state.Flight;
            state.Flight = null;
            state.LaunchAccepted = false;
            flight?.Dispose();
        }

        private void Remove(ShuttleState state)
        {
            if (state.Flight != null)
            {
                unresolved++;
                Report(state, "Shuttle disappeared before cargo could be reconciled.");
            }
            ReleaseFlight(state);
            schedule.Remove(state.Node);
            shuttles.Remove(state.Shuttle);
        }

        private void OnDestroy()
        {
            if (instance == this)
                instance = null;
            foreach (var state in schedule)
                ReleaseFlight(state);
            shuttles.Clear();
            schedule.Clear();
            harmony?.UnpatchSelf();
        }
    }
}
