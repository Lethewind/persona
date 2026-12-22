"""The backend on LarkAgentX. LarkAgentX has no license, so the package does not carry its code: on first start it is
downloaded from GitHub at the commit in upstream.json and checked file by file, and its dependencies are installed from
the hash-locked requirements.txt. Nothing here imports it at the top: the handshake must not wait for either."""
import asyncio
import hashlib
import io
import json
import os
import re
import shutil
import string
import subprocess
import sys
import tarfile
import time
import urllib.parse
import urllib.request
import zlib
from pathlib import Path

UPSTREAM = os.path.join(os.path.dirname(os.path.abspath(__file__)), "upstream.json")
FETCH_SECONDS = 120
ARCHIVE_MOST = 64 << 20
PIP_SECONDS = 300
PYPI_INDEX = "https://pypi.org/simple"
# A connection that lasted this long was fine: the next failure starts the backoff over.
STEADY_SECONDS = 60
BACKOFF_MOST = 60


class Expired(Exception):
    """The session is over: the user has to scan again. Not being able to reach Feishu is any other exception."""


class HistoryUnreadableError(Exception):
    """The account can no longer read a conversation's history (left, dissolved, or unauthorized)."""


class RateLimitedError(Exception):
    """Upstream rate limit with an optional retry_after_ms hint."""
    def __init__(self, message="rate limited", retry_after_ms=5000):
        super().__init__(message)
        self.retry_after_ms = max(0, int(retry_after_ms or 0))


def _fields(raw):
    """The length-delimited fields of a protobuf message, the last of each by number, as bytes. Enough to read the
    rich text's few string properties without generated classes; anything malformed ends the read, and a property
    that is not bytes has no fields."""
    if not isinstance(raw, (bytes, bytearray, memoryview)):
        return {}
    raw = bytes(raw)
    out, i, n = {}, 0, len(raw)

    def varint():
        nonlocal i
        shift = value = 0
        while i < n and shift < 70:  # protobuf's longest varint is 10 bytes
            b = raw[i]
            i += 1
            value |= (b & 0x7F) << shift
            if not b & 0x80:
                return value
            shift += 7
        raise ValueError("truncated or overlong varint")

    try:
        while i < n:
            key = varint()
            number, wire = key >> 3, key & 7
            if wire == 0:
                varint()
                continue
            size = {1: 8, 5: 4}.get(wire)
            if wire == 2:
                size = varint()
            if size is None or i + size > n:
                break  # an unknown wire type, or a length past the end: what follows is not read as a field
            if wire == 2:
                out[number] = raw[i:i + size]  # the last one wins, as protobuf reads a repeated scalar
            i += size
    except ValueError:
        pass
    return out


def _string(raw, number):
    value = _fields(raw).get(number) or b""
    return value if isinstance(value, str) else value.decode("utf-8", "replace")


def _ordered(rich, dictionary):
    """Rich-text elements in display order: a parent's children come before the next top-level element."""
    ids = rich.get("elementIds")
    ids = [k for k in ids if isinstance(k, str)] if isinstance(ids, list) else []
    out, seen = [], set()

    def add(key):
        if key in seen or key not in dictionary:
            return
        seen.add(key)
        element = dictionary[key]
        out.append(element)
        children = element.get("childIds") if isinstance(element, dict) else []
        if isinstance(children, list):
            for child in children:
                if isinstance(child, str):
                    add(child)

    for key in ids:
        add(key)
    rest = [k for k in dictionary if k not in seen]
    if not ids:
        try:
            rest.sort(key=int)
        except (TypeError, ValueError):
            pass
    for key in rest:
        add(key)
    return out


# LarkAgentX's rich text: its tags (RichTextElement.Tag) and what it writes for the ones with no text.
_TEXT_TAGS = (1, 3, 7, 8, 9, 17)  # TEXT, P, B, I, U, LINK: TextProperty.content (LINK: LinkProperty.url) is field 1
_AT, _ANCHOR, _PARAGRAPH, _MARKDOWN_TAG = 5, 6, 3, 49
_EMOTION = 10
_PLACEHOLDERS = {2: "[图片]", 5: "[@]", _EMOTION: "[表情]", 18: "[视频]", 22: "[文档]"}


def _emotion(prop):
    # RichTextElement.EmotionProperty.key. Keep the key for clients with
    # their own artwork. Never interpolate markup or a control character.
    key = _string(prop, 1)
    return "[表情:%s]" % key if re.fullmatch(r"[a-zA-Z0-9_+-]{1,64}", key) else "[表情]"


def rich_text(rich):
    """A TEXT or POST message's rich text as LarkAgentX reads it (`extract_rich_text`), but with its links. LarkAgentX
    drops an A element whole, its title and its address: a pasted Feishu doc link reached Persona as the words around
    it (2026-11-12). A link is its title, a space and its address (the address alone when the title is it or empty).
    None when the message has no link, named emotion or native markdown, so LarkAgentX's own text stays (and so does an empty result)."""
    linked = _linked(rich)
    return linked[0] if linked else None


def _linked(rich, always=False):
    """rich_text's text and the AT elements' spans in that same text ({id, start, end, label}, as _mentions gives them
    for LarkAgentX's text), or None without a link, named emotion or native markdown. POST always rebuilds to retain childIds order."""
    # A decoder of another shape (a dictionary that is not one, elements or ids of another type) leaves LarkAgentX's
    # text as it is: None, never an exception that would lose the whole message.
    try:
        dictionary = rich["elements"]["dictionary"]
    except (KeyError, TypeError, IndexError):
        return None
    if not isinstance(dictionary, dict):
        return None
    if not always and not any(isinstance(v, dict) and v.get("tag") in (_ANCHOR, _MARKDOWN_TAG, _EMOTION) for v in dictionary.values()):
        return None
    ordered = _ordered(rich, dictionary)
    text, after_link, after_md, spans, linked, has_md = "", False, False, [], False, False
    has_emotion = False
    for v in ordered:
        if not isinstance(v, dict):
            continue
        tag, prop = v.get("tag", 1), v.get("property")
        if not isinstance(tag, int) or isinstance(tag, bool):
            tag = 0
        if not prop and tag != _EMOTION:
            continue
        piece, user_id = None, ""
        if tag in _TEXT_TAGS:
            piece = _string(prop, 1) + ("\n" if tag == _PARAGRAPH else "")
        elif tag == _AT:
            user_id, piece = _string(prop, 1), _string(prop, 2) or None  # AtProperty.userId, .content
        elif tag == _EMOTION:
            piece = _emotion(prop)
            has_emotion = has_emotion or piece != "[表情]"
        elif tag == _ANCHOR:
            # AnchorProperty is not in LarkAgentX's proto.proto (only Tag.A = 6 and RichText.anchorIds = 7); its fields
            # are LarkAgentX's lark_all_pb2 entities.RichTextElement.AnchorProperty at the pinned commit: href 1,
            # content 2, textContent 3.
            # tests/test_real.py checks them there; check again when the pin moves.
            href, title = _string(prop, 1), _string(prop, 2) or _string(prop, 3)
            title = title.strip()
            piece = href if not title or title == href else ("%s %s" % (title, href) if href else title)
            linked = linked or bool(href)
            if piece and text and not text[-1].isspace() and not after_md:
                piece = " " + piece
        elif tag == _MARKDOWN_TAG:
            # MarkdownProperty.content is field 1; _string ignores images(2), atUserIds(3), and isAtAll(4).
            piece = _string(prop, 1)
            has_md = has_md or bool(piece)
        if piece is None:
            piece = _PLACEHOLDERS.get(tag, "")
        prefix = ""
        if piece:
            if (tag == _MARKDOWN_TAG or after_md) and text and not text.endswith("\n") and not piece.startswith("\n"):
                prefix = "\n"
            elif after_link and not piece[0].isspace():
                prefix = " "  # an address glued to the next words is a different address
        if prefix:
            piece = prefix + piece
        if tag == _AT and user_id:
            start = len(text) + len(prefix)
            spans.append({"id": user_id, "start": start, "end": len(text) + len(piece), "label": piece[len(prefix):]})
        text += piece
        if piece:  # an element that adds nothing keeps the last link/markdown boundary intact
            after_link = tag == _ANCHOR
            after_md = tag == _MARKDOWN_TAG
    if not linked and not has_md and not has_emotion and not always:
        return None  # An unreadable property adds nothing. Keep LarkAgentX's text.
    return text, spans


_MARKDOWN_ESCAPES = frozenset(string.punctuation)
_LIST, _ORDERED_LIST, _LIST_ITEM = 26, 27, 28


def _escape_markdown(value):
    """Literal text, not a chance for message content to inject Markdown or raw HTML."""
    return "".join("\\" + char if char in _MARKDOWN_ESCAPES else char for char in value)


def _safe_markdown_link(href, title=""):
    """An HTTP(S) Markdown link, or inert text when its address is malformed or has another scheme."""
    href, title = href.strip(), title.strip()
    try:
        parsed = urllib.parse.urlsplit(href)
        safe = parsed.scheme.lower() in ("http", "https") and bool(parsed.netloc)
    except ValueError:
        safe = False
    safe = safe and not any(char.isspace() or ord(char) < 32 or ord(char) == 127 for char in href)
    if not safe:
        return _escape_markdown(title or href)
    # These characters can close or reshape an inline destination. Percent-encoding them leaves ordinary URLs intact.
    destination = href
    for char, encoded in (("\\", "%5C"), ("(", "%28"), (")", "%29"), ("<", "%3C"), (">", "%3E")):
        destination = destination.replace(char, encoded)
    if not title or title == href:
        return "<%s>" % destination
    return "[%s](%s)" % (_escape_markdown(title), destination)


def _inline_code(value):
    if not value:
        return ""
    # A blank line can end the paragraph containing a code span. CommonMark renders line endings in a span as spaces.
    value = re.sub(r"\r\n?|\n", " ", value)
    longest = max([len(run) for run in re.findall(r"`+", value)] or [0])
    fence = "`" * (longest + 1)
    padding = " " if value[:1] in ("`", " ") or value[-1:] in ("`", " ") else ""
    return fence + padding + value + padding + fence


def _code_block(value):
    longest = max([len(run) for run in re.findall(r"`+", value)] or [0])
    fence = "`" * max(3, longest + 1)
    return fence + "\n" + value + ("" if value.endswith("\n") else "\n") + fence


_MD_SANITIZE_FENCE_RE = re.compile(r"^(`{3,}|~{3,})([^`\n]*)$")
_MD_SANITIZE_LINK_RE = re.compile(r"(!?)\[([^\]\n]*)\]\(([^()\n]*(?:\([^()\n]*\)[^()\n]*)*)\)")
_MD_SANITIZE_HTML_RE = re.compile(r"<([a-zA-Z0-9+/.-]+:[^>\n]*|[/!?a-zA-Z][^>\n]*)>")


def _sanitize_markdown(value):
    """Keep common Markdown while neutralizing raw HTML and unsafe link/image destinations."""
    if not value:
        return ""
    text = value.replace("\r\n", "\n").replace("\r", "\n")

    def sanitize_plain(segment):
        def replace_link(match):
            bang, label, dest = match.groups()
            url = dest.strip()
            if _safe_http_url(url):
                return "%s[%s](%s)" % (bang, label, url)
            return _escape_markdown(label or url)

        def replace_angle(match):
            inner = match.group(1)
            if inner.lower().startswith(("http://", "https://")) and _safe_http_url(inner):
                return "<%s>" % inner
            return "\\<%s\\>" % inner

        cleaned = _MD_SANITIZE_LINK_RE.sub(replace_link, segment)
        cleaned = _MD_SANITIZE_HTML_RE.sub(replace_angle, cleaned)
        out = []
        pos = 0
        for idx, ch in enumerate(cleaned):
            if ch == "<" and (idx == 0 or cleaned[idx - 1] != "\\"):
                end = cleaned.find(">", idx + 1)
                if end > idx and _safe_http_url(cleaned[idx + 1:end]):
                    continue
                out.append(cleaned[pos:idx] + "\\<")
                pos = idx + 1
        out.append(cleaned[pos:])
        return "".join(out)

    def sanitize_inline(line):
        out = []
        pos, n = 0, len(line)
        while pos < n:
            start = line.find("`", pos)
            if start < 0:
                out.append(sanitize_plain(line[pos:]))
                break
            tick_end = start
            while tick_end < n and line[tick_end] == "`":
                tick_end += 1
            fence = line[start:tick_end]
            close = line.find(fence, tick_end)
            while close >= 0 and close + len(fence) < n and line[close + len(fence)] == "`":
                run_end = close + len(fence)
                while run_end < n and line[run_end] == "`":
                    run_end += 1
                close = line.find(fence, run_end)
            if close < 0:
                out.append(sanitize_plain(line[pos:tick_end]))
                pos = tick_end
                continue
            out.append(sanitize_plain(line[pos:start]))
            out.append(line[start:close + len(fence)])
            pos = close + len(fence)
        return "".join(out)

    lines = text.split("\n")
    out_lines = []
    i = 0
    while i < len(lines):
        stripped = lines[i].strip()
        fm = _MD_SANITIZE_FENCE_RE.match(stripped)
        if fm:
            fence = fm.group(1)
            fence_ch, fence_n = fence[0], len(fence)
            j = i + 1
            while j < len(lines):
                cand = lines[j].strip()
                if cand.startswith(fence_ch * fence_n) and not cand[fence_n:].strip(fence_ch + " \t"):
                    break
                j += 1
            if j < len(lines):
                out_lines.extend(lines[i:j + 1])
                i = j + 1
                continue
        out_lines.append(sanitize_inline(lines[i]))
        i += 1
    return "\n".join(out_lines)


def _markdown(rich):
    """A safe Markdown display form of LarkAgentX's decoded richText, or None when it cannot be rebuilt.

    The plain normalized text remains authoritative for mentions, /agent and archives. This tree walk retains child
    order and list nesting; unknown containers still render their children instead of discarding readable text.
    """
    try:
        dictionary = rich["elements"]["dictionary"]
    except (KeyError, TypeError, IndexError):
        return None
    if not isinstance(dictionary, dict):
        return None
    ids = rich.get("elementIds")
    ids = [key for key in ids if isinstance(key, str)] if isinstance(ids, list) else []
    seen = set()

    def render(key, depth=0, item=""):
        if key in seen or key not in dictionary:
            return ""
        seen.add(key)
        element = dictionary[key]
        if not isinstance(element, dict):
            return ""
        tag, prop = element.get("tag", 1), element.get("property")
        if not isinstance(tag, int) or isinstance(tag, bool):
            tag = 0
        children = element.get("childIds")
        children = [child for child in children if isinstance(child, str)] if isinstance(children, list) else []

        def render_children(at_depth=None):
            return "".join(render(child, depth if at_depth is None else at_depth) for child in children)

        if tag in (_LIST, _ORDERED_LIST):
            out = _escape_markdown(_string(prop, 1)) + "\n" if prop else ""
            number = 0
            for child in children:
                target = dictionary.get(child)
                if isinstance(target, dict) and target.get("tag") == _LIST_ITEM and child not in seen:
                    number += 1
                    marker = "- " if tag == _LIST else "%d. " % number
                    out += render(child, depth, marker)
                else:
                    out += render(child, depth)
            return out + ("\n" if out and depth == 0 else "")
        if tag == _LIST_ITEM:
            own = _escape_markdown(_string(prop, 1)) if prop else ""
            indent = "  " * depth
            out = indent + (item or "- ") + own
            for child in children:
                target = dictionary.get(child)
                nested = isinstance(target, dict) and target.get("tag") in (_LIST, _ORDERED_LIST)
                piece = render(child, depth + 1 if nested else depth)
                if not piece:
                    continue
                if nested:
                    if not out.endswith("\n"):
                        out += "\n"
                    out += piece
                elif out.endswith("\n"):
                    out += indent + "  " + piece
                else:
                    out += piece
            return out if out.endswith("\n") else out + "\n"
        if tag == 30:  # CODE
            return _inline_code(_string(prop, 1) if prop else "") + render_children()
        if tag == 31:  # CODE_BLOCK
            # A fence is only a fence at the start of a line, including when the preceding element was plain text.
            return "\n" + _code_block(_string(prop, 1) if prop else "") + "\n\n" + render_children()
        if tag == 32:  # HR
            return "---\n\n" + render_children()
        if tag == _MARKDOWN_TAG:
            own = _sanitize_markdown(_string(prop, 1)) if prop else ""
            body = own + render_children()
            return body.rstrip("\n") + "\n\n" if body else ""

        if tag == _ANCHOR:
            own = _safe_markdown_link(_string(prop, 1), _string(prop, 2) or _string(prop, 3)) if prop else ""
        elif tag == _EMOTION:
            own = _escape_markdown(_emotion(prop))
        elif tag == 17:  # LINK / LinkProperty.url
            own = _safe_markdown_link(_string(prop, 1)) if prop else ""
        elif tag == _AT:
            own = _escape_markdown(_string(prop, 2)) if prop else ""
        elif tag in _TEXT_TAGS or tag in (23, 24, 25, _LIST_ITEM, 29):
            own = _escape_markdown(_string(prop, 1)) if prop else ""
        else:
            own = _escape_markdown(_PLACEHOLDERS[tag]) if prop and tag in _PLACEHOLDERS else ""
        body = own + render_children()
        if tag == _PARAGRAPH:
            return body.rstrip("\n") + "\n\n" if body or prop else ""
        if tag in (23, 24, 25):  # H1, H2, H3
            return "%s %s\n\n" % ("#" * (tag - 22), body.strip("\n")) if body.strip("\n") else ""
        if tag == 29:  # QUOTE
            body = body.rstrip("\n")
            return "\n".join("> " + line for line in body.split("\n")) + "\n\n" if body else ""
        if tag == 7 and body.strip():  # B
            return "**%s**" % body
        if tag == 8 and body.strip():  # I
            return "*%s*" % body
        # U has no portable Markdown form. Keep its escaped text rather than emitting raw HTML.
        return body

    rest = [key for key in dictionary if key not in ids]
    if not ids:
        try:
            rest.sort(key=int)
        except (TypeError, ValueError):
            pass
    pieces = []
    previous_tag = None
    for key in ids + rest:
        piece = render(key)
        if not piece:
            continue
        tag = dictionary[key].get("tag")
        if previous_tag == _PARAGRAPH and tag == _MARKDOWN_TAG and piece.startswith("\n"):
            piece = piece[1:]
        pieces.append(piece)
        previous_tag = tag
    out = "".join(pieces).rstrip()
    return out or None


def _inline_images(rich):
    """The inline images of a POST, in display order. ImageProperty.token/originKey/middleKey/thumbKey are 2/4/5/6."""
    try:
        dictionary = rich["elements"]["dictionary"]
    except (KeyError, TypeError, IndexError):
        return []
    if not isinstance(dictionary, dict):
        return []
    out = []
    for element in _ordered(rich, dictionary):
        if not isinstance(element, dict) or element.get("tag") != 2:
            continue
        prop = element.get("property")
        key = next((value for value in (_string(prop, n) for n in (2, 4, 5, 6)) if value), "")
        if key:
            out.append({"kind": "image", "key": key})
    return out


def _clean_id(value):
    s = str(value or "").strip()
    return "" if s == "0" else s


def normalize(msg, extract_key):
    """A message of LarkAgentX's, live or from history, as the connector keeps it. Pure, for the tests."""
    msg_type = msg.get("msg_type") or 0
    name = msg.get("msg_type_name") or "UNKNOWN"
    data = msg.get("content_data") or {}
    key = extract_key(msg_type, data) if isinstance(data, dict) else ""
    text = msg.get("content") or ""
    if name == "CARD" and isinstance(data, dict):
        from .cards import summary
        text = summary(data, text)
    mentions = _mentions(data, text)
    post = name == "POST"
    rich = data.get("richText") if name in ("TEXT", "POST") and isinstance(data, dict) else None
    linked = _linked(rich, always=post) if name in ("TEXT", "POST") else None
    markdown = _markdown(rich) if name in ("TEXT", "POST") else None
    if linked and linked[0]:  # an empty rebuild keeps LarkAgentX's text, as its own `extract_rich_text(...) or text` does
        head = "[富文本] %s\n" % data.get("title", "") if name == "POST" else ""
        text = (head + linked[0]).rstrip() if head else linked[0]
        # The spans follow the text the connector keeps: shifted past a POST's title line, and none at all when one
        # does not land on its label (the message is then no self-mention, never a wrong one).
        mentions = [dict(m, start=m["start"] + len(head), end=m["end"] + len(head)) for m in linked[1]]
        if any(text[m["start"]:m["end"]] != m["label"] for m in mentions):
            mentions = []
    if markdown and post:
        head = "[富文本] %s" % data.get("title", "")
        markdown = (_escape_markdown(head) + "\n" + markdown).rstrip()
    media = _inline_images(rich) if post else []
    if name in ("IMAGE", "STICKER") and key:
        media = [{"kind": name.lower(), "key": key}]
    elif name == "FILE":
        media = [{"kind": "file", "name": data.get("name") or ""}]
    elif name == "MEDIA":
        media = [{"kind": "video", "name": data.get("name") or ""}]
    elif name == "AUDIO":
        media = [{"kind": "voice"}]
    at = float(msg.get("create_time") or 0)
    if at > 1e12:
        at /= 1000
    msg_id = _clean_id(msg.get("msg_id"))
    root = _clean_id(msg.get("root_id"))
    parent = _clean_id(msg.get("parent_id"))
    chat_type = msg.get("chat_type")
    position = int(msg.get("position") or 0)
    scope = str(msg.get("scope") or "").strip()
    anchor = _clean_id(msg.get("anchor"))
    # Pinned LarkAgentX (97ad48e) folds threadId into anchor and does not emit thread_id; keep thread_id as a
    # defensive fallback in case a future upstream pin or caller supplies it directly.
    thread_id = _clean_id(msg.get("thread_id"))
    topic_id = ""
    if chat_type != 1:
        if scope == "topic":
            topic_id = anchor or thread_id or root or (msg_id if name != "SYSTEM" else "")
        elif chat_type == 3 and name != "SYSTEM":
            topic_id = anchor or thread_id or root or msg_id
        else:
            topic_id = thread_id or root
    # LarkAgentX derives topic scope from a quote's root. Regular group topic replies have a non-positive position,
    # and a distinct anchor can also identify a thread. Keep the original routing fields for main-stream quotes.
    main_stream_quote = (
        chat_type == 2 and position > 0 and bool(root) and root != msg_id and anchor in ("", root, msg_id)
    )
    # The decoder gives a direct chat no topic scope or anchor, but a reply inside one of its topics has a negative
    # position like a group topic reply, while a main-stream quote keeps a positive one.
    dm_topic_reply = chat_type == 1 and position < 0 and bool(root) and root != msg_id
    in_topic = dm_topic_reply or (
        chat_type != 1
        and (
            (chat_type == 3 and name != "SYSTEM")
            or bool(thread_id)
            or (not main_stream_quote and (scope == "topic" or bool(anchor)))
        )
    )
    if not root and chat_type != 1 and scope == "topic":
        # LarkAgentX identifies roots in topic groups before any replies arrive.
        root = msg_id
    at_all = bool(msg.get("at_all")) or any(
        str(item.get("id") or "").strip().lower() in ("all", "ou_all")
        for item in mentions if isinstance(item, dict)
    )
    raw_from_type = msg.get("from_type")
    if raw_from_type in (1, "USER", "user"):
        sender_type = "user"
    elif raw_from_type in (2, "BOT", "bot"):
        sender_type = "bot"
    else:
        sender_type = ""
    return {
        "id": msg_id, "chat": str(msg.get("chat_id") or ""),
        "chat_kind": "dm" if chat_type == 1 else "group",
        "position": position, "sender": str(msg.get("from_id") or ""), "sender_type": sender_type,
        "type": name, "text": text, "at": at or time.time(), "root": root,
        "parent": parent, "topic_id": topic_id, "in_topic": in_topic,
        "at_me": bool(msg.get("at_me")), "at_all": at_all,
        "recalled": bool(msg.get("is_removed")),
        "media": media, "mentions": mentions, "markdown": markdown or "",
    }


def own_chat_ok(info, me):
    """Whether a chat's info (chats.PullChatsByIdsRequest) proves a direct chat with nobody but the user me in it. Pure,
    for the tests. It fails closed: only positive evidence counts, a direct chat whose memberCount is exactly 1 and
    whose ownerId is me (as the user's chat with themself reports both); a missing or unreadable count or owner is no
    evidence, and so is a userCount over 1."""
    if not isinstance(info, dict) or info.get("type") not in (1, "P2P") or not me:
        return False

    def count(name):
        value = info.get(name)
        if isinstance(value, bool):
            return None
        try:
            return int(value)
        except (TypeError, ValueError):
            return None
    if count("memberCount") != 1:
        return False
    if "userCount" in info and count("userCount") not in (0, 1):
        return False
    return str(info.get("ownerId") or "") == str(me)


def _mentions(data, text):
    """The AT elements' account ids and exact spans in the flattened text. Only this metadata identifies a real mention:
    an @-looking word, or at_me on somebody else's message, does not. Decoding the two known string fields here keeps
    LarkAgentX out of the connector's fast import path."""
    if not isinstance(data, dict):
        return []
    rich = data.get("richText") or {}
    holder = rich.get("elements") if isinstance(rich, dict) else None
    elements = (holder.get("dictionary") if isinstance(holder, dict) else None) or {}
    if not isinstance(elements, dict):
        return []
    ids = rich.get("elementIds") if isinstance(rich, dict) else None
    ids = [k for k in ids if isinstance(k, str)] if isinstance(ids, list) else []
    listed = set(ids)
    keys = [k for k in ids if k in elements]
    keys += [k for k in elements if k not in listed]
    if not ids:
        try:
            keys = sorted(elements, key=lambda k: int(k))
        except (TypeError, ValueError):
            keys = list(elements)
    mentions, rebuilt = [], ""
    for key in keys:
        element = elements[key]
        if not isinstance(element, dict):
            return []
        tag, prop = element.get("tag", 1), element.get("property")
        if not isinstance(tag, int) or isinstance(tag, bool):
            tag = 0
        if not prop:
            continue
        if tag in (1, 3, 7, 8, 9, 17):
            content = _text_property(prop)
            if content is not None:
                rebuilt += content + ("\n" if tag == 3 else "")
                continue
        if tag == 5:
            user_id, content = _at_property(prop)
            if user_id:
                start = len(rebuilt)
                rebuilt += content or "[@]"
                mentions.append({"id": user_id, "start": start, "end": len(rebuilt), "label": rebuilt[start:]})
                continue
        # The placeholders are the same as LarkAgentX's extract_rich_text. Rebuilding every element, not searching
        # for an @name in the body, distinguishes a real AT from identical ordinary text before it.
        rebuilt += {2: "[图片]", 5: "[@]", 10: "[表情]", 18: "[视频]", 22: "[文档]"}.get(tag, "")
    # If another decoder version flattened the text differently, keep the message inert rather than guess a span.
    return mentions if rebuilt == text else []


def _at_property(data):
    """AtProperty { string userId = 1; string content = 2; }, without importing generated protobuf code."""
    return _string_property(data, 1), _string_property(data, 2)


def _text_property(data):
    """TextProperty.content, or None when the property is not the expected wire-format string."""
    return _string_property(data, 1)


def _string_property(data, wanted):
    if not isinstance(data, (bytes, bytearray, memoryview)):
        return None
    data, i = bytes(data), 0
    while i < len(data):
        key, i = _wire_varint(data, i)
        if key is None:
            return None
        size, i = _wire_varint(data, i)
        if size is None or size < 0 or i + size > len(data):
            return None
        if key >> 3 != wanted:
            i += size
            continue
        try:
            return data[i:i + size].decode("utf-8")
        except UnicodeDecodeError:
            return None
    return None


def _wire_varint(data, i):
    value = 0
    for shift in range(0, 70, 7):
        if i >= len(data):
            return None, i
        b = data[i]
        i += 1
        value |= (b & 127) << shift
        if b < 128:
            return value, i
    return None, i


def fetch_upstream(lock, data_dir, urlopen=urllib.request.urlopen):
    """LarkAgentX at lock's commit, in data_dir: the directory to put on sys.path. Downloaded once from lock's archive;
    only the files lock names are kept, each with its SHA-256, and any one missing or different fails the whole."""
    target = os.path.join(data_dir, "larkagentx-" + lock["commit"][:12])
    if os.path.isdir(target):
        return target
    try:
        with urlopen(lock["archive"], timeout=FETCH_SECONDS) as r:
            data = r.read(ARCHIVE_MOST + 1)
    except OSError as e:
        raise RuntimeError("下载不了 LarkAgentX：%s" % type(e).__name__) from e
    if len(data) > ARCHIVE_MOST:
        raise RuntimeError("下载的 LarkAgentX 太大了")
    want, got = lock["files"], {}
    try:
        with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as archive:
            for member in archive:
                # The archive's top directory is <repository>-<commit>: paths are taken below it.
                rel = member.name.split("/", 1)[-1] if "/" in member.name else ""
                if not member.isfile() or rel not in want:
                    continue
                body = archive.extractfile(member).read()
                if hashlib.sha256(body).hexdigest() != want[rel]:
                    raise RuntimeError("下载的 LarkAgentX 和锁定的不一样：" + rel)
                got[rel] = body
    except (tarfile.TarError, EOFError, OSError, zlib.error) as e:
        raise RuntimeError("下载的 LarkAgentX 不是完整的压缩包") from e
    missing = sorted(set(want) - set(got))
    if missing:
        raise RuntimeError("下载的 LarkAgentX 少了文件：" + missing[0])
    building = target + ".new"
    shutil.rmtree(building, ignore_errors=True)
    # Written under the names lock gives, never a name from the archive.
    for rel in sorted(want):
        path = os.path.join(building, *rel.split("/"))
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "wb") as f:
            f.write(got[rel])
    os.rename(building, target)
    drop_others(data_dir, "larkagentx-", target)
    return target


def drop_others(data_dir, prefix, keep):
    """Removes what earlier versions left under prefix in data_dir, now that keep is in place."""
    for name in os.listdir(data_dir):
        path = os.path.join(data_dir, name)
        if name.startswith(prefix) and path != keep and os.path.isdir(path):
            shutil.rmtree(path, ignore_errors=True)


class RealBackend:
    Expired = Expired

    def __init__(self, root, data_dir, region):
        self._root = root
        self._data_dir = data_dir
        self._region = region
        self._client = None
        self._auth = None
        self._qr = None
        self._save = None
        self._extract_key = None
        self._lark = None

    def hook_locale(self):
        """Return (region, locale) for command hook payloads without network calls."""
        region = (getattr(getattr(self._auth, "region", None), "name", "") or self._region or "").strip().lower()
        if region == "lark":
            return "lark", "en"
        if region == "feishu":
            return "feishu", "zh-Hans"
        return "", ""

    def prepare(self):
        """Makes LarkAgentX importable: its code and its dependencies, both in the data directory."""
        if sys.version_info < (3, 9):
            raise RuntimeError("LarkAgentX 要 Python 3.9 以上")
        with open(UPSTREAM, encoding="utf-8") as f:
            upstream = fetch_upstream(json.load(f), self._data_dir)
        deps = self._deps()
        sys.path[:0] = [upstream, deps]
        # Read when LarkAgentX is imported: its own files stay in the plugin's data directory, on the chosen site.
        os.environ["LARKX_HOME"] = os.path.join(self._data_dir, "larkx")
        os.environ["LARKX_REGION"] = self._region
        from loguru import logger
        # Its log carries bodies and addresses: keep where a problem happened and leave the message out.
        logger.remove()
        logger.add(sys.stderr, level="ERROR", format="larkx: {level} {name}:{function}:{line}")
        import larkx
        from larkx import media
        from . import calendar_card
        calendar_card.install()
        self._lark = larkx
        self._extract_key = media.extract_resource_key

    def _deps(self):
        requirements = os.path.join(self._root, "requirements.txt")
        with open(requirements, "rb") as f:
            digest = hashlib.sha256(f.read()).hexdigest()[:12]
        deps = os.path.join(self._data_dir, "deps-py%d%d-%s" % (sys.version_info[0], sys.version_info[1], digest))
        if os.path.isdir(deps):
            return deps
        building = deps + ".new"
        shutil.rmtree(building, ignore_errors=True)
        # PyPI itself, whatever index the machine's pip config names: the manifest's network list has only PyPI's hosts,
        # and in the hub's sandbox (or behind its egress proxy) a mirror is refused. Every file is checked against the
        # hashes in requirements.txt, the dependencies' dependencies too.
        done = subprocess.run([sys.executable, "-m", "pip", "install", "--quiet", "--disable-pip-version-check", "--no-input",
                               "--index-url", PYPI_INDEX, "--require-hashes", "--target", building, "-r", requirements],
                              stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, timeout=PIP_SECONDS)
        if done.returncode != 0:
            tail = done.stderr.decode(errors="replace").strip().splitlines()[-1:]
            raise RuntimeError("pip 没装上依赖：" + (tail[0][:160] if tail else "没有输出"))
        os.rename(building, deps)
        drop_others(self._data_dir, "deps-", deps)
        return deps

    def _hub_auth(self, saved):
        backend = self

        class HubAuth(self._lark.LarkAuth):
            """LarkAuth with its credentials in the hub's encrypted store instead of a file."""

            def load(self):
                from larkx.region import get_region
                data = saved or {}
                if data.get("region"):
                    self.region = get_region(data["region"])
                self.cookies = data.get("cookies") or {}
                self.saved_at = data.get("saved_at", 0)
                self.device_id = data.get("device_id", "")
                self.app_key = data.get("app_key", "")
                self.user_id = data.get("user_id", "")
                self.csrf_token = data.get("csrf_token", "")
                self.web_app_id = data.get("web_app_id", "")
                return bool(self.cookies)

            def save(self):
                self.saved_at = time.time()
                backend._persist()

        return HubAuth(Path(os.devnull))

    def _persist(self):
        if self._save is not None:
            self._save(self._credentials())

    def _credentials(self):
        a = self._auth
        return {"region": a.region.name, "cookies": a.cookies, "saved_at": a.saved_at, "device_id": a.device_id, "app_key": a.app_key,
                "user_id": a.user_id, "csrf_token": a.csrf_token, "web_app_id": a.web_app_id}

    def on_credentials(self, save):
        """save is called with the credentials whenever LarkAgentX refreshes them."""
        self._save = save

    def _open(self):
        """The client for self._auth, and who it is."""
        self._client = self._lark.LarkClient(self._auth)
        user = str(self._auth.user_id)
        return {"id": user, "name": "%s（用户 …%s）" % (self._auth.region.label, user[-4:])}

    def restore(self, saved):
        self._auth = self._hub_auth(saved)
        try:
            return self._open()
        except self._lark.AuthExpired as e:
            # LarkAgentX says expired for a probe that never reached the server too.
            if "网络异常" in str(e):
                raise ConnectionError("飞书连不上") from e
            raise Expired() from e

    def login_start(self):
        from larkx.region import get_region
        self._qr = self._lark.QrLogin(get_region(self._region))
        return self._qr.qr_content

    def login_qr(self):
        return self._qr.qr_content

    def login_poll(self):
        """One look at the scan: waiting, done or expired (scanned away, cancelled, timed out)."""
        if self._qr is None:
            return "expired"
        finished, data = self._qr.wait(timeout=0.01, interval=0)
        if finished:
            return "done"
        return "expired" if data is not None else "waiting"

    def login_finish(self):
        self._auth = self._hub_auth(None)
        try:
            self._qr.finish(self._auth)
        except self._lark.AuthExpired as e:
            raise Expired() from e
        self._qr = None
        account = self._open()
        return account, self._credentials()

    def logout(self):
        self._client = None
        self._auth = None
        self._qr = None
        self._save = None

    def listen(self, on_message, on_link, stop):
        """Holds the long connection until stop, reconnecting with a growing wait."""
        wait = 1

        async def received(msg):
            await asyncio.to_thread(on_message, normalize(msg, self._extract_key))

        while not stop.is_set():
            client, began = self._client, time.time()
            if client is None:
                return
            try:
                on_link("up")
                self._run(client, received, stop)
            except self._lark.AuthExpired:
                on_link("expired")
                return
            except Exception:
                pass
            on_link("down")
            if time.time() - began > STEADY_SECONDS:
                wait = 1
            stop.wait(wait)
            wait = min(wait * 2, BACKOFF_MOST)

    @staticmethod
    def _run(client, received, stop):
        async def until_stopped():
            task = asyncio.ensure_future(client.connect_websocket(received))
            while not task.done():
                if stop.is_set():
                    task.cancel()
                    return
                await asyncio.sleep(1)
            task.result()

        asyncio.run(until_stopped())

    def send(self, chat, text, root, mentions=(), reply_in_thread=True, *, plain_reply_to=None, plain=False):
        # Keep LarkAgentX's single-TEXT fast path when there are neither explicit mentions nor Markdown formatting,
        # the caller does not request an in-chat quoted reply (root set with reply_in_thread=False), and the message
        # is not opening a new topic in a topic-mode group (which requires PutMessageRequest.isThreadGroupTopic=True).
        try:
            if plain_reply_to is None and not plain:
                blocks, inner_text, has_rich, has_markdown = parse_markdown_rich_text(text, mentions)
            else:
                blocks, inner_text, has_rich, has_markdown = [("line", [("text", text)])], text, False, False
        except Exception as error:
            raise SendPreparationError("message formatting failed") from error
        topic_chat = None

        def is_topic_chat():
            nonlocal topic_chat
            if topic_chat is None:
                try:
                    topic_chat = bool(self._client.is_thread_chat(chat))
                except Exception as error:
                    raise SendPreparationError("chat lookup failed") from error
            return topic_chat

        if plain_reply_to is None and not has_rich and ((not root and not is_topic_chat()) or (root and reply_in_thread)):
            msg_id = self._client.send_msg(text, chat, root_id=root)
            if msg_id and str(msg_id).startswith("-"):
                raise SendRejectedError(code=None, message="", status=None)
            return msg_id
        from larkx.proto import builders, ids
        from larkx.proto import lark_all_pb2 as L
        from larkx.proto import proto_pb2 as P
        from larkx.proto.ids import generate_long_request_id

        def decode_error_hint(raw, *, packet_payload=False):
            if not raw:
                return "empty"
            out = []
            pkt_status = None
            payload = raw
            if not packet_payload and not raw.lstrip().startswith(b"{"):
                try:
                    pkt = P.Packet()
                    pkt.ParseFromString(raw)
                    pkt_status = pkt.status
                    out.append("pkt_status=%d" % pkt.status)
                    if pkt.payload:
                        payload = pkt.payload
                except Exception:
                    pass
            if pkt_status in (None, 0) and not packet_payload and not raw.lstrip().startswith(b"{"):
                if pkt_status is None:
                    err_code, err_msg = _extract_rejected_error(raw, L, P)
                else:
                    err_code, err_msg = None, ""
            else:
                err_code, err_msg = _extract_rejected_error(
                    payload, L, P, packet_payload=(packet_payload or pkt_status not in (None, 0)),
                )
            if err_code is not None:
                out.append("err_code=%d" % err_code)
            if err_msg:
                out.append("err_msg=%s" % err_msg)
            if not out or (len(out) == 1 and out[0].startswith("pkt_status=")):
                out.append("len=%d" % len(raw))
            return " ".join(out)

        def build_packet(msg_type, use_blocks, use_inner):
            req = L.messages.PutMessageRequest()
            req.type = msg_type
            req.chatId = str(chat)
            req.cid = ids.generate_request_cid()
            req.isNotified = True
            req.version = 1
            if msg_type == 2:
                req.content.title = ""
            if root:
                req.rootId = str(root)
                req.parentId = str(plain_reply_to if plain_reply_to is not None else root)
                # In Feishu's PutMessageRequest protocol, both thread replies and in-chat quoted replies carry rootId
                # and parentId; omitting isReplyInThread keeps the reply in the main chat stream quoting the target
                # message, while topic groups reject isReplyInThread altogether ("replyInThread not support chat").
                if reply_in_thread and not is_topic_chat():
                    req.isReplyInThread = True
            elif is_topic_chat():
                # Starting a new topic in a topic-mode group requires isThreadGroupTopic=True on PutMessageRequest.
                req.isThreadGroupTopic = True
            if msg_type == 2:
                tags = _populate_markdown_rich_text(req, text, mentions, inner_text, L, ids)
            else:
                tags = _populate_rich_text(req, use_blocks, use_inner, L, P, ids, as_post=False)
            return builders.wrap_packet(5, req, generate_long_request_id()), tags

        def build_and_post(msg_type, use_blocks, use_inner):
            try:
                packet, tags = build_packet(msg_type, use_blocks, use_inner)
            except Exception as error:
                raise SendPreparationError("message assembly failed") from error
            try:
                content = self._client._gateway_post(packet)
            except Exception as e:
                resp = getattr(e, "response", None)
                if resp is not None:
                    code = getattr(resp, "status_code", -1)
                    raw = getattr(resp, "content", b"")
                    hint = decode_error_hint(raw)
                    # Only explicit 4xx gateway rejections prove nothing was delivered; 5xx errors may have
                    # already delivered the message and must never trigger fallback retries with new cids.
                    rejected = 400 <= code < 500 and code != 408
                    err_code, err_msg = _extract_rejected_error(raw, L, P) if rejected else (None, "")
                    return None, code, rejected, tags, hint, err_code, err_msg
                raise
            pkt = P.Packet()
            pkt.ParseFromString(content)
            if pkt.status != 0:
                hint = decode_error_hint(content)
                err_code, err_msg = _extract_rejected_error(pkt.payload, L, P, packet_payload=True)
                return None, pkt.status, True, tags, hint, err_code, err_msg
            msg_id = builders.decode_put_message_response(content)
            neg_id = bool(msg_id) and str(msg_id).startswith("-")
            if neg_id:
                msg_id = None
            if msg_id:
                return msg_id, pkt.status, False, tags, "", None, ""
            hint = decode_error_hint(content)
            return None, pkt.status, neg_id, tags, hint, None, ""

        msg_type = 2 if has_markdown else 4
        msg_id, status, rejected, tags, hint, err_code, err_msg = build_and_post(msg_type, blocks, inner_text)
        if msg_id:
            return msg_id
        print("larkx: send rejected: type=%d status=%s tags=%s %s" % (msg_type, status, tags, hint), file=sys.stderr, flush=True)
        if not rejected:
            return None
        # If Feishu explicitly rejected the POST MARKDOWN(49) payload, nothing was delivered:
        # 1) try inline-styled TEXT (type=4 with bold/italic/bold_italic/strike/inline-code/links/@mentions),
        # 2) finally plain TEXT (preserving @mentions, reply_in_thread, and topic-group placement).
        if has_markdown:
            inline_blocks = _flatten_to_inline_blocks(blocks)
            fb_id, fb_status, fb_rejected, fb_tags, fb_hint, fb_code, fb_msg = build_and_post(4, inline_blocks, inner_text)
            if fb_id:
                return fb_id
            print("larkx: inline fallback rejected: type=4 status=%s tags=%s %s" % (fb_status, fb_tags, fb_hint), file=sys.stderr, flush=True)
            if not fb_rejected:
                return None
            plain_blocks = [("line", mention_parts(text, mentions) if mentions else [("text", text)])]
            p_id, p_status, p_rejected, p_tags, p_hint, p_code, p_msg = build_and_post(4, plain_blocks, text)
            if p_id:
                return p_id
            print("larkx: plain fallback rejected: type=4 status=%s tags=%s %s" % (p_status, p_tags, p_hint), file=sys.stderr, flush=True)
            if not p_rejected:
                return None
            final_code = p_code if p_code is not None else (fb_code if fb_code is not None else err_code)
            final_msg = p_msg or fb_msg or err_msg
            raise SendRejectedError(code=final_code, message=final_msg, status=p_status)
        raise SendRejectedError(code=err_code, message=err_msg, status=status)

    def forward_message(self, message_id, target_chat_id, *, thread_id=None, cid=None):
        """Forward one existing message through messages.PutTransmitMessageRequest (cmd=51)."""
        message_id = _validate_forward_id(message_id, "message_id")
        target_chat_id = _validate_forward_id(target_chat_id, "target_chat_id")
        if thread_id is not None:
            thread_id = _validate_forward_id(thread_id, "thread_id")
        if cid is not None:
            cid = _validate_forward_cid(cid)

        from larkx.proto import builders, ids
        from larkx.proto import lark_all_pb2 as L
        from larkx.proto import proto_pb2 as P

        request_cid = cid or ids.generate_request_cid()
        req = L.messages.PutTransmitMessageRequest()
        req.messageId = message_id
        req.version = 1
        if thread_id is None:
            req.chatIds.append(target_chat_id)
            req.cids[target_chat_id] = request_cid
        else:
            target = req.targets[target_chat_id]
            target.targetType = L.messages.TOPIC_ONLY
            target.threadIdsCidsMap[thread_id] = request_cid

        content = self._client._gateway_post(builders.wrap_packet(51, req, ids.generate_long_request_id()))
        packet = P.Packet()
        packet.ParseFromString(content)
        if packet.status != 0:
            raise SendRejectedError(status=packet.status)
        if not packet.payload:
            raise ValueError("forward response has no payload")

        response = L.messages.PutTransmitMessageResponse()
        response.ParseFromString(packet.payload)
        forwarded_id = _forwarded_message_id(response)
        return {"message_id": forwarded_id, "status": packet.status, "response": response}


    def mark_read(self, chat, position, ids):
        return self._client.mark_read(chat, position, ids)

    def react(self, msg_id, key):
        """Puts the user's reaction key on a message (the web client's PUT_REACTION)."""
        self._reaction(25, "PutReactionRequest", msg_id, key)

    def unreact(self, msg_id, key):
        """Takes the user's reaction key off a message (DELETE_REACTION)."""
        self._reaction(26, "DeleteReactionRequest", msg_id, key)

    def reaction_counts(self, msg_ids, mine=None):
        """Only request membership when the caller wants the signed-in user's own keys."""
        me = str(self._auth.user_id) if mine is not None else None
        ids = set(msg_ids)
        resp = self._client.api("reactions.PullReactionsRequest", {"messageIds": list(msg_ids), "fetchUsers": mine is not None})
        out = {}
        for item in (resp or {}).get("messageReactions") or []:
            mid = str(item.get("messageId") or "")
            if mid not in ids:
                continue
            for reaction in item.get("reactions") or []:
                key = str(reaction.get("type") or "")
                count = reaction.get("count")
                if re.fullmatch(r"[a-zA-Z0-9_+-]{1,64}", key) and type(count) is int and count > 0:
                    out.setdefault(mid, {})[key] = count
                    if me and me in (str(uid) for uid in reaction.get("userIds") or []):
                        mine.setdefault(mid, []).append(key)
        return out

    def owner_reactions(self, msg_ids):
        """The user's own reactions on messages (PULL_REACTIONS): {message id: [reaction types]}, every asked id present.
        Only reactions the user has on now count: Feishu lists a reaction's current users, a cancelled one is gone."""
        me = str(self._auth.user_id)
        out = {str(i): [] for i in msg_ids}
        resp = self._client.api("reactions.PullReactionsRequest", {"messageIds": list(out), "fetchUsers": True})
        for item in (resp or {}).get("messageReactions") or []:
            msg_id = str(item.get("messageId") or "")
            if msg_id not in out:
                continue
            for r in item.get("reactions") or []:
                kind = str(r.get("type") or "")
                if kind and me in [str(u) for u in r.get("userIds") or []] and kind not in out[msg_id]:
                    out[msg_id].append(kind)
        return out

    def _reaction(self, cmd, request, msg_id, key):
        from larkx.proto import builders
        from larkx.proto import lark_all_pb2 as L
        from larkx.proto.ids import generate_long_request_id
        req = getattr(L.reactions, request)()
        req.messageId = str(msg_id)
        req.reactionType = key
        self._client._gateway_post(builders.wrap_packet(cmd, req, generate_long_request_id()))

    def create_chat(self, user):
        chat = self._client.create_chat(user)
        if not chat:
            raise RuntimeError("建不了和这个人的私聊")
        return str(chat)

    def own_chat(self):
        """The user's chat with themself, where pushes go: the direct chat opened with their own id. Anything else is
        refused, a group or a chat with somebody in it: a push may carry what only the user should read."""
        me = str(self._auth.user_id)
        chat = self.create_chat(me)
        return chat if own_chat_ok(self._client.get_chat_info(chat), me) else None

    def search(self, query):
        return self._client.search(query)

    def _api_call(self, req_name, payload):
        try:
            return self._client.api(req_name, payload)
        except Exception as e:
            if self._lark and isinstance(e, self._lark.AuthExpired):
                raise Expired("session expired") from e
            resp = getattr(e, "response", None)
            status = getattr(resp, "status_code", None)
            if status == 429 or "429" in str(e) or "rate limit" in str(e).lower():
                retry_ms = 5000
                headers = getattr(resp, "headers", None) or {}
                ra = headers.get("Retry-After") or headers.get("retry-after")
                if ra and str(ra).strip().isdecimal():
                    retry_ms = max(1000, int(str(ra).strip()) * 1000)
                raise RateLimitedError("upstream rate limited", retry_ms) from e
            raise

    def _decode_raw_message(self, v, chat, thread_chat, *, pos_fallback=0):
        from larkx.proto import decoders
        message_type = decoders.enum_to_int(v.get("type", 0))
        chat_type = decoders.enum_to_int(v.get("chatType", 0))
        summary, data = decoders.decode_message_content(message_type, v.get("content", b""))
        root_id = v.get("rootId") or ""
        scope, anchor = decoders.resolve_scope(v.get("id"), message_type, chat_type, root_id, v.get("threadId") or "",
                                               thread_chat)
        me = str((self._auth and self._auth.user_id) or "")
        at_ids = set()
        for field in ("atUserIdList", "atOutChatterIds"):
            for item in v.get(field) or []:
                s = str(item or "").strip()
                if s and s != "0":
                    at_ids.add(s)
        at_me = bool(me and me in at_ids)
        at_all = any(x.lower() in ("all", "ou_all") for x in at_ids)
        created = v.get("createTimeMs") or v.get("createTime")
        norm = normalize({
            "msg_id": v.get("id"), "msg_type": message_type,
            "msg_type_name": decoders.MSG_TYPE_NAMES.get(message_type, str(message_type)),
            "from_id": v.get("fromId"), "from_type": v.get("fromType"),
            "chat_id": str(v.get("chatId") or v.get("channelId") or chat),
            "chat_type": chat_type, "scope": scope, "anchor": anchor,
            "at_me": at_me, "at_all": at_all, "is_removed": bool(v.get("isRemoved")),
            "root_id": root_id, "parent_id": v.get("parentId") or "",
            "position": v.get("position") or pos_fallback,
            "create_time": created, "content": summary, "content_data": data,
        }, self._extract_key)
        if not norm["at_me"] and me:
            norm["at_me"] = any(
                str(m.get("id") or "") == me for m in norm.get("mentions") or [] if isinstance(m, dict)
            )
        return norm

    def history(self, chat, positions):
        pos_list = [int(p) for p in positions if int(p) > 0]
        if not pos_list:
            return []
        if not hasattr(self._client, "api"):
            return [normalize(m, self._extract_key) for m in self._client.pull_history(chat, pos_list)]
        try:
            resp = self._api_call("messages.PullMessagesByPositionsRequest",
                                  {"chatId": str(chat), "positions": pos_list})
        except (Expired, RateLimitedError):
            raise
        except Exception as e:
            low = str(e).lower()
            if any(k in low for k in ("unauthorized", "forbidden", "not in chat", "dissolved", "no permission")):
                raise HistoryUnreadableError("conversation is unreadable") from e
            raise
        messages = (resp or {}).get("messages") or {}
        if not isinstance(messages, dict):
            return []
        thread_chat = self._client.is_thread_chat(chat)
        out = []
        for pos_key, v in sorted(messages.items(), key=lambda kv: int(kv[0])):
            if not isinstance(v, dict):
                continue
            out.append(self._decode_raw_message(v, chat, thread_chat, pos_fallback=int(pos_key)))
        return out

    def feed_cards(self, *, limit=500, include_done=True, include_box=True):
        """List conversations from Feishu's feed (INBOX, optional DONE and BOX) with read/unread/mute/collapsed flags."""
        from .feed import parse_feed_cards_response
        page_size = 100
        feed_types = (1, 2) if include_done else (1,)
        chats_by_id = {}
        order = []
        decoded_messages = []
        box_card_id = ""

        def absorb(items, raw_messages):
            for item in items:
                cid = item["id"]
                if cid not in chats_by_id:
                    order.append(cid)
                    chats_by_id[cid] = item
                else:
                    prev = chats_by_id[cid]
                    if item.get("last_at", 0) >= prev.get("last_at", 0):
                        chats_by_id[cid] = item
            for cid, raw_msg in (raw_messages or {}).items():
                if not isinstance(raw_msg, dict) or not raw_msg.get("id"):
                    continue
                try:
                    info = chats_by_id.get(cid) or {}
                    decoded_messages.append(self._decode_raw_message(raw_msg, cid, bool(info.get("topic"))))
                except Exception:
                    pass

        for ftype in feed_types:
            remaining = max(1, int(limit or 500))
            cursor = 0
            page = 0
            while remaining > 0 and page < 20:
                count = min(remaining, page_size)
                params = {
                    "type": ftype,
                    "pullType": 1 if page == 0 else 2,
                    "count": count,
                    "withMessageEntity": True,
                }
                if cursor:
                    params["cursor"] = cursor
                resp = self._api_call("feed.PullFeedCardsRequest", params) or {}
                items, found_box, next_cursor, raw_msgs = parse_feed_cards_response(
                    resp, default_feed_type=ftype, collapsed=False)
                if found_box and not box_card_id:
                    box_card_id = found_box
                absorb(items, raw_msgs)
                remaining -= count
                page += 1
                if not next_cursor or next_cursor == cursor or not items:
                    break
                cursor = next_cursor

        if include_box and box_card_id:
            remaining = min(max(1, int(limit or 500)), 500)
            cursor = 0
            page = 0
            while remaining > 0 and page < 10:
                count = min(remaining, page_size)
                params = {
                    "type": 1,
                    "pullType": 1 if page == 0 else 2,
                    "count": count,
                    "parentCardId": int(box_card_id) if str(box_card_id).isdecimal() else 0,
                    "withMessageEntity": True,
                }
                if cursor:
                    params["cursor"] = cursor
                resp = self._api_call("feed.PullFeedCardsRequest", params) or {}
                items, _, next_cursor, raw_msgs = parse_feed_cards_response(
                    resp, default_feed_type=1, collapsed=True)
                absorb(items, raw_msgs)
                remaining -= count
                page += 1
                if not next_cursor or next_cursor == cursor or not items:
                    break
                cursor = next_cursor

        return {"chats": [chats_by_id[cid] for cid in order], "messages": decoded_messages}

    def chat_read_states(self, chat_ids):
        """Batch read-position, unread, mute, collapsed, done, and unreadable state for chat_ids."""
        from .feed import parse_chat_read_state
        ids = [str(cid).strip() for cid in dict.fromkeys(chat_ids) if cid and str(cid).strip()]
        if not ids:
            return {}
        out = {}
        for offset in range(0, len(ids), 50):
            chunk = ids[offset:offset + 50]
            resp = self._api_call("chats.PullChatsByIdsRequest", {"chatIds": chunk}) or {}
            raw_chats = resp.get("chats") if isinstance(resp.get("chats"), dict) else {}
            by_id = {}
            for key, info in raw_chats.items():
                if isinstance(info, dict):
                    by_id[str(key)] = info
                    cid = str(info.get("id") or "")
                    if cid:
                        by_id.setdefault(cid, info)
            unauth = {str(x) for x in (resp.get("unauthorizedChatIds") or [])}
            cards_by_id = {}
            try:
                fresp = self._api_call("feed.PullFeedCardsByIdsRequest", {"cardIds": chunk}) or {}
                raw_cards = fresp.get("cards") if isinstance(fresp.get("cards"), dict) else {}
                for key, card in raw_cards.items():
                    if isinstance(card, dict):
                        cards_by_id[str(key)] = card
                        cid = str(card.get("id") or "")
                        if cid:
                            cards_by_id.setdefault(cid, card)
            except (Expired, RateLimitedError):
                raise
            except Exception:
                pass
            for cid in chunk:
                out[cid] = parse_chat_read_state(
                    cid, by_id.get(cid), cards_by_id.get(cid), unauthorized=(cid in unauth))
        return out

    def search_messages(self, query="", *, chat="", sender="", at_user="", since=0, until=0,
                        cursor="", limit=20, all_history=False):
        """Search Feishu messages via usearch.UniversalSearchRequest (cmd 11021)."""
        from .feed import build_message_search_request, parse_message_search_response
        req = build_message_search_request(
            query, limit=limit, chat=chat, sender=sender, at_user=at_user,
            since=since, until=until, cursor=cursor, all_history=all_history)
        resp = self._api_call("usearch.UniversalSearchRequest", req)
        return parse_message_search_response(resp, req.get("header"), chat=chat)

    def recall_message(self, message_id):
        """Recall (delete for everyone) one message sent by the signed-in user via messages.DeleteMessageRequest."""
        mid = str(message_id or "").strip()
        if not mid:
            raise ValueError("missing message_id")
        self._api_call("messages.DeleteMessageRequest", {"id": mid})
        return True

    def search_docs(self, query="", *, owner="", chat="", only_title=False, only_comment=False, cursor="", limit=20):
        """Search Feishu docs and wiki pages via usearch.UniversalSearchRequest (tagName=SEARCH_DOC)."""
        from .feed import build_doc_search_request, parse_doc_search_response
        req = build_doc_search_request(
            query, limit=limit, owner=owner, chat=chat,
            only_title=only_title, only_comment=only_comment, cursor=cursor)
        resp = self._api_call("usearch.UniversalSearchRequest", req)
        return parse_doc_search_response(resp, req.get("header"))

    def message_read_state(self, chat, message_id):
        """Query who read / has not read one message via messages.PullMessageReadStateRequest (cmd 12)."""
        from .feed import parse_read_state_response
        resp = self._api_call("messages.PullMessageReadStateRequest", {
            "pairs": [{"chatId": str(chat), "messageId": str(message_id)}],
            "needUsers": True,
        })
        return parse_read_state_response(resp, message_id)

    def thread_messages(self, chat, thread_id, *, before=0, limit=30):
        """Pull full replies of one Feishu thread/topic via PullThreadsByIDs + PullThreadMessagesByPositions."""
        from .feed import parse_thread_summary_response
        tid = str(thread_id or "").strip()
        if not tid:
            raise ValueError("missing thread_id")
        page_size = max(1, min(int(limit or 30), 50))
        summary_resp = self._api_call("thread.PullThreadsByIDsRequest", {
            "threadIds": [tid],
            "lastMessageCount": min(10, page_size),
        })
        summary = parse_thread_summary_response(summary_resp, tid)
        channel_id = summary.get("channel_id") or str(chat)
        last_pos = int(summary.get("last_position") or 0)
        end = int(before) if before and int(before) > 0 else (last_pos + 1 if last_pos > 0 else 0)
        first = max(1, end - page_size) if end > 1 else 1
        raw_msgs = list(summary.get("raw_messages") or [])
        if end > first:
            positions = list(range(first, end))
            page_resp = self._api_call("thread.PullThreadMessagesByPositionsRequest", {
                "threadId": tid,
                "channelId": str(channel_id),
                "channelType": 1,
                "positions": positions,
                "onlyVisibleMessages": True,
            }) or {}
            found = page_resp.get("messages") or {}
            if isinstance(found, dict):
                raw_msgs.extend(v for v in found.values() if isinstance(v, dict))
        thread_chat = self._client.is_thread_chat(channel_id)
        decoded, seen = [], set()
        for v in raw_msgs:
            mid = str(v.get("id") or "")
            if not mid or mid in seen:
                continue
            seen.add(mid)
            decoded.append(self._decode_raw_message(v, channel_id, thread_chat))
        decoded.sort(key=lambda m: (m.get("position") or 0, m.get("at") or 0, m["id"]))
        return {
            "thread_id": summary["thread_id"] or tid,
            "root_id": summary["root_id"],
            "reply_count": summary["reply_count"],
            "messages": decoded,
            "before": first if first > 1 else 0,
        }

    def edit_message(self, chat, message_id, text, mentions=()):
        """Edit one message sent by the signed-in user via messages.EditMessageRequest (cmd 900010)."""
        from larkx.proto import builders, ids, lark_all_pb2 as L, proto_pb2 as P
        from larkx.proto.ids import generate_long_request_id
        mid = str(message_id or "").strip()
        if not mid.isdecimal() or int(mid) <= 0:
            raise SendPreparationError("invalid message_id")
        try:
            blocks, inner_text, _, has_markdown = parse_markdown_rich_text(text, mentions)
        except Exception as error:
            raise SendPreparationError("message formatting failed") from error
        req = L.messages.EditMessageRequest()
        req.msgId = int(mid)
        req.cid = generate_long_request_id()
        req.type = 2 if has_markdown else 4
        if has_markdown:
            _populate_markdown_rich_text(req, text, mentions, inner_text, L, ids)
        else:
            _populate_rich_text(req, blocks, inner_text, L, P, ids, as_post=False)
        packet = builders.wrap_packet(900010, req, generate_long_request_id())
        raw = self._client._gateway_post(packet)
        if not raw:
            return False
        resp_pkt = P.Packet()
        resp_pkt.ParseFromString(raw)
        if resp_pkt.status and resp_pkt.status != 0:
            raise SendRejectedError(code=int(resp_pkt.status), message="gateway rejected edit")
        return True

    def topic_cards(self, chat, root, topic, trigger, before, limit):
        from larkx.proto import decoders
        from .topic_cards import read_topic_cards

        def decode(v):
            kind = decoders.enum_to_int(v.get("type", 0))
            if decoders.MSG_TYPE_NAMES.get(kind) != "CARD":
                return None, {}
            created = float(v.get("createTime") or 0)
            at = float(v["createTimeMs"]) / 1000 if v.get("createTimeMs") else created
            if at > 1e12:
                at /= 1000
            _, data = decoders.decode_message_content(kind, v.get("content", b""))
            return {
                "id": str(v["id"]), "chat": chat, "root": root, "type": "CARD",
                "sender": _clean_id(v.get("fromId")), "at": at,
            }, data or {}

        return read_topic_cards(self._client.api, decode, chat, root, topic, trigger, before, limit)

    def messages_by_ids(self, chat, ids):
        """Messages of chat by their ids (messages.PullMessagesByIdsRequest), decoded the way history decodes them;
        one the server does not return, or one of another chat, is left out."""
        ids = [str(x).strip() for x in dict.fromkeys(ids) if x and str(x).strip() not in ("", "0")]
        if not ids:
            return []
        response = self._api_call("messages.PullMessagesByIdsRequest", {"messageIds": ids})
        found = (response or {}).get("messages") or []
        if isinstance(found, dict):
            found = list(found.values())
        thread_chat = self._client.is_thread_chat(chat)
        out = []
        for v in found:
            if not isinstance(v, dict) or str(v.get("chatId") or v.get("channelId") or "") != str(chat):
                continue
            out.append(self._decode_raw_message(v, chat, thread_chat))
        return out

    def chat_info(self, chat):
        return _chat_info(self._client.get_chat_info(chat))

    def outbound_chat(self, chat):
        """Read-only destination proof from the signed-in account, never inferred from cached messages."""
        info = self._client.get_chat_info(chat)
        if not isinstance(info, dict) or str(info.get("id") or "") != chat:
            return {"scope": "unknown"}
        kind = info.get("type")
        scope = "owner_dm" if (type(kind) is int and kind == 1) or kind == "P2P" else "unknown"
        if (type(kind) is int and kind in (2, 3)) or kind in ("GROUP", "TOPIC_GROUP"):
            scope = "group"
        return {"scope": scope, "name": info.get("name") or ""}

    def outbound_user_dm(self, user):
        """Read-only lookup of the existing P2P chat for an exact user id.

        CheckP2PChatsExistByUser must not create a chat. The caller verifies the
        returned conversation independently through outbound_chat before use.
        """
        if not isinstance(user, str) or not re.fullmatch(r"[1-9][0-9]*", user):
            return ""
        resp = self._client.api("chats.CheckP2PChatsExistByUserRequest", {"chatterIds": [user]}) or {}
        mapping = resp.get("chatterChatMap") or {}
        if not isinstance(mapping, dict):
            return ""
        chat = str(mapping.get(user) or mapping.get(int(user)) or "")
        return chat if re.fullmatch(r"[1-9][0-9]*", chat) else ""

    def outbound_dm_matches(self, chat, user):
        """Fail closed unless a user-resolved P2P chat has exactly the owner and recipient.

        PullChatChatters is read-only. A self-chat contains only the owner; a DM
        with another person must contain exactly those two human accounts.
        """
        me = str((self._auth and self._auth.user_id) or "")
        if not re.fullmatch(r"[1-9][0-9]*", me) or not re.fullmatch(r"[1-9][0-9]*", user):
            return False
        try:
            resp = self._client.api("chats.PullChatChattersRequest",
                                    {"chatId": str(chat), "needChatters": True, "limit": 100}) or {}
            raw = resp.get("chatters") or {}
            try:
                next_cursor = int(resp.get("nextCursor") or 0)
            except (TypeError, ValueError):
                return False
            if not isinstance(raw, dict) or not raw or next_cursor:
                return False
            members = set()
            for key, value in raw.items():
                if not isinstance(value, dict):
                    value = {}
                uid = str(value.get("id") or key or "")
                if not re.fullmatch(r"[1-9][0-9]*", uid):
                    return False
                if value.get("type") in (2, 3, "BOT", "AI") or value.get("botConfig"):
                    return False
                members.add(uid)
            expected = {me} if user == me else {me, user}
            return members == expected
        except Exception:
            return False

    def is_thread_chat(self, chat):
        """Whether chat is a topic group, from LarkAgentX's per-chat cached mode (send asks the same)."""
        return bool(self._client.is_thread_chat(chat))

    def chat_infos(self, chat_ids):
        """Batch chat metadata lookup (PullChatsByIdsRequest): every requested id is present in the result."""
        ids = [str(cid) for cid in dict.fromkeys(chat_ids) if cid]
        if not ids:
            return {}
        resp = self._client.api("chats.PullChatsByIdsRequest", {"chatIds": ids})
        chats = (resp or {}).get("chats")
        by_id = {}
        if isinstance(chats, dict):
            for key, info in chats.items():
                if not isinstance(info, dict):
                    continue
                by_id[str(key)] = info
                cid = str(info.get("id") or "")
                if cid:
                    by_id.setdefault(cid, info)
        return {cid: _chat_info(by_id.get(cid)) for cid in ids}

    def user_name(self, user, chat):
        return self._client.get_user_name(user, chat)

    def chat_members(self, chat, limit=100):
        """List members of a group chat, including bots, via chats.PullChatChattersRequest."""
        out, seen = [], set()
        cursor = 0
        max_pages = 5
        for _ in range(max_pages):
            if len(out) >= limit:
                break
            params = {"chatId": str(chat), "needChatters": True, "limit": min(100, max(20, limit - len(out)))}
            if cursor:
                params["cursor"] = cursor
            resp = self._client.api("chats.PullChatChattersRequest", params) or {}
            chatters = resp.get("chatters") or {}
            nicknames = resp.get("groupNicknames") or {}
            if not isinstance(chatters, dict) or not chatters:
                break
            added = 0
            for cid_key, ch in chatters.items():
                if not isinstance(ch, dict):
                    continue
                uid = str(ch.get("id") or cid_key or "")
                if not uid.isdigit() or int(uid) <= 0 or uid in seen:
                    continue
                seen.add(uid)
                added += 1
                raw_type = ch.get("type")
                is_bot = raw_type in (2, 3, "BOT", "AI") or bool(ch.get("botConfig"))
                real_name = (ch.get("name") or ch.get("enUsName") or ch.get("alias") or "").strip()
                nick = (nicknames.get(uid) or "").strip() if isinstance(nicknames, dict) else ""
                display = nick or real_name
                if not display:
                    continue
                out.append({
                    "id": uid,
                    "name": display,
                    "real_name": real_name,
                    "kind": "bot" if is_bot else "user",
                })
                if len(out) >= limit:
                    break
            next_cursor = resp.get("nextCursor") or 0
            try:
                next_cursor = int(next_cursor)
            except (TypeError, ValueError):
                next_cursor = 0
            if not next_cursor or next_cursor == cursor or added == 0:
                break
            cursor = next_cursor
        return out

    def download(self, msg_id, chat, key, most):
        from larkx import media
        url = media.message_resource_url(msg_id, key, chat, host=self._auth.region.file_host)
        data, mime = media.download(self._auth, url, max_bytes=most)
        return mime or "application/octet-stream", data

    # Pictures and files. The pinned LarkAgentX only downloads; its later releases upload the way the web client does,
    # and so does this, with the pinned generated classes: on the region's file host, with the session's cookies, in
    # lark.pan's protobuf. An upload is seen by nobody until a message carries its key.

    def upload(self, item):
        """Uploads one checked local file (outbound.load): {"kind", "key"} for a picture, plus name, size and mime
        for a file. Raises UploadError, whose message has neither the file's content nor an address."""
        if item["kind"] == "image":
            return {"kind": "image", "key": self._upload_image(item)}
        return dict(self._upload_file(item), kind="file")

    def send_post(self, chat, post, root, reply_in_thread=True, banner=None):
        from larkx.proto import ids, proto_pb2
        from larkx.proto import lark_all_pb2 as L
        try:
            title, blocks, inner = _post_blocks(post)
        except Exception as error:
            raise SendPreparationError("invalid post") from error
        banner_key = None
        if banner and banner.get("width") and banner.get("height"):
            try:
                banner_key = self._upload_image(banner)
            except Exception:
                banner_key = None

        def _build(with_banner):
            req = self._message_request(chat, root, reply_in_thread)
            req.type = 2
            req.content.title = title
            post_blocks = blocks
            if with_banner and banner_key:
                post_blocks = [("banner_img", banner_key, int(banner["width"]), int(banner["height"]))] + list(blocks)
            _populate_rich_text(req, post_blocks, inner, L, proto_pb2, ids, as_post=True)
            return req

        if banner_key:
            try:
                req = _build(True)
            except Exception:
                banner_key = None
            else:
                try:
                    return self._put_message(req)
                except SendRejectedError:
                    banner_key = None
        try:
            req = _build(False)
        except Exception as error:
            raise SendPreparationError("invalid post") from error
        return self._put_message(req)

    def send_image(self, chat, item, root, reply_in_thread=True):
        try:
            uploaded = self.upload(item)
        except Exception as error:
            raise SendPreparationError("image upload failed") from error
        return self.send_media(chat, uploaded, root, reply_in_thread=reply_in_thread)

    def _message_request(self, chat, root, reply_in_thread):
        from larkx.proto import ids
        from larkx.proto import lark_all_pb2 as L
        req = L.messages.PutMessageRequest()
        req.chatId = str(chat)
        req.cid = ids.generate_request_cid()
        req.isNotified = True
        req.version = 1
        if root:
            req.rootId = req.parentId = str(root)
            if reply_in_thread and not self._client.is_thread_chat(chat):
                req.isReplyInThread = True
        elif self._client.is_thread_chat(chat):
            req.isThreadGroupTopic = True
        return req

    def send_media(self, chat, uploaded, root, reply_in_thread=True):
        """Sends one uploaded picture (IMAGE) or file (FILE) as its own message: its id, or None when Feishu's answer
        does not prove it went out. Raises SendRejectedError when Feishu explicitly rejects the send before delivery.
        root answers in that topic, as send does."""
        try:
            req = self._message_request(chat, root, reply_in_thread)
            if uploaded["kind"] == "image":
                req.type = MESSAGE_IMAGE
                # The web client sends the uploaded key as cryptoToken too; an image message without it is refused.
                req.content.imageKey = req.content.cryptoToken = str(uploaded["key"])
            else:
                req.type = MESSAGE_FILE
                req.content.fileKey = str(uploaded["key"])
                req.content.fileName = str(uploaded["name"])
                req.content.fileSize = int(uploaded["size"])
                if uploaded.get("mime"):
                    req.content.fileMime = str(uploaded["mime"])
        except Exception as error:
            raise SendPreparationError("message assembly failed") from error
        return self._put_message(req)

    def _put_message(self, req):
        from larkx.proto import builders, ids
        from larkx.proto import lark_all_pb2 as L
        from larkx.proto import proto_pb2 as P
        try:
            packet = builders.wrap_packet(5, req, ids.generate_long_request_id())
        except Exception as error:
            raise SendPreparationError("message assembly failed") from error
        try:
            content = self._client._gateway_post(packet)
        except Exception as e:
            resp = getattr(e, "response", None)
            if resp is not None:
                code = getattr(resp, "status_code", -1)
                if 400 <= code < 500 and code != 408:
                    err_code, err_msg = _extract_rejected_error(getattr(resp, "content", b""), L, P)
                    raise SendRejectedError(code=err_code, message=err_msg, status=code) from e
                return None
            raise
        pkt = P.Packet()
        pkt.ParseFromString(content)
        if pkt.status != 0:
            err_code, err_msg = _extract_rejected_error(pkt.payload, L, P, packet_payload=True)
            raise SendRejectedError(code=err_code, message=err_msg, status=pkt.status)
        msg_id = builders.decode_put_message_response(content)
        # A refused message comes back with a negative id such as -1, and is not in the chat.
        if msg_id and str(msg_id).startswith("-"):
            raise SendRejectedError(code=None, message="", status=pkt.status)
        return msg_id or None

    def _upload_image(self, item):
        from larkx.proto import lark_all_pb2 as L
        content = self._upload_post("/api/image", "上传图片", files={"image": (item["name"], item["data"], item["mime"])})
        key = _parsed(L.pan.PutFileResponse, content, "上传图片").key
        if not _UPLOAD_KEY.fullmatch(key or ""):
            raise UploadError("上传图片失败：飞书没有返回图片 key")
        return key

    def _upload_file(self, item):
        """/upload/create gives the upload id, which is the file's key; then every part, each checked by its CRC-32,
        and /upload/complete."""
        from larkx.proto import lark_all_pb2 as L
        pan, data, name, mime = L.pan, item["data"], item["name"], item.get("mime") or ""
        created = _parsed(pan.CreateFileUploadResponse, self._upload_post(
            "/upload/create", "创建上传", "application/x-protobuf",
            data=pan.CreateFileUploadRequest(fileType=UPLOAD_FILE_TYPE, fileName=name, fileSize=len(data)).SerializeToString()),
            "创建上传")
        upload_id = created.uploadId
        if not _UPLOAD_KEY.fullmatch(upload_id or ""):
            raise UploadError("创建上传失败：飞书没有返回 uploadId")
        complete = pan.CompleteFileUploadRequest(uploadId=upload_id, fileType=UPLOAD_FILE_TYPE, fileName=name, mime=mime)
        for part_id, start in enumerate(range(0, len(data), UPLOAD_PART), 1):
            chunk = data[start:start + UPLOAD_PART]
            what = "上传第 %d 块" % part_id
            part = _parsed(pan.UploadFilePartResponse, self._upload_post(
                "/upload/part", what, "application/octet-stream", params={"upload_id": upload_id, "part_id": part_id}, data=chunk), what)
            crc = zlib.crc32(chunk)
            if part.partId != part_id or part.crc32 != crc:
                raise UploadError("%s失败：校验和不一致" % what)
            complete.partToCrc32[part_id] = crc
        done = _parsed(pan.CompleteFileUploadResponse, self._upload_post(
            "/upload/complete", "完成上传", "application/x-protobuf", data=complete.SerializeToString()), "完成上传")
        if done.code != 0:
            raise UploadError("完成上传失败：code=%d" % done.code)
        return {"key": upload_id, "name": name, "size": len(data), "mime": mime}

    def _upload_post(self, path, what, content_type="", **kwargs):
        import requests
        region = self._auth.region
        headers = {"origin": region.web_origin, "referer": region.web_origin + "/", "user-agent": BROWSER}
        if content_type:
            headers["content-type"] = content_type
        try:
            r = requests.post(region.file_host + path, cookies=self._auth.cookies, headers=headers, timeout=UPLOAD_SECONDS,
                              allow_redirects=False, **kwargs)
        except requests.RequestException as e:
            raise UploadError("%s失败：%s" % (what, type(e).__name__)) from e
        if r.status_code != 200:
            raise UploadError("%s失败：HTTP %d" % (what, r.status_code))
        return r.content

    def _doc_request(self, origin, path, *, referer, body=None, timeout=20):
        """Send one authenticated Feishu /space/api/* request using the active web session cookies."""
        import requests
        from .docs import DocError, is_trusted_doc_host
        url = origin + path
        headers = {"referer": referer, "user-agent": BROWSER}
        if body is not None:
            headers["content-type"] = "application/json"
            csrf = str(getattr(self._auth, "csrf_token", "") or (self._auth.cookies or {}).get("csrf_token") or "")
            if csrf:
                headers["x-csrftoken"] = csrf
        try:
            for hop in range(2):
                if body is not None:
                    r = requests.post(url, cookies=self._auth.cookies, headers=headers, json=body,
                                      timeout=timeout, allow_redirects=False)
                else:
                    r = requests.get(url, cookies=self._auth.cookies, headers=headers,
                                     timeout=timeout, allow_redirects=False)
                # Follow one same-path unit redirect (e.g. tenant.larkoffice.com -> tenant.sg.larkoffice.com).
                if body is None and hop == 0 and r.status_code in (301, 302, 303, 307, 308):
                    loc = r.headers.get("location") or ""
                    nxt = urllib.parse.urljoin(url, loc)
                    nu = urllib.parse.urlsplit(nxt)
                    ou = urllib.parse.urlsplit(url)
                    if (nu.scheme == "https" and not nu.username and not nu.password and nu.port is None
                            and is_trusted_doc_host(nu.hostname or "") and nu.path == ou.path):
                        url = nxt
                        continue
                break
        except requests.Timeout as e:
            raise DocError(504, "DOCUMENT_TIMEOUT", "Feishu document request timed out") from e
        except requests.RequestException as e:
            raise DocError(502, "DOCUMENT_UPSTREAM_ERROR", "Feishu document request failed") from e
        if r.status_code in (401, 302):
            raise DocError(401, "AUTH_SESSION_EXPIRED", "Feishu session expired or unauthorized for this document")
        if r.status_code == 403:
            raise DocError(403, "DOCUMENT_FORBIDDEN", "No permission to read this Feishu document")
        if r.status_code == 404:
            raise DocError(404, "DOCUMENT_NOT_FOUND", "Feishu document not found")
        if r.status_code == 429:
            raise DocError(429, "DOCUMENT_RATE_LIMITED", "Feishu rate limited the document request")
        if r.status_code != 200:
            raise DocError(502, "DOCUMENT_UPSTREAM_ERROR", "Feishu returned HTTP %d" % r.status_code)
        try:
            payload = r.json()
        except ValueError as e:
            raise DocError(502, "DOCUMENT_UPSTREAM_ERROR", "Feishu returned a non-JSON document answer") from e
        if not isinstance(payload, dict) or payload.get("code") != 0:
            code = payload.get("code") if isinstance(payload, dict) else None
            if code in (1770001, 40400, 120004):
                raise DocError(404, "DOCUMENT_NOT_FOUND", "Feishu document not found")
            if code in (1770032, 40300, 120005, 91403):
                raise DocError(403, "DOCUMENT_FORBIDDEN", "No permission to read this Feishu document")
            raise DocError(502, "DOCUMENT_UPSTREAM_ERROR", "Feishu document API error code=%s" % code)
        data = payload.get("data")
        return data if isinstance(data, dict) else {}

    def _read_docx_pages(self, origin, token, referer, extra=None):
        """Fetch all client_vars pages for a docx document with bounded pagination and partial fallback."""
        from .docs import DocError
        extra = dict(extra or {})
        blocks = {}
        users = {}
        metadata = {}
        queue = [{}]
        seen = set()
        page_count = 0
        barren = 0
        first_round = True
        skipped = False
        while queue:
            batch = queue
            queue = []
            for page in batch:
                key = json.dumps(page, sort_keys=True)
                if key in seen:
                    continue
                if page_count >= 60:
                    skipped = True
                    queue = []
                    break
                seen.add(key)
                page_count += 1
                params = {"id": token, "mode": "7"}
                params.update(extra)
                params.update(page)
                qs = urllib.parse.urlencode(params)
                try:
                    data = self._doc_request(origin, "/space/api/docx/pages/client_vars?" + qs, referer=referer)
                except DocError:
                    if first_round:
                        raise
                    skipped = True
                    continue
                meta_map = data.get("meta_map")
                if isinstance(meta_map, dict) and isinstance(meta_map.get(token), dict):
                    metadata.update(meta_map[token])
                for umap_key in ("user_map", "editor_map"):
                    umap = data.get(umap_key)
                    if isinstance(umap, dict):
                        users.update(umap)
                known = len(blocks)
                bmap = data.get("block_map")
                if isinstance(bmap, dict):
                    for bid, raw in bmap.items():
                        if isinstance(raw, dict):
                            blocks[str(bid)] = {"id": str(bid), "version": raw.get("version"),
                                                "data": raw.get("data") if isinstance(raw.get("data"), dict) else {}}
                if len(blocks) > 20000:
                    skipped = True
                    queue = []
                    break
                barren = 0 if len(blocks) > known else barren + 1
                if barren >= 5:
                    queue = []
                    break
                fanout = data.get("next_cursors") if data.get("concurrent") and isinstance(data.get("next_cursors"), list) else []
                cursors = [str(c) for c in fanout if c] if fanout else ([str(data["cursor"])] if data.get("has_more") and data.get("cursor") else [])
                for cur in cursors:
                    queue.append({"cursor": cur})
                for sbid in data.get("skip_blocks") if isinstance(data.get("skip_blocks"), list) else []:
                    entry = {"block_id": str(sbid)}
                    if data.get("cursor"):
                        entry["cursor"] = str(data["cursor"])
                    queue.append(entry)
            first_round = False
        if token not in blocks:
            raise DocError(502, "DOCUMENT_UPSTREAM_ERROR", "Feishu returned an incomplete document")
        return blocks, users, metadata, skipped

    def read_document(self, raw_url):
        """Read a Feishu docx, wiki (pointing to docx/legacy doc), or legacy docs link via web session cookies."""
        from .docs import (DocError, TOKEN_RE, decode_legacy_doc_blocks, parse_doc_url, parse_document_authority)
        parsed = parse_doc_url(raw_url)
        origin, kind, token, url = parsed["origin"], parsed["kind"], parsed["token"], parsed["url"]
        extra = {}
        title = ""
        obj_type = 22
        if kind == "wiki":
            qs = urllib.parse.urlencode({"wiki_token": token, "expand_shortcut": "true", "with_deleted": "true"})
            node = self._doc_request(origin, "/space/api/wiki/v2/tree/get_node/?" + qs, referer=url)
            if node.get("entity_delete_flag"):
                raise DocError(404, "DOCUMENT_NOT_FOUND", "Feishu wiki page was deleted")
            ntype = int(node.get("obj_type") or 0)
            otoken = str(node.get("obj_token") or "")
            if not TOKEN_RE.fullmatch(otoken):
                raise DocError(422, "DOCUMENT_FORMAT_UNSUPPORTED", "Unsupported Feishu wiki node")
            title = str(node.get("title") or "")
            if ntype == 22:
                extra = {
                    "wiki_space_id": str(node.get("space_id") or ""),
                    "container_type": "wiki2.0",
                    "container_id": token,
                }
                token = otoken
            elif ntype == 2:
                kind = "docs"
                token = otoken
                obj_type = 2
            else:
                raise DocError(422, "DOCUMENT_FORMAT_UNSUPPORTED", "This Feishu wiki node type is not supported here")
        if kind == "docs":
            upgraded = ""
            try:
                mqs = urllib.parse.urlencode({"token": token, "type": "2", "need_extra_fields": "4"})
                meta = self._doc_request(origin, "/space/api/meta/?" + mqs, referer=url)
                up = ((meta.get("extra_fields") or {}).get("upgrade_info") or {}) if isinstance(meta, dict) else {}
                rel = str(up.get("relate_token") or "")
                if up.get("status") == 2 and TOKEN_RE.fullmatch(rel):
                    upgraded = rel
            except DocError as e:
                if e.status == 401:
                    raise
            if upgraded:
                token = upgraded
                obj_type = 22
            else:
                cqs = urllib.parse.urlencode({"token": token})
                data = self._doc_request(origin, "/space/api/doc/client_vars?" + cqs, referer=url)
                cv = data.get("collab_client_vars") if isinstance(data, dict) else None
                if not isinstance(cv, dict):
                    raise DocError(502, "DOCUMENT_UPSTREAM_ERROR", "Feishu returned an empty legacy document")
                raw = decode_legacy_doc_blocks(cv, url, token)
                raw["origin"] = origin
                try:
                    auth_data = self._doc_request(
                        origin, "/space/api/suite/permission/document/actions/state/",
                        referer=url, body={"token": token, "type": 2, "actions": ["copy", "print", "export"]})
                    raw["authority"] = parse_document_authority(auth_data)
                except DocError:
                    pass
                return raw
        blocks, users, metadata, partial = self._read_docx_pages(origin, token, url, extra=extra)
        if not title and isinstance(metadata.get("title"), str):
            title = metadata["title"]
        authority = None
        try:
            auth_data = self._doc_request(
                origin, "/space/api/suite/permission/document/actions/state/",
                referer=url, body={"token": token, "type": obj_type, "actions": ["copy", "print", "export"]})
            authority = parse_document_authority(auth_data)
        except DocError:
            pass
        owner_id = str(metadata.get("owner_id") or "")
        owner_name = ""
        if owner_id and isinstance(users.get(owner_id), dict):
            u = users[owner_id]
            owner_name = str(u.get("name") or (u.get("display_name") or {}).get("value") or u.get("en_name") or "")
        return {
            "kind": "wiki" if parsed["kind"] == "wiki" else "docx",
            "token": token,
            "root_id": token,
            "url": url,
            "origin": origin,
            "title": title,
            "blocks": blocks,
            "users": users,
            "authority": authority,
            "partial": partial,
            "owner_name": owner_name,
        }

    def download_doc_image(self, token, document, block, origin, *, kind="docx", most=10 << 20):
        """Download an inline image from a Feishu document, following only trusted Feishu/CDN redirects."""
        import requests
        from . import outbound
        from .docs import DocError, MEDIA_TOKEN_RE, is_allowed_download_url, is_trusted_doc_host
        if not all(MEDIA_TOKEN_RE.fullmatch(str(v or "")) for v in (token, document, block)):
            raise DocError(400, "DOCUMENT_INVALID_URL", "invalid image parameters")
        ou = urllib.parse.urlsplit(str(origin or "").strip())
        if ou.scheme != "https" or ou.username or ou.password or ou.port is not None or not is_trusted_doc_host(ou.hostname or ""):
            raise DocError(400, "DOCUMENT_INVALID_URL", "invalid document origin")
        base_origin = "https://" + ou.hostname.lower()
        mount_point = "doc_image" if kind == "doc" else "docx_image"
        qs = urllib.parse.urlencode({
            "mount_point": mount_point,
            "mount_node_token": str(block),
            "width": "1920",
            "height": "1920",
            "policy": "equal",
            "fallback_source": "1",
        })
        url = "%s/space/api/box/stream/download/v2/cover/%s/?%s" % (base_origin, urllib.parse.quote(str(token), safe=""), qs)
        referer = "%s/%s/%s" % (base_origin, "docs" if kind == "doc" else "docx", str(document))
        for _ in range(4):
            u = urllib.parse.urlsplit(url)
            send_cookies = self._auth.cookies if is_trusted_doc_host(u.hostname or "") else None
            headers = {"user-agent": BROWSER}
            if send_cookies is not None:
                headers["referer"] = referer
            try:
                r = requests.get(url, cookies=send_cookies, headers=headers, timeout=20, allow_redirects=False, stream=True)
            except requests.RequestException as e:
                raise DocError(502, "DOCUMENT_IMAGE_UNAVAILABLE", "image request failed") from e
            if r.status_code in (301, 302, 303, 307, 308):
                loc = r.headers.get("location") or ""
                r.close()
                nxt = urllib.parse.urljoin(url, loc)
                if not loc or not is_allowed_download_url(nxt):
                    raise DocError(502, "DOCUMENT_IMAGE_UNAVAILABLE", "disallowed image redirect")
                url = nxt
                continue
            try:
                if r.status_code != 200:
                    raise DocError(502, "DOCUMENT_IMAGE_UNAVAILABLE", "image HTTP %d" % r.status_code)
                buf = bytearray()
                for chunk in r.iter_content(65536):
                    if not chunk:
                        continue
                    buf.extend(chunk)
                    if len(buf) > most:
                        raise DocError(413, "DOCUMENT_IMAGE_TOO_LARGE", "image too large")
                data = bytes(buf)
            finally:
                r.close()
            found = outbound.image_type(data)
            if not found:
                raise DocError(415, "DOCUMENT_IMAGE_UNAVAILABLE", "unsupported image format")
            return found[0], data
        raise DocError(502, "DOCUMENT_IMAGE_UNAVAILABLE", "too many image redirects")


class UploadError(RuntimeError):
    """A picture or file did not upload: nothing carrying it was sent."""


def _safe_error_text(value):
    """Compact, single-line printable gateway error message capped for logs and user-facing errors."""
    if not isinstance(value, str) or not value:
        return ""
    cleaned = "".join(" " if ord(ch) < 32 or ord(ch) == 127 else ch for ch in value)
    return " ".join(cleaned.split())[:120]


def _extract_rejected_error(raw, L, P, *, packet_payload=False):
    """Extract sanitized (err_code, err_msg) from an explicit Feishu gateway rejection payload."""
    if not raw:
        return None, ""
    stripped = raw.lstrip()
    if stripped.startswith(b"{"):
        try:
            data = json.loads(stripped.decode("utf-8"))
        except Exception:
            data = None
        if isinstance(data, dict):
            raw_code = data.get("code")
            code = raw_code if isinstance(raw_code, int) and not isinstance(raw_code, bool) else None
            raw_msg = data.get("msg") or data.get("message") or ""
            msg = _safe_error_text(raw_msg) if isinstance(raw_msg, str) else ""
            if code is not None or msg:
                return code, msg
        return None, ""
    blobs = []
    if packet_payload:
        blobs.append(raw)
    else:
        pkt_payload = b""
        pkt_status = 0
        try:
            pkt = P.Packet()
            pkt.ParseFromString(raw)
            pkt_payload = pkt.payload
            pkt_status = pkt.status
        except Exception:
            pass
        if pkt_payload:
            blobs.append(pkt_payload)
        elif not pkt_status:
            blobs.append(raw)
    for blob in blobs:
        if not blob:
            continue
        try:
            err = L.errors.LarkError()
            err.ParseFromString(blob)
            if err.code or err.message or err.userErrMessage:
                code = err.code if err.code else None
                msg = _safe_error_text(err.message or err.userErrMessage)
                if code is not None or msg:
                    return code, msg
        except Exception:
            continue
    return None, ""


class SendPreparationError(ValueError):
    """Building the message failed before the gateway was called."""


def _validate_forward_id(value, name):
    if not isinstance(value, str) or not re.fullmatch(r"[1-9][0-9]*", value):
        raise ValueError("%s must be a non-empty numeric string" % name)
    return value


def _validate_forward_cid(value):
    if not isinstance(value, str) or not value or len(value) > 256 or any(ord(char) < 32 for char in value):
        raise ValueError("cid must be a non-empty single-line string")
    return value


def _forwarded_message_id(response):
    for entry in response.messages.values():
        if entry.id:
            return entry.id
    for entry in response.threadMessages.values():
        if entry.message.id:
            return entry.message.id
    return ""


class SendRejectedError(RuntimeError):
    """Feishu explicitly rejected the send (HTTP 4xx, non-zero Packet.status, or negative message id); nothing went out."""

    def __init__(self, code=None, message="", status=None):
        self.code = code
        self.err_msg = _safe_error_text(message)
        self.status = status
        parts = []
        if code is not None and code != 0:
            parts.append("code=%s" % code)
        elif status is not None and status != 0:
            parts.append("status=%s" % status)
        if self.err_msg:
            parts.append(self.err_msg)
        super().__init__("，".join(parts) if parts else "网关拒收")


# PutMessageRequest.type for a picture and a file; CreateFileUploadRequest.fileType for a message attachment.
MESSAGE_FILE, MESSAGE_IMAGE = 3, 5
UPLOAD_FILE_TYPE = 1
UPLOAD_PART = 4 << 20
UPLOAD_SECONDS = 60
_UPLOAD_KEY = re.compile(r"[\w\-.]{1,200}")
# The browser LarkAgentX's own gateway requests name.
BROWSER = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36"


def _parsed(cls, content, what):
    from google.protobuf.message import DecodeError
    try:
        return cls.FromString(content)
    except DecodeError as e:
        raise UploadError("%s失败：飞书的回应看不懂" % what) from e


def _remind_state(value):
    if type(value) is not bool:
        return None
    return "normal" if value else "muted"


def _chat_info(info):
    if not isinstance(info, dict):
        info = {}
    out = {
        "name": info.get("name") or "",
        "last_position": int(info.get("lastMessagePosition") or 0),
        "mute": mute_state(info),
    }
    members = _member_count(info)
    if members:
        out["members"] = members
    return out


def _member_count(info):
    """A chat's memberCount (its members, the user included, as Feishu counts them) from its chat info, 0 when the info
    does not say: only a positive whole number (or its decimal string) counts, never a bool or anything else."""
    value = info.get("memberCount") if isinstance(info, dict) else None
    if isinstance(value, str) and value.strip().isdecimal():
        value = int(value.strip())
    return value if type(value) is int and value > 0 else 0


def mute_state(info):
    """The verified whole-chat reminder state; isMuteAtAll is a different setting and is never used here."""
    if not isinstance(info, dict):
        return "unknown"
    states = []
    settings = info.get("userSetting")
    if isinstance(settings, dict):
        state = _remind_state(settings.get("isRemind"))
        if state is not None:
            states.append(state)
    state = _remind_state(info.get("isRemind"))
    if state is not None:
        states.append(state)
    return states[0] if states and len(set(states)) == 1 else "unknown"


def _validate_mentions(mentions):
    if not isinstance(mentions, (list, tuple)) or len(mentions) > 100:
        raise ValueError("mentions must be a list of at most 100 people")
    targets = []
    seen = set()
    for mention in mentions:
        if not isinstance(mention, dict):
            raise ValueError("a mention needs an id and a name")
        user_id, name = mention.get("id"), mention.get("name")
        if isinstance(user_id, bool) or not str(user_id or "").isdigit() or int(user_id) <= 0:
            raise ValueError("a mention id must be the numeric id returned by larkx_search")
        if not isinstance(name, str) or not name.strip() or "@" in name or "\n" in name or name != name.strip():
            raise ValueError("a mention name must be one nonempty line without @")
        user_id = str(user_id)
        if user_id not in seen:
            targets.append((user_id, name))
            seen.add(user_id)
    if len({name for _, name in targets}) != len(targets):
        raise ValueError("two mentioned people cannot have the same name")
    targets.sort(key=lambda target: len(target[1]), reverse=True)
    return targets


def mention_parts(text, mentions):
    """Split only exact @name occurrences of explicit, numeric user ids; longest names win at the same position."""
    targets = _validate_mentions(mentions)
    pattern = re.compile("(" + "|".join("@" + re.escape(name) for _, name in targets) + r")(?![\w-])") if targets else None
    by_name = {name: {"id": user_id, "name": name} for user_id, name in targets}
    out = []
    for part in pattern.split(text) if pattern else [text]:
        if not part:
            continue
        out.append(("at", by_name[part[1:]]) if part.startswith("@") and part[1:] in by_name else ("text", part))
    if targets and not any(kind == "at" for kind, _ in out):
        raise ValueError("write @name in text for every person to mention")
    return out


_FENCE_OPEN_RE = re.compile(r"^[ \t]*(`{3,}|~{3,})(.*)$")
_MD_CODE_SPAN_RE = re.compile(r"``(?:(?!``)[^\n])+``|`[^`\n]+`")
_MD_URL_SPAN_RE = re.compile(r"https?://[^\s<>()]+")
_MD_LINK_SPAN_RE = re.compile(r"\[[^\]\n]+\]\((https?://[^\s<>()]+)\)")
_QUOTE_RE = re.compile(r"^[ \t]*>\s?(.*)$")
_HR_RE = re.compile(r"^[ \t]*(?:(?:\*[ \t]*){3,}|(?:-[ \t]*){3,}|(?:_[ \t]*){3,})$")
_UL_RE = re.compile(r"^[ \t]*[-*+]\s+(\S.*)$")
_OL_RE = re.compile(r"^[ \t]*(\d{1,9})[.)]\s+(\S.*)$")
_HEADING_RE = re.compile(r"^#{1,6}\s+(\S.*)$")
_TABLE_SEP_RE = re.compile(r"^:?-{1,}:?$")
_INLINE_RE = re.compile(
    r"``(?P<code2>(?:(?!``)[^\n])+)``"
    r"|`(?P<code>[^`\n]+)`"
    r"|\[(?P<link_label>[^\]\n]+)\]\((?P<link_url>https?://[^\s<>()]+)\)"
    r"|(?P<bare_url>https?://[^\s<>()]+)"
    r"|\*\*\*(?P<bi_star>[^\s*\n](?:[^*\n]*[^\s*\n])?)\*\*\*"
    r"|(?<![A-Za-z0-9_])___(?P<bi_under>[^\s_\n](?:[^_\n]*[^\s_\n])?)___(?![A-Za-z0-9_])"
    r"|\*\*(?P<bold_star>[^*\n]+(?:\*(?!\*)[^*\n]*)*)\*\*"
    r"|(?<![A-Za-z0-9_])__(?P<bold_under>[^_\n]+(?:_(?!_)[^_\n]*)*)__(?![A-Za-z0-9_])"
    r"|(?<!\*)\*(?P<italic_star>[^\s*\n](?:[^*\n]*[^\s*\n])?)\*(?!\*)"
    r"|(?<![A-Za-z0-9_])_(?P<italic_under>[^\s_\n](?:[^_\n]*[^\s_\n])?)_(?![A-Za-z0-9_])"
    r"|~~(?P<strike>[^\s~\n](?:[^~\n]*[^\s~\n])?)~~"
)
_INLINE_CODE_STYLE = {"backgroundColor": "#eff0f1", "color": "#1f2329"}


def _is_fence_open(line):
    m = _FENCE_OPEN_RE.match(line)
    if not m:
        return None
    marker, info = m.group(1), m.group(2)
    if marker[0] == "`" and "`" in info:
        return None
    return marker, info.strip()


def _is_fence_close(line, marker):
    stripped = line.strip()
    return len(stripped) >= len(marker) and set(stripped) == {marker[0]}


def _split_table_row(line):
    stripped = line.strip()
    if not stripped or "|" not in stripped:
        return None
    if stripped.startswith("|"):
        stripped = stripped[1:]
    if stripped.endswith("|") and not stripped.endswith(r"\|"):
        stripped = stripped[:-1]
    cells = [cell.strip().replace(r"\|", "|") for cell in re.split(r"(?<!\\)\|", stripped)]
    return cells or None


def _is_table_start(lines, idx):
    if idx + 1 >= len(lines):
        return False
    headers = _split_table_row(lines[idx])
    seps = _split_table_row(lines[idx + 1])
    if not headers or not seps or len(headers) != len(seps):
        return False
    return all(_TABLE_SEP_RE.match(cell) for cell in seps)


def _safe_http_url(url):
    if not isinstance(url, str):
        return False
    try:
        parsed = urllib.parse.urlsplit(url)
    except ValueError:
        return False
    return parsed.scheme.lower() in ("http", "https") and bool(parsed.netloc) and not any(
        ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in url
    )


def _make_inline_parser(targets=()):
    mention_re = re.compile("(" + "|".join("@" + re.escape(name) for _, name in targets) + r")(?![\w-])") if targets else None
    by_name = {name: {"id": user_id, "name": name} for user_id, name in targets}
    state = {"matched_at": False, "has_rich": False, "has_markdown": False}

    def split_mentions(segment, style="text"):
        if not segment:
            return []
        if style != "text":
            state["has_rich"] = True
            state["has_markdown"] = True
        if not mention_re:
            return [(style, segment)]
        nodes = []
        for part in mention_re.split(segment):
            if not part:
                continue
            if part.startswith("@") and part[1:] in by_name:
                state["matched_at"] = True
                state["has_rich"] = True
                nodes.append(("at", by_name[part[1:]]))
            else:
                nodes.append((style, part))
        return nodes

    def combine_style(style, default_style):
        if style == "italic" and default_style == "bold":
            return "bold_italic"
        if style == "bold" and default_style == "italic":
            return "bold_italic"
        return style

    def parse_inline(line, default_style="text", depth=0, in_link=False):
        if depth >= 8:
            return [(default_style, line)] if in_link else split_mentions(line, default_style)

        def segment_nodes(segment):
            return [(default_style, segment)] if in_link else split_mentions(segment, default_style)

        nodes = []
        pos = 0
        for m in _INLINE_RE.finditer(line):
            if m.start() > pos:
                nodes.extend(segment_nodes(line[pos:m.start()]))
            groups = m.groupdict()
            code = groups["code2"] if groups["code2"] is not None else groups["code"]
            if code is not None:
                state["has_rich"] = True
                state["has_markdown"] = True
                nodes.append(("code", code))
            elif groups["link_label"] is not None and groups["link_url"] is not None:
                label, url = groups["link_label"], groups["link_url"]
                if _safe_http_url(url):
                    state["has_rich"] = True
                    state["has_markdown"] = True
                    for style, value in parse_inline(label, default_style, depth + 1, True):
                        nodes.append(("link", value, url) if style == "text" else ("link", value, url, style))
                else:
                    nodes.extend(segment_nodes(m.group(0)))
            elif groups["bare_url"] is not None:
                nodes.append((default_style, groups["bare_url"]))
            else:
                for key, style_name in (
                    ("bi_star", "bold_italic"),
                    ("bi_under", "bold_italic"),
                    ("bold_star", "bold"),
                    ("bold_under", "bold"),
                    ("italic_star", "italic"),
                    ("italic_under", "italic"),
                    ("strike", "strike"),
                ):
                    val = groups[key]
                    if val is not None:
                        nodes.extend(parse_inline(val, combine_style(style_name, default_style), depth + 1, in_link))
                        break
            pos = m.end()
        if pos < len(line):
            nodes.extend(segment_nodes(line[pos:]))
        merged = []
        for node in nodes:
            if (
                merged
                and len(node) == 2
                and len(merged[-1]) == 2
                and node[0] == merged[-1][0]
                and node[0] in ("text", "bold", "italic", "bold_italic", "strike")
            ):
                merged[-1] = (node[0], merged[-1][1] + node[1])
            else:
                merged.append(node)
        return merged

    return mention_re, state, parse_inline


def _line_has_mention(line, mention_re):
    """Return True when line contains an @mention outside inline code spans and URLs."""
    if not mention_re or "@" not in line:
        return False
    spans = [(m.start(), m.end()) for m in _MD_CODE_SPAN_RE.finditer(line)]
    for m in _MD_LINK_SPAN_RE.finditer(line):
        if _safe_http_url(m.group(1)):
            spans.append((m.start(), m.end()))
    for m in _MD_URL_SPAN_RE.finditer(line):
        spans.append((m.start(), m.end()))
    if not spans:
        return bool(mention_re.search(line))
    spans.sort()
    pos = 0
    for start, end in spans:
        if start > pos and mention_re.search(line[pos:start]):
            return True
        if end > pos:
            pos = end
    return pos < len(line) and bool(mention_re.search(line[pos:]))


def parse_markdown_rich_text(text, mentions=()):
    """Parse common Markdown plus explicit mentions into an intermediate Feishu rich-text tree.

    Returns (blocks, inner_text, has_rich, has_markdown). Plain text without mentions or Markdown formatting keeps
    has_rich=False so callers stay on the original single-TEXT fast path; has_markdown distinguishes messages that
    carry Markdown formatting (sent as Feishu POST type=2 with empty title) from mentions-only TEXT (type=4).
    """
    targets = _validate_mentions(mentions) if mentions else []
    _, state, parse_inline = _make_inline_parser(targets)

    lines = text.replace("\r\n", "\n").replace("\r", "\n").split("\n")
    blocks = []
    i, n = 0, len(lines)
    while i < n:
        line = lines[i]
        fence = _is_fence_open(line)
        if fence:
            marker, lang = fence
            j = i + 1
            while j < n and not _is_fence_close(lines[j], marker):
                j += 1
            if j < n:
                state["has_rich"] = True
                state["has_markdown"] = True
                blocks.append(("code_block", lang.lower(), "\n".join(lines[i + 1:j])))
                i = j + 1
                continue
        if _is_table_start(lines, i):
            headers = [parse_inline(cell, default_style="bold") for cell in _split_table_row(lines[i])]
            rows = []
            j = i + 2
            while j < n:
                cells = _split_table_row(lines[j])
                if cells is None:
                    break
                rows.append([parse_inline(cell) for cell in cells])
                j += 1
            state["has_rich"] = True
            state["has_markdown"] = True
            blocks.append(("table", headers, rows))
            i = j
            continue
        if _QUOTE_RE.match(line):
            q_children = []
            while i < n:
                qm = _QUOTE_RE.match(lines[i])
                if not qm:
                    break
                if q_children:
                    q_children.append(("text", "\n"))
                q_children.extend(parse_inline(qm.group(1)))
                i += 1
            state["has_rich"] = True
            state["has_markdown"] = True
            blocks.append(("quote", q_children or [("text", "")]))
            continue
        if _HR_RE.match(line):
            state["has_rich"] = True
            state["has_markdown"] = True
            blocks.append(("hr",))
            i += 1
            continue
        if _UL_RE.match(line):
            items = []
            while i < n:
                if _HR_RE.match(lines[i]):
                    break
                um = _UL_RE.match(lines[i])
                if not um:
                    break
                items.append(parse_inline(um.group(1)))
                i += 1
            state["has_rich"] = True
            state["has_markdown"] = True
            blocks.append(("ul", items))
            continue
        om = _OL_RE.match(line)
        if om:
            start = int(om.group(1))
            items = []
            while i < n:
                cur = _OL_RE.match(lines[i])
                if not cur:
                    break
                items.append(parse_inline(cur.group(2)))
                i += 1
            state["has_rich"] = True
            state["has_markdown"] = True
            blocks.append(("ol", start, items))
            continue
        hm = _HEADING_RE.match(line)
        if hm:
            state["has_rich"] = True
            state["has_markdown"] = True
            blocks.append(("line", parse_inline(hm.group(1), default_style="bold")))
            i += 1
            continue
        blocks.append(("line", parse_inline(line)))
        i += 1

    if targets and not state["matched_at"]:
        raise ValueError("write @name in text for every person to mention")

    def inline_plain(nodes):
        out = []
        for node in nodes:
            if node[0] == "at":
                out.append("@" + node[1]["name"])
            else:
                out.append(node[1])
        return "".join(out)

    plain_lines = []
    for block in blocks:
        kind = block[0]
        if kind == "line":
            plain_lines.append(inline_plain(block[1]))
        elif kind == "code_block":
            plain_lines.append(block[2])
        elif kind == "quote":
            plain_lines.append(inline_plain(block[1]))
        elif kind == "hr":
            plain_lines.append("---")
        elif kind == "table":
            plain_lines.append(" | ".join(inline_plain(cell) for cell in block[1]))
            for row in block[2]:
                plain_lines.append(" | ".join(inline_plain(cell) for cell in row))
        elif kind == "ul":
            for item in block[1]:
                plain_lines.append("- " + inline_plain(item))
        elif kind == "ol":
            for idx, item in enumerate(block[2], start=block[1]):
                plain_lines.append("%d. %s" % (idx, inline_plain(item)))
    return blocks, "\n".join(plain_lines), state["has_rich"], state["has_markdown"]


def _join_cell_nodes(cells, clean_fn):
    out = []
    for idx, cell in enumerate(cells):
        if idx > 0:
            out.append(("text", " | "))
        out.extend(clean_fn(cell))
    return out


def _flatten_to_inline_blocks(blocks):
    """Degrade block-only tags (code_block/ul/ol/quote/table/hr/code) to readable lines while keeping inline styles."""
    def clean_inline(nodes):
        out = []
        for node in nodes:
            if node[0] == "code":
                out.append(("text", "`%s`" % node[1]))
            else:
                out.append(node)
        return out

    lines = []
    for block in blocks:
        kind = block[0]
        if kind == "line":
            lines.append(("line", clean_inline(block[1])))
        elif kind == "code_block":
            for code_line in block[2].split("\n"):
                lines.append(("line", [("text", code_line)]))
        elif kind == "quote":
            lines.append(("line", [("text", "> ")] + clean_inline(block[1])))
        elif kind == "hr":
            lines.append(("line", [("text", "---")]))
        elif kind == "table":
            lines.append(("line", _join_cell_nodes(block[1], clean_inline)))
            for row in block[2]:
                lines.append(("line", _join_cell_nodes(row, clean_inline)))
        elif kind == "ul":
            for item in block[1]:
                lines.append(("line", [("text", "• ")] + clean_inline(item)))
        elif kind == "ol":
            for idx, item in enumerate(block[2], start=block[1]):
                lines.append(("line", [("text", "%d. " % idx)] + clean_inline(item)))
    return lines


_BADGE_TONES = {
    "neutral": {"backgroundColor": "#E3E7ED", "color": "#1E242B", "fontWeight": "bold"},
    "slate": {"backgroundColor": "#E3E7ED", "color": "#1E242B", "fontWeight": "bold"},
    "blue": {"backgroundColor": "#E4E6F6", "color": "#35398E", "fontWeight": "bold"},
    "indigo": {"backgroundColor": "#E4E6F6", "color": "#35398E", "fontWeight": "bold"},
    "green": {"backgroundColor": "#E0EFE8", "color": "#0D5C43", "fontWeight": "bold"},
    "teal": {"backgroundColor": "#E6F6F4", "color": "#115E59", "fontWeight": "bold"},
    "amber": {"backgroundColor": "#F4E9D2", "color": "#704B08", "fontWeight": "bold"},
    "gold": {"backgroundColor": "#F3E9D3", "color": "#6E4B0A", "fontWeight": "bold"},
    "red": {"backgroundColor": "#F6E2E5", "color": "#961A2E", "fontWeight": "bold"},
    "crimson": {"backgroundColor": "#F6E2E5", "color": "#961A2E", "fontWeight": "bold"},
    "rose": {"backgroundColor": "#F5E1E6", "color": "#861634", "fontWeight": "bold"},
    "copper": {"backgroundColor": "#F5E4DC", "color": "#873315", "fontWeight": "bold"},
    "steel": {"backgroundColor": "#E3E9F0", "color": "#26374A", "fontWeight": "bold"},
    "purple": {"backgroundColor": "#EDE9FE", "color": "#5B21B6", "fontWeight": "bold"},
}
_POST_TEXT_STYLES = frozenset(("bold", "italic", "muted", "lineThrough", "code"))


def _parse_post_spans(row):
    if not isinstance(row, list):
        raise ValueError("invalid paragraph")
    nodes, parts = [], []
    for span in row:
        if not isinstance(span, dict):
            raise ValueError("invalid span")
        tag = span.get("tag")
        text = span.get("text")
        if not isinstance(text, str) or "\x00" in text:
            raise ValueError("invalid text")
        if tag == "a" and _safe_http_url(span.get("href", "")):
            nodes.append(("link", text, span["href"]))
            parts.append(text)
        elif tag == "badge":
            clean = text.strip()
            tone = span.get("tone", "neutral")
            if not clean or "\n" in clean or len(clean) > 40 or tone not in _BADGE_TONES:
                raise ValueError("invalid badge")
            nodes.append(("badge", "\u00a0" + clean + "\u00a0", tone))
            parts.append("[" + clean + "]")
        elif tag == "text":
            styles = span.get("style", [])
            if not isinstance(styles, list) or any(s not in _POST_TEXT_STYLES for s in styles):
                raise ValueError("invalid text style")
            if not styles:
                nodes.append(("text", text))
            elif styles == ["bold"]:
                nodes.append(("bold", text))
            elif styles == ["italic"]:
                nodes.append(("italic", text))
            elif styles == ["code"]:
                nodes.append(("code", text))
            elif styles == ["lineThrough"]:
                nodes.append(("strike", text))
            else:
                nodes.append(("styled", text, tuple(styles)))
            parts.append(text)
        else:
            raise ValueError("invalid span")
    return nodes, "".join(parts)


def _post_blocks(post):
    title = post.get("title", "")
    rows = post.get("content")
    if not isinstance(title, str) or "\x00" in title or not isinstance(rows, list):
        raise ValueError("invalid post")
    blocks, lines = [], []
    for row in rows:
        if isinstance(row, list):
            nodes, line_text = _parse_post_spans(row)
            blocks.append(("line", nodes))
            lines.append(line_text)
        elif isinstance(row, dict):
            tag = row.get("tag")
            if tag == "markdown":
                md = row.get("text")
                if not isinstance(md, str) or "\x00" in md or not md.strip():
                    raise ValueError("invalid markdown block")
                blocks.append(("markdown", md))
                lines.append(md.strip())
            elif tag == "quote":
                nodes, line_text = _parse_post_spans(row.get("content"))
                blocks.append(("quote", nodes))
                lines.append(line_text)
            else:
                raise ValueError("invalid block")
        else:
            raise ValueError("invalid paragraph")
    inner = "\n".join(lines)
    if not inner.strip():
        raise ValueError("empty post")
    return title, blocks, inner


def _rich_text_emitters(req, L, ids, as_post=False):
    rte = L.entities.RichTextElement
    rich = req.content.richText
    if as_post:
        rich.version = 1
    notified = set()
    used_tags = []

    def add_element(tag, prop_bytes, child_ids=None, style=None, top=True):
        element_id = ids.generate_request_cid()
        element = rich.elements.dictionary[element_id]
        element.tag = tag
        # Feishu's server-side proto2 schema requires RichTextElement.property to be present on the wire even when
        # the serialized property message is empty (e.g. ParagraphProperty) or a MARKDOWN(49) payload.
        if prop_bytes is not None:
            element.property = prop_bytes
        if style:
            for k, v in style.items():
                element.style[k] = v
        if child_ids:
            element.childIds.extend(child_ids)
        if top:
            rich.elementIds.append(element_id)
        if tag not in used_tags:
            used_tags.append(tag)
        return element_id

    def emit_inline(node, top=True):
        kind = node[0]
        if kind == "at":
            m = node[1]
            eid = add_element(5, rte.AtProperty(userId=m["id"], content="@" + m["name"]).SerializeToString(), top=top)
            rich.atIds.append(eid)
            user_id = int(m["id"])
            if user_id not in notified:
                req.atUserIdList.append(user_id)
                notified.add(user_id)
            return eid
        if kind == "bold":
            return add_element(1, rte.TextProperty(content=node[1]).SerializeToString(), style={"fontWeight": "bold"}, top=top)
        if kind == "italic":
            return add_element(1, rte.TextProperty(content=node[1]).SerializeToString(), style={"fontStyle": "italic"}, top=top)
        if kind == "bold_italic":
            return add_element(
                1,
                rte.TextProperty(content=node[1]).SerializeToString(),
                style={"fontWeight": "bold", "fontStyle": "italic"},
                top=top,
            )
        if kind == "strike":
            return add_element(
                1,
                rte.TextProperty(content=node[1]).SerializeToString(),
                style={"textDecoration": "lineThrough"},
                top=top,
            )
        if kind == "code":
            return add_element(1, rte.TextProperty(content=node[1]).SerializeToString(), style=_INLINE_CODE_STYLE, top=top)
        if kind == "badge":
            return add_element(1, rte.TextProperty(content=node[1]).SerializeToString(), style=_BADGE_TONES[node[2]], top=top)
        if kind == "styled":
            st = {}
            for name in node[2]:
                if name == "bold":
                    st["fontWeight"] = "bold"
                elif name == "italic":
                    st["fontStyle"] = "italic"
                elif name == "muted":
                    st["color"] = "#7C8594"
                elif name == "lineThrough":
                    st["textDecoration"] = "lineThrough"
                elif name == "code":
                    st.update(_INLINE_CODE_STYLE)
            return add_element(1, rte.TextProperty(content=node[1]).SerializeToString(), style=st or None, top=top)
        if kind == "link":
            label, url = node[1], node[2]
            styles = {"bold": {"fontWeight": "bold"}, "italic": {"fontStyle": "italic"},
                      "bold_italic": {"fontWeight": "bold", "fontStyle": "italic"},
                      "strike": {"textDecoration": "lineThrough"}, "code": _INLINE_CODE_STYLE}
            style = styles.get(node[3]) if len(node) > 3 else None
            eid = add_element(6, rte.AnchorProperty(href=url, content=label, textContent=label).SerializeToString(),
                              style=style, top=top)
            rich.anchorIds.append(eid)
            return eid
        return add_element(1, rte.TextProperty(content=node[1]).SerializeToString(), top=top)

    def wrap_paragraph(nodes, top=True):
        child_ids = [emit_inline(node, top=False) for node in (nodes or [("text", "")])]
        return add_element(3, rte.ParagraphProperty().SerializeToString(), child_ids=child_ids, top=top)

    return rich, rte, used_tags, add_element, emit_inline, wrap_paragraph


def _populate_rich_text(req, blocks, inner_text, L, P, ids, as_post=False):
    rich, rte, used_tags, add_element, emit_inline, wrap_paragraph = _rich_text_emitters(req, L, ids, as_post=as_post)
    for idx, block in enumerate(blocks):
        if not as_post and idx > 0 and block[0] == "line" and blocks[idx - 1][0] == "line":
            add_element(1, rte.TextProperty(content="\n").SerializeToString(), top=True)
        kind = block[0]
        if kind == "banner_img":
            key, w, h = block[1], block[2], block[3]
            prop = rte.ImageProperty(
                token=key, originKey=key, originWidth=w, originHeight=h,
                width=w, height=h, imgCanPreview=True,
            ).SerializeToString()
            img_id = add_element(2, prop, top=False)
            rich.imageIds.append(img_id)
            add_element(3, rte.ParagraphProperty().SerializeToString(), child_ids=[img_id], top=True)
        elif kind == "markdown":
            eid = add_element(_MARKDOWN_TAG, rte.MarkdownProperty(content=block[1]).SerializeToString(), top=True)
            rich.markdownIds.append(eid)
        elif kind == "line":
            if as_post:
                wrap_paragraph(block[1], top=True)
            else:
                for node in block[1]:
                    emit_inline(node, top=True)
        elif kind == "quote":
            p_id = wrap_paragraph(block[1], top=False)
            add_element(29, rte.QuoteProperty().SerializeToString(), child_ids=[p_id], top=True)
        elif kind == "ul":
            li_ids = []
            for item in block[1]:
                p_id = wrap_paragraph(item, top=False)
                li_ids.append(add_element(28, rte.LIProperty().SerializeToString(), child_ids=[p_id], top=False))
            add_element(26, rte.ULProperty(type=0).SerializeToString(), child_ids=li_ids, top=True)
        elif kind == "ol":
            start, items = block[1], block[2]
            li_ids = []
            for item in items:
                p_id = wrap_paragraph(item, top=False)
                li_ids.append(add_element(28, rte.LIProperty().SerializeToString(), child_ids=[p_id], top=False))
            add_element(27, rte.OLProperty(type=0, start=start).SerializeToString(), child_ids=li_ids, top=True)
    rich.innerText = inner_text
    return used_tags


def _populate_markdown_rich_text(req, text, mentions, inner_text, L, ids):
    """Populate POST type=2 with native MARKDOWN(49), mixing P(3)+AT(5) only on explicit mention lines."""
    normalized = text.replace("\r\n", "\n").replace("\r", "\n")
    targets = _validate_mentions(mentions) if mentions else []
    rich, rte, used_tags, add_element, _, wrap_paragraph = _rich_text_emitters(req, L, ids, as_post=True)

    def emit_markdown(md_text):
        eid = add_element(_MARKDOWN_TAG, rte.MarkdownProperty(content=md_text).SerializeToString(), top=True)
        rich.markdownIds.append(eid)
        return eid

    if not targets:
        emit_markdown(normalized)
        rich.innerText = inner_text or normalized
        return used_tags

    mention_re, _, parse_inline = _make_inline_parser(targets)
    lines = normalized.split("\n")
    md_lines = []
    prev_p_id = None

    def flush_separator_for_p():
        nonlocal md_lines, prev_p_id
        if any(md_lines):
            emit_markdown("\n".join(md_lines))
            prev_p_id = None
        elif prev_p_id is not None:
            nl_id = add_element(1, rte.TextProperty(content="\n" * (len(md_lines) + 1)).SerializeToString(), top=False)
            rich.elements.dictionary[prev_p_id].childIds.append(nl_id)
        md_lines = []

    def emit_p(nodes):
        nonlocal prev_p_id
        flush_separator_for_p()
        prev_p_id = wrap_paragraph(nodes, top=True)

    def render_mention_line(line):
        hm = _HEADING_RE.match(line)
        if hm:
            return parse_inline(hm.group(1), default_style="bold")
        qm = _QUOTE_RE.match(line)
        if qm:
            return [("text", "> ")] + parse_inline(qm.group(1))
        if not _HR_RE.match(line):
            um = _UL_RE.match(line)
            if um:
                indent = line[:len(line) - len(line.lstrip(" \t"))]
                return [("text", indent + "• ")] + parse_inline(um.group(1))
            om = _OL_RE.match(line)
            if om:
                indent = line[:len(line) - len(line.lstrip(" \t"))]
                return [("text", "%s%s. " % (indent, om.group(1)))] + parse_inline(om.group(2))
        return parse_inline(line)

    i, n = 0, len(lines)
    while i < n:
        line = lines[i]
        fence = _is_fence_open(line)
        if fence:
            marker, _ = fence
            j = i + 1
            while j < n and not _is_fence_close(lines[j], marker):
                j += 1
            if j < n:
                md_lines.extend(lines[i:j + 1])
                i = j + 1
                continue
        if _is_table_start(lines, i):
            j = i + 2
            while j < n and _split_table_row(lines[j]) is not None:
                j += 1
            if any(_line_has_mention(lines[k], mention_re) for k in range(i, j) if k != i + 1):
                headers = [parse_inline(cell, default_style="bold") for cell in _split_table_row(lines[i])]
                emit_p(_join_cell_nodes(headers, lambda nodes: nodes))
                for k in range(i + 2, j):
                    row_cells = [parse_inline(cell) for cell in _split_table_row(lines[k])]
                    emit_p(_join_cell_nodes(row_cells, lambda nodes: nodes))
            else:
                md_lines.extend(lines[i:j])
            i = j
            continue
        if _line_has_mention(line, mention_re):
            emit_p(render_mention_line(line))
        else:
            md_lines.append(line)
        i += 1

    if any(md_lines):
        emit_markdown("\n".join(md_lines))
    elif prev_p_id is not None and md_lines:
        nl_id = add_element(1, rte.TextProperty(content="\n" * len(md_lines)).SerializeToString(), top=False)
        rich.elements.dictionary[prev_p_id].childIds.append(nl_id)

    rich.innerText = inner_text or normalized
    return used_tags

