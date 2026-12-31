// @vitest-environment jsdom
// Picking lines of a diff for a comment: which lines are marked and where the comment box opens, in one column and side
// by side; that a pick goes to the state store of the moment, not the one it began in; and that a pick or a key typed
// in the comment box draws no other row again.
import { act as flush, useMemo } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { UIAction, UIItem } from "../../lib/extension-ui";
import type { NativeLocal } from "./native-state";

const drawn = vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  g.matchMedia = (q: string) => ({ matches: q.includes("min-width"), addEventListener() {}, removeEventListener() {} });
  return { lines: [] as string[] };
});
// a line's text is cut into pieces once each time its row is drawn
vi.mock("../../lib/code-review", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/code-review")>();
  return {
    ...real,
    overlay: (...a: Parameters<typeof real.overlay>) => {
      drawn.lines.push(a[1]);
      return real.overlay(...a);
    },
  };
});

import { DiffView, ReviewProvider } from "./DiffReview";
import { useReview } from "./review-context";

type Mode = "unified" | "split";
type Values = Record<string, string> | undefined;
const COMMENT: UIAction = { id: "comment" };
// no language and no file extension: nothing is highlighted later, so rows are drawn for picks and keys only
const file = (path: string, name = ""): UIItem => ({
  type: "diff",
  path,
  status: "modified",
  comment: COMMENT,
  hunks: [{
    old_start: 1,
    new_start: 1,
    lines: [" one", "-two", "+two new", " three", "-four", "-five", "+four new", " six", " seven"].map((l) => l + name),
  }],
});

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  localStorage.clear();
  drawn.lines = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  flush(() => root.unmount());
  host.remove();
});

const num = (side: string, n: number, path = "a") => {
  const el = host.querySelector<HTMLElement>(`[data-diff-path="${path}"] [data-ln="${side}"][data-n="${n}"]`);
  if (!el) throw new Error(`no ${side} line ${n}`);
  return el;
};
const down = (el: Element, shiftKey = false) => flush(() => void el.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, button: 0, shiftKey })));
const over = (from: Element, to: Element) => flush(() => void from.dispatchEvent(new MouseEvent("mouseout", { bubbles: true, relatedTarget: to })));
const up = () => flush(() => void document.dispatchEvent(new MouseEvent("mouseup", { bubbles: true })));
const box = () => host.querySelector("textarea");
const type = (text: string) =>
  flush(() => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box(), text);
    box()!.dispatchEvent(new Event("input", { bubbles: true }));
  });

/** The numbers marked, and the text of the lines marked. */
const marked = () => ({
  numbers: [...host.querySelectorAll<HTMLElement>("[data-ln]")].filter((e) => e.classList.contains("bg-accent-tint")).map((e) => `${e.dataset.ln} ${e.dataset.n}`),
  lines: [...host.querySelectorAll<HTMLElement>("[data-ln]")].map((e) => e.parentElement!).filter((e, i, all) => all.indexOf(e) === i && e.classList.contains("bg-accent-tint/60")).map((e) => e.lastElementChild!.textContent),
});
/** The numbers of the row the comment box is under. */
const boxUnder = () => [...box()!.closest(".sticky")!.previousElementSibling!.querySelectorAll<HTMLElement>("[data-ln]")].map((e) => `${e.dataset.ln} ${e.dataset.n}`);

/** Diffs over the provider's store as a session review keeps them: a new store object whenever anything in it changes. */
function Stored({ item, act }: { item: UIItem; act: (a: UIAction, v?: Record<string, string>) => void }) {
  const { transient } = useReview();
  const store = useMemo<NativeLocal>(
    () => ({
      get: (name) => transient.get(`${item.path}:${name}`),
      set: (name, value) => transient.set(`${item.path}:${name}`, value),
      clear: (name) => transient.set(`${item.path}:${name}`, undefined),
    }),
    [transient, item.path],
  );
  return <DiffView item={item} act={act} busy="" stateStore={store} />;
}
function mount(mode: Mode, items: UIItem[], sent: Values[] = []) {
  localStorage.setItem("persona.diff.mode", mode);
  const act = (_: UIAction, v?: Record<string, string>) => void sent.push(v);
  const fetch = async () => null;
  flush(() =>
    root.render(
      <ReviewProvider view={null} page="p" fetch={fetch}>
        {items.map((it) => <Stored key={it.path} item={it} act={act} />)}
      </ReviewProvider>,
    ),
  );
}
const send = () => {
  type("why?");
  flush(() => [...host.querySelectorAll("button")].find((b) => /^(评论|Comment)$/.test(b.textContent ?? ""))!.click());
};

describe.each<Mode>(["unified", "split"])("picking lines, %s", (mode) => {
  const A = file("a");

  it("marks the new lines dragged over, up and down, and comments on them", () => {
    const sent: Values[] = [];
    mount(mode, [A], sent);
    down(num("new", 3));
    expect(marked()).toEqual({ numbers: ["new 3"], lines: ["three"] });
    expect(box()).toBeNull();
    over(num("new", 3), num("new", 5));
    expect(marked()).toEqual({ numbers: ["new 3", "new 4", "new 5"], lines: ["three", "four new", "six"] });
    over(num("new", 5), num("new", 2));
    expect(marked()).toEqual({ numbers: ["new 2", "new 3"], lines: ["two new", "three"] });
    expect(box()).toBeNull();
    up();
    expect(boxUnder()).toContain("new 3");
    // the press is over: a line passed now is not picked
    over(num("new", 3), num("new", 6));
    expect(marked().numbers).toEqual(["new 2", "new 3"]);
    send();
    expect(sent).toEqual([{ path: "a", side: "new", start_line: "2", line: "3", body: "why?" }]);
  });

  it("marks only the removed lines of a range on the old side", () => {
    const sent: Values[] = [];
    mount(mode, [A], sent);
    down(num("old", 2));
    over(num("old", 2), num("old", 5));
    expect(marked()).toEqual({ numbers: ["old 2", "old 4", "old 5"], lines: ["two", "four", "five"] });
    up();
    expect(boxUnder()).toContain("old 5");
    send();
    expect(sent).toEqual([{ path: "a", side: "old", start_line: "2", line: "5", body: "why?" }]);
  });

  it("extends the pick to a line pressed with shift, and the box goes with it", () => {
    const sent: Values[] = [];
    mount(mode, [A], sent);
    down(num("new", 2));
    up();
    expect(marked()).toEqual({ numbers: ["new 2"], lines: ["two new"] });
    expect(boxUnder()).toContain("new 2");
    down(num("new", 5), true);
    up();
    expect(marked()).toEqual({ numbers: ["new 2", "new 3", "new 4", "new 5"], lines: ["two new", "three", "four new", "six"] });
    expect(boxUnder()).toContain("new 5");
    expect(host.querySelectorAll("textarea")).toHaveLength(1);
    send();
    expect(sent).toEqual([{ path: "a", side: "new", start_line: "2", line: "5", body: "why?" }]);
  });

  it("puts each step of a pick in the store it has by then", () => {
    localStorage.setItem("persona.diff.mode", mode);
    // each store starts with what the one before held, and keeps what is written to it to itself
    const stores: Map<string, unknown>[] = [];
    const next = () => {
      const m = new Map(stores.at(-1));
      stores.push(m);
      const store: NativeLocal = { get: <T,>(k: string) => m.get(k) as T | undefined, set: (k, v) => void m.set(k, v), clear: (k) => void m.delete(k) };
      flush(() => root.render(<DiffView item={A} act={() => {}} busy="" stateStore={store} />));
    };
    next();
    down(num("new", 3));
    next();
    over(num("new", 3), num("new", 4));
    next();
    up();
    next();
    expect(stores.map((m) => m.get("pick") ?? null)).toEqual([
      { side: "new", line: 3 },
      { side: "new", start_line: 3, line: 4 },
      { side: "new", start_line: 3, line: 4 },
      { side: "new", start_line: 3, line: 4 },
    ]);
    expect(stores.map((m) => m.get("box") ?? null)).toEqual([null, null, { side: "new", start_line: 3, line: 4 }, { side: "new", start_line: 3, line: 4 }]);
    expect(marked().numbers).toEqual(["new 3", "new 4"]);
    expect(boxUnder()).toContain("new 4");
    // and a line pressed with shift, which sets both at once
    down(num("new", 5), true);
    expect(stores.map((m) => (m.get("box") as { line: number } | undefined)?.line)).toEqual([undefined, undefined, 4, 5]);
    expect(stores.map((m) => (m.get("pick") as { line: number }).line)).toEqual([3, 4, 4, 5]);
  });

  it("draws again only the rows a pick changes, in no other file, and none for a key typed", () => {
    mount(mode, [A, file("b", " of b")]);
    /** The lines drawn by one step. */
    const during = (step: () => void) => {
      drawn.lines = [];
      step();
      return drawn.lines;
    };
    // side by side, a row draws both its sides
    const row = (old: string, nw: string) => (mode === "split" ? [old, nw] : [nw]);
    expect(during(() => down(num("new", 3)))).toEqual(row("three", "three"));
    expect(during(() => over(num("new", 3), num("new", 4)))).toEqual(row("four", "four new"));
    expect(during(() => over(num("new", 4), num("new", 5)))).toEqual(row("six", "six"));
    expect(during(() => over(num("new", 5), num("new", 4)))).toEqual(row("six", "six"));
    expect(during(up)).toEqual([]);
    expect(during(() => type("w"))).toEqual([]);
    expect(during(() => type("why?"))).toEqual([]);
    expect(box()!.value).toBe("why?");
  });
});
