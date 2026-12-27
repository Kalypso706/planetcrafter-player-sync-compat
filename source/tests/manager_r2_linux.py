"""Exercise the installed r2modman UI using only a disposable workspace."""

import contextlib
import json
import os
import re
import select
import signal
import subprocess
import sys
import time
import urllib.request
import zipfile
from pathlib import Path

MANAGER = Path("/opt/r2modman")
TITLE = "PlayerSyncAcceptance"
VERSION = "1.0.0"
FIRST_PROFILE = "Default"
SECOND_PROFILE = "PlayerSyncSelection"
SELECTION_STEPS = ("select", "check-selection")


def isolated_command(workspace: Path, step: str, probe: Path | None = None) -> list[str]:
    env_root = Path(sys.prefix)
    if env_root == Path(sys.base_prefix) or not (env_root / "bin/python").exists():
        raise RuntimeError("Run this test with the installed Playwright virtual environment.")
    command = [
        "/usr/bin/bwrap", "--unshare-all", "--die-with-parent", "--clearenv",
        "--ro-bind", "/usr", "/usr", "--ro-bind", "/etc", "/etc",
        "--ro-bind", str(MANAGER), str(MANAGER), "--ro-bind", str(env_root), "/venv",
        "--ro-bind", str(Path(__file__).resolve()), "/manager_r2_linux.py",
        "--bind", str(workspace), "/work", "--tmpfs", "/tmp", "--dir", "/tmp/.X11-unix",
        "--proc", "/proc", "--dev", "/dev",
        "--setenv", "PATH", "/usr/bin:/bin",
        "--setenv", "HOME", "/work/home",
        "--setenv", "XDG_CONFIG_HOME", "/work/config",
        "--setenv", "XDG_DATA_HOME", "/work/data",
        "--setenv", "XDG_CACHE_HOME", "/work/cache",
        "--setenv", "XDG_STATE_HOME", "/work/state",
        "--setenv", "XDG_RUNTIME_DIR", "/work/runtime",
        "--setenv", "XDG_SESSION_TYPE", "x11",
        "--setenv", "GDK_BACKEND", "x11",
        "--setenv", "__EGL_VENDOR_LIBRARY_FILENAMES", "/usr/share/glvnd/egl_vendor.d/50_mesa.json",
        "--setenv", "LANG", "C.UTF-8",
        "--setenv", "USER", "playersync-r2-check",
        "--setenv", "LOGNAME", "playersync-r2-check",
        "--chdir", "/work",
    ]
    for location in (Path("/bin"), Path("/lib"), Path("/lib64"), Path("/sbin")):
        if location.is_symlink():
            command.extend(["--symlink", os.readlink(location), str(location)])
        elif location.is_dir():
            command.extend(["--ro-bind", str(location), str(location)])
    if probe is not None:
        command.extend(["--ro-bind", str(probe), "/selection-probe"])
    return command + [
        "/usr/bin/dbus-run-session", "--", "/venv/bin/python",
        "/manager_r2_linux.py", "--inside", step,
    ]


def create_local_package(archive: Path, output: Path) -> None:
    with zipfile.ZipFile(archive) as source, zipfile.ZipFile(output, "x") as package:
        # Only the release DLL and icon are reused. The fixture's package has
        # no external lookups or dependency downloads.
        package.writestr("manifest.json", json.dumps({
            "name": TITLE,
            "version_number": VERSION,
            "website_url": "",
            "description": "Disposable Player Sync manager interoperability test",
            "dependencies": [],
        }))
        package.writestr("README.md", "# Player Sync test fixture\n")
        package.writestr("icon.png", source.read("icon.png"))
        package.writestr("plugins/PlayerSyncFixture.dll", source.read("plugins/PlayerSyncPlugin.dll"))


@contextlib.contextmanager
def running(command: list[str], **kwargs):
    process = subprocess.Popen(command, start_new_session=True, **kwargs)
    try:
        yield process
    finally:
        try:
            os.killpg(process.pid, signal.SIGTERM)
        except ProcessLookupError:
            pass
        try:
            process.wait(timeout=4)
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            process.wait(timeout=4)


@contextlib.contextmanager
def x11():
    read_fd, write_fd = os.pipe()
    try:
        with running(["/usr/bin/Xvfb", "-displayfd", str(write_fd),
                      "-screen", "0", "1280x800x24", "-nolisten", "tcp"],
                     pass_fds=(write_fd,), stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL):
            os.close(write_fd)
            write_fd = None
            ready, _, _ = select.select([read_fd], [], [], 8)
            display = os.read(read_fd, 32).strip().decode("ascii") if ready else ""
            if not display.isdigit():
                raise RuntimeError("Xvfb did not publish a private display.")
            os.environ["DISPLAY"] = f":{display}"
            yield
    finally:
        os.close(read_fd)
        if write_fd is not None:
            os.close(write_fd)


def poll(action, timeout: float, failure: str):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        value = action()
        if value:
            return value
        time.sleep(0.2)
    raise RuntimeError(failure)


def devtools_endpoint(process) -> str:
    def probe():
        if process.poll() is not None:
            raise RuntimeError(f"r2modman exited before DevTools was ready ({process.returncode}).")
        try:
            with urllib.request.urlopen("http://127.0.0.1:9222/json/version", timeout=0.5) as reply:
                return json.load(reply)["webSocketDebuggerUrl"]
        except (OSError, KeyError):
            return None
    return poll(probe, 12, "The isolated r2modman DevTools endpoint did not start.")


def enter_game(page) -> None:
    installed = page.get_by_text("Installed", exact=True).first
    profile = page.get_by_text("Profile selection", exact=False).first
    game = page.get_by_text("The Planet Crafter", exact=True).first
    search = page.get_by_placeholder("Search for a game")
    poll(lambda: installed.is_visible() or profile.is_visible() or search.is_visible() or game.is_visible(), 30,
         "r2modman did not show game selection or a profile picker.")
    if installed.is_visible():
        return
    if not profile.is_visible():
        if search.is_visible():
            search.fill("The Planet Crafter")
        game.click(timeout=3000)
        select_game = page.get_by_role("button", name="Select game", exact=True)
        if select_game.count() and select_game.first.is_visible():
            select_game.first.click(timeout=3000)
    if not installed.is_visible():
        page.get_by_role("button", name="Select", exact=True).first.click(timeout=20000)
    installed.wait_for(timeout=20000)


def select_local_zip() -> None:
    def find_dialog():
        result = subprocess.run(
            ["/usr/bin/xdotool", "search", "--onlyvisible", "--name", "Import local mod from file"],
            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, timeout=3,
        )
        return next((x for x in result.stdout.splitlines() if x.isdigit()), None)

    window = poll(find_dialog, 8, "The native local import file dialog did not appear.")
    # The top-level X11 window is visible before GTK realizes its widgets.
    # Give the dialog time to install the location field and validate the file.
    time.sleep(0.6)
    subprocess.run(["/usr/bin/xdotool", "windowfocus", "--sync", window, "key", "ctrl+l"],
                   check=True, timeout=3)
    time.sleep(0.3)
    subprocess.run(["/usr/bin/xdotool", "type", "--clearmodifiers", "--delay", "35", "/work/local-mod.zip"],
                   check=True, timeout=3)
    time.sleep(0.3)
    subprocess.run(["/usr/bin/xdotool", "key", "Return"], check=True, timeout=3)


def import_package(page) -> None:
    page.get_by_text("Settings", exact=True).first.click(timeout=5000)
    page.get_by_role("button", name="Import local mod", exact=True).first.click(timeout=10000)
    page.get_by_role("button", name="Select file", exact=True).click(timeout=5000)
    select_local_zip()
    page.locator(".modal.is-active").get_by_role("button", name="Import local mod", exact=True).click(timeout=15000)
    assert_installed(page)


def assert_installed(page) -> None:
    page.get_by_text("Installed", exact=True).first.click(timeout=10000)
    poll(lambda: f"{TITLE} v{VERSION} by " in page.locator("body").inner_text(timeout=3000),
         15, "The installed mod list does not show the exact test package and version.")


def check_selection(expected: str, previous: str) -> None:
    last_reason = "probe did not return a result"

    def check():
        nonlocal last_reason
        env = os.environ.copy()
        env.update(PLAYER_SYNC_R2_SELECTION_PROBE=expected, PLAYER_SYNC_R2_PREVIOUS_PROFILE=previous)
        try:
            process = subprocess.run(
                ["/selection-probe", "-test.run", "^TestR2modmanSelectionIsolatedLive$"],
                env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=8,
            )
        except subprocess.TimeoutExpired:
            last_reason = "probe timed out"
            return False
        # Relay only the fixed reason produced by the probe. The test binary's
        # arbitrary output may include paths, database values or plugin names.
        reason = re.search(r"R2 profile probe: ([A-Za-z0-9, =-]{1,180})$", process.stdout, re.MULTILINE)
        last_reason = reason[1] if reason else f"probe exited without a diagnostic ({process.returncode})"
        return process.returncode == 0

    try:
        poll(check, 15, f"Player Sync did not follow the selected test profile ({expected}).")
    except RuntimeError as error:
        raise RuntimeError(f"{error} Last probe reported {last_reason}.") from None


def select_profile(page, active: str, choice: str, *, create: bool = False) -> None:
    selector = page.locator("button.activity-bar__context-item")
    selector.filter(has=page.get_by_text(active, exact=True)).click()
    page.get_by_text("Profile selection", exact=True).wait_for()
    if create:
        page.get_by_role("button", name="Create new", exact=True).click()
        modal = page.locator("#create-profile-modal.is-active")
        modal.get_by_role("textbox").fill(choice)
        modal.get_by_role("button", name="Create", exact=True).click()
        modal.wait_for(state="hidden")
    page.locator(".card-header-title").filter(has_text=re.compile(rf"^\s*{re.escape(choice)}\s*$")).click()
    page.get_by_role("button", name="Select", exact=True).click()
    selector.filter(has=page.get_by_text(choice, exact=True)).wait_for()


def exercise_selection(page) -> None:
    import_package(page)
    check_selection(FIRST_PROFILE, FIRST_PROFILE)
    select_profile(page, FIRST_PROFILE, SECOND_PROFILE, create=True)
    import_package(page)
    check_selection(SECOND_PROFILE, FIRST_PROFILE)
    select_profile(page, SECOND_PROFILE, FIRST_PROFILE)
    check_selection(FIRST_PROFILE, SECOND_PROFILE)
    select_profile(page, FIRST_PROFILE, SECOND_PROFILE)
    check_selection(SECOND_PROFILE, FIRST_PROFILE)


def record(actual: Path) -> None:
    game = [
        candidate for location in (actual / "config", actual / "data", actual / "home")
        for candidate in location.rglob("ThePlanetCrafter")
        if (candidate / "profiles").is_dir() and (candidate / "cache").is_dir()
    ]
    if len(game) != 1:
        raise RuntimeError(f"The manager did not produce one discoverable game directory ({len(game)}).")
    deployed = list(game[0].glob("profiles/*/BepInEx/plugins/*/PlayerSyncFixture.dll"))
    cached = list(game[0].glob(f"cache/*/{VERSION}/**/PlayerSyncFixture.dll"))
    if len(deployed) != 1 or len(cached) != 1:
        raise RuntimeError(f"Expected one deployed DLL and one cached DLL, got {len(deployed)} and {len(cached)}.")
    facts = {"deployed": str(deployed[0].relative_to(actual)), "cached": str(cached[0].relative_to(actual))}
    (actual / "manager-observed.json").write_text(json.dumps(facts), encoding="utf-8")


def inside(step: str) -> None:
    from playwright.sync_api import sync_playwright

    root = Path("/work")
    home_mount = Path("/home")
    if Path.cwd() != root or Path.home() != root / "home" or (home_mount.exists() and any(home_mount.iterdir())):
        raise RuntimeError("The private r2modman sandbox was not established.")
    if step == "check-selection":
        check_selection(SECOND_PROFILE, FIRST_PROFILE)
        return
    with x11(), (root / f"manager-{step}.log").open("wb") as log, sync_playwright() as playwright:
        command = [
            str(MANAGER / "r2modman"), "--no-sandbox", "--disable-gpu",
            "--disable-background-networking", "--remote-debugging-address=127.0.0.1",
            "--remote-debugging-port=9222",
        ]
        # The selection reader opens the manager's ordinary profile database.
        # XDG_CONFIG_HOME already points at the isolated and empty /work/config.
        if step != "select":
            command.append("--user-data-dir=/work/chromium")
        with running(command, stdout=log, stderr=log) as proc:
            browser = playwright.chromium.connect_over_cdp(devtools_endpoint(proc), timeout=10000)
            page = poll(lambda: next((p for c in browser.contexts for p in c.pages
                                      if p.url.startswith(("file:", "app:"))), None),
                        15, "r2modman did not create a renderer.")
            page.set_default_timeout(5000)
            # r2modman explicitly supports local import without network
            # connectivity. Dismiss only the CDN notice caused by our
            # unshared network namespace so normal validation errors remain.
            offline_notice = page.locator("#errorModal.is-active").filter(has_text="Can't reach content delivery networks")
            page.add_locator_handler(offline_notice, lambda panel: panel.locator(".modal-close").click())
            try:
                enter_game(page)
                if step == "select":
                    exercise_selection(page)
                elif step == "import":
                    import_package(page)
                else:
                    assert_installed(page)
                if step != "select":
                    record(root)
            except Exception:
                text = page.locator("body").inner_text(timeout=3000)
                (root / f"manager-{step}-body.txt").write_text(text, encoding="utf-8")
                print("Isolated manager page:", re.sub(r"\s+", " ", text)[:1000], file=sys.stderr)
                raise
            finally:
                browser.close()


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "--inside" and sys.argv[2] in ("import", "reopen", *SELECTION_STEPS):
        inside(sys.argv[2])
    elif (len(sys.argv) == 4 and sys.argv[1] in ("import", "reopen")) or (
        len(sys.argv) == 5 and sys.argv[1] in SELECTION_STEPS
    ):
        step, directory, source = sys.argv[1:4]
        workspace = Path(directory).resolve(strict=True)
        if step in ("import", "select"):
            if any(workspace.iterdir()):
                raise RuntimeError("The manager test requires an empty disposable workspace.")
            for folder in ("home", "config", "data", "cache", "state", "runtime"):
                (workspace / folder).mkdir(mode=0o700)
            create_local_package(Path(source), workspace / "local-mod.zip")
        probe = Path(sys.argv[4]).resolve(strict=True) if step in SELECTION_STEPS else None
        subprocess.run(isolated_command(workspace, step, probe), check=True, timeout=180 if probe is not None else 130)
    else:
        raise SystemExit("usage: manager_r2_linux.py import|reopen WORKSPACE BRIDGE_ZIP\n"
                         "       manager_r2_linux.py select|check-selection WORKSPACE BRIDGE_ZIP GO_TEST_BINARY")
