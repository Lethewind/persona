"""Group Inbox items, settle, the knowledge-base archive by local seq, and thread pages by (time, seq)."""
import os

from helpers import Case, mock_server
from mock_server import human, reply
from traelite_persona.store import Store
from traelite_persona.wire import RpcError

MAIN = "7200000000000000011"
DM = "7300000000000000000"
AGENT = "6100000000000000001"


class InboxTest(Case):
    def setUp(self):
        super().setUp()
        self.login()
        self.round()
        self.w = self.mock.world

    def groups(self):
        return [t for t in self.conn.inbox_collect({})["things"] if t["kind"] in ("group", "mention")]

    def test_first_sync_is_a_baseline_then_new_messages_come_in(self):
        self.assertEqual(self.groups(), [])  # history at first sight is not news
        m = self.w.add(MAIN, reply(self.w.tick(), AGENT, "示例助手A", "[主人](at://owner) 报告初稿好了"))
        self.clock.advance(61)
        self.conn.syncer.round()
        things = self.groups()
        self.assertEqual(len(things), 1)
        t = things[0]
        self.assertEqual(t["kind"], "mention")
        self.assertEqual(t["thread"], "u:%s:g:%s" % (self.conn.hash, MAIN))
        self.assertTrue(t["last"].startswith("m:"))
        self.assertIn("id=%s" % m["id"], t["context"])
        self.assertEqual(t["extra"]["rule_tier"], "action")
        self.assertTrue(t["can_reply"])
        # the same state again: the same item
        self.assertEqual(self.groups(), things)
        # the owner speaks in the group: done=replied
        self.w.add(MAIN, human(self.w.tick(), "好的", uid=mock_server.SELF_UID))
        self.conn.syncer.self_uid = mock_server.SELF_UID
        self.clock.advance(61)
        self.conn.syncer.round()
        done = self.groups()
        self.assertEqual([(x["thread"], x.get("done")) for x in done], [(t["thread"], "replied")])
        self.assertEqual(self.conn.inbox_settle({"threads": [t["thread"]]})["settled"], {t["thread"]: "replied"})

    def test_settle(self):
        other = "u:%s:g:%s" % ("0" * 16, MAIN)
        gone = "u:%s:g:%s" % (self.conn.hash, "7200000000000000101")  # out of scope
        agent = "u:%s:a:%s" % (self.conn.hash, AGENT)
        live = "u:%s:g:%s" % (self.conn.hash, MAIN)
        out = self.conn.inbox_settle({"threads": [other, gone, agent, live, "junk"]})["settled"]
        self.assertEqual(out, {other: "read", gone: "read", agent: "read"})
        # while sync is failing nothing is settled, even what would be
        self.mock.faults.append((None, {"status": 503}))
        self.clock.advance(61)
        with self.assertRaises(Exception):
            self.conn.syncer.round()
        self.assertEqual(self.conn.inbox_settle({"threads": [other, gone, agent]})["settled"], {})


class ArchiveTest(Case):
    def setUp(self):
        super().setUp()
        self.login()
        self.round()

    def follow(self, cursor="", limit=3):
        seen, pages = [], 0
        while True:
            r = self.conn.archive_changes({"cursor": cursor, "limit": limit})
            for b in r["batches"]:
                self.assertTrue(b["chat"]["id"].startswith(self.conn.hash + ":"))
                seen += [m["id"] for m in b["messages"]]
            pages += 1
            if not r["more"]:
                return seen, r["next"], pages
            self.assertNotEqual(r["next"], cursor)
            cursor = r["next"]

    def test_follows_seq_without_duplicates_and_resumes_from_the_ack(self):
        total = self.conn.store.one("SELECT COUNT(*) FROM messages")[0]
        seen, nxt, pages = self.follow()
        self.assertEqual(len(seen), total)
        self.assertEqual(len(set(seen)), total)
        self.assertGreater(pages, 1)
        again = self.conn.archive_changes({"cursor": nxt, "limit": 3})
        self.assertEqual(again, {"batches": [], "next": nxt, "more": False})
        self.assertEqual(int(self.conn.store.meta("archive_ack_seq:" + self.conn.account)), int(nxt.split(":")[2]))
        # new messages after a restart start from the acknowledged cursor
        w = self.mock.world
        new = w.add(MAIN, reply(w.tick(), AGENT, "示例助手A", "重启后的新消息"))
        self.conn.store.close()
        self.conn = self.make(store=Store(os.path.join(self.dir, "traelite.db")))
        self.login()
        self.round()
        r = self.conn.archive_changes({"cursor": nxt, "limit": 50})
        self.assertEqual([m["id"] for b in r["batches"] for m in b["messages"]], [new["id"]])

    def test_rows_it_skips_still_move_next(self):
        acct = self.conn.account
        with self.conn.store.tx() as db:
            db.execute("UPDATE messages SET text='' WHERE seq=(SELECT MAX(seq) FROM messages WHERE account_id=?)", (acct,))
        top = self.conn.store.max_seq(acct)
        _, nxt, _ = self.follow(limit=500)
        self.assertEqual(int(nxt.split(":")[2]), top)

    def test_bad_and_foreign_cursors(self):
        with self.assertRaises(RpcError) as cm:
            self.conn.archive_changes({"cursor": "garbage", "limit": 10})
        self.assertEqual(cm.exception.code, "invalid_params")
        r = self.conn.archive_changes({"cursor": "v1:%s:999999" % ("f" * 16), "limit": 500})
        self.assertEqual(sum(len(b["messages"]) for b in r["batches"]),
                         self.conn.store.one("SELECT COUNT(*) FROM messages")[0])  # another account: from 0
        self.assertEqual(self.conn.archive_changes({"cursor": "", "limit": 10000})["more"], False)


class ThreadTest(Case):
    def setUp(self):
        super().setUp()
        self.login()
        self.round()

    def test_pages_by_time_oldest_first_to_the_start(self):
        w = self.mock.world
        # history inserted after newer messages: later seq, earlier time
        for i in range(7):
            w.messages[MAIN].insert(0, human(mock_server.T0 - 10 ** 6 + i, "更早 %d" % i))
        self.conn.store.db.execute("UPDATE groups SET history_done=0")
        self.conn.syncer.backfill_one()
        thread = "u:%s:g:%s" % (self.conn.hash, MAIN)
        all_rows = self.conn.store.all("SELECT message_id FROM messages WHERE group_id=? ORDER BY sent_at_ms, seq",
                                       (MAIN,))
        want = [r[0] for r in all_rows]
        got, before = [], ""
        while True:
            p = self.conn.thread_page({"thread": thread, "before": before, "limit": 4})
            ids = [m["id"] for m in p["messages"]]
            times = [m["at"] for m in p["messages"]]
            self.assertEqual(times, sorted(times))
            got = ids + got
            if "before" not in p:
                break
            before = p["before"]
        self.assertEqual(got, want)
        self.assertEqual(len(got), len(set(got)))
        self.assertEqual(p["chat"]["kind"], "group")
        self.assertEqual(p["chat"]["reply"], "traelite_reply_message")

    def test_agent_thread_and_unknown_threads(self):
        with self.assertRaises(RpcError):
            self.conn.thread_page({"thread": "u:%s:g:nope" % self.conn.hash})
        with self.assertRaises(RpcError):
            self.conn.thread_page({"thread": "u:%s:g:%s" % ("0" * 16, MAIN)})
        with self.assertRaises(RpcError) as cm:
            self.conn.thread_page({"thread": "u:%s:g:%s" % (self.conn.hash, MAIN), "before": "bad"})
        self.assertEqual(cm.exception.code, "invalid_params")
        p = self.conn.thread_page({"thread": "u:%s:a:%s" % (self.conn.hash, AGENT)})
        self.assertEqual(p["chat"]["kind"], "channel")
        self.assertEqual(p["messages"], [])
