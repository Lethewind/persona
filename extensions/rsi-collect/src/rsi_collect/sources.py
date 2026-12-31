"""Read opted-in group records from local files and SQLite stores."""

from contextlib import closing, contextmanager
from datetime import datetime, timezone
import hashlib
import json
import re
import os
from pathlib import Path
import sqlite3
import stat

MAX_FILE_BYTES = 8 * 1024 * 1024


def objects(rows):
    if isinstance(rows, list):
        yield from (row for row in rows if isinstance(row, dict))


def read(path):
    try:
        # Refuse symlinks at every level below the resolved source root.
        try:
            if path.resolve() != path:
                return None
        except (OSError, RuntimeError):
            return None
        with open(path, "rb", opener=open_regular) as stream:
            data = stream.read(MAX_FILE_BYTES + 1)
    except FileNotFoundError:
        return None
    if len(data) > MAX_FILE_BYTES:
        raise ValueError("Source file exceeds the size limit")
    return data.decode("utf-8-sig", errors="replace")


def open_regular(path, flags):
    fd = os.open(path, flags | os.O_NOFOLLOW | os.O_NONBLOCK)
    if not stat.S_ISREG(os.fstat(fd).st_mode):
        os.close(fd)
        raise ValueError("Source must be a regular file")
    return fd


def header(path):
    raw = read(path)
    value = json.loads(raw) if raw else None
    return value if isinstance(value, dict) else {}


def jsonl(path):
    raw = read(path) or ""
    return list(objects([json.loads(line) for line in raw.splitlines() if line.strip()]))


def admit(chat, kind, allowlist):
    return (isinstance(chat, str) and chat in allowlist
            and isinstance(kind, str) and kind.strip().lower() == "group")


def recent(value, since):
    try:
        if isinstance(value, (float, int)):
            return value >= since.timestamp()
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
        return (parsed if parsed.tzinfo else parsed.replace(tzinfo=timezone.utc)) >= since
    except (AttributeError, ValueError, OverflowError):
        return False


def bundle(source, chat, identity, messages, actions):
    return {"source": source, "chat_id": chat, "event_id": str(identity),
            "messages": messages, "actions": actions}


def oncall_bundle(folder, meta, chat):
    ids = {key: meta.get(key) for key in ("case_id", "run_id", "issue_id")}
    if not all(isinstance(value, str) and re.fullmatch(r"[A-Za-z0-9_-]{1,128}", value)
               for value in ids.values()):
        raise ValueError("Invalid on-call identifiers")
    event = ids["case_id"] + "/" + ids["run_id"]
    if (meta.get("event_key") != event or meta.get("status") not in ("completed", "failed")
            or folder.name != "oncall-" + hashlib.sha256(event.encode()).hexdigest()):
        raise ValueError("Invalid on-call round")
    records = []
    for file in ("messages.jsonl", "actions.jsonl"):
        text = read(folder / file)
        if text is None:
            raise ValueError("Incomplete on-call round")
        values = [json.loads(line) for line in text.splitlines() if line.strip()]
        if not all(isinstance(item, dict) for item in values):
            raise ValueError("Invalid on-call records")
        records.append(values)
    if not records[1]:
        raise ValueError("Missing on-call outcome")
    return {**bundle("feishu-oncall", chat, event, *records), **ids, "status": meta["status"]}


def file_bundles(root, allowlist, since, *, rounds_only=False):
    for name in (("cases",) if rounds_only else ("drops", "cases")):
        base = root / name
        if base.is_symlink():
            continue
        for folder, dirs, files in os.walk(base):
            dirs[:] = sorted(d for d in dirs if not (Path(folder) / d).is_symlink())
            if rounds_only:
                if Path(folder) == base:
                    dirs[:] = [d for d in dirs if re.fullmatch("oncall-[0-9a-f]{64}", d)]
                    continue
                dirs.clear()
            if "meta.json" not in files:
                continue
            dirs.clear()
            folder = Path(folder)
            meta = header(folder / "meta.json")
            chat = meta.get("chat_id")
            if not admit(chat, meta.get("chat_type"), allowlist):
                continue
            if not recent(meta.get("updated_at", meta.get("created_at")), since):
                continue
            if name == "cases" and folder.parent == base and re.fullmatch("oncall-[0-9a-f]{64}", folder.name):
                if meta.get("format") != "feishu-oncall/v1":
                    raise ValueError("Unknown on-call format")
                yield oncall_bundle(folder, meta, chat)
                continue
            if rounds_only or meta.get("format") == "feishu-oncall/v1":
                continue
            yield bundle(name, chat, meta.get("event_key", folder.name),
                         jsonl(folder / "messages.jsonl"), jsonl(folder / "actions.jsonl"))


@contextmanager
def database(path):
    try:
        resolved = path.resolve()
    except (OSError, RuntimeError):
        yield None
        return
    if resolved != path or not path.is_file():
        yield None
        return
    with closing(sqlite3.connect(path.as_uri() + "?mode=ro", uri=True, timeout=2)) as conn:
        conn.execute("PRAGMA trusted_schema=OFF")
        conn.row_factory = sqlite3.Row
        yield conn


def case_database(path, allowlist, since):
    with database(path) as conn:
        if conn is None:
            return
        for chat in sorted(allowlist):
            rows = conn.execute(
                "SELECT case_id, updated_at, messages, actions FROM cases "
                "WHERE chat_id = ? AND lower(trim(chat_type)) = 'group' ORDER BY case_id",
                (chat,),
            )
            for row in rows:
                if recent(row["updated_at"], since):
                    yield bundle("cases", chat, row["case_id"],
                                 list(objects(json.loads(row["messages"] or "[]"))),
                                 list(objects(json.loads(row["actions"] or "[]"))))


def larkx_bundles(path, allowlist, since):
    with database(path) as conn:
        if conn is None:
            return
        for chat in sorted(allowlist):
            rows = conn.execute(
                "SELECT messages.id, messages.text, messages.at FROM messages "
                "JOIN chats ON chats.id = messages.chat "
                "WHERE chats.id = ? AND chats.kind = 'group' AND messages.at >= ? "
                "ORDER BY messages.at DESC, messages.id DESC LIMIT 500",
                (chat, since.timestamp()),
            )
            messages = [dict(row) for row in rows]
            if messages:
                yield bundle("larkx", chat, "recent", list(reversed(messages)), [])


def botmux_bundles(root, allowlist, since):
    for folder in sorted(root.glob("*/*")):
        if not folder.is_dir() or folder.resolve() != folder:
            continue
        meta = header(folder / "meta.json")
        chat = meta.get("chatId", meta.get("chat_id"))
        kind = meta.get("chatType", meta.get("chat_type"))
        if not admit(chat, kind, allowlist) or meta.get("expired") or meta.get("retentionBoundary"):
            continue
        if not recent(meta.get("updatedAt", meta.get("updated_at", folder.parent.name)), since):
            continue
        events = jsonl(folder / "events.jsonl")
        removed = {str(event["turnId"]) for event in events
                   if event.get("type") == "turn_redacted" and event.get("turnId")}
        messages, actions = [], []
        for event in events:
            if str(event.get("turnId")) in removed:
                continue
            if event.get("type") == "turn":
                delta = event.get("conversationDelta")
                messages.extend(objects(delta.get("messages") if isinstance(delta, dict) else event.get("messages")))
            elif event.get("type") in ("thread_followup", "chat_followup"):
                messages.extend(objects(event.get("messages")))
        for name, records in (("inputs", messages), ("tools", actions)):
            for path in sorted((folder / name).glob("*.json")):
                record = header(path)
                turn = record.get("turnId")
                if record and str(turn) not in removed and (turn or not removed):
                    records.append(record)
        yield bundle("botmux", chat, meta.get("sessionId", folder.name), messages, actions)


def collect(config, since, *, rounds_only=False):
    if rounds_only:
        root = Path(config["case_store_dir"]).expanduser().resolve()
        yield from file_bundles(root, config["chat_ids"], since, rounds_only=True)
        return
    if config["case_store_dir"]:
        root = Path(config["case_store_dir"]).expanduser().resolve()
        yield from file_bundles(root, config["chat_ids"], since)
        yield from case_database(root / "cases.db", config["chat_ids"], since)
    if config["botmux_trace_root"]:
        root = Path(config["botmux_trace_root"]).expanduser().resolve()
        yield from botmux_bundles(root, config["chat_ids"], since)
    if config["enable_larkx"]:
        raw = Path(os.path.abspath(Path(config["larkx_db_path"]).expanduser()))
        try:
            path = raw.parent.resolve() / raw.name
        except (OSError, RuntimeError):
            return
        yield from larkx_bundles(path, config["chat_ids"], since)
