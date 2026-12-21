import { afterEach, describe, expect, it, vi } from "vitest";

const { hubHandlers, mockState, mockSessions } = vi.hoisted(() => ({
  hubHandlers: new Map<string, (msg: Record<string, unknown>) => void>(),
  mockState: {
    features: ["preview"],
    machines: [{ id: "m1", hostname: "devbox.local" }],
  },
  mockSessions: {
    "m1/parent-1": { cwd: "/work/repo" },
  } as Record<string, { cwd: string }>,
}));

vi.mock("./router", async (importOriginal) => {
  const router = await importOriginal<typeof import("./router")>();
  return { parse: router.parse, routePath: router.routePath, navigate: vi.fn(), routeAt: () => null };
});

vi.mock("./store", () => ({
  getSession: (mid: string, sid: string) => mockSessions[`${mid}/${sid}`],
  getState: () => mockState,
  hubHas: (features: string[], name: string) => features.includes(name),
  larkOn: () => false,
  onHubEvent: (type: string, handler: (msg: Record<string, unknown>) => void) => {
    hubHandlers.set(type, handler);
    return () => {
      if (hubHandlers.get(type) === handler) hubHandlers.delete(type);
    };
  },
}));

import { setAgentOpenMode } from "./agent-open";
import { linkRoute, openLink, opensInApp, previewTarget } from "./links";
import { hubLinkTarget, isHubPortLink, isOwnImageURL, linkHref } from "./link-more";
import { closePanel, getPanel } from "./panel";
import { navigate } from "./router";
import { NARROW } from "./viewport";

function emitHello(msg: Record<string, unknown>) {
  hubHandlers.get("hello")?.(msg);
}

function emitEndpoints(endpoints: unknown) {
  hubHandlers.get("endpoints")?.({ type: "endpoints", endpoints });
}

const narrowState = { value: false };

function stubBrowser(origin: string, pathname = "/persona", narrow = false) {
  narrowState.value = narrow;
  const openSpy = vi.fn();
  vi.stubGlobal("location", { origin, href: `${origin}${pathname}`, pathname, search: "" });
  vi.stubGlobal("window", { open: openSpy, addEventListener() {}, removeEventListener() {} });
  vi.stubGlobal("matchMedia", (q: string) => ({
    get matches() { return q === NARROW && narrowState.value; },
    addEventListener() {},
    removeEventListener() {},
  }));
  return openSpy;
}

afterEach(() => {
  emitHello({ endpoints: [], public_url: "", mesh: { hubs: [] } });
  closePanel();
  setAgentOpenMode("panel");
  vi.mocked(navigate).mockReset();
  vi.unstubAllGlobals();
});

describe("remote IP and loopback hub link routing", () => {
  it("keeps loopback public_url subagent, agent, task, and conversation links in-app when browsing via remote IP", () => {
    const openSpy = stubBrowser("http://192.0.2.50:18660");
    // Mirrors server/internal/hub/endpoints.go: 127.0.0.1 is omitted from dialable endpoints,
    // while hello.public_url carries the configured loopback address used by assistant links.
    emitHello({
      public_url: "http://127.0.0.1:18660",
      endpoints: [{ url: "http://192.0.2.50:18660" }],
    });

    const subagentURL = "http://127.0.0.1:18660/s/m1/parent-1%40agent-9";
    const childURL = "http://127.0.0.1:18660/s/m1/child-session-1";
    const localhostSubagentURL = "http://localhost:18660/s/m1/child-session-1";
    const ipv6TodoURL = "http://[::1]:18660/todos/todo_42";
    const conversationURL = "http://127.0.0.1:18660/persona/conv-7";

    expect(linkRoute(subagentURL)).toEqual({ kind: "agent", mid: "m1", sid: "parent-1@agent-9" });
    expect(linkRoute(childURL)).toEqual({ kind: "agent", mid: "m1", sid: "child-session-1" });
    expect(linkRoute(localhostSubagentURL)).toEqual({ kind: "agent", mid: "m1", sid: "child-session-1" });
    expect(linkRoute(ipv6TodoURL)).toEqual({ kind: "task", id: "todo_42" });
    expect(linkRoute(conversationURL)).toEqual({ kind: "conversation", sid: "conv-7" });

    expect(opensInApp(subagentURL)).toBe(true);
    expect(opensInApp(localhostSubagentURL)).toBe(true);
    expect(opensInApp(ipv6TodoURL)).toBe(true);

    // <a href> uses a relative path so new-tab / long-press navigation stays on the remote IP origin.
    expect(linkHref(subagentURL)).toBe("/s/m1/parent-1%40agent-9");
    expect(linkHref(childURL)).toBe("/s/m1/child-session-1");
    expect(linkHref(localhostSubagentURL)).toBe("/s/m1/child-session-1");
    expect(linkHref(ipv6TodoURL)).toBe("/todos/todo_42");
    expect(linkHref(conversationURL)).toBe("/persona/conv-7");

    // Opening in-app routes to the side panel (folding subagent links under their parent) and never opens 127.0.0.1.
    openLink(subagentURL);
    expect(getPanel()).toEqual({ kind: "agent", mid: "m1", sid: "parent-1" });
    openLink(ipv6TodoURL);
    expect(getPanel()).toEqual({ kind: "task", todo: "todo_42" });
    openLink(conversationURL);
    expect(vi.mocked(navigate)).toHaveBeenCalledWith({ name: "persona", sid: "conv-7" });
    expect(openSpy).not.toHaveBeenCalled();

    // Own-hub images and port-chip / preview suppression recognize hello.public_url too.
    expect(isOwnImageURL("http://127.0.0.1:18660/api/v1/media/img-1")).toBe(true);
    expect(isHubPortLink({ port: 18660, path: "/s/m1/child-session-1", secure: false }, ["devbox.local"])).toBe(true);
  });

  it("keeps loopback public_url links in-app when browsing through an HTTPS reverse proxy on port 443", () => {
    const openSpy = stubBrowser("https://hub.example.com", "/persona", true);
    emitHello({
      public_url: "http://127.0.0.1:18660",
      endpoints: [{ url: "https://hub.example.com" }],
    });

    const subagentURL = "http://127.0.0.1:18660/s/m1/child-1";
    const todoURL = "http://localhost:18660/todos/todo_9";

    expect(linkRoute(subagentURL)).toEqual({ kind: "agent", mid: "m1", sid: "child-1" });
    expect(linkRoute(todoURL)).toEqual({ kind: "task", id: "todo_9" });
    expect(linkHref(subagentURL)).toBe("/s/m1/child-1");
    expect(linkHref(todoURL)).toBe("/todos/todo_9");

    openLink(subagentURL);
    expect(vi.mocked(navigate)).toHaveBeenCalledWith({ name: "session", mid: "m1", sid: "child-1" }, false, null);
    expect(openSpy).not.toHaveBeenCalled();
  });

  it("handles same-port loopback hub links on a remote IP even before hello arrives, without hijacking root or other ports", () => {
    const openSpy = stubBrowser("http://192.0.2.50:18660", "/s/m1/parent-1");

    // Stale/direct loopback link on the hub's own port resolves in-app and does not trigger dev-server preview.
    const samePortSubagent = "http://127.0.0.1:18660/s/m1/child-1";
    expect(linkRoute(samePortSubagent)).toEqual({ kind: "agent", mid: "m1", sid: "child-1" });
    expect(linkHref(samePortSubagent)).toBe("/s/m1/child-1");
    expect(previewTarget(samePortSubagent)).toBeNull();
    expect(isHubPortLink({ port: 18660, path: "/s/m1/child-1", secure: false }, ["devbox.local"])).toBe(true);

    // Without an explicit loopback public_url, bare root on that port is not hijacked.
    expect(linkRoute("http://127.0.0.1:18660/").kind).toBe("web");

    // Other loopback ports remain external / dev-server preview links.
    for (const devURL of [
      "http://127.0.0.1:5173/",
      "http://127.0.0.1:5173/s/m1/child-1",
      "http://localhost:3000/todos/todo_1",
      "http://[::1]:8080/persona/conv-1",
    ]) {
      expect(linkRoute(devURL).kind, devURL).toBe("web");
      expect(linkHref(devURL), devURL).toBe(devURL);
      expect(hubLinkTarget(devURL), devURL).toBeNull();
    }
    expect(previewTarget("http://127.0.0.1:5173/")).toEqual({ mid: "m1", sid: "parent-1", cwd: "/work/repo", port: 5173, path: "/" });
    expect(isHubPortLink({ port: 5173, path: "/", secure: false }, ["devbox.local"])).toBe(false);

    openLink("http://127.0.0.1:5173/");
    expect(getPanel()).toEqual({ kind: "preview", mid: "m1", sid: "parent-1", cwd: "/work/repo", port: 5173, path: "/" });
    expect(openSpy).not.toHaveBeenCalled();
  });

  it("works cleanly on local 127.0.0.1 access and keeps localhost aliases on the current origin", () => {
    stubBrowser("http://127.0.0.1:18660");
    emitHello({
      public_url: "http://127.0.0.1:18660",
      endpoints: [{ url: "http://192.0.2.50:18660" }],
    });

    expect(linkRoute("http://127.0.0.1:18660/s/m1/child-1")).toEqual({ kind: "agent", mid: "m1", sid: "child-1" });
    expect(linkHref("http://127.0.0.1:18660/s/m1/child-1")).toBe("http://127.0.0.1:18660/s/m1/child-1");
    expect(linkRoute("http://localhost:18660/s/m1/child-1")).toEqual({ kind: "agent", mid: "m1", sid: "child-1" });
    expect(linkHref("http://localhost:18660/s/m1/child-1")).toBe("/s/m1/child-1");
    // Unrelated port still stays web.
    expect(linkRoute("http://127.0.0.1:5173/s/m1/child-1").kind).toBe("web");
    expect(linkHref("http://127.0.0.1:5173/s/m1/child-1")).toBe("http://127.0.0.1:5173/s/m1/child-1");
  });

  it("strips a subpath on public_url and updates endpoints when an endpoints event arrives", () => {
    stubBrowser("http://192.0.2.50:18660");
    emitHello({
      public_url: "https://hub.example.com/persona",
      endpoints: [],
      mesh: { hubs: [{ self: true, endpoints: ["https://mesh.example.com:19443"] }] },
    });

    expect(linkRoute("https://hub.example.com/persona/s/m1/sub-1")).toEqual({ kind: "agent", mid: "m1", sid: "sub-1" });
    expect(linkHref("https://hub.example.com/persona/s/m1/sub-1")).toBe("/s/m1/sub-1");
    expect(linkRoute("https://mesh.example.com:19443/todos/todo_5")).toEqual({ kind: "task", id: "todo_5" });
    expect(linkHref("https://mesh.example.com:19443/todos/todo_5")).toBe("/todos/todo_5");

    emitEndpoints([{ url: "http://198.51.100.7:18660" }]);
    expect(linkRoute("http://198.51.100.7:18660/s/m1/sub-2")).toEqual({ kind: "agent", mid: "m1", sid: "sub-2" });
    expect(linkHref("http://198.51.100.7:18660/s/m1/sub-2")).toBe("/s/m1/sub-2");
  });
});
