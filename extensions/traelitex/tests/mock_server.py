"""A synthetic TRAE Lite for the tests: the read-only endpoints with the DTOs, headers, paging and errors of the live
probe, on 127.0.0.1 only. Every id, name and text here is made up.

    python3 tests/mock_server.py [--port N] [--demo]   serves the default world and prints "PORT <n>" (the Go exttest
                                                        uses it); --demo adds an Agent waiting on the owner and a card
"""
import base64
import json
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ORG = "9100000000000000001"
ENTERPRISE = "ent_demo_001"
GOOD_COOKIE = "sessionid=demo-session-0001; uid_tt=demo-uid-0001; passport_csrf_token=demo-csrf-0001"
SELF_UID = "8100000000000000001"
T0 = 1797000000000  # milliseconds; synthetic


def b64(n):
    return "wm1:" + base64.b64encode(str(n).encode()).decode()


def unb64(c):
    return int(base64.b64decode(c[4:]).decode())


class _Server(ThreadingHTTPServer):
    daemon_threads = True

    def handle_error(self, request, client_address):
        pass  # a client that gave up (a timeout test) is not an error here


class World:
    """The data behind the endpoints; tests change it between rounds."""

    def __init__(self):
        self.lock = threading.RLock()
        self.page_cap = 2  # list partitions return at most this many items a page, whatever limit says
        self.workspaces = {}  # wid -> dict(workspace_id, name, is_pin, conversations: [sid])
        self.convs = {}  # sid -> conversation dict (list_v35 shape)
        self.messages = {}  # sid -> [raw message]
        self.agents = []  # agent/list entries
        self.agent_status = {}
        self.personal_convs = []
        self.ws_agents = {}
        self.tasks = {}
        self.clock = T0
        self.build()

    def tick(self, ms=1000):
        self.clock += ms
        return self.clock

    # builders

    def conv(self, sid, name, kind, workspace_id=None, is_pin=False, claw_id="", claw_name=""):
        c = {"session_id": sid, "workspace_id": workspace_id, "kind": kind, "type": 1 if kind == 1 else 2, "name": name,
             "description": "", "is_pin": is_pin, "pin_time": str(T0) if is_pin else "0", "created_at": str(T0 - 10 ** 7),
             "last_msg_time": str(T0 - 10 ** 7), "unread_cnt": 0, "member_count": 0 if kind == 1 else 4,
             "agent_count": 0 if kind == 1 else 2, "status": 1, "at": None, "last_msg": None}
        if claw_id:
            c["claw_id"], c["claw_name"] = claw_id, claw_name
        self.convs[sid] = c
        self.messages.setdefault(sid, [])
        return c

    def add(self, sid, raw):
        """Appends a raw event to a conversation and moves its last message (as the server does)."""
        with self.lock:
            self.messages[sid].append(raw)
            c = self.convs[sid]
            c["last_msg_time"] = raw["create_time"]
            c["unread_cnt"] += 1
            preview = ""
            if raw.get("message_type") == "reply":
                preview = json.loads(raw["content"])["message_data"]["reply"]["content"][:100]
            elif raw.get("source") == 1:
                preview = "HTML"
            c["last_msg"] = {"message_id": raw["id"], "content_preview": preview,
                             "sender_claw_id": (raw.get("sender") or {}).get("claw_id", ""),
                             "sender_claw_name": (raw.get("sender") or {}).get("nickname", ""),
                             "create_time": raw["create_time"]}
            return raw

    def set_at(self, sid, message_id=None):
        with self.lock:
            m = next((r for r in self.messages[sid] if r["id"] == message_id), None) if message_id else None
            self.convs[sid]["at"] = {"message_id": message_id, "create_time": m["create_time"]} if m else None

    def build(self):
        # pinned workspace with three groups, only two embedded in the list (the third needs workspace paging)
        self.workspaces["7100000000000000001"] = {"workspace_id": "7100000000000000001", "name": "示例项目甲",
                                                  "is_pin": True, "conversations": ["7200000000000000011",
                                                                                    "7200000000000000012",
                                                                                    "7200000000000000013"], "embed": 2}
        self.conv("7200000000000000011", "甲·主群", 2, "7100000000000000001")
        self.conv("7200000000000000012", "甲·数据群", 2, "7100000000000000001")
        self.conv("7200000000000000013", "甲·视频", 3, "7100000000000000001")
        # project workspaces (projects partition, paged)
        for i in range(3):
            wid = "71000000000000001%02d" % i
            gid = "72000000000000001%02d" % i
            self.workspaces[wid] = {"workspace_id": wid, "name": "示例项目乙%d" % i, "is_pin": False,
                                    "conversations": [gid], "embed": 1}
            self.conv(gid, "乙%d·群" % i, 2, wid)
        # a project group pinned on its own (object_type 2 with its workspace)
        self.convs["72000000000000001%02d" % 0]["is_pin"] = True
        # Agents: 1v1 conversations
        for i, (aid, name) in enumerate((("6100000000000000001", "示例助手A"), ("6100000000000000002", "示例助手B"),
                                         ("6100000000000000003", "示例助手C"))):
            sid = "73000000000000000%02d" % i
            self.conv(sid, name, 1, None, claw_id=aid, claw_name=name)
            self.agents.append({"agent_id": aid, "agent_name": name, "main_session_id": sid, "framework": "CozeClaw",
                                "deploy_type": 1, "is_main": i == 0, "description": "合成 Agent", "is_deleted": False})
            self.agent_status[aid] = 1
        # personal space (no x-coze-account): one Agent only
        self.personal_convs = ["7300000000000000000"]
        # some history in the main group
        for k in range(5):
            self.add("7200000000000000011", human(self.tick(), "早先的讨论 %d" % k))
            self.add("7200000000000000011", reply(self.tick(), "6100000000000000001", "示例助手A", "收到 %d" % k))
        self.convs["7200000000000000011"]["unread_cnt"] = 0


# raw message builders (the live DTO)

_N = [0]


def _id():
    _N[0] += 1
    return "msg-%06d" % _N[0]


def human(t, html, uid=SELF_UID, nick="示例用户", mid=None):
    return {"id": mid or _id(), "source": 1, "message_type": None, "create_time": str(t), "conversation_id": "0",
            "sender": {"user_type": 1, "user_id": uid, "account_id": ORG, "nickname": nick,
                       "avatar_url": "https://avatars.example/u.png?sign=SIGNED-AVATAR&x-expires=1"},
            "content": html, "content_v2": "", "at_members": [], "files": None, "reference_message": None,
            "reaction": None, "extra": {"can_reference": True}}


def reply(t, claw_id, nick, text, mid=None, files=None):
    return {"id": mid or _id(), "source": 2, "message_type": "reply", "create_time": str(t), "conversation_id": "0",
            "sender": {"user_type": 2, "claw_id": claw_id, "nickname": nick,
                       "avatar_url": "https://avatars.example/a.png?sign=SIGNED-AVATAR"},
            "content": json.dumps({"message_data": {"reply": {"content": text}}}, ensure_ascii=False),
            "content_v2": "", "at_members": [], "files": files, "reference_message": None, "reaction": None,
            "extra": {"can_reference": True}}


def noise(t, claw_id, kind):
    return {"id": _id(), "source": 2, "message_type": kind, "create_time": str(t), "conversation_id": "0",
            "sender": {"user_type": 2, "claw_id": claw_id, "nickname": "x"},
            "content": json.dumps({"tool": "shell", "args": {"cmd": "ls"}, "output": "x" * 50}), "content_v2": "",
            "files": None}


def card(t, claw_id, nick, interrupt_id, title, question, mid=None):
    v2 = {"source": 0, "session": {"phase": "event_final", "turn_id": "turn-1", "final": {"agent_card_event": {"cards": [
        {"render": "custom", "interrupt_id": interrupt_id, "title": title,
         "questions": [{"id": "q-" + interrupt_id, "header": title, "question": question, "optionType": "permission_request",
                        "kind": "execute", "command": "make test",
                        "options": [{"optionId": "allow", "label": "允许"}, {"optionId": "deny", "label": "拒绝"}]}]}]}}}}
    return {"id": mid or _id(), "source": 2, "message_type": "agent.card", "create_time": str(t), "conversation_id": "0",
            "sender": {"user_type": 2, "claw_id": claw_id, "nickname": nick}, "content": "",
            "content_v2": json.dumps(v2, ensure_ascii=False), "files": None}


def system(t, text):
    return {"id": _id(), "source": 3, "message_type": "project_manage", "create_time": str(t), "conversation_id": "0",
            "sender": {"user_type": 0, "nickname": ""}, "content": text, "content_v2": "", "files": None}


class Mock:
    """The server, its world, the requests it saw, and the faults it is told to answer with."""

    def __init__(self, world=None):
        self.world = world or World()
        self.requests = []  # (path, headers dict, body dict)
        self.faults = []  # [(path or None, spec)] consumed in order; spec: status, body, headers, sticky
        self.cookies = {GOOD_COOKIE}
        self.lock = threading.Lock()
        mock = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_GET(self):
                self._send(404, {"code": 404})

            def do_POST(self):
                n = int(self.headers.get("Content-Length") or 0)
                try:
                    body = json.loads(self.rfile.read(n) or b"{}")
                except ValueError:
                    body = {}
                hdrs = {k.lower(): v for k, v in self.headers.items()}
                with mock.lock:
                    mock.requests.append((self.path, hdrs, body))
                    fault = mock._fault(self.path)
                if fault:
                    if fault.get("hang"):
                        threading.Event().wait(fault["hang"])
                    raw = fault.get("raw")
                    payload = raw if raw is not None else json.dumps(fault.get("body", {"code": 0, "data": {}})).encode()
                    self.send_response(fault.get("status", 200))
                    for k, v in (fault.get("headers") or {}).items():
                        self.send_header(k, v)
                    self.send_header("Content-Length", str(len(payload)))
                    self.end_headers()
                    self.wfile.write(payload)
                    return
                if hdrs.get("agw-js-conv") != "str" or hdrs.get("x-coze-version") != "3.5":
                    return self._send(400, {"code": 400, "msg": "missing headers"})
                if hdrs.get("cookie") not in mock.cookies:
                    return self._send(200, {"code": 700012006, "msg": "not login"})
                fn = mock.routes.get(self.path)
                if fn is None:
                    return self._send(404, {"code": 404})
                with mock.world.lock:
                    code, data = fn(body, hdrs.get("x-coze-account") == ORG, hdrs)
                self._send(200, {"code": code, "msg": "success" if code == 0 else "error", "data": data})

            def _send(self, status, doc):
                payload = json.dumps(doc, ensure_ascii=False).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

        self.routes = {
            "/api/bff/conversation/list_v35": self.list_v35,
            "/api/coze_claw/message/list": self.message_list,
            "/api/coze_claw/conversation/mget": self.mget,
            "/api/coze_claw/agent/list": self.agent_list,
            "/api/coze_claw/agent/get_status": self.get_status,
            "/api/coze_claw/workspace/agent/list": self.workspace_agents,
            "/api/coze_claw/background_task/list": lambda b, org, h: (0, {"tasks": [], "has_more": False}),
        }
        self.server = _Server(("127.0.0.1", 0), Handler)
        self.port = self.server.server_address[1]
        self.base_url = "http://127.0.0.1:%d" % self.port
        self.thread = None

    def start(self):
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        return self

    def stop(self):
        self.server.shutdown()
        self.server.server_close()

    def _fault(self, path):
        for i, (p, spec) in enumerate(self.faults):
            if p is None or p == path:
                if not spec.get("sticky"):
                    self.faults.pop(i)
                return spec
        return None

    def calls(self, path=None):
        with self.lock:
            return [r for r in self.requests if path is None or r[0] == path]

    def reset_log(self):
        with self.lock:
            self.requests.clear()

    # endpoints

    def _conv_out(self, sid):
        return json.loads(json.dumps(self.world.convs[sid]))

    def list_v35(self, body, org, hdrs):
        w = self.world
        if not org:  # personal space: what the server answers without x-coze-account
            if body.get("is_pin") is False and body.get("is_project") is False:
                return 0, {"items": [{"object_type": 2, "conversation": self._conv_out(s)} for s in w.personal_convs],
                           "has_more": False, "next_cursor": ""}
            return 0, {"items": [], "has_more": False, "next_cursor": ""}
        items = []
        if body.get("workspace_id"):
            ws = w.workspaces.get(body["workspace_id"])
            sids = ws["conversations"] if ws else []
            start = unb64(body["cursor"]) if body.get("cursor") else 0
            page = sids[start:start + w.page_cap]
            items = [{"object_type": 2, "conversation": self._conv_out(s)} for s in page]
            more = start + w.page_cap < len(sids)
            return 0, {"items": items, "has_more": more, "next_cursor": b64(start + w.page_cap) if more else ""}
        if body.get("is_pin") is True:
            for ws in w.workspaces.values():
                if ws["is_pin"]:
                    items.append(self._ws_item(ws))
            for sid, c in w.convs.items():
                if c["is_pin"] and c["kind"] != 1:
                    items.append({"object_type": 2, "conversation": self._conv_out(sid)})
        elif body.get("is_project") is False:
            for sid, c in w.convs.items():
                if c["kind"] == 1 and not c["is_pin"]:
                    items.append({"object_type": 2, "conversation": self._conv_out(sid)})
        elif body.get("is_project") is True:
            for ws in w.workspaces.values():
                if not ws["is_pin"]:
                    items.append(self._ws_item(ws))
        limit = min(int(body.get("limit") or 50), w.page_cap)
        start = unb64(body["cursor"]) if body.get("cursor") else 0
        page = items[start:start + limit]
        more = start + limit < len(items)
        return 0, {"items": page, "has_more": more, "next_cursor": b64(start + limit) if more else ""}

    def _ws_item(self, ws):
        convs = [self._conv_out(s) for s in ws["conversations"][:ws["embed"]]]
        last = max(int(c["last_msg_time"]) for c in convs) if convs else T0
        return {"object_type": 1, "workspace": {
            "workspace_id": ws["workspace_id"], "name": ws["name"], "description": "", "is_pin": ws["is_pin"],
            "pin_time": str(T0), "created_at": str(T0 - 10 ** 8), "updated_at": str(last),
            "conversation_count": len(ws["conversations"]), "volume_id": "5000000000000000001",
            "volume_name": ws["name"], "sub_type": 1, "creator_id": SELF_UID, "conversations": convs}}

    def message_list(self, body, org, hdrs):
        msgs = sorted(self.world.messages.get(body.get("session_id"), []), key=lambda m: int(m["create_time"]))
        size = int(body.get("size") or 20)
        cur = body.get("cursor")
        if body.get("asc_mode"):
            sel = [m for m in msgs if cur is None or int(m["create_time"]) > int(cur)][:size]
            nxt = sel[-1]["create_time"] if sel else ""
        else:
            sel = [m for m in msgs if cur is None or int(m["create_time"]) < int(cur)]
            sel = sel[::-1][:size]
            nxt = sel[-1]["create_time"] if sel else ""
        return 0, {"messages": json.loads(json.dumps(sel)), "next_cursor": nxt}

    def mget(self, body, org, hdrs):
        out = []
        for s in body.get("session_ids") or []:
            if s in self.world.convs:
                c = self._conv_out(s)
                c["status"] = 2 if not self.world.tasks.get(s) else 1
                out.append(c)
        return 0, {"conversations": out}

    def agent_list(self, body, org, hdrs):
        agents = self.world.agents if org else self.world.agents[:1]
        start = int(body.get("cursor") or 0)
        n = min(int(body.get("page_size") or 50), self.world.page_cap)
        page = agents[start:start + n]
        more = start + n < len(agents)
        return 0, {"agents": json.loads(json.dumps(page)), "has_more": more, "next_cursor": str(start + n) if more else ""}

    def get_status(self, body, org, hdrs):
        ids = body.get("agent_ids") or []
        if len(ids) > 10:
            return 70001, None
        return 0, {"agents": [{"agent_id": a, "status": self.world.agent_status.get(a, 4)} for a in ids]}

    def workspace_agents(self, body, org, hdrs):
        return 0, {"agents": [{"claw_id": a, "name": n, "avatar_url": "https://avatars.example/x.png?sign=S"}
                              for a, n in self.world.ws_agents.get(body.get("workspace_id"), [])]}


def main():
    port = 0
    if "--port" in sys.argv:
        port = int(sys.argv[sys.argv.index("--port") + 1])
    m = Mock()
    if "--demo" in sys.argv:
        w = m.world
        at = w.add("7300000000000000000", reply(w.tick(), "6100000000000000001", "示例助手A",
                                                "[主人](at://owner) 两个方案选哪个？"))
        w.set_at("7300000000000000000", at["id"])
        w.add("7300000000000000001", card(w.tick(), "6100000000000000002", "示例助手B", "int-demo-1",
                                          "确认执行测试命令", "要运行 make test 吗？"))
    if port:
        m.server.server_close()
        m.server = _Server(("127.0.0.1", port), m.server.RequestHandlerClass)
        m.port = port
    print("PORT %d" % m.port, flush=True)
    m.server.serve_forever()


if __name__ == "__main__":
    main()
