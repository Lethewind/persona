// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { CLIENT_PROTOCOL, MIN_HUB_PROTOCOL, resetClientCompatRefusal, setToken } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { BackgroundAiPage } from "./BackgroundAiPage";

const managerMock = vi.hoisted(() => ({ current: "" }));
const patchAssistantMock = vi.hoisted(() => vi.fn());

vi.mock("../../lib/manager-choice", async (original) => ({
  ...await original<typeof import("../../lib/manager-choice")>(),
  useShownManager: () => managerMock.current,
}));
vi.mock("../../lib/store", async (original) => ({
  ...await original<typeof import("../../lib/store")>(),
  patchAssistant: (...args: unknown[]) => patchAssistantMock(...args),
}));

let prevActEnv: boolean | undefined;

async function waitForCondition(check: () => boolean, attempts = 25): Promise<void> {
  for (let i = 0; i < attempts; i++) {
    if (check()) return;
    await act(async () => { await Promise.resolve(); });
  }
  expect(check()).toBe(true);
}

beforeEach(async () => {
  const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
  prevActEnv = g.IS_REACT_ACT_ENVIRONMENT;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  managerMock.current = "";
  patchAssistantMock.mockReset();
  await initI18n("en");
  setToken("test-token");
});

afterEach(async () => {
  const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
  g.IS_REACT_ACT_ENVIRONMENT = prevActEnv;
  vi.unstubAllGlobals();
  resetClientCompatRefusal();
  setToken("");
  await initI18n("zh-Hans");
});

describe("BackgroundAiPage transport", () => {
  it("sends Authorization and client protocol headers on load and PUT, and rejects malformed HTTP 200 saves without patching state", async () => {
    let getAssistantResponse = () => new Response(JSON.stringify({ inbox_triage_enabled: false }), { status: 200, headers: { "Content-Type": "application/json" } });
    let putResponse = () => new Response("not-json-body", { status: 200, headers: { "Content-Type": "text/plain" } });
    const fetcher = vi.fn<typeof fetch>(async (url, init) => {
      const u = String(url);
      if (u.endsWith("/api/v1/model-config")) {
        return new Response(JSON.stringify({ purposes: [], providers: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (u.endsWith("/api/v1/assistant") && (init?.method ?? "GET") === "GET") {
        return getAssistantResponse();
      }
      if (u.endsWith("/api/v1/assistant") && init?.method === "PUT") {
        return putResponse();
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetcher);

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    try {
      await act(async () => {
        root.render(createElement(BackgroundAiPage));
      });
      await waitForCondition(() => container.querySelector('button[role="switch"]') !== null);

      expect(fetcher).toHaveBeenCalledTimes(2);
      for (const [, init] of fetcher.mock.calls) {
        const headers = new Headers(init?.headers);
        expect(headers.get("Authorization")).toBe("Bearer test-token");
        expect(headers.get("X-Persona-Client-Protocol")).toBe(String(CLIENT_PROTOCOL));
        expect(headers.get("X-Persona-Min-Hub-Protocol")).toBe(String(MIN_HUB_PROTOCOL));
      }

      // Trigger toggle with malformed 200 response: must fail closed and NOT patch local state.
      const toggle = container.querySelector('button[role="switch"]') as HTMLButtonElement;
      expect(toggle.getAttribute("aria-checked")).toBe("false");
      await act(async () => { toggle.click(); });
      await waitForCondition(() => fetcher.mock.calls.length === 3 && toggle.disabled === false);
      expect(patchAssistantMock).not.toHaveBeenCalled();
      expect(toggle.getAttribute("aria-checked")).toBe("false");

      // Null-typed field in JSON HTTP 200 with an unrelated reread ({ ok: true }) fails closed without patching state.
      putResponse = () => new Response(JSON.stringify({ inbox_triage_enabled: null }), { status: 200, headers: { "Content-Type": "application/json" } });
      getAssistantResponse = () => new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "Content-Type": "application/json" } });
      await act(async () => { toggle.click(); });
      await waitForCondition(() => fetcher.mock.calls.length === 5 && toggle.disabled === false);
      expect(patchAssistantMock).not.toHaveBeenCalled();
      expect(toggle.getAttribute("aria-checked")).toBe("false");

      // Valid JSON acknowledgement updates state and sends protocol headers + payload.
      putResponse = () => new Response(JSON.stringify({ inbox_triage_enabled: true }), { status: 200, headers: { "Content-Type": "application/json" } });
      await act(async () => { toggle.click(); });
      await waitForCondition(() => patchAssistantMock.mock.calls.length === 1);
      const putInit = fetcher.mock.calls[5]?.[1];
      const putHeaders = new Headers(putInit?.headers);
      expect(putHeaders.get("X-Persona-Client-Protocol")).toBe(String(CLIENT_PROTOCOL));
      expect(JSON.parse(String(putInit?.body))).toEqual({ inbox_triage_enabled: true });
      expect(toggle.getAttribute("aria-checked")).toBe("true");
    } finally {
      await act(async () => root.unmount());
      container.remove();
    }
  });

  it("reloads profile when shown manager changes and refuses editing when /assistant fails", async () => {
    let failAssistant = true;
    const fetcher = vi.fn<typeof fetch>(async (url, init) => {
      const u = String(url);
      if (u.endsWith("/api/v1/model-config")) {
        return new Response(JSON.stringify({ purposes: [], providers: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (u.endsWith("/api/v1/assistant")) {
        if (failAssistant) return new Response(JSON.stringify({ error: "unavailable" }), { status: 503, headers: { "Content-Type": "application/json" } });
        const mgr = new Headers(init?.headers).get(MANAGER_HEADER) ?? "default";
        return new Response(JSON.stringify({ inbox_triage_enabled: mgr === "mgr-b" }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetcher);

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    try {
      managerMock.current = "mgr-a";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => container.textContent?.includes("unavailable") === true);
      expect(container.querySelectorAll('button[role="switch"]').length).toBe(0);

      failAssistant = false;
      managerMock.current = "mgr-b";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => container.querySelector('button[role="switch"]')?.getAttribute("aria-checked") === "true");
      const lastAssistantCall = [...fetcher.mock.calls].reverse().find(([u]) => String(u).endsWith("/api/v1/assistant"));
      expect(new Headers(lastAssistantCall?.[1]?.headers).get(MANAGER_HEADER)).toBe("mgr-b");
    } finally {
      await act(async () => root.unmount());
      container.remove();
    }
  });
});
