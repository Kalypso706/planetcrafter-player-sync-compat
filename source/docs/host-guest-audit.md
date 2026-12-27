# Host and guest workflow audit

Static review of PlayerSync 1.2.1. Paths below are relative to source/internal/desktop unless indicated. These are proposed reductions. No new live session was run for this audit.

## Required behavior

The host selects a manager profile, clicks Host, opens the map and invites through Steam. One Play Now action on the guest must prepare the host files before launching once into that world. Preserve the guest’s original profile.

## Simplify in this order

1. **Remove optional work from launch.** host_launch.go:177 and initialization_manager_host.go:88–105 wait on suggestion_gate.go:23–65. Reuse the deployment-only hold at lines 68–78. An unresolved suggestion should never stop Host. In steam_prepare_guest.go:129–149, leave reporting off if consent settings are unavailable and collect optional diagnostics asynchronously.
2. **Keep a single invitation through admission.** preparation_runtime.go:72–117 releases Steam after staging, then waits for a second exchange. At lines 245–301 and steam_invite_worker.go:412–459 use the original prepared session and its process marker to release the join code once the bridge is ready. Remove the dependency on subsequent edits to the local saved library. Retain the host’s actual admission policy, invitation identity and protection against incomplete files. A second exchange alone does not prove a second process launch.
3. **Make Host follow one manager selection.** host_manager_target.go:253–331 repeatedly reads and verifies the target. Prepare one snapshot and recheck for changes immediately before dispatch. If deployment is busy or the selection changes, resume the pending request with the current selection. Cancel duplicate dispatch if the game has started. Replace manual retry branches in initialization_manager_host.go:140,188.
4. **Give the Host button one job.** web/lean/app.js:2293–2344 branches into setup, repair and launch. Let the desktop recover supported setup failures automatically. Show an actionable error only when recovery cannot finish. Leave comparisons in Advanced Options. assets_lean.go selects the shipping interface. Check alternate builds before deleting web/host-sync.js or the older web/index.html.

## Keep and verify

Keep the Steam launch helper in cmd/player-sync-steam. It already waits for staging. Preserve isolation, file integrity and duplicate-launch protection. Keep optional services and the repair kit independent of this path.

Test Vortex on Windows and r2modman on Linux. Exercise both roles, reconnect while the host stays online, then add a host-only mod and repeat. Verify the new file is present before the first game process starts, both players reach the world, and the original guest profile remains unchanged. Repeat with suggestions pending and reporting unavailable. Record any manual intervention as a defect.
