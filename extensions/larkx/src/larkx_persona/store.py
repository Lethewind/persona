"""What the program has seen, in SQLite in the plugin's data directory: status and inbox.collect answer from here (apart
from the bounded mute and reaction refreshes), and the archive's cursor is a row number."""
import json
import os
import sqlite3
import threading
import time
from contextlib import contextmanager

from .mention_marks import same_answer
from .real import owner_reaction_keys

MAIN_STREAM = "main"  # The anchor of an answer in the chat itself; one in a topic has "topic:" and the topic's root.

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
  parts TEXT NOT NULL DEFAULT '[]', in_topic INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS messages_chat ON messages (chat, position);
CREATE INDEX IF NOT EXISTS messages_topic ON messages (chat, root) WHERE root NOT IN ('', '0');
CREATE TABLE IF NOT EXISTS names (id TEXT PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sends (key TEXT PRIMARY KEY, result TEXT, account TEXT, owner TEXT);
CREATE TABLE IF NOT EXISTS outbound_deliveries (
  ref TEXT PRIMARY KEY, account TEXT NOT NULL, chat TEXT NOT NULL, fingerprint TEXT NOT NULL,
  extension TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'offered', created_at REAL NOT NULL, deadline REAL NOT NULL,
  matched_at REAL NOT NULL DEFAULT 0, message_id TEXT NOT NULL DEFAULT '', anchor TEXT NOT NULL DEFAULT '',
  request TEXT NOT NULL DEFAULT '', after_seq INTEGER NOT NULL DEFAULT 0, expired INTEGER NOT NULL DEFAULT 0,
  mentions TEXT NOT NULL DEFAULT '', topic_group INTEGER);
CREATE INDEX IF NOT EXISTS outbound_deliveries_deadline ON outbound_deliveries (deadline);
CREATE TABLE IF NOT EXISTS outbound_echoes (
  message_id TEXT NOT NULL, ref TEXT NOT NULL, PRIMARY KEY (message_id, ref));
CREATE TABLE IF NOT EXISTS pending_reactions (
  account TEXT NOT NULL, request TEXT NOT NULL, receipt TEXT NOT NULL UNIQUE, target TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (account, request));
CREATE TABLE IF NOT EXISTS active_reactions (
  seq INTEGER PRIMARY KEY AUTOINCREMENT, account TEXT NOT NULL, target TEXT NOT NULL, request TEXT NOT NULL,
  fold_key TEXT NOT NULL DEFAULT '', created_at REAL NOT NULL, UNIQUE (account, request));
CREATE INDEX IF NOT EXISTS active_reactions_target ON active_reactions (account, target);
CREATE TABLE IF NOT EXISTS guest_requests (
  id TEXT PRIMARY KEY, chat TEXT NOT NULL, sender TEXT NOT NULL, claimed INTEGER NOT NULL DEFAULT 0,
  created_at REAL NOT NULL DEFAULT 0, account TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS guest_pace (
  account TEXT NOT NULL, chat TEXT NOT NULL, topic TEXT NOT NULL DEFAULT '', state TEXT NOT NULL,
  updated_at REAL NOT NULL DEFAULT 0, PRIMARY KEY (account, chat, topic));
CREATE TABLE IF NOT EXISTS trusted_requests (
  id TEXT PRIMARY KEY, chat TEXT NOT NULL, sender TEXT NOT NULL, scope TEXT NOT NULL DEFAULT '',
  trigger TEXT NOT NULL DEFAULT '', created_at REAL NOT NULL DEFAULT 0, account TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS agent_delivery_modes (
  request TEXT PRIMARY KEY, account TEXT NOT NULL, chat TEXT NOT NULL, sender TEXT NOT NULL,
  delivery_mode TEXT NOT NULL, source_text TEXT NOT NULL DEFAULT '', created_at REAL NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS reaction_triggers (
  account TEXT NOT NULL, message TEXT NOT NULL, emoji TEXT NOT NULL, request TEXT NOT NULL UNIQUE,
  reply_target TEXT NOT NULL DEFAULT '', chat TEXT NOT NULL DEFAULT '', state TEXT NOT NULL,
  created_at REAL NOT NULL, PRIMARY KEY (account, message, emoji));
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS command_threads (
  command_group TEXT NOT NULL, chat TEXT NOT NULL, thread TEXT NOT NULL, created_at REAL NOT NULL,
  PRIMARY KEY (command_group, chat));
CREATE TABLE IF NOT EXISTS reactions (
  account TEXT NOT NULL DEFAULT '', id TEXT NOT NULL, mine TEXT NOT NULL DEFAULT '[]',
  checked_at REAL NOT NULL DEFAULT 0, PRIMARY KEY (account, id));
CREATE TABLE IF NOT EXISTS pending_agent_handovers (
  id TEXT PRIMARY KEY, account TEXT NOT NULL, chat TEXT NOT NULL, payload TEXT NOT NULL,
  created_at REAL NOT NULL);
CREATE INDEX IF NOT EXISTS pending_agent_handovers_account ON pending_agent_handovers (account, created_at);
"""


# How long a reaction that already handed its message over is remembered. Longer than any message is kept, so taking
# the reaction off and putting it back on does not hand the message over again once the message itself is pruned.
REACTION_TRIGGER_KEEP_SECONDS = 400 * 86400
# Matches the hub's RunMost (4 hours): an unanswered in-flight run older than this never blocks DONE forever.
ACTIVE_REACTION_TTL_SECONDS = 4 * 3600


_UPSERT_FEED_CHAT_SQL = """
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
"""

# Split the OR predicate into indexed arms and keep +position outside so SQLite uses
# messages_topic (chat, root) and sqlite_autoindex_messages_1 (id) instead of scanning messages_chat.
_TOPIC_MESSAGES_SQL = """
SELECT * FROM (
    SELECT * FROM messages
    WHERE chat = ? AND root = ? AND root NOT IN ('', '0')
      AND (? = 0 OR position < ?)
    UNION ALL
    SELECT * FROM messages
    WHERE chat = ? AND id = ? AND root != ?
      AND (? = 0 OR position < ?)
)
ORDER BY +position DESC, at DESC, seq DESC
LIMIT ?
"""

# Whether an echo may still confirm a delivery at :now.
_OPEN = "(state = 'succeeded' OR state = 'offered' AND deadline > :now)"
# Whether the words of a delivery may confirm it: not when they may be a mention and it was not kept of whom.
_BY_WORDS = "(mentions != '' OR fingerprint NOT LIKE '%@%' AND fingerprint NOT LIKE '%<at%')"


_FORGET = ("INSERT INTO meta (key, value) VALUES ('forgotten', '1')"
           " ON CONFLICT (key) DO UPDATE SET value = CAST(value AS INTEGER) + 1")


def _literal_like_pattern(query):
    escaped = query.replace("!", "!!").replace("%", "!%").replace("_", "!_")
    return "%" + escaped + "%"


def _feed_chat_params(item, checked_at):
    if not isinstance(item, dict):
        return None
    cid = str(item.get("id") or "").strip()
    if not cid:
        return None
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
    return (
        cid, name, kind, last_at, mute, float(checked_at) if mute != "unknown" else 0.0,
        bot, topic, collapsed, done, unread, read_pos, last_pos, estimate,
        1 if has_collapsed else 0, 1 if has_done else 0, 1 if has_unread else 0,
    )


class Store:
    def __init__(self, path, clock=time.time):
        self.clock = clock
        fd = os.open(path, os.O_CREAT | os.O_RDWR, 0o600)
        os.close(fd)
        self._lock = threading.RLock()  # create_outbound_delivery reads while it writes.
        self._wal_checkpoint_pending = False
        self._db = sqlite3.connect(path, check_same_thread=False)
        self._db.row_factory = sqlite3.Row
        self._db.execute("PRAGMA secure_delete = ON")
        # WAL lets the WebSocket receive loop and background history/feed writes read and write concurrently
        # without "database is locked"; busy_timeout waits out short contention instead of failing, and NORMAL is
        # crash-safe enough for this cache. secure_delete still zeroes deleted bytes inside the database.
        self._db.execute("PRAGMA busy_timeout = 5000")
        self._db.execute("PRAGMA journal_mode = WAL")
        self._db.execute("PRAGMA synchronous = NORMAL")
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
        # Older messages carry no structured Persona Message parts and keep their plain-text display.
        if "parts" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN parts TEXT NOT NULL DEFAULT '[]'")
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
        if "deleted" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN deleted INTEGER NOT NULL DEFAULT 0")
        # What the message itself said about its chat (said_kind), which outlives the chat's own row: any later message
        # writes that one again. Older messages said nothing that was kept.
        if "said_kind" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN said_kind TEXT NOT NULL DEFAULT ''")
        # Feishu gave no time for the message: at is when this computer first saw it, good for sorting only.
        if "at_missing" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN at_missing INTEGER NOT NULL DEFAULT 0")
        # Set only while guest answers are paced (guest_pace.py): held = a draft of this request went to the owner,
        # yielded = the owner took the conversation over after the request was handed to the hub.
        columns = {r["name"] for r in self._db.execute("PRAGMA table_info(guest_requests)")}
        for col in ("held", "yielded"):
            if col not in columns:
                self._db.execute("ALTER TABLE guest_requests ADD COLUMN %s INTEGER NOT NULL DEFAULT 0" % col)
        if "account" not in columns:
            self._db.execute("ALTER TABLE guest_requests ADD COLUMN account TEXT NOT NULL DEFAULT ''")
            self._backfill_guest_request_accounts()
        columns = {r["name"] for r in self._db.execute("PRAGMA table_info(trusted_requests)")}
        if "account" not in columns:
            self._db.execute("ALTER TABLE trusted_requests ADD COLUMN account TEXT NOT NULL DEFAULT ''")
            self._backfill_trusted_request_accounts()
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
            ("unpushed_checked_at", "REAL NOT NULL DEFAULT 0"),
            ("unpushed_checked_pos", "INTEGER NOT NULL DEFAULT 0"),
        ):
            if col not in columns:
                self._db.execute("ALTER TABLE chats ADD COLUMN %s %s" % (col, ddl))
        columns = {r["name"] for r in self._db.execute("PRAGMA table_info(pending_reactions)")}
        if "target" not in columns:
            self._db.execute("ALTER TABLE pending_reactions ADD COLUMN target TEXT NOT NULL DEFAULT ''")
        columns = {r["name"] for r in self._db.execute("PRAGMA table_info(reaction_triggers)")}
        if "chat" not in columns:
            self._db.execute("ALTER TABLE reaction_triggers ADD COLUMN chat TEXT NOT NULL DEFAULT ''")
        columns = {r["name"] for r in self._db.execute("PRAGMA table_info(reactions)")}
        if "account" not in columns:
            # Pre-isolation reactions rows have no owning account and cannot safely be attributed to any account.
            self._db.execute("DROP TABLE reactions")
            self._db.execute(
                "CREATE TABLE reactions ("
                "account TEXT NOT NULL DEFAULT '', id TEXT NOT NULL, mine TEXT NOT NULL DEFAULT '[]', "
                "checked_at REAL NOT NULL DEFAULT 0, PRIMARY KEY (account, id))"
            )
        # Deliveries from before these columns do not say where their answer goes: only a report confirms them.
        columns = {r["name"] for r in self._db.execute("PRAGMA table_info(outbound_deliveries)")}
        for col, ddl in (("anchor", "TEXT NOT NULL DEFAULT ''"), ("request", "TEXT NOT NULL DEFAULT ''"),
                         ("after_seq", "INTEGER NOT NULL DEFAULT 0"), ("expired", "INTEGER NOT NULL DEFAULT 0"),
                         ("mentions", "TEXT NOT NULL DEFAULT ''"), ("topic_group", "INTEGER")):
            if col not in columns:
                self._db.execute("ALTER TABLE outbound_deliveries ADD COLUMN %s %s" % (col, ddl))
        # 0.1 named a direct chat it saw only through the user's own messages 私聊 ("direct chat") for good.
        self._db.execute("UPDATE chats SET name = '' WHERE kind = 'dm' AND name = '私聊'")
        self._db.commit()

    def _backfill_guest_request_accounts(self):
        """Backfill legacy guest_requests rows only when guest_pace holds an unambiguous per-row owner."""
        owners = {}
        for row in self._db.execute("SELECT account, chat, state FROM guest_pace WHERE account != ''"):
            acct, chat = str(row["account"] or ""), str(row["chat"] or "")
            if not acct or not chat:
                continue
            try:
                state = json.loads(row["state"] or "{}")
            except (TypeError, ValueError):
                continue
            visitors = state.get("visitors") if isinstance(state, dict) else None
            if not isinstance(visitors, dict):
                continue
            for sender, visitor in visitors.items():
                if not isinstance(visitor, dict):
                    continue
                req_ids = set()
                for key in ("asked", "drafts"):
                    mapping = visitor.get(key)
                    if isinstance(mapping, dict):
                        req_ids.update(str(i) for i in mapping if i)
                seen = visitor.get("seen")
                if isinstance(seen, list):
                    req_ids.update(str(i) for i in seen if i)
                for req_id in req_ids:
                    owners.setdefault((req_id, chat, str(sender)), set()).add(acct)
        for (req_id, chat, sender), accounts in owners.items():
            if len(accounts) == 1:
                owner = next(iter(accounts))
                self._db.execute(
                    "UPDATE guest_requests SET account = ? WHERE id = ? AND chat = ? AND sender = ? AND account = ''",
                    (owner, req_id, chat, sender),
                )

    def _backfill_trusted_request_accounts(self):
        """Backfill legacy trusted_requests rows only when per-request durable state proves one unambiguous owner."""
        pending = [r["id"] for r in self._db.execute("SELECT id FROM trusted_requests WHERE account = ''")]
        for req_id in pending:
            accounts = set()
            for r in self._db.execute(
                "SELECT DISTINCT account FROM pending_reactions WHERE request = ? AND account != ''", (req_id,)
            ):
                accounts.add(str(r["account"]))
            for r in self._db.execute(
                "SELECT DISTINCT account FROM sends WHERE key = ? AND account IS NOT NULL AND account != ''",
                ("command-ack:" + str(req_id),),
            ):
                accounts.add(str(r["account"]))
            if len(accounts) == 1:
                owner = next(iter(accounts))
                self._db.execute(
                    "UPDATE trusted_requests SET account = ? WHERE id = ? AND account = ''", (owner, req_id),
                )

    @property
    def wal_checkpoint_pending(self):
        with self._lock:
            return self._wal_checkpoint_pending

    def _checkpoint_wal(self):
        """Truncate the WAL sidecar so deleted plaintext does not linger in larkx.db-wal after pruning.

        Returns True when SQLite reports busy == 0 (WAL truncated), False when a concurrent reader blocked
        truncation or a SQLite error occurred.
        """
        try:
            row = self._db.execute("PRAGMA wal_checkpoint(TRUNCATE)").fetchone()
        except sqlite3.Error:
            return False
        return row is not None and int(row[0]) == 0

    def flush_wal_checkpoint(self):
        """Retry a deferred WAL truncation once readers release their snapshots. True when no truncation is pending."""
        with self._lock:
            if not self._wal_checkpoint_pending:
                return True
            ok = self._checkpoint_wal()
            self._wal_checkpoint_pending = not ok
            return ok

    def close(self):
        with self._lock:
            ok = self._checkpoint_wal()
            self._wal_checkpoint_pending = not ok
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

    @contextmanager
    def _writing(self):
        """One write transaction that no other connection can interleave with; an error undoes all of it. Yields the
        time once nobody else can write: a deadline may pass while waiting for that."""
        with self._lock, self._db:
            self._db.execute("BEGIN IMMEDIATE")
            yield self.clock()

    def _apply_existing_update(self, m):
        """Updates an already-stored message in place when its content or recall/delete state changed.
        Caller holds self._lock and commits. Returns True when any stored field changed."""
        msg_id, chat = m["id"], m["chat"]
        kind = said_kind(m)
        if kind:
            self._db.execute(
                "UPDATE messages SET said_kind = ? WHERE id = ? AND chat = ? AND said_kind != ?"
                " AND (said_kind = '' OR ? = 'dm')",
                (kind, msg_id, chat, kind, kind),
            )
        recalled = 1 if m.get("recalled") else 0
        deleted = 1 if m.get("deleted") else 0
        if recalled or deleted:
            cur = self._db.execute(
                "UPDATE messages SET recalled = MAX(recalled, ?), deleted = MAX(deleted, ?)"
                " WHERE id = ? AND chat = ? AND (recalled < ? OR deleted < ?)",
                (recalled, deleted, msg_id, chat, recalled, deleted),
            )
            return cur.rowcount > 0
        msg_type = m.get("type") or ""
        text = m.get("text") or ""
        markdown = m.get("markdown") or ""
        media = m.get("media") or []
        mentions = m.get("mentions") or []
        parts = m.get("parts") or []
        if not (text or markdown or media or parts):
            return False
        media_json = json.dumps(media, ensure_ascii=False)
        mentions_json = json.dumps(mentions, ensure_ascii=False)
        parts_json = json.dumps(parts, ensure_ascii=False)
        has_at_me = 1 if "at_me" in m else 0
        at_me = 1 if m.get("at_me") else 0
        has_at_all = 1 if "at_all" in m else 0
        at_all = 1 if m.get("at_all") else 0
        cur = self._db.execute(
            "UPDATE messages SET type = ?, text = ?, markdown = ?, media = ?, mentions = ?, parts = ?,"
            " at_me = CASE WHEN ? THEN ? ELSE at_me END,"
            " at_all = CASE WHEN ? THEN ? ELSE at_all END"
            " WHERE id = ? AND chat = ? AND recalled = 0 AND deleted = 0"
            " AND (type != ? OR text != ? OR markdown != ? OR media != ? OR mentions != ? OR parts != ?)",
            (
                msg_type, text, markdown, media_json, mentions_json, parts_json,
                has_at_me, at_me, has_at_all, at_all,
                msg_id, chat,
                msg_type, text, markdown, media_json, mentions_json, parts_json,
            ),
        )
        return cur.rowcount > 0

    def update_message(self, m):
        """Updates an already-stored message in place when its content or recall/delete state changed.
        Returns True when any stored field changed."""
        with self._lock:
            updated = self._apply_existing_update(m)
            self._db.commit()
            return updated

    def upsert_message(self, m, sender_name, mine, *, history_only=False):
        """Keeps a message once and updates content or recall/delete state on subsequent copies.
        Returns (inserted, updated)."""
        recalled = 1 if m.get("recalled") else 0
        deleted = 1 if m.get("deleted") else 0
        with self._lock:
            cur = self._db.execute(
                "INSERT OR IGNORE INTO messages (id, chat, position, sender, sender_name, mine, type, text, at, root, parent,"
                " at_me, at_all, sender_type, recalled, deleted, media, mentions, markdown, parts, in_topic, history_only,"
                " said_kind, at_missing)"
                " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
                (
                    m["id"], m["chat"], m.get("position") or 0, m.get("sender") or "", sender_name, 1 if mine else 0,
                    m.get("type") or "", m.get("text") or "", m.get("at") or 0, m.get("root") or "", m.get("parent") or "",
                    1 if m.get("at_me") else 0, 1 if m.get("at_all") else 0, m.get("sender_type") or "",
                    recalled, deleted, json.dumps(m.get("media") or [], ensure_ascii=False),
                    json.dumps(m.get("mentions") or [], ensure_ascii=False), m.get("markdown") or "",
                    json.dumps(m.get("parts") or [], ensure_ascii=False),
                    1 if m.get("in_topic") else 0, int(history_only), said_kind(m), 1 if m.get("at_missing") else 0,
                ),
            )
            inserted = cur.rowcount > 0
            updated = False if inserted else self._apply_existing_update(m)
            self._db.commit()
            return inserted, updated

    def add_message(self, m, sender_name, mine, *, history_only=False):
        """Keeps a message once; True when it is new. If an existing message is later edited, recalled, or deleted,
        persists that state while still returning False."""
        inserted, _ = self.upsert_message(m, sender_name, mine, history_only=history_only)
        return inserted

    def note_said_kind(self, m):
        """Another copy of a stored message came in. A direct chat once said is never taken back, and what was not known
        is filled in."""
        kind = said_kind(m)
        if kind:
            self._do("UPDATE messages SET said_kind = ? WHERE id = ? AND chat = ? AND said_kind != ?"
                     " AND (said_kind = '' OR ? = 'dm')", kind, m["id"], m["chat"], kind, kind)

    def said_otherwise(self, chat, kind):
        """Whether any stored message of the chat said it is the other one of a direct chat and a group."""
        return self._one("SELECT 1 FROM messages WHERE chat = ? AND said_kind = ? LIMIT 1",
                         chat, "group" if kind == "dm" else "dm") is not None

    def mark_recalled(self, msg_id):
        if not self._do("UPDATE messages SET recalled = 1 WHERE id = ?", str(msg_id)):
            self._do(_FORGET)

    def mark_deleted(self, msg_id):
        if not self._do("UPDATE messages SET deleted = 1 WHERE id = ?", str(msg_id)):
            self._do(_FORGET)

    def forgotten(self):
        """Another value whenever a message was withdrawn, or may have been, that the store has no row of any more. What
        Feishu said of a message before that may be out of date, and nothing here would tell."""
        return self.get_meta("forgotten")

    def update_message_text(self, msg_id, text):
        # Edited text no longer matches parsed POST parts or its Markdown rendering; rebuild from text.
        self._do("UPDATE messages SET text = ?, markdown = '', parts = '[]' WHERE id = ?", str(text), str(msg_id))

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

    def upsert_feed_chats(self, items, checked_at):
        """Batch-upsert conversation metadata from PullFeedCards or chat_read_states in one transaction."""
        rows = []
        for item in items:
            params = _feed_chat_params(item, checked_at)
            if params is not None:
                rows.append(params)
        if not rows:
            return
        with self._lock:
            self._db.executemany(_UPSERT_FEED_CHAT_SQL, rows)
            self._db.commit()

    def upsert_feed_chat(self, item, checked_at):
        """Upsert rich conversation metadata from PullFeedCards or chat_read_states."""
        self.upsert_feed_chats((item,), checked_at)

    def name_chat(self, chat, name):
        self._do("UPDATE chats SET name = ? WHERE id = ?", name, chat)

    def mute_chat(self, chat, mute, checked_at):
        if mute not in ("muted", "normal", "unknown"):
            raise ValueError("unknown chat mute state")
        self._do(
            "UPDATE chats SET mute = ?, checked_at = ?, unpushed_checked_at = ? WHERE id = ?",
            mute, checked_at, checked_at, chat,
        )

    def note_unpushed_checked(self, rows):
        """Batch-record (chat_id, checked_at, last_position) after checking or closing unpushed message gaps."""
        params = [
            (float(checked_at), max(0, int(last_pos or 0)), str(cid))
            for cid, checked_at, last_pos in rows if cid
        ]
        if not params:
            return
        with self._lock:
            self._db.executemany(
                "UPDATE chats SET unpushed_checked_at = ?,"
                " unpushed_checked_pos = MAX(unpushed_checked_pos, ?) WHERE id = ?",
                params,
            )
            self._db.commit()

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
        where = "name LIKE ? ESCAPE '!'"
        if unread_only:
            where += " AND unread > 0"
        return self._all("SELECT * FROM chats WHERE %s ORDER BY last_at DESC LIMIT ?" % where,
                         _literal_like_pattern(query), limit)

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
        clauses, args = ["type != 'SYSTEM'", "recalled = 0", "deleted = 0"], []
        if query:
            clauses.append("text LIKE ? ESCAPE '!'")
            args.append(_literal_like_pattern(query))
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

    def read_boundary_at(self, chat, read_position):
        """Activity time of the cached main-chat message exactly at read_position, or None when that message is
        not cached (or it has no timestamp). An older cached message is never a boundary for newer messages."""
        read_position = max(0, int(read_position or 0))
        if read_position <= 0:
            return None
        row = self._one(
            "SELECT at FROM messages WHERE chat = ? AND position = ?"
            " ORDER BY at DESC, seq DESC LIMIT 1", chat, read_position)
        if row is None:
            return None
        try:
            value = float(row.get("at") or 0)
        except (TypeError, ValueError):
            return None
        return value if value > 0 else None

    def unread_messages(self, chat, read_position, unread, limit):
        """Up to limit newest unread non-system incoming messages of chat (never the signed-in user's own), oldest first.

        With a known read position, main-chat messages after it count. Topic replies all share one non-positive
        position (see inbox_topics), so the main-chat read position cannot order them: they count when their
        activity time (at) is newer than the cached main-chat message at read_position. When that exact boundary
        is not cached, the newest max(unread, 0) topic replies count instead while unread is positive. Without
        any read position, unread activity is the newest max(unread, 0) non-system messages by activity time,
        topic replies included."""
        read_position = max(0, int(read_position or 0))
        unread = max(0, int(unread or 0))
        limit = max(1, int(limit or 1))
        if read_position > 0:
            main = self._all(
                "SELECT * FROM messages WHERE chat = ? AND position > ? AND type != 'SYSTEM' AND mine = 0"
                " ORDER BY at DESC, position DESC, seq DESC LIMIT ?", chat, read_position, limit)
            boundary = self.read_boundary_at(chat, read_position)
            if boundary is not None:
                topic = self._all(
                    "SELECT * FROM messages WHERE chat = ? AND position <= 0 AND type != 'SYSTEM' AND mine = 0 AND at > ?"
                    " ORDER BY at DESC, seq DESC LIMIT ?", chat, boundary, limit)
            elif unread > 0:
                topic = self._all(
                    "SELECT * FROM messages WHERE chat = ? AND position <= 0 AND type != 'SYSTEM' AND mine = 0"
                    " ORDER BY at DESC, seq DESC LIMIT ?", chat, min(unread, limit))
            else:
                topic = []
            merged = {}
            for row in main + topic:
                merged.setdefault(row["seq"], row)
            ordered = sorted(merged.values(),
                             key=lambda r: (r.get("at") or 0, r.get("position") or 0, r.get("seq") or 0))
            return [_message(r) for r in ordered[-limit:]]
        if unread > 0:
            rows = self._all(
                "SELECT * FROM messages WHERE chat = ? AND type != 'SYSTEM' AND mine = 0"
                " ORDER BY at DESC, seq DESC, position DESC LIMIT ?", chat, min(unread, limit))
            return [_message(r) for r in reversed(rows)]
        return []

    def cached_positions(self, chat, lo, hi):
        """Main-chat positions in [lo, hi] that have a cached message of chat."""
        lo, hi = int(lo or 0), int(hi or 0)
        if hi < lo:
            return set()
        rows = self._all(
            "SELECT DISTINCT position FROM messages WHERE chat = ? AND position >= ? AND position <= ?",
            chat, lo, hi)
        return {r["position"] for r in rows}

    def inbox_topics(self, chat, since, limit):
        """Recent group messages partitioned by topic, with the empty key for chat-level traffic. They hold only the
        columns an inbox item is made of."""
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
            SELECT id, position, sender, sender_name, mine, type, text, at, parent, at_me, at_all, mentions, topic
            FROM ranked JOIN messages USING (seq)
            WHERE ranked.rank <= ? ORDER BY ranked.topic, ranked.rank DESC
            """, chat, since, limit)
        topics = {}
        for row in rows:
            topic = row.pop("topic")
            row["mentions"] = json.loads(row["mentions"])
            for flag in ("mine", "at_me", "at_all"):
                row[flag] = bool(row[flag])
            topics.setdefault(topic, []).append(row)
        return topics

    def topic_messages(self, chat, root, before, limit):
        root = str(root or "")
        if root in ("", "0"):
            return []
        rows = self._all(
            _TOPIC_MESSAGES_SQL,
            chat, root, before, before,
            chat, root, root, before, before,
            limit,
        )
        return [_message(row) for row in reversed(rows)]

    def oldest_position(self, chat):
        row = self._one("SELECT MIN(position) AS p FROM messages WHERE chat = ? AND position > 0", chat)
        return (row or {}).get("p") or 0

    def newest_position(self, chat):
        row = self._one("SELECT MAX(position) AS p FROM messages WHERE history_only = 0 AND chat = ?", chat)
        return (row or {}).get("p") or 0

    def newest_positions(self, chats):
        """Return {chat_id: newest positive non-history position} for chats in one indexed query."""
        ids = [str(c) for c in dict.fromkeys(chats) if c]
        if not ids:
            return {}
        out = {}
        for i in range(0, len(ids), 200):
            chunk = ids[i:i + 200]
            marks = ",".join("?" for _ in chunk)
            for row in self._all(
                "SELECT chat, MAX(position) AS p FROM messages"
                " WHERE history_only = 0 AND chat IN (%s) GROUP BY chat" % marks,
                *chunk,
            ):
                pos = int(row.get("p") or 0)
                if pos > 0:
                    out[row["chat"]] = pos
        return out

    def after(self, seq, limit, chats=None):
        """Up to limit messages kept after row seq, in the order they were kept. With chats, the first message of one
        chat more than that is the last."""
        rows, seen = [], set()
        with self._lock:
            for row in self._db.execute(
                    "SELECT * FROM messages WHERE history_only = 0 AND seq > ? ORDER BY seq LIMIT ?", (seq, limit)):
                rows.append(row)
                seen.add(row["chat"])
                if len(seen) - 1 == chats:
                    break
        return [_message(r) for r in rows]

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
            if gone > 0:
                self._db.execute(_FORGET)
            self._db.execute("DELETE FROM reactions WHERE id NOT IN (SELECT id FROM messages)")
            # A kept delivery is what stops a second handover of its ref, so every state outlives the hub's retries.
            # Keep one whose send still has no result: after a restart or a cross-day re-entry the same ref must not
            # be handed to the sender again, even past the one-day window. The sends row is the associated channel claim.
            self._db.execute(
                "DELETE FROM outbound_deliveries WHERE deadline < ?"
                " AND NOT EXISTS (SELECT 1 FROM sends WHERE key = outbound_deliveries.ref AND result IS NULL)",
                (time.time() - 86400,))
            self._db.execute("DELETE FROM outbound_echoes WHERE ref NOT IN (SELECT ref FROM outbound_deliveries)")
            self._db.execute(
                "DELETE FROM pending_reactions WHERE COALESCE(NULLIF(target, ''), request) NOT IN (SELECT id FROM messages)"
            )
            self._db.execute(
                "DELETE FROM active_reactions WHERE target NOT IN (SELECT id FROM messages) OR created_at < ?",
                (time.time() - ACTIVE_REACTION_TTL_SECONDS,),
            )
            self._db.execute("DELETE FROM guest_requests WHERE id NOT IN (SELECT id FROM messages)")
            self._db.execute("DELETE FROM trusted_requests WHERE id NOT IN (SELECT id FROM messages)")
            self._db.execute("DELETE FROM agent_delivery_modes WHERE request NOT IN (SELECT id FROM messages)")
            self._db.execute("DELETE FROM guest_pace WHERE updated_at < ?", (before_at,))
            self._db.execute("DELETE FROM reaction_triggers WHERE created_at < ?",
                             (min(before_at, time.time() - REACTION_TRIGGER_KEEP_SECONDS),))
            self._db.execute("DELETE FROM pending_agent_handovers WHERE created_at < ?", (before_at,))
            self._db.execute("DELETE FROM meta WHERE key GLOB 'route:*' AND substr(key, 7) NOT IN (SELECT id FROM messages)")
            self._db.commit()
            if gone > 0:
                self._db.execute("VACUUM")
            if gone > 0 or self._wal_checkpoint_pending:
                # VACUUM rebuilds the main file, but in WAL mode deleted frames can still sit in the -wal sidecar.
                # Verify busy == 0; when a reader blocks truncation, keep it pending for the next prune/flush/close.
                self._wal_checkpoint_pending = not self._checkpoint_wal()
            return gone

    def owner_reactions(self, ids, account=""):
        """The account's own reactions last read for messages ids: {id: (reaction types, when read)}.
        Unread ids and rows without a verified owning account are absent."""
        acct = str(account or "")
        if not ids or not acct:
            return {}
        rows = self._all(
            "SELECT * FROM reactions WHERE account = ? AND id IN (%s)" % ",".join("?" * len(ids)),
            acct, *ids,
        )
        return {r["id"]: (owner_reaction_keys(json.loads(r["mine"] or "[]")), r["checked_at"]) for r in rows}

    def set_owner_reactions(self, msg_id, types, checked_at, account=""):
        acct = str(account or "")
        if not acct:
            return
        self._do("INSERT INTO reactions (account, id, mine, checked_at) VALUES (?, ?, ?, ?)"
                 " ON CONFLICT (account, id) DO UPDATE SET mine = excluded.mine, checked_at = excluded.checked_at",
                 acct, msg_id, json.dumps(owner_reaction_keys(types), ensure_ascii=False), checked_at)

    def clear_owner_reactions(self, account=None):
        if account is None:
            self._do("DELETE FROM reactions")
        else:
            self._do("DELETE FROM reactions WHERE account = ?", str(account))

    def name(self, key):
        row = self._one("SELECT name FROM names WHERE id = ?", key)
        return row["name"] if row else ""

    def find_names(self, query):
        """Exact case-insensitive match by id or name in the local names cache."""
        q = str(query or "").strip()
        if not q:
            return []
        rows = self._all(
            "SELECT id, name FROM names WHERE lower(id) = lower(?) OR lower(name) = lower(?) LIMIT 5",
            q, q,
        )
        return [(r["id"], r["name"]) for r in rows]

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

    def record_sent_message(self, key, ident, account):
        """Durably record an echoed outgoing message id so sent_message recognizes it."""
        self._do("INSERT OR IGNORE INTO sends (key, result, account) VALUES (?, ?, ?)", key, ident, account)

    def create_outbound_delivery(self, compose):
        """Persist an external-delivery offer before it is handed out. A ref is offered once.

        compose gets the time and gives the row, or None to offer nothing after all; what it gave is returned. It runs
        in the transaction that writes the row: what it reads from this store, such as whether a message was recalled,
        cannot change before the offer exists. It must not write itself.

        created_at is when Feishu says the request was sent: no older message can be the echo of its answer, and
        neither can one that is already stored (after_seq). anchor is where the answer goes: MAIN_STREAM or its topic.
        topic_group says whether the chat is a topic group, None when that is not known. mentions are the names of the
        people the answer mentions, {account: [name, …]}; where they are is in the fingerprint.
        """
        with self._writing() as now:
            row = compose(now)
            if row is not None:
                self._db.execute(
                    "INSERT INTO outbound_deliveries (ref, account, chat, anchor, request, fingerprint, extension,"
                    " created_at, deadline, mentions, topic_group, after_seq)"
                    " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, (SELECT COALESCE(MAX(seq), 0) FROM messages))",
                    (row["ref"], row["account"], row["chat"], row["anchor"], row["request"], row["fingerprint"],
                     row["extension"], row["created_at"], row["deadline"],
                     json.dumps(row.get("mentions") or {}, ensure_ascii=False), row.get("topic_group")))
            return row

    def outbound_delivery(self, ref):
        return self._one("SELECT * FROM outbound_deliveries WHERE ref = ?", ref)

    def expire_outbound_delivery(self, ref):
        """Close an offer at its deadline, or one that failed, before larkx sends the answer itself; from then on it may
        be out. False when that is not this caller's to do. One that did not fail may have been sent all the same, so an
        echo may still be its."""
        return self._do("UPDATE outbound_deliveries SET state = 'closed', expired = (state = 'offered')"
                        " WHERE ref = ? AND state IN ('offered', 'failed')", ref) > 0

    def settle_outbound_delivery(self, ref, state, *, message_id="", fingerprint=""):
        """End an offer as succeeded, or as failed when nothing was sent; fingerprint replaces the offered text's when
        another was sent. Returns the refs of the deliveries this confirms: an undecided echo that cannot be this
        one's is another's. None when the offer is over already."""
        with self._writing() as now:
            row = self._db.execute(
                "SELECT fingerprint FROM outbound_deliveries WHERE ref = ? AND state = 'offered' AND deadline > ?",
                (ref, now)).fetchone()
            if row is None:
                return None
            self._db.execute(
                "UPDATE outbound_deliveries SET state = ?, message_id = ?, fingerprint = ?"
                " WHERE ref = ? AND state = 'offered'", (state, message_id, fingerprint or row["fingerprint"], ref))
            own = message_id and self._db.execute(
                "SELECT 1 FROM outbound_echoes WHERE message_id = ?", (message_id,)).fetchone()
            if own or state == "failed" or fingerprint not in ("", row["fingerprint"]):
                self._db.execute("DELETE FROM outbound_echoes WHERE ref = ?", (ref,))
            if own:
                self._db.execute("DELETE FROM outbound_echoes WHERE message_id = ?", (message_id,))
                self._db.execute("INSERT INTO outbound_echoes (message_id, ref) VALUES (?, ?)", (message_id, ref))
            return self._confirm_echoed(now)

    def reclaim_send(self, key, account, owner):
        """Take over the unfinished claim of an earlier process once its external delivery has ended."""
        self._do("UPDATE sends SET owner = ? WHERE key = ? AND account = ? AND result IS NULL", owner, key, account)

    def take_over_failed_send(self, key, account, owner):
        """Give the claim of an answer that failed to owner, who then sends it. True for one caller only, and never for
        a closed delivery: larkx may have sent that one, and earlier versions closed failed ones as well."""
        with self._writing():
            taken = self._db.execute(
                "UPDATE sends SET owner = ? WHERE key = ? AND account = ? AND result IS NULL"
                " AND EXISTS (SELECT 1 FROM outbound_deliveries WHERE ref = key AND state = 'failed')",
                (owner, key, account)).rowcount > 0
            if taken:
                self._db.execute("UPDATE outbound_deliveries SET state = 'closed' WHERE ref = ?", (key,))
            return taken

    def _awaiting(self, account, chat, fingerprints, message_id, at, now):
        """The deliveries a message may be the echo of as far as its words, time and id say, oldest first."""
        rows = self._db.execute(
            "SELECT ref, anchor, topic_group, request, fingerprint, mentions, message_id, " + _OPEN + " AS open"
            " FROM outbound_deliveries"
            " WHERE account = :account AND chat = :chat AND matched_at = 0"
            " AND (open OR (state = 'offered' OR expired) AND deadline >= :at)"
            " AND NOT EXISTS (SELECT 1 FROM sends WHERE key = 'external-echo:' || :id)"
            " AND (message_id = :id OR anchor != '' AND " + _BY_WORDS + " AND created_at <= :at"
            "  AND NOT EXISTS (SELECT 1 FROM messages WHERE id = :id AND seq <= after_seq)"
            "  AND NOT EXISTS (SELECT 1 FROM sends WHERE result = :id AND account = :account))"
            " ORDER BY created_at, rowid",
            {"account": account, "chat": chat, "now": now, "id": message_id, "at": at}).fetchall()
        return [r for r in rows if r["message_id"] == message_id] or [
            r for r in rows if any(same_answer(r["fingerprint"], f, delivery_mentions(r)) for f in fingerprints)]

    def awaits_external_echo(self, account, chat, fingerprints, message_id, *, at):
        """The deliveries consume_external_echo could take the message for; where it stands is worth finding out only
        when there are any."""
        with self._lock:
            return self._awaiting(account, chat, fingerprints, message_id, at, self.clock())

    def consume_external_echo(self, account, chat, fingerprints, message_id, *, anchor, quote, at):
        """Take a read-back message as the echo of an external delivery. None when it is none, else the confirmed refs.

        The receipt decides when it names this very message. Otherwise account, chat, words and place must fit: the
        same topic, or for an answer in the main stream no quote or one of the request; inside a topic a quoted request
        tells two answers apart. History is read too, so the message must be sent (at, Feishu's time, 0 when it gave
        none) no earlier than the request and must not have confirmed another delivery. An offer matches until its
        deadline; a confirmed delivery matches however late its echo is read. The received id is recorded in the sends
        ledger, which outlives the delivery row.

        An echo that fits several deliveries is kept in outbound_echoes and confirms none of them until a report, a
        failure or another echo decides (_confirm_echoed). One past its deadline is no match by itself, but the echo
        may be its as well as an open one's. The clock says so, not expire_outbound_delivery: whoever waits may get to
        that late, or only when the hub asks again after a restart.
        """
        with self._writing() as now:
            fits = self._awaiting(account, chat, fingerprints, message_id, at, now)
            if not any(r["message_id"] == message_id for r in fits):
                fits = [r for r in fits if r["anchor"] == anchor]
                quoted = [r for r in fits if quote and r["request"] == quote]
                if quoted or quote and anchor == MAIN_STREAM:
                    fits = quoted
            if not any(r["open"] for r in fits):
                return None
            self._db.execute("INSERT INTO sends (key, result, account) VALUES (?, ?, ?)",
                             ("external-echo:" + message_id, message_id, account))
            self._db.executemany("INSERT INTO outbound_echoes (message_id, ref) VALUES (?, ?)",
                                 [(message_id, r["ref"]) for r in fits])
            return self._confirm_echoed(now)

    def _confirm_echoed(self, now):
        """Confirm, inside the caller's transaction, each delivery that the undecided echoes cannot do without: if it
        had not been sent, one of them would be nobody's. Returns the refs. What is left does not depend on the order
        in which echoes, reports and failures came in. One past its deadline only gets its echo and keeps its state:
        larkx sends it itself, and whoever waits for it still has to close it."""
        fits, is_open = {}, {}
        # A delivery known to be sent comes first: its echo is the one to expect.
        for row in self._db.execute(
                "SELECT e.message_id, e.ref, " + _OPEN + " AS open FROM outbound_echoes e"
                " JOIN outbound_deliveries d ON d.ref = e.ref AND (d.message_id = e.message_id OR " + _BY_WORDS + ")"
                " ORDER BY state != 'succeeded', e.rowid", {"now": now}):
            fits.setdefault(row["message_id"], []).append(row["ref"])
            is_open[row["ref"]] = row["open"]
        pairs = _pair_echoes(fits)
        confirmed = [ref for ref in pairs if len(_pair_echoes(fits, without=ref)) < len(pairs)]
        for ref in confirmed:
            self._db.execute(
                "UPDATE outbound_deliveries SET state = CASE WHEN ? THEN 'succeeded' ELSE state END,"
                " matched_at = ?, message_id = COALESCE(NULLIF(message_id, ''), ?)"
                " WHERE ref = ? AND matched_at = 0", (is_open[ref], now, pairs[ref], ref))
            self._db.execute("DELETE FROM outbound_echoes WHERE ref = ?", (ref,))
        return [ref for ref in confirmed if is_open[ref]]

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

    def defer_reaction(self, account, request, receipt, target=""):
        """Retries and split replies share one receipt for this account and request."""
        target = str(target or request)
        with self._lock, self._db:
            self._db.execute(
                "INSERT OR IGNORE INTO pending_reactions (account, request, receipt, target) VALUES (?, ?, ?, ?)",
                (account, request, receipt, target),
            )
            return self._db.execute("SELECT receipt FROM pending_reactions WHERE account = ? AND request = ?",
                                    (account, request)).fetchone()["receipt"]

    def pending_reaction(self, account, receipt):
        """An absent row is settled. Hide the request when its account is signed out."""
        return self._one(
            "SELECT CASE WHEN account = ? THEN request END AS request,"
            " CASE WHEN account = ? THEN COALESCE(NULLIF(target, ''), request) END AS target"
            " FROM pending_reactions WHERE receipt = ?",
            account, account, receipt,
        )

    def clear_reaction(self, account, request):
        self._do("DELETE FROM pending_reactions WHERE account = ? AND request = ?", account, request)

    def has_pending_reactions_for_target(self, account, target):
        """True when any pending work receipt remains for this account on target message id."""
        return self._one(
            "SELECT 1 FROM pending_reactions WHERE account = ?"
            " AND COALESCE(NULLIF(target, ''), request) = ? LIMIT 1",
            account, str(target),
        ) is not None

    def start_active_reaction(self, account, target, request, fold_key, now):
        """Persist an in-flight progress reaction with monotonic hand-over order across restarts."""
        with self._lock, self._db:
            self._db.execute(
                "DELETE FROM active_reactions WHERE account = ? AND request = ?",
                (account, str(request)),
            )
            self._db.execute(
                "INSERT INTO active_reactions (account, target, request, fold_key, created_at)"
                " VALUES (?, ?, ?, ?, ?)",
                (account, str(target), str(request), str(fold_key or ""), float(now)),
            )

    def set_active_reaction_fold_key(self, account, request, fold_key):
        self._do(
            "UPDATE active_reactions SET fold_key = ? WHERE account = ? AND request = ?",
            str(fold_key or ""), account, str(request),
        )

    def remove_active_reaction(self, account, request):
        self._do("DELETE FROM active_reactions WHERE account = ? AND request = ?", account, str(request))

    def settle_active_reaction(self, account, target, request):
        """Remove request from active_reactions together with any strictly earlier unanswered runs on the same
        (account, target, fold_key) that the hub may have folded into request. Never touches pending_reactions."""
        with self._lock, self._db:
            row = self._db.execute(
                "SELECT seq, fold_key FROM active_reactions WHERE account = ? AND request = ?",
                (account, str(request)),
            ).fetchone()
            self._db.execute(
                "DELETE FROM active_reactions WHERE account = ? AND request = ?",
                (account, str(request)),
            )
            if row is not None and row["fold_key"]:
                self._db.execute(
                    "DELETE FROM active_reactions WHERE account = ? AND target = ? AND fold_key = ? AND seq < ?",
                    (account, str(target), row["fold_key"], row["seq"]),
                )

    def has_open_reactions_for_target(self, account, target, now=None):
        """True when any non-expired active run or deferred work receipt remains for (account, target)."""
        cutoff = (time.time() if now is None else float(now)) - ACTIVE_REACTION_TTL_SECONDS
        with self._lock:
            has_active = self._db.execute(
                "SELECT 1 FROM active_reactions WHERE account = ? AND target = ? AND created_at >= ? LIMIT 1",
                (account, str(target), cutoff),
            ).fetchone() is not None
            if has_active:
                return True
            return self._db.execute(
                "SELECT 1 FROM pending_reactions WHERE account = ?"
                " AND COALESCE(NULLIF(target, ''), request) = ? LIMIT 1",
                (account, str(target)),
            ).fetchone() is not None

    def claim_reaction_trigger(self, account, message, emoji, request, chat, now):
        """Takes one (account, message, emoji) for a hand-over; False when it was taken before, by an earlier run too.
        Only one whose hand-over failed can be taken again."""
        chat = str(chat or "").strip()
        with self._lock, self._db:
            cur = self._db.execute(
                "INSERT INTO reaction_triggers (account, message, emoji, request, reply_target, chat, state, created_at)"
                " VALUES (?, ?, ?, ?, '', ?, 'claimed', ?)"
                " ON CONFLICT (account, message, emoji) DO UPDATE SET state = 'claimed',"
                " chat = excluded.chat, created_at = excluded.created_at"
                " WHERE reaction_triggers.state = 'failed'",
                (account, message, emoji, request, chat, now))
            return cur.rowcount > 0

    def finish_reaction_trigger(self, request, handed):
        self._do("UPDATE reaction_triggers SET state = ? WHERE request = ?", "handed" if handed else "failed", request)

    def reaction_triggered(self, account, message, emoji):
        return self._one("SELECT 1 FROM reaction_triggers WHERE account = ? AND message = ? AND emoji = ?"
                         " AND state != 'failed'", account, message, emoji) is not None

    def reaction_request(self, request):
        """The trigger a hub answer belongs to, by the request id it was handed over under."""
        row = self._one("SELECT * FROM reaction_triggers WHERE request = ?", request)
        return dict(row) if row else None

    def newest_messages(self, since, limit):
        """(id, chat, at) of the latest stored messages sent since then, newest first. Bounded by row number, so a large
        store is not scanned."""
        return self._all(
            "SELECT id, chat, at FROM (SELECT * FROM messages ORDER BY seq DESC LIMIT ?)"
            " WHERE at >= ? AND type != 'SYSTEM' AND recalled = 0 AND deleted = 0 ORDER BY at DESC, seq DESC LIMIT ?",
            limit * 5, since, limit)

    def register_guest_request(self, msg_id, chat, sender, created_at, account=""):
        """Records a request handed to the hub. The row is durable so a later answer can be checked after a restart."""
        self._do(
            "INSERT INTO guest_requests (id, chat, sender, claimed, created_at, account) VALUES (?, ?, ?, 0, ?, ?)"
            " ON CONFLICT (id) DO UPDATE SET chat = excluded.chat, sender = excluded.sender,"
            " account = CASE WHEN guest_requests.account = '' THEN excluded.account ELSE guest_requests.account END",
            msg_id, chat, sender, created_at, str(account or ""))

    def guest_request(self, msg_id):
        return self._one("SELECT * FROM guest_requests WHERE id = ?", msg_id)

    def guest_chain_messages(self, chat, root, req_id):
        """Messages in the same DM that reply directly to req_id or share its verified quote root, oldest first."""
        rows = self._all(
            "SELECT * FROM messages WHERE chat = ? AND ("
            "parent = ? OR (? != '' AND root = ?)) ORDER BY position ASC, at ASC, seq ASC",
            str(chat), str(req_id), str(root or ""), str(root or ""))
        return [_message(r) for r in rows]

    def mark_guest_answered(self, msg_id):
        """Marks that an answer was sent; delivery idempotency itself stays in the sends table keyed by ref."""
        self._do("UPDATE guest_requests SET claimed = 1 WHERE id = ?", msg_id)

    def mark_guest_held(self, msg_id):
        """A draft for this request waits for the owner: an answer sent for it later is one the owner approved."""
        self._do("UPDATE guest_requests SET held = 1 WHERE id = ?", msg_id)

    def mark_guest_yielded(self, msg_id):
        """The owner took the conversation over: an answer still being written for this request is not sent."""
        self._do("UPDATE guest_requests SET yielded = 1 WHERE id = ?", msg_id)

    def guest_pace(self, account):
        return self._all("SELECT * FROM guest_pace WHERE account = ? ORDER BY updated_at", account)

    def save_guest_pace(self, account, chat, topic, state, now):
        """Keeps one conversation's pacing state, or forgets it when state is None."""
        if state is None:
            self._do("DELETE FROM guest_pace WHERE account = ? AND chat = ? AND topic = ?", account, chat, topic)
            return
        self._do("INSERT INTO guest_pace (account, chat, topic, state, updated_at) VALUES (?, ?, ?, ?, ?)"
                 " ON CONFLICT (account, chat, topic) DO UPDATE SET state = excluded.state,"
                 " updated_at = excluded.updated_at",
                 account, chat, topic, json.dumps(state, ensure_ascii=False), now)

    def clear_guest_pace(self, keep_account=""):
        self._do("DELETE FROM guest_pace WHERE account != ?", keep_account)

    def own_messages_since(self, chat, at):
        """The signed-in user's own messages of chat sent at or after at, oldest first; AI answers are among them."""
        rows = self._all("SELECT * FROM messages WHERE chat = ? AND mine = 1 AND type != 'SYSTEM' AND at >= ?"
                         " ORDER BY at ASC, seq ASC", chat, float(at or 0))
        return [_message(r) for r in rows]

    def own_messages(self, chat, limit):
        """The signed-in user's own newest messages of chat, newest first; AI answers are among them."""
        return [_message(r) for r in self._all("SELECT * FROM messages WHERE chat = ? AND mine = 1 AND type != 'SYSTEM'"
                                               " ORDER BY at DESC, seq DESC LIMIT ?", chat, limit)]

    def send_result(self, key):
        """What the send taken under key ended with ("" while unresolved), or None when there was none."""
        row = self._one("SELECT result FROM sends WHERE key = ?", key)
        return None if row is None else row["result"] or ""

    def register_trusted_request(self, msg_id, chat, sender, scope, trigger, created_at, account=""):
        """Records a trusted-sender full /agent request handed to the hub so channel.send can verify it across restarts."""
        self._do(
            "INSERT INTO trusted_requests (id, chat, sender, scope, trigger, created_at, account)"
            " VALUES (?, ?, ?, ?, ?, ?, ?)"
            " ON CONFLICT (id) DO UPDATE SET chat = excluded.chat, sender = excluded.sender,"
            " scope = excluded.scope, trigger = excluded.trigger,"
            " account = CASE WHEN trusted_requests.account = '' THEN excluded.account ELSE trusted_requests.account END",
            msg_id, chat, sender, scope, trigger, created_at, str(account or ""))

    def trusted_request(self, msg_id):
        return self._one("SELECT * FROM trusted_requests WHERE id = ?", msg_id)

    def record_agent_delivery_mode(self, request_id, *, account, chat, sender, mode, source_text="", created_at=0):
        """Persist the inbound owner decision once; later message edits cannot rewrite it."""
        self._do(
            "INSERT OR IGNORE INTO agent_delivery_modes"
            " (request, account, chat, sender, delivery_mode, source_text, created_at)"
            " VALUES (?, ?, ?, ?, ?, ?, ?)",
            str(request_id), str(account or ""), str(chat or ""), str(sender or ""), str(mode),
            str(source_text or ""), float(created_at or 0),
        )

    def agent_delivery_mode(self, request_id):
        return self._one("SELECT * FROM agent_delivery_modes WHERE request = ?", str(request_id))

    def save_pending_agent_handover(self, msg_id, account, chat, payload, created_at):
        """Persist an in-flight /agent handover so an unexpected restart can recover it within the freshness window."""
        self._do(
            "INSERT INTO pending_agent_handovers (id, account, chat, payload, created_at)"
            " VALUES (?, ?, ?, ?, ?)"
            " ON CONFLICT (id) DO UPDATE SET account = excluded.account, chat = excluded.chat,"
            " payload = excluded.payload, created_at = excluded.created_at",
            str(msg_id), str(account or ""), str(chat or ""),
            json.dumps(payload, ensure_ascii=False), float(created_at or 0),
        )

    def delete_pending_agent_handover(self, msg_id):
        """Remove a pending /agent handover once channel.receive succeeds or terminates."""
        self._do("DELETE FROM pending_agent_handovers WHERE id = ?", str(msg_id))

    def pending_agent_handovers(self, account, min_created_at):
        """Return still-fresh pending /agent handovers for account, oldest first."""
        acct = str(account or "")
        if not acct:
            return []
        rows = self._all(
            "SELECT id, account, chat, payload, created_at FROM pending_agent_handovers"
            " WHERE account = ? AND created_at >= ? ORDER BY created_at ASC, id ASC",
            acct, float(min_created_at or 0),
        )
        out = []
        for row in rows:
            try:
                payload = json.loads(row["payload"] or "{}")
            except (TypeError, ValueError):
                self.delete_pending_agent_handover(row["id"])
                continue
            if not isinstance(payload, dict):
                self.delete_pending_agent_handover(row["id"])
                continue
            out.append({
                "id": row["id"],
                "account": row["account"],
                "chat": row["chat"],
                "payload": payload,
                "created_at": row["created_at"],
            })
        return out

    def prune_pending_agent_handovers(self, before_at):
        """Drop expired pending /agent handover records older than before_at."""
        return self._do("DELETE FROM pending_agent_handovers WHERE created_at < ?", float(before_at or 0))

    def clear_pending_agent_handovers(self, account=None):
        """Clear pending /agent handovers for one account (or all when account is None)."""
        if account is None:
            self._do("DELETE FROM pending_agent_handovers")
        else:
            self._do("DELETE FROM pending_agent_handovers WHERE account = ?", str(account))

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


def delivery_mentions(row):
    """The people an offered answer mentions, {account: [name, …]}."""
    return json.loads(row["mentions"] or "{}")


def _pair_echoes(fits, without=None):
    """Give as many echoes as possible a delivery of their own: {ref: message id}, from {message id: refs it fits}."""
    pairs = {}

    def place(ident, tried):
        refs = [ref for ref in fits[ident] if ref != without and ref not in tried]
        tried.update(refs)
        for ref in sorted(refs, key=pairs.__contains__):  # A free one before one whose echo has to move.
            if ref not in pairs or place(pairs[ref], tried):
                pairs[ref] = ident
                return True
        return False

    for ident in fits:
        place(ident, set())
    return pairs


def said_kind(m):
    """What a message as it came in says its chat is: dm, group, unknown when it says something else, "" when nothing."""
    kind = m.get("chat_kind")
    if m.get("chat_kind_unknown"):
        return "unknown"
    return kind if kind in ("dm", "group") else "unknown" if kind else ""


def _message(row):
    if row is None:
        return None
    row = dict(row)
    row["media"] = json.loads(row.get("media") or "[]")
    row["mentions"] = json.loads(row.get("mentions") or "[]")
    try:
        parts = json.loads(row.get("parts") or "[]")
    except (TypeError, ValueError):
        parts = []
    row["parts"] = parts if isinstance(parts, list) else []
    row["mine"] = bool(row.get("mine"))
    row["at_me"] = bool(row.get("at_me"))
    row["at_all"] = bool(row.get("at_all"))
    row["recalled"] = bool(row.get("recalled"))
    row["deleted"] = bool(row.get("deleted"))
    row["in_topic"] = bool(row.get("in_topic"))
    row["at_missing"] = bool(row.get("at_missing"))
    return row
