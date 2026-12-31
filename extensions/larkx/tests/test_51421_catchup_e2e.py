"""End-to-end and concurrency regressions for the larkx long-connection / catch-up fix (#51421).

Covers:
* catch-up feed/gap/unpushed paths handing a fresh own /agent to the hub exactly once, with sign-in, freshness,
  recall/delete/timestamp/history and non-owner guards;
* the real RealBackend._receive_ws pipeline: immediate ACKs while downstream processing blocks, and clean task
  cancellation;
* a missed push followed by reconnect catch-up, including the live/catch-up race and repeated pulls;
* WAL concurrent external readers plus burst catch-up writes, and post-prune disk privacy on both .db and -wal.
"""
import asyncio
import contextlib
import os
import sqlite3
import sys
import tempfile
import threading
import time
import types
import unittest
from concurrent.futures import ThreadPoolExecutor
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from larkx_persona.connector import Connector  # noqa: E402
from larkx_persona.store import Store  # noqa: E402

from test_agent import ChannelHub  # noqa: E402
from test_connector import ME, Backend, assert_no_plaintext_on_disk, message  # noqa: E402
from test_ws_receive import (  # noqa: E402
    FakeClient, _backend, _fake_modules, _frame, _message_raw, _packet, _push_request, _text_content,
)


def own_agent_message(msg_id="m_agent", chat="c1", position=1, **overrides):
    m = message(msg_id, chat, position, sender=ME, kind="dm", text="/agent summarize this", at=time.time())
    m.update(overrides)
    return m


class CatchUpAgentTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.backend = Backend()
        self.hub = ChannelHub()
        self.store = Store(os.path.join(self.tmp.name, "larkx.db"))
        self.addCleanup(self.store.close)
        self.c = Connector(self.backend, self.store, self.hub)
        self.addCleanup(self.c.close)
        self.gen = 1
        self.c._signed_in = True
        self.c._account_id = ME
        self.c._account_gen = self.gen
        self.c._signed_in_at = time.time() - 1

    def wait_hub(self, timeout=3.0):
        self.assertTrue(self.hub.got.wait(timeout), "no channel.receive reached the hub")

    def test_feed_sync_triggers_fresh_own_agent_once(self):
        m = own_agent_message()
        self.backend.feed_cards = lambda **_: {
            "chats": [{"id": "c1", "kind": "dm", "last_position": 1, "unread": 0}],
            "messages": [m],
        }
        self.c._sync_feed_on_connect(generation=self.gen)
        self.wait_hub()
        self.assertEqual(len(self.hub.received), 1)
        self.assertEqual(self.hub.received[0]["message"]["id"], "m_agent")

    def test_gap_pull_triggers_fresh_own_agent(self):
        self.c.on_message(message("old", "c1", 1, sender="u_a", at=time.time() - 3600))
        m = own_agent_message(position=2)
        self.backend.older = {2: m}
        self.c._fetch_gap("c1", {"last_position": 2}, generation=self.gen)
        self.wait_hub()
        self.assertEqual([p["message"]["id"] for p in self.hub.received], ["m_agent"])

    def test_unpushed_pull_triggers_and_passes_generation(self):
        self.c.on_message(message("old", "c1", 1, sender="u_a", at=time.time() - 3600))
        m = own_agent_message(position=2)
        self.backend.older = {2: m}
        self.c._fetch_unpushed("c1", {"last_position": 2}, generation=self.gen)
        self.wait_hub()
        self.assertEqual(len(self.hub.received), 1)
        # A stale generation must not ingest or hand anything over.
        self.hub.received.clear()
        self.hub.got.clear()
        self.backend.older = {3: own_agent_message("m_stale", position=3)}
        self.c._fetch_unpushed("c1", {"last_position": 3}, generation=self.gen + 99)
        time.sleep(0.1)
        self.assertEqual(self.hub.received, [])

    def test_duplicate_pull_live_redelivery_and_repeated_maybe_agent_dispatch_once(self):
        m = own_agent_message("m_dup")
        self.backend.feed_cards = lambda **_: {
            "chats": [{"id": "c1", "kind": "dm", "last_position": 1, "unread": 0}],
            "messages": [m],
        }
        self.c._sync_feed_on_connect(generation=self.gen)
        self.wait_hub()
        # Second feed sync: the message is already stored, so on_message returns not-fresh.
        self.c._sync_feed_on_connect(generation=self.gen)
        # A live push of the same id loses the insert race and does not dispatch.
        self.c._on_live(m, generation=self.gen)
        # The shared entry's durable claim blocks a direct repeat even if freshness were bypassed.
        self.assertFalse(self.c._maybe_agent(m, generation=self.gen, account=ME))
        time.sleep(0.2)
        self.assertEqual(len(self.hub.received), 1)
        self.assertFalse(self.store.claim_send("agent:m_dup")[0])

    def test_live_and_catch_up_race_dispatches_exactly_once(self):
        m = own_agent_message("m_race")
        with ThreadPoolExecutor(max_workers=2) as pool:
            futures = [
                pool.submit(self.c._on_live, m, self.gen),
                pool.submit(self.c._ingest_catch_up_message, m, self.gen),
            ]
            for future in futures:
                future.result(timeout=5)
        self.wait_hub()
        time.sleep(0.1)
        self.assertEqual(len(self.hub.received), 1)

    def test_catch_up_guards_never_dispatch(self):
        signed_at = time.time()
        cases = [
            ("before_sign_in", {"at": signed_at - 60}, signed_at),
            ("older_than_fresh_window", {"at": time.time() - 601}, signed_at - 3600),
            ("at_missing", {"at_missing": True}, signed_at),
            ("recalled", {"recalled": True}, signed_at),
            ("deleted", {"deleted": True}, signed_at),
            ("history_only", {"history_only": True}, signed_at),
            ("visitor_dm", {"sender": "u_visitor"}, signed_at),
            ("trusted_sender", {"sender": "u_trusted_1"}, signed_at),
            ("non_agent_type", {"type": "FILE"}, signed_at),
        ]
        for index, (label, overrides, signed_in_at) in enumerate(cases):
            with self.subTest(label=label):
                self.c._signed_in_at = signed_in_at
                msg_id = "m_guard_%d" % index
                m = own_agent_message(msg_id, position=index + 1, **overrides)
                self.c._ingest_catch_up_message(m, generation=self.gen)
                time.sleep(0.05)
                self.assertEqual(self.hub.received, [], label)
                self.assertFalse(self.store.claimed("agent:" + msg_id), label)

    def test_account_generation_fence_blocks_cross_account_catch_up(self):
        m = own_agent_message("m_cross")
        self.backend.feed_cards = lambda **_: {
            "chats": [{"id": "c1", "kind": "dm", "last_position": 1, "unread": 0}],
            "messages": [m],
        }
        self.c._sync_feed_on_connect(generation=self.gen + 1)
        time.sleep(0.1)
        self.assertEqual(self.hub.received, [])

    def test_catch_up_preserves_hook_precedence_without_running_hook_or_agent(self):
        from larkx_persona.command_routes import CommandRoute
        from larkx_persona.hooks import Hooks

        posted = []
        self.c.hooks = Hooks(
            ("/todo",), "https://hooks.example.com/larkx",
            post=lambda url, body, headers, timeout: posted.append(body) or 200,
            sleep=lambda s: None,
        )
        self.c.command_threads = (CommandRoute(command="/todo", mode="global", group="todo-route"),)
        self.c.mention = True
        m = own_agent_message(
            "m_hook_overlap", text="/todo @me follow up",
            mentions=[{"id": ME, "name": "Me", "key": "@_user_1"}],
        )
        self.c._ingest_catch_up_message(m, generation=self.gen)
        time.sleep(0.1)
        self.assertEqual(self.hub.received, [])
        self.assertEqual(posted, [])
        self.assertFalse(self.store.claimed("agent:m_hook_overlap"))
        self.assertFalse(self.store.claimed("hook:m_hook_overlap"))

        # Without the overlapping hook, the same command route DOES dispatch on catch-up.
        self.c.hooks = None
        m_route_only = own_agent_message("m_route_only", position=2, text="/todo follow up")
        self.c._ingest_catch_up_message(m_route_only, generation=self.gen)
        self.wait_hub()
        self.assertEqual([p["message"]["id"] for p in self.hub.received], ["m_route_only"])


class SignedInBeginTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.backend = Backend()
        self.hub = ChannelHub()
        self.store = Store(os.path.join(self.tmp.name, "larkx.db"))
        self.addCleanup(self.store.close)
        self.c = Connector(self.backend, self.store, self.hub)
        self.addCleanup(self.c.close)
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])

    def test_begin_records_sign_in_time_and_feed_catch_up_triggers(self):
        self.assertGreater(self.c._signed_in_at, 0.0)
        generation = self.c._account_gen
        self.assertGreaterEqual(generation, 1)
        m = own_agent_message("m_login")
        self.backend.feed_cards = lambda **_: {
            "chats": [{"id": "c1", "kind": "dm", "last_position": 1, "unread": 0}],
            "messages": [m],
        }
        self.c.catch_up(generation=generation)
        self.assertTrue(self.hub.got.wait(3))
        self.assertEqual(len(self.hub.received), 1)
        # Reconnect does not call _begin: the sign-in timestamp survives, so a command sent in the disconnect window
        # still qualifies for catch-up.
        old_timestamp = self.c._signed_in_at
        self.c._on_link("up", generation=generation)
        self.assertIsNotNone(self.c._catch_thread)
        self.assertEqual(self.c._signed_in_at, old_timestamp)


class ScriptedWebSocket:
    def __init__(self, frames=(), *, hang_after=False):
        self._frames = list(frames)
        self._index = 0
        self.hang_after = hang_after
        self.exited = False

    async def __aenter__(self):
        return self

    async def __aexit__(self, *exc):
        self.exited = True
        return False

    def __aiter__(self):
        return self

    async def __anext__(self):
        if self._index < len(self._frames):
            frame = self._frames[self._index]
            self._index += 1
            await asyncio.sleep(0)
            return frame
        if self.hang_after:
            await asyncio.Event().wait()
        raise StopAsyncIteration


class SlowClient(FakeClient):
    def __init__(self):
        super().__init__()
        self.ack_monotonic = {}

    def build_ws_url(self):
        return "wss://example.invalid/ws"

    async def send_ack(self, ws, sid):
        self.acks.append(sid)
        self.ack_monotonic[sid] = time.monotonic()

    async def heartbeat_loop(self, ws):
        await asyncio.Event().wait()


def push_frame(msg_id, sid, *, at=None, text="/agent slow"):
    raw = _message_raw(
        msg_id, content=_text_content(text), from_id=ME, chat_id="c1", chat_type=2,
        position=1, create_time=int(at if at is not None else time.time()))
    body = _push_request([("k_" + msg_id, raw)])
    return _frame(_packet(6, body, sid=sid))


class WsReceiveDecouplingTest(unittest.TestCase):
    def _run(self, coro):
        return asyncio.run(coro)

    def test_acks_continue_while_processing_blocks_and_no_tasks_leak(self):
        frames = [push_frame("m1", "s1"), push_frame("m2", "s2"), push_frame("m3", "s3")]
        ws = ScriptedWebSocket(frames)
        client = SlowClient()
        entered = asyncio.Event()
        release = asyncio.Event()
        delivered = []
        modules, _, _ = _fake_modules()
        modules["websockets"] = types.SimpleNamespace(connect=lambda url: ws)
        rb = _backend()
        rb._auth.user_id = ME
        stop = threading.Event()

        async def received(norm):
            if norm["id"] == "m1":
                entered.set()
                await release.wait()
            delivered.append(norm["id"])

        async def scenario():
            with mock.patch.dict(sys.modules, modules):
                task = asyncio.ensure_future(rb._receive_ws(client, received, stop))
                await asyncio.wait_for(entered.wait(), timeout=3)
                # m1's downstream work is blocked; the receive task must still read and ack m2 and m3 immediately.
                await asyncio.sleep(0.15)
                self.assertEqual(client.acks, ["s1", "s2", "s3"])
                release.set()
                await asyncio.wait_for(task, timeout=3)
            self.assertEqual(delivered, ["m1", "m2", "m3"])
            leftovers = [t for t in asyncio.all_tasks() if t is not asyncio.current_task()]
            self.assertEqual(leftovers, [])

        self._run(scenario())

    def test_cancellation_leaves_no_tasks(self):
        ws = ScriptedWebSocket(hang_after=True)
        client = SlowClient()
        modules, _, _ = _fake_modules()
        modules["websockets"] = types.SimpleNamespace(connect=lambda url: ws)
        rb = _backend()
        rb._auth.user_id = ME
        stop = threading.Event()

        async def received(norm):
            pass

        async def scenario():
            with mock.patch.dict(sys.modules, modules):
                task = asyncio.ensure_future(rb._receive_ws(client, received, stop))
                await asyncio.sleep(0.1)
                task.cancel()
                with contextlib.suppress(asyncio.CancelledError):
                    await task
                await asyncio.sleep(0.05)
                leftovers = [t for t in asyncio.all_tasks() if t is not asyncio.current_task()]
                self.assertEqual(leftovers, [])

        self._run(scenario())

    def test_full_queue_drain_does_not_deadlock_on_consumer_auth_expired(self):
        from larkx_persona import real
        from test_ws_receive import FakeAuthExpired

        frames = [push_frame("m1", "s1"), push_frame("m2", "s2"), push_frame("m3", "s3")]
        ws = ScriptedWebSocket(frames)
        client = SlowClient()
        entered = asyncio.Event()
        release = asyncio.Event()
        modules, _, _ = _fake_modules()
        modules["websockets"] = types.SimpleNamespace(connect=lambda url: ws)
        rb = _backend()
        rb._auth.user_id = ME
        stop = threading.Event()

        async def received(norm):
            if norm["id"] == "m1":
                entered.set()
                await release.wait()
                raise FakeAuthExpired("expired while queue is full")

        async def scenario():
            with mock.patch.dict(sys.modules, modules), mock.patch.object(real, "WS_PACKET_QUEUE", 2):
                task = asyncio.ensure_future(rb._receive_ws(client, received, stop))
                await asyncio.wait_for(entered.wait(), timeout=3)
                # Let receive fill the bounded queue (m2, m3) and reach EOF while m1 is still blocked.
                await asyncio.sleep(0.15)
                self.assertEqual(client.acks, ["s1", "s2", "s3"])
                release.set()
                with self.assertRaises(FakeAuthExpired):
                    await asyncio.wait_for(task, timeout=3)
            leftovers = [t for t in asyncio.all_tasks() if t is not asyncio.current_task()]
            self.assertEqual(leftovers, [])

        self._run(scenario())


class ReconnectCatchUpE2ETest(unittest.TestCase):
    """Real Connector + real RealBackend._receive_ws + simulated Hub over a real WAL store."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.backend = Backend()
        self.hub = ChannelHub()
        self.store = Store(os.path.join(self.tmp.name, "larkx.db"))
        self.addCleanup(self.store.close)
        self.c = Connector(self.backend, self.store, self.hub)
        self.addCleanup(self.c.close)
        self.gen = 1
        self.c._signed_in = True
        self.c._account_id = ME
        self.c._account_gen = self.gen
        self.c._signed_in_at = time.time() - 1

    def _ws_session(self, frames):
        ws = ScriptedWebSocket(frames)
        client = SlowClient()
        modules, _, _ = _fake_modules()
        modules["websockets"] = types.SimpleNamespace(connect=lambda url: ws)
        rb = _backend()
        rb._auth.user_id = ME
        stop = threading.Event()

        async def received(norm):
            await asyncio.to_thread(self.c._on_live, norm)

        async def run():
            with mock.patch.dict(sys.modules, modules):
                await rb._receive_ws(
                    client, received, stop,
                    on_link_up=lambda: self.c._on_link("up", generation=self.gen))
            self.c._on_link("down", generation=self.gen)

        asyncio.run(run())
        return ws

    def test_missed_push_is_recovered_by_reconnect_catch_up_once(self):
        m = own_agent_message("m_missed")
        self.backend.feed_cards = lambda **_: {
            "chats": [{"id": "c1", "kind": "dm", "last_position": 1, "unread": 0}],
            "messages": [m],
        }
        # First connection comes up and drops with no push: the command was missed.
        self._ws_session([])
        # Its "up" already scheduled catch-up; wait for the hub hand-over and the catch worker to finish.
        self.assertTrue(self.hub.got.wait(3), "catch-up did not hand the missed command to the hub")
        self.c._catch_queue.join()
        self.assertEqual(len(self.hub.received), 1)
        self.assertEqual(self.hub.received[0]["message"]["id"], "m_missed")

        # Reconnect with the same message delivered live now: dedup must keep exactly one hand-over.
        self.hub.got.clear()
        self._ws_session([push_frame("m_missed", "s_live")])
        self.c._catch_queue.join()
        # A second catch-up pass (feed + gap) and a direct catch-up call must not re-dispatch.
        self.c.catch_up(generation=self.gen)
        self.c._fetch_gap("c1", {"last_position": 1}, generation=self.gen)
        time.sleep(0.2)
        self.assertEqual(len(self.hub.received), 1)
        self.assertFalse(self.store.claim_send("agent:m_missed")[0])

    def test_reconnect_up_event_fires_only_after_handshake(self):
        events = []

        class ConnectFailWS(ScriptedWebSocket):
            async def __aenter__(self):
                raise ConnectionError("SECRET_HANDSHAKE_FAILED")

        modules, _, _ = _fake_modules()
        modules["websockets"] = types.SimpleNamespace(connect=lambda url: ConnectFailWS([]))
        rb = _backend()
        stop = threading.Event()

        async def run():
            with mock.patch.dict(sys.modules, modules):
                with self.assertRaises(ConnectionError):
                    await rb._receive_ws(
                        SlowClient(), lambda msg: None, stop,
                        on_link_up=lambda: events.append("up"))

        asyncio.run(run())
        self.assertEqual(events, [])


class WalConcurrencyTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = os.path.join(self.tmp.name, "larkx.db")
        self.store = Store(self.path)
        self.addCleanup(self.store.close)
        self.backend = Backend()
        self.hub = ChannelHub()
        self.c = Connector(self.backend, self.store, self.hub)
        self.addCleanup(self.c.close)
        self.c._signed_in = True
        self.c._account_id = ME
        self.c._account_gen = 1
        self.c._signed_in_at = time.time() - 1
        self.errors = []
        self.reader_stop = threading.Event()

    def _external_reader(self):
        conn = sqlite3.connect(self.path, timeout=5.0)
        conn.execute("PRAGMA busy_timeout=5000")
        try:
            while not self.reader_stop.is_set():
                conn.execute("SELECT COUNT(*) FROM messages").fetchone()
                conn.execute("SELECT id, text FROM messages LIMIT 20").fetchall()
                conn.execute("SELECT id, kind, last_at FROM chats").fetchall()
        except sqlite3.Error as error:
            self.errors.append("reader: %s" % error)
        finally:
            conn.close()

    def test_concurrent_readers_and_burst_catch_up_writes_never_locked(self):
        readers = [threading.Thread(target=self._external_reader, daemon=True) for _ in range(4)]
        for t in readers:
            t.start()

        expected_ids = set()
        try:
            for batch in range(10):
                messages = []
                for i in range(100):
                    msg_id = "w%d_%d" % (batch, i)
                    expected_ids.add(msg_id)
                    messages.append(
                        message(msg_id, "c%d" % (i % 3), batch * 100 + i + 1,
                                sender="u_other", kind="group", at=time.time())
                    )

                def feed_cards(*args, _messages=messages, **kwargs):
                    return {
                        "chats": [{"id": "c%d" % c, "kind": "group", "last_position": 0,
                                   "unread": 0, "mute": "unknown"} for c in range(3)],
                        "messages": _messages,
                    }

                self.backend.feed_cards = feed_cards
                self.c._sync_feed_on_connect(generation=1)
                # In-process inbox/store readers share the locked connection.
                self.store.search_messages("w")
                self.store.chats(50)
        finally:
            self.reader_stop.set()
            for t in readers:
                t.join(5)

        self.assertEqual(self.errors, [])
        # Every burst message landed with no dropped writes.
        stored_rows = self.store._all("SELECT id FROM messages")
        stored_ids = {row["id"] for row in stored_rows}
        self.assertEqual(len(stored_ids), 1000)
        self.assertEqual(stored_ids, expected_ids)
        self.assertEqual(self.store.newest_position("c0"), 1000)
        self.assertEqual(self.store.newest_position("c1"), 998)
        self.assertEqual(self.store.newest_position("c2"), 999)

        # Prune old rows and verify no deleted plaintext remains in either the main file or the WAL sidecar.
        secret = "CONCURRENT_WAL_PRUNE_SENTINEL_51421"
        self.store.upsert_message(
            message("old_secret", "cold", 1, sender="u_other", text=secret,
                    at=time.time() - 9 * 86400), "u_other", False)
        self.store.prune(time.time() - 7 * 86400)
        self.assertFalse(self.store.wal_checkpoint_pending)
        assert_no_plaintext_on_disk(self, self.path, secret)

    def test_busy_wal_checkpoint_marks_pending_and_recovers_after_reader_closes(self):
        secret = "BUSY_WAL_CHECKPOINT_SENTINEL_51783"
        self.store.upsert_message(
            message("old_busy", "cold", 1, sender="u_other", text=secret,
                    at=time.time() - 9 * 86400), "u_other", False)
        # Keep busy_timeout short so the blocking reader triggers a real busy=1 checkpoint quickly.
        self.store._db.execute("PRAGMA busy_timeout = 50")
        blocker = sqlite3.connect(self.path, isolation_level=None)
        try:
            blocker.execute("BEGIN")
            blocker.execute("SELECT COUNT(*) FROM messages").fetchone()
            gone = self.store.prune(time.time() - 7 * 86400)
            self.assertEqual(gone, 1)
            self.assertTrue(self.store.wal_checkpoint_pending)
            # While the reader holds its snapshot, retrying still reports pending.
            self.assertFalse(self.store.flush_wal_checkpoint())
            self.assertTrue(self.store.wal_checkpoint_pending)
            blocker.execute("ROLLBACK")
        finally:
            blocker.close()

        # Once the reader releases its snapshot, Connector._prune() flushes the pending checkpoint immediately
        # without waiting for PRUNE_SECONDS and wipes the WAL sidecar cleanly.
        self.c._last_prune = time.time()
        self.c._prune()
        self.assertFalse(self.store.wal_checkpoint_pending)
        assert_no_plaintext_on_disk(self, self.path, secret)


if __name__ == "__main__":
    unittest.main()
