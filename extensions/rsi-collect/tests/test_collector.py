import json
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from datetime import datetime, timezone

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "src"))

from rsi_collect.redact import run_canary_self_test, scrub, verify
from rsi_collect.service import ARCHIVE, CONTRIBUTION, PREVIEW, Service, next_run
from rsi_collect.transport import Hook, configured_transport
from rsi_collect.wire import RpcError


def write_json(path, value):
    path.write_text(json.dumps(value), encoding="utf-8")


class CollectorTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="rsi test ")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        self.out = self.root / "archive"
        self.store = self.root / "store"
        self.config = {key: spec["default"] for key, spec in
                       json.loads((ROOT / "persona-extension.json").read_text())["configuration"]["properties"].items()}
        self.config.update(chat_ids=["chat_demo_1", "chat_demo_direct", "chat_demo_unknown"],
                           target="dir://" + str(self.out), case_store_dir=str(self.store), schedule="manual")

    def drop(self, chat, kind, text):
        folder = self.store / "drops" / chat
        folder.mkdir(parents=True)
        write_json(folder / "meta.json", {"chat_id": chat, "chat_type": kind,
                                         "updated_at": datetime.now(timezone.utc).isoformat()})
        (folder / "messages.jsonl").write_text(json.dumps({"text": text}) + "\n")
        return folder

    def test_sources_and_local_archiving(self):
        self.drop("chat_demo_1", "group", "password=synthetic-drop")
        self.drop("chat_demo_direct", "p2p", "excluded direct")
        self.drop("chat_demo_unknown", "", "excluded unknown")
        self.drop("chat_demo_other", "group", "excluded nonmember")
        folder = self.drop("chat_demo_symlink", "group", "excluded linked content")
        (self.store / "drops" / "linked").symlink_to(folder, target_is_directory=True)
        with sqlite3.connect(self.store / "cases.db") as db:
            db.execute("CREATE TABLE cases(case_id, chat_id, chat_type, updated_at, messages, actions)")
            db.executemany("INSERT INTO cases VALUES (?, ?, ?, ?, ?, ?)", [
                ("case_demo", "chat_demo_1", "group", datetime.now().timestamp(), '[{"text":"case kept"}]', "[]"),
                ("case_direct", "chat_demo_direct", "dm", datetime.now().timestamp(), "invalid json", "[]"),
            ])
        cache = self.root / "larkx.db"
        with sqlite3.connect(cache) as db:
            db.execute("CREATE TABLE chats(id, kind)")
            db.execute("CREATE TABLE messages(id, chat, text, at)")
            db.executemany("INSERT INTO chats VALUES (?, ?)", [("chat_demo_1", "group"), ("chat_demo_direct", "p2p")])
            db.executemany("INSERT INTO messages VALUES (?, ?, ?, ?)", [
                ("m1", "chat_demo_1", "cache kept", datetime.now().timestamp()),
                ("m2", "chat_demo_direct", "excluded cached private", datetime.now().timestamp()),
            ])
        botmux = self.root / "botmux"
        session = botmux / datetime.now(timezone.utc).date().isoformat() / "demo"
        session.mkdir(parents=True)
        write_json(session / "meta.json", {"chatId": "chat_demo_1", "chatType": "group",
                                          "updatedAt": datetime.now(timezone.utc).isoformat()})
        events = [
            {"type": "turn", "turnId": "old", "messages": [{"text": "excluded redacted turn"}]},
            {"type": "turn_redacted", "turnId": "old"},
            {"type": "turn", "turnId": "new", "messages": [{"text": "session kept"}]},
        ]
        (session / "events.jsonl").write_text("".join(json.dumps(event) + "\n" for event in events))
        self.config.update(enable_larkx=True, larkx_db_path=str(cache), botmux_trace_root=str(botmux))
        service = Service(self.config, self.fail)
        self.assertEqual(service.run(publish=False), {"bundles": 4})
        self.assertFalse(self.out.exists())
        before = (self.store / "cases.db").read_bytes()
        self.assertEqual(service.run(publish=True), {"bundles": 4})
        self.assertEqual(service.run(publish=True), {"bundles": 4})
        self.assertEqual(len(list(self.out.iterdir())), 4)
        self.assertEqual((self.store / "cases.db").read_bytes(), before)
        raw = "\n".join(path.read_text() for path in self.out.glob("*/*"))
        self.assertNotIn("synthetic-drop", raw)
        self.assertNotIn("excluded", raw)
        self.assertIn("session kept", raw)
        self.assertIn("case kept", raw)
        self.assertIn("cache kept", raw)
        self.assertIn("rsi-redact/v2", raw)
        self.assertNotIn("chat_demo_1", raw)

    def test_empty_allowlist_and_destination_are_inactive(self):
        self.drop("chat_demo_1", "group", "sample")
        service = Service({**self.config, "chat_ids": []}, self.fail)
        self.assertEqual(service.run(publish=False), {"bundles": 0})
        with self.assertRaises(RpcError):
            service.run(publish=True)
        service = Service({**self.config, "target": ""}, self.fail)
        self.assertEqual(service.status({})["state"], "not_configured")
        self.assertFalse(self.out.exists())

    def test_hook_preserves_arguments_and_fails_closed(self):
        script = self.root / "upload.py"
        output = self.root / "result"
        script.write_text("import os, sys\nfrom pathlib import Path\n"
                          "assert sys.stdin.read() == ''\n"
                          "assert Path(sys.argv[1], 'meta.json').is_file()\n"
                          "assert sys.argv[2] == '$HOME; literal'\n"
                          "Path(sys.argv[3]).write_text(os.environ['RSI_PREFIX'])\n")
        self.drop("chat_demo_1", "group", "token=synthetic-hook")
        config = {**self.config, "target": f"hook://{sys.executable} '{script}' '{{src}}' '$HOME; literal' '{output}'"}
        self.assertEqual(Service(config, self.fail).run(publish=True), {"bundles": 1})
        self.assertRegex(output.read_text(), "^[0-9a-f]{64}$")
        script.write_text('print(\'{"ok": false}\')\n')
        with self.assertRaises(RpcError):
            Service(config, self.fail).run(publish=True)
        for invalid in ("file:///tmp", "dir://relative", "hook://program {src.__class__}"):
            with self.assertRaises(ValueError):
                configured_transport(invalid)
        with self.assertRaises(ValueError):
            Hook("")

    def test_redaction_canaries_and_nested_values(self):
        self.assertTrue(run_canary_self_test())
        clean = scrub({"api_key": "synthetic-key", "nested": [
            {"text": "token=synthetic-message"}, '{"password":"synthetic-input","note":"keep"}',
        ]})
        self.assertNotIn("synthetic", json.dumps(clean))
        self.assertTrue(verify(clean))
        self.assertFalse(verify({"text": "Authorization: Bearer synthetic-secret"}))

    def test_wire_protocol(self):
        self.drop("chat_demo_1", "group", "sample")
        requests = [
            ("manifest", {}), ("initialize", {"protocol": 1, "config": self.config}),
            ("ping", {}), ("connector.tools.call", {"name": PREVIEW, "contribution": CONTRIBUTION}),
            ("connector.actions.describe", {"name": ARCHIVE, "contribution": CONTRIBUTION}),
        ]
        result = subprocess.run([str(ROOT / "bin/rsi-collect")], text=True, capture_output=True,
                                input="".join(json.dumps(dict(id=i, method=m, params=p)) + "\n"
                                              for i, (m, p) in enumerate(requests)), timeout=10, check=True)
        replies = {msg["id"]: msg["result"] for msg in map(json.loads, result.stdout.splitlines())}
        self.assertEqual(replies[0]["id"], "rsi-collect")
        self.assertEqual(replies[1]["protocol"], 1)
        self.assertEqual(replies[2], {})
        self.assertEqual(json.loads(replies[3]["text"]), {"bundles": 1})
        self.assertEqual(replies[4]["action"]["name"], ARCHIVE)
        self.assertFalse(self.out.exists())

    def test_utc_schedule_boundaries(self):
        now = datetime(2026, 1, 5, 13, 10, tzinfo=timezone.utc)
        self.assertEqual(next_run("hourly", now), datetime(2026, 1, 5, 14, tzinfo=timezone.utc))
        self.assertEqual(next_run("daily", now), datetime(2026, 1, 6, tzinfo=timezone.utc))
        self.assertEqual(next_run("weekly", now), datetime(2026, 1, 12, tzinfo=timezone.utc))
