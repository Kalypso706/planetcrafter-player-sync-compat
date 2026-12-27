import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from fabric_policy import enrich, evidence

PREFIX = "[Info   :PlanetCrafter Player Sync] Collision guard "
START = "[Message:   BepInEx] BepInEx 5.4.23.5\n"


class FabricPolicyTests(unittest.TestCase):
    def test_latest_summary_and_privacy(self):
        with TemporaryDirectory() as d:
            root = Path(d)
            summary = PREFIX + "interventions. Craft checks {} · removal hooks 2 · shared key presses 3 · scale reads 4 · modifier presses 5 · descent reads 6\n"
            (root / "LogOutput.log").write_text(
                START + PREFIX + "Crafting. Inventory Stacking owns ingredient checks and removal.\n" +
                START + PREFIX + "Stash hotkey. Quick Stash Nearby owns PRIVATE_VALUE.\n" +
                summary.format(33) + summary.format(44), encoding="utf-8")
            states, counts, issue = evidence(root)
            self.assertEqual(states, {"Stash hotkey": "active"})
            self.assertEqual(counts["craft checks"], 44)
            self.assertFalse(issue)
            self.assertNotIn("PRIVATE_VALUE", json.dumps([states, counts, issue]))

    def test_examples_and_missing_log(self):
        data = dict(host=dict(policyExamples=dict(craft=True, craftRemoteOff=False,
                    shared=True, separate=False, small=1.0, large=0.75)), counters={})
        with TemporaryDirectory() as d:
            enrich(data, Path(d))
        self.assertEqual(data["counters"]["policyBranches"], 6)
        self.assertIn("missing", data["guardEvidence"]["issue"])
        self.assertEqual(len(data["policies"]), 3)
        self.assertIn("36 slots use 75%", data["policies"][2]["enabled"])
        self.assertIn("unconfirmed", data["policies"][0]["detail"])
