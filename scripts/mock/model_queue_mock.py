"""A model picked while an Agent works waits for its turn (#38181, #38280; docs/protocol/protocol.md "Queuing a model
change"). MOCK_MODEL_QUEUE=1 adds an Antigravity Agent on the server that is working, on the agy launcher whose models
are thinking-effort variants (Gemini 4 Neon Low / High / XHigh), with capabilities.model_queue.
POST …/modes on it with a model, with or without queue, keeps the pick as its pending_model and answers
{"queued": true}. Picking the model it runs, or {"cancel_queued_model": true}, drops the pick ({"cancelled": true}), or
answers {"applied": true} when none waits. MOCK_MODEL_QUEUE=pending starts it with Gemini 4 Neon (XHigh) waiting;
MOCK_MODEL_QUEUE=failed with that pick failed (pending_model.error).
GET /mock/model-queue-rest: the turn is over; the pick applies (its model changes, pending_model goes) and the Agent rests.
"""
import os

MODE = os.environ.get("MOCK_MODEL_QUEUE", "")
SESSION = "a6700000-1111-4000-8000-0000000000e1"
MACHINE = "server"
RUNNING = "gemini-4-neon-high"
WAITING = "gemini-4-neon-xhigh"
HELP = (
    "MOCK_MODEL_QUEUE=1|pending|failed  An Antigravity Agent that works and takes a model picked meanwhile for after its "
    "turn (capabilities.model_queue, pending_model; =pending starts with a pick waiting, =failed with one failed) (#38181)",
    "GET /mock/model-queue-rest  that Agent's turn is over: the waiting pick applies and it rests",
)
# each effort variant is a row of its own, listing its model's levels weakest first, as the node lists them
LEVELS = ["low", "high", "xhigh"]
CATALOG = {"agent": "agy", "models": [
    {"id": "gemini-4-neon-low", "name": "Gemini 4 Neon (Low)", "efforts": LEVELS, "default_effort": "low"},
    {"id": RUNNING, "name": "Gemini 4 Neon (High)", "efforts": LEVELS, "default_effort": "high", "default": True},
    {"id": WAITING, "name": "Gemini 4 Neon (XHigh)", "efforts": LEVELS, "default_effort": "xhigh"},
    {"id": "claude-sonnet-5-5", "name": "Claude Sonnet 5.5"},
]}


def _pending():
    if MODE == "pending":
        return {"model": WAITING, "at": "2026-12-22T03:00:00Z"}
    if MODE == "failed":
        return {"model": WAITING, "at": "2026-12-22T03:00:00Z", "error": "the model is not offered on this account"}
    return None


def _session(hub):
    s = hub.sess(MACHINE, SESSION, "整理发布说明", "/home/me/code/release-notes", "working", "working", "", 0, "", 0, 1,
                 "正在读这一周合并的改动…", agent="agy", agent_label="Antigravity",
                 capabilities={"read": True, "send": True, "interrupt": True, "approve": True, "terminal": False,
                               "attach": False, "modes": True, "model": True, "model_queue": True},
                 **{**hub.NO_SPACE, "launcher": "agy"})  # NO_SPACE names no launcher
    s.update(model=RUNNING, source_kind="runtime", source_instance_id="agy")
    if _pending():
        s["pending_model"] = _pending()
    return s


def register(d):
    d.help(*HELP)
    if not MODE:
        return
    hub = d.hub
    hub.LAUNCHER_MODELS["agy"] = CATALOG
    hub.SESSIONS.append(_session(hub))

    def stored():
        return next((s for s in hub.SESSIONS if s["session_id"] == SESSION), None)

    def modes(h, req):
        s = stored()
        if not s or req.match["sid"] != SESSION:
            return False
        body = req.json() or {}
        waiting = s.get("pending_model")
        if body.get("cancel_queued_model"):
            s.pop("pending_model", None)
            hub.push_machine(MACHINE)
            return h.send_json({"ok": True, "cancelled": True} if waiting else {"ok": True, "applied": True})
        model = body.get("model")
        if not model or s.get("state") != "working":
            return False  # at rest, or no model: as the built-in route
        if model == s.get("model"):
            s.pop("pending_model", None)
            hub.push_machine(MACHINE)
            return h.send_json({"ok": True, "cancelled": True} if waiting else {"ok": True})
        s["pending_model"] = {"model": model, **({"effort": body["effort"]} if body.get("effort") else {}), "at": hub.ago()}
        hub.MODES_LOG.append({"session_id": SESSION, "model": model, "queue": bool(body.get("queue"))})
        hub.push_machine(MACHINE)
        return h.send_json({"ok": True, "queued": True})

    def rest(h, req):
        s = stored()
        waiting = s.pop("pending_model", None) if s else None
        if s:
            if waiting and not waiting.get("error"):
                s["model"] = waiting["model"]
            s.update(status="idle", state="idle", last_text="发布说明整理好了。")
            hub.push_machine(MACHINE)
        h.send_json({"ok": True, "applied": bool(waiting and not waiting.get("error"))})

    def reset():
        s = stored()
        if s:
            s.clear()
            s.update(_session(hub))

    d.route("POST", r"/api/v1/sessions/(?P<mid>[^/]+)/(?P<sid>[^/]+)/modes", modes)
    d.route("GET", "/mock/model-queue-rest", rest)
    d.on_reset(reset)
