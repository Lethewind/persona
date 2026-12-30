import { describe, expect, it } from "vitest";
import { prepareChunkMarkdown, createStreamingMarkdownCache } from "./prefix-cache";
import { splitChunks } from "./chunks";

function assertStreamsIdentically(doc: string, opts: { lineBreaks: boolean; sharePreview: boolean }, step = 1) {
  const cache = createStreamingMarkdownCache();
  for (let i = 1; i <= doc.length; i += step) {
    const partial = doc.slice(0, i);
    const streaming = i < doc.length;
    const got = cache.prepareAndSplit(partial, { streaming, split: true, ...opts });
    const expectedMd = prepareChunkMarkdown(partial, streaming, opts.lineBreaks, opts.sharePreview);
    const expectedChunks = splitChunks(expectedMd);
    expect(got.md, `md mismatch at len=${i} (streaming=${streaming})`).toBe(expectedMd);
    expect(got.chunks, `chunks mismatch at len=${i} (streaming=${streaming})`).toEqual(expectedChunks);
  }
  // Final non-streaming pass at full length
  const finalGot = cache.prepareAndSplit(doc, { streaming: false, split: true, ...opts });
  const finalMd = prepareChunkMarkdown(doc, false, opts.lineBreaks, opts.sharePreview);
  expect(finalGot.md).toBe(finalMd);
  expect(finalGot.chunks).toEqual(splitChunks(finalMd));
}

describe("streaming markdown prefix cache", () => {
  it("matches uncached prepareChunkMarkdown + splitChunks char-by-char on multi-paragraph prose, code fences, and lists", () => {
    const doc = [
      "# Heading One",
      "",
      "First paragraph with **bold**, *italic*, and `inline code`.",
      "",
      "```ts",
      "const x = 1;",
      "console.log(x);",
      "```",
      "",
      "- item 1",
      "- item 2",
      "  continuation line",
      "",
      "Final paragraph with a [link](https://example.com) and ***strong emphasis***.",
    ].join("\n");
    assertStreamsIdentically(doc, { lineBreaks: false, sharePreview: false }, 1);
    assertStreamsIdentically(doc, { lineBreaks: true, sharePreview: false }, 2);
    assertStreamsIdentically(doc, { lineBreaks: false, sharePreview: true }, 3);
  });

  it("handles math blocks, blockquotes, tables, reference definitions, HTML blocks, and adjacent images identically", () => {
    const docs = [
      [
        "Intro paragraph.",
        "",
        "$$",
        "a^2 + b^2 = c^2",
        "$$",
        "",
        "After display math with \\(x + y\\) inline.",
      ].join("\n"),
      [
        "Paragraph one.",
        "",
        "> quote line 1",
        "> quote line 2",
        "",
        "| Col A | Col B |",
        "| --- | --- |",
        "| 1 | 2 |",
        "",
        "Paragraph after table.",
      ].join("\n"),
      [
        "Paragraph with [ref][1].",
        "",
        "Second paragraph.",
        "",
        "[1]: https://example.org",
      ].join("\n"),
      [
        "First block.",
        "",
        "![one](https://example.com/a.png)",
        "",
        "![two](https://example.com/b.png)",
        "",
        "Closing text.",
      ].join("\n"),
      [
        "Before HTML.",
        "",
        "<div>hello</div>",
        "",
        "After HTML.",
      ].join("\n"),
    ];
    for (const doc of docs) {
      assertStreamsIdentically(doc, { lineBreaks: false, sharePreview: false }, 2);
    }
  });

  it("reuses sealed prefix chunk objects across incremental tail appends and resets cleanly on divergence", () => {
    const cache = createStreamingMarkdownCache();
    const p1 = "First settled paragraph.\n\n";
    const p2 = "Second settled paragraph.\n\n";
    const first = cache.prepareAndSplit(p1 + p2 + "Tail start", { streaming: true, split: true, lineBreaks: false, sharePreview: false });
    const second = cache.prepareAndSplit(p1 + p2 + "Tail start growing", { streaming: true, split: true, lineBreaks: false, sharePreview: false });
    const third = cache.prepareAndSplit(p1 + p2 + "Tail start growing more", { streaming: true, split: true, lineBreaks: false, sharePreview: false });
    expect(first.chunks!.length).toBe(3);
    expect(second.chunks!.length).toBe(3);
    expect(third.chunks!.length).toBe(3);
    expect(second.chunks![0]).toEqual(first.chunks![0]);
    expect(second.chunks![1]).toEqual(first.chunks![1]);
    // Settled prefix chunk objects are reused by reference without reprocessing across cache hits
    expect(third.chunks![0]).toBe(second.chunks![0]);
    expect(third.chunks![1]).toBe(second.chunks![1]);
    expect(third.chunks![2].content).toContain("more");

    // Diverging prefix invalidates cleanly
    const diverged = cache.prepareAndSplit("Replaced first paragraph.\n\nTail", { streaming: false, split: true, lineBreaks: false, sharePreview: false });
    expect(diverged.chunks![0].content).toContain("Replaced");

    // split: false returns chunks: null
    const unsplit = cache.prepareAndSplit(p1 + "end", { streaming: true, split: false, lineBreaks: false, sharePreview: false });
    expect(unsplit.chunks).toBeNull();
    expect(unsplit.md).toBe(prepareChunkMarkdown(p1 + "end", true, false, false));

    cache.reset();
  });

  it("matches uncached prepareChunkMarkdown + splitChunks on all cross-boundary adversarial repros", () => {
    const repros = [
      // 1. Fenced * changes whole-string repairStreamingMarkdown single-* parity
      "```js\nconst a = 2 * 3;\n```\n\nNext paragraph with *unclosed italic",
      // 2. Fenced *** sets mixed=true in repairStreamingMarkdown
      "```js\n// *** divider\n```\n\nNext paragraph with **unclosed bold",
      // 3. Backtick in fence info string (fenceRun vs replyBreaks/splitCode divergence)
      "```foo`bar\nline\n```\n\nNext paragraph with *unclosed",
      // 4. Escaped backtick in prefix (repair.ts skips \`, splitCode does not)
      "Paragraph with \\`foo literal.\n\nNext paragraph with *unclosed italic",
      // 5. Mismatched backtick runs ``a`b` (even total count, unclosed `` run in splitCode)
      "Prefix with ``a`b` text.\n\nNext paragraph with `` and $x$ math",
      // 6. Escaped \$$ in prefix (escapeLoneDollars does not skip \$ before $$)
      "Cost is \\$$5 today.\n\nFormula $$a + b$$ end",
      // 7. Half-written "![ " stripped to whitespace by repairStreamingMarkdown
      "First settled paragraph.\n\n![ ",
      // 8. Half-written "![-" stripped to continuation marker "-" by repairStreamingMarkdown
      "First settled paragraph.\n\n![-",
      // 9. Half-written "[  indented](" stripped to indented line by repairStreamingMarkdown
      "First settled paragraph.\n\n[  indented](",
      // 10. Unclosed single backtick before and after a fence (even across fence, unclosed in each splitCode part)
      "before `open\n```\ncode\n```\nafter `close\n\nTail with ` and $x$ math",
      // 11. Unclosed 2-tick run before and after a fence
      "before ``open\n```\ncode\n```\nafter ``close\n\nTail with `` and $x$ math",
      // 12. Backtick inside 4-space indented code + prose backtick (repair.ts counts both, splitCode isolates indented)
      "    indented `tick\n\nprose `tick\n\nTail with ` and $x$ math",
      // 13. $$ before and after an inline code span (even if joined, odd per splitCode non-code part)
      "Before $$a `code` b$$ after.\n\nTail $$x + y$$ end",
      // 14. 4-space ~~~js fence inside a paragraph (ignored by fenceRun, opened and left unclosed by splitCode)
      "Paragraph line\n    ~~~js\nbody\n\nTail with $x$ and https://example.com",
      // 15. Single backtick inside 4-space indented code flips repairStreamingMarkdown outside-tick parity
      "    indented `tick\n\nSettled paragraph.\n\nTail with *unclosed italic",
    ];
    for (const doc of repros) {
      assertStreamsIdentically(doc, { lineBreaks: false, sharePreview: false }, 1);
      assertStreamsIdentically(doc, { lineBreaks: true, sharePreview: false }, 1);
    }
  });
});

describe("streaming markdown prefix cache with cross-block syntax in fences", () => {
  it("matches the uncached result char-by-char", () => {
    const fence = "```tsx\n<div>\n\n[key: string]: T\n</div>\n```";
    for (const doc of [
      `One.\n\n${fence}\n\nTwo.\n\n${fence}\n\nThree.\n\n<div>\n\nFour.`,
      `One.\n\n  \`\`\`\nloose\n  \`\`\`\n\nTwo.\n\n${fence}\n\nThree.`,
      `$$ x\n\n${fence}\n\nTwo.\n\nThree.`,
      `One.\n\n${fence}\n\nTwo.\n\n\`\`\` a\`b\n\nThree.`, // in doubt after a sealed fence
      `One.\n\n${fence}\n\n\\[\nx`, // ends inside math
    ]) {
      assertStreamsIdentically(doc, { lineBreaks: false, sharePreview: false });
      assertStreamsIdentically(doc, { lineBreaks: true, sharePreview: false }, 3);
    }
  });
});
