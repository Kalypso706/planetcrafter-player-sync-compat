"""Inspect Player Sync research JSONL and compare paired captures offline."""

import argparse
from collections import Counter, deque
from contextlib import closing
from dataclasses import dataclass, field
import json
import os
from pathlib import Path
import re
import stat
import sys


FIELDS = {"v", "session", "seq", "us", "kind", "target", "id", "parent", "a", "b", "c", "tag"}
TOKEN = re.compile(r"[A-Za-z0-9._+:/()\-]*", re.ASCII)
SESSION = re.compile(r"[a-f0-9]{32}", re.ASCII)
CAPTURE_NAME = re.compile(r"research-([a-f0-9]{32})\.jsonl", re.ASCII)
PART_NUMBER = re.compile(r"[0-9]{4}", re.ASCII)
DIGEST = re.compile(r"[a-fA-F0-9]{64}", re.ASCII)
VERSION = re.compile(r"[0-9]{1,10}(?:\.[0-9]{1,10}){1,3}", re.ASCII)
LIFECYCLE_TARGETS = {"tree-inactive", "container-inactive", "tree-collider", "other-collider"}
MAX_LINE = 4096
MAX_ROWS = 8_000_000
MAX_CAPTURE_BYTES = 32 * 1024 * 1024
MAX_SESSION_BYTES = 1024 * 1024 * 1024
MAX_KEYS = 1024
MAX_TRACKED_IDS = 16384


class TraceError(ValueError):
    """A trace validation failure safe to show in a report."""


def unique_fields(pairs):
    row = {}
    for key, value in pairs:
        if key in row:
            raise ValueError("duplicate field")
        row[key] = value
    return row


def parse_row(line, number):
    try:
        row = json.loads(line, object_pairs_hook=unique_fields)
    except (ValueError, UnicodeError, RecursionError) as exc:
        raise TraceError(f"row {number} has invalid JSON") from exc
    if not isinstance(row, dict) or row.keys() != FIELDS:
        raise TraceError(f"row {number} has unexpected fields")
    for key in ("v", "seq", "us", "id", "parent", "a", "b", "c"):
        value = row[key]
        if type(value) is not int or not -(1 << 63) <= value < (1 << 63):
            raise TraceError(f"row {number} has an invalid {key} field")
    if row["v"] != 1 or row["us"] < 0 or row["id"] < 0 or row["parent"] < 0:
        raise TraceError(f"row {number} has an unsupported version or invalid timing or correlation")
    if not isinstance(row["session"], str) or not SESSION.fullmatch(row["session"]):
        raise TraceError(f"row {number} has an invalid session identifier")
    for key, limit in (("kind", 48), ("target", 192), ("tag", 192)):
        value = row[key]
        if not isinstance(value, str) or len(value) > limit or not TOKEN.fullmatch(value):
            raise TraceError(f"row {number} has an invalid {key} token")
    if not row["kind"]:
        raise TraceError(f"row {number} has an empty event kind")
    return row


@dataclass
class Timing:
    count: int = 0
    total_us: int = 0
    max_us: int = 0

    def add(self, count, total_us, max_us):
        self.count += count
        self.total_us += total_us
        self.max_us = max(self.max_us, max_us)

    def report(self):
        return {
            "count": self.count,
            "total_us": self.total_us,
            "max_us": self.max_us,
            "mean_us": round(self.total_us / self.count, 2) if self.count else None,
        }


@dataclass
class Inventory:
    capture_id: int
    expected: int
    ready: bool
    role: str
    dll: dict = field(default_factory=dict)
    settings: dict = field(default_factory=dict)
    versions: dict = field(default_factory=dict)
    invalid: bool = False
    ended: bool = False

    def record(self, row):
        target, digest = row["target"], row["tag"]
        if target == "manifest-end":
            self.ended = True
            self.invalid |= row["a"] != len(self.dll) or row["b"] != len(self.settings)
            return
        destination = {1: self.dll, 2: self.settings, 3: self.versions}.get(row["b"])
        pattern = VERSION if row["b"] == 3 else DIGEST
        if (
            self.ended or destination is None or not target
            or not pattern.fullmatch(digest) or target in destination or len(destination) >= MAX_KEYS
        ):
            self.invalid = True
            return
        destination[target] = digest.lower()

    @property
    def complete(self):
        return (
            self.ended and self.ready and not self.invalid and self.capture_id > 0
            and self.expected > 0 and len(self.dll) == self.expected
            and self.settings.keys() <= self.dll.keys()
        )


class Analysis:
    def __init__(self, timeline_limit):
        self.timeline = deque(maxlen=timeline_limit)
        self.event_counts = Counter()
        self.omitted_keys = 0
        self.operations = {}
        self.operation_omissions = 0
        self.frames = Timing()
        self.overhead = Timing()
        self.proof_rtt = Timing()
        self.frame_buckets = Counter()
        self.protocol_bytes = Counter()
        self.protocol_events = Counter()
        self.approval_events = Counter()
        self.drift_events = Counter()
        self.lifecycle_totals = Counter()
        self.hook_status = {}
        self.hook_loss = Counter()
        self.plugin_version = None
        self.inventory = None
        self.latest_role = None
        self.mem_peak = None
        self.ids = {}
        self.parents = set()
        self.correlation_omissions = 0
        self.self_parents = 0

    def record(self, row):
        kind, target = row["kind"], row["target"]
        code = kind, target
        self.timeline.append({key: value for key, value in row.items() if key not in ("session", "v")})
        if code in self.event_counts or len(self.event_counts) < MAX_KEYS:
            self.event_counts[code] += 1
        else:
            self.omitted_keys += 1
        if kind == "operation" and row["id"]:
            if row["id"] in self.ids or len(self.ids) < MAX_TRACKED_IDS:
                self.ids[row["id"]] = row["parent"]
            else:
                self.correlation_omissions += 1
        if kind == "operation" and row["parent"]:
            if len(self.parents) < MAX_TRACKED_IDS:
                self.parents.add(row["parent"])
            else:
                self.correlation_omissions += 1
            self.self_parents += row["id"] == row["parent"]
        self.record_metrics(row)
        self.record_operation(row)

    def record_metrics(self, row):
        code, a, b, c = (row["kind"], row["target"]), row["a"], row["b"], row["c"]
        tag = row["tag"]
        if code == ("performance", "frame-window") and min(a, b, c) >= 0:
            self.frames.add(a, b, c)
        elif code == ("performance", "frame-bucket") and a >= 0 and b >= 0:
            if a in self.frame_buckets or len(self.frame_buckets) < MAX_KEYS:
                self.frame_buckets[a] += b
        elif code == ("performance", "research-update") and min(a, b, c) >= 0:
            self.overhead.add(a, b, c)
        elif code == ("performance", "memory") and a >= 0:
            self.mem_peak = max(a, self.mem_peak or 0)
        elif code == ("network", "role") and tag in {"offline", "host", "server", "guest", "pending"}:
            self.latest_role = tag
        elif code == ("network", "proof-rtt") and a >= 0:
            self.proof_rtt.add(1, a, a)
        elif code in (("network", "protocol-send"), ("network", "protocol-receive")) and a >= 0:
            self.protocol_bytes[code[1]] += a
            protocol = tag if tag in {"probe", "proof", "result"} else "other"
            self.protocol_events[code[1], protocol] += 1
        elif code == ("compatibility", "approval"):
            outcome = tag if tag in {"malformed", "accepted", "inventory", "denied", "pending"} else "other"
            self.approval_events[outcome] += 1
        elif code == ("compatibility", "drift"):
            role = tag if tag in {"host", "guest"} else "other"
            self.drift_events[role] += 1
        elif code[0] == "lifecycle" and code[1] in LIFECYCLE_TARGETS and a >= 0:
            self.lifecycle_totals[code[1]] += a
        elif code == ("capture", "plugin") and VERSION.fullmatch(tag):
            self.plugin_version = tag
        elif row["kind"] == "hook_status" and tag in {"installed", "missing", "failed"}:
            if row["target"] in self.hook_status or len(self.hook_status) < MAX_KEYS:
                self.hook_status[row["target"]] = tag
        elif code == ("hook_health", "gameplay") and min(a, b, c) >= 0:
            self.hook_loss.update({"rate_limited": a, "observer_errors": b, "snapshots_omitted": c})
        elif code == ("inventory", "manifest"):
            self.inventory = Inventory(row["id"], a, b == 1, tag)
        elif row["kind"] == "inventory":
            if self.inventory is not None and self.inventory.capture_id == row["id"]:
                self.inventory.record(row)

    def record_operation(self, row):
        # Kept separate from event occurrence counts. Hook timings are inclusive.
        if row["kind"] != "operation":
            return
        name = row["target"]
        if name not in self.operations and len(self.operations) < MAX_KEYS:
            self.operations[name] = (Timing(), Counter(), Counter())
        if name not in self.operations:
            self.operation_omissions += 1
            return
        timing, outcomes, roles = self.operations[name]
        elapsed = row["a"]
        if elapsed >= 0:
            timing.add(1, elapsed, elapsed)
        # Runtime labels have a finite vocabulary. Preserve unknown kinds under one count.
        known = {"completed", "exception", "suppressed"}
        outcomes[row["tag"] if row["tag"] in known else "other"] += 1
        roles[{1: "client", 2: "server", 3: "host"}.get(row["b"], "offline-or-unknown")] += 1

    def report(self):
        inventory = self.inventory
        return {
            "events": [
                {"kind": kind, "target": target, "count": count}
                for (kind, target), count in sorted(self.event_counts.items())
            ],
            "events_omitted_from_counts": self.omitted_keys,
            "frame_time": self.frames.report(),
            "frame_buckets": [
                {"upper_bound_us": upper or None, "count": count}
                for upper, count in sorted(self.frame_buckets.items(), key=lambda entry: (entry[0] == 0, entry[0]))
            ],
            "research_update_time": self.overhead.report(),
            "managed_heap_high_sample_bytes": self.mem_peak,
            "compatibility_proof_rtt": self.proof_rtt.report(),
            "compatibility_message_bytes": dict(self.protocol_bytes),
            "compatibility_message_counts": [
                {"direction": direction, "message": protocol, "count": count}
                for (direction, protocol), count in sorted(self.protocol_events.items())
            ],
            "approval_counts": dict(self.approval_events),
            "drift_reports": dict(self.drift_events),
            "lifecycle_totals": dict(self.lifecycle_totals),
            "hook_status": self.hook_status,
            "hook_loss": dict(self.hook_loss),
            "plugin_version": self.plugin_version,
            "latest_network_role": self.latest_role,
            "operations": {
                name: {"inclusive_time": timing.report(), "outcomes": dict(outcomes), "roles": dict(roles)}
                for name, (timing, outcomes, roles) in sorted(self.operations.items())
            },
            "operation_summaries_omitted": self.operation_omissions,
            "correlation": {
                "retained_ids": len(self.ids),
                "unresolved_parent_ids": len(self.parents - self.ids.keys()),
                "self_parent_events": self.self_parents,
                "omitted_observations": self.correlation_omissions,
            },
            "latest_inventory": None if inventory is None else {
                "complete": inventory.complete,
                "role": inventory.role or None,
                "expected_dll_rows": inventory.expected,
                "observed_dll_rows": len(inventory.dll),
                "observed_settings_rows": len(inventory.settings),
                "observed_version_rows": len(inventory.versions),
            },
            "timeline": list(self.timeline),
        }


def read_trace(stream, timeline_limit=100):
    return read_trace_parts((stream,), timeline_limit)


def trace_parts(path):
    """Find the files for a named capture, in the recorder's publication order."""
    capture = CAPTURE_NAME.fullmatch(path.name)
    if capture is None:
        if re.fullmatch(r"research-[a-f0-9]{32}\.part[0-9]+\.jsonl", path.name):
            raise TraceError("pass the first capture file to replay all its parts")
        return (path,), None

    prefix = path.stem + ".part"
    suffix = ".jsonl"
    parts = {1: path}
    with os.scandir(path.parent) as entries:
        for entry in entries:
            if not entry.name.startswith(prefix) or not entry.name.endswith(suffix):
                continue
            number = entry.name[len(prefix):-len(suffix)]
            if not PART_NUMBER.fullmatch(number) or int(number) < 2:
                raise TraceError("capture has an invalid part number")
            parts[int(number)] = path.with_name(entry.name)
    if len(parts) != max(parts):
        raise TraceError("capture is missing one or more recording parts")
    return tuple(parts[number] for number in range(1, len(parts) + 1)), capture.group(1)


def trace_streams(parts):
    """Open one regular file at a time and keep its descriptor through the read."""
    flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
    flags |= getattr(os, "O_BINARY", 0)
    for number, path in enumerate(parts, 1):
        original = path.lstat()
        if not stat.S_ISREG(original.st_mode):
            raise TraceError(f"capture part {number} is not a regular file")
        with os.fdopen(os.open(path, flags), "rb") as stream:
            opened = os.fstat(stream.fileno())
            if not stat.S_ISREG(opened.st_mode) or not os.path.samestat(original, opened):
                raise TraceError(f"capture part {number} changed while it was opened")
            if opened.st_size > MAX_CAPTURE_BYTES:
                raise TraceError(f"capture part {number} exceeds the per-file replay limit")
            yield stream


def read_trace_path(path, timeline_limit=100):
    parts, expected_session = trace_parts(path)
    with closing(trace_streams(parts)) as streams:
        return read_trace_parts(streams, timeline_limit, expected_session)


def read_trace_parts(streams, timeline_limit=100, expected_session=None):
    analysis = Analysis(timeline_limit)
    start = footer = None
    previous_time = 0
    partial_tail = False
    regular = 0
    bytes_read = 0
    part_count = number = part_bytes = 0
    for part_count, stream in enumerate(streams, 1):
        if part_count > 1 and (partial_tail or part_bytes == 0):
            raise TraceError(f"capture part {part_count - 1} ends before a complete row")
        if footer is not None:
            raise TraceError(f"capture part {part_count} follows the recorder summary")
        part_bytes = 0
        while line := stream.readline(MAX_LINE + 1):
            number += 1
            bytes_read += len(line)
            part_bytes += len(line)
            if (
                number > MAX_ROWS or len(line) > MAX_LINE
                or part_bytes > MAX_CAPTURE_BYTES or bytes_read > MAX_SESSION_BYTES
            ):
                raise TraceError(f"row {number} exceeds replay limits")
            if footer is not None:
                raise TraceError(f"row {number} follows the recorder summary")
            if not line.endswith(b"\n"):
                partial_tail = True
                break
            row = parse_row(line, number)
            if row["seq"] != number or row["us"] < previous_time:
                raise TraceError(f"row {number} breaks sequence or monotonic time")
            previous_time = row["us"]
            if start is None:
                if row["kind"] != "recorder" or row["target"] != "start" or row["us"] != 0:
                    raise TraceError("missing recorder start row")
                if expected_session is not None and row["session"] != expected_session:
                    raise TraceError("the first row does not match the named capture session")
                start = row
                continue
            if row["session"] != start["session"]:
                raise TraceError(f"row {number} changes capture session")
            if row["kind"] == "recorder":
                if row["target"] != "summary" or row["tag"] not in {"closed", "file-cap", "directory-cap"}:
                    raise TraceError(f"row {number} has an invalid recorder control")
                if row["c"] != regular or row["a"] < regular or row["b"] < row["a"] - regular:
                    raise TraceError(f"row {number} has inconsistent recorder counters")
                footer = row
                continue
            regular += 1
            analysis.record(row)
    if start is None:
        raise TraceError("missing recorder start row")
    return analysis, {
        "status": footer["tag"] if footer else "open-or-interrupted",
        "part_count": part_count,
        "regular_rows": regular,
        "accepted": footer["a"] if footer else None,
        "dropped": footer["b"] if footer else None,
        "partial_final_line": partial_tail,
        "duration_us": previous_time,
    }


def compare_inventory(host, guest):
    if not host or not guest or not host.complete or not guest.complete:
        return {"status": "insufficient-inventory"}
    common = host.dll.keys() & guest.dll.keys()
    both_settings = host.settings.keys() & guest.settings.keys() & common
    return {
        "status": "compared-latest-local-snapshots",
        "host_only": sorted(host.dll.keys() - guest.dll.keys()),
        "guest_only": sorted(guest.dll.keys() - host.dll.keys()),
        "dll_hash_mismatch": sorted(mod for mod in common if host.dll[mod] != guest.dll[mod]),
        "settings_digest_mismatch": sorted(mod for mod in both_settings if host.settings[mod] != guest.settings[mod]),
        "settings_digest_unavailable": sorted(common - both_settings),
        "version_mismatch": sorted(
            mod for mod in host.versions.keys() & guest.versions.keys() & common
            if host.versions[mod] != guest.versions[mod]
        ),
    }


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("trace", type=Path, help="first recording file, or the first host file when comparing")
    parser.add_argument("--guest", type=Path, help="first guest recording file for a comparison")
    parser.add_argument("--timeline", type=int, default=100, help="number of most recent ordered events to include")
    args = parser.parse_args(argv)
    if not 0 <= args.timeline <= MAX_TRACKED_IDS:
        parser.error(f"--timeline must be between 0 and {MAX_TRACKED_IDS}")
    try:
        host, integrity = read_trace_path(args.trace, args.timeline)
        report = {"trace": {"integrity": integrity, **host.report()}}
        if args.guest:
            guest, integrity = read_trace_path(args.guest, args.timeline)
            report["guest"] = {"integrity": integrity, **guest.report()}
            report["comparison"] = compare_inventory(host.inventory, guest.inventory)
            report["comparison"]["observed_roles"] = {
                "trace": host.latest_role, "guest": guest.latest_role,
            }
        print(json.dumps(report, indent=2, sort_keys=True))
    except TraceError as exc:
        print(f"Research replay: {exc}", file=sys.stderr)
        return 1
    except OSError:
        print("Research replay could not read a capture.", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
