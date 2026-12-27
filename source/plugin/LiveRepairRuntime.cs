using System;
using System.Reflection;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Logging;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine;
using UnityEngine.SceneManagement;
using BepLogger = BepInEx.Logging.Logger;
using BepLogLevel = BepInEx.Logging.LogLevel;

namespace PlanetCrafterPlayerSync
{
    // Unity owns this coordinator and the Harmony gates. Catalog reads,
    // diagnostic callbacks and desktop exchanges use their own workers.
    internal sealed class LiveRepairRuntime : ILogListener
    {
        private const long CountLimit = 1000000000000;
        private const int PerFrameSignals = 24;
        private const float ApprovalProofLifetime = 10f;
        private readonly CollisionGuards guards;
        private readonly ManualLogSource log;
        private readonly RepairChannel channel;
        private readonly LiveModuleRuntime moduleRuntime;
        private readonly LiveRepairSignals signals = new LiveRepairSignals();
        private static LiveRepairRuntime observationTarget;
        private readonly long[] incidents = new long[LiveRepairSignals.Fingerprints.Length];
        private readonly string gameModule = typeof(InventoriesHandler).Assembly.ManifestModule.ModuleVersionId.ToString("D");
        private Task<LiveRepairCatalog> loading = Task.Run(LiveRepairCatalog.Load);
        private LiveRepairCatalog catalog;
        private RuleState[] rules = Array.Empty<RuleState>();
        private LiveRepairBuild[] kit;
        private RepairChannel.Build[] publishedKit = Array.Empty<RepairChannel.Build>();
        private LiveRepairWorldIdentity worldIdentity;
        private RepairChannel.Receipt receipt;
        private RepairChannel.Command confirmation;
        private ApprovalProof approval;
        private bool confirmApproval, dirty = true, catalogFailed, roleReadFailed;
        private bool authorizationReady, allowLocalToggle, preservingRole;
        private LocalAction? localAction;
        private string role = "unassigned";
        private long generation, stale, lastAuditDropped = -1;
        private long authorizationEpoch, preservedLoads, authorizationRefusals;
        private float nextSnapshot, nextIncidentScan;
        private int nextRule;
        private int recipeUndoRevision;
        private RepairChannel.ModuleRevision moduleUndo;
        private string localNote;
        private LiveRepairWorldIdentity activityIdentity;
        private LiveRepairBuild[] activityKit;
        private string activityRole;
        private long activityConsent;
        private bool activityStarted, movementKnown, movementReadFailed, movementUnavailableReported;
        private float movementDue;
        private Vector3 lastActivityPosition;
        private static readonly Func<Component, Transform> ActivityTransform = BindGetter<Func<Component, Transform>>(typeof(Component), "transform");
        private static readonly Func<Transform, Vector3> ActivityPosition = BindGetter<Func<Transform, Vector3>>(typeof(Transform), "position");
        private static readonly Func<Vector3, Vector3, float> ActivityDistance = BindDistance();

        private struct ActivityWorld
        {
            internal bool Observed, LoadingKnown, Loading;
            internal PlayerMainController Player;
        }

        private sealed class RuleState
        {
            internal readonly LiveRepairRule Rule;
            internal bool Paused, Active, Recheck, Incident, Recurred, CleanupPending;
            internal string State = "blocked", Reason = "verification-lost", ScopeReason, DesiredReason;
            internal long BaseChecks, BaseInterventions, BaseFaults, Errors;
            internal float NextCheck;

            internal RuleState(LiveRepairRule rule) { Rule = rule; }
        }

        private readonly struct LocalAction
        {
            internal readonly long Generation;
            internal readonly long AuthorizationEpoch;
            internal readonly string Id;
            internal readonly bool Withdraw;

            internal LocalAction(long generation, long authorizationEpoch, string id, bool withdraw)
            {
                Generation = generation;
                AuthorizationEpoch = authorizationEpoch;
                Id = id;
                Withdraw = withdraw;
            }
        }

        private sealed class ApprovalProof
        {
            internal readonly RepairChannel.Command Command;
            internal readonly LiveRepairBuild[] Kit;
            internal readonly long Generation, AuthorizationEpoch;
            internal readonly LiveRepairWorldIdentity Identity;
            internal readonly float StartedAt;
            internal readonly Task<bool> Worker;

            internal ApprovalProof(RepairChannel.Command command, LiveRepairBuild[] kit, long generation, long authorizationEpoch,
                LiveRepairWorldIdentity identity, float startedAt, Task<bool> worker)
            {
                Command = command;
                Kit = kit;
                Generation = generation;
                AuthorizationEpoch = authorizationEpoch;
                Identity = identity;
                StartedAt = startedAt;
                Worker = worker;
            }
        }

        internal LiveRepairRuntime(string root, string session, ManualLogSource log, CollisionGuards guards,
            Func<string, string, Guid, string> loadedHash)
        {
            this.log = log;
            this.guards = guards;
            channel = new RepairChannel(root, session, log);
            channel.ConfigureRecipes(HudPowerDisplay.WithdrawRecipe, HudPowerDisplay.ActiveRecipeRevision);
            moduleRuntime = new LiveModuleRuntime(root, loadedHash, log);
            channel.ConfigureModules(moduleRuntime.Prepare, moduleRuntime.LoadApproved, moduleRuntime.Withdraw, moduleRuntime.GetResult);
            BepLogger.Listeners.Add(this);
            Volatile.Write(ref observationTarget, this);
        }

        // Called on the Unity thread only after the cargo observer has
        // confirmed the deletion in the same authoritative world.
        internal static void ObserveDroneCargoDestroyed()
        {
            var runtime = Volatile.Read(ref observationTarget);
            if (runtime == null) return;
            if (runtime.generation == 0 || (runtime.role != "host" && runtime.role != "solo"))
            {
                runtime.signals.NoteDropped();
                return;
            }
            runtime.signals.ObserveDroneCargoDestroyed();
        }

        public void LogEvent(object sender, LogEventArgs args)
        {
            if (args == null || (args.Level & (BepLogLevel.Error | BepLogLevel.Fatal)) == 0)
                return;
            try { signals.Observe(args.Source?.SourceName, args.Data as string); }
            catch (Exception) { signals.NoteDropped(); }
        }

        internal void Tick(SessionInventory inventory, float now)
        {
            bool ready = Ready();
            if (!ready && !GameplayActivity.Active && !activityStarted) return;
            var observation = ObserveWorld(out var identity, out var activity);
            string observedRole = observation.Role;
            var currentKit = inventory?.VerifiedRepairKit;
            ObserveActivity(identity, observedRole, activity, currentKit, now);
            if (!ready) return;
            bool replacedAuthorizer = authorizationReady && observation.Authorize && !worldIdentity.SameLivePlayer(identity);
            if (replacedAuthorizer)
                RetireAuthorization();
            ObserveAuthorization(observation);
            if (authorizationReady) CheckProofFailure(inventory, now);
            bool worldChanged = role != observedRole || !worldIdentity.SameWorld(identity);
            if (generation == 0 || worldChanged || !ReferenceEquals(currentKit, kit))
                ChangeScope(currentKit, observedRole, worldChanged);
            worldIdentity = identity;

            DrainSignals(inventory, now);
            ResolveEligibility();
            WithdrawIneligible(now);
            ReconcileOne(now);

            if (localAction.HasValue)
            {
                LocalAction action = localAction.Value;
                localAction = null;
                if (action.Generation == generation && action.AuthorizationEpoch == authorizationEpoch && CanApplyNow(local: true))
                    localNote = ApplyOperator(action.Id, action.Withdraw, now) ? null :
                        "The repair could not be changed in the current game state.";
                else
                    RefuseAuthorization();
            }

            if (dirty || receipt == null || now >= nextSnapshot)
                Publish(now);
            if (recipeUndoRevision != 0)
            {
                if (channel.UndoRecipe(recipeUndoRevision))
                    localNote = "The HUD display was restored.";
                recipeUndoRevision = 0;
            }
            if (moduleUndo != null)
            {
                if (channel.UndoModule(moduleUndo.id, moduleUndo.revision, moduleUndo.digest))
                    localNote = "The signed module change was undone.";
                moduleUndo = null;
            }
            moduleRuntime.Tick(authorizationReady ? kit : null, DateTimeOffset.UtcNow.ToUnixTimeSeconds());
            channel.Tick(receipt, authorizationReady, replacedAuthorizer);
            if (authorizationReady) ProcessConfirmation(inventory, now);
        }

        private void ObserveAuthorization(LiveRepairWorldDecision observation)
        {
            if (observation.PreserveDuringLoad && !preservingRole)
            {
                ResearchMode.Record("repair", "role-preserved", a: ++preservedLoads, b: generation, tag: observation.Role);
                log.LogInfo($"Live repair authorization paused during scene loading. role={observation.Role} generation={generation} loads={preservedLoads}");
            }
            else if (!observation.PreserveDuringLoad && preservingRole && observation.Authorize)
            {
                ResearchMode.Record("repair", "authorization-resumed", a: preservedLoads, b: generation, tag: observation.Role);
                log.LogInfo($"Live repair authorization resumed after scene loading. role={observation.Role} generation={generation} loads={preservedLoads}");
            }
            preservingRole = observation.PreserveDuringLoad;
            allowLocalToggle = observation.AllowLocalToggle;
            if (observation.Authorize == authorizationReady) return;
            authorizationReady = observation.Authorize;
            if (authorizationReady) return;
            RetireAuthorization();
        }

        private void RetireAuthorization()
        {
            authorizationEpoch++;
            if (approval != null || confirmation != null || localAction.HasValue)
                RefuseAuthorization();
            approval = null;
            confirmation = null;
            localAction = null;
        }

        private void RefuseAuthorization()
        {
            Discard();
            localNote = "The game state changed. Review the repair again when the world is ready.";
            ResearchMode.Record("repair", "authorization-refused", a: ++authorizationRefusals, b: generation);
        }

        private void CheckProofFailure(SessionInventory inventory, float now)
        {
            if (approval == null) return;
            if (now - approval.StartedAt >= ApprovalProofLifetime)
            {
                ReportStaleApproval("The repair file check timed out.");
                return;
            }
            if (approval.Worker.IsCompleted && !approval.Worker.GetAwaiter().GetResult())
            {
                inventory?.InvalidateRepairApproval(approval.Kit);
                ResearchMode.Record("repair", "approval-file-mismatch", a: generation, tag: approval.Command.repairId);
                ReportStaleApproval("A repair file no longer matches the verified kit.");
            }
        }

        private void ProcessConfirmation(SessionInventory inventory, float now)
        {
            if (confirmation != null)
            {
                var request = confirmation;
                confirmation = null;
                if (!confirmApproval)
                {
                    approval = null;
                    if (!channel.TryReject(request))
                        ReportStaleApproval("The repair request expired or its game state changed.");
                }
                else if (approval == null && ReferenceEquals(request, channel.Pending))
                {
                    var worker = inventory?.VerifyRepairApproval(kit);
                    if (worker == null)
                        ReportStaleApproval("The repair kit could not be verified.");
                    else
                    {
                        approval = new ApprovalProof(request, kit, generation, authorizationEpoch, worldIdentity, now, worker);
                        localNote = "Checking repair files…";
                    }
                }
            }
            if (approval == null || !approval.Worker.IsCompleted) return;
            var proof = approval;
            approval = null;
            if (!CurrentProof(proof, now) || !proof.Worker.GetAwaiter().GetResult() ||
                !channel.TryApprove(proof.Command, request => ApplyCommand(request, proof)))
                ReportStaleApproval("The repair request expired or its game state changed.");
            else
                localNote = null;
        }

        private bool CurrentProof(ApprovalProof proof, float now) =>
            authorizationReady && proof.Generation == generation && proof.AuthorizationEpoch == authorizationEpoch &&
            ReferenceEquals(proof.Kit, kit) && proof.Identity.SameLivePlayer(worldIdentity) &&
            now - proof.StartedAt < ApprovalProofLifetime;

        private void ReportStaleApproval(string message)
        {
            approval = null;
            localNote = message;
            Discard();
            ResearchMode.Record("repair", "approval-dropped", a: generation);
        }

        private bool Ready()
        {
            if (catalog != null) return true;
            if (loading?.IsCompleted != true) return false;
            if (loading.IsFaulted || loading.IsCanceled)
            {
                log.LogWarning("Live repairs are unavailable. The bundled catalog could not be read.");
                ResearchMode.Record("repair", "catalog-failed", a: 1);
                _ = loading.Exception;
                catalogFailed = true;
                loading = null;
                return false;
            }
            catalog = loading.GetAwaiter().GetResult();
            loading = null;
            rules = Array.ConvertAll(catalog.repairs, rule => new RuleState(rule));
            log.LogInfo($"Live repair catalog ready. revision={catalog.revision} reviewed={rules.Length}");
            return true;
        }

        private LiveRepairWorldDecision ObserveWorld(out LiveRepairWorldIdentity identity, out ActivityWorld activity)
        {
            identity = default;
            activity = default;
            try
            {
                var scene = SceneManager.GetActiveScene();
                var manager = NetworkManager.Singleton;
                var loader = SceneLoader.Instance;
                SavedDataHandler world = null;
                PlayerMainController player = null;
                int session = 0;
                var sample = new LiveRepairWorldSample
                {
                    SceneValid = scene.IsValid(),
                    IntroLoading = SceneLoader.IsIntroLoading,
                    GenericLoading = loader && SceneLoader.IsLoadingScene,
                    NetworkReady = manager && manager.IsListening && !manager.ShutdownInProgress
                };
                sample.Intro = sample.SceneValid && scene.name == GameConfig.introSceneName;
                if (sample.NetworkReady)
                {
                    sample.Server = manager.IsServer;
                    sample.Host = manager.IsHost;
                    sample.ConnectedGuest = CollisionPolicy.RemoteInventoryGuest(manager.IsListening, manager.IsClient,
                        manager.IsConnectedClient, manager.IsServer, manager.ShutdownInProgress);
                }
                if (sample.SceneValid && !sample.Intro && !sample.IntroLoading &&
                    (sample.ConnectedGuest || sample.Server))
                {
                    player = Managers.GetManager<PlayersManager>()?.GetActivePlayerController();
                    sample.PlayerReady = player;
                    if (sample.Server)
                    {
                        world = Managers.GetManager<SavedDataHandler>();
                        sample.WorldReady = world;
                        if (sample.WorldReady)
                        {
                            sample.Online = world.onlineGame;
                            session = world.sessionId;
                        }
                    }
                }
                identity = new LiveRepairWorldIdentity(manager, world, session, player);
                sample.SameEstablishedWorld = sample.WorldReady && sample.PlayerReady && worldIdentity.SameLivePlayer(identity);
                activity.Observed = sample.SceneValid;
                activity.LoadingKnown = sample.SceneValid && (sample.IntroLoading || loader);
                activity.Loading = sample.IntroLoading || sample.GenericLoading;
                activity.Player = player;
                return LiveRepairWorldPolicy.Observe(sample, role);
            }
            catch (Exception error)
            {
                if (!roleReadFailed)
                {
                    roleReadFailed = true;
                    ResearchMode.Failure("repair-role", error);
                }
                return new LiveRepairWorldDecision("unassigned");
            }
        }

        private static T BindGetter<T>(Type type, string name) where T : class
        {
            try
            {
                var getter = type.GetProperty(name, BindingFlags.Public | BindingFlags.Instance)?.GetGetMethod();
                return getter == null ? null : Delegate.CreateDelegate(typeof(T), getter, false) as T;
            }
            catch (Exception) { return null; }
        }

        private static Func<Vector3, Vector3, float> BindDistance()
        {
            try
            {
                var method = typeof(Vector3).GetMethod("Distance", BindingFlags.Public | BindingFlags.Static,
                    null, new[] { typeof(Vector3), typeof(Vector3) }, null);
                return method == null ? null : Delegate.CreateDelegate(typeof(Func<Vector3, Vector3, float>),
                    method, false) as Func<Vector3, Vector3, float>;
            }
            catch (Exception) { return null; }
        }

        private void ObserveActivity(LiveRepairWorldIdentity identity, string observedRole, ActivityWorld world,
            LiveRepairBuild[] observedKit, float now)
        {
            if (!GameplayActivity.Active || !world.Observed)
            {
                if (activityStarted) EndActivity();
                return;
            }
            long consentVersion = GameplayActivity.ConsentVersion;
            bool scopeChanged = !activityStarted || activityConsent != consentVersion ||
                !activityIdentity.SameLivePlayer(identity) || activityRole != observedRole ||
                !ReferenceEquals(activityKit, observedKit);
            if (scopeChanged)
            {
                activityStarted = true;
                activityConsent = consentVersion;
                activityIdentity = identity;
                activityRole = observedRole;
                activityKit = observedKit;
                ResetMovement();
            }

            bool moved = false;
            if (!ResearchMode.Observing || !world.Player || !world.LoadingKnown || world.Loading)
                ResetMovement();
            else if (now >= movementDue)
            {
                movementDue = now + 0.2f;
                moved = ObserveDisplacement(world.Player);
            }
            GameplayActivity.World(scopeChanged, world.LoadingKnown, world.Loading, movementKnown, moved);
        }

        private bool ObserveDisplacement(PlayerMainController player)
        {
            if (movementReadFailed || ActivityTransform == null || ActivityPosition == null || ActivityDistance == null)
            {
                if (!movementUnavailableReported)
                {
                    movementUnavailableReported = true;
                    ResearchMode.Record("gameplay-context", "movement-unavailable");
                }
                return false;
            }
            try
            {
                var transform = ActivityTransform(player);
                if (!transform)
                {
                    movementKnown = false;
                    lastActivityPosition = default;
                    return false;
                }
                // This is the local controller's displacement. It is never
                // written to the recorder or sent, even in Research Mode.
                Vector3 next = ActivityPosition(transform);
                float distance = ActivityDistance(movementKnown ? lastActivityPosition : next, next);
                bool moved = movementKnown && distance >= 0.08f && distance <= 12f;
                movementKnown = !float.IsNaN(distance) && !float.IsInfinity(distance);
                lastActivityPosition = movementKnown ? next : default;
                return moved;
            }
            catch (Exception error)
            {
                movementReadFailed = true;
                movementKnown = false;
                lastActivityPosition = default;
                ResearchMode.Failure("gameplay-movement", error);
                return false;
            }
        }

        private void ResetMovement()
        {
            movementKnown = false;
            movementDue = 0;
            lastActivityPosition = default;
        }

        private void EndActivity()
        {
            GameplayActivity.EndWorld();
            activityStarted = false;
            activityIdentity = default;
            activityRole = null;
            activityKit = null;
            ResetMovement();
        }

        private bool CanApplyNow(bool local = false)
        {
            if (!(local ? allowLocalToggle : authorizationReady) || kit == null) return false;
            var current = ObserveWorld(out var identity, out _);
            return (local ? current.AllowLocalToggle : current.Authorize) && current.Role == role &&
                worldIdentity.SameLivePlayer(identity);
        }

        private void ChangeScope(LiveRepairBuild[] nextKit, string nextRole, bool worldChanged)
        {
            bool hadVerification = kit != null;
            generation++;
            signals.SetGeneration(generation);
            if (!ReferenceEquals(nextKit, kit))
            {
                kit = nextKit;
                publishedKit = nextKit == null ? Array.Empty<RepairChannel.Build>() :
                    Array.ConvertAll(nextKit, row => new RepairChannel.Build
                    {
                        guid = row.guid,
                        version = row.version,
                        sha256 = row.sha256
                    });
            }
            role = nextRole;
            foreach (var state in rules)
            {
                if (worldChanged)
                {
                    state.Paused = false;
                    localNote = null;
                }
                var counts = guards.RepairMetrics(state.Rule.Kind);
                state.BaseChecks = counts.Checks;
                state.BaseInterventions = counts.Interventions;
                state.BaseFaults = counts.Faults;
                state.Errors = 0;
                state.Incident = state.Recurred = false;
                state.ScopeReason = catalog.BlockReason(state.Rule, gameModule, role, kit);
                state.Recheck = true;
                state.NextCheck = 0;
            }
            // The desktop predicts conflicts from catalog and kit alone. A
            // local preference cannot turn an ambiguous mapping into a match.
            for (int i = 0; i < rules.Length; i++)
            {
                var a = rules[i];
                if (a.ScopeReason != null && a.ScopeReason != "conflict") continue;
                for (int j = i + 1; j < rules.Length; j++)
                {
                    var b = rules[j];
                    if ((b.ScopeReason == null || b.ScopeReason == "conflict") &&
                        LiveRepairCatalog.Conflicts(a.Rule, b.Rule))
                        a.ScopeReason = b.ScopeReason = "conflict";
                }
            }
            foreach (var state in rules)
            {
                if (state.ScopeReason != null) continue;
                if (state.Active) Show(state, "armed", "active");
                else if (!state.Paused && guards.RepairPreference(state.Rule.Kind) &&
                    guards.RepairMetrics(state.Rule.Kind).Faults == 0)
                    Show(state, "eligible", "matched");
            }
            ResearchMode.Record("repair", "scope", a: generation, b: publishedKit.Length,
                c: hadVerification && kit == null ? 1 : 0, tag: role);
            dirty = true;
        }

        private void DrainSignals(SessionInventory inventory, float now)
        {
            bool incident = false;
            for (int i = 0; i < PerFrameSignals && signals.TryRead(out var observation); i++)
            {
                int index = (int)observation.Fingerprint;
                incidents[index] = Math.Min(CountLimit, incidents[index] + 1);
                if (observation.Generation != generation)
                {
                    Discard();
                    continue;
                }
                if (observation.Fingerprint == LiveRepairFingerprint.Unknown) continue;
                string fingerprint = LiveRepairSignals.Fingerprints[index];
                foreach (var state in rules)
                {
                    if (Array.IndexOf(state.Rule.fingerprints, fingerprint) < 0) continue;
                    state.Errors = Math.Min(CountLimit, state.Errors + 1);
                    var metrics = guards.RepairMetrics(state.Rule.Kind);
                    state.Recurred |= metrics.Interventions > state.BaseInterventions;
                    state.Incident = true;
                    // Inspect immediately on the first recognized occurrence.
                    // A persistent failure reuses the same bounded health check.
                    state.Recheck |= state.Errors == 1;
                    incident = true;
                }
            }
            if (incident && now >= nextIncidentScan)
            {
                nextIncidentScan = now + 12f;
                inventory?.Refresh();
            }
        }

        private void ResolveEligibility()
        {
            foreach (var state in rules)
            {
                var kind = state.Rule.Kind;
                state.DesiredReason = state.ScopeReason;
                if (state.CleanupPending)
                {
                    state.DesiredReason = "hook-failed";
                    continue;
                }
                if (state.DesiredReason == null)
                {
                    if (!guards.RepairPreference(kind)) state.DesiredReason = "preference-off";
                    else if (state.Paused) state.DesiredReason = "operator-disabled";
                    else if (guards.RepairMetrics(kind).Faults != 0) state.DesiredReason = "hook-failed";
                }
            }
        }

        private void WithdrawIneligible(float now)
        {
            foreach (var state in rules)
            {
                string reason = state.DesiredReason;
                if (reason == null) continue;
                if (state.Active || (state.CleanupPending && now >= state.NextCheck))
                {
                    string failure = guards.ReconcileRepair(state.Rule.Kind, false);
                    state.CleanupPending = failure != null;
                    reason = failure ?? reason;
                    state.NextCheck = now + 2f;
                }
                bool withdrawn = state.Active || state.State == "withdrawn" ||
                    reason == "operator-disabled" || reason == "preference-off";
                state.Active = false;
                state.Recheck = true;
                Show(state, reason == "hook-failed" ? "failed" : withdrawn ? "withdrawn" : "blocked", reason);
            }
        }

        private void ReconcileOne(float now)
        {
            for (int i = 0; i < rules.Length; i++)
            {
                var incident = rules[i];
                if (incident.DesiredReason == null && incident.Incident && incident.Recheck)
                {
                    Reconcile(incident, now);
                    nextRule = (i + 1) % rules.Length;
                    return;
                }
            }
            for (int i = 0; i < rules.Length; i++)
            {
                int index = (nextRule + i) % rules.Length;
                var rule = rules[index];
                if (rule.DesiredReason != null || (!rule.Recheck && now < rule.NextCheck)) continue;
                Reconcile(rule, now);
                nextRule = (index + 1) % rules.Length;
                return;
            }
        }

        private void Reconcile(RuleState state, float now)
        {
            state.NextCheck = now + 2f;
            state.Recheck = false;
            string reason = guards.ReconcileRepair(state.Rule.Kind, true);
            state.Active = reason == null;
            state.CleanupPending = reason == "hook-failed";
            if (reason == null)
            {
                var metrics = guards.RepairMetrics(state.Rule.Kind);
                bool intervened = metrics.Interventions > state.BaseInterventions;
                Show(state, intervened ? "intervened" : "armed",
                    state.Recurred ? "recurred" : intervened ? "handled" : "active");
            }
            else
                Show(state, reason == "condition-inactive" ? "blocked" : "failed", reason);
            if (state.Incident)
            {
                ResearchMode.Record("repair", "incident-checked", a: state.Errors, b: state.Active ? 1 : 0,
                    c: state.Recurred ? 1 : 0, tag: state.Rule.id);
                state.Incident = false;
            }
        }

        private void Show(RuleState state, string value, string reason)
        {
            if (state.State == value && state.Reason == reason) return;
            state.State = value;
            state.Reason = reason;
            dirty = true;
            ResearchMode.Record("repair", "decision", a: generation, b: state.Rule.revision, tag: state.Rule.id + "/" + reason);
            log.LogInfo($"Live repair {state.Rule.id}. state={value} reason={reason} generation={generation}");
        }

        private string ApplyCommand(RepairChannel.Command request, ApprovalProof proof)
        {
            float now = Time.unscaledTime;
            if (request == null || !CurrentProof(proof, now) || !CanApplyNow() ||
                (request.origin != "local" && request.origin != "remote") ||
                (request.origin == "remote" && role != "host") ||
                (request.operation != "withdraw" && request.operation != "activate"))
                return "blocked";
            if (RepairChannel.IsRecipe(request))
            {
                long utc = DateTimeOffset.UtcNow.ToUnixTimeSeconds();
                return channel.CommitRecipe(request, utc, recipe => HudPowerDisplay.ApplyRecipe(recipe, utc))
                    ? "applied" : "blocked";
            }
            if (RepairChannel.IsModule(request))
            {
                string status = channel.BeginModuleCommit(request, kit, DateTimeOffset.UtcNow.ToUnixTimeSeconds(), prepared =>
                {
                    if (!CurrentProof(proof, Time.unscaledTime) || !CanApplyNow())
                        return default;
                    var result = moduleRuntime.Apply(prepared, kit, DateTimeOffset.UtcNow.ToUnixTimeSeconds());
                    if (result.State != "applied") localNote = ModuleProblem(result.Reason);
                    return result;
                });
                if (request.operation == "activate" && !string.IsNullOrEmpty(moduleRuntime.LoadProblem))
                    localNote = ModuleProblem(moduleRuntime.LoadProblem);
                return status;
            }
            var row = Array.Find(rules, state => state.Rule.id == request.repairId);
            if (row == null || request.revision != row.Rule.revision)
                return "blocked";
            if (request.operation == "activate" && (row.State != "withdrawn" || row.Reason != "operator-disabled"))
                return "blocked";
            if (request.operation == "withdraw" && !row.Active)
                return "blocked";
            return ApplyOperator(request.repairId, request.operation == "withdraw", now) ? "applied" : "blocked";
        }

        private bool ApplyOperator(string id, bool withdraw, float now)
        {
            var state = Array.Find(rules, row => row.Rule.id == id);
            if (state == null || state.ScopeReason != null || (!withdraw && !guards.RepairPreference(state.Rule.Kind)))
                return false;
            if (withdraw && state.Active && !guards.CanWithdrawRepair(state.Rule.Kind))
                return false;
            bool previouslyPaused = state.Paused;
            state.Paused = withdraw;
            state.Recheck = true;
            ResolveEligibility();
            WithdrawIneligible(now);
            if (!withdraw && state.DesiredReason == null)
                Reconcile(state, now);
            if (withdraw ? state.State == "withdrawn" : state.Active)
                return true;
            state.Paused = previouslyPaused;
            return false;
        }

        private void Discard()
        {
            stale = Math.Min(CountLimit, stale + 1);
            dirty = true;
        }

        private void Publish(float now)
        {
            dirty = false;
            nextSnapshot = now + 0.5f;
            long dropped = Math.Min(CountLimit, signals.Dropped + stale);
            bool changed = receipt == null || receipt.generation != generation || receipt.dropped != dropped;
            var decisions = new RepairChannel.Decision[rules.Length];
            for (int i = 0; i < rules.Length; i++)
            {
                var state = rules[i];
                var counts = guards.RepairMetrics(state.Rule.Kind);
                long checks = Math.Min(CountLimit, counts.Checks - state.BaseChecks);
                long interventions = Math.Min(CountLimit, counts.Interventions - state.BaseInterventions);
                long errors = Math.Min(CountLimit, state.Errors + counts.Faults - state.BaseFaults);
                if (state.Active && interventions > 0)
                    Show(state, "intervened", state.Recurred ? "recurred" : "handled");
                decisions[i] = new RepairChannel.Decision
                {
                    id = state.Rule.id,
                    revision = state.Rule.revision,
                    state = state.State,
                    reason = state.Reason,
                    checks = checks,
                    interventions = interventions,
                    errors = errors
                };
                var previous = receipt?.decisions[i];
                changed |= previous == null || previous.checks != checks || previous.interventions != interventions ||
                    previous.errors != errors || previous.state != state.State || previous.reason != state.Reason;
            }
            int observed = Array.FindAll(incidents, count => count != 0).Length;
            var records = new RepairChannel.Incident[observed];
            for (int i = 0, at = 0; i < incidents.Length; i++)
            {
                if (incidents[i] == 0) continue;
                records[at] = new RepairChannel.Incident { fingerprint = LiveRepairSignals.Fingerprints[i], count = incidents[i] };
                if (receipt == null || receipt.incidents.Length != observed || receipt.incidents[at].count != records[at].count)
                    changed = true;
                at++;
            }
            if (!changed) return;
            receipt = new RepairChannel.Receipt
            {
                generation = generation,
                gameModule = gameModule,
                catalogSha256 = catalog.Digest,
                role = role,
                verified = kit != null,
                kit = publishedKit,
                decisions = decisions,
                incidents = records,
                dropped = dropped
            };
            if (dropped != lastAuditDropped)
            {
                lastAuditDropped = dropped;
                ResearchMode.Record("repair", "signal-dropped", a: dropped, b: stale, c: signals.Dropped);
            }
        }

        internal string Status
        {
            get
            {
                if (catalogFailed) return "Live repairs unavailable. Check the bundled catalog.";
                if (receipt == null) return "Live repairs are reading the catalog and loaded mod inventory.";
                string ready = receipt.verified ? $"Verified {receipt.kit.Length} loaded mods" : "Waiting for verified mod files";
                return $"Live repairs · {ready} · {receipt.role} · catalog {catalog.revision}";
            }
        }

        internal int RuleCount => rules.Length;
        internal RepairChannel.Command Pending => channel.Pending;
        internal string LocalNote => localNote;
        internal bool CheckingApproval => approval != null || channel.ModuleLoading;
        internal int ActiveRecipeRevision => channel.CurrentRecipeRevision;

        internal void UndoRecipe(int revision)
        {
            if (revision > 0 && ActiveRecipeRevision == revision)
                recipeUndoRevision = revision;
        }

        internal RepairChannel.ModuleRevision[] ActiveModules => channel.ActiveModuleRevisions();
        internal bool ModuleCleanupUnverified => channel.ModuleCleanupUnverified;
        internal void UndoModule(RepairChannel.ModuleRevision module)
        {
            if (module != null) moduleUndo = module;
        }

        private static string ModuleProblem(string reason)
        {
            switch (reason)
            {
                case "active-limit": return "Eight repair modules are active. Undo one before applying another.";
                case "target-busy": return "A repair module is already active for this mod. Undo it before applying another.";
                case "target-unverified": return "The loaded mod could not be verified for this module.";
                case "stale-or-conflicting": return "This revision conflicts with a repair already reviewed in this game.";
                case "repair-limit": return "The limit for reviewed repair modules was reached. Restart Planet Crafter.";
                case "cleanup-unverified": return "Repair module cleanup could not be verified. Restart Planet Crafter.";
                default: return "The repair module could not be applied and verified.";
            }
        }

        internal string Describe(int index)
        {
            var row = receipt?.decisions[index];
            string title = rules[index].Rule.title;
            return row == null ? title : $"{title}   {row.state} ({Label(row.reason)})\n" +
                $"Checks {row.checks} · interventions {row.interventions} · errors {row.errors}";
        }

        internal string Title(string id) => Array.Find(rules, row => row.Rule.id == id)?.Rule.title ?? id;
        internal bool Paused(int index) => rules[index].Paused;
        internal bool CanToggle(int index) => allowLocalToggle && rules[index].ScopeReason == null &&
            guards.RepairPreference(rules[index].Rule.Kind);

        internal void Toggle(int index)
        {
            if (CanToggle(index))
                localAction = new LocalAction(generation, authorizationEpoch, rules[index].Rule.id, !rules[index].Paused);
        }

        internal void Confirm(RepairChannel.Command command, bool approve)
        {
            if (command == null || !authorizationReady) return;
            confirmation = command;
            confirmApproval = approve;
        }

        private static string Label(string reason)
        {
            switch (reason)
            {
                case "active": return "hook installed";
                case "matched": return "verified build matched";
                case "handled": return "hook intervened";
                case "recurred": return "error seen again";
                case "verification-lost": return "verification required";
                case "game-mismatch": return "game build differs";
                case "missing-mod": return "required mod missing";
                case "build-mismatch": return "mod build differs";
                case "role-mismatch": return "session role differs";
                case "preference-off": return "turned off in settings";
                case "operator-disabled": return "paused for this world";
                case "condition-inactive": return "no current key collision";
                case "hook-failed": return "hook failed";
                case "probe-failed": return "hook could not be verified";
                default: return reason;
            }
        }

        public void Dispose()
        {
            Interlocked.CompareExchange(ref observationTarget, null, this);
            EndActivity();
            BepLogger.Listeners.Remove(this);
            channel.Dispose();
            moduleRuntime.WithdrawAll();
        }
    }
}
