"""Schedule collection and verify redaction before staging or archiving."""

from datetime import datetime, timedelta, timezone
import hashlib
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
    strings = ("domain", "target", "schedule", "case_store_dir", "botmux_trace_root", "larkx_db_path")
    if (any(not isinstance(config[key], str) or "\0" in config[key] for key in strings)
            or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,63}", config["domain"])
            or config["schedule"] not in SCHEDULES
            or type(config["lookback_days"]) is not int or not 1 <= config["lookback_days"] <= 365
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
    messages, actions = clean.pop("messages"), clean.pop("actions")
    meta = {**clean, "domain": domain, "redaction": RULES_VERSION,
            "message_count": len(messages), "action_count": len(actions)}
    if not all(verify(part) for part in (meta, messages, actions)):
        raise ValueError("Redaction verification failed")
    files = {"meta.json": encoded(meta),
             "messages.jsonl": "".join(map(encoded, messages)),
             "actions.jsonl": "".join(map(encoded, actions))}
    key = digest(encoded(files))
    return key, files


class Service:
    def __init__(self, config, log):
        validate(config)
        self.config = config
        self.transport = configured_transport(config["target"])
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
        while True:
            now = datetime.now(timezone.utc)
            due = next_run(self.config["schedule"], now)
            if self.stop.wait((due - now).total_seconds()):
                return
            try:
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
            result["sync_health"] = [{"stage": "archive", "state": "degraded", "code": "failed"}]
        return result

    def preview(self, params):
        self.require(params, PREVIEW)
        return {"text": encoded(self.run(publish=False))}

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

    def run(self, *, publish):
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
                for raw in collect(self.config, since):
                    if not raw["messages"] and not raw["actions"]:
                        continue
                    key, files = stage(raw, self.config["domain"])
                    if key in seen:
                        continue
                    if publish:
                        with tempfile.TemporaryDirectory(prefix="rsi-collect-") as tmp:
                            folder = Path(tmp)
                            for name, data in files.items():
                                (folder / name).write_text(data, encoding="utf-8")
                            self.transport.put(folder, key)
                    seen.add(key)
                    count += 1
            if publish:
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
