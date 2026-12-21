// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useUserInputs } from "./useUserInputs";
import { ApiError } from "../../lib/api";
import type { UserInputIndex } from "../../lib/user-input-index";
import { indexedNavTicks } from "../../lib/nav-rail";
import { resetPullGatesForTests } from "../../lib/pull-gate";
import { useInputPreviews } from "./useInputPreviews";

const pending = vi.hoisted(() => [] as { path: string; resolve: (value: unknown) => void; signal?: AbortSignal }[]);
const hubEvents = vi.hoisted(() => new Map<string, Set<(msg: Record<string, unknown>) => void>>());
vi.mock("../../lib/store", () => ({
  onHubEvent: (type: string, fn: (msg: Record<string, unknown>) => void) => {
    const set = hubEvents.get(type) ?? new Set();
    set.add(fn);
    hubEvents.set(type, set);
    return () => { set.delete(fn); };
  },
}));
vi.mock("../../lib/api", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/api")>(),
  sessionPath: (mid: string, sid: string) => `/sessions/${mid}/${sid}`,
  api: (path: string, opts: { signal?: AbortSignal }) => new Promise((resolve) => pending.push({ path, resolve, signal: opts.signal })),
}));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let destroy: (() => void) | undefined;
afterEach(() => { destroy?.(); destroy = undefined; pending.length = 0; hubEvents.clear(); resetPullGatesForTests(); vi.useRealTimers(); });
const answer = (history: string, total = 2): UserInputIndex => ({ total, history, inputs: Array.from({ length: total }, (_, i) => ({ id: `input-${i}#0`, seq: i + 1 })) });

type IndexProps = { sid?: string; history?: string; newestInput?: string; enabled?: boolean; reload?: () => void };

function mountIndex(initial: IndexProps = {}) {
  const root = createRoot(document.createElement("div"));
  let got!: ReturnType<typeof useUserInputs>;
  function Probe({ sid = "chat", history = "h1", newestInput = "u1", enabled = true, reload }: IndexProps) {
    got = useUserInputs("example", sid, history, newestInput, enabled, reload, undefined, true);
    return null;
  }
  const render = (props: IndexProps) => act(() => root.render(<Probe {...props} />));
  const unmount = () => { act(() => root.unmount()); destroy = undefined; };
  destroy = unmount;
  render(initial);
  return { render, unmount, read: () => got };
}

describe("independent user-input metadata", () => {
  it("requests and exposes the whole compact index while the transcript is only at its tail", async () => {
    const host = document.createElement("div");
    const root = createRoot(host);
    let got: UserInputIndex | null = null;
    function Probe() { got = useUserInputs("example", "long", "fixture", "input-139#0", true).index; return null; }
    act(() => root.render(<Probe />));
    destroy = () => act(() => root.unmount());
    expect(pending[0].path).toContain("user_inputs=1&meta_only=1");
    await act(async () => pending[0].resolve(answer("fixture", 140)));
    expect(got).toEqual(answer("fixture", 140));
    const legacy = answer("fixture", 141);
    legacy.inputs[0].preview = "Excerpt returned by an older hub";
    expect(indexedNavTicks(legacy, [], [])[0]).toMatchObject({ preview: legacy.inputs[0].preview, loadPreview: false });
  });

  it("lets the initial read finish and combines newer inputs and highlights into one follow-up", async () => {
    const reload = vi.fn();
    const { render, read } = mountIndex({ reload });
    const first = pending[0];
    for (const newestInput of ["u2", "u3", "u4"]) render({ newestInput, reload });
    act(() => { hubEvents.get("timeline_highlights")?.forEach((fn) => fn({ type: "timeline_highlights", conversation: "chat" })); });
    render({ newestInput: "u4", reload: vi.fn() });
    expect(first.signal?.aborted).toBe(false);
    expect(pending).toHaveLength(1);

    await act(async () => first.resolve(answer("h1")));
    expect(pending).toHaveLength(2);
    expect(read().index).toEqual(answer("h1"));
    await act(async () => pending[1].resolve(answer("h1", 4)));
    expect(pending).toHaveLength(2);
    expect(read().index).toEqual(answer("h1", 4));
  });

  it.each([
    { change: "conversation", sid: "other", history: "h1" },
    { change: "history", sid: "chat", history: "h2" },
  ])("aborts on a $change change and drops the old response and follow-up", async ({ sid, history }) => {
    const { render, read } = mountIndex();
    render({ newestInput: "u2" });
    render({ sid, history, newestInput: "u3" });
    expect(pending[0].signal?.aborted).toBe(true);
    expect(pending).toHaveLength(2);
    expect(pending[1].path).toContain(`/example/${sid}/items`);
    await act(async () => pending[0].resolve(answer("h1")));
    expect(read().index).toBeNull();
    await act(async () => pending[1].resolve(answer(history, 3)));
    expect(read().index).toEqual(answer(history, 3));
    expect(pending).toHaveLength(2);
  });

  it("aborts and drops the pending follow-up when disabled", async () => {
    const { render, read } = mountIndex();
    render({ newestInput: "u2" });
    render({ enabled: false, newestInput: "u3" });
    expect(pending[0].signal?.aborted).toBe(true);
    await act(async () => pending[0].resolve(answer("h1")));
    expect(pending).toHaveLength(1);
    expect(read().index).toBeNull();

    render({ newestInput: "u3" });
    expect(pending).toHaveLength(2);
    expect(read().index).toBeNull();
    await act(async () => pending[1].resolve(answer("h1", 3)));
    expect(pending).toHaveLength(2);
    expect(read().index).toEqual(answer("h1", 3));
  });

  it("aborts and drops the pending follow-up on unmount", async () => {
    const { render, unmount } = mountIndex();
    render({ newestInput: "u2" });
    unmount();
    expect(pending[0].signal?.aborted).toBe(true);
    await act(async () => pending[0].resolve(answer("h1")));
    expect(pending).toHaveLength(1);
  });

  it("refreshes immediately when an input arrives after the previous read", async () => {
    const { render, read } = mountIndex();
    await act(async () => pending[0].resolve(answer("h1")));
    const initial = read().index;
    render({ newestInput: "u2" });
    expect(pending).toHaveLength(2);
    expect(read().index).toBe(initial);
    await act(async () => pending[1].resolve(answer("h1", 3)));
    expect(pending).toHaveLength(2);
    expect(read().index).toEqual(answer("h1", 3));
  });

  it("refreshes the transcript when the complete index discovers a different historical identity", async () => {
    const host = document.createElement("div"); const root = createRoot(host);
    const reload = vi.fn();
    function Probe() { useUserInputs("example", "synthetic", "tail-history", "last", true, reload); return null; }
    act(() => root.render(<Probe />)); destroy = () => act(() => root.unmount());
    await act(async () => pending[0].resolve(answer("complete-history")));
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("reloads the transcript once for a disagreement that lasts, and again for a new one", async () => {
    // A long Antigravity turn (#36237) refreshed the index on every new input and highlight while it named another
    // history than the chat's: each refresh reloaded the chat, which showed only its newest turn and paged back every
    // couple of seconds.
    const reload = vi.fn();
    const { render, read } = mountIndex({ reload });
    await act(async () => pending[0].resolve(answer("other")));
    expect(reload).toHaveBeenCalledOnce();
    for (const [i, newestInput] of ["u2", "u3", "u4"].entries()) {
      render({ newestInput, reload });
      await act(async () => pending[i + 1].resolve(answer("other")));
    }
    expect(pending).toHaveLength(4);
    expect(reload).toHaveBeenCalledOnce();
    expect(read().index).toBeNull();
    render({ newestInput: "u5", reload });
    await act(async () => pending[4].resolve(answer("another")));
    expect(reload).toHaveBeenCalledTimes(2);
  });

  it("reloads the transcript and follows up when a read discovers rewritten history", async () => {
    const originalReload = vi.fn();
    const reload = vi.fn();
    const { render, read } = mountIndex({ reload: originalReload });
    render({ newestInput: "u2", reload });
    await act(async () => pending[0].resolve(answer("rewritten")));
    expect(originalReload).not.toHaveBeenCalled();
    expect(reload).toHaveBeenCalledOnce();
    expect(read().invalidated).toBe(true);
    expect(pending).toHaveLength(2);
    render({ history: "rewritten", newestInput: "u2", reload });
    expect(pending[1].signal?.aborted).toBe(true);
    await act(async () => pending[1].resolve(answer("rewritten")));
    expect(read().index).toBeNull();
    await act(async () => pending[2].resolve(answer("rewritten", 3)));
    expect(read().index).toEqual(answer("rewritten", 3));
    expect(pending).toHaveLength(3);
  });

  it("uses the scheduled failure retry to satisfy a pending follow-up", async () => {
    vi.useFakeTimers();
    const { render, read } = mountIndex();
    render({ newestInput: "u2" });
    render({ newestInput: "u3" });
    expect(pending).toHaveLength(1);
    await act(async () => pending[0].resolve(Promise.reject(new Error("index read failed"))));
    await act(async () => { await vi.advanceTimersByTimeAsync(1000); });
    render({ newestInput: "u4" });
    await act(async () => { await vi.advanceTimersByTimeAsync(1999); });
    expect(pending).toHaveLength(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(pending).toHaveLength(2);
    await act(async () => pending[1].resolve(answer("h1", 4)));
    await act(async () => { await vi.advanceTimersByTimeAsync(6000); });
    expect(pending).toHaveLength(2);
    expect(read().index).toEqual(answer("h1", 4));
  });

  // #11450: a computer that can't find this conversation's history says so for good; the hub's own 404 (a computer it
  // does not know) is asked again like any failure.
  it("stops asking once its computer can't find the history", async () => {
    vi.useFakeTimers();
    const host = document.createElement("div"); const root = createRoot(host);
    function Probe() { useUserInputs("example", "synthetic", "fixture", "last", true); return null; }
    act(() => root.render(<Probe />)); destroy = () => act(() => root.unmount());
    await act(async () => pending[0].resolve(Promise.reject(new ApiError(404, "Persona can't find its history",
      { code: "not_found", reason: "no_transcript", detail: "transcript for session synthetic not found" }))));
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    expect(pending).toHaveLength(1);
  });

  it("runs an explicitly queued refresh once after a terminal history 404", async () => {
    vi.useFakeTimers();
    const { render } = mountIndex();
    render({ newestInput: "u2" });
    const missing = new ApiError(404, "Persona can't find its history", { code: "not_found", reason: "no_transcript" });
    await act(async () => pending[0].resolve(Promise.reject(missing)));
    expect(pending).toHaveLength(2);
    await act(async () => pending[1].resolve(Promise.reject(missing)));
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    expect(pending).toHaveLength(2);
  });

  it("asks again after the hub's own 404", async () => {
    vi.useFakeTimers();
    const host = document.createElement("div"); const root = createRoot(host);
    function Probe() { useUserInputs("example", "synthetic", "fixture", "last", true); return null; }
    act(() => root.render(<Probe />)); destroy = () => act(() => root.unmount());
    await act(async () => pending[0].resolve(Promise.reject(new ApiError(404, "No such computer", { code: "not_found" }))));
    await act(async () => { await vi.advanceTimersByTimeAsync(3000); });
    expect(pending).toHaveLength(2);
  });

  it("retries a detail-only history 404 after 3 seconds and recovers", async () => {
    vi.useFakeTimers();
    const host = document.createElement("div"); const root = createRoot(host);
    let got: UserInputIndex | null = null;
    const read = (): UserInputIndex | null => got;
    function Probe() { got = useUserInputs("example", "synthetic", "fixture", "last", true).index; return null; }
    act(() => root.render(<Probe />)); destroy = () => act(() => root.unmount());
    await act(async () => pending[0].resolve(Promise.reject(new ApiError(404, "Persona can't find its history",
      { code: "not_found", detail: "transcript for session synthetic not found" }))));
    await act(async () => { await vi.advanceTimersByTimeAsync(2999); });
    expect(pending).toHaveLength(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(pending).toHaveLength(2);
    await act(async () => pending[1].resolve(answer("fixture", 8)));
    expect(read()?.total).toBe(8);
  });

  it("retries unsupported or incomplete indexes instead of permanently freezing the tail count", async () => {
    vi.useFakeTimers();
    const host = document.createElement("div"); const root = createRoot(host);
    let got: UserInputIndex | null = null;
    const read = (): UserInputIndex | null => got;
    function Probe() { got = useUserInputs("example", "synthetic", "fixture", "last", true).index; return null; }
    act(() => root.render(<Probe />)); destroy = () => act(() => root.unmount());
    await act(async () => pending[0].resolve({ items: [], has_more: false }));
    expect(got).toBeNull();
    await act(async () => { await vi.advanceTimersByTimeAsync(3000); });
    expect(pending).toHaveLength(2);
    await act(async () => pending[1].resolve(answer("fixture", 8)));
    expect(read()?.total).toBe(8);
  });

  // #28382: on a transcript of a few GB the computer could not read the index in its time, and every ask held the
  // session's other reads up until the hub gave up on it.
  it("stops asking after three timeouts in a row, until the chat is opened again", async () => {
    vi.useFakeTimers();
    const timeout = () => new ApiError(502, "The computer did not answer in time", { code: "timeout" });
    const { render, unmount } = mountIndex();
    await act(async () => pending[0].resolve(Promise.reject(timeout())));
    await act(async () => { await vi.advanceTimersByTimeAsync(3000); });
    expect(pending).toHaveLength(2);
    await act(async () => pending[1].resolve(Promise.reject(timeout())));
    await act(async () => { await vi.advanceTimersByTimeAsync(6000); });
    expect(pending).toHaveLength(3);
    await act(async () => pending[2].resolve(Promise.reject(timeout())));
    await act(async () => { await vi.advanceTimersByTimeAsync(10 * 60_000); });
    expect(pending).toHaveLength(3);
    render({ newestInput: "u2" }); // a new message does not ask either
    act(() => { hubEvents.get("timeline_highlights")?.forEach((fn) => fn({ type: "timeline_highlights", conversation: "chat" })); });
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    expect(pending).toHaveLength(3);

    unmount();
    const { read } = mountIndex(); // opened again: asked at once
    expect(pending).toHaveLength(4);
    await act(async () => pending[3].resolve(answer("h1", 5)));
    expect(read().index).toEqual(answer("h1", 5));
  });

  it("keeps asking after failures that are not timeouts", async () => {
    vi.useFakeTimers();
    mountIndex();
    for (let i = 0; i < 4; i++) {
      await act(async () => pending[i].resolve(Promise.reject(new ApiError(503, "Unavailable", { code: "unavailable" }))));
      await act(async () => { await vi.advanceTimersByTimeAsync(3000 * 2 ** i); });
      expect(pending).toHaveLength(i + 2);
    }
  });

  it("does not read indexes on touch-only or unmounted chats", async () => {
    const host = document.createElement("div"); const root = createRoot(host);
    function Probe() { useUserInputs("example", "synthetic", "fixture", "last", false); return null; }
    act(() => root.render(<Probe />)); destroy = () => act(() => root.unmount());
    expect(pending).toHaveLength(0);
  });
});

describe("input previews", () => {
  const index = answer("preview-generation", 220);
  const ticks = indexedNavTicks(index, [], []);
  const setup = (historyChanged = vi.fn()) => {
    const root = createRoot(document.createElement("div"));
    let got!: ReturnType<typeof useInputPreviews>;
    function Probe({ scope }: { scope: string }) {
      got = useInputPreviews("example", "long", scope, index, ticks, historyChanged);
      return null;
    }
    const render = (scope: string) => act(() => root.render(<Probe scope={scope} />));
    destroy = () => act(() => root.unmount());
    render("original");
    return {
      render, historyChanged,
      pick: (at: number) => act(() => { void got.loadPreview(at); }),
      preview: (at: number) => got.previewAt(at),
    };
  };

  it("fetches only a small neighborhood on focus, encodes IDs, and deduplicates pending and cached ticks", async () => {
    const { pick, preview } = setup();
    expect(pending).toHaveLength(0);
    pick(80);
    pick(81);
    expect(pending).toHaveLength(1);
    const url = new URL(pending[0].path, "https://example.com");
    expect(url.searchParams.getAll("preview")).toEqual(index.inputs.slice(76, 85).map(({ seq, id }) => `${seq}:${id}`));
    expect(url.searchParams.get("history")).toBe(index.history);
    expect(url.hash).toBe("");
    expect(url.search).toContain("%23");
    expect(preview(80)?.loading).toBe(true);
    const excerpt = { ...index.inputs[80], preview: "Earlier question", answer: "An answer" };
    await act(async () => pending[0].resolve({ history: index.history, inputs: [excerpt] }));
    expect(preview(80)).toEqual({ loading: false, excerpt });
    expect(preview(81)).toEqual({ loading: false, excerpt: undefined });
    pick(80);
    pick(81);
    expect(pending).toHaveLength(1);
    pick(85);
    expect(new URL(pending[1].path, "https://example.com").searchParams.getAll("preview")).toHaveLength(5);
  });

  it.each(["node_outdated", "unsupported", "ordinary page"])("keeps compact positions when previews return %s", async (outcome) => {
    const { pick, preview, historyChanged } = setup();
    pick(4);
    await act(async () => pending[0].resolve(outcome === "ordinary page" ? { items: [], has_more: true } :
      Promise.reject(new ApiError(409, outcome, { code: outcome }))));
    expect(preview(4)).toEqual({ loading: false, excerpt: undefined });
    pick(100);
    expect(pending).toHaveLength(1);
    expect(ticks[100].ordinal).toBe(101);
    expect(historyChanged).not.toHaveBeenCalled();
  });

  it("refreshes on history_changed and fences an in-flight preview from the old history", async () => {
    const { pick, preview, render, historyChanged } = setup();
    pick(4);
    pick(50);
    await act(async () => pending[0].resolve(Promise.reject(new ApiError(409, "History changed", { code: "history_changed" }))));
    expect(historyChanged).toHaveBeenCalledOnce();
    render("rewritten");
    expect(pending[1].signal?.aborted).toBe(true);
    await act(async () => pending[1].resolve({ history: index.history, inputs: [{ ...index.inputs[50], preview: "Old preview" }] }));
    expect(preview(50)?.excerpt).toBeUndefined();
    pick(50);
    expect(pending).toHaveLength(3);
  });

  it("refreshes highlights=1 index on matching timeline_highlights event and exposes highlights_pending", async () => {
    const host = document.createElement("div");
    const root = createRoot(host);
    let got: UserInputIndex | null = null;
    const read = (): UserInputIndex | null => got;
    function Probe() { got = useUserInputs("example", "chat-a", "h1", "u1#0", true, undefined, undefined, true).index; return null; }
    act(() => root.render(<Probe />));
    destroy = () => act(() => root.unmount());
    expect(pending[0].path).toContain("highlights=1");
    await act(async () => pending[0].resolve({ ...answer("h1", 2), highlights_pending: true }));
    expect(read()?.highlights_pending).toBe(true);

    // Event for a different conversation must not trigger a refresh.
    act(() => { hubEvents.get("timeline_highlights")?.forEach((fn) => fn({ type: "timeline_highlights", conversation: "chat-b" })); });
    expect(pending).toHaveLength(1);

    // Event for this conversation refreshes the index.
    act(() => { hubEvents.get("timeline_highlights")?.forEach((fn) => fn({ type: "timeline_highlights", conversation: "chat-a" })); });
    expect(pending).toHaveLength(2);
    await act(async () => pending[1].resolve({ ...answer("h1", 2), highlights_pending: false }));
    expect(read()?.highlights_pending).toBe(false);
  });

  it("keeps scope and current index stable across soft timeline_highlights and assistant_starred refreshes", async () => {
    const host = document.createElement("div");
    const root = createRoot(host);
    let got!: ReturnType<typeof useUserInputs>;
    function Probe() {
      got = useUserInputs("example", "chat-stable", "h1", "u1#0", true, undefined, undefined, true);
      return null;
    }
    act(() => root.render(<Probe />));
    destroy = () => act(() => root.unmount());

    const initial = { ...answer("h1", 4), highlights_pending: true };
    await act(async () => pending[0].resolve(initial));
    const scope0 = got.scope;
    const index0 = got.index;
    expect(index0).toEqual(initial);

    // Trigger soft refresh via timeline_highlights event: while in flight, scope AND index must stay intact (no null drop / no NavRail reset).
    act(() => { hubEvents.get("timeline_highlights")?.forEach((fn) => fn({ type: "timeline_highlights", conversation: "chat-stable" })); });
    expect(pending).toHaveLength(2);
    expect(got.scope).toBe(scope0);
    expect(got.index).toBe(index0);

    // Resolving with structurally identical data preserves object identity (zero extra render churn).
    await act(async () => pending[1].resolve({ ...answer("h1", 4), highlights_pending: true }));
    expect(got.scope).toBe(scope0);
    expect(got.index).toBe(index0);

    // Soft refresh via assistant_starred also preserves scope and updates marks smoothly in place.
    act(() => { hubEvents.get("assistant_starred")?.forEach((fn) => fn({ type: "assistant_starred" })); });
    expect(pending).toHaveLength(3);
    expect(got.scope).toBe(scope0);
    expect(got.index).toBe(index0);
    const updated = answer("h1", 4);
    updated.inputs[1].marks = ["starred"];
    await act(async () => pending[2].resolve({ ...updated, highlights_pending: false }));
    expect(got.scope).toBe(scope0);
    expect(got.index?.inputs[1].marks).toEqual(["starred"]);
    expect(got.index?.highlights_pending).toBe(false);

    // Genuine history rewrite via historyChanged still bumps scope and clears stale index.
    act(() => { got.historyChanged(); });
    expect(got.scope).not.toBe(scope0);
    expect(got.index).toBeNull();
  });
});
