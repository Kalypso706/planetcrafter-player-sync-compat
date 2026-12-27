"""Package the Player Sync desktop for Windows and Linux."""
import argparse
from copy import copy
import hashlib
import json
import os
from pathlib import Path
from shutil import copyfileobj
from tempfile import TemporaryDirectory
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

from build_bridge import SETUP_BUNDLE_STAMP, bridge_payloads, manager_bridge_version


ELECTRON_APP_VERSION = json.loads(
    (Path(__file__).resolve().parents[1] / "desktop-shell/package.json").read_text(encoding="utf-8")
)["version"]
DESKTOP_EDITION = "player-sync-session"
ELECTRON_VERSION = "45.8.2"
ELECTRON_RUNTIMES = {
    "windows": ("win32", "995589212d0daceb6e37e828dcc565765c343aba9bf2b7acbc4f912c8b1be3b3"),
    "linux": ("linux", "fac4e412c83c71d4fe78c098aba46486db84e76e7511bce28dfe914ee2c737a3"),
}
SHELL_FILES = ("package.json", "main.cjs", "policy.cjs", "profile-vault.cjs")


def player_guide(version):
    return (
        f"PLANETCRAFTER PLAYER SYNC    {version}\n\n"
        "Extract this archive into its own folder. Start player-sync.exe on Windows "
        "or ./player-sync on Linux. Quit any running Player Sync desktop from its tray "
        "before opening this build.\n\n"
        "Using Vortex? Enable the included Player Sync Profiles extension for The Planet Crafter, "
        "restart Vortex, and deploy the profile you want to play. Keep Vortex open. "
        "If deployment is waiting, open Mods in Vortex and choose Manual apply (Deploy) from the overflow menu. "
        "Close the game before updating. In Player Sync, choose Confirm Vortex deployment if asked. "
        "If asked, choose Update through Vortex to replace an older bundle. If Vortex has already updated the mod, "
        "Finish profile update saves the verified version in your active profile without reinstalling it. "
        "Wait for verification, then continue with Host or Join. "
        "Keep the combined prerequisites enabled until Vortex switches packages. "
        "Installing another copy of the bridge can cause a conflict.\n\n"
        "Suggested Mods and Patches are optional. "
        "The optional Interplanetary Inventory Viewer opens with F5. Download it from "
        "https://www.nexusmods.com/planetcrafter/mods/288?tab=files. Save the original ZIP in Downloads. "
        "Choose Accept, then Install Viewer. Each player gets their own copy. "
        "Eligible manual installations also offer Apply signed repair and Undo.\n\n"
        "Game setup checks BepInEx, ModConfMenu and the included Player Sync mod. "
        "Automatic setup for a clean Steam installation needs verified packages and authorized "
        "ModConfMenu access or an approved local archive. Existing manager profiles stay under manager control. "
        f"Both players need Player Sync {version} and its bundled mod in the active profile.\n\n"
        "Start Player Sync on both PCs. Player Sync configures Steam Launch Options automatically "
        "for The Planet Crafter. If Steam is open, finish playing and choose Steam > Exit. "
        "Keep Player Sync open. Reopen Steam when Join a session reports that setup is ready. "
        "Existing custom launch commands are preserved. "
        "Choose your profile in the mod manager and select your manager in Player Sync if prompted. "
        "Check the selected profile name. "
        "Player Sync follows the manager selection without a second saved list. "
        "Changing profiles during a game takes effect on the next start.\n\n"
        "New profiles enable host compatibility checks and Share mod inventory when joining by default. "
        "Guests share mod IDs, versions, file checksums and supported gameplay settings fingerprints "
        "with the host. Strict mod parity stays off. Review or change these choices under "
        "ModConfMenu > PlanetCrafter Player Sync > Session compatibility > Run. Saved choices carry over. "
        "If sharing is off, a host requiring these checks can refuse the join.\n\n"
        "Host a session in Player Sync, load an online world and invite your friend through Steam. "
        "Share only files you have permission to distribute. "
        "As the guest, keep Player Sync running and Planet Crafter closed. Accept the Steam invitation "
        "from your host. Player Sync stages the host's mods in a temporary profile before the game starts. "
        "If the host changes worlds, ask for a fresh Steam invitation.\n\n"
        "Steam invitations compare reviewed host settings, "
        "including inventory, backpack and AutoMine options. If they differ, the guest "
        "can use supported settings for that session. "
        "Entering a world code directly in Planet Crafter skips that preparation. "
        "After a settings refusal, use ModConfMenu > PlanetCrafter Player Sync > Session compatibility "
        "> Review settings while disconnected. Applying changes there saves them in the current profile.\n\n"
        "If the game returns to the menu, check the latest host and guest messages. "
        "A generic connection error alone cannot tell you which check failed. "
        "Compare game versions and request a new invite from the current world.\n\n"
        "Guests can see recent attempts and reusable files under Advanced Options > Guest session history. "
        "Player Sync checks the host's requirements again on every visit.\n\n"
        "Open ModConfMenu > PlanetCrafter Player Sync > Reporting. Enable AutoReportErrors and "
        "ShareModDiagnostics to send redacted errors and log counts for Player Sync, Unity "
        "and other BepInEx mods to playersync.active-iq.com. Both sharing switches start off. "
        "With alerts on, cancel or save locally during the countdown. With both switches on, "
        "reporting continues when alerts are off. Eligible repeats are batched. Startup "
        "errors and some guest inventory stalls can send counts without alerts. Raw debug "
        "logs stay local. Check service receipts in the desktop Diagnostics panel.\n\n"
        "Temporary delivery failures can retry automatically up to three total attempts "
        "in 90 seconds while permission and session stay valid.\n\n"
        "Use Mods for a prelaunch repair preview. During play, use ModConfMenu > PlanetCrafter "
        "Player Sync > View collision guards to check, pause or resume a verified repair. "
        "While hosting, open Repairs > Remote support > Create host code on the desktop. "
        "Share the code privately. Your helper selects Use host code. Compare the phrases "
        "on a separate call before you both confirm. Approve individual inspections or "
        "changes on the host desktop. Changes also require host confirmation in ModConfMenu. "
        "If unconfirmed, check ModConfMenu before retrying. Choose End connection when done. "
        "The helper cannot browse files or upload code. Installed mod DLLs stay intact.\n\n"
        "Research Mode is optional. In the Player Sync plugin configuration, set "
        "Enabled under [Research] to true before starting a test. Set it to false "
        "for normal play. Recordings stay in PlayerSync/Research under the local "
        "Planet Crafter save directory.\n\n"
        "Open Desktop updates to check for a signed release. Choose Apply Update once it is ready "
        "or let the launcher restart automatically when idle. Close the game and finish pending edits first. "
        "After a signed desktop update, Player Sync also updates its in-game mod in the selected profile "
        "when it recognizes the installed package. Keep the game closed and Player Sync open. "
        "Vortex may restart to update its Profiles extension. Quit r2modman if prompted. "
        "Check Game setup if the mod needs attention. "
        "If the launcher closes immediately, extract a fresh Full-Auto ZIP from "
        "https://github.com/supere989/planetcrafter-player-sync/releases/latest\n"
    )


def write_executable(archive, executable, destination):
    member = ZipInfo(destination)
    member.create_system = 3  # Unix mode bits are needed when unpacking on Linux.
    member.external_attr = 0o100755 << 16
    member.compress_type = ZIP_DEFLATED
    with executable.open("rb") as source, archive.open(member, "w") as target:
        copyfileobj(source, target, 1 << 20)


def write_electron_app(archive, root, runtime_dir, platform, binary):
    target, digest = ELECTRON_RUNTIMES[platform]
    runtime = runtime_dir / f"electron-v{ELECTRON_VERSION}-{target}-x64.zip"
    suffix = ".exe" if platform == "windows" else ""
    upstream_executable = "electron" + suffix
    with runtime.open("rb") as source:
        if hashlib.file_digest(source, "sha256").hexdigest() != digest:
            raise SystemExit(f"Electron runtime checksum mismatch for {target}-x64")
        source.seek(0)
        with ZipFile(source) as upstream:
            for member in upstream.infolist():
                if member.filename == "resources/default_app.asar":
                    continue
                entry = copy(member)
                if entry.filename == upstream_executable:
                    entry.filename = "player-sync-ui" + suffix
                with upstream.open(member) as data, archive.open(entry, "w") as destination:
                    copyfileobj(data, destination, 1 << 20)

    launcher = binary.with_name("player-sync-launcher" + suffix)
    if not launcher.is_file():
        raise SystemExit(f"Missing desktop launcher {launcher}. Rebuild with deploy/build.sh.")
    archive.write(launcher, "player-sync" + suffix)
    for name in SHELL_FILES:
        path = root / "desktop-shell" / name
        destination = f"resources/app/{name}"
        archive.write(path, destination)

    write_executable(archive, binary, "resources/player-sync-monitor" + suffix)
    # Proton runs the Windows companion inside the same prefix as the game.
    windows_helper = binary.parent.parent / "windows" / "player-sync-steam.exe"
    helpers = (windows_helper,) if platform == "windows" else (
        binary.with_name("player-sync-steam"), windows_helper,
    )
    for helper in helpers:
        if not helper.is_file() or helper.stat().st_size == 0:
            raise SystemExit(f"Missing Steam launch helper {helper}. Rebuild with deploy/build.sh.")
        write_executable(archive, helper, f"resources/{helper.name}")


def package(root, bridge_dir, electron_dir, release=None):
    version = ELECTRON_APP_VERSION
    if manager_bridge_version(root) != version:
        raise SystemExit("The bundled plugin must match the desktop version")
    if release is None:
        release = root / "dist" / f"player-sync-{version}"
    if release.exists() or release.is_symlink():
        raise SystemExit(f"Release folder already exists. {release}")

    manifest = json.loads((root / "desktop-shell" / "package.json").read_text(encoding="utf-8"))
    if (manifest.get("version") != version or manifest.get("edition") != DESKTOP_EDITION
            or manifest.get("protocol") != 5 or manifest.get("fullAuto") is not True):
        raise SystemExit("The desktop shell does not match this release")
    go_build = root / os.environ.get("PLAYER_SYNC_BUILD_DIR", "dist")
    windows = go_build / "windows" / "player-sync.exe"
    linux = go_build / "linux" / "player-sync"
    embedded, _ = bridge_payloads(bridge_dir, version)
    connector_files = {
        name: (root / "vortex-extension" / name).read_bytes()
        for name in ("index.js", "info.json")
    }
    stamp = (SETUP_BUNDLE_STAMP + version).encode("ascii")
    for binary in (windows, linux):
        launcher = binary.with_name("player-sync-launcher" + binary.suffix)
        for executable in (binary, launcher):
            if not executable.is_file() or DESKTOP_EDITION.encode("ascii") not in executable.read_bytes():
                raise SystemExit(f"{executable} is missing or incompatible with the current desktop")
        data = binary.read_bytes()
        if stamp not in data or any(payload not in data for payload in embedded.values()):
            raise SystemExit(f"{binary} does not contain the requested bridge ZIPs")
        if binary == windows and any(not payload or payload not in data for payload in connector_files.values()):
            raise SystemExit(f"{binary} does not contain the Vortex extension files in this release")
    guide = player_guide(version)
    release.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(prefix=".release-", dir=release.parent) as temporary:
        staging = Path(temporary) / release.name
        staging.mkdir()
        checksums = []
        connector = staging / f"PlanetCrafter-Player-Sync-Vortex-Profiles-{version}.zip"
        with ZipFile(connector, "x", compression=ZIP_DEFLATED) as extension:
            for name, data in connector_files.items():
                extension.writestr(name, data)
        checksums.append(checksum(connector))
        for platform, binary in [("windows", windows), ("linux", linux)]:
            output = staging / f"PlanetCrafter-Player-Sync-Full-Auto-{version}-{platform}-x64.zip"
            with ZipFile(output, "x", compression=ZIP_DEFLATED) as archive:
                write_electron_app(archive, root, electron_dir, platform, binary)
                archive.write(connector, connector.name)
                text = guide.replace("\n", "\r\n") if platform == "windows" else guide
                archive.writestr("START HERE.txt", text.encode("utf-8"))
            checksums.append(checksum(output))

        (staging / "SHA256SUMS.txt").write_text("\n".join(checksums) + "\n", encoding="ascii")
        staging.rename(release)
    print(release)


def checksum(archive):
    with archive.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest() + "  " + archive.name


def main(argv=None):
    root = Path(__file__).resolve().parents[1]
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bridge-dir", type=Path, required=True,
                        help="folder with the exact manager ZIPs embedded in the monitors")
    parser.add_argument("--output", type=Path, help="new directory for the packaged release")
    parser.add_argument("--electron-dir", type=Path, default=root / "build" / "electron-runtime",
                        help="directory containing the pinned Electron runtime ZIPs")
    args = parser.parse_args(argv)
    package(root, args.bridge_dir, args.electron_dir, args.output)


if __name__ == "__main__":
    main()
