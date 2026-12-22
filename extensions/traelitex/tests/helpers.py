"""Shared fixtures: the mock server, a fake hub, a clock the test moves, and a connector wired to all three."""
import base64
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
sys.path.insert(0, os.path.join(ROOT, "src"))
sys.path.insert(0, HERE)

import mock_server  # noqa: E402
from traelite_persona import connector as conn  # noqa: E402
from traelite_persona.store import Store  # noqa: E402
from traelite_persona.trae_http import Client  # noqa: E402

MANIFEST = os.path.join(ROOT, "persona-extension.json")


class Clock:
    def __init__(self, ms=mock_server.T0 + 10 ** 6):
        self.ms = ms

    def __call__(self):
        return self.ms

    def advance(self, seconds):
        self.ms += int(seconds * 1000)


class FakeHub:
    """The hub's side of what the connector calls: secrets kept in memory, events and log lines recorded."""

    def __init__(self):
        self.secret = None
        self.events = []
        self.lines = []
        self.calls = []

    def call(self, method, params):
        self.calls.append((method, json.dumps(params)))
        if method == "connector.secrets.load":
            return {"data": self.secret} if self.secret else {}
        if method == "connector.secrets.save":
            self.secret = params["data"]
            return {}
        if method == "connector.secrets.delete":
            self.secret = None
            return {}
        raise AssertionError("unexpected hub call " + method)

    def emit(self, event, params):
        self.events.append((event, params))

    def log(self, line):
        self.lines.append(line)

    def saved(self):
        return json.loads(base64.b64decode(self.secret)) if self.secret else None


def fast_client(base_url, cookie, **kw):
    return Client(base_url, cookie, pace=(0, 0), timeout=5, **kw)


class Case(unittest.TestCase):
    """A mock TRAE, a temporary data directory and a connector signed in to the mock's organization space."""

    config = {}

    def setUp(self):
        self.mock = mock_server.Mock().start()
        self.addCleanup(self.mock.stop)
        self.dir = tempfile.mkdtemp(prefix="traelite-test-")
        self.addCleanup(shutil.rmtree, self.dir, True)
        self.clock = Clock()
        self.hub = FakeHub()
        self.conn = self.make()

    def make(self, store=None, hub=None):
        cfg = {"base_url": self.mock.base_url, "organization_id": mock_server.ORG,
               "enterprise_id": mock_server.ENTERPRISE}
        cfg.update(self.config)
        c = conn.Connector(store or Store(os.path.join(self.dir, "traelite.db")), hub or self.hub, cfg,
                           make_client=fast_client, clock=self.clock)
        c.loaded.set()
        return c

    def login(self, cookie=mock_server.GOOD_COOKIE, account=""):
        out = self.conn.login_step({"step": "cookie", "values": {"cookie": cookie, "account": account}})
        self.assertTrue(out.get("done"), out)
        return out

    def round(self, force=True):
        return self.conn.syncer.round(force=force)

    def tool(self, name, **args):
        return json.loads(self.conn.tools_call({"name": name, "args": args})["text"])

    def db_bytes(self):
        out = b""
        for name in os.listdir(self.dir):
            with open(os.path.join(self.dir, name), "rb") as f:
                out += f.read()
        return out
