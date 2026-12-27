#!/usr/bin/env bash
set -euo pipefail
if [[ $# != 3 && $# != 4 ]]; then
    echo "Usage: bash plugin/build.sh GAME_MANAGED_DIRECTORY BEPINEX_CORE_DIRECTORY MODCONFMENU_DLL [OUTPUT_DIRECTORY]" >&2
    exit 2
fi
root=$(cd "$(dirname "$0")/.." && pwd)
source "$root/deploy/module_pin.sh"
select_player_sync_module_key "$root"
managed=$(cd "$1" && pwd)
core=$(cd "$2" && pwd)
menu=$(cd "$(dirname "$3")" && pwd)/$(basename "$3")
if [[ $# == 4 ]]; then
    mkdir -p "$4"
    output=$(cd "$4" && pwd)
else
    output="$(cd "$(dirname "$0")" && pwd)/../build"
fi
cd "$(dirname "$0")"
sdk=$(dotnet --list-sdks | awk '$1 ~ /^8\./ { v=$1; path=$0; sub(/^[^[]*\[/,"",path); sub(/\]$/,"",path) } END { if (v) print path "/" v }')
compiler="$sdk/Roslyn/bincore/csc.dll"
[[ -f "$compiler" ]] || { echo "Install the .NET 8 SDK to build the Player Sync add-on." >&2; exit 1; }
refs=()
if [[ -n ${PLAYER_SYNC_MODULE_PUBLIC_KEY:-} ]]; then
    go run ../deploy/module_pin.go "$PLAYER_SYNC_MODULE_PUBLIC_KEY" >/dev/null
    refs+=("-resource:$PLAYER_SYNC_MODULE_PUBLIC_KEY,PlayerSync.ModuleKey.v1")
fi
refs+=("-r:$managed/Newtonsoft.Json.dll")
for file in "$managed"/{mscorlib,netstandard,System,System.Core,Assembly-CSharp,UnityEngine,UnityEngine.CoreModule,UnityEngine.IMGUIModule,UnityEngine.TextRenderingModule,UnityEngine.ScreenCaptureModule,UnityEngine.ImageConversionModule,UnityEngine.JSONSerializeModule,UnityEngine.UI,UnityEngine.UIModule,UnityEngine.InputLegacyModule,Unity.Collections,Unity.InputSystem,Unity.Netcode.Runtime,com.rlabrecque.steamworks.net}.dll "$core"/{BepInEx,0Harmony,Mono.Cecil}.dll "$menu"; do
    [[ -f "$file" ]] || { echo "Missing reference: $file" >&2; exit 1; }
    refs+=("-r:$file")
done
mkdir -p "$output"
dotnet "$compiler" -nologo -noconfig -nostdlib+ -langversion:latest -optimize+ -deterministic+ -target:library \
    -out:"$output/PlayerSyncPlugin.dll" -resource:../internal/liverepair/catalog.json,PlayerSync.Repairs.v1 "${refs[@]}" \
    PlayerSyncPlugin.cs DraftWriter.cs CollisionGuards.cs CollisionPolicy.cs ShortcutGuard.cs DescentGuard.cs \
    LiveRepairPolicy.cs LiveRepairSignals.cs LiveRepairRuntime.cs MenuFontDiagnosticGuard.cs StorageDisplayGuard.cs EmptyInventoryGridGuard.cs \
    DroneDeliveryGuard.cs DroneDeliveryPolicy.cs DroneCargoObserver.cs DroneCargoTrace.cs \
    RepairChannel.cs RepairChannelProtocol.cs ModuleChannel.cs LiveModule.cs LiveModuleSdk.cs LiveModuleRuntime.cs \
    BindingInventory.cs BindingPolicy.cs BindingWindow.cs BindingPublisher.cs ErrorPrompt.cs ErrorPromptPolicy.cs \
    ErrorDelivery.cs ModDiagnostics.cs ModDiagnosticsFailures.cs GameplayActivity.cs GameplayContext.cs \
    RuntimeModChanges.cs RuntimeModSampler.cs RuntimeModPublisher.cs ProfileStatePublisher.cs \
    PowerReadout.cs HudPowerDisplay.cs LiveRecipe.cs RecipeChannel.cs \
    AssistantDesktop.cs AssistantWindow.cs \
    CapturedBugs.cs CapturedBugWindow.cs SessionPolicy.cs SessionInventory.cs LoadedPluginBinary.cs SessionWindow.cs \
    SessionNetwork.cs SessionTransportLedger.cs SteamTransportOrdering.cs EarlySteamConnections.cs SessionReceiptWriter.cs \
    SessionSettings.cs SessionSettingPolicy.cs SessionRuntime.cs SessionRuntimePolicy.cs SteamFriendBridge.cs \
    SteamFriendDesktop.cs SteamFriendPolling.cs SteamFriendProtocol.cs SteamPlayBridge.cs SteamPlayProtocol.cs \
    SteamInvitePolicy.cs SteamInviteContext.cs SteamInviteBridge.cs SteamInviteSettingsPolicy.cs \
    SteamInviteSettings.cs SteamInviteSettingsEntries.cs LifecycleSignals.cs ResearchMode.cs \
    ResearchRecorder.cs ResearchHooks.cs ResearchTap.cs
echo "Built $output/PlayerSyncPlugin.dll"
