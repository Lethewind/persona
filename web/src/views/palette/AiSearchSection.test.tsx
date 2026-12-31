// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AiSearchDriver, AiSearchHeaderControls, AiSearchResultsPanel, type PaletteAiSearchState } from "./AiSearchSection";
import type { Machine, Session } from "../../lib/types";
import { PALETTE_TYPE } from "./palette-type";
import { useState } from "react";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (body: unknown) =>
  Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const EMPTY_CONVERSATIONS: Session[] = [];

describe("AiSearchSection", () => {
  const machines: Machine[] = [{ id: "m1", name: "Work Mac", online: true } as Machine];
  const sessions: Session[] = [
    {
      machine_id: "m1",
      session_id: "s-chat",
      title: "Private chat server key",
      space_name: "Chat",
      cwd: "/code/chat",
      status: "idle",
      state: "idle",
      updated_at: "2026-12-06T09:00:00Z",
    } as Session,
  ];

  function Harness({ query, onOpenInSplit }: { query: string; onOpenInSplit: (mid: string, sid: string) => void }) {
    const [ai, setAi] = useState<PaletteAiSearchState | null>(null);
    return (
      <div>
        <AiSearchDriver
          open
          enabled
          query={query}
          sessions={sessions}
          assistantConversations={EMPTY_CONVERSATIONS}
          machines={machines}
          preferTab={false}
          onChange={setAi}
        />
        {ai && <AiSearchHeaderControls ai={ai} hasQuery={query.trim().length > 0} />}
        {ai && (
          <AiSearchResultsPanel
            ai={ai}
            sessions={sessions}
            assistantConversations={EMPTY_CONVERSATIONS}
            machines={machines}
            preferTab={false}
            onOpenRoute={() => {}}
            onOpenInSplit={onOpenInSplit}
            resolveConversationRoute={(s) => ({ name: "persona", sid: s.session_id })}
          />
        )}
      </div>
    );
  }

  it("never auto-triggers AI search while typing, only runs on explicit click, prioritizes fast models, and honors server exclusions", async () => {
    const postCalls: Record<string, unknown>[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://127.0.0.1");
        if (url.pathname.endsWith("/assistant/ai-search/models")) {
          return json({
            models: [
              { id: "claude-opus", label: "Claude Opus", provider: "anthropic", model: "claude-opus-4" },
              { id: "gem-flash", label: "Gemini Flash", provider: "env", model: "gemini-2.5-flash" },
              { id: "ds-flash", label: "DeepSeek Chat", provider: "env", model: "deepseek-chat", default: true },
            ],
            default_model_id: "ds-flash",
            blocked_families: ["opus"],
          });
        }
        if (url.pathname.endsWith("/assistant/ai-search")) {
          postCalls.push(JSON.parse(String(init?.body ?? "{}")));
          return json({
            engine: "llm",
            model_id: "ds-flash",
            model_label: "DeepSeek Chat",
            took_ms: 420,
            matches: [
              { id: "s:m1/s-chat", machine_id: "m1", session_id: "s-chat", score: 0.95, confidence: 95, reason: "Matches chat server key" },
            ],
          });
        }
        return json({});
      }),
    );

    const openSplit = vi.fn();
    await act(async () => {
      root.render(<Harness query="chat server" onOpenInSplit={openSplit} />);
    });
    await flush();

    // Typing a query must NOT fire POST /assistant/ai-search.
    expect(postCalls).toHaveLength(0);
    expect(host.querySelector("[data-ai-search-panel]")).toBeNull();

    // Model pill must show the fastest default model (DeepSeek Chat) and exclude blocked families.
    const modelBtn = host.querySelector<HTMLButtonElement>("[data-ai-search-model-btn]")!;
    expect(modelBtn.textContent).toContain("DeepSeek Chat");
    expect(modelBtn.textContent).not.toMatch(/opus/i);

    // Explicit click on AI Search trigger fires exactly 1 request with DeepSeek model_id.
    const trigger = host.querySelector<HTMLButtonElement>("[data-ai-search-trigger]")!;
    await act(async () => {
      trigger.click();
    });
    await flush();

    expect(postCalls).toHaveLength(1);
    expect(postCalls[0]?.model_id).toBe("ds-flash");
    expect(postCalls[0]?.allow_fallback).toBeUndefined();
    expect(postCalls[0]?.query).toBe("chat server");

    // Result panel displays hit, reason, confidence, and open-in-split action.
    const hit = host.querySelector('[data-ai-search-hit="s:m1/s-chat"]')!;
    expect(hit.textContent).toContain("Private chat server key");
    expect(hit.textContent).toContain("Matches chat server key");
    expect(hit.textContent).toContain("95%");
    // a result row reads at the palette's row size (13 px), as every other palette row, with no half or 14 px sizes
    expect(hit.querySelector("[data-ai-search-title]")?.className).toContain(PALETTE_TYPE.row);
    expect(host.innerHTML).not.toMatch(/\btext-(?:sm|xs|base)\b|text-\[[\d.]+px\]/);

    const splitBtn = host.querySelector<HTMLButtonElement>('[data-ai-search-open-split="s:m1/s-chat"]')!;
    await act(async () => {
      splitBtn.click();
    });
    expect(openSplit).toHaveBeenCalledWith("m1", "s-chat");
  });
});
