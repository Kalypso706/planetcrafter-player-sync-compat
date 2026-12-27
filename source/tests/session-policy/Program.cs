using System;
using System.IO;
using System.Linq;
using System.Text;
using PlanetCrafterPlayerSync;

int checks = 0;
void Check(bool value, string name)
{
    if (!value)
        throw new InvalidOperationException(name);
    checks++;
}

SessionCompatibilityConfig ReadConfig(string text)
{
    using var stream = new MemoryStream(Encoding.UTF8.GetBytes(text));
    return SessionCompatibilityConfig.Read(stream);
}

void RejectConfig(byte[] bytes, string name)
{
    using var stream = new MemoryStream(bytes);
    bool rejected = false;
    try
    {
        SessionCompatibilityConfig.Read(stream);
    }
    catch (Exception error) when (error is InvalidDataException || error is DecoderFallbackException)
    {
        rejected = true;
    }
    Check(rejected, name);
}

var missing = new SessionCompatibilityConfig();
Check(missing.Enforce && missing.Share && !missing.Strict, "Missing policy enables compatibility and sharing only");
const string autoMineId = "aedenthorn.AutoMine";
const string storageId = "aedenthorn.StorageCustomization";
Check(missing.ResolveRule(autoMineId, "0.8.6", false) == SessionRule.Exact &&
    missing.ResolveRule(storageId, "0.7.2", false) == SessionRule.Exact,
    "Reviewed gameplay defaults to exact configuration and binary checks");
Check(missing.ResolveRule(autoMineId, "0.8.7", false) == SessionRule.Optional &&
    missing.ResolveRule("personal.hud", "0.7.2", false) == SessionRule.Optional,
    "Unreviewed versions and unrelated mods remain optional by default");
var reviewedOverride = ReadConfig("[Multiplayer mod rules]\nRules = aedenthorn.AutoMine:HostOnly;aedenthorn.StorageCustomization:Optional\n");
Check(reviewedOverride.ResolveRule(autoMineId, "0.8.6", false) == SessionRule.HostOnly &&
    reviewedOverride.ResolveRule(storageId, "0.7.2", false) == SessionRule.Optional,
    "Explicit host rules remain in force for reviewed settings");
foreach (string contents in new[] { "", "# only comments\n", "\uFEFF# BepInEx\r\n[Multiplayer]\r\n" })
{
    var defaults = ReadConfig(contents);
    Check(defaults.Enforce && defaults.Share && !defaults.Strict, "Missing policy keys use the new defaults");
}

var off = ReadConfig("\uFEFF# BepInEx\r\n[ Multiplayer ]\r\nsharemanifestwithhost = FaLsE\r\n" +
    " EnforceModCompatibility = false\r\nStrictModParity = true\r\n" +
    "[Multiplayer mod rules]\r\nRules = crafting:Required:1.2.0;ui:Optional\r\n");
Check(!off.Enforce && !off.Share && off.Strict, "Explicit policy settings survive a default change");
Check(off.Rules["crafting"] == SessionRule.Required && off.MinimumVersions["crafting"] == "1.2.0" &&
    off.Rules["ui"] == SessionRule.Optional, "Existing rules survive a default change");
var partial = ReadConfig("[Multiplayer]\nShareManifestWithHost = false\n[Other]\nEnforceModCompatibility = false\n");
Check(partial.Enforce && !partial.Share && !partial.Strict, "A partial config preserves opt-out");
foreach (string invalid in new[]
{
    "[Multiplayer]\nShareManifestWithHost = yes\n",
    "[Multiplayer]\nShareManifestWithHost =\n",
    "[Multiplayer]\nShareManifestWithHost\n",
    "[Multiplayer\nShareManifestWithHost = false\n",
    "[Multiplayer]\nEnforceModCompatibility = maybe\n",
    "[Multiplayer]\nStrictModParity = 0\n",
    "[Multiplayer]\nShareManifestWithHost = false\nsharemanifestwithhost = true\n",
    "[Multiplayer]\nShareManifestWithHost = false\0\n",
    "[Multiplayer mod rules]\nRules = mod:2\n",
    "[Multiplayer mod rules]\nRules = mod:Optional, Required\n",
    "[Multiplayer mod rules]\nRules = mod:Optional;Mod:Exact\n",
    "[Multiplayer mod rules]\nRules = mod:Required:01.2\n"
})
    RejectConfig(Encoding.UTF8.GetBytes(invalid), "Malformed policy fails before applying defaults");
RejectConfig(new byte[] { 0xc0, 0xaf }, "Invalid UTF-8 policy fails before applying defaults");
RejectConfig(new byte[SessionCompatibilityConfig.MaxBytes + 1], "Oversized policy fails before applying defaults");

var native = Encoding.ASCII.GetBytes("2.210.0|3784");
string digestA = new string('a', 64);
string digestB = new string('b', 64);
SessionEntry Entry(string id, string version = "1.0.0", SessionRule role = SessionRule.Optional,
    string hash = null, string settings = null) =>
    new SessionEntry { Id = id, Version = version, Rule = role, Hash = hash, Settings = settings };

SessionManifest Manifest(params SessionEntry[] mods) =>
    new SessionManifest { Ready = true, Enforce = true, AllowExtras = true, Entries = mods };

var bridge = Entry(SessionPolicy.PluginId, SessionPolicy.CurrentVersion, SessionRule.Exact, digestA);
const string roverId = "local.planetcrafter.rovergears";
const string roverHash = "a145ed0673e60d2c190159d8e854ea7b70204a60e217f72169237c8eb9e87fa7";
var host = Manifest(bridge, Entry(roverId, "1.2.0", SessionRule.Exact, roverHash, digestA),
    Entry("crafting", "1.2.0", SessionRule.Required), Entry("hud", hash: digestA), Entry("hud.unverified"));
byte[] Packet(params SessionEntry[] mods) => SessionPolicy.Build(native, Manifest(new[] { bridge }.Concat(mods).ToArray()));
SessionDecision Join(SessionManifest profile, params SessionEntry[] mods) => SessionPolicy.Check(Packet(mods), profile);
bool One(SessionDecision decision, string kind, string id = "") =>
    !decision.Approved && decision.Issues.Length == 1 && decision.Issues[0].Kind == kind && decision.Issues[0].Id == id;

Check(SessionPolicy.ValidNative(native), "Native connection fields");
Check(SessionPolicy.Check(native, new SessionManifest()).Approved, "Unmanaged sessions preserve vanilla admission");
Check(One(SessionPolicy.Check(native, host), "no-handshake"), "Vanilla clients need Player Sync in a managed session");
Check(One(SessionPolicy.Check(Packet(), new SessionManifest { Enforce = true }), "inventory"),
    "Unprepared host inventory denies a guest");
Check(One(SessionPolicy.Check(SessionPolicy.Build(native, new SessionManifest()), host), "inventory"),
    "Guest inventory still preparing");
Check(Encoding.ASCII.GetString(Packet()).StartsWith("2.210.0|3784|" + SessionPolicy.ReasonPrefix, StringComparison.Ordinal),
    "Native prefix is preserved byte for byte");
var unrecognized = Encoding.ASCII.GetBytes("2.210.0|3784|other-addon");
Check(ReferenceEquals(SessionPolicy.Build(unrecognized, host), unrecognized), "Unrecognized client extension preserved");
Check(One(SessionPolicy.Check(unrecognized, host), "no-handshake"), "Unrecognized proof does not grant admission");

foreach (string malformed in new[] { "", "|1", "2.210.0", "2.210.0|bad", "2.210.0|", "2.210.0|2147483648" })
{
    byte[] bytes = Encoding.ASCII.GetBytes(malformed);
    Check(!SessionPolicy.ValidNative(bytes), "Malformed native fields rejected");
    Check(ReferenceEquals(SessionPolicy.Build(bytes, host), bytes), "Unrelated native payload preserved");
    Check(One(SessionPolicy.Check(bytes, host), "invalid"), "Invalid native payload rejected");
}

var nativePlus = Encoding.ASCII.GetBytes("2.210.0|3784|" + SessionPolicy.ReasonPrefix);
Check(One(SessionPolicy.Check(nativePlus, host), "missing", SessionPolicy.PluginId), "Empty proof omits Player Sync");
var olderBridge = SessionPolicy.Build(native, Manifest(Entry(SessionPolicy.PluginId, "0.7.4")));
Check(One(SessionPolicy.Check(olderBridge, host), "version", SessionPolicy.PluginId), "Stale protocol version");
var futureBridge = SessionPolicy.Build(native, Manifest(Entry(SessionPolicy.PluginId, "0.10.0")));
Check(One(SessionPolicy.Check(futureBridge, host), "version", SessionPolicy.PluginId), "Future version has no implicit compatibility");
var relaxedBridge = Manifest(Entry(SessionPolicy.PluginId, SessionPolicy.CurrentVersion));
Check(One(SessionPolicy.Check(olderBridge, relaxedBridge), "version", SessionPolicy.PluginId), "Host settings cannot relax the bridge version");
var oldHost = Manifest(Entry(SessionPolicy.PluginId, "0.7.4"));
Check(One(SessionPolicy.Check(Packet(), oldHost), "inventory"), "Managed host inventory must use the current bridge release");
Check(SessionPolicy.Check(olderBridge, new SessionManifest()).Approved, "Unmanaged sessions preserve native game admission");
var oldWire = Encoding.ASCII.GetBytes(Encoding.ASCII.GetString(Packet()).Replace(SessionPolicy.ReasonPrefix, "PCS1:"));
Check(One(SessionPolicy.Check(oldWire, host), "no-handshake"), "A stale wire tag cannot prove admission");
foreach (string malformed in new[]
{
    "dup,1.0.0,,;Dup,1.0.0,,", "a,1.0.0,,;", "a,01.0.0,,", "a,1.0.0,deadbeef,",
    "a,1.0.0,,extra,digest", "a,1.0.0,,|", "with space,1.0.0,,", "a,1.0.0,,\n"
})
{
    var proof = Encoding.ASCII.GetBytes("2.210.0|3784|" + SessionPolicy.ReasonPrefix + malformed);
    Check(One(SessionPolicy.Check(proof, host), "invalid"), "Malformed trailer denied");
}
Check(One(SessionPolicy.Check(new byte[SessionPolicy.MaxPayloadBytes + 1], host), "invalid"),
    "Oversized trailer denied");
var tooMany = Enumerable.Range(0, SessionPolicy.MaxEntries + 1).Select(i => Entry("test." + i)).ToArray();
Check(One(SessionPolicy.Check(SessionPolicy.Build(native, Manifest(tooMany)), host), "inventory"),
    "Inventory too large never produces a partial proof");
var tooLong = Enumerable.Range(0, SessionPolicy.MaxEntries)
    .Select(i => Entry("test." + i, hash: digestA, settings: digestB)).ToArray();
Check(One(SessionPolicy.Check(SessionPolicy.Build(native, Manifest(tooLong)), host), "inventory"),
    "Exhausted byte budget never produces a partial proof");
var full = Manifest(new[] { bridge }.Concat(Enumerable.Range(0, 37).Select(i =>
    Entry("com.publisher.planetcrafter.addon." + i, "1.0.0", SessionRule.Exact, digestA,
        i % 4 == 0 ? digestB : null))).ToArray());
var fullProof = SessionPolicy.Build(native, full);
Check(fullProof.Length < SessionPolicy.MaxPayloadBytes && SessionPolicy.Check(fullProof, full).Approved,
    "Thirty-eight installed mods fit with full hashes and gameplay settings");

var rover = Entry(roverId, "1.2.0", hash: roverHash, settings: digestA);
var crafting = Entry("crafting", "1.3.0", hash: digestB);
var requiredMatch = Join(host, rover, crafting);
Check(requiredMatch.Approved && requiredMatch.Extras.Length == 0,
    "Required permits newer versions and different binaries without flagging");
var extra = Join(host, rover, crafting, Entry("personal.hud", "1.3.0", hash: digestB));
Check(extra.Approved && extra.Issues.Length == 0 && extra.Extras.Length == 1
    && extra.Extras[0].Kind == "unlisted" && extra.Extras[0].Id == "personal.hud"
    && extra.Extras[0].Expected == digestB && extra.Extras[0].Actual == "1.3.0",
    "Managed permits and flags a guest-only build for host review");
Check(!SessionPolicy.FormatReason(extra).Contains("personal.hud"), "Host extras stay out of wire diagnostics");
Check(Join(host, rover, crafting, Entry("hud", hash: digestA)).Extras.Length == 0,
    "Matching optional binary is approved without review");
var unknownBuild = Join(host, rover, crafting, Entry("hud", hash: digestB));
Check(unknownBuild.Approved && unknownBuild.Extras.Length == 1 && unknownBuild.Extras[0].Expected == digestB,
    "Optional mod with different binary is flagged");
var unverified = Join(host, rover, crafting, Entry("hud.unverified"));
Check(unverified.Approved && unverified.Extras.Length == 1 && unverified.Extras[0].Expected == "",
    "Unverifiable optional binary is flagged");
host.AllowExtras = false;
var rejectedExtra = Join(host, rover, crafting, Entry("personal.hud"));
Check(One(rejectedExtra, "extra", "personal.hud") && rejectedExtra.Extras.Length == 0, "Strict extras rule");
Check(Join(host, rover, crafting).Approved, "Known optional mod may be absent");
Check(One(Join(host, rover), "missing", "crafting"), "Required mod is absent");
Check(One(Join(host, rover, Entry("crafting", "1.1.0")), "version", "crafting"), "Minimum version rule");
Check(Join(host, rover, Entry("crafting", "1.2.0")).Approved, "Minimum version includes equality");
Check(One(Join(host, crafting), "missing", roverId), "Exact mod is absent");
Check(One(Join(host, crafting, Entry(roverId, "1.2.1", hash: roverHash, settings: digestA)),
    "version", roverId), "Exact version mismatch");
Check(One(Join(host, crafting, Entry(roverId, "1.2.0", hash: digestB, settings: digestA)),
    "hash", roverId), "Exact binary mismatch");
var wrongSettings = Entry(roverId, "1.2.0", hash: roverHash, settings: digestB);
var decision = Join(host, crafting, wrongSettings);
Check(One(decision, "settings", roverId), "Exact settings mismatch");
Check(decision.Issues[0].Expected == digestA, "Settings digest supplied without suggestion");
host.Entries[1].Suggestion = "R1:1,1,25,50,100,125";
decision = Join(host, crafting, wrongSettings);
var roundTrip = SessionPolicy.ParseReason(SessionPolicy.FormatReason(decision));
Check(roundTrip != null && roundTrip.Issues[0].Expected == host.Entries[1].Suggestion
    && roundTrip.Issues[0].Actual == digestB, "Structured suggestion survives transport");
Check(!Encoding.ASCII.GetString(SessionPolicy.Build(native, host)).Contains(host.Entries[1].Suggestion),
    "Guest proof contains only settings digest");
host.Entries[1].Suggestion = "https://files.example/private";
Check(Join(host, crafting, wrongSettings).Issues[0].Expected == digestA, "Invalid suggestion uses digest");
host.Entries[1].Settings = null;
Check(Join(host, crafting, Entry(roverId, "1.2.0", hash: roverHash, settings: "")).Approved,
    "Exact treats null and empty settings as no settings check");
host.Entries[1].Hash = null;
Check(One(Join(host, crafting, rover), "inventory"), "Host missing exact digest fails closed");

var hostOnly = Entry("routing", "", SessionRule.HostOnly);
var prohibited = Entry("obsolete", "", SessionRule.Prohibited);
var needsRemote = Entry("remote", "", SessionRule.Required);
needsRemote.MinimumVersion = "2.1.0";
var roleHost = Manifest(bridge, hostOnly, prohibited, needsRemote);
Check(Join(roleHost, Entry("remote", "2.1.0")).Approved, "Rules may name absent host mods");
Check(One(Join(roleHost, Entry("remote", "2.1.0"), Entry("routing")), "host-only", "routing"),
    "Host-only denied on guest");
Check(One(Join(roleHost, Entry("remote", "2.1.0"), Entry("obsolete")), "prohibited", "obsolete"),
    "Prohibited mod denied on guest");
Check(One(Join(roleHost, Entry("remote", "2.1.0"), Entry("Obsolete")), "prohibited", "obsolete"),
    "Prohibited rule uses the same case-insensitive plugin IDs as the inventory");
Check(One(Join(roleHost), "missing", "remote"), "Required guest-only rule");
Check(One(Join(Manifest(bridge, hostOnly, hostOnly)), "inventory"), "Duplicated host ID is invalid");

const string mineHash = "42c6929bb0c946acf971c4f8f55621c508a516987ee8867db49e0f645ce669c4";
const string storageHash = "ec28db9cad183cfd4525b5e853e15a750557981f9a35925cad2c4f5714b06c58";
var hostAutoMine = Entry(autoMineId, "0.8.6", missing.ResolveRule(autoMineId, "0.8.6", false), mineHash, digestA);
hostAutoMine.Suggestion = "M1:1,1,1,0,500";
var hostStorage = Entry(storageId, "0.7.2", missing.ResolveRule(storageId, "0.7.2", false), storageHash, digestA);
hostStorage.Suggestion = "S1:1,0.75,15,35,35,4,30,4,8,12,16,23,33,42";
var checkedHost = Manifest(bridge, hostAutoMine, hostStorage);
Check(One(SessionPolicy.Check(native, checkedHost), "no-handshake"), "Manual code alone does not attest gameplay settings");
Check(One(Join(checkedHost, hostAutoMine), "missing", storageId), "Reviewed configuration requires the matching installed mod");
Check(Join(checkedHost, hostAutoMine, hostStorage).Approved, "Matching effective settings admit a guest");
var mismatch = Join(checkedHost, Entry(autoMineId, "0.8.6", hash: mineHash, settings: digestB),
    Entry(storageId, "0.7.2", hash: storageHash, settings: digestB));
var reviewed = SessionPolicy.ParseReason(SessionPolicy.FormatReason(mismatch));
Check(!mismatch.Approved && reviewed != null && reviewed.Issues.Length == 2 &&
    reviewed.Issues[0].Expected == hostAutoMine.Suggestion &&
    reviewed.Issues[1].Expected == hostStorage.Suggestion,
    "Code join with equal DLLs and different configuration supplies typed host review");
hostStorage.Suggestion = "S1:1,0.75,15,35,35,4,30,4,8,12,16,23,33,1001";
var badSuggestion = Join(checkedHost, hostAutoMine, Entry(storageId, "0.7.2", hash: storageHash, settings: digestB));
Check(One(badSuggestion, "settings", storageId) && badSuggestion.Issues[0].Expected == digestA,
    "Unsafe host setting advice is reduced to a fingerprint");
var privateMine = Entry(autoMineId, "0.8.6", SessionRule.Exact, digestB);
privateMine.Suggestion = hostAutoMine.Suggestion;
var privateHost = Manifest(bridge, privateMine);
Check(Join(privateHost, privateMine).Approved, "Identical private builds still pass binary checks");
privateMine.Settings = digestA;
var privateMismatch = Join(privateHost, Entry(autoMineId, "0.8.6", hash: digestB, settings: digestB));
Check(One(privateMismatch, "settings", autoMineId) && privateMismatch.Issues[0].Expected == digestA,
    "Equal but unreviewed binaries cannot send typed gameplay settings");

const string stackingId = SessionSettingPolicy.InventoryStackingId;
const string craftFromContainersId = SessionSettingPolicy.CraftFromContainersId;
const string stacking207Hash = "72d47d883099f72d7c13a6b4359aa9305f4e546c81bd6b626353ba6e770de184";
const string stacking208Hash = "4bff561c858eb60719e103de3a5f1da32affcf713b8e228bb3d632e8c60b489f";
const string craftFromContainersHash = "9ef8109f5f8062350e63b837c4fd7c410524ade9cd2428caa3613ea1f2cb8629";
var stacking207 = SessionSettingPolicy.Find(stackingId, "2.0.7");
var stacking208 = SessionSettingPolicy.Find(stackingId, "2.0.8");
Check(stacking207.AcceptsBinary(stacking207Hash) && !stacking207.AcceptsBinary(stacking208Hash) &&
    stacking208.AcceptsBinary(stacking208Hash) && !stacking208.AcceptsBinary(stacking207Hash),
    "Inventory Stacking schemas are bound to their reviewed build hashes");
Check(SessionSettingPolicy.ValidSuggestion(stackingId, "I1:200,100000,1,1,500") &&
    SessionSettingPolicy.ValidSuggestion(stackingId, "I2:200,999,1,1,500") &&
    !SessionSettingPolicy.ValidSuggestion(stackingId, "I2:200,1000,1,1,500"),
    "Settings refusal understands both Inventory Stacking vector versions and their drone limits");
Check(SessionSettingPolicy.ValidSuggestion(craftFromContainersId, "F1:0") &&
    !SessionSettingPolicy.ValidSuggestion(craftFromContainersId, "C1:0") &&
    !SessionSettingPolicy.ValidSuggestion(craftFromContainersId, "F1:0,500"),
    "Craft From Containers publishes only its explicitly reviewed enable state");

var hostStacking = Entry(stackingId, "2.0.8", missing.ResolveRule(stackingId, "2.0.8", false), stacking208Hash, digestA);
hostStacking.Suggestion = "I2:200,1,1,1,500";
var hostStandalone = Entry(craftFromContainersId, "0.7.2",
    missing.ResolveRule(craftFromContainersId, "0.7.2", false), craftFromContainersHash, digestB);
hostStandalone.Suggestion = "F1:0";
var craftHost = Manifest(bridge, hostStacking, hostStandalone);
Check(Join(craftHost, hostStacking, hostStandalone).Approved, "Matching runtime crafting providers and settings admit a guest");
Check(One(Join(craftHost, hostStandalone), "missing", stackingId), "Missing runtime Inventory Stacking blocks admission");
Check(One(Join(craftHost, hostStacking), "missing", craftFromContainersId),
    "Disabled Craft From Containers still requires the matching deployed provider");
var guestStackingDefaults = Entry(stackingId, "2.0.8", hash: stacking208Hash, settings: digestB);
var guestStandaloneEnabled = Entry(craftFromContainersId, "0.7.2", hash: craftFromContainersHash, settings: digestA);
var craftMismatch = SessionPolicy.ParseReason(SessionPolicy.FormatReason(
    Join(craftHost, guestStackingDefaults, guestStandaloneEnabled)));
Check(craftMismatch?.Issues.Length == 2 && craftMismatch.Issues[0].Expected == hostStacking.Suggestion &&
    craftMismatch.Issues[1].Expected == hostStandalone.Suggestion, "Both crafting mismatches reach the guest");
guestStackingDefaults.Settings = null;
Check(One(Join(craftHost, guestStackingDefaults, hostStandalone), "settings", stackingId),
    "Missing guest settings proof blocks admission even with the correct Inventory Stacking binary");
hostStacking.Settings = null;
Check(One(Join(craftHost, guestStackingDefaults, hostStandalone), "inventory"),
    "The host cannot advertise readiness with no reviewed crafting settings");

var manyIssues = new SessionDecision
{
    Issues = Enumerable.Range(0, 36).Select(i => new SessionIssue
    {
        Id = "long.known.modification." + i, Kind = "hash", Expected = digestA, Actual = digestB
    }).ToArray()
};
string reason = SessionPolicy.FormatReason(manyIssues);
var parsed = SessionPolicy.ParseReason(reason);
Check(reason.Length <= SessionPolicy.MaxReasonBytes && parsed != null && parsed.Truncated
    && parsed.Issues.Length > 0 && parsed.Issues.Length < manyIssues.Issues.Length,
    "Truncation retains complete diagnostics and marks omissions");
foreach (string invalid in new[]
{
    "generic network issue", "PCS1:0;invalid,,,", "PCS2:", "PCS2:2;invalid,,,",
    "PCS2:0;settings,id,https://unsafe/,", "PCS2:0;unknown,,,", "PCS2:0;missing,id,garbage,",
    "PCS2:0;extra,id,,\n"
})
    Check(SessionPolicy.ParseReason(invalid) == null, "Invalid remote reason left to vanilla UI");

Console.WriteLine($"{checks} multiplayer policy checks passed");
