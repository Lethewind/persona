import type { common } from '@kit.AbilityKit';
import { RemoteNotificationExtensionAbility } from '@kit.PushKit';
import type { pushCommon } from '@kit.PushKit';
import { parsePushPayload } from '../platform/NativePushKit';
import { MEETING_GUARD_CATEGORY } from '../core/MeetingGuard';
import { PushDedupeCache, sanitizePushDisplayText, sanitizePushLink } from '../core/PushNotificationPolicy';

/**
 * Lightweight child-process extension for Push Kit remote notifications.
 * Strictly obeys Push Kit RemoteNotificationExtensionAbility constraints:
 * finishes well within 10s and never calls notification, widget, window, or live-view APIs.
 */
export default class PersonaRemoteNotificationAbility extends RemoteNotificationExtensionAbility {
  private readonly delivered: PushDedupeCache = new PushDedupeCache();

  private readLocalizedString(name: string, fallback: string): string {
    try {
      const ctx = this.context as Object as common.Context | undefined;
      const value: string = ctx?.resourceManager ? ctx.resourceManager.getStringByNameSync(name) : '';
      if (value.trim().length > 0) return value;
    } catch (_) {}
    return fallback;
  }

  async onReceiveMessage(
    remoteNotificationInfo: pushCommon.RemoteNotificationInfo
  ): Promise<pushCommon.RemoteNotificationContent> {
    const parsed = parsePushPayload('DEFAULT', remoteNotificationInfo);
    // Oversized payloads and silent invalidations must never render a visible lock-screen notification.
    // PushKit delivers true background syncs through the BACKGROUND channel lifecycle.
    if (parsed.oversized === true || parsed.actionKind === 'silent_invalidate' || parsed.silent === true ||
      (parsed.dedupeKey && this.delivered.isDuplicateAndRecord(parsed.dedupeKey))) {
      return {} as pushCommon.RemoteNotificationContent;
    }
    const fallbackTitle = this.readLocalizedString('push_remote_notification_title', 'Persona');
    const fallbackBody = this.readLocalizedString('push_remote_notification_body', 'Open Persona for the latest update.');
    const title = sanitizePushDisplayText(parsed.title, fallbackTitle, 120);
    const text = sanitizePushDisplayText(parsed.body, fallbackBody, 256);
    const params: Record<string, Object> = {};
    if (parsed.profile) params['profile'] = parsed.profile;
    if (parsed.manager) params['manager'] = parsed.manager;
    if (parsed.machine) params['machine'] = parsed.machine;
    if (parsed.session) params['session'] = parsed.session;
    if (parsed.category) params['notificationCategory'] = parsed.category;
    if (parsed.recordingId) params['recording_id'] = parsed.recordingId;
    if (parsed.relatedKey) params['related_key'] = parsed.relatedKey;
    const safeLink = sanitizePushLink(parsed.link);
    if (safeLink) params['link'] = safeLink;
    if (parsed.category === MEETING_GUARD_CATEGORY) {
      if (!params['link']) params['link'] = '/meetings';
      if (parsed.recordingId) params['meeting_guard_recording_id'] = parsed.recordingId;
    }
    const content: pushCommon.RemoteNotificationContent = {
      title: title,
      text: text,
      wantAgent: {
        abilityName: 'EntryAbility',
        parameters: params
      }
    };
    if (typeof parsed.badgeNumber === 'number') {
      if (parsed.badgeNumber === 0) {
        content.setBadgeNumber = 0;
      } else if (parsed.badgeNumber > 0) {
        content.badgeNumber = parsed.badgeNumber;
      }
    }
    return content;
  }

  onDestroy(): void {
    this.delivered.clear();
  }
}
