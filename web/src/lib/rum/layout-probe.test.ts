// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { pageCounts, probeLayout, ruleCounts, sheetCount } from "./layout-probe";

afterEach(() => {
  document.head.innerHTML = "";
  document.body.innerHTML = "";
});

describe("the layout probe", () => {
  it("counts every rule, nested ones too, and the ones with :has()", () => {
    const style = document.createElement("style");
    style.textContent = ".a { color: red } .b:has(> .c) { color: blue } @media (min-width: 1px) { .d { color: green } .e:has(.f) { color: gray } }";
    document.head.append(style);
    expect(ruleCounts(document)).toEqual({ sheets: 1, rules: 5, has_rules: 2 });
    expect(sheetCount(document)).toBe(1);
  });

  it("counts the page's elements and reads no text", () => {
    document.body.innerHTML = "<main><p>secret words</p><span></span></main>";
    const counts = pageCounts(document);
    expect(counts.elements).toBe(document.getElementsByTagName("*").length);
    expect(Object.values(counts).every((v) => typeof v === "number")).toBe(true);
  });

  it("puts the composer back as it was after measuring it, and leaves no box behind", () => {
    document.body.innerHTML = '<main><div id="holder" style="min-height: 5px"><textarea style="height: 48px"></textarea></div></main>';
    const el = document.querySelector("textarea")!;
    const elements = document.getElementsByTagName("*").length;
    let t = 0;
    const got = probeLayout(document, () => (t += 0.25), true);
    expect(got.layout_us).toBe(250);
    expect(got.style_us).toBe(250);
    expect(got.composer_us).toBe(250);
    expect(el.style.height).toBe("48px");
    expect(document.getElementById("holder")!.style.minHeight).toBe("5px");
    expect(el.scrollTop).toBe(0);
    expect(document.getElementsByTagName("*").length).toBe(elements);
  });

  it("skips the composer when not asked or when no chat's box is on the page", () => {
    document.body.innerHTML = "<main><textarea></textarea></main>";
    expect(probeLayout(document, () => 0, false).composer_us).toBeUndefined();
    document.body.innerHTML = "<div></div>";
    expect(probeLayout(document, () => 0, true).composer_us).toBeUndefined();
  });
});
