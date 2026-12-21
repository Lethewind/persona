import { describe, expect, it } from "vitest";
import { connectionAttributes, ResourceSizes, responseHeaderAttributes } from "./net";

describe("connectionAttributes", () => {
  it("says the connection under the SDK's names, and online or not where that is all the browser says", () => {
    expect(connectionAttributes({ onLine: true, connection: { type: "wifi", effectiveType: "4g", rtt: 50, downlink: 10, saveData: false } })).toEqual({
      "network.online": true,
      "network.connection.type": "wifi",
      "network.connection.effective_type": "4g",
      "network.connection.rtt": 50,
      "network.connection.downlink": 10,
      "network.connection.save_data": false,
    });
    expect(connectionAttributes({ onLine: false })).toEqual({ "network.online": false });
    expect(connectionAttributes({ connection: { type: "Wi Fi <x>", effectiveType: "fast", rtt: NaN } })).toEqual({ "network.online": true });
  });
});

describe("responseHeaderAttributes", () => {
  it("keeps the encoding and the server's request id, each only as a word", () => {
    const h = new Headers({ "Content-Encoding": "gzip", "X-Request-Id": "r-42_a.b", "Set-Cookie": "s=1", "Content-Type": "application/json" });
    expect(responseHeaderAttributes(h)).toEqual({ "http.response.header.content_encoding": "gzip", "http.response.header.x_request_id": "r-42_a.b" });
    expect(responseHeaderAttributes(new Headers({ "X-Request-Id": "a b; c=https://x" }))).toEqual({});
    expect(responseHeaderAttributes(undefined)).toEqual({});
  });
});

describe("ResourceSizes", () => {
  const entry = (name: string, fetchStart: number, sizes: Partial<{ transferSize: number; encodedBodySize: number; decodedBodySize: number; deliveryType: string }>) =>
    ({ name, initiatorType: "fetch", startTime: fetchStart, fetchStart, ...sizes });

  it("finds a request's sizes by its URL and start, and leaves Content-Length's body size as it is", () => {
    const r = new ResourceSizes(1_000_000);
    r.add([
      entry("https://p.example/api/v1/sessions", 500, { transferSize: 2_300, encodedBodySize: 2_000, decodedBodySize: 9_000 }),
      entry("https://p.example/api/v1/sessions", 9_000, { transferSize: 1, encodedBodySize: 1, decodedBodySize: 1 }),
      { name: "https://p.example/assets/a.js", initiatorType: "script", startTime: 500, fetchStart: 500 },
    ]);
    const attrs: Record<string, unknown> = { "sentry.op": "http.client", "url.full": "/api/v1/sessions", "http.request.fetch_start": 1_000.5005 };
    r.fill(attrs, 1_000.49, "https://p.example");
    expect(attrs).toMatchObject({ "http.response.size": 2_300, "http.response.body.size": 2_000, "http.response.body.decoded_size": 9_000, "http.response_delivery_type": "network" });

    const sized: Record<string, unknown> = { "sentry.op": "http.client", "url.full": "/api/v1/sessions", "http.response.body.size": 1_999 };
    r.fill(sized, 1_000.5, "https://p.example");
    expect(sized["http.response.body.size"]).toBe(1_999);
    expect(sized["http.response.body.decoded_size"]).toBe(9_000);
  });

  it("finds a request that had a query, which url.full lacks, and adds the timings the SDK could not find", () => {
    const r = new ResourceSizes(1_000_000);
    r.add([
      {
        ...entry("https://p.example/api/v1/sessions?archived=0&limit=50", 500, { transferSize: 900, encodedBodySize: 600, decodedBodySize: 2_400 }),
        nextHopProtocol: "h2",
        domainLookupStart: 500,
        connectStart: 0,
        requestStart: 510,
        responseStart: 540,
        responseEnd: 560,
      },
      entry("https://p.example/api/v1/sessions/s1?limit=50", 500, { transferSize: 1 }),
    ]);
    const attrs: Record<string, unknown> = { "sentry.op": "http.client", "url.full": "/api/v1/sessions" };
    r.fill(attrs, 1_000.499, "https://p.example");
    expect(attrs).toEqual({
      "sentry.op": "http.client",
      "url.full": "/api/v1/sessions",
      "http.response.size": 900,
      "http.response.body.size": 600,
      "http.response.body.decoded_size": 2_400,
      "http.response_delivery_type": "network",
      "network.protocol.name": "http",
      "network.protocol.version": "2",
      "http.request.fetch_start": 1_000.5,
      "http.request.domain_lookup_start": 1_000.5,
      "http.request.connect_start": 0,
      "http.request.request_start": 1_000.51,
      "http.request.response_start": 1_000.54,
      "http.request.response_end": 1_000.56,
      "http.request.time_to_first_byte": 0.54,
    });

    // the SDK found the entry and timed the request itself: its times stay as they are
    const timed: Record<string, unknown> = { "sentry.op": "http.client", "url.full": "/api/v1/sessions", "http.request.fetch_start": 1_000.5, "http.request.response_start": 1_000.53 };
    r.fill(timed, 1_000.49, "https://p.example");
    expect(timed["http.request.response_start"]).toBe(1_000.53);
    expect(timed["network.protocol.name"]).toBeUndefined();
    expect(timed["http.response.size"]).toBe(900);
  });

  it("adds nothing to another kind of span, or when no entry is near", () => {
    const r = new ResourceSizes(1_000_000);
    r.add([entry("https://p.example/api/v1/x", 500, { transferSize: 10 })]);
    const other: Record<string, unknown> = { "sentry.op": "resource.script", "url.full": "/api/v1/x" };
    r.fill(other, 1_000.5, "https://p.example");
    expect(other).toEqual({ "sentry.op": "resource.script", "url.full": "/api/v1/x" });
    const far: Record<string, unknown> = { "sentry.op": "http.client", "url.full": "/api/v1/x" };
    r.fill(far, 1_005, "https://p.example");
    expect(far).toEqual({ "sentry.op": "http.client", "url.full": "/api/v1/x" });
  });
});
