import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import mod_fabric


def fixture():
    return dict(mods=[], patches=[], calls=[], gameCalls=[], audit=[])


def mod(name, sha256="a", version="1.0.0"):
    return dict(id=name.casefold(), name=name, guid=f"test.{name.casefold()}", version=version,
                dll=f"{name}.dll", sha256=sha256, dependencies=[])


class GraphTests(unittest.TestCase):
    def test_exact_overloads_and_shared_vanilla_route(self):
        scan = fixture()
        zero = "System.Void Game.Inventory::Add()"
        one = "System.Void Game.Inventory::Add(System.Int32)"
        entry = "System.Void Game.Inventory::Populate()"
        scan["patches"] = [
            dict(mod="alpha", handler="Before", kind="prefix", target=zero, canSkip=True),
            dict(mod="beta", handler="After", kind="postfix", target=zero, canSkip=False),
            dict(mod="beta", handler="Other", kind="postfix", target=one, canSkip=False),
        ]
        scan["calls"] = [dict(mod="gamma", source="OnStart", target=entry)]
        scan["gameCalls"] = [dict(source=entry, target=zero), dict(source=zero, target=entry)]
        groups = {group["target"]: group for group in mod_fabric.build_groups(scan)}
        self.assertTrue(groups[zero]["shared"])
        self.assertFalse(groups[one]["shared"])
        self.assertTrue(groups[zero]["patches"][0]["canSkip"])
        self.assertEqual(groups[zero]["paths"], [(entry, zero)])
        self.assertEqual(groups[zero]["calls"], scan["calls"])
        self.assertEqual(groups[one]["calls"], [])
        self.assertEqual(groups[entry]["calls"], scan["calls"])

    def test_drone_map_can_show_game_only_route(self):
        scan = fixture()
        entry = "System.Void SpaceCraft.UiWindowMap::ShowUiDepenfingOfRocket()"
        route = "System.Void SpaceCraft.LogisticManager::SetDronesMapVisibility(System.Boolean)"
        target = "System.Void SpaceCraft.Drone::SetMapMarkerVisibility(System.Boolean)"
        scan["gameCalls"] = [dict(source=entry, target=route), dict(source=route, target=target)]
        groups = {group["target"]: group for group in mod_fabric.build_groups(scan)}
        self.assertTrue(groups[target]["mapTarget"])
        self.assertEqual(groups[target]["paths"], [(route, target), (entry, route, target)])
        self.assertEqual(groups[target]["patches"], [])
        self.assertEqual(groups[target]["calls"], [])

    def test_bounded_paths_are_audited(self):
        scan = fixture()
        scan["patches"] = [dict(mod="alpha", handler="Before", kind="prefix", target="target", canSkip=True)]
        scan["gameCalls"] = [dict(source="node-0", target="target")]
        scan["gameCalls"] += [dict(source=f"node-{i}", target=f"node-{i - 1}") for i in range(1, 10)]
        groups = mod_fabric.build_groups(scan)
        self.assertEqual(len(groups[0]["paths"]), mod_fabric.MAX_GAME_HOPS)
        self.assertEqual(scan["audit"][0]["reason"], "route-limit")

    def test_host_guest_drift_uses_bytes(self):
        host, guest = fixture(), fixture()
        host["mods"] = [mod("Shared"), mod("Drift"), mod("Host")]
        guest["mods"] = [mod("Shared"), mod("Drift", sha256="b"), mod("Guest")]
        statuses = {row["id"]: row["status"] for row in mod_fabric.compare_mods(host, guest)}
        self.assertEqual(statuses, dict(drift="build-diff", host="host-only", guest="guest-only", shared="match"))


class StartupTests(unittest.TestCase):
    def test_last_startup_and_exact_version(self):
        scan = fixture()
        scan["mods"] = [mod("Old"), mod("New"), mod("Version", version="2.0.0")]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "LogOutput.log").write_text(
                "[Message:   BepInEx] Chainloader started\n"
                "[Info   :   BepInEx] Loading [Old 1.0.0]\n"
                "[Message:   BepInEx] BepInEx 5.4.23.5\n"
                "[Message:   BepInEx] Chainloader started\n"
                "[Info   :   BepInEx] Loading [New 1.0.0]\n"
                "[Info   :   BepInEx] Loading [Version 1.0.0]\n"
                "[Info   :    New Mod] private text that must stay in the log\n",
                encoding="utf-8",
            )
            mod_fabric.prepare_scan(scan, root)
        self.assertEqual([m["loaded"] for m in scan["mods"]], [None, True, None])
        self.assertEqual(scan["counters"]["loadObservations"], 1)
        self.assertNotIn("private text", str(scan))

    def test_large_log_is_unknown(self):
        scan = fixture()
        scan["mods"] = [mod("Old")]
        with tempfile.TemporaryDirectory() as directory, patch.object(mod_fabric, "MAX_LOG_BYTES", 64):
            root = Path(directory)
            (root / "LogOutput.log").write_text(
                "[Message:   BepInEx] Chainloader started\n[Info   :   BepInEx] Loading [Old 1.0.0]\n",
                encoding="utf-8",
            )
            mod_fabric.observe_loading(scan, root)
        self.assertIsNone(scan["mods"][0]["loaded"])
        self.assertEqual(scan["audit"][0]["reason"], "log-limit")
