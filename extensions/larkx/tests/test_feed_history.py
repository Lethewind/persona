"""Unit tests for feed sync, history import, history anchors, inbox settle, snapshot, recall, and context/search tools."""
import json
import os
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "src"))

from larkx_persona import feed
from larkx_persona.connector import Connector
from larkx_persona.fixture import FixtureBackend, ME, _message
from larkx_persona.real import HistoryUnreadableError, RateLimitedError, RealBackend
from larkx_persona.store import Store, _TOPIC_MESSAGES_SQL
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
        self.assertEqual(feed.classify_chat({"type": 2, "chatMode": 3}), ("group", False, True))
        self.assertEqual(feed.classify_chat({"type": 2, "chatMode": "THREAD"}), ("group", False, True))
        self.assertEqual(feed.classify_chat({"type": 2, "chatMode": "THREAD_V2"}), ("group", False, True))
        self.assertEqual(feed.classify_chat({"type": 1, "isP2pAi": True}), ("bot", True, False))
        self.assertEqual(feed.classify_chat({"type": 1}, {"type": 6}), ("bot", True, False))
        self.assertEqual(feed.classify_chat({"type": 1}, {"type": 10}), ("official", False, False))
        self.assertEqual(feed.classify_chat({"type": 1, "isCustomerService": True}), ("official", False, False))
        self.assertEqual(feed.classify_chat({}), ("group", False, False))

    def test_mute_of_recognizes_large_chat_auto_mute_without_false_positives(self):
        self.assertEqual(feed.mute_of({
            "isRemind": True, "userSetting": {"isRemind": True},
            "userAutoMuteSetting": {"largeChatAutoMute": {"isMute": True, "muteWay": 1}, "noticeType": 1},
        }), "muted")
        self.assertEqual(feed.mute_of({
            "isRemind": True, "userSetting": {"isRemind": True},
            "userAutoMuteSetting": {"largeChatAutoMute": {"isMute": False}, "noticeType": 1},
        }), "normal")
        self.assertEqual(feed.mute_of({
            "isRemind": True, "userSetting": {"isRemind": True},
            "userAutoMuteSetting": {"noticeType": 2, "botAutoMutes": {"1001": {"isMute": True}}},
        }), "normal")
        self.assertEqual(feed.mute_of({"userSetting": {"isMuteAtAll": True}}), "unknown")

    def test_unread_count_reconciles_positions_and_badges(self):
        self.assertEqual(feed.unread_count({"lastMessagePosition": 10, "readPosition": 10, "newMessageCount": 5}), 0)
        self.assertEqual(feed.unread_count({
            "lastMessagePosition": 12, "readPosition": 8,
            "lastMessagePositionBadgeCount": 10, "readPositionBadgeCount": 7,
        }), 3)
        self.assertEqual(feed.unread_count({"lastMessagePosition": 12, "readPosition": 8, "newMessageCount": 2}), 2)
        self.assertEqual(feed.unread_count({"lastMessagePosition": 12, "readPosition": 9}), 3)
        # THREAD_V2 topic groups report thread positions/badges without main-stream message positions.
        self.assertEqual(feed.unread_count({
            "chatMode": 3, "lastThreadPosition": 500, "readThreadPosition": 440,
            "lastThreadPositionBadgeCount": 320, "readThreadPositionBadgeCount": 295,
            "newThreadCount": 60, "noBadgedNewThreadCount": 35,
        }), 25)
        self.assertEqual(feed.unread_count({
            "chatMode": 3, "lastThreadPosition": 500, "readThreadPosition": 440,
            "newThreadCount": 60, "noBadgedNewThreadCount": 35,
        }), 25)
        self.assertEqual(feed.unread_count({
            "chatMode": 3, "lastThreadPosition": 500, "readThreadPosition": 500,
            "lastThreadPositionBadgeCount": 320, "readThreadPositionBadgeCount": 300,
        }), 0)
        # Regular groups with a non-zero lastThreadPosition must not derive unread when main stream is caught up.
        self.assertEqual(feed.unread_count({
            "chatMode": 1, "lastMessagePosition": 200, "readPosition": 200, "lastThreadPosition": 45,
        }), 0)
        self.assertEqual(feed.unread_count({"chatMode": 1, "lastThreadPosition": 45}), 0)

    def test_parse_feed_card_omits_unread_when_chat_info_is_missing(self):
        parsed = feed.parse_feed_card({"id": "701", "type": 1, "feedType": 1, "status": 1}, None)
        self.assertIsNotNone(parsed)
        self.assertNotIn("unread", parsed)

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


class LocalSearchTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.store = Store(os.path.join(tmp.name, "larkx.db"))
        self.addCleanup(self.store.close)
        self.backend = FixtureBackend()
        self.c = Connector(self.backend, self.store, _FakeHub())
        self.addCleanup(self.c.close)
        self.c._signed_in = True
        self.c._account_id = ME

    def test_literal_substrings_in_chat_names_and_message_text(self):
        samples = [
            ("percent", "进度 50%"),
            ("underscore", "项目_A"),
            ("combo", r"路径\!%_完成"),
            ("plain", "项目xA Notes!xy完成"),
        ]
        for pos, (key, text) in enumerate(samples, 1):
            self.store.upsert_feed_chat({"id": key, "name": text, "last_at": pos}, checked_at=0)
            message = _message(key, key, "group", pos, "sender", text)
            message["at"] = pos
            self.store.add_message(message, "User", False)

        for query, expected in [
            ("%", ["combo", "percent"]),
            ("_", ["combo", "underscore"]),
            ("!", ["plain", "combo"]),
            ("\\", ["combo"]),
            ("!%_完成", ["combo"]),
            ("项目", ["plain", "underscore"]),
            ("notes", ["plain"]),
            ("", ["plain", "combo", "underscore", "percent"]),
        ]:
            with self.subTest(query=query, field="name"):
                self.assertEqual([r["id"] for r in self.store.chats(10, query)], expected)
            with self.subTest(query=query, field="text"):
                self.assertEqual([r["id"] for r in self.store.search_messages(query)], expected)

    def test_chat_tool_filters_unread_literal_matches_before_limit(self):
        self.store.upsert_feed_chats([
            {"id": "old", "name": "A_1", "last_at": 1, "unread": 1},
            {"id": "new", "name": "A_3", "last_at": 3, "unread": 1},
            {"id": "middle", "name": "A_2", "last_at": 2, "unread": 2},
            {"id": "read", "name": "A_4", "last_at": 4, "unread": 0},
            {"id": "other", "name": "Ax5", "last_at": 5, "unread": 1},
        ], checked_at=0)
        result = self.c.tools_call({"name": "larkx_chats", "args": {"query": "_", "unread_only": True, "limit": 2}})
        self.assertEqual([line.split()[0] for line in result["text"].splitlines()], ["new", "middle"])

    def test_message_tool_pages_filtered_literal_matches_on_local_fallback(self):
        def add(key, at, position=1, **overrides):
            message = _message(key, "chat", "group", position, "sender", "进度 50%", at_me=True)
            message.update(at=at, **overrides)
            self.store.add_message(message, "User", False)

        add("old", 1, position=10)
        add("low", 2)
        add("high", 2, position=2)
        add("latest", 2, position=2)
        add("wildcard", 3, text="进度 50")
        add("other_chat", 4, chat="other")
        add("other_sender", 5, sender="other")
        add("no_mention", 6, at_me=False)
        add("recalled", 7, recalled=True)
        add("deleted", 8, deleted=True)
        add("system", 9, type="SYSTEM")

        self.backend.search_messages = mock.Mock(side_effect=RuntimeError("offline"))
        args = {"query": "%", "chat": "chat", "sender": "sender", "at_me": True, "limit": 2}
        first = json.loads(self.c.tools_call({"name": "larkx_search_messages", "args": args})["text"])
        self.assertEqual(first["source"], "local")
        self.assertEqual([hit["id"] for hit in first["hits"]], ["latest", "high"])
        self.assertTrue(first["more"])
        self.assertEqual(first["next"], "local:2")

        args["cursor"] = first["next"]
        second = json.loads(self.c.tools_call({"name": "larkx_search_messages", "args": args})["text"])
        self.assertEqual(second["source"], "local")
        self.assertEqual([hit["id"] for hit in second["hits"]], ["low", "old"])
        self.assertFalse(second["more"])
        self.assertNotIn("next", second)
        self.backend.search_messages.assert_called_once()
        self.assertEqual(self.backend.search_messages.call_args.args[0], "%")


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

    def test_topic_messages_uses_indexed_plan_and_preserves_ordering_and_isolation(self):
        # Verify SQLite uses messages_topic + unique id index rather than scanning messages_chat.
        for before in (0, 500):
            plan = [
                row["detail"]
                for row in self.store._db.execute(
                    "EXPLAIN QUERY PLAN " + _TOPIC_MESSAGES_SQL,
                    ("c_big", "root_1", before, before, "c_big", "root_1", "root_1", before, before, 8),
                ).fetchall()
            ]
            joined = "\n".join(plan)
            self.assertIn("USING INDEX messages_topic", joined)
            self.assertIn("USING INDEX sqlite_autoindex_messages_1", joined)
            self.assertNotIn("messages_chat", joined)

        # Seed a synthetic large chat with 2,000 main-stream messages and 100 distinct topics.
        now = time.time()
        bulk = []
        for i in range(1, 2001):
            bulk.append((f"big_m_{i}", "c_big", i, "u_other", "User", 0, "TEXT", f"line {i}", now - 5000 + i, "", "", 0, 0, "user", 0, 0, "[]", "[]", "", 0, 0))
        for t in range(1, 101):
            root_id = f"big_m_{t}"
            bulk.append((f"rep_{t}_1", "c_big", -1, "u_other", "User", 0, "TEXT", f"topic {t} r1", now - 200 + t, root_id, root_id, 0, 0, "user", 0, 0, "[]", "[]", "", 1, 0))
            bulk.append((f"rep_{t}_2", "c_big", -1, ME, "我", 1, "TEXT", f"topic {t} r2", now - 100 + t, root_id, f"rep_{t}_1", 0, 0, "user", 0, 0, "[]", "[]", "", 1, 0))
        # Self-root message (id == root) must appear only once, and cross-chat root id must stay isolated.
        bulk.append(("self_root", "c_big", 2001, "u_other", "User", 0, "TEXT", "self", now, "self_root", "", 0, 0, "user", 0, 0, "[]", "[]", "", 1, 0))
        bulk.append(("other_chat_root", "c_other", 1, "u_other", "User", 0, "TEXT", "foreign", now, "", "", 0, 0, "user", 0, 0, "[]", "[]", "", 0, 0))
        with self.store._lock:
            self.store._db.executemany(
                "INSERT INTO messages (id, chat, position, sender, sender_name, mine, type, text, at, root, parent,"
                " at_me, at_all, sender_type, recalled, deleted, media, mentions, markdown, in_topic, history_only)"
                " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
                bulk,
            )
            self.store._db.commit()

        # Empty / zero root never scans non-topic rows.
        self.assertEqual(self.store.topic_messages("c_big", "", 0, 8), [])
        self.assertEqual(self.store.topic_messages("c_big", "0", 0, 8), [])
        # Cross-chat root id is not leaked into c_big.
        self.assertEqual(self.store.topic_messages("c_big", "other_chat_root", 0, 8), [])
        # Self-root is deduplicated.
        self.assertEqual([m["id"] for m in self.store.topic_messages("c_big", "self_root", 0, 8)], ["self_root"])

        # Ordering & before pagination match (position DESC, at DESC, seq DESC) reversed.
        msgs = self.store.topic_messages("c_big", "big_m_5", 0, 8)
        self.assertEqual([m["id"] for m in msgs], ["rep_5_1", "rep_5_2", "big_m_5"])
        older = self.store.topic_messages("c_big", "big_m_5", 5, 8)
        self.assertEqual([m["id"] for m in older], ["rep_5_1", "rep_5_2"])

        # Querying all 100 topics returns exact newest replies cleanly.
        for t in range(1, 101):
            rows = self.store.topic_messages("c_big", f"big_m_{t}", 0, 8)
            self.assertEqual([r["id"] for r in rows], [f"rep_{t}_1", f"rep_{t}_2", f"big_m_{t}"])

    def test_upsert_feed_chats_batches_writes_and_preserves_conflict_rules(self):
        now = time.time()
        self.store.upsert_feed_chats([
            {"id": "c_b1", "name": "Group One", "kind": "group", "mute": "normal", "unread": 3, "done": False, "collapsed": True, "last_position": 10, "last_at": now},
            {"id": "c_b2", "name": "Group Two", "kind": "group", "mute": "muted", "unread": 0, "done": True, "last_position": 5, "last_at": now},
            {"id": ""},
            "not-a-dict",
        ], now)
        b1 = self.store.chat("c_b1")
        b2 = self.store.chat("c_b2")
        self.assertEqual((b1["name"], b1["mute"], b1["unread"], b1["collapsed"]), ("Group One", "normal", 3, 1))
        self.assertEqual((b2["name"], b2["mute"], b2["done"]), ("Group Two", "muted", 1))

        # Partial update without collapsed/done/unread preserves existing values and unknown mute preserves prior mute.
        self.store.upsert_feed_chats([
            {"id": "c_b1", "name": "", "kind": "group", "mute": "unknown", "last_position": 12, "last_at": now + 10},
        ], now + 10)
        b1_after = self.store.chat("c_b1")
        self.assertEqual((b1_after["name"], b1_after["mute"], b1_after["unread"], b1_after["collapsed"], b1_after["last_position"]),
                         ("Group One", "normal", 3, 1, 12))

    def test_inbox_settle_batches_state_writes_caches_chats_dedupes_threads_and_guards_concurrency(self):
        now = time.time()
        self.store.upsert_feed_chats([
            {"id": "c_many", "name": "Busy Group", "kind": "group", "mute": "normal", "last_position": 200, "last_at": now},
            {"id": "c_muted_t", "name": "Muted Group", "kind": "group", "mute": "muted", "last_position": 50, "last_at": now},
        ], now)
        bulk = []
        threads = []
        for i in range(1, 51):
            root_id = f"tm_{i}"
            # Topic reply with negative position: odd topics replied by owner, even topics still unanswered.
            bulk.append((root_id, "c_many", i, "u_other", "User", 0, "TEXT", f"q {i}", now - 300 + i, "", "", 0, 0, "user", 0, 0, "[]", "[]", "", 0, 0))
            if i % 2 == 1:
                bulk.append((f"tr_{i}", "c_many", i + 100, ME, "我", 1, "TEXT", f"ans {i}", now - 100 + i, root_id, root_id, 0, 0, "user", 0, 0, "[]", "[]", "", 1, 0))
            threads.append(f"c_many:{root_id}")
        # Add duplicate thread entries to verify deduplication.
        threads.extend(["c_many:tm_1", "c_many:tm_2"])
        # Muted chat topics: one plain (should settle muted), one @me (must stay open).
        bulk.append(("mt_plain", "c_muted_t", 1, "u_other", "User", 0, "TEXT", "fyi", now - 50, "", "", 0, 0, "user", 0, 0, "[]", "[]", "", 0, 0))
        bulk.append(("mt_atme", "c_muted_t", 2, "u_other", "User", 0, "TEXT", "@me ping", now - 40, "", "", 1, 0, "user", 0, 0, "[]", "[]", "", 0, 0))
        threads.extend(["c_muted_t:mt_plain", "c_muted_t:mt_atme"])
        with self.store._lock:
            self.store._db.executemany(
                "INSERT INTO messages (id, chat, position, sender, sender_name, mine, type, text, at, root, parent,"
                " at_me, at_all, sender_type, recalled, deleted, media, mentions, markdown, in_topic, history_only)"
                " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
                bulk,
            )
            self.store._db.commit()

        self.backend.chat_read_states = lambda ids: {
            cid: {"id": cid, "kind": "group", "mute": "muted" if cid == "c_muted_t" else "normal", "last_position": 200}
            for cid in dict.fromkeys(ids)
        }
        with mock.patch.object(self.store, "chat", wraps=self.store.chat) as spy_chat, \
             mock.patch.object(self.store, "upsert_feed_chats", wraps=self.store.upsert_feed_chats) as spy_upsert:
            out = self.c.inbox_settle({"threads": threads})
            self.assertEqual(spy_chat.call_count, 2)
            self.assertEqual(spy_upsert.call_count, 1)

        settled = out["settled"]
        for i in range(1, 51):
            key = f"c_many:tm_{i}"
            if i % 2 == 1:
                self.assertEqual(settled.get(key), "replied")
            else:
                self.assertNotIn(key, settled)
        self.assertEqual(settled.get("c_muted_t:mt_plain"), "muted")
        self.assertNotIn("c_muted_t:mt_atme", settled)

        # Concurrent overlapping inbox_settle returns immediately without piling up or calling chat_read_states twice.
        entered = threading.Event()
        release = threading.Event()
        calls = []

        def slow_states(ids):
            calls.append(list(ids))
            entered.set()
            release.wait(5)
            return {cid: {"id": cid, "kind": "group", "mute": "muted"} for cid in dict.fromkeys(ids)}

        self.backend.chat_read_states = slow_states
        first_result = {}

        def run_first():
            first_result["out"] = self.c.inbox_settle({"threads": ["c_muted_t:mt_plain"]})

        t1 = threading.Thread(target=run_first)
        t1.start()
        self.assertTrue(entered.wait(2))
        overlap = self.c.inbox_settle({"threads": ["c_muted_t:mt_plain"]})
        self.assertEqual(overlap, {"settled": {}})
        self.assertEqual(len(calls), 1)
        release.set()
        t1.join(5)
        self.assertEqual(first_result["out"]["settled"].get("c_muted_t:mt_plain"), "muted")
        # Once finished, a subsequent call acquires the lock normally.
        after = self.c.inbox_settle({"threads": ["c_muted_t:mt_plain"]})
        self.assertEqual(after["settled"].get("c_muted_t:mt_plain"), "muted")
        self.assertEqual(len(calls), 2)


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
