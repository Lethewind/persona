// What the Sentry SDK's spans say of the page's link (docs/web/web.md "Sentry SDK"), for lib/sentry/sentry-start.ts:
//
//  - the connection, as navigator.connection and navigator.onLine say when a request or a trace's root span starts
//    (the SDK itself puts the effective type and RTT on page loads and navigations only);
//  - a request's sizes from the browser's resource timing: what came over the wire (`http.response.size`), the body as
//    sent (`http.response.body.size`, gzipped when it was) and as decoded (`http.response.body.decoded_size`), and
//    where it came from (`http.response_delivery_type`). The SDK reads only Content-Length, which a gzipped answer
//    does not have, and takes resource timing for its request spans' times only, and those only for a request
//    without a query; for one with a query the times come from here too;
//  - two of a response's headers: how it was encoded, and the Persona server's request id (the same id as its own log
//    lines for that request);
//  - how much of a request the page was hidden or frozen and the computer asleep (lib/rum/page-life.ts, #38414), so a
//    request of a background tab is told from one held up on the network.
//
// Numbers and closed sets only; never a host, an address, a header's other values or a body. Never throws.

import { pageLife, type PageLife } from "../rum/page-life";

/** Response headers a request span carries, as `http.response.header.<name>`. */
export const SPAN_RESPONSE_HEADERS = ["content-encoding", "x-request-id"];
/** Resource timing entries kept to find a request's sizes: the page's latest requests. */
const KEPT = 300;

type Attrs = Record<string, string | number | boolean>;

interface Connection {
  type?: string;
  effectiveType?: string;
  rtt?: number;
  downlink?: number;
  saveData?: boolean;
}

/** The connection now, under the SDK's own names for it (`network.connection.*`) and `network.online`. */
export function connectionAttributes(nav: { onLine?: boolean; connection?: unknown } | undefined = typeof navigator === "undefined" ? undefined : navigator): Attrs {
  const out: Attrs = {};
  if (!nav) return out;
  out["network.online"] = nav.onLine !== false;
  const c = nav.connection as Connection | undefined;
  if (!c || typeof c !== "object") return out;
  if (typeof c.effectiveType === "string" && /^(?:slow-2g|[234]g)$/.test(c.effectiveType)) out["network.connection.effective_type"] = c.effectiveType;
  if (typeof c.type === "string" && /^[a-z]{2,10}$/.test(c.type)) out["network.connection.type"] = c.type;
  if (typeof c.rtt === "number" && Number.isFinite(c.rtt)) out["network.connection.rtt"] = c.rtt;
  if (typeof c.downlink === "number" && Number.isFinite(c.downlink)) out["network.connection.downlink"] = c.downlink;
  if (typeof c.saveData === "boolean") out["network.connection.save_data"] = c.saveData;
  return out;
}

interface PerfLike {
  getEntriesByType?(type: string): { name: string; startTime: number; type?: string }[];
}

/** How the page loaded, for its page load's span: whether it was visible then (`document.visibility_at_load`, from the
 *  browser's visibility-state entries, which start with the page), when it was first shown if it loaded hidden
 *  (`document.visible_after_ms`: a tab opened or restored in the background paints only once shown, and its page load
 *  and first paint then include the wait), whether the browser had discarded the tab and loaded it again on return
 *  (`document.was_discarded`) and how it came (`navigation.type`: navigate, reload, back_forward, prerender; #36787). Read when
 *  the span leaves, so a page shown in the meantime says when. Whatever the browser does not tell is left out. */
export function loadAttributes(
  perf: PerfLike | undefined = typeof performance === "undefined" ? undefined : performance,
  doc: { wasDiscarded?: unknown } | undefined = typeof document === "undefined" ? undefined : (document as { wasDiscarded?: unknown }),
): Attrs {
  const out: Attrs = {};
  try {
    const states = perf?.getEntriesByType?.("visibility-state") ?? [];
    const first = states[0];
    if (first && (first.name === "visible" || first.name === "hidden")) out["document.visibility_at_load"] = first.name;
    if (first?.name === "hidden") {
      const shown = states.find((e) => e.name === "visible");
      if (shown && Number.isFinite(shown.startTime)) out["document.visible_after_ms"] = Math.round(shown.startTime);
    }
    const nav = perf?.getEntriesByType?.("navigation")?.[0];
    if (nav?.type && /^(?:navigate|reload|back_forward|prerender)$/.test(nav.type)) out["navigation.type"] = nav.type;
  } catch {
    // a browser without these entries: nothing said
  }
  if (typeof doc?.wasDiscarded === "boolean") out["document.was_discarded"] = doc.wasDiscarded;
  return out;
}

/** A response's kept headers as span attributes. */
export function responseHeaderAttributes(headers: { get(name: string): string | null } | undefined): Attrs {
  const out: Attrs = {};
  for (const name of SPAN_RESPONSE_HEADERS) {
    const v = headers?.get(name);
    // a header value of a word or an id: never a sentence, a URL or a list of anything
    if (v && /^[A-Za-z0-9._-]{1,64}$/.test(v)) out[`http.response.header.${name.replace(/-/g, "_")}`] = v;
  }
  return out;
}

interface ResourceEntry {
  name: string;
  initiatorType: string;
  startTime: number;
  fetchStart: number;
  transferSize?: number;
  encodedBodySize?: number;
  decodedBodySize?: number;
  deliveryType?: string;
  nextHopProtocol?: string;
  redirectStart?: number;
  redirectEnd?: number;
  workerStart?: number;
  domainLookupStart?: number;
  domainLookupEnd?: number;
  connectStart?: number;
  secureConnectionStart?: number;
  connectEnd?: number;
  requestStart?: number;
  responseStart?: number;
  responseEnd?: number;
}

/** A resource timing's moments, as the SDK names them on a request span (`http.request.*`). */
const TIMINGS: [keyof ResourceEntry, string][] = [
  ["redirectStart", "redirect_start"],
  ["redirectEnd", "redirect_end"],
  ["workerStart", "worker_start"],
  ["fetchStart", "fetch_start"],
  ["domainLookupStart", "domain_lookup_start"],
  ["domainLookupEnd", "domain_lookup_end"],
  ["connectStart", "connect_start"],
  ["secureConnectionStart", "secure_connection_start"],
  ["connectEnd", "connection_end"],
  ["requestStart", "request_start"],
  ["responseStart", "response_start"],
  ["responseEnd", "response_end"],
];

/** A URL without its query and fragment. */
const bare = (url: string) => url.replace(/[?#].*$/s, "");

/** The page's latest fetch and XHR resource timings, to look a request span's sizes up by its URL and start.
 *
 *  Each entry's times are counted from the page's start on a clock that stops while the computer sleeps; the SDK's
 *  span times are Unix times, corrected after a sleep (`Date.now() - performance.now()`). So each entry is placed in
 *  Unix time with the origin as it was when the entry came: with `performance.timeOrigin` instead, every request after
 *  the computer's first sleep missed its entry (#36708).
 *
 *  The URL is compared without its query: the SDK drops a request's query from `url.full`
 *  (`dataCollection.urlQueryParams: false`) while the browser's entry keeps it, so an exact match finds no request
 *  that had one. For the same reason the SDK finds no entry for such a request either, and leaves its timings out;
 *  `fill` adds them. Two requests to the same path whose starts are within 100 ms of each other may swap entries. */
export class ResourceSizes {
  private entries: { e: ResourceEntry; origin: number }[] = [];
  private observer: PerformanceObserver | null = null;

  /** `origin`: Unix milliseconds at the page clock's zero, as now (the SDK's correction after a sleep). */
  constructor(private origin: () => number = () => (typeof performance === "undefined" ? 0 : Date.now() - performance.now())) {
    if (typeof PerformanceObserver === "undefined") return;
    try {
      this.observer = new PerformanceObserver((list) => this.add(list.getEntries() as unknown as ResourceEntry[]));
      this.observer.observe({ type: "resource", buffered: true });
    } catch {
      this.observer = null;
    }
  }

  add(entries: ResourceEntry[]) {
    const origin = this.origin();
    for (const e of entries) if (e.initiatorType === "fetch" || e.initiatorType === "xmlhttprequest") this.entries.push({ e, origin });
    if (this.entries.length > KEPT) this.entries.splice(0, this.entries.length - KEPT);
  }

  /** The entry of the request to `url` (absolute, its query aside) that started nearest `startMs` (Unix
   *  milliseconds), within 100 ms. */
  private find(url: string, startMs: number): { e: ResourceEntry; origin: number } | null {
    const path = bare(url);
    let best: { e: ResourceEntry; origin: number } | null = null;
    let gap = 100;
    for (const kept of this.entries) {
      if (bare(kept.e.name) !== path) continue;
      const d = Math.abs(kept.origin + (kept.e.fetchStart || kept.e.startTime) - startMs);
      if (d <= gap) {
        best = kept;
        gap = d;
      }
    }
    return best;
  }

  /** An entry's sizes. */
  private sizes(e: ResourceEntry): Attrs {
    const out: Attrs = {};
    if (count(e.transferSize)) out["http.response.size"] = e.transferSize;
    if (count(e.encodedBodySize)) out["http.response.body.size"] = e.encodedBodySize;
    if (count(e.decodedBodySize)) out["http.response.body.decoded_size"] = e.decodedBodySize;
    out["http.response_delivery_type"] = e.deliveryType || "network";
    return out;
  }

  /** An entry's timings as the SDK puts them on a request span whose entry it found: each moment in Unix seconds
   *  (a moment the browser withholds stays 0), the time to first byte in seconds from the page's start, and the
   *  protocol. */
  private timings(e: ResourceEntry, origin: number): Attrs {
    const out: Attrs = {};
    const proto = protocol(e.nextHopProtocol);
    if (proto) [out["network.protocol.name"], out["network.protocol.version"]] = proto;
    for (const [key, attr] of TIMINGS) {
      const v = e[key];
      if (typeof v === "number" && Number.isFinite(v)) out[`http.request.${attr}`] = v ? (origin + v) / 1000 : 0;
    }
    if (count(e.responseStart)) out["http.request.time_to_first_byte"] = e.responseStart / 1000;
    return out;
  }

  /** A request span's attributes with its sizes added, and its timings where the SDK found none, when its entry is
   *  found (StreamedSpan's attributes, start). */
  fill(attrs: Record<string, unknown>, startSeconds: number, origin: string) {
    const url = typeof attrs["url.full"] === "string" ? (attrs["url.full"] as string) : "";
    if (attrs["sentry.op"] !== "http.client" || !url) return;
    let abs: string;
    try {
      abs = new URL(url, origin).href;
    } catch {
      return;
    }
    const sdkTimed = typeof attrs["http.request.fetch_start"] === "number";
    const kept = this.find(abs, (sdkTimed ? (attrs["http.request.fetch_start"] as number) : startSeconds) * 1000);
    if (!kept) return;
    const found = this.sizes(kept.e);
    // Content-Length, where there was one, is the same as the encoded body; it stays as the SDK put it
    if ("http.response.body.size" in attrs) delete found["http.response.body.size"];
    Object.assign(attrs, sdkTimed ? {} : this.timings(kept.e, kept.origin), found);
  }

  stop() {
    this.observer?.disconnect();
    this.observer = null;
    this.entries = [];
  }
}

/** A size or a time that can be put on a span: a finite number, not below 0. */
function count(v: number | undefined): v is number {
  return typeof v === "number" && Number.isFinite(v) && v >= 0;
}

/** The protocol's name and version from `nextHopProtocol` ("h2", "http/1.1"), as the SDK reads it; nothing for a
 *  value that is not a protocol's short name. */
function protocol(p: string | undefined): [string, string] | null {
  if (typeof p !== "string" || !/^[a-z0-9./-]{0,16}$/i.test(p)) return null;
  const slash = p.indexOf("/");
  if (slash >= 0) return [p.slice(0, slash), p.slice(slash + 1).split("/")[0]];
  const m = /^(\D*)(\d.*)$/.exec(p);
  if (m) return [m[1] === "h" ? "http" : m[1], m[2]];
  return [p, "unknown"];
}

/** How much of a request, from start to end on the page's clock (performance.now()), the page was hidden or frozen and
 *  the computer asleep, as `persona.page.hidden_ms`, `persona.page.frozen_ms` and `persona.page.slept_ms`; nothing
 *  outside a browser or for a request whose start is not known. The page's clock, not the SDK's Unix times: the SDK
 *  moves its time origin when it finds the clocks drifted (after a sleep), and a span's times then no longer say when
 *  on the page's clock it ran. */
export function awayAttributes(start: number | undefined, end: number, life: PageLife | null = pageLife()): Attrs {
  if (!life || typeof start !== "number" || !Number.isFinite(start) || !Number.isFinite(end)) return {};
  const away = life.away(start, end);
  return { "persona.page.hidden_ms": away.hidden_ms, "persona.page.frozen_ms": away.frozen_ms, "persona.page.slept_ms": away.slept_ms };
}
