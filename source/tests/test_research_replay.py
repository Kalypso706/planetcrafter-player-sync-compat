import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from research_replay import TraceError, compare_inventory, read_trace, read_trace_path


def capture(events, *, dropped=0, disposition="closed", with_footer=True):
    start = {"kind": "recorder", "target": "start"}
    footer = {
        "kind": "recorder", "target": "summary", "a": len(events),
        "b": dropped, "c": len(events), "tag": disposition,
    }
    rows = [start, *events, *([footer] if with_footer else [])]
    return b"".join(
        json.dumps({
            "v": 1, "session": "1" * 32, "seq": i + 1, "us": i * 50,
            "kind": "", "target": "", "id": 0, "parent": 0, "a": 0, "b": 0, "c": 0, "tag": "",
            **row,
        }).encode("ascii") + b"\n"
        for i, row in enumerate(rows)
    )


def inventory(mods, settings=None, *, with_end=True):
    settings = settings or {}
    events = [{"kind": "inventory", "target": "manifest", "id": 1, "a": len(mods), "b": 1}]
    for target, value in mods.items():
        events.append({"kind": "inventory", "target": target, "id": 1, "b": 1, "tag": value * 64})
    for target, value in settings.items():
        events.append({"kind": "inventory", "target": target, "id": 1, "b": 2, "tag": value * 64})
    if with_end:
        events.append({"kind": "inventory", "target": "manifest-end", "id": 1, "a": len(mods), "b": len(settings)})
    return events


class ResearchReplayTests(unittest.TestCase):
    def test_nested_operations_aggregate_after_parent_completes(self):
        stream = capture([
            {"kind": "operation", "target": "Inner", "id": 2, "parent": 1, "a": 7, "b": 3, "tag": "completed"},
            {"kind": "operation", "target": "Outer", "id": 1, "a": 20, "b": 3, "tag": "completed"},
            {"kind": "operation", "target": "Inner", "id": 3, "a": 3, "b": 1, "tag": "suppressed"},
        ])
        result, integrity = read_trace(io.BytesIO(stream), 2)
        output = result.report()
        self.assertEqual(integrity["status"], "closed")
        self.assertEqual([row["seq"] for row in output["timeline"]], [3, 4])
        self.assertEqual(output["correlation"]["unresolved_parent_ids"], 0)
        self.assertEqual(output["operations"]["Inner"], {
            "inclusive_time": {"count": 2, "total_us": 10, "max_us": 7, "mean_us": 5.0},
            "outcomes": {"completed": 1, "suppressed": 1}, "roles": {"host": 1, "client": 1},
        })

    def test_performance_and_protocol_statistics(self):
        stream = capture([
            {"kind": "performance", "target": "frame-window", "a": 3, "b": 56_000, "c": 22_000},
            {"kind": "performance", "target": "frame-bucket", "a": 20_000, "b": 2},
            {"kind": "performance", "target": "frame-bucket", "a": 0, "b": 1},
            {"kind": "performance", "target": "research-update", "a": 3, "b": 36, "c": 20},
            {"kind": "network", "target": "proof-rtt", "a": 500, "tag": "matched"},
            {"kind": "network", "target": "protocol-send", "a": 130, "tag": "probe"},
        ])
        output = read_trace(io.BytesIO(stream), 0)[0].report()
        self.assertEqual(output["timeline"], [])
        self.assertEqual(output["frame_time"]["mean_us"], 18_666.67)
        self.assertEqual(output["frame_buckets"], [
            {"upper_bound_us": 20_000, "count": 2}, {"upper_bound_us": None, "count": 1},
        ])
        self.assertEqual(output["research_update_time"]["max_us"], 20)
        self.assertEqual(output["compatibility_proof_rtt"]["mean_us"], 500)
        self.assertEqual(output["compatibility_message_bytes"], {"protocol-send": 130})
        self.assertEqual(output["compatibility_message_counts"], [
            {"direction": "protocol-send", "message": "probe", "count": 1},
        ])

    def test_capture_loss_and_truncated_tail(self):
        events = [{"kind": "operation", "target": "Run", "id": 2, "parent": 1}]
        result, integrity = read_trace(io.BytesIO(capture(events, dropped=3, disposition="file-cap")))
        self.assertEqual(integrity["status"], "file-cap")
        self.assertEqual(integrity["dropped"], 3)
        self.assertEqual(result.report()["correlation"]["unresolved_parent_ids"], 1)
        result, integrity = read_trace(io.BytesIO(capture(events, with_footer=False) + b'{"x'))
        self.assertEqual(integrity["status"], "open-or-interrupted")
        self.assertIsNone(integrity["dropped"])
        self.assertTrue(integrity["partial_final_line"])
        self.assertEqual(integrity["regular_rows"], 1)
        self.assertEqual(integrity["part_count"], 1)

    def test_rejects_bad_rows_and_sequences(self):
        events = [{"kind": "operation", "target": "Run", "id": 1}]
        data = capture(events)
        for broken in (
            data.replace(b'"seq": 2', b'"seq": 8'),
            data.replace(b'"id": 1', b'"id": true'),
            data.replace(b'"id": 1', b'"id": 1, "id": 2'),
            data.replace(b'"Run"', b'"invalid token with spaces"'),
            data.replace(b'"c": 1', b'"c": 2'),
            data.replace(b'"us": 100', b'"us": 10'),
            data + b'extra row\n',
        ):
            with self.subTest(broken=broken), self.assertRaises(TraceError):
                read_trace(io.BytesIO(broken))

    def test_compare_uses_complete_verified_manifests(self):
        host = read_trace(io.BytesIO(capture(inventory(
            {"main": "a", "aux": "c", "host": "a"}, {"main": "0"},
        ))))[0].inventory
        guest = read_trace(io.BytesIO(capture(inventory(
            {"main": "b", "aux": "c", "guest": "a"}, {"main": "1"},
        ))))[0].inventory
        self.assertEqual(compare_inventory(host, guest), {
            "status": "compared-latest-local-snapshots", "host_only": ["host"], "guest_only": ["guest"],
            "dll_hash_mismatch": ["main"], "settings_digest_mismatch": ["main"],
            "settings_digest_unavailable": ["aux"], "version_mismatch": [],
        })
        truncated = read_trace(io.BytesIO(capture(inventory({"main": "a"}, with_end=False))))[0].inventory
        self.assertEqual(compare_inventory(host, truncated), {"status": "insufficient-inventory"})

    def test_compare_detects_dropped_inventory_rows_even_if_footer_is_closed(self):
        events = inventory({"mod": "a"}, {"mod": "b"})
        incomplete = events[:2] + events[3:]
        result, integrity = read_trace(io.BytesIO(capture(incomplete, dropped=1)))
        self.assertEqual(integrity["status"], "closed")
        self.assertFalse(result.inventory.complete)

    def test_compare_preserves_optional_version_rows(self):
        events = inventory({"mod": "a"})
        events.insert(-1, {"kind": "inventory", "target": "mod", "id": 1, "b": 3, "tag": "1.2.3"})
        host = read_trace(io.BytesIO(capture(events)))[0].inventory
        events[-2] = {**events[-2], "tag": "1.2.4"}
        guest = read_trace(io.BytesIO(capture(events)))[0].inventory
        self.assertTrue(host.complete)
        self.assertTrue(guest.complete)
        self.assertEqual(compare_inventory(host, guest)["version_mismatch"], ["mod"])

    def test_rotated_parts_are_one_session(self):
        rows = capture([
            {"kind": "operation", "target": "Child", "id": 2, "parent": 1},
            {"kind": "lifecycle", "target": "tree-inactive", "a": 8},
            {"kind": "operation", "target": "Parent", "id": 1},
            {"kind": "lifecycle", "target": "tree-inactive", "a": 20},
            {"kind": "lifecycle", "target": "container-inactive", "a": 28},
        ], disposition="directory-cap", dropped=2).splitlines(keepends=True)
        with tempfile.TemporaryDirectory() as directory:
            primary = Path(directory, "research-" + "1" * 32 + ".jsonl")
            primary.write_bytes(b"".join(rows[:3]))
            primary.with_suffix(".part0003.jsonl").write_bytes(b"".join(rows[5:]))
            primary.with_suffix(".part0002.jsonl").write_bytes(b"".join(rows[3:5]))
            result, integrity = read_trace_path(primary)
        self.assertEqual(integrity, {
            "status": "directory-cap", "part_count": 3, "regular_rows": 5,
            "accepted": 5, "dropped": 2, "partial_final_line": False, "duration_us": 300,
        })
        output = result.report()
        self.assertEqual([row["seq"] for row in output["timeline"]], list(range(2, 7)))
        self.assertEqual(output["correlation"]["unresolved_parent_ids"], 0)
        self.assertEqual(output["lifecycle_totals"], {"tree-inactive": 28, "container-inactive": 28})

    def test_legacy_file_with_a_custom_name(self):
        with tempfile.TemporaryDirectory() as directory:
            legacy = Path(directory, "old-capture.jsonl")
            legacy.write_bytes(capture([]))
            _, integrity = read_trace_path(legacy)
        self.assertEqual(integrity["status"], "closed")
        self.assertEqual(integrity["part_count"], 1)

    def test_missing_part_and_direct_continuation_are_rejected(self):
        with tempfile.TemporaryDirectory() as directory:
            primary = Path(directory, "research-" + "1" * 32 + ".jsonl")
            later = primary.with_suffix(".part0003.jsonl")
            primary.write_bytes(capture([], with_footer=False))
            later.touch()
            with self.assertRaisesRegex(TraceError, "missing .* recording parts"):
                read_trace_path(primary)
            with self.assertRaisesRegex(TraceError, "first capture file"):
                read_trace_path(later)

    def test_interrupted_final_part_is_readable(self):
        with tempfile.TemporaryDirectory() as directory:
            primary = Path(directory, "research-" + "1" * 32 + ".jsonl")
            last = primary.with_suffix(".part0002.jsonl")
            start, event = capture([{"kind": "network", "target": "role"}],
                                   with_footer=False).splitlines(keepends=True)
            primary.write_bytes(start)
            for tail, regular, partial in ((b"", 0, False), (event + b'{"seq":', 1, True)):
                last.write_bytes(tail)
                with self.subTest(tail=tail):
                    _, integrity = read_trace_path(primary)
                    self.assertEqual(integrity["status"], "open-or-interrupted")
                    self.assertEqual(integrity["part_count"], 2)
                    self.assertEqual(integrity["regular_rows"], regular)
                    self.assertIs(integrity["partial_final_line"], partial)

    def test_rejects_a_broken_boundary(self):
        start, event, footer = capture([{"kind": "operation", "target": "Run"}]).splitlines(keepends=True)
        with tempfile.TemporaryDirectory() as directory:
            primary = Path(directory, "research-" + "1" * 32 + ".jsonl")
            later = primary.with_suffix(".part0002.jsonl")
            for first, second, message in (
                (start + event[:-1], footer, "ends before a complete row"),
                (start, footer, "breaks sequence"),
                (start, event.replace(b'"1' + b"1" * 31 + b'"', b'"' + b"2" * 32 + b'"') + footer,
                 "changes capture session"),
                (start + event + footer, b"", "follows the recorder summary"),
                (start, event.replace(b'"kind": "operation"', b'"kind": "recorder"')
                 .replace(b'"Run"', b'"start"') + footer, "invalid recorder control"),
            ):
                with self.subTest(message=message):
                    primary.write_bytes(first)
                    later.write_bytes(second)
                    with self.assertRaisesRegex(TraceError, message):
                        read_trace_path(primary)

    def test_capture_parts_cannot_be_symlinks(self):
        with tempfile.TemporaryDirectory() as directory:
            primary = Path(directory, "research-" + "1" * 32 + ".jsonl")
            real = Path(directory, "real.jsonl")
            primary.write_bytes(capture([], with_footer=False))
            real.touch()
            primary.with_suffix(".part0002.jsonl").symlink_to(real)
            with self.assertRaisesRegex(TraceError, "part 2 is not a regular file"):
                read_trace_path(primary)

    def test_capture_size_limits_are_independent(self):
        start, footer = capture([]).splitlines(keepends=True)
        with tempfile.TemporaryDirectory() as directory:
            primary = Path(directory, "research-" + "1" * 32 + ".jsonl")
            primary.write_bytes(start)
            primary.with_suffix(".part0002.jsonl").write_bytes(footer)
            with patch("research_replay.MAX_CAPTURE_BYTES", max(len(start), len(footer))):
                _, integrity = read_trace_path(primary)
                self.assertEqual(integrity["status"], "closed")
                with patch("research_replay.MAX_SESSION_BYTES", len(start) + len(footer) - 1):
                    with self.assertRaisesRegex(TraceError, "exceeds replay limits"):
                        read_trace_path(primary)
            with patch("research_replay.MAX_CAPTURE_BYTES", len(start) - 1):
                with self.assertRaisesRegex(TraceError, "per-file replay limit"):
                    read_trace_path(primary)


if __name__ == "__main__":
    unittest.main()
