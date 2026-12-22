"""Sync: the layered index, change-driven message pulls, the local seq and the two cursors, restarts, gap filling
after an outage, history backfill and retention."""
import os

from helpers import Case, mock_server
from mock_server import human, noise, reply
from traelite_persona import scheduler
from traelite_persona.store import Store

MAIN = "7200000000000000011"
DM = "7300000000000000000"
LIST = "/api/bff/conversation/list_v35"
MSG = "/api/coze_claw/message/list"


class SyncTest(Case):
    def setUp(self):
        super().setUp()
        self.login()

    def ids(self, gid=MAIN):
        return [r["message_id"] for r in self.conn.store.all(
            "SELECT message_id FROM messages WHERE group_id=? ORDER BY seq", (gid,))]

    def test_index_is_layered_and_paged(self):
        self.round()
        bodies = [b for _, _, b in self.mock.calls(LIST)]
        self.assertIn({"is_pin": True, "limit": 50, "enterprise_id": mock_server.ENTERPRISE}, bodies)
        self.assertIn({"is_pin": False, "is_project": False, "limit": 100, "enterprise_id": mock_server.ENTERPRISE},
                      bodies)
        self.assertIn({"is_pin": False, "is_project": True, "limit": 50, "enterprise_id": mock_server.ENTERPRISE},
                      bodies)
        self.assertTrue(any(b.get("cursor", "").startswith("wm1:") for b in bodies))  # partition paging
        self.assertTrue(any(b.get("workspace_id") == "7100000000000000001" for b in bodies))  # short workspace
        g = self.conn.store.group(self.conn.account, "7200000000000000013")
        self.assertTrue(g["in_scope"] and g["is_pinned"])  # the group only workspace paging found
        self.assertEqual(self.conn.store.one("SELECT COUNT(*) FROM groups WHERE group_id='7200000000000000100'")[0], 1)
        self.assertFalse(self.conn.store.group(self.conn.account, "7200000000000000101")["in_scope"])
        # the projects partition waits 5 minutes; pinned and Agents come every minute
        self.mock.reset_log()
        self.clock.advance(61)
        self.conn.syncer.round()
        bodies = [b for _, _, b in self.mock.calls(LIST)]
        self.assertFalse(any(b.get("is_project") is True for b in bodies))
        self.assertTrue(any(b.get("is_pin") is True for b in bodies))

    def test_only_moved_conversations_are_pulled(self):
        self.round()
        self.mock.reset_log()
        self.round()
        self.assertEqual(self.mock.calls(MSG), [])  # nothing moved: no message/list at all
        w = self.mock.world
        w.add(MAIN, reply(w.tick(), "6100000000000000001", "示例助手A", "新进展"))
        self.round()
        calls = self.mock.calls(MSG)
        self.assertEqual(len(calls), 1)
        body = calls[0][2]
        self.assertEqual(body["session_id"], MAIN)
        self.assertTrue(body["asc_mode"])
        self.assertEqual(body["size"], 100)
        self.assertTrue(body["need_reference"])
        self.assertIn("新进展", [r["text"] for r in self.conn.store.all("SELECT text FROM messages")])

    def test_noise_never_reaches_the_store_but_moves_the_watermark(self):
        self.round()
        w = self.mock.world
        for kind in ("agent.thinking", "agent.tool_use", "agent.tool_result", "session.status_idle"):
            w.add(MAIN, noise(w.tick(), "6100000000000000001", kind))
        last = w.tick()
        w.add(MAIN, noise(last, "6100000000000000001", "agent.tool_result"))
        before = len(self.ids())
        self.round()
        self.assertEqual(len(self.ids()), before)
        live = self.conn.store.cursor(self.conn.account, "group:%s:live" % MAIN)
        self.assertEqual(live["watermark_at_ms"], last)

    def test_seq_is_monotonic_and_replays_do_not_duplicate(self):
        self.round()
        w = self.mock.world
        t = w.tick()
        w.add(MAIN, human(t, "同一毫秒 1"))
        w.add(MAIN, human(t, "同一毫秒 2"))
        self.round()
        first = self.ids()
        self.assertEqual(len(first), len(set(first)))
        # the 1 ms overlap asks for both again next time: they are not stored twice
        w.add(MAIN, human(t, "同一毫秒 3"))
        self.round()
        ids = self.ids()
        self.assertEqual(len(ids), len(set(ids)))
        self.assertEqual(len(ids), len(first) + 1)
        seqs = [r["seq"] for r in self.conn.store.all("SELECT seq FROM messages ORDER BY seq")]
        self.assertEqual(seqs, sorted(set(seqs)))
        # restart: a new store and connector over the same file, the same pages again
        self.conn.store.close()
        self.conn = self.make(store=Store(os.path.join(self.dir, "traelite.db")))
        self.login()
        self.conn.store.db.execute("UPDATE groups SET synced_marker=''")  # force a re-pull of every conversation
        self.round()
        self.assertEqual(self.ids(), ids)
        live = self.conn.store.cursor(self.conn.account, "group:%s:live" % MAIN)
        self.assertEqual(live["watermark_at_ms"], t)  # the cursor did not move back

    def test_an_outage_is_filled_without_gaps_or_duplicates(self):
        self.round()
        w = self.mock.world
        self.mock.faults.append((None, {"status": 503, "sticky": True}))
        with self.assertRaises(Exception):
            self.round()
        added = [w.add(MAIN, (reply if i % 2 else human)(w.tick(), *(("6100000000000000001", "示例助手A", "离线期间 %d" % i)
                                                                         if i % 2 else ("离线期间 %d" % i,))))["id"]
                 for i in range(250)]
        for i in range(400):  # plus 400 noise events in between: raw pages are mostly noise
            w.add(MAIN, noise(w.tick(), "6100000000000000001", "agent.tool_use"))
        self.mock.faults.clear()
        self.clock.advance(60 * 20)
        self.round()  # 650 raw events: five pages this round, the rest the next
        self.assertEqual(self.conn.store.cursor(self.conn.account, "group:%s:live" % MAIN)["state"], "syncing")
        self.clock.advance(31)
        self.conn.syncer.round()
        ids = self.ids()
        for mid in added:
            self.assertEqual(ids.count(mid), 1)
        sent = [b for _, _, b in self.mock.calls(MSG) if b.get("session_id") == MAIN and b.get("asc_mode")]
        self.assertGreaterEqual(len(sent), 6)  # 650 raw events, 100 a page
        discovered = {r["discovery"] for r in self.conn.store.all("SELECT discovery FROM messages WHERE group_id=?",
                                                                   (MAIN,))}
        self.assertIn("gap", discovered)

    def test_history_backfill_goes_strictly_older_and_stops(self):
        w = self.mock.world
        for i in range(230):
            w.messages[DM].insert(0, human(mock_server.T0 - 10 ** 6 + i, "很早的消息 %d" % i))
        w.add(DM, reply(w.tick(), "6100000000000000001", "示例助手A", "最新"))
        self.round()
        g = self.conn.store.group(self.conn.account, DM)
        self.assertFalse(g["history_done"])
        for _ in range(6):
            self.clock.advance(31)
            self.conn.syncer.round()
        ids = self.ids(DM)
        self.assertEqual(len(ids), len(set(ids)))
        self.assertEqual(len(ids), 231)
        self.assertTrue(self.conn.store.group(self.conn.account, DM)["history_done"])
        hist = [b for _, _, b in self.mock.calls(MSG) if b.get("session_id") == DM and b.get("asc_mode") is False
                and b.get("cursor")]
        self.assertTrue(hist)
        discovered = {r["discovery"] for r in self.conn.store.all("SELECT discovery FROM messages WHERE group_id=?",
                                                                   (DM,))}
        self.assertEqual(discovered, {"live", "history"})

    def test_retention_keeps_what_the_archive_has_not_acknowledged(self):
        self.round()
        acct = self.conn.account
        n = self.conn.store.one("SELECT COUNT(*) FROM messages WHERE account_id=?", (acct,))[0]
        self.clock.advance(40 * 86400)
        self.conn.syncer.cleanup()
        self.assertEqual(self.conn.store.one("SELECT COUNT(*) FROM messages")[0], n)  # nothing acknowledged yet
        ch = self.conn.archive_changes({"cursor": "", "limit": 500})
        self.conn.archive_changes({"cursor": ch["next"], "limit": 500})
        self.conn.syncer.cleanup()
        self.assertEqual(self.conn.store.one("SELECT COUNT(*) FROM messages")[0], 0)

    def test_agents_and_their_status(self):
        self.round()
        rows = {r["agent_id"]: dict(r) for r in self.conn.store.all("SELECT * FROM agents")}
        self.assertEqual(len(rows), 3)
        a = rows["6100000000000000001"]
        self.assertEqual((a["main_session_id"], a["framework"], a["health"]), (DM, "CozeClaw", "online"))
        self.assertTrue(a["url"].endswith("/session/" + DM))
        self.mock.world.agent_status["6100000000000000002"] = 4
        self.clock.advance(scheduler.EVERY["agents"] + 1)
        self.conn.syncer.round()
        self.assertEqual(self.conn.store.one("SELECT state FROM agents WHERE agent_id='6100000000000000002'")[0],
                         "failed")
        self.mock.world.tasks[DM] = True  # mget: status 1 = running
        self.clock.advance(scheduler.EVERY["mget"] + 1)
        self.conn.syncer.round()
        self.assertEqual(self.conn.store.one("SELECT state FROM agents WHERE agent_id='6100000000000000001'")[0],
                         "running")
