// node --test site/worker.test.mjs
import assert from "node:assert/strict";
import test from "node:test";
import { readFile } from "node:fs/promises";
import worker from "./worker.mjs";
import { FRESH_MS } from "./extensions.mjs";

test("legal pages link to the existing product support footer without placeholder contacts", async () => {
  const home = await readFile(new URL("./public/index.html", import.meta.url), "utf8");
  assert.match(home, /<footer id="contact">/);
  assert.match(home, /href="mailto:[^"@]+@[^"@]+"/);
  assert.match(home, /href="https:\/\/github\.com\/nwverse\/persona\/issues\/new\/choose"/);
  for (const page of ["privacy", "terms"]) {
    const html = await readFile(new URL(`./public/${page}/index.html`, import.meta.url), "utf8");
    assert.match(html, /<h2>联系<\/h2>\s*<p><a href="\/#contact">/);
    assert.doesNotMatch(html, /mailto:|person@example\.com/);
    assert.match(html, /自托管的个人 AI 助手/);
    assert.match(html, /不提供托管账号/);
    assert.match(html, /虚构数据演示/);
  }
});

test("privacy policy discloses relay identifiers and technical diagnostics without claiming no collection", async () => {
  const html = await readFile(new URL("./public/privacy/index.html", import.meta.url), "utf8");
  assert.doesNotMatch(html, /Persona 不收集、不出售、不与任何第三方共享用户数据/);
  assert.match(html, /短哈希、推送类型、响应状态、耗时和大小/);
  assert.match(html, /连接错误日志可能包含带推送标识的请求地址/);
  assert.match(html, /日志不记录通知正文/);
  assert.match(html, /不用于广告或跨 App 追踪/);
  assert.match(html, /中继不保存设备列表/);
  assert.match(html, /无法加密，所以经中继时中继能看到/);
});

const assets = { fetch: async (req) => new Response("asset " + new URL(req.url).pathname) };

test("static paths are the site's files", async () => {
  const r = await worker.fetch(new Request("https://site.example/privacy/"), { ASSETS: assets });
  assert.equal(await r.text(), "asset /privacy/");
});

test("/relay/* without the secrets is 503", async () => {
  const r = await worker.fetch(new Request("https://site.example/relay/v1/health"), { ASSETS: assets });
  assert.equal(r.status, 503);
});

test("/relay/* goes to the relay with the proxy secret and the client address", async () => {
  let seen;
  globalThis.fetch = async (url, init) => {
    seen = { url: String(url), init };
    return new Response("{}", { status: 200 });
  };
  const req = new Request("https://site.example/relay/v1/push?x=1", {
    method: "POST", body: '{"type":"alert"}',
    headers: { authorization: "Bearer g", cookie: "a=b", "x-relay-proxy-secret": "forged", "cf-connecting-ip": "198.51.100.7" },
  });
  const r = await worker.fetch(req, { ASSETS: assets, RELAY_ORIGIN: "https://origin.example", RELAY_PROXY_SECRET: "s3cret" });
  assert.equal(r.status, 200);
  assert.equal(seen.url, "https://origin.example/relay/v1/push?x=1");
  const h = seen.init.headers;
  assert.equal(h.get("x-relay-proxy-secret"), "s3cret");
  assert.equal(h.get("x-forwarded-for"), "198.51.100.7");
  assert.equal(h.get("authorization"), "Bearer g");
  assert.equal(h.get("cookie"), null);
  assert.equal(seen.init.method, "POST");
});

function relayRequest(headers) {
  return new Request("https://site.example/relay/v1/register", { method: "POST", body: "{}", headers });
}

async function forwardedFor(headers, env) {
  let seen;
  globalThis.fetch = async (url, init) => { seen = init.headers; return new Response("{}"); };
  await worker.fetch(relayRequest(headers), { ASSETS: assets, RELAY_ORIGIN: "https://origin.example", RELAY_PROXY_SECRET: "s3cret", ...env });
  return seen;
}

test("an entry with the edge secret passes the client's address on", async () => {
  const h = await forwardedFor({ "cf-connecting-ip": "203.0.113.9", "x-forwarded-for": "198.51.100.7, 192.0.2.1", "x-persona-edge-secret": "edge" }, { EDGE_SECRET: "edge" });
  assert.equal(h.get("x-forwarded-for"), "198.51.100.7");
  assert.equal(h.get("x-persona-edge-secret"), null);
});

test("X-Forwarded-For is not believed without the right edge secret", async () => {
  for (const [headers, env] of [
    [{ "cf-connecting-ip": "203.0.113.9", "x-forwarded-for": "198.51.100.7" }, { EDGE_SECRET: "edge" }],
    [{ "cf-connecting-ip": "203.0.113.9", "x-forwarded-for": "198.51.100.7", "x-persona-edge-secret": "wrong" }, { EDGE_SECRET: "edge" }],
    [{ "cf-connecting-ip": "203.0.113.9", "x-forwarded-for": "198.51.100.7", "x-persona-edge-secret": "edge" }, {}],
  ]) {
    const h = await forwardedFor(headers, env);
    assert.equal(h.get("x-forwarded-for"), "203.0.113.9");
    assert.equal(h.get("x-persona-edge-secret"), null);
  }
});

// A fake R2 bucket: objects by key, with the parts of R2's API serveDownload uses.
function bucket(objects, uploaded = new Date("2026-12-01T12:00:00Z")) {
  const meta = (key) => {
    const data = objects[key];
    return {
      key, size: data.length, httpEtag: `"${key}"`, uploaded,
      writeHttpMetadata(h) { h.set("content-type", "application/gzip"); },
    };
  };
  return {
    calls: [],
    async head(key) { this.calls.push(["head", key]); return key in objects ? meta(key) : null; },
    async get(key, opts = {}) {
      this.calls.push(["get", key, opts]);
      if (!(key in objects)) return null;
      const m = meta(key);
      const onlyIf = opts.onlyIf;
      if (onlyIf?.get) {
        const im = onlyIf.get("if-match");
        if (im !== null) {
          if (im !== "*" && im !== m.httpEtag) return m;
        } else {
          const ius = onlyIf.get("if-unmodified-since");
          if (ius !== null && m.uploaded.getTime() > Date.parse(ius)) return m;
        }
        const inm = onlyIf.get("if-none-match");
        if (inm !== null) {
          if (inm === "*" || inm === m.httpEtag) return m;
        } else {
          const ims = onlyIf.get("if-modified-since");
          if (ims !== null && m.uploaded.getTime() <= Date.parse(ims)) return m;
        }
      }
      let data = objects[key];
      const header = opts.range?.get?.("range");
      if (header) {
        const [, a, b] = /bytes=(\d*)-(\d*)/.exec(header);
        if (a === "") { m.range = { suffix: Number(b) }; data = data.slice(-Number(b)); }
        else { const s = Number(a), e = b === "" ? data.length - 1 : Number(b); m.range = { offset: s, length: e - s + 1 }; data = data.slice(s, e + 1); }
      }
      return { ...m, body: new Blob([data]).stream() };
    },
  };
}

const dlAssets = (slot) => ({
  fetch: async (req) => {
    const p = new URL(req.url).pathname;
    if (p === "/dl/SLOT") return slot === null ? new Response("nope", { status: 404 }) : new Response(slot + "\n");
    return new Response("asset " + p);
  },
});

test("/dl/*.gz comes from the served slot of the bucket", async () => {
  const DL = bucket({ "b/personad-linux-amd64.gz": "new bytes", "a/personad-linux-amd64.gz": "old bytes" });
  const r = await worker.fetch(new Request("https://site.example/dl/personad-linux-amd64.gz"), { ASSETS: dlAssets("b"), DL });
  assert.equal(r.status, 200);
  assert.equal(await r.text(), "new bytes");
  assert.equal(r.headers.get("content-length"), "9");
  assert.equal(r.headers.get("content-type"), "application/gzip");
  assert.equal(r.headers.get("accept-ranges"), "bytes");
});

test("/dl/*.gz HEAD gives the size without reading the object", async () => {
  const DL = bucket({ "a/personad-linux-amd64.gz": "0123456789" });
  const r = await worker.fetch(new Request("https://site.example/dl/personad-linux-amd64.gz", { method: "HEAD" }), { ASSETS: dlAssets("a"), DL });
  assert.equal(r.status, 200);
  assert.equal(r.headers.get("content-length"), "10");
  assert.deepEqual(DL.calls.map((c) => c[0]), ["head"]);
});

test("/dl/*.gz serves a range so a cut download resumes", async () => {
  const DL = bucket({ "a/x.gz": "0123456789" });
  const env = { ASSETS: dlAssets("a"), DL };
  let r = await worker.fetch(new Request("https://site.example/dl/x.gz", { headers: { range: "bytes=4-" } }), env);
  assert.equal(r.status, 206);
  assert.equal(await r.text(), "456789");
  assert.equal(r.headers.get("content-range"), "bytes 4-9/10");
  assert.equal(r.headers.get("content-length"), "6");
  r = await worker.fetch(new Request("https://site.example/dl/x.gz", { headers: { range: "bytes=-3" } }), env);
  assert.equal(await r.text(), "789");
  assert.equal(r.headers.get("content-range"), "bytes 7-9/10");
  r = await worker.fetch(new Request("https://site.example/dl/x.gz", { headers: { range: "bytes=5-99" } }), env);
  assert.equal(r.status, 206);
  assert.equal(await r.text(), "56789");
  assert.equal(r.headers.get("content-range"), "bytes 5-9/10");
  assert.equal(r.headers.get("content-length"), "5");
  for (const header of ["bytes=10-", "bytes=20-30", "bytes=-0"]) {
    r = await worker.fetch(new Request("https://site.example/dl/x.gz", { headers: { range: header } }), env);
    assert.equal(r.status, 416, header);
    assert.equal(r.headers.get("content-range"), "bytes */10", header);
    assert.equal(await r.text(), "", header);
  }
});

test("/dl/* evaluates HTTP If-Range preconditions per RFC 9110 §13.1.5", async () => {
  const uploaded = new Date("2026-12-01T12:00:00.456Z");
  const DL = bucket({
    "b/x.gz": "0123456789",
    "release/v2/x.gz": "abcdefghij",
  }, uploaded);
  const env = { ASSETS: dlAssets("b"), DL };
  const get = (path, headers) => worker.fetch(new Request(`https://site.example${path}`, { headers }), env);

  // Matching strong ETag and matching HTTP-date (truncated to seconds) serve 206 Partial Content.
  for (const [path, validator, wantBody] of [
    ["/dl/x.gz", '"b/x.gz"', "456789"],
    ["/dl/x.gz", "Tue, 01 Dec 2026 12:00:00 GMT", "456789"],
    ["/dl/v2/x.gz", '"release/v2/x.gz"', "efghij"],
  ]) {
    const r = await get(path, { range: "bytes=4-", "if-range": validator });
    assert.equal(r.status, 206, `${path} ${validator}`);
    assert.equal(await r.text(), wantBody, `${path} ${validator}`);
    assert.equal(r.headers.get("content-range"), "bytes 4-9/10", `${path} ${validator}`);
    assert.equal(r.headers.get("content-length"), "6", `${path} ${validator}`);
  }

  // Matching ETag with unsatisfiable range still returns 416.
  const badRangeMatch = await get("/dl/x.gz", { range: "bytes=20-", "if-range": '"b/x.gz"' });
  assert.equal(badRangeMatch.status, 416);
  assert.equal(badRangeMatch.headers.get("content-range"), "bytes */10");

  // Unmet If-Range (old ETag, weak ETag, wildcard, multi-tag, older/newer date, non-HTTP-date, garbage)
  // ignores Range (even if out-of-bounds for the new shorter object) and returns full 200 OK.
  for (const [validator, range] of [
    ['"a/x.gz"', "bytes=4-"],
    ['"a/x.gz"', "bytes=50-"],
    ['W/"b/x.gz"', "bytes=4-"],
    ['w/"b/x.gz"', "bytes=4-"],
    ["*", "bytes=4-"],
    ['"b/x.gz", "a/x.gz"', "bytes=4-"],
    ["Mon, 30 Nov 2026 12:00:00 GMT", "bytes=4-"],
    ["Wed, 02 Dec 2026 12:00:00 GMT", "bytes=4-"],
    ["2026-12-01T12:00:00Z", "bytes=4-"],
    ["not-a-validator", "bytes=4-"],
    ["", "bytes=4-"],
  ]) {
    const r = await get("/dl/x.gz", { range, "if-range": validator });
    assert.equal(r.status, 200, `${validator} (${range})`);
    assert.equal(await r.text(), "0123456789", `${validator} (${range})`);
    assert.equal(r.headers.get("content-range"), null, `${validator} (${range})`);
    assert.equal(r.headers.get("content-length"), "10", `${validator} (${range})`);
  }

  // RFC 9110 §13.2.2 precedence: If-Match / If-None-Match take precedence over If-Range.
  const failedMatch = await get("/dl/x.gz", { range: "bytes=4-", "if-range": '"a/x.gz"', "if-match": '"wrong"' });
  assert.equal(failedMatch.status, 412);
  const notMod = await get("/dl/x.gz", { range: "bytes=4-", "if-range": '"a/x.gz"', "if-none-match": '"b/x.gz"' });
  assert.equal(notMod.status, 304);

  // If-Range without Range is ignored and does not trigger an extra HEAD call.
  const callsBefore = DL.calls.length;
  const noRange = await get("/dl/x.gz", { "if-range": '"a/x.gz"' });
  assert.equal(noRange.status, 200);
  assert.equal(await noRange.text(), "0123456789");
  assert.deepEqual(DL.calls.slice(callsBefore).map((c) => c[0]), ["get"]);

  // Object rotation between head() and get(): cancels stale partial stream and returns full 200 OK of the new object.
  let version = 1;
  let cancelledStale = false;
  const rotatingDL = {
    async head(key) {
      return {
        key, size: 10, httpEtag: version === 1 ? '"v1"' : '"v2"', uploaded,
        writeHttpMetadata(h) { h.set("content-type", "application/gzip"); },
      };
    },
    async get(key, opts = {}) {
      // Simulate release rotating between head() (v1) and get() (v2).
      version = 2;
      const data = "NEWRELEASE!!";
      const ranged = Boolean(opts.range?.get?.("range"));
      const slice = ranged ? data.slice(4) : data;
      const body = new ReadableStream({
        start(controller) {
          controller.enqueue(new TextEncoder().encode(slice));
          controller.close();
        },
        cancel() {
          if (ranged) cancelledStale = true;
        },
      });
      return {
        key,
        size: data.length,
        httpEtag: '"v2"',
        uploaded,
        ...(ranged ? { range: { offset: 4, length: slice.length } } : {}),
        writeHttpMetadata(h) { h.set("content-type", "application/gzip"); },
        body,
      };
    },
  };
  const rotated = await worker.fetch(
    new Request("https://site.example/dl/x.gz", { headers: { range: "bytes=4-", "if-range": '"v1"' } }),
    { ASSETS: dlAssets("b"), DL: rotatingDL },
  );
  assert.equal(rotated.status, 200);
  assert.equal(await rotated.text(), "NEWRELEASE!!");
  assert.equal(rotated.headers.get("etag"), '"v2"');
  assert.equal(rotated.headers.get("content-range"), null);
  assert.equal(rotated.headers.get("content-length"), "12");
  assert.equal(cancelledStale, true, "stale partial R2 body must be cancelled before full fallback");
});

test("/dl/*.gz answers 304 when the client has it", async () => {
  const DL = bucket({ "a/x.gz": "0123456789" });
  const env = { ASSETS: dlAssets("a"), DL };
  let r = await worker.fetch(new Request("https://site.example/dl/x.gz", { headers: { "if-none-match": '"a/x.gz"' } }), env);
  assert.equal(r.status, 304);
  r = await worker.fetch(new Request("https://site.example/dl/x.gz", {
    headers: { "if-modified-since": "Tue, 01 Dec 2026 12:00:00 GMT" },
  }), env);
  assert.equal(r.status, 304);
  r = await worker.fetch(new Request("https://site.example/dl/x.gz", {
    headers: { "if-match": '"a/x.gz"', "if-modified-since": "Tue, 01 Dec 2026 12:00:00 GMT" },
  }), env);
  assert.equal(r.status, 304);
  r = await worker.fetch(new Request("https://site.example/dl/x.gz", {
    headers: { "if-match": '"wrong"', "if-none-match": '"a/x.gz"' },
  }), env);
  assert.equal(r.status, 412);
  r = await worker.fetch(new Request("https://site.example/dl/x.gz", {
    headers: { "if-unmodified-since": "Mon, 30 Nov 2026 00:00:00 GMT", "if-none-match": '"other"' },
  }), env);
  assert.equal(r.status, 412);
});

test("/dl/*.gz HEAD evaluates conditional request headers without reading the object", async () => {
  const DL = bucket({ "a/x.gz": "0123456789" });
  const env = { ASSETS: dlAssets("a"), DL };
  const head = (headers) => worker.fetch(new Request("https://site.example/dl/x.gz", { method: "HEAD", headers }), env);
  for (const [headers, want] of [
    [{ "if-none-match": '"a/x.gz"' }, 304],
    [{ "if-none-match": 'W/"a/x.gz"' }, 304],
    [{ "if-none-match": "*" }, 304],
    [{ "if-modified-since": "Tue, 01 Dec 2026 12:00:00 GMT" }, 304],
    [{ "if-none-match": '"other"', "if-modified-since": "Tue, 01 Dec 2026 12:00:00 GMT" }, 200],
    [{ "if-match": '"wrong"', "if-none-match": '"a/x.gz"' }, 412],
    [{ "if-match": 'W/"a/x.gz"' }, 412],
    [{ "if-match": '"a/x.gz"', "if-modified-since": "Tue, 01 Dec 2026 12:00:00 GMT" }, 304],
    [{ "if-unmodified-since": "Mon, 30 Nov 2026 00:00:00 GMT" }, 412],
    [{ "if-unmodified-since": "Tue, 01 Dec 2026 12:00:00 GMT" }, 200],
    [{ "if-modified-since": "not-a-date" }, 200],
    [{ "if-modified-since": "2026-12-01T12:00:00Z" }, 200],
    [{ "if-modified-since": "9999" }, 200],
    [{ "if-unmodified-since": "2026-01-01" }, 200],
    [{ "if-unmodified-since": "1" }, 200],
    [{ "if-modified-since": "Tuesday, 01-Dec-26 12:00:00 GMT" }, 304],
    [{ "if-modified-since": "Tue Dec  1 12:00:00 2026" }, 304],
    [{ "if-unmodified-since": "Monday, 30-Nov-26 00:00:00 GMT" }, 412],
    [{ "if-modified-since": "  Tue, 01 Dec 2026 12:00:00 GMT  " }, 304],
  ]) {
    const r = await head(headers);
    assert.equal(r.status, want, JSON.stringify(headers));
    assert.equal(await r.text(), "");
    assert.equal(r.headers.get("etag"), '"a/x.gz"');
    if (want === 200) assert.equal(r.headers.get("content-length"), "10", JSON.stringify(headers));
  }
  assert.ok(DL.calls.every((c) => c[0] === "head"), "HEAD never reads object bodies");
});

test("/dl/*.gz GET ignores non-HTTP-date If-Unmodified-Since when classifying unmet onlyIf", async () => {
  const uploaded = new Date("2026-12-01T12:00:00Z");
  // Simulates R2 ignoring an invalid non-HTTP-date If-Unmodified-Since and rejecting on matching If-None-Match.
  const rfcDL = {
    async get(key) {
      return {
        key, size: 10, httpEtag: '"a/x.gz"', uploaded,
        writeHttpMetadata(h) { h.set("content-type", "application/gzip"); },
      };
    },
  };
  for (const invalidDate of ["2026-01-01", "2026-01-01T00:00:00Z", "1"]) {
    const r = await worker.fetch(new Request("https://site.example/dl/x.gz", {
      headers: { "if-unmodified-since": invalidDate, "if-none-match": '"a/x.gz"' },
    }), { ASSETS: dlAssets("a"), DL: rfcDL });
    assert.equal(r.status, 304, invalidDate);
  }
});

test("/dl/* emits Last-Modified from R2 uploaded timestamp for caching and If-Range round-trips", async () => {
  const uploadedSubSec = new Date("2026-12-01T12:00:00.789Z");
  const expected = "Tue, 01 Dec 2026 12:00:00 GMT";
  const DL = bucket({ "a/x.gz": "0123456789", "release/v1/x.gz": "abcdefghij" }, uploadedSubSec);
  const env = { ASSETS: dlAssets("a"), DL };

  // GET 200 on both slot and versioned paths emits IMF-fixdate Last-Modified truncated to whole seconds.
  for (const path of ["/dl/x.gz", "/dl/v1/x.gz"]) {
    const r = await worker.fetch(new Request(`https://site.example${path}`), env);
    assert.equal(r.status, 200, path);
    assert.equal(r.headers.get("last-modified"), expected, path);
  }

  // Emitted Last-Modified round-trips directly into If-Range (206) and HEAD If-Modified-Since (304).
  const initial = await worker.fetch(new Request("https://site.example/dl/x.gz"), env);
  const lastModified = initial.headers.get("last-modified");
  assert.equal(lastModified, expected);

  const partial = await worker.fetch(new Request("https://site.example/dl/x.gz", {
    headers: { range: "bytes=4-", "if-range": lastModified },
  }), env);
  assert.equal(partial.status, 206);
  assert.equal(partial.headers.get("last-modified"), expected);
  assert.equal(await partial.text(), "456789");

  const head200 = await worker.fetch(new Request("https://site.example/dl/x.gz", { method: "HEAD" }), env);
  assert.equal(head200.status, 200);
  assert.equal(head200.headers.get("last-modified"), expected);

  const head304 = await worker.fetch(new Request("https://site.example/dl/x.gz", {
    method: "HEAD",
    headers: { "if-modified-since": lastModified },
  }), env);
  assert.equal(head304.status, 304);
  assert.equal(head304.headers.get("last-modified"), expected);

  const range416 = await worker.fetch(new Request("https://site.example/dl/x.gz", {
    headers: { range: "bytes=99-" },
  }), env);
  assert.equal(range416.status, 416);
  assert.equal(range416.headers.get("last-modified"), expected);

  // Conditional GET 304 and 412 responses also carry Last-Modified per RFC 9110 §15.4.5.
  const exactDL = bucket({ "a/x.gz": "0123456789" }, new Date("2026-12-01T12:00:00Z"));
  const exactEnv = { ASSETS: dlAssets("a"), DL: exactDL };
  const get304 = await worker.fetch(new Request("https://site.example/dl/x.gz", {
    headers: { "if-modified-since": expected },
  }), exactEnv);
  assert.equal(get304.status, 304);
  assert.equal(get304.headers.get("last-modified"), expected);

  const get412 = await worker.fetch(new Request("https://site.example/dl/x.gz", {
    headers: { "if-unmodified-since": "Mon, 30 Nov 2026 00:00:00 GMT" },
  }), exactEnv);
  assert.equal(get412.status, 412);
  assert.equal(get412.headers.get("last-modified"), expected);
});

test("/relay/* returns 503 on invalid RELAY_ORIGIN and 502 on upstream fetch failure", async () => {
  for (const origin of ["not a url", "javascript:alert(1)"]) {
    const r = await worker.fetch(new Request("https://site.example/relay/v1/health"), {
      ASSETS: assets, RELAY_ORIGIN: origin, RELAY_PROXY_SECRET: "s3cret",
    });
    assert.equal(r.status, 503, origin);
    assert.deepEqual(await r.json(), { error: "push relay not configured" });
  }
  const origFetch = globalThis.fetch;
  try {
    globalThis.fetch = async () => { throw new TypeError("fetch failed"); };
    const r = await worker.fetch(new Request("https://site.example/relay/v1/push", { method: "POST", body: "{}" }), {
      ASSETS: assets, RELAY_ORIGIN: "https://origin.example", RELAY_PROXY_SECRET: "s3cret",
    });
    assert.equal(r.status, 502);
    assert.deepEqual(await r.json(), { error: "push relay unavailable" });
  } finally {
    globalThis.fetch = origFetch;
  }
});

test("/dl/*.gz is 404 for a missing file or no slot, 405 for other methods", async () => {
  const DL = bucket({ "a/x.gz": "x" });
  let r = await worker.fetch(new Request("https://site.example/dl/y.gz"), { ASSETS: dlAssets("a"), DL });
  assert.equal(r.status, 404);
  r = await worker.fetch(new Request("https://site.example/dl/x.gz"), { ASSETS: dlAssets(null), DL });
  assert.equal(r.status, 404);
  r = await worker.fetch(new Request("https://site.example/dl/x.gz"), { ASSETS: dlAssets("../etc"), DL });
  assert.equal(r.status, 404);
  r = await worker.fetch(new Request("https://site.example/dl/x.gz", { method: "PUT", body: "x" }), { ASSETS: dlAssets("a"), DL });
  assert.equal(r.status, 405);
});

test("the other files under /dl/ stay the site's static files", async () => {
  for (const name of ["VERSION", "SHA256SUMS", "latest.json", "SLOT"]) {
    const r = await worker.fetch(new Request("https://site.example/dl/" + name), { ASSETS: dlAssets("a"), DL: bucket({}) });
    if (name !== "SLOT") assert.equal(await r.text(), "asset /dl/" + name);
  }
  // deeper paths, other files under a version and a dot-dot are not downloads
  for (const p of ["/dl/a/b/x.gz", "/dl/v1/latest.json", "/dl/../x.gz", "/dl/v1/.x.gz"]) {
    const r = await worker.fetch(new Request("https://site.example" + p), { ASSETS: dlAssets("a"), DL: bucket({ "a/b/x.gz": "x" }) });
    assert.equal(await r.text(), "asset " + new URL("https://site.example" + p).pathname, p);
  }
});

test("/dl/<version>/ comes from the kept release, never a slot", async () => {
  const DL = bucket({
    "release/v1-202611060000/personad-linux-amd64.gz": "kept bytes", "release/v1-202611060000/manifest.json": '{"version":"v1"}',
    "release/v1-202611060000/core-manifest.json": '{"version":"v1","edition":"core"}',
    "a/personad-linux-amd64.gz": "slot bytes",
  });
  const env = { ASSETS: dlAssets("a"), DL };
  let r = await worker.fetch(new Request("https://site.example/dl/v1-202611060000/personad-linux-amd64.gz"), env);
  assert.equal(r.status, 200);
  assert.equal(await r.text(), "kept bytes");
  r = await worker.fetch(new Request("https://site.example/dl/v1-202611060000/manifest.json"), env);
  assert.equal(await r.text(), '{"version":"v1"}');
  r = await worker.fetch(new Request("https://site.example/dl/v1-202611060000/personad-linux-amd64.gz", { headers: { range: "bytes=5-" } }), env);
  assert.equal(r.status, 206);
  assert.equal(await r.text(), "bytes");
  r = await worker.fetch(new Request("https://site.example/dl/v1-202611060000/personad-linux-amd64.gz", { method: "HEAD" }), env);
  assert.equal(r.headers.get("content-length"), "10");
  r = await worker.fetch(new Request("https://site.example/dl/a/personad-linux-amd64.gz"), env); // a slot is not a version
  assert.equal(r.status, 404);
  r = await worker.fetch(new Request("https://site.example/dl/v2/manifest.json"), env);
  assert.equal(r.status, 404);
  // The core edition's manifest of a kept release (docs/operations/core-install.md) is served the same way.
  r = await worker.fetch(new Request("https://site.example/dl/v1-202611060000/core-manifest.json"), env);
  assert.equal(await r.text(), '{"version":"v1","edition":"core"}');
  r = await worker.fetch(new Request("https://site.example/dl/v1-202611060000/manifest.json", { method: "POST", body: "x" }), env);
  assert.equal(r.status, 405);
});

// ---- /extensions: the catalog behind the page and its icons ----

// A signed index like the official market's: the payload is a JSON string.
function index(extensions, extra = {}) {
  return { payload: JSON.stringify({ name: "Official", extensions, generation: { repository: "nwverse/persona-extensions", source_commit: "abc" }, ...extra }), signatures: [] };
}
const entry = (id, name, more = {}, manifest = {}) => ({ manifest: { id, name, version: "0.1.0", description: name + " does things", publisher: "nwverse", homepage: `https://github.com/nwverse/persona-extensions/tree/main/extensions/${id}`, ...manifest }, tags: ["阅读"], packages: [], ...more });

// A fake edge cache (caches.default) and upstream; restored after each test.
function edge() {
  const store = new Map();
  globalThis.caches = { default: {
    async match(key) { const r = store.get(String(key)); return r ? r.clone() : undefined; },
    async put(key, r) { store.set(String(key), r.clone()); },
  } };
  return store;
}
function upstream(handler) {
  const calls = [];
  globalThis.fetch = async (url, init) => { calls.push(String(url)); return handler(String(url), init); };
  return calls;
}
const catalog = (env = {}) => worker.fetch(new Request("https://site.example/extensions/catalog.json"), { ASSETS: assets, ...env }, { waitUntil() {} });

test("/extensions/catalog.json is the slim catalog, most downloaded first", async () => {
  edge();
  const calls = upstream(() => Response.json(index([
    entry("weather", "天气", { downloads: 5 }),
    entry("github", "GitHub", { downloads: 120, icon_url: "https://example.com/gh.png" }),
    entry("markets", "行情", {}, { downloads: 40, icon_url: "http://insecure.example/x.png", category: "Finance" }),
    entry("github", "duplicate"),
    entry("../bad", "bad id"),
  ], { downloads_updated_at: "2026-11-11T00:00:00Z" })));
  const r = await catalog();
  assert.equal(r.status, 200);
  assert.deepEqual(calls, ["https://raw.githubusercontent.com/nwverse/persona-extensions/main/persona-extensions.json"]);
  const d = await r.json();
  assert.deepEqual(d.extensions.map((e) => e.id), ["github", "markets", "weather"]);
  assert.equal(d.downloads_updated_at, "2026-11-11T00:00:00Z");
  assert.equal(d.source_commit, "abc");
  const [gh, mk] = d.extensions;
  assert.equal(gh.downloads, 120);
  assert.equal(gh.icon_url, "https://example.com/gh.png");
  assert.equal(gh.icon, "/extensions/icons/github?v=0.1.0");
  assert.equal(mk.downloads, 40, "a count on the manifest counts too");
  assert.equal(mk.icon_url, "", "only https icons");
  assert.equal(mk.icon, "");
  assert.deepEqual(mk.categories, ["Finance"]);
  assert.deepEqual(gh.tags, ["阅读"]);
  assert.equal(d.extensions[0].packages, undefined, "package URLs are not part of the page's data");
  assert.equal(gh.source, "https://github.com/nwverse/persona/tree/main/extensions/github", "the homepage, mapped into the monorepo");
});

test("every extension links to its source in the monorepo, and nowhere else", async () => {
  const repo = "https://github.com/" + "nwverse/persona";
  edge();
  upstream(() => Response.json(index([
    entry("weather", "天气", {}, { homepage: undefined }),
    entry("github", "GitHub", {}, { homepage: "https://github.com/nwverse/persona-extensions/blob/main/extensions/github/README.md" }),
    entry("monorepo", "Monorepo", {}, { homepage: `${repo}/blob/main/extensions/monorepo/README.md` }),
    entry("evil", "Elsewhere", {}, { homepage: "https://example.com/extensions/evil" }),
  ])));
  const d = await (await catalog()).json();
  const source = Object.fromEntries(d.extensions.map((e) => [e.id, e.source]));
  assert.deepEqual(source, {
    weather: "https://github.com/nwverse/persona/tree/main/extensions/weather",
    github: "https://github.com/nwverse/persona/blob/main/extensions/github/README.md",
    monorepo: `${repo}/blob/main/extensions/monorepo/README.md`,
    evil: `${repo}/tree/main/extensions/evil`,
  });
});

test("a catalog generated from another repository is not shown", async () => {
  edge();
  for (const generation of [{ repository: "someone/else" }, {}, undefined]) {
    upstream(() => Response.json({ payload: JSON.stringify({ extensions: [entry("github", "GitHub")], generation }), signatures: [] }));
    assert.equal((await catalog()).status, 503, JSON.stringify(generation));
  }
});

test("without download counts the catalog is in name order", async () => {
  edge();
  upstream(() => Response.json(index([entry("zulip", "Zulip"), entry("anytype", "Anytype"), entry("miniflux", "Miniflux", { downloads: "12" })])));
  const d = await (await catalog()).json();
  assert.deepEqual(d.extensions.map((e) => e.id), ["anytype", "miniflux", "zulip"]);
  assert.equal(d.extensions[1].downloads, null, "a count that is not an integer is no count");
});

test("the catalog is fetched once while fresh, and a stale copy outlives GitHub", async () => {
  const store = edge();
  let fail = false;
  const calls = upstream(() => (fail ? new Response("down", { status: 502 }) : Response.json(index([entry("github", "GitHub")]))));
  assert.equal((await catalog()).status, 200);
  assert.equal((await catalog()).status, 200);
  assert.equal(calls.length, 1, "served from the cache while fresh");
  // Age the cached copy past FRESH_MS, then make GitHub fail.
  const [key, r] = [...store.entries()][0];
  const old = await r.json();
  store.set(key, Response.json({ ...old, fetched_at: new Date(Date.now() - 3600_000).toISOString() }));
  fail = true;
  const s = await catalog();
  assert.equal(s.status, 200);
  assert.equal(s.headers.get("x-content-type-options"), "nosniff");
  const d = await s.json();
  assert.equal(d.stale, true);
  assert.deepEqual(d.extensions.map((e) => e.id), ["github"]);
  assert.equal(calls.length, 2);

  // Past KEEP_SECONDS (30 days), or with a malformed cached entry, upstream failure answers 503 instead of serving stale data.
  store.set(key, Response.json({ ...old, fetched_at: new Date(Date.now() - 31 * 24 * 3600_000).toISOString() }));
  const expired = await catalog();
  assert.equal(expired.status, 503);
  assert.equal(expired.headers.get("cache-control"), "no-store");

  store.set(key, Response.json({ fetched_at: new Date().toISOString() }));
  assert.equal((await catalog()).status, 503);
  const iconRes = await worker.fetch(new Request("https://site.example/extensions/icons/github?v=1"), { ASSETS: assets }, { waitUntil() {} });
  assert.equal(iconRes.status, 503);
  assert.equal(iconRes.headers.get("cache-control"), "no-store");
});

test("a failed catalog cache read still tries the official upstream", async () => {
  edge();
  globalThis.caches.default.match = async () => { throw new Error("cache unavailable"); };
  let fail = false;
  const calls = upstream(() => fail
    ? new Response("down", { status: 502 })
    : Response.json(index([entry("github", "GitHub")])));

  const fresh = await catalog();
  assert.equal(fresh.status, 200);
  assert.deepEqual((await fresh.json()).extensions.map((e) => e.id), ["github"]);
  assert.equal(calls.length, 1);

  fail = true;
  const unavailable = await catalog();
  assert.equal(unavailable.status, 503);
  assert.equal(unavailable.headers.get("cache-control"), "no-store");
  assert.equal(calls.length, 2);
});

test("a failed catalog cache write still serves the fresh upstream catalog", async () => {
  edge();
  globalThis.caches.default.put = async () => { throw new Error("cache write unavailable"); };
  const calls = upstream(() => Response.json(index([entry("github", "GitHub")])));

  const direct = await worker.fetch(new Request("https://site.example/extensions/catalog.json"), { ASSETS: assets }, {});
  assert.equal(direct.status, 200);
  assert.deepEqual((await direct.json()).extensions.map((e) => e.id), ["github"]);
  assert.equal(calls.length, 1);

  let waited;
  const queued = await worker.fetch(
    new Request("https://site.example/extensions/catalog.json"),
    { ASSETS: assets },
    { waitUntil(p) { waited = p; } },
  );
  assert.equal(queued.status, 200);
  await waited;
});

test("catalog replacements and icons refresh after expiry without a site deployment", async () => {
  const store = edge();
  let current = index([
    entry("lark-bridge", "Lark Bridge", { icon_url: "https://icons.example/bridge.png" }),
  ]);
  const calls = upstream((url) => url.endsWith("persona-extensions.json")
    ? Response.json(current)
    : new Response("PNGDATA", { headers: { "content-type": "image/png" } }));
  const ids = (data) => data.extensions.map((e) => e.id);
  assert.deepEqual(ids(await (await catalog()).json()), ["lark-bridge"]);

  current = index([
    entry("larkx", "LarkAgentX", { icon_url: "https://icons.example/larkx.png" }, { version: "0.2.0" }),
  ], { generation: { repository: "nwverse/persona-extensions", source_commit: "replacement" } });
  assert.deepEqual(ids(await (await catalog()).json()), ["lark-bridge"], "still cached before expiry");
  assert.equal(calls.length, 1);

  // Expire the cached response without a real-time wait or a Worker restart.
  const [key, response] = [...store.entries()][0];
  const old = await response.json();
  store.set(key, Response.json({ ...old, fetched_at: new Date(Date.now() - FRESH_MS - 1000).toISOString() }));
  const refreshed = await (await catalog()).json();
  assert.deepEqual(ids(refreshed), ["larkx"], "the removed entry is replaced, not appended to");
  assert.equal(refreshed.source_commit, "replacement");
  assert.equal(refreshed.stale, undefined);
  assert.equal(refreshed.extensions[0].version, "0.2.0");
  assert.equal(refreshed.extensions[0].icon, "/extensions/icons/larkx?v=0.2.0");
  assert.ok(Date.now() - Date.parse(refreshed.fetched_at) < FRESH_MS, "the replacement has a fresh timestamp");
  assert.equal(calls.length, 2, "the same Worker fetches the changed upstream catalog");
  assert.deepEqual(ids(await (await catalog()).json()), ["larkx"]);
  assert.equal(calls.length, 2, "the replacement is cached too");

  const icon = (id) => worker.fetch(new Request(`https://site.example/extensions/icons/${id}?v=0.2.0`), { ASSETS: assets }, { waitUntil() {} });
  assert.equal((await icon("lark-bridge")).status, 404);
  const image = await icon("larkx");
  assert.equal(image.status, 200);
  assert.equal(image.headers.get("content-type"), "image/png");
  assert.equal(calls.at(-1), "https://icons.example/larkx.png", "the new catalog's logo is served");
});

test("with no copy and GitHub down the catalog is 503; writes are refused", async () => {
  edge();
  upstream(() => { throw new Error("unreachable"); });
  const r = await catalog();
  assert.equal(r.status, 503);
  assert.equal(r.headers.get("cache-control"), "no-store");
  upstream(() => Response.json({ payload: "{}" }));
  assert.equal((await catalog()).status, 503, "a catalog without extensions is no catalog");
  const w = await worker.fetch(new Request("https://site.example/extensions/catalog.json", { method: "POST", body: "x" }), { ASSETS: assets }, {});
  assert.equal(w.status, 405);
});

test("/extensions/icons/<id> proxies only the catalog's icon, and only images", async () => {
  edge();
  let iconType = "image/png";
  const calls = upstream((url) => {
    if (url.endsWith("persona-extensions.json")) {
      return Response.json(index([entry("github", "GitHub", { icon_url: "https://icons.example/gh.png" }), entry("weather", "天气")]));
    }
    return new Response("PNGDATA", { headers: { "content-type": iconType } });
  });
  const icon = (id) => worker.fetch(new Request(`https://site.example/extensions/icons/${id}?v=1`), { ASSETS: assets }, { waitUntil() {} });
  let r = await icon("github");
  assert.equal(r.status, 200);
  assert.equal(await r.text(), "PNGDATA");
  assert.equal(r.headers.get("content-type"), "image/png");
  assert.equal(r.headers.get("x-content-type-options"), "nosniff");
  assert.match(r.headers.get("content-security-policy"), /sandbox/);
  assert.ok(calls.includes("https://icons.example/gh.png"));
  assert.equal((await icon("weather")).status, 404, "no icon in the catalog");
  assert.equal((await icon("nope")).status, 404);
  iconType = "text/html";
  assert.equal((await icon("github")).status, 502, "not an image");
});

test("/extensions/icons/<id> returns 502 on mid-stream body failure and rejects oversized Content-Length before reading", async () => {
  edge();
  let mode = "abort";
  let pulled = 0;
  let cancelled = 0;
  upstream((url) => {
    if (url.endsWith("persona-extensions.json")) {
      return Response.json(index([entry("github", "GitHub", { icon_url: "https://icons.example/gh.png" })]));
    }
    if (mode === "abort") {
      const body = new ReadableStream({
        pull(controller) {
          controller.enqueue(new Uint8Array([0x89, 0x50, 0x4e, 0x47]));
          controller.error(new DOMException("stream timed out", "TimeoutError"));
        },
      });
      return new Response(body, { headers: { "content-type": "image/png" } });
    }
    if (mode === "declared-large") {
      const body = new ReadableStream({
        pull(controller) {
          pulled++;
          controller.enqueue(new Uint8Array(600 * 1024));
          controller.close();
        },
        cancel() {
          cancelled++;
        },
      }, { highWaterMark: 0 });
      return new Response(body, { headers: { "content-type": "image/png", "content-length": String(600 * 1024) } });
    }
    if (mode === "bad-type") {
      const body = new ReadableStream({
        cancel() {
          cancelled++;
        },
      }, { highWaterMark: 0 });
      return new Response(body, { headers: { "content-type": "text/html" } });
    }
    return new Response(new Uint8Array(600 * 1024), { headers: { "content-type": "image/png" } });
  });
  const icon = () => worker.fetch(new Request("https://site.example/extensions/icons/github?v=1"), { ASSETS: assets }, { waitUntil() {} });

  const aborted = await icon();
  assert.equal(aborted.status, 502);
  assert.equal(await aborted.text(), "icon unavailable");

  mode = "declared-large";
  const declaredLarge = await icon();
  assert.equal(declaredLarge.status, 502);
  assert.equal(await declaredLarge.text(), "icon too large");
  assert.equal(pulled, 0, "oversized Content-Length must not buffer the body");
  assert.equal(cancelled, 1, "rejected upstream body is cancelled");

  mode = "bad-type";
  const badType = await icon();
  assert.equal(badType.status, 502);
  assert.equal(cancelled, 2, "non-image upstream body is cancelled");

  mode = "chunked-large";
  const chunkedLarge = await icon();
  assert.equal(chunkedLarge.status, 502);
  assert.equal(await chunkedLarge.text(), "icon too large");
});

test("/extensions/icons/<id> aborts oversized streamed icons early and catalog refresh cancels non-OK bodies", async () => {
  edge();
  let mode = "chunked-stream";
  let pulled = 0;
  let iconCancelled = 0;
  let catalogCancelled = 0;
  upstream((url) => {
    if (url.endsWith("persona-extensions.json")) {
      if (mode === "catalog-error") {
        const body = new ReadableStream({
          cancel() {
            catalogCancelled++;
          },
        }, { highWaterMark: 0 });
        return new Response(body, { status: 502 });
      }
      return Response.json(index([entry("github", "GitHub", { icon_url: "https://icons.example/gh.png" })]));
    }
    if (mode === "multi-chunk-ok") {
      const parts = [new Uint8Array([0x89, 0x50, 0x4e, 0x47]), new Uint8Array([0x0d, 0x0a, 0x1a, 0x0a])];
      let i = 0;
      const body = new ReadableStream({
        pull(controller) {
          if (i < parts.length) controller.enqueue(parts[i++]);
          else controller.close();
        },
      }, { highWaterMark: 0 });
      return new Response(body, { headers: { "content-type": "image/png" } });
    }
    let sent = 0;
    const body = new ReadableStream({
      pull(controller) {
        pulled++;
        sent++;
        if (sent <= 10) controller.enqueue(new Uint8Array(200 * 1024));
        else controller.close();
      },
      cancel() {
        iconCancelled++;
      },
    }, { highWaterMark: 0 });
    const headers = { "content-type": "image/png" };
    if (mode === "lying-length") headers["content-length"] = "1024";
    return new Response(body, { headers });
  });
  const icon = () => worker.fetch(new Request("https://site.example/extensions/icons/github?v=1"), { ASSETS: assets }, { waitUntil() {} });

  // Chunked icon without Content-Length: stops on chunk 3 (600 KiB > 512 KiB) instead of buffering all 10 chunks (2 MiB).
  const chunked = await icon();
  assert.equal(chunked.status, 502);
  assert.equal(await chunked.text(), "icon too large");
  assert.equal(pulled, 3, "must stop pulling chunks once cumulative size exceeds 512 KiB");
  assert.equal(iconCancelled, 1, "oversized streamed icon body must be cancelled");

  // Under-declared Content-Length still enforces the streaming byte cap and cancels upstream.
  pulled = 0;
  mode = "lying-length";
  const lying = await icon();
  assert.equal(lying.status, 502);
  assert.equal(await lying.text(), "icon too large");
  assert.equal(pulled, 3, "must stop pulling chunks even when Content-Length under-declares");
  assert.equal(iconCancelled, 2);

  // Valid multi-chunk icon is reassembled intact.
  mode = "multi-chunk-ok";
  const ok = await icon();
  assert.equal(ok.status, 200);
  assert.deepEqual(new Uint8Array(await ok.arrayBuffer()), new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]));

  // Non-OK catalog response cancels its unread body.
  edge();
  mode = "catalog-error";
  const unavailable = await catalog();
  assert.equal(unavailable.status, 503);
  assert.equal(catalogCancelled, 1, "non-OK catalog upstream body must be cancelled");
});

test("/extensions/icons/<id> returns 503 no-store when the catalog is unavailable", async () => {
  edge();
  upstream(() => { throw new Error("unreachable"); });
  const getRes = await worker.fetch(
    new Request("https://site.example/extensions/icons/github?v=1"),
    { ASSETS: assets },
    { waitUntil() {} },
  );
  assert.equal(getRes.status, 503);
  assert.equal(getRes.headers.get("cache-control"), "no-store");
  assert.equal(await getRes.text(), "extension catalog unavailable");

  const headRes = await worker.fetch(
    new Request("https://site.example/extensions/icons/github?v=1", { method: "HEAD" }),
    { ASSETS: assets },
    { waitUntil() {} },
  );
  assert.equal(headRes.status, 503);
  assert.equal(headRes.headers.get("cache-control"), "no-store");
  assert.equal(await headRes.text(), "");
});

test("HEAD /extensions/catalog.json and /extensions/icons/<id> return empty bodies on error", async () => {
  edge();
  upstream(() => { throw new Error("unreachable"); });
  const cat503 = await worker.fetch(
    new Request("https://site.example/extensions/catalog.json", { method: "HEAD" }),
    { ASSETS: assets },
    { waitUntil() {} },
  );
  assert.equal(cat503.status, 503);
  assert.equal(cat503.headers.get("cache-control"), "no-store");
  assert.match(cat503.headers.get("content-type") || "", /^application\/json\b/i);
  assert.equal(await cat503.text(), "");

  edge();
  let mode = "throw";
  upstream((url) => {
    if (url.endsWith("persona-extensions.json")) {
      return Response.json(index([entry("github", "GitHub", { icon_url: "https://example.com/gh.png" })]));
    }
    if (mode === "throw") throw new Error("network down");
    if (mode === "badtype") return new Response("<html></html>", { status: 200, headers: { "content-type": "text/html" } });
    if (mode === "declared") {
      return new Response("x", { status: 200, headers: { "content-type": "image/png", "content-length": String(512 * 1024 + 1) } });
    }
    if (mode === "streamerr") {
      return new Response(new ReadableStream({
        pull(c) { c.error(new Error("reset")); },
      }), { status: 200, headers: { "content-type": "image/png" } });
    }
    if (mode === "oversize") {
      return new Response(new Uint8Array(512 * 1024 + 1), { status: 200, headers: { "content-type": "image/png" } });
    }
    return new Response("unexpected", { status: 500 });
  });
  const headIcon = (id) => worker.fetch(
    new Request(`https://site.example/extensions/icons/${id}?v=1`, { method: "HEAD" }),
    { ASSETS: assets },
    { waitUntil() {} },
  );

  const missing = await headIcon("missing");
  assert.equal(missing.status, 404);
  assert.equal(await missing.text(), "");

  for (const next of ["throw", "badtype", "declared", "streamerr", "oversize"]) {
    mode = next;
    const res = await headIcon("github");
    assert.equal(res.status, 502, next);
    assert.equal(await res.text(), "", `HEAD 502 body must be empty (${next})`);
  }
});

test("the page itself and other /extensions paths are static files", async () => {
  for (const p of ["/extensions/", "/extensions", "/extensions/icons/a/b", "/extensions/catalog.json.bak"]) {
    const r = await worker.fetch(new Request("https://site.example" + p), { ASSETS: assets }, {});
    assert.equal(await r.text(), "asset " + p, p);
  }
});

// ---- localized pages: distinct English URLs, remembered choices, no shared-cache crossover ----

function languageRequest(path, acceptLanguage, cookie) {
  const headers = {};
  if (acceptLanguage !== undefined) headers["accept-language"] = acceptLanguage;
  if (cookie) headers.cookie = cookie;
  return new Request("https://site.example" + path, { headers });
}

test("Accept-Language prefers supported ranges and uses English for other positive languages", async () => {
  for (const [header, english] of [
    ["en-US,en;q=0.9", true],
    ["EN-us", true],
    ["en-US;q=0.8,zh-CN;q=0.8", true],
    ["en ;q=0.8,zh;q=0.7", true],
    ["en-;q=1,zh;q=0.5", false],
    ["en;q=.8,zh;q=0.7", false],
    ["en;q=1e-1,zh;q=0.7", false],
    ["en;q=0x1,zh;q=0.7", false],
    ["en;q=0.1234,zh;q=0.5", false],
    ["en;q=0.8;q=0.9,zh;q=0.7", false],
    ["en;q=,zh;q=0.7", false],
    ["en;q,zh;q=0.7", false],
    ["en;q=0 .8,zh;q=0.7", false],
    ["en;q=;q=0.8,zh;q=0.7", false],
    ["fr-FR,*;q=0.8", true],
    ["en;q=1.5,zh;q=0.5", false],
    ["en;q=bogus,zh;q=0.5", false],
    ["zh-CN,zh;q=0.9,en;q=0.8", false],
    ["fr-FR;q=1,en-GB;q=0.7,zh-CN;q=0.4", true],
    ["fr;q=1,zh-CN;q=0.9", false],
    ["en;q=0.4,zh;q=0.7", false],
    ["fr-FR,de-DE;q=0.9", true],
    ["ja-JP,ja;q=0.9", true],
    ["fr-FR,en;q=0.2", true],
    ["en;q=0,zh-CN;q=0.5", false],
    ["fr;q=0,en;q=0,zh;q=0,*;q=0", false],
    ["*", false],
    ["", false],
    ["not a valid header", false],
    [undefined, false],
  ]) {
    const r = await worker.fetch(languageRequest("/", header), { ASSETS: assets });
    if (english) {
      assert.equal(r.status, 302, header);
      assert.equal(r.headers.get("location"), "/en/", header);
      assert.equal(r.headers.get("set-cookie"), null, "browser detection is not an explicit saved choice");
    } else {
      assert.equal(r.status, 200, header);
      assert.equal(await r.text(), "asset /", header);
    }
    assert.equal(r.headers.get("cache-control"), "private, no-store", header);
    assert.match(r.headers.get("vary"), /Accept-Language/i, header);
    assert.match(r.headers.get("vary"), /Cookie/i, header);
  }
});

test("language negotiation is GET / HEAD only and preserves HEAD semantics", async () => {
  const head = await worker.fetch(new Request("https://site.example/", { method: "HEAD", headers: { "accept-language": "en" } }), { ASSETS: assets });
  assert.equal(head.status, 302);
  assert.equal(head.headers.get("location"), "/en/");
  assert.equal(await head.text(), "");
  const post = await worker.fetch(new Request("https://site.example/", { method: "POST", body: "x", headers: { "accept-language": "en" } }), { ASSETS: assets });
  assert.equal(post.status, 200);
  assert.equal(post.headers.get("location"), null);
  assert.equal(post.headers.get("set-cookie"), null);
});

test("every Chinese page has a distinct English URL", async () => {
  for (const [zh, en] of [
    ["/", "/en/"], ["/extensions/", "/en/extensions/"], ["/releases/", "/en/releases/"],
    ["/privacy/", "/en/privacy/"], ["/terms/", "/en/terms/"], ["/404.html", "/en/404.html"],
    ["/index", "/en/"], ["/404", "/en/404.html"], ["/extensions/index", "/en/extensions/"],
  ]) {
    const picked = await worker.fetch(languageRequest(zh, "en"), { ASSETS: assets });
    assert.equal(picked.status, 302, zh);
    assert.equal(picked.headers.get("location"), en, zh);
    const direct = await worker.fetch(languageRequest(en, "zh"), { ASSETS: assets });
    assert.equal(direct.status, 200, en);
    assert.equal(await direct.text(), "asset " + en, en);
    assert.equal(direct.headers.get("set-cookie"), null, "a shared canonical URL does not change the saved preference");
  }
});

test("an explicit choice wins over Accept-Language and sticks", async () => {
  let r = await worker.fetch(languageRequest("/", "zh-CN", "persona_lang=en"), { ASSETS: assets });
  assert.equal(r.status, 302);
  assert.equal(r.headers.get("location"), "/en/");

  r = await worker.fetch(languageRequest("/", "en-US", "persona_lang=zh"), { ASSETS: assets });
  assert.equal(r.status, 200);
  assert.equal(await r.text(), "asset /");

  r = await worker.fetch(languageRequest("/en/?lang=zh", "en-US", "persona_lang=en"), { ASSETS: assets });
  assert.equal(r.status, 302);
  assert.equal(r.headers.get("location"), "/");
  assert.match(r.headers.get("set-cookie"), /^persona_lang=zh;/);
  assert.match(r.headers.get("set-cookie"), /HttpOnly/i);
  assert.match(r.headers.get("set-cookie"), /Secure/i);
  assert.match(r.headers.get("set-cookie"), /Path=\//i);
  assert.match(r.headers.get("set-cookie"), /Max-Age=31536000/i);
  assert.match(r.headers.get("set-cookie"), /SameSite=Lax/i);
  assert.equal(r.headers.get("cache-control"), "private, no-store");

  r = await worker.fetch(languageRequest("/?lang=en", "zh-CN", "persona_lang=zh"), { ASSETS: assets });
  assert.equal(r.status, 302);
  assert.equal(r.headers.get("location"), "/en/");
  assert.match(r.headers.get("set-cookie"), /^persona_lang=en;/);

  r = await worker.fetch(languageRequest("/en/extensions/?lang=zh&q=mail", "en"), { ASSETS: assets });
  assert.equal(r.headers.get("location"), "/extensions/?q=mail");
  assert.match(r.headers.get("set-cookie"), /^persona_lang=zh;/);

  // A shared English URL is explicit too: it must not redirect a Chinese-preferring visitor away.
  r = await worker.fetch(languageRequest("/en/releases/", "zh-CN", "persona_lang=zh"), { ASSETS: assets });
  assert.equal(r.status, 200);
  assert.equal(await r.text(), "asset /en/releases/");
  assert.equal(r.headers.get("set-cookie"), null);
});

test("malformed language cookies never override the browser preference", async () => {
  for (const cookie of ["persona_lang=en=garbage", "persona_lang=\"en\"", "persona_lang=fr", "persona_lang="]) {
    const r = await worker.fetch(languageRequest("/", "zh-CN", cookie), { ASSETS: assets });
    assert.equal(r.status, 200, cookie);
    assert.equal(await r.text(), "asset /", cookie);
  }
  const later = await worker.fetch(languageRequest("/", "zh-CN", "persona_lang=fr; persona_lang=en"), { ASSETS: assets });
  assert.equal(later.status, 302);
  assert.equal(later.headers.get("location"), "/en/");
});

test("language redirects preserve unrelated raw query parameters", async () => {
  let r = await worker.fetch(languageRequest("/?q=hello%20world&flag&lang=fr&x=1&x=2", "en"), { ASSETS: assets });
  assert.equal(r.headers.get("location"), "/en/?q=hello%20world&flag&lang=fr&x=1&x=2");
  assert.equal(r.headers.get("set-cookie"), null);

  r = await worker.fetch(languageRequest("/en/extensions/?q=hello%20world&flag&lang=zh&x=1&x=2", "en"), { ASSETS: assets });
  assert.equal(r.headers.get("location"), "/extensions/?q=hello%20world&flag&x=1&x=2");
  assert.match(r.headers.get("set-cookie"), /^persona_lang=zh;/);
});

test("language negotiation leaves existing non-page routes untouched", async () => {
  for (const path of ["/install.sh", "/dl/VERSION", "/releases/download/v0.4.0/app.apk", "/img/paper.webp"]) {
    const r = await worker.fetch(languageRequest(path, "en-US"), { ASSETS: assets });
    assert.equal(r.status, 200, path);
    assert.equal(await r.text(), "asset " + path, path);
    assert.equal(r.headers.get("set-cookie"), null, path);
    assert.equal(r.headers.get("location"), null, path);
  }
});

test("a missing page gets the selected language's 404 without changing its status", async () => {
  const missingAssets = {
    fetch: async (req) => {
      const path = new URL(req.url).pathname;
      if (path === "/404.html" || path === "/en/404.html") return new Response("asset " + path);
      return new Response("missing", { status: 404 });
    },
  };
  for (const [path, header, cookie, expected] of [
    ["/not-here", "en-US", "", "/en/404.html"],
    ["/not-here", "zh-CN", "", "/404.html"],
    ["/not-here", "ja-JP,ja;q=0.9", "", "/en/404.html"],
    ["/not-here", "fr-FR,*;q=0.8", "", "/en/404.html"],
    ["/not-here", "*", "", "/404.html"],
    ["/not-here", "en-US", "persona_lang=zh", "/404.html"],
    ["/en/not-here", "zh-CN", "persona_lang=zh", "/en/404.html"],
  ]) {
    const r = await worker.fetch(languageRequest(path, header, cookie), { ASSETS: missingAssets });
    assert.equal(r.status, 404, path);
    assert.equal(await r.text(), "asset " + expected, path);
    assert.equal(r.headers.get("cache-control"), "private, no-store", path);
    assert.match(r.headers.get("vary"), /Accept-Language/i, path);
  }
});

test("localized 404 subrequests ignore the missing URL's validators and ranges", async () => {
  const seen = [];
  const conditionalAssets = {
    fetch: async (req) => {
      const path = new URL(req.url).pathname;
      if (path !== "/en/404.html") return new Response("missing", { status: 404 });
      seen.push({ method: req.method, headers: new Headers(req.headers) });
      if (["range", "if-range", "if-match", "if-none-match", "if-modified-since", "if-unmodified-since"].some((h) => req.headers.has(h))) {
        return new Response(null, { status: req.headers.has("range") ? 206 : 304 });
      }
      return new Response(req.method === "HEAD" ? null : "complete English 404", { status: 200, headers: { etag: '"404-en"' } });
    },
  };
  for (const [method, header] of [
    ["GET", { "if-none-match": '"404-en"' }],
    ["GET", { range: "bytes=0-3" }],
    ["GET", { "if-modified-since": "Wed, 11 Nov 2026 00:00:00 GMT" }],
    ["HEAD", { "if-none-match": '"404-en"', range: "bytes=0-3" }],
  ]) {
    const r = await worker.fetch(new Request("https://site.example/missing", {
      method, headers: { "accept-language": "en", ...header },
    }), { ASSETS: conditionalAssets });
    assert.equal(r.status, 404, `${method} ${JSON.stringify(header)}`);
    assert.equal(await r.text(), method === "HEAD" ? "" : "complete English 404");
    assert.equal(r.headers.get("content-range"), null);
  }
  assert.equal(seen.length, 4);
  for (const { headers } of seen) {
    for (const name of ["range", "if-range", "if-match", "if-none-match", "if-modified-since", "if-unmodified-since"]) {
      assert.equal(headers.has(name), false, name);
    }
  }

  const unavailable = await worker.fetch(languageRequest("/missing", "en"), { ASSETS: {
    fetch: async (req) => new URL(req.url).pathname === "/en/404.html"
      ? new Response(null, { status: 304 }) : new Response("original missing", { status: 404 }),
  } });
  assert.equal(unavailable.status, 404);
  assert.equal(await unavailable.text(), "original missing", "a non-200 error asset is never relabeled as a full 404");
});

test("localized 404 handling cancels discarded asset response bodies", async () => {
  const trackedResponse = (text, status) => {
    let cancelled = false;
    const stream = new ReadableStream({
      start(controller) {
        controller.enqueue(new TextEncoder().encode(text));
        controller.close();
      },
      cancel() {
        cancelled = true;
      },
    });
    return { response: new Response(stream, { status }), isCancelled: () => cancelled };
  };

  // Path 1: localized 404 succeeds (200) -> original 404 body must be cancelled.
  const orig1 = trackedResponse("default 404", 404);
  const localized1 = trackedResponse("English 404", 200);
  const res1 = await worker.fetch(languageRequest("/missing", "en"), { ASSETS: {
    fetch: async (req) => new URL(req.url).pathname === "/en/404.html" ? localized1.response : orig1.response,
  } });
  assert.equal(res1.status, 404);
  assert.equal(await res1.text(), "English 404");
  assert.equal(orig1.isCancelled(), true, "original 404 body should be cancelled when replaced");
  assert.equal(localized1.isCancelled(), false);

  // Path 2: localized 404 returns non-200 -> discarded notFound body must be cancelled.
  const orig2 = trackedResponse("original 404", 404);
  const localized2 = trackedResponse("service error", 503);
  const res2 = await worker.fetch(languageRequest("/missing", "en"), { ASSETS: {
    fetch: async (req) => new URL(req.url).pathname === "/en/404.html" ? localized2.response : orig2.response,
  } });
  assert.equal(res2.status, 404);
  assert.equal(await res2.text(), "original 404");
  assert.equal(localized2.isCancelled(), true, "non-200 localized 404 body should be cancelled on fallback");
  assert.equal(orig2.isCancelled(), false);

  // Path 3: localized 404 fetch rejects -> original 404 body must still be cancelled.
  const orig3 = trackedResponse("default 404", 404);
  await assert.rejects(
    worker.fetch(languageRequest("/missing", "en"), { ASSETS: {
      fetch: async (req) => {
        if (new URL(req.url).pathname === "/en/404.html") throw new Error("assets unavailable");
        return orig3.response;
      },
    } }),
    /assets unavailable/,
  );
  assert.equal(orig3.isCancelled(), true, "original 404 body should be cancelled when localized fetch throws");
});
