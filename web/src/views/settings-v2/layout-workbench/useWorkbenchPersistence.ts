import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../../i18n";
import { getOverviewPrefs } from "../../../lib/overview-cards";
import { getSidebarPrefs } from "../../../lib/sidebar-pages";
import {
  patchPrivateUIPlacements,
  patchPublicUIPlacements,
  type PrivatePlacementPatchResult,
  type PublicPlacementPatchResult,
  type PublicPlacements,
} from "../../../lib/ui-placements-client";
import {
  buildUndoGroupedAdoptionEdit,
  type UIPlacementEdit,
} from "../../../lib/ui-placements-edits";
import { effectiveUIPlacements } from "../../../lib/ui-placements-effective";
import { scopeLayers, type UIPlacementFormFactor } from "../../../lib/ui-placements-projection";
import {
  uIPlacementEntryVariantID,
  uIPlacementID,
  uIPlacementRegionID,
  uIPlacementScope,
  uIPlacementSlotID,
  uIPlacementVariantID,
  type UIPlacementID,
  type UIPlacementPresetID,
  type UIPlacementScope,
} from "../../../lib/ui-placements-wire";
import { toast } from "../../../ui/atoms";
import { clearLegacyDisplayPrefs } from "../../display-placement-edits";
import {
  buildSingleEditUndo,
  captureLayoutHistoryPayload,
  extractScopeOverrides,
  fingerprintLayoutPayload,
  layoutHistoryStore,
  type LayoutHistoryOwner,
  type LayoutHistoryPayload,
  type LayoutLeafChange,
} from "../interface-layout-history";
import { applyOptimisticPlacementEdits } from "../interface-layout-model";
import type { UndoToastItem } from "./UndoToast";
import type { PendingPublicPreview, WorkbenchLayout } from "./useWorkbenchLayout";
import { scopeLabelFor } from "./useWorkbenchNavigation";

export interface PendingSingleEditUndo extends UndoToastItem {
  owner: LayoutHistoryOwner;
  changes?: readonly LayoutLeafChange[];
  localUndo?: () => void;
}

function ownerOfSnapshot(snapshot: PublicPlacements): LayoutHistoryOwner {
  if (snapshot.layout.owner.kind === "assistant_private") {
    return { kind: "assistant_private", managerId: snapshot.layout.owner.manager_id };
  }
  return { kind: "hub_public", managerId: snapshot.layout.owner.manager_id };
}

/**
 * Derive exact per-leaf before/after deltas for a PATCH batch against `snapshot` at `scope`
 * so `buildSingleEditUndo` reverts ONLY the leaves touched by this single edit.
 */
export function extractLeafChangesFromOps(
  snapshot: PublicPlacements,
  scope: UIPlacementScope,
  operations: readonly UIPlacementEdit[],
): LayoutLeafChange[] {
  const prevOverrides = extractScopeOverrides(snapshot.layout.overrides, scope);
  const prevByRegion = new Map(prevOverrides.map((region) => [region.region_id, region]));
  const projectedByRegion = new Map(
    effectiveUIPlacements(snapshot, scope).map((bucket) => [bucket.region_id as string, bucket]),
  );

  const leafMap = new Map<string, LayoutLeafChange>();
  const orderBeforeByRegion = new Map<string, readonly UIPlacementID[] | null>();
  const orderCurrentByRegion = new Map<string, UIPlacementID[]>();
  const adoptedByRegion = new Map<string, UIPlacementID[]>();

  const ensureOrderTrack = (regionId: string) => {
    if (orderCurrentByRegion.has(regionId)) return;
    const prevRegion = prevByRegion.get(regionId);
    const prevExplicitOrder = prevRegion?.order?.length ? prevRegion.order.map(uIPlacementID) : null;
    orderBeforeByRegion.set(regionId, prevExplicitOrder);
    if (prevExplicitOrder) {
      orderCurrentByRegion.set(regionId, [...prevExplicitOrder]);
    } else {
      const liveIds = (projectedByRegion.get(regionId)?.entries ?? [])
        .filter((entry) => entry.binding && entry.visibility)
        .map((entry) => entry.id);
      const adopted = adoptedByRegion.get(regionId) ?? [];
      const merged = [...liveIds];
      for (const id of adopted) {
        if (!merged.includes(id)) merged.push(id);
      }
      orderCurrentByRegion.set(regionId, merged);
    }
  };

  for (const op of operations) {
    if (op.op === "undo_grouped_adoption") continue;
    if (op.op === "adopt_recommendation") {
      for (const conf of op.confirmed) {
        if (conf.leaf !== "binding" || !conf.target.id) continue;
        const list = adoptedByRegion.get(conf.target.region_id) ?? [];
        if (!list.includes(conf.target.id)) list.push(conf.target.id);
        adoptedByRegion.set(conf.target.region_id, list);
      }
      continue;
    }

    const regionId = op.target.region_id;
    const prevRegion = prevByRegion.get(regionId);

    if (op.op === "set_visibility" && op.target.id) {
      const key = `${regionId}:${op.target.id}:visibility`;
      const prevEntry = prevRegion?.entries?.find((e) => e.id === op.target.id);
      const existing = leafMap.get(key);
      const before = existing && existing.leaf === "visibility" ? existing.before : (prevEntry?.visibility ?? null);
      leafMap.set(key, {
        target: { region_id: regionId, id: op.target.id },
        leaf: "visibility",
        before,
        after: op.visibility,
      });
    } else if (op.op === "set_slot" && op.target.id) {
      const key = `${regionId}:${op.target.id}:slot`;
      const prevEntry = prevRegion?.entries?.find((e) => e.id === op.target.id);
      const existing = leafMap.get(key);
      const before =
        existing && existing.leaf === "slot"
          ? existing.before
          : prevEntry?.slot
            ? uIPlacementSlotID(prevEntry.slot)
            : null;
      leafMap.set(key, {
        target: { region_id: regionId, id: op.target.id },
        leaf: "slot",
        before,
        after: op.slot,
      });
    } else if (op.op === "set_entry_variant" && op.target.id) {
      const key = `${regionId}:${op.target.id}:entry_variant`;
      const prevEntry = prevRegion?.entries?.find((e) => e.id === op.target.id);
      const existing = leafMap.get(key);
      const before =
        existing && existing.leaf === "entry_variant"
          ? existing.before
          : prevEntry?.entry_variant
            ? uIPlacementEntryVariantID(prevEntry.entry_variant)
            : null;
      leafMap.set(key, {
        target: { region_id: regionId, id: op.target.id },
        leaf: "entry_variant",
        before,
        after: op.variant,
      });
    } else if (op.op === "set_limit") {
      const key = `${regionId}::limit`;
      const existing = leafMap.get(key);
      const before = existing && existing.leaf === "limit" ? existing.before : (prevRegion?.limit ?? null);
      leafMap.set(key, {
        target: { region_id: regionId },
        leaf: "limit",
        before,
        after: op.limit,
      });
    } else if (op.op === "set_variant") {
      const key = `${regionId}::variant`;
      const existing = leafMap.get(key);
      const before =
        existing && existing.leaf === "variant"
          ? existing.before
          : prevRegion?.variant
            ? uIPlacementVariantID(prevRegion.variant)
            : null;
      leafMap.set(key, {
        target: { region_id: regionId },
        leaf: "variant",
        before,
        after: op.variant,
      });
    } else if (op.op === "set_indent") {
      const key = `${regionId}::indent`;
      const existing = leafMap.get(key);
      const before = existing && existing.leaf === "indent" ? existing.before : (prevRegion?.indent ? { ...prevRegion.indent } : null);
      const prevAfter = existing && existing.leaf === "indent" ? existing.after : prevRegion?.indent;
      leafMap.set(key, {
        target: { region_id: regionId },
        leaf: "indent",
        before,
        after: { ...prevAfter, ...op.indent },
      });
    } else if (op.op === "move_before" && op.target.id) {
      ensureOrderTrack(regionId);
      const order = orderCurrentByRegion.get(regionId)!;
      if (!order.includes(op.target.id)) order.push(op.target.id);
      if (!order.includes(op.before_id)) order.push(op.before_id);
      const fromIdx = order.indexOf(op.target.id);
      if (fromIdx >= 0) order.splice(fromIdx, 1);
      const beforeIdx = order.indexOf(op.before_id);
      if (beforeIdx >= 0) order.splice(beforeIdx, 0, op.target.id);
      else order.push(op.target.id);
    } else if (op.op === "clear_override") {
      if (op.leaf === "limit") {
        const key = `${regionId}::limit`;
        const existing = leafMap.get(key);
        const before = existing && existing.leaf === "limit" ? existing.before : (prevRegion?.limit ?? null);
        leafMap.set(key, { target: { region_id: regionId }, leaf: "limit", before, after: null });
      } else if (op.leaf === "variant") {
        const key = `${regionId}::variant`;
        const existing = leafMap.get(key);
        const before =
          existing && existing.leaf === "variant"
            ? existing.before
            : prevRegion?.variant
              ? uIPlacementVariantID(prevRegion.variant)
              : null;
        leafMap.set(key, { target: { region_id: regionId }, leaf: "variant", before, after: null });
      } else if (op.leaf === "indent") {
        const key = `${regionId}::indent`;
        const existing = leafMap.get(key);
        const before = existing && existing.leaf === "indent" ? existing.before : (prevRegion?.indent ? { ...prevRegion.indent } : null);
        leafMap.set(key, { target: { region_id: regionId }, leaf: "indent", before, after: null });
      } else if (op.leaf === "order" && op.target.id) {
        ensureOrderTrack(regionId);
        const order = orderCurrentByRegion.get(regionId)!;
        const idx = order.indexOf(op.target.id);
        if (idx >= 0) order.splice(idx, 1);
      } else if (op.target.id) {
        const prevEntry = prevRegion?.entries?.find((e) => e.id === op.target.id);
        if (op.leaf === "visibility") {
          const key = `${regionId}:${op.target.id}:visibility`;
          const existing = leafMap.get(key);
          const before = existing && existing.leaf === "visibility" ? existing.before : (prevEntry?.visibility ?? null);
          leafMap.set(key, { target: { region_id: regionId, id: op.target.id }, leaf: "visibility", before, after: null });
        } else if (op.leaf === "slot") {
          const key = `${regionId}:${op.target.id}:slot`;
          const existing = leafMap.get(key);
          const before =
            existing && existing.leaf === "slot"
              ? existing.before
              : prevEntry?.slot
                ? uIPlacementSlotID(prevEntry.slot)
                : null;
          leafMap.set(key, { target: { region_id: regionId, id: op.target.id }, leaf: "slot", before, after: null });
        } else if (op.leaf === "entry_variant") {
          const key = `${regionId}:${op.target.id}:entry_variant`;
          const existing = leafMap.get(key);
          const before =
            existing && existing.leaf === "entry_variant"
              ? existing.before
              : prevEntry?.entry_variant
                ? uIPlacementEntryVariantID(prevEntry.entry_variant)
                : null;
          leafMap.set(key, { target: { region_id: regionId, id: op.target.id }, leaf: "entry_variant", before, after: null });
        }
      }
    }
  }

  const changes: LayoutLeafChange[] = [...leafMap.values()];
  for (const [rawRegionId, afterOrder] of orderCurrentByRegion) {
    const beforeOrder = orderBeforeByRegion.get(rawRegionId) ?? null;
    changes.push({
      target: { region_id: uIPlacementRegionID(rawRegionId) },
      leaf: "order",
      before: beforeOrder,
      after: afterOrder.length ? afterOrder : null,
    });
  }
  return changes;
}

export function useWorkbenchPersistence(
  {
    snapshot, privateSnapshot, sidebarPrefs, overviewPrefs, shownManagerId, assistantName,
    effectiveScope, formFactor, explicitPatchScope, readOnlyReason, privateReadOnlyReason,
  }: WorkbenchLayout,
  onPendingPreview?: (preview: PendingPublicPreview | null) => void,
) {
  const [saving, setSaving] = useState(false);
  const [conflictNotice, setConflictNotice] = useState<string | null>(null);
  const [privateSaving, setPrivateSaving] = useState(false);
  const [privateConflictNotice, setPrivateConflictNotice] = useState<string | null>(null);
  const [pendingUndo, setPendingUndo] = useState<PendingSingleEditUndo | null>(null);
  const [undoing, setUndoing] = useState(false);
  const [protectedUndoing, setProtectedUndoing] = useState(false);
  const undoSeqRef = useRef(0);

  useEffect(() => {
    setPrivateConflictNotice(null);
    setPendingUndo(null);
  }, [shownManagerId]);

  // Local Layout History snapshot, fingerprint, and anti-churn session lifecycle (per scope).
  const currentPayload = useMemo(
    () =>
      captureLayoutHistoryPayload({
        publicSnapshot: snapshot,
        privateSnapshot,
        scope: effectiveScope,
        managerId: shownManagerId,
        sidebarPrefs,
        overviewPrefs,
      }),
    [effectiveScope, overviewPrefs, privateSnapshot, shownManagerId, sidebarPrefs, snapshot],
  );
  const currentPayloadFingerprint = useMemo(
    () => fingerprintLayoutPayload(currentPayload),
    [currentPayload],
  );
  const historyEntries = useSyncExternalStore(
    layoutHistoryStore.subscribe,
    () => layoutHistoryStore.getEntries(effectiveScope),
    () => layoutHistoryStore.getEntries(effectiveScope),
  );
  const latestSessionRef = useRef<{ scope: string; payload: LayoutHistoryPayload }>({
    scope: effectiveScope,
    payload: currentPayload,
  });

  useEffect(() => {
    const prev = latestSessionRef.current;
    if (prev.scope !== effectiveScope) {
      layoutHistoryStore.sealSession(prev.scope, prev.payload, "settled");
    }
    latestSessionRef.current = { scope: effectiveScope, payload: currentPayload };
    if (layoutHistoryStore.hasActiveSession(effectiveScope)) {
      layoutHistoryStore.updatePending(effectiveScope, currentPayload);
    }
  }, [currentPayload, currentPayloadFingerprint, effectiveScope]);

  useEffect(() => {
    const sealCurrent = () => {
      const cur = latestSessionRef.current;
      layoutHistoryStore.sealSession(cur.scope, cur.payload, "settled");
    };
    window.addEventListener("pagehide", sealCurrent);
    return () => {
      window.removeEventListener("pagehide", sealCurrent);
      sealCurrent();
    };
  }, []);

  const dismissUndo = useCallback(() => setPendingUndo(null), []);

  const applyLocalEdit = useCallback(
    (edit: () => void, undoMeta?: { label?: string; undo?: () => void }) => {
      const preEditPayload = latestSessionRef.current.payload;
      edit();
      const postPayload = captureLayoutHistoryPayload({
        publicSnapshot: snapshot,
        privateSnapshot,
        scope: effectiveScope,
        managerId: shownManagerId,
        sidebarPrefs: getSidebarPrefs(),
        overviewPrefs: getOverviewPrefs(),
      });
      layoutHistoryStore.recordEdit(effectiveScope, preEditPayload, postPayload);
      if (undoMeta?.undo) {
        undoSeqRef.current += 1;
        setPendingUndo({
          id: `undo-local-${undoSeqRef.current}`,
          label: undoMeta.label ?? t("settings-ui-layout.undo_saved_generic"),
          scope: effectiveScope,
          owner: { kind: "hub_public", managerId: snapshot?.layout.owner.manager_id },
          localUndo: undoMeta.undo,
        });
      }
    },
    [effectiveScope, privateSnapshot, shownManagerId, snapshot],
  );

  // Submit real atomic PATCH operations via ui-placements-client.ts (never fakes a write).
  const runPlacementPatch = useCallback(
    async (
      operations: readonly UIPlacementEdit[],
      opts?: {
        scope?: "global" | UIPlacementFormFactor | UIPlacementScope;
        presetId?: UIPlacementPresetID;
        successToast?: string;
        skipHistory?: boolean;
        skipUndo?: boolean;
        skipOptimistic?: boolean;
        undoLabel?: string;
      },
    ): Promise<PublicPlacementPatchResult | null> => {
      if (!operations.length) return null;
      if (!snapshot || readOnlyReason) {
        toast(
          t(
            readOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
          ),
          "info",
        );
        return null;
      }
      const preEditPayload = latestSessionRef.current.payload;
      const targetScope = uIPlacementScope(opts?.scope !== undefined ? opts.scope : effectiveScope);
      const preTargetPayload =
        targetScope === effectiveScope
          ? preEditPayload
          : captureLayoutHistoryPayload({
              publicSnapshot: snapshot,
              privateSnapshot,
              scope: targetScope,
              managerId: shownManagerId,
              sidebarPrefs,
              overviewPrefs,
            });
      const leafChanges = !opts?.skipUndo
        ? extractLeafChangesFromOps(snapshot, targetScope, operations)
        : [];
      const patchOwner = ownerOfSnapshot(snapshot);

      if (onPendingPreview && !opts?.skipOptimistic && scopeLayers(effectiveScope).includes(targetScope)) {
        onPendingPreview({
          baseSnapshot: snapshot,
          scope: effectiveScope,
          snapshot: applyOptimisticPlacementEdits(snapshot, targetScope, operations, effectiveScope),
        });
      }
      setSaving(true);
      setConflictNotice(null);
      try {
        const result = await patchPublicUIPlacements({
          base: snapshot,
          formFactor,
          scope: opts?.scope !== undefined ? opts.scope : explicitPatchScope,
          presetId: opts?.presetId,
          operations,
        });
        if (result.status === "saved") {
          clearLegacyDisplayPrefs(operations);
          if (!opts?.skipHistory) {
            layoutHistoryStore.recordEdit(targetScope, preTargetPayload);
          }
          if (!opts?.skipUndo && leafChanges.length > 0) {
            const candidate = buildSingleEditUndo(targetScope, patchOwner, leafChanges);
            if (candidate.operations.length > 0) {
              undoSeqRef.current += 1;
              setPendingUndo({
                id: `undo-pub-${undoSeqRef.current}`,
                label: opts?.undoLabel ?? t("settings-ui-layout.undo_saved_generic"),
                scope: targetScope,
                showScopeBadge: targetScope !== effectiveScope,
                owner: patchOwner,
                changes: leafChanges,
              });
            }
          }
          if (opts?.successToast) toast(opts.successToast, "ok");
        } else if (result.status === "conflict") {
          onPendingPreview?.(null);
          const msg = t(
            result.reason === "outcome_unknown"
              ? "settings-ui-layout.save_failed_reverted"
              : "settings-ui-layout.conflict_refreshed",
          );
          setConflictNotice(msg);
          toast(msg, result.reason === "outcome_unknown" ? "error" : "info");
        } else if (result.status === "read_only") {
          onPendingPreview?.(null);
          toast(
            t(
              result.reason === "owner_unavailable"
                ? "settings-ui-layout.readonly_offline_short"
                : "settings-ui-layout.readonly_unsupported_short",
            ),
            "info",
          );
        }
        return result;
      } catch {
        onPendingPreview?.(null);
        const msg = t("settings-ui-layout.save_failed_reverted");
        setConflictNotice(msg);
        toast(msg, "error");
        return null;
      } finally {
        setSaving(false);
      }
    },
    [
      effectiveScope,
      explicitPatchScope,
      formFactor,
      onPendingPreview,
      overviewPrefs,
      privateSnapshot,
      readOnlyReason,
      shownManagerId,
      sidebarPrefs,
      snapshot,
    ],
  );

  // Submit real atomic PATCH operations for the active assistant's private placements (isolated from public layout).
  const runPrivatePlacementPatch = useCallback(
    async (
      operations: readonly UIPlacementEdit[],
      opts?: { successToast?: string; skipHistory?: boolean; skipUndo?: boolean; undoLabel?: string },
    ): Promise<PrivatePlacementPatchResult | null> => {
      if (!operations.length) return null;
      if (!privateSnapshot || privateReadOnlyReason || privateSnapshot.layout.owner.manager_id !== shownManagerId) {
        toast(
          t(
            privateReadOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.private_readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
            { assistant: assistantName },
          ),
          "info",
        );
        return null;
      }
      const preEditPayload = latestSessionRef.current.payload;
      const leafChanges = !opts?.skipUndo
        ? extractLeafChangesFromOps(privateSnapshot, effectiveScope, operations)
        : [];
      const patchOwner = ownerOfSnapshot(privateSnapshot);

      setPrivateSaving(true);
      setPrivateConflictNotice(null);
      try {
        const result = await patchPrivateUIPlacements({
          base: privateSnapshot,
          formFactor,
          scope: explicitPatchScope,
          operations,
        });
        if (result.status === "saved") {
          if (!opts?.skipHistory) {
            layoutHistoryStore.recordEdit(effectiveScope, preEditPayload);
          }
          if (!opts?.skipUndo && leafChanges.length > 0) {
            const candidate = buildSingleEditUndo(effectiveScope, patchOwner, leafChanges);
            if (candidate.operations.length > 0) {
              undoSeqRef.current += 1;
              setPendingUndo({
                id: `undo-priv-${undoSeqRef.current}`,
                label: opts?.undoLabel ?? t("settings-ui-layout.undo_saved_generic"),
                scope: effectiveScope,
                owner: patchOwner,
                changes: leafChanges,
              });
            }
          }
          if (opts?.successToast) toast(opts.successToast, "ok");
        } else if (result.status === "conflict") {
          const msg = t("settings-ui-layout.private_conflict_refreshed", { assistant: assistantName });
          setPrivateConflictNotice(msg);
          toast(msg, "info");
        } else if (result.status === "read_only") {
          toast(
            t(
              result.reason === "owner_unavailable"
                ? "settings-ui-layout.private_readonly_offline_short"
                : "settings-ui-layout.readonly_unsupported_short",
              { assistant: assistantName },
            ),
            "info",
          );
        }
        return result;
      } finally {
        setPrivateSaving(false);
      }
    },
    [assistantName, effectiveScope, explicitPatchScope, formFactor, privateReadOnlyReason, privateSnapshot, shownManagerId],
  );

  const executeSingleEditUndo = useCallback(async () => {
    if (!pendingUndo || undoing) return;
    if (pendingUndo.localUndo) {
      setUndoing(true);
      try {
        pendingUndo.localUndo();
        setPendingUndo(null);
        toast(t("settings-ui-layout.undo_done"), "ok");
      } finally {
        setUndoing(false);
      }
      return;
    }
    if (!pendingUndo.changes?.length) {
      setPendingUndo(null);
      return;
    }
    const plan = buildSingleEditUndo(pendingUndo.scope, pendingUndo.owner, pendingUndo.changes);
    if (!plan.operations.length) {
      setPendingUndo(null);
      return;
    }
    setUndoing(true);
    try {
      const result =
        plan.owner.kind === "assistant_private"
          ? await runPrivatePlacementPatch(plan.operations, {
              skipUndo: true,
              successToast: t("settings-ui-layout.undo_done"),
            })
          : await runPlacementPatch(plan.operations, {
              scope: plan.scope,
              skipUndo: true,
              successToast: t("settings-ui-layout.undo_done"),
            });
      if (result?.status === "saved") {
        setPendingUndo(null);
      }
    } finally {
      setUndoing(false);
    }
  }, [pendingUndo, runPlacementPatch, runPrivatePlacementPatch, undoing]);

  const executeProtectedUndo = useCallback(async (): Promise<PublicPlacementPatchResult | null> => {
    if (!snapshot || readOnlyReason || protectedUndoing) return null;
    const undoOp = buildUndoGroupedAdoptionEdit(snapshot);
    if (!undoOp) return null;
    const isPresetUndo = Boolean(snapshot.protected_undo?.preset_id);
    setProtectedUndoing(true);
    setConflictNotice(null);
    onPendingPreview?.(null);
    try {
      const result = await patchPublicUIPlacements({
        base: snapshot,
        formFactor,
        scope: explicitPatchScope,
        operations: [undoOp],
      });
      if (result.status === "saved") {
        setPendingUndo(null);
        toast(
          t(isPresetUndo ? "settings-ui-layout.protected_undo_preset_done" : "settings-ui-layout.protected_undo_done"),
          "ok",
        );
      } else if (result.status === "conflict") {
        const msg = t(
          result.reason === "outcome_unknown"
            ? "settings-ui-layout.save_failed_reverted"
            : isPresetUndo
              ? "settings-ui-layout.protected_undo_preset_conflict"
              : "settings-ui-layout.protected_undo_conflict",
        );
        setConflictNotice(msg);
        toast(msg, result.reason === "outcome_unknown" ? "error" : "info");
      } else if (result.status === "read_only") {
        toast(
          t(
            result.reason === "owner_unavailable"
              ? "settings-ui-layout.readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
          ),
          "info",
        );
      }
      return result;
    } catch {
      const msg = t("settings-ui-layout.save_failed_reverted");
      setConflictNotice(msg);
      toast(msg, "error");
      return null;
    } finally {
      setProtectedUndoing(false);
    }
  }, [explicitPatchScope, formFactor, onPendingPreview, protectedUndoing, readOnlyReason, snapshot]);

  const clearHistory = () => {
    layoutHistoryStore.clearScope(effectiveScope);
    toast(t("settings-ui-layout.history_cleared", { scope: scopeLabelFor(effectiveScope) }), "info");
  };

  return {
    saving, privateSaving, conflictNotice, setConflictNotice, privateConflictNotice, setPrivateConflictNotice,
    runPlacementPatch, runPrivatePlacementPatch, applyLocalEdit,
    pendingUndo, undoing, executeSingleEditUndo, dismissUndo,
    protectedUndoing, executeProtectedUndo,
    currentPayload, currentPayloadFingerprint, historyEntries, clearHistory,
    removeHistoryEntry: (entryId: string) => layoutHistoryStore.removeEntry(effectiveScope, entryId),
  };
}

export type WorkbenchPersistence = ReturnType<typeof useWorkbenchPersistence>;
