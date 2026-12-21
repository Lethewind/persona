// What the Sentry SDK sends, cut to code-chosen words before it leaves (docs/web/web.md "Sentry SDK"): errors, spans and
// breadcrumbs keep no text the user wrote or sees, no element selector, no URL but a route template, no host, query,
// fragment, user, IP or user agent, no body, and of a request's or a response's headers only those in REQUEST_HEADERS
// and RESPONSE_HEADERS (how it is typed, sized and encoded, how long to wait, and the server's request id). The rules of lib/error-reports.ts and lib/rum/ apply: an API path is its pattern
// (`:id` for every segment that is not one of the API's words), a page is its type, a control its listed
// `data-testid`'s operation or its region. The Persona server forwards what is left as it is; the backend scrubs again.
import type { Breadcrumb, BreadcrumbHint, BrowserOptions, ErrorEvent, Event as SentryEvent } from "@sentry/react";

/** A span as the SDK streams it (the argument of beforeSendSpan). */
export type StreamedSpan = Parameters<NonNullable<BrowserOptions["beforeSendSpan"]>>[0];

export interface Scrubbers {
  /** An API path as a pattern (lib/error-reports.ts pathPattern). */
  pathPattern(path: string): string;
  /** Free text with every URL cut to its path, queries, fragments and e-mail addresses out (lib/error-reports.ts). */
  scrubText(text: string): string;
  /** A page's type from its URL (lib/rum/names.ts pageType of its route). */
  page(url: string): string;
  /** A control by its listed data-testid's operation or its region (lib/rum/names.ts). */
  control(el: Element): string;
  /** The page's origin and the path the app is served under. */
  origin: string;
  base: string;
}

/** A URL the SDK recorded, as it may leave: the app's API under its pattern (`/api/v1/sessions/:id/:id/messages`), the
 *  app's own script files by their path, any other path of the app's origin by its pattern, and `other` for anything
 *  on another origin. Never a host, a query or a fragment. */
export function urlTemplate(raw: string, s: Scrubbers): string {
  let u: URL;
  try {
    u = new URL(raw, s.origin);
  } catch {
    return "other";
  }
  if (u.origin !== s.origin) return "other";
  let path = u.pathname;
  if (s.base && (path === s.base || path.startsWith(s.base + "/"))) path = path.slice(s.base.length) || "/";
  if (path === "/api/v1" || path.startsWith("/api/v1/")) return "/api/v1" + s.pathPattern(path).replace(/^\/$/, "");
  if (/^\/assets\/[A-Za-z0-9_.-]+$/.test(path)) return path;
  return s.pathPattern(path);
}

/** A stack frame's file as it may leave: the app's own scripts as `app:///assets/<file>` (the path the uploaded source
 *  maps are found by), anything else `other`. */
export function frameFile(raw: string | undefined, s: Scrubbers): string | undefined {
  if (!raw) return raw;
  try {
    const u = new URL(raw, s.origin);
    let path = u.pathname;
    if (s.base && path.startsWith(s.base + "/")) path = path.slice(s.base.length);
    if (u.origin === s.origin && /^\/assets\/[A-Za-z0-9_.-]+$/.test(path)) return `app://${path}`;
  } catch {
    // "<anonymous>", "native"
  }
  return "other";
}

/** The only request and response headers that may leave (lowercase): none names the user, the device or a credential. */
export const REQUEST_HEADERS = ["accept", "content-type", "content-length", "content-encoding"];
export const RESPONSE_HEADERS = ["content-type", "content-length", "content-encoding", "cache-control", "retry-after", "vary", "x-request-id"];
/** User timing marks and measures the SDK leaves out (`userTimingIntegration`'s `ignore`): every one but the app's
 *  own, named `persona.` (the Inbox's, lib/inbox.ts `markInbox`). A page's others are its browser extensions', and
 *  would say which the person has installed, with whatever detail they attach. */
export const FOREIGN_USER_TIMING = /^(?!persona\.)/;

/** headers with only the listed names (any case), each value a short line of printable ASCII; undefined for none. */
export function keptHeaders(headers: unknown, listed: readonly string[]): Record<string, string> | undefined {
  if (!headers || typeof headers !== "object") return undefined;
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(headers as Record<string, unknown>)) {
    const name = k.toLowerCase();
    if (listed.includes(name) && typeof v === "string" && /^[\x20-\x7e]{1,200}$/.test(v)) out[name] = v;
  }
  return Object.keys(out).length ? out : undefined;
}

/** The numbers of a request or a response the SDK recorded (`size`, a status) and its listed headers. */
function keptExchange(side: unknown, listed: readonly string[]): Record<string, unknown> | undefined {
  if (!side || typeof side !== "object") return undefined;
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(side as Record<string, unknown>)) if (typeof v === "number") out[k] = v;
  const headers = keptHeaders((side as { headers?: unknown }).headers, listed);
  if (headers) out.headers = headers;
  return Object.keys(out).length ? out : undefined;
}

/** The breadcrumb categories that may leave, and what of them. */
const OWN_REPORTS = /\/api\/v1\/(?:telemetry\/|error-reports)/;

/** A breadcrumb as it may be kept (beforeBreadcrumb): a click or a key press names its control, a request its method,
 *  pattern and status, a navigation the pages' types; console output and the page's own reports are dropped, and any
 *  other breadcrumb keeps only its category, level and scrubbed message. */
export function scrubBreadcrumb(crumb: Breadcrumb, hint: BreadcrumbHint | undefined, s: Scrubbers): Breadcrumb | null {
  const base: Breadcrumb = { type: crumb.type, category: crumb.category, level: crumb.level, timestamp: crumb.timestamp };
  switch (crumb.category) {
    case "console":
      return null;
    case "ui.click":
    case "ui.input": {
      const target = (hint?.event as Event | undefined)?.target;
      return { ...base, message: target instanceof Element ? s.control(target) : "other" };
    }
    case "fetch":
    case "xhr": {
      const data = crumb.data ?? {};
      const url = typeof data.url === "string" ? data.url : "";
      if (OWN_REPORTS.test(url)) return null;
      const out: Record<string, unknown> = { url: urlTemplate(url, s) };
      if (typeof data.method === "string") out.method = data.method.toUpperCase();
      for (const k of ["status_code", "request_body_size", "response_body_size"]) if (typeof data[k] === "number") out[k] = data[k];
      return { ...base, data: out };
    }
    case "navigation": {
      const data = crumb.data ?? {};
      const out: Record<string, unknown> = {};
      if (typeof data.from === "string") out.from = s.page(data.from);
      if (typeof data.to === "string") out.to = s.page(data.to);
      return { ...base, data: out };
    }
  }
  return typeof crumb.message === "string" ? { ...base, message: s.scrubText(crumb.message) } : base;
}

/** An error event as it may leave (beforeSend): no user, server name, extra data or request but its URL's template;
 *  its transaction the page's type; messages scrubbed; frames by the app's own file paths; the page's breadcrumbs as
 *  beforeBreadcrumb kept them. */
export function scrubEvent(event: ErrorEvent, s: Scrubbers): ErrorEvent {
  delete event.user;
  delete event.server_name;
  delete event.extra;
  delete event.modules;
  const request = event.request;
  if (request?.url) {
    event.request = { url: urlTemplate(request.url, s) };
    if (typeof request.method === "string") event.request.method = request.method.toUpperCase();
    const headers = keptHeaders(request.headers, REQUEST_HEADERS);
    if (headers) event.request.headers = headers;
  } else event.request = undefined;
  if (event.message) event.message = s.scrubText(event.message);
  // the SDK names an event's transaction by the page's path (a machine's name, a session's id): its type instead
  if (event.transaction) event.transaction = PAGE.test(event.transaction) ? event.transaction : s.page(event.transaction);
  for (const ex of event.exception?.values ?? []) {
    if (ex.value) ex.value = s.scrubText(ex.value);
    for (const f of ex.stacktrace?.frames ?? []) {
      f.filename = frameFile(f.filename, s);
      f.abs_path = frameFile(f.abs_path, s);
      delete f.vars;
      delete f.pre_context;
      delete f.context_line;
      delete f.post_context;
    }
  }
  const contexts = event.contexts;
  if (contexts) {
    for (const name of Object.keys(contexts)) if (!KEPT_CONTEXTS.has(name)) delete contexts[name];
    const react = contexts.react as { componentStack?: unknown } | undefined;
    if (react && typeof react.componentStack === "string") react.componentStack = s.scrubText(react.componentStack);
    // a failed request's answer (httpClientIntegration): its status, size and listed headers, never its cookies
    if (contexts.response) contexts.response = keptExchange(contexts.response, RESPONSE_HEADERS) ?? {};
  }
  return event;
}

const KEPT_CONTEXTS = new Set(["trace", "react", "os", "browser", "runtime", "response"]);

/** Span attributes that never leave: who and where the user is, an element's selector, the server's address. */
const DROPPED_ATTRIBUTE = /^(?:user\.|client\.|http\.user_agent$|user_agent\.|browser\.script\.invoker$|url\.(?:query|fragment|domain|port|scheme)$|http\.(?:query|fragment|host|flavor)$|server\.(?:address|port)$|net\.|network\.peer|sentry\.replay_id$)/;
/** Span attributes that are URLs: they leave as their template. */
const URL_ATTRIBUTE = /^(?:url\.full|url\.path|url|http\.url|http\.target|browser\.script\.source_url|url\.template)$/;

/** A span as it may leave (beforeSendSpan): a request is its method and its URL's template, an interaction its kind
 *  (never the element), a resource its file's template, a page load or navigation the page's type; attributes that say
 *  who or where the user is go, URLs become their templates and any other text is scrubbed. */
export function scrubSpan(span: StreamedSpan, s: Scrubbers): StreamedSpan {
  const attrs = span.attributes as Record<string, unknown>;
  const text = (key: string) => (typeof attrs[key] === "string" ? (attrs[key] as string) : "");
  const op = text("sentry.op");
  const [nameMethod = "", ...nameUrl] = span.name.split(" ");
  const method = (text("http.request.method") || text("http.method") || nameMethod).toUpperCase();
  const url = text("url.full") || text("http.url") || nameUrl.join(" ");
  for (const key of Object.keys(attrs)) {
    const v = attrs[key];
    if (DROPPED_ATTRIBUTE.test(key)) delete attrs[key];
    else if (typeof v === "string") attrs[key] = URL_ATTRIBUTE.test(key) ? urlTemplate(v, s) : hostless(s.scrubText(v), s);
  }
  if (op === "http.client") span.name = `${method} ${urlTemplate(url, s)}`;
  else if (op === "pageload" || op === "navigation") span.name = PAGE.test(span.name) ? span.name : s.page(span.name);
  else if (op.startsWith("ui.interaction") || op.startsWith("ui.action")) span.name = op;
  else if (op.startsWith("resource.")) span.name = urlTemplate(url || span.name, s);
  else span.name = hostless(s.scrubText(span.name), s);
  // a segment is named as its root span now is (the SDK names a request's by its method and the server's host)
  if (span.is_segment && "sentry.segment.name" in attrs) attrs["sentry.segment.name"] = span.name;
  return span;
}

/** text without the page's own host or any IPv4 address in it. */
function hostless(text: string, s: Scrubbers): string {
  let host = "";
  let hostname = "";
  try {
    ({ host, hostname } = new URL(s.origin));
  } catch {
    // no origin: only addresses go
  }
  for (const h of [host, hostname]) if (h) text = text.split(h).join("<host>");
  return text.replace(/\b(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?\b/g, "<host>");
}

/** A page's type as lib/rum/names.ts names it ("assistant", "session.chat", "settings/labs"). */
const PAGE = /^[a-z][a-z0-9-]*(?:[./][a-z0-9-]+)?$/;

// ── session replay (lib/sentry/sentry-replay.ts) ──────

/** A URL anywhere in a text: absolute, or a path of the app's API. */
const URL_IN_TEXT = /\b[a-z][a-z0-9+.-]*:\/\/[^\s'"<>()]+|\/api\/v1\/[^\s'"<>()]*/gi;

/** text with every URL in it as its template and no host or address left (an attribute's value, a style). */
export function scrubUrls(text: string, s: Scrubbers): string {
  return hostless(text.replace(URL_IN_TEXT, (u) => urlTemplate(u, s)), s);
}

type Recorded = { type?: number; data?: Record<string, unknown> };
type RecordedNode = { attributes?: Record<string, unknown>; textContent?: unknown; childNodes?: unknown[] };

function scrubNode(node: unknown, s: Scrubbers) {
  if (!node || typeof node !== "object") return;
  const n = node as RecordedNode;
  if (n.attributes && typeof n.attributes === "object") {
    for (const [k, v] of Object.entries(n.attributes)) if (typeof v === "string") n.attributes[k] = scrubUrls(v, s);
  }
  if (typeof n.textContent === "string") n.textContent = scrubUrls(n.textContent, s);
  if (Array.isArray(n.childNodes)) for (const c of n.childNodes) scrubNode(c, s);
}

const RRWEB_FULL_SNAPSHOT = 2;
const RRWEB_INCREMENTAL = 3;
const RRWEB_META = 4;
const RRWEB_CUSTOM = 5;
const RRWEB_MUTATION = 0;

/** A recorded event as it may be kept (beforeAddRecordingEvent): the page's DOM with every URL in an attribute or a
 *  style as its template and no host left (its text, inputs and media are masked by the recorder itself), the page's
 *  address as its type, a breadcrumb as scrubBreadcrumb keeps one (no console, no clicked element's text or
 *  attributes), a request or a resource by its template and its numbers. */
export function scrubRecordingEvent<E>(event: E, s: Scrubbers): E | null {
  const e = event as Recorded;
  const data = e.data;
  if (!data) return event;
  switch (e.type) {
    case RRWEB_FULL_SNAPSHOT:
      scrubNode(data.node, s);
      return event;
    case RRWEB_INCREMENTAL:
      if (data.source === RRWEB_MUTATION) {
        for (const add of (data.adds as { node?: unknown }[] | undefined) ?? []) scrubNode(add.node, s);
        for (const change of (data.attributes as { attributes?: Record<string, unknown> }[] | undefined) ?? []) {
          for (const [k, v] of Object.entries(change.attributes ?? {})) if (typeof v === "string") change.attributes![k] = scrubUrls(v, s);
        }
        for (const text of (data.texts as { value?: unknown }[] | undefined) ?? []) if (typeof text.value === "string") text.value = scrubUrls(text.value, s);
      }
      return event;
    case RRWEB_META:
      if (typeof data.href === "string") data.href = `app:///${s.page(data.href)}`;
      return event;
    case RRWEB_CUSTOM: {
      const payload = data.payload as Record<string, unknown> | undefined;
      if (!payload) return event;
      if (data.tag === "breadcrumb") {
        const category = typeof payload.category === "string" ? payload.category : "";
        if (category === "console") return null;
        if (category.startsWith("ui.")) {
          payload.message = category;
          delete payload.data;
        } else {
          const kept = scrubBreadcrumb(payload as Breadcrumb, undefined, s);
          if (!kept) return null;
          data.payload = { ...kept, timestamp: payload.timestamp, type: payload.type };
        }
      } else if (data.tag === "performanceSpan") {
        const op = typeof payload.op === "string" ? payload.op : "";
        if (typeof payload.description === "string") {
          payload.description = op.startsWith("navigation") ? s.page(payload.description) : urlTemplate(payload.description, s);
        }
        const d = payload.data as Record<string, unknown> | undefined;
        if (d) {
          const numbers: Record<string, unknown> = {};
          for (const [k, v] of Object.entries(d)) if (typeof v === "number" || k === "method") numbers[k] = v;
          // an API request's details (sentry-replay.ts networkDetailAllowUrls): sizes and listed headers, no body
          const request = keptExchange(d.request, REQUEST_HEADERS);
          const response = keptExchange(d.response, RESPONSE_HEADERS);
          if (request) numbers.request = request;
          if (response) numbers.response = response;
          payload.data = numbers;
        }
      }
      return event;
    }
  }
  return event;
}

/** A replay's own event as it may leave: the pages it saw by their types, its traces' names without a host, no request,
 *  user or address. */
export function scrubReplayEvent(event: SentryEvent, s: Scrubbers): SentryEvent {
  const e = event as SentryEvent & { urls?: unknown; segment_names?: unknown };
  if (Array.isArray(e.urls)) e.urls = e.urls.map((u) => (typeof u === "string" ? `app:///${s.page(u)}` : "other"));
  // the names its traces' root spans had before beforeSendSpan renamed them (a request's: its method and host)
  if (Array.isArray(e.segment_names)) {
    e.segment_names = e.segment_names.map((n) => (typeof n !== "string" ? "other" : PAGE.test(n) ? n : hostless(s.scrubText(n), s)));
  }
  delete e.user;
  delete e.request;
  delete e.server_name;
  delete e.extra;
  return e;
}

/** A profile (a chunk, or a transaction's) as it may leave: every frame's file by the app's own script path
 *  (app:///assets/<file>, which the deploy's uploaded source maps resolve) or `other`, and the build's debug images only
 *  for the app's own scripts. Function names are the code's own; the profiler takes no arguments or values. */
export function scrubProfile(payload: Record<string, unknown>, s: Scrubbers): Record<string, unknown> {
  const profile = payload.profile as { frames?: { abs_path?: string; filename?: string }[] } | undefined;
  for (const f of profile?.frames ?? []) {
    if (f.abs_path !== undefined) f.abs_path = frameFile(f.abs_path, s);
    if (f.filename !== undefined) f.filename = frameFile(f.filename, s);
  }
  const meta = payload.debug_meta as { images?: { code_file?: string }[] } | undefined;
  if (Array.isArray(meta?.images)) {
    meta.images = meta.images
      .map((image) => ({ ...image, code_file: frameFile(image.code_file, s) }))
      .filter((image) => image.code_file?.startsWith("app://"));
  }
  if (typeof payload.transaction === "string") payload.transaction = hostless(s.scrubText(payload.transaction), s);
  return payload;
}

/** An envelope with its replay recordings and profiles scrubbed (lib/sentry/sentry-start.ts's transport). The replay
 *  recorder hands the SDK its DOM snapshots and mutations without any hook (beforeAddRecordingEvent sees custom events
 *  only) and resolves links, sources and styles to absolute URLs before any mask, so each recording (kept uncompressed
 *  for this) has every event pass scrubRecordingEvent; a profile's frames name its scripts' URLs, so it passes
 *  scrubProfile. Each item's length is set again. null when the envelope cannot be read: it is not sent. */
export function scrubEnvelope(envelope: string, s: Scrubbers): string | null {
  const bytes = new TextEncoder().encode(envelope);
  const decoder = new TextDecoder();
  const NL = 10;
  let at = bytes.indexOf(NL);
  if (at < 0) return null;
  let envelopeOut = `${decoder.decode(bytes.subarray(0, at))}\n`;
  at++;
  while (at < bytes.length) {
    let end = bytes.indexOf(NL, at);
    if (end < 0) end = bytes.length;
    const headerText = decoder.decode(bytes.subarray(at, end));
    at = end + 1;
    if (!headerText.trim()) continue;
    let header: { type?: string; length?: number };
    try {
      header = JSON.parse(headerText);
    } catch {
      return null;
    }
    let payload: Uint8Array;
    if (typeof header.length === "number") {
      payload = bytes.subarray(at, at + header.length);
      at += header.length + 1;
    } else {
      let stop = bytes.indexOf(NL, at);
      if (stop < 0) stop = bytes.length;
      payload = bytes.subarray(at, stop);
      at = stop + 1;
    }
    let text = decoder.decode(payload);
    if (header.type === "replay_recording") {
      const cut = text.indexOf("\n");
      if (cut < 0) return null;
      try {
        const events = JSON.parse(text.slice(cut + 1)) as unknown[];
        const kept = events.map((e) => scrubRecordingEvent(e, s)).filter((e) => e !== null);
        text = `${text.slice(0, cut)}\n${JSON.stringify(kept)}`;
      } catch {
        return null; // compressed or unreadable: never sent unscrubbed
      }
      envelopeOut += `${JSON.stringify({ ...header, length: new TextEncoder().encode(text).length })}\n${text}\n`;
    } else if (header.type === "profile_chunk" || header.type === "profile") {
      try {
        text = JSON.stringify(scrubProfile(JSON.parse(text) as Record<string, unknown>, s));
      } catch {
        return null;
      }
      envelopeOut += `${JSON.stringify({ ...header, ...(typeof header.length === "number" ? { length: new TextEncoder().encode(text).length } : {}) })}\n${text}\n`;
    } else {
      envelopeOut += `${headerText}\n${text}\n`;
    }
  }
  return envelopeOut;
}
