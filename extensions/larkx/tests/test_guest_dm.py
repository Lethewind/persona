"""Allowlisted non-owner DM triggers and their destination-bound text answers.

All ids and messages here are synthetic. Run from extensions/larkx:
python3 -I -B -m unittest discover -s tests
"""
import os
import sqlite3
import sys
import tempfile
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from test_agent import ChannelHub
from test_connector import ME, Backend, message

from larkx_persona.connector import AGENT_EMPTY, AGENT_PREFIX, AGENT_SUFFIX, Connector, HOOK_KEY
from larkx_persona.store import Store
from larkx_persona.wire import RpcError

GUEST = "u_guest"
OTHER = "u_other"
CHAT = "c_guest_dm"
OTHER_CHAT = "c_other_dm"
OWNER_LABEL = "@OwnerExample"


def guest_message(mid="g1", text="/agent help", **kwargs):
    kwargs.setdefault("sender", GUEST)
    kwargs.setdefault("kind", "dm")
    return message(mid, kwargs.pop("chat", CHAT), kwargs.pop("position", 1), text=text, **kwargs)


def owner_mention(mid="g2", text=OWNER_LABEL + " please help"):
    m = guest_message(mid, text)
    start = text.index(OWNER_LABEL)
    m["mentions"] = [{"id": ME, "start": start, "end": start + len(OWNER_LABEL), "label": OWNER_LABEL}]
    return m


class GuestDMTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.db_path = os.path.join(self.dir.name, "x.db")
        self.backend = Backend()
        self.hub = ChannelHub()
        self.store = Store(self.db_path)
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.c.guest_dm_enabled = True
        self.c.guest_dm_allowed_senders = frozenset((GUEST,))
        self.addCleanup(self.c.close)

    def allow_chats(self, *chats):
        self.c.guest_dm_allowed_chats = frozenset(chats)

    def handed(self):
        self.assertTrue(self.hub.got.wait(2), "nothing was handed to the hub")
        message = self.hub.received[-1]["message"]
        if message.get("owner") is False:
            deadline = time.time() + 2
            while self.store.guest_request(message["id"]) is None and time.time() < deadline:
                time.sleep(0.01)
            self.assertIsNotNone(self.store.guest_request(message["id"]))
        return message

    def nothing_handed(self):
        time.sleep(0.1)
        self.assertEqual(self.hub.received, [])

    def answer(self, ref="r1", **changes):
        p = {"ref": ref, "text": "answer", "kind": "answer", "reply_to": "g1"}
        p.update(changes)
        return self.c.channel_send(p)

    def test_default_off_and_empty_sender_list_do_not_report(self):
        self.c.guest_dm_enabled = False
        self.c._on_live(guest_message())
        self.nothing_handed()
        self.c.guest_dm_enabled = True
        self.c.guest_dm_allowed_senders = frozenset()
        self.c._on_live(guest_message("g2"))
        self.nothing_handed()

    def test_non_allowlisted_sender_and_chat_do_not_report(self):
        self.c._on_live(guest_message(sender=OTHER))
        self.allow_chats(OTHER_CHAT)
        self.c._on_live(guest_message("g2"))
        self.nothing_handed()

    def test_agent_dm_has_exact_guest_identity_and_no_owner_context(self):
        self.c.on_message(message("owner_1", CHAT, 0, sender=ME, text="private owner context"))
        self.c._on_live(guest_message(text="/agent please summarize"))
        got = self.handed()
        self.assertEqual(set(got), {"id", "text", "chat_id", "chat_kind", "owner", "guest"})
        self.assertEqual(got["id"], "g1")
        self.assertEqual(got["text"], "please summarize")
        self.assertEqual(got["chat_id"], CHAT)
        self.assertEqual(got["chat_kind"], "direct")
        self.assertIs(got["owner"], False)
        self.assertEqual(got["guest"], {"version": 1, "sender_id": GUEST, "chat_id": CHAT,
                                        "trigger": "agent", "request_id": "g1"})
        for key in ("thread", "topic", "topic_id", "root", "parent", "forward", "quote", "context",
                    "images", "files", "_agent_context"):
            self.assertNotIn(key, got)
        self.assertEqual(self.store.guest_request("g1")["chat"], CHAT)

    def test_image_bearing_post_is_reported_without_downloading_or_attaching_images(self):
        downloads = []
        self.backend.download = lambda *args: downloads.append(args) or ("image/png", b"png")
        m = guest_message(text="[富文本] \n/agent look\n[图片]", msg_type="POST",
                          media=[{"kind": "image", "key": "synthetic-image"}])
        self.c._on_live(m)
        got = self.handed()
        self.assertNotIn("images", got)
        self.assertEqual(downloads, [])

    def test_real_owner_mention_reports_mention_trigger_and_removes_span(self):
        self.c._on_live(owner_mention())
        got = self.handed()
        self.assertEqual(got["text"], "please help")
        self.assertEqual(got["guest"]["trigger"], "mention")
        self.assertEqual(got["guest"]["request_id"], "g2")

    def test_empty_agent_and_mention_use_the_owner_empty_request_text(self):
        self.c._on_live(guest_message(text="/agent"))
        self.assertEqual(self.handed()["text"], AGENT_EMPTY % AGENT_PREFIX)
        self.hub.received.clear()
        self.hub.got.clear()
        self.c._on_live(owner_mention("g2", OWNER_LABEL))
        self.assertEqual(self.handed()["text"], AGENT_EMPTY % AGENT_PREFIX)

    def test_group_history_old_topic_quote_and_plain_messages_do_not_report(self):
        topic = {"position": -3, "root": "topic_root", "parent": "topic_root", "in_topic": True}
        cases = [
            guest_message("g_group", kind="group"),
            guest_message("g_group_topic", kind="group", **topic),
            guest_message("g_old", at=time.time() - 3600),
            guest_message("g_old_topic", at=time.time() - 3600, **topic),
            guest_message("g_root", root="g_root"),
            guest_message("g_parent", parent="g_parent"),
            guest_message("g_quote", position=952, root="quoted_root", parent="quoted_root"),
            guest_message("g_topic", in_topic=True),
            guest_message("g_negative", position=-2),
            guest_message("g_topic_missing_root", position=-3, in_topic=True),
            guest_message("g_topic_self_root", position=-3, root="g_topic_self_root", in_topic=True),
            dict(guest_message("g_topic_id"), topic_id="g_topic_root"),
            guest_message("g_plain", text="hello"),
            guest_message("g_ai", text="/agent done\n\n" + AGENT_SUFFIX),
            guest_message("g_image", msg_type="IMAGE"),
        ]
        for m in cases:
            with self.subTest(mid=m["id"]):
                self.c._on_live(m)
        historical = guest_message("g_history", text="/agent fetched")
        self.c.on_message(historical)
        self.nothing_handed()
        self.assertIsNone(self.store.guest_request("g_history"))
        with self.assertRaises(RpcError):
            self.answer(reply_to="g_history")

    def test_allowlisted_dm_topic_mention_is_reported_without_context_and_answers_under_root(self):
        self.allow_chats(CHAT)
        self.c.on_message(message("topic_root", CHAT, 870, sender=ME, text="private owner topic context"))
        m = owner_mention("g_topic", OWNER_LABEL + " what is the conclusion?")
        m.update(position=-3, root="topic_root", parent="topic_root", in_topic=True)
        m["media"] = [{"kind": "image", "key": "synthetic-image"}]
        downloads = []
        self.backend.download = lambda *args: downloads.append(args) or ("image/png", b"png")
        self.c._on_live(m)
        got = self.handed()
        self.assertEqual(set(got), {"id", "text", "chat_id", "chat_kind", "owner", "guest"})
        self.assertEqual(got["text"], "what is the conclusion?")
        self.assertEqual(got["guest"], {"version": 1, "sender_id": GUEST, "chat_id": CHAT,
                                        "trigger": "mention", "request_id": "g_topic"})
        for key in ("thread", "topic", "topic_id", "root", "parent", "forward", "quote", "context",
                    "images", "files"):
            self.assertNotIn(key, got)
        self.assertEqual(downloads, [])
        self.answer(reply_to="g_topic", ref="topic_answer")
        sent = self.backend.sent_calls[-1]
        self.assertEqual(sent["chat"], CHAT)
        self.assertEqual(sent["root"], "topic_root")
        self.assertTrue(sent["reply_in_thread"])

    def test_non_allowlisted_topic_and_other_chat_topic_do_not_report(self):
        topic = {"position": -3, "root": "topic_root", "parent": "topic_root", "in_topic": True}
        self.c._on_live(guest_message("g_other_sender", sender=OTHER, **topic))
        self.allow_chats(OTHER_CHAT)
        self.c._on_live(guest_message("g_other_chat", **topic))
        self.nothing_handed()
        self.assertIsNone(self.store.guest_request("g_other_sender"))
        self.assertIsNone(self.store.guest_request("g_other_chat"))

    def test_historical_topic_never_reports_even_when_fresh(self):
        m = owner_mention("g_history_topic")
        m.update(position=-3, root="topic_root", parent="topic_root", in_topic=True)
        self.c.on_message(m)
        self.nothing_handed()
        self.assertIsNone(self.store.guest_request("g_history_topic"))

    def test_owner_message_and_self_chat_never_become_guest_requests(self):
        self.c._on_live(message("owner_agent", CHAT, 1, sender=ME, text="/agent owner still works"))
        owner = self.handed()
        self.assertNotIn("guest", owner)
        self.assertNotIn("owner", owner)
        self.hub.received.clear()
        self.hub.got.clear()
        self.c._own_chats[ME] = "c_me"
        self.c._on_live(guest_message("self_chat", chat="c_me"))
        self.nothing_handed()

    def test_hook_claimed_message_is_not_a_guest_request(self):
        self.store.claim_send(HOOK_KEY + "g1")
        self.c._on_live(guest_message())
        self.nothing_handed()

    def test_guest_answer_is_text_only_quoted_to_the_request_with_suffix(self):
        self.c._on_live(guest_message())
        self.handed()
        self.assertEqual(self.answer(), {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent_calls), 1)
        sent = self.backend.sent_calls[0]
        self.assertEqual(sent["chat"], CHAT)
        self.assertEqual(sent["text"], "answer\n\n" + self.c.suffix)
        self.assertEqual(sent["root"], "g1")
        self.assertFalse(sent["reply_in_thread"])
        self.assertEqual(sent["mentions"], [])
        self.assertEqual(self.backend.reactions, [])
        self.assertEqual(self.store.guest_request("g1")["claimed"], 1)

    def test_guest_answer_rejects_wrong_chat_request_kind_and_attachments(self):
        self.c._on_live(guest_message())
        self.handed()
        bad = [
            {"chat_id": OTHER_CHAT}, {"chat": OTHER_CHAT}, {"reply_to": "unknown"},
            {"kind": "note"}, {"kind": "push"}, {"kind": ""}, {"images": [{"mime": "image/png", "data": "eA=="}]},
            {"files": [{"name": "a.txt", "data": "eA=="}]}, {"mentions": [{"id": ME, "name": "OwnerExample"}]},
        ]
        for changes in bad:
            with self.subTest(changes=changes):
                with self.assertRaises(RpcError) as raised:
                    self.answer(ref="bad_" + str(len(self.backend.sent_calls)), **changes)
                self.assertEqual(raised.exception.code, "cannot_send")
        self.assertEqual(self.backend.sent_calls, [])
        self.assertEqual(self.store.guest_request("g1")["claimed"], 0)

    def test_a_guest_row_that_disagrees_with_the_kept_message_is_refused(self):
        self.c._on_live(guest_message())
        self.handed()
        with self.store._lock:
            self.store._db.execute("UPDATE guest_requests SET chat = ? WHERE id = 'g1'", (OTHER_CHAT,))
            self.store._db.commit()
        with self.assertRaises(RpcError) as raised:
            self.answer()
        self.assertEqual(raised.exception.code, "cannot_send")
        self.assertEqual(self.backend.sent_calls, [])

    def test_only_a_successful_handover_registers_an_answer_target(self):
        def fail_call(method, params):
            raise OSError("hub unavailable")

        self.hub.call = fail_call
        with mock.patch("larkx_persona.connector.AGENT_RETRY_SECONDS", [0, 0, 0]):
            self.c._hand_over_guest(guest_message(), {"id": "g1"})
        self.assertIsNone(self.store.guest_request("g1"))
        with self.assertRaises(RpcError):
            self.answer()

    def test_duplicate_ref_is_sent_once_and_survives_connector_restart(self):
        self.c._on_live(guest_message())
        self.handed()
        self.answer(ref="same")
        self.assertEqual(self.answer(ref="same"), {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent_calls), 1)

        # A new connector over the same database still recognizes the request and the consumed send ref.
        self.c.close()
        self.store = Store(self.db_path)
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._signed_in = True
        self.c._account_id = ME
        self.addCleanup(self.c.close)
        self.assertEqual(self.answer(ref="same"), {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent_calls), 1)
        self.answer(ref="second")
        self.assertEqual(len(self.backend.sent_calls), 2)

    def test_owner_answer_and_push_keep_their_existing_path(self):
        self.c._on_live(message("owner1", CHAT, 2, sender=ME, text="/agent owner"))
        self.handed()
        self.answer(ref="owner_answer", reply_to="owner1")
        self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])
        self.c.channel_send({"ref": "push1", "text": "private push", "kind": "push"})
        self.assertEqual(self.backend.sent_calls[-1]["chat"], "c_me")
        self.assertIsNone(self.backend.sent_calls[-1]["root"])

    def test_repeated_live_delivery_does_not_hand_over_twice(self):
        m = guest_message()
        self.c._on_live(m)
        self.handed()
        self.c._on_live(dict(m))
        time.sleep(0.1)
        self.assertEqual(len(self.hub.received), 1)


class GuestSettingsAndMigrationTest(unittest.TestCase):
    def test_initialize_reads_default_off_lists(self):
        got = {}

        class Recorder:
            def __init__(self, *args, **kwargs):
                got["connector"] = self

            def start(self):
                pass

        import larkx_persona.main as main
        real = main.Connector
        main.Connector = Recorder
        self.addCleanup(setattr, main, "Connector", real)
        for config, enabled, senders, chats in [
            ({}, False, frozenset(), frozenset()),
            ({"guest_dm_enabled": True, "guest_dm_allowed_senders": [GUEST, " "],
              "guest_dm_allowed_chats": [CHAT]}, True, frozenset((GUEST,)), frozenset((CHAT,))),
            ({"guest_dm_enabled": "yes", "guest_dm_allowed_senders": GUEST}, False, frozenset(), frozenset()),
            ({"guest_dm_allowed_senders": [GUEST] * 33}, False, frozenset(), frozenset()),
        ]:
            with self.subTest(config=config):
                with tempfile.TemporaryDirectory() as data_dir:
                    plugin = main.Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: None)
                    plugin.initialize({"protocol": main.PROTOCOL, "extension": {"data_dir": data_dir},
                                       "config": config})
                c = got["connector"]
                self.assertIs(c.guest_dm_enabled, enabled)
                self.assertEqual(c.guest_dm_allowed_senders, senders)
                self.assertEqual(c.guest_dm_allowed_chats, chats)

    def test_initialize_accepts_object_visitor_rules_without_parsing_them(self):
        # guest_dm_visitor_rules is consumed by the Hub (larkxdm.parseConfig decodes []visitorRule); the Python
        # connector does not read it. Initialization must therefore accept the shipped object-list shape (and any
        # earlier trial shape) without raising, while the settings it does own still apply.
        got = {}

        class Recorder:
            def __init__(self, *args, **kwargs):
                got["connector"] = self

            def start(self):
                pass

        import larkx_persona.main as main
        real = main.Connector
        main.Connector = Recorder
        self.addCleanup(setattr, main, "Connector", real)
        config = {
            "guest_dm_enabled": True,
            "guest_dm_allowed_senders": [GUEST],
            "guest_dm_visitor_rules": [
                {"sender_id": GUEST, "chat_id": "", "rules": "be brief"},
                {"sender_id": OTHER, "chat_id": CHAT, "rules": "answer in one line"},
            ],
        }
        with tempfile.TemporaryDirectory() as data_dir:
            plugin = main.Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: None)
            plugin.initialize({"protocol": main.PROTOCOL, "extension": {"data_dir": data_dir}, "config": config})
        c = got["connector"]
        self.assertTrue(c.guest_dm_enabled)
        self.assertEqual(c.guest_dm_allowed_senders, frozenset((GUEST,)))

    def test_old_database_gets_guest_request_table(self):
        with tempfile.TemporaryDirectory() as data_dir:
            path = os.path.join(data_dir, "old.db")
            db = sqlite3.connect(path)
            db.execute("CREATE TABLE sends (key TEXT PRIMARY KEY, result TEXT)")
            db.commit()
            db.close()
            store = Store(path)
            self.addCleanup(store.close)
            self.assertIsNone(store.guest_request("missing"))
            store.register_guest_request("g1", CHAT, GUEST, 12.0)
            row = store.guest_request("g1")
            self.assertEqual((row["id"], row["chat"], row["sender"], row["claimed"], row["created_at"]),
                             ("g1", CHAT, GUEST, 0, 12.0))


if __name__ == "__main__":
    unittest.main()
