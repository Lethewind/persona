"""Command hooks: the user's own fresh "/todo …" (any command they list in the settings) goes to their own web address as
a signed JSON POST instead of the assistant (docs/extensions/larkx.md "Command hooks"). Off until both a command and
an address are set. A command can also have an address of its own on this machine (command_hook_targets), whose
answer larkx may post back to the chat. Nothing here reads Feishu: the connector decides which message qualifies,
builds the payload and posts an answer."""
import hashlib
import hmac
import ipaddress
import json
import os
import re
import threading
import time
import urllib.error
import urllib.request
from dataclasses import dataclass
from urllib.parse import urlsplit, urlunsplit

from .real import _post_blocks

# The settings (persona-extension.json "configuration" and "secrets"); the manifest's limits are the same.
COMMANDS = "command_hooks"
URL = "command_hook_url"
CONTEXT = "command_hook_context"
QUOTE = "command_hook_quote"
SECRET = "command_hook_secret"
TARGETS = "command_hook_targets"
COMMANDS_MOST = 20
TARGETS_MOST = 20
CONTEXT_MOST = 20
# A command: a slash, then a letter or digit, then letters, digits, "_" or "-". /agent stays the assistant's.
COMMAND = re.compile(r"/[A-Za-z0-9][A-Za-z0-9_-]{0,31}")
RESERVED = ("/agent",)
# One delivery: a try, then these waits before the next tries, each try bounded by TIMEOUT_SECONDS.
TIMEOUT_SECONDS = 10
RETRY_SECONDS = [2, 5, 15]
ANSWER_MOST = 64 << 10
# A target with "reply": one try, its answer read within this many seconds in all, posted back up to REPLY_MOST
# characters.
REPLY_TIMEOUT_SECONDS = 20
REPLY_MOST = 4000
READ_CHUNK = 8192
# The name the hub's egress proxy connects to the hub machine's 127.0.0.1: a sandbox has a loopback of its own.
SANDBOX_HOST = "host.persona.internal"
PROXY_VARIABLES = ("HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy", "ALL_PROXY", "all_proxy")
NO_PROXY_VARIABLES = ("NO_PROXY", "no_proxy")
USER_AGENT = "larkx-persona-command-hook"
TIMESTAMP_HEADER = "X-Larkx-Timestamp"
DELIVERY_HEADER = "X-Larkx-Delivery"
SIGNATURE_HEADER = "X-Larkx-Signature"

NO_URL = "/命令 Hook 没有生效：还没填 Hook 地址。"
BAD_URL = ("/命令 Hook 没有生效：Hook 地址要是 https 网址，不带用户名、密码和 #；"
           "同一台机器上的服务（127.0.0.1、localhost、[::1]）可以用 http。")
RESERVED_COMMAND = "/agent 留给助手，不能用作 Hook 命令。"
BAD_TARGET = ("按命令的 Hook 地址有一项没有生效：每项写一行 JSON，例如 "
              "{\"command\":\"/weather\",\"url\":\"http://127.0.0.1:8080/hook\",\"reply\":true}；"
              "地址只能是同一台机器上的 http（127.0.0.1、localhost、[::1]），不带用户名、密码和 #。")
DUPLICATE_TARGET = "按命令的 Hook 地址里 %s 写了不止一次，只用第一项。"
TOO_MANY_TARGETS = "按命令的 Hook 地址最多 20 条，后面的没有生效。"
# Posted back when a target with "reply" does not answer usably: never its address, status or body.
FAILED = "%s 没有成功，请稍后再试。"


@dataclass(frozen=True)
class Target:
    """A command's own address (command_hook_targets) and whether its answer is posted back to the chat."""
    command: str
    url: str
    reply: bool = False


class Hooks:
    """The command hooks the settings describe. enabled is False when they are off or cannot work; problems then say
    why, for the connector's status, unless nothing was set at all."""

    def __init__(self, commands=(), url="", secret="", context=0, quote=True, log=None, post=None, sleep=None,
                 clock=None, environ=None, targets=(), fetch=None):
        self.commands, ignored = parse_commands(commands)
        self.targets, self.problems = parse_targets(targets)
        self.secret = secret or ""
        self.context = _bounded(context, 0, CONTEXT_MOST)
        self.quote = quote is not False
        problem = ""
        self.url = ""
        if self.commands:
            try:
                self.url = parse_url(url)
            except ValueError:
                problem = BAD_URL
            else:
                if not self.url:
                    problem = NO_URL
        if ignored and not problem:
            problem = RESERVED_COMMAND
        if problem:
            self.problems.insert(0, problem)
        self._log = log or (lambda line: None)
        self._post = post or post_json
        self._fetch = fetch or fetch_answer
        self._sleep = sleep or time.sleep
        self._clock = clock or time.time
        self._environ = os.environ if environ is None else environ

    @classmethod
    def from_config(cls, config, secrets, log=None):
        config, secrets = config or {}, secrets or {}
        return cls(config.get(COMMANDS) or (), config.get(URL) or "", secrets.get(SECRET) or "",
                   config.get(CONTEXT) or 0, config.get(QUOTE, True), log, targets=config.get(TARGETS) or ())

    @property
    def problem(self):
        """The first of problems, or ""."""
        return self.problems[0] if self.problems else ""

    @property
    def enabled(self):
        return bool(self.commands and self.url) or bool(self.targets)

    @property
    def replies(self):
        """Whether any target's answer is posted back: the connector then keeps those posts from triggering anything."""
        return any(t.reply for t in self.targets.values())

    def match(self, text):
        """(command, the request after it, the text from the command on) for the first command text starts with, or
        None: the same rule as /agent, so "/todos" is not "/todo". A command with a target of its own goes there,
        also when command_hooks lists it; the shared address takes the rest."""
        commands = list(self.targets) + ([c for c in self.commands if c not in self.targets] if self.url else [])
        for command in commands:
            request = command_request(text, command)
            if request is not None:
                return command, request, (text or "").strip()
        return None

    def dispatch(self, payload, reply=None):
        """Delivers payload on a thread of its own: the long connection's reader never waits for the address. For a
        target with "reply", reply is called with the text to post back (the answer or FAILED), unless the answer says
        to post nothing."""
        target = self.targets.get(payload.get("command") or "")
        if target is not None and target.reply and reply is not None:
            work, args = self.answer, (payload, target, reply)
        else:
            work, args = self.deliver, (payload, target.url if target is not None else None)
        threading.Thread(target=work, args=args, name="larkx-hook", daemon=True).start()

    def _headers(self, payload, body):
        timestamp = str(int(self._clock()))
        headers = {"Content-Type": "application/json; charset=utf-8", "User-Agent": USER_AGENT,
                   TIMESTAMP_HEADER: timestamp, DELIVERY_HEADER: payload.get("delivery_id") or ""}
        if self.secret:
            headers[SIGNATURE_HEADER] = sign(self.secret, timestamp, body)
        return headers

    def answer(self, payload, target, reply):
        """POSTs payload to target once and hands reply what to post: the answer's text or validated rich-text post
        dict, or FAILED when the target cannot be reached, times out, refuses or answers something unusable. Nothing
        when it answers 204, an empty body, blank text or {"skip": true}. The log names the command and the outcome
        only."""
        body = json.dumps(payload, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        command = payload.get("command") or ""
        try:
            status, ctype, data = self._fetch(dial_url(target.url, self._environ), body, self._headers(payload, body),
                                              REPLY_TIMEOUT_SECONDS)
        except Exception as e:
            self._log("command hook %s got no answer (%s)" % (command, type(e).__name__))
            reply(FAILED % command)
            return
        kind, answer = parse_answer(status, ctype, data)
        self._log("command hook %s answered (HTTP %d, %s)" % (command, status, kind))
        if kind in ("reply", "post"):
            reply(answer)
        elif kind != "skip":
            reply(FAILED % command)

    def deliver(self, payload, url=None):
        """POSTs payload, trying again after a failed connection, a timeout, 429 or 5xx. True when it was accepted.
        The log names the command and the outcome only: never the address, which may carry a token, or the text."""
        body = json.dumps(payload, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        command = payload.get("command") or ""
        url = dial_url(url or self.url, self._environ)
        tries = 0
        for wait in RETRY_SECONDS + [None]:
            tries += 1
            headers = self._headers(payload, body)
            try:
                status = self._post(url, body, headers, TIMEOUT_SECONDS)
                outcome = "HTTP %d" % status
            except Exception as e:
                status, outcome = None, type(e).__name__
            if status is not None and 200 <= status < 300:
                self._log("command hook %s delivered (%s)" % (command, outcome))
                return True
            if status is not None and not retryable(status):
                self._log("command hook %s refused (%s)" % (command, outcome))
                return False
            if wait is None:
                self._log("command hook %s gave up after %d tries (%s)" % (command, tries, outcome))
                return False
            self._sleep(wait)
        return False


def parse_commands(values):
    """The listed commands, lowercase, longest first, each once; and whether a reserved one was left out. Anything that
    is not a command is left out too (the manifest's pattern keeps it from the settings already)."""
    if isinstance(values, str):
        values = [values]
    out, reserved = [], False
    for value in values if isinstance(values, (list, tuple)) else ():
        command = value.strip().lower() if isinstance(value, str) else ""
        if not COMMAND.fullmatch(command):
            continue
        if command in RESERVED:
            reserved = True
            continue
        if command not in out:
            out.append(command)
        if len(out) == COMMANDS_MOST:
            break
    return sorted(out, key=len, reverse=True), reserved


def parse_targets(values):
    """The commands with an address of their own ({command: Target}), and a line for the status about each entry left
    out. An entry is one line of JSON (or an object) with "command", "url" and an optional boolean "reply"; the
    address must be http on this machine. The first entry for a command wins, and the first TARGETS_MOST commands;
    every entry is still checked, so the status names all that is left out."""
    if isinstance(values, (str, dict)):
        values = [values]
    targets, problems = {}, []
    bad = too_many = False
    for value in values if isinstance(values, (list, tuple)) else ():
        target = _target(value)
        if target is None:
            bad = True
            continue
        if target.command in targets:
            line = DUPLICATE_TARGET % target.command
            if line not in problems:
                problems.append(line)
            continue
        if len(targets) == TARGETS_MOST:
            too_many = True
            continue
        targets[target.command] = target
    if too_many:
        problems.append(TOO_MANY_TARGETS)
    if bad:
        problems.insert(0, BAD_TARGET)
    return targets, problems


def _target(value):
    if isinstance(value, str):
        try:
            value = json.loads(value)
        except ValueError:
            return None
    if not isinstance(value, dict) or not set(value) <= {"command", "url", "reply"}:
        return None
    command, url, reply = value.get("command"), value.get("url"), value.get("reply", False)
    if not isinstance(command, str) or not isinstance(url, str) or not isinstance(reply, bool):
        return None
    command = command.strip().lower()
    if not COMMAND.fullmatch(command) or command in RESERVED:
        return None
    try:
        url = parse_local_url(url)
    except ValueError:
        return None
    return Target(command, url, reply) if url else None


def command_request(text, command):
    """What follows command at the start of text (case aside, then a space, a colon, a line or nothing), or None."""
    s = (text or "").lstrip()
    if s[:len(command)].lower() != command:
        return None
    rest = s[len(command):]
    if rest and not (rest[0].isspace() or rest[0] in ":："):
        return None
    return rest.lstrip(" \t\r\n:：").strip()


def parse_url(value):
    """The hook address: https to any host, or http to this machine's loopback (or the sandbox's name for it), with
    no user info or fragment. "" when none is set; ValueError when it cannot be used."""
    value = (value or "").strip()
    if not value:
        return ""
    u = urlsplit(value)
    host = u.hostname or ""
    if u.username is not None or u.password is not None or u.fragment or not host:
        raise ValueError("hook address")
    u.port  # noqa: B018 - raises ValueError for a port that is not a number in range
    scheme = u.scheme.lower()
    if scheme == "https" or (scheme == "http" and (is_loopback(host) or host.lower() == SANDBOX_HOST)):
        return value
    raise ValueError("hook address")


def parse_local_url(value):
    """A target's address: http to this machine's loopback (or the sandbox's name for it) only, with no user info or
    fragment. "" when none is set; ValueError when it cannot be used."""
    url = parse_url(value)
    if url and urlsplit(url).scheme.lower() != "http":
        raise ValueError("target address")
    return url


def is_loopback(host):
    host = (host or "").strip().strip("[]").rstrip(".").lower()
    if host == "localhost" or host.endswith(".localhost"):
        return True
    try:
        return ipaddress.ip_address(host).is_loopback
    except ValueError:
        return False


def sandboxed(environ):
    """Whether environ is the sandbox's: the hub points every proxy variable at the sandbox's own loopback and sets
    NO_PROXY empty (sandbox.ProxyEnv). A proxy set on the host, with or without NO_PROXY, is not the sandbox's."""
    proxies = [environ[k] for k in PROXY_VARIABLES if environ.get(k)]
    no_proxy = [environ[k] for k in NO_PROXY_VARIABLES if k in environ]
    return (bool(proxies) and bool(no_proxy) and not any(no_proxy)
            and all(is_loopback(urlsplit(p).hostname or "") for p in proxies))


def dial_url(url, environ):
    """The address to request: in the sandbox, an http loopback host becomes host.persona.internal with the same port.
    https keeps its host, so the certificate still matches. Outside it the address stays as it is."""
    u = urlsplit(url)
    if u.scheme.lower() != "http" or not is_loopback(u.hostname or "") or not sandboxed(environ):
        return url
    netloc = SANDBOX_HOST if u.port is None else "%s:%d" % (SANDBOX_HOST, u.port)
    return urlunsplit((u.scheme, netloc, u.path, u.query, ""))


def sign(secret, timestamp, body):
    """X-Larkx-Signature: sha256= and the hex HMAC-SHA256, keyed with the secret, of the timestamp, a dot and the body."""
    mac = hmac.new(secret.encode("utf-8"), timestamp.encode("ascii") + b"." + body, hashlib.sha256)
    return "sha256=" + mac.hexdigest()


def delivery_id(msg_id):
    """The same for every try and every restart: a receiver can drop a delivery it has already handled."""
    return hashlib.sha256(("larkx-hook|%s" % msg_id).encode("utf-8")).hexdigest()[:32]


def retryable(status):
    return status == 429 or status >= 500


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    """A redirect is an answer, not a new address to post the message to."""

    def redirect_request(self, *args, **kwargs):
        return None


_OPENER = urllib.request.build_opener(_NoRedirect)
_DIRECT = urllib.request.build_opener(urllib.request.ProxyHandler({}), _NoRedirect)


def opener(url, environ=None):
    """The proxy from the environment, except for this machine's loopback outside the sandbox: a proxy on the host
    cannot reach it, and NO_PROXY may not name it."""
    environ = os.environ if environ is None else environ
    return _DIRECT if is_loopback(urlsplit(url).hostname or "") and not sandboxed(environ) else _OPENER


def post_json(url, body, headers, timeout):
    """POSTs body and returns the HTTP status, an error status included. The proxy comes from the environment."""
    request = urllib.request.Request(url, data=body, headers=headers, method="POST")
    try:
        with opener(url).open(request, timeout=timeout) as answer:
            answer.read(ANSWER_MOST)
            return answer.status
    except urllib.error.HTTPError as e:
        e.close()
        return e.code


def fetch_answer(url, body, headers, timeout):
    """POSTs body once and returns (status, content type, body bytes), reading at most ANSWER_MOST + 1 bytes within
    timeout seconds in all. An error status comes back with an empty body; a redirect is an answer too. A body cut
    short of its Content-Length raises ValueError."""
    deadline = time.monotonic() + timeout
    request = urllib.request.Request(url, data=body, headers=headers, method="POST")
    try:
        answer = opener(url).open(request, timeout=timeout)
    except urllib.error.HTTPError as e:
        e.close()
        return e.code, "", b""
    with answer:
        read = getattr(answer, "read1", answer.read)
        data = b""
        # A response closes its connection once it has the whole body (Python 3.13 and later, inside read1): the
        # socket is then gone, so it is looked up again before each read.
        while len(data) <= ANSWER_MOST and not answer.isclosed():
            left = deadline - time.monotonic()
            if left <= 0:
                raise TimeoutError("answer")
            sock = getattr(getattr(getattr(answer, "fp", None), "raw", None), "_sock", None)
            if sock is not None:
                sock.settimeout(left)
            chunk = read(min(READ_CHUNK, ANSWER_MOST + 1 - len(data)))
            if not chunk:
                break
            data += chunk
        if time.monotonic() > deadline:
            raise TimeoutError("answer")
        length = (answer.headers.get("Content-Length") or "").strip()
        if length.isdigit() and len(data) < int(length) and len(data) <= ANSWER_MOST:
            raise ValueError("answer cut short")
        return answer.status, answer.headers.get("Content-Type") or "", data


def _parse_post_answer(value):
    """Validate an application/json {"post": {...}, "text": "..."} command hook answer."""
    if not set(value) <= {"post", "text"}:
        return "error", ""
    post = value.get("post")
    if not isinstance(post, dict) or not set(post) <= {"title", "content"}:
        return "error", ""
    try:
        title, _, inner = _post_blocks(post)
        json.dumps(post, ensure_ascii=False).encode("utf-8")
    except (TypeError, UnicodeError, ValueError):
        return "error", ""
    if "\r" in title or "\n" in title or len(title) + len(inner) > REPLY_MOST:
        return "error", ""
    if "text" in value:
        raw_text = value["text"]
        if not isinstance(raw_text, str) or "\x00" in raw_text:
            return "error", ""
        try:
            raw_text.encode("utf-8")
        except UnicodeError:
            return "error", ""
        fallback = raw_text.strip()
    else:
        fallback = ""
    if not fallback:
        fallback = (title + "\n" + inner).strip() if title.strip() else inner.strip()
    if len(fallback) > REPLY_MOST:
        fallback = fallback[:REPLY_MOST - 1].rstrip() + "…"
    return "post", {"post": {"title": title, "content": post["content"]}, "text": fallback}


def parse_answer(status, ctype, data):
    """("reply", text), ("post", {"post": ..., "text": ...}), ("skip", "") or ("error", ""): what a target with "reply"
    answered. A 2xx text/plain or text/markdown body (UTF-8) is the text; application/json is {"text": "…"},
    {"post": {"title": "…", "content": […]}} (with optional plain fallback "text"), or {"skip": true}; 204, an empty
    body or blank text post nothing. Anything else (another status or type, more than ANSWER_MOST bytes, invalid post
    structure, text that is not valid UTF-8 or holds NUL) is an error. Plain text is cut to REPLY_MOST characters."""
    if status == 204 or (200 <= status < 300 and not data):
        return "skip", ""
    if not 200 <= status < 300 or len(data) > ANSWER_MOST:
        return "error", ""
    kind = (ctype or "").split(";", 1)[0].strip().lower()
    try:
        if kind in ("text/plain", "text/markdown"):
            text = data.decode("utf-8")
        elif kind == "application/json":
            value = json.loads(data.decode("utf-8"))
            if not isinstance(value, dict):
                return "error", ""
            if value.get("skip") is True:
                return "skip", ""
            if "post" in value:
                return _parse_post_answer(value)
            text = value.get("text")
            if not isinstance(text, str):
                return "error", ""
            text.encode("utf-8")
        else:
            return "error", ""
    except (UnicodeError, ValueError):
        return "error", ""
    if "\x00" in text:
        return "error", ""
    text = text.strip()
    if not text:
        return "skip", ""
    if len(text) > REPLY_MOST:
        text = text[:REPLY_MOST - 1].rstrip() + "…"
    return "reply", text


def _bounded(value, least, most):
    try:
        value = int(value)
    except (TypeError, ValueError):
        return least
    return max(least, min(value, most))
