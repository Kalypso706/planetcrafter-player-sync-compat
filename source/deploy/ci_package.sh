#!/usr/bin/env bash
set -Eeuo pipefail

if [[ $# != 1 ]]; then
    printf 'Usage: bash deploy/ci_package.sh PATH/PlayerSyncPlugin.dll\n' >&2
    exit 2
fi
plugin=$(realpath -e -- "$1")
if [[ ! -f "$plugin" || "${plugin##*/}" != PlayerSyncPlugin.dll ]]; then
    printf 'Supply the compiled PlayerSyncPlugin.dll from the bridge build.\n' >&2
    exit 2
fi

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"
output="$root/build/release100"
assets="$root/build/release-assets"
step="preflight"
summary=${GITHUB_STEP_SUMMARY:-}

note() {
    printf '%s\n' "$1"
    if [[ -n "$summary" ]]; then
        printf '%s\n' "$1" >> "$summary"
    fi
}

trap 'status=$?; note "- Failed at $step (exit $status)." >&2; exit "$status"' ERR
note "## PlayerSync desktop packages"
for tool in curl dotnet go node python3 rsvg-convert sha256sum unzip; do
    command -v "$tool" > /dev/null
done
for destination in "$output" "$assets"; do
    if [[ -e "$destination" || -L "$destination" ]]; then
        note "- Output path already exists. Start with a fresh build directory." >&2
        exit 2
    fi
done
mkdir -p "$output/electron"
version=$(PYTHONPATH="$root/deploy" python3 -B -c \
    'from pathlib import Path; from build_bridge import manager_bridge_version; print(manager_bridge_version(Path.cwd()))')

step="manager packaging"
python3 -B deploy/build_bridge.py "$output/bridge" --plugin "$plugin"
bridge="$output/bridge/PlanetCrafterPlayerSync-$version-vortex.zip"
note "- Built 3 manager ZIPs for PlayerSync $version."

step="Electron download and verification"
# Read both download names and hashes from the packaging policy.
electron_runtimes=$(PYTHONPATH="$root/deploy" python3 -B -c '
from package import ELECTRON_RUNTIMES, ELECTRON_VERSION
for target, digest in ELECTRON_RUNTIMES.values():
    name = f"electron-v{ELECTRON_VERSION}-{target}-x64.zip"
    print(f"{name} {digest} https://github.com/electron/electron/releases/download/v{ELECTRON_VERSION}/{name}")
')
runtime_count=0
while read -r name digest url; do
    curl --fail --location --silent --show-error --retry 3 --connect-timeout 20 --max-time 300 \
        --proto '=https' --proto-redir '=https' --output "$output/electron/$name" "$url"
    printf '%s  %s\n' "$digest" "$name" | (cd "$output/electron" && sha256sum --check --strict)
    runtime_count=$((runtime_count + 1))
done <<< "$electron_runtimes"
test "$runtime_count" -eq 2
note "- Verified both pinned Electron downloads."

step="desktop cross-compilation"
PLAYER_SYNC_BUILD_DIR="$output/desktop" PLAYER_SYNC_FULL_AUTO_BRIDGE_DIR="$output/bridge" \
    bash deploy/build.sh
note "- Built 6 desktop executables for Windows and Linux, including the Steam launch helpers."

step="mod error reporting"
dotnet run --project tests/error-prompt --configuration Release
dotnet run --project plugin/delivery-tests --configuration Release
export PLAYER_SYNC_TEST_DELIVERY_DLL="$root/plugin/delivery-tests/bin/Release/net8.0/DeliveryTests.dll"
test -s "$PLAYER_SYNC_TEST_DELIVERY_DLL"

step="live repair catalog and host approvals"
dotnet run --project plugin/drone-cargo-tests --configuration Release
dotnet run --project plugin/repair-tests --configuration Release
catalog_digest=$(dotnet run --project plugin/repair-tests --configuration Release --no-build -- --catalog-sha256)
printf '%s  %s\n' "$catalog_digest" internal/liverepair/catalog.json | sha256sum --check --strict
dotnet run --project plugin/repair-channel-tests --configuration Release
export PLAYER_SYNC_TEST_REPAIR_CHANNEL_DLL="$root/plugin/repair-channel-tests/bin/Release/net8.0/RepairChannelTests.dll"
test -s "$PLAYER_SYNC_TEST_REPAIR_CHANNEL_DLL"

step="Go overlay tests"
# These fixtures require access to an installed game or downloaded mods.
unset PLAYER_SYNC_TEST_HOST_ROOT PLAYER_SYNC_TEST_MENU_ZIP PLAYER_SYNC_TEST_BEPINEX_RELEASE
export PLAYER_SYNC_SESSION_BRIDGE="$bridge"
overlay="$output/desktop/full-auto-overlay/overlay.json"
go test -json -count=1 -timeout=120s -overlay="$overlay" ./... | tee "$output/go-tests.jsonl"
go_summary=$(python3 -B - "$output/go-tests.jsonl" <<'PY'
import collections
import json
import sys

counts = collections.Counter()
required = {"TestModDiagnosticsBridgeRoundTrip", "TestRepairChannelBridgeRoundTrip",
            "TestRepairPeerTwoDesktopsPassConsentAndGameAcknowledgement"}
with open(sys.argv[1], encoding="utf-8") as stream:
    for line in stream:
        event = json.loads(line)
        if event.get("Test") and event.get("Action") in {"pass", "fail", "skip"}:
            counts[event["Action"]] += 1
            if event["Action"] == "pass":
                required.discard(event["Test"])
if required:
    raise SystemExit("Required bridge or host consent test missing: " + ", ".join(sorted(required)))
if not counts["pass"] or counts["fail"]:
    raise SystemExit("Go test report is incomplete or includes failures")
print(f'{counts["pass"]} passed, {counts["skip"]} skipped, 0 failed')
PY
)
note "- Go overlay tests including subtests. $go_summary."
note "- Verified four ordinary reports, three inventory incidents, two reports with gameplay context and two drone cargo reports through the bridge, desktop and offline service handler."
note "- Verified matching repair catalogs, host approvals and game acknowledgements with the compiled bridge and isolated desktop peers."

step="Node tests"
node --test --test-reporter=tap desktop-shell/policy.test.cjs tests/*.test.cjs | tee "$output/node-tests.tap"
node_summary=$(awk '
    /^# pass [0-9]+$/ { passed = $3 }
    /^# fail [0-9]+$/ { failed = $3 }
    /^# skipped [0-9]+$/ { skipped = $3 }
    END {
        if (passed < 1 || failed != "0" || skipped == "") exit 1
        printf "%d passed, %d skipped, 0 failed", passed, skipped
    }
' "$output/node-tests.tap")
note "- Node tests. $node_summary."

step="offline protocol lab"
python3 -B tests/player_sync_lab.py --bridge "$bridge" --json "$output/offline-lab.json"
lab_count=$(python3 -B - "$output/offline-lab.json" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as stream:
    report = json.load(stream)
scenarios = report["scenarios"]
if not scenarios or not report["passed"] or not all(scenario["passed"] for scenario in scenarios):
    raise SystemExit("Offline lab report is incomplete or includes failures")
print(len(scenarios))
PY
)
note "- Offline protocol lab. $lab_count scenarios passed."

step="desktop packaging"
PLAYER_SYNC_BUILD_DIR="$output/desktop" python3 -B deploy/package.py \
    --bridge-dir "$output/bridge" --electron-dir "$output/electron" --output "$output/packages"

step="release artifact verification"
staged="$output/release-assets"
mkdir "$staged"
manager_archives=(
    "PlanetCrafterPlayerSync-$version-vortex.zip"
    "PlanetCrafterPlayerSync-$version-thunderstore.zip"
    "PlanetCrafterPlayerSync-$version-modconfmenu.zip"
)
desktop_archives=(
    "PlanetCrafter-Player-Sync-Full-Auto-$version-linux-x64.zip"
    "PlanetCrafter-Player-Sync-Full-Auto-$version-windows-x64.zip"
    "PlanetCrafter-Player-Sync-Vortex-Profiles-$version.zip"
)
(
    cd "$output/bridge"
    sha256sum --check --strict SHA256SUMS.txt
    cp -- "${manager_archives[@]}" "$staged/"
)
(
    cd "$output/packages"
    sha256sum --check --strict SHA256SUMS.txt
    cp -- "${desktop_archives[@]}" "$staged/"
)
(
    cd "$staged"
    archives=("${desktop_archives[@]}" "${manager_archives[@]}")
    for archive in "${archives[@]}"; do
        unzip -tq "$archive"
    done
    sha256sum -- "${archives[@]}" > SHA256SUMS.txt
    sha256sum --check --strict SHA256SUMS.txt
)
mv --no-clobber --no-target-directory -- "$staged" "$assets"
test ! -e "$staged"
note "- Verified 6 ZIPs and the combined SHA256SUMS.txt in build/release-assets."
