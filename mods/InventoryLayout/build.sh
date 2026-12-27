#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "$0")"
managed="${1:-$HOME/.local/share/Steam/steamapps/common/The Planet Crafter/Planet Crafter_Data/Managed}"
core="${2:?Pass the BepInEx core directory as argument 2}"
sdk="$(dotnet --list-sdks | awk '$1 ~ /^8[.]/ {v=$1; p=$0; sub(/^[^[]*\[/,"",p); sub(/\]$/,"",p)} END {if(v) print p "/" v}')"
compiler="$sdk/Roslyn/bincore/csc.dll"
[[ -f "$compiler" ]] || { echo 'Install a .NET 8 SDK to build Inventory Layout.' >&2; exit 1; }

refs=()
for file in "$managed"/{mscorlib,netstandard,System,System.Core,Assembly-CSharp,UnityEngine,UnityEngine.CoreModule,UnityEngine.UI,UnityEngine.UIModule,Unity.Netcode.Runtime}.dll "$core"/{BepInEx,0Harmony}.dll; do
    [[ -f "$file" ]] || { echo "Missing reference $file" >&2; exit 1; }
    refs+=("-r:$file")
done

mkdir -p build/plugins
dotnet "$compiler" -nologo -noconfig -nostdlib+ -langversion:latest -optimize+ -deterministic+ -target:library \
    -out:build/plugins/InventoryLayout.dll "${refs[@]}" InventoryLayout.cs LayoutGeometry.cs BackpackViewport.cs ViewportGeometry.cs ViewportDiagnostics.cs
cp README.md manifest.json build/
(
    cd build
    zip -q -X Local-InventoryLayout-1.0.3.zip manifest.json README.md plugins/InventoryLayout.dll
    unzip -t Local-InventoryLayout-1.0.3.zip
    sha256sum Local-InventoryLayout-1.0.3.zip plugins/InventoryLayout.dll
)
