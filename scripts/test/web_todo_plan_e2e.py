#!/usr/bin/env python3
"""End-to-end check of a to-do's due date, reminder and priority on the web (#1683, docs/assistant/todos.md "Due date,
reminder, priority"): the Tasks list shows them under the status line (red once overdue), the detail edits them, and
each change reaches the hub. The page runs in zh-CN, as the other web e2e checks, so the selectors use the Chinese labels.

Needs a running web page against the fake hub, and Playwright for Python:

    PORT=18899 python3 scripts/mock/mock_hub.py &
    (cd web && PERSONA_HUB_URL=http://127.0.0.1:18899 npx vite --port 5899 --strictPort &)
    python3 scripts/test/web_todo_plan_e2e.py http://127.0.0.1:5899 --hub http://127.0.0.1:18899 [--shots <dir>]

Prints one line per check and a verdict; exits 1 on the first failure. Runs light and dark, at desktop and phone
widths; --shots saves each state there. --channel chrome / msedge uses an installed browser instead of Playwright's
own Chromium.
"""
import datetime
import os
from pathlib import Path
import sys

from playwright.sync_api import expect

sys.path.insert(0, str(Path(__file__).resolve().parent))
from web_e2e_common import TODO_SIZES as SIZES, call, ok, run_todo_suite, todo_item_path, todo_rows, until  # noqa: E402

NAS = "todo_nas"  # the mock's own to-do with a due day, a reminder and high priority


def todo(hub, token, tid):
    return next(t for t in todo_rows(hub, token) if t["id"] == tid)


def run(browser, base, hub, token, size, theme, shots):
    tag = f"{size}/{theme}"
    day = (datetime.date.today() + datetime.timedelta(days=2)).isoformat()
    remind = (datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(hours=18)).strftime("%Y-%m-%dT%H:%M:%SZ")
    # Fixture write follows the active domain (Core /tasks when MOCK_CORE_TASKS=1, else legacy /todos).
    call(hub, token, "PATCH", todo_item_path(hub, token, NAS), {"due_date": day, "remind_at": remind, "priority": "high"})
    ctx = browser.new_context(viewport=SIZES[size], device_scale_factor=2, has_touch=size == "narrow", locale="zh-CN",
                              color_scheme=theme)
    page = ctx.new_page()
    page.set_default_timeout(20000)
    page.goto(base + "/overview?token=" + token)
    page.wait_for_function("localStorage.getItem('persona.token')")
    page.evaluate(f"localStorage.setItem('persona.theme', '{theme}')")

    def shot(name):
        if shots:
            page.wait_for_timeout(300)
            page.screenshot(path=os.path.join(shots, f"todo-plan-{size}-{theme}-{name}.png"))

    # The list: the NAS to-do's line has high priority, its due day and a reminder; the overdue photos one is red.
    page.goto(base + "/todos")
    row = page.locator('[role="button"]', has_text="给 NAS 配自动备份").first
    expect(row).to_be_visible()
    line = row.locator('[data-testid="todo-plan-line"]')
    expect(line).to_contain_text("截止")
    expect(line.get_by_role("img", name="高优先级")).to_be_visible()
    overdue = page.locator('[role="button"]', has_text="照片同步脚本支持 HEIC").first.locator('[data-testid="todo-plan-line"]')
    expect(overdue).to_contain_text("已过截止")
    shot("list")
    ok(f"{tag}: the list shows the due date, priority and the overdue one")

    # The detail: change the priority and give the due day a time; the hub gets both.
    row.click()
    plan = page.locator('[data-testid="todo-plan"]')
    expect(plan).to_be_visible()
    expect(plan.locator('[data-testid="todo-plan-due"]')).to_have_value(day)
    expect(plan.locator('[data-testid="todo-plan-priority"]')).to_have_value("high")
    shot("detail")
    plan.locator('[data-testid="todo-plan-priority"]').select_option("low")
    until(lambda: todo(hub, token, NAS).get("priority") == "low", "priority low on the hub")
    plan.locator('[data-testid="todo-plan-due-time"]').fill("18:00")
    until(lambda: bool(todo(hub, token, NAS).get("due_at")) and not todo(hub, token, NAS).get("due_date"), "due_at on the hub")
    expect(plan.locator('[data-testid="todo-plan-due-time"]')).to_have_value("18:00")
    shot("edited")
    ok(f"{tag}: priority and due time saved")
    ctx.close()


def main():
    run_todo_suite(run, SIZES)


if __name__ == "__main__":
    main()
