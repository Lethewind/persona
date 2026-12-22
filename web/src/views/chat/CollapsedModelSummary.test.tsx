// @vitest-environment jsdom
// #26163: the collapsed Composer capsule shows a compact engine · model (+ effort) summary so the active model is
// visible in SidePanel / split / narrow viewports without expanding the composer. The summary is read-only, truncates
// long names with a full-detail tooltip, and is omitted when no model is known.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { CollapsedModelSummary, collapsedModelParts } from "./CollapsedModelSummary";
import type { PillSetup } from "../../lib/session-models";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const view = (over: Partial<PillSetup> = {}): PillSetup => ({
  engine: "claude",
  provider: "claude-code",
  model: "claude-opus-5-5",
  ...over,
});

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  root.unmount();
  host.remove();
});

function render(v: PillSetup) {
  act(() => root.render(<CollapsedModelSummary view={v} />));
}

describe("collapsedModelParts", () => {
  it("says the running variant effort once in the summary and tooltip", () => {
    const parts = collapsedModelParts({ engine: "agy", provider: "agy", model: "Gemini 4 Neon High", effort: "high" });
    expect(parts?.text).toMatch(/Gemini 4 Neon$/);
    expect(parts?.effort).toBe("High");
    expect(parts?.title.match(/High/g)).toHaveLength(1);
  });

  it("joins the engine display name and the short model name, with effort", () => {
    // PillSetup.model is already the resolved display name (pillView/assistantPillView humanize catalog/ids).
    const parts = collapsedModelParts(view({ engine: "codex", model: "GPT-5.5", effort: "high" }));
    expect(parts).not.toBeNull();
    expect(parts!.text).toBe("Codex · GPT-5.5");
    expect(parts!.effort).toBe("High");
    // the tooltip carries the engine, provider, full model and effort
    expect(parts!.title).toContain("GPT-5.5");
    expect(parts!.title).toContain("claude-code");
    expect(parts!.title).toContain("High");
  });

  it("shortens a bracketed qualifier but keeps the full name in the title", () => {
    const parts = collapsedModelParts(view({ model: "Gemini 4 Neon High (beta)" }));
    expect(parts!.text).toBe("Claude Code · Gemini 4 Neon High");
    expect(parts!.title).toContain("Gemini 4 Neon High (beta)");
  });

  it("returns null when no model is known (missing-model fallback)", () => {
    expect(collapsedModelParts(view({ model: "  " }))).toBeNull();
    expect(collapsedModelParts(view({ model: undefined }))).toBeNull();
  });

  it("uses the runtime engine label when the engine mark has no display name", () => {
    const parts = collapsedModelParts(view({ engine: "agy", engineLabel: "Antigravity", model: "gemini-4-neon" }));
    expect(parts!.text.startsWith("Antigravity")).toBe(true);
  });
});

describe("CollapsedModelSummary", () => {
  it("renders the compact mark with the full tooltip and truncation class", () => {
    render(view({ model: "Gemini 4 Neon High (beta)", effort: "high" }));
    const mark = host.querySelector("[data-collapsed-model]") as HTMLElement;
    expect(mark).not.toBeNull();
    expect(mark.getAttribute("title")).toContain("Gemini 4 Neon High (beta)");
    expect(mark.textContent).toContain("Gemini 4 Neon High");
    expect(mark.querySelector(".truncate")).not.toBeNull();
  });

  it("renders nothing for an unknown model", () => {
    render(view({ model: undefined }));
    expect(host.querySelector("[data-collapsed-model]")).toBeNull();
  });
});
