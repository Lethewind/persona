"""Frontier lite: a small standard-library RFC6455 client for the pbbp2 protobuf Frame stream.

Only server-to-client Frames are decoded. The client sends masked text ``hi``, pong and close frames. Events are
routed to the scheduler as hints; this module never calls a business HTTP endpoint itself. Access keys and full URLs
are kept out of errors and logs.
"""
import base64
import hashlib
import json
import os
import re
import socket
import ssl
import struct
import threading
import time
from collections import OrderedDict, namedtuple
from urllib.parse import unquote, urlencode, urlsplit
from urllib.request import getproxies, proxy_bypass

from .trae_http import FRONTIER_KEY_PATH, USER_AGENT, UpstreamError, _is_challenge

FRONTIER_HOST = "frontier-lite.trae.cn"
FRONTIER_PATH = "/ws/v2"
FRONTIER_ORIGIN = "https://lite.trae.cn"
WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
MAX_MESSAGE = 8 * 1024 * 1024
MAX_HANDSHAKE = 16 * 1024
BAD_FRAME_LIMIT = 100000  # counters may grow, memory does not
SERVICE_DESKTOP = 1777
MESSAGE_EVENTS = {"message"}
INDEX_EVENTS = {"conversation", "session", "project", "workspace"}
STATE_EVENTS = {"status", "run_time", "task_name", "data_change", "suggests", "task", "background_task"}
QUIET_EVENTS = {"todolist", "read", "stream"}
_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._:\-]{0,127}$")
_EVENT_RE = re.compile(r"^[A-Za-z0-9_.:\-]{1,40}$")
Message = namedtuple("Message", "opcode payload")


class FrontierError(Exception):
    """kind: offline, auth, forbidden, challenge, rate_limited, protocol, closed, heartbeat, suspended."""

    def __init__(self, kind="offline", status=0):
        super().__init__(kind)
        self.kind = kind
        self.status = status
        self.safe_message = "frontier %s status=%s" % (kind, status)


class WsTimeout(FrontierError):
    def __init__(self):
        super().__init__("timeout")


# ---------------------------------------------------------------- protobuf Frame

_ALIASES = {
    "SeqID": "seq_id", "LogID": "log_id", "LogIDNew": "log_id_new", "msgID": "msg_id",
    "msgId": "msg_id", "frameType": "frame_type", "payloadType": "payload_type",
    "payloadEncoding": "payload_encoding", "serverTiming": "server_timing",
    "seqID": "seq_id", "logID": "log_id", "logIDNew": "log_id_new",
}


class Frame:
    def __init__(self, **kw):
        self.seq_id = kw.get("seq_id", 0)
        self.log_id = kw.get("log_id", 0)
        self.service = kw.get("service", 0)
        self.method = kw.get("method", 0)
        self.headers = kw.get("headers") or {}
        self.header_items = kw.get("header_items") or []
        self.payload_encoding = kw.get("payload_encoding", "")
        self.payload_type = kw.get("payload_type", "")
        self.payload = kw.get("payload", b"")
        self.log_id_new = kw.get("log_id_new", "")
        self.server_timing = kw.get("server_timing", "")
        self.msg_id = kw.get("msg_id", "")
        self.frame_type = kw.get("frame_type", 0)

    def __getitem__(self, key):
        return getattr(self, _ALIASES.get(key, key))

    def get(self, key, default=None):
        try:
            return self[key]
        except AttributeError:
            return default

    def as_dict(self):
        return {k: getattr(self, k) for k in (
            "seq_id", "log_id", "service", "method", "headers", "payload_encoding", "payload_type", "payload",
            "log_id_new", "server_timing", "msg_id", "frame_type")}


def _varint(buf, i):
    value = 0
    shift = 0
    start = i
    while i < len(buf) and i - start < 10:
        b = buf[i]
        i += 1
        value |= (b & 0x7F) << shift
        if not b & 0x80:
            return value, i
        shift += 7
    raise ValueError("bad varint")


def _length_delimited(buf, i):
    n, i = _varint(buf, i)
    if n > MAX_MESSAGE or i + n > len(buf):
        raise ValueError("bad length")
    return buf[i:i + n], i + n


def _skip(buf, i, wire):
    if wire == 0:
        _, i = _varint(buf, i)
        return i
    if wire == 1:
        if i + 8 > len(buf):
            raise ValueError("truncated fixed64")
        return i + 8
    if wire == 2:
        _, i = _length_delimited(buf, i)
        return i
    if wire == 5:
        if i + 4 > len(buf):
            raise ValueError("truncated fixed32")
        return i + 4
    raise ValueError("unsupported wire type")


def _text(raw):
    try:
        return raw.decode("utf-8")
    except UnicodeDecodeError:
        raise ValueError("invalid utf8 string")


def _header(raw):
    i, key, value = 0, "", ""
    while i < len(raw):
        tag, i = _varint(raw, i)
        field, wire = tag >> 3, tag & 7
        if field == 0:
            raise ValueError("bad header field")
        if field == 1 and wire == 2:
            part, i = _length_delimited(raw, i)
            key = _text(part)
        elif field == 2 and wire == 2:
            part, i = _length_delimited(raw, i)
            value = _text(part)
        else:
            i = _skip(raw, i, wire)
    return key, value


def decode_frame(raw):
    """Decodes the 12-field Frame; unknown fields with wire types 0/1/2/5 are skipped. SeqID, LogID, service and
    method must be present (the JavaScript decoder treats them as required). Raises ValueError on any bad frame."""
    if not isinstance(raw, (bytes, bytearray)):
        raise ValueError("frame is not bytes")
    if len(raw) > MAX_MESSAGE:
        raise ValueError("frame too large")
    raw = bytes(raw)
    ints = {1: 0, 2: 0, 3: 0, 4: 0, 12: 0}
    seen = set()
    strings = {6: "", 7: "", 9: "", 10: "", 11: ""}
    payload = b""
    headers = []
    i = 0
    while i < len(raw):
        tag, i = _varint(raw, i)
        field, wire = tag >> 3, tag & 7
        if field == 0:
            raise ValueError("bad field")
        if field in ints:
            if wire != 0:
                raise ValueError("bad int wire")
            value, i = _varint(raw, i)
            if field in (3, 4, 12) and value > 0xFFFFFFFF:
                raise ValueError("uint32 overflow")
            ints[field] = value
            seen.add(field)
        elif field in strings:
            if wire != 2:
                raise ValueError("bad string wire")
            part, i = _length_delimited(raw, i)
            strings[field] = _text(part)
            seen.add(field)
        elif field == 8:
            if wire != 2:
                raise ValueError("bad payload wire")
            payload, i = _length_delimited(raw, i)
            seen.add(field)
        elif field == 5:
            if wire != 2:
                raise ValueError("bad header wire")
            part, i = _length_delimited(raw, i)
            headers.append(_header(part))
            seen.add(field)
        else:
            i = _skip(raw, i, wire)
    if not {1, 2, 3, 4}.issubset(seen):
        raise ValueError("missing required frame field")
    header_map = {}
    for key, value in headers:
        if key:
            header_map[key] = value
    return Frame(seq_id=ints[1], log_id=ints[2], service=ints[3], method=ints[4], headers=header_map,
                 header_items=headers, payload_encoding=strings[6], payload_type=strings[7], payload=payload,
                 log_id_new=strings[9], server_timing=strings[10], msg_id=strings[11], frame_type=ints[12])


def decode_event(frame):
    """The business outer layer: payloadType is the event name, payload is UTF-8 JSON when possible, otherwise text.
    Invalid JSON is a legal text event, not a bad protobuf frame."""
    if not isinstance(frame, Frame):
        frame = decode_frame(frame)
    text = frame.payload.decode("utf-8", "replace")
    try:
        data = json.loads(text)
    except ValueError:
        data = text
    return {"event": frame.payload_type, "data": data, "service": frame.service,
            "log_id_new": frame.log_id_new, "msg_id": frame.msg_id}


# ---------------------------------------------------------------- event routing

def _safe_id(value):
    if isinstance(value, bool) or value is None:
        return ""
    if isinstance(value, int):
        value = str(value)
    if not isinstance(value, str):
        return ""
    value = value.strip()
    return value if _ID_RE.match(value) else ""


def _walk_json(value, depth=4, nodes=4000):
    """Yields dict nodes only, bounded so a huge or deeply nested event cannot cost unbounded CPU."""
    stack = [(value, 0)]
    while stack and nodes > 0:
        current, level = stack.pop()
        if not isinstance(current, dict):
            continue
        nodes -= 1
        yield current
        if level < depth:
            for child in current.values():
                if isinstance(child, dict):
                    stack.append((child, level + 1))
                elif isinstance(child, list):
                    for item in child[:50]:
                        if isinstance(item, dict):
                            stack.append((item, level + 1))


def event_sessions(data):
    ids = []
    for node in _walk_json(data):
        for key in ("session_id", "conversation_id", "sessionId", "conversationId"):
            gid = _safe_id(node.get(key))
            if gid and gid != "0" and gid not in ids:
                ids.append(gid)
                if len(ids) >= 64:
                    return ids
    return ids


def event_account(data):
    for node in _walk_json(data, depth=3, nodes=1000):
        if "_account_id" in node:
            return _safe_id(node.get("_account_id"))
    return ""


class EventRouter:
    """Conservative whitelist. Returns a hint dict or None for ignored/duplicate/other-account events. Unknown events
    may request at most one merged index per minute; events without a session id behave the same way."""

    def __init__(self, account="", account_hash="", clock=time.monotonic, index_interval=60.0, dedup_most=512):
        self.account = account or ""
        self.account_hash = account_hash or ""
        # Sign-in ids keep only a hash of the passport UID ("<space>|uid:<16 hex>"), so a raw UID in an event is
        # matched by hash; self_uid() is the verified message-layer own id (store meta), when one is known.
        self.uid_hash = ""
        # Real Frontier events carry the active space account: 19-digit organization_id in org space, or "0" in
        # personal space (verified against live HAR). Empty by default so direct unit-test routers stay strict.
        self.space_account = ""
        self.self_uid = lambda: ""
        self.clock = clock
        self.index_interval = index_interval
        self.dedup_most = dedup_most
        self._seen = OrderedDict()
        self._last_index = -10 ** 9
        self.last_event = ""

    def _index_due(self, now):
        if now - self._last_index >= self.index_interval:
            self._last_index = now
            return True
        return False

    def _duplicate(self, msg_id, log_id_new):
        key = msg_id or log_id_new
        if not key:
            return False
        key = key[:256]
        if key in self._seen:
            self._seen.move_to_end(key)
            return True
        self._seen[key] = 1
        if len(self._seen) > self.dedup_most:
            self._seen.popitem(last=False)
        return False

    def _is_own(self, owner):
        if owner in (self.account, self.account_hash):
            return True
        if self.space_account and owner == self.space_account:
            return True
        if self.uid_hash and hashlib.sha256(owner.encode("utf-8")).hexdigest()[:16] == self.uid_hash:
            return True
        try:
            own = self.self_uid()
        except Exception:
            own = ""
        return bool(own) and owner == own

    def route(self, event, data, service=0, msg_id="", log_id_new=""):
        if service == SERVICE_DESKTOP:
            return None
        event = event if isinstance(event, str) else ""
        safe_event = event.strip()
        self.last_event = safe_event if _EVENT_RE.match(safe_event) else ""
        if self._duplicate(msg_id, log_id_new):
            return None
        owner = event_account(data)
        if owner and not self._is_own(owner):
            return None
        now = self.clock()
        if event in QUIET_EVENTS:
            return None
        if event in MESSAGE_EVENTS or event in STATE_EVENTS:
            sessions = event_sessions(data)
            index = (not sessions and self._index_due(now))
            return {"event": event, "sessions": sessions, "need_index": index, "merged_index": index}
        if event in INDEX_EVENTS:
            index = self._index_due(now)
            return {"event": event, "sessions": event_sessions(data), "need_index": index, "merged_index": False}
        # Unknown events: no per-session request, just a bounded merged index hint.
        index = self._index_due(now)
        return {"event": event, "sessions": [], "need_index": index, "merged_index": index}


# ---------------------------------------------------------------- RFC6455

class WebSocket:
    def __init__(self, sock, leftover=b"", clock=time.monotonic):
        self.sock = sock
        self._rx = bytearray(leftover)
        self.clock = clock
        self.last_frame_at = clock()
        self._send_lock = threading.Lock()
        self.closed = False
        self._fragments = bytearray()
        self._fragment_opcode = None

    @staticmethod
    def _is_loopback(host):
        h = (host or "").strip().lower().strip("[]")
        return h in ("localhost", "127.0.0.1", "::1") or h.startswith("127.")

    @classmethod
    def _proxy_url(cls, scheme, host):
        if cls._is_loopback(host):
            return ""
        try:
            if proxy_bypass(host):
                return ""
        except Exception:
            pass
        proxies = getproxies() or {}
        keys = ("wss", "https", "all") if scheme == "wss" else ("ws", "http", "all")
        for key in keys:
            val = (proxies.get(key) or "").strip()
            if val:
                return val
        return ""

    @staticmethod
    def _tunnel_connect(raw, host, port, proxy_parts):
        authority = "[%s]:%d" % (host, port) if ":" in host else "%s:%d" % (host, port)
        lines = [
            "CONNECT %s HTTP/1.1" % authority,
            "Host: %s" % authority,
            "Proxy-Connection: Keep-Alive",
        ]
        if proxy_parts.username is not None:
            cred = "%s:%s" % (unquote(proxy_parts.username), unquote(proxy_parts.password or ""))
            lines.append("Proxy-Authorization: Basic %s" % base64.b64encode(cred.encode("utf-8")).decode("ascii"))
        raw.sendall(("\r\n".join(lines) + "\r\n\r\n").encode("ascii"))
        fp = raw.makefile("rb", buffering=0)
        try:
            total = 0
            status_line = fp.readline(MAX_HANDSHAKE + 1)
            total += len(status_line)
            if not status_line or total > MAX_HANDSHAKE:
                raise FrontierError("offline")
            parts = status_line.decode("iso-8859-1", "replace").split()
            try:
                status = int(parts[1])
            except (IndexError, ValueError):
                raise FrontierError("offline")
            while True:
                line = fp.readline(MAX_HANDSHAKE - total + 1)
                if not line:
                    raise FrontierError("offline")
                total += len(line)
                if total > MAX_HANDSHAKE:
                    raise FrontierError("offline")
                if line in (b"\r\n", b"\n"):
                    break
            if status != 200:
                if status in (403, 407):
                    raise FrontierError("forbidden", status)
                raise FrontierError("offline", status)
        finally:
            try:
                fp.close()
            except OSError:
                pass

    @staticmethod
    def _cookie_allowed(ws_host, origin):
        wh = (ws_host or "").strip().lower().strip("[]")
        oh = (urlsplit(origin).hostname or "").strip().lower().strip("[]") if origin else ""
        if not wh or not oh:
            return False
        if wh == oh:
            return True
        return wh == FRONTIER_HOST and (oh == "trae.cn" or oh.endswith(".trae.cn"))

    @classmethod
    def connect(cls, url, origin="", timeout=5.0, read_timeout=0.5, clock=time.monotonic, ssl_context=None,
                cookie="", user_agent=USER_AGENT):
        parts = urlsplit(url)
        if parts.scheme not in ("ws", "wss") or not parts.hostname or parts.username or parts.password:
            raise FrontierError("protocol")
        host = parts.hostname
        try:
            port = parts.port or (443 if parts.scheme == "wss" else 80)
        except ValueError:
            # This read sits before the connection try/except below; a malformed port must become a classified
            # FrontierError so the manager's reconnect loop catches it instead of letting ValueError kill the thread.
            raise FrontierError("protocol")
        raw = None
        try:
            proxy = cls._proxy_url(parts.scheme, host)
            if proxy:
                proxy_url = proxy if "://" in proxy else "http://" + proxy
                p = urlsplit(proxy_url)
                if p.scheme not in ("http", "https") or not p.hostname:
                    raise FrontierError("offline")
                try:
                    pport = p.port or (443 if p.scheme == "https" else 80)
                except ValueError:
                    raise FrontierError("offline")
                raw = socket.create_connection((p.hostname, pport), timeout=timeout)
                if p.scheme == "https":
                    raw = ssl.create_default_context().wrap_socket(raw, server_hostname=p.hostname)
                cls._tunnel_connect(raw, host, port, p)
            else:
                raw = socket.create_connection((host, port), timeout=timeout)
            if parts.scheme == "wss":
                context = ssl_context or ssl.create_default_context()
                sock = context.wrap_socket(raw, server_hostname=host)
            else:
                sock = raw
        except FrontierError:
            if raw is not None:
                try:
                    raw.close()
                except OSError:
                    pass
            raise
        except (OSError, ValueError, ssl.SSLError):
            if raw is not None:
                try:
                    raw.close()
                except OSError:
                    pass
            raise FrontierError("offline")
        path = parts.path or "/"
        if parts.query:
            path += "?" + parts.query
        key = base64.b64encode(os.urandom(16)).decode("ascii")
        host_header = host if port in (80, 443) else "%s:%d" % (host, port)
        lines = [
            "GET %s HTTP/1.1" % path,
            "Host: %s" % host_header,
            "Upgrade: websocket",
            "Connection: Upgrade",
            "Sec-WebSocket-Key: %s" % key,
            "Sec-WebSocket-Version: 13",
            "Sec-WebSocket-Protocol: pbbp2",
        ]
        if origin:
            lines.append("Origin: %s" % origin)
        if user_agent:
            lines.append("User-Agent: %s" % user_agent)
        if cookie and cls._cookie_allowed(host, origin) and "\r" not in cookie and "\n" not in cookie:
            lines.append("Cookie: %s" % cookie)
        request = ("\r\n".join(lines) + "\r\n\r\n").encode("ascii")
        try:
            sock.sendall(request)
            status, headers, leftover = cls._handshake_response(sock)
            if status != 101:
                kind = "offline"
                if status in (401, 403):
                    kind = "auth" if status == 401 else "forbidden"
                elif status == 429:
                    kind = "rate_limited"
                if _is_challenge(headers, b""):
                    kind = "challenge"
                raise FrontierError(kind, status)
            accept = headers.get("sec-websocket-accept", "")
            expected = base64.b64encode(hashlib.sha1((key + WS_GUID).encode("ascii")).digest()).decode("ascii")
            if accept.strip() != expected:
                raise FrontierError("protocol", 101)
            protocol = headers.get("sec-websocket-protocol", "").strip()
            if protocol and protocol != "pbbp2":
                raise FrontierError("protocol", 101)
            sock.settimeout(read_timeout)
            return cls(sock, leftover, clock)
        except FrontierError:
            try:
                sock.close()
            except OSError:
                pass
            raise
        except (OSError, ValueError):
            try:
                sock.close()
            except OSError:
                pass
            raise FrontierError("offline")

    @staticmethod
    def _handshake_response(sock):
        data = b""
        while b"\r\n\r\n" not in data:
            if len(data) > MAX_HANDSHAKE:
                raise FrontierError("protocol", 101)
            try:
                chunk = sock.recv(4096)
            except socket.timeout:
                raise FrontierError("offline")
            if not chunk:
                raise FrontierError("closed")
            data += chunk
            if len(data) > MAX_HANDSHAKE:
                raise FrontierError("protocol", 101)
        head, _, leftover = data.partition(b"\r\n\r\n")
        lines = head.decode("iso-8859-1", "replace").split("\r\n")
        try:
            status = int(lines[0].split()[1])
        except (IndexError, ValueError):
            raise FrontierError("protocol")
        headers = {}
        for line in lines[1:]:
            name, colon, value = line.partition(":")
            if colon:
                headers[name.strip().lower()] = value.strip()
        return status, headers, leftover

    def _recv_chunk(self):
        try:
            chunk = self.sock.recv(65536)
        except socket.timeout:
            raise WsTimeout()
        except OSError:
            raise FrontierError("offline")
        if not chunk:
            raise FrontierError("closed")
        self._rx.extend(chunk)

    def _take(self, n):
        while len(self._rx) < n:
            self._recv_chunk()
        out = bytes(self._rx[:n])
        del self._rx[:n]
        return out

    def send_frame(self, opcode, payload, fin=True):
        if isinstance(payload, str):
            payload = payload.encode("utf-8")
        mask = os.urandom(4)
        n = len(payload)
        first = (0x80 if fin else 0) | opcode
        if n < 126:
            header = struct.pack("!BB", first, 0x80 | n)
        elif n <= 0xFFFF:
            header = struct.pack("!BBH", first, 0x80 | 126, n)
        else:
            header = struct.pack("!BBQ", first, 0x80 | 127, n)
        masked = bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
        with self._send_lock:
            try:
                self.sock.sendall(header + mask + masked)
            except OSError:
                raise FrontierError("offline")

    def send_text(self, text):
        self.send_frame(0x1, text)

    def pong(self, payload=b""):
        self.send_frame(0xA, payload)

    def close(self, code=1000):
        if self.closed:
            return
        self.closed = True
        try:
            self.send_frame(0x8, struct.pack("!H", code))
        except (FrontierError, OSError):
            pass
        try:
            self.sock.close()
        except OSError:
            pass

    def abort(self):
        self.closed = True
        try:
            self.sock.shutdown(socket.SHUT_RDWR)
        except OSError:
            pass
        try:
            self.sock.close()
        except OSError:
            pass

    def recv_message(self):
        """Returns a complete data message or a ping/pong/close control message. Fragmented data is reassembled.
        Raises WsTimeout when no complete frame arrived in the read timeout; the manager uses that for heartbeat.
        Fragment state lives on the connection so a ping/pong can be returned between fragments without losing it."""
        while True:
            b1, b2 = self._take(2)
            fin, opcode = bool(b1 & 0x80), b1 & 0x0F
            masked = bool(b2 & 0x80)
            length = b2 & 0x7F
            if length == 126:
                length = struct.unpack("!H", self._take(2))[0]
            elif length == 127:
                length = struct.unpack("!Q", self._take(8))[0]
                if length > 0x7FFFFFFFFFFFFFFF:
                    raise FrontierError("protocol")
            if length > MAX_MESSAGE:
                try:
                    self.close(1009)
                except Exception:
                    pass
                raise FrontierError("protocol")
            mask = self._take(4) if masked else b""
            payload = self._take(length)
            if masked:
                payload = bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
            self.last_frame_at = self.clock()
            if opcode >= 0x8:
                if not fin or length > 125:
                    raise FrontierError("protocol")
                if opcode == 0x9:
                    self.pong(payload)
                    return Message(0x9, payload)
                if opcode == 0xA:
                    return Message(0xA, payload)
                if opcode == 0x8:
                    self.closed = True
                    try:
                        self.sock.close()
                    except OSError:
                        pass
                    return Message(0x8, payload)
                raise FrontierError("protocol")
            if opcode in (0x1, 0x2):
                if not fin:
                    if self._fragment_opcode is not None:
                        raise FrontierError("protocol")
                    self._fragment_opcode = opcode
                    self._fragments = bytearray(payload)
                    if len(self._fragments) > MAX_MESSAGE:
                        raise FrontierError("protocol")
                    continue
                return Message(opcode, payload)
            if opcode == 0x0:
                if self._fragment_opcode is None:
                    raise FrontierError("protocol")
                self._fragments.extend(payload)
                if len(self._fragments) > MAX_MESSAGE:
                    raise FrontierError("protocol")
                if fin:
                    op = self._fragment_opcode
                    out = bytes(self._fragments)
                    self._fragment_opcode = None
                    self._fragments = bytearray()
                    return Message(0x2 if op == 0x2 else 0x1, out)
                continue
            raise FrontierError("protocol")


# ---------------------------------------------------------------- reconnect policy

class ReconnectPolicy:
    def __init__(self, fail_limit=3, delays=(1.0, 2.0, 4.0, 8.0, 10.0), stable=60.0, cooldown=600.0):
        self.fail_limit = fail_limit
        self.delays = tuple(delays)
        self.stable = stable
        self.cooldown = cooldown
        self.failures = 0
        self.connected_at = 0.0
        self.cooldown_until = 0.0

    def opened(self, now):
        self.connected_at = now

    def cooldown_left(self, now):
        return max(0.0, self.cooldown_until - now)

    def disconnected(self, now):
        if self.connected_at and now - self.connected_at >= self.stable:
            self.failures = 0
        self.connected_at = 0.0
        self.failures += 1
        if self.failures >= self.fail_limit:
            self.cooldown_until = now + self.cooldown
            return {"polling": True, "delay": self.cooldown, "failures": self.failures}
        delay = self.delays[min(self.failures - 1, len(self.delays) - 1)] if self.delays else 1.0
        return {"polling": False, "delay": delay, "failures": self.failures}

    def force_cooldown(self, now, reason=""):
        self.failures = max(self.failures, self.fail_limit)
        self.connected_at = 0.0
        self.cooldown_until = now + self.cooldown
        return {"polling": True, "delay": self.cooldown, "failures": self.failures, "reason": reason}


# ---------------------------------------------------------------- manager

DEFAULT_SETTINGS = {
    "hi_interval": 15.0,
    "hi_timeout": 4.0,
    "loss_limit": 2,
    "stable": 60.0,
    "cooldown": 600.0,
    "connect_timeout": 5.0,
    "read_timeout": 0.5,
    "index_interval": 60.0,
}


def build_ws_url(access_key, device_id):
    query = [
        ("device_platform", "web"), ("version_code", "fws_1.0.0"), ("access_key", access_key),
        ("fpid", "1289"), ("aid", "751148"), ("device_id", device_id), ("xsack", "0"), ("xaack", "0"),
        ("xsqos", "0"), ("qos_sdk_version", "2"),
    ]
    return "wss://%s%s?%s" % (FRONTIER_HOST, FRONTIER_PATH, urlencode(query))


class FrontierManager:
    """Owns the WS thread and one generation of credentials. can_connect() returns (allowed, reason) from the main
    circuit; on_hint(session_ids, need_index) is the only path into business sync."""

    def __init__(self, client, on_hint, can_connect=None, log=lambda line: None, enabled=True, ws_url="", origin="",
                 settings=None, clock=time.monotonic, policy=None, on_catch_up=None):
        self.client = client
        self.on_hint = on_hint
        self.on_catch_up = on_catch_up
        self.can_connect = can_connect or (lambda: (True, ""))
        self.log = log
        self.enabled = bool(enabled)
        self.ws_url = ws_url
        self.origin = origin or getattr(client, "origin", "") or FRONTIER_ORIGIN
        self.settings = dict(DEFAULT_SETTINGS)
        if settings:
            self.settings.update({k: float(v) if k not in ("loss_limit",) else int(v)
                                  for k, v in settings.items() if k in DEFAULT_SETTINGS})
        self.clock = clock
        self.policy = policy or ReconnectPolicy(stable=self.settings["stable"], cooldown=self.settings["cooldown"])
        self.router = EventRouter(clock=clock, index_interval=self.settings["index_interval"])
        self._stop = threading.Event()
        self._wake = threading.Event()
        self._thread = None
        self._lock = threading.Lock()
        self._ws = None
        self._mode = "polling"
        self._reason = "disabled" if not self.enabled else "starting"
        self._key = ""
        self._device = ""
        self._key_retry = False
        self._handshake_retry = False
        self._suspend = ""
        self.stats = {"frames": 0, "bad_frames": 0, "events": 0, "wakeups": 0, "connects": 0}
        self.last_event_at_ms = 0  # wall time of the last decoded event; connector.status reports it as last_event

    # lifecycle and status

    def start(self):
        if self._thread is None:
            self._thread = threading.Thread(target=self._run, name="traelite-frontier", daemon=True)
            self._thread.start()

    def shutdown(self):
        self._stop.set()
        self._wake.set()
        with self._lock:
            ws = self._ws
            self._ws = None
        if ws is not None:
            ws.abort()
        self.clear_credentials()

    def suspend(self, reason="paused"):
        with self._lock:
            self._suspend = reason
            ws = self._ws
            self._mode = "polling"
            self._reason = reason
        if ws is not None:
            ws.abort()
        self._wake.set()

    def clear_credentials(self):
        self._key = ""
        self._device = ""

    def status(self):
        with self._lock:
            mode, reason = self._mode, self._reason
        if not self.enabled:
            mode, reason = "polling", "disabled"
        # last_event in connector.status is a date-time (protocol schema); the event's name is realtime_event.
        return {"realtime": "ws" if mode == "ws" else "polling", "realtime_reason": reason if mode != "ws" else "",
                "realtime_failures": self.policy.failures, "realtime_event": self.router.last_event[:40],
                "last_event_at_ms": self.last_event_at_ms}

    # connection loop

    def _allowed(self):
        if not self.enabled:
            return False, "disabled"
        try:
            value = self.can_connect()
        except Exception:
            return True, ""
        if isinstance(value, tuple):
            return bool(value[0]), str(value[1] if len(value) > 1 else "")
        return bool(value), ""

    def _set_state(self, mode, reason):
        with self._lock:
            self._mode, self._reason = mode, reason

    def _run(self):
        while not self._stop.is_set():
            allowed, reason = self._allowed()
            if not allowed:
                self._set_state("polling", reason or "paused")
                if reason in ("auth", "challenge", "forbidden", "paused"):
                    self.clear_credentials()
                self._stop.wait(2.0)
                continue
            if self._suspend:
                self._suspend = ""
            now = self.clock()
            left = self.policy.cooldown_left(now)
            if left > 0:
                with self._lock:
                    prior = self._reason
                self._set_state("polling", prior if prior not in ("", "starting", "ws") else "cooldown")
                self._stop.wait(min(left, 5.0))
                continue
            try:
                if not self._key or not self._device:
                    self._key, self._device = self.client.frontier_key()
                url = self.ws_url or build_ws_url(self._key, self._device)
                cookie = self.client.cookie_header() if hasattr(self.client, "cookie_header") else ""
                ws = WebSocket.connect(url, origin=self.origin, timeout=self.settings["connect_timeout"],
                                       read_timeout=self.settings["read_timeout"], clock=self.clock, cookie=cookie)
            except UpstreamError as e:
                self._key = ""
                if e.kind in ("auth", "forbidden") and not self._key_retry:
                    self._key_retry = True
                    continue
                if e.kind == "challenge":
                    self.policy.force_cooldown(now, "challenge")
                    self._set_state("polling", "challenge")
                    self._stop.wait(min(self.settings["cooldown"], 5.0))
                    continue
                result = self.policy.disconnected(now)
                self._set_state("polling", "ws_unavailable" if e.kind in ("auth", "forbidden") else e.kind)
                self._wait_failure(result)
                continue
            except FrontierError as e:
                if e.kind in ("auth", "forbidden") and not self._handshake_retry:
                    self._handshake_retry = True
                    self.clear_credentials()
                    continue
                if e.kind == "challenge":
                    self.policy.force_cooldown(now, "challenge")
                    self._set_state("polling", "challenge")
                    self._stop.wait(min(self.settings["cooldown"], 5.0))
                    continue
                result = self.policy.disconnected(now)
                reason = "ws_unavailable" if e.kind in ("auth", "forbidden") else e.kind
                self._set_state("polling", reason)
                self._wait_failure(result)
                continue
            self.policy.opened(now)
            self._key_retry = False
            self._handshake_retry = False
            self.stats["connects"] += 1
            with self._lock:
                self._ws = ws
            self._set_state("ws", "")
            if self.on_catch_up is not None:
                try:
                    self.on_catch_up()
                except Exception:
                    self.log("frontier catch-up hint failed")
            reason = "disconnected"
            try:
                self._serve(ws)
            except FrontierError as e:
                reason = e.kind
            except Exception as e:  # a malformed event must not end the connection thread
                reason = type(e).__name__
            finally:
                ws.close()
                with self._lock:
                    if self._ws is ws:
                        self._ws = None
                result = self.policy.disconnected(self.clock())
                with self._lock:
                    suspended = self._suspend
                self._set_state("polling", suspended or reason or "disconnected")
            if self._stop.is_set():
                break
            self._wait_failure(result)

    def _wait_failure(self, result):
        if self._stop.is_set():
            return
        if result.get("polling"):
            # Keep the specific reason (for example ws_unavailable) while the top of the loop waits out cooldown.
            self._key_retry = False
            self._handshake_retry = False
            return
        self._key_retry = False
        self._handshake_retry = False
        self._stop.wait(result.get("delay", 1.0))

    def _serve(self, ws):
        hi_interval = self.settings["hi_interval"]
        hi_timeout = self.settings["hi_timeout"]
        loss_limit = int(self.settings["loss_limit"])
        next_hi = self.clock() + hi_interval
        awaiting = 0.0
        losses = 0
        while not self._stop.is_set():
            if self._suspend:
                raise FrontierError("suspended")
            now = self.clock()
            if awaiting and now - awaiting >= hi_timeout:
                losses += 1
                if losses >= loss_limit:
                    raise FrontierError("heartbeat")
                awaiting = 0.0
                next_hi = now  # try the second hi immediately after the first loss
            elif not awaiting and now >= next_hi:
                ws.send_text("hi")
                awaiting = now
            try:
                message = ws.recv_message()
            except WsTimeout:
                continue
            now = self.clock()
            losses = 0
            if awaiting:
                awaiting = 0.0
                next_hi = now + hi_interval
            if message.opcode == 0x8:
                raise FrontierError("closed")
            if message.opcode in (0x9, 0xA):
                continue
            if message.opcode == 0x1:
                continue  # a text hi/other text frame is activity, not a protobuf event
            self.stats["frames"] += 1
            try:
                frame = decode_frame(message.payload)
                event = decode_event(frame)
            except (ValueError, UnicodeDecodeError):
                self.stats["bad_frames"] = min(self.stats["bad_frames"] + 1, BAD_FRAME_LIMIT)
                continue
            self.stats["events"] += 1
            self.last_event_at_ms = int(time.time() * 1000)
            hint = self.router.route(event["event"], event["data"], event["service"], event["msg_id"],
                                     event["log_id_new"])
            if not hint:
                continue
            sessions = hint.get("sessions") or []
            need_index = bool(hint.get("need_index") or hint.get("merged_index"))
            if not sessions and not need_index:
                continue
            self.stats["wakeups"] += 1
            try:
                self.on_hint(sessions, need_index)
            except Exception:
                self.log("frontier hint dispatch failed")
