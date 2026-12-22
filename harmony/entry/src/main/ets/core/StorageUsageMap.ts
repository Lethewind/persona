/**
 * Pure TypeScript Machine Disk Storage Usage Map helpers aligned with
 * `apple/Packages/PersonaWire/Sources/PersonaWire/MachineUsageMap.swift`,
 * `apple/Shared/APIClient.swift` (`storageUsage`),
 * `apple/Persona/Views/Machines/UsageMapModel.swift`, and
 * `server/internal/devices/usagemap.go`.
 * Zero ArkUI dependencies so host `node --test` suites can import directly.
 */

export type StorageUsageKind = 'root' | 'group' | 'dir' | 'file' | 'app' | 'mount' | 'other' | 'free' | 'unmeasured';
export type StorageUsageCategory = 'apps' | 'personal' | 'appdata' | 'cache' | 'system' | 'free' | 'other';
export type StorageUsageState = 'scanning' | 'ready';
export type StorageUsageErrorKind =
  | 'node_outdated'
  | 'machine_offline'
  | 'read_only'
  | 'unsupported'
  | 'deadline'
  | 'failed';

export interface StorageUsageVolume {
  readonly mount: string;
  readonly total_bytes: number;
  readonly used_bytes: number;
  readonly free_bytes: number;
}

export interface StorageUsageApp {
  readonly bundle_id: string;
  readonly version: string;
}

export interface StorageUsageNode {
  readonly id: string;
  readonly name: string;
  readonly path: string;
  readonly display: string;
  readonly kind: StorageUsageKind;
  readonly key: string;
  readonly category: StorageUsageCategory;
  readonly bytes: number;
  readonly items: number;
  readonly used_at: number;
  readonly has_children: boolean;
  readonly partial: boolean;
  readonly children: StorageUsageNode[];
  readonly can_trash: boolean;
  readonly can_offload: boolean;
  readonly refusal: string;
  readonly cache_id: string;
  readonly cache_in_use: boolean;
  readonly app: StorageUsageApp | null;
}

export interface StorageUsageReport {
  readonly machine_id: string;
  readonly at: number;
  readonly os: string;
  readonly path: string;
  readonly state: StorageUsageState;
  readonly partial: boolean;
  readonly cached: boolean;
  readonly scanned_at: number;
  readonly duration_ms: number;
  readonly home: string;
  readonly volume: StorageUsageVolume | null;
  readonly node: StorageUsageNode;
}

export interface StorageUsageChildBar {
  readonly node: StorageUsageNode;
  readonly displayName: string;
  readonly fraction: number;
  readonly percentText: string;
  readonly sizeText: string;
  readonly zoomable: boolean;
}

export interface StorageBreadcrumb {
  readonly label: string;
  readonly path: string;
}

export interface StorageMachineRef {
  readonly id: string;
  readonly group: string;
  readonly manager: string;
  readonly title: string;
}

export interface StorageUsageErrorInfo {
  readonly kind: StorageUsageErrorKind;
  readonly retryable: boolean;
  readonly messageKey: string;
  readonly rawMessage: string;
}

const KNOWN_KINDS: readonly string[] = ['root', 'group', 'dir', 'file', 'app', 'mount', 'other', 'free', 'unmeasured'];
const KNOWN_CATEGORIES: readonly string[] = ['apps', 'personal', 'appdata', 'cache', 'system', 'free', 'other'];

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function str(rec: Record<string, Object>, key: string, fallback: string = ''): string {
  const v = rec[key];
  return typeof v === 'string' ? v : fallback;
}

function num(rec: Record<string, Object>, key: string, fallback: number = 0): number {
  const v = rec[key];
  return typeof v === 'number' && Number.isFinite(v) ? v : fallback;
}

function bool(rec: Record<string, Object>, key: string, fallback: boolean = false): boolean {
  const v = rec[key];
  return typeof v === 'boolean' ? v : fallback;
}

export function storageUsagePath(
  machineId: string,
  path: string = '',
  rescan: boolean = false,
  waitMs: number = 1500
): string {
  const cleanMachine = encodeURIComponent((machineId || '').trim());
  const safeWaitMs = Number.isFinite(waitMs) ? Math.max(0, Math.floor(waitMs)) : 1500;
  const params: string[] = [
    'path=' + encodeURIComponent(path || ''),
    'wait_ms=' + String(safeWaitMs)
  ];
  if (rescan) params.push('rescan=1');
  return '/api/v1/machines/' + cleanMachine + '/storage/usage?' + params.join('&');
}

function parseNode(raw: Object | undefined): StorageUsageNode {
  const rec = asRecord(raw);
  const rawKind = str(rec, 'kind', 'other');
  const kind = (KNOWN_KINDS.includes(rawKind) ? rawKind : 'other') as StorageUsageKind;
  const rawCategory = str(rec, 'category', 'other');
  const category = (KNOWN_CATEGORIES.includes(rawCategory) ? rawCategory : 'other') as StorageUsageCategory;
  const rawChildren = Array.isArray(rec['children']) ? (rec['children'] as Object[]) : [];
  const children: StorageUsageNode[] = [];
  for (const child of rawChildren) {
    children.push(parseNode(child));
  }
  const bytes = Math.max(0, num(rec, 'bytes', 0));
  const hasChildren = rec['has_children'] !== undefined
    ? bool(rec, 'has_children', false)
    : children.length > 0;
  const appRec = asRecord(rec['app']);
  const bundleId = str(appRec, 'bundle_id');
  const app: StorageUsageApp | null = bundleId
    ? { bundle_id: bundleId, version: str(appRec, 'version') }
    : null;
  return {
    id: str(rec, 'id'),
    name: str(rec, 'name'),
    path: str(rec, 'path'),
    display: str(rec, 'display'),
    kind,
    key: str(rec, 'key'),
    category,
    bytes,
    items: Math.max(0, Math.floor(num(rec, 'items', 0))),
    used_at: num(rec, 'used_at', 0),
    has_children: hasChildren,
    partial: bool(rec, 'partial', false),
    children,
    can_trash: bool(rec, 'can_trash', false),
    can_offload: bool(rec, 'can_offload', false),
    refusal: str(rec, 'refusal'),
    cache_id: str(rec, 'cache_id'),
    cache_in_use: bool(rec, 'cache_in_use', false),
    app
  };
}

export function parseStorageUsageReport(raw: Record<string, Object>): StorageUsageReport | null {
  const nodeRec = asRecord(raw['node']);
  if (!str(nodeRec, 'id') && !str(nodeRec, 'name') && !Array.isArray(nodeRec['children'])) {
    return null;
  }
  const volumeRaw = asRecord(raw['volume']);
  const hasVolume = typeof volumeRaw['total_bytes'] === 'number' && Number.isFinite(volumeRaw['total_bytes'] as number);
  const volume: StorageUsageVolume | null = hasVolume
    ? {
      mount: str(volumeRaw, 'mount', '/'),
      total_bytes: Math.max(0, num(volumeRaw, 'total_bytes', 0)),
      used_bytes: Math.max(0, num(volumeRaw, 'used_bytes', 0)),
      free_bytes: Math.max(0, num(volumeRaw, 'free_bytes', 0))
    }
    : null;
  const rawState = str(raw, 'state', 'ready');
  const state: StorageUsageState = rawState === 'scanning' ? 'scanning' : 'ready';
  return {
    machine_id: str(raw, 'machine_id'),
    at: num(raw, 'at', 0),
    os: str(raw, 'os'),
    path: str(raw, 'path'),
    state,
    partial: bool(raw, 'partial', false),
    cached: bool(raw, 'cached', false),
    scanned_at: num(raw, 'scanned_at', 0),
    duration_ms: num(raw, 'duration_ms', 0),
    home: str(raw, 'home'),
    volume,
    node: parseNode(nodeRec)
  };
}

export function classifyStorageUsageError(
  status: number,
  code: string = '',
  message: string = ''
): StorageUsageErrorInfo {
  const cleanCode = (code || '').trim();
  if (status === 409 && cleanCode === 'node_outdated' || cleanCode === 'node_outdated') {
    return {
      kind: 'node_outdated',
      retryable: false,
      messageKey: 'storage_map_error_node_outdated',
      rawMessage: message
    };
  }
  if (status === 503 || cleanCode === 'machine_offline') {
    return {
      kind: 'machine_offline',
      retryable: true,
      messageKey: 'storage_map_error_offline',
      rawMessage: message
    };
  }
  if (status === 403 || cleanCode === 'read_only') {
    return {
      kind: 'read_only',
      retryable: false,
      messageKey: 'storage_map_error_read_only',
      rawMessage: message
    };
  }
  if (status === 404) {
    return {
      kind: 'unsupported',
      retryable: false,
      messageKey: 'storage_map_error_unsupported',
      rawMessage: message
    };
  }
  if (status === 504 || cleanCode === 'deadline') {
    return {
      kind: 'deadline',
      retryable: true,
      messageKey: 'storage_map_error_deadline',
      rawMessage: message
    };
  }
  return {
    kind: 'failed',
    retryable: true,
    messageKey: 'storage_map_error_failed',
    rawMessage: message
  };
}

export function formatStorageBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '—';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let unit = 0;
  let value = bytes;
  while (unit < units.length - 1 && value >= 1024) {
    value /= 1024;
    unit++;
  }
  if (unit === 0) return String(Math.floor(value)) + ' B';
  const formatted = value >= 100 ? value.toFixed(0) : value >= 10 ? value.toFixed(1) : value.toFixed(2);
  return formatted + ' ' + units[unit];
}

export function isStorageNodeZoomable(node: StorageUsageNode): boolean {
  if (node.kind === 'app' || node.kind === 'file' || node.kind === 'free' || node.kind === 'unmeasured') {
    return false;
  }
  return node.children.length > 0 || (node.has_children && !!node.path);
}

export function storageFixedNameKey(node: StorageUsageNode): string {
  if (node.name) return '';
  switch (node.key) {
    case 'apps': return 'storage_map_box_apps';
    case 'home': return 'storage_map_box_personal';
    case 'appdata': return 'storage_map_box_appdata';
    case 'system': return 'storage_map_box_system';
    case 'free': return 'storage_map_box_free';
    case 'other': return 'storage_map_box_other';
    case 'unmeasured': return 'storage_map_box_unmeasured';
    case 'bundle': return 'storage_map_box_bundle';
    case 'cache': return 'storage_map_box_cache';
    case 'data': return 'storage_map_box_data';
    default: break;
  }
  if (node.kind === 'free') return 'storage_map_box_free';
  if (node.kind === 'other') return 'storage_map_box_other';
  if (node.kind === 'unmeasured') return 'storage_map_box_unmeasured';
  return '';
}

export function storageNodeFallbackName(node: StorageUsageNode, machineName: string): string {
  if (node.name) return node.name;
  if (node.kind === 'root') return machineName || node.id;
  if (node.path) {
    const clean = node.path.replace(/[\\/]+$/, '');
    const parts = clean.split(/[\\/]/).filter((p: string) => !!p);
    if (parts.length > 0) return parts[parts.length - 1];
  }
  return node.id;
}

export function storageCategoryLabelKey(category: StorageUsageCategory): string {
  switch (category) {
    case 'apps': return 'storage_map_box_apps';
    case 'personal': return 'storage_map_box_personal';
    case 'appdata': return 'storage_map_box_appdata';
    case 'cache': return 'storage_map_cat_cache';
    case 'system': return 'storage_map_box_system';
    case 'free': return 'storage_map_box_free';
    default: return 'storage_map_box_other';
  }
}

export function buildStorageChildBars(
  node: StorageUsageNode,
  machineName: string,
  resolveName: (node: StorageUsageNode) => string = (n: StorageUsageNode) => storageNodeFallbackName(n, machineName)
): StorageUsageChildBar[] {
  const sorted = node.children.slice().sort((a: StorageUsageNode, b: StorageUsageNode) => {
    if (b.bytes !== a.bytes) return b.bytes - a.bytes;
    return a.id.localeCompare(b.id);
  });
  let total = node.bytes;
  if (total <= 0) {
    total = sorted.reduce((sum: number, item: StorageUsageNode) => sum + item.bytes, 0);
  }
  return sorted.map((child: StorageUsageNode): StorageUsageChildBar => {
    const ratio = total > 0 ? Math.max(0, Math.min(1, child.bytes / total)) : 0;
    const pct = ratio * 100;
    const percentText = pct >= 10 ? Math.round(pct) + '%' : pct > 0 ? pct.toFixed(1) + '%' : '0%';
    return {
      node: child,
      displayName: resolveName(child),
      fraction: ratio,
      percentText,
      sizeText: formatStorageBytes(child.bytes),
      zoomable: isStorageNodeZoomable(child)
    };
  });
}

export function buildStorageBreadcrumbs(
  rootLabel: string,
  currentPath: string,
  homePath: string = ''
): StorageBreadcrumb[] {
  const crumbs: StorageBreadcrumb[] = [{ label: rootLabel, path: '' }];
  const rawCurrent = (currentPath || '').trim();
  if (!rawCurrent) return crumbs;
  const rawHome = (homePath || '').trim();
  const isWindows = rawCurrent.includes('\\') || /^[A-Za-z]:/.test(rawCurrent) ||
    rawHome.includes('\\') || /^[A-Za-z]:/.test(rawHome);
  const sep = isWindows ? '\\' : '/';
  const normalizePath = (p: string): string => {
    const unified = isWindows ? p.replace(/\//g, '\\') : p;
    if (isWindows && /^[A-Za-z]:\\+$/.test(unified)) return unified.slice(0, 2) + '\\';
    if (!isWindows && /^\/+$/.test(unified)) return '/';
    return unified.replace(/[\\/]+$/, '');
  };
  const clean = normalizePath(rawCurrent);
  if (!clean) return crumbs;
  const cleanHome = rawHome ? normalizePath(rawHome) : '';
  const homeMatch = cleanHome.length > 0 && (
    isWindows
      ? (clean.toLowerCase() === cleanHome.toLowerCase() ||
        clean.toLowerCase().startsWith((cleanHome.endsWith('\\') ? cleanHome : cleanHome + '\\').toLowerCase()))
      : (clean === cleanHome || clean.startsWith(cleanHome === '/' ? '/' : cleanHome + '/'))
  );
  if (homeMatch) {
    crumbs.push({ label: '~', path: cleanHome });
    const rest = clean.slice(cleanHome.length).replace(/^[\\/]+/, '');
    if (rest) {
      let acc = cleanHome.endsWith(sep) ? cleanHome.slice(0, -1) : cleanHome;
      for (const seg of rest.split(/[\\/]/).filter((s: string) => !!s)) {
        acc += sep + seg;
        crumbs.push({ label: seg, path: acc });
      }
    }
    return crumbs;
  }
  const parts = clean.split(/[\\/]/).filter((s: string) => !!s);
  if (isWindows && parts.length > 0 && /^[A-Za-z]:$/.test(parts[0])) {
    const drive = parts[0];
    crumbs.push({ label: drive, path: drive + '\\' });
    let acc = drive;
    for (let i = 1; i < parts.length; i++) {
      acc += '\\' + parts[i];
      crumbs.push({ label: parts[i], path: acc });
    }
    return crumbs;
  }
  let acc = '';
  for (const seg of parts) {
    acc += sep + seg;
    crumbs.push({ label: seg, path: acc });
  }
  return crumbs;
}

export function storageMachineKey(machine: StorageMachineRef | undefined | null): string {
  if (!machine) return '';
  return JSON.stringify([machine.group || '', machine.manager || '', machine.id || '']);
}

export function uniqueStorageMachineIndices(machines: readonly StorageMachineRef[]): number[] {
  const seen = new Set<string>();
  const indices: number[] = [];
  for (let i = 0; i < machines.length; i++) {
    const m = machines[i];
    if (!m.id) continue;
    const key = storageMachineKey(m);
    if (seen.has(key)) continue;
    seen.add(key);
    indices.push(i);
  }
  return indices;
}

export function resolveStorageTargetIndex(
  machines: readonly StorageMachineRef[],
  initialRow: StorageMachineRef | undefined | null,
  selectedKey: string,
  mainMachineId: string
): number {
  if (initialRow && initialRow.id) {
    if (initialRow.group || initialRow.manager) {
      return machines.findIndex((m: StorageMachineRef) =>
        m.id === initialRow.id &&
        (!initialRow.group || m.group === initialRow.group) &&
        (!initialRow.manager || m.manager === initialRow.manager)
      );
    }
    const byId = machines.findIndex((m: StorageMachineRef) => m.id === initialRow.id);
    if (byId >= 0) return byId;
  }
  if (selectedKey) {
    const existing = machines.findIndex((m: StorageMachineRef) => storageMachineKey(m) === selectedKey);
    if (existing >= 0) return existing;
  }
  if (mainMachineId) {
    const main = machines.findIndex((m: StorageMachineRef) => m.id === mainMachineId);
    if (main >= 0) return main;
  }
  return machines.length > 0 ? 0 : -1;
}

// ---------- Disk Reclaim: Trash, Undo, Purge, Legacy Cleanup & disk_offload ----------

export type StorageTrashItemStatus = 'preview' | 'trashed' | 'refused' | 'missing' | 'failed';
export type StoragePurgeItemStatus = 'purged' | 'missing' | 'failed' | 'unsupported';
export type OffloadInventoryState = 'ready' | 'needs_install' | 'needs_setup' | 'unavailable';
export type OffloadJobState = 'running' | 'done' | 'failed' | 'canceled';
export type ReclaimActionKind = 'clean' | 'trash' | 'offload';

export interface StorageTrashItem {
  readonly path: string;
  readonly display: string;
  readonly bytes: number;
  readonly status: StorageTrashItemStatus;
  readonly refusal: string;
  readonly error: string;
  readonly trash_id: string;
}

export interface StorageTrashResult {
  readonly machine_id: string;
  readonly dry_run: boolean;
  readonly freed_bytes: number;
  readonly pending_bytes: number;
  readonly available_before: number;
  readonly available_after: number;
  readonly items: StorageTrashItem[];
  readonly trash_ids: string[];
}

export interface StorageUntrashResult {
  readonly machine_id: string;
  readonly restored: string[];
}

export interface StoragePurgeItem {
  readonly trash_id: string;
  readonly status: StoragePurgeItemStatus;
  readonly error: string;
}

export interface StoragePurgeResult {
  readonly machine_id: string;
  readonly freed_bytes: number;
  readonly available_before: number;
  readonly available_after: number;
  readonly items: StoragePurgeItem[];
  readonly unsupported: boolean;
}

export interface MachineCleanupItem {
  readonly id: string;
  readonly bytes: number;
  readonly status: string;
  readonly error: string;
}

export interface MachineCleanupResult {
  readonly freed_bytes: number;
  readonly items: MachineCleanupItem[];
}

export interface OffloadProvider {
  readonly extension: string;
  readonly id: string;
  readonly key: string;
  readonly name: string;
  readonly kinds: string[];
  readonly restore: boolean;
}

export interface OffloadTool {
  readonly name: string;
  readonly title: string;
  readonly version: string;
  readonly installed: boolean;
  readonly source: string;
  readonly detail: string;
  readonly shownName: string;
}

export interface OffloadItem {
  readonly id: string;
  readonly name: string;
  readonly kind: string;
  readonly bytes: number;
  readonly stored_bytes: number;
  readonly origin_path: string;
  readonly stub_path: string;
  readonly local_bytes: number;
  readonly offloaded_at: number;
  readonly used_at: number;
  readonly group: string;
  readonly restorable: boolean;
}

export interface OffloadInventory {
  readonly state: OffloadInventoryState;
  readonly detail: string;
  readonly tool: OffloadTool | null;
  readonly at: number;
  readonly total_bytes: number;
  readonly stored_bytes: number;
  readonly partial: boolean;
  readonly items: OffloadItem[];
}

export interface OffloadRunCheckItem {
  readonly path: string;
  readonly id: string;
  readonly ok: boolean;
  readonly reason: string;
  readonly bytes: number;
}

export interface OffloadRunResult {
  readonly status: string;
  readonly job: string;
  readonly items: OffloadRunCheckItem[];
  readonly tool: OffloadTool | null;
}

export interface OffloadRefusalItem {
  readonly path: string;
  readonly id: string;
  readonly refusal: string;
  readonly reason: string;
}

export interface OffloadRunErrorInfo {
  readonly kind: 'tool_install_required' | 'offload_refused' | 'other';
  readonly code: string;
  readonly message: string;
  readonly tool: OffloadTool | null;
  readonly items: OffloadRefusalItem[];
}

export interface OffloadJobItem {
  readonly path: string;
  readonly id: string;
  readonly status: string;
  readonly error: string;
  readonly bytes: number;
}

export interface OffloadJob {
  readonly state: OffloadJobState;
  readonly phase: string;
  readonly done_bytes: number;
  readonly total_bytes: number;
  readonly freed_bytes: number;
  readonly error: string;
  readonly items: OffloadJobItem[];
  readonly fraction: number;
  readonly finished: boolean;
}

export interface StorageReclaimCandidate {
  readonly id: string;
  readonly node: StorageUsageNode;
  readonly action: ReclaimActionKind;
}

function encSeg(value: string): string {
  return encodeURIComponent((value || '').trim());
}

export function storageTrashPath(machineId: string): string {
  return '/api/v1/machines/' + encSeg(machineId) + '/storage/trash';
}

export function storageTrashUndoPath(machineId: string): string {
  return '/api/v1/machines/' + encSeg(machineId) + '/storage/trash/undo';
}

export function storageTrashPurgePath(machineId: string): string {
  return '/api/v1/machines/' + encSeg(machineId) + '/storage/trash/purge';
}

export function machineCleanupPath(machineId: string): string {
  return '/api/v1/machines/' + encSeg(machineId) + '/cleanup';
}

export function offloadProvidersPath(machineId: string): string {
  return '/api/v1/extensions/-/offload?machine=' + encSeg(machineId);
}

export function offloadInventoryPath(extensionId: string, contributionId: string, machineId: string, refresh: boolean = false): string {
  const base = '/api/v1/extensions/' + encSeg(extensionId) + '/-/offload/' + encSeg(contributionId) + '/inventory?machine=' + encSeg(machineId);
  return refresh ? base + '&refresh=1' : base;
}

export function offloadRunPath(extensionId: string, contributionId: string): string {
  return '/api/v1/extensions/' + encSeg(extensionId) + '/-/offload/' + encSeg(contributionId) + '/run';
}

export function offloadJobPath(extensionId: string, contributionId: string, jobId: string, machineId: string): string {
  return '/api/v1/extensions/' + encSeg(extensionId) + '/-/offload/' + encSeg(contributionId) +
    '/jobs/' + encSeg(jobId) + '?machine=' + encSeg(machineId);
}

export function offloadProviderTakes(provider: OffloadProvider, kind: StorageUsageKind): boolean {
  if (kind === 'file') return provider.kinds.includes('file');
  if (kind === 'dir') return provider.kinds.includes('dir');
  if (kind === 'app') return provider.kinds.includes('app');
  return false;
}

export function parseStorageTrashResult(raw: Record<string, Object>): StorageTrashResult {
  const rawItems = Array.isArray(raw['items']) ? (raw['items'] as Object[]) : [];
  const items: StorageTrashItem[] = [];
  const trashIds: string[] = [];
  for (const item of rawItems) {
    const rec = asRecord(item);
    const rawStatus = str(rec, 'status', 'failed');
    const status: StorageTrashItemStatus =
      rawStatus === 'preview' || rawStatus === 'trashed' || rawStatus === 'refused' || rawStatus === 'missing'
        ? rawStatus
        : 'failed';
    const trashId = str(rec, 'trash_id');
    if (status === 'trashed' && trashId) trashIds.push(trashId);
    items.push({
      path: str(rec, 'path'),
      display: str(rec, 'display') || str(rec, 'path'),
      bytes: Math.max(0, num(rec, 'bytes', 0)),
      status,
      refusal: str(rec, 'refusal'),
      error: str(rec, 'error'),
      trash_id: trashId
    });
  }
  return {
    machine_id: str(raw, 'machine_id'),
    dry_run: bool(raw, 'dry_run', false),
    freed_bytes: Math.max(0, num(raw, 'freed_bytes', 0)),
    pending_bytes: Math.max(0, num(raw, 'pending_bytes', 0)),
    available_before: Math.max(0, num(raw, 'available_before', 0)),
    available_after: Math.max(0, num(raw, 'available_after', 0)),
    items,
    trash_ids: trashIds
  };
}

export function parseStorageUntrashResult(raw: Record<string, Object>): StorageUntrashResult {
  const rawRestored = Array.isArray(raw['restored']) ? (raw['restored'] as Object[]) : [];
  const restored: string[] = [];
  for (const item of rawRestored) {
    const p = str(asRecord(item), 'path');
    if (p) restored.push(p);
  }
  return { machine_id: str(raw, 'machine_id'), restored };
}

export function parseStoragePurgeResult(raw: Record<string, Object>): StoragePurgeResult {
  const rawItems = Array.isArray(raw['items']) ? (raw['items'] as Object[]) : [];
  const items: StoragePurgeItem[] = [];
  for (const item of rawItems) {
    const rec = asRecord(item);
    const rawStatus = str(rec, 'status', 'failed');
    const status: StoragePurgeItemStatus =
      rawStatus === 'purged' || rawStatus === 'missing' || rawStatus === 'unsupported'
        ? rawStatus
        : 'failed';
    items.push({
      trash_id: str(rec, 'trash_id'),
      status,
      error: str(rec, 'error')
    });
  }
  return {
    machine_id: str(raw, 'machine_id'),
    freed_bytes: Math.max(0, num(raw, 'freed_bytes', 0)),
    available_before: Math.max(0, num(raw, 'available_before', 0)),
    available_after: Math.max(0, num(raw, 'available_after', 0)),
    items,
    unsupported: items.length > 0 && items.every((i: StoragePurgeItem) => i.status === 'unsupported')
  };
}

export function parseMachineCleanupResult(raw: Record<string, Object>): MachineCleanupResult {
  const rawItems = Array.isArray(raw['items']) ? (raw['items'] as Object[]) : [];
  const items: MachineCleanupItem[] = [];
  for (const item of rawItems) {
    const rec = asRecord(item);
    items.push({
      id: str(rec, 'id'),
      bytes: Math.max(0, num(rec, 'bytes', 0)),
      status: str(rec, 'status'),
      error: str(rec, 'error')
    });
  }
  return {
    freed_bytes: Math.max(0, num(raw, 'freed_bytes', 0)),
    items
  };
}

function parseOffloadTool(raw: Object | undefined | null): OffloadTool | null {
  const rec = asRecord(raw);
  const name = str(rec, 'name');
  const title = str(rec, 'title');
  if (!name && !title) return null;
  return {
    name,
    title,
    version: str(rec, 'version'),
    installed: bool(rec, 'installed', false),
    source: str(rec, 'source'),
    detail: str(rec, 'detail'),
    shownName: title || name
  };
}

export function parseOffloadProviders(raw: Record<string, Object>): OffloadProvider[] {
  const rawProviders = Array.isArray(raw['providers']) ? (raw['providers'] as Object[]) : [];
  const out: OffloadProvider[] = [];
  for (const item of rawProviders) {
    const rec = asRecord(item);
    const ext = str(rec, 'extension');
    const id = str(rec, 'id');
    if (!ext || !id) continue;
    const rawKinds = Array.isArray(rec['kinds']) ? (rec['kinds'] as Object[]) : [];
    const kinds: string[] = [];
    for (const k of rawKinds) {
      if (typeof k === 'string' && k) kinds.push(k);
    }
    out.push({
      extension: ext,
      id,
      key: ext + '/' + id,
      name: str(rec, 'name') || id,
      kinds: kinds.length > 0 ? kinds : ['file', 'dir'],
      restore: bool(rec, 'restore', false)
    });
  }
  return out;
}

export function parseOffloadInventory(raw: Record<string, Object>): OffloadInventory {
  const rawState = str(raw, 'state', 'unavailable');
  const state: OffloadInventoryState =
    rawState === 'ready' || rawState === 'needs_install' || rawState === 'needs_setup'
      ? rawState
      : 'unavailable';
  const rawItems = Array.isArray(raw['items']) ? (raw['items'] as Object[]) : [];
  const items: OffloadItem[] = [];
  let sumBytes = 0;
  for (const item of rawItems) {
    const rec = asRecord(item);
    const id = str(rec, 'id');
    if (!id) continue;
    const bytes = Math.max(0, num(rec, 'bytes', 0));
    sumBytes += bytes;
    items.push({
      id,
      name: str(rec, 'name') || id,
      kind: str(rec, 'kind', 'other'),
      bytes,
      stored_bytes: Math.max(0, num(rec, 'stored_bytes', 0)),
      origin_path: str(rec, 'origin_path'),
      stub_path: str(rec, 'stub_path'),
      local_bytes: Math.max(0, num(rec, 'local_bytes', 0)),
      offloaded_at: num(rec, 'offloaded_at', 0),
      used_at: num(rec, 'used_at', 0),
      group: str(rec, 'group'),
      restorable: bool(rec, 'restorable', false)
    });
  }
  return {
    state,
    detail: str(raw, 'detail'),
    tool: parseOffloadTool(raw['tool']),
    at: num(raw, 'at', 0),
    total_bytes: raw['total_bytes'] !== undefined ? Math.max(0, num(raw, 'total_bytes', 0)) : sumBytes,
    stored_bytes: Math.max(0, num(raw, 'stored_bytes', 0)),
    partial: bool(raw, 'partial', false),
    items
  };
}

export function parseOffloadRunResult(raw: Record<string, Object>): OffloadRunResult {
  const rawItems = Array.isArray(raw['items']) ? (raw['items'] as Object[]) : [];
  const items: OffloadRunCheckItem[] = [];
  for (const item of rawItems) {
    const rec = asRecord(item);
    items.push({
      path: str(rec, 'path'),
      id: str(rec, 'id'),
      ok: rec['ok'] === true,
      reason: str(rec, 'reason'),
      bytes: Math.max(0, num(rec, 'bytes', 0))
    });
  }
  return {
    status: str(raw, 'status'),
    job: str(raw, 'job'),
    items,
    tool: parseOffloadTool(raw['tool'])
  };
}

export function parseOffloadRunError(status: number, code: string, responseBody: string = '', fallbackMessage: string = ''): OffloadRunErrorInfo {
  let parsed: Record<string, Object> = {};
  if (responseBody && responseBody.trim().startsWith('{')) {
    try {
      parsed = asRecord(JSON.parse(responseBody) as Object);
    } catch (_) {
      parsed = {};
    }
  }
  const effectiveCode = str(parsed, 'code') || (code || '').trim();
  const message = str(parsed, 'error') || fallbackMessage || effectiveCode;
  if (effectiveCode === 'tool_install_required') {
    return {
      kind: 'tool_install_required',
      code: effectiveCode,
      message,
      tool: parseOffloadTool(parsed['tool']),
      items: []
    };
  }
  if (effectiveCode === 'offload_refused' || (status === 422 && Array.isArray(parsed['items']))) {
    const rawItems = Array.isArray(parsed['items']) ? (parsed['items'] as Object[]) : [];
    const items: OffloadRefusalItem[] = [];
    for (const item of rawItems) {
      const rec = asRecord(item);
      items.push({
        path: str(rec, 'path'),
        id: str(rec, 'id'),
        refusal: str(rec, 'refusal'),
        reason: str(rec, 'reason')
      });
    }
    return {
      kind: 'offload_refused',
      code: effectiveCode || 'offload_refused',
      message,
      tool: null,
      items
    };
  }
  return {
    kind: 'other',
    code: effectiveCode,
    message,
    tool: null,
    items: []
  };
}

export function parseOffloadJob(raw: Record<string, Object>): OffloadJob {
  const rawState = str(raw, 'state', 'running');
  const state: OffloadJobState =
    rawState === 'done' || rawState === 'failed' || rawState === 'canceled'
      ? rawState
      : 'running';
  const doneBytes = Math.max(0, num(raw, 'done_bytes', 0));
  const totalBytes = Math.max(0, num(raw, 'total_bytes', 0));
  const rawItems = Array.isArray(raw['items']) ? (raw['items'] as Object[]) : [];
  const items: OffloadJobItem[] = [];
  for (const item of rawItems) {
    const rec = asRecord(item);
    items.push({
      path: str(rec, 'path'),
      id: str(rec, 'id'),
      status: str(rec, 'status'),
      error: str(rec, 'error'),
      bytes: Math.max(0, num(rec, 'bytes', 0))
    });
  }
  return {
    state,
    phase: str(raw, 'phase'),
    done_bytes: doneBytes,
    total_bytes: totalBytes,
    freed_bytes: Math.max(0, num(raw, 'freed_bytes', 0)),
    error: str(raw, 'error'),
    items,
    fraction: totalBytes > 0 ? Math.min(1, doneBytes / totalBytes) : (state === 'done' ? 1 : 0),
    finished: state !== 'running'
  };
}

/** Extracts top reclaimable suggestions (caches, trashable, offloadable) sorted by size descending. */
export function extractStorageReclaimCandidates(
  root: StorageUsageNode,
  providers: readonly OffloadProvider[] = [],
  limit: number = 5
): StorageReclaimCandidate[] {
  const maxItems = Number.isFinite(limit) && limit > 0 ? Math.floor(limit) : 0;
  if (maxItems <= 0) return [];
  const found: StorageReclaimCandidate[] = [];
  const seen = new Set<string>();
  const walk = (node: StorageUsageNode): void => {
    const dedupeKey = node.id || node.path;
    if (node.bytes > 0) {
      if (node.cache_id) {
        if (!node.cache_in_use && (!dedupeKey || !seen.has(dedupeKey))) {
          if (dedupeKey) seen.add(dedupeKey);
          found.push({ id: node.id, node, action: 'clean' });
        }
        return;
      }
      if (node.can_trash && node.path) {
        if (!dedupeKey || !seen.has(dedupeKey)) {
          if (dedupeKey) seen.add(dedupeKey);
          found.push({ id: node.id, node, action: 'trash' });
        }
        return;
      }
      if (node.can_offload && node.path && providers.some((p: OffloadProvider) => offloadProviderTakes(p, node.kind))) {
        if (!dedupeKey || !seen.has(dedupeKey)) {
          if (dedupeKey) seen.add(dedupeKey);
          found.push({ id: node.id, node, action: 'offload' });
        }
        return;
      }
    }
    for (const child of node.children) {
      walk(child);
    }
  };
  walk(root);
  found.sort((a: StorageReclaimCandidate, b: StorageReclaimCandidate) => b.node.bytes - a.node.bytes);
  return found.slice(0, maxItems);
}

export function storageRefusalMessageKey(code: string): string {
  switch ((code || '').trim()) {
    case 'credentials': return 'storage_refusal_credentials';
    case 'persona_data': return 'storage_refusal_persona_data';
    case 'agent_data': return 'storage_refusal_agent_data';
    case 'system_cache': return 'storage_refusal_system_cache';
    case 'outside_home': return 'storage_refusal_outside_home';
    case 'home_root':
    case 'standard_folder':
      return 'storage_refusal_standard_folder';
    case 'app_bundle':
    case 'inside_app':
    case 'app_managed':
    case 'managed_library':
      return 'storage_refusal_app_managed';
    case 'cloud_synced': return 'storage_refusal_cloud_synced';
    case 'symlink':
    case 'mount_point':
    case 'not_regular':
    case 'dot_folder':
      return 'storage_refusal_protected';
    default: return '';
  }
}
