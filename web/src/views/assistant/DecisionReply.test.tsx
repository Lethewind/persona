// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { COMPOSITION_TAIL_MS } from "../../lib/ime";
import { getState, reset } from "../../lib/store";
import type { TodoAsk } from "../../lib/todos";
import { DecisionReply, decisionReplyTarget, sameAskRound, type ReplyTodo } from "./DecisionReply";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const AT = "2026-11-10T08:00:00Z";
const ASK: TodoAsk = {
  outcome: "decide",
  verdict: "Needs your decision: pick a schedule",
  question: "Ship on Monday or Thursday?",
  asked_at: AT,
  options: [
    { label: "Monday", leads_to: "ships earlier" },
    { label: "Thursday", leads_to: "more soak time" },
  ],
};

function makeTodo(overrides: Partial<ReplyTodo> = {}): ReplyTodo {
  return {
    id: "todo-reply-1",
    title: "Release schedule",
    origin: "conv-main",
    ...overrides,
  };
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  reset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const flush = () => act(async () => {
  for (let i = 0; i < 4; i++) await Promise.resolve();
});

function setTextarea(el: HTMLTextAreaElement, value: string) {
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

function keyDown(el: HTMLElement, init: KeyboardEventInit & { keyCode?: number }) {
  const ev = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init });
  if (init.keyCode !== undefined) {
    Object.defineProperty(ev, "keyCode", { value: init.keyCode });
  }
  act(() => { el.dispatchEvent(ev); });
  return ev;
}

describe("decisionReplyTarget", () => {
  it("resolves a projected decision ask matching the exact round string", () => {
    const todo = makeTodo({
      origin: undefined,
      view: {
        phase: "needs_you",
        section: "needs_you",
        reason: "owner_decides",
        rank: 0,
        asks: [{ id: `todo:decision@${AT}`, kind: "decision", home: "todo", round: AT }],
      },
    });
    expect(decisionReplyTarget(todo, ASK, false)).toEqual({ askId: `todo:decision@${AT}` });
  });

  it("matches equivalent RFC3339 timestamps with different offsets or trailing fractional zeros", () => {
    const variants = [
      { askAt: "2026-11-10T08:00:00Z", viewRound: "2026-11-10T08:00:00.000Z" },
      { askAt: "2026-11-10T08:00:00Z", viewRound: "2026-11-10T16:00:00+08:00" },
      { askAt: "2026-11-10T08:00:00.123000Z", viewRound: "2026-11-10T08:00:00.123Z" },
      { askAt: "2026-11-10T08:00:00.123456789Z", viewRound: "2026-11-10T08:00:00.123456789+00:00" },
    ];
    for (const { askAt, viewRound } of variants) {
      const id = `todo:decision@${viewRound}`;
      const todo = makeTodo({
        origin: undefined,
        view: {
          phase: "needs_you",
          section: "needs_you",
          reason: "owner_decides",
          rank: 0,
          asks: [{ id, kind: "decision", home: "todo", round: viewRound }],
        },
      });
      expect(decisionReplyTarget(todo, { ...ASK, asked_at: askAt }, false)).toEqual({ askId: id });
    }
  });

  it("does not equate distinct sub-millisecond timestamps", () => {
    const todo = makeTodo({
      origin: undefined,
      view: {
        phase: "needs_you",
        section: "needs_you",
        reason: "owner_decides",
        rank: 0,
        asks: [{ id: "todo:decision@2026-11-10T08:00:00.123456788Z", kind: "decision", home: "todo", round: "2026-11-10T08:00:00.123456788Z" }],
      },
    });
    expect(decisionReplyTarget(todo, { ...ASK, asked_at: "2026-11-10T08:00:00.123456789Z" }, false)).toBeUndefined();
  });

  it("ignores lifted step asks and empty ask ids on a parent todo", () => {
    const todo = makeTodo({
      origin: "conv-parent",
      view: {
        phase: "needs_you",
        section: "needs_you",
        reason: "owner_decides",
        rank: 0,
        asks: [
          { id: "", kind: "decision", home: "todo", round: AT },
          { id: `step:child-1/todo:decision@${AT}`, kind: "decision", home: "todo", round: AT },
        ],
      },
    });
    expect(decisionReplyTarget(todo, ASK, false)).toEqual({ conversation: "conv-parent" });
  });

  it("falls back to todo:decision@<asked_at> when origin and view are absent on a todo_asks-capable hub", () => {
    const standalone = makeTodo({ origin: undefined, view: undefined });
    expect(decisionReplyTarget(standalone, ASK, false)).toBeUndefined();
    expect(decisionReplyTarget(standalone, ASK, true)).toEqual({ askId: `todo:decision@${AT}` });

    Object.assign(getState() as unknown as Record<string, unknown>, { features: ["todo_asks"] });
    expect(decisionReplyTarget(standalone, ASK)).toEqual({ askId: `todo:decision@${AT}` });
  });

  it("rejects whitespace-only asked_at and trims surrounding whitespace in fallback targets", () => {
    const standalone = makeTodo({ origin: undefined, view: undefined });
    expect(decisionReplyTarget(standalone, { ...ASK, asked_at: "   " }, true)).toBeUndefined();
    expect(decisionReplyTarget(standalone, { ...ASK, asked_at: `  ${AT}  ` }, true)).toEqual({
      askId: `todo:decision@${AT}`,
    });
  });

  it("rejects calendar-rollover or invalid RFC3339 timestamps and accepts lowercase t/z and leap days", () => {
    expect(sameAskRound("2026-02-29T00:00:00Z", "2026-03-01T00:00:00Z")).toBe(false);
    expect(sameAskRound("2026-02-30T00:00:00Z", "2026-03-02T00:00:00Z")).toBe(false);
    expect(sameAskRound("2026-04-31T00:00:00Z", "2026-05-01T00:00:00Z")).toBe(false);
    expect(sameAskRound("2026-11-10T24:00:00Z", "2026-11-11T00:00:00Z")).toBe(false);
    expect(sameAskRound("2026-11-10T08:00:00+25:00", "2026-11-09T07:00:00Z")).toBe(false);

    expect(sameAskRound("2024-02-29T00:00:00Z", "2024-02-29T08:00:00+08:00")).toBe(true);
    expect(sameAskRound("2026-11-10t08:00:00z", "2026-11-10T08:00:00Z")).toBe(true);
    expect(sameAskRound("2026-11-10t16:00:00+08:00", "2026-11-10T08:00:00.000z")).toBe(true);
  });
});

describe("DecisionReply keyboard, IME safety, and error handling", () => {
  it("submits on plain Enter and Cmd/Ctrl+Enter, preserves newlines on Shift+Enter, and blurs on Escape", async () => {
    const requests: { url: string; body: unknown; manager: string | null }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        const headers = new Headers(init.headers);
        requests.push({ url: String(url), body: JSON.parse(String(init.body)), manager: headers.get("X-Persona-Manager") });
        return new Response(JSON.stringify({ outcome: "answered", ask: `todo:decision@${AT}` }), { headers: { "Content-Type": "application/json" } });
      }
      return new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } });
    }));

    const onAnswered = vi.fn();
    const outerKeyDown = vi.fn();
    window.addEventListener("keydown", outerKeyDown);

    try {
      act(() => root.render(
        <div onKeyDown={outerKeyDown}>
          <DecisionReply
            id="reply-kb"
            todo={makeTodo({ manager: "ops" })}
            ask={ASK}
            target={{ askId: `todo:decision@${AT}` }}
            onAnswered={onAnswered}
          />
        </div>,
      ));

      const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
      act(() => { textarea.focus(); });
      expect(document.activeElement).toBe(textarea);

      // Escape blurs without bubbling to parent or window handlers.
      keyDown(textarea, { key: "Escape" });
      expect(document.activeElement).not.toBe(textarea);
      expect(outerKeyDown).not.toHaveBeenCalled();

      // Shift+Enter and Alt+Enter do not submit.
      setTextarea(textarea, "Line 1");
      keyDown(textarea, { key: "Enter", shiftKey: true });
      keyDown(textarea, { key: "Enter", altKey: true });
      expect(requests).toHaveLength(0);

      // Plain Enter submits and sends X-Persona-Manager.
      keyDown(textarea, { key: "Enter" });
      await flush();
      expect(requests).toEqual([{
        url: `/api/v1/tasks/todo-reply-1/asks/${encodeURIComponent(`todo:decision@${AT}`)}/answer`,
        body: { text: "Line 1" },
        manager: "ops",
      }]);
      expect(onAnswered).toHaveBeenCalledTimes(1);
      expect(host.querySelector("[data-decision-done]")?.textContent).toBe(t("assistant-decisionrow.answer_recorded"));
    } finally {
      window.removeEventListener("keydown", outerKeyDown);
    }
  });

  it("blocks Enter submission during IME composition and throughout the post-compositionend tail", async () => {
    const posts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        posts.push(String(url));
        return new Response(JSON.stringify({ item: { id: "r1" } }), { headers: { "Content-Type": "application/json" } });
      }
      return new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } });
    }));

    let now = 1_000;
    vi.spyOn(performance, "now").mockImplementation(() => now);

    act(() => root.render(
      <DecisionReply
        id="reply-ime"
        todo={makeTodo()}
        ask={ASK}
        target={{ conversation: "conv-main" }}
      />,
    ));
    await vi.dynamicImportSettled();

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Wait until Friday");

    // Browser isComposing / Safari keyCode 229.
    keyDown(textarea, { key: "Enter", isComposing: true });
    keyDown(textarea, { key: "Enter", keyCode: 229 });
    expect(posts).toHaveLength(0);

    // Active compositionstart -> Enter -> compositionend.
    act(() => { textarea.dispatchEvent(new Event("compositionstart", { bubbles: true })); });
    keyDown(textarea, { key: "Enter" });
    expect(posts).toHaveLength(0);

    act(() => { textarea.dispatchEvent(new Event("compositionend", { bubbles: true })); });
    // Immediately after compositionend (Safari/WKWebView tail): still blocked.
    now += COMPOSITION_TAIL_MS - 1;
    keyDown(textarea, { key: "Enter" });
    expect(posts).toHaveLength(0);

    // Once past the tail window, Cmd/Ctrl+Enter submits cleanly.
    now += 2;
    keyDown(textarea, { key: "Enter", metaKey: true });
    await flush();
    expect(posts).toEqual(["/api/v1/assistant/conversations/conv-main/route"]);
  });

  it("locks the composer and reports unconfirmed delivery on transient failures", async () => {
    vi.stubGlobal("fetch", vi.fn(async (_url: string, init?: RequestInit) => {
      if (init?.method === "POST") throw new TypeError("Failed to fetch");
      return new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } });
    }));

    const onUncertainChange = vi.fn();
    act(() => root.render(
      <DecisionReply
        id="reply-transient"
        todo={makeTodo()}
        ask={ASK}
        target={{ conversation: "conv-main" }}
        onUncertainChange={onUncertainChange}
      />,
    ));
    await vi.dynamicImportSettled();

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Proceed with canary");
    act(() => host.querySelector<HTMLButtonElement>('button[type="submit"]')!.click());
    await flush();

    expect(onUncertainChange).toHaveBeenCalledWith(true);
    expect(textarea.readOnly).toBe(true);
    expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);
    expect(host.querySelector("[role=alert]")?.textContent).toBe(t("assistant-decisionrow.reply_unconfirmed"));
  });

  it("respects shared admission lock and external disabled state", async () => {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify({ ok: true }), { headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    const admission = { current: true };

    act(() => root.render(
      <DecisionReply
        id="reply-locked"
        todo={makeTodo()}
        ask={ASK}
        target={{ conversation: "conv-main" }}
        admission={admission}
        disabled={false}
      />,
    ));

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Blocked by admission");
    keyDown(textarea, { key: "Enter" });
    await flush();
    expect(fetchMock).not.toHaveBeenCalled();

    admission.current = false;
    act(() => root.render(
      <DecisionReply
        id="reply-locked"
        todo={makeTodo()}
        ask={ASK}
        target={{ conversation: "conv-main" }}
        admission={admission}
        disabled
      />,
    ));
    expect(textarea.disabled).toBe(true);
    expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);
    keyDown(textarea, { key: "Enter" });
    await flush();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("re-enables after non-transient refusal while preserving ApiError details", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(
      JSON.stringify({ code: "accept_not_taken", error: "Agent unavailable" }),
      { status: 502, headers: { "Content-Type": "application/json" } },
    )));

    const onUncertainChange = vi.fn();
    act(() => root.render(
      <DecisionReply
        id="reply-refused"
        todo={makeTodo()}
        ask={ASK}
        target={{ askId: `todo:decision@${AT}` }}
        onUncertainChange={onUncertainChange}
      />,
    ));

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Keep current config");
    act(() => host.querySelector<HTMLButtonElement>('button[type="submit"]')!.click());
    await flush();

    expect(onUncertainChange).not.toHaveBeenCalled();
    expect(textarea.readOnly).toBe(false);
    expect(textarea.value).toBe("Keep current config");
    expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(false);
    expect(host.querySelector("[role=alert]")?.textContent).toBe(
      t("assistant-decisionrow.failed", { error: errorText(new ApiError(502, "Agent unavailable", { code: "accept_not_taken" })) }),
    );
  });

  it("resets round state, releases its own lock, and ignores stale completions on round switch", async () => {
    const AT_2 = "2026-11-11T09:00:00Z";
    const resolvers: Array<(res: Response) => void> = [];
    const rejecters: Array<(err: unknown) => void> = [];
    vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        return new Promise<Response>((resolve, reject) => {
          resolvers.push(resolve);
          rejecters.push(reject);
        });
      }
      return Promise.resolve(new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } }));
    }));

    const admission = { current: false };
    const onBusyChange = vi.fn();
    const onAnswered = vi.fn();
    const onUncertainChange = vi.fn();
    const todo = makeTodo();

    act(() => root.render(
      <DecisionReply
        id="reply-epoch"
        todo={todo}
        ask={ASK}
        target={{ conversation: "conv-main" }}
        admission={admission}
        onBusyChange={onBusyChange}
        onAnswered={onAnswered}
        onUncertainChange={onUncertainChange}
      />,
    ));

    await vi.dynamicImportSettled();
    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Round 1 reply");
    act(() => host.querySelector<HTMLButtonElement>('button[type="submit"]')!.click());
    expect(admission.current).toBe(true);
    expect(onBusyChange).toHaveBeenLastCalledWith(true);

    // Switch ask round on the same instance while round 1 is still in flight.
    act(() => root.render(
      <DecisionReply
        id="reply-epoch"
        todo={todo}
        ask={{ ...ASK, asked_at: AT_2 }}
        target={{ conversation: "conv-main" }}
        admission={admission}
        onBusyChange={onBusyChange}
        onAnswered={onAnswered}
        onUncertainChange={onUncertainChange}
      />,
    ));

    expect(admission.current).toBe(false);
    expect(onBusyChange).toHaveBeenLastCalledWith(false);
    const textarea2 = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    expect(textarea2.value).toBe("");
    expect(textarea2.readOnly).toBe(false);

    // Submit round 2 while round 1 is still pending.
    setTextarea(textarea2, "Round 2 reply");
    act(() => host.querySelector<HTMLButtonElement>('button[type="submit"]')!.click());
    expect(resolvers).toHaveLength(2);
    expect(admission.current).toBe(true);
    expect(onBusyChange).toHaveBeenLastCalledWith(true);

    // Stale round 1 resolves: must not settle round 2, fire callbacks, or clear round 2's admission lock.
    resolvers[0](new Response(JSON.stringify({ item: { id: "r1" } }), { headers: { "Content-Type": "application/json" } }));
    await flush();
    expect(onAnswered).not.toHaveBeenCalled();
    expect(onUncertainChange).not.toHaveBeenCalled();
    expect(host.querySelector("[data-decision-done]")).toBeNull();
    expect(admission.current).toBe(true);
    expect(onBusyChange).toHaveBeenLastCalledWith(true);

    // Round 2 resolves: settles cleanly and keeps admission held until unmount.
    resolvers[1](new Response(JSON.stringify({ item: { id: "r2" } }), { headers: { "Content-Type": "application/json" } }));
    await flush();
    expect(onAnswered).toHaveBeenCalledTimes(1);
    expect(host.querySelector("[data-decision-done]")?.textContent).toBe(t("assistant-decisionrow.answer_recorded"));
    expect(admission.current).toBe(true);
    expect(onBusyChange).toHaveBeenLastCalledWith(true);

    // Unmount cleans up the settled lock so a shared parent admission cannot stay stuck.
    act(() => root.unmount());
    expect(admission.current).toBe(false);
    expect(onBusyChange).toHaveBeenLastCalledWith(false);
    expect(onUncertainChange).not.toHaveBeenCalled();
  });

  it("ignores stale rejection after unmount without clearing a newer owner's admission lock", async () => {
    let rejectReq!: (err: unknown) => void;
    vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        return new Promise<Response>((_resolve, reject) => { rejectReq = reject; });
      }
      return Promise.resolve(new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } }));
    }));

    const admission = { current: false };
    const onBusyChange = vi.fn();
    const onAnswered = vi.fn();
    const onUncertainChange = vi.fn();

    act(() => root.render(
      <DecisionReply
        id="reply-unmount"
        todo={makeTodo()}
        ask={ASK}
        target={{ conversation: "conv-main" }}
        admission={admission}
        onBusyChange={onBusyChange}
        onAnswered={onAnswered}
        onUncertainChange={onUncertainChange}
      />,
    ));

    await vi.dynamicImportSettled();
    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Pending before unmount");
    act(() => host.querySelector<HTMLButtonElement>('button[type="submit"]')!.click());
    expect(admission.current).toBe(true);

    act(() => root.unmount());
    expect(admission.current).toBe(false);
    expect(onBusyChange).toHaveBeenLastCalledWith(false);

    // Another action acquires the shared admission lock before the old request fails.
    admission.current = true;
    rejectReq(new TypeError("Failed to fetch"));
    await flush();

    expect(admission.current).toBe(true);
    expect(onAnswered).not.toHaveBeenCalled();
    expect(onUncertainChange).not.toHaveBeenCalled();
  });

  it("scrolls the textarea into view on focus and cancels pending rAF follow-up on blur", () => {
    const frames: FrameRequestCallback[] = [];
    vi.stubGlobal("requestAnimationFrame", vi.fn((cb: FrameRequestCallback) => {
      frames.push(cb);
      return frames.length;
    }));
    const cancelSpy = vi.fn();
    vi.stubGlobal("cancelAnimationFrame", cancelSpy);

    act(() => root.render(
      <DecisionReply
        id="reply-scroll"
        todo={makeTodo()}
        ask={ASK}
        target={{ conversation: "conv-main" }}
      />,
    ));

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    const scrollIntoView = vi.fn();
    textarea.scrollIntoView = scrollIntoView;

    act(() => {
      textarea.focus();
      textarea.dispatchEvent(new FocusEvent("focus", { bubbles: true }));
    });
    expect(scrollIntoView).toHaveBeenCalledWith({ block: "nearest" });
    expect(frames).toHaveLength(1);

    // While still focused, the post-paint rAF follow-up runs scrollIntoView once more.
    act(() => frames[0](16));
    expect(scrollIntoView).toHaveBeenCalledTimes(2);

    // Focusing again then blurring cancels the scheduled rAF follow-up.
    act(() => {
      textarea.blur();
      textarea.dispatchEvent(new FocusEvent("blur", { bubbles: true }));
    });
    act(() => {
      textarea.focus();
      textarea.dispatchEvent(new FocusEvent("focus", { bubbles: true }));
    });
    act(() => {
      textarea.blur();
      textarea.dispatchEvent(new FocusEvent("blur", { bubbles: true }));
    });
    expect(cancelSpy).toHaveBeenCalledWith(2);
  });

  it("adds border-box height, preserves scrollTop on long drafts, and skips 0px collapse during IME composition", () => {
    act(() => root.render(
      <DecisionReply
        id="reply-resize"
        todo={makeTodo()}
        ask={ASK}
        target={{ conversation: "conv-main" }}
      />,
    ));

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    let mockScrollHeight = 54;
    let mockClientHeight = 32;
    let mockOffsetHeight = 34; // 2px border
    Object.defineProperty(textarea, "scrollHeight", { configurable: true, get: () => mockScrollHeight });
    Object.defineProperty(textarea, "clientHeight", { configurable: true, get: () => mockClientHeight });
    Object.defineProperty(textarea, "offsetHeight", { configurable: true, get: () => mockOffsetHeight });

    // Border (2px) is added to scrollHeight (54px -> 56px).
    setTextarea(textarea, "Two lines\nof text");
    expect(textarea.style.height).toBe("56px");

    // Long draft past max height (112px) preserves scrollTop across measurement collapse.
    mockScrollHeight = 180;
    mockClientHeight = 110;
    mockOffsetHeight = 112;
    textarea.scrollTop = 42;
    setTextarea(textarea, "Line 1\nLine 2\nLine 3\nLine 4\nLine 5\nLine 6");
    expect(textarea.style.height).toBe("112px");
    expect(textarea.scrollTop).toBe(42);

    // During IME composition with content fitting inside clientHeight, height is never collapsed to 0px.
    mockScrollHeight = 40;
    mockClientHeight = 54;
    mockOffsetHeight = 56;
    const heightWrites: string[] = [];
    const origDesc = Object.getOwnPropertyDescriptor(CSSStyleDeclaration.prototype, "height");
    Object.defineProperty(textarea.style, "height", {
      configurable: true,
      get: () => origDesc?.get?.call(textarea.style) ?? "",
      set: (v: string) => {
        heightWrites.push(v);
        origDesc?.set?.call(textarea.style, v);
      },
    });

    act(() => { textarea.dispatchEvent(new Event("compositionstart", { bubbles: true })); });
    setTextarea(textarea, "nihon");
    expect(heightWrites).not.toContain("0px");

    // Once composition ends, normal measurement runs and resizes cleanly.
    act(() => { textarea.dispatchEvent(new Event("compositionend", { bubbles: true })); });
    expect(heightWrites).toContain("0px");
    expect(textarea.style.height).toBe("42px");
  });

  it("keeps reply draft and focus state when ask.asked_at re-renders with an equivalent RFC3339 timezone", () => {
    const baseAsk = { ...ASK, asked_at: "2026-12-30T10:00:00Z" };
    act(() => root.render(
      <DecisionReply
        id="reply-tz"
        todo={makeTodo()}
        ask={baseAsk}
        target={{ conversation: "conv-main" }}
        disabled={false}
      />,
    ));
    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    act(() => { textarea.dispatchEvent(new FocusEvent("focus", { bubbles: true })); });
    setTextarea(textarea, "Preserved across offset format");

    // Re-render same instant with +08:00 offset: roundKey must stay canonical so draft and UI state do not reset.
    act(() => root.render(
      <DecisionReply
        id="reply-tz"
        todo={makeTodo()}
        ask={{ ...baseAsk, asked_at: "2026-12-30T18:00:00.000+08:00" }}
        target={{ conversation: "conv-main" }}
        disabled={false}
      />,
    ));
    expect(host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")?.value).toBe("Preserved across offset format");
  });

  it("notes that custom replies on finding-drop cards go to the supervisor without dropping findings and hides image attach", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ item: {}, delivered: "none" }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    getState().features = ["decision_reply_images"];
    const dropAsk: TodoAsk = {
      ...ASK,
      options: [
        { label: "Keep investigating", leads_to: "continue" },
        { label: "Drop findings", leads_to: "close", drops_findings: ["finding_1"] },
      ],
    };

    act(() => root.render(
      <DecisionReply
        id="reply-finding-drop"
        todo={makeTodo()}
        ask={dropAsk}
        target={{ conversation: "conv-main" }}
        disabled={false}
      />,
    ));

    expect(host.querySelector("[data-finding-drop-reply-note]")?.textContent).toBe(t("assistant-decisionrow.finding_drop_reply_note"));
    expect(host.querySelector("[data-decision-reply-attach]")).toBeNull();

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Only update section 1 for now");
    act(() => { host.querySelector<HTMLFormElement>("[data-decision-reply]")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })); });
    await flush();

    expect(fetchMock.mock.calls.some(([url]) => String(url).includes("/assistant/conversations/conv-main/route"))).toBe(true);
    expect(host.querySelector("[data-decision-done]")?.textContent).toBe(t("assistant-brief.recorded_not_delivered"));
  });
});
