"""Network-free owner outbound protocol regressions."""
import concurrent.futures
import json
import os
import sys
import tempfile
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "src"))
from larkx_persona.connector import Connector
from larkx_persona.main import Plugin
from larkx_persona.real import RealBackend, SendRejectedError
from larkx_persona.store import Store
from test_connector import Backend, Hub, message


class TransportTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.path = os.path.join(tmp.name, "state.db")
        self.backend = Backend()
        self.backend.outbound_chat = mock.Mock(return_value={"scope": "owner_dm", "name": "Example recipient"})
        self.backend.outbound_dm_matches = mock.Mock(return_value=True)
        self.backend.outbound_user_dm = mock.Mock(return_value="")
        self.backend.create_chat = mock.Mock(side_effect=AssertionError("must not create a chat"))
        self.backend.search = mock.Mock(side_effect=AssertionError("must not search"))
        self.c = self.make_connector()
        self.addCleanup(lambda: self.c.close())
        self.p = {"channel": "larkx", "target": "6001", "text": "Synthetic transport test"}

    def make_connector(self):
        c = Connector(self.backend, Store(self.path), Hub())
        c._signed_in, c._account_id = True, "owner_fixture"
        return c

    def request(self):
        opt = self.c.methods["outbound.prepare"](self.p)["options"][0]
        return dict(self.p, option_key=opt["option_key"], resolved_target="6001", request_key="example-request")

    def test_manifest_and_protocol_dispatch(self):
        with open(os.path.join(os.path.dirname(__file__), "..", "persona-extension.json")) as f:
            m = json.load(f)
        self.assertIn("outbound_send", m["contributes"]["connectors"][0]["capabilities"])
        plugin = Plugin(m, None)
        plugin.connector = self.c
        self.assertTrue(plugin.handle("connector.outbound.prepare", self.p)["supported"])
        self.assertEqual(plugin.handle("connector.outbound.send", self.request())["outcome"], "sent")

    def test_prepare_is_read_only_exact_owner_identity(self):
        changes = self.c.store._db.total_changes
        opt = self.c.outbound_prepare(self.p)["options"][0]
        self.assertEqual((opt["identity"], opt["chat_scope"], opt["resolved_target"]), ("user", "owner_dm", "6001"))
        self.assertEqual(self.c.store._db.total_changes, changes)
        self.assertEqual(self.backend.sent, [])
        self.backend.create_chat.assert_not_called()
        self.backend.search.assert_not_called()

    def test_group_reports_group_scope_for_hub_authorization(self):
        self.backend.outbound_chat.return_value = {"scope": "group"}
        self.assertEqual(self.c.outbound_prepare(self.p)["options"][0]["chat_scope"], "group")

    def test_unknown_destination_disabled_and_refused(self):
        req = self.request()
        for scope in ("unknown", "", "bot_dm", None):
            with self.subTest(scope=scope):
                self.backend.outbound_chat.return_value = {"scope": scope}
                self.assertTrue(self.c.outbound_prepare(self.p)["options"][0]["disabled"])
                self.assertEqual(self.c.outbound_send(req)["outcome"], "refused")
        self.assertEqual(self.backend.sent, [])

    def test_metadata_failure_does_not_leak_error(self):
        req = self.request()
        self.backend.outbound_chat.side_effect = RuntimeError("secret fixture detail")
        self.assertNotIn("secret", str(self.c.outbound_prepare(self.p)))
        result = self.c.outbound_send(req)
        self.assertEqual(result["outcome"], "unavailable")
        self.assertNotIn("secret", str(result))
        self.assertEqual(self.backend.sent, [])

    def test_signed_out_and_changed_account_refused(self):
        req = self.request()
        self.c._signed_in = False
        self.assertTrue(self.c.outbound_prepare(self.p)["options"][0]["disabled"])
        self.assertEqual(self.c.outbound_send(req)["outcome"], "refused")
        self.c._signed_in, self.c._account_id = True, "other_owner"
        self.assertEqual(self.c.outbound_send(req)["outcome"], "refused")
        self.assertEqual(self.backend.sent, [])

    def test_target_resolved_target_sender_and_scope_stay_bound(self):
        req = self.request()
        for update in ({"target": "6002"}, {"resolved_target": "6002"}, {"resolved_target": ""}, {"option_key": "bot:other"}):
            with self.subTest(update=update):
                self.assertEqual(self.c.outbound_send(dict(req, **update))["outcome"], "refused")
        self.backend.outbound_chat.return_value = {"scope": "group"}
        self.assertEqual(self.c.outbound_send(req)["outcome"], "refused")
        self.assertEqual(self.backend.sent, [])

    def test_unsupported_and_invalid_requests_refused(self):
        req = self.request()
        for update in ({"channel": "other"}, {"reply_to": "m1"}, {"reply_in_thread": True}, {"text": ""},
                       {"text": "x" * 4001}, {"text": "a\0b"}, {"request_key": ""}, {"target": " bad "},
                       {"mentions": [{"ref": "all", "name": "everyone"}]}):
            with self.subTest(update=str(update)[:80]):
                self.assertEqual(self.c.outbound_send(dict(req, **update))["outcome"], "refused")
        self.assertEqual(self.c.outbound_prepare(dict(self.p, channel="other")), {"supported": False})
        self.assertEqual(self.backend.sent, [])

    def test_numeric_mentions_convert_hub_canonical_text(self):
        self.p.update(text="Hello @Example", mentions=[{"ref": "7001", "name": "Example"}])
        req = self.request()
        req["text"] = 'Hello <at user_id="7001">Example</at>'
        self.assertEqual(self.c.outbound_send(req)["outcome"], "sent")
        self.assertEqual(self.backend.sent_calls[0]["text"], "Hello @Example")
        self.assertEqual(self.backend.sent_calls[0]["mentions"], [{"id": "7001", "name": "Example"}])

    def test_invalid_mention_binding_never_sent(self):
        req = self.request()
        for mentions, text in [([{"ref": "7001", "name": "Example"}], '<at user_id="7002">Example</at>'),
                               ([{"ref": "7001", "name": "Example"}], '<at user_id="7001">Other</at>'),
                               ([{"ref": "7001"}], "Hello"), ({"ref": "7001"}, "Hello")]:
            self.assertEqual(self.c.outbound_send(dict(req, mentions=mentions, text=text))["outcome"], "refused")
        self.assertEqual(self.backend.sent, [])

    def test_user_recipient_resolves_to_existing_dm_without_creating_chat(self):
        self.backend.outbound_chat.side_effect = lambda chat: {"scope": "unknown"} if chat == "6941" else {"scope": "owner_dm", "name": "Other account"}
        self.backend.outbound_user_dm = mock.Mock(return_value="7300")
        self.p["target"] = "6941"
        prep = self.c.outbound_prepare(self.p)
        opt = prep["options"][0]
        self.assertEqual(prep["canonical_target"], "7300")
        self.assertEqual((opt["resolved_target"], opt["chat_scope"]), ("7300", "owner_dm"))
        self.backend.outbound_user_dm.assert_called_once_with("6941")
        self.backend.create_chat.assert_not_called()
        req = dict(self.p, option_key=opt["option_key"], resolved_target="7300", request_key="user-dm")
        self.assertEqual(self.c.outbound_send(req)["outcome"], "sent")
        self.assertEqual(self.backend.sent_calls[0]["chat"], "7300")

    def test_user_recipient_rejects_dm_belonging_to_someone_else(self):
        self.backend.outbound_chat.side_effect = lambda chat: {"scope": "unknown"} if chat == "6941" else {"scope": "owner_dm"}
        self.backend.outbound_user_dm.return_value = "7300"
        self.backend.outbound_dm_matches.return_value = False
        self.p["target"] = "6941"
        prep = self.c.outbound_prepare(self.p)
        self.assertTrue(prep["options"][0]["disabled"])
        self.assertIn("exact recipient", prep["options"][0]["unavailable_reason"])
        req = dict(self.p, option_key="owner:unused", resolved_target="7300", request_key="user-wrong-dm")
        self.assertEqual(self.c.outbound_send(req)["outcome"], "refused")
        self.backend.outbound_dm_matches.assert_called_with("7300", "6941")
        self.assertEqual(self.backend.sent, [])

    def test_user_recipient_rejects_non_ascii_numeric_ids_without_user_lookup(self):
        self.backend.outbound_chat.side_effect = lambda chat: {"scope": "unknown"}
        self.p["target"] = "١٢٣"
        prep = self.c.outbound_prepare(self.p)
        self.assertTrue(prep["options"][0]["disabled"])
        self.backend.outbound_user_dm.assert_not_called()
        req = dict(self.p, option_key="owner:unused", resolved_target="١٢٣", request_key="user-unicode")
        self.assertEqual(self.c.outbound_send(req)["outcome"], "refused")
        self.assertEqual(self.backend.sent, [])

    def test_user_recipient_without_dm_or_with_changed_mapping_never_sends(self):
        self.backend.outbound_chat.side_effect = lambda chat: {"scope": "unknown"} if chat == "6941" else {"scope": "owner_dm"}
        self.backend.outbound_user_dm.return_value = ""
        self.p["target"] = "6941"
        self.assertTrue(self.c.outbound_prepare(self.p)["options"][0]["disabled"])
        self.backend.create_chat.assert_not_called()
        self.backend.outbound_user_dm.return_value = "7300"
        opt = self.c.outbound_prepare(self.p)["options"][0]
        req = dict(self.p, option_key=opt["option_key"], resolved_target="7300", request_key="user-dm-change")
        self.backend.outbound_user_dm.return_value = "7301"
        self.assertEqual(self.c.outbound_send(req)["outcome"], "refused")
        self.assertEqual(self.backend.sent, [])

    def test_user_recipient_cannot_resolve_to_group(self):
        self.backend.outbound_chat.side_effect = lambda chat: {"scope": "unknown"} if chat == "6941" else {"scope": "group"}
        self.backend.outbound_user_dm = mock.Mock(return_value="7300")
        self.p["target"] = "6941"
        prep = self.c.outbound_prepare(self.p)
        self.assertTrue(prep["options"][0]["disabled"])
        req = dict(self.p, option_key="owner:unused", resolved_target="7300", request_key="user-group")
        self.assertEqual(self.c.outbound_send(req)["outcome"], "refused")
        self.assertEqual(self.backend.sent, [])

    def test_retry_and_changed_payload_do_not_send_twice(self):
        req = self.request()
        self.assertEqual(self.c.outbound_send(req), {"outcome": "sent", "message_ref": "m_new"})
        self.assertEqual(self.c.outbound_send(req), {"outcome": "already_delivered", "message_ref": "m_new"})
        self.assertEqual(self.c.outbound_send(dict(req, text="Changed"))["outcome"], "refused")
        self.assertEqual(len(self.backend.sent), 1)

    def test_restart_keeps_deduplication(self):
        req = self.request()
        self.assertEqual(self.c.outbound_send(req)["outcome"], "sent")
        self.c.close()
        self.c = self.make_connector()
        self.assertEqual(self.c.outbound_send(req)["outcome"], "already_delivered")
        self.assertEqual(len(self.backend.sent), 1)

    def test_concurrent_retries_send_once(self):
        req = self.request()
        with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:
            results = list(pool.map(lambda _: self.c.outbound_send(req), range(16)))
        self.assertEqual(sum(r["outcome"] == "sent" for r in results), 1)
        self.assertEqual(sum(r["outcome"] == "already_delivered" for r in results), 15)
        self.assertEqual(len(self.backend.sent), 1)

    def test_independent_connections_share_the_persistent_claim(self):
        req = self.request()
        other = self.make_connector()
        self.addCleanup(other.close)
        original = self.backend.send
        def delayed(*args, **kwargs):
            time.sleep(0.05)
            return original(*args, **kwargs)
        with mock.patch.object(self.backend, "send", side_effect=delayed):
            with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
                results = list(pool.map(lambda c: c.outbound_send(req), [self.c, other]))
        self.assertEqual(sum(r["outcome"] == "sent" for r in results), 1)
        self.assertTrue(all(r["outcome"] in ("sent", "unknown", "already_delivered") for r in results))
        self.assertEqual(len(self.backend.sent), 1)

    def test_real_backend_protocol_path_uses_read_only_metadata_then_one_send(self):
        backend = RealBackend("", "", "test")
        backend._client = mock.Mock()
        backend._client.is_thread_chat.return_value = False
        backend._client.get_chat_info.return_value = {"id": "6001", "type": "P2P", "name": "Example"}
        backend._client.send_msg.return_value = "remote_fixture_message"
        self.c.backend = backend
        req = self.request()
        backend._client.send_msg.assert_not_called()
        self.assertEqual(self.c.outbound_send(req), {"outcome": "sent", "message_ref": "remote_fixture_message"})
        self.assertEqual(self.c.outbound_send(req)["outcome"], "already_delivered")
        backend._client.send_msg.assert_called_once_with(self.p["text"], "6001", root_id=None)
        backend._client.create_chat.assert_not_called()

    def test_explicit_send_rejection_returns_refused_and_releases_claim(self):
        req = self.request()
        self.backend.send_error = SendRejectedError(code=230001, message="topic required")
        res = self.c.outbound_send(req)
        self.assertEqual(res["outcome"], "refused")
        self.assertIn("code=230001", res["reason"])
        self.assertIn("topic required", res["reason"])
        self.backend.send_error = None
        self.assertEqual(self.c.outbound_send(req), {"outcome": "sent", "message_ref": "m_new"})
        self.assertEqual(len(self.backend.sent), 1)

    def test_unknown_survives_restart_without_resend(self):
        req = self.request()
        self.backend.send_error = TimeoutError("simulated response loss")
        with mock.patch.object(self.backend, "send", wraps=self.backend.send) as send:
            self.assertEqual(self.c.outbound_send(req)["outcome"], "unknown")
            self.c.close()
            self.c = self.make_connector()
            self.assertEqual(self.c.outbound_send(req)["outcome"], "unknown")
            self.assertEqual(send.call_count, 1)

    def test_missing_delivery_reference_is_unknown(self):
        self.backend.send_result = None
        req = self.request()
        self.assertEqual(self.c.outbound_send(req)["outcome"], "unknown")
        self.assertEqual(self.c.outbound_send(req)["outcome"], "unknown")
        self.assertEqual(len(self.backend.sent), 1)

    def test_existing_thread_page_reads_new_message_in_exact_chat(self):
        self.c.on_message(message("old_fixture", "6001", 1, text="Earlier", at=time.time() - 600))
        self.c.on_message(message("new_fixture", "6001", 2, text="New reply", at=time.time()))
        self.c.on_message(message("other_fixture", "6002", 1, text="Other conversation"))
        page = self.c.methods["thread.page"]({"thread": "6001", "limit": 1})
        self.assertEqual((page["chat"]["id"], page["chat"]["kind"]), ("6001", "dm"))
        self.assertEqual([m["id"] for m in page["messages"]], ["new_fixture"])
        self.assertEqual(self.backend.sent, [])


class RealDestinationProofTest(unittest.TestCase):
    def test_only_exact_verified_metadata_classifies_destination(self):
        backend = RealBackend("", "", "test")
        backend._client = mock.Mock()
        for info, expected in [({"id": "6001", "type": 1}, "owner_dm"), ({"id": "6001", "type": "P2P"}, "owner_dm"),
                               ({"id": "6001", "type": 2}, "group"), ({"id": "6001", "type": 3}, "group"),
                               ({"id": "6001", "type": True}, "unknown"), ({"id": "6001", "type": 99}, "unknown"),
                               ({"id": "6002", "type": 1}, "unknown"), ({"type": 1}, "unknown"), (None, "unknown")]:
            with self.subTest(info=info):
                backend._client.get_chat_info.return_value = info
                self.assertEqual(backend.outbound_chat("6001")["scope"], expected)
        backend._client.create_chat.assert_not_called()

    def test_user_dm_lookup_uses_read_only_chatter_chat_map(self):
        backend = RealBackend("", "", "test")
        backend._client = mock.Mock()
        backend._client.api.return_value = {"chatterChatMap": {"6941": "7300"}}
        self.assertEqual(backend.outbound_user_dm("6941"), "7300")
        backend._client.api.assert_called_once_with("chats.CheckP2PChatsExistByUserRequest", {"chatterIds": ["6941"]})
        for response in ({}, {"chatterChatMap": {}}, {"chatterChatMap": {"6941": ""}}, {"chatterChatMap": {"6941": "oc_group"}}):
            backend._client.api.return_value = response
            self.assertEqual(backend.outbound_user_dm("6941"), "")
        for invalid in ("", "0", "-1", "abc", True, "²", "١٢٣", "１２３"):
            self.assertEqual(backend.outbound_user_dm(invalid), "")
        backend._client.api.reset_mock()
        backend.outbound_user_dm("²")
        backend._client.api.assert_not_called()

    def test_resolved_dm_requires_exact_owner_and_recipient_membership(self):
        backend = RealBackend("", "", "test")
        backend._auth = mock.Mock(user_id="7000")
        backend._client = mock.Mock()
        responses = {
            "7300": {"chatters": {"7000": {"id": "7000"}, "6941": {"id": "6941"}}, "nextCursor": 0},
            "self": {"chatters": {"7000": {"id": "7000"}}, "nextCursor": 0},
            "other": {"chatters": {"7000": {"id": "7000"}, "6942": {"id": "6942"}}, "nextCursor": 0},
            "third": {"chatters": {"7000": {"id": "7000"}, "6941": {"id": "6941"}, "6942": {"id": "6942"}}, "nextCursor": 0},
            "missing_owner": {"chatters": {"6941": {"id": "6941"}}, "nextCursor": 0},
            "empty": {"chatters": {}, "nextCursor": 0},
            "paged": {"chatters": {"7000": {"id": "7000"}, "6941": {"id": "6941"}}, "nextCursor": 100},
        }
        backend._client.api.side_effect = lambda method, params: responses[params["chatId"]]
        self.assertTrue(backend.outbound_dm_matches("7300", "6941"))
        self.assertTrue(backend.outbound_dm_matches("self", "7000"))
        for chat, user in [("other", "6941"), ("third", "6941"), ("missing_owner", "6941"),
                            ("empty", "6941"), ("7300", "6942"), ("paged", "6941")]:
            with self.subTest(chat=chat, user=user):
                self.assertFalse(backend.outbound_dm_matches(chat, user))
        backend._client.api.side_effect = RuntimeError("metadata unavailable")
        self.assertFalse(backend.outbound_dm_matches("7300", "6941"))
