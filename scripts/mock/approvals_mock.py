"""Opt-in card submission probe and a blocked decision in the main task tray."""

import os
import threading
from urllib.parse import unquote


HANDOFF = "ix_secret_handoff"


def valid_resolution(key, body, pending=None):
    if not isinstance(body, dict):
        return False
    if key == HANDOFF:
        return body.keys() == {"allow"} and body["allow"] is True
    answers = body.get("answers")
    if body.keys() != {"answers"} or not isinstance(answers, dict) or not answers:
        return False
    if not all(isinstance(question, str) and isinstance(choice, str) and question and choice for question, choice in answers.items()):
        return False
    if not isinstance(pending, dict) or pending.get("kind") != "question":
        return False
    questions = pending.get("questions") or []
    expected = {
        q.get("question"): [opt.get("label") for opt in (q.get("options") or []) if isinstance(opt, dict) and isinstance(opt.get("label"), str)]
        for q in questions
        if isinstance(q, dict) and isinstance(q.get("question"), str)
    }
    if not expected or set(answers.keys()) != set(expected.keys()):
        return False
    for question, choice in answers.items():
        labels = expected[question]
        if labels and choice not in labels:
            return False
    return True


def register(d):
    d.help("MOCK_APPROVALS=1  Count card submissions and block the MOCK_TASKS=1 MOCK_TASK_DECISION=1 MOCK_DECISIONS=1 round.")
    if os.environ.get("MOCK_APPROVALS") != "1":
        return
    hub = d.hub
    task = "todo_task_tests"
    ask = hub.TODO_ASKS.get(task)
    if ask and hub.MOCK_DECISIONS:
        ask.update(delivery="blocked", chosen=hub.DECISION_FIELDS[task]["options"][0]["label"])
    attempts = {}
    rejected = {}
    declines = []
    gate = threading.Event()
    gate.set()

    def mode(h, req):
        nonlocal gate
        value = req.query.get("mode", [""])[0]
        if value not in ("hold", "ok"):
            return h.send_json({"error": "expected hold or ok"}, 400)
        with hub.REQUEST_LOCK:
            gate.set()
            if value == "hold":
                gate = threading.Event()
        h.send_json({"mode": value})

    def release(h, req):
        with hub.REQUEST_LOCK:
            gate.set()
        h.send_json({"ok": True})

    def reset():
        with hub.REQUEST_LOCK:
            gate.set()
            # The one-shot handoff and its resolution survive reset. Keep its arrival counts too.
            for counts in (attempts, rejected):
                for key in list(counts):
                    if key != HANDOFF:
                        del counts[key]
            declines.clear()
            hub.BRIEF_ACCEPTED.discard(task)
            # Leave the consumed one-shot handoff closed; the next phase injects fresh ask_user turns.
            for rows in (hub.INTERACTIONS, hub.RESOLVED, hub.INTERACTION_HISTORY):
                rows[:] = [row for row in rows if not row["id"].startswith("ix_assistant_ask_")]

    def observe(h, req):
        key = req.match["id"]
        with hub.REQUEST_LOCK:
            attempts[key] = attempts.get(key, 0) + 1
            arrival_gate = gate
            pending = next((row for row in hub.INTERACTIONS if row.get("id") == key), None)

        def reject(status, reason):
            with hub.REQUEST_LOCK:
                rejected[key] = rejected.get(key, 0) + 1
            h.send_json({"error": reason}, status)

        try:
            body = req.json()
        except ValueError:
            return reject(400, "invalid JSON")
        if not valid_resolution(key, body, pending):
            return reject(400, "invalid resolution")
        if key == HANDOFF:
            features = [f.strip() for f in h.headers.get("X-Persona-Features", "").split(",")]
            if "secret_handoff" not in features:
                return reject(403, "card feature required")
        # Never hold REQUEST_LOCK while the test inspects the arrival or releases the request.
        if not arrival_gate.wait(timeout=15):
            return reject(504, "approval gate timed out")
        if key != HANDOFF:
            with hub.REQUEST_LOCK:
                still_pending = next((row for row in hub.INTERACTIONS if row.get("id") == key), None)
            if not valid_resolution(key, body, still_pending):
                return reject(400, "invalid resolution")
        return False  # Only validated bodies reach the stock resolver and /mock/resolved.

    def decline(h, req):
        if not ask or ask.get("delivery") != "blocked":
            return False
        current = "todo:decision@" + hub.TODO_ASKED_AT
        with hub.REQUEST_LOCK:
            # Count stale and malformed attempts too, but never echo arbitrary bodies or header values.
            entry = {}
            declines.append(entry)
            if task in hub.BRIEF_ACCEPTED or unquote(req.match["ask"]) != current:
                return h.send_json({"error": "round changed"}, 409)
            try:
                body = req.json()
            except ValueError:
                return h.send_json({"error": "invalid JSON"}, 400)
            if not h.headers.get("X-Persona-Op-Id") or body != {"outcome": "decline"}:
                return h.send_json({"error": "expected a decline and operation id"}, 400)
            entry.update(ask=current, body=body)
            hub.BRIEF_ACCEPTED.add(task)
            todo = next((t for t in hub.TODOS if t.get("id") == task), None)
            if isinstance(todo, dict) and isinstance(todo.get("supervision"), dict):
                todo["supervision"]["state"] = ""
        h.send_json({"ok": True})
        hub.push_todos()

    def inspect(h, req):
        with hub.REQUEST_LOCK:
            snapshot = {"attempts": dict(attempts), "rejected": dict(rejected), "declines": list(declines)}
        h.send_json(snapshot)

    d.on_reset(reset)
    d.route("GET", r"/mock/approvals-log", inspect)
    d.route("GET", r"/mock/approvals/mode", mode)
    d.route("GET", r"/mock/approvals/release", release)
    d.route("POST", r"/api/v1/interactions/(?P<id>[^/]+)/resolve", observe)
    d.route("POST", r"/api/v1/tasks/todo_task_tests/asks/(?P<ask>[^/]+)/answer", decline)
