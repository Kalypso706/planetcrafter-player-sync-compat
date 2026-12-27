# Sign a live module manifest

Provide a JSON draft in the following field order. Set the exact target plugin ID, version, and DLL hash. Set the entry to the reviewed module's complete CLR class name. Use a new revision and a future expiration in Unix seconds.

```text
schema, id, revision, expires, revoked, target, version, sha256, moduleSha256, entry, summary
```

Leave `moduleSha256` empty when preparing a draft. The signer fills it from the selected DLL, limited to 512 KiB. A previously set digest must match that DLL. For a revocation, set `revoked` to true, use a higher revision, leave both `moduleSha256` and `entry` empty, and omit the `-module` argument. The signed manifest and DLL are separate files.

Keep the dedicated RSA-3072 signing key in KWallet as base64 PKCS#8 DER. The public key command gives the standard-base64 PKIX DER and RSA modulus and exponent. Embed the DER with `-ldflags "-X planetcrafter-player-sync/internal/livemodule.publicKeyDER=PUBLIC_DER"` when building Go tools. Embed the corresponding modulus and exponent in the bridge build.

```bash
kwsecret exec -e PLAYER_SYNC_MODULE_SIGNING_KEY=FOLDER/ENTRY -- \
  go run ./cmd/modulefeed -public-key
kwsecret exec -e PLAYER_SYNC_MODULE_SIGNING_KEY=FOLDER/ENTRY -- \
  ./modulefeed -in draft.json -module reviewed.dll -out review.manifest.json
./modulefeed -verify review.manifest.json -module reviewed.dll
```

The signer checks its signature against the embedded key before writing the manifest. A build without a public key rejects all live modules.

For isolated interoperability tests, run `go run ./cmd/modulefeed -fixtures -out NEW_DIR DRAFT_1 DLL_1 DRAFT_2 DLL_2` from the repository root. Use `-` for the DLL in a revocation pair. The fixture command uses one ephemeral test key and writes signed manifests, public parameters and a Go public-key overlay. It never reads the signing environment variable.
