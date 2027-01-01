// @vitest-environment jsdom
// A file's code is drawn line by line, up to thousands of them: going to the next match, picking a line or the page
// drawing again draws the content of the lines that changed only, and every line keeps its marks and its highlighting.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { UIItem } from "../../lib/extension-ui";
import { t } from "../../i18n";
import { CodeView } from "./CodeViews";

// each line is one highlighted token that tells when it is read: once per draw of the line's content, or more
const code = vi.hoisted(() => ({ ready: true, read: new Set<number>() }));
vi.mock("../../lib/code-view", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/code-view")>()),
  useHighlighter: () => code.ready,
  highlightLines: (text: string) => text.split("\n").map((line, i) => [{ cls: "hljs-a", get text() { return code.read.add(i), line; } }]),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const TEXT = "a cat\nb\ncat cat\nc\nthe cat\nd";

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  code.ready = true;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  draw();
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const draw = (text = TEXT) => act(() => root.render(<CodeView item={{ type: "code", path: "a.ts", text } as UIItem} act={() => {}} busy="" />));
const press = (label: string) => act(() => host.querySelector<HTMLElement>(`button[aria-label="${label}"]`)!.click());
const type = (text: string) =>
  act(() => {
    const input = host.querySelector("input")!;
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
const find = (text: string) => (press(t("extensions-review.find")), type(text));
/** The lines whose content a step drew. */
const drawn = (step: () => void) => (code.read.clear(), step(), [...code.read].sort());
/** Each line as drawn: [found], [[the one gone to]], the rest as it is. */
const lines = () =>
  [...host.querySelectorAll("[data-code-line]")].map((line) =>
    [...line.childNodes].map((p) => (p.nodeName !== "MARK" ? p.textContent : (p as Element).className.includes("bg-orange/60") ? `[[${p.textContent}]]` : `[${p.textContent}]`)).join(""),
  );
const pieces = (highlighted: string) => host.querySelectorAll(`[data-code-line] > ${highlighted}`).length;

describe("CodeView draws the lines that changed", () => {
  it("draws the two lines the next match leaves and reaches", () => {
    find("cat");
    expect(lines()).toEqual(["a [[cat]]", "b", "[cat] [cat]", "c", "the [cat]", "d"]);
    expect(drawn(() => press(t("extensions-review.next_found")))).toEqual([0, 2]);
    expect(lines()).toEqual(["a [cat]", "b", "[[cat]] [[cat]]", "c", "the [cat]", "d"]);
    expect(pieces(":not(.hljs-a)")).toBe(0);
    expect(drawn(() => press(t("extensions-review.prev_found")))).toEqual([0, 2]);
    expect(lines()).toEqual(["a [[cat]]", "b", "[cat] [cat]", "c", "the [cat]", "d"]);
  });

  it("draws no line's content for a pick or a draw of the page", () => {
    find("cat");
    const before = lines();
    expect(drawn(() => press(t("extensions-review.pick_line", { n: 4 })))).toEqual([]);
    expect([...host.querySelectorAll(".bg-accent-tint")].map((row) => row.textContent)).toEqual(["4c"]);
    expect(drawn(() => draw())).toEqual([]);
    expect(drawn(() => (press(t("extensions-review.wrap")), press(t("extensions-review.wrap"))))).toEqual([]);
    expect(lines()).toEqual(before);
  });

  it("draws the lines a find key finds or loses", () => {
    expect(drawn(() => press(t("extensions-review.find")))).toEqual([]);
    type("cat");
    expect(drawn(() => type("ca"))).toEqual([0, 2, 4]);
    expect(lines()).toEqual(["a [[ca]]t", "b", "[ca]t [ca]t", "c", "the [ca]t", "d"]);
    expect(drawn(() => type("the"))).toEqual([0, 2, 4]);
    expect(lines()).toEqual(["a cat", "b", "cat cat", "c", "[[the]] cat", "d"]);
  });

  it("draws a line whose text changed, and every line when the highlighting comes", () => {
    code.ready = false;
    draw();
    draw(TEXT.replace("b", "a dog"));
    expect(lines()).toEqual(["a cat", "a dog", "cat cat", "c", "the cat", "d"]);
    expect(pieces(".hljs-a")).toBe(0);
    code.ready = true;
    expect(drawn(() => draw())).toEqual([0, 1, 2, 3, 4, 5]);
    expect(lines()).toEqual(TEXT.split("\n"));
    expect(pieces(".hljs-a")).toBe(6);
    draw(TEXT.replace("b", "a dog"));
    expect(lines()).toEqual(["a cat", "a dog", "cat cat", "c", "the cat", "d"]);
  });
});
