"""The connector: every connector.* method of the protocol (docs/connector-protocol.md), over a backend. It knows nothing of
LarkAgentX, so the whole of it runs against a fixture backend in the tests."""
import base64
import hashlib
import json
import os
import queue
import re
import secrets
import sqlite3
import threading
import time
from datetime import datetime, timezone

from . import calendar_card, feed, outbound, transport
from .hooks import delivery_id
from .real import (
    HistoryUnreadableError, RateLimitedError, SendPreparationError, SendRejectedError, UploadError,
    _post_blocks, parse_markdown_rich_text,
)
from .routes import DIRECT_KINDS, Route
from .wire import RpcError

ID = "larkx"
SECRETS = "connector.secrets."

# Inbox activity window, maximum chats polled, and per-thread context size.
INBOX_DAYS = 3
INBOX_MOST = 200
CONTEXT_LINES = 8
# Refresh stale or unknown group mute states in bounded batches (PullChatsByIdsRequest).
MUTE_REFRESH_SECONDS = 300
MUTE_REFRESH_MOST = 20
# The user's own reactions on unanswered incoming messages: the newest few of a conversation are looked up, at most
# this many per poll in one request, each again once its last read is this old. The hub decides what a reaction means.
REACTION_CANDIDATES = 3
REACTION_LOOKUP_MOST = 20
REACTION_REFRESH_SECONDS = 120
REACTION_OLD_SECONDS = 6 * 3600  # a message older than this is read again only every REACTION_OLD_REFRESH_SECONDS
REACTION_OLD_REFRESH_SECONDS = 1800
REACTION_KINDS = ("dm", "mention")  # conversations that can ask the user something; plain group topics never do
# The user's own reply handed to the hub as evidence, cut to this many characters.
OWNER_REPLY_MOST = 1000
# The newest message's text as last_text, cut to this length: the hub matches watch keywords in it; preview stays short.
LAST_TEXT_MOST = 4000
# An archive call reads this many messages at most, whatever the number of chats it asks for.
ARCHIVE_ROWS = 500
THREAD_MOST = 50
THREAD_MEDIA_MOST = 4 << 20
ARCHIVE_MEDIA_MOST = 20 << 20
# Local messages in larkx.db are kept for retention_days (default KEEP_DAYS, configurable via message_retention_days),
# then deleted on a periodic loop every PRUNE_SECONDS. While knowledge-base archiving is active (archive.changes seen
# within ARCHIVE_IDLE_SECONDS), only rows at or before the confirmed archive cursor are deleted; once archiving is off
# or idle past ARCHIVE_IDLE_SECONDS, all messages older than retention_days are pruned regardless of cursor.
KEEP_DAYS = 30
RETENTION_DAYS_LEAST = 1
RETENTION_DAYS_MOST = 365
PRUNE_SECONDS = 86400
ARCHIVE_IDLE_SECONDS = 300
META_ARCHIVE_SEQ = "archive_seq"
META_ARCHIVE_AT = "archive_seen_at"
# Catching up after a reconnect: the chats that moved last, and how far back in each.
CATCH_UP_CHATS = 30
CATCH_UP_MESSAGES = 50
FEED_SYNC_LIMIT = 500
INITIAL_UNREAD_CHATS = 30
HISTORY_PAGE_DEFAULT = 50
HISTORY_PAGE_MOST = 200
HISTORY_CHATS_CACHE_SECONDS = 60
SNAPSHOT_CHATS_MOST = 20
RECALL_WINDOW_SECONDS = 86400
RECALL_ACTIONS = frozenset(("larkx_send", "larkx_send_dm", "inbox.reply", "channel.send", "outbound.send"))
CHAT_KINDS = frozenset(("dm", "group", "bot", "official", "system"))
# The hub is told at most this often that something moved.
CHANGED_SECONDS = 0.2
# Trying a saved sign-in again when Feishu cannot be reached; how long sign-in waits for the connection.
RESTORE_RETRY_SECONDS = 30
LINK_WAIT_SECONDS = 5
CHANNEL = "channel."
CANNOT_SEND = "cannot_send"
SUPPRESSED_SEND_RESULT = "__larkx_suppressed__"
PUSH = "push"
# /agent: the user's own message starting with it goes to the assistant; the answer comes back in that chat.
AGENT_PREFIX = "/agent"
# The setting agent_prefix takes its place; the manifest's maxLength is the same. A prefix must start with "/" (not
# "//"), stay within [AGENT_PREFIX_LEAST, AGENT_PREFIX_MOST] characters, and contain no whitespace, control characters
# or colons so ordinary messages, URLs or delimiters cannot trigger an agent reply. Anything invalid keeps AGENT_PREFIX.
AGENT_PREFIX_LEAST = 2
AGENT_PREFIX_MOST = 32
REPLY_TARGET_REQUEST = "request"
REPLY_TARGET_QUOTED = "quoted"
AGENT_SUFFIX = "🤖 AI 代答，仅供参考"
# The setting agent_reply_suffix takes its place; the manifest's maxLength is the same. A shorter one than
# AGENT_SUFFIX_LEAST keeps the default: the user's own message ending with the line is not a request, and a line
# like "AI" would end too many of them.
AGENT_SUFFIX_MOST = 100
AGENT_SUFFIX_LEAST = 4
AGENT_EMPTY = "（只发了 %s：看上面的上下文和引用的消息，判断要做什么。）"
AGENT_TYPES = ("TEXT", "POST")
CHANNEL_IMAGE_MOST = 3 << 20
CHANNEL_IMAGES_MOST = 4
AGENT_FRESH_SECONDS = 600
AGENT_CONTEXT_MESSAGES = 20
MENTION_CONTEXT_MESSAGES = 50
MEMBERS_CACHE_SECONDS = 300
# channel.receive's chat_members: a direct chat is the user and one other person; a group's or topic group's count
# comes from its chat info, read at most once per chat every MEMBERS_CACHE_SECONDS (_chat_member_count).
DIRECT_MEMBERS = 2
AGENT_RETRY_SECONDS = [2, 5, 15]
# Reactions the user's own request gets: "on it" as soon as it is handed to the hub, swapped for "done" once an
# answer went out under it. Feishu's own reaction keys.
REACT_ON_IT = "OnIt"
REACT_DONE = "DONE"
# The send key a hook delivery claims, once per message id: a message with one is a hook command, not an /agent.
HOOK_KEY = "hook:"
HOOK_REPLY_KEY = "hook-reply:"
# A card's files, by its action and args, from actions.describe to actions.do: what the user confirmed is what is sent.
CARD_SECONDS = 86400
CARD_MOST = 64
SIGNED_OUT_ERROR = "还没登录飞书"
SIGN_IN_GUIDE = ["在连接器设置里打开「飞书（LarkAgentX）」，用飞书 App 扫码登录。"]
SEND_SCHEMA = {
    "type": "object",
    "properties": {
        "chat": {"type": "string", "description": "The chat's id, from larkx_chats or an inbox item."},
        "text": {"type": "string", "description": "The message, plain text or Markdown. Write @name exactly as in mentions. May be left out when image or file is given."},
        "mentions": {"type": "array", "maxItems": 100, "description": "People or bots to really @; a plain @name without an entry here is ordinary text.",
                     "items": {"type": "object", "additionalProperties": False, "required": ["id", "name"],
                               "properties": {"id": {"type": "string", "description": "The person or bot numeric id from larkx_members or larkx_search."},
                                              "name": {"type": "string", "description": "The exact display name from larkx_members or larkx_search."}}}},
        "reply_to": {"type": "string", "description": "A message's id (from larkx_messages), to answer in its topic; the picture and file go into the topic too."},
        "image": {"type": "string", "description": "Absolute path of a local picture on the hub's machine (PNG, JPEG, GIF, WebP or BMP, at most 10 MB), sent as its own Feishu image message after the text."},
        "file": {"type": "string", "description": "Absolute path of a local file on the hub's machine (at most 30 MB), sent as its own Feishu file message after the text and the picture."},
    },
    "required": ["chat"],
}
SEND_DM_SCHEMA = {
    "type": "object",
    "properties": {
        "user": {"type": "string", "description": "The person's id, from larkx_search."},
        "text": {"type": "string", "description": "The message, plain text or Markdown. May be left out when image or file is given."},
        "image": {"type": "string", "description": "Absolute path of a local picture on the hub's machine (PNG, JPEG, GIF, WebP or BMP, at most 10 MB), sent as its own Feishu image message after the text."},
        "file": {"type": "string", "description": "Absolute path of a local file on the hub's machine (at most 30 MB), sent as its own Feishu file message after the text and the picture."},
    },
    "required": ["user"],
}
ACTIONS = [
    {"name": "larkx_send", "input_schema": SEND_SCHEMA,
     "description": "Send a Feishu message to a chat as the user themself, not a bot. To really @ a person or bot, pass their id and exact name from larkx_members or larkx_search in mentions and write @name in text; @name alone is ordinary text. image and file send a local picture or file (absolute path) as messages of their own after the text. The user confirms the full text and each file's name, type and size on the phone first; nothing is uploaded before that."},
    {"name": "larkx_send_dm", "input_schema": SEND_DM_SCHEMA,
     "description": "Send a Feishu direct message to a person as the user themself, not a bot. image and file send a local picture or file (absolute path) as messages of their own after the text. The user confirms the full text and each file's name, type and size on the phone first; nothing is uploaded before that."},
    {"name": "larkx_react", "description": "Add or remove the signed-in user's reaction on a known message after confirmation.",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string"}, "message_id": {"type": "string"},
         "key": {"type": "string", "pattern": "^[a-zA-Z0-9_+-]{1,64}$"}, "active": {"type": "boolean"}},
         "required": ["chat", "message_id", "key", "active"]}},
    {"name": "larkx_mark_read", "description": "Mark a chat read through a known incoming message after user consent. Other participants may see this receipt.",
     "input_schema": {"type": "object", "properties": {"chat": {"type": "string"}, "message_id": {"type": "string"}},
                      "required": ["chat", "message_id"]}},
    {"name": "larkx_edit", "description": "Edit one of the signed-in user's own Feishu messages after phone confirmation (supports plain text, Markdown and @mentions).",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string", "description": "The chat id."},
         "message_id": {"type": "string", "description": "The message id of your own message to edit."},
         "text": {"type": "string", "description": "The updated message text (plain text or Markdown)."},
         "mentions": SEND_SCHEMA["properties"]["mentions"]},
         "required": ["chat", "message_id", "text"]}},
]
TOOLS = [
    {"name": "larkx_status", "description": "Say whether the user's Feishu account is signed in and its messages are being received.",
     "input_schema": {"type": "object", "properties": {}}},
    {"name": "larkx_chats", "description": "List known Feishu chats (synced from the feed and live traffic), newest first, with their ids, kinds and unread counts.",
     "input_schema": {"type": "object", "properties": {
         "limit": {"type": "integer", "minimum": 1, "maximum": 50},
         "query": {"type": "string", "description": "Only chats whose name contains this."},
         "unread_only": {"type": "boolean", "description": "Only chats that currently have unread messages."}}}},
    {"name": "larkx_messages", "description": "Read the latest messages of one Feishu chat, oldest first, with each message's id and topic root/parent ids (pass an id to larkx_send's reply_to to answer in that topic). For message search use larkx_search_messages or kb_search.",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string"},
         "limit": {"type": "integer", "minimum": 1, "maximum": 50}}, "required": ["chat"]}},
    {"name": "larkx_history", "description": "Read up to 50 older timeline positions in a known chat, oldest first. Pass the returned before cursor to continue.",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string"}, "before": {"type": "integer", "minimum": 1},
         "limit": {"type": "integer", "minimum": 1, "maximum": 50}}, "required": ["chat"]}},
    {"name": "larkx_context", "description": "Read messages before and after a specific message (or position) in a Feishu chat, backfilling missing positions from Feishu on demand.",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string", "description": "The chat id."},
         "message_id": {"type": "string", "description": "Anchor message id (optional when position is given)."},
         "position": {"type": "integer", "minimum": 1, "description": "Anchor timeline position (optional when message_id is given)."},
         "before": {"type": "integer", "minimum": 0, "maximum": 25, "description": "How many messages before the anchor to include (default 10)."},
         "after": {"type": "integer", "minimum": 0, "maximum": 25, "description": "How many messages after the anchor to include (default 10)."}},
         "required": ["chat"]}},
    {"name": "larkx_search_messages", "description": "Search Feishu messages by keyword, chat, sender or @me mentions (uses Feishu search with local cache fallback).",
     "input_schema": {"type": "object", "properties": {
         "query": {"type": "string", "description": "Search text (may be empty when chat, sender or at_me is set)."},
         "chat": {"type": "string", "description": "Restrict search to one chat id."},
         "sender": {"type": "string", "description": "Restrict search to messages sent by this numeric user id."},
         "at_me": {"type": "boolean", "description": "Only messages that mention the signed-in user."},
         "all_history": {"type": "boolean", "description": "Search full message history instead of only the last year."},
         "limit": {"type": "integer", "minimum": 1, "maximum": 50},
         "cursor": {"type": "string", "description": "Pagination cursor from a previous call."}}}},
    {"name": "larkx_message_emotions", "description": "Read inline emotion keys and aggregate reaction counts for up to 50 locally known messages in one chat. Returns JSON by message id. No participant identities.",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string"},
         "include_mine": {"type": "boolean", "description": "Include the signed-in user’s own reaction keys."},
         "message_ids": {"type": "array", "items": {"type": "string"}, "minItems": 1, "maxItems": 50}},
         "required": ["chat", "message_ids"]}},
    {"name": "larkx_members", "description": "List members and bots of a Feishu group chat with their numeric ids and exact display names for real @ mentions.",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string"},
         "limit": {"type": "integer", "minimum": 1, "maximum": 200}}, "required": ["chat"]}},
    {"name": "larkx_search_docs", "description": "Search Feishu cloud docs and Wiki pages by keyword, owner or chat; returns titles, types, URLs, owners, update times and snippets.",
     "input_schema": {"type": "object", "properties": {
         "query": {"type": "string", "description": "Search text (empty lists recent docs/wiki)."},
         "owner": {"type": "string", "description": "Restrict to docs owned by this numeric user id."},
         "chat": {"type": "string", "description": "Restrict to docs shared in this chat id."},
         "only_title": {"type": "boolean", "description": "Match titles only."},
         "only_comment": {"type": "boolean", "description": "Search inside comments only."},
         "limit": {"type": "integer", "minimum": 1, "maximum": 50},
         "cursor": {"type": "string", "description": "Pagination cursor from a previous call."}}}},
    {"name": "larkx_read_doc", "description": "Read the full body of a Feishu cloud document (docx, wiki pointing to docx/doc, or legacy docs) as clean Markdown with outline and permission flags.",
     "input_schema": {"type": "object", "properties": {
         "url": {"type": "string", "description": "Full Feishu / Lark document link (https://<tenant>.feishu.cn/docx/... or /wiki/... or /docs/...)."},
         "max_chars": {"type": "integer", "minimum": 500, "maximum": 40000, "description": "Maximum Markdown characters to return (default 12000)."}},
         "required": ["url"]}},
    {"name": "larkx_thread", "description": "Read replies inside a Feishu topic or thread (fetches missing replies from Feishu by thread id or root message id).",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string", "description": "The chat id."},
         "thread_id": {"type": "string", "description": "The thread id or root message id of the topic."},
         "before": {"type": "integer", "minimum": 1, "description": "Exclusive position cursor to page older replies."},
         "limit": {"type": "integer", "minimum": 1, "maximum": 50}},
         "required": ["chat", "thread_id"]}},
    {"name": "larkx_read_state", "description": "Check how many participants have read or not read a specific Feishu message (returns read/unread counts and user ids).",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string"}, "message_id": {"type": "string"}},
         "required": ["chat", "message_id"]}},
    {"name": "larkx_search", "description": "Find Feishu people and groups by name; gives the ids larkx_send_dm and larkx_messages take.",
     "input_schema": {"type": "object", "properties": {"query": {"type": "string"}}, "required": ["query"]}},
]


def _mentions(args, text):
    if not args.get("mentions"):
        return []
    try:
        parse_markdown_rich_text(text, args.get("mentions") or [])
    except ValueError as e:
        raise RpcError(str(e), "invalid_params") from e
    return args.get("mentions") or []


def rfc3339(at):
    return datetime.fromtimestamp(at, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def local_time(at):
    return datetime.fromtimestamp(at).strftime("%m-%d %H:%M")


def normalize_retention_days(value):
    """The local message retention window (message_retention_days) in days; invalid values keep KEEP_DAYS."""
    if isinstance(value, bool) or not isinstance(value, int):
        return KEEP_DAYS
    if value < RETENTION_DAYS_LEAST or value > RETENTION_DAYS_MOST:
        return KEEP_DAYS
    return value


def normalize_quoted_reply_target(value):
    if isinstance(value, str) and value.strip().lower() == REPLY_TARGET_QUOTED:
        return REPLY_TARGET_QUOTED
    return REPLY_TARGET_REQUEST


def _parse_int(value):
    try:
        return int(value)
    except (TypeError, ValueError):
        return 0


def _parse_float(value):
    try:
        return float(value)
    except (TypeError, ValueError):
        return 0.0


def media_ref(msg_id, key):
    return "m:%s:%s" % (msg_id, key)


class Connector:
    def __init__(self, backend, store, hub, rules="", suffix="", prefix="", retention_days=KEEP_DAYS, command_threads=()):
        self.backend = backend
        # The user's own triage rules (setting triage_rules): handed over with every inbox item, the hub uses them
        # instead of its global ones. The hub reads at most 4000 characters.
        self.rules = (rules or "").strip()[:4000]
        # The trigger prefix (setting agent_prefix). Blank or invalid values keep AGENT_PREFIX so ordinary messages
        # cannot accidentally trigger an agent reply.
        self.prefix = normalize_agent_prefix(prefix)
        self.command_threads = command_threads
        self.routes = {}
        self.chat_filters = {}
        self._sending = set()
        self.retention_days = normalize_retention_days(retention_days)
        self.inbox_triage_chats = frozenset()
        self.inbox_exclude_chats = frozenset()
        self.inbox_exclude_direct_chats = False
        self.auto_react_enabled = False
        self.auto_react_emoji = "OK"
        # The line every /agent answer ends with (setting agent_reply_suffix). Blank or too short keeps AGENT_SUFFIX: an
        # answer is always marked as written by AI. Stripped after the cut too, since a message is matched against it
        # rstripped.
        suffix = (suffix or "").strip()[:AGENT_SUFFIX_MOST].strip()
        self.suffix = suffix if len(suffix) >= AGENT_SUFFIX_LEAST else AGENT_SUFFIX
        # A fresh message from the signed-in user with a real AT element for that same account is also a request.
        self.mention = True
        # Non-owner direct-chat requests are off by default. These lists only avoid reporting obviously inadmissible
        # messages; the hub still owns guest policy and must reject a sender or chat that is not currently allowed.
        self.guest_dm_enabled = False
        self.guest_dm_allowed_senders = frozenset()
        self.guest_dm_allowed_chats = frozenset()
        # A request (group or direct chat) carries its topic or reply-chain root as the channel message's thread: the
        # hub keeps one conversation per topic/chain (setting agent_group_topics).
        self.topics = True
        # A non-topic /agent reply opens a thread under the request by default (setting agent_reply_in_thread). When
        # False, replies to non-topic requests stay in the main chat stream as quoted replies, while requests already
        # inside a topic still reply in that topic.
        self.reply_in_thread = True
        self.quoted_reply_target = REPLY_TARGET_REQUEST
        # Requests whose "on it" reaction was already swapped for "done" (several answers may go under one).
        self._reacted_done = set()
        # The user's own /commands that go to their own address instead of the assistant (hooks.Hooks), or None.
        self.hooks = None
        # Directories no picture or file may be sent from: the program's data directory (main.py sets it).
        self.private_dirs = ()
        # The files each confirmation card showed (CARD_SECONDS, CARD_MOST): {card key: (shown at, [fingerprint])}.
        self._cards = {}
        self._cards_lock = threading.Lock()
        self.store = store
        self.hub = hub
        self._ready = threading.Event()
        self._boot_error = ""
        self._lock = threading.Lock()
        # Serialize backend authentication changes; logout also cancels startup restoration before taking this lock.
        self._session_lock = threading.RLock()
        # History may wait on the network independently of sends. Authentication
        # transitions take both locks in this order so no call spans two logins.
        self._history_lock = threading.RLock()
        self._restore_cancel = threading.Event()
        self.messaging = False
        self._account_id = ""
        self._account = ""
        self._signed_in = False
        self._expired = False
        self._link_up = False
        self._linked = threading.Event()
        # The user's chat with themself, by account: where pushes go. Emptied at every sign-in and sign-out, so the first
        # push of each sign-in checks the chat again (_own_chat).
        self._own_chats = {}
        # Group member/bot roster cache, keyed by chat id: (fetched_at, fetched_limit, list[member]).
        # Cleared on sign-in and sign-out; _account_gen prevents an in-flight fetch from repopulating after account change.
        self._members_cache = {}
        # Group member counts for chat_members, keyed by chat id: (fetched_at, count), count 0 when unknown. Cleared
        # with the roster cache and guarded by the same _account_gen.
        self._member_counts = {}
        self._account_gen = 0
        self._recent_history = {}
        self._unreachable = False
        self._last_event = 0.0
        self._last_sync = 0.0
        self._last_prune = 0.0
        self._started_at = 0.0
        self._prune_lock = threading.Lock()
        self._mute_lock = threading.Lock()
        self._archived_seq = _parse_int(store.get_meta(META_ARCHIVE_SEQ))
        self._last_archive_at = _parse_float(store.get_meta(META_ARCHIVE_AT))
        self._meta_archive_seq = self._archived_seq
        self._meta_archive_at = self._last_archive_at
        self._stop = threading.Event()
        self._close_event = threading.Event()
        self._catch_stop = threading.Event()
        self._catch_queue = queue.Queue()
        self._catch_pending = False
        self._worker_lock = threading.Lock()
        self._workers = set()
        self._closed = False
        self._catch_thread = None
        self._dirty = threading.Event()
        self._history_chats_synced_at = 0.0
        self._recall_lock = threading.Lock()
        self.methods = {
            "status": self.status, "tools.list": self.tools_list, "tools.call": self.tools_call,
            "actions.list": self.actions_list, "actions.describe": self.actions_describe, "actions.do": self.actions_do,
            "recall.can": self.recall_can, "recall.do": self.recall_do,
            "inbox.collect": self.inbox_collect, "inbox.reply": self.inbox_reply, "inbox.settle": self.inbox_settle,
            "snapshot.get": self.snapshot_get,
            "thread.page": self.thread_page, "thread.media": self.thread_media,
            "outbound.prepare": self.outbound_prepare, "outbound.send": self.outbound_send,
            "archive.changes": self.archive_changes, "archive.media": self.archive_media,
            "history.chats": self.history_chats, "archive.history": self.archive_history,
            "history.anchors": self.history_anchors,
            "items.list": self.items_list, "items.doc_title": self.items_doc_title,
            "login.step": self.login_step, "logout": self.logout,
        }
        self.channel_methods = {"send": self.channel_send, "typing": self.channel_typing}

    def forward_message(self, message_id, target_chat_id, *, thread_id=None, cid=None):
        """Forward one existing message through the backend's native single-message operation."""
        return self.backend.forward_message(message_id, target_chat_id, thread_id=thread_id, cid=cid)

    def start(self):
        """Gets the program going behind the handshake: the hub does not wait for the dependencies or the sign-in."""
        threading.Thread(target=self._boot, daemon=True).start()
        threading.Thread(target=self._announce, daemon=True).start()

    def _boot(self):
        try:
            self.backend.prepare()
        except Exception as e:
            self._boot_error = str(e) or type(e).__name__
            self._ready.set()
            return
        with self._session_lock:
            if self._restore_cancel.is_set():
                self._ready.set()
                return
            self.backend.on_credentials(self._save_credentials)
            try:
                saved = self._load_credentials()
            except Exception as e:
                self._log("reading the sign-in failed: %s" % type(e).__name__)
                saved = None
        while saved and not self._restore_cancel.is_set():
            try:
                with self._session_lock, self._history_lock:
                    if self._restore_cancel.is_set():
                        break
                    account = self.backend.restore(saved)
                    # A logout can cancel an in-flight restore while waiting for the backend operation to finish.
                    if self._restore_cancel.is_set():
                        self.backend.logout()
                        break
                    self._begin(account)
                break
            except self.backend.Expired:
                if not self._restore_cancel.is_set():
                    self._expired = True
                break
            except Exception as e:
                if self._restore_cancel.is_set():
                    break
                # Feishu cannot be reached, which says nothing about the session: keep it and try again.
                self._log("restoring the sign-in failed: %s" % type(e).__name__)
                self._unreachable = True
                self._ready.set()
                self._restore_cancel.wait(RESTORE_RETRY_SECONDS)
        self._unreachable = False
        self._ready.set()

    def _load_credentials(self):
        data = self.hub.call(SECRETS + "load", {"contribution": ID}).get("data")
        return json.loads(base64.b64decode(data)) if data else None

    def _save_credentials(self, saved):
        data = base64.b64encode(json.dumps(saved).encode()).decode()
        self.hub.call(SECRETS + "save", {"contribution": ID, "data": data})

    def _begin(self, account):
        """Signed in as account: starts listening."""
        with self._lock:
            self._account_id = account["id"]
            self._account = account["name"]
            self._signed_in = True
            self._expired = False
            self._own_chats = {}
            self._members_cache = {}
            self._member_counts = {}
            self._account_gen += 1
        if self.messaging and not self.store.get_meta("messaging_owner"):
            self.store.set_meta("messaging_owner", self._account_id)
        self._stop.set()
        self._stop = threading.Event()
        self._linked.clear()
        self._dirty.set()
        if not self._closed:
            threading.Thread(target=self._listen, args=(self._stop,), name="larkx-listen", daemon=True).start()
        self._linked.wait(LINK_WAIT_SECONDS)

    def _listen(self, stop):
        thread = threading.current_thread()
        with self._worker_lock:
            if self._closed:
                return
            self._workers.add(thread)
        try:
            self.backend.listen(self._on_live, self._on_link, stop)
        finally:
            with self._worker_lock:
                self._workers.discard(threading.current_thread())

    def close(self):
        """Stop receiving and wait for history writes before closing the store; safe to call more than once."""
        with self._worker_lock:
            self._closed = True
            self._stop.set()
            self._close_event.set()
            self._dirty.set()
            self._catch_stop.set()
            self._catch_queue.put(None)
        if self._catch_thread is not None:
            self._catch_thread.join(30)
            with self._worker_lock:
                self._workers.discard(self._catch_thread)
        while True:
            with self._worker_lock:
                workers = [w for w in self._workers if w is not threading.current_thread()]
            if not workers:
                break
            for worker in workers:
                worker.join(30)
        self.store.close()

    def _on_live(self, m):
        """A message pushed on the long connection: kept like any other, the user's own hook command goes to their
        hook, and their own /agent to the assistant. Fetched history never does either (catch_up calls on_message), so
        a restart handles nothing twice."""
        if self.on_message(m):
            if m.get("type") != "SYSTEM":
                pos = int(m.get("position") or 0)
                if self._account_id and m.get("sender") == self._account_id:
                    self.store.mark_chat_read(m["chat"], pos)
                elif pos > 0:
                    self.store.record_incoming_unread(m["chat"], pos)
                    self._maybe_auto_react(m)
            if not self._maybe_hook(m):
                self._maybe_agent(m)
                self._maybe_guest_dm(m)

    def _is_excluded(self, chat_id, kind=""):
        """Whether chat_id is excluded from inbox, snapshot, archive and history by privacy configuration."""
        cid = str(chat_id or "").strip()
        if cid and cid in self.inbox_exclude_chats:
            return True
        if self.inbox_exclude_direct_chats:
            if not kind and cid:
                row = self.store.chat(cid)
                kind = (row or {}).get("kind") or ""
            if kind == "dm":
                return True
        return False

    def _maybe_auto_react(self, m):
        """Optionally add one acknowledgement emoji on fresh live DMs or @-mentions (opt-in, once per message)."""
        if not self.auto_react_enabled or not self._signed_in:
            return
        chat_id = str(m.get("chat") or "")
        msg_id = str(m.get("id") or "")
        if not chat_id or not msg_id:
            return
        if time.time() - float(m.get("at") or 0) > AGENT_FRESH_SECONDS:
            return
        row = self.store.chat(chat_id) or {}
        kind = row.get("kind") or m.get("chat_kind") or "group"
        if self._is_excluded(chat_id, kind) or row.get("bot") or kind == "bot":
            return
        if kind != "dm" and not m.get("at_me"):
            return
        if self._is_outgoing(m):
            return
        key = "auto-react:" + msg_id
        claimed, _ = self.store.claim_send(key)
        if not claimed:
            return
        emoji = self.auto_react_emoji or "OK"
        try:
            self.backend.react(msg_id, emoji)
            self.store.finish_send(key, emoji)
        except Exception as e:
            self.store.release_send(key)
            self._log("auto reaction failed: %s" % type(e).__name__)

    def _on_link(self, state):
        """The long connection went up, went down, or the session is over."""
        with self._lock:
            self._link_up = state == "up"
            if state == "expired":
                self._signed_in = False
                self._expired = True
        self._linked.set()
        if state == "up":
            with self._worker_lock:
                if not self._catch_pending and not self._closed:
                    self._catch_pending = True
                    if self._catch_thread is None:
                        self._catch_thread = threading.Thread(target=self._catch_worker, name="larkx-catch-up", daemon=True)
                        self._workers.add(self._catch_thread)
                        self._catch_thread.start()
                    self._catch_queue.put(True)

    def _catch_worker(self):
        while True:
            item = self._catch_queue.get()
            try:
                if item is None:
                    return
                self.catch_up()
            finally:
                with self._worker_lock:
                    self._catch_pending = False
                    self._catch_queue.task_done()

    def catch_up(self):
        """Syncs existing conversations from the feed, pulls initial unread messages for the inbox, and closes gaps."""
        self._sync_feed_on_connect()
        for chat in self.store.chats(CATCH_UP_CHATS):
            if self._catch_stop.is_set():
                return
            try:
                info = self.backend.chat_info(chat["id"]) or {}
                if chat.get("kind") == "group":
                    self._record_mute(chat["id"], info)
                self._fetch_gap(chat["id"], info)
            except Exception as e:
                self._log("catching up failed: %s" % type(e).__name__)

    def _sync_feed_on_connect(self):
        """Populate known conversations from Feishu's feed and pull recent messages for unread chats so a freshly
        signed-in account sees existing unread DMs and mentions right away without waiting for new pushes."""
        feed_fn = getattr(self.backend, "feed_cards", None)
        if not feed_fn or not self._signed_in:
            return
        try:
            result = feed_fn(limit=FEED_SYNC_LIMIT, include_done=False, include_box=True) or {}
        except Exception as e:
            self._log("syncing feed failed: %s" % type(e).__name__)
            return
        now = time.time()
        chats = result.get("chats") or []
        unread_candidates = []
        for item in chats:
            if self._catch_stop.is_set():
                return
            if not isinstance(item, dict) or not item.get("id"):
                continue
            self.store.upsert_feed_chat(item, now)
            if item.get("unread", 0) > 0 and item.get("last_position", 0) > 0 and not item.get("done"):
                if item.get("kind") == "dm" or item.get("mute") != "muted" or item["id"] in self.inbox_triage_chats:
                    unread_candidates.append(item)
        for m in result.get("messages") or []:
            if self._catch_stop.is_set():
                return
            if isinstance(m, dict) and m.get("id") and m.get("chat"):
                self.on_message(m)
        unread_candidates.sort(key=lambda c: (0 if c.get("kind") == "dm" else 1, -(c.get("last_at") or 0)))
        for item in unread_candidates[:INITIAL_UNREAD_CHATS]:
            if self._catch_stop.is_set():
                return
            cid = item["id"]
            last_pos = int(item.get("last_position") or 0)
            known = self.store.newest_position(cid)
            if last_pos <= known:
                continue
            want = min(max(int(item.get("unread") or 0), CONTEXT_LINES), CATCH_UP_MESSAGES)
            first = max(known + 1, last_pos - want + 1)
            try:
                for m in self.backend.history(cid, list(range(first, last_pos + 1))):
                    if self._catch_stop.is_set():
                        return
                    self.on_message(m)
            except Exception as e:
                self._log("fetching initial unread failed: %s" % type(e).__name__)
        if chats:
            self._dirty.set()

    def _fetch_gap(self, chat, info):
        """Fetches what the store lacks of a chat up to the newest position its chat info reports, the newest
        CATCH_UP_MESSAGES at most. A chat the store has nothing of is left alone: its history is not backfilled."""
        newest = (info or {}).get("last_position") or 0
        known = self.store.newest_position(chat)
        if known and newest > known:
            first = max(known + 1, newest - CATCH_UP_MESSAGES + 1)
            for m in self.backend.history(chat, list(range(first, newest + 1))):
                if self._catch_stop.is_set():
                    return
                self.on_message(m)

    def _fetch_unpushed(self, chat, info):
        """Closes the gap of a group whose chat info the mute refresh just read. The long connection does not deliver
        every message while it is up (seen with some bot cards and with files sent together), and catch_up only runs
        on a reconnect over the CATCH_UP_CHATS newest chats, so such a message never reached the store. The refresh
        already holds the newest position, so this costs a request only when something is missing."""
        try:
            self._fetch_gap(chat, info)
        except Exception as e:
            self._log("fetching unpushed messages failed: %s" % type(e).__name__)

    def on_message(self, m):
        """One message, live or fetched. True when it is new."""
        mine = bool(self._account_id) and m.get("sender") == self._account_id
        name = "" if m.get("type") == "SYSTEM" else self._sender_name(m, mine)
        self.store.touch_chat(m["chat"], m.get("chat_kind") or "group", m.get("at") or 0)
        if not self.store.add_message(m, name, mine):
            return False
        self._name_chat(m, name, mine)
        with self._lock:
            self._last_event = time.time()
        self._dirty.set()
        return True

    # /agent: the channel (docs/extensions/channels.md "Contributing a channel" in Persona)

    def _agent_request(self, m, me):
        """Use the same request rules for channel.send and live receipt."""
        resolved = self._resolve_agent_request(m, me)
        return resolved[0] if resolved is not None else None

    def configure_routes(self, routes):
        self.routes = routes
        self.channel_methods["reply"] = self.channel_reply
        self._acks = {rule.options.get(field, "").strip() for rule in routes.values()
                      for field in ("ack_text", "followup_ack_text")} - {""}
        self._suffixes = tuple(rule.options["suffix"].strip() for rule in routes.values()
                               if rule.options.get("suffix", "").strip())
        self.store.index_sent_messages()

    def _tracks_sends(self):
        """Whether posts without the AI-answer mark come back as the user's own messages: local routes' answers and
        command hook answers. Their copies are then recognized by id (or, while sending, by chat and text)."""
        hooks = self.hooks
        return bool(self.routes) or (hooks is not None and hooks.replies)

    def _is_outgoing(self, message):
        text = (message.get("text") or "").rstrip()
        if text.endswith(self.suffix):
            return True
        if not self._tracks_sends():
            return False
        if self.routes and (text in self._acks or text.endswith(self._suffixes)):
            return True
        return (any((message["chat"], source.rstrip()) in self._sending for source in _command_texts(message))
                or self.store.sent_message(message["id"], message.get("sender")))

    def _external_request(self, source, direct=False):
        for rule in self.routes.values():
            if rule.key and (not direct or rule.options.get("direct", False)):
                if agent_request(source, rule.command, normalized=True) is not None:
                    return source.strip(), rule.command, rule
        if not direct:
            return source, self.prefix, self.routes.get(self.prefix.lower())

    def _resolve_agent_request(self, m, me):
        """Return the request, its trigger, and its custom routing rule, if any."""
        resolved = self._match_agent_request(m, me)
        if resolved is None or not self.chat_filters:
            return resolved
        _, trigger, _ = resolved
        entry = "agent" if trigger == self.prefix else "routes"
        kind = m.get("chat_kind") or (self.store.chat(m["chat"]) or {}).get("kind")
        direct = str(kind or "").strip().lower() in DIRECT_KINDS
        rule = self.chat_filters.get(("dm_chat_filters" if direct else "group_chat_filters", entry))
        if rule is not None:
            mode, chat_ids = rule
            if (str(m.get("chat") or "").strip() in chat_ids) != (mode == "allowlist"):
                return None
        return resolved

    def _match_agent_request(self, m, me):
        text = m.get("text") or ""
        if self._is_outgoing(m):
            return None
        if self.store.claimed(HOOK_KEY + m["id"]):
            return None
        sources = _command_texts(m)
        for source in sources:
            request = agent_request(source, self.prefix)
            if request is not None:
                return self._external_request(request)
        for source in sources:
            matched = self._external_request(source, direct=True)
            if matched:
                return matched
            for route in self.command_threads:
                request = agent_request(source, route.command, normalized=True)
                if request is not None:
                    return request, route.command, route
        if self.mention:
            request = mention_request(text, m.get("mentions"), me)
            if request is not None:
                return self._external_request(request)
        return None

    def _own_fresh(self, m):
        """The signed-in account when m is its own fresh text or rich text, else "": what a request has to be."""
        with self._lock:
            me = self._account_id
        if not me or m.get("sender") != me or m.get("type") not in AGENT_TYPES:
            return ""
        if time.time() - (m.get("at") or 0) > AGENT_FRESH_SECONDS:
            return ""
        return me

    def _is_own_chat(self, me, chat):
        with self._session_lock:
            if not self._signed_in or self._account_id != me:
                return False
            try:
                own = self._own_chat(me)
            except RpcError:
                return False
            return bool(own) and own == chat

    def _maybe_agent(self, m):
        """Hands the user's own fresh assistant command or self-mention to the hub, which puts it in the assistant's chat and
        answers through channel.send. Someone else's request, an old one, and our own answers never count."""
        me = self._own_fresh(m)
        if not me:
            return
        resolved = self._resolve_agent_request(m, me)
        if resolved is None:
            return
        request, trigger, route = resolved
        custom_thread = ack = ""
        fields = {}
        include_context = True
        if route is not None:
            try:
                if isinstance(route, Route):
                    request, reset, fields = route.parse(request)
                    own_chat = route.scoped_dm(m) and self._is_own_chat(me, m["chat"])
                    custom_thread, ack = route.session(self.store, m, time.time(), reset, own_chat=own_chat)
                    include_context = route.options.get("include_context", True)
                else:
                    request, reset = route.request(request)
                    custom_thread = route.thread(self.store, m.get("chat"), m["id"], time.time(), reset)
                    ack = route.ack_text
            except (ValueError, sqlite3.Error) as error:
                self._log("routing %s failed: %s" % (trigger, type(error).__name__))
                return
        threading.Thread(target=self._hand_over, args=(m, request),
                         kwargs={"trigger": trigger, "custom_thread": custom_thread, "ack": ack,
                                 "fields": fields, "include_context": include_context}, daemon=True).start()

    def _guest_request(self, m, me):
        """The trigger and stripped request text from an allowed visitor, or None. The owner and their own chat never
        take this path; display names are irrelevant because only stable sender and chat ids are matched."""
        if not self.guest_dm_enabled or not self.guest_dm_allowed_senders or me == m.get("sender"):
            return None
        if str(m.get("chat_kind") or "").strip().lower() != "dm" or m.get("type") not in AGENT_TYPES:
            return None
        sender = str(m.get("sender") or "")
        chat = str(m.get("chat") or "")
        if not m.get("id") or not sender or not chat or sender not in self.guest_dm_allowed_senders:
            return None
        if self.guest_dm_allowed_chats and chat not in self.guest_dm_allowed_chats:
            return None
        if time.time() - (m.get("at") or 0) > AGENT_FRESH_SECONDS:
            return None
        # A direct-chat topic reply is the one supported chain: the decoder marks it with a negative position and a
        # distinct root. Main-stream quotes keep a positive position, and group topics stay excluded. Require all
        # the topic evidence so a malformed or ambiguous message fails closed; no prior topic content is forwarded.
        root = str(m.get("root") or "")
        dm_topic = ((m.get("position") or 0) < 0 and bool(m.get("in_topic"))
                    and root not in ("", "0", str(m.get("id") or "")))
        if not dm_topic and ((m.get("position") or 0) < 0 or m.get("in_topic") or root
                             or any(str(m.get(key) or "") not in ("", "0")
                                    for key in ("parent", "topic_id", "thread_id"))):
            return None
        text = m.get("text") or ""
        if text.rstrip().endswith(self.suffix) or self.store.claimed(HOOK_KEY + m["id"]):
            return None
        for source in _command_texts(m):
            request = agent_request(source, self.prefix)
            if request is not None:
                return "agent", request
        if self.mention:
            request = mention_request(text, m.get("mentions"), me)
            if request is not None:
                return "mention", request
        return None

    def _maybe_guest_dm(self, m):
        """Hands one live, fresh, allowlisted non-owner DM trigger to the hub. _on_live is the only caller, so history
        catch-up cannot invoke it. Unlike the owner path this gathers no prior messages, members, quote or images."""
        with self._lock:
            me = self._account_id
        if not me:
            return
        found = self._guest_request(m, me)
        # A message from somebody else cannot be in the owner's one-member self-chat. If a push already verified that
        # chat id, exclude it as well; never create or query a self-chat just to decide whether a DM may be a guest.
        if found is None or self._own_chats.get(me) == m["chat"]:
            return
        trigger, request = found
        message = {
            "id": m["id"], "text": request or (AGENT_EMPTY % self.prefix),
            "chat_id": m["chat"], "chat_kind": "direct", "owner": False,
            "guest": {"version": 1, "sender_id": m["sender"], "chat_id": m["chat"],
                      "trigger": trigger, "request_id": m["id"]},
        }
        threading.Thread(target=self._hand_over_guest, args=(m, message), daemon=True).start()

    def _hand_over_guest(self, m, message):
        for wait in AGENT_RETRY_SECONDS + [None]:
            try:
                self.hub.call(CHANNEL + "receive", {"contribution": ID, "message": message})
            except Exception as e:
                if wait is None:
                    self._log("handing a guest request to the hub failed: %s" % type(e).__name__)
                    return
                time.sleep(wait)
            else:
                # Only a successful handover opens the local answer guard. The hub remains the authority on whether
                # a turn may run; this row identifies the exact request and destination an answer may use.
                try:
                    self.store.register_guest_request(m["id"], m["chat"], m["sender"], m.get("at") or time.time())
                except Exception as e:
                    self._log("recording a guest request failed: %s" % type(e).__name__)
                return

    def _send_command_ack(self, m, ack):
        root = (m.get("root") or "").strip()
        target = root if root not in ("", "0") and self._in_topic(m, root) else m["id"]
        try:
            self._channel_out("command-ack:" + m["id"], m["chat"], ack, target, account=m["sender"], parent=m["id"])
        except (RpcError, sqlite3.Error) as error:
            self._log("custom command acknowledgement failed: %s" % type(error).__name__)

    def _hand_over(self, m, request, trigger=None, custom_thread="", ack="", fields=None, include_context=True):
        trigger = trigger or self.prefix
        with self._lock:
            generation = self._account_gen
        if ack:
            self._send_command_ack(m, ack)
        self._react(m["id"], REACT_ON_IT)
        message = {"id": m["id"], "text": request or (AGENT_EMPTY % trigger)}
        message.update(fields or {})
        if custom_thread:
            chat_id = str(m.get("chat") or "").strip()
            if chat_id:
                message["chat_id"] = chat_id
            thread = custom_thread
        else:
            message.update(_channel_routing(m, topics=self.topics))
            thread = self._thread(m)
        if thread:
            message["thread"] = thread
        members = self._chat_member_count(m) if message.get("chat_id") else 0
        if members:
            message["chat_members"] = members
        context = self._agent_context(m, trigger) if include_context else None
        if context:
            message["forward"] = context
        parent_id = str(m.get("parent") or "").strip()
        if parent_id == "0":
            parent_id = ""
        parent = self._same_chat_message(m["chat"], parent_id)
        if parent:
            message["quote"] = _line(parent)
        topic_root = _topic_root(m) if _channel_routing(m).get("topic_id") else ""
        root = (
            self._same_chat_message(m["chat"], topic_root)
            if topic_root and topic_root not in (m["id"], parent_id) else None
        )
        images = self._agent_images(m, parent if parent and parent["id"] != m["id"] else None, root)
        if images:
            message["images"] = images
        for wait in AGENT_RETRY_SECONDS + [None]:
            with self._lock:
                if self._account_gen != generation:
                    return
            try:
                # The hub keeps each message id once: handing it over again after a cut-off call answers it once.
                self.hub.call(CHANNEL + "receive", {"contribution": ID, "message": message})
                return
            except Exception as e:
                if wait is None:
                    self._log("handing %s to the hub failed: %s" % (trigger, type(e).__name__))
                    return
                time.sleep(wait)

    def _same_chat_message(self, chat, msg_id):
        """A stored message by id only when it belongs to chat, preventing cross-chat leaks."""
        msg_id = str(msg_id or "").strip()
        if not msg_id or msg_id == "0":
            return None
        row = self.store.message(msg_id)
        if row is None or str(row.get("chat") or "") != str(chat):
            return None
        return row

    def _fill_missing(self, m, ids):
        """Fetches referenced messages not yet in the local store by id, keeping only rows from m's chat.
        Best effort: the request continues without them on failure."""
        missing = [str(x).strip() for x in dict.fromkeys(ids) if x and str(x).strip() not in ("", "0")]
        missing = [x for x in dict.fromkeys(missing) if not self.store.message(x)]
        if not missing or not self._signed_in or not hasattr(self.backend, "messages_by_ids"):
            return
        try:
            for found in self.backend.messages_by_ids(m["chat"], missing) or []:
                if isinstance(found, dict) and str(found.get("chat") or "") == str(m["chat"]):
                    self.on_message(found)
        except Exception as e:
            self._log("fetching messages by id failed: %s" % type(e).__name__)

    def _agent_images(self, m, parent, root):
        """Downloads up to CHANNEL_IMAGES_MOST distinct images from m, its quoted parent, and its topic root.
        A failed download is logged by error type and skipped so the text request still reaches the hub."""
        images = []
        for msg_id, chat, key in _channel_image_refs((m, parent, root)):
            try:
                mime, data = self.backend.download(msg_id, chat, key, CHANNEL_IMAGE_MOST)
            except Exception as e:
                self._log("downloading channel image failed: %s" % type(e).__name__)
                continue
            images.append({"mime": mime, "data": base64.b64encode(data).decode()})
        return images

    # command hooks (hooks.py): the user's own /commands, signed, to the user's own address

    def _maybe_hook(self, m):
        """Hands the user's own fresh message starting with a hook command to the hook, once per message id. True when
        it was one, delivered now or before: then it is not an /agent request too, even with a self-mention in it. The
        same guards as /agent: someone else's message, an old one, fetched history and our own answers never count."""
        hooks = self.hooks
        me = self._own_fresh(m) if hooks is not None and hooks.enabled else ""
        if not me:
            return False
        if self._is_outgoing(m):
            return False
        found = None
        for source in _command_texts(m):
            found = hooks.match(source)
            if found is not None:
                break
        if found is None:
            return False
        claimed, _ = self.store.claim_send(HOOK_KEY + m["id"])
        if claimed:
            hooks.dispatch(self._hook_payload(m, hooks, *found), reply=lambda text: self._hook_reply(m, me, text))
        return True

    def _hook_reply(self, m, me, answer):
        """Posts a hook target's answer under its command, as the user: in the topic when the command was in one, else
        quoting the command in the chat. A rich-text post answer uses send_post and falls back to its plain text if
        send_post is unavailable or rejected. No AI-answer mark and no reactions; the copy that comes back triggers
        nothing (_is_outgoing). Sent at most once per command (its send key)."""
        root = (m.get("root") or "").strip()
        root = "" if root == "0" else root
        in_topic = self._in_topic(m, root)
        if isinstance(answer, dict) and "post" in answer:
            text, render = answer["text"], (lambda post=answer["post"]: {"post": post})
        else:
            text, render = answer, None
        try:
            self._channel_out(HOOK_REPLY_KEY + m["id"], m["chat"], text, root if in_topic else m["id"],
                              reply_in_thread=in_topic, account=me, render=render)
        except (RpcError, sqlite3.Error) as error:
            self._log("command hook answer not posted (%s)" % type(error).__name__)

    def _hook_payload(self, m, hooks, command, request, raw_text):
        chat = self.store.chat(m["chat"]) or {}
        payload = {
            "delivery_id": delivery_id(m["id"]), "command": command, "text": request, "raw_text": raw_text,
            "message": {"id": m["id"], "chat": m["chat"], "chat_kind": m.get("chat_kind") or chat.get("kind") or "group",
                        "chat_name": chat.get("name") or "", "root": m.get("root") or "", "parent": m.get("parent") or "",
                        "at": rfc3339(m.get("at") or time.time())},
        }
        hook_locale = getattr(self.backend, "hook_locale", None)
        if callable(hook_locale):
            region, locale = hook_locale()
            if region:
                payload["region"] = region
            if locale:
                payload["locale"] = locale
        parent = self.store.message(m["parent"]) if hooks.quote and m.get("parent") else None
        if parent:
            payload["quote"] = _hook_message(parent)
        if hooks.context:
            before = [x for x in self.store.messages(m["chat"], m.get("position") or 0, hooks.context + 1) if x["id"] != m["id"]]
            before = [x for x in before if x["type"] != "SYSTEM"][-hooks.context:]
            if before:
                payload["context"] = [_hook_message(x) for x in before]
        return payload

    def _thread(self, m):
        """The topic or reply chain a request belongs to (group or direct chat): the root it was written under, or the
        request itself when it starts a new thread/chain (channel_send replies under the same root). Returns "" when
        agent_group_topics is off so requests route to the channel's default target."""
        if not self.topics:
            return ""
        return "%s:%s" % (m["chat"], m.get("root") or m["id"])

    def _chat_members_cached(self, chat_id, limit=100, ttl=MEMBERS_CACHE_SECONDS):
        """Fetches and caches members (humans and bots) of a group chat."""
        now = time.time()
        with self._lock:
            if not self._signed_in:
                return []
            gen = self._account_gen
            cached = self._members_cache.get(chat_id)
            if cached and now - cached[0] < ttl:
                _, fetched_limit, members = cached
                if fetched_limit >= limit or len(members) < fetched_limit:
                    return list(members[:limit])
        if not hasattr(self.backend, "chat_members"):
            return []
        try:
            members = self.backend.chat_members(chat_id, limit=limit) or []
        except Exception as e:
            self._log("fetching chat members failed: %s" % type(e).__name__)
            return []
        if not members:
            return []
        with self._lock:
            if not self._signed_in or self._account_gen != gen:
                return []
            prev = self._members_cache.get(chat_id)
            if not prev or prev[1] <= limit or now - prev[0] >= ttl:
                self._members_cache[chat_id] = (time.time(), limit, list(members))
        # Only backfill missing canonical real names; never overwrite global names with per-group nicknames.
        for item in members:
            uid = str(item.get("id") or "")
            real_name = (item.get("real_name") or "").strip()
            if uid.isdigit() and real_name and not self.store.name(uid):
                self.store.set_name(uid, real_name)
        return list(members[:limit])

    def _chat_member_count(self, m):
        """channel.receive's chat_members for m: how many members its chat has, the user included, 0 when that is not
        known (then it is left out, never guessed). A direct chat is DIRECT_MEMBERS without a lookup. A group's or topic
        group's count is the memberCount of its chat info (chats.PullChatsByIdsRequest, which names chats and reads
        their mute states already), read at most once per chat every MEMBERS_CACHE_SECONDS: an answer without a count
        is kept as 0 like any other, and a failed lookup is 0 and is tried again on the next request."""
        chat_id = str(m.get("chat") or "").strip()
        if not chat_id:
            return 0
        if str(m.get("chat_kind") or "").strip().lower() in DIRECT_KINDS:
            return DIRECT_MEMBERS
        now = time.time()
        with self._lock:
            if not self._signed_in:
                return 0
            gen = self._account_gen
            cached = self._member_counts.get(chat_id)
            if cached and now - cached[0] < MEMBERS_CACHE_SECONDS:
                return cached[1]
        try:
            count = (self.backend.chat_info(chat_id) or {}).get("members")
        except Exception as e:
            self._log("reading the chat's member count failed: %s" % type(e).__name__)
            return 0
        count = count if type(count) is int and count > 0 else 0
        with self._lock:
            if self._signed_in and self._account_gen == gen:
                self._member_counts[chat_id] = (now, count)
        return count

    def _agent_context(self, m, trigger=None):
        """Where the request was written, for the assistant: the chat (its name, or the other person in a direct chat),
        its ids and kind, the group's members, and what was said there just before: inside a topic, the topic's root
        message and the replies before the request; elsewhere, the chat's latest messages."""
        trigger = trigger or self.prefix
        chat = self.store.chat(m["chat"]) or {}
        chat_kind = chat.get("kind") or m.get("chat_kind") or "group"
        where = "飞书%s「%s」" % (_kind_label(chat_kind), chat.get("name") or "未命名")
        routing = _channel_routing(m)
        topic_root = _topic_root(m) if routing.get("topic_id") else ""
        self._fill_missing(m, [topic_root, m.get("parent") or ""])
        lines = ["会话信息：%s" % where]
        if chat_kind == "dm" and chat.get("name"):
            lines.append("私聊对象：%s" % chat["name"])
        lines.append("chat_id=%s chat_kind=%s" % (m["chat"], routing.get("chat_kind") or ("direct" if chat_kind == "dm" else "group")))
        if routing.get("topic_id"):
            lines.append("topic_id=%s（话题根消息 id=%s）" % (routing["topic_id"], topic_root or routing["topic_id"]))
        head = "\n".join(lines) + "\n"
        if chat_kind == "group" and self._signed_in:
            members = self._chat_members_cached(m["chat"], limit=60)
            if members:
                bots = [x for x in members if x.get("kind") == "bot"]
                users = [x for x in members if x.get("kind") != "bot"]
                shown = bots[:20] + users[:20]
                tags = ["%s[%s](id=%s)" % (x["name"], "BOT" if x.get("kind") == "bot" else "成员", x["id"]) for x in shown]
                head += "本群成员与机器人（回复中写 @显示名 可直接触发真艾特）：" + "、".join(tags) + "\n"
        if topic_root:
            return head + self._topic_context(m, topic_root, routing["topic_id"], where, trigger)
        before = [x for x in self.store.messages(m["chat"], m.get("position") or 0, AGENT_CONTEXT_MESSAGES) if x["id"] != m["id"]]
        if not before:
            return head + "这条 %s 写在%s里。" % (trigger, where)
        return head + "这条 %s 写在%s里，之前的 %d 条消息：\n%s" % (trigger, where, len(before), "\n".join(_line(x) for x in before))

    def _topic_context(self, m, root, topic, where, trigger):
        """A topic request's context: the topic's root message and the replies written in the topic before it."""
        out = "这条 %s 写在%s的一个话题里。" % (trigger, where)
        first = self._same_chat_message(m["chat"], root)
        at = m.get("at") or time.time()
        rows = self.store.topic_messages(m["chat"], root, 0, AGENT_CONTEXT_MESSAGES * 5)
        before = [x for x in rows if x["id"] not in (m["id"], root) and x["type"] != "SYSTEM" and (x["at"] or 0) <= at]
        cards = self._read_topic_cards(m, root, topic, at)
        if cards:
            merged = {row["id"]: row for row in before}
            for card in cards:
                cached = first if card["id"] == root else merged.get(card["id"])
                row = {**(cached or {}), **card}
                row["sender_name"] = row.get("sender_name") or self.store.name(card["sender"]) or "卡片"
                if card["id"] == root:
                    first = row
                else:
                    merged[card["id"]] = row
            before = sorted(merged.values(), key=lambda row: row["at"])
        out += "\n话题根消息：%s" % (_line(first) if first else "（没有留存）")
        before = before[-AGENT_CONTEXT_MESSAGES:]
        if before:
            out += "\n话题内之前的 %d 条消息：\n%s" % (len(before), "\n".join(_line(x) for x in before))
        else:
            out += "\n话题内在它之前没有别的消息。"
        return out

    def _read_topic_cards(self, m, root, topic, before):
        read = getattr(self.backend, "topic_cards", None)
        if read is None:
            return []
        # Account transitions take this lock too. Sending in the same account uses its own lock.
        with self._history_lock:
            if not self._signed_in or m.get("sender") != self._account_id or not m.get("at"):
                return []
            try:
                return read(m["chat"], root, topic, m["id"], before, AGENT_CONTEXT_MESSAGES * 2)
            except Exception as error:
                self._log("reading topic cards failed: %s" % type(error).__name__)
                return []

    def channel_reply(self, params):
        return self.channel_send(dict(params, is_async_reply=True))

    def channel_send(self, p):
        """An answer for one /agent: in the chat it was written in, under it, as the user, marked as written by AI. A
        push (kind push, no reply_to) goes only to the user's own chat with themself. A confirmed ref returns its
        message id on retry."""
        ref = p.get("ref") or ""
        if not ref:
            raise RpcError("channel.send without a ref", "invalid_params")
        with self._lock:
            signed_in, me = self._signed_in, self._account_id
        raw = (p.get("text") or "").rstrip()
        text = raw + "\n\n" + self.suffix
        if not p.get("reply_to") and p.get("kind") == PUSH:
            if not signed_in:
                raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
            return self._channel_out("channel:" + ref, None, text, None, account=me)
        guest = self.store.guest_request(p.get("reply_to") or "") if p.get("reply_to") else None
        if guest is not None:
            kept = self.store.message(guest["id"])
            if (kept is None or kept["chat"] != guest["chat"] or kept["sender"] != guest["sender"]
                    or kept["sender"] == me):
                raise RpcError("访客请求与原消息不一致", CANNOT_SEND)
            return self._guest_channel_send(p, ref, text, guest, signed_in, me)
        request = self.store.message(p.get("reply_to") or "") if p.get("reply_to") else None
        if not signed_in or request is None or request["sender"] != me:
            # Only an answer to one of the user's own /agent goes out: nothing in a chat they did not ask in.
            raise RpcError("没有可以回复的 %s 消息" % self.prefix, CANNOT_SEND)
        command, route = self._reply_route(request, me)
        target_root, reply_in_thread = self._reply_target(request)
        suffix = route.options.get("suffix", self.suffix).strip() if route else self.suffix
        text = raw + ("\n\n" + suffix if suffix else "")

        def render():
            route.invalidate(self.store, request, raw)
            if not route.hook:
                return {}
            return self._render_reply(route.hook, request, me, {
                "ref": ref, "route_prefix": route.command, "command_text": command, "reply_text": raw,
                "chat_id": request["chat"], "reply_to": request["id"], "root": target_root,
                "is_async_reply": bool(p.get("is_async_reply")),
            })

        out = self._channel_out(
            "channel:" + ref, request["chat"], text, target_root,
            lambda: self._context_mentions(request, text), reply_in_thread=reply_in_thread, account=me,
            render=render if route else None,
        )
        with self._session_lock:
            if self._signed_in and self._account_id == me:
                self._react_done(request["id"])
        return out

    def _reply_route(self, request, me):
        if self.routes:
            resolved = self._resolve_agent_request(request, me)
            if resolved:
                command, _, rule = resolved
                return command, rule if isinstance(rule, Route) else None
        else:
            command = self._agent_request(request, me)
            if command is not None:
                return command, None
        raise RpcError("没有可以回复的 %s 消息" % self.prefix, CANNOT_SEND)

    def _reply_target(self, request):
        existing_root = (request.get("root") or "").strip()
        if existing_root == "0":
            existing_root = ""
        in_topic = self._in_topic(request, existing_root)
        reply_in_thread = in_topic or self.reply_in_thread
        if in_topic:
            target_root = existing_root or request["id"]
        elif reply_in_thread and self.quoted_reply_target == REPLY_TARGET_QUOTED:
            target_root = existing_root or request["id"]
        else:
            target_root = request["id"]
        return target_root, reply_in_thread

    def _render_reply(self, hook, request, account, payload):
        chat = self.store.chat(request["chat"]) or {}
        kind = chat.get("kind")
        if kind in DIRECT_KINDS:
            kind = "dm"
        elif kind != "group":
            return {}
        generation = self._account_gen
        try:
            own = kind == "dm" and self._own_chat(account) == request["chat"]
        except RpcError:
            return {}
        if not self._signed_in or self._account_gen != generation or self._account_id != account:
            raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
        payload.update(chat_kind=kind, chat_name=chat.get("name", ""), is_own_chat=own)
        pending = (request["chat"], payload["reply_text"])
        self._sending.add(pending)
        try:
            return hook.deliver(payload)
        finally:
            self._sending.discard(pending)

    def _guest_channel_send(self, p, ref, text, guest, signed_in, me):
        """A hub-authorized answer to a reported visitor request: text only, in that exact DM, under the request's
        topic root when it had one and otherwise quoted under the request in the main stream. No mentions or topic
        content are derived from owner context."""
        if (not signed_in or p.get("kind") != "answer" or p.get("chat_id") not in (None, "", guest["chat"])
                or p.get("chat") not in (None, "", guest["chat"]) or p.get("images")
                or p.get("files") or p.get("mentions")):
            raise RpcError("访客回复只能是回到原私聊请求的文本答案", CANNOT_SEND)
        request = self.store.message(guest["id"])
        root = str(request.get("root") or "") if request else ""
        in_topic = (request is not None and (request.get("position") or 0) < 0 and bool(request.get("in_topic"))
                    and root not in ("", "0", str(request.get("id") or "")))
        out = self._channel_out("channel:" + ref, guest["chat"], text,
                                root if in_topic else guest["id"], reply_in_thread=in_topic, account=me)
        self.store.mark_guest_answered(guest["id"])
        return out

    def _in_topic(self, request, root):
        """Whether a request was written inside an existing topic: its answer then goes under that topic's root, never
        under the request itself (Feishu refuses a topic opened under a message already inside one). Besides the stored
        flag, a reply with a negative position is a topic reply (a direct chat's too, and rows stored before the flag
        covered those), and so is any reply in a topic group, whose replies carry positive positions like main-stream
        quotes and are told apart only by the chat's mode."""
        if request.get("in_topic"):
            return True
        if not root or root == request["id"]:
            return False
        if (request.get("position") or 0) < 0:
            return True
        is_thread_chat = getattr(self.backend, "is_thread_chat", None)
        if is_thread_chat is None:
            return False
        try:
            return bool(is_thread_chat(request["chat"]))
        except Exception as e:
            self._log("reading a chat's topic mode failed: %s" % type(e).__name__)
            return False

    def _react(self, msg_id, key, remove=False):
        """Puts (or takes off) one of the user's own reactions on a message. Best effort: a backend without reactions,
        or a reaction the gateway turns down, never stops a request or its answer."""
        method = getattr(self.backend, "unreact" if remove else "react", None)
        if method is None:
            return
        try:
            method(msg_id, key)
        except Exception as e:
            self._log("reaction %s on a request failed: %s" % (key, type(e).__name__))

    def _react_done(self, msg_id):
        with self._lock:
            if msg_id in self._reacted_done:
                return
            self._reacted_done.add(msg_id)
            if len(self._reacted_done) > 1000:
                self._reacted_done.clear()
                self._reacted_done.add(msg_id)
        self._react(msg_id, REACT_ON_IT, remove=True)
        self._react(msg_id, REACT_DONE)

    def _channel_out(self, key, chat, text, root, mentions=None, reply_in_thread=True, *, account, parent=None,
                     render=None):
        """Keep the claim while sending and cache the confirmed message id by ref."""
        owner = secrets.token_hex(16)
        claimed, result = self.store.claim_send(key, account=account, owner=owner)
        if not claimed:
            if result is None:
                raise RpcError("无法核对原发送账号，请重新发起请求。", CANNOT_SEND)
            if result == SUPPRESSED_SEND_RESULT:
                return {"suppressed": True}
            if result:
                return {"message_id": result}
            raise RpcError(_UNKNOWN_SEND)
        with self._session_lock:
            try:
                generation = self._account_gen
                if not self._signed_in or self._account_id != account:
                    raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
                if chat is None:
                    chat = self._own_chat(account)
                result = render() if render else {}
                if result.get("suppress") is True:
                    self.store.finish_send(key, SUPPRESSED_SEND_RESULT, owner=owner)
                    return {"suppressed": True}
                ident = result.get("message_id")
                if result.get("fallback_text"):
                    text, mentions = result["fallback_text"], None
                if not ident and (not self._signed_in or self._account_gen != generation):
                    raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
            except Exception as error:
                self.store.release_send(key, owner=owner)
                if isinstance(error, RpcError):
                    raise
                raise RpcError("消息准备失败，没有发出。", CANNOT_SEND) from error
            if ident:
                self.store.finish_send(key, ident, owner=owner)
                if result.get("receipt_text"):
                    self._receipt(key, chat, result["receipt_text"], root, reply_in_thread, account)
                return {"message_id": ident}
            pending = {(chat, text.rstrip())} if self._tracks_sends() else set()
            if self._tracks_sends() and isinstance(result.get("post"), dict):
                pending.update((chat, p) for p in _post_echo_texts(result["post"]))
            self._sending.update(pending)
            try:
                if "post" in result or "image_path" in result:
                    ident = self._send_rendered(result, chat, root, reply_in_thread)
                    if ident:
                        self.store.finish_send(key, ident, owner=owner)
                        return {"message_id": ident}
                    post = result.get("post", {})
                    if post.get("fallback_to_inner") is True:
                        try:
                            text = _post_blocks(post)[2]
                        except (TypeError, ValueError):
                            pass
                        else:
                            mentions = None
                            pending.add((chat, text.rstrip()))
                            self._sending.update(pending)
                return self._send_channel_claim(key, owner, chat, text, root, mentions, reply_in_thread, parent,
                                                generation, plain=result.get("plain") is True)
            finally:
                self._sending.difference_update(pending)

    def _send_rendered(self, result, chat, root, reply_in_thread):
        """Fall back only while the original claim is known to be unsent."""
        hook_roots = tuple(
            os.path.join(d, sub) for d in self.private_dirs if d for sub in ("cards", "banners")
        )
        banner_item = None
        try:
            if "post" in result:
                send, body = self.backend.send_post, dict(result["post"])
                banner_path = body.pop("banner_path", None)
                if isinstance(banner_path, str) and os.path.isabs(banner_path) and os.path.realpath(banner_path) == banner_path:
                    try:
                        banner_item = outbound.load(
                            "image", banner_path, self.private_dirs, hook_image=True, hook_image_roots=hook_roots
                        )
                    except (OSError, ValueError):
                        banner_item = None
            else:
                send = self.backend.send_image
                body = outbound.load("image", result["image_path"], self.private_dirs, hook_image=True,
                                     hook_image_roots=hook_roots)
        except (AttributeError, OSError, ValueError):
            return None
        try:
            if banner_item is not None:
                ident = send(chat, body, root, reply_in_thread=reply_in_thread, banner=banner_item)
            else:
                ident = send(chat, body, root, reply_in_thread=reply_in_thread)
        except (SendPreparationError, SendRejectedError, UploadError):
            return None
        except Exception as error:
            raise RpcError(_UNKNOWN_SEND) from error
        if not ident or not str(ident).strip():
            raise RpcError(_UNKNOWN_SEND)
        return str(ident)

    def _receipt(self, key, chat, text, root, reply_in_thread, account):
        try:
            self._channel_out("receipt:" + key, chat, text, root, reply_in_thread=reply_in_thread, account=account)
        except Exception as error:
            self._log("receipt failed: %s" % type(error).__name__)

    def _send_channel_claim(self, key, owner, chat, text, root, mentions, reply_in_thread, parent, generation, plain=False):
        try:
            mentions = mentions() if mentions and not plain else []
            if not self._signed_in or self._account_gen != generation:
                raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
        except Exception as error:
            self.store.release_send(key, owner=owner)
            if isinstance(error, RpcError):
                raise
            raise RpcError("消息准备失败，没有发出。", CANNOT_SEND) from error
        try:
            if parent is not None:
                msg_id = self.backend.send(chat, text, root, plain_reply_to=parent)
            elif plain:
                msg_id = self.backend.send(chat, text, root, reply_in_thread=reply_in_thread, plain=True)
            elif reply_in_thread:
                msg_id = self.backend.send(chat, text, root, mentions=mentions)
            else:
                msg_id = self.backend.send(chat, text, root, mentions=mentions, reply_in_thread=False)
        except SendPreparationError as error:
            self.store.release_send(key, owner=owner)
            raise RpcError("消息准备失败，没有发出。", CANNOT_SEND) from error
        except SendRejectedError as e:
            self.store.release_send(key, owner=owner)
            self._log("channel send rejected: %s" % e)
            raise RpcError("飞书拒收了这条消息（%s），消息没有发出。" % e, CANNOT_SEND) from e
        except RpcError as error:
            if error.code == CANNOT_SEND:
                self.store.release_send(key, owner=owner)
                raise
            raise RpcError(_UNKNOWN_SEND) from error
        except Exception as e:
            self._log("channel send failed: %s" % type(e).__name__)
            raise RpcError(_UNKNOWN_SEND) from e
        if not msg_id or not str(msg_id).strip():
            self._log("channel send failed: no message id (%s)" % (
                ("in a thread" if reply_in_thread else "quoting a message") if root else "top level"))
            raise RpcError(_UNKNOWN_SEND)
        self.store.finish_send(key, str(msg_id), owner=owner)
        return {"message_id": str(msg_id)}

    def _own_chat(self, me):
        """The user's chat with themself. A push may carry anything the assistant knows (a main-chat turn, a reminder,
        a scheduled task), so it never goes to a chat anybody else reads: no other chat is ever used instead."""
        chat = self._own_chats.get(me)
        if chat:
            return chat
        try:
            chat = self.backend.own_chat()
        except Exception as e:
            self._log("finding the chat with yourself failed: %s" % type(e).__name__)
            chat = None
        if not chat:
            raise RpcError("找不到你和自己的私聊", CANNOT_SEND)
        self._own_chats[me] = str(chat)
        return str(chat)

    def channel_typing(self, _):
        return {}

    def _context_mentions(self, request, text):
        """Known participants' real ids (chat members/bots plus recent senders and mentions), for names the assistant
        wrote. Unrecognized or ambiguous @words stay plain text without dropping valid mentions."""
        if "@" not in text:
            return []
        recent = self.store.messages(request["chat"], 0, MENTION_CONTEXT_MESSAGES)
        candidates = {}  # name -> set of numeric user ids

        def add_candidate(uid, raw_name):
            uid = str(uid or "")
            name = (raw_name or "").lstrip("@").strip()
            if uid.isdigit() and int(uid) > 0 and name and "@" not in name and "\n" not in name:
                candidates.setdefault(name, set()).add(uid)

        chat_row = self.store.chat(request["chat"]) or {}
        if (chat_row.get("kind") or "group") == "group":
            for item in self._chat_members_cached(request["chat"], limit=200):
                add_candidate(item.get("id"), item.get("name"))
                if item.get("real_name") and item.get("real_name") != item.get("name"):
                    add_candidate(item.get("id"), item.get("real_name"))

        for m in recent:
            sender = str(m.get("sender") or "")
            sname = (m.get("sender_name") or "").strip()
            if sender.isdigit() and int(sender) > 0:
                if sname and sname not in ("我", UNKNOWN_SENDER) and "@" + sname in text and not self.store.name(sender):
                    try:
                        found = self.backend.user_name(sender, request["chat"])
                    except Exception:
                        found = None
                    if found:
                        self.store.set_name(sender, found)
                known = (self.store.name(sender) or (sname if sname not in ("我", UNKNOWN_SENDER) else "")).strip()
                add_candidate(sender, known)
            for item in m.get("mentions") or []:
                if not isinstance(item, dict):
                    continue
                uid = str(item.get("id") or "")
                label = (item.get("label") or "").lstrip("@").strip()
                add_candidate(uid, label)
                if uid.isdigit() and label and not self.store.name(uid):
                    self.store.set_name(uid, label)

        by_uid = {}
        matched_claimed = []
        ambiguous_claimed = []
        for name, uids in sorted(candidates.items(), key=lambda kv: len(kv[0]), reverse=True):
            raw_spans = _mention_spans(text, name)
            if not raw_spans:
                continue
            unclaimed = [
                sp for sp in raw_spans
                if not any(sp[0] < c_end and sp[1] > c_start for c_start, c_end in matched_claimed)
                and not any(sp[0] < c_end and sp[1] > c_start for c_start, c_end in ambiguous_claimed)
            ]
            if not unclaimed:
                continue
            if len(uids) != 1:
                ambiguous_claimed.extend(unclaimed)
                continue
            # If any boundary-valid occurrence of @name sits inside an ambiguous longer @name (e.g. @Bot inside
            # ambiguous @Bot Pro), skip this shorter name so mention_parts will not mis-mention at that position.
            if any(
                sp[0] < c_end and sp[1] > c_start
                for sp in raw_spans
                for c_start, c_end in ambiguous_claimed
            ):
                continue
            uid = next(iter(uids))
            if uid not in by_uid:
                by_uid[uid] = name
                matched_claimed.extend(unclaimed)
        targets = [{"id": uid, "name": name} for uid, name in by_uid.items()]
        if not targets:
            return []
        try:
            parse_markdown_rich_text(text, targets)
        except ValueError:
            return []
        return targets

    def _sender_name(self, m, mine):
        if mine:
            return "我"
        sender = m.get("sender") or ""
        known = self.store.name(sender)
        if known:
            return known
        try:
            found = self.backend.user_name(sender, m["chat"])
        except Exception:
            found = None
        if found:
            self.store.set_name(sender, found)
            return found
        return UNKNOWN_SENDER

    def _name_chat(self, m, sender_name, mine):
        chat = self.store.chat(m["chat"])
        if chat is None or chat["name"]:
            return
        if chat["kind"] == "dm" and not mine and sender_name and sender_name != UNKNOWN_SENDER:
            self.store.name_chat(m["chat"], sender_name)
            return
        try:
            info = self.backend.chat_info(m["chat"]) or {}
        except Exception:
            info = {}
        name = info.get("name") or ""
        if chat["kind"] == "group":
            self._record_mute(m["chat"], info)
        # A direct chat seen only through the user's own messages (the chat with oneself among them) keeps no name: a
        # placeholder would stay for good, and a confirmation must not name a recipient it does not know.
        if name or chat["kind"] != "dm":
            self.store.name_chat(m["chat"], name or "飞书群")

    def _record_mute(self, chat_id, info, now=None):
        """Persists a verified mute state already returned with chat_info without masking unknown states."""
        mute = (info or {}).get("mute")
        if mute in ("muted", "normal"):
            self.store.mute_chat(chat_id, mute, time.time() if now is None else now)

    def _refresh_mutes(self, chats, now=None):
        """Refreshes stale or unknown group mute states in one bounded batch (or per-chat fallback)."""
        if not self._signed_in or not chats:
            return
        now = time.time() if now is None else now
        with self._mute_lock:
            if not self._signed_in:
                return
            due, seen = [], set()
            for chat in chats:
                if not chat:
                    continue
                cid = chat["id"] if isinstance(chat, dict) else chat
                if not cid or cid in seen:
                    continue
                seen.add(cid)
                row = self.store.chat(cid)
                if row is None or row.get("kind") != "group":
                    continue
                if now - (row.get("checked_at") or 0) >= MUTE_REFRESH_SECONDS:
                    due.append(row)
            if not due:
                return
            # Unknown states first, then longest-unchecked, breaking ties by newest activity.
            due.sort(key=lambda r: (r.get("mute") != "unknown", r.get("checked_at") or 0, -(r.get("last_at") or 0)))
            target_ids = [r["id"] for r in due[:MUTE_REFRESH_MOST]]
            batch_lookup = getattr(self.backend, "chat_infos", None)
            if batch_lookup:
                try:
                    infos = batch_lookup(target_ids) or {}
                except Exception as e:
                    self._log("checking the chat mute state failed: %s" % type(e).__name__)
                    for cid in target_ids:
                        self.store.mute_chat(cid, "unknown", now)
                    return
                for cid in target_ids:
                    mute = (infos.get(cid) or {}).get("mute") or "unknown"
                    if mute not in ("muted", "normal", "unknown"):
                        mute = "unknown"
                    self.store.mute_chat(cid, mute, now)
                    self._fetch_unpushed(cid, infos.get(cid))
                return
            for cid in target_ids:
                # A failed check is unknown for this cycle and backs off until the next refresh window.
                mute = "unknown"
                info = None
                try:
                    info = self.backend.chat_info(cid) or {}
                    mute = info.get("mute") or "unknown"
                    if mute not in ("muted", "normal", "unknown"):
                        mute = "unknown"
                except Exception as e:
                    self._log("checking the chat mute state failed: %s" % type(e).__name__)
                self.store.mute_chat(cid, mute, now)
                self._fetch_unpushed(cid, info)

    def _next_prune_wait(self):
        now = time.time()
        with self._prune_lock:
            if self._last_archive_at == 0 and self._started_at > 0:
                grace_left = (self._started_at + ARCHIVE_IDLE_SECONDS) - now
                if grace_left > 0:
                    return min(grace_left, PRUNE_SECONDS)
            if self._last_prune <= 0:
                if self._last_archive_at > 0:
                    idle_left = (self._last_archive_at + ARCHIVE_IDLE_SECONDS) - now
                    if idle_left > 0:
                        return min(idle_left, PRUNE_SECONDS)
                return 0.0
            return max(0.0, (self._last_prune + PRUNE_SECONDS) - now)

    def _announce(self):
        """Tells the hub something moved, at most every CHANGED_SECONDS, and prunes expired local messages."""
        thread = threading.current_thread()
        with self._worker_lock:
            if self._closed:
                return
            self._workers.add(thread)
        with self._prune_lock:
            if not self._started_at:
                self._started_at = time.time()
        try:
            while not self._closed:
                notified = self._dirty.wait(self._next_prune_wait())
                if self._closed:
                    return
                if notified:
                    self._dirty.clear()
                    for scope in ("inbox", "chats"):
                        try:
                            self.hub.emit("connector.changed", {"contribution": ID, "scope": scope})
                        except Exception:
                            return
                    if self.messaging:
                        self.hub.emit("messaging.changed", {"source": ID})
                    if self._close_event.wait(CHANGED_SECONDS):
                        return
                self._prune()
        finally:
            with self._worker_lock:
                self._workers.discard(thread)

    def _log(self, line):
        self.hub.log(line)

    # status

    def status(self, _):
        with self._lock:
            if self._boot_error:
                return {"state": "error", "error": "运行环境没装好：" + self._boot_error[:200],
                        "guide": ["hub 所在的机器要有 Python 3.9 以上，能运行 python3 -m pip，并能访问 PyPI（pypi.org、files.pythonhosted.org）"
                                  "和 GitHub（codeload.github.com）：第一次启动要从这几处下载 LarkAgentX 和它的依赖。"]}
            if not self._ready.is_set():
                return {"state": "starting", "error": "正在准备运行环境，第一次要一两分钟。"}
            if self._unreachable:
                return {"state": "error", "error": "连不上飞书，正在重试。"}
            if not self._signed_in:
                error = "飞书登录失效了" if self._expired else SIGNED_OUT_ERROR
                return {"state": "not_signed_in", "error": error, "guide": SIGN_IN_GUIDE}
            out = {"state": "ok", "account": self._account, "via": "LarkAgentX 长连接"}
            if not self._link_up:
                out["guide"] = ["长连接断了，正在重连。"]
            if self.hooks is not None and self.hooks.problems:
                out.setdefault("guide", []).extend(self.hooks.problems)
            if self._last_sync:
                out["last_sync"] = rfc3339(self._last_sync)
            if self._last_event:
                out["last_event"] = rfc3339(self._last_event)
            return out

    # tools

    def tools_list(self, _):
        return {"tools": TOOLS}

    def tools_call(self, p):
        name, args = p.get("name"), p.get("args") or {}
        if name == "larkx_status":
            s = self.status({})
            return {"text": "%s: %s" % (s.get("account") or "飞书", "在收消息" if s["state"] == "ok" else s.get("error", s["state"]))}
        if name == "larkx_chats":
            rows = self.store.chats(_limit(args, 20), args.get("query") or "",
                                    unread_only=(args.get("unread_only") is True))
            lines = []
            for r in rows:
                tags = [_kind_label(r["kind"])]
                if r.get("unread"):
                    tags.append("未读 %d" % r["unread"])
                if r.get("mute") == "muted":
                    tags.append("静音")
                lines.append("%s  %s〔%s〕 %s" % (r["id"], _title(r), " / ".join(tags), local_time(r["last_at"])))
            return {"text": "\n".join(lines) or "还没有已知会话。"}
        if name == "larkx_messages":
            chat = _required(args, "chat")
            limit = _limit(args, 20)
            rows = self.store.messages(chat, 0, limit)
            if not rows and self._signed_in:
                row = self.store.chat(chat) or {}
                last_pos = int(row.get("last_position") or 0)
                if last_pos <= 0:
                    try:
                        last_pos = int((self.backend.chat_info(chat) or {}).get("last_position") or 0)
                    except Exception:
                        last_pos = 0
                if last_pos > 0:
                    lo = max(1, last_pos - limit + 1)
                    with self._history_lock:
                        try:
                            for m in self.backend.history(chat, list(range(lo, last_pos + 1))):
                                if m.get("chat") == chat and m.get("id"):
                                    self._store_history_message(m)
                        except Exception as e:
                            self._log("fetching latest messages failed: %s" % type(e).__name__)
                    rows = self.store.messages(chat, 0, limit)
            return {"text": "\n".join(_message_line(m) for m in rows) or "这个会话还没有消息。"}
        if name == "larkx_history":
            with self._history_lock:
                self._need_signed_in()
                return {"text": json.dumps(self._history(_required(args, "chat"), args.get("before"), _limit(args, 50)), ensure_ascii=False)}
        if name == "larkx_context":
            return {"text": self._tool_context(args)}
        if name == "larkx_search_messages":
            return {"text": self._tool_search_messages(args)}
        if name == "larkx_search_docs":
            return {"text": self._tool_search_docs(args)}
        if name == "larkx_read_doc":
            return {"text": self._tool_read_doc(args)}
        if name == "larkx_thread":
            return {"text": self._tool_thread(args)}
        if name == "larkx_read_state":
            return {"text": self._tool_read_state(args)}
        if name == "larkx_message_emotions":
            self._need_signed_in()
            return {"text": json.dumps(self._message_emotions(_required(args, "chat"), args.get("message_ids"), args.get("include_mine") is True))}
        if name == "larkx_members":
            self._need_signed_in()
            chat = _required(args, "chat")
            try:
                limit = max(1, min(int(args.get("limit") or 100), 200))
            except (TypeError, ValueError):
                limit = 100
            members = self._chat_members_cached(chat, limit=limit, ttl=60)
            lines = ["%s  %s〔%s〕" % (m["id"], m["name"], "BOT" if m.get("kind") == "bot" else "成员") for m in members]
            return {"text": "\n".join(lines) or "没有拉到群成员。"}
        if name == "larkx_search":
            self._need_signed_in()
            found = self.backend.search(_required(args, "query"))
            return {"text": "\n".join("%s  %s〔%s〕" % (r["id"], r["title"], r["type"]) for r in found) or "没有找到。"}
        raise RpcError("没有这个工具：%s" % name)

    def _history(self, chat, before, limit):
        if not self.store.chat(chat):
            raise RpcError("Unknown chat.", "invalid_params")
        newest = self.store.newest_position(chat)
        if newest <= 0:
            newest = int((self.backend.chat_info(chat) or {}).get("last_position") or 0)
        end = newest + 1 if before is None else before
        if type(end) is not int or not 1 <= end <= newest + 1:
            raise RpcError("Invalid history cursor.", "invalid_params")
        first = max(1, end - limit)
        page = {}
        if first < end:
            # Reuse only positions verified in this session for a short time. Keep gaps
            # eligible for a later pull and never extend freshness just by reading.
            now = time.monotonic()
            recent = self._recent_history.get((self._account_gen, chat), {})
            verified = {}
            if recent:
                for row in self.store.messages(chat, end, limit):
                    pos = row["position"]
                    mid, until = recent.get(pos, ("", 0))
                    if pos >= first and row["id"] == mid and until > now:
                        page[pos] = _archive_message(row)
                        verified[pos] = (mid, until)
            missing = [pos for pos in range(first, end) if pos not in page]
            for m in self.backend.history(chat, missing) if missing else ():
                pos = m.get("position") or 0
                if m.get("chat") != chat or not m.get("id") or pos not in missing:
                    continue
                # Keep media, replies and reactions addressable without replaying old events.
                existing = self.store.message(m["id"])
                if (existing and m.get("type") == "GENERAL_CALENDAR" and existing["text"] == calendar_card.PLACEHOLDER
                        and m.get("text") and m["text"] != calendar_card.PLACEHOLDER):
                    self.store.repair_calendar(m, calendar_card.PLACEHOLDER)
                if (existing and existing["type"] == m.get("type") == "CARD" and '{"' in existing["text"]
                        and m.get("text", "").startswith("[卡片] ") and '{"' not in m["text"]):
                    self.store.repair_card(m, existing["text"])
                if not existing:
                    mine = bool(self._account_id) and m.get("sender") == self._account_id
                    # Never fan out to one network lookup per sender on a history page.
                    name = "我" if mine else self.store.name(m.get("sender") or "") or UNKNOWN_SENDER
                    self.store.add_message(m, "" if m.get("type") == "SYSTEM" else name, mine, history_only=True)
                row = self._same_chat_message(chat, m["id"])
                if row and row["position"] == pos:
                    page[pos] = _archive_message(row)
                    verified[pos] = (row["id"], now + 30)
            if len(self._recent_history) >= 64:
                self._recent_history.pop(next(iter(self._recent_history)))
            self._recent_history[(self._account_gen, chat)] = verified
        return {"chat": chat, "messages": [page[k] for k in sorted(page)], "before": first if first > 1 else 0}

    def _message_emotions(self, chat, ids, include_mine=False):
        if (not isinstance(ids, list) or not 1 <= len(ids) <= THREAD_MOST
                or not all(isinstance(i, str) and i and i.strip() == i for i in ids)):
            raise RpcError("Expected 1–50 message ids.", "invalid_params")
        rows = {}
        for mid in dict.fromkeys(ids):
            row = self._same_chat_message(chat, mid)
            if row:
                rows[mid] = row["text"]
        if not rows:
            return {}
        # Old local rows only retained [表情]. Re-read just those ids, and
        # use the keys only if the rest of the message still matches.
        old = [mid for mid, text in rows.items() if "[表情]" in text]
        marker = re.compile(r"\[表情:([a-zA-Z0-9_+-]{1,64})\]")
        if old and hasattr(self.backend, "messages_by_ids"):
            try:
                for m in self.backend.messages_by_ids(chat, old):
                    mid, text = m["id"], m["text"]
                    if mid in old and m["chat"] == chat and marker.sub("[表情]", text) == rows[mid]:
                        rows[mid] = text
            except Exception as e:
                self._log("reading inline emotions failed: %s" % type(e).__name__)
        out = {}
        for mid, text in rows.items():
            keys = marker.findall(text)
            if keys and "[表情]" not in text:
                out[mid] = {"inline": keys}
        if hasattr(self.backend, "reaction_counts"):
            try:
                mine = {}
                counts_by_id = self.backend.reaction_counts(list(rows), mine) if include_mine else self.backend.reaction_counts(list(rows))
                for mid, counts in counts_by_id.items():
                    if mid in rows and counts:
                        out.setdefault(mid, {})["reactions"] = counts
                        if mine.get(mid):
                            out[mid]["mine"] = [k for k in mine[mid] if k in counts]
            except Exception as e:
                self._log("reading reaction counts failed: %s" % type(e).__name__)
        return out

    def _need_signed_in(self):
        if not self._signed_in:
            raise RpcError(SIGNED_OUT_ERROR)

    def _bounded_int(self, value, default, lo, hi):
        if value is None:
            return default
        if isinstance(value, bool):
            return default
        try:
            return max(lo, min(int(value), hi))
        except (TypeError, ValueError):
            return default

    def _store_history_message(self, m):
        """Persist one history/context message with history_only=True so it never replays into inbox or live archive."""
        existing = self.store.message(m["id"])
        if (existing and m.get("type") == "GENERAL_CALENDAR" and existing["text"] == calendar_card.PLACEHOLDER
                and m.get("text") and m["text"] != calendar_card.PLACEHOLDER):
            self.store.repair_calendar(m, calendar_card.PLACEHOLDER)
        if (existing and existing["type"] == m.get("type") == "CARD" and '{"' in existing["text"]
                and m.get("text", "").startswith("[卡片] ") and '{"' not in m["text"]):
            self.store.repair_card(m, existing["text"])
        if not existing:
            mine = bool(self._account_id) and m.get("sender") == self._account_id
            name = "我" if mine else self.store.name(m.get("sender") or "") or UNKNOWN_SENDER
            self.store.add_message(m, "" if m.get("type") == "SYSTEM" else name, mine, history_only=True)
        return self._same_chat_message(m["chat"], m["id"])

    def _tool_context(self, args):
        chat = _required(args, "chat")
        msg_id = str(args.get("message_id") or "").strip()
        pos_arg = args.get("position")
        before = self._bounded_int(args.get("before"), 10, 0, 25)
        after = self._bounded_int(args.get("after"), 10, 0, 25)
        if not msg_id and pos_arg is None:
            raise RpcError("请提供 message_id 或 position。", "invalid_params")

        target_row = None
        if msg_id:
            target_row = self._same_chat_message(chat, msg_id)
            if not target_row and self._signed_in and hasattr(self.backend, "messages_by_ids"):
                try:
                    fetched = self.backend.messages_by_ids(chat, [msg_id])
                    for m in fetched:
                        if m.get("chat") == chat and m.get("id") == msg_id:
                            target_row = self._store_history_message(m)
                            break
                except Exception as e:
                    self._log("fetching context anchor failed: %s" % type(e).__name__)

        pos = 0
        if target_row:
            pos = int(target_row.get("position") or 0)
            root = _topic_root(target_row)
            if pos <= 0 and root:
                rows = self.store.topic_messages(chat, root, 0, before + after + 1)
                return self._format_context_lines(rows, msg_id)
        if pos <= 0 and pos_arg is not None:
            if isinstance(pos_arg, bool):
                raise RpcError("position 要是正整数。", "invalid_params")
            try:
                pos = int(pos_arg)
            except (TypeError, ValueError) as e:
                raise RpcError("position 要是正整数。", "invalid_params") from e
        if pos <= 0:
            raise RpcError("找不到该消息的位置，请确认 chat 和 message_id / position。")

        lo = max(1, pos - before)
        hi = pos + after
        rows = self.store.messages_range(chat, lo, hi)
        have = {r["position"] for r in rows if r.get("position")}
        missing = [p for p in range(lo, hi + 1) if p not in have]
        if missing and self._signed_in:
            with self._history_lock:
                try:
                    for m in self.backend.history(chat, missing):
                        if m.get("chat") == chat and m.get("id"):
                            self._store_history_message(m)
                except Exception as e:
                    self._log("fetching context window failed: %s" % type(e).__name__)
            rows = self.store.messages_range(chat, lo, hi)
        return self._format_context_lines(rows, msg_id, anchor_pos=pos)

    @staticmethod
    def _format_context_lines(rows, target_id="", anchor_pos=0):
        if not rows:
            return "这个位置附近没有可读消息。"
        lines = []
        for m in rows:
            mark = ">>> " if (target_id and m["id"] == target_id) or (not target_id and anchor_pos and m["position"] == anchor_pos) else "    "
            lines.append("%s%s" % (mark, _message_line(m)))
        return "\n".join(lines)

    def _tool_search_messages(self, args):
        query = str(args.get("query") or "").strip()
        chat = str(args.get("chat") or "").strip()
        sender = str(args.get("sender") or "").strip()
        at_me = args.get("at_me") is True
        all_history = args.get("all_history") is True
        limit = _limit(args, 20)
        cursor = str(args.get("cursor") or "").strip()
        if not query and not chat and not sender and not at_me:
            raise RpcError("请至少提供 query、chat、sender 或 at_me 之一。", "invalid_params")

        search_fn = getattr(self.backend, "search_messages", None)
        if self._signed_in and search_fn and not cursor.startswith("local:"):
            try:
                at_user = self._account_id if at_me else ""
                res = search_fn(query, chat=chat, sender=sender, at_user=at_user,
                                cursor=cursor, limit=limit, all_history=all_history) or {}
                hits = []
                for h in res.get("hits") or []:
                    item = {
                        "id": h.get("id") or "",
                        "chat": h.get("chat") or "",
                        "position": h.get("position") or 0,
                        "sender": h.get("sender") or "",
                        "text": h.get("text") or "",
                    }
                    if h.get("chat_name"):
                        item["chat_name"] = h["chat_name"]
                    if h.get("sender_name"):
                        item["sender_name"] = h["sender_name"]
                    if h.get("at"):
                        item["at"] = rfc3339(h["at"])
                    hits.append(item)
                out = {"source": "feishu", "hits": hits, "more": bool(res.get("more"))}
                if res.get("next"):
                    out["next"] = res["next"]
                return json.dumps(out, ensure_ascii=False)
            except RateLimitedError as e:
                raise RpcError("飞书搜索接口限流中，请稍后重试。", "rate_limited") from e
            except Exception as e:
                self._log("remote message search failed, falling back to local cache: %s" % type(e).__name__)

        offset = 0
        if cursor.startswith("local:"):
            try:
                offset = max(0, int(cursor[6:]))
            except ValueError:
                offset = 0
        rows = self.store.search_messages(query, chat=chat, sender=sender, at_me=at_me,
                                          limit=limit + 1, offset=offset)
        more = len(rows) > limit
        rows = rows[:limit]
        hits = []
        for m in rows:
            chat_row = self.store.chat(m["chat"]) or {}
            hits.append({
                "id": m["id"], "chat": m["chat"], "chat_name": _title(chat_row),
                "position": m["position"], "sender": m["sender"], "sender_name": m["sender_name"],
                "text": m["text"], "at": rfc3339(m["at"]),
            })
        out = {"source": "local", "hits": hits, "more": more}
        if more:
            out["next"] = "local:%d" % (offset + limit)
        return json.dumps(out, ensure_ascii=False)

    def _tool_search_docs(self, args):
        self._need_signed_in()
        fn = getattr(self.backend, "search_docs", None)
        if not fn:
            raise RpcError("当前飞书连接不支持搜索云文档。")
        query = str(args.get("query") or "").strip()
        owner = str(args.get("owner") or "").strip()
        chat = str(args.get("chat") or "").strip()
        only_title = args.get("only_title") is True
        only_comment = args.get("only_comment") is True
        limit = _limit(args, 20)
        cursor = str(args.get("cursor") or "").strip()
        try:
            res = fn(query, owner=owner, chat=chat, only_title=only_title,
                     only_comment=only_comment, cursor=cursor, limit=limit) or {}
        except RateLimitedError as e:
            raise RpcError("飞书文档搜索接口限流中，请稍后重试。", "rate_limited") from e
        hits = []
        for h in res.get("hits") or []:
            entry = {
                "token": h.get("token") or "",
                "kind": h.get("kind") or "doc",
                "doc_type": h.get("doc_type") or "doc",
                "title": h.get("title") or "",
                "url": h.get("url") or "",
            }
            if h.get("owner_name"):
                entry["owner"] = h["owner_name"]
            if h.get("edit_user_name"):
                entry["last_editor"] = h["edit_user_name"]
            if h.get("space_name"):
                entry["space"] = h["space_name"]
            if h.get("update_at"):
                entry["updated_at"] = rfc3339(h["update_at"])
            if h.get("snippet"):
                entry["snippet"] = h["snippet"]
            hits.append(entry)
        out = {"hits": hits, "more": bool(res.get("more"))}
        if res.get("next"):
            out["next"] = res["next"]
        return json.dumps(out, ensure_ascii=False)

    def read_document(self, raw_url):
        """Read a Feishu cloud document through the active signed-in backend."""
        from . import docs
        if not self._signed_in or not self._account_id:
            raise docs.DocError(401, "AUTH_NOT_SIGNED_IN", "Feishu is not signed in")
        fn = getattr(self.backend, "read_document", None)
        if not fn:
            raise docs.DocError(501, "DOCUMENT_FORMAT_UNSUPPORTED", "Document reading is not supported")
        return fn(raw_url)

    def download_doc_image(self, token, document, block, origin, *, kind="docx"):
        """Download an inline image from a Feishu cloud document through the active backend."""
        from . import docs
        if not self._signed_in or not self._account_id:
            raise docs.DocError(401, "AUTH_NOT_SIGNED_IN", "Feishu is not signed in")
        fn = getattr(self.backend, "download_doc_image", None)
        if not fn:
            raise docs.DocError(501, "DOCUMENT_IMAGE_UNAVAILABLE", "Document image download is not supported")
        return fn(token, document, block, origin, kind=kind)

    def _tool_read_doc(self, args):
        from . import docs
        self._need_signed_in()
        raw_url = _required(args, "url")
        max_chars = self._bounded_int(args.get("max_chars"), 12000, 500, 40000)
        try:
            raw_doc = self.read_document(raw_url)
        except docs.DocError as e:
            raise RpcError(e.message, e.code.lower()) from e
        pm = docs.to_prosemirror_doc(raw_doc)
        md = docs.to_markdown(raw_doc, include_title=False, include_image_urls=False)
        truncated = len(md) > max_chars
        if truncated:
            md = md[:max_chars].rstrip()
        out = {
            "title": pm["title"],
            "url": pm["url"],
            "token": pm["token"],
            "kind": pm["type"],
            "markdown": md,
            "outline": pm["outline"][:100],
            "partial": bool(pm["partial"]),
            "truncated": truncated,
        }
        if "authority" in pm:
            out["permission"] = pm["authority"]
        return json.dumps(out, ensure_ascii=False)

    def _tool_thread(self, args):
        chat = _required(args, "chat")
        thread_id = _required(args, "thread_id")
        before = self._bounded_int(args.get("before"), 0, 0, 10_000_000)
        limit = _limit(args, 30)
        fn = getattr(self.backend, "thread_messages", None)
        if self._signed_in and fn:
            try:
                res = fn(chat, thread_id, before=before, limit=limit) or {}
                msgs = []
                for m in res.get("messages") or []:
                    if m.get("chat") == chat and m.get("id"):
                        row = self._store_history_message(m)
                        if row:
                            msgs.append(row)
                if msgs:
                    msgs.sort(key=lambda x: (x.get("position") or 0, x.get("at") or 0, x["id"]))
                    out = {
                        "chat": chat,
                        "thread_id": res.get("thread_id") or thread_id,
                        "root_id": res.get("root_id") or "",
                        "reply_count": int(res.get("reply_count") or len(msgs)),
                        "before": int(res.get("before") or 0),
                        "messages": [_archive_message(m) for m in msgs],
                    }
                    return json.dumps(out, ensure_ascii=False)
            except RateLimitedError as e:
                raise RpcError("飞书话题接口限流中，请稍后重试。", "rate_limited") from e
            except Exception as e:
                self._log("fetching remote thread failed, falling back to local cache: %s" % type(e).__name__)
        rows = self.store.topic_messages(chat, thread_id, before, limit)
        return json.dumps({
            "chat": chat, "thread_id": thread_id, "root_id": thread_id,
            "reply_count": len(rows), "before": 0,
            "messages": [_archive_message(m) for m in rows],
        }, ensure_ascii=False)

    def _tool_read_state(self, args):
        self._need_signed_in()
        chat = _required(args, "chat")
        mid = _required(args, "message_id")
        fn = getattr(self.backend, "message_read_state", None)
        if not fn:
            raise RpcError("当前飞书连接不支持查询已读状态。")
        try:
            st = fn(chat, mid) or {}
        except RateLimitedError as e:
            raise RpcError("飞书已读状态接口限流中，请稍后重试。", "rate_limited") from e
        read_users = [{"id": u, "name": self.store.name(u) or ""} for u in (st.get("read_user_ids") or [])]
        unread_users = [{"id": u, "name": self.store.name(u) or ""} for u in (st.get("unread_user_ids") or [])]
        return json.dumps({
            "chat": chat,
            "message_id": mid,
            "read_count": int(st.get("read_count") or len(read_users)),
            "unread_count": int(st.get("unread_count") or len(unread_users)),
            "read_users": read_users,
            "unread_users": unread_users,
        }, ensure_ascii=False)

    # actions: only actions.do writes, and only after the hub's gate

    def actions_list(self, _):
        return {"tools": ACTIONS}

    def _read_target(self, args):
        self._need_signed_in()
        row = self._same_chat_message(_required(args, "chat"), _required(args, "message_id"))
        if not row or row["mine"] or row["type"] == "SYSTEM" or row["position"] <= 0 or row.get("in_topic"):
            raise RpcError("Invalid read target.", "invalid_params")
        return row

    def _reaction_target(self, args):
        self._need_signed_in()
        chat, mid, kind = (_required(args, k) for k in ("chat", "message_id", "key"))
        row = self._same_chat_message(chat, mid)
        if (not row or row["id"] != mid or row["type"] == "SYSTEM" or type(args.get("active")) is not bool
                or not re.fullmatch(r"[a-zA-Z0-9_+-]{1,64}", kind)):
            raise RpcError("Invalid reaction target.", "invalid_params")
        return row, kind, args["active"]

    def _edit_target(self, args):
        self._need_signed_in()
        chat, mid, text = _required(args, "chat"), _required(args, "message_id"), _required(args, "text")
        mentions = _mentions(args, text)
        row = self._same_chat_message(chat, mid)
        if not row or not row["mine"] or row["type"] == "SYSTEM" or row.get("recalled"):
            raise RpcError("只能编辑本人发出且未撤回的已知消息。", "invalid_params")
        return row, text, mentions

    def actions_describe(self, p):
        name, args = p.get("name"), p.get("args") or {}
        if name == "larkx_edit":
            row, text, _ = self._edit_target(args)
            title = _title(self.store.chat(row["chat"]) or {})
            return {
                "action": {"name": name, "visible": title},
                "summary": "以你的身份编辑『%s』里你发出的消息。\n原内容：%s\n\n修改后（全文）：\n%s" % (
                    title, (row["text"] or "")[:120], text),
            }
        if name == "larkx_mark_read":
            row = self._read_target(args)
            title = _title(self.store.chat(row["chat"]))
            return {"action": {"name": name, "visible": title},
                    "summary": "将『%s』标为已读至「%s」，对方可看到已读状态。" % (title, row["text"][:100])}
        if name == "larkx_react":
            row, kind, active = self._reaction_target(args)
            title = _title(self.store.chat(row["chat"]))
            summary = "以你本人的身份在『%s』%s表情回应 %s\n消息：%s 的「%s」" % (
                title, "添加" if active else "取消", kind, row["sender_name"], row["text"][:200])
            return {"action": {"name": name, "visible": title}, "summary": summary}
        text, specs = _content(args)
        quoted = ""
        if name == "larkx_send":
            chat = _required(args, "chat")
            row = self.store.chat(chat) or {}
            kind = row.get("kind") or "group"
            title = row.get("name") or (DM_UNKNOWN if kind == "dm" and row else chat)
            if kind == "dm" and not row.get("name"):
                where = "这个私聊里的对方（还不知道是谁）"
            else:
                where = "『%s』一个人" % title if kind == "dm" else "群『%s』里的所有人" % title
            target = "%s〔%s〕" % (title, _kind_label(kind))
            if args.get("reply_to"):
                quoted = self._quoted(args["reply_to"])
        elif name == "larkx_send_dm":
            user = _required(args, "user")
            title = self.store.name(user) or user
            where = "『%s』一个人" % title
            target = "%s〔私聊〕" % title
        else:
            raise RpcError("没有这个操作：%s" % name)
        if not specs:
            summary = "以你本人的身份发飞书消息\n发给：%s\n%s内容（全文）：\n%s" % (target, quoted, text)
            return {"action": {"name": name, "visible": where}, "summary": summary}
        # Read here, never uploaded here: the card shows what will be sent, and actions.do sends only that.
        media = _loaded(specs, self.private_dirs)
        self._remember_card(name, args, media)
        lines = [line for item in media for line in outbound.card_lines(item)]
        order = (["文字"] if text else []) + ["图片" if item["kind"] == "image" else "文件" for item in media]
        lines.append("按%s的顺序发，每样各是一条消息" % "、".join(order) if len(order) > 1 else "只发这一条消息")
        # The text comes last, as without media: nothing it says can pass for a line above it.
        body = "内容（全文）：\n%s" % text if text else "内容：没有文字"
        summary = "以你本人的身份发飞书消息\n发给：%s\n%s%s\n%s" % (target, quoted, "\n".join(lines), body)
        return {"action": {"name": name, "visible": where}, "summary": summary}

    def _remember_card(self, name, args, media):
        now = time.time()
        with self._cards_lock:
            for key in [k for k, (at, _) in self._cards.items() if now - at > CARD_SECONDS]:
                del self._cards[key]
            while len(self._cards) >= CARD_MOST:
                del self._cards[min(self._cards, key=lambda k: self._cards[k][0])]
            self._cards[_card_key(name, args)] = (now, [outbound.fingerprint(item) for item in media])

    def _confirmed(self, name, args, specs, key):
        """The files of a confirmed card, read again: (media, the card taken). Refused, before anything is claimed or
        uploaded, when no card showed them or a file is not what the card showed. A card is taken once, under the
        lock, so two sends at the same time cannot both use one confirmation."""
        if self.store.claimed(key):
            return [], None  # a repeated request: _claim answers with what the first one ended with
        media = _loaded(specs, self.private_dirs)
        card = _card_key(name, args)
        with self._cards_lock:
            shown = self._cards.get(card)
            if shown is None or time.time() - shown[0] > CARD_SECONDS:
                raise RpcError("没有找到这次发送的确认卡（可能已过期或插件重启过），什么都没有发出；请重新发起，让用户在手机上再确认一次。",
                               "invalid_params")
            if [outbound.fingerprint(item) for item in media] != shown[1]:
                raise RpcError("文件在确认之后变了（大小或内容和确认卡上的不一样），什么都没有发出；请重新发起，让用户再确认一次。",
                               "invalid_params")
            del self._cards[card]
        return media, (card, shown)

    def _give_back_card(self, taken):
        """A send that certainly did not happen (an upload failed) keeps its card, for the same request to run again."""
        if taken:
            with self._cards_lock:
                self._cards.setdefault(taken[0], taken[1])

    def _quoted(self, reply_to):
        """The confirmation's line for reply_to: the reply goes into that message's topic, so it says which one."""
        m = self.store.message(reply_to)
        if m is None:
            return "回复：话题里的一条消息（这里没有它的内容）\n"
        text = (m["text"] or "[消息]").replace("\n", " ")
        if len(text) > 200:
            text = text[:200] + "…"
        return "回复：%s 的消息「%s」（发在这条消息的话题里）\n" % (m["sender_name"] or "系统", text)

    def actions_do(self, p):
        name, args = p.get("name"), p.get("args") or {}
        # Each request's send runs at most once, keyed on its id: without one, every later send would read as that one.
        request_id = _required(p, "request_id")
        key = "action:" + request_id
        if name == "larkx_edit":
            with self._session_lock:
                row, text, mentions = self._edit_target(args)
                done = self._claim(key)
                if done:
                    return {"text": done, "message_ref": row["id"]}
                edit_fn = getattr(self.backend, "edit_message", None)
                if not edit_fn:
                    self.store.release_send(key)
                    raise RpcError("当前飞书连接不支持编辑消息。")
                try:
                    ok = edit_fn(row["chat"], row["id"], text, mentions=mentions)
                except SendRejectedError as e:
                    self.store.release_send(key)
                    raise RpcError("飞书拒收了这条编辑（%s）。" % e) from e
                except Exception as e:
                    self._log("edit message failed: %s" % type(e).__name__)
                    ok = False
                if not ok:
                    raise RpcError("消息编辑结果不确定，请先去飞书确认，不要重复编辑。")
                self.store.update_message_text(row["id"], text)
                result = "已编辑（%s）。" % row["id"]
                self.store.finish_send(key, result)
                return {"text": result, "message_ref": row["id"]}
        if name == "larkx_mark_read":
            with self._session_lock:
                row = self._read_target(args)
                done = self._claim(key)
                if done:
                    return {"text": done}
                if not self.backend.mark_read(row["chat"], row["position"], [row["id"]]):
                    raise RpcError("Read receipt not confirmed.")
                self.store.mark_chat_read(row["chat"], row["position"])
                self.store.finish_send(key, "Marked read")
                return {"text": "Marked read"}
        if name == "larkx_react":
            with self._session_lock:
                row, kind, active = self._reaction_target(args)
                mid = row["id"]
                done = self._claim(key)
                if done:
                    return {"text": done}
                (self.backend.react if active else self.backend.unreact)(mid, kind)
                # HTTP success alone does not confirm the gateway applied the change.
                current = self.backend.owner_reactions([mid]).get(mid)
                if current is None or (kind in current) != active:
                    raise RpcError("Reaction change not confirmed.")
                self.store.set_owner_reactions(mid, current, time.time())
                result = "Reaction added" if active else "Reaction removed"
                self.store.finish_send(key, result)
                return {"text": result}
        if name == "larkx_send":
            chat = _required(args, "chat")
            text, specs = _content(args)
            mentions = _mentions(args, text)
            if not specs:
                return _send_action_result(self._send_once(key, chat, text, args.get("reply_to"), mentions))
            self._need_signed_in()
            media, card = self._confirmed(name, args, specs, key)
            return _send_action_result(self._claim(key) or self._send(key, chat, text, args.get("reply_to"), mentions, media, card))
        if name == "larkx_send_dm":
            self._need_signed_in()
            user = _required(args, "user")
            text, specs = _content(args)
            media, card = self._confirmed(name, args, specs, key) if specs else ([], None)
            done = self._claim(key)
            if done:
                return _send_action_result(done)
            return _send_action_result(self._send(key, self.backend.create_chat(user), text, None, (), media, card))
        raise RpcError("没有这个操作：%s" % name)

    # recall (docs/protocol/connector-protocol.md "recall.can" / "recall.do")

    def recall_can(self, p):
        action = str(p.get("action") or "").strip()
        age = p.get("age_seconds")
        if not action or isinstance(age, bool) or not isinstance(age, int) or age < 0:
            return {"can": False}
        return {"can": action in RECALL_ACTIONS and age <= RECALL_WINDOW_SECONDS}

    def recall_do(self, p):
        request_id = _required(p, "request_id")
        action = _required(p, "action")
        message_ref = _required(p, "message_ref")
        key = "recall:" + request_id
        with self._recall_lock:
            claimed, prev = self.store.claim_send(key)
            if not claimed and prev in ("done", "already_recalled"):
                return {"status": prev}
            if not self._signed_in:
                if claimed:
                    self.store.release_send(key)
                return {"status": "unavailable", "error": SIGNED_OUT_ERROR}
            if action not in RECALL_ACTIONS:
                if claimed:
                    self.store.release_send(key)
                return {"status": "not_recallable", "error": "这类消息不支持撤回。"}
            recall_fn = getattr(self.backend, "recall_message", None)
            if not recall_fn:
                if claimed:
                    self.store.release_send(key)
                return {"status": "unavailable", "error": "当前飞书连接不支持撤回。"}
            try:
                recall_fn(message_ref)
            except Exception as e:
                status, err = feed.classify_recall_error(e)
                if status == "already_recalled":
                    self.store.mark_recalled(message_ref)
                    self.store.finish_send(key, "already_recalled")
                    return {"status": "already_recalled"}
                if claimed:
                    self.store.release_send(key)
                return {"status": status, "error": err}
            self.store.mark_recalled(message_ref)
            self.store.finish_send(key, "done")
            return {"status": "done"}

    def outbound_prepare(self, p):
        with self._session_lock:
            return transport.prepare(self, p)

    def outbound_send(self, p):
        with self._session_lock:
            return transport.send(self, p)

    def _send_once(self, key, chat, text, reply_to, mentions=()):
        self._need_signed_in()
        return self._claim(key) or self._send(key, chat, text, reply_to, mentions)

    def _claim(self, key):
        """Takes key for one send: "" when it is this one's to do, else what the first one ended with."""
        claimed, result = self.store.claim_send(key)
        if claimed:
            return ""
        if result:
            return result
        raise RpcError(_UNKNOWN_SEND)

    def _send(self, key, chat, text, reply_to, mentions=(), media=(), card=None):
        root = reply_to or None
        if reply_to:
            quoted = self.store.message(reply_to) or {}
            quoted_root = (quoted.get("root") or "").strip()
            # A main-stream quote's root points to the earlier message, not to the topic to reply in.
            if quoted_root not in ("", "0", reply_to) and self._in_topic(quoted, quoted_root):
                root = quoted_root
        # Every file is uploaded before anything is sent: an upload that fails leaves the chat as it was, and the key
        # is given back so the same request may run again. An upload alone is seen by nobody.
        uploaded = []
        for item in media:
            try:
                uploaded.append(self.backend.upload(item))
            except Exception as e:
                self.store.release_send(key)
                self._give_back_card(card)
                reason = str(e) if isinstance(e, UploadError) else type(e).__name__
                raise RpcError("%s「%s」没有上传成功（%s），什么都没有发出，可以重试。" % (_media_label(item), item["name"], reason)) from e
        sent = []
        if text:
            try:
                msg_id = self.backend.send(chat, text, root, mentions=mentions)
            except SendRejectedError as e:
                self._log("send rejected: %s" % e)
                self.store.release_send(key)
                self._give_back_card(card)
                waiting = "和".join(dict.fromkeys(_media_label(m) for m in media))
                tail = "%s也没有发。" % waiting if media else ""
                raise RpcError("飞书拒收了这条消息（%s），消息没有发出。%s" % (e, tail)) from e
            except Exception as e:
                self._log("send failed: %s" % type(e).__name__)
                msg_id = None
            if not msg_id:
                # Left without a result on purpose: this key is never tried again.
                waiting = "和".join(dict.fromkeys(_media_label(m) for m in media))
                raise RpcError(_UNKNOWN_SEND + ("%s还没有发。" % waiting if media else ""))
            sent.append(msg_id)
        for i, (item, done) in enumerate(zip(media, uploaded)):
            try:
                msg_id = self.backend.send_media(chat, done, root)
            except SendRejectedError as e:
                self._log("media send rejected: %s" % e)
                rest = "".join("%s「%s」没有发；" % (_media_label(m), m["name"]) for m in media[i + 1:])
                refused = "飞书拒收了%s「%s」（%s），该条没有发出。" % (_media_label(item), item["name"], e)
                if not sent:
                    self.store.release_send(key)
                    self._give_back_card(card)
                    raise RpcError(rest + refused) from e
                result = "已发出（%s），但%s%s" % ("，".join(sent), rest, refused)
                self.store.finish_send(key, result)
                raise RpcError(result) from e
            except Exception:
                msg_id = None
            if not msg_id:
                rest = "".join("%s「%s」没有发；" % (_media_label(m), m["name"]) for m in media[i + 1:])
                unsure = "%s「%s」可能已经发出，没法确认，不要重发，先去飞书里看一下。" % (_media_label(item), item["name"])
                if not sent:
                    raise RpcError(rest + unsure)
                result = "已发出（%s），但%s%s" % ("，".join(sent), rest, unsure)
                self.store.finish_send(key, result)
                raise RpcError(result)
            sent.append(msg_id)
        result = "已发出（%s）。" % "，".join(sent)
        self.store.finish_send(key, result)
        return result

    # inbox

    def inbox_collect(self, _):
        things, now = [], time.time()
        asking = []  # (thing, unanswered incoming messages, newest first): a reaction of the user's may answer them
        since = now - INBOX_DAYS * 86400
        chats = self.store.chats_since(since, INBOX_MOST)
        self._refresh_mutes(chats, now)
        for chat in chats:
            chat = self.store.chat(chat["id"]) or chat
            if self._is_excluded(chat["id"], chat.get("kind") or ""):
                continue
            if chat["kind"] == "dm":
                recent = self.store.messages(chat["id"], 0, CONTEXT_LINES)
                scopes = {"": [m for m in recent if m["type"] != "SYSTEM"]}
            else:
                scopes = self.store.inbox_topics(chat["id"], since, CONTEXT_LINES)
            for root, recent in scopes.items():
                thing = self._thing(chat, root, recent)
                if thing:
                    things.append(thing)
                    if not thing.get("done") and thing.get("tier") != "noise" and thing.get("kind") in REACTION_KINDS:
                        asking.append((thing, _unanswered(recent)[:REACTION_CANDIDATES]))
        self._attach_reactions(asking, now)
        return {"things": things}

    def _attach_reactions(self, asking, now):
        """Hands the user's own reaction on a conversation's unanswered messages to the hub as evidence (owner_response):
        the newest such message's. Only direct chats and conversations that mention the user are asked about. Reads come
        from the store, refreshed when stale (older messages less often), in one bounded request per poll that takes the
        longest unread first; a failed request counts as no reaction this poll and is tried again on the next."""
        ids = [m["id"] for _, msgs in asking for m in msgs]
        if not ids:
            return
        known = self.store.owner_reactions(ids)
        sent = {m["id"]: m.get("at") or 0 for _, msgs in asking for m in msgs}

        def due(i):
            every = REACTION_OLD_REFRESH_SECONDS if now - sent[i] >= REACTION_OLD_SECONDS else REACTION_REFRESH_SECONDS
            return now - known.get(i, ([], 0))[1] >= every

        stale = [i for i in ids if due(i)]
        lookup = getattr(self.backend, "owner_reactions", None)
        if stale and self._signed_in and lookup:
            # The longest unread first (never read before anything), newer messages before older ones: a bounded
            # request per poll then reaches every candidate in turn instead of the same first ones each time.
            stale.sort(key=lambda i: (known.get(i, ([], 0))[1], -sent[i]))
            stale = stale[:REACTION_LOOKUP_MOST]
            try:
                read = lookup(stale) or {}
                for i in stale:
                    types = [str(t) for t in read.get(i) or [] if t]
                    self.store.set_owner_reactions(i, types, now)
                    known[i] = (types, now)
            except Exception as e:
                self._log("reading your reactions failed: %s" % type(e).__name__)
                for i in stale:
                    known.pop(i, None)
        else:
            for i in stale:
                known.pop(i, None)
        for thing, msgs in asking:
            for m in msgs:
                types = known.get(m["id"], ([], 0))[0]
                if types:
                    thing["owner_response"] = {"kind": "reaction", "reaction": types[0], "on": m["id"],
                                               "position": "reaction:%s:%s" % (m["id"], types[0])}
                    break

    def _thing(self, chat, root, recent):
        if not recent:
            return None
        last = recent[-1]
        dm = chat["kind"] == "dm"
        is_bot = bool(chat.get("bot") or chat.get("kind") == "bot")
        thread = "%s:%s" % (chat["id"], root) if root else chat["id"]
        # Only main-chat positions count up; topic replies share one non-positive position, so they use the message id.
        last_id = str(last["position"] if last["position"] > 0 else last["id"])
        unanswered = []
        for m in reversed(recent):
            if m["mine"]:
                break
            unanswered.append(m)
        mentioned = any(m["at_me"] for m in unanswered)
        kind = "bot" if is_bot else ("dm" if dm else ("mention" if mentioned else "group"))
        if last["mine"]:
            # Keep last absent on settlement: the hub uses it to recognize a reply it sent for a suggestion.
            # owner_response hands the reply itself to the hub, which may judge whether it settles the request.
            mine = []
            for m in reversed(recent):
                if not m["mine"]:
                    break
                mine.append(m)
            mine.reverse()
            reply = {"kind": "reply", "text": "\n".join(m["text"] for m in mine if m["text"])[:OWNER_REPLY_MOST],
                     "at": rfc3339(last["at"]), "position": last_id}
            if last.get("parent"):
                reply["on"] = last["parent"]
            return self._ruled({"thread": thread, "kind": kind, "done": "replied", "why": "你后来回复了",
                                "owner_response": reply}, "fyi")
        if not root and last["position"] > 0 and int(chat.get("unread") or 0) == 0:
            read_pos = int(chat.get("read_position") or 0)
            if chat.get("done") or (read_pos > 0 and read_pos >= last["position"]):
                return self._ruled({"thread": thread, "kind": kind, "done": "read", "why": "飞书里已读"}, "fyi")
        opted_in = chat["id"] in self.inbox_triage_chats
        if kind == "group" and not opted_in and chat.get("mute") == "muted":
            return None
        title = _title(chat)
        reply_to = "回复会以你本人的身份发给『%s』" % title
        if not dm:
            where = "的这个话题" if root else ""
            reply_to = "回复会以你本人的身份发到群『%s』%s，群里所有人都能看到" % (title, where)
        if root or (kind == "group" and opted_in):
            older = "\n".join(_inbox_line(m) for m in recent[:-1])
            context = ("较早的消息：\n" + older + "\n\n" if older else "") + "最新消息：\n" + _inbox_line(last)
        else:
            context = "\n".join(_line(m) for m in recent)
        thing = {
            "thread": thread, "kind": kind, "title": title, "sender": last["sender_name"],
            "label": {"dm": "私聊", "mention": "群里 @ 了你", "group": "群消息", "bot": "机器人消息"}[kind],
            "preview": last["text"][:200], "context": context,
            "at": rfc3339(last["at"]), "last": last_id,
            "can_reply": True, "reply_to": reply_to,
            "tags": [{"key": "chat", "value": chat["id"], "name": title}],
        }
        # last_text holds only the newest message: matching watch keywords against context (the last few messages)
        # would make a keyword posted once match every later reply. It is left out when that message has no text.
        if last["text"]:
            thing["last_text"] = last["text"][:LAST_TEXT_MOST]
        if last["sender"]:
            thing["tags"].append({"key": "sender", "value": last["sender"], "name": last["sender_name"]})
        if kind == "group" and not opted_in and chat.get("mute") != "normal":
            # Unknown mute state keeps the old fixed fold. Confirmed normal groups use model triage instead.
            thing["tier"], thing["why"] = "noise", "规则：群消息，没有 @ 你"
        # The fallback tier (capability fallback): used only when the triage model can't be called.
        fallback_tier = "noise" if kind == "group" else ("fyi" if kind == "bot" else "action")
        return self._ruled(thing, fallback_tier)

    def _ruled(self, thing, rule_tier):
        thing.setdefault("extra", {})["rule_tier"] = rule_tier
        if self.rules:
            thing["rules"] = self.rules
        return thing

    def inbox_reply(self, p):
        thread, text = _required(p, "thread"), _required(p, "text")
        mentions = _mentions(p, text)
        if p.get("client_id"):
            key = p["client_id"]
        elif mentions:
            encoded = json.dumps(mentions, ensure_ascii=False, sort_keys=True, separators=(",", ":"))
            key = hashlib.sha256(("%s|%s|%s|%s" % (thread, p.get("last"), text, encoded)).encode()).hexdigest()
        else:
            key = hashlib.sha256(("%s|%s|%s" % (thread, p.get("last"), text)).encode()).hexdigest()
        chat, _, root = thread.partition(":")
        self._send_once("reply:" + key, chat, text, root or None, mentions)
        return {}

    def inbox_settle(self, p):
        """Report open hub inbox threads that are already settled (replied, read in Feishu, muted or gone)."""
        threads = p.get("threads") or []
        if not isinstance(threads, list) or not threads:
            return {"settled": {}}
        parsed = []
        chat_ids = []
        for raw in threads:
            if not isinstance(raw, str) or not raw.strip():
                continue
            chat, _, root = raw.partition(":")
            parsed.append((raw, chat, root))
            if chat:
                chat_ids.append(chat)
        states = {}
        read_fn = getattr(self.backend, "chat_read_states", None)
        if self._signed_in and read_fn and chat_ids:
            try:
                states = read_fn(chat_ids) or {}
                now = time.time()
                for st in states.values():
                    if isinstance(st, dict) and st.get("id") and not st.get("unreadable"):
                        self.store.upsert_feed_chat(st, now)
            except Exception as e:
                self._log("reading chat states for settle failed: %s" % type(e).__name__)

        settled = {}
        for thread, chat, root in parsed:
            st = states.get(chat) if isinstance(states, dict) else None
            row = self.store.chat(chat) or {}
            if self._is_excluded(chat, (st or {}).get("kind") or row.get("kind") or ""):
                settled[thread] = "excluded"
                continue
            if isinstance(st, dict) and st.get("unreadable"):
                settled[thread] = "gone"
                continue
            recent = (self.store.topic_messages(chat, root, 0, CONTEXT_LINES) if root
                      else [m for m in self.store.messages(chat, 0, CONTEXT_LINES) if m["type"] != "SYSTEM"])
            if recent and recent[-1]["mine"]:
                settled[thread] = "replied"
                continue
            if not root:
                done_flag = bool((st or {}).get("done") if st and "done" in st else row.get("done"))
                unread_val = (st or {}).get("unread") if st and "unread" in st else row.get("unread")
                read_pos = int((st or {}).get("read_position") or row.get("read_position") or 0)
                last_pos = int((st or {}).get("last_position") or row.get("last_position") or self.store.newest_position(chat) or 0)
                if done_flag:
                    settled[thread] = "read"
                    continue
                if unread_val == 0 and read_pos > 0 and last_pos > 0 and read_pos >= last_pos:
                    settled[thread] = "read"
                    continue
            mute = (st or {}).get("mute") if st and st.get("mute") in ("muted", "normal") else row.get("mute")
            unanswered = _unanswered(recent)
            mentioned = any(m.get("at_me") for m in unanswered)
            if (row.get("kind") != "dm" and not mentioned and mute == "muted"
                    and chat not in self.inbox_triage_chats):
                settled[thread] = "muted"
        return {"settled": settled}

    # snapshot (memory / local SQLite only: hub waits at most 3 seconds)

    def snapshot_get(self, _):
        at_me, other = [], []
        seen = set()
        for chat in self.store.unread_chats(SNAPSHOT_CHATS_MOST * 2):
            cid = chat["id"]
            if cid in seen or chat.get("done") or self._is_excluded(cid, chat.get("kind") or ""):
                continue
            seen.add(cid)
            unread = int(chat.get("unread") or 0)
            if unread <= 0:
                continue
            recent = [m for m in self.store.messages(cid, 0, CONTEXT_LINES) if m["type"] != "SYSTEM"]
            unanswered = _unanswered(recent)
            mentioned = any(m.get("at_me") for m in unanswered)
            entry = {"name": _title(chat), "unread": unread}
            if chat.get("kind") == "dm" or mentioned:
                if unanswered and unanswered[0].get("text"):
                    entry["preview"] = unanswered[0]["text"][:120]
                if len(at_me) < SNAPSHOT_CHATS_MOST:
                    at_me.append(entry)
            elif chat.get("mute") != "muted":
                if len(other) < SNAPSHOT_CHATS_MOST:
                    other.append(entry)

        if not at_me and not other:
            since = time.time() - INBOX_DAYS * 86400
            for chat in self.store.chats_since(since, SNAPSHOT_CHATS_MOST * 2):
                cid = chat["id"]
                if cid in seen or chat.get("done") or self._is_excluded(cid, chat.get("kind") or ""):
                    continue
                recent = [m for m in self.store.messages(cid, 0, CONTEXT_LINES) if m["type"] != "SYSTEM"]
                unanswered = _unanswered(recent)
                if not unanswered:
                    continue
                mentioned = any(m.get("at_me") for m in unanswered)
                entry = {"name": _title(chat), "unread": len(unanswered)}
                if chat.get("kind") == "dm" or mentioned:
                    if unanswered[0].get("text"):
                        entry["preview"] = unanswered[0]["text"][:120]
                    if len(at_me) < SNAPSHOT_CHATS_MOST:
                        at_me.append(entry)
                elif chat.get("mute") == "normal":
                    if len(other) < SNAPSHOT_CHATS_MOST:
                        other.append(entry)
        return {"chats": {"at_me": at_me, "other": other}}

    # threads

    def thread_page(self, p):
        thread = _required(p, "thread")
        limit = min(int(p.get("limit") or 20), THREAD_MOST)
        before = int(p.get("before") or 0)
        chat_id, _, root = thread.partition(":")
        chat = self.store.chat(chat_id)
        if chat is None:
            raise RpcError("没有这个会话")
        if root:
            rows = self.store.topic_messages(chat_id, root, before, limit)
        else:
            rows = self.store.messages(chat_id, before, limit)
            if len(rows) < limit and self._signed_in:
                rows = self._fetch_older(chat_id, before, limit, rows)
        out = {
            "chat": {"id": thread, "name": _title(chat), "kind": chat["kind"]},
            "messages": [self._thread_message(m) for m in rows],
        }
        if not root:
            out["chat"]["reply"] = "larkx_send"
        if rows and rows[0]["position"] > 1:
            out["before"] = str(rows[0]["position"])
        return out

    def _fetch_older(self, thread, before, limit, rows):
        """Fills a page from the server when this program has not seen that far back."""
        end = rows[0]["position"] if rows else before
        if not end:
            # Nothing kept (older messages are pruned): the newest page, up to the chat's last message.
            try:
                info = self.backend.chat_info(thread) or {}
                if (self.store.chat(thread) or {}).get("kind") == "group":
                    self._record_mute(thread, info)
                end = (info.get("last_position") or 0) + 1
            except Exception as e:
                self._log("reading the chat failed: %s" % type(e).__name__)
                return rows
        if end <= 1:
            return rows
        first = max(1, end - (limit - len(rows)))
        try:
            for m in self.backend.history(thread, list(range(first, end))):
                self.on_message(m)
        except Exception as e:
            self._log("reading older messages failed: %s" % type(e).__name__)
            return rows
        return self.store.messages(thread, before, limit)

    def _thread_message(self, m):
        if m["type"] == "SYSTEM":
            return {"id": m["id"], "at": rfc3339(m["at"]), "sender": {"name": ""}, "event": True, "text": m["text"] or "系统消息"}
        out = {"id": m["id"], "at": rfc3339(m["at"]), "sender": {"id": m["sender"], "name": m["sender_name"]}}
        if m["mine"]:
            out["mine"] = True
        media = [_thread_media(m["id"], x) for x in m["media"]]
        if media:
            out["media"] = media
        markdown = m.get("markdown") or ""
        display_text = markdown or m["text"]
        if display_text and not (media and not markdown and display_text.startswith("[")):
            out["text"] = display_text
            if markdown:
                out["format"] = "markdown"
        elif not media:
            out["text"] = "[消息]"
        if m["parent"]:
            quoted = self.store.message(m["parent"])
            if quoted:
                out["reply_to"] = {"id": quoted["id"], "from": quoted["sender_name"], "text": quoted["text"][:200]}
        return out

    def thread_media(self, p):
        return self._media(_required(p, "ref"), THREAD_MEDIA_MOST)

    def archive_media(self, p):
        return self._media(_required(p, "ref"), ARCHIVE_MEDIA_MOST)

    def _media(self, ref, most):
        self._need_signed_in()
        parts = ref.split(":", 2)
        if len(parts) != 3 or parts[0] != "m":
            raise RpcError("没有这个附件")
        m = self.store.message(parts[1])
        if m is None:
            raise RpcError("没有这个附件")
        mime, data = self.backend.download(m["id"], m["chat"], parts[2], most)
        return {"mime": mime, "data": base64.b64encode(data).decode()}

    # archive

    def archive_changes(self, p):
        cursor = p.get("cursor") or ""
        limit = int(p.get("limit") or 20)
        seq = int(cursor) if cursor else 0
        self._prune(seq)
        rows = self.store.after(seq, ARCHIVE_ROWS)
        batches, order, more = {}, [], len(rows) == ARCHIVE_ROWS
        for m in rows:
            if m["chat"] not in batches:
                if len(batches) == limit:
                    more = True
                    break
                batches[m["chat"]] = []
                order.append(m["chat"])
            seq = m["seq"]
            if m["type"] != "SYSTEM" and m["at"] and (m["text"] or m["media"]):
                batches[m["chat"]].append(m)
        active = [c for c in order if batches[c] and not self._is_excluded(c)]
        self._refresh_mutes(active)
        with self._lock:
            self._last_sync = time.time()
        return {"batches": [self._batch(c, batches[c]) for c in active], "next": str(seq) if seq else "", "more": more}

    def _prune(self, archived=None):
        """Deletes local messages older than retention_days. While knowledge-base archiving is active (archive.changes
        seen within ARCHIVE_IDLE_SECONDS), only rows at or before the confirmed archive cursor are deleted so nothing
        is dropped before the hub archives it. When archiving is off or idle past ARCHIVE_IDLE_SECONDS, all messages
        older than retention_days are pruned regardless of cursor."""
        with self._prune_lock:
            now = time.time()
            if archived is not None:
                self._archived_seq = archived
                self._last_archive_at = now
                if archived != self._meta_archive_seq or now - self._meta_archive_at >= 60:
                    try:
                        self.store.set_meta(META_ARCHIVE_SEQ, archived)
                        self.store.set_meta(META_ARCHIVE_AT, now)
                        self._meta_archive_seq = archived
                        self._meta_archive_at = now
                    except Exception as e:
                        self._log("saving archive cursor failed: %s" % type(e).__name__)
            archive_active = self._last_archive_at > 0 and (now - self._last_archive_at) < ARCHIVE_IDLE_SECONDS
            if archive_active:
                if self._archived_seq <= 0:
                    return
                upto_seq = self._archived_seq
            else:
                if self._last_archive_at == 0 and self._started_at > 0 and (now - self._started_at) < ARCHIVE_IDLE_SECONDS:
                    return
                upto_seq = None
            if now - self._last_prune < PRUNE_SECONDS:
                return
            self._last_prune = now
            days = normalize_retention_days(self.retention_days)
            try:
                gone = self.store.prune(now - days * 86400, upto_seq)
            except Exception as e:
                self._log("pruning old messages failed: %s" % type(e).__name__)
                return
            if gone:
                self._log("pruned %d local messages older than %d days" % (gone, days))

    def _batch(self, chat, rows):
        row = self.store.chat(chat) or {}
        rows = sorted(rows, key=lambda m: (m["at"], m["position"]))
        kind = row.get("kind") or "group"
        if kind not in CHAT_KINDS:
            kind = "group"
        info = {"id": chat, "name": _title(row), "kind": kind, "updated_at": rfc3339(rows[-1]["at"])}
        if row.get("bot") or kind == "bot":
            info["bot"] = True
        if row.get("topic"):
            info["topic"] = True
        if kind == "group":
            # Fail closed when a group's mute state is unknown: omitting muted makes the hub treat the group as
            # normal (RuleGroup), whereas muted=True prevents whole-group ingestion while personal rules (mentions,
            # mine) still keep relevant messages.
            info["muted"] = row.get("mute") != "normal"
        elif row.get("mute") == "muted":
            info["muted"] = True
        if row.get("collapsed"):
            info["collapsed"] = True
        if row.get("done"):
            info["done"] = True
        return {
            "chat": info,
            "messages": [_archive_message(m) for m in rows],
        }

    # history (docs/protocol/connector-protocol.md "History")

    def history_chats(self, _):
        """List conversations whose older history can be imported into the Persona knowledge base."""
        feed_fn = getattr(self.backend, "feed_cards", None)
        now = time.time()
        if self._signed_in and feed_fn and now - self._history_chats_synced_at >= HISTORY_CHATS_CACHE_SECONDS:
            try:
                res = feed_fn(limit=FEED_SYNC_LIMIT, include_done=True, include_box=True) or {}
                for item in res.get("chats") or []:
                    if isinstance(item, dict) and item.get("id"):
                        self.store.upsert_feed_chat(item, now)
                self._history_chats_synced_at = now
            except Exception as e:
                self._log("refreshing history chat list failed: %s" % type(e).__name__)
        chats, seen = [], set()
        for row in self.store.all_chats(2000):
            cid = str(row.get("id") or "").strip()
            if not cid or cid in seen:
                continue
            kind = row.get("kind") or "group"
            if kind not in CHAT_KINDS:
                kind = "group"
            if self._is_excluded(cid, kind):
                continue
            seen.add(cid)
            est = max(0, int(row.get("estimate") or row.get("last_position") or self.store.newest_position(cid) or 0))
            entry = {"id": cid, "name": _title(row), "kind": kind}
            if est > 0:
                entry["estimate"] = est
            if row.get("bot") or kind == "bot":
                entry["bot"] = True
            if kind == "group":
                if row.get("mute") != "normal":
                    entry["muted"] = True
            elif row.get("mute") == "muted":
                entry["muted"] = True
            if row.get("collapsed"):
                entry["collapsed"] = True
            if row.get("done"):
                entry["done"] = True
            chats.append(entry)
        return {"chats": chats}

    def _chat_last_position(self, chat, *, allow_cached=False):
        row = self.store.chat(chat) or {}
        known = max(int(row.get("last_position") or 0), int(self.store.newest_position(chat) or 0))
        if allow_cached and known > 0:
            return known, False
        read_fn = getattr(self.backend, "chat_read_states", None)
        if read_fn:
            states = read_fn([chat]) or {}
            st = states.get(chat)
            if isinstance(st, dict):
                if st.get("unreadable"):
                    raise HistoryUnreadableError("conversation is unreadable")
                if st.get("id"):
                    self.store.upsert_feed_chat(st, time.time())
                remote_last = int(st.get("last_position") or 0)
                return max(known, remote_last), True
        info = self.backend.chat_info(chat) or {}
        return max(known, int(info.get("last_position") or 0)), True

    def archive_history(self, p):
        """Read one read-only history page of a conversation, oldest first."""
        chat = _required(p, "chat")
        before = str(p.get("before") or "").strip()
        after = str(p.get("after") or "").strip()
        around = str(p.get("around") or "").strip()
        if sum(1 for x in (before, after, around) if x) > 1:
            raise RpcError("before、after、around 最多只能传一个。", "invalid_params")
        limit = self._bounded_int(p.get("limit"), HISTORY_PAGE_DEFAULT, 1, HISTORY_PAGE_MOST)
        if not self._signed_in:
            return {"pace": {"stop": True, "reason": SIGNED_OUT_ERROR}}
        if self._is_excluded(chat):
            return {"unreadable": True}

        with self._history_lock:
            try:
                last_pos, used_remote = self._chat_last_position(chat, allow_cached=bool(before))
            except HistoryUnreadableError:
                return {"unreadable": True}
            except RateLimitedError as e:
                return {"pace": {"retry_after_ms": e.retry_after_ms, "reason": "飞书接口限流，稍后继续。"}}
            except self.backend.Expired:
                return {"pace": {"stop": True, "reason": "飞书登录已过期，请重新扫码登录。"}}

            if last_pos <= 0 and not around:
                return {"messages": [], "more": False}

            mode = "newest"
            if before:
                mode = "before"
                b = _parse_pos(before)
                if b <= 1:
                    return {"messages": [], "more": False}
                hi = b - 1
                lo = max(1, hi - limit + 1)
            elif after:
                mode = "after"
                a = _parse_pos(after)
                if last_pos <= 0 or a >= last_pos:
                    return {"messages": [], "more": False}
                lo = a + 1
                hi = min(last_pos, lo + limit - 1)
            elif around:
                mode = "around"
                mid = _parse_pos(around)
                if mid <= 0:
                    return {"messages": [], "more": False}
                half = max(1, limit // 2)
                lo = max(1, mid - half)
                hi = min(last_pos, mid + half) if last_pos > 0 else mid + half
            else:
                hi = last_pos
                lo = max(1, hi - limit + 1)

            cached = self.store.messages_range(chat, lo, hi)
            have = {r["position"] for r in cached if r.get("position")}
            missing = [pos for pos in range(lo, hi + 1) if pos not in have]
            local_only = (not used_remote) and (not missing)
            if missing:
                try:
                    fetched = self.backend.history(chat, missing)
                except HistoryUnreadableError:
                    return {"unreadable": True}
                except RateLimitedError as e:
                    return {"pace": {"retry_after_ms": e.retry_after_ms, "reason": "飞书接口限流，稍后继续。"}}
                except self.backend.Expired:
                    return {"pace": {"stop": True, "reason": "飞书登录已过期，请重新扫码登录。"}}
                for m in fetched:
                    if m.get("chat") == chat and m.get("id"):
                        self._store_history_message(m)
                cached = self.store.messages_range(chat, lo, hi)

            messages, seen_ids = [], set()
            for r in sorted(cached, key=lambda x: (x.get("position") or 0, x.get("at") or 0, x["id"])):
                if r["id"] in seen_ids or r.get("type") == "SYSTEM" or not r.get("at"):
                    continue
                if r.get("recalled") and not r.get("text") and not r.get("media"):
                    continue
                if not r.get("text") and not r.get("media"):
                    continue
                seen_ids.add(r["id"])
                messages.append(_archive_message(r))

            out = {"messages": messages}
            if local_only and messages:
                out["local_only"] = True
            if mode in ("newest", "before"):
                if lo > 1:
                    out["more"] = True
                    out["older"] = str(lo)
                else:
                    out["more"] = False
            elif mode == "after":
                if hi < last_pos:
                    out["more"] = True
                    out["newer"] = str(hi)
                else:
                    out["more"] = False
            else:
                if lo > 1:
                    out["older"] = str(lo)
                if last_pos > 0 and hi < last_pos:
                    out["newer"] = str(hi)
                out["more"] = False
            return out

    def history_anchors(self, p):
        """Find messages the signed-in owner sent (mine) or was mentioned in (mention) for targeted history import."""
        if not self._signed_in:
            return {"pace": {"stop": True, "reason": SIGNED_OUT_ERROR}}
        chat = str(p.get("chat") or "").strip()
        if chat and self._is_excluded(chat):
            out = {"anchors": [], "more": False}
            if p.get("fill") == "local":
                out["fill"] = "local"
            return out
        since = _parse_rfc3339(p.get("since"))
        until = _parse_rfc3339(p.get("until"))
        cursor = str(p.get("cursor") or "").strip()
        limit = self._bounded_int(p.get("limit"), 20, 1, 50)
        fill_local = str(p.get("fill") or "").strip() == "local"
        me = str(self._account_id or "")

        search_fn = getattr(self.backend, "search_messages", None)
        if not fill_local and search_fn and me and not cursor.startswith("local:"):
            if cursor.startswith("mention:"):
                phase, sub = "mention", cursor[len("mention:"):]
            elif cursor.startswith("mine:"):
                phase, sub = "mine", cursor[len("mine:"):]
            else:
                phase, sub = "mine", ""
            try:
                if phase == "mine":
                    res = search_fn("", chat=chat, sender=me, since=since, until=until,
                                    cursor=sub, limit=limit, all_history=True) or {}
                else:
                    res = search_fn("", chat=chat, at_user=me, since=since, until=until,
                                    cursor=sub, limit=limit, all_history=True) or {}
            except RateLimitedError as e:
                return {"pace": {"retry_after_ms": e.retry_after_ms, "reason": "飞书搜索接口限流，稍后继续。"}}
            except self.backend.Expired:
                return {"pace": {"stop": True, "reason": "飞书登录已过期，请重新扫码登录。"}}

            anchors = []
            for h in res.get("hits") or []:
                cid = str(h.get("chat") or "").strip()
                mid = str(h.get("id") or "").strip()
                pos = int(h.get("position") or 0)
                if not cid or not mid or pos <= 0 or self._is_excluded(cid):
                    continue
                at = float(h.get("at") or 0)
                msg = {
                    "id": mid,
                    "position": str(pos),
                    "sender_id": str(h.get("sender") or (me if phase == "mine" else "")),
                    "sender_name": str(h.get("sender_name") or ("我" if phase == "mine" else "")),
                    "type": "TEXT",
                    "text": str(h.get("text") or ""),
                }
                if at > 0:
                    msg["at"] = rfc3339(at)
                if phase == "mine":
                    msg["mine"] = True
                else:
                    msg["mentioned"] = True
                anchor = {"chat": cid, "position": str(pos), "message": msg}
                if at > 0:
                    anchor["at"] = rfc3339(at)
                if phase == "mine":
                    anchor["mine"] = True
                else:
                    anchor["mention"] = True
                anchors.append(anchor)

            out = {"anchors": anchors}
            if res.get("more") and res.get("next"):
                out["more"] = True
                out["next"] = "%s:%s" % (phase, res["next"])
            elif phase == "mine":
                out["more"] = True
                out["next"] = "mention:"
            else:
                out["more"] = False
            return out

        # Local SQLite path (for fill="local" history_local_anchors or fallback when remote search is absent).
        phase, offset = "mine", 0
        if cursor.startswith("local:mention:"):
            phase, offset = "mention", _parse_pos(cursor[len("local:mention:"):])
        elif cursor.startswith("local:mine:"):
            phase, offset = "mine", _parse_pos(cursor[len("local:mine:"):])
        rows = self.store.search_messages(
            "", chat=chat, at_me=(phase == "mention"), mine_only=(phase == "mine"),
            since=since, until=until, limit=limit + 1, offset=offset)
        has_more = len(rows) > limit
        rows = rows[:limit]
        anchors = []
        for m in rows:
            if not m.get("position") or m["position"] <= 0 or self._is_excluded(m["chat"]):
                continue
            anchor = {
                "chat": m["chat"],
                "position": str(m["position"]),
                "at": rfc3339(m["at"]),
                "message": _archive_message(m),
            }
            if phase == "mine":
                anchor["mine"] = True
            else:
                anchor["mention"] = True
            anchors.append(anchor)
        out = {"anchors": anchors}
        if fill_local:
            out["fill"] = "local"
        if has_more:
            out["more"] = True
            out["next"] = "local:%s:%d" % (phase, offset + limit)
        elif phase == "mine":
            out["more"] = True
            out["next"] = "local:mention:0"
        else:
            out["more"] = False
        return out

    # items (docs / wiki discovery for Persona knowledge base)

    def items_list(self, _):
        """Return recent Feishu cloud docs and Wiki items for Persona's knowledge base."""
        if not self._signed_in:
            return {"items": []}
        search_fn = getattr(self.backend, "search_docs", None)
        if not search_fn:
            return {"items": []}
        try:
            res = search_fn("", limit=30) or {}
        except Exception as e:
            self._log("listing doc items failed: %s" % type(e).__name__)
            return {"items": []}
        me = str(self._account_id or "")
        items, seen = [], set()
        for h in res.get("hits") or []:
            token = str(h.get("token") or "").strip()
            title = str(h.get("title") or "").strip()
            if not token or not title or token in seen:
                continue
            seen.add(token)
            entry = {
                "kind": "docs",
                "id": token,
                "title": title,
                "canonical_key": "feishu_doc:" + token,
            }
            if h.get("url"):
                entry["url"] = h["url"]
            at = float(h.get("update_at") or h.get("last_open_at") or 0)
            if at > 0:
                entry["at"] = rfc3339(at)
            signals = []
            if me and str(h.get("owner_id") or "") == me:
                signals.append("authored")
            if float(h.get("last_open_at") or 0) > 0:
                signals.append("viewed")
            if signals:
                entry["signals"] = signals
            items.append(entry)
        return {"items": items}

    def items_doc_title(self, p):
        """Resolve a Feishu/Lark document or Wiki link title read-only."""
        url = str(p.get("url") or "").strip()
        _, token = feed.extract_feishu_doc_token(url)
        if not token or not self._signed_in:
            return {"title": ""}
        search_fn = getattr(self.backend, "search_docs", None)
        if not search_fn:
            return {"title": ""}
        try:
            res = search_fn(token, limit=5) or {}
        except Exception:
            return {"title": ""}
        for h in res.get("hits") or []:
            if str(h.get("token") or "") == token or token in str(h.get("url") or ""):
                return {"title": str(h.get("title") or "").strip()}
        return {"title": ""}

    # login

    def login_step(self, p):
        if not self._ready.wait(180):
            raise RpcError("运行环境还没准备好，等一两分钟再试。")
        if self._boot_error:
            raise RpcError("运行环境没装好：" + self._boot_error[:200])
        # An explicit QR sign-in supersedes the saved startup session, even while its restore is retrying.
        self._restore_cancel.set()
        with self._session_lock, self._history_lock:
            return self._login_step(p)

    def _login_step(self, p):
        if not p.get("step"):
            return self._new_qr()
        try:
            state = self.backend.login_poll()
        except Exception:
            # One look that did not get through: the app asks again in a moment.
            state = "waiting"
        if state == "waiting":
            return self._qr_prompt(self.backend.login_qr())
        if state == "expired":
            return self._new_qr()
        try:
            account, saved = self.backend.login_finish()
        except self.backend.Expired:
            return self._new_qr("没有登录成功，重新扫一次。")
        self.backend.on_credentials(self._save_credentials)
        self._save_credentials(saved)
        self._begin(account)
        return {"done": True, "account": account["name"]}

    def _new_qr(self, error=""):
        try:
            return self._qr_prompt(self.backend.login_start(), error)
        except Exception as e:
            self._log("starting the sign-in failed: %s" % type(e).__name__)
            raise RpcError("连不上飞书，等一下再试。")

    def _qr_prompt(self, content, error=""):
        prompt = {"step": "scan", "kind": "qr", "url": content, "interval": 2,
                  "hint": "用飞书 App 扫码，在手机上确认登录。这是一个新的网页版登录，能在飞书的登录设备里看到和下线。"}
        if error:
            prompt["error"] = error
        return prompt

    def logout(self, _):
        self._restore_cancel.set()
        with self._session_lock, self._history_lock:
            self._stop.set()
            self.backend.logout()
            self.hub.call(SECRETS + "delete", {"contribution": ID})
            with self._lock:
                self._signed_in = False
                self._expired = False
                self._link_up = False
                self._account = ""
                self._account_id = ""
                self._own_chats = {}
                self._members_cache = {}
                self._member_counts = {}
                self._history_chats_synced_at = 0.0
                self._account_gen += 1
        return {}


_UNKNOWN_SEND = "这条消息可能已经发出，没法确认，不要重发，先去飞书里看一下。"
UNKNOWN_SENDER = "飞书用户"
# A direct chat whose other person is not known yet: only the user's own messages were seen in it.
DM_UNKNOWN = "私聊（还不知道对方是谁）"


def _unanswered(recent):
    """The incoming messages after the user's own newest one, newest first (system lines are not anyone's)."""
    out = []
    for m in reversed(recent):
        if m["mine"]:
            break
        if m.get("type") != "SYSTEM":
            out.append(m)
    return out


def _title(chat):
    """A chat's name for people: a direct chat without one says its other person is not known."""
    if chat.get("name"):
        return chat["name"]
    return DM_UNKNOWN if chat.get("kind") == "dm" else "飞书会话"


def _content(args):
    """An action's text and its media [(kind, path)]: the text may be left out only when a picture or file is sent."""
    try:
        specs = outbound.media_args(args)
    except outbound.MediaError as e:
        raise RpcError(str(e), "invalid_params") from e
    if not specs:
        return _required(args, "text"), []
    text = args.get("text")
    if text is not None and not isinstance(text, str):
        raise RpcError("text 要是文字", "invalid_params")
    return (text if text and text.strip() else ""), specs


def _loaded(specs, private):
    try:
        return [outbound.load(kind, path, private) for kind, path in specs]
    except outbound.MediaError as e:
        raise RpcError(str(e), "invalid_params") from e


def _card_key(name, args):
    raw = json.dumps({"name": name, "args": args}, ensure_ascii=False, sort_keys=True, default=str)
    return hashlib.sha256(raw.encode("utf-8")).hexdigest()


def _media_label(item):
    return "图片" if item["kind"] == "image" else "文件"


def _required(args, name):
    value = args.get(name)
    if not isinstance(value, str) or not value.strip():
        raise RpcError("缺少 %s" % name)
    return value


def _limit(args, default):
    try:
        return max(1, min(int(args.get("limit") or default), THREAD_MOST))
    except (TypeError, ValueError):
        return default


def normalize_guest_ids(value):
    """Stable sender/chat ids from an array setting; malformed or oversized saved config admits nobody extra."""
    if not isinstance(value, (list, tuple)) or len(value) > 32:
        return frozenset()
    if not all(isinstance(item, str) for item in value):
        return frozenset()
    return frozenset(item.strip() for item in value if item.strip())


def normalize_exclude_chats(value):
    """Up to 100 chat IDs excluded from inbox, snapshot, archive and history."""
    if not isinstance(value, (list, tuple)):
        return frozenset()
    out = []
    for item in value:
        if isinstance(item, str) and item.strip():
            out.append(item.strip())
            if len(out) >= 100:
                break
    return frozenset(out)


def normalize_auto_react_emoji(value):
    """Feishu emoji key for opt-in auto acknowledgement reactions (defaults to OK)."""
    s = str(value or "").strip()
    return s if re.fullmatch(r"[a-zA-Z0-9_+-]{1,64}", s) else "OK"


def normalize_agent_prefix(value):
    """Returns a valid trigger prefix, or AGENT_PREFIX when blank or invalid."""
    p = (value or "").strip()
    if len(p) < AGENT_PREFIX_LEAST or len(p) > AGENT_PREFIX_MOST:
        return AGENT_PREFIX
    if not p.startswith("/") or p.startswith("//"):
        return AGENT_PREFIX
    if any(ch.isspace() or ch in ":：" or ord(ch) < 32 or 127 <= ord(ch) <= 159 for ch in p):
        return AGENT_PREFIX
    return p


def agent_request(text, prefix=AGENT_PREFIX, *, normalized=False):
    """What the user asks with "<prefix> …" (case aside, then a space, a colon, a line or nothing), or None when the
    text is not one: "/agents" is not for "/agent". A configured command thread already has a validated prefix."""
    p = prefix if normalized else normalize_agent_prefix(prefix)
    s = (text or "").lstrip()
    if s[:len(p)].lower() != p.lower():
        return None
    rest = s[len(p):]
    if rest and not (rest[0].isspace() or rest[0] in ":："):
        return None
    return rest.lstrip(" \t\r\n:：").strip()


def _post_echo_texts(post):
    """Possible decoded text forms of a sent POST message while it is in flight, so an early echo triggers nothing."""
    try:
        title, blocks, inner = _post_blocks(post)
    except (TypeError, ValueError):
        return ()
    # Mirror real.py:_linked(rich, always=True) over _populate_rich_text(..., as_post=True): empty P/QUOTE properties
    # are skipped (so ordinary paragraph rows concatenate), anchors get surrounding spaces, and markdown blocks get
    # newline boundaries.
    decoded, after_link, after_md = "", False, False
    for block in blocks:
        kind = block[0]
        if kind in ("line", "quote"):
            for node in block[1]:
                is_link = node[0] == "link"
                if is_link:
                    label, href = node[1].strip(), node[2]
                    piece = href if not label or label == href else ("%s %s" % (label, href) if href else label)
                    if piece and decoded and not decoded[-1].isspace() and not after_md:
                        piece = " " + piece
                else:
                    piece = node[1]
                prefix = ""
                if piece:
                    if after_md and decoded and not decoded.endswith("\n") and not piece.startswith("\n"):
                        prefix = "\n"
                    elif after_link and not piece[0].isspace():
                        prefix = " "
                if prefix:
                    piece = prefix + piece
                decoded += piece
                if piece:
                    after_link = is_link
                    after_md = False
        elif kind == "markdown":
            piece = block[1]
            prefix = "\n" if piece and decoded and not decoded.endswith("\n") and not piece.startswith("\n") else ""
            decoded += prefix + piece
            if piece:
                after_link = False
                after_md = True
    out = set()
    for body in (decoded.rstrip(), inner.rstrip()):
        if body:
            out.add(body)
            out.add(("[富文本] %s\n%s" % (title, body)).rstrip())
    return out


def _command_texts(m):
    """Where a command may start in m: its text, and for rich text also the body under its title line."""
    text = m.get("text") or ""
    out = [text]
    if m.get("type") == "POST":
        first, newline, body = text.lstrip().partition("\n")
        if newline and (first == "[富文本]" or first.startswith("[富文本] ")):
            out.append(body)
    return out


def _hook_message(m):
    """A kept message as a hook payload carries it: the quoted one, or one of the context before the command."""
    return {"id": m["id"], "sender_name": m["sender_name"] or "", "mine": bool(m["mine"]), "text": m["text"],
            "at": rfc3339(m["at"] or 0)}


def mention_request(text, mentions, me):
    """The request with the signed-in user's real AT element removed, or None when that element is absent. The sender
    is checked separately; spans, not a name match, decide what to remove. Other mentions remain part of the request."""
    if not me or not isinstance(mentions, list):
        return None
    found = [m for m in mentions if isinstance(m, dict) and str(m.get("id") or "") == str(me)]
    if not found:
        return None
    parts, cursor = [], 0
    for m in sorted(found, key=lambda x: x.get("start", 0)):
        start, end = m.get("start"), m.get("end")
        if not isinstance(start, int) or not isinstance(end, int) or isinstance(start, bool) or isinstance(end, bool):
            return None
        if start < cursor or end <= start or end > len(text):
            return None
        label = m.get("label")
        if not isinstance(label, str) or text[start:end] != label:
            return None
        parts.append(text[cursor:start])
        cursor = end
    parts.append(text[cursor:])
    return "".join(parts).strip()


def _is_mention_word_char(ch):
    return ch.isalnum() or ch in ("_", "-")


def _mention_spans(text, name):
    """All occurrences of '@name' in text ended by whitespace, punctuation, or end-of-text."""
    needle = "@" + name
    nlen = len(needle)
    tlen = len(text)
    spans = []
    pos = 0
    while True:
        idx = text.find(needle, pos)
        if idx < 0:
            break
        end = idx + nlen
        pos = idx + 1
        if end < tlen and _is_mention_word_char(text[end]):
            continue
        spans.append((idx, end))
    return spans


def _topic_root(m):
    """The root message id of the topic or reply chain m was written under ("" when none)."""
    root = str(m.get("root") or "").strip()
    return "" if root in ("", "0") else root


def _channel_image_refs(sources):
    """Up to CHANNEL_IMAGES_MOST distinct (msg_id, chat, key) image references in source priority order."""
    refs, seen = [], set()
    for src in sources:
        if not src:
            continue
        for item in src.get("media") or []:
            if not isinstance(item, dict) or item.get("kind") != "image":
                continue
            key = item.get("key")
            if not key:
                continue
            pair = (src["id"], key)
            if pair in seen:
                continue
            seen.add(pair)
            refs.append((src["id"], src["chat"], key))
            if len(refs) >= CHANNEL_IMAGES_MOST:
                return refs
    return refs


def _kind_label(kind):
    return {"dm": "私聊", "group": "群", "bot": "机器人", "official": "服务号", "system": "系统"}.get(kind, "群")


def _send_action_result(text):
    """Build ConnectorCallResult for actions.do send calls, attaching message_ref when a single id was returned."""
    out = {"text": text}
    if isinstance(text, str) and text.startswith("已发出（") and text.endswith("）。"):
        inner = text[len("已发出（"):-len("）。")].strip()
        if inner and "，" not in inner and len(inner) <= 200:
            out["message_ref"] = inner
    return out


def _parse_pos(value):
    s = str(value or "").strip()
    if s.isdecimal():
        return int(s)
    raise RpcError("Invalid position cursor.", "invalid_params")


def _parse_rfc3339(value):
    if not value or not isinstance(value, str):
        return 0
    s = value.strip()
    if not s:
        return 0
    if s.endswith("Z"):
        s = s[:-1] + "+00:00"
    try:
        return int(datetime.fromisoformat(s).timestamp())
    except ValueError:
        return 0


def _channel_routing(m, topics=True):
    """Additive routing metadata (chat_id, chat_kind, topic_id) for channel.receive; older hubs ignore these fields."""
    out = {}
    chat_id = str(m.get("chat") or "").strip()
    if chat_id:
        out["chat_id"] = chat_id
    raw_kind = str(m.get("chat_kind") or "").strip().lower()
    if raw_kind in DIRECT_KINDS:
        out["chat_kind"] = "direct"
        # A reply inside a direct chat's topic names that topic: the hub's per_chat_and_topic mode gives it a
        # conversation of its own, and the other modes keep every direct chat on the channel's target.
        root = _topic_root(m)
        if topics and root and m.get("in_topic"):
            out["topic_id"] = root
        return out
    if not topics:
        # agent_group_topics=False sends all requests to the channel's default target: keep chat_id,
        # suppress topic_id and group/topic classification so per_topic and per_group_and_topic do not split them.
        return out
    topic_id = ""
    # topic_id comes from real.normalize() (derived from anchor/root); thread_id is a defensive fallback.
    for key in ("topic_id", "thread_id", "root"):
        value = str(m.get(key) or "").strip()
        if value and value != "0":
            topic_id = value
            break
    if topic_id:
        out["chat_kind"] = "topic"
        out["topic_id"] = topic_id
    else:
        out["chat_kind"] = "group"
    return out


def _line(m):
    return "%s（%s）：%s" % (m["sender_name"] or "系统", local_time(m["at"]), m["text"])


def _inbox_line(m):
    names = dict.fromkeys(mention["label"] for mention in m["mentions"] if mention.get("label"))
    return ("提及：%s\n" % "、".join(names) if names else "") + _line(m)


def _message_line(m):
    """One larkx_messages line: prefixes message id and non-empty topic root/parent ids for reply_to."""
    msg_id = m.get("id") or ""
    root = m.get("root") or ""
    parent = m.get("parent") or ""
    meta = []
    if msg_id:
        meta.append("id=%s" % msg_id)
    if root and root != "0" and root != msg_id:
        meta.append("root=%s" % root)
    if parent and parent != "0" and parent != root and parent != msg_id:
        meta.append("parent=%s" % parent)
    line = _line(m)
    return "[%s] %s" % (" ".join(meta), line) if meta else line


def _thread_media(msg_id, media):
    out = {"kind": media.get("kind") or "file"}
    if media.get("key"):
        out["ref"] = media_ref(msg_id, media["key"])
    if media.get("name"):
        out["name"] = media["name"]
    return out


def _archive_message(m):
    out = {"id": m["id"], "position": str(m["position"]), "sender_id": m["sender"], "sender_name": m["sender_name"],
           "type": m["type"], "text": m["text"], "at": rfc3339(m["at"])}
    if m.get("sender_type") in ("user", "bot", "agent"):
        out["sender_type"] = m["sender_type"]
    if m["mine"]:
        out["mine"] = True
    elif m["sender"]:
        out["sender_handles"] = [{"kind": "lark", "value": m["sender"]}]
    if m.get("at_me"):
        out["mentioned"] = True
    if m.get("at_all"):
        out["mentioned_all"] = True
    refs = [media_ref(m["id"], x["key"]) for x in m["media"] if x.get("key")]
    if refs:
        out["media"] = refs
    return out
