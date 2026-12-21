// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { setPairedToken } from "../../lib/api";
import { clearFeedCache, feedCacheScope, scopedKey } from "../../lib/feed-cache";
import {
  uIPlacementEntryVariantID,
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  uIPlacementSlotID,
  uIPlacementVariantID,
  type UIPlacementOwnerRef,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import type { PrivatePlacements, PublicPlacements } from "../../lib/ui-placements-client";
import {
  COMPOSER_SAVED_PROMPTS_REGION,
  savedPromptPlacementID,
} from "../chat/composer-saved-prompt-placements";
import {
  buildLayoutRollbackPlan,
  buildPrivateRollbackOps,
  buildRollbackOps,
  buildSingleEditUndo,
  canonicalizeLayoutPayload,
  captureLayoutHistoryPayload,
  captureTargetBeforeCopy,
  createLayoutHistoryStore,
  fingerprintLayoutPayload,
  LAYOUT_HISTORY_COOLDOWN_MS,
  LAYOUT_HISTORY_MAX_ENTRIES,
  LAYOUT_HISTORY_STORAGE_PREFIX,
  layoutHistoryStore,
  retryFailedLayoutSources,
  summarizeLayoutPayload,
  type LayoutHistoryPayload,
} from "./interface-layout-history";
import { buildScopeResetPlan } from "./interface-layout-model";
import { WORKBENCH_REGIONS } from "./interface-layout-catalog";

function makeMemoryStorage(opts?: { throwOnGet?: boolean; maxBytes?: number; blockSet?: boolean }): Storage {
  const map = new Map<string, string>();
  return {
    get length() {
      return map.size;
    },
    clear() {
      map.clear();
    },
    getItem(key: string) {
      if (opts?.throwOnGet) throw new Error("SecurityError");
      return map.get(key) ?? null;
    },
    key(index: number) {
      return [...map.keys()][index] ?? null;
    },
    removeItem(key: string) {
      map.delete(key);
    },
    setItem(key: string, value: string) {
      if (opts?.blockSet) throw new DOMException("QuotaExceededError", "QuotaExceededError");
      if (opts?.maxBytes !== undefined && value.length > opts.maxBytes) {
        throw new DOMException("QuotaExceededError", "QuotaExceededError");
      }
      map.set(key, value);
    },
  };
}

function makePayload(tag: string, extra?: Partial<LayoutHistoryPayload>): LayoutHistoryPayload {
  return {
    publicOverrides: tag
      ? [
          {
            region_id: "core/conversation.header",
            entries: [{ id: `core/conversation.${tag}`, visibility: "hidden" }],
          },
        ]
      : [],
    ...extra,
  };
}

const PUBLIC_OWNER: UIPlacementOwnerRef = {
  kind: "hub_public",
  hub_scope: "hub-test",
  manager_id: uIPlacementManagerID("m-owner"),
};

const PRIVATE_OWNER: UIPlacementOwnerRef = {
  kind: "assistant_private",
  hub_scope: "hub-test",
  manager_id: uIPlacementManagerID("m-owner"),
};

function makePublicSnapshot(overrides: PublicPlacements["layout"]["overrides"] = []): PublicPlacements {
  const webEntry = (id: string, visibility: UIPlacementVisibility) => ({
    id: uIPlacementID(id),
    visibility,
    binding: { hosts: ["web"] as ("web")[] },
  });
  return {
    layout: {
      owner: PUBLIC_OWNER,
      revision: uIPlacementRevision("rev-1"),
      baseline: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("global"),
          limit: 4,
          variant: uIPlacementVariantID("default"),
          entries: [
            webEntry("core/conversation.tasks", "pinned"),
            webEntry("core/conversation.files", "pinned"),
          ],
        },
        {
          region_id: uIPlacementRegionID("core/navigation.sidebar-header"),
          scope: uIPlacementScope("global"),
          entries: [webEntry("core/navigation.search-chats", "pinned")],
        },
      ],
      overrides,
    },
    recommendation: {
      digest: "digest-1",
      baseline: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("global"),
          limit: 4,
          variant: uIPlacementVariantID("default"),
          entries: [
            webEntry("core/conversation.tasks", "pinned"),
            webEntry("core/conversation.files", "pinned"),
            webEntry("core/conversation.share", "more"),
          ],
        },
        {
          region_id: uIPlacementRegionID("core/navigation.sidebar-header"),
          scope: uIPlacementScope("global"),
          entries: [webEntry("core/navigation.search-chats", "pinned")],
        },
      ],
      variant_choices: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("global"),
          variants: [uIPlacementVariantID("compact")],
        },
      ],
    },
  };
}

function makePrivateSnapshot(overrides: PrivatePlacements["layout"]["overrides"] = []): PrivatePlacements {
  const p1 = savedPromptPlacementID("prompt-a");
  const p2 = savedPromptPlacementID("prompt-b");
  return {
    layout: {
      owner: PRIVATE_OWNER,
      revision: uIPlacementRevision("priv-rev-1"),
      baseline: [
        {
          region_id: COMPOSER_SAVED_PROMPTS_REGION,
          scope: uIPlacementScope("global"),
          entries: [
            { id: p1, visibility: "more", binding: { hosts: ["web"] } },
            { id: p2, visibility: "more", binding: { hosts: ["web"] } },
          ],
        },
      ],
      overrides,
    },
    recommendation: {
      digest: "priv-digest-1",
      baseline: [
        {
          region_id: COMPOSER_SAVED_PROMPTS_REGION,
          scope: uIPlacementScope("global"),
          entries: [
            { id: p1, visibility: "more", binding: { hosts: ["web"] } },
            { id: p2, visibility: "more", binding: { hosts: ["web"] } },
          ],
        },
      ],
    },
  };
}

describe("layout history v2", () => {
  const scope = uIPlacementScope("web:regular");
  const region_id = uIPlacementRegionID("core/conversation.header");
  const id = uIPlacementID("core/conversation.tasks");
  const target = { region_id, id };
  const slot = uIPlacementSlotID("bottom-bar");
  const variant = uIPlacementEntryVariantID("compact");
  const managerId = "m-owner";
  const sidebarPrefs = { order: ["home"], shown: [], hidden: [] };
  const overviewPrefs = [{ section: "computers", hidden: true }];
  const current = { scope, managerId, sidebarPrefs, overviewPrefs, privateSnapshot: undefined };

  function presented(overrides: PublicPlacements["layout"]["overrides"] = []) {
    const snapshot = makePublicSnapshot(overrides);
    snapshot.effective = snapshot.layout.baseline.map((bucket) => ({ ...bucket, scope }));
    snapshot.recommendation.entry_choices = [
      { ...target, scope: uIPlacementScope("global"), slots: [slot] },
      { ...target, scope, variants: [variant] },
    ];
    return snapshot;
  }

  it("keeps both v1 formats readable after a v2 write without clearing unrecorded presentation leaves", () => {
    const key = `${LAYOUT_HISTORY_STORAGE_PREFIX}${scope}`;
    const legacy = [makePayload("tasks"), makePayload("")].map((payload, index) => ({
      scope, payload, id: `old-${index}`, createdAt: 100 - index, reason: "settled",
    }));
    const publicSnapshot = presented([{ scope, region_id, entries: [{ id, slot, variant, visibility: "more" }] }]);
    for (const raw of [legacy, { version: 1, entries: legacy }]) {
      const storage = makeMemoryStorage();
      storage.setItem(key, JSON.stringify(raw));
      const store = createLayoutHistoryStore({ storage });
      expect(store.getEntries(scope)).toHaveLength(2);
      const payload = captureLayoutHistoryPayload({ ...current, publicSnapshot });
      store.captureBeforeAction(scope, payload, "before_restore");
      expect(JSON.parse(storage.getItem(key)!)).toMatchObject({ version: 2 });
      const reloaded = createLayoutHistoryStore({ storage }).getEntries(scope);
      expect(reloaded).toHaveLength(3);
      expect(reloaded[0]).toMatchObject({
        schemaVersion: 2, scope, owner: { kind: "hub_public", managerId },
        payload: { publicOverrides: [{ region_id, entries: [{ id, visibility: "more", slot, entry_variant: variant }] }] },
        summary: { publicRegions: 1, publicOverrides: 3 },
      });
      expect(reloaded.slice(1).map((entry) => entry.id)).toEqual(["old-0", "old-1"]);
      expect(buildRollbackOps(publicSnapshot, scope, reloaded[1].payload.publicOverrides)).toEqual([
        { op: "set_visibility", target, visibility: "hidden" },
      ]);
      expect(buildLayoutRollbackPlan(reloaded[2], { ...current, publicSnapshot }).public).toEqual([
        { op: "clear_override", target, leaf: "visibility" },
      ]);
    }
  });

  it("distinguishes inherited from untouched, merges split leaves, and skips withdrawn or unnegotiated choices", () => {
    const customized = presented([{ scope, region_id, entries: [{ id, slot }, { id, variant }] }]);
    const saved = captureLayoutHistoryPayload({ ...current, publicSnapshot: customized });
    const inherited = captureLayoutHistoryPayload({ ...current, publicSnapshot: presented() });
    expect(saved.publicOverrides).toEqual([{ region_id, entries: [{ id, slot, entry_variant: variant }] }]);
    expect(summarizeLayoutPayload(inherited)).toMatchObject({ publicRegions: 0, publicOverrides: 0, regionIds: [] });
    expect(fingerprintLayoutPayload(saved)).not.toBe(fingerprintLayoutPayload(inherited));
    expect(buildRollbackOps(presented(), scope, saved.publicOverrides)).toEqual([
      { op: "set_slot", target, slot }, { op: "set_entry_variant", target, variant },
    ]);
    expect(buildRollbackOps(customized, scope, inherited.publicOverrides)).toEqual([
      { op: "clear_override", target, leaf: "slot" }, { op: "clear_override", target, leaf: "entry_variant" },
    ]);
    expect(buildRollbackOps(customized, scope, saved.publicOverrides)).toEqual([]);
    expect(buildRollbackOps(customized, scope, [{ region_id, entries: [{ id, slot: null }] }])).toEqual([
      { op: "clear_override", target, leaf: "slot" },
    ]);
    expect(buildRollbackOps(makePublicSnapshot(), scope, saved.publicOverrides)).toEqual([]);
    customized.recommendation.entry_choices!.push({ ...target, scope, slots: [] });
    expect(buildRollbackOps(customized, scope, inherited.publicOverrides)).toEqual([
      { op: "clear_override", target, leaf: "entry_variant" },
    ]);
  });

  it("partitions reads, pending edits, retention and deletion by private Manager and persists only placement data", () => {
    let active = managerId;
    const storage = makeMemoryStorage();
    const store = createLayoutHistoryStore({ storage, managerId: () => active, maxEntries: 2 });
    const prompt = savedPromptPlacementID("prompt-a");
    function privatePayload(manager: string, visibility: UIPlacementVisibility): LayoutHistoryPayload {
      const entry = { id: prompt, visibility, text: "private draft", prompt: "private draft" };
      const override = {
        region_id: COMPOSER_SAVED_PROMPTS_REGION, entries: [entry, { ...entry, id: "private draft" }],
        order: [prompt, "private draft"], body: "private draft",
      };
      return { publicOverrides: [], privateSavedPrompts: { managerId: manager, override } };
    }
    const first = privatePayload(active, "more");
    store.recordEdit(scope, first, privatePayload(active, "hidden"));
    const firstId = store.getEntries(scope)[0].id;
    active = "other";
    expect(store.getEntries(scope)).toEqual([]);
    expect(store.hasActiveSession(scope)).toBe(false);
    expect(store.captureBeforeAction(scope, first, "before_restore")).toBe(false);
    expect(store.removeEntry(scope, firstId)).toBe(false);
    const second = privatePayload(active, "pinned");
    store.updatePending(scope, second);
    expect(store.recordEdit(scope, second, privatePayload(active, "more")).capturedBaseline).toBe(true);
    store.sealSession(scope);
    expect(store.getEntries(scope)).toHaveLength(2);
    expect(storage.getItem(`${LAYOUT_HISTORY_STORAGE_PREFIX}${scope}`)).not.toContain("private draft");
    store.clearScope(scope);
    active = managerId;
    const reloaded = createLayoutHistoryStore({ storage, managerId: () => active });
    expect(reloaded.getEntries(scope).map((entry) => entry.payload.privateSavedPrompts)).toEqual(
      ["hidden", "more"].map((visibility) => ({
        kind: "assistant_private", managerId,
        override: { region_id: COMPOSER_SAVED_PROMPTS_REGION, entries: [{ id: prompt, visibility }], order: [prompt] },
      })),
    );
    expect(createLayoutHistoryStore({ storage }).getEntries(scope)).toEqual([]);
    expect(fingerprintLayoutPayload({ publicOverrides: [], privateSavedPrompts: { managerId, override: null } }))
      .not.toBe(fingerprintLayoutPayload({ publicOverrides: [], privateSavedPrompts: { managerId: "other", override: null } }));
    store.dispose();
  });

  it("preserves private v1 records only for their Manager and never treats a missing public sheet as a reset", () => {
    const storage = makeMemoryStorage();
    const key = `${LAYOUT_HISTORY_STORAGE_PREFIX}${scope}`;
    const prompt = savedPromptPlacementID("prompt-a");
    const override = { region_id: COMPOSER_SAVED_PROMPTS_REGION, entries: [{ id: prompt, visibility: "hidden" }] };
    const legacy = {
      id: "old", scope, createdAt: 1, reason: "settled",
      payload: { publicOverrides: [], privateSavedPrompts: { managerId, override } },
    };
    storage.setItem(key, JSON.stringify({ version: 1, entries: [
      { ...legacy, id: "invalid", payload: { publicOverrides: 1 } },
      { ...legacy, id: "wrong-scope", scope: "compact" }, legacy,
    ] }));
    const store = createLayoutHistoryStore({ storage, managerId: () => managerId });
    expect(store.getEntries(scope).map((entry) => entry.id)).toEqual(["old"]);
    const privateSnapshot = makePrivateSnapshot();
    const privateOnly = captureLayoutHistoryPayload({ ...current, privateSnapshot, publicSnapshot: undefined });
    store.captureBeforeAction(scope, privateOnly, "before_restore");
    const [latest, previous] = createLayoutHistoryStore({ storage, managerId: () => managerId }).getEntries(scope);
    expect(latest.owner).toEqual({ kind: "assistant_private", managerId });
    const live = { ...current, publicSnapshot: makePublicSnapshot([{ region_id, scope, limit: 1 }]), privateSnapshot };
    expect(buildLayoutRollbackPlan(latest, live).public).toEqual([]);
    expect(buildLayoutRollbackPlan(previous, live).private).toEqual([{
      op: "set_visibility", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, id: prompt }, visibility: "hidden",
    }]);
    expect(createLayoutHistoryStore({ storage, managerId: () => "other" }).getEntries(scope)).toEqual([]);
  });

  it("plans only matching owners and selected sources, then retries only explicit failures", () => {
    const prompt = savedPromptPlacementID("prompt-a");
    const privateSnapshot = makePrivateSnapshot([{
      scope, region_id: COMPOSER_SAVED_PROMPTS_REGION, entries: [{ id: prompt, visibility: "pinned" }],
    }]);
    const publicSnapshot = makePublicSnapshot([{ scope, region_id, limit: 2 }]);
    const live = { ...current, publicSnapshot, privateSnapshot };
    const entry = { scope, payload: captureLayoutHistoryPayload({
      ...current, publicSnapshot: makePublicSnapshot(), privateSnapshot: makePrivateSnapshot(),
      sidebarPrefs: { order: [], shown: [], hidden: [] }, overviewPrefs: [],
    }) };
    const plan = buildLayoutRollbackPlan(entry, live);
    expect(plan.public).toEqual([{ op: "clear_override", target: { region_id }, leaf: "limit" }]);
    expect(plan.private).toEqual([{
      op: "clear_override", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, id: prompt }, leaf: "visibility",
    }]);
    expect(plan).toMatchObject({ scope, managerId, sidebar: [], overview: [] });
    const all = buildLayoutRollbackPlan(entry, { ...live, sources: ["public", "private", "sidebar", "overview"] });
    expect(all.sidebar).toEqual([{ op: "reset" }]);
    expect(all.overview).toEqual([{ op: "reset" }]);
    expect(retryFailedLayoutSources(all, { public: "succeeded", private: "failed", sidebar: "conflict" }))
      .toEqual({ ...plan, public: [] });
    expect(retryFailedLayoutSources(all, { sidebar: "failed" })).toEqual({ ...plan, public: [], private: [], sidebar: all.sidebar });
    expect(buildLayoutRollbackPlan(entry, { ...live, managerId: "other" }).private).toEqual([]);
    expect(buildLayoutRollbackPlan(entry, { ...live, privateSnapshot: publicSnapshot }).private).toEqual([]);
    expect(buildLayoutRollbackPlan(entry, { ...live, scope: uIPlacementScope("compact") }))
      .toMatchObject({ public: [], private: [], sidebar: [], overview: [] });
    expect(captureLayoutHistoryPayload({ ...live, managerId: "other" }).privateSavedPrompts).toBeUndefined();
    const changedOwner = makePrivateSnapshot(privateSnapshot.layout.overrides);
    changedOwner.layout.owner = { ...PRIVATE_OWNER, manager_id: uIPlacementManagerID("other") };
    expect(buildLayoutRollbackPlan(entry, { ...live, privateSnapshot: changedOwner }).private).toEqual([]);
    const navigation = buildLayoutRollbackPlan({ scope, payload: captureLayoutHistoryPayload(live) }, {
      ...live, sources: ["sidebar", "overview"], sidebarPrefs: { order: [], shown: [], hidden: [] }, overviewPrefs: [],
    });
    expect(navigation.sidebar).toEqual([{ op: "restore", value: sidebarPrefs }]);
    expect(navigation.overview).toEqual([{ op: "restore", value: overviewPrefs }]);
    expect(buildLayoutRollbackPlan(entry, { ...live, sources: ["overview"] }))
      .toMatchObject({ public: [], private: [], sidebar: [], overview: [{ op: "reset" }] });
  });

  it("snapshots the destination before a copy even during an edit session, without touching the source", () => {
    const destination = uIPlacementScope("ios:compact");
    const publicSnapshot = makePublicSnapshot([{ scope, region_id, limit: 3 }, { scope: destination, region_id, limit: 1 }]);
    const store = createLayoutHistoryStore({ storage: null });
    store.recordEdit(destination, makePayload(""));
    const copy = captureTargetBeforeCopy({ ...current, targetScope: destination, publicSnapshot });
    store.captureBeforeAction(copy.scope, copy.payload, "pre_edit");
    expect(store.getEntries(destination)[0]).toMatchObject({
      scope: destination, reason: "pre_edit", payload: { publicOverrides: [{ region_id, limit: 1 }] },
    });
    expect(store.getEntries(scope)).toEqual([]);
    expect(store.hasActiveSession(destination)).toBe(false);
    store.dispose();
  });

  it("restores only choices and bindings applicable on the destination host", () => {
    const targetScope = uIPlacementScope("ios:compact");
    const mobile = presented([{ region_id, scope: targetScope, entries: [{ id, variant }] }]);
    const files = uIPlacementID("core/conversation.files");
    mobile.recommendation.entry_choices = [{ ...target, scope: targetScope, variants: [variant] }];
    mobile.recommendation.baseline[0].entries![0].binding = { hosts: ["ios"] };
    mobile.effective = [{ scope: targetScope, region_id, entries: [{ id, binding: { hosts: ["ios"] } }] }];
    const copy = captureTargetBeforeCopy({ ...current, publicSnapshot: mobile, targetScope });
    mobile.layout.overrides = [{ scope: targetScope, region_id, entries: [{ id: files, visibility: "hidden" }] }];
    expect(buildLayoutRollbackPlan(copy, { ...current, publicSnapshot: mobile, scope: targetScope }).public)
      .toEqual([{ op: "set_entry_variant", target, variant }]);
    const otherOwner = { ...mobile.layout.owner, manager_id: uIPlacementManagerID("replacement") };
    mobile.layout = { ...mobile.layout, owner: otherOwner };
    expect(buildLayoutRollbackPlan(copy, { ...current, publicSnapshot: mobile, scope: targetScope }).public).toEqual([]);
  });

  it("undoes a reorder, visibility and region style without adopting or resetting another entry", () => {
    const files = uIPlacementID("core/conversation.files");
    const owner = { kind: "hub_public" as const, managerId };
    const undo = buildSingleEditUndo(scope, owner, [
      { target: { region_id }, leaf: "order", before: [id, files], after: [files, id] },
      { target, leaf: "visibility", before: "pinned", after: "hidden" },
      { target: { region_id }, leaf: "variant", before: null, after: uIPlacementVariantID("compact") },
    ]);
    expect(undo.operations).toEqual([
      { op: "move_before", target, before_id: files },
      { op: "set_visibility", target, visibility: "pinned" },
      { op: "clear_override", target: { region_id }, leaf: "variant" },
    ]);
    expect(buildSingleEditUndo(scope, owner, [
      { target: { region_id }, leaf: "order", before: null, after: [files, id] },
    ]).operations).toEqual([files, id].map((entryId) => ({
      op: "clear_override", target: { region_id, id: entryId }, leaf: "order",
    })));
  });

  it("inverts just one edit independently of the pending ten-minute baseline", () => {
    const store = createLayoutHistoryStore({ storage: null });
    store.recordEdit(scope, makePayload(""), makePayload("files"));
    store.recordEdit(scope, makePayload("files"), makePayload("tasks"));
    const owner = { kind: "hub_public" as const, managerId };
    const undo = buildSingleEditUndo(scope, owner, [
      { target, leaf: "slot", before: null, after: slot },
      { target, leaf: "entry_variant", before: variant, after: null },
      { target, leaf: "visibility", before: "more", after: "more" },
      { target: { region_id }, leaf: "limit", before: 0, after: 3 },
    ]);
    expect(undo).toEqual({ scope, owner, operations: [
      { op: "clear_override", target, leaf: "slot" }, { op: "set_entry_variant", target, variant },
      { op: "set_limit", target: { region_id }, limit: 0 },
    ] });
    expect(store.hasActiveSession(scope)).toBe(true);
    expect(store.getEntries(scope)).toHaveLength(1);
    expect(store.sealSession(scope)).toBe(true);
    expect(store.getEntries(scope)).toHaveLength(2);
    store.dispose();
  });
});

describe("interface-layout-history store & anti-churn coalescing", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("coalesces rapid consecutive edits within the 10-minute window into pre-edit baseline + single settled snapshot", () => {
    vi.useFakeTimers();
    let clock = 1_700_000_000_000;
    const storage = makeMemoryStorage();
    const store = createLayoutHistoryStore({ storage, now: () => clock });
    const scope = "web:regular";

    const s0 = makePayload("");
    const s1 = makePayload("tasks");
    const s2 = makePayload("files");
    const s3 = {
      publicOverrides: [
        {
          region_id: "core/conversation.header",
          entries: [
            { id: "core/conversation.tasks", visibility: "hidden" as const },
            { id: "core/conversation.files", visibility: "more" as const },
          ],
        },
      ],
    };

    // Edit 1 at t=0: captures pre-edit baseline s0 once.
    const r1 = store.recordEdit(scope, s0, s1);
    expect(r1.capturedBaseline).toBe(true);
    expect(store.getEntries(scope)).toHaveLength(1);
    expect(store.getEntries(scope)[0]?.reason).toBe("pre_edit");
    expect(store.getEntries(scope)[0]?.fingerprint).toBe(fingerprintLayoutPayload(s0));

    // Rapid edits 2 & 3 within 3 minutes: zero extra entries created!
    clock += 90_000;
    const r2 = store.recordEdit(scope, s1, s2);
    expect(r2.capturedBaseline).toBe(false);
    expect(store.getEntries(scope)).toHaveLength(1);

    clock += 90_000;
    const r3 = store.recordEdit(scope, s2, s3);
    expect(r3.capturedBaseline).toBe(false);
    expect(store.getEntries(scope)).toHaveLength(1);

    // Advance 9m59s -> still within 10m window, not sealed yet.
    clock += LAYOUT_HISTORY_COOLDOWN_MS - 1_000;
    vi.advanceTimersByTime(LAYOUT_HISTORY_COOLDOWN_MS - 1_000);
    expect(store.getEntries(scope)).toHaveLength(1);
    expect(store.hasActiveSession(scope)).toBe(true);

    // Advance final 1s -> 10m cooldown elapses and seals s3 as "settled".
    clock += 1_000;
    vi.advanceTimersByTime(1_000);
    expect(store.hasActiveSession(scope)).toBe(false);
    const entries = store.getEntries(scope);
    expect(entries).toHaveLength(2);
    expect(entries[0]?.reason).toBe("settled");
    expect(entries[0]?.fingerprint).toBe(fingerprintLayoutPayload(s3));
    expect(entries[1]?.reason).toBe("pre_edit");
    expect(entries[1]?.fingerprint).toBe(fingerprintLayoutPayload(s0));

    // Fresh edit after cooldown starting from s3: does NOT push a duplicate pre_edit of s3.
    clock += 5_000;
    const s4 = makePayload("share");
    const r4 = store.recordEdit(scope, s3, s4);
    expect(r4.capturedBaseline).toBe(false);
    expect(store.getEntries(scope)).toHaveLength(2);

    // Leaving page / switching scope seals s4 immediately.
    expect(store.sealSession(scope, s4, "settled")).toBe(true);
    expect(store.getEntries(scope)).toHaveLength(3);
    expect(store.getEntries(scope)[0]?.fingerprint).toBe(fingerprintLayoutPayload(s4));

    store.dispose();
  });

  it("deduplicates canonical content across object key order, entry order, and revert-to-baseline edits", () => {
    const a: LayoutHistoryPayload = {
      publicOverrides: [
        {
          region_id: "core/navigation.sidebar-header",
          entries: [{ id: "core/navigation.search-chats", visibility: "hidden" }],
        },
        {
          region_id: "core/conversation.header",
          limit: 4,
          entries: [
            { id: "core/conversation.tasks", visibility: "more" },
            { id: "core/conversation.files", visibility: "hidden" },
          ],
        },
      ],
      sidebarPrefs: { order: ["home", "inbox"], shown: ["kb", "machines"], hidden: ["routines"] },
    };
    const b: LayoutHistoryPayload = {
      publicOverrides: [
        {
          region_id: "core/conversation.header",
          entries: [
            { id: "core/conversation.files", visibility: "hidden" },
            { id: "core/conversation.tasks", visibility: "more" },
          ],
          limit: 4,
        },
        {
          region_id: "core/navigation.sidebar-header",
          entries: [{ id: "core/navigation.search-chats", visibility: "hidden" }],
        },
      ],
      sidebarPrefs: { order: ["home", "inbox"], shown: ["machines", "kb"], hidden: ["routines"] },
    };

    expect(fingerprintLayoutPayload(a)).toBe(fingerprintLayoutPayload(b));
    expect(canonicalizeLayoutPayload(a)).toEqual(canonicalizeLayoutPayload(b));

    // Editing away from baseline and reverting back before leaving produces zero duplicate entry.
    const storage = makeMemoryStorage();
    let clock = 1_700_000_000_000;
    const store = createLayoutHistoryStore({ storage, now: () => clock });
    store.recordEdit("web:regular", a, makePayload("tasks"));
    clock += 1_000;
    store.recordEdit("web:regular", makePayload("tasks"), b);
    expect(store.sealSession("web:regular", b, "settled")).toBe(false);
    expect(store.getEntries("web:regular")).toHaveLength(1);
    store.dispose();
  });

  it("enforces the 6-snapshot cap per scope and isolates scopes independently", () => {
    const storage = makeMemoryStorage();
    let clock = 1_700_000_000_000;
    const store = createLayoutHistoryStore({ storage, now: () => clock });

    for (let i = 1; i <= 8; i++) {
      clock += 1_000;
      store.captureBeforeAction("web:regular", makePayload(`item-${i}`), "before_restore");
    }

    const regularEntries = store.getEntries("web:regular");
    expect(regularEntries).toHaveLength(LAYOUT_HISTORY_MAX_ENTRIES);
    expect(regularEntries[0]?.fingerprint).toBe(fingerprintLayoutPayload(makePayload("item-8")));
    expect(regularEntries[5]?.fingerprint).toBe(fingerprintLayoutPayload(makePayload("item-3")));

    // Other scopes remain isolated.
    expect(store.getEntries("web:compact")).toHaveLength(0);
    expect(store.getEntries("global")).toHaveLength(0);
    store.captureBeforeAction("web:compact", makePayload("compact-only"), "before_restore");
    expect(store.getEntries("web:compact")).toHaveLength(1);
    expect(store.getEntries("web:regular")).toHaveLength(LAYOUT_HISTORY_MAX_ENTRIES);

    // Removing one entry and clearing one scope leaves other scopes untouched.
    const toRemove = regularEntries[1]!.id;
    expect(store.removeEntry("web:regular", toRemove)).toBe(true);
    expect(store.getEntries("web:regular")).toHaveLength(LAYOUT_HISTORY_MAX_ENTRIES - 1);
    store.clearScope("web:regular");
    expect(store.getEntries("web:regular")).toHaveLength(0);
    expect(store.getEntries("web:compact")).toHaveLength(1);

    store.dispose();
  });

  it("survives storage unavailability, quota errors, and corrupted localStorage payloads without crashing", () => {
    // 1. Null storage falls back cleanly to in-memory cache.
    const memStore = createLayoutHistoryStore({ storage: null, now: () => 1000 });
    expect(memStore.captureBeforeAction("web:regular", makePayload("tasks"), "before_restore")).toBe(true);
    expect(memStore.getEntries("web:regular")).toHaveLength(1);
    memStore.dispose();

    // 2. Completely blocked setItem falls back to in-memory without throwing.
    const blockedStore = createLayoutHistoryStore({
      storage: makeMemoryStorage({ blockSet: true }),
      now: () => 2000,
    });
    expect(() =>
      blockedStore.captureBeforeAction("web:regular", makePayload("tasks"), "before_restore"),
    ).not.toThrow();
    expect(blockedStore.getEntries("web:regular")).toHaveLength(1);
    blockedStore.dispose();

    // 3. Quota limit trims oldest entries cleanly to fit.
    const tinyStorage = makeMemoryStorage({ maxBytes: 420 });
    let clock = 3000;
    const quotaStore = createLayoutHistoryStore({ storage: tinyStorage, now: () => clock });
    quotaStore.captureBeforeAction("web:regular", makePayload("one"), "before_restore");
    clock += 1000;
    quotaStore.captureBeforeAction("web:regular", makePayload("two"), "before_restore");
    expect(quotaStore.getEntries("web:regular").length).toBeGreaterThanOrEqual(1);
    quotaStore.dispose();

    // 4. Corrupted JSON in localStorage parses safely as empty.
    const corruptStorage = makeMemoryStorage();
    corruptStorage.setItem(`${LAYOUT_HISTORY_STORAGE_PREFIX}web:regular`, "{not valid json");
    const corruptStore = createLayoutHistoryStore({ storage: corruptStorage });
    expect(corruptStore.getEntries("web:regular")).toEqual([]);
    corruptStore.dispose();
  });

  it("builds atomic rollback ops for public overrides, adoptions, clears, and assistant-private saved prompts", () => {
    const scope = uIPlacementScope("web:regular");
    const customizedPublic = makePublicSnapshot([
      {
        region_id: uIPlacementRegionID("core/conversation.header"),
        scope,
        entries: [{ id: uIPlacementID("core/conversation.tasks"), visibility: "hidden" }],
        order: [uIPlacementID("core/conversation.files"), uIPlacementID("core/conversation.tasks")],
        limit: 2,
        variant: uIPlacementVariantID("compact"),
      },
      {
        region_id: uIPlacementRegionID("core/navigation.sidebar-header"),
        scope,
        entries: [{ id: uIPlacementID("core/navigation.search-chats"), visibility: "hidden" }],
      },
    ]);

    // 1. Rollback from customized -> default emits clear_override ops for all leaves.
    const clearOps = buildRollbackOps(customizedPublic, scope, []);
    expect(clearOps).toEqual(
      expect.arrayContaining([
        {
          op: "clear_override",
          target: { region_id: "core/conversation.header", id: "core/conversation.tasks" },
          leaf: "visibility",
        },
        {
          op: "clear_override",
          target: { region_id: "core/conversation.header", id: "core/conversation.files" },
          leaf: "order",
        },
        {
          op: "clear_override",
          target: { region_id: "core/conversation.header", id: "core/conversation.tasks" },
          leaf: "order",
        },
        {
          op: "clear_override",
          target: { region_id: "core/conversation.header" },
          leaf: "limit",
        },
        {
          op: "clear_override",
          target: { region_id: "core/conversation.header" },
          leaf: "variant",
        },
        {
          op: "clear_override",
          target: { region_id: "core/navigation.sidebar-header", id: "core/navigation.search-chats" },
          leaf: "visibility",
        },
      ]),
    );

    // 2. Rollback from default -> customized (including an adoptable entry) emits adopt_recommendation + set_* + move_before.
    const defaultPublic = makePublicSnapshot([]);
    const restoreOps = buildRollbackOps(defaultPublic, scope, [
      {
        region_id: "core/conversation.header",
        entries: [
          { id: "core/conversation.tasks", visibility: "hidden" },
          { id: "core/conversation.share", visibility: "pinned" },
          { id: "core/conversation.retired-entry", visibility: "hidden" },
        ],
        order: ["core/conversation.files", "core/conversation.tasks"],
        limit: 2,
        variant: "compact",
      },
    ]);
    expect(restoreOps[0]).toEqual({
      op: "adopt_recommendation",
      revision: "rev-1",
      recommendation_digest: "digest-1",
      confirmed: [
        {
          target: { region_id: "core/conversation.header", id: "core/conversation.share" },
          leaf: "binding",
        },
      ],
    });
    expect(restoreOps).toEqual(
      expect.arrayContaining([
        {
          op: "set_visibility",
          target: { region_id: "core/conversation.header", id: "core/conversation.tasks" },
          visibility: "hidden",
        },
        {
          op: "set_visibility",
          target: { region_id: "core/conversation.header", id: "core/conversation.share" },
          visibility: "pinned",
        },
        {
          op: "move_before",
          target: { region_id: "core/conversation.header", id: "core/conversation.files" },
          before_id: "core/conversation.tasks",
        },
        {
          op: "set_limit",
          target: { region_id: "core/conversation.header" },
          limit: 2,
        },
        {
          op: "set_variant",
          target: { region_id: "core/conversation.header" },
          variant: "compact",
        },
      ]),
    );
    expect(
      restoreOps.some(
        (op) => "target" in op && op.target.id === "core/conversation.retired-entry",
      ),
    ).toBe(false);

    // 3. Private saved prompts rollback stays strictly scoped to COMPOSER_SAVED_PROMPTS_REGION.
    const p1 = savedPromptPlacementID("prompt-a");
    const defaultPrivate = makePrivateSnapshot([]);
    const privateOps = buildPrivateRollbackOps(defaultPrivate, scope, {
      region_id: COMPOSER_SAVED_PROMPTS_REGION,
      entries: [{ id: p1, visibility: "pinned" }],
    });
    expect(privateOps).toEqual([
      {
        op: "set_visibility",
        target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, id: p1 },
        visibility: "pinned",
      },
    ]);

    // 4. buildScopeResetPlan aggregates all customized public regions in one atomic batch & isolates private/sidebar/overview.
    const customizedPrivate = makePrivateSnapshot([
      {
        region_id: COMPOSER_SAVED_PROMPTS_REGION,
        scope,
        entries: [{ id: p1, visibility: "pinned" }],
      },
    ]);
    const plan = buildScopeResetPlan({
      regions: WORKBENCH_REGIONS,
      publicSnapshot: customizedPublic,
      canWritePublic: true,
      privateSnapshot: customizedPrivate,
      canWritePrivate: true,
      privateItemIds: [p1],
      scope,
      sidebarCustomized: true,
      overviewCustomized: true,
    });
    expect(plan.publicRegionCount).toBe(2);
    expect(plan.publicOverrideCount).toBe(6);
    expect(plan.privateOverrideCount).toBe(1);
    expect(plan.sidebarCustomized).toBe(true);
    expect(plan.overviewCustomized).toBe(true);
    expect(plan.hasAnyCustomized).toBe(true);

    // 5. Payload capture + summary report exact region & override counts.
    const captured = captureLayoutHistoryPayload({
      publicSnapshot: customizedPublic,
      privateSnapshot: customizedPrivate,
      scope,
      managerId: "m-owner",
      sidebarPrefs: { order: ["home"], shown: ["kb"], hidden: [] },
      overviewPrefs: [{ section: "computers", hidden: true }],
    });
    expect(summarizeLayoutPayload(captured)).toEqual({
      publicRegions: 2,
      publicOverrides: 5,
      hasPrivateOverrides: true,
      hasSidebarCustom: true,
      hasOverviewCustom: true,
      regionIds: ["core/conversation.header", "core/navigation.sidebar-header"],
    });
  });

  it("partitions persisted layout history per sign-in and clears it on sign-out or account switch", () => {
    localStorage.clear();
    clearFeedCache();

    // Signed out: reads return empty and writes do not persist to shared localStorage.
    expect(layoutHistoryStore.getEntries("web:regular")).toEqual([]);
    expect(
      layoutHistoryStore.captureBeforeAction("web:regular", makePayload("signed-out"), "before_restore"),
    ).toBe(false);
    expect(localStorage.length).toBe(0);

    // Account A signs in, starts an edit session, and captures snapshots under feedCacheScope/scopedKey.
    setPairedToken("token-account-a");
    const scopeA = feedCacheScope();
    expect(scopeA).not.toBeNull();
    const expectedKeyA = scopedKey(scopeA, `${LAYOUT_HISTORY_STORAGE_PREFIX}web:regular`);
    expect(expectedKeyA).not.toBeNull();

    expect(
      layoutHistoryStore.recordEdit("web:regular", makePayload("account-a-base"), makePayload("account-a-pending"))
        .capturedBaseline,
    ).toBe(true);
    expect(layoutHistoryStore.hasActiveSession("web:regular")).toBe(true);
    expect(layoutHistoryStore.getEntries("web:regular")).toHaveLength(1);
    expect(localStorage.getItem(expectedKeyA!)).not.toBeNull();

    // Account B signs in on the same browser: Account A's snapshots and pending session are fenced and cleared.
    setPairedToken("token-account-b");
    expect(layoutHistoryStore.hasActiveSession("web:regular")).toBe(false);
    expect(layoutHistoryStore.getEntries("web:regular")).toEqual([]);
    expect(localStorage.getItem(expectedKeyA!)).toBeNull();
    // Sealing after account switch must not leak Account A's pending state into Account B.
    expect(layoutHistoryStore.sealSession("web:regular")).toBe(false);
    expect(layoutHistoryStore.getEntries("web:regular")).toEqual([]);

    // Account B saves its own snapshot cleanly.
    expect(
      layoutHistoryStore.captureBeforeAction("web:regular", makePayload("account-b-only"), "before_restore"),
    ).toBe(true);
    const scopeB = feedCacheScope();
    const expectedKeyB = scopedKey(scopeB, `${LAYOUT_HISTORY_STORAGE_PREFIX}web:regular`);
    expect(layoutHistoryStore.getEntries("web:regular")).toHaveLength(1);
    expect(localStorage.getItem(expectedKeyB!)).not.toBeNull();

    // Sign-out calls clearFeedCache(): removes Account B's persisted layout history immediately.
    localStorage.removeItem("persona.token");
    clearFeedCache();
    expect(localStorage.getItem(expectedKeyB!)).toBeNull();
    expect(layoutHistoryStore.getEntries("web:regular")).toEqual([]);
  });
});
