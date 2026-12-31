// @vitest-environment jsdom
import { act } from "react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { recording } from "./module";
import { RecordingTranscript } from "./RecordingTranscript";
import { recordingView, type RecordingView } from "./recording-view";
import type { DetailSpeakers } from "./speakers";

// The lines drawn: each one that is not a bookmark marks the knowledge base query, when there is one.
const drawn = vi.hoisted(() => [] as string[]);
vi.mock("../../views/knowledge/KBParts", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../views/knowledge/KBParts")>();
  return { ...real, Marked: (props: { text: string; query: string }) => { drawn.push(props.text); return real.Marked(props); } };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;
const jump = vi.fn();
const rec = recordingView("recordings", { bookmarks: [{ at: 4, label: "Review" }] }, [
  { start: 2, end: 3, text: "First literal (x)" }, { start: 2, end: 3, text: "Second literal (X)" },
])!;
const meeting = () => recordingView("recordings", { complete: true, bookmarks: [{ at: 4, label: "Budget review" }] }, [
  { start: 0, end: 2, text: "Before lunch", speaker: "s1" }, { start: 2, end: 4, text: "The budget first", speaker: "s1" },
  { start: 6, end: 8, text: "No numbers yet", speaker: "s2" }, { start: 8, end: 10, text: "Budget or no budget", speaker: "s2" },
])!;
const speakers: DetailSpeakers = {
  rev: 1, state: "ready", reason: "unknown", quality: "ok", people: [{ id: "s1" }, { id: "s2" }], candidates: [], spans: [], covered: [], trimmed: false,
};
function display(value: RecordingView, query?: string, highlighted = "", by?: DetailSpeakers) {
  act(() => root.render(<RecordingTranscript recordingId="meeting" rec={value} query={query} highlighted={highlighted} onJump={jump} speakers={by} />));
}
function find() {
  act(() => button("Review transcript").click());
  return host.querySelector<HTMLInputElement>('input[type="search"]')!;
}
const enter = (input: HTMLInputElement, shiftKey = false) => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", shiftKey, bubbles: true }));
/** The marks by line, the lit lines, what is announced and whether there is a match to step to. */
const shown = () => ({
  marks: Object.fromEntries([...host.querySelectorAll("li[id]")].filter(li => li.querySelector("mark"))
    .map(li => [li.id, [...li.querySelectorAll("mark")].map(el => el.textContent)])),
  lit: [...host.querySelectorAll("li.bg-accent-tint")].map(li => li.id),
  status: host.querySelector('[role="status"]')?.textContent,
  steps: !button("Previous match").disabled && !button("Next match").disabled,
});
const BUDGET = { "recording-line-2": ["budget"], "recording-bookmark-4": ["Budget"], "recording-line-8": ["Budget", "budget"] };
function button(label: string) {
  return [...host.querySelectorAll("button")].find(el => (el.getAttribute("aria-label") || el.textContent?.trim()) === label)!;
}
function type(input: HTMLInputElement, text: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}
beforeEach(async () => {
  await initI18n("en", recording.locales!);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  jump.mockReset();
  drawn.length = 0;
});
afterEach(() => { act(() => root.unmount()); host.remove(); vi.restoreAllMocks(); });

it("reviews duplicate-time segments, keeps citations reachable, and restores focus and KB highlights on Escape", () => {
  display(rec, "literal");
  expect(host.querySelectorAll("strong")).toHaveLength(2);
  act(() => button("Review transcript").click());
  const input = host.querySelector<HTMLInputElement>('input[type="search"]')!;
  expect(document.activeElement).toBe(input);
  act(() => type(input, "(x)"));
  expect([...host.querySelectorAll("mark")].map(el => el.textContent)).toEqual(["(x)", "(X)"]);
  const ids = [...host.querySelectorAll("li[id]")].map(el => el.id);
  for (const shiftKey of [false, false, false, true]) {
    act(() => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", shiftKey, bubbles: true })));
  }
  expect(jump.mock.calls.map(([id]) => id)).toEqual([ids[0], ids[1], ids[0], ids[1]]);
  act(() => button("Bookmarks").click());
  const bookmark = host.querySelector<HTMLButtonElement>('ol[aria-label="Transcript bookmarks"] button')!;
  act(() => bookmark.click());
  expect(jump).toHaveBeenLastCalledWith(ids[2]);
  expect(host.querySelectorAll("li[id]")).toHaveLength(3);
  act(() => type(input, "not present"));
  expect(button("Next match").disabled).toBe(true);
  expect(host.querySelector('[role="status"]')?.textContent).toBe("No matching lines");
  act(() => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  expect(host.querySelector("input")).toBeNull();
  expect(document.activeElement).toBe(button("Review transcript"));
  expect(host.querySelectorAll("strong")).toHaveLength(2);
});

it("does not display or search expired speech even when retained metadata comes with stale segments", () => {
  display({ ...rec, trimmedAt: "2026-11-01T12:00:00Z" });
  act(() => button("Review transcript").click());
  const input = host.querySelector<HTMLInputElement>("input")!;
  act(() => type(input, "literal"));
  expect(host.querySelector('[role="status"]')?.textContent).toBe("No matching lines");
  expect(host.querySelectorAll("li[id]")).toHaveLength(1);
  expect(host.textContent).not.toContain("First literal");
  expect(host.textContent).toContain("Review");
});

// Inside act a flushSync draws the key alone, as when the next key comes before the marks: they are drawn as act ends.
it("shows a typed key with its count and buttons before its marks", () => {
  display(meeting());
  const input = find();
  act(() => {
    flushSync(() => type(input, "budget"));
    expect(input.value).toBe("budget");
    expect(shown()).toEqual({ marks: {}, lit: [], status: "Matching lines: 3", steps: true });
    flushSync(() => button("Next match").click());
    expect(jump).toHaveBeenLastCalledWith("recording-line-2");
  });
  expect(shown()).toEqual({ marks: BUDGET, lit: ["recording-line-2"], status: "1 of 3", steps: true });
  // Another key: the count is never the one of the text before.
  act(() => {
    flushSync(() => type(input, "budgets"));
    expect(shown()).toMatchObject({ status: "No matching lines", steps: false });
  });
});

it.each([["flat", undefined], ["grouped by speaker", speakers]])("ends on the marks of the whole word when keys outrun them, %s", (_, by) => {
  display(meeting(), undefined, "", by);
  expect(host.querySelectorAll("[data-speaker-group]")).toHaveLength(by ? 2 : 0);
  const input = find();
  act(() => { for (const n of [1, 2, 3, 4, 5, 6]) flushSync(() => type(input, "budget".slice(0, n))); });
  expect(shown()).toEqual({ marks: BUDGET, lit: [], status: "Matching lines: 3", steps: true });
  act(() => { for (const text of ["budge", "budgets"]) flushSync(() => type(input, text)); });
  expect(shown()).toEqual({ marks: {}, lit: [], status: "No matching lines", steps: false });
});

it("steps through the matches of the text as typed when Enter comes before their marks", () => {
  display(meeting());
  const input = find();
  act(() => type(input, "b"));
  const before = shown().marks;
  expect(Object.keys(before)[0]).toBe("recording-line-0");
  act(() => {
    flushSync(() => type(input, "budget"));
    for (const shiftKey of [false, false, true, true]) flushSync(() => enter(input, shiftKey));
    expect(shown().marks).toEqual(before);
  });
  expect(jump.mock.calls.map(([id]) => id)).toEqual(["recording-line-2", "recording-bookmark-4", "recording-line-2", "recording-line-8"]);
  expect(shown()).toEqual({ marks: BUDGET, lit: ["recording-line-8"], status: "3 of 3", steps: true });
});

it("leaves no marks when the box is cleared or closed before they are drawn", () => {
  display(meeting());
  let input = find();
  const none = { marks: {}, lit: [], status: undefined, steps: false };
  act(() => type(input, "b"));
  expect(host.querySelectorAll("mark").length).toBeGreaterThan(0);
  act(() => {
    flushSync(() => type(input, "budget"));
    flushSync(() => type(input, ""));
    expect(host.querySelectorAll('mark, [role="status"]')).toHaveLength(0);
  });
  expect(shown()).toEqual(none);
  act(() => type(input, "b"));
  act(() => {
    flushSync(() => type(input, "budget"));
    flushSync(() => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    expect(host.querySelectorAll("mark, input")).toHaveLength(0);
  });
  expect(host.querySelectorAll("mark, input")).toHaveLength(0);
  input = find();
  expect(input.value).toBe("");
  expect(shown()).toEqual(none);
});

it.each([["flat", undefined], ["grouped by speaker", speakers]])("draws again only the lines that change, %s", (_, by) => {
  const redrawn = (change: () => void) => { drawn.length = 0; change(); return [...drawn]; };
  expect(redrawn(() => display(meeting(), "budget", "", by))).toHaveLength(4);
  expect(redrawn(() => display(meeting(), "budget", "recording-line-2", by))).toEqual(["The budget first"]);
  expect(host.querySelector("li.bg-accent-tint")?.id).toBe("recording-line-2");
  expect(redrawn(() => display(meeting(), "budget", "", by && { ...by }))).toEqual(["The budget first"]);
  // The detail read again: new objects, the same words.
  expect(redrawn(() => display(meeting(), "budget", "", by && { ...by }))).toEqual([]);
  const input = find();
  expect(redrawn(() => act(() => type(input, "not present")))).toEqual([]);
});
