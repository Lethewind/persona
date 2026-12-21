"""The circuit: 401 and 700012006 sign out, 403 stops, a challenge and repeated 429 pause until the user rechecks,
429 waits Retry-After, 5xx backs off 5 s to 15 minutes; no request goes out while it is open, also after a restart."""
import os

from helpers import Case
from traelite_persona import scheduler
from traelite_persona.store import Store
from traelite_persona.trae_http import UpstreamError


class CircuitTest(Case):
    def setUp(self):
        super().setUp()
        self.login()
        self.round()
        self.mock.reset_log()

    def fail(self, spec):
        self.mock.faults.append((None, spec))
        self.clock.advance(61)
        with self.assertRaises(UpstreamError):
            self.conn.syncer.round()

    def quiet_for(self, rounds=5, seconds=600):
        """Rounds while the circuit is open send nothing."""
        n = len(self.mock.calls())
        for _ in range(rounds):
            self.clock.advance(seconds)
            self.conn.syncer.round()
        self.assertEqual(len(self.mock.calls()), n)

    def test_signed_out_by_401_or_business_code(self):
        for spec in ({"status": 401}, {"body": {"code": 700012006, "msg": "not login"}}):
            self.fail(spec)
            self.assertEqual(len(self.mock.calls()), 1)
            st = self.conn.status({})
            self.assertEqual(st["state"], "not_signed_in")
            self.assertIn("过期", st["error"])
            self.quiet_for()
            with self.assertRaises(Exception) as cm:
                self.conn.tools_call({"name": "traelite_groups", "args": {}})
            self.assertEqual(cm.exception.code, "not_signed_in")
            self.login()  # a new cookie
            self.assertEqual(self.conn.status({})["state"], "ok")
            self.mock.reset_log()

    def test_forbidden_stops_until_recheck(self):
        self.fail({"status": 403, "body": {"code": 403}})
        self.assertEqual(self.conn.status({})["state"], "no_permission")
        self.quiet_for()
        out = self.conn.login_step({"step": "cookie", "values": {"cookie": ""}})  # recheck with the saved session
        self.assertTrue(out["done"])
        self.assertEqual(self.conn.status({})["state"], "ok")

    def test_a_challenge_pauses_everything_until_recheck(self):
        self.fail({"status": 403, "raw": b"<html>captcha</html>"})
        st = self.conn.status({})
        self.assertEqual(st["state"], "rate_limited")
        self.assertIn("安全验证", st["error"])
        self.assertTrue(any("留空" in g for g in st["guide"]))
        self.quiet_for(seconds=3600)
        # still challenged at recheck: stays paused, one request spent
        self.mock.faults.append((None, {"status": 200, "headers": {"x-vc-bdturing-parameters": "{}"}}))
        out = self.conn.login_step({"step": "cookie", "values": {}})
        self.assertIn("安全验证", out["error"])
        self.quiet_for(rounds=2)
        out = self.conn.login_step({"step": "cookie", "values": {}})
        self.assertTrue(out["done"])
        self.clock.advance(61)
        self.conn.syncer.round()
        self.assertEqual(self.conn.status({})["state"], "ok")

    def test_429_waits_retry_after_then_one_probe(self):
        self.fail({"status": 429, "headers": {"Retry-After": "120"}})
        c = self.conn.syncer.circuit
        self.assertEqual(c.retry_at, self.clock() + 120000)
        self.assertEqual(self.conn.status({})["state"], "rate_limited")
        n = len(self.mock.calls())
        self.clock.advance(119)
        self.conn.syncer.round()
        self.assertEqual(len(self.mock.calls()), n)
        self.mock.faults.append((None, {"status": 429}))
        self.clock.advance(2)
        with self.assertRaises(UpstreamError):
            self.conn.syncer.round()
        self.assertEqual(len(self.mock.calls()), n + 1)  # only the probe went out

    def test_429_without_retry_after_steps_then_pauses(self):
        waits = []
        for _ in range(3):
            self.mock.faults.append((None, {"status": 429}))
            self.clock.advance(3600)
            with self.assertRaises(UpstreamError):
                self.conn.syncer.round()
            waits.append((self.conn.syncer.circuit.retry_at - self.clock()) // 1000)
        self.assertEqual(waits, list(scheduler.RATE_STEPS))
        self.mock.faults.append((None, {"status": 429}))
        self.clock.advance(3600)
        with self.assertRaises(UpstreamError):
            self.conn.syncer.round()
        self.assertEqual(self.conn.syncer.circuit.reason, "paused")
        self.quiet_for(seconds=3600)

    def test_5xx_backs_off_exponentially_and_keeps_the_cache(self):
        waits = []
        for _ in range(10):
            self.mock.faults.append((None, {"status": 503}))
            self.clock.advance(1100)
            with self.assertRaises(UpstreamError):
                self.conn.syncer.round()
            waits.append((self.conn.syncer.circuit.retry_at - self.clock()) / 1000)
        for i, w in enumerate(waits):
            base = min(5 * 2 ** i, 900)
            self.assertTrue(base * 0.8 - 0.01 <= w <= base * 1.2 + 0.01, (i, w))
        st = self.conn.status({})
        self.assertEqual(st["state"], "ok")  # it had synced before: cache stays, marked stale
        self.assertTrue(st["guide"])
        out = self.tool("traelite_groups")
        self.assertTrue(out["stale"])
        self.assertTrue(out["items"])
        self.clock.advance(1100)  # past the longest backoff: 15 minutes +20%
        self.conn.syncer.round()
        self.assertEqual(self.conn.syncer.circuit.attempt, 0)
        self.assertFalse(self.tool("traelite_status")["stale"])

    def test_the_circuit_survives_a_restart(self):
        self.fail({"status": 401})
        self.conn.store.close()
        self.conn = self.make(store=Store(os.path.join(self.dir, "traelite.db")))
        saved = self.hub.saved()
        self.conn._begin(saved)  # restored from the hub's secret, as at start
        self.assertEqual(self.conn.status({})["state"], "not_signed_in")
        self.quiet_for()

    def test_unreachable_before_any_sync_is_an_error(self):
        fresh = self.make(store=Store(os.path.join(self.dir, "other.db")))
        fresh._begin(self.hub.saved())
        self.mock.faults.append((None, {"status": 502}))
        with self.assertRaises(UpstreamError):
            fresh.syncer.round(force=True)
        self.assertEqual(fresh.status({})["state"], "error")
