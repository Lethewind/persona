"""Core Tasks for the clients' Tasks pages (#24266), MOCK_CORE_TASKS=1: the Core Task read routes (GET /api/v1/tasks,
/tasks/revision, /tasks/{id}, /tasks/{id}/timeline) over a few made-up tasks, idle ones saying why they are idle
(`idle`, schema/wire/task-core.schema.json), with the hello's tasks_contracts_v1 / tasks_write_routes_v1 and the
roster's per-manager flags. MOCK_CORE_TASKS=old sends the same tasks without `idle`, as a hub from before #24266.
Read-only: the write routes are not served.

The task that waits on you ("Confirm the release date") is in the to-do ledger too, as the hub keeps it: its row on GET
/api/v1/todos carries the hub's ask (a decision, Friday recommended) in its view, and it has decisions on GET
/api/v1/todos/{id}/decisions (#24893 D1, the iPhone's task page). Answering it (POST /api/v1/todos/{id}/asks/{ask}/answer
or the task route) takes the ask away; MOCK_CORE_TASKS_ANSWER=pending answers 200 with delivered "pending" (recorded,
delivery not yet confirmed), =refused 423 input_draft with recorded true (recorded, not delivered, may be sent again).

The list takes `q` (#24893): the tasks whose title or notes hold the words, the counts kept whole, and the hello and
the roster say tasks_search_v1. MOCK_CORE_TASKS_SEARCH=off leaves the feature out, as a hub whose managers cannot
search (the clients then search the rows they have loaded); =refuse keeps it in the roster but answers a read with q
409 task_search_unavailable, as the hub does when a manager that cannot search connected after the roster was read.

MOCK_TASK_BLOCKERS=1 (with MOCK_CORE_TASKS=1, #26743) lists, in place of the tasks above, "Generate the report", blocked by "Organize the test data"
(the list row's wait names it in `blocked_by`, the gate on its page has the prerequisite's title and status, and the
prerequisite's page lists it under `blocks`), and "Release check", waiting for a deploy, which the to-do ledger has with no
item type. The gate routes (GET / POST /api/v1/tasks/{id}/gates, POST …/gates/{gid}/satisfy, DELETE …/gates/{gid}) change
them until /mock/reset. =before answers as a hub before #26743: no titles on the wait or the gates, no `blocks`, an extra
container task the assistant had to make for the link, and "Release check" left out of the list (Personal To-dos, off,
was its home)."""
import copy
import os
import re
import threading
from datetime import datetime, timedelta, timezone
from time import monotonic

MODE = os.environ.get("MOCK_CORE_TASKS", "")
ANSWER = os.environ.get("MOCK_CORE_TASKS_ANSWER", "")
SEARCH = os.environ.get("MOCK_CORE_TASKS_SEARCH", "") != "off"
REFUSE = os.environ.get("MOCK_CORE_TASKS_SEARCH", "") == "refuse"
BLOCKERS = os.environ.get("MOCK_TASK_BLOCKERS", "")
BEFORE = BLOCKERS == "before"
PREP, REPORT, CHAIN, RELEASE = "todo_demo_prep", "todo_demo_report", "todo_demo_chain", "todo_demo_release"
TITLES = {PREP: "Organize the test data", REPORT: "Generate the report", CHAIN: "Prep → report chain (prerequisite container)",
          RELEASE: "Release check"}
# the active and settled gates by task, as the gate routes leave them (reset by /mock/reset)
GATES = {}
NOTES = "A made-up task for screenshots."
ASK_TODO = "todo_demo_ask"


def _at(hours):
    return (datetime.now(timezone.utc) - timedelta(hours=hours)).strftime("%Y-%m-%dT%H:%M:%SZ")


def _tasks():
    if BLOCKERS:
        return _blocker_tasks()  # the scenario's tasks alone, as in the report behind #26743
    rows = [
        ("todo_demo_stopped", "Fix the login button layout", "idle", 26 * 24, {"reason": "stopped", "since": _at(26 * 24)}),
        ("todo_demo_failed", "Deploy the team dashboard", "idle", 27 * 24, {"reason": "start_failed", "since": _at(27 * 24)}),
        ("todo_demo_offline", "Sync the calendar to the phone", "idle", 5, {"reason": "computer_offline"}),
        ("todo_demo_queued", "Run the performance benchmark", "idle", 1, {"reason": "queued", "since": _at(1)}),
        ("todo_demo_finished", "Export the invoice data", "idle", 3, {"reason": "finished", "since": _at(3)}),
        ("todo_demo_new", "Tidy the weekly report template", "idle", 30, {"reason": "not_started"}),
        ("todo_demo_working", "Improve search ranking", "working", 0.2, None),
        ("todo_demo_ask", "Confirm the release date", "needs_you", 0.5, None),
    ]
    out = []
    for tid, title, phase, hours, idle in rows:
        t = {"id": tid, "manager": "assistant", "title": title, "phase": phase, "updated_at": _at(hours)}
        if idle and MODE != "old":
            t["idle"] = idle
        out.append(t)
    return out


def _gates():
    if not GATES:
        GATES[REPORT] = [{"id": "blk_demo_prep", "kind": "todo_done", "target": PREP, "state": "active", "edge_epoch": 1,
                          "created_at": _at(0.1), "updated_at": _at(0.1)}]
    return GATES


def _phase(tid):
    if any(g["state"] == "active" for g in _gates().get(tid, [])):
        return "waiting"
    return {RELEASE: "waiting"}.get(tid, "idle")


def _blocked_by(tid):
    """The tasks tid waits for (the wait's blocked_by), from its active task-done gates."""
    return [{"id": g["target"], "title": TITLES.get(g["target"], g["target"])}
            for g in _gates().get(tid, []) if g["state"] == "active" and g["kind"] == "todo_done" and g["target"] in TITLES]


def _blocker_tasks():
    rows = [(PREP, 0.2), (REPORT, 0.1)] + ([(CHAIN, 0.15)] if BEFORE else [(RELEASE, 0.05)])
    out = []
    for tid, hours in rows:
        t = {"id": tid, "manager": "assistant", "title": TITLES[tid], "phase": _phase(tid), "updated_at": _at(hours)}
        if tid == RELEASE:
            t["wait"] = {"kind": "external", "reason": "Waiting for the deploy"}
        elif t["phase"] == "waiting":
            t["wait"] = {"kind": "dependency"}
            if not BEFORE:
                t["wait"]["blocked_by"] = _blocked_by(tid)
        else:
            t["idle"] = {"reason": "not_started"}
        out.append(t)
    return out


def _gate_record(g):
    out = dict(g)
    if not BEFORE and g["kind"] == "todo_done" and g["target"] in TITLES:
        # as the hub's TaskGateRecord: open, done or cancelled (no task here is ever done)
        out.update(target_title=TITLES[g["target"]], target_status="open")
    return out


def _blocks(tid):
    """The open tasks waiting for tid (the page's blocks)."""
    return [{"id": other, "title": TITLES[other], "phase": _phase(other)}
            for other, gates in _gates().items() if other in TITLES
            and any(g["state"] == "active" and g["kind"] == "todo_done" and g["target"] == tid for g in gates)]


def _review_fixture(d, session):
    """Observe real task and Git routes; reclaim only the in-memory report checkout."""
    lock = threading.Lock()
    requests = []
    # The active report is still open. Only a previous, closed run is past retention.
    workspace = {"resource_id": "87" * 32, "resource_kind": "managed_worktree",
                 "path": session["cwd"] + "/.worktrees/previous-report", "task_title": "Previous forecast report", "can_reclaim": True}
    previews = {}
    removed, serial = False, 0

    def reset():
        nonlocal removed
        with lock:
            requests.clear()
            previews.clear()
            removed = False  # Keep serial monotonic so a pre-reset preview cannot be reused.

    def record_locked(h, req):
        body = req.json()
        row = {"method": req.method, "path": req.path, "query": req.query,
               "manager": h.headers.get("X-Persona-Manager", ""), "body": body}
        if req.method == "DELETE":
            row["empty_object"] = bool(req.body) and body == {}
        requests.append(row)
        return body

    def observe(h, req):
        with lock:
            try:
                record_locked(h, req)
            except ValueError:
                pass  # A non-JSON body is not ours to reject.
        return False  # Let the ordinary task and Git handlers answer.

    def review_log(h, req):
        with lock:
            snapshot = copy.deepcopy({"requests": requests, "preview": next(reversed(previews), "")})
        h.send_json(snapshot)

    def inventory_locked(token=""):
        row = dict(workspace, preview_token=token) if token else workspace
        return {"machine_id": session["machine_id"], "managed_worktrees": [] if removed else [row]}

    def storage_locked(h, req):
        nonlocal removed, serial
        invalid = {"error": "invalid reclaim request", "code": "invalid_storage_selection"}
        try:
            body = record_locked(h, req)
        except ValueError:
            return invalid, 400
        if req.method == "GET":
            return inventory_locked(), 200
        if not isinstance(body, dict):
            return invalid, 400
        if body.get("dry_run") is True and len(body) == 1:
            if removed:
                return inventory_locked(), 200
            serial += 1
            token = "report-preview-%d" % serial
            previews[token] = monotonic() + 600
            return inventory_locked(token), 200
        selections = body.get("selections")
        if (body.get("confirm") is not True or len(body) != 2 or not isinstance(selections, list) or len(selections) != 1
                or not isinstance(selections[0], dict) or len(selections[0]) != 2):
            return invalid, 400
        rid, token = selections[0].get("resource_id"), selections[0].get("preview_token")
        if not isinstance(rid, str) or not re.fullmatch("[0-9a-fA-F]{64}", rid) or not isinstance(token, str) or not token:
            return invalid, 400
        if rid != workspace["resource_id"] or previews.get(token, 0) <= monotonic():
            return {"error": "workspace preview changed", "code": "storage_preview_changed"}, 409
        removed = True
        previews.clear()
        receipt = {"resource_id": workspace["resource_id"], "resource_kind": workspace["resource_kind"], "removed": True}
        return {"machine_id": session["machine_id"], "items": [receipt]}, 200

    def storage(h, req):
        with lock:
            snapshot, status = copy.deepcopy(storage_locked(h, req))
        h.send_json(snapshot, status)

    d.on_reset(reset)
    d.route("GET", "/mock/core-tasks-review", review_log)
    d.route("GET", r"/api/v1/tasks(?:/todo_demo_[a-z]+)?", observe)
    d.route("DELETE", r"/api/v1/tasks/[^/]+/gates/[^/]+", observe)
    d.route("GET", r"/api/v1/machines/macbook/git/(?:status|diff|review)", observe)
    d.route("GET", "/api/v1/machines/macbook/storage/git", storage)
    d.route("POST", "/api/v1/machines/macbook/storage/reclaim", storage)


def register(d):
    d.help("MOCK_CORE_TASKS=1  Core Task reads with idle tasks that say why (#24266); =old: the same tasks, no idle; "
           "the waiting task's ask and decisions in the to-do ledger (#24893); MOCK_CORE_TASKS_ANSWER=pending|refused: how answering it ends; "
           "MOCK_CORE_TASKS_SEARCH=off: no tasks_search_v1, the list ignores q; =refuse: listed, but q answers 409 (#24893); "
           "MOCK_TASK_BLOCKERS=1: a task blocked by another, with titles, and a waiting one; =before: as a hub before #26743")
    d.help("MOCK_CORE_TASKS_REVIEW=1 with MOCK_TASK_BLOCKERS=1 and MOCK_TURN_CHANGES=1: report links, "
           "in-memory workspace reclaim and /mock/core-tasks-review request log")
    # The route exists in both modes: with Core Tasks off it emulates a hub
    # whose manager lacks the contracts (server answer: 409
    # tasks_contracts_unavailable from hub/task_reads.go taskConnections);
    # TodosSplitGate (#27498) probes /tasks/revision and only falls back to
    # the legacy To-dos page on that refusal. A generic 404 left the gate on
    # the unavailable notice and broke the default-mock desktop acceptance
    # smoke (issue #27784). With MOCK_CORE_TASKS set the same route serves
    # the revision document below.
    def revision(h, req):
        if MODE:
            return h.send_json({"revision": "mock-" + MODE})
        return h.send_json(
            {"error": "This manager does not offer the Task contracts.",
             "code": "tasks_contracts_unavailable"}, 409)

    d.route("GET", r"/api/v1/tasks/revision", revision)
    if not MODE:
        return

    review = None
    if BLOCKERS == "1" and os.environ.get("MOCK_CORE_TASKS_REVIEW") == "1":
        review = next((s for s in d.hub.SESSIONS if s["session_id"] == d.hub.TURN_CHANGES), None)
        if review:
            _review_fixture(d, review)

    d.feature("tasks_contracts_v1", "tasks_write_routes_v1")
    if SEARCH:
        d.feature("tasks_search_v1")

    def flag_managers():
        for m in d.hub.MANAGERS["list"]:
            m["tasks_contracts_v1"] = True
            m["tasks_write_routes_v1"] = True
            if SEARCH:
                m["tasks_search_v1"] = True

    flag_managers()
    d.on_reset(flag_managers)

    def counts(rows):
        closed = sum(1 for t in rows if t["phase"] in ("done", "cancelled"))
        return {"open": len(rows) - closed, "closed": closed, "needs_you": sum(1 for t in rows if t["phase"] == "needs_you")}

    def task_list(h, req):
        rows = _tasks()
        f = (req.query.get("filter") or [""])[0]
        shown = [t for t in rows if f in ("", "active") and t["phase"] not in ("done", "cancelled")
                 or f == "needs_you" and t["phase"] == "needs_you"
                 or f == "closed" and t["phase"] in ("done", "cancelled")]
        words = (req.query.get("q") or [""])[0].strip().lower()
        if REFUSE and words:
            return h.send_json({"error": "This assistant can't search all its tasks yet, so only the tasks loaded so far are searched.",
                                "code": "task_search_unavailable"}, 409)
        if SEARCH and words:
            shown = [t for t in shown if words in t["title"].lower() or words in NOTES.lower()]
        h.send_json({"tasks": shown, "counts": counts(rows)})

    def detail(h, req):
        t = next((x for x in _tasks() if x["id"] == req.match["id"]), None)
        if t is None:
            return h.send_json({"error": "task not found", "code": "task_not_found"}, 404)
        task = dict(t, notes=NOTES, created_at=_at(28 * 24), done_at=None, quiet=False, agents=[])
        out = {"task": task, "criteria": [], "rounds": [], "decisions": []}
        if BLOCKERS and t["id"] in TITLES:
            task["notes"] = ("Starts once the prep → report chain's first step is done." if BEFORE and t["id"] == REPORT
                             else "Made up for screenshots.")
            out["gates"] = [_gate_record(g) for g in _gates().get(t["id"], [])]
            if not BEFORE:
                out["blocks"] = _blocks(t["id"])
        if review and t["id"] == REPORT:
            task["agents"] = [{k: review[k] for k in ("session_id", "machine_id", "title", "cwd", "agent")}]
            out["rounds"] = [{"id": "round_prep"}, {"id": "round_report"}]
            out["links"] = [
                {"id": "changes", "kind": "diff", "label": "Review forecast changes",
                 "url": "persona://session/macbook/" + review["session_id"]},
                {"id": "summary", "kind": "report", "label": "Forecast report", "url": "https://example.org/report"},
            ]
        h.send_json(out)

    ask = {"id": "ask_release_day", "kind": "decision", "home": "todo", "round": "r1",
           "text": "Release on Friday, or wait for Monday?", "recommend": "Friday",
           "options": [{"label": "Friday", "leads_to": "Ships with the open fixes"}, {"label": "Monday", "leads_to": "One more day of testing"}],
           "risk": "safe"}

    def ledger():
        """The waiting task as the to-do it is, with the hub's ask in its view, and its decisions."""
        if any(t.get("id") == ASK_TODO for t in d.hub.TODOS):
            return
        d.hub.TODOS.append({"id": ASK_TODO, "title": "Confirm the release date", "created_at": _at(28 * 24),
                            "updated_at": _at(0.5), "item_type": "task", "agents": [], "spaces": [],
                            "view": {"phase": "needs_you", "section": "needs_you", "reason": "decision", "rank": 0,
                                     "asks": [dict(ask)]}})
        decided = [("dec_demo_scope", "Which fixes go in this release?", "The login and the export fixes", "The rest waits for the next one", 30),
                   ("dec_demo_notes", "Who writes the release notes?", "The assistant drafts, you check", "", 20),
                   ("dec_demo_outcome", "Outcome", "Release candidate built and tested", "", 2)]
        for did, question, choice, reason, hours in decided:
            d.hub.TODO_DECISIONS.append(d.hub.todo_decision(did, ASK_TODO, question, choice, reason, at=_at(hours)))

    ledger()
    d.on_reset(ledger)

    def blocker_ledger():
        """The blocker tasks as the to-dos they are; Release check with no item type, as todo_create left it."""
        if not BLOCKERS:
            return
        GATES.clear()
        for tid in (PREP, REPORT, RELEASE) + ((CHAIN,) if BEFORE else ()):
            if any(t.get("id") == tid for t in d.hub.TODOS):
                continue
            row = {"id": tid, "title": TITLES[tid], "created_at": _at(0.2), "updated_at": _at(0.1), "agents": [], "spaces": []}
            if tid != RELEASE:
                row["item_type"] = "task"
            else:
                row.update(waiting_kind="external", waiting_on="the deploy")
            d.hub.TODOS.append(row)

    blocker_ledger()
    d.on_reset(blocker_ledger)

    def gates_of(h, req):
        if req.match["id"] not in TITLES:
            return False
        h.send_json({"gates": [_gate_record(g) for g in _gates().get(req.match["id"], [])]})

    def add_gate(h, req):
        tid = req.match["id"]
        if tid not in TITLES:
            return False
        body = req.json()
        kind, target = body.get("kind"), (body.get("target") or "").strip()
        if kind not in ("todo_done", "pr_merged", "manual_wait") or not target:
            return h.send_json({"error": "kind must be todo_done, pr_merged, or manual_wait"}, 400)
        if kind == "todo_done" and (target == tid or target not in TITLES):
            return h.send_json({"error": "no such task"}, 400)
        gates = _gates().setdefault(tid, [])
        g = {"id": "blk_demo_%d" % (sum(len(v) for v in _gates().values()) + 1), "kind": kind, "target": target,
             "state": "active", "edge_epoch": 1, "created_at": _at(0), "updated_at": _at(0)}
        gates.append(g)
        h.send_json({"gate": _gate_record(g)})

    def finish_gate(h, req):
        tid, gid = req.match["id"], req.match["gid"]
        g = next((x for x in _gates().get(tid, []) if x["id"] == gid), None)
        if g is None:
            return False
        if req.method == "POST" and g["kind"] != "manual_wait":
            return h.send_json({"error": "only a manual wait can be confirmed directly"}, 400)
        g.update(state="satisfied" if req.method == "POST" else "cancelled", updated_at=_at(0), resolved_at=_at(0))
        h.send_json({"ok": True})

    if BLOCKERS:
        d.route("GET", r"/api/v1/tasks/(?P<id>[^/]+)/gates", gates_of)
        d.route("POST", r"/api/v1/tasks/(?P<id>[^/]+)/gates", add_gate)
        d.route("POST", r"/api/v1/tasks/(?P<id>[^/]+)/gates/(?P<gid>[^/]+)/satisfy", finish_gate)
        d.route("DELETE", r"/api/v1/tasks/(?P<id>[^/]+)/gates/(?P<gid>[^/]+)", finish_gate)

    def answer(h, req):
        t = next((x for x in d.hub.TODOS if x.get("id") == req.match["id"]), None)
        if t is None:
            return False
        if ANSWER == "refused":
            return h.send_json({"error": "the Agent's input has a draft", "code": "input_draft", "delivered": "none", "recorded": True}, 423)
        t.get("view", {}).pop("asks", None)
        body = {"answered": True}
        if ANSWER == "pending":
            body.update(delivered="pending")
        h.send_json(body)

    d.route("POST", r"/api/v1/(?:todos|tasks)/(?P<id>[^/]+)/asks/(?P<ask>[^/]+)/answer", answer)
    # /tasks/revision is registered above in both modes (200 revision here).
    d.route("GET", r"/api/v1/tasks/(?P<id>[^/]+)/timeline",
            lambda h, req: h.send_json({"id": req.match["id"], "manager": "assistant", "events": []}))
    d.route("GET", r"/api/v1/tasks/(?P<id>[^/?]+)", detail)
    d.route("GET", r"/api/v1/tasks", task_list)
