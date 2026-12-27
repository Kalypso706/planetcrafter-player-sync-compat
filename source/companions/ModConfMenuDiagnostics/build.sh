#!/usr/bin/env bash
set -euo pipefail
if [[ $# != 2 ]]; then
    echo "Usage: bash companions/ModConfMenuDiagnostics/build.sh GAME_MANAGED_DIRECTORY BEPINEX_CORE_DIRECTORY" >&2
    exit 2
fi
managed=$(cd "$1" && pwd)
core=$(cd "$2" && pwd)
cd "$(dirname "$0")"
sdk=$(dotnet --list-sdks | awk '$1 ~ /^8\./ { v=$1; path=$0; sub(/^[^[]*\[/,"",path); sub(/\]$/,"",path) } END { if (v) print path "/" v }')
compiler="$sdk/Roslyn/bincore/csc.dll"
[[ -f "$compiler" ]] || { echo "Install the .NET 8 SDK to build the companion." >&2; exit 1; }
refs=()
for file in "$managed"/{mscorlib,netstandard,System,System.Core,UnityEngine,UnityEngine.CoreModule,Unity.TextMeshPro}.dll "$core"/{BepInEx,0Harmony,Mono.Cecil}.dll; do
    [[ -f "$file" ]] || { echo "Missing reference: $file" >&2; exit 1; }
    refs+=("-r:$file")
done
mkdir -p ../../build
dotnet "$compiler" -nologo -noconfig -nostdlib+ -langversion:latest -optimize+ -deterministic+ -target:library -out:../../build/ModConfMenuDiagnostics.dll "${refs[@]}" Patcher.cs LeaseGuard.cs
echo "Built build/ModConfMenuDiagnostics.dll"
