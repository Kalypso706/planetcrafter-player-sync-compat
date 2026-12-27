#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 5 ]]; then
    echo "Usage: bash deploy/build_release.sh NEW_OUTPUT_DIRECTORY ELECTRON_ZIP_DIRECTORY GAME_MANAGED_DIRECTORY BEPINEX_CORE_DIRECTORY MODCONFMENU_DLL" >&2
    exit 2
fi

root=$(cd "$(dirname "$0")/.." && pwd)
source "$root/deploy/module_pin.sh"
select_player_sync_module_key "$root"
electron=$(realpath -e -- "$2")
managed=$(realpath -e -- "$3")
core=$(realpath -e -- "$4")
menu=$(realpath -e -- "$5")
mkdir -- "$1"
output=$(realpath -e -- "$1")

bash "$root/plugin/build.sh" "$managed" "$core" "$menu" "$output/plugin"
python3 -B "$root/deploy/build_bridge.py" "$output/bridge" --plugin "$output/plugin/PlayerSyncPlugin.dll"
PLAYER_SYNC_BUILD_DIR="$output/desktop" PLAYER_SYNC_FULL_AUTO_BRIDGE_DIR="$output/bridge" \
    bash "$root/deploy/build.sh"
PLAYER_SYNC_BUILD_DIR="$output/desktop" python3 -B "$root/deploy/package.py" \
    --bridge-dir "$output/bridge" --electron-dir "$electron" --output "$output/packages"
