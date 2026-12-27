"""Render the offline Planet Crafter mod interaction report."""

import json


def render(data):
    shared = data.get("shared_inventory", False)
    payload = {"shared_inventory": shared, "policies": data.get("policies", [])}
    for role in ("host",) if shared else ("host", "guest"):
        scan = data[role]
        # Keep the browser payload bounded. Only calls originating at a
        # selectable method can affect the simulated original-body branch.
        targets = {group["target"] for group in scan["groups"]}
        outgoing = {}
        for edge in scan["gameCalls"]:
            if edge["source"] in targets:
                outgoing.setdefault(edge["source"], set()).add(edge["target"])
        payload[role] = {key: scan[key] for key in ("mods", "groups", "audit")}
        payload[role]["modPatches"] = scan.get("modPatches", [])
        payload[role]["outgoing"] = {
            method: {"total": len(calls), "calls": sorted(calls)[:20]}
            for method, calls in outgoing.items()
        }
    embedded = json.dumps(payload, ensure_ascii=True, separators=(",", ":")).replace("<", "\\u003c")
    return PAGE.replace("/* REPORT DATA */", embedded, 1)


PAGE = r"""<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; form-action 'none'; base-uri 'none'">
<title>Mod Interactions · Player Sync</title>
<style>
:root{color-scheme:dark;--base:#0b151d;--panel:#10232c;--panel-raised:#18323c;--border:#2d4855;--text:#e8f1f3;--muted:#acc3cc;--teal:#73efd1;--blue:#a3d1fb;--amber:#ffce87;--red:#ffc0b8}
*{box-sizing:border-box}
body{margin:0;background:var(--base);color:var(--text);font:15px/1.45 system-ui,sans-serif;overflow-wrap:anywhere}
main{max-width:1420px;margin:auto;padding:clamp(16px,4vw,56px)}
h1,h2,h3,p{margin:0}
h1{font-size:clamp(2rem,4.5vw,3.3rem);line-height:1.03;letter-spacing:-.045em}
h2{font-size:1.15rem}h3{font-size:.97rem}
small{font-size:.8rem;color:var(--muted)}
p{color:var(--muted);max-width:79ch}
.head{border-bottom:1px solid var(--border);padding:0 0 22px;margin-bottom:20px}
.brand{color:var(--teal);font:700 .8rem system-ui;letter-spacing:.09em;margin-bottom:12px}
.head p{margin-top:12px}.subtle{color:var(--muted)}
button,select,input{font:inherit}
button,select{color:var(--text);background:var(--panel-raised);border:1px solid #3c5763;border-radius:7px;padding:8px 11px}
button{cursor:pointer}
button:hover,select:hover{border-color:var(--teal)}
button[aria-current="true"]{border-color:var(--teal);background:#1b473f}
button:disabled{cursor:default;opacity:.55}
[hidden]{display:none!important}
input[type=checkbox]{height:17px;width:17px;accent-color:var(--teal);margin:2px 4px 0 0;flex:none}
:focus-visible{outline:2px solid var(--teal);outline-offset:3px}
.metrics{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:10px;margin-bottom:19px}
.metric{background:var(--panel);border:1px solid var(--border);border-radius:8px;padding:10px 14px}
.metric b{display:block;font:650 1.4rem system-ui;color:var(--teal)}
.metric span{color:var(--muted);font-size:.83rem}
.controls{display:flex;gap:10px;align-items:flex-end;flex-wrap:wrap;margin:0 0 16px}
.controls label{display:grid;gap:5px;min-width:0}
.controls .search{flex:1 1 240px}
input[type=search]{width:100%;border:1px solid #3c5763;color:var(--text);background:var(--panel);border-radius:7px;padding:8px 11px}
input::placeholder{color:#93afb9}
.workspace{display:grid;grid-template-columns:minmax(230px,305px) minmax(0,1fr);gap:16px;align-items:start}
.panel{min-width:0;background:var(--panel);border:1px solid var(--border);border-radius:10px;padding:14px}
.panel>h2{margin:0 0 8px}
.targets{display:grid;gap:6px;max-height:520px;overflow:auto;padding:3px}
.target{text-align:left;min-width:0;overflow-wrap:anywhere;line-height:1.25}
.target small{display:block;margin-top:4px}
.show-more{margin-top:10px}
.explorer>code{display:block;font-size:.85rem;color:var(--teal);margin-bottom:13px}
code,.signature{overflow-wrap:anywhere;font-family:ui-monospace,monospace}
.role-grid,.inventory-grid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:10px;align-items:start}
.role{min-width:0;border:1px solid var(--border);border-radius:8px;background:#0c1a21;padding:10px}
.role-title{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px;border-bottom:1px solid var(--border);padding-bottom:7px;margin-bottom:8px}
.role-title h3{color:var(--teal)}
.guest .role-title h3{color:var(--blue)}
.flow{display:grid;gap:3px}
.flow-block{background:#16313b;min-width:0;border-left:2px solid #5eb6ad;border-radius:5px;padding:7px 10px}
.flow-block.game{border-color:var(--blue)}
.flow-block.blocked{border-color:var(--amber)}
.flow-block strong,.flow-block small{display:block}
.flow-block .signature{font-size:.8rem}
.arrow{color:var(--muted);padding-left:8px;font-size:.8rem}
.chips{display:flex;flex-wrap:wrap;gap:5px;margin-top:5px}
.chip{border:1px solid #537580;background:#101f27;border-radius:5px;font-size:.73rem;padding:2px 5px;overflow-wrap:anywhere;max-width:100%}
.chip.warn{color:var(--amber)}
.branch{display:grid;gap:6px;min-width:0;margin-top:10px}
.branch label{font-size:.82rem;color:var(--blue)}
.branch select{display:block;width:100%;margin-top:5px}
.branch p{font-size:.82rem}
details{border:1px solid var(--border);border-radius:8px;background:var(--panel);margin-top:12px;min-width:0}
summary{font-weight:650;cursor:pointer;padding:10px 12px}
summary:hover{color:var(--teal)}
.detail-body{padding:0 12px 10px}
.detail-body p{margin-bottom:7px}
.entries{margin:0;padding-left:19px;overflow-wrap:anywhere}
.entries li{margin:8px 0;color:var(--muted);font-size:.86rem}
.entries li span{color:var(--text)}
.entries li code{display:block;font-size:.78rem}
.deps{color:var(--amber);margin-top:8px;font-size:.84rem}
.inv{margin-top:14px}
.inv-tools{display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap;margin:0 0 7px}
.inv-tools div{display:flex;gap:6px}
.mod-list{max-height:235px;overflow:auto;padding:2px 4px}
.mod{display:flex;align-items:flex-start;gap:6px;padding:7px 2px;border-top:1px solid var(--border);cursor:pointer;overflow-wrap:anywhere}
.mod small{display:block}
.diff,.policies,.audit,.mod-patches{margin-top:16px}
.mod-patch{border-top:1px solid var(--border);padding:7px 0}
.mod-patch code{display:block;font-size:.77rem;color:var(--muted)}
.mod-patch[data-state=inactive]{color:var(--amber)}
.policy{padding:9px 0;border-top:1px solid var(--border);margin-top:7px}
.result{color:var(--teal)}.notice{color:var(--amber)}
footer{margin-top:19px}
@media(max-width:850px){.workspace{grid-template-columns:minmax(0,1fr)}.targets{max-height:234px}}
@media(max-width:580px){.metrics{grid-template-columns:repeat(2,minmax(0,1fr))}.role-grid,.inventory-grid{grid-template-columns:minmax(0,1fr)}.panel{padding:10px}}
</style>
</head>
<body>
<main>
<header class="head">
<div class="brand">PLAYER SYNC / MOD LAB</div>
<h1>Mod interactions</h1>
<p>Trace Harmony patches and calls into Planet Crafter. Change the host and guest mod selections to compare what could happen at the same game method.</p>
<p id="scope"></p>
</header>
<div id="metrics" class="metrics" aria-label="Simulation totals" aria-live="polite"></div>
<div class="controls">
<label class="search">Find a mod or game method<input type="search" id="search" placeholder="Try Craft, Drone, or Inventory" autocomplete="off"></label>
<label>Target filter<select id="filter"><option value="all">All mapped targets</option><option value="shared">Shared patches</option><option value="skip">Possible original skip</option></select></label>
<label>Focus<select id="preset"><option value="">All methods</option><option value="craft">Crafting</option><option value="inventory">Inventory</option><option value="drone">Drones and logistics</option><option value="map">Map</option><option value="rocket">Rockets</option><option value="build">Building</option></select></label>
<label>Scenario<select id="scenario"><option value="installed">Installed selections</option><option value="guest-vanilla">Vanilla guest</option><option value="all-vanilla">Vanilla both</option><option value="guest-no-sync">Guest without Player Sync</option><option value="custom" disabled>Custom selections</option></select></label>
<button id="reset" type="button">Reset simulation</button>
</div>
<div class="workspace">
<nav class="panel" aria-label="Game methods">
<h2>Game methods</h2>
<small id="target-count"></small>
<div id="targets" class="targets"></div>
<button id="more" class="show-more" type="button" hidden>Show more methods</button>
</nav>
<section class="panel explorer" aria-label="Game method interactions" id="explorer"></section>
</div>
<section class="panel inv" aria-label="Host and guest mod selections">
<h2>Simulated mod selections</h2>
<p>Change either selection to test shared targets, missing dependencies and build differences. Selection changes apply only to this page.</p>
<div class="inventory-grid" id="inventory"></div>
</section>
<section class="panel diff" aria-label="Host and guest differences">
<h2>Host and guest differences</h2>
<div id="differences"></div>
</section>
<details class="mod-patches" id="mod-patches" hidden>
<summary id="mod-patch-heading">Direct mod patches</summary>
<div class="detail-body">
<p>These Harmony declarations target another mod's method. A declaration can participate in this simulation when both mods are selected.</p>
<div class="role-grid" id="mod-patch-results"></div>
</div>
</details>
<section class="panel policies" id="policies" hidden aria-label="Player Sync rule checks">
<h2>Player Sync rule checks</h2>
<p>Outcomes below use fixed example inputs. They illustrate guard decisions for the selected mod set.</p>
<div id="policy-results"></div>
</section>
<details class="audit" id="audit"><summary id="audit-title">Audit</summary><div class="detail-body" id="audit-content"></div></details>
<footer><small>Changes in this simulation model static evidence from the scanned assemblies. The scan cannot predict Harmony ordering, runtime registration, Unity state, or network replication.</small></footer>
</main>
<script id="report" type="application/json">/* REPORT DATA */</script>
<script>
"use strict";
const report = JSON.parse(document.getElementById("report").textContent);
if (report.shared_inventory) report.guest = report.host;
const roles = ["host", "guest"];
const roleNames = { host:"Host", guest:"Guest" };
const id = name => document.getElementById(name);
const states = {};
const allTargets = new Map();
const search = id("search");
const filter = id("filter");
const preset = id("preset");
const scenario = id("scenario");
let selectedTarget = "";
let branchChoices = { host:"run", guest:"run" };
let visibleLimit = 100;

function element(tag, text, className) {
    const node = document.createElement(tag);
    if (text !== undefined) node.textContent = text;
    if (className) node.className = className;
    return node;
}
function shortMethod(method) {
    return method.replace(/^[^ ]* /, "").split("(")[0].replace("::", ".");
}
function distinct(values) {
    return [...new Set(values)];
}
function countWord(count, singular, plural = singular + "s") {
    return count.toLocaleString() + " " + (count === 1 ? singular : plural);
}
for (const role of roles) {
    const scan = report[role];
    const mods = new Map(scan.mods.map(mod => [mod.id, mod]));
    const groups = new Map(scan.groups.map(group => [group.target, group]));
    states[role] = { scan, mods, groups, active:new Set(), labels:[] };
    for (const group of groups.values()) {
        if (!allTargets.has(group.target)) allTargets.set(group.target, new Set());
        const searchable = allTargets.get(group.target);
        for (const edge of [...group.patches, ...group.calls]) {
            const mod = mods.get(edge.mod);
            searchable.add(mod ? mod.name + " " + mod.id + " " + (mod.guid || "") : edge.mod);
        }
        for (const path of group.paths) for (const step of path) searchable.add(step);
    }
}
const targetRows = [...allTargets].map(([target, related]) => ({
    target, short:shortMethod(target), terms:(target + " " + shortMethod(target) + " " + [...related].join(" ")).toLowerCase(),
}));
function formatModName(state, name) {
    return state.mods.get(name)?.name || name;
}
function groupFor(target, role) {
    return states[role].groups.get(target) || {patches:[],calls:[],paths:[]};
}
function activePatches(target, role) {
    const state = states[role];
    return groupFor(target, role).patches.filter(edge => state.active.has(edge.mod));
}
function shared(target, role) {
    return distinct(activePatches(target, role).filter(edge => edge.kind !== "reverse").map(edge => edge.mod)).length > 1;
}
function potentialSkip(target, role) {
    return activePatches(target, role).some(edge => edge.canSkip && edge.kind.toLowerCase() === "prefix");
}
function buildDifferences() {
    const host = states.host;
    const guest = states.guest;
    const results = [];
    for (const key of distinct([...host.active, ...guest.active])) {
        const a = host.active.has(key) ? host.mods.get(key) : undefined;
        const b = guest.active.has(key) ? guest.mods.get(key) : undefined;
        if (!a || !b) {
            results.push({ name:(a || b).name, message:a ? "Host only" : "Guest only" });
        } else if (a.sha256 && b.sha256 && a.sha256 !== b.sha256) {
            results.push({ name:a.name, message:"Different DLL checksums · Host " + a.version + " · Guest " + b.version });
        } else if (a.version && b.version && a.version !== b.version) {
            results.push({ name:a.name, message:"Different reported versions" });
        }
    }
    return results.sort((a, b) => a.name.localeCompare(b.name));
}
function dependencies(role) {
    const state = states[role];
    const installed = new Map();
    for (const mod of state.mods.values()) {
        const guid = mod.guid?.toLowerCase();
        if (!guid) continue;
        if (!installed.has(guid)) installed.set(guid, []);
        installed.get(guid).push(mod.id);
    }
    const missing = [];
    for (const key of state.active) {
        const mod = state.mods.get(key);
        for (const requirement of mod.dependencies || []) {
            const candidates = installed.get(requirement.id.toLowerCase()) || [];
            if (requirement.optional || candidates.some(candidate => state.active.has(candidate))) continue;
            missing.push({mod:mod.name, guid:requirement.id, reason:candidates.length ? "disabled in selection" : "provider outside scanned inventory"});
        }
    }
    return missing;
}
function entryList(rows, empty) {
    if (!rows.length) return element("p", empty);
    const list = element("ul", undefined, "entries");
    list.append(...rows);
    return list;
}
function evidenceDetails(title, rows, empty) {
    const details = element("details");
    details.append(element("summary", title), element("div", undefined, "detail-body"));
    details.lastChild.append(entryList(rows, empty));
    return details;
}
function metrics(diff) {
    const sharedCount = targetRows.filter(row => roles.some(role => shared(row.target, role))).length;
    const auditCount = states.host.scan.audit.length + (report.shared_inventory ? 0 : states.guest.scan.audit.length);
    const cards = [
        [states.host.active.size + " / " + states.guest.active.size, "Selected host / guest DLLs"],
        [sharedCount.toLocaleString(), "Shared patch targets"],
        [diff.length.toLocaleString(), "Selection or build differences"],
        [auditCount.toLocaleString(), "Unresolved observations"],
    ];
    id("metrics").replaceChildren(...cards.map(([value, label]) => {
        const box = element("div", undefined, "metric");
        box.append(element("b", value), element("span", label));
        return box;
    }));
}
function matchedTargets() {
    const words = search.value.toLowerCase().trim().split(/\s+/).filter(Boolean);
    const rows = [];
    for (const row of targetRows) {
        if (!words.every(word => row.terms.includes(word))) continue;
        if (preset.value === "drone" && !/drone|logistic|setmapmarkervisibility/.test(row.short.toLowerCase())) continue;
        if (preset.value && preset.value !== "drone" && !row.terms.includes(preset.value)) continue;
        const overlap = roles.filter(role => shared(row.target, role));
        const skip = roles.filter(role => potentialSkip(row.target, role));
        if (filter.value === "shared" && !overlap.length) continue;
        if (filter.value === "skip" && !skip.length) continue;
        rows.push({ ...row, overlap, skip });
    }
    return rows.sort((a, b) => b.overlap.length - a.overlap.length || b.skip.length - a.skip.length ||
        a.short.localeCompare(b.short) || a.target.localeCompare(b.target));
}
function renderTargets(focus = false) {
    const rows = matchedTargets();
    if (!rows.some(row => row.target === selectedTarget)) {
        selectedTarget = rows[0]?.target || "";
        branchChoices = {host:"run",guest:"run"};
    }
    const display = rows.slice(0, visibleLimit);
    if (selectedTarget && !display.some(row => row.target === selectedTarget)) {
        display.push(rows.find(row => row.target === selectedTarget));
    }
    const selectedIndex = display.findIndex(row => row.target === selectedTarget);
    const buttons = display.map(row => {
        const button = element("button", row.short, "target");
        button.type = "button";
        button.dataset.target = row.target;
        button.setAttribute("aria-current", String(row.target === selectedTarget));
        button.title = row.target;
        if (row.overlap.length) button.append(element("small", "Shared patch · " + row.overlap.map(role => roleNames[role]).join(" and ")));
        else if (row.skip.length) button.append(element("small", "Possible original skip"));
        else button.append(element("small", countWord(roles.reduce((sum, role) => sum + activePatches(row.target, role).length, 0), "selected patch row")));
        button.addEventListener("click", () => {
            selectedTarget = row.target;
            branchChoices = {host:"run",guest:"run"};
            renderTargets(true);
            renderTarget();
        });
        return button;
    });
    id("targets").replaceChildren(...buttons);
    if (focus && selectedIndex >= 0) buttons[selectedIndex].focus();
    id("target-count").textContent = rows.length ? display.length + " of " + countWord(rows.length, "method") : "No matching game methods";
    id("more").hidden = display.length >= rows.length;
}
function patchRow(state, patch) {
    const row = element("li");
    let name = formatModName(state, patch.mod) + " · " + patch.kind;
    if (patch.canSkip) name += " · can return false";
    if (patch.priority != null) name += " · priority " + patch.priority;
    row.append(element("span", name), element("code", patch.handler));
    const constraints = [];
    if (patch.before?.length) constraints.push("Before " + patch.before.join(", "));
    if (patch.after?.length) constraints.push("After " + patch.after.join(", "));
    if (constraints.length) row.append(element("small", constraints.join(" · ")));
    return row;
}
function callRow(state, call) {
    const row = element("li");
    row.append(element("span", formatModName(state, call.mod)), element("code", call.source));
    if (call.target !== selectedTarget) row.append(element("code", "Calls " + call.target));
    return row;
}
function pathRow(path) {
    const row = element("li");
    path.forEach((method, i) => row.append(element("code", (i ? "↳ " : "") + method)));
    return row;
}
function flowBlock(title, body, kind, mods) {
    const block = element("div", undefined, "flow-block" + (kind ? " " + kind : ""));
    block.append(element("strong", title), element("small", body));
    if (mods?.length) {
        const chips = element("div", undefined, "chips");
        for (const name of mods) chips.append(element("span", name, "chip"));
        block.append(chips);
    }
    return block;
}
function renderRole(role) {
    const state = states[role];
    const group = groupFor(selectedTarget, role);
    const patches = activePatches(selectedTarget, role);
    const calls = group.calls.filter(edge => state.active.has(edge.mod));
    const skippable = potentialSkip(selectedTarget, role);
    if (!skippable) branchChoices[role] = "run";
    const skip = branchChoices[role] === "skip";
    const callerNames = distinct(calls.map(edge => formatModName(state, edge.mod)));
    const hookNames = kind => distinct(patches.filter(edge => edge.kind === kind).map(edge => formatModName(state, edge.mod)));
    const prefixNames = hookNames("prefix");
    const transpilerNames = hookNames("transpiler").map(name => "Transpiler · " + name);
    const resultHooks = [...hookNames("postfix").map(name => "Postfix · " + name),
        ...hookNames("finalizer").map(name => "Finalizer · " + name)];
    const panel = element("article", undefined, "role " + role);
    const heading = element("div", undefined, "role-title");
    heading.append(element("h3", roleNames[role]), element("small", countWord(patches.length, "patch", "patches") + " · " + countWord(calls.length, "call")));
    panel.append(heading);
    const lane = element("div", undefined, "flow");
    lane.append(
        flowBlock("Potential callers", callerNames.length ? "Mod method calls into this target or its mapped path." : "No selected mod caller mapped.", "", callerNames),
        element("div", "↓ Before the original", "arrow"),
        flowBlock("Prefixes", prefixNames.length ? "Mapped prefix hooks may change arguments or prevent the original body from running." : "No selected prefix mapped.", "", prefixNames),
        element("div", "↓ Game code", "arrow"),
        flowBlock(shortMethod(selectedTarget), skip ? "Original body skipped in this branch." : "Original body runs in this branch.", skip ? "blocked" : "game", transpilerNames),
        element("div", "↓ After the original or skip", "arrow"),
        flowBlock("Postfixes and finalizers", resultHooks.length ? "Mapped hooks can still run after the original body is skipped." : "No selected postfix or finalizer mapped.", "", resultHooks)
    );
    panel.append(lane);
    const branch = element("div", undefined, "branch");
    const label = element("label", "Simulate original method");
    const select = element("select");
    const runs = element("option", skippable ? "Prefixes permit original" : "Run original");
    runs.value = "run";
    select.append(runs);
    if (skippable) {
        const skips = element("option", "A prefix returns false");
        skips.value = "skip";
        select.append(skips);
    }
    select.value = branchChoices[role];
    select.disabled = !skippable;
    const downstream = state.scan.outgoing[selectedTarget];
    const outbound = evidenceDetails("Calls inside the original method",
        (downstream?.calls || []).map(method => pathRow([method])), "No original-body game calls were recorded.");
    const outboundMessage = element("p");
    outbound.lastChild.prepend(outboundMessage);
    function updateOutbound(skipped) {
        outboundMessage.textContent = skipped
            ? "These call sites cannot be reached through the skipped original body. Other game code or mods can still call them."
            : "These are potential outgoing calls. Which call sites run depends on the game state.";
        if (downstream && downstream.total > downstream.calls.length) {
            outboundMessage.append(" Showing " + downstream.calls.length + " of " + downstream.total + " calls.");
        }
    }
    updateOutbound(skip);
    select.addEventListener("change", () => {
        branchChoices[role] = select.value;
        const original = lane.querySelector(".flow-block.game, .flow-block.blocked");
        original.classList.toggle("blocked", select.value === "skip");
        original.classList.toggle("game", select.value !== "skip");
        original.querySelector("small").textContent = select.value === "skip" ? "Original body skipped in this branch." : "Original body runs in this branch.";
        updateOutbound(select.value === "skip");
    });
    label.append(select);
    branch.append(label, element("p", skippable ? "A detected Boolean prefix permits both branches. Its actual return value depends on runtime state." : "No Boolean prefix for this target was detected in the selected mods."));
    panel.append(branch);
    const callerTargets = new Set(calls.map(edge => edge.target));
    const paths = group.paths.filter(path => group.mapTarget || !group.calls.length || callerTargets.has(path[0]));
    panel.append(
        evidenceDetails("Patch signatures", patches.map(edge => patchRow(state, edge)), "No mapped patches in this selection."),
        evidenceDetails("Mod caller signatures", calls.map(edge => callRow(state, edge)), "No mapped callers in this selection."),
        evidenceDetails("Vanilla call paths to this method", paths.map(pathRow), "No mapped path into this method for the selection."),
        outbound
    );
    return panel;
}
function renderTarget() {
    const explorer = id("explorer");
    if (!selectedTarget) {
        explorer.replaceChildren(element("h2", "Method explorer"), element("p", "Clear the filters or enable additional mods to explore a game method."));
        return;
    }
    const grid = element("div", undefined, "role-grid");
    grid.append(...roles.map(renderRole));
    explorer.replaceChildren(element("h2", shortMethod(selectedTarget)), element("code", selectedTarget), grid);
}
function refresh() {
    const diff = buildDifferences();
    metrics(diff);
    renderTargets();
    renderTarget();
    renderDifferences(diff);
    renderModPatches();
    renderPolicies();
}
function renderInventory() {
    for (const role of roles) {
        const state = states[role];
        const content = element("div", undefined, "role " + role);
        const tools = element("div", undefined, "inv-tools");
        const buttons = element("div");
        for (const [label, value] of [["Enable all", true], ["Disable all", false]]) {
            const button = element("button", label);
            button.type = "button";
            button.addEventListener("click", () => {
                state.active = new Set(value ? state.mods.keys() : []);
                scenario.value = "custom";
                checkInventory();
                refresh();
            });
            buttons.append(button);
        }
        tools.append(element("h3", roleNames[role]), buttons);
        const list = element("div", undefined, "mod-list");
        const mods = [...state.mods.values()].sort((a, b) => a.name.localeCompare(b.name));
        for (const mod of mods) {
            const label = element("label", undefined, "mod");
            const box = element("input");
            box.type = "checkbox";
            box.setAttribute("aria-label", roleNames[role] + " · " + mod.name);
            box.addEventListener("change", () => {
                if (box.checked) state.active.add(mod.id);
                else state.active.delete(mod.id);
                scenario.value = "custom";
                refresh();
            });
            const text = element("span", mod.name + (mod.version ? " " + mod.version : ""));
            let observed = mod.loaded === true ? "Seen loading in BepInEx log" : "Load unconfirmed";
            if (role === "guest" && report.shared_inventory) observed = "Host scan used for simulation";
            text.append(element("small", mod.dll + " · " + observed));
            label.append(box, text);
            list.append(label);
            state.labels.push({box, mod:mod.id});
        }
        content.append(tools, list);
        id("inventory").append(content);
    }
}
function checkInventory() {
    for (const role of roles) {
        const state = states[role];
        for (const {box, mod} of state.labels) box.checked = state.active.has(mod);
    }
}
function renderDifferences(diff) {
    const target = id("differences");
    const rows = diff.map(change => {
        const row = element("li");
        row.append(element("span", change.name), " · " + change.message);
        return row;
    });
    target.replaceChildren(entryList(rows, "The selected inventories agree by DLL identity and known versions or checksums."));
    for (const role of roles) {
        const gaps = dependencies(role);
        if (!gaps.length) continue;
        target.append(evidenceDetails(roleNames[role] + " · " + countWord(gaps.length, "unresolved required dependency", "unresolved required dependencies"),
            gaps.map(gap => element("li", gap.mod + " → " + gap.guid + " · " + gap.reason)), ""));
    }
}
function renderModPatches() {
    const sections = [];
    let total = 0;
    for (const role of roles) {
        const state = states[role];
        const patches = state.scan.modPatches || [];
        total += patches.length;
        const section = element("article", undefined, "role " + role);
        const active = patches.filter(patch => state.active.has(patch.mod) && state.active.has(patch.targetMod)).length;
        section.append(element("h3", roleNames[role]), element("small", active + " of " + countWord(patches.length, "declaration") + " in selection"));
        for (const patch of patches.slice(0, 60)) {
            const source = formatModName(state, patch.mod);
            const target = formatModName(state, patch.targetMod);
            const reasons = [];
            if (!state.active.has(patch.mod)) reasons.push("source mod excluded");
            if (!state.active.has(patch.targetMod)) reasons.push("target mod excluded");
            const item = element("div", undefined, "mod-patch");
            item.dataset.state = reasons.length ? "inactive" : "active";
            item.append(
                element("strong", source + " → " + target),
                element("small", patch.kind + (patch.kind === "prefix" && patch.canSkip ? " · can skip original" : "") +
                    (reasons.length ? " · " + reasons.join(" and ") : " · both mods selected")),
                element("code", patch.target)
            );
            if (patch.handler) item.append(element("code", "Handler " + patch.handler));
            section.append(item);
        }
        if (patches.length > 60) section.append(element("small", "Showing 60 declarations. All rows are available in the JSON export."));
        sections.push(section);
    }
    id("mod-patches").hidden = total === 0;
    id("mod-patch-results").replaceChildren(...sections);
}
function renderPolicies() {
    const rules = report.policies || [];
    id("policies").hidden = !rules.length;
    const cards = rules.map(rule => {
        const card = element("article", undefined, "policy");
        card.append(element("h3", rule.title), element("p", rule.detail));
        if (rule.observed) card.append(element("p", rule.observed, "subtle"));
        for (const role of roles) {
            const ready = rule.requires.every(mod => states[role].active.has(mod));
            card.append(element("p", roleNames[role] + " · " + (ready ? rule.enabled : rule.disabled), ready ? "result" : "notice"));
        }
        return card;
    });
    id("policy-results").replaceChildren(...cards);
}
function renderAudit() {
    const sources = report.shared_inventory ? ["host"] : roles;
    const count = sources.reduce((sum, role) => sum + states[role].scan.audit.length, 0);
    id("audit-title").textContent = "Audit · " + countWord(count, "unresolved observation");
    const target = id("audit-content");
    target.append(element("p", "Reflection-based targets, ambiguous signatures, skipped inputs and other uncertain evidence appear here."));
    for (const role of sources) {
        const state = states[role];
        const entries = state.scan.audit.map(item => {
            const row = element("li");
            row.append(element("span", (item.mod ? formatModName(state, item.mod) + " · " : "") + item.reason));
            if (item.detail) row.append(element("code", item.detail));
            return row;
        });
        target.append(element("h3", roleNames[role]), entryList(entries, "No unresolved observations recorded."));
    }
}
function selectScenario(value) {
    for (const role of roles) {
        const state = states[role];
        const vanilla = value === "all-vanilla" || (role === "guest" && value === "guest-vanilla");
        state.active = new Set(vanilla ? [] : state.mods.keys());
        if (role === "guest" && value === "guest-no-sync") state.active.delete("playersyncplugin");
    }
    checkInventory();
}
function reset() {
    scenario.value = "installed";
    selectScenario(scenario.value);
    selectedTarget = "";
    branchChoices = {host:"run",guest:"run"};
    visibleLimit = 100;
    search.value = "";
    preset.value = "";
    filter.value = "all";
    refresh();
}
id("scope").textContent = report.shared_inventory
    ? "Both roles start from the same installed mod scan."
    : "The host and guest start from their own installed mod scans.";
id("reset").addEventListener("click", reset);
scenario.addEventListener("change", () => {
    selectScenario(scenario.value);
    branchChoices = {host:"run",guest:"run"};
    refresh();
});
id("more").addEventListener("click", () => { visibleLimit += 100; renderTargets(); });
for (const control of [search, filter, preset]) {
    control.addEventListener(control === search ? "input" : "change", () => {
        visibleLimit = 100;
        if (control === preset && preset.value) {
            search.value = "";
            filter.value = "all";
        }
        renderTargets();
        renderTarget();
    });
}
renderInventory();
renderAudit();
reset();
</script>
</body>
</html>
"""
