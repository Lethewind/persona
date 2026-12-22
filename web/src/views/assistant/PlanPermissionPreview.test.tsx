// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../lib/api";
import type { PlanPermissionPreview, TaskPermissionPreview, TaskPlan } from "../../lib/feed";
import { loadPages } from "../../lib/lazy-page";
import { getState } from "../../lib/store";

const { previewPlanPermissions, startPlan } = vi.hoisted(() => ({ previewPlanPermissions: vi.fn(), startPlan: vi.fn() }));
vi.mock("../../lib/feed-actions", async (original) => ({ ...await original<typeof import("../../lib/feed-actions")>(), previewPlanPermissions, startPlan }));

const { PlanCard } = await import("./Tasks");
beforeAll(() => loadPages(), 60_000);
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makePreview(overrides: Partial<TaskPermissionPreview> = {}): TaskPermissionPreview {
  return {
    requested: "",
    effective: "",
    source: "",
    revision: "",
    allowed_modes: [],
    machine: "",
    workspace: "",
    launcher: "",
    agent: "",
    ...overrides,
  };
}

const plan: TaskPlan = { id: "plan", conversation: "conversation", state: "open", tasks: [
  { title: "Update cache", prompt: "Update cache", machine: "mac", cwd: "/project/a" },
  { title: "Check indexing", prompt: "Check indexing", machine: "linux", cwd: "/project/b" },
] };
const mixed: PlanPermissionPreview = { permissions: [
  makePreview({ requested: "bypassPermissions", effective: "bypassPermissions", source: "agent", machine: "mac", host: "herdr", agent: "claude",
    workspace: "/project/a", model: "claude-sonnet-4", revision: "mac-v1" }),
  makePreview({ requested: "bypassPermissions", source: "agent", machine: "linux", reason: "unsupported", revision: "linux-v1" }),
], ready_count: 1, blocked_count: 1 };

let root: Root;
let host: HTMLDivElement;
const before = { features: getState().features, machines: getState().machines };
const primary = () => host.querySelector<HTMLButtonElement>('[data-testid="plan-primary"]');
const render = async (value: TaskPlan) => act(async () => root.render(<PlanCard plan={value} />));
const clickStart = async () => act(async () => primary()?.click());

beforeEach(() => {
  previewPlanPermissions.mockReset();
  startPlan.mockReset();
  Object.assign(getState(), {
    features: ["permissions.task-plan-preview"], machines: [{ id: "mac", name: "Mac" }, { id: "linux", name: "Linux" }],
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Object.assign(getState(), before);
});

describe("confirmed permissions for plan launch", () => {
  it("starts only ready tasks and forwards the exact permission preview", async () => {
    previewPlanPermissions.mockResolvedValue(mixed);
    await render(plan);
    expect(host.querySelectorAll("[data-plan-permission-blocked]")).toHaveLength(1);
    expect(host.querySelector("[data-plan-permission-summary]")?.textContent).toContain("1 项可启动 · 1 项待处理");
    expect(host.querySelector("[data-plan-task-permission]")?.textContent).toBe("完全访问");
    await clickStart();
    expect(startPlan).toHaveBeenCalledExactlyOnceWith(plan, false, undefined, false, { permissions: mixed.permissions, startReadyOnly: true });
  });

  it("focuses the first blocked task when opening the plan editor", async () => {
    previewPlanPermissions.mockResolvedValue(mixed);
    await render(plan);
    const adjust = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "调整启动设置");
    expect(adjust).toBeDefined();
    await act(async () => adjust!.click());
    await vi.waitFor(() => expect(document.querySelector('[data-testid="plan-edit"]')).not.toBeNull());
    const row = document.querySelector('[data-plan-edit-task="1"]');
    expect(row?.contains(document.activeElement)).toBe(true);
    expect(startPlan).not.toHaveBeenCalled();
  });

  it("shows the resolved computer and runtime environment on each task", async () => {
    previewPlanPermissions.mockResolvedValue(mixed);
    await render(plan);
    const row = host.querySelector("[data-plan-task-row]")!;
    expect(row.textContent).toContain("Mac");
    expect(row.textContent).toContain("Claude Code · herdr");
    expect(row.querySelector('[title="/project/a"]')).not.toBeNull();
  });

  it("keeps deferred tasks on the original plan with earlier work marked as submitted", async () => {
    previewPlanPermissions.mockResolvedValue({ permissions: [makePreview(), mixed.permissions[1]], ready_count: 0, blocked_count: 1 });
    await render({ ...plan, state: "started", tasks: [{ ...plan.tasks[0], todo_id: "started" }, { ...plan.tasks[1], permission_deferred: true }] });
    expect(host.querySelector("[data-plan-task-started]")?.textContent).toContain("Update cache");
    expect(host.querySelector("[data-plan-permission-blocked]")?.textContent).toContain("Linux");
    expect(primary()).toBeNull();
    expect(startPlan).not.toHaveBeenCalled();
  });

  it("starts the remaining deferred task from the original card with its new confirmation", async () => {
    const resumed: PlanPermissionPreview = { permissions: [makePreview(), makePreview({
      requested: "default", effective: "default", source: "once", machine: "linux", host: "herdr", agent: "claude", revision: "linux-v2",
    })], ready_count: 1, blocked_count: 0 };
    previewPlanPermissions.mockResolvedValue(resumed);
    const partial = { ...plan, state: "started" as const, tasks: [{ ...plan.tasks[0], todo_id: "started" }, { ...plan.tasks[1], permission_deferred: true }] };
    await render(partial);
    expect(host.querySelector("[data-plan-task-started]")?.textContent).toContain("Update cache");
    expect(host.querySelector("[data-plan-task-permission]")?.textContent).toBe("逐项确认");
    await clickStart();
    expect(startPlan).toHaveBeenCalledTimes(1);
    expect(startPlan.mock.lastCall?.[0]).toBe(partial);
    expect(startPlan.mock.lastCall?.[4]).toEqual({ permissions: resumed.permissions, startReadyOnly: false });
  });

  it("pauses when permissions cannot be verified and offers a recheck", async () => {
    previewPlanPermissions.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(mixed);
    await render(plan);
    await act(async () => { await Promise.resolve(); });
    expect(host.textContent).toContain("暂时无法检查启动权限。");
    expect(primary()?.disabled).toBe(true);
    expect(startPlan).not.toHaveBeenCalled();
    const retry = [...host.querySelectorAll("button")].find((button) => button.textContent === "重新检查");
    await act(async () => retry?.click());
    await act(async () => { await Promise.resolve(); await Promise.resolve(); });
    expect(previewPlanPermissions).toHaveBeenCalledTimes(2);
    expect(primary()?.disabled).toBe(false);
  });

  it("rechecks stale permissions without issuing a second start automatically", async () => {
    const refreshed = { ...mixed, permissions: [{ ...mixed.permissions[0], revision: "mac-v2" }, mixed.permissions[1]] };
    previewPlanPermissions.mockResolvedValueOnce(mixed).mockResolvedValueOnce(refreshed);
    startPlan.mockRejectedValueOnce(new ApiError(409, "changed", { code: "permission_preview_changed" }));
    await render(plan);
    await clickStart();
    expect(previewPlanPermissions).toHaveBeenCalledTimes(2);
    expect(startPlan).toHaveBeenCalledTimes(1);
    expect(host.querySelector("[data-plan-permission-summary]")?.textContent).toContain("启动权限已变化");
    await clickStart();
    expect(startPlan.mock.lastCall?.[4]).toEqual({ permissions: refreshed.permissions, startReadyOnly: true });
  });
});

// A row whose permission is unverified only because nothing proves what agent its launcher runs (owner_confirmable):
// the owner starts it on their own confirmation, which the start request names (confirm_unverified).
describe("the owner's own confirmation of an unverified row", () => {
  const wrapped = makePreview({ requested: "bypassPermissions", source: "launcher", reason: "unverified", owner_confirmable: true,
    machine: "mac", launcher: "cc-wrap", host: "herdr", agent: "claude", workspace: "/project/a", revision: "mac-v1" });
  const confirmButton = () => host.querySelector<HTMLButtonElement>("[data-plan-permission-confirm]");

  it("starts a one-task plan at once with the confirmed permission", async () => {
    const single: TaskPlan = { ...plan, tasks: [plan.tasks[0]!] };
    const review: PlanPermissionPreview = { permissions: [wrapped], ready_count: 0, blocked_count: 1 };
    previewPlanPermissions.mockResolvedValue(review);
    await render(single);
    expect(primary()).toBeNull();
    expect(host.querySelector("[data-plan-permission-confirmable]")?.textContent).toContain("无法确认这台电脑上实际会运行哪个 Agent");
    expect(confirmButton()?.textContent).toBe("我确认，用完全访问启动");
    await act(async () => confirmButton()?.click());
    expect(startPlan).toHaveBeenCalledExactlyOnceWith(single, false, undefined, false,
      { permissions: review.permissions, startReadyOnly: false, confirmUnverified: [0] });
  });

  it("marks the row in a plan of several and starts it with the ready ones; an unconfirmable row has no button", async () => {
    const review: PlanPermissionPreview = { permissions: [mixed.permissions[0]!, { ...wrapped, machine: "linux", revision: "linux-v1" }], ready_count: 1, blocked_count: 1 };
    previewPlanPermissions.mockResolvedValue(review);
    await render(plan);
    await act(async () => confirmButton()?.click());
    expect(startPlan).not.toHaveBeenCalled();
    expect(host.querySelector("[data-plan-permission-confirmed]")?.textContent).toContain("已确认：开始时用完全访问启动");
    await clickStart();
    expect(startPlan).toHaveBeenCalledExactlyOnceWith(plan, false, undefined, false,
      { permissions: review.permissions, startReadyOnly: false, confirmUnverified: [1] });

    startPlan.mockReset();
    act(() => root.unmount());
    root = createRoot(host);
    previewPlanPermissions.mockResolvedValue({ ...review, permissions: [review.permissions[0]!, { ...review.permissions[1]!, owner_confirmable: undefined }] });
    await render(plan);
    expect(confirmButton()).toBeNull();
    expect(host.querySelectorAll("[data-plan-permission-blocked]")).toHaveLength(1);
  });
});

// An unverified row the owner can't confirm says why it can't start and what to do, by the hub's unverified_cause.
describe("why an unverified row can't start", () => {
  const rows = (causes: (string | undefined)[]): PlanPermissionPreview => ({ permissions: causes.map((cause, i) => makePreview({
    requested: "bypassPermissions", reason: "unverified", unverified_cause: cause, machine: i ? "linux" : "mac", launcher: i ? "" : "ship-wrap", revision: `v${i}`,
  })), ready_count: 0, blocked_count: causes.length });
  const notes = () => [...host.querySelectorAll("[data-plan-permission-unverified]")].map((n) => n.textContent ?? "");

  it("names the launcher Persona can't identify, the computer that isn't connected, and the next step", async () => {
    previewPlanPermissions.mockResolvedValue(rows(["agent_unknown", "computer_offline"]));
    await render(plan);
    const [agent, offline] = notes();
    expect(agent).toContain("Persona 认不出启动器「ship-wrap」会运行哪个 Agent");
    expect(agent).toContain("换成 Claude Code 或 Codex 这类认得出的启动器，或者点「调整启动设置」换一台电脑");
    expect(offline).toContain("Linux 现在没连上");
    expect(offline).toContain("等它连上后再开");
    expect(host.querySelector("[data-plan-permission-confirm]")).toBeNull();
  });

  it("says what to do for a target it couldn't settle, and for a hub that sends no cause", async () => {
    previewPlanPermissions.mockResolvedValue(rows(["target_unresolved", undefined]));
    await render(plan);
    const [target, older] = notes();
    expect(target).toContain("没法提前定下这项任务要用的电脑、文件夹或启动器");
    expect(older).toContain("无法在 Linux 上确认所选权限");
    expect(older).toContain("点「调整启动设置」选好电脑");
  });
});
