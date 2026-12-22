import { renderToStaticMarkup } from "react-dom/server";
import { beforeAll, describe, expect, it, vi } from "vitest";
import type { Todo } from "../lib/todos";
import type { Interaction, Machine, Session } from "../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  const kept = new Map<string, string>();
  g.localStorage = { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v), removeItem: (k: string) => void kept.delete(k) };
});

const fake = vi.hoisted(() => ({
  sessions: [] as Session[],
  interactions: [] as Interaction[],
  machines: [] as Machine[],
  todos: [] as Todo[],
}));

vi.mock("../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) =>
      select({ ...real.getState(), loaded: true, machines: fake.machines, interactions: fake.interactions, todos: fake.todos }),
  };
});

vi.mock("../lib/sessions", async (importOriginal) => {
  const real = await importOriginal<typeof import("../lib/sessions")>();
  return { ...real, useAgentSessions: () => fake.sessions };
});

vi.mock("./extensions/ExtensionPlaces", () => ({
  OverviewCards: () => null,
  OverviewArrangeButton: () => null,
  OverviewArranging: () => null,
}));

const { Home } = await import("./Home");
const { loadPages } = await import("../lib/lazy-page");
const { t } = await import("../i18n");

// Recent enough to stay in the urgent/current group under the conservative fourteen-day age rule.
const at = new Date(Date.now() - 3_600_000).toISOString();

describe("Home cross-direction needs_user decisions", () => {
  // Every case first loads Home's lazy pages. The first load of that graph is a cold transform that took the first
  // case past 5 s (#32595); loading it once here, with its own budget, leaves the cases' own calls quick.
  beforeAll(async () => {
    await loadPages();
  }, 60_000);

  it("surfaces cross-direction needs_user to-do decisions in Overview with direction label and waiting count", async () => {
    await loadPages();
    fake.interactions = [];
    fake.todos = [
      {
        id: "todo_dir_decision",
        title: "Approve canary rollout",
        origin: "dir-release",
        effective_direction_id: "dir-release",
        effective_direction_name: "Release Pipeline",
        created_at: at,
        updated_at: at,
        supervision: { supervisor: "dir-release", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Choose traffic split" }] },
        ask: { outcome: "decide", asked_at: at, verdict: "Choose traffic split", recommend: "50%", options: [{ label: "50%", leads_to: "" }, { label: "10%", leads_to: "" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      },
    ];
    try {
      const html = renderToStaticMarkup(<Home onToggleSidebar={() => {}} />);
      expect(html).toContain("data-overview-needs-you");
      expect(html).toContain('data-overview-decision="todo_dir_decision"');
      expect(html).toContain("Release Pipeline");
      expect(html).toContain(t("overview-morning.needs", { count: 1 }));
    } finally {
      fake.todos = [];
    }
  });

  it("does not duplicate or double-count a needs_user to-do whose view reason is agent_asks or held for_briefing", async () => {
    await loadPages();
    const ix: Interaction = { id: "ix_agent_ask", kind: "permission", machine_id: "mac", session_id: "s1", tool_name: "Bash", tool_input: { command: "git status" } };
    fake.interactions = [ix];
    fake.todos = [
      {
        id: "todo_cw_agent",
        title: "Finalize dining list",
        origin: "dir-travel",
        effective_direction_id: "dir-travel",
        effective_direction_name: "Travel",
        created_at: at,
        updated_at: at,
        agents: [{ machine_id: "mac", session_id: "s1", linked_at: at }],
        supervision: { supervisor: "dir-travel", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Deferred decision" }] },
        ask: { outcome: "decide", asked_at: at, verdict: "Deferred decision", for_briefing: true, options: [{ label: "A", leads_to: "" }, { label: "B", leads_to: "" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
      },
      {
        id: "todo_active_agent_ask",
        title: "Ship migration",
        origin: "dir-infra",
        effective_direction_id: "dir-infra",
        effective_direction_name: "Infra",
        created_at: at,
        updated_at: at,
        agents: [{ machine_id: "mac", session_id: "s1", linked_at: at }],
        supervision: { supervisor: "dir-infra", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Waiting on run" }] },
        ask: { outcome: "decide", asked_at: at, verdict: "Waiting on run", options: [{ label: "Go", leads_to: "" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
      },
    ];
    try {
      const html = renderToStaticMarkup(<Home onToggleSidebar={() => {}} />);
      expect(html).toContain(t("overview-morning.needs", { count: 1 }));
      expect(html).toContain('data-overview-request="ix_agent_ask"');
      expect(html).not.toContain('data-overview-decision="todo_cw_agent"');
      expect(html).not.toContain('data-overview-decision="todo_active_agent_ask"');
    } finally {
      fake.interactions = [];
      fake.todos = [];
    }
  });
  it("shows a for_briefing owner decision and its count immediately without an interaction", async () => {
    await loadPages();
    fake.interactions=[];
    fake.todos=[{id:"held-owner-decision",title:"Pick the release window",origin:"release",created_at:at,updated_at:at,supervision:{supervisor:"release",state:"needs_user"},ask:{outcome:"decide",asked_at:at,verdict:"Pick a window",for_briefing:true},view:{phase:"needs_you",section:"needs_you",reason:"can_wait",can_wait:true,rank:0}}];
    try {
      const html=renderToStaticMarkup(<Home onToggleSidebar={()=>{}} />);
      expect(html).toContain(t("overview-morning.needs",{count:1}));
      expect(html).toContain('data-overview-decision="held-owner-decision"');
    } finally {fake.todos=[];fake.interactions=[];}
  });

  it("keeps the headline follow-up count amber while Needs-you keeps the system blue", async () => {
    await loadPages();
    fake.interactions = [];
    fake.todos = [
      {
        id: "todo_dir_decision",
        title: "Approve canary rollout",
        origin: "dir-release",
        effective_direction_id: "dir-release",
        effective_direction_name: "Release Pipeline",
        created_at: at,
        updated_at: at,
        supervision: { supervisor: "dir-release", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Choose traffic split" }] },
        ask: { outcome: "decide", asked_at: at, verdict: "Choose traffic split", recommend: "50%", options: [{ label: "50%", leads_to: "" }, { label: "10%", leads_to: "" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      },
      // overdue, so followRows puts it in the morning headline's follow-up count
      { id: "todo_follow", title: "Send the invoice", created_at: at, updated_at: at, due_at: new Date(Date.now() - 2 * 86_400_000).toISOString() },
    ];
    try {
      const html = renderToStaticMarkup(<Home onToggleSidebar={() => {}} />);
      const headline = html.match(/<h1[^>]*>([\s\S]*?)<\/h1>/)?.[1] ?? "";
      // the follow-up number stays amber, matching the FollowUps section heading below
      expect(headline).toContain('class="text-attention"');
      expect(headline).toContain("text-status-needs-ink");
      // the Overview Needs-you dot and the Needs-you section count keep the system blue
      expect(html).toContain('class="mr-1.5 inline-block size-1.5 rounded-full bg-status-needs align-middle"');
      expect(html).toContain("text-status-needs-ink");
      expect(html).not.toContain('class="size-1.5 rounded-full bg-attention"');
    } finally {
      fake.todos = [];
    }
  });

  it("splits stale decisions into a separate revalidation group with its own count while keeping every link", async () => {
    await loadPages();
    fake.interactions = [];
    const oldAskedAt = new Date(Date.now() - 21 * 86_400_000).toISOString();
    const recheckAskedAt = new Date(Date.now() - 26 * 3_600_000).toISOString();
    fake.todos = [
      {
        id: "todo_fresh_decision",
        title: "Approve canary rollout",
        origin: "dir-release",
        effective_direction_id: "dir-release",
        effective_direction_name: "Release Pipeline",
        created_at: at,
        updated_at: at,
        supervision: { supervisor: "dir-release", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Choose traffic split" }] },
        ask: { outcome: "decide", asked_at: at, verdict: "Choose traffic split", options: [{ label: "50%", leads_to: "" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      },
      {
        id: "todo_stale_decision",
        title: "Old disk cleanup choice",
        origin: "dir-ops",
        effective_direction_id: "dir-ops",
        effective_direction_name: "Ops",
        created_at: oldAskedAt,
        updated_at: oldAskedAt,
        lifecycle_state: "active",
        last_reviewed_at: new Date(Date.now() - 3_600_000).toISOString(),
        ask: { outcome: "decide", asked_at: oldAskedAt, verdict: "Delete old logs?" },
        supervision: { supervisor: "dir-ops", state: "needs_user", reviews: [{ at: oldAskedAt, verdict: "needs_user", reason: "Delete old logs?" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 1 },
      },
      {
        id: "todo_recheck_ask_26h",
        title: "Unanswered ask the sweep marked needs_recheck",
        created_at: recheckAskedAt,
        updated_at: recheckAskedAt,
        lifecycle_state: "needs_recheck",
        expires_at: new Date(Date.now() + 5 * 86_400_000).toISOString(),
        last_reviewed_at: new Date(Date.now() - 3_600_000).toISOString(),
        supervision: { supervisor: "dir-ops", state: "needs_user", reviews: [{ at: recheckAskedAt, verdict: "needs_user", reason: "Rotate key?" }] },
        ask: { outcome: "decide", asked_at: recheckAskedAt, verdict: "Rotate key?" },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 2 },
      },
      {
        id: "todo_aged_legacy",
        title: "Legacy question without lifecycle clocks",
        created_at: oldAskedAt,
        updated_at: oldAskedAt,
        supervision: { supervisor: "dir-legacy", state: "needs_user", reviews: [{ at: oldAskedAt, verdict: "needs_user" }] },
        ask: { outcome: "decide", asked_at: oldAskedAt, verdict: "Answer the old question" },
      },
    ];
    try {
      const html = renderToStaticMarkup(<Home onToggleSidebar={() => {}} />);
      // The urgent headline counts the fresh decision and the 26h needs_recheck ask (no direct interactions):
      // the sweep's routine needs_recheck state never demotes, and a just-stamped last_reviewed_at never promotes.
      expect(html).toContain(t("overview-morning.needs", { count: 2 }));
      // The urgent section count is two, while the revalidation group carries its own count of two.
      expect(html).toContain(`<span class="sr-only">${t("lib-state-labels.needs_you")}: 2</span>`);
      expect(html).toMatch(/data-overview-decision="todo_recheck_ask_26h" data-decision-freshness="current"/);
      expect(html).toMatch(/data-overview-decision="todo_stale_decision" data-decision-freshness="recheck"/);
      expect(html).toContain("data-overview-recheck-group");
      const recheckCount = html.match(/data-overview-recheck-count[^>]*>(\d+)</)?.[1];
      expect(recheckCount).toBe("2");
      expect(html).toContain(t("overview-morning.decision_recheck_title"));
      // Both stale rows stay in the markup with their /todos?id= links; nothing is removed or closed.
      expect(html).toContain('data-overview-decision="todo_stale_decision"');
      expect(html).toContain('data-overview-decision="todo_aged_legacy"');
      expect(html).toContain('href="/todos?id=todo_stale_decision"');
      expect(html).toContain('href="/todos?id=todo_aged_legacy"');
      // The fresh row is not tagged as recheck.
      expect(html).toContain('data-decision-freshness="current"');
    } finally {
      fake.todos = [];
    }
  });

  it("keeps direct pending interactions in the headline count alongside current decisions", async () => {
    await loadPages();
    fake.interactions = [{ id: "ix_perm", kind: "permission", machine_id: "mac", session_id: "s1", tool_name: "Bash", tool_input: { command: "ls" } }];
    fake.todos = [
      {
        id: "todo_fresh_decision",
        title: "Fresh owner choice",
        created_at: at,
        updated_at: at,
        supervision: { supervisor: "dir-fresh", state: "needs_user" },
        ask: { outcome: "decide", asked_at: at, verdict: "Pick" },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      },
      {
        id: "todo_stale_decision",
        title: "Stale owner choice",
        created_at: new Date(Date.now() - 30 * 86_400_000).toISOString(),
        updated_at: new Date(Date.now() - 30 * 86_400_000).toISOString(),
        lifecycle_state: "expired",
        ask: { outcome: "decide", asked_at: new Date(Date.now() - 30 * 86_400_000).toISOString(), verdict: "Old" },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 1 },
      },
    ];
    try {
      const html = renderToStaticMarkup(<Home onToggleSidebar={() => {}} />);
      // One direct interaction + one current decision; the stale decision is excluded from the headline.
      expect(html).toContain(t("overview-morning.needs", { count: 2 }));
    } finally {
      fake.interactions = [];
      fake.todos = [];
    }
  });
});

it.each([
  [false, "Choose a topic", "Choose a topic"],
  [false, "  ", undefined],
  [false, "Open /private/log", undefined],
  [true, undefined, undefined],
] as const)("routes an uncarded wait by terminal access (%s, %s)", async (terminal, reason, shown) => {
  await loadPages();
  fake.sessions = [{ machine_id: "mac", session_id: "s1", status: "blocked", state: "needs_you", title: "Review",
    cwd: "", attention_reason: reason, capabilities: { read: true, send: true, terminal } }];
  try {
    const html = renderToStaticMarkup(<Home onToggleSidebar={() => {}} />);
    expect(html).toContain(`/s/mac/s1?view=${terminal ? "term" : "chat"}`);
    expect(html).toContain(terminal ? t("overview-morning.open_terminal") : t("overview-morning.open_session"));
    if (terminal) expect(html).toContain(t("lib-state-labels.terminal_dialog"));
    else {
      expect(html).not.toContain(t("lib-state-labels.terminal_dialog"));
      expect(html).not.toContain("Open /private/log");
      if (shown) expect(html).toContain(shown);
    }
  } finally {
    fake.sessions = [];
  }
});
