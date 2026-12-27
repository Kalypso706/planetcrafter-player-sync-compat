#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 4 ]]; then
    echo "Usage: bash build.sh GAME_MANAGED_DIR BEPINEX_CORE_DIR PLAYER_SYNC_PLUGIN_DLL NEW_OUTPUT_DIR" >&2
    exit 2
fi

source_dir=$(cd "$(dirname "$0")" && pwd)
managed_dir=$(realpath -e -- "$1")
bepinex_dir=$(realpath -e -- "$2")
bridge_dll=$(realpath -e -- "$3")
sdk_dir=$(dotnet --list-sdks | awk '$1 ~ /^8\./ { version=$1; path=$0; sub(/^[^[]*\[/,"",path); sub(/\]$/,"",path) } END { if (version) print path "/" version }')
compiler="$sdk_dir/Roslyn/bincore/csc.dll"
if [[ ! -f $compiler ]]; then
    echo "Install the .NET 8 SDK to build Locker Trace." >&2
    exit 1
fi

references=("-r:$bridge_dll")
for reference in "$managed_dir"/{mscorlib,netstandard,System,System.Core,Assembly-CSharp,UnityEngine,UnityEngine.CoreModule}.dll \
                 "$bepinex_dir"/{BepInEx,0Harmony}.dll; do
    if [[ ! -f $reference ]]; then
        printf 'Missing reference: %s\n' "$reference" >&2
        exit 1
    fi
    references+=("-r:$reference")
done

mkdir -- "$4"
output_dir=$(realpath -e -- "$4")
dotnet "$compiler" -nologo -noconfig -nostdlib+ -langversion:latest -optimize+ -deterministic+ -target:library \
    -out:"$output_dir/LockerTrace.dll" "${references[@]}" "$source_dir/LockerTrace.cs"
printf '%s\n' "$output_dir/LockerTrace.dll"
