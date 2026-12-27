# PlanetCrafter Player Sync 0.7.3

Use this plugin with desktop 0.7.3. To record local test sessions, set `Enabled = true` under `[Research]` in `BepInEx/config/local.planetcrafter.playersync.cfg` before starting the game. The default is off. Look for recordings in `PlayerSync/Research` under the game's local save directory.

Get the matching [Windows or Linux desktop](https://www.nexusmods.com/planetcrafter/mods/338?tab=files) on both computers. Import one copy of the bundled bridge into the active profile with BepInEx 5 and ModConfMenu. Restart Planet Crafter after switching builds. Steam invitations are experimental. See START HERE.txt in the desktop ZIP for the session and reporting controls.

## Reference for the public 0.5.2 bridge

Use **Report a bug** in F7 to review captured errors or write a new report. Use **Request a repair** to ask for a fix. Review manual drafts and any attachments in the Player Sync desktop app before sending.

## Changes in 0.5.2

Unity error previews now look past engine wrappers for a more useful method name. The desktop includes an optional extension for named Vortex profiles.

## Get started

1. Install [ModConfMenu](https://www.nexusmods.com/planetcrafter/mods/300) with action contract 1 in your active BepInEx profile. It is available separately on Nexus Mods.
2. Import the supplied 0.5.2 archive for your manager. Check that there is only one Player Sync DLL in this installation.
3. Open the [0.5.2 desktop app](https://github.com/supere989/planetcrafter-player-sync/releases/tag/v0.5.2). Select your manager in Overview and create or select a profile.
4. Launch modded. Open **F7 → PlanetCrafter Player Sync → Report a bug**. Check the errors you want to share or choose **Select all**, then **Send selected**. Unconfirmed errors stay local for retry.
5. For a manual report or repair request, describe the issue and choose the evidence to save locally. Open **Reports** in the desktop app to review and send the draft.

Use a single manager-controlled copy in the active profile. If you previously copied `PlayerSyncPlugin.dll` by hand, remove that copy before enabling the managed package. To uninstall the add-on, close the game and disable or remove it through your mod manager.

## Play with a Steam friend

Choose Host on one PC and Guest on the other. Click **Play** on both computers to compare mod IDs, versions and checksums automatically once Steam sees both players in Planet Crafter. When several friends are playing, select your partner. Use the game’s usual invitation to join the world. Choose Solo to skip pairing.

The Play button does not share diagnostic reports. Use Steam Friends support separately if you want to troubleshoot a problem together.

## Steam Friends support

Use the [0.5.2 desktop](https://github.com/supere989/planetcrafter-player-sync/releases/tag/v0.5.2) and bridge on both PCs. Launch the game through Steam and enable **F7 → PlanetCrafter Player Sync → Steam Friends support**. In the desktop app, choose a friend playing Planet Crafter and request a session. Check the name and permissions before accepting. No world needs to be open.

Acceptance exchanges plugin identifiers, versions when known, checksums and recent error categories. Live updates and the encrypted crash relay are separate choices. Only select and send attachments you have reviewed. End the session from the desktop or F7 when you finish.

## Multiplayer compatibility

Install the same Player Sync 0.5.2 build on both computers. Open **F7 → PlanetCrafter Player Sync → Session compatibility** to configure the host's requirements or opt into sharing a guest manifest. A managed host rejects guests who cannot provide a matching manifest. Keep strict parity off if guests can use extra cosmetic mods.

The guest sends plugin IDs, versions, file fingerprints and selected settings fingerprints directly to the host. After a refused join, review the differences locally. Install missing mods through your usual manager. Keep a single copy of each plugin, restart the game after DLL replacements and retry the invite.

## When an error appears

The five-second prompt saves a local draft by default. Enable **F7 → PlanetCrafter Player Sync → Reporting → AutoReportErrors** with **EnableErrorPopup** on to send new errors after the countdown. Like **Submit report**, this shares only the displayed source and redacted summary through your connected desktop with playersync.active-iq.com. **Log locally for later report** saves a draft instead. **Cancel** or **X** dismisses the prompt. Existing drafts stay local. Check Reports before resending if delivery was uncertain.

## Key bindings

Open **F7 → PlanetCrafter Player Sync → Key bindings**. Search by mod, action or control. Check the context before changing a binding. For example, middle mouse can copy a building in the world and move a stack in an inventory. Change a configurable key in the owning mod's settings.

The local desktop **Key bindings** view reads the last inventory from the game. It covers recognized bindings and selected built-in mod actions. Other hardcoded controls and the game's own input settings may be absent.

## Collision guards

Open **F7 → PlanetCrafter Player Sync → View collision guards** to check the decisions in this session. The switches under **Collision guards** default to on. Turn off an individual switch to restore the original behavior of both mods. The guards leave the other mods' settings and files in place.

| Switch | Supported combination | What happens during an overlap |
|---|---|---|
| PreferInventoryStackingCraft | Craft From Containers 0.7.2 and Inventory Stacking 2.0.7 | Inventory Stacking handles remote ingredient checks and consumption when remote crafting is enabled. Craft From Containers keeps its building checks and Home toggle. The active provider's range applies. |
| PreferQuickStashHotkey | Quick Store 0.7.3 and Quick Stash Nearby 1.0.0 | Quick Stash Nearby handles the shared key. Assign different keys to use both. Other calls to Quick Store are unaffected. |
| PreferDeathBeaconChord | Death Beacon 1.4.0 and Inventory Stacking 2.0.7 | With the defaults, Left Shift+X dismisses markers without triggering quick transfer. Plain X and controller input still work. |
| PreferAutoMineManualC | AutoMine 0.8.6 and Inventory Stacking 2.0.7 | When C runs a manual mining check, use Left Ctrl to descend in noclip mode. |
| PreserveSmallGridLayout | Storage Customization 0.7.2 and Inventory Stacking 2.0.7 | For inventories of up to 35 slots, the display uses the default icon scale when Stacking would reset it. Larger inventories retain the configured scale. Capacity and scrolling remain available. |

These rules cover specific versions and features. After a mod update, check the F7 status and BepInEx log before relying on the guards. A skipped rule leaves the original callbacks in place. Restart after replacing an already loaded DLL.

## Source and support

[Source and setup guide](https://github.com/supere989/planetcrafter-player-sync) · [Public repair catalog](https://playersync.active-iq.com/)
