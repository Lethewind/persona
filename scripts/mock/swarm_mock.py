"""A live read-only Swarm shared by the main Assistant conversation and its widget worker."""
import copy
import os
import threading


def register(d):
    d.help("MOCK_SWARM=1  Live Swarm Board for the main conversation and widget session; POST /mock/swarm/advance adds an update.")
    if os.environ.get("MOCK_SWARM") != "1":
        return

    hub = d.hub
    lock = threading.Lock()
    meta = {"swarm_id": "widget-review", "title": "Widget review", "backend": "antigravity"}
    members = [
        {"name": "Lead", "role": "coordinator", "state": "working", "machine_id": "server", "session_id": hub.ASK1},
        {"name": "Layout", "role": "worker", "state": "working", "machine_id": "macbook", "session_id": hub.WIDGET},
        {"name": "Checks", "role": "worker", "state": "waiting", "machine_id": "macbook", "session_id": hub.TESTS},
    ]
    for member in members:
        member.update(killed=False, last_read_seq=0, last_post_seq=0)
    summary = dict(present=True, active=True, swarm_id=meta["swarm_id"], title=meta["title"], worker_count=2,
                   working_count=1, waiting_count=1, stopped_count=0, member_count=3)
    plan = {"goal": {"title": "Check every screen"},
            "threads": [{"id": "layout", "title": "Widget layout", "tasks": ["Layout", "Checks"]}]}
    messages = []

    def reset():
        with lock:
            messages[:] = [{"seq": 1, "agent": "Lead", "text": "Review the widget"},
                           {"seq": 2, "agent": "Layout", "text": "Layout ready"}]
            for row in hub.SESSIONS:
                if row.get("session_id") == hub.WIDGET and row.get("machine_id") == "macbook":
                    row["swarm"] = copy.deepcopy(summary)

    def advance(h, req):
        with lock:
            if len(messages) == 2:
                messages.append({"seq": 3, "agent": "Checks", "text": "Checks complete"})
            latest = messages[-1]["seq"]
        h.send_json({"latest_seq": latest})

    def board(h, req):
        assistant = req.path.startswith("/api/v1/assistant/")
        mid, sid = ("server", hub.ASK1) if assistant else ("macbook", hub.WIDGET)
        if assistant and req.query.get("machine_id", [mid])[0] != mid:
            return h.send_json({"error": "unknown machine"}, 404)
        try:
            since = int(req.query.get("since_seq", [0])[0])
            limit = min(500, int(req.query.get("limit", [200])[0]))
            probe = req.query.get("summary", ["0"])[0]
            if min(since, limit) < 0 or probe not in ("0", "1", "false", "true"):
                raise ValueError
        except ValueError:
            return h.send_json({"error": "invalid swarm query"}, 400)
        with lock:
            result = dict(present=True, active=True, machine_id=mid, session_id=sid, swarm=meta, members=members,
                          messages=[], latest_seq=0, has_more=False, truncated=False)
            if probe not in ("1", "true"):
                rows = [row for row in messages if row["seq"] > since]
                page = rows[:limit] if since or not limit else rows[-limit:]
                result.update(plan=plan, messages=page, latest_seq=messages[-1]["seq"], has_more=len(rows) > limit)
            snapshot = copy.deepcopy(result)
        h.send_json(snapshot)

    reset()
    d.on_reset(reset)
    d.route("GET", f"/api/v1/assistant/conversations/{hub.ASK1}/swarm", board)
    d.route("GET", f"/api/v1/sessions/macbook/{hub.WIDGET}/swarm", board)
    d.route("POST", "/mock/swarm/advance", advance)
