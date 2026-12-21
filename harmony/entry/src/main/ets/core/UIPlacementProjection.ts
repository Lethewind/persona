import { parseUIPlacementVisibility, UIPLACEMENT_VISIBILITIES } from '../models/UIPlacementsWire';
import type { UIPlacementAdoptRecommendation, UIPlacementBucket, UIPlacementConfirmation, UIPlacementEntry, UIPlacementEntryChoices, UIPlacementID, UIPlacementLayout, UIPlacementOp, UIPlacementPatch,
  UIPlacementPreset, UIPlacementPresetID, UIPlacementRecommendation, UIPlacementRegionID, UIPlacementRevision, UIPlacementScope, UIPlacementTarget, UIPlacementUndoGroupedAdoption,
  UIPlacementVariantID, UIPlacementVisibility } from '../models/UIPlacementsWire';
import type { UIPlacementEditorStatus } from './UIPlacementReads';
import type { UIPlacementRead } from './UIPlacementsLegacyCompat';

export type UIPlacementFormFactor = 'compact' | 'regular';

export function harmonyPlacementScope(formFactor: UIPlacementFormFactor): string {
  return 'harmony:' + formFactor;
}

export interface UIPlacementRegion {
  id: UIPlacementRegionID;
  entries: readonly UIPlacementID[];
  variants: readonly UIPlacementVariantID[];
}

export interface ProjectedPlacementBucket extends UIPlacementBucket {
  entry_choices?: UIPlacementEntryChoices[];
}

function layers(sheet: readonly UIPlacementBucket[], region: UIPlacementRegionID, scopes: readonly string[]): UIPlacementBucket[] {
  const result: UIPlacementBucket[] = [];
  for (const scope of scopes) {
    const layer = sheet.find((bucket: UIPlacementBucket) => bucket?.scope === scope && bucket.region_id === region);
    if (layer) result.push(layer);
  }
  return result;
}

// A partial order moves only the named entries, leaving the other slots in place.
function applyOrder(ids: string[], order: readonly string[]): string[] {
  const available = new Set(ids);
  const ranked = new Set(order.filter((id: string) => available.has(id)));
  const ordered = Array.from(ranked);
  let index = 0;
  return ids.map((id: string) => ranked.has(id) ? ordered[index++] : id);
}

function combine(region: UIPlacementRegion, scope: string, buckets: UIPlacementBucket[]): UIPlacementBucket {
  const byId = new Map<UIPlacementID, UIPlacementEntry>();
  const result: UIPlacementBucket = { region_id: region.id, scope, entries: [] };
  for (const bucket of buckets) {
    for (const entry of Array.isArray(bucket.entries) ? bucket.entries : []) {
      if (!entry || !region.entries.includes(entry.id)) continue;
      let accepted = byId.get(entry.id);
      if (!accepted) {
        accepted = { id: entry.id };
        byId.set(entry.id, accepted);
      }
      if (Array.isArray(entry.binding?.hosts)) accepted.binding = entry.binding;
      if (entry.slot !== undefined) accepted.slot = entry.slot;
      if (entry.variant !== undefined) accepted.variant = entry.variant;
      if (entry.visibility !== undefined) {
        const visibility = parseUIPlacementVisibility(entry.visibility);
        if (typeof visibility === 'string') accepted.visibility = visibility;
      }
    }
    if (bucket.limit !== undefined && Number.isInteger(bucket.limit) && bucket.limit >= 0) result.limit = bucket.limit;
    if (bucket.variant !== undefined && region.variants.includes(bucket.variant)) result.variant = bucket.variant;
  }

  let ids = Array.from(byId.keys());
  for (const bucket of buckets) {
    if (Array.isArray(bucket.order)) ids = applyOrder(ids, bucket.order);
  }
  result.entries = ids.map((id: UIPlacementID) => byId.get(id)!);
  return result;
}

export function resolveUIPlacementBuckets(region: UIPlacementRegion, formFactor: UIPlacementFormFactor,
  baseline: readonly UIPlacementBucket[], overrides: readonly UIPlacementBucket[] = []): UIPlacementBucket {
  const clientScope = harmonyPlacementScope(formFactor);
  const scopes = ['global', formFactor, clientScope];
  return combine(region, clientScope, [
    ...layers(baseline, region.id, scopes),
    ...layers(overrides, region.id, scopes),
  ]);
}

/** The recommendation supplies current availability. Presentation leaves come from the accepted layout. */
export function projectUIPlacements(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
  region: UIPlacementRegion, formFactor: UIPlacementFormFactor): ProjectedPlacementBucket {
  const accepted: ProjectedPlacementBucket = resolveUIPlacementBuckets(region, formFactor, layout.baseline, layout.overrides);
  const active = resolveUIPlacementBuckets(region, formFactor, recommendation.baseline);
  const entries: UIPlacementEntry[] = [];
  for (const entry of accepted.entries ?? []) {
    const binding = entry.binding;
    if (!entry.visibility || !binding?.hosts.includes('harmony')) continue;
    const available = active.entries?.find((candidate: UIPlacementEntry) => candidate.id === entry.id);
    if (!available?.binding?.hosts.includes('harmony')) continue;
    entry.binding = { group: binding.group, hosts: ['harmony'] };
    entries.push(entry);
  }
  accepted.entries = entries;
  if (Array.isArray(recommendation.entry_choices)) {
    const byId = new Map<UIPlacementID, UIPlacementEntryChoices>();
    for (const scope of ['global', formFactor, accepted.scope]) {
      for (const choice of recommendation.entry_choices) {
        if (choice.scope !== scope || choice.region_id !== region.id || !hasHarmonyBinding(entryIn(active, choice.id))) continue;
        let merged = byId.get(choice.id);
        if (!merged) {
          merged = { scope: accepted.scope, region_id: region.id, id: choice.id };
          byId.set(choice.id, merged);
        }
        if (choice.slots !== undefined) merged.slots = choice.slots;
        if (choice.variants !== undefined) merged.variants = choice.variants;
        if (choice.visibilities !== undefined) merged.visibilities = choice.visibilities;
      }
    }
    accepted.entry_choices = Array.from(byId.values());
  }
  return accepted;
}

export type UIPlacementChoice = UIPlacementVisibility | 'restore';

export interface UIPlacementOption {
  id: UIPlacementID;
  label: string;
  defaultVisibility: UIPlacementVisibility;
  // An existing native menu can predate its first accepted Hub binding.
  unboundVisibility?: UIPlacementVisibility;
  fixedOrder?: boolean;
  menuOnly?: boolean;
}

export interface UIPlacementRow {
  region: UIPlacementRegion;
  id: UIPlacementID;
  label: string;
  visibility: UIPlacementVisibility;
  canEdit: boolean;
  canRestore: boolean;
  menuOnly?: boolean;
  moveUp?: UIPlacementID;
  moveDown?: UIPlacementID;
}

export interface NativePlacementActions {
  visibility: Map<UIPlacementID, UIPlacementVisibility>;
  edited: Set<UIPlacementID>;
  orders: UIPlacementID[][];
  presentation?: ProjectedPlacementBucket;
}

/** Use the bundled positions until the Hub accepts a binding. Native order stays until an order leaf is accepted. */
export function nativePlacementActions(read: UIPlacementRead | undefined, region: UIPlacementRegion,
  formFactor: UIPlacementFormFactor, options: readonly UIPlacementOption[], pinOnlyOnEdit: boolean): NativePlacementActions {
  const visibility = new Map<UIPlacementID, UIPlacementVisibility>();
  for (const option of options) visibility.set(option.id, option.unboundVisibility ?? option.defaultVisibility);
  const edited = new Set<UIPlacementID>();
  const orders: UIPlacementID[][] = [];
  if (!read) return { visibility, edited, orders };
  const projected = projectUIPlacements(read.layout, read.recommendation, region, formFactor);
  const overrides = resolveUIPlacementBuckets(region, formFactor, [], read.layout.overrides);
  for (const entry of projected.entries ?? []) {
    if (hasVisibilityOverride(overrides, entry.id)) edited.add(entry.id);
    // A Web baseline can already pin a message action when HarmonyOS adopts only its binding.
    if (pinOnlyOnEdit && entry.visibility === 'pinned' && visibility.get(entry.id) === 'more' && !edited.has(entry.id)) continue;
    if (entry.visibility) visibility.set(entry.id, entry.visibility);
  }
  const scopes = ['global', formFactor, harmonyPlacementScope(formFactor)];
  for (const bucket of [...layers(read.layout.baseline, region.id, scopes), ...layers(read.layout.overrides, region.id, scopes)]) {
    if (Array.isArray(bucket.order)) {
      const available = bucket.order.filter((id: UIPlacementID) => entryIn(projected, id) !== undefined);
      if (available.length > 1) orders.push(available);
    }
  }
  return { visibility, edited, orders, presentation: read.entryPresentation ? projected : undefined };
}

export function nativeActionOrder(ids: string[], layout: NativePlacementActions): string[] {
  for (const order of layout.orders) ids = applyOrder(ids, order);
  return ids;
}

function hasHarmonyBinding(entry: UIPlacementEntry | undefined): boolean {
  return entry?.binding?.hosts.includes('harmony') === true;
}

export function entryIn(bucket: UIPlacementBucket | undefined, id: UIPlacementID): UIPlacementEntry | undefined {
  return Array.isArray(bucket?.entries) ? bucket.entries.find((entry: UIPlacementEntry) => entry?.id === id) : undefined;
}

export function scopedOverride(read: UIPlacementRead, region: UIPlacementRegion, formFactor: UIPlacementFormFactor): UIPlacementBucket | undefined {
  return read.layout.overrides.find((bucket: UIPlacementBucket) =>
    bucket?.scope === harmonyPlacementScope(formFactor) && bucket.region_id === region.id);
}

function hasVisibilityOverride(bucket: UIPlacementBucket | undefined, id: UIPlacementID): boolean {
  const visibility = entryIn(bucket, id)?.visibility;
  return visibility !== undefined && typeof parseUIPlacementVisibility(visibility) === 'string';
}

export function placementEditorWritable(status: UIPlacementEditorStatus): boolean {
  return status === 'ready' || status === 'conflict' || status === 'failed';
}

export function harmonyPlacementRows(read: UIPlacementRead | undefined, region: UIPlacementRegion, formFactor: UIPlacementFormFactor,
  status: UIPlacementEditorStatus, options: readonly UIPlacementOption[], native?: NativePlacementActions): UIPlacementRow[] {
  const projected = read && !native ? projectUIPlacements(read.layout, read.recommendation, region, formFactor) : undefined;
  const recommended = read ? resolveUIPlacementBuckets(region, formFactor, read.recommendation.baseline) : undefined;
  const override = read ? scopedOverride(read, region, formFactor) : undefined;
  const writable = !!read?.recommendation.digest && placementEditorWritable(status);
  const ids = options.map((option: UIPlacementOption) => option.id);
  const ordered = native ? nativeActionOrder(ids, native) : applyOrder(ids, (projected?.entries ?? []).map((entry: UIPlacementEntry) => entry.id));
  const byID = new Map(options.map((option: UIPlacementOption): [UIPlacementID, UIPlacementOption] => [option.id, option]));
  const last = new Map<UIPlacementVisibility, UIPlacementRow>();
  return ordered.map((id: UIPlacementID): UIPlacementRow => {
    const option = byID.get(id)!;
    const canEdit = writable && hasHarmonyBinding(entryIn(recommended, option.id));
    const visibility = native?.visibility.get(id) ?? entryIn(projected, id)?.visibility ?? option.defaultVisibility;
    const row: UIPlacementRow = {
      region, id, label: option.label, visibility, canEdit, canRestore: canEdit && hasVisibilityOverride(override, id),
    };
    if (option.menuOnly) row.menuOnly = true;
    if (!option.fixedOrder && (visibility === 'pinned' || (native && visibility === 'more')) &&
      hasHarmonyBinding(entryIn(recommended, id))) {
      const previous = last.get(visibility);
      if (previous) {
        row.moveUp = previous.id;
        previous.moveDown = id;
      }
      last.set(visibility, row);
    }
    return row;
  });
}

export function placementMovePatch(read: UIPlacementRead, formFactor: UIPlacementFormFactor,
  row: UIPlacementRow, delta: -1 | 1): UIPlacementPatch | undefined {
  const neighbor = delta < 0 ? row.moveUp : row.moveDown;
  if (!row.canEdit || !neighbor) return undefined;
  const target: UIPlacementTarget = {
    scope: harmonyPlacementScope(formFactor), region_id: row.region.id, id: delta < 0 ? row.id : neighbor,
  };
  const anchor: UIPlacementTarget = { ...target, id: delta < 0 ? neighbor : row.id };
  const operations = placementBindingOperations(read, row.region, formFactor, target, row.visibility);
  operations.push(...placementBindingOperations(read, row.region, formFactor, anchor, row.visibility));
  operations.push({ op: 'move_before', target, before_id: anchor.id! });
  return { owner: read.layout.owner, revision: read.layout.revision, operations };
}

export function placementResetPatch(read: UIPlacementRead, region: UIPlacementRegion,
  formFactor: UIPlacementFormFactor): UIPlacementPatch | undefined {
  const overrides = scopedOverride(read, region, formFactor);
  if (!overrides || !read.recommendation.digest) return undefined;
  const recommended = resolveUIPlacementBuckets(region, formFactor, read.recommendation.baseline);
  const scope = harmonyPlacementScope(formFactor);
  const operations: UIPlacementOp[] = [];
  for (const id of region.entries) {
    if (!hasHarmonyBinding(entryIn(recommended, id))) continue;
    const target: UIPlacementTarget = { scope, region_id: region.id, id };
    if (hasVisibilityOverride(overrides, id)) operations.push({ op: 'clear_override', target, leaf: 'visibility' });
    if (overrides.order?.includes(id)) operations.push({ op: 'clear_override', target, leaf: 'order' });
  }
  if (overrides.limit !== undefined && recommended.entries?.some(hasHarmonyBinding)) {
    operations.push({ op: 'clear_override', target: { scope, region_id: region.id }, leaf: 'limit' });
  }
  // The placement protocol caps a transaction at 64 operations. Large prompt libraries can need another transaction.
  return operations.length ? { owner: read.layout.owner, revision: read.layout.revision, operations: operations.slice(0, 64) } : undefined;
}

export function placementBindingOperations(read: UIPlacementRead, region: UIPlacementRegion, formFactor: UIPlacementFormFactor,
  target: UIPlacementTarget, adoptVisibility?: UIPlacementVisibility): UIPlacementOp[] {
  const accepted = resolveUIPlacementBuckets(region, formFactor, read.layout.baseline, read.layout.overrides);
  const entry = entryIn(accepted, target.id!);
  if (hasHarmonyBinding(entry)) return [];
  const confirmed: UIPlacementConfirmation[] = [{ target, leaf: 'binding' }];
  if (adoptVisibility && entry?.visibility !== undefined && entry.visibility !== adoptVisibility) {
    confirmed.push({ target, leaf: 'visibility' });
  }
  return [{ op: 'adopt_recommendation', revision: read.layout.revision, recommendation_digest: read.recommendation.digest, confirmed }];
}

export function placementVisibilityPatch(read: UIPlacementRead, region: UIPlacementRegion, formFactor: UIPlacementFormFactor,
  id: UIPlacementID, choice: UIPlacementChoice, adoptNativeDefault: boolean = false): UIPlacementPatch | undefined {
  const recommended = resolveUIPlacementBuckets(region, formFactor, read.recommendation.baseline);
  const recommendation = entryIn(recommended, id);
  if (!read.recommendation.digest || !hasHarmonyBinding(recommendation)) return undefined;
  const target: UIPlacementTarget = { scope: harmonyPlacementScope(formFactor), region_id: region.id, id };
  const revision = read.layout.revision;
  const operations: UIPlacementOp[] = [];
  if (choice === 'restore') {
    if (!hasVisibilityOverride(scopedOverride(read, region, formFactor), id)) return undefined;
    operations.push({ op: 'clear_override', target, leaf: 'visibility' });
  } else {
    operations.push(...placementBindingOperations(read, region, formFactor, target, adoptNativeDefault ? recommendation?.visibility : undefined));
    operations.push({ op: 'set_visibility', target, visibility: choice });
  }
  return { owner: read.layout.owner, revision, operations };
}

export const COMPACT_FOCUS_PRESET_ID: UIPlacementPresetID = 'compact_focus';

// Product-wide switches that always write to `global` when applied by a preset (matches server presets.go).
const PRESET_GLOBAL_ENTRY_IDS: ReadonlySet<string> = new Set<string>([
  'core/message.background-activity',
]);

export interface HarmonyPresetChange {
  /** Stable key, e.g. `${regionId}:${entryId ?? ''}:${leaf}`. */
  key: string;
  regionId: UIPlacementRegionID;
  entryId?: UIPlacementID;
  leaf: 'visibility' | 'limit';
  /** Scope where this leaf is written (`global` for the product switch; the Harmony client scope otherwise). */
  targetScope: UIPlacementScope;
  isGlobalProductSwitch: boolean;
  currentValue: string | undefined;
  targetValue: string;
  /** True when an exact-scope or ancestor-scope user override already customizes this leaf. */
  overwritesUserOverride: boolean;
  /** True when the entry is not yet accepted with a Harmony binding and needs a same-batch adoption. */
  requiresBindingAdoption: boolean;
}

export interface HarmonyPresetApplyPlan {
  available: boolean;
  // True when the catalog is known but every supported leaf already matches, so no empty PATCH is sent.
  noop: boolean;
  presetId: UIPlacementPresetID;
  scope: UIPlacementScope;
  revision: UIPlacementRevision;
  changes: HarmonyPresetChange[];
  operations: UIPlacementOp[];
  overrideCount: number;
  globalChangeCount: number;
}

// Scope precedence for a leaf: global, then the form-factor sheet, then the Harmony client sheet.
function presetScopeLayers(scope: UIPlacementScope, formFactor: UIPlacementFormFactor): string[] {
  if (scope === 'global') return ['global'];
  return ['global', formFactor, scope];
}

// Baseline first then overrides, each through global -> form factor -> client scope, matching the
// precedence of resolveUIPlacementBuckets.
function presetOrderedBuckets(read: UIPlacementRead, regionId: UIPlacementRegionID,
  layers: readonly string[]): UIPlacementBucket[] {
  const result: UIPlacementBucket[] = [];
  const sheets: readonly UIPlacementBucket[][] = [read.layout.baseline, read.layout.overrides];
  for (const sheet of sheets) {
    for (const scope of layers) {
      const bucket = sheet.find((candidate: UIPlacementBucket) =>
        candidate?.scope === scope && candidate.region_id === regionId);
      if (bucket) result.push(bucket);
    }
  }
  return result;
}

interface PresetMergedEntry {
  seen: boolean;
  visibility?: UIPlacementVisibility;
  hosts: string[];
}

// Merge one entry across the ordered sheets. A later explicit visibility wins; a later binding replaces
// the host list, mirroring combine().
function presetMergedEntry(buckets: readonly UIPlacementBucket[], entryId: UIPlacementID): PresetMergedEntry {
  let visibility: UIPlacementVisibility | undefined;
  let hosts: string[] = [];
  let seen = false;
  for (const bucket of buckets) {
    const entry = entryIn(bucket, entryId);
    if (!entry) continue;
    seen = true;
    if (entry.binding !== undefined && Array.isArray(entry.binding.hosts)) hosts = entry.binding.hosts;
    if (entry.visibility !== undefined) {
      const parsed = parseUIPlacementVisibility(entry.visibility);
      if (typeof parsed === 'string') visibility = parsed;
    }
  }
  return { seen, visibility, hosts };
}

function presetEffectiveLimit(buckets: readonly UIPlacementBucket[]): number | undefined {
  let limit: number | undefined;
  for (const bucket of buckets) {
    if (bucket.limit !== undefined && Number.isInteger(bucket.limit) && bucket.limit >= 0) limit = bucket.limit;
  }
  return limit;
}

function presetRecommendationRegionDefined(read: UIPlacementRead, regionId: UIPlacementRegionID,
  layers: readonly string[]): boolean {
  return read.recommendation.baseline.some((bucket: UIPlacementBucket) =>
    layers.includes(bucket.scope) && bucket.region_id === regionId);
}

// Merge the recommendation entry across the relevant scope layers so the host gate sees the catalog.
function presetRecommendationHosts(read: UIPlacementRead, regionId: UIPlacementRegionID,
  entryId: UIPlacementID, layers: readonly string[]): string[] | undefined {
  let hosts: string[] | undefined;
  for (const scope of layers) {
    for (const bucket of read.recommendation.baseline) {
      if (bucket.scope !== scope || bucket.region_id !== regionId) continue;
      const entry = entryIn(bucket, entryId);
      if (entry?.binding !== undefined && Array.isArray(entry.binding.hosts)) hosts = entry.binding.hosts;
    }
  }
  return hosts;
}

// Entry choices are merged in scope precedence order; a present visibilities list constrains the target.
function presetVisibilityAllowed(read: UIPlacementRead, regionId: UIPlacementRegionID, entryId: UIPlacementID,
  visibility: UIPlacementVisibility, layers: readonly string[]): boolean {
  const choices = read.recommendation.entry_choices;
  if (!Array.isArray(choices)) return true;
  let allowed: UIPlacementVisibility[] | undefined;
  for (const scope of layers) {
    for (const choice of choices as UIPlacementEntryChoices[]) {
      if (choice.scope !== scope || choice.region_id !== regionId || choice.id !== entryId) continue;
      if (Array.isArray(choice.visibilities)) allowed = choice.visibilities;
    }
  }
  return allowed === undefined || allowed.includes(visibility);
}

function presetHasLimitOverride(read: UIPlacementRead, regionId: UIPlacementRegionID,
  layers: readonly string[]): boolean {
  return read.layout.overrides.some((bucket: UIPlacementBucket) =>
    bucket.region_id === regionId && layers.includes(bucket.scope) && bucket.limit !== undefined);
}

function presetHasVisibilityOverride(read: UIPlacementRead, regionId: UIPlacementRegionID,
  entryId: UIPlacementID, layers: readonly string[]): boolean {
  return read.layout.overrides.some((bucket: UIPlacementBucket) => {
    if (bucket.region_id !== regionId || !layers.includes(bucket.scope) || !Array.isArray(bucket.entries)) return false;
    return bucket.entries.some((entry: UIPlacementEntry) => {
      if (entry.id !== entryId || entry.visibility === undefined) return false;
      return typeof parseUIPlacementVisibility(entry.visibility) === 'string';
    });
  });
}

// Non-global layers (the form-factor sheet and the Harmony client sheet) that carry an explicit user
// visibility override for one entry. A global product switch written at `global` can be shadowed on a
// device by exactly these narrower overrides, so the preset batch must clear them.
function presetNarrowVisibilityOverrideScopes(read: UIPlacementRead, regionId: UIPlacementRegionID,
  entryId: UIPlacementID, clientLayers: readonly string[]): string[] {
  const scopes: string[] = [];
  for (const scope of clientLayers) {
    if (scope === 'global') continue;
    const hasOverride = read.layout.overrides.some((bucket: UIPlacementBucket) => {
      if (bucket.scope !== scope || bucket.region_id !== regionId || !Array.isArray(bucket.entries)) return false;
      return bucket.entries.some((entry: UIPlacementEntry) => {
        if (entry.id !== entryId || entry.visibility === undefined) return false;
        return typeof parseUIPlacementVisibility(entry.visibility) === 'string';
      });
    });
    if (hasOverride) scopes.push(scope);
  }
  return scopes;
}

/**
 * Plan the real leaf diff and a single atomic PATCH for a server-advertised preset (default compact_focus)
 * at the current HarmonyOS client scope.
 * - Older Hubs without `presets`, or a request for an unknown preset id, return `available: false` with no ops.
 * - `core/message.background-activity` always writes `global`; every other leaf writes `harmony:<formFactor>`.
 * - Leaves the Harmony host does not register, or that entry choices forbid, are filtered out.
 * - An entry not yet accepted with a Harmony binding gets one `adopt_recommendation` confirmation prepended.
 * - When every supported leaf already matches, operations are empty so no empty PATCH is sent.
 */
export function planPresetApply(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  presetId: UIPlacementPresetID = COMPACT_FOCUS_PRESET_ID): HarmonyPresetApplyPlan {
  const targetScope = harmonyPlacementScope(formFactor);
  const unavailable: HarmonyPresetApplyPlan = {
    available: false, noop: false, presetId, scope: targetScope,
    revision: read ? read.layout.revision : '', changes: [], operations: [],
    overrideCount: 0, globalChangeCount: 0,
  };
  if (!read) return unavailable;
  const preset: UIPlacementPreset | undefined = read.recommendation.presets?.find(
    (item: UIPlacementPreset) => item.id === presetId);
  if (!preset || !Array.isArray(preset.overrides)) return unavailable;

  const clientLayers = presetScopeLayers(targetScope, formFactor);
  const changes: HarmonyPresetChange[] = [];
  const leafOperations: UIPlacementOp[] = [];
  const confirmations: UIPlacementConfirmation[] = [];

  for (const presetBucket of preset.overrides) {
    if (!presetBucket || typeof presetBucket.region_id !== 'string') continue;
    const regionId: UIPlacementRegionID = presetBucket.region_id;

    if (presetBucket.limit !== undefined && Number.isInteger(presetBucket.limit) && presetBucket.limit >= 0 &&
      presetRecommendationRegionDefined(read, regionId, clientLayers)) {
      const currentLimit = presetEffectiveLimit(presetOrderedBuckets(read, regionId, clientLayers));
      if (currentLimit !== presetBucket.limit) {
        changes.push({
          key: regionId + '::limit',
          regionId, leaf: 'limit', targetScope, isGlobalProductSwitch: false,
          currentValue: currentLimit !== undefined ? String(currentLimit) : undefined,
          targetValue: String(presetBucket.limit),
          overwritesUserOverride: presetHasLimitOverride(read, regionId, clientLayers),
          requiresBindingAdoption: false,
        });
        leafOperations.push({ op: 'set_limit', target: { scope: targetScope, region_id: regionId },
          limit: presetBucket.limit });
      }
    }

    const presetEntries: UIPlacementEntry[] = Array.isArray(presetBucket.entries) ? presetBucket.entries : [];
    for (const presetEntry of presetEntries) {
      const targetVisibility = presetEntry.visibility;
      if (targetVisibility === undefined || !UIPLACEMENT_VISIBILITIES.includes(targetVisibility)) continue;
      const visibility: UIPlacementVisibility = targetVisibility;
      const entryId: UIPlacementID = presetEntry.id;
      const isGlobalSwitch = PRESET_GLOBAL_ENTRY_IDS.has(entryId);

      // Host registration and visibility choices are merged across every layer the client can resolve;
      // the recommendation may be catalogued at global or at a narrower sheet.
      const recHosts = presetRecommendationHosts(read, regionId, entryId, clientLayers);
      if (!recHosts || !recHosts.includes('harmony')) continue;
      if (!presetVisibilityAllowed(read, regionId, entryId, visibility, clientLayers)) continue;

      if (!isGlobalSwitch) {
        const current = presetMergedEntry(presetOrderedBuckets(read, regionId, clientLayers), entryId);
        const adopted = current.seen && current.hosts.includes('harmony');
        if (adopted && current.visibility === visibility) continue;

        if (!adopted) {
          confirmations.push({ target: { scope: targetScope, region_id: regionId, id: entryId }, leaf: 'binding' });
        }
        changes.push({
          key: regionId + ':' + entryId + ':visibility',
          regionId, entryId, leaf: 'visibility', targetScope,
          isGlobalProductSwitch: false,
          currentValue: current.visibility, targetValue: visibility,
          overwritesUserOverride: presetHasVisibilityOverride(read, regionId, entryId, clientLayers),
          requiresBindingAdoption: !adopted,
        });
        leafOperations.push({
          op: 'set_visibility',
          target: { scope: targetScope, region_id: regionId, id: entryId },
          visibility,
        });
        continue;
      }

      // Product-wide switch: the value is written at `global`, but the device sees the effective merge
      // of global -> form factor -> Harmony scope. A narrower explicit visibility override shadows the
      // global write, so the batch must both set global and clear every shadowing narrow override.
      const targetCurrent = presetMergedEntry(presetOrderedBuckets(read, regionId, clientLayers), entryId);
      const globalCurrent = presetMergedEntry(presetOrderedBuckets(read, regionId, ['global']), entryId);
      // The server accepts a global set_visibility only when the global layer itself carries the binding;
      // a binding that exists solely at a narrow scope does not satisfy that gate.
      const globalBound = globalCurrent.seen && globalCurrent.hosts.includes('harmony');
      const targetAdopted = targetCurrent.seen && targetCurrent.hosts.includes('harmony');
      const narrowOverrideScopes = presetNarrowVisibilityOverrideScopes(read, regionId, entryId, clientLayers);
      const narrowShadowsGlobal = globalCurrent.visibility !== visibility && narrowOverrideScopes.length > 0;
      const needsApply = !targetAdopted || targetCurrent.visibility !== visibility || narrowShadowsGlobal;
      if (!needsApply) continue;

      if (!globalBound) {
        confirmations.push({ target: { scope: 'global', region_id: regionId, id: entryId }, leaf: 'binding' });
      }
      changes.push({
        key: regionId + ':' + entryId + ':visibility',
        regionId, entryId, leaf: 'visibility', targetScope: 'global',
        isGlobalProductSwitch: true,
        currentValue: targetCurrent.visibility, targetValue: visibility,
        overwritesUserOverride: presetHasVisibilityOverride(read, regionId, entryId, clientLayers),
        requiresBindingAdoption: !globalBound,
      });
      leafOperations.push({
        op: 'set_visibility',
        target: { scope: 'global', region_id: regionId, id: entryId },
        visibility,
      });
      // Only narrower *overrides* need clearing. Both resolveUIPlacementBuckets and the server
      // (uiplacements view.go Layout.effective) concatenate every baseline layer first and every
      // override layer afterwards, so the global set_visibility below lands in the override sheet and
      // is applied after - and therefore outranks - even a narrower form-factor/client baseline. A
      // narrow baseline alone is already shadowed by this global override; clear_override cannot
      // remove baseline entries anyway.
      for (const narrowScope of narrowOverrideScopes) {
        leafOperations.push({
          op: 'clear_override',
          target: { scope: narrowScope, region_id: regionId, id: entryId },
          leaf: 'visibility',
        });
      }
    }
  }

  const operations: UIPlacementOp[] = [];
  if (confirmations.length > 0) {
    const adopt: UIPlacementAdoptRecommendation = {
      op: 'adopt_recommendation',
      revision: read.layout.revision,
      recommendation_digest: read.recommendation.digest,
      confirmed: confirmations,
    };
    operations.push(adopt);
  }
  for (const operation of leafOperations) operations.push(operation);

  return {
    available: true,
    noop: changes.length === 0,
    presetId,
    scope: targetScope,
    revision: read.layout.revision,
    changes,
    operations,
    overrideCount: changes.filter((change: HarmonyPresetChange) => change.overwritesUserOverride).length,
    globalChangeCount: changes.filter((change: HarmonyPresetChange) => change.isGlobalProductSwitch).length,
  };
}

// Build the single-step protected undo. It carries only the revision and never a preset_id: the server
// restores the exact pre-preset image from its side and rejects any concurrent revision mismatch.
export function protectedUndoPatch(read: UIPlacementRead | undefined): UIPlacementPatch | undefined {
  const marker = read?.protectedUndo;
  if (!read || !marker || marker.revision !== read.layout.revision) return undefined;
  const operation: UIPlacementUndoGroupedAdoption = { op: 'undo_grouped_adoption', revision: marker.revision };
  return { owner: read.layout.owner, revision: marker.revision, operations: [operation] };
}
