import { common, shortcutManager } from '@kit.AbilityKit';
import type { ClientModel } from '../models/ClientModel';
import { Wire } from '../models/Wire';
import {
  computeShortcutVisibilityPlan,
  parseRecentChatShortcuts,
  projectRecentChatShortcuts,
  serializeRecentChatShortcuts
} from '../core/HomeShortcuts';
import type {
  RecentChatCandidate,
  RecentChatShortcutItem
} from '../core/HomeShortcuts';
import { widgetSharedStore } from './WidgetSharedStore';
import type { WidgetStoreMutation } from './WidgetSharedStore';

export const HOME_SHORTCUTS_PREFS_NAME: string = 'persona_shortcuts_store';
export const HOME_SHORTCUTS_RECENTS_KEY: string = 'recent_chats';

function parseRowTimestampMs(raw: Record<string, Object>): number {
  const stamp = Wire.text(raw, 'updated_at') || Wire.text(raw, 'last_activity_at') || Wire.text(raw, 'created_at');
  if (!stamp) return 0;
  const parsed = Date.parse(stamp);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
}

/**
 * Single authoritative guarded wrapper around HarmonyOS API 26 public `shortcutManager` (`@kit.AbilityKit`).
 * Uses ONLY public third-party APIs (`isShortcutSupported`, `getAllShortcutInfoForSelf`,
 * `setShortcutVisibleForSelf`), keeps <= 4 shortcuts simultaneously visible, and persists
 * recent-chat slot metadata in multi-process-safe SQLite WAL (`widgetSharedStore`).
 */
export class NativeHomeShortcutsController {
  private visibilityCache: Map<string, boolean> = new Map();
  private visibilitySeq: Map<string, number> = new Map();
  private lastRecentsSerialized: string = '';
  private cachedRecents: RecentChatShortcutItem[] = [];
  private lastPendingCount: number = 0;
  private stateSeq: number = 0;

  /** Only the OS-supplied caller identity authenticates a launch. Even a real form ID can be copied. */
  verifiedQuickRecordLaunch(context: common.Context, uri: string, params: Record<string, Object>): boolean {
    if (uri || params['uri'] !== undefined || params['deep_link'] !== undefined || params['personaXiaoYiUri'] !== undefined) return false;
    const caller = Wire.text(params, 'ohos.aafwk.param.callerBundleName');
    return caller.length > 0 && caller === context.applicationInfo.name;
  }

  isSupported(): boolean {
    try {
      return canIUse('SystemCapability.BundleManager.BundleFramework.Launcher') &&
        shortcutManager.isShortcutSupported();
    } catch (_) {
      return false;
    }
  }

  async queryDeclaredShortcutIds(): Promise<string[]> {
    if (!this.isSupported()) return [];
    try {
      const list = await shortcutManager.getAllShortcutInfoForSelf();
      return list.map((info: shortcutManager.ShortcutInfo) => info.id).filter((id: string) => id.length > 0);
    } catch (_) {
      return [];
    }
  }

  async setShortcutVisible(shortcutId: string, visible: boolean, expectedStateSeq?: number): Promise<void> {
    if (!shortcutId) return;
    if (expectedStateSeq !== undefined && expectedStateSeq !== this.stateSeq) return;
    if (this.visibilityCache.get(shortcutId) === visible) return;
    if (!this.isSupported()) return;
    const vSeq = (this.visibilitySeq.get(shortcutId) || 0) + 1;
    this.visibilitySeq.set(shortcutId, vSeq);
    try {
      await shortcutManager.setShortcutVisibleForSelf(shortcutId, visible);
      if (this.visibilitySeq.get(shortcutId) === vSeq &&
        (expectedStateSeq === undefined || expectedStateSeq === this.stateSeq)) {
        this.visibilityCache.set(shortcutId, visible);
      }
    } catch (_) {}
  }

  private async applyVisibilityPlan(
    pendingCount: number,
    recentChatsCount: number,
    connected: boolean,
    demoMode: boolean,
    expectedStateSeq?: number
  ): Promise<void> {
    const plan = computeShortcutVisibilityPlan(pendingCount, recentChatsCount, connected, demoMode);
    for (let i = 0; i < plan.length; i++) {
      if (expectedStateSeq !== undefined && expectedStateSeq !== this.stateSeq) return;
      await this.setShortcutVisible(plan[i].shortcutId, plan[i].visible, expectedStateSeq);
    }
  }

  async loadRecentChats(context: common.Context): Promise<RecentChatShortcutItem[]> {
    const seq = this.stateSeq;
    try {
      const raw = await widgetSharedStore.get(context, HOME_SHORTCUTS_RECENTS_KEY, HOME_SHORTCUTS_PREFS_NAME);
      if (seq !== this.stateSeq) return this.cachedRecents.slice();
      const parsed = parseRecentChatShortcuts(raw);
      this.cachedRecents = parsed;
      this.lastRecentsSerialized = serializeRecentChatShortcuts(parsed);
      return parsed;
    } catch (_) {
      return this.cachedRecents.slice();
    }
  }

  readCachedRecentChatsSync(context: common.Context): RecentChatShortcutItem[] {
    if (this.cachedRecents.length > 0) {
      return this.cachedRecents.slice();
    }
    const raw = widgetSharedStore.readSyncMirror(context, HOME_SHORTCUTS_RECENTS_KEY, HOME_SHORTCUTS_PREFS_NAME);
    const parsed = parseRecentChatShortcuts(raw);
    if (parsed.length > 0) {
      this.cachedRecents = parsed;
    }
    return parsed;
  }

  async persistRecentChats(
    context: common.Context,
    items: readonly RecentChatShortcutItem[],
    expectedStateSeq?: number
  ): Promise<void> {
    const seq = expectedStateSeq !== undefined ? expectedStateSeq : ++this.stateSeq;
    if (seq !== this.stateSeq) return;
    const serialized = serializeRecentChatShortcuts(items);
    this.cachedRecents = items.slice();
    if (serialized === this.lastRecentsSerialized) return;
    try {
      const writes: Record<string, string> = {};
      writes[HOME_SHORTCUTS_RECENTS_KEY] = serialized;
      await widgetSharedStore.putMany(context, writes, HOME_SHORTCUTS_PREFS_NAME);
      if (seq === this.stateSeq) {
        this.lastRecentsSerialized = serialized;
      }
    } catch (_) {}
  }

  async syncFromCandidates(
    context: common.Context,
    candidates: readonly RecentChatCandidate[],
    pendingCount: number,
    connected: boolean,
    demoMode: boolean
  ): Promise<RecentChatShortcutItem[]> {
    const seq = ++this.stateSeq;
    this.lastPendingCount = Number.isFinite(pendingCount) ? Math.max(0, Math.floor(pendingCount)) : 0;
    const projected = projectRecentChatShortcuts(candidates, connected, demoMode);
    await this.persistRecentChats(context, projected, seq);
    if (seq !== this.stateSeq) return projected;
    await this.applyVisibilityPlan(this.lastPendingCount, projected.length, connected, demoMode, seq);
    return projected;
  }

  async setPendingApprovalsCount(
    pendingCount: number,
    connected: boolean,
    demoMode: boolean
  ): Promise<void> {
    const seq = ++this.stateSeq;
    this.lastPendingCount = Number.isFinite(pendingCount) ? Math.max(0, Math.floor(pendingCount)) : 0;
    await this.applyVisibilityPlan(this.lastPendingCount, this.cachedRecents.length, connected, demoMode, seq);
  }

  /**
   * Scoped cleanup on Hub forget: removes ONLY recent-chat entries belonging to `hubId`.
   * Hides dynamic shortcuts ONLY when `recent_chats` becomes empty or the active Hub was forgotten.
   */
  async clearOnForget(
    hubId: string,
    context: common.Context,
    activeHubId: string = ''
  ): Promise<void> {
    const seq = ++this.stateSeq;
    const remaining = await widgetSharedStore.update<RecentChatShortcutItem[]>(
      context,
      [HOME_SHORTCUTS_RECENTS_KEY],
      (current: Record<string, string>): WidgetStoreMutation<RecentChatShortcutItem[]> => {
        const existing = parseRecentChatShortcuts(current[HOME_SHORTCUTS_RECENTS_KEY] || '');
        const kept = hubId
          ? existing.filter((item: RecentChatShortcutItem) => item.profile !== hubId)
          : [];
        const writes: Record<string, string> = {};
        writes[HOME_SHORTCUTS_RECENTS_KEY] = serializeRecentChatShortcuts(kept);
        return { writes: writes, result: kept };
      },
      HOME_SHORTCUTS_PREFS_NAME
    );

    if (seq !== this.stateSeq) return;
    this.cachedRecents = remaining;
    this.lastRecentsSerialized = serializeRecentChatShortcuts(remaining);
    const forgotActive = !hubId || !activeHubId || activeHubId === hubId;
    if (remaining.length === 0 || forgotActive) {
      this.visibilityCache.clear();
      this.visibilitySeq.clear();
      this.lastPendingCount = 0;
      await this.applyVisibilityPlan(0, 0, false, false, seq);
    } else {
      await this.applyVisibilityPlan(this.lastPendingCount, remaining.length, true, false, seq);
    }
  }

  resetCache(): void {
    this.stateSeq++;
    this.visibilityCache.clear();
    this.visibilitySeq.clear();
    this.lastRecentsSerialized = '';
    this.cachedRecents = [];
    this.lastPendingCount = 0;
  }
}

export const nativeHomeShortcuts: NativeHomeShortcutsController = new NativeHomeShortcutsController();

export function buildRecentChatCandidatesFromModel(model: ClientModel): RecentChatCandidate[] {
  const profileId = model.profile.id || '';
  const managerId = model.profile.manager || '';
  if (!profileId) return [];

  const candidates: RecentChatCandidate[] = [];
  for (let i = 0; i < model.conversations.length; i++) {
    const row = model.conversations[i];
    const data = row.data();
    candidates.push({
      profile: profileId,
      manager: row.manager || managerId,
      machine: row.machine,
      session: row.session || row.id,
      title: row.title,
      kind: 'conversation',
      updatedAtMs: parseRowTimestampMs(data),
      archived: Wire.bool(data, 'archived')
    });
  }
  for (let i = 0; i < model.sessions.length; i++) {
    const row = model.sessions[i];
    const data = row.data();
    candidates.push({
      profile: profileId,
      manager: row.manager || managerId,
      machine: row.machine,
      session: row.session || row.id,
      title: row.title,
      kind: 'session',
      updatedAtMs: parseRowTimestampMs(data),
      archived: Wire.bool(data, 'archived')
    });
  }
  return candidates;
}

export function syncHomeShortcutsFromModel(model: ClientModel, context: common.Context): void {
  const candidates = buildRecentChatCandidatesFromModel(model);
  const badgeCount = typeof model.phoneAgentBadge === 'function'
    ? model.phoneAgentBadge((): boolean => false)
    : 0;
  const pendingCount = Math.max(badgeCount, model.pendingDecisions.length);
  nativeHomeShortcuts.syncFromCandidates(
    context,
    candidates,
    pendingCount,
    model.connected,
    model.demo
  ).catch(() => {});
}

export function readCachedRecentChatShortcutsSync(context: common.Context): RecentChatShortcutItem[] {
  return nativeHomeShortcuts.readCachedRecentChatsSync(context);
}

export function clearHomeShortcutsOnForget(
  hubId: string,
  context: common.Context,
  activeHubId: string = ''
): Promise<void> {
  return nativeHomeShortcuts.clearOnForget(hubId, context, activeHubId);
}
