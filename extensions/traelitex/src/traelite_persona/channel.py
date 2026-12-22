"""The /agent channel: own fresh live messages in, one quoted answer per original request out.

A request is authorized by the user having written it in this account, not by a per-reply phone prompt.  Replies
therefore ignore any target supplied by the hub and always go back to that message's group/topic.  The AI suffix is
mandatory and makes our own replies ineligible as new requests.  Ref/fragment keys in write_ops make retries
at-most-once; an unknown fragment stops all later fragments.
"""
import re
import threading
import time

from . import normalizer as norm
from .wire import RpcError
from .write_client import UNKNOWN_SEND, WriteClient, error_result

CHANNEL = "channel."
CANNOT_SEND = "cannot_send"
DEFAULT_PREFIX = "/agent"
DEFAULT_SUFFIX = "🤖 AI 代答，仅供参考"
SUFFIX_LEAST = 4
SUFFIX_MOST = 100
EMPTY_REQUEST = "结合上下文和引用消息判断要做什么。"
FRESH_MS = 600 * 1000
CONTEXT_MOST = 20
SCAN_SECONDS = 5
RETRY_SECONDS = (2, 5, 15)
MAX_CHANNEL_TEXT = 3800
MAX_OLD_HUB_TEXT = 40000


def normalize_prefix(raw):
    if isinstance(raw, str) and re.fullmatch(r"/[A-Za-z0-9][A-Za-z0-9_-]{0,31}", raw.strip()):
        return raw.strip()
    return DEFAULT_PREFIX


def normalize_suffix(raw):
    suffix = (raw or "").strip()[:SUFFIX_MOST].strip() if isinstance(raw, str) else ""
    return suffix if len(suffix) >= SUFFIX_LEAST else DEFAULT_SUFFIX


def agent_request(text, prefix=DEFAULT_PREFIX):
    """Returns the instruction after a valid prefix, "" for an empty instruction, or None for non-requests."""
    s = (text or "").lstrip()
    if s[:len(prefix)].lower() != prefix.lower():
        return None
    rest = s[len(prefix):]
    if rest and not (rest[0].isspace() or rest[0] in ":："):
        return None
    return rest.lstrip(" \t\r\n:：").strip()


class ChannelService:
    def __init__(self, store, writes, hub, account, get_client, clock, log,
                 prefix=DEFAULT_PREFIX, suffix=DEFAULT_SUFFIX, sleep=time.sleep,
                 retry_delays=RETRY_SECONDS):
        self.store = store
        self.writes = writes
        self.hub = hub
        self.account = account
        self.get_client = get_client
        self.clock = clock
        self.log = log
        self.prefix = normalize_prefix(prefix)
        self.suffix = normalize_suffix(suffix)
        self.sleep = sleep
        self.retry_delays = tuple(retry_delays)
        self._stop = threading.Event()
        self._wake = threading.Event()
        self._thread = None
        self._scan_lock = threading.Lock()
        self._after = {}
        self._start_seq = int(store.one("SELECT COALESCE(MAX(seq),0) AS s FROM messages")["s"])
        self._started_at_ms = int(self.clock())
        self._ref_locks = {}
        self._ref_locks_guard = threading.Lock()

    def start(self):
        if self._thread is None:
            self._thread = threading.Thread(target=self._loop, name="traelite-channel", daemon=True)
            self._thread.start()

    def stop(self):
        self._stop.set()
        self._wake.set()

    def wake(self):
        self._wake.set()

    def _loop(self):
        while not self._stop.is_set():
            self._wake.wait(SCAN_SECONDS)
            self._wake.clear()
            if self._stop.is_set():
                break
            try:
                self.scan_once()
            except Exception as exc:
                self.log("channel scan skipped: %s" % type(exc).__name__)

    def scan_once(self):
        """Hands each newly stored, eligible message over once. Returns the number of new hand-over attempts."""
        with self._scan_lock:
            account = self.account()
            if not account:
                return 0
            after = self._after.get(account, self._start_seq)
            rows = [dict(r) for r in self.store.all(
                "SELECT * FROM messages WHERE account_id=? AND scope='group' AND seq>? ORDER BY seq LIMIT 200",
                (account, after))]
            if not rows:
                return 0
            self._after[account] = max(r["seq"] for r in rows)
            handed = 0
            for m in rows:
                if self._eligible(account, m):
                    topic = m.get("thread_id") or ""
                    if not self.writes.claim_channel_request(account, m["message_id"], m["seq"], m["group_id"],
                                                             topic, m.get("sender_id") or ""):
                        continue
                    handed += 1
                    self._hand_over(account, m, agent_request(m["text"], self.prefix) or EMPTY_REQUEST)
            return handed

    def _eligible(self, account, m):
        if not m.get("mine") or m.get("type") not in ("TEXT", "POST"):
            return False
        if m.get("discovery") != "live":
            return False
        now = int(self.clock())
        sent_at = int(m.get("sent_at_ms") or 0)
        if now - sent_at > FRESH_MS or sent_at + 1000 < self._started_at_ms:
            # The second test also ignores a pre-restart message fetched by the first live/catch-up page.
            return False
        text = m.get("text") or ""
        if text.rstrip().endswith(self.suffix):
            return False
        if agent_request(text, self.prefix) is None:
            return False
        self_uid = self.store.meta("self_user_id:" + account)
        if self_uid and m.get("sender_id") != self_uid:
            return False
        group = self.store.group(account, m["group_id"])
        if group is None:
            return False
        # Without a verified/observed own UID, only the one-human Agent DM inference may stand in.  A project
        # group fails closed instead of treating the first speaker as the owner.
        if not self_uid and not group.get("is_agent_dm"):
            return False
        return True

    def _hand_over(self, account, m, instruction):
        message = {"id": m["message_id"], "text": instruction, "reply_to": m["message_id"]}
        quote = self._quote(account, m)
        if quote:
            message["quote"] = quote
        forward = self._forward(account, m)
        if forward:
            message["forward"] = forward
        last_exc = None
        for wait in self.retry_delays + (None,):
            try:
                self.hub.call(CHANNEL + "receive", {"contribution": "traelite", "message": message})
                self.writes.set_channel_status(account, m["message_id"], "received")
                return
            except Exception as exc:
                last_exc = exc
                if wait is None:
                    break
                self.sleep(wait)
        self.writes.set_channel_status(account, m["message_id"], "failed")
        self.log("channel receive failed after retries: %s" % type(last_exc).__name__)

    def _quote(self, account, m):
        parent = m.get("parent_id") or ""
        if not parent:
            return ""
        row = self.store.one("SELECT * FROM messages WHERE account_id=? AND group_id=? AND message_id=?",
                             (account, m["group_id"], parent))
        if row is None:
            return ""
        who = row["sender_name"] or ("我" if row["mine"] else "成员")
        return "%s：%s" % (who, norm.one_line(row["text"] or "[消息]", 300))

    def _forward(self, account, m):
        group = self.store.group(account, m["group_id"]) or {}
        kind = "Agent 1v1" if group.get("is_agent_dm") else "项目群"
        where = "%s『%s』" % (kind, group.get("title") or m["group_id"])
        thread_id = m.get("thread_id") or ""
        if thread_id:
            where += "，子话题 %s" % thread_id
        sql = "SELECT * FROM messages WHERE account_id=? AND scope='group' AND group_id=?"
        args = [account, m["group_id"]]
        if thread_id:
            sql += " AND thread_id=?"
            args.append(thread_id)
        sent_at = int(m.get("sent_at_ms") or 0)
        seq = int(m["seq"])
        sql += (" AND (sent_at_ms<? OR (sent_at_ms=? AND seq<?)) AND type<>'SYSTEM' "
                "ORDER BY sent_at_ms DESC, seq DESC LIMIT ?")
        args += [sent_at, sent_at, seq, CONTEXT_MOST]
        rows = self.store.all(sql, args)
        lines = []
        for row in reversed(rows):
            who = "我" if row["mine"] else (row["sender_name"] or "成员")
            lines.append("%s：%s" % (who, norm.one_line(row["text"] or "[消息]", 500)))
        prefix = "这条 /agent 写在%s。" % where
        if not lines:
            return prefix
        return prefix + "之前的最多 %d 条消息：\n%s" % (CONTEXT_MOST, "\n".join(lines))

    # channel.send

    def channel_send(self, params):
        ref = params.get("ref")
        if not isinstance(ref, str) or not ref.strip() or len(ref) > 200:
            raise RpcError("channel.send 缺少 ref", "invalid_params")
        ref = ref.strip()
        kind = params.get("kind")
        if kind not in ("answer", "note"):
            raise RpcError("只接受 answer 或 note 类型的 /agent 回包", CANNOT_SEND)
        reply_to = params.get("reply_to")
        if not isinstance(reply_to, str) or not reply_to:
            raise RpcError("回包必须指向一条本人 /agent 请求", CANNOT_SEND)
        text = params.get("text")
        if not isinstance(text, str) or not text.strip() or len(text) > MAX_OLD_HUB_TEXT:
            raise RpcError("回包正文为空或过长", "invalid_params")
        account = self.account()
        request = self._verified_request(account, reply_to)
        digest = self._ref_digest(ref, text)
        lock = self._ref_lock(account, ref)
        with lock:
            chunks = self._chunks(text)
            ids = []
            for index, chunk in enumerate(chunks, 1):
                key = "channel:" + ref if len(chunks) == 1 else "channel:%s:%d" % (ref, index)
                mid = self._send_one(account, key, digest, chunk, request, reply_to)
                if mid:
                    ids.append(mid)
            if len(chunks) == 1:
                return {"message_id": ids[0] if ids else ""}
            return {"message_id": ids[-1] if ids else "", "message_ids": ids}

    def channel_typing(self, _params):
        return {}

    def _verified_request(self, account, reply_to):
        row = self.writes.channel_request(account, reply_to)
        if row is None:
            raise RpcError("没有已验证的本人 /agent 请求", CANNOT_SEND)
        m = self.store.one("SELECT * FROM messages WHERE account_id=? AND group_id=? AND message_id=?",
                           (account, row["group_id"], reply_to))
        if m is None:
            raise RpcError("原 /agent 消息不在本地会话里", CANNOT_SEND)
        m = dict(m)
        if not m.get("mine") or m.get("type") not in ("TEXT", "POST"):
            raise RpcError("只能回复本人发出的 /agent", CANNOT_SEND)
        if agent_request(m.get("text") or "", self.prefix) is None \
                or (m.get("text") or "").rstrip().endswith(self.suffix):
            raise RpcError("原消息不是有效的 /agent 请求", CANNOT_SEND)
        self_uid = self.store.meta("self_user_id:" + account)
        if self_uid and m.get("sender_id") != self_uid:
            raise RpcError("原 /agent 的发送者不是当前账号", CANNOT_SEND)
        return {"group_id": row["group_id"], "topic_id": row.get("topic_id", "") or ""}

    def _send_one(self, account, key, digest, text, request, reply_to):
        old = self.writes.op(account, key)
        if old is not None:
            return self._finish_replay(old, digest).get("message_id", "")
        client = self.get_client()
        if client is None:
            raise RpcError("还没登录 TRAE Lite", "auth")
        row, first = self.writes.begin_op(account, key, digest)
        if not first:
            return self._finish_replay(row, digest).get("message_id", "")
        try:
            data = WriteClient(client).chat(request["group_id"], text, request["topic_id"], reply_to)
            mid = data.get("message_id", "")
        except Exception as exc:
            status, code, message = error_result(exc)
            self.writes.finish_op(account, key, status, error_code=code, error_text=message)
            raise RpcError(message, code)
        self.writes.finish_op(account, key, "done", result={"message_id": mid}, message_ref=mid)
        return mid

    def _finish_replay(self, row, digest):
        if row.get("args_hash") != digest:
            raise RpcError("同一个 channel ref 不能用于不同正文", CANNOT_SEND)
        if row.get("status") == "done":
            result = self.writes.result(row)
            return {"message_id": result.get("message_id", row.get("message_ref", ""))}
        if row.get("status") in ("failed", "blocked"):
            raise RpcError(row.get("error_text") or "回包失败", row.get("error_code") or "write_failed")
        raise RpcError(UNKNOWN_SEND, row.get("error_code") or "unknown_result")

    @staticmethod
    def _ref_digest(ref, text):
        from .write_store import args_hash
        return args_hash("channel.send", {"ref": ref, "text": text})

    def _ref_lock(self, account, ref):
        with self._ref_locks_guard:
            key = account + "|" + ref
            lock = self._ref_locks.get(key)
            if lock is None:
                lock = threading.RLock()
                self._ref_locks[key] = lock
            return lock

    def _chunks(self, text):
        base = text.rstrip()
        if base.endswith(self.suffix):
            base = base[:-len(self.suffix)].rstrip()
        room = MAX_CHANNEL_TEXT - len(self.suffix) - 2
        if len(base) <= room:
            return [base + "\n\n" + self.suffix]
        chunks = []
        for paragraph in re.split(r"(\n\s*\n)", base):
            if not paragraph:
                continue
            while len(paragraph) > room:
                cut = paragraph.rfind("\n", 0, room + 1)
                if cut < room // 2:
                    cut = room
                piece = paragraph[:cut].strip()
                if piece:
                    chunks.append(piece + "\n\n" + self.suffix)
                paragraph = paragraph[cut:].lstrip("\n")
            if paragraph.strip():
                # Packing paragraphs would be nicer, but one paragraph per piece keeps every piece below the cap
                # and never merges two unrelated blocks after a hard split.
                chunks.append(paragraph.strip() + "\n\n" + self.suffix)
        return chunks or [self.suffix]
