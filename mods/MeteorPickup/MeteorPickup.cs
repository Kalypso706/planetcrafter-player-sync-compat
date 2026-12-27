using System;
using System.Collections.Generic;
using BepInEx;
using BepInEx.Configuration;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using UnityEngine;

[BepInPlugin("local.planetcrafter.meteorpickup", "Meteor Pickup", "1.0.1")]
[BepInDependency("aedenthorn.AutoMine")]
[HarmonyPatch]
public sealed class MeteorPickup : BaseUnityPlugin
{
    static ManualLogSource log;
    static readonly List<GroupNetworkContainer> drops = new List<GroupNetworkContainer>();
    static int marked, scans, attempts, retired, errors;

    void Awake()
    {
        if (!BepInEx.Bootstrap.Chainloader.PluginInfos.TryGetValue("aedenthorn.AutoMine", out var dep0) ||
            !dep0.Instance || dep0.Metadata.Version.ToString() != "0.8.6")
        {
            Logger.LogInfo("Inactive. Requires aedenthorn.AutoMine 0.8.6.");
            enabled = false;
            return;
        }
        log = Logger;
        new Harmony("local.planetcrafter.meteorpickup").PatchAll(typeof(MeteorPickup).Assembly);
        log.LogInfo("Ready: timed impact drops on AutoMine scans");
    }

    // In 2.210 only impact debris sets a positive despawn time, sent as snapToGround
    // to the nearest owner. The host may see both send and receive for one drop.
    [HarmonyPostfix, HarmonyPatch(typeof(GroupNetworkContainer), "StartAndStopPhysicsAfterDelayClientRpc")]
    static void Track(GroupNetworkContainer __instance, bool snapToGround)
    {
        if (!snapToGround || !__instance || !__instance.IsSpawned || !__instance.IsOwner) return;
        if (drops.Count >= 128) Prune();
        if (drops.Contains(__instance)) return;
        drops.Add(__instance);
        marked++;
    }

    static void Prune()
    {
        // StopPhysics returns ownership to the server even when the item is still nearby.
        retired += drops.RemoveAll(d => !d || !d.IsSpawned);
    }

    static bool Allowed(string id, string target, string allow, string deny)
    {
        if (target != null && id != target) return false;
        if (allow.Length > 0) return Array.IndexOf(allow.Split(','), id) >= 0;
        return deny.Length == 0 || Array.IndexOf(deny.Split(','), id) < 0;
    }

    [HarmonyPostfix, HarmonyPatch(typeof(AutoMine.BepInExPlugin), "CheckForNearbyMinables")]
    static void Scan(ConfigEntry<bool> ___modEnabled, ConfigEntry<bool> ___includeGrabbables,
        ConfigEntry<float> ___maxRange, ConfigEntry<string> ___allowList,
        ConfigEntry<string> ___disallowList, string ___specifiedID)
    {
        if (drops.Count == 0) return;
        try
        {
            Prune();
            if (!___modEnabled.Value || ___includeGrabbables.Value) return;
            var windows = Managers.GetManager<WindowsHandler>();
            var players = Managers.GetManager<PlayersManager>();
            if (!windows || windows.GetHasUiOpen() || !players) return;
            var player = players.GetActivePlayerController();
            if (!player || !player.GetPlayerBackpack()) return;
            var bag = player.GetPlayerBackpack().GetInventory();
            if (bag == null) return;
            int sent = 0;
            scans++;
            foreach (var drop in drops.ToArray())
            {
                if (bag.IsFull() || sent >= 8) break;
                if (!drop || !drop.IsSpawned) continue;
                if (Vector3.Distance(player.transform.position, drop.transform.position) > ___maxRange.Value) continue;
                var group = drop.GetGroup();
                if (group == null || !Allowed(group.GetId(), ___specifiedID, ___allowList.Value, ___disallowList.Value)) continue;
                var grab = drop.GetComponentInChildren<ActionGrabable>();
                if (!grab || !grab.GetCanGrab() || grab.checkInventoryEmptyBeforeGrab) continue;
                // Let the original player action check ownership locks and handle inventory RPCs.
                grab.OnAction();
                attempts++;
                sent++;
                // Rotate pending drops so a delayed or locked one cannot starve the rest.
                if (drops.Remove(drop)) drops.Add(drop);
            }
            log.LogInfo($"scans={scans} marked={marked} pending={drops.Count} attempted={attempts} retired={retired} errors={errors}");
        }
        catch (Exception e)
        {
            errors++;
            log.LogError($"Scan failed ({errors}): {e}");
        }
    }
}
