import { describe, expect, it } from "vitest";
import {
  buildGroupedAdoptEdit,
  buildGroupedAdoptOperations,
  buildOverallAdoptOperations,
  buildUndoGroupedAdoptionEdit,
  canReplayPlacementEdits,
  COMPACT_FOCUS_PRESET_ID,
  copyUIPlacementRegion,
  MAX_UI_PLACEMENT_CONFIRMED_LEAVES,
  MAX_UI_PLACEMENT_OPERATIONS,
  planOverallLayoutAdoption,
  planPresetApply,
  planRegionGroupedAdopt,
  scopePlacementEdit,
} from "./ui-placements-edits";
import { projectUIPlacements } from "./ui-placements-projection";
import {
  uIPlacementEntryVariantID,
  uIPlacementID, uIPlacementManagerID, uIPlacementPresetID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  uIPlacementSlotID, uIPlacementVariantID,
  type UIPlacementBucket, type UIPlacementEntry, type UIPlacementID, type UIPlacementLayout, type UIPlacementPreset,
} from "./ui-placements-wire";

const region_id = uIPlacementRegionID("core/composer.actions");
const meter = uIPlacementID("core/composer.context-meter");
const model = uIPlacementID("core/composer.model");
const attach = uIPlacementID("core/composer.open-attachments");
const from = uIPlacementScope("web:regular");
const ios = uIPlacementScope("ios:compact");
const entryIDs = [meter, model, attach];

function state() {
  const entries: UIPlacementEntry[] = entryIDs.map((id) => ({
    id, visibility: "pinned", binding: { hosts: id === meter ? ["web"] : ["web", "ios"] },
  }));
  const bucket: UIPlacementBucket = { region_id, scope: uIPlacementScope("global"), entries };
  const layout: UIPlacementLayout = {
    owner: { kind: "hub_public", hub_scope: "example-hub", manager_id: uIPlacementManagerID("shared-owner") },
    revision: uIPlacementRevision("first"), baseline: [bucket],
    overrides: [{ region_id, scope: from, order: [attach, meter, model],
      entries: [{ id: meter, visibility: "hidden" }, { id: model, visibility: "more" }] }],
  };
  return { layout, recommendation: { digest: "current", baseline: [bucket] } };
}

describe("region indentation", () => {
  it("overlays each field independently and keeps explicit zeroes", () => {
    const { layout, recommendation } = state();
    layout.baseline[0].indent = { heading_units: 3, row_units: 6, anchor: "disclosure" };
    layout.overrides[0].indent = { row_units: 0 };
    layout.overrides.push({ scope: uIPlacementScope("regular"), region_id, indent: { anchor: "dot" } });
    expect(projectUIPlacements(layout, recommendation, from)[0].indent)
      .toEqual({ heading_units: 3, row_units: 0, anchor: "dot" });
    expect(projectUIPlacements(layout, recommendation, ios)[0].indent).toEqual(layout.baseline[0].indent);
  });

  it("scopes both edits and stops a replay when an inherited field changed", () => {
    const edits = [
      scopePlacementEdit({ op: "set_indent", target: { region_id }, indent: { heading_units: 0 } }, from),
      scopePlacementEdit({ op: "clear_override", target: { region_id }, leaf: "indent" }, from),
    ];
    const snapshot = state();
    const recommendation = { ...snapshot.recommendation, indent_choices: [{
      scope: from, region_id, min_heading_units: 0, max_heading_units: 4, default_heading_units: 3,
      min_row_units: 0, max_row_units: 8, default_row_units: 6, anchors: ["dot" as const], default_anchor: "dot" as const,
    }] };
    const original = { ...snapshot, recommendation };
    const changed = { ...state(), recommendation };
    changed.layout.baseline[0].indent = { anchor: "dot" };
    for (const edit of edits) {
      expect(edit).toMatchObject({ target: { region_id, scope: from } });
      expect(canReplayPlacementEdits(original, original, [edit])).toBe(true);
      expect(canReplayPlacementEdits(original, changed, [edit])).toBe(false);
      expect(canReplayPlacementEdits(original, state(), [edit])).toBe(false);
    }
  });
});

describe("copying effective host bindings", () => {
  it("uses negotiated order for copy and refuses to replay across a changed interleaving", () => {
    const source = state();
    const to = uIPlacementScope("web:compact");
    const baseline = source.layout.baseline[0];
    const entries = baseline.entries!.toReversed();
    const original = { ...source, effective: [{ ...baseline, scope: from }, { ...baseline, scope: to }] };
    const reordered = { ...source, effective: [{ ...baseline, scope: from, entries }, { ...baseline, scope: to }] };
    expect(copyUIPlacementRegion(original, { region_id, from, to, entryIDs }).operations).toEqual([]);
    expect(copyUIPlacementRegion(reordered, { region_id, from, to, entryIDs }).operations).toContainEqual(
      expect.objectContaining({ op: "move_before" }),
    );
    expect(canReplayPlacementEdits(original, reordered, [
      { op: "move_before", target: { region_id, scope: from, id: model }, before_id: meter },
    ])).toBe(false);
  });

  it("excludes Web-only entries from visibility, moves and anchors on iOS", () => {
    expect(copyUIPlacementRegion(state(), { region_id, from, to: ios, entryIDs }).operations).toEqual([
      { op: "set_visibility", target: { region_id, id: model }, visibility: "more" },
      { op: "move_before", target: { region_id, id: attach }, before_id: model },
    ]);
  });

  it.each(["layout", "recommendation"] as const)("honors the exact %s binding for each size", (side) => {
    const snapshot = state();
    snapshot[side].baseline.push({ region_id, scope: ios, entries: [{ id: model, binding: { hosts: ["web"] } }] });
    expect(copyUIPlacementRegion(snapshot, { region_id, from, to: ios, entryIDs }).operations).toEqual([]);
    expect(copyUIPlacementRegion(snapshot, { region_id, from, to: uIPlacementScope("ios:regular"), entryIDs })
      .operations).toHaveLength(2);
  });

  it.each(["global", "regular", "compact"])("copies applicable entries into the shared %s layer", (scope) => {
    const snapshot = state();
    const to = uIPlacementScope(scope);
    const copy = () => copyUIPlacementRegion(snapshot, { region_id, from, to, entryIDs: [meter] }).operations;
    expect(copy()).toEqual([{ op: "set_visibility", target: { region_id, id: meter }, visibility: "hidden" }]);
    snapshot.recommendation.baseline = [{ ...snapshot.recommendation.baseline[0], entries: [
      { id: meter, binding: { hosts: ["ios"] } },
    ] }];
    expect(copy()).toEqual([]);
  });

  it("does not replay a move whose anchor exists but cannot run on the target host", () => {
    const snapshot = state();
    expect(canReplayPlacementEdits(snapshot, snapshot, [
      { op: "move_before", target: { region_id, scope: ios, id: model }, before_id: meter },
    ])).toBe(false);
  });

  it("never replays the protected undo of a grouped adoption, which is bound to the adoption's revision", () => {
    const snapshot = state();
    expect(canReplayPlacementEdits(snapshot, snapshot, [
      { op: "undo_grouped_adoption", revision: snapshot.layout.revision },
    ])).toBe(false);
    expect(scopePlacementEdit({ op: "undo_grouped_adoption", revision: snapshot.layout.revision }, from)).toEqual({
      op: "undo_grouped_adoption",
      revision: snapshot.layout.revision,
    });
  });
});

describe("single-region grouped recommendation adoption planner (#35732)", () => {
  const headerRegion = uIPlacementRegionID("core/conversation.header");
  const tasks = uIPlacementID("core/conversation.tasks");
  const share = uIPlacementID("core/conversation.share");
  const find = uIPlacementID("core/conversation.find");
  const androidCompact = uIPlacementScope("android:compact");

  function headerSnapshot() {
    const owner = { kind: "hub_public" as const, hub_scope: "example-hub", manager_id: uIPlacementManagerID("shared-owner") };
    const layout: UIPlacementLayout = {
      owner,
      revision: uIPlacementRevision("rev-10"),
      baseline: [{
        region_id: headerRegion,
        scope: uIPlacementScope("global"),
        limit: 3,
        variant: uIPlacementVariantID("default"),
        entries: [
          { id: tasks, visibility: "more", binding: { hosts: ["web", "android"] } },
        ],
      }],
      overrides: [{
        region_id: headerRegion,
        scope: from,
        limit: 6,
        entries: [{ id: tasks, visibility: "hidden" }],
      }],
    };
    const recommendation = {
      digest: "digest-2026",
      baseline: [{
        region_id: headerRegion,
        scope: uIPlacementScope("global"),
        limit: 4,
        variant: uIPlacementVariantID("compact"),
        entries: [
          { id: tasks, visibility: "pinned" as const, binding: { hosts: ["web", "android"] } },
          { id: share, visibility: "more" as const, binding: { hosts: ["web", "android"] } },
          { id: find, visibility: "more" as const, binding: { hosts: ["android"] } },
        ],
      }],
    };
    return { layout, recommendation };
  }

  it("default-selects non-overriding changes and leaves explicit user overrides unchecked", () => {
    const snap = headerSnapshot();
    const plan = planRegionGroupedAdopt(snap, headerRegion, from);

    expect(plan.revision).toBe("rev-10");
    expect(plan.recommendationDigest).toBe("digest-2026");

    // On web:regular:
    // - share is unadopted (safe, defaultSelected=true)
    // - find is android-only so excluded on web:regular
    // - tasks visibility is overridden to hidden at web:regular (overwritesUserOverride=true, defaultSelected=false)
    // - limit is overridden to 6 at web:regular (overwritesUserOverride=true, defaultSelected=false)
    // - variant changed in baseline from default -> compact without override (safe, defaultSelected=true)
    expect(plan.changes.map((c) => ({
      key: c.key,
      current: c.currentValue,
      recommended: c.recommendedValue,
      override: c.overwritesUserOverride,
      checked: c.defaultSelected,
    }))).toEqual([
      { key: `${headerRegion}:${tasks}:visibility`, current: "hidden", recommended: "pinned", override: true, checked: false },
      { key: `${headerRegion}:${share}:binding`, current: undefined, recommended: "more", override: false, checked: true },
      { key: `${headerRegion}::limit`, current: "6", recommended: "4", override: true, checked: false },
      { key: `${headerRegion}::variant`, current: "default", recommended: "compact", override: false, checked: true },
    ]);
    expect(plan.safeCount).toBe(2);
    expect(plan.overrideCount).toBe(2);

    // Confirming only default-selected changes omits both user-overridden leaves
    const defaultSelected = new Set(plan.changes.filter((c) => c.defaultSelected).map((c) => c.key));
    expect(buildGroupedAdoptEdit(plan, defaultSelected)).toEqual({
      op: "adopt_recommendation",
      revision: "rev-10",
      recommendation_digest: "digest-2026",
      confirmed: [
        { target: { region_id: headerRegion, id: share }, leaf: "binding" },
        { target: { region_id: headerRegion }, leaf: "variant" },
      ],
    });
    expect(buildGroupedAdoptEdit(plan, new Set())).toBeUndefined();
  });

  it("includes Android-hosted entries when planning for android:compact and skips ancestor-masked overrides", () => {
    const snap = headerSnapshot();
    const androidPlan = planRegionGroupedAdopt(snap, headerRegion, androidCompact);
    expect(androidPlan.changes.map((c) => c.key)).toEqual([
      `${headerRegion}:${tasks}:visibility`,
      `${headerRegion}:${share}:binding`,
      `${headerRegion}:${find}:binding`,
      `${headerRegion}::limit`,
      `${headerRegion}::variant`,
    ]);
    expect(androidPlan.safeCount).toBe(5);
    expect(androidPlan.overrideCount).toBe(0);

    // An override at global masks adopting visibility at web:regular, so it is omitted from web:regular's plan
    snap.layout.overrides = [{
      region_id: headerRegion,
      scope: uIPlacementScope("global"),
      entries: [{ id: tasks, visibility: "hidden" }],
    }];
    const webPlan = planRegionGroupedAdopt(snap, headerRegion, from);
    expect(webPlan.changes.some((c) => c.entryId === tasks && c.leaf === "visibility")).toBe(false);
  });

  it("returns an empty plan when effective layout already matches recommendation", () => {
    const snap = state();
    snap.layout.overrides = [];
    const plan = planRegionGroupedAdopt(snap, region_id, from);
    expect(plan.changes).toEqual([]);
    expect(plan.safeCount).toBe(0);
    expect(plan.overrideCount).toBe(0);
  });

  it("emits buildUndoGroupedAdoptionEdit only when protected_undo matches the current revision", () => {
    const base = state();
    expect(buildUndoGroupedAdoptionEdit(base)).toBeUndefined();
    expect(buildUndoGroupedAdoptionEdit({
      ...base,
      protected_undo: { revision: uIPlacementRevision("stale"), scopes: [from] },
    })).toBeUndefined();
    expect(buildUndoGroupedAdoptionEdit({
      ...base,
      protected_undo: { revision: base.layout.revision, scopes: [from] },
    })).toEqual({
      op: "undo_grouped_adoption",
      revision: base.layout.revision,
    });
  });

  // Exact JS simulation of server `edit.go` `adoptLeaf("order")` + `recommendedOrder` + `layout.go` `permute`.
  function simulateServerOrderAdopt(
    baselineOrder: readonly UIPlacementID[],
    recOrder: readonly UIPlacementID[],
    confirmedOrderIds: readonly UIPlacementID[],
    opts?: { ancestorOrders?: readonly (readonly UIPlacementID[])[]; exactOrder?: readonly UIPlacementID[] },
  ): UIPlacementID[] {
    const move = (ids: UIPlacementID[], id: UIPlacementID, anchor: UIPlacementID, after: boolean) => {
      const next = [...ids];
      next.splice(next.indexOf(id), 1);
      let to = next.indexOf(anchor);
      if (after) to++;
      next.splice(to, 0, id);
      return next;
    };
    const recommendedOrder = (before: UIPlacementID[], rec: readonly UIPlacementID[], id: UIPlacementID) => {
      const at = rec.indexOf(id);
      for (const anchor of rec.slice(at + 1)) {
        if (before.includes(anchor)) return move(before, id, anchor, false);
      }
      for (let i = at - 1; i >= 0; i--) {
        const anchor = rec[i]!;
        if (before.includes(anchor)) return move(before, id, anchor, true);
      }
      return before;
    };
    const permute = (ids: UIPlacementID[], order: readonly UIPlacementID[]) => {
      if (!order.length) return ids;
      const ordered = order.filter((id) => ids.includes(id));
      const ranked = new Set(ordered);
      let k = 0;
      return ids.map((id) => (ranked.has(id) ? ordered[k++]! : id));
    };

    let base = [...baselineOrder];
    let exact = [...(opts?.exactOrder ?? [])];
    for (const id of confirmedOrderIds) {
      base = recommendedOrder(base, recOrder, id);
      exact = exact.filter((item) => item !== id);
    }
    let eff = [...base];
    for (const anc of opts?.ancestorOrders ?? []) eff = permute(eff, anc);
    eff = permute(eff, exact);
    return eff;
  }

  function orderSnapshot(
    baselineIds: readonly UIPlacementID[],
    recIds: readonly UIPlacementID[],
    overrides: UIPlacementBucket[] = [],
  ) {
    const owner = { kind: "hub_public" as const, hub_scope: "example-hub", manager_id: uIPlacementManagerID("shared-owner") };
    const mkEntries = (ids: readonly UIPlacementID[]) =>
      ids.map((id) => ({ id, visibility: "pinned" as const, binding: { hosts: ["web"] } }));
    return {
      layout: {
        owner,
        revision: uIPlacementRevision("rev-order"),
        baseline: [{ region_id: headerRegion, scope: uIPlacementScope("global"), entries: mkEntries(baselineIds) }],
        overrides,
      },
      recommendation: {
        digest: "digest-order",
        baseline: [{ region_id: headerRegion, scope: uIPlacementScope("global"), entries: mkEntries(recIds) }],
      },
    };
  }

  it("plans order confirmations that reach exact recommended order on [A,B,C,D] -> [B,D,A,C] and all 4-item permutations (#36099)", () => {
    const A = uIPlacementID("core/conversation.a");
    const B = uIPlacementID("core/conversation.b");
    const C = uIPlacementID("core/conversation.c");
    const D = uIPlacementID("core/conversation.d");

    // Regression lock for the exact #36099 counterexample where LCS [B,D] previously produced [A,C,B,D].
    const counterSnap = orderSnapshot([A, B, C, D], [B, D, A, C]);
    const counterPlan = planRegionGroupedAdopt(counterSnap, headerRegion, from);
    const counterOrderIds = counterPlan.changes.filter((c) => c.leaf === "order").map((c) => c.entryId!);
    expect(counterOrderIds.length).toBeGreaterThan(0);
    expect(simulateServerOrderAdopt([A, B, C, D], [B, D, A, C], counterOrderIds)).toEqual([B, D, A, C]);

    // Exhaustive check across all 24 permutations of [A, B, C, D] -> [B, D, A, C] and [A, B, C, D].
    const permuteAll = <T,>(items: readonly T[]): T[][] => {
      if (items.length <= 1) return [[...items]];
      return items.flatMap((head, idx) =>
        permuteAll([...items.slice(0, idx), ...items.slice(idx + 1)]).map((tail) => [head, ...tail]),
      );
    };
    const all4 = permuteAll([A, B, C, D]);
    for (const target of [[B, D, A, C], [A, B, C, D]] as const) {
      for (const cur of all4) {
        const snap = orderSnapshot(cur, target);
        const plan = planRegionGroupedAdopt(snap, headerRegion, from);
        const ids = plan.changes.filter((c) => c.leaf === "order").map((c) => c.entryId!);
        if (cur.every((id, idx) => id === target[idx])) {
          expect(ids).toEqual([]);
        } else {
          expect(simulateServerOrderAdopt(cur, target, ids)).toEqual(target);
        }
      }
    }
  });

  it("respects ancestor order locks and marks exact-scope order overrides accurately (#36099)", () => {
    const A = uIPlacementID("core/conversation.a");
    const B = uIPlacementID("core/conversation.b");
    const C = uIPlacementID("core/conversation.c");
    const D = uIPlacementID("core/conversation.d");
    const Z = uIPlacementID("core/conversation.z");

    // 1. Exact-scope order override (even referencing an excluded entry Z) clears cleanly and marks overwritesUserOverride.
    const exactSnap = orderSnapshot([Z, A, B], [Z, A, B], [
      { region_id: headerRegion, scope: from, order: [B, Z] },
    ]);
    const exactPlan = planRegionGroupedAdopt(exactSnap, headerRegion, from, { excludedEntryIds: new Set([Z]) });
    const exactOrderChanges = exactPlan.changes.filter((c) => c.leaf === "order");
    expect(exactOrderChanges.some((c) => c.entryId === B && c.overwritesUserOverride)).toBe(true);
    const afterExact = simulateServerOrderAdopt(
      [Z, A, B],
      [Z, A, B],
      exactOrderChanges.map((c) => c.entryId!),
      { exactOrder: [B, Z] },
    ).filter((id) => id !== Z);
    expect(afterExact).toEqual([A, B]);

    // 2. Ancestor-scope order override on B skips B (never confirms it) while still aligning [A,B,C,D] -> [B,D,A,C].
    const ancSnap = orderSnapshot([A, B, C, D], [B, D, A, C], [
      { region_id: headerRegion, scope: uIPlacementScope("global"), order: [B] },
    ]);
    const ancPlan = planRegionGroupedAdopt(ancSnap, headerRegion, from);
    const ancIds = ancPlan.changes.filter((c) => c.leaf === "order").map((c) => c.entryId!);
    expect(ancIds).not.toContain(B);
    expect(simulateServerOrderAdopt([A, B, C, D], [B, D, A, C], ancIds, { ancestorOrders: [[B]] })).toEqual([B, D, A, C]);
  });
});

describe("planPresetApply — Compact Focus curated layout preset (#36368)", () => {
  const globalScope = uIPlacementScope("global");
  const webRegular = uIPlacementScope("web:regular");
  const webCompact = uIPlacementScope("web:compact");
  const headerRegion = uIPlacementRegionID("core/conversation.header");
  const chromeRegion = uIPlacementRegionID("core/conversation.chrome");
  const processRegion = uIPlacementRegionID("core/message.process-blocks");
  const sidebarConvRegion = uIPlacementRegionID("core/navigation.sidebar-conversations");
  const sidebarAgentsRegion = uIPlacementRegionID("core/navigation.sidebar-agents");

  const filesId = uIPlacementID("core/conversation.files");
  const newChatId = uIPlacementID("core/conversation.new-chat");
  const relationBarId = uIPlacementID("core/conversation.relation-bar");
  const topicsBarId = uIPlacementID("core/conversation.topics-bar");
  const goalBarId = uIPlacementID("core/conversation.goal-bar");
  const bgActivityId = uIPlacementID("core/message.background-activity");
  const statusCountsId = uIPlacementID("core/navigation.conversation-status-counts");
  const rowMachineId = uIPlacementID("core/navigation.conversation-row-machine");
  const agentsCountsId = uIPlacementID("core/navigation.sidebar-agents-counts");

  const compactFocusPreset: UIPlacementPreset = {
    id: COMPACT_FOCUS_PRESET_ID,
    overrides: [
      {
        scope: globalScope,
        region_id: headerRegion,
        limit: 2,
        entries: [
          { id: filesId, visibility: "more" },
          { id: newChatId, visibility: "more" },
        ],
      },
      {
        scope: globalScope,
        region_id: chromeRegion,
        entries: [
          { id: relationBarId, visibility: "hidden" },
          { id: topicsBarId, visibility: "hidden" },
          { id: goalBarId, visibility: "hidden" },
        ],
      },
      {
        scope: globalScope,
        region_id: processRegion,
        entries: [{ id: bgActivityId, visibility: "hidden" }],
      },
      {
        scope: globalScope,
        region_id: sidebarConvRegion,
        limit: 3,
        entries: [
          { id: statusCountsId, visibility: "hidden" },
          { id: rowMachineId, visibility: "hidden" },
        ],
      },
      {
        scope: globalScope,
        region_id: sidebarAgentsRegion,
        entries: [{ id: agentsCountsId, visibility: "hidden" }],
      },
    ],
  };

  function presetSnapshot(opts?: {
    withPresets?: boolean;
    overrides?: UIPlacementBucket[];
    bgBaselineVis?: "pinned" | "hidden";
    omitNewChatFromBaseline?: boolean;
  }) {
    const owner = { kind: "hub_public" as const, hub_scope: "example-hub", manager_id: uIPlacementManagerID("shared-owner") };
    const mk = (id: UIPlacementID, visibility: "pinned" | "more" | "hidden") => ({
      id,
      visibility,
      binding: { hosts: ["web", "macos"] },
    });
    const recBaseline: UIPlacementBucket[] = [
      { scope: globalScope, region_id: headerRegion, limit: 4, entries: [mk(filesId, "pinned"), mk(newChatId, "pinned")] },
      { scope: globalScope, region_id: chromeRegion, entries: [mk(relationBarId, "pinned"), mk(topicsBarId, "pinned"), mk(goalBarId, "pinned")] },
      { scope: globalScope, region_id: processRegion, entries: [mk(bgActivityId, opts?.bgBaselineVis ?? "pinned")] },
      { scope: globalScope, region_id: sidebarConvRegion, limit: 5, entries: [mk(statusCountsId, "pinned"), mk(rowMachineId, "pinned")] },
      { scope: globalScope, region_id: sidebarAgentsRegion, entries: [mk(agentsCountsId, "pinned")] },
    ];
    const layoutBaseline: UIPlacementBucket[] = opts?.omitNewChatFromBaseline
      ? [
          { scope: globalScope, region_id: headerRegion, limit: 4, entries: [mk(filesId, "pinned")] },
          ...recBaseline.slice(1),
        ]
      : recBaseline;
    return {
      layout: {
        owner,
        revision: uIPlacementRevision("rev-p1"),
        baseline: layoutBaseline,
        overrides: opts?.overrides ?? [],
      },
      recommendation: {
        digest: "digest-p1",
        baseline: recBaseline,
        ...(opts?.withPresets === false ? {} : { presets: [compactFocusPreset] }),
      },
    };
  }

  it("degrades safely when older Hubs omit presets or lack the requested preset ID", () => {
    const oldHub = presetSnapshot({ withPresets: false });
    expect(planPresetApply(oldHub, webRegular)).toMatchObject({
      available: false,
      changes: [],
      operations: [],
    });
    expect(planPresetApply(presetSnapshot(), webRegular, uIPlacementPresetID("unknown_preset"))).toMatchObject({
      available: false,
      changes: [],
      operations: [],
    });
    expect(planPresetApply(undefined, webRegular)).toMatchObject({ available: false, changes: [], operations: [] });
  });

  it("plans real diffs across all 5 regions, pins background-activity to global, and flags exact & ancestor user overrides", () => {
    const snap = presetSnapshot({
      overrides: [
        // Exact override at web:regular on header limit
        { scope: webRegular, region_id: headerRegion, limit: 6 },
        // Ancestor override at global on files visibility
        { scope: globalScope, region_id: headerRegion, entries: [{ id: filesId, visibility: "pinned" }] },
        // Already matches preset on goal-bar -> must be omitted from diff & ops
        { scope: webRegular, region_id: chromeRegion, entries: [{ id: goalBarId, visibility: "hidden" }] },
      ],
    });
    const plan = planPresetApply(snap, webRegular);
    expect(plan.available).toBe(true);
    expect(plan.presetId).toBe("compact_focus");
    expect(plan.globalChangeCount).toBe(1);
    expect(plan.overrideCount).toBe(2);

    // goal-bar already matches preset -> excluded
    expect(plan.changes.some((c) => c.entryId === goalBarId)).toBe(false);

    // background-activity is pinned to global; every other leaf targets web:regular
    const bgChange = plan.changes.find((c) => c.entryId === bgActivityId)!;
    expect(bgChange).toMatchObject({
      targetScope: globalScope,
      isGlobalProductSwitch: true,
      currentValue: "pinned",
      targetValue: "hidden",
      overwritesUserOverride: false,
    });
    for (const c of plan.changes.filter((item) => item.entryId !== bgActivityId)) {
      expect(c.targetScope).toBe(webRegular);
      expect(c.isGlobalProductSwitch).toBe(false);
    }

    // Both exact-scope limit override and ancestor-scope files override are flagged
    expect(plan.changes.find((c) => c.regionId === headerRegion && c.leaf === "limit")?.overwritesUserOverride).toBe(true);
    expect(plan.changes.find((c) => c.entryId === filesId)?.overwritesUserOverride).toBe(true);
    expect(plan.changes.find((c) => c.entryId === newChatId)?.overwritesUserOverride).toBe(false);

    // Atomic operations carry explicit target.scope (global for background-activity, web:regular for others)
    expect(plan.operations.find((op) => op.op === "set_visibility" && op.target.id === bgActivityId)).toEqual({
      op: "set_visibility",
      target: { scope: globalScope, region_id: processRegion, id: bgActivityId },
      visibility: "hidden",
    });
    expect(plan.operations.find((op) => op.op === "set_limit" && op.target.region_id === headerRegion)).toEqual({
      op: "set_limit",
      target: { scope: webRegular, region_id: headerRegion },
      limit: 2,
    });
  });

  it("returns empty operations when the current layout already matches compact_focus and supports unadopted entries + compact scope", () => {
    const matched = presetSnapshot({
      bgBaselineVis: "hidden",
      overrides: compactFocusPreset.overrides.map((bucket) => ({
        ...bucket,
        scope: bucket.region_id === processRegion ? globalScope : webCompact,
      })),
    });
    const noopPlan = planPresetApply(matched, webCompact);
    expect(noopPlan.available).toBe(true);
    expect(noopPlan.changes).toEqual([]);
    expect(noopPlan.operations).toEqual([]);

    // Unadopted entry prepends a single adopt_recommendation binding op before set_visibility
    const withUnadopted = presetSnapshot({ omitNewChatFromBaseline: true });
    const adoptPlan = planPresetApply(withUnadopted, webCompact);
    expect(adoptPlan.operations[0]).toEqual({
      op: "adopt_recommendation",
      revision: "rev-p1",
      recommendation_digest: "digest-p1",
      confirmed: [{ target: { scope: webCompact, region_id: headerRegion, id: newChatId }, leaf: "binding" }],
    });
    expect(adoptPlan.operations.some((op) => op.op === "set_visibility" && op.target.id === newChatId && op.target.scope === webCompact)).toBe(true);
  });
});

describe("overall multi-region adoption planner & atomic override-clear operations (#38412)", () => {
  const globalScope = uIPlacementScope("global");
  const webRegular = uIPlacementScope("web:regular");
  const headerRegion = uIPlacementRegionID("core/conversation.header");
  const composerRegion = uIPlacementRegionID("core/composer.actions");
  const sidebarRegion = uIPlacementRegionID("core/navigation.sidebar-conversations");
  const footerRegion = uIPlacementRegionID("core/message.footer");

  const tasks = uIPlacementID("core/conversation.tasks");
  const files = uIPlacementID("core/conversation.files");
  const share = uIPlacementID("core/conversation.share");
  const ctxMeter = uIPlacementID("core/composer.context-meter");
  const copyId = uIPlacementID("core/message.copy");

  function multiRegionSnapshot() {
    const owner = { kind: "hub_public" as const, hub_scope: "example-hub", manager_id: uIPlacementManagerID("shared-owner") };
    const layout: UIPlacementLayout = {
      owner,
      revision: uIPlacementRevision("rev-overall-1"),
      baseline: [
        {
          region_id: headerRegion,
          scope: globalScope,
          limit: 3,
          variant: uIPlacementVariantID("default"),
          entries: [
            { id: tasks, visibility: "pinned", binding: { hosts: ["web"] } },
            { id: files, visibility: "more", binding: { hosts: ["web"] } },
          ],
        },
        {
          region_id: composerRegion,
          scope: webRegular,
          entries: [
            {
              id: ctxMeter,
              visibility: "pinned",
              slot: uIPlacementSlotID("in-composer"),
              variant: uIPlacementEntryVariantID("bar"),
              binding: { hosts: ["web"] },
            },
          ],
        },
        {
          region_id: sidebarRegion,
          scope: webRegular,
          indent: { heading_units: 3, row_units: 6, anchor: "disclosure" },
          entries: [],
        },
        {
          region_id: footerRegion,
          scope: globalScope,
          entries: [{ id: copyId, visibility: "pinned", binding: { hosts: ["web"] } }],
        },
      ],
      overrides: [
        {
          region_id: headerRegion,
          scope: webRegular,
          limit: 6,
          variant: uIPlacementVariantID("status"),
          order: [files, tasks],
          entries: [{ id: tasks, visibility: "hidden" }],
        },
        {
          region_id: composerRegion,
          scope: webRegular,
          entries: [
            {
              id: ctxMeter,
              slot: uIPlacementSlotID("bottom-bar"),
              variant: uIPlacementEntryVariantID("ring"),
            },
          ],
        },
        {
          region_id: sidebarRegion,
          scope: webRegular,
          indent: { heading_units: 1, row_units: 2, anchor: "dot" },
        },
      ],
    };

    const recommendation = {
      digest: "digest-overall-v2",
      baseline: [
        {
          region_id: headerRegion,
          scope: globalScope,
          limit: 4,
          variant: uIPlacementVariantID("compact"),
          entries: [
            { id: tasks, visibility: "pinned" as const, binding: { hosts: ["web"] } },
            { id: files, visibility: "pinned" as const, binding: { hosts: ["web"] } },
            { id: share, visibility: "more" as const, binding: { hosts: ["web"] } },
          ],
        },
        {
          region_id: composerRegion,
          scope: webRegular,
          entries: [
            {
              id: ctxMeter,
              visibility: "pinned" as const,
              slot: uIPlacementSlotID("in-composer"),
              variant: uIPlacementEntryVariantID("percent"),
              binding: { hosts: ["web"] },
            },
          ],
        },
        {
          region_id: sidebarRegion,
          scope: webRegular,
          indent: { heading_units: 2, row_units: 4, anchor: "disclosure" as const },
          entries: [],
        },
        // Footer already matches recommendation -> must be omitted from overall plan.
        {
          region_id: footerRegion,
          scope: globalScope,
          entries: [{ id: copyId, visibility: "pinned" as const, binding: { hosts: ["web"] } }],
        },
      ],
      entry_choices: [
        {
          scope: webRegular,
          region_id: composerRegion,
          id: ctxMeter,
          slots: [uIPlacementSlotID("in-composer"), uIPlacementSlotID("bottom-bar")],
          variants: [
            uIPlacementEntryVariantID("bar"),
            uIPlacementEntryVariantID("ring"),
            uIPlacementEntryVariantID("percent"),
          ],
        },
      ],
      indent_choices: [
        {
          scope: webRegular,
          region_id: sidebarRegion,
          min_heading_units: 0,
          max_heading_units: 4,
          default_heading_units: 3,
          min_row_units: 0,
          max_row_units: 8,
          default_row_units: 6,
          anchors: ["disclosure" as const, "dot" as const],
          default_anchor: "disclosure" as const,
        },
      ],
    };

    const effective = projectUIPlacements(layout, recommendation, webRegular);
    return { layout, recommendation, effective };
  }

  it("aggregates multi-region diffs, omits unchanged regions, and appends clear_override only for opted-in overrides across all 7 clearable leaves", () => {
    const snap = multiRegionSnapshot();
    const plan = planOverallLayoutAdoption(snap, webRegular);

    expect(plan.revision).toBe("rev-overall-1");
    expect(plan.recommendationDigest).toBe("digest-overall-v2");
    expect(plan.regions.map((g) => g.regionId)).toEqual([headerRegion, composerRegion, sidebarRegion]);
    expect(plan.regions.some((g) => g.regionId === footerRegion)).toBe(false);
    expect(plan.totalChanges).toBe(plan.safeCount + plan.overrideCount);
    expect(plan.safeCount).toBe(2); // header files visibility + share binding
    expect(plan.overrideCount).toBe(7); // header: tasks visibility, order, limit, variant; composer: slot, entry_variant; sidebar: indent

    // 1. Default safe-only selection emits 1 adopt_recommendation and 0 clear_override ops.
    const safeKeys = new Set(
      plan.regions.flatMap((g) => g.changes.filter((c) => c.defaultSelected).map((c) => c.key)),
    );
    const safeBatch = buildOverallAdoptOperations(plan, safeKeys);
    expect(safeBatch.exceedsLimit).toBe(false);
    expect(safeBatch.clearOverrideCount).toBe(0);
    expect(safeBatch.operations).toHaveLength(1);
    expect(safeBatch.operations[0]?.op).toBe("adopt_recommendation");

    // 2. Selecting ALL changes (safe + all 7 overridden leaves) emits 1 adopt_recommendation + 7 clear_override ops (never binding).
    const allKeys = new Set(plan.regions.flatMap((g) => g.changes.map((c) => c.key)));
    const allBatch = buildOverallAdoptOperations(plan, allKeys);
    expect(allBatch.exceedsLimit).toBe(false);
    expect(allBatch.confirmedCount).toBe(9);
    expect(allBatch.clearOverrideCount).toBe(7);
    expect(allBatch.operations).toHaveLength(8);
    expect(allBatch.operations[0]?.op).toBe("adopt_recommendation");

    const clearOps = allBatch.operations.slice(1);
    expect(clearOps.every((op) => op.op === "clear_override")).toBe(true);
    expect(clearOps.some((op) => op.op === "clear_override" && op.leaf === "binding")).toBe(false);
    expect(clearOps).toEqual([
      { op: "clear_override", target: { region_id: headerRegion, id: tasks }, leaf: "visibility" },
      { op: "clear_override", target: { region_id: headerRegion, id: expect.any(String) }, leaf: "order" },
      { op: "clear_override", target: { region_id: headerRegion }, leaf: "limit" },
      { op: "clear_override", target: { region_id: headerRegion }, leaf: "variant" },
      { op: "clear_override", target: { region_id: composerRegion, id: ctxMeter }, leaf: "slot" },
      { op: "clear_override", target: { region_id: composerRegion, id: ctxMeter }, leaf: "entry_variant" },
      { op: "clear_override", target: { region_id: sidebarRegion }, leaf: "indent" },
    ]);

    // Single-region buildGroupedAdoptOperations benefits from the exact same override-clear fix.
    const headerPlan = plan.regions[0]!.plan;
    const headerAllKeys = new Set(headerPlan.changes.map((c) => c.key));
    const headerBatch = buildGroupedAdoptOperations(headerPlan, headerAllKeys);
    expect(headerBatch.operations[0]?.op).toBe("adopt_recommendation");
    expect(headerBatch.clearOverrideCount).toBe(4);
    expect(headerBatch.operations).toHaveLength(5);

    // Scoped atomic batch is never auto-replayed on 409 conflict.
    const scopedOps = allBatch.operations.map((op) => scopePlacementEdit(op, webRegular));
    expect(canReplayPlacementEdits(snap, snap, scopedOps)).toBe(false);
  });

  it("returns an empty overall plan when zero diffs exist or snapshot/scope is unavailable", () => {
    expect(planOverallLayoutAdoption(undefined, webRegular)).toMatchObject({
      regions: [],
      totalChanges: 0,
      safeCount: 0,
      overrideCount: 0,
    });
    const matched = state();
    matched.layout.overrides = [];
    expect(planOverallLayoutAdoption(matched, webRegular)).toMatchObject({
      regions: [],
      totalChanges: 0,
    });
    expect(planOverallLayoutAdoption(matched, uIPlacementScope("unknown:scope"))).toMatchObject({
      regions: [],
      totalChanges: 0,
    });
  });

  it("surfaces server maxOperations (64) and maxConfirmedLeaves (256) boundaries without silent drops", () => {
    const owner = { kind: "hub_public" as const, hub_scope: "example-hub", manager_id: uIPlacementManagerID("shared-owner") };
    // 64 overridden entries -> 1 adopt_recommendation + 64 clear_override = 65 ops > MAX_UI_PLACEMENT_OPERATIONS (64).
    const overrideIds = Array.from({ length: MAX_UI_PLACEMENT_OPERATIONS }, (_, i) => uIPlacementID(`core/bulk.item-${i}`));
    const snap64 = {
      layout: {
        owner,
        revision: uIPlacementRevision("rev-64"),
        baseline: [{
          region_id: headerRegion,
          scope: globalScope,
          entries: overrideIds.map((id) => ({ id, visibility: "pinned" as const, binding: { hosts: ["web"] } })),
        }],
        overrides: [{
          region_id: headerRegion,
          scope: webRegular,
          entries: overrideIds.map((id) => ({ id, visibility: "hidden" as const })),
        }],
      },
      recommendation: {
        digest: "digest-64",
        baseline: [{
          region_id: headerRegion,
          scope: globalScope,
          entries: overrideIds.map((id) => ({ id, visibility: "pinned" as const, binding: { hosts: ["web"] } })),
        }],
      },
    };
    const plan64 = planOverallLayoutAdoption(snap64, webRegular);
    const all64Keys = new Set(plan64.regions[0]!.changes.map((c) => c.key));
    const batch64 = buildOverallAdoptOperations(plan64, all64Keys);
    expect(batch64.operations).toHaveLength(MAX_UI_PLACEMENT_OPERATIONS + 1);
    expect(batch64.exceedsLimit).toBe(true);
    expect(batch64.limitReason).toBe("max_operations");

    // 63 overridden entries -> 1 + 63 = 64 ops -> exactly within limit.
    const keys63 = new Set([...all64Keys].slice(0, MAX_UI_PLACEMENT_OPERATIONS - 1));
    const batch63 = buildOverallAdoptOperations(plan64, keys63);
    expect(batch63.operations).toHaveLength(MAX_UI_PLACEMENT_OPERATIONS);
    expect(batch63.exceedsLimit).toBe(false);

    // 257 safe unadopted entries -> 1 op with 257 confirmed leaves > MAX_UI_PLACEMENT_CONFIRMED_LEAVES (256).
    const safeIds = Array.from({ length: MAX_UI_PLACEMENT_CONFIRMED_LEAVES + 1 }, (_, i) => uIPlacementID(`core/bulk.safe-${i}`));
    const snap257 = {
      layout: {
        owner,
        revision: uIPlacementRevision("rev-257"),
        baseline: [{ region_id: headerRegion, scope: globalScope, entries: [] }],
        overrides: [],
      },
      recommendation: {
        digest: "digest-257",
        baseline: [{
          region_id: headerRegion,
          scope: globalScope,
          entries: safeIds.map((id) => ({ id, visibility: "more" as const, binding: { hosts: ["web"] } })),
        }],
      },
    };
    const plan257 = planOverallLayoutAdoption(snap257, webRegular);
    const all257Keys = new Set(plan257.regions[0]!.changes.map((c) => c.key));
    const batch257 = buildOverallAdoptOperations(plan257, all257Keys);
    expect(batch257.confirmedCount).toBe(MAX_UI_PLACEMENT_CONFIRMED_LEAVES + 1);
    expect(batch257.exceedsLimit).toBe(true);
    expect(batch257.limitReason).toBe("max_confirmed_leaves");
  });
});
