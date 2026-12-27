"""Run two Player Sync roles offline and report the observed exchanges."""

import argparse
import json
import math
import os
from pathlib import Path
import queue
import re
import signal
import subprocess
import sys
import tempfile
import threading
import time


ROOT = Path(__file__).resolve().parents[1]
VERSION = json.loads((ROOT / "deploy/manager/manifest.json").read_text())["version_number"]
BRIDGE_ARCHIVE = Path("build") / ("release" + VERSION.replace(".", "")) / "bridge" / f"PlanetCrafterPlayerSync-{VERSION}-vortex.zip"
GO_TEST = "TestPlayerSyncLab"
SCENARIOS = (
    "desktop", "match", "wrong-build", "settings", "missing", "no-handshake",
    "extra-ui", "malformed", "timeout", "replay", "recovery",
)
DOTNET_SCENARIOS = SCENARIOS[1:]
ROLES = {"host", "guest", "relay"}
OUTCOMES = {"ok", "blocked", "error"}
EVENT_FIELDS = {"scenario", "from", "to", "event", "outcome", "bytes", "detail"}
EVENT_NAME = re.compile(r"[a-z0-9][a-z0-9_-]{0,63}")
GO_EVENT = re.compile(r"^\s*[^:\r\n]+\.go:\d+: LAB ")


class LabError(Exception):
    """A CLI error safe to include in the report."""


def positive_seconds(value):
    try:
        seconds = float(value)
    except ValueError as exc:
        raise argparse.ArgumentTypeError("expected a number of seconds") from exc
    if not math.isfinite(seconds) or seconds <= 0:
        raise argparse.ArgumentTypeError("expected a finite positive duration")
    return seconds


def offline_environment(temp):
    env = {
        name: value for name, value in os.environ.items()
        if not name.upper().startswith("PLAYER_SYNC_")
    }
    env.update(
        GOPROXY="off",
        GOSUMDB="off",
        GONOPROXY="none",
        GOTOOLCHAIN="local",
        GOWORK="off",
        GOFLAGS="",
        DOTNET_CLI_HOME=str(temp),
        DOTNET_CLI_TELEMETRY_OPTOUT="1",
        DOTNET_NOLOGO="1",
        DOTNET_SKIP_FIRST_TIME_EXPERIENCE="1",
        DOTNET_CLI_WORKLOAD_UPDATE_NOTIFY_DISABLE="1",
    )
    return env


def desktop_fixture(explicit):
    selected = explicit or os.environ.get("PLAYER_SYNC_SESSION_BRIDGE")
    candidates = (
        (Path(selected).expanduser(),) if selected else
        (ROOT / BRIDGE_ARCHIVE, ROOT.parent.parent / BRIDGE_ARCHIVE)
    )
    for candidate in candidates:
        if candidate.is_file():
            return candidate.resolve()
    raise LabError("The desktop fixture is missing. Supply a released Player Sync archive with --bridge.")


def run_command(command, env, timeout, consume):
    """Stream child output to a parser and cap the duration of each process."""
    try:
        child = subprocess.Popen(
            command, cwd=ROOT, env=env, stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
            text=True, encoding="utf-8", errors="replace",
            start_new_session=os.name == "posix",
        )
    except OSError as exc:
        raise LabError(f"Could not start {command[0]}. Check that its SDK is installed.") from exc

    lines = queue.Queue()

    def read_output():
        with child.stdout:
            for line in child.stdout:
                lines.put(line)
        lines.put(None)

    reader = threading.Thread(target=read_output, daemon=True)
    reader.start()
    deadline = time.monotonic() + timeout
    try:
        while True:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise LabError("The process exceeded the time limit.")
            try:
                line = lines.get(timeout=remaining)
            except queue.Empty as exc:
                raise LabError("The process exceeded the time limit.") from exc
            if line is None:
                break
            consume(line.rstrip("\r\n"))
        return child.wait(timeout=max(0, deadline - time.monotonic()))
    except subprocess.TimeoutExpired as exc:
        raise LabError("The process exceeded the time limit.") from exc
    finally:
        if os.name == "posix":
            # Kill any remaining descendants of the dedicated process group.
            try:
                os.killpg(child.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
        elif child.poll() is None:
            child.kill()
        child.wait()


def decode_event(payload, name):
    try:
        event = json.loads(payload)
    except (ValueError, RecursionError) as exc:
        raise LabError("A scenario emitted malformed event JSON.") from exc
    if not isinstance(event, dict) or set(event) != EVENT_FIELDS:
        raise LabError("A scenario emitted an invalid event record.")
    if (
        event["scenario"] != name
        or any(not isinstance(event[key], str) or event[key] not in ROLES for key in ("from", "to"))
        or not isinstance(event["event"], str) or not EVENT_NAME.fullmatch(event["event"])
        or not isinstance(event["outcome"], str) or event["outcome"] not in OUTCOMES
        or type(event["bytes"]) is not int or not 0 <= event["bytes"] <= 2**32
        or not isinstance(event["detail"], str) or len(event["detail"]) > 240
        or (event["detail"] and not event["detail"].isprintable())
    ):
        raise LabError("A scenario emitted invalid event values.")
    return event


def verify_completion(record):
    complete = [event for event in record["events"] if event["event"] == "complete"]
    if len(complete) != 1 or complete[0] != record["events"][-1] or complete[0]["outcome"] != "ok":
        raise LabError("The scenario did not confirm completion.")
    if len(record["events"]) < 2:
        raise LabError("The scenario produced no exchange evidence.")
    if any(event["outcome"] == "error" for event in record["events"]):
        raise LabError("The scenario recorded an unexpected error.")


def run_scenario(name, command, env, timeout, desktop=False):
    record = {"name": name, "passed": False, "events": [], "error": "", "elapsed_ms": 0}
    started = time.monotonic()
    test_result = None

    def consume(line):
        nonlocal test_result
        if desktop:
            try:
                message = json.loads(line)
            except (ValueError, RecursionError):
                return
            if not isinstance(message, dict) or message.get("Test") != GO_TEST:
                return
            action = message.get("Action")
            if action in ("pass", "fail", "skip"):
                test_result = action
            output = message.get("Output")
            if not isinstance(output, str):
                return
            match = GO_EVENT.match(output)
            if not match:
                return
            payload = output[match.end():].strip()
        else:
            if not line.startswith("LAB "):
                return
            payload = line[4:]
        if len(record["events"]) >= 500:
            raise LabError("The scenario exceeded the event limit.")
        event = decode_event(payload, name)
        record["events"].append(event)
        print(f'  {event["from"]} -> {event["to"]}  {event["event"]}  '
              f'{event["outcome"]}  {event["bytes"]} B  {event["detail"]}', flush=True)

    print(name, flush=True)
    try:
        status = run_command(command, env, timeout, consume)
        if status:
            raise LabError(f"The scenario process failed with exit status {status}.")
        if desktop and test_result != "pass":
            raise LabError("The Go test did not pass. A skipped test cannot confirm the exchange.")
        verify_completion(record)
        record["passed"] = True
    except LabError as exc:
        record["error"] = str(exc)
        print(f'  Failed. {record["error"]}', flush=True)
    finally:
        record["elapsed_ms"] = round((time.monotonic() - started) * 1000)
    return record


def build_dotnet(temp, env, timeout):
    source = temp / "empty-package-source"
    source.mkdir()
    output = temp / "runtime"
    project = ROOT / "tests/session-lab/SessionLab.csproj"
    command = [
        "dotnet", "build", str(project), "--nologo", "--verbosity", "quiet",
        "--source", str(source), "--artifacts-path", str(temp / "dotnet-artifacts"),
        "--output", str(output), "-p:NuGetAudit=false",
    ]
    print("Building the offline C# protocol simulator", flush=True)
    status = run_command(command, env, timeout, lambda _: None)
    assembly = output / "SessionLab.dll"
    if status or not assembly.is_file():
        raise LabError("The offline C# build failed. Check the .NET 8 SDK and the simulator project.")
    return assembly


def blocked_scenario(name, error):
    print(f"{name}\n  Failed. {error}", flush=True)
    return {"name": name, "passed": False, "events": [], "error": error, "elapsed_ms": 0}


def run_lab(args, temp):
    selected = SCENARIOS if args.scenario == "all" else (args.scenario,)
    env = offline_environment(temp)
    reports = []
    if "desktop" in selected:
        try:
            fixture = desktop_fixture(args.bridge)
            overlay = temp / "overlay"
            if fixture.name != BRIDGE_ARCHIVE.name or run_command(
                [sys.executable, "-B", "deploy/build_bridge.py", str(overlay), "--go-overlay", str(fixture.parent)],
                env, args.timeout, lambda _: None,
            ) or not (overlay / "overlay.json").is_file():
                raise LabError(f"Supply {BRIDGE_ARCHIVE.name} with all matching manager archives via --bridge.")
        except LabError as exc:
            reports.append(blocked_scenario("desktop", str(exc)))
        else:
            desktop_env = {**env, "PLAYER_SYNC_SESSION_BRIDGE": str(fixture)}
            reports.append(run_scenario(
                "desktop",
                ["go", "test", f"-overlay={overlay / 'overlay.json'}",
                 "-count=1", "-json", "-mod=readonly", "-timeout=90s",
                 "./internal/desktop", "-run", f"^{GO_TEST}$"],
                desktop_env, args.timeout, desktop=True,
            ))
    runtime = tuple(name for name in selected if name in DOTNET_SCENARIOS)
    if runtime:
        try:
            assembly = build_dotnet(temp, env, args.timeout)
        except LabError as exc:
            reports.extend(blocked_scenario(name, str(exc)) for name in runtime)
        else:
            for name in runtime:
                reports.append(run_scenario(name, ["dotnet", str(assembly), name], env, args.timeout))
    return {"version": VERSION, "passed": all(report["passed"] for report in reports), "scenarios": reports}


def write_report(path, content):
    with path.open("x", encoding="utf-8", newline="\n") as stream:
        stream.write(content)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bridge", type=Path, help="released Player Sync ZIP for the desktop fixture")
    parser.add_argument("--scenario", choices=("all", *SCENARIOS), default="all")
    parser.add_argument("--timeout", type=positive_seconds, default=180, help="seconds per subprocess")
    parser.add_argument("--json", type=Path, help="write a JSON report to a new file")
    parser.add_argument("--html", type=Path, help="write an HTML report to a new file")
    args = parser.parse_args(argv)
    outputs = [path for path in (args.json, args.html) if path is not None]
    if len({path.resolve() for path in outputs}) != len(outputs):
        parser.error("choose distinct paths for JSON and HTML reports")
    if any(os.path.lexists(path) for path in outputs):
        parser.error("reports require new output files")
    with tempfile.TemporaryDirectory(prefix="player-sync-lab-") as directory:
        report = run_lab(args, Path(directory))
    try:
        if args.json:
            write_report(args.json, json.dumps(report, indent=2, ensure_ascii=False) + "\n")
        if args.html:
            from lab_report import render
            write_report(args.html, render(report))
    except OSError as exc:
        print(f"Could not write a new report file ({type(exc).__name__}).")
        return 1
    passed = sum(result["passed"] for result in report["scenarios"])
    print(f'{passed}/{len(report["scenarios"])} scenarios passed.')
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
