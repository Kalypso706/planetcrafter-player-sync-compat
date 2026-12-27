# Mod Manager in Player Sync

## Missing mods on a Steam invitation

If Player Sync lists missing packages, choose **Get missing mods** when available. Otherwise choose **Check Downloads** to search this computer or **Choose ZIP** to select an original archive. Use the linked publisher page for releases that require a local download. A matching filename alone is insufficient. Player Sync verifies the archive and the files required by the host before using them in the temporary profile.

ModConfMenu file revision 9 includes a patcher, an add-on and the menu assets. Its in-game version can differ from the Nexus file revision. Keep HUD Metrics separate for this release. If the guest game already closed after a failed attempt, request a fresh Steam invitation once the package list clears.

To host, choose your Planet Crafter profile in the mod manager, confirm the selection in Player Sync and use **Host a session**. Guests can [join through Steam](../README.md#joining). The **Play profile** action in Mods launches an isolated copy. That copy cannot host Steam invitations.

Close Planet Crafter, select your installation and open **Mods**. Choose **Prepare editable profile**. Player Sync uses a private copy so you can make changes without redeploying your original profile. Use **Play profile** inside this window to run the copy. Starting the game from a different mod manager can load a different profile.

## Choose the mods to load

- **Install ZIP** lets you review a local archive before installing it. Check the plugin, included files and SHA-256. Only install code you trust. Matching the reviewed archive establishes which bytes you selected. Publisher verification requires independent release evidence.
- **Disable** keeps a package available to enable again. **Remove** takes it out of this profile. Neither action uninstalls it from the source manager.
- Keep the loader, Player Sync, ModConfMenu and required dependencies available. If an operation would break a required relationship, review the affected plugins before retrying.

## Change a shortcut or resolve a conflict

1. Use **Configuration** to edit individual mod preferences. New plugins may create their settings on first launch. Quit the game and choose **Refresh** to read them.
2. Under **Key bindings**, use **Needs review** to inspect overlapping shortcuts. Check when each action runs. Change one editable binding, save it, then check the list again. A binding with uncertain context can need review even if it has no duplicate.
3. Under **Conflict guards**, choose which supported combinations Player Sync should coordinate. A switch records your preference. The loaded mods and their versions determine whether that rule can run. Use **ModConfMenu → PlanetCrafter Player Sync → View collision guards** to check the active rules.

ARCHITECT 1.6.2 flags Freehand Placement 1.0.1 as incompatible. Freehand can override grid snapping even when the two mods have different shortcuts. To avoid this interaction, disable Freehand in **Mods** before launch. Player Sync leaves that choice to you.

If you keep both mods and they share Left Alt or the left shoulder button, change Freehand's **HoldKey** for the keyboard or use **Pause → ARCHITECT Settings → Structured Deployment → Activate** for either device. Refresh **Key bindings** in ModConfMenu. Separating the shortcuts stops simultaneous activation. The grid snapping warning still applies. Desktop defaults are labeled when saved bindings are unavailable. The reviewed ARCHITECT build's personal key map follows your managed profile across revisions and stays out of shared packages.

## Review a repair

Open **Repair preview** for the target role. Player Sync checks the enabled mod files against the catalog. A different build with the same version can be ineligible. The preview is provisional until the bridge verifies the loaded game and mod kit.

During play, **Repairs** shows the current status and recent activity. **Armed** means the repair is available. Check its intervention count to see whether it has acted. **ModConfMenu → PlanetCrafter Player Sync → View collision guards** lets you pause or resume a supported repair for this world. A guest with pending inventory callbacks must wait for those replies to finish before pausing that guard. The [remote help guide](../README.md#live-repairs-and-remote-help) explains how a host can review a helper's proposed change.

## Continue in the game

Open **ModConfMenu** with its assigned shortcut (F7 by default), choose the mod and edit its settings. For example, open AutoMine to change periodic mining. The game and desktop use the same profile files. After playing, quit the game and refresh **Mods** to see what changed. If the desktop detects a stale edit, refresh and review the new value before saving again.

Some plugins only read settings at startup. ModConfMenu may stop a plugin immediately and mark it for restart when you re-enable it. Follow its restart message. Use the desktop with the game closed for package installation and removal. The [ModConfMenu guide](../deploy/manager/README.md) covers the status panels and supported guards.
