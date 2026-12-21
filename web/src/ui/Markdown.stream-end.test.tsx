// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { linkHref } from "../lib/link-more";
import { Markdown, MermaidDiagram } from "./Markdown";
import { loadReplyImages } from "./reply-images-lazy";

vi.mock("./Mermaid", () => ({ MermaidBlock: ({ code }: { code: string }) => <figure>{code}</figure> }));

const motion = vi.hoisted(() => ({ on: true }));
vi.mock("./stream/motion", async (orig) => ({
  ...(await orig<typeof import("./stream/motion")>()),
  useReplyMotion: () => motion.on,
}));

// Each react-markdown call is one parse, whether StreamChunk draws it directly or the finished-block cache calls it.
const parses = vi.hoisted(() => ({ texts: [] as string[] }));
vi.mock("react-markdown", async (orig) => {
  const real = await orig<typeof import("react-markdown")>();
  return {
    ...real,
    default: (options: Parameters<typeof real.default>[0]) => {
      parses.texts.push(typeof options.children === "string" ? options.children : "");
      return real.default(options);
    },
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("Markdown stream completion", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    motion.on = true;
    parses.texts.length = 0;
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  it("does not reparse sealed chunks when the reply settles", async () => {
    const text = ["First paragraph.", "Second paragraph.", "Third paragraph.", "Final paragraph."].join("\n\n");
    await act(async () => root.render(<Markdown text={text} streaming />));
    expect(parses.texts).toEqual(["First paragraph.\n\n", "Second paragraph.\n\n", "Third paragraph.\n\n", "Final paragraph."]);

    parses.texts.length = 0;
    await act(async () => root.render(<Markdown text={text} />));
    expect(parses.texts).toEqual(["Final paragraph."]);
  });

  it("still reparses every faded chunk when reply motion turns off during streaming", async () => {
    const text = ["First paragraph.", "Second paragraph.", "Final paragraph."].join("\n\n");
    await act(async () => root.render(<Markdown text={text} streaming />));
    expect(host.querySelector(".stream-word")).not.toBeNull();

    parses.texts.length = 0;
    motion.on = false;
    await act(async () => root.render(<Markdown text={text} streaming compact />));
    expect(parses.texts).toEqual(["First paragraph.\n\n", "Second paragraph.\n\n", "Final paragraph."]);
    expect(host.querySelector(".stream-word")).toBeNull();
  });

  it("keeps later paragraphs and hydrated blocks mounted when the reply settles", async () => {
    await MermaidDiagram.preload();
    const text = [
      "Opening paragraph.",
      "Paragraph halfway through the reply.",
      "- A list item\n- Another list item",
      "```js\nconst count = 2;\n```",
      "```mermaid\ngraph TD; A-->B\n```",
      "Final paragraph.",
    ].join("\n\n");

    await act(async () => root.render(<Markdown text={text} streaming skipFade />));
    const visibleBlocks = () => Array.from(host.querySelectorAll(".prose-j > :is(p, ul, figure, [data-code-block])"));
    const blocks = visibleBlocks();
    expect(blocks.map((block) => (block.querySelector("pre") ?? block).textContent?.trim())).toEqual([
      "Opening paragraph.",
      "Paragraph halfway through the reply.",
      "A list item\nAnother list item",
      "const count = 2;",
      "graph TD; A-->B",
      "Final paragraph.",
    ]);

    await act(async () => root.render(<Markdown text={text} skipFade />));
    const settled = visibleBlocks();
    expect(settled).toHaveLength(blocks.length);
    settled.forEach((block, index) => expect(block).toBe(blocks[index]));
  });

  it.each([
    ["reference", "See [the guide][guide].\n\n> [guide]: https://example.com/guide", "the guide"],
    ["multiline reference", "See [the guide][example guide].\n\n[example\nguide]: https://example.com/guide", "the guide"],
    ["footnote", "See the footnote.[^note]\n\n[^note]: A detail.", "1"],
  ])("keeps document-wide %s resolution through settlement", async (_name, text, label) => {
    await act(async () => root.render(<Markdown text={text} streaming skipFade />));
    await act(async () => root.render(<Markdown text={text} skipFade />));
    expect(host.querySelector("a")?.textContent).toBe(label);
  });

  it.each([
    ["quote", "> [guide]: /guide", "guide", "/guide"],
    ["list", "- [guide]: https://example.com/guide", "guide", "https://example.com/guide"],
    ["multiline label", "[guide\nbook]: https://example.com/book", "guide book", "https://example.com/book"],
  ])("resolves a %s definition from a distant paragraph of an oversized reply", async (_, definition, label, url) => {
    const text = [`See [the guide][${label}].`, "Long paragraph. ".repeat(4100), definition].join("\n\n");
    await act(async () => root.render(<Markdown text={text} virtualSessionKey="chat" virtualSegmentKey="reply" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    const link = host.querySelector("a");
    expect(link?.textContent).toBe("the guide");
    // The ordinary link policy still decides which relative destinations can be opened.
    expect(link?.getAttribute("href")).toBe(linkHref(url) ?? null);
  });

  it("renders repeated footnote references and a single notes section in a finished oversized chat reply", async () => {
    const text = ["First[^note].", "Long paragraph. ".repeat(4100), "Again[^note].", "[^note]: Shared detail."].join("\n\n");
    await act(async () => root.render(<Markdown text={text} virtualSessionKey="chat" virtualSegmentKey="reply" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(host.querySelectorAll("sup a")).toHaveLength(2);
    expect(host.querySelectorAll("[data-footnotes]")).toHaveLength(1);
    expect(host.querySelector("[data-footnotes]")?.textContent).toContain("Shared detail.");
  });

  it("keeps pictures in adjacent Markdown paragraphs in one run", async () => {
    await loadReplyImages();
    const text = [
      "Introduction.",
      "![First image](https://example.com/one.png)",
      "![Second image](https://example.com/two.png)",
      "Conclusion.",
    ].join("\n\n");
    act(() => root.render(<Markdown text={text} streaming skipFade />));
    const first = host.querySelectorAll("[data-reply-images]");
    expect(first).toHaveLength(1);
    await act(async () => root.render(<Markdown text={text} skipFade />));
    expect(host.querySelectorAll("[data-reply-images]")).toHaveLength(1);
    expect(host.querySelector("[data-reply-images]")).toBe(first[0]);
  });
});
