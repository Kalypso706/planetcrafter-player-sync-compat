"""Tests for the command runner and its report contract."""

import argparse
import contextlib
import io
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

import player_sync_lab as lab


def sample_event(scenario, name="proof", outcome="ok", **overrides):
    return {
        "scenario": scenario, "from": "guest", "to": "host", "event": name,
        "outcome": outcome, "bytes": 21, "detail": "Simulated event", **overrides,
    }


def runtime_rows(name):
    return [
        "LAB " + json.dumps(sample_event(name, outcome="blocked")),
        "LAB " + json.dumps(sample_event(name, name="complete")),
    ]


class PlayerSyncLabTests(unittest.TestCase):
    def scripted_scenario(self, lines, scenario="replay", desktop=False, exit_status=0):
        def run(_command, _env, _timeout, consume):
            for line in lines:
                consume(line)
            return exit_status

        with patch.object(lab, "run_command", run), contextlib.redirect_stdout(io.StringIO()):
            return lab.run_scenario(scenario, ["unused"], {}, 1, desktop=desktop)

    def test_desktop_build_is_explicit(self):
        with tempfile.TemporaryDirectory() as directory:
            temp = Path(directory)
            fixture = temp / lab.BRIDGE_ARCHIVE.name
            fixture.touch()
            (temp / "overlay").mkdir()
            (temp / "overlay/overlay.json").touch()
            args = argparse.Namespace(bridge=fixture, scenario="desktop", timeout=1)
            with patch.object(lab, "run_command", return_value=0), patch.object(
                lab, "run_scenario", return_value={"passed": True}
            ) as run:
                report = lab.run_lab(args, temp)
            self.assertEqual(report["version"], lab.VERSION)
            self.assertIn(f"-overlay={temp / 'overlay/overlay.json'}", run.call_args.args[1])

    def test_legacy_selector_rejected(self):
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as error:
            lab.main(["--edition", "legacy"])
        self.assertEqual(error.exception.code, 2)

    def test_expected_block_is_a_passing_scenario(self):
        record = self.scripted_scenario(runtime_rows("replay"))
        self.assertTrue(record["passed"])
        self.assertEqual(record["events"][0]["outcome"], "blocked")
        self.assertEqual(record["error"], "")

    def test_missing_completion_fails_without_copying_raw_output(self):
        record = self.scripted_scenario(["arbitrary command output", *runtime_rows("replay")[:1]])
        self.assertFalse(record["passed"])
        self.assertEqual(record["error"], "The scenario did not confirm completion.")
        self.assertNotIn("arbitrary command output", json.dumps(record))

    def test_malformed_event_fails_with_fixed_diagnostic(self):
        record = self.scripted_scenario(["LAB {invalid payload}"])
        self.assertFalse(record["passed"])
        self.assertEqual(record["events"], [])
        self.assertIn("malformed event JSON", record["error"])
        self.assertNotIn("invalid payload", json.dumps(record))

    def test_invalid_event_values_are_rejected(self):
        for overrides in ({"bytes": True}, {"from": []}, {"event": "/"}, {"detail": "two\nlines"}):
            with self.subTest(overrides=overrides), self.assertRaises(lab.LabError):
                lab.decode_event(json.dumps(sample_event("match", **overrides)), "match")

    def test_go_output_requires_the_named_test_to_pass(self):
        def go_line(action, output=""):
            return json.dumps({"Test": lab.GO_TEST, "Action": action, "Output": output})

        rows = [go_line("output", "\tguest_lab_test.go:193: " + row) for row in runtime_rows("desktop")]
        passed = self.scripted_scenario([*rows, go_line("pass")], "desktop", desktop=True)
        skipped = self.scripted_scenario([*rows, go_line("skip")], "desktop", desktop=True)
        self.assertTrue(passed["passed"])
        self.assertFalse(skipped["passed"])
        self.assertIn("skipped test", skipped["error"])

    def test_completion_cannot_hide_process_failure(self):
        self.assertFalse(self.scripted_scenario(runtime_rows("replay"), exit_status=1)["passed"])

    def test_missing_explicit_desktop_fixture_is_reported_even_if_fallback_exists(self):
        with tempfile.TemporaryDirectory() as directory:
            temp = Path(directory)
            args = argparse.Namespace(bridge=temp / "missing.zip", scenario="desktop", timeout=1)
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                report = lab.run_lab(args, temp)
        self.assertFalse(report["passed"])
        self.assertIn("--bridge", report["scenarios"][0]["error"])
        self.assertNotIn("missing.zip", json.dumps(report))

    def test_offline_environment_removes_player_sync_settings(self):
        with patch.dict(os.environ, {"PLAYER_SYNC_BRIDGE": "ignore", "GOFLAGS": "-race"}):
            env = lab.offline_environment(Path("fixture"))
        self.assertNotIn("PLAYER_SYNC_BRIDGE", env)
        self.assertEqual(env["GOFLAGS"], "")
        self.assertEqual(env["GOPROXY"], "off")
        self.assertEqual(env["GOTOOLCHAIN"], "local")
        self.assertEqual(env["DOTNET_CLI_TELEMETRY_OPTOUT"], "1")

    def test_process_timeout_is_reported(self):
        with self.assertRaisesRegex(lab.LabError, "time limit"):
            lab.run_command([sys.executable, "-c", "import time; time.sleep(10)"],
                            os.environ.copy(), 0.2, lambda _: None)

    def test_report_cannot_overwrite_existing_file(self):
        with tempfile.TemporaryDirectory() as directory:
            report = Path(directory) / "report.json"
            lab.write_report(report, "first")
            with self.assertRaises(FileExistsError):
                lab.write_report(report, "second")
            self.assertEqual(report.read_text(), "first")


if __name__ == "__main__":
    unittest.main()
