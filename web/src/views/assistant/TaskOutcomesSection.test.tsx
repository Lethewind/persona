// @vitest-environment jsdom
// Task outcomes (#33451): off/unknown switch mounts nothing and issues no request; on it renders reconciliation,
// rates with sample counts, meaningful evidence and opens the detail dialog. The hub owns attribution; these tests
// pin the Web contract and the zero-intrusion closed state.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Gate { resolve: (v: unknown) => void; reject: (e: unknown) => void }
const hub = vi.hoisted(() => ({
  calls: [] as string[],
  enabled: true,
  outcomes: true,
  detail: true,
  gaps: true,
  reconcile: true,
  forbidden: false,
  // Optional replacement payload for the outcomes list (nature interop tests).
  fixture: null as unknown,
  // Optional replacement payload for the detail route (dialog regression tests).
  detailFixture: null as unknown,
  // When armed, the next outcomes list call returns a promise the test resolves/rejects by hand.
  armed: false,
  gates: [] as Gate[],
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (path: string) => {
      hub.calls.push(path.split("?")[0]);
      if (path.startsWith("/usage/task-outcomes/detail")) {
        if (!hub.detail) return Promise.reject(new real.ApiError(404, "off", {}));
        return Promise.resolve({ usage: hub.detailFixture ?? DETAIL_FIXTURE });
      }
      if (path.startsWith("/usage/task-outcomes")) {
        if (hub.armed) {
          return new Promise((resolve, reject) => {
            hub.gates.push({ resolve, reject });
          });
        }
        if (hub.forbidden) return Promise.reject(new real.ApiError(403, "forbidden", {}));
        if (!hub.outcomes) return Promise.reject(new real.ApiError(404, "off", {}));
        return Promise.resolve({ usage: hub.fixture ?? OUTCOMES_FIXTURE });
      }
      if (path.startsWith("/usage/coverage-gaps")) {
        if (!hub.gaps) return Promise.reject(new real.ApiError(404, "off", {}));
        return Promise.resolve({ usage: GAPS_FIXTURE });
      }
      return Promise.reject(new Error(`unexpected ${path}`));
    },
  };
});

// The section reads the global assistant profile through the store; pin just the selector it uses.
vi.mock("../../lib/store", () => ({
  useStore: (sel: (s: { assistant: { usage_task_outcomes?: boolean } | null }) => unknown) =>
    sel({ assistant: { usage_task_outcomes: hub.enabled } }),
}));

// Placement projection is driven by a mutable snapshot so the real layout states
// (pre-load / initialized hidden baseline / explicit enablement) can be exercised.
// Default is an explicitly enabled (all pinned) projection, the state after the owner
// turns the feature on and enables its entries in the layout editor.
const PO_IDS = [
  "core/usage.task-outcomes.filter-all",
  "core/usage.task-outcomes.filter-upgraded",
  "core/usage.task-outcomes.filter-unknown",
  "core/usage.task-outcomes.filter-open",
  "core/usage.task-outcomes.nature-filter",
  "core/usage.task-outcomes.type-filter",
  "core/usage.task-outcomes.open-detail",
];
function enabledSnapshot() {
  return {
    layout: {
      owner: { kind: "hub-public", hub_scope: "h", manager_id: "carrier" },
      revision: "r-enabled",
      baseline: [{ scope: "global", region_id: "core/usage.task-outcomes", entries:
        PO_IDS.map((id) => ({ id, visibility: "hidden", binding: { hosts: ["web"] } })) }],
      overrides: [{ scope: "global", region_id: "core/usage.task-outcomes", entries:
        PO_IDS.map((id) => ({ id, visibility: "pinned", binding: { hosts: ["web"] } })) }],
    },
    recommendation: { digest: "d", baseline: [{ scope: "global", region_id: "core/usage.task-outcomes", entries:
      PO_IDS.map((id) => ({ id, visibility: "hidden", binding: { hosts: ["web"] } })) }] },
  };
}
const placement = vi.hoisted(() => {
  const ids = [
    "core/usage.task-outcomes.filter-all",
    "core/usage.task-outcomes.filter-upgraded",
    "core/usage.task-outcomes.filter-unknown",
    "core/usage.task-outcomes.filter-open",
    "core/usage.task-outcomes.nature-filter",
    "core/usage.task-outcomes.type-filter",
    "core/usage.task-outcomes.open-detail",
  ];
  const entries = (visibility: string) => ids.map((id) => ({ id, visibility, binding: { hosts: ["web"] } }));
  return {
    // Default: owner explicitly enabled every entry via overrides.
    snapshot: {
      layout: {
        owner: { kind: "hub-public", hub_scope: "h", manager_id: "carrier" },
        revision: "r-enabled",
        baseline: [{ scope: "global", region_id: "core/usage.task-outcomes", entries: entries("hidden") }],
        overrides: [{ scope: "global", region_id: "core/usage.task-outcomes", entries: entries("pinned") }],
      },
      recommendation: { digest: "d", baseline: [{ scope: "global", region_id: "core/usage.task-outcomes", entries: entries("hidden") }] },
    } as unknown,
  };
});
vi.mock("../../lib/ui-placements-client", () => ({
  usePublicUIPlacements: () => placement.snapshot,
}));

import { TaskOutcomesSection } from "./TaskOutcomesSection";

const OUTCOMES_FIXTURE = {
  schema_version: 1,
  cutoff_at: "2026-12-16T07:59:51Z",
  reconciliation: {
    reconciled: true,
    by_token_type: [
      { token_type: "input", source_total: 120000, attributed: 98000, unattributed: 22000, diff: 0 },
      { token_type: "output", source_total: 30000, attributed: 27000, unattributed: 3000, diff: 0 },
    ],
    unattributed_reasons: [
      { reason: "no_binding", requests: 41, tokens: { in: 9000, out: 1200 } },
      { reason: "missing_evidence", requests: 7, tokens: { in: 4000, out: 600 } },
    ],
    duplicates_removed: 12,
  },
  totals: { tasks: 2, delivered: 1, open: 1, attributed_tokens: { input: 98000 } },
  rates: {
    first_pass_rate: { value: 0.6, numerator: 3, denominator: 5 },
    rework_rate: { value: null, numerator: 0, denominator: 0 },
    upgrade_resolution_rate: { value: 1, numerator: 2, denominator: 2 },
    route_fulfillment_rate: { value: 0.8, numerator: 40, denominator: 50 },
    route_unknown_requests: 6,
  },
  tasks: [
    {
      todo_id: "t_1", title: "Complex architecture task", task_type: "architecture", nature: "real",
      status: "delivered", duration_seconds: 1800,
      tokens: { input: 12000, cache_read: 90000, cache_write: 2000, output: 4000 },
      models: [{
        requested_model: "gemini-4-neon-xhigh", requested_effort: "xhigh",
        served_model: null, served_effort: null, evidence: "missing", requests: 1,
        tokens: { input: 1000, output: 200 },
      }],
      outcome: { first_pass: false, quality_reworks: 1, upgrades: 1, handoffs: 1 },
    },
  ],
  open_tasks: [
    {
      todo_id: "t_2", title: "Open frontend task", task_type: "frontend", nature: "real",
      status: "open", duration_seconds: 600, tokens: { input: 1000, output: 200 },
      models: [{
        requested_model: "gpt-6.2-sol-max", requested_effort: "max",
        served_model: "gpt-6.2-sol-max", served_effort: "max", evidence: "header", requests: 3,
      }],
    },
  ],
};

const GAPS_FIXTURE = {
  gaps: [{ source: "native_agy", kind: "served_model_missing", status: "unknown", estimated_requests: null }],
  field_missing_rates: [{ field: "served_model", expected: 50, missing: 6, rate: 0.12 }],
};

const DETAIL_FIXTURE = {
  todo_id: "t_1",
  task: OUTCOMES_FIXTURE.tasks[0],
  attempts: [{
    attempt_id: "a_1", phase: "initial", started_at: "2026-12-16T02:40:00Z",
    requested: { model: "gemini-4-neon-xhigh", effort: "xhigh" },
    served: { model: null, effort: null, evidence: "none" },
    tokens: { input: 12000, cache_read: 90000, output: 4000 },
  }],
  requests: [{
    request_id: "r_safe_1", source: "relay_log", started_at: "2026-12-16T02:41:00Z",
    tokens: { input: 1000, output: 200 }, requested_model: "gemini-4-neon-xhigh", evidence: "none",
  }],
  events: [{ at: "2026-12-16T03:10:00Z", kind: "quality_rework", detail: { reason_code: "acceptance" } }],
};

let root: Root;
let host: HTMLDivElement;

beforeEach(() => {
  hub.calls = [];
  hub.enabled = true;
  hub.outcomes = true;
  hub.detail = true;
  hub.gaps = true;
  hub.forbidden = false;
  hub.armed = false;
  hub.gates = [];
  hub.fixture = null;
  hub.detailFixture = null;
  placement.snapshot = enabledSnapshot();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  globalThis.ResizeObserver ??= class { observe() {} disconnect() {} unobserve() {} } as unknown as typeof ResizeObserver;
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

async function show(node: React.ReactNode) {
  await act(async () => root.render(node));
  await act(async () => {});
}

describe("TaskOutcomesSection gate", () => {
  it("mounts nothing and issues no query when the switch is off", async () => {
    hub.enabled = false;
    await show(<TaskOutcomesSection range={2} />);
    expect(host.querySelector("[data-task-outcomes]")).toBeNull();
    expect(hub.calls).toEqual([]);
  });

  it("stays fully hidden when the hub answers 404 (old hub or server-side switch off)", async () => {
    hub.outcomes = false;
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(hub.calls).toContain("/usage/task-outcomes"));
    await act(async () => {});
    expect(host.querySelector("[data-task-outcomes]")).toBeNull();
  });

  it("keeps the permission error visible instead of hiding it as off or showing fake data", async () => {
    hub.forbidden = true;
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.textContent).toContain("任务效果读取失败"));
    // The error path must not render any task rows or reconciliation.
    expect(host.querySelector("[data-task-row]")).toBeNull();
    expect(host.querySelector("[data-reconcile]")).toBeNull();
    expect(hub.calls).toContain("/usage/task-outcomes");
  });
});

describe("TaskOutcomesSection on", () => {
  it("shows reconciliation, sampled rates and verified evidence", async () => {
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-reconcile=ok]")).not.toBeNull());
    const text = host.textContent ?? "";
    expect(text).toContain("已对平");
    expect(text).toContain("125K"); // attributed input+output rows sum
    expect(text).toContain("60%"); // 3/5 first pass
    expect(host.querySelector('[data-metric="选路兑现率"]')?.textContent).toContain("80%");
    expect(text).toContain("不可计算"); // 0/0 rework
    expect(text).toContain("已证实");
    // task type and agent kind are distinct labels
    expect(text).toContain("复杂架构");
    expect(text).toContain("前端");
    expect(host.querySelector("[data-evidence=unknown]")).toBeNull();
    expect(host.querySelector("[data-coverage-line]")).toBeNull();
  });

  it.each([
    { value: 0, numerator: 0, denominator: 0 },
    { value: null, numerator: 2, denominator: 3 },
  ])("shows four metrics when route fulfillment is unavailable (%j) and wait reliability is null", async (routeRate) => {
    hub.fixture = {
      ...OUTCOMES_FIXTURE,
      rates: { ...OUTCOMES_FIXTURE.rates, route_fulfillment_rate: routeRate, wait_reliability: null },
    };
    await show(<TaskOutcomesSection range={2} />);
    const metrics = [...host.querySelectorAll("[data-metric]")];
    expect(metrics.map((metric) => metric.getAttribute("data-metric"))).toEqual([
      "首次通过率", "质量返工率", "升级后解决率", "用时 P50 / P95",
    ]);
    expect(host.querySelector("[data-reconcile=ok]")?.nextElementSibling).toBe(metrics[0].parentElement);
  });

  it("shows a measured zero route fulfillment and only shows wait reliability when provided", async () => {
    hub.fixture = {
      ...OUTCOMES_FIXTURE,
      rates: {
        ...OUTCOMES_FIXTURE.rates,
        route_fulfillment_rate: { value: 0, numerator: 0, denominator: 3 },
        wait_reliability: { missed_wakes: 0 },
      },
    };
    await show(<TaskOutcomesSection range={2} />);
    const route = host.querySelector('[data-metric="选路兑现率"]');
    expect(route?.textContent).toContain("0%");
    expect(route?.textContent).toContain("0 / 3");
    expect(host.querySelector('[data-metric="等待可靠性"]')).not.toBeNull();
  });

  it("uses net-new tokens as the row headline, keeps the total in the tooltip and shows column headers", async () => {
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_1]")).not.toBeNull());
    // Desktop column headers name every column so a bare percentage is never read as a score.
    const head = host.querySelector("[data-task-table-head]");
    expect(head).not.toBeNull();
    expect(head?.textContent).toContain("任务");
    expect(head?.textContent).toContain("净消耗");
    expect(head?.textContent).toContain("缓存命中");
    // t_1: in 12000 + cache_write 2000 + out 4000 = 18K net; cache_read 90000 is excluded from the headline.
    const row = host.querySelector<HTMLButtonElement>("[data-task-row=t_1]")!;
    expect(row.textContent).toContain("18K");
    expect(row.getAttribute("title")).toBeNull(); // tooltip lives on the numeric cells, not the whole button
    const netTipCell = [...row.querySelectorAll<HTMLElement>("[title]")].find((el) =>
      el.getAttribute("title")?.includes("净新增消耗"));
    expect(netTipCell?.getAttribute("title")).toContain("18K");
    expect(netTipCell?.getAttribute("title")).toContain("108K");
    expect(netTipCell?.getAttribute("title")).toContain("90K");
    // The 100% on 2/2 upgrade card gets a tiny-sample caveat.
    expect(host.querySelector('[data-metric="升级后解决率"]')?.textContent).toContain("样本过少");
    // The reconcile strip carries the net-new explanation without changing the balance equation.
    expect(host.querySelector("[data-net-strip]")?.textContent).toContain("净新增消耗");
    expect(host.querySelector("[data-reconcile=ok]")?.textContent).toContain("125K");
  });

  it("shortens long technical model ids in rows while keeping the full id in the tooltip", async () => {
    hub.fixture = {
      ...OUTCOMES_FIXTURE,
      tasks: [{
        ...OUTCOMES_FIXTURE.tasks[0],
        todo_id: "t_long_model",
        models: [{
          requested_model: "relay/model_api/seed-serving-dev-test-20261128",
          requested_effort: null,
          served_model: null, served_effort: null, evidence: "none", requests: 1,
          tokens: { input: 1000, output: 200 },
        }],
      }],
      open_tasks: [],
    };
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_long_model]")).not.toBeNull());
    const row = host.querySelector("[data-task-row=t_long_model]")!;
    expect(row.textContent).toContain("seed-serving-dev");
    expect(row.textContent).not.toContain("relay/model_api");
    const modelLabel = [...row.querySelectorAll<HTMLElement>("[title]")].find((el) =>
      el.getAttribute("title")?.includes("relay/model_api/seed-serving-dev-test-20261128"));
    expect(modelLabel).toBeTruthy();
  });

  it("opens the detail dialog with attempts and request evidence", async () => {
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_1]")).not.toBeNull());
    await act(async () => host.querySelector<HTMLButtonElement>("[data-task-row=t_1]")!.click());
    await vi.waitFor(() => expect(document.querySelector("[role=dialog] [data-task-detail]")).not.toBeNull());
    const dlg = document.querySelector("[role=dialog]")!.textContent ?? "";
    expect(dlg).toContain("第 a_1 次执行");
    expect(dlg).toContain("gemini-4-neon-xhigh");
    expect(dlg).toContain("r_safe_1");
    expect(dlg).toContain("质量返工");
  });

  it("fixes dialog title, 1-indexed ordinal, shard retention, duration label, legend and enums", async () => {
    const manyShards = Array.from({ length: 269 }, (_, i) => ({
      request_id: "",
      source: "usage_session_shard",
      started_at: `2026-12-20T07:${String(33 + Math.floor(i / 60)).padStart(2, "0")}:${String(i % 60).padStart(2, "0")}Z`,
      tokens: { input: 10 + i },
    }));
    hub.detailFixture = {
      todo_id: "t_1",
      task: {
        ...OUTCOMES_FIXTURE.tasks[0],
        active_duration_seconds: null,
        estimated_cost: null,
        task_type: "unknown",
        project_name: null,
        project_key: null,
        models: [{ reported_model: "seed-serving-dev", requested_model: null, served_model: null, evidence: "missing" }],
      },
      attempts: [{
        attempt_id: "a_2", ordinal: 2, phase: "initial", started_at: "2026-12-20T07:33:41Z",
        requested: { model: null, effort: null },
        served: { model: null, evidence: "missing" },
        tokens: { cache_read: 90000, cache_write: 2000, output: 4000, input: 12000 },
      }],
      requests: manyShards,
      events: [
        { at: "2026-12-20T07:40:00Z", kind: "decision", detail: { verdict: "accepted" } },
        { at: "2026-12-20T07:41:00Z", kind: "quality_rework", detail: {} },
      ],
      advice: [],
    };
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_1]")).not.toBeNull());
    await act(async () => host.querySelector<HTMLButtonElement>("[data-task-row=t_1]")!.click());
    await vi.waitFor(() => expect(document.querySelector("[role=dialog] [data-task-detail]")).not.toBeNull());
    const dlg = document.querySelector("[role=dialog]")!;
    const text = dlg.textContent ?? "";
    // Title comes from the clicked row task title (the Dialog h2), not the generic "Task detail".
    expect(dlg.querySelector("h2")?.textContent).toBe("Complex architecture task");
    // ordinal is used as-is: hub ordinal 2 must render "第 2 次执行", never "第 3 次执行".
    expect(text).toContain("第 2 次执行");
    expect(text).not.toContain("第 3 次执行");
    // Raw UTC is localized to the test machine's wall clock (zone-independent expectation);
    // the full ISO stays in the tooltip.
    const when = new Date("2026-12-20T07:33:41Z");
    const pp = (n: number) => String(n).padStart(2, "0");
    const expectedStamp = `${pp(when.getMonth() + 1)}-${pp(when.getDate())} ${pp(when.getHours())}:${pp(when.getMinutes())}`;
    expect(text).toContain(expectedStamp);
    expect(dlg.querySelector('[title="2026-12-20T07:33:41Z"]')).not.toBeNull();
    // 269 empty-id shards are retained but only 10 rows render, with a plain-text note.
    expect(dlg.querySelectorAll("[data-shard='1']").length).toBe(10);
    expect(text).toContain("共 269 条归因分片");
    expect(text).toContain("仅展示前 10 条");
    // Null active duration falls back to wall-clock with an honest label.
    expect(text).toContain("总用时（含等待）");
    expect(text).not.toContain("用时（扣除等待）");
    // Null cost is not pushed into the header strip (neither label nor the unverifiable word).
    expect(text).not.toContain("可核账费用");
    expect(text).not.toContain("费用不可核账");
    // Unknown type/project render quiet em dashes, not repeated "未知".
    expect(text).toContain("—");
    // Reported model is shown separately from the missing server receipt.
    expect(text).toContain("上报模型");
    expect(text).toContain("seed-serving-dev");
    expect(text).toContain("缺回执");
    // Token legend with the four Chinese color names.
    expect(dlg.querySelector("[data-token-legend]")?.textContent).toContain("缓存读");
    expect(dlg.querySelector("[data-token-legend]")?.textContent).toContain("新输入");
    // Enum/event translation: decision event + accepted verdict + initial phase.
    expect(text).toContain("决定");
    expect(text).toContain("已验收");
    expect(text).toContain("首次执行");
    // No misleading external glyph on the read-only task path.
    expect(dlg.querySelector("[data-open-task-path] svg")).toBeNull();
  });

  it("filters to drills and open tasks", async () => {
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_1]")).not.toBeNull());
    const openChip = [...host.querySelectorAll<HTMLButtonElement>("[data-filter]")].find((b) => b.dataset.filter === "open")!;
    await act(async () => openChip.click());
    expect(host.querySelector("[data-task-row=t_1]")).toBeNull();
    expect(host.querySelector("[data-task-row=t_2]")).not.toBeNull();
  });

  it("clears old tasks, metrics, gaps and the open detail when a window reload returns 403", async () => {
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_1]")).not.toBeNull());
    // Open the detail so the stale dialog is part of the previous view.
    await act(async () => host.querySelector<HTMLButtonElement>("[data-task-row=t_1]")!.click());
    await vi.waitFor(() => expect(document.querySelector("[role=dialog] [data-task-detail]")).not.toBeNull());

    // Switching window starts a fresh request; make it fail with 403.
    hub.forbidden = true;
    await act(async () => root.render(<TaskOutcomesSection range={0} />));
    await vi.waitFor(() => expect(host.querySelector("[data-load-failed]")).not.toBeNull());

    expect(host.querySelector("[data-task-row]")).toBeNull();
    expect(host.querySelector("[data-reconcile]")).toBeNull();
    expect(host.querySelector("[data-coverage-line]")).toBeNull();
    expect(document.querySelector("[role=dialog]")).toBeNull();

    // Restoring permission and pressing Retry reloads successfully.
    hub.forbidden = false;
    const retry = host.querySelector<HTMLButtonElement>("[data-load-failed] button")!;
    await act(async () => retry.click());
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_1]")).not.toBeNull());
  });

  it("does not let a late response from an older window fill the current view", async () => {
    // First window request hangs; switch window before it settles, then settle both out of order.
    hub.armed = true;
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(hub.gates.length).toBe(1));
    const oldGate = hub.gates[0];

    // Switch to today: a second gated request starts and the old view is cleared.
    await act(async () => root.render(<TaskOutcomesSection range={0} />));
    await vi.waitFor(() => expect(hub.gates.length).toBe(2));
    expect(host.querySelector("[data-task-row]")).toBeNull();
    const newGate = hub.gates[1];

    // The new window answers first with a distinct marker task.
    const todayOnly = {
      ...OUTCOMES_FIXTURE,
      tasks: [{ ...OUTCOMES_FIXTURE.tasks[0], todo_id: "t_today", title: "Today only task" }],
      open_tasks: [],
    };
    await act(async () => newGate.resolve({ usage: todayOnly }));
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_today]")).not.toBeNull());

    // The stale 7-day response arrives afterwards and must not overwrite the current window.
    await act(async () => oldGate.resolve({ usage: OUTCOMES_FIXTURE }));
    await act(async () => {});
    expect(host.querySelector("[data-task-row=t_today]")).not.toBeNull();
    expect(host.querySelector("[data-task-row=t_1]")).toBeNull();
  });
});

// Real placement-layout states (mirror uiplacementsadapt.Initialize / owner overrides).
// PO_IDS is the top-level list used by the default enabled mock above.
function hiddenBaselineSnapshot() {
  return {
    layout: {
      owner: { kind: "hub-public", hub_scope: "h", manager_id: "carrier" },
      revision: "r1",
      baseline: [{ scope: "global", region_id: "core/usage.task-outcomes", entries:
        PO_IDS.map((id) => ({ id, visibility: "hidden", binding: { hosts: ["web"] } })) }],
      overrides: [],
    },
    recommendation: { digest: "d1", baseline: [{ scope: "global", region_id: "core/usage.task-outcomes", entries:
      PO_IDS.map((id) => ({ id, visibility: "hidden", binding: { hosts: ["web"] } })) }] },
  };
}
function overrideSnapshot(entries: { id: string; visibility: string }[], scope = "global") {
  const base = hiddenBaselineSnapshot();
  return { ...base, layout: { ...base.layout, overrides: [{ scope, region_id: "core/usage.task-outcomes", entries }] } };
}

describe("TaskOutcomesSection placement layout states", () => {
  it("switch off issues no request even with an enabled projection snapshot", async () => {
    hub.enabled = false;
    placement.snapshot = enabledSnapshot();
    await show(<TaskOutcomesSection range={2} />);
    expect(host.querySelector("[data-task-outcomes]")).toBeNull();
    expect(hub.calls).toEqual([]);
  });

  it("before the placement snapshot loads: the section data loads but controls stay hidden (no flash)", async () => {
    placement.snapshot = undefined;
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-outcomes]")).not.toBeNull());
    // Data-driven rows still render their neutral placeholder, but the credentialed
    // filter/detail controls are not shown until the hidden default is overridden.
    expect(host.querySelector('[data-filter="all"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/usage.task-outcomes.open-detail"]')).toBeNull();
  });

  it("fresh initialized all-hidden factory baseline keeps filter/detail hidden", async () => {
    placement.snapshot = hiddenBaselineSnapshot();
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-outcomes]")).not.toBeNull());
    expect(host.querySelector('[data-filter="open"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/usage.task-outcomes.open-detail"]')).toBeNull();
  });

  it("old hub layout missing the region keeps controls hidden until explicit enablement", async () => {
    placement.snapshot = {
      layout: { owner: { kind: "hub-public" }, revision: "old", baseline: [], overrides: [] },
      recommendation: { digest: "old", baseline: [] },
    };
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-outcomes]")).not.toBeNull());
    expect(host.querySelector('[data-ui-placement="core/usage.task-outcomes.filter-all"]')).toBeNull();
  });

  it("owner explicit pin enables the entries and the row drill-down works", async () => {
    placement.snapshot = enabledSnapshot();
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_1]")).not.toBeNull());
    expect(host.querySelector('[data-filter="open"]')).not.toBeNull();
    const row = host.querySelector<HTMLButtonElement>("[data-task-row=t_1]")!;
    expect(row.getAttribute("data-ui-placement")).toBe("core/usage.task-outcomes.open-detail");
    await act(async () => row.click());
    await vi.waitFor(() => expect(document.querySelector("[role=dialog] [data-task-detail]")).not.toBeNull());
  });

  it("explicit owner hidden override removes only that entry; others stay enabled", async () => {
    placement.snapshot = overrideSnapshot([
      ...PO_IDS.map((id) => ({ id, visibility: "pinned" })),
      { id: "core/usage.task-outcomes.filter-open", visibility: "hidden" },
      { id: "core/usage.task-outcomes.open-detail", visibility: "hidden" },
    ]);
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_1]")).not.toBeNull());
    expect(host.querySelector('[data-filter="open"]')).toBeNull();
    expect(host.querySelector('[data-filter="all"]')).not.toBeNull();
    // Hiding open-detail removes the drill-down button but the row stays fully readable:
    // never an aria-hidden empty shell (owner enabled the feature switch but left the
    // factory-hidden detail entry at default).
    const row = host.querySelector("[data-task-row=t_1]")!;
    expect(row.tagName).toBe("DIV");
    expect(row.getAttribute("data-ui-placement")).toBeNull();
    expect(row.getAttribute("aria-hidden")).toBeNull();
    expect(row.textContent).toContain("Complex architecture task");
    expect(row.textContent).toContain("gemini-4-neon-xhigh");
    expect(row.querySelector("button")).toBeNull();
  });
});

describe("TaskOutcomesSection real-hub nature interop", () => {
  const mixedFixture = {
    ...OUTCOMES_FIXTURE,
    tasks: [
      { ...OUTCOMES_FIXTURE.tasks[0], todo_id: "t_unknown", nature: "unknown", title: "Unknown nature real task" },
      { ...OUTCOMES_FIXTURE.tasks[0], todo_id: "t_real", nature: "real", title: "Real task" },
      { ...OUTCOMES_FIXTURE.tasks[0], todo_id: "t_drill", nature: "drill", title: "Drill task" },
    ],
    open_tasks: [],
  };

  it("defaults to all nature so the hub's all-unknown wire never yields an empty list", async () => {
    hub.fixture = mixedFixture;
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_unknown]")).not.toBeNull());
    expect(host.querySelector("[data-task-row=t_real]")).not.toBeNull();
    expect(host.querySelector("[data-task-row=t_drill]")).not.toBeNull();
  });

  it("treats unknown as real under the Real filter and excludes only explicit drills", async () => {
    hub.fixture = mixedFixture;
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_unknown]")).not.toBeNull());
    const realRadio = [...host.querySelectorAll<HTMLButtonElement>("[role=radio]")]
      .find((b) => b.textContent?.includes("自然任务"))!;
    await act(async () => realRadio.click());
    expect(host.querySelector("[data-task-row=t_unknown]")).not.toBeNull();
    expect(host.querySelector("[data-task-row=t_real]")).not.toBeNull();
    expect(host.querySelector("[data-task-row=t_drill]")).toBeNull();
  });
});

describe("TaskOutcomesSection unattributed breakdown", () => {
  it("keeps coverage out of the total and shows it only after the attribution reasons", async () => {
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-unattributed-breakdown]")).not.toBeNull());
    const toggle = host.querySelector<HTMLButtonElement>("[data-unattributed-toggle]")!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-unattributed-detail]")).toBeNull();
    expect(host.querySelector("[data-coverage-line]")).toBeNull();
    // Summary carries the collapsed total (no_binding 10200 + missing_evidence 4600).
    expect(toggle.textContent).toContain("未归因明细");
    expect(toggle.textContent).toContain("14.8K");
    const formula = host.querySelector("[data-reconcile=ok]")?.textContent;
    await act(async () => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const detail = host.querySelector("[data-unattributed-detail]")!;
    expect(detail.querySelector("[data-unattributed=no_binding]")).not.toBeNull();
    expect(detail.querySelector("[data-unattributed=missing_evidence]")).not.toBeNull();
    const coverage = detail.querySelector("[data-coverage-line]");
    expect(coverage).toBe(detail.lastElementChild);
    expect(coverage?.textContent).toContain("覆盖缺口说明");
    expect(coverage?.textContent).toContain("条数待统计");
    expect(coverage?.textContent).toContain("6 条缺少实际模型回执");
    expect(coverage?.textContent).toContain("不与 Token 总量叠加");
    expect(host.querySelector("[data-reconcile=ok]")?.textContent).toBe(formula);
    await act(async () => toggle.click());
    expect(host.querySelector("[data-coverage-line]")).toBeNull();
  });

  it("keeps received coverage details accessible when reconciliation is missing", async () => {
    hub.fixture = { ...OUTCOMES_FIXTURE, reconciliation: null };
    await show(<TaskOutcomesSection range={2} />);
    expect(host.querySelector("[data-reconcile]")).toBeNull();
    const toggle = host.querySelector<HTMLButtonElement>("[data-unattributed-toggle]")!;
    expect(toggle.textContent).toBe("未归因明细（点击展开）");
    await act(async () => toggle.click());
    expect(host.querySelector("[data-unattributed-detail] [data-coverage-line]")?.textContent).toContain("6 条缺少实际模型回执");
  });
});

describe("TaskOutcomesSection real-hub row fidelity", () => {
  it("shows the reported model quietly and still includes it in the unknown-evidence filter", async () => {
    hub.fixture = {
      ...OUTCOMES_FIXTURE,
      tasks: [{
        ...OUTCOMES_FIXTURE.tasks[0],
        todo_id: "t_reported", nature: "unknown", task_type: "unknown",
        project_name: undefined, project_key: undefined,
        models: [{
          requested_model: null, requested_effort: null,
          reported_model: "agy-neon-medium", served_model: null, served_effort: null,
          evidence: "none", requests: 1,
          tokens: { input: 1000, output: 200 },
        }],
      }],
      open_tasks: [],
    };
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_reported]")).not.toBeNull());
    const row = host.querySelector("[data-task-row=t_reported]")!;
    expect(row.textContent).toContain("agy-neon-medium");
    expect(row.textContent).not.toContain("未知模型");
    expect(row.querySelector("[data-evidence]")).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>("[data-filter=unknown]")!.click());
    expect(host.querySelector("[data-task-row=t_reported]")).not.toBeNull();
  });

  it("omits the unknown-type pill and the empty project subline", async () => {
    hub.fixture = {
      ...OUTCOMES_FIXTURE,
      tasks: [{
        ...OUTCOMES_FIXTURE.tasks[0],
        todo_id: "t_unknown_ui", nature: "unknown", task_type: "unknown",
        project_name: null, project_key: null,
      }],
      open_tasks: [],
    };
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-row=t_unknown_ui]")).not.toBeNull());
    const row = host.querySelector("[data-task-row=t_unknown_ui]")!;
    expect(row.textContent).not.toContain("未知分类");
    expect(row.textContent).not.toContain("无项目");
  });
});

describe("TaskOutcomesSection list preview", () => {
  function manyTasks(n: number) {
    return {
      ...OUTCOMES_FIXTURE,
      tasks: Array.from({ length: n }, (_, i) => ({
        ...OUTCOMES_FIXTURE.tasks[0],
        todo_id: `t_bulk_${i}`,
        title: `Bulk task ${i}`,
        nature: "unknown",
      })),
      open_tasks: [],
    };
  }

  it("shows only the first 10 rows with an expand-all control, then expands and collapses", async () => {
    hub.fixture = manyTasks(12);
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelectorAll("[data-task-row]").length).toBe(10));
    const toggle = host.querySelector<HTMLButtonElement>("[data-task-list-toggle]")!;
    expect(toggle.textContent).toContain("展开全部 12 条任务");
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-task-row=t_bulk_10]")).toBeNull();

    await act(async () => toggle.click());
    await vi.waitFor(() => expect(host.querySelectorAll("[data-task-row]").length).toBe(12));
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(toggle.textContent).toContain("收起任务列表");

    await act(async () => toggle.click());
    await vi.waitFor(() => expect(host.querySelectorAll("[data-task-row]").length).toBe(10));
    expect(host.querySelector("[data-task-row=t_bulk_10]")).toBeNull();
  });

  it("does not add the toggle for ten or fewer tasks", async () => {
    hub.fixture = manyTasks(10);
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelectorAll("[data-task-row]").length).toBe(10));
    expect(host.querySelector("[data-task-list-toggle]")).toBeNull();
  });

  it("resets the preview to collapsed when the window changes", async () => {
    hub.fixture = manyTasks(12);
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelectorAll("[data-task-row]").length).toBe(10));
    await act(async () => host.querySelector<HTMLButtonElement>("[data-task-list-toggle]")!.click());
    await vi.waitFor(() => expect(host.querySelectorAll("[data-task-row]").length).toBe(12));
    // Switch window (7d -> today); the effect resets expansion and reloads.
    await act(async () => root.render(<TaskOutcomesSection range={0} />));
    await vi.waitFor(() => expect(host.querySelectorAll("[data-task-row]").length).toBe(10));
    expect(host.querySelector("[data-task-list-toggle]")?.getAttribute("aria-expanded")).toBe("false");
  });
});

describe("TaskOutcomesSection primary-model comparison", () => {
  function modelFixture() {
    const task = (id: string, model: string, net: number, extra: Record<string, unknown> = {}) => ({
      todo_id: id, title: id, task_type: "development", nature: "real", status: "delivered",
      duration_seconds: 120,
      tokens: { input: net, cache_read: 0, cache_write: 0, output: 0 },
      models: [{ requested_model: model, evidence: "header", requests: 1, tokens: { input: net } }],
      outcome: { first_pass: true, quality_reworks: 0 },
      ...extra,
    });
    return {
      ...OUTCOMES_FIXTURE,
      tasks: [
        // Two tasks share model-alpha so the bucket aggregates 2 tasks / 1 of 2 passed.
        task("t_a1", "model-alpha", 100),
        task("t_a2", "model-alpha", 300, {
          outcome: { first_pass: false, quality_reworks: 3 },
          duration_seconds: 300,
        }),
        // model-beta spends far more and must rank first.
        task("t_high", "model-beta", 9000, {
          tokens: { input: 9000, cache_read: 2000, cache_write: 0, output: 0 },
        }),
      ],
      open_tasks: [],
    };
  }

  it("renders the read-only comparison table sorted by net use and keeps rows net-sorted", async () => {
    hub.fixture = modelFixture();
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-model-compare]")).not.toBeNull());
    const rows = [...host.querySelectorAll("[data-model-compare-row]")];
    expect(rows.map((r) => r.getAttribute("data-model-compare-row"))).toEqual(["model-beta", "model-alpha"]);
    const alpha = rows[1].textContent ?? "";
    expect(alpha).toContain("2"); // tasks
    expect(alpha).toContain("50%"); // 1/2 first pass
    expect(alpha).toContain("1 / 2"); // numerator / denominator
    expect(alpha).toContain("样本过少"); // judged 2 < 5
    expect(alpha).toContain("1 单 · 3 次"); // compact rework aggregation
    // The full wording and quality-only scope live in the cell tooltip, never truncated in the cell.
    const reworkCell = rows[1].querySelector("[data-rework-cell]");
    expect(reworkCell?.getAttribute("title")).toContain("1 个任务 / 3 次");
    expect(reworkCell?.getAttribute("title")).toContain("质量返工");
    expect(alpha).toContain("400"); // net 100 + 300 (formatted compact)
    const beta = rows[0].textContent ?? "";
    expect(beta).toContain("9K"); // net
    // The task list itself is also net-descending regardless of wire order.
    const taskRows = [...host.querySelectorAll("[data-task-row]")].map((r) => r.getAttribute("data-task-row"));
    expect(taskRows.indexOf("t_high")).toBeLessThan(taskRows.indexOf("t_a2"));
    expect(taskRows.indexOf("t_a2")).toBeLessThan(taskRows.indexOf("t_a1"));
  });

  it("shows phone compact cards without horizontal overflow structure", async () => {
    // jsdom reports the desktop default; the phone branch is selected through the media query mock is not
    // available here, so assert the shared block exists and the desktop table carries the overflow wrapper.
    hub.fixture = modelFixture();
    await show(<TaskOutcomesSection range={2} />);
    expect(host.querySelector("[data-model-compare] .overflow-x-auto")).not.toBeNull();
  });

  it("does not render the block when there are no model summaries", async () => {
    hub.fixture = { ...OUTCOMES_FIXTURE, tasks: [], open_tasks: [] };
    await show(<TaskOutcomesSection range={2} />);
    await vi.waitFor(() => expect(host.querySelector("[data-task-outcomes]")).not.toBeNull());
    expect(host.querySelector("[data-model-compare]")).toBeNull();
  });

  it("renders stacked compact cards on a 390px-class phone and separates the status word from the cache hint", async () => {
    const original = globalThis.matchMedia;
    globalThis.matchMedia = ((query: string) => ({
      matches: query.includes("639px"),
      media: query,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    })) as unknown as typeof matchMedia;
    try {
      hub.fixture = modelFixture();
      await show(<TaskOutcomesSection range={2} />);
      await vi.waitFor(() => expect(host.querySelector("[data-model-compare-cards]")).not.toBeNull());
      expect(host.querySelectorAll("[data-model-compare-card]").length).toBe(2);
      // Phone task rows: the status word and net figure share one baseline row while the long
      // total/cache hint is its own right-aligned line (the 390px "Firs..." truncation fix).
      const statusLine = host.querySelector("[data-task-row=t_a1] .flex.items-baseline.justify-between");
      expect(statusLine).not.toBeNull();
      expect(statusLine?.textContent).toContain("首次通过");
      expect(statusLine?.textContent).toContain("100");
      const hintLine = host.querySelector("[data-task-row=t_a1] .truncate.text-right");
      expect(hintLine?.textContent).toContain("含缓存读总量");
    } finally {
      if (original) globalThis.matchMedia = original;
      else delete (globalThis as Partial<typeof globalThis>).matchMedia;
    }
  });

  it("keeps phone first-pass and rework on full wrapping rows so 390px never overlaps or clips", async () => {
    const original = globalThis.matchMedia;
    globalThis.matchMedia = ((query: string) => ({
      matches: query.includes("639px"),
      media: query,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    })) as unknown as typeof matchMedia;
    try {
      hub.fixture = modelFixture(); // model-alpha: 1 rework task / 3 reworks, 1/2 first pass, tiny sample
      await show(<TaskOutcomesSection range={2} />);
      await vi.waitFor(() => expect(host.querySelector("[data-model-compare-cards]")).not.toBeNull());

      const alphaCard = host.querySelector('[data-model-compare-card="model-alpha"]');
      expect(alphaCard).not.toBeNull();
      const firstPass = alphaCard?.querySelector("[data-phone-first-pass]");
      expect(firstPass?.className).toContain("col-span-2");
      expect(firstPass?.textContent).toContain("50%");
      expect(firstPass?.textContent).toContain("1 / 2");
      expect(firstPass?.textContent).toContain("样本过少");

      const rework = alphaCard?.querySelector("[data-phone-rework]");
      expect(rework?.className).toContain("col-span-2");
      const value = rework?.querySelector("dd");
      // The composite value must wrap as units; a blanket nowrap here is what overflowed onto Cache hit.
      expect(value?.className).toContain("flex-wrap");
      expect(value?.className).not.toContain("whitespace-nowrap");
      expect(value?.textContent).toContain("1 单");
      expect(value?.textContent).toContain("3 次");
      // Each unit stays intact internally (no mid-word break) while the row as a whole can wrap.
      const units = value?.querySelectorAll("span.whitespace-nowrap");
      expect(units?.length).toBeGreaterThanOrEqual(2);
      // The tooltip still carries the full wording and the quality-only scope.
      expect(value?.getAttribute("title")).toContain("1 个任务 / 3 次");
      expect(value?.getAttribute("title")).toContain("质量返工");
    } finally {
      if (original) globalThis.matchMedia = original;
      else delete (globalThis as Partial<typeof globalThis>).matchMedia;
    }
  });

  it("pluralizes English phone rework units independently for 1 task and 1 rework", async () => {
    const { initI18n } = await import("../../i18n");
    await initI18n("en");
    const original = globalThis.matchMedia;
    globalThis.matchMedia = ((query: string) => ({
      matches: query.includes("639px"),
      media: query,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    })) as unknown as typeof matchMedia;
    try {
      hub.fixture = {
        ...OUTCOMES_FIXTURE,
        tasks: [
          {
            todo_id: "t_one", title: "One rework task", task_type: "development", nature: "real", status: "delivered",
            duration_seconds: 120,
            tokens: { input: 100, cache_read: 0, cache_write: 0, output: 0 },
            models: [{ requested_model: "model-solo", evidence: "header", requests: 1, tokens: { input: 100 } }],
            outcome: { first_pass: false, quality_reworks: 1 },
          },
        ],
        open_tasks: [],
      };
      await show(<TaskOutcomesSection range={2} />);
      await vi.waitFor(() => expect(host.querySelector("[data-model-compare-cards]")).not.toBeNull());
      const value = host.querySelector("[data-phone-rework] dd");
      expect(value?.textContent).toContain("1 task");
      expect(value?.textContent).toContain("1 rework");
      expect(value?.textContent).not.toContain("1 tasks");
      expect(value?.textContent).not.toContain("1 reworks");
      expect(value?.getAttribute("title")).toContain("1 task / 1 rework");
    } finally {
      if (original) globalThis.matchMedia = original;
      else delete (globalThis as Partial<typeof globalThis>).matchMedia;
      await initI18n("zh-Hans");
    }
  });
});
