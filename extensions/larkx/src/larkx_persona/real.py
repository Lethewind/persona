"""The backend on LarkAgentX. LarkAgentX has no license, so the package does not carry its code: on first start it is
downloaded from GitHub at the commit in upstream.json and checked file by file, and its dependencies are installed from
the hash-locked requirements.txt. Nothing here imports it at the top: the handshake must not wait for either."""
import asyncio
import copy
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
import threading
import time
import urllib.parse
import urllib.request
import zlib
from collections.abc import Mapping, Sequence
from pathlib import Path

from .emoji import text as _emoji_text
from .mention_marks import has_marks, mark, mark_tags, mark_unknown

UPSTREAM = os.path.join(os.path.dirname(os.path.abspath(__file__)), "upstream.json")
FETCH_SECONDS = 120
ARCHIVE_MOST = 64 << 20
PIP_SECONDS = 300
PYPI_INDEX = "https://pypi.org/simple"
# A connection that lasted this long was fine: the next failure starts the backoff over.
STEADY_SECONDS = 60
BACKOFF_MOST = 60
# Frames read and ACKed but waiting for the single ordered processing consumer.
WS_PACKET_QUEUE = 256
_QUEUE_END = object()
EMOJI_CACHE_SECONDS = 3600
EMOJI_CATALOGUE_MOST = 500
EMOJI_GROUPS_MOST = 30
EMOJI_GROUP_KEYS_MOST = 200
EMOJI_LABEL_MOST = 80
QUICK_REACTIONS_MOST = 12
EMOJI_KEY = re.compile(r"[a-zA-Z0-9_+-]{1,64}")

# The long connection's frames that say who reacted to what: reactions.PushReactions (a message's reactions as they are
# now) and reactions.PushReactionStatus (one user's reaction put on or taken off).
PUSH_REACTIONS = 27
PUSH_REACTION_STATUS = 137


def owner_reaction_keys(types):
    """The signed-in user's own reaction keys."""
    return [str(t) for t in types or [] if t]


def reaction_seconds(value):
    """A reaction's time in seconds, whatever unit the field carries (nanoUpdateTime and the misspelt udpateTimes differ);
    0 when there is none, or something that is not a whole number."""
    if isinstance(value, str) and re.fullmatch(r"[0-9]{1,20}", value):
        value = int(value)
    if type(value) is not int or value <= 0:
        return 0.0
    for floor, unit in ((10 ** 17, 1e9), (10 ** 14, 1e6), (10 ** 11, 1e3)):
        if value >= floor:
            return value / unit
    return float(value)


def _wire_id(value):
    """An id exactly as Feishu writes it, a non-empty string that is not "0"; "" for anything else. Nothing is converted:
    a number or a flag that would read like the user's id is not the user."""
    return value if isinstance(value, str) and value and value != "0" and value == value.strip() else ""


def _wire_items(value):
    """The entries of a repeated field, pushed (protobuf) or pulled (a list); none when it is something else."""
    return list(value) if isinstance(value, Sequence) and not isinstance(value, (str, bytes)) else []


def _wire_users(value):
    """The users of a reaction; none at all when one of them is not an id, since the list then cannot be trusted."""
    users = _wire_items(value)
    return set(users) if all(_wire_id(u) for u in users) else set()


def _reaction_event(message, key, at, user):
    message = _wire_id(message)
    if not message or not isinstance(key, str) or not EMOJI_KEY.fullmatch(key):
        return None
    return {"message": message, "key": key, "at": reaction_seconds(at), "user": user}


def _own_time(times, me):
    """User me's entry in a per-user time map, a protobuf map (pushed) or a dict (pulled). Never somebody else's."""
    return times[me] if isinstance(times, Mapping) and me in times else 0


def own_reaction_events(message_reactions, me):
    """The reactions user me has on now in MessageReaction items, as {message, key, at, user}. Everybody else's are left out
    here already; at is 0 when Feishu did not say when this user reacted."""
    out, me = [], _wire_id(me)
    for item in _wire_items(message_reactions) if me else ():
        for reaction in _wire_items(_proto_value(item, "reactions", None)):
            if not any(me in _wire_users(_proto_value(reaction, field, None)) for field in ("userIds", "chatterIds")):
                continue
            at = (_own_time(_proto_value(reaction, "nanoUpdateTimes", None), me)
                  or _own_time(_proto_value(reaction, "udpateTimes", None), me))
            event = _reaction_event(_proto_value(item, "messageId", ""), _proto_value(reaction, "type", ""), at, me)
            if event:
                out.append(event)
    return out


def own_reaction_status_events(push, me):
    """The reactions a PushReactionStatus says user me just put on, without those the same push takes off again."""
    statuses = _wire_items(_proto_value(push, "userReactionStatus", None))
    with_users = _proto_value(push, "reactionStatusWithUsers", None)
    if with_users is not None:
        statuses.append(_proto_value(with_users, "reactionStatus", None))
    out, me = {}, _wire_id(me)
    for status in statuses:
        if status is None or not me or _proto_value(status, "userId", "") != me:
            continue
        event = _reaction_event(_proto_value(status, "messageId", ""), _proto_value(status, "reactionType", ""),
                                _proto_value(status, "nanoUpdateTime", 0), me)
        if event is None:
            continue
        if _proto_value(status, "isCancelled", False) is False:
            out[(event["message"], event["key"])] = event
        else:
            out.pop((event["message"], event["key"]), None)
    return list(out.values())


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


def _linked(rich, always=False, marked=False):
    """rich_text's text and the AT elements' spans in that same text ({id, start, end, label}, as _mentions gives them
    for LarkAgentX's text), or None without a link, named emotion or native markdown. POST always rebuilds to retain childIds order.
    With marked, mentions are marks (mention_marks) and not their labels."""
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
        if not prop and tag != _EMOTION and not (marked and tag == _AT):
            continue
        piece, user_id = None, ""
        if tag in _TEXT_TAGS:
            piece = _string(prop, 1) + ("\n" if tag == _PARAGRAPH else "")
        elif tag == _AT:
            if prop:
                user_id, piece = _string(prop, 1), _string(prop, 2) or None  # AtProperty.userId, .content
            if marked:
                piece = mark(user_id) if user_id else mark_unknown()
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
            piece = mark_at_tags(piece) if marked else piece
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


def _markdown(rich, marked=False):
    """A safe Markdown display form of LarkAgentX's decoded richText, or None when it cannot be rebuilt.

    The plain normalized text remains authoritative for mentions and /agent. This tree walk retains child
    order and list nesting; unknown containers still render their children instead of discarding readable text. With
    marked, mentions are marks (mention_marks) and not their labels.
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
            own = _string(prop, 1) if prop else ""
            if own or not children:
                return _inline_code(own) + render_children()
            code_parts = []
            for child in children:
                if child in seen or child not in dictionary:
                    continue
                target = dictionary[child]
                if isinstance(target, dict) and target.get("tag") == 1 and not target.get("childIds"):
                    seen.add(child)
                    code_parts.append(_string(target.get("property"), 1))
                else:
                    code_parts.append(render(child, depth))
            return _inline_code("".join(code_parts))
        if tag in (31, _POST_CODE_BLOCK_V2):
            if tag == 31:
                code = _string(prop, 2) or _string(prop, 1)
            else:
                try:
                    code, _ = _post_code_block_v2(prop)
                except ValueError:
                    code = ""
            if not code:
                return render_children()
            # A fence is only a fence at the start of a line, including when the preceding element was plain text.
            return "\n" + _code_block(code) + "\n\n" + render_children()
        if tag == 32:  # HR
            return "---\n\n" + render_children()
        if tag == _MARKDOWN_TAG:
            own = _string(prop, 1) if prop else ""
            body = _sanitize_markdown(mark_at_tags(own) if marked else own) + render_children()
            return body.rstrip("\n") + "\n\n" if body else ""

        if tag == _ANCHOR:
            own = _safe_markdown_link(_string(prop, 1), _string(prop, 2) or _string(prop, 3)) if prop else ""
        elif tag == _EMOTION:
            own = _escape_markdown(_emotion(prop))
        elif tag == 17:  # LINK carries its label in child text nodes.
            if children and all(isinstance(dictionary.get(child), dict) and dictionary[child].get("tag") == 1
                                and not dictionary[child].get("childIds") for child in children):
                label = "".join(_string(dictionary[child].get("property"), 1) for child in children if child not in seen)
                seen.update(children)
                return _safe_markdown_link(_string(prop, 1), label)
            own = _safe_markdown_link(_string(prop, 1)) if prop else ""
        elif tag in (_POST_MENTION, _POST_AT_USER_GROUP, _POST_TIME):
            own = _escape_markdown(_string(prop, 2))
        elif tag == _AT:
            own = _escape_markdown(_string(prop, 2)) if prop else ""
            if marked:
                account = _string(prop, 1) if prop else ""
                own = mark(account) if account else mark_unknown()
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
        if previous_tag in (_PARAGRAPH, 29) and tag == _MARKDOWN_TAG and piece.startswith("\n"):
            piece = piece[1:]
        pieces.append(piece)
        previous_tag = tag
    out = "".join(pieces).rstrip()
    return out or None


def _marked(rich):
    """The text and Markdown of a message with each real mention as a mark, or None when it has none. An <at> tag is one
    only in native Markdown: anywhere else Feishu shows the tag as it was typed."""
    try:
        elements = [v for v in rich["elements"]["dictionary"].values() if isinstance(v, dict)]
    except (AttributeError, KeyError, TypeError, IndexError):
        return None
    if not any(v.get("tag") == _AT or v.get("tag") == _MARKDOWN_TAG and v.get("property")
               and "<at" in _string(v["property"], 1).lower() for v in elements):
        return None
    linked = _linked(rich, always=True, marked=True)
    return [linked[0] if linked else "", _markdown(rich, marked=True) or ""]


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


# Persona Messages Part limits (schema/extension/messaging.schema.json); over-limit rich text keeps the plain text.
_POST_PART_MOST = 400
_POST_TEXT_MOST = 20000
_POST_DEPTH_MOST = 32
_POST_LIST_LEVEL_MOST = 8
_POST_MARK_ORDER = ("bold", "italic", "underline", "strike", "code")
_POST_BLOCKS = ("paragraph", "heading1", "heading2", "heading3", "quote", "code", "list_item")
_POST_CODE_LANGUAGES = {
    0: "js", 1: "apache", 2: "bash", 3: "cs", 4: "cpp", 5: "coffee", 6: "html", 7: "xml", 8: "http",
    9: "json", 10: "java", 11: "makefile", 12: "markdown", 13: "nginx", 14: "objc", 15: "php", 16: "perl",
    17: "python", 18: "ruby", 19: "sql", 20: "shell", 21: "go", 22: "scss", 23: "lua", 24: "django", 25: "kotlin",
}


# Current rich text tags whose content lives in property fields: TIME, MENTION, CODE_BLOCK_V2, MY_AI_TOOL, AT_USER_GROUP.
_POST_TIME = 16
_POST_MENTION = 36
_POST_CODE_BLOCK_V2 = 37
_POST_MY_AI_TOOL = 38
_POST_AT_USER_GROUP = 47
# CodeBlockV2Property.Language enum (0..68) to portable code language identifiers; 0 is plain text with no language.
_POST_CODE_V2_LANGUAGES = {
    0: "", 1: "abap", 2: "ada", 3: "apache", 4: "apex", 5: "assembly", 6: "bash", 7: "cs",
    8: "cpp", 9: "c", 10: "cmake", 11: "cobol", 12: "css", 13: "coffee", 14: "d", 15: "dart",
    16: "delphi", 17: "diff", 18: "django", 19: "dockerfile", 20: "erlang", 21: "fortran", 22: "gherkin",
    23: "go", 24: "graphql", 25: "groovy", 26: "html", 27: "htmlbars", 28: "http", 29: "haskell",
    30: "json", 31: "java", 32: "javascript", 33: "julia", 34: "kotlin", 35: "latex", 36: "lisp",
    37: "lua", 38: "matlab", 39: "makefile", 40: "markdown", 41: "nginx", 42: "objc",
    43: "glsl", 44: "php", 45: "perl", 46: "powershell", 47: "prolog", 48: "properties",
    49: "protobuf", 50: "python", 51: "r", 52: "ruby", 53: "rust", 54: "sas", 55: "scss",
    56: "sql", 57: "scala", 58: "scheme", 59: "shell", 60: "solidity", 61: "swift", 62: "toml",
    63: "thrift", 64: "typescript", 65: "vbscript", 66: "vb", 67: "xml", 68: "yaml",
}
_POST_V2_MOST = 10000


def _rich_order_keys(rich, dictionary):
    """Element keys in display order, like _ordered: top-level ids and their children first, then the rest."""
    ids = rich.get("elementIds")
    ids = [key for key in ids if isinstance(key, str)] if isinstance(ids, list) else []
    out, seen = [], set()

    def add(key):
        if key in seen or key not in dictionary:
            return
        seen.add(key)
        out.append(key)
        element = dictionary[key]
        children = element.get("childIds") if isinstance(element, dict) else []
        if isinstance(children, list):
            for child in children:
                if isinstance(child, str):
                    add(child)

    for key in ids:
        add(key)
    rest = [key for key in dictionary if key not in seen]
    if not ids:
        try:
            rest.sort(key=int)
        except (TypeError, ValueError):
            pass
    for key in rest:
        add(key)
    return out


def _post_fields(raw):
    """A rich text element's property as protobuf wire fields (varints and length-delimited bytes), {} when unreadable."""
    if not isinstance(raw, (bytes, bytearray, memoryview)):
        return {}
    data = bytes(raw)
    out, i, n = {}, 0, len(data)

    def varint():
        nonlocal i
        value = shift = 0
        while i < n and shift < 70:
            byte = data[i]
            i += 1
            value |= (byte & 0x7F) << shift
            if not byte & 0x80:
                return value
            shift += 7
        raise ValueError("bad varint")

    try:
        while i < n:
            key = varint()
            number, wire = key >> 3, key & 7
            if wire == 0:
                out.setdefault(number, []).append(varint())
            elif wire == 1:
                if i + 8 > n:
                    break
                i += 8
            elif wire == 2:
                size = varint()
                if size < 0 or i + size > n:
                    break
                out.setdefault(number, []).append(data[i:i + size])
                i += size
            elif wire == 5:
                if i + 4 > n:
                    break
                i += 4
            else:
                break
    except ValueError:
        pass
    return out


def _post_last(fields, number, kind):
    for value in reversed(fields.get(number) or ()):
        if kind is int:
            if isinstance(value, int) and not isinstance(value, bool):
                return value
        elif isinstance(value, (bytes, bytearray, memoryview)):
            return bytes(value).decode("utf-8", "replace")
    return None


def _post_str(fields, number):
    return _post_last(fields, number, bytes) or ""


def _post_int(fields, number, default=0):
    value = _post_last(fields, number, int)
    return default if value is None else value


def _post_image(prop):
    """An inline ImageProperty's key and dimensions: token/originKey/middleKey/thumbKey 2/4/5/6, origin size 7/8."""
    fields = _post_fields(prop)
    key = ""
    for number in (2, 4, 5, 6):
        key = _post_str(fields, number)
        if key:
            break
    return key, _post_int(fields, 7), _post_int(fields, 8)


def _post_code_block_v2(prop):
    """A CodeBlockV2Property's text and language: language enum 1, repeated LineContent 2 (contents 1, content 1)."""
    fields = _post_fields(prop)
    raw_language = _post_last(fields, 1, int)
    language = _POST_CODE_V2_LANGUAGES.get(raw_language, "") if raw_language is not None else ""
    lines = fields.get(2) or ()
    if len(lines) > _POST_V2_MOST:
        raise ValueError("too many code lines")
    out = []
    for line in lines:
        line_fields = _post_fields(line)
        contents = line_fields.get(1) or ()
        if len(contents) > _POST_V2_MOST:
            raise ValueError("too many code spans")
        out.append("".join(_post_str(_post_fields(content), 1) for content in contents))
    return "\n".join(out), language


def _post_my_ai_tool(fields):
    return " ".join(piece for piece in (_post_str(fields, 5), _post_str(fields, 6)) if piece)


def _post_has_content(fields):
    """True when an element property carries data an unknown tag could lose instead of just structure."""
    for values in (fields or {}).values():
        for value in values:
            if isinstance(value, (bytes, bytearray, memoryview)):
                if len(value):
                    return True
            elif isinstance(value, int) and not isinstance(value, bool) and value:
                return True
    return False


def _post_marks(tag, style):
    marks = set()
    if tag == 7:
        marks.add("bold")
    elif tag == 8:
        marks.add("italic")
    elif tag == 9:
        marks.add("underline")
    elif tag == 30:
        marks.add("code")
    if isinstance(style, dict):
        weight = str(style.get("fontWeight") or "").strip().lower()
        if weight in ("bold", "bolder", "600", "700", "800", "900"):
            marks.add("bold")
        slant = str(style.get("fontStyle") or "").strip().lower()
        if slant in ("italic", "oblique"):
            marks.add("italic")
        decoration = str(style.get("textDecoration") or "").strip().lower().replace("-", "").replace(" ", "")
        if "linethrough" in decoration:
            marks.add("strike")
        if "underline" in decoration:
            marks.add("underline")
        background = str(style.get("backgroundColor") or "").strip().lower()
        color = str(style.get("color") or "").strip().lower()
        if background == "#eff0f1" and color == "#1f2329":
            marks.add("code")
    return frozenset(marks)


def post_parts(rich, title=None):
    """Structured Persona Message Parts for a Feishu POST rich text, or [] when it cannot be read safely.

    Pure and defensive: malformed trees, unsupported values and output over the Part limits yield [] so the timeline
    keeps today's plain-text parts. Inline images keep _inline_images' order as an internal media_index placeholder,
    which messaging.message turns into messages/<id>/media/<index>.
    """
    try:
        return _post_parts(rich, title)
    except Exception:
        return []


def _post_parts(rich, title):
    if not isinstance(rich, dict):
        return []
    elements = rich.get("elements")
    dictionary = elements.get("dictionary") if isinstance(elements, dict) else None
    if not isinstance(dictionary, dict):
        return []
    order = _rich_order_keys(rich, dictionary)
    media_index = {}
    for key in order:
        element = dictionary.get(key)
        if isinstance(element, dict) and element.get("tag") == 2:
            image_key, _, _ = _post_image(element.get("property"))
            if image_key:
                media_index[key] = len(media_index)

    parts, seen = [], set()
    total_chars, block_seq, top_ctx = 0, 0, [None]

    class Limit(Exception):
        pass

    def bump(chars):
        nonlocal total_chars
        total_chars += chars
        if total_chars > _POST_TEXT_MOST:
            raise Limit()

    def make_ctx(block, list_info=None):
        nonlocal block_seq
        block_seq += 1
        ctx = {"block": block, "block_id": str(block_seq)}
        if list_info is not None:
            ctx["list"] = dict(list_info)
        return ctx

    def ensure_top():
        if top_ctx[0] is None:
            top_ctx[0] = make_ctx("paragraph")
        return top_ctx[0]

    def reset_top():
        top_ctx[0] = None

    def context_fields(ctx):
        out = {}
        if ctx:
            if ctx.get("block") in _POST_BLOCKS:
                out["block"] = ctx["block"]
            if ctx.get("block_id"):
                out["block_id"] = ctx["block_id"]
            if ctx.get("list"):
                out["list"] = ctx["list"]
        return out

    def add_part(part):
        if len(parts) >= _POST_PART_MOST:
            raise Limit()
        parts.append(part)

    def add_text(value, ctx, marks):
        if not value:
            return
        if ctx is None:
            ctx = ensure_top()
        marks = tuple(mark for mark in _POST_MARK_ORDER if mark in marks)
        fields = context_fields(ctx)
        if parts and parts[-1].get("kind") == "text":
            previous = parts[-1]
            if (tuple(previous.get("marks") or ()) == marks and "url" not in previous
                    and previous.get("block") == fields.get("block")
                    and previous.get("block_id") == fields.get("block_id")
                    and previous.get("list") == fields.get("list")):
                bump(len(value))
                previous["text"] += value
                return
        bump(len(value))
        part = {"kind": "text", "text": value}
        if marks:
            part["marks"] = list(marks)
        part.update(fields)
        add_part(part)

    def add_code(value, language):
        if not value:
            return
        bump(len(value))
        part = {"kind": "code", "text": value}
        if language and len(language) <= 40:
            part["language"] = language
        add_part(part)

    def add_mention(label, ctx, user_id="", is_all=False):
        label = (label or ("@all" if is_all else "[@]"))[:200]
        if ctx is None:
            ctx = ensure_top()
        bump(len(label))
        part = {"kind": "mention", "text": label}
        if is_all:
            part["all"] = True
        elif user_id and len(user_id) <= 200:
            part["user_id"] = user_id
        part.update(context_fields(ctx))
        add_part(part)

    def add_link(label, url, ctx):
        if not label:
            label = url
        if not label:
            return
        if url and _safe_http_url(url) and len(url) <= 2000 and len(label) <= 2000:
            if ctx is None:
                ctx = ensure_top()
            bump(len(label))
            part = {"kind": "link", "text": label, "url": url}
            part.update(context_fields(ctx))
            add_part(part)
        else:
            add_text(label, ctx, frozenset())

    def consume(children, depth):
        if depth > _POST_DEPTH_MOST:
            raise Limit()
        for child in children:
            if child in seen:
                continue
            seen.add(child)
            element = dictionary.get(child)
            if isinstance(element, dict):
                kids = element.get("childIds")
                if isinstance(kids, list):
                    consume([kid for kid in kids if isinstance(kid, str)], depth + 1)

    def children_label(children, depth):
        if depth > _POST_DEPTH_MOST:
            raise Limit()
        pieces = []
        for child in children:
            if child in seen:
                continue
            seen.add(child)
            element = dictionary.get(child)
            if not isinstance(element, dict):
                continue
            tag = element.get("tag", 1)
            if not isinstance(tag, int) or isinstance(tag, bool):
                raise Limit()
            raw_prop = element.get("property")
            fields = _post_fields(raw_prop)
            kids = element.get("childIds")
            kids = [kid for kid in kids if isinstance(kid, str)] if isinstance(kids, list) else []
            if tag in (1, 3, 7, 8, 9, 17, 30):
                pieces.append(_post_str(fields, 1))
            elif tag == _AT:
                pieces.append(_post_str(fields, 2) or "[@]")
            elif tag == _EMOTION:
                key = _post_str(fields, 1)
                pieces.append(_emoji_text(key) if re.fullmatch(r"[a-zA-Z0-9_+-]{1,64}", key) else "[表情]")
            elif tag == _POST_MENTION:
                pieces.append(_post_str(fields, 2))
            elif tag == _POST_AT_USER_GROUP:
                pieces.append(_post_str(fields, 2) or "[@]")
            elif tag == _POST_CODE_BLOCK_V2:
                pieces.append(_post_code_block_v2(raw_prop)[0])
            elif tag == _POST_MY_AI_TOOL:
                pieces.append(_post_my_ai_tool(fields))
            elif tag == _POST_TIME:
                pieces.append(_post_str(fields, 2))
            elif tag in _PLACEHOLDERS:
                pieces.append(_PLACEHOLDERS[tag])
            elif _post_has_content(fields) or (not fields and isinstance(raw_prop, (bytes, bytearray, memoryview)) and bool(raw_prop)):
                raise Limit()  # an unknown element's content would be dropped: use the plain fallback
            if kids:
                pieces.append(children_label(kids, depth + 1))
        return "".join(pieces)

    def walk(key, ctx, marks, depth, quote=False):
        if depth > _POST_DEPTH_MOST:
            raise Limit()
        if key in seen or key not in dictionary:
            return
        seen.add(key)
        element = dictionary.get(key)
        if not isinstance(element, dict):
            return
        tag = element.get("tag", 1)
        if not isinstance(tag, int) or isinstance(tag, bool):
            raise Limit()
        fields = _post_fields(element.get("property"))
        style = element.get("style") if isinstance(element.get("style"), dict) else {}
        children = element.get("childIds")
        children = [child for child in children if isinstance(child, str)] if isinstance(children, list) else []
        combined = marks | _post_marks(tag, style)

        if tag in (_LIST, _ORDERED_LIST):
            reset_top()
            ordered = tag == _ORDERED_LIST
            level = int(ctx["list"].get("level") or 0) + 1 if ctx and isinstance(ctx.get("list"), dict) else 0
            if level > _POST_LIST_LEVEL_MOST:
                raise Limit()
            start = _post_int(fields, 2, 1) if ordered else None
            list_info = {"ordered": ordered, "level": level}
            if ordered and start is not None and start >= 0 and start != 1:
                list_info["start"] = start
            preceding_item = None
            for child in children:
                child_el = dictionary.get(child)
                if isinstance(child_el, dict) and child_el.get("tag") == _LIST_ITEM:
                    if child in seen:
                        continue
                    seen.add(child)
                    item_ctx = make_ctx("list_item", list_info)
                    item_fields = _post_fields(child_el.get("property"))
                    item_style = child_el.get("style") if isinstance(child_el.get("style"), dict) else {}
                    item_marks = marks | _post_marks(_LIST_ITEM, item_style)
                    own = _post_str(item_fields, 1)
                    if own:
                        add_text(own, item_ctx, item_marks)
                    item_children = child_el.get("childIds")
                    item_children = ([kid for kid in item_children if isinstance(kid, str)]
                                     if isinstance(item_children, list) else [])
                    for grandchild in item_children:
                        walk(grandchild, item_ctx, item_marks, depth + 1)
                    preceding_item = (item_ctx, item_marks)
                elif (preceding_item is not None and isinstance(child_el, dict)
                      and child_el.get("tag") in (_LIST, _ORDERED_LIST)):
                    # Feishu may nest a sub-list as a sibling of the item (OL > LI, OL, LI): keep it under that item.
                    walk(child, preceding_item[0], preceding_item[1], depth + 1)
                else:
                    preceding_item = None
                    walk(child, ctx, marks, depth + 1)
            return
        if tag == _LIST_ITEM:
            target = ctx if ctx and ctx.get("block") == "list_item" else make_ctx("paragraph")
            own = _post_str(fields, 1)
            if own:
                add_text(own, target, combined)
            for child in children:
                walk(child, target, combined, depth + 1)
            return
        if tag == _PARAGRAPH:
            if quote:
                reset_top()
                target = make_ctx("quote")
            elif ctx and ctx.get("block") == "list_item":
                target = ctx
                # A list item can hold several paragraphs; keep their boundary inside the same item.
                if target.get("paragraph"):
                    add_text("\n", target, frozenset())
                target["paragraph"] = True
            else:
                reset_top()
                target = make_ctx("paragraph")
            own = _post_str(fields, 1)
            if own:
                add_text(own, target, combined)
            for child in children:
                walk(child, target, combined, depth + 1)
            return
        if tag in (23, 24, 25):
            reset_top()
            target = make_ctx("heading%d" % (tag - 22))
            own = _post_str(fields, 1)
            if own:
                add_text(own, target, combined)
            for child in children:
                walk(child, target, combined, depth + 1)
            return
        if tag == 29:  # quote
            reset_top()
            quote_ctx = None
            own = _post_str(fields, 1)
            if own:
                quote_ctx = make_ctx("quote")
                add_text(own, quote_ctx, combined)
            for child in children:
                child_el = dictionary.get(child)
                child_tag = child_el.get("tag") if isinstance(child_el, dict) else None
                if child_tag == _PARAGRAPH:
                    walk(child, None, combined, depth + 1, quote=True)
                elif child_tag == _MARKDOWN_TAG:
                    walk(child, None, combined, depth + 1, quote=True)
                elif child_tag in (23, 24, 25, _LIST, _ORDERED_LIST, 29, 31, 32):
                    walk(child, None, combined, depth + 1)
                else:
                    if quote_ctx is None:
                        quote_ctx = make_ctx("quote")
                    walk(child, quote_ctx, combined, depth + 1)
            return
        if tag == 31:  # code block: CodeBlockProperty.language (1) and content (2); older shapes put text in 1
            reset_top()
            content = _post_str(fields, 2)
            raw_language = _post_last(fields, 1, int)
            if content:
                language = (_POST_CODE_LANGUAGES.get(raw_language, "") if raw_language is not None
                            else _post_str(fields, 1))
            else:
                content, language = _post_str(fields, 1), ""
            consume(children, depth + 1)
            if content:
                add_code(content, language)
            return
        if tag == _POST_CODE_BLOCK_V2:  # language enum (1) and repeated LineContent (2)
            raw_prop = element.get("property")
            content, language = _post_code_block_v2(raw_prop)
            if content:
                reset_top()
                consume(children, depth + 1)
                add_code(content, language)
            else:
                for child in children:
                    walk(child, ctx, combined, depth + 1)
            return
        if tag == _POST_MENTION:  # MentionProperty.content (2)
            content = _post_str(fields, 2)
            if content:
                add_mention(content, ctx)
                consume(children, depth + 1)
            else:
                for child in children:
                    walk(child, ctx, combined, depth + 1)
            return
        if tag == _POST_AT_USER_GROUP:  # AtUserGroupProperty.defaultGroupName (2)
            name = _post_str(fields, 2)
            if name or not children:
                add_mention(name, ctx)
                consume(children, depth + 1)
            else:
                for child in children:
                    walk(child, ctx, combined, depth + 1)
            return
        if tag == _POST_MY_AI_TOOL:  # MyAIToolProperty.name (5) / .text (6)
            label = _post_my_ai_tool(fields)
            if label:
                add_text(label, ctx, combined)
                consume(children, depth + 1)
            else:
                for child in children:
                    walk(child, ctx, combined, depth + 1)
            return
        if tag == _POST_TIME:  # TimeProperty.format (2)
            fmt = _post_str(fields, 2)
            if fmt:
                add_text(fmt, ctx, combined)
                consume(children, depth + 1)
            else:
                for child in children:
                    walk(child, ctx, combined, depth + 1)
            return
        if tag == 32:  # horizontal rule
            reset_top()
            consume(children, depth + 1)
            add_part({"kind": "divider"})
            return
        if tag == _MARKDOWN_TAG:
            reset_top()
            content = _post_str(fields, 1)
            consume(children, depth + 1)
            if content:
                target = ctx if ctx and ctx.get("block") == "list_item" else make_ctx("quote" if quote else "paragraph")
                add_text(content, target, combined)
            return
        if tag in (1, 7, 8, 9, 30):
            own = _post_str(fields, 1)
            if own:
                add_text(own, ctx, combined)
            for child in children:
                walk(child, ctx, combined, depth + 1)
            return
        if tag == _AT:
            user_id = _post_str(fields, 1).strip()
            content = _post_str(fields, 2)
            add_mention(content, ctx, user_id=user_id, is_all=user_id.lower() in ("all", "ou_all"))
            consume(children, depth + 1)
            return
        if tag == _ANCHOR:
            href = _post_str(fields, 1)
            label = (_post_str(fields, 2) or _post_str(fields, 3)).strip()
            if children and not (label or href):
                for child in children:
                    walk(child, ctx, combined, depth + 1)
                return
            consume(children, depth + 1)
            if label or href:
                add_link(label or href, href, ctx)
            return
        if tag == 17:  # LINK: LinkProperty.url (1), children carry the label
            url = _post_str(fields, 1)
            label = children_label(children, depth + 1) if children else ""
            if url or label:
                add_link(label or url, url, ctx)
            return
        if tag == _EMOTION:
            key = _post_str(fields, 1)
            if ctx is None:
                ctx = ensure_top()
            if re.fullmatch(r"[a-zA-Z0-9_+-]{1,64}", key):
                label = _emoji_text(key)
                bump(len(label))
                part = {"kind": "emoji", "key": key, "text": label[:100]}
                part.update(context_fields(ctx))
                add_part(part)
            else:
                add_text("[表情]", ctx, combined)
            consume(children, depth + 1)
            return
        if tag == 2:  # inline image
            image_key, width, height = _post_image(element.get("property"))
            consume(children, depth + 1)
            index = media_index.get(key)
            if image_key and index is not None:
                part = {"kind": "image", "media_index": index}
                if width > 0 and height > 0:
                    part["width"], part["height"] = width, height
                add_part(part)
            else:
                add_text("[图片]", ctx, combined)
            return
        if tag == 18:
            consume(children, depth + 1)
            add_text("[视频]", ctx, combined)
            return
        if tag == 22:
            if children:
                for child in children:
                    walk(child, ctx, combined, depth + 1)
            else:
                add_text("[文档]", ctx, combined)
            return
        if tag in (4, 13, 14, 15, 21):
            for child in children:
                walk(child, ctx, combined, depth + 1)
            return
        if children:
            if _post_has_content(fields):
                raise Limit()  # an unknown container's content would be dropped: use the plain fallback
            for child in children:
                walk(child, ctx, combined, depth + 1)
            return
        placeholder = _PLACEHOLDERS.get(tag)
        if placeholder:
            add_text(placeholder, ctx, combined)
            return
        raw_prop = element.get("property")
        if _post_has_content(fields) or (not fields and isinstance(raw_prop, (bytes, bytearray, memoryview)) and bool(raw_prop)):
            raise Limit()  # an unknown leaf's content would be dropped: use the plain fallback

    if isinstance(title, str) and title.strip():
        add_text(title, make_ctx("paragraph"), frozenset(("bold",)))
    for key in order:
        walk(key, None, frozenset(), 0)
    return parts


def _clean_id(value):
    s = str(value or "").strip()
    return "" if s == "0" else s


def _positive_int(value):
    if isinstance(value, bool):
        return 0
    try:
        number = int(value)
    except (TypeError, ValueError):
        return 0
    return number if number > 0 else 0


def _meta_text(value):
    return value.strip() if isinstance(value, str) else ""


def _video_cover(data):
    """A video message's cover picture: the best image variant Feishu carries."""
    image = data.get("image") if isinstance(data.get("image"), dict) else {}
    for name in ("cover", "origin", "thumbnail"):
        variant = image.get(name) if isinstance(image.get(name), dict) else {}
        if variant.get("key"):
            return variant
    if image.get("key") or image.get("imageKey"):
        return {"key": image.get("key") or image.get("imageKey"),
                "width": image.get("width"), "height": image.get("height")}
    return {}


def _media_entry(kind, name, data, key):
    """One inbound media entry: the resource key and the metadata Feishu provides, without empty fields."""
    out = {"kind": kind}
    if name is not None:
        out["name"] = _meta_text(name)
    if key:
        out["key"] = key
    for field, source in (("size", "size"), ("mime", "mime"), ("duration_ms", "duration")):
        if field == "mime":
            value = _meta_text(data.get(source))
        else:
            value = _positive_int(data.get(source))
        if value:
            out[field] = value
    if kind == "video":
        cover = _video_cover(data)
        if cover.get("key"):
            out["cover"] = cover["key"]
            width, height = _positive_int(cover.get("width")), _positive_int(cover.get("height"))
            if width and height:
                out["cover_width"], out["cover_height"] = width, height
    return out


def normalize(msg, extract_key):
    """A message of LarkAgentX's, live or from history, as the connector keeps it. Pure, for the tests."""
    msg_type = msg.get("msg_type") or 0
    name = msg.get("msg_type_name") or "UNKNOWN"
    data = msg.get("content_data") or {}
    key = extract_key(msg_type, data) if isinstance(data, dict) else ""
    text = msg.get("content") or ""
    if key and name in ("FILE", "AUDIO", "MEDIA") and isinstance(text, str):
        # LarkAgentX's summary of these messages ends with `key=<resource key>`; keep the key out of the text.
        text = re.sub(r",\s*key=%s(?=[)\s]|$)" % re.escape(key), "", text)
    if name == "CARD" and isinstance(data, dict):
        from .cards import summary
        text = summary(data, text, _markdown(data.get("richtext")))
    if name == "MERGE_FORWARD":
        from .forwards import render
        removed = any(msg.get(key) for key in ("is_removed", "recalled", "is_deleted", "deleted", "is_no_trace_removed"))
        text = "" if removed else render(data, normalize, extract_key)
    mentions = _mentions(data, text)
    post = name == "POST"
    rich = data.get("richText") if name in ("TEXT", "POST") and isinstance(data, dict) else None
    if post and not rich and isinstance(data, dict):
        rich = data.get("richTextWithMd")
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
    marked = _marked(rich)
    if marked and has_marks(text + (markdown or "")):
        marked = []  # Somebody wrote what only marks have: nothing here is certain.
    if markdown and post:
        head = "[富文本] %s" % data.get("title", "")
        markdown = (_escape_markdown(head) + "\n" + markdown).rstrip()
    media = _inline_images(rich) if post else []
    parts = post_parts(rich, data.get("title") if isinstance(data, dict) else None) if post else []
    if name in ("IMAGE", "STICKER") and key:
        media = [{"kind": name.lower(), "key": key}]
    elif name == "FILE":
        media = [_media_entry("file", data.get("name") or "", data, key)]
    elif name == "MEDIA":
        media = [_media_entry("video", data.get("name") or "", data, key)]
    elif name == "AUDIO":
        media = [_media_entry("voice", None, data, key)]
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
    out = {
        "id": msg_id, "chat": str(msg.get("chat_id") or ""),
        "chat_kind": "dm" if chat_type == 1 else "group",
        "position": position, "sender": str(msg.get("from_id") or ""), "sender_type": sender_type,
        "type": name, "text": text, "at": at or time.time(), "root": root,
        "parent": parent, "topic_id": topic_id, "in_topic": in_topic,
        "at_me": bool(msg.get("at_me")), "at_all": at_all,
        "recalled": bool(msg.get("is_removed") or msg.get("recalled")),
        "deleted": bool(msg.get("is_deleted") or msg.get("deleted") or msg.get("is_no_trace_removed")),
        "media": media, "mentions": mentions, "markdown": markdown or "", "parts": parts,
        "history_only": bool(msg.get("history_only")),
    }
    if marked is not None:
        out["marked"] = marked  # Only for read_back_fingerprints; it is not stored.
    if chat_type not in (1, 2, 3):
        out["chat_kind_unknown"] = True
    if not at:
        out["at_missing"] = True  # at is this computer's clock then, for sorting; it proves nothing about the message
    edit = (_positive_int(msg.get("edit_version")), _positive_int(msg.get("edit_time")))
    if any(edit):
        out["edit_mark"] = "%d:%d" % edit
    return out


def own_chat_ok(info, me, chat):
    """Whether a chat's info (chats.PullChatsByIdsRequest) proves that chat is a direct chat with nobody but the user me
    in it. Pure, for the tests. It fails closed: only positive evidence counts, about this very chat id, a direct chat
    whose memberCount is exactly 1 and whose ownerId is me (as the user's chat with themself reports both); a missing or
    unreadable id, count or owner is no evidence, and so is a userCount over 1."""
    if not isinstance(info, dict) or info.get("type") not in (1, "P2P") or not me:
        return False
    if not _wire_id(chat) or _wire_id(info.get("id")) != chat:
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


# Long-connection frames: Feishu compresses Frame.payload (payloadEncoding=gzip, or gzip magic with no encoding) and can
# send JSON control frames. Decompression is bounded so a small frame cannot expand without limit.
WS_FRAME_MOST = 16 << 20
WS_WARNING_WINDOW = 600
_GZIP_MAGIC = b"\x1f\x8b"


def _inflate_bounded(data, wbits, most=WS_FRAME_MOST):
    """Decompress one zlib/gzip stream, refusing output larger than most bytes."""
    if not isinstance(data, (bytes, bytearray, memoryview)):
        raise ValueError("ws frame payload is not bytes")
    decoder = zlib.decompressobj(wbits)
    out = decoder.decompress(bytes(data), most + 1)
    if len(out) > most:
        raise ValueError("ws frame payload exceeds limit")
    while decoder.unconsumed_tail and not decoder.eof:
        room = most + 1 - len(out)
        if room <= 0:
            raise ValueError("ws frame payload exceeds limit")
        chunk = decoder.decompress(decoder.unconsumed_tail, room)
        if not chunk:
            break
        out += chunk
        if len(out) > most:
            raise ValueError("ws frame payload exceeds limit")
    if not decoder.eof:
        raise ValueError("truncated compressed frame")
    rest = decoder.flush()
    if len(out) + len(rest) > most:
        raise ValueError("ws frame payload exceeds limit")
    return out + rest


def _decode_frame_payload(payload, encoding, *, payload_type="", most=None):
    """The Frame.payload bytes to parse, or None when the frame is JSON and must be skipped. Never returns the input
    for an unknown encoding: raising lets the caller count one bad frame without printing its bytes."""
    if most is None:
        most = WS_FRAME_MOST
    payload = bytes(payload or b"")
    if str(payload_type or "").strip().lower() == "json":
        return None
    enc = str(encoding or "").strip().lower()
    if enc == "json":
        return None
    if enc == "gzip":
        return _inflate_bounded(payload, 16 + zlib.MAX_WBITS, most)
    if enc == "":
        if payload[:2] == _GZIP_MAGIC:
            return _inflate_bounded(payload, 16 + zlib.MAX_WBITS, most)
        return payload
    if enc in ("deflate", "zlib"):
        return _inflate_bounded(payload, zlib.MAX_WBITS, most)
    if enc in ("identity", "pb"):
        return payload
    raise ValueError("unknown ws frame payload encoding")


def _proto_value(value, name, default=None):
    if isinstance(value, dict):
        return value.get(name, default)
    return getattr(value, name, default)


def _message_dict(value):
    """A wire Message (or an API dictionary) as the camelCase dictionary _decode_raw_message reads."""
    if isinstance(value, dict):
        return value
    if value is None:
        return {}
    out = {}
    for name in ("id", "type", "fromId", "fromType", "createTime", "createTimeMs", "content", "rootId",
                 "parentId", "chatId", "channelId", "cid", "position", "threadId", "isRemoved",
                 "isNoTraceRemoved", "isDeleted", "chatType", "editVersion", "editTimeMs"):
        if hasattr(value, name):
            out[name] = getattr(value, name)
    for name in ("atOutChatterIds", "atUserIdList"):
        if hasattr(value, name):
            out[name] = list(getattr(value, name) or [])
    return out


def _unique_ids(values):
    out, seen = [], set()
    for value in values or ():
        if value is None:
            continue
        text = str(value).strip()
        if not text or text in seen:
            continue
        seen.add(text)
        out.append(text)
    return out


def _packets_by_sid(response):
    packets = response.get("packets") if isinstance(response, dict) else getattr(response, "packets", None)
    if packets is None:
        return {}
    out = {}
    if hasattr(packets, "items"):
        for key, value in packets.items():
            out[str(key)] = value
            sid = str(_proto_value(value, "sid", "") or "")
            if sid and sid not in out:
                out[sid] = value
        return out
    if isinstance(packets, (list, tuple)):
        for index, value in enumerate(packets):
            sid = str(_proto_value(value, "sid", "") or index)
            out.setdefault(sid, value)
    return out


def _pulled_messages(response):
    raw = response.get("messages") if isinstance(response, dict) else getattr(response, "messages", None)
    if raw is None:
        return []
    items = []
    if hasattr(raw, "items"):
        for key, value in raw.items():
            v = _message_dict(value)
            if not v.get("id") and key not in (None, ""):
                v = dict(v, id=str(key))
            items.append(v)
        return items
    if isinstance(raw, (list, tuple)):
        for value in raw:
            if value is not None:
                items.append(_message_dict(value))
    return items


def _int_value(value):
    """A calendar timestamp or limit as an int; bools and non-numbers count as zero."""
    if isinstance(value, bool):
        return 0
    if isinstance(value, float):
        try:
            return int(value)
        except (OverflowError, ValueError):
            return 0
    try:
        return int(value)
    except (TypeError, ValueError, OverflowError):
        return 0


def _i18n_text(value):
    """Text from an I18nVal (defaultVal, or its first non-empty i18nVals value) or an I18nText (defaultText)."""
    if not isinstance(value, dict):
        return ""
    candidates = [value.get("defaultVal")]
    localized = value.get("i18nVals")
    if isinstance(localized, dict):
        candidates.extend(localized.values())
    candidates.append(value.get("defaultText"))
    for candidate in candidates:
        if isinstance(candidate, dict):
            candidate = candidate.get("defaultVal") or candidate.get("defaultText")
        if isinstance(candidate, str) and candidate.strip():
            return candidate.strip()
    return ""


def _install_deps(requirements, building):
    """Return only a fixed diagnostic on failure. Both pip output and process exceptions can contain private URLs."""
    timeout = "[PIP_TIMEOUT] pip 安装依赖超时，请检查 PyPI 连接和代理设置后重试。"
    # PyPI itself, whatever index the machine's pip config names: the manifest's network list has only PyPI's hosts,
    # and in the hub's sandbox (or behind its egress proxy) a mirror is refused. Every file is checked against the
    # hashes in requirements.txt, the dependencies' dependencies too.
    try:
        done = subprocess.run([sys.executable, "-m", "pip", "install", "--quiet", "--disable-pip-version-check", "--no-input",
                               "--index-url", PYPI_INDEX, "--require-hashes", "--target", building, "-r", requirements],
                              stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, timeout=PIP_SECONDS)
    except (subprocess.TimeoutExpired, TimeoutError):
        return timeout
    except (OSError, subprocess.SubprocessError):
        return "[PIP_START] 无法启动 pip，请检查 Python 的执行权限和 pip 是否已安装后重试。"
    if done.returncode == 0:
        return None

    stderr = (done.stderr or b"").lower()
    if re.search(rb"no module named ['\"]?pip\b", stderr):
        return "[PIP_MISSING] 当前 Python 缺少 pip，请用 ensurepip 或系统包管理器为该解释器安装 pip 后重试。"
    if any(word in stderr for word in (b"do not match the hashes", b"hash mismatch", b"hashmismatch",
                                       b"hash verification failed", b"require-hashes mode")):
        return "[PIP_HASH] 依赖哈希校验失败，请核对扩展包和下载来源，清理 pip 缓存后重试。"
    if b"timed out" in stderr or b"timeout" in stderr:
        return timeout
    if any(word in stderr for word in (b"proxy", b"connection", b"network", b"could not fetch url", b"ssl",
                                       b"certificate verify failed", b"name resolution", b"getaddrinfo", b"name or service not known")):
        return "[PIP_NETWORK] pip 无法访问 PyPI，请检查网络、代理和证书设置后重试。"
    return "[PIP_INSTALL] pip 安装依赖失败，请检查 pip 版本、Python 兼容性和数据目录写权限后重试。"


class _SessionClient:
    """LarkAgentX's client for one session. Every request first runs check, which raises once the session is over, so a
    question that takes several of them stops in between; a sign-in Feishu no longer accepts is Expired in all of them."""

    def __init__(self, client, check, expired):
        self._client, self._check, self._expired = client, check, expired

    def __getattr__(self, name):
        def ask(*args, **kwargs):
            self._check()
            try:
                return getattr(self._client, name)(*args, **kwargs)
            except Exception as error:
                if self._expired(error):
                    raise Expired("session expired") from error
                raise
        return ask

    def is_thread_chat(self, chat):
        """LarkAgentX's own takes every failure for an ordinary group. Here it shows, and only a mode that Feishu gave is
        kept, where LarkAgentX keeps it."""
        modes, chat = self._client._thread_chats, str(chat)
        if chat not in modes:
            from .feed import topic_mode
            info = self.get_chat_info(chat)
            mode = topic_mode(info) if info else None
            if mode is None:
                return False
            modes[chat] = mode
        return modes[chat]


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
        self._clock = time.monotonic
        self._ws_warning_start = None
        self._ws_warning_counts = {}
        self._emoji_lock = threading.Lock()
        self._emoji_cache = None
        self._emoji_cache_at = 0.0
        self._quick_cache = None
        self._quick_cache_at = 0.0
        self._emoji_account = None
        self._bound = False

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
        try:
            with open(requirements, "rb") as f:
                digest = hashlib.sha256(f.read()).hexdigest()[:12]
            deps = os.path.join(self._data_dir, "deps-py%d%d-%s" % (sys.version_info[0], sys.version_info[1], digest))
            if os.path.isdir(deps):
                return deps
            building = deps + ".new"
            if os.path.exists(building):
                shutil.rmtree(building)
            error = _install_deps(requirements, building)
            if not error:
                os.rename(building, deps)
                drop_others(self._data_dir, "deps-", deps)
                return deps
            shutil.rmtree(building, ignore_errors=True)
        except OSError:
            error = "[DEPS_IO] 无法读写依赖文件，请检查扩展包完整性、数据目录权限和磁盘空间后重试。"
        # Raise outside the handler so the original exception (including local paths) is not chained.
        raise RuntimeError(error)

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
        self._sync_emoji_account(self._account_id())
        if self._save is not None:
            self._save(self._credentials())

    def _account_id(self):
        auth = self._auth
        return str(auth.user_id) if auth is not None else None

    def _clear_emoji_caches(self):
        """Forget the signed-out account's emoji labels and MRU."""
        with self._emoji_lock:
            self._emoji_cache = None
            self._emoji_cache_at = 0.0
            self._quick_cache = None
            self._quick_cache_at = 0.0
            self._emoji_account = None

    def _sync_emoji_account(self, account):
        """Keep the emoji caches only for the account they were learned from."""
        with self._emoji_lock:
            if self._emoji_account != account:
                self._emoji_cache = None
                self._emoji_cache_at = 0.0
                self._quick_cache = None
                self._quick_cache_at = 0.0
                self._emoji_account = account

    def bound(self, check):
        """This backend for what the session it has now still wants to know: a later sign-in changes neither its client nor
        its account, and check runs before every request (_SessionClient)."""
        backend = copy.copy(self)
        backend._client, backend._bound = _SessionClient(self._client, check, self._auth_expired), True
        return backend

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
        self._sync_emoji_account(user)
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
        self._clear_emoji_caches()

    def listen(self, on_message, on_link, stop, on_reaction=None):
        """Holds the long connection until stop, reconnecting with a growing wait. on_reaction, when given, gets each
        reaction of the signed-in user the connection pushes; without it reaction frames are skipped undecoded."""
        wait = 1
        reacted = None
        if on_reaction is not None:
            async def reacted(event):
                await asyncio.to_thread(on_reaction, event)

        async def received(message):
            await asyncio.to_thread(on_message, message)

        while not stop.is_set():
            client, began = self._client, time.time()
            if client is None:
                return
            # "up" is reported only after the WebSocket handshake succeeds inside _receive_ws. A failed connect
            # therefore produces no link event at all; "down" follows only a connection that actually came up.
            up_reported = False

            def report_up():
                nonlocal up_reported
                if not up_reported:
                    up_reported = True
                    on_link("up")

            try:
                self._run(client, received, stop, reacted, on_link_up=report_up)
            except self._lark.AuthExpired:
                on_link("expired")
                return
            except Exception:
                pass
            if up_reported:
                on_link("down")
            if time.time() - began > STEADY_SECONDS:
                wait = 1
            stop.wait(wait)
            wait = min(wait * 2, BACKOFF_MOST)

    def _run(self, client, received, stop, reacted=None, on_link_up=None):
        async def until_stopped():
            task = asyncio.ensure_future(
                self._receive_ws(client, received, stop, reacted, on_link_up=on_link_up))
            try:
                while not task.done():
                    if stop.is_set():
                        break
                    await asyncio.sleep(0.2)
                if not task.done():
                    task.cancel()
                try:
                    await task
                except asyncio.CancelledError:
                    if not stop.is_set() and not task.cancelled():
                        raise
            finally:
                if not task.done():
                    task.cancel()
                    try:
                        await task
                    except asyncio.CancelledError:
                        pass

        asyncio.run(until_stopped())

    async def _receive_ws(self, client, received, stop, reacted=None, on_link_up=None):
        import websockets
        from larkx.proto import lark_all_pb2 as L
        from larkx.proto import proto_pb2 as P

        url = client.build_ws_url()
        async with websockets.connect(url) as ws:
            # The handshake succeeded: only now is the link "up".
            if on_link_up is not None:
                on_link_up()
            # Parsing and ACK run in the receive task so a slow HTTP pull or SQLite write in the consumer cannot delay
            # later frames or their ACKs. The bounded queue applies backpressure only when processing falls far behind.
            queue = asyncio.Queue(maxsize=WS_PACKET_QUEUE)
            draining = [False]
            process = asyncio.create_task(
                self._process_ws_packets(queue, client, received, L, reacted, draining))
            heartbeat = asyncio.create_task(client.heartbeat_loop(ws))
            receive = asyncio.create_task(self._receive_frames(ws, client, P, queue, stop))
            tasks = (receive, heartbeat, process)
            try:
                done, _ = await asyncio.wait(set(tasks), return_when=asyncio.FIRST_COMPLETED)
                error = None
                for task in tasks:
                    if task in done and not task.cancelled():
                        found = task.exception()
                        if found is not None and (error is None or self._auth_expired(found)):
                            error = found
                # Reading ended (stream closed/dropped, or heartbeat stopped): drain packets already parsed and ACKed
                # so the old inline ordering and delivery are preserved before reporting the connection error, unless
                # authentication has already expired.
                if (receive in done or heartbeat in done) and not self._auth_expired(error):
                    if not receive.done():
                        receive.cancel()
                        try:
                            await receive
                        except asyncio.CancelledError:
                            pass
                        except Exception as receive_error:
                            if error is None or self._auth_expired(receive_error):
                                error = receive_error
                    if not process.done() and not self._auth_expired(error):
                        drain_error = await self._drain_ws_queue(queue, process, draining)
                        if drain_error is not None and (error is None or self._auth_expired(drain_error)):
                            error = drain_error
                if error is not None:
                    raise error
                # A heartbeat that ends on its own (normally or by error) must not leave a silent connection open.
                if heartbeat in done:
                    raise ConnectionError("ws heartbeat stopped")
            finally:
                for task in tasks:
                    if not task.done():
                        task.cancel()
                for task in tasks:
                    try:
                        await task
                    except asyncio.CancelledError:
                        pass
                    except Exception:
                        pass

    async def _drain_ws_queue(self, queue, process, draining):
        """Signal the consumer to finish queued packets and await it, returning its first exception (if any).

        Uses a non-blocking drain flag + best-effort sentinel so draining never deadlocks when the bounded queue is
        full and the consumer exits early with an exception (for example AuthExpired).
        """
        draining[0] = True
        try:
            queue.put_nowait(_QUEUE_END)
        except asyncio.QueueFull:
            pass
        try:
            await process
        except asyncio.CancelledError:
            raise
        except Exception as error:
            return error
        return None

    async def _receive_frames(self, ws, client, P, queue, stop):
        async for raw in ws:
            if stop.is_set():
                return
            parsed = await self._parse_and_ack_frame(raw, ws, client, P)
            if parsed is None:
                continue
            cmd, payload = parsed
            await queue.put((cmd, payload))

    async def _process_ws_packets(self, queue, client, received, L, reacted, draining):
        """Consumes packets in arrival order. AuthExpired propagates so the connection terminates and re-authenticates."""
        while True:
            try:
                item = queue.get_nowait()
            except asyncio.QueueEmpty:
                if draining[0]:
                    return
                item = await queue.get()
            if item is _QUEUE_END:
                return
            cmd, payload = item
            await self._dispatch_ws_packet(cmd, payload, client, received, L, reacted)

    def _auth_expired(self, error):
        cls = getattr(self._lark, "AuthExpired", None)
        if isinstance(cls, type) and isinstance(error, cls):
            return True
        return type(error).__name__ == "AuthExpired"

    def _warn_ws(self, stage, error):
        """Rate-limited, metadata-only warnings: stage, exception class and counts, never frame bytes or message data."""
        key = (stage, type(error).__name__)
        now = self._clock()
        if self._ws_warning_start is None or now - self._ws_warning_start >= WS_WARNING_WINDOW:
            if self._ws_warning_start is not None and self._ws_warning_counts:
                counts = self._ws_warning_counts
                total = sum(counts.values())
                parts = " ".join("stage=%s error=%s count=%d" % (stage_name, error_name, count)
                                 for (stage_name, error_name), count in sorted(counts.items()))
                print("larkx: ws frame errors window=%ds total=%d %s" % (WS_WARNING_WINDOW, total, parts),
                      file=sys.stderr, flush=True)
            self._ws_warning_start = now
            self._ws_warning_counts = {key: 1}
            print("larkx: ws frame error stage=%s error=%s count=1" % key, file=sys.stderr, flush=True)
        else:
            counts = self._ws_warning_counts
            counts[key] = counts.get(key, 0) + 1

    async def _parse_and_ack_frame(self, raw, ws, client, P):
        """Parse one wire frame and send its ACK before any slow packet handling. Returns (cmd, payload), or None when
        the frame is malformed, skipped (JSON), or its ACK failed. AuthExpired propagates to the connection loop."""
        try:
            frame = P.Frame()
            frame.ParseFromString(raw)
            encoding = getattr(frame, "payloadEncoding", "") or ""
            payload_type = getattr(frame, "payloadType", "") or ""
            payload = getattr(frame, "payload", b"") or b""
        except Exception as error:
            if self._auth_expired(error):
                raise
            self._warn_ws("frame", error)
            return None
        try:
            decoded = _decode_frame_payload(payload, encoding, payload_type=payload_type)
        except Exception as error:
            if self._auth_expired(error):
                raise
            self._warn_ws("decode", error)
            return None
        if decoded is None:
            return None
        try:
            packet = P.Packet()
            packet.ParseFromString(decoded)
        except Exception as error:
            if self._auth_expired(error):
                raise
            self._warn_ws("packet", error)
            return None
        sid = getattr(packet, "sid", "") or ""
        if sid:
            try:
                await client.send_ack(ws, sid)
            except Exception as error:
                if self._auth_expired(error):
                    raise
                self._warn_ws("ack", error)
                return None
        try:
            cmd = int(getattr(packet, "cmd", 0) or 0)
        except (TypeError, ValueError):
            return None
        payload = getattr(packet, "payload", b"") or b""
        return cmd, payload

    async def _dispatch_ws_packet(self, cmd, payload, client, received, L, reacted=None):
        try:
            if cmd == 6:
                await self._handle_push_messages(payload, client, received, L)
            elif cmd == 6000:
                await self._handle_push_sid(payload, client, received, L, reacted)
            elif cmd == 134:
                await self._handle_batch_copy(payload, client, received, L)
            elif reacted is not None and cmd in (PUSH_REACTIONS, PUSH_REACTION_STATUS):
                await self._handle_push_reactions(cmd, payload, L, reacted)
        except Exception as error:
            if self._auth_expired(error):
                raise
            stage = {6: "push_messages", 6000: "push_sid", 134: "batch_copy"}.get(cmd, "push_reactions")
            self._warn_ws(stage, error)

    async def _handle_ws_raw(self, raw, ws, client, received, P, L, reacted=None):
        parsed = await self._parse_and_ack_frame(raw, ws, client, P)
        if parsed is None:
            return
        cmd, payload = parsed
        await self._dispatch_ws_packet(cmd, payload, client, received, L, reacted)

    async def _emit_live(self, norm, received):
        try:
            await received(norm)
        except Exception as error:
            if self._auth_expired(error):
                raise
            self._warn_ws("dispatch", error)

    async def _handle_push_messages(self, payload, client, received, L):
        request = L.messages.PushMessagesRequest()
        request.ParseFromString(payload)
        at_me_map = getattr(request, "messagesAtMe", None)
        if at_me_map is None:
            at_me_map = {}
        messages = getattr(request, "messages", None)
        if messages is None:
            messages = {}
        for key, msg in list(messages.items()):
            try:
                v = _message_dict(msg)
                msg_id = str(v.get("id") or "")
                at_me = bool(at_me_map.get(key) or at_me_map.get(str(key)) or at_me_map.get(msg_id))
                norm = await asyncio.to_thread(self._decode_live_message, v, client, at_me=at_me)
                await self._emit_live(norm, received)
            except Exception as error:
                if self._auth_expired(error):
                    raise
                self._warn_ws("message", error)

    async def _handle_push_reactions(self, cmd, payload, L, reacted):
        """Hands on the signed-in user's own reactions of one push. Other people's never leave this function."""
        me = getattr(self._auth, "user_id", "")
        if cmd == PUSH_REACTIONS:
            push = L.reactions.PushReactions()
            push.ParseFromString(payload)
            events = own_reaction_events(push.messageReactions, me)
        else:
            push = L.reactions.PushReactionStatus()
            push.ParseFromString(payload)
            events = own_reaction_status_events(push, me)
        for event in events:
            await self._emit_live(event, reacted)

    async def _handle_push_sid(self, payload, client, received, L, reacted=None):
        inner = L.improto.Packet()
        inner.ParseFromString(payload)
        sids = _unique_ids([getattr(inner, "sid", "")] + list(getattr(inner, "compactedSids", []) or []))
        if not sids:
            return
        try:
            response = await asyncio.to_thread(client.api, "improto.PullPacketsBySidsRequest", {"sids": sids})
        except Exception as error:
            if self._auth_expired(error):
                raise
            self._warn_ws("push_sid_pull", error)
            return
        packets = _packets_by_sid(response)
        ordered, seen = [], set()
        for sid in sids:
            if sid in packets and sid not in seen:
                seen.add(sid)
                ordered.append(packets[sid])
        for sid, packet in packets.items():
            if sid not in seen:
                seen.add(sid)
                ordered.append(packet)
        for packet in ordered:
            try:
                cmd = int(_proto_value(packet, "cmd", 0) or 0)
                body = _proto_value(packet, "payload", b"") or b""
                if cmd == 6:
                    await self._handle_push_messages(body, client, received, L)
                elif reacted is not None and cmd in (PUSH_REACTIONS, PUSH_REACTION_STATUS):
                    await self._handle_push_reactions(cmd, body, L, reacted)
            except Exception as error:
                if self._auth_expired(error):
                    raise
                self._warn_ws("push_sid_packet", error)

    async def _handle_batch_copy(self, payload, client, received, L):
        batch = L.messages.PushBatchCopyMessages()
        batch.ParseFromString(payload)
        ids = _unique_ids(list(getattr(batch, "messageIds", []) or []))
        last = None
        has_last = False
        if hasattr(batch, "HasField"):
            try:
                has_last = batch.HasField("lastMessage")
            except Exception:
                has_last = False
        if not has_last and getattr(batch, "lastMessage", None) is not None and not hasattr(batch, "HasField"):
            has_last = True
        if has_last:
            last = _message_dict(getattr(batch, "lastMessage", None))
            if not any(last.get(key) for key in ("id", "chatId", "channelId", "content")):
                last = None
        last_id = str(last.get("id") or "") if last else ""
        missing = [message_id for message_id in ids if message_id != last_id]
        pulled = []
        if missing:
            try:
                response = await asyncio.to_thread(
                    client.api, "messages.PullMessagesByIdsRequest", {"messageIds": missing})
            except Exception as error:
                if self._auth_expired(error):
                    raise
                self._warn_ws("batch_copy_pull", error)
                response = None
            pulled = _pulled_messages(response)
        raw_items = ([last] if last is not None else []) + pulled
        decoded, seen_ids = [], set()
        for v in raw_items:
            try:
                message_id = str(v.get("id") or "")
                if message_id and message_id in seen_ids:
                    continue
                norm = await asyncio.to_thread(self._decode_live_message, v, client)
                if message_id:
                    seen_ids.add(message_id)
                decoded.append(norm)
            except Exception as error:
                if self._auth_expired(error):
                    raise
                self._warn_ws("batch_copy_message", error)
        decoded.sort(key=lambda item: int(item.get("position") or 0))
        for norm in decoded:
            await self._emit_live(norm, received)

    @staticmethod
    def _thread_chat_for(client, v):
        try:
            chat_type, msg_type = v.get("chatType", 0), v.get("type", 0)
            if isinstance(chat_type, bool) or isinstance(msg_type, bool):
                return False
            chat_type = int(chat_type) if isinstance(chat_type, (int, float)) or str(chat_type).isdigit() else 0
            msg_type = int(msg_type) if isinstance(msg_type, (int, float)) or str(msg_type).isdigit() else 0
            if chat_type != 2 or msg_type == 6 or _clean_id(v.get("rootId")):
                return False
            chat = str(v.get("chatId") or v.get("channelId") or "")
            if not chat or not hasattr(client, "is_thread_chat"):
                return False
            return bool(client.is_thread_chat(chat))
        except Exception:
            return False

    def _decode_live_message(self, v, client, *, at_me=None):
        chat = str(v.get("chatId") or v.get("channelId") or "")
        thread_chat = self._thread_chat_for(client, v)
        return self._decode_raw_message(v, chat, thread_chat, at_me=at_me)

    def send(self, chat, text, root, mentions=(), reply_in_thread=True, *, plain_reply_to=None, plain=False, at_all=False,
             thread_chat=None):
        # Keep LarkAgentX's single-TEXT fast path when there are neither explicit mentions nor Markdown formatting,
        # the caller does not request an in-chat quoted reply (root set with reply_in_thread=False), and the message
        # is not opening a new topic in a topic-mode group (which requires PutMessageRequest.isThreadGroupTopic=True).
        # thread_chat is the mode of the chat when the caller knows it. Nobody is asked for it then, neither by LarkAgentX,
        # whose fast path for a reply looks it up by itself and takes a failure for an ordinary group.
        at_all = _validate_at_all(at_all)
        if at_all and (plain_reply_to is not None or plain):
            raise SendPreparationError("at_all is not available on the plain transport")
        text = normalize_at_all_text(text, at_all)
        try:
            if plain_reply_to is None and not plain:
                blocks, inner_text, has_rich, has_markdown = parse_markdown_rich_text(text, mentions, at_all)
            else:
                blocks, inner_text, has_rich, has_markdown = [("line", [("text", text)])], text, False, False
        except Exception as error:
            raise SendPreparationError("message formatting failed") from error
        topic_chat = thread_chat

        def is_topic_chat():
            nonlocal topic_chat
            if topic_chat is None:
                try:
                    topic_chat = bool(self._client.is_thread_chat(chat))
                except Exception as error:
                    raise SendPreparationError("chat lookup failed") from error
            return topic_chat

        if plain_reply_to is None and not has_rich and (
                (not root and not is_topic_chat()) or (root and reply_in_thread and thread_chat is None)):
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
                tags = _populate_markdown_rich_text(req, text, mentions, inner_text, L, ids, at_all)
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
            plain_blocks = [("line", mention_parts(text, mentions, at_all) if mentions or at_all else [("text", text)])]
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

    def _me_wire_id(self):
        raw = getattr(self._auth, "user_id", None)
        if type(raw) is int:
            raw = str(raw)
        return _wire_id(raw)

    def reaction_counts(self, msg_ids, mine=None):
        """Only request membership when the caller wants the signed-in user's own keys."""
        me = self._me_wire_id() if mine is not None else ""
        ids = set(msg_ids)
        resp = self._client.api("reactions.PullReactionsRequest", {"messageIds": list(msg_ids), "fetchUsers": mine is not None})
        out = {}
        for item in (resp or {}).get("messageReactions") or []:
            if not isinstance(item, Mapping):
                continue
            mid = _wire_id(item.get("messageId"))
            if mid not in ids:
                continue
            for reaction in _wire_items(item.get("reactions")):
                if not isinstance(reaction, Mapping):
                    continue
                key = reaction.get("type")
                count = reaction.get("count")
                if (isinstance(key, str) and EMOJI_KEY.fullmatch(key)
                        and type(count) is int and count > 0):
                    out.setdefault(mid, {})[key] = count
                    if me and me in _wire_users(reaction.get("userIds")):
                        mine.setdefault(mid, []).append(key)
        return out

    def owner_reactions(self, msg_ids):
        """The user's own reactions on messages (PULL_REACTIONS): {message id: [reaction types]}, every asked id present.
        Only reactions the user has on now count: Feishu lists a reaction's current users, a cancelled one is gone."""
        me = self._me_wire_id()
        out = {str(i): [] for i in msg_ids}
        if not me:
            return out
        resp = self._client.api("reactions.PullReactionsRequest", {"messageIds": list(out), "fetchUsers": True})
        for item in (resp or {}).get("messageReactions") or []:
            if not isinstance(item, Mapping):
                continue
            msg_id = _wire_id(item.get("messageId"))
            if msg_id not in out:
                continue
            for r in _wire_items(item.get("reactions")):
                if not isinstance(r, Mapping):
                    continue
                kind = r.get("type")
                if (isinstance(kind, str) and EMOJI_KEY.fullmatch(kind)
                        and me in _wire_users(r.get("userIds"))
                        and kind not in out[msg_id]):
                    out[msg_id].append(kind)
        return out

    def own_reaction_times(self, msg_ids):
        """The user's own reactions on messages with when each was put on ([{message, key, at, user}], PULL_REACTIONS)."""
        ids = [str(i) for i in msg_ids]
        if not ids:
            return []
        resp = self._api_call("reactions.PullReactionsRequest", {"messageIds": ids, "fetchUsers": True})
        found = resp.get("messageReactions") if isinstance(resp, dict) else None
        return [e for e in own_reaction_events(found, getattr(self._auth, "user_id", "")) if e["message"] in ids]

    def _reaction(self, cmd, request, msg_id, key):
        from larkx.proto import builders
        from larkx.proto import lark_all_pb2 as L
        from larkx.proto.ids import generate_long_request_id
        req = getattr(L.reactions, request)()
        req.messageId = str(msg_id)
        req.reactionType = key
        self._client._gateway_post(builders.wrap_packet(cmd, req, generate_long_request_id()))

    def quick_reactions(self):
        """The user's most used reaction keys, in order, from the account's MRU list."""
        account = self._account_id()
        self._sync_emoji_account(account)
        now = self._clock()
        with self._emoji_lock:
            if self._quick_cache is not None and now - self._quick_cache_at < EMOJI_CACHE_SECONDS:
                return list(self._quick_cache)
        try:
            resp = self._api_call("reactions.PullUserMRUReactionsRequest", {})
        except Exception:
            return []
        keys = []
        raw = resp.get("userMruReactions") if isinstance(resp, dict) else None
        if isinstance(raw, list):
            for key in raw:
                if isinstance(key, str) and EMOJI_KEY.fullmatch(key) and key not in keys:
                    keys.append(key)
                    if len(keys) >= QUICK_REACTIONS_MOST:
                        break
        if not keys:
            return []
        with self._emoji_lock:
            # A response that arrives after a sign-in switch belongs to the previous account and is not cached.
            if self._emoji_account == account and (account is None or self._account_id() == account):
                self._quick_cache, self._quick_cache_at = keys, self._clock()
        return list(keys)

    def emoji_catalogue(self):
        """The account's emoji keys with labels and panel groups, or {} when unavailable."""
        account = self._account_id()
        self._sync_emoji_account(account)
        now = self._clock()
        with self._emoji_lock:
            if self._emoji_cache is not None and now - self._emoji_cache_at < EMOJI_CACHE_SECONDS:
                return self._emoji_cache
        catalogue = self._fetch_emoji_catalogue()
        if not catalogue:
            return {}
        with self._emoji_lock:
            # A response that arrives after a sign-in switch belongs to the previous account and is not cached.
            if self._emoji_account == account and (account is None or self._account_id() == account):
                self._emoji_cache, self._emoji_cache_at = catalogue, self._clock()
        return catalogue

    def _fetch_emoji_catalogue(self):
        try:
            resp = self._api_call("reactions.PullEmojiResourcesRequest", {"currentVersion": 0})
        except Exception:
            return {}
        resources = resp.get("emojiResources") if isinstance(resp, dict) else None
        if not isinstance(resources, list):
            return {}
        emojis, aliases = {}, {}
        for res in resources:
            if len(emojis) >= EMOJI_CATALOGUE_MOST:
                break
            if not isinstance(res, dict) or res.get("isDeleted"):
                continue
            key = res.get("key")
            if not isinstance(key, str) or not EMOJI_KEY.fullmatch(key) or key in emojis:
                continue
            text = res.get("i18nText")
            label = text.get("defaultText") if isinstance(text, dict) else None
            label = label.strip() if isinstance(label, str) else ""
            emojis[key] = {"label": (label or key)[:EMOJI_LABEL_MOST]}
            skins = res.get("skinKeys")
            if isinstance(skins, list):
                for skin in skins:
                    if isinstance(skin, str) and EMOJI_KEY.fullmatch(skin) and skin not in emojis:
                        aliases.setdefault(skin, key)
        if not emojis:
            return {}
        try:
            panel = self._api_call("reactions.PullEmojiPanelRequest", {})
        except Exception:
            panel = {}
        groups, titles = [], set()
        order = panel.get("emojisOrder") if isinstance(panel, dict) else None
        for group in order if isinstance(order, list) else []:
            if len(groups) >= EMOJI_GROUPS_MOST:
                break
            if not isinstance(group, dict):
                continue
            keys = []
            entries = group.get("keys")
            for entry in entries if isinstance(entries, list) else []:
                if len(keys) >= EMOJI_GROUP_KEYS_MOST:
                    break
                if not isinstance(entry, dict) or not isinstance(entry.get("key"), str):
                    continue
                raw = entry["key"]
                key = raw if raw in emojis else aliases.get(raw)
                if key and key not in keys:
                    keys.append(key)
            if not keys:
                continue
            title = _i18n_text(group.get("title"))
            if not title or title in titles:
                title = next((name for name in ("Feishu", "Custom", "More") if name not in titles), "")
                if not title:
                    title = "More %d" % len(titles)
            titles.add(title)
            groups.append({"title": title[:EMOJI_LABEL_MOST], "keys": keys})
        if not groups:
            groups = [{"title": "Feishu", "keys": list(emojis)}]
        return {"emojis": emojis, "groups": groups}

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
        return chat if own_chat_ok(self._client.get_chat_info(chat), me, chat) else None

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

    def _decode_raw_message(self, v, chat, thread_chat, *, pos_fallback=0, at_me=None):
        from larkx.proto import decoders
        message_type = decoders.enum_to_int(v.get("type", 0))
        chat_type = decoders.enum_to_int(v.get("chatType", 0))
        if message_type == 11:
            # The SDK recursively renders a 20-child preview before returning the envelope.
            # Pass through the bytes so visibility and depth limits apply before any child decoding.
            summary, data = "", v.get("content", b"")
        else:
            summary, data = decoders.decode_message_content(message_type, v.get("content", b""))
        root_id = _clean_id(v.get("rootId"))
        thread_id = _clean_id(v.get("threadId"))
        scope, anchor = decoders.resolve_scope(v.get("id"), message_type, chat_type, root_id, thread_id,
                                               thread_chat)
        me = str((self._auth and self._auth.user_id) or "")
        at_ids = set()
        for field in ("atUserIdList", "atOutChatterIds"):
            for item in v.get(field) or []:
                s = str(item or "").strip()
                if s and s != "0":
                    at_ids.add(s)
        at_me_flag = bool(me and me in at_ids)
        if at_me is not None:
            at_me_flag = at_me_flag or bool(at_me)
        at_all = any(x.lower() in ("all", "ou_all") for x in at_ids)
        created = v.get("createTimeMs") or v.get("createTime")
        norm = normalize({
            "msg_id": v.get("id"), "msg_type": message_type,
            "msg_type_name": decoders.MSG_TYPE_NAMES.get(message_type, str(message_type)),
            "from_id": v.get("fromId"), "from_type": v.get("fromType"),
            "chat_id": str(v.get("chatId") or v.get("channelId") or chat),
            "chat_type": chat_type, "scope": scope, "anchor": anchor,
            "at_me": at_me_flag, "at_all": at_all, "is_removed": bool(v.get("isRemoved")),
            "is_deleted": bool(v.get("isDeleted") or v.get("isNoTraceRemoved")),
            "root_id": root_id, "parent_id": _clean_id(v.get("parentId")),
            "position": v.get("position") or pos_fallback,
            "create_time": created, "content": summary, "content_data": data,
            "edit_version": v.get("editVersion"), "edit_time": v.get("editTimeMs"),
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

    def chat_cursors(self, chat_ids):
        """(read, last) positions of each chat's main stream (Chat.readPosition, which chat_read_states reads too, and
        Chat.lastMessagePosition), in one request. A chat the server does not return, or refuses, is left out. Replies
        inside a topic are not on this scale: see thread_cursors."""
        from .feed import _int
        ids = [str(cid).strip() for cid in dict.fromkeys(chat_ids) if cid and str(cid).strip()]
        out = {}
        for offset in range(0, len(ids), 50):
            chunk = ids[offset:offset + 50]
            resp = self._api_call("chats.PullChatsByIdsRequest", {"chatIds": chunk}) or {}
            refused = {str(x) for x in (resp.get("unauthorizedChatIds") or [])}
            chats = resp.get("chats") if isinstance(resp.get("chats"), dict) else {}
            for key, info in chats.items():
                cid = str(info.get("id") or key) if isinstance(info, dict) else ""
                if cid in chunk and cid not in refused:
                    out[cid] = (max(0, _int(info.get("readPosition"))), max(0, _int(info.get("lastMessagePosition"))))
        return out

    def thread_cursors(self, thread_ids):
        """(read, last) positions inside each topic (Thread.readPosition and Thread.lastMessagePosition). A topic keeps
        its own cursor, apart from the chat's: PutReadMessagesRequest advances the chat by maxPosition and a topic by
        threadId with threadMaxPosition. A read position the server leaves out counts as nothing read; a topic without
        a last position is left out."""
        from .feed import _int
        ids = [str(tid).strip() for tid in dict.fromkeys(thread_ids) if tid and str(tid).strip()]
        out = {}
        for offset in range(0, len(ids), 50):
            chunk = ids[offset:offset + 50]
            resp = self._api_call("thread.PullThreadsByIDsRequest", {"threadIds": chunk, "lastMessageCount": 0}) or {}
            threads = resp.get("threads") if isinstance(resp.get("threads"), dict) else {}
            for key, thread in threads.items():
                if not isinstance(thread, dict) or _int(thread.get("lastMessagePosition")) <= 0:
                    continue
                for alias in (str(key), str(thread.get("id") or ""), str(thread.get("rootMessageId") or "")):
                    if alias in chunk:
                        out[alias] = (max(0, _int(thread.get("readPosition"))), _int(thread["lastMessagePosition"]))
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

    def calendar_events(self, start, end, limit=100, order="oldest"):
        """The account's busy calendar events overlapping [start, end), oldest first (or newest first).

        calendars.ListCalendarListRequest names every calendar the account can see (shared and subscribed ones too),
        paged with syncToken/requireMore. calendarevents.QueryInstanceRequest answers the instances overlapping the
        window and, in `events`, the event each instance belongs to; an instance's own times are the occurrence's,
        unlike a recurring event's series start. Deleted, free and untitled entries are left out.
        """
        calendar_ids, names, sync_token = [], {}, ""
        for _ in range(10):
            params = {"syncToken": sync_token} if sync_token else {}
            resp = self._api_call("calendars.ListCalendarListRequest", params) or {}
            for cal in resp.get("calendars") or []:
                if not isinstance(cal, dict) or cal.get("isDeleted"):
                    continue
                calendar_id = str(cal.get("id") or "")
                if not calendar_id or calendar_id in names:
                    continue
                calendar_ids.append(calendar_id)
                names[calendar_id] = str(cal.get("summary") or "").strip()
            token = str(resp.get("syncToken") or "")
            if not resp.get("requireMore") or not token or token == sync_token:
                break
            sync_token = token
        if not calendar_ids:
            return []
        resp = self._api_call("calendarevents.QueryInstanceRequest", {
            "calendarIds": calendar_ids,
            "startTime": int(start),
            "endTime": int(end),
            "needsBriefEvents": True,
        }) or {}
        events = resp.get("events") or {}
        if isinstance(events, list):
            events = {str(e.get("id") or e.get("eventRefId") or ""): e for e in events if isinstance(e, dict)}
        instances = resp.get("calendarEventInstance") or []
        if isinstance(instances, dict):
            instances = list(instances.values())
        out = []
        for inst in instances:
            if not isinstance(inst, dict):
                continue
            event = events.get(str(inst.get("eventRefId") or "")) or {}
            if not isinstance(event, dict) or event.get("isDeleted") or event.get("isFree"):
                continue
            title = str(event.get("summary") or "").strip()
            begin = _int_value(inst.get("beginTime"))
            instance_id = str(inst.get("id") or "")
            if not title or not begin or not instance_id:
                continue
            calendar_id = str(inst.get("calendarId") or event.get("calendarId") or "")
            out.append({
                "id": instance_id,
                "ref": str(inst.get("eventRefId") or ""),
                "calendar_id": calendar_id,
                "calendar": names.get(calendar_id, ""),
                "title": title,
                "start": begin,
                "end": _int_value(inst.get("endTime")) or _int_value(event.get("end")),
                "all_day": bool(event.get("isAllDay")),
                "url": str(event.get("url") or ""),
            })
        out.sort(key=lambda e: e["start"], reverse=(order == "newest"))
        try:
            limit = max(0, int(limit))
        except (TypeError, ValueError):
            limit = 100
        return out[:limit]
    def doc_titles(self, urls):
        """Titles of Feishu document links: {url: title}. Unknown or unreadable links are left out; a failure is an
        empty map, never an error."""
        wanted = []
        for url in urls or ():
            value = str(url or "").strip()
            if not value or value in wanted:
                continue
            wanted.append(value)
            if len(wanted) >= 20:
                break
        if not wanted:
            return {}
        try:
            resp = self._api_call("docs.PullDocByURLsRequest", {"urls": wanted}) or {}
        except Exception:
            return {}
        docs = resp.get("docs") if isinstance(resp, dict) else {}
        if not isinstance(docs, dict):
            docs = {}
        by_token = {}
        for doc in docs.values():
            if isinstance(doc, dict) and doc.get("token"):
                by_token[str(doc["token"])] = doc
        out = {}
        for url in wanted:
            doc = docs.get(url)
            if not isinstance(doc, dict):
                # Look the token up by URL path only, so query strings and fragments do not stick to it.
                path = urllib.parse.urlsplit(url).path.rstrip("/")
                token = path.rsplit("/", 1)[-1] if path else ""
                doc = by_token.get(token) or {}
            title = doc.get("name") or doc.get("title") or ""
            if isinstance(title, str) and title.strip():
                out[url] = title.strip()
        return out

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

    def thread_reply_counts(self, ids):
        """Reply counts of Feishu threads/topics by thread id, leaving out ids Feishu did not return."""
        from .feed import parse_thread_summary_response
        cleaned = []
        for item in ids or ():
            value = str(item).strip()
            if not value or value in cleaned:
                continue
            cleaned.append(value)
            if len(cleaned) >= 50:
                break
        if not cleaned:
            return {}
        resp = self._api_call("thread.PullThreadsByIDsRequest", {
            "threadIds": cleaned,
            "lastMessageCount": 0,
        }) or {}
        threads = resp.get("threads") if isinstance(resp, dict) else {}
        if not isinstance(threads, dict):
            return {}
        by_key = {}
        for key, thread in threads.items():
            if not isinstance(thread, dict):
                continue
            for alias in (str(key), str(thread.get("id") or ""), str(thread.get("rootMessageId") or "")):
                if alias:
                    by_key.setdefault(alias, thread)
        out = {}
        for tid in cleaned:
            thread = by_key.get(tid)
            if thread is None:
                continue
            out[tid] = int(parse_thread_summary_response({"threads": {tid: thread}}, tid).get("reply_count") or 0)
        return out

    def edit_message(self, chat, message_id, text, mentions=(), at_all=False):
        """Edit one message sent by the signed-in user via messages.EditMessageRequest (cmd 900010)."""
        from larkx.proto import builders, ids, lark_all_pb2 as L, proto_pb2 as P
        from larkx.proto.ids import generate_long_request_id
        mid = str(message_id or "").strip()
        if not mid.isdecimal() or int(mid) <= 0:
            raise SendPreparationError("invalid message_id")
        at_all = _validate_at_all(at_all)
        text = normalize_at_all_text(text, at_all)
        try:
            blocks, inner_text, _, has_markdown = parse_markdown_rich_text(text, mentions, at_all)
        except Exception as error:
            raise SendPreparationError("message formatting failed") from error
        req = L.messages.EditMessageRequest()
        req.msgId = int(mid)
        req.cid = generate_long_request_id()
        req.type = 2 if has_markdown else 4
        if has_markdown:
            _populate_markdown_rich_text(req, text, mentions, inner_text, L, ids, at_all)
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

    def message_by_id(self, msg_id):
        """One message whose chat is not known yet, decoded the way history decodes it, or None. A reaction names only
        the message. A bound backend does not ask for the mode of the chat as well: an answer only needs to know where
        the message is and whether it still stands."""
        msg_id = str(msg_id or "").strip()
        if msg_id in ("", "0"):
            return None
        for v in _pulled_messages(self._api_call("messages.PullMessagesByIdsRequest", {"messageIds": [msg_id]})):
            chat = str(v.get("chatId") or v.get("channelId") or "") if isinstance(v, dict) else ""
            if chat and str(v.get("id") or "") == msg_id:
                return self._decode_raw_message(v, chat, not self._bound and self._client.is_thread_chat(chat))
        return None

    def pins(self, chat, limit=20):
        """A chat's pinned messages, newest first (pin.PullChatPinsRequest), with sender names and decoded text."""
        chat_id = _pin_id(chat, "chat_id")
        count = max(1, min(_pin_number(limit, 20), 100))
        resp = self._api_call("pin.PullChatPinsRequest", {
            "chatId": chat_id, "count": count,
            "isPullUserAllPin": True, "withMessages": True}) or {}
        by_id = {}
        raw_pined = resp.get("pinedMessages") or {}
        if hasattr(raw_pined, "items"):
            pairs = raw_pined.items()
        elif isinstance(raw_pined, (list, tuple)):
            pairs = [(None, item) for item in raw_pined]
        else:
            pairs = ()
        for key, raw in pairs:
            value = _message_dict(raw)
            if not isinstance(value, dict):
                continue
            for ident in (value.get("id"), key):
                text_id = str(ident or "").strip()
                if text_id:
                    by_id.setdefault(text_id, value)
        me = ""
        if self._auth is not None:
            user = getattr(self._auth, "user_id", "")
            if isinstance(user, (str, int)) and not isinstance(user, bool):
                me = str(user)
        names = {}
        budget = [10]

        def sender_name(sender):
            if not sender:
                return ""
            if sender in names:
                return names[sender]
            name = ""
            lookup = getattr(self._client, "get_user_name", None)
            if callable(lookup) and budget[0] > 0:
                budget[0] -= 1
                try:
                    got = lookup(sender, str(chat_id))
                    if isinstance(got, str) and got.strip() and len(got.strip()) <= 256:
                        name = got.strip()
                except Exception:
                    name = ""
            names[sender] = name
            return name

        raw_pins = resp.get("pins") or []
        if hasattr(raw_pins, "values"):
            raw_pins = list(raw_pins.values())
        elif not isinstance(raw_pins, (list, tuple)):
            raw_pins = []
        decoders = None
        out = []
        for pin in raw_pins:
            if not isinstance(pin, dict) or _pin_number(pin.get("deletedTime")):
                continue
            mid = str(pin.get("messageId") or "").strip()
            value = by_id.get(mid) or {}
            if not isinstance(value, dict):
                value = {}
            msg_type, text = 0, ""
            if value:
                if decoders is None:
                    from larkx.proto import decoders as decoders_module
                    decoders = decoders_module
                msg_type = decoders.enum_to_int(value.get("type", 0))
                text, _ = decoders.decode_message_content(msg_type, value.get("content", b""))
            sender = str(value.get("fromId") or "").strip()
            created = value.get("createTime") or value.get("createTimeMs") or pin.get("createTime")
            out.append({
                "pin_id": str(pin.get("id") or "").strip(),
                "message_id": mid,
                "sender": sender,
                "sender_name": sender_name(sender),
                "mine": bool(me and sender == me),
                "type_name": decoders.MSG_TYPE_NAMES.get(msg_type, "") if (value and decoders) else "",
                "text": text or "",
                "create_time": _pin_seconds(created),
            })
        out.sort(key=lambda p: p["create_time"] or 0, reverse=True)
        return out

    def _pin_write(self, req_name, payload):
        try:
            return self._api_call(req_name, payload)
        except (Expired, RateLimitedError, SendRejectedError):
            raise
        except Exception as e:
            response = getattr(e, "response", None)
            status = getattr(response, "status_code", None)
            if isinstance(status, int) and not isinstance(status, bool) and 400 <= status < 500:
                raise SendRejectedError(status=status) from e
            raise

    def pin_add(self, chat, message_id):
        """Pin one message in a chat (pin.PutPinRequest)."""
        chat_id = _pin_id(chat, "chat_id")
        mid = _pin_id(message_id, "message_id")
        self._pin_write("pin.PutPinRequest", {"chatId": chat_id, "messageId": mid})
        return True

    def pin_remove(self, chat, message_id):
        """Unpin one message: look up the pin id by message id, then delete that pin.

        Only the DeletePinRequest can change the pin. Any failure while reading the pin (other than a rate limit
        or an explicit refusal) is a PinPreparationError, so the caller knows nothing was sent and may retry.
        """
        chat_id = _pin_id(chat, "chat_id")
        mid = _pin_id(message_id, "message_id")
        try:
            resp = self._api_call("pin.PullPinsByMessageIDsRequest", {"messageIds": [mid]}) or {}
            raw = resp.get("pins") or {}
            if hasattr(raw, "values"):
                raw = list(raw.values())
            elif not isinstance(raw, (list, tuple)):
                raw = []
            pins = [p for p in raw if isinstance(p, dict) and not _pin_number(p.get("deletedTime"))]
            if not pins:
                raise SendPreparationError("message is not pinned")
            matched = None
            saw_foreign_chat = False
            for candidate in pins:
                raw_mid = candidate.get("messageId")
                if raw_mid not in (None, "", 0, "0") and _pin_id(raw_mid, "message_id") != mid:
                    continue
                raw_chat = candidate.get("chatId")
                if raw_chat not in (None, "", 0, "0"):
                    cand_chat = _pin_id(raw_chat, "chat_id")
                    if cand_chat != chat_id:
                        saw_foreign_chat = True
                        continue
                matched = candidate
                break
            if matched is None:
                if saw_foreign_chat:
                    raise SendPreparationError("pin belongs to a different chat")
                raise SendPreparationError("message is not pinned")
            pin_id = _pin_id(matched.get("id"), "pin_id")
            pin_chat = chat_id
        except (Expired, RateLimitedError, SendRejectedError, SendPreparationError):
            raise
        except Exception as e:
            raise PinPreparationError("could not read the message's pin") from e
        self._pin_write("pin.DeletePinRequest", {"id": pin_id, "chatId": pin_chat})
        return True

    def chat_info(self, chat):
        """One chat's metadata. id is the chat the answer is about, for a caller that must not take another one's."""
        info = self._client.get_chat_info(chat)
        out = _chat_info(info)
        chat_id = _wire_id(_proto_value(info, "id", ""))
        if chat_id:
            out["id"] = chat_id
        return out

    def outbound_chat(self, chat):
        """Read-only destination proof from the signed-in account, never inferred from cached messages."""
        info = self._client.get_chat_info(chat)
        if not isinstance(info, dict) or str(info.get("id") or "") != chat:
            return {"scope": "unknown"}
        kind = info.get("type")
        scope = "owner_dm" if (type(kind) is int and kind == 1) or kind == "P2P" else "unknown"
        if (type(kind) is int and kind in (2, 3)) or kind in ("GROUP", "TOPIC_GROUP"):
            scope = "group"
        proof = {"scope": scope, "name": info.get("name") or ""}
        # Only a regular group or a direct chat can receive a plain cross-connector post.
        if scope != "unknown":
            from .feed import classify_chat
            chat_kind, _, topic = classify_chat(info)
            if chat_kind in ("dm", "group") and not topic and info.get("chatMode") in (None, 0, 1, "0", "1", "DEFAULT"):
                proof["plain_chat"] = True
                if info.get("openChatId"):
                    proof["open_chat_id"] = info["openChatId"]
        return proof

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

    def bot_identities(self, chatter_ids):
        ids = list(dict.fromkeys(chatter_ids))
        if not ids:
            return {}
        result = self._api_call("chatters.PullChattersByIdsRequest", {"chatterIds": ids, "needBotInfo": True}) or {}
        chatters = {str(key): value for key, value in (result.get("chatters") or {}).items()}
        bots = {str(key): value for key, value in (result.get("botInfo") or {}).items()}
        out = {}
        for uid in ids:
            if (chatters.get(uid) or {}).get("type") not in (2, "BOT"):
                continue
            app = ((bots.get(uid) or {}).get("appStatus") or {}).get("cliId")
            out[uid] = app if isinstance(app, str) and re.fullmatch(r"cli_[A-Za-z0-9_-]+", app) else ""
        return out

    def bot_chat(self, chat):
        chat = str(chat)
        resp = self._api_call("chats.PullChatsByIdsRequest", {"chatIds": [chat]}) or {}
        chats = {str(key): value for key, value in (resp.get("chats") or {}).items()}
        info = chats.get(chat) or next((row for row in chats.values()
                                       if isinstance(row, dict) and str(row.get("id")) == chat), {})
        normalized = _chat_info(info)
        if normalized.get("kind") != "group":
            return {}
        settings = info.get("chatEntitySetting") or {}
        return {"kind": "group", "name": normalized.get("name", ""),
                "open_chat_id": normalized.get("open_chat_id", ""), "owner_id": _clean_id(info.get("ownerId")),
                "is_admin": bool(info.get("isAdmin")),
                "approval": settings.get("addMemberApplySetting"),
                "permission": settings.get("addMemberPermissionSetting")}

    def bot_in_chat(self, chat, bot):
        resp = self._api_call("chats.CheckChattersInChatRequest", {"chatId": chat, "chatterIds": [bot]}) or {}
        members = {str(key): value for key, value in (resp.get("chatters") or {}).items()}
        value = members.get(bot)
        if type(value) is not bool:
            raise ValueError("membership response did not name the bot")
        return value

    def invite_bot(self, chat, bot, me, *, approval, with_pick=False):
        params = {"chatId": str(chat), "chatterIds": [str(bot)]}
        if approval:
            params.update(ways=2, inviterId=str(me))
            return self._membership_write("chats.PutAddChatChatterApplyRequest", params)

        method = "chats.PutChatChatterRequest"
        params["isInviteAtChatters"] = True
        if not with_pick:
            try:
                result = self._membership_write(method, params)
            except SendRejectedError:
                with_pick = True
        if with_pick:
            result = self._membership_write(method, {
                **params, "pickEntities": [{"pickType": 1, "pickIds": [str(bot)]}],
            })
        info = (result or {}).get("chat")
        return _chat_info(info) if info else {}

    def _membership_write(self, method, params):
        from larkx.proto import gateway, proto_pb2
        from larkx.proto.ids import generate_long_request_id

        cmd, request, resp_cls = gateway.resolve_cmd(method)
        body = gateway.request_from_dict(request, params)
        packet = gateway.build_packet(cmd, generate_long_request_id(), req_msg=body)
        raw = self._client._gateway_post(packet)
        if not raw:
            raise ValueError("missing bot invitation receipt")
        response = proto_pb2.Packet()
        response.ParseFromString(raw)
        if response.status:
            raise SendRejectedError(status=response.status)
        if resp_cls is not None and response.payload:
            return gateway.response_to_dict(resp_cls, response.payload)
        return {}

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

    def send_post(self, chat, post, root, reply_in_thread=True, banner=None, thread_chat=None):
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
            req = self._message_request(chat, root, reply_in_thread, thread_chat)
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

    def send_image(self, chat, item, root, reply_in_thread=True, thread_chat=None):
        try:
            uploaded = self.upload(item)
        except Exception as error:
            raise SendPreparationError("image upload failed") from error
        return self.send_media(chat, uploaded, root, reply_in_thread=reply_in_thread, thread_chat=thread_chat)

    def _message_request(self, chat, root, reply_in_thread, thread_chat=None):
        """thread_chat as for send."""
        from larkx.proto import ids
        from larkx.proto import lark_all_pb2 as L
        req = L.messages.PutMessageRequest()
        req.chatId = str(chat)
        req.cid = ids.generate_request_cid()
        req.isNotified = True
        req.version = 1
        if root:
            req.rootId = req.parentId = str(root)
            if reply_in_thread and not (self._client.is_thread_chat(chat) if thread_chat is None else thread_chat):
                req.isReplyInThread = True
        elif self._client.is_thread_chat(chat) if thread_chat is None else thread_chat:
            req.isThreadGroupTopic = True
        return req

    def send_media(self, chat, uploaded, root, reply_in_thread=True, thread_chat=None):
        """Sends one uploaded picture (IMAGE) or file (FILE) as its own message: its id, or None when Feishu's answer
        does not prove it went out. Raises SendRejectedError when Feishu explicitly rejects the send before delivery.
        root answers in that topic, as send does."""
        try:
            req = self._message_request(chat, root, reply_in_thread, thread_chat)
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


class PinPreparationError(RuntimeError):
    """Reading a message's pin for unpinning failed before any pin write was sent; nothing changed."""


def _validate_forward_id(value, name):
    if not isinstance(value, str) or not re.fullmatch(r"[1-9][0-9]*", value):
        raise SendPreparationError("%s must be a non-empty numeric string" % name)
    return value


def _validate_forward_cid(value):
    if not isinstance(value, str) or not value or len(value) > 256 or any(ord(char) < 32 for char in value):
        raise SendPreparationError("cid must be a non-empty single-line string")
    return value


def _forwarded_message_id(response):
    for entry in response.messages.values():
        if entry.id:
            return entry.id
    for entry in response.threadMessages.values():
        if entry.message.id:
            return entry.message.id
    return ""


def _pin_id(value, name):
    if isinstance(value, bool) or value is None or isinstance(value, float):
        raise SendPreparationError("%s must be a numeric int64 id" % name)
    text = str(value).strip()
    if not re.fullmatch(r"[1-9][0-9]{0,18}", text):
        raise SendPreparationError("%s must be a numeric int64 id" % name)
    number = int(text)
    if number > 0x7FFFFFFFFFFFFFFF:
        raise SendPreparationError("%s must be a numeric int64 id" % name)
    return number


def _pin_number(value, default=0):
    if isinstance(value, bool) or value is None:
        return default
    if isinstance(value, int):
        return value
    if isinstance(value, float):
        if value != value or value in (float("inf"), float("-inf")):
            return default
        return int(value)
    if isinstance(value, str):
        text = value.strip()
        if text and re.fullmatch(r"-?[0-9]+", text):
            return int(text)
    return default


def _pin_seconds(value):
    number = _pin_number(value)
    if number <= 0:
        return 0
    return number // 1000 if number > 10 ** 12 else number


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


def _chat_info(info):
    from .feed import has_unread_counters, topic_mode, unread_count
    if not isinstance(info, dict):
        info = {}
    out = {
        "name": info.get("name") or "",
        "last_position": int(info.get("lastMessagePosition") or 0),
        "mute": mute_state(info),
    }
    raw_type = info.get("type")
    if (type(raw_type) is int and raw_type == 1) or raw_type == "P2P":
        out["kind"] = "dm"
    elif (type(raw_type) is int and raw_type in (2, 3)) or raw_type in ("GROUP", "TOPIC_GROUP"):
        out["kind"] = "group"
    topic = topic_mode(info) if out.get("kind") != "dm" else None
    if topic is not None:
        out["topic"] = topic
    open_chat_id = str(info.get("openChatId") or "").strip()
    if re.fullmatch(r"oc_[A-Za-z0-9_-]{1,253}", open_chat_id):
        out["open_chat_id"] = open_chat_id
    members = _member_count(info)
    if members:
        out["members"] = members
    if has_unread_counters(info):
        out["unread"] = unread_count(info)
    return out


def _member_count(info):
    """A chat's memberCount (its members, the user included, as Feishu counts them) from its chat info, 0 when the info
    does not say: only a positive whole number (or its decimal string) counts, never a bool or anything else."""
    value = info.get("memberCount") if isinstance(info, dict) else None
    if isinstance(value, str) and value.strip().isdecimal():
        value = int(value.strip())
    return value if type(value) is int and value > 0 else 0


def mute_state(info):
    """The verified whole-chat reminder state; isMuteAtAll, botAutoMutes and noticeType are different settings and are never used here."""
    from .feed import mute_of
    return mute_of(info)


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


AT_ALL_ID = "all"
AT_ALL_NAME = "所有人"
_AT_ALL_TOKEN_RE = re.compile(r"(?<![A-Za-z0-9_.-])@(?:所有人|all)(?![\w-])", re.IGNORECASE)


def _validate_at_all(value):
    if type(value) is not bool:
        raise ValueError("at_all must be a boolean")
    return value


def _code_spans(text):
    """Source ranges that are fenced or inline code."""
    excluded = []
    fence = None
    offset = 0
    for line in text.splitlines(keepends=True):
        end = offset + len(line)
        if fence is not None:
            excluded.append((offset, end))
            if _is_fence_close(line, fence):
                fence = None
        else:
            opened = _is_fence_open(line)
            if opened:
                fence = opened[0]
                excluded.append((offset, end))
        offset = end
    for match in _MD_CODE_SPAN_RE.finditer(text):
        excluded.append((match.start(), match.end()))
    return excluded


def mention_excluded_spans(text):
    """Source ranges whose @text is code, a valid Markdown link or a bare URL."""
    excluded = _code_spans(text)
    for match in _MD_LINK_SPAN_RE.finditer(text):
        if _safe_http_url(match.group(1)):
            excluded.append((match.start(), match.end()))
    for match in _MD_URL_SPAN_RE.finditer(text):
        excluded.append((match.start(), match.end()))
    return excluded


def mark_at_tags(text):
    """Native Markdown with its <at> tags as marks, those in code excepted."""
    return mark_tags(text, _code_spans(text)) if "<at" in text.lower() else text


def _at_all_spans(text):
    """Literal @all tokens outside fenced/inline code, Markdown links and bare URLs."""
    excluded = mention_excluded_spans(text)
    return [match.span() for match in _AT_ALL_TOKEN_RE.finditer(text)
            if not any(start <= match.start() < end for start, end in excluded)]


def normalize_at_all_text(text, at_all=False):
    """Use one eligible literal @all, or add one at the start; never change text unless enabled."""
    if not _validate_at_all(at_all):
        return text
    if not at_all:
        return text
    if not text:
        return "@" + AT_ALL_NAME
    spans = _at_all_spans(text)
    if spans:
        start, end = spans[0]
        return text[:start] + "@" + AT_ALL_NAME + text[end:]
    lines = text.replace("\r\n", "\n").replace("\r", "\n").split("\n")
    first_line = next((line for line in lines if line.strip()), "")
    first_index = lines.index(first_line) if first_line else 0
    if (_is_fence_open(first_line) or _HEADING_RE.match(first_line) or _QUOTE_RE.match(first_line)
            or _UL_RE.match(first_line) or _OL_RE.match(first_line) or _HR_RE.match(first_line)
            or _is_table_start(lines, first_index)):
        return "@" + AT_ALL_NAME + "\n" + text.lstrip("\n")
    return "@" + AT_ALL_NAME + " " + text.lstrip()


def _mention_targets(mentions, at_all=False):
    targets = _validate_mentions(mentions) if mentions else []
    if at_all:
        if any(name.casefold() in (AT_ALL_NAME.casefold(), "all") for _, name in targets):
            raise ValueError("an explicit person mention cannot use the reserved at-all display name")
        targets.append((AT_ALL_ID, AT_ALL_NAME))
    return targets


def mark_mentions(text, mentions):
    """text with every @name mention_parts would send as a mention as a mark, and the ids of those found."""
    parts, found = _split_mentions(text, _mention_targets(mentions))
    return "".join(mark(part["id"]) if kind == "at" else part for kind, part in parts), found


def mention_parts(text, mentions, at_all=False):
    """Split only exact @name occurrences of explicit, numeric user ids; longest names win at the same position."""
    targets = _mention_targets(mentions, at_all)
    out, matched_ids = _split_mentions(text, targets)
    if any(user_id != AT_ALL_ID and user_id not in matched_ids for user_id, _ in targets):
        raise ValueError("write @name in text for every person to mention")
    return out


def _split_mentions(text, targets):
    """[("text", words) or ("at", mention)] of text, and the ids mentioned in it."""
    pattern = re.compile("(" + "|".join("@" + re.escape(name) for _, name in targets) + r")(?![\w-])") if targets else None
    by_name = {name: {"id": user_id, "name": name} for user_id, name in targets}
    out = []
    matched_ids = set()
    if not pattern:
        return [("text", text)] if text else [], matched_ids
    excluded = mention_excluded_spans(text)
    cursor = 0
    for match in pattern.finditer(text):
        if match.start() > cursor:
            out.append(("text", text[cursor:match.start()]))
        raw = match.group(0)
        cursor = match.end()
        mention = by_name.get(raw[1:])
        protected = any(start <= match.start() < end for start, end in excluded)
        if mention and not protected and mention["id"] == AT_ALL_ID and AT_ALL_ID in matched_ids:
            mention = None
        if mention and not protected:
            matched_ids.add(mention["id"])
        out.append(("at", mention) if mention and not protected else ("text", raw))
    if cursor < len(text):
        out.append(("text", text[cursor:]))
    return out, matched_ids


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
    state = {"matched_ids": set(), "has_rich": False, "has_markdown": False}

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
            target = by_name.get(part[1:]) if part.startswith("@") else None
            if target and target["id"] == AT_ALL_ID and AT_ALL_ID in state["matched_ids"]:
                nodes.append((style, part))
            elif target:
                state["matched_ids"].add(target["id"])
                state["has_rich"] = True
                nodes.append(("at", target))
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


def parse_markdown_rich_text(text, mentions=(), at_all=False):
    """Parse common Markdown plus explicit mentions into an intermediate Feishu rich-text tree.

    Returns (blocks, inner_text, has_rich, has_markdown). Plain text without mentions or Markdown formatting keeps
    has_rich=False so callers stay on the original single-TEXT fast path; has_markdown distinguishes messages that
    carry Markdown formatting (sent as Feishu POST type=2 with empty title) from mentions-only TEXT (type=4).
    """
    targets = _mention_targets(mentions, at_all)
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

    if any(user_id != AT_ALL_ID and user_id not in state["matched_ids"] for user_id, _ in targets):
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
        # the serialized property message is empty (e.g. ParagraphProperty, QuoteProperty, CodeProperty) or a
        # MARKDOWN(49) payload.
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
            if m["id"] != AT_ALL_ID:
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
            child_id = add_element(1, rte.TextProperty(content=node[1]).SerializeToString(), top=False)
            return add_element(30, rte.CodeProperty().SerializeToString(), child_ids=[child_id], top=top)
        if kind == "badge":
            return add_element(1, rte.TextProperty(content=node[1]).SerializeToString(), style=_BADGE_TONES[node[2]], top=top)
        if kind == "styled":
            st = {}
            has_code = False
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
                    has_code = True
            if has_code:
                child_id = add_element(1, rte.TextProperty(content=node[1]).SerializeToString(), style=st or None, top=False)
                return add_element(30, rte.CodeProperty().SerializeToString(), child_ids=[child_id], top=top)
            return add_element(1, rte.TextProperty(content=node[1]).SerializeToString(), style=st or None, top=top)
        if kind == "link":
            label, url = node[1], node[2]
            styles = {"bold": {"fontWeight": "bold"}, "italic": {"fontStyle": "italic"},
                      "bold_italic": {"fontWeight": "bold", "fontStyle": "italic"},
                      "strike": {"textDecoration": "lineThrough"}}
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


def _populate_markdown_rich_text(req, text, mentions, inner_text, L, ids, at_all=False):
    """Populate POST type=2 with native MARKDOWN(49), mixing P(3)+AT(5) only on explicit mention lines."""
    normalized = text.replace("\r\n", "\n").replace("\r", "\n")
    targets = _mention_targets(mentions, at_all)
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

    def emit_quote(nodes):
        nonlocal prev_p_id
        flush_separator_for_p()
        p_id = wrap_paragraph(nodes, top=False)
        add_element(29, rte.QuoteProperty().SerializeToString(), child_ids=[p_id], top=True)
        prev_p_id = None

    def render_mention_line(line):
        hm = _HEADING_RE.match(line)
        if hm:
            return parse_inline(hm.group(1), default_style="bold")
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
            qm = _QUOTE_RE.match(line)
            if qm:
                emit_quote(parse_inline(qm.group(1)))
            else:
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

