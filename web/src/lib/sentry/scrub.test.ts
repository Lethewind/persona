// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import type { ErrorEvent } from "@sentry/react";
import { pathPattern, scrubText } from "../error-reports";
import { regionOf, testidOp } from "../rum/names";
import { FOREIGN_USER_TIMING, frameFile, scrubBreadcrumb, scrubEnvelope, scrubEvent, scrubProfile, scrubRecordingEvent, scrubReplayEvent, scrubSpan, scrubUrls, urlTemplate, type Scrubbers, type StreamedSpan } from "./scrub";

const s: Scrubbers = {
  pathPattern,
  scrubText,
  page: (url) => (url.includes("/sessions/") ? "session.chat" : "assistant"),
  control: (el) => testidOp(el) ?? regionOf(el),
  origin: "https://hub.example.com",
  base: "",
};

const span = (name: string, attributes: Record<string, unknown>): StreamedSpan =>
  ({ trace_id: "a".repeat(32), span_id: "b".repeat(16), name, start_timestamp: 1, status: "ok", is_segment: false, attributes }) as StreamedSpan;

describe("urlTemplate", () => {
  it("keeps the API as its pattern, the app's scripts by path, and nothing of another origin", () => {
    expect(urlTemplate("https://hub.example.com/api/v1/sessions/mac-1/abc123/messages?draft=hello#x", s)).toBe("/api/v1/sessions/:id/:id/messages");
    expect(urlTemplate("/api/v1/inbox", s)).toBe("/api/v1/inbox");
    expect(urlTemplate("https://hub.example.com/assets/App-P3jYeJwi.js", s)).toBe("/assets/App-P3jYeJwi.js");
    expect(urlTemplate("https://other.example.org/u/alice?token=1", s)).toBe("other");
    expect(urlTemplate("https://hub.example.com/sessions/mac-1/abc123", s)).toBe("/sessions/:id/:id");
    expect(urlTemplate("/prefix/api/v1/kb/notes/plan.md", { ...s, base: "/prefix" })).toBe("/api/v1/kb/:id/:id");
  });

  it("names a frame's file by the app's script path, anything else other", () => {
    expect(frameFile("https://hub.example.com/assets/client-Ab12Cd34.js", s)).toBe("app:///assets/client-Ab12Cd34.js");
    expect(frameFile("chrome-extension://abcdef/content.js", s)).toBe("other");
    expect(frameFile("<anonymous>", s)).toBe("other");
  });
});

describe("scrubBreadcrumb", () => {
  it("names a click by its control, never its selector or text", () => {
    document.body.innerHTML = '<main><button data-testid="composer-send" title="Send to Alice">Send</button></main>';
    const button = document.querySelector("button")!;
    const out = scrubBreadcrumb({ category: "ui.click", message: 'main > button[title="Send to Alice"]' }, { event: { target: button } }, s);
    expect(out).toEqual({ category: "ui.click", message: "chat.send", type: undefined, level: undefined, timestamp: undefined });
    document.body.innerHTML = '<aside><span id="contact-bob">Bob</span></aside>';
    expect(scrubBreadcrumb({ category: "ui.click", message: "aside > span#contact-bob" }, { event: { target: document.querySelector("span") } }, s)?.message).toBe("panel");
  });

  it("keeps a request's method, pattern, status and sizes, and drops the page's own reports and console output", () => {
    const out = scrubBreadcrumb({ category: "fetch", data: { method: "post", url: "/api/v1/sessions/m/s/messages?x=1", status_code: 202, request_body_size: 10, response_body_size: "12", body: "hi" } }, undefined, s);
    expect(out?.data).toEqual({ method: "POST", url: "/api/v1/sessions/:id/:id/messages", status_code: 202, request_body_size: 10 });
    expect(scrubBreadcrumb({ category: "fetch", data: { url: "/api/v1/telemetry/envelope" } }, undefined, s)).toBeNull();
    expect(scrubBreadcrumb({ category: "xhr", data: { url: "https://hub.example.com/api/v1/error-reports" } }, undefined, s)).toBeNull();
    expect(scrubBreadcrumb({ category: "console", message: "token=secret" }, undefined, s)).toBeNull();
  });

  it("names navigations by page type and scrubs any other message", () => {
    expect(scrubBreadcrumb({ category: "navigation", data: { from: "/", to: "/sessions/m/s" } }, undefined, s)?.data).toEqual({ from: "assistant", to: "session.chat" });
    expect(scrubBreadcrumb({ category: "custom", message: "mail me@example.com at https://hub.example.com/x?y=1" }, undefined, s)?.message).toBe("mail <email> at /x");
  });
});

describe("scrubEvent", () => {
  it("leaves no user, request detail, extra data, context lines or foreign file", () => {
    const event = {
      type: undefined,
      message: "failed for me@example.com",
      user: { id: "u1", ip_address: "{{auto}}" },
      server_name: "laptop",
      transaction: "/sessions/laptop/w1%3At1/aba8a6bb-5315-4fe1-88d3-2876c7300000",
      extra: { draft: "hello" },
      request: { url: "https://hub.example.com/sessions/m/s?draft=hi", headers: { "User-Agent": "UA" } },
      exception: {
        values: [{
          type: "TypeError",
          value: "cannot read https://hub.example.com/api/v1/kb/notes?q=secret",
          stacktrace: { frames: [
            { filename: "https://hub.example.com/assets/App-P3jYeJwi.js", abs_path: "https://hub.example.com/assets/App-P3jYeJwi.js", lineno: 1, colno: 2, context_line: "const secret = 1", vars: { a: 1 } },
            { filename: "chrome-extension://x/y.js", lineno: 3 },
          ] },
        }],
      },
      contexts: { trace: { trace_id: "a".repeat(32), span_id: "b".repeat(16) }, culture: { timezone: "Asia/Shanghai" }, react: { componentStack: "at Composer (https://hub.example.com/assets/App-P3jYeJwi.js:1:2)" } },
    } as unknown as ErrorEvent;
    const out = scrubEvent(event, s);
    expect(out.user).toBeUndefined();
    expect(out.server_name).toBeUndefined();
    expect(out.transaction).toBe("session.chat");
    expect(out.extra).toBeUndefined();
    expect(out.request).toEqual({ url: "/sessions/:id/:id" });
    expect(out.message).toBe("failed for <email>");
    const ex = out.exception!.values![0]!;
    expect(ex.value).toBe("cannot read /api/v1/kb/notes");
    expect(ex.stacktrace!.frames![0]).toEqual({ filename: "app:///assets/App-P3jYeJwi.js", abs_path: "app:///assets/App-P3jYeJwi.js", lineno: 1, colno: 2 });
    expect(ex.stacktrace!.frames![1]!.filename).toBe("other");
    expect(Object.keys(out.contexts!).sort()).toEqual(["react", "trace"]);
    expect((out.contexts!.react as { componentStack: string }).componentStack).toBe("at Composer (/assets/App-P3jYeJwi.js:1:2)");
  });
});

describe("a failed request's event (httpClientIntegration)", () => {
  it("keeps its method, status, size and listed headers, never a cookie, a credential or a body", () => {
    const event = {
      message: "HTTP Client Error with status code: 502",
      request: { url: "https://hub.example.com/api/v1/sessions/m/s/messages?x=1", method: "post", data: "hello", cookies: { s: "1" },
        headers: { "Content-Type": "application/json", Authorization: "Bearer secret", Cookie: "s=1", "User-Agent": "UA" } },
      contexts: { response: { status_code: 502, body_size: 12, cookies: { s: "1" }, data: "oops",
        headers: { "x-request-id": "r-42", "Set-Cookie": "s=1", "content-encoding": "gzip", "x-other": "x" } } },
    } as unknown as ErrorEvent;
    const out = scrubEvent(event, s);
    expect(out.request).toEqual({ url: "/api/v1/sessions/:id/:id/messages", method: "POST", headers: { "content-type": "application/json" } });
    expect(out.contexts!.response).toEqual({ status_code: 502, body_size: 12, headers: { "x-request-id": "r-42", "content-encoding": "gzip" } });
  });
});

describe("scrubSpan", () => {
  it("names a request by its method and pattern, and drops who and where", () => {
    const out = scrubSpan(span("GET https://hub.example.com/api/v1/sessions/m/s/items?after=9", {
      "sentry.op": "http.client",
      "http.request.method": "GET",
      "url.full": "https://hub.example.com/api/v1/sessions/m/s/items?after=9",
      "url.query": "after=9",
      "server.address": "hub.example.com",
      "http.response.status_code": 200,
      "user_agent.original": "UA",
    }), s);
    expect(out.name).toBe("GET /api/v1/sessions/:id/:id/items");
    expect(out.attributes).toEqual({ "sentry.op": "http.client", "http.request.method": "GET", "url.full": "/api/v1/sessions/:id/:id/items", "http.response.status_code": 200 });
  });

  it("never names an interaction by its element, and keeps a page's type", () => {
    expect(scrubSpan(span('body > div > button[title="Reply to Alice"]', { "sentry.op": "ui.interaction.click" }), s).name).toBe("ui.interaction.click");
    expect(scrubSpan(span("session.chat", { "sentry.op": "navigation" }), s).name).toBe("session.chat");
    expect(scrubSpan(span("/sessions/m/s", { "sentry.op": "pageload" }), s).name).toBe("session.chat");
  });

  it("names a resource by its file and a request's own segment by its scrubbed name, with no host or address left", () => {
    expect(scrubSpan(span("main-P3jYeJwi.js", { "sentry.op": "resource.script", "url.full": "https://hub.example.com/assets/main-P3jYeJwi.js" }), s).name).toBe("/assets/main-P3jYeJwi.js");
    const own = scrubSpan({ ...span("GET https://hub.example.com/api/v1/inbox", { "sentry.op": "http.client", "url.full": "https://hub.example.com/api/v1/inbox", "sentry.segment.name": "GET hub.example.com" }), is_segment: true }, s);
    expect(own.attributes["sentry.segment.name"]).toBe("GET /api/v1/inbox");
    const child = scrubSpan(span("Main UI thread blocked", { "sentry.op": "ui.long-animation-frame", "sentry.segment.name": "GET hub.example.com:8443 via 192.0.2.10:18660" }), s);
    expect(child.attributes["sentry.segment.name"]).toBe("GET <host>:8443 via <host>");
  });

  it("keeps a long frame's script by path and never its invoker", () => {
    const out = scrubSpan(span("Main UI thread blocked", {
      "sentry.op": "ui.long-animation-frame",
      "browser.script.invoker": 'TEXTAREA#draft-abc.oninput',
      "browser.script.source_url": "https://hub.example.com/assets/client-Ab12Cd34.js",
      "browser.script.source_function_name": "cp",
    }), s);
    expect(out.attributes).toEqual({ "sentry.op": "ui.long-animation-frame", "browser.script.source_url": "/assets/client-Ab12Cd34.js", "browser.script.source_function_name": "cp" });
  });
});

describe("session replay", () => {
  it("keeps the DOM's URLs as templates and no host, and the page's address as its type", () => {
    const snapshot = { type: 2, data: { node: { type: 0, childNodes: [{ type: 2, tagName: "div", attributes: { class: "row", style: "background-image: url(https://hub.example.com/api/v1/avatars/alice?v=3)" }, childNodes: [{ type: 3, textContent: "****" }] }] } } };
    scrubRecordingEvent(snapshot, s);
    expect(snapshot.data.node.childNodes[0]!.attributes).toEqual({ class: "row", style: "background-image: url(/api/v1/:id/:id)" });
    const mutation = { type: 3, data: { source: 0, adds: [{ node: { type: 2, tagName: "a", attributes: { "data-x": "/api/v1/sessions/mac-1/abc/items" } } }], attributes: [{ id: 4, attributes: { style: "x: url(https://hub.example.com/assets/a-P3jYeJwi.svg)" } }], texts: [{ id: 5, value: "see https://hub.example.com/x?y=1" }] } };
    scrubRecordingEvent(mutation, s);
    expect(mutation.data.adds[0]!.node.attributes).toEqual({ "data-x": "/api/v1/sessions/:id/:id/items" });
    expect(mutation.data.attributes[0]!.attributes).toEqual({ style: "x: url(/assets/a-P3jYeJwi.svg)" });
    expect(mutation.data.texts[0]!.value).toBe("see /:id");
    const meta = { type: 4, data: { href: "https://hub.example.com/sessions/mac-1/abc", width: 1280, height: 800 } };
    scrubRecordingEvent(meta, s);
    expect(meta.data.href).toBe("app:///session.chat");
  });

  it("drops console breadcrumbs, forgets the clicked element, and keeps a request by its template and numbers", () => {
    expect(scrubRecordingEvent({ type: 5, data: { tag: "breadcrumb", payload: { category: "console", message: "token=1" } } }, s)).toBeNull();
    const click = { type: 5, data: { tag: "breadcrumb", payload: { category: "ui.click", message: 'button[title="Reply to Alice"]', data: { node: { textContent: "Reply", attributes: { id: "reply-alice" } } } } } };
    scrubRecordingEvent(click, s);
    expect(click.data.payload).toEqual({ category: "ui.click", message: "ui.click" });
    const fetchSpan = { type: 5, data: { tag: "performanceSpan", payload: { op: "resource.fetch", description: "https://hub.example.com/api/v1/kb/notes/plan.md?q=1", data: { method: "GET", statusCode: 200, request: { headers: { a: "b" } }, size: 10 } } } };
    scrubRecordingEvent(fetchSpan, s);
    expect(fetchSpan.data.payload).toEqual({ op: "resource.fetch", description: "/api/v1/kb/:id/:id", data: { method: "GET", statusCode: 200, size: 10 } });
    // an API request's details: its sizes and listed headers, never a body or a cookie
    const detailed = { type: 5, data: { tag: "performanceSpan", payload: { op: "resource.fetch", description: "/api/v1/sessions", data: { method: "GET", statusCode: 200,
      request: { size: 0, body: "q", headers: { accept: "application/json", authorization: "Bearer x" } },
      response: { size: 4096, body: { title: "Trip" }, headers: { "content-encoding": "gzip", "set-cookie": "s=1", "x-request-id": "r-7" } } } } } };
    scrubRecordingEvent(detailed, s);
    expect(detailed.data.payload.data).toEqual({ method: "GET", statusCode: 200, request: { size: 0, headers: { accept: "application/json" } },
      response: { size: 4096, headers: { "content-encoding": "gzip", "x-request-id": "r-7" } } });
  });

  it("scrubs a whole envelope's recordings and sets their length again, leaving other items as they are", () => {
    const events = [
      { type: 4, data: { href: "https://hub.example.com/s/mac-1/abc", width: 1, height: 1 } },
      { type: 2, data: { node: { type: 2, tagName: "a", attributes: { href: "https://hub.example.com/s/mac-1/abc?x=1" }, childNodes: [{ type: 3, textContent: "**** ****" }] } } },
      { type: 5, data: { tag: "breadcrumb", payload: { category: "console", message: "Alice" } } },
    ];
    const recording = `{"segment_id":0}\n${JSON.stringify(events)}`;
    const len = new TextEncoder().encode(recording).length;
    const env = `{"event_id":"e1"}\n{"type":"replay_event"}\n{"replay_id":"r1"}\n{"type":"replay_recording","length":${len}}\n${recording}\n`;
    const out = scrubEnvelope(env, s)!;
    const lines = out.split("\n");
    expect(lines[0]).toBe('{"event_id":"e1"}');
    expect(lines[1]).toBe('{"type":"replay_event"}');
    expect(lines[2]).toBe('{"replay_id":"r1"}');
    const header = JSON.parse(lines[3]!) as { type: string; length: number };
    const rest = out.slice(out.indexOf(lines[3]!) + lines[3]!.length + 1);
    const payload = new TextDecoder().decode(new TextEncoder().encode(rest).subarray(0, header.length));
    expect(header.type).toBe("replay_recording");
    expect(payload.startsWith('{"segment_id":0}\n')).toBe(true);
    const kept = JSON.parse(payload.slice(payload.indexOf("\n") + 1)) as { type: number; data: Record<string, unknown> }[];
    expect(kept.map((e) => e.type)).toEqual([4, 2]);
    expect(JSON.stringify(kept)).not.toMatch(/hub\.example\.com|mac-1|abc|Alice/);
    expect(scrubEnvelope('{}\n{"type":"replay_recording","length":3}\nxyz\n', s)).toBeNull();
  });

  it("names a profile's frames by the app's own script paths only, and keeps only the app's debug images", () => {
    const chunk = {
      profiler_id: "p1",
      debug_meta: { images: [{ type: "sourcemap", code_file: "https://hub.example.com/assets/App-P3jYeJwi.js", debug_id: "d1" }, { type: "sourcemap", code_file: "https://cdn.example.org/x.js", debug_id: "d2" }] },
      profile: { frames: [{ function: "cp", abs_path: "https://hub.example.com/assets/client-Ab12Cd34.js", lineno: 1, colno: 169329 }, { function: "parse" }, { function: "x", abs_path: "https://cdn.example.org/x.js" }], stacks: [[0]], samples: [] },
    };
    const out = scrubProfile(chunk, s) as typeof chunk;
    expect(out.profile.frames).toEqual([{ function: "cp", abs_path: "app:///assets/client-Ab12Cd34.js", lineno: 1, colno: 169329 }, { function: "parse" }, { function: "x", abs_path: "other" }]);
    expect(out.debug_meta.images).toEqual([{ type: "sourcemap", code_file: "app:///assets/App-P3jYeJwi.js", debug_id: "d1" }]);
    const body = JSON.stringify({ profile: { frames: [{ function: "cp", abs_path: "https://hub.example.com/assets/client-Ab12Cd34.js" }] }, debug_meta: { images: [{ code_file: "https://cdn.example.org/x.js" }] } });
    const env = `{}\n{"type":"profile_chunk","length":${new TextEncoder().encode(body).length}}\n${body}\n`;
    const scrubbed = scrubEnvelope(env, s)!;
    const [, header, payload] = scrubbed.split("\n");
    expect(JSON.parse(header!).length).toBe(new TextEncoder().encode(payload!).length);
    expect(scrubbed).not.toMatch(/hub\.example\.com|cdn\.example\.org/);
  });

  it("names a replay's pages by type and its traces without a host, with no user or request", () => {
    const out = scrubReplayEvent({ type: "replay_event", urls: ["https://hub.example.com/sessions/m/s"], segment_names: ["assistant", "GET hub.example.com"], user: { id: "u" }, request: { url: "x" } } as never, s) as unknown as Record<string, unknown>;
    expect(out.urls).toEqual(["app:///session.chat"]);
    expect(out.segment_names).toEqual(["assistant", "GET <host>"]);
    expect(out.user).toBeUndefined();
    expect(out.request).toBeUndefined();
    expect(scrubUrls("a 192.0.2.7:443 b", s)).toBe("a <host> b");
  });
});

describe("FOREIGN_USER_TIMING", () => {
  it("leaves out every mark and measure but the app's own", () => {
    for (const name of ["Wappalyzer: getDom", "ext:content-script", "persona", "personal.x", ""]) expect(FOREIGN_USER_TIMING.test(name)).toBe(true);
    for (const name of ["persona.inbox.rows", "persona.inbox.complete"]) expect(FOREIGN_USER_TIMING.test(name)).toBe(false);
  });
});
