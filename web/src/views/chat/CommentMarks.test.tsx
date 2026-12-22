// @vitest-environment jsdom
import { act, StrictMode, useRef, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { currentLanguage, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { anchorOf, jumpToComment } from "../../lib/comment-marks";
import { textQuote } from "../../lib/comments";
import { addQuote, getQuotes, removeQuote, setNote, setQuotes, storedQuotes } from "../../lib/drafts";
import { SELECTION_AUTOFOCUS_KEY } from "../../lib/labs";
import * as viewport from "../../lib/viewport";
import { LinkManager } from "../../lib/manager-choice";
import { revealMarkdownRange } from "../session/files/markdown-anchor";
import { ChatActionsContext, type ChatActions } from "./chat-actions";
import * as overlay from "./CommentBarOverlay";
import { CommentMarks } from "./CommentMarks";
import { landCommentPassage } from "./land-message";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeHighlight {
  ranges: AbstractRange[];
  constructor(...ranges: AbstractRange[]) {
    this.ranges = ranges;
  }
}

let highlightsMap: Map<string, FakeHighlight>;
let origCSSDesc: PropertyDescriptor | undefined;
let origHighlightDesc: PropertyDescriptor | undefined;
let origResizeObserverDesc: PropertyDescriptor | undefined;
let origGetClientRects: typeof Range.prototype.getClientRects;
let origScrollTo: typeof Element.prototype.scrollTo;
let resizeObserverCount = 0;

function restoreGlobalProp(name: string, desc: PropertyDescriptor | undefined) {
  if (desc) Object.defineProperty(globalThis, name, desc);
  else Reflect.deleteProperty(globalThis, name);
}

function makeActions(draftKey: string): ChatActions {
  return {
    draftKey,
    title: `Chat ${draftKey}`,
    canCompose: true,
    speaker: "Assistant",
    images: () => [],
  };
}

function makeAnchor(itemId: string, fullText: string, target: string, version?: string) {
  const host = document.createElement("div");
  host.setAttribute("data-items", itemId);
  if (version && version !== "original") host.dataset.replyTranslation = version;
  const p = document.createElement("p");
  p.textContent = fullText;
  host.append(p);
  const start = fullText.indexOf(target);
  if (start < 0) throw new Error(`missing target ${target}`);
  const range = document.createRange();
  range.setStart(p.firstChild!, start);
  range.setEnd(p.firstChild!, start + target.length);
  return anchorOf(range)!;
}

function ChatPane({
  draftKey,
  itemId,
  text,
  version,
  hidden,
  jump,
  visitMessage,
  lightMessage,
  actions,
  quoted,
}: {
  draftKey: string;
  itemId: string;
  text: string;
  version?: string;
  hidden?: boolean;
  jump?: (words: Range, topOffset: number) => void;
  visitMessage?: ComponentProps<typeof CommentMarks>["visitMessage"];
  lightMessage?: (message: HTMLElement) => void;
  actions?: Partial<ChatActions>;
  quoted?: boolean;
}) {
  const scroller = useRef<HTMLDivElement | null>(null);
  const visit: NonNullable<typeof visitMessage> = (anchor, flash) => {
    if (!anchor) return;
    const el = scroller.current!;
    const message = el.querySelector<HTMLElement>(`[data-items="${anchor.item}"]`);
    if (message) landCommentPassage(message, el, anchor, (row, offset) => {
      if (row instanceof Range) jump?.(row, offset);
    }, lightMessage ?? (() => {}), flash);
  };
  return (
    <ChatActionsContext.Provider value={{ ...makeActions(draftKey), ...actions }}>
      <div ref={scroller} style={{ position: "relative" }}>
        <div>
          {hidden ? <div data-segment-placeholder /> : <div data-items={itemId} data-reply-translation={version === "original" ? undefined : version}>
            {quoted ? <blockquote><p>{text}</p></blockquote> : <p>{text}</p>}
          </div>}
        </div>
        <CommentMarks scroller={scroller} jump={jump} visitMessage={visitMessage ?? visit} />
      </div>
    </ChatActionsContext.Provider>
  );
}

function highlightTexts(name: string): string[] {
  const h = highlightsMap.get(name);
  if (!h) return [];
  return h.ranges.map((r) => (r as Range).toString());
}

const usedKeys: string[] = [];
const mounted: { root: Root; host: HTMLDivElement }[] = [];

function mountPane(node: React.ReactNode): { root: Root; host: HTMLDivElement } {
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  act(() => {
    root.render(node);
  });
  const entry = { root, host };
  mounted.push(entry);
  return entry;
}

function unmountPane(entry: { root: Root; host: HTMLDivElement }) {
  act(() => {
    entry.root.unmount();
  });
  entry.host.remove();
  const idx = mounted.indexOf(entry);
  if (idx >= 0) mounted.splice(idx, 1);
}

function seedComment(draftKey: string, itemId: string, fullText: string, target: string): string {
  usedKeys.push(draftKey);
  const anchor = makeAnchor(itemId, fullText, target);
  let id = "";
  act(() => {
    id = addQuote(draftKey, textQuote(target, anchor), false);
  });
  return id;
}

beforeEach(() => {
  highlightsMap = new Map();
  resizeObserverCount = 0;

  origCSSDesc = Object.getOwnPropertyDescriptor(globalThis, "CSS");
  origHighlightDesc = Object.getOwnPropertyDescriptor(globalThis, "Highlight");
  origResizeObserverDesc = Object.getOwnPropertyDescriptor(globalThis, "ResizeObserver");
  origGetClientRects = Range.prototype.getClientRects;
  origScrollTo = Element.prototype.scrollTo;

  Object.defineProperty(globalThis, "CSS", {
    configurable: true,
    writable: true,
    value: { highlights: highlightsMap },
  });
  Object.defineProperty(globalThis, "Highlight", {
    configurable: true,
    writable: true,
    value: FakeHighlight,
  });

  Object.defineProperty(globalThis, "ResizeObserver", {
    configurable: true,
    writable: true,
    value: class FakeResizeObserver {
      constructor() {
        resizeObserverCount++;
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  });

  Range.prototype.getClientRects = function fakeRects() {
    const rect = { left: 10, top: 20, right: 60, bottom: 36, width: 50, height: 16, x: 10, y: 20, toJSON: () => ({}) } as DOMRect;
    return [rect] as unknown as DOMRectList;
  };
  Element.prototype.scrollTo = vi.fn();
});

afterEach(() => {
  while (mounted.length) {
    const entry = mounted.pop()!;
    act(() => {
      entry.root.unmount();
    });
    entry.host.remove();
  }
  while (usedKeys.length) {
    setQuotes(usedKeys.pop()!, []);
  }
  vi.useRealTimers();

  restoreGlobalProp("CSS", origCSSDesc);
  restoreGlobalProp("Highlight", origHighlightDesc);
  restoreGlobalProp("ResizeObserver", origResizeObserverDesc);
  Range.prototype.getClientRects = origGetClientRects;
  Element.prototype.scrollTo = origScrollTo;
  document.body.innerHTML = "";
});

describe("selected transcript text actions", () => {
  const draftKey = "selection-actions";
  const button = (label: string) => document.querySelector<HTMLButtonElement>(`[data-comment-bar] button[aria-label="${label}"]`);
  const translateButton = () => button(t("chat-comments.translate_selection"));

  beforeEach(async () => {
    await overlay.preloadCommentBar();
    setToken("mock-selection-credential");
  });

  afterEach(() => {
    setQuotes(draftKey, []);
    localStorage.removeItem(SELECTION_AUTOFOCUS_KEY);
    setToken("");
    document.getSelection()?.removeAllRanges();
    vi.unstubAllGlobals();
  });

  it.each([false, true])("starts loading on primary pointerdown inside the pane (saveData=%s)", (saveData) => {
    const { host } = mountPane(<ChatPane draftKey={draftKey} itemId="reply" text="Select me" />);
    vi.stubGlobal("navigator", { connection: { saveData } });
    const preload = vi.spyOn(overlay, "preloadCommentBar");
    try {
      const down = (target: Element, button: number) => target.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button }));
      down(document.body, 0);
      down(host.querySelector("p")!, 2);
      expect(preload).not.toHaveBeenCalled();
      down(host.querySelector("p")!, 0);
      expect(preload).toHaveBeenCalledTimes(saveData ? 0 : 1);
    } finally {
      preload.mockRestore();
    }
  });

  async function select(text: string, from = 0, to = text.length, actions?: Partial<ChatActions>, quoted = false) {
    const { host } = mountPane(<LinkManager.Provider value="review-manager"><ChatPane draftKey={draftKey} itemId="reply#0" text={text} actions={actions} quoted={quoted} /></LinkManager.Provider>);
    const scroller = host.firstElementChild!;
    scroller.getBoundingClientRect = () => new DOMRect(0, 0, 600, 500);
    const node = scroller.querySelector("p")!.firstChild!;
    const range = document.createRange();
    range.setStart(node, from);
    range.setEnd(node, to);
    await act(async () => {
      const selection = document.getSelection()!;
      selection.removeAllRanges();
      selection.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
      await new Promise(requestAnimationFrame);
    });
    return host;
  }

  it("reads no selection on a scroll or a resize while no bar, pin or menu is open (#37406)", async () => {
    const { host } = mountPane(<ChatPane draftKey={draftKey} itemId="reply" text="Some words to scroll past" />);
    const scroller = host.firstElementChild!;
    const read = vi.spyOn(document, "getSelection");
    try {
      await act(async () => {
        scroller.dispatchEvent(new Event("scroll"));
        window.dispatchEvent(new Event("resize"));
        await new Promise(requestAnimationFrame);
      });
      expect(read).not.toHaveBeenCalled();
      // a change of selection is still read
      await act(async () => {
        document.dispatchEvent(new Event("selectionchange"));
        await new Promise(requestAnimationFrame);
      });
      expect(read).toHaveBeenCalled();
    } finally {
      read.mockRestore();
    }
  });

  it.each([
    { gesture: "default", focus: false },
    { gesture: "mouse", focus: true },
    { gesture: "touch", focus: false },
    { gesture: "coarse", focus: false },
    { gesture: "right click", focus: false },
    { gesture: "cancel", focus: false },
    { gesture: "keyboard", focus: false },
  ])("only focuses on opted-in mouse release ($gesture)", async ({ gesture, focus }) => {
    if (gesture !== "default") localStorage.setItem(SELECTION_AUTOFOCUS_KEY, "1");
    const fine = vi.spyOn(viewport, "hasFinePointer").mockReturnValue(gesture !== "coarse");
    try {
      const { host } = mountPane(<ChatPane draftKey={draftKey} itemId="reply" text="Selected words" />);
      host.firstElementChild!.getBoundingClientRect = () => new DOMRect(0, 0, 600, 500);
      const p = host.querySelector("p")!;
      const pointer = (type: string) => p.dispatchEvent(new PointerEvent(type, {
        bubbles: true, pointerId: 1, pointerType: gesture === "touch" ? "touch" : "mouse", button: gesture === "right click" ? 2 : 0,
      }));
      await act(async () => {
        if (gesture !== "keyboard") pointer("pointerdown");
        document.getSelection()!.selectAllChildren(p);
        document.dispatchEvent(new Event("selectionchange"));
        await new Promise(requestAnimationFrame);
      });
      if (gesture === "mouse") expect(document.querySelector("[data-comment-bar]")).toBeNull();
      await act(async () => {
        if (gesture !== "keyboard") pointer(gesture === "cancel" ? "pointercancel" : "pointerup");
        document.dispatchEvent(new Event("selectionchange"));
        await new Promise(requestAnimationFrame);
      });
      const field = document.querySelector("[data-comment-bar] textarea");
      expect(field).not.toBeNull();
      expect(document.activeElement === field).toBe(focus);
      if (focus) {
        act(() => { field!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
        expect(document.querySelector("[data-comment-bar]")).toBeNull();
        expect(getQuotes(draftKey).list).toEqual([]);
      }
    } finally {
      fine.mockRestore();
    }
  });

  it.each([
    { mode: "native", action: "save" },
    { mode: "native", action: "cancel" },
    { mode: "fallback", action: "save" },
    { mode: "fallback", action: "cancel" },
  ])("highlights a blockquote while writing a comment ($mode, $action)", async ({ mode, action }) => {
    if (mode === "fallback") vi.stubGlobal("Highlight", undefined);
    const host = await select("Read this exact passage.", 5, 15, undefined, true);
    // The bar is open while the browser selection still lies on the words: the draft has its own highlight, not the flash.
    if (mode === "native") {
      expect(document.getSelection()!.toString()).toBe("this exact");
      expect(highlightTexts("persona-comment-draft")).toEqual(["this exact"]);
      expect(highlightsMap.has("persona-comment-flash")).toBe(false);
    }
    const field = document.querySelector<HTMLTextAreaElement>("[data-comment-bar] textarea")!;
    act(() => field.focus());
    await act(async () => {
      document.getSelection()!.removeAllRanges();
      document.dispatchEvent(new Event("selectionchange"));
      const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
      setValue.call(field, "Remember this");
      field.dispatchEvent(new Event("input", { bubbles: true }));
      await new Promise(requestAnimationFrame);
    });

    const draftRect = () => host.querySelector("[data-comment-draft] [data-comment-rect]");
    expect(document.activeElement).toBe(field);
    expect(document.getSelection()!.isCollapsed).toBe(true);
    expect(host.querySelector("[data-comment-pin]")).toBeNull();
    if (mode === "native") {
      expect(highlightTexts("persona-comment-draft")).toEqual(["this exact"]);
      expect(highlightsMap.has("persona-comment-flash")).toBe(false);
    } else expect(draftRect()?.getAttribute("style")).toContain("border-bottom");

    await act(async () => {
      if (action === "save") button(t("chat-comments.save"))!.click();
      else field.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(document.querySelector("[data-comment-bar]")).toBeNull();
    expect(highlightTexts("persona-comment-draft")).toEqual([]);
    expect(highlightTexts("persona-comment-flash")).toEqual([]);
    expect(draftRect()).toBeNull();
    if (action === "save") {
      expect(getQuotes(draftKey).list[0]).toMatchObject({ text: "this exact", comment: { body: "Remember this" } });
      expect(host.querySelector('[data-comment-pin="1"]')).not.toBeNull();
      if (mode === "native") expect(highlightTexts("persona-comment")).toEqual(["this exact"]);
      else expect(host.querySelector("[data-comment-mark] [data-comment-rect]")).not.toBeNull();
    } else {
      expect(getQuotes(draftKey).list).toEqual([]);
      expect(host.querySelector("[data-comment-marks]")).toBeNull();
    }
  });

  it.each([1280, 390])("opens a side question from the main selection row at %ipx", async (width) => {
    vi.stubGlobal("innerWidth", width);
    const sideQuestion = vi.fn();
    await select("Read this exact passage.", 5, 15, { source: { mid: "box", sid: "chat" }, sideQuestion });
    const bar = document.querySelector("[data-comment-bar]")!;
    expect(bar.getAttribute("data-dock-mode")).toBe(width === 390 ? "mobile" : null);
    expect([...bar.querySelectorAll("button")].map((action) => action.getAttribute("aria-label") ?? action.textContent)).not.toContain(t("chat-messageactions.quote"));
    expect(bar.children).toHaveLength(1);
    const side = button(t("side-question.action"));
    const row = side?.closest("[data-selection-toolbar-actions]");
    expect(row).toBeTruthy();
    expect(button(t("chat-comments.copy_selection"))?.closest("[data-selection-toolbar-actions]")).toBe(row);
    await act(async () => side!.click());
    expect(sideQuestion).toHaveBeenCalledWith(expect.objectContaining({ text: "this exact", source: { label: `Chat ${draftKey}`, url: "/s/box/chat?at=reply%230" } }));
    expect(getQuotes(draftKey).list).toEqual([]);
    expect(document.querySelector("[data-comment-bar]")).toBeNull();
  });

  it("saves an empty note as a numbered quote that jumps back to the selected words", async () => {
    const host = await select("Read this exact passage.", 5, 15);
    await act(async () => button(t("chat-comments.save"))!.click());
    const [quote] = getQuotes(draftKey).list;
    expect(quote).toMatchObject({ text: "this exact", comment: { body: "", anchor: { item: "reply#0" } } });
    expect(host.querySelector('[data-comment-pin="1"]')).not.toBeNull();
    act(() => { expect(jumpToComment(quote!.id!)).toBe(true); });
    expect(highlightTexts("persona-comment-flash")).toEqual(["this exact"]);
  });

  it("clears a selection lying on the words a jump flashes and keeps one elsewhere", async () => {
    const host = await select("Read this exact passage.", 5, 15);
    await act(async () => button(t("chat-comments.save"))!.click());
    const [quote] = getQuotes(draftKey).list;
    const node = host.querySelector("p")!.firstChild!;
    const pick = (from: number, to: number) => {
      const range = document.createRange();
      range.setStart(node, from);
      range.setEnd(node, to);
      document.getSelection()!.removeAllRanges();
      document.getSelection()!.addRange(range);
    };
    pick(16, 23);
    act(() => { expect(jumpToComment(quote!.id!)).toBe(true); });
    expect(document.getSelection()!.toString()).toBe("passage");
    pick(10, 23);
    act(() => { expect(jumpToComment(quote!.id!)).toBe(true); });
    expect(document.getSelection()!.isCollapsed).toBe(true);
    expect(highlightTexts("persona-comment-flash")).toEqual(["this exact"]);
  });

  it("handles desktop quote keys while leaving ordinary browser keys untouched", async () => {
    await select("Quote just these words.", 6, 16);
    const browserKey = new KeyboardEvent("keydown", { key: "l", ctrlKey: true, bubbles: true, cancelable: true });
    await act(async () => window.dispatchEvent(browserKey));
    expect(browserKey.defaultPrevented).toBe(false);
    expect(getQuotes(draftKey).list).toEqual([]);
    Object.defineProperty(window, "personaDesktop", { configurable: true, value: {} });
    try {
      // Re-render the selection owner so its desktop-only listener is installed.
      await select("Quote just these words.", 6, 16);
      const key = new KeyboardEvent("keydown", { key: "l", ctrlKey: true, bubbles: true, cancelable: true });
      await act(async () => window.dispatchEvent(key));
      expect(key.defaultPrevented).toBe(true);
      expect(getQuotes(draftKey).list[0]?.text).toBe("just these");
    } finally { Reflect.deleteProperty(window, "personaDesktop"); }
  });

  it("keeps browser selection keys available without running the app grouping shortcut", async () => {
    const appShortcut = vi.fn((event: KeyboardEvent) => { if (event.ctrlKey && event.key === "e") event.preventDefault(); });
    window.addEventListener("keydown", appShortcut);
    try {
      const sideQuestion = vi.fn();
      await select("Ask about these words.", 10, 21, { sideQuestion });
      const key = new KeyboardEvent("keydown", { key: "e", ctrlKey: true, bubbles: true, cancelable: true });
      await act(async () => document.body.dispatchEvent(key));
      expect(key.defaultPrevented).toBe(false);
      expect(appShortcut).not.toHaveBeenCalled();
      expect(sideQuestion).not.toHaveBeenCalled();
    } finally { window.removeEventListener("keydown", appShortcut); }
  });

  it.each(["l", "e"])("uses Command+%s for a Mac desktop selection", async (letter) => {
    const previous = Object.getOwnPropertyDescriptor(navigator, "platform");
    Object.defineProperty(navigator, "platform", { configurable: true, value: "MacIntel" });
    Object.defineProperty(window, "personaDesktop", { configurable: true, value: {} });
    try {
      const sideQuestion = vi.fn();
      await select("Ask about these words.", 10, 21, { sideQuestion });
      const key = new KeyboardEvent("keydown", { key: letter, metaKey: true, bubbles: true, cancelable: true });
      await act(async () => document.body.dispatchEvent(key));
      expect(key.defaultPrevented).toBe(true);
      if (letter === "e") expect(sideQuestion).toHaveBeenCalledWith(expect.objectContaining({ text: "these words" }));
      else expect(getQuotes(draftKey).list[0]?.text).toBe("these words");
    } finally {
      Reflect.deleteProperty(window, "personaDesktop");
      if (previous) Object.defineProperty(navigator, "platform", previous); else Reflect.deleteProperty(navigator, "platform");
    }
  });

  it("gives a desktop selection priority over the app's existing Ctrl+E handler", async () => {
    const appShortcut = vi.fn((event: KeyboardEvent) => { if (event.ctrlKey && event.key === "e") event.preventDefault(); });
    window.addEventListener("keydown", appShortcut);
    Object.defineProperty(window, "personaDesktop", { configurable: true, value: {} });
    try {
      const sideQuestion = vi.fn();
      await select("Ask about these words.", 10, 21, { sideQuestion });
      const key = new KeyboardEvent("keydown", { key: "e", ctrlKey: true, bubbles: true, cancelable: true });
      await act(async () => document.body.dispatchEvent(key));
      expect(key.defaultPrevented).toBe(true);
      expect(sideQuestion).toHaveBeenCalledWith(expect.objectContaining({ text: "these words" }));
      expect(appShortcut).not.toHaveBeenCalled();
    } finally { window.removeEventListener("keydown", appShortcut); Reflect.deleteProperty(window, "personaDesktop"); }
  });

  it("sends only the picked words to the chat manager in the UI language and keeps the transcript intact", async () => {
    const fetcher = vi.fn(async (path: string, _init?: RequestInit) => new Response(JSON.stringify(
      path.endsWith("/purposes/translate") ? { purpose: { effective: { provider: "sample" } } } : { text: "Localized excerpt" },
    )));
    vi.stubGlobal("fetch", fetcher);
    const original = "Read this exact sentence before clicking save.";
    const host = await select(original, 5, 24);
    expect(button(t("chat-comments.copy_selection"))).not.toBeNull();
    await vi.waitFor(() => expect(translateButton()).not.toBeNull());
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(fetcher.mock.calls.some(([path]) => path.endsWith("/translate/message"))).toBe(false);
    await act(async () => translateButton()!.click());
    await vi.waitFor(() => expect(document.querySelector("[data-comment-translation]")?.textContent).toContain("Localized excerpt"));
    const requests = fetcher.mock.calls.filter(([path]) => path.endsWith("/translate/message"));
    expect(requests).toHaveLength(1);
    const init = requests[0][1];
    expect(init?.method).toBe("POST");
    expect(new Headers(init?.headers).get("X-Persona-Manager")).toBe("review-manager");
    expect(JSON.parse(init?.body as string)).toEqual({ text: original.slice(5, 24), target: currentLanguage() });
    expect(host.textContent).toBe(original);
    expect(getQuotes(draftKey).list).toHaveLength(0);
  });

  it("offers copying when the translate model has no provider", async () => {
    const fetcher = vi.fn(async () => new Response(JSON.stringify({ purpose: { effective: {} } })));
    vi.stubGlobal("fetch", fetcher);
    await select("Can still copy the selected words.");
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(button(t("chat-comments.copy_selection"))).not.toBeNull();
    expect(translateButton()).toBeNull();
  });

  it("captures a normalized SelectionSnapshot and invokes chat.shareSelection from the floating selection bar (#26108)", async () => {
    const shareSelection = vi.fn();
    const sentence = "Always use exponential backoff for retries.";
    await select(sentence, 11, 30, { shareSelection, speaker: "Persona" });
    const shareBtn = button(t("chat-comments.share_image"));
    expect(shareBtn).not.toBeNull();

    await act(async () => {
      shareBtn!.click();
      await vi.dynamicImportSettled();
    });

    await vi.waitFor(() => expect(shareSelection).toHaveBeenCalledTimes(1));
    expect(document.querySelector("[data-comment-bar]")).toBeNull();
    const call = shareSelection.mock.calls[0]![0];
    expect(call.role).toBe("assistant");
    expect(call.itemId).toBe("reply#0");
    expect(call.speaker).toBe("Persona");
    expect(call.snapshot.plainText).toBe("exponential backoff");
    expect(call.snapshot.hasPartialEdges).toBe(true);
    expect(call.snapshot.html).toContain("share-ellipsis");
    expect(call.snapshot.expandedHtml).toContain(sentence);
  });

  it.each([[32_000, true], [32_001, false]])("honors the rune limit for %i non-BMP characters", async (size, allowed) => {
    const fetcher = vi.fn(async () => new Response(JSON.stringify({ purpose: { effective: { provider: "sample" } } })));
    vi.stubGlobal("fetch", fetcher);
    await select(String.fromCodePoint(0x1f680).repeat(size));
    expect(button(t("chat-comments.copy_selection"))).not.toBeNull();
    if (allowed) await vi.waitFor(() => expect(translateButton()).not.toBeNull());
    else {
      expect(translateButton()).toBeNull();
      expect(fetcher).not.toHaveBeenCalled();
    }
  });
});

describe("CommentMarks multi-instance CSS.highlights coordination", () => {
  it("preserves main chat draft highlights when an empty side chat opens and closes", () => {
    const mainKey = "test-main-open-close";
    const sideKey = "test-side-empty";

    mountPane(<ChatPane draftKey={mainKey} itemId="m-main" text="Use the cache first." />);
    seedComment(mainKey, "m-main", "Use the cache first.", "cache");
    expect(highlightTexts("persona-comment")).toEqual(["cache"]);

    // Opening a SidePanel chat with no draft comments must not wipe main chat highlights.
    const side = mountPane(<ChatPane draftKey={sideKey} itemId="m-side" text="Side chat output." />);
    expect(highlightTexts("persona-comment")).toEqual(["cache"]);

    // Closing the SidePanel chat must also leave main chat highlights intact.
    unmountPane(side);
    expect(highlightTexts("persona-comment")).toEqual(["cache"]);
  });

  it("merges simultaneous highlights across two chats, isolates flash, and cleans up only the closed chat", () => {
    vi.useFakeTimers();
    const mainKey = "test-main-both";
    const sideKey = "test-side-both";

    const main = mountPane(<ChatPane draftKey={mainKey} itemId="m1" text="Check alpha behavior." />);
    const side = mountPane(<ChatPane draftKey={sideKey} itemId="s1" text="Check beta behavior." />);
    const mainId = seedComment(mainKey, "m1", "Check alpha behavior.", "alpha");
    seedComment(sideKey, "s1", "Check beta behavior.", "beta");

    expect(highlightTexts("persona-comment")).toEqual(["alpha", "beta"]);
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);

    // Jumping to main's comment flashes only alpha while keeping beta in the base highlight.
    act(() => {
      expect(jumpToComment(mainId)).toBe(true);
    });
    expect(highlightTexts("persona-comment-flash")).toEqual(["alpha"]);
    expect(highlightTexts("persona-comment")).toEqual(["beta"]);

    // Unmounting side removes only beta; alpha remains flashed and then returns to base.
    unmountPane(side);
    expect(highlightTexts("persona-comment-flash")).toEqual(["alpha"]);
    expect(highlightsMap.has("persona-comment")).toBe(false);

    act(() => {
      vi.advanceTimersByTime(1400);
    });
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);
    expect(highlightTexts("persona-comment")).toEqual(["alpha"]);

    // Unmounting the last chat deletes the global highlight entries completely.
    unmountPane(main);
    expect(highlightsMap.has("persona-comment")).toBe(false);
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);
  });

  it("clearing draft comments in one chat leaves another chat's highlights untouched", () => {
    const mainKey = "test-main-clear";
    const sideKey = "test-side-clear";

    mountPane(<ChatPane draftKey={mainKey} itemId="m1" text="Keep primary token." />);
    mountPane(<ChatPane draftKey={sideKey} itemId="s1" text="Clear secondary token." />);
    seedComment(mainKey, "m1", "Keep primary token.", "primary");
    seedComment(sideKey, "s1", "Clear secondary token.", "secondary");
    expect(highlightTexts("persona-comment")).toEqual(["primary", "secondary"]);

    act(() => {
      setQuotes(sideKey, []);
    });
    expect(highlightTexts("persona-comment")).toEqual(["primary"]);
  });

  it("resets the flash timer on repeated jumps and does not recreate ResizeObserver while flashing", () => {
    vi.useFakeTimers();
    const mainKey = "test-flash-timer";

    mountPane(<ChatPane draftKey={mainKey} itemId="m1" text="Pulse repeated target." />);
    const id = seedComment(mainKey, "m1", "Pulse repeated target.", "repeated");
    const observersAfterMount = resizeObserverCount;
    expect(observersAfterMount).toBe(1);

    act(() => {
      expect(jumpToComment(id)).toBe(true);
    });
    expect(highlightTexts("persona-comment-flash")).toEqual(["repeated"]);
    expect(resizeObserverCount).toBe(observersAfterMount);

    // Jumping again at 1000ms must cancel the first 1400ms timeout so flash stays active at 1500ms.
    act(() => {
      vi.advanceTimersByTime(1000);
      expect(jumpToComment(id)).toBe(true);
    });
    act(() => {
      vi.advanceTimersByTime(500);
    });
    expect(highlightTexts("persona-comment-flash")).toEqual(["repeated"]);

    // Full 1400ms after the second jump clears the flash without recreating observers.
    act(() => {
      vi.advanceTimersByTime(900);
    });
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);
    expect(highlightTexts("persona-comment")).toEqual(["repeated"]);
    expect(resizeObserverCount).toBe(observersAfterMount);
  });

  it("highlights pre-existing persisted draft comments on initial mount inside the scroller", () => {
    const key = "test-persisted-on-mount";
    seedComment(key, "m1", "Persisted draft highlight.", "Persisted");

    const entry = mountPane(<ChatPane draftKey={key} itemId="m1" text="Persisted draft highlight." />);
    expect(highlightTexts("persona-comment")).toEqual(["Persisted"]);
    expect(resizeObserverCount).toBe(1);

    unmountPane(entry);
    expect(highlightsMap.has("persona-comment")).toBe(false);
  });

  it.each([
    ["original", "zh-Hans", "Full report is ready.", "完整报告已就绪。", "report"],
    ["zh-Hans", "original", "完整报告已就绪。", "Full report is ready.", "报告"],
  ])("keeps the %s quote when %s is shown and lands on the whole reply", (version, next, source, shown, quote) => {
    const key = `test-comment-version-${version}`;
    usedKeys.push(key);
    const jump = vi.fn();
    const lightMessage = vi.fn();
    const pane = (text: string, version: string) => <ChatPane draftKey={key} itemId="m1" text={text} version={version} jump={jump} lightMessage={lightMessage} />;
    const entry = mountPane(pane(source, version));
    let id!: string;
    act(() => { id = addQuote(key, textQuote(quote, makeAnchor("m1", source, quote, version)), false); });
    expect(storedQuotes(key)[0]).toMatchObject({ text: quote, comment: { anchor: { item: "m1", version } } });

    act(() => entry.root.render(pane(shown, next)));
    act(() => { expect(jumpToComment(id)).toBe(true); });
    expect(lightMessage).toHaveBeenCalledWith(entry.host.querySelector('[data-items="m1"]'));
    expect(jump).not.toHaveBeenCalled();
    expect(storedQuotes(key)[0].text).toBe(quote);

    act(() => entry.root.render(pane(source, version)));
    act(() => { expect(jumpToComment(id)).toBe(true); });
    expect(jump.mock.calls[0][0].toString()).toBe(quote);
    expect(highlightTexts("persona-comment-flash")).toEqual([quote]);
  });

  it("does not measure its marks again while a note is written, a key at a time (#36790)", () => {
    const key = "test-note-typing";
    const id = seedComment(key, "m1", "Persisted draft highlight.", "Persisted");
    const entry = mountPane(<ChatPane draftKey={key} itemId="m1" text="Persisted draft highlight." />);
    expect(highlightTexts("persona-comment")).toEqual(["Persisted"]);
    const measured = vi.spyOn(Range.prototype, "getClientRects");
    for (const body of ["a", "ab", "abc"]) act(() => setNote(key, id, body));
    expect(storedQuotes(key)[0].comment?.body).toBe("abc");
    expect(measured).not.toHaveBeenCalled();
    expect(highlightTexts("persona-comment")).toEqual(["Persisted"]);
    measured.mockRestore();
    unmountPane(entry);
  });

  it("requests an unmounted reply by id before looking up and flashing its passage", () => {
    const key = "test-deferred-comment";
    const text = "Bring back the earlier words.";
    const id = seedComment(key, "m1", text, "earlier words");
    const jump = vi.fn();
    const visit = vi.fn<NonNullable<ComponentProps<typeof CommentMarks>["visitMessage"]>>();
    const pane = (hidden?: boolean) => <ChatPane draftKey={key} itemId="m1" text={text} hidden={hidden} jump={jump} visitMessage={visit} />;
    const entry = mountPane(pane(true));
    expect(entry.host.querySelector("[data-items]")).toBeNull();
    act(() => { expect(jumpToComment(id)).toBe(true); });
    expect(jump).not.toHaveBeenCalled();
    expect(visit).toHaveBeenCalledWith(expect.objectContaining({ item: "m1" }), expect.any(Function), expect.any(Function), "earlier words");

    act(() => entry.root.render(pane()));
    const [anchor, flash] = visit.mock.calls[0];
    act(() => landCommentPassage(entry.host.querySelector<HTMLElement>("[data-items]")!, entry.host.firstElementChild as HTMLElement, anchor!, jump, vi.fn(), flash));
    expect(jump.mock.calls[0][0].toString()).toBe("earlier words");
    expect(highlightTexts("persona-comment-flash")).toEqual(["earlier words"]);
  });

  it("clears flash after FLASH_MS even when the jump callback identity changes mid-flash", () => {
    vi.useFakeTimers();
    const key = "test-jump-prop-change";
    const firstJump = vi.fn();
    const secondJump = vi.fn();
    const entry = mountPane(<ChatPane draftKey={key} itemId="m1" text="Watch flash clear." jump={firstJump} />);
    const id = seedComment(key, "m1", "Watch flash clear.", "flash");

    act(() => {
      expect(jumpToComment(id)).toBe(true);
    });
    expect(firstJump).toHaveBeenCalledTimes(1);
    expect(highlightTexts("persona-comment-flash")).toEqual(["flash"]);

    // Re-rendering with a new jump function mid-flash must not cancel the clear timer.
    act(() => {
      entry.root.render(<ChatPane draftKey={key} itemId="m1" text="Watch flash clear." jump={secondJump} />);
    });
    act(() => {
      vi.advanceTimersByTime(1400);
    });
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);
    expect(highlightTexts("persona-comment")).toEqual(["flash"]);

    // Subsequent jumps use the latest jump callback.
    act(() => {
      expect(jumpToComment(id)).toBe(true);
    });
    expect(secondJump).toHaveBeenCalledTimes(1);
  });

  it("keeps chat and file flashes visible together and clears each independently", () => {
    vi.useFakeTimers();
    const key = "test-file-and-chat-flash";
    const text = "Highlight the chat passage.";
    mountPane(<ChatPane draftKey={key} itemId="m1" text={text} />);
    seedComment(key, "m1", text, "Highlight");
    const id = seedComment(key, "m1", text, "chat passage");
    const flash = "persona-comment-flash";
    const file = document.createElement("div");
    file.textContent = "file passage";
    const range = document.createRange();
    range.selectNodeContents(file);

    act(() => { expect(jumpToComment(id)).toBe(true); });
    const closeFile = revealMarkdownRange(file, range);
    try {
      expect(highlightTexts(flash).sort()).toEqual(["chat passage", "file passage"]);
      expect(highlightTexts("persona-comment")).toEqual(["Highlight"]);
    } finally {
      closeFile();
    }
    expect(highlightTexts(flash)).toEqual(["chat passage"]);

    const closeAgain = revealMarkdownRange(file, range);
    try {
      act(() => { vi.advanceTimersByTime(1400); });
      expect(highlightTexts(flash)).toEqual(["file passage"]);
      act(() => { vi.advanceTimersByTime(1100); });
      expect(highlightsMap.has(flash)).toBe(false);
      expect(highlightTexts("persona-comment").sort()).toEqual(["Highlight", "chat passage"]);
    } finally {
      closeAgain();
    }
  });

  it("removes persona-comment-flash immediately when the flashed comment is deleted while another stays", () => {
    vi.useFakeTimers();
    const key = "test-delete-flashed";
    mountPane(<ChatPane draftKey={key} itemId="m1" text="Keep first and drop second." />);
    seedComment(key, "m1", "Keep first and drop second.", "first");
    const secondId = seedComment(key, "m1", "Keep first and drop second.", "second");

    act(() => {
      expect(jumpToComment(secondId)).toBe(true);
    });
    expect(highlightTexts("persona-comment-flash")).toEqual(["second"]);
    expect(highlightTexts("persona-comment")).toEqual(["first"]);

    act(() => {
      removeQuote(key, secondId);
    });
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);
    expect(highlightTexts("persona-comment")).toEqual(["first"]);
  });

  it("falls back to overlay rect spans when CSS.highlights is unavailable", () => {
    Reflect.deleteProperty(globalThis, "CSS");
    Reflect.deleteProperty(globalThis, "Highlight");
    const key = "test-fallback-overlay";
    seedComment(key, "m1", "Fallback overlay words.", "overlay");

    const entry = mountPane(<ChatPane draftKey={key} itemId="m1" text="Fallback overlay words." />);
    const mark = entry.host.querySelector('[data-comment-mark="1"]');
    expect(mark).not.toBeNull();
    expect(mark!.querySelector("[data-comment-rect]")).not.toBeNull();
  });

  it("survives React StrictMode double-mount and cleans up on unmount", () => {
    const key = "test-strict-mode";
    seedComment(key, "m1", "Strict mode highlight.", "highlight");

    const entry = mountPane(
      <StrictMode>
        <ChatPane draftKey={key} itemId="m1" text="Strict mode highlight." />
      </StrictMode>,
    );
    expect(highlightTexts("persona-comment")).toEqual(["highlight"]);

    unmountPane(entry);
    expect(highlightsMap.has("persona-comment")).toBe(false);
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);
  });

  it("tracks scroller bounds only while a comment bar is open and pane-docks an off-screen pin edit", async () => {
    await overlay.preloadCommentBar();
    Object.defineProperty(window, "innerWidth", { value: 1280, configurable: true });
    Object.defineProperty(window, "innerHeight", { value: 800, configurable: true });
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches: query === "(any-pointer: fine)",
      media: query,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }));
    const origRaf = window.requestAnimationFrame;
    window.requestAnimationFrame = (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    };

    try {
      const key = "test-pane-dock-bounds";
      const entry = mountPane(<ChatPane draftKey={key} itemId="m1" text="Scroll away pin target." />);
      const scroller = entry.host.firstElementChild as HTMLDivElement;
      scroller.getBoundingClientRect = () => new DOMRect(260, 48, 1020, 612);
      seedComment(key, "m1", "Scroll away pin target.", "target");
      expect(resizeObserverCount).toBe(1);

      const pin = entry.host.querySelector<HTMLButtonElement>('[data-comment-pin="1"]')!;
      let pinTop = 180;
      pin.getBoundingClientRect = () => new DOMRect(360, pinTop, 16, 16);

      act(() => pin.click());
      const bar = () => document.querySelector<HTMLElement>("[data-comment-bar]")!;
      expect(bar().dataset.docked).toBeUndefined();
      expect(parseInt(bar().style.left, 10)).toBeGreaterThanOrEqual(268);

      act(() => {
        pinTop = -40;
        scroller.dispatchEvent(new Event("scroll"));
      });
      expect(bar().dataset.docked).toBe("true");
      expect(bar().dataset.dockMode).toBe("pane");
      expect(parseInt(bar().style.left, 10)).toBeGreaterThanOrEqual(260);
      expect(bar().style.bottom).toBe("148px");
      expect(bar().querySelector("[data-comment-jump]")).not.toBeNull();
    } finally {
      window.requestAnimationFrame = origRaf;
    }
  });
  it("hands the focus to the composer, caret at the end, once a comment is saved with a pointer", async () => {
    await overlay.preloadCommentBar();
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches: query === "(any-pointer: fine)",
      media: query,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }));
    const origRaf = window.requestAnimationFrame;
    window.requestAnimationFrame = (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    };
    const dock = document.createElement("div");
    dock.setAttribute("data-chat-dock", "");
    const composer = document.createElement("textarea");
    composer.setAttribute("data-composer-input", "");
    composer.value = "Words typed before the comment";
    composer.getClientRects = () => [new DOMRect(0, 700, 600, 40)] as unknown as DOMRectList;
    dock.append(composer);
    document.body.append(dock);
    try {
      const key = "test-save-focuses-composer";
      const entry = mountPane(<ChatPane draftKey={key} itemId="m1" text="A passage to comment on." />);
      seedComment(key, "m1", "A passage to comment on.", "passage");
      act(() => entry.host.querySelector<HTMLButtonElement>('[data-comment-pin="1"]')!.click());
      const save = document.querySelector<HTMLButtonElement>("[data-comment-bar] [data-comment-save]")!;
      expect(document.activeElement).not.toBe(composer);
      act(() => save.click());
      expect(document.querySelector("[data-comment-bar]")).toBeNull();
      expect(document.activeElement).toBe(composer);
      expect(composer.selectionStart).toBe(composer.value.length);
    } finally {
      window.requestAnimationFrame = origRaf;
      dock.remove();
    }
  });

  it("keeps secondary pane Back-to-quote local without hijacking a mounted primary transcript", async () => {
    await overlay.preloadCommentBar();
    Object.defineProperty(window, "innerWidth", { value: 1280, configurable: true });
    Object.defineProperty(window, "innerHeight", { value: 800, configurable: true });
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches: query === "(any-pointer: fine)",
      media: query,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }));
    const origRaf = window.requestAnimationFrame;
    window.requestAnimationFrame = (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    };

    try {
      const key = "test-secondary-pane-jump";
      const primaryVisit = vi.fn();
      mountPane(<ChatPane draftKey={key} itemId="m1" text="Shared passage across panes." visitMessage={primaryVisit} />);

      function SecondaryPane() {
        const scroller = useRef<HTMLDivElement | null>(null);
        return (
          <ChatActionsContext.Provider value={makeActions(key)}>
            <div ref={scroller} style={{ position: "relative" }}>
              <div>
                <div data-items="m1"><p>Shared passage across panes.</p></div>
              </div>
              <CommentMarks scroller={scroller} />
            </div>
          </ChatActionsContext.Provider>
        );
      }

      const secondary = mountPane(<SecondaryPane />);
      const scroller = secondary.host.firstElementChild as HTMLDivElement;
      scroller.getBoundingClientRect = () => new DOMRect(720, 48, 520, 612);
      seedComment(key, "m1", "Shared passage across panes.", "across panes");

      const pin = secondary.host.querySelector<HTMLButtonElement>('[data-comment-pin="1"]')!;
      const scrollIntoView = vi.fn();
      pin.scrollIntoView = scrollIntoView;
      let pinTop = 180;
      pin.getBoundingClientRect = () => new DOMRect(860, pinTop, 16, 16);

      act(() => pin.click());
      act(() => {
        pinTop = -40;
        scroller.dispatchEvent(new Event("scroll"));
      });
      const jumpBtn = document.querySelector<HTMLButtonElement>("[data-comment-bar] [data-comment-jump]")!;
      expect(jumpBtn).not.toBeNull();
      act(() => jumpBtn.click());
      expect(primaryVisit).not.toHaveBeenCalled();
      expect(scrollIntoView).toHaveBeenCalledTimes(1);
    } finally {
      window.requestAnimationFrame = origRaf;
    }
  });

  it("closes an active pin editor and ignores pin clicks when canCompose is false", async () => {
    await overlay.preloadCommentBar();
    const key = "test-readonly-pin-guard";
    const entry = mountPane(<ChatPane draftKey={key} itemId="m1" text="Read-only guard words." />);
    seedComment(key, "m1", "Read-only guard words.", "guard words");

    const pin = entry.host.querySelector<HTMLButtonElement>('[data-comment-pin="1"]')!;
    act(() => pin.click());
    expect(document.querySelector("[data-comment-bar]")).not.toBeNull();

    act(() => {
      entry.root.render(<ChatPane draftKey={key} itemId="m1" text="Read-only guard words." actions={{ canCompose: false }} />);
    });
    expect(document.querySelector("[data-comment-bar]")).toBeNull();

    act(() => {
      entry.host.querySelector<HTMLButtonElement>('[data-comment-pin="1"]')!.click();
    });
    expect(document.querySelector("[data-comment-bar]")).toBeNull();
  });
});
