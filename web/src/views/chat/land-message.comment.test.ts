// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";
import { landComment, landSearchHit } from "./land-message";
import type { Transcript } from "./useTranscript";

const mocks = vi.hoisted(() => ({ fullItem: vi.fn(), loadFold: vi.fn(), toast: vi.fn() }));
vi.mock("../../lib/api", async (original) => ({ ...await original<typeof import("../../lib/api")>(), fullItem: mocks.fullItem }));
vi.mock("./useFoldSearch", async (original) => ({ ...await original<typeof import("./useFoldSearch")>(), loadFold: mocks.loadFold }));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast: mocks.toast }));

const reply = (id: string, seq: number, text: string) => ({ id, seq, text, kind: "text", role: "assistant" }) as Item;
const folded = { id: "fold#0", seq: 10, kind: "fold", fold: { through_seq: 20 } } as Item;
const old = reply("reply#0", 15, "旧回复里的**可定位文字**。");
const anchor = { item: old.id, start: 0, end: 5, exact: "可定位文字" };

function harness(initial: Item[], hasMore = false) {
  const scroller = document.createElement("div");
  const row = document.createElement("div");
  row.dataset.items = old.id;
  row.dataset.answer = "true";
  row.textContent = "旧回复里的可定位文字。";
  const transcript = {
    items: initial,
    hasMore,
    firstRead: true,
    loading: false,
    loadingEarlier: false,
    expandFold: vi.fn(async () => { transcript.items = [old]; scroller.append(row); }),
  };
  const loadEarlier = vi.fn(async () => { transcript.items = [folded, ...initial]; transcript.hasMore = false; });
  const options = {
    target: anchor.item, mid: "demo", sid: "chat", fromLink: true, current: () => true, loadEarlier,
    view: { scope: "demo/chat:", transcript: () => transcript as unknown as Transcript, lineFor: () => undefined, beginSeek: () => scroller, land: vi.fn() },
  };
  return { options, transcript, loadEarlier, row, scroller, land: vi.fn(), light: vi.fn(), flash: vi.fn() };
}

beforeEach(() => {
  vi.resetAllMocks();
  vi.stubGlobal("CSS", { escape: (id: string) => id });
  vi.stubGlobal("Highlight", class {});
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("comment jumps through transcript history", () => {
  it("opens a fold found after paging and highlights the whole reply if the displayed words changed", async () => {
    mocks.fullItem.mockResolvedValue(old);
    const h = harness([reply("latest#0", 100, "Newer reply")], true);
    h.row.textContent = "已修改的回复。";
    await landComment(h.options, anchor, anchor.exact, h.land, h.light, h.flash);
    await vi.waitFor(() => expect(h.light).toHaveBeenCalledWith(h.row));
    expect(h.loadEarlier).toHaveBeenCalledOnce();
    expect(h.transcript.expandFold).toHaveBeenCalledWith(folded);
    expect(h.land).toHaveBeenCalledWith(h.row, expect.any(Number));
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("recovers a draft without an item ID by scanning older compacted Markdown", async () => {
    mocks.loadFold.mockResolvedValue([old]);
    const h = harness([reply("latest#0", 100, "Newer reply")], true);
    h.row.textContent = "已修改的回复。";
    await landComment(h.options, undefined, anchor.exact, h.land, h.light, h.flash);
    expect(h.loadEarlier).toHaveBeenCalledOnce();
    expect(mocks.loadFold).toHaveBeenCalledWith("demo", "chat", folded);
    expect(h.transcript.expandFold).toHaveBeenCalledWith(folded);
    expect(h.light).toHaveBeenCalledWith(h.row);
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("waits for the first read even when a cached page has already drawn", async () => {
    const h = harness([reply("cached#0", 40, "Cached reply")]);
    h.transcript.firstRead = false;
    const jump = landComment(h.options, undefined, anchor.exact, h.land, h.light, h.flash);
    await Promise.resolve();
    expect(mocks.toast).not.toHaveBeenCalled();
    h.transcript.items = [old];
    h.transcript.firstRead = true;
    h.row.textContent = "旧回复里另有一些文字。";
    h.scroller.append(h.row);
    await jump;
    await vi.waitFor(() => expect(h.light).toHaveBeenCalledWith(h.row));
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("does not jump to the wrong reply when the old quote matches multiple messages", async () => {
    const h = harness([old, reply("different#0", 50, old.text!)]);
    await landComment(h.options, undefined, anchor.exact, h.land, h.light, h.flash);
    expect(h.land).not.toHaveBeenCalled();
    expect(h.light).not.toHaveBeenCalled();
  });

  it("routes detached search hits to openDetached instead of falling back to a nearby timeline row (R17)", async () => {
    const detachedItem = reply("detached#0", 25, "Detached patrol output");
    const h = harness([detachedItem]);
    const opened: string[] = [];
    const endSeek = vi.fn();
    await landSearchHit(detachedItem.id, undefined, {
      ...h.options.view,
      endSeek,
      lineFor: () => "preceding-owner-line",
      openDetached: (id) => {
        opened.push(id);
        return true;
      },
    }, () => true);
    expect(opened).toEqual([detachedItem.id]);
    expect(endSeek).toHaveBeenCalledOnce();
    expect(h.options.view.land).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();
  });
});
