#!/usr/bin/env python3
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "test"))
import fake_exe  # noqa: E402
import file_modes  # noqa: E402
spec = importlib.util.spec_from_file_location("traffic_report", HERE / "hub_traffic_report.py")
report = importlib.util.module_from_spec(spec)
spec.loader.exec_module(report)


class TrafficReportTests(unittest.TestCase):
    def test_platform_surface_and_window(self):
        start, end = report.timestamp("2026-01-01T00:00:00Z"), report.timestamp("2026-01-02T00:00:00Z")
        events = []
        for platform, source, count in (("ios", "app", 80), ("ios", "widget", 30), ("ios", "liveactivity", 20), ("android", "app", 5), ("web", "app", 9)):
            message = 'traffic minute=2026-01-01T01:00:00Z identity=0123456789abcdef platform=%s source=%s platform_basis=user-agent source_basis=user-agent route="GET /api/v1/todos" event=http action=started count=%d body_bytes=0 max_body_bytes=0 elapsed_ms=0' % (platform, source, count)
            events.append(json.dumps({"MESSAGE": message}))
        totals, target = report.aggregate(report.rows(events, start, end))
        self.assertIsNone(target)
        data = totals.report()
        self.assertEqual(sum(row["count"] for row in data["hourly"]), 144)
        self.assertEqual(len(data["hourly"]), 5)
        self.assertEqual(data["untagged_bucket_rows"], 0)
        self.assertEqual(data["unknown_platform_requests"], 0)
        self.assertEqual(list(report.rows(events, end, report.timestamp("2026-01-03T00:00:00Z"))), [])

    def test_harmony_requests_stay_separate_from_unknown_platforms(self):
        start, end = report.timestamp("2026-01-01T00:00:00Z"), report.timestamp("2026-01-02T00:00:00Z")
        identity, other = "0123456789abcdef", "fedcba9876543210"
        events = [
            json.dumps({"MESSAGE": f"traffic minute=2026-01-01T01:00:00Z identity={device} platform={platform} "
                        "source=app platform_basis=client-header source_basis=source-header route=unmatched "
                        f"event=http action=started count={count} body_bytes=0 max_body_bytes=0 elapsed_ms=0"})
            for device, platform, count in ((identity, "harmony", 7), (other, "android", 3), (other, "private", 2))
        ]
        totals, target = report.aggregate(report.rows(events, start, end), identity)
        for scope, expected in ((totals, {"android": 3, "harmony": 7, "unknown": 2}), (target, {"harmony": 7})):
            data = scope.report()
            self.assertEqual({row["platform"]: row["count"] for row in data["hourly"]}, expected)
            self.assertEqual(data["unknown_platform_requests"], expected.get("unknown", 0))
            for value in (identity, other, "private"):
                self.assertNotIn(value, json.dumps(data))

    def test_journal_skips_valid_json_that_is_not_a_record(self):
        start = report.timestamp("2026-01-01T00:00:00Z")
        end = report.timestamp("2026-01-02T00:00:00Z")
        message = ('traffic minute=2026-01-01T01:00:00Z route=unmatched event=http '
                   'action=started count=4 body_bytes=8 max_body_bytes=4 elapsed_ms=16')
        record = json.dumps({"MESSAGE": message})
        lines = [record, "null", "[]", "42", json.dumps(message), record]
        totals, _ = report.aggregate(report.rows(lines, start, end))
        data = totals.report()
        self.assertEqual([(row["count"], row["body_bytes"]) for row in data["hourly"]], [(8, 16)])

    def test_live_journal_deadline_interrupts_an_unfinished_line(self):
        start = report.timestamp("2026-01-01T00:00:00Z")
        end = report.timestamp("2026-01-02T00:00:00Z")
        command = [sys.executable, "-c", "import threading; print('{', end='', flush=True); threading.Event().wait(5)"]
        with self.assertRaises(subprocess.TimeoutExpired):
            report.aggregate_journal(command, start, end, None, timeout=0.3)

    def test_connection_overlap_and_redaction(self):
        start, end = report.timestamp("2026-01-01T00:00:00Z"), report.timestamp("2026-01-02T00:00:00Z")
        sessions = [{"identity": "0123456789abcdef", "start": "2025-12-31T23:30:00Z", "end": "2026-01-01T00:30:00Z", "reason": "private-note", "heartbeat_interval": "private-token"},
                    {"identity": "0123456789abcdef", "start": "2026-01-01T01:00:00Z", "end": "2026-01-01T01:01:00Z", "reason": "closed", "heartbeat_interval": 20}]
        data = report.connection_report(sessions, start, end)
        self.assertEqual(sum(h["connected_seconds"] for h in data["hourly"]), 1860)
        self.assertEqual(data["mean_completed_in_window_seconds"], 60)
        self.assertNotIn("private", json.dumps(data))

    def test_close_at_adjacent_window_boundary_is_counted_once(self):
        start = report.timestamp("2026-01-01T00:00:00Z")
        boundary = report.timestamp("2026-01-02T00:00:00Z")
        end = report.timestamp("2026-01-03T00:00:00Z")
        sessions = [{"identity": "0123456789abcdef", "start": "2026-01-01T23:59:00Z",
                     "end": "2026-01-02T00:00:00Z", "reason": "closed", "heartbeat_interval": 20}]
        previous = report.connection_report(sessions, start, boundary)
        following = report.connection_report(sessions, boundary, end)
        self.assertEqual(previous["hourly"], [{"hour": "2026-01-01T23:00:00Z", "opens": 1, "closes": 0,
                                              "connected_seconds": 60, "reasons": {}}])
        self.assertEqual(following["hourly"], [{"hour": "2026-01-02T00:00:00Z", "opens": 0, "closes": 1,
                                               "connected_seconds": 0, "reasons": {"closed": 1}}])
        self.assertEqual(previous["heartbeat_intervals"], {"20": 1})
        self.assertEqual(following["heartbeat_intervals"], {})
        self.assertEqual(following["completed_in_window_count"], 0)
        self.assertIsNone(following["mean_completed_in_window_seconds"])

    def test_connection_seconds_split_only_overlapping_utc_hours(self):
        start = report.timestamp("2026-01-01T12:59:55Z")
        end = report.timestamp("2026-01-31T14:30:00Z")
        sessions = [
            {"start": "2026-01-01T13:59:50+01:00", "end": "2026-01-01T14:00:20+01:00"},
            {"start": "2026-01-31T13:59:45Z", "end": None},
        ]
        data = report.connection_report(sessions, start, end)
        self.assertEqual([(row["hour"], row["connected_seconds"]) for row in data["hourly"]], [
            ("2026-01-01T12:00:00Z", 5),
            ("2026-01-01T13:00:00Z", 20),
            ("2026-01-31T13:00:00Z", 15),
            ("2026-01-31T14:00:00Z", 1800),
        ])

    def test_boundary_close_preserves_other_window_and_identity_rules(self):
        start, end = report.timestamp("2026-01-02T00:00:00Z"), report.timestamp("2026-01-03T00:00:00Z")
        sessions = [{"identity": "0123456789abcdef", "start": "2026-01-01T23:00:00Z",
                     "end": "2026-01-01T23:59:59Z", "heartbeat_interval": 10},
                    {"identity": "0123456789abcdef", "start": "2026-01-01T23:59:00Z",
                     "end": "2026-01-02T00:00:00Z", "reason": "private-note", "heartbeat_interval": 20},
                    {"identity": "0123456789abcdef", "start": "2026-01-02T00:00:00Z",
                     "end": "2026-01-02T00:00:30Z", "reason": "closed", "heartbeat_interval": 30},
                    {"identity": "0123456789abcdef", "start": "2026-01-01T23:59:00Z",
                     "end": None, "heartbeat_interval": 40},
                    {"identity": "0123456789abcdef", "start": "2026-01-03T00:00:00Z",
                     "end": None, "heartbeat_interval": 50}]
        data = report.connection_report(sessions, start, end)
        self.assertEqual(sum(h["opens"] for h in data["hourly"]), 1)
        self.assertEqual(sum(h["closes"] for h in data["hourly"]), 2)
        self.assertEqual(sum(h["connected_seconds"] for h in data["hourly"]), 86430)
        self.assertEqual(data["hourly"][0]["reasons"], {"unknown": 1, "closed": 1})
        self.assertEqual(data["heartbeat_intervals"], {"30": 1, "40": 1})
        self.assertEqual((data["completed_in_window_count"], data["mean_completed_in_window_seconds"]), (1, 30))
        self.assertNotIn("private", json.dumps(data))
        self.assertEqual(report.connection_report(sessions, start, end, "fedcba9876543210")["hourly"], [])

    def test_read_only_query_includes_closes_at_window_start(self):
        start, end = report.timestamp("2026-01-02T00:00:00Z"), report.timestamp("2026-01-03T00:00:00Z")
        args = SimpleNamespace(connections_file=None, container="test-postgres")
        with patch.object(report.subprocess, "run", return_value=SimpleNamespace(returncode=0, stdout="BEGIN\n[]\nCOMMIT\n")) as run:
            self.assertEqual(report.read_connections(args, start, end), [])
        run.assert_called_once()
        self.assertEqual(run.call_args.args[0][:4], ["docker", "exec", "-i", "test-postgres"])
        sql = run.call_args.kwargs["input"]
        self.assertIn("BEGIN READ ONLY; SET LOCAL statement_timeout='15s';", sql)
        self.assertIn("connected_at < '2026-01-03T00:00:00Z'", sql)
        self.assertIn("disconnected_at IS NULL OR disconnected_at >= '2026-01-02T00:00:00Z'", sql)
        self.assertEqual(run.call_args.kwargs["timeout"], 30)

    def empty_export(self, root):
        (root / "journal.jsonl").write_text("")
        (root / "connections.json").write_text("[]")
        return [str(HERE / "hub_traffic_report.py"), "--since", "2026-01-01T00:00:00Z", "--until", "2026-01-02T00:00:00Z",
                "--journal-file", str(root / "journal.jsonl"), "--connections-file", str(root / "connections.json"),
                "--output", str(root / "out.json")]

    def test_failed_write_leaves_the_output_available_for_retry(self):
        def fail_after_prefix(data, stream, **kwargs):
            stream.write("{")
            raise OSError("write failed")

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with patch.object(sys, "argv", self.empty_export(root)):
                inputs = set(root.iterdir())
                with patch.object(report.json, "dump", fail_after_prefix), self.assertRaisesRegex(OSError, "write failed"):
                    report.main()
                self.assertEqual(set(root.iterdir()), inputs)
                with patch("builtins.print"):
                    report.main()
                output = root / "out.json"
                self.assertEqual(set(root.iterdir()), inputs | {output})
                self.assertTrue(json.loads(output.read_text())["full_day"])
                file_modes.assert_mode(self, output, 0o600)

    def test_concurrent_report_is_never_replaced(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            output = root / "out.json"
            dump = json.dump

            def publish_during_write(data, stream, **kwargs):
                output.write_text("other report")
                dump(data, stream, **kwargs)

            with patch.object(sys, "argv", self.empty_export(root)):
                inputs = set(root.iterdir())
                with patch.object(report.json, "dump", publish_during_write), self.assertRaises(FileExistsError):
                    report.main()
                self.assertEqual(output.read_text(), "other report")
                self.assertEqual(set(root.iterdir()), inputs | {output})

    def test_cli_and_refuses_overwrite(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            command = [sys.executable, "-I", *self.empty_export(root)]
            run = subprocess.run(command, text=True, capture_output=True, timeout=10)
            self.assertEqual(run.returncode, 0, run.stderr)
            self.assertTrue(json.loads((root / "out.json").read_text())["full_day"])
            again = subprocess.run(command, text=True, capture_output=True, timeout=10)
            self.assertNotEqual(again.returncode, 0)
            self.assertIn("VERDICT: FAILED", again.stderr)

    def test_cli_reports_all_and_target_totals_from_the_same_export(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            identity = "0123456789abcdef"
            (root / "identity.json").write_text(json.dumps({"identity": identity}))
            (root / "connections.json").write_text("[]")
            events = ("null", *(
                json.dumps({"MESSAGE": f"traffic minute=2026-01-01T01:00:00Z identity={device} "
                            "route=unmatched event=http action=started "
                            f"count={count} body_bytes={size} max_body_bytes={size} elapsed_ms={count}"})
                for device, count, size in ((identity, 2, 8), ("fedcba9876543210", 3, 12), (identity, 4, 9))
            ))
            broken = events[1].encode().replace(b"count=2", b"count=100 note=\xff")
            lines = [events[0].encode(), events[1].encode(), broken, *(event.encode() for event in events[2:])]
            (root / "journal.jsonl").write_bytes(b"\n".join(lines) + b"\n")
            command = [sys.executable, "-I", str(HERE / "hub_traffic_report.py"),
                       "--since", "2026-01-01T00:00:00Z", "--until", "2026-01-02T00:00:00Z",
                       "--journal-file", str(root / "journal.jsonl"), "--connections-file", str(root / "connections.json"),
                       "--identity-file", str(root / "identity.json"), "--output", str(root / "out.json")]
            run = subprocess.run(command, text=True, capture_output=True, timeout=10)
            self.assertEqual(run.returncode, 0, run.stderr)
            self.assertIn("bucket_rows=3", run.stdout)
            output = (root / "out.json").read_text()
            self.assertNotIn(identity, output)
            data = json.loads(output)
            for scope, expected in (("all_clients", (9, 29, 12, 3)), ("target", (6, 17, 9, 2))):
                totals = data[scope]
                self.assertEqual(len(totals["hourly"]), 1)
                row = totals["hourly"][0]
                self.assertEqual((row["count"], row["body_bytes"], row["max_body_bytes"], totals["untagged_bucket_rows"]),
                                 expected)
                self.assertEqual(totals["unknown_platform_requests"], expected[0])

            # Exercise the same bytes through the live command, including the broken line.
            fake_exe.write(root / "journalctl", '#!/bin/sh\ncat "$JOURNAL"\nexit "$STATUS"\n', mode=0o700)
            env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"], JOURNAL=str(root / "journal.jsonl"))
            index = command.index("--journal-file")
            command[index:index + 2] = ["--unit", "test.service"]
            for status in ("0", "7"):
                with self.subTest(status=status):
                    destination = root / f"live-{status}.json"
                    command[-1] = str(destination)
                    run = subprocess.run(command, env=dict(env, STATUS=status), text=True, capture_output=True, timeout=10)
                    self.assertNotIn(identity, run.stdout + run.stderr)
                    if status == "0":
                        self.assertEqual(run.returncode, 0, run.stderr)
                        self.assertEqual(destination.read_text(), output)
                    else:
                        self.assertNotEqual(run.returncode, 0)
                        self.assertIn("VERDICT: FAILED", run.stderr)
                        self.assertFalse(destination.exists())


if __name__ == "__main__":
    unittest.main()
