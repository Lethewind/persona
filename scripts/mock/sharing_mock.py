"""First-use sharing fixture. Conversation creation and protocol-2 calls stay with the real mock handlers."""
import copy
import os
import threading
from datetime import datetime, timezone


HUB = "https://hub.example.test"
SITES = {
    "default": dict(ready=True, origin=HUB, default_origin=HUB, source="default", can_edit=True),
    "same": dict(ready=True, origin=HUB, default_origin=HUB, source="settings", can_edit=True),
    "public": dict(ready=True, origin="https://share.example.test", default_origin=HUB, source="settings", can_edit=True),
    "private": dict(ready=False, origin="", private_network=True, reason="private_network", can_edit=False),
}
LINKS = "/api/v1/assistant-shares"
REVIEWS = "/api/v1/review-shares"
SITE = "/api/v1/sharing/site"
START = "/api/v1/assistant/conversations"


def has_text(body, *keys):
    return all(isinstance(body.get(key), str) and body[key].strip() for key in keys)


def register(d):
    d.help("MOCK_SHARING=1  POST /mock/sharing {site: default|same|public|private}, {hold_start: true} or "
           "{release_start: true} to pause/resume conversation creation (30s limit)")
    if os.environ.get("MOCK_SHARING") != "1":
        return
    lock = threading.Lock()
    starts = threading.Condition(lock)
    start_gate = None
    generation = 0
    reads, writes = [], []
    shares, reviews = {}, {}
    link_id = review_id = 0
    site = SITES["default"]

    def release_start():
        nonlocal start_gate
        start_gate = None
        starts.notify_all()

    def reset():
        nonlocal site, link_id, review_id, generation
        with lock:
            generation += 1
            release_start()
            site = SITES["default"]
            link_id = review_id = 0
            for rows in (reads, writes, shares, reviews):
                rows.clear()

    def control(h, req):
        nonlocal site, start_gate
        try:
            body = req.json()
        except ValueError:
            return h.send_json({"error": "Invalid JSON"}, 400)
        action = None
        if req.method == "POST":
            if not isinstance(body, dict) or len(body) != 1:
                return h.send_json({"error": "Expected one sharing control"}, 400)
            action, value = next(iter(body.items()))
            if action == "site":
                if not isinstance(value, str) or value not in SITES:
                    return h.send_json({"error": "Unknown site"}, 400)
            elif action not in ("hold_start", "release_start") or value is not True:
                return h.send_json({"error": "Unknown sharing control"}, 400)
        with lock:
            if action == "site":
                site = SITES[value]
            elif action == "hold_start" and start_gate is None:
                start_gate = {"expired": False}
            elif action == "release_start":
                release_start()
            snapshot = copy.deepcopy(dict(reads=reads, writes=writes, site=site, hold_start=start_gate is not None))
        return h.send_json(snapshot)

    def read(h, req):
        with lock:
            reads.append(h.path)
            if req.path == SITE:
                result = site
            elif req.path == LINKS:
                result = {"shares": list(shares.values())}
            elif req.path == REVIEWS:
                result = {"reviews": list(reviews.values())}
            else:
                result = {"can_share": True, "snapshot_id": "snapshot-1", "snapshot_version": "v1",
                          "complete": True, "expires_at": "2099-01-01T00:00:00Z", "total_messages": 1,
                          "messages": [{"message_id": "m1", "role": "user", "text": "Plan a trip"}]}
            snapshot = copy.deepcopy(result)
        return h.send_json(snapshot)

    def mutate(req, body):
        nonlocal link_id, review_id
        if req.path == SITE:
            return {"error": "Sharing site is read-only"}, 405
        if not isinstance(body, dict):
            return {"error": "Expected a JSON object"}, 400
        if req.path == START:
            # Condition.wait_for drops the lock so the probe, release and reset can all run while we wait.
            gate, epoch = start_gate, generation
            if gate is not None and not starts.wait_for(lambda: start_gate is not gate, timeout=30):
                gate["expired"] = True
                release_start()
                return {"error": "Start gate timed out"}, 504
            if gate is not None and gate["expired"]:
                return {"error": "Start gate timed out"}, 504
            if epoch != generation:
                return {"error": "Start cancelled by reset"}, 409
            return None, 200  # Hand the original request to the Hub, never synthesize a receipt.
        now = datetime.now(timezone.utc).isoformat()
        if req.path == LINKS:
            if not site["ready"]:
                return {"code": "public_origin_unavailable"}, 409
            if (not has_text(body, "client_request_id", "machine", "session_id", "snapshot_id", "snapshot_version")
                    or not isinstance(body.get("selection"), dict) or not has_text(body["selection"], "mode")):
                return {"error": "Missing conversation share fields"}, 400
            link_id += 1
            token = "s" * 64 if link_id == 1 else str(link_id).rjust(64, "s")
            url = site["origin"] + "/share/" + token
            share = dict(share_id=f"link-{link_id}", status="active", revision=3, content_version=1, public_url=url,
                         selection={"mode": "all", "count": 1}, created_at=now, expires_at="2099-01-01T00:00:00Z")
            shares[share["share_id"]] = share
            return {"share": share, "public_url": url}, 200
        if req.path == REVIEWS:
            if not has_text(body, "title", "markdown") or body.get("confirmed") is not True:
                return {"error": "Missing review fields"}, 400
            review_id += 1
            review = dict(id=f"review-{review_id}", title=body["title"], status="active", created_at=now,
                          source_machine=body.get("source_machine"), source_session=body.get("source_session"))
            reviews[review["id"]] = review
            return {"review": review, "public_url": site["origin"] + f"/r/mock-review-{review_id}"}, 200
        key = req.match["id"]
        if req.path.startswith(LINKS + "/"):
            share = shares.get(key)
            if not share:
                return {"error": "Missing share"}, 404
            if type(body.get("expected_revision")) is not int:
                return {"error": "Missing revision"}, 400
            if body["expected_revision"] != share["revision"]:
                return {"code": "revision_conflict"}, 409
            if req.method == "DELETE":
                share.update(status="revoked", revision=share["revision"] + 1, public_url="")
                return share, 200
            if not all(isinstance(body.get(k), bool) for k in ("include_future", "show_tools")):
                return {"error": "Missing share options"}, 400
            share.update(revision=share["revision"] + 1, include_future=body["include_future"], show_tools=body["show_tools"])
            return {"share": share}, 200
        review = reviews.get(key)
        if not review:
            return {"error": "Missing review"}, 404
        if req.method == "DELETE":
            review.update(status="revoked", revoked_at=now)
        elif has_text(body, "title"):
            review.update(title=body["title"])
        else:
            return {"error": "Missing title"}, 400
        return {"review": review}, 200

    def write(h, req):
        try:
            body = req.json()
        except ValueError:
            body = None
        with lock:
            writes.append({"method": req.method, "path": h.path, "body": body})
            result, status = mutate(req, body)
            snapshot = copy.deepcopy(result)
        if snapshot is None:
            return False
        return h.send_json(snapshot, status)

    d.on_reset(reset)
    d.route(["GET", "POST"], "/mock/sharing", control)
    d.route("GET", LINKS + r"/conversations/[^/]+/[^/]+/share-catalog", read)
    for path in (SITE, LINKS, REVIEWS):
        d.route("GET", path, read)
    d.route(["POST", "PUT", "PATCH", "DELETE"], SITE, write)
    for path in (LINKS, REVIEWS, START):
        d.route("POST", path, write)
    d.route(["DELETE", "PATCH"], r"/api/v1/assistant-shares/(?P<id>[^/]+)", write)
    d.route(["DELETE", "PATCH"], r"/api/v1/review-shares/(?P<id>[^/]+)", write)
