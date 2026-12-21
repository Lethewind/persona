"""The plugin's SQLite database: groups, readable messages under a local monotonic seq, Agents and their pending
confirmations, Inbox state and sync cursors. One writer at a time (an RLock); no network call holds it."""
import contextlib
import json
import os
import sqlite3
import threading
import time

SCHEMA = """
CREATE TABLE IF NOT EXISTS meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS groups (
  account_id TEXT NOT NULL,
  group_id TEXT NOT NULL,
  title TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT 'group',
  upstream_kind INTEGER NOT NULL DEFAULT 0,
  workspace_id TEXT NOT NULL DEFAULT '',
  workspace_name TEXT NOT NULL DEFAULT '',
  claw_id TEXT NOT NULL DEFAULT '',
  is_pinned INTEGER NOT NULL DEFAULT 0 CHECK (is_pinned IN (0, 1)),
  is_project INTEGER NOT NULL DEFAULT 0 CHECK (is_project IN (0, 1)),
  is_agent_dm INTEGER NOT NULL DEFAULT 0 CHECK (is_agent_dm IN (0, 1)),
  is_archived INTEGER NOT NULL DEFAULT 0 CHECK (is_archived IN (0, 1)),
  in_scope INTEGER NOT NULL DEFAULT 0 CHECK (in_scope IN (0, 1)),
  muted INTEGER NOT NULL DEFAULT -1 CHECK (muted IN (-1, 0, 1)),
  unread INTEGER NOT NULL DEFAULT 0,
  running INTEGER NOT NULL DEFAULT 0 CHECK (running IN (0, 1)),
  at_message_id TEXT NOT NULL DEFAULT '',
  at_ms INTEGER NOT NULL DEFAULT 0,
  last_message_at_ms INTEGER NOT NULL DEFAULT 0,
  last_message_preview TEXT NOT NULL DEFAULT '',
  last_msg_id TEXT NOT NULL DEFAULT '',
  last_msg_sender_id TEXT NOT NULL DEFAULT '',
  last_msg_sender_name TEXT NOT NULL DEFAULT '',
  last_message_seq INTEGER NOT NULL DEFAULT 0,
  seen_marker TEXT NOT NULL DEFAULT '',
  synced_marker TEXT NOT NULL DEFAULT '',
  inbox_baseline_seq INTEGER NOT NULL DEFAULT -1,
  history_watermark_at_ms INTEGER NOT NULL DEFAULT 0,
  history_done INTEGER NOT NULL DEFAULT 0 CHECK (history_done IN (0, 1)),
  history_checked_at_ms INTEGER NOT NULL DEFAULT 0,
  url TEXT NOT NULL DEFAULT '',
  created_at_ms INTEGER NOT NULL,
  updated_at_ms INTEGER NOT NULL,
  PRIMARY KEY (account_id, group_id)
);

CREATE INDEX IF NOT EXISTS groups_list
  ON groups (account_id, is_pinned DESC, last_message_at_ms DESC, group_id);
CREATE INDEX IF NOT EXISTS groups_project
  ON groups (account_id, is_project, last_message_at_ms DESC);

CREATE TABLE IF NOT EXISTS messages (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id TEXT NOT NULL,
  scope TEXT NOT NULL CHECK (scope IN ('group', 'agent')),
  group_id TEXT NOT NULL DEFAULT '',
  agent_id TEXT NOT NULL DEFAULT '',
  thread_id TEXT NOT NULL DEFAULT '',
  parent_id TEXT NOT NULL DEFAULT '',
  message_id TEXT NOT NULL,
  upstream_position TEXT NOT NULL DEFAULT '',
  sender_id TEXT NOT NULL DEFAULT '',
  sender_name TEXT NOT NULL DEFAULT '',
  sender_kind TEXT NOT NULL DEFAULT '',
  mine INTEGER NOT NULL DEFAULT 0 CHECK (mine IN (0, 1)),
  mentioned INTEGER NOT NULL DEFAULT 0 CHECK (mentioned IN (0, 1)),
  mentioned_all INTEGER NOT NULL DEFAULT 0 CHECK (mentioned_all IN (0, 1)),
  type TEXT NOT NULL DEFAULT 'TEXT',
  message_type TEXT NOT NULL DEFAULT '',
  text TEXT NOT NULL DEFAULT '',
  sent_at_ms INTEGER NOT NULL CHECK (sent_at_ms > 0),
  url TEXT NOT NULL DEFAULT '',
  discovery TEXT NOT NULL DEFAULT 'live'
    CHECK (discovery IN ('live', 'history', 'gap', 'agent')),
  extra_json TEXT NOT NULL DEFAULT '{}',
  created_at_ms INTEGER NOT NULL,
  UNIQUE (account_id, scope, group_id, agent_id, message_id),
  CHECK (
    (scope = 'group' AND group_id <> '' AND agent_id = '')
    OR
    (scope = 'agent' AND agent_id <> '' AND group_id = '')
  )
);

CREATE INDEX IF NOT EXISTS messages_archive
  ON messages (account_id, seq);
CREATE INDEX IF NOT EXISTS messages_group_time
  ON messages (account_id, group_id, thread_id, sent_at_ms DESC, seq DESC);
CREATE INDEX IF NOT EXISTS messages_group_all_time
  ON messages (account_id, group_id, sent_at_ms DESC, seq DESC);

CREATE TABLE IF NOT EXISTS agents (
  account_id TEXT NOT NULL,
  agent_id TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT '',
  main_session_id TEXT NOT NULL DEFAULT '',
  framework TEXT NOT NULL DEFAULT '',
  deploy_type INTEGER NOT NULL DEFAULT 0,
  is_listed INTEGER NOT NULL DEFAULT 0 CHECK (is_listed IN (0, 1)),
  project_id TEXT NOT NULL DEFAULT '',
  project_name TEXT NOT NULL DEFAULT '',
  health TEXT NOT NULL DEFAULT 'unknown',
  state TEXT NOT NULL DEFAULT 'unknown',
  state_raw TEXT NOT NULL DEFAULT '',
  last_active_at_ms INTEGER NOT NULL DEFAULT 0,
  last_sync_at_ms INTEGER NOT NULL DEFAULT 0,
  url TEXT NOT NULL DEFAULT '',
  blocker_code TEXT NOT NULL DEFAULT '',
  blocker_message TEXT NOT NULL DEFAULT '',
  blocker_since_ms INTEGER NOT NULL DEFAULT 0,
  pending_count INTEGER NOT NULL DEFAULT 0 CHECK (pending_count >= 0),
  inbox_epoch INTEGER NOT NULL DEFAULT 0 CHECK (inbox_epoch >= 0),
  created_at_ms INTEGER NOT NULL,
  updated_at_ms INTEGER NOT NULL,
  PRIMARY KEY (account_id, agent_id)
);

CREATE INDEX IF NOT EXISTS agents_state
  ON agents (account_id, state, last_active_at_ms DESC, agent_id);

CREATE TABLE IF NOT EXISTS agent_pending (
  account_id TEXT NOT NULL,
  agent_id TEXT NOT NULL,
  request_id TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT 'at' CHECK (source IN ('at', 'card')),
  group_id TEXT NOT NULL DEFAULT '',
  message_id TEXT NOT NULL DEFAULT '',
  conversation_id TEXT NOT NULL DEFAULT '',
  interrupt_id TEXT NOT NULL DEFAULT '',
  question_id TEXT NOT NULL DEFAULT '',
  turn_id TEXT NOT NULL DEFAULT '',
  task_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  requested_at_ms INTEGER NOT NULL,
  expires_at_ms INTEGER NOT NULL DEFAULT 0,
  url TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending'
    CHECK (status IN ('pending', 'resolved', 'expired', 'dismissed')),
  missing_rounds INTEGER NOT NULL DEFAULT 0,
  first_seen_at_ms INTEGER NOT NULL,
  last_seen_at_ms INTEGER NOT NULL,
  resolved_at_ms INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (account_id, agent_id, request_id),
  FOREIGN KEY (account_id, agent_id)
    REFERENCES agents (account_id, agent_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS agent_pending_open
  ON agent_pending (account_id, status, requested_at_ms, agent_id);

CREATE TABLE IF NOT EXISTS inbox_state (
  thread TEXT PRIMARY KEY,
  account_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  activity_key TEXT NOT NULL,
  last_key TEXT NOT NULL DEFAULT '',
  last_at_ms INTEGER NOT NULL DEFAULT 0,
  is_open INTEGER NOT NULL DEFAULT 1 CHECK (is_open IN (0, 1)),
  done_reason TEXT NOT NULL DEFAULT '',
  done_at_ms INTEGER NOT NULL DEFAULT 0,
  updated_at_ms INTEGER NOT NULL,
  UNIQUE (account_id, activity_key)
);

CREATE TABLE IF NOT EXISTS sync_cursors (
  account_id TEXT NOT NULL,
  scope TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('live', 'history', 'agents', 'control')),
  cursor TEXT NOT NULL DEFAULT '',
  watermark_at_ms INTEGER NOT NULL DEFAULT 0,
  last_seq INTEGER NOT NULL DEFAULT 0,
  state TEXT NOT NULL DEFAULT 'idle'
    CHECK (state IN ('idle', 'syncing', 'backoff', 'done', 'blocked', 'error')),
  attempt INTEGER NOT NULL DEFAULT 0,
  retry_at_ms INTEGER NOT NULL DEFAULT 0,
  last_error_code TEXT NOT NULL DEFAULT '',
  lease_until_ms INTEGER NOT NULL DEFAULT 0,
  updated_at_ms INTEGER NOT NULL,
  PRIMARY KEY (account_id, scope)
);

CREATE TABLE IF NOT EXISTS attachments (
  account_id TEXT NOT NULL,
  group_id TEXT NOT NULL,
  thread_id TEXT NOT NULL DEFAULT '',
  message_id TEXT NOT NULL,             -- the original message (different for a referenced file)
  owner_message_id TEXT NOT NULL,       -- the message whose files[]/reference_message carried it
  ordinal INTEGER NOT NULL DEFAULT 0,
  key TEXT NOT NULL,
  kind TEXT NOT NULL DEFAULT 'file',
  name TEXT NOT NULL DEFAULT '',
  mime TEXT NOT NULL DEFAULT 'application/octet-stream',
  size INTEGER,
  downloadable INTEGER NOT NULL DEFAULT 0 CHECK (downloadable IN (0, 1)),
  is_reference INTEGER NOT NULL DEFAULT 0 CHECK (is_reference IN (0, 1)),
  source TEXT NOT NULL DEFAULT 'file',
  inline_index INTEGER NOT NULL DEFAULT -1,
  sent_at_ms INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (account_id, group_id, owner_message_id, message_id, key)
);

CREATE INDEX IF NOT EXISTS attachments_owner
  ON attachments (account_id, group_id, owner_message_id);
CREATE INDEX IF NOT EXISTS attachments_message
  ON attachments (account_id, group_id, message_id, key);

-- Deliberately isolated: no tool output, archive, log or error reads this table except the downloader.
CREATE TABLE IF NOT EXISTS attachment_locators (
  account_id TEXT NOT NULL,
  group_id TEXT NOT NULL,
  message_id TEXT NOT NULL,
  key TEXT NOT NULL,
  file_uri TEXT NOT NULL DEFAULT '',
  updated_at_ms INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (account_id, group_id, message_id, key)
);

CREATE TABLE IF NOT EXISTS attachment_cache (
  ref_hash TEXT PRIMARY KEY,
  path TEXT NOT NULL,
  size INTEGER NOT NULL,
  mime TEXT NOT NULL DEFAULT '',
  sha256 TEXT NOT NULL DEFAULT '',
  downloaded_at_ms INTEGER NOT NULL,
  last_used_at_ms INTEGER NOT NULL
);
"""

MESSAGE_COLUMNS = ("thread_id", "parent_id", "message_id", "upstream_position", "sender_id", "sender_name",
                   "sender_kind", "mine", "mentioned", "mentioned_all", "type", "message_type", "text", "sent_at_ms",
                   "url", "extra_json")


def now_ms():
    return int(time.time() * 1000)


def _private_file(path):
    """Creates path 0600 when it is not there, and makes it 0600 when it is."""
    fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o600)
    os.close(fd)
    os.chmod(path, 0o600)


class Store:
    def __init__(self, path):
        d = os.path.dirname(os.path.abspath(path))
        os.makedirs(d, mode=0o700, exist_ok=True)
        os.chmod(d, 0o700)
        _private_file(path)
        self.path = path
        self.lock = threading.RLock()
        self.db = sqlite3.connect(path, check_same_thread=False, isolation_level=None)
        self.db.row_factory = sqlite3.Row
        with self.lock:
            self.db.execute("PRAGMA journal_mode = WAL")
            self.db.execute("PRAGMA synchronous = NORMAL")
            self.db.execute("PRAGMA foreign_keys = ON")
            self.db.execute("PRAGMA secure_delete = ON")
            old_version = self.db.execute("PRAGMA user_version").fetchone()[0]
            had_v1_schema = self.db.execute(
                "SELECT 1 FROM sqlite_master WHERE type='table' AND name='messages'").fetchone() is not None
            self.db.executescript(SCHEMA)
            if old_version < 2:
                self._migrate_pending_columns()
                if had_v1_schema:
                    self._scrub_legacy_text()
                self.db.execute("PRAGMA user_version = 2")
        if old_version < 2 and had_v1_schema:
            # UPDATE leaves old bytes in WAL/free pages; truncate WAL and rebuild the file after sanitizing v1 text.
            try:
                self.db.execute("PRAGMA wal_checkpoint(TRUNCATE)")
            except sqlite3.Error:
                pass
            try:
                self.db.execute("VACUUM")
            except sqlite3.Error:
                pass
        try:
            os.chmod(path, 0o600)
        except OSError:
            pass
        for side in ("-wal", "-shm"):
            if os.path.exists(path + side):
                os.chmod(path + side, 0o600)

    def _migrate_pending_columns(self):
        cols = {r[1] for r in self.db.execute("PRAGMA table_info(agent_pending)")}
        for name in ("conversation_id", "interrupt_id", "question_id", "turn_id", "task_id"):
            if name not in cols:
                self.db.execute("ALTER TABLE agent_pending ADD COLUMN %s TEXT NOT NULL DEFAULT ''" % name)
        # 0.1.0 put the interrupt id in request_id as <message_id>#card:<interrupt_id>.
        self.db.execute(
            "UPDATE agent_pending SET interrupt_id=substr(request_id, instr(request_id, '#card:') + 6) "
            "WHERE source='card' AND interrupt_id='' AND instr(request_id, '#card:')>0")
        self.db.execute(
            "UPDATE agent_pending SET question_id=substr(request_id, instr(request_id, '#q:') + 3) "
            "WHERE question_id='' AND instr(request_id, '#q:')>0")

    def _scrub_legacy_text(self):
        """0.1.0 stored Agent Markdown verbatim.  Preserve rows but remove signed URLs from every free-text field."""
        from . import normalizer as norm

        def clean(value):
            return norm.scrub_text(value) if isinstance(value, str) else value

        def clean_extra(value):
            try:
                doc = json.loads(value or "{}")
            except (ValueError, TypeError):
                return "{}"

            def walk(obj, key=""):
                if isinstance(obj, dict):
                    out = {}
                    for k, v in obj.items():
                        lk = str(k).lower()
                        if lk in ("file_url", "thumb_url", "avatar_url", "url") and isinstance(v, str):
                            continue
                        out[k] = walk(v, lk)
                    return out
                if isinstance(obj, list):
                    return [walk(v, key) for v in obj]
                if isinstance(obj, str):
                    return clean(obj)
                return obj

            return json.dumps(walk(doc), ensure_ascii=False, separators=(",", ":"))

        for r in self.db.execute("SELECT seq,text,extra_json FROM messages").fetchall():
            self.db.execute("UPDATE messages SET text=?, extra_json=? WHERE seq=?",
                            (clean(r["text"]), clean_extra(r["extra_json"]), r["seq"]))
        for r in self.db.execute("SELECT group_id,title,workspace_name,last_message_preview FROM groups").fetchall():
            self.db.execute("UPDATE groups SET title=?, workspace_name=?, last_message_preview=? WHERE group_id=?",
                            (clean(r["title"]), clean(r["workspace_name"]), clean(r["last_message_preview"]),
                             r["group_id"]))
        for r in self.db.execute("SELECT account_id,agent_id,name,blocker_message FROM agents").fetchall():
            self.db.execute("UPDATE agents SET name=?, blocker_message=? WHERE account_id=? AND agent_id=?",
                            (clean(r["name"]), clean(r["blocker_message"]), r["account_id"], r["agent_id"]))
        for r in self.db.execute("SELECT account_id,agent_id,request_id,title,detail FROM agent_pending").fetchall():
            self.db.execute("UPDATE agent_pending SET title=?, detail=? WHERE account_id=? AND agent_id=? "
                            "AND request_id=?", (clean(r["title"]), clean(r["detail"]), r["account_id"],
                                                 r["agent_id"], r["request_id"]))
        for r in self.db.execute("SELECT account_id,scope,cursor FROM sync_cursors").fetchall():
            cursor = r["cursor"]
            if isinstance(cursor, str) and norm.att.has_signature_marker(cursor):
                self.db.execute("UPDATE sync_cursors SET cursor='' WHERE account_id=? AND scope=?",
                                (r["account_id"], r["scope"]))

    def close(self):
        with self.lock:
            try:
                self.db.execute("PRAGMA wal_checkpoint(TRUNCATE)")
            except sqlite3.Error:
                pass
            self.db.close()

    @contextlib.contextmanager
    def tx(self):
        """One write transaction: everything inside commits together or not at all."""
        with self.lock:
            self.db.execute("BEGIN IMMEDIATE")
            try:
                yield self.db
            except BaseException:
                self.db.execute("ROLLBACK")
                raise
            self.db.execute("COMMIT")

    def all(self, sql, args=()):
        with self.lock:
            return self.db.execute(sql, args).fetchall()

    def one(self, sql, args=()):
        with self.lock:
            return self.db.execute(sql, args).fetchone()

    # meta

    def meta(self, key, default=""):
        r = self.one("SELECT value FROM meta WHERE key=?", (key,))
        return r["value"] if r else default

    def set_meta(self, key, value, db=None):
        (db or self.db).execute("INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value",
                                (key, str(value)))

    # cursors

    def cursor(self, account, scope):
        r = self.one("SELECT * FROM sync_cursors WHERE account_id=? AND scope=?", (account, scope))
        return dict(r) if r else None

    def set_cursor(self, db, account, scope, kind, now, **fields):
        cols = ["cursor", "watermark_at_ms", "last_seq", "state", "attempt", "retry_at_ms", "last_error_code"]
        have = self.cursor(account, scope) or {}
        row = {c: fields.get(c, have.get(c)) for c in cols}
        defaults = {"cursor": "", "watermark_at_ms": 0, "last_seq": 0, "state": "idle", "attempt": 0, "retry_at_ms": 0,
                    "last_error_code": ""}
        row = {c: (defaults[c] if row[c] is None else row[c]) for c in cols}
        db.execute(
            "INSERT INTO sync_cursors(account_id,scope,kind,cursor,watermark_at_ms,last_seq,state,attempt,retry_at_ms,"
            "last_error_code,updated_at_ms) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(account_id,scope) DO UPDATE SET "
            "kind=excluded.kind,cursor=excluded.cursor,watermark_at_ms=excluded.watermark_at_ms,last_seq=excluded.last_seq,"
            "state=excluded.state,attempt=excluded.attempt,retry_at_ms=excluded.retry_at_ms,"
            "last_error_code=excluded.last_error_code,updated_at_ms=excluded.updated_at_ms",
            (account, scope, kind, row["cursor"], row["watermark_at_ms"], row["last_seq"], row["state"], row["attempt"],
             row["retry_at_ms"], row["last_error_code"], now))

    def delete_cursor(self, db, account, scope):
        db.execute("DELETE FROM sync_cursors WHERE account_id=? AND scope=?", (account, scope))

    # groups

    def group(self, account, group_id):
        r = self.one("SELECT * FROM groups WHERE account_id=? AND group_id=?", (account, group_id))
        return dict(r) if r else None

    def upsert_group(self, db, account, g, now):
        lm = g["last_msg"] or {}
        db.execute(
            "INSERT INTO groups(account_id,group_id,title,kind,upstream_kind,workspace_id,workspace_name,claw_id,is_pinned,"
            "is_project,is_agent_dm,in_scope,unread,running,at_message_id,at_ms,last_message_at_ms,last_message_preview,"
            "last_msg_id,last_msg_sender_id,last_msg_sender_name,seen_marker,url,created_at_ms,updated_at_ms) "
            "VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) "
            "ON CONFLICT(account_id,group_id) DO UPDATE SET title=excluded.title,kind=excluded.kind,"
            "upstream_kind=excluded.upstream_kind,workspace_id=excluded.workspace_id,workspace_name=excluded.workspace_name,"
            "claw_id=excluded.claw_id,is_pinned=excluded.is_pinned,is_project=excluded.is_project,"
            "is_agent_dm=excluded.is_agent_dm,in_scope=excluded.in_scope,unread=excluded.unread,running=excluded.running,"
            "at_message_id=excluded.at_message_id,at_ms=excluded.at_ms,"
            "last_message_at_ms=MAX(groups.last_message_at_ms,excluded.last_message_at_ms),"
            "last_message_preview=excluded.last_message_preview,last_msg_id=excluded.last_msg_id,"
            "last_msg_sender_id=excluded.last_msg_sender_id,last_msg_sender_name=excluded.last_msg_sender_name,"
            "seen_marker=excluded.seen_marker,url=excluded.url,"
            "updated_at_ms=excluded.updated_at_ms",
            (account, g["group_id"], g["title"], g["kind_name"], g["kind"], g["workspace_id"], g["workspace_name"],
             g["claw_id"], int(g["is_pinned"]), int(g["is_project"]), int(g["is_agent_dm"]), int(g["in_scope"]),
             g["unread"], int(g["running"]), (g["at"] or {}).get("message_id", ""), (g["at"] or {}).get("at_ms", 0),
             g["last_message_at_ms"], lm.get("preview", ""), lm.get("message_id", ""), lm.get("sender_claw_id", ""),
             lm.get("sender_name", ""), g["marker"], g["url"], now, now))

    # messages

    def insert_messages(self, db, account, group_id, rows, discovery, now):
        """Inserts the rows not there yet; a replayed message keeps its first version and its seq. The seqs of the new
        rows, in order."""
        seqs = []
        for m in rows:
            cur = db.execute(
                "INSERT OR IGNORE INTO messages(account_id,scope,group_id,agent_id,%s,discovery,created_at_ms) "
                "VALUES(?,?,?,?,%s,?,?)" % (",".join(MESSAGE_COLUMNS), ",".join("?" * len(MESSAGE_COLUMNS))),
                (account, "group", group_id, "") + tuple(m.get(c, "") if c not in ("mine", "mentioned", "mentioned_all",
                                                                                   "sent_at_ms")
                                                          else int(m.get(c) or 0) for c in MESSAGE_COLUMNS)
                + (discovery, now))
            if cur.rowcount:
                seqs.append(cur.lastrowid)
        # Replayed messages are INSERT OR IGNOREd, but a later page may be the first one to carry file_uri/size.
        self.upsert_message_attachments(db, account, group_id, rows, now)
        if seqs:
            db.execute("UPDATE groups SET last_message_seq=MAX(last_message_seq,?) WHERE account_id=? AND group_id=?",
                       (max(seqs), account, group_id))
        return seqs

    def max_seq(self, account):
        r = self.one("SELECT COALESCE(MAX(seq),0) AS s FROM messages WHERE account_id=?", (account,))
        return r["s"]

    # attachments

    def upsert_message_attachments(self, db, account, group_id, rows, now):
        """Upserts metadata even when the message itself was ignored.  A stable key already assigned to an ordinal is
        kept when a later replay learns the file_uri, so refs never change meaning."""
        for m in rows:
            owner = m.get("message_id") or ""
            if not owner:
                continue
            locators = {x.get("key"): x.get("file_uri") for x in (m.get("_locators") or [])
                        if isinstance(x, dict) and x.get("file_uri")}
            for a in m.get("attachments") or []:
                if not isinstance(a, dict) or not a.get("message_id") or not a.get("key"):
                    continue
                mid, ordinal = a["message_id"], int(a.get("ordinal") or 0)
                old = db.execute(
                    "SELECT key FROM attachments WHERE account_id=? AND group_id=? AND owner_message_id=? "
                    "AND message_id=? AND ordinal=?", (account, group_id, owner, mid, ordinal)).fetchone()
                key = old["key"] if old is not None else a["key"]
                db.execute(
                    "INSERT INTO attachments(account_id,group_id,thread_id,message_id,owner_message_id,ordinal,key,"
                    "kind,name,mime,size,downloadable,is_reference,source,inline_index,sent_at_ms) "
                    "VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(account_id,group_id,owner_message_id,"
                    "message_id,key) DO UPDATE SET thread_id=excluded.thread_id,kind=excluded.kind,name=excluded.name,"
                    "mime=excluded.mime,size=excluded.size,downloadable=excluded.downloadable,"
                    "is_reference=excluded.is_reference,source=excluded.source,inline_index=excluded.inline_index,"
                    "sent_at_ms=excluded.sent_at_ms",
                    (account, group_id, a.get("thread_id") or "", mid, owner, ordinal, key, a.get("kind") or "file",
                     a.get("name") or "附件", a.get("mime") or "application/octet-stream", a.get("size"),
                     int(bool(a.get("downloadable"))), int(bool(a.get("is_reference"))), a.get("source") or "file",
                     int(a.get("inline_index", -1)), int(a.get("sent_at_ms") or 0)))
                uri = locators.get(a.get("key"))
                if uri:
                    db.execute(
                        "INSERT INTO attachment_locators(account_id,group_id,message_id,key,file_uri,updated_at_ms) "
                        "VALUES(?,?,?,?,?,?) ON CONFLICT(account_id,group_id,message_id,key) DO UPDATE SET "
                        "file_uri=excluded.file_uri,updated_at_ms=excluded.updated_at_ms",
                        (account, group_id, mid, key, uri, now))

    def set_locator(self, account, group_id, message_id, key, file_uri):
        if not file_uri:
            return
        with self.tx() as db:
            db.execute(
                "INSERT INTO attachment_locators(account_id,group_id,message_id,key,file_uri,updated_at_ms) "
                "VALUES(?,?,?,?,?,?) ON CONFLICT(account_id,group_id,message_id,key) DO UPDATE SET "
                "file_uri=excluded.file_uri,updated_at_ms=excluded.updated_at_ms",
                (account, group_id, message_id, key, file_uri, now_ms()))

    def attachment(self, account, message_id, key):
        r = self.one("SELECT * FROM attachments WHERE account_id=? AND message_id=? AND key=? "
                     "ORDER BY owner_message_id LIMIT 1", (account, message_id, key))
        return dict(r) if r is not None else None

    def attachments_for_owners(self, account, owner_ids):
        ids = [x for x in set(owner_ids) if x]
        if not ids:
            return []
        marks = ",".join("?" * len(ids))
        return [dict(r) for r in self.all(
            "SELECT * FROM attachments WHERE account_id=? AND owner_message_id IN (%s) "
            "ORDER BY message_id, ordinal, key" % marks, [account] + ids)]

    def locator(self, account, group_id, message_id, key):
        r = self.one("SELECT file_uri FROM attachment_locators WHERE account_id=? AND group_id=? AND message_id=? "
                     "AND key=?", (account, group_id, message_id, key))
        return (r["file_uri"] or "") if r is not None else ""

    def delete_attachments_for_messages(self, db, account, group_id, message_ids):
        ids = [x for x in set(message_ids) if x]
        if not ids:
            return
        marks = ",".join("?" * len(ids))
        db.execute("DELETE FROM attachments WHERE account_id=? AND group_id=? AND owner_message_id IN (%s)" % marks,
                   [account, group_id] + ids)
        db.execute(
            "DELETE FROM attachment_locators WHERE account_id=? AND group_id=? AND NOT EXISTS ("
            "SELECT 1 FROM attachments a WHERE a.account_id=attachment_locators.account_id AND "
            "a.group_id=attachment_locators.group_id AND a.message_id=attachment_locators.message_id AND "
            "a.key=attachment_locators.key)", (account, group_id))

    def cache_row(self, ref_hash):
        r = self.one("SELECT * FROM attachment_cache WHERE ref_hash=?", (ref_hash,))
        return dict(r) if r is not None else None

    def cache_rows(self):
        return self.all("SELECT * FROM attachment_cache")

    def upsert_cache(self, ref_hash, path, size, mime, sha256, now):
        with self.tx() as db:
            db.execute(
                "INSERT INTO attachment_cache(ref_hash,path,size,mime,sha256,downloaded_at_ms,last_used_at_ms) "
                "VALUES(?,?,?,?,?,?,?) ON CONFLICT(ref_hash) DO UPDATE SET path=excluded.path,size=excluded.size,"
                "mime=excluded.mime,sha256=excluded.sha256,downloaded_at_ms=excluded.downloaded_at_ms,"
                "last_used_at_ms=excluded.last_used_at_ms",
                (ref_hash, path, int(size), mime, sha256, now, now))

    def touch_cache(self, ref_hash, now):
        with self.tx() as db:
            db.execute("UPDATE attachment_cache SET last_used_at_ms=? WHERE ref_hash=?", (now, ref_hash))

    def delete_cache(self, ref_hash):
        with self.tx() as db:
            db.execute("DELETE FROM attachment_cache WHERE ref_hash=?", (ref_hash,))

    # pending

    def open_pending(self, account, agent_id=None):
        sql = ("SELECT p.*, a.name AS agent_name, a.project_id, a.project_name FROM agent_pending p "
               "JOIN agents a ON a.account_id=p.account_id AND a.agent_id=p.agent_id "
               "WHERE p.account_id=? AND p.status='pending'")
        args = [account]
        if agent_id is not None:
            sql += " AND p.agent_id=?"
            args.append(agent_id)
        return [dict(r) for r in self.all(sql + " ORDER BY p.requested_at_ms, p.agent_id, p.request_id", args)]

    def counts(self, account):
        def n(sql):
            return self.one(sql, (account,))[0]
        return {
            "groups": n("SELECT COUNT(*) FROM groups WHERE account_id=?"),
            "messages": n("SELECT COUNT(*) FROM messages WHERE account_id=?"),
            "agents": n("SELECT COUNT(*) FROM agents WHERE account_id=?"),
            "pending": n("SELECT COUNT(*) FROM agent_pending WHERE account_id=? AND status='pending'"),
        }
