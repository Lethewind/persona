// @vitest-environment jsdom
// Regression tests for HandoffCard subtitle typography hierarchy and HandoffHoverCard semantic parity.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } } as unknown as typeof IntersectionObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: query === "(hover: hover) and (pointer: fine)",
    media: query, onchange: null,
    addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { currentLanguage, initI18n, t } from "../../i18n";
import { BUILTIN_MANAGER, resetManagerChoice } from "../../lib/manager-choice";
import { applyCompleteSessions, getState, reset } from "../../lib/store";
import type { Session } from "../../lib/types";
import { avatarParts } from "../../ui/CodingAgentAvatar";
import { RoleActivityContent } from "../chat/CollaborationHeader";
import { HANDOFF_HOVER_DWELL_MS } from "./Handoff";
import { HandoffCard, planHandoffs } from "./HandoffGroup";
import type { TaskPlan } from "../../lib/feed";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = "2026-11-10T08:00:00Z";
const baseSession: Session = {
  machine_id: "example-box",
  session_id: "sess-1",
  title: "Worker session",
  cwd: "/workspace/demo",
  agent: "claude",
  state: "working",
  status: "working",
  updated_at: at,
} as Session;

let host: HTMLDivElement;
let root: Root;

const settle = () => act(async () => {
  await vi.dynamicImportSettled();
  await new Promise((r) => setTimeout(r, 0));
});

async function openHover(card: HTMLElement): Promise<HTMLElement> {
  vi.stubGlobal("matchMedia", ((query: string) => ({
    matches: query === "(hover: hover) and (pointer: fine)",
    media: query, onchange: null,
    addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia);
  card.getBoundingClientRect = () => ({
    x: 80, y: 80, left: 80, top: 80, right: 480, bottom: 130, width: 400, height: 50, toJSON: () => ({}),
  }) as DOMRect;
  const enter = new MouseEvent("pointerover", { bubbles: true });
  Object.defineProperty(enter, "pointerType", { value: "mouse" });
  act(() => {
    card.dispatchEvent(enter);
    const enter2 = new MouseEvent("pointerenter", { bubbles: true });
    Object.defineProperty(enter2, "pointerType", { value: "mouse" });
    card.dispatchEvent(enter2);
  });
  await act(async () => { await new Promise((r) => setTimeout(r, HANDOFF_HOVER_DWELL_MS + 60)); });
  await settle();
  const preview = document.body.querySelector<HTMLElement>("[data-handoff-hover-card]");
  expect(preview).not.toBeNull();
  return preview!;
}

beforeAll(async () => {
  await Promise.all([import("./HandoffHoverCard"), avatarParts.load()]);
});

beforeEach(() => {
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({})));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
  act(() => root.unmount());
  host.remove();
  reset();
  resetManagerChoice();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("RoleActivityContent and HandoffCard subtitle typography", () => {
  it("wraps RoleActivityContent extra slot in default secondary label styling", () => {
    act(() => {
      root.render(
        <RoleActivityContent
          mark={<span />}
          title="Example task"
          extra={<span data-test-extra>Secondary detail</span>}
        />,
      );
    });
    const extraNode = host.querySelector<HTMLElement>("[data-test-extra]")!;
    const wrapper = extraNode.parentElement!;
    expect(wrapper.classList.contains("text-label")).toBe(true);
    expect(wrapper.classList.contains("leading-4")).toBe(true);
    expect(wrapper.classList.contains("text-ink-2")).toBe(true);
  });

  it("applies text-label to all six HandoffCard subtitle branches and text-ink-2 on neutral branches", async () => {
    const cutSession: Session = { ...baseSession, state: "idle", status: "idle", turn_error: "Connection dropped" };
    await act(async () => { applyCompleteSessions([cutSession]); });

    const cases: { name: string; render: () => React.ReactNode; select: () => HTMLElement | null; expectInk2?: boolean }[] = [
      {
        name: "cut/interrupted",
        render: () => <HandoffCard handoff={{ key: "cut", title: "Interrupted task", wake: "created", mid: cutSession.machine_id, sid: cutSession.session_id }} />,
        select: () => host.querySelector<HTMLElement>("[data-handoff-interrupted]"),
      },
      {
        name: "covered",
        render: () => <HandoffCard handoff={{ key: "cov", title: "Covered task", wake: "created", covered: true, coveredTodoTitle: "Other task" }} />,
        select: () => host.querySelector<HTMLElement>('[data-handoff-state="covered"]'),
        expectInk2: true,
      },
      {
        name: "failure",
        render: () => <HandoffCard handoff={{ key: "fail", title: "Failed task", wake: "created", failure: "No worker available" }} />,
        select: () => host.querySelector<HTMLElement>("[data-handoff-failure]"),
      },
      {
        name: "ended",
        render: () => <HandoffCard handoff={{ key: "end", title: "Closed task", wake: "created", todo: "t-closed", ended: true }} />,
        select: () => [...host.querySelectorAll<HTMLElement>("span")].find((el) => el.textContent === t("assistant-tasks.handoff_closed")) ?? null,
      },
      {
        name: "waitingPrerequisites",
        render: () => <HandoffCard handoff={{ key: "prereq", title: "Waiting task", wake: "created", waitingPrerequisites: true, waitingPrerequisiteLine: "Waiting for Setup", waitingPrerequisiteTitles: "Setup" }} />,
        select: () => host.querySelector<HTMLElement>("[data-handoff-prerequisites]"),
        expectInk2: true,
      },
      {
        name: "placement",
        render: () => <HandoffCard handoff={{ key: "place", title: "Queued task", wake: "created", placementWait: "Waiting for computer to come online." }} />,
        select: () => [...host.querySelectorAll<HTMLElement>("span")].find((el) => el.textContent === "Waiting for computer to come online.") ?? null,
        expectInk2: true,
      },
    ];

    for (const c of cases) {
      act(() => root.render(c.render()));
      const sub = c.select();
      expect(sub, c.name).not.toBeNull();
      expect(sub!.classList.contains("text-label"), `${c.name} should have text-label`).toBe(true);
      if (c.expectInk2) {
        expect(sub!.classList.contains("text-ink-2"), `${c.name} should have text-ink-2`).toBe(true);
      }
    }
  });
});

describe("HandoffHoverCard parity, covered retry copy, and typography", () => {
  it.each([
    ["en", "Superseded by retry", "Superseded", "Skipped"],
    ["zh-Hans", "已由重试启动的新任务覆盖", "已覆盖", "已跳过"],
    ["ja", "再試行したタスクで対応済み", "対応済み", "スキップ済み"],
  ] as const)(
    "hides brand avatar on covered hover preview, uses neutral idle status word, and avoids tautological retry copy in %s",
    async (lang, expectedRetry, expectedStatus, expectedSkipped) => {
      const previous = currentLanguage();
      try {
        await initI18n(lang);
        expect(t("assistant-tasks.handoff_covered_retry")).toBe(expectedRetry);
        expect(t("assistant-tasks.handoff_covered_status")).toBe(expectedStatus);
        expect(t("assistant-tasks.handoff_skipped")).toBe(expectedSkipped);

        // Same normalized title -> non-tautological retry copy, neutral idle state, no avatar on row or hover card.
        act(() => root.render(
          <HandoffCard handoff={{
            key: `cov-${lang}`, title: "Verify build output", wake: "created",
            covered: true, coveredTodoId: "t-new", coveredTodoTitle: "verify build output.",
            agentKind: "claude", launcher: "claude",
          }} />,
        ));
        const card = host.querySelector<HTMLElement>("[data-handoff-card]")!;
        expect(card.querySelector("[data-coding-agent-avatar]")).toBeNull();
        expect(card.querySelector('[data-handoff-mark] .status-mark[data-state="idle"]')).not.toBeNull();
        expect(card.querySelector('[data-handoff-state="covered"]')?.textContent).toBe(expectedRetry);
        expect(card.querySelector('[data-handoff-state="idle"]')?.textContent).toBe(expectedStatus);

        const preview = await openHover(card);
        expect(preview.querySelector("[data-coding-agent-avatar]")).toBeNull();
        expect(preview.querySelector('[data-handoff-hover-mark] .status-mark[data-state="idle"]')).not.toBeNull();
        const pill = preview.querySelector<HTMLElement>("[data-handoff-hover-state]")!;
        expect(pill.dataset.handoffHoverState).toBe("idle");
        expect(pill.textContent).toBe(expectedStatus);
        expect(pill.querySelector(".status-mark")).toBeNull();
        expect(preview.querySelector("[data-handoff-hover-detail]")?.textContent).toBe(expectedRetry);
        act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });

        // Distinct covering title still interpolates {title}, and skipped rows show Skipped status.
        act(() => root.render(
          <HandoffCard handoff={{
            key: `skip-${lang}`, title: "Initial check", wake: "created",
            covered: true, skipped: true, coveredTodoId: "t-other", coveredTodoTitle: "Consolidated audit",
          }} />,
        ));
        const skippedCard = host.querySelector<HTMLElement>("[data-handoff-card]")!;
        expect(skippedCard.querySelector('[data-handoff-state="covered"]')?.textContent).toBe(
          t("assistant-tasks.handoff_covered_by", { title: "Consolidated audit" }),
        );
        expect(skippedCard.querySelector('[data-handoff-state="idle"]')?.textContent).toBe(expectedSkipped);
      } finally {
        await initI18n(previous);
      }
    },
  );

  it("aligns HoverCard typography and omits duplicate StatusMark inside the status pill when CodingAgentAvatar is shown", async () => {
    Object.assign(getState(), {
      assistant: { manager: BUILTIN_MANAGER, conversations: [], collaboration_roles: true },
      machines: [{ id: baseSession.machine_id, name: "Example Mac", online: true }],
    });
    await act(async () => { applyCompleteSessions([baseSession]); });

    act(() => root.render(
      <HandoffCard handoff={{
        key: "live-hover", title: "Run regression suite", wake: "created",
        mid: baseSession.machine_id, sid: baseSession.session_id,
        preset: "dev", presetDisplayName: "Developer", agentKind: "claude",
      }} />,
    ));
    const card = host.querySelector<HTMLElement>("[data-handoff-card]")!;
    const preview = await openHover(card);

    expect(preview.querySelector("[data-coding-agent-avatar] [data-avatar-status]")).not.toBeNull();
    const titleEl = preview.querySelector<HTMLElement>("p.font-semibold")!;
    expect(titleEl.classList.contains("text-meta")).toBe(true);
    expect(titleEl.classList.contains("text-sm")).toBe(false);

    const statusPill = preview.querySelector<HTMLElement>("[data-handoff-hover-state]")!;
    expect(statusPill.classList.contains("text-label")).toBe(true);
    expect(statusPill.querySelector(".status-mark")).toBeNull();

    const roleChip = preview.querySelector<HTMLElement>("[data-handoff-hover-role]")!;
    expect(roleChip.classList.contains("text-label")).toBe(true);
  });

  it("displays reroute origin badge and hover reason when a plan task moved machines", async () => {
    const previous = currentLanguage();
    try {
      await initI18n("en");
      const plan: TaskPlan = {
        id: "plan-reroute",
        conversation: "conv-1",
        state: "started",
        created_at: at,
        tasks: [{
          title: "Run Linux integration suite",
          prompt: "Run checks",
          machine: "linux-backup",
          cwd: "/home/dev/repo",
          todo_id: "todo-reroute",
          reroute: {
            from_machine: "Linux Devbox",
            to_machine: "Linux Backup",
            reason: "Moved from Linux Devbox to Linux Backup: load exceeded limit",
          },
        }],
      };
      const reroutedSession: Session = { ...baseSession, machine_id: "linux-backup", session_id: "sess-rr" };
      Object.assign(getState(), {
        assistant: { manager: BUILTIN_MANAGER, conversations: [], collaboration_roles: false },
        machines: [
          { id: "linux-devbox", name: "Linux Devbox", online: true },
          { id: "linux-backup", name: "Linux Backup", online: true },
        ],
        todos: [{
          id: "todo-reroute",
          title: "Run Linux integration suite",
          origin: "conv-1",
          plan_id: plan.id,
          created_at: at,
          updated_at: at,
          agents: [{ machine_id: "linux-backup", session_id: "sess-rr", linked_at: at, agent: "claude" }],
        }],
      });
      await act(async () => { applyCompleteSessions([reroutedSession]); });

      const handoffs = planHandoffs(plan, { [plan.id]: plan }, getState(), at);
      expect(handoffs).toHaveLength(1);
      expect(handoffs[0]!.rerouteFrom).toBe("Linux Devbox");
      expect(handoffs[0]!.rerouteTo).toBe("Linux Backup");

      act(() => root.render(<HandoffCard handoff={handoffs[0]!} />));
      const card = host.querySelector<HTMLElement>("[data-handoff-card]")!;
      const device = card.querySelector<HTMLElement>("[data-handoff-device]")!;
      expect(device.getAttribute("data-handoff-device-rerouted")).toBe("true");
      expect(device.textContent).toContain("Linux Backup");
      expect(device.querySelector("[data-handoff-reroute]")?.textContent).toBe("Moved from Linux Devbox");
      expect(device.getAttribute("title")).toContain("Moved from Linux Devbox to Linux Backup");

      const preview = await openHover(card);
      const hoverReroute = preview.querySelector<HTMLElement>("[data-handoff-hover-reroute]")!;
      expect(hoverReroute).not.toBeNull();
      expect(hoverReroute.textContent).toContain("Moved from Linux Devbox to Linux Backup");
    } finally {
      await initI18n(previous);
    }
  });

  it("omits reroute indicator when from_machine matches to_machine", async () => {
    Object.assign(getState(), {
      assistant: { manager: BUILTIN_MANAGER, conversations: [], collaboration_roles: false },
      machines: [{ id: baseSession.machine_id, name: "Example Box", online: true }],
    });
    await act(async () => { applyCompleteSessions([baseSession]); });

    act(() => root.render(
      <HandoffCard handoff={{
        key: "same-machine", title: "Normal task", wake: "created",
        mid: baseSession.machine_id, sid: baseSession.session_id,
        rerouteFrom: "Example Box", rerouteTo: "Example Box",
      }} />,
    ));
    const device = host.querySelector<HTMLElement>("[data-handoff-device]")!;
    expect(device.getAttribute("data-handoff-device-rerouted")).toBeNull();
    expect(device.querySelector("[data-handoff-reroute]")).toBeNull();
  });
});
