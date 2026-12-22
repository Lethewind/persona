"""Exercise the Persona Messages interface over a private socket without accessing Feishu."""
import http.client
import json
import os
import socket
import sys
import tempfile
import unittest
from types import SimpleNamespace
from unittest.mock import Mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(__file__)), "src"))

from larkx_persona.connector import Connector
from larkx_persona.fixture import FixtureBackend, ME
from larkx_persona.messaging import PREFIX, start
from larkx_persona.store import Store


@unittest.skipUnless(hasattr(socket, "AF_UNIX"), "Unix socket")
class MessagingTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = os.path.join(self.tmp.name, "api")
        backend = self.backend = FixtureBackend()
        backend.outbound_chat = lambda chat: {"scope": "owner_dm" if chat == "c_dm" else "group"}
        c = self.c = Connector(backend, Store(os.path.join(self.tmp.name, "db")), Mock())
        self.addCleanup(c.close)
        c.messaging = True
        c._begin({"id": ME, "name": "Test"})
        server = start(SimpleNamespace(connector=c), self.path)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)

    def api(self, path, body=None, status=200, role="full"):
        conn = http.client.HTTPConnection("local")
        conn.sock = socket.socket(socket.AF_UNIX)
        conn.sock.connect(self.path)
        with conn.sock:
            data = json.dumps(body).encode() if isinstance(body, dict) else body
            conn.request("POST" if data else "GET", PREFIX + path, data,
                         {"X-Persona-Role": role, "X-Persona-Device": "test"})
            res = conn.getresponse()
            self.assertEqual(res.status, status, path)
            return json.loads(res.read())

    def test_messages(self):
        self.assertTrue(self.api("status")["signed_in"])
        self.assertEqual(self.api("me")["user_id"], ME)
        self.assertTrue(self.api("conversations?limit=1")["next_cursor"])
        self.assertIn("OK", self.api("emojis")["emojis"])
        self.assertIn("OK", self.api("reactions/quick")["keys"])
        page = self.api("conversations/c_dm/messages?limit=2")
        self.assertEqual([m["id"] for m in page["messages"]], ["m3", "m4"])
        self.assertEqual(page["messages"][0]["parts"][-1]["media"], "messages/m3/media/0")
        older = self.api("conversations/c_dm/messages?before=" + page["older_cursor"])
        self.assertFalse(older["has_older"])
        self.assertEqual([m["id"] for m in older["messages"]], ["m1", "m2"])
        self.assertTrue(self.api("messages/m2")["message"]["mine"])
        self.api("messages/m2/media/0", status=404)
        self.api("conversations/c_dm/messages?account=other", status=409)
        self.c._signed_in = False
        self.api("conversations", status=401)

    def test_writes(self):
        route = "conversations/c_dm/messages"
        args = {"client_id": "test-id", "text": "reply", "reply_to": "m1"}
        self.api(route, args, 403, "read_only")
        self.api(route, dict(args, expect_user="other"), 409)
        self.api(route, dict(args, reply_to="missing"), 400)
        self.assertFalse(self.backend.sent)
        self.assertEqual(self.api(route, args), self.api(route, args))
        self.api(route, dict(args, text="changed"), 409)
        self.assertEqual(self.backend.sent, [("c_dm", "reply", "m1")])
        upload = "conversations/c_dm/attachments?kind=file&client_id=attach&name="
        self.api(upload + "../no", b"bytes", 400)
        self.api(upload + "test.txt", b"bytes")
        self.api(upload + "test.txt", b"bytes")
        self.assertEqual(len(self.backend.sent), 2)
        self.backend.owner_reacted["m1"] = ["OK"]
        self.api("messages/m1/reactions", {"key": "OK"})
        self.backend.owner_reacted["m1"] = []
        self.api("messages/m1/reactions", {"key": "OK", "remove": True})
        self.assertEqual(self.backend.reactions, [("+", "m1", "OK"), ("-", "m1", "OK")])
        self.backend.send = Mock(return_value=None)
        for _ in range(2):
            self.api(route, dict(args, client_id="unknown"), 502 if not self.backend.send.called else 409)
        self.backend.send.assert_called_once()
