// The site is static files, except /relay/*, the downloads /dl/*.gz, the extension catalog /extensions/catalog.json
// with its icons /extensions/icons/<id> (extensions.mjs), release metadata /releases/data.json (releases.mjs), and
// language selection for HTML pages and 404s (language.mjs).
//
// /dl/*.gz (the public personad, docs/operations/release.md "Publishing personad") come from the R2 bucket bound as DL: a Workers static
// file is at most 25 MiB and personad outgrew it (#2541). publish.sh uploads a release's files to one of two slots,
// <slot>/<name>, and deploys the site with dl/SLOT naming it; the other slot keeps the release before, so a download
// that started before a deploy still finishes. The small files (VERSION, SHA256SUMS, latest.json, SLOT) stay static
// files, deployed with the site: the manifest and the slot it points at change in one deploy.
//
// /dl/<version>/<name>.gz and /dl/<version>/manifest.json come from the bucket's release/<version>/, where publish.sh
// keeps every release (managers fetch the node build of their hub's version there).
//
// /relay/*: the push relay (docs/operations/push-relay.md), which runs elsewhere (`personad relay`)
// and is reached at RELAY_ORIGIN, e.g. a Cloudflare Tunnel hostname. Both values are Worker secrets, not in the repo:
//   npx wrangler secret put RELAY_ORIGIN         # https://<tunnel host>
//   npx wrangler secret put RELAY_PROXY_SECRET   # the relay's proxy_secret
// Without them /relay/* answers 503 and the rest of the site is unchanged.
//
// An entry in front of the Worker (the Hong Kong entry for mainland China, docs/operations/site.md) reaches it at its origin
// hostname, so cf-connecting-ip is the entry's address. The entry sends the client's address in X-Forwarded-For and
// proves itself with x-persona-edge-secret, the Worker secret EDGE_SECRET (`npx wrangler secret put EDGE_SECRET`);
// only then is X-Forwarded-For believed.
import { serveCatalog, serveIcon } from "./extensions.mjs";
import { serveSite } from "./language.mjs";
import { serveReleases } from "./releases.mjs";

function clientAddress(request, env) {
  const own = request.headers.get("cf-connecting-ip") || "";
  const proof = request.headers.get("x-persona-edge-secret");
  if (!env.EDGE_SECRET || !proof || !sameSecret(proof, env.EDGE_SECRET)) return own;
  return (request.headers.get("x-forwarded-for") || "").split(",")[0].trim() || own;
}

function sameSecret(a, b) {
  if (a.length !== b.length) return false;
  let d = 0;
  for (let i = 0; i < a.length; i++) d |= a.charCodeAt(i) ^ b.charCodeAt(i);
  return d === 0;
}

const download = /^\/dl\/([A-Za-z0-9][A-Za-z0-9._-]*\.gz)$/;
// /dl/<version>/<file>: a release kept in the bucket at release/<version>/ (its node builds and manifest.json), where a
// hub's manager fetches the node build of the hub's own version (docs/operations/node-update.md). Never a slot's.
const versioned = /^\/dl\/([A-Za-z0-9][A-Za-z0-9._-]*)\/([A-Za-z0-9][A-Za-z0-9._-]*\.gz|(?:core-)?manifest\.json)$/;

async function servedSlot(request, env) {
  const r = await env.ASSETS.fetch(new Request(new URL("/dl/SLOT", request.url)));
  if (!r.ok) return "";
  const slot = (await r.text()).trim();
  return slot === "a" || slot === "b" ? slot : "";
}

// The bytes R2 returned for a range request, as the start and end (inclusive) of the whole object.
function rangeOf(object) {
  const r = object.range;
  if (!r) return null;
  if ("suffix" in r) {
    const length = Math.min(r.suffix, object.size);
    return { start: object.size - length, end: object.size - 1 };
  }
  const start = r.offset ?? 0;
  const length = r.length ?? object.size - start;
  return { start, end: Math.min(start + length, object.size) - 1 };
}

function stripWeak(tag) {
  return tag.startsWith("W/") || tag.startsWith("w/") ? tag.slice(2) : tag;
}

function etagMatches(header, etag, allowWeak) {
  if (!header || !etag) return false;
  if (header.trim() === "*") return true;
  const target = allowWeak ? stripWeak(etag) : etag;
  if (!allowWeak && (etag.startsWith("W/") || etag.startsWith("w/"))) return false;
  for (const raw of header.split(",")) {
    const candidate = raw.trim();
    if (!candidate) continue;
    if (allowWeak ? stripWeak(candidate) === target : candidate === target) return true;
  }
  return false;
}

function uploadedMillis(object) {
  return object.uploaded instanceof Date ? Math.floor(object.uploaded.getTime() / 1000) * 1000 : NaN;
}

const HTTP_MONTHS = {
  Jan: 0, Feb: 1, Mar: 2, Apr: 3, May: 4, Jun: 5,
  Jul: 6, Aug: 7, Sep: 8, Oct: 9, Nov: 10, Dec: 11,
};
const IMF_FIXDATE = /^(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun), (\d{2}) (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) (\d{4}) (\d{2}):(\d{2}):(\d{2}) GMT$/;
const RFC850_DATE = /^(?:Monday|Tuesday|Wednesday|Thursday|Friday|Saturday|Sunday), (\d{2})-(Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)-(\d{2}) (\d{2}):(\d{2}):(\d{2}) GMT$/;
const ASCTIME_DATE = /^(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun) (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) ( \d|\d{2}) (\d{2}):(\d{2}):(\d{2}) (\d{4})$/;

// Strict RFC 9110 §5.6.7 HTTP-date parser returning UTC milliseconds or NaN.
function parseHttpDate(raw) {
  if (typeof raw !== "string") return NaN;
  raw = raw.trim();
  let day, monthName, year, hour, min, sec;
  let m = IMF_FIXDATE.exec(raw);
  if (m) {
    day = Number(m[1]);
    monthName = m[2];
    year = Number(m[3]);
    hour = Number(m[4]);
    min = Number(m[5]);
    sec = Number(m[6]);
  } else if ((m = RFC850_DATE.exec(raw))) {
    day = Number(m[1]);
    monthName = m[2];
    const yy = Number(m[3]);
    year = yy >= 70 ? 1900 + yy : 2000 + yy;
    hour = Number(m[4]);
    min = Number(m[5]);
    sec = Number(m[6]);
  } else if ((m = ASCTIME_DATE.exec(raw))) {
    monthName = m[1];
    day = Number(m[2].trim());
    hour = Number(m[3]);
    min = Number(m[4]);
    sec = Number(m[5]);
    year = Number(m[6]);
  } else {
    return NaN;
  }
  const month = HTTP_MONTHS[monthName];
  if (month === undefined || hour > 23 || min > 59 || sec > 59) return NaN;
  const ms = Date.UTC(year, month, day, hour, min, sec);
  const d = new Date(ms);
  if (d.getUTCFullYear() !== year || d.getUTCMonth() !== month || d.getUTCDate() !== day) return NaN;
  return ms;
}

// RFC 9110 §13.1.5: If-Range holds a single strong entity-tag or an HTTP-date matching Last-Modified.
function ifRangeMatches(header, object) {
  if (typeof header !== "string") return false;
  const raw = header.trim();
  if (!raw) return false;
  if (raw.startsWith('"') || raw.startsWith("W/") || raw.startsWith("w/")) {
    if (raw.startsWith("W/") || raw.startsWith("w/")) return false;
    if (!object.httpEtag || object.httpEtag.startsWith("W/") || object.httpEtag.startsWith("w/")) return false;
    return raw === object.httpEtag;
  }
  const parsed = parseHttpDate(raw);
  const uploaded = uploadedMillis(object);
  return !Number.isNaN(parsed) && !Number.isNaN(uploaded) && parsed === uploaded;
}

// RFC 9110 §13.2.2 evaluation for conditional HEAD requests against R2 head metadata.
// Returns 412, 304, or 0 when all preconditions pass.
function headPreconditionStatus(headers, object) {
  const ifMatch = headers.get("if-match");
  if (ifMatch !== null) {
    if (!etagMatches(ifMatch, object.httpEtag, false)) return 412;
  } else {
    const ius = headers.get("if-unmodified-since");
    if (ius !== null) {
      const since = parseHttpDate(ius);
      const uploaded = uploadedMillis(object);
      if (!Number.isNaN(since) && !Number.isNaN(uploaded) && uploaded > since) return 412;
    }
  }
  const ifNoneMatch = headers.get("if-none-match");
  if (ifNoneMatch !== null) {
    if (etagMatches(ifNoneMatch, object.httpEtag, true)) return 304;
  } else {
    const ims = headers.get("if-modified-since");
    if (ims !== null) {
      const since = parseHttpDate(ims);
      const uploaded = uploadedMillis(object);
      if (!Number.isNaN(since) && !Number.isNaN(uploaded) && uploaded <= since) return 304;
    }
  }
  return 0;
}

// RFC 9110 §13.2.2 order for unmet GET preconditions when R2 returns metadata without a body.
function preconditionStatus(headers, object) {
  const ifMatch = headers.get("if-match");
  if (ifMatch !== null) {
    if (!etagMatches(ifMatch, object.httpEtag, false)) return 412;
  } else {
    const ius = headers.get("if-unmodified-since");
    if (ius !== null) {
      const since = parseHttpDate(ius);
      const uploaded = uploadedMillis(object);
      if (!Number.isNaN(since) && (Number.isNaN(uploaded) || uploaded > since)) return 412;
    }
  }
  if (headers.has("if-none-match") || headers.has("if-modified-since")) return 304;
  return 412;
}

async function serveDownload(request, env, name, version) {
  if (request.method !== "GET" && request.method !== "HEAD") {
    return new Response("method not allowed", { status: 405, headers: { allow: "GET, HEAD" } });
  }
  if (!env.DL) return new Response("downloads not configured", { status: 503 });
  let key = `release/${version}/${name}`;
  if (version === undefined) {
    const slot = await servedSlot(request, env);
    if (!slot) return new Response("not found", { status: 404 });
    key = `${slot}/${name}`;
  }
  const ifRange = request.headers.get("if-range");
  let ranged = request.method === "GET" && request.headers.has("range");
  if (ranged && ifRange !== null) {
    const head = await env.DL.head(key);
    if (!head) return new Response("not found", { status: 404 });
    ranged = ifRangeMatches(ifRange, head);
  }
  let object = request.method === "HEAD"
    ? await env.DL.head(key)
    : await env.DL.get(key, { onlyIf: request.headers, ...(ranged ? { range: request.headers } : {}) });
  if (!object) return new Response("not found", { status: 404 });
  if (ranged && ifRange !== null && "body" in object && object.body && !ifRangeMatches(ifRange, object)) {
    await object.body.cancel?.();
    ranged = false;
    object = await env.DL.get(key, { onlyIf: request.headers });
    if (!object) return new Response("not found", { status: 404 });
  }
  const headers = new Headers();
  object.writeHttpMetadata(headers);
  if (!headers.has("content-type")) headers.set("content-type", name.endsWith(".json") ? "application/json" : "application/gzip");
  headers.set("etag", object.httpEtag);
  const uploaded = uploadedMillis(object);
  if (!headers.has("last-modified") && !Number.isNaN(uploaded)) {
    headers.set("last-modified", new Date(uploaded).toUTCString());
  }
  headers.set("accept-ranges", "bytes");
  headers.set("cache-control", "public, max-age=0, must-revalidate");
  if (request.method === "HEAD") {
    const status = headPreconditionStatus(request.headers, object);
    if (status) return new Response(null, { status, headers });
    headers.set("content-length", String(object.size));
    return new Response(null, { status: 200, headers });
  }
  // onlyIf did not hold: R2 gives the metadata without a body.
  if (!("body" in object) || !object.body) {
    return new Response(null, { status: preconditionStatus(request.headers, object), headers });
  }
  const range = ranged ? rangeOf(object) : null;
  if (range) {
    if (range.start < 0 || range.end < range.start) {
      await object.body.cancel?.();
      headers.set("content-range", `bytes */${object.size}`);
      return new Response(null, { status: 416, headers });
    }
    headers.set("content-range", `bytes ${range.start}-${range.end}/${object.size}`);
    headers.set("content-length", String(range.end - range.start + 1));
    return new Response(object.body, { status: 206, headers });
  }
  headers.set("content-length", String(object.size));
  return new Response(object.body, { status: 200, headers });
}

const extensionIcon = /^\/extensions\/icons\/([A-Za-z0-9][A-Za-z0-9._-]*)$/;

export default {
  async fetch(request, env, ctx) {
    const url = new URL(request.url);
    if (url.pathname === "/releases/data.json") return serveReleases(request, env, ctx);
    if (url.pathname === "/extensions/catalog.json") return serveCatalog(request, env, ctx);
    const icon = extensionIcon.exec(url.pathname);
    if (icon) return serveIcon(request, env, ctx, icon[1]);
    const dl = download.exec(url.pathname);
    if (dl) return serveDownload(request, env, dl[1]);
    const kept = versioned.exec(url.pathname);
    if (kept) return serveDownload(request, env, kept[2], kept[1]);
    if (!url.pathname.startsWith("/relay/")) return serveSite(request, env);
    if (!env.RELAY_ORIGIN || !env.RELAY_PROXY_SECRET) {
      return Response.json({ error: "push relay not configured" }, { status: 503 });
    }
    let target;
    try {
      target = new URL(url.pathname + url.search, env.RELAY_ORIGIN);
    } catch {
      return Response.json({ error: "push relay not configured" }, { status: 503 });
    }
    if (target.protocol !== "https:" && target.protocol !== "http:") {
      return Response.json({ error: "push relay not configured" }, { status: 503 });
    }
    const headers = new Headers(request.headers);
    headers.delete("cookie");
    headers.delete("x-relay-proxy-secret"); // only the Worker's own counts
    headers.delete("x-persona-edge-secret");
    headers.set("x-relay-proxy-secret", env.RELAY_PROXY_SECRET);
    // The relay rate-limits registration by client address.
    headers.set("x-forwarded-for", clientAddress(request, env));
    try {
      return await fetch(target, { method: request.method, headers, body: request.body, redirect: "manual" });
    } catch {
      return Response.json({ error: "push relay unavailable" }, { status: 502 });
    }
  },
};
