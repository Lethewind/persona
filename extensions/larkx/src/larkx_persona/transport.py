"""Hub-authorized owner sends. Preflight is read-only; uncertain deliveries are never retried."""
import hashlib
import html
import json
import re

from .real import SendRejectedError, parse_markdown_rich_text
from .wire import RpcError


def _text(p):
    text = p.get("text")
    if not isinstance(text, str) or not text.strip() or len(text) > 4000 or len(text.encode()) > 16000 or "\0" in text:
        raise RpcError("Message must contain 1–4000 characters and at most 16000 bytes.", "invalid_params")
    raw = p.get("mentions") or []
    if not isinstance(raw, list) or len(raw) > 100:
        raise RpcError("Invalid mentions.", "invalid_params")
    mentions = []
    for m in raw:
        if not isinstance(m, dict) or not isinstance(m.get("ref"), str) or not re.fullmatch(r"[1-9][0-9]*", m["ref"]):
            raise RpcError("Only explicit numeric person mentions are supported; everyone mentions are unavailable.", "invalid_params")
        mentions.append({"id": m["ref"], "name": m.get("name")})
    # The hub prepares @name text but sends canonical <at> tags. Convert only tags bound to its structured mentions.
    bound = {m["id"]: m["name"] for m in mentions}
    def replace(match):
        ref, name = match.groups()
        if ref not in bound or html.unescape(name) != bound[ref]:
            raise RpcError("Mention does not match the approved binding.", "invalid_params")
        return "@" + bound[ref]
    text = re.sub(r'<at\s+user_id="([^"]+)">([^<]*)</at>', replace, text) if mentions else text
    try:
        parse_markdown_rich_text(text, mentions)
    except (ValueError, TypeError) as e:
        raise RpcError("Invalid message or mention binding.", "invalid_params") from e
    return text, mentions


def _option(c, p):
    target = p.get("target")
    if not isinstance(target, str) or not target or len(target) > 256 or target != target.strip() or any(ord(x) < 32 for x in target) or (target.isnumeric() and not re.fullmatch(r"[1-9][0-9]*", target)):
        raise RpcError("An exact recipient or conversation id is required.", "invalid_params")
    if p.get("reply_to") or p.get("reply_in_thread"):
        raise RpcError("Quoted and thread replies are not supported by this transport.", "cannot_send")
    if not c._signed_in or not c._account_id:
        raise RpcError("Sign in before using the owner sender.", "cannot_send")
    # No create_chat, search, or cached-kind fallback: preflight must not create remote state or guess a destination.
    info = c.backend.outbound_chat(target)
    scope = info.get("scope")
    dispatch = target
    if scope == "unknown" and re.fullmatch(r"[1-9][0-9]*", target) and hasattr(c.backend, "outbound_user_dm"):
        # A delegated recipient may be a user id. CheckP2PChatsExistByUser is
        # read-only; never create a chat or infer one from message history.
        dispatch = c.backend.outbound_user_dm(target)
        if not dispatch or dispatch == target:
            raise RpcError("The target is not a visible conversation and no existing direct conversation could be verified for this recipient.", "cannot_send")
        info = c.backend.outbound_chat(dispatch)
        scope = info.get("scope")
        if scope == "owner_dm" and (not hasattr(c.backend, "outbound_dm_matches") or not c.backend.outbound_dm_matches(dispatch, target)):
            raise RpcError("The resolved direct conversation does not contain the exact recipient and the signed-in account.", "cannot_send")
    if scope not in ("owner_dm", "group"):
        raise RpcError("The destination could not be verified as an existing direct or group conversation.", "cannot_send")
    if dispatch != target and scope != "owner_dm":
        raise RpcError("A user recipient resolves only to a verified direct conversation.", "cannot_send")
    binding = json.dumps([str(c._account_id), target, dispatch, scope], separators=(",", ":"))
    return {"option_key": "owner:" + hashlib.sha256(binding.encode()).hexdigest(),
            "identity": "user", "label": "Feishu — your account", "chat_scope": scope,
            "resolved_target": dispatch, "resolved_name": info.get("name") or ""}


def prepare(c, p):
    if p.get("channel") not in ("larkx", "lark", "feishu"):
        return {"supported": False}
    try:
        _text(p)
        option = _option(c, p)
    except Exception as e:
        reason = str(e) if isinstance(e, RpcError) else "The owner sender is temporarily unavailable."
        return {"supported": True, "options": [{"option_key": "owner:unavailable", "identity": "user",
                "label": "Feishu — your account", "disabled": True, "chat_scope": "unknown",
                "unavailable_reason": reason}]}
    return {"supported": True, "options": [option], "canonical_target": option["resolved_target"]}


def send(c, p):
    if p.get("channel") not in ("larkx", "lark", "feishu"):
        return {"outcome": "refused", "reason": "Unsupported channel."}
    key = p.get("request_key")
    if not isinstance(key, str) or not key or len(key) > 1024:
        return {"outcome": "refused", "reason": "A stable request key is required."}
    try:
        text, mentions = _text(p)
        option = _option(c, p)
    except Exception as e:
        return {"outcome": "refused" if isinstance(e, RpcError) else "unavailable",
                "reason": str(e) if isinstance(e, RpcError) else "Could not verify the destination."}
    if p.get("option_key") != option["option_key"] or p.get("resolved_target") != option["resolved_target"]:
        return {"outcome": "refused", "reason": "The approved sender or destination changed; prepare again."}
    fingerprint = hashlib.sha256(json.dumps([option["option_key"], text, mentions], sort_keys=True).encode()).hexdigest()
    # This namespace is separate from tool/channel sends. The existing SQLite claim survives process restarts.
    key = "outbound:" + key
    claimed, previous = c.store.claim_send(key)
    if not claimed:
        if not previous:
            return {"outcome": "unknown", "reason": "Delivery is unresolved; do not resend."}
        saved = json.loads(previous)
        if saved["fingerprint"] != fingerprint:
            return {"outcome": "refused", "reason": "Request key was already used for another message."}
        return {"outcome": "already_delivered", "message_ref": saved["message_ref"]}
    try:
        message = c.backend.send(option["resolved_target"], text, None, mentions=mentions)
    except SendRejectedError as e:
        c._log("outbound send rejected: %s" % e)
        c.store.release_send(key)
        return {"outcome": "refused", "reason": "Feishu rejected the message (%s)." % e}
    except Exception as e:
        c._log("outbound send failed: %s" % type(e).__name__)
        message = None
    if not isinstance(message, str) or not message.strip():
        return {"outcome": "unknown", "reason": "Delivery could not be confirmed; do not resend."}
    c.store.finish_send(key, json.dumps({"fingerprint": fingerprint, "message_ref": message}))
    return {"outcome": "sent", "message_ref": message}
