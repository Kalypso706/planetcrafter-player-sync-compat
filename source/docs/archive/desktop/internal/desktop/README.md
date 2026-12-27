# Desktop client

Launch the packaged desktop app on Windows or Linux. Its Electron window opens the local dashboard and uses a compatible monitor if one is already running. Otherwise it starts the included monitor as a background process. Closing the window hides it in the tray. Reopen from the tray or launch the app again. **Quit** stops a monitor that the app started and leaves a separately managed monitor running.

For development or a separately managed monitor, run `go run ./cmd/player-sync`. The monitor listens on loopback and prints its address in the terminal. Its command does not launch a browser. Use the desktop app or open the printed address yourself.

Select a detected BepInEx installation or enter its path in Settings. The installed DLL list shows paths relative to that installation. Add a GitHub repository and an optional BepInEx log source name on each DLL you want to map. Use the exact name from the log source column when it differs from the filename. Clearing both fields removes the saved mapping. Mapping does not write to the game.

F7 reports appear under Reports. Review and edit the text, choose whether to share the PNG, and confirm before sending. Until the service accepts the report, drafts remain in the active installation’s `BepInEx/PlayerSync/outbox`. Use Settings to switch between profiles.

Bindings displays the selected profile’s latest `BepInEx/PlayerSync/bindings.json`. The desktop reads up to 256 KiB and 256 rows and shows the last valid snapshot as stale after 45 seconds or when the game exits. Switching profiles clears the previous snapshot. Edit supported bindings inside the game. Binding snapshots stay on your computer and do not accompany reports.

When the game opens a Player Sync error report, review the summary and choose Send to submit it to the official report service. The desktop checks that the game is running and that the popup's session matches the selected profile’s current bridge heartbeat. The popup sends a redacted summary and mod name. Logs and screenshots continue to use the separate report-draft review. A retry uses the same operation ID so the service can return the existing receipt for the same report.

The Repairs tab shows status from the configured service. The official service has a pinned public verification key. For testing, pass `-state-dir` with a separate directory, `-server http://127.0.0.1:48121`, and enter your test service’s verification key in Settings.

Choose an installation’s manager in Settings. The default is read-only monitoring. Browse verified add-ons in Repairs and export the matching ZIP for import through Vortex, r2modman or Thunderstore Mod Manager. Exports go to `Downloads/PlanetCrafterPlayerSync` in your home folder. The desktop verifies the signed listing and archive digest before releasing the ZIP. It leaves deployment and removal to the selected manager.

The Player Sync reporting bridge also supports ModConfMenu import. Select the game or profile in Settings and open the verified Player Sync listing. The F7 export checks the signed ZIP and the SHA-256 of its single root-level `PlayerSyncPlugin.dll`. A first F7 import can coexist with a profile's other managed mods. For an existing unmanaged bridge in `BepInEx/plugins` or `BepInEx/plugins/Local-PlayerSync`, confirm the displayed ownership in the desktop before exporting an update. Releasing the claim changes only desktop settings. Use the existing manager if its metadata or deployment links identify the bridge. Duplicate DLLs and unreadable ownership evidence block the F7 export.

Review disabled and pending-import status before exporting. Import the ZIP in ModConfMenu and restart if it queues the replacement. The desktop reads the current disabled GUID list, pending import list and bounded startup and recent sections of the BepInEx log. A startup load attempt or ModConfMenu dynamic load is shown separately from the bridge's confirmation that its report actions are ready.

The desktop issues a 90-second lease when the manager is selected and the installed companion and target both match the signed registry entry. The GitHub upstream must match any mapping for the target. It renews leases after successful registry polls and clears them on revocation. The Player Sync reporting bridge needs no lease.

Legacy direct DLL repairs are available for explicitly selected manual installations that have no mod manager markers. Close the game before applying or undoing one. A legacy repair requires a valid signature, the original DLL digest, an active status and a matching upstream mapping. Managed and read-only profiles require you to restore older direct DLL repairs using your mod manager.

The watcher reads the active profile’s combined BepInEx log. It maintains a rolling local view of 150 entries and counts unread windows, unresolved log sources, omitted entries, draft errors, feed failures, and repair outcomes. Rotation and truncation reset the read cursor. Manual report submission is the only desktop path that sends log or screenshot content to the coordination service. This first version stores desktop counters and events in memory.
