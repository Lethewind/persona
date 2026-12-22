"""Read opted-in group records from local files and SQLite stores."""

from contextlib import closing, contextmanager
from datetime import datetime, timezone
import json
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
        if path.resolve() != path:
            return None
        with open(path, "rb", opener=open_regular) as stream:
            data = stream.read(MAX_FILE_BYTES + 1)
    except FileNotFoundError:
        return None
    if len(data) > MAX_FILE_BYTES:
        raise ValueError("Source file exceeds the size limit")
    return data.decode("utf-8")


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


def file_bundles(root, allowlist, since):
    for name in ("drops", "cases"):
        base = root / name
        if base.is_symlink():
            continue
        for folder, dirs, files in os.walk(base):
            dirs[:] = sorted(d for d in dirs if not (Path(folder) / d).is_symlink())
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
            yield bundle(name, chat, meta.get("event_key", folder.name),
                         jsonl(folder / "messages.jsonl"), jsonl(folder / "actions.jsonl"))


@contextmanager
def database(path):
    if path.resolve() != path or not path.is_file():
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
                                 list(objects(json.loads(row["messages"]))),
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


def collect(config, since):
    if config["case_store_dir"]:
        root = Path(config["case_store_dir"]).expanduser().resolve()
        yield from file_bundles(root, config["chat_ids"], since)
        yield from case_database(root / "cases.db", config["chat_ids"], since)
    if config["botmux_trace_root"]:
        root = Path(config["botmux_trace_root"]).expanduser().resolve()
        yield from botmux_bundles(root, config["chat_ids"], since)
    if config["enable_larkx"]:
        path = Path(config["larkx_db_path"]).expanduser().absolute()
        yield from larkx_bundles(path, config["chat_ids"], since)
