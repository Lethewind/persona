"""Opt-in rule replacement and live attendance for recordings made by either online meeting mock.

GET /mock/meeting-actions lists writes including refusals. ?rules=unknown simulates a newer peer;
?rules=refuse or ?attendance=refuse rejects writes until switched back to ok or /mock/reset.
"""
import os
import threading
from urllib.parse import parse_qsl, urlencode, urlsplit


def register(d):
    d.help("MOCK_MEETING_ACTIONS=1  Auto-join rules and live bot roles for MOCK_MEETINGS / MOCK_LARK_MEETING_JOIN")
    if os.environ.get("MOCK_MEETING_ACTIONS") != "1":
        return
    import meetings_mock as meetings

    hub = d.hub
    lock = threading.Lock()
    requests, mode, rules = [], {}, {}
    touched = set()
    kinds = ("organizer", "title", "accepted")

    def reset():
        with lock:
            recordings = touched.copy()
            touched.clear()
            requests.clear()
            mode.update(rules="ok", attendance="ok")
            rules.clear()
            rules.update(provider="feishu", rules=[{"kind": k, "on": False} for k in kinds],
                         exclude_keywords=[], include_private=False, include_unanswered=False)
        # The join domains remove the recordings; discard only the rooms we touched.
        if recordings:
            with hub.MEETING_LOCK, hub.MEETING_EVENT_LOCK:
                for rid in recordings:
                    hub.MEETING_CONV.pop(rid, None)
                    hub.MEETING_LIVE.pop(rid, None)
                    hub.MEETING_EVENTS.pop(rid, None)  # Pending flush timers will find no event.

    def control(h, req):
        with lock:
            for key in mode:
                if key in req.query:
                    mode[key] = req.query[key][-1]
            h.send_json({"requests": requests, "mode": mode})

    def redact(key, value):
        if any(part in key.lower() for part in ("password", "passcode", "token", "secret", "authorization", "api_key")):
            return "[redacted]"
        return value

    def observe(h, req):
        body = meetings.body_of(req)
        if body:
            body = {key: redact(key, value) for key, value in body.items()}
        # req.query drops blank values and groups duplicates. Keep every pair in wire order.
        query = parse_qsl(urlsplit(h.path).query, keep_blank_values=True)
        path = req.path
        if query:
            path += "?" + urlencode([(key, redact(key, value)) for key, value in query])
        with lock:
            requests.append({"method": req.method, "path": path, "body": body})
        return False  # The booking and join domains still own their writes.

    def valid_words(words):
        return isinstance(words, list) and len(words) <= 20 and all(
            isinstance(w, str) and w.strip() and len(w) <= 40 for w in words)

    def rule_sets(h, req):
        cal, _ = meetings.calendar_state()
        if hub.is_read_only(h) or cal == "forbidden":
            return meetings.refuse(h, "forbidden")
        if cal == "off":
            return meetings.refuse(h, "meetings_off")
        with lock:
            if req.method == "GET":
                extra = [{"kind": "future", "on": True}] if mode["rules"] == "unknown" else []
                return h.send_json({"sets": [dict(rules, rules=rules["rules"] + extra)]})
            body = meetings.body_of(req) or {}
            if (mode["rules"] != "ok" or body.get("provider") != "feishu" or not isinstance(body.get("rules"), list)
                    or not isinstance(body.get("include_private", False), bool)
                    or not isinstance(body.get("include_unanswered", False), bool)
                    or not valid_words(body.get("exclude_keywords", []))):
                return meetings.refuse(h, "invalid_request")
            entries = {}
            for entry in body["rules"]:
                kind = entry.get("kind") if isinstance(entry, dict) else None
                if (kind not in kinds or kind in entries or not isinstance(entry.get("on", False), bool)
                        or not valid_words(entry.get("keywords", []))
                        or (kind == "title" and entry.get("on") and not entry.get("keywords"))):
                    return meetings.refuse(h, "invalid_request")
                entries[kind] = entry
            rules.update(rules=[entries.get(k, {"kind": k, "on": False}) for k in kinds],
                         exclude_keywords=body.get("exclude_keywords", []), include_private=body.get("include_private", False),
                         include_unanswered=body.get("include_unanswered", False))
            h.send_json(rules)

    def room(h, req):
        rid = req.match["id"]
        if not hub.meeting_conversation_on():
            return False
        with hub.RECORDINGS_LOCK:
            rec = hub.RECORDINGS.get(rid, {})
            if rec.get("device") != "lark":
                return False
            ended = rec.get("complete") or rec.get("ended_at")
        if hub.is_read_only(h) or (req.method == "PUT" and hub.MEETING_MODE["kb_read_only"]):
            return meetings.refuse(h, "forbidden")
        with lock:
            touched.add(rid)
            refused = mode["attendance"] == "refuse"
        if req.method == "PUT":
            observe(h, req)
            if ended or refused:
                return h.send_json({"error": "Meeting role locked"}, 409)
            role = (meetings.body_of(req) or {}).get("attendance")
            if role not in ("listener", "participant"):
                return h.send_json({"error": "Invalid role"}, 400)
            with hub.MEETING_LOCK:
                hub.meeting_live(rid)["role"] = role
                hub.meeting_put(rid, {"kind": "meeting", "room": {"attendance": role}})
            return h.send_json({"attendance": role, "can_speak": True})
        if ended:
            return False
        # Both join fixtures upload without a role. Use the Hub's room, revisions and live projection.
        with hub.MEETING_LOCK:
            live = hub.meeting_live(rid)
            if hub.room_of(rid) is None:
                live["role"] = "listener"
                hub.meeting_put(rid, {"kind": "meeting", "room": {"attendance": "listener"}})
        parts = req.query.get("parts", [""])[0]
        if parts and "room" not in (p.strip() for p in parts.split(",")):
            return False
        plain = h.send_json

        def send(obj, status=200):
            if status == 200:
                obj = dict(obj, attendance=live["role"], can_speak=True)
            return plain(obj, status)

        h.send_json = send
        try:
            return hub.meeting_route(h, "GET", req.path, rid)
        finally:
            h.send_json = plain

    reset()
    d.on_reset(reset)
    d.route("GET", "/mock/meeting-actions", control)
    d.route(["POST", "DELETE", "PUT"], r"/api/v1/meetings/(?:bookings(?:/[^/]+(?:/skip)?)?|(?:lark/)?join|joins/[^/]+|rules)", observe)
    if os.environ.get("MOCK_MEETINGS"):
        d.route(["GET", "PUT"], "/api/v1/meetings/rules", rule_sets)
    recording = r"/api/v1/recordings/(?P<id>[^/]+)"
    d.route("GET", recording + "/live", room)
    d.route("PUT", recording + "/attendance", room)
