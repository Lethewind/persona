"""The program over its real stdin/stdout: handshake, error codes, the connector namespace, secrets through the hub,
and leaving within 5 seconds once the hub closes stdin."""
import base64
import json
import os
import re
import shutil
import subprocess
import tempfile
import time
import unittest

from helpers import MANIFEST, ROOT, mock_server
from traelite_persona import connector as conn

BIN = os.path.join(ROOT, "bin", "traelitex")


class Program:
    def __init__(self, test):
        self.data = tempfile.mkdtemp(prefix="traelite-proto-")
        env = {"PATH": os.environ.get("PATH", ""), "HOME": self.data}
        self.p = subprocess.Popen([BIN], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                  env=env, text=True, bufsize=1)
        self.n = 0
        self.secret = None
        test.addCleanup(shutil.rmtree, self.data, True)
        test.addCleanup(self.kill)

    def kill(self):
        if self.p.poll() is None:
            self.p.kill()
        self.p.wait()
        for s in (self.p.stdout, self.p.stderr, self.p.stdin):
            try:
                s.close()
            except Exception:
                pass

    def call(self, method, params=None):
        """Sends a request and answers the program's own calls (secrets) until its answer comes."""
        self.n += 1
        key = "h%d" % self.n
        self.p.stdin.write(json.dumps({"id": key, "method": method, "params": params or {}}) + "\n")
        self.p.stdin.flush()
        while True:
            line = self.p.stdout.readline()
            if not line:
                raise AssertionError("program closed stdout")
            msg = json.loads(line)  # every stdout line is protocol JSON
            if msg.get("method"):
                self._answer(msg)
            elif msg.get("event"):
                continue
            elif msg.get("id") == key:
                return msg

    def _answer(self, msg):
        m = msg["method"]
        result = {}
        if m == "connector.secrets.load":
            result = {"data": self.secret} if self.secret else {}
        elif m == "connector.secrets.save":
            self.secret = msg["params"]["data"]
        elif m == "connector.secrets.delete":
            self.secret = None
        self.p.stdin.write(json.dumps({"id": msg["id"], "result": result}) + "\n")
        self.p.stdin.flush()

    def init(self, config):
        return self.call("initialize", {"protocol": 1, "config": config,
                                        "extension": {"id": "traelitex", "data_dir": os.path.join(self.data, "d")}})


class ProtocolTest(unittest.TestCase):
    def test_manifest_matches_the_code(self):
        with open(MANIFEST) as f:
            m = json.load(f)
        self.assertEqual(m["id"], "traelitex")
        self.assertEqual(m["name"], "TRAELiteX")
        self.assertEqual(m["publisher"], "nwverse")
        self.assertEqual(m["runtime"]["command"], "bin/traelitex")
        self.assertEqual(m["engines"]["plugin_protocol"], 1)
        c = m["contributes"]["connectors"][0]
        self.assertEqual(c["id"], "traelite")
        self.assertIn("settle", c["capabilities"])
        self.assertIn("actions", c["capabilities"])
        self.assertEqual(c["confirm_always"], ["traelite_*"])
        self.assertEqual(m["permissions"]["network"], ["config:base_url", "frontier-lite.trae.cn", "static.traecn.site"])
        self.assertEqual(m["secrets"], [])
        props = m["configuration"]["properties"]
        for key in conn.CONFIG_DEFAULTS:
            self.assertIn(key, props)
        self.assertEqual(props["base_url"]["format"], "uri")
        self.assertEqual(m["configuration"]["required"], ["base_url"])
        names = [t["name"] for t in conn.TOOLS]
        self.assertEqual(names, ["traelite_status", "traelite_groups", "traelite_messages",
                                 "traelite_get_attachment", "traelite_agents", "traelite_pending",
                                 "traelite_interrupt_card"])
        for t in conn.TOOLS:
            self.assertFalse(t["input_schema"]["additionalProperties"])  # enforced by check_args

        def keys(o):
            if isinstance(o, dict):
                for k, v in o.items():
                    yield k
                    yield from keys(v)
            elif isinstance(o, list):
                for v in o:
                    yield from keys(v)
        # the hub holds tools.list to snake_case keys
        self.assertEqual([k for k in keys(conn.ADVERTISED) if not re.fullmatch(r"[a-z][a-z0-9_]*", k)], [])
        self.assertTrue(os.access(BIN, os.X_OK))

    def test_handshake_and_error_codes(self):
        p = Program(self)
        self.assertEqual(p.call("ping")["error"]["code"], "not_initialized")
        rm = p.call("manifest")["result"]
        self.assertEqual(rm["id"], "traelitex")
        self.assertFalse(set(rm) & {"icon", "tags", "replaces"})
        self.assertEqual(p.call("initialize", {"protocol": 101})["error"]["code"], "wrong_protocol")
        r = p.init({})["result"]
        self.assertEqual((r["protocol"], r["id"], r["version"]), (1, "traelitex", "0.2.2"))
        self.assertEqual(p.call("ping")["result"], {})
        self.assertEqual(p.call("nonexistent.method")["error"]["code"], "unknown_method")
        self.assertEqual(p.call("connector.nope", {"contribution": "traelite"})["error"]["code"], "unknown_method")
        self.assertEqual(p.call("connector.status", {"contribution": "other"})["error"]["code"], "no_contribution")
        st = p.call("connector.status", {"contribution": "traelite"})["result"]
        self.assertEqual(st["state"], "not_configured")
        self.assertTrue(st["guide"])
        tools = p.call("connector.tools.list", {"contribution": "traelite"})["result"]["tools"]
        self.assertEqual(len(tools), 7)
        self.assertEqual(p.call("connector.inbox.collect", {"contribution": "traelite"})["result"], {"things": []})
        ch = p.call("connector.archive.changes", {"contribution": "traelite", "cursor": "", "limit": 50})["result"]
        self.assertEqual(ch, {"batches": [], "next": "", "more": False})

    def test_sign_in_through_the_hub_and_exit(self):
        mock = mock_server.Mock().start()
        self.addCleanup(mock.stop)
        p = Program(self)
        p.init({"base_url": mock.base_url, "organization_id": mock_server.ORG})
        deadline = time.time() + 5
        while time.time() < deadline:
            st = p.call("connector.status", {"contribution": "traelite"})["result"]
            if st.get("error") != "正在读取已保存的登录。":
                break
            time.sleep(0.05)
        self.assertEqual(st["state"], "not_signed_in")
        first = p.call("connector.login.step", {"contribution": "traelite", "step": "", "values": {}})["result"]
        self.assertTrue(any(f["name"] == "cookie" and f["secret"] for f in first["fields"]))
        bad = p.call("connector.login.step", {"contribution": "traelite", "step": "cookie",
                                              "values": {"cookie": "sessionid=wrong"}})["result"]
        self.assertIn("过期", bad["error"])
        self.assertIsNone(p.secret)
        ok = p.call("connector.login.step", {"contribution": "traelite", "step": "cookie",
                                             "values": {"cookie": mock_server.GOOD_COOKIE}})["result"]
        self.assertTrue(ok["done"])
        saved = json.loads(base64.b64decode(p.secret))
        self.assertEqual(saved["cookie"], mock_server.GOOD_COOKIE)
        st = p.call("connector.status", {"contribution": "traelite"})["result"]
        self.assertEqual(st["state"], "ok")
        # the hub goes away: the program leaves within 5 seconds and said nothing secret on stderr
        t = time.time()
        p.p.stdin.close()
        p.p.wait(timeout=5)
        self.assertLess(time.time() - t, 5)
        err = p.p.stderr.read()
        for secret in ("demo-session-0001", "demo-uid-0001", "demo-csrf-0001", "sessionid=wrong"):
            self.assertNotIn(secret, err)
        dbdir = os.path.join(p.data, "d")
        self.assertEqual(os.stat(dbdir).st_mode & 0o777, 0o700)
        for name in os.listdir(dbdir):
            self.assertEqual(os.stat(os.path.join(dbdir, name)).st_mode & 0o777, 0o600, name)
            with open(os.path.join(dbdir, name), "rb") as f:
                self.assertNotIn(b"demo-session-0001", f.read())


if __name__ == "__main__":
    unittest.main()
