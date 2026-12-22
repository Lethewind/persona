"""What the program has seen, in SQLite in the plugin's data directory: status and inbox.collect answer from here (apart
from the bounded mute and reaction refreshes), and the archive's cursor is a row number."""
import json
import os
import sqlite3
import threading

SCHEMA = """
CREATE TABLE IF NOT EXISTS chats (
  id TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'group', last_at REAL NOT NULL DEFAULT 0,
  mute TEXT NOT NULL DEFAULT 'unknown', checked_at REAL NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS messages (
  seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, chat TEXT NOT NULL, position INTEGER NOT NULL DEFAULT 0,
  sender TEXT NOT NULL DEFAULT '', sender_name TEXT NOT NULL DEFAULT '', mine INTEGER NOT NULL DEFAULT 0,
  type TEXT NOT NULL DEFAULT '', text TEXT NOT NULL DEFAULT '', at REAL NOT NULL DEFAULT 0,
  root TEXT NOT NULL DEFAULT '', parent TEXT NOT NULL DEFAULT '', at_me INTEGER NOT NULL DEFAULT 0,
  media TEXT NOT NULL DEFAULT '[]', mentions TEXT NOT NULL DEFAULT '[]', markdown TEXT NOT NULL DEFAULT '',
  in_topic INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS messages_chat ON messages (chat, position);
CREATE INDEX IF NOT EXISTS messages_topic ON messages (chat, root) WHERE root NOT IN ('', '0');
CREATE TABLE IF NOT EXISTS names (id TEXT PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sends (key TEXT PRIMARY KEY, result TEXT, account TEXT, owner TEXT);
CREATE TABLE IF NOT EXISTS guest_requests (
  id TEXT PRIMARY KEY, chat TEXT NOT NULL, sender TEXT NOT NULL, claimed INTEGER NOT NULL DEFAULT 0,
  created_at REAL NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS command_threads (
  command_group TEXT NOT NULL, chat TEXT NOT NULL, thread TEXT NOT NULL, created_at REAL NOT NULL,
  PRIMARY KEY (command_group, chat));
CREATE TABLE IF NOT EXISTS reactions (
  id TEXT PRIMARY KEY, mine TEXT NOT NULL DEFAULT '[]', checked_at REAL NOT NULL DEFAULT 0);
"""


class Store:
    def __init__(self, path):
        fd = os.open(path, os.O_CREAT | os.O_RDWR, 0o600)
        os.close(fd)
        self._lock = threading.Lock()
        self._db = sqlite3.connect(path, check_same_thread=False)
        self._db.row_factory = sqlite3.Row
        self._db.execute("PRAGMA secure_delete = ON")
        self._db.executescript(SCHEMA)
        columns = {r["name"] for r in self._db.execute("PRAGMA table_info(sends)")}
        if "account" not in columns:
            self._db.execute("ALTER TABLE sends ADD COLUMN account TEXT")
        if "owner" not in columns:
            self._db.execute("ALTER TABLE sends ADD COLUMN owner TEXT")
        # Databases from before self-mentions have no mention metadata column. Keep those messages inert.
        columns = {r["name"] for r in self._db.execute("PRAGMA table_info(messages)")}
        if "mentions" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN mentions TEXT NOT NULL DEFAULT '[]'")
        # Older messages have no verified safe Markdown representation and keep their original plain-text display.
        if "markdown" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN markdown TEXT NOT NULL DEFAULT ''")
        # Older messages have no explicit thread-membership signal; treat them as non-topic unless normalized with one.
        if "in_topic" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN in_topic INTEGER NOT NULL DEFAULT 0")
        if "history_only" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN history_only INTEGER NOT NULL DEFAULT 0")
        if "at_all" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN at_all INTEGER NOT NULL DEFAULT 0")
        if "sender_type" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN sender_type TEXT NOT NULL DEFAULT ''")
        if "recalled" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN recalled INTEGER NOT NULL DEFAULT 0")
        # Older chats have no verified mute or feed state. Keep their existing inbox behavior until a refresh succeeds.
        columns = {r["name"] for r in self._db.execute("PRAGMA table_info(chats)")}
        if "mute" not in columns:
            self._db.execute("ALTER TABLE chats ADD COLUMN mute TEXT NOT NULL DEFAULT 'unknown'")
        if "checked_at" not in columns:
            self._db.execute("ALTER TABLE chats ADD COLUMN checked_at REAL NOT NULL DEFAULT 0")
        for col, ddl in (
            ("bot", "INTEGER NOT NULL DEFAULT 0"),
            ("topic", "INTEGER NOT NULL DEFAULT 0"),
            ("collapsed", "INTEGER NOT NULL DEFAULT 0"),
            ("done", "INTEGER NOT NULL DEFAULT 0"),
            ("unread", "INTEGER NOT NULL DEFAULT 0"),
            ("read_position", "INTEGER NOT NULL DEFAULT 0"),
            ("last_position", "INTEGER NOT NULL DEFAULT 0"),
            ("estimate", "INTEGER NOT NULL DEFAULT 0"),
        ):
            if col not in columns:
                self._db.execute("ALTER TABLE chats ADD COLUMN %s %s" % (col, ddl))
        # 0.1 named a direct chat it saw only through the user's own messages 私聊 ("direct chat") for good.
        self._db.execute("UPDATE chats SET name = '' WHERE kind = 'dm' AND name = '私聊'")
        self._db.commit()

    def close(self):
        with self._lock:
            self._db.close()

    def _all(self, sql, *args):
        with self._lock:
            return [dict(r) for r in self._db.execute(sql, args).fetchall()]

    def _one(self, sql, *args):
        rows = self._all(sql, *args)
        return rows[0] if rows else None

    def _do(self, sql, *args):
        with self._lock:
            cur = self._db.execute(sql, args)
            self._db.commit()
            return cur.rowcount

    def add_message(self, m, sender_name, mine, *, history_only=False):
        """Keeps a message once; True when it is new."""
        return self._do(
            "INSERT OR IGNORE INTO messages (id, chat, position, sender, sender_name, mine, type, text, at, root, parent,"
            " at_me, at_all, sender_type, recalled, media, mentions, markdown, in_topic, history_only)"
            " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
            m["id"], m["chat"], m.get("position") or 0, m.get("sender") or "", sender_name, 1 if mine else 0,
            m.get("type") or "", m.get("text") or "", m.get("at") or 0, m.get("root") or "", m.get("parent") or "",
            1 if m.get("at_me") else 0, 1 if m.get("at_all") else 0, m.get("sender_type") or "",
            1 if m.get("recalled") else 0, json.dumps(m.get("media") or [], ensure_ascii=False),
            json.dumps(m.get("mentions") or [], ensure_ascii=False), m.get("markdown") or "",
            1 if m.get("in_topic") else 0, int(history_only)) > 0

    def mark_recalled(self, msg_id):
        self._do("UPDATE messages SET recalled = 1 WHERE id = ?", str(msg_id))

    def update_message_text(self, msg_id, text):
        self._do("UPDATE messages SET text = ? WHERE id = ?", str(text), str(msg_id))

    def repair_card(self, m, previous):
        self._do("UPDATE messages SET text=? WHERE chat=? AND id=? AND position=? AND type='CARD' AND text=?",
                 m["text"], m["chat"], m["id"], m["position"], previous)

    def repair_calendar(self, m, placeholder):
        self._do("UPDATE messages SET text=? WHERE chat=? AND id=? AND position=?"
                 " AND type='GENERAL_CALENDAR' AND text=?",
                 m["text"], m["chat"], m["id"], m["position"], placeholder)

    def touch_chat(self, chat, kind, at):
        self._do(
            "INSERT INTO chats (id, kind, last_at) VALUES (?, ?, ?)"
            " ON CONFLICT (id) DO UPDATE SET last_at = MAX(last_at, excluded.last_at),"
            " kind = CASE WHEN chats.kind IN ('bot', 'official', 'system') AND excluded.kind IN ('dm', 'group')"
            "             THEN chats.kind ELSE excluded.kind END",
            chat, kind, at)

    def upsert_feed_chat(self, item, checked_at):
        """Upsert rich conversation metadata from PullFeedCards or chat_read_states."""
        cid = str(item.get("id") or "").strip()
        if not cid:
            return
        name = str(item.get("name") or "").strip()
        kind = item.get("kind") or "group"
        if kind not in ("dm", "group", "bot", "official", "system"):
            kind = "group"
        mute = item.get("mute") or "unknown"
        if mute not in ("muted", "normal", "unknown"):
            mute = "unknown"
        last_at = float(item.get("last_at") or 0)
        bot = 1 if item.get("bot") else 0
        topic = 1 if item.get("topic") else 0
        has_collapsed = "collapsed" in item
        collapsed = 1 if item.get("collapsed") else 0
        has_done = "done" in item
        done = 1 if item.get("done") else 0
        has_unread = "unread" in item
        unread = max(0, int(item.get("unread") or 0))
        read_pos = max(0, int(item.get("read_position") or 0))
        last_pos = max(0, int(item.get("last_position") or 0))
        estimate = max(0, int(item.get("estimate") or last_pos))
        self._do(
            """
            INSERT INTO chats (id, name, kind, last_at, mute, checked_at, bot, topic, collapsed, done,
                               unread, read_position, last_position, estimate)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT (id) DO UPDATE SET
              name = CASE WHEN excluded.name != '' THEN excluded.name ELSE chats.name END,
              kind = excluded.kind,
              last_at = MAX(chats.last_at, excluded.last_at),
              mute = CASE WHEN excluded.mute != 'unknown' THEN excluded.mute ELSE chats.mute END,
              checked_at = CASE WHEN excluded.mute != 'unknown' THEN excluded.checked_at ELSE chats.checked_at END,
              bot = excluded.bot,
              topic = MAX(chats.topic, excluded.topic),
              collapsed = CASE WHEN ? THEN excluded.collapsed ELSE chats.collapsed END,
              done = CASE WHEN ? THEN excluded.done ELSE chats.done END,
              unread = CASE WHEN ? THEN excluded.unread ELSE chats.unread END,
              read_position = MAX(chats.read_position, excluded.read_position),
              last_position = MAX(chats.last_position, excluded.last_position),
              estimate = MAX(chats.estimate, excluded.estimate)
            """,
            cid, name, kind, last_at, mute, float(checked_at) if mute != "unknown" else 0.0,
            bot, topic, collapsed, done, unread, read_pos, last_pos, estimate,
            1 if has_collapsed else 0, 1 if has_done else 0, 1 if has_unread else 0,
        )

    def name_chat(self, chat, name):
        self._do("UPDATE chats SET name = ? WHERE id = ?", name, chat)

    def mute_chat(self, chat, mute, checked_at):
        if mute not in ("muted", "normal", "unknown"):
            raise ValueError("unknown chat mute state")
        self._do("UPDATE chats SET mute = ?, checked_at = ? WHERE id = ?", mute, checked_at, chat)

    def record_incoming_unread(self, chat, position):
        pos = max(0, int(position or 0))
        self._do(
            "UPDATE chats SET unread = unread + 1, done = 0, last_position = MAX(last_position, ?)"
            " WHERE id = ?", pos, chat)

    def mark_chat_read(self, chat, position):
        pos = max(0, int(position or 0))
        self._do(
            "UPDATE chats SET read_position = MAX(read_position, ?),"
            " last_position = MAX(last_position, ?),"
            " unread = CASE WHEN ? >= last_position THEN 0 ELSE unread END"
            " WHERE id = ?", pos, pos, pos, chat)

    def chat(self, chat):
        return self._one("SELECT * FROM chats WHERE id = ?", chat)

    def chats(self, limit, query="", *, unread_only=False):
        like = "%" + query + "%"
        if unread_only:
            return self._all("SELECT * FROM chats WHERE name LIKE ? AND unread > 0 ORDER BY last_at DESC LIMIT ?",
                             like, limit)
        return self._all("SELECT * FROM chats WHERE name LIKE ? ORDER BY last_at DESC LIMIT ?", like, limit)

    def all_chats(self, limit=2000):
        return self._all("SELECT * FROM chats ORDER BY last_at DESC, id LIMIT ?", limit)

    def unread_chats(self, limit=20):
        return self._all("SELECT * FROM chats WHERE unread > 0 ORDER BY last_at DESC, id LIMIT ?", limit)

    def chat_page(self, offset, limit):
        return self._all("SELECT * FROM chats ORDER BY last_at DESC, id LIMIT ? OFFSET ?", limit, offset)

    def chats_since(self, at, limit):
        return self._all("SELECT * FROM chats WHERE last_at >= ? ORDER BY last_at DESC LIMIT ?", at, limit)

    def message(self, msg_id):
        return _message(self._one("SELECT * FROM messages WHERE id = ?", msg_id))

    def messages_range(self, chat, lo, hi):
        """Cached messages of chat with position in [lo, hi], oldest first."""
        rows = self._all(
            "SELECT * FROM messages WHERE chat = ? AND position >= ? AND position <= ?"
            " ORDER BY position ASC, at ASC, seq ASC",
            chat, int(lo), int(hi))
        return [_message(r) for r in rows]

    def search_messages(self, query="", *, chat="", sender="", at_me=False, mine_only=False,
                        since=0, until=0, limit=20, offset=0):
        """Local SQLite fallback message search, newest first."""
        clauses, args = ["type != 'SYSTEM'", "recalled = 0"], []
        if query:
            clauses.append("text LIKE ?")
            args.append("%" + query + "%")
        if chat:
            clauses.append("chat = ?")
            args.append(str(chat))
        if sender:
            clauses.append("sender = ?")
            args.append(str(sender))
        if at_me:
            clauses.append("at_me = 1")
        if mine_only:
            clauses.append("mine = 1")
        if since:
            clauses.append("at >= ?")
            args.append(float(since))
        if until:
            clauses.append("at <= ?")
            args.append(float(until))
        sql = ("SELECT * FROM messages WHERE %s ORDER BY at DESC, position DESC, seq DESC LIMIT ? OFFSET ?"
               % " AND ".join(clauses))
        rows = self._all(sql, *args, int(limit), int(offset))
        return [_message(r) for r in rows]

    def messages(self, chat, before, limit):
        """Up to limit messages of chat, oldest first: the newest ones, or those before position before."""
        where, args = "chat = ?", [chat]
        if before:
            where, args = "chat = ? AND position < ?", [chat, before]
        rows = self._all("SELECT * FROM messages WHERE %s ORDER BY position DESC, at DESC, seq DESC LIMIT ?" % where, *args, limit)
        return [_message(r) for r in reversed(rows)]

    def inbox_topics(self, chat, since, limit):
        """Recent group messages partitioned by topic, with the empty key for chat-level traffic."""
        # Ranked by time, not position: every reply inside a topic shares one non-positive position.
        rows = self._all(
            """
            WITH scoped AS (
                SELECT m.seq, m.position, m.at,
                    CASE WHEN m.root NOT IN ('', '0') THEN m.root
                         WHEN EXISTS (SELECT 1 FROM messages AS reply
                                      WHERE reply.history_only = 0 AND reply.chat = m.chat AND reply.root = m.id
                                        AND reply.root NOT IN ('', '0') AND reply.type != 'SYSTEM') THEN m.id
                         ELSE '' END AS topic
                FROM messages AS m WHERE m.history_only = 0 AND m.chat = ? AND m.at >= ? AND m.type != 'SYSTEM'
            ), ranked AS (
                SELECT seq, topic, ROW_NUMBER() OVER (
                    PARTITION BY topic ORDER BY at DESC, seq DESC
                ) AS rank FROM scoped
            )
            SELECT messages.*, ranked.topic FROM ranked JOIN messages USING (seq)
            WHERE ranked.rank <= ? ORDER BY ranked.topic, ranked.rank DESC
            """, chat, since, limit)
        topics = {}
        for row in rows:
            topic = row.pop("topic")
            topics.setdefault(topic, []).append(_message(row))
        return topics

    def topic_messages(self, chat, root, before, limit):
        rows = self._all(
            """SELECT * FROM messages WHERE chat = ? AND (root = ? OR id = ?)
               AND (? = 0 OR position < ?) ORDER BY position DESC, at DESC, seq DESC LIMIT ?""",
            chat, root, root, before, before, limit)
        return [_message(row) for row in reversed(rows)]

    def oldest_position(self, chat):
        row = self._one("SELECT MIN(position) AS p FROM messages WHERE chat = ? AND position > 0", chat)
        return (row or {}).get("p") or 0

    def newest_position(self, chat):
        row = self._one("SELECT MAX(position) AS p FROM messages WHERE history_only = 0 AND chat = ?", chat)
        return (row or {}).get("p") or 0

    def after(self, seq, limit):
        """Up to limit messages kept after row seq, in the order they were kept."""
        return [_message(r) for r in self._all("SELECT * FROM messages WHERE history_only = 0 AND seq > ? ORDER BY seq LIMIT ?", seq, limit)]

    def get_meta(self, key, default=""):
        row = self._one("SELECT value FROM meta WHERE key = ?", key)
        return row["value"] if row else default

    def set_meta(self, key, value):
        self._do("INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value",
                 key, str(value))

    def prune(self, before_at, upto_seq=None):
        """Prune expired rows. Only live rows need to wait for their archive cursor."""
        with self._lock:
            if upto_seq is None:
                cur = self._db.execute("DELETE FROM messages WHERE at < ?", (before_at,))
            else:
                cur = self._db.execute("DELETE FROM messages WHERE at < ? AND (history_only = 1 OR seq <= ?)", (before_at, upto_seq))
            gone = cur.rowcount
            self._db.execute("DELETE FROM reactions WHERE id NOT IN (SELECT id FROM messages)")
            self._db.execute("DELETE FROM guest_requests WHERE id NOT IN (SELECT id FROM messages)")
            self._db.execute("DELETE FROM meta WHERE key GLOB 'route:*' AND substr(key, 7) NOT IN (SELECT id FROM messages)")
            self._db.commit()
            if gone > 0:
                self._db.execute("VACUUM")
            return gone

    def owner_reactions(self, ids):
        """The user's own reactions last read for messages ids: {id: (reaction types, when read)}; unread ids are absent."""
        if not ids:
            return {}
        rows = self._all("SELECT * FROM reactions WHERE id IN (%s)" % ",".join("?" * len(ids)), *ids)
        return {r["id"]: (json.loads(r["mine"] or "[]"), r["checked_at"]) for r in rows}

    def set_owner_reactions(self, msg_id, types, checked_at):
        self._do("INSERT INTO reactions (id, mine, checked_at) VALUES (?, ?, ?)"
                 " ON CONFLICT (id) DO UPDATE SET mine = excluded.mine, checked_at = excluded.checked_at",
                 msg_id, json.dumps(list(types), ensure_ascii=False), checked_at)

    def name(self, key):
        row = self._one("SELECT name FROM names WHERE id = ?", key)
        return row["name"] if row else ""

    def command_thread(self, group, chat, thread, now, ttl_seconds, reset):
        """Keep the active thread until its fixed lifetime ends, or replace it on reset."""
        with self._lock, self._db:
            self._db.execute(
                "INSERT INTO command_threads (command_group, chat, thread, created_at) VALUES (?, ?, ?, ?)"
                " ON CONFLICT (command_group, chat) DO UPDATE"
                " SET thread = excluded.thread, created_at = excluded.created_at"
                " WHERE ? OR command_threads.created_at <= ?",
                (group, chat, thread, now, reset, now - ttl_seconds),
            )
            row = self._db.execute(
                "SELECT thread FROM command_threads WHERE command_group = ? AND chat = ?", (group, chat),
            ).fetchone()
        return row["thread"]

    def forget_thread(self, group, chat, thread):
        self._do("DELETE FROM command_threads WHERE command_group = ? AND chat = ? AND thread = ?", group, chat, thread)

    def index_sent_messages(self):
        self._do("CREATE INDEX IF NOT EXISTS sends_result ON sends (result, account)")

    def sent_message(self, ident, account):
        return self._one("SELECT 1 FROM sends WHERE result = ? AND account = ?", ident, account) is not None

    def set_name(self, key, name):
        self._do("INSERT INTO names (id, name) VALUES (?, ?) ON CONFLICT (id) DO UPDATE SET name = excluded.name", key, name)

    def claim_send(self, key, *, account=None, owner=None):
        """Claim a new send or a released attempt by the same account. Never replay a different account's result."""
        if (account is None) != (owner is None):
            raise ValueError("a channel claim requires both account and owner")
        with self._lock, self._db:
            cur = self._db.execute(
                "INSERT INTO sends (key, account, owner) VALUES (?, ?, ?)"
                " ON CONFLICT(key) DO UPDATE SET owner = excluded.owner"
                " WHERE sends.account = excluded.account AND sends.owner IS NULL AND sends.result IS NULL",
                (key, account, owner))
            if cur.rowcount > 0:
                return True, ""
            row = self._db.execute("SELECT account, result FROM sends WHERE key = ?", (key,)).fetchone()
        if row["account"] != account:
            return False, None
        return False, row["result"] or ""

    def claimed(self, key):
        """True when key was taken for a send, whatever that send ended with."""
        return self._one("SELECT 1 FROM sends WHERE key = ? AND (account IS NULL OR owner IS NOT NULL)", key) is not None

    def register_guest_request(self, msg_id, chat, sender, created_at):
        """Records a request handed to the hub. The row is durable so a later answer can be checked after a restart."""
        self._do(
            "INSERT INTO guest_requests (id, chat, sender, claimed, created_at) VALUES (?, ?, ?, 0, ?)"
            " ON CONFLICT (id) DO UPDATE SET chat = excluded.chat, sender = excluded.sender",
            msg_id, chat, sender, created_at)

    def guest_request(self, msg_id):
        return self._one("SELECT * FROM guest_requests WHERE id = ?", msg_id)

    def mark_guest_answered(self, msg_id):
        """Marks that an answer was sent; delivery idempotency itself stays in the sends table keyed by ref."""
        self._do("UPDATE guest_requests SET claimed = 1 WHERE id = ?", msg_id)

    def finish_send(self, key, result, *, owner=None):
        self._do("UPDATE sends SET result = ? WHERE key = ? AND owner IS ? AND result IS NULL"
                 " AND (account IS NULL OR owner IS NOT NULL)",
                 result, key, owner)

    def release_send(self, key, *, owner=None):
        """Release only the failed attempt. Keep a channel ref bound to its original account across retries."""
        if owner is None:
            self._do("DELETE FROM sends WHERE key = ? AND account IS NULL AND result IS NULL"
                     " AND key NOT LIKE 'channel:%' AND key NOT LIKE 'command-ack:%'", key)
        else:
            self._do("UPDATE sends SET owner = NULL WHERE key = ? AND owner = ? AND result IS NULL", key, owner)


def _message(row):
    if row is None:
        return None
    row = dict(row)
    row["media"] = json.loads(row.get("media") or "[]")
    row["mentions"] = json.loads(row.get("mentions") or "[]")
    row["mine"] = bool(row.get("mine"))
    row["at_me"] = bool(row.get("at_me"))
    row["at_all"] = bool(row.get("at_all"))
    row["recalled"] = bool(row.get("recalled"))
    row["in_topic"] = bool(row.get("in_topic"))
    return row
