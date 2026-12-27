# Sign a reviewed repair

Set `PLAYER_SYNC_SIGNING_SEED` through your secret manager. Its value is the standard base64 encoding of a 32-byte Ed25519 seed. On the release workstation use KWallet through `kwsecret exec`.

```bash
go build -o ./build/patchctl ./cmd/patchctl
kwsecret exec -e PLAYER_SYNC_SIGNING_SEED=PlanetCrafterPlayerSync/SigningSeed -- \
  ./build/patchctl key
kwsecret exec -e PLAYER_SYNC_SIGNING_SEED=PlanetCrafterPlayerSync/SigningSeed -- \
  ./build/patchctl sign \
  -id example-fix -mod Example.dll -version 1.2.3 \
  -before original/Example.dll -after reviewed/Example.dll \
  -notes 'Explain the fix and test results.' \
  -pr https://github.com/owner/repo/pull/123 > patch.json
```

`key` prints the public verification key. Distribute that key through a trusted channel so players can pin it. Use the same key on the coordination service. `sign` prints the signed repair manifest and its reversible binary delta. Make sure you have permission to distribute changes to the mod. Use an upstream pull request URL for GitHub projects.

Repair records live under `BepInEx/PlayerSync/repairs`. Leave them in place while any repair is active. They carry the delta required for undo. Player Sync checks the exact original and result hashes and refuses symbolic links, Windows reparse points, and unexpected DLL versions. Close the game and your mod manager before applying or undoing repairs.

For Vortex hard-link deployments, Player Sync replaces the deployed DLL path with an independent file. The staging file retains its original bytes. Undo restores the deployed bytes. Vortex can restore the hard link when it redeploys. If a mod manager installs a newer DLL, the repair journal shows a conflict and preserves the newer file.
