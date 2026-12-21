// Pure projection and atomic-edit helpers for InterfaceLayoutPage (#28869 Phase 2-a2).
// Connects directly to ui-placements-projection.ts, ui-placements-edits.ts, and ui-placements-client.ts
// with Option A per-client default scopes (web:regular / web:compact) and zero fake local writes.
import { isSection, SECTIONS, type ArrangedSection, type OverviewEntry, type SectionId } from "../../lib/overview-cards";
import { arrangeOverview, entryKey, sectionKey } from "../../lib/overview-card-more";
import { changeEntry, entriesOf, moveEntry, written } from "../../lib/overview-edit";
import type { SavedPromptRowSnapshot } from "../../lib/saved-prompt-rows";
import type { PrivatePlacements, PublicPlacements } from "../../lib/ui-placements-client";
import { copyUIPlacementRegion, placementOrderEdits, type UIPlacementEdit } from "../../lib/ui-placements-edits";
import { bundledConversationTasks } from "../../lib/ui-placements-legacy-compat";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import {
  projectUIPlacements,
  scopeLayers,
  webUIPlacementScope,
  type UIPlacementFormFactor,
} from "../../lib/ui-placements-projection";
import {
  UIPLACEMENT_VISIBILITIES,
  uIPlacementEntryVariantID,
  uIPlacementID,
  uIPlacementRegionID,
  uIPlacementScope,
  uIPlacementSlotID,
  uIPlacementVariantID,
  type UIPlacementBucket,
  type UIPlacementEntry,
  type UIPlacementEntryChoices,
  type UIPlacementEntryVariantID,
  type UIPlacementID,
  type UIPlacementIndent,
  type UIPlacementIndentChoices,
  type UIPlacementRegionID,
  type UIPlacementScope,
  type UIPlacementSlotID,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import { CONVERSATION_TASK_TRAY_BAR, CONVERSATION_TASK_TRAY_REGION } from "../assistant/conversation-task-tray-placements";
import { COMPOSER_ACTIONS_REGION } from "../chat/composer-actions-placements";
import { COMPOSER_STATUS_BAR_REGION } from "../chat/composer-status-bar-placements";
import { planComposerBuckets, type ComposerLayoutPlan } from "../chat/composer-layout/resolve";
import {
  COMPOSER_SAVED_PROMPTS_REGION,
  savedPromptIDFromPlacementID,
} from "../chat/composer-saved-prompt-placements";
import { CONVERSATION_CHROME_REGION } from "../chat/conversation-chrome-placements";
import {
  CONVERSATION_HEADER_REGION, CONVERSATION_TASKS, projectHeaderBucket, type ProjectedConversationHeader,
} from "../chat/conversation-header-placements";
import { MESSAGE_BACKGROUND_ACTIVITY, MESSAGE_PROCESS_BLOCKS_REGION } from "../chat/message-process-blocks-placements";
import { DEFAULT_SIDEBAR_HOVER_CARD, SIDEBAR_HOVER_CARD_REGION } from "../sidebar-hover-card-placements";
import {
  CONVERSATION_ACTION_IDS,
  CONVERSATION_SECTION_IDS,
  orderPlacementGroup,
  resolveSidebarConversationIndent,
  SIDEBAR_CONVERSATIONS_REGION,
  type SidebarConversationIndent,
} from "../sidebar-placements";
import { DEFAULT_USAGE_POPOVER, USAGE_POPOVER_REGION } from "../usage-popover-placements";
import {
  getWorkbenchItem,
  OVERVIEW_PLACEMENT_ID_BY_SECTION,
  WORKBENCH_REGIONS,
  type WorkbenchItemDef,
  type WorkbenchRegionDef,
} from "./interface-layout-catalog";

/** Option A scope selector mode: default writes to this client's bucket (`web:regular` / `web:compact`). */
export type TargetScopeMode = "client" | "regular" | "compact" | "global";

export function resolveEffectiveScope(
  formFactor: UIPlacementFormFactor,
  mode: TargetScopeMode,
): UIPlacementScope {
  if (mode === "client") return webUIPlacementScope(formFactor);
  return uIPlacementScope(mode);
}

export interface CopyTargetOption {
  scope: UIPlacementScope;
  labelKey: string;
  sizeLabelKey?: string;
}

export const COPY_TARGET_OPTIONS: readonly CopyTargetOption[] = [
  { scope: uIPlacementScope("web:regular"), labelKey: "settings-ui-layout.scope_web_regular" },
  { scope: uIPlacementScope("web:compact"), labelKey: "settings-ui-layout.scope_web_compact" },
  { scope: uIPlacementScope("regular"), labelKey: "settings-ui-layout.scope_all_regular" },
  { scope: uIPlacementScope("compact"), labelKey: "settings-ui-layout.scope_all_compact" },
  { scope: uIPlacementScope("global"), labelKey: "settings-ui-layout.scope_global" },
  { scope: uIPlacementScope("macos:regular"), labelKey: "settings-ui-layout.scope_macos_regular" },
  { scope: uIPlacementScope("ios:compact"), labelKey: "settings-ui-layout.scope_ios_compact" },
  { scope: uIPlacementScope("ios:regular"), labelKey: "settings-ui-layout.scope_ios_regular" },
  { scope: uIPlacementScope("android:compact"), labelKey: "settings-ui-layout.scope_android_compact" },
  { scope: uIPlacementScope("android:regular"), labelKey: "settings-ui-layout.platform_android", sizeLabelKey: "settings-ui-layout.scope_all_regular" },
  { scope: uIPlacementScope("harmony:compact"), labelKey: "settings-ui-layout.scope_harmony_compact" },
  { scope: uIPlacementScope("harmony:regular"), labelKey: "settings-ui-layout.platform_harmony", sizeLabelKey: "settings-ui-layout.scope_all_regular" },
];

export type EntrySourceState = "live" | "adoptable" | "protected" | "bundled";

export type ComposerDestination = "in-composer" | "bottom-bar" | "more" | "hidden";

export interface ResolvedWorkbenchItem {
  item: WorkbenchItemDef;
  entryChoices?: UIPlacementEntryChoices;
  visibility: UIPlacementVisibility;
  /** Effective dock slot when entry presentation is negotiated (e.g. "in-composer" | "bottom-bar"). */
  slot?: UIPlacementSlotID;
  /** Effective entry variant when entry presentation is negotiated (e.g. "bar" | "ring" | "percent"). */
  variant?: UIPlacementEntryVariantID;
  source: EntrySourceState;
  /** True when the entry has an explicit override in the active scope. */
  overridden: boolean;
}

export interface ResolvedWorkbenchRegion {
  region: WorkbenchRegionDef;
  items: ResolvedWorkbenchItem[];
  limit: number | undefined;
  variant: string;
  /** Variants selectable via set_variant on the connected Hub (empty when region has no Hub-offered variants). */
  offeredVariants: readonly string[];
  /** True when the region has at least one live or adoptable entry/variant backed by PublicPlacements. */
  hubBacked: boolean;
  /** True when the region has explicit overrides in the active scope. */
  modified: boolean;
  /** Live entry IDs in projected order (anchors valid for move_before and copyUIPlacementRegion). */
  liveEntryIds: readonly UIPlacementID[];
  /** Allowed indentation bounds & defaults when declared for this exact scope and region. */
  indentChoices?: UIPlacementIndentChoices;
  /** Effective resolved indentation when `indentChoices` is declared for this scope and region. */
  indent?: SidebarConversationIndent;
  /** True when the region has an explicit `indent` override in the active scope. */
  indentOverridden?: boolean;
  headerPlacements?: ProjectedConversationHeader;
  composerLayout?: ComposerLayoutPlan;
}

export function hasIndentFields(indent: UIPlacementIndent | undefined): boolean {
  return Boolean(
    indent &&
      (indent.heading_units !== undefined || indent.row_units !== undefined || indent.anchor !== undefined),
  );
}

/** Resolve exact-location indentation choices declared for `(scope, regionId)`. */
export function indentChoicesAt(
  snapshot: PublicPlacements | undefined,
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
): UIPlacementIndentChoices | undefined {
  return snapshot?.recommendation.indent_choices?.find(
    (choice) => choice.scope === scope && choice.region_id === regionId,
  );
}

export function supportsWorkbenchReorder(regionId: string): boolean {
  return regionId !== CONVERSATION_CHROME_REGION && regionId !== "core/message.more";
}

function bundledVisibilityOf(item: WorkbenchItemDef, formFactor: UIPlacementFormFactor): UIPlacementVisibility {
  if (item.id === CONVERSATION_TASKS) return bundledConversationTasks(formFactor);
  if (formFactor === "compact" && item.compactVisibility) return item.compactVisibility;
  return item.releasedVisibility ?? item.defaultVisibility;
}

/**
 * Entries that Web runtime keeps hidden until explicitly adopted into `layout.baseline`,
 * even when the server recommendation offers a visible default (`file-preview-toolbar-placements.ts`).
 */
const RUNTIME_HIDDEN_UNTIL_ADOPTED = new Set<string>([
  "core/files.preview-reload",
  "core/files.preview-history",
]);

/**
 * Regions whose Web runtime falls back to bundled defaults only when the region has no projected
 * bucket at all, and hides omitted entries once the region bucket exists in `layout.baseline` /
 * `layout.overrides`.
 */
const BUCKET_SCOPED_FALLBACK_REGIONS = new Set<string>([
  "core/navigation.sidebar-header",
  "core/navigation.mobile-tab-bar",
  "core/schedules.automation-toolbar",
  "core/devices.actions",
  "core/projects.spaces-actions",
  "core/messages.workspace-toolbar",
  "core/web-and-document-preview.toolbar",
]);

/**
 * Legacy sidebar-conversations action buttons that `sidebar-placements.ts` hides once the region
 * bucket exists without them; Phase 7-0 & Phase 8-1 entries (status counts, hover card, view all,
 * conversation sections, direction to-dos/details, and per-row metadata) fall back to `pinned` until adopted.
 */
const SIDEBAR_CONVERSATIONS_BUCKET_GATED_ENTRIES = new Set<string>(CONVERSATION_ACTION_IDS);

/**
 * File preview header entries that `file-preview-toolbar-placements.ts` hides once the region
 * bucket exists without them; tail entries (`preview-port`, `archive-entry-download`,
 * `archive-filter`) still fall back to `pinned` for pre-Phase-5 baselines.
 */
const FILE_PREVIEW_BUCKET_GATED_ENTRIES = new Set<string>([
  "core/files.view-mode",
  "core/files.edit",
  "core/files.review-comments",
  "core/files.publish-review",
  "core/files.preview-reload",
  "core/files.preview-history",
]);

function adoptableVisibilityOf(
  regionId: string,
  item: WorkbenchItemDef,
  recVisibility: UIPlacementVisibility | undefined,
  hasProjectedBucket: boolean,
  formFactor: UIPlacementFormFactor,
): UIPlacementVisibility {
  if (item.releasedVisibility) return bundledVisibilityOf(item, formFactor);
  if (recVisibility === "hidden" || RUNTIME_HIDDEN_UNTIL_ADOPTED.has(item.id)) {
    return "hidden";
  }
  if (hasProjectedBucket) {
    if (BUCKET_SCOPED_FALLBACK_REGIONS.has(regionId)) return "hidden";
    if (
      regionId === SIDEBAR_CONVERSATIONS_REGION &&
      SIDEBAR_CONVERSATIONS_BUCKET_GATED_ENTRIES.has(item.id)
    ) {
      return "hidden";
    }
    if (regionId === "core/files.preview-toolbar" && FILE_PREVIEW_BUCKET_GATED_ENTRIES.has(item.id)) {
      return "hidden";
    }
  }
  return recVisibility ?? bundledVisibilityOf(item, formFactor);
}

function recommendedEntriesAt(
  snapshot: PublicPlacements | undefined,
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
): Map<string, {
  visibility: UIPlacementVisibility | undefined;
  slot: UIPlacementSlotID | undefined;
  variant: UIPlacementEntryVariantID | undefined;
  hosts: string[];
}> {
  const out = new Map<string, {
    visibility: UIPlacementVisibility | undefined;
    slot: UIPlacementSlotID | undefined;
    variant: UIPlacementEntryVariantID | undefined;
    hosts: string[];
  }>();
  if (!snapshot) return out;
  const layers = scopeLayers(scope);
  for (const layer of layers) {
    for (const bucket of snapshot.recommendation.baseline) {
      if (bucket.region_id !== regionId || bucket.scope !== layer) continue;
      for (const entry of bucket.entries ?? []) {
        const prev = out.get(entry.id);
        out.set(entry.id, {
          visibility: entry.visibility ?? prev?.visibility,
          slot: entry.slot ?? prev?.slot,
          variant: entry.variant ?? prev?.variant,
          hosts: entry.binding?.hosts ?? prev?.hosts ?? [],
        });
      }
    }
  }
  return out;
}

/** Resolve leaf-inherited entry presentation choices at `scope` (global → formFactor → client), gated on negotiated view. */
export function entryChoicesAt(
  snapshot: PublicPlacements | undefined,
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
): Map<string, UIPlacementEntryChoices> {
  const out = new Map<string, UIPlacementEntryChoices>();
  if (!snapshot?.effective) return out;
  const layers = scopeLayers(scope);
  for (const layer of layers) {
    for (const choice of snapshot.recommendation.entry_choices ?? []) {
      if (choice.region_id !== regionId || choice.scope !== layer) continue;
      const prev = out.get(choice.id);
      out.set(choice.id, {
        scope,
        region_id: regionId,
        id: choice.id,
        slots: choice.slots !== undefined ? choice.slots : prev?.slots,
        variants: choice.variants !== undefined ? choice.variants : prev?.variants,
        visibilities: choice.visibilities !== undefined ? choice.visibilities : prev?.visibilities,
      });
    }
  }
  return out;
}

function offeredVariantsAt(
  snapshot: PublicPlacements | undefined,
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
): string[] {
  if (!snapshot) return [];
  const layers = scopeLayers(scope);
  const offered = new Set<string>();
  for (const layer of layers) {
    for (const bucket of snapshot.recommendation.baseline) {
      if (bucket.region_id === regionId && bucket.scope === layer && bucket.variant) {
        offered.add(bucket.variant);
      }
    }
    for (const choice of snapshot.recommendation.variant_choices ?? []) {
      if (choice.region_id === regionId && choice.scope === layer) {
        for (const variant of choice.variants) offered.add(variant);
      }
    }
  }
  return [...offered];
}

function overrideBucketsAt(
  snapshot: PublicPlacements | undefined,
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
): UIPlacementBucket[] {
  if (!snapshot) return [];
  return snapshot.layout.overrides.filter(
    (bucket) => bucket.region_id === regionId && bucket.scope === scope,
  );
}

function overrideState(buckets: readonly UIPlacementBucket[]) {
  const overriddenEntryIds = new Set<UIPlacementID>();
  for (const bucket of buckets) {
    for (const { id, visibility, slot, variant } of bucket.entries ?? []) {
      if (slot || variant || (visibility !== undefined && UIPLACEMENT_VISIBILITIES.includes(visibility))) overriddenEntryIds.add(id);
    }
  }
  const indentOverridden = buckets.some((bucket) => hasIndentFields(bucket.indent));
  const modified = overriddenEntryIds.size > 0 || indentOverridden || buckets.some((bucket) =>
    bucket.order?.length || bucket.limit !== undefined || bucket.variant !== undefined);
  return { overriddenEntryIds, indentOverridden, modified };
}

function workbenchOrderGroups(regionId: string, ids: string[]): string[][] {
  const slots = (members: readonly string[]) => ids.filter((id) => members.includes(id));
  switch (regionId) {
    case SIDEBAR_CONVERSATIONS_REGION:
      return [slots(CONVERSATION_ACTION_IDS), slots(CONVERSATION_SECTION_IDS)];
    case SIDEBAR_HOVER_CARD_REGION:
      return [slots(DEFAULT_SIDEBAR_HOVER_CARD.detailOrder)];
    case USAGE_POPOVER_REGION:
      return [slots(DEFAULT_USAGE_POPOVER.headerActionOrder)];
    case CONVERSATION_TASK_TRAY_REGION:
      return [ids.filter((id) => id !== CONVERSATION_TASK_TRAY_BAR)];
    case MESSAGE_PROCESS_BLOCKS_REGION:
      return [ids.filter((id) => id !== MESSAGE_BACKGROUND_ACTIVITY)];
    default:
      return [ids];
  }
}

function orderWorkbenchCatalog(regionId: string, items: WorkbenchItemDef[], liveById: ReadonlyMap<string, UIPlacementEntry>) {
  const catalog = new Map<string, WorkbenchItemDef>();
  for (const item of items) if (!item.hostProtected) catalog.set(item.id, item);
  const replacements = new Map<string, WorkbenchItemDef>();
  for (const slots of workbenchOrderGroups(regionId, [...catalog.keys()])) {
    const ordered = orderPlacementGroup(slots, liveById);
    slots.forEach((id, index) => replacements.set(id, catalog.get(ordered[index]!)!));
  }
  return items.map((item) => replacements.get(item.id) ?? item);
}

/** Resolve one workbench region against the canonical PublicPlacements snapshot (or bundled defaults when absent). */
export function resolveWorkbenchRegion(
  region: WorkbenchRegionDef,
  snapshot: PublicPlacements | undefined,
  scope: UIPlacementScope,
  formFactor: UIPlacementFormFactor,
  projected?: readonly UIPlacementBucket[],
): ResolvedWorkbenchRegion {
  const regionId = uIPlacementRegionID(region.id);
  const unified = Boolean(snapshot?.effective);
  if (unified && regionId === COMPOSER_ACTIONS_REGION) {
    const status = WORKBENCH_REGIONS.find((item) => item.id === COMPOSER_STATUS_BAR_REGION)!;
    const sendIdx = region.items.findIndex((item) => item.id === "protected/composer.send");
    const mergedItems = sendIdx >= 0
      ? [...region.items.slice(0, sendIdx), ...status.items, ...region.items.slice(sendIdx)]
      : [...region.items, ...status.items];
    region = {
      ...region,
      titleKey: "settings-ui-layout.slot_composer_unified",
      descKey: "settings-ui-layout.slot_composer_unified_desc",
      items: mergedItems,
    };
  }
  if (unified && regionId === COMPOSER_STATUS_BAR_REGION) region = { ...region, items: [] };
  const bucketAt = (target: UIPlacementScope) => effectiveUIPlacements(snapshot, target).find((bucket) => bucket.region_id === regionId);
  const sheet = projected ?? effectiveUIPlacements(snapshot, scope);
  const projectedBucket = sheet.find((bucket) => bucket.region_id === regionId);
  const recommended = recommendedEntriesAt(snapshot, regionId, scope);
  const entryChoices = entryChoicesAt(snapshot, regionId, scope);
  const offeredVariants = offeredVariantsAt(snapshot, regionId, scope);
  const indentChoices = indentChoicesAt(snapshot, regionId, scope);
  const { overriddenEntryIds, indentOverridden, modified } = overrideState(overrideBucketsAt(snapshot, regionId, scope));
  const composerLayout = regionId === COMPOSER_ACTIONS_REGION ? planComposerBuckets(sheet, "agent", unified) : undefined;
  const composerEntrySlot = new Map<string, UIPlacementSlotID>();
  if (composerLayout) {
    for (const list of [composerLayout.inComposer, composerLayout.bottomBar, composerLayout.overflow, composerLayout.hidden]) {
      for (const row of list) composerEntrySlot.set(row.id, uIPlacementSlotID(row.slot));
    }
  }

  const liveById = new Map<string, UIPlacementEntry>();
  const liveOrder: UIPlacementID[] = [];
  for (const entry of projectedBucket?.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    liveById.set(entry.id, entry);
    liveOrder.push(entry.id);
  }

  const applicableItems = region.items.filter(
    (item) => !item.formFactors || item.formFactors.includes(formFactor),
  );
  const supportsReorder = supportsWorkbenchReorder(region.id);
  const orderedCatalog = supportsReorder && liveById.size > 1
    ? orderWorkbenchCatalog(region.id, applicableItems, liveById)
    : applicableItems;

  const items: ResolvedWorkbenchItem[] = orderedCatalog.map((item) => {
    if (item.hostProtected) {
      return {
        item,
        visibility: bundledVisibilityOf(item, formFactor),
        source: "protected",
        overridden: false,
      };
    }
    const choices = entryChoices.get(item.id);
    const rec = recommended.get(item.id);
    const liveEntry = liveById.get(item.id);
    const effectiveSlot = unified
      ? (liveEntry?.slot ?? rec?.slot ?? composerEntrySlot.get(item.id) ?? choices?.slots?.[0])
      : undefined;
    const effectiveVariant = unified
      ? (liveEntry?.variant ?? rec?.variant ?? choices?.variants?.[0])
      : undefined;
    if (liveEntry !== undefined) {
      return {
        item,
        entryChoices: choices,
        visibility: item.visibilityLocked ? "pinned" : liveEntry.visibility!,
        slot: effectiveSlot,
        variant: effectiveVariant,
        source: "live",
        overridden: overriddenEntryIds.has(uIPlacementID(item.id)),
      };
    }
    if (rec && rec.hosts.includes("web")) {
      return {
        item,
        entryChoices: choices,
        visibility: item.visibilityLocked
          ? "pinned"
          : adoptableVisibilityOf(
              region.id,
              item,
              rec.visibility,
              projectedBucket !== undefined,
              formFactor,
            ),
        slot: effectiveSlot,
        variant: effectiveVariant,
        source: "adoptable",
        overridden: false,
      };
    }
    return {
      item,
      visibility: item.visibilityLocked ? "pinned" : bundledVisibilityOf(item, formFactor),
      source: "bundled",
      overridden: false,
    };
  });

  const hasAdoptable = items.some((r) => r.source === "adoptable");
  const hubBacked =
    region.owner === "ui_placements" &&
    Boolean(snapshot) &&
    (liveOrder.length > 0 || hasAdoptable || offeredVariants.length > 0 || Boolean(indentChoices));

  let headerPlacements: ProjectedConversationHeader | undefined;
  if (region.id === CONVERSATION_HEADER_REGION) {
    const selected = projectHeaderBucket(projectedBucket);
    const compact = scope === webUIPlacementScope("regular")
      ? projectHeaderBucket(bucketAt(webUIPlacementScope("compact")))
      : selected;
    headerPlacements = { regular: selected, compact };
  }
  const limit = projectedBucket?.limit ?? (headerPlacements ? undefined : region.limitConfig?.defaultLimit);
  const variant = projectedBucket?.variant ?? region.variants[0]?.id ?? "default";
  const indent = indentChoices ? resolveSidebarConversationIndent(projectedBucket?.indent, indentChoices) : undefined;

  return {
    region: region.id === CONVERSATION_CHROME_REGION ? { ...region, containerKind: "content_surface" } : region,
    items,
    limit,
    variant,
    offeredVariants,
    hubBacked,
    modified,
    liveEntryIds: liveOrder,
    indentChoices,
    indent,
    indentOverridden,
    headerPlacements,
    composerLayout,
  };
}

/** Convert a desired reorder of live entries into valid anchored `move_before` operations. */
export function buildReorderOps(
  regionId: UIPlacementRegionID,
  currentOrder: readonly UIPlacementID[],
  fromId: UIPlacementID,
  toId: UIPlacementID,
  position: "before" | "after" = "before",
): UIPlacementEdit[] {
  if (!supportsWorkbenchReorder(regionId)) return [];
  const desired = reorderedIds(currentOrder, fromId, toId, position);
  return placementOrderEdits(regionId, currentOrder, desired);
}

function reorderedIds(
  currentOrder: readonly UIPlacementID[],
  fromId: UIPlacementID,
  toId: UIPlacementID,
  position: "before" | "after",
): UIPlacementID[] {
  if (fromId === toId) return [];
  const fromIdx = currentOrder.indexOf(fromId);
  const toIdx = currentOrder.indexOf(toId);
  if (fromIdx < 0 || toIdx < 0) return [];

  const desired = currentOrder.filter((id) => id !== fromId);
  const insertAt = desired.indexOf(toId) + (position === "after" ? 1 : 0);
  desired.splice(insertAt, 0, fromId);

  return desired.every((id, index) => id === currentOrder[index]) ? [] : desired;
}

/** Build `clear_override` operations for recognized overrides in `regionId` at `scope` (unknown entries stay untouched). */
export function buildResetRegionOps(
  regionId: UIPlacementRegionID,
  snapshot: PublicPlacements,
  scope: UIPlacementScope,
  recognizedEntryIds: ReadonlySet<string>,
): UIPlacementEdit[] {
  const layers = new Set(scopeLayers(scope));
  const recBuckets = snapshot.recommendation.baseline.filter(
    (bucket) => bucket.region_id === regionId && layers.has(bucket.scope),
  );
  if (!recBuckets.length) return [];

  const activeEntryIds = new Set<string>();
  for (const bucket of recBuckets) {
    for (const entry of bucket.entries ?? []) {
      if (entry.binding !== undefined) activeEntryIds.add(entry.id);
    }
  }
  const allowedVariants = new Set(offeredVariantsAt(snapshot, regionId, scope));
  const choicesByEntry = entryChoicesAt(snapshot, regionId, scope);
  const indentChoice = indentChoicesAt(snapshot, regionId, scope);

  const ops: UIPlacementEdit[] = [];
  const overrides = overrideBucketsAt(snapshot, regionId, scope);
  const clearedVis = new Set<string>();
  const clearedSlot = new Set<string>();
  const clearedEntryVariant = new Set<string>();
  const clearedOrder = new Set<string>();
  let clearedLimit = false;
  let clearedVariant = false;
  let clearedIndent = false;

  for (const bucket of overrides) {
    for (const entry of bucket.entries ?? []) {
      if (!recognizedEntryIds.has(entry.id) || !activeEntryIds.has(entry.id)) continue;
      if (
        entry.visibility !== undefined &&
        UIPLACEMENT_VISIBILITIES.includes(entry.visibility) &&
        !clearedVis.has(entry.id)
      ) {
        clearedVis.add(entry.id);
        ops.push({ op: "clear_override", target: { region_id: regionId, id: entry.id }, leaf: "visibility" });
      }
      const choices = choicesByEntry.get(entry.id);
      if (entry.slot && choices?.slots?.includes(entry.slot) && !clearedSlot.has(entry.id)) {
        clearedSlot.add(entry.id);
        ops.push({ op: "clear_override", target: { region_id: regionId, id: entry.id }, leaf: "slot" });
      }
      if (entry.variant && choices?.variants?.includes(entry.variant) && !clearedEntryVariant.has(entry.id)) {
        clearedEntryVariant.add(entry.id);
        ops.push({ op: "clear_override", target: { region_id: regionId, id: entry.id }, leaf: "entry_variant" });
      }
    }
    for (const entryId of bucket.order ?? []) {
      if (recognizedEntryIds.has(entryId) && activeEntryIds.has(entryId) && !clearedOrder.has(entryId)) {
        clearedOrder.add(entryId);
        ops.push({ op: "clear_override", target: { region_id: regionId, id: entryId }, leaf: "order" });
      }
    }
    if (bucket.limit !== undefined && !clearedLimit) {
      clearedLimit = true;
      ops.push({ op: "clear_override", target: { region_id: regionId }, leaf: "limit" });
    }
    if (bucket.variant !== undefined && allowedVariants.has(bucket.variant) && !clearedVariant) {
      clearedVariant = true;
      ops.push({ op: "clear_override", target: { region_id: regionId }, leaf: "variant" });
    }
    if (indentChoice && hasIndentFields(bucket.indent) && !clearedIndent) {
      clearedIndent = true;
      ops.push({ op: "clear_override", target: { region_id: regionId }, leaf: "indent" });
    }
  }
  return ops;
}

/** Build `clear_override` for a region's scoped indentation override when declared and overridden at `scope`. */
export function buildResetIndentOps(
  regionId: UIPlacementRegionID,
  snapshot: PublicPlacements,
  scope: UIPlacementScope,
): UIPlacementEdit[] {
  if (!indentChoicesAt(snapshot, regionId, scope)) return [];
  const hasOverride = overrideBucketsAt(snapshot, regionId, scope).some((bucket) => hasIndentFields(bucket.indent));
  return hasOverride ? [{ op: "clear_override", target: { region_id: regionId }, leaf: "indent" }] : [];
}

/** Build `clear_override` operations for one entry's resettable presentation overrides (`visibility`, `slot`, `entry_variant`). */
export function buildResetEntryOps(
  regionId: UIPlacementRegionID,
  entryId: UIPlacementID,
  snapshot: PublicPlacements,
  scope: UIPlacementScope,
): UIPlacementEdit[] {
  const recommended = recommendedEntriesAt(snapshot, regionId, scope);
  if (!recommended.has(entryId)) return [];
  const choices = entryChoicesAt(snapshot, regionId, scope).get(entryId);
  const overrides = overrideBucketsAt(snapshot, regionId, scope);
  const ops: UIPlacementEdit[] = [];
  let clearedVis = false;
  let clearedSlot = false;
  let clearedEntryVariant = false;
  for (const bucket of overrides) {
    for (const entry of bucket.entries ?? []) {
      if (entry.id !== entryId) continue;
      if (entry.visibility !== undefined && UIPLACEMENT_VISIBILITIES.includes(entry.visibility) && !clearedVis) {
        clearedVis = true;
        ops.push({ op: "clear_override", target: { region_id: regionId, id: entryId }, leaf: "visibility" });
      }
      if (entry.slot && choices?.slots?.includes(entry.slot) && !clearedSlot) {
        clearedSlot = true;
        ops.push({ op: "clear_override", target: { region_id: regionId, id: entryId }, leaf: "slot" });
      }
      if (entry.variant && choices?.variants?.includes(entry.variant) && !clearedEntryVariant) {
        clearedEntryVariant = true;
        ops.push({ op: "clear_override", target: { region_id: regionId, id: entryId }, leaf: "entry_variant" });
      }
    }
  }
  return ops;
}

export interface ScopeResetPlan {
  /** Number of public regions with resettable overrides in the active scope. */
  publicRegionCount: number;
  /** Number of individual public override leaves to clear in one atomic PATCH. */
  publicOverrideCount: number;
  /** Single atomic PATCH operations for all customized public regions in the active scope. */
  publicOps: UIPlacementEdit[];
  /** Number of private saved prompt override leaves for the active assistant in this scope. */
  privateOverrideCount: number;
  /** Separate single-writer PATCH operations for the active assistant's private saved prompts. */
  privateOps: UIPlacementEdit[];
  /** Whether sidebar navigation groups/pages have customizations (`sidebar-pages.ts`). */
  sidebarCustomized: boolean;
  /** Whether built-in Overview cards have customizations (`overview-cards.ts`). */
  overviewCustomized: boolean;
  /** Whether any customizable surface can be reset right now. */
  hasAnyCustomized: boolean;
}

/** Build a complete active-scope reset plan reusing `buildResetRegionOps` for single-writer atomic PATCHes. */
export function buildScopeResetPlan(opts: {
  regions: readonly WorkbenchRegionDef[];
  publicSnapshot: PublicPlacements | undefined;
  canWritePublic: boolean;
  privateSnapshot: PrivatePlacements | undefined;
  canWritePrivate: boolean;
  privateItemIds: readonly UIPlacementID[];
  scope: UIPlacementScope;
  sidebarCustomized: boolean;
  overviewCustomized: boolean;
}): ScopeResetPlan {
  const publicOps: UIPlacementEdit[] = [];
  let publicRegionCount = 0;

  if (opts.publicSnapshot && opts.canWritePublic) {
    for (const region of opts.regions) {
      if (region.owner !== "ui_placements") continue;
      const recognized = new Set(region.items.filter((i) => !i.hostProtected).map((i) => i.id as string));
      const ops = buildResetRegionOps(uIPlacementRegionID(region.id), opts.publicSnapshot, opts.scope, recognized);
      if (ops.length > 0) {
        publicRegionCount += 1;
        publicOps.push(...ops);
      }
    }
  }

  let privateOps: UIPlacementEdit[] = [];
  if (opts.privateSnapshot && opts.canWritePrivate && opts.privateItemIds.length > 0) {
    const recognizedPrivate = new Set(opts.privateItemIds.map((id) => id as string));
    privateOps = buildResetRegionOps(
      COMPOSER_SAVED_PROMPTS_REGION,
      opts.privateSnapshot,
      opts.scope,
      recognizedPrivate,
    );
  }

  const hasAnyCustomized =
    publicOps.length > 0 ||
    privateOps.length > 0 ||
    opts.sidebarCustomized ||
    opts.overviewCustomized;

  return {
    publicRegionCount,
    publicOverrideCount: publicOps.length,
    publicOps,
    privateOverrideCount: privateOps.length,
    privateOps,
    sidebarCustomized: opts.sidebarCustomized,
    overviewCustomized: opts.overviewCustomized,
    hasAnyCustomized,
  };
}

function adoptBindings(snapshot: PublicPlacements, regionId: UIPlacementRegionID, ids: readonly UIPlacementID[]): UIPlacementEdit {
  return {
    op: "adopt_recommendation",
    revision: snapshot.layout.revision,
    recommendation_digest: snapshot.recommendation.digest,
    confirmed: ids.map((id) => ({ target: { region_id: regionId, id }, leaf: "binding" })),
  };
}

/** Build an atomic adoption batch for a newly recommended entry (with optional explicit visibility). */
export function buildAdoptEntryOps(
  snapshot: PublicPlacements,
  regionId: UIPlacementRegionID,
  entryId: UIPlacementID,
  desiredVisibility?: UIPlacementVisibility,
): UIPlacementEdit[] {
  const ops = [adoptBindings(snapshot, regionId, [entryId])];
  if (desiredVisibility !== undefined) {
    ops.push({ op: "set_visibility", target: { region_id: regionId, id: entryId }, visibility: desiredVisibility });
  }
  return ops;
}

/** Build an atomic adoption + reorder batch when reordering a region that still contains adoptable entries. */
export function buildAdoptAndReorderOps(
  snapshot: PublicPlacements,
  regionId: UIPlacementRegionID,
  currentOrder: readonly UIPlacementID[],
  adoptableIds: readonly UIPlacementID[],
  fromId: UIPlacementID,
  toId: UIPlacementID,
  position: "before" | "after" = "before",
): UIPlacementEdit[] {
  if (!supportsWorkbenchReorder(regionId)) return [];
  const pending = new Set(adoptableIds);
  const participants = currentOrder.filter((id) => !pending.has(id) || id === fromId || id === toId);
  const desired = reorderedIds(participants, fromId, toId, position);
  if (!desired.length) return [];
  const needed = participants.filter((id) => pending.has(id));
  if (!needed.length) return placementOrderEdits(regionId, participants, desired);
  const liveOrder = participants.filter((id) => !pending.has(id));
  // Reordering a shipped row must not hide it when adoption seeds a hidden recommendation.
  const ops = [adoptBindings(snapshot, regionId, needed)];
  for (const id of needed) {
    const visibility = getWorkbenchItem(id)?.item.releasedVisibility;
    if (visibility) ops.push({ op: "set_visibility", target: { region_id: regionId, id }, visibility });
  }
  return [...ops, ...placementOrderEdits(regionId, liveOrder, desired)];
}

/** Build a `set_variant` edit for a server-offered region variant. */
export function buildSetVariantOp(regionId: UIPlacementRegionID, variant: string): UIPlacementEdit {
  return { op: "set_variant", target: { region_id: regionId }, variant: uIPlacementVariantID(variant) };
}

/** Build a `set_indent` edit for a region with declared indentation choices. */
export function buildSetIndentOp(regionId: UIPlacementRegionID, indent: UIPlacementIndent): UIPlacementEdit {
  return { op: "set_indent", target: { region_id: regionId }, indent };
}

/**
 * Build one minimal atomic PATCH batch for a 4-destination Composer control switch.
 * - `in-composer` / `bottom-bar`: ensures `visibility=pinned` and `slot=<dest>` (minimal binding adoption if unadopted).
 * - `more` / `hidden`: sets `visibility` only and preserves any existing `slot` untouched.
 */
export function buildEntryDestinationOps(
  snapshot: PublicPlacements,
  regionId: UIPlacementRegionID,
  entry: ResolvedWorkbenchItem,
  destination: ComposerDestination,
  scope: UIPlacementScope,
): UIPlacementEdit[] {
  if (entry.source === "protected" || entry.source === "bundled" || entry.item.visibilityLocked) return [];
  const choices = entry.entryChoices;
  const id = uIPlacementID(entry.item.id);
  const ops: UIPlacementEdit[] = [];

  if (destination === "in-composer" || destination === "bottom-bar") {
    const slotId = uIPlacementSlotID(destination);
    if (!choices?.slots?.includes(slotId)) return [];
    if (choices.visibilities && !choices.visibilities.includes("pinned")) return [];
    if (entry.visibility === "pinned" && entry.slot === slotId) return [];
    if (entry.source === "adoptable") {
      ops.push(adoptBindings(snapshot, regionId, [id]));
      const seededVis = recommendedEntriesAt(snapshot, regionId, scope).get(id)?.visibility;
      if (seededVis !== "pinned") {
        ops.push({ op: "set_visibility", target: { region_id: regionId, id }, visibility: "pinned" });
      }
    } else if (entry.visibility !== "pinned") {
      ops.push({ op: "set_visibility", target: { region_id: regionId, id }, visibility: "pinned" });
    }
    if (entry.slot !== slotId) {
      ops.push({ op: "set_slot", target: { region_id: regionId, id }, slot: slotId });
    }
    return ops;
  }

  if (choices?.visibilities && !choices.visibilities.includes(destination)) return [];
  if (entry.source === "live" && entry.visibility === destination) return [];
  if (entry.source === "adoptable") {
    ops.push(adoptBindings(snapshot, regionId, [id]));
  }
  ops.push({ op: "set_visibility", target: { region_id: regionId, id }, visibility: destination });
  return ops;
}

/** Build one minimal atomic PATCH batch for an entry-level presentation variant switch (`set_entry_variant`). */
export function buildEntryVariantOps(
  snapshot: PublicPlacements,
  regionId: UIPlacementRegionID,
  entry: ResolvedWorkbenchItem,
  variantId: string,
): UIPlacementEdit[] {
  if (entry.source === "protected" || entry.source === "bundled") return [];
  const variant = uIPlacementEntryVariantID(variantId);
  if (!entry.entryChoices?.variants?.includes(variant)) return [];
  if (entry.variant === variant) return [];
  const id = uIPlacementID(entry.item.id);
  const ops: UIPlacementEdit[] = [];
  if (entry.source === "adoptable") {
    ops.push(adoptBindings(snapshot, regionId, [id]));
  }
  ops.push({ op: "set_entry_variant", target: { region_id: regionId, id }, variant });
  return ops;
}

function cloneBucket(bucket: UIPlacementBucket): UIPlacementBucket {
  return {
    ...bucket,
    entries: bucket.entries?.map((entry) => ({
      ...entry,
      ...(entry.binding ? { binding: { ...entry.binding, hosts: [...entry.binding.hosts] } } : {}),
    })),
    ...(bucket.order ? { order: [...bucket.order] } : {}),
    ...(bucket.indent ? { indent: { ...bucket.indent } } : {}),
  };
}

function ensureBucket(list: UIPlacementBucket[], scope: UIPlacementScope, region_id: UIPlacementRegionID): UIPlacementBucket {
  let bucket = list.find((candidate) => candidate.scope === scope && candidate.region_id === region_id);
  if (!bucket) {
    bucket = { scope, region_id };
    list.push(bucket);
  }
  return bucket;
}

function ensureEntry(bucket: UIPlacementBucket, id: UIPlacementID): UIPlacementEntry {
  bucket.entries ??= [];
  let entry = bucket.entries.find((candidate) => candidate.id === id);
  if (!entry) {
    entry = { id };
    bucket.entries.push(entry);
  }
  return entry;
}

function inheritedLeafValue(
  baseline: readonly UIPlacementBucket[],
  overrides: readonly UIPlacementBucket[],
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
  entryId: UIPlacementID | undefined,
  leaf: "visibility" | "slot" | "entry_variant" | "limit" | "variant",
) {
  const layers = scopeLayers(scope);
  const buckets = [
    ...layers.flatMap((layer) => baseline.filter((b) => b.region_id === regionId && b.scope === layer)),
    ...layers.flatMap((layer) => overrides.filter((b) => b.region_id === regionId && b.scope === layer)),
  ];
  let value: unknown;
  for (const bucket of buckets) {
    if (leaf === "limit") {
      if (bucket.limit !== undefined) value = bucket.limit;
    } else if (leaf === "variant") {
      if (bucket.variant !== undefined) value = bucket.variant;
    } else if (entryId) {
      const entry = bucket.entries?.find((e) => e.id === entryId);
      if (!entry) continue;
      if (leaf === "visibility" && entry.visibility !== undefined) value = entry.visibility;
      else if (leaf === "slot" && entry.slot !== undefined) value = entry.slot;
      else if (leaf === "entry_variant" && entry.variant !== undefined) value = entry.variant;
    }
  }
  return value;
}

function inheritedIndentValue(
  baseline: readonly UIPlacementBucket[],
  overrides: readonly UIPlacementBucket[],
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
): UIPlacementIndent | undefined {
  const layers = scopeLayers(scope);
  const buckets = [
    ...layers.flatMap((layer) => baseline.filter((b) => b.region_id === regionId && b.scope === layer)),
    ...layers.flatMap((layer) => overrides.filter((b) => b.region_id === regionId && b.scope === layer)),
  ];
  let merged: UIPlacementIndent | undefined;
  for (const bucket of buckets) {
    if (bucket.indent) merged = { ...merged, ...bucket.indent };
  }
  return hasIndentFields(merged) ? merged : undefined;
}

/**
 * Pure in-memory optimistic preview of an atomic PATCH batch against `snapshot` at `scope`.
 * Never mutates the authoritative snapshot and is replaced immediately by the canonical GET or reverted on failure.
 */
export function applyOptimisticPlacementEdits(
  snapshot: PublicPlacements,
  scope: UIPlacementScope,
  operations: readonly UIPlacementEdit[],
  previewScope: UIPlacementScope = scope,
): PublicPlacements {
  const baseline = snapshot.layout.baseline.map(cloneBucket);
  const overrides = snapshot.layout.overrides.map(cloneBucket);
  const effective = snapshot.effective?.map(cloneBucket);

  const touchEffectiveEntries = (region_id: UIPlacementRegionID, id: UIPlacementID) => {
    if (!effective) return [];
    const entries = [ensureEntry(ensureBucket(effective, scope, region_id), id)];
    if (previewScope !== scope) {
      entries.push(ensureEntry(ensureBucket(effective, previewScope, region_id), id));
    }
    return entries;
  };

  for (const op of operations) {
    if (op.op === "undo_grouped_adoption") continue;
    if (op.op === "adopt_recommendation") {
      for (const conf of op.confirmed) {
        if (conf.leaf !== "binding" || !conf.target.id) continue;
        const { region_id, id } = conf.target;
        const rec = recommendedEntriesAt(snapshot, region_id, scope).get(id);
        const recBinding = scopeLayers(scope)
          .flatMap((layer) => snapshot.recommendation.baseline.filter((b) => b.region_id === region_id && b.scope === layer))
          .flatMap((b) => b.entries ?? [])
          .findLast((e) => e.id === id && e.binding)?.binding;
        if (!recBinding) continue;
        const baseEntry = ensureEntry(ensureBucket(baseline, scope, region_id), id);
        baseEntry.binding = { ...recBinding, hosts: [...recBinding.hosts] };
        if (!baseEntry.visibility && rec?.visibility) baseEntry.visibility = rec.visibility;
        for (const effEntry of touchEffectiveEntries(region_id, id)) {
          effEntry.binding = { ...recBinding, hosts: [...recBinding.hosts] };
          if (!effEntry.visibility && rec?.visibility) effEntry.visibility = rec.visibility;
          if (!effEntry.slot && rec?.slot) effEntry.slot = rec.slot;
          if (!effEntry.variant && rec?.variant) effEntry.variant = rec.variant;
        }
      }
      continue;
    }

    if (op.op === "set_visibility" && op.target.id) {
      const { region_id, id } = op.target;
      ensureEntry(ensureBucket(overrides, scope, region_id), id).visibility = op.visibility;
      for (const effEntry of touchEffectiveEntries(region_id, id)) effEntry.visibility = op.visibility;
    } else if (op.op === "set_slot" && op.target.id) {
      const { region_id, id } = op.target;
      ensureEntry(ensureBucket(overrides, scope, region_id), id).slot = op.slot;
      for (const effEntry of touchEffectiveEntries(region_id, id)) effEntry.slot = op.slot;
    } else if (op.op === "set_entry_variant" && op.target.id) {
      const { region_id, id } = op.target;
      ensureEntry(ensureBucket(overrides, scope, region_id), id).variant = op.variant;
      for (const effEntry of touchEffectiveEntries(region_id, id)) effEntry.variant = op.variant;
    } else if (op.op === "set_limit") {
      ensureBucket(overrides, scope, op.target.region_id).limit = op.limit;
      if (effective) ensureBucket(effective, scope, op.target.region_id).limit = op.limit;
    } else if (op.op === "set_variant") {
      ensureBucket(overrides, scope, op.target.region_id).variant = op.variant;
      if (effective) ensureBucket(effective, scope, op.target.region_id).variant = op.variant;
    } else if (op.op === "set_indent") {
      const ovBucket = ensureBucket(overrides, scope, op.target.region_id);
      ovBucket.indent = { ...ovBucket.indent, ...op.indent };
      if (effective) {
        const effBucket = ensureBucket(effective, scope, op.target.region_id);
        effBucket.indent = { ...effBucket.indent, ...op.indent };
      }
    } else if (op.op === "move_before" && op.target.id) {
      const { region_id, id } = op.target;
      const effBucket = effective?.find((b) => b.scope === scope && b.region_id === region_id);
      if (effBucket?.entries) {
        const fromIdx = effBucket.entries.findIndex((e) => e.id === id);
        if (fromIdx >= 0) {
          const [moved] = effBucket.entries.splice(fromIdx, 1);
          const beforeIdx = effBucket.entries.findIndex((e) => e.id === op.before_id);
          if (beforeIdx >= 0) effBucket.entries.splice(beforeIdx, 0, moved!);
          else effBucket.entries.push(moved!);
        }
      }
    } else if (op.op === "clear_override") {
      const { region_id, id } = op.target;
      const ovBucket = overrides.find((b) => b.scope === scope && b.region_id === region_id);
      if (ovBucket) {
        if (op.leaf === "limit") delete ovBucket.limit;
        else if (op.leaf === "variant") delete ovBucket.variant;
        else if (op.leaf === "indent") delete ovBucket.indent;
        else if (op.leaf === "order" && id && ovBucket.order) {
          ovBucket.order = ovBucket.order.filter((item) => item !== id);
          if (!ovBucket.order.length) delete ovBucket.order;
        } else if (id && ovBucket.entries) {
          const entry = ovBucket.entries.find((e) => e.id === id);
          if (entry) {
            if (op.leaf === "visibility") delete entry.visibility;
            else if (op.leaf === "slot") delete entry.slot;
            else if (op.leaf === "entry_variant") delete entry.variant;
            if (!entry.binding && !entry.visibility && !entry.slot && !entry.variant) {
              ovBucket.entries = ovBucket.entries.filter((e) => e.id !== id);
            }
          }
          if (!ovBucket.entries.length) delete ovBucket.entries;
        }
      }
      if (effective) {
        const effBucket = effective.find((b) => b.scope === scope && b.region_id === region_id);
        if (effBucket) {
          if (op.leaf === "limit") {
            const nextVal = inheritedLeafValue(baseline, overrides, region_id, scope, undefined, "limit") as number | undefined;
            if (nextVal !== undefined) effBucket.limit = nextVal;
            else delete effBucket.limit;
          } else if (op.leaf === "variant") {
            const nextVal = inheritedLeafValue(baseline, overrides, region_id, scope, undefined, "variant") as UIPlacementBucket["variant"];
            if (nextVal !== undefined) effBucket.variant = nextVal;
            else delete effBucket.variant;
          } else if (op.leaf === "indent") {
            const nextVal = inheritedIndentValue(baseline, overrides, region_id, scope);
            if (nextVal) effBucket.indent = nextVal;
            else delete effBucket.indent;
          } else if (id && (op.leaf === "visibility" || op.leaf === "slot" || op.leaf === "entry_variant")) {
            const effEntry = effBucket.entries?.find((e) => e.id === id);
            if (effEntry) {
              const nextVal = inheritedLeafValue(baseline, overrides, region_id, scope, id, op.leaf);
              if (op.leaf === "visibility") {
                if (nextVal !== undefined) effEntry.visibility = nextVal as UIPlacementVisibility;
                else delete effEntry.visibility;
              } else if (op.leaf === "slot") {
                if (nextVal !== undefined) effEntry.slot = nextVal as UIPlacementSlotID;
                else delete effEntry.slot;
              } else if (op.leaf === "entry_variant") {
                if (nextVal !== undefined) effEntry.variant = nextVal as UIPlacementEntryVariantID;
                else delete effEntry.variant;
              }
            }
          }
        }
      }
    }
  }

  return {
    layout: { ...snapshot.layout, baseline, overrides },
    recommendation: snapshot.recommendation,
    ...(effective ? { effective } : {}),
  };
}

/** Copy all Hub-backed workbench regions (or a single region) from `from` scope to `to` scope using real copyUIPlacementRegion. */
export function buildCopyScopeBatch(
  snapshot: PublicPlacements,
  resolvedRegions: readonly ResolvedWorkbenchRegion[],
  from: UIPlacementScope,
  to: UIPlacementScope,
): { scope: UIPlacementScope; operations: UIPlacementEdit[] } {
  const operations: UIPlacementEdit[] = [];
  for (const resolved of resolvedRegions) {
    if (resolved.region.owner !== "ui_placements" || !resolved.liveEntryIds.length) continue;
    const regionId = uIPlacementRegionID(resolved.region.id);
    const batch = copyUIPlacementRegion(snapshot, {
      region_id: regionId,
      from,
      to,
      entryIDs: resolved.liveEntryIds,
    });
    operations.push(...batch.operations);
  }
  return { scope: to, operations };
}

export interface ResolvedSavedPromptPlacement {
  id: UIPlacementID;
  promptId: string;
  /** Display name without leading slash; empty while the lazy prompt catalog is still loading. */
  name: string;
  /** Prompt body preview from the same assistant's saved-prompts resource. */
  text: string;
  visibility: UIPlacementVisibility;
  source: "live" | "adoptable";
  overridden: boolean;
}

export interface ResolvedPrivateSavedPromptsRegion {
  items: ResolvedSavedPromptPlacement[];
  liveEntryIds: readonly UIPlacementID[];
  modified: boolean;
  hasRecommendedEntries: boolean;
}

function isActivePrivateSnapshot(
  snapshot: PrivatePlacements | undefined,
  activeManager: string,
): snapshot is PrivatePlacements {
  return Boolean(
    snapshot &&
    activeManager &&
    snapshot.layout.owner.kind === "assistant_private" &&
    snapshot.layout.owner.manager_id === activeManager,
  );
}

/** Whether the active assistant's private snapshot recommends any Web `fill_draft` Saved Prompt entries. */
export function hasRecommendedPrivateSavedPrompts(
  snapshot: PrivatePlacements | undefined,
  scope: UIPlacementScope,
  activeManager: string,
): boolean {
  if (!isActivePrivateSnapshot(snapshot, activeManager)) return false;
  const recommended = recommendedEntriesAt(snapshot, COMPOSER_SAVED_PROMPTS_REGION, scope);
  for (const [id, entry] of recommended) {
    if (entry.hosts.includes("web") && savedPromptIDFromPlacementID(id) !== null) return true;
  }
  return false;
}

/** Resolve the active assistant's private `core/composer.saved-prompts` region without mixing public layout data. */
export function resolvePrivateSavedPromptsRegion(
  snapshot: PrivatePlacements | undefined,
  scope: UIPlacementScope,
  catalog: SavedPromptRowSnapshot,
  activeManager: string,
): ResolvedPrivateSavedPromptsRegion {
  if (!isActivePrivateSnapshot(snapshot, activeManager)) {
    return { items: [], liveEntryIds: [], modified: false, hasRecommendedEntries: false };
  }
  const regionId = COMPOSER_SAVED_PROMPTS_REGION;
  const projectedBucket = projectUIPlacements(snapshot.layout, snapshot.recommendation, scope)
    .find((b) => b.region_id === regionId);
  const recommended = recommendedEntriesAt(snapshot, regionId, scope);
  const { overriddenEntryIds, modified } = overrideState(overrideBucketsAt(snapshot, regionId, scope));

  const recommendedOrder: { id: UIPlacementID; promptId: string; visibility: UIPlacementVisibility }[] = [];
  for (const [rawId, rec] of recommended) {
    if (!rec.hosts.includes("web")) continue;
    const promptId = savedPromptIDFromPlacementID(rawId);
    if (!promptId) continue;
    recommendedOrder.push({ id: uIPlacementID(rawId), promptId, visibility: rec.visibility ?? "more" });
  }

  const liveById = new Map<string, UIPlacementVisibility>();
  const liveOrder: UIPlacementID[] = [];
  for (const entry of projectedBucket?.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    if (savedPromptIDFromPlacementID(entry.id) === null) continue;
    liveById.set(entry.id, entry.visibility);
    liveOrder.push(entry.id);
  }

  const catalogById = new Map<string, { name: string; text: string }>();
  if (catalog.manager === activeManager) {
    for (const row of catalog.rows) {
      if (!row.key?.startsWith("saved:")) continue;
      const pid = row.key.slice("saved:".length);
      if (pid) catalogById.set(pid, { name: row.word.replace(/^\//, ""), text: row.text });
    }
  }

  const recById = new Map(recommendedOrder.map((r) => [r.id as string, r]));
  const orderedIds: UIPlacementID[] = [];
  const emitted = new Set<string>();
  let liveCursor = 0;
  for (const rec of recommendedOrder) {
    if (liveById.has(rec.id)) {
      while (liveCursor < liveOrder.length) {
        const nextLiveId = liveOrder[liveCursor++]!;
        if (emitted.has(nextLiveId) || !recById.has(nextLiveId)) continue;
        orderedIds.push(nextLiveId);
        emitted.add(nextLiveId);
        break;
      }
    } else if (!emitted.has(rec.id)) {
      orderedIds.push(rec.id);
      emitted.add(rec.id);
    }
  }
  for (const rec of recommendedOrder) {
    if (!emitted.has(rec.id)) {
      orderedIds.push(rec.id);
      emitted.add(rec.id);
    }
  }

  const items: ResolvedSavedPromptPlacement[] = orderedIds.map((id) => {
    const rec = recById.get(id)!;
    const meta = catalogById.get(rec.promptId);
    const liveVis = liveById.get(id);
    if (liveVis !== undefined) {
      return {
        id,
        promptId: rec.promptId,
        name: meta?.name ?? "",
        text: meta?.text ?? "",
        visibility: liveVis,
        source: "live",
        overridden: overriddenEntryIds.has(id),
      };
    }
    return {
      id,
      promptId: rec.promptId,
      name: meta?.name ?? "",
      text: meta?.text ?? "",
      visibility: rec.visibility,
      source: "adoptable",
      overridden: false,
    };
  });

  return {
    items,
    liveEntryIds: liveOrder,
    modified,
    hasRecommendedEntries: recommendedOrder.length > 0,
  };
}

// ── Overview Cards Single-Writer Helpers (`/navigation.overview`, zero `ui_placements` writes) ──

/** Project the 4 built-in Overview cards directly from `overview-cards.ts` prefs without touching `ui_placements`. */
export function resolveOverviewWorkbenchRegion(
  region: WorkbenchRegionDef,
  prefs: readonly OverviewEntry[],
): ResolvedWorkbenchRegion {
  const arranged = arrangeOverview([], prefs).filter((item): item is ArrangedSection => !("card" in item));
  const catalogById = new Map<string, WorkbenchItemDef>(region.items.map((item) => [item.id as string, item]));
  const items: ResolvedWorkbenchItem[] = [];
  for (const entry of arranged) {
    const id = OVERVIEW_PLACEMENT_ID_BY_SECTION[entry.section];
    const catalogItem = catalogById.get(id);
    if (!catalogItem) continue;
    items.push({
      item: catalogItem,
      visibility: entry.hidden ? "hidden" : "pinned",
      source: "live",
      overridden: entry.hidden,
    });
  }
  const modified = arranged.some((entry, idx) => entry.section !== SECTIONS[idx] || entry.hidden);
  return {
    region,
    items,
    limit: undefined,
    variant: region.variants[0]?.id ?? "default",
    offeredVariants: [],
    hubBacked: false,
    modified,
    liveEntryIds: [],
  };
}

/** Toggle visibility of one built-in Overview card while preserving all unedited extension cards and unknown sections. */
export function buildOverviewVisibilityPrefs(
  prefs: readonly OverviewEntry[],
  section: SectionId,
  hidden: boolean,
): OverviewEntry[] {
  const arranged = arrangeOverview([], prefs);
  const nextList = changeEntry(entriesOf(arranged), sectionKey(section), { hidden });
  return written(arranged, nextList, prefs);
}

/** Step one built-in Overview card earlier (-1) or later (+1) while preserving unedited entries. */
export function buildOverviewStepPrefs(
  prefs: readonly OverviewEntry[],
  section: SectionId,
  delta: -1 | 1,
): OverviewEntry[] {
  const arranged = arrangeOverview([], prefs);
  const nextList = moveEntry(entriesOf(arranged), sectionKey(section), delta);
  return written(arranged, nextList, prefs);
}

/** Move one built-in Overview card before or after another while preserving unedited entries. */
export function buildOverviewMovePrefs(
  prefs: readonly OverviewEntry[],
  from: SectionId,
  to: SectionId,
  position: "before" | "after",
): OverviewEntry[] {
  if (from === to) return [...prefs];
  const arranged = arrangeOverview([], prefs);
  const current = entriesOf(arranged);
  const fromKey = sectionKey(from);
  const toKey = sectionKey(to);
  const fromIdx = current.findIndex((entry) => entryKey(entry) === fromKey);
  const toIdx = current.findIndex((entry) => entryKey(entry) === toKey);
  if (fromIdx < 0 || toIdx < 0) return [...prefs];
  const moved = current[fromIdx]!;
  const rest = current.filter((_, idx) => idx !== fromIdx);
  const insertAt = rest.findIndex((entry) => entryKey(entry) === toKey) + (position === "after" ? 1 : 0);
  rest.splice(insertAt, 0, moved);
  return written(arranged, rest, prefs);
}

/** Reset the 4 built-in Overview cards to default order and visibility while preserving any unedited extension cards or unknown sections. */
export function buildOverviewResetPrefs(prefs: readonly OverviewEntry[]): OverviewEntry[] {
  return prefs.filter((entry) => !isSection(entry) || !(SECTIONS as readonly string[]).includes(entry.section));
}
