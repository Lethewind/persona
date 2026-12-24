// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it } from "vitest";
import { ShimmerBand } from "../../ui/atoms";
import { TurnStatusVerb } from "./TurnStatusCapsuleBody";

const css = readFileSync(join(__dirname, "../../styles.css"), "utf8");
const keyframes = (name: string) => new RegExp(`@keyframes ${name}\\{((?:[^{}]*\\{[^}]*\\})*)\\}`).exec(css)?.[1] ?? "";
const shift = (name: string) => [...keyframes(name).matchAll(/translateX\((-?[\d.]+)%\)/g)].map((m) => Number(m[1]));

it("keeps the label's own color to paint the running chat labels", () => {
  const label = [...css.matchAll(/\.chat-shimmer(?::not\(\.absolute\))? \{([^}]+)\}/g)].map((m) => m[1]).join(";");
  expect(label).toContain("overflow: hidden");
  expect(label).not.toMatch(/transparent|animation|background/);
  expect(css).toMatch(/\.chat-shimmer-band \{[^}]*color: color-mix\(in srgb, currentColor 42%, var\(--ink\)\)/);
});

// Anything but a transform (or opacity) here restyles the page 60 times a second for as long as an agent works.
it("moves the light with transforms only", () => {
  for (const name of ["chat-shimmer-band", "chat-shimmer-hold"]) {
    const props = [...keyframes(name).matchAll(/([\w-]+):/g)].map((m) => m[1]);
    expect(props, name).toEqual(["transform", "transform"]);
  }
});

it("holds the bright copy still over the label while the band moves", () => {
  const band = shift("chat-shimmer-band"), copy = shift("chat-shimmer-hold");
  // the band is four labels wide, its copy one: in label widths the two always add up to nothing
  expect(band.map((x, i) => (x / 100) * 4 + copy[i] / 100)).toEqual([0, 0]);
  // and one round moves the light by a whole period of the mask (half the band), so it starts over unseen
  expect(band[1] - band[0]).toBe(50);
});

it("draws the bright copy outside the text that is read, found and copied", () => {
  expect(renderToStaticMarkup(<ShimmerBand text="Thinking" />)).toBe('<span aria-hidden="true" class="chat-shimmer-band" data-text="Thinking"></span>');
  const host = document.createElement("div");
  host.innerHTML = renderToStaticMarkup(<TurnStatusVerb label="Running tests" />);
  expect(host.textContent).toBe("Running tests");
  expect(host.querySelector<HTMLElement>(".chat-shimmer > .chat-shimmer-band")?.dataset.text).toBe("Running tests");
  host.innerHTML = renderToStaticMarkup(<TurnStatusVerb label="Done" shimmer={false} />);
  expect(host.querySelector(".chat-shimmer-band")).toBeNull();
});
