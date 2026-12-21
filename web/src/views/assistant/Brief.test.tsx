// @vitest-environment jsdom
// A routine's `brief` item (Brief.tsx): the fixed part of a morning or evening run, drawn in the conversation, with an
// Accept button per task to verify that posts the round it was made for.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../lib/api";
import { briefBody, askRow } from "../../lib/brief-rows";
import { type BriefRow, type FeedItem } from "../../lib/feed";
import type { Todo, TodoAsk } from "../../lib/todos";

const api = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));
const toast = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
import { FeedLineView } from "./Tasks";
import { NeedsYouBody, VerifyPassRow } from "./TaskRows";
import { AcceptRow, meta } from "./Brief";
import { getState, putTodo, reset, updateTodoCache } from "../../lib/store";
import { defaultManager, noteConversation } from "../../lib/manager-choice";
import { loadPages } from "../../lib/lazy-page";
import { setAgentOpenMode } from "../../lib/agent-open";
import { handoffFrom } from "../../lib/handoff";
import { closePanel, getPanel } from "../../lib/panel";
import { t } from "../../i18n";
import { conversationID, machineID } from "../../lib/ids-wire";

// the week's setup block is its own chunk (BriefSetup.tsx): in before any test draws it
await loadPages();

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  api.mockReset();
  toast.mockReset();
  api.mockResolvedValue({});
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const ASKED = "2026-11-06T01:02:03.123456789Z";
const body = (over: Record<string, unknown> = {}): Record<string, unknown> => ({
  title: "早报",
  at: "2026-11-07T01:00:00Z",
  hours: 12,
  waiting: [{ id: "ix1", title: "先发预发还是直接上线？", from: "来自 Agent「登录修复」", link: "https://hub.example/s/box/ag1", waited_s: 4800, nudged: true }],
  failed: [{ kind: "task", id: "todo_f", title: "修登录崩溃", at: "2026-11-07T00:10:00Z", why: "machine offline" }, { kind: "routine", id: "patrol", title: "巡检", at: "2026-11-07T00:20:00Z", skipped: true }],
  failed_total: 2,
  done: [{ id: "todo_d", title: "整理周报", at: "2026-11-06T22:00:00Z" }],
  done_total: 4,
  accept: [{ id: "todo_v1", title: "改设置页", detail: "设置页多了一个开关", from: "来自某个 Agent", waited_s: 7200, asked_at: ASKED }],
  ...over,
});
const askedLater = (n = 1): Record<string, unknown>[] => [
  { id: `lt_${n}`, title: "新接口用 snake_case 还是 camelCase？", from: "来自 Agent「网络层」", link: "https://hub.example/s/box/ag7", waited_s: 93600 },
  { id: `lt_${n + 1}`, title: "图标要不要换？", waited_s: 3600 },
];
const item = (b: Record<string, unknown> = body()): FeedItem => ({ id: "f1", conversation: "c1", at: "2026-11-07T01:00:05Z", kind: "brief", ref: "morning", body: b });

function draw(it: FeedItem) {
  act(() => root.render(<FeedLineView item={it} />));
}
function drawDecision(row: BriefRow) {
  act(() => root.render(<AcceptRow row={row} stacked />));
}
const rows = (kind: string) => [...host.querySelectorAll(`[data-brief-row=${kind}]`)];
const clickAccept = (button: HTMLButtonElement) => act(async () => {
  button.click();
  await vi.dynamicImportSettled();
});

describe("a brief item", () => {
  it("directs a live execution decision to its preview and offers no unqualified take button", async () => {
    const task: Todo = { id: "review", title: "Review", created_at: ASKED, updated_at: ASKED,
      ask: { asked_at: ASKED, outcome: "decide", verdict: "Begin fixes?", recommend: "Start fixes", options: [
        { label: "Start fixes", leads_to: "Apply changes", grants_execute: true,
          execution_permission: { mode: "auto", source: "role", allowed_modes: ["auto"], revision: "v1" } },
        { label: "Keep report", leads_to: "" },
      ] } };
    await act(async () => root.render(<AcceptRow row={askRow(task, task.ask!)} verification={task} />));
    const labels = [...host.querySelectorAll("button")].map((button) => button.textContent);
    expect(labels).toContain(t("assistant-decisionrow.execution_review"));
    expect(labels).not.toContain(t("assistant-brief.take"));
    expect(api.mock.calls.filter(([path]) => path.endsWith("/accept"))).toHaveLength(0);
  });

  it("keeps changed delivery with its reason, blocks Pass and restores it only after fresh review", async () => {
    const row: BriefRow = { id: "recheck", title: "Report", asked_at: ASKED, waited_s: 10 };
    const task: Todo = { id: row.id, title: row.title, created_at: ASKED, updated_at: ASKED,
      ask: { asked_at: ASKED, verdict: "Verify" }, supervision: { supervisor: "main", state: "user_check", acceptance_recheck: { reason: "repository", requested_at: ASKED, queued: true } } };
    await act(async () => root.render(<AcceptRow row={row} verification={task} />));
    const pass = () => [...host.querySelectorAll("button")].find((b) => b.textContent === "通过")!;
    expect(host.querySelector('[role="status"]')?.textContent).toContain("已退回主管复核：交付关联信息有变化");
    expect(pass().disabled).toBe(true);
    await act(async () => pass().click());
    expect(api.mock.calls.filter(([path]) => path.endsWith("/accept"))).toHaveLength(0);
    await act(async () => root.render(<AcceptRow row={row} verification={{ ...task, supervision: { ...task.supervision!, acceptance_recheck: { reason: "links", requested_at: ASKED, queued: false } } }} />));
    expect(host.querySelector('[role="status"]')?.textContent).toContain("正在等待发送");
    await act(async () => root.render(<AcceptRow row={row} verification={{ ...task, supervision: { ...task.supervision!, acceptance_recheck: undefined } }} />));
    expect(host.querySelector('[data-acceptance-recheck]')).toBeNull();
    expect(pass().disabled).toBe(false);
  });

  it("refreshes the authoritative waiting state after delivery refusal instead of a toast alone", async () => {
    const row: BriefRow = { id: "recheck", title: "Report", asked_at: ASKED, waited_s: 10 };
    const task: Todo = { id: row.id, title: row.title, created_at: ASKED, updated_at: ASKED, ask: { asked_at: ASKED, verdict: "Verify" } };
    api.mockImplementation(async (path) => {
      if (path.endsWith("/accept")) throw new ApiError(422, "Changed", { code: "todo_accept_delivery_changed" });
      return { todos: [task] };
    });
    await act(async () => root.render(<AcceptRow row={row} verification={task} />));
    await clickAccept([...host.querySelectorAll("button")].find((b) => b.textContent === "通过")!);
    await vi.waitFor(() => expect(api.mock.calls.some(([path]) => path === "/todos")).toBe(true));
    expect(toast).not.toHaveBeenCalled();
    expect(host.querySelector('[data-acceptance-recheck]')).not.toBeNull();
  });

  it("restores Pass when the review update arrives before the original refusal response", async () => {
    const row: BriefRow = { id: "recheck-race", title: "Report", asked_at: ASKED, waited_s: 10 };
    const task: Todo = { id: row.id, title: row.title, created_at: ASKED, updated_at: ASKED, ask: { asked_at: ASKED, verdict: "Verify" }, supervision: { supervisor: "main", state: "user_check", updated_at: ASKED } };
    let reject!: (reason: unknown) => void;
    api.mockImplementation((path) => path.endsWith("/accept") ? new Promise((_, fail) => { reject = fail; }) : Promise.resolve({}));
    const pass = () => [...host.querySelectorAll("button")].find((b) => b.textContent === "通过")!;
    await act(async () => root.render(<AcceptRow row={row} verification={task} />));
    act(() => pass().click());
    await act(async () => root.render(<AcceptRow row={row} verification={{ ...task, supervision: { ...task.supervision!, updated_at: "2026-12-01T01:00:01Z", acceptance_recheck: { reason: "links", requested_at: ASKED, queued: true } } }} />));
    await act(async () => reject(new ApiError(422, "Changed", { code: "todo_accept_delivery_changed" })));
    await act(async () => root.render(<AcceptRow row={row} verification={{ ...task, supervision: { ...task.supervision!, updated_at: "2026-12-01T01:00:02Z" } }} />));
    expect(pass().disabled).toBe(false);
    expect(host.querySelector('[data-acceptance-recheck]')).toBeNull();
  });

  it("blocks the recovered verification card even when its old ask is absent", async () => {
    const task: Todo = { id: "recovered-recheck", title: "Report", created_at: ASKED, updated_at: ASKED,
      supervision: { supervisor: "main", state: "user_check", acceptance_recheck: { reason: "links", requested_at: ASKED, queued: true } } };
    await act(async () => root.render(<NeedsYouBody calmVerify item={{ kind: "task", key: "task:recovered-recheck", todo: task, status: "needs_you", asks: [], countsOpen: true }} />));
    const pass = [...host.querySelectorAll("button")].find((b) => b.textContent === t("assistant-tasks.verify_pass"))!;
    expect(pass.disabled).toBe(true);
    expect(host.querySelector('[role="status"]')?.textContent).toContain("交付链接有变化");
  });

  it("shows acceptance recheck status and disables Pass in the verify drawer fallback row", async () => {
    const task: Todo = { id: "drawer-recheck", title: "Report", created_at: ASKED, updated_at: ASKED,
      supervision: { supervisor: "main", state: "user_check", acceptance_recheck: { reason: "delivery", requested_at: ASKED, queued: false } } };
    await act(async () => root.render(<VerifyPassRow todo={task} verifyDrawerContent={<div>Details</div>} />));
    const pass = [...host.querySelectorAll("button")].find((b) => b.textContent === t("assistant-tasks.verify_pass"))!;
    expect(pass.disabled).toBe(true);
    expect(host.querySelector('[data-acceptance-recheck]')?.textContent).toContain("交付内容有变化");
    expect(host.querySelector('[data-acceptance-recheck]')?.textContent).toContain("会自动重试");
  });

  it("keeps ordinary decision detail directly readable in briefing rows", () => {
    const detail = "Review the screenshot and preserve the current actions. ".repeat(12);
    drawDecision({ id: "long-detail", title: "Release", detail, waited_s: 0, asked_at: ASKED });
    const description = host.querySelector("[title]");
    expect(host.textContent?.replace(/\s+/g, " ")).toContain(detail.replace(/\s+/g, " ").trim());
    expect(host.querySelector(".line-clamp-4")).toBeNull();
    expect(description?.getAttribute("title")).not.toBe(detail);
  });
  it("puts the only pass and return pair below read-only criteria in the acceptance card", async () => {
    const prior = getState().features;
    getState().features = [...prior, "todo_criterion_review"];
    const task: Todo = { id: "todo_v1", title: "Report", created_at: ASKED, updated_at: ASKED, origin: "main",
      ask: { verdict: "Verify", asked_at: ASKED }, supervision: { supervisor: "main", state: "user_check", done_when: ["Report opens", "Screenshot attached"], criteria: [
        { criterion: "Report opens", state: "met" },
        { criterion: "Screenshot attached", state: "pending" },
      ] } };
    try {
      await act(async () => root.render(<NeedsYouBody item={{ kind: "task", key: "task:todo_v1", todo: task, status: "needs_you", asks: [], countsOpen: true }} />));
      await vi.waitFor(() => expect(host.querySelector("[data-acceptance-footer]")).toBeTruthy());
      const footer = host.querySelector("[data-acceptance-footer]")!;
      expect(footer).toBeTruthy();
      expect([...footer.querySelectorAll("button")].map((b) => b.textContent)).toEqual(["通过", "打回"]);
      const summary = host.querySelector("[data-criterion-summary]")!;
      expect(summary.querySelectorAll("button")).toHaveLength(0);
      expect(summary.compareDocumentPosition(footer) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      expect(host.textContent).not.toContain("通过此条");
      expect(host.textContent).not.toContain("打回此条");
    } finally { getState().features = prior; }
  });

  it("shows core products only for the same manager and current acceptance round", () => {
    const before=getState().todos;
    const task:Todo={id:"todo_v1",title:"Report",created_at:ASKED,updated_at:ASKED,ask:{verdict:"Verify",asked_at:ASKED},agents:[{machine_id:"box",session_id:"worker",linked_at:ASKED}],supervision:{supervisor:"main",criteria:[{criterion:"Report opens",state:"met",artifacts:[{kind:"file",machine_id: machineID("box"),path:"/tmp/report.html",label:"Report preview"},{kind:"image",machine_id: machineID("box"),path:"/tmp/preview.png",label:"Screenshot"}]}]}};
    try {
      getState().todos=[task]; draw(item());
      expect(host.querySelectorAll("[data-task-deliverables]")).toHaveLength(1);
      expect(host.textContent).toContain("Report preview");
      draw(item(body({accept:[{id:task.id,title:task.title,asked_at:"older-round",waited_s:0}]})));
      expect(host.querySelectorAll("[data-task-deliverables]")).toHaveLength(0);
      getState().todos=[{...task,manager:"another-manager"}];draw(item());
      expect(host.querySelectorAll("[data-task-deliverables]")).toHaveLength(0);
    } finally {getState().todos=before;}
  });

  it("shows the provider's facts and report as text and skips unreadable contributions", () => {
    const provider = { extension_id: "example", contribution_id: "library", title: "Library" };
    draw(item(body({ contributions: [
      { ...provider, facts: ["Two books due", null], sections: [
        { title: "Due today", body: "<b>Field guide</b>\nReturn before noon" }, { title: "Incomplete" }, null,
      ] },
      { ...provider, contribution_id: "empty", title: "Empty" }, null, { facts: ["Unknown provider"] },
    ] })));
    const section = [...host.querySelectorAll("section")].find((s) => s.textContent?.includes("Library"));
    expect(section?.textContent).toContain("Two books due");
    expect(section?.textContent).toContain("Due today");
    expect(section?.textContent).toContain("<b>Field guide</b>");
    expect(section?.querySelector("b")).toBeNull();
    expect(host.textContent).not.toMatch(/Incomplete|Empty|Unknown provider/);
    draw(item());
    expect(host.textContent).not.toContain("Library");
  });

  it("draws the sections: what waits, the last hours (failed first), what is to be verified", () => {
    draw(item());
    const text = host.textContent ?? "";
    for (const want of ["早报", "需要你· 1", "先发预发还是直接上线？", "已等待 1 小时 20 分", "已催促", "过去 12 小时：已完成 4 · 未成功 2", "修登录崩溃", "未能启动", "machine offline", "巡检", "已跳过", "整理周报", "待验收· 1", "改设置页", "设置页多了一个开关"]) {
      expect(text, want).toContain(want);
    }
    expect(text.indexOf("修登录崩溃")).toBeLessThan(text.indexOf("整理周报"));
    expect(host.querySelector<HTMLAnchorElement>("a[href='https://hub.example/s/box/ag1']")).not.toBeNull();
    expect(rows("accept")).toHaveLength(1);
    expect(text).toContain("还有 3 项"); // 4 done + 2 failed in all, 3 listed
  });

  it("draws a link only when it is a web address", () => {
    draw(item(body({
      waiting: [
        { id: "ix1", title: "一个问题", waited_s: 60, link: "javascript:alert(1)" },
        { id: "ix2", title: "另一个", waited_s: 60, link: "https://hub.example/s/box/ag2" },
        { id: "ix3", title: "带凭据", waited_s: 60, link: "https://user:pass@hub.example/s/box/ag3" },
        { id: "ix4", title: "反斜杠", waited_s: 60, link: "https://evil.example\\@hub.example/s/box/ag4" },
      ],
    })));
    expect([...host.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual(["https://hub.example/s/box/ag2"]);
  });

  it("draws what is in progress last, with its stage bar and how many more there are", () => {
    draw(item(body({ progress: [{ id: "todo_w1", title: "重构设置页", stage: "develop" }, { id: "todo_w2", title: "整理文档" }], progress_total: 3 })));
    const text = host.textContent ?? "";
    expect(text).toContain("进行中· 3");
    expect(text.indexOf("待验收· 1")).toBeLessThan(text.indexOf("进行中· 3"));
    expect(rows("progress")).toHaveLength(2);
    expect(rows("progress")[0].querySelector("ol[aria-label]")).not.toBeNull(); // the stage bar
    expect(rows("progress")[1].querySelector("ol[aria-label]")).toBeNull(); // no stage known: no bar
    expect(text).toContain("还有 1 项");
    draw(item()); // nothing running: no section
    expect(host.textContent).not.toContain("进行中");
  });

  it("says so when nothing is there, and does not say that nothing waits when the cards were not read", () => {
    draw(item(body({ waiting: [], failed: [], failed_total: 0, done: [], done_total: 0, accept: [] })));
    expect(host.textContent).toContain("需要你· 0");
    expect(host.querySelectorAll("[data-brief-section]")).toHaveLength(3);
    expect(host.textContent).not.toContain("还有");
    draw(item(body({ waiting: [], waiting_unknown: true })));
    expect(host.textContent).toContain("暂未读取待你处理的卡片");
    expect(host.textContent).not.toContain("需要你· 0");
  });

  it("draws the questions that can wait after what is to be verified and before what is in progress, with how many more", () => {
    draw(item(body({ later: askedLater(), later_total: 3, progress: [{ id: "todo_w1", title: "重构设置页" }], progress_total: 1 })));
    const text = host.textContent ?? "";
    for (const want of ["可稍后处理· 3", "新接口用 snake_case 还是 camelCase？", "已等待 26 小时", "来自 Agent「网络层」", "图标要不要换？", "还有 1 项"]) {
      expect(text, want).toContain(want);
    }
    expect(text.indexOf("待验收· 1")).toBeLessThan(text.indexOf("可稍后处理· 3"));
    expect(text.indexOf("可稍后处理· 3")).toBeLessThan(text.indexOf("进行中· 1"));
    expect(text).not.toContain("还有 1 项，前往任务页查看"); // the queue's rest is not on the Tasks page
    expect(rows("later")).toHaveLength(2);
    expect(host.querySelector<HTMLAnchorElement>("a[href='https://hub.example/s/box/ag7']")).not.toBeNull(); // the Agent's chat
  });

  describe("Open on a waiting or later row that names its chat (#12055)", () => {
    // the whole row opens its chat (S16: the Assistant's task row, no Open button of its own)
    const open = (title: string) => [...host.querySelectorAll<HTMLButtonElement>("button[data-digest-row]")].find((row) => row.textContent?.includes(title))!;
    const waiting = { id: "ix1", title: "先发预发还是直接上线？", link: "https://hub.example/s/box/ag1", waited_s: 60, machine_id: "box", session_id: "ag1" };
    const later = { id: "lt_1", title: "图标要不要换？", link: "https://hub.example/s/box/ag7", waited_s: 60, machine_id: "box", session_id: "ag7" };
    afterEach(() => {
      setAgentOpenMode("panel");
      closePanel();
      reset();
      history.replaceState(null, "", "/");
    });

    it("opens the Agent in the app, not the hub's link in a new tab: the side panel by default", () => {
      history.replaceState(null, "", "/persona/c1");
      draw(item(body({ waiting: [waiting], later: [later], later_total: 1 })));
      expect(host.querySelector("a[href^='https://hub.example/']")).toBeNull();
      act(() => open(waiting.title).click());
      expect(getPanel()).toEqual({ kind: "agent", mid: "box", sid: "ag1" });
      act(() => open(later.title).click());
      expect(getPanel()).toEqual({ kind: "agent", mid: "box", sid: "ag7" });
      expect(location.pathname).toBe("/persona/c1");
    });

    it("set to Full page, opens the Agent's page with the way back to this conversation, as the task rows do", () => {
      setAgentOpenMode("page");
      history.replaceState(null, "", "/persona/c1");
      draw(item(body({ waiting: [waiting] })));
      act(() => open(waiting.title).click());
      expect(getPanel()).toBeNull();
      expect(location.pathname).toBe("/s/box/ag1");
      expect(handoffFrom()).toEqual({ path: "/persona/c1" });
    });

    it("opens a done row's task, as the Today card's done rows do (#25455)", () => {
      draw(item(body({ done: [{ id: "todo_done_1", title: "整理周报", at: new Date().toISOString() }], done_total: 1 })));
      act(() => open("整理周报").click());
      expect(getPanel()).toEqual({ kind: "task", todo: "todo_done_1" });
    });

    it("marks a row that did not go through in red, a failure's color (#25455)", () => {
      draw(item(body({ failed: [{ kind: "task", id: "todo_f", title: "数据备份检查", at: new Date().toISOString(), why: "连接超时" }], failed_total: 1 })));
      const row = host.querySelector<HTMLElement>('[data-digest-row="failed"]')!;
      expect(row.innerHTML).toContain("text-red");
      expect(row.innerHTML).not.toContain("text-attention");
    });

    it("opens a card waiting in a Persona conversation as that conversation's page", () => {
      Object.assign(getState(), { assistant: { ...getState().assistant!, machine_id: "box", main: "main-1", conversations: [{ machine_id: "box", session_id: "c9", title: "Trip", cwd: "", status: "idle" }] } });
      history.replaceState(null, "", "/persona/c1");
      draw(item(body({ waiting: [{ ...waiting, session_id: "c9", link: "https://hub.example/persona/c9" }] })));
      act(() => open(waiting.title).click());
      expect(getPanel()).toBeNull();
      expect(location.pathname).toBe("/persona/c9");
    });
  });

  it("has no such section without questions, as for a hub that does not know them", () => {
    draw(item());
    expect(host.textContent).not.toContain("可稍后处理");
    expect(rows("later")).toHaveLength(0);
    draw(item(body({ later: "x", later_total: 5 }))); // not a list: nothing to draw
    expect(rows("later")).toHaveLength(0);
    expect(host.textContent).not.toContain("可稍后处理");
  });

  it("Handled posts the question's id, then says it is marked", async () => {
    draw(item(body({ later: askedLater(), later_total: 2 })));
    const btn = [...host.querySelectorAll("button")].filter((b) => b.textContent === "已处理")[0];
    await act(async () => btn.click());
    expect(api).toHaveBeenCalledWith("/later/lt_1/handled", { method: "POST" });
    expect(host.querySelectorAll("[data-brief-marked=marked]")).toHaveLength(1);
    expect(host.querySelector("[data-brief-marked=marked]")?.textContent).toBe("已标记为已处理");
    expect([...host.querySelectorAll("button")].filter((b) => b.textContent === "已处理")).toHaveLength(1); // the other one is still there
  });

  // a row that names its chat opens it as a whole; Handled is the row's end control, as the trays' × (S16, one thing at the end)
  it("Handled takes a question that names its chat off the list from the row's end", async () => {
    const named = { id: "lt_9", title: "图标要不要换？", waited_s: 3600, machine_id: "box", session_id: "ag7" };
    draw(item(body({ later: [named], later_total: 1 })));
    const end = host.querySelector<HTMLButtonElement>('[data-digest-remove="later"]')!;
    expect(end.getAttribute("aria-label")).toBe(t("assistant-brief.later_done_row", { title: named.title }));
    expect([...host.querySelectorAll("button")].some((b) => b.textContent === "已处理")).toBe(false);
    await act(async () => end.click());
    expect(api).toHaveBeenCalledWith("/later/lt_9/handled", { method: "POST" });
    expect(host.querySelector("[data-brief-marked=marked]")?.textContent).toBe("已标记为已处理");
    expect(host.querySelector('[data-digest-remove="later"]')).toBeNull();
  });

  it("a question that is gone (409) says it was handled; another failure keeps the button for a retry", async () => {
    draw(item(body({ later: askedLater(), later_total: 2 })));
    api.mockRejectedValueOnce(new ApiError(409, "已经处理过了", {}));
    await act(async () => [...host.querySelectorAll("button")].filter((b) => b.textContent === "已处理")[0].click());
    expect(host.querySelector("[data-brief-marked=handled]")?.textContent).toBe("已处理过");

    draw(item(body({ later: askedLater(3), later_total: 2 }))); // other ids: a new row, not the one that was marked
    api.mockRejectedValueOnce(new ApiError(500, "boom", {}));
    await act(async () => [...host.querySelectorAll("button")].filter((b) => b.textContent === "已处理")[0].click());
    expect(host.querySelector("[data-brief-marked]")).toBeNull();
    expect([...host.querySelectorAll("button")].filter((b) => b.textContent === "已处理" && !b.disabled)).toHaveLength(2);
  });

  it("draws nothing for a body that is not one", () => {
    draw({ ...item(), body: undefined });
    expect(host.querySelector("[data-testid=brief-card]")).toBeNull();
    draw(item(body({ waiting: null, failed: "x", done: undefined, accept: 7 })));
    expect(host.querySelector("[data-testid=brief-card]")).not.toBeNull(); // lists it does not understand are empty ones
  });

  it("Accept posts the round it was made for, then shows the task as accepted", async () => {
    draw(item());
    const btn = [...host.querySelectorAll("button")].find((b) => b.textContent === "通过")!;
    await clickAccept(btn);
    expect(api).toHaveBeenCalledWith("/tasks/todo_v1/accept", { method: "POST", json: { asked_at: ASKED } });
    expect(host.querySelector("[data-brief-accepted=accepted]")?.textContent).toBe("已验收");
    expect([...host.querySelectorAll("button")].some((b) => b.textContent === "通过")).toBe(false);
  });

  it.each([200, 409])("keeps a settled round off a fresh mount after HTTP %i, outside the loaded to-dos", async (status) => {
    const row = { id: "archived", title: "Example", asked_at: ASKED };
    expect(getState().todos.some((todo) => todo.id === row.id)).toBe(false);
    draw(item(body({ accept: [row] })));
    if (status === 409) api.mockRejectedValueOnce(new ApiError(status, "Already handled", {}));
    await clickAccept([...rows("accept")[0].querySelectorAll("button")].find((b) => b.textContent === t("assistant-brief.accept"))!);
    expect(host.querySelector(`[data-brief-accepted=${status === 200 ? "accepted" : "handled"}]`)).not.toBeNull();

    act(() => root.unmount());
    root = createRoot(host);
    draw(item(body({ accept: [{ ...row, handled: true }] })));
    expect(host.querySelector("[data-brief-accepted=handled]")).not.toBeNull();
    expect(rows("accept")[0].querySelectorAll("button")).toHaveLength(1);
    expect(api.mock.calls.filter(([path, opts]) => path.endsWith("/accept") && opts.method === "POST")).toHaveLength(1);
  });

  it("follows only this manager's current ask and keeps a fresh round on a reopened task actionable", () => {
    const next = "2026-11-06T01:02:03.123456790Z";
    const row = { id: "rounds", title: "Example", asked_at: ASKED };
    const todo: Todo = { ...row, created_at: ASKED, updated_at: ASKED, ask: { asked_at: ASKED, verdict: "Verify" } };
    const before = getState().todos;
    // Pass: the row's button, or the answer row of an acceptance drawn as a card (card audit P1)
    const pass = () => rows("accept").map((r) => [...r.querySelectorAll<HTMLButtonElement>("button")].some((b) => (b.textContent === "通过" || b.dataset.testid === "accept-pass") && !b.disabled));
    try {
      act(() => updateTodoCache(() => ({ todos: [{ ...todo, manager: "other", ask: { asked_at: next, verdict: "Verify" } }, todo] })));
      draw(item(body({ accept: [row, { ...row, asked_at: next }] })));
      expect(pass()).toEqual([true, true]); // An older list cannot settle the fresh ask.
      act(() => putTodo({ ...todo, manager: defaultManager(), ask: undefined }));
      expect(pass()).toEqual([false, true]);
      act(() => putTodo({ ...todo, manager: defaultManager(), reopened_at: next, ask: { asked_at: next, verdict: "Verify" } }));
      expect(pass()).toEqual([false, true]);
    } finally {
      act(() => updateTodoCache(() => ({ todos: before })));
    }
  });

  it("draws an acceptance in the brief as a card: what it waits for, the question, Pass as an answer row (card audit P1)", () => {
    const row = { id: "card", title: "Example snapshots", asked_at: ASKED, verdict: "Added twelve snapshots" };
    const todo: Todo = { ...row, created_at: ASKED, updated_at: ASKED, ask: { asked_at: ASKED, verdict: "Added twelve snapshots" } };
    const before = getState().todos;
    try {
      act(() => putTodo(todo, true));
      draw(item(body({ accept: [row] })));
      const card = host.querySelector("[data-accept-card]")!;
      expect(card).not.toBeNull();
      expect(card.querySelector("[data-card-head]")?.textContent).toContain(t("assistant-brief.accept_card_word"));
      expect(card.querySelector("[data-card-head]")?.textContent).toContain("Example snapshots");
      expect(card.textContent).toContain(t("assistant-brief.accept_card_question"));
      expect(card.querySelector("[data-card-block]")?.textContent).toContain("Added twelve snapshots");
      const pass = card.querySelector<HTMLButtonElement>('[data-testid="accept-pass"]')!;
      expect(pass.textContent).toContain(t("assistant-brief.accept_card_pass_detail"));
      expect(pass.className).toContain("min-h-11");
      expect(card.textContent).toContain(t("assistant-brief.accept_card_look"));
    } finally {
      act(() => updateTodoCache(() => ({ todos: before })));
    }
  });

  it("keeps a personal Pass retryable while the final verification write is pending", () => {
    const row = { id: "verify", title: "Example", asked_at: ASKED };
    const todo: Todo = { ...row, created_at: ASKED, updated_at: ASKED, supervision: { supervisor: "example", state: "user_check" }, ask: { asked_at: ASKED, verdict: "Verify" } };
    const before = getState().todos;
    try {
      act(() => putTodo(todo, true));
      draw(item(body({ accept: [row] })));
      act(() => putTodo({ ...todo, ask: undefined }));
      expect(host.querySelector("[data-brief-accepted]")).toBeNull();
    } finally {
      act(() => updateTodoCache(() => ({ todos: before })));
    }
  });

  it("posts a historical round to the manager that supplied its conversation", async () => {
    const conversation = "other-brief";
    noteConversation(conversation, "other");
    try {
      draw({ ...item(), conversation });
      await clickAccept([...rows("accept")[0].querySelectorAll("button")].find((b) => b.textContent === t("assistant-brief.accept"))!);
      expect(api).toHaveBeenCalledWith("/tasks/todo_v1/accept", {
        method: "POST", headers: { "X-Persona-Manager": "other" }, json: { asked_at: ASKED },
      });
    } finally {
      noteConversation(conversation, undefined);
    }
  });

  it("says when the decision is recorded for the supervisor because no Agent can take it", async () => {
    api.mockResolvedValueOnce({ ok: true, delivered: "none" });
    drawDecision({ id: "todo_stopped", title: "Demo rollout", outcome: "decide", recommend: "Stage it", waited_s: 60, asked_at: ASKED });
    const take = [...rows("accept")[0].querySelectorAll("button")].find((b) => b.textContent === "采用推荐")!;
    await clickAccept(take);
    expect(host.querySelector("[data-brief-accepted=recorded]")?.textContent).toBe("已记录。没能送到 Agent，将由督办接手转交");
  });

  it("a round that is over (409) says it was handled; another failure keeps the button for a retry", async () => {
    draw(item());
    api.mockRejectedValueOnce(new ApiError(409, "已经处理过了", {}));
    await clickAccept([...host.querySelectorAll("button")].find((b) => b.textContent === "通过")!);
    expect(host.querySelector("[data-brief-accepted=handled]")?.textContent).toBe("已处理过");

    draw(item(body({ accept: [{ id: "todo_v2", title: "另一件", waited_s: 60, asked_at: ASKED }] })));
    api.mockRejectedValueOnce(new ApiError(500, "boom", {}));
    await clickAccept([...host.querySelectorAll("button")].find((b) => b.textContent === "通过")!);
    expect(host.querySelector("[data-brief-accepted]")).toBeNull();
    expect([...host.querySelectorAll("button")].some((b) => b.textContent === "通过" && !b.disabled)).toBe(true);
  });

  it("draws each row's verdict as the hub wrote it; a conclusion's button says Got it, a decision's takes the recommendation", async () => {
    const accept = [
      { id: "todo_v1", title: "改设置页", detail: "设置页多了一个开关", verdict: "✅ 做完了：已部署，按下面验收", waited_s: 60, asked_at: ASKED },
      { id: "todo_c1", title: "调研直连", verdict: "⛔ 做不了：对方接口不对外开放", outcome: "cannot", waited_s: 60, asked_at: ASKED },
      { id: "todo_d1", title: "上线方式", verdict: "🤔 要你拍板：先灰度还是直接全量", outcome: "decide", recommend: "先灰度 10%", waited_s: 60, asked_at: ASKED },
      { id: "todo_d2", title: "没推荐的", verdict: "🤔 要你拍板：用哪个库", outcome: "decide", waited_s: 60, asked_at: ASKED },
    ];
    draw(item(body({ accept })));
    const [deployed, cannot, decide, none] = rows("accept");
    expect(deployed.querySelector("[data-brief-verdict]")?.textContent).toBe("✅ 做完了：已部署，按下面验收");
    expect(deployed.textContent).toContain("设置页多了一个开关");
    expect([...deployed.querySelectorAll("button")].map((b) => b.textContent)).toContain("通过");
    expect(cannot.querySelector("[data-brief-verdict=cannot]")?.textContent).toBe("⛔ 做不了：对方接口不对外开放");
    expect([...cannot.querySelectorAll("button")].map((b) => b.textContent)).toContain("知道了");
    expect(decide.textContent).toContain("推荐：先灰度 10%");
    const take = [...decide.querySelectorAll("button")].find((b) => b.textContent === "采用推荐")!;
    await clickAccept(take);
    expect(api).toHaveBeenCalledWith("/tasks/todo_d1/accept", { method: "POST", json: { asked_at: ASKED } });
    expect(decide.querySelector("[data-brief-accepted=accepted]")?.textContent).toBe("已采用推荐方案");
    expect(none.textContent).toContain("用哪个库");
    expect([...none.querySelectorAll("button")].map((b) => b.textContent)).toEqual(["打开"]); // a historical snapshot cannot finish a newer run
    expect(host.textContent).not.toContain("直接完成");
  });

  it("preserves non-deployed verification verdicts and Pass action on brief accept rows", async () => {
    const accept = [
      { id: "todo_m1", title: "合入待部署", detail: "PR 已合并", verdict: "✅ 做完了：已合未部署，按下面验收", waited_s: 60, asked_at: ASKED },
      { id: "todo_n1", title: "本地文档更新", detail: "补齐说明", verdict: "✅ 做完了：请验收结果", waited_s: 60, asked_at: ASKED },
    ];
    draw(item(body({ accept })));
    const [merged, neutral] = rows("accept");
    expect(merged.querySelector("[data-brief-verdict]")?.textContent).toBe("✅ 做完了：已合未部署，按下面验收");
    expect(merged.textContent).not.toContain("已部署，按下面验收");
    expect(neutral.querySelector("[data-brief-verdict]")?.textContent).toBe("✅ 做完了：请验收结果");
    const pass = [...merged.querySelectorAll("button")].find((b) => b.textContent === "通过")!;
    await clickAccept(pass);
    expect(api).toHaveBeenCalledWith("/tasks/todo_m1/accept", { method: "POST", json: { asked_at: ASKED } });
  });

  it("offers direct completion in live Pending even without a recommendation", () => {
    drawDecision({ id: "todo_no_recommendation", title: "Synthetic decision", outcome: "decide", waited_s: 60, asked_at: ASKED });
    expect([...rows("accept")[0].querySelectorAll("button")].map((b) => b.textContent)).toEqual(["打开", "直接完成"]);
  });

  it("finishes a decision using PATCH only, then clears its ask and shows the completion receipt", async () => {
    const ask = { outcome: "decide" as const, verdict: "Choose the rollout", recommend: "Use a staged rollout", asked_at: ASKED };
    const todo = { id: "todo_finish", title: "Demo rollout", created_at: ASKED, updated_at: ASKED, ask };
    const before = getState().todos;
    getState().todos = [todo];
    const finished = { ...todo, done_at: ASKED, ask: undefined };
    // JSON omits cleared optional fields, as the hub does.
    api.mockImplementation(async (path, opts) => opts?.method === "PATCH" ? { todo: JSON.parse(JSON.stringify(finished)) } : path === "/todos" ? { todos: [finished] } : {});
    try {
      drawDecision({ ...todo, ...ask, waited_s: 60 });
      const buttons = [...rows("accept")[0].querySelectorAll("button")];
      expect(buttons.map((b) => b.textContent)).toEqual(["打开", "直接完成", "采用推荐"]);
      expect(buttons[1].classList).toContain("shadow-btn");
      expect(buttons[2].classList).toContain("bg-ink");
      await act(async () => buttons[1].click());
      // W2-S5a: direct completion PATCH is sent to the canonical /tasks item twin.
      expect(api.mock.calls.filter(([, opts]) => opts?.method && opts.method !== "GET")).toEqual([["/tasks/todo_finish", { method: "PATCH", json: { done: true } }]]);
      expect(getState().todos[0].done_at).toBe(ASKED);
      expect(getState().todos[0].ask).toBeUndefined();
      expect(host.querySelector("[data-brief-accepted=finished]")?.textContent).toBe("已完成，不再交由 Agent 处理");
      expect(toast).toHaveBeenCalledWith("已完成，不再交由 Agent 处理", "ok");
      expect([...rows("accept")[0].querySelectorAll("button")].map((b) => b.textContent)).toEqual(["打开"]);
    } finally {
      getState().todos = before;
    }
  });

  it("keeps both decision actions disabled during completion, rejects a mixed double-click, and lets a failure retry", async () => {
    drawDecision({ id: "todo_finish", title: "Demo rollout", outcome: "decide", recommend: "Stage it", waited_s: 60, asked_at: ASKED });
    let reject!: (e: unknown) => void;
    api.mockImplementationOnce(() => new Promise((_, fail) => { reject = fail; }));
    const buttons = [...rows("accept")[0].querySelectorAll("button")];
    act(() => { buttons[1].click(); buttons[2].click(); buttons[1].click(); });
    expect(api).toHaveBeenCalledTimes(1);
    expect(buttons[1].disabled).toBe(true);
    expect(buttons[2].disabled).toBe(true);
    await act(async () => reject(new ApiError(500, "Synthetic save failure", {})));
    expect(host.querySelector("[data-brief-accepted]")).toBeNull();
    expect(buttons[1].disabled).toBe(false);
    expect(buttons[2].disabled).toBe(false);
    expect(toast).toHaveBeenCalledWith(expect.stringContaining("Synthetic save failure"), "error");
    api.mockRejectedValueOnce(new ApiError(500, "Synthetic retry failure", {}));
    await act(async () => buttons[1].click());
    expect(api).toHaveBeenCalledTimes(2);
  });

  it("does not finish while recommendation delivery is in flight", async () => {
    drawDecision({ id: "todo_finish", title: "Demo rollout", outcome: "decide", recommend: "Stage it", waited_s: 60, asked_at: ASKED });
    api.mockImplementationOnce(() => new Promise(() => {}));
    const buttons = [...rows("accept")[0].querySelectorAll("button")];
    act(() => { buttons[2].click(); buttons[1].click(); });
    await vi.waitFor(() => expect(api.mock.calls).toEqual([["/tasks/todo_finish/accept", { method: "POST", json: { asked_at: ASKED } }]]));
    expect(buttons[1].disabled).toBe(true);
  });

  it("has no Accept button for a task that has no round to name", () => {
    draw(item(body({ accept: [{ id: "todo_v3", title: "没有轮次", waited_s: 60 }] })));
    expect([...host.querySelectorAll("button")].find((b) => b.textContent === "通过")?.disabled).toBe(true);
  });

  it("draws the week's recommended setup as the hub worded it, and only opens settings", () => {
    draw(item(body({ setup: [
      { id: "triage_wake", setting: "agents.triage.wake", count: 3, text: "Session triage, \"Wake on schedule\": 3 times …" },
      { id: "leaders", setting: "assistant.leaders", count: 12, minutes: 31, text: "Leader conversations: 12 of the main chat's rounds (31 min) …" },
    ] })));
    const setup = rows("setup");
    expect(setup.map((r) => r.querySelector("div")?.textContent)).toEqual([
      "Session triage, \"Wake on schedule\": 3 times …",
      "Leader conversations: 12 of the main chat's rounds (31 min) …",
    ]);
    // Only a mechanism with a settings page in this app gets a button, and the button calls nothing on the hub.
    expect(setup.map((r) => r.querySelectorAll("button").length)).toEqual([1, 0]);
    act(() => setup[0].querySelector("button")!.click());
    expect(api).not.toHaveBeenCalled();
    expect(location.search).toBe("?tab=persona");
  });

  it("opens the background supervisor's model purpose from the lower-tier line, and changes nothing", () => {
    draw(item(body({ setup: [
      { id: "supervisor_tier", setting: "assistant.supervise", count: 24, text: "A lower tier for the background supervisor: … 24 acceptances on big-model …" },
    ] })));
    const setup = rows("setup");
    expect(setup.map((r) => r.querySelector("div")?.textContent)).toEqual(["A lower tier for the background supervisor: … 24 acceptances on big-model …"]);
    expect(setup[0].querySelectorAll("button").length).toBe(1);
    act(() => setup[0].querySelector("button")!.click());
    expect(api).not.toHaveBeenCalled();
    expect(location.search).toBe("?tab=models&purpose=assistant.supervise");
  });

  it("has no setup section on a briefing without the block", () => {
    draw(item(body()));
    expect(rows("setup")).toEqual([]);
  });
});

// A row's meta line is "waited · nudged · from" and only text goes into it: a to-do's `ask.from` is an object (where the
// task came from), and a hub row's fields are not checked by TypeScript, so a field of another type once read
// "[object Object]" in the Needs you tray.
describe("a row's meta line", () => {
  const ASK: TodoAsk = {
    outcome: "decide", verdict: "🤔 要你拍板：旧接口留不留", recommend: "先合入", asked_at: ASKED,
    from: { conversation: conversationID("c1"), title: "发版群", main: true, at: ASKED, message: "今天能发吗", by_assistant: false, started_by: "me" },
  };

  it("never carries a to-do's ask.from into its accept row", () => {
    const row = askRow({ id: "todo_1", title: "检查 PR" }, ASK, Date.parse(ASKED) + 12.5 * 3_600_000);
    expect(row.from).toBeUndefined();
    drawDecision(row);
    const meta = host.querySelector("[data-brief-meta]")!.textContent!;
    expect(meta).toBe("已等待 12 小时 30 分");
    expect(host.textContent).not.toContain("[object Object]");
    expect(host.querySelector("[data-brief-recommend]")!.textContent).toContain("先合入");
  });

  it("drops a wire field that is not text before any row draws it", () => {
    const wire = body({
      accept: [{ id: "todo_v1", title: "改设置页", from: { conversation: "c1" }, detail: ["x"], verdict: 3, recommend: {}, waited_s: 60, nudged: {}, asked_at: ASKED }, { title: "no id" }, "nope"],
      waiting: [{ id: "ix1", title: "问题", from: 7, waited_s: "soon" }],
    });
    const got = briefBody(item(wire))!;
    expect(got.accept).toEqual([{ id: "todo_v1", title: "改设置页", waited_s: 60, asked_at: ASKED }]);
    expect(got.waiting).toEqual([{ id: "ix1", title: "问题", waited_s: 0 }]);
    draw(item(wire));
    expect(host.textContent).not.toContain("[object Object]");
  });

  // The tray of a web build from before #3403 drew `{ id, title, waited_s, ...todo.ask }`: the live row read
  // "已等 38 小时 3 分 · [object Object]" (#11794). That row does not compile any more; the tray builds it with askRow.
  it("cannot be handed a to-do's ask spread into a row: the live row's shape is a type error", () => {
    const waited_s = 38 * 3600 + 3 * 60;
    // @ts-expect-error -- ask.from is an object, BriefRow.from is text: spreading the ask into a row does not compile
    const spread: BriefRow = { id: "todo_ce", title: "搭 persona PR watcher", waited_s, ...ASK };
    expect(typeof spread.from).toBe("object");
    const row = askRow({ id: "todo_ce", title: "搭 persona PR watcher" }, ASK, Date.parse(ASKED) + waited_s * 1000);
    expect(meta(row)).toBe("已等待 38 小时 3 分");
    drawDecision(row);
    expect(host.querySelector("[data-brief-meta]")!.textContent).toBe("已等待 38 小时 3 分");
    expect(host.textContent).not.toContain("[object Object]");
  });

  it("keeps the fields a row is declared with", () => {
    const got = briefBody(item(body()))!;
    expect(got.waiting[0]).toEqual({ id: "ix1", title: "先发预发还是直接上线？", from: "来自 Agent「登录修复」", link: "https://hub.example/s/box/ag1", waited_s: 4800, nudged: true });
    // the chat a waiting or later row came from, which Open opens in the app (#12055)
    expect(briefBody(item(body({ waiting: [{ id: "ix2", title: "x", waited_s: 1, machine_id: "box", session_id: "ag1" }] })))!.waiting[0]).toMatchObject({ machine_id: "box", session_id: "ag1" });
    expect(briefBody(item(body({ waiting: [{ id: "ix3", title: "x", waited_s: 1, machine_id: 7, session_id: {} }] })))!.waiting[0]).toEqual({ id: "ix3", title: "x", waited_s: 1 });
  });
});

describe("NeedsYouBody open acceptance ask", () => {
  it("renders the active verification summary and PR in both the live tray and briefing", async () => {
    const summary = "Both routes have step-free access.";
    const link = "https://example.com/travel/routes/pull/7";
    const todo: Todo = {
      id: "trip", title: "Review the route", created_at: ASKED, updated_at: ASKED,
      supervision: { supervisor: "main", state: "user_check", reviews: [] },
      ask: { verdict: "Done: please verify the result", summary, link, asked_at: ASKED },
    };
    await import("./TaskDecision");
    await act(async () => {
      root.render(<NeedsYouBody item={{ kind: "task", key: "task:trip", todo, status: "needs_you", asks: [], countsOpen: true }} />);
    });
    await vi.waitFor(() => expect(host.querySelector("a")?.href).toBe(link));
    expect(host.textContent).toContain(summary);
    expect(host.querySelector("a")?.textContent).toBe("PR #7");
    draw(item(body({ accept: [{ id: todo.id, title: todo.title, detail: summary, evidence_link: link, asked_at: ASKED }] })));
    expect(host.querySelector('[data-brief-row="accept"] a')?.getAttribute("href")).toBe(link);
  });

  it("loads AcceptRow lazily through NeedsYouPart with row attributes and Accept action intact", async () => {
    const todo: Todo = {
      id: "todo_lazy_ask",
      title: "验证懒加载验收卡",
      created_at: ASKED,
      updated_at: ASKED,
      ask: { verdict: "✅ 做完了：请验收", asked_at: ASKED },
    };
    await import("./TaskDecision");
    await act(async () => {
      root.render(<NeedsYouBody item={{ kind: "task", key: "task:todo_lazy_ask", todo, status: "needs_you", asks: [], countsOpen: true }} />);
    });
    await vi.waitFor(async () => {
      await act(async () => { await Promise.resolve(); });
      expect(host.querySelector('[data-brief-row="accept"]')).not.toBeNull();
    });
    const wrap = host.querySelector<HTMLElement>('[data-needs-row="task:todo_lazy_ask"]')!;
    expect(wrap).not.toBeNull();
    expect(wrap.getAttribute("data-counts-open")).toBe("true");
    expect(wrap.textContent).toContain("验证懒加载验收卡");
    expect(wrap.textContent).toContain("✅ 做完了：请验收");
    const pass = [...wrap.querySelectorAll("button")].find((b) => b.textContent === "通过")!;
    await clickAccept(pass);
    expect(api).toHaveBeenCalledWith("/tasks/todo_lazy_ask/accept", { method: "POST", json: { asked_at: ASKED } });
    expect(wrap.querySelector("[data-brief-accepted=accepted]")?.textContent).toBe("已验收");
  });
});

it("keeps live-round evidence beside historical brief guards without exposing another round", async () => {
  const row = { id: "live-proof", title: "Review delivery", asked_at: ASKED };
  const url = "https://github.com/example/demo/pull/12";
  const todo: Todo = { ...row, created_at: ASKED, updated_at: ASKED,
    ask: { asked_at: ASKED, verdict: "Verify" },
    agents: [{ machine_id: "box", session_id: "worker", linked_at: ASKED }],
    pr_status: { url, state: "merged", draft: false, review: "approved", checks: "success", conflicts: false, checked_at: ASKED },
    supervision: { supervisor: "main", criteria: [{ criterion: "Delivery", state: "met", artifacts: [
      { kind: "file", machine_id: machineID("box"), path: "/tmp/report.html", label: "Report" },
      { kind: "image", machine_id: machineID("box"), path: "/tmp/screenshot.png", label: "Screenshot" },
      { kind: "pr", url },
    ] }] },
  };
  const before = getState().todos;
  try {
    act(() => updateTodoCache(() => ({ todos: [todo] })));
    await act(async () => root.render(<FeedLineView item={item(body({ accept: [row] }))} />));
    expect(host.querySelectorAll('[data-task-deliverables] [data-testid="acceptance-pr"]')).toHaveLength(1);
    expect(host.querySelector('[data-task-deliverables]')?.textContent).toContain("已合入");
    act(() => putTodo({ ...todo, ask: { asked_at: "2026-11-06T01:02:03.123456790Z", verdict: "New round" } }));
    expect(host.querySelector('[data-task-deliverables]')).toBeNull();
    expect(host.querySelector('[data-brief-accepted="handled"]')).not.toBeNull();
  } finally {
    act(() => updateTodoCache(() => ({ todos: before })));
  }
});

it.each([undefined, "done", "decide"] as const)("keeps every evidence link in a Brief conclusion for %s (#22595)", (outcome) => {
  const links = [{ label: "Preview", url: "https://example.com/preview" }, { label: "Report", url: "https://example.com/report" }];
  drawDecision({ id: "demo", title: "Review the plan", waited_s: 0, asked_at: ASKED, verdict: "Ready", outcome, links });
  expect([...host.querySelectorAll<HTMLAnchorElement>("a[data-decision-link]")].map(a => [a.textContent, a.href])).toEqual(links.map(link => [link.label, link.url]));
});

it("renders both canonical links from a stored serialized briefing", () => {
  const links = [{ label: "Search change", url: "https://example.com/search" }, { label: "API change", url: "https://example.com/api" }];
  draw(item(body({ waiting: [], failed: [], done: [], accept: [{ id: "stored-links", title: "Review changes", waited_s: 0, asked_at: ASKED, verdict: "Ready", links }] })));
  expect([...host.querySelectorAll<HTMLAnchorElement>("a[data-decision-link]")].map(a => [a.textContent?.trim(), a.href])).toEqual(links.map(link => [link.label, link.url]));
});
