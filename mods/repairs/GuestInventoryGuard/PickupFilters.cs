using System;
using System.Collections.Generic;
using System.Linq;
using System.Threading.Tasks;
using BepInEx.Configuration;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using UnityEngine;
using UnityEngine.EventSystems;
using UnityEngine.UI;

internal sealed class PickupFilters
{
    const int PageSize = 10;
    enum Kind { All, Minerals, Quartz, Materials, Seeds, Crops, Food, Insects, Eggs, Biology, Equipment, Fuses, Keys, Other }
    static readonly string[] Labels = { "All items", "Ores & minerals", "Quartz", "Materials", "Seeds", "Crops & algae", "Food & drink", "Insects & larvae", "Fish & frog eggs", "Biology & DNA", "Equipment", "Fuses", "Keys & cards", "Other" };
    static readonly HashSet<string> Minerals = new HashSet<string>(
        "Iron Silicon Cobalt Titanium Magnesium Aluminium Aluminum Iridium Uranium Osmium Sulfur Zeolite Obsidian SuperAlloy Alloy ice Dolomite Bauxite".Split(' '),
        StringComparer.OrdinalIgnoreCase);
    static Kind Classify(string id, DataConfig.ItemCategory category, DataConfig.ItemSubCategory sub)
    {
        // Ground larvae use LarvaeBase1/2/3 rather than the species suffix.
        if (id.StartsWith("LarvaeBase", StringComparison.Ordinal)) return Kind.Insects;
        if (sub == DataConfig.ItemSubCategory.VehicleEquipment || category == DataConfig.ItemCategory.Equipment) return Kind.Equipment;
        if (sub == DataConfig.ItemSubCategory.EggFish || sub == DataConfig.ItemSubCategory.EggAmphibian ||
            id.EndsWith("Eggs", StringComparison.OrdinalIgnoreCase)) return Kind.Eggs;
        if (category == DataConfig.ItemCategory.Larvae || sub == DataConfig.ItemSubCategory.LarvaeButterfly ||
            sub == DataConfig.ItemSubCategory.LarvaeBee || sub == DataConfig.ItemSubCategory.LarvaeFirefly ||
            id.EndsWith("Larvae") || id.EndsWith("Hatched") || id == "SilkWorm") return Kind.Insects;
        if (category == DataConfig.ItemCategory.Fuse || id.StartsWith("Fuse")) return Kind.Fuses;
        if (category == DataConfig.ItemCategory.WardenKey || category == DataConfig.ItemCategory.KeyCard) return Kind.Keys;
        if (id.EndsWith("Growable")) return Kind.Crops;
        if (category == DataConfig.ItemCategory.SeedPlant || category == DataConfig.ItemCategory.SeedTree ||
            category == DataConfig.ItemCategory.SeedVegetable || id.EndsWith("Seed")) return Kind.Seeds;
        if (id.StartsWith("Algae")) return Kind.Crops;
        if (category == DataConfig.ItemCategory.Food || id.StartsWith("Cook") || id.StartsWith("WaterBottle") || id == "honey") return Kind.Food;
        if (category == DataConfig.ItemCategory.GeneticTrait || category == DataConfig.ItemCategory.DNASequence ||
            id.StartsWith("Bacteria") || id.StartsWith("Phytoplankton")) return Kind.Biology;
        if (id.EndsWith("Quartz", StringComparison.OrdinalIgnoreCase)) return Kind.Quartz;
        if (Minerals.Contains(id)) return Kind.Minerals;
        if (id.StartsWith("Rod-") || id.Contains("Capsule") || id == "Silk" || category == DataConfig.ItemCategory.FusionEnergy ||
            category == DataConfig.ItemCategory.Toxic || category == DataConfig.ItemCategory.Magnetism) return Kind.Materials;
        return Kind.Other;
    }
    readonly Button[] types = new Button[Labels.Length];
    readonly int[] counts = new int[Labels.Length];
    Kind selectedKind;
    Button allowAll, blockAll;
    int bulkActions;
    static readonly HashSet<string> ProtectedPosters =
        new HashSet<string>(Enumerable.Range(1, 18).Select(i => "Poster" + i), StringComparer.Ordinal);

    readonly ManualLogSource log;
    readonly List<Item> catalog = new List<Item>();
    readonly List<Item> matches = new List<Item>();
    readonly Row[] rows = new Row[PageSize];
    static readonly HashSet<string> GrowableIds = new HashSet<string>(StringComparer.Ordinal);
    static List<GroupItem> catalogGroups;
    readonly Tab growables;
    readonly HashSet<string> growthAllowed = new HashSet<string>(StringComparer.Ordinal);
    readonly HashSet<string> growthDenied = new HashSet<string>(StringComparer.Ordinal);
    Tab world, draft, savingTab;
    string cachedGrowthAllow, cachedGrowthDeny;
    HashSet<string> allow => draft.Allow;
    HashSet<string> deny => draft.Deny;
    bool OnGrowables => draft == growables;
    ModTheme theme;
    GameObject root, modal;
    InputField search;
    Text summary, pageText, notice, applyLabel;
    Button apply, previous, next, worldTab, growablesTab, growablesToggle;
    Task pendingSave;
    bool unavailable;
    int page, opened, applied, saved, failures, conflicts;

    internal PickupFilters(ManualLogSource log, ConfigFile config)
    {
        this.log = log;
        bool autoSave = config.SaveOnConfigSet;
        config.SaveOnConfigSet = false;
        try
        {
            growables = new Tab("Growables",
                config.Bind("Growables", "AllowList", "", "Comma-separated growable item IDs. An empty list permits all eligible growables except blocked items."),
                config.Bind("Growables", "DisallowList", "", "Comma-separated growable item IDs blocked from automatic pickup."),
                config.Bind("Growables", "Enabled", false, "Allow automatic pickup of eligible growables. Farm-owned crops stay with their farms."));
        }
        finally { config.SaveOnConfigSet = autoSave; }
    }

    internal bool EditingText => search && modal && modal.activeInHierarchy && search.isFocused;
    internal bool GrowthEnabled => growables.EnabledEntry.Value;

    internal static bool IsProtected(string id) => ProtectedPosters.Contains(id);

    internal static bool IsGrowable(string id)
    {
        var groups = GroupsHandler.GetGroupsItem();
        if (groups == null) return false;
        if (!ReferenceEquals(catalogGroups, groups))
        {
            GrowableIds.Clear();
            foreach (var group in groups)
            {
                string groupId = group?.GetId();
                if (groupId == null) continue;
                if (groupId.EndsWith("Growable", StringComparison.Ordinal)) GrowableIds.Add(groupId);
                string output = group.GetGrowableGroup()?.GetId();
                if (!string.IsNullOrEmpty(output)) GrowableIds.Add(output);
            }
            catalogGroups = groups;
        }
        return GrowableIds.Contains(id);
    }

    internal bool AllowsGrowth(string id)
    {
        if (string.IsNullOrEmpty(id) || IsProtected(id) || !GrowthEnabled) return false;
        string whitelist = growables.AllowEntry.Value;
        string blacklist = growables.DenyEntry.Value;
        if (cachedGrowthAllow != whitelist)
        {
            ReadList(whitelist, growthAllowed);
            cachedGrowthAllow = whitelist;
        }
        if (cachedGrowthDeny != blacklist)
        {
            ReadList(blacklist, growthDenied);
            cachedGrowthDeny = blacklist;
        }
        return growthAllowed.Count == 0 ? !growthDenied.Contains(id) : growthAllowed.Contains(id);
    }

    internal void Draw() { }

    internal void Tick()
    {
        CheckSave();
        if (unavailable) return;
        try
        {
            var windows = Managers.GetManager<WindowsHandler>();
            if (!windows || windows.GetOpenedUi() != DataConfig.UiType.Equipment)
            {
                if (root && root.activeSelf) Hide();
                return;
            }
            var equipment = windows.GetWindowViaUiId(DataConfig.UiType.Equipment);
            if (!equipment || !equipment.IsOpen)
            {
                if (root && root.activeSelf) Hide();
                return;
            }
            if (!root) Build(equipment);
            if (!root.activeSelf) root.SetActive(true);
        }
        catch (Exception exception)
        {
            unavailable = true;
            Dispose();
            log.LogError("Auto Mine Filters unavailable. " + exception);
        }
    }

    internal void Hide()
    {
        Close();
        if (root) root.SetActive(false);
    }

    internal void Dispose()
    {
        Hide();
        if (root) UnityEngine.Object.Destroy(root);
        root = null;
        modal = null;
        search = null;
    }

    void Build(UiWindow equipment)
    {
        theme = ModTheme.Capture(equipment);
        root = new GameObject("Auto Mine Filters", typeof(RectTransform), typeof(Canvas),
            typeof(CanvasScaler), typeof(GraphicRaycaster));
        var canvas = root.GetComponent<Canvas>();
        canvas.renderMode = RenderMode.ScreenSpaceOverlay;
        canvas.sortingOrder = 1000;
        var scaler = root.GetComponent<CanvasScaler>();
        scaler.uiScaleMode = CanvasScaler.ScaleMode.ScaleWithScreenSize;
        scaler.referenceResolution = new Vector2(1280, 720);
        scaler.screenMatchMode = CanvasScaler.ScreenMatchMode.Expand;
        var top = new Vector2(1, 1);
        var toggle = MakeButton(root.transform, "Auto Mine Filters", -115, -40, 180, 38, Open);
        Position(toggle.GetComponent<RectTransform>(), top, -115, -40, 180, 38);

        var shade = MakeImage(root.transform, "Filters backdrop", new Color(0, 0, 0, .72f));
        var shadeRect = shade.rectTransform;
        shadeRect.anchorMin = Vector2.zero;
        shadeRect.anchorMax = Vector2.one;
        shadeRect.offsetMin = shadeRect.offsetMax = Vector2.zero;
        modal = shade.gameObject;
        var panel = MakeImage(shade.transform, "Filters panel", theme.Panel);
        Position(panel.rectTransform, new Vector2(.5f, .5f), 0, 0, 944, 634);
        MakeText(panel.transform, "Auto Mine Filters", -236, 289, 444, 34, 25);
        MakeButton(panel.transform, "×", 434, 288, 34, 34, Close);
        MakeText(panel.transform, "Pickup types", -354, 241, 192, 31, 19);
        for (int i = 0; i < types.Length; i++)
        {
            int index = i;
            types[i] = MakeButton(panel.transform, Labels[i], -354, 204 - i * 37, 194, 32, () =>
            {
                selectedKind = (Kind)index;
                RefreshMatches();
            });
        }
        var content = MakeImage(panel.transform, "Pickup items", theme.Panel);
        Position(content.rectTransform, new Vector2(.5f, .5f), 107, -14, 730, 542);
        var body = content.transform;
        worldTab = MakeButton(body, "World", -272, 253, 132, 33, () => Select(world));
        growablesTab = MakeButton(body, "Growables", -130, 253, 132, 33, () => Select(growables));
        growablesToggle = MakeButton(body, "", 225, 253, 218, 33, ToggleGrowth);
        summary = MakeText(body, "", 0, 212, 674, 44, 15);
        allowAll = MakeButton(body, "Allow All", 166, 168, 106, 33, () => Bulk(true));
        blockAll = MakeButton(body, "Block All", 282, 168, 106, 33, () => Bulk(false));
        blockAll.image.color = theme.Warning;
        MakeSearch(body);
        MakeText(body, "Item", -228, 140, 204, 20, 15);
        MakeText(body, "Whitelist", 167, 140, 101, 20, 15, TextAnchor.MiddleCenter);
        MakeText(body, "Blacklist", 278, 140, 101, 20, 15, TextAnchor.MiddleCenter);

        for (int i = 0; i < rows.Length; i++)
        {
            var row = new Row();
            int y = 115 - i * 30;
            var background = MakeImage(body, "Item filter row", theme.Field);
            Position(background.rectTransform, new Vector2(.5f, .5f), 0, y, 676, 28);
            row.Root = background.gameObject;
            var rowBody = background.transform;
            row.Name = MakeText(rowBody, "", -112, 0, 421, 24, 15);
            row.Allow = MakeButton(rowBody, "", 167, 0, 99, 24, () => Change(row.Item, true));
            row.Deny = MakeButton(rowBody, "", 278, 0, 99, 24, () => Change(row.Item, false));
            rows[i] = row;
        }
        previous = MakeButton(body, "Previous", -281, -189, 105, 30, () => MovePage(-1));
        next = MakeButton(body, "Next", 281, -189, 105, 30, () => MovePage(1));
        pageText = MakeText(body, "", 0, -189, 431, 31, 15, TextAnchor.MiddleCenter);
        notice = MakeText(body, "", 0, -226, 674, 38, 15);
        MakeButton(body, "Cancel", 160, -268, 105, 36, Close);
        apply = MakeButton(body, "Apply", 277, -268, 105, 36, Apply);
        applyLabel = apply.GetComponentInChildren<Text>();
        modal.SetActive(false);
    }

    void MakeSearch(Transform parent)
    {
        var background = MakeImage(parent, "Search items", theme.Field);
        Position(background.rectTransform, new Vector2(.5f, .5f), -114, 168, 446, 35);
        search = background.gameObject.AddComponent<InputField>();
        search.targetGraphic = background;
        search.textComponent = MakeText(background.transform, "", 0, 0, 426, 30, 17);
        search.placeholder = MakeText(background.transform, "Search by item name or ID", 0, 0, 426, 30, 17);
        search.placeholder.color = theme.Muted;
        search.lineType = InputField.LineType.SingleLine;
        search.characterLimit = 100;
        search.onValueChanged.AddListener(_ => RefreshMatches());
    }

    void Open()
    {
        modal.SetActive(true);
        apply.interactable = false;
        try
        {
            var allowEntry = AccessTools.Field(typeof(AutoMine.BepInExPlugin), "allowList")?.GetValue(null) as ConfigEntry<string>;
            var denyEntry = AccessTools.Field(typeof(AutoMine.BepInExPlugin), "disallowList")?.GetValue(null) as ConfigEntry<string>;
            if (allowEntry == null || denyEntry == null || allowEntry.ConfigFile != denyEntry.ConfigFile)
                throw new InvalidOperationException("Auto Mine list settings are unavailable.");
            if (world == null || world.AllowEntry != allowEntry || world.DenyEntry != denyEntry)
                world = new Tab("World", allowEntry, denyEntry);
            world.ReadEntries();
            growables.ReadEntries();
            ShowTab(savingTab ?? world);
            opened++;
        }
        catch (Exception exception)
        {
            draft = null;
            worldTab.interactable = growablesTab.interactable = false;
            growablesToggle.gameObject.SetActive(false);
            foreach (var row in rows) row.Root.SetActive(false);
            previous.interactable = next.interactable = false;
            summary.text = pageText.text = "";
            notice.text = "The Auto Mine item list could not be loaded.";
            log.LogError("Auto Mine Filters could not open. " + exception);
        }
    }

    void Select(Tab selected)
    {
        if (selected == null || draft == selected || pendingSave != null) return;
        ShowTab(selected);
    }

    void ShowTab(Tab selected)
    {
        draft = selected;
        BuildCatalog();
        selectedKind = Kind.All;
        search.SetTextWithoutNotify("");
        notice.text = pendingSave != null ? "Saving your filters…" :
            draft.SaveFailed ? "Previous save failed. Apply to retry." : "";
        RefreshMatches();
    }

    void ToggleGrowth()
    {
        if (!OnGrowables || pendingSave != null) return;
        draft.Enabled = !draft.Enabled;
        draft.Edited = true;
        Paint();
    }

    void Close()
    {
        if (!modal || !modal.activeSelf) return;
        var events = EventSystem.current;
        var selected = events ? events.currentSelectedGameObject : null;
        if (selected && selected.transform.IsChildOf(root.transform)) events.SetSelectedGameObject(null);
        modal.SetActive(false);
    }

    static void ReadList(string value, HashSet<string> ids)
    {
        ids.Clear();
        foreach (var id in (value ?? "").Split(','))
        {
            // Preserve exact existing IDs. Auto Mine's parser matches without trimming.
            if (id.Length > 0) ids.Add(id);
        }
    }

    void BuildCatalog()
    {
        var groups = GroupsHandler.GetGroupsItem();
        if (groups == null) throw new InvalidOperationException("Game item catalog is unavailable.");
        catalog.Clear();
        var seen = new HashSet<string>(StringComparer.Ordinal);
        foreach (var group in groups)
        {
            if (group == null) continue;
            var id = group.GetId();
            if (string.IsNullOrEmpty(id) || id.IndexOf(',') >= 0 || (OnGrowables && !IsGrowable(id)) || !seen.Add(id)) continue;
            var title = Readable.GetGroupName(group);
            catalog.Add(new Item(id, string.IsNullOrEmpty(title) ? id : title,
                Classify(id, group.GetItemCategory(), group.GetItemSubCategory())));
        }
        foreach (var id in allow.Concat(deny))
            if (seen.Add(id)) catalog.Add(new Item(id, id,
                Classify(id, DataConfig.ItemCategory.Null, DataConfig.ItemSubCategory.Null)));
        if (!OnGrowables)
            foreach (var id in ProtectedPosters)
                if (seen.Add(id)) catalog.Add(new Item(id, id));
        catalog.Sort((a, b) =>
        {
            int byName = StringComparer.CurrentCultureIgnoreCase.Compare(a.Name, b.Name);
            return byName != 0 ? byName : StringComparer.Ordinal.Compare(a.Id, b.Id);
        });
    }

    void RefreshMatches()
    {
        if (draft == null) return;
        matches.Clear();
        Array.Clear(counts, 0, counts.Length);
        string query = search.text.Trim();
        foreach (var item in catalog)
            if (item.Name.IndexOf(query, StringComparison.CurrentCultureIgnoreCase) >= 0 ||
                item.Id.IndexOf(query, StringComparison.OrdinalIgnoreCase) >= 0)
            {
                counts[0]++;
                counts[(int)item.Type]++;
                if (selectedKind == Kind.All || item.Type == selectedKind) matches.Add(item);
            }
        for (int i = 0; i < types.Length; i++)
        {
            types[i].image.color = i == (int)selectedKind ? theme.Accent : theme.Field;
            types[i].GetComponentInChildren<Text>().text = Labels[i] + "  " + counts[i];
        }
        page = 0;
        Paint();
    }

    void MovePage(int delta)
    {
        page = Math.Max(0, Math.Min(page + delta, (matches.Count - 1) / PageSize));
        Paint();
    }

    void Bulk(bool permit)
    {
        if (draft == null || pendingSave != null) return;
        bool global = selectedKind == Kind.All && search.text.Trim().Length == 0;
        bool exclusive = allow.Count != 0;
        if (global) { allow.Clear(); deny.Clear(); }
        int affected = 0;
        foreach (var item in matches)
        {
            if (IsProtected(item.Id)) continue;
            affected++;
            if (permit)
            {
                deny.Remove(item.Id);
                if (!global && exclusive) allow.Add(item.Id);
            }
            else
            {
                allow.Remove(item.Id);
                deny.Add(item.Id);
            }
        }
        // An empty whitelist switches Auto Mine back to blacklist mode.
        // Blocking its final member must not re-enable unrelated items.
        if (!permit && exclusive && allow.Count == 0)
            foreach (var item in catalog) deny.Add(item.Id);
        if (!OnGrowables) deny.UnionWith(ProtectedPosters);
        draft.Edited = true;
        bulkActions++;
        notice.text = $"{(permit ? "Allowed" : "Blocked")} {affected} items across all matching pages. Apply to save.";
        Paint();
    }

    void Change(Item item, bool isAllow)
    {
        if (item == null || draft == null || pendingSave != null) return;
        var list = isAllow ? allow : deny;
        var opposite = isAllow ? deny : allow;
        // Let players remove an obsolete allow entry without ever enabling a protected item.
        if (IsProtected(item.Id))
        {
            if (isAllow && allow.Remove(item.Id))
            {
                draft.Edited = true;
                Paint();
            }
            return;
        }
        if (!list.Remove(item.Id))
        {
            list.Add(item.Id);
            if (opposite.Remove(item.Id) && !isAllow && allow.Count == 0)
                foreach (var entry in catalog) deny.Add(entry.Id);
        }
        draft.Edited = true;
        Paint();
    }

    void Paint()
    {
        if (draft == null) return;
        int editable = matches.Count(item => !IsProtected(item.Id));
        bool canEdit = pendingSave == null;
        worldTab.interactable = growablesTab.interactable = canEdit;
        worldTab.image.color = OnGrowables ? theme.Field : theme.Accent;
        growablesTab.image.color = OnGrowables ? theme.Accent : theme.Field;
        worldTab.GetComponentInChildren<Text>().text = world.Edited ? "World *" : "World";
        growablesTab.GetComponentInChildren<Text>().text = growables.Edited ? "Growables *" : "Growables";
        growablesToggle.gameObject.SetActive(OnGrowables);
        growablesToggle.interactable = OnGrowables && canEdit;
        growablesToggle.image.color = draft.Enabled ? theme.Accent : theme.Field;
        growablesToggle.GetComponentInChildren<Text>(true).text = draft.Enabled ? "Growable pickup ON" : "Growable pickup OFF";
        allowAll.interactable = blockAll.interactable = editable > 0 && canEdit;
        string source = OnGrowables ? "Eligible wild growables. Farm crops stay with the plot." : "Loose items and ores. Posters stay protected.";
        summary.text = source + "\n" + (allow.Count == 0 ? "Blacklist active" : "Whitelist only") +
            $"   ·   Bulk actions affect {editable} matching items. Apply saves this tab.";
        for (int i = 0; i < rows.Length; i++)
        {
            var row = rows[i];
            int index = page * PageSize + i;
            if (index >= matches.Count)
            {
                row.Item = null;
                row.Root.SetActive(false);
                continue;
            }
            var item = row.Item = matches[index];
            bool guarded = IsProtected(item.Id);
            row.Root.SetActive(true);
            row.Name.text = item.Name == item.Id ? item.Id : item.Name + "  [" + item.Id + "]";
            bool listed = allow.Contains(item.Id);
            PaintChoice(row.Allow, guarded ? listed ? "Remove" : "—" : "Allow", !guarded && listed,
                canEdit && (!guarded || listed), theme.Accent);
            PaintChoice(row.Deny, guarded ? "Protected" : "Block", guarded || deny.Contains(item.Id), canEdit && !guarded, theme.Warning);
        }
        pageText.text = matches.Count == 0 ? "No matching items" :
            $"Page {page + 1} of {(matches.Count + PageSize - 1) / PageSize} · {matches.Count} items";
        previous.interactable = page > 0;
        next.interactable = (page + 1) * PageSize < matches.Count;
        apply.interactable = canEdit;
        applyLabel.text = pendingSave != null ? "Saving…" : draft.SaveFailed ? "Retry" : "Apply";
    }

    void PaintChoice(Button button, string label, bool marked, bool editable, Color active)
    {
        button.GetComponentInChildren<Text>().text = marked && editable ? "✓ " + label : label;
        button.image.color = marked ? active : theme.Panel;
        button.interactable = editable;
    }

    void Apply()
    {
        if (draft == null || pendingSave != null) return;
        if (draft.HasExternalEdits())
        {
            conflicts++;
            log.LogWarning($"Auto Mine Filters detected external config edits. tab={draft.Name} conflicts={conflicts}");
            notice.text = "Settings changed elsewhere. Cancel and reopen before applying.";
            apply.interactable = false;
            return;
        }
        if (!OnGrowables) deny.UnionWith(ProtectedPosters);
        string newAllow = string.Join(",", allow.OrderBy(id => id, StringComparer.Ordinal));
        string newDeny = string.Join(",", deny.OrderBy(id => id, StringComparer.Ordinal));
        var config = draft.AllowEntry.ConfigFile;
        bool autoSave = config.SaveOnConfigSet;
        config.SaveOnConfigSet = false;
        try
        {
            draft.AllowEntry.Value = newAllow;
            draft.DenyEntry.Value = newDeny;
            if (draft.EnabledEntry != null) draft.EnabledEntry.Value = draft.Enabled;
            draft.ReadEntries();
        }
        finally { config.SaveOnConfigSet = autoSave; }
        applied++;
        savingTab = draft;
        notice.text = $"Saving {draft.Name} filters…";
        pendingSave = Task.Run((Action)config.Save);
        Paint();
    }

    void CheckSave()
    {
        var save = pendingSave;
        if (save == null || !save.IsCompleted) return;
        pendingSave = null;
        var tab = savingTab;
        savingTab = null;
        tab.SaveFailed = save.Status != TaskStatus.RanToCompletion;
        if (tab.SaveFailed)
        {
            failures++;
            log.LogError($"Auto Mine Filters save failed. tab={tab.Name} failures={failures} error={save.Exception}");
            if (notice && draft == tab) notice.text = $"{tab.Name} settings are active for this session. Retry to save them.";
        }
        else
        {
            saved++;
            log.LogInfo($"Auto Mine Filters saved. tab={tab.Name} opened={opened} applied={applied} saved={saved} " +
                $"whitelist={tab.Allow.Count} blacklist={tab.Deny.Count} growablesEnabled={GrowthEnabled} " +
                $"conflicts={conflicts} failures={failures} bulk={bulkActions}");
            if (notice && draft == tab) notice.text = $"{tab.Name} filters saved.";
        }
        if (modal && modal.activeSelf) Paint();
    }

    Image MakeImage(Transform parent, string name, Color color)
    {
        var element = new GameObject(name, typeof(RectTransform), typeof(CanvasRenderer), typeof(Image));
        element.transform.SetParent(parent, false);
        var image = element.GetComponent<Image>();
        image.color = color;
        return image;
    }

    Text MakeText(Transform parent, string contents, float x, float y, float w, float h, int size,
        TextAnchor anchor = TextAnchor.MiddleLeft)
    {
        var element = new GameObject("Text", typeof(RectTransform), typeof(CanvasRenderer), typeof(Text));
        element.transform.SetParent(parent, false);
        var text = element.GetComponent<Text>();
        Position(text.rectTransform, new Vector2(.5f, .5f), x, y, w, h);
        text.text = contents;
        text.font = theme.Font;
        text.fontSize = size;
        text.color = theme.Text;
        text.alignment = anchor;
        text.raycastTarget = false;
        return text;
    }

    Button MakeButton(Transform parent, string label, float x, float y, float w, float h, Action clicked)
    {
        var image = MakeImage(parent, label, theme.Accent);
        Position(image.rectTransform, new Vector2(.5f, .5f), x, y, w, h);
        var button = image.gameObject.AddComponent<Button>();
        button.targetGraphic = image;
        theme.StyleButton(button);
        button.onClick.AddListener(() => clicked());
        MakeText(image.transform, label, 0, 0, w - 4, h, 15, TextAnchor.MiddleCenter);
        return button;
    }

    static void Position(RectTransform rect, Vector2 anchor, float x, float y, float w, float h)
    {
        rect.anchorMin = rect.anchorMax = anchor;
        rect.pivot = new Vector2(.5f, .5f);
        rect.anchoredPosition = new Vector2(x, y);
        rect.sizeDelta = new Vector2(w, h);
    }

    sealed class Item
    {
        internal readonly string Id, Name;
        internal readonly Kind Type;
        internal Item(string id, string name, Kind type = Kind.Other) { Id = id; Name = name; Type = type; }
    }

    sealed class Row
    {
        internal GameObject Root;
        internal Text Name;
        internal Button Allow, Deny;
        internal Item Item;
    }

    sealed class Tab
    {
        internal readonly string Name;
        internal readonly ConfigEntry<string> AllowEntry, DenyEntry;
        internal readonly ConfigEntry<bool> EnabledEntry;
        internal readonly HashSet<string> Allow = new HashSet<string>(StringComparer.Ordinal);
        internal readonly HashSet<string> Deny = new HashSet<string>(StringComparer.Ordinal);
        internal bool Enabled, SaveFailed, Edited;

        string startedAllow, startedDeny;
        bool startedEnabled;

        internal Tab(string name, ConfigEntry<string> allow, ConfigEntry<string> deny, ConfigEntry<bool> enabled = null)
        {
            Name = name;
            AllowEntry = allow;
            DenyEntry = deny;
            EnabledEntry = enabled;
        }

        internal void ReadEntries()
        {
            startedAllow = AllowEntry.Value;
            startedDeny = DenyEntry.Value;
            ReadList(startedAllow, Allow);
            ReadList(startedDeny, Deny);
            startedEnabled = Enabled = EnabledEntry?.Value ?? false;
            Edited = false;
        }

        internal bool HasExternalEdits() => AllowEntry.Value != startedAllow || DenyEntry.Value != startedDeny ||
            EnabledEntry != null && EnabledEntry.Value != startedEnabled;
    }
}
