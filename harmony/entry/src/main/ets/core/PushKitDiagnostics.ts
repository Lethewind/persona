export type PushKitDiagnosticsStatus = 'idle' | 'token_ready' | 'registered' | 'unavailable';

export interface PushKitDiagnosticsInput {
  status?: string;
  registered: boolean;
  token: string;
  lastCheckedAtMs?: number;
  messageCount?: number;
}

export interface PushKitDiagnosticsSnapshot {
  status: PushKitDiagnosticsStatus;
  registered: boolean;
  hasToken: boolean;
  maskedToken: string;
  tokenLength: number;
  lastCheckedAtMs: number;
  messageCount: number;
}

// A plausible SDK token can also be personal data. Never expose a stable identifier for it.
export function maskPushKitToken(token: string): string {
  return typeof token === 'string' && token.trim() ? '[redacted]' : '';
}

export function normalizePushKitStatus(
  status: string | undefined,
  registered: boolean,
  hasToken: boolean
): PushKitDiagnosticsStatus {
  if (hasToken && registered) return 'registered';
  if (hasToken) return 'token_ready';
  if (status === 'unavailable') return 'unavailable';
  return 'idle';
}

export function buildPushKitDiagnosticsSnapshot(input: PushKitDiagnosticsInput): PushKitDiagnosticsSnapshot {
  const trimmed = typeof input.token === 'string' ? input.token.trim() : '';
  const hasToken = trimmed.length > 0;
  const registered = input.registered === true && hasToken;
  const status = normalizePushKitStatus(input.status, registered, hasToken);
  const lastCheckedAtMs =
    typeof input.lastCheckedAtMs === 'number' && Number.isFinite(input.lastCheckedAtMs) && input.lastCheckedAtMs > 0
      ? Math.trunc(input.lastCheckedAtMs)
      : 0;
  const messageCount =
    typeof input.messageCount === 'number' && Number.isFinite(input.messageCount) && input.messageCount >= 0
      ? Math.trunc(input.messageCount)
      : 0;
  return {
    status,
    registered,
    hasToken,
    maskedToken: maskPushKitToken(trimmed),
    tokenLength: trimmed.length,
    lastCheckedAtMs,
    messageCount
  };
}
