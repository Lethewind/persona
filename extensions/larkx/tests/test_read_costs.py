"""What inbox and archive polls read from the store, and that their answers match the queries that read whole rows."""
import json
import os
import random
import sqlite3
import sys
import tempfile
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from larkx_persona import store as store_mod  # noqa: E402
from larkx_persona.connector import ARCHIVE_ROWS, CONTEXT_LINES, Connector  # noqa: E402
from larkx_persona.store import Store  # noqa: E402
from test_connector import ME, Backend, Hub  # noqa: E402

EXCLUDED = "chat-5"


def full_topics(store, chat, since, limit):
    """Store.inbox_topics as it was when it read whole rows."""
    rows = store._all(
        """
        WITH scoped AS (
            SELECT m.seq, m.position, m.at,
                CASE WHEN m.root NOT IN ('', '0') THEN m.root
                     WHEN EXISTS (SELECT 1 FROM messages AS reply
                                  WHERE reply.history_only = 0 AND reply.chat = m.chat AND reply.root = m.id
                                    AND reply.root NOT IN ('', '0') AND reply.type != 'SYSTEM') THEN m.id
                     ELSE '' END AS topic
            FROM messages AS m WHERE m.history_only = 0 AND m.chat = ? AND m.at >= ? AND m.type != 'SYSTEM'
        ), ranked AS (
            SELECT seq, topic, ROW_NUMBER() OVER (
                PARTITION BY topic ORDER BY at DESC, seq DESC
            ) AS rank FROM scoped
        )
        SELECT messages.*, ranked.topic FROM ranked JOIN messages USING (seq)
        WHERE ranked.rank <= ? ORDER BY ranked.topic, ranked.rank DESC
        """, chat, since, limit)
    topics = {}
    for row in rows:
        topic = row.pop("topic")
        topics.setdefault(topic, []).append(store_mod._message(row))
    return topics


def full_page(c, p):
    """Connector.archive_changes as it was when it read ARCHIVE_ROWS rows for every page, without its side effects."""
    cursor = p.get("cursor") or ""
    limit = int(p.get("limit") or 20)
    seq = int(cursor) if cursor else 0
    rows = [store_mod._message(r) for r in c.store._all(
        "SELECT * FROM messages WHERE history_only = 0 AND seq > ? ORDER BY seq LIMIT ?", seq, ARCHIVE_ROWS)]
    batches, order, more = {}, [], len(rows) == ARCHIVE_ROWS
    for m in rows:
        if m["chat"] not in batches:
            if len(batches) == limit:
                more = True
                break
            batches[m["chat"]] = []
            order.append(m["chat"])
        seq = m["seq"]
        if m["type"] != "SYSTEM" and m["at"] and (m["text"] or m["media"]):
            batches[m["chat"]].append(m)
    active = [c_ for c_ in order if batches[c_] and not c._is_excluded(c_)]
    return {"batches": [c._batch(c_, batches[c_]) for c_ in active], "next": str(seq) if seq else "", "more": more}


def insert(store, table, rows):
    store._db.executemany("INSERT INTO %s (%s) VALUES (%s)" % (
        table, ", ".join(rows[0]), ", ".join("?" * len(rows[0]))), [tuple(r.values()) for r in rows])
    store._db.commit()


def fill(rng, store, count, chats, run=1):
    """count messages in runs of about run per chat, with every column set and many equal times."""
    now, rows, said, chat = time.time(), [], {}, 0
    for i in range(count):
        if rng.random() < 1 / run:
            chat = rng.randrange(chats)
        ids = said.setdefault(chat, [])
        root = rng.choice(ids) if ids and rng.random() < .4 else rng.choice(("", "", "", "0", "gone-1"))
        sender = rng.choice((ME, "user-1", "user-2", "user-3", ""))
        mentions = [{"id": rng.choice((ME, "all", "user-4", "")), "label": rng.choice(("user-4", "A：B", ""))}
                    for _ in range(rng.choice((0, 0, 0, 1, 2)))]
        rows.append({
            "id": "msg-%d" % i, "chat": "chat-%d" % chat, "position": rng.choice((-3, 0)) if root else i + 1,
            "sender": sender, "sender_name": rng.choice((sender, sender, "A：B（C）", "@所有人 x")),
            "mine": int(sender == ME), "type": rng.choice(("TEXT", "TEXT", "POST", "IMAGE", "SYSTEM")),
            "text": rng.choice(("", "[图片]", "text %d" % i, "text %d\nsecond line" % i)),
            "at": rng.choice((0, *[now - 7000 * rng.randrange(60) for _ in range(12)])),
            "root": root, "parent": rng.choice(("", root, "msg-%d" % rng.randrange(count))),
            "at_me": int(rng.random() < .1), "at_all": int(rng.random() < .1),
            "sender_type": rng.choice(("", "user", "bot")), "recalled": int(rng.random() < .1),
            "deleted": int(rng.random() < .1),
            "media": json.dumps([{"kind": "image", "ref": "k%d" % i, "name": "图.png"}] if rng.random() < .2 else []),
            "mentions": json.dumps(mentions, ensure_ascii=False), "markdown": rng.choice(("", "**text** %d" % i)),
            "parts": json.dumps([{"type": "text", "text": "text %d" % i}] if rng.random() < .2 else []),
            "in_topic": int(bool(root)), "history_only": int(rng.random() < .1), "said_kind": "",
            "at_missing": int(rng.random() < .1)})
        ids.append("msg-%d" % i)
    insert(store, "messages", rows)
    insert(store, "chats", [{
        "id": "chat-%d" % n, "name": rng.choice(("", "group %d" % n)), "kind": ("group", "dm", "group", "bot")[n % 4],
        "last_at": now - n, "mute": rng.choice(("normal", "normal", "muted", "unknown")), "checked_at": now,
        "bot": int(rng.random() < .1), "topic": int(rng.random() < .2), "collapsed": int(rng.random() < .2),
        "done": int(rng.random() < .1), "unread": rng.randrange(3), "read_position": rng.randrange(count)}
        for n in range(chats)])
    for r in rows:
        if not r["mine"]:
            store.set_owner_reactions(r["id"], rng.choice(([], [], ["OK"], ["THUMBSUP"])), now, account=ME)


class ReadCosts(unittest.TestCase):
    def connector(self, seed, count, chats, run=1):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        c = Connector(Backend(), Store(os.path.join(folder.name, "larkx.db")), Hub())
        self.addCleanup(c.close)
        fill(random.Random(seed), c.store, count, chats, run)
        c._signed_in, c._account_id, c._last_prune = True, ME, time.time()
        c.inbox_triage_chats = {"chat-2"}
        c._is_excluded = lambda chat, kind="": chat == EXCLUDED
        return c

    def assertSame(self, got, want):
        """Equal as JSON, which tells 1 from true and keeps the order of keys."""
        self.assertEqual(json.dumps(got, ensure_ascii=False), json.dumps(want, ensure_ascii=False))

    def test_topics_hold_the_same_messages_in_the_same_order(self):
        for seed in range(12):
            store = self.connector(seed, 150, 4).store
            for chat in ("chat-0", "chat-1", "chat-2", "chat-3", "chat-9"):
                for since, limit in ((0, 1), (0, CONTEXT_LINES), (time.time() - 200000, 3), (0, 500)):
                    got, want = (read(chat, since, limit) for read in (
                        store.inbox_topics, lambda *a: full_topics(store, *a)))
                    self.assertSame(got, {topic: [{k: m[k] for k in got[topic][0]} for m in rows]
                                          for topic, rows in want.items()})

    def test_inbox_items_match_those_made_from_whole_rows(self):
        seen = set()
        for seed in range(25):
            c = self.connector(seed, 160, 8)
            got = c.inbox_collect({})
            with mock.patch.object(c.store, "inbox_topics", lambda *a: full_topics(c.store, *a)):
                want = c.inbox_collect({})
            self.assertSame(got, want)
            for thing in got["things"]:
                seen.add(thing["kind"])
                answer = thing.get("owner_response", {})
                seen.add((answer.get("kind"), "on" in answer))
                seen.update(mark for mark in ("（@了我）", "（@所有人）", "（提及他人") if mark in thing.get("context", ""))
        self.assertLessEqual({"dm", "group", "mention", "bot", ("reply", True), ("reply", False), ("reaction", True),
                              "（@了我）", "（@所有人）", "（提及他人"}, seen)

    def test_an_inbox_poll_leaves_the_large_columns_of_group_messages_unread(self):
        c, read = self.connector(1, 60, 1), set()

        def saw(action, table, column, *_):
            if action == sqlite3.SQLITE_READ and table == "messages":
                read.add(column)
            return sqlite3.SQLITE_OK

        c.store._db.set_authorizer(saw)
        c.inbox_collect({})
        self.assertIn("text", read)
        self.assertFalse(read & {"media", "parts", "markdown"})

    def test_archive_pages_match_those_cut_from_500_rows(self):
        for seed, (chats, run) in enumerate([(1, 1), (3, 1), (8, 1), (40, 1), (40, 3), (40, 10), (200, 1), (30, 200)]):
            rng = random.Random(seed)
            c = self.connector(seed, 1100, chats, run)
            pages = [(cursor, limit) for cursor in ("", "0", "-4", "590", "1099", "1100", "5000")
                     for limit in (None, 1, 20)]
            pages += [(str(rng.randrange(1100)), limit) for limit in (0, "0", -1, -20, 2, "3", 7, 39, 40, 41, 500, 10 ** 9)]
            for cursor, limit in pages:
                with self.subTest(seed=seed, cursor=cursor, limit=limit):
                    p = {"cursor": cursor, "limit": limit}
                    self.assertSame(c.archive_changes(p), full_page(c, p))

    def test_following_next_matches_page_by_page(self):
        c, cursor, more, pages = self.connector(3, 1100, 40, 2), "", True, 0
        while more:
            p = {"cursor": cursor, "limit": 5}
            got = c.archive_changes(p)
            self.assertSame(got, full_page(c, p))
            cursor, more, pages = got["next"], got["more"], pages + 1
        self.assertGreater(pages, 50)

    def test_pages_around_exactly_500_rows(self):
        for count, other, limit, want in (
                (499, None, 1, ("499", False)), (500, None, 1, ("500", True)), (501, None, 1, ("500", True)),
                (499, 499, 1, ("498", True)), (500, 500, 1, ("499", True)), (501, 501, 1, ("500", True)),
                (500, 500, 2, ("500", True)), (499, 499, 2, ("499", False)), (500, 500, -1, ("500", True))):
            with self.subTest(count=count, other=other, limit=limit):
                c = self.connector(0, count, 1)
                c.store._db.execute("UPDATE messages SET history_only = 0")
                c.store._db.execute("UPDATE messages SET chat = 'chat-other' WHERE seq = ?", (other,))
                c.store._db.commit()
                p = {"limit": limit}
                got = c.archive_changes(p)
                self.assertEqual((got["next"], got["more"]), want)
                self.assertSame(got, full_page(c, p))

    def test_a_page_reads_no_further_than_the_first_chat_it_leaves_out(self):
        c = self.connector(0, 900, 1)
        c.store._db.execute("UPDATE messages SET history_only = 0, chat = 'chat-' || (seq % 100)")
        c.store._db.commit()
        with mock.patch.object(store_mod, "_message", side_effect=store_mod._message) as decoded:
            c.archive_changes({"limit": 20})
        self.assertEqual(decoded.call_count, 21)
        fetched = []
        c.store._db.row_factory = lambda cursor, values: fetched.append(1) or sqlite3.Row(cursor, values)
        c.store.after(0, ARCHIVE_ROWS, 20)
        self.assertEqual(len(fetched), 21)

    def test_a_page_cut_short_leaves_no_statement_open(self):
        c = self.connector(0, 900, 40)
        self.assertTrue(c.archive_changes({"limit": 2})["more"])
        c.store.set_meta("written", "after the page")
        self.assertEqual(c.store._db.execute("PRAGMA wal_checkpoint(TRUNCATE)").fetchone()[0], 0)
        self.assertEqual(os.path.getsize(c.store._db.execute("PRAGMA database_list").fetchone()[2] + "-wal"), 0)


if __name__ == "__main__":
    unittest.main()
