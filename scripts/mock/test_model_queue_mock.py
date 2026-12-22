"""The mock hub's queued model switch (model_queue_mock.py, #38181): MOCK_MODEL_QUEUE adds a working Antigravity Agent
that keeps a model picked meanwhile as its pending_model, drops it on cancel or on a pick of the model it runs, and
applies it on /mock/model-queue-rest; off, nothing is added.

    python3 -B -m unittest scripts/mock/test_model_queue_mock.py
"""
import os
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import model_queue_mock as m  # noqa: E402


class Hub:
    NO_SPACE = {"pane_id": None, "launcher": None}  # as mock_hub.py's, which names no launcher

    def __init__(self):
        self.SESSIONS, self.LAUNCHER_MODELS, self.MODES_LOG, self.pushed = [], {}, [], []

    def sess(self, mid, sid, title, cwd, status, state, *_, **kw):
        return {"machine_id": mid, "session_id": sid, "title": title, "status": status, "state": state, **kw}

    def ago(self, **_):
        return "2026-12-22T03:00:00Z"

    def push_machine(self, mid):
        self.pushed.append(mid)


class Domain:
    def __init__(self, hub):
        self.hub, self.routes, self.resets = hub, {}, []

    def help(self, *lines):
        pass

    def route(self, method, pattern, handler):
        self.routes[method] = handler if method == "POST" else self.routes.get(method, {}) | {pattern: handler}

    def on_reset(self, hook):
        self.resets.append(hook)


class Answer:
    def __init__(self):
        self.body = None

    def send_json(self, body, status=200):
        self.body = body
        return True


class Req:
    def __init__(self, body):
        self.match, self._body = {"mid": "server", "sid": m.SESSION}, body

    def json(self):
        return self._body


def registered(mode):
    hub = Hub()
    with patch.object(m, "MODE", mode):
        d = Domain(hub)
        m.register(d)
    return hub, d


def post(d, body):
    a = Answer()
    d.routes["POST"](a, Req(body))
    return a.body


class ModelQueueMock(unittest.TestCase):
    def test_off_adds_nothing(self):
        hub, d = registered("")
        self.assertEqual(hub.SESSIONS, [])
        self.assertEqual(d.routes, {})

    def test_a_pick_while_it_works_waits_and_applies_at_rest(self):
        hub, d = registered("1")
        with patch.object(m, "MODE", "1"):
            s = hub.SESSIONS[0]
            self.assertTrue(s["capabilities"]["model_queue"])
            self.assertEqual(post(d, {"model": m.WAITING, "queue": True}), {"ok": True, "queued": True})
            self.assertEqual(s["pending_model"]["model"], m.WAITING)
            self.assertEqual(post(d, {"model": m.RUNNING}), {"ok": True, "cancelled": True})
            self.assertNotIn("pending_model", s)
            self.assertEqual(post(d, {"cancel_queued_model": True}), {"ok": True, "applied": True})
            post(d, {"model": m.WAITING})
            a = Answer()
            d.routes["GET"]["/mock/model-queue-rest"](a, None)
            self.assertEqual((s["model"], s["state"], a.body["applied"]), (m.WAITING, "idle", True))
            self.assertNotIn("pending_model", s)

    def test_pending_and_failed_start_with_a_pick(self):
        for mode, error in (("pending", False), ("failed", True)):
            with patch.object(m, "MODE", mode):
                hub, _ = registered(mode)
                self.assertEqual(hub.SESSIONS[0]["pending_model"]["model"], m.WAITING)
                self.assertEqual("error" in hub.SESSIONS[0]["pending_model"], error)


if __name__ == "__main__":
    unittest.main()
