#!/usr/bin/env python3
"""End-to-end check of a to-do's knowledge-base project on the web (#2581, docs/assistant/todos.md "Project"): the open
to-dos are grouped under their project's name first, the detail's project menu moves one to another project (long-term
projects first) or out of any, and each change reaches the hub. The page runs in zh-CN, as the other web e2e checks, so
the selectors use the Chinese labels.

Needs a running web page against the fake hub, and Playwright for Python:

    PORT=18899 python3 scripts/mock/mock_hub.py &
    (cd web && PERSONA_HUB_URL=http://127.0.0.1:18899 npx vite --port 5899 --strictPort &)
    python3 scripts/test/web_todo_project_e2e.py http://127.0.0.1:5899 --hub http://127.0.0.1:18899 [--shots <dir>]

Prints one line per check and a verdict; exits 1 on the first failure. Runs light and dark, at desktop and phone
widths; --shots saves each state there. --channel chrome / msedge uses an installed browser instead of Playwright's
own Chromium.
"""
import os
from pathlib import Path
import sys

from playwright.sync_api import expect

sys.path.insert(0, str(Path(__file__).resolve().parent))
from web_e2e_common import TODO_SIZES as SIZES, call, ok, run_todo_suite, todo_item_path, todo_rows, until  # noqa: E402

NAS = "todo_nas"  # the mock's own to-do, put in the photo-sync project for the check
NAS_TITLE = "给 NAS 配自动备份"


def todo(hub, token, tid):
    return next(t for t in todo_rows(hub, token) if t["id"] == tid)


def run(browser, base, hub, token, size, theme, shots):
    tag = f"{size}/{theme}"
    call(hub, token, "PATCH", todo_item_path(hub, token, NAS), {"project": "photo-sync"})  # the fixture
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
            page.screenshot(path=os.path.join(shots, f"todo-project-{size}-{theme}-{name}.png"))

    # The list: the project's group comes first, under its name, with the NAS to-do in it; the rest follow.
    page.goto(base + "/todos")
    groups = page.locator('[data-testid="todo-group"]')
    first = groups.first
    expect(first).to_have_attribute("data-group", "todos-kb:photo-sync")
    expect(first.get_by_role("button", name="照片同步脚本")).to_be_visible()
    expect(first.locator('[role="button"]', has_text=NAS_TITLE)).to_be_visible()
    expect(groups.last.get_by_role("button", name="未归类")).to_be_visible()
    shot("list")
    ok(f"{tag}: the to-do is grouped under its project, the ones without any last")

    # The detail: the menu shows its project; long-term ones come first; moving it reaches the hub and the list.
    first.locator('[role="button"]', has_text=NAS_TITLE).click()
    picker = page.locator('[data-testid="todo-plan-project"]')
    expect(picker).to_have_value("photo-sync")
    options = picker.locator("option").all_inner_texts()
    assert options[:2] == ["不归类", "读书笔记"] and "促销邮件" not in options, options
    shot("detail")
    picker.select_option("reading")
    until(lambda: todo(hub, token, NAS).get("project") == "reading", "project reading on the hub")
    expect(picker).to_have_value("reading")
    if size == "wide":  # the list is beside the detail
        expect(page.locator('[data-group="todos-kb:reading"]').locator('[role="button"]', has_text=NAS_TITLE)).to_have_count(1)
    shot("moved")
    picker.select_option("")
    until(lambda: "project" not in todo(hub, token, NAS), "project cleared on the hub")
    if size == "wide":
        expect(page.locator('[data-group="todos-kb:reading"]')).to_have_count(0)
    ok(f"{tag}: moved to another project and out of any")
    ctx.close()


def main():
    run_todo_suite(run, SIZES)


if __name__ == "__main__":
    main()
