// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { machineID, sessionID } from "../lib/ids-wire";
import { MANAGER_HEADER } from "../lib/manager-choice";
import { applyCompleteSessions, reset } from "../lib/store";
import type { Todo } from "../lib/todos";
import * as atoms from "../ui/atoms";
import { DecisionRevalidationGroup, OverviewNeedsYouDecisions } from "./OverviewNeedsYouDecisions";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = "2026-12-01T10:00:00Z";
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  history.replaceState(null, "", "/");
  reset();
  vi.unstubAllGlobals();
});

describe("OverviewNeedsYouDecisions", () => {
  it("shows direction label, links to to-do detail, and submits safe decision options", async () => {
    const calls: { url: string; method?: string; body?: unknown }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url: String(url), method: init?.method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
      return Response.json({ todos: [] });
    }));

    const safeDecision: Todo = {
      id: "todo_safe_1",
      title: "Roll out canary build",
      origin: "dir-search",
      effective_direction_id: "dir-search",
      effective_direction_name: "Search Platform",
      created_at: at,
      updated_at: at,
      supervision: { supervisor: "dir-search", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Choose rollout ratio" }] },
      ask: {
        outcome: "decide",
        asked_at: at,
        verdict: "Needs decision",
        question: "Proceed with 50% rollout?",
        recommend: "Roll out 50%",
        options: [{ label: "Roll out 50%", leads_to: "" }, { label: "Hold at 10%", leads_to: "" }],
      },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };

    act(() => root.render(<OverviewNeedsYouDecisions todos={[safeDecision]} />));

    const card = host.querySelector('[data-overview-decision="todo_safe_1"]')!;
    expect(card).not.toBeNull();
    expect(card.querySelector("[data-overview-decision-direction]")?.textContent).toBe("Search Platform");
    expect(card.textContent).toContain("Proceed with 50% rollout?");
    expect(card.querySelector<HTMLAnchorElement>("a")?.getAttribute("href")).toBe("/todos?id=todo_safe_1");

    const pickBtn = [...card.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Hold at 10%"));
    expect(pickBtn).toBeDefined();
    await act(async () => pickBtn!.click());

    const acceptCall = calls.find((c) => c.url.includes("/tasks/todo_safe_1/accept") && c.method === "POST");
    expect(acceptCall?.body).toEqual({ asked_at: at, option: "Hold at 10%" });
    expect(card.textContent).toContain(t("assistant-decisionrow.chosen", { option: "Hold at 10%" }));
  });

  it("offers a refused recorded answer only to send again, as it does a blocked round (#25490, #25534)", async () => {
    const calls: { url: string; body?: unknown }[] = [];
    let refuse = true;
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        calls.push({ url: String(url), body: JSON.parse(String(init.body)) });
        if (refuse) return Response.json({ error: "a dialog is open", code: "dialog_open", delivered: "none", recorded: true }, { status: 423 });
      }
      return Response.json({ todos: [] });
    }));
    const toast = vi.spyOn(atoms, "toast");
    const decision: Todo = {
      id: "todo_safe_2", title: "Roll out canary build", created_at: at, updated_at: at,
      supervision: { supervisor: "dir-search", state: "needs_user", reviews: [{ at, verdict: "needs_user" }] },
      ask: { outcome: "decide", asked_at: at, verdict: "Needs decision", question: "Proceed with 50% rollout?", recommend: "Roll out 50%",
        options: [{ label: "Roll out 50%", leads_to: "" }, { label: "Hold at 10%", leads_to: "" }] },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };
    act(() => root.render(<OverviewNeedsYouDecisions todos={[decision]} />));
    const card = () => host.querySelector('[data-overview-decision="todo_safe_2"]')!;
    const buttons = () => [...card().querySelectorAll<HTMLButtonElement>("button")];
    await act(async () => buttons().find((b) => b.textContent?.includes("Hold at 10%"))!.click());
    expect(toast).not.toHaveBeenCalled();
    expect(card().querySelector("[data-overview-kept]")?.textContent).toBe(t("todos.ask_blocked", { option: "Hold at 10%" }));
    expect(buttons().some((b) => b.textContent?.includes("Roll out 50%"))).toBe(false);
    refuse = false;
    await act(async () => buttons().find((b) => b.textContent === t("todos.ask_resend"))!.click());
    expect(calls.map((c) => c.body)).toEqual([{ asked_at: at, option: "Hold at 10%" }, { asked_at: at, option: "Hold at 10%" }]);
    expect(card().textContent).toContain(t("assistant-decisionrow.chosen", { option: "Hold at 10%" }));

    act(() => root.render(<OverviewNeedsYouDecisions todos={[{ ...decision, id: "todo_safe_3", ask: { ...decision.ask!, delivery: "blocked", chosen: "Roll out 50%" } }]} />));
    const blocked = host.querySelector('[data-overview-decision="todo_safe_3"]')!;
    expect(blocked.querySelector("[data-overview-kept]")?.textContent).toBe(t("todos.ask_blocked", { option: "Roll out 50%" }));
    expect([...blocked.querySelectorAll("button")].map((b) => b.textContent)).toEqual([t("todos.ask_resend"), t("assistant-brief.open")]);
    toast.mockRestore();
  });

  it("opens detail for review on irreversible or card-less review-only needs_user tasks instead of one-tap submit", async () => {
    const fetchMock = vi.fn(async () => Response.json({}));
    vi.stubGlobal("fetch", fetchMock);

    const irreversible: Todo = {
      id: "todo_irrev",
      title: "Drop archived shard",
      origin: "dir-storage",
      effective_direction_id: "dir-storage",
      effective_direction_name: "Storage",
      created_at: at,
      updated_at: at,
      supervision: { supervisor: "dir-storage", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Irreversible cleanup" }] },
      ask: {
        outcome: "decide",
        asked_at: at,
        verdict: "Irreversible cleanup",
        why_owner: "irreversible",
        options: [{ label: "Delete", leads_to: "" }, { label: "Keep", leads_to: "" }],
      },
    };
    const reviewOnly: Todo = {
      id: "todo_nocard",
      title: "Confirm external notice",
      origin: "dir-ops",
      effective_direction_id: "dir-ops",
      effective_direction_name: "Ops",
      created_at: at,
      updated_at: at,
      supervision: { supervisor: "dir-ops", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "No chat card sent; confirm plan" }] },
    };

    act(() => root.render(<OverviewNeedsYouDecisions todos={[irreversible, reviewOnly]} />));

    const irrevCard = host.querySelector('[data-overview-decision="todo_irrev"]')!;
    expect(irrevCard.textContent).not.toContain("Delete");
    const reviewBtn = [...irrevCard.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("approval-impact.review"));
    expect(reviewBtn).toBeDefined();
    await act(async () => reviewBtn!.click());
    expect(location.pathname + location.search).toBe("/todos?id=todo_irrev");
    expect(fetchMock).not.toHaveBeenCalled();

    const noCardEl = host.querySelector('[data-overview-decision="todo_nocard"]')!;
    expect(noCardEl.querySelector("[data-overview-decision-direction]")?.textContent).toBe("Ops");
    expect(noCardEl.textContent).toContain("No chat card sent; confirm plan");
  });

  it("opens detail review for terminal actions and changes to execution permission", async () => {
    const fetchMock = vi.fn(async () => Response.json({}));
    vi.stubGlobal("fetch", fetchMock);

    const terminalResumeOption: Todo = {
      id: "todo_term_opt",
      title: "Resume paused agent",
      origin: "dir-build",
      effective_direction_id: "dir-build",
      effective_direction_name: "Build",
      created_at: at,
      updated_at: at,
      supervision: { supervisor: "dir-build", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Resume in terminal" }] },
      ask: {
        outcome: "decide",
        asked_at: at,
        verdict: "Resume or restart?",
        options: [{ label: "Resume in terminal", leads_to: "" }, { label: "Start fresh", leads_to: "" }],
        terminal_option: "Resume in terminal",
        resume_terminal: { machine_id: machineID("box-1"), session_id: sessionID("sess-1") },
      },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };

    const resumeLinkOnly: Todo = {
      id: "todo_term_link",
      title: "Inspect stalled worker",
      origin: "dir-build",
      effective_direction_id: "dir-build",
      effective_direction_name: "Build",
      created_at: at,
      updated_at: at,
      supervision: { supervisor: "dir-build", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Inspect terminal" }] },
      ask: {
        outcome: "decide",
        asked_at: at,
        verdict: "Worker paused",
        options: [{ label: "Continue", leads_to: "" }, { label: "Cancel", leads_to: "" }],
        resume_terminal: { machine_id: machineID("box-1"), session_id: sessionID("sess-2") },
      },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 1 },
    };

    const terminalOptionOnly: Todo = {
      id: "todo_term_label_only",
      title: "Manual terminal resume",
      origin: "dir-build",
      effective_direction_id: "dir-build",
      effective_direction_name: "Build",
      created_at: at,
      updated_at: at,
      supervision: { supervisor: "dir-build", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Resume manually" }] },
      ask: {
        outcome: "decide",
        asked_at: at,
        verdict: "Manual resume required",
        options: [{ label: "Open terminal", leads_to: "" }, { label: "Abort", leads_to: "" }],
        terminal_option: "Open terminal",
      },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 2 },
    };

    const execution: Todo = {
      ...terminalOptionOnly, id: "todo_execution", title: "Review fixes",
      ask: { outcome: "decide", asked_at: at, verdict: "Begin fixes?", options: [
        { label: "Start fixes", leads_to: "Local changes only", grants_execute: true,
          execution_permission: { mode: "auto", source: "agent", allowed_modes: ["auto"] } },
        { label: "Keep report", leads_to: "" },
      ] },
    };
    act(() => root.render(<OverviewNeedsYouDecisions todos={[terminalResumeOption, resumeLinkOnly, terminalOptionOnly, execution]} />));

    for (const [id, hiddenOption] of [
      ["todo_term_opt", "Resume in terminal"],
      ["todo_term_link", "Continue"],
      ["todo_term_label_only", "Open terminal"],
      ["todo_execution", "Start fixes"],
    ] as const) {
      const card = host.querySelector(`[data-overview-decision="${id}"]`)!;
      expect(card).not.toBeNull();
      const buttons = [...card.querySelectorAll<HTMLButtonElement>("button")];
      expect(buttons.map((b) => b.textContent)).toEqual([t("approval-impact.review")]);
      expect(buttons.some((b) => b.textContent?.includes(hiddenOption))).toBe(false);
      await act(async () => buttons[0].click());
      expect(location.pathname + location.search).toBe(`/todos?id=${id}`);
    }

    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("treats HTTP 409 as already handled, refreshes todos, and preserves the manager header without an error toast", async () => {
    const toastSpy = vi.spyOn(atoms, "toast");
    const calls: { url: string; method?: string; headers?: Record<string, string> }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      const headers = new Headers(init?.headers);
      calls.push({ url: String(url), method: init?.method, headers: Object.fromEntries(headers.entries()) });
      if (String(url).includes("/accept")) {
        return new Response(JSON.stringify({ error: "already answered", code: "conflict" }), {
          status: 409,
          headers: { "Content-Type": "application/json" },
        });
      }
      return Response.json({ todos: [] });
    }));

    const todo: Todo = {
      id: "todo_409",
      title: "Pick deployment window",
      manager: "work",
      origin: "dir-release",
      effective_direction_id: "dir-release",
      effective_direction_name: "Release",
      created_at: at,
      updated_at: at,
      supervision: { supervisor: "dir-release", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Pick window" }] },
      ask: { outcome: "decide", asked_at: at, verdict: "Pick window", options: [{ label: "Tonight", leads_to: "" }, { label: "Tomorrow", leads_to: "" }] },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };

    act(() => root.render(<OverviewNeedsYouDecisions todos={[todo]} />));
    const btn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Tonight"));
    await act(async () => btn!.click());

    const acceptCall = calls.find((c) => c.url.includes("/tasks/todo_409/accept"));
    expect(acceptCall?.headers?.[MANAGER_HEADER.toLowerCase()]).toBe("work");
    expect(calls.some((c) => /\/todos(?:\?|$)/.test(c.url))).toBe(true);
    expect(host.textContent).toContain(t("assistant-brief.handled"));
    expect(toastSpy).not.toHaveBeenCalled();
    toastSpy.mockRestore();
  });

  it("retries transient empty 503 gateway gaps on one-tap accept while preserving the manager header", async () => {
    const toastSpy = vi.spyOn(atoms, "toast");
    let acceptAttempts = 0;
    const managerHeaders: (string | null)[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (String(url).includes("/accept")) {
        acceptAttempts++;
        managerHeaders.push(new Headers(init?.headers).get(MANAGER_HEADER));
        if (acceptAttempts === 1) {
          return new Response("", { status: 503 });
        }
        return Response.json({ delivered: "agent" });
      }
      return Response.json({ todos: [] });
    }));

    const todo: Todo = {
      id: "todo_retry",
      title: "Approve cache warmup",
      manager: "ops",
      origin: "dir-ops",
      effective_direction_id: "dir-ops",
      effective_direction_name: "Ops",
      created_at: at,
      updated_at: at,
      supervision: { supervisor: "dir-ops", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Warm cache?" }] },
      ask: { outcome: "decide", asked_at: at, verdict: "Warm cache?", options: [{ label: "Warm now", leads_to: "" }, { label: "Wait", leads_to: "" }] },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };

    act(() => root.render(<OverviewNeedsYouDecisions todos={[todo]} />));
    const btn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Warm now"));
    await act(async () => btn!.click());

    expect(acceptAttempts).toBe(2);
    expect(managerHeaders).toEqual(["ops", "ops"]);
    expect(host.textContent).toContain(t("assistant-decisionrow.chosen", { option: "Warm now" }));
    expect(toastSpy).not.toHaveBeenCalled();
    toastSpy.mockRestore();
  });

  it("renders the revalidation group collapsed with a separate count and keeps each row link reachable", async () => {
    const stale: Todo = {
      id: "todo_recheck_one",
      title: "Old disk decision",
      created_at: at,
      updated_at: at,
      lifecycle_state: "expired",
      supervision: { supervisor: "dir-ops", state: "needs_user" },
      ask: { outcome: "decide", asked_at: at, verdict: "Delete logs?" },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };
    act(() => root.render(<DecisionRevalidationGroup todos={[stale]} />));

    const group = host.querySelector("[data-overview-recheck-group]")!;
    expect(group).not.toBeNull();
    expect(group.querySelector("[data-overview-recheck-count]")?.textContent).toBe("1");
    const toggle = group.querySelector<HTMLButtonElement>("[data-overview-recheck-toggle]")!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    // The row and its /todos?id= link stay in the DOM even while the disclosure is collapsed.
    const row = group.querySelector('[data-overview-decision="todo_recheck_one"]')!;
    expect(row).not.toBeNull();
    expect(row.getAttribute("data-decision-freshness")).toBe("recheck");
    expect(row.querySelector<HTMLAnchorElement>("a")?.getAttribute("href")).toBe("/todos?id=todo_recheck_one");

    await act(async () => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
  });

  it("renders nothing for an empty revalidation group", () => {
    act(() => root.render(<DecisionRevalidationGroup todos={[]} />));
    expect(host.querySelector("[data-overview-recheck-group]")).toBeNull();
  });

  it("shows a lightweight GitHub auth missing tag for pr_read_failed rows without affecting unmerged or non-auth unverified rows", () => {
    const authFailed: Todo = {
      id: "t1",
      title: "Merge fix PR",
      created_at: at,
      updated_at: at,
      supervision: {
        supervisor: "s1",
        state: "needs_user",
        check: {
          delivery_verification: {
            schema_version: 1,
            checked_at: at,
            checks: [
              {
                kind: "pr",
                status: "unverified",
                reason: "pr_read_failed",
                summary: "PR status was not checked: GitHub authentication unavailable",
                url: "https://github.com/org/app/pull/42",
              },
            ],
          },
        },
      },
      ask: { outcome: "decide", asked_at: at, verdict: "Could not verify merged PR" },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };
    const notMerged: Todo = {
      id: "t2",
      title: "PR still open",
      created_at: at,
      updated_at: at,
      check: {
        verdict: "undelivered",
        at,
        delivery_verification: {
          schema_version: 1,
          checked_at: at,
          checks: [
            {
              kind: "pr",
              status: "mismatch",
              reason: "pr_not_merged",
              summary: "The closeout says merged=yes, but the PR is open.",
              url: "https://github.com/org/app/pull/43",
            },
          ],
        },
      },
      ask: { outcome: "decide", asked_at: at, verdict: "Waiting for PR merge" },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };
    const nonAuthUnverified: Todo = {
      id: "t3",
      title: "No PR linked",
      created_at: at,
      updated_at: at,
      check: {
        verdict: "undelivered",
        at,
        delivery_verification: {
          schema_version: 1,
          checked_at: at,
          checks: [
            {
              kind: "pr",
              status: "unverified",
              reason: "no_linked_pr",
              summary: "No pull request was linked to this result.",
            },
          ],
        },
      },
      ask: { outcome: "decide", asked_at: at, verdict: "Confirm delivery" },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };

    act(() => root.render(<OverviewNeedsYouDecisions todos={[authFailed, notMerged, nonAuthUnverified]} />));

    const authCard = host.querySelector('[data-overview-decision="t1"]')!;
    const authTag = authCard.querySelector("[data-overview-pr-auth-missing]");
    expect(authTag).not.toBeNull();
    expect(authTag?.textContent).toBe(t("todos.pr_auth_missing_badge"));

    expect(host.querySelector('[data-overview-decision="t2"] [data-overview-pr-auth-missing]')).toBeNull();
    expect(host.querySelector('[data-overview-decision="t3"] [data-overview-pr-auth-missing]')).toBeNull();
  });

  it("hides the auth tag with delivery_gate off unless the task explicitly keeps a gate", () => {
    applyCompleteSessions([{ machine_id: "m", session_id: "s" } as never], [], {
      assistant: { manager: "assistant", machine_id: "m", delivery_gate: "off", conversations: [] },
    });
    const todo: Todo = {
      id: "off",
      title: "Close task",
      manager: "assistant",
      created_at: at,
      updated_at: at,
      check: {
        verdict: "undelivered",
        at,
        delivery_verification: {
          checks: [{ kind: "pr", status: "unverified", reason: "pr_read_failed", summary: "GitHub authentication unavailable", url: "https://github.com/org/app/pull/42" }],
        },
      },
      ask: { outcome: "decide", asked_at: at, verdict: "Review" },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };
    act(() => root.render(<OverviewNeedsYouDecisions todos={[todo]} />));
    expect(host.querySelector("[data-overview-pr-auth-missing]")).toBeNull();

    act(() => root.render(<OverviewNeedsYouDecisions todos={[{ ...todo, delivery_gate: "merged" }]} />));
    expect(host.querySelector("[data-overview-pr-auth-missing]")).not.toBeNull();
  });
});
