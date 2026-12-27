"""Self-contained, script-free Player Sync lab report."""

from html import escape

TITLES = {
    "desktop": "Pair, transfer, sign and restart",
    "match": "Matching gameplay mods",
    "wrong-build": "Different gameplay build",
    "settings": "Different gameplay settings",
    "missing": "Missing required mod",
    "no-handshake": "Missing Player Sync handshake",
    "extra-ui": "Personal UI mod on the guest",
    "malformed": "Malformed message",
    "timeout": "Missing response",
    "replay": "Repeated message",
    "recovery": "Recovery after drift",
}

STYLE = """
*{box-sizing:border-box}
body{margin:0;background:#0c1821;color:#eaf5f8;font:16px/1.5 system-ui,sans-serif}
main{max-width:1050px;margin:auto;padding:40px 5%}
header{display:flex;gap:14px;align-items:center;color:#7ef2d6;font-weight:700;letter-spacing:2px;font-size:.77rem}
h1{margin:22px 0 4px;font-size:clamp(1.8rem,5vw,2.7rem);line-height:1.2}
p{margin:9px 0;color:#b0c6d0;max-width:78ch}
.metrics{display:flex;gap:2rem;flex-wrap:wrap;border-block:1px solid #385060;padding:18px 0;margin:24px 0}
strong{display:block;font:600 1.6rem system-ui;color:#fff}
small,.metrics{color:#aac0cb;font-size:.86rem}
details{border:1px solid #354e5c;border-radius:10px;background:#172c38;margin:10px 0;overflow:hidden}
summary{padding:16px;cursor:pointer;font-weight:600}
summary:hover,summary:focus-visible{background:#233f4b}
summary span{margin-left:8px}
summary small{float:right;font-weight:400}
.ok,.pass{color:#80f0ce}
.blocked{color:#ffd38a}
.error,.fail{color:#ffabab}
.step{display:grid;grid-template-columns:9rem 1fr 6rem;align-items:start;gap:12px;border-top:1px solid #2d4652;padding:13px 16px;font-size:.9rem;overflow-wrap:anywhere}
.route{color:#96cdee}
.step small{display:block}
.result{text-align:right}
footer{margin-top:28px;border-top:1px solid #385060;padding-top:14px}
@media(max-width:600px){.step{grid-template-columns:1fr auto}.route{grid-column:1/-1}summary small{float:none;display:block;margin-left:22px}.metrics{gap:1rem}}
@media print{body,details{background:white}*{color:black!important}}
"""


def step(event):
    sender = escape(event["from"].title())
    receiver = escape(event["to"].title())
    route = sender if sender == receiver else sender + " → " + receiver
    outcome = event["outcome"]
    status = outcome if outcome in ("ok", "blocked", "error") else "error"
    size = f'{event["bytes"]:,} B' if event["bytes"] else ""
    return (
        f'<div class="step"><div class="route">{route}</div>'
        f'<div><b>{escape(event["event"])}</b><small>{escape(event["detail"])}</small></div>'
        f'<div class="result {status}">{escape(outcome.upper())}<small>{size}</small></div></div>'
    )


def render(report):
    cases = report["scenarios"]
    passed = sum(c["passed"] for c in cases)
    events = [e for c in cases for e in c["events"]]
    blocks = sum(e["outcome"] == "blocked" for e in events)
    sections = []
    for case in cases:
        name = case["name"]
        title = escape(TITLES.get(name, name))
        state = "pass" if case["passed"] else "fail"
        opened = " open" if len(cases) == 1 or state == "fail" or name == "desktop" else ""
        rows = "".join(step(e) for e in case["events"])
        if case.get("error"):
            rows += '<div class="step error"><b>Failure</b><div>' + escape(case["error"]) + '</div></div>'
        sections.append(
            f'<details{opened}><summary><span class="{state}">{state.upper()}</span>'
            f'<span>{title}</span><small>{len(case["events"])} events · {case["elapsed_ms"]:,} ms</small>'
            f'</summary>{rows}</details>'
        )
    headline = "All scenarios passed" if report["passed"] else "Some scenarios need attention"
    return f"""<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'">
<title>Player Sync · Host and guest test report</title><style>{STYLE}</style></head>
<body><main><header>PLAYER SYNC &nbsp; / &nbsp; LOCAL TEST LAB · {escape(report.get('edition', 'current').upper())}</header>
<h1>{headline}</h1>
<p>Expand a scenario to follow the exchange. A blocked action counts as a success when the scenario expects Player Sync to refuse it.</p>
<div class="metrics"><div><strong>{passed} / {len(cases)}</strong>Scenarios passed</div>
<div><strong>{len(events)}</strong>Recorded events</div><div><strong>{blocks}</strong>Blocked actions</div>
<div><strong>{sum(c["elapsed_ms"] for c in cases)/1000:.2f} s</strong>Scenario run time</div></div>
{''.join(sections)}
<footer><p>Desktop tests use a local relay and two isolated clients. In-game tests exchange synthetic player data through the mod’s message and compatibility code. Game launches and the Unity connection are simulated.</p>
<small>Byte counts refer to the indicated payload. Timings include local processing and do not predict internet latency.</small></footer>
</main></body></html>"""
