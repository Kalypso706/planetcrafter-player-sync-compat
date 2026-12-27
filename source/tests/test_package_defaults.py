"""Release defaults for the current desktop."""

import importlib.util
from hashlib import sha256
from io import BytesIO
from pathlib import Path
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZipFile


ROOT = Path(__file__).resolve().parents[1]
DEPLOY = ROOT / "deploy"
spec = importlib.util.spec_from_file_location("package_desktop", DEPLOY / "package.py")
desktop_package = importlib.util.module_from_spec(spec)
with patch.object(sys, "path", [str(DEPLOY), *sys.path]):
    spec.loader.exec_module(desktop_package)


class PackageDefaults(unittest.TestCase):
    def test_current_desktop_is_default(self):
        with patch.object(desktop_package, "package") as package:
            desktop_package.main(["--bridge-dir", "bridge", "--electron-dir", "electron"])
            package.assert_called_once_with(ROOT, Path("bridge"), Path("electron"), None)

    def test_retired_packaging_modes_are_rejected(self):
        for option in ("--desktop-candidate", "--electron-candidate", "--legacy-full-auto", "--legacy-monitor", "--lean"):
            with self.subTest(option=option), patch.object(desktop_package, "package") as package:
                with self.assertRaises(SystemExit):
                    desktop_package.main(["--bridge-dir", "bridge", option])
                package.assert_not_called()

    def test_current_guide_describes_signed_updates_and_deployment(self):
        guide = desktop_package.player_guide(desktop_package.ELECTRON_APP_VERSION)
        self.assertIn("Apply Update", guide)
        self.assertIn("Install Viewer", guide)
        self.assertIn("Apply signed repair", guide)
        self.assertIn("github.com/supere989/planetcrafter-player-sync/releases/latest", guide)
        self.assertIn("configures Steam Launch Options automatically", guide)
        self.assertIn("Steam > Exit", guide)
        self.assertIn("Existing custom launch commands are preserved", guide)
        self.assertNotIn("use the Steam launch command shown", guide)
        self.assertIn("Share mod inventory when joining", guide)
        self.assertIn("enable host compatibility checks", guide)
        self.assertIn("by default", guide)
        self.assertIn("Strict mod parity stays off", guide)
        self.assertIn("Saved choices carry over", guide)
        self.assertIn("file checksums", guide)
        self.assertIn("settings fingerprints", guide)
        self.assertIn("reviewed host settings", guide)
        self.assertIn("temporary profile", guide)
        self.assertIn("world code directly in Planet Crafter", guide)
        self.assertIn("Review settings while disconnected", guide)
        self.assertIn("Host a session", guide)
        self.assertIn("Accept the Steam invitation", guide)
        self.assertIn("fresh Steam invitation", guide)
        self.assertNotIn("Create join link", guide)
        self.assertIn("generic connection error", guide)
        self.assertIn("Research Mode", guide)
        self.assertIn("AutoReportErrors and ShareModDiagnostics", guide)
        self.assertIn("reporting continues when alerts are off", guide)
        self.assertIn("Raw debug logs stay local", guide)
        self.assertNotIn("Overview", guide)

    def test_each_desktop_zip_carries_the_helpers_for_its_platform(self):
        with TemporaryDirectory() as directory:
            build = Path(directory)
            (build / "linux").mkdir()
            (build / "windows").mkdir()
            (build / "linux/player-sync-steam").write_bytes(b"linux helper")
            (build / "windows/player-sync-steam.exe").write_bytes(b"windows helper")
            for platform, suffix, electron_target in (
                ("windows", ".exe", "win32"),
                ("linux", "", "linux"),
            ):
                with self.subTest(platform=platform):
                    runtime = build / f"electron-v{desktop_package.ELECTRON_VERSION}-{electron_target}-x64.zip"
                    with ZipFile(runtime, "w") as upstream:
                        upstream.writestr("electron" + suffix, "window")
                    digest = sha256(runtime.read_bytes()).hexdigest()
                    binary = build / platform / ("player-sync" + suffix)
                    binary.write_bytes(b"monitor")
                    binary.with_name("player-sync-launcher" + suffix).write_bytes(b"launcher")
                    buffer = BytesIO()
                    with patch.dict(desktop_package.ELECTRON_RUNTIMES, {platform: (electron_target, digest)}):
                        with ZipFile(buffer, "w") as archive:
                            desktop_package.write_electron_app(archive, ROOT, build, platform, binary)
                    with ZipFile(buffer) as bundle:
                        self.assertEqual(bundle.read("resources/player-sync-steam.exe"), b"windows helper")
                        if platform == "linux":
                            self.assertEqual(bundle.read("resources/player-sync-steam"), b"linux helper")
                            self.assertTrue(bundle.getinfo("resources/player-sync-steam").external_attr & (0o100 << 16))
                        else:
                            self.assertNotIn("resources/player-sync-steam", bundle.namelist())


if __name__ == "__main__":
    unittest.main()
