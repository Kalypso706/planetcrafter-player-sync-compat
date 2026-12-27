# Private desktop updates

## First installation

Use the kit for your operating system. Keep an untouched copy of the previous installation. Extract the desktop ZIP into its own writable directory and use the top-level launcher, `player-sync.exe` on Windows or `./player-sync` on Linux. Older builds without private update support require this step once.

Finish the current game before switching plugins. On managed profiles, use your manager to replace the bridge and install the gameplay packages. Vortex users should enable and deploy the three files in Mods. In r2modman, import the three local ZIPs. Both players should confirm that the same bridge and gameplay builds loaded. Start a new session and use a fresh Steam invitation.

## Applying a later private release

Copy the two files inside the new kit's Desktop directory into the running installation's `.player-sync-session/inbox` directory. Copy the intact platform ZIP first and `desktop.json` last. A shared kit is the delivery mechanism for this preview. The updater makes no public release or peer-to-peer broadcast.

The desktop verifies the private signature and the selected archive's size, digest and package identity before staging it. Keep using the same launcher. Allow the desktop to become idle after leaving the game and finishing any work. A failed startup trial leaves the previous version available. Keep the installation directory and its hidden update state together.

## What changes during play

The bridge can apply changes to supported repair controls already built into the running plugin. Settings such as trade routes and item limits can change after the corresponding plugins are installed. New DLL code takes effect on the next game start. Do not deploy replacement files into a running world.

The private feed signs the desktop ZIP, including the embedded bridge. The standalone gameplay archives are separate manager imports. Compare the kit checksum through a trusted channel before using them. Updating the desktop does not authorize a host to replace a guest's installed mods.
