// @vitest-environment jsdom
// MeetingsPage extension slot tests: verifies `meetings_section` renders live meetings and calls from extensions,
// keeps empty and unsupported states completely hidden without unmounting invalidation listeners, updates live on
// `extension_ui { invalidate: true }`, and blocks non-HTTPS URLs (javascript:, http:) while allowing https:// links.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({
  listeners: new Map<string, Set<(msg: Record<string, unknown>) => void>>(),
}));

const STORE_STATE = vi.hoisted(() => ({
  features: ["extensions", "extension_ui_slots"],
  conn: "online" as const,
  version: "1",
}));

vi.mock("../../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../../lib/store")>();
  return {
    ...real,
    getState: () => ({ ...real.getState(), ...STORE_STATE }),
    useStore: <T,>(selector: (state: ReturnType<typeof real.getState>) => T): T =>
      selector({ ...real.getState(), ...STORE_STATE } as ReturnType<typeof real.getState>),
    onHubEvent: (type: string, cb: (msg: Record<string, unknown>) => void) => {
      let set = hub.listeners.get(type);
      if (!set) {
        set = new Set();
        hub.listeners.set(type, set);
      }
      set.add(cb);
      return () => {
        set?.delete(cb);
      };
    },
  };
});

import { refreshExtensionPlaces } from "../../../lib/extension-slots";
import { loadPages } from "../../../lib/lazy-page";
import { resetManagerChoice, setRosterDefault } from "../../../lib/manager-choice";
import { hasVisibleViewContent } from "./MeetingsExtensionSections";
import { MeetingsPage } from "./MeetingsPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let places: Array<{ extension: string; extension_name?: string; id: string; title: string; placement: string; size?: string }> = [];
let renderQueue: Array<() => { status?: number; body: unknown }> = [];
let renderCalls = 0;

function emitHub(type: string, msg: Record<string, unknown>) {
  for (const cb of hub.listeners.get(type) ?? []) cb({ type, ...msg });
}

async function flush(rounds = 8) {
  await act(async () => {
    await vi.dynamicImportSettled();
  });
  for (let i = 0; i < rounds; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

beforeAll(() => loadPages(), 60_000);

beforeEach(() => {
  localStorage.clear();
  places = [];
  renderQueue = [];
  renderCalls = 0;
  resetManagerChoice();
  setRosterDefault("assistant");
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const url = String(input);
    const method = init?.method ?? "GET";
    const ok = (body: unknown, status = 200) => ({
      ok: status >= 200 && status < 300,
      status,
      text: async () => JSON.stringify(body),
      headers: new Headers({ "Content-Type": "application/json" }),
    });
    if (url.endsWith("/api/v1/assistant")) return ok({ meeting_transcription_ready: true });
    if (url.includes("/extensions/-/speech-setup")) return ok({ code: "not_found", error: "not found" }, 404);
    if (url.endsWith("/api/v1/kb/recordings")) return ok({ items: [] });
    if (url.endsWith("/api/v1/recordings")) return ok({ now: [] });
    if (url.includes("/extensions/-/ui") && !url.includes("/-/ui/")) return ok({ ui: places });
    if (url.includes("/-/ui/") && method === "POST") {
      renderCalls += 1;
      const next = renderQueue.length > 1 ? renderQueue.shift()! : renderQueue[0];
      const reply = next ? next() : { body: { view: { sections: [] } } };
      return ok(reply.body, reply.status ?? 200);
    }
    return ok({});
  }));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  places = [];
  refreshExtensionPlaces();
  resetManagerChoice();
  vi.unstubAllGlobals();
});

const ONGOING_PLACE = {
  extension: "meeting-ext",
  extension_name: "Meeting Connector",
  id: "ongoing",
  title: "Ongoing meetings",
  placement: "meetings_section",
  size: "full",
};

const LIVE_MEETINGS_AND_CALLS_VIEW = {
  title: "In progress now",
  refresh_after: 30,
  sections: [
    {
      items: [
        {
          type: "row",
          key: "meeting-1",
          icon: "video",
          title: "Architecture Weekly",
          subtitle: "123 456 789 · Started 10:00",
          badge: { text: "Meeting", tone: "positive" },
          actions: [
            { title: "Copy meeting ID", action: { id: "copy-meeting-1", copy: { text: "123456789" } } },
          ],
        },
        {
          type: "link",
          key: "meeting-1-join",
          title: "Join meeting",
          url: "https://meet.example.com/j/123456789",
        },
        {
          type: "row",
          key: "call-1",
          icon: "chat",
          title: "1:1 Design Call",
          subtitle: "Started 10:15",
          badge: { text: "Call", tone: "caution" },
        },
      ],
    },
  ],
};

async function mountPage() {
  act(() => root.render(<MeetingsPage />));
  act(() => refreshExtensionPlaces());
  await flush();
}

describe("MeetingsPage meetings_section extension slot", () => {
  it("renders nothing when no extension declares a meetings_section", async () => {
    places = [];
    await mountPage();

    expect(host.querySelector('[data-testid="meetings-extension-sections"]')).toBeNull();
    expect(renderCalls).toBe(0);
  });

  it("keeps empty state hidden until invalidation delivers live meetings and calls, then hides cleanly when ended", async () => {
    places = [ONGOING_PLACE];
    renderQueue = [
      () => ({ body: { view: { sections: [] } } }),
      () => ({ body: { view: LIVE_MEETINGS_AND_CALLS_VIEW } }),
      () => ({ body: { view: { sections: [] } } }),
    ];

    await mountPage();

    const region = host.querySelector('[data-testid="meetings-extension-sections"]') as HTMLElement;
    expect(region).not.toBeNull();
    expect(region.dataset.visible).toBe("false");
    expect(region.classList.contains("hidden")).toBe(true);
    expect(region.getAttribute("aria-hidden")).toBe("true");
    expect(region.querySelector("h2")).toBeNull();

    // Extension pushes ui.invalidate once a meeting and call start -> section appears live without page reload.
    act(() => {
      emitHub("extension_ui", { extension: "meeting-ext", id: "ongoing", invalidate: true, manager: "assistant" });
    });
    await flush();

    expect(region.dataset.visible).toBe("true");
    expect(region.classList.contains("hidden")).toBe(false);
    expect(region.getAttribute("role")).toBe("region");
    expect(region.textContent).toContain("In progress now");
    expect(region.textContent).toContain("Meeting Connector");
    expect(region.textContent).toContain("Architecture Weekly");
    expect(region.textContent).toContain("123 456 789 · Started 10:00");
    expect(region.textContent).toContain("Meeting");
    expect(region.textContent).toContain("1:1 Design Call");
    expect(region.textContent).toContain("Started 10:15");
    expect(region.textContent).toContain("Call");

    const joinLink = region.querySelector<HTMLAnchorElement>('a[href="https://meet.example.com/j/123456789"]');
    expect(joinLink).not.toBeNull();
    expect(joinLink?.getAttribute("target")).toBe("_blank");
    expect(joinLink?.getAttribute("rel")).toContain("noopener");
    expect(joinLink?.getAttribute("rel")).toContain("noreferrer");

    // Once meetings end and extension invalidates again -> section hides cleanly again (throttled to 1s).
    vi.useFakeTimers();
    try {
      await act(async () => {
        emitHub("extension_ui", { extension: "meeting-ext", id: "ongoing", invalidate: true, manager: "assistant" });
        await vi.advanceTimersByTimeAsync(1100);
      });
    } finally {
      vi.useRealTimers();
    }
    await flush();

    expect(region.dataset.visible).toBe("false");
    expect(region.classList.contains("hidden")).toBe(true);
  });

  it("stays hidden when the extension answers 404 unsupported and recovers on invalidation", async () => {
    places = [ONGOING_PLACE];
    renderQueue = [
      () => ({ status: 404, body: { code: "unsupported", error: "no ongoing meetings" } }),
      () => ({ body: { view: LIVE_MEETINGS_AND_CALLS_VIEW } }),
    ];

    await mountPage();

    const region = host.querySelector('[data-testid="meetings-extension-sections"]') as HTMLElement;
    expect(region).not.toBeNull();
    expect(region.dataset.visible).toBe("false");
    expect(region.classList.contains("hidden")).toBe(true);

    act(() => {
      emitHub("extension_ui", { extension: "meeting-ext", id: "ongoing", invalidate: true, manager: "assistant" });
    });
    await flush();

    expect(region.dataset.visible).toBe("true");
    expect(region.textContent).toContain("Architecture Weekly");
  });

  it("blocks javascript: and http: join links while keeping https: links clickable", async () => {
    places = [ONGOING_PLACE];
    renderQueue = [
      () => ({
        body: {
          view: {
            title: "Ongoing",
            sections: [
              {
                items: [
                  { type: "link", key: "safe", title: "Safe join", url: "https://meet.example.com/j/999" },
                  { type: "link", key: "xss", title: "Bad JS", url: "javascript:alert(1)" },
                  { type: "link", key: "plain-http", title: "Insecure HTTP", url: "http://meet.example.com/j/999" },
                ],
              },
            ],
          },
        },
      }),
    ];

    await mountPage();

    const region = host.querySelector('[data-testid="meetings-extension-sections"]') as HTMLElement;
    expect(region).not.toBeNull();
    expect(region.dataset.visible).toBe("true");
    expect(region.querySelector('a[href="https://meet.example.com/j/999"]')).not.toBeNull();
    expect(region.querySelector('a[href^="javascript:"]')).toBeNull();
    expect(region.querySelector('a[href^="http://"]')).toBeNull();
    expect(region.textContent).not.toContain("Bad JS");
    expect(region.textContent).not.toContain("Insecure HTTP");
  });

  it("treats sections whose items are all hidden by conditional visibility as empty", () => {
    expect(hasVisibleViewContent({ sections: [] })).toBe(false);
    expect(
      hasVisibleViewContent({
        model: { hasMeetings: false },
        sections: [{ visible: { $expr: ["get", "hasMeetings"] }, items: [{ type: "text", text: "hidden" }] }],
      }),
    ).toBe(false);
    expect(
      hasVisibleViewContent({
        model: { hasMeetings: true },
        sections: [{ visible: { $expr: ["get", "hasMeetings"] }, items: [{ type: "text", text: "shown" }] }],
      }),
    ).toBe(true);
  });
});
