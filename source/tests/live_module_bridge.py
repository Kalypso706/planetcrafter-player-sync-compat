#!/usr/bin/env python3
"""Build fixtures and test signed module lifecycle through the desktop and game bridge."""

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time


ROOT = Path(__file__).resolve().parent.parent


def build(project: Path, artifact_root: Path, offline_source: Path, sdk: Path | None = None) -> Path:
    subprocess.run(
        [
            "dotnet",
            "build",
            str(project),
            "--configuration",
            "Release",
            "--artifacts-path",
            str(artifact_root),
            "--source",
            str(offline_source),
            "--nologo",
            *([f"-p:RepairFixtureSdk={sdk}"] if sdk else []),
        ],
        cwd=ROOT,
        check=True,
    )
    matches = list((artifact_root / "bin").rglob(project.with_suffix(".dll").name))
    if len(matches) != 1:
        raise RuntimeError(f"Expected one build result for {project.name}, found {len(matches)}")
    return matches[0]


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--race", action="store_true", help="run the desktop tests with Go's race detector")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="playersync-live-module-test-") as temp:
        work = Path(temp)
        cache_only = work / "offline-source"
        cache_only.mkdir()
        projects = ROOT / "plugin" / "live-module-tests" / "modules"
        bridge = build(
            ROOT / "plugin" / "repair-channel-tests" / "RepairChannelTests.csproj",
            work / "bridge",
            cache_only,
        )
        expiry = int(time.time()) + 3600
        fixtures = work / "signed"
        entries = [
            ("demo-storage", 1, "example.inventory", "1.2.3", "a", "InventoryOne"),
            ("demo-automation", 1, "example.drones", "2.3.4", "b", "DroneOne"),
            ("demo-storage", 2, "example.inventory", "1.2.3", "a", "InventoryTwo"),
            ("demo-automation", 2, "example.drones", "2.3.4", "b", None),
        ]
        sign_args = []
        binaries = []
        for id_, revision, target, version, digest_character, name in entries:
            stem = f"{id_}-{revision}"
            draft_file = work / f"{stem}.json"
            draft = {
                "schema": 1,
                "id": id_,
                "revision": revision,
                "expires": expiry,
                "revoked": name is None,
                "target": target,
                "version": version,
                "sha256": digest_character * 64,
                "moduleSha256": "",
                "entry": f"FixtureModules.{name}" if name else "",
                "summary": "Synthetic lifecycle fixture",
            }
            draft_file.write_text(json.dumps(draft), encoding="utf-8")
            if name is None:
                sign_args.extend([str(draft_file), "-"])
                continue
            project = projects / name / f"{name}.csproj"
            dll = build(project, work / name, cache_only, bridge)
            binaries.append((dll, stem))
            sign_args.extend([str(draft_file), str(dll)])
        # The fixture signer generates and discards its private key in memory.
        # Only its public verification key and signed packages leave the process.
        subprocess.run(
            ["go", "run", "./cmd/modulefeed", "-fixtures", "-out", str(fixtures), *sign_args],
            cwd=ROOT,
            check=True,
        )
        for dll, stem in binaries:
            shutil.copyfile(dll, fixtures / f"{stem}.dll")
        command = ["go", "test", "-count=1", "-v", f"-overlay={fixtures / 'overlay.json'}"]
        if args.race:
            command.append("-race")
        command.extend(["./internal/desktop", "-run", "^TestSignedModule(BridgeRoundTrip|RejectsRemoteActivation)$"])
        subprocess.run(
            command,
            cwd=ROOT,
            check=True,
            env={
                **os.environ,
                "PLAYER_SYNC_TEST_MODULE_FIXTURE": str(fixtures),
                "PLAYER_SYNC_TEST_REPAIR_CHANNEL_DLL": str(bridge),
            },
        )


if __name__ == "__main__":
    main()
