# Packaging the desktop release

## Building the 0.6.1 desktop app

Use Go 1.25, Bash and Python 3.11 or newer to build the Windows and Linux x64 ZIPs. Download `electron-v45.8.2-linux-x64.zip` and `electron-v45.8.2-win32-x64.zip` from the [Electron 45.8.2 release](https://github.com/electron/electron/releases/tag/v45.8.2). Put them in `build/electron-runtime` or supply their directory with `--electron-dir`. The packager checks both archives against pinned SHA-256 hashes before using their contents.

```sh
PLAYER_SYNC_BUILD_DIR=build/desktop-0.6.1 bash deploy/build.sh
PLAYER_SYNC_BUILD_DIR=build/desktop-0.6.1 python3 deploy/package.py --electron-candidate
```

The ZIPs and `SHA256SUMS.txt` land in `dist/desktop-0.6.1`. Each ZIP contains the Electron runtime and licenses, the persistent launcher, the desktop window and the bundled monitor. The packager uses only the pinned runtime, checked-in window files and built launcher and monitor. Keep snapshots, settings and logs out of release archives.

Verify checksums, extract the entire ZIP and start `player-sync.exe` or `./player-sync`. Check that the dashboard appears in the app window. Close the window and reopen it from the tray. Confirm that a second launch focuses the same window. An already-running compatible monitor should stay running after **Quit**. When the app starts its own monitor, **Quit** should stop it. The bundled app needs no separate Electron installation.

Package the tested 0.5.2 bridge with `deploy/build_bridge.py` and use the same archives for Full-Auto and individual downloads. Keep private ModPacks out of release directories.

## Full-Auto edition

Build the three bridge packages once into a fresh directory as described below. Use these same files for the individual downloads and both Full-Auto builds.

```sh
PLAYER_SYNC_BUILD_DIR=build/auto PLAYER_SYNC_FULL_AUTO_BRIDGE_DIR=dist/bridge bash deploy/build.sh
PLAYER_SYNC_BUILD_DIR=build/auto python3 -B deploy/package.py --full-auto --bridge-dir dist/bridge --output dist/auto
```

Verify both editions on each platform. The Full-Auto monitor contains the manager archives and the desktop checks the monitor edition and version before attaching. Verify the installed DLL against the release archive and check the startup log after launching the game. Publish four desktop ZIPs, three add-on ZIPs and one combined checksum list. Verify the published downloads before signing the active registry entry. The historical 0.2.0 listing is retained for rebuilding older packages.

## Publishing a desktop update

Use the 0.5.3 or newer launcher for both editions. An older installation needs one manual download. Extract into a writable folder separate from earlier releases. Keep the original launcher as the shortcut target. It selects a verified bundle from the hidden update folder on later launches. The app needs its bundled monitor for automatic updates. Quit any independently managed desktop monitor before switching installations.

1. Test the launcher, desktop and signed feed on Windows and Linux. Verify both editions and confirm that a failed trial returns to the previous working desktop.
2. Upload the four matching desktop ZIPs to a stable GitHub release tagged with a lowercase v followed by the numeric version. Verify the downloads against local SHA-256 values. Keep the F7 version independent.
3. Use [the desktop signing command](https://github.com/supere989/planetcrafter-player-sync/blob/2c412fadbb5820c9d009740082381b6fe843fd5a/cmd/registryctl/README.md) with the verified assets. Review the diff for `registry/desktop.json`, verify it against the official public key and publish it on main after the release is public. Keep the private signing seed outside the repository.
4. Check Overview for the current version and staged update. Quit from the tray, close the game and reopen through the original launcher. Verify both the window and monitor version. A failed trial must leave the previous build usable. For a defective public release, publish a corrected higher version. Clients reject downgrades.

## Rebuilding the 0.3.1 monitor preview

Run `bash deploy/build.sh` and `python3 deploy/package.py --desktop-candidate` for the earlier monitor-only ZIPs in `dist/desktop-0.3.1`.

## Rebuilding 0.2.1

Version 0.2.1 changes the desktop app. It reuses the signed version 0.2.0 F7 add-on exactly as published. The previous release files and signed registry entry stay in place.

Build the desktop executables and package the release.

```sh
bash deploy/build.sh
python3 deploy/package.py
```

The packager reads the existing Vortex and Thunderstore ZIPs from `dist/v0.2.0`. In a fresh checkout, download those assets from the [0.2.0 release](https://github.com/supere989/planetcrafter-player-sync/releases/tag/v0.2.0). Point `python3 deploy/package.py --bridge-dir /path/to/downloaded/assets` at the download folder. When `PLAYER_SYNC_BUILD_DIR` is set, the build and packager both use it as the location of the platform executables.

Each reused ZIP and its embedded DLL must match the hashes in the signed [registry entry](https://github.com/supere989/planetcrafter-player-sync/blob/2c412fadbb5820c9d009740082381b6fe843fd5a/registry/index.json). The packager does not rerender the icon, recompile the add-on or recompress its archives.

The new `dist/v0.2.1` folder contains Windows and Linux player ZIPs, separate F7 add-on ZIPs, and `SHA256SUMS.txt`. `PlanetCrafterPlayerSync-0.2.0-modconfmenu.zip` is an alternate filename for the Vortex ZIP. Both contain the same signed F7 add-on. Install one copy through the tool you already use.

## Packaging a new F7 bridge

Update the plugin version and `deploy/manager/manifest.json` together. Build the plugin with your local game references and install `rsvg-convert` to render the manager icon.

```sh
bash plugin/build.sh "/path/to/Planet Crafter_Data/Managed" "/path/to/BepInEx/core" "/path/to/ModConfMenu.dll"
python3 deploy/build_bridge.py dist/bridge-candidate --plugin build/PlayerSyncPlugin.dll
```

Use a new output directory for each candidate. Pass the exact DLL from that build and verify that its BepInPlugin version matches the manifest. The builder produces both manager ZIPs, a byte-identical copy of the Vortex ZIP for ModConfMenu, and checksums. Review those exact files before publishing and signing their hashes in the [package registry](https://github.com/supere989/planetcrafter-player-sync/tree/2c412fadbb5820c9d009740082381b6fe843fd5a/registry/).
