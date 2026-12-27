"""Run controlled policy examples alongside narrowly scoped, historical guard evidence."""

import re

GUARDS = {
    "Crafting": ("Inventory Stacking owns", ("craft checks", "removal hooks")),
    "Stash hotkey": ("Quick Stash Nearby owns", ("shared key presses",)),
    "Small inventory layout": ("Prefab icon sizing kept", ("scale reads",)),
    "Modifier shortcut": ("Death Beacon owns", ("modifier presses",)),
    "Noclip descent": ("C scans with Auto Mine", ("descent reads",)),
}
SUMMARY = re.compile(r"Craft checks (\d{1,18}) · removal hooks (\d{1,18}) · shared key presses (\d{1,18}) · scale reads (\d{1,18}) · modifier presses (\d{1,18}) · descent reads (\d{1,18})")
MAX_LOG = 16 << 20


def evidence(root):
    log = root / "LogOutput.log"
    if log.is_symlink() or not log.is_file():
        return {}, {}, "missing or linked log"
    try:
        with log.open("rb") as stream:
            offset = max(stream.seek(0, 2) - MAX_LOG, 0)
            stream.seek(offset)
            text = stream.read(MAX_LOG).decode("utf-8", "replace")
    except OSError:
        return {}, {}, "unreadable log"
    states, counts, issue = {}, {}, ""
    bounded = bool(offset)
    for line in text.splitlines():
        if re.match(r"^\[(?:Message|Info)\s*:\s*BepInEx\] BepInEx ", line):
            states, counts, issue, bounded = {}, {}, "", False
        match = re.match(r"^\[Info\s*:\s*PlanetCrafter Player Sync\] Collision guard ([^.]+)\. (.*)$", line)
        if not match:
            continue
        key, value = match.groups()
        if key == "interventions":
            summary = SUMMARY.fullmatch(value)
            if summary:
                names = [name for _, keys in GUARDS.values() for name in keys]
                counts = dict(zip(names, map(int, summary.groups())))
            else:
                issue = "unrecognized intervention summary"
                counts = {}
        elif key in GUARDS:
            states[key] = ("active" if value.startswith(GUARDS[key][0]) else
                           "ready" if value.startswith("Ready.") else
                           "inactive" if value.startswith(("Inactive.", "Off ", "Unavailable")) else "unknown")
        else:
            issue = "unrecognized guard"
    if bounded:
        return {}, {}, "latest startup outside bounded log"
    return states, counts, issue


def enrich(data, root):
    host = data["host"]
    example = host.get("policyExamples", {})
    states, counts, issue = evidence(root)
    data["guardEvidence"] = {"states": states, "counts": counts, "issue": issue}
    data["policies"] = []
    if not example:
        data["guardEvidence"]["issue"] = "policy examples unavailable"
        return
    stack = "planetcrafterinventorystacking"

    def record(title, first, second, outcome):
        history = "Host log at scan time · " + states.get(title, "unconfirmed")
        for key in GUARDS[title][1]:
            if key in counts:
                history += f" · {counts[key]:,} {key}"
        data["policies"].append(dict(
            title=title, requires=["playersyncplugin", first, second],
            detail=history + ". Model assumes supported hooks and enabled preferences.",
            enabled=outcome, disabled="This three-mod guard cannot apply with this selection.",
        ))

    def action(value):
        return "intervenes" if value else "passes through"

    record("Crafting", stack, "craftfromcontainers",
           f"With both providers enabled, the ingredient guard {action(example['craft'])}. "
           f"With remote crafting off, it {action(example['craftRemoteOff'])}.")
    record("Stash hotkey", "quickstore", "quickstashnearby",
           f"The Quick Store guard {action(example['shared'])} on a shared key and "
           f"{action(example['separate'])} on different keys.")
    record("Small inventory layout", stack, "storagecustomization",
           f"At 75% requested scale, 35 slots use {example['small']:.0%} and 36 slots use {example['large']:.0%}.")
    data["counters"]["policyBranches"] = len(example)
