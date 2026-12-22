"""R1 write bookkeeping in tables of its own.

The read-only Store schema is left untouched.  Every HTTP write is claimed before it starts: a key that was claimed
but has no certain answer stays unknown forever, so a process restart can never turn an ambiguous result into a
second send.  Only hashes of action arguments are kept, not the message text or answers themselves.
"""
import hashlib
import json
import time

CARD_SCRUB_META = "interrupt_cards_scrubbed"

SCHEMA = """
CREATE TABLE IF NOT EXISTS write_ops (
  account_id TEXT NOT NULL,
  op_key TEXT NOT NULL,
  args_hash TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'claimed',
  result_json TEXT NOT NULL DEFAULT '{}',
  message_ref TEXT NOT NULL DEFAULT '',
  error_code TEXT NOT NULL DEFAULT '',
  error_text TEXT NOT NULL DEFAULT '',
  created_at_ms INTEGER NOT NULL,
  updated_at_ms INTEGER NOT NULL,
  PRIMARY KEY (account_id, op_key)
);

CREATE TABLE IF NOT EXISTS interrupt_cards (
  account_id TEXT NOT NULL,
  message_id TEXT NOT NULL,
  card_key TEXT NOT NULL,
  agent_id TEXT NOT NULL DEFAULT '',
  claw_id TEXT NOT NULL DEFAULT '',
  interrupt_id TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  request_type TEXT NOT NULL DEFAULT '',
  tool_use_id TEXT NOT NULL DEFAULT '',
  questions_json TEXT NOT NULL DEFAULT '[]',
  status TEXT NOT NULL DEFAULT 'pending',
  can_respond INTEGER NOT NULL DEFAULT 0,
  observed_at_ms INTEGER NOT NULL,
  updated_at_ms INTEGER NOT NULL,
  PRIMARY KEY (account_id, message_id, card_key)
);

CREATE INDEX IF NOT EXISTS interrupt_cards_pending
  ON interrupt_cards (account_id, agent_id, session_id, status);

CREATE TABLE IF NOT EXISTS channel_requests (
  account_id TEXT NOT NULL,
  message_id TEXT NOT NULL,
  seq INTEGER NOT NULL DEFAULT 0,
  group_id TEXT NOT NULL,
  topic_id TEXT NOT NULL DEFAULT '',
  sender_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'new',
  created_at_ms INTEGER NOT NULL,
  updated_at_ms INTEGER NOT NULL,
  PRIMARY KEY (account_id, message_id)
);

CREATE INDEX IF NOT EXISTS channel_requests_seq
  ON channel_requests (account_id, seq);
"""


class OpConflict(Exception):
    """The same request id was reused for different arguments."""


def args_hash(name, args):
    raw = json.dumps({"name": name, "args": args}, ensure_ascii=False, sort_keys=True,
                     separators=(",", ":"))
    return hashlib.sha256(raw.encode("utf-8")).hexdigest()


class WriteStore:
    def __init__(self, store, clock=None):
        self.store = store
        self.clock = clock or (lambda: int(time.time() * 1000))
        with store.lock:
            store.db.executescript(SCHEMA)
            self._scrub_cards()

    def _scrub_cards(self):
        """One pass over cards stored before 0.2.0 integration: their text gets the same URL scrub as new cards, so
        an older database keeps no signed link in questions_json."""
        from .write_client import sanitize_questions
        if self.store.meta(CARD_SCRUB_META):
            return
        changed = 0
        with self.store.tx() as db:
            rows = db.execute("SELECT rowid, questions_json FROM interrupt_cards").fetchall()
            for row in rows:
                try:
                    questions = json.loads(row[1] or "[]")
                except (TypeError, ValueError):
                    questions = []
                clean = json.dumps(sanitize_questions(questions), ensure_ascii=False, separators=(",", ":"))
                if clean != row[1]:
                    db.execute("UPDATE interrupt_cards SET questions_json=? WHERE rowid=?", (clean, row[0]))
                    changed += 1
            self.store.set_meta(CARD_SCRUB_META, "1", db)
        if changed:
            # UPDATE leaves the old bytes in WAL/free pages (secure_delete covers pages, not the WAL).
            for sql in ("PRAGMA wal_checkpoint(TRUNCATE)", "VACUUM"):
                try:
                    self.store.db.execute(sql)
                except Exception:
                    pass

    def _now(self):
        try:
            return int(self.clock())
        except (TypeError, ValueError):
            return int(time.time() * 1000)

    # write operations

    def op(self, account, key):
        row = self.store.one("SELECT * FROM write_ops WHERE account_id=? AND op_key=?", (account, key))
        return dict(row) if row else None

    def begin_op(self, account, key, digest):
        """Atomically inserts a claim. Returns (row, True) for the first caller, (existing, False) for a replay."""
        now = self._now()
        with self.store.tx() as db:
            row = db.execute("SELECT * FROM write_ops WHERE account_id=? AND op_key=?", (account, key)).fetchone()
            if row is not None:
                row = dict(row)
                if row["args_hash"] != digest:
                    raise OpConflict(key)
                return row, False
            db.execute("INSERT INTO write_ops(account_id,op_key,args_hash,status,created_at_ms,updated_at_ms) "
                       "VALUES(?,?,?,'claimed',?,?)", (account, key, digest, now, now))
        return self.op(account, key), True

    def finish_op(self, account, key, status, result=None, message_ref="", error_code="", error_text=""):
        now = self._now()
        result_json = json.dumps(result or {}, ensure_ascii=False, separators=(",", ":"))
        with self.store.tx() as db:
            db.execute(
                "UPDATE write_ops SET status=?, result_json=?, message_ref=?, error_code=?, error_text=?, "
                "updated_at_ms=? WHERE account_id=? AND op_key=? AND status='claimed'",
                (status, result_json, str(message_ref or "")[:320], error_code[:80], error_text[:500],
                 now, account, key))
        return self.op(account, key)

    @staticmethod
    def result(row):
        try:
            value = json.loads(row.get("result_json") or "{}")
            return value if isinstance(value, dict) else {}
        except (TypeError, ValueError):
            return {}

    # interrupt card cache

    def upsert_card(self, account, card):
        """Stores only the identifiers, request type and question/option definitions needed for confirmation."""
        now = self._now()
        from .write_client import sanitize_questions
        questions = sanitize_questions(card.get("questions") if isinstance(card.get("questions"), list) else [])
        questions_json = json.dumps(questions, ensure_ascii=False, separators=(",", ":"))
        values = (
            account, card["message_id"], card["card_key"], card.get("agent_id", ""), card.get("claw_id", ""),
            card.get("interrupt_id", ""), card.get("session_id", ""), card.get("request_type", ""),
            card.get("tool_use_id", ""), questions_json, card.get("status", "pending"),
            1 if card.get("can_respond") else 0, now, now,
        )
        with self.store.tx() as db:
            db.execute(
                "INSERT INTO interrupt_cards(account_id,message_id,card_key,agent_id,claw_id,interrupt_id,session_id,"
                "request_type,tool_use_id,questions_json,status,can_respond,observed_at_ms,updated_at_ms) "
                "VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?) "
                "ON CONFLICT(account_id,message_id,card_key) DO UPDATE SET "
                "agent_id=CASE WHEN excluded.agent_id<>'' THEN excluded.agent_id ELSE interrupt_cards.agent_id END,"
                "claw_id=CASE WHEN excluded.claw_id<>'' THEN excluded.claw_id ELSE interrupt_cards.claw_id END,"
                "interrupt_id=CASE WHEN excluded.interrupt_id<>'' THEN excluded.interrupt_id "
                "ELSE interrupt_cards.interrupt_id END,"
                "session_id=CASE WHEN excluded.session_id<>'' THEN excluded.session_id "
                "ELSE interrupt_cards.session_id END,"
                "request_type=CASE WHEN excluded.request_type<>'' THEN excluded.request_type "
                "ELSE interrupt_cards.request_type END,"
                "tool_use_id=CASE WHEN excluded.tool_use_id<>'' THEN excluded.tool_use_id "
                "ELSE interrupt_cards.tool_use_id END,"
                "questions_json=CASE WHEN excluded.questions_json<>'[]' THEN excluded.questions_json "
                "ELSE interrupt_cards.questions_json END,"
                "status=CASE WHEN interrupt_cards.status IN ('answered','expired') THEN interrupt_cards.status "
                "ELSE excluded.status END,"
                "can_respond=CASE WHEN interrupt_cards.status IN ('answered','expired') THEN 0 "
                "ELSE excluded.can_respond END,"
                "updated_at_ms=excluded.updated_at_ms", values)

    def card(self, account, message_id, card_key):
        row = self.store.one("SELECT * FROM interrupt_cards WHERE account_id=? AND message_id=? AND card_key=?",
                             (account, message_id, card_key))
        return self._card_row(row)

    def cards_for_message(self, account, message_id):
        rows = self.store.all("SELECT * FROM interrupt_cards WHERE account_id=? AND message_id=? "
                              "ORDER BY card_key", (account, message_id))
        return [self._card_row(r) for r in rows]

    def card_for_pending(self, account, message_id, pending_id):
        """Finds the card named by '<message_id>#card:<interrupt>' or the question of a q: pending item."""
        marker = "#card:"
        if marker in pending_id:
            iid = pending_id.rsplit(marker, 1)[1]
            row = self.store.one("SELECT * FROM interrupt_cards WHERE account_id=? AND message_id=? AND "
                                 "interrupt_id=? ORDER BY card_key LIMIT 1", (account, message_id, iid))
            return self._card_row(row)
        if "#q:" in pending_id:
            qid = pending_id.rsplit("#q:", 1)[1]
            for card in self.cards_for_message(account, message_id):
                if any(q.get("id") == qid for q in card.get("questions") or []):
                    return card
        return None

    def mark_card(self, account, message_id, card_key, status, can_respond=False):
        with self.store.tx() as db:
            db.execute("UPDATE interrupt_cards SET status=?, can_respond=?, updated_at_ms=? WHERE account_id=? AND "
                       "message_id=? AND card_key=?", (status, 1 if can_respond else 0, self._now(), account,
                                                       message_id, card_key))

    @staticmethod
    def _card_row(row):
        if row is None:
            return None
        card = dict(row)
        try:
            from .write_client import sanitize_questions
            card["questions"] = sanitize_questions(json.loads(card.get("questions_json") or "[]"))
        except (TypeError, ValueError):
            card["questions"] = []
        card["can_respond"] = bool(card.get("can_respond"))
        return card

    # /agent requests

    def claim_channel_request(self, account, message_id, seq, group_id, topic_id, sender_id):
        """Deduplicates an upstream message before handing it to the hub. True only for the first observation."""
        now = self._now()
        with self.store.tx() as db:
            cur = db.execute(
                "INSERT OR IGNORE INTO channel_requests(account_id,message_id,seq,group_id,topic_id,sender_id,status,"
                "created_at_ms,updated_at_ms) VALUES(?,?,?,?,?,?,'new',?,?)",
                (account, message_id, seq, group_id, topic_id, sender_id, now, now))
            return cur.rowcount > 0

    def channel_request(self, account, message_id):
        row = self.store.one("SELECT * FROM channel_requests WHERE account_id=? AND message_id=?",
                             (account, message_id))
        return dict(row) if row else None

    def set_channel_status(self, account, message_id, status):
        with self.store.tx() as db:
            db.execute("UPDATE channel_requests SET status=?, updated_at_ms=? WHERE account_id=? AND message_id=?",
                       (status, self._now(), account, message_id))
