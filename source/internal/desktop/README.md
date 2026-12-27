# Player Sync desktop

The window shows **Multiplayer session**. When following a manager profile or joining as a guest, choose **Advanced Options** to reveal **Game setup**. The monitor checks the game process and the active session. Choose **Check dependencies** to inspect the selected installation or **Check launch** to check the active profile without launching.

Start the packaged app with `player-sync.exe` (Windows) or `./player-sync` (Linux). Running the UI executable directly skips automatic updates. Choose **Advanced Options → Update settings → Check for updates** to check immediately. Use **Desktop updates → Apply Update** at the bottom of the window once a build is ready. See [manager updates](../../docs/profile-inventory.md#which-profile-will-play) for the bridge.

Closing the window hides it in the tray. Reopen it from the tray or run the launcher again. **Quit** stops the monitor started by the desktop. A separately managed monitor continues running.

For development, run `go run ./cmd/player-sync` and open the loopback address printed in the terminal. Use the [packaged desktop](../../docs/packaging.md) to test the bundled bridge and native launcher.

[Player guide](../../README.md) · [Session design](../../docs/design.md)
