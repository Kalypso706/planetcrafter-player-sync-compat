#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
source "$root/deploy/module_pin.sh"
select_player_sync_module_key "$root"
cd "$root"
export CGO_ENABLED=0
output=${PLAYER_SYNC_BUILD_DIR:-dist}
tools=(player-sync player-sync-launcher player-sync-steam)
private_build=${PLAYER_SYNC_PRIVATE_BUILD:-}
module_pin=
if [[ -n ${PLAYER_SYNC_MODULE_PUBLIC_KEY:-} ]]; then
    module_pin=$(go run deploy/module_pin.go "$PLAYER_SYNC_MODULE_PUBLIC_KEY")
fi
if [[ -z ${PLAYER_SYNC_FULL_AUTO_BRIDGE_DIR:-} ]]; then
    echo "Set PLAYER_SYNC_FULL_AUTO_BRIDGE_DIR to the Player Sync manager archives or run deploy/build_release.sh." >&2
    exit 2
fi
python3 -B deploy/build_bridge.py "$output/full-auto-overlay" --go-overlay "$PLAYER_SYNC_FULL_AUTO_BRIDGE_DIR"
export GOARCH=amd64
for platform in windows linux; do
    ext=
    if [[ $platform == windows ]]; then ext=.exe; fi
    export GOOS=$platform
    for tool in "${tools[@]}"; do
        flags="-s -w"
        if [[ -n $private_build && $tool == player-sync ]]; then
            flags+=" -X planetcrafter-player-sync/internal/desktop.privateBuildNumber=$private_build"
        fi
        if [[ -n $module_pin && $tool == player-sync ]]; then
            flags+=" -X planetcrafter-player-sync/internal/livemodule.publicKeyDER=$module_pin"
        fi
        if [[ $platform == windows && ( $tool == player-sync-launcher || $tool == player-sync-steam ) ]]; then
            flags+=" -H=windowsgui"
        fi
        go build "-overlay=$output/full-auto-overlay/overlay.json" -trimpath -buildvcs=false -ldflags="$flags" -o "$output/$platform/$tool$ext" "./cmd/$tool"
    done
done
