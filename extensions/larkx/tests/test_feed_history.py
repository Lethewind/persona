"""Unit tests for feed sync, history import, history anchors, inbox settle, snapshot, recall, and context/search tools."""
import json
import os
import sys
import tempfile
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "src"))

from larkx_persona import feed
from larkx_persona.connector import Connector
from larkx_persona.fixture import FixtureBackend, ME, _message
from larkx_persona.real import HistoryUnreadableError, RateLimitedError, RealBackend
from larkx_persona.store import Store
from larkx_persona.wire import RpcError


class _FakeHub:
    def __init__(self):
        self.events = []
        self.calls = []

    def event(self, name, params):
        self.events.append((name, params))

    def call(self, method, params):
        self.calls.append((method, params))
        return {}

    def log(self, line):
        pass


class FeedHelpersTest(unittest.TestCase):
    def test_classify_chat_covers_all_persona_kinds(self):
        self.assertEqual(feed.classify_chat({"type": 1}), ("dm", False, False))
        self.assertEqual(feed.classify_chat({"type": 2}), ("group", False, False))
        self.assertEqual(feed.classify_chat({"type": 3}), ("group", False, True))
        self.assertEqual(feed.classify_chat({"type": 2, "chatMode": 2}), ("group", False, True))
        self.assertEqual(feed.classify_chat({"type": 1, "isP2pAi": True}), ("bot", True, False))
        self.assertEqual(feed.classify_chat({"type": 1}, {"type": 6}), ("bot", True, False))
        self.assertEqual(feed.classify_chat({"type": 1}, {"type": 10}), ("official", False, False))
        self.assertEqual(feed.classify_chat({"type": 1, "isCustomerService": True}), ("official", False, False))
        self.assertEqual(feed.classify_chat({}), ("group", False, False))

    def test_unread_count_reconciles_positions_and_badges(self):
        self.assertEqual(feed.unread_count({"lastMessagePosition": 10, "readPosition": 10, "newMessageCount": 5}), 0)
        self.assertEqual(feed.unread_count({
            "lastMessagePosition": 12, "readPosition": 8,
            "lastMessagePositionBadgeCount": 10, "readPositionBadgeCount": 7,
        }), 3)
        self.assertEqual(feed.unread_count({"lastMessagePosition": 12, "readPosition": 8, "newMessageCount": 2}), 2)
        self.assertEqual(feed.unread_count({"lastMessagePosition": 12, "readPosition": 9}), 3)

    def test_parse_feed_cards_response_filters_non_chat_and_detects_box(self):
        resp = {
            "cards": [
                {"id": "100", "type": 1, "feedType": 1, "status": 1, "updateTimeMs": 1700000000000},
                {"id": "200", "type": 5, "feedType": 1, "status": 1},  # BOX
                {"id": "300", "type": 3, "feedType": 1, "status": 1},  # DOC (skipped)
                {"id": "400", "type": 1, "feedType": 1, "status": 1, "isHide": True},  # hidden (skipped)
                {"id": "500", "type": 1, "feedType": 2, "status": 1, "parentCardId": 200},
            ],
            "chats": {
                "100": {"id": "100", "name": "Direct Peer", "type": 1, "isRemind": True,
                        "lastMessagePosition": 8, "readPosition": 6, "newMessageCount": 2},
                "500": {"id": "500", "name": "Quiet Group", "type": 2, "isRemind": False,
                        "lastMessagePosition": 20, "readPosition": 20},
            },
            "nextCursor": 999,
        }
        items, box_id, next_cursor, _ = feed.parse_feed_cards_response(resp)
        self.assertEqual(box_id, "200")
        self.assertEqual(next_cursor, 999)
        by_id = {x["id"]: x for x in items}
        self.assertEqual(set(by_id), {"100", "500"})
        self.assertEqual((by_id["100"]["kind"], by_id["100"]["unread"], by_id["100"]["done"]), ("dm", 2, False))
        self.assertEqual((by_id["500"]["kind"], by_id["500"]["mute"], by_id["500"]["collapsed"], by_id["500"]["done"]),
                         ("group", "muted", True, True))

    def test_universal_search_request_and_response_cursor_roundtrip(self):
        req = feed.build_message_search_request(
            "deploy", chat="c1", sender="u1", at_user="u2", since=100, until=200, limit=15)
        h = req["header"]
        self.assertEqual(h["query"], "deploy")
        self.assertEqual(h["pageSize"], 15)
        self.assertEqual(h["searchContext"]["tagName"], "SEARCH_MESSAGES")
        mf = h["searchContext"]["entityItems"][0]["filter"]["messageFilter"]
        self.assertEqual(mf["chatIds"], ["c1"])
        self.assertEqual(mf["creatorIds"], ["u1"])
        self.assertEqual(mf["includeAtUserIds"], ["u2"])
        self.assertEqual(mf["timeRange"], {"startTime": 100, "endTime": 200})

        parsed = feed.parse_message_search_response({
            "header": {
                "hasMore": True,
                "paginationToken": "tok_next",
                "storageInfo": {"isNeedColdData": True, "timeSize": 1, "timeUnit": "YEAR", "hasMoreInfo": "HAS_MORE"},
            },
            "results": [
                {
                    "id": "m1", "type": 5,
                    "titleHighlighted": "<em>Alice</em>",
                    "summaryHighlighted": "please <em>deploy</em> now",
                    "resultMeta": {"messageMeta": {"id": "m1", "chatId": "c1", "position": 42, "fromId": "u1", "createTime": 1700000100}},
                },
                {
                    "id": "m_other", "type": 5,
                    "resultMeta": {"messageMeta": {"id": "m_other", "chatId": "c_other", "position": 1}},
                },
            ],
        }, h, chat="c1")
        self.assertTrue(parsed["more"])
        self.assertEqual(len(parsed["hits"]), 1)
        self.assertEqual(parsed["hits"][0]["text"], "please deploy now")
        self.assertEqual(parsed["hits"][0]["sender_name"], "Alice")
        self.assertTrue(parsed["next"].startswith("us1."))

        req2 = feed.build_message_search_request("deploy", chat="c1", cursor=parsed["next"])
        self.assertEqual(req2["header"]["searchSession"], h["searchSession"])
        self.assertEqual(req2["header"]["sessionSeqId"], h["sessionSeqId"] + 1)
        self.assertEqual(req2["header"]["paginationToken"], "tok_next")
        self.assertEqual(req2["header"]["storageInfo"]["isNeedColdData"], True)

    def test_classify_recall_error(self):
        self.assertEqual(feed.classify_recall_error(RuntimeError("already recalled"))[0], "already_recalled")
        self.assertEqual(feed.classify_recall_error(RuntimeError("exceeded 24h time limit"))[0], "not_recallable")
        self.assertEqual(feed.classify_recall_error(RuntimeError("HTTP 403 permission denied"))[0], "refused")
        self.assertEqual(feed.classify_recall_error(RuntimeError("401 unauthorized"))[0], "unavailable")
        self.assertEqual(feed.classify_recall_error(TimeoutError("request timed out"))[0], "unknown")

    def test_doc_search_read_state_and_thread_summary_parsers(self):
        self.assertEqual(feed.extract_feishu_doc_token("https://example.feishu.cn/docx/AbCdEf123456"), ("docx", "AbCdEf123456"))
        self.assertEqual(feed.extract_feishu_doc_token("https://example.larksuite.com/wiki/WikTok9988"), ("wiki", "WikTok9988"))
        self.assertEqual(feed.extract_feishu_doc_token("https://example.com/other"), ("", ""))

        req = feed.build_doc_search_request("roadmap", owner="u1", chat="c1", only_title=True, limit=10)
        self.assertEqual(req["header"]["searchContext"]["tagName"], "SEARCH_DOC")
        parsed = feed.parse_doc_search_response({
            "header": {"hasMore": False},
            "results": [
                {"id": "d1", "type": 7, "titleHighlighted": "<em>Roadmap</em>", "summaryHighlighted": "Q4",
                 "resultMeta": {"docMeta": {"token": "dox123", "type": 8, "url": "https://example.feishu.cn/docx/dox123",
                                            "ownerId": "u1", "ownerName": "Alice", "updateTime": 1700000000}}},
                {"id": "w1", "type": 8, "titleHighlighted": "Team Wiki",
                 "resultMeta": {"wikiMeta": {"wikiToken": "wik456", "url": "https://example.feishu.cn/wiki/wik456",
                                             "spaceName": "Engineering", "lastOpenTime": 1700000100}}},
            ],
        }, req["header"])
        self.assertEqual([h["token"] for h in parsed["hits"]], ["dox123", "wik456"])
        self.assertEqual(parsed["hits"][0]["doc_type"], "docx")
        self.assertEqual(parsed["hits"][1]["space_name"], "Engineering")

        rs = feed.parse_read_state_response({
            "readStates": {"m1": {"readCount": 2, "unreadCount": 1, "readUserIds": ["u1", "u2"], "unreadUserIds": ["u3"]}},
        }, "m1")
        self.assertEqual((rs["read_count"], rs["unread_count"]), (2, 1))
        self.assertEqual(rs["read_user_ids"], ["u1", "u2"])

        ts = feed.parse_thread_summary_response({
            "threads": {"t1": {"id": "t1", "channelId": "c1", "rootMessageId": "m1", "lastMessagePosition": 5, "replyCount": 4}},
            "rootMessages": {"m1": {"id": "m1"}},
            "lastReplyMessages": {"m5": {"id": "m5"}},
        }, "t1")
        self.assertEqual((ts["thread_id"], ts["last_position"], ts["reply_count"]), ("t1", 5, 4))
        self.assertEqual({m["id"] for m in ts["raw_messages"]}, {"m1", "m5"})


class ConnectorHistorySettleSnapshotRecallTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.backend = FixtureBackend()
        self.store = Store(os.path.join(self.tmp.name, "larkx.db"))
        self.hub = _FakeHub()
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._signed_in = True
        self.c._link_up = True
        self.c._account = "示例账号"
        self.c._account_id = ME
        for m in self.backend._messages():
            self.c.on_message(m)

    def tearDown(self):
        self.c.close()
        self.store.close()
        self.tmp.cleanup()

    def test_catch_up_syncs_feed_and_pulls_initial_unread_without_firing_agent(self):
        fresh_tmp = tempfile.TemporaryDirectory()
        self.addCleanup(fresh_tmp.cleanup)
        hub = _FakeHub()
        store = Store(os.path.join(fresh_tmp.name, "larkx.db"))
        self.addCleanup(store.close)
        b = FixtureBackend()
        c = Connector(b, store, hub)
        self.addCleanup(c.close)
        c._signed_in = True
        c._link_up = True
        c._account = "示例账号"
        c._account_id = ME

        self.assertEqual(c.store.all_chats(), [])
        c.catch_up()

        chats = {r["id"]: r for r in c.store.all_chats()}
        self.assertIn("c_dm", chats)
        self.assertIn("c_group", chats)
        self.assertEqual(chats["c_dm"]["unread"], 2)
        self.assertEqual(chats["c_group"]["mute"], "normal")
        # Initial unread messages for c_dm and c_group are present immediately in inbox.
        things = {t["thread"]: t for t in c.inbox_collect({})["things"]}
        self.assertIn("c_dm", things)
        self.assertEqual(things["c_dm"]["kind"], "dm")
        self.assertIn("c_group", things)
        self.assertEqual(things["c_group"]["kind"], "mention")
        # Backfilled unread messages never trigger /agent or guest_dm channel calls.
        self.assertEqual([m for m, _ in hub.calls if m.startswith("channel.")], [])

    def test_history_chats_and_archive_history_pagination_and_signals(self):
        hc = self.c.history_chats({})
        by_id = {x["id"]: x for x in hc["chats"]}
        self.assertEqual(set(by_id), {"c_dm", "c_group", "c_noisy", "c_done"})
        self.assertEqual(by_id["c_dm"]["kind"], "dm")
        self.assertEqual(by_id["c_dm"]["estimate"], 4)
        self.assertTrue(by_id["c_noisy"]["muted"])
        self.assertTrue(by_id["c_noisy"]["collapsed"])
        self.assertTrue(by_id["c_done"]["done"])

        # Newest page of c_group (positions 1..7) with limit 3 -> [5,6,7], older="5", more=True
        p1 = self.c.archive_history({"chat": "c_group", "limit": 3})
        self.assertTrue(p1["more"])
        self.assertEqual(p1["older"], "5")
        self.assertEqual([m["id"] for m in p1["messages"]], ["m5"])
        self.assertTrue(p1["messages"][0]["mentioned"])
        self.assertEqual(p1["messages"][0]["sender_type"], "user")

        # Next page before="5" -> [2,3,4], older="2", more=True
        p2 = self.c.archive_history({"chat": "c_group", "before": p1["older"], "limit": 3})
        self.assertTrue(p2["more"])
        self.assertEqual(p2["older"], "2")
        self.assertEqual([m["id"] for m in p2["messages"]], ["m_g2", "m_g3"])
        self.assertTrue(p2["messages"][0]["mine"])

        # Final page before="2" -> [1], more=False and NO older cursor
        p3 = self.c.archive_history({"chat": "c_group", "before": p2["older"], "limit": 3})
        self.assertFalse(p3["more"])
        self.assertNotIn("older", p3)
        self.assertEqual([m["id"] for m in p3["messages"]], ["m_g1"])

        # Forward page with after="1"
        pf = self.c.archive_history({"chat": "c_group", "after": "1", "limit": 2})
        self.assertTrue(pf["more"])
        self.assertEqual(pf["newer"], "3")
        self.assertEqual([m["id"] for m in pf["messages"]], ["m_g2", "m_g3"])

        # Around page with around="2"
        pa = self.c.archive_history({"chat": "c_group", "around": "2", "limit": 2})
        self.assertEqual([m["id"] for m in pa["messages"]], ["m_g1", "m_g2", "m_g3"])
        self.assertFalse(pa["more"])

        # @all signal is reported separately from mentioned
        pn = self.c.archive_history({"chat": "c_noisy", "before": "3", "limit": 5})
        self.assertEqual([m["id"] for m in pn["messages"]], ["m_n1"])
        self.assertTrue(pn["messages"][0]["mentioned_all"])
        self.assertNotIn("mentioned", pn["messages"][0])

    def test_archive_history_unreadable_and_pace(self):
        self.backend.chat_read_states = lambda ids: {cid: {"id": cid, "unreadable": True} for cid in ids}
        self.assertEqual(self.c.archive_history({"chat": "c_gone"}), {"unreadable": True})

        def raise_429(*_, **__):
            raise RateLimitedError("slow down", 12000)
        self.backend.chat_read_states = raise_429
        paced = self.c.archive_history({"chat": "c_dm"})
        self.assertEqual(paced["pace"]["retry_after_ms"], 12000)

        self.c._signed_in = False
        stopped = self.c.archive_history({"chat": "c_dm"})
        self.assertTrue(stopped["pace"]["stop"])
        self.assertTrue(stopped["pace"]["reason"])

    def test_history_anchors_remote_two_phase_and_local_fallback(self):
        a1 = self.c.history_anchors({})
        self.assertTrue(a1["more"])
        self.assertEqual(a1["next"], "mention:")
        self.assertTrue(all(x.get("mine") for x in a1["anchors"]))
        self.assertTrue(any(x["chat"] == "c_dm" and x["position"] == "2" for x in a1["anchors"]))

        a2 = self.c.history_anchors({"cursor": a1["next"]})
        self.assertFalse(a2["more"])
        self.assertNotIn("next", a2)
        self.assertTrue(all(x.get("mention") for x in a2["anchors"]))
        self.assertTrue(any(x["chat"] == "c_group" and x["position"] == "7" for x in a2["anchors"]))

        # Local fallback when search_messages is absent
        self.backend.search_messages = None
        l1 = self.c.history_anchors({})
        self.assertTrue(l1["more"])
        self.assertEqual(l1["next"], "local:mention:0")
        l2 = self.c.history_anchors({"cursor": l1["next"]})
        self.assertFalse(l2["more"])
        self.assertTrue(any(x["chat"] == "c_group" for x in l2["anchors"]))

    def test_inbox_settle_reconciles_read_replied_muted_and_gone(self):
        # Populate feed states via history_chats
        self.c.history_chats({})
        # Make c_dm read in Feishu, c_gone unreadable, c_group still unread
        orig = self.backend.chat_read_states
        def custom_states(ids):
            res = orig(ids)
            res["c_dm"] = dict(res["c_dm"], unread=0, read_position=4, last_position=4)
            res["c_gone"] = {"id": "c_gone", "unreadable": True}
            return res
        self.backend.chat_read_states = custom_states

        out = self.c.inbox_settle({"threads": ["c_dm", "c_group", "c_noisy", "c_done", "c_gone"]})
        settled = out["settled"]
        self.assertEqual(settled["c_dm"], "read")
        self.assertEqual(settled["c_done"], "replied")
        self.assertEqual(settled["c_noisy"], "muted")
        self.assertEqual(settled["c_gone"], "gone")
        self.assertNotIn("c_group", settled)

    def test_snapshot_get_lists_unread_at_me_and_other(self):
        self.c.history_chats({})
        snap = self.c.snapshot_get({})
        at_me_names = {x["name"]: x for x in snap["chats"]["at_me"]}
        self.assertIn("示例联系人", at_me_names)
        self.assertEqual(at_me_names["示例联系人"]["unread"], 2)
        self.assertEqual(at_me_names["示例联系人"]["preview"], "在吗")
        self.assertIn("示例群", at_me_names)
        # c_noisy is muted, so it does not pollute other
        self.assertEqual(snap["chats"]["other"], [])

    def test_recall_can_and_do_with_idempotency_and_errors(self):
        self.assertEqual(self.c.recall_can({"action": "larkx_send", "age_seconds": 60}), {"can": True})
        self.assertEqual(self.c.recall_can({"action": "larkx_send", "age_seconds": 90000}), {"can": False})
        self.assertEqual(self.c.recall_can({"action": "larkx_react", "age_seconds": 10}), {"can": False})

        r1 = self.c.recall_do({"request_id": "rec_1", "action": "larkx_send", "message_ref": "m2"})
        self.assertEqual(r1, {"status": "done"})
        self.assertEqual(self.backend.recalled, ["m2"])
        self.assertTrue(self.c.store.message("m2")["recalled"])

        # Same request_id replays without calling backend twice
        r2 = self.c.recall_do({"request_id": "rec_1", "action": "larkx_send", "message_ref": "m2"})
        self.assertEqual(r2, {"status": "done"})
        self.assertEqual(self.backend.recalled, ["m2"])

        # Error mapping + retryable non-success
        self.backend.recall_message = mock.Mock(side_effect=RuntimeError("exceeded 24h time limit"))
        r3 = self.c.recall_do({"request_id": "rec_2", "action": "larkx_send", "message_ref": "m1"})
        self.assertEqual(r3["status"], "not_recallable")
        self.assertTrue(r3["error"])

    def test_tools_search_messages_context_and_unread_chats(self):
        self.c.history_chats({})
        chats_text = self.c.tools_call({"name": "larkx_chats", "args": {"unread_only": True}})["text"]
        self.assertIn("c_dm", chats_text)
        self.assertNotIn("c_done", chats_text)

        search_json = json.loads(
            self.c.tools_call({"name": "larkx_search_messages", "args": {"at_me": True}})["text"])
        self.assertEqual(search_json["source"], "feishu")
        self.assertEqual(search_json["hits"][0]["id"], "m5")

        # Fallback to local cache when remote search fails
        self.backend.search_messages = mock.Mock(side_effect=RuntimeError("network down"))
        local_json = json.loads(
            self.c.tools_call({"name": "larkx_search_messages", "args": {"query": "在吗"}})["text"])
        self.assertEqual(local_json["source"], "local")
        self.assertEqual(local_json["hits"][0]["id"], "m4")

        # Context tool backfills missing positions around anchor
        ctx_text = self.c.tools_call({
            "name": "larkx_context",
            "args": {"chat": "c_group", "position": 2, "before": 1, "after": 1},
        })["text"]
        self.assertIn("项目启动", ctx_text)
        self.assertIn(">>> ", ctx_text)
        self.assertIn("好的，我来跟进", ctx_text)
        self.assertIn("收到", ctx_text)

    def test_larkx_messages_backfills_known_feed_chat_on_demand_and_inbox_respects_read_state(self):
        from larkx_persona import messaging
        fresh_tmp = tempfile.TemporaryDirectory()
        self.addCleanup(fresh_tmp.cleanup)
        store = Store(os.path.join(fresh_tmp.name, "larkx.db"))
        self.addCleanup(store.close)
        b = FixtureBackend()
        c = Connector(b, store, _FakeHub())
        self.addCleanup(c.close)
        c._signed_in = True
        c._link_up = True
        c._account = "示例账号"
        c._account_id = ME

        # Seed chat metadata from feed without pulling messages yet
        store.upsert_feed_chat({
            "id": "c_group", "name": "示例群", "kind": "group", "mute": "normal",
            "unread": 1, "read_position": 6, "last_position": 7, "last_at": time.time(),
        }, time.time())
        text = c.tools_call({"name": "larkx_messages", "args": {"chat": "c_group", "limit": 5}})["text"]
        self.assertIn("周五开会", text)

        # messaging.conversations exposes real unread counts
        convs = {x["id"]: x for x in messaging.conversations(c, {})["conversations"]}
        self.assertEqual(convs["c_group"]["unread"], 1)

        # Once a live message arrives and is read in Feishu, inbox_collect marks it done="read"
        c.on_message(_message("m_live_8", "c_group", "group", 8, "u_b", "@示例账号 请看一下", at_me=True))
        store.record_incoming_unread("c_group", 8)
        self.assertEqual(c.inbox_collect({})["things"][0]["kind"], "mention")
        self.assertNotIn("done", c.inbox_collect({})["things"][0])

        store.mark_chat_read("c_group", 8)
        things = {t["thread"]: t for t in c.inbox_collect({})["things"]}
        self.assertEqual(things["c_group"]["done"], "read")
        convs2 = {x["id"]: x for x in messaging.conversations(c, {})["conversations"]}
        self.assertEqual(convs2["c_group"]["unread"], 0)

    def test_archive_changes_emits_rich_chat_and_message_signals(self):
        self.c.history_chats({})
        changes = self.c.archive_changes({})
        batches = {b["chat"]["id"]: b for b in changes["batches"]}
        self.assertTrue(batches["c_noisy"]["chat"]["muted"])
        self.assertTrue(batches["c_noisy"]["chat"]["collapsed"])
        self.assertTrue(batches["c_done"]["chat"]["done"])
        m5 = next(m for m in batches["c_group"]["messages"] if m["id"] == "m5")
        self.assertTrue(m5["mentioned"])
        self.assertEqual(m5["sender_type"], "user")

    def test_privacy_exclusions_block_inbox_snapshot_archive_history_and_anchors(self):
        self.c.history_chats({})
        self.c.inbox_exclude_chats = frozenset(["c_group"])
        self.c.inbox_exclude_direct_chats = True

        # Excluded from inbox_collect
        threads = {t["thread"] for t in self.c.inbox_collect({})["things"]}
        self.assertNotIn("c_dm", threads)
        self.assertNotIn("c_group", threads)
        # Settled as excluded by inbox_settle
        settled = self.c.inbox_settle({"threads": ["c_dm", "c_group"]})["settled"]
        self.assertEqual(settled["c_dm"], "excluded")
        self.assertEqual(settled["c_group"], "excluded")
        # Excluded from snapshot_get
        snap = self.c.snapshot_get({})
        self.assertEqual(snap["chats"]["at_me"], [])
        # Excluded from archive_changes, history_chats, archive_history, history_anchors
        batch_ids = {b["chat"]["id"] for b in self.c.archive_changes({})["batches"]}
        self.assertNotIn("c_dm", batch_ids)
        self.assertNotIn("c_group", batch_ids)
        hc_ids = {c["id"] for c in self.c.history_chats({})["chats"]}
        self.assertNotIn("c_dm", hc_ids)
        self.assertNotIn("c_group", hc_ids)
        self.assertEqual(self.c.archive_history({"chat": "c_group"}), {"unreadable": True})
        self.assertEqual(self.c.archive_history({"chat": "c_dm"}), {"unreadable": True})
        anchors = self.c.history_anchors({"chat": "c_group", "fill": "local"})
        self.assertEqual(anchors, {"anchors": [], "more": False, "fill": "local"})

    def test_history_local_anchors_uses_zero_remote_calls_and_echoes_fill_local(self):
        self.backend.search_messages = mock.Mock(side_effect=AssertionError("must not call remote search on fill=local"))
        a1 = self.c.history_anchors({"fill": "local"})
        self.assertEqual(a1.get("fill"), "local")
        self.assertTrue(a1["more"])
        self.assertTrue(all(x.get("mine") for x in a1["anchors"]))
        a2 = self.c.history_anchors({"fill": "local", "cursor": a1["next"]})
        self.assertEqual(a2.get("fill"), "local")
        self.assertFalse(a2["more"])
        self.assertTrue(any(x.get("mention") and x["chat"] == "c_group" for x in a2["anchors"]))

    def test_bot_inbox_kind_and_opt_in_auto_react(self):
        # Bot chat produces kind="bot" with fallback rule_tier="fyi"
        self.store.upsert_feed_chat({
            "id": "c_bot", "name": "CI Bot", "kind": "bot", "bot": True, "mute": "normal",
            "unread": 1, "last_position": 1, "last_at": time.time(),
        }, time.time())
        self.c.on_message(_message("m_bot_1", "c_bot", "dm", 1, "u_bot", "build passed", sender_type="bot"))
        things = {t["thread"]: t for t in self.c.inbox_collect({})["things"]}
        self.assertEqual(things["c_bot"]["kind"], "bot")
        self.assertEqual(things["c_bot"]["extra"]["rule_tier"], "fyi")

        # Auto-react fires once on fresh incoming DM, never on bot or excluded chat
        self.c.auto_react_enabled = True
        self.c.auto_react_emoji = "THUMBSUP"
        fresh_dm = _message("m_fresh_dm", "c_dm", "dm", 5, "u_a", "请确认")
        fresh_dm["at"] = time.time()
        self.c._on_live(fresh_dm)
        self.assertIn(("+", "m_fresh_dm", "THUMBSUP"), self.backend.reactions)
        # Bot messages never get auto-reacted
        fresh_bot = _message("m_fresh_bot", "c_bot", "dm", 2, "u_bot", "alert", sender_type="bot")
        fresh_bot["at"] = time.time()
        self.c._on_live(fresh_bot)
        self.assertNotIn(("+", "m_fresh_bot", "THUMBSUP"), self.backend.reactions)

    def test_docs_items_thread_read_state_and_edit_action(self):
        # items.list & items.doc_title
        items = self.c.items_list({})["items"]
        self.assertEqual([i["id"] for i in items], ["doxcnExample1", "wikcnExample2"])
        self.assertEqual(items[0]["canonical_key"], "feishu_doc:doxcnExample1")
        self.assertEqual(items[0]["signals"], ["authored", "viewed"])
        self.assertEqual(self.c.items_doc_title({"url": "https://example.feishu.cn/docx/doxcnExample1"}),
                         {"title": "示例设计文档"})

        # larkx_search_docs, larkx_thread, larkx_read_state
        docs_res = json.loads(self.c.tools_call({"name": "larkx_search_docs", "args": {"query": "设计"}})["text"])
        self.assertEqual(docs_res["hits"][0]["token"], "doxcnExample1")

        thread_res = json.loads(self.c.tools_call({"name": "larkx_thread", "args": {"chat": "c_group", "thread_id": "t1"}})["text"])
        self.assertEqual([m["id"] for m in thread_res["messages"]], ["m_t1", "m_t2"])

        rs_res = json.loads(self.c.tools_call({"name": "larkx_read_state", "args": {"chat": "c_dm", "message_id": "m2"}})["text"])
        self.assertEqual((rs_res["read_count"], rs_res["unread_count"]), (1, 1))

        # larkx_edit: refuses editing someone else's message; describes & edits own message with idempotency
        with self.assertRaises(RpcError):
            self.c.actions_describe({"name": "larkx_edit", "args": {"chat": "c_dm", "message_id": "m1", "text": "改"}})
        card = self.c.actions_describe({"name": "larkx_edit", "args": {"chat": "c_dm", "message_id": "m2", "text": "早安（已更新）"}})
        self.assertIn("早安（已更新）", card["summary"])
        res1 = self.c.actions_do({"name": "larkx_edit", "args": {"chat": "c_dm", "message_id": "m2", "text": "早安（已更新）"}, "request_id": "edit_1"})
        self.assertEqual(res1, {"text": "已编辑（m2）。", "message_ref": "m2"})
        self.assertEqual(self.store.message("m2")["text"], "早安（已更新）")
        # Idempotent replay does not call backend again
        sent_before = len(self.backend.sent)
        res2 = self.c.actions_do({"name": "larkx_edit", "args": {"chat": "c_dm", "message_id": "m2", "text": "早安（已更新）"}, "request_id": "edit_1"})
        self.assertEqual(res2, res1)
        self.assertEqual(len(self.backend.sent), sent_before)


class RealBackendNewMethodsTest(unittest.TestCase):
    def test_real_backend_feed_cards_search_and_recall(self):
        backend = RealBackend(os.path.join(os.path.dirname(__file__), ".."), "", "test")
        backend._client = mock.Mock()
        backend._auth = mock.Mock(user_id="9001")
        backend._lark = mock.Mock(AuthExpired=type("AuthExpired", (Exception,), {}))

        # feed_cards calls INBOX + DONE + BOX
        backend._client.api.side_effect = [
            {
                "cards": [
                    {"id": "10", "type": 1, "feedType": 1, "status": 1, "updateTimeMs": 1700000000000},
                    {"id": "55", "type": 5, "feedType": 1, "status": 1},
                ],
                "chats": {"10": {"id": "10", "name": "DM", "type": 1, "isRemind": True, "lastMessagePosition": 5, "readPosition": 4}},
                "nextCursor": 0,
            },
            {"cards": [], "chats": {}, "nextCursor": 0},
            {
                "cards": [{"id": "20", "type": 1, "feedType": 1, "status": 1, "parentCardId": 55}],
                "chats": {"20": {"id": "20", "name": "Folded", "type": 2, "isRemind": False, "lastMessagePosition": 9}},
                "nextCursor": 0,
            },
        ]
        res = backend.feed_cards(limit=100, include_done=True, include_box=True)
        self.assertEqual([c["id"] for c in res["chats"]], ["10", "20"])
        self.assertTrue(res["chats"][1]["collapsed"])

        # recall_message invokes messages.DeleteMessageRequest
        backend._client.api.reset_mock(side_effect=True)
        backend._client.api.return_value = {}
        self.assertTrue(backend.recall_message("777"))
        backend._client.api.assert_called_once_with("messages.DeleteMessageRequest", {"id": "777"})

        # chat_read_states handles unauthorizedChatIds
        backend._client.api.reset_mock()
        backend._client.api.side_effect = [
            {"chats": {"10": {"id": "10", "name": "DM", "type": 1, "readPosition": 5, "lastMessagePosition": 5}},
             "unauthorizedChatIds": ["99"]},
            {"cards": {"10": {"id": "10", "feedType": 1}}},
        ]
        states = backend.chat_read_states(["10", "99"])
        self.assertFalse(states["10"]["unreadable"])
        self.assertEqual(states["10"]["unread"], 0)
        self.assertTrue(states["99"]["unreadable"])


if __name__ == "__main__":
    unittest.main()
