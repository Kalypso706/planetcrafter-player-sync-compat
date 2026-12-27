# Player Sync compile-only contracts

GitHub Actions can compile the plugin with public framework references and the declarations in [api.json](api.json). The catalog contains assembly identities and the exposed API signatures used to compile the plugin. It carries no game binaries, method implementations, or resources. The emitter constructs reference assemblies with inert method bodies. Keep these assemblies out of published archives and game installations.

## Compile without the game

Run from the repository root with the .NET 8 SDK. Use a new reference directory for each run.

```bash
bash deploy/ci_framework.sh build/contracts/refs
dotnet run --project deploy/contracts/Contracts.csproj --configuration Release -- \
  emit deploy/contracts/api.json build/contracts/refs
bash plugin/build.sh build/contracts/refs build/contracts/refs \
  build/contracts/refs/ModConfMenu.dll build/contracts/plugin
```

The release build that introduced this catalog produced the same DLL with the game references and the public contracts. The SHA-256 was `472866fbad18716a6a31a4b6464e065e10ff837054d455da0d7bdd9b247cb5ad`.

## Regenerate after an API change

On a machine with authorized access to the game, BepInEx, and ModConfMenu, start from the same references as `plugin/build.sh`. Discovery reads the plugin's compiler-selected source list and uses Roslyn to identify the required declarations, their types, and relevant compile-time constants. It emits JSON without reading method bodies or copying dependencies into the checkout.

```bash
dotnet run --project deploy/contracts/Contracts.csproj --configuration Release -- \
  discover plugin build/contracts/api.json "${references[@]}"
```

`references` is a Bash array of the absolute reference DLL paths from `plugin/build.sh`, with each file supplied as its own argument. Review the resulting catalog diff. Compile with regenerated contracts and with the original local references, then compare the two plugin DLLs byte-for-byte before replacing `deploy/contracts/api.json`. Steam sessions and game API behavior still require verification with the installed game.
