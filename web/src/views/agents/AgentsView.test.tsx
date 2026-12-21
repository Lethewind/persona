// @vitest-environment jsdom
// The personal agent list (views/agents/AgentsView.tsx) with one source failing while another lists agents: the failing
// source's hint shows as a notice above the agents, in the paged and the legacy list (#3098).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AgentSession } from "../../lib/agents";

const state = vi.hoisted(() => ({
  messages: (() => Promise.resolve({ messages: [], hasMore: false })) as (id: string) => Promise<unknown>,
  features: [] as string[],
  list: { sessions: [] as unknown[], loaded: true, error: "", hints: [] as string[], sources: null },
}));
vi.mock("../../lib/agents", async (original) => ({
  ...(await original<typeof import("../../lib/agents")>()),
  useAgentList: () => state.list,
}));
vi.mock("../../lib/agent-more", async (original) => ({
  ...(await original<typeof import("../../lib/agent-more")>()),
  fetchHiddenSessions: async () => [],
  fetchMessages: (id: string) => state.messages(id),
  markRead: async () => {},
}));
vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()),
  useStore: <T,>(select: (s: { features: string[] }) => T): T => select({ features: state.features }),
}));
// hub media signs its address asynchronously; here it is the route's own address at once
vi.mock("../../lib/url-sign-reads", async (original) => ({
  ...(await original<typeof import("../../lib/url-sign-reads")>()),
  useSignedURL: (src: string) => src,
}));
// the paged list fetches its own rows; the notice is what is under test
vi.mock("./PagedSessionList", () => ({ PagedSessionList: () => null }));
import { AgentsView } from "./AgentsView";
import { ApiError } from "../../lib/api";
import { t } from "../../i18n";

vi.hoisted(() => {
  (globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;
});

const agent = { id: "lark:a", title: "Cue", unreadCount: 0, rankTimeMs: 1 } as AgentSession;
const notice = () => document.querySelector("[role=status]")?.textContent ?? "";

let root: Root;
let el: HTMLDivElement;
beforeEach(() => {
  el = document.createElement("div");
  document.body.append(el);
  root = createRoot(el);
});
afterEach(() => {
  act(() => root.unmount());
  el.remove();
  history.replaceState(null, "", "/");
});

describe.each([["paged", ["sessions_list"]], ["legacy", []]])("personal agents, %s list", (_, features) => {
  it("names a failing source above the agents the others list", async () => {
    state.features = features;
    state.list = { ...state.list, sessions: [agent], hints: ["plugin not running"] };
    await act(async () => root.render(<AgentsView onToggleSidebar={() => {}} />));
    expect(notice()).toContain(t("agents-agentsview.sources_unavailable"));
    expect(notice()).toContain("plugin not running");
  });

  it("shows no notice when every source lists", async () => {
    state.features = features;
    state.list = { ...state.list, sessions: [agent], hints: [] };
    await act(async () => root.render(<AgentsView onToggleSidebar={() => {}} />));
    expect(notice()).toBe("");
  });
});

describe("a link to a personal agent's conversation the hub doesn't have (web usability audit item 39)", () => {
  it("says so plainly with the way back to the list, and no box left loading", async () => {
    state.features = ["sessions_list"];
    state.list = { ...state.list, sessions: [], hints: [] };
    state.messages = () => Promise.reject(new ApiError(404, "not found", { error: "not found" }));
    await act(async () => root.render(<AgentsView id="does-not-exist" onToggleSidebar={() => {}} />));
    // the header names the list it belongs to; what is missing is said once, in the empty state
    expect(document.querySelector("h1")?.textContent).toBe(t("agents-agentsview.title"));
    expect(document.querySelector("[role=status]")?.textContent).toContain(t("not-found.agent_title"));
    expect(document.body.textContent?.split(t("not-found.agent_title")).length).toBe(2);
    expect(document.body.textContent).toContain(t("not-found.agent_detail"));
    expect(document.body.textContent).not.toContain("404");
    expect(document.querySelector("textarea")).toBeNull();
    history.replaceState(null, "", "/a/does-not-exist");
    const back = [...document.querySelectorAll("button")].find((b) => b.textContent === t("not-found.agent_back"));
    await act(async () => back!.click());
    expect(location.pathname).toBe("/a");
  });

  it("keeps the conversation and its error for another failure", async () => {
    state.list = { ...state.list, sessions: [], hints: [] };
    state.messages = () => Promise.reject(new ApiError(500, "storage unavailable", {}));
    await act(async () => root.render(<AgentsView id="lark:a" onToggleSidebar={() => {}} />));
    expect(document.body.textContent).not.toContain(t("not-found.agent_title"));
    expect(document.querySelector("textarea")).not.toBeNull();
  });
});

describe("attachment blocks in a personal agent's conversation (#31778)", () => {
  const page = (blocks: unknown[]) => () =>
    Promise.resolve({ session: { id: "pac:a", title: "Gemini", canSend: true }, hasMore: false,
      messages: [{ externalId: "m1", role: "assistant", createTimeMs: 1, blocks }] });

  it("draws a safe https picture through the hub's remote image route, and file names for the rest, never JSON or a local path", async () => {
    state.features = ["sessions_list", "remote_images"];
    state.list = { ...state.list, sessions: [], hints: [] };
    state.messages = page([
      { type: "attachment", kind: "image", name: "Generated image 1", url: "https://example.com/i/1.png" },
      { type: "attachment", kind: "image/png", name: "/Users/someone/Pictures/gemini/out-2.png" },
      { type: "attachment", kind: "image", name: "evil.png", url: "javascript:alert(1)" },
    ]);
    await act(async () => root.render(<AgentsView id="pac:a" onToggleSidebar={() => {}} />));
    // the hub route's picture, never the host's address itself
    const imgs = document.querySelectorAll('a[href="https://example.com/i/1.png"] img');
    expect(imgs).toHaveLength(1);
    expect(imgs[0].getAttribute("src")).toContain("/api/v1/remote-image?url=" + encodeURIComponent("https://example.com/i/1.png"));
    expect(imgs[0].getAttribute("alt")).toBe("Generated image 1");
    expect(imgs[0].getAttribute("loading")).toBe("lazy");
    const link = imgs[0].closest("a");
    expect(link?.getAttribute("href")).toBe("https://example.com/i/1.png");
    expect(link?.getAttribute("rel")).toContain("noreferrer");
    const text = document.body.textContent ?? "";
    expect(text).toContain("out-2.png");
    expect(text).toContain("evil.png");
    expect(text).not.toContain("/Users/someone");
    expect(text).not.toContain('"type"');
    expect(document.querySelector("pre")).toBeNull();
    expect(document.querySelector('a[href^="javascript:"]')).toBeNull();
  });

  it("asks before loading a picture from elsewhere on a hub without the remote image route", async () => {
    state.features = ["sessions_list"];
    state.list = { ...state.list, sessions: [], hints: [] };
    state.messages = page([{ type: "attachment", kind: "image", name: "Generated image 1", url: "https://example.com/i/1.png" }]);
    await act(async () => root.render(<AgentsView id="pac:a" onToggleSidebar={() => {}} />));
    // the shared consent gate is a lazy chunk (ui/ExternalImage.tsx)
    await act(async () => {
      await import("../../ui/ExternalImageGate");
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(document.querySelector("img[alt='Generated image 1']")).toBeNull();
    const ask = [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("example.com"));
    expect(ask).toBeTruthy();
    await act(async () => ask!.click());
    const img = document.querySelector<HTMLImageElement>("img[alt='Generated image 1']");
    expect(img?.getAttribute("src")).toBe("https://example.com/i/1.png");
    expect(img?.getAttribute("referrerpolicy")).toBe("no-referrer");
  });
});
