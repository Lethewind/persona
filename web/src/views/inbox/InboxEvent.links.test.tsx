// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import type { InboxItem } from "../../lib/inbox";
import { safeSuggestionLinks } from "../../lib/inbox-events";
import { SuggestionCard } from "./InboxEvent";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("safeSuggestionLinks", () => {
  it("filters unsafe schemes/credentials, deduplicates, fills fallback titles, and caps at 5", () => {
    const got = safeSuggestionLinks([
      { title: "Rollout Sheet", url: "https://docs.example.com/sheet/s1" },
      { title: "Dup", url: "HTTPS://DOCS.EXAMPLE.COM/sheet/s1" },
      { title: "JS", url: "javascript:alert(1)" },
      { title: "Data", url: "data:text/html,hi" },
      { title: "Creds", url: "https://user:pass@example.com/x" },
      { url: "http://status.example.com/runs/42" },
      { title: "PR 1", url: "https://github.com/org/repo/pull/1" },
      { title: "PR 2", url: "https://github.com/org/repo/pull/2" },
      { title: "Board", url: "https://board.example.com/q4" },
      { title: "Sixth", url: "https://board.example.com/q5" },
    ]);
    expect(got).toEqual([
      { title: "Rollout Sheet", url: "https://docs.example.com/sheet/s1" },
      { title: "status.example.com/runs/42", url: "http://status.example.com/runs/42" },
      { title: "PR 1", url: "https://github.com/org/repo/pull/1" },
      { title: "PR 2", url: "https://github.com/org/repo/pull/2" },
      { title: "Board", url: "https://board.example.com/q4" },
    ]);
  });
});

describe("SuggestionCard artifact links", () => {
  it("renders clickable external artifact links with safe rel/target attributes", () => {
    const item = {
      id: "i1",
      source: "lark",
      title: "Release sync",
      suggestion: {
        version: 1,
        kind: "reply",
        text: "Shared the rollout sheet.",
        note: "Prepared from the latest canary run.",
        links: [
          { title: "Rollout Sheet", url: "https://docs.example.com/sheet/s1" },
          { title: "Unsafe", url: "javascript:alert(1)" },
          { url: "https://github.com/org/repo/pull/42" },
        ],
      },
    } as unknown as InboxItem;

    act(() => root.render(<SuggestionCard item={item} suggestion={item.suggestion!} />));
    const anchors = [...host.querySelectorAll<HTMLAnchorElement>("[data-suggestion-link]")];
    expect(anchors).toHaveLength(2);
    expect(anchors[0].textContent).toContain("Rollout Sheet");
    expect(anchors[0].getAttribute("href")).toBe("https://docs.example.com/sheet/s1");
    expect(anchors[0].getAttribute("target")).toBe("_blank");
    expect(anchors[0].getAttribute("rel")).toBe("noopener noreferrer");
    expect(anchors[1].textContent).toContain("github.com/pull/42");
    expect(anchors[1].getAttribute("href")).toBe("https://github.com/org/repo/pull/42");
  });

  it("omits the links section when no valid links exist", () => {
    const item = {
      id: "i2",
      source: "lark",
      title: "Release sync",
      suggestion: {
        version: 1,
        kind: "reply",
        text: "Done.",
        links: [{ title: "Bad", url: "javascript:void(0)" }],
      },
    } as unknown as InboxItem;

    act(() => root.render(<SuggestionCard item={item} suggestion={item.suggestion!} />));
    expect(host.querySelector("[data-suggestion-links]")).toBeNull();
  });

  it("renders artifact links on to-do suggestions too", () => {
    const item = {
      id: "i3",
      source: "lark",
      title: "Release sync",
      suggestion: {
        version: 2,
        kind: "todo",
        text: "Review rollout sheet",
        links: [{ title: "Rollout Sheet", url: "https://docs.example.com/sheet/s1" }],
      },
    } as unknown as InboxItem;

    act(() => root.render(<SuggestionCard item={item} suggestion={item.suggestion!} />));
    const anchors = [...host.querySelectorAll<HTMLAnchorElement>("[data-suggestion-link]")];
    expect(anchors).toHaveLength(1);
    expect(anchors[0].getAttribute("href")).toBe("https://docs.example.com/sheet/s1");
  });
});
