# Saved profile cleanup

Player Sync saves local ModPack definitions containing the profile name, description, and mod selections with their versions, roles, checksums, and source links. **Backup profile** saves a copy of that definition. Use **Remove profile** to remove an inactive entry from the list. Removal and the recovery copy are saved together. Installed mod files, manager profiles, and game saves stay in place.

Open **Advanced Options** to restore or discard a backup. Restoring creates an inactive profile with a fresh ID. Activate it separately after reviewing the deployed mods. If a profile is active in another installation, switch that installation to a different profile before removing it.

Backups stay on this device. Player Sync retains up to 64 distinct backups within the library's 8 MiB storage limit and reuses a saved backup when the profile definition is identical. A full library blocks a removal that needs a new backup. You can explicitly discard an obsolete backup to free space.

## Local API

Read `GET /api/modpack-profiles` for the current `revision`, saved profiles, `active` and `previous` for the selected installation, `active_ids` across installations, and `backups` in reverse save order. Each backup summary includes `id`, `profile_id`, `name`, `created_at` in UTC RFC 3339 format, and `item_count`.

Send `POST /api/modpack-profiles` with the selected BepInEx `root`, current `revision`, and the following action and target. Use the loopback origin and current `X-CSRF-Token` required by the desktop API.

| Action | `id` identifies | Additional fields | Success |
| --- | --- | --- | --- |
| `backup` | Saved profile | | `backup_id` |
| `remove` | Inactive saved profile | `confirm: true` | `backup_id` |
| `restore_backup` | Backup | Optional `name` | `restored_profile_id` |
| `discard_backup` | Backup | `confirm: true` | Updated backup list |

The legacy `delete` action from the original confirmation dialog also backs up the selected inactive profile before removal. `restore` still rolls back an installation's active target. A stale revision or changed installation returns HTTP 409. Refresh the list and review the intended operation again. A rejected operation leaves the library unchanged.

All cleanup actions share the library's atomic revision check with activation and guest inbox publication. The desktop activity log and counters record backups, removals, restores, discards, and blocked actions. An archived copy supplies no session trust while it remains a backup. An explicit restore returns it to the saved profile library and the existing session trust rules apply.

## Upgrade and recovery

Libraries created before backup support load without conversion. Desktop builds that predate this feature reject saved libraries containing the new backup section. Retain a copy through your normal backup system before downgrading. You can restore selected entries and, after securing a recoverable copy, discard the remaining backup records with the current build to return the library to the older format.
