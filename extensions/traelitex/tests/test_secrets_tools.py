"""Secrets only through the hub, nothing secret on disk, in logs or in tool output; the five tools' strict params."""
import json
import os

from helpers import Case, mock_server
from mock_server import card, reply
from traelite_persona.wire import RpcError

SECRETS = (b"demo-session-0001", b"demo-uid-0001", b"demo-csrf-0001", b"SIGNED-AVATAR", b"SIGNED-FILE", b"sign=",
           b"x-expires", "主人".encode() + b"](at://owner)")
DM = "7300000000000000000"


class SecretsTest(Case):
    def setUp(self):
        super().setUp()
        self.login(account="工作号")
        w = self.mock.world
        w.add(DM, reply(w.tick(), "6100000000000000001", "示例助手A", "[主人](at://owner) 文件在附件", files=[
            {"file_name": "/Drive/结果.xlsx", "file_url": "https://files.example/r.xlsx?sign=SIGNED-FILE&x-expires=9",
             "thumb_url": "", "is_reference": 0}]))
        w.add(DM, card(w.tick(), "6100000000000000001", "示例助手A", "int-1", "确认", "执行吗？"))
        self.mock.faults.append(("/api/coze_claw/agent/list", {"status": 500}))
        try:
            self.round()
        except Exception:
            pass
        self.clock.advance(3600)
        self.round()

    def test_the_session_lives_only_in_the_hubs_secret(self):
        saved = self.hub.saved()
        self.assertEqual(saved["cookie"], mock_server.GOOD_COOKIE)
        self.assertEqual(saved["account_name"], "工作号")
        self.assertNotIn("demo-uid-0001", saved["account_id"])  # a hash of it, not it
        self.assertEqual(self.conn.status({})["account"], "工作号")

    def test_nothing_secret_on_disk_in_logs_or_out(self):
        self.conn.store.db.execute("PRAGMA wal_checkpoint(FULL)")
        disk = self.db_bytes()
        out = [json.dumps(self.conn.inbox_collect({}), ensure_ascii=False),
               json.dumps(self.conn.archive_changes({"cursor": "", "limit": 500}), ensure_ascii=False),
               json.dumps(self.conn.status({}), ensure_ascii=False), "\n".join(self.hub.lines)]
        for name in ("traelite_status", "traelite_groups", "traelite_messages", "traelite_agents", "traelite_pending"):
            args = {"group_id": DM} if name == "traelite_messages" else {}
            out.append(self.conn.tools_call({"name": name, "args": args})["text"])
        out.append(json.dumps(self.conn.thread_page({"thread": "u:%s:g:%s" % (self.conn.hash, DM)}), ensure_ascii=False))
        text = "\n".join(out).encode()
        for s in SECRETS:
            self.assertNotIn(s, disk, s)
            self.assertNotIn(s, text, s)
        self.assertIn("[文件：结果.xlsx]".encode(), text)
        for line in self.hub.lines:
            self.assertNotIn("Cookie", line)
            self.assertNotIn("127.0.0.1:%d/api" % self.mock.port + "?", line)

    def test_files_are_private(self):
        self.assertEqual(os.stat(self.dir).st_mode & 0o777, 0o700)
        for name in os.listdir(self.dir):
            self.assertEqual(os.stat(os.path.join(self.dir, name)).st_mode & 0o777, 0o600, name)
        r = self.conn.store.one("PRAGMA journal_mode")[0]
        self.assertEqual(r, "wal")
        self.assertEqual(self.conn.store.one("PRAGMA secure_delete")[0], 1)

    def test_logout_deletes_the_secret(self):
        self.conn.logout({})
        self.assertIsNone(self.hub.secret)
        self.assertEqual(self.conn.status({})["state"], "not_signed_in")
        self.assertEqual(self.conn.inbox_collect({}), {"things": []})


class ToolsTest(Case):
    def setUp(self):
        super().setUp()
        self.login()
        self.round()

    def bad(self, name, args):
        with self.assertRaises(RpcError) as cm:
            self.conn.tools_call({"name": name, "args": args})
        self.assertEqual(cm.exception.code, "invalid_params", args)

    def test_strict_params(self):
        self.bad("traelite_status", {"x": 1})
        self.bad("traelite_groups", {"limit": 0})
        self.bad("traelite_groups", {"limit": 51})
        self.bad("traelite_groups", {"limit": "5"})
        self.bad("traelite_groups", {"pinned_only": "yes"})
        self.bad("traelite_groups", {"query": "x" * 101})
        self.bad("traelite_groups", {"cursor": "nope"})
        self.bad("traelite_messages", {})
        self.bad("traelite_messages", {"group_id": ""})
        self.bad("traelite_messages", {"group_id": "7200000000000000011", "before": "bad"})
        self.bad("traelite_agents", {"state": "sleeping"})
        self.bad("traelite_pending", {"limit": 101})
        self.bad("traelite_nope", {})
        with self.assertRaises(RpcError):
            self.conn.tools_call({"name": "traelite_groups", "args": []})

    def test_outputs_and_paging(self):
        g = self.tool("traelite_groups", limit=4)
        for k in ("schema_version", "generated_at", "last_sync", "stale"):
            self.assertIn(k, g)
        self.assertEqual(g["schema_version"], 1)
        self.assertTrue(g["has_more"])
        pinned = [i["is_pinned"] for i in g["items"]]
        self.assertEqual(pinned, sorted(pinned, reverse=True))
        rest = self.tool("traelite_groups", limit=50, cursor=g["next_cursor"])
        ids = [i["group_id"] for i in g["items"] + rest["items"]]
        self.assertEqual(len(ids), len(set(ids)))
        self.assertEqual(len(ids), self.conn.store.counts(self.conn.account)["groups"])
        item = g["items"][0]
        self.assertTrue(item["url"].startswith(self.mock.base_url + "/"))
        self.assertTrue(item["thread"].startswith("u:%s:g:" % self.conn.hash))
        self.assertEqual(self.tool("traelite_groups", query="甲·", limit=50)["items"][0]["title"][:2], "甲·")
        m = self.tool("traelite_messages", group_id="7200000000000000011", limit=4)
        older = self.tool("traelite_messages", group_id="7200000000000000011", limit=50, before=m["before"])
        both = [x["message_id"] for x in older["messages"] + m["messages"]]
        self.assertEqual(len(both), 10)
        self.assertEqual(len(set(both)), 10)
        self.assertIsNone(older["before"])
        st = self.tool("traelite_status")
        self.assertEqual(st["counts"]["agents"], 3)
        self.assertEqual(st["archive"]["ack_seq"], 0)
        self.assertGreater(st["archive"]["lag"], 0)
        a = self.tool("traelite_agents", limit=1)
        self.assertTrue(a["has_more"])
        self.assertEqual(self.tool("traelite_pending")["items"], [])
