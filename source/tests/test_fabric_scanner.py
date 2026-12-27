"""Exercise the metadata scanner with locally compiled stand-ins."""

import argparse
import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

from mod_fabric import analyze
from player_sync_lab import offline_environment


GAME = """
using System;
using System.Collections.Generic;
using System.Collections.ObjectModel;

namespace TestGame;

public sealed class Item {}

public sealed class Inventory
{
    public void Move(List<Item> items, Action<bool> finished, ReadOnlyCollection<Item> observed) =>
        Update();
    public void Move(int quantity) => Update();
    public void Update() {}
}
"""

MOD = """
using System;
using System.Collections.Generic;
using System.Collections.ObjectModel;
using TestGame;

namespace HarmonyLib
{
    [AttributeUsage(AttributeTargets.Class | AttributeTargets.Method, AllowMultiple = true)]
    public sealed class HarmonyPatch : Attribute
    {
        public HarmonyPatch(Type type, string name) {}
        public HarmonyPatch(Type type, string name, params Type[] args) {}
        public HarmonyPatch(string type, string name) {}
    }

    public sealed class HarmonyTargetMethod : Attribute {}
}

namespace BepInEx
{
    public sealed class BepInPlugin : Attribute
    {
        public BepInPlugin(string guid, string name, string version) {}
    }

    public sealed class BepInDependency : Attribute
    {
        public enum DependencyFlags { HardDependency = 1, SoftDependency = 2 }
        public BepInDependency(string id, DependencyFlags flags) {}
    }
}

namespace Fixture
{
    using BepInEx;
    using HarmonyLib;

    [BepInPlugin("test.mod", "Patch fixture", "1.2.3")]
    [BepInDependency("test.helper", BepInDependency.DependencyFlags.SoftDependency)]
    public sealed class Program
    {
        public Program() => throw new Exception("The fixture must only be scanned.");
        public void Handle(Inventory inventory) => inventory.Update();
    }

    [HarmonyPatch(typeof(Inventory), "Move", typeof(List<Item>), typeof(Action<bool>),
        typeof(ReadOnlyCollection<Item>))]
    public sealed class Exact { public static bool Prefix() => false; }

    [HarmonyPatch(typeof(Inventory), "Move")]
    public sealed class Ambiguous { public static void Postfix() {} }

    [HarmonyPatch(typeof(Inventory), "Move")]
    public sealed class Dynamic
    {
        [HarmonyTargetMethod]
        public static object TargetMethod() => throw new Exception("Do not execute the mod.");
        public static void Postfix() {}
    }

    [HarmonyPatch("SecondMod.Helper, Helper", "Work")]
    public sealed class CrossMod { public static void Prefix() {} }
}
"""

HELPER = """
namespace SecondMod;
public sealed class Helper { public void Work() {} }
"""


@unittest.skipUnless(os.environ.get("PLAYER_SYNC_TEST_CECIL"), "a trusted local Cecil fixture is required")
class ScannerFixture(unittest.TestCase):
    def compile(self, root, name, source, env, extra_reference=""):
        project = root / name
        project.mkdir()
        (project / "Fixture.cs").write_text(source, encoding="utf-8")
        csproj = project / f"{name}.csproj"
        csproj.write_text(
            '<Project Sdk="Microsoft.NET.Sdk">'
            '<PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>'
            f'{extra_reference}</Project>', encoding="utf-8",
        )
        subprocess.run(
            ["dotnet", "build", str(csproj), "--nologo", "-p:NuGetAudit=false",
             "--source", str(root / "empty"), "--output", str(project / "result")],
            env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
            text=True, check=True, timeout=60,
        )
        return project / "result" / f"{name}.dll"

    def test_exact_generic_patches_calls_cross_mod_and_audit(self):
        with tempfile.TemporaryDirectory(prefix="player-sync-scanner-fixture-") as directory:
            root = Path(directory)
            (root / "empty").mkdir()
            work = root / "analysis"
            work.mkdir()
            plugins = root / "BepInEx" / "plugins"
            plugins.mkdir(parents=True)
            env = offline_environment(root)
            game = self.compile(root, "Assembly-CSharp", GAME, env)
            from xml.sax.saxutils import escape
            reference = ('<ItemGroup><Reference Include="Assembly-CSharp"><HintPath>'
                         + escape(str(game)) + '</HintPath></Reference></ItemGroup>')
            mod = self.compile(root, "Fixture", MOD, env, reference)
            helper = self.compile(root, "Helper", HELPER, env)
            shutil.copyfile(mod, plugins / "Fixture.dll")
            shutil.copyfile(helper, plugins / "Helper.dll")
            (plugins / "Unreadable.dll").write_bytes(b"not an assembly")
            result = analyze(argparse.Namespace(
                bepinex=plugins.parent, guest_bepinex=None, game=game, timeout=60,
                cecil=Path(os.environ["PLAYER_SYNC_TEST_CECIL"]),
            ), work)

            host = result["host"]
            self.assertEqual(host["game"]["sha256"], hashlib.sha256(game.read_bytes()).hexdigest())
            plugin = next(item for item in host["mods"] if item["id"] == "fixture")
            self.assertEqual((plugin["guid"], plugin["version"]), ("test.mod", "1.2.3"))
            self.assertEqual(plugin["dependencies"], [{"id": "test.helper", "optional": True}])
            self.assertEqual(len(host["patches"]), 1, host["audit"])
            patch = host["patches"][0]
            self.assertEqual(patch["kind"], "prefix")
            self.assertTrue(patch["canSkip"])
            target = patch["target"]
            self.assertIn("List`1<TestGame.Item>", target)
            self.assertIn("Action`1<System.Boolean>", target)
            self.assertIn("ReadOnlyCollection`1<TestGame.Item>", target)
            update = "System.Void TestGame.Inventory::Update()"
            self.assertTrue(any(row["mod"] == "fixture" and row["target"] == update for row in host["calls"]))
            self.assertIn({"source": target, "target": update}, host["gameCalls"])
            self.assertTrue(any(row["mod"] == "fixture" and row["targetMod"] == "helper" and
                                row["target"] == "System.Void SecondMod.Helper::Work()"
                                for row in host["modPatches"]))
            audit_reasons = {entry["reason"] for entry in host["audit"]}
            self.assertTrue({"harmony-overload-ambiguous", "dynamic-harmony-target",
                             "assembly-unreadable"}.issubset(audit_reasons), host["audit"])
