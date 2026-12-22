"""Persona Messages for LarkAgentX. Only the host-provided Unix socket serves this API."""
import hashlib
import json
import mimetypes
import os
import re
import socketserver
import threading
import uuid
from http.server import BaseHTTPRequestHandler
from urllib.parse import parse_qs, quote, unquote, urlsplit

from . import docs, outbound
from .connector import ARCHIVE_MEDIA_MOST, _title, rfc3339

PREFIX = "/api/v1/messaging/larkx/"
LARK_PREFIX = "/api/v1/lark/"
EMOJI = {
    "THUMBSUP": "👍", "OK": "👌", "DONE": "✅", "HEART": "❤️", "SMILE": "😊", "LAUGH": "😄",
    "CLAP": "👏", "PARTY": "🎉", "SALUTE": "🫡", "FISTBUMP": "🤜🤛", "FACEPALM": "🤦", "SOB": "😭",
    "THINKING": "🤔", "GLANCE": "👀", "MUSCLE": "💪", "JIAYI": "➕1", "COFFEE": "☕", "ROSE": "🌹",
    "CAKE": "🎂", "FIRE": "🔥", "HUG": "🤗", "THANKS": "🙏", "WAVE": "👋", "SURPRISED": "😮",
}
MARKER = re.compile(r"\[表情:([a-zA-Z0-9_+-]{1,64})\]")


class Problem(Exception):
    def __init__(self, status=400, code="invalid_params"):
        self.status, self.code = status, code


def number(value):
    if not re.fullmatch(r"[0-9]{1,16}", value):
        raise Problem()
    return int(value)


def message(c, row, extra):
    text = row["text"]
    if extra.get("inline") and text.count("[表情]") == len(extra["inline"]):
        keys = iter(extra["inline"])
        text = re.sub(r"\[表情\]", lambda _: "[表情:%s]" % next(keys), text)
    plain = MARKER.sub(lambda m: EMOJI.get(m[1], "[%s]" % m[1]), text)
    parts, offset = [], 0
    for match in MARKER.finditer(text):
        if len(parts) >= 400:
            break
        if offset < match.start():
            parts.append({"kind": "text", "text": text[offset:match.start()]})
        parts.append({"kind": "emoji", "key": match[1], "text": EMOJI.get(match[1], "[%s]" % match[1])})
        offset = match.end()
    if offset < len(text):
        parts.append({"kind": "text", "text": text[offset:]})
    for i, media in enumerate(row["media"][:90]):
        if media.get("key") and media.get("kind") in ("image", "sticker"):
            parts.append({"kind": media["kind"], "media": "messages/%s/media/%d" % (quote(row["id"], safe=""), i)})
    system = row["type"] == "SYSTEM"
    result = {"id": row["id"], "position": str(max(0, row["position"])), "created_at": rfc3339(row["at"]),
              "sender": {"name": row["sender_name"][:200], "id": row["sender"], "kind": "system" if system else "user"},
              "text": plain, "parts": parts, "mine": row["mine"], "can_reply": not system, "can_react": not system}
    if extra.get("reactions"):
        result["reactions"] = [{"key": k, "count": n, "mine": k in extra.get("mine", [])}
                               for k, n in list(extra["reactions"].items())[:100]]
    parent = c._same_chat_message(row["chat"], row["parent"] or row["root"])
    if parent and parent["id"] != row["id"]:
        result["reply_to"] = {"id": parent["id"], "sender_name": parent["sender_name"][:200],
                              "summary": parent["text"].replace("\n", " ")[:200]}
    return result


def conversations(c, q):
    offset = number(q.get("cursor") or "0")
    limit = min(100, max(1, number(q.get("limit") or "50")))
    rows = c.store.chat_page(offset, limit + 1)
    out = {"account": "", "conversations": []}
    for chat in rows[:limit]:
        latest = c.store.messages(chat["id"], 0, 1)
        last = latest[0] if latest else {}
        out["conversations"].append({
            "id": chat["id"], "name": _title(chat)[:200], "kind": "direct" if chat["kind"] == "dm" else "group",
            "preview": (last.get("text") or "").replace("\n", " ")[:200], "preview_mine": bool(last.get("mine")),
            "updated_at": rfc3339(chat["last_at"]), "unread": max(0, int(chat.get("unread") or 0)),
            "muted": chat["mute"] == "muted"})
    if len(rows) > limit:
        out["next_cursor"] = str(offset + limit)
    return out


def timeline(c, chat, q):
    limit = min(50, max(1, number(q.get("limit") or "50")))
    newest = c.store.newest_position(chat)
    if newest <= 0:
        newest = int((c.backend.chat_info(chat) or {}).get("last_position") or 0)
    end = min(newest + 1, number(q["before"]) if q.get("before") else newest + 1)
    if q.get("around"):
        end = min(end, number(q["around"]) + limit // 2 + 1)
    first = max(1, end - limit)
    if q.get("after"):
        first = number(q["after"]) + 1
        end = min(end, first + limit)
    if first < end:
        with c._history_lock:
            c._history(chat, end, end - first)
    rows = [m for m in c.store.messages(chat, end, limit) if first <= m["position"] < end]
    meta = c._message_emotions(chat, [m["id"] for m in rows], True) if rows else {}
    out = {"account": "", "messages": [message(c, m, meta.get(m["id"], {})) for m in rows],
           "has_older": first > 1, "has_newer": end <= newest}
    if first > 1:
        out["older_cursor"] = str(first)
    if end <= newest:
        out["newer_cursor"] = str(end - 1)
    return out


def attachment(q, data):
    name, kind = q.get("name", ""), q.get("kind")
    if (kind not in ("image", "file") or not data or not name.strip() or len(name.encode()) > 255
            or name in (".", "..") or re.search(r"[/\\\x00-\x1f\x7f]", name)):
        raise Problem()
    mime = mimetypes.guess_type(name)[0] or "application/octet-stream"
    if kind == "image":
        found = outbound.image_type(data)
        if not found or len(data) > outbound.IMAGE_MOST:
            raise Problem()
        mime = found[0]
    return {"kind": kind, "name": name, "data": data, "size": len(data), "mime": mime}


def send(c, chat, params, data=None):
    client = params.get("client_id")
    if not isinstance(client, str) or not re.fullmatch(r"[a-z0-9_-]{1,100}", client):
        raise Problem()
    if params.get("expect_user") and params["expect_user"] != c._account_id:
        raise Problem(409, "account_changed")
    if any(params.get(k) for k in ("thread", "mode", "prepared", "mentions")):
        raise Problem(501, "unsupported")
    parent = params.get("reply_to") or None
    if parent:
        target = c._same_chat_message(chat, parent)
        if data is not None or not target or target["type"] == "SYSTEM" or target["id"] != parent:
            raise Problem()
    text = params.get("text")
    if data is None and (not isinstance(text, str) or not text.strip() or len(text) > 4000 or "\0" in text):
        raise Problem()
    item = attachment(params, data) if data is not None else None
    digest = hashlib.sha256(json.dumps([chat, params], sort_keys=True).encode() + (data or b"")).hexdigest()
    key = "messaging:" + client
    claimed, previous = c.store.claim_send(key)
    if not claimed:
        if not previous:
            raise Problem(409, "result_unknown")
        saved = json.loads(previous)
        if saved["digest"] != digest:
            raise Problem(409, "invalid_params")
        return {"message_id": saved["id"]}
    try:
        if item:
            mid = c.backend.send_media(chat, c.backend.upload(item), None)
        else:
            mid = c.backend.send(chat, text, parent, reply_in_thread=False, plain_reply_to=parent)
    except Exception:
        raise Problem(502, "result_unknown") from None
    if not mid:
        raise Problem(502, "result_unknown")
    c.store.finish_send(key, json.dumps({"digest": digest, "id": str(mid)}))
    c._dirty.set()
    return {"message_id": str(mid)}


def dispatch(c, method, path, q, body):
    if method == "GET" and path == "status":
        return {"configured": True, "connected": c._link_up, "signed_in": c._signed_in}
    if not c._signed_in or not c._account_id:
        raise Problem(401, "not_signed_in")
    if q.get("account") or c.store.get_meta("messaging_owner") != c._account_id:
        raise Problem(409, "account_changed")
    if method == "GET":
        if path == "me":
            return {"account": "", "user_id": c._account_id}
        if path == "conversations":
            return conversations(c, q)
        if path == "reactions/quick":
            return {"keys": list(EMOJI)[:6]}
        if path == "emojis":
            return {"emojis": {k: {"label": v} for k, v in EMOJI.items()},
                    "groups": [{"title": "常用表情", "keys": list(EMOJI)}]}
        if path == "documents":
            raw_url = q.get("url") or ""
            if not raw_url:
                raise Problem(400, "invalid_params")
            return docs.to_messaging_document(c.read_document(raw_url))
        match = re.fullmatch(r"media/doc/([^/]+)", path)
        if match:
            token = match.group(1)
            return c.download_doc_image(token, q.get("document") or "", q.get("block") or "",
                                        q.get("origin") or "", kind=q.get("kind") or "docx")
    match = re.fullmatch(r"conversations/([^/]+)/(messages|attachments)", path)
    if match:
        chat, op = match.groups()
        if not c.store.chat(chat):
            raise Problem(404, "not_found")
        if method == "GET" and op == "messages":
            return timeline(c, chat, q)
        if method == "POST":
            verify_destination(c, chat)
            return send(c, chat, q, body) if op == "attachments" else send(c, chat, payload(body))
    match = re.fullmatch(r"messages/([^/]+)(?:/(reactions|media/([0-9]+)))?", path)
    if match:
        mid, op, index = match.groups()
        row = c.store.message(mid)
        if not row:
            raise Problem(404, "not_found")
        if method == "GET" and not op:
            meta = c._message_emotions(row["chat"], [mid], True)
            return {"account": "", "message": message(c, row, meta.get(mid, {}))}
        if method == "GET" and index is not None:
            i = number(index)
            if i >= len(row["media"]) or not row["media"][i].get("key"):
                raise Problem(404, "not_found")
            mime, data = c.backend.download(mid, row["chat"], row["media"][i]["key"], ARCHIVE_MEDIA_MOST)
            if not outbound.image_type(data):
                raise Problem(415, "unsupported")
            return outbound.image_type(data)[0], data
        if method == "POST" and op == "reactions":
            change = payload(body)
            if type(change.get("remove", False)) is not bool or not isinstance(change.get("key"), str):
                raise Problem()
            verify_destination(c, row["chat"])
            args = {"chat": row["chat"], "message_id": mid, "key": change["key"], "active": not change.get("remove")}
            c._reaction_target(args)
            try:
                c.actions_do({"name": "larkx_react", "args": args, "request_id": "messaging-" + uuid.uuid4().hex})
            except Exception:
                raise Problem(502, "result_unknown") from None
            c._dirty.set()
            return {}
    raise Problem(501, "unsupported")


def verify_destination(c, chat):
    if (c.backend.outbound_chat(chat) or {}).get("scope") not in ("group", "owner_dm"):
        raise Problem(403, "unsupported")


def payload(raw):
    data = json.loads(raw)
    if not isinstance(data, dict):
        raise Problem()
    return data


def dispatch_lark_api(c, method, path, q):
    """Serve read-only /api/v1/lark/raw/documents/* routes for Persona's native Feishu document reader (`lark_docs`)."""
    if method != "GET":
        raise docs.DocError(404, "not_found", "route not found")
    if not c._signed_in or not c._account_id:
        raise docs.DocError(401, "AUTH_NOT_SIGNED_IN", "Feishu is not signed in")
    if path == "raw/documents/read":
        raw_url = q.get("url") or ""
        fmt = (q.get("format") or "json").strip().lower()
        if fmt not in ("json", "markdown"):
            raise docs.DocError(400, "DOCUMENT_INVALID_URL", "format must be json or markdown")
        raw_doc = c.read_document(raw_url)
        if fmt == "markdown":
            auth = raw_doc.get("authority")
            if isinstance(auth, dict) and auth.get("export") is False:
                raise docs.DocError(403, "DOCUMENT_EXPORT_FORBIDDEN", "document export is restricted")
            pm = docs.to_prosemirror_doc(raw_doc)
            out = {
                "type": pm["type"],
                "token": pm["token"],
                "title": pm["title"],
                "url": pm["url"],
                "markdown": docs.to_markdown(raw_doc, include_title=True, include_image_urls=True),
                "partial": pm["partial"],
            }
            if "authority" in pm:
                out["authority"] = pm["authority"]
            return out
        return docs.to_prosemirror_doc(raw_doc)
    if path == "raw/documents/reader/info":
        raw_doc = c.read_document(q.get("url") or "")
        out = {}
        if raw_doc.get("owner_name"):
            out["owner"] = {"name": raw_doc["owner_name"]}
        return out
    match = re.fullmatch(r"raw/documents/media/([^/]+)", path)
    if match:
        token = match.group(1)
        return c.download_doc_image(token, q.get("document") or "", q.get("block") or "",
                                    q.get("origin") or "", kind=q.get("kind") or "docx")
    raise docs.DocError(404, "not_found", "route not found")


def _messaging_doc_problem(err):
    mapping = {
        "DOCUMENT_INVALID_URL": "invalid_params",
        "DOCUMENT_FORMAT_UNSUPPORTED": "unsupported",
        "DOCUMENT_FORBIDDEN": "permission_denied",
        "DOCUMENT_NOT_FOUND": "not_found",
        "AUTH_SESSION_EXPIRED": "not_signed_in",
        "DOCUMENT_IMAGE_UNAVAILABLE": "unavailable",
        "DOCUMENT_IMAGE_TOO_LARGE": "invalid_params",
    }
    return Problem(err.status, mapping.get(err.code, "unavailable"))


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass  # Request paths contain message ids and file names.

    def do_GET(self):
        lark_api = False
        try:
            if self.path == "/health" and self.command == "GET":
                return self.respond(200, "text/plain", b"ok")
            url = urlsplit(self.path)
            if url.path.startswith(PREFIX):
                path = unquote(url.path[len(PREFIX):])
            elif url.path.startswith(LARK_PREFIX):
                lark_api = True
                path = unquote(url.path[len(LARK_PREFIX):])
            else:
                raise Problem(404, "not_found")
            q = {k: v[-1] for k, v in parse_qs(url.query, max_num_fields=24).items()}
            c = self.server.plugin.connector
            if not c:
                if lark_api:
                    raise docs.DocError(503, "AUTH_NOT_SIGNED_IN", "Feishu is not signed in")
                raise Problem(503, "not_signed_in")
            body = b""
            if self.command == "POST":
                if lark_api:
                    raise docs.DocError(404, "not_found", "route not found")
                if (self.headers.get("X-Persona-Role") != "full" or not self.headers.get("X-Persona-Device")
                        or self.headers.get("X-Persona-Extension")):
                    raise Problem(403, "permission_denied")
                size = number(self.headers.get("Content-Length", "0"))
                if self.headers.get("Transfer-Encoding") or size > (outbound.FILE_MOST if path.endswith("/attachments") else 65536):
                    raise Problem(413, "invalid_params")
                body = self.rfile.read(size)
                if len(body) != size:
                    raise Problem()
            with c._session_lock:
                if lark_api:
                    result = dispatch_lark_api(c, self.command, path, q)
                else:
                    try:
                        result = dispatch(c, self.command, path, q, body)
                    except docs.DocError as e:
                        raise _messaging_doc_problem(e) from None
            if isinstance(result, tuple):
                return self.respond(200, *result)
            status, data = 200, result
        except docs.DocError as e:
            status, data = e.status, {"error": {"code": e.code, "message": e.message}}
        except Problem as e:
            status, data = e.status, {"code": e.code}
        except (TypeError, ValueError):
            status, data = 400, ({"error": {"code": "DOCUMENT_INVALID_URL", "message": "invalid parameters"}}
                                 if lark_api else {"code": "invalid_params"})
        except Exception:
            status, data = 502, ({"error": {"code": "DOCUMENT_UPSTREAM_ERROR", "message": "unavailable"}}
                                 if lark_api else {"code": "unavailable"})
        self.respond(status, "application/json", json.dumps(data).encode())

    do_POST = do_GET

    def respond(self, status, mime, data):
        self.send_response(status)
        self.send_header("Content-Type", mime)
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(data)


class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True

    def get_request(self):
        sock, addr = super().get_request()
        sock.settimeout(30)
        return sock, ("local", 0)


def start(plugin, path):
    server = Server(path, Handler)
    os.chmod(path, 0o600)
    server.plugin = plugin
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server
