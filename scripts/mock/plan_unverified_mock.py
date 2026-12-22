"""A plan task whose permission the hub cannot verify, and the owner's own confirmation of it (#35900 follow-up).

MOCK_PLAN_UNVERIFIED=1 (with MOCK_TASKS=1): the open plan in the main conversation (plan_mock_3) is one task to start
with Full access through a shell wrapper of Claude Code (launcher cc-wrap) on the MacBook's herdr. Its permission preview
(POST /api/v1/task-plans/{id}/permission-preview) says unverified because of agent_unknown, owner_confirmable: the
target resolved, nothing proves what agent cc-wrap runs; the card then offers "I confirm — start with Full access".
permission-start starts it only with confirm_unverified naming that row and the preview's revision, else 409
permission_preview_changed.
MOCK_PLAN_UNVERIFIED=plain: the same row without owner_confirmable or unverified_cause, as a hub from before them shows
it (no button, the generic sentence).
MOCK_PLAN_UNVERIFIED=causes: the open plan is three tasks, each unverified for another unverified_cause, none of them
confirmable: agent_unknown (a launcher whose agent can't be named), computer_offline (the Mac Studio is not
connected), target_unresolved (no folder settled yet); the card says why each can't start and what to do.
"""
import os

HELP = ("MOCK_PLAN_UNVERIFIED=1|plain|causes  (with MOCK_TASKS=1) the open plan's tasks preview as unverified; 1: one "
        "Full access task through a Claude Code wrapper, owner_confirmable; plain: the same without owner_confirmable "
        "or unverified_cause; causes: three tasks, one per unverified_cause, none confirmable")

MODE = os.environ.get("MOCK_PLAN_UNVERIFIED", "")
PLAN = "plan_mock_3"
REVISION = "mock-unverified-1"

# causes: each task with the row its preview returns (made-up computers, folders and launchers only)
CAUSE_TASKS = [
    (dict(title="清理旧的发布脚本", prompt="清理旧的发布脚本", why="发布脚本在 weather 仓库里，上次也是在 MacBook 上清的。",
          machine="macbook", cwd="/Users/me/code/weather", launcher="ship-wrap", model="", permission="bypassPermissions"),
     dict(requested="bypassPermissions", unverified_cause="agent_unknown", machine="macbook",
          workspace="/Users/me/code/weather", launcher="ship-wrap", host="herdr", agent="")),
    (dict(title="博客图片改成懒加载", prompt="博客的图片改成懒加载。", why="博客在 Mac Studio 上。", machine="studio",
          cwd="/Users/me/code/blog", launcher="", model="", permission="acceptEdits"),
     dict(requested="", unverified_cause="computer_offline", machine="studio", workspace="", launcher="", agent="")),
    (dict(title="整理下载文件夹", prompt="把下载文件夹按类型整理好。", why="下载文件夹在 MacBook 上。", machine="macbook",
          cwd="", launcher="", model="", permission="acceptEdits"),
     dict(requested="", unverified_cause="target_unresolved", machine="macbook", workspace="", launcher="", agent="")),
]


def register(d):
    d.help(HELP)
    if MODE not in ("1", "plain", "causes") or PLAN not in d.hub.TASK_PLANS:
        return
    hub = d.hub
    task = hub.TASK_PLANS[PLAN]["tasks"][0]
    cause_tasks = [dict(task, **t) for t, _ in CAUSE_TASKS]
    if MODE == "causes":
        hub.TASK_PLANS[PLAN]["tasks"] = list(cause_tasks)
    else:
        task.update(title="清理旧的发布脚本", prompt="清理旧的发布脚本", why="发布脚本在 weather 仓库里，上次也是在 MacBook 上清的。",
                    machine="macbook", cwd="/Users/me/code/weather", launcher="cc-wrap", model="", permission="bypassPermissions")
    d.feature("permissions.task-plan-preview")

    def row():
        r = {"requested": "bypassPermissions", "effective": "", "source": "launcher", "reason": "unverified",
             "revision": REVISION, "allowed_modes": [], "machine": "macbook", "workspace": task["cwd"], "launcher": "cc-wrap",
             "host": "herdr", "agent": "claude", "model": ""}
        if MODE == "1":
            r.update(owner_confirmable=True, unverified_cause="agent_unknown")
        return r

    # The shared log records successful starts only. Count legacy attempts even if they return 409.
    permission_starts = []
    legacy_attempts = 0

    def observe_legacy_start(h, req):
        nonlocal legacy_attempts
        legacy_attempts += 1
        return False  # Let the existing task-plan handler answer unchanged.

    def starts(h, req):
        h.send_json({"requests": permission_starts, "legacy_attempts": legacy_attempts})

    # One task starts immediately on confirmation. Add a ready task to exercise Undo and explicit Start instead.
    def reset(multi=False):
        nonlocal legacy_attempts
        legacy_attempts = 0
        tasks = list(cause_tasks) if MODE == "causes" else [task]
        if multi:
            tasks.append(hub._ptask("Check the release notes", False, "Review the release checklist."))
        hub.TASK_PLANS[PLAN].update(state="open", tasks=tasks)
        hub.PLAN_START_LOG.clear()
        permission_starts.clear()

    def reset_route(h, req):
        multi = req.json().get("multi") is True
        if multi and MODE != "1":
            return h.send_json({"error": "multi requires owner confirmation"}, 400)
        reset(multi)
        h.send_json({"ok": True})

    def review():
        if MODE == "causes":
            rows = [dict({"effective": "", "source": "device", "reason": "unverified", "revision": "mock-cause-%d" % i,
                          "allowed_modes": [], "model": ""}, **r) for i, (_, r) in enumerate(CAUSE_TASKS)]
            return {"permissions": rows, "ready_count": 0, "blocked_count": len(rows)}
        rows = [row()]
        if len(hub.TASK_PLANS[PLAN]["tasks"]) == 2:
            rows.append({"requested": "acceptEdits", "effective": "acceptEdits", "source": "launcher",
                         "revision": "mock-ready-1", "machine": "macbook", "workspace": task["cwd"]})
        return {"permissions": rows, "ready_count": len(rows) - 1, "blocked_count": 1}

    def preview(h, req):
        h.send_json(review())

    def start(h, req):
        body = req.json()
        plan = hub.TASK_PLANS[PLAN]
        sent = body.get("permissions") or []
        confirmed = MODE == "1" and 0 in (body.get("confirm_unverified") or []) and sent[:1] and sent[0].get("revision") == REVISION
        if plan["state"] != "open":
            return h.send_json({"error": "this plan was already started or dismissed"}, 409)
        current = review()
        if not confirmed or [r.get("revision") for r in sent] != [r["revision"] for r in current["permissions"]]:
            return h.send_json({"code": "permission_preview_changed", "error": "permissions changed", **current}, 409)
        hub.PLAN_START_LOG.append(body)
        permission_starts.append(body)
        plan["state"] = "started"
        h.send_json({"plan": plan})

    d.on_reset(reset)
    d.route("GET", r"/mock/plan-unverified/starts", starts)
    d.route("POST", r"/mock/plan-unverified/reset", reset_route)
    d.route("POST", r"/api/v1/task-plans/%s/permission-preview" % PLAN, preview)
    d.route("POST", r"/api/v1/task-plans/%s/start" % PLAN, observe_legacy_start)
    d.route("POST", r"/api/v1/task-plans/%s/permission-start" % PLAN, start)
