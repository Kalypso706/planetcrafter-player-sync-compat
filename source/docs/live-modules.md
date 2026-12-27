# Live repair modules

A module is a small, separately compiled DLL for one specific build of a BepInEx plugin. The loader does not require a precompiled handler for each mod. A module can adapt a third-party plugin without reinstalling it. Replacing a vendor DLL on disk has no effect on the code already loaded by Unity.

## Author a repair

1. Build for the game's Unity Mono runtime and reference the same PlayerSyncPlugin.dll as the game. Implement the public [IPlayerSyncRepairModule contract](../plugin/LiveModuleSdk.cs) in a concrete class with a public parameterless constructor. Give each revision a unique assembly name. Keep constructors free of side effects. [Locker Trace](../examples/locker-trace/README.md) demonstrates how to attach, verify and remove scoped Harmony hooks.
2. In `Apply`, check the supplied target and capture the prior state. Register only the hooks and subscriptions you own. Keep the work synchronous and bounded. Avoid blocking network calls, disk reads or waits on the game thread.
3. Inspect the actual target in `VerifyApplied`. Make `Undo` safe after partial application, during target removal and after repeated calls. Remove only your own patches, unsubscribe events and release references. Check the restored state in `VerifyUndone`.
4. Sign the manifest against the exact module DLL and target build using the [module signer](../cmd/modulefeed/README.md). Test the normal action, failed application, replacement, world exit and undo. Distribute the manifest alongside the repair DLL. A host invite never grants permission to execute a repair.

The signature authenticates the publisher and bytes. It does not sandbox the program. A module can run arbitrary managed code in the game process. Review code before signing. A player approves each activation on their own computer. Coordinate gameplay changes with the other players when they affect shared state or the network protocol.

## Build and test

Public builds use the repository's production verification key in the desktop and game bridge. The build checks that both representations in the public JSON describe the same key. Keep signing credentials out of builds and release archives.

For a private test build, export the test signer's public JSON with `modulefeed -public-key`. Set `PLAYER_SYNC_MODULE_PUBLIC_KEY` to that file's absolute path and `PLAYER_SYNC_PRIVATE_BUILD` to a positive build number of at most nine digits when running `deploy/build_release.sh`. Omitting the key in a private build disables executable repairs.

Run `python3 -B tests/live_module_bridge.py --race` for an offline desktop and bridge exchange. The harness uses a temporary signing identity, compiled test modules and simulated game objects.

## Recovery

The private build allows one active repair module per target and up to eight active modules. Combine interacting fixes for the same mod into one revision so they share the same undo operation. The process has a lifetime budget of 12 distinct assembly images because managed code can stay resident after withdrawal. Restart the game if that budget is exhausted.

Withdrawal detaches the module's behavior. Unity can retain the loaded assembly until exit. A new revision must undo its predecessor cleanly before changing behavior. If cleanup cannot be verified, stop changing repairs and restart the game. Undo cannot recover past inventory transactions, saved world changes or data already sent over the network.

For a signed recall, import the publisher's higher revocation revision without a DLL. Check the active list for withdrawal. Keep the desktop connected for delivery. Revocations are local to each installation and require delivery to each affected player.
