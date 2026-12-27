# Returning guest and invitation checks

## Two visits with a new host mod

Use the desktop build's bridge overlay and an original Rover Gears 1.2.0 Thunderstore archive. The paired test checks the archive digest before it starts. Set `PLAYER_SYNC_RETURN_MOD_ZIP` to that ZIP and `PLAYER_SYNC_BUILD_DIR` to the desktop build directory.

```sh
go test -count=1 -v -race \
    -overlay="$PLAYER_SYNC_BUILD_DIR/full-auto-overlay/overlay.json" \
    ./internal/desktop -run '^TestSteamInviteReturningGuestReusesOnlyTrustedFiles$'
```

Check each subtest in the verbose output. Missing archives or an absent bundled bridge can skip coverage. A skipped publisher case leaves the release check incomplete.

The two desktop instances share a loopback HTTPS service. The host fixture models Vortex deployment with real files and hard links. The host downloads an archive from a local test publisher between visits. The guest starts with the first test mod approved and recognizes Rover Gears from the reviewed release list. Both publisher cases verify that the original guest inventory and saved profile remain unchanged.

- **reviewed-publisher-release** exercises a deployment with its icon and existing settings. The returning guest reuses the first mod and fetches the new DLL, icon, and gameplay settings.
- **fresh-vortex-release** starts Player Sync's manager Host path with the verified DLL alone. The simulated game writes the default config after dispatch. The guest reuses the first mod and downloads only the new DLL and canonical gameplay settings.
- **fresh-vortex-holds-settings** checks that missing settings and a different valid gameplay value both prevent the offer from reaching the guest.
- **reviewed-saved-hashes** also supplies cached but unapproved bytes and verifies that they cannot authorize launch. **externally-reopened-host** verifies an independent start between visits.

The fixture stages the host deployment before Steam dispatch. It reads the staged files to construct the guest’s game report. The paired preparation test separately delays the transfer and inspects the files at dispatch. Both use simulated Steam calls. To validate the returning guest in live gameplay, complete a session, add a mod on the host and confirm that the guest receives it before the next game launch.

## Windows invitation settings probe

Build with the installed game references and a fresh existing output directory.

```sh
bash tests/invite-lab/build.sh GAME_MANAGED_DIR BEPINEX_CORE_DIR LAB_OUTPUT_DIR
```

Use a disposable Windows profile rooted at `%USERPROFILE%\pslab26pinvite\BepInEx`. Give it the candidate Player Sync bridge, ModConfMenu, the reviewed Inventory Stacking 2.0.7 DLL, and a private Inventory Stacking config with `MaxStackSize = 100`, `DroneItemsPerTrip = 1`, and `RemoteCraftRadius = 175`. Leave the vendor DLL and registered entries intact. The config must be an independent file. The probe rejects junctions, symbolic links, and hard links before saving.

Set `SyncSteamInvitations`, Steam Friends `Enabled`, `AutoReportErrors`, and `ShareModDiagnostics` to false in the private bridge config. Leave compatibility enforcement on and close the desktop monitor. Place `PlayerSyncInviteLab.dll` inside the disposable profile's plugins directory, launch once with `-psInviteSettingsProbe`, and stay at the game's main menu.

The probe feeds a synthetic invitation into the production settings lease. It verifies the exact loaded DLL, switches the three runtime entry references to `200`, `100`, and `500`, and checks that the production admission policy accepts the effective settings. It saves through the real vendor config object and checks that all three persisted values are personal values. It then invokes the independent-start release path and checks that the original references, effective inventory, and original admission behavior return in the same process. The probe creates no Steam invitation or multiplayer connection.

Read the single `Invite settings lab` line in the disposable profile's BepInEx log. Success is `status=Passed` with `verified=1`, `baseline=1`, `active=1`, `effective=1`, `baselineRejected=1`, `admitted=1`, `saved=1`, `restored=1`, `baselineAccepted=1`, `restoredHostRejected=1`, and `sameProcess=1`. An independent process trace can also confirm that exactly one game process started. `byteStable` reports full byte equality across BepInEx serialization. Formatting normalization can change it without changing the saved values. Other statuses include the phase where the probe stopped.

For the live flag drift check, give the disposable profile the leaf name `pslab26pinvite2` or `pslab26pinvite3`. These profiles run the original checks and temporarily replace the mod's live `RemoteCraftEnabled` reference with a detached entry of the opposite value. The registered flag and vendor config keep their original values. Production settings validation must withdraw the effective proof and reject admission while the flag differs. It must restore the match once the original field reference is back. The extra counters are `driftRead=1`, `driftProofWithdrawn=1`, `driftAdmissionRejected=1`, `driftRecovered=1`, and `driftDiskStable=1`. The original profile leaf runs only the base probe and reports zero for the five drift counters.
