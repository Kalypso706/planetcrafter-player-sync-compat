#!/usr/bin/env bash
set -euo pipefail
if [[ $# -lt 5 ]]; then
    echo 'Usage: bash build-storage.sh MANAGED CORE STORAGE_SOURCES THEME_SOURCE NEW_OUTPUT [EXTRA_SOURCE ...]' >&2
    exit 2
fi
managed=$(cd "$1" && pwd)
core=$(cd "$2" && pwd)
storage=$(cd "$3" && pwd)
theme=$(realpath -e "$4")
mkdir -- "$5"
output=$(cd "$5" && pwd)
shift 5
sdk=$(dotnet --list-sdks | awk '$1 ~ /^8\./ { v=$1; path=$0; sub(/^[^[]*\[/,"",path); sub(/\]$/,"",path) } END { if (v) print path "/" v }')
refs=()
for file in "$managed"/{mscorlib,netstandard,System,System.Core,Assembly-CSharp,UnityEngine,UnityEngine.CoreModule,UnityEngine.IMGUIModule,UnityEngine.InputLegacyModule,UnityEngine.TextRenderingModule,UnityEngine.UI,UnityEngine.UIModule,UnityEngine.ImageConversionModule,Unity.InputSystem,Unity.Netcode.Runtime,Unity.TextMeshPro}.dll "$core"/{BepInEx,0Harmony}.dll; do
    refs+=("-r:$file")
done
stage="$output/package"
mkdir -p "$stage/plugins"
dotnet "$sdk/Roslyn/bincore/csc.dll" -nologo -noconfig -nostdlib+ -langversion:latest -optimize+ -deterministic+ -target:library \
    -out:"$stage/plugins/StorageLimits.dll" "${refs[@]}" "$storage/StorageLimits.cs" "$storage/StorageRouting.cs" "$storage/StorageQuantityPolicy.cs" "$storage/LogisticQuantityWindow.cs" "$theme" "$@"
cd "$(dirname "$0")"
cp storage/manifest.json storage/README.md "$stage/"
rsvg-convert --width 256 --height 256 --output "$stage/icon.png" icon.svg
(
    cd "$stage"
    zip -q -X "$output/Local-StorageLimits-1.0.2.zip" manifest.json README.md icon.png plugins/StorageLimits.dll
)
