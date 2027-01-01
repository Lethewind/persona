"""The connector: every connector.* method of the protocol (docs/connector-protocol.md), over a backend. It knows nothing of
LarkAgentX, so the whole of it runs against a fixture backend in the tests."""
import base64
import errno
import hashlib
import inspect
import json
import os
import queue
import re
import secrets
import socket
import sqlite3
import string
import threading
import time
import unicodedata

_REAL_SLEEP = time.sleep
from collections import namedtuple
from datetime import datetime, timedelta, timezone
from urllib.parse import quote
from zoneinfo import ZoneInfo

from . import calendar_card, feed, outbound, transport
from .agent_trusted import (
    AGENT_TRUSTED_SCOPE_ALL, AGENT_TRUSTED_SCOPE_DM, AGENT_TRUSTED_SCOPE_GROUP, AGENT_TRUSTED_WILDCARD_SENDER,
    BOT_SENDER_TYPES, classify_trusted_chat_kind, format_trusted_requester_context,
    match_trusted_prefix, trusted_scope_rank,
)
from .guest_pace import HOLD_NOTICE_REF, GuestPace
from .guest_rules import GuestRules
from .command_routes import CommandRoute
from .hooks import CHATTER_ID, command_request, delivery_id
from .mention_marks import with_accounts, without_marks
from .people_lookup import PeopleLookup
from .perspective import PerspectiveConfig, build_perspective_section
from .reaction_triggers import (
    REACTION_REQUEST_PREFIX, ChatKindConflict, ReactionTriggers, _plain, refuse_other_kind,
    resolve_consistent_chat_kind,
)
from .real import (
    PinPreparationError, HistoryUnreadableError, RateLimitedError, SendPreparationError,
    SendRejectedError, UploadError, AT_ALL_NAME, _post_blocks, mark_at_tags, mark_mentions, normalize_at_all_text,
    mention_excluded_spans, owner_reaction_keys, parse_markdown_rich_text,
)
from .render import HookConfigChanged
from .reply_delivery import (
    DELIVERY_CHAT, DELIVERY_THREAD, requests_chat_delivery, strip_direct_after_trigger, strip_leading_direct_marker,
)
from .routes import DIRECT_KINDS, Route, load_route_config, route_file_signature, routes_path
from .store import MAIN_STREAM, delivery_mentions, said_kind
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
REACTION_RETRY_BACKOFF = (30, 60, 120, 300)
REACTION_NON_RECOVERABLE_COOLDOWN = 30 * 60
REACTION_ERROR_LOG_WINDOW = 5 * 60
REACTION_NETWORK_ERRNOS = frozenset((errno.ECONNABORTED, errno.ECONNREFUSED, errno.ECONNRESET,
                                    errno.EHOSTDOWN, errno.EHOSTUNREACH, errno.ENETDOWN,
                                    errno.ENETRESET, errno.ENETUNREACH, errno.EPIPE, errno.ETIMEDOUT))
REACTION_KINDS = ("dm", "mention")  # conversations that can ask the user something; plain group topics never do
# The user's own reply handed to the hub as evidence, cut to this many characters.
OWNER_REPLY_MOST = 1000
# The newest message's text as last_text, cut to this length: the hub matches watch keywords in it; preview stays short.
LAST_TEXT_MOST = 4000
# An archive call reads this many messages at most, whatever the number of chats it asks for.
ARCHIVE_ROWS = 500
THREAD_MOST = 50
DOC_TITLES_MOST = 20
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
# Gaps closed per connection, direct chats first; what is left over is closed on the next one.
FEED_GAP_CHATS = 100
FEED_GROUPS_MOST = 20
FEED_GROUP_NAME_MOST = 100
FEED_GROUPS_REFRESH_MIN = 60
FEED_GROUPS_REFRESH_DEFAULT = 300
FEED_GROUPS_REFRESH_MAX = 3600
TAG_FEED_GROUP = "feed_group"
HISTORY_PAGE_DEFAULT = 50
HISTORY_PAGE_MOST = 200
HISTORY_CHATS_CACHE_SECONDS = 60
SNAPSHOT_CHATS_MOST = 20
# Knowledge-base calendar items (all kind events): busy occurrences from yesterday through 8 days ahead, and the
# latest occurrences from the 90 days behind that.
CALENDAR_EVENTS_BEHIND_HOURS = 24
CALENDAR_EVENTS_AHEAD_DAYS = 8
CALENDAR_EVENTS_MOST = 200
CALENDAR_MEETINGS_DAYS = 90
CALENDAR_MEETINGS_MOST = 30
_UNSAFE_KB_ID = re.compile(r"[^A-Za-z0-9._-]")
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
# A command hook's forward that Feishu confirmed without naming the new message's id.
HOOK_FORWARDED = "__larkx_forwarded__"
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
# Both reply settings share these limits. A short marker like "AI" would match too many ordinary requests.
AGENT_SUFFIX_MOST = 100
AGENT_SUFFIX_LEAST = 4
AGENT_EMPTY = "（只发了 %s：看上面的上下文和引用的消息，判断要做什么。）"
AGENT_TYPES = ("TEXT", "POST")
CHANNEL_IMAGE_MOST = 3 << 20
CHANNEL_IMAGES_MOST = 4
AGENT_FRESH_SECONDS = 600
# One hand-over gets a single 25 s deadline: from persisting the delivery through the direct POST, its response
# and the read-back wait. It stays below the hub's channel.send RPC limit (two minutes for a connector extension).
OUTBOUND_DEADLINE_SECONDS = 25
# The Hub's stable code for a call it never forwarded (docs/extensions/extensions.md "Invoking a registered endpoint").
EXTENSION_NOT_CALLED = "extension_not_called"
# Stored send result when an external sender confirmed delivery but gave no message id.
EXTERNAL_SEND_RESULT = "__larkx_external__"
# Short request summary handed to an external-delivery sender (one line, capped).
HOOK_SUMMARY_MOST = 200
AGENT_CONTEXT_MESSAGES = 20
MENTION_CONTEXT_MESSAGES = 50
MEMBERS_CACHE_SECONDS = 300
MEMBERS_CACHE_MOST = 256
_CATCH_STOP = object()


def _cache_put(cache, key, value, now, ttl, limit):
    """Store value under key while keeping cache bounded by limit, evicting expired entries first."""
    cache[key] = value
    if len(cache) <= limit:
        return
    expired = [k for k, entry in cache.items() if now - entry[0] >= ttl]
    for k in expired:
        cache.pop(k, None)
    while len(cache) > limit:
        oldest = min(cache, key=lambda k: cache[k][0])
        cache.pop(oldest, None)
# channel.receive's chat_members: a direct chat is the user and one other person; a group's or topic group's count
# comes from its chat info, read at most once per chat every MEMBERS_CACHE_SECONDS (_chat_member_count).
DIRECT_MEMBERS = 2
AGENT_RETRY_SECONDS = [2, 5, 15]
# The hub's code for a visitor's conversation it refused; its message is written for the visitor. Any other failure's
# text may name the owner's computers, so it is only logged.
GUEST_START_REFUSED = "guest_start_refused"
GUEST_BUSY = "guest_busy"
# Reactions the user's own request gets: "on it" as soon as it is handed to the hub, swapped for "done" once the
# answer is final or the supervised work behind a progress update settles. Feishu's own reaction keys.
REACT_ON_IT = "OnIt"
REACT_DONE = "DONE"
# A turn can end without a send callback. Match the hub's ten-minute visitor busy window.
GUEST_PROGRESS_SECONDS = 600
GUEST_PROGRESS_LIMIT = 1000
# The send key a hook delivery claims, once per message id: a message with one is a hook command, not an /agent.
HOOK_KEY = "hook:"
HOOK_REPLY_KEY = "hook-reply:"
# Canonical outbound preview limits (U1-V5): bodies past 8000 runes are cut with explicit metadata.
PREVIEW_MAX_RUNES = 8000
PREVIEW_EDIT_ORIGINAL_MAX_RUNES = 120
PREVIEW_QUOTE_MAX_RUNES = 200
# A card's files, by its action and args, from actions.describe to actions.do: what the user confirmed is what is sent.
CARD_SECONDS = 86400
CARD_MOST = 64
SIGNED_OUT_ERROR = "还没登录飞书"
SESSION_CHANGED_ERROR = "准备回复时飞书的登录变了，这条回复没有发出，请重试。"
# A reply on a route whose outbound hook came from a routes.json that has since changed and could not be reloaded.
ROUTES_CHANGED_ERROR = "routes.json 已修改但没能重新加载，这条回复没有发出；改好 routes.json 后重试。"
SIGN_IN_GUIDE = ["在连接器设置里打开「飞书（LarkAgentX）」，用飞书 App 扫码登录。"]
FORWARD_TARGETS_MOST = 5
SEND_SCHEMA = {
    "type": "object",
    "properties": {
        "chat": {"type": "string", "description": "The chat's id, from larkx_chats or an inbox item."},
        "text": {"type": "string", "description": "The message, plain text or Markdown. Write @name exactly as in mentions. May be left out when image or file is given."},
        "mentions": {"type": "array", "maxItems": 100, "description": "People or bots to really @; a plain @name without an entry here is ordinary text.",
                     "items": {"type": "object", "additionalProperties": False, "required": ["id", "name"],
                               "properties": {"id": {"type": "string", "description": "The person or bot numeric id from larkx_members or larkx_search."},
                                              "name": {"type": "string", "description": "The exact display name from larkx_members or larkx_search."}}}},
        "at_all": {"type": "boolean", "description": "Explicitly notify everyone in a group or topic group. Defaults to false. The literal text @所有人 or @All alone never notifies anyone. Cannot be used in a direct chat or with larkx_send_dm."},
        "reply_to": {"type": "string", "description": "A message's id (from larkx_messages), to answer in its topic; the picture and file go into the topic too."},
        "reply_in_thread": {"type": "boolean", "description": "With reply_to, true (the default when omitted) answers as a native topic reply; false sends a quoted reply in the main chat stream instead, and image and file follow the same placement."},
        "image": {"type": "string", "description": "Absolute path of a local picture on the hub's machine (PNG, JPEG, GIF, WebP or BMP, at most 10 MB), sent as its own Feishu image message after the text."},
        "file": {"type": "string", "description": "Absolute path of a local file on the hub's machine (at most 30 MB), sent as its own Feishu file message after the text and the picture."},
    },
    "required": ["chat"],
}
FORWARD_SCHEMA = {
    "type": "object",
    "properties": {
        "chat": {"type": "string", "description": "The source chat's id, from larkx_chats or an inbox item."},
        "message_id": {"type": "string", "description": "The id of the known message to forward, from larkx_messages."},
        "to": {"type": "array", "minItems": 1, "maxItems": FORWARD_TARGETS_MOST,
               "items": {"type": "string", "description": "A target chat's id, from larkx_chats."},
               "description": "The target chat ids from larkx_chats: 1 to 5 distinct chats."},
    },
    "required": ["chat", "message_id", "to"],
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
     "description": "Send a Feishu message to a chat as the user themself, not a bot. To really @ a person or bot, pass their id and exact name from larkx_members or larkx_search in mentions and write @name in text; @name alone is ordinary text. Set at_all=true only after the user explicitly asks to notify everyone in a group; it is forbidden in direct chats and adds or converts one @所有人 node. reply_to answers in that message's topic by default; pass reply_in_thread=false to send a quoted reply in the main chat stream instead. image and file send a local picture or file (absolute path) as messages of their own after the text. The user confirms the full text and each file's name, type and size on the phone first; nothing is uploaded before that."},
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
         "mentions": SEND_SCHEMA["properties"]["mentions"],
         "at_all": SEND_SCHEMA["properties"]["at_all"]},
         "required": ["chat", "message_id", "text"]}},
    {"name": "larkx_pin", "description": "Pin a known message in a Feishu chat after phone confirmation. System, recalled and deleted messages cannot be pinned.",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string", "description": "The chat id."},
         "message_id": {"type": "string", "description": "The id of the known message to pin."}},
         "required": ["chat", "message_id"]}},
    {"name": "larkx_unpin", "description": "Unpin a pinned message in a Feishu chat after phone confirmation.",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string", "description": "The chat id."},
         "message_id": {"type": "string", "description": "The id of the known message to unpin."}},
         "required": ["chat", "message_id"]}},
    {"name": "larkx_forward", "input_schema": FORWARD_SCHEMA,
     "description": "Forward a known Feishu message into 1 to 5 other known chats as the user themself, not a bot. The user confirms the source sender and excerpt and every target chat title on the phone first; nothing is forwarded before that."},
]
TOOLS = [
    {"name": "larkx_status", "description": "Say whether the user's Feishu account is signed in and its messages are being received.",
     "input_schema": {"type": "object", "properties": {}}},
    {"name": "larkx_chats", "description": "List known Feishu chats (synced from the feed and live traffic), newest first, with their ids, kinds and unread counts.",
     "input_schema": {"type": "object", "properties": {
         "limit": {"type": "integer", "minimum": 1, "maximum": 50},
         "query": {"type": "string", "description": "Only chats whose name contains this."},
         "unread_only": {"type": "boolean", "description": "Only chats that currently have unread messages."}}}},
    {"name": "larkx_messages", "description": "Read the latest messages of one Feishu chat, oldest first, with each message's id, non-empty topic root/parent ids (pass an id to larkx_send's reply_to to answer in that topic), recalled=true for recalled messages, and the signed-in user's own reaction keys (my_reactions=...) when present. ids returns specific messages of that chat (fetching missing ones from Feishu); unread returns only the chat's unread non-system messages; thread_reply_count adds replies=N to topic roots when known. For aggregate reaction counts or older messages' reactions use larkx_message_emotions; for message search use larkx_search_messages or kb_search.",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string"},
         "limit": {"type": "integer", "minimum": 1, "maximum": 50},
         "ids": {"type": "array", "items": {"type": "string"}, "minItems": 1, "maxItems": 50,
                 "description": "Specific message ids in this chat to return instead of the latest messages."},
         "unread": {"type": "boolean", "description": "Only the chat's unread non-system messages."},
         "thread_reply_count": {"type": "boolean", "description": "Add replies=N to topic roots when Feishu reports it."}},
         "required": ["chat"]}},
    {"name": "larkx_chat_info", "description": "Read one Feishu chat's name, kind, member count, mute state, unread count and last message position.",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string", "description": "The chat id, from larkx_chats or an inbox item."}},
         "required": ["chat"]}},
    {"name": "larkx_pinned", "description": "List a Feishu chat's pinned messages, newest first, with each message's id, sender, time and text.",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string", "description": "The chat id."},
         "limit": {"type": "integer", "minimum": 1, "maximum": 100, "description": "Maximum number of pins to return (default 20)."}},
         "required": ["chat"]}},
    {"name": "larkx_history", "description": "Read up to 50 older timeline positions in a known chat, oldest first. Pass the returned before cursor to continue.",
     "input_schema": {"type": "object", "properties": {
         "chat": {"type": "string"}, "before": {"type": "integer", "minimum": 1},
         "limit": {"type": "integer", "minimum": 1, "maximum": 50}}, "required": ["chat"]}},
    {"name": "larkx_context", "description": "Read messages before and after a specific message (or position) in a Feishu chat, backfilling missing positions from Feishu on demand, with each message's id, topic linkage, recalled=true for recalled messages, and the signed-in user's own reaction keys (my_reactions=...) when present.",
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
         "q": {"type": "string", "description": "Only members whose name contains this text (case-insensitive)."},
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
    {"name": "larkx_doc_titles", "description": "Get the titles of up to 20 Feishu cloud document or Wiki links in one batch; unknown or unreadable links are omitted.",
     "input_schema": {"type": "object", "properties": {
         "urls": {"type": "array", "items": {"type": "string"}, "minItems": 1, "maxItems": 20,
                  "description": "Full Feishu / Lark document or Wiki links."}},
         "required": ["urls"]}},
    {"name": "larkx_read_doc", "description": "Read the full body of a Feishu cloud document (docx, wiki pointing to docx/doc, or legacy docs) as clean Markdown with outline and permission flags.",
     "input_schema": {"type": "object", "properties": {
         "url": {"type": "string", "description": "Full Feishu / Lark document link (https://<tenant>.feishu.cn/docx/... or /wiki/... or /docs/...)."},
         "max_chars": {"type": "integer", "minimum": 500, "maximum": 40000, "description": "Maximum Markdown characters to return (default 12000)."}},
         "required": ["url"]}},
    {"name": "larkx_calendar_events", "description": "Read the calendar's events in a window, oldest first: id, title, start, end, all-day and the event's link. Defaults to the next 7 days.",
     "input_schema": {"type": "object", "properties": {
         "start": {"type": "string", "description": "Optional window start, YYYY-MM-DD or RFC3339 (default: now)."},
         "end": {"type": "string", "description": "Optional window end, YYYY-MM-DD or RFC3339 (default: start plus days)."},
         "days": {"type": "integer", "minimum": 1, "maximum": 90, "description": "How many days from start when end is not given (default 7)."},
         "limit": {"type": "integer", "minimum": 1, "maximum": 500}}}},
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


def _mentions(args, text, at_all=False):
    if not args.get("mentions") and not at_all:
        return []
    try:
        parse_markdown_rich_text(text, args.get("mentions") or [], at_all)
    except ValueError as e:
        raise RpcError(str(e), "invalid_params") from e
    return args.get("mentions") or []


def _reply_in_thread(args):
    """The explicit reply_in_thread boolean from a send action, or None when it was omitted."""
    if "reply_in_thread" not in args:
        return None
    value = args["reply_in_thread"]
    if type(value) is not bool:
        raise RpcError("reply_in_thread 要是 true 或 false", "invalid_params")
    return value


def _at_all_arg(args):
    value = args.get("at_all", False)
    if type(value) is not bool:
        raise RpcError("at_all 必须是布尔值（true 或 false）。", "invalid_params")
    return value


def _action_text(args, text):
    at_all = _at_all_arg(args)
    try:
        return normalize_at_all_text(text, at_all), at_all
    except (TypeError, ValueError) as e:
        raise RpcError(str(e), "invalid_params") from e


AT_ALL_CONFIRM_LINE = ("📣 提醒：@所有人（全体成员都会收到强提醒） / "
                       "Notify everyone (all members) / 全員に通知（メンバー全員に強い通知が届きます）\n")


def rfc3339(at):
    return datetime.fromtimestamp(at, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def local_time(at):
    return datetime.fromtimestamp(at).strftime("%m-%d %H:%M")


def normalize_timezone(value):
    """The hub's time zone (canonical timezone name from `hub.timezone`), or None to use local time when absent or unknown."""
    if not isinstance(value, str):
        return None
    name = value.strip()
    if not name:
        return None
    try:
        return ZoneInfo(name)
    except (KeyError, ValueError, OSError):
        return None


def _parse_when(value, tz=None):
    """A tool's date: a day (YYYY-MM-DD, the day's start in the hub's time zone) or a full time (RFC3339)."""
    text = str(value).strip()
    if not text:
        return None
    normalized = text[:-1] + "+00:00" if text.endswith(("Z", "z")) else text
    try:
        when = datetime.fromisoformat(normalized)
        if when.tzinfo is not None:
            return when
    except ValueError:
        pass
    try:
        day = datetime.strptime(text, "%Y-%m-%d")
    except ValueError:
        return None
    return day.replace(tzinfo=tz) if tz is not None else day.astimezone()


def _when_label(at, all_day, tz=None):
    """An event's time as a reader says it: the day for an all-day event, the hub's local time otherwise."""
    if at <= 0:
        return ""
    when = datetime.fromtimestamp(at, tz) if tz is not None else datetime.fromtimestamp(at).astimezone()
    if all_day:
        return when.strftime("%Y-%m-%d")
    label = when.isoformat(timespec="seconds")
    return label[:-6] + "Z" if label.endswith("+00:00") else label


def _kb_id(value):
    """An id as the knowledge base's file names hold it (the hub's SafeID)."""
    text = _UNSAFE_KB_ID.sub("_", str(value or "")).strip("._")
    return text[:120]


def _calendar_item(kind, ev):
    """One calendar instance as the knowledge base's item: the instance's start and end, and its calendar as where."""
    item = {
        "kind": kind,
        "id": _kb_id(ev.get("id")),
        "title": str(ev.get("title") or "").strip(),
    }
    url = str(ev.get("url") or "").strip()
    if url:
        item["url"] = url
    where = str(ev.get("calendar") or "").strip()
    if where:
        item["where"] = where
    start = _parse_int(ev.get("start"))
    end = _parse_int(ev.get("end"))
    if start > 0:
        item["at"] = rfc3339(start)
        if end > start:
            item["end_at"] = rfc3339(end)
    return item


SUPPORTED_LOCALES = ("zh-Hans", "en", "ja")
DEFAULT_LOCALE = "zh-Hans"


def normalize_locale(value):
    """The user's hub language (hub.locale); absent or unknown values keep DEFAULT_LOCALE."""
    if isinstance(value, str) and value in SUPPORTED_LOCALES:
        return value
    return DEFAULT_LOCALE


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


def _reaction_status(error):
    """Read a useful HTTP status from common client error shapes without importing its optional dependency."""
    seen = set()
    current = error
    while current is not None and id(current) not in seen:
        seen.add(id(current))
        for source in (current, getattr(current, "response", None)):
            if source is None:
                continue
            for name in ("status_code", "status", "code"):
                value = getattr(source, name, None)
                if isinstance(value, bool) or callable(value):
                    continue
                try:
                    value = int(value)
                except (TypeError, ValueError):
                    continue
                if 100 <= value <= 599:
                    return value
        current = getattr(current, "__cause__", None) or getattr(current, "__context__", None)
    return None


def _reaction_error_kind(error, expired_type=None):
    status = _reaction_status(error)
    if status == 429 or (status is not None and status >= 500):
        return status, "recoverable"
    if status in (401, 403):
        return status, "auth"
    if status is not None and 400 <= status < 500:
        return status, "non-recoverable"
    seen = set()
    current = error
    recoverable = False
    while current is not None and id(current) not in seen:
        seen.add(id(current))
        if expired_type is not None and isinstance(current, expired_type):
            return status, "auth"
        mro_names = [cls.__name__.lower() for cls in type(current).__mro__]
        if any(name == "authexpired" for name in mro_names):
            return status, "auth"
        if isinstance(current, (TimeoutError, socket.timeout, socket.gaierror, ConnectionError)):
            recoverable = True
        elif isinstance(current, OSError) and current.errno in REACTION_NETWORK_ERRNOS:
            recoverable = True
        elif any(
            word in name
            for name in mro_names
            for word in ("timeout", "connectionerror", "connecterror", "networkerror", "ratelimitederror", "ratelimiterror")
        ):
            recoverable = True
        current = getattr(current, "__cause__", None) or getattr(current, "__context__", None)
    if recoverable:
        return status, "recoverable"
    return status, "unknown"


def media_ref(msg_id, key):
    return "m:%s:%s" % (msg_id, key)


MIME_TYPE = re.compile(r"^[a-z0-9][a-z0-9!#$&^_.+-]{0,126}/[a-z0-9][a-z0-9!#$&^_.+-]{0,126}$")
GENERIC_MIME_TYPES = frozenset(("application/octet-stream", "binary/octet-stream"))


def mime_type(value):
    """A syntactically valid MIME type without parameters or uppercase, or "" when value is not one."""
    if not isinstance(value, str):
        return ""
    token = value.split(";", 1)[0].strip().lower()
    return token if MIME_TYPE.fullmatch(token) else ""


def _looks_like_bmp(data):
    """Whether the bytes begin with a plausible BMP file header, not just the two letters that spell "BM"."""
    if len(data) < 26 or not data.startswith(b"BM") or data[6:10] != b"\x00\x00\x00\x00":
        return False
    header = int.from_bytes(data[14:18], "little")
    if header == 12:
        return int.from_bytes(data[18:22], "little") != 0
    if header not in (40, 52, 56, 64, 108, 124):
        return False
    width = int.from_bytes(data[18:22], "little", signed=True)
    height = int.from_bytes(data[22:26], "little", signed=True)
    return width != 0 and height != 0


def sniff_media_mime(data):
    """A MIME type read from the downloaded bytes, or "" when they are not a type we know."""
    if data.startswith(b"\x89PNG\r\n\x1a\n"):
        return "image/png"
    if data.startswith(b"\xff\xd8\xff"):
        return "image/jpeg"
    if data.startswith((b"GIF87a", b"GIF89a")):
        return "image/gif"
    if len(data) >= 12 and data[:4] == b"RIFF" and data[8:12] == b"WEBP":
        return "image/webp"
    if _looks_like_bmp(data):
        return "image/bmp"
    if data.startswith(b"%PDF-"):
        return "application/pdf"
    if data.startswith(b"OggS"):
        return "audio/ogg"
    if data.startswith((b"ID3", b"\xff\xfb", b"\xff\xf3", b"\xff\xf2")):
        return "audio/mpeg"
    if data.startswith(b"RIFF") and data[8:12] == b"WAVE":
        return "audio/wav"
    if data.startswith(b"#!AMR"):
        return "audio/amr"
    if data.startswith(b"\x1aE\xdf\xa3"):
        return "video/webm"
    if len(data) >= 12 and data[4:8] == b"ftyp":
        brand = data[8:12]
        if brand == b"qt  ":
            return "video/quicktime"
        if brand in (b"heic", b"heif", b"heix", b"hevc", b"hevx", b"mif1", b"msf1"):
            return "image/heic"
        if brand == b"avif":
            return "image/avif"
        if brand in (b"M4A ", b"M4B ", b"M4P "):
            return "audio/mp4"
        return "video/mp4"
    if data.startswith(b"PK\x03\x04"):
        return "application/zip"
    return ""


def media_mime(kind, data, hint="", fallback=""):
    """Serves downloaded media with a sensible MIME type: a specific valid hint first (message metadata, then the
    download header), then bytes sniffed when they are a known format, then a kind default. Generic binary types and
    malformed values never reach the Content-Type header."""
    for value in (hint, fallback):
        mime = mime_type(value)
        if mime and mime not in GENERIC_MIME_TYPES:
            return mime
    sniffed = sniff_media_mime(data)
    if sniffed:
        return sniffed
    default = {"voice": "audio/ogg", "audio": "audio/ogg", "video": "video/mp4"}.get(kind or "", "")
    return mime_type(default) or "application/octet-stream"


def _reply_suffix(value, fallback):
    # Trim again after truncation so the marker still matches an echo with trailing whitespace removed.
    suffix = (value or "").strip()[:AGENT_SUFFIX_MOST].rstrip()
    return suffix if len(suffix) >= AGENT_SUFFIX_LEAST else fallback


def _append_reply_suffix(raw, suffix):
    """Appends suffix once on a trailing line, deduplicating any trailing standalone suffix lines already present."""
    raw = (raw or "").rstrip()
    suffix = (suffix or "").strip()
    if not suffix:
        return raw
    if not raw:
        return "\n\n" + suffix
    lines = raw.splitlines()
    stripped_any = False
    while lines and lines[-1].strip() == suffix:
        lines.pop()
        stripped_any = True
        while lines and not lines[-1].strip():
            lines.pop()
    if stripped_any:
        body = "\n".join(lines).rstrip()
        return (body + "\n\n" + suffix) if body else suffix
    return raw + "\n\n" + suffix


# Who asked for an answer: the account, which of its sign-ins it was, and the backend of that sign-in.
Session = namedtuple("Session", "account generation backend")

# Where an answer goes (the message it is under, and whether that is in a topic) and what is known of the chat:
# topic_group None when Feishu does not say, said_kind what it calls the chat. offered: a sender may be told.
Place = namedtuple("Place", "target in_thread topic_group said_kind open_chat_id offered", defaults=(None, "", "", False))


class SessionOver(RpcError):
    """The session that asked for an answer is over, or Feishu does not accept its sign-in any more. Nobody sends that
    answer: its claim is given up, and it can be asked for once more. No fallback for a failed lookup may swallow it."""

    def __init__(self, message):
        super().__init__(message, CANNOT_SEND)


class Connector:
    def __init__(self, backend, store, hub, rules="", suffix="", prefix="", retention_days=KEEP_DAYS, command_threads=(),
                 trusted_rules=(), *, guest_suffix="", tz=None, locale=DEFAULT_LOCALE, hub_url="", hub_token=""):
        self.backend = backend
        # The user's time zone from the hub (`hub.timezone`); None keeps local time for date-only calendar input and
        # displayed event times.
        self.tz = normalize_timezone(tz)
        # The user's language from hub.locale at startup; localized human-facing copy (messaging notices) follows it.
        self.locale = normalize_locale(locale)
        # The user's own triage rules (setting triage_rules): handed over with every inbox item, the hub uses them
        # instead of its global ones. The hub reads at most 4000 characters.
        self.rules = (rules or "").strip()[:4000]
        # The trigger prefix (setting agent_prefix). Blank or invalid values keep AGENT_PREFIX so ordinary messages
        # cannot accidentally trigger an agent reply.
        self.prefix = normalize_agent_prefix(prefix)
        self.command_threads = command_threads
        self.trusted_rules = tuple(trusted_rules or ())
        self.routes = {}
        self.chat_filters = {}
        self._sending = set()
        # Un-ID'd forwarded echoes kept until their live copy arrives (or expires), so echoed commands never loop.
        self._pending_forward_echoes = []
        # The hub API entry and this run's extension token (initialize.hub): the only way to reach a registered
        # invoke_http endpoint. The token's scope list is empty; the hub authorizes the exact registered path.
        self.hub_url = (hub_url or "").rstrip("/")
        self.hub_token = hub_token or ""
        # The extensions registered at the exported outbound_sender point with their invoke_path, in registry order.
        # larkx hands an answer over only when exactly one is present.
        self._outbound_target_items = []
        # The one wait for each handed-over ref in this process, ended by the POST response or a read-back. Every
        # delivery state change happens under the lock.
        self._outbound_waits = {}
        self._outbound_lock = threading.RLock()
        self.retention_days = normalize_retention_days(retention_days)
        self.inbox_triage_chats = frozenset()
        self.inbox_triage_feed_groups = ()
        self.inbox_triage_feed_groups_refresh_seconds = FEED_GROUPS_REFRESH_DEFAULT
        self.inbox_exclude_chats = frozenset()
        self.inbox_chat_hints = []
        self.reaction_trigger_hints = []
        self.inbox_exclude_direct_chats = False
        self.auto_react_enabled = False
        self.auto_react_emoji = "OK"
        # Whether the messaging API exposes the retained body of a recalled message (setting keep_recalled_messages).
        self.keep_recalled_messages = False
        self.suffix = _reply_suffix(suffix, AGENT_SUFFIX)
        self.guest_suffix = _reply_suffix(guest_suffix, self.suffix)
        # A fresh message from the signed-in user with a real AT element for that same account is also a request.
        self.mention = True
        # Non-owner direct-chat requests are off by default. These lists only avoid reporting obviously inadmissible
        # messages; the hub still owns guest policy and must reject a sender or chat that is not currently allowed.
        self.guest_rules = GuestRules({})
        self.guest_dm_progress = False
        self._guest_pending = {}  # request -> (account, generation, expiry timer or None while held)
        self._guest_markers = {}  # recent progress reactions to exclude from owner takeover probes
        self.guest_dm_enabled = False
        self.guest_dm_allowed_senders = frozenset()
        self.guest_dm_allowed_chats = frozenset()
        self.guest_dm_plain = False
        self.guest_group_scope = "allowlist"
        self.guest_groups = frozenset()
        self.guest_excluded_groups = frozenset()
        self.guest_topic_filter = False
        # Holds visitor requests back while the owner may still answer (setting guest_reply_delay_seconds). None, the
        # default, hands each one over as it comes in.
        self.guest_pace = None
        self._guest_pacing = False
        # The user's own reactions that hand a message to the assistant (setting reaction_triggers). None, the default,
        # leaves the connection's reaction frames unread.
        self.reaction_triggers = None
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
        self.bot_mention_wake = False
        self._bot_identity_cache = {}
        self._paired_bot_cache = (-1, 0.0, "")
        # Opt-in Owner Perspective guidance (disabled by default; zero change when off).
        self.perspective = PerspectiveConfig()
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
        self._next_doc_request = 0.0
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
        self._open_chat_ids = {}
        self._routes_stat = None
        self._routes_stat_ready = False
        self._routes_rejected = None
        self._routes_lock = threading.Lock()
        # Group member/bot roster cache, keyed by chat id: (fetched_at, fetched_limit, list[member]).
        # Cleared on sign-in and sign-out; _account_gen prevents an in-flight fetch from repopulating after account change.
        self._members_cache = {}
        # Group member counts for chat_members, keyed by chat id: (fetched_at, count), count 0 when unknown. Cleared
        # with the roster cache and guarded by the same _account_gen.
        self._member_counts = {}
        self._account_gen = 0
        # Wall time of the current sign-in (set in _begin). The long connection can reconnect without _begin, so a
        # command sent during a disconnect window still counts as new for the catch-up path.
        self._signed_in_at = 0.0
        self._reaction_failure = None
        self._unpushed_backoff = {}
        self._recent_history = {}
        self._unreachable = False
        self._last_event = 0.0
        self._last_sync = 0.0
        self._last_prune = 0.0
        self._started_at = 0.0
        self._prune_lock = threading.Lock()
        self._mute_lock = threading.Lock()
        self._settle_lock = threading.Lock()
        self._feed_group_lock = threading.Lock()
        self._feed_group_state = _empty_feed_group_state()
        self._archived_seq = _parse_int(store.get_meta(META_ARCHIVE_SEQ))
        self._last_archive_at = _parse_float(store.get_meta(META_ARCHIVE_AT))
        self._meta_archive_seq = self._archived_seq
        self._meta_archive_at = self._last_archive_at
        self._stop = threading.Event()
        self._close_event = threading.Event()
        self._catch_stop = threading.Event()
        self._catch_queue = queue.Queue()
        self._catch_pending = False
        self._catch_pending_gen = None
        self._worker_lock = threading.Lock()
        self._workers = set()
        self._closed = False
        self._drain_cond = threading.Condition()
        self._draining = False
        self._in_flight_handovers = set()
        self._deferred_pending_recovery = False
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
        self.channel_methods = {"send": self.channel_send, "typing": self.channel_typing, "edit": self.channel_edit}
        self._people_lookup = PeopleLookup(self)
        self.people_lookup_methods = {
            "resolve": self._people_lookup.resolve,
            "card": self._people_lookup.card,
        }

    def forward_message(self, message_id, target_chat_id, *, thread_id=None, cid=None):
        """Forward one existing message through the backend's native single-message operation."""
        return self.backend.forward_message(message_id, target_chat_id, thread_id=thread_id, cid=cid)

    def configure_guest_pace(self, delay, cooldown, debounce, idle_hours, question_chars):
        """Turns pacing on; called before start, and only with a delay."""
        self.guest_pace = GuestPace(self, delay, cooldown, debounce, idle_hours, question_chars)
        self.store.index_sent_messages()

    def configure_reaction_triggers(self, rules):
        """Turns reaction triggers on; called before start, and only with a rule."""
        self.reaction_triggers = ReactionTriggers(self, rules)

    def guest_watch_ready(self):
        """Whether Feishu can be asked about the owner at all. The long connection need not be up: what it did not push
        is looked up before anything is handed over."""
        with self._lock:
            return self._signed_in

    def start(self):
        """Gets the program going behind the handshake: the hub does not wait for the dependencies or the sign-in."""
        if self.guest_pace is None:
            self.store.clear_guest_pace()  # turned off: nothing an earlier run left waiting is answered later
        self.store.prune_pending_agent_handovers(time.time() - AGENT_FRESH_SECONDS)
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
        with self._lock:
            self._reaction_failure = None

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
            self._open_chat_ids = {}
            self._account_gen += 1
            generation = self._account_gen
            self._signed_in_at = time.time()
            self._bot_identity_cache.clear()
            self._paired_bot_cache = (-1, 0.0, "")
            self._reaction_failure = None
            self._feed_group_state = _empty_feed_group_state()
        self._clear_guest_progress()
        if self.messaging and not self.store.get_meta("messaging_owner"):
            self.store.set_meta("messaging_owner", self._account_id)
        self._stop.set()
        self._stop = threading.Event()
        stop = self._stop
        self._linked.clear()
        self._dirty.set()
        if self.guest_pace is not None:
            self.guest_pace.resume(account["id"], generation=generation)
            self._start_guest_pace()
        if self.reaction_triggers is not None:
            self.reaction_triggers.begin()
        self._recover_pending_agent_handovers(account["id"], generation)
        if not self._closed:
            threading.Thread(
                target=self._listen, args=(stop, generation), name="larkx-listen", daemon=True,
            ).start()
            if self.inbox_triage_feed_groups:
                self._start_worker(
                    lambda: self._feed_group_refresh_loop(stop, generation),
                    "larkx-feed-groups",
                )
        self._linked.wait(LINK_WAIT_SECONDS)

    def drain(self, params):
        """Handle the extension protocol `drain` method (drain / status / resume).

        While draining, new /agent triggers are paused and in-flight `_hand_over` tasks are waited on up to
        timeout_ms. `resume` clears the drain pause and replays any deferred pending handovers.
        """
        params = params if isinstance(params, dict) else {}
        action = params.get("action") or "drain"
        if action not in ("drain", "status", "resume"):
            raise RpcError("invalid drain action: %r" % (action,), "invalid_params")
        raw_timeout = params.get("timeout_ms") or 0
        try:
            timeout_ms = max(0, int(raw_timeout))
        except (TypeError, ValueError) as error:
            raise RpcError("invalid timeout_ms", "invalid_params") from error
        resume_session = None
        with self._drain_cond:
            if action == "drain":
                self._draining = True
                if timeout_ms > 0 and self._in_flight_handovers:
                    deadline = time.monotonic() + (timeout_ms / 1000.0)
                    while self._draining and self._in_flight_handovers:
                        remaining = deadline - time.monotonic()
                        if remaining <= 0:
                            break
                        self._drain_cond.wait(remaining)
            elif action == "resume":
                self._draining = False
                self._drain_cond.notify_all()
                if self._deferred_pending_recovery:
                    self._deferred_pending_recovery = False
                    resume_session = True
            active = len(self._in_flight_handovers)
            draining = self._draining
        if resume_session:
            with self._lock:
                account = self._account_id if self._signed_in else ""
                generation = self._account_gen if self._signed_in else None
            if account and generation is not None:
                self._recover_pending_agent_handovers(account, generation)
        detail = ""
        if active:
            detail = "%d /agent handover(s) in flight" % active
        elif draining:
            detail = "drained"
        return {
            "drained": draining and active == 0,
            "resumed": action == "resume",
            "safe_to_cutover": active == 0,
            "committing": active > 0,
            "detail": detail,
        }

    def _is_draining(self):
        with self._drain_cond:
            return self._draining

    def _begin_in_flight_handover(self, msg_id, *, defer_if_draining=False):
        """Atomically register an in-flight /agent handover or defer it if draining.

        Returns (state, key) where state is:
        - "started": key is registered in `_in_flight_handovers` and caller must call `_end_in_flight_handover(key)`.
        - "deferred": connector is currently draining; `_deferred_pending_recovery` is set while holding `_drain_cond`
          so a concurrent `drain(action="resume")` cannot miss the deferred row, and nothing is added to
          `_in_flight_handovers` so the active drain can finish immediately.
        - "rejected": connector is closed, draining without deferral, or this message id is already in flight.
        """
        key = str(msg_id or "") or ("anon:%d" % time.monotonic_ns())
        with self._drain_cond:
            if self._draining:
                if defer_if_draining:
                    self._deferred_pending_recovery = True
                    return "deferred", ""
                return "rejected", ""
            if self._closed or key in self._in_flight_handovers:
                return "rejected", ""
            self._in_flight_handovers.add(key)
            return "started", key

    def _end_in_flight_handover(self, key):
        if not key:
            return
        with self._drain_cond:
            self._in_flight_handovers.discard(key)
            if not self._in_flight_handovers:
                self._drain_cond.notify_all()

    def _spawn_hand_over(self, m, request, *, trigger=None, custom_thread="", ack="", fields=None,
                         include_context=True, trusted_scope="", command_reply_in_thread=None,
                         generation=None, account=None, pending_id="", defer_if_draining=False):
        state, key = self._begin_in_flight_handover(pending_id or m.get("id"), defer_if_draining=defer_if_draining)
        if state != "started":
            return state

        def work():
            try:
                self._hand_over(
                    m, request, trigger=trigger, custom_thread=custom_thread, ack=ack,
                    fields=fields, include_context=include_context, trusted_scope=trusted_scope,
                    command_reply_in_thread=command_reply_in_thread,
                    generation=generation, account=account, pending_id=pending_id,
                )
            finally:
                with self._worker_lock:
                    self._workers.discard(threading.current_thread())
                self._end_in_flight_handover(key)

        with self._worker_lock:
            if self._closed:
                self._end_in_flight_handover(key)
                return "rejected"
            thread = threading.Thread(target=work, name="larkx-agent-handover", daemon=True)
            self._workers.add(thread)
            try:
                thread.start()
                return "started"
            except Exception:
                self._workers.discard(thread)
        self._end_in_flight_handover(key)
        self._log("starting /agent handover thread failed")
        return "rejected"

    def _recover_pending_agent_handovers(self, account, generation):
        """Replay still-fresh persisted /agent handovers that were interrupted by a prior restart."""
        if not account or self._closed:
            return
        cutoff = time.time() - AGENT_FRESH_SECONDS
        try:
            self.store.prune_pending_agent_handovers(cutoff)
            rows = self.store.pending_agent_handovers(account, cutoff)
        except sqlite3.Error as error:
            self._log("loading pending /agent handovers failed: %s" % type(error).__name__)
            return
        if not rows:
            return
        with self._drain_cond:
            if self._draining:
                self._deferred_pending_recovery = True
                return
        for row in rows:
            if self._closed or not self._generation_active(generation, account):
                return
            payload = row["payload"]
            m = payload.get("m")
            msg_id = row["id"]
            if not isinstance(m, dict) or not m.get("id") or not m.get("chat"):
                self.store.delete_pending_agent_handover(msg_id)
                continue
            if time.time() - float(row.get("created_at") or 0) > AGENT_FRESH_SECONDS:
                self.store.delete_pending_agent_handover(msg_id)
                continue
            stored = self.store.message(msg_id)
            if stored is not None and (stored.get("recalled") or stored.get("deleted")):
                self.store.delete_pending_agent_handover(msg_id)
                continue
            outcome = self._spawn_hand_over(
                m,
                payload.get("request") or "",
                trigger=payload.get("trigger") or None,
                custom_thread=payload.get("custom_thread") or "",
                ack=payload.get("ack") or "",
                fields=payload.get("fields") if isinstance(payload.get("fields"), dict) else None,
                include_context=payload.get("include_context", True) is not False,
                trusted_scope=payload.get("trusted_scope") or "",
                command_reply_in_thread=payload.get("command_reply_in_thread"),
                generation=generation,
                account=account,
                pending_id=msg_id,
                defer_if_draining=True,
            )
            if outcome == "deferred":
                return

    def _generation_active(self, generation, account=None):
        if generation is None and account is None:
            return True
        with self._lock:
            return self._session_is(generation, account)

    def _session_is(self, generation, account=None):
        """_generation_active for a caller that holds _lock: signing in, signing out and an expiry need it too, so the
        session stays what it is until the caller lets go."""
        if generation is not None and not (self._signed_in and self._account_gen == generation):
            return False
        return account is None or self._account_id == account

    def _account_of(self, generation):
        """The account signed in as generation, or "" once that session is over."""
        with self._lock:
            return self._account_id if self._signed_in and self._account_gen == generation else ""

    def _listen(self, stop, generation=None):
        thread = threading.current_thread()
        with self._worker_lock:
            if self._closed:
                return
            self._workers.add(thread)
        try:
            def on_live(m):
                self._on_live(m, generation=generation)

            def on_link(state):
                self._on_link(state, generation=generation)

            if self.reaction_triggers is None:
                self.backend.listen(on_live, on_link, stop)
            else:
                self.backend.listen(on_live, on_link, stop,
                                    on_reaction=lambda event: self.reaction_triggers.pushed(event, generation))
        finally:
            with self._worker_lock:
                self._workers.discard(threading.current_thread())

    def _start_guest_pace(self):
        """Starts the pacing thread once; close waits for it like for every other worker."""
        def work():
            try:
                self.guest_pace.run()
            finally:
                with self._worker_lock:
                    self._workers.discard(threading.current_thread())

        with self._worker_lock:
            if self._closed or self._guest_pacing:
                return
            self._guest_pacing = True
            thread = threading.Thread(target=work, name="larkx-guest-pace", daemon=True)
            self._workers.add(thread)
            thread.start()

    def _start_worker(self, target, name):
        """Runs target on a thread that close waits for. False when it could not start, or the program is closing."""
        def work():
            try:
                target()
            finally:
                with self._worker_lock:
                    self._workers.discard(threading.current_thread())

        with self._worker_lock:
            if self._closed:
                return False
            thread = threading.Thread(target=work, name=name, daemon=True)
            self._workers.add(thread)
            try:
                thread.start()
                return True
            except Exception:  # the system has no thread to give
                self._workers.discard(thread)
        self._log("starting %s failed" % name)
        return False

    def close(self):
        """Stop receiving and wait for history writes before closing the store; safe to call more than once."""
        if self.guest_pace is not None:
            self.guest_pace.close()
        with self._worker_lock:
            self._closed = True
            self._stop.set()
            self._close_event.set()
            self._dirty.set()
            self._catch_stop.set()
            self._catch_queue.put(_CATCH_STOP)
        self._clear_guest_progress()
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

    def _on_live(self, m, generation=None):
        """A message pushed on the long connection: kept like any other, the user's own hook command goes to their
        hook, and their own /agent to the assistant. Fetched history never does either (catch_up calls on_message), so
        a restart handles nothing twice."""
        with self._lock:
            if generation is not None:
                if not self._signed_in or self._account_gen != generation:
                    return
                me = self._account_id
            else:
                if self._signed_in:
                    generation = self._account_gen
                me = self._account_id
        prior_chat = self.store.chat(m["chat"]) if m.get("chat") else None
        if self.on_message(m):
            if not self._generation_active(generation, me):
                return
            if m.get("type") != "SYSTEM":
                pos = int(m.get("position") or 0)
                if me and m.get("sender") == me:
                    self.store.mark_chat_read(m["chat"], pos)
                elif pos > 0:
                    self.store.record_incoming_unread(m["chat"], pos)
                    if not self._guarded_guest(m) and not self._progress_command(m, me):
                        self._maybe_auto_react(m, generation=generation)
            if not self._queue_bot_mention(m, prior_chat, generation=generation, account=me):
                self._dispatch_live_request(m, prior_chat, generation=generation, account=me)

    def _dispatch_live_request(self, m, prior_chat, *, generation=None, account=None):
        if not self._maybe_hook(m, generation=generation, account=account):
            if not self._maybe_agent(m, prior_chat=prior_chat, generation=generation, account=account):
                self._maybe_guest_dm(m, prior_chat, generation=generation, account=account)

    def _queue_bot_mention(self, m, prior_chat, *, generation=None, account=None):
        hooks = self.hooks
        if not (self.bot_mention_wake or (hooks and hooks.mention_targets)):
            return False
        if not self._generation_active(generation, account):
            return False
        me = self._own_fresh(m)
        if account and me != account:
            return False
        if (not me or not m.get("id") or m.get("chat_kind") != "group" or m.get("chat_kind_unknown")
                or m.get("history_only") or m.get("deleted") or m.get("recalled") or m.get("at_all")
                or m.get("sender_type") == "bot"):
            return False
        ids = dict.fromkeys(str(x.get("id") or "") for x in m.get("mentions") or [] if isinstance(x, dict))
        ids = [uid for uid in ids if uid != me and CHATTER_ID.fullmatch(uid)]
        if not ids or self._is_outgoing(m):
            return False
        with self._lock:
            gen = self._account_gen
        worker = threading.Thread(target=self._bot_mention_worker, args=(m, me, gen, ids, prior_chat),
                                  name="larkx-bot-mention", daemon=True)
        with self._worker_lock:
            if not self._closed:
                self._workers.add(worker)
                worker.start()
        return True

    def _bot_mention_worker(self, m, me, gen, ids, prior_chat):
        try:
            with self._session_lock:
                if self._closed or not self._generation_active(gen, me):
                    return
                if not self._handle_bot_mention(m, me, gen, ids):
                    self._dispatch_live_request(m, prior_chat, generation=gen, account=me)
        except Exception as error:
            self._log("bot mention failed: %s" % type(error).__name__)
        finally:
            with self._worker_lock:
                self._workers.discard(threading.current_thread())

    def _bot_mention_identities(self, ids, gen):
        now = time.monotonic()
        self._bot_identity_cache = {uid: entry for uid, entry in self._bot_identity_cache.items()
                                    if entry[0] == gen and entry[1] > now}
        missing = [uid for uid in ids if uid not in self._bot_identity_cache]
        try:
            found = self.backend.bot_identities(missing) if missing else {}
        except Exception:
            return {}
        self._bot_identity_cache.update({uid: (gen, now + 60, found.get(uid)) for uid in missing})
        matches = {uid: self._bot_identity_cache[uid][2] for uid in ids if self._bot_identity_cache[uid][2] is not None}
        if len(self._bot_identity_cache) > 512:
            self._bot_identity_cache.clear()
        return matches

    def _paired_bot(self, gen):
        now = time.monotonic()
        cached_gen, until, app = self._paired_bot_cache
        if gen == cached_gen and until > now:
            return app
        try:
            app = (self.hub.call("channel.feishu_bot_identity", {"contribution": ID}) or {}).get("app_id") or ""
        except Exception:
            app = ""
        self._paired_bot_cache = (gen, now + 15, app)
        return app

    def _handle_bot_mention(self, m, me, gen, ids):
        if not self._generation_active(gen, me):
            return True
        bots = self._bot_mention_identities(ids, gen)
        if not bots:
            return False
        hooks = self.hooks
        targets = hooks.mention_targets if hooks else {}
        paired = self._paired_bot(gen) if self.bot_mention_wake else ""
        deliveries, wake = {}, None
        for bot, app in bots.items():
            raw = mention_request(m.get("text") or "", m["mentions"], bot)
            if not raw:
                continue
            question = _command_texts_for(m.get("type"), raw)[-1].strip()
            for prefix in ("/read", "/读群"):
                rest = command_request(question, prefix)
                if rest is not None:
                    question = rest
                    break
            if not question:
                continue
            for target in (app, bot):
                if target in targets:
                    deliveries.setdefault((bot, targets[target]), (target, app, question))
            if paired and app == paired and wake is None:
                wake = (bot, app, question)
        if not wake and not deliveries:
            return False
        claimed, _ = self.store.claim_send("bot-mention:" + m["id"])
        if not claimed:
            return True
        if not self._generation_active(gen, me):
            return True
        try:
            group = self.backend.bot_chat(m["chat"])
        except Exception as error:
            group = {}
            self._log("bot mention: chat_lookup_failed err=%s" % type(error).__name__)
        open_chat = group.get("open_chat_id", "")
        self._log("bot mention: matched wake=%s has_group=%s has_open_chat=%s" %
                  (bool(wake), bool(group), bool(open_chat)))
        for (bot, url), (target, app, question) in deliveries.items():
            if not self._generation_active(gen, me):
                return True
            payload = self._hook_payload(m, hooks, "", question, m.get("text") or "")
            payload.pop("command")
            payload.update(delivery_id=delivery_id("mention|" + m["id"] + "|" + bot + "|" + target),
                           trigger="mention", question=question, open_chat_id=open_chat, sender=me,
                           bot={"chatter_id": bot, "app_id": app})
            hooks.dispatch_mention(payload, url)
        if wake and (not group or group.get("kind") == "group") and self._generation_active(gen, me):
            self._wake_paired_bot(m, me, group, *wake, gen=gen)
        return True

    def _wake_paired_bot(self, m, me, group, bot, app, question, *, gen):
        if self._closed or not self._generation_active(gen, me):
            return
        chat, open_chat = m["chat"], group.get("open_chat_id", "")
        params = {"contribution": ID}
        if open_chat:
            params["open_chat_id"] = open_chat
        try:
            identity = self.hub.call("channel.feishu_bot_identity", params)
        except Exception as error:
            self._log("bot mention: hub_identity_failed err=%s" % type(error).__name__)
            return
        if not identity or identity.get("app_id") != app:
            self._log("bot mention: hub_identity_rejected has_open_chat=%s" % bool(open_chat))
            return
        if self._closed or not self._generation_active(gen, me):
            return
        status = "restricted"
        approval, permission = group.get("approval"), group.get("permission")
        try:
            in_chat = self.backend.bot_in_chat(chat, bot)
            self._log("bot mention: membership in_chat=%s approval=%s permission=%s" %
                      (bool(in_chat), approval if approval in (1, 2, "NEED_APPLY") else "unknown",
                       permission if permission in (1, 2, "ONLY_OWNER") else "unknown"))
            if in_chat:
                if any(command_request(question, cmd) is not None for cmd in ("/ai", "/topics", "/话题群")):
                    self._log("bot mention: native_command")
                    return
                status = "already_in_chat"
            elif approval in (2, "NEED_APPLY"):
                if not self._generation_active(gen, me):
                    return
                self.backend.invite_bot(chat, bot, me, approval=True)
                status = "pending_approval"
            elif permission not in (2, "ONLY_OWNER") or group.get("owner_id") == me or group.get("is_admin"):
                if not self._generation_active(gen, me):
                    return
                invite_info = self.backend.invite_bot(chat, bot, me, approval=False) or {}
                open_chat = invite_info.get("open_chat_id") or open_chat
                for delay in (0, 0.25, 0.5, 1.0, 1.5):
                    if self._close_event.wait(delay) or not self._generation_active(gen, me):
                        return
                    if self.backend.bot_in_chat(chat, bot):
                        status = "joined"
                        break
                    if delay == 0.5 and self._generation_active(gen, me):
                        self._log("bot mention: membership_retry with_pick=True")
                        invite_info = self.backend.invite_bot(chat, bot, me, approval=False, with_pick=True) or {}
                        open_chat = invite_info.get("open_chat_id") or open_chat
        except Exception as error:
            code = getattr(error, "status", "")
            if type(code) is not int or abs(code) > 2**31 - 1:
                code = ""
            self._log("bot mention: membership_action_failed err=%s status=%s" % (type(error).__name__, code))
        self._log("bot mention: membership_done status=%s" % status)
        if self._closed or not self._generation_active(gen, me):
            return
        if not open_chat and status in ("joined", "already_in_chat"):
            try:
                refreshed = self.backend.bot_chat(chat) or {}
                open_chat = refreshed.get("open_chat_id") or ""
                group = {**group, **{key: value for key, value in refreshed.items() if value}}
            except Exception as error:
                self._log("bot mention: post_join_lookup_failed err=%s" % type(error).__name__)
            self._log("bot mention: post_join_open_chat=%s" % bool(open_chat))
        wake = {"app_id": app, "larkx_message_id": m["id"], "larkx_chat_id": chat, "open_chat_id": open_chat,
                "chat_name": (group.get("name") or (self.store.chat(chat) or {}).get("name") or "")[:200],
                "owner_is_chat_owner": bool(group.get("owner_id") and group.get("owner_id") == me),
                "create_time_ms": round(m["at"] * 1000), "invite_status": status, "invited": status == "joined",
                "question": question}
        if status in ("joined", "already_in_chat"):
            parent = self._same_chat_message(chat, m.get("parent"))
            root = self._same_chat_message(chat, _topic_root(m))
            if parent and not parent.get("recalled") and not parent.get("deleted"):
                wake["quote"] = _line(parent)[:4000]
            else:
                parent = None
            rows = self.store.messages(chat, m.get("position") or 0, AGENT_CONTEXT_MESSAGES)
            before = [row for row in rows if row["id"] != m["id"] and row["at"] <= m["at"] and row["type"] != "SYSTEM"
                      and not row.get("recalled") and not row.get("deleted")]
            wake["context"] = "\n".join(_line(row)[:2000] for row in before)[-12000:]
            if root and (root.get("recalled") or root.get("deleted")):
                root = None
            wake["images"] = self._agent_images(m, parent, root)
        if self._closed or not self._generation_active(gen, me):
            return
        try:
            self.hub.call("channel.feishu_bot_wake", {"contribution": ID, "wake": wake})
        except Exception as error:
            self._log("bot mention: wake_hub_failed err=%s" % type(error).__name__)
        else:
            self._log("bot mention: wake_hub_ok status=%s has_open_chat=%s" % (status, bool(open_chat)))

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

    def _maybe_auto_react(self, m, generation=None):
        """Optionally add one acknowledgement emoji on fresh live DMs or @-mentions (opt-in, once per message)."""
        if not self.auto_react_enabled or not self._signed_in or not self._generation_active(generation):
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
        if not self._generation_active(generation):
            return
        key = "auto-react:" + msg_id
        claimed, _ = self.store.claim_send(key)
        if not claimed:
            return
        emoji = self.auto_react_emoji or "OK"
        try:
            if not self._generation_active(generation):
                self.store.release_send(key)
                return
            self._note_own_reaction(msg_id, emoji)
            self.backend.react(msg_id, emoji)
            self.store.finish_send(key, emoji)
        except Exception as e:
            self.store.release_send(key)
            self._log("auto reaction failed: %s" % type(e).__name__)

    def _on_link(self, state, generation=None):
        """The long connection went up, went down, or the session is over."""
        with self._lock:
            if generation is not None and (not self._signed_in or self._account_gen != generation):
                return
            self._link_up = state == "up"
            if state == "expired":
                self._signed_in = False
                self._expired = True
                self._reaction_failure = None
        self._linked.set()
        if state == "up" and self.reaction_triggers is not None:
            self.reaction_triggers.linked()
        if state == "up":
            with self._worker_lock:
                if not self._closed and (not self._catch_pending or self._catch_pending_gen != generation):
                    self._catch_pending = True
                    self._catch_pending_gen = generation
                    if self._catch_thread is None:
                        self._catch_thread = threading.Thread(target=self._catch_worker, name="larkx-catch-up", daemon=True)
                        self._workers.add(self._catch_thread)
                        self._catch_thread.start()
                    self._catch_queue.put(generation)

    def _catch_worker(self):
        while True:
            item = self._catch_queue.get()
            try:
                if item is _CATCH_STOP:
                    return
                self.catch_up(generation=item if isinstance(item, int) and not isinstance(item, bool) else None)
            finally:
                with self._worker_lock:
                    if self._catch_queue.empty():
                        self._catch_pending = False
                        self._catch_pending_gen = None
                    self._catch_queue.task_done()

    def catch_up(self, generation=None):
        """Syncs existing conversations from the feed, pulls initial unread messages for the inbox, and closes gaps."""
        if not self._generation_active(generation):
            return
        self._sync_feed_on_connect(generation=generation)
        for chat in self.store.chats(CATCH_UP_CHATS):
            if self._catch_stop.is_set() or not self._generation_active(generation):
                return
            try:
                info = self.backend.chat_info(chat["id"]) or {}
                if not self._generation_active(generation):
                    return
                if chat.get("kind") == "group":
                    self._record_mute(chat["id"], info)
                if self._fetch_gap(chat["id"], info, generation=generation) and chat.get("kind") == "group":
                    note_fn = getattr(self.store, "note_unpushed_checked", None)
                    if note_fn:
                        note_fn([(chat["id"], time.time(), int(info.get("last_position") or 0))])
            except Exception as e:
                self._log("catching up failed: %s" % type(e).__name__)

    def _sync_feed_on_connect(self, generation=None):
        """Populate known conversations from Feishu's feed and close the gaps it shows: chats the store has messages
        of, muted ones included, and unread chats it has nothing of, so a freshly signed-in account sees existing unread
        DMs and mentions right away and a reconnect also brings chats that wrote for the first time while down."""
        if self.inbox_triage_feed_groups:
            self._refresh_feed_groups(generation=generation)
        feed_fn = getattr(self.backend, "feed_cards", None)
        if not feed_fn or not self._signed_in or not self._generation_active(generation):
            return
        try:
            result = feed_fn(limit=FEED_SYNC_LIMIT, include_done=False, include_box=True) or {}
        except Exception as e:
            self._log("syncing feed failed: %s" % type(e).__name__)
            return
        if self._catch_stop.is_set() or not self._generation_active(generation):
            return
        now = time.time()
        chats = result.get("chats") or []
        valid_chats = [item for item in chats if isinstance(item, dict) and item.get("id")]
        if valid_chats:
            self.store.upsert_feed_chats(valid_chats, now)
        behind = []
        checked_unpushed = []
        for item in valid_chats:
            if self._catch_stop.is_set() or not self._generation_active(generation):
                return
            last_pos = int(item.get("last_position") or 0)
            known = self.store.newest_position(item["id"])
            if last_pos <= known:
                if item.get("kind") == "group" and known > 0:
                    checked_unpushed.append((item["id"], now, max(last_pos, known)))
                continue
            unread = int(item.get("unread") or 0)
            wanted = (item.get("kind") == "dm" or item.get("mute") != "muted" or self._is_triage_opted_in(item["id"]))
            if known:
                behind.append((item, known + 1, last_pos))
            elif unread > 0 and wanted and not item.get("done"):
                behind.append((item, last_pos - max(unread, CONTEXT_LINES) + 1, last_pos))
        behind.sort(key=lambda gap: (0 if gap[0].get("kind") == "dm" else 1, -(gap[0].get("last_at") or 0)))
        for item, first, last_pos in behind[:FEED_GAP_CHATS]:
            if self._catch_stop.is_set() or not self._generation_active(generation):
                return
            first = max(first, last_pos - CATCH_UP_MESSAGES + 1, 1)
            try:
                for m in self.backend.history(item["id"], list(range(first, last_pos + 1))):
                    if self._catch_stop.is_set() or not self._generation_active(generation):
                        return
                    self._ingest_catch_up_message(m, generation=generation)
            except Exception as e:
                self._log("fetching a gap failed: %s" % type(e).__name__)
            else:
                if item.get("kind") == "group":
                    checked_unpushed.append((item["id"], now, last_pos))
        if checked_unpushed and not self._catch_stop.is_set() and self._generation_active(generation):
            note_fn = getattr(self.store, "note_unpushed_checked", None)
            if note_fn:
                note_fn(checked_unpushed)
        # The feed brings the newest message of each chat. The newest position kept is what tells a gap, so these come
        # last, and never for a chat that was behind: one whose gap is still open would look complete ever after.
        gaps = {item["id"] for item, _, _ in behind}
        for m in result.get("messages") or []:
            if self._catch_stop.is_set() or not self._generation_active(generation):
                return
            if isinstance(m, dict) and m.get("id") and m.get("chat") and m["chat"] not in gaps:
                self._ingest_catch_up_message(m, generation=generation)
        if chats:
            self._dirty.set()

    def _feed_group_refresh_loop(self, stop, generation):
        """Low-frequency background refresh for personal custom feed groups; never blocks live message handling."""
        interval = normalize_feed_groups_refresh_seconds(self.inbox_triage_feed_groups_refresh_seconds)
        while not stop.wait(interval):
            if self._closed or not self._generation_active(generation):
                return
            if not self.inbox_triage_feed_groups:
                return
            self._refresh_feed_groups(generation=generation, wait=False)

    def _refresh_feed_groups(self, generation=None, *, wait=True):
        """Refresh personal feed-group membership via the backend's read-only SDK call.

        Fails closed on errors or incomplete pages: preserves the previous complete snapshot for the same
        (generation, account) and never widens scope. Account switches discard stale snapshots.
        When wait=True (connect/reconnect), waits for any in-flight refresh to finish instead of skipping so
        a new account or reconnect never starts with an empty snapshot until the next poll interval.
        """
        wanted = self.inbox_triage_feed_groups
        if not wanted:
            with self._lock:
                self._feed_group_state = _empty_feed_group_state()
            return False
        feed_groups_fn = getattr(self.backend, "feed_groups", None)
        if not feed_groups_fn:
            return False
        with self._lock:
            if not self._signed_in:
                return False
            if generation is None:
                generation = self._account_gen
            elif self._account_gen != generation:
                return False
            account = self._account_id
        if not account:
            return False
        if not self._feed_group_lock.acquire(blocking=wait):
            return False
        try:
            with self._lock:
                if self._closed or not self._session_is(generation, account):
                    return False
            try:
                result = feed_groups_fn(wanted)
            except Exception as e:
                self._log("refreshing personal feed groups failed: %s" % type(e).__name__)
                with self._lock:
                    if self._session_is(generation, account):
                        self._feed_group_state["last_error"] = type(e).__name__
                return False
            if not isinstance(result, dict) or result.get("complete") is not True:
                reason = (result.get("reason") if isinstance(result, dict) else "invalid_result") or "incomplete"
                self._log("refreshing personal feed groups incomplete: %s" % reason)
                with self._lock:
                    if self._session_is(generation, account):
                        self._feed_group_state["last_error"] = str(reason)
                return False
            raw_groups = result.get("groups")
            if not isinstance(raw_groups, dict):
                return False
            group_to_chats = {}
            chat_map = {}
            for raw_name, raw_ids in raw_groups.items():
                gname = str(raw_name or "").strip()
                if not gname or not isinstance(raw_ids, (set, frozenset, list, tuple)):
                    continue
                clean_ids = frozenset(str(cid).strip() for cid in raw_ids if str(cid).strip())
                group_to_chats[gname] = clean_ids
                for cid in clean_ids:
                    chat_map.setdefault(cid, set()).add(gname)
            chat_to_groups = {cid: tuple(sorted(names)) for cid, names in chat_map.items()}
            changed = False
            with self._lock:
                if not self._session_is(generation, account):
                    return False
                prev = self._feed_group_state
                changed = (prev.get("generation") != generation or prev.get("account") != account
                           or prev.get("chat_to_groups") != chat_to_groups)
                self._feed_group_state = {
                    "generation": generation,
                    "account": account,
                    "complete": True,
                    "group_to_chats": group_to_chats,
                    "chat_to_groups": chat_to_groups,
                    "refreshed_at": time.time(),
                    "last_error": "",
                }
            if changed:
                self._dirty.set()
            return True
        finally:
            self._feed_group_lock.release()

    def _feed_groups_for_chat(self, chat_id):
        """Return sorted matched personal feed group names for chat_id in the current signed-in session."""
        cid = str(chat_id or "").strip()
        if not cid or not self.inbox_triage_feed_groups or self._is_excluded(cid, "group"):
            return ()
        with self._lock:
            if not self._signed_in or not self._account_id:
                return ()
            state = self._feed_group_state
            if (not state.get("complete")
                    or state.get("generation") != self._account_gen
                    or state.get("account") != self._account_id):
                return ()
            return state.get("chat_to_groups", {}).get(cid, ())

    def _is_triage_opted_in(self, chat_id):
        """Whether ordinary group messages in chat_id are opted into inbox triage (manual union feed groups, exclude wins)."""
        cid = str(chat_id or "").strip()
        if not cid or self._is_excluded(cid, "group"):
            return False
        return (cid in self.inbox_triage_chats) or bool(self._feed_groups_for_chat(cid))

    def _fetch_gap(self, chat, info, generation=None):
        """Fetches what the store lacks of a chat up to the newest position its chat info reports, the newest
        CATCH_UP_MESSAGES at most. A chat the store has nothing of is left alone: its history is not backfilled."""
        if self._catch_stop.is_set() or not self._generation_active(generation):
            return False
        newest = int((info or {}).get("last_position") or 0)
        known = self.store.newest_position(chat)
        if known > 0 and newest > known:
            first = max(known + 1, newest - CATCH_UP_MESSAGES + 1)
            for m in self.backend.history(chat, list(range(first, newest + 1))):
                if self._catch_stop.is_set() or not self._generation_active(generation):
                    return False
                self._ingest_catch_up_message(m, generation=generation)
        return not self._catch_stop.is_set() and self._generation_active(generation)

    def _fetch_unpushed(self, chat, info, generation=None):
        """Closes the gap of a group whose chat info the mute refresh just read. The long connection does not deliver
        every message while it is up (seen with some bot cards and with files sent together), and catch_up only runs
        on a reconnect over the CATCH_UP_CHATS newest chats, so such a message never reached the store. The refresh
        already holds the newest position, so this costs a request only when something is missing."""
        try:
            return bool(self._fetch_gap(chat, info, generation=generation))
        except Exception as e:
            self._log("fetching unpushed messages failed: %s" % type(e).__name__)
            return False

    def _ingest_catch_up_message(self, m, generation=None):
        """Store one message fetched by feed sync, gap pull or unpushed recovery, and hand over a fresh own /agent
        command that the long connection missed.

        Fetched history never runs hooks, guest DM, trusted-sender, auto-react or bot-mention paths: only the owner's
        own message sent after this sign-in and still inside the freshness window can trigger the assistant. Returns
        True when the message was new to the store.
        """
        if not isinstance(m, dict) or not m.get("id") or not m.get("chat"):
            return False
        with self._lock:
            if generation is not None:
                if not self._signed_in or self._account_gen != generation:
                    return False
                me = self._account_id
            else:
                if self._signed_in:
                    generation = self._account_gen
                me = self._account_id
            signed_in_at = self._signed_in_at
        prior_chat = self.store.chat(m["chat"])
        fresh = self.on_message(m)
        if not fresh:
            return False
        eligible = (
            self._generation_active(generation, me)
            and bool(me) and m.get("sender") == me
            and m.get("type") in AGENT_TYPES
            and not m.get("at_missing") and not m.get("recalled")
            and not m.get("deleted") and not m.get("history_only")
        )
        at = float(m.get("at") or 0)
        eligible = eligible and signed_in_at > 0 and at >= signed_in_at
        eligible = eligible and time.time() - at <= AGENT_FRESH_SECONDS
        if eligible and not self._matches_hook(m):
            self._maybe_agent(m, prior_chat=prior_chat, generation=generation, account=me)
        return True

    def on_message(self, m):
        """One message, live or fetched. True when it is new."""
        mine = bool(self._account_id) and m.get("sender") == self._account_id
        if mine:
            # Also for a copy that is not new: catch-up may have kept the message before the long connection brings it.
            self._consume_external_echo(m)
        name = "" if m.get("type") == "SYSTEM" else self._sender_name(m, mine)
        self.store.touch_chat(m["chat"], m.get("chat_kind") or "group", m.get("at") or 0)
        fresh, updated = self.store.upsert_message(m, name, mine)
        if self.guest_pace is not None:
            self.guest_pace.observe(m, mine, fresh)
        if not fresh:
            if updated:
                with self._lock:
                    self._last_event = time.time()
                self._dirty.set()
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
        """Whether posts without the AI-answer mark need the local route and command hook reply heuristics (ack
        texts, suffixes and in-flight sends by chat and text). Durable sent ids and awaited forwarded echoes are
        recognized regardless."""
        hooks = self.hooks
        return bool(self.routes) or (hooks is not None and hooks.replies) or bool(self._pending_forward_echoes)

    def _has_reply_suffix(self, text):
        # Both kinds of answer come back under the signed-in account.
        return text.endswith((self.suffix, self.guest_suffix))

    def _is_outgoing(self, message, pushed=True):
        text = (message.get("text") or "").rstrip()
        if self._has_reply_suffix(text):
            return True
        if pushed and self._consume_forward_echo(message):
            return True
        if self._consume_external_echo(message):
            return True
        # A consumed or reported send id stays outgoing across repeated checks of the same message, even when no
        # local route or hook reply currently tracks sends (an echo consumed by one check must hold for the next).
        sender, ident = message.get("sender"), message.get("id")
        if sender and ident and self.store.sent_message(ident, sender):
            return True
        if not self._tracks_sends():
            return False
        if self.routes and (text in self._acks or text.endswith(self._suffixes)):
            return True
        return any((message["chat"], source.rstrip()) in self._sending for source in _command_texts(message))

    def _remember_forward_echo(self, entry):
        """Keeps an awaited forwarded copy recognized while its live echo may still arrive."""
        now = time.time()
        with self._lock:
            self._pending_forward_echoes = [
                e for e in self._pending_forward_echoes if e["expires"] is None or e["expires"] > now
            ][-255:]
            self._pending_forward_echoes.append(entry)

    def _consume_forward_echo(self, message):
        """Recognize an echoed copy of a forwarded message: by its reported id when known, else by account, chat
        and text, and record its id durably."""
        sender = message.get("sender")
        chat = message.get("chat")
        if not sender or not chat or not self._pending_forward_echoes:
            return False
        texts = {source.rstrip() for source in _command_texts(message) if source.rstrip()}
        now = time.time()
        matched = False
        with self._lock:
            kept = []
            for entry in self._pending_forward_echoes:
                if entry["expires"] is not None and entry["expires"] <= now:
                    continue
                expected = entry.get("id") or ""
                same_target = entry["account"] == sender and entry["chat"] == chat
                hit = (same_target and (
                    (expected and str(message.get("id") or "") == expected)
                    or (not expected and texts & entry["texts"])
                ))
                if not matched and hit:
                    entry["matched"] = True
                    matched = True
                    continue
                kept.append(entry)
            self._pending_forward_echoes = kept
        if matched and message.get("id"):
            self.store.record_sent_message("forward-echo:" + str(message["id"]), str(message["id"]), sender)
        return matched

    def _consume_external_echo(self, message):
        """Recognize an unsuffixed copy of a message an external sender delivered.

        The fingerprint match is best effort; the trigger guard is the loop guarantee. A hit remembers
        the received id in the sends ledger, confirms the delivery and wakes the wait for its report. When it
        may be the copy of several answers, it only confirms them once that is decided.
        """
        sender = message.get("sender")
        chat = message.get("chat")
        ident = message.get("id")
        if not sender or not chat or not ident:
            return False
        fingerprints = read_back_fingerprints(message)
        shown = echo_fingerprints(message.get("text"), message.get("markdown"), message.get("type"))
        if not fingerprints or any(
                where == chat and shown & echo_fingerprints(text) for where, text in list(self._sending)):
            return False  # Nothing to compare, or larkx is just sending these words here itself.
        found = {"account": str(sender), "chat": str(chat), "fingerprints": fingerprints, "message_id": str(ident),
                 "at": 0 if message.get("at_missing") else message.get("at") or 0}
        waiting = self.store.awaits_external_echo(**found)
        if not waiting:
            return False
        anchor, quote = self._echo_place(message, waiting)  # May ask Feishu for the chat's mode, so not under the lock.
        with self._outbound_lock:
            confirmed = self.store.consume_external_echo(anchor=anchor, quote=quote, **found)
            self._wake_deliveries(confirmed or ())
        return confirmed is not None

    def _topic_written_in(self, message, waiting):
        """The root of the topic a message is in, "" in the chat's main stream. What was known of the chat's mode when the
        deliveries waiting for the message were offered still holds, whether or not Feishu can be asked now. When nobody
        knows it, a reply under the very message that one of them answers under is in that topic: a quote of it in the
        main stream would have to have the same words too, and larkx would send the answer a second time."""
        root = _topic_root(message)
        known = {bool(r["topic_group"]) for r in waiting if r["topic_group"] is not None}
        topic_group = known.pop() if len(known) == 1 else None
        in_topic = self._in_topic(message, root, topic_group)
        if not in_topic and topic_group is None and root:
            try:
                said = self._chat_identity(message["chat"])[2]
            except ChatKindConflict:
                said = None
            in_topic = any(r["anchor"] == "topic:" + root for r in waiting) if said is None else said
        return (root or str(message["id"])) if in_topic else ""

    def _known_names(self, chat, user):
        """The names larkx knows an account by now, those in this chat included, without asking Feishu."""
        with self._lock:
            members = (self._members_cache.get(chat) or (0, 0, ()))[2]
            names = [x.get(k) for x in members if str(x.get("id") or "") == user for k in ("name", "real_name")]
        return [name for name in (*names, self.store.name(user)) if name]

    def _echo_place(self, message, waiting):
        """The anchor an own message stands at, and the message it quotes there. A quote's parent counts, not its root,
        which is the start of the whole quote chain; naming the root of its own topic quotes nothing in particular."""
        topic, parent = self._topic_written_in(message, waiting), str(message.get("parent") or "").strip()
        parent = "" if parent == "0" else parent
        if topic:
            return "topic:" + topic, "" if parent == topic else parent
        return MAIN_STREAM, parent or _topic_root(message)

    def _external_request(self, source, direct=False):
        for rule in self.routes.values():
            if rule.key and (not direct or rule.options.get("direct", False)):
                if agent_request(source, rule.command, normalized=True) is not None:
                    return source.strip(), rule.command, rule
        if not direct:
            return source, self.prefix, self.routes.get(self.prefix.lower())

    def _chat_filter_allows(self, m, entry):
        if not self.chat_filters:
            return True
        kind = m.get("chat_kind") or (self.store.chat(m["chat"]) or {}).get("kind")
        direct = str(kind or "").strip().lower() in DIRECT_KINDS
        rule = self.chat_filters.get(("dm_chat_filters" if direct else "group_chat_filters", entry))
        if rule is None:
            return True
        mode, chat_ids = rule
        return (str(m.get("chat") or "").strip() in chat_ids) == (mode == "allowlist")

    def _routes_data_dir(self):
        return self.private_dirs[0] if self.private_dirs else ""

    def _routes_path(self):
        return routes_path(self._routes_data_dir())

    def _remember_routes_stat(self, signature=None):
        """Record the routes.json signature the loaded routes came from. Initialization passes the signature taken
        before it read the file, so an edit racing with startup is still picked up by the next reload check."""
        sig, ok = signature if signature is not None else route_file_signature(self._routes_path())
        with self._routes_lock:
            self._routes_stat = sig if ok else ("untrusted",)
            self._routes_stat_ready = True
            self._routes_rejected = None

    def _refresh_routes_if_changed(self):
        """Reload routes.json after an edit. A file that fails to load or is not trusted keeps the last good routes
        (logged once per version); their outbound hooks then no longer match the file, and _current_route_hook fails
        those replies instead of sending them raw."""
        path = self._routes_path()
        if not path:
            return
        sig, ok = route_file_signature(path)
        if ok and self._routes_stat_ready and sig == self._routes_stat:
            return
        with self._routes_lock:
            sig, ok = route_file_signature(path)
            if not ok:
                if self._routes_rejected != ("untrusted",):
                    self._routes_rejected = ("untrusted",)
                    self._log("routes.json is not a private regular file; keeping the last loaded routes")
                return
            if not self._routes_stat_ready:
                self._routes_stat = sig
                self._routes_stat_ready = True
                return
            if sig == self._routes_stat or self._routes_rejected == ("failed", sig):
                return
            try:
                routes, chat_filters = load_route_config(self._routes_data_dir(), self.prefix)
            except (OSError, ValueError) as error:
                self._routes_rejected = ("failed", sig)
                self._log("reloading routes failed: %s; keeping the last loaded routes" % type(error).__name__)
                return
            self.chat_filters = chat_filters
            if routes:
                self.configure_routes(routes)
            else:
                self.routes = {}
                self._acks = set()
                self._suffixes = ()
            self._routes_stat = sig
            self._routes_rejected = None

    def _current_route_hook(self, route):
        """The outbound hook to run for a reply on route. A hook bound to an older routes.json is replaced by the
        reloaded route's hook (or by none when the reloaded file dropped the hook or the route); when the file could
        not be reloaded a fail_closed hook is returned so _render_reply closes the reply, otherwise the reply fails
        so it can be retried rather than going out as raw text."""
        hook = route.hook
        if hook is None or hook.current():
            return hook
        self._refresh_routes_if_changed()
        fresh = self.routes.get(route.command.lower())
        if not isinstance(fresh, Route):
            return None
        if fresh.hook is None or fresh.hook.current():
            return fresh.hook
        if fresh.hook.fail_closed:
            return fresh.hook
        raise RpcError(ROUTES_CHANGED_ERROR, CANNOT_SEND)

    def _resolve_agent_request(self, m, me):
        """Return the request, its trigger, and its custom routing rule, if any."""
        self._refresh_routes_if_changed()
        resolved = self._match_agent_request(m, me)
        if resolved is None or not self.chat_filters:
            return resolved
        _, trigger, _ = resolved
        if getattr(resolved[2], "options", {}).get("bypass_chat_filters", False):
            return resolved
        entry = "agent" if trigger == self.prefix else "routes"
        if not self._chat_filter_allows(m, entry):
            return None
        return resolved

    def _trusted_sender_is_bot(self, chat_id, sender_id):
        with self._lock:
            cached = self._members_cache.get(chat_id)
        if not cached:
            return False
        for item in cached[2]:
            if str(item.get("id") or "") == sender_id and item.get("kind") == "bot":
                return True
        return False

    def _trusted_route_for_prefix(self, prefix):
        low = prefix.lower()
        route = self.routes.get(low)
        if route is not None:
            return route.command, route
        for cmd_route in self.command_threads:
            if cmd_route.command == low:
                return cmd_route.command, cmd_route
        return prefix, None

    def _trusted_needs_chat_kind(self, m, me, sender_rules, sources, mentioned, mentioned_text):
        scoped = [
            r for r in sender_rules
            if r.scope in (AGENT_TRUSTED_SCOPE_DM, AGENT_TRUSTED_SCOPE_GROUP, AGENT_TRUSTED_SCOPE_ALL)
        ]
        if not scoped:
            return False
        for r in scoped:
            is_wildcard = r.sender_id == AGENT_TRUSTED_WILDCARD_SENDER
            if not (r.require_mention or is_wildcard) or mentioned:
                for p in r.prefixes:
                    for source in sources:
                        if match_trusted_prefix(source, p) is not None:
                            return True
            if mentioned and self.mention and r.allow_mention and not is_wildcard:
                return True
        return False

    def _resolve_trusted_chat_kind(self, m, need_lookup, prior_chat=None, *, allow_bot_chat=False, generation=None):
        chat_id = str(m.get("chat") or "")
        chat_row = prior_chat if prior_chat is not None else (self.store.chat(chat_id) or {})
        kind, blocked = classify_trusted_chat_kind(
            m.get("chat_kind") or "",
            msg_unknown=bool(m.get("chat_kind_unknown")),
            store_kind=chat_row.get("kind") or "",
            store_bot=bool(chat_row.get("bot")),
            allow_bot_chat=allow_bot_chat,
        )
        if blocked:
            return "", True
        if kind or not need_lookup or not self._signed_in or not self._generation_active(generation):
            return kind, False
        # Message lacked a verified chat kind: query chat_info on demand, failing closed on error or conflict.
        try:
            info = self.backend.chat_info(chat_id) or {}
        except Exception as e:
            self._log("checking chat kind for trusted scope failed: %s" % type(e).__name__)
            return "", False
        if not self._generation_active(generation):
            return "", False
        return classify_trusted_chat_kind(
            m.get("chat_kind") or "",
            msg_unknown=bool(m.get("chat_kind_unknown")),
            store_kind=chat_row.get("kind") or "",
            store_bot=bool(chat_row.get("bot")),
            info_kind=info.get("kind") or "",
            allow_bot_chat=allow_bot_chat,
        )

    def _resolve_trusted_agent_request(self, m, me, prior_chat=None, generation=None):
        """Match a fresh live non-owner message against agent_trusted_rules.

        Returns (request, trigger, route, trusted_scope) or None. Fails closed on unknown or conflicting
        conversation types and strictly filters system, non-opt-in bot, recalled, old, hook and reply-suffix messages.
        """
        if not me or not m or not self.trusted_rules:
            return None
        msg_id = str(m.get("id") or "")
        chat_id = str(m.get("chat") or "")
        sender_id = str(m.get("sender") or "")
        if not msg_id or not chat_id or not sender_id or sender_id == me:
            return None
        if m.get("type") not in AGENT_TYPES:
            return None
        if m.get("recalled") or m.get("deleted"):
            return None
        if self._own_chats.get(me) == chat_id:
            return None
        sender_type = str(m.get("sender_type") or "").strip().lower()
        sender_is_bot = sender_type in BOT_SENDER_TYPES or self._trusted_sender_is_bot(chat_id, sender_id)
        if sender_type and sender_type != "user" and not sender_is_bot:
            return None
        if time.time() - (m.get("at") or 0) > AGENT_FRESH_SECONDS:
            return None

        sender_rules = [
            r for r in self.trusted_rules
            if r.sender_id == sender_id or r.sender_id == AGENT_TRUSTED_WILDCARD_SENDER
        ]
        if sender_is_bot:
            sender_rules = [
                r for r in sender_rules
                if r.allow_bot is True and r.sender_id != AGENT_TRUSTED_WILDCARD_SENDER
            ]
        if not sender_rules:
            return None
        self._refresh_routes_if_changed()
        if self._is_outgoing(m) or self.store.claimed(HOOK_KEY + msg_id):
            return None

        text = m.get("text") or ""
        sources = list(_command_texts(m))
        mentioned_text = mention_request(text, m.get("mentions"), me)
        mentioned = mentioned_text is not None
        if mentioned:
            if self._has_reply_suffix(mentioned_text.rstrip()):
                return None
            for extra in _command_texts_for(m.get("type"), mentioned_text):
                if extra not in sources:
                    sources.append(extra)

        need_lookup = self._trusted_needs_chat_kind(m, me, sender_rules, sources, mentioned, mentioned_text)
        chat_kind, blocked = self._resolve_trusted_chat_kind(
            m, need_lookup, prior_chat=prior_chat, generation=generation,
        )
        if not self._generation_active(generation, me):
            return None
        if blocked:
            # If the conversation is a 1:1 bot chat (not official/system), allow only exact-sender rules with allow_bot=True.
            bot_rules = [
                r for r in sender_rules
                if r.allow_bot is True and r.sender_id != AGENT_TRUSTED_WILDCARD_SENDER
            ]
            if not bot_rules:
                return None
            need_bot_lookup = self._trusted_needs_chat_kind(m, me, bot_rules, sources, mentioned, mentioned_text)
            chat_kind, blocked = self._resolve_trusted_chat_kind(
                m, need_bot_lookup, prior_chat=prior_chat, allow_bot_chat=True, generation=generation,
            )
            if blocked or not self._generation_active(generation, me):
                return None
            sender_rules = bot_rules

        matched_rules = [r for r in sender_rules if r.matches_chat(chat_id, chat_kind)]
        if not matched_rules:
            return None

        best = None  # ((len(prefix), exact_sender, has_route, -scope_rank), request, trigger, route, scope)
        for r in matched_rules:
            if (r.require_mention or r.sender_id == AGENT_TRUSTED_WILDCARD_SENDER) and not mentioned:
                continue
            exact_sender = 1 if r.sender_id != AGENT_TRUSTED_WILDCARD_SENDER else 0
            for p in r.prefixes:
                for source in sources:
                    task = match_trusted_prefix(source, p)
                    if task is None:
                        continue
                    trigger, route = self._trusted_route_for_prefix(p)
                    has_route = 1 if (route is not None and (not isinstance(route, Route) or bool(route.key))) else 0
                    key = (len(p), exact_sender, has_route, -trusted_scope_rank(r.scope))
                    if best is None or key > best[0]:
                        best = (key, task, trigger, route, r.scope)
                    break

        if best is not None:
            _, task, trigger, route, scope = best
            # A route's bypass_chat_filters never extends to trusted senders: their triggers always honor the filters.
            entry = "routes" if (route is not None and (not isinstance(route, Route) or bool(route.key))) else "agent"
            if not self._chat_filter_allows(m, entry):
                return None
            return task, trigger, route, scope

        if mentioned and self.mention:
            best_scope = ""
            for r in matched_rules:
                if not r.allow_mention or r.sender_id == AGENT_TRUSTED_WILDCARD_SENDER:
                    continue
                if not best_scope or trusted_scope_rank(r.scope) < trusted_scope_rank(best_scope):
                    best_scope = r.scope
            if best_scope:
                if not self._chat_filter_allows(m, "agent"):
                    return None
                return mentioned_text.strip(), self.prefix, self.routes.get(self.prefix.lower()), best_scope

        return None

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

    def _dispatch_agent_request(self, m, me, request, trigger, route, *, trusted_scope="", generation=None):
        if not self._generation_active(generation, me):
            return False
        direct_requested = False
        # A structured command route owns its reset flag before generic delivery-marker parsing. In
        # particular, reset_flag "--direct" is a command-session token for that rule, not a turn-level
        # top-level delivery marker.
        command_route = route if isinstance(route, CommandRoute) else None
        route_request = request
        route_body = request
        route_reset = False
        if command_route is not None:
            route_request, route_reset = command_route.request(request)
            route_body = route_request

        if not trusted_scope and m.get("sender") == me:
            direct_reset = (
                command_route is not None
                and command_route.reset_flag.casefold() == "--direct"
            )
            # When --direct is the configured reset token, route.request has already consumed it.
            # Do not reinterpret that bare token as delivery, but explicit natural-language
            # delivery wording in the remaining command body still applies.
            if not direct_reset:
                route_body, direct_requested = strip_leading_direct_marker(route_request)
                request = route_body
                if not direct_requested:
                    route_body, direct_requested = strip_direct_after_trigger(route_body, trigger)
                    request = route_body
            if not direct_requested:
                direct_requested = requests_chat_delivery(route_body)
        if not trusted_scope and m.get("sender") == me:
            try:
                self.store.record_agent_delivery_mode(
                    m["id"], account=me, chat=m["chat"], sender=m["sender"],
                    mode=DELIVERY_CHAT if direct_requested else DELIVERY_THREAD,
                    source_text=m.get("text") or "", created_at=m.get("at") or time.time(),
                )
            except sqlite3.Error as error:
                self._log("recording the owner's reply delivery mode failed: %s" % type(error).__name__)
                return False
        custom_thread = ack = ""
        command_reply_in_thread = None
        fields = {}
        include_context = True
        if route is not None:
            try:
                if isinstance(route, Route):
                    request, reset, fields = route.parse(request)
                    own_chat = (not trusted_scope) and route.scoped_dm(m) and self._is_own_chat(me, m["chat"])
                    if not self._generation_active(generation, me):
                        return False
                    custom_thread, ack = route.session(self.store, m, time.time(), reset, own_chat=own_chat)
                    include_context = route.options.get("include_context", True)
                else:
                    if command_route is not None:
                        request, reset = route_body, route_reset
                    else:
                        request, reset = route.request(request)
                    custom_thread = route.thread(self.store, m.get("chat"), m["id"], time.time(), reset)
                    ack = route.ack_text
                    command_reply_in_thread = route.reply_in_thread
            except (ValueError, sqlite3.Error) as error:
                self._log("routing %s failed: %s" % (trigger, type(error).__name__))
                return False
        with self._session_lock:
            if not self._generation_active(generation, me):
                return False
            if trusted_scope:
                try:
                    self.store.register_trusted_request(
                        m["id"], m["chat"], m["sender"], trusted_scope, trigger, m.get("at") or time.time(),
                        account=me,
                    )
                except Exception as error:
                    self._log("recording a trusted request failed: %s" % type(error).__name__)
                    return False
        pending_id = str(m.get("id") or "")
        created_at = float(m.get("at") or 0) or time.time()
        pending_payload = {
            "m": m,
            "request": request,
            "trigger": trigger,
            "custom_thread": custom_thread,
            "ack": ack,
            "fields": fields,
            "include_context": include_context,
            "trusted_scope": trusted_scope,
            "command_reply_in_thread": command_reply_in_thread,
        }
        persisted_pending = False
        if pending_id:
            try:
                self.store.save_pending_agent_handover(
                    pending_id, me, m.get("chat") or "", pending_payload, created_at,
                )
                persisted_pending = True
            except sqlite3.Error as error:
                self._log("persisting pending /agent handover failed: %s" % type(error).__name__)
        outcome = self._spawn_hand_over(
            m, request, trigger=trigger, custom_thread=custom_thread, ack=ack,
            fields=fields, include_context=include_context, trusted_scope=trusted_scope,
            command_reply_in_thread=command_reply_in_thread,
            generation=generation, account=me, pending_id=pending_id,
            defer_if_draining=persisted_pending,
        )
        if outcome in ("started", "deferred"):
            return True
        if pending_id and persisted_pending:
            try:
                self.store.delete_pending_agent_handover(pending_id)
            except sqlite3.Error:
                pass
        return False

    def _maybe_agent(self, m, prior_chat=None, generation=None, account=None):
        """Hands the user's own (or an authorized trusted sender's) fresh assistant command or mention to the hub,
        which puts it in the assistant's chat and answers through channel.send. Returns True when handled."""
        if not self._generation_active(generation, account):
            return False
        if account is None:
            with self._lock:
                if generation is None and self._signed_in:
                    generation = self._account_gen
                me = self._account_id
        else:
            me = account
        if not me:
            return False
        if (m.get("sender") == me and m.get("type") in AGENT_TYPES
                and time.time() - (m.get("at") or 0) <= AGENT_FRESH_SECONDS):
            resolved = self._resolve_agent_request(m, me)
            if resolved is None:
                return False
            request, trigger, route = resolved
            # One claim per message at the shared live/catch-up entry: a live push and a later pull of the same
            # missed command, or two catch-up runs, hand it to the hub exactly once. The claim stays once the
            # hand-over thread owns delivery; it is released when dispatch fails before that thread starts.
            msg_id = str(m.get("id") or "")
            key = "agent:" + msg_id if msg_id else ""
            if key:
                claimed, _ = self.store.claim_send(key)
                if not claimed:
                    return False
            try:
                dispatched = self._dispatch_agent_request(
                    m, me, request, trigger, route, generation=generation)
            except BaseException:
                if key:
                    self.store.release_send(key)
                raise
            if not dispatched and key:
                self.store.release_send(key)
            return dispatched
        # Never fall through to owner privileges, even when a guest filter rejects this message.
        if self._guarded_guest(m):
            return False
        trusted = self._resolve_trusted_agent_request(m, me, prior_chat=prior_chat, generation=generation)
        if trusted is None:
            return False
        request, trigger, route, trusted_scope = trusted
        return self._dispatch_agent_request(
            m, me, request, trigger, route, trusted_scope=trusted_scope, generation=generation,
        )

    def _guarded_guest(self, m):
        if not self.guest_dm_enabled or m.get("sender") not in self.guest_dm_allowed_senders:
            return False
        if self.guest_rules.active and (self.guest_rules.invalid or m.get("sender") in self.guest_rules.people
                                        or m.get("chat_kind") != "dm" or m.get("chat_kind_unknown")):
            return True
        if m.get("chat_kind_unknown") or m.get("chat_kind") not in ("dm", "group"):
            return (self.guest_dm_plain or self.guest_topic_filter
                    or self.guest_group_scope != "allowlist" or bool(self.guest_groups))
        if m.get("chat_kind") == "dm":
            return self.guest_dm_plain or self.guest_topic_filter
        return self.guest_group_scope != "allowlist" or bool(self.guest_groups)

    def _guest_request(self, m, me):
        """The trigger and stripped request text from an allowed visitor, or None. The owner and their own chat never
        take this path; display names are irrelevant because only stable sender and chat ids are matched."""
        if not self.guest_dm_enabled or not self.guest_dm_allowed_senders or me == m.get("sender"):
            return None
        kind = str(m.get("chat_kind") or "").strip().lower()
        if kind not in ("dm", "group") or m.get("type") not in AGENT_TYPES:
            return None
        sender = str(m.get("sender") or "")
        chat = str(m.get("chat") or "")
        if not m.get("id") or not sender or not chat or sender not in self.guest_dm_allowed_senders:
            return None
        rules = self.guest_rules
        if rules.mode_for(sender, chat, kind == "group") == "off":
            return None
        if kind == "group":
            if not rules.allows_group(sender, chat, self.guest_group_scope, self.guest_groups,
                                      self.guest_excluded_groups):
                return None
        elif self.guest_dm_allowed_chats and chat not in self.guest_dm_allowed_chats:
            return None
        if time.time() - (m.get("at") or 0) > AGENT_FRESH_SECONDS:
            return None
        if self._guarded_guest(m) and (m.get("chat_kind_unknown") or m.get("recalled") or m.get("deleted")
                                       or m.get("sender_type") not in (None, "", "user")
                                       or self._trusted_sender_is_bot(chat, sender)):
            return None
        text = m.get("text") or ""
        if self._has_reply_suffix(text.rstrip()) or self.store.claimed(HOOK_KEY + m["id"]):
            return None
        # Direct topics require negative positions. Topic groups can use positive
        # positions too. Never infer thread membership from a quote alone.
        root = str(m.get("root") or "")
        if kind == "group":
            if m.get("in_topic"):
                if root in ("", "0") or (root == m["id"] and (m.get("position") or 0) < 0):
                    return None
            elif (m.get("position") or 0) < 0 or root not in ("", "0") or any(
                    str(m.get(k) or "") not in ("", "0") for k in ("parent", "topic_id", "thread_id")):
                return None
            request = mention_request(text, m.get("mentions"), me)
            return ("mention", request) if request and not m.get("at_all") else None

        # Direct quotes require both an explicit trigger and a verified local chain.
        parent = str(m.get("parent") or "")
        mid = str(m.get("id") or "")
        position = m.get("position") or 0
        dm_topic = (position < 0 and bool(m.get("in_topic"))
                    and root not in ("", "0", mid))
        main_stream_quote = (
            position > 0 and not m.get("in_topic")
            and root not in ("", "0", mid) and parent not in ("", "0", mid)
            and not any(str(m.get(key) or "") not in ("", "0")
                        for key in ("topic_id", "thread_id"))
        )
        if not dm_topic and not main_stream_quote and (
                position < 0 or m.get("in_topic") or root
                or any(str(m.get(key) or "") not in ("", "0")
                       for key in ("parent", "topic_id", "thread_id"))):
            return None
        trigger = request = None
        for source in _command_texts(m):
            request = agent_request(source, self.prefix)
            if request is not None:
                trigger = "agent"
                break
        if trigger is None and self.mention:
            request = mention_request(text, m.get("mentions"), me)
            if request is not None:
                trigger = "mention"
        if trigger is None:
            if rules.people.get(sender, {}).get("dm_plain", self.guest_dm_plain) and not main_stream_quote and text.strip():
                return "plain", text.strip()
            return None
        if main_stream_quote and not self._guest_quote_chain_verified(root, parent, chat):
            return None
        return trigger, request

    @staticmethod
    def _guest_quote_request(m):
        """A main-stream quote request: positive position, not a native topic reply, with distinct root and parent."""
        mid = str(m.get("id") or "")
        root = str(m.get("root") or "")
        parent = str(m.get("parent") or "")
        return ((m.get("position") or 0) > 0 and not m.get("in_topic")
                and root not in ("", "0", mid) and parent not in ("", "0", mid))

    def _guest_quote_chain_verified(self, root, parent, chat):
        """A main-stream quote may trigger only when both chain ids are kept in this exact DM and form one chain:
        the parent is either the root itself (a quote of a top-level message) or a reply whose stored root is the
        same root. The referenced messages' senders are irrelevant (the owner may quote the visitor's own message or
        an earlier answer); a missing, cross-chat or contradictory row fails closed."""
        root_row = self.store.message(root)
        parent_row = self.store.message(parent)
        if (root_row is None or parent_row is None
                or root_row.get("chat") != chat or parent_row.get("chat") != chat):
            return False
        if parent == root:
            return True
        parent_root = str(parent_row.get("root") or "")
        return parent_root in ("", "0", root)

    def _guest_human_reply_exists(self, m, root, me):
        """Whether the owner already answered after this request in the same quote chain. Matching uses the explicit
        parent (a reply to the request itself) or the verified chain root. Persona's own sends and echoes are not
        human replies; ordering follows Feishu position, with equal/unknown ordering failing closed."""
        if not me:
            return False
        req_id = str(m.get("id") or "")
        req_pos = int(m.get("position") or 0)
        req_at = float(m.get("at") or 0)
        for row in self.store.guest_chain_messages(str(m.get("chat") or ""), root, req_id):
            if row.get("sender") != me or self._is_outgoing(row):
                continue
            pos = int(row.get("position") or 0)
            at = float(row.get("at") or 0)
            if pos > req_pos or (pos == req_pos and at >= req_at):
                return True
        return False

    def _progress_command(self, m, me):
        """A command using progress must not also get the generic acknowledgement before admission."""
        if not self.guest_dm_progress or m.get("chat_kind") != "dm":
            return False
        found = self._guest_request(m, me)
        return found is not None and found[0] == "agent"

    def _show_guest_progress(self, m, message):
        guest = message.get("guest") or {}
        return (self.guest_dm_progress and m.get("chat_kind") == "dm" and guest.get("trigger") == "agent"
                and guest.get("version") in (2, 3) and not m.get("chat_kind_unknown")
                and not m.get("recalled") and not m.get("deleted") and not self._is_excluded(m["chat"], "dm")
                and self.guest_rules.mode_for(m["sender"], m["chat"], False) in ("auto", "all_confirm"))

    def _maybe_guest_dm(self, m, prior_chat=None, generation=None, account=None):
        """Hands one live, fresh, allowlisted visitor trigger to the hub. _on_live is the only caller, so history
        catch-up cannot invoke it. Unlike the owner path this gathers no prior messages, members, quote or images."""
        if not self._generation_active(generation, account):
            return
        if account is None:
            with self._lock:
                if generation is None and self._signed_in:
                    generation = self._account_gen
                me = self._account_id
        else:
            me = account
        if not me:
            return
        found = self._guest_request(m, me)
        # A message from somebody else cannot be in the owner's one-member self-chat. If a push already verified that
        # chat id, exclude it as well; never create or query a self-chat just to decide whether a DM may be a guest.
        if found is None or self._own_chats.get(me) == m["chat"]:
            return
        guarded = self._guarded_guest(m)
        if guarded:
            kind, blocked = self._resolve_trusted_chat_kind(m, False, prior_chat, generation=generation)
            if blocked or not kind or kind != m.get("chat_kind") or not self._generation_active(generation, me):
                return
        trigger, request = found
        if self._guest_quote_request(m) and self._guest_human_reply_exists(
                m, str(m.get("root") or ""), me):
            return
        if not self._generation_active(generation, me):
            return
        message = {
            "id": m["id"], "text": request or (AGENT_EMPTY % self.prefix),
            "chat_id": m["chat"], "chat_kind": "direct", "owner": False,
            "guest": {"version": 1, "sender_id": m["sender"], "chat_id": m["chat"],
                      "trigger": trigger, "request_id": m["id"]},
        }
        # v1 can acknowledge a policy refusal. Only v2+ distinguishes it from admission.
        if guarded or (self.guest_dm_progress and trigger == "agent" and m.get("chat_kind") == "dm"):
            message["guest"]["version"] = 3 if self.guest_rules.active else 2
        if m.get("chat_kind") == "group":
            message["chat_kind"] = "group"
            message["topic_root"] = m["root"] if m.get("in_topic") else m["id"]
        elif m.get("in_topic"):
            # DM admission already excludes main-stream quotes here. Only route to a root kept in this chat.
            root = str(m["root"]).strip()
            if self._same_chat_message(m["chat"], root) is not None:
                message["topic_root"] = root
        if self.guest_pace is not None:
            self.guest_pace.offer(m, trigger, request, message, account=me, generation=generation)
            return
        threading.Thread(
            target=self._hand_over_guest, args=(m, message),
            kwargs={"generation": generation, "account": me}, daemon=True,
        ).start()

    def _hand_over_guest(self, m, message, paced=False, generation=None, account=None):
        """True once the hub took the request, False when it will not be answered. A paced request also stops when the
        owner takes the conversation over between two tries, and is None when the hub is busy with an earlier one."""
        with self._lock:
            if generation is None and self._signed_in:
                generation = self._account_gen
            me = self._account_id if account is None else account
        if not me or not self._generation_active(generation, me):
            return False
        for wait in AGENT_RETRY_SECONDS + [None]:
            if not self._generation_active(generation, me):
                return False
            if paced and self.guest_pace.yielded(m["id"]):
                return False
            try:
                self.hub.call(CHANNEL + "receive", {"contribution": ID, "message": message})
            except Exception as e:
                if isinstance(e, RpcError) and e.code == "guest_topic_ignored":
                    return False
                if paced and isinstance(e, RpcError) and e.code == GUEST_BUSY:
                    return None
                if wait is None:
                    self._log("handing a guest request to the hub failed: %s" % type(e).__name__)
                    if (isinstance(e, RpcError) and e.code == GUEST_START_REFUSED and e.message.strip()
                            and self._generation_active(generation, me)
                            and not (paced and self.guest_pace.yielded(m["id"]))):
                        self._send_guest_refusal(m, e.message.strip(), account=me, generation=generation)
                    return False
                time.sleep(wait)
            else:
                # Only a successful handover for the still-active original session opens the local answer guard.
                with self._session_lock:
                    if not self._generation_active(generation, me):
                        return False
                    try:
                        progress = self._show_guest_progress(m, message) and not self.store.guest_request(m["id"])
                        self.store.register_guest_request(
                            m["id"], m["chat"], m["sender"], m.get("at") or time.time(), account=me,
                        )
                        if progress and generation is not None and not self._closed:
                            self._start_guest_progress(m["id"], me, generation)
                    except Exception as e:
                        self._log("recording a guest request failed: %s" % type(e).__name__)
                return True

    def _send_guest_refusal(self, m, reason, account=None, generation=None):
        """Tell the visitor, once and under their request, why the hub did not start their conversation."""
        if account is None:
            with self._lock:
                me = self._account_id
        else:
            me = account
        if not me or not self._generation_active(generation, me):
            return
        root = (m.get("root") or "").strip()
        in_topic = root not in ("", "0") and self._in_topic(m, root)

        def send():
            return self._channel_out("guest-refusal:" + m["id"], m["chat"],
                                     _append_reply_suffix(reason, self.guest_suffix),
                                     root if in_topic else m["id"], reply_in_thread=in_topic, account=me)
        try:
            if self.guest_pace is None:
                send()
                return
            with self.guest_pace.sending(m) as sent:
                sent(send().get("message_id") or "")
        except (RpcError, sqlite3.Error) as error:
            self._log("telling a guest their request was refused failed: %s" % type(error).__name__)

    def _send_command_ack(self, m, ack, account=None, command_reply_in_thread=None):
        if not account:
            with self._lock:
                account = self._account_id
        target, reply_in_thread = self._reply_target(m, command_reply_in_thread)
        try:
            if reply_in_thread:
                # The historical acknowledgement is a plain reply anchored to the request (or its topic root).
                self._channel_out("command-ack:" + m["id"], m["chat"], ack, target, account=account, parent=m["id"])
            else:
                # Threading is off (globally or for this command): quote the request in the main chat stream.
                self._channel_out("command-ack:" + m["id"], m["chat"], ack, target,
                                  reply_in_thread=False, account=account)
        except (RpcError, sqlite3.Error) as error:
            self._log("custom command acknowledgement failed: %s" % type(error).__name__)

    def _hand_over(self, m, request, trigger=None, custom_thread="", ack="", fields=None, include_context=True,
                   trusted_scope="", command_reply_in_thread=None, generation=None, account=None, pending_id=""):
        trigger = trigger or self.prefix
        with self._lock:
            if generation is None and self._signed_in:
                generation = self._account_gen
            me = self._account_id if account is None else account
        if not self._generation_active(generation, me):
            return False
        if ack:
            self._send_command_ack(m, ack, account=me, command_reply_in_thread=command_reply_in_thread)
        if not self._generation_active(generation, me):
            return False
        reacted = self._start_progress_reaction(me, m["id"], m["id"])
        handed = False
        terminal_failure = False
        try:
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
            fold_key = _reaction_fold_key(
                m["id"], message.get("chat_id"), message.get("chat_kind"), message.get("topic_id"), thread
            )
            if fold_key:
                self.store.set_active_reaction_fold_key(me, m["id"], fold_key)
            if not self._generation_active(generation, me):
                return False
            members = self._chat_member_count(m) if message.get("chat_id") else 0
            if members:
                message["chat_members"] = members
            if include_context:
                context = self._agent_context(m, trigger, trusted_scope=trusted_scope, generation=generation)
            elif trusted_scope:
                context = self._trusted_requester_notice(m, trusted_scope)
            else:
                context = None
            if self.perspective.enabled:
                perspective_block = build_perspective_section(
                    self.perspective,
                    surface="agent",
                    reply_suffix=self.suffix,
                    log=self._log,
                )
                if perspective_block:
                    context = (context.rstrip() + "\n\n" + perspective_block) if context else perspective_block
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
            if not self._generation_active(generation, me):
                return False
            images = self._agent_images(m, parent if parent and parent["id"] != m["id"] else None, root)
            if images:
                message["images"] = images
            handed = self._channel_receive(ID, message, trigger, generation, me, stop=self._close_event)
            if not handed and not self._close_event.is_set() and self._generation_active(generation, me):
                # Retries were exhausted while the session and process stayed alive: terminal failure.
                terminal_failure = True
            return handed
        finally:
            if pending_id and (handed or terminal_failure):
                try:
                    self.store.delete_pending_agent_handover(pending_id)
                except sqlite3.Error as error:
                    self._log("clearing pending /agent handover failed: %s" % type(error).__name__)
            if not handed:
                self._abort_progress_reaction(me, m["id"], m["id"], generation, reacted)

    def _channel_receive(self, contribution, message, what, generation, account, stop=None):
        """Hands message to the hub on one of the extension's channels, trying again when the call fails, until stop is
        set. True once the hub has it."""
        for wait in AGENT_RETRY_SECONDS + [None]:
            if stop is not None and stop.is_set() or not self._generation_active(generation, account):
                return False
            try:
                # The hub keeps each message id once: handing it over again after a cut-off call answers it once.
                self.hub.call(CHANNEL + "receive", {"contribution": contribution, "message": message})
                return True
            except Exception as e:
                if wait is None:
                    self._log("handing %s to the hub failed: %s" % (what, type(e).__name__))
                    return False
                if stop is None or time.sleep is not _REAL_SLEEP:
                    time.sleep(wait)
                else:
                    stop.wait(wait)

    def _same_chat_message(self, chat, msg_id):
        """A stored message by id only when it belongs to chat, preventing cross-chat leaks."""
        msg_id = str(msg_id or "").strip()
        if not msg_id or msg_id == "0":
            return None
        row = self.store.message(msg_id)
        if row is None or str(row.get("chat") or "") != str(chat):
            return None
        return row

    def _fill_missing(self, m, ids, kind=""):
        """Fetches referenced messages not yet in the local store by id, keeping only rows from m's chat.
        Best effort: the request continues without them on failure. With kind, one that says its chat is of another
        kind raises ChatKindConflict and none is kept."""
        missing = [str(x).strip() for x in dict.fromkeys(ids) if x and str(x).strip() not in ("", "0")]
        missing = [x for x in dict.fromkeys(missing) if not self.store.message(x)]
        if not missing or not self._signed_in or not hasattr(self.backend, "messages_by_ids"):
            return
        try:
            rows = [found for found in self.backend.messages_by_ids(m["chat"], missing) or []
                    if isinstance(found, dict) and str(found.get("chat") or "") == str(m["chat"])]
            refuse_other_kind(rows, kind)
            for found in rows:
                self.on_message(found)
        except ChatKindConflict:
            raise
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

    def _matches_hook(self, m):
        """Whether m matches an enabled command hook prefix without executing or claiming it."""
        hooks = self.hooks
        if hooks is None or not hooks.enabled:
            return False
        return any(hooks.match(source) is not None for source in _command_texts(m))

    def _maybe_hook(self, m, generation=None, account=None):
        """Hands the user's own fresh message starting with a hook command to the hook, once per message id. True when
        it was one, delivered now or before: then it is not an /agent request too, even with a self-mention in it. The
        same guards as /agent: someone else's message, an old one, fetched history and our own answers never count."""
        hooks = self.hooks
        if hooks is None or not hooks.enabled or not self._generation_active(generation, account):
            return False
        if account is None:
            me = self._own_fresh(m)
        else:
            me = (
                account
                if account and m.get("sender") == account and m.get("type") in AGENT_TYPES
                and time.time() - (m.get("at") or 0) <= AGENT_FRESH_SECONDS
                else ""
            )
        if not me:
            return False
        if self._is_outgoing(m):
            return False
        found = None
        for source in _command_texts(m):
            found = hooks.match(source)
            if found is not None:
                break
        if found is None or not self._generation_active(generation, me):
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
        if isinstance(answer, dict) and "forward" in answer:
            if self._hook_forward(m, me, answer, in_topic):
                return
            answer = answer["failed"]
        if isinstance(answer, dict) and "post" in answer:
            text, render = answer["text"], (lambda post=answer["post"]: {"post": post})
        else:
            text, render = answer, None
        try:
            self._channel_out(HOOK_REPLY_KEY + m["id"], m["chat"], text, root if in_topic else m["id"],
                              reply_in_thread=in_topic, account=me, render=render)
        except (RpcError, sqlite3.Error) as error:
            self._log("command hook answer not posted (%s)" % type(error).__name__)

    def _hook_forward(self, m, me, answer, in_topic):
        """Forwards the known message a command hook target asked for into the command's own chat (into its topic when
        the command was in one), as the user, at most once per command (its send key). Only a target that lists the
        message's chat in forward_from may ask, never for a system, recalled or deleted message, and never to another
        chat. False when nothing was forwarded for certain: the caller then posts the target's failure line."""
        row = self.store.message(answer["forward"])
        if (row is None or row["chat"] not in answer["forward_from"] or row["type"] == "SYSTEM"
                or row.get("recalled") or row.get("deleted")):
            self._log("command hook forward refused: not a known message of an allowed chat")
            return False
        key = HOOK_REPLY_KEY + m["id"]
        owner = secrets.token_hex(16)
        claimed, _ = self.store.claim_send(key, account=me, owner=owner)
        if not claimed:
            return True
        thread = None
        if in_topic:
            thread = str(m.get("topic_id") or m.get("root") or "").strip() or None
        # The copy that comes back is the user's own message: it must not start a command (_is_outgoing).
        texts = frozenset(source.rstrip() for source in _command_texts(row) if source.rstrip())
        echo_entry = {"account": me, "chat": m["chat"], "texts": texts, "matched": False, "expires": None} if texts else None
        with self._session_lock:
            if not self._signed_in or self._account_id != me:
                self.store.release_send(key, owner=owner)
                self._log("command hook forward not sent: signed out")
                return True
            if echo_entry is not None:
                now = time.time()
                with self._lock:
                    self._pending_forward_echoes = [
                        e for e in self._pending_forward_echoes if e["expires"] is None or e["expires"] > now
                    ][-255:]
                    self._pending_forward_echoes.append(echo_entry)
            try:
                out = self.forward_message(row["id"], m["chat"], thread_id=thread)
            except (SendPreparationError, SendRejectedError) as error:
                if echo_entry is not None:
                    with self._lock:
                        self._pending_forward_echoes = [e for e in self._pending_forward_echoes if e is not echo_entry]
                self.store.release_send(key, owner=owner)
                self._log("command hook forward not sent (%s)" % type(error).__name__)
                return False
            except Exception as error:
                # The gateway may have forwarded it (including a zero-status response without payload): keep the claim
                # so it is never forwarded twice, and keep echo suppression active in case a copy arrives.
                if echo_entry is not None:
                    with self._lock:
                        if not echo_entry["matched"]:
                            echo_entry["expires"] = time.time() + AGENT_FRESH_SECONDS
                self._log("command hook forward result unknown (%s)" % type(error).__name__)
                return True
            ident = str((out or {}).get("message_id") or "").strip()
            self.store.finish_send(key, ident or HOOK_FORWARDED, owner=owner)
            if echo_entry is not None:
                with self._lock:
                    if ident:
                        self._pending_forward_echoes = [e for e in self._pending_forward_echoes if e is not echo_entry]
                    elif not echo_entry["matched"]:
                        echo_entry["expires"] = time.time() + AGENT_FRESH_SECONDS
        self._dirty.set()
        return True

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
        parent = self._same_chat_message(m["chat"], m["parent"]) if hooks.quote and m.get("parent") else None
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

    def _chat_members_cached(self, chat_id, limit=100, ttl=MEMBERS_CACHE_SECONDS, strict=False, session=None):
        """Fetches and caches members (humans and bots) of a group chat, for the session signed in now or the one given.
        When they cannot be known there are none, or with strict an exception says so. Once the given session is over
        that is always an exception."""
        now, asking = time.time(), session or self._session()
        try:
            with self._lock:
                self._require_session(asking)
                cached = self._members_cache.get(chat_id)
                if cached and now - cached[0] < ttl:
                    _, fetched_limit, members = cached
                    if fetched_limit >= limit or len(members) < fetched_limit:
                        return list(members[:limit])
            if not hasattr(asking.backend, "chat_members"):
                raise LookupError("the members are not known")
            members = self._ask(asking, "chat_members", chat_id, limit=limit) or []
            with self._lock:
                self._require_session(asking)
                prev = self._members_cache.get(chat_id)
                if members and (not prev or prev[1] <= limit or now - prev[0] >= ttl):
                    now_put = time.time()
                    _cache_put(self._members_cache, chat_id, (now_put, limit, list(members)),
                               now_put, ttl, MEMBERS_CACHE_MOST)
        except SessionOver:
            if session is not None or strict:
                raise
            return []
        except Exception as e:
            self._log("fetching chat members failed: %s" % type(e).__name__)
            if strict:
                raise
            return []
        # Only backfill missing canonical real names; never overwrite global names with per-group nicknames.
        for item in members:
            uid = str(item.get("id") or "")
            real_name = (item.get("real_name") or "").strip()
            if uid.isdigit() and real_name and not self.store.name(uid):
                self._learn_name(asking, uid, real_name)
        return list(members[:limit])

    def _learn_name(self, session, user, name):
        """Keeps a name for everybody, unless the session that came upon it is over."""
        with self._lock:
            if self._session_is(session.generation, session.account):
                self.store.set_name(user, name)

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
        try:
            return self._chat_facts(chat_id)[0]
        except SessionOver:
            return 0
        except Exception as e:
            self._log("reading the chat's member count failed: %s" % type(e).__name__)
            return 0

    def _chat_facts(self, chat_id, session=None):
        """What Feishu's chat info says of a chat: (member count, oc_… id, kind, whether it is a topic group), each 0, ""
        or None when it does not say. Asks at most once per chat every MEMBERS_CACHE_SECONDS, except after a failure, for
        the session signed in now or the one given, and raises SessionOver when that is over. An answer about another chat
        raises ChatKindConflict and is not kept. This may take a request: never call it under a lock."""
        chat_id = str(chat_id or "").strip()
        if not chat_id:
            return 0, "", "", None
        now, session = time.time(), session or self._session()
        with self._lock:
            self._require_session(session)
            count, named = self._member_counts.get(chat_id), self._open_chat_ids.get(chat_id)
            if count and named and now - min(count[0], named[0]) < MEMBERS_CACHE_SECONDS:
                return (count[1], *named[1:])
        info = self._ask(session, "chat_info", chat_id) or {}
        if str(info.get("id") or chat_id) != chat_id:
            raise ChatKindConflict("the answer is about another chat")
        count = info.get("members")
        count = count if type(count) is int and count > 0 else 0
        topic = info.get("topic")
        named = (str(info.get("open_chat_id") or "").strip(), str(info.get("kind") or ""),
                 topic if isinstance(topic, bool) else None)
        with self._lock:
            self._require_session(session)
            _cache_put(self._member_counts, chat_id, (now, count), now, MEMBERS_CACHE_SECONDS, MEMBERS_CACHE_MOST)
            _cache_put(self._open_chat_ids, chat_id, (now, *named), now, MEMBERS_CACHE_SECONDS, MEMBERS_CACHE_MOST)
        return (count, *named)

    def _chat_identity(self, chat_id, session=None):
        """A chat's oc_… id, its kind and whether it is a topic group as Feishu says them now, "" or None for what cannot
        be asked or is not said. Raises ChatKindConflict when the answer is about another chat, and SessionOver when the
        given session is over."""
        try:
            return self._chat_facts(chat_id, session)[1:]
        except ChatKindConflict:
            raise
        except SessionOver:
            if session is not None:
                raise
            return "", "", None
        except Exception as e:
            self._log("reading a chat's open_chat_id failed: %s" % type(e).__name__)
            return "", "", None

    def _chat_open_id(self, chat_id):
        """A group's or direct chat's oc_… id, "" when there is none for certain. It may take a request, like _chat_facts."""
        try:
            open_id, said, _ = self._chat_identity(chat_id)
        except ChatKindConflict:
            return ""
        stored = _plain((self.store.chat(str(chat_id)) or {}).get("kind") or "")
        return open_id if not said or not stored or said == stored else ""

    def _trusted_requester_notice(self, m, trusted_scope):
        stored = self.store.message(m["id"]) if m.get("id") else None
        name = ((stored or {}).get("sender_name") or m.get("sender_name")
                or self.store.name(str(m.get("sender") or "")) or "")
        return format_trusted_requester_context(m, name, trusted_scope)

    def _agent_context(self, m, trigger=None, *, trusted_scope="", generation=None):
        """Where the request was written, for the assistant: the chat (its name, or the other person in a direct chat),
        its ids and kind, the actual requester notice when triggered by a trusted non-owner sender, the group's
        members, and what was said there just before: inside a topic, the topic's root message and the replies before
        the request; elsewhere, the chat's latest messages."""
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
        open_id = self._chat_open_id(m["chat"])
        id_line = "chat_id=%s chat_kind=%s" % (m["chat"], routing.get("chat_kind") or ("direct" if chat_kind == "dm" else "group"))
        if open_id:
            id_line += " open_chat_id=%s" % open_id
        lines.append(id_line)
        if routing.get("topic_id"):
            lines.append("topic_id=%s（话题根消息 id=%s）" % (routing["topic_id"], topic_root or routing["topic_id"]))
        if trusted_scope:
            lines.append(self._trusted_requester_notice(m, trusted_scope))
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
            return head + self._topic_context(m, topic_root, routing["topic_id"], where, trigger,
                                              trusted_scope=trusted_scope, generation=generation)
        before = [x for x in self.store.messages(m["chat"], m.get("position") or 0, AGENT_CONTEXT_MESSAGES) if x["id"] != m["id"]]
        if not before:
            return head + "这条 %s 写在%s里。" % (trigger, where)
        return head + "这条 %s 写在%s里，之前的 %d 条消息：\n%s" % (trigger, where, len(before), "\n".join(_line(x) for x in before))

    def _topic_context(self, m, root, topic, where, trigger, *, trusted_scope="", generation=None):
        """A topic request's context: the topic's root message and the replies written in the topic before it."""
        out = "这条 %s 写在%s的一个话题里。" % (trigger, where)
        first = self._same_chat_message(m["chat"], root)
        at = m.get("at") or time.time()
        rows = self.store.topic_messages(m["chat"], root, 0, AGENT_CONTEXT_MESSAGES * 5)
        before = [x for x in rows if x["id"] not in (m["id"], root) and x["type"] != "SYSTEM" and (x["at"] or 0) <= at]
        cards = self._read_topic_cards(m, root, topic, at, trusted_scope=trusted_scope, generation=generation)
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

    def _read_topic_cards(self, m, root, topic, before, *, trusted_scope="", generation=None):
        read = getattr(self.backend, "topic_cards", None)
        if read is None:
            return []
        # Account transitions take this lock too. Sending in the same account uses its own lock.
        with self._history_lock:
            if not self._signed_in or not m.get("at"):
                return []
            if trusted_scope:
                if generation is not None and self._account_gen != generation:
                    return []
            elif m.get("sender") != self._account_id:
                return []
            try:
                return read(m["chat"], root, topic, m["id"], before, AGENT_CONTEXT_MESSAGES * 2)
            except Exception as error:
                self._log("reading topic cards failed: %s" % type(error).__name__)
                return []

    def channel_reply(self, params):
        return self.channel_send(dict(params, is_async_reply=True))

    # External-delivery extension point (see docs/extensions/extensions.md "Exported extension points").
    OUTBOUND_SENDER_POINT = "outbound_sender"

    def set_outbound_contributions(self, contributions):
        """Track the extensions registered at the outbound_sender point, with the invoke_path each registered
        endpoint calls at (initialize and change events). Only items carrying a path can be invoked."""
        items = (contributions or {}).get(self.OUTBOUND_SENDER_POINT) or []
        targets = []
        for entry in items:
            if not isinstance(entry, dict):
                continue
            ext = str(entry.get("extension") or "").strip()
            contribution = entry.get("item")
            if not ext or not isinstance(contribution, dict):
                continue
            path = contribution.get("invoke_path")
            if not isinstance(path, str):
                continue
            if not path.startswith("/") or len(path) > 200:
                continue
            target = (ext, path)
            if target not in targets:
                targets.append(target)
        with self._outbound_lock:
            if targets != self._outbound_target_items:
                self._outbound_target_items = targets
                self._log("outbound sender registrations: %s"
                          % (", ".join("%s%s" % (ext, path) for ext, path in targets) if targets else "none"))

    def _outbound_targets(self):
        with self._outbound_lock:
            return list(self._outbound_target_items)

    @staticmethod
    def _outbound_summary(text):
        return " ".join((text or "").split())[:HOOK_SUMMARY_MOST]

    def _invoke_url(self, extension, invoke_path):
        """The Hub route that forwards to the registered endpoint; empty when this start gave no Hub entry."""
        if not self.hub_url or not self.hub_token:
            return ""
        return "%s/api/v1/extensions/%s%s" % (
            self.hub_url, quote(extension, safe=""), invoke_path)

    def _start_invoke(self, key, offer, extension, invoke_path, deadline):
        """POST the offer once in a daemon thread, so the network wait neither holds a lock nor occupies the
        receive/RPC reader. The thread settles the delivery from the response; the caller waits on the same event."""
        thread = threading.Thread(
            target=self._invoke_sender,
            args=(key, offer, extension, invoke_path, deadline),
            name="outbound-invoke:%s" % key, daemon=True)
        thread.start()

    def _invoke_sender(self, key, offer, extension, invoke_path, deadline):
        """Deliver one offer by direct POST and classify the response.

        A definite answer (ok:false or the Hub's extension_not_called) settles the delivery failed and lets larkx
        send at once. Any other failure is unknown: the offer stays open for read-back until the deadline.
        """
        if deadline - time.time() <= 0:
            return  # The deadline passed before the thread could POST; the wait closes the offer itself.
        url = self._invoke_url(extension, invoke_path)
        if not url:
            self._settle_invoke_failure(key)
            return
        body = json.dumps(offer, ensure_ascii=False).encode("utf-8")
        headers = {"Content-Type": "application/json", "Authorization": "Bearer " + self.hub_token}
        try:
            # Lazy import: hooks imports the backend layer, not the connector.
            from . import hooks
            status, _content_type, data = hooks.fetch_answer(
                url, body, headers, deadline - time.time())
        except Exception:
            # Timeout, dropped connection, redirect, oversized or cut body: nothing proves whether it was sent.
            return
        self._handle_invoke_response(key, status, data)

    def _handle_invoke_response(self, key, status, data):
        # An over-long body is not parsed: it cannot be a trustworthy answer, so the outcome stays unknown.
        from . import hooks
        if len(data) > hooks.ANSWER_MOST:
            return
        parsed = None
        if isinstance(data, (bytes, bytearray)) and data:
            try:
                parsed = json.loads(bytes(data).decode("utf-8"))
            except (UnicodeDecodeError, ValueError):
                parsed = None
        code = ""
        if isinstance(parsed, dict) and isinstance(parsed.get("code"), str):
            code = parsed["code"]
        # The Hub answers extension_not_called before forwarding; a contributor returning it is treated the same.
        if code == EXTENSION_NOT_CALLED:
            self._settle_invoke_failure(key)
            return
        if status != 200 or not isinstance(parsed, dict) or type(parsed.get("ok")) is not bool:
            # A non-200 status, invalid JSON or a non-boolean ok is not a definite failure: wait for read-back/deadline.
            return
        if parsed["ok"] is False:
            self._settle_invoke_failure(key)
            return
        message_id = parsed.get("message_id")
        message_id = message_id[:128] if isinstance(message_id, str) and message_id.strip() else ""
        sent_text = parsed.get("text")
        with self._outbound_lock:
            row = self.store.outbound_delivery(key)
        fingerprint = sent_fingerprint(sent_text, row) if isinstance(sent_text, str) and row is not None else ""
        with self._outbound_lock:
            confirmed = self.store.settle_outbound_delivery(
                key, "succeeded", message_id=message_id, fingerprint=fingerprint)
            if confirmed is not None:
                self._wake_deliveries([key, *confirmed])

    def _settle_invoke_failure(self, key):
        """A definite 'not sent': end the offer as failed so the waiting caller sends the answer itself at once.
        A settlement past the deadline returns None and wakes nothing, as the deadline wait ends it itself."""
        with self._outbound_lock:
            confirmed = self.store.settle_outbound_delivery(key, "failed")
            if confirmed is not None:
                self._wake_deliveries([key, *confirmed])

    def _wake_deliveries(self, refs):
        for ref in refs:
            if ref in self._outbound_waits:
                self._outbound_waits[ref].set()

    def _external_body_blocked(self, request, text):
        """True when an unsuffixed echo of this body would itself start a command, hook or route, or has the user's own
        name after an @. Whether a mention in it is the user's is seen where the mentions are resolved, once for that and
        for the offer (_offer_answer)."""
        if not (text or "").strip():
            return True
        msg_type = str(request.get("type") or "TEXT")
        for source in _command_texts_for(msg_type, text):
            if agent_request(source, self.prefix) is not None:
                return True
            if self.hooks is not None and self.hooks.enabled and self.hooks.match(source) is not None:
                return True
            for rule in self.routes.values():
                if rule.key and rule.options.get("direct") and agent_request(
                        source, rule.command, normalized=True) is not None:
                    return True
            for thread in self.command_threads:
                if agent_request(source, thread.command, normalized=True) is not None:
                    return True
        with self._lock:
            name = self._account
        return bool(self.mention and name and _mention_spans(text, name))

    def _await_delivery(self, key, deadline):
        """Own the registered wait for key: the confirmed send result, or None with the delivery closed."""
        self._outbound_waits[key].wait(max(0.0, deadline - time.time()))
        with self._outbound_lock:
            del self._outbound_waits[key]
            # Only an offer not confirmed is closed: the POST response or an echo may have come in as the wait timed out.
            ended = self.store.expire_outbound_delivery(key)
            row = self.store.outbound_delivery(key)
            if row["state"] == "closed" and not ended:
                raise RpcError(_UNKNOWN_SEND)  # Another process has taken the send over.
            return (row["message_id"] or EXTERNAL_SEND_RESULT) if row["state"] == "succeeded" else None

    def _resume_delivery(self, key, account, owner):
        """After a restart, finish the wait an earlier process left and take over its claim.

        Returns (True, result) like _await_delivery, at once when a failure was reported before anyone asked again, or
        (False, None) when this process already waits for key or larkx may have started to send the answer itself; the
        unfinished claim then stays an unknown send.
        """
        with self._outbound_lock:
            row = self.store.outbound_delivery(key)
            if row is None or row["state"] == "closed" or key in self._outbound_waits:
                return False, None
            if row["state"] == "failed":
                return self.store.take_over_failed_send(key, account, owner), None
            self._outbound_waits[key] = threading.Event()
            if row["state"] == "succeeded":
                self._wake_deliveries([key])
        result = self._await_delivery(key, row["deadline"])
        self.store.reclaim_send(key, account, owner)
        return True, result

    def _offered_place(self, key):
        """Where key was offered, if it ever was: the Place with the message it answers, whether that is in a topic and
        what was known of the group. A sender that may have sent it after all did so there, and larkx's own message goes to
        the same place, also after a restart."""
        row = self.store.outbound_delivery(key)
        if row is None or not row["anchor"]:
            return None
        topic_group = None if row["topic_group"] is None else bool(row["topic_group"])
        if row["anchor"] == MAIN_STREAM:
            return Place(row["request"], False, topic_group)
        return Place(row["anchor"][len("topic:"):], True, topic_group)

    def _external_deliver(self, key, session, request, body, place, command_reply_in_thread, verify_before_offer=None):
        """Hand one answer to the single registered sender, once per ref, and wait for its response or read-back.

        Returns the confirmed send result, or None when larkx must send the regular suffix message, which it does only
        for the session and claim of this request, and with it the Place of the answer: an echo counts only there, and
        larkx itself answers in the same one. That is the given place unless Feishu, asked only when there is one
        registered sender, says that the chat is a topic group. Preparing the offer and waiting stay outside
        _session_lock and _outbound_lock; the POST runs on its own thread.
        """
        offer = row = None
        try:
            targets = self._outbound_targets()
            if len(targets) == 1:
                target = targets[0]
                place = self._answer_place(session, request, command_reply_in_thread)
                offer, row = self._offer_answer(
                    key, session, request, body, place, verify_before_offer, target)
        except RpcError:
            raise  # The request may not be answered any more, by anyone.
        except Exception as e:
            self._log("preparing an external send failed: %s" % type(e).__name__)
            if self.store.outbound_delivery(key) is not None:
                raise
            offer = row = None  # Nothing was handed out: larkx sends the answer itself.
        if offer is None:
            self._require(session)
            return None, place
        # The POST thread was started while the offer locks were held; it settles the wait itself.
        result = self._await_delivery(key, row["deadline"])
        return result, place

    def _session(self):
        """The session signed in now, with the backend as it is for that session: the client is only ever replaced while
        nobody is signed in. An answer that takes long to prepare asks Feishu through this and through nothing else, and
        a backend whose answers take several requests looks at the session before each of them."""
        with self._lock:
            session, bound = Session(self._account_id, self._account_gen, self.backend), getattr(self.backend, "bound", None)
            return session if bound is None else session._replace(backend=bound(lambda: self._require(session)))

    def _require_session(self, session):
        """Raises SessionOver once the session is over, also when the same account is signed in again. Caller holds
        _lock."""
        if not self._session_is(session.generation, session.account):
            raise SessionOver(SESSION_CHANGED_ERROR)

    def _require(self, session):
        with self._lock:
            self._require_session(session)

    def _ask(self, session, question, *args, **more):
        """Asks Feishu in the given session and in no other. Raises SessionOver once it is over, which Feishu may be the
        first to say, before the long connection notices. Without a session, whoever is signed in now asks. What to do with
        an answer that comes after the session is up to the caller."""
        if session is None:
            return getattr(self.backend, question)(*args, **more)
        self._require(session)
        try:
            return getattr(session.backend, question)(*args, **more)
        except self.backend.Expired as error:
            raise SessionOver(SIGNED_OUT_ERROR) from error

    def _answer_place(self, session, request, command_reply_in_thread):
        """Where the answer to a request goes, decided once for the offer, its read-back and larkx's own message. While
        the mode of the chat is not known, an answer that would go elsewhere in a topic group is not offered."""
        try:
            open_chat_id, said_kind, topic_group = self._chat_identity(request["chat"], session)
            kind = _plain(self._verify_reaction_chat_kind(request, confirmed_kind=said_kind))
        except ChatKindConflict:
            open_chat_id, said_kind, topic_group, kind = "", "", None, ""
        if kind == "dm":
            topic_group = False
        elif topic_group is None:
            topic_group = self._topic_group_by_messages(request, session)
        modes = (False, True) if topic_group is None else (topic_group,)
        places = [self._reply_target(request, command_reply_in_thread, mode) for mode in modes]
        why = ""
        if not kind:
            why = "what is known about the chat is contradictory"
        elif places[0] != places[-1]:
            # In a topic group a message without a target opens a topic of its own, and a quote belongs to a topic.
            why = "whether the chat is a topic group is not known"
        if why:
            self._log("external send skipped: %s" % why)
        return Place(*places[0], topic_group, said_kind, open_chat_id, offered=not why)

    def _topic_group_by_messages(self, request, session):
        """Whether the chat of a group request is a topic group when its chat info does not say: a topic's replies have a
        position there and in no other group. None when that is not known either."""
        position = request.get("position") or 0
        if position < 0:
            return False
        if position > 0 and request.get("in_topic") or self._is_thread_chat(request["chat"], session):
            return True
        return None

    def _offer_answer(self, key, session, request, body, place, verify_before_offer, target):
        """Persist the answer for the sole registered sender and return its offer and delivery row, or (None, None) when
        nothing is handed out.

        The offer names the chat, the message and the people by Feishu's own numeric ids, which its id exchange turns into
        those of the official API. What is not certain is not offered: larkx then sends the answer itself. All that may
        ask Feishu comes first and outside the locks. From the last look at the session until the delivery is persisted,
        _lock keeps it from ending in any way, an expiry the long connection reports included; it is the innermost of the
        connector's locks. The offer says what the store does in the transaction that persists it, so a recall or a
        message that contradicts the chat's kind counts until the last moment.
        """
        chat, target_id, in_thread = request["chat"], place.target, place.in_thread
        # A ref already has a delivery record (a closed/failed attempt, or a restart): never hand it out twice.
        if self.store.outbound_delivery(key) is not None:
            return None, None
        if not place.offered or not echo_fingerprints(body):
            return None, None
        if self._external_body_blocked(request, body):
            self._log("external send skipped: body triggers a self command")
            return None, None
        fetched, forgotten = None, self.store.forgotten()  # Read before Feishu is asked.
        if in_thread and self.store.message(target_id) is None:
            # The sender replies to that message wherever it is, so Feishu has to say where. Nothing of it is kept.
            fetched = self._ask(session, "message_by_id", target_id)
        fingerprint, mentions = self._expected_mentions(request, body, session)
        if session.account in mentions:
            self._log("external send skipped: the answer mentions the user")  # Its echo would start a request.
            return None, None
        if self._mentions_wake_bot(mentions, session):
            self._log("external send skipped: the answer mentions a bot")
            return None, None
        offer = {}

        def compose(now):
            stored, kept = self.store.message(request["id"]), self.store.message(target_id)
            # Each copy may know what the other does not: that the message was withdrawn, or is somewhere else.
            under = [m for m in (kept, fetched) if m is not None]
            if stored is None or not under:
                return None  # Not to be found, or pruned meanwhile, and with it whether it was recalled.
            if fetched is not None and self.store.forgotten() != forgotten:
                return None  # It may have been withdrawn since Feishu gave it, and the store does not know any more.
            kind = _plain(self._verify_reaction_chat_kind(stored, confirmed_kind=place.said_kind))

            def fits(m):
                said = m["said_kind"] if "said_kind" in m else said_kind(m)  # As stored, or as it came from Feishu.
                return (str(m["id"]), str(m["chat"])) == (target_id, str(chat)) and said in ("", kind) and m["type"] != "SYSTEM"

            if not kind or str(stored["chat"]) != str(chat) or not all(map(fits, under)):
                return None
            if in_thread and any(map(_withdrawn, under)) or verify_before_offer is not None and _withdrawn(stored):
                return None  # Nobody can reply to it any more, or larkx itself refuses to answer it.
            asked_at = stored["at"] if stored["at"] > 0 else now
            deadline = now + OUTBOUND_DEADLINE_SECONDS
            offer.update({
                "ref": key, "body": body, "chat_id": chat, "chat_kind": kind, "message_id": request["id"],
                "in_thread": bool(in_thread), "requested_at": rfc3339(asked_at), "deadline": rfc3339(deadline),
                "summary": self._outbound_summary("" if _withdrawn(stored) else stored["text"])
                or self._outbound_summary(body),
                # Empty says for certain that nobody is mentioned.
                "mention_targets": [{"id": account, "name": names[0]} for account, names in mentions.items()],
            })
            if place.open_chat_id:
                offer["open_chat_id"] = place.open_chat_id
            if in_thread:
                offer["reply_to_id"] = target_id
            return {
                "ref": key, "account": session.account, "chat": chat, "request": request["id"],
                "fingerprint": fingerprint, "anchor": "topic:" + target_id if in_thread else MAIN_STREAM,
                "topic_group": place.topic_group, "mentions": mentions, "extension": target[0],
                "created_at": asked_at, "deadline": deadline}

        with self._session_lock, self._outbound_lock:
            # The registration can change while Feishu is asked: hand over only while the same sole target is current.
            if self._outbound_target_items != [target]:
                return None, None
            # Re-check under the lock: a retry/re-entry may have persisted a row after the lock-free pre-check.
            if self.store.outbound_delivery(key) is not None:
                return None, None
            if verify_before_offer is not None:
                verify_before_offer()
            with self._lock:
                self._require_session(session)
                row = self.store.create_outbound_delivery(compose)
                if row is not None:
                    self._outbound_waits[key] = threading.Event()
                    # Start the POST while the session/outbound locks are held: logout cannot interleave between
                    # persistence and hand-over, and a start failure settles as definite non-delivery here.
                    try:
                        self._start_invoke(key, offer, target[0], target[1], row["deadline"])
                    except Exception:
                        self._settle_invoke_failure(key)
        if row is None:
            self._log("external send skipped: the request, its chat or the message to reply to cannot be confirmed")
            return None, None
        return offer, row

    def _mentions_wake_bot(self, mentions, session):
        """Whether one of these accounts is a bot while mentioning one wakes it or calls a hook (_queue_bot_mention): an echo
        that is not recognized would then ask the bot what larkx has answered. Raises when Feishu cannot be asked."""
        hooks = self.hooks
        if not mentions or not (self.bot_mention_wake or hooks and hooks.mention_targets):
            return False
        return bool(self._ask(session, "bot_identities", list(mentions)))

    def _expected_mentions(self, request, body, session):
        """The fingerprint of an answer with the mentions larkx itself would make in it, and every name larkx knows those
        people by, the one in the answer first: {account: [name, …]}. An exception when that cannot be found out: empty
        mention_targets in an offer say that the answer mentions nobody."""
        people = self._context_mentions(request, body, strict=True, session=session)
        fingerprint, found = answer_fingerprint(body, people)
        if found != {x["id"] for x in people}:
            raise ValueError("not every mention has a place in the answer")
        return fingerprint, {
            x["id"]: list(dict.fromkeys([x["name"], *self._known_names(request["chat"], x["id"])])) for x in people}

    def channel_send(self, p):
        """An answer for one /agent or reaction trigger: in the chat it was written in, under it, as the user, marked
        as written by AI. A push (kind push, no reply_to) goes only to the user's own chat with themself. A confirmed
        ref returns its message id on retry."""
        ref = p.get("ref") or ""
        if not ref:
            raise RpcError("channel.send without a ref", "invalid_params")
        session = self._session()
        me, signed_in = session.account, self._generation_active(session.generation)
        raw = (p.get("text") or "").rstrip()
        if not p.get("reply_to") and p.get("kind") == PUSH:
            if not signed_in:
                raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
            text = _append_reply_suffix(raw, self.suffix)
            return self._channel_out("channel:" + ref, None, text, None, account=me)
        reply_to = p.get("reply_to") or ""
        guest = self.store.guest_request(reply_to) if reply_to else None
        if guest is not None:
            kept = self.store.message(guest["id"])
            if (kept is None or kept["chat"] != guest["chat"] or kept["sender"] != guest["sender"]
                    or kept["sender"] == me or not me or (guest.get("account") or "") != me):
                raise RpcError("访客请求与原消息不一致", CANNOT_SEND)
            mid = guest["id"]
            try:
                result = self._guest_channel_send(p, ref, raw, guest, signed_in, me)
            except Exception:
                self._end_guest_progress(mid)
                raise
            # Holds are also kind=answer. A suppressed or unconfirmed send is never completion.
            if ref in (HOLD_NOTICE_REF + mid, "larkxdm:" + mid):
                done = ref == "larkxdm:" + mid and bool(result.get("message_id"))
                self._end_guest_progress(mid, done)
            return result
        reaction = self.store.reaction_request(reply_to) if reply_to else None
        if reaction is not None:
            request = self._verify_reaction_reply_target(reaction, me)
            default_route = self.routes.get(self.prefix.lower()) if self.routes else None
            command, route, command_route = "", (default_route if isinstance(default_route, Route) else None), None
            reaction_key = reaction["request"]
        else:
            request = self.store.message(reply_to) if reply_to else None
            if not signed_in or request is None:
                raise RpcError("没有可以回复的 %s 消息" % self.prefix, CANNOT_SEND)
            saved_delivery = self.store.agent_delivery_mode(request["id"])
            if request["sender"] == me:
                command, route, command_route = self._reply_route(request, me, saved_delivery)
            else:
                command, route, command_route = self._trusted_reply_route(request, me)
            reaction_key = request["id"]
        command_reply_in_thread = getattr(command_route, "reply_in_thread", None)
        target_root, reply_in_thread = self._reply_target(request, command_reply_in_thread, session=session)
        # Later channel_reply results keep their historical anchor. The per-turn mode belongs to the single
        # automatic final answer, not to arbitrary future asynchronous replies.
        top_level = (
            reaction is None and not p.get("is_async_reply")
            and self._top_level_delivery_allowed(request, me)
        )
        if top_level:
            target_root, reply_in_thread = None, False
        suffix = route.options.get("suffix", self.suffix).strip() if route else self.suffix
        text = _append_reply_suffix(raw, suffix)

        def render():
            route.invalidate(self.store, request, raw)
            hook = self._current_route_hook(route)
            if not hook:
                return {}
            return self._render_reply(hook, request, me, {
                "ref": ref, "route_prefix": route.command, "command_text": command, "reply_text": raw,
                "chat_id": request["chat"], "reply_to": request["id"], "root": target_root,
                "is_async_reply": bool(p.get("is_async_reply")),
            })

        def external():
            if route:
                route.invalidate(self.store, request, raw)
            verify_offer = (lambda: self._verify_reaction_reply_target(reaction, me)) if reaction is not None else None
            return self._external_deliver(
                "channel:" + ref, session, request, raw, Place(target_root, reply_in_thread), command_reply_in_thread,
                verify_before_offer=verify_offer)

        verify_send = None
        if reaction is not None:
            verify_send = lambda: self._verify_reaction_reply_target(reaction, me)
        elif top_level:
            verify_send = lambda: self._verify_top_level_delivery(request["id"], request["chat"], me)

        # An offer places the answer by the request it replies to, which a top-level group message has not.
        kind = p.get("kind", "answer") or "answer"
        offered = kind == "answer" and getattr(route, "hook", None) is None and not top_level
        out = self._channel_out(
            "channel:" + ref, request["chat"], text, target_root,
            lambda: self._context_mentions(request, text, session=session if offered else None),
            reply_in_thread=reply_in_thread, account=me,
            render=render if route else None, external=external if offered else None,
            session=session if offered else None, top_level=top_level,
            verify_top_level=verify_send,
        )
        with self._session_lock:
            if self._signed_in and self._account_id == me and kind == "answer":
                if p.get("work_pending") is True:
                    out["work_receipt"] = self._finish_progress_reaction(
                        me, request["id"], reaction_key, defer_receipt=True
                    )
                else:
                    self._finish_progress_reaction(me, request["id"], reaction_key, defer_receipt=False)
        return out

    def _verify_reaction_chat_kind(self, request, *, expected_kind="", confirmed_kind=""):
        """Shared chat-kind consistency check for hand-over, pre-send verification and external offers."""
        chat = str(request.get("chat") or "").strip()
        if not chat:
            return ""
        stored = (self.store.chat(chat) or {}).get("kind") or ""
        msg_said = request.get("said_kind") or ""
        return resolve_consistent_chat_kind(
            stored, msg_said, lambda plain: self.store.said_otherwise(chat, plain),
            expected_kind=expected_kind, confirmed_kind=confirmed_kind
        )

    def _verify_reaction_reply_target(self, reaction, me):
        """Recheck signed-in account, bound chat_id, target liveness, chat-kind consistency, exclusions and /agent
        chat filters before delivering a reaction-triggered reply."""
        with self._lock:
            if not self._signed_in or not me or self._account_id != me or (reaction.get("account") or "") != me:
                raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
        stored_chat = str(reaction.get("chat") or "").strip()
        if not stored_chat:
            raise RpcError("表情请求缺少原会话绑定，无法回复。", CANNOT_SEND)
        request = self.store.message(reaction["message"])
        if (request is None or str(request.get("chat") or "") != stored_chat
                or request.get("recalled") or request.get("deleted") or request.get("type") == "SYSTEM"):
            raise RpcError("没有可以回复的表情请求", CANNOT_SEND)
        resolved_kind = self._verify_reaction_chat_kind(request)
        if not resolved_kind:
            raise RpcError("会话类型无法确认或存在冲突，无法回复表情请求。", CANNOT_SEND)
        plain_kind = _plain(resolved_kind)
        if self._is_excluded(stored_chat, plain_kind):
            raise RpcError("该会话已被排除，无法回复表情请求。", CANNOT_SEND)
        self._refresh_routes_if_changed()
        if not self._chat_filter_allows(dict(request, chat_kind=plain_kind), "agent"):
            raise RpcError("该会话已被过滤规则禁止自动回复。", CANNOT_SEND)
        return request

    def _verify_top_level_delivery(self, request_id, chat, me):
        """Recheck the durable owner decision immediately before an unanchored group send."""
        with self._lock:
            if not self._signed_in or self._account_id != me or not me:
                raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
        request = self.store.message(request_id)
        saved = self.store.agent_delivery_mode(request_id)
        if (request is None or saved is None or request.get("sender") != me or saved.get("sender") != me
                or request.get("chat") != chat or saved.get("chat") != chat or saved.get("account") != me
                or saved.get("delivery_mode") != DELIVERY_CHAT):
            raise RpcError("顶层回复的本人请求校验失败，消息没有发出。", CANNOT_SEND)

    def _top_level_delivery_allowed(self, request, me):
        """Owner + matching account + durable explicit request + ordinary group only.

        DMs keep their established quote/topic placement. Topic groups have no ordinary
        main timeline: an unanchored send would open another topic, so they stay put.
        Unknown chat modes fail closed to the original reply strategy.
        """
        if request.get("sender") != me or not me:
            return False
        saved = self.store.agent_delivery_mode(request["id"])
        if saved is None:
            return False
        if saved.get("delivery_mode") != DELIVERY_CHAT:
            return False
        if (saved.get("account") != me or saved.get("chat") != request.get("chat")
                or saved.get("sender") != me):
            raise RpcError("顶层回复的本人请求校验失败，消息没有发出。", CANNOT_SEND)
        chat_row = self.store.chat(request["chat"]) or {}
        said_kind = str(request.get("said_kind") or "").strip().lower()
        stored_kind = str(chat_row.get("kind") or "").strip().lower()
        if said_kind == "unknown" or stored_kind == "unknown":
            return False
        chat_kind = said_kind or stored_kind
        if chat_kind != "group" or (stored_kind and stored_kind != "group") or chat_row.get("topic"):
            return False
        is_thread_chat = getattr(self.backend, "is_thread_chat", None)
        if not callable(is_thread_chat):
            return False
        try:
            return not bool(is_thread_chat(request["chat"]))
        except Exception as error:
            self._log("reading a chat's topic mode failed: %s" % type(error).__name__)
            return False

    def channel_edit(self, params):
        """An issued receipt can only finish its original request's reaction."""
        if "work_receipt" not in params:
            raise RpcError("unknown method channel.edit", "unknown_method")
        receipt = params["work_receipt"]
        if not isinstance(receipt, str) or not receipt or params.keys() - {"contribution", "work_receipt"}:
            raise RpcError("expected a receipt-only channel edit", "invalid_params")
        with self._session_lock:
            if not self._signed_in:
                raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
            me = self._account_id
            pending = self.store.pending_reaction(me, receipt)
            if pending:
                if pending["request"] is None:
                    # The issuing account can settle this receipt after signing back in.
                    raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
                req_key = pending["request"]
                target_id = pending.get("target") or req_key
                self.store.clear_reaction(me, req_key)
                self.store.remove_active_reaction(me, req_key)
                if not self.store.has_open_reactions_for_target(me, target_id):
                    request = self.store.message(target_id)
                    if request and not request.get("recalled") and not request.get("deleted"):
                        self._react_done(request["id"])
        return {}

    def _reply_route(self, request, me, saved_delivery=None):
        if (saved_delivery is not None and saved_delivery.get("account") == me
                and saved_delivery.get("chat") == request.get("chat")
                and saved_delivery.get("sender") == me and saved_delivery.get("source_text")):
            request = dict(request, text=saved_delivery["source_text"])
        if self.routes:
            resolved = self._resolve_agent_request(request, me)
            if resolved:
                command, _, rule = resolved
                if isinstance(rule, Route):
                    return command, rule, None
                # A structured agent_command_threads rule carries the optional command-level override.
                return command, None, rule
        else:
            command = self._agent_request(request, me)
            if command is not None:
                # Recover the matched structured command rule for its reply override; the command string stays the
                # primary seam (tests and callers may substitute _agent_request), so a missing rule is non-fatal.
                command_route = None
                resolved = self._resolve_agent_request(request, me)
                if resolved is not None and not isinstance(resolved[2], Route):
                    command_route = resolved[2]
                return command, None, command_route
        raise RpcError("没有可以回复的 %s 消息" % self.prefix, CANNOT_SEND)

    def _trusted_reply_route(self, request, me):
        trusted = self.store.trusted_request(request["id"])
        if (trusted is None or trusted["chat"] != request["chat"] or trusted["sender"] != request["sender"]
                or request["sender"] == me or request.get("recalled")
                or not me or (trusted.get("account") or "") != me):
            raise RpcError("没有可以回复的 %s 消息" % self.prefix, CANNOT_SEND)
        trigger = trusted.get("trigger") or self.prefix
        self._refresh_routes_if_changed()
        rule = self.routes.get(trigger.lower()) if self.routes else None
        command_text = request.get("text") or ""
        sources = list(_command_texts(request))
        mentioned = mention_request(command_text, request.get("mentions"), me)
        if mentioned is not None:
            for extra in _command_texts_for(request.get("type"), mentioned):
                if extra not in sources:
                    sources.append(extra)
        for source in sources:
            matched = match_trusted_prefix(source, trigger)
            if matched is not None:
                command_text = matched
                break
        else:
            if mentioned is not None:
                command_text = mentioned.strip()
        # The live dispatch may have matched an agent_command_threads entry instead of routes.json; recover its
        # command-level reply override for the answer's placement.
        command_route = None
        _, matched_rule = self._trusted_route_for_prefix(trigger)
        if matched_rule is not None and not isinstance(matched_rule, Route):
            command_route = matched_rule
        return command_text, rule if isinstance(rule, Route) else None, command_route

    def _reply_target(self, request, command_reply_in_thread=None, topic_group=None, session=None):
        """The message an answer goes under, and whether that is in a topic. topic_group and session as for _in_topic."""
        existing_root = (request.get("root") or "").strip()
        if existing_root == "0":
            existing_root = ""
        in_topic = self._in_topic(request, existing_root, topic_group, session)
        # A command-level boolean overrides the global switch only when explicitly configured; None keeps it.
        global_reply_in_thread = self.reply_in_thread if command_reply_in_thread is None else command_reply_in_thread
        # A request already inside a topic always stays in that topic, even when its command opts out of threading.
        reply_in_thread = in_topic or global_reply_in_thread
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
            return self._hook_failed(hook, payload, "unknown chat kind")
        generation = self._account_gen
        try:
            own = kind == "dm" and self._own_chat(account) == request["chat"]
        except RpcError:
            return self._hook_failed(hook, payload, "own chat unknown")
        if not self._signed_in or self._account_gen != generation or self._account_id != account:
            raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
        payload.update(chat_kind=kind, chat_name=chat.get("name", ""), is_own_chat=own)
        pending = (request["chat"], payload["reply_text"])
        self._sending.add(pending)
        try:
            result = hook.deliver(payload)
        except HookConfigChanged:
            if hook.fail_closed:
                return self._hook_failed(hook, payload, "routes.json changed")
            raise RpcError(ROUTES_CHANGED_ERROR, CANNOT_SEND) from None
        finally:
            self._sending.discard(pending)
        if result.pop("failed", False):
            self._log_hook_closed(payload)
        return result

    def _hook_failed(self, hook, payload, why):
        """A reply whose hook cannot even be asked: sent as it is, or closed when the hook has fail_closed."""
        result = hook.failed()
        if result.pop("failed", False):
            self._log_hook_closed(payload, why)
        return result

    def _log_hook_closed(self, payload, why="no usable answer"):
        self._log("outbound hook for %s failed (%s); reply closed by fail_closed" % (payload.get("route_prefix"), why))

    def _guest_channel_send(self, p, ref, raw, guest, signed_in, me):
        """A hub-authorized answer to a reported visitor request: text only, in that exact chat, under the request's
        topic root when it had one and otherwise quoted under the request in the main stream. No mentions or topic
        content are derived from owner context."""
        if (not signed_in or p.get("kind") != "answer" or p.get("chat_id") not in (None, "", guest["chat"])
                or p.get("chat") not in (None, "", guest["chat"]) or p.get("images")
                or p.get("files") or p.get("mentions")):
            raise RpcError("访客回复只能是回到原私聊请求的文本答案", CANNOT_SEND)
        request = self.store.message(guest["id"])
        root = str(request.get("root") or "") if request else ""
        chat = self.store.chat(guest["chat"]) or {}
        in_topic = bool(request and request.get("in_topic") and root not in ("", "0")
                        and (chat.get("kind") == "group" or ((request.get("position") or 0) < 0
                                                             and root != guest["id"])))
        # Re-check immediately before delivery (including an approved draft): the owner may have answered manually in
        # the same quote chain while the turn ran. Suppress without claiming the send key so the hub records success and
        # never retries; the last check is as close to the Feishu send as this process can get.
        if request is not None and self._guest_quote_request(request) and self._guest_human_reply_exists(request, root, me):
            self._log("guest answer suppressed: owner replied in the same quote chain")
            return {"suppressed": True}
        text = _append_reply_suffix(raw, self.guest_suffix)

        def send(render=None):
            out = self._channel_out("channel:" + ref, guest["chat"], text, root if in_topic else guest["id"],
                                    reply_in_thread=in_topic, account=me, render=render)
            self.store.mark_guest_answered(guest["id"])
            return out

        pace = self.guest_pace
        if pace is None or request is None:
            return send()
        notice = str(ref).startswith(HOLD_NOTICE_REF)
        if notice:
            self.store.mark_guest_held(guest["id"])
            pace.held(request)
        # An answer that follows a hold notice is a draft the owner approved: their word stands.
        approved = guest["held"] and not notice

        def taken_over():
            if approved or not pace.yielded(guest["id"]):
                return {}
            self._log("guest answer suppressed: the owner took this conversation over")
            return {"suppress": True}
        if taken_over():
            return {"suppressed": True}
        again = bool(self.store.send_result("channel:" + ref))
        with pace.sending(request) as sent:
            # Asked once more when its turn to send has come: another send may have kept it waiting.
            out = send(taken_over)
            if out.get("message_id") and not again:
                sent(out["message_id"])
                if not notice:
                    pace.answered(request, out["message_id"])
        return out

    def _in_topic(self, request, root, topic_group=None, session=None):
        """Whether a request was written inside an existing topic: its answer then goes under that topic's root, never
        under the request itself (Feishu refuses a topic opened under a message already inside one). Besides the stored
        flag, a reply with a negative position is a topic reply (a direct chat's too, and rows stored before the flag
        covered those), and so is any reply in a topic group, whose replies carry positive positions like main-stream
        quotes and are told apart only by the chat's mode. topic_group says that mode when it is known; a topic group has
        no main stream at all. Otherwise it is looked up when it decides, in the given session or the one signed in."""
        if request.get("in_topic") or topic_group:
            return True
        if not root or root == request["id"]:
            return False
        if (request.get("position") or 0) < 0:
            return True
        return topic_group is None and self._is_thread_chat(request.get("chat"), session)

    def _is_thread_chat(self, chat, session=None):
        """Whether LarkAgentX takes a chat for a topic group. It does not say when it could not find out."""
        if getattr(self.backend, "is_thread_chat", None) is None:
            return False
        try:
            return bool(self._ask(session, "is_thread_chat", chat))
        except SessionOver:
            raise
        except Exception as e:
            self._log("reading a chat's topic mode failed: %s" % type(e).__name__)
            return False

    def _react(self, msg_id, key, remove=False):
        """Puts (or takes off) one of the user's own reactions on a message. Best effort: a backend without reactions,
        or a reaction the gateway turns down, never stops a request or its answer."""
        method = getattr(self.backend, "unreact" if remove else "react", None)
        if method is None:
            return
        if not remove:
            self._note_own_reaction(msg_id, key)
        try:
            method(msg_id, key)
            return True
        except Exception as e:
            self._log("reaction %s on a request failed: %s" % (key, type(e).__name__))
            return False

    def _note_own_reaction(self, msg_id, key):
        if self.reaction_triggers is not None:
            self.reaction_triggers.note_own(msg_id, key)

    def _start_guest_progress(self, mid, account, generation):
        """Called under _session_lock after the hub accepts a new request, before a fast reply can send."""
        if len(self._guest_pending) >= GUEST_PROGRESS_LIMIT:
            held = next((k for k, (_, _, t) in self._guest_pending.items() if t is None), None)
            if held is None:
                return  # Keep every live timer so its working reaction can be removed.
            del self._guest_pending[held]
        timer = threading.Timer(GUEST_PROGRESS_SECONDS, self._end_guest_progress,
                                args=(mid,), kwargs={"expiry_generation": generation})
        timer.daemon = True
        timer.start()
        self._guest_pending[mid] = (account, generation, timer)
        self._mark_guest_progress(mid, REACT_ON_IT)

    def _mark_guest_progress(self, mid, key):
        # A takeover probe may observe the reaction while the gateway call is still in flight.
        self._guest_markers[mid] = key
        if len(self._guest_markers) > GUEST_PROGRESS_LIMIT:
            completed = next((k for k, v in self._guest_markers.items() if v == REACT_DONE), mid)
            del self._guest_markers[completed]
        if not self._react(mid, key):
            self._guest_markers.pop(mid, None)

    def _end_guest_progress(self, mid, done=False, *, expiry_generation=None):
        if not self.guest_dm_progress:
            return
        with self._session_lock:
            state = self._guest_pending.get(mid)
            if state is None or (expiry_generation is not None and state[1] != expiry_generation):
                return
            del self._guest_pending[mid]
            account, generation, timer = state
            if timer is not None:
                timer.cancel()
            if self._closed or not self._generation_active(generation, account):
                return
            if timer is not None and self._guest_markers.get(mid) == REACT_ON_IT:
                self._react(mid, REACT_ON_IT, remove=True)
                self._guest_markers.pop(mid, None)
            if done:
                self._mark_guest_progress(mid, REACT_DONE)
            else:
                # A subsequent owner approval or a successful retry can still complete the request.
                self._guest_pending[mid] = (account, generation, None)

    def _clear_guest_progress(self):
        with self._session_lock:
            for _, _, timer in self._guest_pending.values():
                if timer is not None:
                    timer.cancel()
            self._guest_pending.clear()
            self._guest_markers.clear()

    def _start_progress_reaction(self, account, target_id, request_key, fold_key=""):
        """Persist request_key as an active progress reaction on (account, target_id) and place OnIt."""
        self.store.start_active_reaction(account, target_id, request_key, fold_key, time.time())
        with self._lock:
            self._reacted_done.discard(target_id)
        return bool(self._react(target_id, REACT_ON_IT))

    def _abort_progress_reaction(self, account, target_id, request_key, generation, reacted):
        """Undo OnIt when a hand-over failed and no other active or deferred request remains on target_id."""
        with self._session_lock:
            self.store.remove_active_reaction(account, request_key)
            if (reacted and self._generation_active(generation, account)
                    and not self.store.has_open_reactions_for_target(account, target_id)):
                self._react(target_id, REACT_ON_IT, remove=True)

    def _finish_progress_reaction(self, account, target_id, request_key, *, defer_receipt=False):
        """Settle or defer progress reaction for request_key (and any strictly earlier unanswered runs that the hub
        folded under the same fold_key); swap OnIt -> DONE only when target_id has no other active or deferred
        requests left. Caller holds _session_lock."""
        self.store.settle_active_reaction(account, target_id, request_key)
        if defer_receipt:
            return self.store.defer_reaction(account, request_key, secrets.token_hex(16), target=target_id)
        self.store.clear_reaction(account, request_key)
        if not self.store.has_open_reactions_for_target(account, target_id):
            self._react_done(target_id)
        return ""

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
                     render=None, external=None, session=None, top_level=False, verify_top_level=None, topic_group=None):
        """Keep the claim while sending and cache the confirmed message id by ref. With a session, only that very one
        sends: signing in again while the answer waits, as the same person too, gives the claim up. topic_group is the
        mode of the chat when it is known; a reply is put together differently in a topic group."""
        owner = secrets.token_hex(16)
        claimed, result = self.store.claim_send(key, account=account, owner=owner)
        external_result = place = None
        if not claimed and result == "":
            claimed, external_result = self._resume_delivery(key, account, owner)
        elif claimed and external is not None:
            # Waits for the external sender outside the session lock, so a slow report never blocks other
            # handovers, message reads or sign-in handling. The account checks below run after the wait.
            try:
                external_result, place = external()
            except RpcError as error:
                if error.code == CANNOT_SEND:
                    self.store.release_send(key, owner=owner)
                raise
        if claimed and not external_result:
            place = self._offered_place(key) or place
            if place is not None:
                root, reply_in_thread, topic_group = place.target, place.in_thread, place.topic_group
        if external_result:
            # Confirmed out: record it whatever happened to the sign-in meanwhile.
            self.store.finish_send(key, external_result, owner=owner)
            result, claimed = external_result, False
        if not claimed:
            if result is None:
                raise RpcError("无法核对原发送账号，请重新发起请求。", CANNOT_SEND)
            if result == SUPPRESSED_SEND_RESULT:
                return {"suppressed": True}
            if result == EXTERNAL_SEND_RESULT:
                return {"external": True}
            if result:
                return {"message_id": result}
            raise RpcError(_UNKNOWN_SEND)
        with self._session_lock:
            try:
                generation = self._account_gen
                if not self._signed_in or self._account_id != account:
                    raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
                if session is not None:
                    self._require(session)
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
                    self._receipt(key, chat, result["receipt_text"], root, reply_in_thread, account, topic_group)
                return {"message_id": ident}
            pending = {(chat, text.rstrip())} if self._tracks_sends() else set()
            if self._tracks_sends() and isinstance(result.get("post"), dict):
                pending.update((chat, p) for p in _post_echo_texts(result["post"]))
            self._sending.update(pending)
            try:
                if "post" in result or "image_path" in result:
                    if verify_top_level is not None:
                        try:
                            verify_top_level()
                        except RpcError as error:
                            # No backend send has happened yet. Only a definite pre-send refusal is safe to release;
                            # timeout/unknown outcomes from _send_rendered below keep the claim occupied.
                            if error.code == CANNOT_SEND:
                                self.store.release_send(key, owner=owner)
                            raise
                    ident = self._send_rendered(result, chat, root, reply_in_thread, topic_group)
                    if ident:
                        self.store.finish_send(key, ident, owner=owner)
                        return {"message_id": ident}
                    post = result.get("post", {})
                    inner = None
                    if post.get("fallback_to_inner") is True:
                        try:
                            inner = _post_blocks(post)[2]
                        except (TypeError, ValueError):
                            pass
                    closed = result.get("fail_closed")
                    if inner is None and isinstance(closed, dict) and closed:
                        # The hook has fail_closed: an unsendable native delivery never falls back to the raw reply.
                        if closed.get("suppress") is True:
                            self.store.finish_send(key, SUPPRESSED_SEND_RESULT, owner=owner)
                            return {"suppressed": True}
                        inner, result = closed["fallback_text"], dict(result, plain=True)
                    if inner is not None:
                        text, mentions = inner, None
                        pending.add((chat, text.rstrip()))
                        self._sending.update(pending)
                return self._send_channel_claim(key, owner, chat, text, root, mentions, reply_in_thread, parent,
                                                generation, plain=result.get("plain") is True,
                                                top_level=top_level, verify_top_level=verify_top_level,
                                                topic_group=topic_group)
            finally:
                self._sending.difference_update(pending)

    def _send_rendered(self, result, chat, root, reply_in_thread, topic_group=None):
        """Fall back only while the original claim is known to be unsent."""
        known = {} if topic_group is None else {"thread_chat": topic_group}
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
                ident = send(chat, body, root, reply_in_thread=reply_in_thread, banner=banner_item, **known)
            else:
                ident = send(chat, body, root, reply_in_thread=reply_in_thread, **known)
        except (SendPreparationError, SendRejectedError, UploadError):
            return None
        except Exception as error:
            raise RpcError(_UNKNOWN_SEND) from error
        if not ident or not str(ident).strip():
            raise RpcError(_UNKNOWN_SEND)
        return str(ident)

    def _receipt(self, key, chat, text, root, reply_in_thread, account, topic_group=None):
        try:
            self._channel_out("receipt:" + key, chat, text, root, reply_in_thread=reply_in_thread, account=account,
                              topic_group=topic_group)
        except Exception as error:
            self._log("receipt failed: %s" % type(error).__name__)

    def _send_channel_claim(self, key, owner, chat, text, root, mentions, reply_in_thread, parent, generation, plain=False,
                            top_level=False, verify_top_level=None, topic_group=None):
        known = {} if topic_group is None else {"thread_chat": topic_group}
        try:
            mentions = mentions() if mentions and not plain else []
            if not self._signed_in or self._account_gen != generation:
                raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
            if verify_top_level is not None:
                verify_top_level()
        except Exception as error:
            self.store.release_send(key, owner=owner)
            if isinstance(error, RpcError):
                raise
            raise RpcError("消息准备失败，没有发出。", CANNOT_SEND) from error
        try:
            if top_level:
                # Exactly one unanchored ordinary message on the existing automatic final-reply path.
                if plain:
                    msg_id = self.backend.send(chat, text, None, reply_in_thread=False, plain=True)
                else:
                    msg_id = self.backend.send(chat, text, None, mentions=mentions, reply_in_thread=False)
            elif parent is not None:
                msg_id = self.backend.send(chat, text, root, plain_reply_to=parent)
            elif plain:
                msg_id = self.backend.send(chat, text, root, reply_in_thread=reply_in_thread, plain=True, **known)
            elif reply_in_thread:
                msg_id = self.backend.send(chat, text, root, mentions=mentions, **known)
            else:
                msg_id = self.backend.send(chat, text, root, mentions=mentions, reply_in_thread=False, **known)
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
        # The backend proved this very id; one it would take a conversion to read is not that id.
        if not isinstance(chat, str) or not chat.strip():
            raise RpcError("找不到你和自己的私聊", CANNOT_SEND)
        self._own_chats[me] = chat
        return chat

    def channel_typing(self, _):
        return {}

    def _context_mentions(self, request, text, strict=False, session=None):
        """Known participants' real ids (chat members/bots plus recent senders and mentions), for names the assistant
        wrote, the longest name first and equal ones in the order of their characters. Unrecognized or ambiguous @words,
        and those in code, links and addresses, stay plain text without dropping valid mentions. With strict, members that
        cannot be looked up and names that Markdown takes apart are an exception and not nobody. With a session, only that
        one asks Feishu, nothing is kept once it is over, and SessionOver says so."""
        if "@" not in text:
            return []
        asking = session or self._session()
        recent = self.store.messages(request["chat"], 0, MENTION_CONTEXT_MESSAGES)
        candidates = {}  # name -> set of numeric user ids

        def add_candidate(uid, raw_name):
            uid = str(uid or "")
            name = (raw_name or "").lstrip("@").strip()
            if uid.isdigit() and int(uid) > 0 and name and "@" not in name and "\n" not in name:
                candidates.setdefault(name, set()).add(uid)

        chat_row = self.store.chat(request["chat"]) or {}
        if (chat_row.get("kind") or "group") == "group":
            for item in self._chat_members_cached(request["chat"], limit=200, strict=strict, session=session):
                add_candidate(item.get("id"), item.get("name"))
                if item.get("real_name") and item.get("real_name") != item.get("name"):
                    add_candidate(item.get("id"), item.get("real_name"))

        for m in recent:
            sender = str(m.get("sender") or "")
            sname = (m.get("sender_name") or "").strip()
            if sender.isdigit() and int(sender) > 0:
                if sname and sname not in ("我", UNKNOWN_SENDER) and "@" + sname in text and not self.store.name(sender):
                    try:
                        found = self._ask(asking, "user_name", sender, request["chat"])
                    except Exception as error:
                        if session is not None and isinstance(error, SessionOver):
                            raise
                        found = None
                    if found:
                        self._learn_name(asking, sender, found)
                known = (self.store.name(sender) or (sname if sname not in ("我", UNKNOWN_SENDER) else "")).strip()
                add_candidate(sender, known)
            for item in m.get("mentions") or []:
                if not isinstance(item, dict):
                    continue
                uid = str(item.get("id") or "")
                label = (item.get("label") or "").lstrip("@").strip()
                add_candidate(uid, label)
                if uid.isdigit() and label and not self.store.name(uid):
                    self._learn_name(asking, uid, label)

        words = mention_excluded_spans(text)
        by_uid = {}
        matched_claimed = []
        ambiguous_claimed = []
        for name, uids in sorted(candidates.items(), key=lambda kv: (-len(kv[0]), kv[0])):
            raw_spans = [sp for sp in _mention_spans(text, name) if not any(start <= sp[0] < end for start, end in words)]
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
            if strict:
                raise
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
        """Refreshes stale or unknown group mute states and recovers unpushed group messages in one bounded batch."""
        if not self._signed_in or not chats:
            return
        now = time.time() if now is None else now
        with self._mute_lock:
            if not self._signed_in:
                return
            with self._lock:
                generation = self._account_gen
                backoff = dict(self._unpushed_backoff)
            candidates, seen = [], set()
            for chat in chats:
                if not chat:
                    continue
                cid = chat["id"] if isinstance(chat, dict) else chat
                if not cid or cid in seen:
                    continue
                seen.add(cid)
                row = self.store.chat(cid)
                if row is None or row.get("kind") != "group" or self._is_excluded(cid, "group"):
                    continue
                candidates.append(row)
            if not candidates:
                return
            newest_fn = getattr(self.store, "newest_positions", None)
            if newest_fn:
                known_by_chat = newest_fn([r["id"] for r in candidates])
            elif hasattr(self.store, "newest_position"):
                known_by_chat = {r["id"]: self.store.newest_position(r["id"]) for r in candidates}
            else:
                known_by_chat = {}

            due = []
            for row in candidates:
                cid = row["id"]
                mute_at = float(row.get("checked_at") or 0)
                unpushed_at = float(row.get("unpushed_checked_at") or 0)
                known = int(known_by_chat.get(cid) or 0)
                last_pos = int(row.get("last_position") or 0)
                checked_pos = int(row.get("unpushed_checked_pos") or 0)

                mute_due = now - mute_at >= MUTE_REFRESH_SECONDS
                unpushed_due = known > 0 and (now - unpushed_at >= MUTE_REFRESH_SECONDS)
                lag_due = (
                    known > 0
                    and last_pos > known
                    and last_pos > checked_pos
                    and now >= backoff.get(cid, 0)
                )
                if not (mute_due or unpushed_due or lag_due):
                    continue
                if mute_due and unpushed_due:
                    stale_at = min(mute_at, unpushed_at)
                elif unpushed_due or lag_due:
                    stale_at = unpushed_at
                else:
                    stale_at = mute_at
                due.append((row, lag_due, stale_at))
            if not due:
                return
            # Unknown states first, then known unpushed gaps, then longest-unchecked, breaking ties by newest activity.
            due.sort(key=lambda item: (
                item[0].get("mute") != "unknown",
                not item[1],
                item[2],
                -(item[0].get("last_at") or 0),
            ))
            targets = [item[0] for item in due[:MUTE_REFRESH_MOST]]
            target_ids = [r["id"] for r in targets]
            local_last = {r["id"]: int(r.get("last_position") or 0) for r in targets}
            note_fn = getattr(self.store, "note_unpushed_checked", None)

            def set_backoff(cid):
                with self._lock:
                    if self._session_is(generation):
                        self._unpushed_backoff[cid] = now + MUTE_REFRESH_SECONDS

            def clear_backoff(cid):
                with self._lock:
                    if self._session_is(generation):
                        self._unpushed_backoff.pop(cid, None)

            batch_lookup = getattr(self.backend, "chat_infos", None)
            if batch_lookup:
                try:
                    infos = batch_lookup(target_ids) or {}
                except Exception as e:
                    self._log("checking the chat mute state failed: %s" % type(e).__name__)
                    if not self._generation_active(generation):
                        return
                    for cid in target_ids:
                        set_backoff(cid)
                        self.store.mute_chat(cid, "unknown", now)
                    return
                if not self._generation_active(generation):
                    return
                checked_rows = []
                for cid in target_ids:
                    if not self._generation_active(generation):
                        break
                    raw_info = infos.get(cid)
                    info_dict = raw_info if isinstance(raw_info, dict) else {}
                    mute = info_dict.get("mute") or "unknown"
                    if mute not in ("muted", "normal", "unknown"):
                        mute = "unknown"
                    self.store.mute_chat(cid, mute, now)
                    remote_pos = int(info_dict.get("last_position") or 0)
                    target_pos = max(local_last.get(cid, 0), remote_pos)
                    fetch_info = dict(info_dict, last_position=target_pos) if target_pos > remote_pos else raw_info
                    if self._fetch_unpushed(cid, fetch_info, generation=generation):
                        clear_backoff(cid)
                        checked_rows.append((cid, now, target_pos))
                    elif self._generation_active(generation):
                        set_backoff(cid)
                if checked_rows and note_fn and self._generation_active(generation):
                    note_fn(checked_rows)
                return

            checked_rows = []
            for cid in target_ids:
                if not self._generation_active(generation):
                    break
                # A failed check is unknown for this cycle and backs off until the next refresh window.
                mute = "unknown"
                info = None
                lookup_ok = False
                try:
                    info = self.backend.chat_info(cid) or {}
                    lookup_ok = True
                    mute = info.get("mute") or "unknown"
                    if mute not in ("muted", "normal", "unknown"):
                        mute = "unknown"
                except Exception as e:
                    self._log("checking the chat mute state failed: %s" % type(e).__name__)
                if not self._generation_active(generation):
                    break
                self.store.mute_chat(cid, mute, now)
                if not lookup_ok:
                    set_backoff(cid)
                    continue
                info_dict = info if isinstance(info, dict) else {}
                remote_pos = int(info_dict.get("last_position") or 0)
                target_pos = max(local_last.get(cid, 0), remote_pos)
                fetch_info = dict(info_dict, last_position=target_pos) if target_pos > remote_pos else info
                if self._fetch_unpushed(cid, fetch_info, generation=generation):
                    clear_backoff(cid)
                    checked_rows.append((cid, now, target_pos))
                elif self._generation_active(generation):
                    set_backoff(cid)
            if checked_rows and note_fn and self._generation_active(generation):
                note_fn(checked_rows)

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
        out = self._connection_status()
        hints = list(self.inbox_chat_hints) + list(self.reaction_trigger_hints)
        if hints:
            out["guide"] = out.get("guide", []) + hints
        return out

    def _connection_status(self):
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
            return {"text": self._tool_messages(args)}
        if name == "larkx_chat_info":
            return {"text": self._tool_chat_info(args)}
        if name == "larkx_pinned":
            return {"text": self._tool_pinned(args)}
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
        if name == "larkx_doc_titles":
            return {"text": self._tool_doc_titles(args)}
        if name == "larkx_read_doc":
            return {"text": self._tool_read_doc(args)}
        if name == "larkx_calendar_events":
            return {"text": self._tool_calendar_events(args)}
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
            q = args.get("q")
            needle = q.strip().lower() if isinstance(q, str) else ""
            members = self._chat_members_cached(chat, limit=200 if needle else limit, ttl=60)
            if needle:
                members = [m for m in members if needle in str(m.get("name") or "").lower()][:limit]
            lines = ["%s  %s〔%s〕" % (m["id"], m["name"], "BOT" if m.get("kind") == "bot" else "成员") for m in members]
            if lines:
                return {"text": "\n".join(lines)}
            return {"text": "没有找到匹配的群成员。" if needle else "没有拉到群成员。"}
        if name == "larkx_search":
            self._need_signed_in()
            found = self.backend.search(_required(args, "query"))
            return {"text": "\n".join("%s  %s〔%s〕" % (r["id"], r["title"], r["type"]) for r in found) or "没有找到。"}
        raise RpcError("没有这个工具：%s" % name)

    def _tool_messages(self, args):
        chat = _required(args, "chat")
        limit = _limit(args, 20)
        requested = args.get("ids")
        if requested is not None:
            if (not isinstance(requested, list) or not 1 <= len(requested) <= THREAD_MOST
                    or not all(isinstance(i, str) and i and i.strip() == i for i in requested)):
                raise RpcError("Expected 1–50 message ids.", "invalid_params")
            rows = self._messages_by_ids(chat, list(dict.fromkeys(requested)))
            if not rows:
                return "这个会话里没有找到这些消息。"
        elif args.get("unread") is True:
            unread, rows = self._unread_messages(chat, limit)
            if not rows:
                if unread > 0:
                    return "这个会话有 %d 条未读消息，但本地还没有同步到。" % unread
                return "这个会话没有未读消息。"
        else:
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
            if not rows:
                return "这个会话还没有消息。"
        counts = self._thread_reply_counts(rows) if args.get("thread_reply_count") is True else {}
        reactions = self._owner_reactions_for_messages(rows)
        return "\n".join(
            _message_line(m, reactions.get(m["id"], ()), replies=counts.get(m["id"]))
            for m in rows)

    def _unread_messages(self, chat, limit):
        """Unread non-system messages of chat. When signed in, a chat that reports unread messages and whose local
        cache is empty or misses recent main-chat positions fetches those positions from Feishu and re-runs."""
        row = self.store.chat(chat) or {}
        read_position = max(0, int(row.get("read_position") or 0))
        unread = max(0, int(row.get("unread") or 0))
        rows = self.store.unread_messages(chat, read_position, unread, limit)
        if self._signed_in and unread > 0:
            missing = self._missing_unread_positions(chat, row, rows, limit)
            if missing:
                with self._history_lock:
                    try:
                        for m in self.backend.history(chat, missing):
                            if isinstance(m, dict) and m.get("chat") == chat and m.get("id"):
                                self._store_history_message(m)
                    except Exception as e:
                        self._log("fetching unread history failed: %s" % type(e).__name__)
                rows = self.store.unread_messages(chat, read_position, unread, limit)
        return unread, rows

    def _missing_unread_positions(self, chat, row, rows, limit):
        """Recent main-chat positions that may hold unread messages but are not cached, at most CATCH_UP_MESSAGES,
        plus the exact read boundary when it is not cached. Empty when the local query already returned rows over a
        complete window and the exact read boundary is cached."""
        read_position = max(0, int(row.get("read_position") or 0))
        unread = max(0, int(row.get("unread") or 0))
        last_pos = int(row.get("last_position") or 0)
        if last_pos <= 0:

            try:
                last_pos = int((self.backend.chat_info(chat) or {}).get("last_position") or 0)
            except Exception:
                last_pos = 0
        if last_pos <= 0:
            return []
        if read_position > 0:
            lo = max(1, read_position, last_pos - CATCH_UP_MESSAGES + 1)
        else:
            span = min(max(unread, limit, 1), CATCH_UP_MESSAGES)
            lo = max(1, last_pos - span + 1)
        lo = min(lo, last_pos)
        have = self.store.cached_positions(chat, lo, last_pos)
        missing = [p for p in range(lo, last_pos + 1) if p not in have]
        if read_position > 0 and read_position not in have and read_position not in missing:
            if not self.store.cached_positions(chat, read_position, read_position):
                missing.append(read_position)
        if rows and not missing:
            return []
        return sorted(set(missing))

    def _messages_by_ids(self, chat, ids):
        """Messages of chat by id from the local store, fetching missing ones from Feishu under the history lock."""
        rows, missing = [], []
        for mid in ids:
            row = self._same_chat_message(chat, mid)
            if row:
                rows.append(row)
            else:
                missing.append(mid)
        if missing and self._signed_in and hasattr(self.backend, "messages_by_ids"):
            wanted = set(missing)
            with self._history_lock:
                try:
                    for m in self.backend.messages_by_ids(chat, missing) or []:
                        if isinstance(m, dict) and m.get("chat") == chat and m.get("id") in wanted:
                            row = self._store_history_message(m)
                            if row:
                                rows.append(row)
                except Exception as e:
                    self._log("fetching messages by id failed: %s" % type(e).__name__)
        unique = {}
        for row in rows:
            unique.setdefault(row["id"], row)
        return sorted(unique.values(), key=lambda m: (m.get("position") or 0, m.get("at") or 0, m["id"]))

    def _thread_reply_counts(self, rows):
        if not rows or not self._signed_in:
            return {}
        fn = getattr(self.backend, "thread_reply_counts", None)
        candidates = []
        for m in rows:
            root = _topic_root(m)
            if root:
                candidates.append(root)
            elif m.get("id") and m.get("type") != "SYSTEM":
                # A normal-group thread starter can have an empty root; query it as a thread root message id.
                candidates.append(str(m["id"]))
        roots = list(dict.fromkeys(candidates))[:THREAD_MOST]
        if not fn or not roots:
            return {}
        try:
            counts = fn(roots) or {}
        except Exception as e:
            self._log("fetching thread reply counts failed: %s" % type(e).__name__)
            return {}
        if not isinstance(counts, dict):
            return {}
        out = {}
        for tid, count in counts.items():
            if isinstance(count, bool):
                continue
            try:
                value = int(count)
            except (TypeError, ValueError):
                continue
            if value > 0:
                out[str(tid)] = value
        return out

    def _tool_chat_info(self, args):
        self._need_signed_in()
        chat = _required(args, "chat")
        local = self.store.chat(chat) or {}
        try:
            remote = self.backend.chat_info(chat) or {}
        except Exception as e:
            self._log("reading chat info failed: %s" % type(e).__name__)
            remote = {}
        if not isinstance(remote, dict):
            remote = {}
        name = str(remote.get("name") or local.get("name") or "")
        local_kind = str(local.get("kind") or "")
        remote_kind = str(remote.get("kind") or "")
        # feed.classify_chat marks a 1:1 AI or customer-service chat as bot/official locally, while the remote
        # chat info answers the plain P2P type (dm); keep the specialized local kind.
        kind = local_kind if local_kind in ("bot", "official") else (remote_kind or local_kind or "group")
        remote_mute = remote.get("mute")
        mute = remote_mute if remote_mute in ("muted", "normal") else (local.get("mute") or "unknown")
        try:
            last_position = max(int(remote.get("last_position") or 0), int(local.get("last_position") or 0))
        except (TypeError, ValueError):
            last_position = 0
        try:
            remote_unread = remote.get("unread")
            if "unread" in remote and remote_unread is not None and not isinstance(remote_unread, bool):
                unread = max(0, int(remote_unread))
            else:
                unread = max(0, int(local.get("unread") or 0))
        except (TypeError, ValueError):
            unread = 0
        members = remote.get("members")
        if isinstance(members, str) and members.strip().isdecimal():
            members = int(members.strip())
        if isinstance(members, bool) or not isinstance(members, int) or members <= 0:
            members = 0
        known = bool(local) or bool(name or remote.get("kind") or last_position or members
                                    or mute != "unknown" or remote.get("open_chat_id"))
        if not known:
            raise RpcError("还没有这个会话。", "invalid_params")
        lines = ["name: %s" % (name or "（无名字）"), "kind: %s" % kind]
        if members:
            lines.append("members: %d" % members)
        lines.append("mute: %s" % mute)
        lines.append("unread: %d" % unread)
        lines.append("last_position: %d" % last_position)
        return "\n".join(lines)

    def _tool_doc_titles(self, args):
        self._need_signed_in()
        urls = args.get("urls")
        if (not isinstance(urls, list) or not 1 <= len(urls) <= DOC_TITLES_MOST
                or not all(isinstance(u, str) and u.strip() for u in urls)):
            raise RpcError("Expected 1–20 document links.", "invalid_params")
        cleaned = list(dict.fromkeys(u.strip() for u in urls))
        titles = {}
        fn = getattr(self.backend, "doc_titles", None)
        if fn:
            try:
                titles = fn(cleaned) or {}
            except Exception as e:
                self._log("reading document titles failed: %s" % type(e).__name__)
                titles = {}
        if not isinstance(titles, dict):
            titles = {}
        lines = []
        for url in cleaned:
            title = str(titles.get(url) or "").strip()
            if title:
                lines.append("%s  %s" % (url, title))
        return "\n".join(lines) or "没有读到这些链接的标题。"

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
                self._sync_history_message(m)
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

    def _sync_history_message(self, m):
        """Persist or refresh one history/context message with history_only=True without replaying live events."""
        existing = self.store.message(m["id"])
        if (existing and m.get("type") == "GENERAL_CALENDAR" and existing["text"] == calendar_card.PLACEHOLDER
                and m.get("text") and m["text"] != calendar_card.PLACEHOLDER):
            self.store.repair_calendar(m, calendar_card.PLACEHOLDER)
        if (existing and existing["type"] == m.get("type") == "CARD" and '{"' in existing["text"]
                and m.get("text", "").startswith("[卡片] ") and '{"' not in m["text"]):
            self.store.repair_card(m, existing["text"])
        if existing:
            if m.get("type") == "GENERAL_CALENDAR" and not (m.get("edit_mark") or m.get("recalled") or m.get("deleted")):
                self.store.note_said_kind(m)
            elif self.store.update_message(m):
                self._dirty.set()
        else:
            mine = bool(self._account_id) and m.get("sender") == self._account_id
            # Never fan out to one network lookup per sender on a history page.
            name = "我" if mine else self.store.name(m.get("sender") or "") or UNKNOWN_SENDER
            self.store.add_message(m, "" if m.get("type") == "SYSTEM" else name, mine, history_only=True)

    def _store_history_message(self, m):
        self._sync_history_message(m)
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
                reactions = self._owner_reactions_for_messages(rows) if rows else {}
                return self._format_context_lines(rows, msg_id, owner_reactions=reactions)
        if pos <= 0 and pos_arg is not None:
            if isinstance(pos_arg, bool):
                raise RpcError("position 要是正整数。", "invalid_params")
            try:
                pos = int(pos_arg)
            except (TypeError, ValueError) as e:
                raise RpcError("position 要是正整数。", "invalid_params") from e
        if pos <= 0:
            raise RpcError("找不到该消息的位置，请确认 chat 和 message_id / position。")

        rows = self._messages_around(chat, pos, before, after)
        reactions = self._owner_reactions_for_messages(rows) if rows else {}
        return self._format_context_lines(rows, msg_id, anchor_pos=pos, owner_reactions=reactions)

    def _messages_around(self, chat, pos, before, after, kind=""):
        """The main-stream messages around a position, oldest first, fetching the ones not stored yet. With kind, a
        fetched one that says its chat is of another kind raises ChatKindConflict and none is kept."""
        lo = max(1, pos - before)
        hi = pos + after
        rows = self.store.messages_range(chat, lo, hi)
        have = {r["position"] for r in rows if r.get("position")}
        missing = [p for p in range(lo, hi + 1) if p not in have]
        if missing and self._signed_in:
            with self._history_lock:
                try:
                    found = [m for m in self.backend.history(chat, missing) if m.get("chat") == chat and m.get("id")]
                    refuse_other_kind(found, kind)
                    for m in found:
                        self._store_history_message(m)
                except ChatKindConflict:
                    raise
                except Exception as e:
                    self._log("fetching context window failed: %s" % type(e).__name__)
            rows = self.store.messages_range(chat, lo, hi)
        return rows

    @staticmethod
    def _format_context_lines(rows, target_id="", anchor_pos=0, owner_reactions=None):
        if not rows:
            return "这个位置附近没有可读消息。"
        reactions = owner_reactions or {}
        lines = []
        for m in rows:
            mark = ">>> " if (target_id and m["id"] == target_id) or (not target_id and anchor_pos and m["position"] == anchor_pos) else "    "
            lines.append("%s%s" % (mark, _message_line(m, reactions.get(m["id"], ()))))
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

    def _refresh_tz(self):
        """Pick up the hub's current time zone at a calendar operation boundary (hub.context); keep the last zone
        when an older hub does not answer it."""
        call = getattr(self.hub, "call", None)
        if not callable(call):
            return
        try:
            info = call("hub.context", {})
        except Exception:
            return
        if isinstance(info, dict) and isinstance(info.get("timezone"), str):
            self.tz = normalize_timezone(info["timezone"])

    def _tool_calendar_events(self, args):
        self._need_signed_in()
        self._refresh_tz()
        fn = getattr(self.backend, "calendar_events", None)
        if not fn:
            raise RpcError("当前飞书连接不支持读取日历。", "unavailable")
        start = datetime.now(self.tz) if self.tz is not None else datetime.now().astimezone()
        raw = str(args.get("start") or "").strip()
        if raw:
            when = _parse_when(raw, self.tz)
            if when is None:
                raise RpcError("start is not a date (YYYY-MM-DD) or a time (RFC3339): " + raw, "invalid_params")
            start = when
        end = start + timedelta(days=self._bounded_int(args.get("days"), 7, 1, 90))
        raw = str(args.get("end") or "").strip()
        if raw:
            when = _parse_when(raw, self.tz)
            if when is None:
                raise RpcError("end is not a date (YYYY-MM-DD) or a time (RFC3339): " + raw, "invalid_params")
            end = when
        if end <= start:
            raise RpcError("end must be after start.", "invalid_params")
        limit = self._bounded_int(args.get("limit"), 100, 1, 500)
        try:
            events = fn(int(start.timestamp()), int(end.timestamp()), limit) or []
        except RateLimitedError as e:
            raise RpcError("飞书日历接口限流中，请稍后重试。", "rate_limited") from e
        except Exception as e:
            expired = getattr(self.backend, "Expired", None)
            if isinstance(expired, type) and isinstance(e, expired):
                raise RpcError("飞书登录已过期，请重新扫码登录。", "not_signed_in") from e
            raise RpcError("The calendar did not answer; try again later.", "unavailable") from e
        lines = []
        for ev in events:
            if not isinstance(ev, dict):
                continue
            all_day = bool(ev.get("all_day"))
            line = "\t".join([
                str(ev.get("id") or ""),
                str(ev.get("title") or ""),
                _when_label(_parse_int(ev.get("start")), all_day, self.tz),
                _when_label(_parse_int(ev.get("end")), all_day, self.tz),
            ])
            calendar = str(ev.get("calendar") or "").strip()
            if calendar:
                line += "\t" + calendar
            url = str(ev.get("url") or "").strip()
            if url:
                line += "\t" + url
            lines.append(line)
        return "\n".join(lines) or "No events in that window."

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

    def _tool_pinned(self, args):
        self._need_signed_in()
        chat = _required(args, "chat")
        limit = self._bounded_int(args.get("limit"), 20, 1, 100)
        fn = getattr(self.backend, "pins", None)
        if not fn:
            raise RpcError("当前飞书连接不支持查看置顶消息。")
        try:
            pins = fn(chat, limit) or []
        except RateLimitedError as e:
            raise RpcError("飞书置顶消息接口限流中，请稍后重试。", "rate_limited") from e
        except Exception as e:
            self._log("fetching pinned messages failed: %s" % type(e).__name__)
            raise RpcError("读取置顶消息失败，请稍后重试。") from e
        ordered = sorted(
            (pin for pin in pins if isinstance(pin, dict)),
            key=lambda pin: self._bounded_int(pin.get("create_time"), 0, 0, 10 ** 15),
            reverse=True,
        )
        lines = []
        for pin in ordered[:limit]:
            mid = str(pin.get("message_id") or "").strip()
            if not mid:
                continue
            row = self._same_chat_message(chat, mid)
            sender = str(pin.get("sender") or pin.get("sender_id") or (row["sender"] if row else "") or "").strip()
            mine = bool(pin.get("mine")) or bool(row and row["mine"]) or bool(
                sender and self._account_id and sender == self._account_id)
            name = "我" if mine else (
                pin.get("sender_name") or (row["sender_name"] if row else "")
                or self.store.name(sender) or UNKNOWN_SENDER)
            text = str(pin.get("text") or (row["text"] if row else "") or "[消息]")
            at = self._bounded_int(pin.get("create_time"), 0, 0, 10 ** 15)
            if not at and row:
                at = self._bounded_int(row.get("at"), 0, 0, 10 ** 15)
            when = local_time(at) if at else ""
            lines.append("[id=%s] %s（%s）：%s" % (mid, _plain_name(str(name)) or UNKNOWN_SENDER, when, text))
        return "\n".join(lines) or "这个会话还没有置顶消息。"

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

    def _forward_target(self, args):
        self._need_signed_in()
        chat, mid = _required(args, "chat"), _required(args, "message_id")
        row = self._same_chat_message(chat, mid)
        if (not row or row["id"] != mid or row["type"] == "SYSTEM"
                or row.get("recalled") or row.get("deleted")):
            raise RpcError("只能转发这个会话里已知的、未撤回未删除的普通消息。", "invalid_params")
        raw = args.get("to")
        if not isinstance(raw, list) or not 1 <= len(raw) <= FORWARD_TARGETS_MOST:
            raise RpcError("to 要是 1 到 %d 个不同的目标会话 id。" % FORWARD_TARGETS_MOST, "invalid_params")
        targets, seen = [], set()
        for item in raw:
            if not isinstance(item, str) or not item.strip():
                raise RpcError("to 里的目标会话 id 不能为空。", "invalid_params")
            ident = item.strip()
            if ident in seen:
                raise RpcError("to 里有重复的目标会话 id。", "invalid_params")
            chat_row = self.store.chat(ident)
            if chat_row is None:
                raise RpcError("未知的目标会话。", "invalid_params")
            seen.add(ident)
            targets.append((ident, _title(chat_row)))
        return row, targets

    def _require_group_for_at_all(self, chat, enabled):
        if not enabled:
            return
        try:
            info = self.backend.chat_info(chat) or {}
        except Exception as e:
            raise RpcError("无法确认这是群聊；@所有人 只允许用于已确认的群聊，本次没有构造确认卡或发送消息。", "cannot_send") from e
        kind = info.get("kind") or ("dm" if info.get("chat_kind") == "dm" else "group" if info.get("chat_kind") == "group" else "")
        if not kind and info.get("scope") == "group":
            kind = "group"
        if not kind:
            raise RpcError("无法确认这是群聊；@所有人 只允许用于已确认的群聊，本次没有构造确认卡或发送消息。", "cannot_send")
        if kind != "group":
            raise RpcError("@所有人 只能用于群聊或话题群，不能用于私聊；本次没有构造确认卡或发送消息。", "invalid_params")

    def _edit_target(self, args):
        self._need_signed_in()
        chat, mid, text = _required(args, "chat"), _required(args, "message_id"), _required(args, "text")
        text, at_all = _action_text(args, text)
        self._require_group_for_at_all(chat, at_all)
        mentions = _mentions(args, text, at_all)
        row = self._same_chat_message(chat, mid)
        if not row or not row["mine"] or row["type"] == "SYSTEM" or row.get("recalled"):
            raise RpcError("只能编辑本人发出且未撤回的已知消息。", "invalid_params")
        return row, text, mentions, at_all

    def _replay_existing_claim(self, key):
        """Replay a completed or uncertain request before live destination verification."""
        if not self.store.claimed(key):
            return False, ""
        return True, self._claim(key)

    def _pin_target(self, args):
        self._need_signed_in()
        chat, mid = _required(args, "chat"), _required(args, "message_id")
        row = self._same_chat_message(chat, mid)
        if not row or row["id"] != mid:
            raise RpcError("这个会话里没有这条已知消息，无法置顶或取消置顶。", "invalid_params")
        if row["type"] == "SYSTEM" or row.get("recalled") or row.get("deleted"):
            raise RpcError("系统消息、已撤回或已删除的消息不能置顶或取消置顶。", "invalid_params")
        return row

    def _preview_common(
        self,
        channel,
        operation,
        body,
        *,
        target_name="",
        target_id="",
        target_kind="",
        mentions=None,
        reply_to="",
        reply_preview="",
        extra_truncated=False,
        extra_reason="",
        extra_runes=0,
        attachments=None,
        editable=False,
    ):
        full = body or ""
        normalized = full.replace("\r\n", "\n").replace("\r", "\n")
        shown = full
        truncated = False
        reason = ""
        original = len(full)
        if len(full) > PREVIEW_MAX_RUNES:
            shown = full[:PREVIEW_MAX_RUNES]
            truncated = True
            reason = "preview_cap"
            original = len(full)
        elif extra_truncated:
            truncated = True
            reason = extra_reason or "card_cap"
            original = extra_runes or len(full)
        preview = {
            "channel": channel,
            "operation": operation,
            "body": shown,
            "truncated": truncated,
            "original_runes": original,
            "body_format": "plain",
            "body_sha256": hashlib.sha256(normalized.encode("utf-8")).hexdigest(),
            "sender_identity": "user",
            "sender_label": "\u4f60\u672c\u4eba",
            "editable": editable,
        }
        if truncated:
            preview["truncation_reason"] = reason
        if target_name:
            preview["target_name"] = target_name
        if target_id:
            preview["target_id"] = target_id
        if target_kind:
            preview["target_kind"] = target_kind
        if mentions:
            preview["mentions"] = mentions
        if reply_to:
            preview["reply_to"] = reply_to
        if reply_preview:
            preview["reply_preview"] = reply_preview
        if attachments:
            preview["attachments"] = attachments
        return preview

    def _resolve_action_reply_to(self, chat, reply_to):
        """Map a hub-backfilled reaction trigger id to its verified same-chat Feishu message id.
        Fail closed for any reserved reaction- prefix that cannot be verified for this signed-in account and chat."""
        if not isinstance(reply_to, str) or not reply_to.strip():
            return reply_to
        raw = reply_to.strip()
        if not raw.startswith(REACTION_REQUEST_PREFIX):
            return reply_to
        with self._lock:
            signed_in, me = self._signed_in, self._account_id
        if not signed_in or not me:
            raise RpcError(SIGNED_OUT_ERROR, CANNOT_SEND)
        reaction = self.store.reaction_request(raw)
        if reaction is None or (reaction.get("account") or "") != me:
            raise RpcError("无效或不属于当前账号的表情回复目标。", "invalid_params")
        stored_chat = str(reaction.get("chat") or "").strip()
        if not stored_chat or stored_chat != str(chat):
            raise RpcError("表情回复目标与当前会话不一致。", "invalid_params")
        target = self._same_chat_message(chat, reaction.get("message"))
        if target is None or target.get("recalled") or target.get("deleted") or target.get("type") == "SYSTEM":
            raise RpcError("表情回复目标消息不存在或已不可回复。", "invalid_params")
        return target["id"]

    def _quoted_preview(self, chat, reply_to):
        if not isinstance(reply_to, str) or not reply_to.strip():
            return "", "", False, 0
        m = self._same_chat_message(chat, reply_to)
        if m is None:
            return reply_to, "", False, 0
        full = (m["text"] or "[\u6d88\u606f]").replace("\n", " ")
        if len(full) > PREVIEW_QUOTE_MAX_RUNES:
            return reply_to, full[:PREVIEW_QUOTE_MAX_RUNES] + "\u2026", True, len(full)
        return reply_to, full, False, len(full)

    def _edit_preview(self, row, chat_row, title, text, args):
        kind = chat_row.get("kind") or "group"
        target_kind = "dm" if kind == "dm" else "group"
        original = row["text"] or ""
        original_cut = len(original) > PREVIEW_EDIT_ORIGINAL_MAX_RUNES
        reply_to = ""
        reply_preview = ""
        quote_trunc = False
        quote_runes = 0
        if args.get("reply_to"):
            reply_to, reply_preview, quote_trunc, quote_runes = self._quoted_preview(row["chat"], args["reply_to"])
        else:
            root = row.get("root") or row.get("parent") or ""
            if root and root not in ("0", row["id"]):
                reply_to, reply_preview, quote_trunc, quote_runes = self._quoted_preview(row["chat"], root)
        extra_truncated = original_cut or quote_trunc
        extra_runes = len(original) if original_cut else quote_runes
        return self._preview_common(
            "larkx_edit",
            "edit",
            text,
            target_name=title,
            target_id=row["id"],
            target_kind=target_kind,
            mentions=_preview_mentions(args),
            reply_to=reply_to,
            reply_preview=reply_preview,
            extra_truncated=extra_truncated,
            extra_reason="card_cap",
            extra_runes=extra_runes,
        )

    def actions_describe(self, p):
        name, args = p.get("name"), p.get("args") or {}
        if name == "larkx_edit":
            row, text, _, at_all = self._edit_target(args)
            chat_row = self.store.chat(row["chat"]) or {}
            title = _title(chat_row)
            warning = AT_ALL_CONFIRM_LINE if at_all else ""
            return {
                "action": {"name": name, "visible": title},
                "summary": "以你的身份编辑『%s』里你发出的消息。\n%s原内容：%s\n\n修改后（全文）：\n%s" % (
                    title, warning, (row["text"] or "")[:120], text),
                "preview": self._edit_preview(row, chat_row, title, text, args),
            }
        if name == "larkx_forward":
            row, targets = self._forward_target(args)
            source_title = _title(self.store.chat(row["chat"]) or {})
            sender = row.get("sender_name") or ("我" if row.get("mine") else UNKNOWN_SENDER)
            body = row["text"] or "[消息]"
            lines = "\n".join("『%s』（%s）" % (title, ident) for ident, title in targets)
            summary = "以你本人的身份转发『%s』里的消息\n原消息（%s）：%s\n目标（%d 个）：\n%s" % (
                source_title, sender, body[:200], len(targets), lines)
            preview = self._preview_common(
                "larkx_forward", "forward", body,
                target_name="、".join(title for _, title in targets),
                target_id=",".join(ident for ident, _ in targets),
            )
            visible = "转发到" + "、".join("『%s』" % title for _, title in targets)
            return {"action": {"name": name, "visible": visible}, "summary": summary, "preview": preview}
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
        if name in ("larkx_pin", "larkx_unpin"):
            row = self._pin_target(args)
            title = _title(self.store.chat(row["chat"]))
            verb = "置顶" if name == "larkx_pin" else "取消置顶"
            summary = "以你本人的身份在『%s』%s消息。\n消息：%s（%s）：%s" % (
                title, verb, row["sender_name"] or UNKNOWN_SENDER, local_time(row["at"]), (row["text"] or "")[:200])
            return {"action": {"name": name, "visible": title}, "summary": summary}
        text, specs = _content(args)
        text, at_all = _action_text(args, text)
        quoted = ""
        reply_to = ""
        reply_preview = ""
        quote_trunc = False
        quote_runes = 0
        if name == "larkx_send":
            chat = _required(args, "chat")
            row = self.store.chat(chat) or {}
            kind = row.get("kind") or "group"
            title = row.get("name") or (DM_UNKNOWN if kind == "dm" and row else chat)
            self._require_group_for_at_all(chat, at_all)
            if kind == "dm" and not row.get("name"):
                where = "这个私聊里的对方（还不知道是谁）"
            else:
                where = "『%s』一个人" % title if kind == "dm" else "群『%s』里的所有人" % title
            target = "%s〔%s〕" % (title, _kind_label(kind))
            target_name, target_id, target_kind = title, chat, "dm" if kind == "dm" else "group"
            reply_in_thread = _reply_in_thread(args)
            if args.get("reply_to"):
                resolved_reply_to = self._resolve_action_reply_to(chat, args["reply_to"])
                quoted = self._quoted(chat, resolved_reply_to, reply_in_thread)
                reply_to, reply_preview, quote_trunc, quote_runes = self._quoted_preview(chat, resolved_reply_to)
        elif name == "larkx_send_dm":
            user = _required(args, "user")
            if _at_all_arg(args):
                raise RpcError("@所有人 不能用于私聊；请改用群聊的 larkx_send。", "invalid_params")
            title = self.store.name(user) or user
            where = "『%s』一个人" % title
            target = "%s〔私聊〕" % title
            target_name, target_id, target_kind = title, user, "dm"
        else:
            raise RpcError("没有这个操作：%s" % name)
        mentions = _preview_mentions(args)
        warning = AT_ALL_CONFIRM_LINE if at_all else ""
        if not specs:
            summary = "以你本人的身份发飞书消息\n发给：%s\n%s%s内容（全文）：\n%s" % (target, quoted, warning, text)
            preview = self._preview_common(
                name, "send", text,
                target_name=target_name, target_id=target_id, target_kind=target_kind,
                mentions=mentions, reply_to=reply_to, reply_preview=reply_preview,
                extra_truncated=quote_trunc, extra_reason="card_cap", extra_runes=quote_runes,
            )
            return {"action": {"name": name, "visible": where}, "summary": summary, "preview": preview}
        # Read here, never uploaded here: the card shows what will be sent, and actions.do sends only that.
        media = _loaded(specs, self.private_dirs, args)
        self._remember_card(name, args, media)
        lines = [line for item in media for line in outbound.card_lines(item)]
        order = (["文字"] if text else []) + ["图片" if item["kind"] == "image" else "文件" for item in media]
        lines.append("按%s的顺序发，每样各是一条消息" % "、".join(order) if len(order) > 1 else "只发这一条消息")
        # The text comes last, as without media: nothing it says can pass for a line above it.
        body = "内容（全文）：\n%s" % text if text else "内容：没有文字"
        summary = "以你本人的身份发飞书消息\n发给：%s\n%s%s%s\n%s" % (target, quoted, warning, "\n".join(lines), body)
        preview = self._preview_common(
            name, "send", text,
            target_name=target_name, target_id=target_id, target_kind=target_kind,
            mentions=mentions, reply_to=reply_to, reply_preview=reply_preview,
            extra_truncated=quote_trunc, extra_reason="card_cap", extra_runes=quote_runes,
            attachments=[item["name"] for item in media],
        )
        return {"action": {"name": name, "visible": where}, "summary": summary, "preview": preview}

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
        media = _loaded(specs, self.private_dirs, args)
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

    def _quoted(self, chat, reply_to, reply_in_thread=None):
        """The confirmation's line for reply_to: where the reply goes and which message it answers."""
        m = self._same_chat_message(chat, reply_to) if isinstance(reply_to, str) else None
        if m is None:
            return "回复：话题里的一条消息（这里没有它的内容）\n"
        text = (m["text"] or "[消息]").replace("\n", " ")
        if len(text) > 200:
            text = text[:200] + "…"
        where = "以引用回复发在主消息流里" if reply_in_thread is False else "发在这条消息的话题里"
        return "回复：%s 的消息「%s」（%s）\n" % (m["sender_name"] or "系统", text, where)

    def actions_do(self, p):
        name, args = p.get("name"), p.get("args") or {}
        # Each request's send runs at most once, keyed on its id: without one, every later send would read as that one.
        request_id = _required(p, "request_id")
        key = "action:" + request_id
        if name == "larkx_edit":
            with self._session_lock:
                _required(args, "chat")
                mid = _required(args, "message_id")
                _required(args, "text")
                replayed, done = self._replay_existing_claim(key)
                if replayed:
                    return {"text": done, "message_ref": mid}
                row, text, mentions, at_all = self._edit_target(args)
                done = self._claim(key)
                if done:
                    return {"text": done, "message_ref": row["id"]}
                edit_fn = getattr(self.backend, "edit_message", None)
                if not edit_fn:
                    self.store.release_send(key)
                    raise RpcError("当前飞书连接不支持编辑消息。")
                try:
                    edit_kwargs = {"mentions": mentions}
                    if at_all:
                        edit_kwargs["at_all"] = True
                    ok = edit_fn(row["chat"], row["id"], text, **edit_kwargs)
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
        if name == "larkx_forward":
            with self._session_lock:
                row, targets = self._forward_target(args)
                done = self._claim(key)
                if done:
                    return _forward_action_result(done)
                if not callable(getattr(self.backend, "forward_message", None)):
                    self.store.release_send(key)
                    raise RpcError("当前飞书连接不支持转发消息。")
                me = self._account_id
                if not me:
                    self.store.release_send(key)
                    raise RpcError(SIGNED_OUT_ERROR)
                texts = frozenset(source.rstrip() for source in _command_texts(row) if source.rstrip())
                forwarded, rejected, uncertain = [], [], []
                for ident, title in targets:
                    echo_entry = None
                    if texts:
                        echo_entry = {"account": me, "chat": ident, "texts": texts,
                                      "matched": False, "expires": None}
                        self._remember_forward_echo(echo_entry)
                    try:
                        out = self.forward_message(
                            row["id"], ident, cid=_forward_cid(request_id, row["id"], ident))
                    except (SendPreparationError, SendRejectedError) as error:
                        if echo_entry is not None:
                            with self._lock:
                                self._pending_forward_echoes = [
                                    e for e in self._pending_forward_echoes if e is not echo_entry
                                ]
                        if isinstance(error, SendRejectedError):
                            reason = "飞书拒收（%s），没有转发" % error
                        else:
                            reason = "无法转发（%s），没有转发" % error
                        self._log("forward rejected: %s" % type(error).__name__)
                        rejected.append((ident, title, reason))
                        continue
                    except Exception as error:
                        if echo_entry is not None and not echo_entry["matched"]:
                            with self._lock:
                                echo_entry["expires"] = time.time() + AGENT_FRESH_SECONDS
                        self._log("forward result unknown: %s" % type(error).__name__)
                        uncertain.append((ident, title))
                        continue
                    new_id = str((out or {}).get("message_id") or "").strip() if isinstance(out, dict) else ""
                    if new_id:
                        self.store.record_sent_message("forward-echo:" + new_id, new_id, me)
                    if echo_entry is not None and not echo_entry["matched"]:
                        with self._lock:
                            if new_id:
                                echo_entry["id"] = new_id
                            echo_entry["expires"] = time.time() + AGENT_FRESH_SECONDS
                    elif echo_entry is None and new_id:
                        self._remember_forward_echo({
                            "account": me, "chat": ident, "texts": texts, "matched": False,
                            "expires": time.time() + AGENT_FRESH_SECONDS, "id": new_id,
                        })
                    forwarded.append((ident, title, new_id))
                parts = []
                for ident, title, new_id in forwarded:
                    if new_id:
                        parts.append("已转发到『%s』（%s），新消息（%s）" % (title, ident, new_id))
                    else:
                        parts.append("已转发到『%s』（%s），飞书未返回新消息 id" % (title, ident))
                for ident, title, reason in rejected:
                    parts.append("『%s』（%s）%s" % (title, ident, reason))
                for ident, title in uncertain:
                    parts.append("『%s』（%s）结果不确定，可能已经转发，不要重试，请先到飞书里确认" % (title, ident))
                if not forwarded and uncertain:
                    parts.insert(0, "没有确认的转发")
                report = "；".join(parts) + "。"
                if not forwarded and not uncertain:
                    self.store.release_send(key)
                    raise RpcError("这次转发没有成功：" + report)
                message_ref = forwarded[0][2] if len(targets) == 1 and len(forwarded) == 1 else ""
                stored = _forward_send_record(report, message_ref)
                self.store.finish_send(key, stored)
                return _forward_action_result(stored)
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
                with self._lock:
                    gen = self._account_gen
                    account = self._account_id
                if active:
                    self._note_own_reaction(mid, kind)
                (self.backend.react if active else self.backend.unreact)(mid, kind)
                # HTTP success alone does not confirm the gateway applied the change.
                current = self.backend.owner_reactions([mid]).get(mid)
                if current is None or (kind in current) != active:
                    raise RpcError("Reaction change not confirmed.")
                with self._lock:
                    if account and self._signed_in and self._account_gen == gen and self._account_id == account:
                        self.store.set_owner_reactions(mid, current, time.time(), account=account)
                result = "Reaction added" if active else "Reaction removed"
                self.store.finish_send(key, result)
                return {"text": result}
        if name in ("larkx_pin", "larkx_unpin"):
            with self._session_lock:
                row = self._pin_target(args)
                done = self._claim(key)
                if done:
                    return {"text": done}
                adding = name == "larkx_pin"
                verb = "置顶" if adding else "取消置顶"
                fn = getattr(self.backend, "pin_add" if adding else "pin_remove", None)
                if not fn:
                    self.store.release_send(key)
                    raise RpcError("当前飞书连接不支持置顶或取消置顶消息。")
                try:
                    ok = fn(row["chat"], row["id"])
                except SendRejectedError as e:
                    self.store.release_send(key)
                    raise RpcError("飞书拒绝了这次%s（%s）。" % (verb, e)) from e
                except SendPreparationError as e:
                    self.store.release_send(key)
                    raise RpcError("无法%s这条消息（%s）。" % (verb, e), "invalid_params") from e
                except RateLimitedError as e:
                    self.store.release_send(key)
                    raise RpcError("飞书置顶消息接口限流中，请稍后重试。", "rate_limited") from e
                except PinPreparationError as e:
                    self.store.release_send(key)
                    raise RpcError("无法%s这条消息（读取置顶信息失败，尚未修改）。" % verb) from e
                except Exception as e:
                    self._log("pin action failed: %s" % type(e).__name__)
                    ok = False
                if ok is False:
                    raise RpcError("%s结果不确定，请先去飞书确认，不要重复操作。" % verb)
                result = "已%s（%s）。" % (verb, row["id"])
                self.store.finish_send(key, result)
                return {"text": result}
        if name == "larkx_send":
            with self._session_lock:
                chat = _required(args, "chat")
                text, specs = _content(args)
                text, at_all = _action_text(args, text)
                replayed, done = self._replay_existing_claim(key)
                if replayed:
                    return _send_action_result(done)
                self._require_group_for_at_all(chat, at_all)
                mentions = _mentions(args, text, at_all)
                reply_in_thread = _reply_in_thread(args)
                raw_reply_to = args.get("reply_to")
                resolved_reply_to = self._resolve_action_reply_to(chat, raw_reply_to)
                if not specs:
                    return _send_action_result(self._send_once(key, chat, text, resolved_reply_to, mentions, at_all,
                                                               reply_in_thread=reply_in_thread,
                                                               raw_reply_to=raw_reply_to))
                self._need_signed_in()
                media, card = self._confirmed(name, args, specs, key)
                return _send_action_result(self._claim(key) or self._send(key, chat, text, resolved_reply_to, mentions,
                                                                        media, card, at_all,
                                                                        reply_in_thread=reply_in_thread,
                                                                        raw_reply_to=raw_reply_to))
        if name == "larkx_send_dm":
            with self._session_lock:
                self._need_signed_in()
                if _at_all_arg(args):
                    raise RpcError("@所有人 不能用于私聊；请改用群聊的 larkx_send。", "invalid_params")
                user = _required(args, "user")
                text, specs = _content(args)
                replayed, done = self._replay_existing_claim(key)
                if replayed:
                    return _send_action_result(done)
                media, card = self._confirmed(name, args, specs, key) if specs else ([], None)
                done = self._claim(key)
                if done:
                    return _send_action_result(done)
                try:
                    chat = self.backend.create_chat(user)
                except Exception:
                    self.store.release_send(key)
                    self._give_back_card(card)
                    raise
                return _send_action_result(self._send(key, chat, text, None, (), media, card))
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
        with self._session_lock, self._recall_lock:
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

    def _send_once(self, key, chat, text, reply_to, mentions=(), at_all=False, reply_in_thread=None, raw_reply_to=None):
        self._need_signed_in()
        return self._claim(key) or self._send(key, chat, text, reply_to, mentions, at_all=at_all,
                                              reply_in_thread=reply_in_thread, raw_reply_to=raw_reply_to)

    def _claim(self, key):
        """Takes key for one send: "" when it is this one's to do, else what the first one ended with."""
        claimed, result = self.store.claim_send(key)
        if claimed:
            return ""
        if result:
            return result
        raise RpcError(_UNKNOWN_SEND)

    def _send(self, key, chat, text, reply_to, mentions=(), media=(), card=None, at_all=False, reply_in_thread=None,
              raw_reply_to=None):
        root = reply_to or None
        if reply_to and reply_in_thread is not False:
            quoted = self._same_chat_message(chat, reply_to) or {}
            quoted_root = (quoted.get("root") or "").strip()
            # A main-stream quote's root points to the earlier message, not to the topic to reply in.
            if quoted_root not in ("", "0", reply_to) and self._in_topic(quoted, quoted_root):
                root = quoted_root
        if isinstance(raw_reply_to, str) and raw_reply_to.strip().startswith(REACTION_REQUEST_PREFIX):
            try:
                rechecked = self._resolve_action_reply_to(chat, raw_reply_to)
                if rechecked != reply_to:
                    raise RpcError("表情回复目标已变化，无法发送。", "invalid_params")
            except RpcError:
                self.store.release_send(key)
                self._give_back_card(card)
                raise
        thread_kwargs = {} if reply_in_thread is None else {"reply_in_thread": reply_in_thread}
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
                send_kwargs = dict(thread_kwargs)
                if at_all:
                    send_kwargs["at_all"] = True
                msg_id = self.backend.send(chat, text, root, mentions=mentions, **send_kwargs)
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
                msg_id = self.backend.send_media(chat, done, root, **thread_kwargs)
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
        if self.reaction_triggers is not None:
            try:
                self.reaction_triggers.poll(now, self._account_gen)
            except Exception as error:
                self._log("looking for your reactions failed: %s" % type(error).__name__)
        return {"things": things}

    def _read_owner_reactions(self, msgs, now, *, drop_stale=False, session=None):
        """Read the signed-in user's own reaction keys for msgs from local SQLite, refreshing stale or missing
        entries when signed in under the shared REACTION_LOOKUP_MOST cap, freshness intervals, and failure backoff.
        When drop_stale is True (inbox settlement evidence), unrefreshed stale entries are omitted; when False
        (chat reading tools), cached entries degrade gracefully on offline or upstream failures."""
        eligible = []
        seen = set()
        for m in msgs:
            mid = str(m.get("id") or "")
            if not mid or mid in seen or m.get("type") == "SYSTEM":
                continue
            seen.add(mid)
            eligible.append(m)
        if not eligible:
            return {}
        ids = [str(m["id"]) for m in eligible]
        with self._lock:
            account = self._account_id
            signed_in = self._signed_in
            gen = self._account_gen
            if not account:
                return {}
            if session is not None and (gen != session[0] or account != session[1]):
                return {}
            known = {i: (owner_reaction_keys(types), checked_at)
                     for i, (types, checked_at) in self.store.owner_reactions(ids, account=account).items()}
        sent = {str(m["id"]): m.get("at") or 0 for m in eligible}
        positions = {str(m["id"]): int(m.get("position") or 0) for m in eligible}

        def due(i):
            every = REACTION_OLD_REFRESH_SECONDS if now - sent[i] >= REACTION_OLD_SECONDS else REACTION_REFRESH_SECONDS
            return now - known.get(i, ([], 0))[1] >= every

        stale = [i for i in ids if due(i)]
        lookup = getattr(self.backend, "owner_reactions", None)
        if stale and signed_in and lookup:
            # The longest unread first (never read before anything), newer messages before older ones: a bounded
            # request per poll then reaches every candidate in turn instead of the same first ones each time.
            stale.sort(key=lambda i: (known.get(i, ([], 0))[1], -sent[i], -positions[i]))
            stale = stale[:REACTION_LOOKUP_MOST]
            if self._reaction_blocked(gen, now):
                if drop_stale:
                    for i in stale:
                        known.pop(i, None)
            else:
                try:
                    read = lookup(stale) or {}
                except Exception as e:
                    self._reaction_failed(e, gen, now)
                    if drop_stale:
                        for i in stale:
                            known.pop(i, None)
                else:
                    with self._lock:
                        if not self._signed_in or self._account_gen != gen or self._account_id != account:
                            return {}
                        for i in stale:
                            types = owner_reaction_keys(read.get(i))
                            self.store.set_owner_reactions(i, types, now, account=account)
                            known[i] = (types, now)
                    self._reaction_recovered(gen)
        elif drop_stale:
            for i in stale:
                known.pop(i, None)
        with self._lock:
            if self._account_gen != gen or self._account_id != account:
                return {}
            return dict(known)

    def _reaction_blocked(self, gen, now):
        """Whether reaction lookups are cooling down after a failure of this session."""
        with self._lock:
            failure = self._reaction_failure
            if failure and failure["generation"] != gen:
                self._reaction_failure = failure = None
            return bool(failure) and now < failure["next_at"]

    def _reaction_recovered(self, gen):
        suppressed = None
        with self._lock:
            if self._account_gen == gen:
                failure = self._reaction_failure
                if failure and failure["suppressed"]:
                    suppressed = (failure["status"] or "unknown", failure["category"], failure["suppressed"])
                self._reaction_failure = None
        if suppressed:
            self._log("reading your reactions recovered: status=%s category=%s suppressed=%d" % suppressed)

    def _reaction_failed(self, e, gen, now):
        """Classifies one failed reaction lookup and sets how long every reaction lookup waits after it."""
        status, category = _reaction_error_kind(e, getattr(self.backend, "Expired", None))
        status_label = status or "unknown"
        prev_summary = None
        log_line = None
        with self._lock:
            if self._account_gen == gen:
                current = self._reaction_failure
                if current and current["generation"] != gen:
                    current = None
                same = (current and current["status"] == status and current["category"] == category)
                if not same:
                    if current and current["suppressed"]:
                        prev_summary = (current["status"] or "unknown", current["category"], current["suppressed"])
                    current = {"generation": gen, "status": status, "category": category,
                               "failures": 0, "next_at": now, "last_log_at": None, "suppressed": 0}
                current["failures"] += 1
                if category == "recoverable":
                    delay = REACTION_RETRY_BACKOFF[min(current["failures"] - 1, len(REACTION_RETRY_BACKOFF) - 1)]
                elif category == "unknown":
                    # Allow one immediate retry for an unclassified exception to preserve existing behavior,
                    # then back off like a recoverable failure if it keeps repeating.
                    delay = 0 if current["failures"] == 1 else REACTION_RETRY_BACKOFF[
                        min(current["failures"] - 2, len(REACTION_RETRY_BACKOFF) - 1)
                    ]
                else:
                    delay = REACTION_NON_RECOVERABLE_COOLDOWN
                current["next_at"] = now + delay
                if current["last_log_at"] is not None and now - current["last_log_at"] < REACTION_ERROR_LOG_WINDOW:
                    current["suppressed"] += 1
                else:
                    retry_part = " retry_in=%ds" % delay if delay else ""
                    suffix = " suppressed=%d" % current["suppressed"] if current["suppressed"] else ""
                    log_line = "reading your reactions failed: status=%s category=%s error=%s%s%s" % (
                        status_label, category, type(e).__name__, retry_part, suffix)
                    current["suppressed"] = 0
                    current["last_log_at"] = now
                self._reaction_failure = current
        if prev_summary:
            self._log("reading your reactions failed: status=%s category=%s suppressed=%d" % prev_summary)
        if log_line:
            self._log(log_line)

    def _owner_reactions_for_messages(self, rows):
        """Return {message_id: [reaction_keys]} for the signed-in user's own reactions on rows."""
        known = self._read_owner_reactions(rows, time.time(), drop_stale=False)
        return {mid: types for mid, (types, _) in known.items() if types}

    def _attach_reactions(self, asking, now):
        """Hands the user's own reaction on a conversation's unanswered messages to the hub as evidence (owner_response):
        the newest such message's. Only direct chats and conversations that mention the user are asked about. Reads come
        from the store, refreshed when stale (older messages less often), in one bounded request per poll that takes the
        longest unread first. Failed requests are classified and cooled down so a broken upstream does not get queried on
        every inbox poll."""
        with self._lock:
            session = (self._account_gen, self._account_id)
        if not session[1]:
            return
        known = self._read_owner_reactions(
            [m for _, msgs in asking for m in msgs], now, drop_stale=True, session=session
        )
        if not known:
            return
        with self._lock:
            if self._account_gen != session[0] or self._account_id != session[1]:
                return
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
        feed_groups = self._feed_groups_for_chat(chat["id"]) if kind == "group" else ()
        opted_in = self._is_triage_opted_in(chat["id"])
        if kind == "group" and not opted_in and chat.get("mute") == "muted":
            return None
        title = _title(chat)
        reply_to = "回复会以你本人的身份发给『%s』" % title
        if not dm:
            where = "的这个话题" if root else ""
            reply_to = "回复会以你本人的身份发到群『%s』%s，群里所有人都能看到" % (title, where)
        if root or (kind == "group" and opted_in):
            older = "\n".join(_inbox_line(m, self._account_id) for m in recent[:-1])
            context = ("较早的消息：\n" + older + "\n\n" if older else "") + "最新消息：\n" + _inbox_line(last, self._account_id)
        elif dm or is_bot:
            context = "\n".join(_line(m) for m in recent)
        else:
            context = "\n".join(_inbox_line(m, self._account_id) for m in recent)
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
        for gname in feed_groups:
            thing["tags"].append({"key": TAG_FEED_GROUP, "value": gname, "name": gname})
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
        with self._session_lock:
            self._send_once("reply:" + key, chat, text, root or None, mentions)
        return {}

    def inbox_settle(self, p):
        """Report open hub inbox threads that are already settled (replied, read in Feishu, muted or gone)."""
        threads = p.get("threads") or []
        if not isinstance(threads, list) or not threads:
            return {"settled": {}}
        if not self._settle_lock.acquire(blocking=False):
            return {"settled": {}}
        try:
            parsed = []
            chat_ids = []
            seen_threads = set()
            for raw in threads:
                if not isinstance(raw, str) or not raw.strip() or raw in seen_threads:
                    continue
                seen_threads.add(raw)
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
                    valid_states = [
                        st for st in states.values()
                        if isinstance(st, dict) and st.get("id") and not st.get("unreadable")
                    ]
                    if valid_states:
                        self.store.upsert_feed_chats(valid_states, now)
                except Exception as e:
                    self._log("reading chat states for settle failed: %s" % type(e).__name__)

            settled = {}
            chat_rows = {}
            for thread, chat, root in parsed:
                st = states.get(chat) if isinstance(states, dict) else None
                row = chat_rows.get(chat)
                if row is None:
                    row = self.store.chat(chat) or {}
                    chat_rows[chat] = row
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
                        and not self._is_triage_opted_in(chat)):
                    settled[thread] = "muted"
            return {"settled": settled}
        finally:
            self._settle_lock.release()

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
        if m.get("recalled"):
            out["recalled"] = True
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
            quoted = self._same_chat_message(m["chat"], m["parent"])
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
        entry = next((x for x in m["media"] if x.get("key") == parts[2]), None)
        cover = False
        if entry is None:
            entry = next((x for x in m["media"] if x.get("cover") == parts[2]), None)
            cover = entry is not None
        entry = entry or {}
        mime, data = self.backend.download(m["id"], m["chat"], parts[2], most)
        if cover:
            # The entry describes its video; the cover ref itself is a picture, so a non-image header (or the
            # video's own MIME) is not its hint.
            header = mime_type(mime)
            served = media_mime("image", data, "", header if header.startswith("image/") else "")
        else:
            served = media_mime(entry.get("kind") or "", data, entry.get("mime") or "", mime)
        return {"mime": served, "data": base64.b64encode(data).decode()}

    # archive

    def archive_changes(self, p):
        cursor = p.get("cursor") or ""
        limit = int(p.get("limit") or 20)
        seq = int(cursor) if cursor else 0
        self._prune(seq)
        rows = self.store.after(seq, ARCHIVE_ROWS, limit)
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
            if getattr(self.store, "wal_checkpoint_pending", False):
                try:
                    self.store.flush_wal_checkpoint()
                except Exception as e:
                    self._log("flushing pending wal checkpoint failed: %s" % type(e).__name__)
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
            if getattr(self.store, "wal_checkpoint_pending", False):
                self._log("wal checkpoint busy after pruning; will retry")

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
            "messages": [_archive_message(m, post_markdown=True) for m in rows],
        }

    # history (docs/protocol/connector-protocol.md "History")

    def history_chats(self, _):
        """List conversations whose older history can be imported into the Persona knowledge base."""
        feed_fn = getattr(self.backend, "feed_cards", None)
        now = time.time()
        if self._signed_in and feed_fn and now - self._history_chats_synced_at >= HISTORY_CHATS_CACHE_SECONDS:
            try:
                res = feed_fn(limit=FEED_SYNC_LIMIT, include_done=True, include_box=True) or {}
                valid_chats = [item for item in (res.get("chats") or []) if isinstance(item, dict) and item.get("id")]
                if valid_chats:
                    self.store.upsert_feed_chats(valid_chats, now)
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
                messages.append(_archive_message(r, post_markdown=True))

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
                "message": _archive_message(m, post_markdown=True),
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

    # items (docs / wiki / calendar discovery for Persona knowledge base)

    def _collect_doc_bodies(self, candidates, generation, account, forgotten):
        from . import docs

        def active():
            return self._generation_active(generation, account) and self.store.forgotten() == forgotten

        def before_request():
            time.sleep(max(0, self._next_doc_request - time.monotonic()))
            remaining = deadline - time.monotonic()
            if remaining <= 0 or not self._generation_active(generation, account):
                raise TimeoutError
            self._next_doc_request = time.monotonic() + 0.3
            return remaining

        if not candidates or not account or not self._history_lock.acquire(blocking=False):
            return active()
        guard = docs.collection_guard.set(before_request)
        try:
            end = time.monotonic() + 5
            versions = {}
            left = 4
            # Rotate even after errors so inaccessible hits cannot starve the rest.
            cursor = "doc_cursor:" + hashlib.sha256(account.encode()).hexdigest()
            start = _parse_int(self.store.get_meta(cursor)) % (len(candidates) or 1)
            for index, (entry, updated) in enumerate(candidates[start:] + candidates[:start], start):
                if not left or max(time.monotonic(), self._next_doc_request) >= end:
                    break
                if not active():
                    return False
                try:
                    link = docs.parse_doc_url(entry.get("url"))
                    if link["token"] != entry["id"]:
                        continue
                    key = "doc_version:" + hashlib.sha256((account + ":" + entry["id"]).encode()).hexdigest()
                    if float(self.store.get_meta(key, "-1")) >= updated:
                        continue
                    self.store.set_meta(cursor, index + 1)
                    left -= 1
                    deadline = min(end, time.monotonic() + 4)
                    raw = self.read_document(link["url"])
                    if not (raw.get("authority") or {}).get("copy", True):
                        continue
                    body = docs.to_markdown(raw, include_title=False, include_image_urls=False)
                    partial = raw.get("partial") or len(body) > 100_000
                    body = body[:100_000]
                    data = body.encode()
                    if data:
                        entry.update(content=body, body_hash=hashlib.sha256(data).hexdigest(),
                                     body_bytes=len(data), body_state="truncated" if partial else "complete",
                                     body_fetched_at=rfc3339(time.time()))
                    versions[key] = updated
                except docs.DocError as exc:
                    if exc.status == 429:
                        self._next_doc_request = time.monotonic() + 60
                        break
                    if exc.status == 401:
                        break
                except Exception as exc:
                    self._log("collecting doc body failed: %s" % type(exc).__name__)
            # A discarded batch must leave all its versions eligible for the next poll.
            if not active():
                return False
            for key, updated in versions.items():
                try:
                    self.store.set_meta(key, updated)
                except Exception as exc:
                    self._log("saving doc version failed: %s" % type(exc).__name__)
            return True
        finally:
            docs.collection_guard.reset(guard)
            self._history_lock.release()

    def items_list(self, _):
        """Return recent Feishu cloud docs, Wiki and calendar items for Persona's knowledge base."""
        if not self._signed_in:
            return {"items": []}
        generation, me = self._account_gen, self._account_id
        forgotten = self.store.forgotten()
        items, candidates = [], []
        search_fn = getattr(self.backend, "search_docs", None)
        if search_fn:
            try:
                res = search_fn("", limit=30) or {}
            except Exception as e:
                self._log("listing doc items failed: %s" % type(e).__name__)
                res = {}
            seen = set()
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
                if h.get("doc_type", "doc") in ("doc", "docx", "wiki"):
                    candidates.append((entry, _parse_float(h.get("update_at"))))
        try:
            items.extend(self._calendar_items())
        except Exception as e:
            self._log("listing calendar items failed: %s" % type(e).__name__)
        if not self._collect_doc_bodies(candidates, generation, me, forgotten):
            return {"items": []}
        return {"items": items}

    def _calendar_items(self):
        """Calendar items for the knowledge base: busy occurrences from yesterday through 8 days ahead, then the
        latest occurrences from the 90 days behind. Every occurrence is emitted under the one stable kind "events",
        because the hub keys its records by (kind, id): an occurrence that changed kind as it aged would otherwise
        leave a second record behind forever.

        Calendar problems never cost the docs items: each read soft-fails to no items and logs only the error type.
        """
        fn = getattr(self.backend, "calendar_events", None)
        if not fn or not callable(fn):
            return []
        self._refresh_tz()
        now = time.time()
        from_ts = int(now - CALENDAR_EVENTS_BEHIND_HOURS * 3600)
        ahead = int(now + CALENDAR_EVENTS_AHEAD_DAYS * 86400)
        items, seen = [], set()
        # Read both ends of the window: one answer alone would drop the other end of a busy calendar.
        for order in ("oldest", "newest"):
            try:
                events = self._calendar_call(fn, from_ts, ahead, CALENDAR_EVENTS_MOST, order)
            except Exception as e:
                self._log("listing calendar events failed: %s" % type(e).__name__)
                continue
            for ev in events:
                if not isinstance(ev, dict):
                    continue
                event_id = str(ev.get("id") or "").strip()
                title = str(ev.get("title") or "").strip()
                start = _parse_int(ev.get("start"))
                if not event_id or not title or not _kb_id(event_id) or event_id in seen:
                    continue
                if start < from_ts or start >= ahead:
                    continue
                seen.add(event_id)
                items.append(_calendar_item("events", ev))
        meetings_from = int(now - CALENDAR_MEETINGS_DAYS * 86400)
        try:
            meetings = self._calendar_call(fn, meetings_from, from_ts, CALENDAR_MEETINGS_MOST, "newest")
        except Exception as e:
            self._log("listing calendar meetings failed: %s" % type(e).__name__)
            meetings = []
        for ev in meetings:
            if not isinstance(ev, dict):
                continue
            event_id = str(ev.get("id") or "").strip()
            title = str(ev.get("title") or "").strip()
            start = _parse_int(ev.get("start"))
            if not event_id or not title or not _kb_id(event_id):
                continue
            if start < meetings_from or start >= from_ts or event_id in seen:
                continue
            seen.add(event_id)
            items.append(_calendar_item("events", ev))
        return items

    def _calendar_call(self, fn, start, end, limit, order):
        """Ask the backend for one end of a window; older backends take no order and answer oldest first."""
        if order == "newest":
            accepts_order = False
            try:
                params = list(inspect.signature(fn).parameters.values())
                accepts_order = any(p.name == "order" or p.kind == p.VAR_KEYWORD for p in params)
            except (TypeError, ValueError):
                pass
            if accepts_order:
                return fn(start, end, limit, order=order) or []
            return list(reversed(fn(start, end, limit) or []))
        return fn(start, end, limit) or []

    def items_doc_title(self, p):
        """Resolve a Feishu/Lark document or Wiki link title read-only."""
        url = str(p.get("url") or "").strip()
        _, token = feed.extract_feishu_doc_token(url)
        if not token or not self._signed_in:
            return {"title": ""}
        batch_fn = getattr(self.backend, "doc_titles", None)
        if batch_fn:
            try:
                titles = batch_fn([url]) or {}
            except Exception:
                titles = {}
            title = str(titles.get(url) or "").strip() if isinstance(titles, dict) else ""
            if title:
                return {"title": title}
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

    def _invalidate_session(self, *, clear_reactions=False):
        """Atomically fence off the active session under self._lock before sign-out or account switch."""
        with self._lock:
            self._signed_in = False
            self._expired = False
            self._link_up = False
            self._account = ""
            self._account_id = ""
            self._own_chats = {}
            self._members_cache = {}
            self._member_counts = {}
            self._open_chat_ids = {}
            self._history_chats_synced_at = 0.0
            self._account_gen += 1
            self._signed_in_at = 0.0
            self._bot_identity_cache.clear()
            self._paired_bot_cache = (-1, 0.0, "")
            self._reaction_failure = None
            self._unpushed_backoff.clear()
            self._feed_group_state = _empty_feed_group_state()
            if clear_reactions:
                self.store.clear_owner_reactions()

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
        # Fence off any previously signed-in session before backend.login_finish() mutates backend auth/client,
        # so no concurrent reaction lookup or cache write can attribute the incoming account's data to the previous one.
        self._stop.set()
        self._invalidate_session(clear_reactions=False)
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
            prev_account = self._account_id
            self._invalidate_session(clear_reactions=True)
            if prev_account:
                self.store.clear_pending_agent_handovers(prev_account)
            self.backend.logout()
            self.hub.call(SECRETS + "delete", {"contribution": ID})
            self._clear_guest_progress()
            if self.guest_pace is not None:
                self.guest_pace.forget()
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


def _loaded(specs, private, args=None):
    try:
        relays = outbound.relay_roots(private)
        # The hub relays a sandboxed file into its data directory and records the
        # host source path under __persona_media_relay. Show the source path on
        # the card and in fingerprints, not the internal staging path; the bytes
        # were read from the staging copy after the hub's host-side checks.
        meta = (args or {}).get("__persona_media_relay")
        by_kind = {}
        if isinstance(meta, dict):
            for value in meta.values():
                if isinstance(value, dict) and value.get("kind"):
                    by_kind.setdefault(value["kind"], value)
        items = [
            outbound.load(
                kind, path, private, relay_roots=relays,
                source_path=(by_kind.get(kind) or {}).get("source"),
            )
            for kind, path in specs
        ]
        for item in items:
            entry = by_kind.get(item["kind"])
            if entry and isinstance(entry.get("source"), str) and entry["source"]:
                item["path"] = entry["source"]
        return items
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


_INBOX_CHAT_ISSUES = (
    ("疑似会话名称", re.compile(r"[\u3400-\u9fff]|[A-Za-z] +[A-Za-z]|^[@#]")),
    ("空白项或空白字符", re.compile(r"^$|\s")),
    ("通配符", re.compile(r"[*?＊？]")),
    ("分隔符", re.compile(r"[,;|，；、｜\t\r\n]")),
)


def inbox_chat_hints(config, triage_chats, exclude_chats):
    """Check raw entries for common mistakes, but only report overlap between effective IDs."""
    hints = []
    for field in ("inbox_triage_chats", "inbox_exclude_chats"):
        entries = config.get(field)
        if not isinstance(entries, (list, tuple)):
            continue
        issues = [label for label, pattern in _INBOX_CHAT_ISSUES
                  if any(isinstance(entry, str) and pattern.search(entry) for entry in entries)]
        if issues:
            hints.append("%s 里有%s。请用 larkx_chats 查询精确的会话 ID，每项只填一个。" % (field, "、".join(issues)))
    if not triage_chats.isdisjoint(exclude_chats):
        hints.append("inbox_triage_chats 和 inbox_exclude_chats 里有相同的会话 ID，排除优先。"
                     "请用 larkx_chats 核对精确的会话 ID，只在一处保留。")
    raw_feed_groups = config.get("inbox_triage_feed_groups")
    if isinstance(raw_feed_groups, (list, tuple)):
        bad = [
            entry for entry in raw_feed_groups
            if not isinstance(entry, str) or not entry.strip() or len(entry.strip()) > FEED_GROUP_NAME_MOST
            or any(ord(ch) < 32 or 127 <= ord(ch) <= 159 for ch in entry)
        ]
        if bad:
            hints.append("inbox_triage_feed_groups 里有空白、超长或含控制字符的分组项，已忽略无效项。")
    return hints


def _empty_feed_group_state():
    return {
        "generation": -1,
        "account": "",
        "complete": False,
        "group_to_chats": {},
        "chat_to_groups": {},
        "refreshed_at": 0.0,
        "last_error": "",
    }


def normalize_triage_feed_groups(raw):
    """Normalize configured personal feed group names/IDs; invalid entries are dropped safely."""
    if not isinstance(raw, (list, tuple)):
        return ()
    out = []
    seen = set()
    for item in raw:
        if not isinstance(item, str):
            continue
        clean = item.strip()
        if not clean or len(clean) > FEED_GROUP_NAME_MOST:
            continue
        if any(ord(ch) < 32 or 127 <= ord(ch) <= 159 for ch in clean):
            continue
        key = clean.casefold()
        if key in seen:
            continue
        seen.add(key)
        out.append(clean)
        if len(out) >= FEED_GROUPS_MOST:
            break
    return tuple(out)


def normalize_feed_groups_refresh_seconds(value):
    """Clamp personal feed group refresh interval to [FEED_GROUPS_REFRESH_MIN, FEED_GROUPS_REFRESH_MAX]."""
    if isinstance(value, bool) or value is None:
        return FEED_GROUPS_REFRESH_DEFAULT
    try:
        n = int(value)
    except (TypeError, ValueError):
        return FEED_GROUPS_REFRESH_DEFAULT
    if n < FEED_GROUPS_REFRESH_MIN:
        return FEED_GROUPS_REFRESH_MIN
    if n > FEED_GROUPS_REFRESH_MAX:
        return FEED_GROUPS_REFRESH_MAX
    return n


def normalize_auto_react_emoji(value):
    """Feishu emoji key for opt-in auto acknowledgement reactions (defaults to OK)."""
    s = value.strip() if isinstance(value, str) else ""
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


_MD_LINK_RE = re.compile(r"!?\[([^\]\n]*)\]\((?:[^)\s]+)(?:\s+\"[^\"]*\")?\)")
_MD_HEADING_RE = re.compile(r"^\s{0,3}#{1,6}\s+")
_MD_QUOTE_RE = re.compile(r"^\s{0,3}>\s?")
_MD_BULLET_RE = re.compile(r"^\s*[-*+]\s+")
_MD_BOLD_RE = re.compile(r"\*\*([^*]+)\*\*")
_MD_BOLD_UNDER_RE = re.compile(r"__([^_]+)__")
_MD_ITALIC_RE = re.compile(r"(?<!\w)\*([^*]+)\*(?!\w)")
_MD_STRIKE_RE = re.compile(r"~~([^~]+)~~")
_MD_CODE_FENCE_RE = re.compile(r"```[^\n]*\n?(.*?)```", re.S)
_MD_CODE_RE = re.compile(r"`([^`]*)`")
_MD_AUTOLINK_RE = re.compile(r"<(https?://[^\s>]+)>")
_MD_ESCAPE_RE = re.compile(r"\\([%s])" % re.escape(string.punctuation))
_WS_RE = re.compile(r"\s+")


def _canonical_echo_text(value):
    """Conservative form of a body for echo matching: keeps every word, number and punctuation mark,
    only dropping whitespace, escapes and Markdown syntax that a rich-text round trip adds or removes."""
    text = unicodedata.normalize("NFC", value).replace("\r\n", "\n").replace("\r", "\n")
    text = _MD_ESCAPE_RE.sub(r"\1", text)
    text = _MD_CODE_FENCE_RE.sub(lambda m: m.group(1), text)
    text = _MD_CODE_RE.sub(lambda m: m.group(1), text)
    text = _MD_LINK_RE.sub(lambda m: m.group(1), text)
    text = _MD_AUTOLINK_RE.sub(lambda m: m.group(1), text)
    lines = []
    for line in text.split("\n"):
        line = _MD_HEADING_RE.sub("", line)
        line = _MD_QUOTE_RE.sub("", line)
        line = _MD_BULLET_RE.sub("", line)
        line = _MD_BOLD_RE.sub(lambda m: m.group(1), line)
        line = _MD_BOLD_UNDER_RE.sub(lambda m: m.group(1), line)
        line = _MD_ITALIC_RE.sub(lambda m: m.group(1), line)
        line = _MD_STRIKE_RE.sub(lambda m: m.group(1), line)
        lines.append(line)
    return _WS_RE.sub("", "".join(lines))


def echo_fingerprints(text, markdown="", msg_type=""):
    """Canonical forms of a sent text, or of a read-back's text and Markdown without a rich-text title line. In them an
    @name or an <at> tag is what it is in that text: words."""
    forms = {_canonical_echo_text(without_marks(_command_texts_for(msg_type, value)[-1])) for value in (text, markdown)}
    return forms - {""}


def read_back_fingerprints(message):
    """Canonical forms of an own message, each real mention in it as the mark of its account. None at all when the message
    has mentions and the decoder did not mark them."""
    if message.get("marked") is None:
        return set() if message.get("mentions") else echo_fingerprints(
            message.get("text"), message.get("markdown"), message.get("type"))
    return {_canonical_echo_text(form) for form in message["marked"]} - {""}


def answer_fingerprint(text, people):
    """The canonical form of an answer with the mentions larkx itself would make of people in it, and the ids of those
    found. An <at> tag the assistant wrote is words."""
    marked, found = mark_mentions(without_marks(text), people)
    return _canonical_echo_text(marked), found


def sent_fingerprint(text, row):
    """The canonical form of the text a sender says it sent for the delivery row: the offered answer as it was, or one
    whose mentions are written as @name or as <at> tags."""
    names = delivery_mentions(row)
    people = [{"id": account, "name": known[0]} for account, known in names.items()]
    as_offered, _ = answer_fingerprint(text, people)
    if as_offered == row["fingerprint"]:
        return as_offered
    return _canonical_echo_text(with_accounts(mark_mentions(mark_at_tags(without_marks(text)), people)[0], names))


def _command_texts_for(msg_type, text):
    """Where a command may start in text: itself, and for rich text also the body under its title line."""
    text = text or ""
    out = [text]
    if msg_type == "POST":
        first, newline, body = text.lstrip().partition("\n")
        # The decoder's Markdown form has the same line with its punctuation escaped.
        if newline and re.match(r"(\[富文本\]|\\\[富文本\\\])( |$)", first):
            out.append(body)
    return out


def _command_texts(m):
    """Where a command may start in m: its text, and for rich text also the body under its title line."""
    return _command_texts_for(m.get("type"), m.get("text") or "")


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


def _withdrawn(m):
    """Whether m was recalled or deleted. The store still has its text, which is nobody else's to see any more."""
    return bool(m.get("recalled") or m.get("deleted"))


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


def _preview_mentions(args):
    out = []
    if _at_all_arg(args):
        out.append(AT_ALL_NAME)
    for item in args.get("mentions") or []:
        if isinstance(item, dict):
            name = item.get("name")
            if isinstance(name, str) and name.strip():
                out.append(name.strip())
    return out


def _forward_cid(request_id, message_id, target_chat_id):
    """A stable request cid per target so a retried forward cannot copy the message twice."""
    raw = "larkx_forward|%s|%s|%s" % (request_id, message_id, target_chat_id)
    return hashlib.sha256(raw.encode("utf-8")).hexdigest()[:10]


FORWARD_RESULT_TAG = "larkx-forward:"


def _forward_send_record(text, message_ref=""):
    """The send ledger's forward record: the report plus a single forwarded target's message id, if any. The
    structured record keeps a replayed request_id on its original answer, whatever its args say now."""
    record = {"text": text}
    if message_ref:
        record["message_ref"] = message_ref
    return FORWARD_RESULT_TAG + json.dumps(record, ensure_ascii=False)


def _forward_action_result(stored):
    """actions.do's forward answer from the send ledger's record; plain legacy text keeps no message_ref."""
    if isinstance(stored, str) and stored.startswith(FORWARD_RESULT_TAG):
        try:
            record = json.loads(stored[len(FORWARD_RESULT_TAG):])
        except ValueError:
            record = None
        if isinstance(record, dict) and isinstance(record.get("text"), str):
            out = {"text": record["text"]}
            ref = record.get("message_ref")
            if isinstance(ref, str) and ref:
                out["message_ref"] = ref
            return out
    return {"text": stored}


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


def _reaction_fold_key(msg_id, chat_id, chat_kind, topic_id, thread):
    """Mirrors Hub channel.PluginRunExt + SharesReplyDestination so folded runs match Hub semantics exactly."""
    msg_id = str(msg_id or "").strip()
    chat_id = str(chat_id or "").strip()
    chat_kind = str(chat_kind or "").strip()
    topic_id = str(topic_id or "").strip()
    thread = str(thread or "").strip()
    if (chat_id and not topic_id and chat_kind in ("group", "direct")
            and (not thread or (msg_id and thread == chat_id + ":" + msg_id))):
        scope = "chat:" + chat_kind
    elif thread:
        scope = "thread:" + thread
    elif chat_id and topic_id and chat_kind != "direct":
        scope = "topic"
    else:
        return ""
    return json.dumps([chat_id, topic_id, thread, scope], separators=(",", ":"))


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


def _line(m, marks=""):
    return "%s%s（%s）：%s" % (m["sender_name"] or "系统", marks, local_time(m["at"]), m["text"])


def _inbox_line(m, me):
    """A line of an inbox item's context, with whom the message @s marked right after its sender."""
    name = m["sender_name"]
    return _line(dict(m, sender_name=name and (_plain_name(name) or UNKNOWN_SENDER)), _mention_marks(m, me))


_NAME_PUNCTUATION = str.maketrans({":": " ", "：": " ", "（": "(", "）": ")"})


def _plain_name(name):
    """A display name that is safe before a context line's colon. The hub takes what follows the first colon for the
    message's text and looks for the user's mark, brackets or not, in what precedes it. So a name keeps no colon, line
    break or full-width bracket, and no @ that would spell one of the marks."""
    return re.sub(r"[@＠]+(?=了我|所有人)", "", " ".join(name.translate(_NAME_PUNCTUATION).split()))


def _mention_marks(m, me):
    """Whom m @s, as marks after its sender: the signed-in user me, everyone, then anybody else by name. The hub's tier
    criteria read the first two exactly as written, and a Lark group message without them did not @ the user."""
    named, everyone, unknown, names = False, False, not me, {}
    for mention in m.get("mentions") or []:
        user, name = str(mention.get("id") or "").strip(), _plain_name(mention.get("label") or "")
        unknown = unknown or not user
        if user.lower() in ("all", "ou_all"):
            everyone = True
        elif me and user == me:
            named = True
        elif name:
            names[name] = names.get(name) or bool(me and user)
    # A push's at_me may stand for an @ of everyone, and the hub takes both marks together for an @ of the user. So
    # at_me alone does not mark the user when the message's own mentions name everyone and, by id, nobody who is the user.
    at_me = named or bool(m.get("at_me")) and (unknown or not everyone)
    # When the message @s the user, a name whose id does not show it is somebody else's may be the user's own.
    others = [name for name, somebody_else in names.items() if somebody_else or not at_me]
    return "%s%s%s" % ("（@了我）" if at_me else "", "（@所有人）" if everyone or m.get("at_all") else "",
                       "（提及他人 %s）" % "、".join(others) if others else "")


def _message_line(m, owner_reactions=(), replies=None):
    """One larkx_messages / larkx_context line: prefixes message id, non-empty topic root/parent ids for reply_to,
    recalled=true for recalled messages, thread reply count when known, and the signed-in user's own reaction keys when
    present."""
    msg_id = m.get("id") or ""
    root = m.get("root") or ""
    parent = m.get("parent") or ""
    meta = []
    if msg_id:
        meta.append("id=%s" % msg_id)
    if m.get("recalled"):
        meta.append("recalled=true")
    if root and root != "0" and root != msg_id:
        meta.append("root=%s" % root)
    if parent and parent != "0" and parent != root and parent != msg_id:
        meta.append("parent=%s" % parent)
    if isinstance(replies, int) and not isinstance(replies, bool) and replies > 0:
        meta.append("replies=%d" % replies)
    reactions = list(dict.fromkeys(
        k for k in (owner_reactions or ())
        if isinstance(k, str) and re.fullmatch(r"[a-zA-Z0-9_+-]{1,64}", k)
    ))
    if reactions:
        meta.append("my_reactions=%s" % ",".join(reactions))
    line = _line(m)
    return "[%s] %s" % (" ".join(meta), line) if meta else line


def _thread_media(msg_id, media):
    kind = media.get("kind") or "file"
    out = {"kind": kind}
    # The thread-media contract keeps Ref for pictures and static stickers: a video shows only its cover Thumb,
    # and file and voice entries are descriptions (name, size, mime, duration) without a fetchable ref.
    if media.get("key") and kind in ("image", "sticker"):
        out["ref"] = media_ref(msg_id, media["key"])
    if media.get("cover"):
        out["thumb"] = media_ref(msg_id, media["cover"])
    if media.get("name"):
        out["name"] = media["name"]
    mime = mime_type(media.get("mime"))
    if mime:
        out["mime"] = mime
    if isinstance(media.get("size"), int) and not isinstance(media["size"], bool) and media["size"] > 0:
        out["size"] = media["size"]
    duration = media.get("duration_ms")
    if isinstance(duration, int) and not isinstance(duration, bool) and duration > 0:
        # Whole seconds, rounded down, and at least 1 so a positive sub-second clip is not reported as 0.
        out["duration"] = max(1, duration // 1000)
    if media.get("kind") == "video":
        width, height = media.get("cover_width"), media.get("cover_height")
        if isinstance(width, int) and width > 0 and isinstance(height, int) and height > 0:
            out["width"], out["height"] = width, height
    return out


def _archive_message(m, *, post_markdown=False):
    """Only knowledge imports opt into Markdown. History and thread tools return plain text."""
    text = m["text"]
    if m["type"] in ("POST", "CARD", "MERGE_FORWARD"):
        if m.get("deleted") or m.get("recalled"):
            return {"id": m["id"], "position": str(m["position"]), "type": m["type"], "text": "",
                    "at": rfc3339(m["at"])}
        if post_markdown and m["type"] == "POST":
            text = m.get("markdown") or text
    out = {"id": m["id"], "position": str(m["position"]), "sender_id": m["sender"], "sender_name": m["sender_name"],
           "type": m["type"], "text": text, "at": rfc3339(m["at"])}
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
