using System;
using BepInEx;
using BepInEx.Logging;
using HarmonyLib;
using SpaceCraft;
using UnityEngine;

[BepInPlugin("local.planetcrafter.launchclearance", "Launch Clearance", "1.0.0")]
[HarmonyPatch(typeof(CraftManager), "TryToCraftInWorld")]
public sealed class LaunchClearance : BaseUnityPlugin
{
    static ManualLogSource log;
    static int checks, blocked, failures, estimates;

    void Awake()
    {
        log = Logger;
        new Harmony("local.planetcrafter.launchclearance").PatchAll(typeof(LaunchClearance).Assembly);
        log.LogInfo("Ready: launch platform clearance before world craft");
    }

    // Transform each solid mesh's local bounding box into the proposed or live pose.
    // Particle effects extend far below the rocket and must not hold the pad closed.
    static Bounds Envelope(GameObject root, Vector3 position, Quaternion rotation, bool preview)
    {
        Bounds box = new Bounds(position, Vector3.zero);
        bool found = false;
        Matrix4x4 pose = preview
            ? Matrix4x4.TRS(position, rotation, root.transform.localScale) * root.transform.worldToLocalMatrix
            : Matrix4x4.identity;
        foreach (var renderer in root.GetComponentsInChildren<MeshRenderer>(true))
        {
            Bounds b = renderer.localBounds;
            if (b.size.sqrMagnitude < 0.0001f) continue;
            Matrix4x4 m = pose * renderer.transform.localToWorldMatrix;
            for (int n = 0; n < 8; ++n)
                box.Encapsulate(m.MultiplyPoint3x4(new Vector3(
                    (n & 1) == 0 ? b.min.x : b.max.x,
                    (n & 2) == 0 ? b.min.y : b.max.y,
                    (n & 4) == 0 ? b.min.z : b.max.z)));
            found = true;
        }
        if (!found)
        {
            estimates++;
            log.LogWarning("Missing rocket mesh bounds, using 5 x 40 x 5 m clearance");
            box = new Bounds(position, new Vector3(5, 40, 5));
        }
        return box;
    }

    static bool Occupied(ActionCrafter pad, GroupItem item)
    {
        Bounds space = default;
        bool prepared = false;
        foreach (var rocket in UnityEngine.Object.FindObjectsByType<MachineRocket>(FindObjectsSortMode.None))
        {
            // MachineRocket.Awake disables it until Ignite. Preserve unlit queues.
            if (!rocket || !rocket.isActiveAndEnabled) continue;
            if (!prepared)
            {
                space = Envelope(item.GetAssociatedGameObject(), pad.GetSpawnPosition(), pad.GetSpawnRotation(), true);
                space.Expand(2f); // one metre of margin on each face
                prepared = true;
            }
            if (space.Intersects(Envelope(rocket.gameObject, rocket.transform.position, rocket.transform.rotation, false)))
                return true;
        }
        return false;
    }

    [HarmonyPrefix]
    static bool Prefix(ActionCrafter sourceCrafter, GroupItem groupItem, ref bool __result)
    {
        if (!sourceCrafter || sourceCrafter.craftableIdentifier != DataConfig.CraftableIn.CraftRocket)
            return true;
        checks++;
        bool busy;
        try { busy = Occupied(sourceCrafter, groupItem); }
        catch (Exception e)
        {
            failures++;
            log.LogError("Cannot check clearance, holding craft: " + e);
            busy = true;
        }
        if (busy) blocked++;
        log.LogInfo($"busy={busy} checks={checks} held={blocked} failures={failures} estimates={estimates}");
        if (!busy) return true;
        __result = false;
        try
        {
            Managers.GetManager<BaseHudHandler>()?.DisplayCursorText("UI_craft_contains_object", 2f, "", "", true);
        }
        catch (Exception e) { log.LogWarning("Could not show occupied message: " + e); }
        return false;
    }
}
