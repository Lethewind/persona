"""A backend with made-up data and no network, for the conformance test: no real account, name or address."""
import time

ME = "u_me"


class Expired(Exception):
    pass


def _message(msg_id, chat, kind, position, sender, text, at_me=False, msg_type="TEXT", media=None,
             sender_type="user", at_all=False):
    return {
        "id": msg_id, "chat": chat, "chat_kind": kind, "position": position, "sender": sender,
        "sender_type": sender_type, "type": msg_type, "text": text, "at": time.time() - 3600 + position,
        "root": "", "parent": "", "at_me": at_me, "at_all": at_all, "recalled": False, "media": media or [],
    }


class FixtureBackend:
    Expired = Expired

    def __init__(self):
        self._polls = 0
        self.sent = []
        self.reactions = []
        self.recalled = []
        self.owner_reacted = {}  # message id -> the user's own reaction types

    def prepare(self):
        pass

    def restore(self, saved):
        return {"id": ME, "name": "示例账号"}

    def on_credentials(self, save):
        pass

    def login_start(self):
        self._polls = 0
        return '{"qrlogin":{"token":"example"}}'

    def login_qr(self):
        return '{"qrlogin":{"token":"example"}}'

    def login_poll(self):
        self._polls += 1
        return "done" if self._polls >= 2 else "waiting"

    def login_finish(self):
        return {"id": ME, "name": "示例账号"}, {"cookies": {"session": "example"}}

    def logout(self):
        pass

    def listen(self, on_message, on_link, stop):
        for m in self._messages():
            on_message(m)
        on_link("up")
        stop.wait()

    def _messages(self):
        return [
            _message("m1", "c_dm", "dm", 1, "u_a", "早"),
            _message("m2", "c_dm", "dm", 2, ME, "早上好"),
            _message("m3", "c_dm", "dm", 3, "u_a", "[图片]", msg_type="IMAGE", media=[{"kind": "image", "key": "img_1"}]),
            _message("m4", "c_dm", "dm", 4, "u_a", "在吗"),
            _message("m5", "c_group", "group", 7, "u_b", "@示例账号 周五开会", at_me=True),
            _message("m6", "c_noisy", "group", 9, "u_b", "大家好"),
            _message("m7", "c_done", "dm", 3, "u_b", "收到了吗"),
            _message("m8", "c_done", "dm", 4, ME, "收到"),
        ]

    def _history_messages(self):
        return [
            _message("m_g1", "c_group", "group", 1, "u_b", "项目启动"),
            _message("m_g2", "c_group", "group", 2, ME, "好的，我来跟进"),
            _message("m_g3", "c_group", "group", 3, "u_b", "收到"),
            _message("m_n1", "c_noisy", "group", 1, "u_b", "通知：周五维护", at_all=True),
            _message("m_d1", "c_done", "dm", 1, "u_b", "你好"),
            _message("m_d2", "c_done", "dm", 2, ME, "你好"),
        ] + self._messages()

    def _feed_items(self):
        now = time.time()
        return [
            {"id": "c_dm", "name": "示例联系人", "kind": "dm", "bot": False, "topic": False, "mute": "normal",
             "collapsed": False, "done": False, "unread": 2, "read_position": 2, "last_position": 4,
             "estimate": 4, "last_at": now - 10},
            {"id": "c_group", "name": "示例群", "kind": "group", "bot": False, "topic": False, "mute": "normal",
             "collapsed": False, "done": False, "unread": 1, "read_position": 6, "last_position": 7,
             "estimate": 7, "last_at": now - 20},
            {"id": "c_noisy", "name": "示例大群", "kind": "group", "bot": False, "topic": False, "mute": "muted",
             "collapsed": True, "done": False, "unread": 1, "read_position": 8, "last_position": 9,
             "estimate": 9, "last_at": now - 30},
            {"id": "c_done", "name": "示例同事", "kind": "dm", "bot": False, "topic": False, "mute": "normal",
             "collapsed": False, "done": True, "unread": 0, "read_position": 4, "last_position": 4,
             "estimate": 4, "last_at": now - 40},
        ]

    def feed_cards(self, *, limit=500, include_done=True, include_box=True):
        items = [x for x in self._feed_items() if (include_done or not x["done"]) and (include_box or not x["collapsed"])]
        return {"chats": items[:limit], "messages": []}

    def chat_read_states(self, chat_ids):
        by_id = {x["id"]: dict(x, unreadable=False) for x in self._feed_items()}
        return {cid: by_id.get(cid, {"id": cid, "unreadable": False}) for cid in chat_ids}

    def send(self, chat, text, root, mentions=(), reply_in_thread=True, *, plain_reply_to=None):
        self.sent.append((chat, text, root))
        return "m_sent_%d" % len(self.sent)

    def recall_message(self, msg_id):
        self.recalled.append(str(msg_id))
        return True

    def edit_message(self, chat, msg_id, text, mentions=()):
        self.sent.append(("edit", chat, msg_id, text))
        return True

    def search_docs(self, query="", *, owner="", chat="", only_title=False, only_comment=False, cursor="", limit=20):
        now = time.time()
        docs = [
            {"token": "doxcnExample1", "kind": "doc", "doc_type": "docx", "title": "示例设计文档",
             "url": "https://example.feishu.cn/docx/doxcnExample1", "owner_id": ME, "owner_name": "示例账号",
             "edit_user_name": "示例账号", "space_name": "", "update_at": now - 600, "last_open_at": now - 300,
             "snippet": "示例架构与接口说明"},
            {"token": "wikcnExample2", "kind": "wiki", "doc_type": "wiki", "title": "示例团队知识库",
             "url": "https://example.feishu.cn/wiki/wikcnExample2", "owner_id": "u_a", "owner_name": "示例联系人",
             "edit_user_name": "示例同事", "space_name": "产品空间", "update_at": now - 1200, "last_open_at": now - 500,
             "snippet": "协作规范"},
        ]
        q = (query or "").lower()
        hits = [d for d in docs if (not q or q in d["title"].lower() or q in d["token"].lower() or q in d["snippet"].lower())
                and (not owner or d["owner_id"] == owner)]
        return {"hits": hits[:limit], "next": "", "more": False}

    def message_read_state(self, chat, message_id):
        return {"message_id": str(message_id), "read_count": 1, "unread_count": 1,
                "read_user_ids": ["u_a"], "unread_user_ids": ["u_b"]}

    def thread_messages(self, chat, thread_id, *, before=0, limit=30):
        msgs = [
            _message("m_t1", chat, "group", 1, "u_a", "话题首帖"),
            _message("m_t2", chat, "group", 2, ME, "话题回复"),
        ]
        return {"thread_id": str(thread_id), "root_id": "m_t1", "reply_count": 2, "messages": msgs[:limit], "before": 0}

    def react(self, msg_id, key):
        self.reactions.append(("+", msg_id, key))

    def unreact(self, msg_id, key):
        self.reactions.append(("-", msg_id, key))

    def owner_reactions(self, msg_ids):
        return {i: list(self.owner_reacted.get(i, [])) for i in msg_ids}

    def upload(self, item):
        if item["kind"] == "image":
            return {"kind": "image", "key": "img_up_%d" % len(self.sent)}
        return {"kind": "file", "key": "file_up_%d" % len(self.sent), "name": item["name"], "size": item["size"], "mime": item["mime"]}

    def send_media(self, chat, uploaded, root):
        self.sent.append((chat, uploaded, root))
        return "m_sent_%d" % len(self.sent)

    def create_chat(self, user):
        return "c_" + user

    def own_chat(self):
        return "c_me"

    def search(self, query):
        return [{"type": "user", "id": "u_a", "title": "示例联系人"}]

    def search_messages(self, query="", *, chat="", sender="", at_user="", since=0, until=0,
                        cursor="", limit=20, all_history=False):
        q = (query or "").lower()
        hits = []
        for m in self._history_messages():
            if chat and m["chat"] != chat:
                continue
            if sender and m["sender"] != sender:
                continue
            if at_user and not m.get("at_me"):
                continue
            if since and m["at"] < since:
                continue
            if until and m["at"] > until:
                continue
            if q and q not in (m.get("text") or "").lower():
                continue
            hits.append({
                "id": m["id"], "chat": m["chat"],
                "chat_name": {"c_group": "示例群", "c_noisy": "示例大群"}.get(m["chat"], "示例联系人"),
                "sender": m["sender"],
                "sender_name": "我" if m["sender"] == ME else (self.user_name(m["sender"], m["chat"]) or "示例联系人"),
                "position": m["position"], "at": m["at"], "text": m["text"],
            })
        hits.sort(key=lambda x: (-x["at"], -x["position"]))
        return {"hits": hits[:limit], "next": "", "more": False}

    def history(self, chat, positions):
        wanted = set(int(p) for p in positions)
        return [m for m in self._history_messages() if m["chat"] == chat and m["position"] in wanted]

    def chat_info(self, chat):
        for item in self._feed_items():
            if item["id"] == chat:
                return {"name": item["name"], "last_position": item["last_position"], "mute": item["mute"]}
        return {"name": {"c_group": "示例群", "c_noisy": "示例大群"}.get(chat, "示例联系人"), "last_position": 0}

    def user_name(self, user, chat):
        return {"u_a": "示例联系人", "u_b": "示例同事"}.get(user)

    def chat_members(self, chat, limit=100):
        return [
            {"id": "7001", "name": "示例同事", "real_name": "示例同事", "kind": "user"},
            {"id": "7002", "name": "示例机器人", "real_name": "示例机器人", "kind": "bot"},
        ][:limit]

    def download(self, msg_id, chat, key, most):
        return "image/png", b"\x89PNG\r\n\x1a\n"

    def read_document(self, raw_url):
        from .docs import parse_doc_url
        parsed = parse_doc_url(raw_url)
        token = parsed["token"]
        return {
            "kind": "wiki" if parsed["kind"] == "wiki" else "docx",
            "token": token,
            "root_id": token,
            "url": parsed["url"],
            "origin": parsed["origin"],
            "title": "示例设计文档",
            "owner_name": "示例账号",
            "authority": {"copy": True, "export": True},
            "partial": False,
            "users": {"u_a": {"name": "示例联系人"}},
            "blocks": {
                token: {"id": token, "data": {"type": "page", "children": ["b_h1", "b_p1", "b_li1", "b_code", "b_img", "b_tbl"]}},
                "b_h1": {"id": "b_h1", "data": {"type": "heading1", "text": {"apool": {"numToAttrib": {}}, "initialAttributedTexts": {"text": {"0": "背景目标"}, "attribs": {"0": "+4"}}}, "children": []}},
                "b_p1": {"id": "b_p1", "data": {"type": "text", "text": {"apool": {"numToAttrib": {"0": ["bold", "true"]}}, "initialAttributedTexts": {"text": {"0": "正文第一段"}, "attribs": {"0": "*0+2+3"}}}, "children": []}},
                "b_li1": {"id": "b_li1", "data": {"type": "bullet", "text": {"apool": {"numToAttrib": {}}, "initialAttributedTexts": {"text": {"0": "要点一"}, "attribs": {"0": "+3"}}}, "children": []}},
                "b_code": {"id": "b_code", "data": {"type": "code", "language": "python", "text": {"apool": {"numToAttrib": {}}, "initialAttributedTexts": {"text": {"0": "print('hi')"}, "attribs": {"0": "+b"}}}, "children": []}},
                "b_img": {"id": "b_img", "data": {"type": "image", "image": {"token": "imgtok123456", "width": 320, "height": 180, "name": "demo.png"}, "children": []}},
                "b_tbl": {"id": "b_tbl", "data": {
                    "type": "table", "header_row": True, "rows_id": ["r1"], "columns_id": ["c1", "c2"],
                    "cell_set": {"r1c1": {"block_id": "tc1"}, "r1c2": {"block_id": "tc2"}}, "children": ["tc1", "tc2"],
                }},
                "tc1": {"id": "tc1", "data": {"type": "table_cell", "children": ["tc1_p"]}},
                "tc2": {"id": "tc2", "data": {"type": "table_cell", "children": ["tc2_p"]}},
                "tc1_p": {"id": "tc1_p", "data": {"type": "text", "text": {"apool": {"numToAttrib": {}}, "initialAttributedTexts": {"text": {"0": "列一"}, "attribs": {"0": "+2"}}}, "children": []}},
                "tc2_p": {"id": "tc2_p", "data": {"type": "text", "text": {"apool": {"numToAttrib": {}}, "initialAttributedTexts": {"text": {"0": "列二"}, "attribs": {"0": "+2"}}}, "children": []}},
            },
        }

    def download_doc_image(self, token, document, block, origin, *, kind="docx", most=10 << 20):
        # Minimal valid 1x1 PNG header recognized by outbound.image_type.
        return "image/png", b"\x89PNG\r\n\x1a\n" + b"\x00" * 16
