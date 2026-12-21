"""The HTTP client against the mock: headers and space context, the endpoints' bodies, batching, and how every
upstream failure is sorted."""
import unittest

from helpers import fast_client, mock_server
from traelite_persona import trae_http
from traelite_persona.trae_http import UpstreamError, parse_cookie


class ClientTest(unittest.TestCase):
    def setUp(self):
        self.mock = mock_server.Mock().start()
        self.addCleanup(self.mock.stop)

    def client(self, **kw):
        kw.setdefault("organization_id", mock_server.ORG)
        return fast_client(self.mock.base_url, mock_server.GOOD_COOKIE, **kw)

    def kind(self, fn):
        with self.assertRaises(UpstreamError) as cm:
            fn()
        return cm.exception

    def test_every_request_carries_the_protocol_headers_and_the_space(self):
        c = self.client(enterprise_id=mock_server.ENTERPRISE)
        c.list_conversations(is_pin=True, limit=50)
        c.list_messages("7200000000000000011", size=100)
        for path, h, body in self.mock.calls():
            self.assertEqual(h["agw-js-conv"], "str")
            self.assertEqual(h["x-coze-version"], "3.5")
            self.assertEqual(h["x-coze-account"], mock_server.ORG)
            self.assertEqual(h["content-type"], "application/json")
        _, _, body = self.mock.calls("/api/bff/conversation/list_v35")[0]
        self.assertEqual(body, {"limit": 50, "is_pin": True, "enterprise_id": mock_server.ENTERPRISE})
        _, _, body = self.mock.calls("/api/coze_claw/message/list")[0]
        self.assertEqual(body, {"session_id": "7200000000000000011", "size": 100, "asc_mode": False,
                                "need_reference": True})

    def test_without_the_organization_the_server_falls_back_to_the_personal_space(self):
        personal = fast_client(self.mock.base_url, mock_server.GOOD_COOKIE, organization_id="__personal_account__")
        data = personal.list_conversations(is_pin=False, is_project=False, limit=100)
        self.assertNotIn("x-coze-account", self.mock.calls()[-1][1])
        self.assertNotIn("enterprise_id", self.mock.calls()[-1][2])
        self.assertEqual(len(data["items"]), 1)
        org = self.client().list_conversations(is_pin=False, is_project=False, limit=100)
        self.assertGreater(len(org["items"]) + int(org["has_more"]), 1)

    def test_get_status_goes_ten_ids_a_request(self):
        ids = ["61000000000000001%02d" % i for i in range(14)]
        out = self.client().agent_status(ids)
        sizes = [len(b["agent_ids"]) for _, _, b in self.mock.calls("/api/coze_claw/agent/get_status")]
        self.assertEqual(sizes, [10, 4])
        self.assertEqual(len(out), 14)
        # the server's own limit, which the batching keeps clear of
        e = self.kind(lambda: self.client().post("/api/coze_claw/agent/get_status", {"agent_ids": ids}))
        self.assertEqual((e.kind, e.code), ("api", 70001))

    def test_failures_are_sorted(self):
        c = self.client()
        list_ = lambda: c.list_conversations(is_pin=True)  # noqa: E731
        cases = [
            ({"status": 401}, "auth"),
            ({"body": {"code": 700012006, "msg": "not login"}}, "auth"),
            ({"status": 302, "headers": {"Location": "https://elsewhere.example/login"}}, "auth"),
            ({"status": 403, "body": {"code": 403}}, "forbidden"),
            ({"status": 403, "raw": b"<html>captcha verify_center</html>"}, "challenge"),
            ({"status": 200, "headers": {"x-vc-bdturing-parameters": "{}"}}, "challenge"),
            ({"status": 200, "raw": "<html>请完成安全验证</html>".encode()}, "challenge"),
            ({"status": 429, "headers": {"Retry-After": "42"}}, "rate_limited"),
            ({"status": 502}, "offline"),
            ({"status": 200, "raw": b"not json"}, "changed"),
            ({"body": {"code": 0, "data": []}}, "changed"),
            ({"body": {"code": 12345, "msg": "x"}}, "api"),
        ]
        for spec, want in cases:
            self.mock.faults.append((None, spec))
            e = self.kind(list_)
            self.assertEqual(e.kind, want, spec)
            if want == "rate_limited":
                self.assertEqual(e.retry_after, 42)
        # nothing listens: offline
        dead = fast_client("http://127.0.0.1:9", mock_server.GOOD_COOKIE)
        self.assertEqual(self.kind(lambda: dead.list_agents()).kind, "offline")

    def test_a_timeout_is_offline(self):
        c = fast_client(self.mock.base_url, mock_server.GOOD_COOKIE, organization_id=mock_server.ORG)
        c._timeout = 0.3
        self.mock.faults.append((None, {"hang": 1.0}))
        self.assertEqual(self.kind(lambda: c.list_agents()).kind, "offline")

    def test_requests_are_paced(self):
        slept = []
        c = trae_http.Client(self.mock.base_url, mock_server.GOOD_COOKIE, organization_id=mock_server.ORG,
                             sleep=slept.append, clock=lambda: 100.0)
        c.list_agents()
        c.list_agents()
        c.list_agents()
        self.assertEqual(len(slept), 2)
        for s in slept:
            self.assertTrue(0.6 <= s <= 1.2, s)

    def test_cookie_parsing(self):
        self.assertEqual(parse_cookie("Cookie: a=1;  b=2 ;"), "a=1; b=2")
        for bad in ("", "a=1\r\nX-Evil: 1", "novalue", "a b=1", "x" * 20000):
            with self.assertRaises(ValueError):
                parse_cookie(bad)
        self.assertEqual(trae_http.cookie_value("a=1; uid_tt=u2", "uid_tt"), "u2")

    def test_base_url_must_be_https_without_extras(self):
        for bad in ("http://lite.trae.cn", "https://u:p@lite.trae.cn", "https://lite.trae.cn/api",
                    "https://lite.trae.cn?x=1", "javascript:alert(1)", "file:///etc/passwd", ""):
            with self.assertRaises(ValueError, msg=bad):
                trae_http.Client(bad, mock_server.GOOD_COOKIE)
        self.assertEqual(trae_http.Client("https://lite.trae.cn/", mock_server.GOOD_COOKIE).origin,
                         "https://lite.trae.cn")


if __name__ == "__main__":
    unittest.main()
