"""0.2.0 cross-route integration: R1 writes and /agent, R2 QR login and Frontier hints, R3 attachments and scrubbing.

Every upstream here is a loopback mock (the TRAE mock, the R2 RFC6455 Frontier mock, the R3 CDN mock); every id,
cookie, name and text is synthetic.  The tests drive the connector the way the hub does: the scheduler, Frontier
and channel threads run, and a pushed event must reach the /agent channel without waiting for the 5 s channel scan
or the 60 s poll.
"""
import hashlib
import json
import os
import shutil
import sqlite3
import tempfile
import threading
import time
import unittest

from helpers import Case, mock_server
from test_r1_actions_channel import ChannelHub
from test_r2_login_realtime import (ACCOUNT_UID, SET_COOKIES, MockFrontier, encoded_frame, install_get,
                                    manager_settings, wait_until)
from test_r3_media_deeplink import PNG, Cdn
from traelite_persona import connector as conn_mod
from traelite_persona.actions import RESPOND_INTERRUPT, SEND_MESSAGE
from traelite_persona.channel import DEFAULT_SUFFIX
from traelite_persona.frontier import EventRouter
from traelite_persona.scheduler import account_uid_hash
from traelite_persona.store import Store
from traelite_persona.trae_http import UpstreamError
from traelite_persona.wire import RpcError
from traelite_persona.write_store import CARD_SCRUB_META

MAIN = "7200000000000000011"  # pinned project group of the mock world
AGENT = "6100000000000000001"
CHAT = "/api/coze_claw/message/chat"
RESUME = "/api/coze_claw/conversation/resume"
GET_URL = "/api/coze_claw/resource/get_url"
MSG_LIST = "/api/coze_claw/message/list"
LIST_V35 = "/api/bff/conversation/list_v35"
FILE_URI = "u/v020-file"
SIGN_MARKERS = (b"sign=", b"x-tos-signature", b"x-amz-credential")
SECRETS = (b"PUSHSECRET", b"PUSHTOS", b"FILESECRET", b"THUMBSECRET", b"CARDSECRET", b"OPTSECRET", b"LEGACYCARD")
COOKIE_VALUES = ("demo-session-0001", "demo-csrf-0001", "rotated-session-0002")


def signed_files(name="现场.png"):
    return [{"file_name": name, "file_uri": FILE_URI,
             "file_url": "https://files.example.invalid/%s?sign=FILESECRET&x-expires=9" % name,
             "thumb_url": "https://files.example.invalid/thumb?X-Tos-Signature=THUMBSECRET", "is_reference": 0}]


def signed_card(t, mid, interrupt_id):
    raw = mock_server.card(t, AGENT, "示例助手A", interrupt_id, "确认执行",
                           "执行吗？截图 https://cdn.example.invalid/q.png?sign=CARDSECRET", mid=mid)
    v2 = json.loads(raw["content_v2"])
    q = v2["session"]["final"]["agent_card_event"]["cards"][0]["questions"][0]
    # An option without an id whose label carries a signed link: it must be left out, never stored.
    q["options"].append({"label": "看图 https://cdn.example.invalid/o.png?sign=OPTSECRET"})
    raw["content_v2"] = json.dumps(v2, ensure_ascii=False)
    return raw


class V020Case(Case):
    config = {"login_method": "auto"}

    def make(self, store=None, hub=None):
        cfg = {"base_url": self.mock.base_url, "organization_id": mock_server.ORG,
               "enterprise_id": mock_server.ENTERPRISE}
        cfg.update(self.config)
        from helpers import fast_client
        c = conn_mod.Connector(store or Store(os.path.join(self.dir, "traelite.db")), hub or self.hub, cfg,
                               make_client=fast_client, clock=self.clock, hint_interval_ms=0,
                               pending_recheck_ms=50)
        c.loaded.set()
        return c

    def setUp(self):
        super().setUp()
        self.w = self.mock.world
        self.r2 = install_get(self.mock)
        self.cdn = Cdn().start()
        self.addCleanup(self.cdn.stop)
        self.ws = MockFrontier().start()
        self.addCleanup(self.ws.stop)
        self.conn.frontier_url = self.ws.url
        self.conn.frontier_settings = manager_settings()
        self.conn.attachments.allow_origins.add(self.cdn.origin)
        self.chub = ChannelHub(self.hub)
        self.conn.channel.hub = self.chub
        self.conn.channel.retry_delays = ()
        self.conn.channel.sleep = lambda _s: None
        self.addCleanup(self._stop)
        self.get_url_bodies = []
        self.writes = []

        def get_url(body, org, hdrs):
            self.get_url_bodies.append(body)
            return 0, {"urls": [self.cdn.url("/v020.png", sign="SIGNED-CDN")]}

        def write(path):
            def handler(body, org, hdrs):
                self.writes.append((path, body))
                return 0, {"message_id": "v020-write-%d" % len(self.writes)}
            return handler

        self.mock.routes[GET_URL] = get_url
        self.mock.routes[CHAT] = write(CHAT)
        self.mock.routes[RESUME] = write(RESUME)
        self.cdn.set("/v020.png", PNG, headers={"Content-Type": "image/png"})

    def _stop(self):
        try:
            self.conn.stop()
        except Exception:
            pass

    def qr_login(self):
        out = self.conn.login_step({"step": "", "values": {}})
        self.assertEqual(out.get("step"), "scan", out)
        self.r2.polls = [{"state": "confirmed", "cookies": SET_COOKIES}]
        out = self.conn.login_step({"step": "scan", "values": {}})
        self.assertTrue(out.get("done"), out)
        self.assertEqual(self.hub.saved()["login_method"], "qr")
        return out

    def push(self, session_id, msg_id, owner=ACCOUNT_UID):
        payload = {"session_id": session_id}
        if owner:
            payload["_account_id"] = owner
        wait_until(lambda: self.ws.links, message="no Frontier link")
        self.ws.links[-1].send_binary(encoded_frame(event="message", payload=json.dumps(payload).encode(),
                                                    msg_id=msg_id))

    def settle(self):
        """Waits until the connect-time catch-up has run and the mock has been quiet for 0.3 s, so a later message
        can only arrive through a push hint."""
        wait_until(lambda: not self.conn.scheduler._catch_up, message="catch-up never taken")
        last, quiet_since = -1, time.time()
        deadline = time.time() + 5
        while time.time() < deadline:
            n = len(self.mock.calls())
            if n != last:
                last, quiet_since = n, time.time()
            elif time.time() - quiet_since >= 0.3:
                return
            time.sleep(0.02)
        raise AssertionError("scheduler did not go idle")

    def stored(self, mid):
        return self.conn.store.one("SELECT * FROM messages WHERE account_id=? AND message_id=?",
                                   (self.conn.account, mid))

    def tool(self, name, **args):
        return json.loads(self.conn.tools_call({"name": name, "args": args})["text"])

    def disk(self):
        self.conn.store.db.execute("PRAGMA wal_checkpoint(FULL)")
        blob = b""
        for root, _, names in os.walk(self.dir):
            for name in names:
                with open(os.path.join(root, name), "rb") as f:
                    blob += f.read()
        return blob

    def assert_clean(self, blob, what):
        low = blob.lower()
        for marker in SIGN_MARKERS:
            self.assertNotIn(marker, low, what)
        for secret in SECRETS:
            self.assertNotIn(secret, blob, what)


class EndToEndTest(V020Case):
    def test_qr_push_media_agent_card_write_and_privacy(self):
        self.assertNotIn("last_event", self.conn.status({}))
        self.conn.start()
        self.qr_login()
        acct = self.conn.account
        self.assertTrue(acct.endswith("|uid:" + hashlib.sha256(ACCOUNT_UID.encode()).hexdigest()[:16]), acct)
        wait_until(lambda: self.conn.syncer.last_sync > 0, message="first round after login did not run")
        wait_until(lambda: self.conn.frontier is not None and self.conn.frontier.status()["realtime"] == "ws",
                   message="frontier did not connect after QR login")
        self.assertIsNone(self.conn.store.meta("self_user_id:" + acct) or None)
        self.settle()

        # 1. One push for the project group: the owner's /agent with a signed picture, an Agent's file and a card.
        now = self.clock()
        self.w.clock = now
        img = "![截图](https://cdn.example.invalid/s.png?sign=PUSHSECRET&X-Tos-Signature=PUSHTOS)"
        self.w.add(MAIN, mock_server.reply(now - 2000, AGENT, "示例助手A", "现场截图如下", mid="v020-file-1",
                                           files=signed_files()))
        self.w.add(MAIN, mock_server.human(now - 1000, "/agent 总结这张图 " + img, uid=ACCOUNT_UID, nick="本人",
                                           mid="v020-agent-1"))
        # The card is the newest message after the owner's last words, so it is still waiting on the owner.
        self.w.add(MAIN, signed_card(now, "v020-card-1", "v020-int-1"))
        self.w.convs[MAIN]["update_time"] = str(now)
        self.mock.reset_log()
        wakeups = self.conn.frontier.stats["wakeups"]
        started = time.time()
        self.push(MAIN, "v020-push-1")  # carries the raw UID as _account_id: matched by hash, not dropped
        wait_until(lambda: self.chub.received, timeout=4.5, message="pushed /agent did not reach the channel")
        self.assertLess(time.time() - started, 4.5)  # not the 5 s scan nor the 60 s poll
        self.assertEqual(self.conn.frontier.stats["wakeups"], wakeups + 1)
        st = self.conn.status({})  # protocol: last_event is a date-time; the event's name is realtime_event
        self.assertRegex(st["last_event"], r"^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$")
        self.assertEqual(st["realtime_event"], "message")
        self.assertTrue(any(b.get("session_id") == MAIN for _, _, b in self.mock.calls(MSG_LIST)))

        # Login UID and channel identity agree: the hash bridge set the verified own id for the project group.
        self.assertEqual(self.conn.store.meta("self_user_id:" + acct), ACCOUNT_UID)
        self.assertEqual(self.conn.store.meta("self_user_source:" + acct), "passport")
        self.assertEqual(self.stored("v020-agent-1")["mine"], 1)
        handed = self.chub.received[0]
        self.assertEqual(handed["contribution"], "traelite")
        self.assertEqual(handed["message"]["id"], "v020-agent-1")
        self.assertIn("总结这张图", handed["message"]["text"])
        self.assert_clean(json.dumps(handed, ensure_ascii=False).encode(), "channel hand-over")

        # 2. The same hint round fed the card observer (R1) and the scrubbed attachment rows (R3).
        card = self.conn.write_store.card(acct, "v020-card-1", "card:v020-int-1")
        self.assertIsNotNone(card)
        self.assertTrue(card["can_respond"])
        labels = [o["label"] for o in card["questions"][0]["options"]]
        self.assertEqual(labels, ["允许", "拒绝"])
        self.assert_clean(json.dumps(card, ensure_ascii=False).encode(), "observed card")
        self.assertIn("[图片：截图]", self.stored("v020-agent-1")["text"])

        msgs = self.tool("traelite_messages", group_id=MAIN)
        refs = [a["ref"] for it in msgs["messages"] for a in it.get("attachments") or []
                if a["ref"].startswith("m:v020-file-1:")]
        self.assertEqual(len(refs), 1, msgs)
        got = self.conn.tools_call({"name": "traelite_get_attachment", "args": {"ref": refs[0]}})
        self.assertEqual(len(got.get("images") or []), 1)
        self.assertEqual(self.get_url_bodies[-1], {"uris": [FILE_URI]})
        self.assertTrue(self.cdn.calls("/v020.png"))
        for req in self.cdn.calls("/v020.png"):
            self.assertNotIn("cookie", req["headers"])  # the CDN never sees the TRAE cookie

        # 3. /agent answer: quoted reply in the original conversation, suffix enforced, the ref sends once.
        params = {"ref": "v020-ref-1", "text": "图里是测试截图", "kind": "answer", "reply_to": "v020-agent-1"}
        out = self.conn.channel_send(params)
        self.assertTrue(out["message_id"])
        chats = [b for p, b in self.writes if p == CHAT]
        self.assertEqual(len(chats), 1)
        self.assertEqual(chats[0]["session_id"], MAIN)
        self.assertEqual(chats[0]["reference_message_id"], "v020-agent-1")
        self.assertIn(DEFAULT_SUFFIX, json.dumps(chats[0], ensure_ascii=False))
        self.assertEqual(self.conn.channel_send(params), out)
        self.assertEqual(len([1 for p, _ in self.writes if p == CHAT]), 1)

        # 4. respond_interrupt: describe is local only, the confirmed do sends one resume for the pending card.
        pending_id = self.conn.store.one("SELECT request_id FROM agent_pending WHERE account_id=? AND message_id=?",
                                         (acct, "v020-card-1"))["request_id"]
        view = self.tool("traelite_interrupt_card", agent_id=AGENT, pending_id=pending_id)
        self.assertTrue(view["can_respond"], view)
        self.assert_clean(json.dumps(view, ensure_ascii=False).encode(), "traelite_interrupt_card")
        qid = view["questions"][0]["id"]
        args = {"agent_id": AGENT, "pending_id": pending_id, "answers": [{"question_id": qid, "answers": ["allow"]}]}
        before = len(self.mock.calls())
        preview = self.conn.actions_describe({"name": RESPOND_INTERRUPT, "args": args})
        self.assertEqual(len(self.mock.calls()), before)
        self.assert_clean(json.dumps(preview, ensure_ascii=False).encode(), "actions.describe")
        self.conn.actions_do({"name": RESPOND_INTERRUPT, "request_id": "v020-resume-1", "args": args})
        resumes = [b for p, b in self.writes if p == RESUME]
        self.assertEqual(len(resumes), 1)
        self.assertEqual(resumes[0]["id"], "v020-int-1")
        self.assertEqual(resumes[0]["conversation_id"], MAIN)
        self.assertEqual(resumes[0]["claw_id"], AGENT)

        # The answer coming back through the next push is the owner's own message with the AI suffix: no loop.
        t2 = self.clock() + 1000
        self.clock.ms = t2
        self.w.clock = t2
        self.w.add(MAIN, mock_server.human(t2, "/agent 图里是测试截图\n\n" + DEFAULT_SUFFIX, uid=ACCOUNT_UID,
                                           nick="本人", mid="v020-answer-1"))
        self.push(MAIN, "v020-push-2")
        wait_until(lambda: self.stored("v020-answer-1") is not None, message="answer echo not synced")
        self.conn.channel.scan_once()
        self.assertEqual(len(self.chub.received), 1)

        # 5. An unknown write result is kept and never sent again, even with the same confirmed request.
        thread = "u:%s:g:%s" % (self.conn.hash, MAIN)
        self.mock.faults.append((CHAT, {"status": 500, "body": {"code": 500}}))
        chat_calls = len(self.mock.calls(CHAT))
        for _ in range(2):
            with self.assertRaises(RpcError):
                self.conn.actions_do({"name": SEND_MESSAGE, "request_id": "v020-unknown",
                                      "args": {"chat": thread, "text": "未知结果示例"}})
        self.assertEqual(len(self.mock.calls(CHAT)), chat_calls + 1)
        self.assertEqual(self.conn.write_store.op(acct, "action:v020-unknown")["status"], "unknown")

        # 6. Privacy: SQLite + WAL + cache bytes and every public surface hold no signature, and no file_uri,
        #    cookie value or raw UID leaves through outputs or logs.
        self.assert_clean(self.disk(), "sqlite/wal/cache bytes")
        outputs = [json.dumps(self.conn.status({}), ensure_ascii=False),
                   json.dumps(self.conn.inbox_collect({}), ensure_ascii=False),
                   json.dumps(self.conn.archive_changes({"cursor": "", "limit": 500}), ensure_ascii=False),
                   json.dumps(self.conn.thread_page({"thread": thread}), ensure_ascii=False),
                   json.dumps(msgs, ensure_ascii=False), json.dumps(self.tool("traelite_pending"), ensure_ascii=False),
                   json.dumps(view, ensure_ascii=False), json.dumps(preview, ensure_ascii=False),
                   json.dumps(self.chub.received, ensure_ascii=False)]
        public = "\n".join(outputs)
        self.assert_clean(public.encode(), "public outputs")
        self.assertNotIn(FILE_URI, public)
        logs = "\n".join(self.hub.lines) + json.dumps(self.conn.status({}), ensure_ascii=False)
        for secret in COOKIE_VALUES + (ACCOUNT_UID, FILE_URI):
            self.assertNotIn(secret, public if secret in COOKIE_VALUES else logs)
            self.assertNotIn(secret, logs)
        saved = json.dumps(self.hub.saved(), ensure_ascii=False)
        self.assertNotIn(ACCOUNT_UID, saved)


class RenewalIsolationTest(V020Case):
    def test_set_cookie_renewal_keeps_observer_get_url_and_401_is_isolated(self):
        self.qr_login()
        acct = self.conn.account
        client = self.conn.syncer.client
        self.assertTrue(getattr(client, "_traelite_card_observer", False))
        self.conn.syncer.round(force=True)

        rotated = "sessionid=rotated-session-0002; uid_tt=demo-uid-0001; passport_csrf_token=demo-csrf-0001"
        self.mock.cookies.add(rotated)
        self.mock.faults.append((LIST_V35, {"status": 200, "body": {"code": 0, "data": {}},
                                            "headers": {"Set-Cookie": "sessionid=rotated-session-0002; Path=/"}}))
        client.probe()
        self.assertEqual(self.hub.saved()["cookie"], rotated)
        self.assertEqual(self.hub.saved()["account_id"], acct)
        self.assertIs(self.conn.syncer.client, client)  # renewal rewrites the header, the observer stays on

        # The renewed client still feeds the card observer and R3 attachment rows in one hint round.
        t = self.clock()
        self.w.clock = t
        self.w.add(MAIN, signed_card(t - 1000, "v020-card-2", "v020-int-2"))
        self.w.add(MAIN, mock_server.reply(t, AGENT, "示例助手A", "附件", mid="v020-file-2", files=signed_files()))
        self.assertTrue(self.conn.syncer.hint_round([MAIN])["chats"])
        self.assertIsNotNone(self.conn.write_store.card(acct, "v020-card-2", "card:v020-int-2"))
        msg_cookies = {h.get("cookie") for p, h, _ in self.mock.calls(MSG_LIST)}
        self.assertIn(rotated, msg_cookies)
        ref = [a["ref"] for it in self.tool("traelite_messages", group_id=MAIN)["messages"]
               for a in it.get("attachments") or [] if a["ref"].startswith("m:v020-file-2:")][0]
        got = self.conn.tools_call({"name": "traelite_get_attachment", "args": {"ref": ref}})
        self.assertEqual(len(got.get("images") or []), 1)
        self.assertEqual(self.mock.calls(GET_URL)[-1][1].get("cookie"), rotated)
        self.assertTrue(all("cookie" not in r["headers"] for r in self.cdn.calls("/v020.png")))

        # A 401 that clears cookies changes nothing saved and is classified as auth, not as a write or a renewal.
        self.mock.faults.append((MSG_LIST, {"status": 401, "headers": {"Set-Cookie": "sessionid=; Max-Age=0; Path=/"}}))
        self.w.add(MAIN, mock_server.reply(t + 1, AGENT, "示例助手A", "再来一条", mid="v020-after-401"))
        with self.assertRaises(UpstreamError) as cm:
            self.conn.syncer.hint_round([MAIN])
        self.assertEqual(cm.exception.kind, "auth")
        self.assertIn("rotated-session-0002", client.cookie_header())
        self.assertEqual(self.hub.saved()["cookie"], rotated)
        self.assertEqual(self.writes, [])  # read paths never reached the write endpoints
        blob = self.disk()
        for secret in COOKIE_VALUES:
            self.assertNotIn(secret.encode(), blob)
        self.assert_clean(blob, "bytes after renewal and 401")


class IdentityTest(V020Case):
    def test_uid_mismatch_fails_closed_and_router_matches_only_own_hash(self):
        self.qr_login()
        acct = self.conn.account
        self.conn.syncer.round(force=True)
        t = self.clock()
        self.w.clock = t
        # Someone else's /agent in the project group: no hash match, no Agent DM, so nothing becomes "mine".
        self.w.add(MAIN, mock_server.human(t, "/agent 他人指令", uid=mock_server.SELF_UID, mid="v020-other"))
        self.conn.syncer.hint_round([MAIN])
        self.assertEqual(self.stored("v020-other")["mine"], 0)
        self.assertEqual(self.conn.store.meta("self_user_id:" + acct), "")
        self.assertEqual(self.conn.channel.scan_once(), 0)

        router = EventRouter(account=acct, account_hash=conn_mod.acct_hash(acct), clock=lambda: 0.0)
        router.uid_hash = account_uid_hash(acct)
        self.assertIsNotNone(router.route("message", {"session_id": MAIN, "_account_id": ACCOUNT_UID},
                                          service=1778, msg_id="own"))
        self.assertIsNone(router.route("message", {"session_id": MAIN, "_account_id": "someone-else"},
                                       service=1778, msg_id="other"))
        router.self_uid = lambda: "observed-own-id"
        self.assertIsNotNone(router.route("message", {"session_id": MAIN, "_account_id": "observed-own-id"},
                                          service=1778, msg_id="own-2"))
        self.assertEqual(account_uid_hash("personal|label:备注"), "")


class ProtocolShapeTest(V020Case):
    def test_advertised_schemas_are_snake_case_and_status_time_is_a_date(self):
        def keys(obj, path=""):
            if isinstance(obj, dict):
                for k, v in obj.items():
                    if path.endswith("properties"):
                        yield from keys(v, path + "." + k)
                        continue
                    yield k
                    yield from keys(v, path + "." + k)
            elif isinstance(obj, list):
                for v in obj:
                    yield from keys(v, path)

        for listing in (self.conn.tools_list({}), self.conn.actions_list({})):
            bad = [k for k in keys(listing) if k != k.lower()]
            self.assertEqual(bad, [], listing)
        self.assertEqual(len(self.conn.actions_list({})["tools"]), 3)
        with self.assertRaises(RpcError):  # advertised loosely, still enforced strictly
            self.conn.actions_describe({"name": SEND_MESSAGE, "args": {"chat": "x", "text": "y", "extra": 1}})
        st = self.conn.status({})
        self.assertNotIn("last_event", st)
        self.assertEqual(st["realtime_event"], "")


class ManifestTest(unittest.TestCase):
    def test_merged_manifest_is_one_package(self):
        import fnmatch
        from helpers import MANIFEST
        with open(MANIFEST, encoding="utf-8") as f:
            m = json.load(f)
        self.assertEqual(m["version"], "0.2.2")
        self.assertEqual(m["permissions"]["network"], ["config:base_url", "frontier-lite.trae.cn", "static.traecn.site"])
        self.assertFalse(any("*" in h for h in m["permissions"]["network"]))
        c = m["contributes"]["connectors"][0]
        self.assertEqual(c["capabilities"], ["status", "tools", "actions", "events", "inbox", "settle", "archive",
                                             "threads", "login", "fallback"])
        self.assertEqual(c["confirm_always"], ["traelite_*"])
        actions = [a["name"] for a in conn_mod.ActionService.actions_list(None, {})["tools"]]
        self.assertEqual(sorted(actions), ["traelite_reply_message", "traelite_respond_interrupt",
                                           "traelite_send_message"])
        for name in actions:
            self.assertTrue(any(fnmatch.fnmatch(name, p) for p in c["confirm_always"]), name)
        tools = {t["name"] for t in conn_mod.TOOLS}
        self.assertFalse(tools & set(actions))  # no write hides behind a read-only tool
        self.assertEqual(m["contributes"]["channel"][0]["connector"], "traelite")
        self.assertEqual(set(m["configuration"]["properties"]), set(conn_mod.CONFIG_DEFAULTS))
        for key, value in conn_mod.CONFIG_DEFAULTS.items():
            prop = m["configuration"]["properties"][key]
            if "default" in prop:
                self.assertEqual(prop["default"], value, key)
        with open(os.path.join(os.path.dirname(MANIFEST), "assistant", "instructions.md"), encoding="utf-8") as f:
            text = f.read()
        for name in sorted(tools | set(actions)):
            self.assertIn(name, text)


class StorageCoexistenceTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(prefix="traelite-v020-")
        self.addCleanup(shutil.rmtree, self.dir, True)
        self.path = os.path.join(self.dir, "traelite.db")

    def test_v1_database_with_r1_tables_upgrades_scrubs_and_shares_one_writer(self):
        from helpers import Clock, FakeHub
        clock = Clock()
        legacy_q = [{"id": "q1", "header": "旧卡片", "question": "看 https://cdn.example.invalid/a.png?sign=LEGACYCARD",
                     "option_type": "permission_request",
                     "options": [{"option_id": "allow", "label": "允许"},
                                 {"option_id": "https://x.invalid/?sign=LEGACYCARD", "label": "坏选项"}]}]
        s = Store(self.path)
        conn_mod.WriteStore(s, clock)  # an R1 build had created its tables on this file
        now = clock()
        s.db.execute("INSERT INTO interrupt_cards(account_id,message_id,card_key,interrupt_id,questions_json,"
                     "can_respond,observed_at_ms,updated_at_ms) VALUES('acct','m1','card:i1','i1',?,1,?,?)",
                     (json.dumps(legacy_q, ensure_ascii=False), now, now))
        s.db.execute("INSERT INTO write_ops(account_id,op_key,args_hash,status,created_at_ms,updated_at_ms) "
                     "VALUES('acct','action:old','h','unknown',?,?)", (now, now))
        s.db.execute("INSERT INTO groups(account_id,group_id,title,created_at_ms,updated_at_ms) "
                     "VALUES('acct','g1','保留群',?,?)", (now, now))
        s.db.execute("INSERT INTO messages(account_id,scope,group_id,message_id,text,sent_at_ms,created_at_ms) "
                     "VALUES('acct','group','g1','m1','旧图 ![x](https://cdn.example.invalid/?sign=LEGACYCARD)',?,?)",
                     (now, now))
        s.db.execute("DELETE FROM meta WHERE key=?", (CARD_SCRUB_META,))
        s.db.execute("PRAGMA user_version = 1")
        s.close()

        hub = FakeHub()
        c = conn_mod.Connector(Store(self.path), hub, {"base_url": "https://lite.trae.cn"}, clock=clock)
        self.addCleanup(c.store.close)
        self.assertEqual(c.store.db.execute("PRAGMA user_version").fetchone()[0], 2)
        tables = {r[0] for r in c.store.db.execute("SELECT name FROM sqlite_master WHERE type='table'")}
        for name in ("write_ops", "interrupt_cards", "channel_requests", "attachments", "attachment_locators"):
            self.assertIn(name, tables)
        self.assertEqual(c.write_store.op("acct", "action:old")["status"], "unknown")  # kept: never resent
        card = c.write_store.card("acct", "m1", "card:i1")
        self.assertEqual([o["option_id"] for o in card["questions"][0]["options"]], ["allow"])
        self.assertNotIn("sign=", json.dumps(card))
        self.assertEqual(c.store.meta(CARD_SCRUB_META), "1")
        self.assertIsNotNone(c.store.one("SELECT 1 FROM messages WHERE message_id='m1'"))

        # One connection and one RLock serve the sync writer and the write bookkeeping: no "database is locked".
        errors = []

        def writer(prefix):
            try:
                for i in range(60):
                    key = "action:%s-%d" % (prefix, i)
                    c.write_store.begin_op("acct", key, "digest")
                    c.write_store.finish_op("acct", key, "done", {"message_id": key})
                    c.write_store.claim_channel_request("acct", "%s-%d" % (prefix, i), i, "g1", "", "")
                    with c.store.tx() as db:
                        c.store.set_meta("probe:%s" % prefix, str(i), db)
            except Exception as e:  # pragma: no cover - the assertion below reports it
                errors.append(repr(e))

        threads = [threading.Thread(target=writer, args=(p,)) for p in ("a", "b", "c")]
        for t in threads:
            t.start()
        reader = sqlite3.connect(self.path, timeout=5)
        for _ in range(20):
            reader.execute("SELECT COUNT(*) FROM write_ops").fetchone()
        reader.close()
        for t in threads:
            t.join(10)
        self.assertEqual(errors, [])
        self.assertEqual(c.store.one("SELECT COUNT(*) AS n FROM write_ops")["n"], 181)

        c.store.db.execute("PRAGMA wal_checkpoint(FULL)")
        blob = b""
        for name in os.listdir(self.dir):
            p = os.path.join(self.dir, name)
            if os.path.isfile(p):
                with open(p, "rb") as f:
                    blob += f.read()
        self.assertNotIn(b"LEGACYCARD", blob)
        self.assertNotIn(b"sign=", blob.lower())


class HarAlignmentTest(unittest.TestCase):
    def test_frontier_space_account_and_stream_quiet(self):
        router = EventRouter(account="org:org_123|uid:deadbeef00001111", account_hash="h", clock=lambda: 0.0)
        router.space_account = "7500000000000000001"
        self.assertIsNotNone(router.route("message", {"session_id": MAIN, "_account_id": "7500000000000000001"},
                                          service=33555657, msg_id="org-1"))
        self.assertIsNone(router.route("message", {"session_id": MAIN, "_account_id": "7500000000000000002"},
                                       service=33555657, msg_id="org-other"))
        self.assertIsNone(router.route("stream", {"session_id": MAIN, "_account_id": "7500000000000000001"},
                                       service=33555657, msg_id="stream-1"))
        self.assertIsNotNone(router.route("task", {"session_id": MAIN, "_account_id": "7500000000000000001"},
                                          service=33555657, msg_id="task-1"))
        self.assertIsNotNone(router.route("background_task", {"session_id": MAIN, "_account_id": "7500000000000000001"},
                                          service=33555657, msg_id="bg-1"))

    def test_cdn_webp_transcoding_allowed_for_raster_only(self):
        from traelite_persona import attachments as att_mod
        webp = b"RIFF\x20\x00\x00\x00WEBPVP8 "
        png = b"\x89PNG\r\n\x1a\nxxxx"
        self.assertTrue(att_mod._magic_ok("photo.jpg", webp))
        self.assertTrue(att_mod._magic_ok("shot.png", webp))
        self.assertTrue(att_mod._content_type_ok("photo.jpg", "image/webp"))
        self.assertTrue(att_mod._content_type_ok("shot.png", "image/webp"))
        self.assertFalse(att_mod._magic_ok("photo.jpg", png))
        self.assertFalse(att_mod._magic_ok("photo.jpg", b"<html><body>x</body></html>"))
        self.assertFalse(att_mod._content_type_ok("photo.jpg", "image/svg+xml"))
        self.assertFalse(att_mod._magic_ok("doc.pdf", webp))

    def test_chat_payload_arrays_and_question_ask_user_question(self):
        from traelite_persona.write_client import WriteClient, _ask_card
        sent = []

        class _Client:
            def post(self, path, body):
                sent.append((path, body))
                return {"message_id": "m-1"}

        WriteClient(_Client()).chat("s1", "hello", reference_message_id="ref-1")
        self.assertEqual(sent[0][0], CHAT)
        self.assertEqual(sent[0][1]["files"], [])
        self.assertEqual(sent[0][1]["skill_ids"], [])
        self.assertEqual(sent[0][1]["at_members"], [])
        self.assertEqual(sent[0][1]["reference_cards"], [])
        self.assertEqual(sent[0][1]["plugins"], [])
        self.assertEqual(sent[0][1]["reference_message_id"], "ref-1")

        ev = {"type": "question.ask_user_question", "interrupt_id": "iid-1", "agent_id": "ag-1",
              "questions": [{"id": "q1", "question": "ok?", "option_type": "select",
                             "options": [{"optionId": "yes", "label": "Yes"}]}]}
        card = _ask_card(ev, {"status": "pending"}, "m1", "s1", "ag-1")
        self.assertEqual(card["request_type"], "question.ask_user_question")


if __name__ == "__main__":
    unittest.main()
