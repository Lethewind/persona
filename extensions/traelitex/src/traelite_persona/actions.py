"""The three confirmed write actions, the read-only interrupt-card tool and inbox replies.

All validation used by actions.describe is local: groups, messages, pending rows and cached card definitions only.
actions.do validates again, then runs one POST per request id.  Full text and every answer are shown on the phone's
confirmation card; only their hash is stored in write_ops.
"""
import hashlib
import threading
from urllib.parse import unquote

from . import normalizer as norm
from .wire import RpcError
from .write_client import UNKNOWN_SEND, WriteClient, error_result

SEND_MESSAGE = "traelite_send_message"
REPLY_MESSAGE = "traelite_reply_message"
RESPOND_INTERRUPT = "traelite_respond_interrupt"
ACTIONS = []


def _obj(props, required=()):
    schema = {"type": "object", "additionalProperties": False, "properties": props}
    if required:
        schema["required"] = list(required)
    return schema


def _string(min_len=0, max_len=4000, description=""):
    out = {"type": "string", "minLength": min_len, "maxLength": max_len}
    if description:
        out["description"] = description
    return out


ACTIONS = [
    {"name": SEND_MESSAGE,
     "description": "以用户本人身份向 TRAE 项目群或 Agent 会话发送文字。每次都必须经用户在手机确认全文。",
     "input_schema": _obj({
         "chat": _string(1, 320, "traelite_groups/thread 返回的 chat/thread，或裸 group_id；不接受审批 Agent 线程。"),
         "text": _string(1, 4000, "完整纯文本，不支持附件。"),
         "topic_id": _string(0, 128, "可选子会话 ID；chat 已含 :t:<topic> 时不得再传不同值。"),
     }, ("chat", "text"))},
    {"name": REPLY_MESSAGE,
     "description": "以用户本人身份在 TRAE 会话回复；给出 reply_to 时引用该消息。每次都必须经手机确认。",
     "input_schema": _obj({
         "chat": _string(1, 320, "目标群/会话 thread 或 group_id，必须与 reply_to 同会话。"),
         "text": _string(1, 4000),
         "reply_to": _string(0, 128, "被引用的上游消息 ID；省略时只在当前会话/子话题发言。"),
     }, ("chat", "text"))},
    {"name": RESPOND_INTERRUPT,
     "description": "向可提交的 TRAE 中断卡片提交已选答案；批准或拒绝取决于卡片选项。每次都必须经手机确认。",
     "input_schema": _obj({
         "agent_id": _string(1, 128, "traelite_pending 返回的 agent_id。"),
         "pending_id": _string(1, 320, "pending_confirmation.request_id；必须是当前仍 pending 的 card 项。"),
         "answers": {
             "type": "array", "minItems": 1, "maxItems": 20,
             "items": _obj({
                 "question_id": _string(1, 128),
                 "answers": {"type": "array", "minItems": 1, "maxItems": 20,
                             "items": _string(1, 2000)},
             }, ("question_id", "answers")),
         },
     }, ("agent_id", "pending_id", "answers"))},
]
ACTION_SCHEMAS = {a["name"]: a["input_schema"] for a in ACTIONS}

INTERRUPT_TOOL = {
    "name": "traelite_interrupt_card",
    "description": "读取本地缓存的中断卡片问题、选项和可提交状态，不访问上游。能否提交及选项以此为准；"
                   "实际提交走每次手机确认的 traelite_respond_interrupt。",
    "input_schema": _obj({"agent_id": _string(1, 128), "pending_id": _string(1, 320)},
                         ("agent_id", "pending_id")),
}


def validate_action(name, args):
    schema = ACTION_SCHEMAS.get(name)
    if schema is None:
        raise RpcError("没有这个操作：%s" % str(name)[:60], "invalid_params")
    if args is None:
        args = {}
    if not isinstance(args, dict):
        raise RpcError("参数必须是对象", "invalid_params")
    for key in args:
        if key not in schema["properties"]:
            raise RpcError("未知参数 %s" % str(key)[:40], "invalid_params")
    for key in schema.get("required", []):
        if key not in args:
            raise RpcError("缺少参数 %s" % key, "invalid_params")
    out = {}
    for key, spec in schema["properties"].items():
        if key not in args:
            continue
        value = args[key]
        if spec["type"] == "string":
            if not isinstance(value, str) or len(value) > spec.get("maxLength", 1 << 30) \
                    or len(value) < spec.get("minLength", 0):
                raise RpcError("参数 %s 不是合规字符串" % key, "invalid_params")
            if not value.strip() and spec.get("minLength", 0) > 0:
                raise RpcError("参数 %s 不能为空" % key, "invalid_params")
            out[key] = value if key == "text" else value.strip()
    if name == RESPOND_INTERRUPT:
        raw_answers = args.get("answers")
        if not isinstance(raw_answers, list) or not 1 <= len(raw_answers) <= 20:
            raise RpcError("answers 应为 1~20 项的数组", "invalid_params")
        checked = []
        for item in raw_answers:
            if not isinstance(item, dict):
                raise RpcError("每个答案都必须是对象", "invalid_params")
            for key in item:
                if key not in ("question_id", "answers"):
                    raise RpcError("答案里有未知参数 %s" % str(key)[:40], "invalid_params")
            qid = item.get("question_id")
            values = item.get("answers")
            if not isinstance(qid, str) or not 1 <= len(qid) <= 128 or not qid.strip():
                raise RpcError("question_id 不合规", "invalid_params")
            if not isinstance(values, list) or not 1 <= len(values) <= 20:
                raise RpcError("每题应有 1~20 个答案", "invalid_params")
            vals = []
            for value in values:
                if not isinstance(value, str) or not 1 <= len(value) <= 2000 or not value.strip():
                    raise RpcError("答案文本不合规", "invalid_params")
                vals.append(value)
            checked.append({"question_id": qid.strip(), "answers": vals})
        out["answers"] = checked
    return out


def required_request_id(params):
    value = params.get("request_id")
    if not isinstance(value, str) or not value.strip() or len(value) > 200:
        raise RpcError("actions.do 需要 1~200 字的 request_id", "invalid_params")
    return value.strip()


class ActionService:
    def __init__(self, store, writes, account, thread_hash, get_client):
        self.store = store
        self.writes = writes
        self.account = account
        self.thread_hash = thread_hash
        self.get_client = get_client
        self._locks = {}
        self._locks_guard = threading.Lock()

    def _key_lock(self, key):
        with self._locks_guard:
            lock = self._locks.get(key)
            if lock is None:
                lock = threading.RLock()
                self._locks[key] = lock
            return lock

    def actions_list(self, _params):
        return {"tools": ACTIONS}

    def describe(self, params):
        name = params.get("name")
        args = validate_action(name, params.get("args"))
        plan = self.build_plan(name, args)
        return {"action": {"name": name, "visible": plan["visible"]}, "summary": plan["summary"]}

    def do(self, params):
        # Guarded auto-confirm is not negotiated here. Presence alone is enough: JSON falsey and non-boolean values
        # must not bypass this boundary when the hub schema has not validated the call first.
        if "auto_confirm" in params or params.get("approval_mode") == "auto_confirm":
            raise RpcError("本操作只接受手机确认，不接受 auto_confirm", "auto_confirm_rejected")
        if "approval_mode" in params:
            # The protocol defines only auto_confirm; phone cards, allow rules and user writes omit this field.
            raise RpcError("本操作未协商 approval_mode", "invalid_params")
        if params.get("dry_run") is not None:
            raise RpcError("干跑请调用 actions.describe，不传 dry_run", "invalid_params")
        name = params.get("name")
        args = validate_action(name, params.get("args"))
        request_id = required_request_id(params)
        digest = self._digest(name, args)
        key = "action:" + request_id
        with self._key_lock(key):
            old = self.writes.op(self.account(), key)
            if old is not None:
                return self._replay(old, digest)
            plan = self.build_plan(name, args)
            client = self.get_client()
            if client is None:
                raise RpcError("还没登录 TRAE Lite", "not_signed_in")
            row, first = self.writes.begin_op(self.account(), key, digest)
            if not first:
                return self._replay(row, digest)
            return self._execute(name, key, plan, WriteClient(client))

    def _execute(self, name, key, plan, client):
        account = self.account()
        try:
            if name == RESPOND_INTERRUPT:
                data = client.resume(plan["claw_id"], plan["group_id"], plan["interrupt_id"], plan["payload"])
                result = {"text": "已提交卡片答案（answered）。"}
                self.writes.mark_card(account, plan["message_id"], plan["card_key"], "answered", False)
            else:
                data = client.chat(plan["group_id"], plan["text"], plan.get("topic_id", ""),
                                   plan.get("reply_to", ""))
                mid = data.get("message_id", "")
                result = {"text": "已回复并引用原消息。" if plan.get("reply_to") else "已发送到 TRAE。"}
                if mid:
                    result["message_ref"] = mid
                    result["message_id"] = mid
            self.writes.finish_op(account, key, "done", result=result,
                                  message_ref=result.get("message_ref", ""))
            return dict(result)
        except Exception as exc:
            status, code, message = error_result(exc)
            self.writes.finish_op(account, key, status, error_code=code, error_text=message)
            if code == "card_expired":
                self.writes.mark_card(account, plan["message_id"], plan["card_key"], "expired", False)
            raise RpcError(message, code)

    def _replay(self, row, digest):
        if row.get("args_hash") != digest:
            raise RpcError("同一个 request_id 不能用于不同参数", "request_id_conflict")
        status = row.get("status")
        if status == "done":
            result = self.writes.result(row)
            if not result:
                result = {"text": "本次操作已完成。"}
            return dict(result)
        if status in ("failed", "blocked"):
            raise RpcError(row.get("error_text") or "本次操作已被 TRAE 拒绝。",
                            row.get("error_code") or "write_failed")
        raise RpcError(UNKNOWN_SEND, row.get("error_code") or "unknown_result")

    @staticmethod
    def _digest(name, args):
        from .write_store import args_hash
        return args_hash(name, args)

    # local target and card validation

    def build_plan(self, name, args):
        if name == RESPOND_INTERRUPT:
            return self._interrupt_plan(args)
        group_id, topic = self._parse_chat(args["chat"])
        group = self.store.group(self.account(), group_id)
        if group is None:
            raise RpcError("没有这个会话（先用 traelite_groups 查 group_id）", "invalid_params")
        reply_to = args.get("reply_to", "") if name == REPLY_MESSAGE else ""
        if name == SEND_MESSAGE and args.get("topic_id"):
            if topic and topic != args["topic_id"]:
                raise RpcError("chat 与 topic_id 指向不同子话题", "invalid_params")
            topic = args["topic_id"]
        quote = None
        if reply_to:
            quote = self.store.one("SELECT * FROM messages WHERE account_id=? AND scope='group' AND group_id=? "
                                   "AND message_id=?", (self.account(), group_id, reply_to))
            if quote is None:
                raise RpcError("被引用消息不属于这个会话或尚未同步", "invalid_params")
            quoted_topic = quote["thread_id"] or ""
            if topic and quoted_topic != topic:
                raise RpcError("reply_to 不在 chat 指定的子话题里", "invalid_params")
            topic = quoted_topic or topic
        where, visible = self._target_labels(group, topic)
        if quote:
            who = quote["sender_name"] or ("我" if quote["mine"] else "成员")
            one_line = norm.one_line(quote["text"] or "[消息]", 200)
            quote_text = "引用：%s 的消息「%s」\n" % (who, one_line)
        else:
            quote_text = ""
        if name == RESPOND_INTERRUPT:
            raise AssertionError("unreachable")
        summary = "以你本人的身份在 TRAE 发消息\n发给：%s\n工作空间：%s\n子话题：%s\n%s内容（全文）：\n%s" % (
            where, group["workspace_name"] or "未记录", topic or "主会话（不指定子话题）", quote_text, args["text"])
        return {"name": name, "group_id": group_id, "topic_id": topic, "reply_to": reply_to,
                "text": args["text"], "summary": summary, "visible": visible}

    def _parse_chat(self, chat):
        raw = (chat or "").strip()
        topic = ""
        if raw.startswith("u:"):
            parts = raw.split(":")
            if len(parts) not in (4, 6) or parts[0] != "u" or parts[2] != "g" \
                    or parts[1] != self.thread_hash():
                raise RpcError("chat 不是当前账号的项目群或 Agent 会话 thread", "invalid_params")
            group_id = unquote(parts[3])
            if len(parts) == 6:
                if parts[4] != "t" or not parts[5]:
                    raise RpcError("chat 的子话题格式无效", "invalid_params")
                topic = unquote(parts[5])
        else:
            if ":t:" in raw:
                raw, topic = raw.rsplit(":t:", 1)
            group_id = raw
        if not group_id or len(group_id) > 160 or any(ord(ch) < 0x20 for ch in group_id):
            raise RpcError("chat 无效", "invalid_params")
        if topic and (len(topic) > 160 or any(ord(ch) < 0x20 for ch in topic)):
            raise RpcError("topic_id 无效", "invalid_params")
        return group_id, topic

    @staticmethod
    def _target_labels(group, topic):
        kind = "Agent 1v1" if group["is_agent_dm"] else "项目群"
        title = group["title"] or group["group_id"]
        where = "%s『%s』" % (kind, title)
        if topic:
            where += "，子话题 %s" % topic
        return where, where

    def _interrupt_plan(self, args):
        account = self.account()
        agent_id = args["agent_id"]
        pending = self.store.one(
            "SELECT * FROM agent_pending WHERE account_id=? AND agent_id=? AND request_id=? AND status='pending'",
            (account, agent_id, args["pending_id"]))
        if pending is None:
            raise RpcError("这项待确认请求已不是 pending，或不属于该 Agent", "invalid_params")
        if pending["source"] != "card":
            raise RpcError("只有可定位到中断卡片的请求才能提交；at 提及和无卡片问题请在 TRAE 处理", "invalid_params")
        if agent_id.startswith("session:") or not pending["group_id"] or not pending["message_id"]:
            raise RpcError("这项请求缺少可验证的 Agent 或会话，不能通过 resume 提交", "invalid_params")
        card = self.writes.card_for_pending(account, pending["message_id"], pending["request_id"])
        if card is None:
            raise RpcError("本地还没有这张卡片的问题和选项；请先同步该会话，describe 不会访问网络", "invalid_params")
        if not card.get("can_respond") or card.get("status") != "pending":
            raise RpcError("这张卡片已回答、已过期或结构不完整，不能再次提交", "invalid_params")
        claw = card.get("claw_id") or card.get("agent_id")
        if not claw or claw != agent_id or (card.get("agent_id") and card["agent_id"] != agent_id):
            raise RpcError("卡片 Agent 与 pending 不一致，已拒绝跨 Agent 提交", "invalid_params")
        if not card.get("interrupt_id") or not card.get("request_type") or not card.get("questions"):
            raise RpcError("卡片缺少 interrupt_id、request_type 或问题选项，不能提交", "invalid_params")
        questions = card["questions"]
        by_id = {q["id"]: q for q in questions}
        if len(by_id) != len(questions):
            raise RpcError("卡片里有重复 question_id，不能提交", "invalid_params")
        answers = {}
        seen = set()
        for item in args["answers"]:
            qid = item["question_id"]
            if qid in seen:
                raise RpcError("同一问题不能重复作答", "invalid_params")
            seen.add(qid)
            q = by_id.get(qid)
            if q is None:
                raise RpcError("答案包含卡片里不存在的 question_id", "invalid_params")
            values = item["answers"]
            option_type = q.get("option_type") or ""
            if option_type not in ("select", "permission_request", "multi_select"):
                raise RpcError("问题 %s 的选项类型未知，不能伪造提交" % qid[:40], "invalid_params")
            if option_type != "multi_select" and len(values) != 1:
                raise RpcError("单选题 %s 只能选择一个值" % qid[:40], "invalid_params")
            if len(set(values)) != len(values):
                raise RpcError("同一题的答案不能重复", "invalid_params")
            options = {o["option_id"]: o for o in q.get("options") or []}
            if not options:
                raise RpcError("问题 %s 没有可提交的选项" % qid[:40], "invalid_params")
            for value in values:
                if value not in options and not q.get("with_other_input"):
                    raise RpcError("答案不是卡片给出的 optionId，且该题不支持自由文本", "invalid_params")
            answers[qid] = {"answers": list(values)}
        missing = [qid for qid in by_id if qid not in answers]
        if missing:
            raise RpcError("还有问题没有作答：%s" % ", ".join(missing[:5]), "invalid_params")
        payload = {"type": card["request_type"]}
        if card.get("tool_use_id"):
            payload["tool_use_id"] = card["tool_use_id"]
        payload["answers"] = answers
        payload["state"] = "answered"
        lines = []
        for q in questions:
            values = answers[q["id"]]["answers"]
            labels = []
            options = {o["option_id"]: o for o in q.get("options") or []}
            for value in values:
                opt = options.get(value)
                labels.append(opt["label"] if opt else value)
            lines.append("- %s：%s" % (q.get("header") or q["question"], "、".join(labels)))
        agent_name = self.store.one("SELECT name FROM agents WHERE account_id=? AND agent_id=?",
                                    (account, agent_id))
        name = (agent_name["name"] if agent_name else "") or agent_id
        summary = "以你本人的身份提交 TRAE 卡片答案\nAgent：%s\n会话：%s\n状态：answered\n%s" % (
            name, pending["group_id"], "\n".join(lines))
        return {"name": RESPOND_INTERRUPT, "agent_id": agent_id, "group_id": pending["group_id"],
                "message_id": pending["message_id"], "card_key": card["card_key"],
                "interrupt_id": card["interrupt_id"], "claw_id": claw, "payload": payload,
                "summary": summary, "visible": "Agent %s 的中断卡片" % name}

    def interrupt_card(self, args):
        account = self.account()
        agent_id = args["agent_id"].strip()
        pending = self.store.one(
            "SELECT * FROM agent_pending WHERE account_id=? AND agent_id=? AND request_id=?",
            (account, agent_id, args["pending_id"]))
        out = {"agent_id": agent_id, "pending_id": args["pending_id"], "can_respond": False,
               "request_type": "", "tool_use_id": "", "conversation_id": "", "questions": [], "options": []}
        if pending is None:
            out["reason"] = "pending 不存在或已不属于该 Agent"
            return out
        out.update({"source": pending["source"], "status": pending["status"],
                    "conversation_id": pending["group_id"], "message_id": pending["message_id"]})
        if pending["status"] != "pending":
            out["reason"] = "这项请求已不是 pending"
            return out
        if pending["source"] != "card":
            out["reason"] = "at 提及或没有 interrupt_id 的问题不能通过 resume 提交"
            return out
        card = self.writes.card_for_pending(account, pending["message_id"], pending["request_id"])
        if card is None:
            out["reason"] = "本地没有完整卡片选项；请先同步该会话（此工具不访问网络）"
            return out
        questions = []
        flat_options = []
        for q in card.get("questions") or []:
            opts = []
            for opt in q.get("options") or []:
                item = {"option_id": opt["option_id"], "optionId": opt["option_id"],
                        "label": opt.get("label") or opt["option_id"]}
                if opt.get("description"):
                    item["description"] = opt["description"]
                opts.append(item)
                flat_options.append(dict(item, question_id=q["id"]))
            questions.append({"id": q["id"], "header": q.get("header") or q["question"],
                              "question": q["question"], "option_type": q.get("option_type") or "",
                              "options": opts, "with_other_input": bool(q.get("with_other_input"))})
        out.update({"request_type": card.get("request_type") or "",
                    "tool_use_id": card.get("tool_use_id") or "",
                    "interrupt_id": card.get("interrupt_id") or "", "questions": questions,
                    "options": flat_options, "card_status": card.get("status")})
        if not card.get("interrupt_id"):
            out["reason"] = "卡片没有 interrupt_id，不能通过 resume 提交"
        elif not card.get("request_type") or not questions:
            out["reason"] = "卡片结构不完整，缺少 request_type 或问题选项"
        elif card.get("status") != "pending" or not card.get("can_respond"):
            out["reason"] = "卡片已回答、已过期或当前不可提交"
        elif not card.get("claw_id") and not card.get("agent_id"):
            out["reason"] = "卡片缺少 Agent ID"
        else:
            out["can_respond"] = True
        return out

    # the user pressed Send in an inbox thing: that press is the confirmation

    def inbox_reply(self, params):
        thread = params.get("thread")
        text = params.get("text")
        if not isinstance(thread, str) or not thread.startswith("u:"):
            raise RpcError("只有普通群或 Agent 会话可以回复", "cannot_reply")
        parts = thread.split(":")
        if len(parts) < 4 or parts[2] != "g":
            raise RpcError("审批事项不能回复；请使用卡片确认操作", "cannot_reply")
        if not isinstance(text, str) or not text.strip() or len(text) > 4000:
            raise RpcError("回复正文应为 1~4000 字", "invalid_params")
        group_id, topic = self._parse_chat(thread)
        group = self.store.group(self.account(), group_id)
        if group is None:
            raise RpcError("没有这个会话", "invalid_params")
        client = self.get_client()
        if client is None:
            raise RpcError("还没登录 TRAE Lite", "not_signed_in")
        client_id = params.get("client_id")
        if client_id is not None and (not isinstance(client_id, str) or not client_id.strip() or len(client_id) > 200):
            raise RpcError("client_id 无效", "invalid_params")
        if client_id:
            cid = client_id.strip()
        else:
            raw = "%s|%s|%s" % (thread, params.get("last") or "", text)
            cid = hashlib.sha256(raw.encode("utf-8")).hexdigest()
        key = "reply:" + cid
        args = {"thread": thread, "text": text}
        digest = self._digest("inbox.reply", args)
        with self._key_lock(key):
            old = self.writes.op(self.account(), key)
            if old is not None:
                self._replay(old, digest)
                return {}
            row, first = self.writes.begin_op(self.account(), key, digest)
            if not first:
                self._replay(row, digest)
                return {}
            try:
                WriteClient(client).chat(group_id, text, topic)
            except Exception as exc:
                status, code, message = error_result(exc)
                self.writes.finish_op(self.account(), key, status, error_code=code, error_text=message)
                raise RpcError(message, code)
            self.writes.finish_op(self.account(), key, "done", result={})
            return {}
