"""Schedule collection and verify redaction before staging or archiving."""

from datetime import datetime, timedelta, timezone
from contextlib import closing
import hashlib
import os
import shutil
import sqlite3
import json
from pathlib import Path
import re
import tempfile
import threading

from .redact import RULES_VERSION, run_canary_self_test, scrub, verify
from .sources import collect
from .transport import configured_transport
from .wire import RpcError

CONTRIBUTION = "rsicollect"
PREVIEW = CONTRIBUTION + "_preview"
ARCHIVE = CONTRIBUTION + "_archive"
SCHEDULES = {"hourly", "daily", "weekly", "manual"}


def next_run(schedule, now):
    hour = now.replace(minute=0, second=0, microsecond=0)
    if schedule == "hourly":
        return hour + timedelta(hours=1)
    day = hour.replace(hour=0)
    if schedule == "daily":
        return day + timedelta(days=1)
    return day + timedelta(days=7 - day.weekday())


def validate(config):
    strings = ("domain", "target", "bucket_uploader", "schedule", "case_store_dir", "botmux_trace_root", "larkx_db_path")
    if (any(not isinstance(config[key], str) or "\0" in config[key] for key in strings)
            or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,63}", config["domain"])
            or config["schedule"] not in SCHEDULES
            or type(config["lookback_days"]) is not int or not 1 <= config["lookback_days"] <= 365
            or type(config.get("oncall_auto", False)) is not bool
            or type(config["enable_larkx"]) is not bool
            or not isinstance(config["chat_ids"], list)
            or not all(isinstance(chat, str) and chat and chat == chat.strip() for chat in config["chat_ids"])):
        raise ValueError("Invalid collector settings")


def encoded(value):
    return json.dumps(value, sort_keys=True, ensure_ascii=True, allow_nan=False) + "\n"


def digest(value):
    return hashlib.sha256(value.encode()).hexdigest()


def stage(raw, domain):
    clean = scrub(raw)
    clean["chat_id"] = digest(raw["chat_id"])
    clean["event_id"] = digest(raw["event_id"])
    if raw["source"] == "feishu-oncall":
        for name in ("case_id", "issue_id", "run_id"):
            clean[name] = digest(raw[name])
    messages, actions = clean.pop("messages"), clean.pop("actions")
    meta = {**clean, "redaction": RULES_VERSION,
            "message_count": len(messages), "action_count": len(actions)}
    if not all(verify(part) for part in (meta, messages, actions)):
        raise ValueError("Redaction verification failed")
    meta["domain"] = domain
    files = {"meta.json": encoded(meta),
             "messages.jsonl": "".join(map(encoded, messages)),
             "actions.jsonl": "".join(map(encoded, actions))}
    key = digest(encoded(files))
    return key, files


class Service:
    def __init__(self, config, log):
        validate(config)
        self.config = config
        self.immediate = bool(config.get("oncall_auto") and config["case_store_dir"]
                              and config["schedule"] != "manual")
        data = os.environ.get("PERSONA_EXTENSION_DATA")
        self.receipts = Path(data) / "oncall-receipts.db" if data else None
        self.destination = digest(encoded([config["target"], config["bucket_uploader"]]))
        self.transport = configured_transport(config["target"], config["bucket_uploader"])
        self.log = log
        self.last_sync = None
        self.failed = False
        self.lock = threading.Lock()
        self.stop = threading.Event()
        self.worker = None
        self.ready = bool(self.transport and config["chat_ids"] and (
            config["case_store_dir"] or config["botmux_trace_root"]
            or (config["enable_larkx"] and config["larkx_db_path"])))
        self.methods = {
            "status": self.status,
            "tools.list": lambda _: {"tools": [tool(PREVIEW, "Count eligible sanitized bundles without writing them.")]},
            "tools.call": self.preview,
            "actions.list": lambda _: {"tools": [tool(ARCHIVE, "Archive sanitized troubleshooting bundles.")]},
            "actions.describe": self.describe,
            "actions.do": self.archive,
        }

    def start(self):
        if self.ready and self.config["schedule"] != "manual":
            self.worker = threading.Thread(target=self.schedule, daemon=True)
            self.worker.start()

    def close(self):
        self.stop.set()

    def schedule(self):
        due = next_run(self.config["schedule"], datetime.now(timezone.utc))
        while True:
            delay = max(0, (due - datetime.now(timezone.utc)).total_seconds())
            if self.stop.wait(min(delay, 60) if self.immediate else delay) or self.stop.is_set():
                return
            try:
                now = datetime.now(timezone.utc)
                if self.immediate and now < due:
                    self.run(publish=True, rounds_only=True)
                    continue
                due = next_run(self.config["schedule"], now)
                self.run(publish=True)
            except RpcError:
                self.log("Scheduled archive did not complete. Check the collector settings and destination.")

    def status(self, _):
        if not self.ready:
            return {"state": "not_configured", "error": "Set a source, group allowlist, and archive destination."}
        result = {"state": "ok"}
        if self.last_sync:
            result["last_sync"] = self.last_sync
        if self.failed:
            result["sync_health"] = [{"stage": "incremental", "state": "degraded", "code": "failed"}]
        return result

    def preview(self, params):
        self.require(params, PREVIEW)
        counts = {"pending": 0, "acknowledged": 0}
        result = self.run(publish=False, round_counts=counts)
        if self.config.get("oncall_auto") or any(counts.values()):
            result["oncall"] = counts
            argv = getattr(self.transport, "argv", None)
            result["checks"] = {
                "source_visible": bool(self.config["case_store_dir"]) and
                                  Path(self.config["case_store_dir"]).expanduser().is_dir(),
                "target_configured": bool(self.transport),
                "uploader_visible": bool(shutil.which(argv[0])) if argv else None,
                "write_verified": False,
            }
        return {"text": encoded(result)}

    def describe(self, params):
        self.require(params, ARCHIVE)
        return {"action": {"name": ARCHIVE, "visible": "Configured archive destination"},
                "summary": "Send sanitized bundles from allowlisted group chats to the configured destination."}

    def archive(self, params):
        self.require(params, ARCHIVE)
        return {"text": encoded(self.run(publish=True))}

    def require(self, params, name):
        if params.get("name") != name:
            raise RpcError("Unknown collector operation", "unknown_tool")

    def received(self, key, *, record=False):
        # Never write into the shared source. Keep successful transport receipts
        # in private extension data, scoped to the exact destination and content.
        if not self.receipts:
            if record:
                raise ValueError("Missing private data directory")
            return False
        if not record and not self.receipts.exists():
            return False
        if self.receipts.is_symlink():
            raise ValueError("Unsafe receipts path")
        uri = self.receipts.absolute().as_uri() + ("?mode=rwc" if record else "?mode=ro")
        with closing(sqlite3.connect(uri, uri=True)) as db:
            if record:
                db.execute("CREATE TABLE IF NOT EXISTS receipts (target TEXT, bundle TEXT,"
                           "received_at TEXT, PRIMARY KEY(target,bundle))")
                db.execute("INSERT OR IGNORE INTO receipts VALUES(?,?,?)",
                           (self.destination, key, datetime.now(timezone.utc).isoformat()))
                db.commit()
                return True
            return db.execute("SELECT 1 FROM receipts WHERE target=? AND bundle=?",
                              (self.destination, key)).fetchone() is not None

    def run(self, *, publish, rounds_only=False, round_counts=None):
        if publish and not self.ready:
            raise RpcError("Collector is not configured", "not_configured")
        if not self.lock.acquire(blocking=False):
            raise RpcError("Collection is already running", "busy")
        try:
            if not run_canary_self_test():
                raise ValueError("Canary check failed")
            since = datetime.now(timezone.utc) - timedelta(days=self.config["lookback_days"])
            count = 0
            seen = set()
            if self.config["chat_ids"]:
                records = (collect(self.config, since, rounds_only=True) if rounds_only
                           else collect(self.config, since))
                for raw in records:
                    if not raw["messages"] and not raw["actions"]:
                        continue
                    key, files = stage(raw, self.config["domain"])
                    if key in seen:
                        continue
                    round_record = raw["source"] == "feishu-oncall"
                    if round_record:
                        acknowledged = self.received(key)
                        if round_counts is not None:
                            round_counts["acknowledged" if acknowledged else "pending"] += 1
                        if acknowledged:
                            seen.add(key)
                            continue
                    if publish:
                        if round_record and (not self.receipts or not self.receipts.parent.is_dir()):
                            raise ValueError("Missing private data directory")
                        with tempfile.TemporaryDirectory(prefix="rsi-collect-") as tmp:
                            folder = Path(tmp)
                            for name, data in files.items():
                                (folder / name).write_text(data, encoding="utf-8")
                            self.transport.put(folder, key)
                        if round_record:
                            self.received(key, record=True)
                    seen.add(key)
                    count += 1
            if publish:
                if not rounds_only or count:
                    self.last_sync = datetime.now(timezone.utc).isoformat()
                    self.failed = False
            return {"bundles": count}
        except Exception:
            if publish:
                self.failed = True
            raise RpcError("Collection did not complete. Check source formats and the destination.", "collection_failed") from None
        finally:
            self.lock.release()


def tool(name, description):
    return {"name": name, "description": description,
            "input_schema": {"type": "object", "additionalProperties": False}}
