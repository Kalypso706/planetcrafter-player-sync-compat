"""Generate an offline Player Sync mod interaction map and what-if report."""

import argparse
from collections import Counter, defaultdict, deque
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile

from player_sync_lab import LabError, ROOT, offline_environment, positive_seconds, write_report


SCAN_KEYS = ("mods", "patches", "calls", "gameCalls", "audit")
MAX_LOG_BYTES = 8 * 1024 * 1024
MAX_SCAN_BYTES = 96 * 1024 * 1024
MAX_CECIL_BYTES = 16 * 1024 * 1024
DEFAULT_CECIL_HASH = "7ae470288fff4a402899c254d0a76cefef55877f5c54f96e83c797cc5bb6e2f6"
MAX_GAME_HOPS = 3
MAX_REACHED = 384
MAX_EXAMPLE_PATHS = 12
STARTUP = re.compile(rb"^\[[^\r\n\]]*:\s*BepInEx\]\s*Chainloader started\s*$")
BANNER = re.compile(rb"^\[[^\r\n\]]*:\s*BepInEx\]\s*BepInEx [0-9].*$")
LOADING = re.compile(rb"^\[[^\r\n\]]*:\s*BepInEx\]\s*Loading \[(.*) ([^\s\]]+)\]\s*$")
MAP_TARGETS = {
    "SpaceCraft.Drone::AddDroneToFleet", "SpaceCraft.LogisticManager::AddDroneToFleet",
    "SpaceCraft.LogisticManager::InitLogistics", "SpaceCraft.LogisticManager::SetDronesMapVisibility",
    "SpaceCraft.Drone::SetMapMarkerVisibility",
}


def note(scan, reason, detail):
    scan["audit"].append(dict(mod="scan", reason=reason, detail=detail))


def observe_loading(scan, root):
    """Match startup evidence by version and display name without exporting logs."""
    log = root / "LogOutput.log"
    entries = set()
    try:
        if log.is_symlink() or not log.is_file():
            raise OSError
        with log.open("rb") as stream:
            chunk = stream.read(MAX_LOG_BYTES + 1)
        bounded = len(chunk) <= MAX_LOG_BYTES
        if not bounded:
            note(scan, "log-limit", "Startup observations are unknown because the log exceeded the scan limit.")
        latest_session = False
        for line in chunk[:MAX_LOG_BYTES].splitlines() if bounded else ():
            if BANNER.fullmatch(line):
                entries.clear()
                latest_session = False
                continue
            if STARTUP.fullmatch(line):
                entries.clear()
                latest_session = True
                continue
            match = LOADING.fullmatch(line) if latest_session else None
            if match:
                entries.add(tuple(field.decode("utf-8", "replace").strip().casefold() for field in match.groups()))
        if bounded and not latest_session:
            note(scan, "log-startup-unseen", "The log contained no recognizable chainloader startup.")
    except OSError:
        note(scan, "log-unavailable", "No readable regular BepInEx startup log was available.")
    identities = Counter((m["name"].strip().casefold(), m["version"].strip().casefold()) for m in scan["mods"])
    for mod in scan["mods"]:
        key = (mod["name"].strip().casefold(), mod["version"].strip().casefold())
        mod["loaded"] = True if key in entries and identities[key] == 1 and mod["guid"] else None
    if any(identities[key] > 1 for key in entries):
        note(scan, "ambiguous-log-identity", "A startup entry matched multiple DLLs by display name and version.")


def routes_to(target, inbound):
    """Find one shortest path per reachable game method within fixed bounds."""
    routes = {target: (target,)}
    frontier = deque([target])
    truncated = False
    while frontier:
        method = frontier.popleft()
        path = routes[method]
        for caller in inbound.get(method, ()):
            if caller in routes:
                continue
            if len(path) > MAX_GAME_HOPS or len(routes) == MAX_REACHED:
                truncated = True
                break
            routes[caller] = (caller, *path)
            frontier.append(caller)
    return routes, truncated


def build_groups(scan):
    incoming = defaultdict(set)
    for edge in scan["gameCalls"]:
        incoming[edge["target"]].add(edge["source"])
    inbound = {target: sorted(callers) for target, callers in incoming.items()}
    patches, calls = defaultdict(list), defaultdict(list)
    for patch in scan["patches"]:
        patches[patch["target"]].append(patch)
    for call in scan["calls"]:
        calls[call["target"]].append(call)
    map_targets = {
        edge[endpoint] for edge in scan["gameCalls"] for endpoint in ("target", "source")
        if edge[endpoint].split("(", 1)[0].split(" ", 1)[-1] in MAP_TARGETS
    }
    targets = patches.keys() | calls.keys() | map_targets
    groups = []
    bounded, sampled = 0, 0
    for target in sorted(targets):
        detailed = target in patches or target in map_targets or len({row["mod"] for row in calls.get(target, ())}) > 1
        routes, truncated = routes_to(target, inbound) if detailed else ({target: (target,)}, False)
        bounded += truncated
        path_examples = sorted(
            (path for method, path in routes.items() if method != target),
            key=lambda path: (path[0] not in calls, len(path), path),
        )
        sampled += len(path_examples) > MAX_EXAMPLE_PATHS
        target_patches = sorted(patches[target], key=lambda row: (row["mod"], row["kind"], row["handler"]))
        target_calls = sorted(
            (row for method in routes for row in calls.get(method, ())),
            key=lambda row: (len(routes[row["target"]]), row["mod"], row["source"], row["target"]),
        )
        mod_count = len({row["mod"] for row in target_patches if row["kind"] != "reverse"})
        groups.append(dict(
            target=target, patches=target_patches, calls=target_calls,
            paths=path_examples[:MAX_EXAMPLE_PATHS], shared=mod_count > 1, mapTarget=target in map_targets,
        ))
    if bounded:
        note(scan, "route-limit", f"Vanilla callers beyond the traversal bounds were omitted for {bounded} targets.")
    if sampled:
        note(scan, "route-sample", f"At most {MAX_EXAMPLE_PATHS} example paths are shown for {sampled} targets.")
    return sorted(groups, key=lambda group: (not group["shared"], not group["mapTarget"], not group["patches"], group["target"]))


def compare_mods(host, guest):
    host_mods = {mod["id"]: mod for mod in host["mods"]}
    guest_mods = {mod["id"]: mod for mod in guest["mods"]}
    comparison = []
    for mod_id in sorted(host_mods.keys() | guest_mods.keys()):
        left, right = host_mods.get(mod_id), guest_mods.get(mod_id)
        if left is None:
            status = "guest-only"
        elif right is None:
            status = "host-only"
        else:
            status = "match" if left["sha256"] == right["sha256"] else "build-diff"
        comparison.append(dict(
            id=mod_id, name=(left or right)["name"], status=status,
            hostVersion=left["version"] if left else "", guestVersion=right["version"] if right else "",
        ))
    return comparison


def prepare_scan(scan, root):
    observe_loading(scan, root)
    scan["groups"] = build_groups(scan)
    scan["counters"] = {key: len(scan[key]) for key in (*SCAN_KEYS, "groups")}
    scan["counters"]["modPatches"] = len(scan.get("modPatches", []))
    scan["counters"]["patchTargets"] = len({
        patch["target"] for patch in scan["patches"] if patch["kind"] != "reverse"
    })
    scan["counters"]["sharedTargets"] = sum(group["shared"] for group in scan["groups"])
    scan["counters"]["loadObservations"] = sum(mod["loaded"] is True for mod in scan["mods"])
    return scan


def build_report(host, guest, shared_inventory):
    comparison = compare_mods(host, guest)
    return dict(
        host=host, guest=guest, comparison=comparison, shared_inventory=shared_inventory,
        counters=dict(
            host=host["counters"], guest=guest["counters"],
            comparison=dict(sorted(Counter(row["status"] for row in comparison).items())),
        ),
    )


def run_dotnet(arguments, env, timeout, output):
    try:
        result = subprocess.run(
            ["dotnet", *map(str, arguments)], cwd=ROOT, env=env, timeout=timeout,
            stdin=subprocess.DEVNULL, stdout=output, stderr=subprocess.DEVNULL, check=False,
        )
    except FileNotFoundError as exc:
        raise LabError("The .NET 8 SDK is required.") from exc
    except subprocess.TimeoutExpired as exc:
        raise LabError("The scanner exceeded the time limit.") from exc
    if result.returncode:
        raise LabError("The offline scanner build or scan failed. Check the .NET 8 SDK, Cecil and assembly inputs.")


def scan_profile(tool, root, game, env, timeout, output):
    with output.open("wb") as stream:
        run_dotnet([tool, root, game], env, timeout, stream)
    if output.stat().st_size > MAX_SCAN_BYTES:
        raise LabError("The scanner output exceeded the size limit.")
    try:
        scan = json.loads(output.read_bytes())
    except (ValueError, RecursionError) as exc:
        raise LabError("The scanner returned invalid JSON.") from exc
    if not isinstance(scan, dict) or any(not isinstance(scan.get(key), list) for key in SCAN_KEYS):
        raise LabError("The scanner returned an incomplete interaction graph.")
    return prepare_scan(scan, root)


def analyze(args, temp):
    root, game = args.bepinex.expanduser().resolve(), args.game.expanduser().resolve()
    guest_root = args.guest_bepinex.expanduser().resolve() if args.guest_bepinex else root
    if not all((path / "plugins").is_dir() for path in (root, guest_root)) or not game.is_file():
        raise LabError("Supply a BepInEx directory containing plugins for each role and the game assembly.")
    cecil = args.cecil.expanduser() if args.cecil else root / "core" / "Mono.Cecil.dll"
    if not cecil.is_file():
        raise LabError("Supply the local trusted Mono.Cecil.dll using --cecil.")
    with cecil.open("rb") as stream:
        reader = stream.read(MAX_CECIL_BYTES + 1)
    if not reader or len(reader) > MAX_CECIL_BYTES:
        raise LabError("The Cecil assembly was empty or exceeded the size limit.")
    if args.cecil is None and hashlib.sha256(reader).hexdigest() != DEFAULT_CECIL_HASH:
        raise LabError("Supply a trusted Mono.Cecil.dll using --cecil. The host copy differs from the verified reader.")
    trusted_reader = temp / "Mono.Cecil.dll"
    trusted_reader.write_bytes(reader)
    env = offline_environment(temp)
    env["CecilPath"] = str(trusted_reader)
    package_source = temp / "empty-source"
    package_source.mkdir()
    output = temp / "scanner"
    run_dotnet(
        ["build", ROOT / "tests/mod-fabric/ModFabric.csproj", "--source", package_source,
         "--artifacts-path", temp / "artifacts", "--output", output, "--nologo", "-p:NuGetAudit=false"],
        env, args.timeout, subprocess.DEVNULL,
    )
    tool = output / "ModFabric.dll"
    host = scan_profile(tool, root, game, env, args.timeout, temp / "host.json")
    guest = host if root == guest_root else scan_profile(tool, guest_root, game, env, args.timeout, temp / "guest.json")
    data = build_report(host, guest, root == guest_root)
    from fabric_policy import enrich
    enrich(data, root)
    return data


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bepinex", type=Path, required=True, help="trusted local host BepInEx directory")
    parser.add_argument("--guest-bepinex", type=Path, help="optional separate guest BepInEx directory")
    parser.add_argument("--game", type=Path, required=True, help="Planet Crafter Assembly-CSharp.dll")
    parser.add_argument("--cecil", type=Path, help="trusted Mono.Cecil.dll used by the scanner, defaults to host BepInEx/core")
    parser.add_argument("--json", type=Path, help="write the full graph to a new JSON file")
    parser.add_argument("--html", type=Path, help="write the interactive report to a new HTML file")
    parser.add_argument("--timeout", type=positive_seconds, default=120, help="seconds per scanner process")
    args = parser.parse_args(argv)
    outputs = [path for path in (args.json, args.html) if path is not None]
    if len({path.resolve() for path in outputs}) != len(outputs):
        parser.error("choose different paths for JSON and HTML")
    if any(os.path.lexists(path) for path in outputs):
        parser.error("report destinations must be new files")
    try:
        with tempfile.TemporaryDirectory(prefix="player-sync-fabric-") as directory:
            data = analyze(args, Path(directory))
        if args.json:
            write_report(args.json, json.dumps(data, ensure_ascii=True, separators=(",", ":")) + "\n")
        if args.html:
            from fabric_report import render
            write_report(args.html, render(data))
    except LabError as exc:
        print(f"Mod interaction scan failed. {exc}")
        return 1
    except (OSError, KeyError, TypeError, ValueError) as exc:
        print(f"Mod interaction scan failed. Check the inputs and output directory ({type(exc).__name__}).")
        return 1
    counters = data["counters"]["host"]
    print(f'{counters["mods"]} host assemblies, {counters["patches"]} Harmony records '
          f'across {counters["patchTargets"]} patched game methods, '
          f'{counters["modPatches"]} cross-mod patches, '
          f'{counters["calls"]} mod-to-game calls, {counters["sharedTargets"]} shared targets, '
          f'{counters["audit"]} audit entries.')
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
