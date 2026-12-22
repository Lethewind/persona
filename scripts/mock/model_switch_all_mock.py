"""Switch all models and direction lead pins mock domain (MOCK_SWITCH_ALL=1, #31884).

Keeps MOCK_SWITCH_ALL out of scripts/mock/mock_hub.py (switch freeze, #12737). When off, mock_hub.py answers
unchanged. When enabled, /api/v1/model-config advertises switch_all + overrides_revision and this domain serves
/switch-sources, /switch-all, /overrides/restore, /direction-pins, /conversation-picks, /assistant/segments,
and /mock/switch_all?reset=1.
"""
import copy
import os
from urllib.parse import unquote

HELP = (
    "MOCK_SWITCH_ALL=1  Switch all models & direction pins (#31884): advertises switch_all on /api/v1/model-config, "
    "serves /switch-sources, /switch-all, /overrides/restore, /direction-pins, /conversation-picks, "
    "/assistant/segments, and GET /mock/switch_all?reset=1"
)

ENABLED = bool(os.environ.get("MOCK_SWITCH_ALL"))


def sources_payload():
    return {
        "balanced": True,
        "background_opt_in": True,
        "sources": [
            {
                "provider": "launcher.claude",
                "name": "Claude Code",
                "group": "launcher",
                "agent": "claude",
                "machines": ["server"],
                "health": "ok",
                "quota_left_percent": 78,
                "default_model": "claude-opus-5-5",
                "models": [
                    {"id": "claude-opus-5-5", "name": "Opus 5.5", "efforts": ["low", "medium", "high"], "default_effort": "high"},
                    {"id": "claude-sonnet-5-5", "name": "Sonnet 5.5", "efforts": ["low", "medium", "high"], "default_effort": "medium"},
                ],
            },
            {
                "provider": "launcher.codex",
                "name": "Codex",
                "group": "launcher",
                "agent": "codex",
                "machines": ["server"],
                "health": "limited",
                "health_note": "5h window at 18%",
                "quota_left_percent": 18,
                "default_model": "gpt-5.5-codex",
                "models": [
                    {"id": "gpt-5.5-codex", "name": "GPT-5.5 Codex", "efforts": ["low", "medium", "high"], "default_effort": "medium"},
                ],
            },
            {
                "provider": "launcher.managed-fast",
                "name": "Managed Fast",
                "group": "managed",
                "agent": "claude",
                "machines": ["server"],
                "health": "ok",
                "quota_left_percent": 92,
                "default_model": "claude-haiku-5-5",
                "models": [
                    {"id": "claude-haiku-5-5", "name": "Haiku 5.5", "efforts": ["low", "medium"], "default_effort": "low"},
                ],
            },
            {
                "provider": "api.direct",
                "name": "Direct API",
                "group": "api",
                "health": "down",
                "health_note": "Connection offline",
                "models": [],
            },
        ],
    }


def register(d):
    d.help(HELP)
    if not ENABLED:
        return

    hub = d.hub
    state = {}
    initial_assistant = copy.deepcopy(hub.MODEL_BINDINGS.get("assistant"))

    def reset():
        with hub.MODEL_CONFIG_LOCK:
            if initial_assistant is None:
                hub.MODEL_BINDINGS.pop("assistant", None)
            else:
                hub.MODEL_BINDINGS["assistant"] = copy.deepcopy(initial_assistant)
        if hub.MODEL_PICK_MODE:
            hub.model_pick_reset()
            hub.MODEL_PICK_LOG.clear()
        state.clear()
        state.update({
            "revision": "rev-1",
            "applied_count": 0,
            "undo_receipt": None,
            "expire_undo": False,
            "conflict_undo": False,
            "across": False,
            "segments": os.environ.get("MOCK_SWITCH_ALL_SEGMENTS", "1") != "0",
            "pins": {
                "dir-lead-alpha": {
                    "direction_id": "dir-lead-alpha",
                    "provider": "launcher.claude",
                    "model": "claude-opus-5-5",
                    "effort": "high",
                    "updated_at": hub.ago(hours=2),
                }
            },
            "leads": [
                {"direction_id": "dir-lead-alpha", "title": "Release readiness", "pinned": True},
                {"direction_id": "dir-lead-beta", "title": "Customer onboarding", "pinned": False},
            ],
            "requests": [],
        })

    reset()
    d.on_reset(reset)

    prev_catalog = hub.listed_model_configuration

    def listed_model_configuration(lang="zh-Hans"):
        catalog = prev_catalog(lang)
        catalog["inheritance"] = {
            "layout_version": 1, "overrides_revision": state["revision"],
            "switch_all": True, "override_writes": True,
            "counts": {"total": 1, "by_root": {"assistant": 1, "agent.new": 0, "kb": 0}, "plugins": 0},
        }
        catalog.update(catalog["inheritance"])  # Keep the original flat fixture for older clients.
        return catalog

    hub.listed_model_configuration = listed_model_configuration

    prev_assistant_state = hub.assistant_state

    def assistant_state(space="", archived=False):
        out = prev_assistant_state(space, archived)
        out["follow_defaults_across_agents"] = state["across"]
        return out

    hub.assistant_state = assistant_state

    def mock_control(h, req):
        if req.query.get("reset") == ["1"]:
            reset()
        if req.query.get("advance_revision") == ["1"]:
            state["revision"] += "-external"
        if req.query.get("next_pick") in (["404"], ["409"]):
            state["next_pick"] = int(req.query["next_pick"][0])
        if "segments" in req.query:
            state["segments"] = req.query["segments"][0] != "0"
        if "expire_undo" in req.query:
            state["expire_undo"] = req.query["expire_undo"][0] == "1"
        if "conflict_undo" in req.query:
            state["conflict_undo"] = req.query["conflict_undo"][0] == "1"
        return h.send_json({
            "revision": state["revision"],
            "requests": state["requests"],
            "across": state["across"],
            "segments": state["segments"],
        })

    def observe_purpose(_h, req):
        # Leave validation, revision checks and null resets to the normal PATCH handler.
        state["requests"].append({"route": "PATCH purposes/assistant", "body": req.json()})
        return False

    def model_pick(h, req):
        status = state.pop("next_pick", None)
        if not status:
            return False
        state["requests"].append({"route": "PUT model", "body": req.json(), "status": status})
        # Identical fields: only a 409 with no delivery can offer a handoff.
        return h.send_json({"error": "Switch required", "reason": "explicit_switch_required", "delivered": "none"}, status)

    def put_assistant(h, req):
        body = req.json()
        if "follow_defaults_across_agents" in body and isinstance(body["follow_defaults_across_agents"], bool):
            state["across"] = body["follow_defaults_across_agents"]
            state["requests"].append({
                "route": "PUT /assistant",
                "follow_defaults_across_agents": body["follow_defaults_across_agents"],
            })
            return h.send_json(hub.assistant_state())
        return False

    def get_direction_pins(h, _req):
        pins = list(state["pins"].values())
        leads = [dict(lead, pinned=lead["direction_id"] in state["pins"]) for lead in state["leads"]]
        return h.send_json({"pins": pins, "leads": leads})

    def put_direction_pin(h, req):
        direction = unquote(req.match["direction"])
        body = req.json()
        pin = {"direction_id": direction, "provider": body.get("provider", ""), "updated_at": hub.ago()}
        if body.get("model"):
            pin["model"] = body["model"]
        if body.get("effort"):
            pin["effort"] = body["effort"]
        state["pins"][direction] = pin
        state["requests"].append({"route": "PUT direction-pin", "direction": direction, "body": body})
        return h.send_json(pin)

    def delete_direction_pin(h, req):
        direction = unquote(req.match["direction"])
        removed = state["pins"].pop(direction, None) is not None
        state["requests"].append({"route": "DELETE direction-pin", "direction": direction})
        return h.send_json({"removed": removed})

    def get_conversation_picks(h, _req):
        return h.send_json({
            "conversations": [
                {
                    "session_id": "conv-pinned-1",
                    "machine_id": "server",
                    "title": "Design review",
                    "current": {"provider": "launcher.claude", "provider_name": "Claude Code", "model": "claude-opus-5-5"},
                    "role": "other",
                    "source": "app",
                    "picked_at": hub.ago(minutes=12),
                    "pinned": True,
                },
                {
                    "session_id": "conv-main-1",
                    "machine_id": "server",
                    "title": "Main conversation",
                    "current": {"provider": "launcher.claude", "provider_name": "Claude Code", "model": "claude-sonnet-5-5"},
                    "role": "main",
                    "source": "app",
                    "picked_at": hub.ago(minutes=25),
                    "launcher_change": True,
                    "pinned": False,
                },
            ],
            "routines": [],
        })

    def post_switch_all(h, req):
        body = req.json()
        state["requests"].append({"route": "POST switch-all", "body": body})
        if body.get("expected_revision") != state["revision"]:
            return h.send_json({"error": "revision conflict"}, 409)
        dry = bool(body.get("dry_run"))
        sources_req = body.get("sources") or []
        is_balanced = len(sources_req) >= 2
        all_sources = sources_payload()["sources"]
        target_provider = (sources_req[0]["provider"] if is_balanced else body.get("provider")) or "launcher.codex"
        target_model = (sources_req[0].get("model") if is_balanced else body.get("model")) or "gpt-5.5-codex"
        target_name = next((s["name"] for s in all_sources if s["provider"] == target_provider), target_provider)
        after_binding = {"provider": target_provider, "provider_name": target_name, "model": target_model}
        if body.get("effort"):
            after_binding["effort"] = body["effort"]
        changes = [
            {
                "kind": "default",
                "id": "assistant",
                "name": "Conversation defaults",
                "before": {"provider": "launcher.claude", "provider_name": "Claude Code", "model": "claude-opus-5-5"},
                "after": after_binding,
            },
            {
                "kind": "default",
                "id": "agent.new",
                "name": "Agents",
                "before": {"provider": "launcher.claude", "provider_name": "Claude Code", "model": "claude-opus-5-5"},
                "after": after_binding,
            },
        ]
        if is_balanced:
            candidates = []
            for item in sources_req:
                sn = next((s["name"] for s in all_sources if s["provider"] == item["provider"]), item["provider"])
                candidates.append({"provider": item["provider"], "provider_name": sn, "model": item.get("model")})
            changes.append({
                "kind": "preset",
                "id": "balanced-default",
                "name": "Balanced preset",
                "before": {"provider": "launcher.claude", "provider_name": "Claude Code", "model": "claude-opus-5-5"},
                "after": after_binding,
                "after_candidates": candidates,
                "balanced": True,
            })
        elif body.get("include_tiers"):
            changes.append({
                "kind": "preset",
                "id": "fast-tier",
                "name": "Fast tier",
                "before": {"provider": "launcher.claude", "provider_name": "Claude Code", "model": "claude-sonnet-5-5"},
                "after": after_binding,
                "balanced": False,
            })
        skipped = [
            {"kind": "override", "id": "kb", "name": "Information processing", "code": "already_matches", "reason": "Already matches"},
        ]
        for dir_id in state["pins"]:
            title = next((l["title"] for l in state["leads"] if l["direction_id"] == dir_id), dir_id)
            skipped.append({"kind": "conversation", "id": dir_id, "name": title, "code": "pinned_direction", "reason": "Pinned direction"})
        conversations = []
        if body.get("follow_defaults"):
            skipped.append({"kind": "conversation", "id": "conv-pinned-1", "name": "Design review", "code": "pinned_conversation", "reason": "Pinned conversation"})
            conversations.append({
                "session_id": "conv-main-1",
                "machine_id": "server",
                "title": "Main conversation",
                "current": {"provider": "launcher.claude", "provider_name": "Claude Code", "model": "claude-sonnet-5-5"},
                "role": "main",
                "source": "app",
                "picked_at": hub.ago(minutes=25),
                "launcher_change": target_provider == "launcher.managed-fast",
                "other_engine": target_provider == "launcher.codex",
                "pinned": False,
            })
        next_rev = state["revision"]
        receipt = None
        if not dry:
            state["applied_count"] += 1
            next_rev = "rev-%d" % (state["applied_count"] + 1)
            state["revision"] = next_rev
            receipt = "mock-undo-receipt-%d" % state["applied_count"]
            state["undo_receipt"] = receipt
        out = {
            "dry_run": dry,
            "applied": not dry,
            "revision": next_rev,
            "target": after_binding,
            "changes": changes,
            "skipped": skipped,
            "conversations": conversations,
        }
        if is_balanced:
            out["will_create_profile"] = dry
            out["created_profile"] = not dry
            out["active_profile_id"] = "balanced"
            out["active_profile_name"] = "Balanced"
        if receipt:
            out["undo_receipt"] = receipt
        return h.send_json(out)

    def post_restore(h, req):
        body = req.json()
        state["requests"].append({"route": "POST overrides/restore", "body": body})
        if state.get("expire_undo"):
            return h.send_json({"error": "undo receipt expired", "code": "undo_receipt_expired"}, 410)
        if state.get("conflict_undo"):
            return h.send_json({"error": "models changed after switch"}, 409)
        if body.get("undo_receipt") != state.get("undo_receipt"):
            return h.send_json({"error": "invalid receipt"}, 400)
        state["undo_receipt"] = None
        state["revision"] = "rev-restored-%d" % state["applied_count"]
        return h.send_json({
            "revision": state["revision"],
            "restored": [],
            "counts": {"total": 0, "by_root": {"assistant": 0, "agent.new": 0, "kb": 0}, "plugins": 0},
        })

    d.route("GET", r"/mock/switch_all", mock_control)
    d.route("PATCH", r"/api/v1/model-config/purposes/assistant", observe_purpose)
    if hub.MODEL_PICK_MODE == "switch":
        d.route("PUT", r"/api/v1/assistant/conversations/" + hub.ASK1 + "/model", model_pick)
    d.route("GET", r"/api/v1/model-config/switch-sources", lambda h, _r: h.send_json(sources_payload()))
    d.route("GET", r"/api/v1/assistant/segments", lambda h, _r: h.send_json({"enabled": state["segments"]}))
    d.route("PUT", r"/api/v1/assistant", put_assistant)
    d.route("GET", r"/api/v1/model-config/direction-pins", get_direction_pins)
    d.route("PUT", r"/api/v1/model-config/direction-pins/(?P<direction>[^/]+)", put_direction_pin)
    d.route("DELETE", r"/api/v1/model-config/direction-pins/(?P<direction>[^/]+)", delete_direction_pin)
    d.route("GET", r"/api/v1/model-config/conversation-picks", get_conversation_picks)
    d.route("POST", r"/api/v1/model-config/switch-all", post_switch_all)
    d.route("POST", r"/api/v1/model-config/overrides/restore", post_restore)
