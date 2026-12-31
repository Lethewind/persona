from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "src"))

from rsi_collect.service import PREVIEW, Service
from rsi_collect.wire import RpcError


class OnCallTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        env = patch.dict(os.environ, PERSONA_EXTENSION_DATA=str(self.root))
        env.start()
        self.addCleanup(env.stop)
        manifest = json.loads((ROOT / "persona-extension.json").read_text())
        self.config = {k: field["default"] for k, field in manifest["configuration"]["properties"].items()}
        self.config.update(case_store_dir=str(self.root / "source"), chat_ids=["oc_example"],
                           target=str(self.root / "target"), oncall_auto=True, schedule="manual")

    def create(self, run="run_one", chat="oc_example", kind="group"):
        event = "case_first/" + run
        directory = self.root / "source" / "cases" / ("oncall-" + hashlib.sha256(event.encode()).hexdigest())
        directory.mkdir(parents=True)
        meta = dict(format="feishu-oncall/v1", case_id="case_first", issue_id="case_first",
                    run_id=run, event_key=event, chat_id=chat, chat_type=kind,
                    updated_at=datetime.now(timezone.utc).isoformat(), status="completed")
        (directory / "meta.json").write_text(json.dumps(meta))
        (directory / "messages.jsonl").write_text('{"text":"password=hidden-value"}\n')
        (directory / "actions.jsonl").write_text('{"executor":"main","duration_ms":17}\n')
        return directory

    def test_rounds_and_destination_scoped_receipts(self):
        self.create()
        self.create("run_two")
        self.create("run_three", "oc_disallowed")
        self.create("run_four", kind="p2p")
        collector = Service(self.config, self.fail)
        collector.start()
        self.assertIsNone(collector.worker)
        preview = json.loads(collector.preview({"name": PREVIEW})["text"])
        self.assertEqual(preview["bundles"], 2)
        self.assertFalse(preview["checks"]["write_verified"])
        self.assertFalse(collector.receipts.exists())
        self.assertFalse((self.root / "target").exists())
        self.assertEqual(collector.run(publish=True), {"bundles": 2})
        meta = []
        for bundle in (self.root / "target").iterdir():
            meta.append(json.loads((bundle / "meta.json").read_text()))
            data = "".join(p.read_text() for p in bundle.iterdir())
            for value in ("oc_example", "run_one", "case_first", "hidden-value"):
                self.assertNotIn(value, data)
        self.assertEqual(len({m["issue_id"] for m in meta}), 1)
        self.assertEqual(len({m["run_id"] for m in meta}), 2)
        restarted = Service(self.config, self.fail)
        counts = json.loads(restarted.preview({"name": PREVIEW})["text"])["oncall"]
        self.assertEqual(counts, {"pending": 0, "acknowledged": 2})
        self.assertEqual(restarted.run(publish=True), {"bundles": 0})
        self.config["target"] = str(self.root / "second")
        self.assertEqual(Service(self.config, self.fail).run(publish=False), {"bundles": 2})

    def test_failure_retry_and_immediate_scope(self):
        self.create()
        other = self.root / "source" / "drops" / "other"
        other.mkdir(parents=True)
        (other / "meta.json").write_text(json.dumps(dict(chat_id="oc_example", chat_type="group",
                                                         updated_at=datetime.now(timezone.utc).isoformat())))
        (other / "messages.jsonl").write_text('{"text":"other"}')
        self.config.update(schedule="hourly", target="tos://example-archive/traces/", bucket_uploader="/test/upload")
        collector = Service(self.config, self.fail)
        self.assertTrue(collector.immediate)
        keys = []

        def simulate(folder, key):
            keys.append(key)
            self.assertNotIn("hidden-value", (folder / "messages.jsonl").read_text())
            if len(keys) == 1:
                raise ValueError("failed upload")

        collector.transport.put = simulate
        with self.assertRaises(RpcError):
            collector.run(publish=True, rounds_only=True)
        self.assertEqual(collector.run(publish=False), {"bundles": 2})
        self.assertEqual(collector.run(publish=True, rounds_only=True), {"bundles": 1})
        self.assertEqual(collector.run(publish=True, rounds_only=True), {"bundles": 0})
        self.assertEqual(collector.run(publish=False), {"bundles": 1})
        self.assertEqual(keys, [keys[0], keys[0]])

    def test_missing_or_linked_files_do_not_create_receipts(self):
        folder = self.create()
        path = folder / "actions.jsonl"
        path.unlink()
        collector = Service(self.config, self.fail)
        with self.assertRaises(RpcError):
            collector.run(publish=True)
        path.symlink_to(folder / "messages.jsonl")
        with self.assertRaises(RpcError):
            collector.run(publish=True)
        self.assertFalse(collector.receipts.exists())
        self.assertFalse((self.root / "target").exists())
