"""TRAE Lite DTOs to the plugin's own rows: stable ids, times, readable text, pending confirmations and safe links.

Field names, enums and paging follow the live read-only probe of lite.trae.cn (2026-12-20); what that probe could not
settle is marked "needs HAR" and kept behind one function each, so a capture changes one place.
"""
import datetime
import json
import re
import string
from html.parser import HTMLParser
from urllib.parse import parse_qsl, quote, urlencode, urlsplit, urlunsplit

from . import attachments as att
from . import redact

# conversation.kind: 1 Agent 1v1, 2 project group, 3 video project, 4 code project (live probe + route table).
KIND_NAMES = {1: "session", 2: "project", 3: "video", 4: "code"}
_KIND_PATHS = {"session": "/session/%s", "project": "/project/%s", "video": "/project-video/%s", "code": "/p/%s"}

# message.source: 1 a person, 2 an Agent or its events, 3 the group's system events.
SOURCE_HUMAN, SOURCE_AGENT, SOURCE_SYSTEM = 1, 2, 3
# Of an Agent's events only these are messages people read; thinking, tool calls and results, context compaction and
# session.status_idle are about 90% of the raw events and never stored.
READABLE_AGENT_TYPES = ("reply", "agent.card", "a2ui", "at_agent")
CARD_TYPES = ("agent.card", "a2ui")
# The marker an Agent writes when it calls on the owner; the sidebar shows such a conversation as 待确认.
OWNER_MARK = re.compile(r"\[[^\]]{0,20}\]\(at://owner\)")
# questions[].optionType that wait on the owner (static bundle); permission_request kinds the page accepts.
QUESTION_TYPES = ("permission_request", "select", "multi_select")
PERMISSION_KINDS = ("execute", "edit", "read", "network", "other")
# A question or card with one of these states is over (needs HAR: the exact field and values).
_OVER = ("answered", "approved", "rejected", "denied", "succeeded", "failed", "cancelled", "canceled", "expired",
         "permission-denied", "done", "resolved", "completed", "submitted")
# Query parameters that sign a short-lived link: never stored, never shown.
SIGNED_PARAMS = ("sign", "x-signature", "x-expires", "mstoken", "a_bogus", "x-bogus", "x-tos-signature",
                 "x-tos-credential", "x-amz-signature", "x-amz-credential", "x-amz-security-token", "token",
                 "access_key", "signature", "expires", "policy", "auth_key")

ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._:\-]{0,127}$")
TEXT_MOST = 4000
PREVIEW_MOST = 200
PERSONAL_ACCOUNT = "__personal_account__"
DEEPLINK_LEVELS = ("conversation", "message", "card")
DEEPLINK_REASONS = ("template_empty", "missing_ids", "invalid_template", "disabled")
_DEEPLINK_FIELDS = {"origin", "conversation_url", "sep", "session_id", "conversation_id", "message_id",
                    "interrupt_id", "question_id", "turn_id", "task_id", "agent_id", "workspace_id"}
_LEVEL_ZH = {"conversation": "会话级", "message": "消息级", "card": "卡片级"}


class BadBaseURL(ValueError):
    pass


def sid(v):
    """An upstream id as a string, or "" when it is not one (ids go into URLs, threads and SQL keys)."""
    if isinstance(v, bool) or v is None:
        return ""
    if isinstance(v, int):
        v = str(v)
    if not isinstance(v, str):
        return ""
    v = v.strip()
    return v if ID_RE.match(v) else ""


def to_ms(v):
    """A TRAE time (millisecond timestamp, as a string with agw-js-conv: str) in milliseconds; 0 when unreadable.
    Seconds are taken too, as some older fields are."""
    if isinstance(v, bool) or v is None:
        return 0
    try:
        n = int(float(v))
    except (TypeError, ValueError):
        return 0
    if n <= 0:
        return 0
    return n * 1000 if n < 100_000_000_000 else n


def rfc3339(ms):
    if not ms:
        return None
    return datetime.datetime.fromtimestamp(ms / 1000, tz=datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def one_line(s, most):
    s = " ".join(str(s or "").split())
    return s if len(s) <= most else s[: most - 1] + "…"


def clip(s, most=TEXT_MOST):
    s = str(s or "").strip()
    return s if len(s) <= most else s[: most - 1] + "…"


def strip_owner(s):
    return OWNER_MARK.sub("", s or "").strip()


def mentions_owner(s):
    return bool(OWNER_MARK.search(s or ""))


# links


def _netloc(host, port):
    """host[:port] with brackets for IPv6 literals; ``port`` is an already-validated int or None."""
    if ":" in host and not host.startswith("["):
        host = "[%s]" % host
    return host if not port else "%s:%d" % (host, port)


def origin(base_url):
    """The web origin of the configured base_url: https only (plain http only on loopback, for an offline mock)."""
    if not isinstance(base_url, str) or not base_url.strip():
        raise BadBaseURL("base_url 未填写")
    try:
        p = urlsplit(base_url.strip())
    except ValueError:
        raise BadBaseURL("base_url 不是网址")
    host = p.hostname or ""
    if p.username or p.password or p.query or p.fragment or p.path not in ("", "/"):
        raise BadBaseURL("base_url 只填协议和主机，不要带路径、账号、查询参数或片段")
    if p.scheme == "http" and host in ("127.0.0.1", "localhost", "::1"):
        pass
    elif p.scheme != "https" or not host:
        raise BadBaseURL("base_url 必须是 https 地址")
    try:
        port = p.port
    except ValueError:
        raise BadBaseURL("base_url 端口不合法")
    return "%s://%s" % (p.scheme, _netloc(host, port))


def link_conversation(org, kind, session_id):
    """The page of a conversation by its kind; an unknown kind opens as a project, as the web app does."""
    s = sid(session_id)
    if not s:
        return ""
    name = KIND_NAMES.get(kind, "project")
    return org + _KIND_PATHS[name] % quote(s, safe="")


def link_workspace(org, workspace_id):
    w = sid(workspace_id)
    return "%s/new-task?%s" % (org, urlencode({"workspaceId": w})) if w else ""


def link_agent(org, agent_id, main_session_id=""):
    """An Agent's 1v1 conversation when its main session is known, else its own page."""
    if sid(main_session_id):
        return link_conversation(org, 1, main_session_id)
    a = sid(agent_id)
    return "%s/agent/%s" % (org, quote(a, safe="")) if a else ""


def strip_signed(u):
    """A link without the parameters that sign or authorize it, and without userinfo or fragment; "" when it is not
    an http(s) link at all (javascript:, file:, data: and the like), or when its port is malformed/out of range."""
    if not isinstance(u, str) or not u.strip():
        return ""
    try:
        p = urlsplit(u.strip())
    except ValueError:
        return ""
    if p.scheme not in ("https", "http") or not p.hostname:
        return ""
    q = [(k, v) for k, v in parse_qsl(p.query, keep_blank_values=True)
         if k.lower() not in SIGNED_PARAMS and not redact.is_secret_name(k)]
    try:
        port = p.port
    except ValueError:
        # A non-numeric/out-of-range port cannot be rebuilt as a trustworthy link; treat it as invalid so one bad URL
        # in a message can never abort scrub_text/parse_message.
        return ""
    return urlunsplit((p.scheme, _netloc(p.hostname, port), p.path, urlencode(q), ""))


def safe_link(u, org):
    """A link that may be handed to the model or the Inbox: on the configured origin, no userinfo, no credentials in
    the query, no fragment. Anything else is refused ("")."""
    if not isinstance(u, str) or not u:
        return ""
    try:
        p = urlsplit(u)
    except ValueError:
        return ""
    if p.username or p.password or p.fragment:
        return ""
    if "%s://%s" % (p.scheme, p.netloc) != org:
        return ""
    for k, _ in parse_qsl(p.query, keep_blank_values=True):
        if k.lower() in SIGNED_PARAMS or redact.is_secret_name(k):
            return ""
    return u


def template_placeholders(template):
    """The simple {name} fields a deeplink template may use, or None for malformed/unknown fields."""
    if not isinstance(template, str):
        return None
    fields = []
    try:
        parsed = string.Formatter().parse(template)
        for _, field, spec, conversion in parsed:
            if field is None:
                continue
            if field not in _DEEPLINK_FIELDS or spec or conversion:
                return None
            fields.append(field)
    except (ValueError, TypeError):
        return None
    return fields


def _has_sensitive_deeplink_param(p):
    """Checks query keys and a query-looking fragment segment, not just raw signature substrings."""
    queries = [p.query]
    fragment = p.fragment or ""
    if "?" in fragment:
        fragment = fragment.split("?", 1)[1]
    if fragment and ("=" in fragment or "?" in p.fragment):
        queries.append(fragment)
    for query in queries:
        for key, _ in parse_qsl(query, keep_blank_values=True):
            if key.lower() in SIGNED_PARAMS or redact.is_secret_name(key):
                return True
    return False


def _valid_deeplink(rendered, org):
    if not isinstance(rendered, str):
        return ""
    s = rendered.strip()
    if not s or any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in s) or att.has_signature_marker(s):
        return ""
    if s.startswith("/") and not s.startswith("//"):
        s = org + s
    try:
        p = urlsplit(s)
    except ValueError:
        return ""
    if p.scheme not in ("http", "https") or not p.hostname or p.username or p.password:
        return ""
    if att.origin_of(s) != att.origin_of(org):
        return ""
    if _has_sensitive_deeplink_param(p):
        return ""
    return s


def render_deeplink(org, template, conversation_url, ids):
    """Render one level. Returns (url, reason); reason is "" on success and one of the R3 codes otherwise."""
    template = template if isinstance(template, str) else ""
    if not template.strip():
        return "", "template_empty"
    fields = template_placeholders(template)
    if fields is None:
        return "", "invalid_template"
    ids = ids if isinstance(ids, dict) else {}
    for field in fields:
        if field not in ("origin", "conversation_url", "sep") and not str(ids.get(field) or ""):
            return "", "missing_ids"
    base = conversation_url if isinstance(conversation_url, str) else ""
    try:
        has_query = bool(urlsplit(base).query)
    except ValueError:
        has_query = False
    sep = "&" if has_query else "?"
    values = {k: quote(str(ids.get(k) or ""), safe="") for k in _DEEPLINK_FIELDS
              if k not in ("origin", "conversation_url", "sep")}
    values.update({"origin": org, "conversation_url": base, "sep": sep})
    try:
        rendered = template.format_map(values)
    except (KeyError, ValueError, IndexError):
        return "", "invalid_template"
    url = _valid_deeplink(rendered, org)
    return (url, "") if url else ("", "invalid_template")


def deeplink(org, config, conversation_url, ids):
    """The highest verified level allowed by deeplink_mode that can actually be rendered.

    Returns {url, url_precision} plus url_precision_reason when the result is below the configured mode.
    """
    mode = (config or {}).get("deeplink_mode") or "conversation"
    if mode not in DEEPLINK_LEVELS:
        mode = "conversation"
    message_tpl = (config or {}).get("deeplink_message_template") or ""
    card_tpl = (config or {}).get("deeplink_card_template") or ""
    out = {"url": conversation_url or "", "url_precision": "conversation"}
    if mode == "conversation":
        if message_tpl or card_tpl:
            out["url_precision_reason"] = "disabled"
        return out
    first_reason = ""
    if mode == "card":
        url, reason = render_deeplink(org, card_tpl, conversation_url, ids)
        if url:
            return {"url": url, "url_precision": "card"}
        first_reason = reason
    url, reason = render_deeplink(org, message_tpl, conversation_url, ids)
    if url:
        out = {"url": url, "url_precision": "message"}
        if first_reason or reason:
            out["url_precision_reason"] = first_reason or reason
        return out
    out["url"] = conversation_url or ""
    out["url_precision"] = "conversation"
    if first_reason or reason:
        out["url_precision_reason"] = first_reason or reason
    return out


def precision_zh(level):
    return _LEVEL_ZH.get(level or "conversation", "会话级")


# list_v35


def _at(raw):
    """conversation.at: {message_id, create_time} while an Agent waits on the owner, else None."""
    if not isinstance(raw, dict):
        return None
    mid = sid(raw.get("message_id"))
    if not mid:
        return None
    return {"message_id": mid, "at_ms": to_ms(raw.get("create_time"))}


def _last_msg(raw):
    if not isinstance(raw, dict):
        return None
    return {
        "message_id": sid(raw.get("message_id")),
        "preview": clip(strip_owner(scrub_text(raw.get("content_preview") or "")), 1000),
        "sender_claw_id": sid(raw.get("sender_claw_id")),
        "sender_name": one_line(scrub_text(raw.get("sender_claw_name") or ""), 80),
        "at_ms": to_ms(raw.get("create_time")),
    }


def parse_conversation(raw, workspace=None):
    """One conversation of list_v35 or conversation/mget, or None when it is not one (or deleted: status 0)."""
    if not isinstance(raw, dict):
        return None
    session_id = sid(raw.get("session_id"))
    if not session_id:
        return None
    if raw.get("status") == 0 or raw.get("status") == "0":
        return None
    try:
        kind = int(raw.get("kind") or 0)
    except (TypeError, ValueError):
        kind = 0
    ws = sid(raw.get("workspace_id")) or (workspace or {}).get("workspace_id", "")
    last = _last_msg(raw.get("last_msg"))
    last_ms = to_ms(raw.get("last_msg_time")) or (last or {}).get("at_ms", 0) or to_ms(raw.get("created_at"))
    try:
        unread = max(0, int(raw.get("unread_cnt") or 0))
    except (TypeError, ValueError):
        unread = 0
    run = raw.get("run_status")
    return {
        "group_id": session_id,
        "title": one_line(scrub_text(raw.get("name") or raw.get("claw_name")
                                     or (workspace or {}).get("name") or ""), 120),
        "kind": kind,
        "workspace_id": ws,
        "workspace_name": one_line(scrub_text((workspace or {}).get("name", "")), 120),
        "claw_id": sid(raw.get("claw_id")),
        "is_pinned": bool(raw.get("is_pin")) or bool((workspace or {}).get("is_pinned")),
        "is_agent_dm": kind == 1,
        "last_message_at_ms": last_ms,
        "unread": unread,
        "at": _at(raw.get("at")),
        "last_msg": last,
        "running": run == 1 or run == "1",
    }


def parse_workspace(raw):
    if not isinstance(raw, dict):
        return None
    wid = sid(raw.get("workspace_id"))
    if not wid:
        return None
    try:
        count = max(0, int(raw.get("conversation_count") or 0))
    except (TypeError, ValueError):
        count = 0
    ws = {"workspace_id": wid, "name": one_line(raw.get("name") or "", 120), "is_pinned": bool(raw.get("is_pin")),
          "conversation_count": count, "updated_at_ms": to_ms(raw.get("updated_at"))}
    convs = raw.get("conversations") if isinstance(raw.get("conversations"), list) else []
    ws["conversations"] = [c for c in (parse_conversation(x, ws) for x in convs) if c]
    return ws


def parse_list_page(data):
    """A list_v35 page: (workspaces, conversations, has_more, next_cursor). object_type 1 is a workspace with its
    conversations inside, 2 a conversation of its own (an Agent 1v1, or a project group pinned by itself)."""
    if not isinstance(data, dict):
        raise ValueError("list_v35: no data")
    items = data.get("items")
    if items is None:
        items = []
    if not isinstance(items, list):
        raise ValueError("list_v35: items is not a list")
    workspaces, convs = [], []
    for it in items:
        if not isinstance(it, dict):
            continue
        if it.get("object_type") in (1, "1"):
            ws = parse_workspace(it.get("workspace"))
            if ws:
                workspaces.append(ws)
        elif it.get("object_type") in (2, "2"):
            c = parse_conversation(it.get("conversation"))
            if c:
                convs.append(c)
    return workspaces, convs, bool(data.get("has_more")), cursor_str(data.get("next_cursor"))


def merge_conversations(rows):
    """Conversations seen in several partitions are one: by session_id, the newest activity and any pin, workspace,
    claw or pending marker any of them carries."""
    out = {}
    for c in rows:
        have = out.get(c["group_id"])
        if have is None:
            out[c["group_id"]] = dict(c)
            continue
        if c["last_message_at_ms"] >= have["last_message_at_ms"]:
            for k in ("last_message_at_ms", "last_msg", "unread", "at", "running"):
                have[k] = c[k]
        have["is_pinned"] = have["is_pinned"] or c["is_pinned"]
        for k in ("workspace_id", "workspace_name", "claw_id", "title"):
            have[k] = have[k] or c[k]
        if not have["kind"]:
            have["kind"] = c["kind"]
    return list(out.values())


def cursor_str(v):
    """An upstream paging token kept as it is: a printable string of at most 512 characters, else ""."""
    if isinstance(v, int) and not isinstance(v, bool):
        v = str(v)
    if not isinstance(v, str) or len(v) > 512 or any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in v) \
            or att.has_signature_marker(v):
        return ""
    return v


# messages


_VOID = ("br", "img", "hr", "input", "meta", "link", "wbr", "source", "area", "col", "embed")


class _HTMLText(HTMLParser):
    """A person's message is HTML: its text, with each .at-mention-wrapper chip as @name."""

    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.out = []
        self.images = []  # {name, url}: url stays in memory only for an on-demand backcheck
        self._hidden = 0  # inside script/style
        self._chip = 0  # depth inside a mention chip whose name was written already

    def handle_starttag(self, tag, attrs):
        if self._chip:
            if tag not in _VOID:
                self._chip += 1
            return
        a = dict(attrs)
        if "at-mention-wrapper" in (a.get("class") or "").split() and a.get("data-name"):
            self.out.append("@" + a["data-name"])
            if tag not in _VOID:
                self._chip = 1
            return
        if tag == "img" and not self._hidden:
            name = att.clean_name(a.get("alt") or a.get("data-name") or "内联图片", 80)
            if name == "附件":
                name = "内联图片"
            self.images.append({"name": name, "url": a.get("src") or a.get("data-src") or ""})
            self.out.append("[图片：%s]" % name)
            return
        if tag in ("script", "style"):
            self._hidden += 1
        elif tag in ("br", "p", "div", "li") and self.out and not self.out[-1].endswith("\n"):
            self.out.append("\n")

    def handle_endtag(self, tag):
        if self._chip:
            self._chip -= 1
        elif tag in ("script", "style") and self._hidden:
            self._hidden -= 1

    def handle_data(self, data):
        if not self._chip and not self._hidden:
            self.out.append(data)


def html_text(s):
    return parse_html(s)[0]


def parse_html(s):
    """A person's HTML as text plus its inline images; tag attributes (where signatures live) never reach text."""
    if "<" not in (s or ""):
        return (s or "").strip(), []
    p = _HTMLText()
    try:
        p.feed(s)
        p.close()
    except Exception:
        return re.sub(r"<[^>]*>", "", s).strip(), []
    text = "".join(p.out)
    text = re.sub(r"[ \t]*\n[ \t\n]*", "\n", text).strip()
    return text, p.images


_MD_IMAGE = re.compile(r"!\[([^\]]*)\]\(\s*(<[^>\n]*>|[^)\s]+)(?:\s+[\"'][^)\n]*[\"'])?\s*\)")
_MD_LINK = re.compile(r"(?<!!)\[([^\]]*)\]\(\s*(<[^>\n]*>|[^)\s]+)(?:\s+[\"'][^)\n]*[\"'])?\s*\)")
_BARE_URL = re.compile(r"(?i)\bhttps?://[^\s<>()\[\]\"']+")
_UNSAFE_SCHEME = re.compile(r"(?i)\b(?:javascript|data|file|vbscript):[^\s<>]*")
_HTML_IMG = re.compile(r"(?is)<img\b[^>]*>")
_ANY_TAG = re.compile(r"(?s)<[^>]{0,4000}>")


def _attr(tag, name):
    m = re.search(r"(?is)\b" + re.escape(name) + r"\s*=\s*(?:\"([^\"]*)\"|'([^']*)'|([^\s>]+))", tag)
    if not m:
        return ""
    return next((x for x in m.groups() if x is not None), "")


def _http_url(u):
    u = (u or "").strip().strip("<>")
    try:
        p = urlsplit(u)
    except ValueError:
        return ""
    if p.scheme not in ("http", "https") or not p.hostname or p.username or p.password:
        return ""
    return u


def _safe_link_url(u):
    u = _http_url(u)
    if not u or att.has_signature_marker(u):
        return ""
    clean = strip_signed(u)
    if not clean or att.has_signature_marker(clean):
        return ""
    return clean


def _image_name(alt):
    name = att.clean_name(alt or "内联图片", 80)
    return "内联图片" if name == "附件" else name


def _scrub_markdown(s, collect_images=True):
    """Removes image URLs and unsafe/signed link destinations while keeping readable labels.

    Returns (text, images); images hold names only, except the separate raw extractor used by an on-demand
    backcheck.  The returned text is safe to persist and to hand to the hub.
    """
    if not isinstance(s, str):
        return "", []
    images = []

    def image_repl(m):
        name = _image_name(m.group(1))
        url = _http_url(m.group(2))
        if collect_images and url:
            images.append({"name": name})
        return "[图片：%s]" % name

    def link_repl(m):
        label = m.group(1)
        if (m.group(2) or "").strip().strip("<>") == "at://owner":
            return m.group(0)  # kept until mentions_owner/strip_owner has classified it
        url = _safe_link_url(m.group(2))
        return "[%s](%s)" % (label, url) if url else label

    def html_img_repl(m):
        tag = m.group(0)
        name = _image_name(_attr(tag, "alt") or _attr(tag, "data-name"))
        url = _http_url(_attr(tag, "src") or _attr(tag, "data-src"))
        if collect_images and url:
            images.append({"name": name})
        return "[图片：%s]" % name

    def other_tag_repl(m):
        tag = m.group(0)
        return "" if att.has_signature_marker(tag) else tag

    def bare_repl(m):
        raw = m.group(0)
        trailing = ""
        while raw and raw[-1] in ".,;:!?，。；：！？、":
            trailing = raw[-1] + trailing
            raw = raw[:-1]
        url = _safe_link_url(raw)
        return (url if url else "[链接已移除]") + trailing

    s = _MD_IMAGE.sub(image_repl, s)
    s = _MD_LINK.sub(link_repl, s)
    s = _HTML_IMG.sub(html_img_repl, s)
    s = _ANY_TAG.sub(other_tag_repl, s)
    s = _BARE_URL.sub(bare_repl, s)
    s = _UNSAFE_SCHEME.sub("", s)
    return s, images


def scrub_text(s):
    return _scrub_markdown(s, collect_images=False)[0]


def _markdown_image_dests(text):
    out = []
    for m in _MD_IMAGE.finditer(text or ""):
        url = _http_url(m.group(2))
        if url:
            out.append(url)
    for m in _HTML_IMG.finditer(text or ""):
        tag = m.group(0)
        url = _http_url(_attr(tag, "src") or _attr(tag, "data-src"))
        if url:
            out.append(url)
    return out


def inline_image_urls(raw):
    """Fresh inline URLs from a just-fetched raw message; never called during sync and never persisted."""
    if not isinstance(raw, dict):
        return []
    source = raw.get("source")
    if source == SOURCE_HUMAN:
        _, images = parse_html(raw.get("content") if isinstance(raw.get("content"), str) else "")
        return [u for u in (_http_url(x.get("url")) for x in images) if u]
    if source == SOURCE_AGENT:
        mtype = raw.get("message_type") or ""
        if mtype == "reply":
            text = reply_text(raw.get("content"))
        elif mtype == "at_agent":
            c = raw.get("content")
            text = reply_text(c) or (c if isinstance(c, str) and _json(c) is None else "")
        else:
            return []
        return _markdown_image_dests(text)
    return []


def _json(v):
    if isinstance(v, (dict, list)):
        return v
    if isinstance(v, str) and v[:1] in ("{", "["):
        try:
            return json.loads(v)
        except ValueError:
            return None
    return None


def _dig(obj, *path):
    for k in path:
        if not isinstance(obj, dict):
            return None
        obj = obj.get(k)
    return obj


def reply_text(content):
    """An Agent reply: JSON.parse(content).message_data.reply.content (Markdown)."""
    j = _json(content)
    t = _dig(j, "message_data", "reply", "content")
    if isinstance(t, str):
        return t
    return content if isinstance(content, str) and j is None else ""


def cards_of(msg):
    """The interaction cards of an agent.card / a2ui message: content_v2.session.final.agent_card_event.cards[]."""
    for raw in (msg.get("content_v2"), msg.get("content")):
        cards = _dig(_json(raw), "session", "final", "agent_card_event", "cards")
        if isinstance(cards, list):
            return [c for c in cards if isinstance(c, dict)]
    return []


def _strings(obj, keys, out, depth=0):
    if depth > 6 or len(out) > 20:
        return
    if isinstance(obj, dict):
        for k, v in obj.items():
            if k in keys and isinstance(v, str) and v.strip():
                out.append(v.strip())
            elif isinstance(v, (dict, list)):
                _strings(v, keys, out, depth + 1)
    elif isinstance(obj, list):
        for v in obj[:20]:
            _strings(v, keys, out, depth + 1)


def _card_text(card):
    out = []
    _strings(card, ("title", "header", "question", "text", "content", "description", "label", "command"), out)
    seen, uniq = set(), []
    for s in out:
        if s not in seen:
            seen.add(s)
            uniq.append(s)
    return "\n".join(uniq)


def _over(obj):
    for k in ("status", "state", "result"):
        v = obj.get(k)
        if isinstance(v, str) and v.strip().lower() in _OVER:
            return True
    return any(obj.get(k) not in (None, "", [], {}) for k in ("answer", "answers", "selected", "selected_option",
                                                              "selectedOptionIds", "user_choice", "resolved_at"))


def _questions(obj, out, depth=0):
    """questions[] anywhere in a message, held to what the web app itself accepts: id, header, question, a known
    optionType, two or more options with distinct ids and labels."""
    if depth > 8 or len(out) > 20:
        return
    if isinstance(obj, dict):
        qs = obj.get("questions")
        if isinstance(qs, list):
            for q in qs:
                parsed = _question(q)
                if parsed:
                    out.append(parsed)
        for k, v in obj.items():
            if k != "questions":
                _questions(_json(v) if isinstance(v, str) else v, out, depth + 1)
    elif isinstance(obj, list):
        for v in obj[:50]:
            _questions(v, out, depth + 1)


def _question(q):
    if not isinstance(q, dict):
        return None
    qid, header, question = sid(q.get("id")), str(q.get("header") or "").strip(), str(q.get("question") or "").strip()
    otype = str(q.get("optionType") or "").strip()
    opts = q.get("options") if isinstance(q.get("options"), list) else []
    ids = [str(o.get("optionId") or "").strip() for o in opts if isinstance(o, dict) and o.get("label")]
    if not qid or not header or not question or otype not in QUESTION_TYPES or len(ids) < 2 or len(ids) != len(opts) \
            or len(set(ids)) != len(ids) or "" in ids:
        return None
    kind = str(q.get("kind") or "").strip()
    if otype == "permission_request" and kind and kind not in PERMISSION_KINDS:
        return None
    if _over(q):
        return None
    detail = question
    if q.get("command"):
        detail += "\n" + one_line(redact.text(str(q["command"]), 300), 300)
    return {"id": qid, "kind": otype if otype != "permission_request" else (kind or "permission"),
            "title": one_line(header, 120), "detail": clip(detail, 1000)}


def raw_link_ids(raw):
    """Only IDs actually present in the upstream message; task_id never substitutes session/conversation."""
    if not isinstance(raw, dict):
        return {"conversation_id": "", "turn_id": "", "task_id": ""}
    conversation_id = sid(raw.get("conversation_id"))
    if conversation_id == "0":
        conversation_id = ""
    turn_id = sid(raw.get("turn_id"))
    if not turn_id:
        for raw_value in (raw.get("content_v2"), raw.get("content")):
            turn_id = sid(_dig(_json(raw_value), "session", "turn_id"))
            if turn_id:
                break
    return {"conversation_id": conversation_id, "turn_id": turn_id, "task_id": sid(raw.get("task_id"))}


def pending_in(msg):
    """The confirmations a readable message asks of the owner: its interrupt cards (render custom with an
    interrupt_id), each with the questions inside it, and questions[] outside any card. Each is
    {key, kind, title, detail, conversation_id, interrupt_id, question_id, turn_id, task_id}."""
    found, covered = [], set()
    ids = raw_link_ids(msg)
    for card in cards_of(msg):
        inner = []
        _questions(card, inner)
        for q in card.get("questions") or []:
            if isinstance(q, dict) and sid(q.get("id")):
                covered.add(sid(q.get("id")))  # answered or not, a card's question is the card's
        iid = sid(card.get("interrupt_id"))
        if card.get("render") != "custom" or not iid or _over(card):
            continue
        if inner:
            title, kind = inner[0]["title"], inner[0]["kind"]
            detail = "\n".join(q["detail"] for q in inner)
        else:
            text = _card_text(card)
            title, kind, detail = (text.split("\n", 1)[0] if text else "Agent 等待确认"), "card", text
        qid = inner[0].get("id", "") if inner else ""
        found.append({"key": "card:" + iid, "kind": kind, "title": one_line(scrub_text(title), 120),
                      "detail": clip(scrub_text(detail), 1000),
                      "conversation_id": ids["conversation_id"], "interrupt_id": iid, "question_id": qid,
                      "turn_id": ids["turn_id"], "task_id": ids["task_id"]})
    qs = []
    for raw in (msg.get("content_v2"), msg.get("content"), msg.get("extra")):
        _questions(_json(raw) if isinstance(raw, str) else raw, qs)
    for q in qs:
        if q["id"] in covered:
            continue
        covered.add(q["id"])
        found.append({"key": "q:" + q["id"], "kind": q["kind"], "title": q["title"],
                      "detail": scrub_text(q["detail"]), "conversation_id": ids["conversation_id"],
                      "interrupt_id": "", "question_id": q["id"], "turn_id": ids["turn_id"],
                      "task_id": ids["task_id"]})
    return found


def _file_size(f):
    for k in ("size", "file_size", "size_bytes", "fileSize", "file_size_bytes"):
        if k in f:
            v = f.get(k)
            if isinstance(v, bool) or v is None:
                continue
            try:
                n = int(v)
            except (TypeError, ValueError):
                continue
            return n if n > 0 else None  # 0 is the upstream sentinel for "unknown", not a real size here.
    return None


def _file_entry(f, message_id, owner_id, thread_id, sent_at_ms, ordinal, is_reference):
    if not isinstance(f, dict):
        return None
    raw_name = f.get("file_name") or f.get("fileName") or ""
    extra_type = f.get("file_extra_type") or f.get("fileExtraType") or ""
    if att.ignored_file(str(raw_name), extra_type):
        return None
    name = att.clean_name(raw_name, 120)
    kind, mime, downloadable = att.classify(name)
    uri = att.clean_locator(f.get("file_uri") or f.get("fileUri"))
    key = att.attachment_key(uri, name, ordinal)
    a = {
        "id": key, "key": key, "ordinal": ordinal, "kind": kind, "name": name, "mime": mime,
        "size": _file_size(f), "ref": att.ref_for(message_id, key), "downloadable": downloadable,
        "is_reference": bool(is_reference), "message_id": message_id, "owner_message_id": owner_id,
        "thread_id": thread_id, "sent_at_ms": sent_at_ms, "source": "file", "inline_index": -1,
    }
    locator = {"message_id": message_id, "key": key, "file_uri": uri} if uri else None
    return a, locator


def parse_attachments(raw, message_id, thread_id, at_ms, inline_images=None):
    """Direct files, one layer of reference files, and inline image descriptions.

    The returned attachment rows never contain file_url/thumb_url/file_uri.  locators are a separate, internal list
    consumed by the store's isolated locator table.
    """
    attachments, locators = [], []
    direct_count = 0

    def add_files(files, orig_mid, orig_thread, orig_ms, is_reference):
        nonlocal direct_count
        seen = set()
        for index, f in enumerate(files if isinstance(files, list) else []):
            entry = _file_entry(f, orig_mid, message_id, orig_thread, orig_ms, index, is_reference)
            if entry is None:
                continue
            a, loc = entry
            if (orig_mid, a["key"]) in seen:
                continue
            seen.add((orig_mid, a["key"]))
            attachments.append(a)
            if loc:
                locators.append(loc)
            if not is_reference:
                direct_count = max(direct_count, index + 1)

    add_files(raw.get("files"), message_id, thread_id, at_ms, False)
    ref = raw.get("reference_message")
    if isinstance(ref, dict):
        ref_mid = sid(ref.get("id"))
        if ref_mid:
            ref_thread = sid(ref.get("conversation_id")) or thread_id
            if ref_thread == "0":
                ref_thread = thread_id
            ref_ms = to_ms(ref.get("create_time")) or at_ms
            add_files(ref.get("files"), ref_mid, ref_thread, ref_ms, True)
    for i, image in enumerate(inline_images or []):
        name = _image_name((image or {}).get("name"))
        ordinal = direct_count + i
        key = att.attachment_key("", name, ordinal)
        kind, mime, downloadable = att.classify(name)
        if kind != "image":
            kind, mime, downloadable = "image", "image/*", True
        attachments.append({
            "id": key, "key": key, "ordinal": ordinal, "kind": "image", "name": name,
            "mime": mime if mime.startswith("image/") else "image/*", "size": None,
            "ref": att.ref_for(message_id, key), "downloadable": True, "is_reference": False,
            "message_id": message_id, "owner_message_id": message_id, "thread_id": thread_id,
            "sent_at_ms": at_ms, "source": "inline", "inline_index": i,
        })
    return attachments, locators


def _files(raw):
    """The old names-only helper, kept for callers/tests; new code uses parse_attachments."""
    out = []
    for f in raw if isinstance(raw, list) else []:
        if not isinstance(f, dict):
            continue
        name = str(f.get("file_name") or f.get("fileName") or "")
        if att.ignored_file(name, f.get("file_extra_type") or f.get("fileExtraType") or ""):
            continue
        out.append(att.clean_name(name, 120))
    return out


def parse_message(raw, keep_locators=False):
    """A message/list entry as a row, or None when it is not one people read (an Agent's thinking, tool calls,
    tool results, context compaction, end-of-turn signals: dropped before they are stored).

    Every entry, readable or not, still moves the sync watermarks: the caller reads raw_ms() of each."""
    if not isinstance(raw, dict):
        return None
    mid = sid(raw.get("id"))
    at_ms = to_ms(raw.get("create_time"))
    if not mid or not at_ms:
        return None
    try:
        source = int(raw.get("source") or 0)
    except (TypeError, ValueError):
        source = 0
    mtype = raw.get("message_type") or ""
    if not isinstance(mtype, str):
        mtype = ""
    sender = raw.get("sender") if isinstance(raw.get("sender"), dict) else {}
    try:
        user_type = int(sender.get("user_type") or 0)
    except (TypeError, ValueError):
        user_type = 0
    pending = []
    inline_images = []
    if source == SOURCE_HUMAN:
        text, html_images = parse_html(raw.get("content") if isinstance(raw.get("content"), str) else "")
        typ = "TEXT"
        inline_images = [{"name": im["name"]} for im in html_images if _http_url(im.get("url"))]
    elif source == SOURCE_AGENT and mtype == "reply":
        text, inline_images = _scrub_markdown(reply_text(raw.get("content")))
        typ = "TEXT"
    elif source == SOURCE_AGENT and mtype in CARD_TYPES:
        pending = pending_in(raw)
        text = "\n".join(p["title"] + ("\n" + p["detail"] if p["detail"] and p["detail"] != p["title"] else "")
                         for p in pending) or "\n".join(_card_text(c) for c in cards_of(raw))
        text, typ = "[待确认卡片] " + (text or "Agent 发来交互卡片"), "CARD"
    elif source == SOURCE_AGENT and mtype == "at_agent":
        c = raw.get("content")
        text, inline_images = _scrub_markdown(reply_text(c) or (c if isinstance(c, str) and _json(c) is None else ""))
        typ = "TEXT"
    elif source == SOURCE_SYSTEM:
        c = raw.get("content")
        text, typ = (c if isinstance(c, str) and _json(c) is None else ""), "SYSTEM"
    else:
        return None
    if source != SOURCE_AGENT or mtype not in CARD_TYPES:
        pending = pending_in(raw) if source == SOURCE_AGENT else []
    ids = raw_link_ids(raw)
    thread_id = ids["conversation_id"]
    text = scrub_text(text)
    attachments, locators = parse_attachments(raw, mid, thread_id, at_ms, inline_images)
    direct_names = [a["name"] for a in attachments if a["source"] == "file" and not a["is_reference"]]
    ref_names = [a["name"] for a in attachments if a["source"] == "file" and a["is_reference"]]
    if direct_names:
        text = (text + "\n" if text else "") + " ".join("[文件：%s]" % f for f in direct_names)
    if ref_names:
        text = (text + "\n" if text else "") + " ".join("[引用文件：%s]" % f for f in ref_names)
    mentioned = mentions_owner(text)
    members = raw.get("at_members") if isinstance(raw.get("at_members"), list) else []
    first_pending = pending[0] if pending else {}
    link_ids = {"conversation_id": thread_id, "turn_id": ids["turn_id"], "task_id": ids["task_id"],
                "interrupt_id": first_pending.get("interrupt_id", ""),
                "question_id": first_pending.get("question_id", "")}
    row = {
        "message_id": mid,
        "thread_id": thread_id,
        "conversation_id": thread_id,
        "parent_id": sid(_dig(raw, "reference_message", "id")) or "",
        "sender_id": sid(sender.get("claw_id") if user_type == 2 else sender.get("user_id")) or "",
        "sender_kind": "agent" if user_type == 2 or source == SOURCE_AGENT else ("system" if source == SOURCE_SYSTEM
                                                                                 else "person"),
        "sender_name": one_line(scrub_text(sender.get("nickname") or ("系统" if source == SOURCE_SYSTEM else "")), 80),
        "is_human": source == SOURCE_HUMAN and user_type in (0, 1),
        "mentioned": mentioned,
        "mentioned_all": any(isinstance(m, dict) and m.get("user_type") in (0, "0") for m in members),
        "type": typ,
        "message_type": mtype or ("human" if source == SOURCE_HUMAN else ""),
        "text": clip(strip_owner(text) if mentioned else text),
        "sent_at_ms": at_ms,
        "pending": pending,
        "files": [a["name"] for a in attachments if a["source"] == "file"],
        "attachments": attachments,
        "interrupt_id": link_ids["interrupt_id"],
        "question_id": link_ids["question_id"],
        "turn_id": ids["turn_id"],
        "task_id": ids["task_id"],
        "link_ids": link_ids,
    }
    if keep_locators:
        # Only the scheduler's store path and an on-demand backcheck ask for this; tool output never receives it.
        row["_locators"] = locators
    return row


def raw_ms(raw):
    return to_ms(raw.get("create_time")) if isinstance(raw, dict) else 0


# agents


def parse_agent(raw):
    """agent/list: agent_id, agent_name, main_session_id, framework, deploy_type, is_main, description."""
    if not isinstance(raw, dict) or raw.get("is_deleted") in (True, 1, "1"):
        return None
    aid = sid(raw.get("agent_id"))
    if not aid:
        return None
    try:
        deploy = int(raw.get("deploy_type") or 0)
    except (TypeError, ValueError):
        deploy = 0
    return {"agent_id": aid, "name": one_line(scrub_text(raw.get("agent_name") or ""), 80),
            "main_session_id": sid(raw.get("main_session_id")),
            "framework": one_line(raw.get("framework") or "", 40),
            "deploy_type": deploy, "is_main": bool(raw.get("is_main"))}


# agent/get_status: 1 and 2 are ready, 4 failed (front-end enum); anything else is not known.
STATUS_ONLINE = (1, 2)
STATUS_FAILED = (4,)


def agent_status(v):
    try:
        n = int(v)
    except (TypeError, ValueError):
        return "unknown", ""
    if n in STATUS_ONLINE:
        return "online", "status_%d" % n
    if n in STATUS_FAILED:
        return "failed", "status_%d" % n
    return "unknown", "status_%d" % n


def session_runtime(v):
    """conversation/mget status: 1 running, 2 idle."""
    if v in (1, "1"):
        return "running"
    if v in (2, "2"):
        return "idle"
    return ""
