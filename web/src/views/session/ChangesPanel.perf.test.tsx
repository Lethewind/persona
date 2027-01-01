// @vitest-environment jsdom
// The Changes panel draws again on every streamed word of the running chat, on a folder's toggle and on each step of the
// tree's width. None of these changes an edit, so none may compute line diffs again.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";

const CWD = "/work/demo";
const holder = vi.hoisted(() => ({ diffs: 0 }));
vi.mock("../../lib/diff-lines", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/diff-lines")>();
  return { ...actual, diffLines: (...args: Parameters<typeof actual.diffLines>) => { holder.diffs++; return actual.diffLines(...args); } };
});

import { closePanel, openPanel, usePanel } from "../../lib/panel";
import { getState } from "../../lib/store";
import { publishTranscript, unpublishTranscript } from "../chat/transcript-share";
import type { Transcript } from "../chat/useTranscript";
import { ChangesPanel } from "./ChangesPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const owner = {};
let sequence = 0;
let host: HTMLDivElement;
let root: Root;

function item(partial: Partial<Item>): Item {
  sequence += 1;
  return { id: `i${sequence}#0`, seq: sequence, role: "assistant", kind: "text", ts: new Date(sequence * 1000).toISOString(), ...partial } as Item;
}
function edit(id: string, file: string, before: string, after: string): Item[] {
  return [
    item({ id: `${id}#0`, kind: "tool_use", tool_name: "Edit", tool_use_id: `call-${id}`, tool_input: { file_path: `${CWD}/${file}`, old_string: before, new_string: after } }),
    item({ role: "user", kind: "tool_result", tool_use_id: `call-${id}`, text: "ok" }),
  ];
}
function publish(items: Item[], streaming = "") {
  const tr = { items, streaming, firstRead: true, error: "", hasMore: false, loadingEarlier: false } as Transcript;
  act(() => publishTranscript(owner, "m", "s", tr));
}
function Harness() {
  const current = usePanel();
  return current?.kind === "changes" ? <ChangesPanel mid="m" sid="s" opened={current} onClose={closePanel} /> : null;
}
/** The line diffs a step computes. */
function diffsOf(step: () => void): number {
  holder.diffs = 0;
  step();
  return holder.diffs;
}
const files = () => [...host.querySelectorAll<HTMLElement>("[data-change-file]")].map((row) => row.textContent);
const folder = () => host.querySelector<HTMLElement>("nav button[aria-expanded]")!;
const splitter = () => host.querySelector<HTMLElement>('[role="separator"]')!;

beforeEach(() => {
  sequence = 0;
  localStorage.clear();
  Object.assign(getState(), { sessions: { m: [{ machine_id: "m", session_id: "s", cwd: CWD }] } });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => closePanel());
  act(() => root.unmount());
  unpublishTranscript(owner, "m", "s");
  host.remove();
});

it("computes line diffs again for a new item or another exchange, not for a streamed word, a folder or the tree's width", () => {
  const earlier = [item({ role: "user", text: "before" }), ...edit("e0", "src/old.ts", "0", "1")];
  const first = [...earlier, item({ role: "user", text: "go" }), ...edit("e1", "src/a.ts", "one\ntwo", "one\n2"), ...edit("e2", "src/b.ts", "x", "y\nz")];
  publish(first);
  expect(diffsOf(() => act(() => {
    openPanel({ kind: "changes", mid: "m", sid: "s" });
    root.render(<Harness />);
  }))).toBe(2);
  expect(files()).toEqual(["a.ts+1 -1", "b.ts+2 -1"]);
  const drawn = host.innerHTML;

  expect(diffsOf(() => publish(first, "Now the"))).toBe(0);
  expect(diffsOf(() => publish(first, "Now the tests"))).toBe(0);
  expect(host.innerHTML).toBe(drawn);

  expect(diffsOf(() => act(() => folder().click()))).toBe(0);
  expect(files()).toEqual([]);
  expect(diffsOf(() => act(() => folder().click()))).toBe(0);
  expect(host.innerHTML).toBe(drawn);

  const width = Number(splitter().getAttribute("aria-valuenow"));
  expect(diffsOf(() => act(() => { splitter().dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true })); }))).toBe(0);
  expect(Number(splitter().getAttribute("aria-valuenow"))).toBeGreaterThan(width);

  const more = [...first, ...edit("e3", "src/a.ts", "three", "3")];
  expect(diffsOf(() => publish(more))).toBe(3);
  expect(files()).toEqual(["a.ts+2 -2", "b.ts+2 -1"]);
  expect(host.querySelectorAll("[data-change-id]")).toHaveLength(2);

  // an edit of the earlier exchange, opened from the chat: the items are the same, the list is another
  expect(diffsOf(() => act(() => openPanel({ kind: "changes", mid: "m", sid: "s", at: { path: `${CWD}/src/old.ts`, call: "call-e0" } })))).toBe(1);
  expect(files()).toEqual(["old.ts+1 -1"]);
});
