// @vitest-environment jsdom
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { getFeedState, loadFeed, type FeedItem, type TaskPlan } from "../../lib/feed";
import { machineID } from "../../lib/ids-wire";
import { loadPages } from "../../lib/lazy-page";
import { writeVerifyDrawer } from "../../lib/labs";
import { closePanel, getPanel } from "../../lib/panel";
import { getState, reset, refresh, refreshTodos } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Session } from "../../lib/types";
import { DirectionCountsText } from "../DirectionMarks";
import { AssistantActionBar } from "./Tasks";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
beforeAll(() => loadPages(), 60_000);

const at = "2026-11-25T13:00:00Z";
const now = new Date("2026-11-25T13:20:00Z");
const conversation = "main-chat";

let todos: Todo[];
let sessions: Session[];
let host: HTMLDivElement;
let root: Root;
let calls: { url: string; method: string }[];

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(now);
  calls = [];
  todos = [];
  sessions = [];
  const plan: TaskPlan = { id: "p1", conversation, state: "started", created_at: at, tasks: [] };
  const feed: FeedItem[] = [];
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const path = String(url);
    calls.push({ url: path, method: init?.method ?? "GET" });
    if (init?.method === "POST" || init?.method === "PATCH") {
      return new Response(JSON.stringify({ ok: true, todo: { ...(todos[0] ?? {}), done_at: now.toISOString() } }), { headers: { "Content-Type": "application/json" } });
    }
    const body = path.includes("/push/ln-mode") ? { enabled: false }
      : path.includes("/feed") ? { items: feed, plans: { [plan.id]: plan }, task_cards: [] }
      : path.includes("/todos") ? { todos }
      : path.includes("/sessions") ? { sessions }
      : path.includes("/interactions") ? { interactions: [] }
      : /\/assistant(\?|$)/.test(path) ? { machine_id: "hub", main: conversation, conversations: [] }
      : {};
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  vi.useRealTimers();
  act(() => root.unmount());
  host.remove();
  closePanel();
  localStorage.clear();
  reset();
  delete getFeedState().feeds[conversation];
  delete getFeedState().taskCards[conversation];
  vi.unstubAllGlobals();
});

const entry = (key: string) => host.querySelector<HTMLButtonElement>(`[data-assistant-actionbar] [data-tray-entry="${key}"]`);

describe("To verify (user_check) visual layering and one-click Pass", () => {
  it("keeps user_check in calm To verify capsule with one-click Accept/Pass and leaves red Needs you at 0", async () => {
    todos = [
      {
        id: "uc-ask",
        title: "Read-only investigation A",
        origin: conversation,
        created_at: at,
        updated_at: at,
        agents: [{ machine_id: "m", session_id: "s1", linked_at: at }],
        supervision: { supervisor: "lead-a", state: "user_check", reviews: [{ at, verdict: "accepted", note: "Findings ready" }] },
        ask: { outcome: "done", verdict: "Findings ready", asked_at: at },
        view: { phase: "ready", section: "just_finished", reason: "finished_unseen", rank: 0 },
      },
      {
        id: "uc-no-ask",
        title: "Read-only investigation B",
        origin: conversation,
        created_at: at,
        updated_at: at,
        agents: [{ machine_id: "m", session_id: "s1", linked_at: at }],
        supervision: { supervisor: "lead-a", state: "user_check", reviews: [{ at, verdict: "accepted", note: "Summary verified" }] },
        view: { phase: "ready", section: "just_finished", reason: "finished_unseen", rank: 0 },
      },
      {
        id: "sup-503",
        title: "Supervised 503 task",
        origin: conversation,
        created_at: at,
        updated_at: at,
        agents: [{ machine_id: "m", session_id: "s-err", linked_at: at }],
        supervision: { supervisor: "lead-a", state: "", reviews: [] },
        view: { phase: "working", section: "working", reason: "persona_working", rank: 0 },
      },
    ];
    sessions = [
      { machine_id: "m", session_id: "s1", title: "Done run", cwd: "/app", state: "idle", status: "idle", updated_at: at },
      { machine_id: "m", session_id: "s-err", title: "503 run", cwd: "/app", state: "idle", status: "idle", updated_at: at, turn_error: "503 Service Unavailable", turn_error_kind: "transient" },
    ];

    await act(async () => {
      await refresh();
      await loadFeed(conversation);
      await refreshTodos();
    });
    act(() => root.render(<StrictMode><AssistantActionBar conversation={conversation} /></StrictMode>));

    // Red Needs you has 0 items; To verify has 2 items in calm non-attention styling.
    expect(entry("needs")?.textContent).toBe(t("lib-state-labels.needs_you"));
    const verifyBtn = entry("verify");
    expect(verifyBtn).not.toBeNull();
    expect(verifyBtn!.textContent).toBe(`${t("assistant-tasks.tray_verify")}2`);
    expect(verifyBtn!.querySelector(".bg-status-needs")).toBeNull();
    expect(verifyBtn!.querySelector(".bg-orange")).not.toBeNull();

    // Opening To verify shows both rows cleanly without red attention text, and expanding exposes one-click actions.
    act(() => verifyBtn!.click());
    const tray = host.querySelector("[data-tray-verify]")!;
    expect(tray).not.toBeNull();
    expect(host.querySelector("[data-verify-drawer-preview]")).toBeNull();
    expect(tray.closest(".assistant-action-tray")?.querySelector("[data-tray-list]")).not.toBeNull();
    expect(tray.querySelector(".text-status-needs-ink")).toBeNull();
    const rows = [...tray.querySelectorAll<HTMLButtonElement>("button[data-needs-row]")];
    expect(rows).toHaveLength(2);

    // Expand uc-ask -> AcceptRow one-click action. Current main loads the acceptance card through the lazy
    // NeedsYouPart (TaskDecision) chunk, so resolve it and poll until the accept row commits.
    await act(async () => {
      rows[0].click();
      await import("./TaskDecision");
    });
    await expect.poll(() => tray.querySelectorAll('[data-brief-row="accept"]')).toHaveLength(1);
    expect(tray.querySelector('[data-tray-accept-actions] button')).not.toBeNull();

    // Expand uc-no-ask -> VerifyPassRow one-click Pass button
    await act(async () => { rows[1].click(); });
    const passBtn = [...tray.querySelectorAll<HTMLButtonElement>('[data-verify-pass-row="uc-no-ask"] [data-verify-pass-actions] button')].find((b) => b.textContent === t("assistant-tasks.verify_pass"));
    expect(passBtn).toBeTruthy();
    await act(async () => passBtn!.click());
    // W2-S5a: one-click Pass PATCH targets the canonical /tasks item twin.
    expect(calls.some((c) => c.method === "PATCH" && c.url.includes("/tasks/uc-no-ask"))).toBe(true);
  });

  it("previews the result before collapsed checks and keeps the decision footer in the drawer", async () => {
    const criteria = ["The report opens on a phone.", "A preview is ready.", "The old report remains available."];
    const pr = "https://github.com/example/report/pull/42";
    const deployment = "https://example.com/report-preview";
    const evidence = "https://example.com/report-notes";
    const moreEvidence = "https://example.com/report-supplement";
    todos = [{
      id: "preview",
      title: "Weekly report",
      origin: conversation,
      created_at: at,
      updated_at: at,
      agents: [{ machine_id: "m", session_id: "s1", linked_at: at }],
      supervision: {
        supervisor: conversation,
        state: "user_check",
        done_when: criteria,
        reviews: [{ at, verdict: "accepted", note: "The **weekly report** is ready. It opens on phones. This third sentence stays in the task panel." }],
        criteria: [{
          criterion: criteria[0],
          state: "met",
          artifacts: [
            { kind: "image", label: "Report screenshot", machine_id: machineID("m"), path: "/tmp/report.png" },
            { kind: "pr", label: "Report changes", url: pr, observed_state: "merged" },
            { kind: "deploy", label: "Live preview", url: deployment },
          ],
        }],
      },
      ask: { verdict: "Report ready", asked_at: at, link: evidence, links: [{ label: "Notes", url: evidence }, { label: "Supplement", url: moreEvidence }] },
      view: { phase: "ready", section: "just_finished", reason: "finished_unseen", rank: 0 },
    }];
    await act(async () => {
      await refresh();
      await loadFeed(conversation);
      await refreshTodos();
    });
    Object.assign(getState(), { features: ["todo_criterion_review"] });
    act(() => root.render(<AssistantActionBar conversation={conversation} />));
    act(() => entry("verify")!.click());
    expect(host.querySelector("[data-verify-drawer-preview]")).toBeNull();
    await act(async () => {
      writeVerifyDrawer(true);
      await import("./VerifyDrawer");
    });
    const preview = host.querySelector("[data-verify-drawer-preview]")!;
    await expect.poll(() => preview.querySelector("[data-verify-drawer-summary]")).not.toBeNull();
    expect(Array.from(preview.querySelectorAll("[data-verify-drawer-summary] p"), (line) => line.textContent))
      .toEqual(["The weekly report is ready.", "It opens on phones."]);
    expect(preview.querySelector('[data-task-deliverables] a[href="' + pr + '"]')).not.toBeNull();
    expect(preview.querySelector('[data-task-deliverables] a[href="' + deployment + '"]')).not.toBeNull();
    const disclosure = preview.querySelector<HTMLButtonElement>("[data-verify-drawer-checks] button")!;
    expect(disclosure.textContent).toContain("View 3 verification checks");
    expect(disclosure.textContent).toContain("1/3 satisfied");
    expect(disclosure.getAttribute("aria-expanded")).toBe("false");
    expect(preview.textContent).not.toContain(criteria[0]);
    act(() => disclosure.click());
    expect(disclosure.getAttribute("aria-expanded")).toBe("true");
    expect(preview.textContent).toContain(criteria[0]);
    act(() => disclosure.click());
    expect(disclosure.getAttribute("aria-expanded")).toBe("false");

    const scroller = preview.querySelector("[data-verify-drawer-scroll]")!;
    const footer = scroller.querySelector("[data-verify-drawer-actions]")!;
    expect(footer.classList.contains("sticky")).toBe(true);
    expect(footer.classList.contains("bottom-0")).toBe(true);
    const footerStart = footer.querySelector("[data-verify-drawer-footer-start]")!;
    expect(Array.from(footerStart.querySelectorAll("a"), (a) => a.getAttribute("href"))).toEqual([evidence, moreEvidence]);
    expect(footerStart.querySelector("button")?.textContent).toBe(t("assistant-taskpanel.follow_up"));
    expect(Array.from(footer.querySelectorAll("button"), (button) => button.textContent)).toEqual([t("assistant-taskpanel.follow_up"), "Pass", "Return"]);
    expect(scroller.firstElementChild?.querySelector(`a[href="${evidence}"]`)).toBeNull();
    expect(scroller.firstElementChild?.textContent).not.toContain(t("assistant-taskpanel.follow_up"));

    const thumbnail = preview.querySelector<HTMLButtonElement>("[data-task-deliverables] button:has(img)")!;
    vi.stubGlobal("ResizeObserver", class {
      observe() {}
      disconnect() {}
    });
    await act(async () => {
      thumbnail.click();
      await import("../chat/ImageViewer");
    });
    await expect.poll(() => document.querySelector('[role="dialog"][aria-label="Report screenshot"]')).not.toBeNull();
    const closeViewer = document.querySelector<HTMLButtonElement>(`[role="dialog"] button[aria-label="${t("chat-imageviewer.close")}"]`)!;
    act(() => closeViewer.click());
    act(() => writeVerifyDrawer(false));
    expect(host.querySelector("[data-verify-drawer-preview]")).toBeNull();
    await act(async () => writeVerifyDrawer(true));
    const expand = [...host.querySelectorAll("button")].find((button) => button.textContent === "Expand side panel")!;
    act(() => expand.click());
    expect(getPanel()).toMatchObject({ kind: "task", todo: "preview" });
    expect(host.querySelector("[data-verify-drawer-preview]")).toBeNull();
  });

  it("renders DirectionCountsText with red Needs you and calm secondary To verify separately", () => {
    act(() => root.render(
      <div>
        <div data-case="verify-only"><DirectionCountsText direction={{ running: false, counts: { working: 1, needs_you: 0, stuck: 0, review: 6, user_check: 6 } }} /></div>
        <div data-case="mixed"><DirectionCountsText direction={{ running: true, counts: { working: 1, needs_you: 1, stuck: 0, review: 6, user_check: 6 } }} /></div>
      </div>,
    ));

    const verifyOnly = host.querySelector('[data-case="verify-only"]')!;
    expect(verifyOnly.textContent).toContain(t("sidebar.leader_user_check", { count: 6 }));
    expect(verifyOnly.textContent).not.toContain(t("sidebar.leader_needs_you", { count: 1 }));
    expect(verifyOnly.querySelector(".text-status-needs-ink")).toBeNull();

    const mixed = host.querySelector('[data-case="mixed"]')!;
    expect(mixed.querySelector(".text-status-needs-ink")?.textContent).toBe(t("sidebar.leader_needs_you", { count: 1 }));
    expect(mixed.querySelector("[data-direction-user-check]")?.textContent).toBe(t("sidebar.leader_user_check", { count: 6 }));
  });
});
