using System;
using System.Globalization;
using System.Reflection;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine;
using UnityEngine.EventSystems;
using UnityEngine.UI;
using Object = UnityEngine.Object;

// Logistics item selection -> checked inventory and group -> Storage Limits async save.
// Native logistics continues to own selection, removal and task scheduling.
internal sealed class LogisticQuantityWindow
{
    private static readonly Vector2 Center = new Vector2(.5f, .5f);
    private static FieldInfo inventoryField;
    private static ManualLogSource log;
    private static Request queued;
    private static LogisticQuantityWindow active;
    private static long opened, saved, refused, failed, stale, cancelled;

    private readonly Request request;
    private readonly bool editsDemand, editsSupply;
    private ModTheme theme;
    private GameObject canvasRoot;
    private CanvasGroup inputShield;
    private InputField maximum, reserve, batch;
    private Text status, currentCount;
    private Button apply, clear;
    private bool busy, countDirty;
    private float nextCount;

    private LogisticQuantityWindow(Request request)
    {
        this.request = request;
        editsDemand = !request.Supply;
        editsSupply = request.Supply || IsExchange(request.Inventory);
    }

    internal static bool IsEditingQuantity =>
        active != null && ((active.maximum && active.maximum.isFocused) ||
            (active.reserve && active.reserve.isFocused) || (active.batch && active.batch.isFocused));

    internal static void Bind(Harmony harmony, ManualLogSource logger)
    {
        log = logger;
        inventoryField = AccessTools.DeclaredField(typeof(LogisticSelector), "_inventory");
        if (inventoryField?.FieldType != typeof(Inventory))
        {
            inventoryField = null;
            logger.LogWarning("Logistics quantities unavailable. The selector inventory field changed.");
            return;
        }

        try
        {
            var type = typeof(LogisticSelector);
            MethodInfo lists = AccessTools.DeclaredMethod(type, "SetListsDisplay", Type.EmptyTypes);
            MethodInfo demand = AccessTools.DeclaredMethod(type, "OnGroupDemandSelected", new[] { typeof(Group) });
            MethodInfo supply = AccessTools.DeclaredMethod(type, "OnGroupSupplySelected", new[] { typeof(Group) });
            MethodInfo close = AccessTools.DeclaredMethod(type, nameof(LogisticSelector.OnCloseLogisticSelector), Type.EmptyTypes);
            MethodInfo priority = AccessTools.DeclaredMethod(type, nameof(LogisticSelector.OnChangePriority), new[] { typeof(int) });
            if (lists == null || demand == null || supply == null || close == null || priority == null)
                throw new MissingMethodException("Logistics selector methods changed.");

            harmony.Patch(lists, postfix: Hook(nameof(AfterLists)));
            harmony.Patch(demand, postfix: Hook(nameof(AfterDemand)));
            harmony.Patch(supply, postfix: Hook(nameof(AfterSupply)));
            harmony.Patch(close, prefix: Hook(nameof(BeforeClose)));
            harmony.Patch(priority, prefix: Hook(nameof(BeforePriority)));
            logger.LogInfo("Per-item Logistics quantities are available on supported host inventories.");
        }
        catch (Exception error)
        {
            // Any hooks already present remain inert when the inventory binding is cleared.
            inventoryField = null;
            logger.LogWarning("Logistics quantities could not bind. " + error.GetType().Name);
        }
    }

    private static HarmonyMethod Hook(string name) => new HarmonyMethod(typeof(LogisticQuantityWindow), name);

    private static Inventory CurrentInventory(LogisticSelector selector) =>
        selector && inventoryField != null ? inventoryField.GetValue(selector) as Inventory : null;

    private static void AfterLists(LogisticSelector __instance)
    {
        Inventory inventory = CurrentInventory(__instance);
        if (inventory == null || !IsHost()) return;
        try
        {
            Attach(__instance, inventory, __instance.groupListDemand, false);
            Attach(__instance, inventory, __instance.groupListSupply, true);
        }
        catch (Exception error)
        {
            Fault("item controls", error);
        }
    }

    private static void Attach(LogisticSelector selector, Inventory inventory, GroupList list, bool supply)
    {
        if (!list || list.GroupDisplayers.Count == 0) return;
        Group first = list.GroupDisplayers[0]?.Group;
        if (first == null || !StorageLimits.TryGetItemQuantities(inventory, first, out _, out _, out _)) return;

        // Grid icons are freshly built by SetListsDisplay. Native right-click removal
        // is on the EventTrigger, while mouse and controller activation use Button.
        Font font = null;
        foreach (GroupDisplayer icon in list.GroupDisplayers)
        {
            if (!icon || !icon.button || icon.Group == null || icon.transform.Find("Storage Quantity Badge")) continue;
            var itemRequest = new Request(selector, inventory, icon.Group, supply, icon.button);
            icon.button.onClick.AddListener(() => Queue(itemRequest));
            if (!font) font = Resources.GetBuiltinResource<Font>("LegacyRuntime.ttf");
            var badge = MakeImage(icon.transform, "Storage Quantity Badge", new Color32(24, 64, 73, 244));
            badge.raycastTarget = false;
            Place(badge.rectTransform, new Vector2(1f, 0f), -12f, 8f, 24f, 14f);
            var label = MakeText(badge.transform, font, new Color32(246, 252, 252, 255), "Qty", 0, 0, 24, 14, 10);
            label.alignment = TextAnchor.MiddleCenter;
        }
    }

    private static void AfterDemand(LogisticSelector __instance, Group __0) =>
        Queue(new Request(__instance, CurrentInventory(__instance), __0, false, null));

    private static void AfterSupply(LogisticSelector __instance, Group __0) =>
        Queue(new Request(__instance, CurrentInventory(__instance), __0, true, null));

    private static void Queue(Request request)
    {
        if (active == null && IsCurrentSelector(request) && IsHost() && request.Item != null)
            queued = request;
    }

    private static void BeforeClose(LogisticSelector __instance)
    {
        if (queued?.Selector == __instance) queued = null;
        if (active?.request.Selector == __instance) Close(false);
    }

    private static bool BeforePriority(LogisticSelector __instance) => active?.request.Selector != __instance;

    internal static void Tick()
    {
        try
        {
            if (active != null)
            {
                if (!IsCurrentSelector(active.request) || !IsHost())
                {
                    ++stale;
                    Close(false);
                }
                else
                {
                    active.RefreshCount();
                }
                return;
            }

            Request request = queued;
            queued = null;
            if (request == null || !IsCurrentSelector(request) || !IsHost()) return;
            // Opening on the next update lets the native picker close first.
            // Native accessibility multi-selection keeps its picker open.
            if ((request.Selector.groupSelectorDemand && request.Selector.groupSelectorDemand.IsListOpened) ||
                (request.Selector.groupSelectorSupply && request.Selector.groupSelectorSupply.IsListOpened))
                return;
            if (!StillSelected(request) ||
                !StorageLimits.TryGetItemQuantities(request.Inventory, request.Item, out int? max, out int? keep, out int? send))
            {
                ++refused;
                Report("quantity editor refused");
                return;
            }
            active = new LogisticQuantityWindow(request);
            active.Open(max, keep, send);
            ++opened;
        }
        catch (Exception error)
        {
            Fault("quantity editor", error);
            Close(false);
        }
    }

    private void Open(int? max, int? keep, int? send)
    {
        theme = ModTheme.Capture(request.Selector);
        GameObject window = request.Selector.windowLogistic;
        inputShield = window.AddComponent<CanvasGroup>();
        inputShield.interactable = false;
        inputShield.blocksRaycasts = false;

        canvasRoot = new GameObject("Logistics Quantities", typeof(RectTransform), typeof(Canvas),
            typeof(CanvasScaler), typeof(GraphicRaycaster));
        var canvas = canvasRoot.GetComponent<Canvas>();
        canvas.renderMode = RenderMode.ScreenSpaceOverlay;
        canvas.sortingOrder = 1001;
        var scaler = canvasRoot.GetComponent<CanvasScaler>();
        scaler.uiScaleMode = CanvasScaler.ScaleMode.ScaleWithScreenSize;
        scaler.referenceResolution = new Vector2(1280, 720);
        scaler.screenMatchMode = CanvasScaler.ScreenMatchMode.Expand;

        var backdrop = MakeImage(canvasRoot.transform, "Backdrop", new Color(0, 0, 0, .72f));
        backdrop.rectTransform.anchorMin = Vector2.zero;
        backdrop.rectTransform.anchorMax = Vector2.one;
        backdrop.rectTransform.offsetMin = backdrop.rectTransform.offsetMax = Vector2.zero;
        var panel = MakeImage(backdrop.transform, "Item quantities", theme.Panel);
        Place(panel.rectTransform, Center, 0, 0, 624, 372);
        Transform body = panel.transform;
        string type = editsDemand ? "Demand" : "Supply";
        var title = Label(body, type + " quantities", -27, 153, 518, 36, 23);
        title.horizontalOverflow = HorizontalWrapMode.Wrap;
        title.verticalOverflow = VerticalWrapMode.Truncate;
        Button close = ActionButton(body, "×", 274, 154, 38, 34, () => Close(true));
        close.gameObject.name = "Close Logistics Quantities";
        var itemLabel = Label(body, Readable.GetGroupName(request.Item), -100, 112, 366, 30, 18);
        itemLabel.horizontalOverflow = HorizontalWrapMode.Wrap;
        itemLabel.verticalOverflow = VerticalWrapMode.Truncate;
        currentCount = Label(body, "", 182, 112, 206, 30, 15);
        currentCount.alignment = TextAnchor.MiddleRight;
        Label(body, "Whole items. Blank removes the rule.", 0, 79, 566, 25, 15).color = theme.Muted;

        float row = 37f;
        if (editsDemand)
        {
            maximum = QuantityField(body, "Demand maximum", "0 blocks new deliveries", row, max);
            row -= 51f;
        }
        if (editsSupply)
        {
            reserve = QuantityField(body, "Supply reserve", "Items kept in the source", row, keep);
            batch = QuantityField(body, "Supply batch limit", "Items sent per batch", row - 51f, send);
        }

        status = Label(body, "", 0, -113, 566, 26, 15);
        clear = ActionButton(body, "Clear fields", -220, -151, 124, 35, ClearFields);
        apply = ActionButton(body, "Apply", 221, -151, 124, 35, Save);
        if (GamepadConfig.Instance && GamepadConfig.Instance.GetIsUsingController())
            (maximum ? maximum : reserve).Select();
        request.Inventory.inventoryContentModified += InventoryChanged;
        countDirty = true;
        RefreshCount();
    }

    private InputField QuantityField(Transform parent, string name, string help, float y, int? value)
    {
        Label(parent, name, -107, y + 9, 352, 23, 18);
        Label(parent, help, -107, y - 12, 352, 20, 14).color = theme.Muted;
        var surface = MakeImage(parent, name + " input", theme.Field);
        Place(surface.rectTransform, Center, 197, y, 172, 36);
        var field = surface.gameObject.AddComponent<InputField>();
        field.targetGraphic = surface;
        field.textComponent = Label(surface.transform, "", 0, 0, 152, 30, 17);
        var hint = Label(surface.transform, "No rule", 0, 0, 152, 30, 16);
        hint.color = theme.Muted;
        field.placeholder = hint;
        field.contentType = InputField.ContentType.IntegerNumber;
        field.lineType = InputField.LineType.SingleLine;
        field.characterLimit = 10;
        field.SetTextWithoutNotify(value.HasValue ? value.Value.ToString(CultureInfo.InvariantCulture) : "");
        return field;
    }

    private void ClearFields()
    {
        if (maximum) maximum.text = "";
        if (reserve) reserve.text = "";
        if (batch) batch.text = "";
        status.text = "Select Apply to remove these rules.";
    }

    private void Save()
    {
        if (busy) return;
        if (!IsCurrentSelector(request) || !StillSelected(request))
        {
            ++stale;
            status.text = "The item selection changed. Close and reopen its settings.";
            Report("selection changed");
            return;
        }
        if (!StorageLimits.TryGetItemQuantities(request.Inventory, request.Item, out int? max, out int? keep, out int? send))
        {
            ++refused;
            status.text = "Storage Limits is unavailable.";
            Report("rule state unavailable");
            return;
        }
        if ((maximum && !ReadNumber(maximum, out max)) || (reserve && !ReadNumber(reserve, out keep)) ||
            (batch && !ReadNumber(batch, out send)))
        {
            status.text = "Enter a whole number from 0 to 2,147,483,647 or leave blank.";
            return;
        }
        if (!StorageLimits.TrySaveItemQuantities(request.Inventory, request.Item, max, keep, send, SaveFinished))
        {
            ++refused;
            status.text = "Could not apply. Wait for the current save and try again.";
            Report("save did not queue");
            return;
        }
        SetBusy(true);
        status.text = "Saving…";
    }

    private static bool ReadNumber(InputField field, out int? value)
    {
        string text = field.text.Trim();
        value = null;
        if (text.Length == 0) return true;
        if (!int.TryParse(text, NumberStyles.None, CultureInfo.InvariantCulture, out int parsed)) return false;
        value = parsed;
        return true;
    }

    private void SaveFinished(bool success)
    {
        if (success) ++saved;
        else ++failed;
        Report(success ? "rules saved" : "rule save failed");
        if (!ReferenceEquals(active, this)) return;
        SetBusy(false);
        status.text = success ? "Quantities saved." : "Could not save. Select Apply to retry.";
    }

    private void SetBusy(bool state)
    {
        busy = state;
        if (maximum) maximum.interactable = !state;
        if (reserve) reserve.interactable = !state;
        if (batch) batch.interactable = !state;
        apply.interactable = clear.interactable = !state;
    }

    private void InventoryChanged(WorldObject item, bool added) => countDirty = true;

    private void RefreshCount()
    {
        if (!countDirty || Time.unscaledTime < nextCount) return;
        countDirty = false;
        nextCount = Time.unscaledTime + .25f;
        var items = request.Inventory.GetInsideWorldObjects();
        int count = 0;
        foreach (WorldObject item in items)
            if (item?.GetGroup() == request.Item) ++count;
        currentCount.text = count.ToString(CultureInfo.CurrentCulture) + " in cargo";
    }

    private static bool IsHost()
    {
        var network = NetworkManager.Singleton;
        return network && network.IsListening && network.IsServer;
    }

    private static bool IsExchange(Inventory inventory)
    {
        WorldObject owner = inventory.GetLogisticEntity()?.GetWorldObject();
        var objects = WorldObjectsHandler.Instance;
        if (owner == null && objects) owner = objects.GetWorldObjectForInventory(inventory);
        return owner?.GetGroup()?.GetId() == "InterplanetaryExchangePlatform1";
    }

    private static bool IsCurrentSelector(Request request) =>
        request.Selector && request.Selector.windowLogistic && request.Selector.windowLogistic.activeInHierarchy &&
        request.Inventory != null && ReferenceEquals(CurrentInventory(request.Selector), request.Inventory);

    private static bool StillSelected(Request request)
    {
        var entity = request.Inventory.GetLogisticEntity();
        var groups = request.Supply ? entity?.GetSupplyGroups() : entity?.GetDemandGroups();
        if (groups == null) return false;
        foreach (Group group in groups)
            if (group == request.Item) return true;
        return false;
    }

    private static void Close(bool restoreFocus)
    {
        var editor = active;
        active = null;
        if (editor == null) return;
        editor.request.Inventory.inventoryContentModified -= editor.InventoryChanged;
        if (editor.inputShield)
        {
            editor.inputShield.interactable = true;
            editor.inputShield.blocksRaycasts = true;
            Object.Destroy(editor.inputShield);
        }
        if (editor.canvasRoot)
        {
            editor.canvasRoot.SetActive(false);
            Object.Destroy(editor.canvasRoot);
        }
        if (restoreFocus && IsCurrentSelector(editor.request))
        {
            var button = editor.request.ReturnFocus;
            if (button && button.isActiveAndEnabled && button.IsInteractable()) button.Select();
            else if (GamepadConfig.Instance) GamepadConfig.Instance.SelectCurrentDefault();
        }
        ++cancelled;
        Report("quantity editor closed");
    }

    internal static void Dispose()
    {
        queued = null;
        Close(false);
        inventoryField = null;
    }

    private static void Fault(string step, Exception error)
    {
        ++failed;
        log?.LogWarning("Logistics " + step + " failed. " + error.GetType().Name);
        Report("editor fault");
    }

    private static void Report(string outcome) =>
        log?.LogInfo($"Logistics quantities {outcome}. opened={opened} saved={saved} refused={refused} failed={failed} stale={stale} closed={cancelled}");

    private Text Label(Transform parent, string value, float x, float y, float width, float height, int size) =>
        MakeText(parent, theme.Font, theme.Text, value, x, y, width, height, size);

    private Button ActionButton(Transform parent, string value, float x, float y, float width, float height, Action clicked)
    {
        var image = MakeImage(parent, "Button " + value, theme.Accent);
        Place(image.rectTransform, Center, x, y, width, height);
        var button = image.gameObject.AddComponent<Button>();
        button.targetGraphic = image;
        theme.StyleButton(button);
        button.onClick.AddListener(() => clicked());
        Label(image.transform, value, 0, 0, width - 8, height, 16).alignment = TextAnchor.MiddleCenter;
        return button;
    }

    private static Image MakeImage(Transform parent, string name, Color color)
    {
        var node = new GameObject(name, typeof(RectTransform), typeof(CanvasRenderer), typeof(Image));
        node.transform.SetParent(parent, false);
        var image = node.GetComponent<Image>();
        image.color = color;
        return image;
    }

    private static Text MakeText(Transform parent, Font font, Color color, string value,
        float x, float y, float width, float height, int size)
    {
        var node = new GameObject("Label", typeof(RectTransform), typeof(CanvasRenderer), typeof(Text));
        node.transform.SetParent(parent, false);
        var label = node.GetComponent<Text>();
        Place(label.rectTransform, Center, x, y, width, height);
        label.font = font;
        label.color = color;
        label.text = value;
        label.fontSize = size;
        label.alignment = TextAnchor.MiddleLeft;
        label.raycastTarget = false;
        label.supportRichText = false;
        return label;
    }

    private static void Place(RectTransform box, Vector2 anchor, float x, float y, float width, float height)
    {
        box.anchorMin = box.anchorMax = anchor;
        box.pivot = Center;
        box.anchoredPosition = new Vector2(x, y);
        box.sizeDelta = new Vector2(width, height);
    }

    private sealed class Request
    {
        internal readonly LogisticSelector Selector;
        internal readonly Inventory Inventory;
        internal readonly Group Item;
        internal readonly bool Supply;
        internal readonly Button ReturnFocus;

        internal Request(LogisticSelector selector, Inventory inventory, Group item, bool supply, Button returnFocus)
        {
            Selector = selector;
            Inventory = inventory;
            Item = item;
            Supply = supply;
            ReturnFocus = returnFocus;
        }
    }
}
