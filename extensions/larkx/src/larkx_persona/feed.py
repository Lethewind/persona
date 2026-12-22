"""Pure helpers for Feishu feed cards, read-state sync, message search (UNIVERSAL_SEARCH) and message recall."""
import base64
import json
import re
import secrets
import string

_HIGHLIGHT_TAG = re.compile(r"</?(?:em|h|b|mark|span)\b[^>]*>", re.IGNORECASE)
_SESSION_CHARS = string.ascii_lowercase + string.digits
_CURSOR_PREFIX = "us1."
_CHAT_CARD_TYPES = {0, 1, 6, 8, 10, 12, 13, 14}
_BOT_CARD_TYPES = {6, 8, 12, 13, 14}
_BOX_CARD_TYPE = 5
_ENTITY_MESSAGE = 5
_ENTITY_DOC = 7
_ENTITY_WIKI = 8
_DOC_TYPES = [1, 2, 5, 8, 4, 3, 11, 12, 9]
_WIKI_TYPES = [1, 2, 5, 8, 4, 3, 11, 12]
_DOC_TYPE_NAMES = {
    1: "doc", 2: "sheet", 3: "bitable", 4: "mindnote", 5: "file",
    8: "docx", 9: "folder", 11: "slides", 12: "wiki", 22: "docx",
}
_DOC_URL_RE = re.compile(
    r"https?://[A-Za-z0-9.-]+/(docx|docs|wiki|sheets|base|slides|mindnotes|file)/([A-Za-z0-9_-]{6,64})",
    re.IGNORECASE,
)
_TIME_UNIT_MAP = {"DAY": 1, "WEEK": 2, "MONTH": 3, "YEAR": 4}
_HAS_MORE_MAP = {"UNKNOWN": 0, "NO_MORE": 1, "HAS_MORE": 2, "NEED_COLD_DATA": 3, "COLD_DATA_HAS_MORE": 4}


def _int(value, default=0):
    if isinstance(value, bool) or value is None:
        return default
    if isinstance(value, int):
        return value
    if isinstance(value, float):
        return int(value)
    if isinstance(value, str):
        s = value.strip()
        if s and (s.isdecimal() or (s[0] == "-" and s[1:].isdecimal())):
            return int(s)
    return default


def _timestamp(ms_value, sec_value=0):
    ms = _int(ms_value)
    if ms > 0:
        return ms / 1000.0 if ms > 1e12 else float(ms)
    sec = _int(sec_value)
    if sec > 0:
        return sec / 1000.0 if sec > 1e12 else float(sec)
    return 0.0


def _enum_int(value, names=None):
    if isinstance(value, bool) or value is None:
        return 0
    if isinstance(value, int):
        return value
    if isinstance(value, str):
        s = value.strip()
        if s.isdecimal():
            return int(s)
        if names and s.upper() in names:
            return names[s.upper()]
    return 0


def _remind_state(value):
    if type(value) is not bool:
        return None
    return "normal" if value else "muted"


def mute_of(info):
    """Whole-chat reminder state from a Chat dict ('normal', 'muted', or 'unknown')."""
    if not isinstance(info, dict):
        return "unknown"
    states = []
    settings = info.get("userSetting")
    if isinstance(settings, dict):
        state = _remind_state(settings.get("isRemind"))
        if state is not None:
            states.append(state)
    state = _remind_state(info.get("isRemind"))
    if state is not None:
        states.append(state)
    return states[0] if states and len(set(states)) == 1 else "unknown"


def classify_chat(info, card=None):
    """Return (kind, is_bot, is_topic) using Persona's five chat-domain kinds: dm, group, bot, official, system."""
    info = info if isinstance(info, dict) else {}
    card = card if isinstance(card, dict) else {}
    card_type = _enum_int(card.get("type"), {
        "CHAT": 1, "MAIL": 2, "DOC": 3, "THREAD": 4, "BOX": 5, "OPENAPP": 6,
        "TOPIC": 7, "APP_CHAT": 8, "SUBSCRIPTION": 10, "MSG_THREAD": 11,
        "MY_AI": 12, "APP_FEED": 13, "KNOWLEDGE_AI": 14,
    })
    chat_type = _enum_int(info.get("type"), {"P2P": 1, "GROUP": 2, "TOPIC_GROUP": 3})
    chat_mode = _enum_int(info.get("chatMode"), {"DEFAULT": 1, "THREAD_V2": 2})
    is_topic = chat_type == 3 or chat_mode == 2

    if card_type in _BOT_CARD_TYPES or info.get("isP2pAi") or info.get("isP2pOfficialBotAi"):
        return "bot", True, False
    if card_type == 10:
        return "official", False, False
    if chat_type == 1:
        if info.get("isCustomerService") or _int(info.get("oncallId")) > 0:
            return "official", False, False
        return "dm", False, False
    if chat_type in (2, 3):
        return "group", False, is_topic
    return "group", False, is_topic


def unread_count(info):
    """Non-negative unread count for a Chat dict, reconciling readPosition and badge counters."""
    if not isinstance(info, dict):
        return 0
    last_pos = _int(info.get("lastMessagePosition"))
    read_pos = _int(info.get("readPosition"))
    if last_pos > 0 and read_pos >= last_pos:
        return 0
    has_badge = "lastMessagePositionBadgeCount" in info and "readPositionBadgeCount" in info
    if has_badge:
        last_badge = _int(info.get("lastMessagePositionBadgeCount"), -1)
        read_badge = _int(info.get("readPositionBadgeCount"), -1)
        if last_badge >= 0 and read_badge >= 0:
            diff = max(0, last_badge - read_badge)
            if diff > 0:
                return diff
    new_count = _int(info.get("newMessageCount"))
    if new_count > 0:
        return new_count
    no_badge = _int(info.get("noBadgedNewMessageCount"))
    if no_badge > 0:
        return no_badge
    if last_pos > read_pos > 0:
        return last_pos - read_pos
    return 0


def parse_feed_card(card, chat_info, *, default_feed_type=1, collapsed_override=False):
    """Normalize one FeedCard + Chat entry, or return None for non-chat / hidden cards."""
    if not isinstance(card, dict):
        return None
    card_type = _enum_int(card.get("type"), {
        "CHAT": 1, "MAIL": 2, "DOC": 3, "THREAD": 4, "BOX": 5, "OPENAPP": 6,
        "TOPIC": 7, "APP_CHAT": 8, "SUBSCRIPTION": 10, "MSG_THREAD": 11,
        "MY_AI": 12, "APP_FEED": 13, "KNOWLEDGE_AI": 14,
    })
    if card_type not in _CHAT_CARD_TYPES:
        return None
    status = _enum_int(card.get("status"), {"NORMAL": 1, "DELETED": 2})
    if card.get("isHide") or status not in (0, 1):
        return None
    chat_id = str(card.get("id") or (chat_info or {}).get("id") or "").strip()
    if not chat_id or chat_id == "0":
        return None
    info = chat_info if isinstance(chat_info, dict) else {}
    kind, is_bot, is_topic = classify_chat(info, card)
    feed_type = _enum_int(card.get("feedType"), {"INBOX": 1, "DONE": 2}) or default_feed_type
    parent_card = _int(card.get("parentCardId"))
    collapsed = bool(collapsed_override or parent_card > 0)
    done = feed_type == 2
    last_pos = _int(info.get("lastMessagePosition"))
    read_pos = _int(info.get("readPosition"))
    last_at = max(
        _timestamp(card.get("updateTimeMs"), card.get("updateTime")),
        _timestamp(info.get("updateTimeMs"), info.get("updateTime")),
    )
    return {
        "id": chat_id,
        "name": str(info.get("name") or "").strip(),
        "kind": kind,
        "bot": is_bot,
        "topic": is_topic,
        "mute": mute_of(info),
        "collapsed": collapsed,
        "done": done,
        "unread": unread_count(info),
        "read_position": read_pos,
        "last_position": last_pos,
        "estimate": max(0, last_pos),
        "last_at": last_at,
        "last_message_id": str(info.get("lastMessageId") or "").strip(),
        "is_dissolved": bool(info.get("isDissolved")),
    }


def parse_feed_cards_response(resp, *, default_feed_type=1, collapsed=False):
    """Parse a feed.PullFeedCardsResponse dict into (items, box_card_id, next_cursor, raw_messages_by_chat)."""
    if not isinstance(resp, dict):
        return [], "", 0, {}
    cards = resp.get("cards") or []
    chats_map = resp.get("chats") if isinstance(resp.get("chats"), dict) else {}
    messages_map = resp.get("messages") if isinstance(resp.get("messages"), dict) else {}
    chats_by_id = {}
    for key, info in chats_map.items():
        if isinstance(info, dict):
            chats_by_id[str(key)] = info
            cid = str(info.get("id") or "")
            if cid:
                chats_by_id.setdefault(cid, info)

    raw_messages = {}
    for key, raw_msg in messages_map.items():
        if not isinstance(raw_msg, dict):
            continue
        cid = str(raw_msg.get("chatId") or raw_msg.get("channelId") or "")
        if cid:
            raw_messages[cid] = raw_msg
        elif key:
            raw_messages.setdefault(str(key), raw_msg)

    items = []
    seen = set()
    box_card_id = ""
    for card in cards:
        if not isinstance(card, dict):
            continue
        ctype = _enum_int(card.get("type"), {"BOX": 5})
        if ctype == _BOX_CARD_TYPE and not box_card_id:
            bid = str(card.get("id") or "").strip()
            if bid and bid != "0":
                box_card_id = bid
            continue
        cid = str(card.get("id") or "").strip()
        parsed = parse_feed_card(card, chats_by_id.get(cid), default_feed_type=default_feed_type,
                                 collapsed_override=collapsed)
        if parsed and parsed["id"] not in seen:
            seen.add(parsed["id"])
            items.append(parsed)

    for cid, info in chats_by_id.items():
        if cid in seen or not cid or cid == "0":
            continue
        kind, is_bot, is_topic = classify_chat(info)
        last_pos = _int(info.get("lastMessagePosition"))
        seen.add(cid)
        items.append({
            "id": cid,
            "name": str(info.get("name") or "").strip(),
            "kind": kind,
            "bot": is_bot,
            "topic": is_topic,
            "mute": mute_of(info),
            "collapsed": bool(collapsed),
            "done": default_feed_type == 2,
            "unread": unread_count(info),
            "read_position": _int(info.get("readPosition")),
            "last_position": last_pos,
            "estimate": max(0, last_pos),
            "last_at": _timestamp(info.get("updateTimeMs"), info.get("updateTime")),
            "last_message_id": str(info.get("lastMessageId") or "").strip(),
            "is_dissolved": bool(info.get("isDissolved")),
        })

    next_cursor = _int(resp.get("nextCursor"))
    return items, box_card_id, next_cursor, raw_messages


def parse_chat_read_state(chat_id, info, card=None, *, unauthorized=False):
    """Combine PullChatsByIds + PullFeedCardsByIds data for one conversation."""
    if unauthorized:
        return {"id": str(chat_id), "unreadable": True}
    if not isinstance(info, dict):
        if isinstance(card, dict):
            feed_type = _enum_int(card.get("feedType"), {"INBOX": 1, "DONE": 2})
            return {
                "id": str(chat_id),
                "unreadable": False,
                "collapsed": _int(card.get("parentCardId")) > 0,
                "done": feed_type == 2,
            }
        return {"id": str(chat_id), "unreadable": False}
    kind, is_bot, is_topic = classify_chat(info, card)
    feed_type = _enum_int((card or {}).get("feedType"), {"INBOX": 1, "DONE": 2})
    last_pos = _int(info.get("lastMessagePosition"))
    read_pos = _int(info.get("readPosition"))
    out = {
        "id": str(chat_id),
        "name": str(info.get("name") or "").strip(),
        "kind": kind,
        "bot": is_bot,
        "topic": is_topic,
        "mute": mute_of(info),
        "unread": unread_count(info),
        "read_position": read_pos,
        "last_position": last_pos,
        "estimate": max(0, last_pos),
        "last_at": _timestamp(info.get("updateTimeMs"), info.get("updateTime")),
        "unreadable": bool(info.get("isDissolved")),
    }
    if isinstance(card, dict):
        out["collapsed"] = _int(card.get("parentCardId")) > 0
        out["done"] = feed_type == 2
    return out


# Universal Search (cmd 11021, usearch.UniversalSearchRequest)

def _new_search_session():
    return "".join(secrets.choice(_SESSION_CHARS) for _ in range(10))


def _encode_search_cursor(session, seq, token, storage_info=None):
    state = [session, int(seq)]
    if isinstance(storage_info, dict) and storage_info:
        cleaned = {}
        if "isNeedColdData" in storage_info:
            cleaned["isNeedColdData"] = bool(storage_info["isNeedColdData"])
        if "timeSize" in storage_info:
            cleaned["timeSize"] = _int(storage_info["timeSize"])
        if "timeUnit" in storage_info:
            u = _enum_int(storage_info["timeUnit"], _TIME_UNIT_MAP)
            if u > 0:
                cleaned["timeUnit"] = u
        if storage_info.get("timeText"):
            cleaned["timeText"] = str(storage_info["timeText"])
        if "hasMoreInfo" in storage_info:
            cleaned["hasMoreInfo"] = _enum_int(storage_info["hasMoreInfo"], _HAS_MORE_MAP)
        if cleaned:
            state.append(cleaned)
    prefix = base64.urlsafe_b64encode(json.dumps(state, separators=(",", ":")).encode("utf-8")).decode("ascii").rstrip("=")
    return "%s%s.%s" % (_CURSOR_PREFIX, prefix, token)


def _decode_search_cursor(cursor):
    if isinstance(cursor, str) and cursor.startswith(_CURSOR_PREFIX):
        dot = cursor.find(".", len(_CURSOR_PREFIX))
        if dot > len(_CURSOR_PREFIX) and dot < len(cursor) - 1:
            raw_prefix = cursor[len(_CURSOR_PREFIX):dot]
            pad = "=" * ((4 - len(raw_prefix) % 4) % 4)
            try:
                state = json.loads(base64.urlsafe_b64decode(raw_prefix + pad).decode("utf-8"))
                if isinstance(state, list) and len(state) >= 2 and isinstance(state[0], str) and isinstance(state[1], int):
                    out = {
                        "searchSession": state[0],
                        "sessionSeqId": state[1] + 1,
                        "paginationToken": cursor[dot + 1:],
                    }
                    if len(state) >= 3 and isinstance(state[2], dict):
                        out["storageInfo"] = state[2]
                    return out
            except Exception:
                pass
    out = {"searchSession": _new_search_session(), "sessionSeqId": 10}
    if cursor:
        out["paginationToken"] = str(cursor)
    return out


def build_message_search_request(query="", *, limit=20, locale="zh_CN", chat="", sender="", at_user="",
                                 since=0, until=0, cursor="", all_history=False):
    """Build a usearch.UniversalSearchRequest dict for SEARCH_MESSAGES."""
    page_size = max(1, min(int(limit or 20), 50))
    paging = _decode_search_cursor(cursor)
    common_filter = {
        "enableExtendedSearch": True,
        "includeOuterTenant": True,
        "useExtendedSearchV2": True,
    }
    if chat:
        common_filter["chatId"] = str(chat)

    msg_filter = {}
    start_ts = _int(since)
    end_ts = _int(until)
    if start_ts <= 0 and all_history:
        start_ts = 1
    if start_ts > 0 or end_ts > 0:
        tr = {}
        if start_ts > 0:
            tr["startTime"] = start_ts
        if end_ts > 0:
            tr["endTime"] = end_ts
        msg_filter["timeRange"] = tr
    if chat:
        msg_filter["chatIds"] = [str(chat)]
    if sender:
        msg_filter["creatorIds"] = [str(sender)]
    if at_user:
        msg_filter["includeAtUserIds"] = [str(at_user)]

    header = {
        "searchSession": paging["searchSession"],
        "sessionSeqId": paging["sessionSeqId"],
        "query": str(query or ""),
        "locale": locale,
        "pageSize": page_size,
        "searchContext": {
            "tagName": "SEARCH_MESSAGES",
            "commonFilter": common_filter,
            "entityItems": [{
                "type": _ENTITY_MESSAGE,
                "filter": {"messageFilter": msg_filter},
                "selector": {"messageSelector": {"isAggregated": False, "needColdHotMode": True}},
            }],
        },
        "extraParam": {"enableMessageAttachment": True},
    }
    if paging.get("paginationToken"):
        header["paginationToken"] = paging["paginationToken"]
    if paging.get("storageInfo"):
        header["storageInfo"] = paging["storageInfo"]
    return {"header": header}


def strip_highlight(value):
    return _HIGHLIGHT_TAG.sub("", str(value or "")).strip()


def parse_message_search_response(resp, req_header=None, *, chat=""):
    """Parse a usearch.UniversalSearchResponse dict into {hits, next, more}."""
    if not isinstance(resp, dict):
        return {"hits": [], "next": "", "more": False}
    header = resp.get("header") if isinstance(resp.get("header"), dict) else {}
    hits = []
    for item in resp.get("results") or []:
        if not isinstance(item, dict):
            continue
        etype = _enum_int(item.get("type"), {"MESSAGE": 5})
        if etype != _ENTITY_MESSAGE:
            continue
        rm = item.get("resultMeta") if isinstance(item.get("resultMeta"), dict) else {}
        meta = rm.get("messageMeta") if isinstance(rm.get("messageMeta"), dict) else {}
        chat_id = str(meta.get("chatId") or "").strip()
        msg_id = str(meta.get("id") or item.get("id") or "").strip()
        if not msg_id or not chat_id:
            continue
        if chat and chat_id != str(chat):
            continue
        title = strip_highlight(item.get("titleHighlighted"))
        snippet = strip_highlight(item.get("summaryHighlighted"))
        pos = _int(meta.get("position"))
        at = _timestamp(0, meta.get("createTime"))
        hits.append({
            "id": msg_id,
            "chat": chat_id,
            "chat_name": "" if chat else title,
            "sender": str(meta.get("fromId") or "").strip(),
            "sender_name": title if chat else "",
            "position": pos,
            "at": at,
            "text": snippet,
            "is_p2p": bool(meta.get("isP2pChat")),
        })

    token = str(header.get("paginationToken") or "").strip()
    has_more = bool(header.get("hasMore")) and bool(token)
    next_cursor = ""
    if has_more:
        session = str((req_header or {}).get("searchSession") or header.get("searchSession") or _new_search_session())
        seq = _int((req_header or {}).get("sessionSeqId") or header.get("sessionSeqId") or 10)
        next_cursor = _encode_search_cursor(session, seq, token, header.get("storageInfo"))
    return {"hits": hits, "next": next_cursor, "more": has_more}


# Recall error classification

def classify_recall_error(error):
    """Map an exception raised while recalling a Feishu message to (status, human_message)."""
    name = type(error).__name__.lower()
    text = str(error or "").lower()
    if "expired" in name or "unauthorized" in text or "401" in text:
        return "unavailable", "飞书登录状态已失效，请重新扫码登录。"
    if "already" in text or "recalled" in text or "deleted" in text or "not found" in text or "not exist" in text:
        return "already_recalled", ""
    if "timeout" in text or "timed out" in text or "connection" in text or "502" in text or "503" in text or "504" in text:
        return "unknown", "撤回请求超时或网络异常，结果不确定，请先去飞书确认。"
    if "time" in text or "exceed" in text or "expire" in text or "cannot recall" in text or "24" in text:
        return "not_recallable", "这条消息已超过飞书允许的撤回时限或不支持撤回。"
    if "permission" in text or "forbidden" in text or "403" in text or "denied" in text or "refuse" in text:
        return "refused", "飞书拒绝了撤回请求（可能没有权限或不是本人发出的消息）。"
    return "unknown", "撤回结果不确定，请先去飞书确认。"


# Doc / Wiki Search (usearch.UniversalSearchRequest, tagName=SEARCH_DOC)

def extract_feishu_doc_token(url):
    """Return (kind, token) from a Feishu/Lark document or wiki URL, or ('', '')."""
    m = _DOC_URL_RE.search(str(url or ""))
    if not m:
        return "", ""
    return m.group(1).lower(), m.group(2)


def build_doc_search_request(query="", *, limit=20, locale="zh_CN", owner="", chat="",
                             only_title=False, only_comment=False, cursor=""):
    """Build a usearch.UniversalSearchRequest dict for SEARCH_DOC (docs + wiki)."""
    page_size = max(1, min(int(limit or 20), 50))
    paging = _decode_search_cursor(cursor)
    shared = {"crossLanguage": False, "onlyTitle": bool(only_title), "sortType": 1}
    if owner:
        shared["creatorIds"] = [str(owner)]
    if chat:
        shared["chatIds"] = [str(chat)]

    doc_filter = dict(shared, type=list(_DOC_TYPES), onlyComment=bool(only_comment))
    wiki_filter = dict(shared, type=list(_WIKI_TYPES), onlyComment=bool(only_comment))
    header = {
        "searchSession": paging["searchSession"],
        "sessionSeqId": paging["sessionSeqId"],
        "query": str(query or ""),
        "locale": locale,
        "pageSize": page_size,
        "searchContext": {
            "tagName": "SEARCH_DOC",
            "commonFilter": {
                "enableExtendedSearch": True,
                "includeOuterTenant": True,
                "useExtendedSearchV2": True,
            },
            "entityItems": [
                {"type": _ENTITY_DOC, "filter": {"docFilter": doc_filter}},
                {"type": _ENTITY_WIKI, "filter": {"wikiFilter": wiki_filter}},
            ],
        },
        "extraParam": {"enableFolder": True, "needShowPath": True},
    }
    if paging.get("paginationToken"):
        header["paginationToken"] = paging["paginationToken"]
    if paging.get("storageInfo"):
        header["storageInfo"] = paging["storageInfo"]
    return {"header": header}


def parse_doc_search_response(resp, req_header=None):
    """Parse a SEARCH_DOC UniversalSearchResponse into {hits, next, more}."""
    if not isinstance(resp, dict):
        return {"hits": [], "next": "", "more": False}
    header = resp.get("header") if isinstance(resp.get("header"), dict) else {}
    hits, seen = [], set()
    for item in resp.get("results") or []:
        if not isinstance(item, dict):
            continue
        etype = _enum_int(item.get("type"), {"DOC": 7, "WIKI": 8})
        if etype not in (_ENTITY_DOC, _ENTITY_WIKI):
            continue
        rm = item.get("resultMeta") if isinstance(item.get("resultMeta"), dict) else {}
        meta = (rm.get("wikiMeta") if etype == _ENTITY_WIKI else rm.get("docMeta")) or {}
        if not isinstance(meta, dict):
            meta = {}
        url = str(meta.get("url") or meta.get("docUrl") or "").strip()
        token = str(meta.get("wikiToken") or meta.get("token") or meta.get("id") or item.get("id") or "").strip()
        if not token and url:
            _, token = extract_feishu_doc_token(url)
        if not token or token in seen:
            continue
        seen.add(token)
        dtype = _enum_int(meta.get("type"))
        title = strip_highlight(item.get("titleHighlighted")) or token
        snippet = strip_highlight(item.get("summaryHighlighted"))
        update_at = _timestamp(0, meta.get("updateTime") or meta.get("editTime") or meta.get("createTime"))
        last_open_at = _timestamp(0, meta.get("lastOpenTime"))
        hits.append({
            "token": token,
            "kind": "wiki" if etype == _ENTITY_WIKI else "doc",
            "doc_type": _DOC_TYPE_NAMES.get(dtype, "wiki" if etype == _ENTITY_WIKI else "doc"),
            "title": title,
            "url": url,
            "owner_id": str(meta.get("ownerId") or "").strip(),
            "owner_name": str(meta.get("ownerName") or "").strip(),
            "edit_user_name": str(meta.get("editUserName") or "").strip(),
            "space_name": str(meta.get("spaceName") or "").strip(),
            "update_at": update_at,
            "last_open_at": last_open_at,
            "snippet": snippet,
        })

    token = str(header.get("paginationToken") or "").strip()
    has_more = bool(header.get("hasMore")) and bool(token)
    next_cursor = ""
    if has_more:
        session = str((req_header or {}).get("searchSession") or header.get("searchSession") or _new_search_session())
        seq = _int((req_header or {}).get("sessionSeqId") or header.get("sessionSeqId") or 10)
        next_cursor = _encode_search_cursor(session, seq, token, header.get("storageInfo"))
    return {"hits": hits, "next": next_cursor, "more": has_more}


# Message read state (messages.PullMessageReadStateResponse)

def parse_read_state_response(resp, message_id):
    """Parse PullMessageReadStateResponse for one message_id."""
    if not isinstance(resp, dict):
        return {"message_id": str(message_id), "read_count": 0, "unread_count": 0, "read_user_ids": [], "unread_user_ids": []}
    states = resp.get("readStates") if isinstance(resp.get("readStates"), dict) else {}
    st = states.get(str(message_id))
    if not isinstance(st, dict):
        st = next((v for v in states.values() if isinstance(v, dict)), {})
    return {
        "message_id": str(message_id),
        "read_count": max(0, _int(st.get("readCount"))),
        "unread_count": max(0, _int(st.get("unreadCount"))),
        "read_user_ids": [str(u) for u in (st.get("readUserIds") or []) if u],
        "unread_user_ids": [str(u) for u in (st.get("unreadUserIds") or []) if u],
    }


# Thread messages summary (thread.PullThreadsByIDsResponse)

def parse_thread_summary_response(resp, thread_id):
    """Parse PullThreadsByIDsResponse into thread metadata and bundled raw message dicts."""
    if not isinstance(resp, dict):
        return {"thread_id": str(thread_id), "channel_id": "", "root_id": "", "last_position": 0, "reply_count": 0, "raw_messages": []}
    threads = resp.get("threads") if isinstance(resp.get("threads"), dict) else {}
    t = threads.get(str(thread_id)) or next((v for v in threads.values() if isinstance(v, dict)), {})
    if not isinstance(t, dict):
        t = {}
    raw = []
    seen = set()
    for bucket in ("rootMessages", "lastReplyMessages", "threadMessages"):
        val = resp.get(bucket)
        items = list(val.values()) if isinstance(val, dict) else (val if isinstance(val, list) else [])
        for entry in items:
            if isinstance(entry, dict) and entry.get("id"):
                mid = str(entry["id"])
                if mid not in seen:
                    seen.add(mid)
                    raw.append(entry)
    return {
        "thread_id": str(t.get("id") or thread_id),
        "channel_id": str(t.get("channelId") or ""),
        "root_id": str(t.get("rootMessageId") or ""),
        "last_position": max(0, _int(t.get("lastMessagePosition"))),
        "reply_count": max(0, _int(t.get("replyCount"))),
        "raw_messages": raw,
    }
