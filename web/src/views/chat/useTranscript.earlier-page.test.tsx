// @vitest-environment jsdom
// An earlier page that comes back with nothing new while it says more is left is not asked for again at the same
// cursor: the same request got the same page, and the chat's automatic paging asked for it again and again (#36511).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ItemsPage } from "../../lib/types";
import { useTranscript, type Transcript } from "./useTranscript";

const api = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/api")>(), api }));
vi.mock("../../lib/store", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/store")>(),
  listenSession: () => () => {},
  send: () => {},
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const item = (seq: number) => ({ id: `i${seq}#0`, seq, role: "user", kind: "text", text: `line ${seq}` });
const newest = { items: [item(10), item(11)], has_more: true, to_seq: 11 } as unknown as ItemsPage;
const earlierReads = () => api.mock.calls.filter(([path]) => String(path).includes("before_seq=")).map(([path]) => String(path).match(/before_seq=(\d+)/)?.[1]);

let root: Root;
let host: HTMLDivElement;
const tr: { current: Transcript } = { current: null! };
function Probe() {
  tr.current = useTranscript("hub", "s1", {});
  return null;
}
const loadEarlier = () => act(async () => { await tr.current.loadEarlier(); });

beforeEach(async () => {
  api.mockReset();
  host = document.createElement("div");
  root = createRoot(host);
});
afterEach(() => act(() => root.unmount()));

describe("an earlier page that brings nothing new", () => {
  it("is not asked for again at the same cursor", async () => {
    // the page before seq 10 answers with what is already held, and still says more is left
    api.mockImplementation(async (path: string) => (path.includes("before_seq=") ? { items: [item(10)], has_more: true } : newest));
    await act(async () => root.render(<Probe />));
    expect(tr.current.items.map((i) => i.seq)).toEqual([10, 11]);
    await loadEarlier();
    await loadEarlier();
    await loadEarlier();
    expect(earlierReads()).toEqual(["10"]);
    expect(tr.current.hasMore).toBe(true);
  });

  it("keeps paging back while each page brings older items", async () => {
    api.mockImplementation(async (path: string) => {
      const before = Number(String(path).match(/before_seq=(\d+)/)?.[1] ?? 0);
      return path.includes("before_seq=") ? { items: [item(before - 1)], has_more: true } : newest;
    });
    await act(async () => root.render(<Probe />));
    await loadEarlier();
    await loadEarlier();
    await loadEarlier();
    expect(earlierReads()).toEqual(["10", "9", "8"]);
  });
});
