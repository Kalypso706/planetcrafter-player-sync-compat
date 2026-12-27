using System;
using System.Collections.Generic;
using System.Globalization;
using System.IO;
using System.Linq;
using System.Runtime.CompilerServices;
using System.Text;
using System.Threading.Tasks;
using BepInEx;
using HarmonyLib;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine;
using UnityEngine.EventSystems;
using UnityEngine.UI;

[BepInPlugin(PluginId, "Storage Limits", "1.0.2")]
[BepInDependency("com.frozenshtoldts.inventorystacking", BepInDependency.DependencyFlags.SoftDependency)]
[BepInDependency("aedenthorn.QuickStore", BepInDependency.DependencyFlags.SoftDependency)]
[BepInDependency("magicdasao.quickstashnearby", BepInDependency.DependencyFlags.SoftDependency)]
[BepInDependency("aedenthorn.AutoMine", BepInDependency.DependencyFlags.SoftDependency)]
public sealed class StorageLimits : BaseUnityPlugin
{
    const string PluginId = "local.planetcrafter.storagelimits";
    const string FileHeader = "Planet Crafter Storage Limits v1";
    const int PageSize = 8;
    static readonly HashSet<string> StorageGroups = new HashSet<string>(StringComparer.Ordinal)
    {
        "Container1", "Container2", "Container3", "Locker1", "Vault1", "T3VaultStorage",
        "TradePlatform1", "InterplanetaryExchangePlatform1"
    };
    static StorageLimits instance;
    static readonly ConditionalWeakTable<Inventory, Association> Associations =
        new ConditionalWeakTable<Inventory, Association>();

    Dictionary<(string Save, int Planet, int Object, string Type), Dictionary<string, int>> rules;
    Dictionary<(string Save, int Planet, int Object, string Type), Dictionary<string, int>> savingRules;
    Task<Dictionary<(string Save, int Planet, int Object, string Type), Dictionary<string, int>>> loading;
    Task saving;
    (string Save, int Planet, int Object, string Type) savingKey;
    Action<bool> saveCompleted;
    string path;
    string loadError;
    string saveNotice = "";
    int opened, applied, saved, failures, stale;
    bool editorFailed, companionChest;

    Inventory destination;
    (string Save, int Planet, int Object, string Type) destinationKey;
    Dictionary<string, int> draft;
    readonly Dictionary<string, int> inventoryCounts = new Dictionary<string, int>(StringComparer.Ordinal);
    readonly HashSet<string> demands = new HashSet<string>(StringComparer.Ordinal);
    readonly List<CatalogItem> catalog = new List<CatalogItem>();
    readonly List<CatalogItem> matching = new List<CatalogItem>();
    readonly Button[] rows = new Button[PageSize];
    int page;
    bool dirty;
    bool inventoryChanged;
    string selected;
    GameObject canvasRoot, modal;
    ModTheme theme;
    Text title, status, itemLabel, pages;
    InputField filter, maximum;
    Button opener, set, previous, next, apply;

    void Awake()
    {
        instance = this;
        path = Path.Combine(Paths.ConfigPath, PluginId + ".tsv");
        string source = path;
        loading = Task.Run(() => ReadRules(source));
        var harmony = new Harmony(PluginId);
        StorageRouting.Bind(harmony, Logger);
        LogisticQuantityWindow.Bind(harmony, Logger);
        BindAutoMineInputGuard(harmony);
    }

    void BindAutoMineInputGuard(Harmony harmony)
    {
        var autoMine = AccessTools.TypeByName("AutoMine.BepInExPlugin");
        if (autoMine == null) return;
        try
        {
            var dispatcher = AccessTools.Inner(autoMine, "PlayerInputDispatcher_Update_Patch");
            var postfix = dispatcher == null ? null : AccessTools.Method(dispatcher, "Postfix", Type.EmptyTypes);
            if (postfix == null || !postfix.IsStatic || postfix.ReturnType != typeof(void))
                throw new MissingMethodException("Auto Mine input hook changed.");
            harmony.Patch(postfix, prefix: new HarmonyMethod(typeof(StorageLimits), nameof(AllowAutoMineInput)));
        }
        catch (Exception error)
        {
            Logger.LogWarning("Could not suspend Auto Mine hotkeys while editing storage limits. " + error);
        }
    }

    static bool AllowAutoMineInput()
    {
        var plugin = instance;
        return !LogisticQuantityWindow.IsEditingQuantity &&
            (!plugin || !plugin.modal || !plugin.modal.activeInHierarchy ||
            (!(plugin.filter && plugin.filter.isFocused) && !(plugin.maximum && plugin.maximum.isFocused)));
    }

    internal static bool TryLimit(Inventory destination, Group group, out int max)
    {
        max = 0;
        var plugin = instance;
        string itemId = group?.GetId();
        if (itemId == null || plugin == null || !TryContainer(destination, out var key, out _)) return false;
        if (!plugin.RulesReady(key)) return true;
        return plugin.TryRule(key, itemId, out max);
    }

    internal static bool HasLimits(Inventory destination)
    {
        var plugin = instance;
        return plugin != null && TryContainer(destination, out var key, out _) &&
            (!plugin.RulesReady(key) || plugin.rules.ContainsKey(key));
    }

    bool RulesReady((string Save, int Planet, int Object, string Type) key) =>
        rules != null && (saving == null || savingKey != key);

    bool TryRule((string Save, int Planet, int Object, string Type) key, string rule, out int quantity)
    {
        quantity = 0;
        return rules.TryGetValue(key, out var limits) && limits.TryGetValue(rule, out quantity);
    }

    // Demand rows retain their original group ID. Supply rows reuse the schema
    // with a control-character prefix that cannot collide with a game group ID.
    // The existing TSV writer base64 encodes group columns.
    static string ReserveRule(string itemId) => "\0reserve:" + itemId;
    static string BatchRule(string itemId) => "\0batch:" + itemId;
    static bool IsDemandRule(string rule) => rule.Length != 0 && rule[0] != '\0';

    internal static bool TrySupplyRules(Inventory source, Group group, out int reserve, out int batch)
    {
        reserve = 0;
        batch = int.MaxValue;
        var plugin = instance;
        string itemId = group?.GetId();
        if (itemId == null || plugin == null || !TryContainer(source, out var key, out _)) return false;
        if (!plugin.RulesReady(key))
        {
            batch = 0;
            return true;
        }
        if (!plugin.rules.TryGetValue(key, out var limits)) return false;
        if (limits.TryGetValue(ReserveRule(itemId), out int setReserve)) reserve = setReserve;
        if (limits.TryGetValue(BatchRule(itemId), out int setBatch)) batch = setBatch;
        return reserve > 0 || batch != int.MaxValue;
    }

    public static int AutomaticItemLimit(Inventory destination, Group group)
    {
        if (instance == null || group == null || !TryContainer(destination, out var key, out _) ||
            !instance.RulesReady(key)) return 0;
        return instance.TryRule(key, group.GetId(), out int max) ? max : int.MaxValue;
    }

    public static int AutomaticItemReserve(Inventory source, Group group)
    {
        if (instance == null || group == null || !TryContainer(source, out var key, out _) ||
            !instance.RulesReady(key)) return int.MaxValue;
        return instance.TryRule(key, ReserveRule(group.GetId()), out int reserve) ? reserve : 0;
    }

    public static int AutomaticBatchLimit(Inventory source, Group group)
    {
        if (instance == null || group == null || !TryContainer(source, out var key, out _) ||
            !instance.RulesReady(key)) return 0;
        return instance.TryRule(key, BatchRule(group.GetId()), out int batch) ? batch : int.MaxValue;
    }

    public static int AutomaticItemsPending(Inventory destination, Group group)
    {
        if (instance == null || !TryContainer(destination, out var key, out _) ||
            !instance.RulesReady(key)) return int.MaxValue;
        return StorageRouting.AutomaticItemsPending(destination, group);
    }

    internal static bool TryGetItemQuantities(Inventory inventory, Group group, out int? maximum,
        out int? reserve, out int? batch)
    {
        maximum = reserve = batch = null;
        var plugin = instance;
        string itemId = group?.GetId();
        if (plugin == null || string.IsNullOrEmpty(itemId) || itemId[0] == '\0' ||
            !TryContainer(inventory, out var key, out _) || !plugin.RulesReady(key)) return false;
        if (plugin.TryRule(key, itemId, out int maxValue)) maximum = maxValue;
        if (plugin.TryRule(key, ReserveRule(itemId), out int reserveValue)) reserve = reserveValue;
        if (plugin.TryRule(key, BatchRule(itemId), out int batchValue)) batch = batchValue;
        return true;
    }

    internal static bool TrySaveItemQuantities(Inventory inventory, Group group, int? maximum,
        int? reserve, int? batch, Action<bool> finished)
    {
        var plugin = instance;
        string itemId = group?.GetId();
        if (plugin == null || plugin.saving != null || plugin.draft != null ||
            string.IsNullOrEmpty(itemId) || itemId[0] == '\0' ||
            maximum < 0 || reserve < 0 || batch < 0 ||
            !TryContainer(inventory, out var key, out _) || !plugin.RulesReady(key)) return false;
        var updated = plugin.rules.TryGetValue(key, out var savedLimits)
            ? new Dictionary<string, int>(savedLimits, StringComparer.Ordinal)
            : new Dictionary<string, int>(StringComparer.Ordinal);
        SetRule(updated, itemId, maximum);
        SetRule(updated, ReserveRule(itemId), reserve);
        SetRule(updated, BatchRule(itemId), batch);
        plugin.SaveRules(key, updated, finished);
        return true;
    }

    static void SetRule(Dictionary<string, int> limits, string rule, int? quantity)
    {
        if (quantity.HasValue) limits[rule] = quantity.Value;
        else limits.Remove(rule);
    }

    static bool IsHost()
    {
        var network = NetworkManager.Singleton;
        return network && network.IsListening && network.IsServer;
    }

    static bool TryContainer(Inventory inventory, out (string Save, int Planet, int Object, string Type) key,
        out WorldObject worldObject)
    {
        key = default;
        worldObject = null;
        if (inventory == null || !IsHost()) return false;
        var objects = WorldObjectsHandler.Instance;
        var data = Managers.GetManager<SavedDataHandler>();
        if (!objects || !data) return false;
        string save = data.GetCurrentSaveFileName();
        if (string.IsNullOrEmpty(save)) return false;
        worldObject = inventory.GetLogisticEntity()?.GetWorldObject();
        if (worldObject == null)
        {
            var cached = Associations.GetOrCreateValue(inventory);
            float now = Time.unscaledTime;
            if (cached.Handler != objects || cached.Save != save || (cached.Object == null && now >= cached.NextLookup))
            {
                cached.Handler = objects;
                cached.Save = save;
                cached.Object = objects.GetWorldObjectForInventory(inventory);
                cached.NextLookup = now + 2f;
            }
            worldObject = cached.Object;
        }
        if (worldObject == null || worldObject.GetLinkedInventoryId() != inventory.GetId() ||
            !worldObject.GetIsPlaced() || !ReferenceEquals(objects.GetWorldObjectViaId(worldObject.GetId()), worldObject))
            return false;
        string type = worldObject.GetGroup()?.GetId();
        if (!StorageGroups.Contains(type)) return false;
        key = (save, worldObject.GetPlanetHash(), worldObject.GetId(), type);
        return true;
    }

    void Update()
    {
        FinishFileOperations();
        LogisticQuantityWindow.Tick();
        StorageRouting.Report();
        if (editorFailed) return;
        try
        {
            var inventory = GetOpenContainer(out var container);
            if (!TryContainer(inventory, out var key, out var worldObject))
            {
                Hide();
                return;
            }
            if (!ReferenceEquals(inventory, destination) || key != destinationKey)
            {
                Close();
                destination = inventory;
                destinationKey = key;
                companionChest = IsCompanionChest(worldObject);
                saveNotice = "";
            }
            if (companionChest)
            {
                if (canvasRoot && canvasRoot.activeSelf) canvasRoot.SetActive(false);
                return;
            }
            if (!canvasRoot)
            {
                theme = ModTheme.Capture(container);
                Build();
            }
            if (!canvasRoot.activeSelf) canvasRoot.SetActive(true);
            opener.interactable = loading == null && saving == null;
            if (draft != null && inventoryChanged)
            {
                inventoryChanged = false;
                Recount();
                Paint();
            }
        }
        catch (Exception error)
        {
            Logger.LogError("Storage limits editor failed. " + error);
            Hide();
            editorFailed = true;
        }
    }

    static bool IsCompanionChest(WorldObject storage)
    {
        if (storage.GetGroup()?.GetId() != "Container1") return false;
        foreach (var owner in WorldObjectsHandler.Instance.GetConstructedWorldObjects())
        {
            if (owner.GetLinkedWorldObject() != storage.GetId()) continue;
            string id = owner.GetGroup()?.GetId();
            if (id == "Farm1" || id == "Farm2") return true;
        }
        return false;
    }

    static Inventory GetOpenContainer(out UiWindowContainer container)
    {
        container = null;
        if (!IsHost()) return null;
        var windows = Managers.GetManager<WindowsHandler>();
        if (!windows || windows.GetOpenedUi() != DataConfig.UiType.Container) return null;
        container = windows.GetWindowViaUiId(DataConfig.UiType.Container) as UiWindowContainer;
        if (!container || !container.IsOpen) return null;
        var players = Managers.GetManager<PlayersManager>();
        var player = players ? players.GetActivePlayerController() : null;
        var backpack = player ? player.GetPlayerBackpack() : null;
        var bag = backpack ? backpack.GetInventory() : null;
        return bag == null ? null : container.GetOtherInventory(bag);
    }

    void Open()
    {
        if (saving != null || loading != null || destination == null || companionChest ||
            !TryContainer(destination, out var key, out var worldObject) || key != destinationKey) return;
        opened++;
        string name = worldObject.GetText();
        title.text = string.IsNullOrWhiteSpace(name) ? "Storage Limits" : "Storage Limits · " + name;
        modal.SetActive(true);
        if (loadError != null)
        {
            status.text = loadError;
            filter.interactable = maximum.interactable = set.interactable = apply.interactable = false;
            previous.interactable = next.interactable = false;
            foreach (var row in rows) row.gameObject.SetActive(false);
            return;
        }
        draft = rules.TryGetValue(key, out var limits)
            ? limits.Where(row => IsDemandRule(row.Key)).ToDictionary(row => row.Key, row => row.Value, StringComparer.Ordinal)
            : new Dictionary<string, int>(StringComparer.Ordinal);
        filter.SetTextWithoutNotify("");
        selected = null;
        dirty = false;
        Recount();
        BuildCatalog();
        destination.inventoryContentModified += OnInventoryChanged;
        Refresh();
    }

    void OnInventoryChanged(WorldObject item, bool added) => inventoryChanged = true;

    void Recount()
    {
        inventoryCounts.Clear();
        demands.Clear();
        foreach (var item in destination.GetInsideWorldObjects())
        {
            string id = item?.GetGroup()?.GetId();
            if (id == null) continue;
            inventoryCounts.TryGetValue(id, out int count);
            inventoryCounts[id] = count + 1;
        }
        var groups = destination.GetLogisticEntity()?.GetDemandGroups();
        if (groups != null)
            foreach (var group in groups)
                if (group != null) demands.Add(group.GetId());
    }

    void BuildCatalog()
    {
        catalog.Clear();
        var ids = new HashSet<string>(StringComparer.Ordinal);
        foreach (var group in GroupsHandler.GetGroupsItem())
        {
            string id = group?.GetId();
            if (!string.IsNullOrEmpty(id) && ids.Add(id))
                catalog.Add(new CatalogItem(id, Readable.GetGroupName(group)));
        }
        foreach (string id in inventoryCounts.Keys.Concat(demands).Concat(draft.Keys))
            if (ids.Add(id)) catalog.Add(new CatalogItem(id, id));
        catalog.Sort((left, right) =>
        {
            int priority = Priority(left.Id).CompareTo(Priority(right.Id));
            return priority != 0 ? priority : StringComparer.CurrentCultureIgnoreCase.Compare(left.Name, right.Name);
        });
    }

    int Priority(string id)
    {
        if (inventoryCounts.ContainsKey(id) || demands.Contains(id)) return 0;
        return draft.ContainsKey(id) ? 1 : 2;
    }

    void Refresh()
    {
        if (draft == null) return;
        string query = filter.text.Trim();
        matching.Clear();
        foreach (var item in catalog)
            if (item.Name.IndexOf(query, StringComparison.CurrentCultureIgnoreCase) >= 0 ||
                item.Id.IndexOf(query, StringComparison.OrdinalIgnoreCase) >= 0)
                matching.Add(item);
        page = 0;
        Paint();
    }

    void Pick(int row)
    {
        int index = page * PageSize + row;
        if (draft == null || index >= matching.Count || saving != null) return;
        var item = matching[index];
        selected = item.Id;
        itemLabel.text = item.Name;
        maximum.SetTextWithoutNotify(draft.TryGetValue(item.Id, out int max) ? max.ToString(CultureInfo.InvariantCulture) : "");
        saveNotice = "";
        Paint();
    }

    void StageLimit()
    {
        if (selected == null || saving != null || draft == null) return;
        string input = maximum.text.Trim();
        if (input.Length == 0)
            dirty |= draft.Remove(selected);
        else if (int.TryParse(input, NumberStyles.None, CultureInfo.InvariantCulture, out int value) && value >= 0)
        {
            dirty |= !draft.TryGetValue(selected, out int current) || current != value;
            draft[selected] = value;
        }
        else
        {
            saveNotice = "Enter a whole number from 0 to 2,147,483,647, or clear the field.";
            Paint();
            return;
        }
        saveNotice = dirty ? "Select Apply to save your changes." : "";
        Paint();
    }

    void Apply()
    {
        if (saving != null || draft == null || !dirty) return;
        var current = GetOpenContainer(out _);
        if (!ReferenceEquals(current, destination) || !TryContainer(current, out var key, out var worldObject) ||
            key != destinationKey || IsCompanionChest(worldObject))
        {
            stale++;
            Logger.LogWarning($"Storage limits editor changed before Apply. stale={stale}");
            Hide();
            return;
        }
        var updated = new Dictionary<string, int>(draft, StringComparer.Ordinal);
        if (rules.TryGetValue(key, out var existing))
            foreach (var row in existing)
                if (!IsDemandRule(row.Key)) updated.Add(row.Key, row.Value);
        SaveRules(key, updated, null);
        saveNotice = "Saving…";
        Paint();
    }

    void SaveRules((string Save, int Planet, int Object, string Type) key,
        Dictionary<string, int> updated, Action<bool> finished)
    {
        var snapshot = new Dictionary<(string Save, int Planet, int Object, string Type), Dictionary<string, int>>(rules);
        if (updated.Count == 0) snapshot.Remove(key);
        else snapshot[key] = updated;
        savingRules = snapshot;
        savingKey = key;
        saveCompleted = finished;
        string target = path;
        saving = Task.Run(() => WriteRules(target, snapshot));
        applied++;
    }

    void FinishFileOperations()
    {
        if (loading != null && loading.IsCompleted)
        {
            if (loading.Status == TaskStatus.RanToCompletion)
            {
                rules = loading.Result;
                Logger.LogInfo($"Storage limits loaded. containers={rules.Count}");
            }
            else
            {
                loadError = "Saved limits could not be read. See the BepInEx log.";
                failures++;
                Logger.LogError($"Storage limits load failed. failures={failures} {loading.Exception}");
            }
            loading = null;
        }
        if (saving == null || !saving.IsCompleted) return;
        bool success = saving.Status == TaskStatus.RanToCompletion;
        if (success)
        {
            rules = savingRules;
            dirty = false;
            saved++;
            saveNotice = "Limits saved.";
            Logger.LogInfo($"Storage limits saved. opened={opened} applied={applied} saved={saved} failures={failures} stale={stale} containers={rules.Count}");
        }
        else
        {
            failures++;
            saveNotice = "Could not save limits. Select Apply to retry.";
            Logger.LogError($"Storage limits save failed. failures={failures} {saving.Exception}");
        }
        saving = null;
        savingRules = null;
        var finished = saveCompleted;
        saveCompleted = null;
        finished?.Invoke(success);
        if (draft != null) Paint();
    }

    static Dictionary<(string Save, int Planet, int Object, string Type), Dictionary<string, int>> ReadRules(string source)
    {
        var result = new Dictionary<(string Save, int Planet, int Object, string Type), Dictionary<string, int>>();
        if (!File.Exists(source)) return result;
        using (var reader = new StreamReader(source, Encoding.UTF8))
        {
            if (reader.ReadLine() != FileHeader) throw new InvalidDataException("Unknown storage limit file format.");
            string line;
            int lineNumber = 1;
            while ((line = reader.ReadLine()) != null)
            {
                lineNumber++;
                string[] fields = line.Split('\t');
                if (fields.Length != 6 ||
                    !int.TryParse(fields[1], NumberStyles.Integer, CultureInfo.InvariantCulture, out int planet) ||
                    !int.TryParse(fields[2], NumberStyles.None, CultureInfo.InvariantCulture, out int objectId) ||
                    !StorageGroups.Contains(fields[3]) ||
                    !int.TryParse(fields[5], NumberStyles.None, CultureInfo.InvariantCulture, out int max))
                    throw new InvalidDataException("Invalid storage limit row " + lineNumber);
                string save = Unescape(fields[0]);
                string group = Unescape(fields[4]);
                if (string.IsNullOrEmpty(save) || string.IsNullOrEmpty(group) || objectId <= 0)
                    throw new InvalidDataException("Missing storage or item identity on row " + lineNumber);
                var key = (save, planet, objectId, fields[3]);
                if (!result.TryGetValue(key, out var limits))
                    result.Add(key, limits = new Dictionary<string, int>(StringComparer.Ordinal));
                limits.Add(group, max);
            }
        }
        return result;
    }

    static void WriteRules(string target,
        Dictionary<(string Save, int Planet, int Object, string Type), Dictionary<string, int>> snapshot)
    {
        string temporary = target + "." + Guid.NewGuid().ToString("N") + ".tmp";
        try
        {
            using (var stream = new FileStream(temporary, FileMode.CreateNew, FileAccess.Write, FileShare.None))
            using (var writer = new StreamWriter(stream, new UTF8Encoding(false)))
            {
                writer.WriteLine(FileHeader);
                foreach (var record in snapshot.OrderBy(row => row.Key.Save, StringComparer.Ordinal)
                    .ThenBy(row => row.Key.Planet).ThenBy(row => row.Key.Object).ThenBy(row => row.Key.Type, StringComparer.Ordinal))
                {
                    var key = record.Key;
                    foreach (var item in record.Value.OrderBy(row => row.Key, StringComparer.Ordinal))
                        writer.WriteLine(string.Join("\t", Escape(key.Save), key.Planet.ToString(CultureInfo.InvariantCulture),
                            key.Object.ToString(CultureInfo.InvariantCulture), key.Type, Escape(item.Key),
                            item.Value.ToString(CultureInfo.InvariantCulture)));
                }
                writer.Flush();
                stream.Flush(true);
            }
            if (File.Exists(target)) File.Replace(temporary, target, null);
            else File.Move(temporary, target);
        }
        finally
        {
            if (File.Exists(temporary)) File.Delete(temporary);
        }
    }

    static string Escape(string value) => Convert.ToBase64String(Encoding.UTF8.GetBytes(value));
    static string Unescape(string value) => Encoding.UTF8.GetString(Convert.FromBase64String(value));

    void Close()
    {
        if (draft != null && destination != null) destination.inventoryContentModified -= OnInventoryChanged;
        draft = null;
        selected = null;
        inventoryChanged = false;
        if (!modal || !modal.activeSelf) return;
        var events = EventSystem.current;
        var focused = events ? events.currentSelectedGameObject : null;
        if (focused && focused.transform.IsChildOf(modal.transform)) events.SetSelectedGameObject(null);
        modal.SetActive(false);
    }

    void Hide()
    {
        Close();
        destination = null;
        if (canvasRoot && canvasRoot.activeSelf) canvasRoot.SetActive(false);
    }

    void OnDisable() => Hide();

    void OnDestroy()
    {
        Hide();
        LogisticQuantityWindow.Dispose();
        if (canvasRoot) Destroy(canvasRoot);
        if (ReferenceEquals(instance, this)) instance = null;
    }

    void Build()
    {
        canvasRoot = new GameObject("Storage Limits", typeof(RectTransform), typeof(Canvas), typeof(CanvasScaler), typeof(GraphicRaycaster));
        var canvas = canvasRoot.GetComponent<Canvas>();
        canvas.renderMode = RenderMode.ScreenSpaceOverlay;
        canvas.sortingOrder = 1000;
        var scaler = canvasRoot.GetComponent<CanvasScaler>();
        scaler.uiScaleMode = CanvasScaler.ScaleMode.ScaleWithScreenSize;
        scaler.referenceResolution = new Vector2(1280, 720);
        scaler.screenMatchMode = CanvasScaler.ScreenMatchMode.Expand;
        opener = MakeButton(canvasRoot.transform, "Storage Limits", -116, -48, 180, 38, Open);
        Place(opener.GetComponent<RectTransform>(), Vector2.one, -116, -48, 180, 38);
        var shade = MakeImage(canvasRoot.transform, "Backdrop", new Color(0, 0, 0, .74f));
        var backdrop = shade.rectTransform;
        backdrop.anchorMin = Vector2.zero;
        backdrop.anchorMax = Vector2.one;
        backdrop.offsetMin = backdrop.offsetMax = Vector2.zero;
        modal = shade.gameObject;
        var panel = MakeImage(shade.transform, "Storage limit editor", theme.Panel);
        Place(panel.rectTransform, new Vector2(.5f, .5f), 0, 0, 790, 590);
        var body = panel.transform;
        title = MakeText(body, "Storage Limits", -30, 261, 678, 36, 24);
        title.horizontalOverflow = HorizontalWrapMode.Wrap;
        title.verticalOverflow = VerticalWrapMode.Truncate;
        var close = MakeButton(body, "×", 353, 261, 40, 35, Close);
        close.gameObject.name = "Close Storage Limits";
        close.GetComponentInChildren<Text>().fontSize = 23;
        MakeText(body, "Limits apply to new automatic deliveries. Manual deposits and deliveries already in flight can arrive.",
            0, 221, 738, 32, 15);
        filter = MakeInput(body, "Search item name or ID", 0, 181, 738, 35, 120);
        filter.onValueChanged.AddListener(_ => Refresh());
        MakeText(body, "Item                                     In storage / maximum", 0, 148, 738, 24, 15);
        for (int index = 0; index < rows.Length; index++)
        {
            int row = index;
            rows[index] = MakeButton(body, "", 0, 119 - index * 29, 738, 26, () => Pick(row));
            var label = rows[index].GetComponentInChildren<Text>();
            label.alignment = TextAnchor.MiddleLeft;
        }
        previous = MakeButton(body, "Previous", -316, -116, 106, 30, () => MovePage(-1));
        next = MakeButton(body, "Next", 316, -116, 106, 30, () => MovePage(1));
        pages = MakeText(body, "", 0, -116, 460, 28, 15, TextAnchor.MiddleCenter);
        itemLabel = MakeText(body, "Select an item", -150, -165, 438, 28, 16);
        maximum = MakeInput(body, "Unlimited", 143, -165, 132, 35, 10);
        maximum.contentType = InputField.ContentType.IntegerNumber;
        set = MakeButton(body, "Set Limit", 297, -165, 144, 36, StageLimit);
        MakeText(body, "Use an item count. 0 blocks delivery. Leave blank for unlimited.", 0, -203, 738, 31, 15);
        status = MakeText(body, "", 0, -236, 738, 30, 15);
        MakeButton(body, "Close", 129, -271, 112, 33, Close);
        apply = MakeButton(body, "Apply", 261, -271, 112, 33, Apply);
        modal.SetActive(false);
    }

    void MovePage(int delta)
    {
        page = Math.Max(0, Math.Min(page + delta, (matching.Count - 1) / PageSize));
        Paint();
    }

    void Paint()
    {
        if (draft == null) return;
        for (int row = 0; row < rows.Length; row++)
        {
            int index = page * PageSize + row;
            var button = rows[row];
            button.gameObject.SetActive(index < matching.Count);
            if (index >= matching.Count) continue;
            var item = matching[index];
            inventoryCounts.TryGetValue(item.Id, out int count);
            string limit = draft.TryGetValue(item.Id, out int value) ? value.ToString(CultureInfo.InvariantCulture) : "Unlimited";
            button.GetComponentInChildren<Text>().text = $"    {item.Name}  [{item.Id}]    {count} / {limit}";
            button.image.color = selected == item.Id ? theme.Accent : theme.Field;
            button.interactable = saving == null;
        }
        if (selected == null)
        {
            itemLabel.text = "Select an item";
            maximum.SetTextWithoutNotify("");
        }
        pages.text = matching.Count == 0 ? "No items match" :
            $"Page {page + 1} of {(matching.Count + PageSize - 1) / PageSize} · {matching.Count} items";
        status.text = saveNotice;
        previous.interactable = page > 0;
        next.interactable = (page + 1) * PageSize < matching.Count;
        maximum.interactable = set.interactable = selected != null && saving == null;
        apply.interactable = dirty && saving == null;
    }

    static Image MakeImage(Transform parent, string name, Color color)
    {
        var element = new GameObject(name, typeof(RectTransform), typeof(CanvasRenderer), typeof(Image));
        element.transform.SetParent(parent, false);
        var image = element.GetComponent<Image>();
        image.color = color;
        return image;
    }

    Text MakeText(Transform parent, string label, float x, float y, float width, float height, int size,
        TextAnchor alignment = TextAnchor.MiddleLeft)
    {
        var element = new GameObject("Label", typeof(RectTransform), typeof(CanvasRenderer), typeof(Text));
        element.transform.SetParent(parent, false);
        var text = element.GetComponent<Text>();
        Place(text.rectTransform, new Vector2(.5f, .5f), x, y, width, height);
        text.text = label;
        text.font = theme.Font;
        text.fontSize = size;
        text.color = theme.Text;
        text.alignment = alignment;
        text.raycastTarget = false;
        text.supportRichText = false;
        return text;
    }

    Button MakeButton(Transform parent, string label, float x, float y, float width, float height, Action clicked)
    {
        var image = MakeImage(parent, "Button " + label, theme.Accent);
        Place(image.rectTransform, new Vector2(.5f, .5f), x, y, width, height);
        var button = image.gameObject.AddComponent<Button>();
        button.targetGraphic = image;
        theme.StyleButton(button);
        button.onClick.AddListener(() => clicked());
        MakeText(image.transform, label, 0, 0, width - 10, height, 15, TextAnchor.MiddleCenter);
        return button;
    }

    InputField MakeInput(Transform parent, string hint, float x, float y, float width, float height, int limit)
    {
        var image = MakeImage(parent, hint, theme.Field);
        Place(image.rectTransform, new Vector2(.5f, .5f), x, y, width, height);
        var input = image.gameObject.AddComponent<InputField>();
        input.targetGraphic = image;
        input.textComponent = MakeText(image.transform, "", 0, 0, width - 18, height - 4, 15);
        input.placeholder = MakeText(image.transform, hint, 0, 0, width - 18, height - 4, 15);
        input.placeholder.color = theme.Muted;
        input.lineType = InputField.LineType.SingleLine;
        input.characterLimit = limit;
        return input;
    }

    static void Place(RectTransform rectangle, Vector2 anchor, float x, float y, float width, float height)
    {
        rectangle.anchorMin = rectangle.anchorMax = anchor;
        rectangle.pivot = new Vector2(.5f, .5f);
        rectangle.anchoredPosition = new Vector2(x, y);
        rectangle.sizeDelta = new Vector2(width, height);
    }

    sealed class CatalogItem
    {
        internal readonly string Id, Name;
        internal CatalogItem(string id, string name)
        {
            Id = id;
            Name = string.IsNullOrEmpty(name) ? id : name;
        }
    }

    sealed class Association
    {
        public Association() { }
        internal WorldObjectsHandler Handler;
        internal WorldObject Object;
        internal string Save;
        internal float NextLookup;
    }
}
