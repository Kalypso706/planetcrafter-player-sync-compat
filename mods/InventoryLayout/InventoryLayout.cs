using System;
using BepInEx;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using HarmonyLib;
using SpaceCraft;
using UnityEngine;
using UnityEngine.UI;

[BepInPlugin(Id, "Inventory Layout", "1.0.3")]
[BepInDependency(Storage)]
[BepInDependency(Equipment, BepInDependency.DependencyFlags.SoftDependency)]
public sealed class InventoryLayout : BaseUnityPlugin
{
    const string Id = "local.planetcrafter.inventorylayout";
    const string Storage = "aedenthorn.StorageCustomization";
    const string Equipment = "deadinternet.planetcrafter.equipmentextend";

    static InventoryLayout instance;
    ConfigEntry<float> scale;
    ConfigEntry<bool> storageEnabled, equipmentEnabled;
    Harmony patch;
    int refreshes, applied, skipped, missingDrop, failures;
    int backpackSized;
    bool viewportCompatible = true;
    readonly BackpackViewport viewport = new BackpackViewport();

    void Awake()
    {
        var storage = Chainloader.PluginInfos[Storage];
        if (storage.Metadata.Version.ToString() != "0.7.2" ||
            !storage.Instance.Config.TryGetEntry("General", "Enabled", out storageEnabled) ||
            !storage.Instance.Config.TryGetEntry("Options", "IconScale", out scale))
        {
            Logger.LogWarning("Layout inactive. Expected Storage Customization 0.7.2 and its scale settings.");
            return;
        }

        var refresh = AccessTools.Method(typeof(InventoryDisplayer), "TrueRefreshContent");
        var postfix = new HarmonyMethod(typeof(InventoryLayout), nameof(Apply)) { priority = Priority.Last };
        if (Chainloader.PluginInfos.TryGetValue(Equipment, out var equipment))
        {
            if (equipment.Metadata.Version.ToString() == "2.0.2" &&
                equipment.Instance.Config.TryGetEntry("General", "Enabled", out equipmentEnabled))
            {
                postfix.priority = Priority.First;
                postfix.before = new[] { Equipment };
            }
            else
            {
                equipmentEnabled = null;
                viewportCompatible = false;
                Logger.LogWarning("Backpack scroll coordination inactive. Expected Equipment Extend 2.0.2.");
            }
        }

        instance = this;
        patch = new Harmony(Id);
        viewport.Configure(Logger, AccessTools.Field(typeof(InventoryDisplayer), "_inventory"));
        patch.Patch(refresh, prefix: new HarmonyMethod(typeof(InventoryLayout), nameof(BeforeRefresh)),
                    postfix: postfix);
        Logger.LogInfo(equipmentEnabled != null
            ? "Inventory refresh sizes slots before Equipment Extend checks the backpack. Storage Customization handles the deferred layout."
            : "Inventory refresh sizes slots before Storage Customization handles the deferred layout.");
    }

    static void BeforeRefresh(InventoryDisplayer __instance)
    {
        var plugin = instance;
        // CaptureOffset only visits previously verified backpack displays.
        if (plugin && plugin.viewportCompatible && __instance)
            plugin.viewport.CaptureOffset(__instance);
    }

    static void Apply(InventoryDisplayer __instance, Inventory ____inventory)
    {
        var plugin = instance;
        plugin.refreshes++;
        try
        {
            int size = ____inventory?.GetSize() ?? 0;
            float iconScale = plugin.scale.Value;
            if (!__instance || !LayoutGeometry.ShouldSize(plugin.storageEnabled.Value, iconScale, size))
            {
                if (__instance) plugin.viewport.StopTracking(__instance);
                plugin.skipped++;
                return;
            }

            var grid = __instance.GetComponentInChildren<GridLayoutGroup>();
            if (!grid || !(grid.transform is RectTransform rect) || rect.childCount == 0)
            {
                plugin.skipped++;
                return;
            }

            float cell = 100f * iconScale;
            int columns = LayoutGeometry.Columns(cell);
            float width = LayoutGeometry.Extent(columns, cell, grid.spacing.x);
            float height = LayoutGeometry.Extent(LayoutGeometry.Rows(rect.childCount, columns), cell, grid.spacing.y);
            float measuredHeight = height;
            bool backpack = plugin.equipmentEnabled?.Value == true && IsBackpack(____inventory);
            if (backpack)
            {
                // Give Equipment Extend the same usable width and full height it uses for its overflow test.
                if (grid.constraint == GridLayoutGroup.Constraint.Flexible)
                    width = LayoutGeometry.FlexibleWidth(width, grid.padding.horizontal);
                measuredHeight = Math.Max(height, LayoutGeometry.EquipmentHeight(
                    size, width, cell, grid.spacing.x, grid.spacing.y, grid.padding.horizontal,
                    grid.padding.vertical, (int)grid.constraint, grid.constraintCount));
            }

            grid.cellSize = new Vector2(cell, cell);
            rect.anchorMin = rect.anchorMax = new Vector2(.5f, .5f);
            rect.sizeDelta = new Vector2(width, measuredHeight);
            for (int i = 0; i < rect.childCount; i++)
            {
                var drop = rect.GetChild(i).Find("Drop") as RectTransform;
                if (!drop) { plugin.missingDrop++; continue; }
                drop.localScale = Vector3.one * 1.2f * iconScale;
                drop.pivot = new Vector2(1, 0);
            }

            plugin.applied++;
            if (plugin.viewportCompatible && (backpack || IsBackpack(____inventory)))
            {
                plugin.backpackSized++;
                plugin.viewport.Schedule(__instance, ____inventory, rect, height);
            }
        }
        catch (Exception ex)
        {
            if (++plugin.failures == 1)
                plugin.Logger.LogWarning("Early inventory sizing failed. The original layout still runs. " + ex);
        }
        finally
        {
            if (plugin.refreshes == 1 || plugin.refreshes % 100 == 0)
                plugin.Stats();
        }
    }

    internal static bool IsBackpack(Inventory inventory)
    {
        if (inventory == null) return false;
        var players = Managers.GetManager<PlayersManager>();
        var player = players ? players.GetActivePlayerController() : null;
        return player && player.GetPlayerBackpack().GetInventory() == inventory;
    }

    void LateUpdate()
    {
        viewport.Tick(storageEnabled?.Value == true, scale?.Value ?? 1f);
    }

    void Stats()
    {
        Logger.LogInfo($"refreshes={refreshes} sized={applied} skipped={skipped} missingDrop={missingDrop} " +
                       $"failures={failures} backpackSized={backpackSized}");
    }

    void OnDestroy()
    {
        if (patch == null) return;
        patch.UnpatchSelf();
        viewport.Stop();
        Stats();
        instance = null;
    }
}
