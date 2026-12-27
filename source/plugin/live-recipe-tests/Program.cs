using System;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using BepInEx.Logging;
using HarmonyLib;
using HudMetrics;
using PlanetCrafterPlayerSync;

const string Pattern = "{0} kW - {1} kW = {2} kW";
const string Native = "45962 kW - 42190 kW = 3772 kW";
const string Baseline = "42190 kW / 45962 kW";
const string Changed = "42190 of 45962 kW (3772 kW reserve)";
int checks = 0;
long now = DateTimeOffset.UtcNow.ToUnixTimeSeconds();

void Check(bool condition, string title)
{
    if (!condition) throw new InvalidOperationException(title);
    checks++;
}

LiveRecipe Recipe(string pattern = Pattern, string guard = "0-1=2", string output = "{1} of {0} kW ({2} kW reserve)",
    int revision = 1, long expiry = 0) => new LiveRecipe
{
    schema = 1, id = "hud-power", revision = revision, expires = expiry == 0 ? now + 120 : expiry,
    target = LiveRecipe.HudTarget, version = LiveRecipe.HudVersion, sha256 = LiveRecipe.HudHash,
    hook = "hud.power", pattern = pattern, guard = guard, output = output
};

var program = Recipe().Compile(now);
Check(program.Format(Native) == Changed && PowerReadout.Format(Native) == Baseline, "New format differs from the compiled default");
Check(program.Format("0 kW - 42 kW = -42 kW") == "42 of 0 kW (-42 kW reserve)", "Negative balance preserved");
Check(program.Format(Baseline) == Baseline, "Do not reformat an already formatted row");
Check(program.Format("10 kW - 4 kW = 5 kW") == "10 kW - 4 kW = 5 kW", "Incorrect arithmetic leaves native output");
Check(program.Format("9223372036854775808 kW - 3 kW = 0 kW") == "9223372036854775808 kW - 3 kW = 0 kW", "Reject out of range capture");
Check(program.Format("9223372036854775807 kW - -1 kW = -9223372036854775808 kW") ==
    "9223372036854775807 kW - -1 kW = -9223372036854775808 kW", "Checked arithmetic cannot wrap");
Check(Recipe("{1} kW - {0} kW = {2} kW", "1-0=2").Compile(now).Format(Native) ==
    "45962 of 42190 kW (3772 kW reserve)", "Honor explicit capture positions and reverse guard");
Check(Recipe("{0} plus {1} gives {2}", "0+1=2", "{2} kW").Compile(now).Format("2 plus -1 gives 1") == "1 kW",
    "Only bounded addition is supported alongside subtraction");
Check(Recipe("{0}+{1}={2}", "0+1=2", "{2}").Compile(now).Format("-9223372036854775808+0=-9223372036854775808") ==
    "-9223372036854775808", "Read complete signed long values");
Check(Recipe(output: "Power {1}: {0} kW ({2} / {2})").Valid(now), "Allow up to four output substitutions");
foreach (string malformed in new[] { "{0}{1} kW - {2}", "{0} kW - {0} kW = {2}", "1{0} kW - {1} kW = {2}", Pattern + "}", "[{0}] - {1} = {2}" })
    Check(!Recipe(pattern: malformed).Valid(now), "Reject malformed input template");
foreach (string malformed in new[] { "{3}", "{0} {1} {2} {0} {1}", "Static label", "{{0}}", "<b>{0}</b>", "{0} é", "{0}" + new string(' ', 78) })
    Check(!Recipe(output: malformed).Valid(now), "Reject unsupported display syntax or substitution count");
Check(!Recipe(guard: "0*1=2").Valid(now) && !Recipe(revision: 0).Valid(now) && !Recipe(expiry: now).Valid(now),
    "Reject arbitrary guards, invalid revisions and expired recipes");
var mismatch = Recipe();
mismatch.sha256 = new string('a', 64);
Check(!mismatch.Valid(now), "Verify the reviewed exact target digest");
var revoke = Recipe("", "", "");
revoke.revoked = true;
Check(revoke.Valid(now) && revoke.Compile(now) == null, "A valid revocation contains no executable recipe");
revoke.output = "{0}";
Check(!revoke.Valid(now), "A revocation may not carry an output");

var config = new ConfigFile();
var log = new ManualLogSource();
var target = AccessTools.Method(typeof(MetricCatalog), "ReadPower");
Chainloader.PluginInfos[LiveRecipe.HudTarget] = new PluginInfo { Instance = new FixturePlugin() };
Check(!HudPowerDisplay.ApplyRecipe(Recipe(), now), "A recipe requires the running reviewed HUD hook");
HudPowerDisplay.StartDisplay(config, log);
Check(Harmony.Render(target, Native) == Baseline, "Show baseline before approving a recipe");
Check(HudPowerDisplay.ApplyRecipe(Recipe(), now) && Harmony.Render(target, Native) == Changed,
    "Apply a genuinely different layout in the same HUD process");
Check(HudPowerDisplay.ApplyRecipe(Recipe(output: Pattern, revision: 2), now) && Harmony.Render(target, Native) == Native,
    "A native-layout recipe supersedes baseline without double formatting");
Check(!HudPowerDisplay.ApplyRecipe(Recipe(), now) && !HudPowerDisplay.ApplyRecipe(mismatch, now) &&
    HudPowerDisplay.ActiveRecipeRevision(now) == 2, "A malformed or lower revision does not displace the active recipe");
HudPowerDisplay.WithdrawRecipe();
Check(HudPowerDisplay.ActiveRecipeRevision(now) == 0 && Harmony.Render(target, Native) == Baseline,
    "Withdrawal restores baseline on the same open HUD");
Check(HudPowerDisplay.ApplyRecipe(Recipe(revision: 2, expiry: now + 5), now) &&
    HudPowerDisplay.ActiveRecipeRevision(now + 5) == 0 && Harmony.Render(target, Native) == Baseline,
    "Expiry restores baseline without reloading the plugin");
Check(HudPowerDisplay.ApplyRecipe(Recipe(revision: 2), now), "A locally withdrawn revision may be freshly approved");
config.Display.Value = false;
Check(HudPowerDisplay.ActiveRecipeRevision(now) == 0 && Harmony.Render(target, Native) == Native &&
    !HudPowerDisplay.ApplyRecipe(Recipe(), now), "Local disable restores native output and blocks activation");
config.Display.Value = true;
Check(Harmony.Render(target, Native) == Baseline, "Reenable restores the configured baseline");
HudPowerDisplay.StopDisplay(log);
Check(Harmony.Render(target, Native) == Native && HudPowerDisplay.ActiveRecipeRevision(now) == 0,
    "Tearing down Player Sync leaves native HUD output");
Console.WriteLine(checks + " live recipe checks passed.");
