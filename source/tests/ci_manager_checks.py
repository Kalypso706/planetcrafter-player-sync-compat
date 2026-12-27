"""Exercise the shipped monitor and manager contracts on disposable GitHub runners."""
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time
from urllib.request import urlopen
from zipfile import ZipFile

assets = Path("build/release-assets")
version = json.loads(Path("desktop-shell/package.json").read_text())["version"]
windows = sys.platform == "win32"
platform = "windows" if windows else "linux"


def check_archives():
    sums = dict(line.split()[::-1] for line in (assets / "SHA256SUMS.txt").read_text().splitlines())
    archives = list(assets.glob("*.zip"))
    if len(archives) != 6 or len(sums) != 6:
        raise RuntimeError("Expected six release archives")
    for path in archives:
        with path.open("rb") as stream:
            if hashlib.file_digest(stream, "sha256").hexdigest() != sums[path.name]:
                raise RuntimeError(f"Checksum mismatch for {path.name}")
    connector = assets / f"PlanetCrafter-Player-Sync-Vortex-Profiles-{version}.zip"
    with ZipFile(connector) as archive:
        for name in ("index.js", "info.json"):
            if archive.read(name).decode() != (Path("vortex-extension") / name).read_text(encoding="utf8"):
                raise RuntimeError(f"Packaged Vortex extension differs from {name}")
    return connector


def smoke(root, connector):
    binary = root / ("player-sync-monitor.exe" if windows else "player-sync-monitor")
    with ZipFile(assets / f"PlanetCrafter-Player-Sync-Full-Auto-{version}-{platform}-x64.zip") as archive:
        if archive.read(connector.name) != connector.read_bytes():
            raise RuntimeError("Desktop contains a different Vortex extension")
        helpers = {"resources/player-sync-steam.exe": b"MZ"}
        if not windows:
            helpers["resources/player-sync-steam"] = b"\x7fELF"
        for name, magic in helpers.items():
            info = archive.getinfo(name)
            with archive.open(info) as helper:
                if helper.read(len(magic)) != magic or not info.external_attr & (0o100 << 16):
                    raise RuntimeError(f"Packaged Steam launch helper has the wrong format or permissions. {name}")
        binary.write_bytes(archive.read("resources/" + binary.name))
    binary.chmod(0o700)
    with ZipFile(assets / f"PlanetCrafterPlayerSync-{version}-vortex.zip") as archive:
        dll, = [name for name in archive.namelist() if name.endswith("PlayerSyncPlugin.dll")]
        digest = hashlib.sha256(archive.read(dll)).hexdigest()
    log = root / "startup.log"
    with log.open("wb") as out, subprocess.Popen(
        [binary, "--listen", "127.0.0.1:0", "--state-dir", root / "state"], stdout=out
    ) as process:
        try:
            for _ in range(150):
                match = re.search(rb"running on (127\.0\.0\.1:\d+)\r?\n", log.read_bytes())
                if match or process.poll() is not None:
                    break
                time.sleep(0.1)
            if not match:
                raise RuntimeError("Packaged monitor did not start")
            base = "http://" + match[1].decode() + "/api/"
            with urlopen(base + "desktop-info", timeout=10) as response:
                info = json.load(response)
            if info["protocol"] != 5 or info["version"] != version:
                raise RuntimeError("Packaged desktop cannot accept the Steam handoff bridge")
            with urlopen(base + "setup", timeout=15) as response:
                setup = json.load(response)
            if setup["version"] != version or setup["bundle_sha256"] != digest:
                raise RuntimeError("Monitor and manager package disagree")
            with urlopen(base + "host-launch", timeout=10) as response:
                if json.load(response)["phase"] != "idle":
                    raise RuntimeError("Host session unexpectedly active")
            print(f"{platform} {version} monitor started with bridge {digest} and idle host")
        finally:
            if process.poll() is None:
                process.terminate()


def contracts(root):
    overlay = root / "overlay"
    subprocess.run([sys.executable, "-B", "deploy/build_bridge.py", overlay,
                    "--go-overlay", assets], check=True)
    # The clone contains privately installed mods. Run it on the release
    # workstation, and keep every self-contained Vortex check mandatory here.
    fixtures = {
        "TestSessionStageVortexCloneFixture": "PLAYER_SYNC_TEST_VORTEX_CLONE_ROOT",
        "TestHealSavedVortexProfile": "PLAYERSYNC_TEST_SNAPSHOT",
    }
    unavailable = [name for name, var in fixtures.items() if not os.environ.get(var)]
    selection = ["-skip", "^(" + "|".join(unavailable) + ")$"] if unavailable else []
    for name in unavailable:
        print(f"{name} requires separate local verification with the private deployment.")
    result = subprocess.run(["go", "test", "-count=1", "-v", *selection, f"-overlay={overlay / 'overlay.json'}",
                             "./internal/desktop", "-run",
                             "^TestHost|^TestPreflightPairedDesktops|^TestInitializationColdGuest|Vortex|^TestSteam(Host|Invite|Guest|Launch|Route|Secondary|CachedFriends|ConnectedAccount)"
                             "|^Test(ReadSteamConnectedAccount|DesktopPresence|PresencePaired|SessionStageHostAuthority)"],
                            stdout=subprocess.PIPE, encoding="utf8", errors="replace")
    print(result.stdout)
    result.check_returncode()
    passed = set(re.findall(r"--- PASS: (\S+)", result.stdout))
    required = {"TestHostManagerNativeLaunch/r2modman", "TestHostManagerNativeLaunch/thunderstore",
                "TestHostR2MissingExactDeclaredPackageWhileManagerOpen", "TestVortexHostDeploymentThroughExtension",
                "TestHostReconcileVortexSelectedModConfMenuDeploysActive", "TestHostLaunchDispatchRechecksInventory",
                "TestSteamRouteVerifiedVortexBootstrap", "TestSteamRouteEnableRestoreAndDrift/thunderstore",
                "TestSteamLaunchGuestReservationIsNotAuthorization", "TestSteamGuestAdmissionRequiresGrantedInvitation",
                "TestSteamInvitePairedDesktop/matching", "TestSteamInvitePairedDesktop/missing-host-mod",
                "TestSteamInvitePairedDesktop/sharing-missing-host-mod", "TestSteamInvitePairedDesktop/sharing-enabled",
                "TestSteamInvitePairedDesktop/optional-sharing-missing-host-mod", "TestSteamInvitePairedDesktop/sharing-disabled",
                "TestPreflightPairedDesktopsJoinWithOneGuestLaunch/live_manager_host",
                "TestPreflightPairedDesktopsJoinWithOneGuestLaunch/saved_profile",
                "TestPresencePairedDesktopsMatchOnlyReciprocalLocalFriends", "TestDesktopPresenceSwitchCancelsPreviousBinding",
                "TestSteamConnectedAccountTransitions", "TestSteamCachedFriendsOnlyReadsRosterPersonas",
                "TestSteamGuestRetryRetainsRunningStage", "TestInitializationColdGuestWaitsForHostPayload",
                "TestSteamGuestLostGrantNeedsFreshProof", "TestSteamInviteHostPolicyChangeRejectsProof"}
    required.update(fixtures.keys() - set(unavailable))
    required.update({
        "TestSteamInviteReturningGuestReusesOnlyTrustedFiles/reviewed-saved-hashes",
        "TestSteamHostDepartureEndsOnlyVerifiedChildAndAllowsReinvite",
        "TestSteamGuestDeparturePairedSessions",
    })
    # Hosted runners have no local Nexus archives or interactive browser
    # fixture. Require every supplied fixture and list each missing one.
    visits = "TestSteamInviteReturningGuestReusesOnlyTrustedFiles/"
    external = {
        "TestHostR2BootstrapManagerJoinAttestsFlatDeployment": "PLAYER_SYNC_TEST_MENU_ZIP",
        "TestViewerManagerInventoryAndVortexLink": "PLAYER_SYNC_VIEWER_DLL",
        "TestVortexUpdateRecoveryBrowser": "PLAYER_SYNC_BROWSER_PYTHON",
        "TestVortexConfirmRecoveryBrowser": "PLAYER_SYNC_BROWSER_PYTHON",
        "TestVortexDeploymentIntentBrowser": "PLAYER_SYNC_BROWSER_PYTHON",
        visits + "reviewed-publisher-release": "PLAYER_SYNC_RETURN_MOD_ZIP",
        visits + "fresh-vortex-release": "PLAYER_SYNC_RETURN_MOD_ZIP",
        visits + "fresh-vortex-holds-settings": "PLAYER_SYNC_RETURN_MOD_ZIP",
    }
    skipped = set(re.findall(r"--- SKIP: (\S+)", result.stdout))
    missing = {name for name, env in external.items() if not os.environ.get(env)}
    required.update(external.keys() - missing)
    if required - passed or skipped - missing:
        raise RuntimeError(f"Unexpected skips {skipped - missing}, missing passes {required - passed}")
    deferred = sorted(skipped & missing)
    for name in deferred:
        print(f"{name} requires {external[name]} in the release verification environment.")
    subprocess.run(["node", "--test", "tests/vortex-extension.test.cjs", "tests/vortex-profiles-ui.test.cjs",
                    "tests/vortex-upgrade.test.cjs"], check=True)
    with open(os.environ["GITHUB_STEP_SUMMARY"], "a", encoding="utf8") as summary:
        print(f"- {platform} {version} packaged monitor, Steam launch helpers, 6 checksums, Vortex extension and "
              f"{len(passed)} Go manager checks including subtests passed.", file=summary)
        for name in sorted(unavailable + deferred):
            print(f"- Separate verification required for {name}", file=summary)


if __name__ == "__main__":
    if os.environ.get("RUNNER_ENVIRONMENT") != "github-hosted" or os.environ.get("GITHUB_ACTIONS") != "true":
        raise SystemExit("Use a disposable GitHub-hosted runner")
    with tempfile.TemporaryDirectory() as directory:
        smoke(Path(directory), check_archives())
        contracts(Path(directory))
