# Mod delivery and support patches

## Delivery during a Steam session

Both players need compatible Player Sync desktops and multiplayer mod sharing enabled. Join through a verified Steam invitation and stay in the invited world while the archive transfers. The Steam session pairs the desktops. A direct network connection carries the ZIP.

For an ordinary mod, open **Suggestions** in Player Sync. Review the mod, version, listed files, checksum and target profile. After closing Planet Crafter, select **Install** to add it to the prepared Managed profile. Select **Dismiss** to clear the suggestion. Review the sender and publisher before installing a plugin.

Each desktop stages one delivery in memory. Keep Player Sync running until you install or dismiss the suggestion. A full desktop exit clears the staged archive. Delivery ends if the Steam session or sharing permission changes during transfer.

### Local automation

Call `POST /api/friend-drop/dispatch` on the sending desktop's loopback endpoint. Use the desktop's current same-origin request with its `X-CSRF-Token`. Send `multipart/form-data` with `peer` set to the target Steam ID and `file` set to the archive bytes. The limit is 32 MiB. Select packages you have permission to distribute. The dispatcher verifies the active invitation, the peer and current sharing policy, then checks the archive before transport. HTTP 202 acknowledges the local request. The recipient's desktop confirms staging separately in Player Sync activity.

The ordinary review row uses `GET /api/friend-drop` to read the staged suggestion. Its authenticated `POST` accepts `install` or `dismiss` with the reviewed archive digest. Installation also requires the current Managed profile revision.

## Automatic support updates

Open **Saved mod profiles**, enable profile saving and select **Allow automatic support patches**. The selected Managed profile needs multiplayer sharing enabled. Support can queue an update for that profile on the server. A compatible Steam peer can also deliver a signed patch during the verified session.

Player Sync applies an eligible update to the Managed profile once the game and profile operations are idle. It checks the pinned signature, expiration, plugin identity, installed DLL checksum and newer replacement version. Open the game through the updated Managed profile to load the new DLL. Check Player Sync activity for an applied, held or failed update.

A prepared Managed copy can still be captured by the vault while saved Vortex evidence is stale. To apply a server patch to a copy prepared from Vortex, Player Sync requires fresh evidence showing the same Vortex profile as active and deployed while Vortex is idle.

## Maintainer procedures

Review the replacement package and the exact prior DLL build before signing. Supply `PLAYER_SYNC_MODULE_SIGNING_KEY` through the existing secret manager. The service and receiving desktop builds must carry the matching public verification pin.

```sh
go run ./cmd/friendpatch -plugin "$PLUGIN_ID" -previous-dll "$OLD_DLL" \
  -zip "$REPLACEMENT_ZIP" -expires "$EXPIRY_RFC3339" -out "$PATCH_ZIP"
```

### Queue a signed patch

Use the maintainer listener with `Authorization: Bearer <maintainer token>`. Read `GET /api/triage/profiles/{ref}` for the current saved snapshot and its ETag. Choose the opaque ID of the Managed profile in that snapshot and verify the installed plugin and matching prior DLL digest.

| Method and route | Request and result |
| --- | --- |
| `POST /api/triage/profiles/{ref}/patches` | Send the signed ZIP as binary `application/octet-stream`, with `If-Match` set to the current snapshot ETag and `X-Player-Sync-Profile` set to the Managed profile ID. A successful enqueue returns the archive ETag and queue status. |
| `GET /api/triage/profiles/{ref}/patches` | Read queue status and the archive ETag. HTTP 204 means the queue has no record for the reference. |
| `DELETE /api/triage/profiles/{ref}/patches` | Revoke the unclaimed patch. Set `If-Match` to the archive ETag returned by the queue. An active claim or completed application prevents revocation. |

The queue holds one pending patch per vault reference and up to 128 records and 128 MiB of payloads per service process. It expires each job at the earlier of its signed expiry and seven days from enqueue. Terminal status stays available for up to 24 hours. A service restart clears the queue.

The player desktop polls with its owner credential through `GET /api/profile-vault/patches`. It takes a 30-second lease through `POST /api/profile-vault/patches/claim` at the final commit check and reports the outcome through `POST /api/profile-vault/patches/ack`. The lease protects the handoff from revocation races. The service checks that the snapshot remains shared and still describes the signed target build at claim time. Maintainers can revoke a queued patch while it remains unclaimed.

### Read saved manager history

The service encrypts history with the saved profile snapshot. The owner can read it with the vault owner bearer credential through `GET /api/profile-vault/history`. Authorized maintainers can read the shared record through `GET /api/triage/profiles/{ref}/history` on the maintainer listener. The opaque reference identifies the record. Authentication remains required for both routes.

History describes changes observed between accepted manager snapshots, including installed or enabled state, version and checksum. A settings change appears as a flag. The timestamp records when the server observed the change. History retains up to 128 entries within 64 KiB and reports how many older entries were discarded. It follows the vault's 180-day retention period from the last saved snapshot and is removed with the server copy.
