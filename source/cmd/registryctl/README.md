# Sign an add-on listing

Build and test both manager ZIPs, then upload them as assets on the project's GitHub release. Record the SHA-256 digest for each archive and the DLL that both archives carry. Include the BepInEx GUID of that DLL.

For a repair add-on, set `target` to the installed DLL basename, `target_guid` to its BepInEx GUID, and `before` to its original SHA-256 digest. Set `upstream` to the GitHub owner and repository when the project has one. Set `pr` to the pull request for the same fix. The `player-sync` entry documents the F7 bridge and leaves the target fields empty.

For `vortex_url` and `thunderstore_url`, use the full download URLs of the ZIPs under this repository's GitHub Releases. The UI can also link to manager pages through the optional `vortex_listing` and `thunderstore_listing` fields.

```sh
go build -o ./build/registryctl ./cmd/registryctl
kwsecret exec -e PLAYER_SYNC_SIGNING_SEED=PlanetCrafterPlayerSync/SigningSeed -- \
  ./build/registryctl sign < unsigned-addon.json > signed-addon.json
```

Add the signed object to the registry array. Leave its fields intact so clients can verify its signature. Use the same trusted verification key as for repair deltas. The command rejects unknown fields, multiple JSON objects, and existing signatures.

## Sign a stable desktop feed

After the four desktop ZIPs are published and their release checksums match,
run the signer with the verified local asset directory. Use a numeric stable
version such as `0.5.3`. The directory must contain both Windows and Linux x64
archives for the standard and Full-Auto editions.

```sh
kwsecret exec -e PLAYER_SYNC_SIGNING_SEED=PlanetCrafterPlayerSync/SigningSeed -- \
  ./build/registryctl sign-desktop 0.5.3 dist/desktop-release > signed-desktop.json
```

Review and publish the signed JSON at `registry/desktop.json`. The signature
covers the version and every asset's edition, platform, length and SHA-256.
The desktop derives the download URLs from the official GitHub repository.
