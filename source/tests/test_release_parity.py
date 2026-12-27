import importlib.util
import json
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("build_bridge", ROOT / "deploy/build_bridge.py")
bridge = importlib.util.module_from_spec(spec)
spec.loader.exec_module(bridge)


class ReleaseParity(unittest.TestCase):
    @staticmethod
    def run_key_check(command, **build_variables):
        env = dict(os.environ)
        env.pop("PLAYER_SYNC_PRIVATE_BUILD", None)
        env.pop("PLAYER_SYNC_MODULE_PUBLIC_KEY", None)
        env.update(build_variables)
        return subprocess.run(["bash", *command], cwd=ROOT, env=env, capture_output=True,
                              text=True, timeout=10, check=False)

    def test_production_key_is_the_default(self):
        check = (
            'source deploy/module_pin.sh && select_player_sync_module_key "$PWD" '
            '&& printf "%s\\n" "$PLAYER_SYNC_MODULE_PUBLIC_KEY"'
        )
        production_key = ROOT / "deploy/release-module-key.json"
        result = self.run_key_check(["-c", check])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.strip(), str(production_key))
        with tempfile.TemporaryDirectory() as directory:
            copy = Path(directory) / "copy of verification key.json"
            copy.write_bytes(production_key.read_bytes())
            result = self.run_key_check(["-c", check], PLAYER_SYNC_MODULE_PUBLIC_KEY=str(copy))
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout.strip(), str(production_key))

    def test_public_builds_reject_a_different_key(self):
        with tempfile.TemporaryDirectory() as directory:
            alternate_key = Path(directory) / "alternate.json"
            alternate_key.write_bytes(b"{}\n")
            entry_points = (
                ["deploy/build_release.sh", "unused-output", ".", ".", ".", "unused.dll"],
                ["deploy/build.sh"],
                ["plugin/build.sh", ".", ".", "unused.dll"],
            )
            for command in entry_points:
                with self.subTest(entry_point=command[0]):
                    result = self.run_key_check(command, PLAYER_SYNC_MODULE_PUBLIC_KEY=str(alternate_key))
                    self.assertEqual(result.returncode, 2)
                    self.assertIn("Public builds require the production repair verification key", result.stderr)

    def test_private_build_key_selection(self):
        check = (
            'source deploy/module_pin.sh && select_player_sync_module_key "$PWD" '
            '&& printf "%s\\n" "$PLAYER_SYNC_MODULE_PUBLIC_KEY"'
        )
        with tempfile.TemporaryDirectory() as directory:
            fixture = Path(directory) / "alternate.json"
            fixture.write_bytes(b"{}\n")
            result = self.run_key_check(["-c", check], PLAYER_SYNC_PRIVATE_BUILD="31",
                                        PLAYER_SYNC_MODULE_PUBLIC_KEY=str(fixture))
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout.strip(), str(fixture))
            result = self.run_key_check(["-c", check], PLAYER_SYNC_PRIVATE_BUILD="31")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout.strip(), "")
            result = self.run_key_check(["-c", check], PLAYER_SYNC_PRIVATE_BUILD="0",
                                        PLAYER_SYNC_MODULE_PUBLIC_KEY=str(fixture))
            self.assertEqual(result.returncode, 2)
            self.assertIn("must be a positive build number", result.stderr)

    def test_steam_handoff_protocol(self):
        protocol = json.loads((ROOT / "desktop-shell/package.json").read_text())["protocol"]
        self.assertEqual(protocol, 5)
        for path in ("internal/desktop/edition_lean.go", "plugin/SteamFriendPolling.cs"):
            with self.subTest(path=path):
                self.assertEqual(re.findall(r"\bDesktopProtocol\s*=\s*(\d+)\b",
                                            (ROOT / path).read_text()), [str(protocol)])
        self.assertRegex((ROOT / "internal/desktop/steam_invite.go").read_text(),
                         rf"\bsteamInviteBridgeProtocol\s*=\s*(DesktopProtocol|{protocol})\b")

    def test_current_tree(self):
        self.assertRegex(bridge.manager_bridge_version(ROOT), r"^\d+\.\d+\.\d+$")

    def test_each_pin_is_required(self):
        actual = bridge.manager_bridge_version(ROOT)
        read = Path.read_text
        for file in ("desktop-shell/package.json", "deploy/manager/manifest.json",
                     "internal/desktop/shell.go", "plugin/PlayerSyncPlugin.cs", "plugin/SessionPolicy.cs"):
            def edited(path, **kwargs):
                content = read(path, **kwargs)
                return content.replace(actual, "99.88.77") if path == ROOT / file else content

            with self.subTest(file=file), patch.object(Path, "read_text", edited):
                with self.assertRaises(SystemExit):
                    bridge.manager_bridge_version(ROOT)

    def test_old_dll_cannot_be_relabelled(self):
        blob = b"\x01\x00\x1elocal.planetcrafter.playersync\x19PlanetCrafter Player Sync\x050.5.4\x00\x00"
        bridge.verify_plugin_version(blob, "0.5.4")
        with self.assertRaises(SystemExit):
            bridge.verify_plugin_version(blob + b"0.7.1", "0.7.1")

    def test_overlay_override_cannot_bypass_parity(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "overlay"
            with self.assertRaisesRegex(SystemExit, "cannot bundle"):
                bridge.build_overlay(ROOT, output, Path(directory), "99.88.77")
            self.assertFalse(output.exists())
