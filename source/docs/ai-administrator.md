# AI Administrator

The AI Administrator can operate the local Player Sync desktop after the user authorizes a specific task. The role can inspect setup and session state, back up a saved profile, remove an inactive profile, restore a backup, and activate a saved profile. Start the Player Sync desktop before using its local operator commands.

```text
player-sync operator status
player-sync operator setup status
player-sync operator session status
player-sync operator profiles list
player-sync operator profiles backup PROFILE_ID
player-sync operator profiles remove PROFILE_ID --confirm
player-sync operator profiles restore BACKUP_ID --name "Recovered profile"
player-sync operator profiles activate PROFILE_ID
player-sync operator profiles discard-backup BACKUP_ID --confirm
```

In a packaged desktop installation, run the monitor executable under `resources` as `player-sync-monitor operator`. On Windows use the `.exe` executable. A local wrapper can forward arguments to that command. `-listen 127.0.0.1:PORT` can select a monitor on a different local port.

Use the IDs from `profiles list` to identify targets. Remove creates a recovery snapshot as part of the same operation and returns its backup ID. Restore creates an inactive entry. Activation selects the saved list for the installation and reports whether comparison found it ready. Discarding a backup permanently removes that recovery point. The profile commands work with Player Sync's saved records. The mod manager and game own their installed files and saves.

The monitor and desktop use the same validation and record profile operations in Activity. The operator reads the selected installation and profile library revision before requesting a change. If either changes during review, refresh the list and review the intended target again. If the monitor loses contact during a mutation, list profiles to check its outcome before retrying.

The monitor serves the operator on IPv4 loopback. Any process with access to that local monitor can retrieve the desktop's current request token. Keep that listener local. The operator keeps the token in memory and produces JSON with profile names and IDs, backup dates, counts, and requested status. The CLI's `User-Agent` is a diagnostic label. AI Administrator authority comes from the user's instructions and the desktop applies its ordinary operation checks.
