"""A read-only client of TRAE Lite's web API (lite.trae.cn): the endpoints, headers and paging of the live probe.

Every call is a POST of JSON with the session cookie the user imported, one at a time, 600–1200 ms apart. Nothing here
writes upstream. Errors are sorted into what the scheduler does about them; none carries a cookie, a body or a URL
with a query in it.
"""
import json
import random
import re
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from email.utils import parsedate_to_datetime

from . import normalizer, redact

# Business code of "not signed in" (static bundle: 0x29b955e6).
CODE_NOT_SIGNED_IN = 700012006
GET_STATUS_MOST = 10  # agent/get_status refuses more ids than this (code 70001)
RESPONSE_MOST = 8 * 1024 * 1024
USER_AGENT = "Mozilla/5.0 (compatible; persona-traelite/0.1)"
# Signals of a human-verification challenge in place of an answer (needs HAR: the exact header and codes).
_CHALLENGE_HEADERS = ("x-vc-bdturing-parameters", "bdturing-verify", "x-tt-verify", "x-ms-verify")
_CHALLENGE_WORDS = ("captcha", "bdturing", "verify_center", "verifycenter", "secsdk", "验证码", "安全验证", "人机验证")
_CHALLENGE_CODES = ()  # no business code is known to mean a challenge yet (needs HAR)
FRONTIER_KEY_PATH = "/api/coze_claw/resource/get_frontier_key"
_COOKIE_NAME = re.compile(r"^[!#$%&'*+\-.^_`|~0-9A-Za-z]{1,128}$")


class PassportReply:
    """A passport answer before business-code handling: QR endpoints use their own status vocabulary, and a 3xx may
    carry the confirmation cookies and a same-origin next location."""

    def __init__(self, status, headers, raw):
        self.status = status
        self.headers = headers
        self.raw = raw

    def json(self):
        try:
            doc = json.loads(self.raw.decode("utf-8"))
        except (ValueError, UnicodeDecodeError):
            return {}
        return doc if isinstance(doc, dict) else {}

    def location(self):
        try:
            return (self.headers or {}).get("Location") or ""
        except (AttributeError, TypeError):
            return ""


def set_cookie_values(headers):
    """All Set-Cookie header values; urllib's mapping collapses repeats, so get_all is used when available."""
    if headers is None:
        return []
    try:
        values = headers.get_all("Set-Cookie") or []
    except AttributeError:
        value = headers.get("Set-Cookie")
        values = [value] if value else []
    return [v for v in values if isinstance(v, str)]


def merge_cookie_header(current, set_cookies, now=None):
    """Merges Set-Cookie values into a Cookie request header by name. Max-Age=0, a past Expires and an empty value
    remove the name. Only the first pair of each Set-Cookie is used; Domain/Path do not widen the request scope
    because this client talks to one configured origin."""
    jar = []
    index = {}
    for part in (current or "").split(";"):
        name, eq, value = part.strip().partition("=")
        if eq and name and _COOKIE_NAME.match(name):
            if name not in index:
                index[name] = len(jar)
                jar.append([name, value.strip()])
    now = time.time() if now is None else now
    for raw in set_cookies or []:
        if not isinstance(raw, str) or any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in raw):
            continue
        pieces = raw.split(";")
        name, eq, value = pieces[0].strip().partition("=")
        if not eq or not _COOKIE_NAME.match(name):
            continue
        remove = not value.strip()
        for attr in pieces[1:]:
            key, _, av = attr.strip().partition("=")
            key, av = key.lower(), av.strip()
            if key == "max-age":
                try:
                    remove = remove or int(av) <= 0
                except ValueError:
                    pass
            elif key == "expires" and av:
                try:
                    when = parsedate_to_datetime(av)
                    if when is not None:
                        remove = remove or when.timestamp() <= now
                except (TypeError, ValueError, OverflowError):
                    pass
        if remove:
            if name in index:
                jar[index[name]] = None
        elif name in index:
            jar[index[name]] = [name, value.strip()]
        else:
            index[name] = len(jar)
            jar.append([name, value.strip()])
    return "; ".join("%s=%s" % tuple(item) for item in jar if item is not None)



class UpstreamError(Exception):
    """kind: auth (signed out), challenge (verification asked), rate_limited, forbidden, offline (network, timeout,
    5xx), changed (an answer of a shape this client does not know), api (a business error of one call)."""

    def __init__(self, kind, status=0, code=0, retry_after=0, path=""):
        super().__init__(kind)
        self.kind = kind
        self.status = status
        self.code = code
        self.retry_after = retry_after
        self.path = path
        self.safe_message = "%s %s status=%s code=%s" % (kind, path, status, code)


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    """A redirect is never followed: a cross-host one would leave the allowed host, and a same-host one to a login
    page means the session is over."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def parse_cookie(raw, allow_empty=False):
    """A pasted Cookie header (with or without its name) as the value to send; raises ValueError when it is not one.
    Only name=value pairs separated by ';' and nothing that could split a header. allow_empty is for the pre-login
    passport client, before QR confirmation has set any cookie."""
    if not isinstance(raw, str):
        raise ValueError("Cookie 不是文本")
    s = raw.strip()
    if s.lower().startswith("cookie:"):
        s = s[7:].strip()
    if not s:
        if allow_empty:
            return ""
        raise ValueError("Cookie 为空")
    if len(s) > 16384:
        raise ValueError("Cookie 为空或过长")
    if any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in s):
        raise ValueError("Cookie 里有换行或控制字符")
    pairs = []
    for part in s.split(";"):
        part = part.strip()
        if not part:
            continue
        name, eq, value = part.partition("=")
        name = name.strip()
        if not eq or not name or any(ch in name for ch in ' \t,"'):
            raise ValueError("Cookie 应为 name=value; name2=value2 的形式")
        pairs.append("%s=%s" % (name, value.strip()))
    if not pairs:
        raise ValueError("Cookie 为空")
    return "; ".join(pairs)


def cookie_value(cookie, name):
    for part in cookie.split(";"):
        k, _, v = part.strip().partition("=")
        if k == name:
            return v
    return ""


class Client:
    """One signed-in session against base_url. organization_id is the space the account works in (header
    x-coze-account); without it the server silently answers for the personal space. enterprise_id goes into list_v35."""

    def __init__(self, base_url, cookie, organization_id="", enterprise_id="", timeout=15.0, pace=(0.6, 1.2),
                 sleep=time.sleep, clock=time.monotonic, opener=None, on_cookie=None):
        self.origin = normalizer.origin(base_url)
        self._cookie = parse_cookie(cookie, allow_empty=True)
        org = (organization_id or "").strip()
        self._org = "" if org == normalizer.PERSONAL_ACCOUNT else normalizer.sid(org)
        self._enterprise = (enterprise_id or "").strip()[:128]
        self._timeout = timeout
        self._pace = pace
        self._sleep = sleep
        self._clock = clock
        self._last = None
        self._lock = threading.Lock()
        self._opener = opener or urllib.request.build_opener(_NoRedirect())
        self._on_cookie = on_cookie
        self.calls = 0  # how many requests went out (tests and the status tool read it)

    def cookie_header(self):
        with self._lock:
            return self._cookie

    def _wait_turn(self):
        if self._last is not None and self._pace[1] > 0:
            gap = random.uniform(*self._pace)
            left = self._last + gap - self._clock()
            if left > 0:
                self._sleep(left)

    def _headers(self, with_body):
        headers = {
            "Accept": "application/json",
            "agw-js-conv": "str",  # 64-bit ids come back as strings
            "x-coze-version": "3.5",
            "Origin": self.origin,
            "Referer": self.origin + "/",
            "User-Agent": USER_AGENT,
        }
        if self._cookie:
            headers["Cookie"] = self._cookie
        if with_body:
            headers["Content-Type"] = "application/json"
        if self._org:
            headers["x-coze-account"] = self._org
        return headers

    def _request(self, method, path, body=None, query=None):
        """One paced request; returns (status, headers, raw). HTTP error bodies are returned for classification,
        while connection failures become UpstreamError('offline'). Redirects are never followed automatically."""
        if query:
            if isinstance(query, str):
                path += ("&" if "?" in path else "?") + query
            else:
                path += ("&" if "?" in path else "?") + urllib.parse.urlencode(query)
        data = None
        if body is not None:
            data = json.dumps(body, separators=(",", ":")).encode()
        req = urllib.request.Request(self.origin + path, data=data, headers=self._headers(data is not None),
                                     method=method)
        self.calls += 1
        try:
            resp = self._opener.open(req, timeout=self._timeout)
        except urllib.error.HTTPError as e:
            return e.code, e.headers, _read(e)
        except (urllib.error.URLError, OSError, ValueError):
            raise UpstreamError("offline", path=path.split("?", 1)[0])
        with resp:
            return resp.getcode(), resp.headers, _read(resp)

    def post(self, path, body):
        """POST path with body; the answer's data. One request in flight, paced. Signature stays (path, body)."""
        with self._lock:
            self._wait_turn()
            try:
                status, headers, raw = self._request("POST", path, body=body)
                if status != 200:
                    return self._failed(path, status, headers, raw)
                return self._answer(path, headers, raw)
            finally:
                self._last = self._clock()

    def get(self, path, query=None):
        """A read-only GET of a normal /api or passport account endpoint, with business-code classification."""
        with self._lock:
            self._wait_turn()
            try:
                status, headers, raw = self._request("GET", path, query=query)
                if status != 200:
                    return self._failed(path, status, headers, raw)
                return self._answer(path, headers, raw)
            finally:
                self._last = self._clock()

    def passport_get(self, path, query=None):
        """A QR/passport GET before sign-in. QR status codes are left to passport_login.parse_qr_poll; only transport,
        429, challenges and 5xx are classified here. Set-Cookie values merge only on 2xx success and 3xx redirect
        responses, never on 401/403/other 4xx failures, and are not persisted until the business probe succeeds."""
        with self._lock:
            self._wait_turn()
            try:
                status, headers, raw = self._request("GET", path, query=query)
                if status == 429:
                    raise UpstreamError("rate_limited", status, retry_after=_retry_after(headers), path=path)
                if _is_challenge(headers, raw):
                    raise UpstreamError("challenge", status, path=path)
                if status >= 500:
                    raise UpstreamError("offline", status, path=path)
                if 200 <= status < 400:
                    self._merge_cookies(headers, notify=False)
                return PassportReply(status, headers, raw)
            finally:
                self._last = self._clock()

    def _merge_cookies(self, headers, notify):
        values = set_cookie_values(headers)
        if not values:
            return
        old = self._cookie
        try:
            new = merge_cookie_header(old, values)
        except (TypeError, ValueError):
            return
        if new == old:
            return
        self._cookie = new
        if notify and self._on_cookie is not None:
            try:
                self._on_cookie(new)
            except Exception:
                # A secret-store hiccup must not fail an otherwise successful read; the in-memory session still uses
                # the renewed cookie for this process.
                pass

    def _failed(self, path, status, headers, raw):
        path = path.split("?", 1)[0]
        if 300 <= status < 400:
            raise UpstreamError("auth", status, path=path)
        if status == 401:
            raise UpstreamError("auth", status, path=path)
        if status == 429:
            raise UpstreamError("rate_limited", status, retry_after=_retry_after(headers), path=path)
        if _is_challenge(headers, raw):
            raise UpstreamError("challenge", status, path=path)
        if status == 403:
            raise UpstreamError("forbidden", status, path=path)
        if status >= 500:
            raise UpstreamError("offline", status, path=path)
        raise UpstreamError("changed", status, path=path)

    def _answer(self, path, headers, raw):
        path = path.split("?", 1)[0]
        if _is_challenge(headers, b""):
            raise UpstreamError("challenge", 200, path=path)
        try:
            doc = json.loads(raw.decode("utf-8"))
        except (ValueError, UnicodeDecodeError):
            if _is_challenge(headers, raw):
                raise UpstreamError("challenge", 200, path=path)
            raise UpstreamError("changed", 200, path=path)
        if not isinstance(doc, dict):
            raise UpstreamError("changed", 200, path=path)
        try:
            code = int(doc.get("code") or 0)
        except (TypeError, ValueError):
            raise UpstreamError("changed", 200, path=path)
        if code == CODE_NOT_SIGNED_IN:
            raise UpstreamError("auth", 200, code, path=path)
        if code and (code in _CHALLENGE_CODES or _is_challenge({}, json.dumps(doc, ensure_ascii=False).encode()[:4096])):
            raise UpstreamError("challenge", 200, code, path=path)
        if code != 0:
            raise UpstreamError("api", 200, code, path=path)
        # A code=0 answer is a successful session response even if this caller does not understand its data shape.
        # Only 401, challenge, 5xx and business-error responses are excluded from sliding cookie renewal.
        self._merge_cookies(headers, notify=True)
        data = doc.get("data")
        if data is None:
            data = {}
        if not isinstance(data, dict):
            raise UpstreamError("changed", 200, path=path)
        return data

    def frontier_key(self):
        """GET the short-lived Frontier credential. The values stay in memory; errors name only the path."""
        data = self.get(FRONTIER_KEY_PATH)
        key = data.get("access_key")
        device = data.get("device_id")
        if not isinstance(key, (str, int)) or not isinstance(device, (str, int)):
            raise UpstreamError("changed", 200, path=FRONTIER_KEY_PATH)
        key, device = str(key), str(device)
        if not key or len(key) > 4096 or any(ord(ch) < 0x20 for ch in key) or not device or len(device) > 128 \
                or any(ord(ch) < 0x20 for ch in device):
            raise UpstreamError("changed", 200, path=FRONTIER_KEY_PATH)
        return key, device

    # the read-only endpoints

    def list_conversations(self, is_pin=None, is_project=None, limit=50, cursor="", workspace_id=""):
        """POST /api/bff/conversation/list_v35: one partition (pinned, Agents, projects) or one workspace's groups."""
        body = {"limit": int(limit)}
        if is_pin is not None:
            body["is_pin"] = bool(is_pin)
        if is_project is not None:
            body["is_project"] = bool(is_project)
        if cursor:
            body["cursor"] = cursor
        if workspace_id:
            body["workspace_id"] = workspace_id
        if self._enterprise:
            body["enterprise_id"] = self._enterprise
        return self.post("/api/bff/conversation/list_v35", body)

    def list_messages(self, session_id, cursor="", size=100, asc_mode=False, conversation_id=""):
        """POST /api/coze_claw/message/list. asc_mode false: older than cursor (strictly), newest first; true: newer
        than cursor (strictly), oldest first. cursor is a millisecond timestamp string."""
        body = {"session_id": session_id, "size": int(size), "asc_mode": bool(asc_mode), "need_reference": True}
        if cursor:
            body["cursor"] = cursor
        if conversation_id:
            body["conversation_id"] = conversation_id
        return self.post("/api/coze_claw/message/list", body)

    def get_urls(self, uris):
        """POST resource/get_url for object URIs; data.urls in the same order."""
        uris = [u for u in uris if isinstance(u, str) and u]
        if not uris:
            raise UpstreamError("changed", 200, path="/api/coze_claw/resource/get_url")
        data = self.post("/api/coze_claw/resource/get_url", {"uris": uris})
        urls = data.get("urls")
        if not isinstance(urls, list):
            raise UpstreamError("changed", 200, path="/api/coze_claw/resource/get_url")
        return [u if isinstance(u, str) else "" for u in urls]

    def get_url(self, file_uri):
        """One fresh signed URL for a file_uri.  Business-code errors already arrive as UpstreamError('api')."""
        path = "/api/coze_claw/resource/get_url"
        urls = self.get_urls([file_uri])
        if not urls or not urls[0]:
            raise UpstreamError("changed", 200, path=path)
        return urls[0]

    def find_message_by_time(self, session_id, message_id, create_time_ms, conversation_id=""):
        """The web app's initBackMessages lookup: two pages at cursor±1000, newest-first before and oldest-first
        after, merged and matched by exact message id.  This is only called for an attachment the user asked for."""
        try:
            center = int(create_time_ms)
        except (TypeError, ValueError):
            return None
        if not center:
            return None
        found = []
        for cursor, asc in ((str(center + 1000), False), (str(max(0, center - 1000)), True)):
            data = self.list_messages(session_id, cursor=cursor, size=50, asc_mode=asc,
                                      conversation_id=conversation_id)
            messages = data.get("messages")
            if messages is None:
                messages = []
            if not isinstance(messages, list):
                raise UpstreamError("changed", 200, path="/api/coze_claw/message/list")
            found.extend(m for m in messages if isinstance(m, dict))
        for raw in found:
            if normalizer.sid(raw.get("id")) == message_id:
                return raw
        return None

    def mget_conversations(self, session_ids):
        """POST /api/coze_claw/conversation/mget: live status (1 running, 2 idle), at and unread of some sessions."""
        return self.post("/api/coze_claw/conversation/mget", {
            "session_ids": list(session_ids),
            "option": {"with_at": True, "with_last_msg": True, "with_unread_cnt": True, "with_member_count": True}})

    def list_agents(self, cursor="", page_size=50):
        body = {"page_size": int(page_size)}
        if cursor:
            body["cursor"] = cursor
        return self.post("/api/coze_claw/agent/list", body)

    def workspace_agents(self, workspace_id):
        return self.post("/api/coze_claw/workspace/agent/list", {"workspace_id": workspace_id})

    def agent_status(self, agent_ids):
        """POST /api/coze_claw/agent/get_status, GET_STATUS_MOST ids a request: {agent_id: status}."""
        out = {}
        ids = list(agent_ids)
        for i in range(0, len(ids), GET_STATUS_MOST):
            data = self.post("/api/coze_claw/agent/get_status", {"agent_ids": ids[i:i + GET_STATUS_MOST]})
            for a in data.get("agents") or []:
                if isinstance(a, dict) and normalizer.sid(a.get("agent_id")):
                    out[normalizer.sid(a.get("agent_id"))] = a.get("status")
        return out

    def background_tasks(self, session_id, cursor="", limit=20):
        body = {"session_id": session_id, "limit": int(limit)}
        if cursor:
            body["cursor"] = cursor
        return self.post("/api/coze_claw/background_task/list", body)

    def probe(self):
        """One cheap read that only a signed-in session answers: the pinned partition, one item."""
        self.list_conversations(is_pin=True, limit=1)


def _read(resp):
    try:
        return resp.read(RESPONSE_MOST + 1)[:RESPONSE_MOST]
    except (OSError, ValueError, AttributeError):
        return b""


def _retry_after(headers):
    try:
        v = int(float((headers or {}).get("Retry-After") or 0))
    except (TypeError, ValueError):
        return 0
    return max(0, min(v, 3600))


def _is_challenge(headers, raw):
    for h in _CHALLENGE_HEADERS:
        if headers and headers.get(h):
            return True
    low = (raw or b"")[:65536].decode("utf-8", "replace").lower()
    return any(w in low for w in _CHALLENGE_WORDS)


def describe(e):
    """One line about an error for the log: never a cookie, a body or a query."""
    return redact.error(e)
