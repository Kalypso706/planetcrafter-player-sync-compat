"""Exercise live repair controls through the packaged Player Sync UI."""

import sys
from time import time

from playwright.sync_api import expect, sync_playwright


ORIGIN, = sys.argv[1:]
CSRF = sys.stdin.read()
REPAIR = {"id": "architect-ghost", "title": "ARCHITECT preview lifetime", "revision": 1}
REPAIR_MENU = "F7 → PlanetCrafter Player Sync → View collision guards"
CATALOG_HASH = "a" * 64
CONTROL_ID = "fixture-control-id"
MOD_HASH = "b" * 64
PAIR_CODE = "PSFIX-FIXTURE-CODE"
PHRASE = "ABCD-EFGH-JKLM-NPQR"
PROOF = "1234567890abcdef1234567890abcdef"
HOST_REVIEW = "e" * 32
HELPER_REVIEW = "d" * 32
INSPECTION_CONSENT = "f" * 32
RESTORE_CONSENT = "c" * 32
RELOADED_INSPECTION_CONSENT = "9" * 32


def soon():
    return int(time()) + 90


def decision(state, reason, **extras):
    return {**REPAIR, "state": state, "reason": reason, **extras}


class Trial:
    def __init__(self):
        self.running = False
        self.faults = []
        self.actions = []
        self.repair = {
            "status": "waiting", "database": "ready", "catalogRevision": 1, "catalog": [REPAIR],
            "verified": False, "bridgeReady": False, "current": [], "history": [],
        }
        self.peer = {"available": False, "phase": "off"}

    def running_host(self):
        self.running = True
        self.repair.update(
            status="active", role="host", verified=True, bridgeReady=True, observedAt="2026-12-26T01:45:00Z",
            receiptSequence=10, generation=5, catalogSha256=CATALOG_HASH, controlId=CONTROL_ID,
            current=[decision("intervened", "handled", canWithdraw=True, checks=18, interventions=4)],
            incidents=[{"fingerprint": "unknown", "count": 2}],
        )
        self.peer["available"] = True

    def state(self, route):
        upstream = route.fetch()
        route.fulfill(response=upstream, json={
            **upstream.json(), "game_open": self.running, "game_state": "running" if self.running else "closed",
        })

    def manager(self, route):
        route.fulfill(json={
            "name": "Disposable profile", "prepared": True, "revision": "fixture", "busy": self.running,
            "packages": [], "settings": [], "warnings": [],
            "liveRepairs": {
                "plansVerified": True, "plans": {
                    "host": [decision("eligible", "matched")],
                    "guest": [decision("blocked", "build-mismatch")],
                },
            },
        })

    def record(self, route):
        assert route.request.headers.get("x-csrf-token") == CSRF
        body = route.request.post_data_json
        self.actions.append(body)
        return body

    def local_operation(self, route):
        body = self.record(route)
        operation_name = body["operation"]
        current_state = self.repair["current"][0]["state"]
        assert (operation_name, current_state) in (("withdraw", "intervened"), ("activate", "withdrawn"))
        assert body == {
            "operation": operation_name, "repairId": REPAIR["id"], "revision": 1, "consent": True,
            "receiptSequence": 10, "generation": 5, "catalogSha256": CATALOG_HASH, "controlId": CONTROL_ID,
        }
        operation = {
            "id": "fixture_" + operation_name, "repairId": REPAIR["id"], "revision": body["revision"],
            "operation": body["operation"], "state": "awaiting-game", "origin": "local",
        }
        self.repair["repair_operation"] = operation
        route.fulfill(status=202, json=operation)

    def peer_action(self, route):
        if route.request.method == "GET":
            return route.fulfill(json=self.peer)
        body = self.record(route)
        action = body["action"]
        if action not in ("host", "helper"):
            assert body["session"] == self.peer["session"]
        if action in ("inspect", "withdraw", "restore", "approve", "decline"):
            assert self.peer["phase"] == "paired"
            assert body["epoch"] == self.peer["epoch"]
        else:
            assert "epoch" not in body
        if action == "host":
            assert self.peer == {"phase": "off", "available": True}
            self.peer = {"phase": "offering", "role": "host", "available": True,
                         "code": PAIR_CODE, "expiresAt": soon(), "session": HOST_REVIEW, "epoch": 1}
        elif action == "helper":
            assert body == {"action": "helper", "code": PAIR_CODE}
            self.peer = {"phase": "verify", "role": "helper", "available": False,
                         "phrase": PHRASE, "proof": PROOF, "expiresAt": soon(), "session": HELPER_REVIEW, "epoch": 1}
        elif action == "verify":
            assert body == {"action": "verify", "proof": PROOF, "session": self.peer["session"]}
            self.peer.pop("proof")
            self.peer.pop("phrase")
            if self.peer["role"] == "helper":
                self.peer["phase"] = "resuming"
        elif action in ("approve", "decline"):
            assert body["request"] == self.peer["request"]["id"]
            assert body["proof"] == self.peer["request"]["proof"]
            assert self.peer["request"]["state"] == "waiting"
            op = self.peer["request"].copy()
            self.peer["request"].pop("proof")
            op.pop("proof")
            if action == "approve":
                assert op["op"] == "restore"
                self.peer["request"]["state"] = "awaiting-game"
            else:
                self.peer.pop("request")
                self.peer["result"] = {**op, "outcome": "declined"}
        elif action in ("inspect", "withdraw"):
            assert body == {"action": action, "repair": REPAIR["id"], "revision": 1, "session": HELPER_REVIEW,
                            "epoch": self.peer["epoch"]}
            assert self.peer["role"] == "helper"
            self.peer.pop("result", None)
            self.peer["request"] = {
                "id": "3" if action == "withdraw" else "4", "op": action, "state": "waiting",
                "repair": REPAIR["id"], "revision": 1,
                "expiresAt": soon(),
            }
        elif action == "revoke":
            self.peer = {"phase": "closed", "role": self.peer["role"],
                         "reason": "revoked", "available": self.peer["available"]}
        else:
            raise AssertionError("unexpected remote action")
        route.fulfill(json=self.peer)

    def router(self, route):
        url = route.request.url
        if not url.startswith(ORIGIN + "/"):
            self.faults.append("external request")
            return route.abort()
        path = url[len(ORIGIN):].split("?", 1)[0]
        try:
            if path == "/api/state":
                return self.state(route)
            if path == "/api/mod-manager":
                assert route.request.method == "GET"
                return self.manager(route)
            if path == "/api/live-repairs":
                assert route.request.method == "GET"
                return route.fulfill(json=self.repair)
            if path == "/api/live-repairs/operation":
                assert route.request.method == "POST"
                return self.local_operation(route)
            if path == "/api/repair-peer":
                return self.peer_action(route)
        except (AssertionError, TypeError, KeyError) as error:
            self.faults.append(type(error).__name__ + " at " + path)
            return route.fulfill(status=400, json={"error": "Unexpected browser request"})
        return route.continue_()


trial = Trial()
with sync_playwright() as runner:
    browser = runner.chromium.launch()
    page = browser.new_page(viewport={"width": 1260, "height": 800})
    page.set_default_timeout(6000)
    page.on("pageerror", lambda error: trial.faults.append(str(error)))
    page.route("**/*", trial.router)
    page.goto(ORIGIN)

    manager = page.get_by_role("dialog", name="Mod Manager")
    page.get_by_role("button", name="Mods", exact=True).click()
    manager.get_by_role("button", name="Repair preview").click()
    expect(manager.get_by_text("Eligible", exact=True)).to_be_visible()
    expect(manager.get_by_role("searchbox")).to_be_hidden()
    manager.get_by_label("Launch role").select_option("guest")
    expect(manager.get_by_text("The required mod versions or checksums differ.")).to_be_visible()
    page.keyboard.press("Escape")
    expect(manager).to_be_hidden()
    assert not trial.actions

    page.get_by_role("button", name="Advanced Options", exact=True).click()
    dialog = page.get_by_role("dialog", name="Live repairs")
    opener = page.locator("#repairs-toggle")
    trial.running = True
    trial.repair.update(status="active", role="host", verified=False)
    opener.click()
    expect(dialog.get_by_role("heading", name="Live repairs")).to_be_focused()
    expect(dialog.get_by_text("Waiting for the bridge to verify the installed mod builds.")).to_be_visible()
    trial.running_host()
    expect(dialog.get_by_text("Host session · Catalog 1", exact=True)).to_be_visible()
    expect(dialog.get_by_text("Intervened", exact=True)).to_be_visible()
    expect(dialog.get_by_text("18 checks · 4 interventions", exact=True)).to_be_visible()
    expect(dialog.get_by_text("2 unmapped errors", exact=True)).to_be_visible()
    assert CATALOG_HASH not in dialog.inner_text()
    assert CONTROL_ID not in dialog.inner_text()

    def check_window_fit(width, height):
        page.set_viewport_size({"width": width, "height": height})
        box = dialog.bounding_box()
        assert box is not None and box["x"] >= 0 and box["y"] >= 0
        assert box["x"] + box["width"] <= width + 1 and box["y"] + box["height"] <= height + 1
        expect(dialog.get_by_role("button", name="Close Live repairs")).to_be_in_viewport()
        expect(dialog.get_by_role("button", name="Refresh", exact=True)).to_be_in_viewport()
        assert dialog.locator(".repair-scroll").evaluate("(el) => el.scrollWidth - el.clientWidth") <= 1

    check_window_fit(1260, 800)
    check_window_fit(720, 520)
    pause = dialog.get_by_role("button", name="Pause ARCHITECT preview lifetime")
    pause.click()
    expect(dialog.get_by_role("button", name="Cancel", exact=True)).to_be_focused()
    expect(dialog.locator("#repair-local-review")).to_contain_text(REPAIR_MENU)
    assert not trial.actions
    dialog.get_by_role("button", name="Cancel", exact=True).click()
    expect(pause).to_be_focused()
    pause.click()
    dialog.get_by_role("button", name="Send to game").click()
    expect(dialog.get_by_text("Waiting for the game", exact=False)).to_be_visible()
    expect(dialog.get_by_text("Paused", exact=True)).to_be_hidden()
    trial.repair["repair_operation"]["state"] = "awaiting-f7"
    expect(dialog.locator("#repair-local-operation")).to_contain_text("Confirm the pending repair in " + REPAIR_MENU)
    trial.repair["repair_operation"]["state"] = "unconfirmed"
    expect(dialog.get_by_text("The game did not confirm the repair change.", exact=False)).to_be_visible()
    expect(dialog.get_by_text("Paused", exact=True)).to_be_hidden()
    expect(dialog.get_by_text("The bridge confirmed the repair change.")).to_be_hidden()
    assert len(trial.actions) == 1 and trial.actions[-1]["operation"] == "withdraw"
    # Repair state comes from the game snapshot. An unconfirmed operation stays unconfirmed.
    trial.repair.update(current=[decision("withdrawn", "operator-disabled", canRestore=True)])
    resume = dialog.get_by_role("button", name="Resume ARCHITECT preview lifetime")
    expect(resume).to_be_visible()
    expect(dialog.get_by_text("The game did not confirm the repair change.", exact=False)).to_be_visible()
    resume.click()
    dialog.get_by_role("button", name="Send to game").click()
    expect(dialog.get_by_text("Waiting for the game", exact=False)).to_be_visible()
    trial.repair.update(current=[decision("armed", "active", canWithdraw=True)])
    trial.repair["repair_operation"]["state"] = "applied"
    expect(dialog.get_by_text("The bridge confirmed the repair change.")).to_be_visible()
    expect(pause).to_be_visible()

    trial.repair["history"] = [
        {
            "at": "2026-12-26T01:51:00Z", "role": "host", "summary": True, "gap": 12,
            "decisions": [decision("armed", "active", checks=23)], "incidents": [], "dropped": 0,
        },
        {
            "at": "2026-12-26T01:45:00Z", "role": "host", "decisions": [decision("failed", "recurred", errors=2)],
            "incidents": [
                {"fingerprint": "architect-ghost-destroyed", "count": 1},
                {"fingerprint": "storage-display-refresh", "count": 1},
                {"fingerprint": "drone-cargo-destroyed", "count": 1},
                {"fingerprint": "inventory-grid-empty", "count": 1},
            ], "dropped": 1,
        },
    ]
    trial.repair["totals"] = {
        "journaled": 5, "summaries": 3, "unresolved": {
            "architect-ghost-destroyed": 1, "storage-display-refresh": 1, "drone-cargo-destroyed": 1,
            "inventory-grid-empty": 1,
        },
        "ruleFailures": 1, "dropped": 1, "sequenceGaps": 17,
    }
    dialog.get_by_role("button", name="History", exact=True).click()
    history = dialog.get_by_role("list", name="Recent repair activity")
    summary = history.locator(".repair-history-entry").filter(has_text="Snapshot summary")
    decision_record = history.locator(".repair-history-entry").filter(has_text="Decision record")
    expect(summary).to_contain_text("23 checks")
    expect(summary).to_contain_text("12 intermediate snapshots skipped")
    expect(summary).not_to_contain_text("dropped observation")
    expect(decision_record).to_contain_text("2 errors to review")
    expect(decision_record).to_contain_text("1 storage display refresh error")
    expect(decision_record).to_contain_text("1 drone cargo item destroyed before unloading")
    expect(decision_record).to_contain_text("1 empty inventory grid error")
    expect(decision_record).to_contain_text("1 dropped observation")
    expect(decision_record).not_to_contain_text("snapshots skipped")
    expect(dialog.locator("#repair-history-note")).to_contain_text("skipped during normal collection")
    expect(dialog.locator("#repair-history-counts")).to_have_text(
        "All sessions · 2 decision records · 3 snapshot summaries · 4 unresolved errors · 1 failed repair"
        " · 1 dropped observation · 17 intermediate snapshots skipped"
    )

    dialog.locator("#repair-support-tab").click()
    dialog.get_by_role("button", name="Create host code").click()
    expect(dialog.get_by_role("textbox", name="Host code to share")).to_have_value(PAIR_CODE)
    trial.peer.update(phase="verify", phrase=PHRASE, proof=PROOF)
    trial.peer.pop("code")
    expect(dialog.get_by_text(PHRASE, exact=True)).to_be_visible()
    expect(dialog.locator("#repair-peer-code")).to_have_value("")
    assert PROOF not in dialog.inner_text()
    assert HOST_REVIEW not in dialog.inner_text()
    assert trial.actions[-1] == {"action": "host"}
    dialog.get_by_role("button", name="Phrases match").click()
    expect(dialog.get_by_text("Waiting for both people to verify the phrase.", exact=False)).to_be_visible()
    expect(dialog.get_by_text(PHRASE, exact=True)).to_be_hidden()
    trial.peer.update(phase="paired")
    trial.peer["request"] = {"id": "1", "state": "waiting", "op": "inspect", "repair": REPAIR["id"],
                             "revision": 1, "expiresAt": soon(), "proof": INSPECTION_CONSENT}
    expect(dialog.get_by_text("SHA-256 checksums", exact=False)).to_be_visible()
    support = dialog.locator("#repair-peer-panel")
    dialog.get_by_role("button", name="Approve and share").focus()
    # Even a paused response retaining old fields must not show approval or disclosure.
    trial.peer.update(phase="suspended", epoch=2, code=PAIR_CODE, phrase=PHRASE, proof=PROOF, result={
        "id": "1", "op": "inspect", "repair": REPAIR["id"], "revision": 1, "outcome": "shared",
        "scope": "reviewed-repairs",
        "builds": [{"guid": "davemuziek.planetcrafter.architect", "version": "1.6.2", "sha256": MOD_HASH}],
    })
    expect(support.get_by_role("status").filter(has_text="Remote support is paused")).to_be_visible()
    expect(support.get_by_role("button")).to_have_count(1)
    expect(support.get_by_role("button", name="End connection")).to_be_enabled()
    expect(support.get_by_role("heading", name="Remote support")).to_be_focused()
    expect(dialog.locator("#repair-peer-code")).to_have_value("")
    expect(dialog.get_by_text(PHRASE, exact=True)).to_be_hidden()
    assert MOD_HASH not in dialog.inner_text()
    assert trial.actions[-1]["action"] == "verify"
    trial.peer.update(phase="resuming", epoch=3, result={
        "id": "1", "op": "inspect", "repair": REPAIR["id"], "revision": 1, "outcome": "revoked",
    })
    expect(support.get_by_role("status").filter(has_text="verifies the connection with both players")).to_be_visible()
    expect(support.get_by_role("status").filter(has_text="The previous request was cancelled.")).to_be_visible()
    expect(support.get_by_role("button")).to_have_count(1)
    for old_field in ("request", "result", "code", "phrase", "proof"):
        trial.peer.pop(old_field)
    trial.peer.update(phase="paired")
    expect(support.get_by_role("status").filter(has_text="Connected. You approve each request.")).to_be_visible()
    expect(support.get_by_role("button", name="Approve and share")).to_be_hidden()
    trial.peer["request"] = {"id": "2", "state": "waiting", "op": "inspect", "repair": REPAIR["id"],
                             "revision": 1, "expiresAt": soon(), "proof": RELOADED_INSPECTION_CONSENT}
    dialog.get_by_role("button", name="Decline", exact=True).click()
    expect(dialog.get_by_text("The host declined the request", exact=True)).to_be_visible()
    assert trial.actions[-1] == {
        "action": "decline", "request": "2", "proof": RELOADED_INSPECTION_CONSENT, "session": HOST_REVIEW, "epoch": 3,
    }
    trial.peer["request"] = {"id": "3", "state": "waiting", "op": "restore", "repair": REPAIR["id"],
                             "revision": 1, "expiresAt": soon(), "proof": RESTORE_CONSENT}
    expect(dialog.locator("#repair-peer-review-title")).to_have_text("Resume ARCHITECT preview lifetime?")
    dialog.get_by_role("button", name="Approve and send to game").click()
    expect(dialog.locator("#repair-peer-wait")).to_contain_text("Confirm the change in " + REPAIR_MENU)
    trial.peer.pop("request")
    trial.peer["result"] = {"id": "3", "op": "restore", "repair": REPAIR["id"], "revision": 1,
                            "outcome": "unconfirmed"}
    expect(dialog.get_by_text("The host’s game did not confirm the repair change", exact=True)).to_be_visible()
    expect(dialog.locator("#repair-peer-result")).to_contain_text("Check your current repair status in " + REPAIR_MENU)
    trial.peer.update(phase="suspended", epoch=4)
    expect(support.get_by_role("status").filter(has_text="The previous repair change was unconfirmed.")).to_be_visible()
    expect(support.get_by_role("button")).to_have_count(1)
    dialog.get_by_role("button", name="End connection").click()
    expect(dialog.get_by_text("The connection ended.", exact=False)).to_be_visible()
    expect(dialog.get_by_text("The last repair change was unconfirmed.", exact=False)).to_be_visible()
    expect(dialog.get_by_role("button", name="Approve and send to game")).to_be_hidden()
    assert [item.get("action", "") for item in trial.actions][-5:] == ["host", "verify", "decline", "approve", "revoke"]

    trial.running = False
    trial.peer["available"] = False
    expect(dialog.get_by_role("button", name="Create host code")).to_be_disabled()
    dialog.get_by_label("Code from the host").fill(PAIR_CODE)
    dialog.get_by_role("button", name="Use host code").click()
    expect(dialog.get_by_label("Code from the host")).to_have_value("")
    dialog.get_by_role("button", name="Phrases match").click()
    expect(support.get_by_role("status").filter(has_text="verifies the connection with both players")).to_be_visible()
    expect(support.get_by_role("button")).to_have_count(1)
    trial.peer.update(phase="paired")
    dialog.locator("#repair-peer-action").select_option(label="Pause repair for this session")
    dialog.get_by_role("button", name="Send request").click()
    expect(dialog.get_by_text("Waiting for the host’s decision.", exact=True)).to_be_visible()
    trial.peer["request"].update(state="awaiting-result", expiresAt=soon())
    expect(dialog.get_by_text("Waiting for the host’s game to confirm the result.", exact=True)).to_be_visible()
    expect(dialog.get_by_role("button", name="Send request")).to_be_hidden()
    trial.peer.pop("request")
    trial.peer["result"] = {"id": "3", "op": "withdraw", "repair": REPAIR["id"], "revision": 1,
                            "outcome": "unconfirmed"}
    expect(dialog.get_by_text("The host’s game did not confirm the repair change", exact=True)).to_be_visible()
    expect(dialog.locator("#repair-peer-result")).to_contain_text(
        "Ask the host to check their current repair status in " + REPAIR_MENU
    )
    trial.peer.update(phase="suspended", epoch=2)
    expect(support.get_by_role("status").filter(has_text="The previous repair change was unconfirmed.")).to_be_visible()
    expect(support.get_by_role("button")).to_have_count(1)
    trial.peer.pop("result")
    trial.peer.update(phase="paired", epoch=3)
    dialog.locator("#repair-peer-action").select_option("inspect")
    dialog.get_by_role("button", name="Send request").click()
    expect(dialog.get_by_text("Waiting for the host’s decision.", exact=True)).to_be_visible()
    assert MOD_HASH not in dialog.inner_text()
    trial.peer.pop("request")
    trial.peer["result"] = {
        "id": "4", "op": "inspect", "repair": REPAIR["id"], "revision": 1,
        "outcome": "shared", "scope": "reviewed-repairs",
        "builds": [{"guid": "davemuziek.planetcrafter.architect", "version": "1.6.2", "sha256": MOD_HASH}],
        "decisions": [decision("armed", "active", checks=18)],
    }
    expect(dialog.get_by_text("SHA-256 " + MOD_HASH, exact=True)).to_be_visible()
    check_window_fit(375, 610)
    trial.peer["expiresAt"] = int(time()) - 1
    expect(dialog.get_by_text("The support connection expired.", exact=True)).to_be_visible()
    expect(dialog.get_by_text("SHA-256 " + MOD_HASH, exact=True)).to_have_count(0)
    expect(dialog.get_by_role("button", name="End connection")).to_be_hidden()
    assert not page.evaluate("localStorage.length || sessionStorage.length")
    page.keyboard.press("Escape")
    expect(dialog).to_be_hidden()
    expect(opener).to_be_focused()
    assert not trial.faults, trial.faults
