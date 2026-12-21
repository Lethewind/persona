import { afterEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../i18n";
import {
  api, apiBlob, ApiError, CLIENT_FEATURES, CLIENT_PROTOCOL, clientCompatRefusal, errorText, isAppTooOld, isTransient,
  isWriteBlockedByCompat, MIN_HUB_PROTOCOL, noteClientCompatRefusal, resetClientCompatRefusal,
} from "./api";
import { isOfflineError } from "./feedback";
import { sessionLoadError } from "./session-link";

afterEach(() => {
  resetClientCompatRefusal();
  vi.unstubAllGlobals();
});

describe("readable hub errors", () => {
  it("keeps the original CLI failure identifier visible with its readable reason", () => {
    const message = "The source application rejected the reply text before sending.";
    const error = new ApiError(502, message, { code: "inbox_send_failed", error: message, delivered: "none", retryable: true,
      source_error: { type: "validation", subtype: "invalid_argument", param: "--text", reason: message, stderr: "private diagnostic" } });
    expect(errorText(error)).toBe(`${message} [invalid_argument]`);
    expect(errorText(error)).not.toContain("private diagnostic");
  });

  it("does not duplicate a CLI failure identifier already present in the hub sentence", () => {
    const message = "The source application rejected the reply text. [invalid_argument]";
    expect(errorText(new ApiError(502, message, { code: "inbox_send_failed", error: message, delivered: "none",
      source_error: { subtype: "invalid_argument" } }))).toBe(message);
  });

  it.each([
    [503, "kb_disabled", "lib-api.knowledge_disabled"],
    [503, "kb_unavailable", "lib-api.knowledge_unavailable"],
    [403, "kb_read_only", "lib-api.knowledge_read_only"],
    [503, "assistant_offline", "lib-api.manager_offline"],
  ] as const)("keeps %s %s distinct from a hub outage", async (status, code, key) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({
      code, error: "Request failed", detail: "private diagnostic",
    }), { status, headers: { "X-Request-Id": "request-1" } })));
    const error = await api("/kb/projects", { token: "test-token" }).catch((e: unknown) => e);
    expect(errorText(error)).toBe(t(key));
    expect(isOfflineError(errorText(error))).toBe(false);
    expect(errorText(error)).not.toContain("private diagnostic");
    expect((error as ApiError).requestId).toBe("request-1");
    expect((error as ApiError).body.detail).toBe("private diagnostic");
  });

  it.each(["/kb/projects", "/kb/chats?tag=example", "/kb-search?q=example", "/recordings/example"])(
    "recognizes the exact older disabled response only on knowledge routes: %s", async (path) => {
      vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({
        code: "internal", detail: "the knowledge base is off", error: "Request failed",
      }), { status: 503 })));
      expect(errorText(await api(path, { token: "test-token" }).catch((e: unknown) => e))).toBe(t("lib-api.knowledge_disabled"));
    },
  );

  it.each([
    ["/models", 503, "internal", "the knowledge base is off"],
    ["/kb-other/projects", 503, "internal", "the knowledge base is off"],
    ["/kb/projects", 502, "internal", "the knowledge base is off"],
    ["/kb/projects", 503, "internal", "wrapped: the knowledge base is off"],
    ["/kb/projects", 503, "unknown", "the knowledge base is off"],
    ["/kb/projects", 503, undefined, "the knowledge base is off"],
  ])("does not infer disabled from an ambiguous legacy response: %s %s %s %s", async (path, status, code, detail) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ code, detail, error: "Request failed" }), { status })));
    const error = await api(path as string, { token: "test-token" }).catch((e: unknown) => e);
    expect(errorText(error)).not.toBe(t("lib-api.knowledge_disabled"));
    expect(errorText(error)).not.toContain(detail);
  });

  it.each([
    new ApiError(404, "not found", {}),
    new ApiError(404, "entry missing", {}),
    new ApiError(400, "entry missing", { code: "not_found" }),
    new ApiError(400, "not_found", {}),
    new ApiError(400, "Not Found\n", {}),
  ])("explains missing content or an unsupported endpoint: %s", (error) => {
    expect(errorText(error)).toBe(t("lib-api.not_found", { detail: `HTTP ${error.status}: ${error.message}` }));
    expect(errorText(error)).toContain(error.message);
  });

  // #28383: a live Agent whose history its computer can't find: the hub's sentence says why, not "update the app".
  it("gives the hub's words for a computer's history not found with a reason", () => {
    const words = "Persona can't find the record of this conversation on the computer it's on.";
    expect(errorText(new ApiError(404, words, { code: "not_found", reason: "no_transcript", detail: "transcript for session s not found" }))).toBe(words);
    // only words, never the computer's detail; and without a reason (the hub's own 404) the generic explanation stays
    expect(errorText(new ApiError(404, "transcript for session s not found", { code: "not_found", detail: "transcript for session s not found" })))
      .toBe(t("lib-api.not_found", { detail: "HTTP 404: transcript for session s not found" }));
    expect(errorText(new ApiError(404, "", { code: "not_found", reason: "no_transcript" })))
      .toBe(t("lib-api.not_found", { detail: "HTTP 404" }));
  });

  // The hub's sentences for the three reasons (server i18n apierr-apierr: session_no_transcript, session_unknown,
  // session_unreadable), each with Persona as its one subject (#28383).
  it.each([
    ["no_transcript", "Persona can't find the record of this conversation on the computer it's on."],
    ["unknown_session", "Persona can't find this conversation."],
    ["session_unreadable", "This conversation can no longer be opened. Start a new conversation to continue."],
  ])("gives the hub's words for history reason %s", (reason, words) => {
    expect(errorText(new ApiError(404, words, { code: "not_found", reason }))).toBe(words);
  });

  it("keeps the generic line for a not_found reason the hub has no sentence of its own for", () => {
    const error = new ApiError(404, "The requested resource was not found.", { code: "not_found", reason: "some_other_reason" });
    expect(errorText(error)).toBe(t("lib-api.not_found", { detail: `HTTP 404: ${error.message}` }));
  });

  it("declares client features including counts_view and tool_views on REST requests unless overridden", async () => {
    expect(CLIENT_FEATURES).toContain("counts_view");
    expect(CLIENT_FEATURES).toContain("tool_views");
    expect(CLIENT_FEATURES).toContain("urgent_call_ring"); // the hub rings this page and this browser for urgent calls (#20818)
    expect(CLIENT_FEATURES).toContain("feed_full"); // this page clips the feed to its loaded history, so a cold read gets all of it (#23048)
    const fetch = vi.fn().mockImplementation(() => Promise.resolve(new Response("{}", { status: 200 })));
    vi.stubGlobal("fetch", fetch);
    await api("/sessions/m/s/items", { token: "test-token" });
    expect(new Headers(fetch.mock.calls[0][1].headers).get("X-Persona-Features")).toContain("tool_views");
    await api("/sessions/m/s/messages", { token: "test-token", headers: { "X-Persona-Features": "agent_message_hold" } });
    expect(new Headers(fetch.mock.calls[1][1].headers).get("X-Persona-Features")).toBe("agent_message_hold");
    expect(new Headers(fetch.mock.calls[0][1].headers).get("X-Persona-Client-Protocol")).toBe(String(CLIENT_PROTOCOL));
    expect(new Headers(fetch.mock.calls[0][1].headers).get("X-Persona-Min-Hub-Protocol")).toBe(String(MIN_HUB_PROTOCOL));
    expect(CLIENT_PROTOCOL).toBe(2);
    expect(MIN_HUB_PROTOCOL).toBe(1);
  });

  it("latches HTTP 409 app_too_old, stops subsequent business reads and writes, and preserves recovery and auth escape routes", async () => {
    const fetcher = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({
        code: "app_too_old",
        error: "Hub updated. Reload this page to continue.",
        hub_protocol: 2,
        min_client_protocol: 3,
      }), { status: 409 }))
      .mockImplementation((url: string) => Promise.resolve(new Response(
        String(url).endsWith("/api/v1/auth/tokens") ? JSON.stringify({ current: "dev-1", tokens: [{ id: "dev-1" }] }) : "{}",
        { status: 200 },
      )));
    vi.stubGlobal("fetch", fetcher);

    const refusalErr = await api("/todos", { method: "POST", json: { title: "hello" }, token: "test-token" }).catch((e: unknown) => e);
    expect(refusalErr).toBeInstanceOf(ApiError);
    expect((refusalErr as ApiError).code).toBe("app_too_old");
    expect(errorText(refusalErr)).toBe(t("app.hub_updated_refresh"));
    expect(isAppTooOld()).toBe(true);
    expect(isWriteBlockedByCompat()).toBe(true);
    expect(clientCompatRefusal()).toMatchObject({ code: "app_too_old", message: "Hub updated. Reload this page to continue." });

    // Subsequent business writes, reads, and binary reads fail locally without touching the network.
    for (const callPromise of [
      api("/sessions/m/s/messages", { method: "POST", json: { text: "draft" }, token: "test-token" }),
      api("/navigation", { token: "test-token" }),
      api("/inbox?folded=1", { token: "test-token" }),
      api("/assistant/conversations/c1/feed", { token: "test-token", dedupe: false }),
      apiBlob("/sessions/m/s/items/i1/image", { token: "test-token" }),
      api("/hub/update", { method: "POST", json: { target: "latest" }, token: "test-token" }),
      api("/hub/update/cancel", { method: "POST", token: "test-token" }),
      api("/hub/update/settings", { method: "PUT", json: { auto: true }, token: "test-token" }),
      api("/hub/update/check/job-1", { token: "test-token" }),
      api("/hub/update/backups/snap-1/apply/extra", { method: "POST", token: "test-token" }),
    ]) {
      const blocked = await callPromise.catch((e: unknown) => e);
      expect(blocked).toBeInstanceOf(ApiError);
      expect((blocked as ApiError).status).toBe(409);
      expect((blocked as ApiError).code).toBe("app_too_old");
    }
    expect(fetcher).toHaveBeenCalledTimes(1);

    // Escape-hatch recovery and auth routes (reads, HEAD, writes, and self-token revoke) remain reachable.
    // Revoking an unknown or foreign credential ID stays blocked locally during app_too_old.
    const unverifiedDelete = await api("/auth/tokens/other-dev", { method: "DELETE", token: "test-token" }).catch((e: unknown) => e);
    expect(unverifiedDelete).toBeInstanceOf(ApiError);
    expect((unverifiedDelete as ApiError).code).toBe("app_too_old");
    expect(fetcher).toHaveBeenCalledTimes(1);

    await api("/health", { token: "test-token", dedupe: false });
    await api("/health", { method: "HEAD", token: "test-token" });
    await api("/auth/tokens", { token: "test-token", dedupe: false });
    await api("/auth/tokens/dev-1", { method: "DELETE", token: "test-token" });
    const foreignDelete = await api("/auth/tokens/other-dev", { method: "DELETE", token: "test-token" }).catch((e: unknown) => e);
    expect(foreignDelete).toBeInstanceOf(ApiError);
    expect((foreignDelete as ApiError).code).toBe("app_too_old");
    await api("/auth/tokens", { method: "POST", json: {}, token: "test-token" });
    await api("/auth/browser-login/start", { method: "POST", json: {}, token: "test-token" });
    await api("/auth/browser-login/poll", { method: "POST", json: {}, token: "test-token" });
    await api("/auth/browser-login/confirm", { method: "POST", json: {}, token: "test-token" });
    await api("/auth/browser-login/approve", { method: "POST", json: {}, token: "test-token" });
    await api("/hub/recovery", { token: "test-token", dedupe: false });
    await api("/hub/recovery/bundles/abc/inspect", { method: "POST", json: {}, token: "test-token" });
    await api("/hub/recovery/bundles/abc/verify", { method: "POST", json: {}, token: "test-token" });
    await api("/hub/update", { token: "test-token", dedupe: false });
    await api("/hub/update/history", { token: "test-token", dedupe: false });
    await api("/hub/update/backup-scope?path=data", { token: "test-token", dedupe: false });
    await api("/hub/update/backups", { token: "test-token", dedupe: false });
    await api("/hub/update/backups/snap-1/entries?path=data", { token: "test-token", dedupe: false });
    await api("/hub/update/backups/snap-1/apply", { method: "POST", json: {}, token: "test-token" });
    await api("/app/android/latest", { token: "test-token", dedupe: false });
    expect(fetcher).toHaveBeenCalledTimes(20);

    // Real 409 metadata is preserved and hub_too_old cannot downgrade an active app_too_old latch.
    expect((refusalErr as ApiError).body).toMatchObject({ min_client_protocol: 3, hub_protocol: 2 });
    noteClientCompatRefusal("hub_too_old", "older hub");
    expect(isAppTooOld()).toBe(true);
    expect(clientCompatRefusal()?.code).toBe("app_too_old");

    // Path traversal tricks cannot slip past the recovery allowlist.
    for (const bypass of ["/hub/update/../todos", "/hub/recovery/../../inbox", "/auth/tokens/../sessions"]) {
      const err = await api(bypass, { token: "test-token", dedupe: false }).catch((e: unknown) => e);
      expect(err).toBeInstanceOf(ApiError);
      expect((err as ApiError).code).toBe("app_too_old");
    }
    expect(fetcher).toHaveBeenCalledTimes(20);
  });

  it("preserves AbortError instead of replacing it with app_too_old when an in-flight request is aborted", async () => {
    const controller = new AbortController();
    const fetcher = vi.fn().mockImplementation((_url: string, init?: RequestInit) => new Promise<Response>((_resolve, reject) => {
      init?.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true });
    }));
    vi.stubGlobal("fetch", fetcher);

    const p = api("/assistant", { token: "test-token", dedupe: false, signal: controller.signal }).catch((e: unknown) => e);
    noteClientCompatRefusal("app_too_old", "Hub updated.");
    controller.abort();
    const err = await p;
    expect(err).toBeInstanceOf(DOMException);
    expect((err as DOMException).name).toBe("AbortError");
  });

  it("drops already-queued background reads and pending transient read retries once app_too_old latches", async () => {
    const releases: (() => void)[] = [];
    const fetcher = vi.fn().mockImplementation((url: string) => {
      if (url.includes("/first") || url.includes("/second")) {
        return new Promise<Response>((resolve) => {
          releases.push(() => resolve(new Response(JSON.stringify({
            code: "app_too_old",
            error: "Hub updated.",
            min_client_protocol: 3,
          }), { status: 409 })));
        });
      }
      return Promise.resolve(new Response("{}", { status: 200 }));
    });
    vi.stubGlobal("fetch", fetcher);

    // Fill the 2-slot background lane, then queue both a deduped GET and a non-deduped GET behind them.
    const p1 = api("/first", { lane: "background", token: "test-token" }).catch((e: unknown) => e);
    const p2 = api("/second", { lane: "background", token: "test-token" }).catch((e: unknown) => e);
    const p3 = api("/third-queued", { lane: "background", token: "test-token" }).catch((e: unknown) => e);
    const p4 = api("/fourth-queued", { lane: "background", dedupe: false, token: "test-token" }).catch((e: unknown) => e);
    expect(fetcher).toHaveBeenCalledTimes(2);

    // First completes with 409 app_too_old; queued reads must reject locally without calling fetch.
    releases.shift()!();
    releases.shift()!();
    const [r1, r2, r3, r4] = await Promise.all([p1, p2, p3, p4]);
    expect((r1 as ApiError).code).toBe("app_too_old");
    expect((r2 as ApiError).code).toBe("app_too_old");
    expect((r3 as ApiError).code).toBe("app_too_old");
    expect((r4 as ApiError).code).toBe("app_too_old");
    expect(fetcher).toHaveBeenCalledTimes(2);

    // Also verify a pending transient retry halts if app_too_old latches during backoff.
    resetClientCompatRefusal();
    vi.stubEnv("MODE", "production");
    vi.useFakeTimers();
    try {
      const retryFetcher = vi.fn().mockResolvedValueOnce(new Response("{}", { status: 503 }));
      vi.stubGlobal("fetch", retryFetcher);
      const retryPromise = api("/retrying", { token: "test-token", dedupe: false }).catch((e: unknown) => e);
      await vi.advanceTimersByTimeAsync(10);
      expect(retryFetcher).toHaveBeenCalledTimes(1);
      noteClientCompatRefusal("app_too_old", "Hub updated.");
      await vi.advanceTimersByTimeAsync(10_000);
      const retryErr = await retryPromise;
      expect(retryErr).toBeInstanceOf(ApiError);
      expect((retryErr as ApiError).code).toBe("app_too_old");
      expect(retryFetcher).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
      vi.unstubAllEnvs();
    }
  });

  it("latches HTTP 409 hub_too_old with a readable message without blocking unrelated writes as app_too_old", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({
      code: "hub_too_old",
      error: "This Persona server is older than this page requires.",
      hub_protocol: 1,
    }), { status: 409 })));
    const err = await api("/assistant", { token: "test-token" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).code).toBe("hub_too_old");
    expect(errorText(err)).toBe("This Persona server is older than this page requires.");
    expect(clientCompatRefusal()).toMatchObject({ code: "hub_too_old", message: "This Persona server is older than this page requires." });
    expect(isWriteBlockedByCompat()).toBe(false);
  });

  it("adds an explicit query without changing the route used for routing and reports", async () => {
    const fetch = vi.fn().mockImplementation(() => Promise.resolve(new Response("{}", { status: 200 })));
    vi.stubGlobal("fetch", fetch);
    await api("/todos", { token: "test-token", query: { closed_limit: "50" } });
    expect(fetch.mock.calls[0][0]).toBe("/api/v1/todos?closed_limit=50");
    expect(fetch.mock.calls[0][1].query).toBeUndefined();
  });

  it.each([500, 501, 505, 599])("explains HTTP %s without discarding the server's reason", (status) => {
    expect(errorText(new ApiError(status, "storage failed", {}))).toBe(t("lib-api.server_error", { detail: `HTTP ${status}: storage failed` }));
  });

  it.each([502, 503, 504])("explains HTTP %s without claiming the hub is unreachable", (status) => {
    const text = errorText(new ApiError(status, "upstream unavailable", {}));
    expect(text).toBe(t("lib-api.hub_unavailable", { detail: `HTTP ${status}: upstream unavailable` }));
    expect(isOfflineError(text)).toBe(false);
  });

  // The hub's own sentence, not "the service couldn't complete this request (HTTP 502)" (#17431): that line is for what
  // stands in front of the hub.
  it.each([502, 503])("shows the hub's own reason for a coded HTTP %s, without its diagnostic detail", async (status) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({
      code: "accept_not_taken", error: "The answer did not go: the computer is offline", detail: "private diagnostic", delivered: "none",
    }), { status })));
    const error = await api("/todos/todo_v1/accept", { method: "POST", token: "test-token" }).catch((e: unknown) => e);
    expect(errorText(error)).toBe("The answer did not go: the computer is offline");
    expect(errorText(error)).not.toContain("private diagnostic");
    expect(isTransient(error)).toBe(false);
  });

  it.each([["", "HTTP 502"], ["Bad Gateway", "HTTP 502: Bad Gateway"]])("keeps the generic line for an empty or non-JSON gateway answer: %j", async (body, detail) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(body, { status: 502 })));
    const error = await api("/todos/todo_v1/accept", { method: "POST", token: "test-token" }).catch((e: unknown) => e);
    expect(errorText(error)).toBe(t("lib-api.hub_unavailable", { detail }));
    expect(isTransient(error)).toBe(true);
  });

  it("prefers the hub's localized user_message on 5xx and keeps HTTP status and request ID as secondary details", async () => {
    const um = "Studio couldn’t complete this request. Check the Agent or terminal on Studio, then try again.";
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({
      code: "internal", error: "Request failed", detail: "private diagnostic", machine_name: "Studio", user_message: um,
    }), { status: 502, headers: { "X-Request-Id": "84907326" } })));
    const err = await api("/sessions/m1/s1/modes", { method: "POST", json: { permission_mode: "bypassPermissions" }, token: "test-token" }).catch((e: unknown) => e);
    expect(errorText(err)).toBe(`${um} (HTTP 502, 84907326)`);
    expect(errorText(err)).not.toContain("private diagnostic");

    // Without X-Request-Id, include only HTTP status as secondary detail.
    const noReq = new ApiError(503, "offline", { code: "node_unreachable", delivered: "none", user_message: "Studio is offline." });
    expect(errorText(noReq)).toBe("Studio is offline. (HTTP 503)");

    // Transient reconnect (503 node_reconnecting): prefers user_message, and falls back to localized hub error without it.
    const reconnectingUM = "The connection to Studio just dropped and is reconnecting, so this request wasn’t sent. Wait a few seconds and try again.";
    const reconnecting = new ApiError(503, "The connection to this computer just dropped and is reconnecting.", {
      code: "node_reconnecting", delivered: "none", retryable: true, machine_name: "Studio", user_message: reconnectingUM,
    }, true, "req-rc1");
    expect(errorText(reconnecting)).toBe(`${reconnectingUM} (HTTP 503, req-rc1)`);
    expect(isTransient(reconnecting)).toBe(false);
    const reconnectingNoUM = new ApiError(503, "和这台电脑的连接刚断开，正在重连，这次请求还没有发出。请稍等几秒再试。", {
      code: "node_reconnecting", error: "和这台电脑的连接刚断开，正在重连，这次请求还没有发出。请稍等几秒再试。", delivered: "none", retryable: true,
    });
    expect(errorText(reconnectingNoUM)).toBe("和这台电脑的连接刚断开，正在重连，这次请求还没有发出。请稍等几秒再试。");

    // Computer-named 409 mode refusal uses user_message directly without appending HTTP status.
    const mode409 = new ApiError(409, "not running", { code: "modes_not_running", user_message: "This Agent on Studio has exited. Resume it first, then switch its permission mode." }, true, "req-2");
    expect(errorText(mode409)).toBe("This Agent on Studio has exited. Resume it first, then switch its permission mode.");
  });

  it.each(["", "HTTP 500"])("keeps a bare status only once: %s", (message) => {
    expect(errorText(new ApiError(500, message, {}, false))).toBe(t("lib-api.server_error", { detail: "HTTP 500" }));
  });

  it("keeps authentication and other client errors intact", () => {
    for (const [status, message] of [[401, "invalid token"], [403, "forbidden"], [409, "already exists"], [429, "slow down"], [400, "file not found in upload"]] as const) {
      expect(errorText(new ApiError(status, message, {}))).toBe(message);
    }
  });

  it("preserves non-API errors and the existing network explanation", () => {
    expect(errorText(new TypeError("Failed to fetch"))).toBe(t("lib-api.cant_reach_hub"));
    expect(errorText(new Error("invalid token"))).toBe("invalid token");
    expect(errorText("not found")).toBe("not found");
    expect(errorText(null)).toBe("null");
  });

  // A busy translation model (429 model_busy, #20110) says when to ask again: the hub's words, and the seconds kept.
  it.each([["7", 7], ["Wed, 02 Dec 2026 12:00:00 GMT", undefined], [null, undefined]] as const)(
    "keeps Retry-After %s as seconds on the error", async (header, seconds) => {
      const words = "The translation model is busy. Try again in a few seconds.";
      vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ code: "model_busy", error: words }),
        { status: 429, headers: header === null ? {} : { "Retry-After": header } })));
      const error = await api("/translate/message", { token: "test-token", method: "POST", json: {} }).catch((e: unknown) => e);
      expect((error as ApiError).retryAfter).toBe(seconds);
      expect((error as ApiError).code).toBe("model_busy");
      expect(errorText(error)).toBe(words);
    },
  );

  it("leaves the original error available to callers and session-specific explanations", () => {
    const message = "transcript for session deadbeef not found";
    const error = new ApiError(404, message, { code: "not_found" }, true, "request-1");
    expect(sessionLoadError(errorText(error))).toBe("找不到该会话，可能已被删除或链接中的 ID 不完整。");
    expect(error.message).toBe(message);
    expect(error.code).toBe("not_found");
    expect(error.requestId).toBe("request-1");
  });

  it.each([
    [404, '{"error":"not found"}', "HTTP 404: not found"],
    [500, "", "HTTP 500"],
    [502, "Bad Gateway", "HTTP 502: Bad Gateway"],
  ] as const)("formats a failed HTTP %s response through the REST client", async (status, body, detail) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(body, { status })));
    const error = await api("/missing", { token: "test-token" }).catch((e: unknown) => e);
    expect(error).toBeInstanceOf(ApiError);
    expect(errorText(error)).toContain(detail);
    expect(errorText(error)).not.toBe(detail);
  });
});

describe("an error page from a proxy in front of the hub", () => {
  it.each(["<!DOCTYPE html><html><title>502: Bad gateway</title></html>", "\n  <html><body>Bad Gateway</body></html>"])("shows the status, not the markup: %s", async (body) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(body, { status: 502 })));
    const text = errorText(await api("/missing", { token: "test-token" }).catch((e: unknown) => e));
    expect(text).toBe(t("lib-api.hub_unavailable", { detail: "HTTP 502" }));
  });
});

// A meeting photo's image (#3862 phase 3): an <img> can't send the bearer token or the manager, so the page reads the
// bytes itself and shows them from an object URL.
describe("a hub route's bytes", () => {
  it("sends the credentials and headers api does and gives the body back as it came", async () => {
    const png = new Uint8Array([0x89, 0x50, 0x4e, 0x47]);
    const fetch = vi.fn().mockResolvedValue(new Response(png, { status: 200, headers: { "Content-Type": "image/png" } }));
    vi.stubGlobal("fetch", fetch);
    const blob = await apiBlob("/recordings/r1/photos/1", { token: "test-token", headers: { "X-Persona-Manager": "m-1" } });
    expect(blob.type).toBe("image/png");
    expect(new Uint8Array(await blob.arrayBuffer())).toEqual(png);
    const headers = new Headers(fetch.mock.calls[0][1].headers);
    expect(fetch.mock.calls[0][0]).toBe("/api/v1/recordings/r1/photos/1");
    expect(headers.get("Authorization")).toBe("Bearer test-token");
    expect(headers.get("X-Persona-Manager")).toBe("m-1");
  });

  it("fails with the hub's error as api does", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: "no such photo", code: "photo_not_found" }), { status: 404 })));
    const err = await apiBlob("/recordings/r1/photos/9", { token: "test-token" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).code).toBe("photo_not_found");
  });

  // The visualization route's own answer is an HTML fragment (#10321): text/html on /api is legitimate only for
  // callers that explicitly say so, and the bytes come back untouched instead of an edge interception error.
  it("accepts a text/html answer only when the caller opts into it", async () => {
    const html = "<!doctype html><div>chart</div>";
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(html, { status: 200, headers: { "Content-Type": "text/html; charset=utf-8" } })));
    const blob = await apiBlob("/sessions/m/s/items/i1/visualization", { token: "test-token", allowHtmlResponse: true });
    expect(blob.type).toBe("text/html;charset=utf-8");
    expect(await blob.text()).toBe(html);
  });
});

// What the hub answers when the computer did not (server/internal/apierr Body and Call): the summary may already be in the
// page's language, the raw text in detail; the code is what the page goes by (#5031).
describe("a computer that did not answer", () => {
  const offline = new ApiError(503, "这台电脑未连接，请连接后重试。", { code: "node_unreachable", retryable: true, delivered: "none", detail: "MacBook: machine is offline" });
  const dropped = new ApiError(502, "rpc: connection closed", { code: "node_unreachable" });
  const timedOut = new ApiError(502, "send: context deadline exceeded", { code: "timeout" });

  it.each([
    ["offline", offline, "lib-api.computer_offline"],
    ["cut off mid-call", dropped, "lib-api.computer_dropped"],
    ["too slow", timedOut, "lib-api.computer_timeout"],
  ] as const)("says what became of a computer that is %s and what to do next", (_, error, key) => {
    const text = errorText(error);
    expect(text).toBe(t(key));
    expect(text).not.toContain(error.message);
    expect(text).not.toContain("HTTP 50");
    // the hub itself answered: not folded into "can't reach the hub" while the page's own connection is down
    expect(isOfflineError(text)).toBe(false);
  });

  it("calls it offline only when nothing went out", () => {
    for (const delivered of [undefined, "unknown", "yes"]) {
      expect(errorText(new ApiError(503, "machine is offline", { code: "node_unreachable", delivered }))).toBe(t("lib-api.computer_dropped"));
    }
  });

  it("leaves other gateway failures as they were", () => {
    expect(errorText(new ApiError(503, "upstream unavailable", {}))).toBe(t("lib-api.hub_unavailable", { detail: "HTTP 503: upstream unavailable" }));
    const internal = new ApiError(503, "private internal exception", { code: "internal", detail: "private diagnostic" });
    expect(errorText(internal)).toBe(t("lib-api.hub_unavailable", { detail: "HTTP 503" }));
    expect(internal.message).toBe("private internal exception");
  });
});

// The hub answered that nothing it can call directly is set up for the request (an Inbox draft): where to set one up,
// not a bare "HTTP 503" that reads as an outage.
describe("no model set up", () => {
  it("says where to set one up", () => {
    const noModel = new ApiError(503, "No model can be called directly to draft a reply", { code: "model_unavailable" });
    const text = errorText(noModel);
    expect(text).toBe(t("lib-api.model_unavailable"));
    expect(text).not.toContain("HTTP 50");
    expect(isOfflineError(text)).toBe(false);
  });
});

// A decision's accept the Agent's terminal refused, a dialog being open there (#7343): the hub answers 409 dialog_open,
// and the toast says to close the dialog in the terminal, not "try again later (HTTP 502)".
describe("a dialog open in the terminal", () => {
  it("says to close it there first", () => {
    const refused = new ApiError(409, "终端正在等待选择，请先到终端处理。", { code: "dialog_open", delivered: "none", retryable: false }); // i18n-ignore
    const text = errorText(refused);
    expect(text).toBe(t("lib-api.dialog_open"));
    expect(text).toContain("请先在终端中关闭该对话框"); // i18n-ignore
    expect(text).not.toContain("HTTP");
    expect(isTransient(refused)).toBe(false);
  });
});

describe("error language", { timeout: 30_000 }, () => {
  afterEach(() => initI18n("zh-Hans"), 30_000);

  it.each([
    ["zh-Hans", "未找到相关内容", "服务出现异常", "服务未能完成此次请求"],
    ["en", "Content not found", "The service ran into a problem", "The service couldn't complete this request"],
    ["ja", "内容が見つからない", "サービスで問題が発生しました", "サービスがこの要求を完了できませんでした"],
  ] as const)("uses the current %s catalog and retains diagnostics", async (lang, missing, server, gateway) => {
    await initI18n(lang);
    for (const [status, explanation] of [[404, missing], [500, server], [503, gateway]] as const) {
      const text = errorText(new ApiError(status, "original error", {}));
      expect(text).toContain(explanation);
      expect(text).toContain(`HTTP ${status}: original error`);
    }
  });

  it.each([
    ["zh-Hans", "当前离线", "连接已断开", "请求超时"],
    ["en", "is offline", "connection to this computer dropped", "timed out"],
    ["ja", "オフライン", "接続が切れました", "タイムアウト"],
  ] as const)("says what became of the computer in %s", async (lang, offline, dropped, timedOut) => {
    await initI18n(lang);
    expect(errorText(new ApiError(503, "MacBook: machine is offline", { code: "node_unreachable", delivered: "none" }))).toContain(offline);
    expect(errorText(new ApiError(502, "rpc: connection closed", { code: "node_unreachable" }))).toContain(dropped);
    expect(errorText(new ApiError(502, "send: context deadline exceeded", { code: "timeout" }))).toContain(timedOut);
  });
});
