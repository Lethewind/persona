// The Sentry SDK in the web app (docs/web/web.md "Sentry SDK"): lib/error-reports-start.ts loads this chunk only while
// the hello's `features` has `telemetry_sdk`, after the first screen, and stops it when a hello no longer says it. The
// SDK posts its envelopes through the app's own API client to the Persona server (POST /api/v1/telemetry/envelope,
// docs/protocol/protocol.md "Sentry SDK envelopes"), which forwards them to the operator's Sentry-compatible backend:
// the page has neither its address nor its key, only a placeholder DSN the server drops.
//
// It traces page loads, navigations, the app's own API requests (with `traceparent`, so the server continues the same
// trace), Web Vitals, interactions (INP), long tasks and long animation frames, every resource the page loads, user
// timing marks and element timing, back/forward cache restores, and a streamed response until its body is in, at the
// server's own trace ratio. Each request span and each trace's root span carries the connection as the browser says it,
// and a request its sizes and two response headers (lib/sentry/net.ts). It reports an API request the server answered
// with a 5xx, and the browser's own reports (deprecations, interventions, crashes). It takes the page's errors from
// lib/error-hook.ts's listeners (lib/error-reports.ts hands them over while it runs), so they are reported once, here,
// and not to the server's error reports. It records a masked replay of the whole page (lib/sentry/sentry-replay.ts, its
// own chunk) and, where the hub's Document-Policy allows the JS Self-Profiling API (Chromium), profiles the page from the
// start until it closes, slow or not, inside a trace or not. Everything passes lib/sentry/scrub.ts first: no body, no
// cookie, a header only from REQUEST_HEADERS and RESPONSE_HEADERS, every URL as its template.
// Never throws.
import {
  addBreadcrumb,
  bfcacheMetricsIntegration,
  breadcrumbsIntegration,
  browserProfilingIntegration,
  browserSessionIntegration,
  browserTracingIntegration,
  captureException,
  close,
  createTransport,
  dedupeIntegration,
  elementTimingIntegration,
  eventFiltersIntegration,
  fetchStreamPerformanceIntegration,
  functionToStringIntegration,
  getActiveSpan,
  getClient,
  getRootSpan,
  httpClientIntegration,
  httpContextIntegration,
  init,
  linkedErrorsIntegration,
  reportingObserverIntegration,
  spanStreamingIntegration,
  startInactiveSpan,
  uiProfiler,
  userTimingIntegration,
  type BrowserOptions,
  type SeverityLevel,
} from "@sentry/react";
import { registeredModules } from "../../core/module-host";
import { api, ApiError } from "../api";
import { BASE, stripBase } from "../base";
import { parse } from "../router";
import { entryBuild, pageType, regionOf, testidOp } from "../rum/names";
import { pageLife } from "../rum/page-life";
import { awayAttributes, connectionAttributes, loadAttributes, ResourceSizes, responseHeaderAttributes } from "./net";
import { FOREIGN_USER_TIMING, REQUEST_HEADERS, RESPONSE_HEADERS, scrubBreadcrumb, scrubEnvelope, scrubEvent, scrubSpan, type Scrubbers } from "./scrub";

export const SDK_FEATURE = "telemetry_sdk";
/** The forwarding route, under the API (api() adds /api/v1). */
export const TUNNEL_PATH = "/telemetry/envelope";
/** A DSN the SDK needs in order to start; the Persona server drops it from every envelope and uses the backend's. */
export const PLACEHOLDER_DSN = "https://web@persona.invalid/1";
/** The page's own reports are no request of the app's. */
const OWN_REPORTS = /\/api\/v1\/(?:telemetry\/|error-reports)/;
/** The app's own API requests, its reports left out: what is traced, and a 5xx of which is reported. */
const apiRequests = () => new RegExp(`^(?:${escapeRegExp(location.origin)})?${escapeRegExp(BASE)}/api/v1/(?!telemetry/|error-reports)`);
/** A body this big or smaller may go with keepalive as the page is hidden (the browser's limit is 64 KB in all). */
const KEEPALIVE_MOST = 60_000;
/** A body bigger than this goes gzipped (Content-Encoding: gzip, which the server takes). */
const GZIP_FROM = 16_384;
/** How often the profiler hands over a chunk and starts the next. The SDK gives each JS profiler room for 3,000 samples
 *  (30 s at its 10 ms interval) but only rotates them every 60 s, so on its own each minute's chunk stops sampling after
 *  about half a minute (measured on the mock data at CPU 4x: 32 to 40 s of every 60). Rotating sooner keeps it whole. */
const PROFILE_CHUNK_MS = 25_000;
/** The items whose payload the transport scrubs itself (scrub.ts scrubEnvelope): replay recordings and profiles. */
const SCRUBBED_ITEMS = /"type":"(?:replay_recording|profile_chunk|profile)"/;

/** What the transport sends for an envelope: replay recordings scrubbed, and gzipped when it is big; null: not sent. */
async function prepared(body: string | Uint8Array, s: Scrubbers): Promise<{ body: BodyInit; size: number; gzip: boolean } | null> {
  let bytes: Uint8Array;
  if (typeof body === "string") {
    const text = SCRUBBED_ITEMS.test(body) ? scrubEnvelope(body, s) : body;
    if (text === null) return null;
    bytes = new TextEncoder().encode(text);
  } else {
    // a binary envelope is one with a compressed recording, which cannot be scrubbed: never sent
    if (SCRUBBED_ITEMS.test(new TextDecoder().decode(body))) return null;
    bytes = body;
  }
  if (bytes.length > GZIP_FROM && typeof CompressionStream === "function") {
    const gz = await new Response(new Blob([bytes as BlobPart]).stream().pipeThrough(new CompressionStream("gzip"))).arrayBuffer();
    return { body: gz, size: gz.byteLength, gzip: true };
  }
  return { body: bytes as BodyInit, size: bytes.length, gzip: false };
}

/**
 * The SDK streams spans (`traceLifecycle: "stream"`, its default) and, left as it is, sends a trace's spans 500 ms after
 * each segment ends. A request the page makes outside a page load or a navigation is a segment of its own, so that is
 * an envelope per request, and a busy minute ran into the server's 120 envelopes a minute (#38015). Without
 * `flushOnSegmentEnd` a trace's spans go every 5 s, or at 1,000 spans or 5 MB; the SDK still sends what it holds when the
 * page is hidden (its client flushes on `visibilitychange`, browserTracingIntegration on `pagehide`).
 */
export function spanStreaming() {
  return spanStreamingIntegration({ flushOnSegmentEnd: false });
}

/** What the page hands the SDK: the error reporter's scrubbing (passed in so this chunk shares none of its code). */
export interface SentryDeps {
  pathPattern(path: string): string;
  scrubText(text: string): string;
}

/** The running SDK: where the page's errors and its operations' breadcrumbs go, and how to stop it. */
export interface SentryHandle {
  capture(error: unknown, how: { mechanism?: string; level?: SeverityLevel; componentStack?: string | null }): void;
  crumb(category: string, message: string, level: SeverityLevel): void;
  /** A span of the page's own (lib/rum/sheet-bisect.ts, a temporary diagnostic), from start to end in epoch ms. */
  span(name: string, attrs: Record<string, string | number>, start: number, end: number): void;
  stop(): void;
}

function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** A page's type from a URL or a path, as lib/rum/ names it. */
function pageOf(url: string): string {
  try {
    const u = new URL(url, location.href);
    const search = u.search.replace(/^\?/, "");
    return pageType(parse(stripBase(u.pathname), search, u.hash), search, registeredModules().map((m) => m.id));
  } catch {
    return "other";
  }
}

/** The SDK's transport: each envelope through api(), which carries the device's credentials; the server's 429 and its
 *  Retry-After back off the SDK, and `{"enabled": false}` stops it. */
function apiTransport(off: () => void, s: Scrubbers): NonNullable<BrowserOptions["transport"]> {
  return (options) =>
    createTransport(options, async ({ body }) => {
      const out = await prepared(body, s).catch(() => null);
      if (!out) return { statusCode: 200 }; // dropped on purpose: the SDK must not try it again
      try {
        const r = await api<{ enabled?: boolean }>(TUNNEL_PATH, {
          method: "POST",
          body: out.body,
          headers: out.gzip ? { "Content-Type": "text/plain;charset=UTF-8", "Content-Encoding": "gzip" } : { "Content-Type": "text/plain;charset=UTF-8" },
          keepalive: out.size <= KEEPALIVE_MOST,
        });
        if (r?.enabled === false) off();
        return { statusCode: 200 };
      } catch (e) {
        if (!(e instanceof ApiError)) throw e; // no answer: the SDK counts it as a network error
        // the Persona server could not reach its backend: no answer either, which a replay sends again (after 5, 10 and
        // 30 s), where for a status it ends for good (extmgr/sdk_envelope.go: 502 is for an SDK to try again)
        if (e.status === 502) throw e;
        return { statusCode: e.status, headers: { "retry-after": e.retryAfter === undefined ? null : String(e.retryAfter), "x-sentry-rate-limits": null } };
      }
    });
}

/** The share of traces the Persona server keeps of those it starts (its answer's trace_ratio); 0 while it sends none. */
async function traceRatio(): Promise<number> {
  try {
    const r = await api<{ enabled?: boolean; trace_ratio?: number }>("/telemetry/web", { method: "POST", json: { spans: [] } });
    const ratio = r?.trace_ratio;
    return r?.enabled !== false && typeof ratio === "number" && ratio >= 0 && ratio <= 1 ? ratio : 0;
  } catch {
    return 0;
  }
}

/** Starts the SDK; null when it cannot start. */
export async function startSentry(deps: SentryDeps): Promise<SentryHandle | null> {
  try {
    const ratio = await traceRatio();
    const scrubbers: Scrubbers = {
      pathPattern: deps.pathPattern,
      scrubText: deps.scrubText,
      page: pageOf,
      control: (el) => testidOp(el) ?? regionOf(el),
      origin: location.origin,
      base: BASE,
    };
    const build = entryBuild(Array.from(document.querySelectorAll<HTMLScriptElement>('script[type="module"][src]'), (s) => s.src), location.href);
    let stopped = false;
    let stopReplay: (() => void) | null = null;
    let rotate: ReturnType<typeof setInterval> | undefined;
    const sizes = new ResourceSizes();
    // when each request started on the page's clock, for its awayAttributes
    const requestStarts = new WeakMap<object, number>();
    const stop = () => {
      if (stopped) return;
      stopped = true;
      sizes.stop();
      // the profiler and the recorder outlive close(), and the recorder sends past it: both are stopped first
      clearInterval(rotate);
      uiProfiler.stopProfiler();
      stopReplay?.();
      void close(2_000).catch(() => {});
    };
    init({
      dsn: PLACEHOLDER_DSN,
      tunnel: `${BASE}/api/v1${TUNNEL_PATH}`,
      transport: apiTransport(stop, scrubbers),
      release: build ? `persona-web@${build}` : undefined,
      environment: "production",
      // nothing about the user, their cookies, bodies or queries; only the headers listed (scrub.ts)
      dataCollection: {
        userInfo: false,
        cookies: false,
        httpHeaders: { request: { allow: REQUEST_HEADERS }, response: { allow: RESPONSE_HEADERS } },
        httpBodies: [],
        urlQueryParams: false,
        graphQL: { document: false, variables: false },
        genAI: { inputs: false, outputs: false },
      },
      defaultIntegrations: false,
      integrations: [
        eventFiltersIntegration(),
        functionToStringIntegration(),
        linkedErrorsIntegration(),
        dedupeIntegration(),
        breadcrumbsIntegration({ dom: true, fetch: true, xhr: true, history: true, sentry: false }),
        browserSessionIntegration(),
        // the JS Self-Profiling API, where the hub's Document-Policy allows it (Chromium); off by itself elsewhere
        browserProfilingIntegration(),
        browserTracingIntegration({
          beforeStartSpan: (options) => ({ ...options, name: pageOf(location.href) }),
          shouldCreateSpanForRequest: (url) => !OWN_REPORTS.test(url),
          onRequestSpanStart: (span) => {
            span.setAttributes(connectionAttributes());
            requestStarts.set(span, pageLife()?.mark() ?? performance.now()); // a sleep before it is not the request's
          },
          // and how much of the request the page was hidden or frozen and the computer asleep (net.ts, #38414)
          onRequestSpanEnd: (span, info) =>
            span.setAttributes({ ...responseHeaderAttributes(info.headers), ...awayAttributes(requestStarts.get(span), performance.now()) }),
          enableInp: true,
          enableLongTask: true,
          enableLongAnimationFrame: true,
          // every resource: images and media too, each by its URL's template (scrub.ts)
          ignoreResourceSpans: [],
          instrumentBfcacheRestore: true,
          linkPreviousTrace: "in-memory",
        }),
        // an API request the server answered with a 5xx, as an event with its route, status and listed headers
        httpClientIntegration({ failedRequestStatusCodes: [[500, 599]], failedRequestTargets: [apiRequests()] }),
        // the browser's own reports: deprecations, interventions, crashes
        reportingObserverIntegration(),
        // the page's URL (as its template) and the browser's user agent on events
        httpContextIntegration(),
        fetchStreamPerformanceIntegration(),
        bfcacheMetricsIntegration(),
        // a trace's spans every 5 s (#38015), not one envelope per request
        spanStreaming(),
        // the app's own marks and measures only (scrub.ts)
        userTimingIntegration({ ignore: [FOREIGN_USER_TIMING] }),
        elementTimingIntegration(),
      ],
      // every error; traces at the server's own ratio
      sampleRate: 1,
      tracesSampleRate: ratio,
      // the whole session replayed (lib/sentry/sentry-replay.ts); the on-error rate is for a session left out, and none is
      replaysSessionSampleRate: 1,
      replaysOnErrorSampleRate: 1,
      // the whole page profiled, started below and never stopped while the SDK runs, sent as a chunk every
      // PROFILE_CHUNK_MS
      profileSessionSampleRate: 1,
      profileLifecycle: "manual",
      tracePropagationTargets: [apiRequests()],
      propagateTraceparent: true,
      maxBreadcrumbs: 50,
      beforeBreadcrumb: (crumb, hint) => scrubBreadcrumb(crumb, hint, scrubbers),
      beforeSend: (event) => scrubEvent(event, scrubbers),
      beforeSendSpan: (span) => {
        sizes.fill(span.attributes as Record<string, unknown>, span.start_timestamp, location.origin);
        // whether the page loaded visible, and when it was first shown (net.ts loadAttributes)
        if ((span.attributes as Record<string, unknown>)["sentry.op"] === "pageload") Object.assign(span.attributes as object, loadAttributes());
        return scrubSpan(span, scrubbers);
      },
    });
    // the page's hidden, frozen and asleep stretches from now on, for the requests' awayAttributes
    pageLife();
    // a trace's root span (a page load, a navigation, an interaction) carries the connection as it started
    getClient()?.on("spanStart", (span) => {
      if (getRootSpan(span) === span) span.setAttributes(connectionAttributes());
    });
    // the page load's began with init, before that hook was there
    const loading = getActiveSpan();
    if (loading) getRootSpan(loading).setAttributes(connectionAttributes());
    uiProfiler.startProfiler();
    if (typeof (globalThis as { Profiler?: unknown }).Profiler === "function") {
      // stopping sends the chunk so far; starting at once begins the next under the same profiler id
      rotate = setInterval(() => {
        uiProfiler.stopProfiler();
        uiProfiler.startProfiler();
      }, PROFILE_CHUNK_MS);
    }
    // the replay's own chunk, once the SDK runs
    void import("./sentry-replay")
      .then((m) => {
        if (!stopped) stopReplay = m.addReplay(scrubbers);
      })
      .catch(() => {});
    return {
      capture(error, how) {
        if (stopped) return;
        try {
          captureException(error, {
            mechanism: { type: how.mechanism ?? "generic", handled: false },
            captureContext: { level: how.level ?? "error", contexts: how.componentStack ? { react: { componentStack: how.componentStack } } : undefined },
          });
        } catch {
          // an error report is never worth an error
        }
      },
      crumb(category, message, level) {
        if (!stopped) addBreadcrumb({ category, message, level });
      },
      span(name, attrs, start, end) {
        if (stopped) return;
        try {
          const attributes = Object.fromEntries(Object.entries(attrs).map(([k, v]) => [`persona.probe.${k}`, v]));
          startInactiveSpan({ name, op: "ui.probe", startTime: start / 1000, attributes, forceTransaction: true }).end(end / 1000);
        } catch {
          // a diagnostic is never worth an error
        }
      },
      stop,
    };
  } catch {
    return null;
  }
}
