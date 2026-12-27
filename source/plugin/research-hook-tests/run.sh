#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 5 || -e $5 ]]; then
    echo "Usage: bash run.sh MONO_EXECUTABLE MONO_4_5_DIRECTORY BEPINEX_CORE_DIRECTORY GAME_MANAGED_DIRECTORY NEW_TEST_OUTPUT" >&2
    exit 2
fi

mono=$(realpath -e -- "$1")
mono_lib=$(realpath -e -- "$2")
core=$(realpath -e -- "$3")
game=$(realpath -e -- "$4")
output=$5
source_dir=$(cd "$(dirname "$0")/.." && pwd)
mkdir -- "$output"
output=$(realpath -e -- "$output")
sdk=$(dotnet --list-sdks | awk '$1 ~ /^8\./ { v=$1; path=$0; sub(/^[^[]*\[/,"",path); sub(/\]$/,"",path) } END { if (v) print path "/" v }')
compiler="$sdk/Roslyn/bincore/csc.dll"
[[ -f "$compiler" ]]
dotnet "$compiler" -nologo -noconfig -nostdlib+ -langversion:latest -optimize+ -target:exe \
    "-r:$mono_lib/mscorlib.dll" "-r:$mono_lib/System.dll" "-r:$mono_lib/System.Core.dll" \
    "-r:$mono_lib/Facades/netstandard.dll" "-r:$core/0Harmony.dll" "-r:$game/Newtonsoft.Json.dll" \
    "-out:$output/ResearchHookTests.exe" "$source_dir/ResearchRecorder.cs" "$source_dir/ResearchTap.cs" \
    "$source_dir/GameplayActivity.cs" \
    "$source_dir/research-hook-tests/Program.cs"
MONO_PATH="$mono_lib:$core:$game${MONO_PATH:+:$MONO_PATH}" "$mono" "$output/ResearchHookTests.exe"
