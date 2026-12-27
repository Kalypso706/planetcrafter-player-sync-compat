using System;
using System.Collections;
using System.Collections.Generic;
using System.IO;
using System.Reflection;
using System.Reflection.Emit;
using BepInEx;
using BepInEx.Bootstrap;
using HarmonyLib;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine;
using UnityEngine.SceneManagement;
using UnityEngine.UI;
using Object = UnityEngine.Object;

namespace PlanetCrafterPlayerSyncLab
{
    // Compiled explicitly by tests/storage-lab/build.sh. No release build uses it.
    [BepInPlugin("local.planetcrafter.playersync.lab.storage", "Player Sync storage lab", "1.0.0")]
    [BepInDependency(BridgeId)]
    [BepInDependency(StorageId)]
    public sealed class StorageProbe : BaseUnityPlugin
    {
        private const string BridgeId = "local.planetcrafter.playersync";
        private const string StorageId = "aedenthorn.StorageCustomization";
        private const string PrivateSave = "ps-storage-lab";
        private const string PrivateSaveKey = "Creative-1";
        private const string VendorPatch = "StorageCustomization.BepInExPlugin+InventoryDisplayer_TrueRefreshContent_Patch";
        private const string IteratorName = VendorPatch + "+<WaitAndFixDisplay>d__1";
        private const string CollisionsOwner = BridgeId + ".collisions";
        private const string DisplayOwner = BridgeId + ".storage-display";
        private const string LayoutOwner = BridgeId + ".inventory-empty-grid";
        private const string LayoutIteratorName = "SpaceCraft.InventoryDisplayer+<UpdateUiAfterAFrame>d__33";
        private const BindingFlags Declared = BindingFlags.DeclaredOnly | BindingFlags.Public | BindingFlags.NonPublic;
        private const BindingFlags Instance = Declared | BindingFlags.Instance;
        private const BindingFlags Static = Declared | BindingFlags.Static;
        private static readonly Guid VendorModule = new Guid("35e5be28-4763-416d-b599-b3a813c09615");
        private static readonly Guid GameModule = new Guid("40300496-8ff8-4d16-bb4a-13de1143f7b8");
        private static readonly FieldInfo RowState = typeof(SaveFileDisplayer).GetField("_jsonableGameState", Instance);
        private static readonly FieldInfo RowKey = typeof(SaveFileDisplayer).GetField("_saveFileName", Instance);
        private static readonly FieldInfo RowSelector = typeof(SaveFileDisplayer).GetField("_saveFilesSelector", Instance);
        private static readonly FieldInfo RowCorrupted = typeof(SaveFileDisplayer).GetField("_isCorrupted", Instance);
        private static readonly FieldInfo ActiveBackend = typeof(NetworkBackendProvider).GetField("_activeBackend", Static);
        private static readonly FieldInfo OfflineBackend = typeof(NetworkBackendProvider).GetField("_offlineBackend", Static);
        private static readonly FieldInfo SteamPresence = typeof(SteamRichPresence).GetField("_instance", Static);
        private static readonly FieldInfo SteamConnection = typeof(SteamRichPresence).GetField("_currentConnectionString", Instance);
        private static readonly MethodInfo NativeOffline = typeof(SaveFileDisplayer).GetMethod(nameof(SaveFileDisplayer.OnPlayOfflineSelected), Instance);
        private static readonly MethodInfo NativeSelect = typeof(SaveFilesSelector).GetMethod(nameof(SaveFilesSelector.SelectedSaveFile), Instance);

        private enum Stage { Waiting, Grid, Display, Detached, ZeroScale, Valid, Layout, Cleanup, Done }
        private enum Result
        {
            Passed, Launch, Binary, Timeout, Scope, Hooks, Fixture, Yield, Destroy, Baseline, Stop, PassThrough, Geometry,
            LayoutFixture, LayoutYield, LayoutBaseline, LayoutEmpty, LayoutPosition, LayoutMissing, LayoutTerminal,
            Cleanup, Unexpected
        }
        private enum LayoutCase { Empty, Removed, Appeared, Refresh, NoGrid, NoIcons }
        private enum SelectorGate { Intro, Preferences, Session, Invite, Repair, Picker, SaveRow, Changed, Ready, Selected, Loading, OfflineWorld }
        private Stage stage;
        private bool enabledByArgument, guarded, loadRequested, offlineSelected;
        private float deadline, pollAt, readySince, offeredSince;
        private SaveFileDisplayer offeredRow, requestedRow;
        private SelectorGate selectorGate;
        private int yields, referenceFaults, guardedStops, terminalStops, validPasses, fixtureChecks, completedCleanups;
        private int cleanupDeadline, worldSeen, authoritySeen, patchesVerified;
        private BaseUnityPlugin bridge, storage;
        private object guards, runtime, kind, layoutKind, storageGuard;
        private World world;
        private long generation;
        private object kit;
        private MethodInfo factory, moveNext, dispose, prefix, metrics, gridTranspiler;
        private FieldInfo iteratorState, iteratorDisplay, iteratorGrid, inventory;
        private Type iteratorType;
        private Fixture fixture;
        private readonly List<GameObject> cleanup = new List<GameObject>(27);
        private int detachedFaults, detachedStops, zeroScaleProofs, zeroScalePreflights, zeroScaleStops, geometryRestored;
        private LayoutCase layoutCase;
        private LayoutFixture layout;
        private MethodInfo layoutFactory, layoutNext, layoutDispose, layoutTranspiler, childCount;
        private FieldInfo layoutState, layoutOwner;
        private Type layoutIteratorType;
        private int layoutYields, layoutChecked, layoutReferenceFaults, layoutStops, layoutMoves, layoutMissing, layoutTerminal;
        private Result result;

        private sealed class World
        {
            internal NetworkManager Manager;
            internal SavedDataHandler Saved;
            internal PlayerMainController Player;
            internal UnityTransportNetworkBackend Backend;
            internal string Key;

            internal bool Matches(World other) => ReferenceEquals(Manager, other.Manager) &&
                ReferenceEquals(Saved, other.Saved) && ReferenceEquals(Player, other.Player) &&
                ReferenceEquals(Backend, other.Backend) && string.Equals(Key, other.Key, StringComparison.Ordinal);
        }

        private sealed class Fixture
        {
            internal GameObject DisplayRoot, GridRoot, GridObject;
            internal RectTransform Rect;
            internal GridLayoutGroup Grid;
            internal InventoryDisplayer Display;
            internal IEnumerator Iterator;
            internal int DestroyFrame;
        }

        private sealed class LayoutFixture
        {
            internal GameObject Root, Icon, Tile;
            internal InventoryDisplayer Display;
            internal GridLayoutGroup Grid;
            internal IEnumerator Iterator;
            internal int YieldFrame;
            internal Vector3 PreviousPosition;
        }

        private void Awake()
        {
            try
            {
                var args = Environment.GetCommandLineArgs();
                int index = Array.IndexOf(args, "-psStorageProbe");
                if (index < 0) { stage = Stage.Done; return; }
                enabledByArgument = true;
                if (index + 1 >= args.Length || Array.LastIndexOf(args, "-psStorageProbe") != index ||
                    (args[index + 1] != "reference" && args[index + 1] != "guarded"))
                {
                    Finish(Result.Launch);
                    return;
                }
                guarded = args[index + 1] == "guarded";
                if (!IsLabRoot())
                {
                    Finish(Result.Launch);
                    return;
                }
                if (!ResolveTargets())
                {
                    Finish(Result.Binary);
                    return;
                }
                deadline = Time.realtimeSinceStartup + 900f;
            }
            catch (Exception) { Finish(Result.Unexpected); }
        }

        private bool IsLabRoot()
        {
            var directory = new DirectoryInfo(Path.GetFullPath(Paths.BepInExRootPath));
            string home = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
            if (string.IsNullOrEmpty(home) || directory.Name != "BepInEx" || directory.Parent?.Parent == null ||
                !string.Equals(directory.Parent.Parent.FullName, Path.GetFullPath(home), StringComparison.OrdinalIgnoreCase))
                return false;
            string expected = guarded ? "pslab26k" : "pslab26kref";
            string name = directory.Parent.Name;
            if (!name.StartsWith(expected, StringComparison.Ordinal) || name.Length > expected.Length + 4)
                return false;
            for (int i = expected.Length; i < name.Length; i++)
                if (name[i] < '0' || name[i] > '9') return false;
            return true;
        }

        private bool ResolveTargets()
        {
            if (!Chainloader.PluginInfos.TryGetValue(BridgeId, out var bridgeInfo) ||
                !Chainloader.PluginInfos.TryGetValue(StorageId, out var vendor) ||
                !bridgeInfo.Instance || !vendor.Instance || vendor.Metadata.Version.ToString() != "0.7.2")
                return false;
            bridge = bridgeInfo.Instance;
            storage = vendor.Instance;
            var vendorAssembly = storage.GetType().Assembly;
            if (vendorAssembly.ManifestModule.ModuleVersionId != VendorModule ||
                typeof(InventoryDisplayer).Assembly.ManifestModule.ModuleVersionId != GameModule ||
                RowState?.FieldType != typeof(JsonableGameState) || RowKey?.FieldType != typeof(string) ||
                RowSelector?.FieldType != typeof(SaveFilesSelector) || RowCorrupted?.FieldType != typeof(bool) ||
                SteamPresence?.FieldType != typeof(SteamRichPresence) || SteamConnection?.FieldType != typeof(string) ||
                ActiveBackend == null || OfflineBackend == null ||
                NativeOffline?.ReturnType != typeof(void) || NativeSelect?.ReturnType != typeof(void))
                return false;
            var patch = vendorAssembly.GetType(VendorPatch, false);
            iteratorType = vendorAssembly.GetType(IteratorName, false);
            factory = patch?.GetMethod("WaitAndFixDisplay", Static, null,
                new[] { typeof(InventoryDisplayer), typeof(GridLayoutGroup) }, null);
            moveNext = iteratorType?.GetMethod("MoveNext", Instance, null, Type.EmptyTypes, null);
            iteratorState = iteratorType?.GetField("<>1__state", Instance);
            iteratorDisplay = iteratorType?.GetField("displayer", Instance);
            iteratorGrid = iteratorType?.GetField("grid", Instance);
            inventory = typeof(InventoryDisplayer).GetField("_inventory", Instance);
            if (factory?.ReturnType != typeof(IEnumerator) || moveNext?.ReturnType != typeof(bool) ||
                moveNext.GetMethodBody()?.GetILAsByteArray().Length != 1987 || iteratorState?.FieldType != typeof(int) ||
                iteratorDisplay?.FieldType != typeof(InventoryDisplayer) || iteratorGrid?.FieldType != typeof(GridLayoutGroup) ||
                inventory?.FieldType != typeof(Inventory) || !typeof(IDisposable).IsAssignableFrom(iteratorType))
                return false;
            dispose = iteratorType.GetInterfaceMap(typeof(IDisposable)).TargetMethods[0];
            if (dispose.DeclaringType != iteratorType || dispose.GetMethodBody()?.GetILAsByteArray().Length != 107)
                return false;

            guards = Value(bridge, "guards");
            storageGuard = Value(guards, "storageDisplayGuard");
            runtime = Value(bridge, "liveRepairs");
            var bridgeAssembly = bridge.GetType().Assembly;
            var guardType = bridgeAssembly.GetType("PlanetCrafterPlayerSync.StorageDisplayGuard", true);
            var kindType = bridgeAssembly.GetType("PlanetCrafterPlayerSync.LiveRepairKind", true);
            kind = Enum.Parse(kindType, "StorageDisplay");
            prefix = guardType.GetMethod("MoveNextPrefix", Static, null,
                new[] { typeof(MethodBase), typeof(object), typeof(bool).MakeByRefType() }, null);
            gridTranspiler = (MethodInfo)Value(guards, "gridTranspiler");
            metrics = guards.GetType().GetMethod("RepairMetrics", Instance, null, new[] { kindType }, null);
            return runtime != null && storageGuard != null && prefix?.ReturnType == typeof(bool) && gridTranspiler != null &&
                metrics?.ReturnType == typeof(ValueTuple<long, long, long>) &&
                ResolveLayoutTargets(bridgeAssembly, kindType) && SafePreferences();
        }

        private bool ResolveLayoutTargets(Assembly bridgeAssembly, Type kindType)
        {
            layoutKind = Enum.Parse(kindType, "EmptyGrid");
            var display = typeof(InventoryDisplayer);
            layoutFactory = display.GetMethod("UpdateUiAfterAFrame", Instance, null, Type.EmptyTypes, null);
            layoutIteratorType = display.Assembly.GetType(LayoutIteratorName, false);
            layoutNext = layoutIteratorType?.GetMethod("MoveNext", Instance, null, Type.EmptyTypes, null);
            layoutState = layoutIteratorType?.GetField("<>1__state", Instance);
            layoutOwner = layoutIteratorType?.GetField("<>4__this", Instance);
            childCount = typeof(Transform).GetProperty("childCount", Instance)?.GetMethod;
            var layoutGuard = bridgeAssembly.GetType("PlanetCrafterPlayerSync.EmptyInventoryGridGuard", false);
            layoutTranspiler = layoutGuard?.GetMethod("EmptyGridTranspiler", Static, null,
                new[] { typeof(IEnumerable<CodeInstruction>), typeof(ILGenerator), typeof(MethodBase) }, null);
            if (layoutFactory?.ReturnType != typeof(IEnumerator) || layoutNext?.ReturnType != typeof(bool) ||
                layoutNext.GetMethodBody()?.GetILAsByteArray().Length != 130 ||
                layoutState?.FieldType != typeof(int) || layoutOwner?.FieldType != display ||
                !typeof(IDisposable).IsAssignableFrom(layoutIteratorType) || childCount?.ReturnType != typeof(int) ||
                layoutTranspiler?.ReturnType != typeof(IEnumerable<CodeInstruction>))
                return false;
            layoutDispose = layoutIteratorType.GetInterfaceMap(typeof(IDisposable)).TargetMethods[0];
            var disposeBody = layoutDispose.GetMethodBody()?.GetILAsByteArray();
            return layoutDispose.DeclaringType == layoutIteratorType && disposeBody?.Length == 1 && disposeBody[0] == 0x2a;
        }

        private static object Value(object target, string name)
        {
            var field = target.GetType().GetField(name, Instance) ?? throw new MissingFieldException();
            return field.GetValue(target);
        }

        private bool SafePreferences() =>
            Preference("Reporting", "EnableErrorPopup", false) && Preference("Reporting", "AutoReportErrors", false) &&
            Preference("Reporting", "ShareModDiagnostics", false) && Preference("Steam Friends", "Enabled", false) &&
            Preference("Multiplayer", "SyncSteamInvitations", false) &&
            Preference("Collision guards", "GuardStorageDisplayLifetime", guarded) &&
            Preference("Collision guards", "GuardEmptyInventoryGrid", guarded);

        private bool Preference(string section, string key, bool expected) =>
            bridge.Config.TryGetEntry<bool>(section, key, out var entry) && entry.Value == expected;

        private World ReadWorld()
        {
            if (!offlineSelected) return null;
            SceneLoader loader = SceneLoader.Instance;
            var net = NetworkManager.Singleton;
            if (!loader || SceneLoader.IsIntroLoading || SceneLoader.IsLoadingScene || !net ||
                !net.IsListening || !net.IsHost || !net.IsServer || net.ShutdownInProgress ||
                net.LocalClientId != NetworkManager.ServerClientId || net.PendingClients.Count != 0 ||
                net.ConnectedClientsIds.Count != 1 || net.ConnectedClientsIds[0] != net.LocalClientId)
                return null;
            var saved = Managers.GetManager<SavedDataHandler>();
            if (saved == null || saved.onlineGame || saved.sessionId != 0 || !string.IsNullOrEmpty(saved.hostId))
                return null;
            string displayName = Managers.GetManager<GameSettingsHandler>()?.GetCurrentGameSettings()?.saveDisplayName;
            string key = saved.GetCurrentSaveFileName();
            if (!string.Equals(displayName, PrivateSave, StringComparison.Ordinal) ||
                !string.Equals(key, PrivateSaveKey, StringComparison.Ordinal))
                return null;
            var active = ActiveBackend.GetValue(null) as UnityTransportNetworkBackend;
            var offline = OfflineBackend.GetValue(null);
            var player = Managers.GetManager<PlayersManager>()?.GetActivePlayerController();
            if (active == null || !active.StartedSuccessfully || !ReferenceEquals(active, offline) || !player)
                return null;
            return new World { Manager = net, Saved = saved, Player = player, Backend = active, Key = key };
        }

        private bool ReadAuthority(out long currentGeneration, out object currentKit)
        {
            currentGeneration = (long)Value(runtime, "generation");
            currentKit = Value(runtime, "kit");
            if (currentGeneration <= 0 || !(currentKit is Array builds) || builds.Length == 0 ||
                (string)Value(runtime, "role") != "solo" || !(bool)Value(runtime, "authorizationReady") ||
                Value(runtime, "approval") != null || Value(runtime, "confirmation") != null ||
                Value(runtime, "localAction") != null || Value(Value(runtime, "channel"), "pending") != null)
                return false;
            var rules = (Array)Value(runtime, "rules");
            return RuleMatches(rules, "storage-display") && RuleMatches(rules, "inventory-empty-grid");
        }

        private bool RuleMatches(Array rules, string id)
        {
            foreach (object state in rules)
            {
                object rule = Value(state, "Rule");
                if ((string)Value(rule, "id") != id) continue;
                string status = (string)Value(state, "State");
                return guarded ? (bool)Value(state, "Active") && (status == "armed" || status == "intervened") :
                    !(bool)Value(state, "Active") && status == "withdrawn" &&
                    (string)Value(state, "Reason") == "preference-off";
            }
            return false;
        }

        private bool PatchesMatch() => PatchesMatch(guarded) && LayoutPatchesMatch(guarded);

        private bool PatchesMatch(bool expectPrefix)
        {
            var patches = Harmony.GetPatchInfo(moveNext);
            if (patches == null || !Unmodified(factory) || !Unmodified(dispose) ||
                patches.Postfixes.Count != 0 || patches.Finalizers.Count != 0 ||
                patches.ILManipulators.Count != 0 || patches.Transpilers.Count != 1 ||
                patches.Transpilers[0].owner != CollisionsOwner || patches.Transpilers[0].PatchMethod != gridTranspiler ||
                !(bool)Value(guards, "gridVerified") || !(bool)Value(guards, "gridRewritten"))
                return false;
            bool matches = expectPrefix ? patches.Prefixes.Count == 1 && patches.Prefixes[0].owner == DisplayOwner &&
                patches.Prefixes[0].PatchMethod == prefix : patches.Prefixes.Count == 0;
            if (matches) patchesVerified++;
            return matches;
        }

        private bool LayoutPatchesMatch(bool expectTranspiler)
        {
            if (!Unmodified(layoutFactory) || !Unmodified(layoutDispose) || !Unmodified(childCount)) return false;
            var patches = Harmony.GetPatchInfo(layoutNext);
            if (patches == null) return !expectTranspiler;
            if (patches.Prefixes.Count != 0 || patches.Postfixes.Count != 0 ||
                patches.Finalizers.Count != 0 || patches.ILManipulators.Count != 0) return false;
            return expectTranspiler ? patches.Transpilers.Count == 1 &&
                patches.Transpilers[0].owner == LayoutOwner && patches.Transpilers[0].PatchMethod == layoutTranspiler :
                patches.Transpilers.Count == 0;
        }

        private static bool Unmodified(MethodBase method)
        {
            var patches = Harmony.GetPatchInfo(method);
            return patches == null || patches.Owners.Count == 0;
        }

        private (long Checks, long Interventions, long Faults) Metrics() => ReadMetrics(kind);

        private (long Checks, long Interventions, long Faults) ReadMetrics(object repairKind) =>
            ((long, long, long))metrics.Invoke(guards, new[] { repairKind });

        private void Update()
        {
            if (stage == Stage.Done) return;
            try
            {
                if (stage == Stage.Cleanup)
                {
                    if (AllClean())
                        Publish();
                    else if (Time.frameCount >= cleanupDeadline)
                    {
                        result = Result.Cleanup;
                        Publish();
                    }
                    return;
                }
                if (Time.realtimeSinceStartup >= deadline)
                {
                    Finish(Result.Timeout);
                    return;
                }
                if (stage == Stage.Waiting)
                {
                    if (loadRequested) LoadSelectedOffline();
                    else if (offlineSelected) WaitForWorld();
                    else PollSavePicker();
                    return;
                }
                var observed = ReadWorld();
                if (observed == null || !world.Matches(observed) || !SafePreferences() ||
                    !ReadAuthority(out var currentGeneration, out var currentKit) ||
                    currentGeneration != generation || !ReferenceEquals(currentKit, kit))
                {
                    Finish(Result.Scope);
                    return;
                }
                if (!PatchesMatch())
                {
                    Finish(Result.Hooks);
                    return;
                }
                if (stage == Stage.Layout) { RunLayoutCase(); return; }
                if (stage == Stage.Detached || stage == Stage.ZeroScale) { RunGeometryCase(); return; }
                if (stage == Stage.Valid) { ValidPassThrough(); return; }
                if (fixture == null) { BeginDestroyedCase(); return; }
                if (Time.frameCount > fixture.DestroyFrame) ResumeDestroyedCase();
            }
            catch (Exception) { Finish(Result.Unexpected); }
        }

        private void PollSavePicker()
        {
            float now = Time.realtimeSinceStartup;
            if (now < pollAt) return;
            pollAt = now + 0.25f;
            selectorGate = ReadSavePicker(out var row);
            if (!ReferenceEquals(row, offeredRow)) offeredSince = now;
            offeredRow = row;
        }

        // No scene, selection, configuration or network changes are made here.
        // This scan runs in the title only, at four times per second or on a click.
        private SelectorGate ReadSavePicker(out SaveFileDisplayer selected)
        {
            selected = null;
            var scene = SceneManager.GetActiveScene();
            if (!GamePlatform.IsSteam || !Application.isFocused || !scene.IsValid() ||
                scene.name != GameConfig.introSceneName || !SceneLoader.Instance ||
                SceneLoader.IsIntroLoading || SceneLoader.IsLoadingScene)
                return SelectorGate.Intro;
            if (!IsLabRoot() || !SafePreferences()) return SelectorGate.Preferences;

            var net = NetworkManager.Singleton;
            var save = Managers.GetManager<SavedDataHandler>();
            if ((net && (net.IsListening || net.ShutdownInProgress || net.PendingClients.Count != 0 ||
                net.ConnectedClientsIds.Count != 0)) || ActiveBackend.GetValue(null) != null ||
                save == null || !string.IsNullOrEmpty(save.GetCurrentSaveFileName()) ||
                !string.IsNullOrEmpty(save.hostId) || save.sessionId != 0)
                return SelectorGate.Session;

            var presence = SteamPresence.GetValue(null) as SteamRichPresence;
            var startup = Value(bridge, "steamPlay");
            if (!presence || !string.IsNullOrEmpty((string)SteamConnection.GetValue(presence)) ||
                presence.IsInvoking("JoinFriend") || Value(bridge, "steamInvite") != null || startup == null ||
                Value(startup, "incoming") != null || (float)Value(startup, "leaseUntil") != 0)
                return SelectorGate.Invite;

            var channel = Value(runtime, "channel");
            if ((long)Value(runtime, "generation") <= 0 || (string)Value(runtime, "role") != "menu" ||
                (bool)Value(runtime, "authorizationReady") || Value(runtime, "confirmation") != null ||
                Value(runtime, "approval") != null || Value(runtime, "localAction") != null ||
                Value(channel, "pending") != null || Value(channel, "choice") != null ||
                !Unmodified(NativeOffline) || !Unmodified(NativeSelect) || !PatchesMatch(expectPrefix: false) ||
                !LayoutPatchesMatch(expectTranspiler: false))
                return SelectorGate.Repair;

            var selectors = Object.FindObjectsByType<SaveFilesSelector>(FindObjectsInactive.Exclude, FindObjectsSortMode.None);
            if (selectors.Length != 1 || !selectors[0].isActiveAndEnabled) return SelectorGate.Picker;
            var picker = selectors[0];
            if (!picker.filesListContainer || !picker.filesListContainer.activeInHierarchy ||
                !picker.displayersContainer || !picker.displayersContainer.activeInHierarchy ||
                !picker.newGameContainer || picker.newGameContainer.activeInHierarchy)
                return SelectorGate.Picker;
            var join = picker.joinContainer ? picker.joinContainer.GetComponent<MultiplayerJoinCodeMenu>() : null;
            if (!join || !join.loadingIconDisplayer || join.loadingIconDisplayer.gameObject.activeInHierarchy)
                return SelectorGate.Invite;

            Transform rows = picker.displayersContainer.transform;
            if (rows.childCount > 128) return SelectorGate.SaveRow;
            SaveFileDisplayer match = null;
            for (int i = 0; i < rows.childCount; i++)
            {
                var row = rows.GetChild(i).GetComponent<SaveFileDisplayer>();
                if (!row || !row.isActiveAndEnabled) continue;
                var settings = RowState.GetValue(row) as JsonableGameState;
                bool nameMatches = settings && string.Equals(settings.saveDisplayName, PrivateSave, StringComparison.Ordinal);
                bool keyMatches = string.Equals((string)RowKey.GetValue(row), PrivateSaveKey, StringComparison.Ordinal);
                if (!nameMatches && !keyMatches) continue;
                if (match || !nameMatches || !keyMatches || !ReferenceEquals(RowSelector.GetValue(row), picker) ||
                    (bool)RowCorrupted.GetValue(row) || !IsIdleRow(row))
                    return SelectorGate.SaveRow;
                match = row;
            }
            if (!match) return SelectorGate.SaveRow;
            selected = match;
            return SelectorGate.Ready;
        }

        private static bool IsIdleRow(SaveFileDisplayer row)
        {
            var load = row.loadButton ? row.loadButton.GetComponent<Button>() : null;
            return row.defaultContainer && row.defaultContainer.activeInHierarchy &&
                row.confirmDeleteContainer && !row.confirmDeleteContainer.activeInHierarchy &&
                row.selectPlayModeContainer && !row.selectPlayModeContainer.activeInHierarchy &&
                row.loadingIconDisplayer && !row.loadingIconDisplayer.gameObject.activeInHierarchy &&
                load && load.isActiveAndEnabled && load.interactable;
        }

        private void OnGUI()
        {
            if (stage != Stage.Waiting || selectorGate != SelectorGate.Ready || !offeredRow ||
                offlineSelected || loadRequested || !Application.isFocused ||
                Time.realtimeSinceStartup - offeredSince < 0.5f)
                return;
            var oldMatrix = GUI.matrix;
            int oldDepth = GUI.depth;
            try
            {
                GUI.depth = -1000;
                GUI.matrix = Matrix4x4.Scale(new Vector3(Screen.width / 1280f, Screen.height / 800f, 1f));
                GUI.Box(new Rect(575, 300, 280, 81), "Player Sync private lab");
                if (GUI.Button(new Rect(589, 329, 252, 37), "Load ps-storage-lab offline"))
                {
                    requestedRow = offeredRow;
                    loadRequested = true;
                }
            }
            finally
            {
                GUI.matrix = oldMatrix;
                GUI.depth = oldDepth;
            }
        }

        private void LoadSelectedOffline()
        {
            loadRequested = false;
            selectorGate = ReadSavePicker(out var selected);
            if (selectorGate != SelectorGate.Ready || !ReferenceEquals(selected, requestedRow))
            {
                if (selectorGate == SelectorGate.Ready) selectorGate = SelectorGate.Changed;
                Finish(Result.Scope);
                return;
            }
            // Set the one-shot gate before the game unloads the save picker.
            offlineSelected = true;
            selectorGate = SelectorGate.Selected;
            requestedRow = offeredRow = null;
            deadline = Time.realtimeSinceStartup + 180f;
            selected.OnPlayOfflineSelected();
        }

        private void WaitForWorld()
        {
            float now = Time.realtimeSinceStartup;
            if (now < pollAt) return;
            pollAt = now + 0.25f;
            var observed = ReadWorld();
            if (world == null && observed == null)
            {
                selectorGate = SelectorGate.Loading;
                return;
            }
            if (world == null)
            {
                world = observed;
                selectorGate = SelectorGate.OfflineWorld;
                worldSeen++;
                readySince = now;
                deadline = now + 45f;
                return;
            }
            if (observed == null || !world.Matches(observed) || !SafePreferences())
            {
                Finish(Result.Scope);
                return;
            }
            if (now - readySince < 1f || !ReadAuthority(out generation, out kit)) return;
            authoritySeen++;
            if (!PatchesMatch()) return;
            stage = Stage.Grid;
            deadline = now + 15f;
        }

        private bool CreateYieldedFixture()
        {
            fixture = new Fixture { DestroyFrame = -1 };
            fixture.DisplayRoot = NewInactive("Storage lab display");
            fixture.Display = fixture.DisplayRoot.AddComponent<InventoryDisplayer>();
            fixture.GridRoot = NewInactive("Storage lab grid root");
            fixture.GridObject = NewInactive("Storage lab grid");
            fixture.Rect = (RectTransform)fixture.GridObject.transform;
            fixture.Rect.SetParent(fixture.GridRoot.transform, false);
            fixture.Rect.localScale = Vector3.one;
            fixture.Rect.sizeDelta = new Vector2(31f, 37f);
            fixture.Grid = fixture.GridObject.AddComponent<GridLayoutGroup>();
            fixture.Grid.spacing = Vector2.zero;
            if (!fixture.Display || !fixture.Grid || inventory.GetValue(fixture.Display) != null ||
                fixture.DisplayRoot.activeInHierarchy || fixture.GridObject.activeInHierarchy || fixture.Rect.childCount != 0)
            {
                Finish(Result.Fixture);
                return false;
            }
            fixtureChecks++;
            return YieldStorageIterator();
        }

        private bool YieldStorageIterator()
        {
            var cursor = factory.Invoke(null, new object[] { fixture.Display, fixture.Grid }) as IEnumerator;
            fixture.Iterator = cursor;
            var before = Metrics();
            if (cursor == null || cursor.GetType() != iteratorType || !(cursor is IDisposable) ||
                (int)iteratorState.GetValue(cursor) != 0 || !ReferenceEquals(iteratorDisplay.GetValue(cursor), fixture.Display) ||
                !ReferenceEquals(iteratorGrid.GetValue(cursor), fixture.Grid) || !cursor.MoveNext() ||
                !(cursor.Current is WaitForEndOfFrame) || (int)iteratorState.GetValue(cursor) != 1 ||
                Metrics() != before)
            {
                Finish(Result.Yield);
                return false;
            }
            yields++;
            return true;
        }

        private GameObject NewInactive(string name)
        {
            var created = new GameObject(name, typeof(RectTransform));
            cleanup.Add(created);
            created.SetActive(false);
            return created;
        }

        private void BeginDestroyedCase()
        {
            if (!CreateYieldedFixture()) return;
            Object.Destroy(stage == Stage.Grid ? (Component)fixture.Grid : fixture.Display);
            fixture.DestroyFrame = Time.frameCount;
        }

        private void ResumeDestroyedCase()
        {
            bool gridDestroyed = stage == Stage.Grid;
            Object victim = gridDestroyed ? (Component)fixture.Grid : fixture.Display;
            if (victim)
            {
                if (Time.frameCount - fixture.DestroyFrame > 4) Finish(Result.Destroy);
                return;
            }
            if (ReferenceEquals(victim, null) || !fixture.Rect ||
                (gridDestroyed ? !fixture.Display : !fixture.Grid))
            {
                Finish(Result.Destroy);
                return;
            }
            // Establish the exact Unity access fails before either run. If
            // it succeeds, the vendor path could start a coroutine on our
            // inactive fixture when the prefix passes through unexpectedly.
            if (!AccessThrows(gridDestroyed))
            {
                Finish(Result.Baseline);
                return;
            }
            var before = Metrics();
            if (guarded)
            {
                Vector2 size = fixture.Rect.sizeDelta;
                Vector2 cell = gridDestroyed ? default : fixture.Grid.cellSize;
                bool ended = !fixture.Iterator.MoveNext();
                var after = Metrics();
                if (!ended || (int)iteratorState.GetValue(fixture.Iterator) != -2 ||
                    after.Checks != before.Checks + 1 || after.Interventions != before.Interventions + 1 ||
                    after.Faults != before.Faults || (!gridDestroyed && (fixture.Rect.sizeDelta != size || fixture.Grid.cellSize != cell)))
                {
                    Finish(Result.Stop);
                    return;
                }
                guardedStops++;
                if (fixture.Iterator.MoveNext() || Metrics() != after)
                {
                    Finish(Result.Stop);
                    return;
                }
                terminalStops++;
            }
            else
            {
                if (!ReferenceFault() || Metrics() != before)
                {
                    Finish(Result.Baseline);
                    return;
                }
                referenceFaults++;
            }
            if (!PatchesMatch()) { Finish(Result.Hooks); return; }
            if (!ReleaseFixture()) { Finish(Result.Cleanup); return; }
            if (gridDestroyed) stage = Stage.Display;
            else stage = Stage.Detached;
        }

        private bool AccessThrows(bool gridDestroyed)
        {
            try
            {
                if (gridDestroyed) _ = fixture.Grid.GetComponent<RectTransform>();
                else _ = fixture.Display.name;
                return false;
            }
            catch (Exception error) when (Expected(error)) { return true; }
        }

        private bool ReferenceFault()
        {
            try { fixture.Iterator.MoveNext(); return false; }
            catch (Exception error) when (Expected(error))
            {
                string trace = error.StackTrace;
                return trace != null && trace.IndexOf(IteratorName, StringComparison.Ordinal) >= 0 &&
                    trace.IndexOf("MoveNext", StringComparison.Ordinal) >= 0;
            }
        }

        private static bool Expected(Exception error) => error is MissingReferenceException || error is NullReferenceException;

        private void RunGeometryCase()
        {
            bool detached = stage == Stage.Detached;
            if (fixture == null)
            {
                if (!CreateYieldedFixture()) return;
                if (!ValidGeometry()) { Finish(Result.Geometry); return; }
                if (detached) fixture.Rect.SetParent(null, false);
                else fixture.GridRoot.transform.localScale = new Vector3(0f, 1f, 1f);
                fixture.DestroyFrame = Time.frameCount;
                return;
            }
            if (Time.frameCount <= fixture.DestroyFrame) return;
            var rect = fixture.Rect;
            var parent = rect.parent;
            var size = rect.sizeDelta;
            var cells = fixture.Grid.cellSize;
            if (!fixture.Display || !fixture.Grid || rect.childCount != 0 || !Finite(size.x) || !Finite(size.y) ||
                (!detached && !ReferenceEquals(parent, fixture.GridRoot.transform)) ||
                (detached && (!ReferenceEquals(parent, null) || rect.lossyScale.x != 1f)) ||
                !StorageOperands(out var widthBeforeScale, out var gridHeight))
            {
                Finish(Result.Geometry);
                return;
            }
            float worldScale = rect.lossyScale.x;
            if (detached)
            {
                // The known branch reads the parent's name after setting a
                // finite size, with no way to reach the scroll creation path.
                if (gridHeight > 730f) { Finish(Result.Geometry); return; }
                if (guarded)
                {
                    if (!GuardedGeometryStop("detached")) { Finish(Result.Geometry); return; }
                    detachedStops++;
                }
                else
                {
                    var before = Metrics();
                    if (!ReferenceFault() || Metrics() != before ||
                        !Finite(rect.sizeDelta.x) || !Finite(rect.sizeDelta.y))
                    {
                        Finish(Result.Geometry);
                        return;
                    }
                    detachedFaults++;
                }
            }
            else
            {
                // The reference uses arithmetic alone. It never runs the
                // original at zero scale or writes an invalid dimension.
                float scaledWidth = widthBeforeScale * worldScale;
                if (worldScale != 0f || scaledWidth != 0f || !float.IsNaN(scaledWidth / worldScale))
                {
                    Finish(Result.Geometry);
                    return;
                }
                zeroScaleProofs++;
                if (guarded)
                {
                    if (!PreflightZeroScale() || !GuardedGeometryStop("undefinedScale"))
                    {
                        Finish(Result.Geometry);
                        return;
                    }
                    zeroScaleStops++;
                }
            }
            if ((!detached || guarded) && (rect.sizeDelta != size || fixture.Grid.cellSize != cells ||
                !ReferenceEquals(rect.parent, parent) || rect.childCount != 0))
            {
                Finish(Result.Geometry);
                return;
            }

            if (!ReleaseStorageIterator()) { Finish(Result.Cleanup); return; }
            rect.SetParent(fixture.GridRoot.transform, false);
            fixture.GridRoot.transform.localScale = Vector3.one;
            rect.sizeDelta = size;
            fixture.Grid.cellSize = cells;
            if (!ValidGeometry()) { Finish(Result.Geometry); return; }
            if (!YieldStorageIterator()) return;
            if ((guarded && !StoragePrefixAllows()) || rect.sizeDelta != size || fixture.Grid.cellSize != cells || !ValidGeometry())
            {
                Finish(Result.Geometry);
                return;
            }
            geometryRestored++;
            if (!ReleaseFixture()) { Finish(Result.Cleanup); return; }
            if (detached) stage = Stage.ZeroScale;
            else if (guarded) stage = Stage.Valid;
            else StartLayoutCases();
        }

        private bool ValidGeometry() => fixture.Display && fixture.Grid && fixture.Rect &&
            ReferenceEquals(fixture.Rect.parent, fixture.GridRoot.transform) && fixture.Rect.lossyScale.x == 1f;

        private bool StorageOperands(out float unscaledWidth, out float emptyHeight)
        {
            unscaledWidth = emptyHeight = 0;
            if (!storage.Config.TryGetEntry<float>("Options", "IconScale", out var scale) ||
                !Finite(scale.Value) || scale.Value <= 0f || fixture.Grid.spacing != Vector2.zero)
                return false;
            // The inactive display has no assigned inventory, so the scale
            // transpiler leaves the configured icon scale as requested.
            float nativeWidth = (float)Math.Ceiling(500f / (100f * scale.Value));
            if (nativeWidth < 1f || nativeWidth >= int.MaxValue || !Finite(nativeWidth) ||
                fixture.Rect.childCount != 0) return false;
            Vector2 cell = scale.Value == 1f ? fixture.Grid.cellSize : Vector2.one * (100f * scale.Value);
            float nativeHeight = (float)Math.Ceiling(fixture.Rect.childCount / nativeWidth);
            unscaledWidth = cell.x * nativeWidth + fixture.Grid.spacing.x * (nativeWidth - 1f);
            emptyHeight = cell.y * nativeHeight + fixture.Grid.spacing.y * (nativeHeight - 1f);
            return Finite(unscaledWidth) && unscaledWidth > 0 && Finite(emptyHeight);
        }

        private bool PreflightZeroScale()
        {
            // Run the actual installed prefix against a separate yielded
            // iterator on the same owned objects before trying the real hook.
            // If the gate does not claim the frame, never enter the vendor body.
            var original = fixture.Iterator;
            fixture.Iterator = null;
            try
            {
                if (!YieldStorageIterator()) return false;
                var before = Metrics();
                long previous = (long)Value(storageGuard, "undefinedScale");
                object[] args = { moveNext, fixture.Iterator, true };
                bool skipped = prefix.Invoke(null, args) is bool run && !run;
                var after = Metrics();
                if (!skipped || !(args[2] is bool result && !result) ||
                    (int)iteratorState.GetValue(fixture.Iterator) != -2 || !StoppedOnce(before, after) ||
                    (long)Value(storageGuard, "undefinedScale") != previous + 1)
                    return false;
                zeroScalePreflights++;
                return true;
            }
            finally
            {
                var checkedIterator = fixture?.Iterator;
                if (fixture != null) fixture.Iterator = original;
                if (checkedIterator is IDisposable checkedCursor && Unmodified(dispose)) checkedCursor.Dispose();
                if (fixture == null && original is IDisposable oldCursor && Unmodified(dispose)) oldCursor.Dispose();
            }
        }

        private bool GuardedGeometryStop(string countField)
        {
            var before = Metrics();
            long previous = (long)Value(storageGuard, countField);
            bool stopped = !fixture.Iterator.MoveNext();
            var after = Metrics();
            return stopped && (int)iteratorState.GetValue(fixture.Iterator) == -2 && StoppedOnce(before, after) &&
                (long)Value(storageGuard, countField) == previous + 1 && !fixture.Iterator.MoveNext() &&
                Metrics() == after && PatchesMatch();
        }

        private static bool StoppedOnce((long Checks, long Interventions, long Faults) before,
            (long Checks, long Interventions, long Faults) after) =>
            after.Checks == before.Checks + 1 && after.Interventions == before.Interventions + 1 && after.Faults == before.Faults;

        private static bool Finite(float value) => !float.IsNaN(value) && !float.IsInfinity(value);

        private void ValidPassThrough()
        {
            if (!CreateYieldedFixture()) return;
            if (!ValidGeometry() || !StoragePrefixAllows()) { Finish(Result.PassThrough); return; }
            validPasses++;
            if (!ReleaseFixture()) { Finish(Result.Cleanup); return; }
            StartLayoutCases();
        }

        private bool StoragePrefixAllows()
        {
            var before = Metrics();
            object[] args = { moveNext, fixture.Iterator, true };
            bool allowed = prefix.Invoke(null, args) is bool allow && allow;
            var after = Metrics();
            // Pass-through is tested at the installed gate. The original would
            // start a coroutine on an inactive object, so it is never resumed here.
            return allowed && args[2] is bool unchanged && unchanged &&
                (int)iteratorState.GetValue(fixture.Iterator) == 1 && after.Checks == before.Checks + 1 &&
                after.Interventions == before.Interventions && after.Faults == before.Faults && PatchesMatch();
        }

        private void StartLayoutCases()
        {
            layoutCase = LayoutCase.Empty;
            stage = Stage.Layout;
            deadline = Time.realtimeSinceStartup + 25f;
        }

        private void RunLayoutCase()
        {
            if (layout?.Iterator == null) { BeginLayoutCase(); return; }
            if (Time.frameCount <= layout.YieldFrame) return;
            if (layoutCase == LayoutCase.Removed && layout.Tile)
            {
                if (Time.frameCount - layout.YieldFrame > 4) Finish(Result.LayoutFixture);
                return;
            }
            ResumeLayoutCase();
        }

        private void BeginLayoutCase()
        {
            if (layoutCase == LayoutCase.Refresh)
            {
                if (layout == null || !layout.Tile || !layout.Grid || layout.Grid.transform.childCount != 1)
                {
                    Finish(Result.LayoutFixture);
                    return;
                }
            }
            else
            {
                // The receiver is also the grid host so the native lookup can
                // find its own inactive component. Icons live in a separate
                // inactive root and never count as a grid child.
                layout = new LayoutFixture();
                layout.Root = NewInactive("Player Sync native layout fixture");
                layout.Display = layout.Root.AddComponent<InventoryDisplayer>();
                if (layoutCase != LayoutCase.NoGrid)
                    layout.Grid = layout.Root.AddComponent<GridLayoutGroup>();
                layout.Icon = NewInactive("Player Sync layout icons");
                layout.Icon.transform.position = new Vector3(7f, 11f, 0f);
                layout.Display.iconsContainer = layout.Icon;
                if (layoutCase == LayoutCase.Removed) AddLayoutTile(new Vector3(17f, 19f, 0f));
            }
            if (!LayoutMatches(expectIcons: true, expectTile: layoutCase == LayoutCase.Removed || layoutCase == LayoutCase.Refresh))
            {
                Finish(Result.LayoutFixture);
                return;
            }
            layout.PreviousPosition = layout.Icon.transform.position;
            var cursor = layoutFactory.Invoke(layout.Display, null) as IEnumerator;
            layout.Iterator = cursor;
            var before = ReadMetrics(layoutKind);
            if (cursor == null || cursor.GetType() != layoutIteratorType || !(cursor is IDisposable) ||
                (int)layoutState.GetValue(cursor) != 0 || !ReferenceEquals(layoutOwner.GetValue(cursor), layout.Display) ||
                !cursor.MoveNext() || !(cursor.Current is WaitForEndOfFrame) || (int)layoutState.GetValue(cursor) != 1 ||
                ReadMetrics(layoutKind) != before || layout.Icon.transform.position != layout.PreviousPosition)
            {
                Finish(Result.LayoutYield);
                return;
            }
            layout.YieldFrame = Time.frameCount;
            layoutYields++;
            switch (layoutCase)
            {
                case LayoutCase.Removed: Object.Destroy(layout.Tile); break;
                case LayoutCase.Appeared: AddLayoutTile(new Vector3(17f, 19f, 0f)); break;
                case LayoutCase.Refresh: layout.Tile.transform.position = new Vector3(23f, 29f, 0f); break;
                case LayoutCase.NoIcons: layout.Display.iconsContainer = null; break;
            }
        }

        private void AddLayoutTile(Vector3 position)
        {
            layout.Tile = NewInactive("Player Sync layout tile");
            layout.Tile.transform.SetParent(layout.Root.transform, false);
            layout.Tile.transform.position = position;
        }

        private bool LayoutMatches(bool expectIcons, bool expectTile)
        {
            if (!layout.Root || layout.Root.activeInHierarchy || !layout.Display || !layout.Icon ||
                layout.Icon.activeInHierarchy || !(layout.Icon.transform is RectTransform) ||
                inventory.GetValue(layout.Display) != null ||
                !(expectIcons ? ReferenceEquals(layout.Display.iconsContainer, layout.Icon) :
                    ReferenceEquals(layout.Display.iconsContainer, null)))
                return false;
            var nativeGrid = layout.Display.GetComponentInChildren<GridLayoutGroup>();
            if (layoutCase == LayoutCase.NoGrid) return !nativeGrid && !layout.Grid && !expectTile;
            if (!layout.Grid || !ReferenceEquals(nativeGrid, layout.Grid)) return false;
            var grid = layout.Grid.transform;
            return expectTile ? layout.Tile && !layout.Tile.activeInHierarchy && grid.childCount == 1 &&
                ReferenceEquals(grid.GetChild(0), layout.Tile.transform) && layout.Tile.transform is RectTransform :
                grid.childCount == 0;
        }

        private void ResumeLayoutCase()
        {
            bool positions = layoutCase == LayoutCase.Appeared || layoutCase == LayoutCase.Refresh;
            bool empty = layoutCase == LayoutCase.Empty || layoutCase == LayoutCase.Removed;
            if (!LayoutMatches(expectIcons: layoutCase != LayoutCase.NoIcons, expectTile: positions) ||
                layout.Icon.transform.position != layout.PreviousPosition ||
                (layoutCase == LayoutCase.Removed && ReferenceEquals(layout.Tile, null)))
            {
                Finish(Result.LayoutFixture);
                return;
            }
            var expectedPosition = positions ? layout.Tile.transform.position : layout.PreviousPosition;
            if (positions && expectedPosition == layout.PreviousPosition)
            {
                Finish(Result.LayoutFixture);
                return;
            }
            var before = ReadMetrics(layoutKind);
            bool ended = false;
            Exception fault = null;
            try { ended = !layout.Iterator.MoveNext(); }
            catch (Exception error) { fault = error; }
            var after = ReadMetrics(layoutKind);
            int checks = guarded && (empty || positions) ? 1 : 0;
            int stops = guarded && empty ? 1 : 0;
            if (after.Checks != before.Checks + checks || after.Interventions != before.Interventions + stops ||
                after.Faults != before.Faults)
            {
                Finish(Result.LayoutEmpty);
                return;
            }
            layoutChecked += checks;
            if (empty && !guarded)
            {
                if (!NativeChildFailure(fault))
                {
                    Finish(Result.LayoutBaseline);
                    return;
                }
                layoutReferenceFaults++;
            }
            else if (fault != null || !ended)
            {
                Finish(empty ? Result.LayoutEmpty : positions ? Result.LayoutPosition : Result.LayoutMissing);
                return;
            }
            if (layout.Icon.transform.position != expectedPosition)
            {
                Finish(positions ? Result.LayoutPosition : empty ? Result.LayoutEmpty : Result.LayoutMissing);
                return;
            }
            if ((int)layoutState.GetValue(layout.Iterator) != -1 || layout.Iterator.MoveNext() ||
                ReadMetrics(layoutKind) != after || !PatchesMatch())
            {
                Finish(Result.LayoutTerminal);
                return;
            }
            layoutTerminal++;
            if (positions) layoutMoves++;
            else if (empty) layoutStops += stops;
            else layoutMissing++;
            if (layoutCase == LayoutCase.Appeared)
            {
                if (!ReleaseLayoutIterator()) { Finish(Result.Cleanup); return; }
                layoutCase = LayoutCase.Refresh;
                return;
            }
            if (!ReleaseLayout()) { Finish(Result.Cleanup); return; }
            if (layoutCase == LayoutCase.NoIcons) Finish(Result.Passed);
            else layoutCase = (LayoutCase)((int)layoutCase + 1);
        }

        private static bool NativeChildFailure(Exception fault)
        {
            if (!(fault is IndexOutOfRangeException) &&
                (!(fault is UnityException) || fault.Message.IndexOf("child out of bounds", StringComparison.OrdinalIgnoreCase) < 0))
                return false;
            string trace = fault.StackTrace;
            return trace != null && trace.IndexOf("GetChild", StringComparison.Ordinal) >= 0 &&
                trace.IndexOf(LayoutIteratorName, StringComparison.Ordinal) >= 0;
        }

        private bool ReleaseLayoutIterator()
        {
            var iterator = layout.Iterator;
            layout.Iterator = null;
            try
            {
                if (iterator == null) return true;
                if (iterator.GetType() != layoutIteratorType || !Unmodified(layoutDispose) || !(iterator is IDisposable cursor))
                    return false;
                cursor.Dispose();
                return true;
            }
            catch (Exception) { return false; }
        }

        private bool ReleaseLayout()
        {
            if (layout == null) return true;
            var owned = layout;
            bool released = ReleaseLayoutIterator();
            layout = null;
            return ScheduleDestroy(owned.Tile) & ScheduleDestroy(owned.Icon) & ScheduleDestroy(owned.Root) & released;
        }

        private bool ReleaseFixture()
        {
            if (fixture == null) return true;
            var owned = fixture;
            bool disposed = ReleaseStorageIterator();
            fixture = null;
            return ScheduleDestroy(owned.GridObject) & ScheduleDestroy(owned.GridRoot) &
                ScheduleDestroy(owned.DisplayRoot) & disposed;
        }

        private bool ReleaseStorageIterator()
        {
            var cursor = fixture.Iterator;
            fixture.Iterator = null;
            try
            {
                if (cursor?.GetType() == iteratorType && cursor is IDisposable disposable)
                {
                    if (!Unmodified(dispose)) return false;
                    disposable.Dispose();
                }
                return true;
            }
            catch (Exception) { return false; }
        }

        private static bool ScheduleDestroy(GameObject item)
        {
            try { if (item) Object.Destroy(item); return true; }
            catch (Exception) { return false; }
        }

        private bool AllClean()
        {
            completedCleanups = 0;
            foreach (var item in cleanup)
                if (!item) completedCleanups++;
            return completedCleanups == cleanup.Count;
        }

        private void Finish(Result next)
        {
            if (stage == Stage.Done) return;
            result = next;
            try { if (!(ReleaseFixture() & ReleaseLayout())) result = Result.Cleanup; }
            catch (Exception) { result = Result.Cleanup; }
            if (result == Result.Cleanup)
                foreach (var item in cleanup) ScheduleDestroy(item);
            if (AllClean()) { Publish(); return; }
            cleanupDeadline = Time.frameCount + 8;
            stage = Stage.Cleanup;
        }

        private void Publish()
        {
            stage = Stage.Done;
            if (!enabledByArgument) return;
            Logger.LogInfo($"Storage lab mode={(guarded ? "guarded" : "reference")} status={result} " +
                $"fixtureChecks={fixtureChecks} yields={yields} referenceFaults={referenceFaults} " +
                $"guardedStops={guardedStops} terminalStops={terminalStops} validPasses={validPasses} " +
                $"detachedFaults={detachedFaults} detachedStops={detachedStops} zeroScaleProofs={zeroScaleProofs} " +
                $"zeroScalePreflights={zeroScalePreflights} zeroScaleStops={zeroScaleStops} geometryRestored={geometryRestored} " +
                $"layoutCase={layoutCase} layoutYields={layoutYields} layoutChecks={layoutChecked} " +
                $"layoutReferenceFaults={layoutReferenceFaults} layoutStops={layoutStops} layoutMoves={layoutMoves} " +
                $"layoutMissing={layoutMissing} layoutTerminal={layoutTerminal} " +
                $"cleaned={completedCleanups}/{cleanup.Count} world={worldSeen} authority={authoritySeen} patches={patchesVerified} " +
                $"offlineLoad={(offlineSelected ? 1 : 0)} selector={selectorGate}");
        }

        private void OnDestroy()
        {
            if (stage == Stage.Done) return;
            try { Finish(Result.Cleanup); if (stage != Stage.Done) Publish(); }
            catch (Exception) { }
        }
    }
}
