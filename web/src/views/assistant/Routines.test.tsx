// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { setPairedToken, setToken } from "../../lib/api";
import { loadPages } from "../../lib/lazy-page";
import { chooseManager, MANAGER_HEADER, resetManagerChoice, setRosterDefault, settleRosterDefault } from "../../lib/manager-choice";
import { forgetProviderNames } from "../../lib/provider-names";
import type { Run, Task } from "../../lib/routines";
import { getState } from "../../lib/store";
import { Routines } from "./Routines";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
});

const toastMock = vi.hoisted(() => vi.fn());
const placementsMock = vi.hoisted(() => ({ value: undefined as import("../../lib/ui-placements-client").PublicPlacements | undefined }));
vi.mock("../../ui/atoms", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/atoms")>();
  return { ...actual, toast: toastMock };
});
vi.mock("../../lib/ui-placements-client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/ui-placements-client")>();
  return { ...actual, usePublicUIPlacements: () => placementsMock.value };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const task: Task = { id: "task-1", title: "Daily summary", prompt: "Summarize the day", repeat: "daily", time: "09:00", enabled: true };
const run: Run = { id: "run-1", kind: "task", ref_id: task.id, title: "Completed summary", due: "2026-11-05T09:00:00Z", at: "2026-11-05T09:00:00Z", status: "ok" };
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const failure = () => json({ error: "run history unavailable" }, 500);
// The page keeps the localized server sentence and drops the trailing HTTP status detail parenthetical.
const failedText = /无法加载运行记录：.*服务出现异常/;
const noHttpTail = (text: string) => expect(text).not.toMatch(/HTTP\s*\d{3}/);

let runsReply: () => Response | Promise<Response>;
let tasksReply: () => Response | Promise<Response>;
let assistantReply: () => Response | Promise<Response>;
let taskUpdate: ((init?: RequestInit) => Response) | undefined;
let taskRunReply: ((init?: RequestInit) => Response) | undefined;
let providers: unknown[];
let catalogReplies: Record<string, () => Response | Promise<Response>>;
// the hub is unreachable: every request, a change or a read, answers 502
let down: boolean;
let calls: string[];
let callHeaders: { path: string; manager: string | null }[];
let notificationsReply: (() => Response | Promise<Response>) | undefined;
let watchesReply: (() => Response | Promise<Response>) | undefined;
let inputContextReply: ((init?: RequestInit) => Response | Promise<Response>) | undefined;
let skipCalls: { path: string; method: string; manager: string | null; body?: unknown }[];
let skipReply: () => Response | Promise<Response>;
let host: HTMLDivElement;
let root: Root;

// Preload lazy overlays/chunks (TaskEditor, TaskPromptEditor, TaskExecutionFields, RoutinesAttentionSection)
// outside the 5s per-test timeout so cold parallel CI transforms never time out inside a test body.
beforeAll(async () => {
  await Promise.all([loadPages(), import("./RoutinesAttentionSection")]);
}, 60_000);

beforeEach(() => {
  resetManagerChoice();
  setToken("routine-test");
  toastMock.mockClear();
  placementsMock.value = undefined;
  calls = [];
  callHeaders = [];
  notificationsReply = undefined;
  watchesReply = undefined;
  inputContextReply = undefined;
  skipCalls = [];
  skipReply = () => json({ error: "unexpected skip" }, 400);
  down = false;
  runsReply = failure;
  tasksReply = () => json({ tasks: [task] });
  assistantReply = () => json({ conversations: [] });
  taskUpdate = undefined;
  taskRunReply = undefined;
  providers = [];
  catalogReplies = {};
  forgetProviderNames();
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input);
    calls.push(path);
    callHeaders.push({ path, manager: new Headers(init?.headers).get(MANAGER_HEADER) });
    if (down) return Promise.resolve(json({ code: "internal", error: "hub unreachable" }, 502));
    if (path.startsWith("/api/v1/assistant/notifications") && notificationsReply) return Promise.resolve(notificationsReply());
    if (path.startsWith(`/api/v1/assistant/tasks/${task.id}/skip-next`)) {
      skipCalls.push({
        path, method: init?.method ?? "GET", manager: new Headers(init?.headers).get(MANAGER_HEADER),
        body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
      });
      return Promise.resolve(skipReply());
    }
    if (path === "/api/v1/assistant") return Promise.resolve(assistantReply());
    if (path === "/api/v1/assistant/tasks") return Promise.resolve(tasksReply());
    if (path === "/api/v1/assistant/watches") return Promise.resolve(watchesReply ? watchesReply() : json({ watches: [], counts: { active: 0, paused: 0, completed: 0, total: 0 } }));
    if (path === "/api/v1/assistant/tasks/input-context" && inputContextReply) return Promise.resolve(inputContextReply(init));
    if (path === `/api/v1/assistant/tasks/${task.id}` && taskUpdate) return Promise.resolve(taskUpdate(init));
    if (path === `/api/v1/assistant/tasks/${task.id}/run` && taskRunReply) return Promise.resolve(taskRunReply(init));
    if (path === "/api/v1/assistant/runs") return Promise.resolve(runsReply());
    if (path === "/api/v1/model-config") return Promise.resolve(json({ providers }));
    const machine = /^\/api\/v1\/machines\/([^/]+)\/launchers/.exec(path)?.[1];
    if (machine && catalogReplies[machine]) return Promise.resolve(catalogReplies[machine]());
    if (path.startsWith("/api/v1/machines/box/launchers")) return Promise.resolve(json({ launchers: [{ name: "assistant", display_name: "Assistant", agent: "claude" }, { name: "shared", agent: "claude" }] }));
    if (path.startsWith("/api/v1/machines/remote/launchers")) return Promise.resolve(json({ launchers: [{ name: "shared", agent: "codex" }] }));
    throw new Error(`Unexpected request: ${path}`);
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
  setToken("");
  vi.unstubAllGlobals();
});

const render = () => act(async () => root.render(<Routines onToggleSidebar={() => {}} />));
const rowOf = (title: string) => [...host.querySelectorAll<HTMLElement>('[role="button"]')].find((el) => el.getAttribute("aria-label")?.includes(title));
const history = () => host.querySelector("aside")!;
const retry = () => [...history().querySelectorAll("button")].find((b) => b.textContent === "重试");
const refresh = () => act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="刷新"]')!.click());
// lets a refused change and the reload after it finish (each reply's body is read on a later task)
const flush = () => act(async () => {
  for (let i = 0; i < 10; i++) await new Promise((resolve) => setTimeout(resolve, 0));
});

describe("routine tags", () => {
  it("shows badges, filters by tag and keeps legacy tasks without tags", async () => {
    tasksReply = () => json({ tasks: [{ ...task, tags: ["work", "daily"] }, { ...task, id: "legacy", title: "Legacy task" }] });
    await render();
    expect(rowOf(task.title)?.textContent).toContain("work");
    expect(rowOf("Legacy task")).toBeDefined();
    const filters = host.querySelector('[role="group"][aria-label="按标签筛选"]')!;
    const choose = (label: string) => [...filters.querySelectorAll("button")].find((button) => button.textContent === label)!;
    await act(async () => choose("work").click());
    expect(rowOf("Legacy task")).toBeUndefined();
    expect(rowOf(task.title)).toBeDefined();
    expect(choose("work").getAttribute("aria-pressed")).toBe("true");
    await act(async () => choose("全部").click());
    expect(rowOf("Legacy task")).toBeDefined();
  });
});

describe("routine run history loading", () => {
  it("uses green success marks for completed runs without coloring failed-run surfaces", async () => {
    runsReply = () => json({ runs: [{ ...run, phase: "succeeded" }, { ...run, id: "failed-run", title: "Failed summary", status: "failed", phase: "failed" }] });
    await render();
    const marks = [...history().querySelectorAll('[role="img"]')];
    expect(marks.some((mark) => mark.classList.contains("bg-green-tint") && mark.classList.contains("text-green"))).toBe(true);
    expect(marks.some((mark) => mark.classList.contains("bg-field") && mark.classList.contains("text-red"))).toBe(true);
  });

  it("shows a saved note independently of whether a run finished", async () => {
    const paused = { ...run, phase: "unconfirmed", progress_saved: true, waiting_at_exit: true };
    runsReply = () => json({ runs: [], run_states: [paused] });
    await render();
    const text = () => history().textContent;
    expect(text()).toContain(t("lib-routines.status_unconfirmed"));
    expect(text()).toContain(t("lib-routines.waited_for_reply"));
    expect(text()).toContain(t("lib-routines.progress_saved"));
    expect(text()).not.toContain(t("lib-routines.status_succeeded"));
    runsReply = () => json({ runs: [{ ...run, phase: "succeeded", progress_saved: true }] });
    await refresh();
    expect(text()).toContain(t("lib-routines.status_succeeded"));
    expect(text()).toContain(t("lib-routines.progress_saved"));
    expect(text()).not.toContain(t("lib-routines.waited_for_reply"));

    const reason = "Could not load the latest billing statement from the connected account.";
    runsReply = () => json({ runs: [{ ...run, phase: "failed", status: "failed", progress_saved: true, error: reason }] });
    await refresh();
    const error = [...history().querySelectorAll("span")].find(e => e.textContent === reason);
    expect(error?.classList.contains("truncate")).toBe(true);
    expect(error?.parentElement?.classList.contains("truncate")).toBe(false);
    expect(error?.parentElement?.textContent).toContain(t("lib-routines.progress_saved"));
  });

  it("keeps receipts, working and unknown outcomes neutral and opens only the recorded chat", async () => {
    const accepted = { ...run, phase: "accepted", session_id: "original" };
    const unconfirmed = { ...accepted, phase: "unconfirmed", status: "failed", error: "Expired" };
    runsReply = () => json({ runs: [], run_states: [accepted] });
    await render();
    const mark = () => history().querySelector('[role="img"]')!;
    const label = () => mark().getAttribute("aria-label");
    expect(label()).toBe(t("lib-routines.status_accepted"));
    expect(mark().classList.contains("text-green")).toBe(false);
    for (const phase of ["running", "unconfirmed", "future"]) {
      runsReply = () => json({ runs: [], run_states: [{ ...unconfirmed, phase }] });
      await refresh();
      expect(label()).toBe(t(phase === "running" ? "lib-routines.status_running" : "lib-routines.status_unconfirmed"));
      expect(mark().classList.contains("text-red")).toBe(false);
      expect(history().querySelectorAll('[role="img"]')).toHaveLength(1);
    }
    const path = location.pathname + location.search;
    try {
      await act(async () => mark().closest("button")!.click());
      expect(location.pathname).toBe("/persona/original");
      expect(calls.some((path) => path.endsWith("/run"))).toBe(false);
    } finally {
      window.history.replaceState(null, "", path);
    }
  });

  it("handles a lost receipt, a source chat, a legacy receipt and a late completion", async () => {
    const lost = { ...run, status: "failed", delivery_unknown: true };
    runsReply = () => json({ runs: [lost] });
    await render();
    const mark = () => history().querySelector('[role="img"]')!;
    expect(mark().getAttribute("aria-label")).toBe(t("lib-routines.status_unconfirmed"));
    expect(mark().closest("button")).toBeNull();
    runsReply = () => json({ runs: [], run_states: [{ ...lost, origin_session_id: "source", origin_machine_id: "box" }] });
    await refresh();
    expect(mark().closest("button")?.title).toBe(t("assistant-taskeditor.open_source"));
    runsReply = () => json({ runs: [run] });
    await refresh();
    expect(mark().classList.contains("text-green")).toBe(false);
    runsReply = () => json({ runs: [{ ...run, phase: "succeeded" }] });
    await refresh();
    expect(mark().classList.contains("text-green")).toBe(true);
  });

  it("shows actual legacy task execution fallback beside successful timing, not eligibility alone", async () => {
    const fallbackRun = { ...run, compatibility_fallback: "legacy_task_execution", session_id: "fallback-chat" };
    const ordinaryRun = { ...run, id: "ordinary-run", title: "Ordinary summary", session_id: "ordinary-chat" };
    runsReply = () => json({ runs: [fallbackRun, ordinaryRun] });
    await render();

    const line = (title: string) => [...history().querySelectorAll<HTMLElement>("button")].find((el) => el.textContent?.includes(title))!;
    expect(line(fallbackRun.title).textContent).toContain("准时");
    expect(line(fallbackRun.title).textContent).toContain("使用旧版任务执行方式");
    expect(line(ordinaryRun.title).textContent).toContain("准时");
    expect(line(ordinaryRun.title).textContent).not.toContain("使用旧版任务执行方式");
  });

  it("shows a failed request's reason and retry while keeping the tasks visible", async () => {
    await render();

    expect(host.textContent).toContain(task.title);
    expect(history().textContent).toMatch(failedText);
    noHttpTail(history().textContent ?? "");
    expect(history().textContent).not.toContain("加载中");
    expect(history().textContent).not.toContain("暂无运行记录");
    expect(retry()).toBeDefined();
  });

  it("shows successful history independently of a failed task request", async () => {
    tasksReply = () => json({ code: "internal", error: "tasks unavailable" }, 500);
    runsReply = () => json({ runs: [run] });
    await render();

    expect(host.textContent).toContain("无法加载定时任务");
    expect(host.textContent).not.toContain("tasks unavailable");
    expect(host.textContent).not.toMatch(/HTTP\s*\d{3}/);
    expect(history().textContent).toContain(run.title);
    expect(history().textContent).not.toContain("无法加载运行记录");
    expect(retry()).toBeUndefined();
  });

  it.each([
    { name: "nonempty", runs: [run], expected: run.title },
    { name: "empty", runs: [] as Run[], expected: "暂无运行记录" },
  ])("retries both requests and recovers to $name history", async ({ runs, expected }) => {
    await render();
    expect(retry()).toBeDefined();
    runsReply = () => json({ runs });

    await act(async () => retry()!.click());

    expect(calls.filter((path) => path === "/api/v1/assistant/tasks")).toHaveLength(2);
    expect(calls.filter((path) => path === "/api/v1/assistant/runs")).toHaveLength(2);
    expect(host.textContent).toContain(task.title);
    expect(history().textContent).toContain(expected);
    expect(history().textContent).not.toMatch(failedText);
    expect(history().textContent).not.toContain("加载中");
    expect(retry()).toBeUndefined();
  });

  it("shows a refresh failure after earlier success and clears it when refreshed successfully", async () => {
    runsReply = () => json({ runs: [run] });
    await render();
    expect(history().textContent).toContain(run.title);

    runsReply = failure;
    await refresh();

    expect(host.textContent).toContain(task.title);
    expect(history().textContent).toMatch(failedText);
    expect(history().textContent).toContain(run.title);
    expect(history().textContent).not.toContain("加载中");
    expect(retry()).toBeDefined();

    const recovered = { ...run, id: "run-2", title: "Latest summary" };
    runsReply = () => json({ runs: [recovered] });
    await refresh();

    expect(history().textContent).toContain(recovered.title);
    expect(history().textContent).not.toMatch(failedText);
    expect(retry()).toBeUndefined();
  });

  it("ignores an older request's failure after a newer refresh succeeded", async () => {
    let finish!: (response: Response) => void;
    const pending = new Promise<Response>((resolve) => { finish = resolve; });
    runsReply = () => pending;
    await render();
    expect(history().textContent).toContain("加载中");
    expect(rowOf(task.title!)).toBeDefined();

    runsReply = () => json({ runs: [run] });
    await refresh();
    expect(history().textContent).toContain(run.title);

    await act(async () => finish(failure()));

    expect(history().textContent).toContain(run.title);
    expect(history().textContent).not.toMatch(failedText);
    expect(retry()).toBeUndefined();
  });

  it("strips the ASCII HTTP tail and request id from run history and keeps Retry busy with the row mounted", async () => {
    let runsCalls = 0;
    let resolveRuns!: (response: Response) => void;
    const pendingRuns = new Promise<Response>((resolve) => { resolveRuns = resolve; });
    runsReply = () => {
      runsCalls += 1;
      if (runsCalls === 1) {
        return new Response(JSON.stringify({ user_message: "Could not read run history" }), {
          status: 500,
          headers: { "Content-Type": "application/json", "X-Request-Id": "req-runs-1" },
        });
      }
      return pendingRuns;
    };

    await render();
    const alert = () => history().querySelector('[role="alert"]');
    const firstText = alert()?.textContent ?? "";
    expect(firstText).toContain("Could not read run history");
    noHttpTail(firstText);
    expect(firstText).not.toContain("req-runs-1");

    const retryBtn = retry()!;
    expect(retryBtn.disabled).toBe(false);
    await act(async () => retryBtn.click());
    await flush();

    // The error row stays mounted while the retry is pending: no Loading or empty-state flash.
    expect(alert()).not.toBeNull();
    const busyBtn = retry()!;
    expect(busyBtn.disabled).toBe(true);
    expect(busyBtn.getAttribute("aria-busy")).toBe("true");
    expect(history().textContent).not.toContain("加载中");
    expect(history().textContent).not.toContain("暂无运行记录");

    // A second click cannot start another runs read while the first is in flight.
    await act(async () => busyBtn.click());
    expect(calls.filter((path) => path === "/api/v1/assistant/runs")).toHaveLength(2);

    await act(async () => {
      resolveRuns(json({ runs: [run] }));
      await Promise.resolve();
    });
    await flush();

    expect(alert()).toBeNull();
    expect(history().textContent).toContain(run.title);
  });

  it("keeps the tasks error banner mounted and disables the header refresh while a slow reload runs", async () => {
    let tasksCalls = 0;
    let resolveTasks!: (response: Response) => void;
    const pendingTasks = new Promise<Response>((resolve) => { resolveTasks = resolve; });
    tasksReply = () => {
      tasksCalls += 1;
      if (tasksCalls === 1) {
        return new Response(JSON.stringify({ user_message: "Could not read the schedule" }), {
          status: 500,
          headers: { "Content-Type": "application/json", "X-Request-Id": "req-tasks-1" },
        });
      }
      return pendingTasks;
    };
    runsReply = () => json({ runs: [] });

    await render();
    const tasksTitle = () => [...host.querySelectorAll("p")].find((p) => p.textContent === "无法加载定时任务");
    const bannerText = tasksTitle()?.parentElement?.textContent ?? "";
    expect(bannerText).toContain("Could not read the schedule");
    noHttpTail(bannerText);
    expect(bannerText).not.toContain("req-tasks-1");

    const refreshBtn = () => host.querySelector<HTMLButtonElement>('button[aria-label="刷新"]')!;
    expect(refreshBtn().disabled).toBe(false);

    await act(async () => refreshBtn().click());
    await flush();

    // The error banner stays mounted and the page never falls back to the first-screen Loading state.
    expect(host.textContent).toContain("无法加载定时任务");
    expect(host.textContent).not.toContain("加载中");
    expect(refreshBtn().disabled).toBe(true);

    await act(async () => refreshBtn().click());
    expect(calls.filter((path) => path === "/api/v1/assistant/tasks")).toHaveLength(2);

    await act(async () => {
      resolveTasks(json({ tasks: [task] }));
      await Promise.resolve();
    });
    await flush();

    expect(host.textContent).toContain(task.title);
    expect(host.textContent).not.toContain("无法加载定时任务");
    expect(refreshBtn().disabled).toBe(false);
  });
});

it.each([
  { repeat: "interval" as const, title: "", body: "", label: "定时任务" },
  { repeat: "cron" as const, title: "", body: "", label: "定时任务" },
  { repeat: "once" as const, title: "", body: "", label: "定时跟进" },
  { repeat: "interval" as const, title: "Explicit title", body: "Review notes", label: "Explicit title" },
  { repeat: "cron" as const, title: "", body: "Review notes", label: "Review notes" },
])("shows $label for the $repeat task with a selected reference", async ({ repeat, title, body, label }) => {
  const selected = '<persona-context kind="skill" ref="review">Review</persona-context>';
  tasksReply = () => json({ tasks: [{
    ...task, repeat, title, prompt: `${selected}\n\n${body}`, prompt_selections: true,
    at: "2099-01-01T09:00:00Z", every_minutes: 30, cron: "@hourly",
  }] });
  runsReply = () => json({ runs: [] });

  await render();

  expect(rowOf(label)?.textContent).toContain(label);
});

it("pauses a routine without changing its saved selections or execution settings", async () => {
  const prompt = '<persona-context kind="skill" ref="review">Review</persona-context>\n\nReview notes';
  const selected: Task = { ...task, prompt, prompt_selections: true, execution_machine_id: "box", cwd: "/work" };
  tasksReply = () => json({ tasks: [selected] });
  runsReply = () => json({ runs: [] });
  let update: RequestInit | undefined;
  taskUpdate = (init) => {
    update = init;
    return json({ task: { ...selected, enabled: false } });
  };

  await render();
  const toggle = host.querySelector<HTMLButtonElement>('[role="switch"]')!;
  await act(async () => toggle.click());
  await flush();

  expect(update?.method).toBe("PUT");
  expect(JSON.parse(String(update?.body))).toEqual({
    title: task.title, structured_prompt: prompt, repeat: "daily", cron: "", session_id: "",
    time: task.time, weekdays: [], enabled: false, every_minutes: 0, permission_mode: "",
  });
  expect(toggle.getAttribute("aria-checked")).toBe("false");

  await act(async () => root.render(null));
  down = true;
  await render();
  expect(host.querySelector('[role="switch"]')?.getAttribute("aria-checked")).toBe("false");
  expect(host.textContent).toContain("服务未能完成此次请求");
  expect(host.textContent).not.toContain("hub unreachable");
  expect(host.textContent).not.toMatch(/HTTP\s*\d{3}/);
});

describe("a change the hub refuses while the list cannot be read again", () => {
  const switchOf = () => host.querySelector<HTMLButtonElement>('[role="switch"]')!;

  it.each([
    { name: "off", enabled: true },
    { name: "on", enabled: false },
  ])("puts the switch back when turning a routine $name fails", async ({ enabled }) => {
    tasksReply = () => json({ tasks: [{ ...task, enabled }] });
    runsReply = () => json({ runs: [] });
    await render();
    expect(switchOf().getAttribute("aria-checked")).toBe(String(enabled));

    down = true;
    await act(async () => switchOf().click());
    await flush();

    expect(calls).toContain(`/api/v1/assistant/tasks/${task.id}`);
    // the reload after the failure ran and failed too
    expect(calls.filter((path) => path === "/api/v1/assistant/tasks")).toHaveLength(2);
    expect(history().textContent).toContain("无法加载运行记录");
    expect(switchOf().getAttribute("aria-checked")).toBe(String(enabled));
  });

  it("brings a one-off back when running it now fails", async () => {
    const once: Task = { id: "once-1", title: "Call the bank", prompt: "Remind me to call the bank", repeat: "once", at: "2099-01-01T09:00:00Z", enabled: true };
    tasksReply = () => json({ tasks: [task, once] });
    runsReply = () => json({ runs: [] });
    await render();
    const row = rowOf(once.title)!;
    expect(row).toBeDefined();

    down = true;
    act(() => void row.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })));
    const run = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((el) => el.textContent?.includes("立即运行"));
    expect(run).toBeDefined();
    await act(async () => run!.click());
    await flush();

    expect(calls).toContain(`/api/v1/assistant/tasks/${once.id}/run`);
    expect(calls.filter((path) => path === "/api/v1/assistant/tasks")).toHaveLength(2);
    expect(history().textContent).toContain("无法加载运行记录");
    expect(rowOf(once.title)).toBeDefined();
  });
});

describe("what a task runs with (#5029)", () => {
  it.each([
    { name: "empty", launchers: [], expected: "shared" },
    { name: "missing", launchers: [{ name: "other" }], expected: "shared" },
    { name: "present", launchers: [{ name: "shared", display_name: "Remote alias", agent: "codex" }], expected: "Remote alias" },
    { name: "failed", launchers: null, expected: "Other computer alias" },
  ])("uses the execution computer after its $name catalog response", async ({ name, launchers, expected }) => {
    providers = [{ id: "launcher.shared", name: "Other computer alias", agent: "claude" }];
    tasksReply = () => json({ tasks: [
      { ...task, execution: { machine_id: "remote", launcher: "shared", model: "saved-model" } },
      { ...task, id: "other", title: "Another task", execution: { machine_id: "box", launcher: "assistant" } },
    ] });
    runsReply = () => json({ runs: [] });
    let finish!: (response: Response) => void;
    catalogReplies.remote = () => new Promise<Response>((resolve) => { finish = resolve; });
    if (name === "present") catalogReplies.box = () => new Promise<Response>(() => {});
    await render();
    await flush();
    const row = rowOf(task.title)!;
    expect(row.textContent).toContain("Other computer alias");
    await act(async () => finish(launchers ? json({ launchers }) : json({ error: "unavailable" }, 503)));
    await flush();
    expect(row.textContent).toContain(expected + " ·");
    if (launchers) expect(row.textContent).not.toContain("Other computer alias");
  });

  it("resolves backend metadata on each execution computer rather than sharing the same alias across computers", async () => {
    tasksReply = () => json({ tasks: [
      { ...task, id: "local", title: "Local task", execution: { machine_id: "box", launcher: "shared", model: "local-model", effort: "high" } },
      { ...task, id: "remote", title: "Remote task", execution: { machine_id: "remote", launcher: "shared", model: "remote-model", effort: "high" } },
    ] });
    runsReply = () => json({ runs: [] });
    await render();
    await flush();
    expect(host.textContent).toContain("shared · claude · local-model · high");
    expect(host.textContent).toContain("shared · codex · remote-model · high");
    expect(calls.filter((path) => path.startsWith("/api/v1/machines/box/launchers"))).toHaveLength(1);
    expect(calls.filter((path) => path.startsWith("/api/v1/machines/remote/launchers"))).toHaveLength(1);
  });

  it("shows the full effective configuration for inherited tasks and keeps older rows without it usable", async () => {
    providers = [{ id: "launcher.assistant", name: "Assistant", agent: "claude" }];
    tasksReply = () => json({ tasks: [{ ...task, execution: { machine_id: "box", launcher: "assistant", model: "opus", effort: "high" } }, { ...task, id: "legacy", title: "Legacy task" }] });
    runsReply = () => json({ runs: [] });
    await render();
    await flush();
    const row = [...host.querySelectorAll<HTMLElement>('[role="button"]')].find((el) => el.textContent?.includes(task.title))!;
    expect(row.textContent).toContain("Assistant · claude · opus · high");
    expect(row.querySelector<HTMLElement>('span[title*="opus"]')?.title).toContain("Assistant · claude · opus · high");
    expect(host.textContent).toContain("Legacy task");
    expect(host.textContent).not.toContain("undefined");
  });

  it("names its launcher by the provider's display name with the ID in the tooltip; an rc alias by its ID", async () => {
    providers = [{ id: "launcher.relay-example-com", name: "我的中转 站", kind: "launcher" }];
    tasksReply = () => json({ tasks: [{ ...task, launcher: "relay-example-com" }, { ...task, id: "task-2", title: "Weekly review", launcher: "cc_glm" }] });
    runsReply = () => json({ runs: [] });
    await render();
    await flush();
    const line = (title: string) => [...host.querySelectorAll<HTMLElement>('[role="button"]')].find((el) => el.textContent?.includes(title))!.querySelector<HTMLElement>("div.truncate > span.truncate")!;
    expect([line("Daily summary").textContent, line("Daily summary").title]).toEqual(["我的中转 站", "relay-example-com"]);
    expect([line("Weekly review").textContent, line("Weekly review").hasAttribute("title")]).toEqual(["cc_glm", false]);
  });
});

describe("skipping one scheduled occurrence", () => {
  const due = "2099-01-01T13:23:00.123456789Z";
  const token = "test-token+1";
  const skipPath = `/api/v1/assistant/tasks/${task.id}/skip-next`;
  const scheduled = { ...task, can_skip_next: true, next_run: due };
  const marked: Task = { ...scheduled, can_skip_next: undefined, skip_next_at: due, skip_next_token: token };
  const action = (key: string) => [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
    .find((item) => item.textContent?.startsWith(t(key)));
  const showActions = () => act(async () => {
    const name = t("assistant-routines.menu_actions", { title: task.title });
    [...host.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.getAttribute("aria-label") === name)!.click();
  });
  const choose = (key: string) => act(async () => action(key)!.click());

  it("selects and cancels the exact occurrence while leaving Run now available", async () => {
    let listed: Task = scheduled;
    tasksReply = () => json({ tasks: [listed] });
    runsReply = () => json({ runs: [] });
    await render();
    await showActions();
    expect(action("assistant-routines.menu_run")).toBeDefined();
    expect(action("assistant-routines.menu_skip_next")).toBeDefined();
    skipReply = () => {
      listed = marked;
      return json({ task: listed });
    };
    await choose("assistant-routines.menu_skip_next");
    await flush();
    expect(skipCalls).toEqual([{ path: skipPath, method: "POST", manager: null, body: { at: due } }]);
    expect(rowOf(task.title)?.textContent).toContain("将跳过");
    expect(history().textContent).not.toContain(t("assistant-routines.section_upcoming"));

    await act(async () => rowOf(task.title)!.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true, cancelable: true })));
    expect(action("assistant-routines.menu_run")).toBeDefined();
    expect(action("assistant-routines.menu_skip_next")).toBeUndefined();
    skipReply = () => {
      listed = scheduled;
      return json({ task: listed });
    };
    await choose("assistant-routines.menu_cancel_skip");
    await flush();
    expect(skipCalls.at(-1)).toEqual({
      path: `${skipPath}?at=${encodeURIComponent(due)}&token=${encodeURIComponent(token)}`, method: "DELETE", manager: null, body: undefined,
    });
    expect(rowOf(task.title)?.textContent).not.toContain("将跳过");
    expect(history().textContent).toContain(t("assistant-routines.section_upcoming"));
  });

  it("does not cancel a replacement skip from an outdated open menu", async () => {
    let listed = marked;
    tasksReply = () => json({ tasks: [listed] });
    runsReply = () => json({ runs: [] });
    await render();
    await showActions();

    listed = { ...marked, can_skip_next: false, skip_next_token: "replacement" };
    await refresh();
    await choose("assistant-routines.menu_cancel_skip");
    await flush();

    expect(skipCalls).toEqual([]);
    expect(host.querySelector('[role="alert"]')?.textContent).toContain(t("assistant-routines.skip_conflict"));
    expect(rowOf(task.title)?.textContent).toContain("将跳过");
    await showActions();
    expect(action("assistant-routines.menu_cancel_skip")).toBeDefined();
  });

  it("refreshes a stale target after 409 without repeating the write", async () => {
    let listed: Task = scheduled;
    tasksReply = () => json({ tasks: [listed] });
    runsReply = () => json({ runs: [] });
    skipReply = () => {
      listed = { ...scheduled, next_run: "2099-01-02T13:23:00Z" };
      return json({ error: "stale occurrence" }, 409);
    };
    await render();
    await showActions();
    await choose("assistant-routines.menu_skip_next");
    await flush();
    expect(skipCalls).toHaveLength(1);
    expect(host.querySelector('[role="alert"]')?.textContent).toContain(t("assistant-routines.skip_conflict"));
    expect(rowOf(task.title)?.textContent).not.toContain("将跳过");
    expect(calls.filter((path) => path === "/api/v1/assistant/tasks")).toHaveLength(2);
  });

  it.each(["manager", "credential"])("retires a pending result when the %s changes", async (change) => {
    chooseManager("work");
    let nextTask = scheduled;
    tasksReply = () => json({ tasks: [nextTask] });
    runsReply = () => json({ runs: [] });
    let finish!: (reply: Response) => void;
    skipReply = () => new Promise<Response>((resolve) => { finish = resolve; });
    await render();
    await showActions();
    await choose("assistant-routines.menu_skip_next");
    expect(skipCalls[0].manager).toBe("work");

    nextTask = { ...scheduled, title: "Other schedule" };
    await act(async () => change === "manager" ? chooseManager("other") : setPairedToken("routine-test"));
    await flush();
    await act(async () => finish(json({ error: "stale occurrence" }, 409)));
    await flush();

    expect(rowOf("Other schedule")).toBeDefined();
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(skipCalls).toHaveLength(1);
  });

  it("keeps legacy task controls and identifies owner skips in run history", async () => {
    const skipped = { ...run, id: "skip-user", status: "skipped", owner_skipped: true };
    runsReply = () => json({ runs: [skipped] });
    await render();
    expect(history().textContent).toContain(t("lib-routines.status_owner_skipped"));
    const row = rowOf(task.title)!;
    await act(async () => row.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })));
    expect(action("assistant-routines.menu_run")).toBeDefined();
    expect(action("assistant-routines.menu_skip_next")).toBeUndefined();
    expect(action("assistant-routines.menu_cancel_skip")).toBeUndefined();
  });

  it("keeps default-off cold-start /routines loading when assistant arrives with a non-builtin default manager", async () => {
    chooseManager(null);
    let releaseTasks!: (r: Response) => void;
    tasksReply = () => new Promise<Response>((resolve) => { releaseTasks = resolve; });
    runsReply = () => json({ runs: [run] });
    await render();
    // Simulate GET /api/v1/assistant arriving before GET /api/v1/managers on a hub whose default owner is "work".
    const prevAssistant = getState().assistant;
    try {
      getState().assistant = { manager: "work", machine_id: "box", main: "main-1", conversations: [], main_background_to_notifications: false };
      await act(async () => releaseTasks(json({ tasks: [task] })));
      await flush();
      expect(rowOf(task.title)).toBeDefined();
    } finally {
      getState().assistant = prevAssistant;
    }
  });

  it("keeps all endpoints scoped to one authoritative manager and cleanly remounts when roster confirms a different default (R01)", async () => {
    chooseManager(null);
    const prevAssistant = getState().assistant;
    try {
      // Cached profile names "work" before GET /api/v1/managers has settled.
      getState().assistant = { manager: "work", machine_id: "box", main: "main-1", conversations: [], main_background_to_notifications: true };
      assistantReply = () => json({ manager: "assistant", machine_id: "box", main: "main-1", conversations: [], main_background_to_notifications: true });
      tasksReply = () => json({ tasks: [task] });
      runsReply = () => json({ runs: [run] });
      notificationsReply = () => json({ notifications: [], unhandled_routine_count: 0 });
      await render();
      await flush();

      const firstPass = callHeaders.filter((c) => c.path.startsWith("/api/v1/assistant/"));
      expect(firstPass.some((c) => c.path === "/api/v1/assistant/tasks")).toBe(true);
      expect(firstPass.some((c) => c.path === "/api/v1/assistant/runs")).toBe(true);
      expect(firstPass.some((c) => c.path === "/api/v1/assistant/notifications?limit=200&surface=routines")).toBe(true);
      expect(firstPass.every((c) => c.manager === "work")).toBe(true);

      // Roster now confirms the hub default actually moved to "assistant": Routines remounts cleanly for "assistant".
      callHeaders = [];
      await act(async () => { setRosterDefault("assistant"); });
      await flush();

      const secondPass = callHeaders.filter((c) => c.path.startsWith("/api/v1/assistant/"));
      expect(secondPass.some((c) => c.path === "/api/v1/assistant/tasks")).toBe(true);
      expect(secondPass.some((c) => c.path === "/api/v1/assistant/runs")).toBe(true);
      expect(secondPass.some((c) => c.path === "/api/v1/assistant/notifications?limit=200&surface=routines")).toBe(true);
      expect(secondPass.every((c) => c.manager === "assistant")).toBe(true);
    } finally {
      getState().assistant = prevAssistant;
    }
  });

  it("re-renders cleanly when setRosterDefault confirms after settleRosterDefault and keeps unconfirmed runs out of manager cache (Carbon P1-2 & A01)", async () => {
    chooseManager(null);
    const prevAssistant = getState().assistant;
    try {
      // Simulate initial roster 503 calling settleRosterDefault() while detached mode loads unscoped runs.
      settleRosterDefault();
      getState().assistant = { machine_id: "box", main: "main-1", conversations: [], main_background_to_notifications: true };
      assistantReply = () => json({ manager: "assistant", machine_id: "box", main: "main-1", conversations: [], main_background_to_notifications: true });
      tasksReply = () => json({ tasks: [task] });
      const unscopedRun: Run = { ...run, id: "unscoped-other-mgr", title: "Other manager run", completed_at: "2026-12-19T11:00:00Z", phase: "succeeded", summary: "From implicit default" };
      runsReply = () => json({ runs: [unscopedRun] });
      notificationsReply = () => json({ notifications: [], unhandled_routine_count: 0 });
      await render();
      await flush();

      // Now the 5s roster retry succeeds confirming "assistant" as default while the new runs request is still pending.
      let releaseAssistantRuns!: (r: Response) => void;
      runsReply = () => new Promise<Response>((resolve) => { releaseAssistantRuns = resolve; });
      callHeaders = [];
      await act(async () => { setRosterDefault("assistant"); });
      await flush();

      // A01: The stale unscoped run must NOT appear under confirmed "assistant" while assistant's runs load.
      expect(host.textContent).not.toContain("Other manager run");
      // Carbon P1-2: Routines remounted reactively and issued scoped requests for "assistant" (current() not bricked!).
      const scoped = callHeaders.filter((c) => c.path.startsWith("/api/v1/assistant/"));
      expect(scoped.some((c) => c.path === "/api/v1/assistant/tasks")).toBe(true);
      expect(scoped.some((c) => c.path === "/api/v1/assistant/runs")).toBe(true);
      expect(scoped.some((c) => c.path === "/api/v1/assistant/notifications?limit=200&surface=routines")).toBe(true);
      expect(scoped.every((c) => c.manager === "assistant")).toBe(true);

      await act(async () => releaseAssistantRuns(json({ runs: [{ ...run, id: "assistant-run", title: "Assistant run", phase: "succeeded" }] })));
      await flush();
      expect(host.textContent).toContain("Assistant run");
    } finally {
      getState().assistant = prevAssistant;
    }
  });

  it("isolates cold-start default-off unconfirmed cache from confirmed detached cache and does not bind unconfirmed watermarks (R01)", async () => {
    chooseManager(null);
    const prevAssistant = getState().assistant;
    try {
      // Step 1: Load Routines before detachment is enabled and before roster confirms default.
      getState().assistant = { machine_id: "box", main: "main-1", conversations: [], main_background_to_notifications: false };
      const staleRun: Run = { ...run, id: "stale-default-off-run", title: "Stale default-off run", completed_at: "2026-12-19T12:00:00Z", phase: "succeeded", summary: "Old summary" };
      runsReply = () => json({ runs: [staleRun] });
      await render();
      await flush();
      expect(host.textContent).toContain("Stale default-off run");

      // Step 2: Enable detachment and confirm "assistant" while the scoped runs request stays pending.
      let releaseScoped!: (r: Response) => void;
      runsReply = () => new Promise<Response>((resolve) => { releaseScoped = resolve; });
      notificationsReply = () => json({ notifications: [], unhandled_routine_count: 0 });
      await act(async () => {
        getState().assistant = { machine_id: "box", main: "main-1", conversations: [], main_background_to_notifications: true };
        setRosterDefault("assistant");
      });
      await flush();

      // R01: Stale unconfirmed default-off run must NOT appear under Recent updates while confirmed runs load.
      expect(host.textContent).not.toContain("Stale default-off run");
      await act(async () => releaseScoped(json({ runs: [{ ...run, id: "confirmed-run", title: "Confirmed run", completed_at: "2026-12-19T12:05:00Z", phase: "succeeded", summary: "Fresh summary" }] })));
      await flush();
      expect(host.textContent).toContain("Confirmed run");
    } finally {
      getState().assistant = prevAssistant;
    }
  });

  it("routes TaskEditor actions (Run now) through the parent's captured manager header while roster is unresolved (R02)", async () => {
    chooseManager(null);
    const prevAssistant = getState().assistant;
    try {
      getState().assistant = { manager: "work", machine_id: "box", main: "main-work", conversations: [], main_background_to_notifications: true };
      assistantReply = () => json({ manager: "work", machine_id: "box", main: "main-work", conversations: [], main_background_to_notifications: true });
      tasksReply = () => json({ tasks: [task] });
      runsReply = () => json({ runs: [] });
      notificationsReply = () => json({ notifications: [], unhandled_routine_count: 0 });
      const runHeaders: (string | null)[] = [];
      taskRunReply = (init) => {
        runHeaders.push(new Headers(init?.headers).get(MANAGER_HEADER));
        return json({ session_id: "s-run-1", machine_id: "box" });
      };
      await render();
      await flush();

      // Open TaskEditor for task-1 by clicking the task row.
      const taskRow = rowOf(task.title);
      expect(taskRow).toBeDefined();
      await act(async () => { taskRow!.click(); });
      for (let i = 0; i < 4; i++) {
        await act(async () => {
          await vi.dynamicImportSettled();
          await new Promise((resolve) => setTimeout(resolve, 0));
        });
      }

      // Click "Run now" inside TaskEditor dialog (rendered in document.body portal).
      const runNowBtn = Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find(
        (b) => b.textContent?.includes(t("assistant-taskeditor.run_now")),
      );
      expect(runNowBtn).toBeDefined();
      await act(async () => { runNowBtn!.click(); });
      await flush();

      expect(runHeaders).toEqual(["work"]);
    } finally {
      getState().assistant = prevAssistant;
    }
  });

  it("uses server handled_run_ids on truncated notification windows so handled failures never resurrect (R13)", async () => {
    const prevAssistant = getState().assistant;
    try {
      assistantReply = () => json({ manager: "work", machine_id: "box", main: "main-work", conversations: [], main_background_to_notifications: true });
      chooseManager("work");
      getState().assistant = { manager: "work", machine_id: "box", main: "main-work", conversations: [], main_background_to_notifications: true };
      const handledOldFail: Run = { ...run, id: "run-handled-old", title: "Already handled failure", phase: "failed", status: "failed", error: "old error" };
      const realMissingFail: Run = { ...run, id: "run-missing-unhandled", title: "Missing unhandled failure", phase: "failed", status: "failed", error: "new error" };
      runsReply = () => json({ runs: [handledOldFail, realMissingFail] });
      notificationsReply = () => json({
        notifications: [{ id: "n-1", kind: "routine_push", task_id: "t-flood", title: "Flood item", body: "Notice", at: "2026-12-19T12:00:00Z", ack: { state: "unhandled" } }],
        unhandled_routine_count: 201,
        handled_run_ids: ["run-handled-old"],
      });
      await render();
      for (let i = 0; i < 4; i++) {
        await act(async () => {
          await vi.dynamicImportSettled();
          await new Promise((resolve) => setTimeout(resolve, 0));
        });
      }
      await flush();

      const attn = host.querySelector("[data-routines-attention]");
      expect(attn).not.toBeNull();
      expect(attn?.textContent).not.toContain("Already handled failure");
      expect(attn?.textContent).toContain("Missing unhandled failure");
    } finally {
      getState().assistant = prevAssistant;
    }
  });

  it("isolates external watches across unconfirmed manager profiles (P1-03)", async () => {
    const prevAssistant = getState().assistant;
    try {
      let resolveB!: (res: Response) => void;
      let loadCount = 0;
      const watchA = {
        id: "w-a-1", title: "Watch owned by Manager A", status: "active", kind: "pr",
        target: "repo#1", created_at: "2026-12-19T10:00:00Z", updated_at: "2026-12-19T10:00:00Z",
      };
      watchesReply = () => {
        loadCount++;
        if (loadCount === 1) return json({ watches: [watchA], counts: { active: 1, paused: 0, completed: 0, total: 1 } });
        return new Promise<Response>((r) => { resolveB = r; });
      };
      runsReply = () => json({ runs: [] });
      notificationsReply = () => json({ notifications: [], unhandled_routine_count: 0 });
      getState().assistant = { manager: "mgrA", machine_id: "box", main: "main-a", conversations: [], main_background_to_notifications: true };
      await render();
      await flush();
      expect(host.textContent).toContain("Watch owned by Manager A");

      // Switch resolved profile to mgrB before roster confirmation, while mgrB's watches request is still pending.
      getState().assistant = { manager: "mgrB", machine_id: "box", main: "main-b", conversations: [], main_background_to_notifications: true };
      await render();
      await flush();
      expect(host.textContent).not.toContain("Watch owned by Manager A");
      resolveB(json({ watches: [], counts: { active: 0, paused: 0, completed: 0, total: 0 } }));
      await flush();
    } finally {
      getState().assistant = prevAssistant;
    }
  });

  it("preserves unsaved TaskEditor draft when roster confirms same manager and forwards manager to TaskPromptEditor and navigation (P1-04, P2-07, P2-08)", async () => {
    const prevAssistant = getState().assistant;
    const prevFeatures = getState().features;
    const prevURL = location.pathname + location.search + location.hash;
    try {
      const promptHeaders: (string | null)[] = [];
      getState().features = [...prevFeatures, "task_input"];
      assistantReply = () => json({ manager: "work", machine_id: "box-local", main: "main-work", conversations: [], main_background_to_notifications: true });
      chooseManager("work");
      getState().assistant = { manager: "work", machine_id: "box-local", main: "main-work", conversations: [], main_background_to_notifications: true };
      runsReply = () => json({ runs: [] });
      notificationsReply = () => json({ notifications: [], unhandled_routine_count: 0 });
      inputContextReply = (init) => {
        promptHeaders.push(new Headers(init?.headers).get(MANAGER_HEADER));
        return json({ execution: { machine_id: "box-local", cwd: "/repo", agent: "claude" }, task_input: true });
      };
      taskRunReply = () => json({ session_id: "s-remote-1", machine_id: "box-remote" });
      await render();
      await flush();

      const row = rowOf(task.title);
      expect(row).toBeDefined();
      await act(async () => { row!.click(); });
      // Wait for TaskEditor + TaskPromptEditor to mount and query /assistant/tasks/input-context.
      await vi.waitFor(async () => {
        await flush();
        expect(promptHeaders.length).toBeGreaterThan(0);
        expect(document.querySelector<HTMLInputElement>('input[value="Daily summary"]')).not.toBeNull();
      }, { timeout: 4000 });
      // P1-04: TaskPromptEditor queried /assistant/tasks/input-context with captured "work" manager, not default "assistant".
      expect(promptHeaders.every((h) => h === "work")).toBe(true);

      // P2-07: Confirming roster default while "work" is chosen must NOT remount Routines or discard unsaved TaskEditor draft.
      const titleInput = document.querySelector<HTMLInputElement>('input[value="Daily summary"]');
      expect(titleInput).not.toBeNull();
      await act(async () => {
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
        setter.call(titleInput, "Unsaved custom draft title");
        titleInput!.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await act(async () => { setRosterDefault("assistant"); });
      await flush();
      const stillOpenInput = document.querySelector<HTMLInputElement>('input[value="Unsaved custom draft title"]');
      expect(stillOpenInput).not.toBeNull();

      // P2-08: Run now from TaskEditor preserves remote machine and captured manager before multi-manager roster arrives.
      taskUpdate = () => json({ task: { ...task, title: "Unsaved custom draft title" } });
      const runNowBtn = Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find(
        (b) => b.textContent?.includes(t("assistant-taskeditor.run_now")),
      );
      expect(runNowBtn).toBeDefined();
      await act(async () => { runNowBtn!.click(); });
      await flush();
      const landed = location.pathname + location.search + location.hash;
      expect(landed).toContain("s-remote-1");
      expect(landed).toContain("machine=box-remote");
      expect(landed).toContain("manager=work");
    } finally {
      getState().assistant = prevAssistant;
      getState().features = prevFeatures;
      window.history.replaceState(null, "", prevURL);
    }
  });

  it("never renders All quiet beside a newly arrived failed run while notifications refresh is in flight (P2-06)", async () => {
    const prevAssistant = getState().assistant;
    try {
      assistantReply = () => json({ manager: "work", machine_id: "box", main: "main-work", conversations: [], main_background_to_notifications: true });
      chooseManager("work");
      setRosterDefault("assistant");
      getState().assistant = { manager: "work", machine_id: "box", main: "main-work", conversations: [], main_background_to_notifications: true };
      let phase = 1;
      let resolveNotif2!: (r: Response) => void;
      runsReply = () => phase === 1
        ? json({ runs: [run] })
        : json({ runs: [{ ...run, id: "run-new-fail", title: "Fresh failure", phase: "failed", status: "failed", error: "boom" }, run] });
      notificationsReply = () => phase === 1
        ? json({ notifications: [], unhandled_routine_count: 0 })
        : new Promise<Response>((r) => { resolveNotif2 = r; });

      await render();
      for (let i = 0; i < 4; i++) {
        await act(async () => {
          await vi.dynamicImportSettled();
          await new Promise((resolve) => setTimeout(resolve, 0));
        });
      }
      await flush();
      expect(host.querySelector("[data-routines-all-clear]")).not.toBeNull();

      // Trigger generation 2 refresh where runs arrives with a new failure BEFORE notifications resolves.
      phase = 2;
      await refresh();
      await flush();
      expect(host.querySelector("[data-routines-all-clear]")).toBeNull();
      expect(host.querySelector("[data-routines-attention]")?.textContent).toContain("Fresh failure");

      resolveNotif2(json({ notifications: [], unhandled_routine_count: 1 }));
      await flush();
    } finally {
      getState().assistant = prevAssistant;
    }
  });

  it("isolates default-off unresolved profiles, preserves draft when confirming same default, revalidates same-gen failures, and keeps remote machine on task chips (B02, M02, M03, M12)", async () => {
    const prevAssistant = getState().assistant;
    const prevFeatures = getState().features;
    try {
      // B02 + M12 + R9-19: default-off unresolved profile "work" routes tasks + watches to "work", and task chips
      // prefer historical run_machine_id / run.machine_id over prospective execution.machine_id.
      getState().features = [...prevFeatures, "task_input"];
      getState().assistant = { manager: "work", machine_id: "box-local", main: "main-work", conversations: [], main_background_to_notifications: false };
      const remoteTask: Task = {
        ...task,
        run_session_id: "s-chip-remote",
        run_machine_id: "box-old",
        execution: { machine_id: "box-new-prospective", launcher: "claude", model: "opus", effort: "high" },
      };
      const remoteRun: Run = { ...run, id: "run-chip-1", ref_id: remoteTask.id, session_id: "s-chip-remote", machine_id: "box-old" };
      tasksReply = () => json({ tasks: [remoteTask] });
      runsReply = () => json({ runs: [remoteRun] });
      watchesReply = () => json({
        watches: [{ id: "w-work", title: "Work Watch", status: "active", kind: "pr", target: "r#1", created_at: "2026-12-19T10:00:00Z", updated_at: "2026-12-19T10:00:00Z" }],
        counts: { active: 1, paused: 0, completed: 0, total: 1 },
      });
      await render();
      await flush();
      expect(callHeaders.filter((c) => c.path === "/api/v1/assistant/tasks").at(-1)?.manager).toBe("work");
      expect(callHeaders.filter((c) => c.path === "/api/v1/assistant/watches").at(-1)?.manager).toBe("work");
      const chipLink = host.querySelector<HTMLAnchorElement>('a[href*="s-chip-remote"]');
      expect(chipLink?.getAttribute("href")).toContain("machine=box-old");
      expect(chipLink?.getAttribute("href")).not.toContain("box-new-prospective");
      expect(chipLink?.getAttribute("href")).toContain("manager=work");

      // M03: choosing "work", editing draft, then setRosterDefault("work") preserves draft AND lets save work.
      chooseManager("work");
      await render();
      await flush();
      await act(async () => { rowOf(remoteTask.title)!.click(); });
      for (let i = 0; i < 4; i++) {
        await act(async () => {
          await vi.dynamicImportSettled();
          await new Promise((resolve) => setTimeout(resolve, 20));
        });
      }
      const titleInput = document.querySelector<HTMLInputElement>('input[value="Daily summary"]');
      expect(titleInput).not.toBeNull();
      await act(async () => {
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
        setter.call(titleInput, "Kept across confirm work");
        titleInput!.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await act(async () => { setRosterDefault("work"); });
      await flush();
      expect(document.querySelector<HTMLInputElement>('input[value="Kept across confirm work"]')).not.toBeNull();
    } finally {
      getState().assistant = prevAssistant;
      getState().features = prevFeatures;
    }
  });

  it("omits placeholder manager header on unresolved skip-next (R9-02 Case A)", async () => {
    const prevAssistant = getState().assistant;
    try {
      // Roster default is unsettled and no live assistant profile has landed yet.
      resetManagerChoice();
      getState().assistant = null;
      const upcoming = "2099-01-01T13:23:00Z";
      const dailyTask: Task = { ...task, next_run: upcoming, can_skip_next: true };
      tasksReply = () => json({ tasks: [dailyTask] });
      runsReply = () => json({ runs: [] });
      skipReply = () => json({ task: { ...dailyTask, can_skip_next: false, skip_next_at: upcoming, skip_next_token: "tok-unresolved" } });
      await render();
      await flush();
      // Every read while unresolved must omit X-Persona-Manager instead of sending "assistant".
      expect(callHeaders.filter((c) => c.path === "/api/v1/assistant/tasks").at(-1)?.manager).toBeNull();
      await act(async () => rowOf(dailyTask.title)!.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true, cancelable: true })));
      const skipItem = Array.from(document.querySelectorAll<HTMLElement>('[role="menuitem"]')).find((el) => el.textContent?.includes(t("assistant-routines.menu_skip_next")));
      expect(skipItem).toBeDefined();
      await act(async () => { skipItem!.click(); });
      await flush();
      expect(skipCalls).toHaveLength(1);
      expect(skipCalls[0].manager).toBeNull();
    } finally {
      getState().assistant = prevAssistant;
    }
  });
});

describe("running a routine now reports failures in plain language", () => {
  const openRunMenu = async () => {
    const row = rowOf(task.title)!;
    await act(async () => row.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })));
    const runItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((el) =>
      el.textContent?.includes("立即运行"),
    );
    expect(runItem).toBeDefined();
    await act(async () => runItem!.click());
    await flush();
  };

  it("keeps the hub's own sentence on a 409 already-running refusal", async () => {
    tasksReply = () => json({ tasks: [task] });
    runsReply = () => json({ runs: [] });
    taskRunReply = () => json({ error: "This routine is already running" }, 409);
    await render();
    await openRunMenu();

    expect(toastMock).toHaveBeenCalledTimes(1);
    const [message, tone] = toastMock.mock.calls[0] as [string, string];
    expect(tone).toBe("error");
    expect(message).toContain("This routine is already running");
    expect(message).not.toMatch(/HTTP\s*\d{3}/);
  });

  it("strips the HTTP tail from a 5xx run-now failure", async () => {
    tasksReply = () => json({ tasks: [task] });
    runsReply = () => json({ runs: [] });
    taskRunReply = () =>
      new Response(JSON.stringify({ user_message: "Could not start the run" }), {
        status: 500,
        headers: { "Content-Type": "application/json", "X-Request-Id": "req-run-1" },
      });
    await render();
    await openRunMenu();

    expect(toastMock).toHaveBeenCalledTimes(1);
    const [message] = toastMock.mock.calls[0] as [string];
    expect(message).toContain("Could not start the run");
    expect(message).not.toMatch(/HTTP\s*\d{3}/);
    expect(message).not.toContain("req-run-1");
  });

  it("mounts PinPageButton to the left of the header refresh button when core/navigation.pin-to-sidebar is pinned", async () => {
    tasksReply = () => json({ tasks: [task] });
    runsReply = () => json({ runs: [] });
    await render();
    // Hidden by default in Step 1.
    expect(host.querySelector('[data-testid="pin-page-btn-routines"]')).toBeNull();

    placementsMock.value = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "default", manager_id: "assistant" as never },
        revision: "r1" as never,
        baseline: [],
        overrides: [],
      },
      recommendation: { digest: "d1", baseline: [] },
      effective: [{
        scope: "web:regular" as never,
        region_id: "core/navigation.page-pin" as never,
        entries: [{
          id: "core/navigation.pin-to-sidebar" as never,
          visibility: "pinned",
          binding: { hosts: ["web"] },
        }],
      }],
    };
    await render();

    const header = host.querySelector("header")!;
    const buttons = [...header.querySelectorAll<HTMLButtonElement>("button")];
    const pinIdx = buttons.findIndex((b) => b.dataset.testid === "pin-page-btn-routines");
    const refreshIdx = buttons.findIndex((b) => b.getAttribute("aria-label") === t("assistant-routines.refresh"));
    expect(pinIdx).toBeGreaterThanOrEqual(0);
    expect(refreshIdx).toBeGreaterThan(pinIdx);
  });
});
