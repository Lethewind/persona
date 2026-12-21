"""The two TRAE write endpoints and a read-response observer for interrupt cards.

Only Client.post is consumed.  There is no retry here: once a write has been attempted, the caller records either a
certain code=0 answer or an ambiguous/failed result.  Observation is best effort and never changes a sync response.
"""
import json

from . import attachments as att
from . import normalizer as norm
from .trae_http import UpstreamError

CHAT_PATH = "/api/coze_claw/message/chat"
RESUME_PATH = "/api/coze_claw/conversation/resume"
CARD_EXPIRED_CODE = 100000011
UNKNOWN_SEND = "这次写入可能已经生效，但没有拿到确定结果；不要重发，先到 TRAE 或用只读工具核对。"


class WriteClient:
    def __init__(self, client):
        self.client = client

    def chat(self, session_id, text, conversation_id="", reference_message_id=""):
        body = {
            "session_id": session_id,
            "content": text,
            "files": [],
            "skill_ids": [],
            "at_members": [],
            "reference_cards": [],
            "plugins": [],
        }
        if conversation_id:
            body["conversation_id"] = conversation_id
        if reference_message_id:
            body["reference_message_id"] = reference_message_id
        data = self._post(CHAT_PATH, body)
        return {"message_id": _id(data.get("message_id"))}

    def resume(self, claw_id, conversation_id, interrupt_id, payload):
        body = {"claw_id": claw_id, "conversation_id": conversation_id, "id": interrupt_id,
                "chat_payload": json.dumps(payload, ensure_ascii=False, separators=(",", ":"))}
        return self._post(RESUME_PATH, body)

    def _post(self, path, body):
        data = self.client.post(path, body)
        # A fake or a future transport may return the whole envelope instead of Client.post's unwrapped data.
        if isinstance(data, dict) and "code" in data and ("data" in data or "msg" in data):
            try:
                code = int(data.get("code") or 0)
            except (TypeError, ValueError):
                raise UpstreamError("changed", 200, path=path)
            if code:
                raise UpstreamError("api", 200, code, path=path)
            data = data.get("data") if isinstance(data.get("data"), dict) else {}
        if not isinstance(data, dict):
            raise UpstreamError("changed", 200, path=path)
        return data


def error_result(exc):
    """(status, code, safe human message) for an attempted write.  api errors are certain; transport ones are not."""
    kind = getattr(exc, "kind", "") or ""
    try:
        code = int(getattr(exc, "code", 0) or 0)
    except (TypeError, ValueError):
        code = 0
    if code == CARD_EXPIRED_CODE:
        return "failed", "card_expired", "这张确认卡片已过期，请在 TRAE 中刷新后再试；没有自动再次提交。"
    if kind == "auth":
        return "blocked", "auth", "TRAE 登录已过期，请重新登录后再试；本次没有自动重试。"
    if kind == "challenge":
        return "blocked", "challenge", "TRAE 要求完成安全验证；请在浏览器完成验证后重新发起，插件不会绕过验证。"
    if kind == "forbidden":
        return "blocked", "forbidden", "TRAE 拒绝了这次操作（403）；请确认当前账号和工作空间权限。"
    if kind == "rate_limited":
        return "blocked", "rate_limited", "TRAE 限流，本次没有自动重试；请先核对是否已生效，再用新的请求操作。"
    if kind == "api":
        return "failed", "upstream_rejected", "TRAE 明确拒绝了这次请求（业务码 %s）；没有自动重试。" % code
    if kind in ("offline", "changed"):
        # Keep the transport error type for the hub, while the persisted op status remains unknown/non-retryable.
        return "unknown", kind, UNKNOWN_SEND
    return "unknown", "unknown_result", UNKNOWN_SEND


def install_card_observer(client, store, account, log=None):
    """Wraps this client instance's post; methods such as list_messages keep calling the wrapped instance method."""
    if client is None or getattr(client, "_traelite_card_observer", False):
        return client
    original = client.post

    def observed(path, body):
        data = original(path, body)
        if path in ("/api/coze_claw/message/list", "/api/coze_claw/message/mget"):
            try:
                observe_messages(store, account, (body or {}).get("session_id", ""), data)
            except Exception as exc:  # cache extraction must never fail a read-only sync
                if log:
                    log("card observation skipped: %s" % type(exc).__name__)
        return data

    client.post = observed
    client._traelite_card_observer = True
    return client


def observe_messages(store, account, session_id, data):
    """Extracts only usable custom-card and ask_user_question definitions from message/list or mget data."""
    if not isinstance(data, dict):
        return 0
    messages = data.get("messages")
    if messages is None:
        messages = data.get("message_list")
    if isinstance(messages, dict):
        messages = list(messages.values())
    if not isinstance(messages, list):
        return 0
    observed = 0
    for raw in messages[:200]:
        if not isinstance(raw, dict):
            continue
        mid = _id(raw.get("id"))
        if not mid:
            continue
        sid = _id(session_id or raw.get("session_id"))
        sender = raw.get("sender") if isinstance(raw.get("sender"), dict) else {}
        sender_agent = _id(sender.get("claw_id"))
        read_store = getattr(store, "store", store)
        group = read_store.group(account, sid) if sid else None
        fallback_agent = sender_agent or ((group or {}).get("claw_id") if (group or {}).get("is_agent_dm") else "")
        roots = _json_roots(raw)
        seen_cards, seen_events = set(), set()
        for root in roots:
            for obj in _walk(root):
                if not isinstance(obj, dict):
                    continue
                cards = obj.get("cards")
                if isinstance(cards, list):
                    for card in cards:
                        if isinstance(card, dict) and id(card) not in seen_cards:
                            seen_cards.add(id(card))
                            record = _custom_card(card, raw, mid, sid, fallback_agent)
                            if record:
                                store.upsert_card(account, record)
                                observed += 1
                if obj.get("name") == "ask_user_question" or obj.get("tool_name") == "ask_user_question":
                    if id(obj) not in seen_events:
                        seen_events.add(id(obj))
                        record = _ask_card(obj, raw, mid, sid, fallback_agent)
                        if record:
                            store.upsert_card(account, record)
                            observed += 1
        # A replied readback can identify an already cached card by composer_id.
        if str(raw.get("status") or "") == "replied":
            composer = _id(raw.get("composer_id"))
            if composer:
                for card in store.cards_for_message(account, mid):
                    if card.get("interrupt_id") == composer:
                        store.mark_card(account, mid, card["card_key"], "answered", False)
    return observed


def _custom_card(card, raw, mid, sid, fallback_agent):
    render = str(card.get("render") or "").strip().lower()
    if render and render != "custom":
        return None
    shape = " ".join(str(card.get(key) or "") for key in ("card_type", "cardType", "template_type", "type")).lower()
    message_type = str(raw.get("message_type") or "").lower()
    if "ppt" in shape or "a2ui" in shape or "a2ui" in message_type or "ppt" in message_type:
        return None  # only the proven interrupt-card shape may produce a resume payload
    request = card.get("request") if isinstance(card.get("request"), dict) else {}
    iid = _id(card.get("interrupt_id") or card.get("interruptId") or request.get("interrupt_id")
              or request.get("interruptId"))
    tool_id = _id(card.get("tool_use_id") or card.get("toolUseId") or request.get("tool_use_id")
                  or request.get("toolUseId"))
    agent = _id(request.get("agentId") or request.get("agent_id") or card.get("agentId")
                or card.get("agent_id") or card.get("claw_id")) or fallback_agent
    rtype = str(request.get("type") or card.get("request_type") or card.get("requestType") or "").strip()
    if rtype in ("custom", "agent.card", "agent_card"):
        rtype = ""
    questions = _questions(card)
    if not rtype and questions:
        types = {q["option_type"] for q in questions}
        if len(types) == 1:
            rtype = next(iter(types))
    if not iid and not tool_id and not questions:
        return None
    if not iid and not questions:
        return None
    status = str(card.get("status") or request.get("status") or raw.get("status") or "").strip().lower()
    answered = status in ("replied", "answered", "resolved", "done", "completed") or _has_answers(card)
    can_respond = bool(iid and agent and rtype and questions and not answered)
    card_key = "card:" + iid if iid else ("tool:" + tool_id if tool_id else "q:" + questions[0]["id"])
    return {"message_id": mid, "card_key": card_key, "agent_id": agent, "claw_id": agent,
            "interrupt_id": iid, "session_id": sid, "request_type": rtype, "tool_use_id": tool_id,
            "questions": questions, "status": "answered" if answered else "pending", "can_respond": can_respond}


def _ask_card(event, raw, mid, sid, fallback_agent):
    data = event.get("input") if isinstance(event.get("input"), dict) else event.get("arguments")
    if not isinstance(data, dict):
        data = _json(event.get("input") or event.get("arguments")) or {}
    if not isinstance(data, dict):
        data = event
    questions = _questions(data) or _questions(event)
    if not questions:
        return None
    for q in questions:
        q["with_other_input"] = True
    tool_id = _id(event.get("tool_use_id") or event.get("toolUseId") or data.get("tool_use_id")
                  or data.get("toolUseId"))
    agent = _id(event.get("agentId") or event.get("agent_id") or data.get("agentId")
                or data.get("agent_id")) or fallback_agent
    iid = _id(event.get("interrupt_id") or event.get("interruptId") or data.get("interrupt_id")
              or data.get("interruptId"))
    status = str(raw.get("status") or event.get("status") or "").strip().lower()
    answered = status in ("replied", "answered", "resolved", "done", "completed") or _has_answers(event)
    can_respond = bool(iid and agent and not answered)
    card_key = "tool:" + tool_id if tool_id else "q:" + questions[0]["id"]
    raw_type = str(event.get("type") or data.get("type") or "").strip()
    req_type = raw_type if raw_type.startswith("question.") else "user.ask_answer"
    return {"message_id": mid, "card_key": card_key, "agent_id": agent, "claw_id": agent,
            "interrupt_id": iid, "session_id": sid, "request_type": req_type,
            "tool_use_id": tool_id, "questions": questions,
            "status": "answered" if answered else "pending", "can_respond": can_respond}


def _questions(root):
    found, seen = [], set()

    def walk(obj, depth):
        if depth > 8 or len(found) >= 20:
            return
        if isinstance(obj, dict):
            qs = obj.get("questions")
            if isinstance(qs, list):
                for raw in qs:
                    q = _question(raw)
                    if q and q["id"] not in seen:
                        seen.add(q["id"])
                        found.append(q)
            for key, value in obj.items():
                if key == "questions":
                    continue
                if isinstance(value, str) and value[:1] in ("{", "["):
                    value = _json(value)
                if isinstance(value, (dict, list)):
                    walk(value, depth + 1)
        elif isinstance(obj, list):
            for value in obj[:50]:
                walk(value, depth + 1)

    walk(root, 0)
    return found


def _question(raw):
    if not isinstance(raw, dict):
        return None
    qid = _card_id(raw.get("id") or raw.get("question_id"))
    header = _text(raw.get("header") or raw.get("title"), 200)
    question = _text(raw.get("question") or raw.get("text") or header, 1000)
    option_type = str(raw.get("optionType") or raw.get("option_type") or raw.get("type") or "").strip()
    if raw.get("multiSelect") is True or raw.get("multi_select") is True:
        option_type = "multi_select"
    options = []
    for opt in raw.get("options") if isinstance(raw.get("options"), list) else []:
        if not isinstance(opt, dict):
            continue
        raw_label = opt.get("label") or opt.get("text") or opt.get("optionId")
        label = _text(raw_label, 300)
        explicit = opt.get("optionId") or opt.get("option_id") or opt.get("id")
        if not explicit and isinstance(raw_label, str) and label != raw_label.strip()[:300]:
            continue  # an id derived from a label that carried a link would keep that link; leave the option out
        oid = _card_id(explicit or label)
        if not oid or not label:
            continue
        options.append({"option_id": oid, "label": label,
                        "description": _text(opt.get("description"), 500)})
    if not qid or not question or not options:
        return None
    return {"id": qid, "header": header or question[:120], "question": question,
            "option_type": option_type, "options": options,
            "with_other_input": bool(raw.get("withOtherInput") or raw.get("with_other_input"))}


def _json_roots(raw):
    roots = [raw]
    for key in ("content_v2", "content", "extra"):
        value = _json(raw.get(key))
        if value is not None:
            roots.append(value)
    return roots


def _walk(obj, depth=0):
    if depth > 10:
        return
    yield obj
    if isinstance(obj, dict):
        for value in obj.values():
            if isinstance(value, str) and value[:1] in ("{", "["):
                value = _json(value)
            if isinstance(value, (dict, list)):
                for child in _walk(value, depth + 1):
                    yield child
    elif isinstance(obj, list):
        for value in obj[:100]:
            for child in _walk(value, depth + 1):
                yield child


def _json(value):
    if isinstance(value, (dict, list)):
        return value
    if isinstance(value, str) and value[:1] in ("{", "["):
        try:
            return json.loads(value)
        except ValueError:
            return None
    return None


def _has_answers(obj):
    for key in ("answer", "answers", "selected", "selected_option", "selectedOptionIds", "user_choice"):
        value = obj.get(key) if isinstance(obj, dict) else None
        if value not in (None, "", [], {}):
            return True
    return False


def _id(value):
    if isinstance(value, bool) or value is None:
        return ""
    if isinstance(value, int):
        value = str(value)
    if not isinstance(value, str):
        return ""
    value = value.strip()
    if len(value) > 160 or any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in value):
        return ""
    return value


def _text(value, most):
    """Card text as shown and stored: signed/image URLs and unsafe schemes go through the same scrub as message
    bodies, so interrupt_cards and traelite_interrupt_card never hold a signature or file_uri."""
    if not isinstance(value, str):
        return ""
    return norm.scrub_text(value.strip()[:most]).strip()


def _card_id(value):
    """A question/option id; one that looks like a link or carries a signature is refused rather than stored."""
    value = _id(value)
    if not value or "://" in value or att.has_signature_marker(value):
        return ""
    return value


def sanitize_questions(questions):
    """Re-applies the card scrub to questions already decoded from questions_json (older rows)."""
    out = []
    for q in questions if isinstance(questions, list) else []:
        if not isinstance(q, dict):
            continue
        qid = _card_id(q.get("id"))
        question = _text(q.get("question"), 1000)
        options = []
        for opt in q.get("options") if isinstance(q.get("options"), list) else []:
            if not isinstance(opt, dict):
                continue
            oid = _card_id(opt.get("option_id"))
            label = _text(opt.get("label"), 300)
            if oid and label:
                options.append({"option_id": oid, "label": label, "description": _text(opt.get("description"), 500)})
        if qid and question and options:
            out.append({"id": qid, "header": _text(q.get("header"), 200) or question[:120], "question": question,
                        "option_type": str(q.get("option_type") or ""), "options": options,
                        "with_other_input": bool(q.get("with_other_input"))})
    return out
