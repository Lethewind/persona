"""Unit tests for larkx graceful drain RPC and durable pending /agent handover recovery."""
import base64
import json
import os
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from larkx_persona import connector as connector_mod  # noqa: E402
from larkx_persona.connector import AGENT_FRESH_SECONDS, Connector  # noqa: E402
from larkx_persona.main import Plugin  # noqa: E402
from larkx_persona.store import Store  # noqa: E402
from larkx_persona.wire import RpcError  # noqa: E402

from test_agent import ChannelHub  # noqa: E402
from test_connector import ME, Backend, message  # noqa: E402


def _fresh_agent_msg(msg_id="m_agent_1", chat="c1", position=1, text="/agent check this", at=None, sender=ME):
    return message(
        msg_id, chat, position, sender=sender, kind="dm", text=text,
        at=time.time() if at is None else at,
    )


class DrainProtocolTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.manifest = {
            "id": "larkx",
            "version": "0.33.2",
            "contributes": {},
        }
        self.backend = Backend()
        self.hub = ChannelHub()

    def _make_plugin(self):
        plugin = Plugin(self.manifest, lambda data_dir, region: self.backend)
        plugin.peer = self.hub
        plugin.initialize({
            "protocol": 1,
            "extension": {"data_dir": self.tmp.name},
            "config": {},
        })
        self.addCleanup(plugin.connector.close)
        plugin.connector._signed_in = True
        plugin.connector._account_id = ME
        plugin.connector._account_gen = 1
        plugin.connector._signed_in_at = time.time() - 1
        return plugin

    def test_drain_requires_initialize(self):
        plugin = Plugin(self.manifest, lambda data_dir, region: self.backend)
        with self.assertRaises(RpcError) as ctx:
            plugin.handle("drain", {"action": "drain"})
        self.assertEqual(ctx.exception.code, "not_initialized")

    def test_idle_drain_status_and_resume_via_plugin_rpc(self):
        plugin = self._make_plugin()
        res = plugin.handle("drain", {"action": "status"})
        self.assertEqual(res["drained"], False)
        self.assertEqual(res["safe_to_cutover"], True)
        self.assertEqual(res["committing"], False)
        self.assertEqual(res["resumed"], False)

        start = time.monotonic()
        res = plugin.handle("drain", {"action": "drain", "timeout_ms": 5000, "reason": "manager_shutdown"})
        elapsed = time.monotonic() - start
        self.assertLess(elapsed, 0.5)
        self.assertTrue(res["drained"])
        self.assertTrue(res["safe_to_cutover"])
        self.assertFalse(res["committing"])
        self.assertFalse(res["resumed"])

        status = plugin.handle("drain", {"action": "status"})
        self.assertTrue(status["drained"])
        self.assertTrue(status["safe_to_cutover"])

        resumed = plugin.handle("drain", {"action": "resume"})
        self.assertFalse(resumed["drained"])
        self.assertTrue(resumed["safe_to_cutover"])
        self.assertTrue(resumed["resumed"])

    def test_drain_rejects_invalid_action_or_timeout(self):
        plugin = self._make_plugin()
        with self.assertRaises(RpcError) as ctx:
            plugin.handle("drain", {"action": "bogus"})
        self.assertEqual(ctx.exception.code, "invalid_params")
        with self.assertRaises(RpcError) as ctx:
            plugin.handle("drain", {"action": "drain", "timeout_ms": "not-a-number"})
        self.assertEqual(ctx.exception.code, "invalid_params")

    def test_drain_pauses_new_triggers_and_waits_for_in_flight_handover(self):
        plugin = self._make_plugin()
        c = plugin.connector

        entered = threading.Event()
        release = threading.Event()
        orig_call = self.hub.call

        def blocking_call(method, params):
            if method == "channel.receive" and params["message"]["id"] == "m_inflight":
                entered.set()
                release.wait(5.0)
            return orig_call(method, params)

        self.hub.call = blocking_call

        m1 = _fresh_agent_msg("m_inflight", position=1, text="/agent first")
        c._on_live(m1, generation=1)
        self.assertTrue(entered.wait(2.0), "in-flight handover did not reach channel.receive")

        # Drain with short timeout reports in-flight handover before deadline expires.
        short = plugin.handle("drain", {"action": "drain", "timeout_ms": 50, "reason": "manager_shutdown"})
        self.assertFalse(short["drained"])
        self.assertFalse(short["safe_to_cutover"])
        self.assertTrue(short["committing"])
        self.assertIn("1", short["detail"])

        # While draining, a new live /agent message is persisted as pending and deferred
        # (no handover thread starts, so it never blocks the active drain from finishing).
        m2 = _fresh_agent_msg("m_paused", position=2, text="/agent second")
        c._on_live(m2, generation=1)
        self.assertTrue(c.store.claimed("agent:m_paused"))
        self.assertEqual([r["id"] for r in c.store.pending_agent_handovers(ME, 0)], ["m_inflight", "m_paused"])
        self.assertEqual(len(c._in_flight_handovers), 1)

        # Drain with enough timeout waits only for m_inflight to finish; m_paused remains queued for resume/restart.
        result_holder = {}

        def run_drain():
            result_holder["res"] = plugin.handle("drain", {"action": "drain", "timeout_ms": 3000})

        t = threading.Thread(target=run_drain, daemon=True)
        t.start()
        time.sleep(0.1)
        self.assertTrue(t.is_alive())
        release.set()
        t.join(3.0)
        self.assertFalse(t.is_alive())
        res = result_holder["res"]
        self.assertTrue(res["drained"])
        self.assertTrue(res["safe_to_cutover"])
        self.assertFalse(res["committing"])
        self.assertEqual([r["id"] for r in c.store.pending_agent_handovers(ME, 0)], ["m_paused"])

        # Path B (cutover cancelled -> resume): resume replays m_paused once and re-enables new /agent triggers.
        self.hub.got.clear()
        resumed = plugin.handle("drain", {"action": "resume"})
        self.assertTrue(resumed["resumed"])
        self.assertTrue(self.hub.got.wait(2.0), "deferred message m_paused was not replayed on resume")
        deadline = time.monotonic() + 2.0
        while c.store.pending_agent_handovers(ME, 0) and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertEqual(c.store.pending_agent_handovers(ME, 0), [])

        # Calling resume again must not duplicate m_paused.
        plugin.handle("drain", {"action": "resume"})
        time.sleep(0.05)

        self.hub.got.clear()
        m3 = _fresh_agent_msg("m_after_resume", position=3, text="/agent third")
        c._on_live(m3, generation=1)
        self.assertTrue(self.hub.got.wait(2.0))
        ids = [p["message"]["id"] for p in self.hub.received]
        self.assertEqual(ids, ["m_inflight", "m_paused", "m_after_resume"])

    def test_drain_live_message_persists_and_recovers_after_restart(self):
        """Path A: a live /agent message arriving during drain does not block cutover, survives restart in larkx.db,
        and is delivered exactly once by the new Connector instance."""
        plugin1 = self._make_plugin()
        c1 = plugin1.connector

        drained = plugin1.handle("drain", {"action": "drain", "timeout_ms": 2000, "reason": "manager_shutdown"})
        self.assertTrue(drained["drained"])
        self.assertTrue(drained["safe_to_cutover"])

        # Live /agent arrives during the drain window: written to messages + pending_agent_handovers, no handover starts.
        m2 = _fresh_agent_msg("m_during_drain", position=2, text="/agent run during upgrade")
        c1._on_live(m2, generation=1)
        self.assertEqual(self.hub.received, [])
        self.assertEqual([r["id"] for r in c1.store.pending_agent_handovers(ME, 0)], ["m_during_drain"])

        # Drain status stays safe_to_cutover=True immediately because m2 did not enter _in_flight_handovers.
        status = plugin1.handle("drain", {"action": "status"})
        self.assertTrue(status["drained"])
        self.assertTrue(status["safe_to_cutover"])
        self.assertFalse(status["committing"])

        # Old process exits cleanly (simulating upgrade cutover).
        c1.close()

        # New process starts against the same larkx.db and restores sign-in: m2 is automatically delivered once.
        backend2 = Backend()
        backend2.restore = lambda saved: {"id": ME, "name": "Owner"}
        hub2 = ChannelHub()
        hub2.saved = base64.b64encode(json.dumps({"token": "ok"}).encode()).decode()
        store2 = Store(os.path.join(self.tmp.name, "larkx.db"))
        self.addCleanup(store2.close)
        c2 = Connector(backend2, store2, hub2)
        self.addCleanup(c2.close)
        c2.start()
        self.assertTrue(hub2.got.wait(3.0), "message persisted during drain was not recovered after restart")
        self.assertEqual([p["message"]["id"] for p in hub2.received], ["m_during_drain"])
        self.assertEqual(hub2.received[0]["message"]["text"], "run during upgrade")
        deadline = time.monotonic() + 2.0
        while c2.store.pending_agent_handovers(ME, 0) and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertEqual(c2.store.pending_agent_handovers(ME, 0), [])

        # Re-ingesting the same message via catch-up or restarting again must not duplicate delivery.
        c2._ingest_catch_up_message(m2, generation=c2._account_gen)
        time.sleep(0.05)
        self.assertEqual([p["message"]["id"] for p in hub2.received], ["m_during_drain"])


class PendingHandoverRecoveryTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.db_path = os.path.join(self.tmp.name, "larkx.db")

    def _new_connector(self, backend=None, hub=None):
        store = Store(self.db_path)
        self.addCleanup(store.close)
        c = Connector(backend or Backend(), store, hub or ChannelHub())
        self.addCleanup(c.close)
        return c

    def test_interrupted_during_prepare_recovers_after_restart_without_duplicate(self):
        # Run 1: persist pending handover and simulate abrupt process exit while preparing context/images.
        hub1 = ChannelHub()
        c1 = self._new_connector(hub=hub1)
        c1._signed_in = True
        c1._account_id = ME
        c1._account_gen = 1
        c1._signed_in_at = time.time() - 1

        entered_prepare = threading.Event()
        release_prepare = threading.Event()

        def slow_context(m, trigger, trusted_scope="", generation=None):
            entered_prepare.set()
            release_prepare.wait(5.0)
            return None

        c1._agent_context = slow_context
        m = _fresh_agent_msg("m_prep_crash", position=1, text="/agent analyze screenshot")
        c1._on_live(m, generation=1)
        self.assertTrue(entered_prepare.wait(2.0))
        # Row is already durable in SQLite before channel.receive is ever called.
        rows = c1.store.pending_agent_handovers(ME, 0)
        self.assertEqual([r["id"] for r in rows], ["m_prep_crash"])
        self.assertEqual(hub1.received, [])

        # Simulate shutdown interrupting prepare (session invalidated before channel.receive).
        c1._invalidate_session()
        release_prepare.set()
        c1.close()

        # Pending row must remain on disk because delivery neither succeeded nor hit terminal failure.
        check_store = Store(self.db_path)
        self.addCleanup(check_store.close)
        self.assertEqual([r["id"] for r in check_store.pending_agent_handovers(ME, 0)], ["m_prep_crash"])
        check_store.close()

        # Run 2: restart connector and restore sign-in; pending handover automatically replays once.
        backend2 = Backend()
        backend2.restore = lambda saved: {"id": ME, "name": "Owner"}
        hub2 = ChannelHub()
        hub2.saved = base64.b64encode(json.dumps({"token": "ok"}).encode()).decode()
        c2 = self._new_connector(backend=backend2, hub=hub2)
        c2.start()
        self.assertTrue(hub2.got.wait(3.0), "pending handover was not recovered on restart")
        self.assertEqual([p["message"]["id"] for p in hub2.received], ["m_prep_crash"])
        self.assertEqual(hub2.received[0]["message"]["text"], "analyze screenshot")

        # Wait for the handover thread to clear the pending row.
        deadline = time.monotonic() + 2.0
        while c2.store.pending_agent_handovers(ME, 0) and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertEqual(c2.store.pending_agent_handovers(ME, 0), [])

        # Run 3: another restart must not replay the already-completed message.
        c2.close()
        backend3 = Backend()
        backend3.restore = lambda saved: {"id": ME, "name": "Owner"}
        hub3 = ChannelHub()
        hub3.saved = base64.b64encode(json.dumps({"token": "ok"}).encode()).decode()
        c3 = self._new_connector(backend=backend3, hub=hub3)
        c3.start()
        self.assertTrue(c3._ready.wait(3.0))
        time.sleep(0.1)
        self.assertEqual(hub3.received, [])

    def test_interrupted_during_retry_backoff_recovers_after_restart(self):
        hub1 = ChannelHub()
        first_attempt = threading.Event()

        def failing_call(method, params):
            if method == "channel.receive":
                first_attempt.set()
                raise RpcError("assistant offline", "try_again")
            return Hub_call_fallback(hub1, method, params)

        orig_call = hub1.call
        Hub_call_fallback = lambda h, m, p: orig_call(m, p)
        hub1.call = failing_call

        c1 = self._new_connector(hub=hub1)
        c1._signed_in = True
        c1._account_id = ME
        c1._account_gen = 1
        c1._signed_in_at = time.time() - 1

        with mock.patch.object(connector_mod, "AGENT_RETRY_SECONDS", [10]):
            m = _fresh_agent_msg("m_retry_crash", position=1, text="/agent retry me")
            c1._on_live(m, generation=1)
            self.assertTrue(first_attempt.wait(2.0))
            # Close wakes up _close_event immediately during retry backoff without deleting pending row.
            start = time.monotonic()
            c1.close()
            self.assertLess(time.monotonic() - start, 2.0)

        # Restart with healthy hub -> pending row replays and succeeds.
        backend2 = Backend()
        backend2.restore = lambda saved: {"id": ME, "name": "Owner"}
        hub2 = ChannelHub()
        hub2.saved = base64.b64encode(json.dumps({"token": "ok"}).encode()).decode()
        c2 = self._new_connector(backend=backend2, hub=hub2)
        c2.start()
        self.assertTrue(hub2.got.wait(3.0))
        self.assertEqual([p["message"]["id"] for p in hub2.received], ["m_retry_crash"])
        deadline = time.monotonic() + 2.0
        while c2.store.pending_agent_handovers(ME, 0) and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertEqual(c2.store.pending_agent_handovers(ME, 0), [])

    def test_expired_pending_handovers_are_pruned_on_startup(self):
        store = Store(self.db_path)
        old_at = time.time() - AGENT_FRESH_SECONDS - 60
        fresh_at = time.time() - 10
        store.save_pending_agent_handover(
            "m_expired", ME, "c1",
            {"m": _fresh_agent_msg("m_expired", at=old_at), "request": "old", "trigger": "/agent"},
            old_at,
        )
        store.save_pending_agent_handover(
            "m_fresh", ME, "c1",
            {"m": _fresh_agent_msg("m_fresh", at=fresh_at), "request": "fresh", "trigger": "/agent"},
            fresh_at,
        )
        store.close()

        backend = Backend()
        backend.restore = lambda saved: {"id": ME, "name": "Owner"}
        hub = ChannelHub()
        hub.saved = base64.b64encode(json.dumps({"token": "ok"}).encode()).decode()
        c = self._new_connector(backend=backend, hub=hub)
        c.start()
        self.assertTrue(hub.got.wait(3.0))
        self.assertEqual([p["message"]["id"] for p in hub.received], ["m_fresh"])
        deadline = time.monotonic() + 2.0
        while c.store.pending_agent_handovers(ME, 0) and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertEqual(c.store.pending_agent_handovers(ME, 0), [])

    def test_terminal_retry_exhaustion_clears_pending_handover(self):
        hub = ChannelHub()
        orig_call = hub.call
        attempts = []

        def always_fail(method, params):
            if method == "channel.receive":
                attempts.append(params["message"]["id"])
                raise RpcError("rejected", "invalid_params")
            return orig_call(method, params)

        hub.call = always_fail
        c = self._new_connector(hub=hub)
        c._signed_in = True
        c._account_id = ME
        c._account_gen = 1
        c._signed_in_at = time.time() - 1

        with mock.patch.object(connector_mod, "AGENT_RETRY_SECONDS", [0.01]):
            m = _fresh_agent_msg("m_terminal_fail", position=1, text="/agent fail forever")
            c._on_live(m, generation=1)
            deadline = time.monotonic() + 2.0
            while c.store.pending_agent_handovers(ME, 0) and time.monotonic() < deadline:
                time.sleep(0.02)
        self.assertEqual(len(attempts), 2)
        self.assertEqual(c.store.pending_agent_handovers(ME, 0), [])

    def test_successful_handover_clears_pending_and_no_duplicate_on_repeated_recovery(self):
        hub = ChannelHub()
        c = self._new_connector(hub=hub)
        c._signed_in = True
        c._account_id = ME
        c._account_gen = 1
        c._signed_in_at = time.time() - 1

        m = _fresh_agent_msg("m_once", position=1, text="/agent once")
        c._on_live(m, generation=1)
        self.assertTrue(hub.got.wait(2.0))
        deadline = time.monotonic() + 2.0
        while c.store.pending_agent_handovers(ME, 0) and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertEqual(c.store.pending_agent_handovers(ME, 0), [])

        # Re-running recovery or catch-up must never send a second channel.receive.
        c._recover_pending_agent_handovers(ME, 1)
        c._ingest_catch_up_message(m, generation=1)
        time.sleep(0.05)
        self.assertEqual([p["message"]["id"] for p in hub.received], ["m_once"])

    def test_recovery_skips_recalled_message_and_other_account_rows(self):
        store = Store(self.db_path)
        now = time.time()
        recalled_msg = _fresh_agent_msg("m_recalled", at=now)
        store.upsert_message(dict(recalled_msg, recalled=True), "Owner", True)
        store.save_pending_agent_handover(
            "m_recalled", ME, "c1",
            {"m": recalled_msg, "request": "nope", "trigger": "/agent"},
            now,
        )
        store.save_pending_agent_handover(
            "m_other_acct", "other-user", "c2",
            {"m": _fresh_agent_msg("m_other_acct", chat="c2", sender="other-user", at=now),
             "request": "other", "trigger": "/agent"},
            now,
        )
        store.close()

        backend = Backend()
        backend.restore = lambda saved: {"id": ME, "name": "Owner"}
        hub = ChannelHub()
        hub.saved = base64.b64encode(json.dumps({"token": "ok"}).encode()).decode()
        c = self._new_connector(backend=backend, hub=hub)
        c.start()
        self.assertTrue(c._ready.wait(3.0))
        time.sleep(0.1)
        self.assertEqual(hub.received, [])
        self.assertEqual(c.store.pending_agent_handovers(ME, 0), [])
        # Other account's pending row stays untouched until that account signs in.
        self.assertEqual([r["id"] for r in c.store.pending_agent_handovers("other-user", 0)], ["m_other_acct"])


if __name__ == "__main__":
    unittest.main()
