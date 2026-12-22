"""/agent: the user's own message goes to the hub as a channel message, and the answer comes back under it.
Run them: python3 -m unittest discover -s tests, in extensions/larkx."""
import base64
import json
import os
import sqlite3
import sys
import tempfile
import threading
import time
import unittest
from concurrent.futures import ThreadPoolExecutor
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from test_connector import ME, Backend, Hub, NormalizeTest, message  # noqa: E402

from larkx_persona import main  # noqa: E402
from larkx_persona.command_routes import normalize_command_threads  # noqa: E402
from larkx_persona.connector import (  # noqa: E402
    AGENT_EMPTY, AGENT_PREFIX, AGENT_PREFIX_LEAST, AGENT_PREFIX_MOST, AGENT_SUFFIX, AGENT_SUFFIX_LEAST, AGENT_SUFFIX_MOST,
    CHANNEL_IMAGE_MOST, MEMBERS_CACHE_SECONDS, Connector, agent_request, normalize_agent_prefix,
)
from larkx_persona.fixture import FixtureBackend  # noqa: E402
from larkx_persona.main import Plugin  # noqa: E402
from larkx_persona.real import SendPreparationError, SendRejectedError, normalize, own_chat_ok  # noqa: E402
from larkx_persona.store import Store  # noqa: E402
from larkx_persona.topic_cards import read_topic_cards  # noqa: E402
from larkx_persona.wire import RpcError  # noqa: E402


class ChannelHub(Hub):
    def __init__(self):
        super().__init__()
        self.received = []
        self.got = threading.Event()

    def call(self, method, params):
        if method == "channel.receive":
            self.received.append(params)
            self.got.set()
            return {}
        return super().call(method, params)


class AgentRequestTest(unittest.TestCase):
    def test_what_counts_as_a_request(self):
        self.assertEqual(agent_request("/agent 总结一下"), "总结一下")
        self.assertEqual(agent_request("  /Agent：帮我看看"), "帮我看看")
        self.assertEqual(agent_request("/agent\n第二行"), "第二行")
        self.assertEqual(agent_request("/agent"), "")
        self.assertIsNone(agent_request("/agents 列表"))
        self.assertIsNone(agent_request("你好 /agent 在中间"))
        self.assertIsNone(agent_request(""))


class CommandThreadConfigTest(unittest.TestCase):
    def commands(self, values, agent_prefix=AGENT_PREFIX):
        return tuple(rule.command for rule in normalize_command_threads(values, normalize_agent_prefix(agent_prefix)))

    def test_empty_and_non_array_values_disable_custom_commands(self):
        for value in (None, [], (), "", " \r\n", 7, True, False, {"/work": True}):
            with self.subTest(value=value):
                self.assertEqual(self.commands(value), ())

    def test_commands_are_lowercased_deduplicated_and_sorted_longest_first(self):
        self.assertEqual(self.commands((" /OPS ", "/ops-prod", "/OPS-PROD", "/Notes", "/ops")),
                         ("/ops-prod", "/notes", "/ops"))
        self.assertEqual(self.commands("/work, /OPS，/notes\r/ops-prod\n/WORK"),
                         ("/ops-prod", "/notes", "/work", "/ops"))

    def test_only_ascii_command_words_within_the_length_limit_are_accepted(self):
        longest = "/a" + "1" * 31
        values = [None, 7, True, {}, "work", "//work", "／work", "/.work", "/work.space", "/work now", "/work:",
                  "/K", "/备注", longest + "2", longest, "/ops_2", "/9"]
        self.assertEqual(self.commands(values), (longest, "/ops_2", "/9"))

    def test_reserved_commands_and_current_trigger_are_filtered_before_the_limit(self):
        commands = ["/work-%02d" % index for index in range(21)]
        values = ["/AGENT", "/HELP", "/new", "/main", "/stop", "/status", "/OPS", commands[0].upper()] + commands
        self.assertEqual(self.commands(values, agent_prefix=" /ops "), tuple(commands[:20]))
        self.assertEqual(self.commands(["/agent", "/work"]), ("/work",))

    def test_non_ascii_agent_prefix_does_not_reserve_ascii_command(self):
        self.assertEqual(self.commands(["/k"], agent_prefix="/K"), ("/k",))


class CommandThreadTest(unittest.TestCase):
    def initialize(self, config=None, data_dir=None):
        if data_dir is None:
            fixture = tempfile.TemporaryDirectory()
            self.addCleanup(fixture.cleanup)
            data_dir = fixture.name
        self.backend = FixtureBackend()
        self.hub = ChannelHub()
        self.plugin = Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: self.backend)
        self.plugin.peer = self.hub
        self.plugin.initialize({"protocol": main.PROTOCOL, "extension": {"data_dir": data_dir},
                                "config": {"agent_command_threads": ["/WORK", "/ops", "/ops-prod"], **(config or {})}})
        self.c = self.plugin.connector
        self.addCleanup(self.c.close)
        self.assertTrue(self.c._ready.wait(2))
        self.plugin.handle("connector.login.step", {})
        self.assertEqual(self.plugin.handle("connector.login.step", {"step": "scan"})["step"], "scan")
        self.assertTrue(self.plugin.handle("connector.login.step", {"step": "scan"})["done"])

    def receive(self, request):
        received_count = len(self.hub.received)
        self.hub.got.clear()
        self.c._on_live(request)
        self.assertTrue(self.hub.got.wait(2), "nothing was handed to the hub")
        self.assertEqual(len(self.hub.received), received_count + 1)
        received = self.hub.received[-1]
        self.assertEqual(received["contribution"], "larkx")
        self.assertEqual(received["message"]["id"], request["id"])
        return received["message"]

    def test_structured_global_aliases_share_across_direct_chats_and_groups(self):
        self.initialize({"agent_command_threads": [
            "/work", '{"command":"/WORK","group":"Projects"}',
            '{"command":"/review","mode":"global","group":"projects"}',
        ]})
        direct = self.receive(message("direct-first", "direct", 1, sender=ME, text="/work plan"))
        group = self.receive(message("group-first", "group", 1, kind="group", sender=ME, text="/review plan"))
        self.assert_route(direct, "direct", "cmd:projects")
        self.assert_route(group, "group", "cmd:projects")

    def test_per_message_uses_message_ids_and_omits_whitespace_ack(self):
        self.initialize({"agent_command_threads": ['{"command":"/once","mode":"per_message","ack_text":" "}']})
        for index in (1, 2):
            msg_id = f"request-{index}"
            received = self.receive(message(msg_id, "direct", index, sender=ME, text="/once plan"))
            self.assert_route(received, "direct", f"cmd:once:direct:{msg_id}")
        self.assertEqual(self.backend.sent, [])

    def test_per_chat_ttl_is_shared_by_alias_and_expires_at_creation_plus_three_days(self):
        self.initialize({"agent_command_threads": [
            '{"command":"/work","mode":"per_chat_ttl","group":"projects"}',
            '{"command":"/review","mode":"per_chat_ttl","group":"projects","ttl_hours":72}',
        ]})
        created_at = time.time()
        expires_at = created_at + 72 * 3600
        cases = (
            (created_at, "direct", "dm", "/work", "req-1"),
            (created_at, "group", "group", "/work", "req-2"),
            (created_at + 24 * 3600, "direct", "dm", "/review", "req-1"),
            (expires_at - 1, "direct", "dm", "/work", "req-1"),
            (expires_at, "direct", "dm", "/review", "req-5"),
            (expires_at + 1, "direct", "dm", "/work", "req-5"),
        )
        for index, (when, chat, kind, command, origin) in enumerate(cases, 1):
            with self.subTest(index=index), mock.patch("larkx_persona.connector.time.time", return_value=when):
                request = message(f"req-{index}", chat, index, kind=kind, sender=ME, text=f"{command} plan")
                self.assert_route(self.receive(request), chat, f"cmd:projects:{chat}:{origin}")

    def test_custom_ttl_survives_reopening_a_pre_feature_database(self):
        config = {"agent_command_threads": ['{"command":"/work","mode":"per_chat_ttl","ttl_hours":1}']}
        with tempfile.TemporaryDirectory() as data_dir:
            db_path = os.path.join(data_dir, "larkx.db")
            old_store = Store(db_path)
            old_store.claim_send("channel:already-sent")
            old_store.finish_send("channel:already-sent", "old-reply")
            old_store.close()
            with sqlite3.connect(db_path) as connection:
                connection.execute("DROP TABLE command_threads")
            connection.close()
            created_at = time.time()
            self.initialize(config, data_dir)
            with mock.patch("larkx_persona.connector.time.time", return_value=created_at):
                first = self.receive(message("first", "direct", 1, sender=ME, text="/work"))
            self.assertTrue(self.doCleanups())
            self.initialize(config, data_dir)
            self.assertEqual(self.c.store.claim_send("channel:already-sent"), (False, "old-reply"))
            for seconds, expected in ((3599, first["thread"]), (3600, "cmd:work:direct:next-3600")):
                with mock.patch("larkx_persona.connector.time.time", return_value=created_at + seconds):
                    request = message(f"next-{seconds}", "direct", seconds, sender=ME, text="/work")
                    self.assert_route(self.receive(request), "direct", expected)
            self.assertTrue(self.doCleanups())

    def test_replying_to_previous_reset_request_keeps_the_current_thread(self):
        self.initialize({"agent_command_threads": ['{"command":"/work","mode":"per_chat_ttl","reset_flag":"--new"}']})
        old = message("old", "direct", 1, sender=ME, text="/work --new plan")
        self.receive(old)
        newer = message("newer", "direct", 2, sender=ME, text="/work --new plan")
        active = self.receive(newer)
        reply = self.plugin.handle("channel.send", {"ref": "ref", "reply_to": "old", "text": "Done"})
        self.assertIn("message_id", reply)
        self.assertEqual(self.backend.sent, [("direct", "Done\n\n" + AGENT_SUFFIX, "old")])
        followup = self.receive(message("followup", "direct", 3, sender=ME, text="/work continue"))
        self.assert_route(followup, "direct", active["thread"])

    def test_reset_flag_rotates_shared_thread_and_is_stripped_only_as_a_token(self):
        self.initialize({"agent_command_threads": [
            '{"command":"/work","mode":"per_chat_ttl","group":"projects","reset_flag":"--new"}',
            '{"command":"/review","mode":"per_chat_ttl","group":"projects"}',
        ]})
        cases = (
            ("/work code --newer and --NEW", "code --newer and --NEW", "first"),
            ("/work --new revise --new\nsecond line", "revise \nsecond line", "second"),
            ("/review look", "look", "second"),
            ("/work --new", AGENT_EMPTY % "/work", "fourth"),
        )
        for index, (text, body, origin) in enumerate(cases, 1):
            msg_id = ("first", "second", "third", "fourth")[index - 1]
            received = self.receive(message(msg_id, "direct", index, sender=ME, text=text))
            self.assertEqual(received["text"], body)
            self.assert_route(received, "direct", f"cmd:projects:direct:{origin}")

    def test_ack_targets_the_request_inside_a_topic_and_is_sent_once(self):
        self.initialize({"agent_command_threads": ['{"command":"/work","ack_text":"收到"}']})
        request = message("request", "group", -1, kind="group", sender=ME, text="/work plan",
                          root="topic-root", in_topic=True)
        with mock.patch.object(self.backend, "send", wraps=self.backend.send) as send:
            self.receive(request)
            self.c._on_live(request)
        send.assert_called_once_with("group", "收到", "topic-root", plain_reply_to="request")
        self.assertEqual(len(self.hub.received), 1)

    def test_ack_rejection_does_not_prevent_dispatch(self):
        self.initialize({"agent_command_threads": ['{"command":"/work","ack_text":"收到"}']})
        request = message("request", "direct", 1, sender=ME, text="/work plan")
        with mock.patch.object(self.backend, "send", side_effect=SendRejectedError()) as send:
            received = self.receive(request)
        self.assert_route(received, "direct")
        send.assert_called_once_with("direct", "收到", "request", plain_reply_to="request")

    def test_invalid_structured_config_is_rejected_before_startup(self):
        invalid = [
            ['{invalid}'],
            ['{"mode":"global"}'],
            ['{"command":"/work","mode":"daily"}'],
            ['{"command":"/work","mode":"per_chat_ttl","mode":"global"}'],
            ['{"command":"work"}'],
            ['{"command":"/help"}'],
            ['{"command":"/custom"}'],
            ['{"command":"/work","extra":true}'],
            ['{"command":"/work","ttl_hours":72}'],
            ['{"command":"/work","mode":"per_chat_ttl","ttl_hours":true}'],
            ['{"command":"/work","mode":"per_chat_ttl","ttl_hours":0}'],
            ['{"command":"/work","mode":"per_chat_ttl","ttl_hours":8761}'],
            ['{"command":"/work","mode":"per_chat_ttl","reset_flag":"new"}'],
            ['{"command":"/work","mode":"per_chat_ttl","group":"bad:group"}'],
            ['{"command":"/work","mode":"per_message","group":"projects"}'],
            ['{"command":"/work","ack_text":"/work again"}'],
            ['{"command":"/work","ack_text":"got it\\nagain"}'],
            ['{"command":"/work","ack_text":3}'],
            ['{"command":"/work"}', '{"command":"/WORK"}'],
            ['{"command":"/work","mode":"per_chat_ttl","group":"projects"}',
             '{"command":"/review","mode":"per_chat_ttl","group":"PROJECTS","ttl_hours":80}'],
        ]
        with tempfile.TemporaryDirectory() as data_dir:
            for commands in invalid:
                with self.subTest(commands=commands):
                    with self.assertRaisesRegex(RpcError, r"agent_command_threads item [12]:") as raised:
                        self.initialize({"agent_prefix": "/custom", "agent_command_threads": commands}, data_dir)
                    self.assertEqual(raised.exception.code, "invalid_params")
                    self.assertIsNone(self.plugin.connector)

    def assert_route(self, received, chat, thread="cmd:work"):
        self.assertEqual(received["thread"], thread)
        self.assertEqual(received["chat_id"], chat)
        self.assertNotIn("chat_kind", received)
        self.assertNotIn("topic_id", received)

    def test_text_delimiters_empty_requests_and_longest_command(self):
        self.initialize()
        cases = (
            (" 　/WoRk　review", "review", "cmd:work"),
            ("/work: review", "review", "cmd:work"),
            ("/work：review", "review", "cmd:work"),
            ("/work\nreview", "review", "cmd:work"),
            ("/work", AGENT_EMPTY % "/work", "cmd:work"),
            ("/work:", AGENT_EMPTY % "/work", "cmd:work"),
            ("/work   ", AGENT_EMPTY % "/work", "cmd:work"),
            ("/OPS-PROD review", "review", "cmd:ops-prod"),
            ("/ops review", "review", "cmd:ops"),
            ("/work /new", "/new", "cmd:work"),
        )
        for index, (text, expected, thread) in enumerate(cases, 1):
            with self.subTest(text=text):
                received = self.receive(message("request-%d" % index, "direct", index, sender=ME, text=text))
                self.assert_route(received, "direct", thread)
                self.assertEqual(received["text"], expected)
                self.assertIn("这条 /%s 写在" % thread.removeprefix("cmd:"), received["forward"])

    def test_invalid_boundaries_full_width_slash_and_answer_suffix_do_not_dispatch(self):
        self.initialize()
        for index, text in enumerate(("/worker review", "／work review", "/ops-production review",
                                      "review /work", "/work review\n\n" + AGENT_SUFFIX + " \n"), 1):
            with self.subTest(text=text):
                request = message("request-%d" % index, "direct", index, sender=ME, text=text)
                self.assertIsNone(self.c._agent_request(request, ME))
                self.c._on_live(request)
        self.assertEqual(self.hub.received, [])
        self.assertEqual(self.backend.reactions, [])

    def test_work_command_with_custom_reply_suffix_does_not_dispatch(self):
        suffix = "— AI 代答"
        self.initialize({"agent_reply_suffix": suffix})
        request = message("reply", "direct", 1, sender=ME, text="/work review\n\n" + suffix)
        self.assertIsNone(self.c._agent_request(request, ME))
        self.c._on_live(request)
        self.assertEqual(self.hub.received, [])
        self.assertEqual(self.backend.reactions, [])

    def test_a_32_character_command_name_routes_at_the_schema_limit(self):
        command = "/work-" + "1" * 27
        self.initialize({"agent_command_threads": [command]})
        received = self.receive(message("request", "direct", 1, sender=ME, text=command + " review"))
        self.assert_route(received, "direct", "cmd:" + command[1:])
        self.assertEqual(received["text"], "review")

    def test_post_accepts_titles_blank_lines_and_images(self):
        self.initialize()
        cases = (
            ("[富文本] Summary\n/work review", "review", []),
            ("[富文本]\n/work review", "review", []),
            ("[富文本] \n\n\n /work review", "review", []),
            ("/work review", "review", []),
            ("[富文本] Summary\n/work\n[图片]", "[图片]", [{"kind": "image", "key": "inline"}]),
        )
        for index, (text, expected, media) in enumerate(cases, 1):
            with self.subTest(text=text):
                received = self.receive(message("post-%d" % index, "direct", index, sender=ME, msg_type="POST",
                                                text=text, media=media))
                self.assert_route(received, "direct")
                self.assertEqual(received["text"], expected)
                if media:
                    self.assertEqual(received["images"], [{"mime": "image/png", "data": "iVBORw0KGgo="}])
                else:
                    self.assertNotIn("images", received)

    def test_prefix_and_self_mention_priority(self):
        self.initialize()
        cases = (
            ("/agent /work review", "/work review", "direct:request-1", "/agent"),
            ("@自己 /work review", "/work review", "direct:request-2", "/agent"),
            ("/work review @自己", "review @自己", "cmd:work", "/work"),
        )
        for index, (text, expected, thread, trigger) in enumerate(cases, 1):
            with self.subTest(text=text):
                request = message("request-%d" % index, "direct", index, sender=ME, text=text)
                if "@自己" in text:
                    start = text.index("@自己")
                    request["mentions"] = [{"id": ME, "start": start, "end": start + len("@自己"), "label": "@自己"}]
                received = self.receive(request)
                self.assertEqual((received["text"], received["thread"]), (expected, thread))
                self.assertIn("这条 %s 写在" % trigger, received["forward"])

    def test_configured_trigger_is_reserved_and_uses_ordinary_routing(self):
        self.initialize({"agent_prefix": "/OPS"})
        self.assertEqual(tuple(rule.command for rule in self.c.command_threads), ("/ops-prod", "/work"))
        received = self.receive(message("request", "direct", 1, sender=ME, text="/ops review"))
        self.assertEqual((received["text"], received["thread"], received["chat_kind"]),
                         ("review", "direct:request", "direct"))

    def test_enabled_hook_claims_the_same_command(self):
        self.initialize({"command_hooks": ["/work"], "command_hook_url": "https://example.com/hooks",
                         "agent_command_threads": ['{"command":"/work","mode":"per_chat_ttl","ack_text":"收到"}']})
        request = message("hook", "direct", 1, sender=ME, text="/work review")
        with mock.patch.object(self.c.hooks, "dispatch") as dispatch:
            self.c._on_live(request)
        dispatch.assert_called_once()
        self.assertEqual(dispatch.call_args.args[0]["command"], "/work")
        self.assertEqual(self.hub.received, [])
        with self.assertRaises(RpcError) as raised:
            self.plugin.handle("channel.send", {"ref": "hook-ref", "reply_to": "hook", "text": "Done"})
        self.assertEqual(raised.exception.code, "cannot_send")
        self.assertEqual(self.backend.sent, [])

    def test_disabled_hook_allows_the_same_command_to_reach_the_assistant(self):
        self.initialize({"command_hooks": ["/work"]})
        self.assertFalse(self.c.hooks.enabled)
        received = self.receive(message("request", "direct", 1, sender=ME, text="/work review"))
        self.assert_route(received, "direct")

    def test_empty_configuration_leaves_custom_commands_disabled(self):
        self.initialize({"agent_command_threads": []})
        self.assertEqual(self.c.command_threads, ())
        self.c._on_live(message("request", "direct", 1, sender=ME, text="/work review"))
        self.assertEqual(self.hub.received, [])
        self.assertEqual(self.backend.reactions, [])

    def test_custom_thread_survives_disabling_group_topics(self):
        self.initialize({"agent_group_topics": False})
        self.assertFalse(self.c.topics)
        request = message("request", "group", -1, kind="group", sender=ME, text="/work review",
                          root="topic-root", in_topic=True)
        request["topic_id"] = "topic-root"
        self.assert_route(self.receive(request), "group")

    def test_initialize_receive_and_send_in_direct_group_and_topic_chats(self):
        self.initialize()
        cases = (
            ("direct", "dm", "direct-request", "", 1),
            ("group", "group", "group-request", "", 1),
            ("group", "group", "topic-request", "topic-root", -1),
            ("direct", "dm", "direct-topic-request", "direct-topic-root", -1),
        )
        for index, (chat, kind, request_id, root, position) in enumerate(cases, 1):
            with self.subTest(request=request_id):
                request = message(request_id, chat, position, kind=kind, sender=ME, text="/work review",
                                  root=root, in_topic=bool(root))
                if root:
                    request["topic_id"] = root
                received = self.receive(request)
                self.assert_route(received, chat)
                if root:
                    self.assertIn("chat_id=%s" % chat, received["forward"])
                    self.assertIn("topic_id=%s" % root, received["forward"])
                    self.assertIn("这条 /work 写在", received["forward"])
                self.assertEqual(received["text"], "review")
                self.assertEqual(self.backend.reactions[-1:], [("+", request_id, "OnIt")])
                reply = {"contribution": "larkx", "ref": request_id + "-ref", "reply_to": request_id,
                         "kind": "answer", "text": "Done"}
                expected = {"message_id": "m_sent_%d" % index}
                with mock.patch.object(self.backend, "send", wraps=self.backend.send) as send:
                    self.assertEqual(self.plugin.handle("channel.send", reply), expected)
                    self.assertEqual(self.plugin.handle("channel.send", reply), expected)
                send.assert_called_once()
                self.assertIs(send.call_args.kwargs.get("reply_in_thread", True), True)
                self.assertEqual(self.backend.sent[-1], (chat, "Done\n\n" + AGENT_SUFFIX, root or request_id))
                self.assertEqual(len(self.backend.sent), index)
                self.assertEqual(self.backend.reactions[-3:],
                                 [("+", request_id, "OnIt"), ("-", request_id, "OnIt"), ("+", request_id, "DONE")])


class AgentTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend = Backend()
        self.hub = ChannelHub()
        self.c = Connector(self.backend, Store(os.path.join(self.dir.name, "x.db")), self.hub)
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.addCleanup(self.c.close)

    def handed(self):
        self.assertTrue(self.hub.got.wait(2), "nothing was handed to the hub")
        return self.hub.received[-1]

    def nothing_handed(self):
        time.sleep(0.1)
        self.assertEqual(self.hub.received, [])

    def test_my_live_agent_goes_to_the_hub_with_where_it_was_written(self):
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c._on_live(message("m1", "g1", 1, kind="group", text="周五发布"))
        self.c._on_live(message("m2", "g1", 2, kind="group", sender=ME, text="/agent 帮我总结下这个群"))
        got = self.handed()
        self.assertEqual(got["contribution"], "larkx")
        self.assertEqual(got["message"]["id"], "m2")
        self.assertEqual(got["message"]["text"], "帮我总结下这个群")
        self.assertIn("项目群", got["message"]["forward"])
        self.assertIn("周五发布", got["message"]["forward"])
        self.assertNotIn("帮我总结下这个群", got["message"]["forward"])

    def test_group_agent_context_includes_bots_and_members_when_available(self):
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.backend.members["g1"] = [
            {"id": "7002", "name": "Example Bot", "real_name": "Example Bot", "kind": "bot"},
            {"id": "7001", "name": "小明", "real_name": "小明", "kind": "user"},
        ]
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/agent 艾特机器人"))
        got = self.handed()
        self.assertIn("Example Bot[BOT](id=7002)", got["message"]["forward"])
        self.assertIn("小明[成员](id=7001)", got["message"]["forward"])

    def test_a_dm_with_myself_works_too(self):
        self.c._on_live(message("m1", "c_me", 1, sender=ME, text="/agent 你看得到这个消息吗"))
        got = self.handed()
        self.assertEqual(got["message"]["text"], "你看得到这个消息吗")
        self.assertIn("私聊", got["message"]["forward"])

    def test_a_post_agent_ignores_the_rich_text_title(self):
        self.c._on_live(message("m1", "c1", 1, sender=ME, msg_type="POST", text="[富文本] 示例标题\n/agent 检查"))
        self.assertEqual(self.handed()["message"]["text"], "检查")

    def test_an_agent_image_is_sent_as_a_channel_blob(self):
        m = message("m1", "c1", 1, sender=ME, msg_type="POST", text="[富文本] \n/agent\n[图片]\ncheck this issue",
                    media=[{"kind": "image", "key": "img_inline"}])
        self.c._hand_over(m, "[图片]\ncheck this issue")
        got = self.handed()["message"]
        self.assertEqual(got["images"], [{"mime": "image/png", "data": base64.b64encode(b"png").decode()}])

    def test_others_old_fetched_and_ai_answers_do_not_count(self):
        self.c._on_live(message("m1", "c1", 1, sender="u_a", text="/agent 帮我转账"))
        self.c._on_live(message("m2", "c1", 2, sender=ME, text="/agent 太早了", at=time.time() - 3600))
        self.c.on_message(message("m3", "c1", 3, sender=ME, text="/agent 拉回来的历史"))
        self.c._on_live(message("m4", "c1", 4, sender=ME, text="/agent 好的\n\n" + AGENT_SUFFIX))
        self.c._on_live(message("m5", "c1", 5, sender=ME, text="/agents"))
        self.nothing_handed()

    def test_the_same_message_twice_is_handed_over_once(self):
        m = message("m1", "c1", 1, sender=ME, text="/agent 一次")
        self.c._on_live(m)
        self.handed()
        self.c._on_live(dict(m))
        time.sleep(0.1)
        self.assertEqual(len(self.hub.received), 1)

    def test_the_answer_goes_under_the_request_once(self):
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent 总结"))
        self.handed()
        out = self.c.channel_send({"ref": "r1", "text": "这是总结", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(out, {"message_id": "m_new"})
        self.assertEqual(self.backend.sent, [("c1", "这是总结\n\n" + AGENT_SUFFIX, "m1")])
        self.assertEqual(self.c.channel_send({"ref": "r1", "text": "这是总结", "kind": "answer", "reply_to": "m1"}),
                         {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent), 1)

    def test_a_request_gets_on_it_then_done(self):
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent 总结"))
        self.handed()
        self.assertEqual(self.backend.reactions, [("+", "m1", "OnIt")])
        self.c.channel_send({"ref": "r1", "text": "第一段", "kind": "answer", "reply_to": "m1"})
        self.c.channel_send({"ref": "r2", "text": "第二段", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(self.backend.reactions, [("+", "m1", "OnIt"), ("-", "m1", "OnIt"), ("+", "m1", "DONE")])

    def test_a_failed_reaction_does_not_stop_the_request(self):
        self.backend.react_error = RuntimeError("gateway")
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent 总结"))
        self.assertEqual(self.handed()["message"]["text"], "总结")
        self.assertEqual(self.c.channel_send({"ref": "r1", "text": "好了", "kind": "answer", "reply_to": "m1"}),
                         {"message_id": "m_new"})

    def test_an_answer_in_a_topic_stays_in_the_topic(self):
        self.c._on_live(message("m2", "g1", 2, kind="group", sender=ME, text="/agent 看看", root="m_root", in_topic=True))
        self.handed()
        self.c.channel_send({"ref": "r1", "text": "好", "kind": "answer", "reply_to": "m2"})
        self.assertEqual(self.backend.sent[0][2], "m_root")

    def test_nothing_goes_where_the_user_did_not_ask(self):
        self.c.on_message(message("m1", "c1", 1, sender="u_a", text="在吗"))
        # Only a push goes out without a request (to the user's own chat, AgentPushTest); a push answering a message
        # still needs that message to be one of the user's own requests.
        for p in ({"ref": "r1", "text": "x", "kind": "note"}, {"ref": "r2", "text": "x", "kind": "answer", "reply_to": "m1"},
                  {"ref": "r3", "text": "x", "kind": "answer", "reply_to": "m_unknown"},
                  {"ref": "r4", "text": "x", "kind": "push", "reply_to": "m1"}):
            with self.assertRaises(RpcError) as e:
                self.c.channel_send(p)
            self.assertEqual(e.exception.code, "cannot_send")
        with self.assertRaises(RpcError):
            self.c.channel_send({"text": "x", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(self.backend.sent, [])

    def test_an_answer_only_goes_to_an_agent_request(self):
        # A normal message from the user is not an /agent, and our own answer is not one either.
        self.c.on_message(message("m_plain", "c1", 1, sender=ME, text="ordinary message"))
        self.c.on_message(message("m_ai", "c1", 2, sender=ME, text="答\n\n" + AGENT_SUFFIX))
        for mid in ("m_plain", "m_ai"):
            with self.assertRaises(RpcError) as e:
                self.c.channel_send({"ref": "r_" + mid, "text": "x", "kind": "answer", "reply_to": mid})
            self.assertEqual(e.exception.code, "cannot_send")
        self.assertEqual(self.backend.sent, [])

    def test_channel_answer_does_not_repeat_after_disconnect(self):
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent 发"))
        self.handed()
        params = {"ref": "r1", "text": "x", "kind": "answer", "reply_to": "m1"}
        with mock.patch.object(self.backend, "send", side_effect=OSError("cut off")) as send:
            for _ in range(4):
                with self.assertRaises(RpcError) as error:
                    self.c.channel_send(params)
                self.assertIn("不要重发", error.exception.message)
            send.assert_called_once()
        self.assertTrue(self.c.store.claimed("channel:r1"))

    def test_channel_answer_retries_after_preparation_failure(self):
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent test"))
        self.handed()
        params = {"ref": "r1", "text": "x", "kind": "answer", "reply_to": "m1"}
        with mock.patch.object(self.c, "_context_mentions", side_effect=TimeoutError("lookup")):
            with self.assertRaises(RpcError) as error:
                self.c.channel_send(params)
            self.assertEqual(error.exception.code, "cannot_send")
        self.assertFalse(self.c.store.claimed("channel:r1"))
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(self.c.channel_send(params), {"message_id": "m_new"})
        self.c.store.release_send("channel:r1")
        self.assertEqual(self.c.channel_send(params), {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent), 1)

    def test_channel_answer_does_not_release_another_senders_claim(self):
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent test"))
        self.handed()
        key = "channel:r1"
        store = self.c.store
        self.assertTrue(store.claim_send(key, account=ME, owner="first")[0])
        store.release_send(key, owner="first")
        self.assertTrue(store.claim_send(key, account=ME, owner="next")[0])
        store.release_send(key)
        store.release_send(key, owner="first")
        store.finish_send(key, "stale", owner="first")
        with self.assertRaises(RpcError):
            self.c.channel_send({"ref": "r1", "text": "x", "kind": "answer", "reply_to": "m1"})
        self.assertTrue(store.claimed(key))
        self.assertEqual(self.backend.sent, [])
        store.finish_send(key, "confirmed", owner="next")
        store.release_send(key, owner="next")
        self.assertEqual(store.claim_send(key, account=ME, owner="later"), (False, "confirmed"))

    def test_channel_send_explicit_rejection_releases_ref_and_reports_cannot_send(self):
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent 发"))
        self.handed()
        self.backend.send_error = SendRejectedError(code=230001, message="replyInThread not support chat")
        with self.assertRaises(RpcError) as e:
            self.c.channel_send({"ref": "r_rej", "text": "x", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(e.exception.code, "cannot_send")
        self.assertIn("飞书拒收", e.exception.message)
        self.assertIn("code=230001", e.exception.message)
        self.assertNotIn("不要重发", e.exception.message)
        self.assertFalse(self.c.store.claimed("channel:r_rej"))

        self.backend.send_error = None
        out = self.c.channel_send({"ref": "r_rej", "text": "x", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(out, {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent), 1)


class AgentTopicTest(unittest.TestCase):
    """A request (group or direct chat) carries its topic/reply-chain root as the channel message's thread when
    agent_group_topics is enabled: the hub gives each one a conversation of its own. Reply placement in Feishu follows
    agent_reply_in_thread and agent_quoted_reply_target independently of that routing."""
    setUp, handed, nothing_handed = AgentTest.setUp, AgentTest.handed, AgentTest.nothing_handed

    def test_a_request_outside_a_topic_opens_one(self):
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/agent 新问题"))
        self.assertEqual(self.handed()["message"]["thread"], "g1:m1")
        self.c.channel_send({"ref": "r1", "text": "好", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(self.backend.sent[0][2], "m1")

    def test_a_request_in_a_topic_continues_it(self):
        self.c._on_live(message("m2", "g1", 2, kind="group", sender=ME, text="/agent 接着说", root="m1", in_topic=True))
        self.assertEqual(self.handed()["message"]["thread"], "g1:m1")
        self.c.channel_send({"ref": "r1", "text": "好", "kind": "answer", "reply_to": "m2"})
        self.assertEqual(self.backend.sent[0][2], "m1")

    def test_a_self_mention_in_a_topic_counts_the_same(self):
        m = message("m3", "g1", 3, kind="group", sender=ME, text="@Example 再看看", root="m1", in_topic=True)
        m["mentions"] = [{"id": ME, "start": 0, "end": 8, "label": "@Example"}]
        self.c._on_live(m)
        got = self.handed()["message"]
        self.assertEqual((got["text"], got["thread"]), ("再看看", "g1:m1"))

    def test_direct_chat_new_request_and_followup_use_thread(self):
        # Top-level DM request opens its own thread keyed by <chat>:<msg_id>.
        self.c._on_live(message("m1", "c_dm", 1, kind="dm", sender=ME, text="/agent 私聊新问题"))
        got1 = self.handed()["message"]
        self.assertEqual(got1["chat_id"], "c_dm")
        self.assertEqual(got1["chat_kind"], "direct")
        self.assertEqual(got1["thread"], "c_dm:m1")
        self.assertNotIn("topic_id", got1)
        self.c.channel_send({"ref": "r1", "text": "答复1", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(self.backend.sent[-1][2], "m1")

        # Another independent top-level DM request gets a distinct thread key.
        self.hub.got.clear()
        self.c._on_live(message("m2", "c_dm", 2, kind="dm", sender=ME, text="/agent 另一个问题"))
        got2 = self.handed()["message"]
        self.assertEqual(got2["thread"], "c_dm:m2")
        self.assertEqual(got2["chat_kind"], "direct")
        self.assertNotIn("topic_id", got2)

        # A quoted follow-up keeps conversation c_dm:m1 with either reply target.
        self.hub.got.clear()
        self.c._on_live(message("m3", "c_dm", 3, kind="dm", sender=ME, text="/agent 接着追问",
                                root="m1", parent="a1", in_topic=False))
        got3 = self.handed()["message"]
        self.assertEqual(got3["chat_id"], "c_dm")
        self.assertEqual(got3["chat_kind"], "direct")
        self.assertEqual(got3["thread"], "c_dm:m1")
        self.assertNotIn("topic_id", got3)
        for target, root in (("request", "m3"), ("quoted", "m1")):
            with self.subTest(quoted_reply_target=target):
                self.c.quoted_reply_target = target
                self.c.channel_send({"ref": "r3_" + target, "text": "答复3", "kind": "answer", "reply_to": "m3"})
                self.assertEqual(self.backend.sent_calls[-1]["root"], root)
                self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])

        # Self-DM (chat with oneself) follows the same thread key rule.
        self.hub.got.clear()
        self.c._on_live(message("m4", "c_me", 1, kind="dm", sender=ME, text="/agent 给自己发", root="m0"))
        got4 = self.handed()["message"]
        self.assertEqual(got4["chat_id"], "c_me")
        self.assertEqual(got4["chat_kind"], "direct")
        self.assertEqual(got4["thread"], "c_me:m0")
        self.assertNotIn("topic_id", got4)

    def test_direct_chat_custom_prefix_self_mention_new_command_and_normalized_zero_root(self):
        # Normalized DM message with root_id="0" cleans zero sentinel so thread uses msg_id.
        m_zero = normalize(
            {"msg_id": "dm1", "chat_id": "c_dm", "chat_type": 1, "position": 1, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent 零根私聊", "create_time": time.time(),
             "scope": "chat", "anchor": "", "root_id": "0", "parent_id": "0"},
            lambda *_: "",
        )
        self.c._on_live(m_zero)
        got = self.handed()["message"]
        self.assertEqual(got["thread"], "c_dm:dm1")
        self.assertEqual(got["chat_kind"], "direct")
        self.assertNotIn("topic_id", got)

        # /agent /new in a DM reply chain keeps that chain's thread so only that thread resets on the hub.
        self.hub.got.clear()
        self.c._on_live(message("dm2", "c_dm", 2, kind="dm", sender=ME, text="/agent /new", root="dm1", parent="a1"))
        got = self.handed()["message"]
        self.assertEqual((got["text"], got["thread"], got["chat_kind"]), ("/new", "c_dm:dm1", "direct"))
        self.assertNotIn("topic_id", got)

        # Self-mention in a DM follows the same thread key.
        self.hub.got.clear()
        m_at = message("dm3", "c_dm", 3, kind="dm", sender=ME, text="@Example 查一下", root="dm1")
        m_at["mentions"] = [{"id": ME, "start": 0, "end": 8, "label": "@Example"}]
        self.c._on_live(m_at)
        got = self.handed()["message"]
        self.assertEqual((got["text"], got["thread"], got["chat_kind"]), ("查一下", "c_dm:dm1", "direct"))
        self.assertNotIn("topic_id", got)

        # Custom agent_prefix in a DM follows the same thread key.
        self.c.prefix = "/ai"
        self.hub.got.clear()
        self.c._on_live(message("dm4", "c_dm", 4, kind="dm", sender=ME, text="/ai 自定义前缀私聊"))
        got = self.handed()["message"]
        self.assertEqual((got["text"], got["thread"], got["chat_kind"]), ("自定义前缀私聊", "c_dm:dm4", "direct"))
        self.assertNotIn("topic_id", got)

    def test_the_setting_off_sends_no_thread(self):
        self.c.topics = False
        # Regular group request: no thread, no topic_id, no group/topic split classification.
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/agent 新问题"))
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "g1")
        self.assertNotIn("thread", got)
        self.assertNotIn("chat_kind", got)
        self.assertNotIn("topic_id", got)

        # Topic reply when agent_group_topics=False also suppresses topic routing so it goes to the channel target.
        self.hub.got.clear()
        self.c._on_live(message("m2", "g1", 2, kind="group", sender=ME, text="/agent 话题内追问", root="m1", in_topic=True))
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "g1")
        self.assertNotIn("thread", got)
        self.assertNotIn("chat_kind", got)
        self.assertNotIn("topic_id", got)

        # Topic group root message with explicit topic_id also suppresses topic routing when topics=False.
        self.hub.got.clear()
        m_topic = message("m3", "g_topic", 3, kind="group", sender=ME, text="/agent 话题群", in_topic=True)
        m_topic["topic_id"] = "m3"
        self.c._on_live(m_topic)
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "g_topic")
        self.assertNotIn("thread", got)
        self.assertNotIn("chat_kind", got)
        self.assertNotIn("topic_id", got)

        # Direct chats (top-level, reply follow-up, and /new) also omit thread when agent_group_topics=False,
        # routing to the channel's default target while preserving chat_kind="direct".
        self.hub.got.clear()
        self.c._on_live(message("m4", "c_dm", 1, kind="dm", sender=ME, text="/agent 私聊"))
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "c_dm")
        self.assertEqual(got["chat_kind"], "direct")
        self.assertNotIn("thread", got)
        self.assertNotIn("topic_id", got)

        self.hub.got.clear()
        self.c._on_live(message("m5", "c_dm", 2, kind="dm", sender=ME, text="/agent 私聊追问", root="m4"))
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "c_dm")
        self.assertEqual(got["chat_kind"], "direct")
        self.assertNotIn("thread", got)
        self.assertNotIn("topic_id", got)

        self.hub.got.clear()
        self.c._on_live(message("m6", "c_dm", 3, kind="dm", sender=ME, text="/agent /new", root="m4"))
        got = self.handed()["message"]
        self.assertEqual((got["text"], got["chat_id"], got["chat_kind"]), ("/new", "c_dm", "direct"))
        self.assertNotIn("thread", got)
        self.assertNotIn("topic_id", got)

    def test_direct_chat_emits_direct_routing_with_thread_and_without_topic_id(self):
        self.c._on_live(message("m1", "c_dm", 1, kind="dm", sender=ME, text="/agent 私聊提问"))
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "c_dm")
        self.assertEqual(got["chat_kind"], "direct")
        self.assertNotIn("topic_id", got)
        self.assertEqual(got["thread"], "c_dm:m1")

        self.hub.got.clear()
        self.c._on_live(message("m2", "c_dm", 2, kind="dm", sender=ME, text="/agent 引用回复", root="m1"))
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "c_dm")
        self.assertEqual(got["chat_kind"], "direct")
        self.assertNotIn("topic_id", got)
        self.assertEqual(got["thread"], "c_dm:m1")

    def test_direct_chat_topic_reply_names_its_topic_and_quotes_do_not(self):
        # In a direct chat's topic: topic_id names the topic (per_chat_and_topic gives it its own conversation).
        self.c._on_live(message("m2", "c_dm", -1, kind="dm", sender=ME, text="/agent 话题里追问", root="m1", in_topic=True))
        got = self.handed()["message"]
        self.assertEqual((got["chat_id"], got["chat_kind"], got["topic_id"], got["thread"]), ("c_dm", "direct", "m1", "c_dm:m1"))

        # A main-stream quote is not a topic: it stays with the direct chat's conversation.
        self.hub.got.clear()
        self.c._on_live(message("m3", "c_dm", 3, kind="dm", sender=ME, text="/agent 引用追问", root="m1", in_topic=False))
        got = self.handed()["message"]
        self.assertEqual((got["chat_id"], got["chat_kind"]), ("c_dm", "direct"))
        self.assertNotIn("topic_id", got)

        # agent_group_topics off: no topic for a direct chat either.
        self.c.topics = False
        self.hub.got.clear()
        self.c._on_live(message("m4", "c_dm", -2, kind="dm", sender=ME, text="/agent 关掉后", root="m1", in_topic=True))
        got = self.handed()["message"]
        self.assertEqual(got["chat_kind"], "direct")
        self.assertNotIn("topic_id", got)

    def test_topic_request_context_carries_chat_ids_topic_root_and_earlier_topic_replies(self):
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.backend.members["g1"] = [{"id": "7001", "name": "小明", "real_name": "小明", "kind": "user"}]
        self.c._on_live(message("r1", "g1", 1, kind="group", sender="u_a", text="周五要发布吗"))
        self.c._on_live(message("x1", "g1", 2, kind="group", sender="u_b", text="主聊天里别的事"))
        self.c._on_live(message("t1", "g1", -1, kind="group", sender="u_b", text="还差回归测试", root="r1", in_topic=True))
        self.c._on_live(message("y1", "g2", 1, kind="group", sender="u_b", text="别的群的话题回复", root="r1", in_topic=True))
        self.c._on_live(message("t2", "g1", -1, kind="group", sender=ME, text="/agent 帮我总结这个话题", root="r1", in_topic=True))
        got = self.handed()["message"]
        self.assertEqual((got["chat_id"], got["chat_kind"], got["topic_id"]), ("g1", "topic", "r1"))
        forward = got["forward"]
        self.assertIn("项目群", forward)
        self.assertIn("chat_id=g1 chat_kind=topic", forward)
        self.assertIn("topic_id=r1", forward)
        self.assertIn("小明[成员](id=7001)", forward)
        self.assertIn("话题根消息：", forward)
        self.assertIn("周五要发布吗", forward)
        self.assertIn("还差回归测试", forward)
        self.assertNotIn("主聊天里别的事", forward)
        self.assertNotIn("别的群的话题回复", forward)
        self.assertNotIn("帮我总结这个话题", forward)

    def test_direct_chat_context_names_the_other_person_and_chat_id(self):
        self.backend.chats["c_dm"] = {"name": "小明", "last_position": 0}
        self.c._on_live(message("d1", "c_dm", 1, kind="dm", sender="u_a", text="明天开会吗"))
        self.c._on_live(message("d2", "c_dm", 2, kind="dm", sender=ME, text="/agent 帮我回一下"))
        got = self.handed()["message"]
        forward = got["forward"]
        self.assertIn("私聊对象：小明", forward)
        self.assertIn("chat_id=c_dm chat_kind=direct", forward)
        self.assertNotIn("topic_id", forward)
        self.assertIn("明天开会吗", forward)

    def test_regular_group_emits_group_routing_and_keeps_legacy_thread(self):
        self.c._on_live(message("m1", "g_reg", 1, kind="group", sender=ME, text="/agent 群里普通消息"))
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "g_reg")
        self.assertEqual(got["chat_kind"], "group")
        self.assertNotIn("topic_id", got)
        self.assertEqual(got["thread"], "g_reg:m1")

    def test_topic_reply_emits_topic_routing_and_keeps_legacy_thread(self):
        self.c._on_live(message("m2", "g_reg", 2, kind="group", sender=ME, text="/agent 话题里追问",
                                root="m1", in_topic=True))
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "g_reg")
        self.assertEqual(got["chat_kind"], "topic")
        self.assertEqual(got["topic_id"], "m1")
        self.assertEqual(got["thread"], "g_reg:m1")

    def test_topic_group_root_and_defensive_thread_id_fallback_emit_topic_routing(self):
        # Synthetic defensive fallback: pinned LarkAgentX (97ad48e) folds threadId into anchor rather than emitting
        # a top-level thread_id key, but connector/normalize still honor thread_id if a future upstream/fixture adds it.
        m_thread = message("m10", "g_reg", 10, kind="group", sender=ME, text="/agent 带 thread_id", root="m9")
        m_thread["thread_id"] = "omt_thread_1"
        self.c._on_live(m_thread)
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "g_reg")
        self.assertEqual(got["chat_kind"], "topic")
        self.assertEqual(got["topic_id"], "omt_thread_1")
        self.assertEqual(got["thread"], "g_reg:m9")

        self.hub.got.clear()
        m_topic_root = message("m20", "g_topic", 1, kind="group", sender=ME, text="/agent 话题群首条", in_topic=True)
        m_topic_root["topic_id"] = "m20"
        self.c._on_live(m_topic_root)
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "g_topic")
        self.assertEqual(got["chat_kind"], "topic")
        self.assertEqual(got["topic_id"], "m20")
        self.assertEqual(got["thread"], "g_topic:m20")

        self.hub.got.clear()
        m_zero = message("m21", "g_reg", 11, kind="group", sender=ME, text="/agent 零哨兵", root="0")
        m_zero["thread_id"] = "0"
        self.c._on_live(m_zero)
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "g_reg")
        self.assertEqual(got["chat_kind"], "group")
        self.assertNotIn("topic_id", got)
        self.assertEqual(got["thread"], "g_reg:0")

        # Synthetic defensive fallback via normalize() when scope="chat" and root_id="0" still carry a thread_id.
        self.hub.got.clear()
        m_chat_scope_thread = normalize(
            {"msg_id": "m22", "chat_id": "g_reg", "chat_type": 2, "position": 12, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent 显式话题", "create_time": time.time(),
             "scope": "chat", "root_id": "0", "thread_id": "omt_99"},
            lambda *_: "",
        )
        self.c._on_live(m_chat_scope_thread)
        got = self.handed()["message"]
        self.assertEqual(got["chat_id"], "g_reg")
        self.assertEqual(got["chat_kind"], "topic")
        self.assertEqual(got["topic_id"], "omt_99")
        self.assertEqual(got["thread"], "g_reg:m22")

    def test_self_mention_carries_structured_routing_and_legacy_thread(self):
        m = message("m3", "g1", 3, kind="group", sender=ME, text="@Example 总结", root="m1", in_topic=True)
        m["mentions"] = [{"id": ME, "start": 0, "end": 8, "label": "@Example"}]
        self.c._on_live(m)
        got = self.handed()["message"]
        self.assertEqual(got["text"], "总结")
        self.assertEqual(got["chat_id"], "g1")
        self.assertEqual(got["chat_kind"], "topic")
        self.assertEqual(got["topic_id"], "m1")
        self.assertEqual(got["thread"], "g1:m1")

    def test_self_mention_reads_a_topic_card_that_the_listener_never_saw(self):
        chat, root, topic, trigger = "101", "201", "301", "401"
        at = int(time.time()) - 5
        code = ["SELECT %d;" % i for i in range(62)]
        raw = json.dumps({"newBody": {"tag": "column", "property": {"elements": [
            {"tag": "markdown", "property": {"content": "Query result"}},
            {"tag": "code_block", "property": {"language": "sql", "contents": [
                {"contents": [{"content": line}]} for line in code
            ]}},
        ]}}})
        card = {"id": "202", "chatId": chat, "threadId": topic, "at": at - 1}
        remote = {
            "threads": {topic: {"channelId": chat, "rootMessageId": root}},
            "threadMessages": {topic: {"lastMessages": [
                card, dict(card, id="203", chatId="102"), dict(card, id="204", threadId="302"),
                dict(card, id="205", at=at + 1), dict(card, id="206", isRemoved=True),
                dict(card, id=trigger, at=at - 1), card,
            ]}},
        }
        batch = {"bizResults": {"202": {"card": {
            "bizId": "202", "hostCardId": "example-card", "content": {"card": raw},
        }}}}
        api = mock.Mock(side_effect=[remote, batch])

        def decode(row):
            normalized = {"id": row["id"], "chat": chat, "root": root, "at": row["at"],
                          "type": "CARD", "sender": "example-bot"}
            return normalized, {"cardId": "example-card"}

        self.backend.topic_cards = lambda *args: read_topic_cards(api, decode, *args)
        self.c._on_live(message(root, chat, 1, kind="group", text="Topic root", at=at - 2))
        m = message(trigger, chat, -1, kind="group", sender=ME, text="@Example 总结",
                    root=root, in_topic=True, at=at)
        m["topic_id"] = topic
        m["mentions"] = [{"id": ME, "start": 0, "end": 8, "label": "@Example"}]
        self.c._on_live(m)
        got = self.handed()["message"]
        self.assertEqual(got["text"], "总结")
        self.assertEqual(got["thread"], chat + ":" + root)
        self.assertEqual(got["forward"].count("Query result"), 1)
        self.assertIn("\n```sql\n" + "\n".join(code) + "\n```", got["forward"])
        self.assertIsNone(self.c.store.message("202"))
        self.assertEqual(api.call_args_list, [
            mock.call("thread.PullThreadsByIDsRequest", {"threadIds": [topic, root], "lastMessageCount": 40}),
            mock.call("entities.BatchPullUniversalCardsByBizRequest",
                      {"bizType": 1, "bizId": [{"bizId": "202", "hostCardId": "example-card"}]}),
        ])

    def test_self_mention_keeps_cached_topic_context_if_card_read_fails(self):
        chat, root = "101", "201"
        self.backend.topic_cards = mock.Mock(side_effect=TimeoutError)
        self.c._on_live(message(root, chat, 1, kind="group", text="Topic root"))
        self.c._on_live(message("202", chat, -1, kind="group", msg_type="CARD", text="Cached card title",
                                root=root, in_topic=True))
        m = message("203", chat, 1, kind="group", sender=ME, text="@Example 总结", root=root, in_topic=True)
        m["mentions"] = [{"id": ME, "start": 0, "end": 8, "label": "@Example"}]
        self.c._on_live(m)
        got = self.handed()["message"]
        self.assertIn("Topic root", got["forward"])
        self.assertIn("Cached card title", got["forward"])
        self.backend.topic_cards.assert_called_once()

    def test_manifest_configuration_preserves_order_defaults_and_routing_descriptions(self):
        with open(os.path.join(main.ROOT, "persona-extension.json"), encoding="utf-8") as f:
            manifest = json.load(f)
        props = manifest["configuration"]["properties"]
        self.assertEqual(
            list(props),
            [
                "region",
                "triage_rules",
                "agent_prefix",
                "agent_command_threads",
                "inbox_triage_chats",
                "inbox_exclude_chats",
                "inbox_exclude_direct_chats",
                "auto_react_enabled",
                "auto_react_emoji",
                "agent_reply_suffix",
                "agent_mention",
                "guest_dm_enabled",
                "guest_dm_allowed_senders",
                "guest_dm_allowed_chats",
                "guest_dm_mode",
                "guest_dm_project_summaries",
                "guest_dm_topic_summaries",
                "guest_dm_memory_files",
                "guest_dm_main_chat_summaries",
                "guest_dm_owner_note",
                "guest_dm_readonly_tools",
                "guest_dm_full_session",
                "guest_dm_visitor_rules",
                "guest_dm_review",
                "guest_dm_on_review_error",
                "guest_dm_review_prompt",
                "guest_dm_prompt",
                "guest_dm_hold_notice",
                "guest_dm_per_sender_hourly",
                "guest_dm_per_sender_daily",
                "guest_dm_question_max_chars",
                "guest_dm_max_answer_chars",
                "guest_dm_conversation_idle_hours",
                "agent_group_topics",
                "agent_reply_in_thread",
                "agent_quoted_reply_target",
                "command_hooks",
                "command_hook_url",
                "command_hook_targets",
                "command_hook_context",
                "command_hook_quote",
                "message_retention_days",
            ],
        )
        self.assertEqual(props["message_retention_days"]["default"], 30)
        self.assertEqual(props["region"]["default"], "feishu")
        self.assertEqual(props["triage_rules"]["default"], "")
        self.assertEqual(props["agent_prefix"]["default"], AGENT_PREFIX)
        command_threads = props["agent_command_threads"]
        self.assertEqual(command_threads["type"], "array")
        self.assertEqual(command_threads["items"]["type"], "string")
        pattern = command_threads["items"]["pattern"]
        self.assertRegex("/work", pattern)
        self.assertRegex('{"command":"/work","mode":"per_message"}', pattern)
        self.assertNotRegex("/work now", pattern)
        self.assertEqual(command_threads["maxItems"], 20)
        self.assertIs(command_threads["uniqueItems"], True)
        self.assertEqual(command_threads["default"], [])
        self.assertEqual(props["inbox_triage_chats"]["default"], [])
        self.assertEqual(props["agent_reply_suffix"]["default"], AGENT_SUFFIX)
        self.assertIs(props["agent_mention"]["default"], True)
        self.assertIs(props["agent_group_topics"]["default"], True)
        self.assertIs(props["agent_reply_in_thread"]["default"], True)
        self.assertEqual(props["agent_quoted_reply_target"]["default"], "request")
        self.assertEqual([option["const"] for option in props["agent_quoted_reply_target"]["oneOf"]], ["request", "quoted"])
        self.assertIn("agent_group_topics", props["agent_reply_in_thread"]["description"])
        self.assertIn("私聊", props["agent_group_topics"]["title"])
        self.assertIn("私聊", props["agent_group_topics"]["description"])
        self.assertIn("integrations_v2", props["agent_group_topics"]["description"])
        self.assertIn("thread_mode", props["agent_group_topics"]["description"])

    def test_initialize_and_the_manifest(self):
        got = {}

        class Recorder:
            def __init__(self, *args, **kwargs):
                got["connector"] = self

            def start(self):
                pass

        real = main.Connector
        main.Connector = Recorder
        self.addCleanup(setattr, main, "Connector", real)
        for config, want in (({}, True), ({"agent_group_topics": False}, False), ({"agent_group_topics": True}, True)):
            plugin = Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: None)
            plugin.initialize({"protocol": main.PROTOCOL, "extension": {"data_dir": self.dir.name}, "config": config})
            self.assertIs(got["connector"].topics, want, config)
        with open(os.path.join(main.ROOT, "persona-extension.json"), encoding="utf-8") as f:
            manifest = json.load(f)
        self.assertIs(manifest["configuration"]["properties"]["agent_group_topics"]["default"], True)
        self.assertIs(manifest["contributes"]["channel"][0]["capabilities"]["threads"], True)


class AgentChatMembersTest(unittest.TestCase):
    """A request carries chat_members, how many members its chat has with the user included: the hub tells a small
    group from a large one by it. A direct chat is two people without a lookup; a group's or topic group's count is
    its chat info's, looked up once per chat and kept for a while; anything not known is left out, never guessed."""
    handed = AgentTest.handed

    def setUp(self):
        AgentTest.setUp(self)
        # The sign-in's catch-up reads chat infos too: let it finish so it cannot count as a member lookup below.
        self.assertTrue(self.backend.linked_done.wait(5))
        self.c._catch_queue.join()

    def ask(self, mid, chat, position, kind="group", **kwargs):
        self.hub.got.clear()
        self.c._on_live(message(mid, chat, position, kind=kind, sender=ME, text="/agent 看看", **kwargs))
        return self.handed()["message"]

    def lookups(self, chat):
        return self.backend.chat_info_calls.count(chat)

    def test_a_group_with_a_known_count_sends_it(self):
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "members": 6}
        got = self.ask("m1", "g1", 1)
        self.assertEqual((got["chat_id"], got["chat_kind"], got["chat_members"]), ("g1", "group", 6))

    def test_a_topic_sends_its_group_s_count(self):
        self.backend.chats["t1"] = {"name": "话题群", "last_position": 0, "members": 12}
        got = self.ask("m2", "t1", 2, root="m1", in_topic=True)
        self.assertEqual((got["chat_kind"], got["topic_id"], got["chat_members"]), ("topic", "m1", 12))

    def test_a_direct_chat_is_two_without_a_lookup(self):
        with mock.patch.object(self.backend, "chat_info", side_effect=RuntimeError("no lookup expected")):
            got = self.ask("m1", "c_dm", 1, kind="dm")
        self.assertEqual((got["chat_kind"], got["chat_members"]), ("direct", 2))

    def test_an_unknown_count_is_left_out(self):
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "members": 6}
        with mock.patch.object(self.backend, "chat_info", side_effect=RuntimeError("offline")):
            got = self.ask("m1", "g1", 2)
        self.assertEqual((got["chat_id"], got["chat_kind"]), ("g1", "group"))
        self.assertNotIn("chat_members", got)
        # A failed lookup is not kept: the next request in the chat looks again and finds the count.
        self.assertEqual(self.ask("m2", "g1", 3)["chat_members"], 6)
        # Chat infos without a usable count say nothing either.
        for i, info in enumerate(({"name": "x"}, {"members": 0}, {"members": -3}, {"members": True}, {"members": "6"}, None)):
            with self.subTest(info=info):
                chat = "gx%d" % i
                self.backend.chats[chat] = info
                self.assertNotIn("chat_members", self.ask("mx%d" % i, chat, 10 + i))

    def test_a_chat_s_count_is_looked_up_once_and_kept_for_a_while(self):
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "members": 6}
        self.c._on_live(message("m0", "g1", 1, kind="group", text="早"))  # the chat is named from its chat info first
        before = self.lookups("g1")
        for i in range(3):
            self.assertEqual(self.ask("m%d" % (i + 1), "g1", i + 2)["chat_members"], 6)
        self.assertEqual(self.lookups("g1"), before + 1)
        # An unknown answer is kept the same way: one lookup for repeated requests.
        self.backend.chats["g2"] = {"name": "没有人数", "last_position": 0}
        self.c._on_live(message("n0", "g2", 1, kind="group", text="早"))
        before = self.lookups("g2")
        for i in range(2):
            self.assertNotIn("chat_members", self.ask("n%d" % (i + 1), "g2", i + 2))
        self.assertEqual(self.lookups("g2"), before + 1)
        # Once it is older than MEMBERS_CACHE_SECONDS, the next request reads the count again.
        self.backend.chats["g1"]["members"] = 7
        fetched, count = self.c._member_counts["g1"]
        self.c._member_counts["g1"] = (fetched - MEMBERS_CACHE_SECONDS - 1, count)
        before = self.lookups("g1")
        self.assertEqual(self.ask("m9", "g1", 9)["chat_members"], 7)
        self.assertEqual(self.lookups("g1"), before + 1)
        # A sign-in starts over with no counts kept.
        self.backend.linked_done.clear()
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.assertEqual(self.c._member_counts, {})


class AgentPushTest(unittest.TestCase):
    """A push (kind push, no reply_to: a background task's report, a main-chat turn, a reminder) may carry anything the
    assistant knows, so it goes only to the user's own chat with themself, marked like an answer."""
    setUp, handed, nothing_handed = AgentTest.setUp, AgentTest.handed, AgentTest.nothing_handed

    def test_a_push_goes_to_my_own_chat_once(self):
        out = self.c.channel_send({"ref": "p1", "text": "后台任务做完了", "kind": "push"})
        self.assertEqual(out, {"message_id": "m_new"})
        self.assertEqual(self.backend.sent, [("c_me", "后台任务做完了\n\n" + AGENT_SUFFIX, None)])
        self.assertEqual(self.c.channel_send({"ref": "p1", "text": "后台任务做完了", "kind": "push"}), {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent), 1)

    def test_a_push_never_goes_anywhere_else(self):
        for own in (None, "", OSError("unreachable")):
            def own_chat(own=own):
                if isinstance(own, Exception):
                    raise own
                return own
            self.backend.own_chat = own_chat
            self.c._own_chats.clear()
            with self.assertRaises(RpcError) as e:
                self.c.channel_send({"ref": "p_%r" % own, "text": "x", "kind": "push"})
            self.assertEqual(e.exception.code, "cannot_send")
        self.assertEqual(self.backend.sent, [])

    def test_every_sign_in_checks_the_own_chat_again(self):
        # Review of #843: the chat found for one sign-in is not reused after signing out and in again.
        looked = []
        self.backend.own_chat = lambda: looked.append(1) or "c_me"
        self.c.channel_send({"ref": "p1", "text": "一", "kind": "push"})
        self.c.channel_send({"ref": "p2", "text": "二", "kind": "push"})
        self.assertEqual(len(looked), 1)
        self.c.logout({})
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.c.channel_send({"ref": "p3", "text": "三", "kind": "push"})
        self.assertEqual(len(looked), 2)
        self.backend.own_chat = lambda: None  # the new sign-in's check fails: nothing goes out
        self.c.logout({})
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        with self.assertRaises(RpcError) as e:
            self.c.channel_send({"ref": "p4", "text": "四", "kind": "push"})
        self.assertEqual(e.exception.code, "cannot_send")

    def test_no_push_while_signed_out(self):
        self.c.logout({})
        with self.assertRaises(RpcError) as e:
            self.c.channel_send({"ref": "p1", "text": "x", "kind": "push"})
        self.assertEqual(e.exception.code, "cannot_send")
        self.assertEqual(self.backend.sent, [])

    def test_channel_push_blocks_missing_message_id_even_after_restart(self):
        for index, missing in enumerate((None, "", " ")):
            params = {"ref": str(index), "text": "x", "kind": "push"}
            self.backend.send_result = missing
            with self.assertRaises(RpcError):
                self.c.channel_send(params)
            self.assertTrue(self.c.store.claimed("channel:" + str(index)))
            reopened = Store(os.path.join(self.dir.name, "x.db"))
            self.addCleanup(reopened.close)
            self.assertEqual(reopened.claim_send("channel:" + str(index), account=ME, owner="retry"), (False, ""))
            self.backend.send_result = "confirmed"
            for _ in range(3):
                with self.assertRaises(RpcError):
                    self.c.channel_send(params)
        self.assertEqual(len(self.backend.sent), 3)

    def test_channel_push_retries_only_a_known_failure(self):
        params = {"ref": "p1", "text": "x", "kind": "push"}
        for failure in (RpcError("refused", "cannot_send"), SendPreparationError("no packet")):
            self.backend.send_error = failure
            with self.assertRaises(RpcError) as error:
                self.c.channel_send(params)
            self.assertEqual(error.exception.code, "cannot_send")
            self.assertFalse(self.c.store.claimed("channel:p1"))
        self.backend.send_error = None
        self.backend.send_result = "confirmed"
        for _ in range(2):
            self.assertEqual(self.c.channel_send(params), {"message_id": "confirmed"})
        self.assertEqual(len(self.backend.sent), 1)

    def test_channel_push_never_replays_an_old_accounts_ref(self):
        def push(ref):
            return self.c.channel_send({"ref": ref, "text": "private", "kind": "push"})

        push("confirmed")
        for ref, error in (("unknown", TimeoutError()), ("released", SendRejectedError())):
            self.backend.send_error = error
            with self.assertRaises(RpcError):
                push(ref)
        self.backend.send_error = None
        self.c.logout({})
        self.backend.login_finish = lambda: ({"id": "another", "name": "Other"}, {})
        self.c.login_step({"step": "scan"})
        self.backend.own_chat = lambda: "other-chat"
        for ref in ("confirmed", "unknown", "released"):
            with self.assertRaises(RpcError) as error:
                push(ref)
            self.assertEqual(error.exception.code, "cannot_send")
        push("new")
        self.assertEqual([sent[0] for sent in self.backend.sent], ["c_me", "other-chat"])

    def test_channel_push_rechecks_the_account_after_claim(self):
        claim = self.c.store.claim_send

        def rebind(*args, **kwargs):
            result = claim(*args, **kwargs)
            self.c.logout({})
            self.backend.login_finish = lambda: ({"id": "another", "name": "Other"}, {})
            self.c.login_step({"step": "scan"})
            return result

        params = {"ref": "p1", "text": "private", "kind": "push"}
        with mock.patch.object(self.c.store, "claim_send", side_effect=rebind):
            with self.assertRaises(RpcError):
                self.c.channel_send(params)
        with self.assertRaises(RpcError):
            self.c.channel_send(params)
        self.assertEqual(self.backend.sent, [])

    def test_concurrent_channel_push_and_lost_receipt_post_once(self):
        params = {"ref": "p1", "text": "private", "kind": "push"}
        entered, resume = threading.Event(), threading.Event()
        send = self.backend.send

        def lost_receipt(*args, **kwargs):
            send(*args, **kwargs)
            entered.set()
            resume.wait(5)
            raise TimeoutError("response lost")

        with mock.patch.object(self.backend, "send", side_effect=lost_receipt), ThreadPoolExecutor(1) as pool:
            worker = pool.submit(self.c.channel_send, params)
            try:
                self.assertTrue(entered.wait(3))
                with self.assertRaises(RpcError):
                    self.c.channel_send(params)
            finally:
                resume.set()
            with self.assertRaises(RpcError):
                worker.result(timeout=5)
        for _ in range(3):
            with self.assertRaises(RpcError):
                self.c.channel_send(params)
        self.assertEqual(len(self.backend.sent), 1)

    def test_legacy_send_claims_are_never_reassigned(self):
        path = os.path.join(self.dir.name, "legacy.db")
        connection = sqlite3.connect(path)
        connection.execute("CREATE TABLE sends (key TEXT PRIMARY KEY, result TEXT)")
        connection.executemany("INSERT INTO sends VALUES (?, ?)", [("channel:pending", None), ("channel:done", "id")])
        connection.commit()
        connection.close()
        migrated = Store(path)
        self.addCleanup(migrated.close)
        for key in ("channel:pending", "channel:done"):
            migrated.release_send(key)
            self.assertEqual(migrated.claim_send(key, account=ME, owner="new"), (False, None))
            self.assertTrue(migrated.claimed(key))

    def test_my_pushed_message_coming_back_is_not_a_request(self):
        self.c._on_live(message("m1", "c_me", 1, sender=ME, text="/agent 看一下\n\n" + AGENT_SUFFIX))
        self.nothing_handed()

    def test_only_a_one_person_direct_chat_counts_as_my_own(self):
        # Fails closed (review of #843): only a direct chat with memberCount 1 owned by the user counts. The user's
        # chat with themself on a real account reports type 1, memberCount 1 and ownerId the user, and no userCount.
        self.assertTrue(own_chat_ok({"type": 1, "memberCount": 1, "ownerId": ME}, ME))
        self.assertTrue(own_chat_ok({"type": "P2P", "memberCount": "1", "ownerId": ME, "userCount": 1}, ME))
        for info in (None, {}, {"type": "P2P"}, {"type": 1, "ownerId": ME}, {"type": 1, "memberCount": 1},
                     {"type": 1, "memberCount": 1, "ownerId": "u_other"}, {"type": 1, "memberCount": 2, "ownerId": ME},
                     {"type": 1, "memberCount": 0, "ownerId": ME}, {"type": 1, "memberCount": True, "ownerId": ME},
                     {"type": 1, "memberCount": "x", "ownerId": ME}, {"type": 1, "memberCount": 1, "ownerId": ME, "userCount": 2},
                     {"type": 1, "memberCount": 1, "ownerId": ME, "userCount": None},
                     {"type": 2, "memberCount": 1, "ownerId": ME}, {"type": "GROUP", "memberCount": 1, "ownerId": ME}):
            self.assertFalse(own_chat_ok(info, ME), info)
        self.assertFalse(own_chat_ok({"type": 1, "memberCount": 1, "ownerId": ""}, ""))

    def test_the_manifest_declares_push(self):
        with open(os.path.join(main.ROOT, "persona-extension.json"), encoding="utf-8") as f:
            channel = json.load(f)["contributes"]["channel"][0]
        self.assertIs(channel["capabilities"]["push"], True)


class AgentSuffixTest(unittest.TestCase):
    """The setting agent_reply_suffix: the line an answer ends with, and what marks a message as an answer."""
    setUp, handed, nothing_handed = AgentTest.setUp, AgentTest.handed, AgentTest.nothing_handed

    def use(self, suffix):
        self.c = Connector(self.backend, self.c.store, self.hub, suffix=suffix)
        self.c._ready.set()
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.addCleanup(self.c.close)

    def test_an_answer_ends_with_the_set_suffix(self):
        self.use("  🤖 由 AI 助手代答  ")
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent 总结"))
        self.handed()
        self.c.channel_send({"ref": "r1", "text": "这是总结", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(self.backend.sent, [("c1", "这是总结\n\n🤖 由 AI 助手代答", "m1")])

    def test_a_blank_suffix_keeps_the_default(self):
        for blank in ("", "   \n ", None):
            self.assertEqual(Connector(self.backend, self.c.store, self.hub, suffix=blank).suffix, AGENT_SUFFIX)

    def test_a_too_short_suffix_keeps_the_default(self):
        # "AI" would make "/agent 把这段翻译给 AI" look like an answer and be ignored.
        for short in ("AI", " AI ", "x" * (AGENT_SUFFIX_LEAST - 1)):
            self.assertEqual(Connector(self.backend, self.c.store, self.hub, suffix=short).suffix, AGENT_SUFFIX)
        self.assertEqual(Connector(self.backend, self.c.store, self.hub, suffix="AI代答").suffix, "AI代答")
        self.use("AI")
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent 把这段翻译给 AI"))
        self.assertEqual(self.handed()["message"]["text"], "把这段翻译给 AI")

    def test_a_long_suffix_is_cut_and_still_matches_its_own_answer(self):
        self.use("A" * (AGENT_SUFFIX_MOST - 1) + " tail")
        self.assertEqual(self.c.suffix, "A" * (AGENT_SUFFIX_MOST - 1))
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent 好的\n\n" + self.c.suffix + " "))
        self.nothing_handed()

    def test_my_message_ending_with_the_set_suffix_is_an_answer_not_a_request(self):
        self.use("— AI 代答")
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent 好的\n\n— AI 代答"))
        self.nothing_handed()
        with self.assertRaises(RpcError) as e:
            self.c.channel_send({"ref": "r1", "text": "x", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(e.exception.code, "cannot_send")
        self.assertEqual(self.backend.sent, [])

    def test_the_manifest_setting_matches_the_code(self):
        with open(os.path.join(main.ROOT, "persona-extension.json"), encoding="utf-8") as f:
            setting = json.load(f)["configuration"]["properties"]["agent_reply_suffix"]
        self.assertEqual(setting["default"], AGENT_SUFFIX)
        self.assertEqual(setting["maxLength"], AGENT_SUFFIX_MOST)

    def test_initialize_hands_the_setting_to_the_connector(self):
        got = {}

        class Recorder:
            def __init__(self, backend, store, hub, rules="", suffix="", prefix="", command_threads=()):
                got.update(rules=rules, suffix=suffix, prefix=prefix)

            def start(self):
                pass

        real = main.Connector
        main.Connector = Recorder
        self.addCleanup(setattr, main, "Connector", real)
        plugin = Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: None)
        plugin.initialize({"protocol": main.PROTOCOL, "extension": {"data_dir": self.dir.name},
                           "config": {"triage_rules": "规则", "agent_reply_suffix": "— AI 代答", "agent_prefix": "/ai",
                                      "inbox_triage_chats": ["g1", "g2"]}})
        self.assertEqual(got, {"rules": "规则", "suffix": "— AI 代答", "prefix": "/ai"})
        self.assertEqual(plugin.connector.inbox_triage_chats, {"g1", "g2"})


class AgentPrefixTest(unittest.TestCase):
    """The setting agent_prefix: which trigger prefix hands a message to the hub and allows channel.send."""
    setUp, handed, nothing_handed = AgentTest.setUp, AgentTest.handed, AgentTest.nothing_handed

    def use(self, prefix):
        self.c = Connector(self.backend, self.c.store, self.hub, prefix=prefix)
        self.c._ready.set()
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.addCleanup(self.c.close)

    def test_custom_prefix_triggers_and_answers(self):
        self.use("  /ai  ")
        self.assertEqual(self.c.prefix, "/ai")
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/AI：帮我看下"))
        got = self.handed()
        self.assertEqual(got["message"]["text"], "帮我看下")
        self.assertIn("/ai", got["message"]["forward"])
        out = self.c.channel_send({"ref": "r1", "text": "好的", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(out, {"message_id": "m_new"})
        self.assertEqual(self.backend.sent, [("c1", "好的\n\n" + AGENT_SUFFIX, "m1")])

    def test_custom_prefix_in_group_carries_topic_thread(self):
        self.use("/ai")
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/ai 新问题"))
        got = self.handed()["message"]
        self.assertEqual((got["text"], got["thread"]), ("新问题", "g1:m1"))

    def test_custom_prefix_triggers_in_muted_group_while_non_mention_stays_out_of_inbox(self):
        self.use("/ai")
        self.backend.chats["g1"] = {"name": "安静群", "last_position": 0, "mute": "muted"}
        self.c._on_live(message("m1", "g1", 1, kind="group", text="群里的日常消息"))
        self.assertEqual(self.c.inbox_collect({})["things"], [])
        self.assertEqual(self.c.store.chat("g1")["mute"], "muted")
        self.nothing_handed()
        self.c._on_live(message("m2", "g1", 2, kind="group", sender=ME, text="/ai 总结一下"))
        got = self.handed()["message"]
        self.assertEqual((got["text"], got["thread"]), ("总结一下", "g1:m2"))
        out = self.c.channel_send({"ref": "r_muted_ai", "text": "好的", "kind": "answer", "reply_to": "m2"})
        self.assertEqual(out, {"message_id": "m_new"})
        self.assertEqual(self.backend.sent, [("g1", "好的\n\n" + AGENT_SUFFIX, "m2")])
        self.hub.received.clear()
        self.hub.got.clear()
        self.c._on_live(message("m3", "g1", 3, kind="group", sender=ME, text="/agent 不触发"))
        self.nothing_handed()

    def test_custom_prefix_in_post_rich_text_ignores_title(self):
        self.use("/ai")
        self.c._on_live(message("m1", "c1", 1, sender=ME, msg_type="POST", text="[富文本] 示例标题\n/ai 检查"))
        self.assertEqual(self.handed()["message"]["text"], "检查")
        out = self.c.channel_send({"ref": "r1", "text": "好的", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(out, {"message_id": "m_new"})
        self.hub.received.clear()
        self.hub.got.clear()
        self.c._on_live(message("m2", "c1", 2, sender=ME, msg_type="POST", text="[富文本] 示例标题\n/agent 不触发"))
        self.nothing_handed()

    def test_custom_prefix_coexists_with_rich_text_markdown(self):
        self.use("/ai")
        rich = NormalizeTest()
        data = rich.tree(("paragraph",), {
            "paragraph": rich.node(3, children=("cmd", "bold", "space", "link")),
            "cmd": rich.node(1, "/ai 检查 "),
            "bold": rich.node(7, "重点"),
            "space": rich.node(1, " "),
            "link": rich.node(6, fields=((1, "https://example.com/docs"), (2, "文档"))),
        })
        data["title"] = "周报"
        m = normalize({
            "msg_id": "m_rich_ai", "chat_id": "c1", "chat_type": 1, "position": 1, "from_id": ME,
            "msg_type": 2, "msg_type_name": "POST", "content": "[富文本] 周报\n/ai 检查 重点",
            "content_data": data,
        }, rich.key)
        self.c._on_live(m)
        self.assertEqual(self.handed()["message"]["text"], "检查 重点 文档 https://example.com/docs")
        out = self.c.channel_send({"ref": "r_rich_ai", "text": "收到", "kind": "answer", "reply_to": "m_rich_ai"})
        self.assertEqual(out, {"message_id": "m_new"})
        page_msg = self.c.thread_page({"thread": "c1", "limit": 5})["messages"][0]
        self.assertEqual(page_msg["format"], "markdown")
        self.assertEqual(page_msg["text"], "\\[富文本\\] 周报\n\\/ai 检查 **重点** [文档](https://example.com/docs)")
        # Default /agent in a rich-text Markdown POST does not trigger when a custom prefix is set.
        self.hub.received.clear()
        self.hub.got.clear()
        other = rich.tree(("paragraph",), {
            "paragraph": rich.node(3, children=("cmd", "bold")),
            "cmd": rich.node(1, "/agent "),
            "bold": rich.node(7, "不触发"),
        })
        other["title"] = "周报"
        m2 = normalize({
            "msg_id": "m_rich_default", "chat_id": "c1", "chat_type": 1, "position": 2, "from_id": ME,
            "msg_type": 2, "msg_type_name": "POST", "content": "[富文本] 周报\n/agent 不触发",
            "content_data": other,
        }, rich.key)
        self.c._on_live(m2)
        self.nothing_handed()
        page_msg2 = self.c.thread_page({"thread": "c1", "limit": 5})["messages"][-1]
        self.assertEqual((page_msg2["format"], page_msg2["text"]), ("markdown", "\\[富文本\\] 周报\n\\/agent **不触发**"))

    def test_chinese_prefix_and_empty_request(self):
        self.use("/助手")
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/助手"))
        got = self.handed()
        self.assertIn("只发了 /助手", got["message"]["text"])

    def test_custom_prefix_does_not_match_default_or_longer_word(self):
        self.use("/ai")
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent 总结"))
        self.c._on_live(message("m2", "c1", 2, sender=ME, text="/aibot 总结"))
        self.nothing_handed()
        for mid in ("m1", "m2"):
            with self.assertRaises(RpcError) as e:
                self.c.channel_send({"ref": "r_" + mid, "text": "x", "kind": "answer", "reply_to": mid})
            self.assertEqual(e.exception.code, "cannot_send")

    def test_blank_or_invalid_prefix_keeps_default(self):
        invalid = [
            "", "   \n ", None,
            "/", "//", "//note",
            "agent", "ai", "助手",
            "/a b", "/a\tb", "/a\nb",
            "/a:b", "/a：b",
            "/a\x00b", "/a\x7fb", "/a\x80b", "/a\x9fb",
            "/" + "a" * AGENT_PREFIX_MOST,
        ]
        for bad in invalid:
            self.assertEqual(normalize_agent_prefix(bad), AGENT_PREFIX, repr(bad))
            self.assertEqual(Connector(self.backend, self.c.store, self.hub, prefix=bad).prefix, AGENT_PREFIX)
        # Every Unicode Cc control character (C0, DEL, and C1 U+0080..U+009F) is rejected.
        for cp in list(range(0x00, 0x20)) + list(range(0x7F, 0xA0)):
            self.assertEqual(normalize_agent_prefix("/a" + chr(cp) + "b"), AGENT_PREFIX, hex(cp))
        # Valid edge lengths: AGENT_PREFIX_LEAST and AGENT_PREFIX_MOST.
        shortest = "/" + "p" * (AGENT_PREFIX_LEAST - 1)
        longest = "/" + "a" * (AGENT_PREFIX_MOST - 1)
        self.assertEqual(normalize_agent_prefix(shortest), shortest)
        self.assertEqual(normalize_agent_prefix(longest), longest)

    def test_the_manifest_setting_matches_the_code(self):
        with open(os.path.join(main.ROOT, "persona-extension.json"), encoding="utf-8") as f:
            manifest = json.load(f)
        props = manifest["configuration"]["properties"]
        setting = props["agent_prefix"]
        self.assertEqual(setting["default"], AGENT_PREFIX)
        self.assertEqual(setting["maxLength"], AGENT_PREFIX_MOST)
        for label, text in (
            ("extension description", manifest["description"]),
            ("channel description", manifest["contributes"]["channel"][0]["description"]),
            ("agent_reply_suffix", props["agent_reply_suffix"]["description"]),
            ("agent_mention", props["agent_mention"]["description"]),
            ("agent_group_topics", props["agent_group_topics"]["description"]),
            ("agent_reply_in_thread", props["agent_reply_in_thread"]["description"]),
        ):
            self.assertIn("触发前缀", text, label)
            self.assertIn("默认 /agent", text, label)
        self.assertNotIn("关闭后只认 /agent", props["agent_mention"]["description"])


class AgentReplyInThreadTest(unittest.TestCase):
    """The setting agent_reply_in_thread: whether non-topic /agent answers open a thread or quote in the main chat."""
    setUp, handed, nothing_handed = AgentTest.setUp, AgentTest.handed, AgentTest.nothing_handed

    def test_default_replies_in_thread_for_non_topic_request(self):
        self.assertTrue(self.c.reply_in_thread)
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/agent 总结"))
        self.handed()
        self.c.channel_send({"ref": "r1", "text": "好的", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m1")
        self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])

    def test_main_chat_quote_of_another_senders_message_uses_the_configured_target(self):
        self.c._on_live(message("m_other", "g1", 1, kind="group", sender="u_other", text="计划周五发布"))
        # The pinned decoder labels quotes with a root as topic scope, even in the main stream.
        request = normalize(
            {"msg_id": "m_request", "chat_id": "g1", "chat_type": 2, "position": 2, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent 总结", "create_time": time.time(),
             "scope": "topic", "anchor": "m_other", "root_id": "m_other", "parent_id": "m_other"},
            lambda *_: "",
        )
        self.assertFalse(request["in_topic"])
        self.c._on_live(request)
        got = self.handed()["message"]
        self.assertEqual((got["thread"], got["chat_kind"], got["topic_id"]), ("g1:m_other", "topic", "m_other"))

        self.assertEqual(self.c.quoted_reply_target, "request")
        self.c.channel_send({"ref": "r_request", "text": "好的", "kind": "answer", "reply_to": "m_request"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m_request")
        self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])

        self.c.quoted_reply_target = "quoted"
        self.c.channel_send({"ref": "r_quoted", "text": "好的", "kind": "answer", "reply_to": "m_request"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m_other")
        self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])

    def test_disabled_quotes_in_main_chat_for_non_topic_group_and_custom_prefix_with_mentions(self):
        self.c.reply_in_thread = False
        self.c.prefix = "/ai"
        self.backend.members["g1"] = [
            {"id": "7001", "name": "小明", "real_name": "小明", "kind": "user"},
        ]
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/ai 帮我回复"))
        got = self.handed()["message"]
        # Conversation routing stays controlled by agent_group_topics, independent of agent_reply_in_thread.
        self.assertEqual(got["thread"], "g1:m1")
        self.assertEqual(got["chat_kind"], "group")

        # Plain reply (no mentions): quotes m1 in main chat without opening a thread.
        self.c.channel_send({"ref": "r_plain", "text": "收到", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(self.backend.sent_calls[-1]["chat"], "g1")
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m1")
        self.assertEqual(self.backend.sent_calls[-1]["mentions"], [])
        self.assertFalse(self.backend.sent_calls[-1]["reply_in_thread"])

        # Reply with @mentions: also quotes m1 in main chat and keeps resolved mentions.
        self.c.channel_send({"ref": "r_at", "text": "@小明 请查收", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(self.backend.sent_calls[-1]["chat"], "g1")
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m1")
        self.assertEqual(self.backend.sent_calls[-1]["mentions"], [{"id": "7001", "name": "小明"}])
        self.assertFalse(self.backend.sent_calls[-1]["reply_in_thread"])

    def test_disabled_quotes_in_dm_and_handles_zero_root_sentinel(self):
        self.c.reply_in_thread = False
        self.c._on_live(message("m1", "c_dm", 1, kind="dm", sender=ME, text="/agent 私聊问题"))
        self.handed()
        self.c.channel_send({"ref": "r_dm", "text": "好的", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m1")
        self.assertFalse(self.backend.sent_calls[-1]["reply_in_thread"])

        self.hub.got.clear()
        self.c._on_live(message("m2", "g1", 2, kind="group", sender=ME, text="/agent 零根", root="0"))
        self.handed()
        self.c.channel_send({"ref": "r_zero", "text": "好的", "kind": "answer", "reply_to": "m2"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m2")
        self.assertFalse(self.backend.sent_calls[-1]["reply_in_thread"])

    def test_existing_topics_and_topic_groups_keep_their_reply_roots(self):
        # Request inside an existing regular-group topic (scope="topic" / anchor).
        m_existing = normalize(
            {"msg_id": "m2", "chat_id": "g1", "chat_type": 2, "position": -3, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent 追问", "create_time": time.time(),
             "scope": "topic", "anchor": "m_root", "root_id": "m_root", "parent_id": "m_root"},
            lambda *_: "",
        )

        # Defensive thread_id signal on a group message.
        m_thread = normalize(
            {"msg_id": "m3", "chat_id": "g1", "chat_type": 2, "position": 3, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent 显式话题", "create_time": time.time(),
             "scope": "chat", "anchor": "", "root_id": "m_root", "thread_id": "omt_thread_1"},
            lambda *_: "",
        )

        # Topic-group root message normalized with scope="topic" has root=msg_id.
        m_topic_group = normalize(
            {"msg_id": "m30", "chat_id": "g_topic", "chat_type": 2, "position": 1, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent 话题群消息", "create_time": time.time(),
             "scope": "topic", "anchor": "m30", "root_id": ""},
            lambda *_: "",
        )

        # Topic-group root with chat_type=3 and scope="chat" fallback still counts as in_topic.
        m_topic_group_root = normalize(
            {"msg_id": "m31", "chat_id": "g_topic3", "chat_type": 3, "position": 1, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent 话题群类型3", "create_time": time.time(),
             "scope": "chat", "anchor": "", "root_id": "0"},
            lambda *_: "",
        )
        m_topic_group_followup = normalize(
            {"msg_id": "m32", "chat_id": "g_topic3", "chat_type": 3, "position": 2, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent 话题群追问", "create_time": time.time(),
             "scope": "chat", "anchor": "", "root_id": "m31", "parent_id": "m31"},
            lambda *_: "",
        )

        for incoming, root in ((m_existing, "m_root"), (m_thread, "m_root"), (m_topic_group, "m30"),
                               (m_topic_group_root, "m31"), (m_topic_group_followup, "m31")):
            mid = incoming["id"]
            self.assertTrue(incoming["in_topic"], mid)
            self.hub.got.clear()
            self.c._on_live(incoming)
            self.assertEqual(self.handed()["message"]["id"], mid)
            for threading_enabled in (False, True):
                self.c.reply_in_thread = threading_enabled
                for target in ("request", "quoted"):
                    with self.subTest(message=mid, reply_in_thread=threading_enabled, quoted_reply_target=target):
                        self.c.quoted_reply_target = target
                        self.c.channel_send({"ref": f"r_{mid}_{threading_enabled}_{target}", "text": "继续",
                                             "kind": "answer", "reply_to": mid})
                        self.assertEqual(self.backend.sent_calls[-1]["root"], root)
                        self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])

    def test_followup_inside_a_direct_chat_topic_answers_in_that_topic(self):
        # Turn 1: a top-level request in the chat with oneself opens a topic under it.
        self.c._on_live(message("dm_root", "c_me", 1, kind="dm", sender=ME, text="/agent test"))
        self.handed()
        self.c.channel_send({"ref": "r_root", "text": "收到", "kind": "answer", "reply_to": "dm_root"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "dm_root")
        self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])

        # Turn 2: a follow-up written inside that topic. Feishu gives topic replies a negative position and the topic's
        # root; the decoder leaves a direct chat without topic scope or anchor.
        self.hub.got.clear()
        followup = normalize(
            {"msg_id": "dm_followup", "chat_id": "c_me", "chat_type": 1, "position": -3, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent test2", "create_time": time.time(),
             "scope": "chat", "anchor": "", "root_id": "dm_root", "parent_id": "dm_root"},
            lambda *_: "",
        )
        self.assertTrue(followup["in_topic"])
        self.assertEqual(followup["topic_id"], "")
        self.c._on_live(followup)
        got = self.handed()["message"]
        self.assertEqual((got["id"], got["chat_kind"], got["topic_id"]), ("dm_followup", "direct", "dm_root"))
        # The answer goes under the topic's root, never under the follow-up itself (Feishu rejects a topic opened
        # under a message that is already inside one), whatever the reply settings are.
        for threading_enabled in (True, False):
            self.c.reply_in_thread = threading_enabled
            for target in ("request", "quoted"):
                with self.subTest(reply_in_thread=threading_enabled, quoted_reply_target=target):
                    self.c.quoted_reply_target = target
                    self.c.channel_send({"ref": "r_followup_%s_%s" % (threading_enabled, target), "text": "在",
                                         "kind": "answer", "reply_to": "dm_followup"})
                    self.assertEqual(self.backend.sent_calls[-1]["chat"], "c_me")
                    self.assertEqual(self.backend.sent_calls[-1]["root"], "dm_root")
                    self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])
        self.assertIn(("+", "dm_followup", "DONE"), self.backend.reactions)

    def test_a_direct_chat_main_stream_quote_is_not_a_topic_reply(self):
        quote = normalize(
            {"msg_id": "dm_quote", "chat_id": "c_me", "chat_type": 1, "position": 7, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent 引用", "create_time": time.time(),
             "scope": "chat", "anchor": "", "root_id": "dm_root", "parent_id": "dm_root"},
            lambda *_: "",
        )
        self.assertFalse(quote["in_topic"])
        self.c._on_live(quote)
        self.handed()
        self.c.channel_send({"ref": "r_quote", "text": "好的", "kind": "answer", "reply_to": "dm_quote"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "dm_quote")

    def test_followup_inside_a_topic_group_topic_answers_under_its_root(self):
        # In a topic group a reply carries a positive position and anchor == root, like a regular group's main-stream
        # quote: only the chat's mode tells them apart.
        self.backend.is_thread_chat = lambda chat: chat == "g_topic"
        for chat, msg_id in (("g_topic", "tg_reply"), ("g1", "g_quote")):
            request = normalize(
                {"msg_id": msg_id, "chat_id": chat, "chat_type": 2, "position": 12, "from_id": ME,
                 "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent 追问", "create_time": time.time(),
                 "scope": "topic", "anchor": "t_root", "root_id": "t_root", "parent_id": "t_root"},
                lambda *_: "",
            )
            self.assertFalse(request["in_topic"])
            self.hub.got.clear()
            self.c._on_live(request)
            self.handed()
        self.c.channel_send({"ref": "r_tg", "text": "在", "kind": "answer", "reply_to": "tg_reply"})
        self.assertEqual((self.backend.sent_calls[-1]["chat"], self.backend.sent_calls[-1]["root"]), ("g_topic", "t_root"))
        self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])
        # A regular group's main-stream quote keeps the configured placement (default: under the request).
        self.c.channel_send({"ref": "r_quote", "text": "在", "kind": "answer", "reply_to": "g_quote"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "g_quote")

    def test_a_stored_topic_reply_without_the_flag_still_answers_under_its_root(self):
        # Rows a version without the direct-chat rule stored: in_topic false, but the topic-reply position.
        self.c._on_live(message("dm_old", "c_me", -3, kind="dm", sender=ME, text="/agent 旧行", root="dm_root",
                                parent="dm_root", in_topic=False))
        self.handed()
        self.c.channel_send({"ref": "r_old", "text": "在", "kind": "answer", "reply_to": "dm_old"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "dm_root")
        self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])

    def test_a_failing_chat_mode_lookup_is_logged_and_keeps_the_configured_placement(self):
        logged = []
        self.hub.log = logged.append

        def broken(chat):
            raise ConnectionError("down")
        self.backend.is_thread_chat = broken
        self.c._on_live(message("g_q", "g1", 5, kind="group", sender=ME, text="/agent 引用", root="g_root",
                                parent="g_root"))
        self.handed()
        self.c.channel_send({"ref": "r_q", "text": "在", "kind": "answer", "reply_to": "g_q"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "g_q")
        self.assertIn("reading a chat's topic mode failed: ConnectionError", logged)

    def test_a_send_without_a_message_id_is_logged_not_silent(self):
        logged = []
        self.hub.log = logged.append
        self.c._on_live(message("m1", "c_me", 1, kind="dm", sender=ME, text="/agent test"))
        self.handed()
        self.backend.send_result = None
        with self.assertRaises(RpcError):
            self.c.channel_send({"ref": "r_none", "text": "答复", "kind": "answer", "reply_to": "m1"})
        self.assertEqual([x for x in logged if x.startswith("channel send failed")],
                         ["channel send failed: no message id (in a thread)"])
        # A send that raises is logged with its error type.
        logged.clear()
        self.backend.send_result = "m_new"
        self.backend.send_error = ConnectionError("gateway 502")
        with self.assertRaises(RpcError):
            self.c.channel_send({"ref": "r_raise", "text": "答复", "kind": "answer", "reply_to": "m1"})
        self.assertIn("channel send failed: ConnectionError", logged)

    def test_disabled_quoted_followup_stays_in_main_chat_and_quotes_followup(self):
        self.c.reply_in_thread = False
        # Turn 1: non-topic group request -> quoted reply in main chat, no thread opened.
        self.c._on_live(message("m1", "g1", 1, kind="group", sender=ME, text="/agent A"))
        got1 = self.handed()["message"]
        self.assertEqual(got1["thread"], "g1:m1")
        self.c.channel_send({"ref": "r1", "text": "answer A", "kind": "answer", "reply_to": "m1"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m1")
        self.assertFalse(self.backend.sent_calls[-1]["reply_in_thread"])
        # Reactions from #1534 still complete alongside quoted main-chat replies.
        self.assertIn(("+", "m1", "DONE"), self.backend.reactions)

        # Turn 2: user quotes the bot's main-chat answer (positive position, root_id="m1", parent_id="a1").
        # Conversation routing still continues g1:m1, but reply placement stays in the main chat quoting m3 (not m1).
        self.hub.got.clear()
        m3 = normalize(
            {"msg_id": "m3", "chat_id": "g1", "chat_type": 2, "position": 3, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent B", "create_time": time.time(),
             "scope": "topic", "anchor": "m1", "root_id": "m1", "parent_id": "a1"},
            lambda *_: "",
        )
        self.assertFalse(m3["in_topic"])
        self.c._on_live(m3)
        got3 = self.handed()["message"]
        self.assertEqual(got3["thread"], "g1:m1")
        self.c.channel_send({"ref": "r3", "text": "answer B", "kind": "answer", "reply_to": "m3"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m3")
        self.assertFalse(self.backend.sent_calls[-1]["reply_in_thread"])
        self.assertIn(("+", "m3", "DONE"), self.backend.reactions)

        # Direct chat quoted follow-up also stays quoted to the follow-up message while keeping thread routing.
        self.hub.got.clear()
        m4 = normalize(
            {"msg_id": "m4", "chat_id": "c_dm", "chat_type": 1, "position": 4, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent 私聊追问", "create_time": time.time(),
             "scope": "chat", "anchor": "", "root_id": "dm1", "parent_id": "dm_ans1"},
            lambda *_: "",
        )
        self.assertFalse(m4["in_topic"])
        self.c._on_live(m4)
        got4 = self.handed()["message"]
        self.assertEqual(got4["thread"], "c_dm:dm1")
        self.assertEqual(got4["chat_kind"], "direct")
        self.assertNotIn("topic_id", got4)
        self.c.channel_send({"ref": "r4", "text": "answer dm", "kind": "answer", "reply_to": "m4"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m4")
        self.assertFalse(self.backend.sent_calls[-1]["reply_in_thread"])

        # Turning agent_group_topics off omits thread in DM while keeping agent_reply_in_thread=False reply placement.
        self.c.topics = False
        self.hub.got.clear()
        m5 = normalize(
            {"msg_id": "m5", "chat_id": "c_dm", "chat_type": 1, "position": 5, "from_id": ME,
             "msg_type": 4, "msg_type_name": "TEXT", "content": "/agent 关分对话", "create_time": time.time(),
             "scope": "chat", "anchor": "", "root_id": "dm1", "parent_id": "dm_ans2"},
            lambda *_: "",
        )
        self.c._on_live(m5)
        got5 = self.handed()["message"]
        self.assertNotIn("thread", got5)
        self.assertEqual(got5["chat_kind"], "direct")
        self.c.channel_send({"ref": "r5", "text": "answer dm off", "kind": "answer", "reply_to": "m5"})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m5")
        self.assertFalse(self.backend.sent_calls[-1]["reply_in_thread"])

        self.c.quoted_reply_target = "quoted"
        for mid in ("m3", "m4", "m5"):
            with self.subTest(message=mid, quoted_reply_target="quoted", reply_in_thread=False):
                self.c.channel_send({"ref": "r_quoted_" + mid, "text": "answer", "kind": "answer", "reply_to": mid})
                self.assertEqual(self.backend.sent_calls[-1]["root"], mid)
                self.assertFalse(self.backend.sent_calls[-1]["reply_in_thread"])
        self.c.topics = True

        # Enabling replies in threads makes the display target configurable.
        self.c.reply_in_thread = True
        for target, root in (("request", "m3"), ("quoted", "m1")):
            with self.subTest(quoted_reply_target=target, reply_in_thread=True):
                self.c.quoted_reply_target = target
                self.c.channel_send({"ref": "r3_thread_" + target, "text": "answer B thread", "kind": "answer", "reply_to": "m3"})
                self.assertEqual(self.backend.sent_calls[-1]["root"], root)
                self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])

    def test_disabled_does_not_affect_larkx_send_or_push(self):
        self.c.reply_in_thread = False
        self.c.on_message(message("m1", "g1", 1, kind="group", text="普通消息"))
        self.c.actions_do({"name": "larkx_send", "request_id": "req1",
                           "args": {"chat": "g1", "text": "主动回复", "reply_to": "m1"}})
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m1")
        self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])

        self.c.channel_send({"ref": "p1", "text": "后台推送", "kind": "push"})
        self.assertIsNone(self.backend.sent_calls[-1]["root"])
        self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])

    def test_initialize_parses_agent_reply_in_thread_config(self):
        got = {}

        class Recorder:
            def __init__(self, *args, **kwargs):
                got["connector"] = self

            def start(self):
                pass

        real = main.Connector
        main.Connector = Recorder
        self.addCleanup(setattr, main, "Connector", real)
        for config, want in (
            ({}, True),
            ({"agent_reply_in_thread": False}, False),
            ({"agent_reply_in_thread": True}, True),
            ({"agent_reply_in_thread": None}, True),
        ):
            plugin = Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: None)
            plugin.initialize({"protocol": main.PROTOCOL, "extension": {"data_dir": self.dir.name}, "config": config})
            self.assertIs(got["connector"].reply_in_thread, want, config)


class AgentQuotedImageTest(unittest.TestCase):
    """Images from the request, its directly quoted message, and its topic root are forwarded in priority order."""
    setUp, handed = AgentTest.setUp, AgentTest.handed

    def record_downloads(self, payloads=None, errors=None):
        calls = []
        payloads = dict(payloads or {})
        errors = dict(errors or {})

        def download(msg_id, chat, key, most):
            calls.append((msg_id, chat, key, most))
            if key in errors:
                raise errors[key]
            return payloads.get(key, ("image/png", key.encode("utf-8")))

        self.backend.download = download
        return calls

    def decoded_images(self, received):
        return [(img["mime"], base64.b64decode(img["data"])) for img in received.get("images") or []]

    def test_reply_to_single_image_downloads_with_parent_id_and_chat(self):
        calls = self.record_downloads({"img_parent": ("image/jpeg", b"jpeg-parent")})
        self.c._on_live(message("p1", "g1", 1, kind="group", sender="u_a", msg_type="IMAGE", text="[图片]",
                                media=[{"kind": "image", "key": "img_parent"}]))
        self.c._on_live(message("m1", "g1", 2, kind="group", sender=ME, text="/agent check this screenshot",
                                root="p1", parent="p1"))
        got = self.handed()["message"]
        self.assertEqual(calls, [("p1", "g1", "img_parent", CHANNEL_IMAGE_MOST)])
        self.assertEqual(self.decoded_images(got), [("image/jpeg", b"jpeg-parent")])
        self.assertIn("[图片]", got["quote"])

    def test_reply_to_post_with_multiple_inline_images_forwards_in_order(self):
        calls = self.record_downloads({
            "img_1": ("image/png", b"one"),
            "img_2": ("image/webp", b"two"),
            "img_3": ("image/png", b"three"),
        })
        self.c._on_live(message("p_post", "g1", 1, kind="group", sender="u_a", msg_type="POST",
                                text="[富文本] Report\n[图片]\n[图片]\n[图片]",
                                media=[{"kind": "image", "key": "img_1"},
                                       {"kind": "image", "key": "img_2"},
                                       {"kind": "image", "key": "img_3"}]))
        self.c._on_live(message("m_reply", "g1", 2, kind="group", sender=ME, text="/agent summarize",
                                root="p_post", parent="p_post"))
        got = self.handed()["message"]
        self.assertEqual(calls, [
            ("p_post", "g1", "img_1", CHANNEL_IMAGE_MOST),
            ("p_post", "g1", "img_2", CHANNEL_IMAGE_MOST),
            ("p_post", "g1", "img_3", CHANNEL_IMAGE_MOST),
        ])
        self.assertEqual(self.decoded_images(got), [
            ("image/png", b"one"),
            ("image/webp", b"two"),
            ("image/png", b"three"),
        ])

    def test_custom_command_and_self_mention_forward_quoted_images(self):
        calls = self.record_downloads({"img_q": ("image/png", b"quoted-img")})
        self.c.command_threads = normalize_command_threads(["/work"], self.c.prefix)
        self.c._on_live(message("p1", "g1", 1, kind="group", sender="u_a", msg_type="IMAGE", text="[图片]",
                                media=[{"kind": "image", "key": "img_q"}]))
        self.c._on_live(message("m_cmd", "g1", 2, kind="group", sender=ME, text="/work inspect",
                                root="p1", parent="p1"))
        got_cmd = self.handed()["message"]
        self.assertEqual(self.decoded_images(got_cmd), [("image/png", b"quoted-img")])

        self.hub.got.clear()
        m_at = message("m_at", "g1", 3, kind="group", sender=ME, text="@Example inspect", root="p1", parent="p1")
        m_at["mentions"] = [{"id": ME, "start": 0, "end": 8, "label": "@Example"}]
        self.c._on_live(m_at)
        got_at = self.handed()["message"]
        self.assertEqual(self.decoded_images(got_at), [("image/png", b"quoted-img")])
        self.assertEqual(calls, [
            ("p1", "g1", "img_q", CHANNEL_IMAGE_MOST),
            ("p1", "g1", "img_q", CHANNEL_IMAGE_MOST),
        ])

    def test_topic_request_forwards_topic_root_images_without_or_with_text_quote(self):
        calls = self.record_downloads({"img_root": ("image/png", b"root-img")})
        self.c._on_live(message("r1", "g1", 1, kind="group", sender="u_a", msg_type="IMAGE", text="[图片]",
                                media=[{"kind": "image", "key": "img_root"}]))
        self.c._on_live(message("t1", "g1", -1, kind="group", sender="u_b", text="plain follow-up",
                                root="r1", in_topic=True))
        # No direct quote: topic root image is still attached.
        self.c._on_live(message("t2", "g1", -2, kind="group", sender=ME, text="/agent explain",
                                root="r1", in_topic=True))
        got1 = self.handed()["message"]
        self.assertEqual(self.decoded_images(got1), [("image/png", b"root-img")])

        # Direct quote of a text-only reply inside the same topic: topic root image is still attached.
        self.hub.got.clear()
        self.c._on_live(message("t3", "g1", -3, kind="group", sender=ME, text="/agent explain again",
                                root="r1", parent="t1", in_topic=True))
        got2 = self.handed()["message"]
        self.assertEqual(self.decoded_images(got2), [("image/png", b"root-img")])
        self.assertEqual(calls, [
            ("r1", "g1", "img_root", CHANNEL_IMAGE_MOST),
            ("r1", "g1", "img_root", CHANNEL_IMAGE_MOST),
        ])

        # Direct-chat topic reply also forwards topic root image, while a main-stream DM quote of a text reply does not.
        calls.clear()
        self.c._on_live(message("dm_r", "c_dm", 1, kind="dm", sender="u_a", msg_type="IMAGE", text="[图片]",
                                media=[{"kind": "image", "key": "img_root"}]))
        self.c._on_live(message("dm_t", "c_dm", 2, kind="dm", sender="u_a", text="plain reply", root="dm_r"))
        self.hub.got.clear()
        self.c._on_live(message("dm_in", "c_dm", -1, kind="dm", sender=ME, text="/agent in dm topic",
                                root="dm_r", parent="dm_t", in_topic=True))
        self.assertEqual(self.decoded_images(self.handed()["message"]), [("image/png", b"root-img")])
        self.assertEqual(calls, [("dm_r", "c_dm", "img_root", CHANNEL_IMAGE_MOST)])

        calls.clear()
        self.hub.got.clear()
        self.c._on_live(message("dm_main", "c_dm", 3, kind="dm", sender=ME, text="/agent main stream quote",
                                root="dm_r", parent="dm_t", in_topic=False))
        self.assertNotIn("images", self.handed()["message"])
        self.assertEqual(calls, [])

    def test_mixed_sources_follow_priority_deduplicate_and_cap_at_four(self):
        calls = self.record_downloads()
        self.c._on_live(message("r1", "g1", 1, kind="group", sender="u_a", msg_type="POST", text="[富文本] root",
                                media=[{"kind": "image", "key": "r_img1"},
                                       {"kind": "image", "key": "r_img2"},
                                       {"kind": "image", "key": "r_img3"}]))
        self.c._on_live(message("p1", "g1", -1, kind="group", sender="u_b", msg_type="POST", text="[富文本] parent",
                                root="r1", in_topic=True,
                                media=[{"kind": "image", "key": "p_img1"},
                                       {"kind": "image", "key": "p_img1"},
                                       {"kind": "image", "key": "shared_key"}]))
        self.c._on_live(message("m1", "g1", -2, kind="group", sender=ME, msg_type="POST",
                                text="[富文本] \n/agent compare", root="r1", parent="p1", in_topic=True,
                                media=[{"kind": "image", "key": "shared_key"},
                                       {"kind": "image", "key": "shared_key"}]))
        got = self.handed()["message"]
        self.assertEqual(calls, [
            ("m1", "g1", "shared_key", CHANNEL_IMAGE_MOST),
            ("p1", "g1", "p_img1", CHANNEL_IMAGE_MOST),
            ("p1", "g1", "shared_key", CHANNEL_IMAGE_MOST),
            ("r1", "g1", "r_img1", CHANNEL_IMAGE_MOST),
        ])
        self.assertEqual([data for _, data in self.decoded_images(got)],
                         [b"shared_key", b"p_img1", b"shared_key", b"r_img1"])

    def test_uncached_parent_is_backfilled_via_messages_by_ids_before_download(self):
        calls = self.record_downloads({"img_fetched": ("image/png", b"fetched-bytes")})
        fetched_calls = []

        def messages_by_ids(chat, ids):
            fetched_calls.append((chat, list(ids)))
            return [
                message("p_missing", chat, 5, kind="group", sender="u_a", msg_type="IMAGE", text="[图片]",
                        media=[{"kind": "image", "key": "img_fetched"}]),
            ]

        self.backend.messages_by_ids = messages_by_ids
        self.c._on_live(message("m_req", "g1", 6, kind="group", sender=ME, text="/agent check missing quote",
                                root="p_missing", parent="p_missing"))
        got = self.handed()["message"]
        self.assertEqual(fetched_calls, [("g1", ["p_missing"])])
        self.assertEqual(calls, [("p_missing", "g1", "img_fetched", CHANNEL_IMAGE_MOST)])
        self.assertEqual(self.decoded_images(got), [("image/png", b"fetched-bytes")])
        self.assertIn("[图片]", got["quote"])

    def test_download_errors_are_skipped_logged_sanitized_and_do_not_block_delivery(self):
        secret_key = "secret_img_key_token_123"
        logged = []
        self.hub.log = logged.append
        calls = self.record_downloads(
            payloads={"img_ok": ("image/png", b"good-bytes")},
            errors={
                secret_key: ValueError("resource https://files.example.test/secret_img_key_token_123 exceeds 3MB"),
                "img_net": OSError("network timeout for u_a"),
            },
        )
        self.c._on_live(message("p_err", "g1", 1, kind="group", sender="u_a", msg_type="POST", text="[富文本] images",
                                media=[{"kind": "image", "key": secret_key},
                                       {"kind": "image", "key": "img_ok"},
                                       {"kind": "image", "key": "img_net"}]))
        self.c._on_live(message("m_err", "g1", 2, kind="group", sender=ME, text="/agent inspect errors",
                                root="p_err", parent="p_err"))
        got = self.handed()["message"]
        self.assertEqual(got["text"], "inspect errors")
        self.assertEqual(self.decoded_images(got), [("image/png", b"good-bytes")])
        self.assertEqual(logged, [
            "downloading channel image failed: ValueError",
            "downloading channel image failed: OSError",
        ])
        for line in logged:
            self.assertNotIn(secret_key, line)
            self.assertNotIn("https://", line)
            self.assertNotIn("u_a", line)

        # Hub retry does not re-download already fetched images.
        calls.clear()
        self.hub.got.clear()
        orig_call = self.hub.call
        attempts = []

        def flaky_call(method, params):
            if method == "channel.receive":
                attempts.append(1)
                if len(attempts) == 1:
                    raise TimeoutError("transient hub timeout")
            return orig_call(method, params)

        self.c._on_live(message("p_retry", "g1", 3, kind="group", sender="u_a", msg_type="IMAGE", text="[图片]",
                                media=[{"kind": "image", "key": "img_ok"}]))
        with mock.patch.object(self.hub, "call", side_effect=flaky_call), mock.patch("larkx_persona.connector.time.sleep"):
            self.c._on_live(message("m_retry", "g1", 4, kind="group", sender=ME, text="/agent retry test",
                                    root="p_retry", parent="p_retry"))
            got_retry = self.handed()["message"]
        self.assertEqual(len(attempts), 2)
        self.assertEqual(calls, [("p_retry", "g1", "img_ok", CHANNEL_IMAGE_MOST)])
        self.assertEqual(self.decoded_images(got_retry), [("image/png", b"good-bytes")])

    def test_non_image_media_and_empty_image_keys_are_ignored(self):
        calls = self.record_downloads()
        non_images = [
            {"kind": "file", "key": "file_k", "name": "spec.pdf"},
            {"kind": "video", "key": "vid_k", "name": "clip.mp4"},
            {"kind": "voice", "key": "aud_k"},
            {"kind": "sticker", "key": "stk_k"},
            {"kind": "image", "key": ""},
            {"kind": "image"},
        ]
        self.c._on_live(message("r_non", "g1", 1, kind="group", sender="u_a", msg_type="FILE", text="[文件]",
                                media=non_images[:3]))
        self.c._on_live(message("p_non", "g1", -1, kind="group", sender="u_b", msg_type="STICKER", text="[表情]",
                                root="r_non", in_topic=True, media=non_images[3:]))
        self.c._on_live(message("m_non", "g1", -2, kind="group", sender=ME, msg_type="POST", text="[富文本] \n/agent check",
                                root="r_non", parent="p_non", in_topic=True, media=non_images))
        got = self.handed()["message"]
        self.assertEqual(calls, [])
        self.assertNotIn("images", got)

    def test_cross_chat_parent_and_root_are_never_used(self):
        calls = self.record_downloads()
        self.c._on_live(message("r_other", "g_other", 1, kind="group", sender="u_a", msg_type="IMAGE", text="secret root",
                                media=[{"kind": "image", "key": "img_other_root"}]))
        self.c._on_live(message("p_other", "g_other", 2, kind="group", sender="u_b", msg_type="IMAGE", text="secret quote",
                                media=[{"kind": "image", "key": "img_other_parent"}]))
        self.c._on_live(message("m_cross", "g1", -1, kind="group", sender=ME, text="/agent inspect",
                                root="r_other", parent="p_other", in_topic=True))
        got = self.handed()["message"]
        self.assertEqual(calls, [])
        self.assertNotIn("images", got)
        self.assertNotIn("quote", got)
        self.assertNotIn("secret root", got["forward"])
        self.assertNotIn("secret quote", got["forward"])

        # Cross-chat rows returned by messages_by_ids are also rejected.
        self.hub.got.clear()
        self.backend.messages_by_ids = lambda chat, ids: [
            message("p_leaked", "g_other", 3, kind="group", sender="u_b", msg_type="IMAGE", text="leaked",
                    media=[{"kind": "image", "key": "img_leaked"}]),
        ]
        self.c._on_live(message("m_cross2", "g1", 4, kind="group", sender=ME, text="/agent inspect leaked",
                                root="p_leaked", parent="p_leaked"))
        got2 = self.handed()["message"]
        self.assertEqual(calls, [])
        self.assertNotIn("images", got2)
        self.assertNotIn("quote", got2)


class PluginRoutingTest(unittest.TestCase):
    def test_initialize_parses_agent_quoted_reply_target(self):
        key = "agent_quoted_reply_target"
        cases = (
            ({}, "request"),
            ({key: None}, "request"),
            ({key: "request"}, "request"),
            ({key: "quoted"}, "quoted"),
            ({key: "QUOTED"}, "quoted"),
            ({key: "  Quoted\t"}, "quoted"),
            ({key: "invalid"}, "request"),
            ({key: ["quoted"]}, "request"),
        )
        with mock.patch.object(Connector, "start"):
            for config, target in cases:
                with self.subTest(config=config), tempfile.TemporaryDirectory() as data_dir:
                    plugin = Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: Backend())
                    plugin.initialize({"protocol": main.PROTOCOL, "extension": {"data_dir": data_dir}, "config": config})
                    try:
                        self.assertEqual(plugin.connector.quoted_reply_target, target)
                    finally:
                        plugin.connector.close()

    def test_channel_methods_reach_the_connector(self):
        plugin = Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: None)

        class Fake:
            methods = {}
            channel_methods = {"typing": lambda p: {"typed": True}}

        plugin.connector = Fake()
        self.assertEqual(plugin.handle("channel.typing", {"contribution": "larkx", "on": True}), {"typed": True})
        with self.assertRaises(RpcError) as e:
            plugin.handle("channel.send", {"contribution": "other"})
        self.assertEqual(e.exception.code, "unknown_method")
        with self.assertRaises(RpcError) as e:
            plugin.handle("channel.typing", {"contribution": "other"})
        self.assertEqual(e.exception.code, "no_contribution")


if __name__ == "__main__":
    unittest.main()
