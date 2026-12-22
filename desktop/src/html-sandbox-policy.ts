import type {
  DesktopHtmlSandboxBounds,
  DesktopHtmlSandboxDisplayMode,
  DesktopHtmlSandboxOpenOptions,
  DesktopHtmlSandboxResult,
  DesktopHtmlSandboxStatus,
  DesktopHtmlSandboxUpdateOptions,
} from "../../spec/desktop-bridge.js";
import { allowPinnedSessionRequest } from "./tls-pin.js";
import type { HubPin } from "./tls-pin.js";
import { parseDeepLink } from "./urls.js";

/** Mode advertised over DesktopBridge.htmlSandbox when Electron Tier 1 guards are active. */
export const HTML_SANDBOX_MODE = "electron-webrequest" as const;

/**
 * Non-persistent memory-only Electron partition for detached `side_panel` / `fullscreen` HTML cards.
 * Intentionally omits the `persist:` prefix so it never writes cookies or storage to disk and stays
 * completely isolated from `persist:hub-<sha256>`.
 */
export const HTML_SANDBOX_PARTITION = "persona-assistant-html" as const;

/** Prefix used on inline sandboxed iframe `name` attributes alongside `about:srcdoc` detection. */
export const HTML_SANDBOX_FRAME_MARKER = "persona-html-sandbox:";

/** Upper bounds protecting main process memory and window compositing from abusive payloads. */
export const HTML_SANDBOX_MAX_HTML_BYTES = 256 * 1024;
export const HTML_SANDBOX_MAX_VIEWS = 4;
export const HTML_SANDBOX_MAX_TEXT_LENGTH = 8_000;
export const HTML_SANDBOX_MAX_DIMENSION = 16_384;
export const HTML_SANDBOX_MAX_RESIZE_HEIGHT = 100_000;

const DETACHED_CSP_CONTENT = [
  "default-src 'none'",
  "script-src 'unsafe-inline'",
  "style-src 'unsafe-inline'",
  "img-src data:",
  "font-src data:",
  "connect-src 'none'",
  "frame-src 'none'",
  "worker-src 'none'",
  "object-src 'none'",
  "media-src 'none'",
  "base-uri 'none'",
  "form-action 'none'",
].join("; ");

const DETACHED_CSP_META = `<meta http-equiv="Content-Security-Policy" content="${DETACHED_CSP_CONTENT}">`;

const INLINE_DATA_IMAGE = /^data:image\/(?:png|gif|jpeg|jpg|webp|avif);base64,[A-Za-z0-9+/=\s]+$/i;
const INLINE_DATA_FONT = /^data:font\/(?:woff2|woff|ttf|otf);base64,[A-Za-z0-9+/=\s]+$/i;
const OPAQUE_MODULE_BLOB = /^blob:null\/[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
export const VALID_HTML_SANDBOX_VIEW_ID = /^[A-Za-z0-9_.:-]{1,128}$/;

/** Structural subset of Electron's `WebFrameMain` for pure policy tests. */
export interface FrameLike {
  readonly parent: FrameLike | null;
  readonly url: string;
  readonly name?: string | undefined;
  readonly origin?: string | undefined;
  readonly frameTreeNodeId?: number | undefined;
}

/** Structural subset of `WebContentsWillFrameNavigateEventParams`. */
export interface FrameNavigateLike {
  readonly url: string;
  readonly isMainFrame: boolean;
  readonly frame: FrameLike | null | undefined;
  readonly initiator?: FrameLike | null | undefined;
}

/** Structural subset of `OnBeforeRequestListenerDetails`. */
export interface BeforeRequestLike {
  readonly url: string;
  readonly resourceType?: string | undefined;
  readonly frame?: FrameLike | null | undefined;
  readonly initiatorOrigin?: string | undefined;
  readonly referrer?: string | undefined;
}

/** Structural subset of `setWindowOpenHandler`'s `HandlerDetails`. */
export interface WindowOpenLike {
  readonly frameName?: string | undefined;
  readonly referrer?: { readonly url?: string | undefined } | undefined;
}

/** Minimal IPC surface consumed by `installDesktopIPC`. */
export interface DesktopHtmlSandboxIPC {
  status(): DesktopHtmlSandboxStatus;
  openDetached(raw: unknown): Promise<DesktopHtmlSandboxResult>;
  updateDetached(raw: unknown): Promise<DesktopHtmlSandboxResult>;
  closeDetached(id?: unknown): Promise<void>;
  closeAll(): void;
}

/** Status object reported when guards are unverified or absent (triggers Web Lane 2A fallback). */
export function unverifiedHtmlSandboxStatus(): DesktopHtmlSandboxStatus {
  return {
    mode: HTML_SANDBOX_MODE,
    verified: false,
    frameMarker: HTML_SANDBOX_FRAME_MARKER,
    partition: HTML_SANDBOX_PARTITION,
  };
}

/** True for `about:srcdoc` (including fragment/query variants). */
export function isAboutSrcdocURL(raw: string | undefined): boolean {
  if (typeof raw !== "string") return false;
  const normalized = raw.trim().toLowerCase();
  return normalized === "about:srcdoc"
    || normalized.startsWith("about:srcdoc#")
    || normalized.startsWith("about:srcdoc?");
}

/**
 * True when `frame` is an inline sandboxed subframe or a descendant of one.
 * Never classifies the top-level main frame (`parent === null`) as sandboxed.
 */
export function isSandboxedFrame(
  frame: FrameLike | null | undefined,
  trackedIds?: ReadonlySet<number>,
): boolean {
  if (!frame || frame.parent === null) return false;
  let current: FrameLike | null | undefined = frame;
  let depth = 0;
  while (current && current.parent !== null && depth < 32) {
    depth++;
    if (isAboutSrcdocURL(current.url)) return true;
    if (typeof current.name === "string" && current.name.startsWith(HTML_SANDBOX_FRAME_MARKER)) return true;
    if (current.origin === "null") return true;
    if (trackedIds && typeof current.frameTreeNodeId === "number" && trackedIds.has(current.frameTreeNodeId)) {
      return true;
    }
    current = current.parent;
  }
  return Boolean(current && current.parent !== null);
}

/**
 * Policy for `webContents.on("will-frame-navigate")` on the hub window.
 *
 * - Any navigation initiated by a sandboxed subframe is unconditionally blocked.
 * - A sandboxed subframe may only commit `about:srcdoc` when initiated by a non-sandboxed parent (the hub page).
 * - All other navigations of a sandboxed subframe (including `location.href`, `location.replace`, `<meta refresh>`,
 *   `<form>` submission, link clicks, `file:`, `data:`, `blob:`, `javascript:`, `http:`, `https:`) are blocked.
 */
export function shouldBlockFrameNavigation(
  params: FrameNavigateLike,
  trackedIds?: ReadonlySet<number>,
): boolean {
  if (isSandboxedFrame(params.initiator, trackedIds)) return true;
  if (params.isMainFrame) return false;
  const targetSandboxed = isSandboxedFrame(params.frame, trackedIds);
  if (isAboutSrcdocURL(params.url)) {
    return false;
  }
  return targetSandboxed;
}

/** True when a `window.open` request originated from an inline sandboxed iframe (defense-in-depth). */
export function isSandboxedWindowOpen(details: WindowOpenLike): boolean {
  if (isAboutSrcdocURL(details.referrer?.url)) return true;
  if (typeof details.frameName === "string" && details.frameName.startsWith(HTML_SANDBOX_FRAME_MARKER)) return true;
  return false;
}

/** Non-network inline raster image and font data URLs permitted inside sandboxed HTML cards. */
export function isAllowedInlineDataSubresource(rawURL: string, resourceType?: string): boolean {
  if (resourceType === "image") return INLINE_DATA_IMAGE.test(rawURL);
  if (resourceType === "font") return INLINE_DATA_FONT.test(rawURL);
  return false;
}

/** True when a request on the hub session originated from an inline sandboxed subframe or opaque origin. */
export function isSandboxedSessionRequest(
  details: BeforeRequestLike,
  trackedIds?: ReadonlySet<number>,
): boolean {
  if (isSandboxedFrame(details.frame, trackedIds)) return true;
  if (details.initiatorOrigin === "null") return true;
  if (isAboutSrcdocURL(details.referrer)) return true;
  return false;
}

/**
 * Unified `webRequest.onBeforeRequest` verdict for the hub session (`hubPartition`).
 *
 * Sandboxed subframes may load `about:srcdoc` and inline raster/font data. Only the direct opaque Web bundle
 * frame may also load local `blob:null` module scripts. Non-sandboxed hub requests keep their SPKI pin restrictions.
 */
export function allowHubSessionRequest(
  details: BeforeRequestLike,
  pin: HubPin | undefined,
  trackedIds?: ReadonlySet<number>,
): boolean {
  if (isSandboxedSessionRequest(details, trackedIds)) {
    if (details.resourceType === "subFrame" && isAboutSrcdocURL(details.url)) return true;
    if (details.resourceType === "script") {
      const { frame } = details;
      return frame?.parent?.parent === null && frame.origin === "null" && isAboutSrcdocURL(frame.url)
        && frame.name === `${HTML_SANDBOX_FRAME_MARKER}web-bundle` && OPAQUE_MODULE_BLOB.test(details.url);
    }
    return isAllowedInlineDataSubresource(details.url, details.resourceType);
  }
  return allowPinnedSessionRequest(details.url, pin);
}

/**
 * `webRequest.onBeforeRequest` verdict for the dedicated non-persistent `persona-assistant-html` session.
 *
 * Allows only `about:blank` initial view setup, an exact one-shot authorized `data:text/html` main-frame document
 * registered by the host immediately before `loadURL`, and non-script inline raster/font `data:` subresources.
 * Every other request across all schemes is unconditionally cancelled.
 */
export function allowDetachedSandboxRequest(
  details: BeforeRequestLike,
  consumeAuthorizedDocument?: (url: string) => boolean,
): boolean {
  const lowered = details.url.trim().toLowerCase();
  if (details.resourceType === "mainFrame") {
    if (lowered === "about:blank") return true;
    return consumeAuthorizedDocument?.(details.url) === true;
  }
  return isAllowedInlineDataSubresource(details.url, details.resourceType);
}

function isHtmlWhitespace(ch: number): boolean {
  return ch === 0x20 || ch === 0x09 || ch === 0x0a || ch === 0x0c || ch === 0x0d;
}

/** Skip optional leading BOM, ASCII whitespace, HTML5 comments, and leading `<!DOCTYPE ...>` declarations. */
function skipHtmlPrologue(html: string, start: number, allowDoctype: boolean): number {
  let i = start;
  const len = html.length;
  if (i === 0 && html.charCodeAt(0) === 0xfeff) i++;
  while (i < len) {
    if (isHtmlWhitespace(html.charCodeAt(i))) {
      i++;
      continue;
    }
    if (html.startsWith("<!--", i)) {
      if (html.startsWith("<!-->", i)) {
        i += 5;
        continue;
      }
      if (html.startsWith("<!--->", i)) {
        i += 6;
        continue;
      }
      const endMatch = /--!?>/g;
      endMatch.lastIndex = i + 4;
      const m = endMatch.exec(html);
      if (!m) return len;
      i = m.index + m[0].length;
      continue;
    }
    if (allowDoctype && /^<!doctype\b/i.test(html.slice(i, i + 10))) {
      // Per HTML5 DOCTYPE tokenization, the first `>` terminates the DOCTYPE regardless of quotes.
      const gt = html.indexOf(">", i + 9);
      if (gt === -1) return len;
      i = gt + 1;
      continue;
    }
    break;
  }
  return i;
}

/**
 * If `html` at `start` starts with an opening `<tagName ...>` tag (following HTML5 attribute tokenization),
 * return the index immediately after its closing `>`; otherwise return -1.
 */
function matchOpenTagEnd(html: string, start: number, tagName: string): number {
  const len = html.length;
  const prefixLen = 1 + tagName.length;
  if (start + prefixLen >= len || html.charCodeAt(start) !== 0x3c) return -1;
  if (html.slice(start + 1, start + prefixLen).toLowerCase() !== tagName) return -1;
  const afterName = html.charCodeAt(start + prefixLen);
  if (afterName !== 0x3e && afterName !== 0x2f && !isHtmlWhitespace(afterName)) return -1;

  let state: "before_name" | "name" | "after_name" | "before_value" | "quoted" | "unquoted" = "before_name";
  let quote = 0;
  for (let i = start + prefixLen; i < len; i++) {
    const ch = html.charCodeAt(i);
    if (state === "before_name") {
      if (isHtmlWhitespace(ch) || ch === 0x2f) continue;
      if (ch === 0x3e) return i + 1;
      state = "name";
    } else if (state === "name") {
      if (ch === 0x3e) return i + 1;
      if (ch === 0x3d) state = "before_value";
      else if (isHtmlWhitespace(ch)) state = "after_name";
      // HTML5 §13.2.5.33 -> §13.2.5.40: '/' enters self-closing start tag state, so any
      // following non-'>' character (including '=') reconsumes in before_attribute_name.
      else if (ch === 0x2f) state = "before_name";
    } else if (state === "after_name") {
      if (isHtmlWhitespace(ch)) continue;
      if (ch === 0x3d) state = "before_value";
      else if (ch === 0x3e) return i + 1;
      else if (ch === 0x2f) state = "before_name";
      else state = "name";
    } else if (state === "before_value") {
      if (isHtmlWhitespace(ch)) continue;
      if (ch === 0x22 || ch === 0x27) {
        quote = ch;
        state = "quoted";
      } else if (ch === 0x3e) {
        return i + 1;
      } else {
        state = "unquoted";
      }
    } else if (state === "quoted") {
      if (ch === quote) state = "before_name";
    } else {
      // Unquoted HTML5 attribute values treat quotes as literal characters and terminate on whitespace or `>`.
      if (isHtmlWhitespace(ch)) state = "before_name";
      else if (ch === 0x3e) return i + 1;
    }
  }
  return -1;
}

/** Ensure a detached HTML document always carries a strict offline CSP meta tag in its real head as defense-in-depth. */
export function prepareDetachedHtmlDocument(html: string): string {
  // Always inject DETACHED_CSP_META: browsers intersect multiple CSP meta tags, so untrusted HTML
  // containing a permissive CSP (or literal `http-equiv=content-security-policy` text) cannot suppress ours.
  const firstTag = skipHtmlPrologue(html, 0, true);
  const headEnd = matchOpenTagEnd(html, firstTag, "head");
  if (headEnd !== -1) {
    return `${html.slice(0, headEnd)}${DETACHED_CSP_META}${html.slice(headEnd)}`;
  }
  const htmlEnd = matchOpenTagEnd(html, firstTag, "html");
  if (htmlEnd !== -1) {
    const afterHtml = skipHtmlPrologue(html, htmlEnd, false);
    const nestedHeadEnd = matchOpenTagEnd(html, afterHtml, "head");
    if (nestedHeadEnd !== -1) {
      return `${html.slice(0, nestedHeadEnd)}${DETACHED_CSP_META}${html.slice(nestedHeadEnd)}`;
    }
    return `${html.slice(0, htmlEnd)}<head>${DETACHED_CSP_META}</head>${html.slice(htmlEnd)}`;
  }
  return `<!doctype html><html><head><meta charset="utf-8">${DETACHED_CSP_META}</head><body>${html}</body></html>`;
}

/** Encode a prepared HTML document as a base64 `data:text/html` URL for the isolated memory partition. */
export function encodeDetachedHtmlDataURL(html: string): string {
  const prepared = prepareDetachedHtmlDocument(html);
  return `data:text/html;charset=utf-8;base64,${Buffer.from(prepared, "utf8").toString("base64")}`;
}

/** Validate an `open(url)` target from a detached HTML card (only `https:` or safe `persona:` deep links). */
export function isAllowedBridgeOpenURL(raw: string): boolean {
  if (!raw || raw.length > 2048 || /[\u0000-\u001f\u007f\s]/.test(raw)) return false;
  let parsed: URL;
  try {
    parsed = new URL(raw);
  } catch {
    return false;
  }
  if (parsed.username || parsed.password) return false;
  if (parsed.protocol === "https:") return true;
  if (parsed.protocol === "persona:") return parseDeepLink(raw)?.kind === "open";
  return false;
}

function parseBounds(value: unknown): DesktopHtmlSandboxBounds | undefined {
  if (!value || typeof value !== "object") return undefined;
  const b = value as Record<string, unknown>;
  const x = typeof b.x === "number" && Number.isFinite(b.x) ? Math.round(b.x) : NaN;
  const y = typeof b.y === "number" && Number.isFinite(b.y) ? Math.round(b.y) : NaN;
  const width = typeof b.width === "number" && Number.isFinite(b.width) ? Math.round(b.width) : NaN;
  const height = typeof b.height === "number" && Number.isFinite(b.height) ? Math.round(b.height) : NaN;
  if (!Number.isFinite(x) || !Number.isFinite(y) || !Number.isFinite(width) || !Number.isFinite(height)) {
    return undefined;
  }
  if (
    x < -HTML_SANDBOX_MAX_DIMENSION || x > HTML_SANDBOX_MAX_DIMENSION ||
    y < -HTML_SANDBOX_MAX_DIMENSION || y > HTML_SANDBOX_MAX_DIMENSION ||
    width < 0 || width > HTML_SANDBOX_MAX_DIMENSION ||
    height < 0 || height > HTML_SANDBOX_MAX_DIMENSION
  ) {
    return undefined;
  }
  return { x, y, width, height };
}

function parseDisplayMode(value: unknown): DesktopHtmlSandboxDisplayMode | undefined {
  return value === "side_panel" || value === "fullscreen" ? value : undefined;
}

export function parseOpenDetachedOptions(raw: unknown): DesktopHtmlSandboxOpenOptions | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const o = raw as Record<string, unknown>;
  if (typeof o.id !== "string" || !VALID_HTML_SANDBOX_VIEW_ID.test(o.id)) return undefined;
  const displayMode = parseDisplayMode(o.displayMode);
  if (!displayMode) return undefined;
  if (typeof o.html !== "string" || Buffer.byteLength(o.html, "utf8") > HTML_SANDBOX_MAX_HTML_BYTES) return undefined;
  if (typeof o.nonce !== "string" || o.nonce.length === 0 || o.nonce.length > 128) return undefined;
  const bounds = parseBounds(o.bounds);
  if (!bounds) return undefined;
  return {
    id: o.id,
    displayMode,
    html: o.html,
    nonce: o.nonce,
    bounds,
    ...(typeof o.dark === "boolean" ? { dark: o.dark } : {}),
  };
}

export function parseUpdateDetachedOptions(raw: unknown): DesktopHtmlSandboxUpdateOptions | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const o = raw as Record<string, unknown>;
  if (typeof o.id !== "string" || !VALID_HTML_SANDBOX_VIEW_ID.test(o.id)) return undefined;
  if (o.html !== undefined && (typeof o.html !== "string" || Buffer.byteLength(o.html, "utf8") > HTML_SANDBOX_MAX_HTML_BYTES)) {
    return undefined;
  }
  let bounds: DesktopHtmlSandboxBounds | undefined;
  if (o.bounds !== undefined) {
    bounds = parseBounds(o.bounds);
    if (!bounds) return undefined;
  }
  let displayMode: DesktopHtmlSandboxDisplayMode | undefined;
  if (o.displayMode !== undefined) {
    displayMode = parseDisplayMode(o.displayMode);
    if (!displayMode) return undefined;
  }
  if (o.dark !== undefined && typeof o.dark !== "boolean") return undefined;
  if (o.visible !== undefined && typeof o.visible !== "boolean") return undefined;
  return {
    id: o.id,
    ...(typeof o.html === "string" ? { html: o.html } : {}),
    ...(bounds ? { bounds } : {}),
    ...(displayMode ? { displayMode } : {}),
    ...(typeof o.dark === "boolean" ? { dark: o.dark } : {}),
    ...(typeof o.visible === "boolean" ? { visible: o.visible } : {}),
  };
}

/** Run synchronous policy self-probes that must pass before advertising `verified: true`. */
export function verifyHtmlSandboxPolicies(): boolean {
  const inlineFrame: FrameLike = {
    parent: { parent: null, url: "https://hub.example/", origin: "https://hub.example" },
    url: "about:srcdoc",
    name: `${HTML_SANDBOX_FRAME_MARKER}selfcheck`,
    origin: "null",
    frameTreeNodeId: 99,
  };
  const tracked = new Set<number>([99]);

  if (!shouldBlockFrameNavigation({ url: "https://attacker.invalid/leak", isMainFrame: false, frame: inlineFrame, initiator: inlineFrame }, tracked)) {
    return false;
  }
  if (!shouldBlockFrameNavigation({ url: "https://attacker.invalid/refresh", isMainFrame: false, frame: inlineFrame, initiator: null }, tracked)) {
    return false;
  }
  if (shouldBlockFrameNavigation({ url: "about:srcdoc", isMainFrame: false, frame: inlineFrame, initiator: inlineFrame.parent }, tracked)) {
    return false;
  }
  for (const probe of [
    "https://attacker.invalid/fetch",
    "http://127.0.0.1:1/xhr",
    "ws://attacker.invalid/ws",
    "wss://attacker.invalid/wss",
    "file:///etc/hosts",
  ]) {
    if (allowHubSessionRequest({ url: probe, resourceType: "xhr", frame: inlineFrame, initiatorOrigin: "null" }, undefined, tracked)) {
      return false;
    }
    if (allowDetachedSandboxRequest({ url: probe, resourceType: "xhr" })) {
      return false;
    }
  }
  if (allowDetachedSandboxRequest({ url: "data:text/html;charset=utf-8;base64,PGh0bWw+", resourceType: "mainFrame" })) {
    return false;
  }
  return true;
}
