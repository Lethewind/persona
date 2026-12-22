"""Feishu / Lark cloud document URL validation, block decoding, and Persona renderers.

Pure standard-library helpers: no network calls, no third-party dependencies.
Converts Feishu docx (`block_map` from `/space/api/docx/pages/client_vars`) and
legacy Etherpad doc (`collab_client_vars` from `/space/api/doc/client_vars`) into:

- Persona native reader ProseMirror JSON tree (`GET /api/v1/lark/raw/documents/read?format=json`)
- Persona Messaging Document (`GET /api/v1/messaging/larkx/documents`, `MessagingDocument` schema)
- Compact Markdown (`GET /api/v1/lark/raw/documents/read?format=markdown` and `larkx_read_doc`)
"""
import json
import re
from urllib.parse import quote, unquote, urlencode, urlsplit

TRUSTED_DOC_ROOTS = ("feishu.cn", "larkoffice.com", "larksuite.com")
ALLOWED_DOWNLOAD_ROOTS = (
    "feishu.cn",
    "larkoffice.com",
    "larksuite.com",
    "feishucdn.com",
    "larksuitecdn.com",
)
SUPPORTED_KINDS = ("docx", "wiki", "docs", "doc")
KNOWN_OTHER_KINDS = ("sheets", "base", "app", "mindnotes", "mindnote", "slides", "file", "whiteboard", "record")
TOKEN_RE = re.compile(r"^[A-Za-z0-9]{10,100}$")
MEDIA_TOKEN_RE = re.compile(r"^[A-Za-z0-9_-]{4,120}$")
HOST_RE = re.compile(r"^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*$")
BARE_URL_RE = re.compile(r"https?://[^\s<>\"'，。；、）】]+")
CLOSING_BRACKETS = {")": "(", "]": "[", "}": "{"}
CALLOUT_EMOJI = {
    "bulb": "💡",
    "pencil2": "✏️",
    "warning": "⚠️",
    "info": "ℹ️",
    "rocket": "🚀",
    "white_check_mark": "✅",
    "star": "⭐",
    "pushpin": "📌",
}
VALID_MARKS = ("bold", "italic", "underline", "strike", "code")
MAX_DEPTH = 40
MAX_BLOCKS = 9000


class DocError(Exception):
    """Structured document-read error mapped cleanly to HTTP and tool responses."""

    def __init__(self, status, code, message):
        super().__init__(message)
        self.status = status
        self.code = code
        self.message = message


def _host_in_roots(host, roots):
    h = (host or "").strip().lower().rstrip(".")
    if not h or len(h) > 253 or not HOST_RE.fullmatch(h):
        return False
    return any(h == root or h.endswith("." + root) for root in roots)


def is_trusted_doc_host(host):
    """True when host is an official Feishu / Lark domain or tenant subdomain."""
    return _host_in_roots(host, TRUSTED_DOC_ROOTS)


def is_allowed_download_url(raw_url):
    """True when raw_url is a safe HTTPS URL on a Feishu / Lark or official CDN host."""
    try:
        u = urlsplit(str(raw_url or "").strip())
    except ValueError:
        return False
    if u.scheme != "https" or u.username or u.password or u.port is not None:
        return False
    return _host_in_roots(u.hostname or "", ALLOWED_DOWNLOAD_ROOTS)


def parse_doc_url(raw_url):
    """Validate and normalize a Feishu / Lark document link.

    Returns dict(kind, token, origin, host, url). Raises DocError for invalid URLs
    or unsupported Feishu object types (sheets, bitable, slides, etc.).
    """
    text = str(raw_url or "").strip()
    if not text or any(ord(ch) < 32 or ord(ch) == 127 for ch in text):
        raise DocError(400, "DOCUMENT_INVALID_URL", "url must be a Feishu document link")
    try:
        u = urlsplit(text)
    except ValueError as e:
        raise DocError(400, "DOCUMENT_INVALID_URL", "url must be a Feishu document link") from e
    if u.scheme not in ("https", "http") or u.username or u.password or u.port is not None:
        raise DocError(400, "DOCUMENT_INVALID_URL", "url must be a Feishu document link")
    host = (u.hostname or "").lower()
    if not is_trusted_doc_host(host):
        raise DocError(400, "DOCUMENT_INVALID_URL", "url must be a Feishu document link")
    parts = [p for p in u.path.split("/") if p]
    if len(parts) < 2:
        raise DocError(400, "DOCUMENT_INVALID_URL", "url must be a Feishu document link")
    kind, token = parts[0].lower(), parts[1]
    if kind in KNOWN_OTHER_KINDS:
        raise DocError(422, "DOCUMENT_FORMAT_UNSUPPORTED", "this kind of Feishu document is not supported here")
    if kind not in SUPPORTED_KINDS or len(parts) != 2 or not TOKEN_RE.fullmatch(token):
        raise DocError(400, "DOCUMENT_INVALID_URL", "url must be a Feishu document link")
    canonical_kind = "docs" if kind == "doc" else kind
    origin = "https://" + host
    return {
        "kind": canonical_kind,
        "token": token,
        "origin": origin,
        "host": host,
        "url": "%s/%s/%s" % (origin, canonical_kind, token),
    }


def safe_doc_link(value):
    """Allow only safe http/https/mailto URLs inside rendered document content."""
    if not isinstance(value, str):
        return ""
    raw = value.strip()
    if not raw:
        return ""
    if not re.match(r"^[a-zA-Z][a-zA-Z0-9+.-]*:", raw):
        raw = unquote(raw).strip()
    if any(ord(ch) < 32 or ord(ch) == 127 for ch in raw):
        return ""
    try:
        u = urlsplit(raw)
    except ValueError:
        return ""
    if u.scheme.lower() not in ("https", "http", "mailto"):
        return ""
    if u.scheme.lower() in ("https", "http") and not u.netloc:
        return ""
    return raw[:2000]


def parse_changeset_ops(attribs):
    """Linear-time parser for Etherpad / Feishu docx attributed-text ops (`(*<b36>)*(|<b36>)?+<b36>`)."""
    if not isinstance(attribs, str) or not attribs:
        return []
    ops = []
    n = len(attribs)
    i = 0
    attrs = []

    def is_b36(ch):
        o = ord(ch)
        return (48 <= o <= 57) or (97 <= o <= 122)

    while i < n:
        ch = attribs[i]
        if ch == "*":
            start = i + 1
            end = start
            while end < n and is_b36(attribs[end]):
                end += 1
            if end > start:
                attrs.append(attribs[start:end])
                i = end
            else:
                attrs = []
                i = start
            continue
        if ch == "|":
            start = i + 1
            end = start
            while end < n and is_b36(attribs[end]):
                end += 1
            if end > start and end < n and attribs[end] == "+":
                lstart = end + 1
                lend = lstart
                while lend < n and is_b36(attribs[lend]):
                    lend += 1
                if lend > lstart:
                    ops.append((attrs, int(attribs[lstart:lend], 36)))
                    attrs = []
                    i = lend
                    continue
                attrs = []
                i = lstart
                continue
            attrs = []
            i = end if end > start else start
            continue
        if ch == "+":
            start = i + 1
            end = start
            while end < n and is_b36(attribs[end]):
                end += 1
            if end > start:
                ops.append((attrs, int(attribs[start:end], 36)))
                attrs = []
                i = end
            else:
                attrs = []
                i = start
            continue
        attrs = []
        i += 1
    return ops


def _obj(value):
    return value if isinstance(value, dict) else {}


def _strs(value):
    return [str(v) for v in value] if isinstance(value, list) else []


def _user_name(users, uid):
    info = _obj(_obj(users).get(str(uid)))
    display = _obj(info.get("display_name"))
    for candidate in (info.get("name"), display.get("value"), info.get("cn_name"), info.get("en_name")):
        if isinstance(candidate, str) and candidate.strip():
            return candidate.strip()
    return ""


def _trim_bare_url(value):
    balances = {"(": 0, "[": 0, "{": 0}
    end = len(value)
    for idx, ch in enumerate(value):
        if ch in balances:
            balances[ch] += 1
        opening = CLOSING_BRACKETS.get(ch)
        if opening:
            if balances[opening] == 0:
                end = idx
                break
            balances[opening] -= 1
    while end > 0 and value[end - 1] in ".,!?;:":
        end -= 1
    return value[:end]


def _linkify_runs(text, marks, href):
    """Split bare URLs into link runs when the run does not already carry a link."""
    if not text:
        return []
    if href or not BARE_URL_RE.search(text):
        return [{"kind": "text", "text": text, "marks": list(marks), "href": href}]
    out = []
    offset = 0
    pos = 0
    while True:
        m = BARE_URL_RE.search(text, pos)
        if not m:
            break
        raw_url = _trim_bare_url(m.group(0))
        safe = safe_doc_link(raw_url)
        if not safe:
            pos = m.end()
            continue
        if m.start() > offset:
            out.append({"kind": "text", "text": text[offset:m.start()], "marks": list(marks), "href": ""})
        out.append({"kind": "text", "text": raw_url, "marks": list(marks), "href": safe})
        offset = m.start() + len(raw_url)
        pos = offset
    if offset < len(text):
        out.append({"kind": "text", "text": text[offset:], "marks": list(marks), "href": ""})
    return out


def _inline_component_run(pairs, users):
    for key, val in pairs:
        if key == "equation" and val.strip():
            return {"kind": "text", "text": val.rstrip("\n"), "marks": ["code"], "href": ""}
        if key != "inline-component":
            continue
        try:
            comp = _obj(json.loads(val))
        except (TypeError, ValueError):
            return None
        ctype = str(comp.get("type") or "")
        data = _obj(comp.get("data"))
        if ctype == "user":
            uid = str(data.get("uid") or "")
            name = _user_name(users, uid) or uid or "user"
            return {"kind": "mention", "text": "@" + name, "user_id": uid if uid.isdigit() else ""}
        if ctype == "reminder":
            ts = data.get("expire_time") or data.get("notify_time")
            return {"kind": "text", "text": "[Reminder %s]" % ts if ts else "[Reminder]", "marks": [], "href": ""}
        if ctype in ("mention_doc", "url_preview", "button"):
            href = ""
            if ctype == "button":
                for act in data.get("actions") if isinstance(data.get("actions"), list) else []:
                    if isinstance(act, dict) and act.get("type") == "OpenLink":
                        href = safe_doc_link(act.get("value"))
                        if href:
                            break
            else:
                href = safe_doc_link(data.get("raw_url"))
            label = str(data.get("title") or data.get("text") or href or "").strip()
            if label:
                return {"kind": "link", "text": label, "href": href} if href else {"kind": "text", "text": label, "marks": [], "href": ""}
    return None


def _marks_from_pairs(pairs):
    mapping = {
        "bold": "bold",
        "italic": "italic",
        "underline": "underline",
        "strikethrough": "strike",
        "inlineCode": "code",
    }
    marks = []
    href = ""
    for key, val in pairs:
        mapped = mapping.get(key)
        if mapped and val != "false" and mapped not in marks:
            marks.append(mapped)
        if key in ("link", "href") and not href:
            href = safe_doc_link(val)
    return marks, href


def decode_docx_text(text_obj, users=None):
    """Decode a Feishu docx `data.text` object into normalized inline runs.

    Each run is one of:
    - {"kind": "text", "text": str, "marks": [str], "href": str}
    - {"kind": "mention", "text": str, "user_id": str}
    - {"kind": "link", "text": str, "href": str}
    - {"kind": "break"}
    """
    users = _obj(users)
    text = _obj(text_obj)
    pool = _obj(_obj(text.get("apool")).get("numToAttrib"))
    initial = _obj(text.get("initialAttributedTexts"))
    contents = _obj(initial.get("text"))
    attribs = _obj(initial.get("attribs"))
    runs = []

    def append_text(segment, marks, href):
        lines = segment.split("\n")
        for idx, line in enumerate(lines):
            if idx:
                runs.append({"kind": "break"})
            if line:
                runs.extend(_linkify_runs(line, marks, href))

    def _sort_key(k):
        try:
            return (0, int(k))
        except ValueError:
            return (1, str(k))

    for key in sorted(contents.keys(), key=_sort_key):
        source = str(contents.get(key) or "")
        offset = 0
        prev_eq = None
        for attr_refs, length in parse_changeset_ops(str(attribs.get(key) or "")):
            pairs = []
            for ref in attr_refs:
                try:
                    p = pool.get(str(int(ref, 36)))
                except ValueError:
                    p = None
                if isinstance(p, list) and len(p) >= 2:
                    pairs.append((str(p[0]), str(p[1])))
            segment = source[offset:offset + length]
            offset += length
            comp = _inline_component_run(pairs, users)
            if comp is not None:
                eq_sig = comp.get("text") if any(k == "equation" for k, _ in pairs) else None
                if eq_sig is None or eq_sig != prev_eq:
                    runs.append(comp)
                prev_eq = eq_sig
                if segment.endswith("\n"):
                    runs.append({"kind": "break"})
                continue
            prev_eq = None
            marks, href = _marks_from_pairs(pairs)
            append_text(segment, marks, href)
        if offset < len(source):
            append_text(source[offset:], [], "")
    return runs


def runs_plain_text(runs):
    parts = []
    for r in runs:
        if r["kind"] == "break":
            parts.append("\n")
        else:
            parts.append(r.get("text") or "")
    return "".join(parts)


def parse_document_authority(data):
    """Parse `/space/api/suite/permission/document/actions/state/` response."""
    actions = _obj(_obj(data).get("actions"))
    if not actions:
        return None
    return {
        "copy": actions.get("copy") == 1,
        "export": actions.get("export") == 1,
    }


def _media_query(root_id, block_id, origin, kind="docx"):
    params = {"document": root_id, "block": block_id, "origin": origin}
    if kind != "docx":
        params["kind"] = kind
    return urlencode(params)


def decode_legacy_doc_blocks(collab_vars, url, token):
    """Decode legacy `/docs/<token>` (`collab_client_vars`) into synthetic docx-style `block_map`."""
    cv = _obj(collab_vars)
    title = str(cv.get("title") or "").strip()
    initial = _obj(cv.get("initialAttributedText"))
    text_map = _obj(initial.get("text"))
    attrib_map = _obj(initial.get("attribs"))
    pool = _obj(_obj(cv.get("apool")).get("numToAttrib"))
    body = str(text_map.get("0") or "")
    attribs = str(attrib_map.get("0") or "")
    lines = []
    cur = []
    offset = 0
    for attr_refs, length in parse_changeset_ops(attribs):
        adict = {}
        for ref in attr_refs:
            try:
                pair = pool.get(str(int(ref, 36)))
            except ValueError:
                pair = None
            if isinstance(pair, list) and len(pair) >= 2:
                adict[str(pair[0])] = str(pair[1])
        chunk = body[offset:offset + length]
        offset += length
        pieces = chunk.split("\n")
        for idx, piece in enumerate(pieces):
            if piece:
                cur.append((piece, adict))
            if idx < len(pieces) - 1:
                lines.append(cur)
                cur = []
    if offset < len(body):
        for idx, piece in enumerate(body[offset:].split("\n")):
            if piece:
                cur.append((piece, {}))
            if idx:
                lines.append(cur)
                cur = []
    if cur:
        lines.append(cur)

    blocks = {}
    children = []
    for idx, line_runs in enumerate(lines):
        line_attrs = {}
        rest = list(line_runs)
        for _ in range(3):
            if rest and rest[0][0].startswith("*") and any(k in rest[0][1] for k in ("lmkr", "aceTable", "zoneType")):
                t0, a0 = rest.pop(0)
                line_attrs.update(a0)
                if len(t0) > 1:
                    rest.insert(0, (t0[1:], a0))
            else:
                break
        runs = []
        for seg, a in rest:
            marks = []
            for k, m in (("bold", "bold"), ("italic", "italic"), ("underline", "underline"),
                         ("strikethrough", "strike"), ("inline-code", "code")):
                v = a.get(k)
                if v not in (None, "", "false"):
                    marks.append(m)
            href = ""
            for k, v in a.items():
                if k.startswith("url-") and not href:
                    href = safe_doc_link(v)
            runs.extend(_linkify_runs(seg, marks, href))
        bid = "legacy_%d" % idx
        kind = "text"
        heading = line_attrs.get("heading") or ""
        if re.fullmatch(r"h[1-9]", heading):
            kind = "heading" + heading[1]
        elif line_attrs.get("list"):
            lst = str(line_attrs.get("list"))
            if lst.startswith("number"):
                kind = "ordered"
            elif lst.startswith("check"):
                kind = "todo"
            else:
                kind = "bullet"
        elif line_attrs.get("blockquote"):
            kind = "quote"
        blocks[bid] = {
            "id": bid,
            "data": {
                "type": kind,
                "done": str(line_attrs.get("list") or "").endswith("1"),
                "_runs": runs,
                "children": [],
            },
        }
        children.append(bid)
    blocks[token] = {"id": token, "data": {"type": "page", "children": children}}
    return {"blocks": blocks, "root_id": token, "users": {}, "title": title, "url": url, "kind": "docs", "token": token}


def _block_runs(data, users):
    if "_runs" in data:
        return data["_runs"]
    return decode_docx_text(data.get("text"), users)


def _runs_to_prosemirror(runs):
    nodes = []
    for r in runs:
        rk = r["kind"]
        if rk == "break":
            nodes.append({"type": "hardBreak"})
        elif rk == "mention":
            attrs = {"kind": "user", "label": (r.get("text") or "").lstrip("@")}
            if r.get("user_id"):
                attrs["userId"] = r["user_id"]
            nodes.append({"type": "mention", "attrs": attrs})
        elif rk == "link":
            href = r.get("href") or ""
            node = {"type": "text", "text": r.get("text") or href}
            if href:
                node["marks"] = [{"type": "link", "attrs": {"href": href}}]
            nodes.append(node)
        else:
            text = r.get("text") or ""
            if not text:
                continue
            marks = [{"type": m} for m in r.get("marks") or () if m in VALID_MARKS]
            if r.get("href"):
                marks.append({"type": "link", "attrs": {"href": r["href"]}})
            node = {"type": "text", "text": text}
            if marks:
                node["marks"] = marks
            nodes.append(node)
    return nodes


def _runs_to_messaging_parts(runs):
    parts = []
    for r in runs:
        if len(parts) >= 2000:
            break
        rk = r["kind"]
        if rk == "break":
            parts.append({"kind": "text", "text": "\n"})
        elif rk == "mention":
            item = {"kind": "mention", "text": (r.get("text") or "@user")[:200]}
            if r.get("user_id"):
                item["user_id"] = str(r["user_id"])[:200]
            parts.append(item)
        elif rk == "link":
            href = r.get("href") or ""
            label = (r.get("text") or href)[:2000]
            if href:
                parts.append({"kind": "link", "text": label, "url": href[:2000]})
            elif label:
                parts.append({"kind": "text", "text": label})
        else:
            text = r.get("text") or ""
            if not text:
                continue
            marks = [m for m in r.get("marks") or () if m in VALID_MARKS][:5]
            href = r.get("href") or ""
            if href and not marks:
                parts.append({"kind": "link", "text": text[:2000], "url": href[:2000]})
            else:
                item = {"kind": "text", "text": text[:20000]}
                if marks:
                    item["marks"] = marks
                if href:
                    item["url"] = href[:2000]
                parts.append(item)
    return parts


def _docx_title(blocks, root_id, fallback_title, users):
    if fallback_title and fallback_title.strip():
        return fallback_title.strip()
    root = _obj(_obj(blocks).get(root_id))
    data = _obj(root.get("data"))
    text = runs_plain_text(_block_runs(data, users)).strip()
    if text:
        return text
    return ""


def _image_caption(image_obj, users):
    cap = image_obj.get("caption")
    if isinstance(cap, str):
        return cap.strip()
    if isinstance(cap, dict):
        return runs_plain_text(decode_docx_text(cap.get("text"), users)).strip()
    return ""


def to_prosemirror_doc(raw_doc):
    """Convert raw document payload to Persona native reader JSON (`GET /api/v1/lark/raw/documents/read?format=json`)."""
    blocks = _obj(raw_doc.get("blocks"))
    root_id = str(raw_doc.get("root_id") or raw_doc.get("token") or "")
    users = _obj(raw_doc.get("users"))
    url = str(raw_doc.get("url") or "")
    origin = str(raw_doc.get("origin") or "")
    if not origin and url:
        u = urlsplit(url)
        origin = "%s://%s" % (u.scheme, u.netloc) if u.scheme and u.netloc else ""
    kind = str(raw_doc.get("kind") or "docx")
    token = str(raw_doc.get("token") or root_id)
    title = _docx_title(blocks, root_id, str(raw_doc.get("title") or ""), users) or "Untitled"
    authority = raw_doc.get("authority")
    partial = bool(raw_doc.get("partial"))

    outline = []
    visited = set()
    budget = [0]

    def children_of(d, depth):
        nodes = []
        for cid in _strs(d.get("children")):
            nodes.extend(convert(cid, depth + 1))
        grouped = []
        for node in nodes:
            prev = grouped[-1] if grouped else None
            if (prev and prev.get("type") == node.get("type")
                    and node.get("type") in ("orderedList", "bulletList")
                    and not _obj(node.get("attrs")).get("restart")):
                prev.setdefault("content", []).extend(node.get("content") or [])
            else:
                grouped.append(node)
        return grouped

    def convert(bid, depth=0):
        if not bid or bid in visited or depth > MAX_DEPTH or budget[0] >= MAX_BLOCKS:
            return []
        visited.add(bid)
        budget[0] += 1
        blk = _obj(blocks.get(bid))
        if not blk:
            return [{"type": "unsupported", "attrs": {"kind": "missing"}}]
        d = _obj(blk.get("data"))
        if d.get("hidden") is True:
            return []
        btype = str(d.get("type") or "unknown")
        attrs = {"id": "doc-block-" + bid}
        align = str(d.get("align") or "")
        if align in ("left", "center", "right", "justify"):
            attrs["align"] = align
        runs = _block_runs(d, users)
        inline = _runs_to_prosemirror(runs)

        if btype == "page":
            return children_of(d, depth)
        if re.fullmatch(r"heading[1-9]", btype):
            level = int(btype[-1])
            heading_text = runs_plain_text(runs).strip()
            if heading_text:
                outline.append({"id": attrs["id"], "title": heading_text[:200], "level": level})
            hattrs = dict(attrs, level=level)
            if d.get("folded") is True:
                hattrs["folded"] = True
            return [{"type": "heading", "attrs": hattrs, "content": inline}] + children_of(d, depth)
        if btype == "text":
            return [{"type": "paragraph", "attrs": attrs, "content": inline}] + children_of(d, depth)
        if btype in ("bullet", "ordered", "todo"):
            list_type = "orderedList" if btype == "ordered" else "bulletList"
            seq = d.get("seq")
            try:
                seq_num = int(seq)
            except (TypeError, ValueError):
                seq_num = 0
            list_attrs = {"start": seq_num if seq_num > 0 else 1, "restart": seq_num > 0} if btype == "ordered" else {}
            item_attrs = dict(attrs, checked=d.get("done") is True, todo=btype == "todo")
            item_content = [{"type": "paragraph", "content": inline}] + children_of(d, depth)
            return [{"type": list_type, "attrs": list_attrs,
                     "content": [{"type": "listItem", "attrs": item_attrs, "content": item_content}]}]
        if btype in ("quote_container", "quote"):
            content = ([{"type": "paragraph", "content": inline}] if inline else []) + children_of(d, depth)
            return [{"type": "blockquote", "attrs": attrs, "content": content or [{"type": "paragraph"}]}]
        if btype == "callout":
            cattrs = dict(attrs)
            emoji = str(d.get("emoji_value") or CALLOUT_EMOJI.get(str(d.get("emoji_id") or ""), ""))
            if emoji:
                cattrs["emoji"] = emoji
            return [{"type": "callout", "attrs": cattrs, "content": children_of(d, depth) or [{"type": "paragraph"}]}]
        if btype == "grid":
            return [{"type": "columns", "attrs": attrs, "content": children_of(d, depth)}]
        if btype == "grid_column":
            try:
                ratio = max(0.01, min(1.0, float(d.get("width_ratio") or 1)))
            except (TypeError, ValueError):
                ratio = 1.0
            return [{"type": "column", "attrs": dict(attrs, ratio=ratio), "content": children_of(d, depth)}]
        if btype == "divider":
            return [{"type": "horizontalRule", "attrs": attrs}]
        if btype == "code":
            cattrs = dict(attrs, language=str(d.get("language") or ""), wrap=d.get("wrap") is True)
            code_text = runs_plain_text(runs)
            return [{"type": "codeBlock", "attrs": cattrs,
                     "content": [{"type": "text", "text": code_text}] if code_text else []}]
        if btype == "bookmark":
            bm = _obj(d.get("bookmark"))
            href = safe_doc_link(bm.get("url"))
            if href:
                return [{"type": "bookmark", "attrs": dict(attrs, href=href, title=str(bm.get("title") or href),
                                                           summary=str(bm.get("summary") or ""))}]
        if btype == "image":
            img = _obj(d.get("image"))
            img_token = str(img.get("token") or "")
            caption = _image_caption(img, users)
            if not MEDIA_TOKEN_RE.fullmatch(img_token):
                return [{"type": "missingImage", "attrs": dict(attrs, caption=caption)}]
            width = int(img.get("width") or 640) if str(img.get("width") or "").isdigit() else 640
            height = int(img.get("height") or 400) if str(img.get("height") or "").isdigit() else 400
            src = "/api/v1/lark/raw/documents/media/%s?%s" % (
                quote(img_token, safe=""), _media_query(root_id, bid, origin, "doc" if kind == "docs" else "docx"))
            return [{"type": "image", "attrs": dict(
                attrs, src=src, width=width, height=height, displayWidth=width,
                alt=str(img.get("name") or ""), caption=caption)}]
        if btype == "table":
            cells = _obj(d.get("cell_set"))
            columns = _strs(d.get("columns_id"))
            rows = _strs(d.get("rows_id"))
            covered = set()
            table_rows = []
            for ri, row_id in enumerate(rows):
                row_cells = []
                for ci, col_id in enumerate(columns):
                    key = row_id + col_id
                    if key in covered:
                        continue
                    cell = _obj(cells.get(key))
                    merge = _obj(cell.get("merge_info"))
                    try:
                        rowspan = max(1, min(len(rows) - ri, int(merge.get("row_span") or 1)))
                    except (TypeError, ValueError):
                        rowspan = 1
                    try:
                        colspan = max(1, min(len(columns) - ci, int(merge.get("col_span") or 1)))
                    except (TypeError, ValueError):
                        colspan = 1
                    for r in range(ri, ri + rowspan):
                        for c in range(ci, ci + colspan):
                            covered.add(rows[r] + columns[c])
                    cell_content = convert(str(cell.get("block_id") or ""), depth + 1)
                    is_header = (ri == 0 and bool(d.get("header_row"))) or (ci == 0 and d.get("header_column") is True)
                    row_cells.append({
                        "type": "tableHeader" if is_header else "tableCell",
                        "attrs": {"rowspan": rowspan, "colspan": colspan},
                        "content": cell_content or [{"type": "paragraph"}],
                    })
                table_rows.append({"type": "tableRow", "content": row_cells})
            return [{"type": "table", "attrs": attrs, "content": table_rows}]
        if btype in ("table_cell", "synced_source", "synced_reference", "view"):
            return children_of(d, depth)
        if btype == "file":
            fobj = _obj(d.get("file"))
            fname = str(fobj.get("name") or d.get("name") or "Attachment")
            return [{"type": "paragraph", "attrs": attrs, "content": [{"type": "text", "text": "[File: %s]" % fname}]}]
        if inline:
            return [{"type": "paragraph", "attrs": attrs, "content": inline}] + children_of(d, depth)
        kids = children_of(d, depth)
        if kids:
            return kids
        return [{"type": "unsupported", "attrs": dict(attrs, kind=btype)}]

    content = convert(root_id, 0)
    out = {
        "type": kind,
        "token": token,
        "title": title,
        "url": url,
        "content": {"type": "doc", "content": content},
        "outline": outline,
        "partial": partial,
        "isBase": False,
    }
    if isinstance(authority, dict):
        out["authority"] = {"copy": bool(authority.get("copy", True)), "export": bool(authority.get("export", True))}
    return out


def to_messaging_document(raw_doc):
    """Convert raw document payload to schema-strict `MessagingDocument` (`GET /api/v1/messaging/larkx/documents`)."""
    blocks = _obj(raw_doc.get("blocks"))
    root_id = str(raw_doc.get("root_id") or raw_doc.get("token") or "")
    users = _obj(raw_doc.get("users"))
    url = str(raw_doc.get("url") or "")[:2000]
    origin = str(raw_doc.get("origin") or "")
    if not origin and url:
        u = urlsplit(url)
        origin = "%s://%s" % (u.scheme, u.netloc) if u.scheme and u.netloc else ""
    kind = str(raw_doc.get("kind") or "docx")
    title = (_docx_title(blocks, root_id, str(raw_doc.get("title") or ""), users) or "Untitled")[:2000]
    authority = raw_doc.get("authority")
    partial = bool(raw_doc.get("partial"))

    visited = set()
    budget = [0]

    def children_of(d, depth):
        raw_nodes = []
        for cid in _strs(d.get("children")):
            raw_nodes.extend(convert(cid, depth + 1))
        # Merge consecutive lists with the same `ordered` flag.
        merged = []
        for node in raw_nodes:
            if (merged and merged[-1].get("kind") == "list" and node.get("kind") == "list"
                    and merged[-1].get("ordered") == node.get("ordered")
                    and len(merged[-1].get("items") or []) + len(node.get("items") or []) <= 2000):
                merged[-1]["items"].extend(node.get("items") or [])
            else:
                merged.append(node)
        return merged

    def convert(bid, depth=0):
        if not bid or bid in visited or depth > MAX_DEPTH or budget[0] >= MAX_BLOCKS:
            return []
        visited.add(bid)
        budget[0] += 1
        blk = _obj(blocks.get(bid))
        if not blk:
            return []
        d = _obj(blk.get("data"))
        if d.get("hidden") is True:
            return []
        btype = str(d.get("type") or "unknown")
        runs = _block_runs(d, users)
        parts = _runs_to_messaging_parts(runs)
        block_id = str(bid)[:200]

        if btype == "page":
            return children_of(d, depth)
        if re.fullmatch(r"heading[1-9]", btype):
            level = max(1, min(6, int(btype[-1])))
            return [{"id": block_id, "kind": "heading", "level": level, "parts": parts}] + children_of(d, depth)
        if btype == "text":
            return [{"id": block_id, "kind": "paragraph", "parts": parts}] + children_of(d, depth)
        if btype in ("bullet", "ordered", "todo"):
            item_parts = parts
            if btype == "todo":
                prefix = "☑ " if d.get("done") is True else "☐ "
                item_parts = [{"kind": "text", "text": prefix}] + parts
            item_block = {"id": block_id, "kind": "paragraph", "parts": item_parts}
            nested = children_of(d, depth)
            if nested:
                item_block["items"] = nested[:2000]
            return [{"kind": "list", "ordered": btype == "ordered", "items": [item_block]}]
        if btype in ("quote_container", "quote"):
            items = ([{"kind": "paragraph", "parts": parts}] if parts else []) + children_of(d, depth)
            return [{"id": block_id, "kind": "quote", "items": items[:2000]}]
        if btype == "callout":
            items = children_of(d, depth)
            if parts:
                items = [{"kind": "paragraph", "parts": parts}] + items
            return [{"id": block_id, "kind": "callout", "items": items[:2000]}]
        if btype == "divider":
            return [{"id": block_id, "kind": "divider"}]
        if btype == "code":
            code_text = runs_plain_text(runs)[:20000]
            node = {"id": block_id, "kind": "code",
                    "parts": [{"kind": "text", "text": code_text}] if code_text else []}
            lang = str(d.get("language") or "").strip()[:40]
            if lang:
                node["language"] = lang
            return [node]
        if btype == "bookmark":
            bm = _obj(d.get("bookmark"))
            href = safe_doc_link(bm.get("url"))
            if href:
                return [{"id": block_id, "kind": "embed",
                         "title": str(bm.get("title") or href)[:500], "url": href[:2000]}]
        if btype == "image":
            img = _obj(d.get("image"))
            img_token = str(img.get("token") or "")
            if not MEDIA_TOKEN_RE.fullmatch(img_token):
                cap = _image_caption(img, users)
                return [{"id": block_id, "kind": "paragraph",
                         "parts": [{"kind": "text", "text": ("[Image: %s]" % cap if cap else "[Image]")[:2000]}]}]
            media = "media/doc/%s?%s" % (
                quote(img_token, safe=""), _media_query(root_id, bid, origin, "doc" if kind == "docs" else "docx"))
            img_obj = {"media": media[:2000]}
            if str(img.get("width") or "").isdigit() and int(img["width"]) >= 0:
                img_obj["width"] = int(img["width"])
            if str(img.get("height") or "").isdigit() and int(img["height"]) >= 0:
                img_obj["height"] = int(img["height"])
            return [{"id": block_id, "kind": "image", "image": img_obj}]
        if btype == "table":
            cells = _obj(d.get("cell_set"))
            columns = _strs(d.get("columns_id"))
            rows = _strs(d.get("rows_id"))[:500]
            table_rows = []
            for row_id in rows:
                out_row = []
                for col_id in columns:
                    cell = _obj(cells.get(row_id + col_id))
                    cell_blocks = convert(str(cell.get("block_id") or ""), depth + 1)
                    if cell_blocks:
                        if len(cell_blocks) == 1:
                            out_row.append(cell_blocks[0])
                        else:
                            # Flatten multi-block cell into a paragraph carrying joined parts so schema matches MessagingDocBlock.
                            joined = []
                            for cb in cell_blocks:
                                if joined:
                                    joined.append({"kind": "text", "text": "\n"})
                                joined.extend(cb.get("parts") or [])
                            out_row.append({"kind": "paragraph", "parts": joined[:2000]})
                    else:
                        out_row.append({"kind": "paragraph", "parts": []})
                table_rows.append(out_row)
            return [{"id": block_id, "kind": "table", "rows": table_rows}]
        if btype in ("table_cell", "grid", "grid_column", "synced_source", "synced_reference", "view"):
            return children_of(d, depth)
        if btype == "file":
            fobj = _obj(d.get("file"))
            fname = str(fobj.get("name") or d.get("name") or "Attachment")
            return [{"id": block_id, "kind": "embed", "title": fname[:500]}]
        if parts:
            return [{"id": block_id, "kind": "paragraph", "parts": parts}] + children_of(d, depth)
        return children_of(d, depth)

    out = {
        "title": title,
        "url": url,
        "blocks": convert(root_id, 0)[:20000],
    }
    if isinstance(authority, dict):
        out["permission"] = {"copy": bool(authority.get("copy", True)), "export": bool(authority.get("export", True))}
    if partial:
        out["partial"] = True
    return out


def _runs_to_markdown(runs):
    out = []
    for r in runs:
        rk = r["kind"]
        if rk == "break":
            out.append("\n")
        elif rk == "mention":
            out.append(r.get("text") or "@user")
        elif rk == "link":
            href = r.get("href") or ""
            label = r.get("text") or href
            out.append("[%s](<%s>)" % (label, href) if href else label)
        else:
            text = r.get("text") or ""
            if not text:
                continue
            marks = r.get("marks") or ()
            if "code" in marks:
                text = "`%s`" % text.replace("`", "\\`")
            else:
                if "bold" in marks:
                    text = "**%s**" % text
                if "italic" in marks:
                    text = "*%s*" % text
                if "strike" in marks:
                    text = "~~%s~~" % text
            href = r.get("href") or ""
            if href:
                text = "[%s](<%s>)" % (text, href)
            out.append(text)
    return "".join(out)


def to_markdown(raw_doc, *, include_title=True, include_image_urls=True):
    """Render raw document payload to clean Markdown for `/documents/read?format=markdown` and `larkx_read_doc`."""
    blocks = _obj(raw_doc.get("blocks"))
    root_id = str(raw_doc.get("root_id") or raw_doc.get("token") or "")
    users = _obj(raw_doc.get("users"))
    url = str(raw_doc.get("url") or "")
    origin = str(raw_doc.get("origin") or "")
    if not origin and url:
        u = urlsplit(url)
        origin = "%s://%s" % (u.scheme, u.netloc) if u.scheme and u.netloc else ""
    kind = str(raw_doc.get("kind") or "docx")
    title = _docx_title(blocks, root_id, str(raw_doc.get("title") or ""), users) or "Untitled"

    visited = set()
    budget = [0]
    lines = []
    if include_title:
        lines.append("# " + title)
        if url:
            lines.append("[Source](<%s>)" % url)
        lines.append("")

    def render(bid, depth=0, indent=0):
        if not bid or bid in visited or depth > MAX_DEPTH or budget[0] >= MAX_BLOCKS:
            return
        visited.add(bid)
        budget[0] += 1
        blk = _obj(blocks.get(bid))
        if not blk:
            return
        d = _obj(blk.get("data"))
        if d.get("hidden") is True:
            return
        btype = str(d.get("type") or "unknown")
        runs = _block_runs(d, users)
        md_text = _runs_to_markdown(runs).strip()
        pad = "  " * indent

        if btype == "page":
            for cid in _strs(d.get("children")):
                render(cid, depth + 1, indent)
            return
        if re.fullmatch(r"heading[1-9]", btype):
            level = max(1, min(6, int(btype[-1])))
            lines.append("%s %s" % ("#" * level, md_text))
            lines.append("")
            for cid in _strs(d.get("children")):
                render(cid, depth + 1, indent)
            return
        if btype == "text":
            if md_text:
                lines.append(pad + md_text)
                lines.append("")
            for cid in _strs(d.get("children")):
                render(cid, depth + 1, indent)
            return
        if btype in ("bullet", "ordered", "todo"):
            if btype == "ordered":
                marker = "1. "
            elif btype == "todo":
                marker = "- [x] " if d.get("done") is True else "- [ ] "
            else:
                marker = "- "
            lines.append(pad + marker + md_text)
            for cid in _strs(d.get("children")):
                render(cid, depth + 1, indent + 1)
            return
        if btype in ("quote_container", "quote", "callout"):
            if md_text:
                for qline in md_text.splitlines():
                    lines.append("> " + qline)
            sub_start = len(lines)
            for cid in _strs(d.get("children")):
                render(cid, depth + 1, 0)
            for idx in range(sub_start, len(lines)):
                if lines[idx] and not lines[idx].startswith("> "):
                    lines[idx] = "> " + lines[idx]
            lines.append("")
            return
        if btype == "divider":
            lines.append("---")
            lines.append("")
            return
        if btype == "code":
            lang = re.sub(r"[^A-Za-z0-9_+-]", "", str(d.get("language") or ""))
            code_body = runs_plain_text(runs)
            fence = "````" if "```" in code_body else "```"
            lines.append("%s%s" % (fence, lang))
            lines.append(code_body)
            lines.append(fence)
            lines.append("")
            return
        if btype == "bookmark":
            bm = _obj(d.get("bookmark"))
            href = safe_doc_link(bm.get("url"))
            if href:
                lines.append("[%s](<%s>)" % (bm.get("title") or href, href))
                lines.append("")
            return
        if btype == "image":
            img = _obj(d.get("image"))
            img_token = str(img.get("token") or "")
            alt = str(img.get("name") or _image_caption(img, users) or "image").replace("]", "")
            if include_image_urls and MEDIA_TOKEN_RE.fullmatch(img_token):
                src = "/api/v1/lark/raw/documents/media/%s?%s" % (
                    quote(img_token, safe=""), _media_query(root_id, bid, origin, "doc" if kind == "docs" else "docx"))
                lines.append("![%s](<%s>)" % (alt, src))
            else:
                lines.append("[%s]" % (alt or "Image"))
            lines.append("")
            return
        if btype == "table":
            cells = _obj(d.get("cell_set"))
            columns = _strs(d.get("columns_id"))
            rows = _strs(d.get("rows_id"))
            if columns and rows:
                rendered_rows = []
                for row_id in rows:
                    row_vals = []
                    for col_id in columns:
                        cell = _obj(cells.get(row_id + col_id))
                        cb_id = str(cell.get("block_id") or "")
                        cell_lines = []
                        cell_blk = _obj(blocks.get(cb_id))
                        for child_id in _strs(_obj(cell_blk.get("data")).get("children")):
                            child_blk = _obj(blocks.get(child_id))
                            t = _runs_to_markdown(_block_runs(_obj(child_blk.get("data")), users)).strip()
                            if t:
                                cell_lines.append(t)
                        row_vals.append("<br>".join(cell_lines).replace("|", "\\|"))
                    rendered_rows.append(row_vals)
                lines.append("| " + " | ".join(rendered_rows[0]) + " |")
                lines.append("| " + " | ".join("---" for _ in columns) + " |")
                for row_vals in rendered_rows[1:]:
                    lines.append("| " + " | ".join(row_vals) + " |")
                lines.append("")
            return
        if btype in ("table_cell", "grid", "grid_column", "synced_source", "synced_reference", "view"):
            for cid in _strs(d.get("children")):
                render(cid, depth + 1, indent)
            return
        if btype == "file":
            fobj = _obj(d.get("file"))
            fname = str(fobj.get("name") or d.get("name") or "Attachment")
            lines.append("[File: %s]" % fname)
            lines.append("")
            return
        if md_text:
            lines.append(pad + md_text)
            lines.append("")
        for cid in _strs(d.get("children")):
            render(cid, depth + 1, indent)

    render(root_id, 0, 0)
    return "\n".join(lines).strip()
