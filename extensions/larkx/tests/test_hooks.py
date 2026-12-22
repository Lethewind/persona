"""Command hooks: the user's own fresh "/todo …" goes, signed, to their own address instead of the assistant.
Run them: python3 -m unittest discover -s tests, in extensions/larkx."""
import hashlib
import hmac
import http.client
import http.server
import json
import os
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from test_agent import ChannelHub  # noqa: E402
from test_connector import ME, Backend, message  # noqa: E402

from larkx_persona import hooks, main  # noqa: E402
from larkx_persona.connector import AGENT_SUFFIX, Connector, _post_echo_texts  # noqa: E402
from larkx_persona.hooks import (BAD_URL, NO_URL, RESERVED_COMMAND, Hooks, command_request, delivery_id, dial_url,  # noqa: E402
                                 parse_commands, parse_url, post_json, sign)
from larkx_persona.main import Plugin  # noqa: E402
from larkx_persona.real import RealBackend, SendPreparationError, SendRejectedError  # noqa: E402
from larkx_persona.store import Store  # noqa: E402
from larkx_persona.wire import RpcError  # noqa: E402

URL = "https://hooks.example.com/larkx?token=t0ken"
# The sandbox's environment (sandbox.ProxyEnv): every proxy variable on its own loopback, NO_PROXY set empty.
PROXY = {k: "http://127.0.0.1:3128" for k in hooks.PROXY_VARIABLES} | {"NO_PROXY": "", "no_proxy": ""}
# A proxy set on the host, outside the sandbox.
HOST_PROXY = {"HTTP_PROXY": "http://proxy.example.com:3128", "HTTPS_PROXY": "http://proxy.example.com:3128",
              "NO_PROXY": "localhost,127.0.0.1,::1"}


class Poster:
    """Stands in for the HTTP POST: records each try and answers with the next status (an exception is raised)."""

    def __init__(self, *answers):
        self.answers = list(answers) or [200]
        self.calls = []
        self.done = threading.Event()

    def __call__(self, url, body, headers, timeout):
        self.calls.append({"url": url, "body": body, "payload": json.loads(body.decode("utf-8")), "headers": headers,
                           "timeout": timeout})
        answer = self.answers.pop(0) if len(self.answers) > 1 else self.answers[0]
        if isinstance(answer, Exception):
            raise answer
        if 200 <= answer < 300 or not hooks.retryable(answer):
            self.done.set()
        return answer


def make(commands=("/todo",), url=URL, poster=None, log=None, **kwargs):
    return Hooks(commands, url, post=poster or Poster(), sleep=lambda s: None, log=log, **kwargs)


class CommandTest(unittest.TestCase):
    def test_what_a_command_is(self):
        commands, reserved = parse_commands(["/Todo", "/todo", "/note-x", "todo", "/", "/a b", 3, "/agent"])
        self.assertEqual(commands, ["/note-x", "/todo"])
        self.assertTrue(reserved)
        self.assertEqual(parse_commands("/note"), (["/note"], False))
        self.assertEqual(parse_commands(None), ([], False))
        self.assertEqual(len(parse_commands(["/c%d" % i for i in range(50)])[0]), hooks.COMMANDS_MOST)

    def test_what_counts_as_a_command_request(self):
        self.assertEqual(command_request("/todo 买牛奶", "/todo"), "买牛奶")
        self.assertEqual(command_request("  /TODO：买牛奶", "/todo"), "买牛奶")
        self.assertEqual(command_request("/todo\n第二行", "/todo"), "第二行")
        self.assertEqual(command_request("/todo", "/todo"), "")
        self.assertIsNone(command_request("/todos 列表", "/todo"))
        self.assertIsNone(command_request("先 /todo 再说", "/todo"))
        self.assertIsNone(command_request("", "/todo"))

    def test_match_takes_the_command_the_text_starts_with(self):
        h = make(("/todo", "/todo-list"))
        self.assertEqual(h.match("/todo-list 本周"), ("/todo-list", "本周", "/todo-list 本周"))
        self.assertEqual(h.match(" /todo 买牛奶 "), ("/todo", "买牛奶", "/todo 买牛奶"))
        self.assertIsNone(h.match("/note 想法"))


class AddressTest(unittest.TestCase):
    def test_https_anywhere_http_only_on_this_machine(self):
        for ok in (URL, "HTTPS://hooks.example.com", "http://127.0.0.1:8080/hook", "http://localhost:9/x",
                   "http://[::1]:9", "http://host.persona.internal:9/x", "http://127.1.2.3/"):
            self.assertEqual(parse_url(ok), ok, ok)
        self.assertEqual(parse_url("  "), "")
        for bad in ("http://hooks.example.com/x", "https://user:pw@hooks.example.com/", "https://hooks.example.com/#x",
                    "ftp://hooks.example.com/", "https:///path", "https://hooks.example.com:99999/", "hooks.example.com"):
            with self.assertRaises(ValueError, msg=bad):
                parse_url(bad)

    def test_the_sandbox_reaches_this_machine_by_name(self):
        self.assertEqual(dial_url("http://127.0.0.1:8080/hook?a=1", PROXY), "http://host.persona.internal:8080/hook?a=1")
        self.assertEqual(dial_url("http://localhost/hook", {"http_proxy": "http://127.0.0.1:3128", "no_proxy": ""}),
                         "http://host.persona.internal/hook")
        # macOS: the hub's proxy on loopback with the extension's credential.
        mac = {"HTTP_PROXY": "http://ext:cred@127.0.0.1:52100", "NO_PROXY": ""}
        self.assertEqual(dial_url("http://[::1]:9/", mac), "http://host.persona.internal:9/")
        self.assertEqual(dial_url("http://[::1]:9/", PROXY), "http://host.persona.internal:9/")
        self.assertEqual(dial_url("http://127.0.0.1:8080/hook", {}), "http://127.0.0.1:8080/hook")
        self.assertEqual(dial_url(URL, PROXY), URL)
        self.assertEqual(dial_url("https://127.0.0.1:8443/hook", PROXY), "https://127.0.0.1:8443/hook")

    def test_a_proxy_on_the_host_keeps_the_address(self):
        url = "http://127.0.0.1:18741/command"
        for env in (HOST_PROXY,
                    {"HTTPS_PROXY": "http://proxy.example.com:3128"},
                    {"HTTP_PROXY": "http://proxy.example.com:3128", "NO_PROXY": ""},
                    {"HTTP_PROXY": "http://127.0.0.1:7890", "NO_PROXY": "localhost,127.0.0.1"},
                    {"http_proxy": "http://127.0.0.1:7890", "https_proxy": "http://127.0.0.1:7890"},
                    {"HTTP_PROXY": "http://127.0.0.1:3128", "HTTPS_PROXY": "http://proxy.example.com:3128",
                     "NO_PROXY": ""}):
            self.assertFalse(hooks.sandboxed(env), env)
            self.assertEqual(dial_url(url, env), url, env)
        self.assertTrue(hooks.sandboxed(PROXY))
        self.assertFalse(hooks.sandboxed({"NO_PROXY": ""}))

    def test_the_sandbox_name_stays_as_it_is(self):
        url = "http://host.persona.internal:18741/command"
        for env in (PROXY, HOST_PROXY, {}):
            self.assertEqual(dial_url(url, env), url)

    def test_this_machine_is_dialled_directly_outside_the_sandbox(self):
        for env in (HOST_PROXY, {"HTTP_PROXY": "http://127.0.0.1:7890"}, {}):
            self.assertIs(hooks.opener("http://127.0.0.1:18741/command", env), hooks._DIRECT, env)
            self.assertIs(hooks.opener("http://localhost/x", env), hooks._DIRECT, env)
        self.assertIs(hooks.opener("http://host.persona.internal:18741/command", PROXY), hooks._OPENER)
        self.assertIs(hooks.opener("https://127.0.0.1:8443/x", PROXY), hooks._OPENER)
        self.assertIs(hooks.opener(URL, HOST_PROXY), hooks._OPENER)

    def test_settings_that_cannot_work_say_why(self):
        self.assertFalse(make((), "").enabled)
        self.assertEqual(make((), "").problem, "")
        self.assertEqual(make(url="").problem, NO_URL)
        self.assertFalse(make(url="").enabled)
        self.assertEqual(make(url="http://hooks.example.com/").problem, BAD_URL)
        self.assertFalse(make(url="http://hooks.example.com/").enabled)
        only_agent = make(("/agent",))
        self.assertEqual((only_agent.enabled, only_agent.problem), (False, RESERVED_COMMAND))
        mixed = make(("/agent", "/todo"))
        self.assertEqual((mixed.enabled, mixed.problem), (True, RESERVED_COMMAND))
        self.assertEqual(make().problem, "")

    def test_from_config_reads_the_settings_and_the_secret(self):
        h = Hooks.from_config({"command_hooks": ["/todo"], "command_hook_url": URL, "command_hook_context": 99,
                               "command_hook_quote": False}, {"command_hook_secret": "s3cret"})
        self.assertEqual((h.commands, h.url, h.secret, h.context, h.quote), (["/todo"], URL, "s3cret", 20, False))
        h = Hooks.from_config({}, None)
        self.assertEqual((h.enabled, h.context, h.quote, h.secret), (False, 0, True, ""))
        self.assertEqual(Hooks.from_config({"command_hook_context": "x"}, {}).context, 0)


class DeliveryTest(unittest.TestCase):
    PAYLOAD = {"delivery_id": "d1", "command": "/todo", "text": "机密内容", "raw_text": "/todo 机密内容"}

    def test_a_signed_delivery(self):
        poster, lines = Poster(200), []
        h = make(poster=poster, secret="s3cret", log=lines.append, clock=lambda: 1700000000.9)
        self.assertTrue(h.deliver(self.PAYLOAD))
        call = poster.calls[0]
        self.assertEqual(call["url"], URL)
        self.assertEqual(call["payload"], self.PAYLOAD)
        self.assertEqual(call["timeout"], hooks.TIMEOUT_SECONDS)
        headers = call["headers"]
        self.assertEqual(headers["X-Larkx-Timestamp"], "1700000000")
        self.assertEqual(headers["X-Larkx-Delivery"], "d1")
        self.assertTrue(headers["Content-Type"].startswith("application/json"))
        want = hmac.new(b"s3cret", b"1700000000." + call["body"], hashlib.sha256).hexdigest()
        self.assertEqual(headers["X-Larkx-Signature"], "sha256=" + want)
        self.assertEqual(sign("s3cret", "1700000000", call["body"]), "sha256=" + want)
        self.assertEqual(lines, ["command hook /todo delivered (HTTP 200)"])

    def test_without_a_secret_nothing_is_signed(self):
        poster = Poster(204)
        self.assertTrue(make(poster=poster).deliver(self.PAYLOAD))
        self.assertNotIn("X-Larkx-Signature", poster.calls[0]["headers"])

    def test_failures_are_tried_again_a_few_times(self):
        poster, waits = Poster(OSError("down"), 503, 429, 200), []
        h = Hooks(("/todo",), URL, post=poster, sleep=waits.append)
        self.assertTrue(h.deliver(self.PAYLOAD))
        self.assertEqual(len(poster.calls), 4)
        self.assertEqual(waits, hooks.RETRY_SECONDS)
        self.assertEqual(len({c["headers"]["X-Larkx-Delivery"] for c in poster.calls}), 1)

    def test_a_refusal_is_not_tried_again(self):
        for status in (400, 302, 404):
            poster, lines = Poster(status), []
            self.assertFalse(make(poster=poster, log=lines.append).deliver(self.PAYLOAD))
            self.assertEqual(len(poster.calls), 1)
            self.assertEqual(lines, ["command hook /todo refused (HTTP %d)" % status])

    def test_it_gives_up_and_the_log_has_no_text_or_address(self):
        poster, lines = Poster(OSError("down")), []
        self.assertFalse(make(poster=poster, log=lines.append).deliver(self.PAYLOAD))
        self.assertEqual(len(poster.calls), len(hooks.RETRY_SECONDS) + 1)
        self.assertEqual(lines, ["command hook /todo gave up after 4 tries (OSError)"])
        for line in lines:
            self.assertNotIn("机密", line)
            self.assertNotIn("t0ken", line)
            self.assertNotIn("example.com", line)

    def test_a_loopback_address_in_the_sandbox(self):
        poster = Poster(200)
        h = Hooks(("/todo",), "http://127.0.0.1:8080/hook", post=poster, sleep=lambda s: None, environ=PROXY)
        h.deliver(self.PAYLOAD)
        self.assertEqual(poster.calls[0]["url"], "http://host.persona.internal:8080/hook")

    def test_a_loopback_address_behind_a_proxy_on_the_host(self):
        poster = Poster(200)
        h = Hooks(("/todo",), "http://127.0.0.1:18741/command", post=poster, sleep=lambda s: None, environ=HOST_PROXY)
        h.deliver(self.PAYLOAD)
        self.assertEqual(poster.calls[0]["url"], "http://127.0.0.1:18741/command")

    def test_the_delivery_id_is_stable(self):
        self.assertEqual(delivery_id("m1"), delivery_id("m1"))
        self.assertNotEqual(delivery_id("m1"), delivery_id("m2"))
        self.assertEqual(len(delivery_id("m1")), 32)


class Receiver(http.server.BaseHTTPRequestHandler):
    status = 200
    got = []

    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        type(self).got.append((self.path, dict(self.headers), body))
        self.send_response(type(self).status)
        if type(self).status in (301, 302, 307, 308):
            self.send_header("Location", "/elsewhere")
        self.send_header("Content-Length", "2")
        self.end_headers()
        self.wfile.write(b"ok")

    def log_message(self, *args):
        pass


class HttpTest(unittest.TestCase):
    """post_json against a real local server: the status comes back, and a redirect is not followed."""

    def setUp(self):
        Receiver.got, Receiver.status = [], 200
        self.server = http.server.HTTPServer(("127.0.0.1", 0), Receiver)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.url = "http://127.0.0.1:%d/hook" % self.server.server_address[1]
        # A proxy in the developer's environment would turn the loopback address into the sandbox's name.
        saved = {k: os.environ.pop(k) for k in list(os.environ) if k.lower() in ("http_proxy", "https_proxy", "all_proxy")}
        self.addCleanup(os.environ.update, saved)

    def test_a_post_and_its_status(self):
        self.assertEqual(post_json(self.url, b'{"a":1}', {"Content-Type": "application/json", "X-Larkx-Delivery": "d"}, 5), 200)
        path, headers, body = Receiver.got[0]
        self.assertEqual((path, body, headers.get("X-Larkx-Delivery")), ("/hook", b'{"a":1}', "d"))
        Receiver.status = 500
        self.assertEqual(post_json(self.url, b"{}", {}, 5), 500)

    def test_a_redirect_is_an_answer(self):
        Receiver.status = 302
        self.assertEqual(post_json(self.url, b"{}", {}, 5), 302)
        self.assertEqual([p for p, _, _ in Receiver.got], ["/hook"])

    def test_a_proxy_on_the_host_is_not_used_for_this_machine(self):
        # A proxy that cannot be reached, and no NO_PROXY for this machine: the post still goes straight to it.
        dead = "http://127.0.0.1:9"
        with mock.patch.dict(os.environ, {"HTTP_PROXY": dead, "http_proxy": dead}):
            for k in hooks.NO_PROXY_VARIABLES:
                os.environ.pop(k, None)
            self.assertEqual(post_json(self.url, b"{}", {}, 5), 200)

    def test_a_whole_delivery(self):
        h = Hooks(("/todo",), self.url, secret="k", sleep=lambda s: None)
        self.assertTrue(h.deliver({"delivery_id": "d", "command": "/todo", "text": "买牛奶"}))
        _, headers, body = Receiver.got[0]
        self.assertEqual(json.loads(body.decode("utf-8"))["text"], "买牛奶")
        self.assertEqual(headers["X-Larkx-Signature"], sign("k", headers["X-Larkx-Timestamp"], body))


class ConnectorHookTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend = Backend()
        self.hub = ChannelHub()
        self.store = Store(os.path.join(self.dir.name, "x.db"))
        self.c = Connector(self.backend, self.store, self.hub)
        self.poster = Poster(200)
        self.c.hooks = make(("/todo", "/note"), poster=self.poster)
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.addCleanup(self.c.close)

    def delivered(self):
        self.assertTrue(self.poster.done.wait(2), "nothing was delivered")
        return self.poster.calls[-1]["payload"]

    def nothing(self):
        time.sleep(0.1)
        self.assertEqual(self.poster.calls, [])
        self.assertEqual(self.hub.received, [])

    def test_my_live_command_goes_to_the_hook_not_the_assistant(self):
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c._on_live(message("m1", "g1", 1, kind="group", text="周五发布"))
        self.c._on_live(message("m2", "g1", 2, kind="group", sender=ME, text="/todo 周五前发版"))
        got = self.delivered()
        self.assertEqual(got["command"], "/todo")
        self.assertEqual(got["text"], "周五前发版")
        self.assertEqual(got["raw_text"], "/todo 周五前发版")
        self.assertEqual(got["delivery_id"], delivery_id("m2"))
        self.assertEqual({k: got["message"][k] for k in ("id", "chat", "chat_kind", "chat_name", "root", "parent")},
                         {"id": "m2", "chat": "g1", "chat_kind": "group", "chat_name": "项目群", "root": "", "parent": ""})
        self.assertRegex(got["message"]["at"], r"^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$")
        # Context is off by default, and there is nothing to quote.
        self.assertNotIn("context", got)
        self.assertNotIn("quote", got)
        time.sleep(0.1)
        self.assertEqual(self.hub.received, [])

    def test_agent_still_goes_to_the_assistant(self):
        self.c._on_live(message("m1", "d1", 1, sender=ME, text="/agent 总结一下"))
        self.assertTrue(self.hub.got.wait(2))
        self.assertEqual(self.hub.received[0]["message"]["text"], "总结一下")
        self.assertEqual(self.poster.calls, [])

    def test_a_self_mention_with_a_command_is_a_hook_only(self):
        text = "/todo @我的账号 回电话"
        m = message("m1", "d1", 1, sender=ME, text=text)
        m["mentions"] = [{"id": ME, "start": text.index("@"), "end": text.index("@") + 5, "label": "@我的账号"}]
        self.c._on_live(m)
        self.assertEqual(self.delivered()["text"], "@我的账号 回电话")
        time.sleep(0.1)
        self.assertEqual(self.hub.received, [])

    def test_what_never_goes_to_the_hook(self):
        self.c._on_live(message("m1", "d1", 1, sender="u_a", text="/todo 帮我买"))
        self.c._on_live(message("m2", "d1", 2, sender=ME, text="/todo 旧的", at=time.time() - 3600))
        self.c._on_live(message("m3", "d1", 3, sender=ME, text="/todo 好的\n\n" + AGENT_SUFFIX))
        self.c._on_live(message("m4", "d1", 4, sender=ME, text="/todos 不是"))
        self.c._on_live(message("m5", "d1", 5, sender=ME, text="[图片]", msg_type="IMAGE"))
        self.c.on_message(message("m6", "d1", 6, sender=ME, text="/todo 拉取的历史"))
        self.nothing()

    def test_each_message_goes_once(self):
        m = message("m1", "d1", 1, sender=ME, text="/note 想法")
        self.c._on_live(m)
        self.delivered()
        self.c._on_live(m)
        self.assertTrue(self.c._maybe_hook(m))
        # Another program on the same data (a restart) does not deliver it again either.
        other = Connector(self.backend, self.store, self.hub)
        other.hooks = make(("/note",), poster=self.poster)
        other._account_id = ME
        self.assertTrue(other._maybe_hook(m))
        time.sleep(0.1)
        self.assertEqual(len(self.poster.calls), 1)
        self.assertEqual(self.hub.received, [])

    def test_quote_and_context_follow_the_settings(self):
        self.c.hooks = make(("/todo",), poster=self.poster, context=2)
        self.c._on_live(message("m1", "g1", 1, kind="group", text="第一条"))
        self.c._on_live(message("m2", "g1", 2, kind="group", text="第二条"))
        self.c._on_live(message("m3", "g1", 3, kind="group", sender=ME, text="我说的"))
        self.c._on_live(message("m4", "g1", 4, kind="group", sender=ME, text="/todo 跟进", root="m2", parent="m2"))
        got = self.delivered()
        self.assertEqual(got["quote"]["id"], "m2")
        self.assertEqual(got["quote"]["text"], "第二条")
        self.assertEqual(got["quote"]["sender_name"], "小明")
        self.assertEqual([x["text"] for x in got["context"]], ["第二条", "我说的"])
        self.assertEqual([x["mine"] for x in got["context"]], [False, True])
        self.assertEqual((got["message"]["root"], got["message"]["parent"]), ("m2", "m2"))

    def test_no_quote_when_it_is_off(self):
        self.c.hooks = make(("/todo",), poster=self.poster, quote=False)
        self.c._on_live(message("m1", "d1", 1, text="原话"))
        self.c._on_live(message("m2", "d1", 2, sender=ME, text="/todo 记下", parent="m1"))
        self.assertNotIn("quote", self.delivered())

    def test_rich_text_with_a_title(self):
        self.c._on_live(message("m1", "d1", 1, sender=ME, msg_type="POST", text="[富文本] 标题\n/todo 第一行\n第二行"))
        got = self.delivered()
        self.assertEqual(got["text"], "第一行\n第二行")
        self.assertEqual(got["raw_text"], "/todo 第一行\n第二行")

    def test_hooks_that_cannot_work_leave_commands_alone_and_say_why(self):
        self.c.hooks = make(("/todo",), url="", poster=self.poster)
        self.c._on_live(message("m1", "d1", 1, sender=ME, text="/todo 没地址"))
        self.nothing()
        self.assertIn(NO_URL, self.c.status({}).get("guide") or [])
        self.c.hooks = make(poster=self.poster)
        self.assertNotIn(NO_URL, self.c.status({}).get("guide") or [])

    def test_a_command_message_is_not_answered_as_agent(self):
        self.c._on_live(message("m1", "d1", 1, sender=ME, text="/todo 买牛奶"))
        self.delivered()
        with self.assertRaises(RpcError):
            self.c.channel_send({"ref": "r1", "text": "答复", "reply_to": "m1"})
        self.assertEqual(self.backend.sent, [])

    def test_a_command_with_a_self_mention_is_not_answered_as_agent(self):
        # channel.send reloads the kept message: its valid self-mention must not make the hook command an /agent.
        text = "/todo @我的账号 回电话"
        m = message("m1", "d1", 1, sender=ME, text=text)
        m["mentions"] = [{"id": ME, "start": text.index("@"), "end": text.index("@") + 5, "label": "@我的账号"}]
        self.c._on_live(m)
        self.delivered()
        with self.assertRaises(RpcError):
            self.c.channel_send({"ref": "r1", "text": "答复", "reply_to": "m1"})
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(self.hub.received, [])

    def test_a_command_received_with_hooks_off_can_still_be_answered(self):
        # Nothing was handed to a hook, so the self-mention went to the assistant and its answer goes out.
        self.c.hooks = None
        text = "/todo @我的账号 回电话"
        m = message("m1", "d1", 1, sender=ME, text=text)
        m["mentions"] = [{"id": ME, "start": text.index("@"), "end": text.index("@") + 5, "label": "@我的账号"}]
        self.c._on_live(m)
        self.assertTrue(self.hub.got.wait(2))
        self.assertTrue(self.c.channel_send({"ref": "r1", "text": "答复", "reply_to": "m1"})["message_id"])


class PluginHookSettingsTest(unittest.TestCase):
    def test_initialize_hands_the_settings_and_the_secret_over(self):
        got = {}

        class Recorder:
            def __init__(self, *args, **kwargs):
                got["connector"] = self

            def start(self):
                pass

        real = main.Connector
        main.Connector = Recorder
        self.addCleanup(setattr, main, "Connector", real)
        with tempfile.TemporaryDirectory() as data_dir:
            plugin = Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: None)
            plugin.initialize({"protocol": main.PROTOCOL, "extension": {"data_dir": data_dir},
                               "config": {"command_hooks": ["/todo"], "command_hook_url": URL},
                               "secrets": {"command_hook_secret": "k"}})
            h = got["connector"].hooks
            self.assertEqual((h.enabled, h.commands, h.url, h.secret, h.context, h.quote), (True, ["/todo"], URL, "k", 0, True))
            plugin = Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: None)
            plugin.initialize({"protocol": main.PROTOCOL, "extension": {"data_dir": data_dir}, "config": {}})
            self.assertFalse(got["connector"].hooks.enabled)

    def test_the_manifest_declares_the_settings(self):
        with open(os.path.join(main.ROOT, "persona-extension.json"), encoding="utf-8") as f:
            manifest = json.load(f)
        props = manifest["configuration"]["properties"]
        self.assertEqual(props["command_hooks"]["default"], [])
        self.assertEqual(props["command_hooks"]["maxItems"], hooks.COMMANDS_MOST)
        self.assertEqual(props["command_hook_url"]["format"], "uri")
        self.assertNotIn("default", props["command_hook_url"])
        self.assertEqual((props["command_hook_context"]["default"], props["command_hook_context"]["maximum"]), (0, hooks.CONTEXT_MOST))
        self.assertIs(props["command_hook_quote"]["default"], True)
        self.assertEqual([s["name"] for s in manifest["secrets"]], [hooks.SECRET])
        self.assertIn("config:" + hooks.URL, manifest["permissions"]["network"])
        self.assertIn(hooks.SANDBOX_HOST, manifest["permissions"]["network"])
        pattern = props["command_hooks"]["items"]["pattern"]
        self.assertEqual(pattern, "^" + hooks.COMMAND.pattern + "$")


TARGET = '{"command":"/weather","url":"http://127.0.0.1:8080/hook","reply":true}'


class Fetcher:
    """Stands in for one answer POST: records each call and answers with (status, content type, body) or raises."""

    def __init__(self, answer=(200, "text/plain; charset=utf-8", "晴，12°C".encode("utf-8"))):
        self.answer = answer
        self.calls = []
        self.done = threading.Event()

    def __call__(self, url, body, headers, timeout):
        self.calls.append({"url": url, "payload": json.loads(body.decode("utf-8")), "headers": headers, "body": body,
                           "timeout": timeout})
        self.done.set()
        if isinstance(self.answer, Exception):
            raise self.answer
        return self.answer


class TargetTest(unittest.TestCase):
    def test_an_entry_is_a_line_of_json_or_an_object(self):
        targets, problems = hooks.parse_targets([TARGET, {"command": "/Note", "url": "http://localhost:9000/n"}])
        self.assertEqual(problems, [])
        self.assertEqual(targets["/weather"], hooks.Target("/weather", "http://127.0.0.1:8080/hook", True))
        self.assertEqual(targets["/note"], hooks.Target("/note", "http://localhost:9000/n", False))

    def test_only_this_machine_over_http(self):
        for url in ("https://hooks.example.com/h", "http://hooks.example.com/h", "http://user:pw@127.0.0.1:1/h",
                    "http://127.0.0.1:1/h#x", "ftp://127.0.0.1/h", "", "http://127.0.0.1:99999/h"):
            targets, problems = hooks.parse_targets([json.dumps({"command": "/w", "url": url})])
            self.assertEqual((targets, problems), ({}, [hooks.BAD_TARGET]), url)
        for url in ("http://[::1]:7/h", "http://host.persona.internal:7/h"):
            self.assertIn("/w", hooks.parse_targets([json.dumps({"command": "/w", "url": url})])[0], url)

    def test_entries_that_cannot_work_are_left_out_and_said_once(self):
        bad = ["not json", '["/w"]', '{"command":"/agent","url":"http://127.0.0.1:1/h"}',
               '{"command":"w","url":"http://127.0.0.1:1/h"}', '{"command":"/w","url":"http://127.0.0.1:1/h","reply":"yes"}',
               '{"command":"/w","url":"http://127.0.0.1:1/h","extra":1}', '{"command":"/w"}']
        targets, problems = hooks.parse_targets(bad + [TARGET])
        self.assertEqual(list(targets), ["/weather"])
        self.assertEqual(problems, [hooks.BAD_TARGET])

    def test_the_first_entry_for_a_command_wins(self):
        second = '{"command":"/WEATHER","url":"http://127.0.0.1:9/other"}'
        targets, problems = hooks.parse_targets([TARGET, second, second])
        self.assertEqual(targets["/weather"].url, "http://127.0.0.1:8080/hook")
        self.assertEqual(problems, [hooks.DUPLICATE_TARGET % "/weather"])

    def test_entries_past_the_limit_are_still_checked(self):
        many = [json.dumps({"command": "/c%d" % i, "url": "http://127.0.0.1:1/h"}) for i in range(hooks.TARGETS_MOST)]
        targets, problems = hooks.parse_targets(many + ["not json", many[0], '{"command":"/extra","url":"http://127.0.0.1:1/h"}'])
        self.assertEqual(len(targets), hooks.TARGETS_MOST)
        self.assertNotIn("/extra", targets)
        self.assertEqual(problems, [hooks.BAD_TARGET, hooks.DUPLICATE_TARGET % "/c0", hooks.TOO_MANY_TARGETS])

    def test_targets_alone_turn_hooks_on(self):
        h = Hooks(targets=[TARGET])
        self.assertTrue(h.enabled)
        self.assertTrue(h.replies)
        self.assertEqual(h.problems, [])
        self.assertEqual(h.match("/weather 北京")[:2], ("/weather", "北京"))
        self.assertIsNone(h.match("/todo x"))
        self.assertFalse(Hooks(targets=['{"command":"/w","url":"http://127.0.0.1:1/h"}']).replies)

    def test_a_target_takes_its_command_from_the_shared_address(self):
        poster = Poster(200)
        h = make(("/todo", "/weather"), poster=poster, environ={}, targets=['{"command":"/weather","url":"http://127.0.0.1:7/w"}'])
        self.assertEqual(h.match("/weather")[0], "/weather")
        h.dispatch({"command": "/weather", "delivery_id": "d"})
        self.assertTrue(poster.done.wait(2))
        self.assertEqual(poster.calls[-1]["url"], "http://127.0.0.1:7/w")
        poster.done.clear()
        h.dispatch({"command": "/todo", "delivery_id": "d"})
        self.assertTrue(poster.done.wait(2))
        self.assertEqual(poster.calls[-1]["url"], URL)

    def test_shared_commands_without_an_address_stay_off_beside_targets(self):
        h = Hooks(("/todo",), "", targets=[TARGET])
        self.assertTrue(h.enabled)
        self.assertIsNone(h.match("/todo 买牛奶"))
        self.assertEqual(h.problems, [NO_URL])

    def test_from_config_reads_the_targets(self):
        h = Hooks.from_config({hooks.TARGETS: [TARGET]}, {hooks.SECRET: "k"})
        self.assertEqual((list(h.targets), h.secret), (["/weather"], "k"))


class AnswerTest(unittest.TestCase):
    def test_text_json_and_nothing(self):
        P = hooks.parse_answer
        self.assertEqual(P(200, "text/plain; charset=utf-8", " 晴 \n".encode("utf-8")), ("reply", "晴"))
        self.assertEqual(P(201, "text/markdown", b"**ok**"), ("reply", "**ok**"))
        self.assertEqual(P(200, "application/json", '{"text":"晴"}'.encode("utf-8")), ("reply", "晴"))
        self.assertEqual(P(200, "application/json", b'{"skip":true}'), ("skip", ""))
        self.assertEqual(P(204, "", b""), ("skip", ""))
        self.assertEqual(P(200, "text/plain", b""), ("skip", ""))
        self.assertEqual(P(200, "text/plain", b"  \n"), ("skip", ""))

    def test_what_is_an_error(self):
        P = hooks.parse_answer
        for status, ctype, data in ((500, "text/plain", b"boom"), (302, "text/plain", b"x"), (200, "", b"x"),
                                    (200, "text/html", b"<p>x</p>"), (200, "text/plain", b"\xff\xfe"),
                                    (200, "application/json", b"[1]"), (200, "application/json", b'{"text":1}'),
                                    (200, "application/json", b'{"text":"\\ud800"}'), (200, "text/plain", b"a\x00b"),
                                    (200, "text/plain", b"x" * (hooks.ANSWER_MOST + 1)), (200, "application/json", b"{")):
            self.assertEqual(P(status, ctype, data), ("error", ""), (status, ctype, data[:20]))

    def test_long_text_is_cut(self):
        kind, text = hooks.parse_answer(200, "text/plain", ("字" * (hooks.REPLY_MOST + 50)).encode("utf-8"))
        self.assertEqual((kind, len(text), text[-1]), ("reply", hooks.REPLY_MOST, "…"))

    def test_rich_text_post_answer_and_fallback(self):
        P = hooks.parse_answer
        post = {
            "title": "Weather Summary",
            "content": [
                [{"tag": "badge", "text": "Base", "tone": "green"}, {"tag": "text", "text": " 12°C", "style": ["bold"]}],
                [{"tag": "text", "text": "Reset in 11 days", "style": ["muted"]}],
            ],
        }
        kind, val = P(200, "application/json", json.dumps({"post": post, "text": "Plain fallback"}).encode("utf-8"))
        self.assertEqual(kind, "post")
        self.assertEqual(val, {"post": post, "text": "Plain fallback"})

        # When fallback text is omitted or blank, parse_answer derives it from title + inner text.
        kind, val = P(200, "application/json", json.dumps({"post": post}).encode("utf-8"))
        self.assertEqual(kind, "post")
        self.assertEqual(val["post"], post)
        self.assertEqual(val["text"], "Weather Summary\n[Base] 12°C\nReset in 11 days")

        kind, val = P(200, "application/json", json.dumps({"post": post, "text": "  "}).encode("utf-8"))
        self.assertEqual((kind, val["text"]), ("post", "Weather Summary\n[Base] 12°C\nReset in 11 days"))

    def test_invalid_post_answers_are_rejected(self):
        P = hooks.parse_answer
        good_row = [[{"tag": "text", "text": "ok"}]]
        bad_payloads = [
            {"post": None, "text": "ok"},
            {"post": {"title": "t", "content": good_row, "banner_path": "/etc/passwd"}},
            {"post": {"title": "t", "content": good_row}, "image_path": "/etc/passwd"},
            {"post": {"title": "t", "content": good_row}, "extra": True},
            {"post": {"title": "line1\nline2", "content": good_row}},
            {"post": {"title": "t", "content": [[{"tag": "badge", "text": "x", "tone": "neon"}]]}},
            {"post": {"title": "t", "content": [[{"tag": "a", "text": "x", "href": 1}]]}},
            {"post": {"title": "t", "content": [[{"tag": "a", "text": "x", "href": True}]]}},
            {"post": {"title": "t", "content": [[{"tag": "a", "text": "x", "href": ["https://example.com"]}]]}},
            {"post": {"title": "t", "content": [[{"tag": "text", "text": "   "}]]}},
            {"post": {"title": "t", "content": good_row}, "text": 123},
            {"post": {"title": "t", "content": good_row}, "text": "a\x00b"},
            {"post": {"title": "t", "content": [[{"tag": "text", "text": "x" * (hooks.REPLY_MOST + 1)}]]}},
        ]
        for payload in bad_payloads:
            self.assertEqual(P(200, "application/json", json.dumps(payload).encode("utf-8")), ("error", ""), payload)
        self.assertEqual(P(200, "application/json", b'{"post":{"title":"t","content":[[{"tag":"text","text":"\\ud800"}]]}}'),
                         ("error", ""))


class ReplyTest(unittest.TestCase):
    def answers(self, fetcher, **kwargs):
        got = []
        h = Hooks(targets=[TARGET], fetch=fetcher, secret="k", **kwargs)
        h.answer({"command": "/weather", "delivery_id": "d", "text": "北京"}, h.targets["/weather"], got.append)
        return got

    def test_the_answer_is_handed_back_once_and_signed(self):
        f = Fetcher()
        self.assertEqual(self.answers(f, environ={}), ["晴，12°C"])
        call = f.calls[0]
        self.assertEqual((call["url"], call["timeout"], call["payload"]["text"]), ("http://127.0.0.1:8080/hook", hooks.REPLY_TIMEOUT_SECONDS, "北京"))
        self.assertEqual(call["headers"]["X-Larkx-Signature"], sign("k", call["headers"]["X-Larkx-Timestamp"], call["body"]))

    def test_failures_post_a_neutral_line_and_skips_post_nothing(self):
        self.assertEqual(self.answers(Fetcher(ConnectionRefusedError())), [hooks.FAILED % "/weather"])
        self.assertEqual(self.answers(Fetcher(TimeoutError())), [hooks.FAILED % "/weather"])
        self.assertEqual(self.answers(Fetcher((500, "text/plain", b"secret stack"))), [hooks.FAILED % "/weather"])
        self.assertEqual(self.answers(Fetcher((204, "", b""))), [])

    def test_the_sandbox_reaches_the_target_by_name(self):
        f = Fetcher()
        self.answers(f, environ=PROXY)
        self.assertEqual(f.calls[0]["url"], "http://host.persona.internal:8080/hook")

    def test_a_proxy_on_the_host_reaches_the_target_as_it_is(self):
        f = Fetcher()
        self.answers(f, environ=HOST_PROXY)
        self.assertEqual(f.calls[0]["url"], "http://127.0.0.1:8080/hook")

    def test_the_log_has_no_text_address_or_body(self):
        lines = []
        self.answers(Fetcher((500, "text/plain", b"secret stack")), log=lines.append)
        self.assertEqual(lines, ["command hook /weather answered (HTTP 500, error)"])

    def test_a_post_answer_is_handed_back_and_logged_neutrally(self):
        post = {"title": "Summary", "content": [[{"tag": "badge", "text": "OK", "tone": "green"}, {"tag": "text", "text": " 12°C"}]]}
        lines = []
        got = self.answers(Fetcher((200, "application/json", json.dumps({"post": post, "text": "Summary 12°C"}).encode("utf-8"))),
                           log=lines.append)
        self.assertEqual(got, [{"post": post, "text": "Summary 12°C"}])
        self.assertEqual(lines, ["command hook /weather answered (HTTP 200, post)"])

    def test_dispatch_without_a_reply_target_delivers(self):
        poster, f = Poster(200), Fetcher()
        h = Hooks(targets=['{"command":"/w","url":"http://127.0.0.1:7/w"}'], post=poster, fetch=f, sleep=lambda s: None)
        h.dispatch({"command": "/w", "delivery_id": "d"}, reply=lambda text: None)
        self.assertTrue(poster.done.wait(2))
        self.assertEqual(f.calls, [])


class Answerer(http.server.BaseHTTPRequestHandler):
    mode = "text"

    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length") or 0))
        mode = type(self).mode
        if mode == "slow":
            self.send_response(200)
            self.send_header("Content-Type", "text/plain")
            self.end_headers()
            try:
                for _ in range(20):
                    self.wfile.write(b"x")
                    self.wfile.flush()
                    time.sleep(0.1)
            except (BrokenPipeError, ConnectionResetError):
                pass
            return
        body = "晴".encode("utf-8")
        self.send_response(302 if mode == "redirect" else 200)
        if mode == "redirect":
            self.send_header("Location", "/elsewhere")
        self.send_header("Content-Type", "text/plain; charset=utf-8")
        self.send_header("Content-Length", str(len(body) + (10 if mode == "short" else 0)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


class FetchAnswerTest(unittest.TestCase):
    """fetch_answer against a real local server."""

    def setUp(self):
        Answerer.mode = "text"
        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Answerer)
        self.server.daemon_threads = True
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.url = "http://127.0.0.1:%d/hook" % self.server.server_address[1]
        saved = {k: os.environ.pop(k) for k in list(os.environ) if k.lower() in ("http_proxy", "https_proxy", "all_proxy")}
        self.addCleanup(os.environ.update, saved)

    def test_an_answer(self):
        status, ctype, data = hooks.fetch_answer(self.url, b"{}", {}, 5)
        self.assertEqual((status, ctype, data.decode("utf-8")), (200, "text/plain; charset=utf-8", "晴"))

    def test_an_answer_whose_connection_closes_once_read(self):
        # Python 3.13 and later close the connection, and so the socket, as soon as read1 has the whole body.
        read1 = http.client.HTTPResponse.read1

        def closing(response, n=-1):
            data = read1(response, n)
            if response.length == 0 and response.fp is not None:
                response._close_conn()
            return data

        with mock.patch.object(http.client.HTTPResponse, "read1", closing):
            status, ctype, data = hooks.fetch_answer(self.url, b"{}", {}, 5)
        self.assertEqual((status, ctype, data.decode("utf-8")), (200, "text/plain; charset=utf-8", "晴"))

    def test_a_redirect_is_an_answer_not_followed(self):
        Answerer.mode = "redirect"
        self.assertEqual(hooks.fetch_answer(self.url, b"{}", {}, 5)[0], 302)

    def test_a_proxy_on_the_host_is_not_used_for_this_machine(self):
        # A proxy that cannot be reached, and no NO_PROXY for this machine: the post still goes straight to it.
        dead = "http://127.0.0.1:9"
        with mock.patch.dict(os.environ, {"HTTP_PROXY": dead, "http_proxy": dead}):
            for k in hooks.NO_PROXY_VARIABLES:
                os.environ.pop(k, None)
            self.assertEqual(hooks.fetch_answer(self.url, b"{}", {}, 5)[0], 200)

    def test_a_body_cut_short_raises(self):
        Answerer.mode = "short"
        with self.assertRaises(Exception):
            hooks.fetch_answer(self.url, b"{}", {}, 5)

    def test_a_slow_answer_runs_out_of_time(self):
        Answerer.mode = "slow"
        started = time.monotonic()
        with self.assertRaises(TimeoutError):
            hooks.fetch_answer(self.url, b"{}", {}, 0.5)
        self.assertLess(time.monotonic() - started, 1.5)


class ConnectorReplyTest(unittest.TestCase):
    """A target with "reply": its answer goes back under the command, and the copy that comes back triggers nothing."""

    ANSWER = "/weather 北京：晴"

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend = Backend()
        self.hub = ChannelHub()
        self.store = Store(os.path.join(self.dir.name, "x.db"))
        self.fetcher = Fetcher((200, "text/plain", self.ANSWER.encode("utf-8")))
        self.c = self.connector()

    def connector(self):
        c = Connector(self.backend, self.store, self.hub)
        c.hooks = Hooks(targets=[TARGET], fetch=self.fetcher)
        c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(c.login_step({"step": "scan"})["done"])
        self.addCleanup(c.close)
        return c

    def posted(self, count=1):
        deadline = time.time() + 2
        while len(self.backend.sent_calls) < count and time.time() < deadline:
            time.sleep(0.01)
        self.assertEqual(len(self.backend.sent_calls), count)
        return self.backend.sent_calls[-1]

    def test_the_answer_quotes_the_command_in_the_chat(self):
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/weather 北京"))
        sent = self.posted()
        self.assertEqual((sent["chat"], sent["text"], sent["root"], sent["reply_in_thread"]), ("g1", self.ANSWER, "m1", False))
        self.assertNotIn(AGENT_SUFFIX, sent["text"])
        time.sleep(0.05)
        self.assertEqual(self.hub.received, [])

    def test_inside_a_topic_the_answer_stays_in_it(self):
        self.c._on_live(message("m1", "g1", -1, kind="group", sender=ME, text="/weather", root="r1", in_topic=True))
        sent = self.posted()
        self.assertEqual((sent["root"], sent["reply_in_thread"]), ("r1", True))

    def test_the_copy_that_comes_back_triggers_nothing_also_after_a_restart(self):
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/weather"))
        self.posted()
        self.c._on_live(message(self.backend.send_result, "g1", 2, kind="group", sender=ME, text=self.ANSWER))
        restarted = self.connector()
        restarted._on_live(message(self.backend.send_result, "g1", 2, kind="group", sender=ME, text=self.ANSWER))
        time.sleep(0.1)
        self.assertEqual(len(self.fetcher.calls), 1)
        self.assertEqual(len(self.backend.sent_calls), 1)
        self.assertEqual(self.hub.received, [])

    def test_a_copy_arriving_while_it_is_being_sent_triggers_nothing(self):
        send = self.backend.send

        def echoing(chat, text, root, mentions=(), reply_in_thread=True):
            self.c._on_live(message("m_echo", chat, 2, kind="group", sender=ME, text=text))
            return send(chat, text, root, mentions, reply_in_thread)

        self.backend.send = echoing
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/weather"))
        self.posted()
        time.sleep(0.1)
        self.assertEqual(len(self.fetcher.calls), 1)

    def test_the_same_words_typed_later_still_count(self):
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/weather"))
        self.posted()
        self.c._on_live(message("m3", "g1", 3, kind="group", sender=ME, text=self.ANSWER))
        self.posted(2)
        self.assertEqual(len(self.fetcher.calls), 2)

    def test_a_target_comes_before_the_assistant_routes(self):
        from larkx_persona.command_routes import normalize_command_threads
        c = Connector(self.backend, self.store, self.hub, prefix="/weather",
                      command_threads=normalize_command_threads(["/note"], "/agent"))
        c.hooks = Hooks(targets=[TARGET, '{"command":"/note","url":"http://127.0.0.1:8080/n","reply":true}'], fetch=self.fetcher)
        c._ready.set()
        self.assertTrue(c.login_step({"step": "scan"})["done"])
        self.addCleanup(c.close)
        c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/weather 北京"))
        c._on_live(message("m2", "g1", 2, kind="group", sender=ME, text="/note 买牛奶"))
        self.posted(2)
        self.assertEqual([x["payload"]["command"] for x in self.fetcher.calls], ["/weather", "/note"])
        time.sleep(0.05)
        self.assertEqual(self.hub.received, [])

    def test_the_status_lists_every_problem(self):
        self.c.hooks = Hooks(("/todo",), "", targets=["oops", TARGET, TARGET])
        self.assertEqual(self.c.status({})["guide"], [NO_URL, hooks.BAD_TARGET, hooks.DUPLICATE_TARGET % "/weather"])

    def test_a_post_answer_uses_send_post_and_falls_back_to_plain_text(self):
        post = {
            "title": "Status",
            "content": [
                [{"tag": "badge", "text": "Base", "tone": "green"}, {"tag": "text", "text": " 80%", "style": ["bold"]}],
                [{"tag": "text", "text": "11 days until next reset", "style": ["muted"]}],
            ],
        }
        payload = json.dumps({"post": post, "text": "Status fallback"}).encode("utf-8")
        self.fetcher.answer = (200, "application/json", payload)
        sent_posts = []

        def send_post(chat, body, root, reply_in_thread=True):
            sent_posts.append({"chat": chat, "post": body, "root": root, "reply_in_thread": reply_in_thread})
            return "m_post_1"

        self.backend.send_post = send_post
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/weather"))
        deadline = time.time() + 2
        while not sent_posts and time.time() < deadline:
            time.sleep(0.01)
        self.assertEqual(sent_posts, [{"chat": "g1", "post": post, "root": "m1", "reply_in_thread": False}])
        self.assertEqual(self.backend.sent_calls, [])

        # Inside a topic, send_post stays in the topic thread.
        self.c._on_live(message("m2", "g1", -1, kind="group", sender=ME, text="/weather", root="r1", in_topic=True))
        deadline = time.time() + 2
        while len(sent_posts) < 2 and time.time() < deadline:
            time.sleep(0.01)
        self.assertEqual((sent_posts[1]["root"], sent_posts[1]["reply_in_thread"]), ("r1", True))

        # When send_post fails before delivery or is explicitly rejected, delivery falls back to plain text once.
        for idx, err in enumerate((SendRejectedError(code=1, message="rejected"), SendPreparationError("bad post")), start=3):
            def failing_post(chat, body, root, reply_in_thread=True, exc=err):
                raise exc

            self.backend.send_post = failing_post
            self.c._on_live(message("m%d" % idx, "g1", idx, kind="group", sender=ME, text="/weather"))
            sent = self.posted(idx - 2)
            self.assertEqual((sent["chat"], sent["text"], sent["root"], sent["reply_in_thread"]),
                             ("g1", "Status fallback", "m%d" % idx, False))

        # Ambiguous delivery outcomes (None from 5xx/408/missing id, or transport TimeoutError) must not send a
        # duplicate plain-text fallback, preserving at-most-once delivery.
        before_plain = len(self.backend.sent_calls)
        for idx, outcome in enumerate((None, TimeoutError("gateway timeout")), start=5):
            calls = []

            def ambiguous_post(chat, body, root, reply_in_thread=True, result=outcome, seen=calls):
                seen.append(root)
                if isinstance(result, Exception):
                    raise result
                return result

            self.backend.send_post = ambiguous_post
            self.c._on_live(message("m%d" % idx, "g1", idx, kind="group", sender=ME, text="/weather"))
            deadline = time.time() + 2
            while not calls and time.time() < deadline:
                time.sleep(0.01)
            self.assertEqual(calls, ["m%d" % idx])
        time.sleep(0.1)
        self.assertEqual(len(self.backend.sent_calls), before_plain)

    def test_a_post_copy_arriving_while_sending_triggers_nothing(self):
        post = {
            "title": "Forecast",
            "content": [
                [{"tag": "text", "text": "/weather"}, {"tag": "a", "text": "details", "href": "https://example.com"},
                 {"tag": "text", "text": "now"}],
                [{"tag": "badge", "text": "Base", "tone": "green"}],
            ],
        }
        # _linked skips empty P properties (concatenating ordinary rows) and pads spaces around anchors.
        decoded_body = "/weather details https://example.com now\u00a0Base\u00a0"
        self.assertIn(decoded_body.rstrip(), _post_echo_texts(post))
        self.assertIn("[富文本] Forecast\n" + decoded_body.rstrip(), _post_echo_texts(post))
        # Malformed non-string href in _post_echo_texts degrades safely without raising AttributeError.
        self.assertEqual(_post_echo_texts({"title": "Bad", "content": [[{"tag": "a", "text": "x", "href": 1}]]}), ())
        self.fetcher.answer = (200, "application/json", json.dumps({"post": post, "text": "/weather [Base]"}).encode("utf-8"))
        sent_posts = []

        def echoing_post(chat, body, root, reply_in_thread=True):
            self.c._on_live(message("m_echo_post", chat, 2, kind="group", sender=ME, msg_type="POST",
                                    text=("[富文本] Forecast\n" + decoded_body).rstrip()))
            sent_posts.append(body)
            return "m_echo_post"

        self.backend.send_post = echoing_post
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/weather"))
        deadline = time.time() + 2
        while not sent_posts and time.time() < deadline:
            time.sleep(0.01)
        time.sleep(0.1)
        self.assertEqual(len(self.fetcher.calls), 1)
        self.assertEqual(len(sent_posts), 1)

    def test_hook_payload_includes_region_and_locale_when_available(self):
        self.backend.hook_locale = lambda: ("lark", "en")
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/weather"))
        self.posted()
        got = self.fetcher.calls[0]["payload"]
        self.assertEqual((got.get("region"), got.get("locale")), ("lark", "en"))
        self.assertEqual(RealBackend("", "", "feishu").hook_locale(), ("feishu", "zh-Hans"))
        self.assertEqual(RealBackend("", "", "lark").hook_locale(), ("lark", "en"))


if __name__ == "__main__":
    unittest.main()
