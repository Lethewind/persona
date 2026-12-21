import { pushService } from '@kit.PushKit';
import type { pushCommon } from '@kit.PushKit';
import type { UIAbility } from '@kit.AbilityKit';
import { buildPushKitDiagnosticsSnapshot } from '../core/PushKitDiagnostics';
import type { PushKitDiagnosticsSnapshot } from '../core/PushKitDiagnostics';
import {
  extractMeetingGuardRecordingId,
  extractPushNotificationCategory
} from '../core/MeetingGuard';
import {
  PUSH_DEDUPE_DEFAULT_TTL_MS,
  PUSH_SILENT_INV_TTL_MS,
  PushDedupeCache,
  classifyPushIntent,
  computePushDedupeKey,
  containsSensitivePushSecret,
  normalizePushBadgeNumber,
  sanitizePushDisplayText,
  sanitizePushLink,
  sanitizePushRouteField,
  utf8ByteLength
} from '../core/PushNotificationPolicy';
import type { PushActionKind, PushInvalidationScope } from '../core/PushNotificationPolicy';

export type PushChannelType = 'DEFAULT' | 'IM' | 'VoIP' | 'BACKGROUND';

export interface ParsedPushMessage {
  channel: PushChannelType;
  kind: string;
  rawData: string;
  title: string;
  body: string;
  profile: string;
  manager: string;
  machine: string;
  session: string;
  fleet: Record<string, Object> | undefined;
  category?: string;
  recordingId?: string;
  relatedKey?: string;
  link?: string;
  messageId?: string;
  silent?: boolean;
  invalidationScope?: PushInvalidationScope;
  actionKind?: PushActionKind;
  badgeNumber?: number;
  dedupeKey?: string;
  redacted?: boolean;
  oversized?: boolean;
}

export interface PushKitCallbacks {
  registerToken?: (token: string) => Promise<boolean>;
  onRegistrationChange?: (registered: boolean, token: string) => void;
  onMessage?: (message: ParsedPushMessage) => void;
}

const MAX_PUSH_DATA_BYTES: number = 64 * 1024;
const CHANNELS: PushChannelType[] = ['IM', 'VoIP', 'BACKGROUND', 'DEFAULT'];

function readStringField(obj: Record<string, Object>, key: string): string {
  const value = obj[key];
  return typeof value === 'string' ? value : '';
}

function readObjectField(obj: Record<string, Object>, key: string): Record<string, Object> | undefined {
  const value = obj[key];
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, Object> : undefined;
}

export function parsePushPayload(channel: PushChannelType, payload: pushCommon.PushPayload | undefined): ParsedPushMessage {
  const rawCandidate = typeof payload?.data === 'string' ? payload.data : '';
  const oversized = rawCandidate.length > 0 && utf8ByteLength(rawCandidate) > MAX_PUSH_DATA_BYTES;
  // Fail closed on oversized JSON payloads instead of slicing mid-object (Astra P3-02).
  const raw = oversized ? '' : rawCandidate;
  let parsed: Record<string, Object> = {};
  if (raw.trim().startsWith('{')) {
    try {
      const value = JSON.parse(raw) as Object;
      if (value && typeof value === 'object' && !Array.isArray(value)) {
        parsed = value as Record<string, Object>;
      }
    } catch (_) {}
  }
  const nestedData = readObjectField(parsed, 'data') || parsed;
  const aps = readObjectField(parsed, 'aps') || readObjectField(nestedData, 'aps');
  const fleet = readObjectField(parsed, 'fleet') || readObjectField(nestedData, 'fleet');
  const kind = readStringField(parsed, 'type') || readStringField(nestedData, 'type') || (fleet ? 'fleet' : channel.toLowerCase());
  const category = sanitizePushRouteField(extractPushNotificationCategory(parsed), 64);
  const recordingId = sanitizePushRouteField(extractMeetingGuardRecordingId(parsed), 64);
  const relatedKey = sanitizePushRouteField(
    readStringField(parsed, 'related_key') || readStringField(nestedData, 'related_key'),
    160
  );
  const link = sanitizePushLink(readStringField(parsed, 'link') || readStringField(nestedData, 'link'));
  const rawTitle = readStringField(parsed, 'title') || readStringField(nestedData, 'title');
  const rawBody = readStringField(parsed, 'body') || readStringField(nestedData, 'body') || readStringField(nestedData, 'text');
  const titleRedacted = containsSensitivePushSecret(rawTitle);
  const bodyRedacted = containsSensitivePushSecret(rawBody);
  const title = rawTitle ? sanitizePushDisplayText(rawTitle, '', 120) : '';
  const body = rawBody ? sanitizePushDisplayText(rawBody, '', 256) : '';
  const profile = sanitizePushRouteField(readStringField(parsed, 'profile') || readStringField(nestedData, 'profile'), 128);
  const manager = sanitizePushRouteField(readStringField(parsed, 'manager') || readStringField(nestedData, 'manager'), 128);
  const machine = sanitizePushRouteField(
    readStringField(parsed, 'machine') || readStringField(nestedData, 'machine') || readStringField(nestedData, 'machine_id'),
    128
  );
  const session = sanitizePushRouteField(
    readStringField(parsed, 'session') || readStringField(nestedData, 'session') || readStringField(nestedData, 'session_id'),
    128
  );
  const messageId = sanitizePushRouteField(
    readStringField(parsed, 'message_id') ||
      readStringField(parsed, 'msg_id') ||
      readStringField(parsed, 'id') ||
      readStringField(nestedData, 'message_id') ||
      readStringField(nestedData, 'msg_id'),
    128
  );
  const badgeRaw: Object | undefined = parsed['badge'] !== undefined
    ? parsed['badge']
    : parsed['badge_number'] !== undefined
      ? parsed['badge_number']
      : aps?.['badge'] !== undefined
        ? aps['badge']
        : nestedData['badge'];
  const badgeNumber = normalizePushBadgeNumber(badgeRaw);
  const silentFlag = parsed['silent'] === true ||
    nestedData['silent'] === true ||
    aps?.['content-available'] === 1;
  const intent = classifyPushIntent({
    channel: channel,
    kind: kind,
    hasFleet: Boolean(fleet),
    category: category || undefined,
    hasSessionRoute: Boolean(machine && session),
    silentFlag: silentFlag
  });
  const dedupeKey = computePushDedupeKey({
    channel: channel,
    action: intent.action,
    messageId: messageId || undefined,
    relatedKey: relatedKey || undefined,
    profile: profile || undefined,
    invalidationScope: intent.invalidationScope
  });
  return {
    channel: channel,
    kind: sanitizePushRouteField(kind, 64) || channel.toLowerCase(),
    rawData: raw,
    title: title,
    body: body,
    profile: profile,
    manager: manager,
    machine: machine,
    session: session,
    fleet: fleet,
    category: category || undefined,
    recordingId: recordingId || undefined,
    relatedKey: relatedKey || undefined,
    link: link || undefined,
    messageId: messageId || undefined,
    silent: intent.silent,
    invalidationScope: intent.invalidationScope || undefined,
    actionKind: intent.action,
    badgeNumber: badgeNumber,
    dedupeKey: dedupeKey || undefined,
    redacted: (titleRedacted || bodyRedacted) ? true : undefined,
    oversized: oversized ? true : undefined
  };
}

/**
 * Integrates HarmonyOS `@kit.PushKit` (`pushService.getToken`, `tokenUpdate`, and `receiveMessage`
 * for `IM`, `VoIP`, `BACKGROUND`, and `DEFAULT` channels).
 * Gracefully falls back (`registered = false`) on unsigned or emulator builds where Push Kit tokens
 * cannot be provisioned, so `ClientModel.hasPushRoute()` remains accurate and safe.
 */
@ObservedV2
export class NativePushKit {
  @Trace token: string = '';
  @Trace registered: boolean = false;
  @Trace status: string = 'idle';
  @Trace messageCount: number = 0;
  @Trace lastCheckedAtMs: number = 0;

  private callbacks: PushKitCallbacks | undefined;
  private tokenListener: ((token: string) => void) | undefined;
  private initialized: boolean = false;
  private tokenSeq: number = 0;
  private dedupeCache: PushDedupeCache = new PushDedupeCache();

  async initialize(ability: UIAbility, callbacks?: PushKitCallbacks): Promise<boolean> {
    this.callbacks = callbacks;
    if (!this.initialized) {
      this.initialized = true;
      this.registerMessageReceivers(ability);
      this.registerTokenUpdates(ability);
    }
    return this.refreshToken();
  }

  async refreshToken(): Promise<boolean> {
    const seq = ++this.tokenSeq;
    this.lastCheckedAtMs = Date.now();
    try {
      const raw = await pushService.getToken();
      if (seq !== this.tokenSeq) return false;
      const token = typeof raw === 'string' ? raw.trim() : '';
      if (!token) {
        this.setUnavailable();
        return false;
      }
      return await this.applyToken(token, seq);
    } catch (_) {
      if (seq !== this.tokenSeq) return false;
      this.setUnavailable();
      return false;
    }
  }

  /**
   * On-demand local PushKit token inspection for Diagnostics UI.
   * Calls `pushService.getToken()` locally and updates local diagnostics state only:
   * never forwards the raw token to Hub and never logs it.
   */
  async inspectToken(): Promise<PushKitDiagnosticsSnapshot> {
    const seq = this.tokenSeq;
    this.lastCheckedAtMs = Date.now();
    try {
      const raw = await pushService.getToken();
      if (seq !== this.tokenSeq) return this.diagnosticsSnapshot();
      const next = typeof raw === 'string' ? raw.trim() : '';
      if (!next) {
        if (!this.token && !this.registered) {
          this.token = '';
          this.registered = false;
          this.status = 'unavailable';
        } else {
          this.status = this.registered ? 'registered' : 'token_ready';
        }
      } else if (next !== this.token) {
        this.tokenSeq++;
        const wasRegistered = this.registered;
        this.token = next;
        this.registered = false;
        this.status = 'token_ready';
        if (wasRegistered) {
          try {
            this.callbacks?.onRegistrationChange?.(false, next);
          } catch (_) {}
        }
      } else {
        this.status = this.registered ? 'registered' : 'token_ready';
      }
    } catch (_) {
      if (seq !== this.tokenSeq) return this.diagnosticsSnapshot();
      if (!this.token && !this.registered) {
        this.token = '';
        this.registered = false;
        this.status = 'unavailable';
      } else {
        this.status = this.registered ? 'registered' : 'token_ready';
      }
    }
    return this.diagnosticsSnapshot();
  }

  diagnosticsSnapshot(): PushKitDiagnosticsSnapshot {
    return buildPushKitDiagnosticsSnapshot({
      status: this.status,
      registered: this.registered,
      token: this.token,
      lastCheckedAtMs: this.lastCheckedAtMs,
      messageCount: this.messageCount
    });
  }

  /** Returns the local PushKit token ONLY for explicit user-initiated clipboard copy. */
  getTokenForCopy(): string {
    return typeof this.token === 'string' ? this.token.trim() : '';
  }

  /**
   * Binds a Hub push-token registration handler after a Hub profile connects.
   * Only when `registerToken(token)` resolves `true` does `registered` become `true`.
   */
  async registerWithHub(registerToken: (token: string) => Promise<boolean>): Promise<boolean> {
    if (!this.callbacks) this.callbacks = {};
    this.callbacks.registerToken = registerToken;
    if (!this.token) return false;
    return this.applyToken(this.token);
  }

  private async applyToken(token: string, expectedSeq?: number): Promise<boolean> {
    const seq = expectedSeq !== undefined ? expectedSeq : ++this.tokenSeq;
    if (seq !== this.tokenSeq) return false;
    this.token = token;
    this.status = 'token_ready';
    let registered = false;
    const registerFn = this.callbacks?.registerToken;
    if (registerFn) {
      try {
        registered = (await registerFn(token)) === true;
      } catch (_) {
        registered = false;
      }
    }
    if (seq !== this.tokenSeq) return false;
    this.registered = registered;
    this.status = registered ? 'registered' : 'token_ready';
    try {
      this.callbacks?.onRegistrationChange?.(registered, token);
    } catch (_) {}
    return registered;
  }

  private setUnavailable(): void {
    this.tokenSeq++;
    this.token = '';
    this.registered = false;
    this.status = 'unavailable';
    try {
      this.callbacks?.onRegistrationChange?.(false, '');
    } catch (_) {}
  }

  private registerTokenUpdates(ability: UIAbility): void {
    try {
      const listener = (nextToken: string): void => {
        const trimmed = typeof nextToken === 'string' ? nextToken.trim() : '';
        if (!trimmed) {
          this.setUnavailable();
          return;
        }
        this.applyToken(trimmed).catch(() => {});
      };
      this.tokenListener = listener;
      pushService.on('tokenUpdate', ability, listener);
    } catch (_) {
      this.tokenListener = undefined;
    }
  }

  private registerMessageReceivers(ability: UIAbility): void {
    for (const channel of CHANNELS) {
      try {
        pushService.receiveMessage(channel, ability, (payload: pushCommon.PushPayload): void => {
          this.handleIncoming(channel, payload);
        });
      } catch (_) {
        // Channel unsupported or entitlement missing on this build — skip cleanly.
      }
    }
  }

  /** Public for deterministic host testing of PushKit message dispatch. */
  handleIncoming(
    channel: PushChannelType,
    payload: pushCommon.PushPayload | undefined,
    nowMs: number = Date.now()
  ): ParsedPushMessage {
    const parsed = parsePushPayload(channel, payload);
    if (parsed.oversized === true) {
      return parsed;
    }
    if (parsed.dedupeKey) {
      const ttl = parsed.actionKind === 'silent_invalidate' && !parsed.messageId
        ? PUSH_SILENT_INV_TTL_MS
        : PUSH_DEDUPE_DEFAULT_TTL_MS;
      if (this.dedupeCache.isDuplicateAndRecord(parsed.dedupeKey, nowMs, ttl)) {
        return parsed;
      }
    }
    this.messageCount++;
    try {
      this.callbacks?.onMessage?.(parsed);
    } catch (_) {}
    return parsed;
  }

  shutdown(): void {
    this.tokenSeq++;
    this.initialized = false;
    this.dedupeCache.clear();
    if (this.tokenListener) {
      const listener = this.tokenListener;
      this.tokenListener = undefined;
      try {
        pushService.off('tokenUpdate', listener);
      } catch (_) {}
    }
    this.callbacks = undefined;
  }
}

export const nativePushKit: NativePushKit = new NativePushKit();
