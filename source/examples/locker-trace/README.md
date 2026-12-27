# Locker Trace

This Player Sync repair module observes locker deconstruction with the reviewed Inventory Stacking 2.0.7 build loaded. It attaches a Harmony prefix, postfix and finalizer to the game's `ActionDeconstructible.Deconstruct()` method. It counts calls whose root is the game's `Container2` prefab or a direct clone.

The hooks increment counters. A background timer logs snapshots through BepInEx under **Player Sync Locker Trace**. A pending call becomes stalled after two seconds of continued observation. The log records aggregate counts for hook entry, postfix, finalization, managed exceptions, inspection failures and report failures. Undo removes the module's hooks and retires the timer and log source.

An unfinished call narrows a freeze to the instrumented method or its patches. A finished call shifts the investigation to later work, such as receiving the host reply, destroying the local object or updating inventory. The trace does not identify a responsible patch, confirm host acceptance or repair the freeze.

Build against the private candidate's `PlayerSyncPlugin.dll` and the installed game and BepInEx references.

```bash
bash examples/locker-trace/build.sh "$GAME_MANAGED_DIR" "$BEPINEX_CORE_DIR" "$PLAYER_SYNC_PLUGIN_DLL" "$NEW_OUTPUT_DIR"
```

Set `expires` in a copy of `module.draft.json` to a future Unix timestamp and use the current revision when signing with `modulefeed`. Select the signed manifest and the DLL in **Repairs → Repair modules**, then review and approve activation in the game. Reproduce on a test save and inspect BepInEx's log before withdrawing the module.
