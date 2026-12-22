"""R2 acceptance matrix: QR + cookie login, same-origin confirmation, cookie renewal, RFC6455/pbbp2, event hints,
idempotent sync, reconnect degradation and logout.

All upstreams are synthetic loopback servers. The QR HTTP endpoints are added to the existing mock's per-instance
handler class; the Frontier server is a small raw-socket RFC6455 implementation. No account, token, cookie or message
here is real.
"""
import base64
import hashlib
import io
import json
import os
import socket
import struct
import threading
import time
import unittest
import urllib.error
from email.message import Message
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlsplit

from helpers import Case, mock_server
from traelite_persona import frontier, passport_login
from traelite_persona.frontier import EventRouter, Frame, ReconnectPolicy, WebSocket
from traelite_persona.trae_http import Client, UpstreamError, merge_cookie_header

DM = "7300000000000000000"
AGENT = "6100000000000000001"
MSG = "/api/coze_claw/message/list"
MGET = "/api/coze_claw/conversation/mget"
QR_TOKEN = "qr-token-synthetic-0001"
ACCOUNT_UID = "demo-account-uid-0001"
QR_COOKIE = mock_server.GOOD_COOKIE
SET_COOKIES = [
    "sessionid=demo-session-0001; Path=/; HttpOnly",
    "uid_tt=demo-uid-0001; Path=/",
    "passport_csrf_token=demo-csrf-0001; Path=/",
]


def wait_until(predicate, timeout=5.0, message="condition not reached"):
    deadline = time.time() + timeout
    while time.time() < deadline:
        if predicate():
            return True
        time.sleep(0.02)
    raise AssertionError(message)


# ---------------------------------------------------------------- QR/passport GET on the existing mock

class R2State:
    def __init__(self, base_url):
        self.base_url = base_url
        self.lock = threading.RLock()
        self.start = "ok"  # ok|404|missing|image|business|challenge|500
        self.polls = [{"state": "new"}]
        self.account = "ok"  # ok|empty|404
        self.key_status = 200
        self.key_data = {"access_key": "demo-frontier-key-0001", "device_id": "demo-device-0001"}
        self.gets = []
        self.poll_tokens = []
        self.key_calls = 0
        self.redirect_hits = 0
        self.cross_url = ""


def install_get(mock):
    """Adds GET routes to this Mock instance's own handler class (each Mock builds a fresh class)."""
    state = R2State(mock.base_url)
    handler_cls = mock.server.RequestHandlerClass

    def write_reply(handler, status, doc=None, raw=None, headers=None, cookies=None):
        payload = raw if raw is not None else json.dumps(doc if doc is not None else {"code": 0}).encode()
        handler.send_response(status)
        for key, value in (headers or {}).items():
            handler.send_header(key, value)
        for value in cookies or []:
            handler.send_header("Set-Cookie", value)
        handler.send_header("Content-Type", "application/json")
        handler.send_header("Content-Length", str(len(payload)))
        handler.end_headers()
        try:
            handler.wfile.write(payload)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def do_GET(self):
        parts = urlsplit(self.path)
        path, query = parts.path, parse_qs(parts.query)
        with state.lock:
            state.gets.append(self.path)
        if path == passport_login.QR_START_PATH:
            mode = state.start
            if mode == "404":
                return write_reply(self, 404, {"code": 404})
            if mode == "500":
                return write_reply(self, 500, {"code": 500})
            if mode == "challenge":
                return write_reply(self, 200, {"code": 0}, headers={"x-vc-bdturing-parameters": "{}"})
            if mode == "missing":
                return write_reply(self, 200, {"code": 0, "data": {"token": QR_TOKEN}})
            if mode == "no_token":
                return write_reply(self, 200, {"code": 0, "data": {"qrcode": "qr://synthetic-login"}})
            if mode == "image":
                return write_reply(self, 200, {"code": 0, "data": {
                    "token": QR_TOKEN, "qrcode": "data:image/png;base64,AAAA"}})
            if mode == "business":
                return write_reply(self, 200, {"code": 70001, "data": {}})
            return write_reply(self, 200, {"code": 0, "data": {"token": QR_TOKEN, "qrcode": "qr://synthetic-login"}})
        if path == passport_login.QR_POLL_PATH:
            with state.lock:
                state.poll_tokens.append((query.get("token") or [""])[0])
                if len(state.polls) > 1:
                    item = state.polls.pop(0)
                else:
                    item = state.polls[0]
            if isinstance(item, str):
                item = {"state": item}
            status = int(item.get("status", 200))
            headers = dict(item.get("headers") or {})
            location = item.get("location")
            if location == "same":
                location = state.base_url + "/passport/web/confirm-next"
            elif location == "cross":
                location = state.cross_url
            if location:
                headers["Location"] = location
            if item.get("hang"):
                time.sleep(float(item["hang"]))
            doc = item.get("doc")
            if doc is None:
                data = {"status": item.get("state", "new")}
                redirect = item.get("redirect")
                if redirect == "same":
                    data["redirect_url"] = state.base_url + "/passport/web/confirm-next"
                elif redirect == "cross":
                    data["redirect_url"] = state.cross_url
                doc = {"code": 0, "data": data}
            return write_reply(self, status, doc, raw=item.get("raw"), headers=headers,
                               cookies=item.get("cookies"))
        if path == passport_login.ACCOUNT_INFO_PATH:
            if state.account == "404":
                return write_reply(self, 404, {"code": 404})
            if state.account == "empty":
                return write_reply(self, 200, {"code": 0, "data": {}})
            return write_reply(self, 200, {"code": 0, "data": {
                "user_id": ACCOUNT_UID, "screen_name": "合成账号"}})
        if path == "/api/coze_claw/resource/get_frontier_key":
            with state.lock:
                state.key_calls += 1
            if state.key_status != 200:
                return write_reply(self, state.key_status, {"code": state.key_status})
            return write_reply(self, 200, {"code": 0, "data": state.key_data})
        if path == "/passport/web/confirm-next":
            with state.lock:
                state.redirect_hits += 1
            return write_reply(self, 200, {"code": 0}, cookies=SET_COOKIES)
        return write_reply(self, 404, {"code": 404})

    handler_cls.do_GET = do_GET
    return state


class _SpyHandler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        self.server.hits += 1
        payload = b"ok"
        self.send_response(200)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)


class CrossOriginSpy:
    def __init__(self):
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), _SpyHandler)
        self.server.hits = 0
        self.port = self.server.server_address[1]
        self.url = "http://127.0.0.1:%d/confirm" % self.port
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)

    def start(self):
        self.thread.start()
        return self

    def stop(self):
        self.server.shutdown()
        self.server.server_close()


class R2Case(Case):
    config = {"login_method": "auto"}
    frontier_url = ""
    frontier_settings = None

    def setUp(self):
        super().setUp()
        self.r2 = install_get(self.mock)
        self.addCleanup(self._stop_connector)

    def _stop_connector(self):
        try:
            self.conn.stop()
        except Exception:
            pass

    def make(self, store=None, hub=None):
        cfg = {"base_url": self.mock.base_url, "organization_id": mock_server.ORG,
               "enterprise_id": mock_server.ENTERPRISE}
        cfg.update(self.config)
        from traelite_persona.connector import Connector
        from traelite_persona.store import Store
        c = Connector(store or Store(os.path.join(self.dir, "traelite.db")), hub or self.hub, cfg,
                      make_client=lambda url, cookie, **kw: mock_server_client(url, cookie, **kw),
                      clock=self.clock, frontier_url=self.frontier_url,
                      frontier_settings=self.frontier_settings)
        c.loaded.set()
        return c

    def cookie_login(self, cookie=mock_server.GOOD_COOKIE):
        out = self.conn.login_step({"step": "cookie", "values": {"cookie": cookie}})
        self.assertTrue(out.get("done"), out)
        return out

    def qr_start(self):
        out = self.conn.login_step({"step": "", "values": {}})
        self.assertEqual(out.get("step"), "scan", out)
        self.assertEqual(out.get("kind"), "qr")
        self.assertEqual(out.get("interval"), 2)
        return out

    def qr_poll(self):
        return self.conn.login_step({"step": "scan", "values": {}})


def mock_server_client(base_url, cookie, **kw):
    from helpers import fast_client
    return fast_client(base_url, cookie, **kw)


# ---------------------------------------------------------------- protobuf test encoder

def pb_varint(n):
    out = bytearray()
    while True:
        b = n & 0x7F
        n >>= 7
        if n:
            out.append(b | 0x80)
        else:
            out.append(b)
            return bytes(out)


def pb_key(field, wire):
    return pb_varint((field << 3) | wire)


def pb_uint(field, value):
    return pb_key(field, 0) + pb_varint(value)


def pb_bytes(field, value):
    if isinstance(value, str):
        value = value.encode("utf-8")
    return pb_key(field, 2) + pb_varint(len(value)) + value


def pb_fixed64(field, value=b"12345678"):
    return pb_key(field, 1) + value


def pb_fixed32(field, value=b"1234"):
    return pb_key(field, 5) + value


def pb_header(key, value):
    return pb_bytes(1, key) + pb_bytes(2, value)


def encoded_frame(event="message", payload=b'{"session_id":"%s"}' % DM.encode(), service=1778, msg_id="m-1",
                  required=True, extra=b""):
    raw = b""
    if required:
        raw += pb_uint(1, 11) + pb_uint(2, 22) + pb_uint(3, service) + pb_uint(4, 1)
    raw += pb_bytes(5, pb_header("k", "v"))
    raw += pb_bytes(6, "json") + pb_bytes(7, event) + pb_bytes(8, payload)
    raw += pb_bytes(11, msg_id) + pb_uint(12, 1) + extra
    return raw


# ---------------------------------------------------------------- raw-socket RFC6455 mock

class ServerLink:
    def __init__(self, sock):
        self.sock = sock
        self.lock = threading.Lock()
        self.frames = []
        self.texts = []

    def _read(self, n):
        out = b""
        while len(out) < n:
            chunk = self.sock.recv(n - len(out))
            if not chunk:
                raise EOFError
            out += chunk
        return out

    def recv_frame(self):
        try:
            b1, b2 = self._read(2)
        except socket.timeout:
            return frontier.Message(-1, b"")
        except (OSError, EOFError):
            return None
        opcode = b1 & 0x0F
        length = b2 & 0x7F
        masked = bool(b2 & 0x80)
        if length == 126:
            length = struct.unpack("!H", self._read(2))[0]
        elif length == 127:
            length = struct.unpack("!Q", self._read(8))[0]
        mask = self._read(4) if masked else b""
        payload = self._read(length) if length else b""
        if masked:
            payload = bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
        with self.lock:
            self.frames.append((opcode, payload))
            if opcode == 1:
                self.texts.append(payload.decode("utf-8", "replace"))
        return frontier.Message(opcode, payload)

    def send_frame(self, opcode, payload=b"", fin=True):
        if isinstance(payload, str):
            payload = payload.encode()
        first = (0x80 if fin else 0) | opcode
        n = len(payload)
        if n < 126:
            head = struct.pack("!BB", first, n)
        elif n <= 0xFFFF:
            head = struct.pack("!BBH", first, 126, n)
        else:
            head = struct.pack("!BBQ", first, 127, n)
        self.sock.sendall(head + payload)

    def send_text(self, text):
        self.send_frame(1, text)

    def send_binary(self, payload):
        self.send_frame(2, payload)

    def has_opcode(self, opcode):
        with self.lock:
            return any(op == opcode for op, _ in self.frames)

    def close(self):
        try:
            self.sock.close()
        except OSError:
            pass


class MockFrontier:
    """mode: ok|401|bad_accept|bad_protocol. behavior(link) overrides the default hi-echo loop."""

    def __init__(self, mode="ok", behavior=None):
        self.mode = mode
        self.behavior = behavior
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.sock.bind(("127.0.0.1", 0))
        self.sock.listen(20)
        self.sock.settimeout(0.2)
        self.port = self.sock.getsockname()[1]
        self.url = "ws://127.0.0.1:%d/ws/v2" % self.port
        self._stop = threading.Event()
        self.accepted = 0
        self.links = []
        self.paths = []
        self.headers = []
        self.lock = threading.Lock()
        self.thread = threading.Thread(target=self._accept, name="r2-ws-mock", daemon=True)

    def start(self):
        self.thread.start()
        return self

    def stop(self):
        self._stop.set()
        try:
            self.sock.close()
        except OSError:
            pass
        with self.lock:
            links = list(self.links)
        for link in links:
            link.close()
        self.thread.join(timeout=2)

    def _accept(self):
        while not self._stop.is_set():
            try:
                conn, _ = self.sock.accept()
            except socket.timeout:
                continue
            except OSError:
                return
            with self.lock:
                self.accepted += 1
            threading.Thread(target=self._handle, args=(conn,), daemon=True).start()

    def _handle(self, conn):
        conn.settimeout(2)
        data = b""
        try:
            while b"\r\n\r\n" not in data and len(data) < 16384:
                chunk = conn.recv(4096)
                if not chunk:
                    conn.close()
                    return
                data += chunk
            head = data.split(b"\r\n\r\n", 1)[0].decode("iso-8859-1")
            lines = head.split("\r\n")
            headers = {}
            for line in lines[1:]:
                k, _, v = line.partition(":")
                headers[k.lower()] = v.strip()
            with self.lock:
                self.paths.append(lines[0])
                self.headers.append(headers)
            if self.mode in ("401", "403"):
                conn.sendall(("HTTP/1.1 %d Denied\r\nContent-Length: 0\r\n\r\n" %
                              (401 if self.mode == "401" else 403)).encode())
                conn.close()
                return
            key = headers.get("sec-websocket-key", "")
            accept = base64.b64encode(hashlib.sha1((key + frontier.WS_GUID).encode()).digest()).decode()
            if self.mode == "bad_accept":
                accept = "not-the-accept"
            if self.mode == "bad_protocol":
                protocol = "Sec-WebSocket-Protocol: other\r\n"
            elif self.mode == "no_protocol":
                protocol = ""
            else:
                protocol = "Sec-WebSocket-Protocol: pbbp2\r\n"
            response = ("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
                         "Sec-WebSocket-Accept: %s\r\n%s\r\n" % (accept, protocol)).encode()
            conn.sendall(response)
            conn.settimeout(0.2)
            link = ServerLink(conn)
            with self.lock:
                self.links.append(link)
            if self.behavior is not None:
                self.behavior(link)
                return
            while not self._stop.is_set():
                msg = link.recv_frame()
                if msg is None or msg.opcode == 8:
                    break
                if msg.opcode < 0:
                    continue
                if msg.opcode == 1 and msg.payload.decode("utf-8", "replace") == "hi":
                    link.send_text("hi")
        except (OSError, EOFError, ValueError, UnicodeDecodeError):
            pass
        finally:
            try:
                conn.close()
            except OSError:
                pass


def manager_settings(**kw):
    out = {"hi_interval": 0.08, "hi_timeout": 0.08, "loss_limit": 2, "read_timeout": 0.02,
           "connect_timeout": 1.0, "cooldown": 30.0, "stable": 60.0}
    out.update(kw)
    return out


class KeyClient:
    origin = "https://lite.trae.cn"

    def frontier_key(self):
        return "demo-frontier-key-0001", "demo-device-0001"


# ---------------------------------------------------------------- scenarios 1-5: login and cookies

class QRMatrixTest(R2Case):
    def test_01_qr_unavailable_falls_back_without_saving(self):
        for mode in ("404", "missing", "no_token", "image", "business"):
            self.r2.start = mode
            before = len([p for p in self.r2.gets if p.startswith(passport_login.QR_POLL_PATH)])
            out = self.conn.login_step({"step": "", "values": {}})
            self.assertEqual(out["step"], "cookie", (mode, out))
            self.assertTrue(out["fields"] and out["fields"][0]["name"] == "cookie")
            self.assertIsNone(self.hub.secret, mode)
            self.assertEqual(len(self.r2.poll_tokens), before)
        self.assertEqual(len([p for p in self.r2.gets if p.startswith(passport_login.QR_START_PATH)]), 5)

    def test_02_state_vocabulary_and_two_expiries(self):
        self.qr_start()
        self.r2.polls = ["new", "scanned", "expired", "expired"]
        out = self.qr_poll()
        self.assertEqual(out["step"], "scan")
        out = self.qr_poll()
        self.assertIn("已扫码", out["hint"])
        self.assertIsNone(self.hub.secret)
        starts_before = len([p for p in self.r2.gets if p.startswith(passport_login.QR_START_PATH)])
        out = self.qr_poll()  # first expiry rotates the token once
        self.assertEqual(out["step"], "scan", out)
        starts_after = len([p for p in self.r2.gets if p.startswith(passport_login.QR_START_PATH)])
        self.assertEqual(starts_after, starts_before + 1)
        out = self.qr_poll()  # second expiry gives the cookie form
        self.assertEqual(out["step"], "cookie", out)
        self.assertIsNone(self.hub.secret)

        self.conn.login_step({"step": "", "values": {}})
        self.r2.polls = ["mystery-state"]
        out = self.qr_poll()
        self.assertEqual(out["step"], "cookie")
        self.assertIn("无法识别", out["error"])
        self.assertIsNone(self.hub.secret)

    def test_03_confirmed_cookie_and_same_origin_redirect(self):
        self.qr_start()
        self.r2.polls = [{"state": "confirmed", "cookies": SET_COOKIES}]
        out = self.qr_poll()
        self.assertTrue(out.get("done"), out)
        self.assertEqual(self.hub.saved()["login_method"], "qr")
        self.assertEqual(self.hub.saved()["account_id"], self.conn.account)
        first_id = self.conn.account

        # A fresh connector/account flow: confirmation carries no cookie, only a same-origin redirect_url.
        self.conn.logout({})
        self.r2.redirect_hits = 0
        self.conn.login_step({"step": "", "values": {}})
        self.r2.polls = [{"state": "confirmed", "redirect": "same"}]
        out = self.qr_poll()
        self.assertTrue(out.get("done"), out)
        self.assertEqual(self.r2.redirect_hits, 1)
        self.assertEqual(self.conn.account, first_id)

    def test_03_cross_origin_redirect_is_never_followed(self):
        spy = CrossOriginSpy().start()
        self.addCleanup(spy.stop)
        self.r2.cross_url = spy.url
        self.qr_start()
        self.r2.polls = [{"state": "confirmed", "redirect": "cross"}]
        out = self.qr_poll()
        self.assertEqual(out["step"], "cookie")
        self.assertIn("阻止", out["error"])
        self.assertEqual(spy.server.hits, 0)
        self.assertIsNone(self.hub.secret)

    def test_04_network_keeps_token_but_429_and_challenge_stop(self):
        self.qr_start()
        self.r2.polls = [{"status": 500}]
        out = self.qr_poll()
        self.assertEqual(out["step"], "scan")
        self.assertIn("网络", out["error"])
        self.assertEqual(len(self.r2.poll_tokens), 1)
        self.qr_poll()
        self.assertEqual(self.r2.poll_tokens[-1], QR_TOKEN)
        self.clock.advance(31000)
        out = self.qr_poll()
        self.assertEqual(out["step"], "cookie")

        self.conn.login_step({"step": "", "values": {}})
        self.r2.polls = [{"status": 429, "headers": {"Retry-After": "30"}}]
        out = self.qr_poll()
        self.assertEqual(out["step"], "cookie")
        self.assertIn("限流", out["error"])

        self.conn.login_step({"step": "", "values": {}})
        self.r2.polls = [{"status": 200, "headers": {"x-vc-bdturing-parameters": "{}"},
                          "doc": {"code": 0, "data": {"status": "new"}}}]
        out = self.qr_poll()
        self.assertEqual(out["step"], "cookie")
        self.assertIn("安全验证", out["error"])

        # A verification page detected from its HTML body stops QR just like the challenge header.
        self.conn.login_step({"step": "", "values": {}})
        self.r2.polls = [{"status": 200, "raw": b"<html>captcha verify_center</html>"}]
        out = self.qr_poll()
        self.assertEqual(out["step"], "cookie")
        self.assertIn("安全验证", out["error"])

        # A real socket timeout is also an offline poll failure and carries no token in its error.
        self.r2.polls = [{"status": 200, "hang": 1, "state": "new"}]
        slow = Client(self.mock.base_url, "", timeout=0.2, pace=(0, 0))
        with self.assertRaises(UpstreamError) as cm:
            passport_login.poll_qr(slow, QR_TOKEN, self.mock.base_url + "/")
        self.assertEqual(cm.exception.kind, "offline")
        safe_log = "\n".join(self.hub.lines)
        self.assertNotIn(QR_TOKEN, safe_log)
        self.assertNotIn(mock_server.GOOD_COOKIE, safe_log)
        self.assertNotIn(QR_TOKEN, json.dumps(out, ensure_ascii=False))

    def test_identity_and_missing_uid_account_step(self):
        self.cookie_login()
        cookie_id = self.conn.account
        self.conn.logout({})
        self.conn.login_step({"step": "", "values": {}})
        self.r2.polls = [{"state": "confirmed", "cookies": SET_COOKIES}]
        self.assertTrue(self.qr_poll().get("done"))
        self.assertEqual(self.conn.account, cookie_id)

        # No account UID and no uid_tt: the verified cookie waits in memory for a required local label.
        self.conn.logout({})
        self.r2.account = "empty"
        cookie = "sessionid=demo-session-0001"
        self.mock.cookies.add(cookie)
        out = self.conn.login_step({"step": "cookie", "values": {"cookie": cookie}})
        self.assertEqual(out["step"], "account", out)
        self.assertIsNone(self.hub.secret)
        out = self.conn.login_step({"step": "account", "values": {"account": "  "}})
        self.assertEqual(out["step"], "account")
        self.assertTrue(out.get("error"))
        out = self.conn.login_step({"step": "account", "values": {"account": "合成备注"}})
        self.assertTrue(out.get("done"), out)
        self.assertIn("label:", self.conn.account)
        self.assertEqual(self.hub.saved()["account_name"], "合成备注")

        # The pending cookie expires after five minutes and is never written to SQLite.
        self.conn.logout({})
        out = self.conn.login_step({"step": "cookie", "values": {"cookie": cookie}})
        self.assertEqual(out["step"], "account")
        self.clock.advance(301000)
        out = self.conn.login_step({"step": "account", "values": {"account": "迟到备注"}})
        self.assertEqual(out["step"], "cookie")
        self.assertIn("过期", out["error"])


    def test_cookie_mode_skips_qr_and_v1_secret_is_upgraded_in_memory(self):
        self.conn.config["login_method"] = "cookie"
        out = self.conn.login_step({"step": "", "values": {}})
        self.assertEqual(out["step"], "cookie")
        self.assertFalse(any(p.startswith(passport_login.QR_START_PATH) for p in self.r2.gets))
        self.cookie_login()

        old_id = self.conn.account
        self.conn.config["realtime_enabled"] = False
        v1 = {"v": 1, "cookie": mock_server.GOOD_COOKIE, "account_id": old_id, "account_name": "旧备注"}
        self.conn._begin(v1)
        self.assertEqual(self.conn.session["v"], 2)
        self.assertEqual(self.conn.session["account_id"], old_id)
        self.assertEqual(self.conn.session["account_name"], "旧备注")
        status = self.conn.status({})
        self.assertEqual(status["realtime"], "polling")
        self.assertEqual(status["realtime_reason"], "disabled")
        self.assertEqual(self.conn._tool_status({})["realtime"], "polling")


class _FakePassportResponse:
    def __init__(self, status, headers, raw=b"{}"):
        self.status = status
        self.headers = headers
        self.raw = raw

    def getcode(self):
        return self.status

    def read(self, size=-1):
        return self.raw

    def __enter__(self):
        return self

    def __exit__(self, *args):
        return False


class _FakePassportOpener:
    def __init__(self, status, headers):
        self.status = status
        self.headers = headers
        self.calls = 0

    def open(self, req, timeout=15):
        self.calls += 1
        if self.status >= 300:
            raise urllib.error.HTTPError(req.full_url, self.status, "synthetic", self.headers, io.BytesIO(b"{}"))
        return _FakePassportResponse(self.status, self.headers)


class PassportCookieIsolationTest(unittest.TestCase):
    initial_cookie = "sessionid=good; uid_tt=uid-good"

    def make_client(self, status):
        headers = Message()
        headers["Set-Cookie"] = "sessionid=replaced; Path=/"
        opener = _FakePassportOpener(status, headers)
        client = Client("http://127.0.0.1:9", self.initial_cookie, pace=(0, 0), opener=opener)
        return client, opener

    def test_failure_statuses_keep_cookie_but_2xx_and_3xx_merge(self):
        for status in (400, 401, 403, 404):
            with self.subTest(status=status):
                client, opener = self.make_client(status)
                reply = client.passport_get("/passport/synthetic")
                self.assertEqual(reply.status, status)
                self.assertEqual(client.cookie_header(), self.initial_cookie)
                self.assertEqual(opener.calls, 1)

        for status, kind in ((429, "rate_limited"), (500, "offline")):
            with self.subTest(status=status):
                client, _ = self.make_client(status)
                with self.assertRaises(UpstreamError) as cm:
                    client.passport_get("/passport/synthetic")
                self.assertEqual(cm.exception.kind, kind)
                self.assertEqual(client.cookie_header(), self.initial_cookie)

        for status in (200, 302):
            with self.subTest(status=status):
                client, _ = self.make_client(status)
                reply = client.passport_get("/passport/synthetic")
                self.assertEqual(reply.status, status)
                self.assertEqual(client.cookie_header(), "sessionid=replaced; uid_tt=uid-good")


class CookieRenewalTest(R2Case):
    config = {"login_method": "cookie"}

    def test_05_success_rotates_cookie_but_401_clear_headers_do_not(self):
        self.cookie_login()
        self.assertEqual(self.hub.saved()["v"], 2)
        self.assertEqual(self.hub.saved()["login_method"], "cookie")
        self.assertIsInstance(self.hub.saved()["saved_at"], int)
        rotated = "sessionid=rotated-session-0002; uid_tt=demo-uid-0001; passport_csrf_token=demo-csrf-0001"
        self.mock.faults.append(("/api/bff/conversation/list_v35", {
            "status": 200, "body": {"code": 0, "data": {}},
            "headers": {"Set-Cookie": "sessionid=rotated-session-0002; Path=/"}}))
        self.conn.syncer.client.probe()
        self.assertIn("sessionid=rotated-session-0002", self.conn.syncer.client.cookie_header())
        self.assertEqual(self.hub.saved()["cookie"], rotated)

        self.mock.faults.append(("/api/bff/conversation/list_v35", {
            "status": 401, "headers": {"Set-Cookie": "sessionid=; Max-Age=0; Path=/"}}))
        with self.assertRaises(UpstreamError) as cm:
            self.conn.syncer.client.probe()
        self.assertEqual(cm.exception.kind, "auth")
        self.assertIn("rotated-session-0002", self.conn.syncer.client.cookie_header())
        self.assertEqual(self.hub.saved()["cookie"], rotated)

        self.conn.store.db.execute("PRAGMA wal_checkpoint(FULL)")
        disk = self.db_bytes()
        text = "\n".join(self.hub.lines) + json.dumps(self.conn.status({}), ensure_ascii=False)
        for secret in ("rotated-session-0002", "demo-session-0001", "demo-uid-0001", QR_TOKEN):
            self.assertNotIn(secret.encode(), disk)
            self.assertNotIn(secret, text)

    def test_cookie_merge_expiry_and_same_origin_rules(self):
        merged = merge_cookie_header("a=1; b=2", ["a=3; Path=/", "b=; Max-Age=0", "c=4"])
        self.assertEqual(merged, "a=3; c=4")
        self.assertEqual(merge_cookie_header("a=1", ["a=; Expires=Thu, 01 Jan 1970 00:00:00 GMT"]), "")
        self.assertTrue(passport_login.same_origin("/passport/next", self.mock.base_url))
        self.assertFalse(passport_login.same_origin("http://example.invalid/next", self.mock.base_url))
        self.assertFalse(passport_login.same_origin(self.mock.base_url.replace("http://", "https://") + "/next",
                                                    self.mock.base_url))


# ---------------------------------------------------------------- scenarios 6-7: codec and RFC6455

class FrameCodecTest(unittest.TestCase):
    def test_06_unknown_fields_are_skipped_and_headers_decoded(self):
        raw = encoded_frame(extra=pb_uint(13, 7) + pb_fixed64(14) + pb_bytes(15, b"x") + pb_fixed32(16))
        frame = frontier.decode_frame(raw)
        self.assertIsInstance(frame, Frame)
        self.assertEqual(frame["SeqID"], 11)
        self.assertEqual(frame["service"], 1778)
        self.assertEqual(frame["payloadType"], "message")
        self.assertEqual(frame.headers["k"], "v")
        event = frontier.decode_event(frame)
        self.assertEqual(event["event"], "message")
        self.assertEqual(event["data"]["session_id"], DM)

    def test_07_bad_protobuf_missing_required_oversize_and_bad_wire(self):
        with self.assertRaises(ValueError):
            frontier.decode_frame(pb_bytes(7, "message") + pb_bytes(8, b"{}"))
        with self.assertRaises(ValueError):
            frontier.decode_frame(pb_uint(1, 1) + pb_uint(2, 2) + pb_uint(3, 3) + pb_uint(4, 4)
                                  + pb_key(13, 3) + b"\x00")
        with self.assertRaises(ValueError):
            frontier.decode_frame(pb_uint(1, 1) + pb_uint(2, 2) + pb_uint(3, 3) + pb_uint(4, 4)
                                  + pb_key(8, 2) + pb_varint(frontier.MAX_MESSAGE + 1))
        with self.assertRaises(ValueError):
            frontier.decode_frame(b"\x08\x80")
        event = frontier.decode_event(encoded_frame(payload=b"not-json"))
        self.assertEqual(event["data"], "not-json")  # invalid JSON is text, not a crash

    def test_event_whitelist_account_and_dedup(self):
        router = EventRouter(account=ACCOUNT_UID, account_hash="hashed", clock=lambda: 0.0)
        hint = router.route("message", {"session_id": DM}, service=1778, msg_id="a")
        self.assertEqual(hint["sessions"], [DM])
        self.assertIsNone(router.route("message", {"session_id": DM}, service=1778, msg_id="a"))
        self.assertIsNone(router.route("message", {"session_id": DM, "_account_id": "other"}, service=1778))
        self.assertIsNotNone(router.route("message", {"session_id": DM, "_account_id": "hashed"}, service=1778,
                                           msg_id="c"))
        self.assertIsNone(router.route("message", {"session_id": DM}, service=1777, msg_id="d"))
        self.assertIsNone(router.route("todolist", {"session_id": DM}, service=1778, msg_id="e"))
        self.assertTrue(router.route("unknown-event", {}, service=1778, msg_id="f")["need_index"])
        self.assertFalse(router.route("unknown-event-2", {}, service=1778, msg_id="g")["need_index"])

    def test_ws_url_has_exact_host_query_and_no_cookie(self):
        url = frontier.build_ws_url("key-synthetic", "device-synthetic")
        parts = urlsplit(url)
        self.assertEqual((parts.scheme, parts.hostname, parts.path), ("wss", "frontier-lite.trae.cn", "/ws/v2"))
        query = parse_qs(parts.query)
        self.assertEqual(query["fpid"], ["1289"])
        self.assertEqual(query["aid"], ["751148"])
        self.assertEqual(query["xsqos"], ["0"])
        self.assertNotIn("cookie", parts.query.lower())


class RFC6455Test(unittest.TestCase):
    def test_06_handshake_ping_fragmentation_and_binary_frame(self):
        received = {}

        def behavior(link):
            link.send_frame(9, b"ping")
            link.send_binary(encoded_frame(msg_id="ws-1"))
            link.send_frame(2, b'{"session":', fin=False)
            link.send_frame(9, b"mid-fragment")
            link.send_frame(0, b'"synthetic"}', fin=True)
            deadline = time.time() + 3
            while time.time() < deadline and not link.has_opcode(10):
                msg = link.recv_frame()
                if msg is None:
                    break
            received["pong"] = link.has_opcode(10)

        server = MockFrontier(behavior=behavior).start()
        self.addCleanup(server.stop)
        ws = WebSocket.connect(server.url, origin="http://127.0.0.1", read_timeout=2)
        self.addCleanup(ws.close)
        msg = ws.recv_message()
        self.assertEqual(msg.opcode, 9)
        msg = ws.recv_message()
        self.assertEqual(msg.opcode, 2)
        self.assertEqual(frontier.decode_frame(msg.payload).msg_id, "ws-1")
        msg = ws.recv_message()
        self.assertEqual(msg.opcode, 9)  # ping between fragments is returned but does not lose the reassembly state
        msg = ws.recv_message()
        self.assertEqual(msg.payload, b'{"session":"synthetic"}')
        wait_until(lambda: received.get("pong"), message="server did not receive pong")
        self.assertEqual(server.headers[0].get("sec-websocket-protocol"), "pbbp2")

    def test_handshake_rejects_bad_accept_protocol_and_401(self):
        for mode, kind in (("bad_accept", "protocol"), ("bad_protocol", "protocol"), ("401", "auth"),
                           ("403", "forbidden")):
            server = MockFrontier(mode=mode).start()
            try:
                with self.assertRaises(frontier.FrontierError) as cm:
                    WebSocket.connect(server.url, read_timeout=1)
                self.assertEqual(cm.exception.kind, kind, mode)
            finally:
                server.stop()

    def test_07_bad_frame_is_counted_but_connection_and_later_event_survive(self):
        def behavior(link):
            link.send_binary(b"\x08\x01")  # field 1 only: missing required fields
            link.send_binary(encoded_frame(msg_id="after-bad"))
            while True:
                msg = link.recv_frame()
                if msg is None or msg.opcode == 8:
                    return
                if msg.opcode == 1 and msg.payload == b"hi":
                    link.send_text("hi")

        server = MockFrontier(behavior=behavior).start()
        self.addCleanup(server.stop)
        hints = []
        manager = frontier.FrontierManager(KeyClient(), lambda ids, idx: hints.append((ids, idx)),
                                           ws_url=server.url, settings=manager_settings(),
                                           on_catch_up=lambda: None)
        manager.start()
        self.addCleanup(manager.shutdown)
        wait_until(lambda: manager.stats["bad_frames"] >= 1 and manager.stats["events"] >= 1,
                   message="bad frame killed the connection")
        wait_until(lambda: hints, message="valid event after bad frame did not wake sync")
        self.assertEqual(hints[0][0], [DM])
        self.assertEqual(manager.status()["realtime"], "ws")
        self.assertNotIn("demo-frontier-key-0001", json.dumps(manager.status()))
        wait_until(lambda: any("hi" in link.texts for link in server.links),
                   message="manager did not send the text hi heartbeat")
        manager.shutdown()


# ---------------------------------------------------------------- scenarios 8-11: scheduler, degradation, auth

class HintSyncTest(R2Case):
    config = {"login_method": "cookie"}

    def setUp(self):
        super().setUp()
        self.cookie_login()
        self.round()
        self.w = self.mock.world

    def test_08_duplicate_push_and_poll_store_once_and_keep_inbox_activity(self):
        # Give the live cursor a positive watermark first, so the next overlap request is exactly hi-1.
        self.w.add(DM, mock_server.reply(self.w.tick(), AGENT, "示例助手A", "早先消息", mid="r2-before-hi"))
        self.round()
        before = self.conn.store.cursor(self.conn.account, "group:%s:live" % DM)
        hi = before["watermark_at_ms"]
        t = self.w.clock + 1000
        self.w.clock = t
        m1 = mock_server.reply(t, AGENT, "示例助手A", "[主人](at://owner) 同毫秒一", mid="r2-same-1")
        m2 = mock_server.reply(t, AGENT, "示例助手A", "[主人](at://owner) 同毫秒二", mid="r2-same-2")
        self.w.add(DM, m1)
        self.w.add(DM, m2)
        self.mock.reset_log()
        first = self.conn.syncer.hint_round([DM])
        second = self.conn.syncer.hint_round([DM])
        self.assertTrue(first["chats"])
        self.assertFalse(second["chats"])
        rows = self.conn.store.all("SELECT message_id FROM messages WHERE account_id=? AND group_id=? AND message_id "
                                   "IN ('r2-same-1','r2-same-2')", (self.conn.account, DM))
        self.assertEqual(len(rows), 2)
        asc = [body for _, _, body in self.mock.calls(MSG) if body.get("asc_mode")]
        self.assertTrue(any(body.get("cursor") == str(hi - 1) for body in asc), (hi, asc))

        self.conn.config["inbox_mode"] = "all"
        thread = "u:%s:g:%s" % (self.conn.hash, DM)
        one = [t for t in self.conn.inbox_collect({})["things"] if t.get("thread") == thread]
        self.assertEqual(len(one), 1)
        again = [t for t in self.conn.inbox_collect({})["things"] if t.get("thread") == thread]
        self.assertEqual(one[0]["last"], again[0]["last"])
        self.assertEqual(one[0]["at"], again[0]["at"])

    def test_08_duplicate_card_opens_one_pending_row(self):
        card = self.w.add(DM, mock_server.card(self.w.tick(), AGENT, "示例助手A", "r2-int-1", "确认", "执行吗？"))
        first = self.conn.syncer.hint_round([DM])
        second = self.conn.syncer.hint_round([DM])
        self.assertTrue(first["inbox"])
        self.assertFalse(second["inbox"])
        pending = self.conn.store.open_pending(self.conn.account)
        self.assertEqual([p["request_id"] for p in pending], [card["id"] + "#card:r2-int-1"])

    def test_10_pending_needs_two_successful_missing_snapshots_and_failures_do_not_count(self):
        m = self.w.add(DM, mock_server.reply(self.w.tick(), AGENT, "示例助手A", "[主人](at://owner) 等确认"))
        self.w.set_at(DM, m["id"])
        opened = self.conn.syncer.hint_round([DM])
        self.assertTrue(opened["inbox"])
        self.assertEqual(len(self.conn.store.open_pending(self.conn.account)), 1)

        self.w.set_at(DM, None)
        self.conn.syncer.hint_round([DM])
        row = self.conn.store.open_pending(self.conn.account)[0]
        self.assertEqual(row["missing_rounds"], 1)
        self.assertIn(DM, self.conn.syncer.pending_missing_groups)

        self.mock.faults.append((MGET, {"status": 500}))
        with self.assertRaises(UpstreamError):
            self.conn.syncer.hint_round([DM])
        row = self.conn.store.open_pending(self.conn.account)[0]
        self.assertEqual(row["missing_rounds"], 1)
        self.clock.advance(10000)  # past the first 5xx backoff

        scheduler = self.conn.scheduler
        scheduler._schedule_recheck([DM])
        self.assertLessEqual(scheduler._recheck_wait_s(), 8.0)
        self.clock.advance(8100)
        due = scheduler._due_rechecks()
        self.assertEqual(due, [DM])
        self.conn.syncer.hint_round(due)
        self.assertEqual(self.conn.store.open_pending(self.conn.account), [])
        row = self.conn.store.one("SELECT status, missing_rounds FROM agent_pending WHERE account_id=? AND request_id=?",
                                  (self.conn.account, m["id"]))
        self.assertEqual(row["status"], "resolved")
        self.assertEqual(row["missing_rounds"], 2)

    def test_10_catch_up_indexes_then_syncs_marker_moved_priority_sessions(self):
        m = self.w.add(DM, mock_server.reply(self.w.tick(), AGENT, "示例助手A", "断线期消息", mid="r2-catch-1"))
        changed = self.conn.syncer.hint_round([], catch_up=True)
        self.assertTrue(changed["chats"])
        row = self.conn.store.one("SELECT message_id FROM messages WHERE account_id=? AND message_id=?",
                                  (self.conn.account, m["id"]))
        self.assertIsNotNone(row)

    def test_hint_queue_throttle_and_overflow_merge_index(self):
        scheduler = self.conn.scheduler
        scheduler.wake_hint([DM])
        ids, index, catch = scheduler._take_hints()
        self.assertEqual(ids, [DM])
        self.assertFalse(index)
        scheduler.wake_hint([DM])
        self.assertEqual(scheduler._take_hints()[0], [])
        self.clock.advance(8100)
        scheduler.wake_hint([DM])
        self.assertEqual(scheduler._take_hints()[0], [DM])
        for i in range(257):
            scheduler.wake_hint([str(7300000000001000000 + i)])
        ids, index, _ = scheduler._take_hints()
        self.assertEqual(len(ids), 256)
        self.assertTrue(index)


class ReconnectPolicyTest(unittest.TestCase):
    def test_09_three_failures_cooldown_and_stable_connection_resets(self):
        policy = ReconnectPolicy(delays=(1, 2, 4, 8, 10), stable=60, cooldown=600)
        one = policy.disconnected(0)
        self.assertEqual((one["delay"], one["failures"], one["polling"]), (1, 1, False))
        two = policy.disconnected(1)
        self.assertEqual(two["delay"], 2)
        three = policy.disconnected(3)
        self.assertTrue(three["polling"])
        self.assertEqual(policy.cooldown_left(3), 600)

        stable = ReconnectPolicy(stable=60, cooldown=600)
        stable.opened(10)
        result = stable.disconnected(71)
        self.assertEqual(result["failures"], 1)
        self.assertFalse(result["polling"])


class FrontierAuthLifecycleTest(R2Case):
    config = {"login_method": "cookie"}

    def test_11_ws_401_refreshes_key_without_claiming_global_signout(self):
        self.cookie_login()
        server = MockFrontier(mode="401").start()
        self.addCleanup(server.stop)
        client = self.conn.syncer.client
        manager = frontier.FrontierManager(client, lambda ids, idx: None, can_connect=lambda: (True, ""),
                                           ws_url=server.url, settings=manager_settings(cooldown=60))
        manager.start()
        self.addCleanup(manager.shutdown)
        wait_until(lambda: self.r2.key_calls >= 2 and manager.status()["realtime_reason"] == "ws_unavailable",
                   message="401 did not refresh the key and degrade")
        self.assertEqual(self.conn.syncer.circuit.reason, "")
        self.assertEqual(self.conn.status({})["state"], "ok")
        manager.shutdown()

    def test_11_main_api_auth_stops_ws_and_logout_prevents_reconnect(self):
        server = MockFrontier().start()
        self.addCleanup(server.stop)
        self.conn.frontier_url = server.url
        self.conn.frontier_settings = manager_settings()
        self.conn._running = True
        self.cookie_login()
        self.addCleanup(self.conn.stop)
        wait_until(lambda: self.conn.frontier is not None and self.conn.frontier.status()["realtime"] == "ws"
                   and server.accepted >= 1, message="frontier did not connect")

        # A main-API 401 is the only thing that turns this into global sign-out.
        err = UpstreamError("auth", 401, path="/api/bff/conversation/list_v35")
        self.conn.syncer.circuit.trip(err)
        self.conn._sync_error(err)
        self.assertEqual(self.conn.frontier.status()["realtime_reason"], "auth")
        self.assertEqual(self.conn.status({})["state"], "not_signed_in")

        # A fresh login connects again; logout closes the socket and no old thread reconnects.
        self.conn.login_step({"step": "cookie", "values": {"cookie": mock_server.GOOD_COOKIE}})
        wait_until(lambda: server.accepted >= 2, message="second login did not reconnect")
        before = server.accepted
        self.conn.logout({})
        time.sleep(0.4)
        self.assertEqual(server.accepted, before)
        self.assertEqual(self.conn.status({})["realtime_reason"], "signed_out")


class FrontierProxyTest(unittest.TestCase):
    def _start_connect_proxy(self, target_addr=None, status_line=b"HTTP/1.1 200 Connection Established\r\n\r\n"):
        seen = []
        srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        srv.bind(("127.0.0.1", 0))
        srv.listen(4)
        srv.settimeout(0.2)
        stop = threading.Event()

        def relay(src, dst):
            try:
                while not stop.is_set():
                    data = src.recv(4096)
                    if not data:
                        break
                    dst.sendall(data)
            except OSError:
                pass
            finally:
                try:
                    dst.shutdown(socket.SHUT_WR)
                except OSError:
                    pass

        def handle(client):
            upstream = None
            try:
                client.settimeout(2.0)
                buf = b""
                while b"\r\n\r\n" not in buf and len(buf) < 4096:
                    chunk = client.recv(1024)
                    if not chunk:
                        return
                    buf += chunk
                first = buf.split(b"\r\n", 1)[0].decode("ascii", "replace")
                seen.append(first)
                client.sendall(status_line)
                if not status_line.startswith(b"HTTP/1.1 200") or target_addr is None:
                    return
                upstream = socket.create_connection(target_addr, timeout=2.0)
                t1 = threading.Thread(target=relay, args=(client, upstream), daemon=True)
                t2 = threading.Thread(target=relay, args=(upstream, client), daemon=True)
                t1.start()
                t2.start()
                t1.join(3.0)
                t2.join(3.0)
            except OSError:
                pass
            finally:
                for s in (client, upstream):
                    if s is not None:
                        try:
                            s.close()
                        except OSError:
                            pass

        def loop():
            while not stop.is_set():
                try:
                    c, _ = srv.accept()
                except socket.timeout:
                    continue
                except OSError:
                    break
                threading.Thread(target=handle, args=(c,), daemon=True).start()

        th = threading.Thread(target=loop, daemon=True)
        th.start()

        def cleanup():
            stop.set()
            try:
                srv.close()
            except OSError:
                pass
            th.join(1.0)

        self.addCleanup(cleanup)
        return srv.getsockname()[1], seen

    def test_ws_connect_via_http_connect_proxy_and_loopback_bypass(self):
        def behavior(link):
            link.send_binary(encoded_frame(event="message", payload=b'{"session_id":"s1"}', msg_id="proxy-1"))
            time.sleep(0.5)

        server = MockFrontier(behavior=behavior).start()
        self.addCleanup(server.stop)
        port = urlsplit(server.url).port
        proxy_port, seen = self._start_connect_proxy(("127.0.0.1", port))
        old_env = {k: os.environ.get(k) for k in ("HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "NO_PROXY", "no_proxy")}
        try:
            for k in ("http_proxy", "https_proxy", "NO_PROXY", "no_proxy"):
                os.environ.pop(k, None)
            os.environ["HTTP_PROXY"] = "http://127.0.0.1:%d" % proxy_port
            os.environ["HTTPS_PROXY"] = "http://127.0.0.1:%d" % proxy_port
            self.assertEqual(WebSocket._proxy_url("wss", "127.0.0.1"), "")
            self.assertEqual(WebSocket._proxy_url("ws", "localhost"), "")
            self.assertEqual(WebSocket._proxy_url("wss", "frontier-lite.trae.cn"), "http://127.0.0.1:%d" % proxy_port)

            ws = WebSocket.connect("ws://frontier-lite.trae.cn:80/ws/v2", origin="https://lite.trae.cn", timeout=3.0)
            self.addCleanup(ws.close)
            self.assertTrue(any(line.startswith("CONNECT frontier-lite.trae.cn:80 ") for line in seen), seen)
            msg = ws.recv_message()
            self.assertEqual(msg.opcode, 0x2)
            frame = frontier.decode_frame(msg.payload)
            self.assertEqual(frame.payload_type, "message")
            self.assertEqual(frame.msg_id, "proxy-1")
        finally:
            for k, v in old_env.items():
                if v is None:
                    os.environ.pop(k, None)
                else:
                    os.environ[k] = v

    def test_ws_connect_proxy_errors_classify_403_and_502(self):
        old_env = {k: os.environ.get(k) for k in ("HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "NO_PROXY", "no_proxy")}
        try:
            for k in ("http_proxy", "https_proxy", "NO_PROXY", "no_proxy"):
                os.environ.pop(k, None)
            p403, _ = self._start_connect_proxy(None, b"HTTP/1.1 403 Forbidden\r\n\r\n")
            os.environ["HTTP_PROXY"] = "http://127.0.0.1:%d" % p403
            with self.assertRaises(frontier.FrontierError) as ctx:
                WebSocket.connect("ws://frontier-lite.trae.cn:80/ws/v2", timeout=2.0)
            self.assertEqual(ctx.exception.kind, "forbidden")
            self.assertEqual(ctx.exception.status, 403)

            p502, _ = self._start_connect_proxy(None, b"HTTP/1.1 502 Bad Gateway\r\n\r\n")
            os.environ["HTTP_PROXY"] = "http://127.0.0.1:%d" % p502
            with self.assertRaises(frontier.FrontierError) as ctx2:
                WebSocket.connect("ws://frontier-lite.trae.cn:80/ws/v2", timeout=2.0)
            self.assertEqual(ctx2.exception.kind, "offline")
            self.assertEqual(ctx2.exception.status, 502)
        finally:
            for k, v in old_env.items():
                if v is None:
                    os.environ.pop(k, None)
                else:
                    os.environ[k] = v

    def test_ws_connect_sends_cookie_only_for_same_site_frontier(self):
        self.assertTrue(WebSocket._cookie_allowed("frontier-lite.trae.cn", "https://lite.trae.cn"))
        self.assertTrue(WebSocket._cookie_allowed("127.0.0.1", "http://127.0.0.1"))
        self.assertFalse(WebSocket._cookie_allowed("evil.example.com", "https://lite.trae.cn"))
        self.assertFalse(WebSocket._cookie_allowed("frontier-lite.trae.cn", "https://evil.example.com"))

        server = MockFrontier().start()
        self.addCleanup(server.stop)
        ws = WebSocket.connect(server.url, origin="http://127.0.0.1", cookie="sessionid=synthetic-cookie", timeout=2.0)
        self.addCleanup(ws.close)
        self.assertEqual(server.headers[0].get("cookie"), "sessionid=synthetic-cookie")

        server2 = MockFrontier().start()
        self.addCleanup(server2.stop)
        ws2 = WebSocket.connect(server2.url, origin="https://other.example.com", cookie="sessionid=synthetic-cookie",
                                timeout=2.0)
        self.addCleanup(ws2.close)
        self.assertNotIn("cookie", server2.headers[0])


if __name__ == "__main__":
    unittest.main()
