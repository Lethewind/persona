"""Pending confirmations: conversation.at (fast path from the list, one-request lookup otherwise) and interrupt cards;
the Inbox item per Agent is idempotent and closes only after two successful snapshots without the request."""
import json

from helpers import Case
from mock_server import card, human, reply

DM = "7300000000000000000"
AGENT = "6100000000000000001"
GROUP = "7200000000000000012"
MSG = "/api/coze_claw/message/list"


class PendingTest(Case):
    def setUp(self):
        super().setUp()
        self.login()
        self.round()
        self.w = self.mock.world

    def approvals(self):
        return [t for t in self.conn.inbox_collect({})["things"] if t["kind"] == "approval"]

    def next_round(self, seconds=61):
        self.clock.advance(seconds)
        return self.conn.syncer.round()

    def test_fast_path_takes_the_lists_preview_without_a_request(self):
        m = self.w.add(DM, reply(self.w.tick(), AGENT, "示例助手A", "[主人](at://owner) 两个方案选哪个？"))
        self.w.set_at(DM, m["id"])
        self.mock.reset_log()
        syncer = self.conn.syncer
        seen = syncer.index(projects=False)  # at == last_msg and the list carries its preview
        syncer.update_pending(seen)
        self.assertEqual(self.mock.calls(MSG), [])  # no message/list: not pulled, not looked up
        p = self.conn.store.open_pending(self.conn.account)
        self.assertEqual(len(p), 1)
        self.assertEqual((p[0]["agent_id"], p[0]["request_id"], p[0]["source"]), (AGENT, m["id"], "at"))
        self.assertIn("两个方案选哪个", p[0]["detail"])
        self.assertNotIn("at://owner", p[0]["detail"])
        self.assertTrue(p[0]["url"].endswith("/session/" + DM))

    def test_at_behind_newer_messages_takes_one_request(self):
        target = self.w.add(GROUP, reply(self.w.tick(), AGENT, "示例助手A", "[主人](at://owner) 需要你拍板预算"))
        self.w.add(GROUP, reply(self.w.tick(), "6100000000000000002", "示例助手B", "我先做别的"))
        self.w.set_at(GROUP, target["id"])
        self.mock.reset_log()
        syncer = self.conn.syncer
        syncer.index(projects=False)
        syncer.update_pending({GROUP})
        lookups = [b for _, _, b in self.mock.calls(MSG)]
        self.assertEqual(len(lookups), 1)
        self.assertEqual(lookups[0], {"session_id": GROUP, "size": 5, "asc_mode": False, "need_reference": True,
                                      "cursor": str(int(target["create_time"]) + 1)})
        p = self.conn.store.open_pending(self.conn.account)
        self.assertEqual(p[0]["agent_id"], AGENT)
        self.assertIn("拍板预算", p[0]["detail"])
        self.assertEqual(p[0]["project_id"], GROUP)
        # summarized once: the next snapshot asks nothing
        self.mock.reset_log()
        syncer.update_pending({GROUP})
        self.assertEqual(self.mock.calls(MSG), [])

    def test_interrupt_card_and_its_inbox_lifecycle(self):
        c = self.w.add(DM, card(self.w.tick(), AGENT, "示例助手A", "int-9", "确认执行测试命令", "要运行 make test 吗？"))
        self.next_round()
        p = self.conn.store.open_pending(self.conn.account)
        self.assertEqual([x["request_id"] for x in p], [c["id"] + "#card:int-9"])
        first = self.approvals()
        self.assertEqual(len(first), 1)
        t = first[0]
        self.assertEqual((t["kind"], t["tier"], t["can_reply"], t["extra"]["rule_tier"]),
                         ("approval", "action", False, "action"))
        self.assertNotIn("reply_to", t)
        self.assertIn("make test", t["context"])
        # the same snapshot three times: the same thread and last
        for _ in range(3):
            self.next_round()
            again = self.approvals()
            self.assertEqual([(x["thread"], x["last"]) for x in again], [(t["thread"], t["last"])])
        # the owner answered (a person's message after the card): open for one more round, then done=read
        self.w.add(DM, human(self.w.tick(), "允许"))
        self.next_round()
        self.assertNotIn("done", self.approvals()[0])
        self.next_round()
        done = self.approvals()
        self.assertEqual(done[0]["done"], "read")
        self.assertEqual(done[0]["thread"], t["thread"])
        self.assertEqual(self.conn.inbox_settle({"threads": [t["thread"]]})["settled"], {t["thread"]: "read"})
        # done items are said again for a day, then no more
        self.clock.advance(25 * 3600)
        self.assertEqual(self.approvals(), [])
        # a new request opens a new activity on the same thread
        c2 = self.w.add(DM, card(self.w.tick(), AGENT, "示例助手A", "int-10", "确认联网", "允许访问外网？"))
        self.next_round()
        fresh = self.approvals()
        self.assertEqual(fresh[0]["thread"], t["thread"])
        self.assertNotEqual(fresh[0]["last"], t["last"])
        self.assertTrue(fresh[0]["last"].startswith("p:2:"))
        self.assertIn(c2["id"], fresh[0]["last"])

    def test_a_failed_round_never_closes_a_request(self):
        m = self.w.add(DM, reply(self.w.tick(), AGENT, "示例助手A", "[主人](at://owner) 等你确认"))
        self.w.set_at(DM, m["id"])
        self.next_round()
        self.assertEqual(len(self.approvals()), 1)
        self.w.set_at(DM, None)
        for _ in range(3):
            self.mock.faults.append((None, {"status": 500}))
            with self.assertRaises(Exception):
                self.next_round(900)
        self.assertEqual(len(self.conn.store.open_pending(self.conn.account)), 1)
        self.assertEqual(self.conn.inbox_settle({"threads": [self.approvals()[0]["thread"]]})["settled"], {})
        self.next_round(900)
        self.assertEqual(len(self.conn.store.open_pending(self.conn.account)), 1)  # one snapshot without it
        self.next_round()
        self.assertEqual(len(self.conn.store.open_pending(self.conn.account)), 0)
        self.assertEqual(self.approvals()[0]["done"], "read")

    def test_at_and_card_on_one_message_are_one_request(self):
        c = self.w.add(DM, card(self.w.tick(), AGENT, "示例助手A", "int-11", "确认删除临时文件", "删除 /tmp/x？"))
        self.w.set_at(DM, c["id"])
        self.next_round()
        p = self.conn.store.open_pending(self.conn.account)
        self.assertEqual([x["request_id"] for x in p], [c["id"]])
        self.assertEqual(p[0]["kind"], "execute")
        out = json.loads(self.conn.tools_call({"name": "traelite_pending", "args": {}})["text"])
        self.assertEqual(out["pending_total"], 1)
        item = out["items"][0]
        self.assertTrue(item["url"].endswith("/session/" + DM))
        self.assertIsNone(item["open_url"])
        self.assertEqual(item["url_precision"], "conversation")
        agents = json.loads(self.conn.tools_call({"name": "traelite_agents",
                                                  "args": {"state": "waiting_confirmation"}})["text"])
        self.assertEqual(agents["items"][0]["agent_id"], AGENT)
        self.assertEqual(agents["items"][0]["blocker"]["code"], "confirmation_required")
