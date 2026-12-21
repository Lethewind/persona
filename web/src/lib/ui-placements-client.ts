import { useSyncExternalStore } from "react";
import { ApiError, HubTimeoutError, READ_TIMEOUT_MS, api, credentialOwner, isNetworkFailure, subscribeCredentialOwner } from "./api";
import { whenFirstMessages } from "./first-screen-gate";
import { onDefaultManager, onManagerChoice, shownManager } from "./manager-choice";
import { currentRoster, managerOf, onRoster } from "./managers";
import { onAppSocket, onHubEvent, onUIPlacementMessage } from "./store";
import type { UIPlacementEdit } from "./ui-placements-edits";
import { privatePlacementOwner, publicPlacementOwner, publicPlacementSource } from "./ui-placements-legacy-compat";
import { webUIPlacementScope, type UIPlacementFormFactor } from "./ui-placements-projection";
import {
  uIPlacementManagerID, uIPlacementScope, type UIPlacementBucket, type UIPlacementLayout, type UIPlacementOp, type UIPlacementOwnerRef,
  type UIPlacementPatch, type UIPlacementPresetID, type UIPlacementProtectedUndo, type UIPlacementReceipt, type UIPlacementRecommendation,
  type UIPlacementRevision, type UIPlacementScope,
} from "./ui-placements-wire";

export type PublicPlacements = {
  layout: UIPlacementLayout;
  recommendation: UIPlacementRecommendation;
  effective?: UIPlacementBucket[];
  protected_undo?: UIPlacementProtectedUndo;
};
export type PrivatePlacements = PublicPlacements;

export type PublicPlacementReadOnlyReason = "not_ready" | "unsupported" | "owner_unavailable" | "owner_changed";
export type PrivatePlacementReadOnlyReason = PublicPlacementReadOnlyReason;
type ReadOnly = PublicPlacementReadOnlyReason;
type Conflict = "conflict" | "revision_conflict" | "recommendation_conflict" | "anchor_unavailable" | "outcome_unknown";

export type PublicPlacementPatchResult =
  | { status: "saved"; revision: UIPlacementRevision }
  | { status: "read_only"; reason: ReadOnly }
  | { status: "conflict"; reason: Conflict; latest?: PublicPlacements; refreshError?: unknown };
export type PrivatePlacementPatchResult = PublicPlacementPatchResult;

type Connection = {
  owner: UIPlacementOwnerRef;
  view: string;
  credential: string;
  generation: number;
  lifetime: AbortController;
  observation: number;
};

const PUBLIC_PATH = "/navigation/placements";

function ownerKey(owner: UIPlacementOwnerRef): string {
  return JSON.stringify([owner.kind, owner.hub_scope, owner.manager_id]);
}

function readOnlyFromError(error: unknown): ReadOnly | undefined {
  if (!(error instanceof ApiError)) return undefined;
  if (error.status === 503) return "owner_unavailable";
  if (error.status === 404) return error.code === "no_manager" ? "owner_unavailable" : "unsupported";
  return undefined;
}

function blocked(reason: ReadOnly): PublicPlacementPatchResult {
  return { status: "read_only", reason };
}

function patchConflict(error: unknown): Conflict | undefined {
  if (error instanceof ApiError) {
    switch (error.code) {
      case "revision_conflict":
      case "recommendation_conflict":
      case "anchor_unavailable":
        return error.code;
    }
    if (error.status === 409) return "conflict";
    if (error.status >= 500) return "outcome_unknown";
  }
  if (error instanceof HubTimeoutError || isNetworkFailure(error)) return "outcome_unknown";
}

function previewConflict(
  base: PublicPlacements, current: PublicPlacements, operations: readonly UIPlacementOp[], presetId?: UIPlacementPresetID,
): PublicPlacementPatchResult | undefined {
  if (presetId) {
    if (base.layout.revision !== current.layout.revision) {
      return { status: "conflict", reason: "revision_conflict" };
    }
    if (base.recommendation.digest !== current.recommendation.digest) {
      return { status: "conflict", reason: "recommendation_conflict" };
    }
  }
  for (const op of operations) {
    if (op.op !== "adopt_recommendation" && op.op !== "undo_grouped_adoption") continue;
    if (op.revision !== base.layout.revision || op.revision !== current.layout.revision) {
      return { status: "conflict", reason: "revision_conflict" };
    }
    if (op.op === "adopt_recommendation" && (op.recommendation_digest !== base.recommendation.digest || op.recommendation_digest !== current.recommendation.digest)) {
      return { status: "conflict", reason: "recommendation_conflict" };
    }
  }
}

interface PlacementStoreConfig {
  label: string;
  parseOwner: (value: unknown) => UIPlacementOwnerRef | undefined;
  pathFor: (owner: UIPlacementOwnerRef) => string;
  isContextCurrent?: (connection: Connection) => boolean;
}

function createPlacementStore(config: PlacementStoreConfig) {
  const cache = new Map<string, PublicPlacements>();
  const listeners = new Set<() => void>();
  let snapshot: PublicPlacements | undefined;
  let live: Connection | undefined;
  let pending: AbortController | undefined;
  let readOnly: ReadOnly | undefined = "not_ready";
  let observation = 0;

  const notify = () => { listeners.forEach((listener) => listener()); };

  function setReadOnly(reason: ReadOnly | undefined, silent = false) {
    if (readOnly === reason) return false;
    readOnly = reason;
    if (!silent) notify();
    return true;
  }

  function publish(next: PublicPlacements | undefined, forceNotify = false) {
    if (snapshot === next) {
      if (forceNotify) notify();
      return;
    }
    snapshot = next;
    notify();
  }

  function retire(reason: ReadOnly = "not_ready", silent = false) {
    pending?.abort();
    pending = undefined;
    live?.lifetime.abort();
    live = undefined;
    return setReadOnly(reason, silent);
  }

  function isCurrent(connection: Connection) {
    return connection.credential === credentialOwner()
      && live === connection
      && (config.isContextCurrent?.(connection) ?? true);
  }

  function boundLayout(layout: UIPlacementLayout | undefined, key: string) {
    const source = config.parseOwner(layout?.owner);
    return layout && source && ownerKey(source) === key && typeof layout.revision === "string" && layout.revision !== ""
      && Array.isArray(layout.baseline) && Array.isArray(layout.overrides);
  }

  async function read(connection: Connection, signal = connection.lifetime.signal) {
    const key = ownerKey(connection.owner);
    const current = () => !signal.aborted && isCurrent(connection);
    const started = ++observation;
    try {
      const answer = await api<PublicPlacements>(config.pathFor(connection.owner) + connection.view, {
        signal, priority: "low", skipManagerSelection: true, isAuthContextCurrent: current,
      });
      if (!current()) return;
      if (!boundLayout(answer.layout, key) || !Array.isArray(answer.recommendation?.baseline)
        || (connection.view && !Array.isArray(answer.effective))
        || typeof answer.recommendation.digest !== "string" || answer.recommendation.digest === "") {
        throw new Error(`Invalid ${config.label} UI placements response`);
      }
      if (started < connection.observation) return snapshot;
      const undo = answer.protected_undo;
      const next: PublicPlacements = {
        layout: answer.layout,
        recommendation: answer.recommendation,
        effective: connection.view ? answer.effective : undefined,
        ...(undo?.revision === answer.layout.revision
          ? {
              protected_undo: {
                revision: undo.revision,
                ...(Array.isArray(undo.scopes) ? { scopes: undo.scopes } : {}),
                ...(typeof undo.preset_id === "string" && undo.preset_id !== "" ? { preset_id: undo.preset_id } : {}),
              },
            }
          : {}),
      };
      connection.observation = started;
      const statusChanged = setReadOnly(undefined, true);
      cache.set(key + connection.view, next);
      publish(next, statusChanged);
      return next;
    } catch (error) {
      const reason = readOnlyFromError(error);
      if (current() && started >= connection.observation && reason) {
        connection.observation = started;
        setReadOnly(reason);
      }
      throw error;
    }
  }

  function refresh(connection: Connection) {
    pending?.abort();
    const controller = new AbortController();
    pending = controller;
    whenFirstMessages(() => {
      // The published same-owner cache or bundled layout remains usable on a failed background read.
      if (!controller.signal.aborted) void read(connection, controller.signal).catch(() => {});
    });
  }

  async function sendPatch(connection: Connection, patch: UIPlacementPatch): Promise<PublicPlacementPatchResult> {
    if (!isCurrent(connection)) return blocked("owner_changed");
    if (readOnly) return blocked(readOnly);
    try {
      const receipt = await api<UIPlacementReceipt>(config.pathFor(connection.owner) + connection.view, {
        method: "PATCH", json: patch, skipManagerSelection: true, signal: connection.lifetime.signal, timeout: READ_TIMEOUT_MS,
        isAuthContextCurrent: () => isCurrent(connection),
      });
      if (!isCurrent(connection)) return blocked("owner_changed");
      if (!boundLayout(receipt.layout, ownerKey(connection.owner)) || receipt.layout.revision === patch.revision) {
        return { status: "conflict", reason: "outcome_unknown" };
      }
      // Acknowledgements can arrive out of order. Only GET publishes the canonical state used by the editor.
      refresh(connection);
      return { status: "saved", revision: receipt.layout.revision };
    } catch (error) {
      if (!isCurrent(connection)) return blocked("owner_changed");
      const ro = readOnlyFromError(error);
      if (ro) {
        connection.observation = ++observation;
        setReadOnly(ro);
        return blocked(ro);
      }
      const reason = patchConflict(error);
      if (reason) return { status: "conflict", reason };
      throw error;
    }
  }

  async function patch({ base, formFactor, operations, scope, presetId }: {
    base: PublicPlacements | undefined;
    formFactor: UIPlacementFormFactor;
    operations: readonly UIPlacementEdit[];
    scope?: "global" | UIPlacementFormFactor | UIPlacementScope;
    presetId?: UIPlacementPresetID;
  }): Promise<PublicPlacementPatchResult> {
    if (presetId && operations.some((op) => op.op === "undo_grouped_adoption")) {
      throw new Error("preset_id must not be set on undo_grouped_adoption");
    }
    const connection = live;
    if (readOnly || !connection || !base || !snapshot) return blocked(readOnly ?? "not_ready");
    const baseOwner = config.parseOwner(base.layout.owner);
    if (!isCurrent(connection) || !baseOwner || ownerKey(baseOwner) !== ownerKey(connection.owner)) return blocked("owner_changed");
    if (Boolean(base.effective) !== Boolean(connection.view)) return blocked("owner_changed");

    const target = scope === undefined ? webUIPlacementScope(formFactor) : uIPlacementScope(scope);
    const scoped: UIPlacementOp[] = operations.map((edit) =>
      edit.op === "adopt_recommendation"
        ? {
            ...edit,
            confirmed: edit.confirmed.map((row) => ({ ...row, target: { ...row.target, scope: row.target.scope ?? target } })),
          }
        : edit.op === "undo_grouped_adoption"
          ? edit
          : { ...edit, target: { ...edit.target, scope: edit.target.scope ?? target } },
    );
    const req: UIPlacementPatch = {
      owner: connection.owner,
      revision: base.layout.revision,
      operations: scoped,
      ...(presetId ? { preset_id: presetId } : {}),
    };
    let result = previewConflict(base, snapshot, scoped, presetId) ?? await sendPatch(connection, req);
    for (let replays = 0; result.status === "conflict"; replays++) {
      let latest: PublicPlacements | undefined;
      try {
        latest = await read(connection);
      } catch (refreshError) {
        if (!isCurrent(connection)) return blocked("owner_changed");
        const ro = readOnlyFromError(refreshError);
        if (ro) return blocked(ro);
        return { ...result, refreshError };
      }
      if (!isCurrent(connection)) return blocked("owner_changed");
      if (readOnly || !latest) return blocked(readOnly ?? "not_ready");
      if (replays > 0 || Boolean(presetId) || result.reason === "outcome_unknown" || result.reason === "recommendation_conflict") {
        return { ...result, latest };
      }
      const { canReplayPlacementEdits } = await import("./ui-placements-edits");
      if (!isCurrent(connection)) return blocked("owner_changed");
      if (readOnly) return blocked(readOnly);
      if (!canReplayPlacementEdits(base, latest, scoped)) return { ...result, latest };
      result = await sendPatch(connection, { ...req, revision: latest.layout.revision });
    }
    return result;
  }

  function activate(owner: UIPlacementOwnerRef | undefined, readable: boolean, reason: ReadOnly, generation: number, view = "") {
    const statusChanged = retire(reason, true);
    if (owner && readable) {
      live = { owner, view, credential: credentialOwner(), generation, lifetime: new AbortController(), observation: 0 };
      refresh(live);
    }
    publish(owner && cache.get(ownerKey(owner) + view), statusChanged);
  }

  function invalidate(rawOwner: unknown) {
    const owner = config.parseOwner(rawOwner);
    if (live && owner && ownerKey(live.owner) === ownerKey(owner)) refresh(live);
  }

  function clearForCredential() {
    const statusChanged = retire("not_ready", true);
    cache.clear();
    publish(undefined, statusChanged);
  }

  return {
    get snapshot() { return snapshot; },
    get readOnly() { return readOnly; },
    get live() { return live; },
    listeners,
    cached: (owner: UIPlacementOwnerRef) => cache.get(ownerKey(owner)),
    activate,
    invalidate,
    refresh,
    retire,
    publish,
    clearForCredential,
    patch,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
  };
}

const publicStore = createPlacementStore({
  label: "public",
  parseOwner: publicPlacementOwner,
  pathFor: () => PUBLIC_PATH,
});

let hubConnected = false;
let hubScope: string | undefined;
let hubReadable = false;
let assistantGeneration = 0;
let lastManager = shownManager();

const privateStore = createPlacementStore({
  label: "private",
  parseOwner: privatePlacementOwner,
  pathFor: (owner) => `/managers/${encodeURIComponent(owner.manager_id)}/navigation/placements`,
  isContextCurrent: (connection) =>
    connection.generation === assistantGeneration && connection.owner.manager_id === shownManager(),
});

function privateSourceFor(managerId: string): { owner?: UIPlacementOwnerRef; readable: boolean; reason: ReadOnly } {
  if (!hubConnected) return { readable: false, reason: "not_ready" };
  if (!hubScope) return { readable: false, reason: "unsupported" };
  const owner: UIPlacementOwnerRef = {
    kind: "assistant_private",
    hub_scope: hubScope,
    manager_id: uIPlacementManagerID(managerId),
  };
  const m = managerOf(currentRoster(), managerId);
  let readable: boolean;
  if (m) {
    if (!m.online) readable = false;
    else if (typeof m.ui_placements_v1 === "boolean") readable = m.ui_placements_v1;
    else readable = hubReadable;
  } else {
    readable = hubReadable;
  }
  return { owner, readable, reason: readable ? "not_ready" : "owner_unavailable" };
}

function syncPrivateConnection(forceRefresh = false) {
  const manager = shownManager();
  if (manager !== lastManager) {
    assistantGeneration++;
    lastManager = manager;
  }
  const { owner, readable, reason } = privateSourceFor(manager);
  if (privateStore.listeners.size === 0) {
    const statusChanged = privateStore.retire(reason, true);
    privateStore.publish(owner ? privateStore.cached(owner) : undefined, statusChanged);
    return;
  }
  const current = privateStore.live;
  if (
    owner && readable && current
    && ownerKey(current.owner) === ownerKey(owner)
    && current.credential === credentialOwner()
    && current.generation === assistantGeneration
  ) {
    if (forceRefresh) privateStore.refresh(current);
    return;
  }
  privateStore.activate(owner, readable, reason, assistantGeneration);
}

onUIPlacementMessage((message) => {
  if (message.type === "hello") {
    const { owner, readable, view } = publicPlacementSource(message);
    publicStore.activate(owner, readable, readable ? "not_ready" : owner ? "owner_unavailable" : "unsupported", 0, view);
    hubConnected = true;
    hubScope = owner?.hub_scope;
    hubReadable = readable;
    syncPrivateConnection(true);
    return;
  }
  publicStore.invalidate(message.owner);
  privateStore.invalidate(message.owner);
});

onHubEvent("assistant_saved_prompts", () => {
  if (privateStore.listeners.size === 0) return;
  const current = privateStore.live;
  if (current && current.owner.manager_id === shownManager()) {
    privateStore.refresh(current);
  }
});

onManagerChoice(() => syncPrivateConnection(false));
onDefaultManager(() => syncPrivateConnection(false));
onRoster(() => syncPrivateConnection(false));

onAppSocket((connected) => {
  if (!connected) {
    hubConnected = false;
    hubScope = undefined;
    hubReadable = false;
    publicStore.retire();
    privateStore.retire();
  }
});

if (typeof window !== "undefined") subscribeCredentialOwner(() => {
  assistantGeneration++;
  hubConnected = false;
  hubScope = undefined;
  hubReadable = false;
  publicStore.clearForCredential();
  privateStore.clearForCredential();
});

export function publicPlacementsSnapshot() {
  return publicStore.snapshot;
}

export function publicPlacementsReadOnly(): PublicPlacementReadOnlyReason | undefined {
  return publicStore.readOnly;
}

export function subscribePublicUIPlacements(listener: () => void): () => void {
  return publicStore.subscribe(listener);
}

/** Submit the batch against the snapshot the editor used. A write acknowledgement identifies its commit. The
 * shared snapshot follows a canonical GET, independently of when that acknowledgement arrived. */
export function patchPublicUIPlacements(options: {
  base: PublicPlacements | undefined;
  formFactor: UIPlacementFormFactor;
  operations: readonly UIPlacementEdit[];
  scope?: "global" | UIPlacementFormFactor | UIPlacementScope;
  presetId?: UIPlacementPresetID;
}): Promise<PublicPlacementPatchResult> {
  return publicStore.patch(options);
}

export function usePublicUIPlacements() {
  return useSyncExternalStore(publicStore.subscribe, publicPlacementsSnapshot, publicPlacementsSnapshot);
}

export function usePublicUIPlacementsReadOnly() {
  return useSyncExternalStore(publicStore.subscribe, publicPlacementsReadOnly, publicPlacementsReadOnly);
}

export function privatePlacementsSnapshot() {
  return privateStore.snapshot;
}

export function privatePlacementsReadOnly(): PrivatePlacementReadOnlyReason | undefined {
  return privateStore.readOnly;
}

/** Monotonic generation of the active assistant selection / sign-in context for private placements. */
export function privatePlacementsGeneration(): number {
  return assistantGeneration;
}

/** Subscribe to the active assistant's private placements; activates background reads while subscribed. */
export function subscribePrivateUIPlacements(listener: () => void): () => void {
  const wasEmpty = privateStore.listeners.size === 0;
  const unsubscribe = privateStore.subscribe(listener);
  if (wasEmpty) syncPrivateConnection(false);
  return () => {
    unsubscribe();
    if (privateStore.listeners.size === 0) {
      privateStore.retire(privateStore.readOnly ?? "not_ready", true);
    }
  };
}

/** Atomically patch the currently active assistant's private placements without ever touching the public layout. */
export function patchPrivateUIPlacements(options: {
  base: PrivatePlacements | undefined;
  formFactor: UIPlacementFormFactor;
  operations: readonly UIPlacementEdit[];
  scope?: "global" | UIPlacementFormFactor | UIPlacementScope;
}): Promise<PrivatePlacementPatchResult> {
  return privateStore.patch(options);
}

export function usePrivateUIPlacements() {
  return useSyncExternalStore(subscribePrivateUIPlacements, privatePlacementsSnapshot, privatePlacementsSnapshot);
}

export function usePrivateUIPlacementsReadOnly() {
  return useSyncExternalStore(subscribePrivateUIPlacements, privatePlacementsReadOnly, privatePlacementsReadOnly);
}

export function usePrivateUIPlacementsGeneration() {
  return useSyncExternalStore(subscribePrivateUIPlacements, privatePlacementsGeneration, privatePlacementsGeneration);
}
