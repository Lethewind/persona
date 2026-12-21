// Contract v1 decoder and pure presentation rules (#33451, usage-contract.md). The hub owns attribution; the web must
// fold `input` into `in`, keep null evidence null and never turn a zero denominator into 0%.
import { describe, expect, it, vi } from "vitest";

// Intercept the HTTP boundary so the detail query-string contract is pinned exactly
// (the real #33504 detail handler reads todo_id, not the list route's task_id).
const apiMock = vi.hoisted(() => vi.fn());
vi.mock("./api", () => ({ api: apiMock }));

import {
  decodeCoverage,
  decodeDetail,
  decodeOutcomes,
  fetchTaskOutcomeDetail,
  type OutcomeTask,
} from "./dispatch-usage";
import {
  bareModel,
  cacheHitText,
  costText,
  durationText,
  evidenceState,
  rateSample,
  rateText,
  reconciliationCostSplit,
  reconciliationState,
  shortModelName,
  sortTasksByNet,
  summarizeByPrimaryModel,
  taskCacheReadTokens,
  taskEvidenceState,
  taskNetTokens,
  taskTypeLabel,
} from "./dispatch-usage-view";

const sample = {
  schema_version: 1,
  window: { from: "2026-12-16T00:00:00Z", to: "2026-12-16T08:00:00Z", zone: "Asia/Shanghai", days: 7 },
  cutoff_at: "2026-12-16T07:59:51Z",
  generated_at: "2026-12-16T08:00:03Z",
  reconciliation: {
    reconciled: true,
    by_token_type: [
      { token_type: "input", source_total: 120000, attributed: 98000, unattributed: 22000, diff: 0 },
      { token_type: "output", source_total: 30000, attributed: 27000, unattributed: 3000, diff: 0 },
    ],
    unattributed_reasons: [
      { reason: "no_binding", requests: 41, tokens: { input: 9000, cache_read: 12000, cache_write: 0, output: 1200 } },
    ],
    duplicates_removed: 12,
    duplicate_sources: ["magpie_mirror"],
  },
  totals: {
    tasks: 18, delivered: 15, open: 3,
    attributed_tokens: { input: 98000, cache_read: 880000, cache_write: 11000, output: 27000 },
    estimated_cost: null, cost_currency: null,
  },
  rates: {
    first_pass_rate: { value: 0.6, numerator: 9, denominator: 15 },
    rework_rate: { value: 0.3333, numerator: 5, denominator: 15 },
    upgrade_resolution_rate: { value: null, numerator: 0, denominator: 0 },
    route_fulfillment_rate: { value: 0.8, numerator: 40, denominator: 50 },
    route_unknown_requests: 6,
    wait_reliability: null,
  },
  tasks: [
    {
      todo_id: "t_1", title: "Complex architecture", task_type: "architecture", nature: "real", status: "delivered",
      duration_seconds: 1800, tokens: { input: 12000, cache_read: 90000, cache_write: 2000, output: 4000 },
      models: [
        {
          reported_model: "gemini-4-neon-xhigh",
          requested_model: "gemini-4-neon-xhigh", requested_effort: "xhigh",
          served_model: null, served_effort: null, evidence: "missing", requests: 1,
          tokens: { input: 1000, output: 200 },
        },
      ],
      outcome: {
        first_pass: false, quality_reworks: 1, retries: null, upgrades: 1, handoffs: 1,
        upgrade_concluded: 1, upgrade_first_passed: 1, upgrade_unresolved: 0,
        acceptance_state: "accepted",
      },
      missing_fields: { served_model: 1, cost: 23 },
    },
  ],
  open_tasks: [],
};

describe("decodeOutcomes", () => {
  it("folds the contract input spelling into the page's in field", () => {
    const d = decodeOutcomes(sample);
    expect(d.tasks[0].tokens.in).toBe(12000);
    expect(d.totals?.attributedTokens.in).toBe(98000);
    expect(d.reconciliation?.reasons[0].tokens.in).toBe(9000);
  });

  it("keeps reported/requested/served model fields distinct per contract v1.2", () => {
    const d = decodeOutcomes(sample);
    const m = d.tasks[0].models[0];
    expect(m.reportedModel).toBe("gemini-4-neon-xhigh");
    expect(m.requestedModel).toBe("gemini-4-neon-xhigh");
    expect(m.servedModel).toBeNull();
    expect(m.evidence).toBe("missing");
  });

  it("decodes the #33504 per-handoff upgrade counters and drops the removed boolean", () => {
    const o = decodeOutcomes(sample).tasks[0].outcome!;
    expect(o.upgradeConcluded).toBe(1);
    expect(o.upgradeFirstPassed).toBe(1);
    expect(o.upgradeUnresolved).toBe(0);
    expect("upgradeResolved" in o).toBe(false);
  });

  it("keeps absent retries/first-pass/upgrade counters null instead of zero", () => {
    const bare = decodeOutcomes({
      schema_version: 1,
      tasks: [{ todo_id: "t_bare", outcome: { first_pass: null } }],
      open_tasks: [],
    }).tasks[0].outcome!;
    expect(bare.retries).toBeNull();
    expect(bare.firstPass).toBeNull();
    expect(bare.upgradeConcluded).toBeNull();
    expect(bare.upgradeFirstPassed).toBeNull();
    expect(bare.upgradeUnresolved).toBeNull();
  });

  it("keeps null evidence and missing counts null instead of zero", () => {
    const d = decodeOutcomes(sample);
    const m = d.tasks[0].models[0];
    expect(m.servedModel).toBeNull();
    expect(m.evidence).toBe("missing");
    expect(d.tasks[0].missingFields?.servedModel).toBe(1);
    expect(d.tasks[0].missingFields?.classification).toBeNull();
  });

  it("keeps a zero-denominator rate value null even if the wire sends 0", () => {
    const d = decodeOutcomes(sample);
    expect(d.rates?.upgradeResolutionRate).toEqual({ value: null, numerator: 0, denominator: 0 });
    expect(d.rates?.firstPassRate?.value).toBeCloseTo(0.6);
  });

  it("tolerates a null usage body", () => {
    expect(decodeOutcomes(null).tasks).toEqual([]);
    expect(decodeOutcomes({}).reconciliation).toBeNull();
  });
});

describe("decodeDetail", () => {
  it("decodes attempts, requests and events without internal dedup keys", () => {
    const d = decodeDetail({
      todo_id: "t_1",
      attempts: [
        {
          attempt_id: "a_1", phase: "initial", requests: 12,
          tokens: { in: 8000, cache_read: 60000, out: 2600 },
          requested: { model: "seed", effort: "high" },
          served: { model: "gpt-6.2-sol-max", effort: "max", evidence: "header" },
          upgrade_from: "seed", upgrade_to: "sol_max",
        },
      ],
      requests: [
        {
          request_id: "r_1", source: "relay_log", tokens: { input: 1000, output: 300 },
          reported_model: "seed", requested_model: "seed", served_model: "gpt-6.2-sol-max", evidence: "header",
        },
      ],
      events: [{ at: "2026-12-16T03:00:00Z", kind: "quality_rework", detail: { reason_code: "acceptance" } }],
    });
    expect(d.attempts[0].requested?.model).toBe("seed");
    expect(d.attempts[0].served?.model).toBe("gpt-6.2-sol-max");
    expect(d.requests[0].requestId).toBe("r_1");
    expect(d.requests[0].reportedModel).toBe("seed");
    expect(d.requests[0].servedModel).toBe("gpt-6.2-sol-max");
    expect((d.requests[0] as unknown as Record<string, unknown>).dedup_key).toBeUndefined();
    expect(d.events[0].kind).toBe("quality_rework");
  });

  it("decodes dispatch advice with snake_case fields and tolerates an old hub without advice", () => {
    const d = decodeDetail({
      todo_id: "t_advice",
      advice: [{
        at: "2026-12-16T03:00:00Z", mode: "shadow", tier: "core",
        suggested_model: "gemini-4-neon-xhigh", actual_model: "agy-neon-medium",
        reason: "complex architecture", matched: false,
      }],
    });
    expect(d.advice).toHaveLength(1);
    expect(d.advice[0]).toEqual({
      at: "2026-12-16T03:00:00Z", mode: "shadow", tier: "core",
      suggestedModel: "gemini-4-neon-xhigh", actualModel: "agy-neon-medium",
      reason: "complex architecture", matched: false,
    });
    // An old hub omits advice: the decoded list is empty, never a fabricated record.
    expect(decodeDetail({ todo_id: "t_old" }).advice).toEqual([]);
  });

  it("keeps empty-request-id attribution shards with stable read-only keys instead of dropping them", () => {
    const d = decodeDetail({
      todo_id: "t_shard",
      requests: [
        { request_id: "", source: "usage_session_shard", started_at: "2026-12-20T07:33:41Z", tokens: { input: 10 } },
        { source: "usage_session_shard", started_at: "2026-12-20T07:34:41Z", tokens: { input: 20 } },
        { request_id: "r_real", source: "relay_log", tokens: { input: 30 } },
      ],
    });
    expect(d.requests).toHaveLength(3);
    expect(d.requests[0].requestId).toBe("shard:usage_session_shard:2026-12-20T07:33:41Z:0");
    expect(d.requests[1].requestId).toBe("shard:usage_session_shard:2026-12-20T07:34:41Z:1");
    expect(d.requests[2].requestId).toBe("r_real");
  });

  it("uses the hub 1-indexed ordinal as-is and only positional-falls-back a missing ordinal", () => {
    const d = decodeDetail({
      todo_id: "t_ord",
      attempts: [
        { attempt_id: "a_first", ordinal: 1 },
        { ordinal: 2 },
        { attempt_id: "a_none" },
        {},
      ],
    });
    expect(d.attempts[0].ordinal).toBe(1);
    expect(d.attempts[1].attemptId).toBe("#2");
    // An explicit attempt_id stays the stable key even without ordinal (the view renders it verbatim).
    expect(d.attempts[2].attemptId).toBe("a_none");
    // With neither id nor ordinal, the positional fallback is 1-based, never ordinal+1.
    expect(d.attempts[3].attemptId).toBe("#4");
  });

  it("decodes only the safe event detail keys while preserving the raw record", () => {
    const d = decodeDetail({
      todo_id: "t_ev",
      events: [{
        at: "2026-12-16T03:00:00Z", kind: "upgrade",
        detail: {
          summary: "escalate for complexity", reason: "low first pass", note: "n",
          verdict: "fail", round: 2, rework_kind: "quality",
          from_model: "seed", to_model: "sol-max",
          // Unknown keys stay in raw detail but are not promoted to typed fields.
          internal_code: "X",
        },
      }],
    });
    const e = d.events[0];
    expect(e.safeDetail.summary).toBe("escalate for complexity");
    expect(e.safeDetail.round).toBe(2);
    expect(e.safeDetail.fromModel).toBe("seed");
    expect(e.safeDetail.toModel).toBe("sol-max");
    expect((e.detail as Record<string, unknown>).internal_code).toBe("X");
    // Missing detail stays all-null rather than throwing.
    const bare = decodeDetail({ todo_id: "t_bare", events: [{ kind: "retry" }] }).events[0];
    expect(bare.safeDetail.summary).toBeNull();
    expect(bare.safeDetail.round).toBeNull();
  });
});

describe("decodeCoverage", () => {
  it("keeps unknown gap quantities null", () => {
    const d = decodeCoverage({
      gaps: [{
        source: "native_agy", kind: "served_model_missing", status: "unknown",
        observed_requests: 3, estimated_requests: null,
      }],
      field_missing_rates: [{ field: "cost", expected: 50, missing: 50, rate: 1 }],
    });
    expect(d.gaps[0].estimatedRequests).toBeNull();
    expect(d.gaps[0].tokensObserved).toBeNull();
    expect(d.fieldMissingRates[0].rate).toBe(1);
  });
});

describe("presentation rules", () => {
  it("renders non-computable for a zero denominator", () => {
    expect(rateText({ value: null, numerator: 0, denominator: 0 })).toBe("不可计算");
    expect(rateSample({ value: null, numerator: 0, denominator: 0 })).toBe("0 / 0");
    expect(rateText({ value: 0.6, numerator: 9, denominator: 15 })).toBe("60%");
  });

  it("renders unknown durations and cache hits without inventing zero", () => {
    expect(durationText(null)).toBe("未知");
    expect(durationText(1800)).toBe("30m");
    expect(durationText(3660)).toBe("1h 1m");
    expect(cacheHitText({ tokens: {} } as never)).toBe("未知");
  });

  it("never calls a missing served model verified", () => {
    expect(evidenceState({ requestedModel: "xhigh", requestedEffort: "xhigh", servedModel: null, servedEffort: null, evidence: "missing" })).toBe("unknown");
    expect(taskEvidenceState({ models: [{ requestedModel: "m", servedModel: null, evidence: "none" }] } as never)).toBe("unknown");
  });

  it("matches requested to served after model folding and detects effort downgrade", () => {
    expect(evidenceState({ requestedModel: "openai/gpt-6.2-sol-max", requestedEffort: "max", servedModel: "gpt-6.2-sol-max", servedEffort: "max", evidence: "header" })).toBe("verified");
    expect(evidenceState({ requestedModel: "gemini-4-neon-xhigh", requestedEffort: "xhigh", servedModel: "gemini-4-neon-high", servedEffort: "high", evidence: "header" })).toBe("downgraded");
    expect(bareModel("anthropic/claude-opus-5.5")).toBe("claude-opus-5.5");
  });

  it("computes reconciliation health only from zero diff", () => {
    const ok = reconciliationState(decodeOutcomes(sample));
    expect(ok.ok).toBe(true);
    const badWire = {
      ...sample,
      reconciliation: {
        ...sample.reconciliation,
        reconciled: false,
        by_token_type: [{ token_type: "input", source_total: 1, attributed: 0, unattributed: 0, diff: 1 }],
      },
    };
    expect(reconciliationState(decodeOutcomes(badWire)).ok).toBe(false);
  });

  it("labels known task types and passes unknown wire codes through", () => {
    expect(taskTypeLabel("architecture")).toBe("复杂架构");
    expect(taskTypeLabel("some_future_type")).toBe("some_future_type");
  });

  it("keeps cost unknown without a verifiable price", () => {
    expect(costText({ estimatedCost: null, costCurrency: null } as never)).toBe("费用不可核账");
  });

  it("shows net-new consumption excluding cache reads while keeping the cache-read amount", () => {
    const task = { tokens: { in: 12000, cache_read: 90000, cache_write: 2000, out: 4000 } } as never;
    expect(taskNetTokens(task)).toBe(18000);
    expect(taskCacheReadTokens(task)).toBe(90000);
  });

  it("splits reconciliation totals into net-new and cache reads", () => {
    const decoded = decodeOutcomes({
      ...sample,
      reconciliation: {
        ...sample.reconciliation,
        by_token_type: [
          { token_type: "in", source_total: 100, attributed: 0, unattributed: 100, diff: 0 },
          { token_type: "cache_read", source_total: 9000, attributed: 0, unattributed: 9000, diff: 0 },
          { token_type: "cache_write", source_total: 50, attributed: 0, unattributed: 50, diff: 0 },
          { token_type: "out", source_total: 200, attributed: 0, unattributed: 200, diff: 0 },
        ],
      },
    });
    expect(reconciliationCostSplit(decoded)).toEqual({ net: 350, cacheRead: 9000, total: 9350 });
  });

  it("shortens dense model ids without losing the full id for the tooltip", () => {
    expect(shortModelName("relay/model_api/seed-serving-dev-test-20261128")).toBe("seed-serving-dev");
    expect(shortModelName("relay/model_api/seed-serving-dev-20261128")).toBe("seed-serving-dev");
    expect(shortModelName("codex/gpt-6.3-astra")).toBe("gpt-6.3-astra");
    expect(shortModelName("gemini-4-neon-high")).toBe("gemini-4-neon-high");
    expect(shortModelName("relay/ark/kuka-t")).toBe("kuka-t");
  });

  it("picks the primary model by net-new use with four-kind total as the tie-breaker", () => {
    const tasks = [
      {
        todoId: "t_a",
        tokens: { in: 500, cache_read: 9000, out: 300 },
        models: [
          // Small net but huge cache reads must not win.
          { requestedModel: "cheap", reportedModel: null, tokens: { in: 100, cache_read: 9000, cache_write: 0, out: 0 } },
          { requestedModel: "costly", reportedModel: null, tokens: { in: 400, cache_write: 0, out: 300 } },
        ],
      },
      {
        todoId: "t_b",
        tokens: { in: 1000, cache_read: 9010, out: 500 },
        models: [
          // Equal net; the larger four-kind total wins.
          { requestedModel: "tie-low", reportedModel: null, tokens: { in: 500, cache_read: 10, out: 500 } },
          { requestedModel: "tie-high", reportedModel: null, tokens: { in: 500, cache_read: 9000, out: 500 } },
        ],
      },
    ] as never;
    const rows = summarizeByPrimaryModel(tasks);
    expect(rows.map((r) => r.model).sort()).toEqual(["costly", "tie-high"]);
    // t_b's primary net is 1000 (tie-high), t_a's is 700 (costly): net descending.
    expect(rows[0].model).toBe("tie-high");
    expect(rows[1].model).toBe("costly");
  });

  it("aggregates the primary-model table: samples, reworks, net, cache hit and median, sorted by net", () => {
    const mk = (id: string, net: number, opts: Partial<{
      firstPass: boolean | null; reworks: number; duration: number | null; cacheRead: number;
      model: string;
    }> = {}) => ({
      todoId: id,
      durationSeconds: opts.duration ?? null,
      tokens: { in: net, cache_write: 0, out: 0, cache_read: opts.cacheRead ?? 0 },
      models: [{
        requestedModel: opts.model ?? "m-a", reportedModel: null,
        tokens: { in: net, cache_read: opts.cacheRead ?? 0, out: 0 },
      }],
      outcome: { firstPass: opts.firstPass ?? null, qualityReworks: opts.reworks ?? 0 },
    });
    const tasks = [
      mk("t1", 1000, { firstPass: true, duration: 100, cacheRead: 300, model: "alpha" }),
      mk("t2", 3000, { firstPass: false, reworks: 2, duration: 300, cacheRead: 100, model: "alpha" }),
      mk("t3", 5000, { firstPass: true, duration: 200, model: "beta" }),
      mk("t4", 500, { firstPass: null, duration: null, model: "gamma" }),
    ] as never;
    const rows = summarizeByPrimaryModel(tasks);
    // beta 5000 > alpha 4000 > gamma 500.
    expect(rows.map((r) => r.model)).toEqual(["beta", "alpha", "gamma"]);
    const alpha = rows.find((r) => r.model === "alpha")!;
    expect(alpha.tasks).toBe(2);
    expect(alpha.judged).toBe(2);
    expect(alpha.firstPass).toMatchObject({ numerator: 1, denominator: 2, value: 0.5 });
    expect(alpha.smallSample).toBe(true); // denominator 2 < 5
    expect(alpha.reworkTasks).toBe(1);
    expect(alpha.reworkCount).toBe(2);
    expect(alpha.netTokens).toBe(4000);
    // Nearest-rank P50 over [100, 300]: ceil(0.5*2)-1 = index 0 -> 100 (same rule as the page metric).
    expect(alpha.p50Seconds).toBe(100);
    // Cache hit across the bucket: reads 400 / prompt (4000 + 400).
    expect(alpha.cacheHit).toBeCloseTo(400 / 4400);
    const gamma = rows.find((r) => r.model === "gamma")!;
    expect(gamma.judged).toBe(0);
    expect(gamma.firstPass?.value).toBeNull();
    expect(gamma.smallSample).toBe(false);
    expect(gamma.p50Seconds).toBeNull();
  });

  it("buckets tasks without model evidence as unknown and records raw technical ids for tooltips", () => {
    const tasks = [
      {
        todoId: "t1", tokens: { in: 10 }, models: [], outcome: null,
      },
      {
        todoId: "t2",
        tokens: { in: 20 },
        models: [{ requestedModel: "relay/model_api/seed-serving-dev-test-20261128", reportedModel: null, tokens: { in: 20 } }],
        outcome: null,
      },
    ] as never;
    const rows = summarizeByPrimaryModel(tasks);
    expect(rows.find((r) => r.model === "未知")?.tasks).toBe(1);
    const seed = rows.find((r) => r.model === "seed-serving-dev")!;
    expect(seed.technicalIds).toContain("relay/model_api/seed-serving-dev-test-20261128");
  });

  it("sorts tasks by net-new descending then four-kind total without mutating the input", () => {
    const a = { todoId: "a", tokens: { in: 100, cache_read: 9000, out: 0 } } as unknown as OutcomeTask;
    const b = { todoId: "b", tokens: { in: 300, cache_read: 0, out: 0 } } as unknown as OutcomeTask;
    const input = [a, b];
    const sorted = sortTasksByNet(input);
    expect(sorted.map((t) => t.todoId)).toEqual(["b", "a"]); // 300 net > 100 net despite smaller total
    expect(input.map((t) => t.todoId)).toEqual(["a", "b"]);
  });
});

describe("task outcome detail query contract", () => {
  it("sends todo_id (not the list task_id) to the detail route", async () => {
    apiMock.mockResolvedValueOnce({ usage: { todo_id: "todo_1", task: sample.tasks[0] } });
    await fetchTaskOutcomeDetail("todo_1", { days: 7 });
    const url = String(apiMock.mock.calls[0]?.[0] ?? "");
    expect(url).toContain("/usage/task-outcomes/detail");
    expect(url).toContain("todo_id=todo_1");
    expect(url).not.toContain("task_id=");
    expect(url).toContain("days=7");
  });
});
