"""Extract visible card content from the complete payload, before the SDK's preview cutoff."""
import json
import re
from urllib.parse import urlsplit

CARD_TEXT_MOST = 12000


def _link(value):
    if isinstance(value, dict):
        value = value.get("url")
    if not isinstance(value, str) or any(c.isspace() or c in "<>\\" for c in value):
        return ""
    try:
        url = urlsplit(value)
        if url.scheme in ("http", "https") and url.hostname and not url.username and not url.password:
            return value.replace("(", "%28").replace(")", "%29")
    except ValueError:
        pass
    return ""


def _visible(node, depth=0):
    if depth > 20:
        return ""
    if isinstance(node, str):
        return node
    if not isinstance(node, dict):
        return ""
    tag = node.get("tag", "")
    p = node.get("property", node)
    if not isinstance(p, dict) or p.get("visible") is False:
        return ""
    if tag == "br":
        return "\n"
    if tag == "hr":
        return "\n——\n"
    if tag == "code_block":
        return _code_block(p)
    for key in ("fields", "elements", "columns", "actions"):
        items = p.get(key)
        if isinstance(items, list) and items:
            sep = "" if tag in ("markdown", "lark_md", "text", "plain_text") else "\n"
            return sep.join(_visible(x, depth + 1) for x in items)
    content = p.get("content") or p.get("text") or p.get("title") or p.get("alt")
    if not content and isinstance(p.get("i18nContent"), dict):
        content = p["i18nContent"].get("zh_cn") or p["i18nContent"].get("en_us")
    text = _visible(content, depth + 1)
    if tag in ("link", "a", "button"):
        href = _link(p.get("url") or p.get("href"))
        if href:
            return "[%s](%s)" % ((text or href).replace("]", "］"), href)
    style = p.get("textStyle")
    if text and isinstance(style, dict) and isinstance(style.get("attributes"), list) and "bold" in style["attributes"]:
        return "**%s**" % text
    return text


def _code_block(prop):
    rows = prop.get("contents")
    if isinstance(rows, list):
        lines = []
        for row in rows:
            tokens = row.get("contents") if isinstance(row, dict) else None
            if not isinstance(tokens, list):
                return ""
            lines.append("".join(t["content"] for t in tokens
                                 if isinstance(t, dict) and isinstance(t.get("content"), str)))
        code = "".join(line + "\n" for line in lines)
    else:
        code = prop.get("content")
    if not isinstance(code, str) or not code:
        return ""
    language = prop.get("language")
    if not isinstance(language, str) or not re.fullmatch(r"[a-zA-Z0-9_+-]{1,32}", language):
        language = ""
    fence = "`" * max(3, 1 + max((len(run) for run in re.findall(r"`+", code)), default=0))
    return "\n" + fence + language + "\n" + code + ("" if code.endswith("\n") else "\n") + fence + "\n"


def _card_parts(raw):
    if not isinstance(raw, str) or not raw or len(raw) > 1_000_000:
        return "", ""
    try:
        card = json.loads(raw)
        if isinstance(card, dict):
            head = card.get("header")
            title = _visible(head) if isinstance(head, dict) else ""
            body = _visible(card.get("newBody") or card.get("body") or card).strip()
            return title, body
    except (ValueError, RecursionError):
        pass
    return "", ""


def universal_body(raw):
    """Return visible content from a referenced card, falling back when empty or oversized."""
    title, body = _card_parts(raw)
    if not body:
        return ""
    text = "[卡片] " + (title or "消息卡片") + "\n" + body
    return text if len(text) <= CARD_TEXT_MOST else ""


def summary(data, fallback):
    raw = data.get("jsonCard")
    header = data.get("cardHeader") or {}
    title = _visible(header.get("title") or header.get("mainTitle")) if isinstance(header, dict) else ""
    if not isinstance(raw, str) or not raw:
        return fallback.split("<openCardContent ")[0].strip()
    title = title or fallback.split("{", 1)[0].removeprefix("[卡片]").strip()
    card_title, body = _card_parts(raw)
    if card_title or body:
        return ("[卡片] " + (card_title or title or "消息卡片") + "\n" + body).rstrip()[:CARD_TEXT_MOST]
    return ("[卡片] " + (title or _visible(data.get("cardDesc")))).strip()
