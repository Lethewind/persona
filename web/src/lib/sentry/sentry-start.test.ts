// @vitest-environment jsdom
import { close, createTransport, init, spanStreamingIntegration, startInactiveSpan } from "@sentry/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { spanStreaming } from "./sentry-start";

/** The span envelopes the SDK sends for three requests made outside a page load, each its own segment of one trace. */
async function spanEnvelopes(integration: ReturnType<typeof spanStreamingIntegration>, hide = false): Promise<string[]> {
  const sent: string[] = [];
  init({
    dsn: "https://persona@persona.invalid/1",
    defaultIntegrations: false,
    integrations: [integration],
    tracesSampleRate: 1,
    transport: (options) =>
      createTransport(options, async (request) => {
        sent.push(typeof request.body === "string" ? request.body : new TextDecoder().decode(request.body));
        return { statusCode: 200 };
      }),
  });
  for (const name of ["GET /api/v1/sessions", "GET /api/v1/inbox", "GET /api/v1/todos"]) {
    startInactiveSpan({ name, op: "http.client" }).end();
    await vi.advanceTimersByTimeAsync(1000);
  }
  if (hide) {
    Object.defineProperty(document, "visibilityState", { value: "hidden", configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.advanceTimersByTimeAsync(100);
  } else {
    await vi.advanceTimersByTimeAsync(6000);
  }
  return sent.filter((body) => body.includes('"type":"span"'));
}

const spansIn = (body: string) => (body.match(/"span_id"/g) ?? []).length;

describe("span streaming (#38015)", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(async () => {
    vi.useRealTimers();
    await close(0);
    Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
  });

  it("as the SDK has it, sends an envelope per request made outside a page load", async () => {
    const envelopes = await spanEnvelopes(spanStreamingIntegration());
    expect(envelopes).toHaveLength(3);
  });

  it("sends a trace's spans together, every 5 s", async () => {
    const envelopes = await spanEnvelopes(spanStreaming());
    expect(envelopes).toHaveLength(1);
    expect(spansIn(envelopes[0])).toBe(3);
  });

  it("still sends what it holds as soon as the page is hidden", async () => {
    const envelopes = await spanEnvelopes(spanStreaming(), true);
    expect(envelopes).toHaveLength(1);
    expect(spansIn(envelopes[0])).toBe(3);
  });
});
