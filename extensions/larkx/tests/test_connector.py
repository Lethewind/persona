"""The connector over a backend that records what it is asked: what the protocol test cannot reach (actions.do and inbox.reply
are never called there, and its fixture has no way to fail).
Run them: python3 -m unittest discover -s tests, in extensions/larkx."""
import base64
import json
import os
import re
import sqlite3
import sys
import tempfile
import threading
import time
import unittest
from datetime import datetime
from unittest import mock
from zoneinfo import ZoneInfo

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))

from larkx_persona import connector as connector_mod  # noqa: E402
from larkx_persona import main as main_mod  # noqa: E402
from larkx_persona.connector import (  # noqa: E402
    ACTIONS,
    AGENT_SUFFIX,
    ARCHIVE_IDLE_SECONDS,
    DM_UNKNOWN,
    KEEP_DAYS,
    PRUNE_SECONDS,
    TOOLS,
    Connector,
    _channel_routing,
    media_mime,
    mime_type,
    mention_request,
    normalize_retention_days,
    rfc3339,
    sniff_media_mime,
)
from larkx_persona.hooks import Hooks  # noqa: E402
from larkx_persona.real import (  # noqa: E402
    RateLimitedError,
    SendPreparationError,
    SendRejectedError,
    normalize,
)
from larkx_persona.store import Store  # noqa: E402
from larkx_persona.wire import RpcError  # noqa: E402

ME = "u_me"
_MISSING = object()


class Expired(Exception):
    pass


class HTTPReactionError(Exception):
    def __init__(self, status_code=None, status=None, code=None, response=None):
        super().__init__("reaction request failed")
        self.status_code = status_code
        self.status = status
        self.code = code
        self.response = response


class ReactionResponse:
    def __init__(self, status_code):
        self.status_code = status_code


class Backend:
    Expired = Expired

    def __init__(self):
        self.sent = []
        self.sent_calls = []
        self.send_result = "m_new"
        self.send_error = None
        self.reactions = []
        self.react_error = None
        self.owner_reacted = {}
        self.reaction_lookups = []
        self.reaction_error = None
        self.chats = {}
        self.members = {}
        self.chat_members_calls = []
        self.chat_info_calls = []
        self.pinned = []
        self.pin_calls = []
        self.pin_error = None
        self.older = {}
        self.restored = []
        self.restore_error = None
        self.poll = "waiting"
        self.finish_error = None
        self.saver = None
        self.linked_done = threading.Event()

    def prepare(self):
        pass

    def on_credentials(self, save):
        self.saver = save

    def restore(self, saved):
        self.restored.append(saved)
        if self.restore_error:
            error, self.restore_error = self.restore_error, None
            raise error
        return {"id": ME, "name": "我的账号"}

    def login_start(self):
        return "qr-new"

    def login_qr(self):
        return "qr-same"

    def login_poll(self):
        return self.poll

    def login_finish(self):
        if self.finish_error:
            raise self.finish_error
        account = getattr(self, "account", None) or {"id": ME, "name": "我的账号"}
        return dict(account), {"cookies": {"session": "s"}}

    def logout(self):
        pass

    def listen(self, on_message, on_link, stop):
        on_link("up")
        self.linked_done.set()
        stop.wait()

    def react(self, msg_id, key):
        if self.react_error:
            raise self.react_error
        self.reactions.append(("+", msg_id, key))

    def unreact(self, msg_id, key):
        self.reactions.append(("-", msg_id, key))

    def owner_reactions(self, msg_ids):
        self.reaction_lookups.append(list(msg_ids))
        if self.reaction_error:
            raise self.reaction_error
        return {i: list(self.owner_reacted.get(i, [])) for i in msg_ids}

    def send(self, chat, text, root, mentions=(), reply_in_thread=_MISSING, at_all=False):
        if self.send_error:
            raise self.send_error
        given = reply_in_thread is not _MISSING
        self.sent.append((chat, text, root) if not mentions else (chat, text, root, mentions))
        self.sent_calls.append({"chat": chat, "text": text, "root": root, "mentions": list(mentions),
                                "reply_in_thread": reply_in_thread if given else True,
                                "reply_in_thread_given": given, "at_all": at_all})
        return self.send_result

    def edit_message(self, chat, message_id, text, mentions=(), at_all=False):
        self.edits = getattr(self, "edits", [])
        self.edits.append({"chat": chat, "message_id": message_id, "text": text,
                           "mentions": list(mentions), "at_all": at_all})
        return True

    def create_chat(self, user):
        return "c_" + user

    def own_chat(self):
        return "c_me"

    def search(self, query):
        return []

    def history(self, chat, positions):
        return [self.older[p] for p in positions if p in self.older]

    def chat_info(self, chat):
        self.chat_info_calls.append(chat)
        return self.chats.get(chat, {"name": "", "last_position": 0})

    def user_name(self, user, chat):
        return {"u_a": "小明", "7001": "小明"}.get(user)

    def chat_members(self, chat, limit=100):
        self.chat_members_calls.append((chat, limit))
        return list(self.members.get(chat, []))[:limit]

    def pins(self, chat, limit):
        self.pin_calls.append(("pins", chat, limit))
        if self.pin_error:
            raise self.pin_error
        return list(self.pinned)

    def pin_add(self, chat, message_id):
        self.pin_calls.append(("pin", chat, message_id))
        if self.pin_error:
            raise self.pin_error
        return True

    def pin_remove(self, chat, message_id):
        self.pin_calls.append(("unpin", chat, message_id))
        if self.pin_error:
            raise self.pin_error
        return True

    def download(self, msg_id, chat, key, most):
        return "image/png", b"png"


class Hub:
    def __init__(self):
        self.saved = None
        self.deleted = False
        self.events = []
        self.logs = []
        self.received = []

    def call(self, method, params):
        if method == "channel.receive":
            self.received.append(params)
            return {}
        if method.endswith("load"):
            return {"data": self.saved} if self.saved else {}
        if method.endswith("save"):
            self.saved = params["data"]
        if method.endswith("delete"):
            self.deleted = True
            self.saved = None
        return {}

    def emit(self, event, params):
        self.events.append((event, params))

    def log(self, line):
        self.logs.append(line)


def message(msg_id, chat, position, sender="u_a", text="你好", kind="dm", at_me=False, msg_type="TEXT", at=None, root="", parent="", media=None, in_topic=False):
    return {"id": msg_id, "chat": chat, "chat_kind": kind, "position": position, "sender": sender, "type": msg_type, "text": text,
            "at": at or time.time() - 60 + position, "root": root, "parent": parent, "at_me": at_me, "media": media or [],
            "in_topic": in_topic}


class MediaMimeTest(unittest.TestCase):
    def test_specific_hints_win_over_generic_byte_signatures(self):
        docx = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
        self.assertEqual(media_mime("file", b"PK\x03\x04 synthetic docx", docx), docx)
        self.assertEqual(media_mime("voice", b"\x00\x00\x00\x18ftypM4A  synthetic", "audio/mp4"), "audio/mp4")
        self.assertEqual(media_mime("image", b"\x00\x00\x00\x18ftypheic synthetic", "image/heic"), "image/heic")

    def test_text_starting_with_bm_is_not_a_bmp(self):
        self.assertEqual(sniff_media_mime(b"BMW report"), "")
        self.assertEqual(media_mime("file", b"BMW report"), "application/octet-stream")
        bmp = (b"BM" + b"\x00\x00\x00\x00" + b"\x00\x00\x00\x00" + b"\x36\x00\x00\x00"
               + b"\x28\x00\x00\x00" + b"\x14\x00\x00\x00" + b"\x0a\x00\x00\x00"
               + b"\x01\x00" + b"\x18\x00" + b"\x00" * 20)
        self.assertEqual(sniff_media_mime(bmp), "image/bmp")

    def test_ftyp_brands_are_told_apart_when_no_hint_is_available(self):
        self.assertEqual(sniff_media_mime(b"\x00\x00\x00\x18ftypM4A  synthetic"), "audio/mp4")
        self.assertEqual(sniff_media_mime(b"\x00\x00\x00\x18ftypheic synthetic"), "image/heic")
        self.assertEqual(sniff_media_mime(b"\x00\x00\x00\x18ftypmp42 synthetic"), "video/mp4")
        self.assertEqual(sniff_media_mime(b"\x00\x00\x00\x18ftypqt   synthetic"), "video/quicktime")

    def test_mime_values_are_sanitized_and_parameters_are_stripped(self):
        self.assertEqual(media_mime("file", b"%PDF-1.7", "Application/PDF; charset=binary"), "application/pdf")
        self.assertEqual(mime_type("text/html\r\nX-Evil: 1"), "")
        self.assertEqual(media_mime("file", b"unknown bytes", "text/html\r\nX-Evil: 1"), "application/octet-stream")
        self.assertEqual(media_mime("file", b"\x89PNG\r\n\x1a\n...", "application/octet-stream"), "image/png")


class ConnectorTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend = Backend()
        self.hub = Hub()
        self.c = Connector(self.backend, Store(os.path.join(self.dir.name, "x.db")), self.hub)
        self.addCleanup(self.c.close)

    def test_agent_tools_are_declared_read_only_tools(self):
        with open(os.path.join(os.path.dirname(__file__), "..", "persona-extension.json"), encoding="utf-8") as f:
            manifest = json.load(f)
        names = manifest["contributes"]["connectors"][0]["agent_tools"]
        tools = {tool["name"] for tool in TOOLS}
        actions = {action["name"] for action in ACTIONS}
        self.assertTrue(names)
        self.assertEqual([name for name in names if name not in tools], [])
        self.assertEqual([name for name in names if name in actions], [])

    def sign_in(self):
        self.backend.linked_done.clear()
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.assertTrue(self.backend.linked_done.wait(5))
        self.c._catch_queue.join()
        self.addCleanup(lambda: None)

    def thing(self, thread):
        return next(t for t in self.c.inbox_collect({})["things"] if t["thread"] == thread)

    def test_a_dm_waits_until_the_user_answers(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.backend.chat_info_calls.clear()
        thing = self.thing("c1")
        self.assertEqual(thing["kind"], "dm")
        self.assertEqual(thing["title"], "小明")
        self.assertNotIn("tier", thing)
        self.assertNotIn("done", thing)
        self.assertEqual(self.backend.chat_info_calls, [])
        self.c.on_message(message("m2", "c1", 2, sender=ME, text="好"))
        self.assertEqual(self.thing("c1")["done"], "replied")

    def test_group_agent_context_includes_verified_open_chat_id(self):
        self.sign_in()
        self.backend.chats["g1"] = {
            "name": "项目群", "members": 3, "open_chat_id": "oc_group_123",
        }
        request = message("m1", "g1", 1, sender=ME, kind="group", text="/agent check")
        self.c.on_message(request)
        self.backend.chat_info_calls.clear()
        context = self.c._agent_context(request)
        self.assertIn("chat_id=g1 chat_kind=group open_chat_id=oc_group_123", context)
        self.assertEqual(self.backend.chat_info_calls, ["g1"])

    def test_message_emotions_read_only_known_chat_rows_and_match_legacy_text(self):
        def lookup(ids):
            return json.loads(self.c.tools_call({"name": "larkx_message_emotions",
                                                 "args": {"chat": "c1", "message_ids": ids}})["text"])

        with self.assertRaises(RpcError):
            lookup(["m1"])
        self.sign_in()
        for ids in ([], ["x"] * 51, [None], "m1"):
            with self.assertRaises(RpcError):
                lookup(ids)
        self.c.on_message(message("m1", "c1", 1, text="hi[表情]"))
        self.c.on_message(message("m2", "c1", 2, text="[表情:OK]"))
        self.c.on_message(message("m3", "c2", 1, text="[表情]"))
        self.backend.messages_by_ids = mock.Mock(return_value=[message("m1", "c1", 1, text="hi[表情:SMILE]")])
        self.backend.reaction_counts = mock.Mock(return_value={"m1": {"OK": 2}, "m3": {"OK": 7}})
        self.assertEqual(lookup(["m1", "m2", "m1", "m3", "missing"]),
                         {"m1": {"inline": ["SMILE"], "reactions": {"OK": 2}}, "m2": {"inline": ["OK"]}})
        self.backend.messages_by_ids.assert_called_once_with("c1", ["m1"])
        self.backend.reaction_counts.assert_called_once_with(["m1", "m2"])
        self.backend.messages_by_ids.return_value = [message("m1", "c1", 1, text="edited[表情:OK]")]
        self.backend.reaction_counts.side_effect = OSError()
        self.assertEqual(lookup(["m1"]), {})
        self.assertEqual(self.c.store.message("m1")["text"], "hi[表情]")

    def test_history_reuses_verified_positions_and_repairs_legacy_cards(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, msg_type="CARD", text='[卡片] Example {"body":'))
        self.backend.older = {1: message("m1", "c1", 1, msg_type="CARD", text="[卡片] Example\\nComplete")}
        with mock.patch.object(self.backend, "history", wraps=self.backend.history) as pull:
            self.assertIn("Complete", self.c._history("c1", None, 50)["messages"][0]["text"])
            self.assertIn("Complete", self.c._history("c1", None, 50)["messages"][0]["text"])
            self.assertEqual(pull.call_count, 1)
            self.c.on_message(message("m2", "c1", 2))
            self.c._history("c1", None, 50)
            pull.assert_called_with("c1", [2])
            self.c._account_gen += 1
            self.c._history("c1", None, 50)
            pull.assert_called_with("c1", [1, 2])

    def test_history_does_not_hold_send_lock(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        started, release = threading.Event(), threading.Event()
        def wait(chat, positions):
            started.set()
            release.wait(3)
            return []
        with mock.patch.object(self.backend, "history", wait):
            worker = threading.Thread(target=self.c.tools_call, args=({"name": "larkx_history", "args": {"chat": "c1"}},))
            worker.start()
            try:
                self.assertTrue(started.wait(2))
                self.assertTrue(self.c._session_lock.acquire(timeout=0.5))
                self.c._session_lock.release()
                self.assertFalse(self.c._history_lock.acquire(blocking=False))
            finally:
                release.set()
                worker.join(3)

    def test_history_repairs_only_calendar_placeholders_without_new_events(self):
        self.sign_in()
        for i, kind in enumerate(("GENERAL_CALENDAR", "TEXT", "GENERAL_CALENDAR"), 1):
            self.c.on_message(message(str(i), "c1", i, msg_type=kind,
                                      text="[GENERAL_CALENDAR类型消息]" if i < 3 else "original"))
        self.backend.older = {i: message(str(i), "c1", i, msg_type="GENERAL_CALENDAR", text="[日程] Team sync")
                              for i in range(1, 4)}
        for _ in range(2):
            page = self.c._history("c1", None, 50)
            self.assertEqual([m["text"] for m in page["messages"]],
                             ["[日程] Team sync", "[GENERAL_CALENDAR类型消息]", "original"])
        self.assertEqual(len(self.c.store.after(0, 10)), 3)

    def test_history_cursor_skips_gaps_without_replaying_old_events(self):
        self.sign_in()
        self.c.on_message(message("latest", "c1", 101))
        self.backend.older = {54: message("old", "c1", 54), 55: message("other", "c2", 55)}

        def page(**args):
            return json.loads(self.c.tools_call({"name": "larkx_history", "args": dict(chat="c1", **args)})["text"])

        first = page()
        self.assertEqual(first["before"], 52)
        self.assertEqual([m["id"] for m in first["messages"]], ["old"])
        self.assertEqual(page(before=52)["before"], 2)
        self.assertEqual(page(before=2)["before"], 0)
        self.assertEqual([m["id"] for m in self.c.store.after(0, 10)], ["latest"])
        self.assertIsNotNone(self.c.store.message("old"))
        self.assertIsNone(self.c.store.message("other"))
        self.assertEqual(self.c.store.prune(time.time() + 120, upto_seq=0), 1)
        self.assertIsNone(self.c.store.message("old"))
        self.assertIsNotNone(self.c.store.message("latest"))
        for invalid in (0, 103, "1", True):
            with self.assertRaises(RpcError):
                page(before=invalid)

    def test_read_receipt_uses_stored_position_and_explicit_action_only(self):
        calls = []
        self.backend.mark_read = lambda *args: calls.append(args) or True
        self.sign_in()
        self.c.on_message(message("m1", "c1", 7))
        self.c.on_message(message("m2", "c1", 8))
        args = {"chat": "c1", "message_id": "m1", "position": 999}
        request = {"name": "larkx_mark_read", "args": args, "request_id": "read1"}
        for mid, options in (("own", {"sender": ME}), ("system", {"msg_type": "SYSTEM"}),
                             ("reply", {"in_topic": True}), ("unpositioned", {"position": 0})):
            self.c.on_message(message(mid, "c1", **{"position": 9, **options}))
            with self.assertRaises(RpcError):
                self.c.actions_do(dict(request, args=dict(args, message_id=mid)))
        with self.assertRaises(RpcError):
            self.c.actions_do(dict(request, request_id=""))
        for invalid in ({"chat": "c2"}, {"message_id": "unknown"}):
            with self.assertRaises(RpcError):
                self.c.actions_do(dict(request, args=dict(args, **invalid)))
        self.assertIn("已读", self.c.actions_describe(request)["summary"])
        self.assertEqual(calls, [])
        self.assertEqual(self.c.actions_do(request), self.c.actions_do(request))
        self.assertEqual(calls, [("c1", 7, ["m1"])])
        self.backend.mark_read = lambda *args: False
        with self.assertRaises(RpcError):
            self.c.actions_do(dict(request, request_id="read2"))

    def test_react_requires_chat_and_confirmation_and_verifies_the_result(self):
        args = {"chat": "c1", "message_id": "m1", "key": "OK", "active": True}
        p = {"name": "larkx_react", "args": args, "request_id": "r1"}
        with self.assertRaises(RpcError):
            self.c.actions_do(p)
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        for invalid in ({"chat": "c2"}, {"active": 1}, {"key": "bad key"}, {"message_id": "m2"}):
            with self.assertRaises(RpcError):
                self.c.actions_do(dict(p, args=dict(args, **invalid)))
        self.assertIn("OK", self.c.actions_describe(p)["summary"])
        self.assertEqual(self.backend.reactions, [])
        self.backend.owner_reacted["m1"] = ["OK"]
        self.assertEqual(self.c.actions_do(p), self.c.actions_do(p))
        self.backend.owner_reacted.clear()
        self.c.actions_do(dict(p, args=dict(args, active=False), request_id="r2"))
        self.assertEqual(self.backend.reactions, [("+", "m1", "OK"), ("-", "m1", "OK")])
        with self.assertRaises(RpcError):
            self.c.actions_do(dict(p, request_id="r3"))

    def seed_forward(self):
        self.sign_in()
        for cid, name in (("g1", "源群"), ("g2", "目标群"), ("g3", "另一个群"),
                          ("g4", "拒收群"), ("g5", "无法转发群")):
            self.backend.chats[cid] = {"name": name, "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group", sender="u_a", text="周五发布"))
        for index, extra in enumerate(({"type": "SYSTEM", "text": "系统消息"},
                                       {"text": "撤回的消息", "recalled": True},
                                       {"text": "删除的消息", "deleted": True}), start=2):
            bad = message("m_bad%d" % index, "g1", index, kind="group")
            bad.update(extra)
            self.c.on_message(bad)
        for cid in ("g2", "g3", "g4", "g5"):
            self.c.on_message(message("seed_" + cid, cid, 1, kind="group", sender="u_b", text="旧消息"))

    def test_forward_describe_shows_source_and_targets_and_validates(self):
        self.seed_forward()
        args = {"chat": "g1", "message_id": "m1", "to": ["g2", "g3"]}
        out = self.c.actions_describe({"name": "larkx_forward", "args": args})
        self.assertEqual(out["action"]["name"], "larkx_forward")
        self.assertIn("目标群", out["action"]["visible"])
        self.assertIn("另一个群", out["action"]["visible"])
        self.assertIn("源群", out["summary"])
        self.assertIn("小明", out["summary"])
        self.assertIn("周五发布", out["summary"])
        self.assertIn("目标群", out["summary"])
        self.assertIn("g2", out["summary"])
        self.assertIn("另一个群", out["summary"])
        self.assertIn("g3", out["summary"])
        preview = out["preview"]
        self.assertEqual(preview["channel"], "larkx_forward")
        self.assertEqual(preview["operation"], "forward")
        self.assertEqual(preview["body"], "周五发布")
        self.assertEqual(preview["sender_identity"], "user")
        self.assertEqual(preview["target_id"], "g2,g3")
        self.assertFalse(preview["truncated"])
        for invalid in (
            {"chat": "g2", "message_id": "m1", "to": ["g2"]},
            {"chat": "g1", "message_id": "missing", "to": ["g2"]},
            {"chat": "g1", "message_id": "m_bad2", "to": ["g2"]},
            {"chat": "g1", "message_id": "m_bad3", "to": ["g2"]},
            {"chat": "g1", "message_id": "m_bad4", "to": ["g2"]},
            {"chat": "g1", "message_id": "m1", "to": []},
            {"chat": "g1", "message_id": "m1", "to": ["g2", "g3", "g4", "g5", "g2", "g3"]},
            {"chat": "g1", "message_id": "m1", "to": ["g2", "g2"]},
            {"chat": "g1", "message_id": "m1", "to": ["unknown"]},
            {"chat": "g1", "message_id": "m1", "to": [""]},
            {"chat": "g1", "message_id": "m1", "to": "g2"},
        ):
            with self.subTest(invalid=invalid), self.assertRaises(RpcError) as e:
                self.c.actions_describe({"name": "larkx_forward", "args": invalid})
            self.assertEqual(e.exception.code, "invalid_params")
        self.assertEqual(self.c.actions_list({})["tools"][-1]["name"], "larkx_forward")

    def test_forward_happy_path_calls_backend_once_and_returns_message_ref(self):
        self.seed_forward()
        calls = []

        def forward(message_id, target_chat_id, *, thread_id=None, cid=None):
            calls.append((message_id, target_chat_id, thread_id, cid))
            return {"message_id": "n_" + target_chat_id, "status": 0}

        self.backend.forward_message = forward
        p = {"name": "larkx_forward", "request_id": "fwd1",
             "args": {"chat": "g1", "message_id": "m1", "to": ["g2"]}}
        first = self.c.actions_do(p)
        again = self.c.actions_do(p)
        self.assertEqual(first, again)
        self.assertEqual(calls, [("m1", "g2", None, calls[0][3])])
        self.assertRegex(calls[0][3], r"^[A-Za-z0-9]{10}$")
        self.assertEqual(first["message_ref"], "n_g2")
        self.assertIn("已转发到『目标群』（g2）", first["text"])
        self.assertIn("n_g2", first["text"])
        # The echoed copy is recognized by its returned id; a later genuine message is not suppressed.
        self.assertTrue(self.c._is_outgoing(message("n_g2", "g2", 5, kind="group", sender=ME, text="周五发布")))
        self.assertFalse(self.c._is_outgoing(message("n_other", "g2", 6, kind="group", sender=ME, text="周五发布")))

    def test_forward_multiple_targets_omits_message_ref_and_suppresses_echo_by_text_without_id(self):
        self.seed_forward()
        calls = []

        def forward(message_id, target_chat_id, *, thread_id=None, cid=None):
            calls.append((message_id, target_chat_id, cid))
            return {"message_id": "", "status": 0}

        self.backend.forward_message = forward
        res = self.c.actions_do({"name": "larkx_forward", "request_id": "fwd2",
                                 "args": {"chat": "g1", "message_id": "m1", "to": ["g2", "g3"]}})
        self.assertNotIn("message_ref", res)
        self.assertEqual(len(calls), 2)
        self.assertIn("目标群", res["text"])
        self.assertIn("另一个群", res["text"])
        self.assertIn("飞书未返回新消息 id", res["text"])
        self.assertTrue(self.c._is_outgoing(message("echo2", "g2", 5, kind="group", sender=ME, text="周五发布")))
        self.assertTrue(self.c.store.sent_message("echo2", ME))
        self.assertTrue(self.c._is_outgoing(message("echo3", "g3", 6, kind="group", sender=ME, text="周五发布")))
        self.assertFalse(self.c._is_outgoing(message("real", "g2", 7, kind="group", sender=ME, text="周五发布")))

    def test_forward_partial_failure_reports_each_target_and_never_retries_uncertain(self):
        self.seed_forward()
        calls = []

        def forward(message_id, target_chat_id, *, thread_id=None, cid=None):
            calls.append(target_chat_id)
            if target_chat_id == "g2":
                return {"message_id": "n_g2", "status": 0}
            if target_chat_id == "g3":
                raise SendRejectedError(code=230001, message="not allowed")
            if target_chat_id == "g4":
                raise TimeoutError("gateway")
            raise SendPreparationError("target_chat_id must be a non-empty numeric string")

        self.backend.forward_message = forward
        p = {"name": "larkx_forward", "request_id": "fwd3",
             "args": {"chat": "g1", "message_id": "m1", "to": ["g2", "g3", "g4", "g5"]}}
        first = self.c.actions_do(p)
        again = self.c.actions_do(p)
        self.assertEqual(first, again)
        self.assertEqual(calls, ["g2", "g3", "g4", "g5"])
        self.assertIn("已转发到『目标群』（g2），新消息（n_g2）", first["text"])
        self.assertIn("『另一个群』（g3）飞书拒收（code=230001，not allowed），没有转发", first["text"])
        self.assertIn("『无法转发群』（g5）无法转发（target_chat_id must be a non-empty numeric string），没有转发", first["text"])
        self.assertIn("『拒收群』（g4）结果不确定，可能已经转发，不要重试，请先到飞书里确认", first["text"])
        self.assertNotIn("message_ref", first)
        # The uncertain target's echo is still suppressed by chat and text; certain rejections are not.
        self.assertTrue(self.c._is_outgoing(message("uncertain_echo", "g4", 9, kind="group", sender=ME, text="周五发布")))
        self.assertFalse(self.c._is_outgoing(message("other_echo", "g5", 10, kind="group", sender=ME, text="周五发布")))

    def test_forward_all_targets_rejected_releases_claim_for_retry(self):
        self.seed_forward()
        self.backend.forward_message = mock.Mock(side_effect=SendRejectedError(code=230001, message="nope"))
        p = {"name": "larkx_forward", "request_id": "fwd_rej",
             "args": {"chat": "g1", "message_id": "m1", "to": ["g2"]}}
        with self.assertRaises(RpcError) as e:
            self.c.actions_do(p)
        self.assertIn("飞书拒收", e.exception.message)
        self.assertIn("没有转发", e.exception.message)
        self.assertFalse(self.c.store.claimed("action:fwd_rej"))
        self.backend.forward_message = mock.Mock(return_value={"message_id": "n_ok", "status": 0})
        self.assertEqual(self.c.actions_do(p)["message_ref"], "n_ok")

    def test_forwarded_echo_never_dispatches_agent_when_hooks_are_enabled_without_reply(self):
        self.seed_forward()
        fetched = []

        def fetch(*args, **kwargs):
            fetched.append(args)
            return 200, "application/json", b"{}"

        self.c.hooks = Hooks(targets=['{"command":"/todo","url":"http://127.0.0.1:8080/hook"}'], fetch=fetch)
        self.assertFalse(self.c.hooks.replies)
        self.c.on_message(message("m_src", "g1", 5, kind="group", sender="u_a", text="/agent do something"))
        self.backend.forward_message = mock.Mock(return_value={"message_id": "n_g2", "status": 0})
        self.c.actions_do({"name": "larkx_forward", "request_id": "fwd_hook",
                           "args": {"chat": "g1", "message_id": "m_src", "to": ["g2"]}})
        with mock.patch.object(self.c.hooks, "dispatch") as dispatch:
            echo = message("n_g2", "g2", 2, kind="group", sender=ME, text="/agent do something")
            self.c._on_live(echo)
            time.sleep(0.1)
            self.assertEqual(self.hub.received, [])
            self.assertEqual(fetched, [])
            dispatch.assert_not_called()
        self.assertTrue(self.c._is_outgoing(echo))
        self.assertTrue(self.c._is_outgoing(echo))

    def test_consumed_forward_echo_never_counts_as_guest_human_reply_with_hooks_and_no_routes(self):
        self.seed_forward()
        self.c.hooks = Hooks(targets=['{"command":"/todo","url":"http://127.0.0.1:8080/hook"}'])
        self.c.on_message(message("m_src", "g1", 5, kind="group", sender="u_a", text="/agent do something"))
        self.backend.forward_message = mock.Mock(return_value={"message_id": "n_g2", "status": 0})
        self.c.actions_do({"name": "larkx_forward", "request_id": "fwd_guest",
                           "args": {"chat": "g1", "message_id": "m_src", "to": ["g2"]}})
        self.c.on_message(message("n_g2", "g2", 20, kind="group", sender=ME,
                                  text="/agent do something", root="q_root", parent="q_root"))
        request = message("req_guest", "g2", 19, kind="dm", sender="u_guest", text="/agent q",
                          root="q_root", parent="q_root")
        self.assertFalse(self.c._guest_human_reply_exists(request, "q_root", ME))
        self.assertFalse(self.c._guest_human_reply_exists(request, "q_root", ME))

    def test_forward_replay_keeps_original_message_ref_when_request_id_is_reused_with_other_targets(self):
        self.seed_forward()
        calls = []

        def forward(message_id, target_chat_id, *, thread_id=None, cid=None):
            calls.append(target_chat_id)
            return {"message_id": "n_" + target_chat_id, "status": 0}

        self.backend.forward_message = forward
        multi = self.c.actions_do({"name": "larkx_forward", "request_id": "fwd_reuse_multi",
                                   "args": {"chat": "g1", "message_id": "m1", "to": ["g2", "g3"]}})
        self.assertNotIn("message_ref", multi)
        replay_single = self.c.actions_do({"name": "larkx_forward", "request_id": "fwd_reuse_multi",
                                           "args": {"chat": "g1", "message_id": "m1", "to": ["g2"]}})
        self.assertEqual(replay_single, multi)
        self.assertNotIn("message_ref", replay_single)
        single = self.c.actions_do({"name": "larkx_forward", "request_id": "fwd_reuse_single",
                                    "args": {"chat": "g1", "message_id": "m1", "to": ["g2"]}})
        self.assertEqual(single["message_ref"], "n_g2")
        replay_multi = self.c.actions_do({"name": "larkx_forward", "request_id": "fwd_reuse_single",
                                          "args": {"chat": "g1", "message_id": "m1", "to": ["g2", "g3"]}})
        self.assertEqual(replay_multi, single)
        self.assertEqual(replay_multi["message_ref"], "n_g2")
        self.assertEqual(calls, ["g2", "g3", "g2"])
    def test_pinned_tool_lists_newest_first_with_local_fallbacks_and_limit(self):
        tools = {t["name"]: t for t in self.c.tools_list({})["tools"]}
        schema = tools["larkx_pinned"]["input_schema"]
        self.assertEqual(schema["required"], ["chat"])
        self.assertEqual((schema["properties"]["limit"]["minimum"], schema["properties"]["limit"]["maximum"]), (1, 100))
        with self.assertRaises(RpcError):
            self.c.tools_call({"name": "larkx_pinned", "args": {"chat": "c1"}})
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, sender="u_a", text="旧消息", at=1700000150))
        self.backend.pinned = [
            {"pin_id": "1", "message_id": "m1", "sender": "u_a", "sender_name": "", "text": "", "create_time": 1700000150},
            {"pin_id": "2", "message_id": "m2", "sender": ME, "sender_name": "我", "text": "最新置顶", "create_time": 1700000100, "mine": True},
            {"pin_id": "3", "message_id": "m3", "sender": "u_b", "sender_name": "", "text": "没有本地记录", "create_time": 1700000050},
            {"pin_id": "4", "message_id": "m4", "sender": "u_other", "sender_name": "小红", "text": "其他会话", "create_time": 1700000200},
        ]
        text = self.c.tools_call({"name": "larkx_pinned", "args": {"chat": "c1"}})["text"]
        lines = text.splitlines()
        self.assertEqual(len(lines), 4)
        self.assertEqual([line.split("]")[0] for line in lines], ["[id=m4", "[id=m1", "[id=m2", "[id=m3"])
        self.assertEqual(lines[0], "[id=m4] 小红（%s）：其他会话" % connector_mod.local_time(1700000200))
        self.assertEqual(lines[1], "[id=m1] 小明（%s）：旧消息" % connector_mod.local_time(1700000150))
        self.assertEqual(lines[2], "[id=m2] 我（%s）：最新置顶" % connector_mod.local_time(1700000100))
        self.assertEqual(lines[3], "[id=m3] 飞书用户（%s）：没有本地记录" % connector_mod.local_time(1700000050))
        self.assertEqual(self.backend.pin_calls[-1], ("pins", "c1", 20))

        limited = self.c.tools_call({"name": "larkx_pinned", "args": {"chat": "c1", "limit": 2}})["text"].splitlines()
        self.assertEqual([line.split("]")[0] for line in limited], ["[id=m4", "[id=m1"])
        self.c.tools_call({"name": "larkx_pinned", "args": {"chat": "c1", "limit": 500}})
        self.assertEqual(self.backend.pin_calls[-1], ("pins", "c1", 100))

        self.backend.pinned = []
        self.assertEqual(self.c.tools_call({"name": "larkx_pinned", "args": {"chat": "c1"}})["text"], "这个会话还没有置顶消息。")
        self.backend.pin_error = RuntimeError("upstream failed")
        with self.assertRaises(RpcError):
            self.c.tools_call({"name": "larkx_pinned", "args": {"chat": "c1"}})

    def test_pin_and_unpin_actions_validate_describe_and_are_idempotent(self):
        args = {"chat": "c1", "message_id": "m1"}
        pin = {"name": "larkx_pin", "args": args, "request_id": "pin1"}
        with self.assertRaises(RpcError):
            self.c.actions_do(pin)
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, sender="u_a", text="周五开会吗", kind="group"))
        self.c.on_message(message("m2", "c2", 1, sender="u_a", text="别的会话"))
        self.c.on_message(message("m_sys", "c1", 2, msg_type="SYSTEM", text="加入了会话", kind="group"))
        recalled = message("m_rec", "c1", 3, text="已撤回", kind="group")
        recalled["recalled"] = True
        self.c.on_message(recalled)
        deleted = message("m_del", "c1", 4, text="已删除", kind="group")
        deleted["deleted"] = True
        self.c.on_message(deleted)
        self.c.store.name_chat("c1", "项目群")

        actions = {a["name"]: a for a in self.c.actions_list({})["tools"]}
        for name in ("larkx_pin", "larkx_unpin"):
            self.assertEqual(actions[name]["input_schema"]["required"], ["chat", "message_id"])

        card = self.c.actions_describe(pin)
        self.assertEqual(card["action"], {"name": "larkx_pin", "visible": "项目群"})
        self.assertIn("项目群", card["summary"])
        self.assertIn("周五开会吗", card["summary"])
        self.assertIn("置顶", card["summary"])
        unpin = {"name": "larkx_unpin", "args": args, "request_id": "unpin1"}
        unpin_card = self.c.actions_describe(unpin)
        self.assertEqual(unpin_card["action"], {"name": "larkx_unpin", "visible": "项目群"})
        self.assertIn("取消置顶", unpin_card["summary"])
        self.assertEqual(self.backend.pin_calls, [])

        for bad in ({"chat": "c2"}, {"message_id": "missing"}, {"chat": "c2", "message_id": "m1"},
                    {"message_id": "m_sys"}, {"message_id": "m_rec"}, {"message_id": "m_del"}):
            with self.subTest(bad=bad):
                with self.assertRaises(RpcError):
                    self.c.actions_describe(dict(pin, args=dict(args, **bad)))
                with self.assertRaises(RpcError):
                    self.c.actions_do(dict(pin, args=dict(args, **bad)))
        with self.assertRaises(RpcError):
            self.c.actions_do(dict(pin, request_id=""))
        self.assertEqual(self.backend.pin_calls, [])

        res = self.c.actions_do(pin)
        self.assertEqual(res, {"text": "已置顶（m1）。"})
        self.assertEqual(self.backend.pin_calls, [("pin", "c1", "m1")])
        self.assertEqual(self.c.actions_do(pin), res)
        self.assertEqual(self.backend.pin_calls, [("pin", "c1", "m1")])

        res = self.c.actions_do(unpin)
        self.assertEqual(res, {"text": "已取消置顶（m1）。"})
        self.assertEqual(self.backend.pin_calls, [("pin", "c1", "m1"), ("unpin", "c1", "m1")])
        self.assertEqual(self.c.actions_do(unpin), res)
        self.assertEqual(len(self.backend.pin_calls), 2)

    def test_pin_releases_claim_on_refusal_and_keeps_it_when_uncertain(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, sender="u_a", text="周五开会吗"))
        pin = {"name": "larkx_pin", "args": {"chat": "c1", "message_id": "m1"}, "request_id": "pin_retry"}
        self.backend.pin_error = SendRejectedError(status=400)
        with self.assertRaises(RpcError):
            self.c.actions_do(pin)
        self.backend.pin_error = None
        self.assertEqual(self.c.actions_do(pin), {"text": "已置顶（m1）。"})
        self.assertEqual(self.backend.pin_calls, [("pin", "c1", "m1"), ("pin", "c1", "m1")])

        uncertain = dict(pin, request_id="pin_uncertain")
        self.backend.pin_error = RuntimeError("request outcome unknown")
        with self.assertRaises(RpcError):
            self.c.actions_do(uncertain)
        self.backend.pin_error = None
        with self.assertRaises(RpcError):
            self.c.actions_do(uncertain)
        self.assertEqual(len(self.backend.pin_calls), 3)

    def test_pin_rate_limit_and_lookup_failure_release_the_claim(self):
        from larkx_persona.real import PinPreparationError, RateLimitedError

        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, sender="u_a", text="周五开会吗"))
        pin = {"name": "larkx_pin", "args": {"chat": "c1", "message_id": "m1"}, "request_id": "pin_limited"}
        self.backend.pin_error = RateLimitedError("rate limited", 2000)
        with self.assertRaises(RpcError) as raised:
            self.c.actions_do(pin)
        self.assertEqual(raised.exception.code, "rate_limited")
        self.backend.pin_error = None
        self.assertEqual(self.c.actions_do(pin), {"text": "已置顶（m1）。"})

        unpin = {"name": "larkx_unpin", "args": {"chat": "c1", "message_id": "m1"}, "request_id": "unpin_lookup"}
        self.backend.pin_error = PinPreparationError("could not read the message's pin")
        with self.assertRaises(RpcError) as raised:
            self.c.actions_do(unpin)
        self.assertNotIn("不确定", raised.exception.message)
        self.backend.pin_error = None
        self.assertEqual(self.c.actions_do(unpin), {"text": "已取消置顶（m1）。"})
        self.assertEqual(self.backend.pin_calls,
                         [("pin", "c1", "m1"), ("pin", "c1", "m1"), ("unpin", "c1", "m1"), ("unpin", "c1", "m1")])

    def test_my_reaction_on_the_last_message_is_reported_as_evidence(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="收到请回复"))
        self.backend.owner_reacted["m1"] = ["OK"]
        thing = self.thing("c1")
        self.assertNotIn("done", thing)
        self.assertEqual(thing["owner_response"],
                         {"kind": "reaction", "reaction": "OK", "on": "m1", "position": "reaction:m1:OK"})
        self.assertEqual(self.backend.reaction_lookups, [["m1"]])

    def test_reactions_are_cached_and_read_again_once_stale(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.thing("c1")
        self.thing("c1")
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.backend.owner_reacted["m1"] = ["THUMBSUP"]
        later = time.time() + 1000
        with mock.patch("larkx_persona.connector.time.time", return_value=later):
            thing = self.thing("c1")
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertEqual(thing["owner_response"]["reaction"], "THUMBSUP")

    def test_no_reaction_of_mine_means_no_evidence(self):
        self.sign_in()
        # Other people's and cancelled reactions never reach owner_reactions: the backend lists only the user's own.
        self.c.on_message(message("m1", "c1", 1))
        self.assertNotIn("owner_response", self.thing("c1"))

    def test_a_reaction_on_an_answered_message_does_not_count(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="问题一"))
        self.c.on_message(message("m2", "c1", 2, sender=ME, text="答一"))
        self.c.on_message(message("m3", "c1", 3, text="问题二"))
        self.backend.owner_reacted["m1"] = ["OK"]
        thing = self.thing("c1")
        self.assertNotIn("owner_response", thing)
        self.assertEqual(self.backend.reaction_lookups, [["m3"]])

    def test_a_new_message_after_my_reaction_moves_the_thread_on(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="看一下"))
        self.backend.owner_reacted["m1"] = ["OK"]
        self.assertEqual(self.thing("c1")["owner_response"]["on"], "m1")
        self.c.on_message(message("m2", "c1", 2, text="还有这个"))
        thing = self.thing("c1")
        self.assertEqual(thing["last"], "2")
        # The reaction is still the user's newest answer to the conversation, on an older unanswered message.
        self.assertEqual(thing["owner_response"]["position"], "reaction:m1:OK")
        self.backend.owner_reacted["m2"] = ["DONE"]
        with mock.patch("larkx_persona.connector.time.time", return_value=time.time() + 1000):
            self.assertEqual(self.thing("c1")["owner_response"]["on"], "m2")

    def test_a_failed_reaction_read_changes_nothing(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.backend.reaction_error = RuntimeError("gateway")
        thing = self.thing("c1")
        self.assertNotIn("owner_response", thing)
        self.assertNotIn("done", thing)
        self.backend.reaction_error = None
        self.backend.owner_reacted["m1"] = ["OK"]
        self.assertEqual(self.thing("c1")["owner_response"]["on"], "m1")

    def test_recoverable_reaction_failures_back_off_with_a_cap(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.backend.reaction_error = HTTPReactionError(status_code=503)
        start = time.time()
        for offset in (0, 30, 90, 210, 510):
            with mock.patch("larkx_persona.connector.time.time", return_value=start + offset):
                self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 5)
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 809):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 5)
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 810):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 6)
        self.assertIn("status=503 category=recoverable error=HTTPReactionError retry_in=30s", self.hub.logs[0])
        self.assertIn("retry_in=300s suppressed=3", self.hub.logs[1])

    def test_429_and_network_reaction_failures_are_recoverable(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        start = time.time()
        self.backend.reaction_error = HTTPReactionError(status=429)
        with mock.patch("larkx_persona.connector.time.time", return_value=start):
            self.c.inbox_collect({})
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 29):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertIn("status=429 category=recoverable", self.hub.logs[0])
        # A timeout or subclassed connection error without HTTP status also backs off as recoverable.
        self.backend.reaction_error = TimeoutError("timed out")
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 30):
            self.c.inbox_collect({})
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 59):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertIn("status=unknown category=recoverable error=TimeoutError retry_in=30s", self.hub.logs[-1])

    def test_auth_reaction_failures_pause_until_login_changes(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        start = time.time()
        self.backend.reaction_error = HTTPReactionError(code=401)
        with mock.patch("larkx_persona.connector.time.time", return_value=start):
            self.c.inbox_collect({})
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 1799):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.c.logout({})
        self.backend.reaction_error = HTTPReactionError(response=ReactionResponse(403))
        self.sign_in()
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 1):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertIn("status=401 category=auth", self.hub.logs[0])
        self.assertIn("retry_in=1800s", self.hub.logs[0])
        self.assertIn("status=403 category=auth", self.hub.logs[1])
        # Refreshing credentials clears the cooldown without requiring a full logout/login cycle.
        self.c._save_credentials({"token": "refreshed"})
        self.backend.reaction_error = Expired("session expired")
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 2):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 3)
        self.assertIn("status=unknown category=auth error=Expired retry_in=1800s", self.hub.logs[-1])

    def test_non_recoverable_client_errors_pause_until_cooldown_expires(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        start = time.time()
        self.backend.reaction_error = HTTPReactionError(status_code=404)
        with mock.patch("larkx_persona.connector.time.time", return_value=start):
            self.c.inbox_collect({})
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 1799):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertIn("status=404 category=non-recoverable", self.hub.logs[0])
        self.assertIn("retry_in=1800s", self.hub.logs[0])
        self.backend.reaction_error = HTTPReactionError(status_code=400)
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 1800):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertIn("status=400 category=non-recoverable", self.hub.logs[1])

    def test_reaction_failure_logs_are_merged_and_success_reports_recovery(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        start = time.time()
        self.backend.reaction_error = HTTPReactionError(status=502)
        with mock.patch("larkx_persona.connector.time.time", return_value=start):
            self.c.inbox_collect({})
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 30):
            self.c.inbox_collect({})
        self.assertEqual(len(self.hub.logs), 1)
        self.backend.reaction_error = None
        self.backend.owner_reacted["m1"] = ["OK"]
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 90):
            thing = self.thing("c1")
        self.assertEqual(len(self.backend.reaction_lookups), 3)
        self.assertEqual(thing["owner_response"]["on"], "m1")
        self.assertIn("recovered", self.hub.logs[-1])
        self.assertIn("suppressed=1", self.hub.logs[-1])
        self.assertIsNone(self.c._reaction_failure)

    def test_reaction_error_status_falls_back_to_unknown_and_backs_off_when_repeated(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        start = time.time()
        self.backend.reaction_error = RuntimeError("gateway")
        with mock.patch("larkx_persona.connector.time.time", return_value=start):
            self.c.inbox_collect({})
        self.assertIn("status=unknown category=unknown error=RuntimeError", self.hub.logs[0])
        # Second consecutive unknown error happens immediately (legacy compatibility) and then triggers backoff.
        with mock.patch("larkx_persona.connector.time.time", return_value=start):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertEqual(len(self.hub.logs), 1)
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 29):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 30):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 3)

    def test_reaction_reads_are_bounded_per_poll(self):
        self.sign_in()
        for i in range(30):
            chat = "c%d" % i
            for j in range(3):
                self.c.on_message(message("m%d_%d" % (i, j), chat, j + 1))
        self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertEqual(len(self.backend.reaction_lookups[0]), 20)

    def test_every_candidate_is_read_in_turn(self):
        # More candidates than one request takes: each poll reads the longest unread, so none is starved by the
        # ones that happen to come first, even as earlier reads go stale again.
        self.sign_in()
        for i in range(30):
            chat = "c%d" % i
            for j in range(3):
                self.c.on_message(message("m%d_%d" % (i, j), chat, j + 1))
        t = time.time()
        for k in range(5):
            with mock.patch("larkx_persona.connector.time.time", return_value=t + k * 200):
                self.c.inbox_collect({})
        read = set(i for ids in self.backend.reaction_lookups for i in ids)
        self.assertEqual(len(read), 90)

    def test_plain_group_topics_are_not_looked_up(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group", text="大家看下"))
        self.c.on_message(message("m2", "g2", 1, kind="group", text="@你 看下", at_me=True))
        self.c.inbox_collect({})
        self.assertEqual([i for ids in self.backend.reaction_lookups for i in ids], ["m2"])

    def test_old_messages_are_read_again_less_often(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, at=time.time() - 86400))
        self.c.inbox_collect({})
        with mock.patch("larkx_persona.connector.time.time", return_value=time.time() + 600):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        with mock.patch("larkx_persona.connector.time.time", return_value=time.time() + 2000):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 2)

    def test_folded_group_noise_is_not_looked_up(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.thing("g1")
        self.assertEqual(self.backend.reaction_lookups, [])

    def test_my_reply_is_handed_over_with_its_words(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="初稿什么时候好"))
        self.c.on_message(message("m2", "c1", 2, sender=ME, text="明天发你", parent="m1"))
        self.c.on_message(message("m3", "c1", 3, sender=ME, text="今天在改"))
        thing = self.thing("c1")
        self.assertEqual(thing["done"], "replied")
        self.assertNotIn("last", thing)
        reply = thing["owner_response"]
        self.assertEqual((reply["kind"], reply["text"], reply["position"]), ("reply", "明天发你\n今天在改", "3"))
        self.assertNotIn("on", reply)
        self.assertEqual(self.backend.reaction_lookups, [])

    def test_a_group_message_is_folded_and_a_mention_is_not(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        thing = self.thing("g1")
        self.assertEqual((thing["kind"], thing["tier"]), ("group", "noise"))
        self.assertEqual(self.c.store.chat("g1")["mute"], "unknown")
        self.c.on_message(message("m2", "g1", 2, kind="group", at_me=True))
        thing = self.thing("g1")
        self.assertEqual(thing["kind"], "mention")
        self.assertNotIn("tier", thing)

    def test_a_muted_group_without_a_mention_is_not_collected_but_is_archived(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "安静群", "last_position": 0, "mute": "muted"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        # _name_chat already fetched chat_info for the new group and persisted its verified mute state.
        self.assertEqual(self.backend.chat_info_calls, ["g1"])
        row = self.c.store.chat("g1")
        self.assertEqual(row["mute"], "muted")
        self.assertGreater(row["checked_at"], 0)
        self.assertEqual(self.c.inbox_collect({})["things"], [])
        self.assertEqual(self.backend.chat_info_calls, ["g1"])
        batches = self.c.archive_changes({"cursor": "", "limit": 20})["batches"]
        self.assertEqual(len(batches), 1)
        self.assertTrue(batches[0]["chat"]["muted"])
        self.assertEqual([m["id"] for m in batches[0]["messages"]], ["m1"])
        self.assertEqual(self.backend.chat_info_calls, ["g1"])

    def test_archive_refreshes_unknown_group_mute_states_and_fails_closed(self):
        self.sign_in()
        for i, state in enumerate(("muted", "normal", "unknown")):
            chat = "g%d" % i
            self.backend.chats[chat] = {"name": "群%d" % i, "last_position": 0, "mute": state}
            self.c.on_message(message("m%d" % i, chat, 1, kind="group"))
            # Simulate an unverified group (e.g. migrated store or failed initial naming lookup).
            self.c.store.mute_chat(chat, "unknown", 0)
        self.c.on_message(message("mdm", "d1", 1, kind="dm"))
        self.backend.chat_info_calls.clear()

        batches = self.c.archive_changes({"cursor": "", "limit": 20})["batches"]
        by_id = {b["chat"]["id"]: b["chat"] for b in batches}
        self.assertEqual(set(self.backend.chat_info_calls), {"g0", "g1", "g2"})
        self.assertIs(by_id["g0"]["muted"], True)
        self.assertIs(by_id["g1"]["muted"], False)
        # Still unknown after lookup -> fail closed so the hub never ingests it as an unmuted RuleGroup.
        self.assertIs(by_id["g2"]["muted"], True)
        self.assertNotIn("muted", by_id["d1"])
        self.assertEqual(self.c.store.chat("g0")["mute"], "muted")
        self.assertEqual(self.c.store.chat("g1")["mute"], "normal")
        self.assertEqual(self.c.store.chat("g2")["mute"], "unknown")
        self.assertGreater(self.c.store.chat("g2")["checked_at"], 0)

    def test_archive_fails_closed_when_mute_lookup_fails_or_signed_out(self):
        # Signed out: cannot query upstream; archive fails closed without marking checked_at fresh.
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.c.store.mute_chat("g1", "unknown", 0)
        batches = self.c.archive_changes({"cursor": "", "limit": 20})["batches"]
        self.assertIs(batches[0]["chat"]["muted"], True)
        self.assertEqual(self.c.store.chat("g1")["checked_at"], 0)

        # Signed in, but upstream lookup fails: falls back to unknown, backs off, and still reports muted=True.
        self.sign_in()
        self.backend.chats["g2"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.c.on_message(message("m2", "g2", 1, kind="group"))
        self.c.store.mute_chat("g2", "unknown", 0)
        with mock.patch.object(self.backend, "chat_info", side_effect=RuntimeError("offline")):
            batches = self.c.archive_changes({"cursor": "1", "limit": 20})["batches"]
        self.assertIs(batches[0]["chat"]["muted"], True)
        row = self.c.store.chat("g2")
        self.assertEqual(row["mute"], "unknown")
        self.assertGreater(row["checked_at"], 0)

    def test_archive_uses_batch_chat_infos_and_respects_refresh_cap(self):
        self.sign_in()
        batch_calls = []

        def fake_chat_infos(chat_ids):
            batch_calls.append(list(chat_ids))
            return {cid: dict(self.backend.chats.get(cid, {"name": "", "last_position": 0, "mute": "unknown"}))
                    for cid in chat_ids}

        self.backend.chat_infos = fake_chat_infos
        for i, state in enumerate(("normal", "muted", "normal")):
            chat = "g%d" % i
            self.backend.chats[chat] = {"name": "群%d" % i, "last_position": 0, "mute": state}
            self.c.on_message(message("m%d" % i, chat, 1, kind="group", at=time.time() - 100 + i))
            self.c.store.mute_chat(chat, "unknown", 0)
        self.backend.chat_info_calls.clear()

        with mock.patch("larkx_persona.connector.MUTE_REFRESH_MOST", 2):
            batches = self.c.archive_changes({"cursor": "", "limit": 20})["batches"]
        # One batch RPC covering at most MUTE_REFRESH_MOST chats (newest activity first when all checked_at=0).
        self.assertEqual(len(batch_calls), 1)
        self.assertEqual(batch_calls[0], ["g2", "g1"])
        self.assertEqual(self.backend.chat_info_calls, [])
        by_id = {b["chat"]["id"]: b["chat"] for b in batches}
        self.assertIs(by_id["g2"]["muted"], False)
        self.assertIs(by_id["g1"]["muted"], True)
        # g0 exceeded the per-call cap and remained unknown -> fails closed as muted=True rather than leaking.
        self.assertIs(by_id["g0"]["muted"], True)
        self.assertEqual(self.c.store.chat("g0")["mute"], "unknown")

    def test_mute_state_changes_refresh_within_shortened_window_including_older_chats(self):
        self.sign_in()
        self.assertLessEqual(connector_mod.MUTE_REFRESH_SECONDS, 300)
        stale_at = time.time() - connector_mod.MUTE_REFRESH_SECONDS - 1
        old_msg_at = time.time() - (connector_mod.INBOX_DAYS + 2) * 86400
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.c.on_message(message("m1", "g1", 1, kind="group", at=old_msg_at))
        self.c.store.mute_chat("g1", "normal", stale_at)
        # User mutes the group after >INBOX_DAYS of inactivity: archive_changes refreshes it before reporting.
        self.backend.chats["g1"]["mute"] = "muted"
        batches = self.c.archive_changes({"cursor": "", "limit": 20})["batches"]
        self.assertIs(batches[0]["chat"]["muted"], True)
        self.assertEqual(self.c.store.chat("g1")["mute"], "muted")

        # User unmutes the group: after the shortened refresh window, archive_changes reports muted=False.
        self.c.store.mute_chat("g1", "muted", time.time() - connector_mod.MUTE_REFRESH_SECONDS - 1)
        self.backend.chats["g1"]["mute"] = "normal"
        self.c.on_message(message("m2", "g1", 2, kind="group"))
        batches = self.c.archive_changes({"cursor": "1", "limit": 20})["batches"]
        self.assertIs(batches[0]["chat"]["muted"], False)
        self.assertEqual(self.c.store.chat("g1")["mute"], "normal")

    def test_a_mention_in_a_muted_group_is_still_triaged(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "安静群", "last_position": 0, "mute": "muted"}
        self.c.on_message(message("m1", "g1", 1, kind="group", at_me=True))
        thing = self.thing("g1")
        self.assertEqual(thing["kind"], "mention")
        self.assertNotIn("tier", thing)
        self.assertNotIn("done", thing)

    def test_my_last_reply_still_settles_a_muted_group(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "安静群", "last_position": 0, "mute": "muted"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.c.on_message(message("m2", "g1", 2, kind="group", sender=ME))
        thing = self.thing("g1")
        self.assertEqual(thing["done"], "replied")
        self.assertEqual(thing["extra"]["rule_tier"], "fyi")

    def test_a_normal_group_uses_model_triage_with_the_users_rules(self):
        self.sign_in()
        self.c.rules = "项目动态通常归为 fyi"
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        thing = self.thing("g1")
        self.assertEqual(thing["kind"], "group")
        self.assertNotIn("tier", thing)
        self.assertEqual(thing["extra"]["rule_tier"], "noise")
        self.assertEqual(thing["rules"], self.c.rules)

    def test_opted_in_product_question_and_followup_reach_model_triage(self):
        self.sign_in()
        self.c.inbox_triage_chats = {"g1"}
        self.c.rules = "Questions about the reports I own need my attention."
        self.backend.chats["g1"] = {"name": "Reports", "mute": "unknown"}
        question = message("q1", "g1", 1, kind="group", text="Does the report support nightly builds?")
        question["mentions"] = [{"label": "@HelpBot"}]
        self.c.on_message(question)
        first = self.thing("g1")
        self.assertNotIn("tier", first)
        self.assertEqual(first["extra"]["rule_tier"], "noise")
        self.assertEqual(first["rules"], self.c.rules)
        self.assertIn("@HelpBot", first["context"])

        self.c.store.mute_chat("g1", "muted", time.time())
        self.c.on_message(message("a1", "g1", 2, kind="group", text="Anyone bringing lunch?", root="lunch"))
        self.c.on_message(message("q2", "g1", 3, kind="group", text="Could you add support?", root="q1"))
        followup = self.thing("g1:q1")
        self.assertNotIn("tier", followup)
        self.assertEqual(followup["extra"]["rule_tier"], "noise")
        self.assertEqual(followup["last"], "3")
        self.assertIn("Does the report support nightly builds?", followup["context"])
        self.assertIn("最新消息：", followup["context"])
        self.assertNotIn("lunch", followup["context"])
        self.assertIn("Could you add support?", followup["preview"])
        self.assertNotIn("g1", {t["thread"] for t in self.c.inbox_collect({})["things"]})

        unrelated = self.thing("g1:lunch")
        self.assertNotIn("tier", unrelated)
        self.assertEqual(unrelated["extra"]["rule_tier"], "noise")
        self.assertNotIn("the report", unrelated["context"])
        self.c.on_message(message("u1", "g2", 1, kind="group", text="Anyone bringing lunch?"))
        self.assertEqual(self.thing("g2")["tier"], "noise")

    def test_topic_mention_context_ends_with_the_preview_body(self):
        self.sign_in()
        text = "Please check the coverage report for tomorrow."
        latest = message("q1", "g1", 1, kind="group", root="q1", at_me=True, text=text)
        latest["mentions"] = [{"label": "@Owner"}]
        self.c.on_message(latest)

        thing = self.thing("g1:q1")
        self.assertEqual(thing["kind"], "mention")
        self.assertEqual(thing["preview"], text)
        self.assertIn("小明（@了我）（", thing["context"])
        self.assertNotIn("提及", thing["context"])
        # The hub requires the preview at the end of the context to rule out a clipped preview.
        self.assertTrue(thing["context"].strip().endswith(thing["preview"].strip()))

    def group_message(self, msg_id, position, text, mentions=(), **fields):
        """A group message as the backend decodes it: each of mentions is an (id, label) that text contains."""
        m = message(msg_id, "g1", position, kind="group", text=text, **fields)
        m["mentions"] = [{"id": user, "start": text.index(label), "end": text.index(label) + len(label), "label": label}
                         for user, label in mentions]
        m["at_me"] = any(user == ME for user, _ in mentions)
        m["at_all"] = any(user == "all" for user, _ in mentions)
        return m

    def context_line(self, m, marks, sender="小明"):
        return "%s%s（%s）：%s" % (sender, marks, connector_mod.local_time(m["at"]), m["text"])

    def test_group_context_marks_whom_each_message_mentions(self):
        self.sign_in()
        me, bob, carol, everyone = (ME, "@Owner"), ("u_b", "@Bob"), ("u_c", "@Carol"), ("all", "@所有人")
        cases = [
            ("nobody", "Please confirm the plan", [], "group", ""),
            ("plain @ text", "@Owner please confirm the plan", [], "group", ""),
            ("somebody else", "@Bob please confirm the plan", [bob], "group", "（提及他人 @Bob）"),
            ("several others", "@Bob @Carol please confirm", [bob, carol], "group", "（提及他人 @Bob、@Carol）"),
            ("the same person twice", "@Bob please confirm, thanks @Bob", [bob, bob], "group", "（提及他人 @Bob）"),
            ("the user", "@Owner please confirm the plan", [me], "mention", "（@了我）"),
            ("the user and others", "@Bob @Owner @Carol please confirm", [bob, me, carol], "mention",
             "（@了我）（提及他人 @Bob、@Carol）"),
            ("everyone", "@所有人 fill in the report", [everyone], "group", "（@所有人）"),
            ("everyone and somebody else", "@所有人 ask @Bob", [everyone, bob], "group", "（@所有人）（提及他人 @Bob）"),
            ("everyone and the user", "@所有人 ask @Owner", [everyone, me], "mention", "（@了我）（@所有人）"),
            ("all three", "@所有人 ask @Bob or @Owner", [everyone, bob, me], "mention",
             "（@了我）（@所有人）（提及他人 @Bob）"),
        ]
        # A topic and an opted-in group set the newest message apart; a group's main chat lists its messages.
        for place, opted_in, root in (("topic", False, "q1"), ("opted-in group", True, ""), ("main chat", False, "")):
            for name, text, mentions, kind, marks in cases:
                with self.subTest(place=place, case=name):
                    self.c.store._db.execute("DELETE FROM messages")
                    self.backend.chats["g1"] = {"name": "Example group", "last_position": 0, "mute": "normal"}
                    self.c.inbox_triage_chats = {"g1"} if opted_in else set()
                    m = self.group_message("q1", 1, text, mentions, root=root)
                    self.c.on_message(m)
                    thing = self.thing("g1:q1" if root else "g1")
                    self.assertEqual(thing["kind"], kind)
                    line = self.context_line(m, marks)
                    heading = "最新消息：\n" if root or (opted_in and kind == "group") else ""
                    self.assertEqual(thing["context"], heading + line)
                    self.assertEqual(thing["extra"]["rule_tier"], "action" if kind == "mention" else "noise")
                    # The hub splits a line at its first colon into sender and text, looks for the user's mark in
                    # the sender's part, and requires the preview at the very end.
                    before, body = line.split("：", 1)
                    self.assertEqual("@了我" in before, kind == "mention")
                    self.assertEqual(body, text)
                    self.assertTrue(thing["context"].endswith(thing["preview"]))

    def test_each_context_message_keeps_its_own_marks(self):
        self.sign_in()
        for root in ("q1", ""):
            with self.subTest(root=root):
                self.c.store._db.execute("DELETE FROM messages")
                self.backend.chats["g1"] = {"name": "Example group", "last_position": 0, "mute": "normal"}
                asked = self.group_message("q1", 1, "@Owner can you check the report?", [(ME, "@Owner")], root=root)
                handed = self.group_message("q2", 2, "@Bob you can confirm it", [("u_b", "@Bob")], root=root)
                plain = self.group_message("q3", 3, "Any news?", root=root)
                for m in (asked, handed, plain):
                    self.c.on_message(m)
                thing = self.thing("g1:q1" if root else "g1")
                self.assertEqual(thing["kind"], "mention")
                lines = [self.context_line(asked, "（@了我）"), self.context_line(handed, "（提及他人 @Bob）"),
                         self.context_line(plain, "")]
                want = "较早的消息：\n%s\n%s\n\n最新消息：\n%s" if root else "%s\n%s\n%s"
                self.assertEqual(thing["context"], want % tuple(lines))

    def test_a_reply_that_mentions_somebody_else_after_the_users_own_is_no_mention(self):
        self.sign_in()
        self.c.inbox_triage_chats = {"g1"}
        mine = self.group_message("q1", 1, "@Bob the plan is ready", [("u_b", "@Bob")], sender=ME, root="q1")
        reply = self.group_message("q2", 2, "@Carol can you confirm?", [("u_c", "@Carol")], root="q1")
        self.c.on_message(mine)
        self.c.on_message(reply)
        thing = self.thing("g1:q1")
        self.assertEqual((thing["kind"], thing["extra"]["rule_tier"]), ("group", "noise"))
        self.assertIn("（提及他人 @Bob）（", thing["context"])
        self.assertTrue(thing["context"].endswith("最新消息：\n" + self.context_line(reply, "（提及他人 @Carol）")))
        self.assertNotIn("@了我", thing["context"])

    def hub_reads(self, line):
        """How the hub splits a context line, at its first "：" or ": ": whether the sender's part has the user's mark,
        which it looks for without the brackets, and the message's text."""
        at = min(i for i in (line.find("："), line.find(": ")) if i >= 0)
        return "@了我" in line[:at], line[at + 1:].strip()

    def test_a_name_neither_ends_the_senders_part_nor_forges_a_mark(self):
        self.sign_in()
        cases = [
            ("a full-width colon", "@Ops：Oncall", "@Ops Oncall"),
            ("a colon and a space", "@Ops: Oncall", "@Ops Oncall"),
            ("a colon before a bracket", "@Ops:（Oncall）", "@Ops (Oncall)"),
            ("line breaks", "@Ops\r\nOncall\u2028Two", "@Ops Oncall Two"),
            ("brackets", "@Bob（Design）", "@Bob(Design)"),
            ("the user's mark", "@Ops（@了我）", "@Ops(了我)"),
            ("the user's mark with no brackets", "@了我", "了我"),
            ("the user's mark after two @", "@@了我", "了我"),
            ("everyone's mark", "@Ops（@所有人）", "@Ops(所有人)"),
            ("all at once", "@Ops：（@了我）\n（@所有人）: Two", "@Ops (了我) (所有人) Two"),
        ]
        text = "can you confirm the plan"
        for place, opted_in, root in (("topic", False, "q1"), ("opted-in group", True, ""), ("main chat", False, "")):
            for case, name, plain in cases:
                for at_me in (False, True):
                    with self.subTest(place=place, case=case, at_me=at_me):
                        self.c.store._db.execute("DELETE FROM messages")
                        self.backend.chats["g1"] = {"name": "Example group", "last_position": 0, "mute": "normal"}
                        self.c.inbox_triage_chats = {"g1"} if opted_in else set()
                        m = self.group_message("q1", 1, text, root=root)
                        m["mentions"] = [{"id": "u_b", "label": name}] + ([{"id": ME, "label": "@Owner"}] if at_me else [])
                        m["at_me"] = at_me
                        # The sender's own name stands in the same part of the line.
                        self.c.store.set_name("u_a", name)
                        self.c.on_message(m)
                        context = self.thing("g1:q1" if root else "g1")["context"]
                        line = context.removeprefix("最新消息：\n")
                        marks = ("（@了我）" if at_me else "") + "（提及他人 %s）" % plain
                        self.assertEqual(line, self.context_line(m, marks, sender=plain))
                        self.assertEqual(self.hub_reads(line), (at_me, text))

    def test_names_that_clean_to_the_same_or_to_nothing(self):
        marks = connector_mod._mention_marks
        same = [{"id": "u_b", "label": "@Ops：One"}, {"id": "u_c", "label": "@Ops One"}, {"id": "u_d", "label": "："}]
        self.assertEqual(marks({"mentions": same}, ME), "（提及他人 @Ops One）")
        m = message("m1", "g1", 1, kind="group")
        for name, shown in (("：", connector_mod.UNKNOWN_SENDER), ("", "系统"), ("我", "我")):
            with self.subTest(name=name):
                self.assertEqual(connector_mod._inbox_line(dict(m, sender_name=name), ME), self.context_line(m, "", shown))

    def test_a_mention_of_everyone_that_feishu_flags_as_at_me_does_not_mark_the_user(self):
        self.sign_in()
        everyone, bob, me = ("all", "@所有人"), ("u_b", "@Bob"), (ME, "@Owner")
        cases = [
            ("everyone", "@所有人 fill in the report", [everyone], "（@所有人）"),
            ("everyone and somebody else", "@所有人 ask @Bob", [everyone, bob], "（@所有人）（提及他人 @Bob）"),
            ("everyone and the user", "@所有人 ask @Owner", [everyone, me], "（@了我）（@所有人）"),
            # Without everyone's mention, nothing but the user's own explains the flag.
            ("somebody else only", "@Bob please confirm", [bob], "（@了我）（提及他人 @Bob）"),
        ]
        for root in ("q1", ""):
            for case, text, mentions, marks in cases:
                with self.subTest(root=root, case=case):
                    self.c.store._db.execute("DELETE FROM messages")
                    self.backend.chats["g1"] = {"name": "Example group", "last_position": 0, "mute": "normal"}
                    m = self.group_message("q1", 1, text, mentions, root=root)
                    m["at_me"] = True
                    self.c.on_message(m)
                    thing = self.thing("g1:q1" if root else "g1")
                    line = thing["context"].removeprefix("最新消息：\n")
                    self.assertEqual(line, self.context_line(m, marks))
                    self.assertEqual(self.hub_reads(line), ("@了我" in marks, text))
                    # The item itself still goes by Feishu's flag, as before.
                    self.assertEqual((thing["kind"], thing["extra"]["rule_tier"]), ("mention", "action"))
        # With no way to tell whether the user is among the mentions, the flag counts.
        marks = connector_mod._mention_marks
        only_all = [{"id": "all", "label": "@所有人"}]
        both = "（@了我）（@所有人）"
        self.assertEqual(marks({"at_me": True, "at_all": True, "mentions": []}, ME), both)
        self.assertEqual(marks({"at_me": True, "mentions": only_all}, ""), both)
        self.assertEqual(marks({"at_me": True, "mentions": only_all + [{"label": "@Owner"}]}, ME), both)

    def test_direct_and_bot_chats_carry_no_mention_marks(self):
        self.sign_in()
        self.backend.chats["b1"] = {"name": "Example bot", "last_position": 0, "kind": "bot", "bot": True}
        for chat, kind in (("c1", "dm"), ("b1", "bot")):
            with self.subTest(chat=chat):
                m = message("m_" + chat, chat, 1, kind=kind, text="@Bob will join us")
                m["mentions"] = [{"id": "u_b", "start": 0, "end": 4, "label": "@Bob"}]
                self.c.on_message(m)
                thing = self.thing(chat)
                self.assertEqual(thing["kind"], kind)
                self.assertEqual(thing["context"], self.context_line(m, ""))

    def test_mention_marks_go_by_account_id_and_not_by_name(self):
        marks = connector_mod._mention_marks

        def mention(user, label):
            return {"id": user, "label": label}
        owner, namesake = mention(ME, "@Alex"), mention("u_x", "@Alex")
        self.assertEqual(marks({"at_me": False, "mentions": [namesake]}, ME), "（提及他人 @Alex）")
        self.assertEqual(marks({"at_me": True, "mentions": [owner, namesake]}, ME), "（@了我）（提及他人 @Alex）")
        self.assertEqual(marks({"at_me": False, "mentions": [owner]}, ME), "（@了我）")
        # Feishu flags the message, but its text could not be matched to its mentions.
        self.assertEqual(marks({"at_me": True, "mentions": []}, ME), "（@了我）")
        self.assertEqual(marks({"at_all": True, "mentions": []}, ME), "（@所有人）")
        self.assertEqual(marks({"mentions": [mention("ou_all", "@All")]}, ME), "（@所有人）")
        # A mention with no id is somebody else's only in a message that does not mention the user.
        self.assertEqual(marks({"at_me": False, "mentions": [{"label": "@Bob"}]}, ME), "（提及他人 @Bob）")
        self.assertEqual(marks({"at_me": True, "mentions": [{"label": "@Bob"}]}, ME), "（@了我）")
        # The same while it is unknown who is signed in.
        self.assertEqual(marks({"at_me": True, "mentions": [owner]}, ""), "（@了我）")
        self.assertEqual(marks({"mentions": [mention("u_b", "")]}, ME), "")

    def test_last_text_keeps_a_keyword_that_the_preview_cuts_off(self):
        self.sign_in()
        text = "Please review the change below.\n" + "x" * 200 + "\nhttps://git.example.com/group/repo/-/merge_requests/1"
        self.assertGreater(text.index("merge_requests"), 200)
        self.c.on_message(message("m1", "c1", 1, text=text))
        thing = self.thing("c1")
        self.assertEqual(thing["preview"], text[:200])
        self.assertNotIn("merge_requests", thing["preview"])
        self.assertEqual(thing["last_text"], text)
        self.assertIn("merge_requests", thing["last_text"])

    def test_last_text_is_cut_to_4000_characters(self):
        self.sign_in()
        text = "a" * 4000 + "b" * 1000
        self.c.on_message(message("m1", "c1", 1, text=text))
        thing = self.thing("c1")
        self.assertEqual(thing["last_text"], text[:4000])
        self.assertEqual(len(thing["last_text"]), 4000)
        self.assertEqual(thing["preview"], text[:200])

    def test_last_text_is_only_the_newest_message(self):
        self.sign_in()
        older = "Ready for review: https://git.example.com/group/repo/-/merge_requests/1"
        self.c.on_message(message("m1", "c1", 1, text=older))
        self.c.on_message(message("m2", "c1", 2, text="Thanks, I will look at it after lunch."))
        thing = self.thing("c1")
        self.assertIn(older, thing["context"])
        self.assertEqual(thing["last_text"], "Thanks, I will look at it after lunch.")
        self.assertNotIn("merge_requests", thing["last_text"])

    def test_a_newest_message_without_text_sends_no_last_text(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="", msg_type="IMAGE", media=[{"kind": "image", "key": "k"}]))
        thing = self.thing("c1")
        self.assertEqual(thing["preview"], "")
        self.assertNotIn("last_text", thing)

    def test_a_settled_thread_sends_no_last_text(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="Ready for review: https://git.example.com/group/repo/-/merge_requests/1"))
        self.c.on_message(message("m2", "c1", 2, sender=ME, text="Merged https://git.example.com/group/repo/-/merge_requests/1"))
        thing = self.thing("c1")
        self.assertEqual(thing["done"], "replied")
        self.assertEqual(thing["owner_response"]["kind"], "reply")
        self.assertNotIn("last_text", thing)

    def test_a_folded_group_message_still_carries_last_text(self):
        self.sign_in()
        # No mute state from the server: the group stays "unknown", so its plain messages are folded as noise.
        self.backend.chats["g1"] = {"name": "Project group", "last_position": 0}
        text = "Nightly build notes.\n" + "x" * 200 + "\nhttps://git.example.com/group/repo/-/merge_requests/1"
        self.assertGreater(text.index("merge_requests"), 200)
        self.c.on_message(message("m1", "g1", 1, kind="group", text=text))
        thing = self.thing("g1")
        self.assertEqual((thing["kind"], thing["tier"]), ("group", "noise"))
        self.assertEqual(thing["preview"], text[:200])
        self.assertNotIn("merge_requests", thing["preview"])
        self.assertEqual(thing["last_text"], text)

    def test_a_topic_mention_carries_only_the_newest_message_as_last_text(self):
        self.sign_in()
        older = "First draft: https://git.example.com/group/repo/-/merge_requests/1"
        newest = "Updated after review.\n" + "y" * 200 + "\nhttps://git.example.com/group/repo/-/merge_requests/2"
        self.assertGreater(newest.index("merge_requests"), 200)
        self.c.on_message(message("q1", "g1", 1, kind="group", root="q1", text=older))
        self.c.on_message(message("q2", "g1", 2, kind="group", root="q1", at_me=True, text=newest))
        thing = self.thing("g1:q1")
        self.assertEqual(thing["kind"], "mention")
        self.assertEqual(thing["preview"], newest[:200])
        self.assertNotIn("merge_requests", thing["preview"])
        self.assertEqual(thing["last_text"], newest)
        self.assertIn(older, thing["context"])
        self.assertNotIn("merge_requests/1", thing["last_text"])

    def test_only_same_topic_reply_settles_even_after_interleaved_activity(self):
        self.sign_in()
        self.c.on_message(message("q1", "g1", 1, kind="group", at_me=True, root="q1"))
        self.c.on_message(message("q2", "g1", 2, kind="group", at_me=True, root="q2"))
        self.c.on_message(message("mine", "g1", 3, kind="group", sender=ME, root="q2"))
        for position in range(4, 14):
            self.c.on_message(message("other%d" % position, "g1", position, kind="group"))
        self.assertEqual(self.thing("g1:q1")["kind"], "mention")
        self.assertNotIn("done", self.thing("g1:q1"))
        settled = self.thing("g1:q2")
        self.assertEqual(settled["done"], "replied")
        self.assertNotIn("last", settled)
        self.assertNotIn("done", self.thing("g1"))
        self.c.on_message(message("answer", "g1", 14, kind="group", sender=ME, root="q1"))
        self.assertEqual(self.thing("g1:q1")["done"], "replied")

    def test_inbox_topic_reply_and_legacy_group_reply_keep_their_routes(self):
        self.sign_in()
        self.c.on_message(message("q1", "g1", 1, kind="group", root="q1"))
        self.c.on_message(message("q2", "g1", 2, kind="group", root="q2"))
        self.c.on_message(message("q3", "g1", 3, kind="group", root="q1"))
        thread = self.thing("g1:q1")["thread"]
        page = self.c.thread_page({"thread": thread, "limit": 1})
        self.assertEqual([m["id"] for m in page["messages"]], ["q3"])
        older = self.c.thread_page({"thread": thread, "before": page["before"]})
        self.assertEqual([m["id"] for m in older["messages"]], ["q1"])
        self.assertEqual(self.c.thread_page({"thread": "g1"})["chat"]["reply"], "larkx_send")
        for _ in range(2):
            self.c.inbox_reply({"thread": thread, "text": "Topic answer", "client_id": "one"})
        self.c.inbox_reply({"thread": "g1", "text": "Group answer", "client_id": "two"})
        self.assertEqual(self.backend.sent, [("g1", "Topic answer", "q1"), ("g1", "Group answer", None)])

    def test_topic_group_root_opens_a_topic_before_a_reply_exists(self):
        self.sign_in()
        normalized = normalize({"msg_id": "q1", "chat_id": "g1", "chat_type": 2, "scope": "topic",
                                "msg_type_name": "TEXT", "position": 1, "content": "Can you help?",
                                "at_me": True, "create_time": time.time() - 60 + 1}, lambda *_: "")
        self.c.on_message(normalized)
        self.assertEqual(self.thing("g1:q1")["last"], "1")
        self.c.on_message(message("q2", "g1", 2, kind="group", root="q1"))
        self.assertEqual(self.thing("g1:q1")["last"], "2")

    def test_topic_replies_with_a_shared_non_positive_position_update_the_item(self):
        # Feishu gives every reply in a topic the same non-positive position; only main-chat messages count up.
        self.sign_in()
        base = time.time() - 600
        self.c.on_message(message("m1", "g1", 10, kind="group", text="Main chat note", at=base))
        self.c.on_message(message("t1", "g1", 11, kind="group", text="Topic question", at=base + 10))
        self.c.on_message(message("r1", "g1", -3, kind="group", text="First reply", at=base + 20, root="t1"))
        self.c.on_message(message("m2", "g1", 12, kind="group", text="Later main chat note", at=base + 30))
        self.c.on_message(message("r2", "g1", -3, kind="group", text="Second reply", at=base + 40, root="t1", at_me=True))

        topics = self.c.store.inbox_topics("g1", 0, 8)
        self.assertEqual([m["id"] for m in topics["t1"]], ["t1", "r1", "r2"])
        self.assertEqual([m["id"] for m in topics[""]], ["m1", "m2"])

        thing = self.thing("g1:t1")
        self.assertEqual(thing["last"], "r2")
        self.assertEqual(thing["kind"], "mention")
        self.assertEqual(thing["preview"], "Second reply")
        self.assertEqual(self.thing("g1")["last"], "12")

        self.c.on_message(message("r3", "g1", -3, kind="group", sender="u_b", text="Third reply", at=base + 50, root="t1"))
        thing = self.thing("g1:t1")
        self.assertEqual(thing["last"], "r3")
        self.assertEqual(thing["preview"], "Third reply")
        self.assertIn({"key": "sender", "value": "u_b", "name": thing["sender"]}, thing["tags"])

    def test_a_stale_mute_state_is_refreshed_and_a_failure_falls_back_to_unknown(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.assertNotIn("tier", self.thing("g1"))
        self.c.store.mute_chat("g1", "normal", time.time() - 3700)
        self.backend.chats["g1"]["mute"] = "muted"
        self.assertEqual(self.c.inbox_collect({})["things"], [])
        self.assertEqual(self.c.store.chat("g1")["mute"], "muted")
        checked_at = time.time() - 3700
        self.c.store.mute_chat("g1", "muted", checked_at)
        with mock.patch.object(self.backend, "chat_info", side_effect=RuntimeError("offline")):
            things = self.c.inbox_collect({})["things"]
        self.assertEqual(len(things), 1)
        self.assertEqual(things[0]["tier"], "noise")
        row = self.c.store.chat("g1")
        self.assertEqual(row["mute"], "unknown")
        self.assertGreater(row["checked_at"], checked_at)

    def test_mute_refresh_is_bounded_and_later_polls_cover_the_rest(self):
        self.sign_in()
        for i in range(4):
            chat = "g%d" % i
            self.backend.chats[chat] = {"name": "群%d" % i, "last_position": 0}
            self.c.on_message(message("m%d" % i, chat, 1, kind="group"))
        self.backend.chat_info_calls.clear()
        with mock.patch("larkx_persona.connector.MUTE_REFRESH_MOST", 2):
            things = self.c.inbox_collect({})["things"]
            self.assertEqual(len(self.backend.chat_info_calls), 2)
            self.assertEqual(len(things), 4)
            self.assertTrue(all(t["tier"] == "noise" for t in things))
            self.c.inbox_collect({})
            self.assertEqual(len(self.backend.chat_info_calls), 4)
        self.assertTrue(all(self.c.store.chat("g%d" % i)["mute"] == "unknown" for i in range(4)))

    def test_inbox_mute_refresh_prioritizes_unknown_and_longest_unchecked_first(self):
        self.sign_in()
        now = time.time()
        for i in range(3):
            chat = "g%d" % i
            self.backend.chats[chat] = {"name": "群%d" % i, "last_position": 0, "mute": "normal"}
            self.c.on_message(message("m%d" % i, chat, 1, kind="group", at=now - 100 + i))
        # g0: known but oldest checked; g1: known and newer stale; g2: unknown.
        self.c.store.mute_chat("g0", "normal", now - 2000)
        self.c.store.mute_chat("g1", "normal", now - 500)
        self.c.store.mute_chat("g2", "unknown", now - 400)
        self.backend.chat_info_calls.clear()

        with mock.patch("larkx_persona.connector.MUTE_REFRESH_MOST", 2):
            self.c.inbox_collect({})
            self.assertEqual(self.backend.chat_info_calls, ["g2", "g0"])
            self.c.inbox_collect({})
            self.assertEqual(self.backend.chat_info_calls, ["g2", "g0", "g1"])

    def test_an_old_chat_database_gets_unknown_mute_state(self):
        path = os.path.join(self.dir.name, "before-mute.db")
        db = sqlite3.connect(path)
        db.execute("CREATE TABLE chats (id TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'group', last_at REAL NOT NULL DEFAULT 0)")
        db.execute("INSERT INTO chats (id, name, kind, last_at) VALUES ('g1', '旧群', 'group', 1)")
        db.commit()
        db.close()
        store = Store(path)
        self.addCleanup(store.close)
        row = store.chat("g1")
        self.assertEqual((row["mute"], row["checked_at"]), ("unknown", 0))
        store.mute_chat("g1", "normal", 123)
        self.assertEqual((store.chat("g1")["mute"], store.chat("g1")["checked_at"]), ("normal", 123))

    def test_every_item_carries_a_fallback_tier_and_the_users_rules(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "c1", 1))
        self.c.on_message(message("m2", "g1", 1, kind="group"))
        self.assertEqual(self.thing("c1")["extra"]["rule_tier"], "action")
        self.assertEqual(self.thing("g1")["extra"]["rule_tier"], "noise")
        self.assertNotIn("rules", self.thing("c1"))
        self.c.on_message(message("m3", "c1", 2, sender=ME, text="好"))
        self.assertEqual(self.thing("c1")["extra"]["rule_tier"], "fyi")
        rules = Connector(self.backend, self.c.store, self.hub, "  领导的私聊都要处理 " + "x" * 5000)
        self.assertEqual(rules.inbox_collect({})["things"][0]["rules"][:9], "领导的私聊都要处理")
        self.assertEqual(len(rules.inbox_collect({})["things"][0]["rules"]), 4000)

    def test_a_mention_the_user_answered_does_not_count_again(self):
        self.sign_in()
        self.c.on_message(message("m1", "g1", 1, kind="group", at_me=True))
        self.c.on_message(message("m2", "g1", 2, kind="group", sender=ME))
        self.c.on_message(message("m3", "g1", 3, kind="group"))
        self.assertEqual(self.thing("g1")["kind"], "group")

    def test_old_chats_leave_the_inbox(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, at=time.time() - 30 * 86400))
        self.assertEqual(self.c.inbox_collect({})["things"], [])

    def test_a_message_is_kept_once(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.c.on_message(message("m1", "c1", 1))
        self.assertEqual(len(self.c.store.messages("c1", 0, 10)), 1)

    def test_an_action_runs_once_per_request(self):
        self.sign_in()
        args = {"chat": "c1", "text": "三点见"}
        first = self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r1"})
        again = self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r1"})
        self.assertEqual(first, again)
        self.assertEqual(self.backend.sent, [("c1", "三点见", None)])

    def test_explicit_mentions_reach_the_backend_but_a_plain_at_name_does_not(self):
        self.sign_in()
        args = {"chat": "c1", "text": "@小明 周五见", "mentions": [{"id": "7001", "name": "小明"}]}
        self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r1"})
        self.assertEqual(self.backend.sent, [("c1", "@小明 周五见", None, args["mentions"])])
        self.c.actions_do({"name": "larkx_send", "args": {"chat": "c1", "text": "@小明 明天见"}, "request_id": "r2"})
        self.assertEqual(self.backend.sent[-1], ("c1", "@小明 明天见", None))

    def test_an_unknown_or_unwritten_mention_is_refused_before_sending(self):
        self.sign_in()
        for mentions in ([{"id": "ou_wrong", "name": "小明"}], [{"id": "7001", "name": "小亮"}]):
            args = {"chat": "c1", "text": "@小明 周五见", "mentions": mentions}
            with self.assertRaises(RpcError):
                self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r1"})
        self.assertEqual(self.backend.sent, [])

    def test_an_agent_reply_mentions_only_a_known_participant(self):
        self.sign_in()
        self.c.on_message(message("m0", "g1", 1, sender="7001", text="小明", kind="group"))
        m = message("m1", "g1", 2, kind="group")
        m["sender_name"] = "小明"
        m["sender"] = ME
        self.c.on_message(m)
        with mock.patch.object(self.c, "_agent_request", return_value="提醒小明"):
            self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "@小明 请确认"})
        self.assertEqual(self.backend.sent[0][3], [{"id": "7001", "name": "小明"}])

    def test_larkx_members_lists_group_bots_and_humans_and_caches_names(self):
        self.sign_in()
        self.backend.members["g1"] = [
            {"id": "7001", "name": "小明", "real_name": "小明", "kind": "user"},
            {"id": "7002", "name": "Example Bot", "real_name": "Example Bot", "kind": "bot"},
        ]
        out = self.c.tools_call({"name": "larkx_members", "args": {"chat": "g1"}})
        self.assertIn("7001  小明〔成员〕", out["text"])
        self.assertIn("7002  Example Bot〔BOT〕", out["text"])
        self.assertEqual(self.c.store.name("7002"), "Example Bot")
        # Cached within ttl: second call does not hit backend again.
        self.c.tools_call({"name": "larkx_members", "args": {"chat": "g1"}})
        self.assertEqual(len(self.backend.chat_members_calls), 1)

    def test_an_agent_reply_mentions_silent_group_bots_and_skips_ambiguous_names(self):
        self.sign_in()
        self.backend.members["g1"] = [
            {"id": "7002", "name": "Bot Alpha", "real_name": "Bot Alpha", "kind": "bot"},
            {"id": "7003", "name": "Bot Nick", "real_name": "Bot Beta", "kind": "bot"},
            {"id": "7004", "name": "DupName", "real_name": "DupName", "kind": "user"},
            {"id": "7005", "name": "DupName", "real_name": "DupName", "kind": "user"},
        ]
        m = message("m1", "g1", 1, sender=ME, text="/agent 打招呼", kind="group")
        self.c.on_message(m)
        self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "@Bot Alpha @Bot Beta @DupName 你好"})
        got = {x["id"]: x["name"] for x in self.backend.sent[0][3]}
        self.assertEqual(got, {"7002": "Bot Alpha", "7003": "Bot Beta"})

    def test_an_agent_reply_resolves_bot_ids_from_historical_mentions(self):
        self.sign_in()
        prev = message("m0", "g1", 1, sender="7001", text="@HistoryBot 查一下", kind="group")
        prev["mentions"] = [{"id": "7099", "start": 0, "end": 11, "label": "@HistoryBot"}]
        self.c.on_message(prev)
        req = message("m1", "g1", 2, sender=ME, text="/agent 问一下机器人", kind="group")
        self.c.on_message(req)
        self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "@HistoryBot 你好"})
        self.assertEqual(self.backend.sent[0][3], [{"id": "7099", "name": "HistoryBot"}])

    def test_members_cache_refetches_for_larger_limit_and_reuses_complete_roster(self):
        self.sign_in()
        # 80-member group: _agent_context (limit=60) must not truncate later limit=200 callers.
        self.backend.members["g1"] = [
            {"id": str(8000 + i), "name": "成员%d" % i, "real_name": "成员%d" % i, "kind": "user"}
            for i in range(80)
        ]
        m = message("m1", "g1", 1, sender=ME, text="/agent 打招呼", kind="group")
        self.c.on_message(m)
        self.c._agent_context(m)
        self.assertEqual(self.backend.chat_members_calls, [("g1", 60)])

        self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "@成员70 你好"})
        self.assertEqual(self.backend.chat_members_calls, [("g1", 60), ("g1", 200)])
        self.assertEqual(self.backend.sent[0][3], [{"id": "8070", "name": "成员70"}])

        # Subsequent larkx_members(limit=200) and smaller limit=50 both hit the complete 200-limit cache.
        out = self.c.tools_call({"name": "larkx_members", "args": {"chat": "g1", "limit": 200}})
        self.assertEqual(len(out["text"].splitlines()), 80)
        self.assertEqual(len(self.backend.chat_members_calls), 2)
        small = self.c._chat_members_cached("g1", limit=50)
        self.assertEqual(len(small), 50)
        self.assertEqual(len(self.backend.chat_members_calls), 2)

        # Small group (<60): cached 60-limit fetch is already complete, so limit=200 hits without refetching.
        self.backend.members["g2"] = [
            {"id": str(9000 + i), "name": "小组员%d" % i, "real_name": "小组员%d" % i, "kind": "user"}
            for i in range(10)
        ]
        self.assertEqual(len(self.c._chat_members_cached("g2", limit=60)), 10)
        self.assertEqual(len(self.c._chat_members_cached("g2", limit=200)), 10)
        self.assertEqual([c for c in self.backend.chat_members_calls if c[0] == "g2"], [("g2", 60)])

    def test_context_mentions_require_boundary_and_prevent_prefix_collisions(self):
        self.sign_in()
        self.backend.members["g1"] = [
            {"id": "8007", "name": "成员7", "real_name": "成员7", "kind": "user"},
            {"id": "8001", "name": "张三", "real_name": "张三", "kind": "user"},
            {"id": "8010", "name": "Bot", "real_name": "Bot", "kind": "bot"},
            {"id": "8011", "name": "Bot Pro", "real_name": "Bot Pro", "kind": "bot"},
            {"id": "8012", "name": "Bot Pro", "real_name": "Bot Pro", "kind": "bot"},
        ]
        m = message("m1", "g1", 1, sender=ME, text="/agent 通知", kind="group")
        self.c.on_message(m)

        # Unknown longer @names must NOT fall back to shorter prefix candidates.
        self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "@成员70 @张三丰 你好"})
        self.assertEqual(len(self.backend.sent[0]), 3)  # no mentions attached

        # Ambiguous longer candidate (@Bot Pro) must NOT be hijacked by shorter @Bot.
        self.c.channel_send({"ref": "r2", "reply_to": "m1", "text": "@Bot Pro 你好"})
        self.assertEqual(len(self.backend.sent[1]), 3)

        # Boundary-terminated @name alongside a longer unknown @name resolves only the real target,
        # and mention_parts leaves the longer @word untouched as plain text.
        self.c.channel_send({"ref": "r3", "reply_to": "m1", "text": "@成员70 和 @成员7，@张三：请看"})
        got = {x["id"]: x["name"] for x in self.backend.sent[2][3]}
        self.assertEqual(got, {"8007": "成员7", "8001": "张三"})
        from larkx_persona.real import mention_parts
        parts = mention_parts("@成员70 和 @成员7，@张三：请看", self.backend.sent[2][3])
        self.assertEqual(parts[0], ("text", "@成员70 和 "))
        self.assertEqual(parts[1], ("at", {"id": "8007", "name": "成员7"}))
        self.assertEqual(parts[3], ("at", {"id": "8001", "name": "张三"}))

    def test_group_nicknames_do_not_overwrite_global_canonical_names(self):
        self.sign_in()
        self.c.store.set_name("7001", "张三")
        self.backend.members["g1"] = [
            {"id": "7001", "name": "张总", "real_name": "张三", "kind": "user"},
            {"id": "7002", "name": "仅群昵称", "real_name": "", "kind": "user"},
            {"id": "7003", "name": "群名机器人", "real_name": "RealBot", "kind": "bot"},
        ]
        self.c._chat_members_cached("g1", limit=100)
        # Canonical global name stays intact; nickname-only user does not pollute global store;
        # missing canonical real_name can still be backfilled with real_name (never nickname).
        self.assertEqual(self.c.store.name("7001"), "张三")
        self.assertEqual(self.c.store.name("7002"), "")
        self.assertEqual(self.c.store.name("7003"), "RealBot")

        # Inside g1, both group nickname and real name still resolve to real mentions.
        m = message("m1", "g1", 1, sender=ME, text="/agent 提醒", kind="group")
        self.c.on_message(m)
        self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "@张总 和 @仅群昵称 请看"})
        got = {x["id"]: x["name"] for x in self.backend.sent[0][3]}
        self.assertEqual(got, {"7001": "张总", "7002": "仅群昵称"})

    def test_empty_members_are_not_cached_and_logout_drops_inflight_roster(self):
        self.sign_in()
        # Transient empty response must not be cached.
        self.backend.members["g_empty"] = []
        self.assertEqual(self.c._chat_members_cached("g_empty", limit=100), [])
        self.backend.members["g_empty"] = [{"id": "7010", "name": "恢复后成员", "real_name": "恢复后成员", "kind": "user"}]
        got = self.c._chat_members_cached("g_empty", limit=100)
        self.assertEqual([x["id"] for x in got], ["7010"])

        # An in-flight chat_members fetch must not repopulate _members_cache after logout.
        orig = self.backend.chat_members

        def slow_members(chat, limit=100):
            self.c.logout({})
            return [{"id": "7099", "name": "旧账号成员", "real_name": "旧账号成员", "kind": "user"}]

        self.backend.chat_members = slow_members
        try:
            self.assertEqual(self.c._chat_members_cached("g_race", limit=100), [])
        finally:
            self.backend.chat_members = orig
        self.assertNotIn("g_race", self.c._members_cache)
        self.assertEqual(self.c.store.name("7099"), "")

    def test_a_send_that_may_have_gone_out_is_never_repeated(self):
        self.sign_in()
        self.backend.send_result = None
        args = {"chat": "c1", "text": "三点见"}
        for _ in range(2):
            with self.assertRaises(RpcError) as e:
                self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r1"})
            self.assertIn("不要重发", e.exception.message)
        self.assertEqual(len(self.backend.sent), 1)

    def test_a_send_that_raises_says_so_and_is_not_repeated(self):
        self.sign_in()
        self.backend.send_error = OSError("no route")
        with self.assertRaises(RpcError) as e:
            self.c.inbox_reply({"thread": "c1", "text": "好", "client_id": "k1"})
        self.assertIn("不要重发", e.exception.message)
        self.backend.send_error = None
        with self.assertRaises(RpcError):
            self.c.inbox_reply({"thread": "c1", "text": "好", "client_id": "k1"})
        self.assertEqual(self.backend.sent, [])

    def test_explicit_send_rejection_reports_reason_and_releases_dedup_key(self):
        self.sign_in()
        self.backend.send_error = SendRejectedError(code=230001, message="topic flag required")
        args = {"chat": "c1", "text": "新话题"}
        with self.assertRaises(RpcError) as e:
            self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r_rej"})
        self.assertIn("飞书拒收", e.exception.message)
        self.assertIn("code=230001", e.exception.message)
        self.assertIn("topic flag required", e.exception.message)
        self.assertIn("没有发出", e.exception.message)
        self.assertNotIn("不要重发", e.exception.message)
        self.assertFalse(self.c.store.claimed("action:r_rej"))

        # Once the rejection cause is fixed, the same request_id is not stuck and can succeed.
        self.backend.send_error = None
        self.assertEqual(
            self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r_rej"}),
            {"text": "已发出（m_new）。", "message_ref": "m_new"},
        )
        self.assertEqual(self.backend.sent, [("c1", "新话题", None)])

        # Same for inbox_reply: explicit rejection releases client_id so a retry succeeds.
        self.backend.send_error = SendRejectedError(code=4002, message="muted in group")
        with self.assertRaises(RpcError) as e:
            self.c.inbox_reply({"thread": "c1", "text": "回复", "client_id": "k_rej"})
        self.assertIn("飞书拒收", e.exception.message)
        self.assertIn("code=4002", e.exception.message)
        self.assertNotIn("不要重发", e.exception.message)
        self.assertFalse(self.c.store.claimed("reply:k_rej"))
        self.backend.send_error = None
        self.assertEqual(self.c.inbox_reply({"thread": "c1", "text": "回复", "client_id": "k_rej"}), {})
        self.assertEqual(len(self.backend.sent), 2)

    def test_a_reply_goes_out_once_per_client_id(self):
        self.sign_in()
        for _ in range(2):
            self.assertEqual(self.c.inbox_reply({"thread": "c1", "text": "好", "client_id": "k1"}), {})
        self.assertEqual(self.backend.sent, [("c1", "好", None)])

    def test_inbox_reply_forwards_explicit_mentions_and_refuses_invalid(self):
        self.sign_in()
        mentions = [{"id": "7001", "name": "Alice"}, {"id": "7002", "name": "Bob"}]
        self.assertEqual(self.c.inbox_reply({"thread": "c1", "text": "@Alice done, @Bob sync", "mentions": mentions, "client_id": "k_m1"}), {})
        self.assertEqual(self.backend.sent, [("c1", "@Alice done, @Bob sync", None, mentions)])
        for bad in ([{"id": "ou_wrong", "name": "Alice"}], [{"id": "7001", "name": "Charlie"}]):
            with self.assertRaises(RpcError) as e:
                self.c.inbox_reply({"thread": "c1", "text": "@Alice done", "mentions": bad, "client_id": "k_bad"})
            self.assertEqual(e.exception.code, "invalid_params")
        for masked in ("See `@Alice`", "```\n@Alice\n```", "[ping @Alice](https://example.com/a)"):
            with self.assertRaises(RpcError) as e:
                self.c.inbox_reply({"thread": "c1", "text": masked, "mentions": [{"id": "7001", "name": "Alice"}], "client_id": "k_masked"})
            self.assertEqual(e.exception.code, "invalid_params")
        self.assertEqual(len(self.backend.sent), 1)

    def test_a_reply_to_a_topic_stays_in_it(self):
        self.sign_in()
        self.c.on_message(message("m2", "g1", 2, kind="group", root="m1", in_topic=True))
        self.c.actions_do({"name": "larkx_send", "args": {"chat": "g1", "text": "好", "reply_to": "m2"}, "request_id": "r1"})
        self.assertEqual(self.backend.sent, [("g1", "好", "m1")])

    def test_inbox_reply_stays_in_the_topic_started_by_a_main_stream_quote(self):
        self.sign_in()
        base = time.time() - 60
        self.c.on_message(message("m_old", "g1", 1, kind="group", text="Earlier message", at=base))
        self.c.on_message(message("m_root", "g1", 2, kind="group", text="Main-stream quote", at=base + 1,
                                  root="m_old", parent="m_old", in_topic=False))
        self.c.on_message(message("m_child", "g1", -3, kind="group", text="Topic reply", at=base + 2,
                                  root="m_root", parent="m_root", in_topic=True))
        thing = self.thing("g1:m_root")
        self.assertEqual(thing["last"], "m_child")
        self.c.inbox_reply({"thread": thing["thread"], "last": thing["last"], "text": "Inbox reply", "client_id": "r1"})
        self.c.actions_do({"name": "larkx_send", "request_id": "r2",
                           "args": {"chat": "g1", "text": "Action reply", "reply_to": "m_root"}})
        self.assertEqual(self.backend.sent, [("g1", "Inbox reply", "m_root"), ("g1", "Action reply", "m_root")])

    def test_larkx_send_resolves_reply_to_using_topic_membership(self):
        self.sign_in()
        self.backend.is_thread_chat = lambda chat: chat == "g_topic"
        for target, expected_root in (
            (message("m_quote", "g1", 2, kind="group", root="m_old", in_topic=False), "m_quote"),
            (message("dm_quote", "c1", 2, root="dm_old", in_topic=None), "dm_quote"),
            (message("m_plain", "g1", 3, kind="group"), "m_plain"),
            (message("dm_legacy", "c1", -3, root="dm_root"), "dm_root"),
            (message("tg_reply", "g_topic", 2, kind="group", root="tg_root"), "tg_root"),
            (message("m_zero", "g1", 4, kind="group", root="0", in_topic=True), "m_zero"),
        ):
            with self.subTest(target=target["id"]):
                self.c.on_message(target)
                args = {"chat": target["chat"], "text": "Noted", "reply_to": target["id"]}
                self.c.actions_do({"name": "larkx_send", "args": args, "request_id": target["id"]})
                self.assertEqual(self.backend.sent[-1], (target["chat"], "Noted", expected_root))

    def test_larkx_send_reply_in_thread_forwarded_and_default_keeps_omitting_it(self):
        self.sign_in()
        self.c.on_message(message("m1", "g1", 1, kind="group", text="Topic root"))
        self.c.on_message(message("m2", "g1", -3, kind="group", text="Topic reply",
                                  root="m1", parent="m1", in_topic=True))
        args = {"chat": "g1", "text": "收到", "reply_to": "m2"}

        self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r_default"})
        call = self.backend.sent_calls[-1]
        self.assertEqual(call["root"], "m1")
        self.assertTrue(call["reply_in_thread"])
        self.assertFalse(call["reply_in_thread_given"])

        self.c.actions_do({"name": "larkx_send", "args": dict(args, reply_in_thread=False), "request_id": "r_quote"})
        call = self.backend.sent_calls[-1]
        self.assertEqual(call["root"], "m2")
        self.assertIs(call["reply_in_thread"], False)
        self.assertTrue(call["reply_in_thread_given"])
        self.assertEqual(self.backend.sent[-1], ("g1", "收到", "m2"))

        self.c.actions_do({"name": "larkx_send", "args": dict(args, reply_in_thread=True), "request_id": "r_thread"})
        call = self.backend.sent_calls[-1]
        self.assertEqual(call["root"], "m1")
        self.assertIs(call["reply_in_thread"], True)
        self.assertTrue(call["reply_in_thread_given"])

        card = self.c.actions_describe({"name": "larkx_send", "args": dict(args, reply_in_thread=False)})
        self.assertIn("回复：小明 的消息「Topic reply」（以引用回复发在主消息流里）", card["summary"])

    def test_larkx_send_reply_in_thread_must_be_a_boolean(self):
        self.sign_in()
        for i, value in enumerate(("false", 0, 1, None)):
            with self.subTest(value=value):
                args = {"chat": "c1", "text": "好", "reply_in_thread": value}
                with self.assertRaises(RpcError) as e:
                    self.c.actions_describe({"name": "larkx_send", "args": args})
                self.assertEqual(e.exception.code, "invalid_params")
                with self.assertRaises(RpcError) as e:
                    self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r_bad_%d" % i})
                self.assertEqual(e.exception.code, "invalid_params")
        self.assertEqual(self.backend.sent, [])

    def test_larkx_messages_includes_ids_and_topic_linkage_while_inbox_context_stays_clean(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group", text="周五开会吗"))
        self.c.on_message(message("m2", "g1", 2, kind="group", text="三点可以", root="m1", parent="m1"))
        self.c.on_message(message("m3", "g1", 3, kind="group", text="我也行", root="m1", parent="m2"))
        self.c.on_message(message("m4", "g1", 4, kind="group", text="附议", root="", parent="m1"))
        self.c.on_message(message("m5", "g1", 5, kind="group", text="收到", root="0", parent="0"))

        lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "g1"}})["text"].splitlines()
        self.assertEqual(len(lines), 5)
        self.assertTrue(lines[0].startswith("[id=m1] 小明（"))
        self.assertNotIn("root=", lines[0])
        self.assertNotIn("parent=", lines[0])
        self.assertTrue(lines[1].startswith("[id=m2 root=m1] 小明（"))
        self.assertNotIn("parent=", lines[1])
        self.assertTrue(lines[2].startswith("[id=m3 root=m1 parent=m2] 小明（"))
        self.assertTrue(lines[3].startswith("[id=m4 parent=m1] 小明（"))
        self.assertNotIn("root=", lines[3])
        self.assertTrue(lines[4].startswith("[id=m5] 小明（"))
        self.assertNotIn("root=", lines[4])
        self.assertNotIn("parent=", lines[4])

        # Inbox context keeps _line(m) clean without raw message or topic ids.
        context = self.thing("g1:m1")["context"]
        self.assertIn("周五开会吗", context)
        self.assertIn("我也行", context)
        self.assertNotIn("[id=", context)
        self.assertNotIn("root=", context)
        self.assertNotIn("parent=", context)

    def test_recalled_messages_are_marked_in_tools_and_thread_pages(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        recalled = message("m_rec", "g1", 1, kind="group", text="retained text")
        recalled["recalled"] = True
        self.c.on_message(recalled)
        self.c.on_message(message("m_ok", "g1", 2, kind="group", text="normal text"))

        lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "g1"}})["text"].splitlines()
        self.assertEqual(len(lines), 2)
        self.assertTrue(lines[0].startswith("[id=m_rec recalled=true] 小明（"))
        self.assertTrue(lines[1].startswith("[id=m_ok] 小明（"))
        context = self.c.tools_call({"name": "larkx_context", "args": {"chat": "g1", "message_id": "m_rec"}})["text"]
        self.assertIn(">>> [id=m_rec recalled=true] 小明（", context)
        self.assertNotIn("[id=m_ok recalled=true]", context)

        page = self.c.thread_page({"thread": "g1", "limit": 5})["messages"]
        by_id = {m["id"]: m for m in page}
        self.assertIs(by_id["m_rec"]["recalled"], True)
        self.assertNotIn("recalled", by_id["m_ok"])

        batches = self.c.archive_changes({"cursor": "", "limit": 20})["batches"]
        archived = {m["id"]: m for b in batches for m in b["messages"]}
        self.assertNotIn("recalled", archived["m_rec"])
        self.assertNotIn("recalled", archived["m_ok"])

    def test_larkx_messages_id_flows_into_larkx_send_reply_to(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group", text="周五开会吗"))
        self.c.on_message(message("m2", "g1", -3, kind="group", text="三点可以", root="m1", parent="m1", in_topic=True))

        text = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "g1"}})["text"]
        match = re.search(r"^\[id=([^\s\]]+)[^\]]*\] [^\n]*三点可以$", text, re.MULTILINE)
        self.assertIsNotNone(match)
        target_id = match.group(1)
        self.assertEqual(target_id, "m2")

        card = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "g1", "text": "收到", "reply_to": target_id}})
        self.assertIn("回复：小明 的消息「三点可以」（发在这条消息的话题里）", card["summary"])
        self.assertTrue(card["summary"].endswith("内容（全文）：\n收到"))

        self.c.actions_do({"name": "larkx_send", "args": {"chat": "g1", "text": "收到", "reply_to": target_id}, "request_id": "r_topic"})
        self.assertEqual(self.backend.sent, [("g1", "收到", "m1")])

    def test_tool_schemas_document_larkx_messages_ids_for_reply_to(self):
        tools = {t["name"]: t for t in self.c.tools_list({})["tools"]}
        self.assertIn("id", tools["larkx_messages"]["description"])
        self.assertIn("reply_to", tools["larkx_messages"]["description"])
        self.assertIn("my_reactions", tools["larkx_messages"]["description"])
        self.assertIn("larkx_message_emotions", tools["larkx_messages"]["description"])
        self.assertIn("my_reactions", tools["larkx_context"]["description"])
        self.assertIn("No participant identities", tools["larkx_message_emotions"]["description"])
        actions = {a["name"]: a for a in self.c.actions_list({})["tools"]}
        self.assertIn("larkx_messages", actions["larkx_send"]["input_schema"]["properties"]["reply_to"]["description"])
        thread_prop = actions["larkx_send"]["input_schema"]["properties"]["reply_in_thread"]
        self.assertEqual(thread_prop["type"], "boolean")
        self.assertIn("main chat stream", thread_prop["description"])
        instructions_path = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "assistant", "instructions.md")
        with open(instructions_path, encoding="utf-8") as fh:
            instructions = fh.read()
        self.assertIn("my_reactions", instructions)
        self.assertIn("larkx_message_emotions", instructions)

    def test_larkx_messages_shows_owner_reactions_and_reuses_fresh_cache(self):
        self.sign_in()
        self.backend.chats["c1"] = {"name": "小明", "last_position": 0}
        now = time.time()
        self.c.on_message(message("m1", "c1", 1, text="收到请回复", at=now - 30))
        self.c.on_message(message("m2", "c1", 2, text="补充说明", root="m1", parent="m1", at=now - 20))
        self.c.on_message(message("m3", "c1", 3, text="好的", at=now - 10))
        self.c.on_message(message("m4", "c1", 4, msg_type="SYSTEM", text="加入了会话", at=now - 5))
        self.backend.owner_reacted["m1"] = ["OK"]
        self.backend.owner_reacted["m2"] = ["OK", "THUMBSUP", "OK"]

        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(len(lines), 4)
        self.assertTrue(lines[0].startswith("[id=m1 my_reactions=OK] 小明（"))
        self.assertTrue(lines[1].startswith("[id=m2 root=m1 my_reactions=OK,THUMBSUP] 小明（"))
        self.assertTrue(lines[2].startswith("[id=m3] 小明（"))
        self.assertNotIn("my_reactions=", lines[2])
        self.assertTrue(lines[3].startswith("[id=m4] 系统（"))
        self.assertNotIn("my_reactions=", lines[3])
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertEqual(set(self.backend.reaction_lookups[0]), {"m1", "m2", "m3"})

        # A second read within the freshness TTL hits the SQLite cache with no extra network lookup.
        with mock.patch("larkx_persona.connector.time.time", return_value=now + 30):
            cached_lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(cached_lines, lines)
        self.assertEqual(len(self.backend.reaction_lookups), 1)

        # Once stale, online refresh picks up added and removed reactions.
        self.backend.owner_reacted["m1"] = []
        self.backend.owner_reacted["m3"] = ["DONE"]
        with mock.patch("larkx_persona.connector.time.time", return_value=now + 1000):
            refreshed = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertTrue(refreshed[0].startswith("[id=m1] 小明（"))
        self.assertNotIn("my_reactions=", refreshed[0])
        self.assertTrue(refreshed[2].startswith("[id=m3 my_reactions=DONE] 小明（"))

    def test_cached_typing_standard_reaction_is_preserved_in_owner_reactions(self):
        self.sign_in()
        now = time.time()
        self.c.on_message(message("m1", "c1", 1, text="收到请回复", at=now - 30))
        self.c.store._db.execute("INSERT INTO reactions (account, id, mine, checked_at) VALUES (?, ?, ?, ?)",
                                 (ME, "m1", json.dumps(["Typing", "OK", "DONE"]), now))
        self.c.store._db.commit()
        self.assertEqual(self.c.store.owner_reactions(["m1"], account=ME), {"m1": (["Typing", "OK", "DONE"], now)})
        self.c.store.set_owner_reactions("m2", ["Typing", "THUMBSUP"], now, account=ME)
        self.assertEqual(self.c.store.owner_reactions(["m2"], account=ME), {"m2": (["Typing", "THUMBSUP"], now)})

        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
            thing = self.thing("c1")
        self.assertTrue(lines[0].startswith("[id=m1 my_reactions=Typing,OK,DONE] "))
        self.assertEqual(thing["owner_response"],
                         {"kind": "reaction", "reaction": "Typing", "on": "m1", "position": "reaction:m1:Typing"})
        self.assertEqual(self.backend.reaction_lookups, [])

    def test_cached_typing_only_standard_reaction_is_reported(self):
        self.sign_in()
        now = time.time()
        self.c.on_message(message("m1", "c1", 1, text="收到请回复", at=now - 30))
        self.c.store._db.execute("INSERT INTO reactions (account, id, mine, checked_at) VALUES (?, ?, ?, ?)",
                                 (ME, "m1", json.dumps(["Typing"]), now))
        self.c.store._db.commit()

        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
            thing = self.thing("c1")
        self.assertTrue(lines[0].startswith("[id=m1 my_reactions=Typing] "))
        self.assertEqual(thing["owner_response"],
                         {"kind": "reaction", "reaction": "Typing", "on": "m1", "position": "reaction:m1:Typing"})
        self.assertEqual(self.backend.reaction_lookups, [])

    def test_logout_and_account_switch_do_not_leak_cached_typing_reaction(self):
        self.backend.account = {"id": "u_acct_a", "name": "Account A"}
        self.sign_in()
        self.assertEqual(self.c._account_id, "u_acct_a")
        gen_a = self.c._account_gen
        now = time.time()
        self.c.on_message(message("m1", "c1", 1, text="收到请回复", at=now - 30))
        self.backend.owner_reacted["m1"] = ["Typing"]
        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            lines_a = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
            thing_a = self.thing("c1")
        self.assertTrue(lines_a[0].startswith("[id=m1 my_reactions=Typing] "))
        self.assertEqual(thing_a["owner_response"],
                         {"kind": "reaction", "reaction": "Typing", "on": "m1", "position": "reaction:m1:Typing"})
        self.assertEqual(self.c.store.owner_reactions(["m1"], account="u_acct_a"), {"m1": (["Typing"], now)})

        # Real logout clears owner reaction cache, account identity, and advances generation.
        self.c.logout({})
        gen_out = self.c._account_gen
        self.assertEqual(self.c._account_id, "")
        self.assertGreater(gen_out, gen_a)
        self.assertEqual(self.c.store._db.execute("SELECT COUNT(*) FROM reactions").fetchone()[0], 0)

        self.backend.owner_reacted.clear()
        self.backend.reaction_lookups.clear()
        self.backend.account = {"id": "u_acct_b", "name": "Account B"}
        self.sign_in()
        self.assertEqual(self.c._account_id, "u_acct_b")
        self.assertGreater(self.c._account_gen, gen_out)
        with mock.patch("larkx_persona.connector.time.time", return_value=now + 1):
            lines_b = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
            thing_b = self.thing("c1")
        self.assertNotIn("my_reactions=", lines_b[0])
        self.assertNotIn("owner_response", thing_b)
        self.assertEqual(self.backend.reaction_lookups, [["m1"]])

    def test_same_account_logout_and_relogin_clears_cached_typing_reaction(self):
        self.backend.account = {"id": "u_acct_a", "name": "Account A"}
        self.sign_in()
        self.assertEqual(self.c._account_id, "u_acct_a")
        gen_1 = self.c._account_gen
        now = time.time()
        self.c.on_message(message("m1", "c1", 1, text="收到请回复", at=now - 30))
        self.backend.owner_reacted["m1"] = ["Typing"]
        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            lines_1 = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertTrue(lines_1[0].startswith("[id=m1 my_reactions=Typing] "))

        self.c.logout({})
        gen_out = self.c._account_gen
        self.assertGreater(gen_out, gen_1)
        self.assertEqual(self.c.store._db.execute("SELECT COUNT(*) FROM reactions").fetchone()[0], 0)

        self.backend.owner_reacted.clear()
        self.backend.reaction_lookups.clear()
        self.sign_in()
        self.assertEqual(self.c._account_id, "u_acct_a")
        self.assertGreater(self.c._account_gen, gen_out)
        with mock.patch("larkx_persona.connector.time.time", return_value=now + 1):
            lines_2 = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
            thing_2 = self.thing("c1")
        self.assertNotIn("my_reactions=", lines_2[0])
        self.assertNotIn("owner_response", thing_2)
        self.assertEqual(self.backend.reaction_lookups, [["m1"]])

    def test_legacy_reactions_table_without_account_migrates_without_reusing_unowned_rows(self):
        with tempfile.TemporaryDirectory() as d:
            db_path = os.path.join(d, "legacy.db")
            raw = sqlite3.connect(db_path)
            raw.executescript("""
                CREATE TABLE reactions (id TEXT PRIMARY KEY, mine TEXT NOT NULL DEFAULT '[]', checked_at REAL NOT NULL DEFAULT 0);
                INSERT INTO reactions VALUES ('m1', '["Typing"]', 1800000000.0);
            """)
            raw.commit()
            raw.close()
            migrated = Store(db_path)
            self.addCleanup(migrated.close)
            cols = {r["name"] for r in migrated._db.execute("PRAGMA table_info(reactions)")}
            self.assertIn("account", cols)
            self.assertEqual(migrated.owner_reactions(["m1"], account=ME), {})
            migrated.set_owner_reactions("m1", ["Typing"], 1800000010.0, account="u_acct_a")
            self.assertEqual(migrated.owner_reactions(["m1"], account="u_acct_a"), {"m1": (["Typing"], 1800000010.0)})
            self.assertEqual(migrated.owner_reactions(["m1"], account="u_acct_b"), {})

    def test_in_flight_reaction_refresh_vs_logout_and_relogin_or_switch_is_atomic(self):
        now = time.time()
        self.c.on_message(message("m1", "c1", 1, text="收到请回复", at=now - 30))

        for mode, next_account, fail_lookup in (
            ("same_account_relogin", {"id": "u_acct_a", "name": "Account A"}, False),
            ("different_account_switch", {"id": "u_acct_b", "name": "Account B"}, False),
            ("error_fallback_after_logout", {"id": "u_acct_b", "name": "Account B"}, True),
        ):
            with self.subTest(mode=mode):
                self.backend.account = {"id": "u_acct_a", "name": "Account A"}
                self.sign_in()
                self.assertEqual(self.c._account_id, "u_acct_a")
                gen_before = self.c._account_gen
                if fail_lookup:
                    # Seed a stale cached Typing reaction for u_acct_a so error fallback would return it if unfenced.
                    self.c.store.set_owner_reactions("m1", ["Typing"], now - 300, account="u_acct_a")

                entered, release = threading.Event(), threading.Event()
                lock_free_during_network = []
                worker_result = []

                def slow_lookup(ids):
                    # Verify self._lock is NOT held during the network call.
                    acquired = self.c._lock.acquire(blocking=False)
                    if acquired:
                        self.c._lock.release()
                    lock_free_during_network.append(acquired)
                    entered.set()
                    if not release.wait(5):
                        raise TimeoutError("barrier timed out")
                    if fail_lookup:
                        raise HTTPReactionError(status_code=503)
                    return {"m1": ["Typing"]}

                def run_read():
                    worker_result.append(self.c._read_owner_reactions([self.c.store.message("m1")], now))

                with mock.patch.object(self.backend, "owner_reactions", side_effect=slow_lookup):
                    t = threading.Thread(target=run_read, daemon=True)
                    t.start()
                    self.assertTrue(entered.wait(5))
                    # Logout clears table and advances generation; then re-login or switch account.
                    self.c.logout({})
                    self.assertEqual(self.c.store._db.execute("SELECT COUNT(*) FROM reactions").fetchone()[0], 0)
                    self.backend.account = next_account
                    self.sign_in()
                    self.assertEqual(self.c._account_id, next_account["id"])
                    self.assertGreater(self.c._account_gen, gen_before)
                    release.set()
                    t.join(5)
                    self.assertFalse(t.is_alive())

                self.assertEqual(lock_free_during_network, [True])
                self.assertEqual(worker_result, [{}])
                self.assertEqual(self.c.store._db.execute("SELECT COUNT(*) FROM reactions").fetchone()[0], 0)
                self.assertEqual(self.c.store.owner_reactions(["m1"], account="u_acct_a"), {})
                self.assertEqual(self.c.store.owner_reactions(["m1"], account="u_acct_b"), {})

    def test_direct_account_switch_during_login_window_never_writes_new_account_typing_to_old_account(self):
        self.backend.account = {"id": "u_acct_a", "name": "Account A"}
        self.sign_in()
        self.assertEqual(self.c._account_id, "u_acct_a")
        gen_a = self.c._account_gen
        now = time.time()
        self.c.on_message(message("m1", "c1", 1, text="收到请回复", at=now - 30))

        # Prepare direct A -> B sign-in (without prior logout): B has Typing on m1.
        self.backend.account = {"id": "u_acct_b", "name": "Account B"}
        self.backend.owner_reacted["m1"] = ["Typing"]
        self.backend.reaction_lookups.clear()
        self.backend.poll = "done"

        paused_after_finish, resume_login = threading.Event(), threading.Event()
        orig_save = self.c._save_credentials
        login_errors = []

        def pause_before_begin(saved):
            orig_save(saved)
            paused_after_finish.set()
            if not resume_login.wait(5):
                raise TimeoutError("login barrier timed out")

        def run_switch():
            try:
                self.c.login_step({"step": "scan"})
            except Exception as err:
                login_errors.append(err)

        with mock.patch.object(self.c, "_save_credentials", side_effect=pause_before_begin):
            t = threading.Thread(target=run_switch, daemon=True)
            t.start()
            self.assertTrue(paused_after_finish.wait(5))
            # Between backend.login_finish() and _begin(B): old session A is already invalidated.
            self.assertEqual(self.c._account_id, "")
            self.assertFalse(self.c._signed_in)
            self.assertGreater(self.c._account_gen, gen_a)
            with mock.patch("larkx_persona.connector.time.time", return_value=now):
                mid_lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
                mid_thing = self.thing("c1")
            self.assertNotIn("my_reactions=", mid_lines[0])
            self.assertNotIn("owner_response", mid_thing)
            self.assertEqual(self.backend.reaction_lookups, [])
            self.assertEqual(self.c.store.owner_reactions(["m1"], account="u_acct_a"), {})
            resume_login.set()
            t.join(5)
            self.assertFalse(t.is_alive())
        self.assertEqual(login_errors, [])
        self.assertEqual(self.c._account_id, "u_acct_b")

        # Switching back to A (with A having no reactions) never surfaces B's Typing.
        self.backend.account = {"id": "u_acct_a", "name": "Account A"}
        self.backend.owner_reacted.clear()
        self.backend.reaction_lookups.clear()
        self.sign_in()
        self.assertEqual(self.c._account_id, "u_acct_a")
        with mock.patch("larkx_persona.connector.time.time", return_value=now + 1):
            back_lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
            back_thing = self.thing("c1")
        self.assertNotIn("my_reactions=", back_lines[0])
        self.assertNotIn("owner_response", back_thing)
        self.assertEqual(self.backend.reaction_lookups, [["m1"]])

    def test_larkx_messages_degrades_gracefully_offline_and_on_reaction_lookup_errors(self):
        self.sign_in()
        now = time.time()
        self.c.on_message(message("m1", "c1", 1, text="先确认一下", at=now - 60))
        self.c.on_message(message("m2", "c1", 2, text="还有一条", at=now - 30))
        self.c.store.set_owner_reactions("m1", ["OK"], now - 300, account=ME)

        # Disconnected/expired session for the same account: reads local SQLite cache without calling the backend.
        self.c._signed_in = False
        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            offline = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(self.backend.reaction_lookups, [])
        self.assertTrue(offline[0].startswith("[id=m1 my_reactions=OK] "))
        self.assertTrue(offline[1].startswith("[id=m2] "))
        self.assertNotIn("my_reactions=", offline[1])

        # Signed in with upstream failure: degrades to cached reactions and honors shared backoff.
        self.c._signed_in = True
        self.backend.reaction_error = HTTPReactionError(status_code=503)
        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            degraded = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertTrue(degraded[0].startswith("[id=m1 my_reactions=OK] "))
        self.assertTrue(degraded[1].startswith("[id=m2] "))

        # Immediate retry stays inside backoff window with no second network call.
        with mock.patch("larkx_persona.connector.time.time", return_value=now + 10):
            during_backoff = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertTrue(during_backoff[0].startswith("[id=m1 my_reactions=OK] "))

        # Once backoff elapses and upstream recovers, the new reaction appears.
        self.backend.reaction_error = None
        self.backend.owner_reacted["m1"] = ["OK"]
        self.backend.owner_reacted["m2"] = ["THUMBSUP"]
        with mock.patch("larkx_persona.connector.time.time", return_value=now + 30):
            recovered = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertTrue(recovered[1].startswith("[id=m2 my_reactions=THUMBSUP] "))

    def test_larkx_messages_caps_reaction_refresh_and_hides_other_participants(self):
        self.sign_in()
        now = time.time()
        for i in range(1, 26):
            self.c.on_message(message("m%02d" % i, "c1", i, text="msg %d" % i, at=now - 100 + i))
        self.backend.owner_reacted["m25"] = ["OK", "bad key]", "u_other:THUMBSUP"]

        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            text = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1", "limit": 50}})["text"]
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertEqual(len(self.backend.reaction_lookups[0]), 20)
        # Prioritizes the newest 20 messages within the per-call cap.
        self.assertIn("m25", self.backend.reaction_lookups[0])
        self.assertNotIn("m01", self.backend.reaction_lookups[0])
        # Only valid owner reaction keys appear; unsafe tokens and participant IDs never leak.
        last_line = text.splitlines()[-1]
        self.assertTrue(last_line.startswith("[id=m25 my_reactions=OK] "))
        self.assertNotIn("bad key", last_line)
        self.assertNotIn("u_other", last_line)
        self.assertNotIn("u_a", last_line)
        self.assertNotIn(ME, last_line)

    def test_larkx_messages_ids_fetches_only_missing_same_chat_rows(self):
        self.sign_in()
        now = time.time()
        self.c.on_message(message("m1", "c1", 2, text="第一条", at=now - 20))
        self.backend.owner_reacted["m3"] = ["OK"]
        self.backend.messages_by_ids = mock.Mock(return_value=[
            message("m3", "c1", 3, text="第三条", at=now - 5),
            message("m_other", "c2", 1, text="别的会话", at=now - 4),
        ])
        text = self.c.tools_call({"name": "larkx_messages", "args": {
            "chat": "c1", "ids": ["m3", "m1", "m2", "m_other"],
        }})["text"]
        self.backend.messages_by_ids.assert_called_once_with("c1", ["m3", "m2", "m_other"])
        lines = text.splitlines()
        self.assertEqual(len(lines), 2)
        self.assertTrue(lines[0].startswith("[id=m1] 小明（"))
        self.assertTrue(lines[1].startswith("[id=m3 my_reactions=OK] 小明（"))
        self.assertIsNotNone(self.c.store.message("m3"))
        self.assertIsNone(self.c.store.message("m_other"))

        only_known = self.c.tools_call({"name": "larkx_messages", "args": {
            "chat": "c1", "ids": ["m1"],
        }})["text"]
        self.backend.messages_by_ids.assert_called_once()
        self.assertTrue(only_known.startswith("[id=m1] "))

        self.backend.messages_by_ids.return_value = []
        self.assertEqual(
            self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1", "ids": ["gone"]}})["text"],
            "这个会话里没有找到这些消息。")
        for bad in ([], ["ok", 2], [" "], ["m%d" % i for i in range(51)]):
            with self.subTest(bad=bad):
                with self.assertRaises(RpcError) as ctx:
                    self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1", "ids": bad}})
                self.assertEqual(ctx.exception.code, "invalid_params")

    def test_larkx_messages_unread_uses_read_position_and_unread_count(self):
        now = time.time()
        self.c.store.upsert_feed_chat({
            "id": "c1", "name": "小明", "kind": "dm", "mute": "normal",
            "unread": 2, "read_position": 2, "last_position": 5, "last_at": now,
        }, now)
        for pos in (1, 2, 3, 4, 5):
            kind = "SYSTEM" if pos == 4 else "TEXT"
            self.c.store.add_message(message("m%d" % pos, "c1", pos, text="msg %d" % pos, msg_type=kind),
                                     "系统" if kind == "SYSTEM" else "小明", False, history_only=True)
        lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1", "unread": True}})["text"].splitlines()
        self.assertEqual([line.split("]")[0] for line in lines], ["[id=m3", "[id=m5"])
        limited = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1", "unread": True, "limit": 1}})["text"]
        self.assertTrue(limited.startswith("[id=m5] "))

        # Without a read position, the newest unread count non-system messages are returned, bounded by limit.
        self.c.store.upsert_feed_chat({
            "id": "c2", "name": "小红", "kind": "dm", "mute": "normal",
            "unread": 2, "read_position": 0, "last_position": 4, "last_at": now,
        }, now)
        for pos in (1, 2, 3, 4):
            kind = "SYSTEM" if pos == 4 else "TEXT"
            self.c.store.add_message(message("n%d" % pos, "c2", pos, text="msg %d" % pos, msg_type=kind),
                                     "系统" if kind == "SYSTEM" else "小红", False, history_only=True)
        newest = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c2", "unread": True}})["text"].splitlines()
        self.assertEqual([line.split("]")[0] for line in newest], ["[id=n2", "[id=n3"])
        bounded = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c2", "unread": True, "limit": 1}})["text"]
        self.assertTrue(bounded.startswith("[id=n3] "))

        self.c.store.upsert_feed_chat({
            "id": "c3", "name": "小刚", "kind": "dm", "mute": "normal",
            "unread": 0, "read_position": 0, "last_position": 0, "last_at": now,
        }, now)
        self.assertEqual(
            self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c3", "unread": True}})["text"],
            "这个会话没有未读消息。")

    def test_larkx_messages_unread_excludes_own_messages(self):
        now = time.time()
        self.c.store.upsert_feed_chat({
            "id": "g1", "name": "项目群", "kind": "group", "mute": "normal",
            "unread": 2, "read_position": 10, "last_position": 12, "last_at": now,
        }, now)
        self.c.store.add_message(message("m10", "g1", 10, kind="group", text="已读", at=now - 300),
                                 "小明", False, history_only=True)
        self.c.store.add_message(message("mine_main", "g1", 11, kind="group", text="我发的", at=now - 200),
                                 "我", True, history_only=True)
        self.c.store.add_message(message("mine_topic", "g1", -3, kind="group", text="我在话题里的回复", root="m10",
                                         at=now - 100, in_topic=True), "我", True, history_only=True)
        self.c.store.add_message(message("t_new", "g1", -3, kind="group", text="新话题回复", root="m10",
                                         at=now - 50, in_topic=True), "小明", False, history_only=True)
        lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "g1", "unread": True}})["text"].splitlines()
        self.assertEqual(len(lines), 1)
        self.assertTrue(lines[0].startswith("[id=t_new "))

        # Without a read position, the newest unread count incoming messages are returned; own replies never count.
        self.c.store.upsert_feed_chat({
            "id": "c2", "name": "小红", "kind": "dm", "mute": "normal",
            "unread": 2, "read_position": 0, "last_position": 0, "last_at": now,
        }, now)
        self.c.store.add_message(message("n1", "c2", 1, text="收到的", at=now - 300, kind="dm"), "小红", False,
                                 history_only=True)
        self.c.store.add_message(message("n2", "c2", 2, text="我回的", at=now - 10, kind="dm"), "我", True,
                                 history_only=True)
        lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c2", "unread": True}})["text"].splitlines()
        self.assertEqual([line.split("]")[0] for line in lines], ["[id=n1"])

    def test_larkx_messages_unread_includes_topic_replies_by_activity_time(self):
        now = time.time()
        self.c.store.upsert_feed_chat({
            "id": "g1", "name": "项目群", "kind": "group", "mute": "normal",
            "unread": 2, "read_position": 10, "last_position": 11, "last_at": now,
        }, now)
        self.c.store.add_message(message("m10", "g1", 10, kind="group", text="主会话", at=now - 300),
                                 "小明", False, history_only=True)
        self.c.store.add_message(message("t_old", "g1", -3, kind="group", text="旧话题回复", root="m1",
                                         at=now - 400, in_topic=True), "小明", False, history_only=True)
        self.c.store.add_message(message("t_new", "g1", -3, kind="group", text="新话题回复", root="m1",
                                         at=now - 100, in_topic=True), "小明", False, history_only=True)
        self.c.store.add_message(message("m11", "g1", 11, kind="group", text="主会话新消息", at=now - 50),
                                 "小明", False, history_only=True)
        # The topic reply newer than the read boundary counts alongside the main-chat message after read_position.
        lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "g1", "unread": True}})["text"].splitlines()
        self.assertEqual(len(lines), 2)
        self.assertTrue(lines[0].startswith("[id=t_new root=m1] "))
        self.assertTrue(lines[1].startswith("[id=m11] "))
        limited = self.c.tools_call({"name": "larkx_messages", "args": {
            "chat": "g1", "unread": True, "limit": 1,
        }})["text"]
        self.assertTrue(limited.startswith("[id=m11] "))

        # A chat whose only unread activity is a topic reply is not reported as having no unread messages.
        self.c.store.upsert_feed_chat({
            "id": "g2", "name": "话题群", "kind": "group", "mute": "normal",
            "unread": 1, "read_position": 10, "last_position": 10, "last_at": now,
        }, now)
        self.c.store.add_message(message("m20", "g2", 10, kind="group", text="主会话", at=now - 300),
                                 "小明", False, history_only=True)
        self.c.store.add_message(message("t2", "g2", 0, kind="group", text="话题回复", root="m20",
                                         at=now - 60, in_topic=True), "小明", False, history_only=True)
        only_topic = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "g2", "unread": True}})["text"]
        self.assertTrue(only_topic.startswith("[id=t2 "))

        # Without a read position, activity time ranks topic replies ahead of older main-chat messages.
        self.c.store.upsert_feed_chat({
            "id": "g3", "name": "另一个群", "kind": "group", "mute": "normal",
            "unread": 2, "read_position": 0, "last_position": 2, "last_at": now,
        }, now)
        for mid, at in (("a1", now - 200), ("a2", now - 150)):
            self.c.store.add_message(message(mid, "g3", int(mid[1:]), kind="group", text=mid, at=at),
                                     "小明", False, history_only=True)
        for mid, at in (("b1", now - 50), ("b2", now - 20)):
            self.c.store.add_message(message(mid, "g3", -3, kind="group", text=mid, root="a1", at=at,
                                             in_topic=True), "小明", False, history_only=True)
        ranked = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "g3", "unread": True}})["text"].splitlines()
        self.assertEqual(len(ranked), 2)
        self.assertTrue(ranked[0].startswith("[id=b1 root=a1] "))
        self.assertTrue(ranked[1].startswith("[id=b2 root=a1] "))

    def test_larkx_messages_unread_fetches_missing_history_before_reporting_none(self):
        self.sign_in()
        now = time.time()
        self.backend.older = {3: message("m3", "c1", 3, text="第三条", at=now - 20),
                              4: message("m4", "c1", 4, text="第四条", at=now - 10)}
        calls = []
        self.backend.history = lambda chat, positions: calls.append((chat, list(positions))) or [
            self.backend.older[p] for p in positions if p in self.backend.older]
        self.c.store.upsert_feed_chat({
            "id": "c1", "name": "小明", "kind": "dm", "mute": "normal",
            "unread": 2, "read_position": 2, "last_position": 4, "last_at": now,
        }, now)
        for pos in (1, 2):
            self.c.store.add_message(message("m%d" % pos, "c1", pos, text="旧 %d" % pos, at=now - 60 + pos),
                                     "小明", False, history_only=True)
        lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1", "unread": True}})["text"].splitlines()
        self.assertEqual([line.split("]")[0] for line in lines], ["[id=m3", "[id=m4"])
        self.assertEqual(calls, [("c1", [3, 4])])
        self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1", "unread": True}})
        self.assertEqual(len(calls), 1)

    def test_larkx_messages_unread_backfills_partially_cached_history(self):
        self.sign_in()
        now = time.time()
        self.backend.older = {
            1: message("n1", "c4", 1, text="已读", at=now - 60),
            3: message("n3", "c4", 3, text="第三条", at=now - 20),
            4: message("n4", "c4", 4, text="第四条", at=now - 10),
        }
        calls = []
        self.backend.history = lambda chat, positions: calls.append((chat, list(positions))) or [
            self.backend.older[p] for p in positions if p in self.backend.older]
        self.c.store.upsert_feed_chat({
            "id": "c4", "name": "小刚", "kind": "dm", "mute": "normal",
            "unread": 3, "read_position": 1, "last_position": 4, "last_at": now,
        }, now)
        self.c.store.add_message(message("n2", "c4", 2, text="第二条", at=now - 30),
                                 "小刚", False, history_only=True)
        lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c4", "unread": True}})["text"].splitlines()
        self.assertEqual([line.split("]")[0] for line in lines], ["[id=n2", "[id=n3", "[id=n4"])
        self.assertEqual(calls, [("c4", [1, 3, 4])])

    def test_larkx_messages_unread_fetches_exact_read_boundary_behind_latest_window(self):
        self.sign_in()
        now = time.time()
        calls = []
        self.backend.older = {
            5: message("m5", "g_far", 5, kind="group", text="已读到这条", at=now - 100),
        }
        self.backend.history = lambda chat, positions: calls.append((chat, list(positions))) or [
            self.backend.older[p] for p in positions if p in self.backend.older]
        self.c.store.upsert_feed_chat({
            "id": "g_far", "name": "大群", "kind": "group", "mute": "normal",
            "unread": 2, "read_position": 5, "last_position": 90, "last_at": now,
        }, now)
        self.c.store.add_message(message("old_read", "g_far", 2, kind="group", text="更早的已读",
                                         at=now - 1000), "小明", False, history_only=True)
        self.c.store.add_message(message("t_read", "g_far", -1, kind="group", text="已读过的话题回复",
                                         root="old_read", at=now - 300, in_topic=True),
                                 "小明", False, history_only=True)
        self.c.store.add_message(message("t_unread", "g_far", -1, kind="group", text="新话题回复",
                                         root="m5", at=now - 50, in_topic=True),
                                 "小明", False, history_only=True)
        lines = self.c.tools_call({"name": "larkx_messages", "args": {
            "chat": "g_far", "unread": True,
        }})["text"].splitlines()
        self.assertEqual(calls, [("g_far", [5] + list(range(41, 91)))])
        self.assertEqual(len(lines), 1)
        self.assertTrue(lines[0].startswith("[id=t_unread "))

    def test_larkx_messages_unread_distinguishes_incomplete_cache_from_read_chat(self):
        self.sign_in()
        now = time.time()
        calls = []
        self.backend.history = lambda chat, positions: calls.append((chat, list(positions))) or []
        self.c.store.upsert_feed_chat({
            "id": "c2", "name": "小红", "kind": "dm", "mute": "normal",
            "unread": 2, "read_position": 1, "last_position": 3, "last_at": now,
        }, now)
        self.c.store.add_message(message("r1", "c2", 1, text="旧消息", at=now - 60),
                                 "小红", False, history_only=True)
        out = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c2", "unread": True}})["text"]
        self.assertEqual(out, "这个会话有 2 条未读消息，但本地还没有同步到。")
        self.assertEqual(calls, [("c2", [2, 3])])

        self.c.store.upsert_feed_chat({
            "id": "c3", "name": "小刚", "kind": "dm", "mute": "normal",
            "unread": 0, "read_position": 0, "last_position": 0, "last_at": now,
        }, now)
        self.assertEqual(
            self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c3", "unread": True}})["text"],
            "这个会话没有未读消息。")
        self.assertEqual(len(calls), 1)

    def test_larkx_messages_thread_reply_count_adds_metadata_and_degrades(self):
        self.sign_in()
        now = time.time()
        self.c.on_message(message("m1", "g1", 1, kind="group", text="话题根", at=now - 30))
        self.c.on_message(message("m2", "g1", 2, kind="group", text="话题回复", root="m1", parent="m1",
                                  in_topic=True, at=now - 20))
        self.c.on_message(message("m3", "g1", 3, kind="group", text="另一个话题根", root="m3", at=now - 10))
        self.backend.thread_reply_counts = mock.Mock(return_value={"m1": 2, "m3": 5})
        lines = self.c.tools_call({"name": "larkx_messages", "args": {
            "chat": "g1", "thread_reply_count": True,
        }})["text"].splitlines()
        self.backend.thread_reply_counts.assert_called_once_with(["m1", "m3"])
        self.assertTrue(lines[0].startswith("[id=m1 replies=2] 小明（"))
        self.assertTrue(lines[1].startswith("[id=m2 root=m1] 小明（"))
        self.assertNotIn("replies=", lines[1])
        self.assertTrue(lines[2].startswith("[id=m3 replies=5] 小明（"))

        self.backend.thread_reply_counts.reset_mock()
        plain = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "g1"}})["text"]
        self.backend.thread_reply_counts.assert_not_called()
        self.assertNotIn("replies=", plain)

        self.backend.thread_reply_counts = mock.Mock(side_effect=RuntimeError("boom"))
        degraded = self.c.tools_call({"name": "larkx_messages", "args": {
            "chat": "g1", "thread_reply_count": True, "ids": ["m3"],
        }})["text"]
        self.assertTrue(degraded.startswith("[id=m3] "))
        self.assertTrue(any("fetching thread reply counts failed: RuntimeError" in line for line in self.hub.logs))

    def test_larkx_messages_thread_reply_count_queries_root_ids_without_topic_root(self):
        self.sign_in()
        now = time.time()
        self.c.on_message(message("r1", "g1", 1, kind="group", text="普通群话题根", at=now - 30))
        self.c.on_message(message("m_plain", "g1", 2, kind="group", text="普通消息", at=now - 20))
        self.c.on_message(message("s1", "g1", 3, kind="group", text="系统消息", msg_type="SYSTEM",
                                  at=now - 10))
        self.backend.thread_reply_counts = mock.Mock(
            return_value={"r1": 3, "m_plain": 0})
        lines = self.c.tools_call({"name": "larkx_messages", "args": {
            "chat": "g1", "thread_reply_count": True,
        }})["text"].splitlines()
        self.backend.thread_reply_counts.assert_called_once_with(["r1", "m_plain"])
        by_id = {line.split("]")[0]: line for line in lines}
        self.assertTrue(by_id["[id=r1 replies=3"].startswith("[id=r1 replies=3] "))
        self.assertNotIn("replies=", by_id["[id=m_plain"])
        self.assertNotIn("replies=", by_id["[id=s1"])
        self.assertNotIn("replies=0", "\n".join(lines))

        self.backend.thread_reply_counts.reset_mock()
        found = self.c.tools_call({"name": "larkx_messages", "args": {
            "chat": "g1", "ids": ["r1"], "thread_reply_count": True,
        }})["text"]
        self.backend.thread_reply_counts.assert_called_once_with(["r1"])
        self.assertTrue(found.startswith("[id=r1 replies=3] "))

        self.backend.thread_reply_counts.reset_mock()
        plain = self.c.tools_call({"name": "larkx_messages", "args": {
            "chat": "g1", "thread_reply_count": False,
        }})["text"]
        self.backend.thread_reply_counts.assert_not_called()
        self.assertNotIn("replies=", plain)

    def test_larkx_chat_info_combines_local_and_remote_metadata(self):
        self.sign_in()
        now = time.time()
        self.c.store.upsert_feed_chat({
            "id": "c1", "name": "旧名字", "kind": "group", "mute": "normal",
            "unread": 3, "read_position": 8, "last_position": 10, "last_at": now,
        }, now)
        self.backend.chats["c1"] = {"name": "项目群", "kind": "group", "mute": "muted",
                                    "last_position": 12, "members": 5}
        out = self.c.tools_call({"name": "larkx_chat_info", "args": {"chat": "c1"}})["text"]
        self.assertEqual(out.splitlines(), [
            "name: 项目群", "kind: group", "members: 5", "mute: muted", "unread: 3", "last_position: 12",
        ])

        self.c.store.upsert_feed_chat({
            "id": "c2", "name": "本地会话", "kind": "dm", "mute": "muted",
            "unread": 1, "read_position": 1, "last_position": 2, "last_at": now,
        }, now)
        local_only = self.c.tools_call({"name": "larkx_chat_info", "args": {"chat": "c2"}})["text"]
        self.assertEqual(local_only.splitlines(), [
            "name: 本地会话", "kind: dm", "mute: muted", "unread: 1", "last_position: 2",
        ])

        self.c.store.upsert_feed_chat({
            "id": "c3", "name": "话题大群", "kind": "group", "mute": "normal",
            "unread": 0, "read_position": 0, "last_position": 900, "last_at": now,
        }, now)
        self.backend.chats["c3"] = {"name": "话题大群", "kind": "group", "mute": "muted",
                                    "last_position": 0, "unread": 25}
        live_unread = self.c.tools_call({"name": "larkx_chat_info", "args": {"chat": "c3"}})["text"]
        self.assertEqual(live_unread.splitlines(), [
            "name: 话题大群", "kind: group", "mute: muted", "unread: 25", "last_position: 900",
        ])

        with self.assertRaises(RpcError) as ctx:
            self.c.tools_call({"name": "larkx_chat_info", "args": {"chat": "unknown_chat"}})
        self.assertEqual(ctx.exception.code, "invalid_params")

    def test_larkx_chat_info_keeps_local_bot_and_official_kinds(self):
        self.sign_in()
        now = time.time()
        for chat_id, local_kind in (("bot1", "bot"), ("official1", "official")):
            self.c.store.upsert_feed_chat({
                "id": chat_id, "name": "服务号", "kind": local_kind, "mute": "normal",
                "unread": 0, "read_position": 0, "last_position": 1, "last_at": now,
            }, now)
            self.backend.chats[chat_id] = {"name": "服务号", "kind": "dm", "mute": "normal", "last_position": 1}
            out = self.c.tools_call({"name": "larkx_chat_info", "args": {"chat": chat_id}})["text"]
            self.assertIn("kind: " + local_kind, out)
        self.c.store.upsert_feed_chat({
            "id": "d1", "name": "小王", "kind": "group", "mute": "normal",
            "unread": 0, "read_position": 0, "last_position": 1, "last_at": now,
        }, now)
        self.backend.chats["d1"] = {"name": "小王", "kind": "dm", "mute": "normal", "last_position": 1}
        out = self.c.tools_call({"name": "larkx_chat_info", "args": {"chat": "d1"}})["text"]
        self.assertIn("kind: dm", out)

    def test_larkx_members_q_filters_by_name_case_insensitively(self):
        self.sign_in()
        self.backend.members["g1"] = [
            {"id": "7001", "name": "Alice Wu", "real_name": "Alice Wu", "kind": "user"},
            {"id": "7002", "name": "Bob", "real_name": "Bob", "kind": "user"},
            {"id": "7003", "name": "小明", "real_name": "小明", "kind": "user"},
            {"id": "7004", "name": "ALINA", "real_name": "ALINA", "kind": "bot"},
        ]
        out = self.c.tools_call({"name": "larkx_members", "args": {"chat": "g1", "q": "ali"}})["text"].splitlines()
        self.assertEqual(len(out), 2)
        self.assertIn("7001  Alice Wu〔成员〕", out[0])
        self.assertIn("7004  ALINA〔BOT〕", out[1])
        self.assertEqual(self.backend.chat_members_calls[-1], ("g1", 200))
        self.assertIn("7003  小明〔成员〕",
                      self.c.tools_call({"name": "larkx_members", "args": {"chat": "g1", "q": "小明"}})["text"])
        self.assertEqual(
            len(self.c.tools_call({"name": "larkx_members", "args": {"chat": "g1", "q": "ali", "limit": 1}})["text"].splitlines()),
            1)
        self.assertEqual(
            self.c.tools_call({"name": "larkx_members", "args": {"chat": "g1", "q": "nobody"}})["text"],
            "没有找到匹配的群成员。")

    def test_larkx_doc_titles_and_items_doc_title_batch_first(self):
        self.sign_in()
        url_a = "https://example.feishu.cn/docx/doxcnExample1"
        url_b = "https://example.feishu.cn/wiki/wikcnMissing2"
        self.backend.doc_titles = mock.Mock(return_value={url_a: "示例设计文档"})
        text = self.c.tools_call({"name": "larkx_doc_titles", "args": {"urls": [url_a, url_b, url_a]}})["text"]
        self.backend.doc_titles.assert_called_once_with([url_a, url_b])
        self.assertEqual(text.splitlines(), [url_a + "  示例设计文档"])
        self.assertNotIn(url_b, text)

        self.assertEqual(self.c.items_doc_title({"url": url_a}), {"title": "示例设计文档"})
        self.backend.doc_titles.return_value = {}
        self.backend.search_docs = lambda query, **kw: {"hits": [
            {"token": "doxcnExample1", "title": "搜索标题", "url": url_a},
        ]}
        self.assertEqual(self.c.items_doc_title({"url": url_a}), {"title": "搜索标题"})
        self.backend.doc_titles.side_effect = RuntimeError("offline")
        self.assertEqual(self.c.items_doc_title({"url": url_a}), {"title": "搜索标题"})
        self.assertEqual(self.c.tools_call({"name": "larkx_doc_titles", "args": {"urls": [url_a]}})["text"],
                         "没有读到这些链接的标题。")
        self.assertTrue(any("reading document titles failed: RuntimeError" in line for line in self.hub.logs))

        for bad in ([], ["ok", 2], [" "], ["https://example.feishu.cn/docx/d%d" % i for i in range(21)]):
            with self.subTest(bad=bad):
                with self.assertRaises(RpcError) as ctx:
                    self.c.tools_call({"name": "larkx_doc_titles", "args": {"urls": bad}})
                self.assertEqual(ctx.exception.code, "invalid_params")

    def test_new_tools_and_arguments_are_declared_in_schemas(self):
        tools = {t["name"]: t for t in self.c.tools_list({})["tools"]}
        props = tools["larkx_messages"]["input_schema"]["properties"]
        self.assertEqual(set(props), {"chat", "limit", "ids", "unread", "thread_reply_count"})
        self.assertEqual((props["ids"]["minItems"], props["ids"]["maxItems"]), (1, 50))
        self.assertEqual(tools["larkx_chat_info"]["input_schema"]["required"], ["chat"])
        self.assertEqual(tools["larkx_members"]["input_schema"]["properties"]["q"]["type"], "string")
        urls = tools["larkx_doc_titles"]["input_schema"]["properties"]["urls"]
        self.assertEqual((urls["minItems"], urls["maxItems"]), (1, 20))
        self.assertIn("thread_reply_count", tools["larkx_messages"]["description"])
        self.assertIn("larkx_chat_info", tools)

    def test_larkx_context_shows_owner_reactions_consistently(self):
        self.sign_in()
        now = time.time()
        self.c.on_message(message("m1", "c1", 1, text="前文", at=now - 30))
        self.c.on_message(message("m2", "c1", 2, text="请确认方案", at=now - 20))
        self.c.on_message(message("m3", "c1", 3, text="后续", at=now - 10))
        self.c.on_message(message("t1", "c1", 0, text="话题回复", root="m2", parent="m2", in_topic=True, at=now - 5))
        self.backend.owner_reacted["m2"] = ["OK"]
        self.backend.owner_reacted["t1"] = ["DONE"]

        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            ctx = self.c.tools_call({"name": "larkx_context", "args": {"chat": "c1", "message_id": "m2", "before": 1, "after": 1}})["text"].splitlines()
        self.assertEqual(len(ctx), 3)
        self.assertTrue(ctx[0].startswith("    [id=m1] "))
        self.assertNotIn("my_reactions=", ctx[0])
        self.assertTrue(ctx[1].startswith(">>> [id=m2 my_reactions=OK] "))
        self.assertTrue(ctx[2].startswith("    [id=m3] "))

        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            topic_ctx = self.c.tools_call({"name": "larkx_context", "args": {"chat": "c1", "message_id": "t1"}})["text"].splitlines()
        self.assertTrue(any(line.startswith(">>> [id=t1 root=m2 my_reactions=DONE] ") for line in topic_ctx))
        self.assertTrue(any(line.startswith("    [id=m2 my_reactions=OK] ") for line in topic_ctx))

    def test_a_dm_to_a_person_opens_their_chat(self):
        self.sign_in()
        self.c.actions_do({"name": "larkx_send_dm", "args": {"user": "u_b", "text": "好"}, "request_id": "r1"})
        self.assertEqual(self.backend.sent, [("c_u_b", "好", None)])

    def test_nothing_is_sent_signed_out(self):
        self.c._ready.set()
        with self.assertRaises(RpcError):
            self.c.actions_do({"name": "larkx_send", "args": {"chat": "c1", "text": "好"}, "request_id": "r1"})
        self.assertEqual(self.backend.sent, [])

    def test_the_card_says_who_sees_it_and_the_whole_text(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        out = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "g1", "text": "周五 见"}})
        self.assertEqual(out["action"]["visible"], "群『项目群』里的所有人")
        self.assertIn("以你本人的身份", out["summary"])
        self.assertIn("周五 见", out["summary"])

    def test_an_action_without_a_request_id_is_refused(self):
        self.sign_in()
        args = {"chat": "c1", "text": "三点见"}
        for p in ({}, {"request_id": ""}, {"request_id": "  "}, {"request_id": None}):
            with self.assertRaises(RpcError) as e:
                self.c.actions_do(dict(p, name="larkx_send", args=args))
            self.assertIn("request_id", e.exception.message)
            with self.assertRaises(RpcError):
                self.c.actions_do(dict(p, name="larkx_send_dm", args={"user": "u_b", "text": "好"}))
        self.assertEqual(self.backend.sent, [])
        # Two requests are two sends, each once.
        self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r1"})
        self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r2"})
        self.assertEqual(len(self.backend.sent), 2)

    def test_the_card_shows_the_message_a_reply_quotes(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group", text="周五开会吗"))
        out = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "g1", "text": "开", "reply_to": "m1"}})
        self.assertIn("回复：小明 的消息「周五开会吗」（发在这条消息的话题里）", out["summary"])
        self.assertTrue(out["summary"].endswith("内容（全文）：\n开"))
        out = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "g1", "text": "开", "reply_to": "m_gone"}})
        self.assertIn("这里没有它的内容", out["summary"])
        out = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "g1", "text": "开"}})
        self.assertNotIn("回复：", out["summary"])

    def test_a_dm_seen_only_through_my_messages_names_no_recipient(self):
        self.sign_in()
        self.c.on_message(message("m1", "c9", 1, sender=ME, text="备忘"))
        self.assertEqual(self.c.store.chat("c9")["name"], "")
        out = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "c9", "text": "好"}})
        self.assertIn("发给：%s〔私聊〕" % DM_UNKNOWN, out["summary"])
        self.assertEqual(out["action"]["visible"], "这个私聊里的对方（还不知道是谁）")
        self.assertIn(DM_UNKNOWN, self.c.tools_call({"name": "larkx_chats", "args": {}})["text"])
        # The other person's first message names it.
        self.c.on_message(message("m2", "c9", 2, text="收到"))
        out = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "c9", "text": "好"}})
        self.assertIn("发给：小明〔私聊〕", out["summary"])
        self.assertEqual(out["action"]["visible"], "『小明』一个人")

    def test_a_placeholder_name_from_0_1_is_cleared(self):
        path = os.path.join(self.dir.name, "old.db")
        store = Store(path)
        self.addCleanup(store.close)
        store.touch_chat("c1", "dm", 1)
        store.name_chat("c1", "私聊")
        store.touch_chat("g1", "group", 1)
        store.name_chat("g1", "私聊")
        store = Store(path)
        self.assertEqual(store.chat("c1")["name"], "")
        self.assertEqual(store.chat("g1")["name"], "私聊")

    def test_old_messages_go_once_the_archive_has_them(self):
        self.sign_in()
        old = time.time() - (KEEP_DAYS + 1) * 86400
        self.c.on_message(message("m1", "c1", 1, at=old))
        self.c.on_message(message("m2", "c1", 2))
        first = self.c.archive_changes({"cursor": "", "limit": 20})
        self.c.on_message(message("m3", "c2", 1, at=old))
        self.c.archive_changes({"cursor": first["next"], "limit": 20})
        kept = [m["id"] for m in self.c.store.after(0, 10)]
        # m1 is old and archived; m2 is recent; m3 is old but the hub has not confirmed it yet.
        self.assertEqual(kept, ["m2", "m3"])

    def test_normalize_retention_days_bounds_and_invalid_values(self):
        self.assertEqual(normalize_retention_days(1), 1)
        self.assertEqual(normalize_retention_days(7), 7)
        self.assertEqual(normalize_retention_days(30), 30)
        self.assertEqual(normalize_retention_days(365), 365)
        for bad in (None, 0, -5, 366, True, False, "7", 7.5):
            self.assertEqual(normalize_retention_days(bad), KEEP_DAYS, repr(bad))

    def test_initialize_hands_message_retention_days_to_connector(self):
        def init_days(config):
            with tempfile.TemporaryDirectory() as data_dir, mock.patch.object(Connector, "start"):
                plugin = main_mod.Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: Backend())
                plugin.initialize({"protocol": main_mod.PROTOCOL, "extension": {"data_dir": data_dir}, "config": config})
                try:
                    return plugin.connector.retention_days
                finally:
                    plugin.connector.close()

        self.assertEqual(init_days({}), KEEP_DAYS)
        self.assertEqual(init_days({"message_retention_days": 7}), 7)
        self.assertEqual(init_days({"message_retention_days": 0}), KEEP_DAYS)
        self.assertEqual(init_days({"message_retention_days": True}), KEEP_DAYS)

    def test_initialize_hands_keep_recalled_messages_to_connector(self):
        def init_flag(config):
            with tempfile.TemporaryDirectory() as data_dir, mock.patch.object(Connector, "start"):
                plugin = main_mod.Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: Backend())
                plugin.initialize({"protocol": main_mod.PROTOCOL, "extension": {"data_dir": data_dir}, "config": config})
                try:
                    return plugin.connector.keep_recalled_messages
                finally:
                    plugin.connector.close()

        self.assertIs(init_flag({}), False)
        self.assertIs(init_flag({"keep_recalled_messages": True}), True)
        for value in (False, None, "true", 1, [True]):
            self.assertIs(init_flag({"keep_recalled_messages": value}), False, repr(value))

    def test_initialize_hands_hub_locale_to_connector(self):
        def init_locale(hub=None, *, include_hub=True):
            with tempfile.TemporaryDirectory() as data_dir, mock.patch.object(Connector, "start"):
                plugin = main_mod.Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: Backend())
                params = {"protocol": main_mod.PROTOCOL, "extension": {"data_dir": data_dir}, "config": {}}
                if include_hub:
                    params["hub"] = hub
                plugin.initialize(params)
                try:
                    return plugin.connector.locale
                finally:
                    plugin.connector.close()

        self.assertEqual(init_locale(), "zh-Hans")
        self.assertEqual(init_locale(None), "zh-Hans")
        self.assertEqual(init_locale({}), "zh-Hans")
        for locale in ("zh-Hans", "en", "ja"):
            self.assertEqual(init_locale({"locale": locale}), locale)
        for invalid in (None, "", "zh", "zh-Hans-CN", "fr", "EN", 1, True, ["en"]):
            self.assertEqual(init_locale({"locale": invalid}), "zh-Hans", repr(invalid))
        self.assertEqual(init_locale("en", include_hub=False), "zh-Hans")
        self.assertEqual(init_locale(["en"]), "zh-Hans")

    def test_old_messages_are_pruned_without_archive_and_wiped_from_disk(self):
        self.sign_in()
        self.c.retention_days = 7
        sentinel = "EXPIRED_LOCAL_PLAINTEXT_SENTINEL_94817"
        old = time.time() - 9 * 86400
        recent = time.time() - 2 * 86400
        self.c.on_message(message("m_old", "c1", 1, text=sentinel, at=old))
        self.c.on_message(message("m_new", "c1", 2, text="keep me", at=recent))
        db_path = os.path.join(self.dir.name, "x.db")
        with open(db_path, "rb") as f:
            self.assertIn(sentinel.encode(), f.read())

        self.c._prune()
        kept = [m["id"] for m in self.c.store.after(0, 10)]
        self.assertEqual(kept, ["m_new"])
        # PRAGMA secure_delete = ON + VACUUM removes deleted plaintext bytes from the SQLite file on disk.
        with open(db_path, "rb") as f:
            self.assertNotIn(sentinel.encode(), f.read())

    def test_archive_idle_falls_back_to_age_pruning(self):
        self.sign_in()
        self.c.retention_days = 7
        old = time.time() - 10 * 86400
        self.c.on_message(message("m1", "c1", 1, at=old))
        self.c.on_message(message("m2", "c1", 2))
        first = self.c.archive_changes({"cursor": "", "limit": 20})
        self.c.on_message(message("m3", "c2", 1, at=old))
        self.c.archive_changes({"cursor": first["next"], "limit": 20})
        # While archiving is active, unarchived m3 is kept even though it is older than 7 days.
        self.assertEqual([m["id"] for m in self.c.store.after(0, 10)], ["m2", "m3"])

        # Once archiving has been idle past ARCHIVE_IDLE_SECONDS, periodic pruning deletes m3 by age.
        self.c._last_archive_at = time.time() - ARCHIVE_IDLE_SECONDS - 1
        self.c._last_prune = time.time() - PRUNE_SECONDS - 1
        self.c._prune()
        self.assertEqual([m["id"] for m in self.c.store.after(0, 10)], ["m2"])

    def test_persisted_archive_cursor_protects_unarchived_rows_across_restart(self):
        self.sign_in()
        old = time.time() - 10 * 86400
        self.c.on_message(message("m1", "c1", 1, at=old))
        self.c.on_message(message("m2", "c1", 2))
        first = self.c.archive_changes({"cursor": "", "limit": 20})
        self.c.on_message(message("m3", "c2", 1, at=old))
        self.c.archive_changes({"cursor": first["next"], "limit": 20})
        # Simulate a restart with a shorter retention window while archiving is still active.
        restarted = Connector(self.backend, self.c.store, self.hub, retention_days=7)
        restarted._prune()
        self.assertEqual([m["id"] for m in restarted.store.after(0, 10)], ["m2", "m3"])

    def test_announce_prunes_after_startup_grace_and_stops_on_close(self):
        old = time.time() - 10 * 86400
        c = Connector(Backend(), self.c.store, self.hub, retention_days=7)
        c.on_message(message("m_old", "c1", 1, at=old))
        c.on_message(message("m_new", "c1", 2))
        c._dirty.clear()
        with mock.patch.object(connector_mod, "ARCHIVE_IDLE_SECONDS", 0.05), \
                mock.patch.object(connector_mod, "PRUNE_SECONDS", 0.05), \
                mock.patch.object(connector_mod, "CHANGED_SECONDS", 0.01):
            t = threading.Thread(target=c._announce, daemon=True)
            t.start()
            deadline = time.time() + 2.0
            while time.time() < deadline:
                if [m["id"] for m in c.store.after(0, 10)] == ["m_new"]:
                    break
                time.sleep(0.01)
            self.assertEqual([m["id"] for m in c.store.after(0, 10)], ["m_new"])
            with c._worker_lock:
                c._closed = True
                c._close_event.set()
                c._dirty.set()
            t.join(2.0)
            self.assertFalse(t.is_alive())

    def test_announce_respects_startup_grace_when_message_arrives_early(self):
        old = time.time() - 10 * 86400
        c = Connector(Backend(), self.c.store, self.hub, retention_days=7)
        c._started_at = time.time()
        c.on_message(message("m_old", "c1", 1, at=old))
        c._prune()
        # Still inside ARCHIVE_IDLE_SECONDS after startup with no archive cursor yet: do not prune early.
        self.assertEqual([m["id"] for m in c.store.after(0, 10)], ["m_old"])

    def test_a_page_of_a_pruned_chat_comes_from_the_server(self):
        self.sign_in()
        self.c.store.touch_chat("c1", "dm", time.time())
        self.backend.chats["c1"] = {"name": "", "last_position": 3}
        self.backend.older = {p: message("m%d" % p, "c1", p) for p in (1, 2, 3)}
        page = self.c.thread_page({"thread": "c1", "limit": 2})
        self.assertEqual([m["id"] for m in page["messages"]], ["m2", "m3"])
        self.assertEqual(page["before"], "2")

    def test_a_page_reads_older_messages_from_the_server(self):
        self.sign_in()
        self.c.on_message(message("m5", "c1", 5))
        self.backend.older = {p: message("m%d" % p, "c1", p) for p in range(1, 5)}
        page = self.c.thread_page({"thread": "c1", "limit": 3})
        self.assertEqual([m["id"] for m in page["messages"]], ["m3", "m4", "m5"])
        self.assertEqual(page["before"], "3")
        page = self.c.thread_page({"thread": "c1", "limit": 3, "before": "3"})
        self.assertEqual([m["id"] for m in page["messages"]], ["m1", "m2"])
        self.assertNotIn("before", page)

    def test_a_page_shows_a_picture_and_not_its_placeholder(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="[图片]", msg_type="IMAGE", media=[{"kind": "image", "key": "k"}]))
        m = self.c.thread_page({"thread": "c1", "limit": 5})["messages"][0]
        self.assertNotIn("text", m)
        self.assertEqual(self.c.thread_media({"ref": m["media"][0]["ref"]})["data"], base64.b64encode(b"png").decode())

    def test_file_voice_and_video_media_serve_refs_with_metadata(self):
        self.sign_in()
        payloads = {
            "file_k": ("application/octet-stream", b"%PDF-1.7 synthetic"),
            "voice_k": ("application/octet-stream", b"OggS synthetic"),
            "video_k": ("application/octet-stream", b"\x00\x00\x00\x18ftypmp42 synthetic"),
            "cover_k": ("image/png", b"\x89PNG\r\n\x1a\n\x00\x00"),
        }
        caps = []

        def download(msg_id, chat, key, most):
            caps.append(most)
            return payloads[key]

        self.backend.download = download
        self.c.on_message(message("m_file", "c1", 1, text="[文件]", msg_type="FILE", media=[
            {"kind": "file", "key": "file_k", "name": "a.pdf", "size": 18, "mime": "application/pdf"}]))
        self.c.on_message(message("m_voice", "c1", 2, text="[语音]", msg_type="AUDIO", media=[
            {"kind": "voice", "key": "voice_k", "size": 17, "duration_ms": 3200}]))
        self.c.on_message(message("m_video", "c1", 3, text="[视频]", msg_type="MEDIA", media=[
            {"kind": "video", "key": "video_k", "name": "clip.mp4", "size": 27, "mime": "video/mp4",
             "duration_ms": 12000, "cover": "cover_k", "cover_width": 640, "cover_height": 360}]))
        page = {m["id"]: m for m in self.c.thread_page({"thread": "c1", "limit": 5})["messages"]}
        self.assertEqual(page["m_file"]["media"], [{
            "kind": "file", "name": "a.pdf", "mime": "application/pdf", "size": 18}])
        self.assertEqual(page["m_voice"]["media"], [{
            "kind": "voice", "size": 17, "duration": 3}])
        self.assertNotIn("ref", page["m_file"]["media"][0])
        self.assertNotIn("ref", page["m_voice"]["media"][0])
        self.assertEqual(page["m_video"]["media"], [{
            "kind": "video", "thumb": "m:m_video:cover_k", "name": "clip.mp4",
            "mime": "video/mp4", "size": 27, "duration": 12, "width": 640, "height": 360}])
        file_media = self.c.thread_media({"ref": "m:m_file:file_k"})
        self.assertEqual(file_media["mime"], "application/pdf")
        self.assertEqual(file_media["data"], base64.b64encode(b"%PDF-1.7 synthetic").decode())
        voice_media = self.c.thread_media({"ref": "m:m_voice:voice_k"})
        self.assertEqual(voice_media["mime"], "audio/ogg")
        video_media = self.c.thread_media({"ref": "m:m_video:video_k"})
        self.assertEqual(video_media["mime"], "video/mp4")
        cover = self.c.thread_media({"ref": "m:m_video:cover_k"})
        self.assertEqual(cover["mime"], "image/png")
        self.assertEqual(caps, [4 << 20, 4 << 20, 4 << 20, 4 << 20])
        batches = self.c.archive_changes({"cursor": "", "limit": 20})["batches"]
        archived = {x["id"]: x for b in batches for x in b["messages"] if x["id"].startswith("m_")}
        self.assertEqual(archived["m_video"]["media"], ["m:m_video:video_k"])
        self.assertEqual(self.c.archive_media({"ref": "m:m_video:video_k"})["mime"], "video/mp4")
        self.assertEqual(caps[-1], 20 << 20)

    def test_video_cover_refs_use_image_mime_and_subsecond_duration_is_reported(self):
        self.sign_in()
        payloads = {
            "video_k": ("application/octet-stream", b"\x00\x00\x00\x18ftypmp42 synthetic"),
            "cover_k": ("application/octet-stream", b"\xff\xd8\xff\xe0\x00\x10JFIF cover"),
        }

        def download(msg_id, chat, key, most):
            return payloads[key]

        self.backend.download = download
        self.c.on_message(message("m_video", "c1", 1, text="[视频]", msg_type="MEDIA", media=[
            {"kind": "video", "key": "video_k", "name": "clip.mp4", "mime": "video/mp4",
             "duration_ms": 400, "cover": "cover_k"}]))
        page = self.c.thread_page({"thread": "c1", "limit": 5})["messages"][0]
        self.assertEqual(page["media"][0]["thumb"], "m:m_video:cover_k")
        self.assertNotIn("ref", page["media"][0])
        self.assertEqual(page["media"][0]["duration"], 1)
        self.assertEqual(self.c.thread_media({"ref": "m:m_video:video_k"})["mime"], "video/mp4")
        cover = self.c.thread_media({"ref": "m:m_video:cover_k"})
        self.assertEqual(cover["mime"], "image/jpeg")
        self.assertEqual(base64.b64decode(cover["data"]), b"\xff\xd8\xff\xe0\x00\x10JFIF cover")

    def test_a_rich_post_keeps_markdown_text_and_inline_media(self):
        self.sign_in()
        rich = NormalizeTest()
        data = rich.tree(("paragraph",), {
            "paragraph": rich.node(3, children=("link", "space", "bold", "break", "image")),
            "link": rich.node(6, fields=((1, "https://example.com/docs"), (2, "文档"))),
            "space": rich.node(1, " "),
            "bold": rich.node(7, "重点"),
            "break": rich.node(1, "\n"),
            "image": rich.node(2, fields=((2, "img_synthetic"),)),
        })
        data["title"] = "周报"
        m = normalize({"msg_id": "m_rich", "chat_id": "c1", "chat_type": 1, "position": 1, "from_id": "u_a",
                       "msg_type": 2, "msg_type_name": "POST", "content": "[富文本] 周报\n正文",
                       "create_time": 1793000000, "content_data": data}, rich.key)
        self.c._on_live(m)
        out = self.c.thread_page({"thread": "c1", "limit": 5})["messages"][0]
        self.assertEqual(out["text"], "\\[富文本\\] 周报\n[文档](https://example.com/docs) **重点**\n\\[图片\\]")
        self.assertEqual(out["format"], "markdown")
        self.assertEqual(out["media"], [{"kind": "image", "ref": "m:m_rich:img_synthetic"}])
        self.assertEqual(m["text"], "[富文本] 周报\n文档 https://example.com/docs 重点\n[图片]")
        self.assertEqual(self.c.store.message("m_rich")["markdown"], out["text"])

    def test_a_leading_markdown_link_is_not_mistaken_for_a_media_placeholder(self):
        self.sign_in()
        m = message("m_link", "c1", 1, text="原始文本", media=[{"kind": "image", "key": "k"}])
        m["markdown"] = "[文档](https://example.com/docs)"
        self.c.on_message(m)
        out = self.c.thread_page({"thread": "c1", "limit": 5})["messages"][0]
        self.assertEqual((out["text"], out["format"]), (m["markdown"], "markdown"))

    def test_history_backfill_keeps_the_same_markdown_representation(self):
        self.sign_in()
        rich = NormalizeTest()
        data = rich.rich((7, rich.prop((1, "历史粗体"))))
        old = normalize({"msg_id": "m_old", "chat_id": "c1", "chat_type": 1, "position": 1, "from_id": "u_a",
                         "msg_type": 4, "msg_type_name": "TEXT", "content": "历史粗体", "create_time": 1793000000,
                         "content_data": data}, rich.key)
        self.c.store.touch_chat("c1", "dm", old["at"])
        self.backend.chats["c1"] = {"name": "", "last_position": 1}
        self.backend.older = {1: old}
        out = self.c.thread_page({"thread": "c1", "limit": 1})["messages"][0]
        self.assertEqual((out["text"], out["format"]), ("**历史粗体**", "markdown"))
        self.assertEqual(out["at"], "2026-10-26T07:33:20Z")

    def test_the_archive_walks_to_the_end_and_never_repeats(self):
        self.sign_in()
        for i in range(1, 4):
            self.c.on_message(message("a%d" % i, "c%d" % i, 1))
        first = self.c.archive_changes({"cursor": "", "limit": 2})
        self.assertEqual(len(first["batches"]), 2)
        self.assertTrue(first["more"])
        rest = self.c.archive_changes({"cursor": first["next"], "limit": 2})
        self.assertEqual([b["chat"]["id"] for b in rest["batches"]], ["c3"])
        self.assertFalse(rest["more"])
        self.assertEqual(self.c.archive_changes({"cursor": rest["next"], "limit": 2})["batches"], [])

    def test_catching_up_reads_what_came_in_while_down(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.backend.chats["c1"] = {"name": "小明", "last_position": 3}
        self.backend.older = {2: message("m2", "c1", 2), 3: message("m3", "c1", 3)}
        self.c.catch_up()
        self.assertEqual([m["id"] for m in self.c.store.messages("c1", 0, 10)], ["m1", "m2", "m3"])

    def feed(self, **chats):
        """What Feishu's feed says of each chat, and its newest message with it, as the real one answers."""
        items = [dict({"kind": "dm", "mute": "normal", "unread": 0, "last_at": time.time()}, id=cid, **chat)
                 for cid, chat in chats.items()]
        newest = [self.said[i["id"]][-1] for i in items if self.said.get(i["id"])]
        self.backend.feed_cards = lambda **_: {"chats": items, "messages": newest}
        self.backend.history = lambda chat, positions: [m for m in self.said[chat] if m["position"] in positions]

    def test_the_newest_message_of_the_feed_does_not_hide_the_ones_before_it(self):
        self.sign_in()
        self.said = {"d1": [message("d1-%d" % i, "d1", i) for i in range(1, 5)],
                     "g1": [message("g1-%d" % i, "g1", i, kind="group", at_me=i == 2) for i in range(1, 5)],
                     "new": [message("new-%d" % i, "new", i) for i in range(1, 4)],
                     "read": [message("read-%d" % i, "read", i) for i in range(1, 4)]}
        self.c.on_message(self.said["d1"][0])
        self.c.on_message(self.said["g1"][0])
        self.feed(d1={"last_position": 4, "unread": 3}, new={"last_position": 3, "unread": 3},
                  g1={"last_position": 4, "unread": 3, "kind": "group", "mute": "muted"},
                  read={"last_position": 3, "read_position": 3})
        self.c.catch_up()
        kept = {chat: [m["position"] for m in self.c.store.messages(chat, 0, 10)] for chat in self.said}
        # Chats heard from before (muted or not) and unread direct chats are complete. One already read is not fetched.
        self.assertEqual(kept, {"d1": [1, 2, 3, 4], "g1": [1, 2, 3, 4], "new": [1, 2, 3], "read": [3]})
        things = {t["thread"]: t["kind"] for t in self.c.inbox_collect({})["things"] if not t.get("done")}
        self.assertEqual(things, {"d1": "dm", "new": "dm", "g1": "mention"})

    def test_a_gap_that_could_not_be_fetched_is_closed_on_the_next_connection(self):
        self.sign_in()
        self.said = {"d1": [message("d1-%d" % i, "d1", i) for i in range(1, 4)]}
        self.c.on_message(self.said["d1"][0])
        self.feed(d1={"last_position": 3, "unread": 2})
        with mock.patch.object(self.backend, "history", side_effect=RuntimeError("offline")):
            self.c.catch_up()
        self.assertEqual([m["position"] for m in self.c.store.messages("d1", 0, 10)], [1])
        self.c.catch_up()
        self.assertEqual([m["position"] for m in self.c.store.messages("d1", 0, 10)], [1, 2, 3])

    def test_catching_up_is_not_limited_to_the_chats_that_moved_last(self):
        self.sign_in()
        ids = ["d%d" % i for i in range(connector_mod.CATCH_UP_CHATS + 10)]
        self.said = {cid: [message("%s-%d" % (cid, i), cid, i) for i in (1, 2, 3)] for cid in ids}
        for cid in ids:
            self.c.on_message(self.said[cid][0])
        self.feed(**{cid: {"last_position": 3, "unread": 2} for cid in ids})
        self.c.catch_up()
        behind = [cid for cid in ids if [m["position"] for m in self.c.store.messages(cid, 0, 10)] != [1, 2, 3]]
        self.assertEqual(behind, [])

    def test_the_mute_refresh_fetches_a_group_message_the_connection_never_pushed(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 1, "mute": "normal"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        # Two more arrive while the connection stays up, and no push comes for them.
        self.backend.chats["g1"]["last_position"] = 3
        self.backend.older = {2: message("m2", "g1", 2, kind="group"), 3: message("m3", "g1", 3, kind="group")}
        self.c.store.mute_chat("g1", "normal", time.time() - 3700)
        self.c.inbox_collect({})
        self.assertEqual([m["id"] for m in self.c.store.messages("g1", 0, 10)], ["m1", "m2", "m3"])

    def test_the_batch_mute_refresh_fetches_unpushed_messages_too(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 1, "mute": "normal"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.backend.chats["g1"]["last_position"] = 2
        self.backend.older = {2: message("m2", "g1", 2, kind="group")}
        self.backend.chat_infos = lambda ids: {cid: dict(self.backend.chats[cid]) for cid in ids}
        self.c.store.mute_chat("g1", "normal", time.time() - 3700)
        self.c.inbox_collect({})
        self.assertEqual([m["id"] for m in self.c.store.messages("g1", 0, 10)], ["m1", "m2"])

    def test_a_failed_fetch_of_unpushed_messages_keeps_the_mute_state(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 2, "mute": "muted"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.c.store.mute_chat("g1", "normal", time.time() - 3700)
        with mock.patch.object(self.backend, "history", side_effect=RuntimeError("offline")):
            self.c.inbox_collect({})
        self.assertEqual(self.c.store.chat("g1")["mute"], "muted")
        self.assertEqual([m["id"] for m in self.c.store.messages("g1", 0, 10)], ["m1"])

    def test_reconnects_do_not_overlap_catch_up_and_close_waits_for_history(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.backend.chats["c1"] = {"name": "小明", "last_position": 3}
        release = threading.Event()
        entered = threading.Event()

        def history(chat, positions):
            entered.set()
            self.assertTrue(release.wait(5))
            return [self.backend.older[p] for p in positions if p in self.backend.older]

        self.backend.older = {2: message("m2", "c1", 2), 3: message("m3", "c1", 3)}
        self.backend.history = history
        first = threading.Thread(target=self.c.catch_up)
        first.start()
        self.assertTrue(entered.wait(5))
        self.c._on_link("up")
        closing = threading.Thread(target=self.c.close)
        closing.start()
        self.assertTrue(closing.is_alive())
        release.set()
        first.join(5)
        self.assertFalse(first.is_alive())
        closing.join(5)
        self.assertFalse(closing.is_alive())
        with self.assertRaises(sqlite3.ProgrammingError):
            self.c.store.messages("c1", 0, 10)

    def test_sign_in_keeps_the_credentials_in_the_hub(self):
        self.sign_in()
        self.assertEqual(json.loads(base64.b64decode(self.hub.saved)), {"cookies": {"session": "s"}})
        self.assertEqual(self.c.status({})["state"], "ok")
        self.assertFalse(any(f.endswith(".json") for f in os.listdir(self.dir.name)))

    def test_status_is_starting_while_preparing_runtime(self):
        st = self.c.status({})
        self.assertEqual(st, {"state": "starting", "error": "正在准备运行环境，第一次要一两分钟。"})
        self.assertEqual(
            self.c.tools_call({"name": "larkx_status"}),
            {"text": "飞书: 正在准备运行环境，第一次要一两分钟。"},
        )

    def test_status_is_error_when_runtime_boot_fails(self):
        self.backend.prepare = lambda: (_ for _ in ()).throw(RuntimeError("pip failed"))
        self.c._boot()
        st = self.c.status({})
        self.assertEqual(st["state"], "error")
        self.assertIn("运行环境没装好", st["error"])
        self.assertTrue(st["guide"])

    def test_the_qr_is_the_same_until_it_expires(self):
        self.c._ready.set()
        self.assertEqual(self.c.login_step({"step": ""})["url"], "qr-new")
        self.assertEqual(self.c.login_step({"step": "scan"})["url"], "qr-same")
        self.backend.poll = "expired"
        self.assertEqual(self.c.login_step({"step": "scan"})["url"], "qr-new")

    def test_a_network_failure_during_sign_in_is_said_in_words(self):
        self.c._ready.set()
        self.backend.login_start = lambda: (_ for _ in ()).throw(OSError("no route"))
        with self.assertRaises(RpcError) as e:
            self.c.login_step({"step": ""})
        self.assertIn("连不上飞书", e.exception.message)

    def test_a_poll_that_did_not_get_through_keeps_the_qr(self):
        self.c._ready.set()
        self.backend.login_poll = lambda: (_ for _ in ()).throw(OSError("no route"))
        self.assertEqual(self.c.login_step({"step": "scan"})["url"], "qr-same")

    def test_a_scan_that_did_not_sign_in_asks_again(self):
        self.c._ready.set()
        self.backend.poll = "done"
        self.backend.finish_error = Expired()
        prompt = self.c.login_step({"step": "scan"})
        self.assertEqual(prompt["kind"], "qr")
        self.assertTrue(prompt["error"])
        self.assertIsNone(self.hub.saved)

    def test_logout_forgets_the_session(self):
        self.sign_in()
        self.c.logout({})
        self.assertTrue(self.hub.deleted)
        self.assertEqual(self.c.status({})["state"], "not_signed_in")

    def test_logout_during_restore_does_not_activate_the_old_session(self):
        self.hub.saved = base64.b64encode(b'{"cookies": {"session": "s"}}').decode()
        self.c._stop.set()

        def restore(saved):
            self.backend.restored.append(saved)
            self.c.logout({})
            return {"id": ME, "name": "Synthetic account"}

        self.backend.restore = restore
        with mock.patch.object(self.backend, "listen", wraps=self.backend.listen) as listen:
            self.c._boot()
            self.assertEqual(self.c.status({})["state"], "not_signed_in")
            self.assertIsNone(self.hub.saved)
            listen.assert_not_called()

    def test_logout_cancels_a_saved_session_retry(self):
        import larkx_persona.connector as module
        self.hub.saved = base64.b64encode(b'{"cookies": {"session": "s"}}').decode()
        self.backend.restore_error = ConnectionError("synthetic network failure")
        self.hub.log = lambda line: self.c.logout({})
        self.c._stop.set()
        with mock.patch.object(module, "RESTORE_RETRY_SECONDS", 0):
            self.c._boot()
        self.assertEqual(len(self.backend.restored), 1)
        self.assertEqual(self.c.status({})["state"], "not_signed_in")
        self.assertIsNone(self.hub.saved)

    def test_logout_waits_for_an_inflight_restore_without_reactivating_it(self):
        self.hub.saved = base64.b64encode(b'{"cookies": {"session": "s"}}').decode()
        entered, release = threading.Event(), threading.Event()
        errors = []

        def restore(saved):
            entered.set()
            if not release.wait(2):
                raise TimeoutError("synthetic restore timed out")
            return {"id": ME, "name": "Synthetic account"}

        def run(action):
            try:
                action()
            except Exception as error:
                errors.append(error)

        self.backend.restore = restore
        boot = threading.Thread(target=run, args=(self.c._boot,), daemon=True)
        logout = threading.Thread(target=run, args=(lambda: self.c.logout({}),), daemon=True)
        self.c._stop.set()
        self.addCleanup(release.set)
        with mock.patch.object(self.backend, "listen", wraps=self.backend.listen) as listen:
            boot.start()
            self.assertTrue(entered.wait(2))
            logout.start()
            self.assertTrue(self.c._restore_cancel.wait(2))
            release.set()
            boot.join(2)
            logout.join(2)
            self.assertFalse(boot.is_alive())
            self.assertFalse(logout.is_alive())
            self.assertEqual(errors, [])
            self.assertEqual(self.c.status({})["state"], "not_signed_in")
            self.assertIsNone(self.hub.saved)
            listen.assert_not_called()

    def test_a_new_scan_supersedes_the_saved_session_retry(self):
        import larkx_persona.connector as module
        self.hub.saved = base64.b64encode(b'{"cookies": {"session": "s"}}').decode()
        self.backend.restore_error = ConnectionError("synthetic network failure")
        self.backend.poll = "done"
        self.c._stop.set()

        def scan(line):
            self.c._ready.set()
            self.assertTrue(self.c.login_step({"step": "scan"})["done"])

        self.hub.log = scan
        with mock.patch.object(module, "RESTORE_RETRY_SECONDS", 0):
            self.c._boot()
        self.assertEqual(len(self.backend.restored), 1)
        self.assertEqual(self.c.status({})["state"], "ok")
        self.assertFalse(self.hub.deleted)

    def test_an_expired_session_asks_to_scan_again(self):
        self.sign_in()
        self.c._on_link("expired")
        status = self.c.status({})
        self.assertEqual(status["state"], "not_signed_in")
        self.assertIn("失效", status["error"])

    def test_a_network_failure_keeps_the_session(self):
        self.hub.saved = base64.b64encode(b'{"cookies": {"session": "s"}}').decode()
        self.backend.restore_error = ConnectionError("no route")
        import larkx_persona.connector as module
        wait, module.RESTORE_RETRY_SECONDS = module.RESTORE_RETRY_SECONDS, 0
        self.addCleanup(setattr, module, "RESTORE_RETRY_SECONDS", wait)
        self.addCleanup(lambda: None)
        self.c._boot()
        self.assertEqual(len(self.backend.restored), 2)
        self.assertEqual(self.c.status({})["state"], "ok")
        self.assertFalse(self.hub.deleted)

    def test_an_expired_saved_session_is_said_and_kept_out_of_the_way(self):
        self.hub.saved = base64.b64encode(b'{"cookies": {"session": "s"}}').decode()
        self.backend.restore_error = Expired()
        self.c._boot()
        self.assertIn("失效", self.c.status({})["error"])

    def test_edited_post_live_update_marks_dirty_without_retriggering_new_message_hooks(self):
        self.sign_in()
        initial = message(
            "m_post_edit", "g1", 1, kind="group", sender="u_bot", msg_type="POST",
            text="[富文本] Working",
        )
        initial["sender_type"] = "bot"
        initial["markdown"] = "[富文本] Working"
        initial["parts"] = [{"kind": "text", "text": "Working", "block": "paragraph", "block_id": "1"}]
        with (
            mock.patch.object(self.c, "_maybe_hook", return_value=False) as hook_mock,
            mock.patch.object(self.c, "_maybe_agent", return_value=False) as agent_mock,
            mock.patch.object(self.c, "_maybe_guest_dm") as guest_mock,
            mock.patch.object(self.c, "_maybe_auto_react") as react_mock,
        ):
            self.c._on_live(initial)
            self.assertEqual(self.c.store.chat("g1")["unread"], 1)
            self.assertEqual((hook_mock.call_count, agent_mock.call_count, guest_mock.call_count, react_mock.call_count),
                             (1, 1, 1, 1))

            # Re-delivering the unchanged message does not mark dirty or re-trigger hooks.
            self.c._dirty.clear()
            self.c._on_live(dict(initial))
            self.assertFalse(self.c._dirty.is_set())
            self.assertEqual(self.c.store.chat("g1")["unread"], 1)
            self.assertEqual((hook_mock.call_count, agent_mock.call_count, guest_mock.call_count, react_mock.call_count),
                             (1, 1, 1, 1))

            # In-place edit updates SQLite and marks _dirty, but does not increment unread or re-run live hooks.
            edited = dict(
                initial,
                text="[富文本] Done\n/agent do not retrigger",
                markdown="[富文本] Done\n**Result**",
                media=[{"kind": "image", "key": "img_done"}],
                mentions=[{"id": ME, "label": "@Me", "start": 0, "end": 3}],
                parts=[{"kind": "text", "text": "Done", "block": "paragraph", "block_id": "1"}],
                at_me=True,
            )
            self.c._dirty.clear()
            self.c._on_live(edited)
            self.assertTrue(self.c._dirty.is_set())
            self.assertEqual(self.c.store.chat("g1")["unread"], 1)
            self.assertEqual((hook_mock.call_count, agent_mock.call_count, guest_mock.call_count, react_mock.call_count),
                             (1, 1, 1, 1))

        row = self.c.store.message("m_post_edit")
        self.assertEqual(row["text"], edited["text"])
        self.assertEqual(row["markdown"], edited["markdown"])
        self.assertEqual(row["media"], edited["media"])
        self.assertEqual(row["mentions"], edited["mentions"])
        self.assertEqual(row["parts"], edited["parts"])
        self.assertTrue(row["at_me"])
        self.assertEqual(len(self.c.store.after(0, 10)), 1)

    def test_history_refreshes_edited_post_message_in_place(self):
        self.sign_in()
        initial = message("m_hist_post", "c1", 1, sender="u_bot", msg_type="POST", text="[富文本] Working")
        initial["markdown"] = "[富文本] Working"
        initial["parts"] = [{"kind": "text", "text": "Working", "block": "paragraph", "block_id": "1"}]
        self.c.on_message(initial)
        self.c._dirty.clear()

        edited = dict(
            initial,
            text="[富文本] Completed\nAll checks passed",
            markdown="[富文本] Completed\n**All checks passed**",
            media=[{"kind": "image", "key": "img_ok"}],
            mentions=[{"id": ME, "label": "@Me", "start": 0, "end": 3}],
            parts=[{"kind": "text", "text": "All checks passed", "block": "paragraph", "block_id": "1"}],
            at_me=True,
            edit_mark="2:1700000005000",
        )
        self.backend.older = {1: edited}
        page = self.c._history("c1", None, 50)
        self.assertEqual(page["messages"][0]["text"], edited["text"])
        self.assertTrue(self.c._dirty.is_set())
        row = self.c.store.message("m_hist_post")
        self.assertEqual((row["text"], row["markdown"], row["media"], row["mentions"], row["parts"]),
                         (edited["text"], edited["markdown"], edited["media"], edited["mentions"], edited["parts"]))
        self.assertEqual(len(self.c.store.after(0, 10)), 1)


class CalendarTest(unittest.TestCase):
    NOW = 1700000000
    HOUR = 3600
    DAY = 86400

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend = Backend()
        self.hub = Hub()
        self.c = Connector(self.backend, Store(os.path.join(self.dir.name, "x.db")), self.hub)
        self.addCleanup(self.c.close)
        self.c._signed_in = True
        self.c._account_id = ME

    def sample_events(self):
        return [
            {"id": "i1", "ref": "e1", "calendar_id": "cal1", "calendar": "Work", "title": "Sprint review",
             "start": 1700003600, "end": 1700007200, "all_day": False,
             "url": "https://calendar.example/event/e1"},
            {"id": "i2", "ref": "e2", "calendar_id": "cal1", "calendar": "Work", "title": "One-on-one",
             "start": 1700007200, "end": 1700010800, "all_day": True, "url": ""},
        ]

    def window_events(self):
        now = self.NOW
        return [
            {"id": "e1", "title": "Standup", "calendar": "Work", "start": now - 1800, "end": now - 900,
             "all_day": False, "url": "https://calendar.example/event/e1"},
            {"id": "e2", "title": "Design review", "calendar": "Team", "start": now + 1800, "end": now + 3600,
             "all_day": False, "url": ""},
            {"id": "e3", "title": "Yesterday wrap", "calendar": "", "start": now - self.DAY,
             "end": now - self.DAY + 600, "all_day": False, "url": ""},
            {"id": "e4", "title": "Earlier meeting", "calendar": "Work", "start": now - self.DAY - 1, "end": 0,
             "all_day": False, "url": ""},
            {"id": "e5", "title": "Too late", "calendar": "Work", "start": now + 8 * self.DAY,
             "end": now + 8 * self.DAY + 600, "all_day": False, "url": ""},
            {"id": "e6", "title": "Oldest meeting", "calendar": "Team", "start": now - 90 * self.DAY,
             "end": now - 90 * self.DAY + 600, "all_day": False, "url": ""},
            {"id": "e7", "title": "Too old", "calendar": "Team", "start": now - 90 * self.DAY - 1,
             "end": now - 90 * self.DAY, "all_day": False, "url": ""},
        ]

    def test_tool_formats_one_line_per_event_and_clamps_inputs(self):
        backend_events = mock.Mock(return_value=self.sample_events())
        self.backend.calendar_events = backend_events
        out = self.c.tools_call({"name": "larkx_calendar_events", "args": {
            "start": "2023-11-14T22:13:20Z", "end": "2023-11-15T04:00:00Z", "limit": 900}})["text"]
        backend_events.assert_called_once_with(1700000000, 1700020800, 500)
        lines = out.splitlines()
        self.assertEqual(len(lines), 2)
        fields = lines[0].split("\t")
        self.assertEqual(fields[:2], ["i1", "Sprint review"])
        self.assertEqual(datetime.fromisoformat(fields[2].replace("Z", "+00:00")).timestamp(), 1700003600)
        self.assertEqual(datetime.fromisoformat(fields[3].replace("Z", "+00:00")).timestamp(), 1700007200)
        self.assertEqual(fields[4:], ["Work", "https://calendar.example/event/e1"])
        fields = lines[1].split("\t")
        self.assertEqual(fields[:2], ["i2", "One-on-one"])
        self.assertEqual(fields[2], datetime.fromtimestamp(1700007200).strftime("%Y-%m-%d"))
        self.assertEqual(fields[3], datetime.fromtimestamp(1700010800).strftime("%Y-%m-%d"))
        self.assertEqual(fields[4:], ["Work"])

    def test_tool_defaults_days_clamps_and_date_only_is_local(self):
        backend_events = mock.Mock(return_value=[])
        self.backend.calendar_events = backend_events
        start = "2026-01-01T00:00:00Z"
        expected_start = int(datetime.fromisoformat("2026-01-01T00:00:00+00:00").timestamp())
        self.assertEqual(self.c.tools_call({"name": "larkx_calendar_events", "args": {"start": start}})["text"],
                         "No events in that window.")
        backend_events.assert_called_once_with(expected_start, expected_start + 7 * self.DAY, 100)
        for days, span in ((0, self.DAY), (3, 3 * self.DAY), (91, 90 * self.DAY), ("x", 7 * self.DAY)):
            backend_events.reset_mock()
            self.c.tools_call({"name": "larkx_calendar_events", "args": {"start": start, "days": days, "limit": 0}})
            args = backend_events.call_args.args
            self.assertEqual(args[1] - args[0], span)
            self.assertEqual(args[2], 1)
        backend_events.reset_mock()
        self.c.tools_call({"name": "larkx_calendar_events", "args": {"start": "2026-01-01", "end": "2026-01-02"}})
        self.assertEqual(backend_events.call_args.args[:2], (
            int(datetime(2026, 1, 1).astimezone().timestamp()),
            int(datetime(2026, 1, 2).astimezone().timestamp()),
        ))

    def test_tool_uses_hub_timezone_for_dates_and_labels(self):
        self.c.tz = connector_mod.normalize_timezone("Asia/Shanghai")
        start_ts = int(datetime.fromisoformat("2026-12-30T00:00:00+08:00").timestamp())
        end_ts = int(datetime.fromisoformat("2026-12-31T00:00:00+08:00").timestamp())
        event_start = int(datetime.fromisoformat("2026-12-30T09:00:00+08:00").timestamp())
        event_end = int(datetime.fromisoformat("2026-12-30T09:30:00+08:00").timestamp())
        backend_events = mock.Mock(return_value=[
            {"id": "i1", "title": "Standup", "calendar": "Work", "start": event_start, "end": event_end,
             "all_day": False, "url": "https://calendar.example/e1"},
            {"id": "i2", "title": "Offsite", "calendar": "Team", "start": start_ts,
             "end": int(datetime.fromisoformat("2026-12-30T23:59:00+08:00").timestamp()),
             "all_day": True, "url": ""},
        ])
        self.backend.calendar_events = backend_events
        out = self.c.tools_call({"name": "larkx_calendar_events", "args": {
            "start": "2026-12-30", "end": "2026-12-31"}})["text"]
        backend_events.assert_called_once_with(start_ts, end_ts, 100)
        lines = out.splitlines()
        self.assertEqual(lines[0].split("\t")[2:4], ["2026-12-30T09:00:00+08:00", "2026-12-30T09:30:00+08:00"])
        self.assertEqual(lines[1].split("\t")[2:4], ["2026-12-30", "2026-12-30"])
        # RFC3339 times stay absolute; only their label follows the hub's zone.
        backend_events.reset_mock()
        out = self.c.tools_call({"name": "larkx_calendar_events", "args": {
            "start": "2026-12-30T01:00:00Z", "end": "2026-12-30T01:30:00Z"}})["text"]
        backend_events.assert_called_once_with(event_start, event_end, 100)
        self.assertEqual(out.splitlines()[0].split("\t")[2], "2026-12-30T09:00:00+08:00")

    def test_invalid_or_absent_hub_timezone_falls_back_to_local_time(self):
        for name in (None, "", "Not/AZone", "UTC+8"):
            self.assertIsNone(connector_mod.normalize_timezone(name))
        self.assertEqual(connector_mod.normalize_timezone("Asia/Shanghai"), ZoneInfo("Asia/Shanghai"))
        self.c.tz = connector_mod.normalize_timezone("Not/AZone")
        backend_events = mock.Mock(return_value=[])
        self.backend.calendar_events = backend_events
        self.c.tools_call({"name": "larkx_calendar_events", "args": {"start": "2026-12-30", "end": "2026-12-31"}})
        self.assertEqual(backend_events.call_args.args[:2], (
            int(datetime(2026, 12, 30).astimezone().timestamp()),
            int(datetime(2026, 12, 31).astimezone().timestamp()),
        ))
        at = int(datetime(2026, 12, 30, 9, 0).astimezone().timestamp())
        when = datetime.fromtimestamp(at).astimezone()
        expected = when.isoformat(timespec="seconds")
        expected = expected[:-6] + "Z" if expected.endswith("+00:00") else expected
        self.assertEqual(connector_mod._when_label(at, False, None), expected)
        self.assertEqual(connector_mod._when_label(at, True, None), when.strftime("%Y-%m-%d"))
        utc_at = int(datetime.fromisoformat("2026-12-30T01:00:00+00:00").timestamp())
        self.assertEqual(connector_mod._when_label(utc_at, False, ZoneInfo("UTC")), "2026-12-30T01:00:00Z")
        self.assertEqual(connector_mod._when_label(utc_at, False, ZoneInfo("Asia/Shanghai")), "2026-12-30T09:00:00+08:00")
        self.assertEqual(connector_mod._when_label(0, False, ZoneInfo("Asia/Shanghai")), "")

    def test_initialize_hands_hub_timezone_to_connector(self):
        def init_tz(params):
            with tempfile.TemporaryDirectory() as data_dir, mock.patch.object(Connector, "start"):
                plugin = main_mod.Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: Backend())
                plugin.initialize({"protocol": main_mod.PROTOCOL, "extension": {"data_dir": data_dir}, **params})
                try:
                    return plugin.connector.tz
                finally:
                    plugin.connector.close()

        self.assertEqual(init_tz({"hub": {"timezone": "Asia/Shanghai"}}), ZoneInfo("Asia/Shanghai"))
        self.assertIsNone(init_tz({}))
        self.assertIsNone(init_tz({"hub": None}))
        self.assertIsNone(init_tz({"hub": {"timezone": ""}}))
        self.assertIsNone(init_tz({"hub": {"timezone": "Not/AZone"}}))

    def test_calendar_operations_refresh_the_hub_timezone_from_hub_context(self):
        self.c.tz = connector_mod.normalize_timezone("Asia/Shanghai")
        seen = []

        def context(method, params):
            seen.append((method, params))
            return {"timezone": "America/New_York", "locale": "en"}

        self.hub.call = context
        backend_events = mock.Mock(return_value=[])
        self.backend.calendar_events = backend_events
        self.c.tools_call({"name": "larkx_calendar_events", "args": {"start": "2026-12-30", "end": "2026-12-31"}})
        self.assertEqual(seen, [("hub.context", {})])
        self.assertEqual(self.c.tz, ZoneInfo("America/New_York"))
        self.assertEqual(backend_events.call_args.args[:2], (
            int(datetime.fromisoformat("2026-12-30T00:00:00-05:00").timestamp()),
            int(datetime.fromisoformat("2026-12-31T00:00:00-05:00").timestamp())))

        # A hub that does not answer hub.context keeps the last zone.
        self.hub.call = mock.Mock(side_effect=RuntimeError("offline"))
        backend_events.reset_mock()
        self.c.tools_call({"name": "larkx_calendar_events", "args": {"start": "2026-12-30", "end": "2026-12-31"}})
        self.assertEqual(self.c.tz, ZoneInfo("America/New_York"))
        self.assertEqual(backend_events.call_args.args[:2], (
            int(datetime.fromisoformat("2026-12-30T00:00:00-05:00").timestamp()),
            int(datetime.fromisoformat("2026-12-31T00:00:00-05:00").timestamp())))

        # A later timezone change is picked up for the KB items list too; an empty zone falls back to local time.
        self.hub.call = mock.Mock(return_value={"timezone": "Europe/Berlin"})
        self.c._calendar_items()
        self.assertEqual(self.c.tz, ZoneInfo("Europe/Berlin"))
        self.hub.call = mock.Mock(return_value={"timezone": ""})
        self.c._calendar_items()
        self.assertIsNone(self.c.tz)

    def test_tool_rejects_bad_dates_and_windows(self):
        self.backend.calendar_events = mock.Mock(return_value=[])
        cases = [
            ({"start": "tomorrow"}, "start is not a date"),
            ({"start": "2026-01-01", "end": "next week"}, "end is not a date"),
            ({"start": "2026-01-02", "end": "2026-01-01"}, "end must be after start."),
            ({"start": "2026-01-01T00:00:00Z", "end": "2026-01-01T00:00:00Z"}, "end must be after start."),
        ]
        for args, message in cases:
            with self.subTest(args=args), self.assertRaises(RpcError) as ctx:
                self.c.tools_call({"name": "larkx_calendar_events", "args": args})
            self.assertEqual(ctx.exception.code, "invalid_params")
            self.assertIn(message, ctx.exception.message)

    def test_tool_signed_out_unsupported_and_backend_errors(self):
        self.c._signed_in = False
        with self.assertRaises(RpcError):
            self.c.tools_call({"name": "larkx_calendar_events", "args": {}})
        self.c._signed_in = True
        with self.assertRaises(RpcError) as ctx:
            self.c.tools_call({"name": "larkx_calendar_events", "args": {}})
        self.assertEqual(ctx.exception.code, "unavailable")
        for error, code in ((RateLimitedError("slow", 1000), "rate_limited"),
                            (Expired(), "not_signed_in"),
                            (RuntimeError("upstream down"), "unavailable")):
            self.backend.calendar_events = mock.Mock(side_effect=error)
            with self.subTest(error=type(error).__name__), self.assertRaises(RpcError) as ctx:
                self.c.tools_call({"name": "larkx_calendar_events", "args": {}})
            self.assertEqual(ctx.exception.code, code)

    def test_items_list_adds_events_and_meetings_after_docs(self):
        now = self.NOW
        all_events = self.window_events()
        calls = []

        def calendar_events(start, end, limit=100, order="oldest"):
            calls.append((start, end, limit, order))
            window = sorted((e for e in all_events if start <= e["start"] < end), key=lambda e: e["start"])
            if order == "newest":
                window.reverse()
            return window[:limit]

        self.backend.calendar_events = calendar_events
        self.backend.search_docs = mock.Mock(return_value={"hits": [
            {"token": "tok1", "title": "Doc", "url": "https://team.example/doc", "update_at": now - 60,
             "last_open_at": now - 30, "owner_id": ME},
        ]})
        with mock.patch.object(connector_mod.time, "time", return_value=now):
            items = self.c.items_list({})["items"]
        self.assertEqual(calls, [
            (now - self.DAY, now + 8 * self.DAY, 200, "oldest"),
            (now - self.DAY, now + 8 * self.DAY, 200, "newest"),
            (now - 90 * self.DAY, now - self.DAY, 30, "newest"),
        ])
        self.assertEqual([(i["kind"], i["id"]) for i in items],
                         [("docs", "tok1"), ("events", "e3"), ("events", "e1"), ("events", "e2"),
                          ("events", "e4"), ("events", "e6")])
        self.assertEqual(items[0]["canonical_key"], "feishu_doc:tok1")
        by_id = {i["id"]: i for i in items}
        self.assertEqual(by_id["e1"], {
            "kind": "events", "id": "e1", "title": "Standup",
            "url": "https://calendar.example/event/e1", "where": "Work",
            "at": rfc3339(now - 1800), "end_at": rfc3339(now - 900),
        })
        self.assertNotIn("where", by_id["e3"])
        self.assertNotIn("end_at", by_id["e4"])
        self.assertEqual(by_id["e4"]["kind"], "events")
        self.assertEqual(by_id["e4"]["where"], "Work")
        self.assertEqual(by_id["e4"]["at"], rfc3339(now - self.DAY - 1))

    def test_items_list_sanitizes_calendar_item_ids(self):
        now = self.NOW
        self.backend.calendar_events = mock.Mock(return_value=[
            {"id": "i/1 2", "title": "Sprint", "calendar": "Work", "start": now + 60, "end": now + 120,
             "all_day": False, "url": ""},
        ])
        with mock.patch.object(connector_mod.time, "time", return_value=now):
            items = self.c.items_list({})["items"]
        self.assertEqual([(i["kind"], i["id"]) for i in items], [("events", "i_1_2")])

    def test_items_list_calendar_failure_keeps_docs_and_logs_only_type(self):
        self.backend.search_docs = mock.Mock(return_value={"hits": [
            {"token": "tok1", "title": "Doc", "url": "https://team.example/doc", "update_at": 1700000000},
        ]})
        self.backend.calendar_events = mock.Mock(side_effect=RuntimeError("secret cookie value"))
        items = self.c.items_list({})["items"]
        self.assertEqual([(i["kind"], i["id"]) for i in items], [("docs", "tok1")])
        logs = "\n".join(self.hub.logs)
        self.assertIn("listing calendar events failed: RuntimeError", logs)
        self.assertIn("listing calendar meetings failed: RuntimeError", logs)
        self.assertNotIn("secret cookie value", logs)

    def test_items_list_one_calendar_window_failing_keeps_the_others(self):
        now = self.NOW
        events = self.window_events()
        calls = []

        def calendar_events(start, end, limit=100, order="oldest"):
            calls.append(order)
            if len(calls) == 2:
                raise ValueError("private detail")
            return sorted((e for e in events if start <= e["start"] < end),
                          key=lambda e: e["start"], reverse=(order == "newest"))

        self.backend.search_docs = mock.Mock(return_value={"hits": []})
        self.backend.calendar_events = calendar_events
        with mock.patch.object(connector_mod.time, "time", return_value=now):
            items = self.c.items_list({})["items"]
        self.assertEqual([(i["kind"], i["id"]) for i in items],
                         [("events", "e3"), ("events", "e1"), ("events", "e2"), ("events", "e4"), ("events", "e6")])
        logs = "\n".join(self.hub.logs)
        self.assertIn("listing calendar events failed: ValueError", logs)
        self.assertNotIn("private detail", logs)

    def test_items_list_old_backend_without_order_or_calendar(self):
        now = self.NOW
        self.assertEqual(self.c.items_list({})["items"], [])
        event = {"id": "e1", "title": "Standup", "calendar": "Work", "start": now - 60, "end": now + 60,
                 "all_day": False, "url": ""}
        calls = []

        def calendar_events(start, end, limit=100):
            calls.append((start, end, limit))
            return [event]

        self.backend.calendar_events = calendar_events
        with mock.patch.object(connector_mod.time, "time", return_value=now):
            items = self.c.items_list({})["items"]
        self.assertEqual([(i["kind"], i["id"]) for i in items], [("events", "e1")])
        self.assertEqual(len(calls), 3)
        self.assertEqual(calls[0][:2], (now - self.DAY, now + 8 * self.DAY))


class NormalizeTest(unittest.TestCase):
    def key(self, msg_type, data):
        return data.get("key", "")

    def test_card_uses_full_body_and_visible_links(self):
        raw = {"header": {"property": {"title": {"property": {"content": "Build"}}}},
               "body": {"elements": [{"tag": "div", "property": {"fields": [
                   {"text": {"tag": "markdown", "property": {"elements": [
                       {"tag": "plain_text", "property": {"content": "x" * 2200}},
                       {"tag": "link", "property": {"content": "Report", "url": {"url": "https://example.org/report"}}},
                       {"tag": "button", "property": {"text": "Hidden", "url": "javascript:bad"}}]}}}]}}]}}
        m = normalize({"msg_type_name": "CARD", "content": "[卡片] Preview",
                       "content_data": {"jsonCard": json.dumps(raw)}}, self.key)
        self.assertTrue(m["text"].startswith("[卡片] Build"))
        self.assertIn("[Report](https://example.org/report)", m["text"])
        self.assertNotIn("javascript:", m["text"])
        self.assertNotIn('"property"', m["text"])

    def test_a_text(self):
        m = normalize({"msg_id": "1", "chat_id": "2", "chat_type": 1, "position": "7", "from_id": "3", "msg_type": 4, "msg_type_name": "TEXT",
                       "content": "你好", "create_time": "1793000000", "root_id": "0", "parent_id": "0"}, self.key)
        self.assertEqual((m["id"], m["chat"], m["chat_kind"], m["position"], m["at"], m["root"], m["parent"]),
                         ("1", "2", "dm", 7, 1793000000.0, "", ""))

    def test_milliseconds_become_seconds(self):
        self.assertEqual(normalize({"create_time": 1793000000000}, self.key)["at"], 1793000000.0)

    @staticmethod
    def prop(*fields):
        """A rich text element's property: (field number, string) pairs, as protobuf writes them."""
        out = b""
        for number, value in fields:
            raw = value.encode()
            n = len(raw)
            varint = bytearray()
            while n >= 0x80:
                varint.append((n & 0x7F) | 0x80)
                n >>= 7
            varint.append(n)
            out += bytes([number << 3 | 2]) + bytes(varint) + raw
        return out

    def rich(self, *elements):
        """TextContent / PostContent as protobuf_to_dict gives it: (tag, property) elements in order."""
        ids = [str(i) for i in range(1, len(elements) + 1)]
        return {"richText": {"elementIds": ids, "elements": {"dictionary": {
            i: {"tag": tag, "property": prop} for i, (tag, prop) in zip(ids, elements)}}}}

    def node(self, tag, text=None, children=(), fields=None):
        """A synthetic tree node; fields can override TextProperty.content for links and images."""
        fields = ((1, text),) if fields is None and text is not None else (fields or ())
        return {"tag": tag, "property": self.prop(*fields), "childIds": list(children)}

    def tree(self, roots, nodes):
        return {"richText": {"elementIds": list(roots), "elements": {"dictionary": nodes}}}

    def test_styles_and_literal_markup_become_safe_markdown(self):
        data = self.rich((7, self.prop((1, "粗体"))), (1, self.prop((1, " "))),
                         (8, self.prop((1, "斜体"))), (1, self.prop((1, " "))),
                         (9, self.prop((1, "下划线"))), (1, self.prop((1, " *literal* [label] <script>"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["text"], "原始纯文本")
        self.assertEqual(m["markdown"], "**粗体** *斜体* 下划线 \\*literal\\* \\[label\\] \\<script\\>")

    def test_nested_unordered_and_ordered_lists_keep_their_structure(self):
        nodes = {
            "ul": self.node(26, children=("first", "second")),
            "first": self.node(28, "第一项", ("nested",)),
            "nested": self.node(27, children=("nested-item",)),
            "nested-item": self.node(28, "嵌套项"),
            "second": self.node(28, "第二项"),
            "ol": self.node(27, children=("one", "two")),
            "one": self.node(28, "甲"),
            "two": self.node(28, "乙"),
        }
        data = self.tree(("ul", "ol"), nodes)
        m = normalize({"msg_type": 2, "msg_type_name": "POST", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["text"], "原始纯文本")
        self.assertEqual(m["markdown"], "\\[富文本\\] \n- 第一项\n  1. 嵌套项\n- 第二项\n\n1. 甲\n2. 乙")

    def test_text_and_media_around_a_nested_list_keep_child_order(self):
        nodes = {
            "list": self.node(26, children=("item",)),
            "item": self.node(28, children=("before", "nested", "after", "image")),
            "before": self.node(1, "之前"),
            "nested": self.node(26, children=("nested-item",)),
            "nested-item": self.node(28, "子项"),
            "after": self.node(1, "之后"),
            "image": self.node(2, fields=((2, "img_synthetic"),)),
        }
        data = self.tree(("list",), nodes)
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["markdown"], "- 之前\n  - 子项\n  之后\\[图片\\]")

    def test_a_non_integer_tag_falls_back_without_losing_the_message(self):
        data = self.rich((1, self.prop((1, "bad tag"))))
        data["richText"]["elements"]["dictionary"]["1"]["tag"] = []
        for name, number in (("TEXT", 4), ("POST", 2)):
            m = normalize({"msg_type": number, "msg_type_name": name, "content": "原始纯文本", "content_data": data}, self.key)
            self.assertEqual((m["text"], m["markdown"]), ("原始纯文本", ""))

    def test_inline_and_block_code_use_safe_delimiters(self):
        data = self.rich((30, self.prop((1, "a`b"))), (1, self.prop((1, "\n"))),
                         (31, self.prop((1, "print('<ok>')\n```"))), (1, self.prop((1, " "))),
                         (30, self.prop((1, "`tick`"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["markdown"], "``a`b``\n\n````\nprint('<ok>')\n```\n````\n\n `` `tick` ``")

    def test_inline_code_newlines_cannot_open_an_html_block(self):
        data = self.rich((30, self.prop((1, "before\n\n<script>alert(1)</script>\nafter"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["markdown"], "`before  <script>alert(1)</script> after`")

    def test_a_code_block_after_text_starts_its_fence_on_a_new_line(self):
        data = self.rich((1, self.prop((1, "before"))), (31, self.prop((1, "<script>alert(1)</script>"))),
                         (1, self.prop((1, "after"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["markdown"], "before\n```\n<script>alert(1)</script>\n```\n\nafter")

    def test_links_keep_titles_and_reject_active_schemes(self):
        data = self.rich((6, self.prop((1, "https://example.com/docs"), (2, "文档 [v1]"))),
                         (1, self.prop((1, " "))), (17, self.prop((1, "https://example.com/plain"))),
                         (1, self.prop((1, " "))), (6, self.prop((1, "javascript:alert(1)"), (2, "危险链接"))),
                         (1, self.prop((1, " "))), (6, self.prop((1, "https://example.com/a(b)"), (2, "括号"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["markdown"], "[文档 \\[v1\\]](https://example.com/docs) <https://example.com/plain> 危险链接 "
                                        "[括号](https://example.com/a%28b%29)")
        self.assertNotIn("](javascript:", m["markdown"])

    def test_rich_markdown_does_not_move_plain_mention_spans(self):
        data = self.rich((7, self.prop((1, "重要"))), (1, self.prop((1, " "))),
                         (5, self.prop((1, "7001"), (2, "@Example"))), (1, self.prop((1, " 总结"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "重要 @Example 总结", "content_data": data}, self.key)
        self.assertEqual(m["markdown"], "**重要** \\@Example 总结")
        self.assertEqual(m["text"], "重要 @Example 总结")
        self.assertEqual(m["mentions"], [{"id": "7001", "start": 3, "end": 11, "label": "@Example"}])
        self.assertEqual(mention_request(m["text"], m["mentions"], "7001"), "重要  总结")

    def test_a_pasted_doc_link_keeps_its_title_and_address(self):
        # 2026-11-12: LarkAgentX's text dropped the A element whole, so only the words before the link arrived.
        url = "https://example.feishu.cn/docx/AbC123"
        data = self.rich((1, self.prop((1, "请看一下 "))), (6, self.prop((1, url), (2, "示例文档"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "请看一下 ", "content_data": data}, self.key)
        self.assertEqual(m["text"], "请看一下 示例文档 " + url)

    def test_a_link_in_the_middle_keeps_its_place_and_stays_apart_from_the_next_words(self):
        url = "https://example.com/a"
        data = self.rich((1, self.prop((1, "看"))), (6, self.prop((1, url), (3, url))), (1, self.prop((1, "，周五前回复"))),
                         (5, self.prop((1, "ou_1"), (2, "@小王"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "看，周五前回复@小王", "content_data": data}, self.key)
        self.assertEqual(m["text"], "看 " + url + " ，周五前回复@小王")

    def test_a_post_with_a_link_keeps_larkagentxs_title_line(self):
        data = self.rich((3, self.prop((1, "正文"))), (6, self.prop((1, "https://example.com/b"), (2, "链接"))))
        data["title"] = "周报"
        m = normalize({"msg_type": 2, "msg_type_name": "POST", "content": "[富文本] 周报\n正文\n", "content_data": data}, self.key)
        self.assertEqual(m["text"], "[富文本] 周报\n正文\n链接 https://example.com/b")

    def test_emotion_without_link_retains_its_key(self):
        data = self.rich((1, self.prop((1, "你好"))), (10, self.prop((1, "smile"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "你好[表情]", "content_data": data}, self.key)
        self.assertEqual(m["text"], "你好[表情:smile]")

    def test_unreadable_emotion_keeps_the_original_text(self):
        data = self.rich((10, b"\x0a\xff\x01"))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "你好[表情]", "content_data": data}, self.key)
        self.assertEqual(m["text"], "你好[表情]")

    def test_post_keeps_emotion_order_and_title(self):
        data = self.rich((10, self.prop((1, "OK"))), (1, self.prop((1, "Hi"))), (10, self.prop((1, "SMILE"))))
        data["title"] = "Post"
        m = normalize({"msg_type": 2, "msg_type_name": "POST", "content_data": data}, self.key)
        self.assertEqual(m["text"], "[富文本] Post\n[表情:OK]Hi[表情:SMILE]")

    def test_a_malformed_link_property_does_not_break_the_message(self):
        data = self.rich((1, self.prop((1, "看 "))), (6, b"\x0a\xff\x01"))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "看 ", "content_data": data}, self.key)
        self.assertEqual(m["text"], "看 ")

    def test_a_link_that_renders_empty_keeps_larkagentxs_text(self):
        # LarkAgentX falls back to its text when the rich text renders as nothing; so does the rebuild.
        data = self.rich((6, self.prop((4, "x"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原文", "content_data": data}, self.key)
        self.assertEqual(m["text"], "原文")

    def test_a_repeated_link_field_reads_as_protobuf_reads_it(self):
        # A non-repeated field written twice is its last value in protobuf.
        data = self.rich((6, self.prop((1, "https://example.com/old"), (1, "https://example.com/new"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "", "content_data": data}, self.key)
        self.assertEqual(m["text"], "https://example.com/new")

    def test_a_link_and_a_self_mention_share_one_text(self):
        # The spans follow the text with its link: a span counted in LarkAgentX's text, which has no link, would miss.
        url = "https://example.com/c"
        data = self.rich((1, self.prop((1, "看 "))), (6, self.prop((1, url), (3, url))), (5, self.prop((1, "7001"), (2, "@Example"))),
                         (1, self.prop((1, " 总结一下"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "看 @Example 总结一下", "content_data": data}, self.key)
        self.assertEqual(m["text"], "看 " + url + " @Example 总结一下")
        self.assertEqual(m["mentions"], [{"id": "7001", "start": len("看 " + url + " "), "end": len("看 " + url + " @Example"),
                                          "label": "@Example"}])
        self.assertEqual(mention_request(m["text"], m["mentions"], "7001"), "看 " + url + "  总结一下")

    def test_a_post_with_a_link_shifts_its_spans_past_the_title(self):
        url = "https://example.com/d"
        data = self.rich((5, self.prop((1, "7001"), (2, "@Example"))), (1, self.prop((1, " 看 "))), (6, self.prop((1, url))))
        data["title"] = "周报"
        m = normalize({"msg_type": 4, "msg_type_name": "POST", "content": "[富文本] 周报\n@Example 看 ", "content_data": data}, self.key)
        self.assertEqual(m["text"], "[富文本] 周报\n@Example 看 " + url)
        span = m["mentions"][0]
        self.assertEqual(m["text"][span["start"]:span["end"]], "@Example")

    def test_without_a_link_the_spans_stay_on_larkagentxs_text(self):
        data = self.rich((5, self.prop((1, "7001"), (2, "@Example"))), (1, self.prop((1, " 总结"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "@Example 总结", "content_data": data}, self.key)
        self.assertEqual((m["text"], m["mentions"]), ("@Example 总结", [{"id": "7001", "start": 0, "end": 8, "label": "@Example"}]))

    def text_of(self, data, content="原文"):
        return normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": content, "content_data": data}, self.key)["text"]

    def test_a_decoder_of_another_shape_keeps_larkagentxs_text(self):
        # Review of #570: none of these may raise; each keeps the text LarkAgentX gave.
        link = (6, self.prop((1, "https://example.com/e")))
        for dictionary in (None, [], "x", 7):
            self.assertEqual(self.text_of({"richText": {"elementIds": ["1"], "elements": {"dictionary": dictionary}}}), "原文")
        for rich in (None, [], "x", {"elements": None}, {"elements": []}, {"elements": {"dictionary": {}}, "elementIds": "12"}):
            m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原文", "content_data": {"richText": rich}}, self.key)
            self.assertEqual((m["text"], m["mentions"]), ("原文", []))
        data = self.rich((1, self.prop((1, "看 "))), link)
        data["richText"]["elementIds"] = [["1"], {"k": 1}, None, "1", "2"]  # unhashable and non-string ids
        self.assertEqual(self.text_of(data), "看 https://example.com/e")
        data = self.rich(link)
        data["richText"]["elements"]["dictionary"]["3"] = None  # an element that is not a dictionary
        data["richText"]["elements"]["dictionary"]["4"] = "x"
        self.assertEqual(self.text_of(data), "https://example.com/e")
        data = self.rich((1, "看"), link)  # a property decoded as a string instead of bytes
        self.assertEqual(self.text_of(data), "https://example.com/e")
        data = self.rich((6, "https://example.com/e"))
        self.assertEqual(self.text_of(data), "原文")

    def test_a_length_past_the_end_reads_no_address(self):
        # Review of #570: a truncated href is not taken as a shorter one; with no link added LarkAgentX's text stays.
        truncated = bytes([1 << 3 | 2, 50]) + b"https://ex"
        self.assertEqual(self.text_of(self.rich((1, self.prop((1, "看 "))), (6, truncated)), "看 "), "看 ")
        fixed = bytes([2 << 3 | 1]) + b"\x00" * 3  # a fixed64 with only 3 of its 8 bytes
        self.assertEqual(self.text_of(self.rich((6, fixed)), "原文"), "原文")

    def test_an_overlong_varint_ends_the_read_at_once(self):
        # Review of #570: a run of continuation bytes is not read as one huge number.
        from larkx_persona.real import _fields
        overlong = b"\x80" * 100000 + b"\x01"
        started = time.monotonic()
        self.assertEqual(_fields(overlong), {})
        self.assertEqual(_fields(bytes([1 << 3 | 2]) + b"\xff" * 11 + b"\x01"), {})
        self.assertLess(time.monotonic() - started, 1)
        self.assertEqual(self.text_of(self.rich((1, self.prop((1, "看 "))), (6, overlong)), "看 "), "看 ")

    def test_a_linked_post_keeps_its_body_s_leading_lines(self):
        url = "https://example.com/f"
        data = self.rich((1, self.prop((1, "\n  缩进的第一行 "))), (6, self.prop((1, url))))
        data["title"] = "周报"
        m = normalize({"msg_type": 2, "msg_type_name": "POST", "content": "[富文本] 周报\n\n  缩进的第一行", "content_data": data}, self.key)
        self.assertEqual(m["text"], "[富文本] 周报\n\n  缩进的第一行 " + url)

    def test_an_empty_element_after_a_link_keeps_it_apart_from_the_next_words(self):
        data = self.rich((6, self.prop((1, "https://example.com"))), (6, self.prop((2, ""))), (1, self.prop((1, "next"))))
        self.assertEqual(self.text_of(data), "https://example.com next")

    def test_an_anchor_with_no_readable_address_keeps_larkagentxs_text(self):
        # Review of #570: replace LarkAgentX's text only when a link was really added.
        self.assertEqual(self.text_of(self.rich((1, self.prop((1, "看 "))), (6, self.prop((2, "只有标题")))), "看 "), "看 ")
        anchored = {"richText": {"elementIds": [], "anchorIds": ["9"], "elements": {"dictionary": {}}}}
        self.assertEqual(self.text_of(anchored, "看 "), "看 ")
        unreadable = self.rich((1, self.prop((1, "看 "))), (6, b"\xff\xff"))
        self.assertEqual(self.text_of(unreadable, "看 "), "看 ")

    def test_media(self):
        image = normalize({"msg_type_name": "IMAGE", "content_data": {"key": "k"}}, self.key)
        self.assertEqual(image["media"], [{"kind": "image", "key": "k"}])
        document = normalize({"msg_type_name": "FILE", "content_data": {
            "key": "k", "name": "a.pdf", "size": "2048", "mime": "application/pdf"}}, self.key)
        self.assertEqual(document["media"], [
            {"kind": "file", "name": "a.pdf", "key": "k", "size": 2048, "mime": "application/pdf"}])
        voice = normalize({"msg_type_name": "AUDIO", "content_data": {
            "key": "a", "size": 512, "duration": 3200}}, self.key)
        self.assertEqual(voice["media"], [{"kind": "voice", "key": "a", "size": 512, "duration_ms": 3200}])
        video = normalize({"msg_type_name": "MEDIA", "content_data": {
            "key": "v", "name": "clip.mp4", "size": 4096, "mime": "video/mp4", "duration": "12000",
            "image": {"cover": {"key": "c", "width": 640, "height": 360}}}}, self.key)
        self.assertEqual(video["media"], [{
            "kind": "video", "name": "clip.mp4", "key": "v", "size": 4096, "mime": "video/mp4",
            "duration_ms": 12000, "cover": "c", "cover_width": 640, "cover_height": 360}])

    def test_routing_topic_id_extraction(self):
        dm = normalize({"msg_id": "10", "chat_id": "c_dm", "chat_type": 1, "root_id": "9", "scope": "chat", "anchor": ""}, self.key)
        self.assertEqual((dm["chat_kind"], dm["topic_id"]), ("dm", ""))

        reg = normalize({"msg_id": "11", "chat_id": "g1", "chat_type": 2, "root_id": "0", "scope": "chat", "anchor": ""}, self.key)
        self.assertEqual((reg["chat_kind"], reg["topic_id"]), ("group", ""))

        reply = normalize({"msg_id": "12", "chat_id": "g1", "chat_type": 2, "root_id": "11", "scope": "topic", "anchor": "11"}, self.key)
        self.assertEqual((reply["chat_kind"], reply["topic_id"]), ("group", "11"))

        topic_group_root = normalize({"msg_id": "13", "chat_id": "g_topic", "chat_type": 3, "msg_type_name": "TEXT", "root_id": "0"}, self.key)
        self.assertEqual((topic_group_root["chat_kind"], topic_group_root["topic_id"]), ("group", "13"))

        dispatched_topic_root = normalize({"msg_id": "14", "chat_id": "g_topic2", "chat_type": 2, "scope": "topic", "anchor": "14"}, self.key)
        self.assertEqual((dispatched_topic_root["chat_kind"], dispatched_topic_root["topic_id"]), ("group", "14"))

        # Synthetic defensive fallback cases: pinned LarkAgentX (97ad48e) folds threadId into anchor and does not
        # emit a top-level thread_id key, so these verify normalize() stays safe if a future payload/fixture adds one.
        explicit_thread = normalize({"msg_id": "15", "chat_id": "g1", "chat_type": 2, "thread_id": "omt_99", "root_id": "11"}, self.key)
        self.assertEqual((explicit_thread["chat_kind"], explicit_thread["topic_id"]), ("group", "omt_99"))

        chat_scope_zero_root = normalize(
            {"msg_id": "16", "chat_id": "g1", "chat_type": 2, "scope": "chat", "root_id": "0", "thread_id": "omt_99"}, self.key
        )
        self.assertEqual((chat_scope_zero_root["chat_kind"], chat_scope_zero_root["topic_id"]), ("group", "omt_99"))
        self.assertEqual(_channel_routing(chat_scope_zero_root), {"chat_id": "g1", "chat_kind": "topic", "topic_id": "omt_99"})

        chat_scope_empty_root = normalize(
            {"msg_id": "17", "chat_id": "g1", "chat_type": 2, "scope": "chat", "root_id": "", "thread_id": "omt_100"}, self.key
        )
        self.assertEqual((chat_scope_empty_root["chat_kind"], chat_scope_empty_root["topic_id"]), ("group", "omt_100"))
        self.assertEqual(_channel_routing(chat_scope_empty_root), {"chat_id": "g1", "chat_kind": "topic", "topic_id": "omt_100"})

        dm_with_thread = normalize(
            {"msg_id": "18", "chat_id": "c_dm", "chat_type": 1, "scope": "chat", "root_id": "9", "thread_id": "omt_99"}, self.key
        )
        self.assertEqual((dm_with_thread["chat_kind"], dm_with_thread["topic_id"]), ("dm", ""))
        self.assertEqual(_channel_routing(dm_with_thread), {"chat_id": "c_dm", "chat_kind": "direct"})

        # Regression: chat_type=3 topic-group root still gets msg_id even when scope="chat" and no root/thread IDs.
        topic_group_chat_scope = normalize(
            {"msg_id": "19", "chat_id": "g_topic", "chat_type": 3, "msg_type_name": "TEXT",
             "scope": "chat", "root_id": "0", "thread_id": ""}, self.key
        )
        self.assertEqual((topic_group_chat_scope["chat_kind"], topic_group_chat_scope["topic_id"]), ("group", "19"))
        self.assertEqual(_channel_routing(topic_group_chat_scope), {"chat_id": "g_topic", "chat_kind": "topic", "topic_id": "19"})

        topic_group_system = normalize(
            {"msg_id": "20", "chat_id": "g_topic", "chat_type": 3, "msg_type_name": "SYSTEM",
             "scope": "chat", "root_id": "0", "thread_id": ""}, self.key
        )
        self.assertEqual((topic_group_system["chat_kind"], topic_group_system["topic_id"]), ("group", ""))

        # When agent_group_topics is off (topics=False), group/topic messages suppress chat_kind and topic_id.
        self.assertEqual(_channel_routing(reply, topics=False), {"chat_id": "g1"})
        self.assertEqual(_channel_routing(topic_group_chat_scope, topics=False), {"chat_id": "g_topic"})
        self.assertEqual(_channel_routing(dm_with_thread, topics=False), {"chat_id": "c_dm", "chat_kind": "direct"})

    def test_tag49_markdown_readback_preserves_suffix_and_blocks_agent_loop(self):
        body = (
            "/agent echo\n"
            "## Report\n"
            "- `foo_bar` check [docs](https://example.com/a)\n"
            "<script>alert(1)</script> [xss](javascript:alert(1))\n\n"
            + AGENT_SUFFIX
        )
        data = self.rich((49, self.prop((1, body))))
        m = normalize({"msg_id": "21", "chat_id": "c1", "msg_type": 2, "msg_type_name": "POST", "content": "[富文本]", "content_data": data}, self.key)
        self.assertTrue(m["text"].rstrip().endswith(AGENT_SUFFIX))
        self.assertIn("## Report", m["text"])
        self.assertIn("[docs](https://example.com/a)", m["markdown"])
        self.assertNotIn("<script>", m["markdown"])
        self.assertNotIn("javascript:", m["markdown"])
        connector = Connector(Backend(), mock.Mock(spec=Store), Hub())
        self.assertIsNone(connector._agent_request(m, ME))
        connector.store.claimed.assert_not_called()

    def test_tag49_mixed_with_at_and_links_keeps_mention_spans_aligned(self):
        nodes = {
            "md1": self.node(49, fields=((1, "## Status\n- **done**"),)),
            "p1": self.node(3, children=("at1", "t1", "a1")),
            "at1": self.node(5, fields=((1, "7001"), (2, "@Example"))),
            "t1": self.node(1, " see "),
            "a1": self.node(6, fields=((1, "https://example.com/b"), (2, "docs"))),
            "md2": self.node(49, fields=((1, AGENT_SUFFIX),)),
        }
        data = self.tree(("md1", "p1", "md2"), nodes)
        m = normalize({"msg_id": "22", "chat_id": "c1", "msg_type": 2, "msg_type_name": "POST", "content": "[富文本]", "content_data": data}, self.key)
        self.assertTrue(m["text"].endswith(AGENT_SUFFIX))
        self.assertIn("docs https://example.com/b", m["text"])
        self.assertEqual(len(m["mentions"]), 1)
        span = m["mentions"][0]
        self.assertEqual(span["id"], "7001")
        self.assertEqual(m["text"][span["start"]:span["end"]], "@Example")


if __name__ == "__main__":
    unittest.main()
