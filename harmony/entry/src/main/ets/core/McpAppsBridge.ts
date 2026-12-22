/**
 * Phase 3 SEP-1865 MCP Apps JSON-RPC 2.0 Host Bridge Adapter & 50–100 ms Throttled `morphdom`
 * Streaming HTML Buffer for HarmonyOS ArkWeb Tier 1 offline sandbox.
 *
 * Enforces all RFC 5.1 & 5.2 security invariants:
 * - Instance nonce + main-frame verification on every guest JSON-RPC message
 * - `ui/message` ALWAYS maps to Persona native `reply` confirmation flow (never silent send)
 * - `ui/open-link` ALWAYS validates `https://` / `persona://` allowlist and maps to native `open` confirmation
 * - `ui/size-changed` clamps inline height to `[44..640]` (capped at `CONTENT_MOST = 100_000`)
 * - `ui/notifications/tool-input` strips credential/cookie fields; `tool-input-partial` locks writes until finalized
 * - `StreamingHTMLMorphBuffer` throttles DOM morph updates to `[50..100] ms` and strips/defers `<script>` until finalized
 */

import {
  clampAdaptiveHTMLCardHeight,
  HTML_BRIDGE_TIER,
  HTML_BRIDGE_VERSION,
  HTML_CARD_MAX_URL,
  themeTokensToRecord,
  validateHTMLReplyText
} from './AssistantHTMLCard.ts';
import type {
  HTMLCardDisplayMode,
  HTMLCardRequest,
  HTMLCardThemeTokens
} from './AssistantHTMLCard.ts';

export const SEP_1865_PROTOCOL_VERSION: string = '2026-01-26';
export const MORPH_MIN_THROTTLE_MS: number = 50;
export const MORPH_MAX_THROTTLE_MS: number = 100;
export const MORPH_DEFAULT_THROTTLE_MS: number = 75;

const MAX_RPC_PAYLOAD_LENGTH: number = 32768;
const MAX_SANITIZE_DEPTH: number = 16;
const FORBIDDEN_PROTO_KEYS: Set<string> = new Set<string>(['__proto__', 'constructor', 'prototype']);
const STRIPPED_CREDENTIAL_KEYS: Set<string> = new Set<string>([
  'cookie', 'cookies', 'setcookie', 'authorization', 'proxyauthorization',
  'hubtoken', 'xpersonatoken', 'token', 'password', 'passwd', 'pwd', 'passcode', 'secret',
  'apikey', 'xapikey', 'accesstoken', 'refreshtoken', 'idtoken',
  'authtoken', 'xauthtoken', 'sessiontoken', 'clientsecret', 'privatekey', 'secretkey'
]);

export interface McpAppsHostContext {
  readonly dark: boolean;
  readonly theme: HTMLCardThemeTokens;
  readonly locale: string;
  readonly containerWidth: number;
  readonly displayMode: HTMLCardDisplayMode;
  readonly availableDisplayModes: HTMLCardDisplayMode[];
}

export interface JsonRpcResponse {
  readonly jsonrpc: '2.0';
  readonly id: string | number;
  readonly result?: Record<string, Object>;
  readonly error?: { code: number; message: string };
}

export interface JsonRpcNotification {
  readonly jsonrpc: '2.0';
  readonly method: string;
  readonly params: Record<string, Object>;
}

export interface McpAppsBridgeAction {
  readonly kind: 'none' | 'initialized' | 'resize' | 'request' | 'display_mode';
  readonly response?: JsonRpcResponse;
  readonly height?: number;
  readonly request?: HTMLCardRequest;
  readonly displayMode?: HTMLCardDisplayMode;
}

export interface MorphEmitFrame {
  readonly html: string;
  readonly finalized: boolean;
  readonly scriptsDeferred: boolean;
}

function asRecord(value: Object | null | undefined): Record<string, Object> | undefined {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function text(rec: Record<string, Object>, key: string): string {
  const v = rec[key];
  return typeof v === 'string' ? v as string : '';
}

function rpcId(rec: Record<string, Object>): string | number | undefined {
  const id = rec['id'];
  if (typeof id === 'string' || (typeof id === 'number' && Number.isFinite(id as number))) {
    return id as string | number;
  }
  return undefined;
}

function makeRpcResult(id: string | number | undefined, result: Record<string, Object>): JsonRpcResponse | undefined {
  if (id === undefined) return undefined;
  return { jsonrpc: '2.0', id: id, result: result };
}

function makeRpcError(id: string | number | undefined, code: number, message: string): JsonRpcResponse | undefined {
  if (id === undefined) return undefined;
  return { jsonrpc: '2.0', id: id, error: { code: code, message: message } };
}

function sanitizeToolValue(val: Object, depth: number): Object {
  if (Array.isArray(val)) {
    if (depth >= MAX_SANITIZE_DEPTH) return [] as Object;
    const items = val as Object[];
    const cleanItems: Object[] = [];
    for (let i = 0; i < items.length; i++) {
      cleanItems.push(sanitizeToolValue(items[i], depth + 1));
    }
    return cleanItems as Object;
  }
  const nested = asRecord(val);
  if (nested) {
    if (depth >= MAX_SANITIZE_DEPTH) return {} as Object;
    return sanitizeToolArgs(nested, depth + 1) as Object;
  }
  return val;
}

function sanitizeToolArgs(raw: Record<string, Object>, depth: number = 0): Record<string, Object> {
  const out: Record<string, Object> = {};
  if (depth >= MAX_SANITIZE_DEPTH) return out;
  const keys = Object.keys(raw);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    const lower = key.toLowerCase();
    const compact = lower.replace(/[-_]/g, '');
    if (FORBIDDEN_PROTO_KEYS.has(lower) || STRIPPED_CREDENTIAL_KEYS.has(compact)) continue;
    const val = raw[key];
    out[key] = sanitizeToolValue(val, depth);
  }
  return out;
}

function extractMessageText(params: Record<string, Object>): string {
  const directText = text(params, 'text');
  if (directText) return directText;
  const content = params['content'];
  if (typeof content === 'string') return content as string;
  if (Array.isArray(content)) {
    const parts: string[] = [];
    const items = content as Object[];
    for (let i = 0; i < items.length; i++) {
      const rec = asRecord(items[i]);
      if (rec && text(rec, 'type') === 'text' && text(rec, 'text')) {
        parts.push(text(rec, 'text'));
      }
    }
    return parts.join('\n');
  }
  const rec = asRecord(content);
  if (rec && text(rec, 'type') === 'text') {
    return text(rec, 'text');
  }
  return '';
}

function mapRequestedDisplayMode(
  requested: string,
  available: HTMLCardDisplayMode[]
): HTMLCardDisplayMode {
  const fallback: HTMLCardDisplayMode = available.includes('inline')
    ? 'inline'
    : (available.length > 0 ? available[0] : 'inline');
  if (requested === 'inline') {
    return available.includes('inline') ? 'inline' : fallback;
  }
  if (requested === 'fullscreen') {
    return available.includes('fullscreen') ? 'fullscreen' : fallback;
  }
  if (requested === 'side_panel' || requested === 'pip') {
    if (available.includes('side_panel')) return 'side_panel';
    if (available.includes('fullscreen')) return 'fullscreen';
    return fallback;
  }
  return fallback;
}

export function buildHostContextPayload(ctx: McpAppsHostContext): Record<string, Object> {
  return {
    theme: themeTokensToRecord(ctx.theme) as Object,
    colorScheme: ctx.dark ? 'dark' : 'light',
    locale: ctx.locale || 'en-US',
    containerWidth: ctx.containerWidth > 0 ? Math.round(ctx.containerWidth) : 360,
    displayMode: ctx.displayMode,
    availableDisplayModes: ctx.availableDisplayModes.slice() as Object,
    networkBlocked: true,
    tier: HTML_BRIDGE_TIER
  };
}

/**
 * Stateful SEP-1865 JSON-RPC 2.0 host adapter bound to one sandboxed ArkWeb instance nonce.
 */
export class McpAppsHostBridge {
  private readonly instanceNonce: string;
  private hostContext: McpAppsHostContext;
  private initialized: boolean = false;
  private writesLocked: boolean = false;
  private lastPartialPushMs: number = 0;
  private readonly partialThrottleMs: number;

  constructor(
    instanceNonce: string,
    initialContext: McpAppsHostContext,
    partialThrottleMs: number = MORPH_DEFAULT_THROTTLE_MS
  ) {
    this.instanceNonce = instanceNonce;
    this.hostContext = initialContext;
    this.partialThrottleMs = clampMorphThrottleMs(partialThrottleMs);
  }

  isInitialized(): boolean {
    return this.initialized;
  }

  isWritesLocked(): boolean {
    return this.writesLocked;
  }

  currentContext(): McpAppsHostContext {
    return this.hostContext;
  }

  /**
   * Handles one raw `__personaHost.post(...)` JSON envelope carrying `kind: "rpc"`.
   * Returns `undefined` when the payload is not a valid RPC message for this instance.
   */
  handleGuestEnvelope(
    rawJson: string,
    isMainFrame: boolean,
    urlAllowed: (rawUrl: string) => boolean
  ): McpAppsBridgeAction | undefined {
    if (!isMainFrame || !this.instanceNonce || !rawJson || rawJson.length > MAX_RPC_PAYLOAD_LENGTH) {
      return undefined;
    }
    let parsed: Object;
    try {
      parsed = JSON.parse(rawJson) as Object;
    } catch (_) {
      return undefined;
    }
    const env = asRecord(parsed);
    if (!env || text(env, 'instance') !== this.instanceNonce || text(env, 'kind') !== 'rpc') {
      return undefined;
    }
    const payload = asRecord(env['payload']);
    if (!payload) return undefined;
    return this.handleRpcMessage(payload, urlAllowed);
  }

  handleRpcMessage(
    msg: Record<string, Object>,
    urlAllowed: (rawUrl: string) => boolean
  ): McpAppsBridgeAction {
    const id = rpcId(msg);
    if (text(msg, 'jsonrpc') !== '2.0') {
      return { kind: 'none', response: makeRpcError(id, -32600, 'invalid_jsonrpc') };
    }
    const method = text(msg, 'method');
    const params = asRecord(msg['params']) || {};

    if (method === 'ui/initialize') {
      this.initialized = true;
      return {
        kind: 'initialized',
        response: makeRpcResult(id, {
          protocolVersion: SEP_1865_PROTOCOL_VERSION,
          hostInfo: {
            name: 'persona-harmony',
            version: HTML_BRIDGE_VERSION,
            bridgeVersion: HTML_BRIDGE_VERSION,
            tier: HTML_BRIDGE_TIER
          } as Object,
          hostCapabilities: {
            openLinks: true,
            serverTools: false,
            displayModes: this.hostContext.availableDisplayModes.slice()
          } as Object,
          hostContext: buildHostContextPayload(this.hostContext) as Object
        })
      };
    }

    if (method === 'ui/size-changed' || method === 'ui/notifications/size-changed') {
      const rawHeight = params['height'];
      const height = typeof rawHeight === 'number' ? clampAdaptiveHTMLCardHeight(rawHeight as number) : undefined;
      if (height === undefined) {
        return { kind: 'none', response: makeRpcError(id, -32602, 'invalid_height') };
      }
      return {
        kind: 'resize',
        height: height,
        response: makeRpcResult(id, { height: height })
      };
    }

    if (method === 'ui/message') {
      if (this.writesLocked) {
        return { kind: 'none', response: makeRpcError(id, -32001, 'streaming_write_locked') };
      }
      const rawText = extractMessageText(params);
      const validText = validateHTMLReplyText(rawText);
      if (!validText) {
        return { kind: 'none', response: makeRpcError(id, -32602, 'invalid_message') };
      }
      return {
        kind: 'request',
        request: { kind: 'reply', text: validText, url: '' },
        response: makeRpcResult(id, { requiresConfirmation: true })
      };
    }

    if (method === 'ui/open-link') {
      if (this.writesLocked) {
        return { kind: 'none', response: makeRpcError(id, -32001, 'streaming_write_locked') };
      }
      const targetUrl = text(params, 'url').trim();
      if (
        !targetUrl ||
        targetUrl.length > HTML_CARD_MAX_URL ||
        /[\u0000-\u001F\u007F\s]/.test(targetUrl) ||
        !urlAllowed(targetUrl)
      ) {
        return { kind: 'none', response: makeRpcError(id, -32602, 'url_not_allowed') };
      }
      return {
        kind: 'request',
        request: { kind: 'open', text: '', url: targetUrl },
        response: makeRpcResult(id, { requiresConfirmation: true })
      };
    }

    if (method === 'ui/request-display-mode') {
      const requested = text(params, 'mode');
      const mapped = mapRequestedDisplayMode(requested, this.hostContext.availableDisplayModes);
      this.hostContext = {
        dark: this.hostContext.dark,
        theme: this.hostContext.theme,
        locale: this.hostContext.locale,
        containerWidth: this.hostContext.containerWidth,
        displayMode: mapped,
        availableDisplayModes: this.hostContext.availableDisplayModes
      };
      return {
        kind: 'display_mode',
        displayMode: mapped,
        response: makeRpcResult(id, { mode: mapped })
      };
    }

    return { kind: 'none', response: makeRpcError(id, -32601, 'method_not_found') };
  }

  /** Builds `ui/notifications/tool-input` and unlocks write actions once full tool input arrives. */
  buildToolInputNotification(args: Record<string, Object>): JsonRpcNotification {
    this.writesLocked = false;
    this.lastPartialPushMs = 0;
    return {
      jsonrpc: '2.0',
      method: 'ui/notifications/tool-input',
      params: { arguments: sanitizeToolArgs(args) as Object }
    };
  }

  /**
   * Builds `ui/notifications/tool-input-partial` throttled within `[50..100] ms`.
   * Locks write actions (`ui/message`, `ui/open-link`) until complete `tool-input` arrives.
   * Returns `undefined` if throttled within the current window.
   */
  buildToolInputPartialNotification(
    partialArgs: Record<string, Object>,
    nowMs: number = Date.now()
  ): JsonRpcNotification | undefined {
    this.writesLocked = true;
    if (this.lastPartialPushMs > 0 && nowMs - this.lastPartialPushMs < this.partialThrottleMs) {
      return undefined;
    }
    this.lastPartialPushMs = nowMs;
    return {
      jsonrpc: '2.0',
      method: 'ui/notifications/tool-input-partial',
      params: { arguments: sanitizeToolArgs(partialArgs) as Object }
    };
  }

  /** Updates cached host context and builds `ui/notifications/host-context-changed`. */
  buildHostContextChangedNotification(nextContext: McpAppsHostContext): JsonRpcNotification {
    this.hostContext = nextContext;
    return {
      jsonrpc: '2.0',
      method: 'ui/notifications/host-context-changed',
      params: buildHostContextPayload(nextContext)
    };
  }
}

export function clampMorphThrottleMs(ms: number | undefined): number {
  if (ms === undefined || !Number.isFinite(ms)) return MORPH_DEFAULT_THROTTLE_MS;
  const rounded = Math.round(ms);
  if (rounded < MORPH_MIN_THROTTLE_MS) return MORPH_MIN_THROTTLE_MS;
  if (rounded > MORPH_MAX_THROTTLE_MS) return MORPH_MAX_THROTTLE_MS;
  return rounded;
}

/**
 * Strips `<script>` blocks (including unclosed trailing `<script` fragments) during streaming HTML
 * so `morphdom` applies only `<style>` and static DOM nodes until finalization.
 */
export function stripScriptsForStreaming(html: string): string {
  if (!html) return '';
  let cleaned = html.replace(/<script(?:\s|\/|>)[\s\S]*?<\/script(?:\s[^>]*)?>/gi, '');
  cleaned = cleaned.replace(/<script(?:\s|\/|>|$)[\s\S]*$/gi, '');
  return cleaned;
}

/**
 * 50–100 ms throttled `morphdom` streaming HTML scheduler.
 * Coalesces rapid streaming chunks, strips `<script>` during streaming, and releases full HTML + scripts on `finalize()`.
 */
export class StreamingHTMLMorphBuffer {
  readonly throttleMs: number;
  private lastEmitMs: number = -1;
  private pendingHtml: string | undefined = undefined;
  private finalized: boolean = false;
  private emittedCount: number = 0;

  constructor(throttleMs: number = MORPH_DEFAULT_THROTTLE_MS) {
    this.throttleMs = clampMorphThrottleMs(throttleMs);
  }

  isFinalized(): boolean {
    return this.finalized;
  }

  emittedFrames(): number {
    return this.emittedCount;
  }

  hasPending(): boolean {
    return this.pendingHtml !== undefined;
  }

  /**
   * Pushes the latest cumulative HTML snapshot from a streaming tool output.
   * Returns a `MorphEmitFrame` immediately when the throttle window allows, or `undefined` if coalesced.
   */
  pushChunk(html: string, nowMs: number): MorphEmitFrame | undefined {
    if (this.finalized) return undefined;
    if (this.lastEmitMs < 0 || nowMs - this.lastEmitMs >= this.throttleMs) {
      this.lastEmitMs = nowMs;
      this.pendingHtml = undefined;
      this.emittedCount++;
      const stripped = stripScriptsForStreaming(html);
      return {
        html: stripped,
        finalized: false,
        scriptsDeferred: stripped !== html
      };
    }
    this.pendingHtml = html;
    return undefined;
  }

  /** Flushes any coalesced streaming chunk once the throttle window has elapsed. */
  flushIfReady(nowMs: number): MorphEmitFrame | undefined {
    if (this.finalized || this.pendingHtml === undefined) return undefined;
    if (this.lastEmitMs >= 0 && nowMs - this.lastEmitMs < this.throttleMs) return undefined;
    const html = this.pendingHtml;
    this.pendingHtml = undefined;
    this.lastEmitMs = nowMs;
    this.emittedCount++;
    const stripped = stripScriptsForStreaming(html);
    return {
      html: stripped,
      finalized: false,
      scriptsDeferred: stripped !== html
    };
  }

  /** Finalizes the stream, immediately emitting the complete HTML with deferred `<script>` hydration enabled. */
  finalize(finalHtml: string, nowMs: number): MorphEmitFrame {
    this.finalized = true;
    this.pendingHtml = undefined;
    this.lastEmitMs = nowMs;
    this.emittedCount++;
    return {
      html: finalHtml,
      finalized: true,
      scriptsDeferred: false
    };
  }

  reset(): void {
    this.lastEmitMs = -1;
    this.pendingHtml = undefined;
    this.finalized = false;
    this.emittedCount = 0;
  }
}
