"""Read visible card content for one topic using the signed-in LarkAgentX client."""
from .cards import universal_body

TOPIC_CARDS_MOST = 8
TOPIC_CARD_TEXT_MOST = 24000


def _object(value):
    return value if isinstance(value, dict) else {}


def _id(value):
    return str(value or "")


def _topic_messages(response, chat, root):
    for thread_id, thread in _object(response.get("threads")).items():
        thread = _object(thread)
        if _id(thread.get("channelId")) != chat or _id(thread.get("rootMessageId")) != root:
            continue
        messages = _object(_object(response.get("threadMessages")).get(thread_id))
        yield thread_id, _object(messages.get("rootMessage"))
        for value in messages.get("lastMessages") or ():
            yield thread_id, _object(value)
        for value in _object(response.get("lastReplyMessages")).values():
            yield thread_id, _object(value)
        yield thread_id, _object(_object(response.get("rootMessages")).get(root))


def _card_result(result, refs, by_card):
    result = _object(result)
    if result.get("errCode", 0) not in (0, "0"):
        return "", ""
    card = _object(result.get("card"))
    card_id = _id(card.get("hostCardId") or card.get("cardId"))
    msg_id = _id(card.get("bizId"))
    if not msg_id:
        ids = by_card.get(card_id, ())
        if len(ids) == 1:
            msg_id = ids[0]
    if msg_id not in refs or (card.get("hostCardId") and card_id != refs[msg_id]):
        return "", ""
    return msg_id, universal_body(_object(card.get("content")).get("card"))


def read_topic_cards(api, decode, chat, root, topic, trigger, before, limit):
    """Return card messages before the trigger, without persisting results or acting on card callbacks."""
    if not all(isinstance(value, str) and value.isdecimal() for value in (chat, root, topic, trigger)):
        return []
    response = _object(api("thread.PullThreadsByIDsRequest", {
        "threadIds": list(dict.fromkeys((topic, root))), "lastMessageCount": limit,
    }))
    candidates = {}
    for thread_id, message in _topic_messages(response, chat, root):
        msg_id = _id(message.get("id"))
        if (not msg_id.isdecimal() or msg_id == trigger or msg_id in candidates
                or _id(message.get("chatId") or message.get("channelId")) != chat
                or (msg_id != root and _id(message.get("rootId")) != root
                    and _id(message.get("threadId")) != thread_id)
                or message.get("isRemoved") or message.get("isNoTraceRemoved")):
            continue
        normalized, data = decode(message)
        if normalized is None or not 0 < normalized["at"] < before:
            continue
        candidates[msg_id] = normalized, data

    newest = sorted(candidates, key=lambda msg_id: candidates[msg_id][0]["at"], reverse=True)
    selected = list(dict.fromkeys(([root] if root in candidates else []) + newest))[:TOPIC_CARDS_MOST]
    bodies, refs, by_card = {}, {}, {}
    for msg_id in selected:
        _, data = candidates[msg_id]
        body = universal_body(data.get("jsonCard"))
        ref = _id(data.get("cardId"))
        if body:
            bodies[msg_id] = body
        elif ref:
            refs[msg_id] = ref
            by_card.setdefault(ref, []).append(msg_id)
    if refs:
        reply = _object(api("entities.BatchPullUniversalCardsByBizRequest", {
            "bizType": 1,
            "bizId": [{"bizId": msg_id, "hostCardId": ref} for msg_id, ref in refs.items()],
        }))
        for result in _object(reply.get("bizResults")).values():
            msg_id, body = _card_result(result, refs, by_card)
            if msg_id and body:
                bodies[msg_id] = body

    remaining = TOPIC_CARD_TEXT_MOST
    out = []
    for msg_id in selected:
        text = bodies.get(msg_id)
        if text and len(text) <= remaining:
            out.append(dict(candidates[msg_id][0], text=text))
            remaining -= len(text)
    return out
