# ModConfMenu font diagnostic companion

This proof targets ModConfMenu package 5.0.0, plugin version 1.0.0, with DLL SHA-256 `78c3777b5aed2bee0ee41e968d93d40f59b4d1077daf6f846e67a11fb1bc27bc`. The startup diagnostic reads the color of a material whose shader can lack the `_Color` property. The companion keeps the shader name in the log and skips the color read.

Build with .NET 8 and the installed game and BepInEx references.

```bash
bash companions/ModConfMenuDiagnostics/build.sh "/path/to/The Planet Crafter/Planet Crafter_Data/Managed" "/path/to/BepInEx/core"
dotnet run --project companions/ModConfMenuDiagnostics/tests/LeaseTests.csproj
```

Package `build/ModConfMenuDiagnostics.dll` under `BepInEx/patchers` as a separate managed component. Player Sync grants a short lease under `BepInEx/PlayerSync/leases/modconfmenu-diagnostics.txt` with the release version `0.1.0`, baseline DLL SHA-256, companion SHA-256 and expiration as UTC Unix seconds, one value per line. The companion requires a current lease with at most 90 seconds remaining and the exact supported DLL. Look for its status in the BepInEx log.

BepInEx 5 exposes the Managed game assemblies to standard preloader patches. The companion observes assembly loading from the preloader's finalization hook and registers a Harmony prefix in memory when BepInEx loads the matching ModConfMenu DLL. BepInEx then creates ModConfMenu normally. Removing the companion or stopping lease renewal ends the fix on the next restart. A newer author DLL falls outside the supported baseline and loads normally.

The build and lease tests have passed. Loading the proof through a mod manager and confirming the startup diagnostic in Unity still need a runtime test.
