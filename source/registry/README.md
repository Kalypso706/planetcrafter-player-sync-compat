# Player Sync package registry

[Signed index](index.json) · [Live status](https://playersync.active-iq.com/api/addons) · [Change history](https://github.com/supere989/planetcrafter-player-sync/commits/main/registry/index.json)

The index lists the supported add-on versions and their distribution channels. Each entry identifies one DLL and two manager-specific archives. The release archives have different layouts and checksums. Both must contain the same reviewed DLL. The only initial entry is the F7 reporting bridge. It is independent of any repair.

For the Player Sync bridge, choose [Nexus Mods for Vortex](https://www.nexusmods.com/planetcrafter/mods/338) or [Thunderstore for r2modman and Thunderstore Mod Manager](https://thunderstore.io/c/the-planet-crafter/p/supere989/PlanetCrafterPlayerSync/). These listings went live after the immutable 0.4.0 entry was signed. Its download links still point to the verified GitHub archives.

## How to publish

1. Keep the original mod intact. Create a companion with a stable BepInEx GUID and an independent package name. Check the target GUID, original SHA-256 and authorization before changing behavior. Skip unsupported versions. Verify that disabling the companion restores the original behavior on restart.
2. For a GitHub mod, [open the source repair upstream](../docs/upstream.md) and record its repository and pull request. Keep any private logs, player names and screenshots out of the public record.
3. Build and test both manager packages. Confirm the archive layout suits the type of add-on. A plugin belongs under plugins and a preloader belongs under patchers. Keep version numbers aligned across the DLL, release and manager manifests.
4. Upload the archives as versioned GitHub release assets. Verify the downloaded hashes. Include a native listing URL only after publishing and verifying the native listing. Keep IDs, author namespaces and manager package names consistent between releases.
5. [Sign the listing](../cmd/registryctl/README.md). Submit an index change for review. The service verifies the complete index, checks upstream merges and notifies clients. Signed entries are immutable within an ID and version. Publish a new version to change them.
6. Remove an entry to withdraw that release. A confirmed upstream merge also withdraws it. The running service remembers withdrawals. Keep retired versions out of the index to preserve that decision across clean installations.

## What removal means

Use the manager's disable or uninstall control to remove a companion. Player Sync can stop authorizing it. It never needs to uninstall a managed file itself. A repair already loaded into memory can last until the game exits. A missing or expired authorization prevents the example companion from activating on the next launch. Start the desktop before starting the game for companions that require authorization.

The catalogue is a separate update channel. ZIP imports let managers own files. They do not register a Nexus file chain or publish a Thunderstore release.
