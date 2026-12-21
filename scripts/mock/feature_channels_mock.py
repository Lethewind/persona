"""Feature channels on the default manager (docs/architecture/feature-channels.md, #35374).

MOCK_FEATURE_CHANNELS=1 (or =beta, =dev, the channel it starts on) makes the default manager name `feature_channels`
and answer its fields on GET /api/v1/assistant: the channel, each registered lab's stage and decision (a choice of the
owner's own wins, then a feature kept on its previous version, then the channel), and what each other channel would
change. PUT /api/v1/assistant takes `feature_channel`, `feature_overrides` and the Labs fields, each against its
expected value (409 configuration_conflict). The registry below is a made-up slice of spec/features.yaml.
POST /mock/feature_channels {"channel", "choices": {id: bool}, "kept": [ids], "stages": {id: stage}} sets the state for a
screenshot (a stage there stands in for a feature that moved on).
"""
import os

MODE = os.environ.get("MOCK_FEATURE_CHANNELS", "")
HELP = ("MOCK_FEATURE_CHANNELS=1|beta|dev  the default manager names feature_channels: its channel, each lab's stage "
        "and decision, PUT feature_channel / feature_overrides; POST /mock/feature_channels sets them (#35374)")

# (id, stage, where the owner's choice is kept: "labs" a ui_labs field (null until chosen), "setting" a boolean the
# view carries as the decision, "device" a browser's own), and whether turning it on makes model calls.
REGISTRY = (
    ("sidebar_keep_place", "beta", "labs", False), ("verify_drawer", "beta", "labs", False),
    ("todo_detail_layout", "beta", "labs", False), ("review_report", "beta", "labs", False),
    ("code_projects", "beta", "labs", False), ("focused_directions", "beta", "labs", False),
    ("task_detail_tabs", "beta", "labs", False), ("rpg_role_icons", "beta", "labs", False),
    ("main_context_menu", "beta", "labs", False),
    ("timeline_highlights", "beta", "setting", True), ("agents_highlights", "beta", "setting", False),
    ("collaboration_roles", "beta", "setting", True), ("workspace_checkpoint_rewind", "beta", "setting", False),
    ("worktree_build_cache", "beta", "setting", False), ("readable_work_rows", "beta", "setting", False),
    ("covered_by_task", "beta", "setting", False), ("intelligent_ui_v1", "beta", "setting", False),
    ("visual_answers_lane2b", "dev", "setting", False), ("terminal_webgl", "stable", "device", False),
    ("terminal_local_output", "beta", "device", False), ("graph_narrow", "beta", "device", False),
    ("kb_topic_tree", "beta", "device", False), ("side_workspace", "beta", "device", False),
    ("selection_menu", "beta", "device", False), ("session_insights", "beta", "device", False),
    ("terminal_native_vt", "beta", "device", False), ("meeting_echo_with_speaker", "beta", "device", False),
)
STAGES = {"stable": ("stable", "deprecated"), "beta": ("beta", "stable", "deprecated"), "dev": ("dev", "beta", "stable", "deprecated")}
STATE = {}


def seed():
    STATE.clear()
    STATE.update(channel=MODE if MODE in STAGES else "stable", choices={}, kept=set(), stages={})


def decide(channel):
    out = []
    for fid, stage, kept, cost in REGISTRY:
        stage = STATE["stages"].get(fid, stage)
        choice = STATE["choices"].get(fid) if kept != "device" else None
        if choice is not None:
            on, source = choice, "override"
        elif fid in STATE["kept"] and channel == "stable":
            on, source = False, "kept_previous"
        else:
            on, source = stage in STAGES[channel], "channel"
        out.append({"id": fid, "stage": stage, "effective": on, "source": source, "cost": "model" if cost else "none"})
    return out


def fields():
    now = decide(STATE["channel"])
    changes = {}
    for channel in STAGES:
        if channel != STATE["channel"]:
            then = decide(channel)
            changes[channel] = {"on": [b["id"] for a, b in zip(now, then) if b["effective"] and not a["effective"]],
                                "off": [b["id"] for a, b in zip(now, then) if a["effective"] and not b["effective"]]}
    out = {"feature_channel": STATE["channel"], "features": now, "feature_channel_changes": changes}
    for (fid, _, kept, _), d in zip(REGISTRY, now):
        if kept == "labs":
            out[fid] = STATE["choices"].get(fid)
        elif kept == "setting":
            out[fid] = d["effective"]
    return out


def wrap(hub):
    state = hub.assistant_state
    if getattr(state, "_feature_channels", False):
        return

    def assistant_state(space="", archived=False):
        out = state(space, archived)
        if not space:
            out.update(fields())
        return out

    assistant_state._feature_channels = True
    hub.assistant_state = assistant_state


def stored(fid):
    return STATE["choices"].get(fid)


def put(d, h, req):
    if h.headers.get("X-Persona-Manager") not in (None, "", d.hub.MANAGERS["default"]):
        return False
    body = req.json()
    owned = {fid for fid, _, kept, _ in REGISTRY if kept != "device"}
    labs = {k: v for k, v in body.items() if k in owned}
    ours = {"feature_channel", "expected_feature_channel", "feature_overrides", "expected_feature_overrides", "expected_ui_labs"}
    if not labs and not set(body) & ours or set(body) - ours - set(labs):
        return False  # the other fields as the hub's own PUT answers them
    expected = body.get("expected_feature_channel")
    if "feature_channel" in body and (body["feature_channel"] not in STAGES or expected not in (None, STATE["channel"])):
        return h.send_json({"code": "configuration_conflict" if body["feature_channel"] in STAGES else "unknown_feature_channel"},
                           409 if body["feature_channel"] in STAGES else 400)
    writes = dict(body.get("feature_overrides") or {}, **labs)
    if set(writes) - owned:
        return h.send_json({"code": "unknown_feature"}, 400)
    for fid, want in {**(body.get("expected_feature_overrides") or {}), **(body.get("expected_ui_labs") or {})}.items():
        if fid in writes and stored(fid) != want:
            return h.send_json({"code": "configuration_conflict"}, 409)
    if "feature_channel" in body:
        STATE["channel"] = body["feature_channel"]
    for fid, value in writes.items():
        STATE["kept"].discard(fid)
        if value is None:
            STATE["choices"].pop(fid, None)
        else:
            STATE["choices"][fid] = bool(value)
    return h.send_json(d.hub.assistant_state())


def set_state(h, req):
    body = req.json()
    if body.get("channel") in STAGES:
        STATE["channel"] = body["channel"]
    if isinstance(body.get("choices"), dict):
        STATE["choices"] = {k: bool(v) for k, v in body["choices"].items()}
    if isinstance(body.get("kept"), list):
        STATE["kept"] = set(body["kept"])
    if isinstance(body.get("stages"), dict):
        STATE["stages"] = {k: v for k, v in body["stages"].items() if v in STAGES["dev"]}
    return h.send_json(fields())


def register(d):
    d.help(HELP)
    if not MODE:
        return
    seed()
    wrap(d.hub)
    d.feature("feature_channels")
    d.route("PUT", r"/api/v1/assistant", lambda h, req: put(d, h, req))
    d.route("POST", r"/mock/feature_channels", set_state)
    d.on_reset(seed)
