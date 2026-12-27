# Author a live behavior recipe

Use [the HUD power sample](hud-power.sample.json) as an unsigned draft. The reviewed HUD Metrics build displays remaining power as capacity minus usage. The sample keeps that arithmetic as a guard and displays usage over capacity. The exact DLL digest binds the recipe to the reviewed build.

Set a fresh Unix-second expiration and the next revision before publishing. Keep the sample's field names and ordering. To revoke a recipe, set `revoked` to `true`, increment the revision, and set `pattern`, `guard`, and `output` to empty strings.

```bash
kwsecret exec -e PLAYER_SYNC_SESSION_SIGNING_SEED=FOLDER/ENTRY -- \
  go run ./cmd/recipefeed -in draft.json -out hud-power.recipe.json
go run ./cmd/recipefeed -verify hud-power.recipe.json
```

The signer verifies the envelope with the embedded public session release key before writing the new file. The verification command shows the recipe ID, revision, and payload hash. Signatures cover the canonical payload with a live recipe prefix. Desktop update signatures use a different prefix.
