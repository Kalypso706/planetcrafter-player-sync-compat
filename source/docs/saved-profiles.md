# Saved mod profiles

Profile saving is off by default. Enabling it authorizes the player and authenticated Player Sync maintainers to read a record of the selected profiles. Game invitations, crash reports and remote assistance do not enable this feature.

## What the record means

| Field | Evidence |
| --- | --- |
| Installed | The desktop found a deployed plugin or its manager package. A manager may retain a disabled package outside the game directory. |
| Manager enabled | The mod manager reported its selection. An unknown selection means that evidence was unavailable. |
| Loaded | The bridge found the plugin instance in BepInEx. |
| Active | Unity reported whether the component was active and enabled. |
| In-game switch | A recognized Boolean switch, such as General / Enabled, was available. A mod can remain loaded while this switch is off. |
| Current settings | Supported saved BepInEx preferences observed in the selected installation. |
| Last used | The most recent verified game observation, with the saved settings available at that time. Changes made after exit do not rewrite that observation. |
| Disable reason | A player label or explicit evidence from a supported source. Absence, inactivity and errors alone cannot establish intent. |

This is a last-known record. It cannot capture a toggle that changes back between observations or an unsaved value held only inside a mod. Private configuration formats need a reader before Player Sync can include them. The collector accepts supported Boolean values, numbers, selected choices and key bindings. It excludes arbitrary text, raw configuration files, invite codes, local paths, private profile names, logs and screenshots.

The desktop checks the selected installation every 30 seconds. It sends changes and periodically refreshes an active session. It keeps a temporary guest setup separate from the regular installation. A package row and a plugin row can describe different parts of the same installation. Count plugin rows when comparing against a BepInEx startup log.

## Access and recovery

The owner identity belongs to this desktop installation and OS user. A separate installation does not automatically inherit it from Steam. The desktop uses OS-protected storage for the owner key. If secure storage cannot unlock, profile saving remains unavailable. Keep the original installation available when changing machines.

Support staff use the player's reference in the authenticated maintainer view. A reference alone cannot read or modify a profile. Support access is read-only. The public listener has no support lookup or profile directory. Player requests use HTTPS. The service encrypts records at rest with a separate key so authorized staff can read them.

Stopping uploads leaves earlier records accessible until deletion or expiration. The service retains a record for up to 180 days after its last update. Confirm a delete in the desktop and wait for acknowledgement. Deleting the server record leaves local mods, saved worlds and game settings alone.

## Service setup

Supply the service with a dedicated, persistent 32-byte key through the protected environment variable `PLAYER_SYNC_PROFILE_VAULT_KEY` in standard base64. Use the deployment secret store. Keep this key separate from administrator credentials, package signers and player credentials. Without the key the service rejects vault requests. Replacing it without migration makes previous records unreadable.

The desktop uses the official service endpoint. A public deployment requires the updated coordination service and the new desktop. Runtime evidence also requires the matching bridge at game launch. The storage limit is 2 MiB per owner across up to 32 profiles, 512 mod or package entries per profile, and 2,048 settings in each current or last-used set.

## Verify a private build

Build the game fixture under `plugin/profile-state-tests` in Release mode. Set `PLAYER_SYNC_PROFILE_TEST_DLL` to the absolute path of its compiled ProfileStateTests.dll and run `go test -race ./internal/desktop -run '^TestProfileVaultBridgeToService$'`. This checks a real transition from enabled to disabled against an isolated HTTPS service. The game objects are simulated.

Run `go test -race ./internal/desktop -run '^TestProfileVaultShellExchange$'` with Node installed to exercise the packaged JavaScript helper and the Go monitor. The test substitutes the native wallet and uses temporary credentials.
