# PlanetCrafter Player Sync

Monitor a Planet Crafter profile, request repairs from inside the game, and review signed community fixes while upstream authors work on releases.

**[Download Player Sync for Windows or Linux](https://github.com/supere989/planetcrafter-player-sync/releases/latest)** · [All releases](https://github.com/supere989/planetcrafter-player-sync/releases) · [Live catalogue](https://playersync.active-iq.com/) · [Signed package registry](https://github.com/supere989/planetcrafter-player-sync/tree/v0.6.1/registry/) · [Maintainer workflow](https://github.com/supere989/planetcrafter-player-sync/blob/v0.6.1/docs/upstream.md)

![Player Sync overview with a demonstration profile and synthetic test report](../../../docs/demo-overview.png)

Use a synthetic profile and sample events for public screenshots. Keep local profile names, paths and logs out of published examples.

## Get started

Choose **Full-Auto** for guided setup. Download [Windows x64](https://github.com/supere989/planetcrafter-player-sync/releases/download/v0.6.1/PlanetCrafter-Player-Sync-Full-Auto-0.6.1-windows-x64.zip) or [Linux x64](https://github.com/supere989/planetcrafter-player-sync/releases/download/v0.6.1/PlanetCrafter-Player-Sync-Full-Auto-0.6.1-linux-x64.zip). Each includes the desktop and matching F7 packages for offline setup. The [standard desktop and individual packages](https://github.com/supere989/planetcrafter-player-sync/releases/tag/v0.6.1) remain available. Quit the previous edition from the tray before switching.

1. Extract the entire **Windows x64** or **Linux x64** desktop ZIP. Start `player-sync.exe` or run `./player-sync` on Linux. Use an archive tool that preserves Linux executable permissions, such as `unzip`. Player Sync opens in its own desktop window. Closing the window keeps the monitor running in the system tray. Choose **Quit** in the tray to stop the monitor started by the app.
2. **Select manager.** In Overview, choose Vortex, r2modman or your other manager. For Vortex, deploy first. Player Sync checks Steam libraries and manager profiles. Pick the installation if several match. Use **Advanced settings** for a custom location.
3. **Create or select profile.** Choose **Create profile** to review the installed mods and give the list a private name, or select a saved profile. Review the target and confirm **Use this profile**.
4. **Sync with a friend.** Choose **Host** on one PC and **Guest** on the other. Choose **Solo** to play alone.
5. **Start game.** Click **Play** on both PCs. This authorizes a one-time comparison of installed mod identifiers, versions and checksums with one matching Steam friend once both games are running. If several friends are playing, select the intended friend. Resolve required differences in your manager, then use the game’s normal invitation to join a world.

### Optional profile transfer before launch

To share a profile before opening the game, select **Create pairing code**, review the list and send the code privately. Your friend selects **Enter pairing code**, then reviews the profile before saving or activating it. Anyone with the code can redeem it once within ten minutes. The desktop encrypts the list before upload. The list includes mod identifiers, roles, available versions, checksums and any source links you added. Check links for private information. It contains no DLLs, logs or private profile names.

### Resolve a launch warning

With the game closed, choose **Check setup** next to **Play**. This checks the active profile and launch requirements without starting the game. Follow the action shown under the warning. In Vortex, confirm the selected profile, enable the dependency and choose **Deploy Mods**. Select **Recheck setup** in Player Sync, then **Play** when ready. If the scan cannot verify a deployment, review the existing files before installing another copy.

### Sync required mods directly

Both players need desktop 0.6.0 or later. Close the game and finish any mod manager deployments first. Back up the guest's BepInEx folder before the first sync.

1. **Host** — Activate the desired profile. Under **Share a profile before launch**, select **Create pairing code**, review the list and choose **Create direct pairing code**. Send the entire D- code privately and keep Player Sync open. Share only builds you have permission to distribute.
2. **Guest** — Choose **Enter pairing code**, paste the D- code and select **Download from host and review**. The guest requests only missing or different required DLLs. Downloads stay in memory for up to 30 minutes from redemption. Quitting the monitor or starting a new direct session clears them.
3. Save and activate the received profile, then review the file changes. If needed, select **Guest** and **Sync to Host** on Overview. Choose **Back up and apply** to install. Verify the result before launching. A checksum match confirms file identity. Only install code from sources you trust.

The pairing service carries encrypted profile and connection data. DLLs travel directly over an encrypted WebRTC data channel. Both peers learn network addresses, Google STUN helps discover a route, and the host sees which builds the guest requests. Anyone with the code can redeem it once within ten minutes and request required DLLs. **Cancel code** stops pending sharing. Closing the dialog alone leaves it active.

Some networks block direct UDP connections. For an offline transfer, use **Prepare host bundle**, share the ZIP privately and select its folder under **Guest** → **Sync to Host**. The guest also needs the matching active profile. Use **Create profile-only code** to share just the list.

Sync changes deployed managed DLLs directly. It leaves extra, optional and host-only files alone. Install assets and other package dependencies through your manager. Linked guest files may require manager intervention, and a later deployment can undo changes. The app attempts rollback on failure. For interrupted installs, inspect the backup folder under BepInEx and its `changes.json` before restoring files.

### Get help with setup

Both players need desktop 0.5.4 or later. You can use **AI Support** before starting the game.

1. The player who needs help opens **AI Support** and creates an invitation. Send the code privately to the person helping you. Keep it out of chat with an AI assistant, screenshots and bug reports.
2. The helper enters the code in their own Player Sync window. Compare the phrase on both screens by voice. Confirm only if the phrases match and you recognize the helper.
3. The helper can see a setup summary and suggest one step at a time. Review a suggestion to open the relevant screen, or decline it. You choose the profile, apply changes and press **Play** yourself.
4. Either person can end support. The session expires within ten minutes. Sharing a ModPack uses a separate code.

An assistant running on the helper’s computer can use the bundled monitor from the active desktop folder. For a fresh installation this is the extracted folder. After an automatic update to 0.6.1, look under `.player-sync-update/releases/0.6.1/bundle`. On Windows use `resources\player-sync-monitor.exe`. On Linux, for example, run

```sh
./resources/player-sync-monitor support status
./resources/player-sync-monitor support suggest activate
./resources/player-sync-monitor support end
```

The assistant can suggest `manager`, `profiles`, `activate`, `import`, `guest`, `host`, `compare`, `bridge` or `updates`. Reviewing a step only opens the local workflow. Check status again to see whether setup changed. The support connection shares no profile names, file paths, screenshots, chat or raw logs.

### Automatic desktop updates

Starting with 0.5.3, extract the complete desktop ZIP into a writable folder once. Start `player-sync.exe` on Windows or `./player-sync` on Linux. Keep using that launcher. The bundled monitor checks the signed stable release list at startup and every six hours. **Overview** shows the current version and lets you check now or pause automatic updates.

After a verified download, close the game, choose **Quit Player Sync** from the tray and reopen the launcher. Closing the window alone keeps monitoring active. The launcher checks the update again and returns to the working version if the new window fails to start. An independently running monitor can defer the switch. The desktop keeps your edition and leaves profiles, saves and installed game add-ons alone.

### Named Vortex profiles

1. Quit the older Player Sync from the tray. Extract the new desktop ZIP. Update the existing F7 bridge through its original manager.
2. Open **Extensions** in Vortex. Drop the included **PlanetCrafter-Player-Sync-Vortex-Profiles** ZIP on the extension installer. Enable it, restart Vortex and select The Planet Crafter.
3. Switch to the profile you want in Vortex and select **Deploy Mods**. Leave Vortex running while you capture the profile.
4. Open **Overview** in Player Sync, select **Vortex** and check the named Vortex profile. Capture the deployed profile and review the list before saving a Player Sync ModPack. Switch and deploy in Vortex before capturing a different profile.

The Vortex extension sends no network requests. It writes a local list of Planet Crafter profile names, IDs, deployment status and installation metadata. The desktop checks the selected game folder and the age of that list before capture. A saved ModPack is a snapshot. Deploying a different profile in Vortex does not update a saved ModPack.

If the list is stale, restart Vortex and deploy again. If files are skipped, check the deployment warnings before sharing. To remove the connector, disable or remove it under Vortex Extensions.

### Requirements for modded play

Install BepInEx 5 and [ModConfMenu](https://www.nexusmods.com/planetcrafter/mods/300) with action contract 1. In **Full-Auto setup**, check the installation and install the 0.5.2 bridge once. For managed installations, export the bridge and import it through your manager. For manual installations, review and confirm the proposed installation with the game closed.

Use **Mod library** to review discovered plugins and **Activity** to inspect errors. In the game, use **F7 → PlanetCrafter Player Sync → Report a bug** or **Request a repair**. Review drafts in the desktop app under **Reports**.

## Steam Friends support

1. Both players start their desktop monitor and launch the game modded through Steam. You can stay at the main menu. Enable **F7 → PlanetCrafter Player Sync → Steam Friends support** on both PCs. This makes the local friend list available in Player Sync.
2. In **Steam Friends** on the desktop, select a friend playing Planet Crafter. Choose whether to request live error updates or encrypted crash recovery. Send the request. The other player has one minute to review the permissions and accept or decline.
3. Acceptance shares deployed DLL identifiers, known versions, checksums and recent error categories in both directions for up to 30 minutes. The initial snapshot covers the last five minutes of this session. Nearby errors on the same mod can help identify related failures. They do not prove a cause.
4. Either player can request another snapshot. The other player chooses when to send it. Review individual draft screenshots, redacted log excerpts, supported settings or a saved ModPack before sending them. ModPack transfers contain codes and links. Local installation still requires the recipient’s approval. Use **End session** to stop sharing.

Both optional permissions start off and require agreement on both PCs. If crash recovery is ready, leave the desktop monitors running. A bridge disconnect, including a normal game exit, can send one final encrypted diagnostic snapshot through playersync.active-iq.com within the first ten minutes. The relay retains ciphertext in memory for at most ten minutes. It does not receive screenshots, logs, settings or ModPacks. End the support session before quitting the game to avoid a disconnect snapshot. Neither player gets a remote shell or file browser.

## Choose one bridge installation method

Keep a single copy of PlayerSyncPlugin.dll in the selected profile. Use the same manager that installed the old bridge. Check the version in Full-Auto after deploying.

For managed multiplayer, install the same **0.5.2** add-on build on each PC. Keep the desktop outside the game folder. Install the bridge once per profile.

Use the archive exported by Full-Auto or the corresponding 0.5.2 ZIP on the [release page](https://github.com/supere989/planetcrafter-player-sync/releases/tag/v0.6.1).

- **ModConfMenu direct import** — In the modded game, choose **F7 → Import mod → Choose file**. Select `PlanetCrafterPlayerSync-0.5.2-modconfmenu.zip`. Review the destination, then choose **Import**. Cancel any unexpected overwrite. An enabled new plugin can load automatically. If the report actions do not appear, try **Load new mods** or restart.
- **Vortex** — Choose Install From File, select `PlanetCrafterPlayerSync-0.5.2-vortex.zip`, choose the BepInEx (plugins) layout, enable and deploy. Disable or remove that entry and redeploy to uninstall.
- **r2modman or Thunderstore Mod Manager** — Open the profile, use Settings → Import local mod, and select `PlanetCrafterPlayerSync-0.5.2-thunderstore.zip`. Disable or uninstall it in the profile's Installed list.
- **Manual installation** — Extract only the DLL under `plugins` from the Thunderstore archive to a dedicated folder in BepInEx/plugins.

### Updating a direct import

Keep your profile manager selected if you use one. Only choose direct import for a plugin you manage yourself. F7 can find the same plugin by ID even under a different filename or subfolder. If an external manager installed it, use that manager for updates and removal. Direct imports do not create entries in external managers.

The F7 and Vortex ZIPs contain the same single DLL. For a direct update, verify that the destination is your existing copy. Restart after replacing a loaded plugin or queuing a replacement. If a locked file cannot be queued, close the game before replacing the DLL manually. Check for one active copy and the report actions after restart. To remove a direct import, disable it in F7, let any queued update finish, close the game and remove only the imported DLL. The desktop monitor and private drafts remain intact.

**Update notices** depend on the manager tracking the original listing. Local imports may need a manual update. Check the deployed build in Player Sync after updating. The desktop app is available separately on GitHub.

## ModPack profiles

Open **ModPack profiles** from Overview. Your selected BepInEx folder is the installation you play. A ModPack profile is a private list of the builds you want to use. Create a list from scratch or select files from that installation. Give it a name and description, review the checks and save it. Clone a list to experiment without changing the original.

| Role | When comparing a setup |
| --- | --- |
| Required | Look for this build on both computers. |
| Optional | Show differences for review without requiring installation. |
| Host only | Keep the build on the host and leave it off guest installations. |
| Excluded | Flag the mod if it is present. |

Compare two saved profiles to see how they differ, or compare a profile with the deployed files. Review dependency and feature warnings before applying changes. Key binding checks use the selected installation’s game data. Launch the game modded to refresh old data. The checks cover known combinations and cannot prove that every third-party mod will work together.

**Activate** selects a target list for this installation. **Restore previous** returns to the preceding target. On first activation Player Sync records the deployed inventory for comparison. Use your mod manager to make the listed changes and compare again to check the result. Neither operation switches your manager’s profile, restores deleted DLLs, changes game saves or rewrites F7 host rules.

Share a saved profile by exporting its code or `.pcmodpack` file. The recipient can preview it and give it a local name. The code includes mod roles and file identifiers, versions and checksums. Your profile name, description, paths and settings stay on your computer. Older share codes import with the required role.

### Add a mod from another store

1. Create or edit a profile. Choose **Add mod by link**, paste a Planet Crafter Nexus Mods or Thunderstore page or a GitHub repository or release page, and enter the mod name. Choose its role and save. You can share this list before downloading anything.
2. If you already have the mod, use **Match installed DLL** in the editor. Otherwise open the publisher’s page and check the latest public version. Download the ZIP from a source you trust. A shared link alone cannot verify its contents.
3. Open **Manage local ZIPs** on the saved profile. Review the files and choose the build for the pack. You can do this without installing it. For a supported single-plugin ZIP, you can also export a manager package or close the game and install through Player Sync. Choose one installation method per mod.
4. Save and share the updated profile. Both players need desktop 0.4.3 or newer to open linked profiles. The code includes the mod labels and source links. Check these for private information before sharing. It contains no ZIPs. Compare the deployed DLLs before playing and activate the updated profile to use the new checks.

Required links need a specific build before synced launch. If a new public build appears, review it together and share a fresh code. A saved code keeps its original checksums. For [ARCHITECT](https://www.nexusmods.com/planetcrafter/mods/197), use the same game and mod versions on every PC.

**Remove from pack** changes only the list. To uninstall, use the manager that installed the mod. Player Sync tracks its own local installs in a separate plugin folder. It checks its receipt before removal and stops for review if files changed. Remove a local installation before dropping its source link from your last saved profile. Player Sync does not edit your manager’s catalog.

### Launch checks

**Play** checks the deployment against the active snapshot and verifies the Player Sync bridge. If a requirement fails, review the differences and make the listed changes in your manager. Extra mods can still appear as advisory warnings.

Player Sync can start verified Steam installations from r2modman or a deployed game folder. When the app cannot verify a launch route, use your manager. Automatic Steam pairing requires starting from Player Sync. Configure the host’s multiplayer policy separately in F7.

## Share a guest mod list

Both desktop editions support offline ModPacks. In **Session compatibility**, choose **Share modpack** to scan the selected profile. Review the list, then copy the code or save a portable `.pcmodpack` file and send it privately to the host. The host can use **Review a code** to open the file or paste the code. Neither action publishes the list or installs gameplay mods.

The file contains the same plain-text code you can copy. Anyone with the code can read the DLL identifiers, known versions and checksums. It contains no game invite, account credentials, profile paths, configuration, logs or DLL files. Review the identifiers before sharing. The list reflects deployed DLLs, including libraries and plugins disabled through settings that still have a DLL on disk. Check warnings for skipped files or duplicates.

The host selects a profile and compares the pasted code before changing anything. Recognized builds have trusted download links. Check each difference and import the desired packages through the host's own manager. An unpublished or changed build needs separate review. A matching checksum establishes file identity and says nothing about whether a mod is safe or loaded. Compare again after importing, then restart the game modded. Sharing a list does not change host rules.

## Multiplayer compatibility preview

1. Install the same 0.5.2 add-on build on both computers. In **F7 → PlanetCrafter Player Sync → Session compatibility**, enable managed checks on the host and manifest sharing on the guest. Both are opt-in. Wait for the inventory to finish before inviting players.
2. Set the requirements on the host. Use **Exact** for mods that add saved items or change inventory behavior. **Required** accepts the specified minimum version or newer. **Optional** allows differences. **Host only** and **Prohibited** both block a guest running that plugin. Keep strict parity off to allow extra personal UI mods.
3. Join by invite code or Steam invitation. A managed host first checks the native game version and session. It rejects an incompatible guest before player creation and world synchronization. Both invite methods use the same check. You never need to paste the invite code into the desktop app.
4. After a refusal, review the differences in F7 or the desktop **Session compatibility** view. For supported settings, review the proposed values while disconnected. For missing mods or different DLLs, use your normal manager to install the host's build, restart the game and rejoin. A guest without Player Sync may still see the game's generic connection error.

**During play** — A managed host periodically rechecks admitted guests. Changing a supported setting or loading another plugin can trigger a warning without disconnecting anyone. Review unfamiliar extra plugins in F7. An extra means the guest's build did not match the host's inventory. This check does not query Nexus or Thunderstore. Private builds can match. Player Sync never unloads a mod behind your back.

**Review settings** — While disconnected, compare supported Rover Gears 1.2.0 and Inventory Stacking 2.0.7 values before applying them. Changes persist. Undo is available until you quit the game and checks for intervening edits. Equipment Extend settings can be compared by fingerprint but need manual changes. Retry a recent Steam join when offered, or use the game's normal invite again.

**Privacy and trust** — When you enable sharing, the game sends loaded plugin identifiers, versions, DLL fingerprints and supported settings fingerprints to hosts you join. A mismatch may return the host's approved gameplay values for review. Key bindings, paths, screenshots and log attachments stay out of this exchange. The host checks a guest's self-reported data. This helps prevent accidental mismatches and cannot prove what a modified client actually runs.

**Offline operation** — The check runs between peers. It does not require the catalogue, desktop monitor or a report submission. It cannot install arbitrary mods supplied by a host. Replacing a loaded DLL requires restarting the game.

## Feature conflicts

The [0.5.2 add-on](deploy/manager/README.md#collision-guards) coordinates remote crafting, small inventory grids and competing hotkeys. Use **F7 → PlanetCrafter Player Sync → View collision guards** to inspect decisions. Open **Key bindings** in F7 or in the local dashboard to search the controls. Contexts explain why two actions may safely reuse a button. Unrecognized overlaps need review in the owning mods. These features require the new add-on.

## Reporting an error in game

Missed a popup? Open **F7 → PlanetCrafter Player Sync → Report a bug**. Review each saved error, then tick individual rows or choose **Select all**. **Send selected** submits the checked summaries through the connected desktop. New arrivals stay unselected. Use **Refresh** to check for more errors. An unconfirmed report stays available to retry.

To describe a different issue or include a screenshot or log, start a new manual report. Manual drafts and repair requests stay separate from the captured error list.

When the game locks the pointer, hold **Right Alt** to click the buttons. You can disable these prompts with **Reporting → EnableErrorPopup** in Player Sync's F7 settings. Warnings remain in Activity.

An error prompt stays visible for five seconds. By default, the timer saves an editable draft under **Reports**. To send new errors when the timer expires, enable **F7 → PlanetCrafter Player Sync → Reporting → AutoReportErrors**. Leave **EnableErrorPopup** on. Existing drafts stay local.

Automatic reporting and **Submit report** share only the displayed source and redacted summary through the desktop with playersync.active-iq.com. The prompt never attaches screenshots or extended logs. Choose **Log locally for later report** to keep a draft or **Cancel** or **X** to dismiss. An unseen or interrupted prompt stays local on timeout. If delivery cannot be confirmed, review the local draft before resending.

The private triage queue groups reports by type, affected mod and normalized summary. Bug reports and repair requests stay separate. A group records repeat submissions and retains distinct evidence.

## What leaves your computer

The dashboard connects to the configured service for catalogue updates. The multiplayer inventory exchange goes directly to the host when you enable it. The service does not receive that inventory or a live log stream. A submitted report contains the selected mod, kind, summary and any attachments you approved. Redaction can miss personal information. Check the preview, especially chat, player names and invite codes in images. Unsent game drafts live under `BepInEx/PlayerSync/outbox`.

The hosted service keeps reports in a private maintainer queue with a 14-day retention period. The public catalogue displays repair notes, status and pull requests. Never put private report content in public notes. There is no automatic public issue submission.

## How repairs work

Updates appear through a live event stream with periodic refresh. Open **Repairs** to review the package, compatible build and upstream work. The manager owns companion files. Player Sync verifies the package and exports it for import. It does not rewrite your manager's database. A withdrawn companion loses its authorization and should be removed in your manager. Restart the game to clear any already-loaded changes.

Legacy binary repairs require explicit Manual mode. Close the game and finish deployment before applying or undoing a manual repair. Keep the repair journal for undo. A signature authenticates a publisher but cannot establish that a mod is safe.

For a GitHub-hosted repair, submit a reviewed source change upstream first. Link the pull request when signing and publishing. A confirmed merge withdraws the repair. The client reverses manual repairs only when the game is closed and the installed bytes still match. An author update already installed is preserved. A merge can precede a release, so install the author's next build through your usual manager.

Native Windows gameplay, individual manager interfaces and live Unity screenshot capture still need validation. This unofficial community project is independent of the game and mod authors.

## Build and operate

Use Go 1.25 or newer and Bash. The server and desktop monitor use the Go standard library. The desktop package includes Electron. Compiling the optional add-on requires a .NET 8 SDK and your own game, BepInEx and ModConfMenu assemblies.

```bash
go test ./...
go vet ./...
bash deploy/build.sh
bash plugin/build.sh "/path/to/Planet Crafter_Data/Managed" "/path/to/BepInEx/core" "/path/to/ModConfMenu.dll"
```

The desktop monitor and maintainer tools land under `dist/windows` and `dist/linux`. Follow the packaging guide below to combine the monitor and desktop window. The add-on lands in `build/PlayerSyncPlugin.dll`. The public service URL and verification key are in `internal/desktop/state.go`. Operators hosting another service must provision their own keys.

- [Desktop and background monitoring](internal/desktop/README.md)
- [Packaging desktop and F7 releases](docs/packaging.md)
- [Architecture and privacy boundaries](docs/design.md)
- [Server deployment, report retention and API](https://github.com/supere989/planetcrafter-player-sync/blob/v0.6.1/cmd/sync-server/README.md)
- [Preparing GitHub pull requests](https://github.com/supere989/planetcrafter-player-sync/blob/v0.6.1/docs/upstream.md)
- [Signing reversible repairs and Vortex behavior](https://github.com/supere989/planetcrafter-player-sync/blob/v0.6.1/cmd/patchctl/README.md)
