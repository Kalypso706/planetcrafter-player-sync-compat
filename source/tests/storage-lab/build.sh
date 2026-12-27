#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 3 || ! -d "$3" ]]; then
    echo "Usage: bash tests/storage-lab/build.sh GAME_MANAGED_DIR BEPINEX_CORE_DIR EXISTING_LAB_OUTPUT_DIR" >&2
    exit 2
fi

managed=$(cd "$1" && pwd)
core=$(cd "$2" && pwd)
output=$(cd "$3" && pwd)/PlayerSyncStorageLab.dll
source_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
if [[ -e "$output" || -L "$output" ]]; then
    echo "Use a fresh lab output directory." >&2
    exit 2
fi

sdk=$(dotnet --list-sdks | awk '$1 ~ /^8\./ { v=$1; path=$0; sub(/^[^[]*\[/,"",path); sub(/\]$/,"",path) } END { if (v) print path "/" v }')
compiler="$sdk/Roslyn/bincore/csc.dll"
if [[ ! -f "$compiler" ]]; then
    echo "The .NET 8 SDK is required by the lab probe." >&2
    exit 1
fi

refs=()
for assembly in "$managed"/{mscorlib,netstandard,System,System.Core,Assembly-CSharp,UnityEngine,UnityEngine.CoreModule,UnityEngine.IMGUIModule,UnityEngine.UI,UnityEngine.UIModule,Unity.Netcode.Runtime}.dll "$core"/{BepInEx,0Harmony}.dll; do
    if [[ ! -f "$assembly" ]]; then
        echo "A required game or BepInEx assembly is missing." >&2
        exit 1
    fi
    refs+=("-r:$assembly")
done

dotnet "$compiler" -nologo -noconfig -nostdlib+ -langversion:latest -optimize+ -deterministic+ \
    -target:library -out:"$output" "${refs[@]}" "$source_dir/StorageProbe.cs"
echo "Built PlayerSyncStorageLab.dll for the private lab."
