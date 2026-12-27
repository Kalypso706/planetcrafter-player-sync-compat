#!/usr/bin/env bash
set -euo pipefail
if [[ $# != 3 ]]; then
    echo "Usage: bash build.sh GAME_MANAGED BEPINEX_CORE NEW_OUTPUT_DIRECTORY" >&2
    exit 2
fi
managed=$(cd "$1" && pwd)
core=$(cd "$2" && pwd)
mkdir -- "$3"
output=$(cd "$3" && pwd)
cd "$(dirname "$0")"
sdk=$(dotnet --list-sdks | awk '$1 ~ /^8\./ {v=$1; path=$0; sub(/^[^[]*\[/,"",path); sub(/\]$/,"",path)} END {if(v) print path "/" v}')
compiler="$sdk/Roslyn/bincore/csc.dll"
[[ -f "$compiler" ]] || { echo "Install the .NET 8 SDK." >&2; exit 1; }
refs=()
for dll in "$managed"/{mscorlib,netstandard,System,System.Core,Assembly-CSharp,UnityEngine,UnityEngine.CoreModule,UnityEngine.UI,UnityEngine.UIModule,Unity.Netcode.Runtime}.dll "$core"/{BepInEx,0Harmony}.dll; do
    [[ -f "$dll" ]] || { echo "Missing assembly $dll" >&2; exit 1; }
    refs+=("-r:$dll")
done
stage="$output/package"
mkdir -p "$stage/plugins"
dotnet "$compiler" -nologo -noconfig -nostdlib+ -langversion:latest -optimize+ -deterministic+ -target:library \
    -out:"$stage/plugins/ExchangeShuttleControl.dll" "${refs[@]}" ./*.cs
cp -- manifest.json README.md "$stage/"
rsvg-convert --width 256 --height 256 --output "$stage/icon.png" icon.svg
archive=Local-ExchangeShuttleControl-1.0.0.zip
(cd "$stage" && zip -q -X "$output/$archive" manifest.json README.md icon.png plugins/ExchangeShuttleControl.dll)
(cd "$output" && sha256sum "$archive" package/plugins/ExchangeShuttleControl.dll > SHA256SUMS)
