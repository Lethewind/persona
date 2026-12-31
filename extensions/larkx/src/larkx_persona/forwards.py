"""Render the embedded messages of a merged forward without fetching original chats."""
from datetime import datetime, timezone

MAX_DEPTH = 4
MAX_MESSAGES = 200
MAX_BYTES = 1_000_000
MAX_TEXT = 20_000


def _timestamp(message):
    try:
        if message.get("createTimeMs"):
            return int(message["createTimeMs"]) / 1000
        at = int(message.get("createTime") or 0)
        return at / 1000 if at > 1e12 else at
    except (TypeError, ValueError, OverflowError):
        return 0


def _child(value):
    if isinstance(value, dict):
        return value
    fields = ("type", "fromId", "createTime", "createTimeMs", "content", "isRemoved", "isNoTraceRemoved")
    out = {key: getattr(value, key) for key in fields}
    for key in ("isVisible", "isVisibleV2", "anonymousInfo", "isStaticResourceMessageDeleted"):
        if value.HasField(key):
            out[key] = getattr(value, key)
    return out


def _sender(message, chatters):
    # Only the snapshot's visible name is authoritative here. Never resolve anonymous IDs
    # against contacts or include the SDK preview's original conversation title.
    if "anonymousInfo" in message or message.get("isAnonymous"):
        return ""
    sender = str(message.get("fromId") or "")
    info = chatters.get(sender) if sender else None
    if not info:
        return ""
    if isinstance(info, dict):
        name = "" if info.get("isAnonymous") else info.get("name")
    else:
        name = "" if info.isAnonymous else info.name
    if not isinstance(name, str) or name == sender:
        return ""
    return " ".join(name[:100].split())


def _body(kind, raw, normalize, extract_key):
    from larkx.proto import decoders

    name = decoders.MSG_TYPE_NAMES.get(kind)
    if name in ("IMAGE", "FILE", "STICKER", "AUDIO", "MEDIA"):
        return "[%s]" % name
    if name not in ("TEXT", "POST", "CARD") or not isinstance(raw, bytes) or len(raw) > MAX_BYTES:
        return ""
    text, fields = decoders.decode_message_content(kind, raw)
    if fields is None:
        return ""
    child = normalize({"msg_type": kind, "msg_type_name": name, "content": text,
                       "content_data": fields}, extract_key)
    return child["markdown"] or child["text"]


def render(data, normalize, extract_key):
    """Apply one work and output budget across all branches, before decoding each child."""
    from larkx.proto import decoders, lark_all_pb2

    lines = []
    remaining = MAX_MESSAGES
    space = MAX_TEXT

    def append(text):
        nonlocal space
        if space <= 0:
            return
        if len(text) > space:
            text = text[:space - 1] + "…"
        lines.append(text)
        space -= len(text) + 1

    def expand(payload, depth):
        nonlocal remaining
        indent = "  " * depth
        if depth >= MAX_DEPTH or not remaining or space <= 0:
            append(indent + "…")
            return
        if isinstance(payload, dict):  # Already decoded by the history adapter.
            messages = payload.get("messages") or []
            chatters = payload.get("chatters") or {}
        else:
            if not isinstance(payload, bytes) or len(payload) > MAX_BYTES:
                append(indent + "…")
                return
            envelope = lark_all_pb2.entities.MergeForwardContent()
            envelope.ParseFromString(payload)
            messages, chatters = envelope.messages, envelope.chatters
        children = [_child(m) for m in messages[:remaining]]
        for m in sorted(children, key=_timestamp):
            if not remaining or space <= 0:
                append(indent + "…")
                return
            remaining -= 1
            if (m.get("isRemoved") or m.get("isNoTraceRemoved") or m.get("isDeleted")
                    or m.get("isStaticResourceMessageDeleted") or m.get("isVisible") is False
                    or m.get("isVisibleV2") is False):
                continue
            try:
                at = _timestamp(m)
                stamp = datetime.fromtimestamp(at, timezone.utc).strftime("%Y-%m-%d %H:%M:%S UTC") if at else ""
                header = " ".join(filter(None, (stamp, _sender(m, chatters))))
                prefix = indent + "- " + (header + " " if header else "")
                kind = decoders.enum_to_int(m.get("type"))
                raw = m.get("content", b"")
                if kind == 11:
                    append(prefix + "↳")
                    expand(raw, depth + 1)
                    continue
                body = _body(kind, raw, normalize, extract_key)
                append(prefix + (body or "…")[:space].replace("\n", "\n" + indent + "  "))
            except Exception:
                # A damaged child must not expose its raw preview or drop the following messages.
                append(indent + "- …")
        if len(messages) > len(children):
            append(indent + "…")

    try:
        expand(data, 0)
    except Exception:
        return "…"
    return "\n".join(lines) or "…"
