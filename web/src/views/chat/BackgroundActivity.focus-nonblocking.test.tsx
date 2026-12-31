// @vitest-environment jsdom
// The exact-row landing must not wait for cold work-detail chunks (#44203 ma-review P2): an already mounted text /
// answer hit lands on the first frame without starting any chunk, while a missing row starts the chunks but still has
// an independent bounded fallback to its background round when one chunk never settles.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const rowChunk = vi.hoisted(() => ({
  calls: 0,
  gate: null as Promise<void> | null,
}));

vi.mock("./ActionRow", async (load) => {
  rowChunk.calls += 1;
  if (rowChunk.gate) await rowChunk.gate;
  return load();
});

const transcript = vi.hoisted(() => ({ items: [] as Item[] }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/ui-placements-client", () => ({ usePublicUIPlacements: () => undefined }));
vi.mock("../../lib/store", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...actual,
    onHubEvent: (type: string, fn: (msg: Record<string, unknown>) => void) =>
      actual.onHubEvent(type as never, fn as never),
  };
});

import { getState, reset, setPushGrading } from "../../lib/store";
import { resetManagerChoice } from "../../lib/manager-choice";
import BackgroundActivity from "./BackgroundActivity";

const MID = "mac";
const SID = "main-chat";
const at = (s: number) => new Date(Date.parse("2026-11-01T10:00:00Z") + s * 1000).toISOString();
const relayText =
  '<persona-context kind="context" title="来自对话「Release desk」" url="">\n' +
  "这条消息不是用户本人发的，是 Persona 的另一段对话（side-1）用 conversation_send 发来的，第 1 跳（最多 3 跳）。\n" +
  "按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 side-1；只是确认收到就不要回，免得两段对话来回发。\n" +
  "</persona-context>\nThe fictional release checks finished.";
const textItems: Item[] = [
  { id: "r1#0", seq: 1, ts: at(1), role: "user", kind: "text", text: relayText },
  { id: "a1#0", seq: 2, ts: at(2), role: "assistant", kind: "text", text: "Build 42 passed every fictional check." },
];
const oneToolSeed: Item[] = [
  { id: "old-r#0", seq: 1, ts: at(1), role: "user", kind: "text", text: relayText },
  { id: "old-tool#0", seq: 2, ts: at(2), role: "assistant", kind: "tool_use", tool_use_id: "t-old", tool_name: "Read", tool_input: { path: "README.md" } },
  { id: "old-res#0", seq: 3, ts: at(3), role: "user", kind: "tool_result", tool_use_id: "t-old", text: "content" },
  { id: "old-a#0", seq: 4, ts: at(4), role: "assistant", kind: "text", text: "Older check finished." },
];

let host: HTMLDivElement;
let root: Root;
let scrolled: Element[];
let origScroll: typeof Element.prototype.scrollIntoView;
let restoreFrames: () => void;
let pumpFrames: (rounds?: number) => Promise<void>;

function installFrames() {
  const pending = new Map<number, FrameRequestCallback>();
  const origRAF = globalThis.requestAnimationFrame;
  const origCancel = globalThis.cancelAnimationFrame;
  let nextId = 1;
  globalThis.requestAnimationFrame = ((cb: FrameRequestCallback) => {
    const id = nextId++;
    pending.set(id, cb);
    return id;
  }) as typeof requestAnimationFrame;
  globalThis.cancelAnimationFrame = ((id: number) => {
    pending.delete(id);
  }) as typeof cancelAnimationFrame;
  const pump = async (rounds = 30) => {
    for (let i = 0; i < rounds; i++) {
      const batch = [...pending.values()];
      pending.clear();
      await act(async () => {
        for (const cb of batch) cb(0);
        await Promise.resolve();
      });
    }
  };
  restoreFrames = () => {
    globalThis.requestAnimationFrame = origRAF;
    globalThis.cancelAnimationFrame = origCancel;
  };
  pumpFrames = pump;
}

function configureStore() {
  reset();
  resetManagerChoice();
  setPushGrading(true);
  getState().assistant = {
    machine_id: MID,
    main: SID,
    conversations: [{ machine_id: MID, session_id: SID, status: "done", state: "idle", assistant: true }],
    main_background_to_notifications: true,
  } as never;
  getState().sessions[MID] = [{ machine_id: MID, session_id: SID, status: "done", state: "idle" }] as never;
}

beforeEach(() => {
  rowChunk.calls = 0;
  rowChunk.gate = null;
  configureStore();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  scrolled = [];
  origScroll = Element.prototype.scrollIntoView;
  Element.prototype.scrollIntoView = function (this: Element) {
    scrolled.push(this);
  };
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }))));
});

afterEach(async () => {
  restoreFrames?.();
  await act(async () => root.unmount());
  host.remove();
  Element.prototype.scrollIntoView = origScroll;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("BackgroundActivity focus without blocking on work chunks (#44203 P2)", () => {
  it("lands an already mounted answer row on the first frame without starting any detail chunk", async () => {
    installFrames();
    // The work-detail chunk never settles; the answer row is rendered before any chunk is needed.
    rowChunk.gate = new Promise<void>(() => {});
    transcript.items = textItems;

    await act(async () => {
      root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} focusTarget={{ itemId: "a1#0", nonce: 70 }} />);
    });
    // Let SupervisionTrace's lazy chunk settle so the already-mounted answer row is in the DOM before the landing frame
    // runs (without pumping a frame); the unrelated ActionRow detail chunk must still not have been started.
    // Poll with per-tick act() boundaries so React commits the resolved Suspense subtree inside the wait loop.
    await vi.waitFor(async () => {
      await act(async () => { await new Promise((resolve) => setTimeout(resolve, 10)); });
      expect(document.querySelector('[data-items~="a1#0"]')).not.toBeNull();
    }, { timeout: 4000 });
    expect(rowChunk.calls).toBe(0);

    await pumpFrames(3);

    const exact = document.querySelector<HTMLElement>('[data-items~="a1#0"]');
    expect(exact).not.toBeNull();
    const focusScrolls = scrolled.filter((el) => el.closest("[data-background-activity]"));
    expect(focusScrolls).toHaveLength(1);
    expect(focusScrolls[0]).toBe(exact);
    // Landing the present row never starts the cold chunks, even though their gate stays pending forever.
    expect(rowChunk.calls).toBe(0);
  });

  it("falls back to the focused round within the bounded window when one detail chunk never settles", async () => {
    installFrames();
    // A single chunk hangs forever; allSettled over the three loaders must not gate the fallback.
    rowChunk.gate = new Promise<void>(() => {});
    transcript.items = textItems;

    await act(async () => {
      root.render(
        <BackgroundActivity
          open
          onClose={() => {}}
          mid={MID}
          sid={SID}
          seedItems={oneToolSeed}
          focusTarget={{ itemId: "old-tool#0", nonce: 71 }}
        />,
      );
    });

    // Pump past the bounded frame window; the hung chunk never resolves, yet the round fallback must land.
    await pumpFrames(25);
    await vi.waitFor(async () => {
      await act(async () => { await new Promise((resolve) => setTimeout(resolve, 10)); });
      expect(rowChunk.calls).toBe(1);
    }, { timeout: 4000 });

    expect(rowChunk.calls).toBe(1);
    const round = document.querySelector<HTMLElement>('[data-background-round="seg:old-r#0"]');
    expect(round).not.toBeNull();
    const focusScrolls = scrolled.filter((el) => el.closest("[data-background-activity]"));
    expect(focusScrolls).toHaveLength(1);
    expect(focusScrolls[0]).toBe(round);
  });
});
