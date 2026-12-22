"""R1 writes and the /agent channel against synthetic local data and a separate write/resume HTTP handler.

All ids, names and texts are placeholders.  The handler only implements the two write endpoints; read state is
inserted through the same Store/Tx surface the synchronizer uses.
"""
import fnmatch
import json
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from helpers import MANIFEST, Case, fast_client
from traelite_persona import main
from traelite_persona.actions import (RESPOND_INTERRUPT, REPLY_MESSAGE, SEND_MESSAGE, ActionService)
from traelite_persona.channel import (CANNOT_SEND, DEFAULT_SUFFIX, ChannelService, agent_request, normalize_suffix)
from traelite_persona.store import Store
from traelite_persona.wire import RpcError
from traelite_persona.write_store import WriteStore

GROUP = "group-r1"
OTHER_GROUP = "group-r1-other"
AGENT = "agent-r1"
OTHER_AGENT = "agent-r1-other"
USER = "user-r1"
OTHER_USER = "user-r1-other"
TOPIC = "topic-r1"
MESSAGE = "message-r1"
QUESTION = "question-r1"
INTERRUPT = "interrupt-r1"
PENDING = MESSAGE + "#card:" + INTERRUPT


class WriteMock:
    """A tiny synthetic TRAE write endpoint with queued faults and request-body capture."""

    def __init__(self):
        self.requests = []
        self.specs = []
        self.lock = threading.Lock()
        mock = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                length = int(self.headers.get("Content-Length") or 0)
                try:
                    body = json.loads(self.rfile.read(length) or b"{}")
                except ValueError:
                    body = {}
                with mock.lock:
                    spec = mock.specs.pop(0) if mock.specs else {}
                    mock.requests.append((self.path, body))
                entered = spec.get("entered")
                if entered:
                    entered.set()
                gate = spec.get("gate")
                if gate:
                    gate.wait(3)
                status = int(spec.get("status", 200))
                doc = spec.get("body")
                if doc is None:
                    if status == 200:
                        doc = {"code": 0, "data": {"message_id": "write-msg-%d" % len(mock.requests)}}
                    else:
                        doc = {"code": status, "msg": "synthetic failure"}
                raw = doc if isinstance(doc, bytes) else json.dumps(doc).encode()
                self.send_response(status)
                self.send_header("Content-Type", "text/html" if isinstance(doc, bytes) else "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                try:
                    self.wfile.write(raw)
                except (BrokenPipeError, ConnectionResetError):
                    pass

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.base_url = "http://127.0.0.1:%d" % self.server.server_port

    def stop(self):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=2)

    def fail(self, status=500, code=None, body=None):
        if body is None:
            body = {"code": status if code is None else code, "msg": "synthetic"}
        self.specs.append({"status": status, "body": body})

    def count(self, path=None):
        return len([1 for p, _ in self.requests if path is None or p == path])


class ChannelHub:
    def __init__(self, inner):
        self.inner = inner
        self.received = []
        self.failures = 0

    def call(self, method, params):
        if method == "channel.receive":
            if self.failures:
                self.failures -= 1
                raise RuntimeError("synthetic hub outage")
            self.received.append(params)
            return {}
        return self.inner.call(method, params)


class R1Case(Case):
    def setUp(self):
        super().setUp()
        self.assertTrue(self.login()["done"])
        self.acct = self.conn.account
        self.conn.store.set_meta("self_user_id:" + self.acct, USER)
        self.write = WriteMock()
        self.addCleanup(self.write.stop)
        self.client = fast_client(self.write.base_url, "sessionid=r1-demo")
        self.conn.syncer.client = self.client
        self.chub = ChannelHub(self.hub)
        self.conn.channel.hub = self.chub
        self.conn.channel.retry_delays = ()
        self.conn.channel.sleep = lambda _seconds: None
        self.add_group(GROUP)
        self.add_agent(AGENT)
        self.thread = "u:%s:g:%s" % (self.conn.hash, GROUP)

    def add_group(self, gid=GROUP, title="示例项目群", claw=AGENT, is_dm=0, workspace="示例工作空间"):
        now = self.clock()
        with self.conn.store.tx() as db:
            db.execute(
                "INSERT OR IGNORE INTO groups(account_id,group_id,title,workspace_id,workspace_name,claw_id,"
                "is_project,is_agent_dm,in_scope,created_at_ms,updated_at_ms) VALUES(?,?,?,?,?,?,1,?,1,?,?)",
                (self.acct, gid, title, "workspace-r1", workspace, claw, is_dm, now, now))

    def add_agent(self, agent_id=AGENT, name="示例 Agent"):
        now = self.clock()
        with self.conn.store.tx() as db:
            db.execute("INSERT OR IGNORE INTO agents(account_id,agent_id,name,created_at_ms,updated_at_ms) "
                       "VALUES(?,?,?,?,?)", (self.acct, agent_id, name, now, now))

    def add_message(self, mid, text="示例消息", sender=USER, mine=1, group=GROUP, thread="", parent="",
                    discovery="live", sent_at=None, mtype="TEXT"):
        row = {"message_id": mid, "thread_id": thread, "parent_id": parent, "sender_id": sender,
               "sender_name": "示例成员" if not mine else "示例本人", "sender_kind": "person",
               "mine": int(mine), "type": mtype, "message_type": "human", "text": text,
               "sent_at_ms": sent_at or self.clock(), "upstream_position": str(sent_at or self.clock())}
        with self.conn.store.tx() as db:
            seqs = self.conn.store.insert_messages(db, self.acct, group, [row], discovery, self.clock())
        if not seqs:
            raise AssertionError("message not inserted: " + mid)
        return dict(self.conn.store.one("SELECT * FROM messages WHERE account_id=? AND group_id=? AND message_id=?",
                                        (self.acct, group, mid)))

    def add_pending(self, agent=AGENT, pending_id=PENDING, message_id=MESSAGE, group=GROUP, source="card"):
        self.add_agent(agent)
        now = self.clock()
        with self.conn.store.tx() as db:
            db.execute(
                "INSERT OR IGNORE INTO agent_pending(account_id,agent_id,request_id,source,group_id,message_id,kind,"
                "title,detail,requested_at_ms,status,first_seen_at_ms,last_seen_at_ms) "
                "VALUES(?,?,?,?,?,?,'permission','示例确认','示例详情',?,'pending',?,?)",
                (self.acct, agent, pending_id, source, group, message_id, now, now, now))

    def add_card(self, agent=AGENT, message_id=MESSAGE, iid=INTERRUPT, qid=QUESTION, tool_id="",
                 request_type="permission_request", option_type="permission_request", multi=False,
                 other=False, status="pending", can=True):
        options = [{"option_id": "allow-r1", "label": "允许"},
                   {"option_id": "deny-r1", "label": "拒绝"}]
        questions = [{"id": qid, "header": "示例权限", "question": "是否执行示例操作？",
                      "option_type": "multi_select" if multi else option_type,
                      "options": options, "with_other_input": other}]
        self.conn.write_store.upsert_card(self.acct, {
            "message_id": message_id, "card_key": "card:" + iid if iid else "tool:" + (tool_id or qid),
            "agent_id": agent, "claw_id": agent, "interrupt_id": iid, "session_id": GROUP,
            "request_type": request_type, "tool_use_id": tool_id, "questions": questions,
            "status": status, "can_respond": can})
        return questions

    def permission_pending(self, mid=MESSAGE, iid=INTERRUPT, qid=QUESTION, agent=AGENT, **card_kw):
        self.add_message(mid, "[待确认卡片] 示例确认", sender=agent, mine=0, mtype="CARD")
        pending_id = mid + "#card:" + iid
        self.add_pending(agent=agent, pending_id=pending_id, message_id=mid)
        self.add_card(agent=agent, message_id=mid, iid=iid, qid=qid, **card_kw)
        return pending_id

    def ask_pending(self, mid="message-ask", iid="interrupt-ask", qid="question-ask", agent=AGENT):
        self.add_message(mid, "[待确认卡片] 示例问答", sender=agent, mine=0, mtype="CARD")
        pending_id = mid + "#q:" + qid
        self.add_pending(agent=agent, pending_id=pending_id, message_id=mid)
        self.add_card(agent=agent, message_id=mid, iid=iid, qid=qid, tool_id="tool-r1",
                      request_type="user.ask_answer", option_type="select", multi=True, other=True)
        return pending_id

    def action_args(self, text="全文-示例", topic=""):
        args = {"chat": self.thread, "text": text}
        if topic:
            args["topic_id"] = topic
        return args

    def do_send(self, request_id="req-1", text="全文-示例", name=SEND_MESSAGE, extra=None):
        args = self.action_args(text)
        if extra:
            args.update(extra)
        return self.conn.actions_do({"name": name, "args": args, "request_id": request_id})

    def receive_agent(self, mid="agent-request", text="/agent 总结", **kw):
        m = self.add_message(mid, text, **kw)
        self.assertEqual(self.conn.channel.scan_once(), 1)
        return m

    def send_channel(self, mid="agent-request", ref="ref-1", text="回复-示例", kind="answer", **extra):
        params = {"ref": ref, "text": text, "kind": kind, "reply_to": mid}
        params.update(extra)
        return self.conn.channel_send(params)

    def last_body(self):
        path, body = self.write.requests[-1]
        self.assertIn(path, ("/api/coze_claw/message/chat", "/api/coze_claw/conversation/resume"))
        return body


class ManifestAndProtocolTest(unittest.TestCase):
    def test_manifest_covers_every_write_and_no_auto_confirm(self):
        with open(MANIFEST, encoding="utf-8") as f:
            raw = f.read()
        manifest = json.loads(raw)
        connector = manifest["contributes"]["connectors"][0]
        self.assertIn("actions", connector["capabilities"])
        patterns = connector["confirm_always"]
        for action in (SEND_MESSAGE, REPLY_MESSAGE, RESPOND_INTERRUPT):
            self.assertTrue(any(fnmatch.fnmatch(action, p) for p in patterns), action)
        self.assertNotIn("approval_protocol", raw)
        self.assertNotIn("auto_confirm", raw)
        self.assertEqual(manifest["contributes"]["channel"][0]["capabilities"]["max_text"], 3800)

    def test_plugin_routes_only_known_contribution(self):
        plugin = main.Plugin({"id": "traelitex", "version": "0.2.0", "contributes": {}})

        class Fake:
            methods = {}
            channel_methods = {"send": lambda p: {"ok": True}, "typing": lambda p: {}}

        plugin.connector = Fake()
        self.assertEqual(plugin.handle("channel.typing", {"contribution": "traelite"}), {})
        with self.assertRaises(RpcError) as e:
            plugin.handle("channel.send", {"contribution": "other"})
        self.assertEqual(e.exception.code, "no_contribution")
        with self.assertRaises(RpcError) as e:
            plugin.handle("channel.unknown", {"contribution": "other"})
        self.assertEqual(e.exception.code, "unknown_method")


class DescribeAndIdempotencyTest(R1Case):
    def test_describe_is_local_and_shows_target_full_text_quote_and_options(self):
        self.add_group(OTHER_GROUP, title="另一个群")
        quoted = self.add_message("quoted-r1", "被引用的完整示例正文")
        args = {"chat": self.thread + ":t:" + TOPIC, "text": "待确认全文\n第二行",
                "reply_to": quoted["message_id"]}
        # The quoted message belongs to the main topic, so a topic-scoped reference is rejected before network.
        with self.assertRaises(RpcError):
            self.conn.actions_describe({"name": REPLY_MESSAGE, "args": args})
        quoted["thread_id"] = TOPIC
        self.conn.store.db.execute("UPDATE messages SET thread_id=? WHERE message_id=?", (TOPIC, quoted["message_id"]))
        out = self.conn.actions_describe({"name": REPLY_MESSAGE, "args": args})
        self.assertIn("示例项目群", out["summary"])
        self.assertIn("示例工作空间", out["summary"])
        self.assertIn(TOPIC, out["summary"])
        self.assertIn("被引用的完整示例正文", out["summary"])
        self.assertIn("待确认全文\n第二行", out["summary"])
        self.assertEqual(self.write.requests, [])

        pending = self.permission_pending()
        out = self.conn.actions_describe({"name": RESPOND_INTERRUPT, "args": {
            "agent_id": AGENT, "pending_id": pending,
            "answers": [{"question_id": QUESTION, "answers": ["allow-r1"]}]}})
        self.assertIn("允许", out["summary"])
        self.assertIn("answered", out["summary"])
        self.assertIn("示例 Agent", out["summary"])
        self.assertEqual(self.write.requests, [])

    def test_bad_targets_cards_and_options_fail_before_http(self):
        self.add_group(OTHER_GROUP, title="另一个群")
        other = self.add_message("other-message", "别的群消息", group=OTHER_GROUP)
        with self.assertRaises(RpcError):
            self.do_send(name=REPLY_MESSAGE, extra={"reply_to": other["message_id"]})
        with self.assertRaises(RpcError):
            self.do_send(extra={"chat": self.thread + ":t:" + TOPIC, "topic_id": "topic-other"})
        with self.assertRaises(RpcError):
            self.conn.actions_describe({"name": SEND_MESSAGE, "args": {"chat": "missing-group", "text": "x"}})

        pending = self.permission_pending()
        bad_answers = [
            [{"question_id": QUESTION, "answers": ["allow-r1", "deny-r1"]}],
            [{"question_id": QUESTION, "answers": ["made-up"]}],
            [{"question_id": "unknown-q", "answers": ["allow-r1"]}],
            [],
        ]
        for answers in bad_answers:
            with self.assertRaises(RpcError):
                self.conn.actions_describe({"name": RESPOND_INTERRUPT, "args": {
                    "agent_id": AGENT, "pending_id": pending, "answers": answers}})
        self.assertEqual(self.write.requests, [])

        self.conn.store.db.execute("UPDATE agent_pending SET status='resolved' WHERE request_id=?", (pending,))
        with self.assertRaises(RpcError):
            self.conn.actions_describe({"name": RESPOND_INTERRUPT, "args": {
                "agent_id": AGENT, "pending_id": pending,
                "answers": [{"question_id": QUESTION, "answers": ["allow-r1"]}]}})
        self.assertEqual(self.write.requests, [])

    def test_same_request_id_survives_restart_and_conflicting_args_fail(self):
        first = self.do_send()
        self.assertEqual(first["message_ref"], "write-msg-1")
        again = self.do_send()
        self.assertEqual(again["message_ref"], "write-msg-1")
        self.assertEqual(self.write.count(), 1)
        with self.assertRaises(RpcError) as e:
            self.do_send(text="不同正文", request_id="req-1")
        self.assertEqual(e.exception.code, "request_id_conflict")
        self.assertEqual(self.write.count(), 1)

        path = self.conn.store.path
        store2 = Store(path)
        self.addCleanup(store2.close)
        writes2 = WriteStore(store2, self.clock)
        actions2 = ActionService(store2, writes2, lambda: self.acct, lambda: self.conn.hash,
                                 lambda: self.client)
        out = actions2.do({"name": SEND_MESSAGE, "args": self.action_args(), "request_id": "req-1"})
        self.assertEqual(out["message_ref"], "write-msg-1")
        self.assertEqual(self.write.count(), 1)

    def test_unknown_result_is_persisted_and_never_resent(self):
        self.write.fail(500)
        with self.assertRaises(RpcError) as e:
            self.do_send(request_id="req-unknown")
        self.assertEqual(e.exception.code, "offline")
        self.assertEqual(self.write.count(), 1)
        row = self.conn.write_store.op(self.acct, "action:req-unknown")
        self.assertEqual(row["status"], "unknown")
        with self.assertRaises(RpcError) as e:
            self.do_send(request_id="req-unknown")
        self.assertEqual(e.exception.code, "offline")
        self.assertEqual(self.write.count(), 1)

    def test_explicit_business_rejection_is_not_unknown(self):
        with self.assertRaises(RpcError) as e:
            self.conn.actions_do({"name": SEND_MESSAGE, "args": self.action_args(), "request_id": "req-auto",
                                  "approval_mode": "auto_confirm"})
        self.assertEqual(e.exception.code, "auto_confirm_rejected")
        self.assertEqual(self.write.requests, [])
        self.write.fail(200, code=77001)
        with self.assertRaises(RpcError) as e:
            self.do_send(request_id="req-rejected")
        self.assertEqual(e.exception.code, "upstream_rejected")
        self.assertEqual(self.conn.write_store.op(self.acct, "action:req-rejected")["status"], "failed")
        self.assertEqual(self.write.count(), 1)

    def test_any_auto_confirm_presence_and_unnegotiated_approval_mode_fail_before_http(self):
        bad_auto_confirm = (1, "true", {}, [], True, False, None)
        for i, value in enumerate(bad_auto_confirm):
            request_id = "req-bypass-auto-%d" % i
            with self.subTest(auto_confirm=value):
                with self.assertRaises(RpcError) as cm:
                    self.conn.actions_do({"name": SEND_MESSAGE, "args": self.action_args(),
                                          "request_id": request_id, "auto_confirm": value})
                self.assertEqual(cm.exception.code, "auto_confirm_rejected")
                self.assertIsNone(self.conn.write_store.op(self.acct, "action:" + request_id))

        bad_approval_modes = ("auto_confirm", "manual", "", 1, True, {}, [], None)
        for i, value in enumerate(bad_approval_modes):
            request_id = "req-bypass-mode-%d" % i
            expected = "auto_confirm_rejected" if value == "auto_confirm" else "invalid_params"
            with self.subTest(approval_mode=value):
                with self.assertRaises(RpcError) as cm:
                    self.conn.actions_do({"name": SEND_MESSAGE, "args": self.action_args(),
                                          "request_id": request_id, "approval_mode": value})
                self.assertEqual(cm.exception.code, expected)
                self.assertIsNone(self.conn.write_store.op(self.acct, "action:" + request_id))
        self.assertEqual(self.write.requests, [])

    def test_timeout_is_unknown_and_not_retried(self):
        class TimeoutClient:
            def __init__(self):
                self.calls = 0

            def post(self, _path, _body):
                self.calls += 1
                raise TimeoutError("synthetic timeout")

        client = TimeoutClient()
        self.conn.syncer.client = client
        with self.assertRaises(RpcError) as e:
            self.do_send(request_id="req-timeout")
        self.assertEqual(e.exception.code, "unknown_result")
        with self.assertRaises(RpcError):
            self.do_send(request_id="req-timeout")
        self.assertEqual(client.calls, 1)
        self.assertEqual(self.conn.write_store.op(self.acct, "action:req-timeout")["status"], "unknown")

    def test_reference_and_topic_come_from_the_same_message(self):
        quoted = self.add_message("quoted-topic", "话题里的引用", thread=TOPIC)
        self.do_send(name=REPLY_MESSAGE, extra={"reply_to": quoted["message_id"]}, request_id="req-topic")
        body = self.last_body()
        self.assertEqual(body["session_id"], GROUP)
        self.assertEqual(body["conversation_id"], TOPIC)
        self.assertEqual(body["reference_message_id"], quoted["message_id"])
        self.assertNotIn("topic_id", body)

        with self.assertRaises(RpcError):
            self.conn.actions_do({"name": SEND_MESSAGE,
                                  "args": {"chat": self.thread + ":t:" + TOPIC, "text": "x",
                                           "topic_id": "topic-other"}, "request_id": "req-conflict"})
        self.assertEqual(self.write.count(), 1)


class ApprovalTest(R1Case):
    def test_permission_and_ask_payloads_are_exact(self):
        pending = self.permission_pending()
        self.conn.actions_do({"name": RESPOND_INTERRUPT, "request_id": "resume-allow", "args": {
            "agent_id": AGENT, "pending_id": pending,
            "answers": [{"question_id": QUESTION, "answers": ["allow-r1"]}]}})
        body = self.last_body()
        self.assertEqual(body["claw_id"], AGENT)
        self.assertEqual(body["conversation_id"], GROUP)  # never the message's child topic
        self.assertEqual(body["id"], INTERRUPT)
        payload = json.loads(body["chat_payload"])
        self.assertEqual(payload, {"type": "permission_request",
                                    "answers": {QUESTION: {"answers": ["allow-r1"]}}, "state": "answered"})

        ask = self.ask_pending()
        self.conn.actions_do({"name": RESPOND_INTERRUPT, "request_id": "resume-ask", "args": {
            "agent_id": AGENT, "pending_id": ask,
            "answers": [{"question_id": "question-ask", "answers": ["allow-r1", "deny-r1"]}]}})
        body = self.last_body()
        payload = json.loads(body["chat_payload"])
        self.assertEqual(payload["type"], "user.ask_answer")
        self.assertEqual(payload["tool_use_id"], "tool-r1")
        self.assertEqual(payload["answers"], {"question-ask": {"answers": ["allow-r1", "deny-r1"]}})
        self.assertEqual(payload["state"], "answered")

    def test_deny_uses_the_option_id_and_expiry_stops_resubmission(self):
        pending = self.permission_pending(mid="message-deny", iid="interrupt-deny", qid="question-deny")
        self.conn.actions_do({"name": RESPOND_INTERRUPT, "request_id": "resume-deny", "args": {
            "agent_id": AGENT, "pending_id": pending,
            "answers": [{"question_id": "question-deny", "answers": ["deny-r1"]}]}})
        payload = json.loads(self.last_body()["chat_payload"])
        self.assertEqual(payload["answers"]["question-deny"]["answers"], ["deny-r1"])

        expired = self.permission_pending(mid="message-expired", iid="interrupt-expired",
                                          qid="question-expired")
        self.write.fail(200, code=100000011)
        with self.assertRaises(RpcError) as e:
            self.conn.actions_do({"name": RESPOND_INTERRUPT, "request_id": "resume-expired", "args": {
                "agent_id": AGENT, "pending_id": expired,
                "answers": [{"question_id": "question-expired", "answers": ["allow-r1"]}]}})
        self.assertEqual(e.exception.code, "card_expired")
        card = self.conn.write_store.card(self.acct, "message-expired", "card:interrupt-expired")
        self.assertEqual(card["status"], "expired")
        with self.assertRaises(RpcError):
            self.conn.actions_do({"name": RESPOND_INTERRUPT, "request_id": "resume-expired-2", "args": {
                "agent_id": AGENT, "pending_id": expired,
                "answers": [{"question_id": "question-expired", "answers": ["allow-r1"]}]}})
        self.assertEqual(self.write.count("/api/coze_claw/conversation/resume"), 2)  # deny + expired only

    def test_same_interrupt_id_on_two_agents_does_not_cross_cards(self):
        other_pending = self.permission_pending(mid="message-agent-other", iid=INTERRUPT,
                                                qid="question-other", agent=OTHER_AGENT)
        # The helper's card session/agent is the other agent; the default card remains distinct by message/agent.
        self.add_card(agent=OTHER_AGENT, message_id="message-agent-other", iid=INTERRUPT,
                      qid="question-other")
        with self.assertRaises(RpcError):
            self.conn.actions_describe({"name": RESPOND_INTERRUPT, "args": {
                "agent_id": AGENT, "pending_id": other_pending,
                "answers": [{"question_id": "question-other", "answers": ["allow-r1"]}]}})
        self.assertEqual(self.write.requests, [])

    def test_read_only_interrupt_card_and_observer(self):
        pending = self.permission_pending()
        out = self.tool("traelite_interrupt_card", agent_id=AGENT, pending_id=pending)
        self.assertTrue(out["can_respond"])
        self.assertEqual(out["request_type"], "permission_request")
        self.assertEqual(out["conversation_id"], GROUP)
        self.assertEqual(out["questions"][0]["options"][0]["option_id"], "allow-r1")
        self.assertEqual(self.write.requests, [])

        # A fresh message/list response is parsed without keeping the raw card.
        observed_card = {
            "render": "custom", "interrupt_id": "interrupt-observed",
            "request": {"agentId": AGENT, "type": "permission_request"},
            "questions": [{"id": "question-observed", "header": "示例", "question": "继续？",
                           "optionType": "permission_request",
                           "options": [{"optionId": "yes-r1", "label": "允许"},
                                       {"optionId": "no-r1", "label": "拒绝"}]}],
        }
        event = {"session": {"final": {"agent_card_event": {"cards": [observed_card]}}}}
        raw = {"id": "message-observed", "message_type": "agent.card",
               "sender": {"user_type": 2, "claw_id": AGENT},
               "content_v2": json.dumps(event)}
        from traelite_persona.write_client import observe_messages
        self.add_pending(pending_id="message-observed#card:interrupt-observed", message_id="message-observed")
        observe_messages(self.conn.write_store, self.acct, GROUP, {"messages": [raw]})
        card = self.conn.write_store.card(self.acct, "message-observed", "card:interrupt-observed")
        self.assertTrue(card["can_respond"])
        self.assertEqual(card["questions"][0]["options"][0]["option_id"], "yes-r1")
        self.assertNotIn("raw", card)

        ppt = dict(observed_card, render="ppt", interrupt_id="interrupt-ppt")
        ppt_event = {"session": {"final": {"agent_card_event": {"cards": [ppt]}}}}
        ppt_raw = dict(raw, id="message-ppt", content_v2=json.dumps(ppt_event))
        observe_messages(self.conn.write_store, self.acct, GROUP, {"messages": [ppt_raw]})
        self.assertIsNone(self.conn.write_store.card(self.acct, "message-ppt", "card:interrupt-ppt"))


class ChannelTest(R1Case):
    def test_own_fresh_live_prefix_rules_and_duplicate_delivery(self):
        self.add_message("other-person", "/agent 转给别人", sender=OTHER_USER, mine=0)
        self.add_message("old-agent", "/agent 太久", sent_at=self.clock() - 601000)
        self.add_message("prestart-synced", "/agent 重启前刚发出", sent_at=self.clock() - 30000)
        self.add_message("ai-loop", "/agent 自问自答\n\n" + DEFAULT_SUFFIX)
        self.add_message("agents-suffix", "/agents 不是命令")
        self.add_message("mid-sentence", "你好 /agent 在中间")
        self.add_message("history-agent", "/agent 历史回扫", discovery="history")
        self.add_message("gap-agent", "/agent 断线补拉", discovery="gap")
        m = self.add_message("agent-request", "  /Agent：总结一下\n第二行", parent="quoted-r1")
        self.add_message("quoted-r1", "被引用的上文", sent_at=m["sent_at_ms"] - 1000)
        self.assertEqual(self.conn.channel.scan_once(), 1)
        self.assertEqual(len(self.chub.received), 1)
        message = self.chub.received[0]["message"]
        self.assertEqual(message["id"], "agent-request")
        self.assertEqual(message["reply_to"], "agent-request")
        self.assertIn("总结一下", message["text"])
        self.assertIn("第二行", message["text"])
        self.assertIn("示例项目群", message["forward"])
        self.assertEqual(self.chub.received[0]["contribution"], "traelite")

        # A repeated poll/replayed row cannot hand the same upstream id over twice.
        self.conn.channel._after[self.acct] = 0
        self.conn.channel.scan_once()
        self.assertEqual(len(self.chub.received), 1)

    def test_project_group_fails_closed_without_verified_self_uid(self):
        self.conn.store.db.execute("DELETE FROM meta WHERE key=?", ("self_user_id:" + self.acct,))
        self.add_message("unverified-own", "/agent 身份未核实")
        self.assertEqual(self.conn.channel.scan_once(), 0)
        self.add_group("agent-dm-r1", is_dm=1, claw=AGENT)
        self.add_message("dm-own", "/agent 私聊兜底", group="agent-dm-r1")
        self.assertEqual(self.conn.channel.scan_once(), 1)

    def test_startup_history_and_empty_instruction(self):
        before = self.add_message("before-start", "/agent 启动前已在库里")
        channel = ChannelService(self.conn.store, self.conn.write_store, self.chub, lambda: self.acct,
                                 lambda: self.client, self.clock, lambda line: None)
        self.assertEqual(channel.scan_once(), 0)
        self.assertEqual(self.chub.received, [])
        self.conn.channel._after[self.acct] = before["seq"]
        self.add_message("empty-agent", "/agent")
        self.assertEqual(self.conn.channel.scan_once(), 1)
        self.assertIn("结合上下文和引用消息判断要做什么", self.chub.received[0]["message"]["text"])
        self.assertTrue(before["seq"] > 0)

    def test_receive_retries_then_gives_up_without_logging_text(self):
        self.conn.channel.retry_delays = (0, 0)
        self.chub.failures = 2
        m = self.add_message("retry-agent", "/agent 重试")
        self.conn.channel._hand_over(self.acct, m, "重试")
        self.assertEqual(len(self.chub.received), 1)
        self.assertEqual(self.chub.failures, 0)

        self.conn.channel.retry_delays = (0, 0, 0)
        self.chub.failures = 99
        secret = "完整正文不应进入日志-r1"
        self.conn.channel._hand_over(self.acct, m, secret)
        self.assertTrue(any("after retries" in line for line in self.hub.lines))
        self.assertFalse(any(secret in line for line in self.hub.lines))

    def test_channel_send_is_original_target_only_and_ref_once(self):
        self.receive_agent()
        self.add_group(OTHER_GROUP, title="别的群")
        out = self.send_channel(extra={"chat": OTHER_GROUP, "conversation_id": "cross-topic"})
        self.assertTrue(out["message_id"])
        body = self.last_body()
        self.assertEqual(body["session_id"], GROUP)
        self.assertEqual(body["reference_message_id"], "agent-request")
        self.assertNotIn("conversation_id", body)
        again = self.send_channel()
        self.assertEqual(again, out)
        self.assertEqual(self.write.count(), 1)

        for params in (
            {"ref": "bad-push", "kind": "push", "reply_to": "agent-request"},
            {"ref": "bad-ask", "kind": "ask", "reply_to": "agent-request"},
            {"ref": "bad-reply", "kind": "answer", "reply_to": "missing-request"},
        ):
            with self.assertRaises(RpcError) as e:
                self.conn.channel_send(dict(params, text="x"))
            self.assertEqual(e.exception.code, CANNOT_SEND)
        self.assertEqual(self.write.count(), 1)

    def test_other_or_plain_messages_cannot_authorize_a_reply(self):
        other = self.add_message("other-agent", "/agent 别人的", sender=OTHER_USER, mine=0)
        plain = self.add_message("plain-own", "普通消息")
        ai = self.add_message("ai-own", "回答\n\n" + DEFAULT_SUFFIX)
        for mid in (other["message_id"], plain["message_id"], ai["message_id"]):
            with self.assertRaises(RpcError) as e:
                self.send_channel(mid=mid, ref="ref-" + mid)
            self.assertEqual(e.exception.code, CANNOT_SEND)
        self.assertEqual(self.write.requests, [])

    def test_unknown_ref_blocks_retry_and_all_error_kinds_send_once(self):
        self.receive_agent()
        self.write.fail(500)
        with self.assertRaises(RpcError) as e:
            self.send_channel(ref="ref-unknown")
        self.assertEqual(e.exception.code, "offline")
        with self.assertRaises(RpcError):
            self.send_channel(ref="ref-unknown")
        self.assertEqual(self.write.count(), 1)

        for index, status in enumerate((401, 403, 429)):
            before = self.write.count()
            self.write.fail(status)
            with self.assertRaises(RpcError):
                self.send_channel(ref="ref-status-%d" % index)
            self.assertEqual(self.write.count(), before + 1)
        before = self.write.count()
        self.write.specs.append({"status": 200, "body": "<html>验证码 安全验证</html>".encode()})
        with self.assertRaises(RpcError) as e:
            self.send_channel(ref="ref-challenge")
        self.assertEqual(e.exception.code, "challenge")
        self.assertEqual(self.write.count(), before + 1)

    def test_long_text_splits_with_one_suffix_and_unknown_second_stops_later_pieces(self):
        self.receive_agent()
        text1 = "甲" * 3600
        text2 = "乙" * 3600
        self.send_channel(ref="ref-long", text=text1 + "\n\n" + text2)
        bodies = [body for path, body in self.write.requests if path.endswith("/message/chat")]
        self.assertGreaterEqual(len(bodies), 2)
        for body in bodies:
            content = body["content"]
            self.assertLessEqual(len(content), 3800)
            self.assertEqual(content.count(DEFAULT_SUFFIX), 1)
            self.assertTrue(content.rstrip().endswith(DEFAULT_SUFFIX))
            self.assertEqual(body["reference_message_id"], "agent-request")

        self.write.requests[:] = []
        # Two paragraphs make exactly two pieces; fail the second only.  The first piece of this ref is new.
        self.write.specs = [
            {"status": 200, "body": {"code": 0, "data": {"message_id": "piece-1"}}},
            {"status": 500},
        ]
        with self.assertRaises(RpcError):
            self.send_channel(ref="ref-fragments", text=text1 + "\n\n" + text2)
        self.assertEqual(self.write.count(), 2)
        with self.assertRaises(RpcError):
            self.send_channel(ref="ref-fragments", text=text1 + "\n\n" + text2)
        self.assertEqual(self.write.count(), 2)

    def test_concurrent_same_ref_has_one_http_and_one_result(self):
        self.receive_agent()
        entered = threading.Event()
        gate = threading.Event()
        self.write.specs.append({"entered": entered, "gate": gate,
                                 "status": 200, "body": {"code": 0, "data": {"message_id": "concurrent-1"}}})
        barrier = threading.Barrier(2)
        results, errors = [], []

        def worker():
            try:
                barrier.wait(2)
                results.append(self.send_channel(ref="ref-concurrent"))
            except Exception as exc:  # noqa: BLE001 - reported by the assertion below
                errors.append(exc)

        threads = [threading.Thread(target=worker) for _ in range(2)]
        for t in threads:
            t.start()
        self.assertTrue(entered.wait(2))
        time.sleep(0.05)
        gate.set()
        for t in threads:
            t.join(3)
        self.assertEqual(errors, [])
        self.assertEqual(len(results), 2)
        self.assertEqual(results[0], results[1])
        self.assertEqual(self.write.count(), 1)

    def test_forward_orders_by_sent_at_ms_over_backfill_seq_and_scopes_topic(self):
        now = self.clock()
        self.add_message("recent-1", "近期第一条", sent_at=now - 3000)
        self.add_message("recent-2", "近期第二条", sent_at=now - 2000)
        # Late-arriving history backfill rows receive higher seq values than recent live messages.
        for i in range(25):
            self.add_message("hist-%d" % i, "历史旧消息-%d" % i, sent_at=now - 900000 + i * 1000, discovery="history")
        # Same-millisecond tie-break uses seq order and never includes the request itself or later messages.
        self.add_message("tie-a", "同毫秒先", sent_at=now - 1000)
        self.add_message("tie-b", "同毫秒后", sent_at=now - 1000)
        req = self.add_message("agent-order", "/agent 检查上下文顺序", sent_at=now)
        self.add_message("after-req", "请求之后的新消息", sent_at=now + 1000)
        self.assertEqual(self.conn.channel.scan_once(), 1)
        forward = self.chub.received[-1]["message"]["forward"]
        lines = forward.splitlines()[1:]
        self.assertEqual(len(lines), 20)
        self.assertEqual(lines[-4:], ["我：近期第一条", "我：近期第二条", "我：同毫秒先", "我：同毫秒后"])
        self.assertNotIn("请求之后的新消息", forward)
        self.assertNotIn("检查上下文顺序", forward)

        # Topic-scoped /agent only pulls context from the same topic.
        self.add_message("topic-a-msg", "子话题A内容", thread=TOPIC, sent_at=now + 2000)
        self.add_message("topic-b-msg", "子话题B干扰", thread="topic-other", sent_at=now + 2500)
        self.add_message("topic-a-req", "/agent 总结子话题A", thread=TOPIC, sent_at=now + 3000)
        self.assertEqual(self.conn.channel.scan_once(), 1)
        topic_forward = self.chub.received[-1]["message"]["forward"]
        self.assertIn("子话题A内容", topic_forward)
        self.assertNotIn("子话题B干扰", topic_forward)
        self.assertNotIn("近期第一条", topic_forward)
        self.assertTrue(req["seq"] > 0)

    def test_suffix_rules(self):
        self.assertEqual(normalize_suffix(""), DEFAULT_SUFFIX)
        self.assertEqual(normalize_suffix("AI"), DEFAULT_SUFFIX)
        self.assertEqual(normalize_suffix("  — AI 代答  "), "— AI 代答")
        self.assertEqual(len(normalize_suffix("x" * 101)), 100)
        self.assertEqual(agent_request("/agent\n第二行"), "第二行")
        self.assertIsNone(agent_request("/agents"))
        self.assertIsNone(agent_request("x /agent"))


class InboxReplyTest(R1Case):
    def test_group_can_reply_approval_cannot_and_client_id_is_idempotent(self):
        pending = self.permission_pending()
        self.add_message("inbox-other", "别人的新消息", sender=OTHER_USER, mine=0)
        things = self.conn.inbox_collect({})["things"]
        by_kind = {}
        for thing in things:
            by_kind.setdefault(thing["kind"], []).append(thing)
        self.assertTrue(any(t.get("can_reply") for t in by_kind.get("group", []) + by_kind.get("mention", [])))
        self.assertTrue(all(t.get("can_reply") is False for t in by_kind.get("approval", [])))

        before = self.write.count()
        out = self.conn.inbox_reply({"thread": self.thread, "text": "手按发送", "client_id": "client-r1"})
        self.assertEqual(out, {})
        self.conn.inbox_reply({"thread": self.thread, "text": "手按发送", "client_id": "client-r1"})
        self.assertEqual(self.write.count(), before + 1)
        body = self.last_body()
        self.assertEqual(body["content"], "手按发送")
        self.assertFalse(body["content"].endswith(DEFAULT_SUFFIX))

        approval_thread = "u:%s:a:%s" % (self.conn.hash, AGENT)
        with self.assertRaises(RpcError):
            self.conn.inbox_reply({"thread": approval_thread, "text": "x", "client_id": "client-a"})
        self.assertEqual(self.write.count(), before + 1)
        row = self.conn.store.one("SELECT status FROM agent_pending WHERE request_id=?", (pending,))
        self.assertEqual(row["status"], "pending")


if __name__ == "__main__":
    unittest.main()
