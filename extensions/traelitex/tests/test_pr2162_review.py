"""Regression coverage for the post-merge review findings on PR #2162."""
from unittest import mock

from helpers import Case
from traelite_persona import actions as actions_mod
from traelite_persona.threads import group_thread, parse_group_thread

GID = "7200000000000000099"
DM = "7300000000000000099"
AGENT = "6100000000000000099"
TOPIC_A = "topic-a"
TOPIC_B = "topic-b"


class ReviewCase(Case):
    config = {"inbox_mode": "all", "message_retention_days": 1}

    def setUp(self):
        super().setUp()
        self.assertTrue(self.login()["done"])
        self.acct = self.conn.account
        self.h = self.conn.hash
        self.add_group(GID)

    def add_group(self, gid, is_dm=0):
        now = self.clock()
        with self.conn.store.tx() as db:
            db.execute(
                "INSERT OR IGNORE INTO groups(account_id,group_id,title,workspace_id,workspace_name,claw_id,"
                "is_project,is_agent_dm,in_scope,created_at_ms,updated_at_ms) VALUES(?,?,?,?,?,?,1,?,1,?,?)",
                (self.acct, gid, "合成群 " + gid, "workspace-review", "合成工作空间", AGENT, is_dm, now, now))

    def add_message(self, mid, text="synthetic message", group=GID, topic="", mine=0, mentioned=0,
                    mentioned_all=0, sender_kind="agent", sent_at=None, discovery="live"):
        at = self.clock() if sent_at is None else sent_at
        sender_id = "self-user" if mine else (AGENT if sender_kind == "agent" else "member-review")
        row = {"message_id": mid, "thread_id": topic, "parent_id": "", "sender_id": sender_id,
               "sender_name": "synthetic sender", "sender_kind": sender_kind, "mine": mine,
               "mentioned": mentioned, "mentioned_all": mentioned_all, "type": "TEXT",
               "message_type": "reply", "text": text, "sent_at_ms": at,
               "upstream_position": str(at), "url": "", "extra_json": "{}"}
        with self.conn.store.tx() as db:
            seqs = self.conn.store.insert_messages(db, self.acct, group, [row], discovery, self.clock())
        self.assertTrue(seqs, "message inserted: " + mid)
        return seqs[0]

    def add_attachment(self, mid, group=GID, topic=""):
        with self.conn.store.tx() as db:
            db.execute(
                "INSERT INTO attachments(account_id,group_id,thread_id,message_id,owner_message_id,ordinal,key,"
                "kind,name,mime,size,downloadable,is_reference,source,inline_index,sent_at_ms) "
                "VALUES(?,?,?,?,?,0,'file-review','file','review.txt','text/plain',12,1,0,'file',-1,?)",
                (self.acct, group, topic, mid, mid, self.clock()))

    def things_by_topic(self):
        out = {}
        for thing in self.conn.inbox_collect({})["things"]:
            parsed = parse_group_thread(thing["thread"], self.h)
            if parsed is not None and parsed[0] == GID:
                out[parsed[1]] = thing
        return out

    def open_state(self, topic, at):
        thread = group_thread(self.h, GID, topic)
        with self.conn.store.tx() as db:
            self.conn._inbox_open(db, thread, "group", "m:review", at, self.clock())
        return thread

    def state(self, thread):
        return self.conn.store.one("SELECT * FROM inbox_state WHERE account_id=? AND thread=?",
                                   (self.acct, thread))


class TopicInboxTest(ReviewCase):
    def test_topics_aggregate_settle_page_and_reply_independently(self):
        base = self.clock() - 10000
        self.add_message("a-old", "ALPHA context only", topic=TOPIC_A, sent_at=base)
        self.add_message("a-new", "ALPHA newest", topic=TOPIC_A, mentioned=1, sent_at=base + 1000)
        self.add_message("b-old", "BETA older", topic=TOPIC_B, sent_at=base + 1500)
        self.add_message("b-new", "BETA newest", topic=TOPIC_B, mentioned=1, sent_at=base + 2000)
        self.add_message("main-new", "MAIN context only", sent_at=base + 3000)

        things = self.things_by_topic()
        self.assertEqual(set(things), {"", TOPIC_A, TOPIC_B})
        self.assertIn("ALPHA newest", things[TOPIC_A]["context"])
        self.assertNotIn("BETA", things[TOPIC_A]["context"])
        self.assertNotIn("MAIN", things[TOPIC_A]["context"])
        self.assertIn("BETA newest", things[TOPIC_B]["context"])
        self.assertNotIn("ALPHA", things[TOPIC_B]["context"])
        self.assertNotIn("MAIN", things[TOPIC_B]["context"])
        self.assertIn("MAIN context only", things[""]["context"])
        self.assertNotIn("ALPHA", things[""]["context"])

        thread_a = group_thread(self.h, GID, TOPIC_A)
        thread_b = group_thread(self.h, GID, TOPIC_B)
        thread_main = group_thread(self.h, GID)

        # The owner reply in A settles A only; B and the main conversation stay open.
        self.add_message("owner-a", "done in A", topic=TOPIC_A, mine=1, sender_kind="person",
                         sent_at=base + 4000)
        after_reply = self.things_by_topic()
        self.assertEqual(after_reply[TOPIC_A]["done"], "replied")
        self.assertNotIn("done", after_reply[TOPIC_B])
        self.assertNotIn("done", after_reply[""])
        self.assertEqual(self.state(thread_a)["is_open"], 0)
        self.assertEqual(self.state(thread_b)["is_open"], 1)
        self.assertEqual(self.state(thread_main)["is_open"], 1)
        self.assertEqual(self.conn.inbox_settle({"threads": [thread_a]})["settled"],
                         {thread_a: "replied"})

        captured = []

        class FakeWriteClient:
            def __init__(self, client):
                self.client = client

            def chat(self, session_id, text, conversation_id="", reference_message_id=""):
                captured.append((session_id, text, conversation_id))
                return {"message_id": "synthetic-write"}

        with mock.patch.object(actions_mod, "WriteClient", FakeWriteClient):
            self.conn.inbox_reply({"thread": thread_b, "text": "reply inside B", "client_id": "topic-b"})
        self.assertEqual(captured, [(GID, "reply inside B", TOPIC_B)])

        # Topic pages stay inside their topic and preserve before-pagination.
        first = self.conn.thread_page({"thread": thread_b, "limit": 1})
        self.assertEqual([m["id"] for m in first["messages"]], ["b-new"])
        self.assertIn("before", first)
        second = self.conn.thread_page({"thread": thread_b, "before": first["before"], "limit": 1})
        self.assertEqual([m["id"] for m in second["messages"]], ["b-old"])
        self.assertNotIn("before", second)

        # The legacy group-level page still reads the whole session; topic pages are exact.
        main_page = self.conn.thread_page({"thread": thread_main, "limit": 50})
        main_ids = [m["id"] for m in main_page["messages"]]
        self.assertIn("main-new", main_ids)
        self.assertIn("a-new", main_ids)
        self.assertIn("b-new", main_ids)


class InboxWireFieldsTest(ReviewCase):
    def test_direct_mention_and_full_last_text(self):
        long_text = "keyword-" + "x" * 300
        self.add_message("direct", long_text, topic=TOPIC_A, mentioned=1, sent_at=self.clock() - 1000)
        thing = self.things_by_topic()[TOPIC_A]
        self.assertIs(thing["mentioned"], True)
        self.assertEqual(thing["last_text"], long_text[:4000])
        self.assertGreater(len(thing["last_text"]), 200)
        self.assertEqual(len(thing["preview"]), 200)

    def test_at_all_is_not_a_direct_mention_and_empty_text_omits_last_text(self):
        self.add_message("all-only", "everyone please read", topic=TOPIC_A, mentioned_all=1,
                         sent_at=self.clock() - 1000)
        self.add_message("empty-text", "", topic=TOPIC_B, mentioned=1, sent_at=self.clock() - 900)
        things = self.things_by_topic()
        self.assertEqual(things[TOPIC_A]["kind"], "mention")
        self.assertNotIn("mentioned", things[TOPIC_A])
        self.assertNotIn("last_text", things[TOPIC_B])


class ArchiveFieldsTest(ReviewCase):
    def test_sender_types_and_agent_dm_bot_flag(self):
        self.add_message("agent-message", "from agent", sender_kind="agent")
        self.add_message("person-message", "from person", sender_kind="person", mine=1)
        self.add_message("system-message", "system notice", sender_kind="system")
        self.add_message("unknown-message", "unknown sender", sender_kind="future-class")
        self.add_group(DM, is_dm=1)
        self.add_message("dm-agent", "agent dm", group=DM, sender_kind="agent")

        result = self.conn.archive_changes({"cursor": "", "limit": 100})
        batches = {b["chat"]["id"].split(":", 1)[1]: b for b in result["batches"]}
        group_batch = batches[GID]
        by_id = {m["id"]: m for m in group_batch["messages"]}
        self.assertEqual(by_id["agent-message"]["sender_type"], "agent")
        self.assertEqual(by_id["person-message"]["sender_type"], "user")
        self.assertNotIn("sender_type", by_id["system-message"])
        self.assertNotIn("sender_type", by_id["unknown-message"])

        dm_chat = batches[DM]["chat"]
        self.assertEqual(dm_chat["kind"], "dm")
        self.assertIs(dm_chat["bot"], True)


class RetentionGuardTest(ReviewCase):
    def _old_message(self, mid, topic=""):
        old = self.clock() - 2 * 86400000
        seq = self.add_message(mid, "old " + mid, topic=topic, sent_at=old)
        self.add_attachment(mid, topic=topic)
        return seq

    def _ack_all(self):
        with self.conn.store.tx() as db:
            self.conn.store.set_meta("archive_ack_seq:" + self.acct, self.conn.store.max_seq(self.acct), db)

    def _count(self, sql, args=()):
        return self.conn.store.one(sql, args)[0]

    def test_open_topic_keeps_only_that_topic_and_its_attachments_until_closed(self):
        self._old_message("old-main")
        self._old_message("old-a", TOPIC_A)
        self._old_message("old-b", TOPIC_B)
        self._ack_all()
        thread_a = self.open_state(TOPIC_A, self.clock() - 86400000)

        self.conn.syncer.cleanup()
        self.assertEqual([r[0] for r in self.conn.store.all(
            "SELECT message_id FROM messages WHERE account_id=? ORDER BY message_id", (self.acct,))], ["old-a"])
        self.assertEqual(self._count("SELECT COUNT(*) FROM attachments WHERE account_id=?", (self.acct,)), 1)

        with self.conn.store.tx() as db:
            db.execute("UPDATE inbox_state SET is_open=0 WHERE thread=?", (thread_a,))
        self.conn.syncer.cleanup()
        self.assertEqual(self._count("SELECT COUNT(*) FROM messages WHERE account_id=?", (self.acct,)), 0)
        self.assertEqual(self._count("SELECT COUNT(*) FROM attachments WHERE account_id=?", (self.acct,)), 0)

    def test_open_group_state_keeps_the_group_until_closed(self):
        self._old_message("old-main")
        self._old_message("old-a", TOPIC_A)
        self._ack_all()
        thread = self.open_state("", self.clock() - 86400000)

        # An open legacy group state still protects topics that have never been split out.
        self.conn.syncer.cleanup()
        self.assertEqual(self._count("SELECT COUNT(*) FROM messages WHERE account_id=?", (self.acct,)), 2)
        self.assertEqual(self._count("SELECT COUNT(*) FROM attachments WHERE account_id=?", (self.acct,)), 2)

        # Once A has its own closed state, the still-open main thread no longer retains A.
        thread_a = self.open_state(TOPIC_A, self.clock() - 86400000)
        with self.conn.store.tx() as db:
            db.execute("UPDATE inbox_state SET is_open=0 WHERE thread=?", (thread_a,))
        self.conn.syncer.cleanup()
        self.assertEqual([r[0] for r in self.conn.store.all(
            "SELECT message_id FROM messages WHERE account_id=? ORDER BY message_id", (self.acct,))], ["old-main"])
        self.assertEqual(self._count("SELECT COUNT(*) FROM attachments WHERE account_id=?", (self.acct,)), 1)

        with self.conn.store.tx() as db:
            db.execute("UPDATE inbox_state SET is_open=0 WHERE thread=?", (thread,))
        self.conn.syncer.cleanup()
        self.assertEqual(self._count("SELECT COUNT(*) FROM messages WHERE account_id=?", (self.acct,)), 0)
        self.assertEqual(self._count("SELECT COUNT(*) FROM attachments WHERE account_id=?", (self.acct,)), 0)
