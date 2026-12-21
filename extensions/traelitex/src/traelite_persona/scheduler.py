"""Polling TRAE Lite into the store: one request at a time, layered (pinned and Agents first, other projects lazily),
only the conversations whose activity marker moved, and a circuit that stops at the first sign of trouble.

Cadence (live probe guidance): pinned + Agents index every 60 s, the projects partition every 5 minutes, session status
every 2 minutes, Agent status every 3 minutes, one history page a round.
"""
import hashlib
import json
import random
import threading
import time

from . import attachments
from . import normalizer as norm
from .threads import parse_group_thread
from .trae_http import UpstreamError

TICK = 30
EVERY = {"index": 60, "projects": 300, "mget": 120, "agents": 180, "cleanup": 3600}
PAGE = 100  # message/list size
GROUPS_A_ROUND = 15
PAGES_A_GROUP = 5
LIST_PAGES = 20
MGET_BATCH = 10
GONE_ROUNDS = 2  # a pending request must be missing from this many successful snapshots before it counts as handled
STALE_AFTER = 2 * EVERY["index"]
BLOCKING = ("auth", "challenge", "forbidden", "paused")
RATE_STEPS = (5, 15, 60)  # 429: wait these, then pause until the user rechecks
BACKOFF_FIRST, BACKOFF_MOST = 5, 900


def now_ms():
    return int(time.time() * 1000)


class Circuit:
    """Whether upstream may be asked now. Kept in sync_cursors (control:circuit, account ''), so a restart does not
    knock again right after a 401, a challenge or a 429."""

    SCOPE = "control:circuit"

    def __init__(self, store, clock=now_ms):
        self.store = store
        self.clock = clock
        row = store.cursor("", self.SCOPE) or {}
        self.reason = row.get("last_error_code") or ""
        self.retry_at = row.get("retry_at_ms") or 0
        self.attempt = row.get("attempt") or 0

    @property
    def blocked(self):
        return self.reason in BLOCKING

    def allowed(self):
        return not self.blocked and self.clock() >= self.retry_at

    def trip(self, err):
        """An upstream error moves the circuit: blocking ones wait for the user, the others for a backoff."""
        kind = err.kind
        now = self.clock()
        if kind in ("auth", "challenge", "forbidden"):
            self.reason, self.retry_at = kind, 0
        elif kind == "rate_limited":
            self.attempt += 1
            if self.attempt > len(RATE_STEPS) and not err.retry_after:
                self.reason, self.retry_at = "paused", 0
            else:
                wait = err.retry_after or RATE_STEPS[self.attempt - 1]
                self.reason, self.retry_at = "rate_limited", now + wait * 1000
        else:  # offline, changed: exponential, 5 s to 15 minutes, ±20%
            self.attempt += 1
            wait = min(BACKOFF_FIRST * 2 ** (self.attempt - 1), BACKOFF_MOST) * random.uniform(0.8, 1.2)
            self.reason, self.retry_at = ("changed" if kind in ("changed", "api") else "offline"), now + int(wait * 1000)
        self._save()

    def ok(self):
        if self.reason or self.attempt or self.retry_at:
            self.reason, self.retry_at, self.attempt = "", 0, 0
            self._save()

    def _save(self):
        with self.store.tx() as db:
            self.store.set_cursor(db, "", self.SCOPE, "control", self.clock(), cursor="",
                                  state="blocked" if self.blocked else ("backoff" if self.retry_at else "idle"),
                                  attempt=self.attempt, retry_at_ms=self.retry_at, last_error_code=self.reason)


class Syncer:
    """One account's sync logic, without threads: the scheduler calls round(); tests call it directly."""

    def __init__(self, store, client, account, config, log=lambda s: None, clock=now_ms):
        self.store = store
        self.client = client
        self.account = account
        self.config = config
        self.log = log
        self.clock = clock
        self.circuit = Circuit(store, clock)
        self.org = client.origin
        self.last_run = {}
        self.last_sync = 0
        self.upstream_changed = False
        self.backfill = {"running": False, "current_group_id": ""}
        self.self_uid = store.meta("self_user_id:" + account)
        self.self_uid_source = store.meta("self_user_source:" + account)
        self._uid_hash = account_uid_hash(account)
        # Groups whose pending snapshot first went missing in the latest update_pending call; the scheduler uses it
        # to arrange one delayed second look before anything is resolved.
        self.pending_missing_groups = set()
        self.last_hint_index = -10 ** 15

    def _is_signed_in_uid(self, sender_id):
        return bool(self._uid_hash) and hashlib.sha256(sender_id.encode("utf-8")).hexdigest()[:16] == self._uid_hash

    # the round

    def due(self, task, force):
        return force or self.clock() - self.last_run.get(task, -10 ** 15) >= EVERY[task] * 1000

    def round(self, force=False):
        """One polling round. Returns {"chats": bool, "inbox": bool}: what changed for the hub. Raises UpstreamError
        after tripping the circuit when the round had to stop."""
        if not self.circuit.allowed():
            return {"chats": False, "inbox": False}
        changed = {"chats": False, "inbox": False}
        try:
            seen = None
            if self.due("index", force):
                seen = self.index(projects=self.due("projects", force))
                self.last_run["index"] = self.clock()
            if self.due("mget", force):
                self.refresh_sessions()
                self.last_run["mget"] = self.clock()
            if self.due("agents", force):
                self.sync_agents()
                self.last_run["agents"] = self.clock()
            if self.sync_changed_groups():
                changed["chats"] = changed["inbox"] = True
            if self.update_pending(seen):
                changed["inbox"] = True
            self.derive_agent_states()
            if self.backfill_one():
                changed["chats"] = True
            if self.due("cleanup", force):
                self.cleanup()
                self.last_run["cleanup"] = self.clock()
        except UpstreamError as e:
            if e.kind in ("api", "changed"):
                self.upstream_changed = True
            self.circuit.trip(e)
            self.log("round stopped: %s" % e.safe_message)
            raise
        self.circuit.ok()
        self.last_sync = self.clock()
        return changed

    # index: list_v35

    def _pages(self, **kw):
        cursor, seen_cursors = "", set()
        workspaces, convs = [], []
        for _ in range(LIST_PAGES):
            data = self.client.list_conversations(cursor=cursor, **kw)
            try:
                ws, cs, more, nxt = norm.parse_list_page(data)
            except ValueError:
                raise UpstreamError("changed", 200, path="/api/bff/conversation/list_v35")
            workspaces += ws
            convs += cs
            if not more or not nxt or nxt in seen_cursors:
                break
            seen_cursors.add(nxt)
            cursor = nxt
        return workspaces, convs

    def index(self, projects):
        """The sidebar: pinned (50), Agents (100), and every 5 minutes the projects partition (50 a page), plus the
        groups of in-scope workspaces whose list came back short. Returns the group ids it saw."""
        cfg = self.config
        workspaces, convs = [], []
        ws, cs = self._pages(is_pin=True, limit=50)
        workspaces += ws
        convs += cs
        ws, cs = self._pages(is_pin=False, is_project=False, limit=100)
        workspaces += ws
        convs += cs
        if projects:
            ws, cs = self._pages(is_pin=False, is_project=True, limit=50)
            workspaces += ws
            convs += cs
            self.last_run["projects"] = self.clock()
        if cfg["workspace_id"] and not any(w["workspace_id"] == cfg["workspace_id"] for w in workspaces):
            workspaces.append({"workspace_id": cfg["workspace_id"], "name": "", "is_pinned": False,
                               "conversation_count": 1, "conversations": []})
        for w in workspaces:
            convs += w["conversations"]
            if len(w["conversations"]) < w["conversation_count"] and self._workspace_in_scope(w):
                ws2, cs2 = self._pages(workspace_id=w["workspace_id"], limit=50)
                for c in cs2 + [c for x in ws2 for c in x["conversations"]]:
                    c["workspace_id"] = c["workspace_id"] or w["workspace_id"]
                    c["workspace_name"] = c["workspace_name"] or w["name"]
                    c["is_pinned"] = c["is_pinned"] or w["is_pinned"]
                    convs.append(c)
        merged = norm.merge_conversations(convs)
        now = self.clock()
        with self.store.tx() as db:
            for g in merged:
                self._fill(g)
                self.store.upsert_group(db, self.account, g, now)
        return {g["group_id"] for g in merged}

    def _workspace_in_scope(self, w):
        cfg = self.config
        if cfg["workspace_id"]:
            return w["workspace_id"] == cfg["workspace_id"]
        return cfg["group_scope"] == "all" or w["is_pinned"] or w["workspace_id"] in cfg["project_group_ids"]

    def _fill(self, g):
        cfg = self.config
        keyed = g["group_id"] in cfg["project_group_ids"] or (g["workspace_id"] and g["workspace_id"] in cfg["project_group_ids"])
        if cfg["workspace_id"] and not g["is_agent_dm"] and g["workspace_id"] != cfg["workspace_id"]:
            in_scope = False
        else:
            in_scope = cfg["group_scope"] == "all" or g["is_pinned"] or g["is_agent_dm"] or keyed \
                or bool(cfg["workspace_id"] and g["workspace_id"] == cfg["workspace_id"])
        g["is_project"] = bool(keyed)
        g["in_scope"] = bool(in_scope)
        g["kind_name"] = "agent" if g["is_agent_dm"] else norm.KIND_NAMES.get(g["kind"], "project")
        g["url"] = norm.link_conversation(self.org, g["kind"], g["group_id"])
        g["marker"] = "%d|%s" % (g["last_message_at_ms"], (g["last_msg"] or {}).get("message_id", ""))

    # session status: conversation/mget

    def refresh_sessions(self, session_ids=None):
        """mget for pinned/Agent sessions, or for the ids a realtime hint named. Only conversation markers/status
        are written here; message bodies still come from sync_group."""
        if session_ids is None:
            rows = self.store.all("SELECT group_id FROM groups WHERE account_id=? AND in_scope=1 AND (is_agent_dm=1 OR "
                                  "is_pinned=1) ORDER BY last_message_at_ms DESC LIMIT 100", (self.account,))
            ids = [r["group_id"] for r in rows]
        else:
            ids = []
            for raw in session_ids:
                gid = norm.sid(raw)
                if gid and gid not in ids:
                    ids.append(gid)
        for i in range(0, len(ids), MGET_BATCH):
            data = self.client.mget_conversations(ids[i:i + MGET_BATCH])
            convs = data.get("conversations") if isinstance(data.get("conversations"), list) else []
            now = self.clock()
            with self.store.tx() as db:
                for raw in convs:
                    c = norm.parse_conversation(raw)
                    if not c:
                        continue
                    run = norm.session_runtime(raw.get("status")) if isinstance(raw, dict) else ""
                    at = c["at"] or {}
                    db.execute("UPDATE groups SET running=?, unread=?, at_message_id=?, at_ms=?, "
                               "last_message_at_ms=MAX(last_message_at_ms,?), updated_at_ms=? "
                               "WHERE account_id=? AND group_id=?",
                               (int(run == "running"), c["unread"], at.get("message_id", ""), at.get("at_ms", 0),
                                c["last_message_at_ms"], now, self.account, c["group_id"]))
                    if c["last_msg"] and c["last_msg"]["message_id"]:
                        db.execute("UPDATE groups SET seen_marker=? WHERE account_id=? AND group_id=?",
                                   ("%d|%s" % (c["last_message_at_ms"], c["last_msg"]["message_id"]), self.account,
                                    c["group_id"]))

    def hint_round(self, session_ids, need_index=False, catch_up=False):
        """A realtime-triggered targeted round: optional merged sidebar index, mget for hinted sessions, overlap
        message/list for those conversations, pending snapshot and Agent states. It deliberately does not run agent
        directory sync, backfill, cleanup or the full changed-group scan. catch_up=True is used once per WS connection:
        after the index it adds at most 20 high-priority conversations whose marker moved. Any failed request stops
        before update_pending, so a failed/401/challenge/timeout round cannot add a missing_rounds count."""
        if not self.circuit.allowed():
            return {"chats": False, "inbox": False}
        ids = []
        for raw in session_ids or []:
            gid = norm.sid(raw)
            if gid and gid not in ids:
                ids.append(gid)
        changed = {"chats": False, "inbox": False}
        self.pending_missing_groups = set()
        try:
            seen = None
            if catch_up:
                seen = self.index(projects=False)
                self.last_run["index"] = self.clock()
                self.last_hint_index = self.clock()
                rows = self.store.all(
                    "SELECT group_id FROM groups WHERE account_id=? AND in_scope=1 AND seen_marker<>synced_marker "
                    "ORDER BY (is_agent_dm=1 OR is_pinned=1) DESC, last_message_at_ms DESC LIMIT 20", (self.account,))
                for r in rows:
                    if r["group_id"] not in ids:
                        ids.append(r["group_id"])
            elif need_index and self.clock() - self.last_hint_index >= EVERY["index"] * 1000:
                seen = self.index(projects=False)
                self.last_run["index"] = self.clock()
                self.last_hint_index = self.clock()
            if ids:
                self.refresh_sessions(ids)
                self.last_run["mget"] = self.clock()
            for gid in ids:
                g = self.store.group(self.account, gid)
                if g is None or not g["in_scope"]:
                    continue
                if self.sync_group(dict(g)):
                    changed["chats"] = changed["inbox"] = True
            observed = seen if seen is not None else set(ids)
            if self.update_pending(observed):
                changed["inbox"] = True
            self.derive_agent_states()
        except UpstreamError as e:
            if e.kind in ("api", "changed"):
                self.upstream_changed = True
            self.circuit.trip(e)
            self.log("hint round stopped: %s" % e.safe_message)
            raise
        self.circuit.ok()
        self.last_sync = self.clock()
        return changed

    # messages

    def sync_changed_groups(self):
        """message/list for the in-scope conversations whose activity marker moved since their last sync: pinned and
        Agents first, then by activity. Returns whether anything new was stored."""
        rows = self.store.all(
            "SELECT * FROM groups WHERE account_id=? AND in_scope=1 AND seen_marker<>synced_marker "
            "ORDER BY (is_agent_dm=1 OR is_pinned=1) DESC, last_message_at_ms DESC LIMIT ?",
            (self.account, GROUPS_A_ROUND))
        new = False
        for g in rows:
            if self.sync_group(dict(g)):
                new = True
        return new

    def _store_page(self, g, raws, discovery):
        """Stores a page's readable messages; returns (new seqs, lowest and highest raw time of the page)."""
        times = [norm.raw_ms(r) for r in raws if norm.raw_ms(r)]
        rows = []
        for raw in raws:
            m = norm.parse_message(raw, keep_locators=True)
            if not m:
                continue
            if (m["is_human"] and m["sender_id"] and m["sender_id"] != self.self_uid
                    and self.self_uid_source != "passport" and self._is_signed_in_uid(m["sender_id"])):
                # The signed-in account's UID (only its hash lives in account_id) equals this sender: a verified
                # own id that also covers project groups before any Agent DM was seen.
                self.self_uid, self.self_uid_source = m["sender_id"], "passport"
                with self.store.tx() as db:
                    self.store.set_meta("self_user_id:" + self.account, self.self_uid, db)
                    self.store.set_meta("self_user_source:" + self.account, "passport", db)
            if m["is_human"] and g["is_agent_dm"] and m["sender_id"] and not self.self_uid:
                # the one person in an Agent's 1v1 conversation is its owner (needs HAR: an account-info source)
                self.self_uid = m["sender_id"]
                with self.store.tx() as db:
                    self.store.set_meta("self_user_id:" + self.account, self.self_uid, db)
            m["mine"] = bool(m["is_human"] and (g["is_agent_dm"] or (self.self_uid and m["sender_id"] == self.self_uid)))
            m["url"] = g["url"]
            m["upstream_position"] = str(m["sent_at_ms"])
            m["extra_json"] = json.dumps({"pending": m["pending"], "files": m["files"],
                                          "ids": m.get("link_ids") or {}}, ensure_ascii=False,
                                         separators=(",", ":"))
            rows.append(m)
        return rows, (min(times) if times else 0), (max(times) if times else 0)

    def sync_group(self, g):
        gid, now = g["group_id"], self.clock()
        live_scope, hist_scope = "group:%s:live" % gid, "group:%s:history" % gid
        live = self.store.cursor(self.account, live_scope)
        new = False
        if live is None:
            data = self.client.list_messages(gid, size=PAGE, asc_mode=False)
            raws = _messages(data)
            rows, lo, hi = self._store_page(g, raws, "live")
            nxt = norm.cursor_str(data.get("next_cursor"))
            done = len(raws) < PAGE or not nxt
            with self.store.tx() as db:
                seqs = self.store.insert_messages(db, self.account, gid, rows, "live", now)
                self.store.set_cursor(db, self.account, live_scope, "live", now, cursor=str(hi), watermark_at_ms=hi,
                                      last_seq=max(seqs) if seqs else 0)
                self.store.set_cursor(db, self.account, hist_scope, "history", now, cursor=nxt or str(lo),
                                      watermark_at_ms=lo, state="done" if done else "idle")
                db.execute("UPDATE groups SET inbox_baseline_seq=?, synced_marker=seen_marker, history_watermark_at_ms=?, "
                           "history_done=? WHERE account_id=? AND group_id=?",
                           (self.store.max_seq(self.account), lo, int(done), self.account, gid))
            return bool(seqs)
        hi = live["watermark_at_ms"]
        cursor = str(hi - 1) if hi else ""  # one millisecond back: same-time events at a page edge are fetched again
        for page in range(PAGES_A_GROUP):
            data = self.client.list_messages(gid, cursor=cursor, size=PAGE, asc_mode=True)
            raws = _messages(data)
            rows, lo, top = self._store_page(g, raws, "live")
            nxt = norm.cursor_str(data.get("next_cursor"))
            hi = max(hi, top)
            finished = len(raws) < PAGE or not nxt or nxt == cursor
            with self.store.tx() as db:
                seqs = self.store.insert_messages(db, self.account, gid, rows, "live" if page == 0 else "gap", now)
                self.store.set_cursor(db, self.account, live_scope, "live", now, cursor=str(hi), watermark_at_ms=hi,
                                      last_seq=max(seqs) if seqs else live["last_seq"],
                                      state="idle" if finished else "syncing")
                if finished:
                    db.execute("UPDATE groups SET synced_marker=seen_marker WHERE account_id=? AND group_id=?",
                               (self.account, gid))
            new = new or bool(seqs)
            if finished:
                break
            cursor = nxt
        return new

    def backfill_one(self):
        """One older page of one in-scope conversation (message/list, asc_mode false, strictly before the lowest time
        stored), down to history_backfill_days. Conversations idle for longer keep only their newest page."""
        bound = self.clock() - self.config["history_backfill_days"] * 86400000
        g = self.store.one(
            "SELECT * FROM groups WHERE account_id=? AND in_scope=1 AND history_done=0 AND last_message_at_ms>=? "
            "AND synced_marker<>'' ORDER BY (is_agent_dm=1 OR is_pinned=1) DESC, last_message_at_ms DESC LIMIT 1",
            (self.account, bound))
        if g is None:
            self.backfill = {"running": False, "current_group_id": ""}
            return False
        g = dict(g)
        gid, now = g["group_id"], self.clock()
        scope = "group:%s:history" % gid
        hist = self.store.cursor(self.account, scope) or {"watermark_at_ms": 0, "cursor": ""}
        self.backfill = {"running": True, "current_group_id": gid}
        lo = hist["watermark_at_ms"]
        data = self.client.list_messages(gid, cursor=str(lo) if lo else hist["cursor"], size=PAGE, asc_mode=False)
        raws = _messages(data)
        rows, page_lo, _ = self._store_page(g, raws, "history")
        lo = min(lo, page_lo) if lo and page_lo else (page_lo or lo)
        nxt = norm.cursor_str(data.get("next_cursor"))
        done = len(raws) < PAGE or not nxt or (lo and lo < bound)
        with self.store.tx() as db:
            seqs = self.store.insert_messages(db, self.account, gid, rows, "history", now)
            self.store.set_cursor(db, self.account, scope, "history", now, cursor=nxt or str(lo), watermark_at_ms=lo,
                                  state="done" if done else "idle")
            db.execute("UPDATE groups SET history_watermark_at_ms=?, history_done=?, history_checked_at_ms=? "
                       "WHERE account_id=? AND group_id=?", (lo, int(bool(done)), now, self.account, gid))
        return bool(seqs)

    # Agents

    def sync_agents(self):
        """agent/list (50 a page), workspace/agent/list for the configured workspace, agent/get_status 10 at a time."""
        now, agents, cursor, seen = self.clock(), [], "", set()
        for _ in range(LIST_PAGES):
            data = self.client.list_agents(cursor=cursor, page_size=50)
            agents += [a for a in (norm.parse_agent(x) for x in (data.get("agents") or [])) if a]
            nxt = norm.cursor_str(data.get("next_cursor"))
            if not data.get("has_more") or not nxt or nxt in seen:
                break
            seen.add(nxt)
            cursor = nxt
        ws_agents = []
        if self.config["workspace_id"]:
            data = self.client.workspace_agents(self.config["workspace_id"])
            for x in data.get("agents") or []:
                if isinstance(x, dict) and norm.sid(x.get("claw_id") or x.get("agent_id")):
                    ws_agents.append({"agent_id": norm.sid(x.get("claw_id") or x.get("agent_id")),
                                      "name": norm.one_line(x.get("name") or x.get("agent_name") or "", 80)})
        status = self.client.agent_status([a["agent_id"] for a in agents]) if agents else {}
        with self.store.tx() as db:
            for a in agents:
                health, raw = norm.agent_status(status.get(a["agent_id"]))
                self._ensure_agent(db, a["agent_id"], a["name"], now)
                db.execute("UPDATE agents SET name=?, main_session_id=?, framework=?, deploy_type=?, is_listed=1, "
                           "health=?, state_raw=?, url=?, last_sync_at_ms=?, updated_at_ms=? WHERE account_id=? AND agent_id=?",
                           (a["name"], a["main_session_id"], a["framework"], a["deploy_type"], health, raw,
                            norm.link_agent(self.org, a["agent_id"], a["main_session_id"]), now, now, self.account,
                            a["agent_id"]))
            for a in ws_agents:
                self._ensure_agent(db, a["agent_id"], a["name"], now)
                db.execute("UPDATE agents SET project_id=?, project_name=COALESCE(NULLIF(project_name,''),?) "
                           "WHERE account_id=? AND agent_id=?",
                           (self.config["workspace_id"], "", self.account, a["agent_id"]))

    def _ensure_agent(self, db, agent_id, name, now, url=""):
        db.execute("INSERT OR IGNORE INTO agents(account_id,agent_id,name,url,created_at_ms,updated_at_ms) "
                   "VALUES(?,?,?,?,?,?)", (self.account, agent_id, name, url, now, now))
        if name:
            db.execute("UPDATE agents SET name=? WHERE account_id=? AND agent_id=? AND name=''", (name, self.account, agent_id))

    # pending confirmations

    def _at_summary(self, g):
        """The blocking message of a conversation's at: the list's own preview when at is the last message (no request),
        the stored copy when synced already, else one message/list of 5 just before at's time (one request)."""
        at_id, at_ms = g["at_message_id"], g["at_ms"]
        row = self.store.one("SELECT * FROM messages WHERE account_id=? AND group_id=? AND message_id=?",
                             (self.account, g["group_id"], at_id))
        if row is not None:
            extra = json.loads(row["extra_json"] or "{}")
            ids = extra.get("ids") if isinstance(extra.get("ids"), dict) else {}
            return {"text": row["text"], "sender_id": row["sender_id"] if row["sender_kind"] == "agent" else "",
                    "sender_name": row["sender_name"], "pending": extra.get("pending", []),
                    "conversation_id": row["thread_id"], "turn_id": ids.get("turn_id", ""),
                    "task_id": ids.get("task_id", "")}
        if g["last_msg_id"] == at_id and g["last_message_preview"]:
            return {"text": g["last_message_preview"], "sender_id": g["last_msg_sender_id"],
                    "sender_name": g["last_msg_sender_name"], "pending": [], "conversation_id": "",
                    "turn_id": "", "task_id": ""}
        data = self.client.list_messages(g["group_id"], cursor=str(at_ms + 1) if at_ms else "", size=5, asc_mode=False)
        for raw in _messages(data):
            if isinstance(raw, dict) and norm.sid(raw.get("id")) == at_id:
                m = norm.parse_message(raw)
                if m:
                    return {"text": m["text"], "sender_id": m["sender_id"] if m["sender_kind"] == "agent" else "",
                            "sender_name": m["sender_name"], "pending": m["pending"],
                            "conversation_id": m["thread_id"], "turn_id": m.get("turn_id", ""),
                            "task_id": m.get("task_id", "")}
        return {"text": "", "sender_id": "", "sender_name": "", "pending": [], "conversation_id": "",
                "turn_id": "", "task_id": ""}

    def update_pending(self, seen):
        """Takes this round's snapshot of what waits on the owner and applies it: new requests open, ones gone for
        GONE_ROUNDS successful snapshots of their conversation close. Returns whether the open set changed."""
        now = self.clock()
        self.pending_missing_groups = set()
        groups = {r["group_id"]: dict(r) for r in self.store.all(
            "SELECT * FROM groups WHERE account_id=? AND in_scope=1", (self.account,))}
        found = {}  # (agent_id, request_id) -> row

        def agent_for(g, sender_id):
            if g["is_agent_dm"] and g["claw_id"]:
                return g["claw_id"], g["title"]
            if sender_id:
                return sender_id, ""
            return "session:" + g["group_id"], g["title"]

        at_groups = set()
        for g in groups.values():
            if not g["at_message_id"]:
                continue
            have = self.store.one("SELECT agent_id, title, detail, conversation_id, turn_id, task_id FROM agent_pending "
                                  "WHERE account_id=? AND request_id=? AND group_id=? AND source='at'",
                                  (self.account, g["at_message_id"], g["group_id"]))
            if have is not None and have["detail"]:  # summarized before: no request again
                found[(have["agent_id"], g["at_message_id"])] = {
                    "source": "at", "group": g, "message_id": g["at_message_id"], "agent_name": "", "kind": "",
                    "title": have["title"], "detail": have["detail"], "requested_at_ms": g["at_ms"] or now,
                    "conversation_id": have["conversation_id"] or "", "interrupt_id": "", "question_id": "",
                    "turn_id": have["turn_id"] or "", "task_id": have["task_id"] or ""}
                at_groups.add(g["group_id"])
                continue
            s = self._at_summary(g)
            agent_id, agent_name = agent_for(g, s["sender_id"])
            text = s["text"] or "Agent 提到了你，等待处理"
            card = (s["pending"] or [None])[0]
            found[(agent_id, g["at_message_id"])] = {
                "source": "at", "group": g, "message_id": g["at_message_id"], "agent_name": agent_name or s["sender_name"],
                "kind": card["kind"] if card else "mention", "title": norm.one_line(card["title"] if card else text, 120),
                "detail": norm.clip(text, 1000), "requested_at_ms": g["at_ms"] or g["last_message_at_ms"] or now,
                # An at marker carries a message id only; never borrow a card's interrupt id through this path.
                "conversation_id": s.get("conversation_id", ""), "interrupt_id": "", "question_id": "",
                "turn_id": s.get("turn_id", ""), "task_id": s.get("task_id", "")}
            at_groups.add(g["group_id"])
        # cards and questions still waiting: after the last thing a person said, and either at points into the
        # conversation or the card is its newest readable message (needs HAR: the card's own answered state)
        for g in groups.values():
            last_human = self.store.one("SELECT COALESCE(MAX(sent_at_ms),0) AS t FROM messages WHERE account_id=? AND "
                                        "group_id=? AND sender_kind='person'", (self.account, g["group_id"]))["t"]
            newest = self.store.one("SELECT message_id FROM messages WHERE account_id=? AND group_id=? "
                                    "ORDER BY sent_at_ms DESC, seq DESC LIMIT 1", (self.account, g["group_id"]))
            for r in self.store.all("SELECT * FROM messages WHERE account_id=? AND group_id=? AND type='CARD' AND "
                                    "sent_at_ms>? ORDER BY sent_at_ms", (self.account, g["group_id"], last_human)):
                if not (g["at_message_id"] or (newest and newest["message_id"] == r["message_id"])):
                    continue
                if r["message_id"] == g["at_message_id"]:
                    continue  # the at request covers it
                extra = json.loads(r["extra_json"] or "{}")
                ids = extra.get("ids") if isinstance(extra.get("ids"), dict) else {}
                for p in extra.get("pending", []):
                    agent_id, agent_name = agent_for(g, r["sender_id"] if r["sender_kind"] == "agent" else "")
                    pkey = p.get("key") or ""
                    interrupt_id = p.get("interrupt_id", "") or (pkey[5:] if pkey.startswith("card:") else "")
                    question_id = p.get("question_id", "") or (pkey[2:] if pkey.startswith("q:") else "")
                    found[(agent_id, r["message_id"] + "#" + pkey)] = {
                        "source": "card", "group": g, "message_id": r["message_id"], "agent_name": agent_name or r["sender_name"],
                        "kind": p["kind"], "title": p["title"], "detail": p["detail"], "requested_at_ms": r["sent_at_ms"],
                        "conversation_id": p.get("conversation_id") or r["thread_id"],
                        "interrupt_id": interrupt_id, "question_id": question_id,
                        "turn_id": p.get("turn_id") or ids.get("turn_id", ""),
                        "task_id": p.get("task_id") or ids.get("task_id", "")}
        # which conversations this snapshot actually looked at: at comes from the index (when it ran this round),
        # cards from what is stored (every in-scope conversation, every round)
        observed_at = (seen or set()) & set(groups)
        changed = False
        with self.store.tx() as db:
            open_before = {(r["agent_id"], r["request_id"]): dict(r) for r in db.execute(
                "SELECT * FROM agent_pending WHERE account_id=? AND status='pending'", (self.account,))}
            for (agent_id, request_id), f in found.items():
                g = f["group"]
                if (agent_id, request_id) in open_before:
                    db.execute("UPDATE agent_pending SET missing_rounds=0, last_seen_at_ms=?, conversation_id=?, "
                               "interrupt_id=?, question_id=?, turn_id=?, task_id=? WHERE account_id=? AND "
                               "agent_id=? AND request_id=?",
                               (now, f.get("conversation_id", ""), f.get("interrupt_id", ""),
                                f.get("question_id", ""), f.get("turn_id", ""), f.get("task_id", ""),
                                self.account, agent_id, request_id))
                    continue
                self._ensure_agent(db, agent_id, f["agent_name"] or g["title"], now,
                                   g["url"] if agent_id.startswith("session:") else "")
                if agent_id.startswith("session:") or not self.store.one(
                        "SELECT project_id FROM agents WHERE account_id=? AND agent_id=? AND project_id<>''",
                        (self.account, agent_id)):
                    if not g["is_agent_dm"]:
                        db.execute("UPDATE agents SET project_id=?, project_name=? WHERE account_id=? AND agent_id=?",
                                   (g["group_id"], g["title"], self.account, agent_id))
                opened = db.execute("SELECT COUNT(*) FROM agent_pending WHERE account_id=? AND agent_id=? AND "
                                    "status='pending'", (self.account, agent_id)).fetchone()[0]
                if not opened:
                    db.execute("UPDATE agents SET inbox_epoch=inbox_epoch+1 WHERE account_id=? AND agent_id=?",
                               (self.account, agent_id))
                db.execute(
                    "INSERT INTO agent_pending(account_id,agent_id,request_id,source,group_id,message_id,"
                    "conversation_id,interrupt_id,question_id,turn_id,task_id,kind,title,detail,requested_at_ms,url,"
                    "status,missing_rounds,first_seen_at_ms,last_seen_at_ms) "
                    "VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'pending',0,?,?) ON CONFLICT(account_id,agent_id,"
                    "request_id) DO UPDATE SET status='pending', missing_rounds=0, last_seen_at_ms=excluded.last_seen_at_ms, "
                    "resolved_at_ms=0, conversation_id=excluded.conversation_id, interrupt_id=excluded.interrupt_id, "
                    "question_id=excluded.question_id, turn_id=excluded.turn_id, task_id=excluded.task_id",
                    (self.account, agent_id, request_id, f["source"], g["group_id"], f["message_id"],
                     f.get("conversation_id", ""), f.get("interrupt_id", ""), f.get("question_id", ""),
                     f.get("turn_id", ""), f.get("task_id", ""), f["kind"], f["title"], f["detail"],
                     f["requested_at_ms"], g["url"], now, now))
                changed = True
            for key, p in open_before.items():
                if key in found:
                    continue
                gid = p["group_id"]
                looked = (gid in observed_at) if p["source"] == "at" else (gid in groups)
                if gid not in groups and seen is not None and gid not in seen:
                    looked = True  # no longer in scope or gone upstream: a snapshot that no longer has it
                if not looked:
                    continue
                missing = p["missing_rounds"] + 1
                if missing >= GONE_ROUNDS:
                    db.execute("UPDATE agent_pending SET status='resolved', missing_rounds=?, resolved_at_ms=? WHERE "
                               "account_id=? AND agent_id=? AND request_id=?", (missing, now, self.account, *key))
                    changed = True
                else:
                    db.execute("UPDATE agent_pending SET missing_rounds=? WHERE account_id=? AND agent_id=? AND "
                               "request_id=?", (missing, self.account, *key))
                    self.pending_missing_groups.add(gid)
        return changed

    def derive_agent_states(self):
        """waiting_confirmation > failed > running > idle (online) > unknown, from what the last rounds saw."""
        now = self.clock()
        with self.store.tx() as db:
            for a in db.execute("SELECT * FROM agents WHERE account_id=?", (self.account,)).fetchall():
                pend = db.execute("SELECT * FROM agent_pending WHERE account_id=? AND agent_id=? AND status='pending' "
                                  "ORDER BY requested_at_ms", (self.account, a["agent_id"])).fetchall()
                dm = db.execute("SELECT running, last_message_at_ms FROM groups WHERE account_id=? AND ((is_agent_dm=1 AND "
                                "claw_id=?) OR group_id=?) ORDER BY last_message_at_ms DESC LIMIT 1",
                                (self.account, a["agent_id"], a["main_session_id"] or "-")).fetchone()
                running = bool(dm and dm["running"])
                if pend:
                    state, code, msg, since = "waiting_confirmation", "confirmation_required", pend[0]["title"], \
                        pend[0]["requested_at_ms"]
                elif a["health"] == "failed":
                    state, code, msg, since = "failed", "agent_failed", "Agent 状态异常", a["last_sync_at_ms"]
                elif running:
                    state, code, msg, since = "running", "", "", 0
                elif a["health"] == "online":
                    state, code, msg, since = "idle", "", "", 0
                else:
                    state, code, msg, since = "unknown", "", "", 0
                last_active = max(a["last_active_at_ms"], dm["last_message_at_ms"] if dm else 0)
                db.execute("UPDATE agents SET state=?, blocker_code=?, blocker_message=?, blocker_since_ms=?, "
                           "pending_count=?, last_active_at_ms=?, updated_at_ms=? WHERE account_id=? AND agent_id=?",
                           (state, code, msg, since, len(pend), last_active, now, self.account, a["agent_id"]))

    # retention

    def cleanup(self):
        """Drops old, acknowledged group messages except pending ones and those backing an open Inbox thread.

        An open topic state keeps that topic.  An open group-level state keeps the main conversation and legacy topics
        that never had their own state; a topic with its own state follows that state's open/closed flag.  Attachments
        go with their doomed owner message.
        """
        acct = self.account
        ack = int(self.store.meta("archive_ack_seq:" + acct, "0") or 0)
        bound = self.clock() - self.config["message_retention_days"] * 86400000
        keep_pending = "group_id NOT IN (SELECT group_id FROM agent_pending WHERE account_id=? AND status='pending')"
        with self.store.tx() as db:
            open_groups, protected_topics, known_topics = set(), set(), {}
            for r in db.execute("SELECT thread, is_open FROM inbox_state WHERE account_id=? AND kind='group'",
                                (acct,)).fetchall():
                parsed = parse_group_thread(r["thread"])
                if parsed is None:
                    continue
                gid, topic = parsed
                known_topics.setdefault(gid, set()).add(topic)
                if r["is_open"]:
                    if topic:
                        protected_topics.add((gid, topic))
                    else:
                        open_groups.add(gid)
            old = db.execute(
                "SELECT seq, group_id, thread_id FROM messages WHERE account_id=? AND scope='group' AND "
                "sent_at_ms<? AND seq<=? AND " + keep_pending, (acct, bound, ack, acct)).fetchall()
            doomed = []
            for r in old:
                gid, topic = r["group_id"], r["thread_id"] or ""
                protected = (gid, topic) in protected_topics or (
                    gid in open_groups and (not topic or topic not in known_topics.get(gid, ())))
                if not protected:
                    doomed.append(r["seq"])
            for start in range(0, len(doomed), 400):
                chunk = doomed[start:start + 400]
                marks = ",".join("?" * len(chunk))
                db.execute(
                    "DELETE FROM attachments WHERE account_id=? AND EXISTS (SELECT 1 FROM messages m WHERE "
                    "m.account_id=? AND m.group_id=attachments.group_id AND "
                    "m.message_id=attachments.owner_message_id AND m.seq IN (%s))" % marks,
                    [acct, acct] + chunk)
                db.execute("DELETE FROM messages WHERE account_id=? AND seq IN (%s)" % marks, [acct] + chunk)
            db.execute(
                "DELETE FROM attachment_locators WHERE account_id=? AND NOT EXISTS (SELECT 1 FROM attachments a WHERE "
                "a.account_id=attachment_locators.account_id AND a.group_id=attachment_locators.group_id AND "
                "a.message_id=attachment_locators.message_id AND a.key=attachment_locators.key)", (acct,))
            db.execute("DELETE FROM agent_pending WHERE account_id=? AND status<>'pending' AND resolved_at_ms<?",
                       (acct, bound))
        try:
            attachments.cleanup_cache(self.store, self.clock())
        except Exception:
            pass  # cache janitorial work never stops sync


def account_uid_hash(account):
    """The 16-hex UID hash inside a sign-in account id ("<space>|uid:<hash>"); "" for label-only accounts."""
    who = (account or "").rsplit("|", 1)[-1]
    h = who[4:] if who.startswith("uid:") else ""
    return h if len(h) == 16 and all(c in "0123456789abcdef" for c in h) else ""


def _messages(data):
    msgs = data.get("messages")
    if msgs is None:
        return []
    if not isinstance(msgs, list):
        raise UpstreamError("changed", 200, path="/api/coze_claw/message/list")
    return msgs


class Scheduler:
    """The background thread: a normal round every TICK seconds while signed in and the circuit allows it, plus
    realtime hint rounds. wake() forces the ordinary layered round; wake_hint() only refreshes named sessions. Hints
    are coalesced per session for a few seconds, bounded, and never force the full index/agents/backfill path."""

    def __init__(self, get_syncer, on_change, on_error, log, clock=now_ms, hint_interval_ms=8000,
                 hint_queue_most=256, recheck_ms=8000):
        self._get = get_syncer
        self._on_change = on_change
        self._on_error = on_error
        self._log = log
        self._clock = clock
        self._hint_interval_ms = hint_interval_ms
        self._hint_queue_most = hint_queue_most
        self._recheck_ms = recheck_ms
        self._wake = threading.Event()
        self._stop = threading.Event()
        self._hint_lock = threading.Lock()
        self._hints = set()
        self._hint_index = False
        self._catch_up = False
        self._hint_last = {}
        self._rechecks = {}  # group id -> due clock ms
        self._thread = None
        self._force = True

    def start(self):
        if self._thread is None:
            self._thread = threading.Thread(target=self._run, name="traelite-sync", daemon=True)
            self._thread.start()

    def wake(self, force=True):
        self._force = self._force or force
        self._wake.set()

    def wake_hint(self, session_ids, need_index=False, force=False):
        """Queues a realtime hint. Each session is accepted at most once per hint_interval_ms unless this is the
        delayed pending recheck (force). More than 256 queued sessions collapse into one merged index hint."""
        now = self._clock()
        woke = False
        with self._hint_lock:
            if need_index:
                self._hint_index = True
                woke = True
            for raw in session_ids or []:
                gid = norm.sid(raw)
                if not gid:
                    continue
                if not force and now - self._hint_last.get(gid, -10 ** 15) < self._hint_interval_ms:
                    continue
                if len(self._hints) >= self._hint_queue_most and gid not in self._hints:
                    self._hint_index = True
                    woke = True
                    break
                self._hints.add(gid)
                self._hint_last[gid] = now
                woke = True
            if len(self._hint_last) > 4096:
                cutoff = now - 3600000
                self._hint_last = {k: v for k, v in self._hint_last.items() if v >= cutoff}
        if woke:
            self._wake.set()

    def wake_catch_up(self):
        """Once after each WS connect/reconnect: index plus up to 20 marker-moved conversations."""
        with self._hint_lock:
            self._catch_up = True
        self._wake.set()

    def clear_hints(self):
        with self._hint_lock:
            self._hints.clear()
            self._hint_index = False
            self._catch_up = False
            self._rechecks.clear()

    def _take_hints(self):
        with self._hint_lock:
            ids = list(self._hints)
            self._hints.clear()
            index, self._hint_index = self._hint_index, False
            catch, self._catch_up = self._catch_up, False
            return ids, index, catch

    def _schedule_recheck(self, group_ids):
        if not group_ids:
            return
        due = self._clock() + self._recheck_ms
        with self._hint_lock:
            for gid in group_ids:
                self._rechecks[gid] = due

    def _due_rechecks(self):
        now = self._clock()
        with self._hint_lock:
            due = [gid for gid, at in self._rechecks.items() if at <= now]
            for gid in due:
                self._rechecks.pop(gid, None)
        return due

    def _recheck_wait_s(self):
        now = self._clock()
        with self._hint_lock:
            if not self._rechecks:
                return None
            due = min(self._rechecks.values())
        return max(0.0, (due - now) / 1000.0)

    def stop(self):
        self._stop.set()
        self._wake.set()

    def _run(self):
        while not self._stop.is_set():
            self._wake.clear()
            syncer = self._get()
            wait = TICK
            if syncer is not None:
                c = syncer.circuit
                if c.blocked:
                    wait = 3600
                elif not c.allowed():
                    wait = max(1, (c.retry_at - syncer.clock()) / 1000)
                else:
                    due = self._due_rechecks()
                    if due:
                        self.wake_hint(due, force=True)
                    ids, need_index, catch_up = self._take_hints()
                    if ids or need_index or catch_up:
                        try:
                            changed = syncer.hint_round(ids, need_index, catch_up=catch_up)
                            for scope in ("chats", "inbox"):
                                if changed.get(scope):
                                    self._on_change(scope)
                            self._schedule_recheck(syncer.pending_missing_groups & set(ids))
                        except UpstreamError as e:
                            self._on_error(e)
                            if not c.blocked:
                                wait = max(1, min(TICK, (c.retry_at - syncer.clock()) / 1000))
                        except Exception as e:  # a bug in a hint must not end the thread
                            self._log("hint round failed: %s" % type(e).__name__)
                    else:
                        force, self._force = self._force, False
                        try:
                            changed = syncer.round(force=force)
                            for scope in ("chats", "inbox"):
                                if changed.get(scope):
                                    self._on_change(scope)
                        except UpstreamError as e:
                            self._on_error(e)
                            if not c.blocked:
                                wait = max(1, min(TICK, (c.retry_at - syncer.clock()) / 1000))
                        except Exception as e:  # a bug in a round must not end the thread
                            self._log("round failed: %s" % type(e).__name__)
                    if c.allowed():
                        recheck_wait = self._recheck_wait_s()
                        if recheck_wait is not None:
                            wait = min(wait, max(0.05, recheck_wait))
            else:
                wait = 3600
            self._wake.wait(wait)
            self._wake.clear()
