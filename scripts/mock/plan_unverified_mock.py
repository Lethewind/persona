"""A plan task whose permission the hub cannot verify, and the owner's own confirmation of it (#35900 follow-up).

MOCK_PLAN_UNVERIFIED=1 (with MOCK_TASKS=1): the open plan in the main conversation (plan_mock_3) is one task to start
with Full access through a shell wrapper of Claude Code (launcher cc-wrap) on the MacBook's herdr. Its permission preview
(POST /api/v1/task-plans/{id}/permission-preview) says unverified, owner_confirmable: the target resolved, nothing proves
what agent cc-wrap runs; the card then offers "I confirm — start with Full access". permission-start starts it only with
confirm_unverified naming that row and the preview's revision, else 409 permission_preview_changed.
MOCK_PLAN_UNVERIFIED=plain: the same row without owner_confirmable, as a hub from before it shows it (no button).
"""
import os

HELP = ("MOCK_PLAN_UNVERIFIED=1|plain  (with MOCK_TASKS=1) the open plan's one task (Full access, a Claude Code wrapper on "
        "herdr) previews as unverified; 1: owner_confirmable, the card offers the owner's own confirmation; plain: without it")

MODE = os.environ.get("MOCK_PLAN_UNVERIFIED", "")
PLAN = "plan_mock_3"
REVISION = "mock-unverified-1"


def register(d):
    d.help(HELP)
    if MODE not in ("1", "plain") or PLAN not in d.hub.TASK_PLANS:
        return
    hub = d.hub
    task = hub.TASK_PLANS[PLAN]["tasks"][0]
    task.update(title="清理旧的发布脚本", prompt="清理旧的发布脚本", why="发布脚本在 weather 仓库里，上次也是在 MacBook 上清的。",
                machine="macbook", cwd="/Users/me/code/weather", launcher="cc-wrap", model="", permission="bypassPermissions")
    d.feature("permissions.task-plan-preview")

    def row():
        r = {"requested": "bypassPermissions", "effective": "", "source": "launcher", "reason": "unverified",
             "revision": REVISION, "allowed_modes": [], "machine": "macbook", "workspace": task["cwd"], "launcher": "cc-wrap",
             "host": "herdr", "agent": "claude", "model": ""}
        if MODE == "1":
            r["owner_confirmable"] = True
        return r

    def preview(h, req):
        h.send_json({"permissions": [row()], "ready_count": 0, "blocked_count": 1})

    def start(h, req):
        body = req.json()
        plan = hub.TASK_PLANS[PLAN]
        sent = body.get("permissions") or []
        confirmed = MODE == "1" and 0 in (body.get("confirm_unverified") or []) and sent[:1] and sent[0].get("revision") == REVISION
        if plan["state"] != "open":
            return h.send_json({"error": "this plan was already started or dismissed"}, 409)
        if not confirmed:
            return h.send_json({"code": "permission_preview_changed", "error": "permissions changed",
                                "permissions": [row()], "ready_count": 0, "blocked_count": 1}, 409)
        hub.PLAN_START_LOG.append(body)
        plan["state"] = "started"
        h.send_json({"plan": plan})

    d.route("POST", r"/api/v1/task-plans/%s/permission-preview" % PLAN, preview)
    d.route("POST", r"/api/v1/task-plans/%s/permission-start" % PLAN, start)

