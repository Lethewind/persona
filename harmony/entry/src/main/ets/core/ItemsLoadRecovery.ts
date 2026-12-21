/**
 * Pure error classification and bounded auto-retry policy for `GET /api/v1/sessions/{m}/{s}/items`
 * newest-page load failures (#22336).
 *
 * Aligns with `web/src/views/chat/useTranscript.ts`, `apple/Shared/ItemsLoadRecovery.swift`, and
 * `android/core/data/.../HubChatRepository.kt`.
 *
 * Zero ArkUI or platform dependencies so host `node --test` suites can import directly.
 */

export type ItemsErrorKind = 'timeout' | 'failed' | 'unavailable';

export interface ItemsLoadFailure {
  readonly kind: ItemsErrorKind;
  readonly retryable: boolean;
  /** Localized resource key for the primary banner headline. */
  readonly headlineKey: string;
  /**
   * Optional localized detail sentence explicitly supplied by the Hub (`user_message`).
   * Never contains raw English Go / RPC / transport errors.
   */
  readonly detail: string;
}

/** Bounded backoff delays (ms) for retryable newest-page `/items` failures: 2s -> 5s -> 10s (max 3 attempts). */
export const ITEMS_AUTO_RETRY_DELAYS_MS: readonly number[] = [2000, 5000, 10000];

/** Non-retryable `/items` error codes that must take 0 automatic retries. */
export const NON_RETRYABLE_ITEM_CODES: readonly string[] = [
  'not_found',
  'not_loaded',
  'conversation_deleted',
  'assistant_offline',
  'agent_stopped',
  'forbidden',
  'unauthorized'
];

/** Non-retryable HTTP status codes that must take 0 automatic retries. */
export const NON_RETRYABLE_ITEM_STATUSES: readonly number[] = [401, 403, 404, 409, 410];

export function itemsAutoRetryDelayMs(attempt: number, delays: readonly number[] = ITEMS_AUTO_RETRY_DELAYS_MS): number | null {
  if (!Number.isInteger(attempt) || attempt < 0 || attempt >= delays.length) return null;
  return delays[attempt];
}

export function itemsErrorHeadlineKey(kind: ItemsErrorKind): string {
  if (kind === 'timeout') return 'items_load_timeout';
  if (kind === 'unavailable') return 'items_load_unavailable';
  return 'items_load_failed';
}

function isTimeoutText(text: string): boolean {
  if (!text) return false;
  const lowered = text.toLowerCase();
  return /\btimed?\s*out\b/.test(lowered) ||
    lowered.includes('timeout') ||
    lowered.includes('deadline exceeded') ||
    lowered.includes('transport_failed_2300028') ||
    lowered.includes('transport_failed_28');
}

function looksLikeRawTechnicalError(text: string): boolean {
  const clean = text.trim();
  if (!clean) return true;
  // Reject bare snake_case/kebab-case internal codes.
  if (/^[a-z][a-z0-9]*(?:[_-][a-z0-9]+)*$/.test(clean)) return true;
  const lowered = clean.toLowerCase();
  return lowered.includes('context deadline exceeded') ||
    lowered.includes('context canceled') ||
    lowered.includes('dial tcp') ||
    lowered.includes('connection refused') ||
    lowered.includes('connection reset') ||
    lowered.includes('unexpected eof') ||
    lowered === 'eof' ||
    lowered.startsWith('rpc:') ||
    lowered.startsWith('http ') ||
    lowered.includes('i/o timeout') ||
    lowered.includes('no such host') ||
    lowered.includes('broken pipe') ||
    lowered.includes('tls:') ||
    lowered.includes('transport_failed');
}

function safeDetailMessage(userMessage: string): string {
  const clean = (userMessage || '').trim();
  if (!clean || looksLikeRawTechnicalError(clean)) return '';
  return clean;
}

export interface ItemsErrorInput {
  readonly status: number;
  readonly code: string;
  readonly userMessage?: string;
  readonly message?: string;
  readonly rawBody?: string;
}

/**
 * Classifies a newest-page `/items` error into `timeout` / `failed` / `unavailable`
 * and determines whether bounded automatic retries are permitted.
 *
 * Guarantees:
 * - `NON_RETRYABLE_ITEM_CODES` (`401`/`403`/`404`/`409`/`410`/`not_found`/`not_loaded`/
 *   `conversation_deleted`/`assistant_offline`/`agent_stopped`/`forbidden`/`unauthorized`)
 *   always classify as `unavailable` with `retryable: false` (0 automatic retries).
 * - Timeouts (`408`/`504`/`timeout`/deadline/transport timeout) classify as `timeout` with `retryable: true`.
 * - `429`, `5xx`, and network/transport errors (`status === 0`) classify as `failed` with `retryable: true`.
 * - Raw English Go / transport errors are never exposed in `detail`.
 */
export function classifyItemsLoadFailure(input: ItemsErrorInput): ItemsLoadFailure {
  const status = Number.isFinite(input.status) ? Math.trunc(input.status) : 0;
  const code = (input.code || '').trim().toLowerCase();
  const userMessage = input.userMessage || '';
  const rawMessage = input.message || '';
  const rawBody = input.rawBody || '';

  if (NON_RETRYABLE_ITEM_CODES.includes(code)) {
    return {
      kind: 'unavailable',
      retryable: false,
      headlineKey: itemsErrorHeadlineKey('unavailable'),
      detail: safeDetailMessage(userMessage)
    };
  }

  if (NON_RETRYABLE_ITEM_STATUSES.includes(status) || (status >= 400 && status < 500 && status !== 408 && status !== 429)) {
    return {
      kind: 'unavailable',
      retryable: false,
      headlineKey: itemsErrorHeadlineKey('unavailable'),
      detail: safeDetailMessage(userMessage)
    };
  }

  if (status === 0 && (code === 'request_updated' || code === 'invalid_path' || code === 'invalid_endpoint')) {
    return {
      kind: 'failed',
      retryable: false,
      headlineKey: itemsErrorHeadlineKey('failed'),
      detail: ''
    };
  }

  if (status === 408 || status === 504 || code === 'timeout' || isTimeoutText(code) || isTimeoutText(rawMessage) || isTimeoutText(rawBody)) {
    return {
      kind: 'timeout',
      retryable: true,
      headlineKey: itemsErrorHeadlineKey('timeout'),
      detail: ''
    };
  }

  if (status === 429 || (status >= 500 && status < 600)) {
    return {
      kind: 'failed',
      retryable: true,
      headlineKey: itemsErrorHeadlineKey('failed'),
      detail: safeDetailMessage(userMessage)
    };
  }

  // Network/transport failure (status === 0) or generic read failure.
  if (status === 0) {
    return {
      kind: 'failed',
      retryable: true,
      headlineKey: itemsErrorHeadlineKey('failed'),
      detail: safeDetailMessage(userMessage)
    };
  }

  return {
    kind: 'failed',
    retryable: false,
    headlineKey: itemsErrorHeadlineKey('failed'),
    detail: safeDetailMessage(userMessage)
  };
}

/** Extracts normalized `ItemsErrorInput` from an arbitrary thrown Error / HttpFailure object. */
export function extractItemsErrorInput(error: Object | undefined | null): ItemsErrorInput {
  if (error === undefined || error === null) {
    return { status: 0, code: 'failed' };
  }
  const rec = typeof error === 'object' ? (error as Record<string, Object>) : {};
  const status = typeof rec['status'] === 'number' && Number.isFinite(rec['status'] as number) ? (rec['status'] as number) : 0;
  const code = typeof rec['code'] === 'string' ? (rec['code'] as string) : '';
  const userMessage = typeof rec['userMessage'] === 'string' ? (rec['userMessage'] as string) : '';
  const rawBody = typeof rec['rawBody'] === 'string' ? (rec['rawBody'] as string) : '';
  const message = error instanceof Error ? error.message : (typeof rec['message'] === 'string' ? (rec['message'] as string) : '');
  return {
    status: status,
    code: code || (status === 0 ? message : ''),
    userMessage: userMessage,
    message: message,
    rawBody: rawBody
  };
}

/** Convenience classifier for a caught `Error` or `HttpFailure`. */
export function classifyItemsError(error: Object | undefined | null): ItemsLoadFailure {
  return classifyItemsLoadFailure(extractItemsErrorInput(error));
}

/** Fallback-response failure shown when the Hub returns `fallback: true` (degraded history). */
export const FALLBACK_ITEMS_FAILURE: ItemsLoadFailure = {
  kind: 'failed',
  retryable: true,
  headlineKey: 'items_load_failed',
  detail: ''
};
