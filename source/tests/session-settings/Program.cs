using System;
using System.Globalization;
using PlanetCrafterPlayerSync;

int passed = 0;
void Check(bool ok, string description)
{
    if (!ok) throw new InvalidOperationException(description);
    passed++;
}

var rover = SessionSettingPolicy.Find("local.planetcrafter.rovergears", "1.2.0");
var stacking = SessionSettingPolicy.Find("com.frozenshtoldts.inventorystacking", "2.0.7");
Check(rover != null && rover.Fields.Length == 6, "Exact supported Rover Gears build has six known fields");
Check(stacking != null && stacking.Fields.Length == 5, "Exact supported Inventory Stacking build has five known fields");
Check(SessionSettingPolicy.Find(rover.Id, "1.2.1") == null, "Unknown versions cannot accept settings");
Check(SessionSettingPolicy.Find("test.unknown", "1.2.0") == null, "Unknown mods cannot accept settings");
Check(Array.TrueForAll(rover.Fields, field => field.Section == "General" || field.Section == "Speed"),
    "Rover settings exclude controls and HUD");
Check(Array.TrueForAll(stacking.Fields, field => field.Section != "Controls"), "Stacking settings exclude controls");

string roverVector = "R1:1,1,25,50,100,125";
string stackingVector = "I1:100,1,1,1,50.25";
var savedCulture = CultureInfo.CurrentCulture;
try
{
    CultureInfo.CurrentCulture = CultureInfo.GetCultureInfo("fr-FR");
    Check(SessionSettingPolicy.Encode(rover, new object[] { true, true, 25, 50, 100, 125 }) == roverVector,
        "Rover settings encode predictably");
    Check(SessionSettingPolicy.Encode(stacking, new object[] { 100, 1, true, true, 50.25f }) == stackingVector,
        "Float decimal point does not depend on player locale");
    var roverValues = SessionSettingPolicy.Decode(rover, roverVector);
    var stackingValues = SessionSettingPolicy.Decode(stacking, stackingVector);
    Check(roverValues != null && (bool)roverValues[1] && (int)roverValues[5] == 125,
        "Rover settings decode to declared types");
    Check(stackingValues != null && (int)stackingValues[0] == 100 && (float)stackingValues[4] == 50.25f,
        "Stacking numbers decode to declared types");
    Check(SessionSettingPolicy.Encode(rover, roverValues) == roverVector, "Rover settings round-trip exactly");
    Check(SessionSettingPolicy.Encode(stacking, stackingValues) == stackingVector, "Stacking settings round-trip exactly");
}
finally
{
    CultureInfo.CurrentCulture = savedCulture;
}

foreach (string invalid in new[] { null, "", "R1:" + new string('1', 120), stackingVector,
    "R1:1,1,25,50,100", "R1:1,1,25,50,100,125,1", "R1:true,1,25,50,100,125",
    "R1:1,2,25,50,100,125", "R1:1,1,0,50,100,125", "R1:1,1,25,50,100,201",
    "R1:1,1,+25,50,100,125", "R1:1,1,25,050,100,125", "R1:1,1,25,50,100,125\n",
    "R1:1,1,25,50,100,Controls.Upshift" })
    Check(SessionSettingPolicy.Decode(rover, invalid) == null, "Malformed or out-of-range Rover setting rejected");

foreach (string invalid in new[] { "I1:0,1,1,1,50", "I1:10000,1,1,1,50", "I1:100,100001,1,1,50",
    "I1:100,1,1,1,NaN", "I1:100,1,1,1,Infinity", "I1:100,1,1,1,500.01", "I1:100,1,1,1,0.99",
    "I1:100,1,1,1,50,25", "I1:100,1,1,1,50.0", "I1:100,1,1,1,5e1",
    "I1:100,1,1,1, 50", "I1:100,1,1,1,../settings.cfg" })
    Check(SessionSettingPolicy.Decode(stacking, invalid) == null, "Malformed or out-of-range Stacking setting rejected");

Check(SessionSettingPolicy.Decode(stacking, "I1:9999,100000,0,0,500") != null, "Inclusive upper bounds are valid");
Check(SessionSettingPolicy.Decode(stacking, "I1:1,1,0,0,1") != null, "Inclusive lower bounds are valid");
Check(SessionSettingPolicy.Encode(stacking, new object[] { 100, 1, true, true, 50 }) == null, "Integer local value cannot replace float");
Check(SessionSettingPolicy.Encode(rover, new object[] { true, true, 25, 50, 100, 201 }) == null, "Invalid local speed cannot be proposed");

const string storageId = "aedenthorn.StorageCustomization";
const string mineId = "aedenthorn.AutoMine";
const string equipmentId = "deadinternet.planetcrafter.equipmentextend";
const string autoCrafterId = "rodikh.planetcrafter.autocrafterlimits";
const string corridorsId = "Tjatja.theplanetcraftermods.CorridorsExtended";
const string storageVector = "S1:1,0.75,15,35,35,4,30,4,8,12,16,23,33,42";
const string mineVector = "M1:1,1,0.1,0,500";

foreach (var fixture in new[]
{
    (storageId, "0.7.2", storageVector),
    (equipmentId, "2.0.2", "E1:1,4,1,1,1,0,0"),
    (autoCrafterId, "1.1.0", "A1:30,0,60"),
    (autoCrafterId, "1.1.1", "A1:30,0,60"),
    (corridorsId, "1.0.2", "C1:1"),
    (mineId, "0.8.6", mineVector)
})
{
    var schema = SessionSettingPolicy.Find(fixture.Item1, fixture.Item2);
    var values = SessionSettingPolicy.Decode(schema, fixture.Item3);
    Check(values != null && SessionSettingPolicy.Encode(schema, values) == fixture.Item3,
        $"Settings round-trip exactly for {fixture.Item1} {fixture.Item2}");
    Check(SessionSettingPolicy.ValidSuggestion(fixture.Item1, fixture.Item3),
        $"Settings can appear in a compatibility receipt for {fixture.Item1}");
    Check(!SessionSettingPolicy.ValidSuggestion("some.other.mod", fixture.Item3),
        $"Settings cannot attach to an unrelated mod for {fixture.Item1}");
    Check(SessionSettingPolicy.Find(fixture.Item1, "9.9.9") == null,
        $"An unreviewed version cannot receive typed settings for {fixture.Item1}");
}

var storage = SessionSettingPolicy.Find(storageId, "0.7.2");
var storageValues = SessionSettingPolicy.Decode(storage, storageVector);
Check(storageValues.Length == 14 && (float)storageValues[1] == 0.75f && (int)storageValues[11] == 23,
    "Storage settings preserve icon scale and backpack capacity as distinct fields");
Check(Array.TrueForAll(storage.Fields, field => field.Key != "IsDebug"), "Storage debug settings stay local");
var autoMine = SessionSettingPolicy.Find(mineId, "0.8.6");
var mineValues = SessionSettingPolicy.Decode(autoMine, mineVector);
const string mineHash = "42c6929bb0c946acf971c4f8f55621c508a516987ee8867db49e0f645ce669c4";
Check(autoMine.AcceptsBinary(mineHash) && !autoMine.AcceptsBinary(mineHash.Substring(0, 32)) &&
    !autoMine.AcceptsBinary(new string('a', 64)) && !autoMine.AcceptsBinary(null),
    "AutoMine host setting suggestions require the reviewed full binary SHA-256");
Check((bool)mineValues[1] && (float)mineValues[2] == 0.1f && (float)mineValues[4] == 500f,
    "AutoMine settings preserve typed interval and range");
Check(Array.TrueForAll(autoMine.Fields, field => field.Section == "General" || field.Section == "Options"),
    "AutoMine settings exclude controls and private data");

foreach (var bad in new[]
{
    (storageId, storageVector.Replace("0.75", "0.24")),
    (storageId, storageVector.Replace("0.75", "2.01")),
    (storageId, storageVector.Replace(",15,", ",0,")),
    (storageId, storageVector.Replace(",42", ",1001")),
    (storageId, storageVector.Replace(",42", "")),
    (storageId, "S1:" + new string('1', SessionSettingPolicy.MaxVectorLength)),
    (equipmentId, "E1:1,17,1,1,1,0,0"),
    (autoCrafterId, "A1:30,0,501"),
    (corridorsId, "C1:true"),
    (mineId, "M1:1,1,0.09,0,500"),
    (mineId, "M1:1,1,3601,0,500"),
    (mineId, "M1:1,1,0.1,0,10001"),
    (mineId, "M1:1,1,0.1,0,500,hotkey"),
    (mineId, storageVector)
})
    Check(!SessionSettingPolicy.ValidSuggestion(bad.Item1, bad.Item2), $"Invalid settings refused for {bad.Item1}");

Console.WriteLine($"{passed} session settings checks passed.");
