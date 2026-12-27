# PlanetCrafter Player Sync

Check your mod setup with a friend before joining the same world in *The Planet Crafter*. The host selects a profile, the guest reviews the required files, and both players can check their setup before starting the game.

## Choose a version

| Version | Where to get it | When to use it |
| --- | --- | --- |
| **0.7.3 multiplayer preview** | [Nexus Mods files](https://www.nexusmods.com/planetcrafter/mods/338?tab=files) · [Changelog](https://www.nexusmods.com/planetcrafter/mods/338) | Temporary sessions, profile checks and experimental Steam invitations |
| **0.6.1 stable** | [Windows and Linux downloads](https://github.com/supere989/planetcrafter-player-sync/releases/tag/v0.6.1) · [Stable guide](https://github.com/supere989/planetcrafter-player-sync/blob/v0.6.1/README.md) | The full desktop with its report inbox, repair catalogue and signed updates |

**Before upgrading** — On December 23, 2026, Nexus quarantined both 0.7.3 desktop archives. We requested a review. Check the Files page for current availability. Keep your existing desktop and bridge together until everyone can install the matching pair. The F7 bridge alone cannot run a session.

![Player Sync 0.7.3 showing Steam host mode, launch checks and a demonstration profile](../../../docs/player-sync-0.7.3.png)

## Set up 0.7.3 on both computers

1. Close the game and quit Player Sync from the tray. Extract the entire desktop ZIP into a separate writable folder outside the game. Run `player-sync.exe` on Windows or `./player-sync` on Linux.
2. In **Game setup**, select the installation you play. If you use Vortex, deploy first. Choose **Check dependencies** and confirm BepInEx 5 and [ModConfMenu](https://www.nexusmods.com/planetcrafter/mods/300) with action contract 1 are installed.
3. Enable one copy of `PlayerSyncPlugin.dll` in your active profile. Use the included package for your manager or the separate Vortex bridge. Check that the desktop and plugin both show **0.7.3**.
4. Select a saved profile or create one from deployed mods. Review the target before activating changes. Choose **Check launch**.

The preview shares saved settings and profiles with the stable app. Run one desktop at a time. Updates are manual. Keep the stable installation in a separate folder if you use its support tools.

## Play together

**With a session code** — Choose **Host a session** and share the code privately. The guest chooses **Join with a code**, reviews the files and can decline. Approved files are staged in a temporary setup. Once both sides confirm readiness, select **Play** and join the host in game. Exit the game and end the session to return to your usual setup.

**With a Steam invitation** — Enter the world, select **Host via Steam** and invite the guest from the game. Use **Review friend** to verify the account before sharing. The guest can decline changes or approve a restart after exiting normally. Steam must load the bridge on launch. This flow still needs live two-player verification.

Only share mods you have permission to distribute. Use trusted sources. File hashes verify that the bytes match. They cannot guarantee safety or compatibility.

## Reporting and local recordings

- Review **F7 → Player Sync → Reporting** before playing. Existing settings carry over. With automatic reporting enabled, redacted summaries go to `playersync.active-iq.com` after a countdown. Each error type prompts once per launch. Eligible repeats are counted and sent in quiet batches. Choose local logging to keep reports on your PC.
- Use **Report a bug** to inspect captured errors. Unconfirmed reports stay local. The preview omits the full desktop report inbox.
- **Research Mode** defaults to off. Start or stop recording in ModConfMenu. Recordings stay under `PlayerSync/Research` in the local save folder. Keep the numbered 32 MiB parts together. Recording stops at 1 GiB or 2,048 folder entries and preserves previous captures.

## Get started with the full desktop

1. Extract the complete Windows or Linux desktop archive. Start **player-sync.exe** on Windows or **./player-sync** on Linux.
2. Open **Overview** and select the mod manager and installation you use. Deploy Vortex changes first. Follow the setup checks for BepInEx, ModConfMenu and the matching Player Sync bridge.
3. Create or select a profile. Review the target and required mods before applying changes. Use the same desktop and bridge versions as your friend.

For the full desktop's reporting, repairs and Steam Friends controls, see the [0.6.1 guide](https://github.com/supere989/planetcrafter-player-sync/blob/v0.6.1/README.md).

## Build and operate

### Build 0.7.3 on Linux

Install Bash, Go 1.25, Python 3.11 or later, .NET SDK 8 and rsvg-convert. Supply your own game installation, BepInEx 5 core folder and ModConfMenu DLL. These third-party game files are build references only.

Download electron-v45.8.2-linux-x64.zip and electron-v45.8.2-win32-x64.zip from https://github.com/electron/electron/releases/tag/v45.8.2 into a directory. The packager verifies their pinned SHA-256 values.

From this source directory, replace the example paths below with the local directories and file. Use a fresh output directory on each run.

```bash
mkdir -p build
bash deploy/build_lean_invite.sh build/review073 \
  /path/to/electron-archives \
  "/path/to/The Planet Crafter/Planet Crafter_Data/Managed" \
  /path/to/BepInEx/core \
  /path/to/ModConfMenu.dll
(cd build/review073/packages && sha256sum -c SHA256SUMS.txt)
(cd build/review073/bridge && sha256sum -c SHA256SUMS.txt)
```

The script compiles PlayerSyncPlugin.dll, builds the manager ZIPs, embeds them in the Go monitor, cross-compiles for Windows and Linux x64, then assembles the Electron packages. The internal script name selects the session UI. Archive timestamps can change between builds, including those embedded in the monitor. Compare the plugin, launchers, packaged resources and build inputs when reviewing.

The plugin SHA-256 for the published build is bf95266274962d259a3592ec65a37519ac3a4271ed788c938fb4bc73891ac00e. See https://www.nexusmods.com/planetcrafter/mods/338 for the setup guide and release notes.

[Reviewed Nexus source](https://github.com/supere989/planetcrafter-player-sync/tree/8a1794a7d6c045137b010f1c4d7ec967de5b0a60) · [Signed registry](https://github.com/supere989/planetcrafter-player-sync/tree/2c412fadbb5820c9d009740082381b6fe843fd5a/registry/) · [Maintainer workflow](https://github.com/supere989/planetcrafter-player-sync/blob/2c412fadbb5820c9d009740082381b6fe843fd5a/docs/upstream.md)
