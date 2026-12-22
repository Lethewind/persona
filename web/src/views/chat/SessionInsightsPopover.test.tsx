// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { COMPACT_FEATURE } from "../../lib/compaction";
import { setRoute } from "../../lib/feed";
import { clearRateHistories, emptyRateHistory, recordTokens, saveRateHistory } from "../../lib/token-rate";
import { SESSION_INSIGHTS_LAB_KEY } from "../../lib/session-insights-lab";
import { formatTokens } from "../../lib/tokens";
import type { Item, Session } from "../../lib/types";
import { ContextMeter } from "./ContextMeter";
import { SessionInsightsPopover } from "./SessionInsightsPopover";

const mocks = vi.hoisted(() => ({
  features: [] as string[],
  api: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) => select({ ...real.getState(), features: mocks.features }),
  };
});

vi.mock("../../lib/api", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/api")>(),
  api: (...args: unknown[]) => mocks.api(...args),
}));

vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../ui/atoms")>(),
  toast: (...args: unknown[]) => mocks.toast(...args),
}));

const baseSession: Session = {
  machine_id: "m1",
  session_id: "s1",
  title: "Session",
  cwd: "/code",
  status: "idle",
  agent: "claude",
  context_tokens: 78_000,
  context_window: 200_000,
};

const sampleItems: Item[] = [
  { id: "u1", seq: 1, role: "user", kind: "text", ts: "2026-11-20T10:00:00Z", text: "hello" },
  {
    id: "a1",
    seq: 2,
    role: "assistant",
    kind: "text",
    ts: "2026-11-20T10:00:14Z",
    usage: [
      { model: "claude-opus-4-5", in: 1000, out: 500, cache_read: 8000, cache_write: 1000 },
      { model: "claude-sonnet-4-5", in: 500, out: 300, cache_read: 2000, cache_write: 200 },
    ],
  },
];

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  (globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  mocks.features = [];
  mocks.api.mockReset().mockResolvedValue({});
  mocks.toast.mockReset();
  clearRateHistories();
});

afterEach(async () => {
  await act(async () => {
    root.unmount();
  });
  host.remove();
  setRoute("s1", null);
  clearRateHistories();
});

async function mount(node: React.ReactNode) {
  await act(async () => {
    root.render(node);
  });
}

async function waitForPopover(): Promise<HTMLElement> {
  for (let i = 0; i < 30; i++) {
    const el = document.querySelector<HTMLElement>("[data-session-insights]");
    if (el) return el;
    await act(async () => {
      await new Promise((r) => setTimeout(r, 10));
    });
  }
  throw new Error("SessionInsightsPopover did not mount");
}

describe("ContextMeter + lazy SessionInsightsPopover", () => {
  it("shows the agy window in the dialog, then just current context when the capacity disappears", async () => {
    const agy = { ...baseSession, agent: "agy", model: "gemini-4-neon-high", context_tokens: 262_144, context_window: 1_048_576 };
    await mount(<ContextMeter session={agy} items={sampleItems} />);
    await act(async () => host.querySelector("button")!.click());
    const dialog = await waitForPopover();
    const section = () => dialog.querySelector("[data-insights-context]");
    expect(section()?.querySelector('[role="progressbar"]')?.getAttribute("aria-valuenow")).toBe("25");
    expect(section()?.textContent).toContain(t("context.summary", { used: 25, left: 75 }));

    await mount(<ContextMeter session={{ ...agy, model: "custom", context_window: 0 }} items={sampleItems} />);
    expect(section()?.textContent).toContain(t("context.current_tokens", { tokens: formatTokens(agy.context_tokens) }));
    expect(section()?.textContent).not.toMatch(/%|\//);
    expect(section()?.querySelector('[role="progressbar"]')).toBeNull();
    expect(dialog.querySelector("[data-insights-tokens]")?.textContent).toContain("13.5K");
  });
  it("opens the lazy popover on click and displays context, tokens, cache hit rate, multi-model, and speed", async () => {
    let h = emptyRateHistory();
    h = recordTokens(h, { turn: "t1", tokens: 40, at: 1000, now: 1000 });
    h = recordTokens(h, { turn: "t1", tokens: 100, at: 3000, now: 3000 });
    h = recordTokens(h, { turn: "t1", tokens: 220, at: 5000, now: 5000 });
    h = recordTokens(h, { turn: "t1", tokens: 340, at: 7000, now: 7000 }); // 240 tok / 4s = 60 tok/s
    saveRateHistory("m1/s1", h);

    const onCompact = vi.fn();
    await mount(<ContextMeter session={baseSession} items={sampleItems} onCompact={onCompact} />);

    // Popover is not in DOM before clicking
    expect(document.querySelector("[data-session-insights]")).toBeNull();

    const trigger = host.querySelector("button")!;
    await act(async () => {
      trigger.click();
    });
    const dialog = await waitForPopover();
    expect(dialog.querySelector("[data-insights-context]")?.textContent).toContain("39%");
    expect(dialog!.querySelector("[data-insights-input]")?.textContent).toBe("1.5K");
    expect(dialog!.querySelector("[data-insights-output]")?.textContent).toBe("800");
    expect(dialog!.querySelector("[data-insights-cache-read]")?.textContent).toBe("10K");
    expect(dialog!.querySelector("[data-insights-cache-write]")?.textContent).toBe("1.2K");
    expect(dialog!.querySelector("[data-insights-cache-hit]")?.textContent).toContain("78.7%");
    expect(dialog!.querySelector("[data-insights-models]")?.textContent).toContain("Opus 4.5");
    expect(dialog!.querySelector("[data-insights-models]")?.textContent).toContain("Sonnet 4.5");
    expect(dialog!.querySelector("[data-insights-duration]")?.textContent).toBeTruthy();
    expect(dialog!.querySelector("[data-insights-speed-latest]")?.textContent).toContain("60 tok/s");
    expect(dialog!.querySelector("[data-insights-speed-avg]")?.textContent).toContain("60 tok/s");
    expect(dialog!.querySelector("[data-insights-speed-peak]")?.textContent).toContain("60 tok/s");

    // Clicking /compact calls onCompact and closes the popover
    const compactBtn = dialog!.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    expect(compactBtn).not.toBeNull();
    expect(compactBtn.textContent).toContain("/compact");
    await act(async () => {
      compactBtn.click();
    });
    expect(onCompact).toHaveBeenCalledTimes(1);
    expect(document.querySelector("[data-session-insights]")).toBeNull();
  });

  it("renders token-only pill when context_window is unknown and honestly omits unavailable sections", async () => {
    const noWindow: Session = {
      ...baseSession,
      context_tokens: undefined,
      context_window: undefined,
      source_kind: "antigravity",
    };
    const noCacheItems: Item[] = [
      { id: "a1", seq: 1, role: "assistant", kind: "text", usage: [{ model: "gpt-5.4-codex", in: 3000, out: 1200 }] },
    ];

    await mount(<ContextMeter session={noWindow} items={noCacheItems} />);
    const trigger = host.querySelector("button")!;
    expect(trigger.textContent).toContain("4.2K tok");
    expect(host.querySelector('[role="progressbar"]')).toBeNull();

    await act(async () => {
      trigger.click();
    });
    const dialog = await waitForPopover();
    expect(dialog.querySelector("[data-insights-context]")).toBeNull();
    expect(dialog.querySelector("[data-insights-cache-read]")).toBeNull();
    expect(dialog.querySelector("[data-insights-cache-hit]")).toBeNull();
    expect(dialog.querySelector("[data-insights-performance]")).toBeNull();
    // Runtime session with source_kind does not offer /compact
    expect(dialog.querySelector("[data-insights-compact]")).toBeNull();
    expect(dialog.querySelector("[data-insights-model-single]")?.textContent).toContain("5.4 Codex");
  });

  it("triggers assistant compaction endpoint when hub supports assistant_compact", async () => {
    mocks.features = [COMPACT_FEATURE];
    const events: CustomEvent[] = [];
    const onEvent = (e: Event) => events.push(e as CustomEvent);
    window.addEventListener("persona:compact-requested", onEvent);

    const anchor = { current: host };
    const onClose = vi.fn();
    try {
      await mount(
        <SessionInsightsPopover
          anchor={anchor}
          session={{ ...baseSession, assistant: true }}
          items={sampleItems}
          assistant
          onClose={onClose}
          breakdown={{
            source: "exact",
            system_and_rules: 8000,
            tools_and_mcp: 12000,
            conversation: 28000,
            tool_outputs: 30000,
            free: 122000,
            auto_compact_threshold: 160000,
          }}
          ttftMs={350}
        />,
      );

      const dialog = document.querySelector("[data-session-insights]")!;
      expect(dialog.querySelector("[data-insights-stacked-bar]")).not.toBeNull();
      expect(dialog.querySelector('[data-breakdown-segment="system_and_rules"]')).not.toBeNull();
      expect(dialog.querySelector('[data-breakdown-segment="tools_and_mcp"]')).not.toBeNull();
      expect(dialog.querySelector('[data-breakdown-segment="conversation"]')).not.toBeNull();
      expect(dialog.querySelector('[data-breakdown-segment="tool_outputs"]')).not.toBeNull();
      expect(dialog.querySelector("[data-breakdown-compact-marker]")).not.toBeNull();
      expect(dialog.querySelector('[data-breakdown-source="exact"]')).not.toBeNull();
      expect(dialog.querySelector('[data-breakdown-top-consumer="tool_outputs"]')).not.toBeNull();
      expect(dialog.querySelector("[data-insights-ttft]")?.textContent).toContain("350 ms");
      expect(dialog.querySelector("[data-insights-speed-latest]")?.textContent).toBe("57.1 tok/s");
      expect(dialog.querySelector("[data-insights-speed-peak]")).toBeNull();

      const compactBtn = dialog.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
      expect(compactBtn).not.toBeNull();
      expect(compactBtn.disabled).toBe(false);

      await act(async () => {
        compactBtn.click();
      });

      expect(mocks.api).toHaveBeenCalledWith("/assistant/conversations/s1/compact", {
        method: "POST",
        json: { machine_id: "m1" },
      });
      expect(events).toHaveLength(1);
      expect(events[0].detail).toEqual({ mid: "m1", sid: "s1" });
      expect(onClose).toHaveBeenCalledTimes(1);
    } finally {
      window.removeEventListener("persona:compact-requested", onEvent);
    }
  });

  it("hides assistant compact action when hub feature is absent and disables while compacting", async () => {
    const anchor = { current: host };
    await mount(
      <SessionInsightsPopover
        anchor={anchor}
        session={{ ...baseSession, assistant: true }}
        assistant
        onClose={() => {}}
      />,
    );
    expect(document.querySelector("[data-insights-compact]")).toBeNull();

    mocks.features = [COMPACT_FEATURE];
    await mount(
      <SessionInsightsPopover
        anchor={anchor}
        session={{ ...baseSession, assistant: true, compaction: { state: "running", started_at: "2026-11-20T10:00:00Z" } }}
        assistant
        onClose={() => {}}
      />,
    );
    const btn = document.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    expect(btn).not.toBeNull();
    expect(btn.disabled).toBe(true);
  });

  it("closes on Escape key and close button", async () => {
    await mount(<ContextMeter session={baseSession} items={sampleItems} />);
    const trigger = host.querySelector("button")!;
    await act(async () => {
      trigger.click();
    });
    await waitForPopover();
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(document.querySelector("[data-session-insights]")).toBeNull();

    await act(async () => {
      trigger.click();
    });
    const dialog = await waitForPopover();
    await act(async () => {
      dialog.querySelector<HTMLButtonElement>("[data-insights-close]")!.click();
    });
    expect(document.querySelector("[data-session-insights]")).toBeNull();
  });

  it("hides /compact when a task route is active or compactBlocked is set", async () => {
    const anchor = { current: host };
    const onCompact = vi.fn();

    setRoute("s1", "todo-1");
    await mount(
      <SessionInsightsPopover anchor={anchor} session={baseSession} items={sampleItems} onCompact={onCompact} onClose={() => {}} />,
    );
    expect(document.querySelector("[data-insights-compact]")).toBeNull();

    await act(async () => setRoute("s1", null));
    await mount(
      <SessionInsightsPopover anchor={anchor} session={baseSession} items={sampleItems} onCompact={onCompact} compactBlocked onClose={() => {}} />,
    );
    expect(document.querySelector("[data-insights-compact]")).toBeNull();
  });

  it("toasts and keeps popover open when onCompact resolves false or assistant compaction fails", async () => {
    const anchor = { current: host };
    const onClose = vi.fn();
    const onCompact = vi.fn().mockResolvedValue(false);

    await mount(
      <SessionInsightsPopover anchor={anchor} session={baseSession} items={sampleItems} onCompact={onCompact} onClose={onClose} />,
    );
    const btn = document.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    await act(async () => {
      btn.click();
    });
    expect(onCompact).toHaveBeenCalledTimes(1);
    expect(mocks.toast).toHaveBeenCalledWith(expect.any(String), "error");
    expect(onClose).not.toHaveBeenCalled();
    expect(document.querySelector("[data-session-insights]")).not.toBeNull();

    mocks.toast.mockReset();
    mocks.features = [COMPACT_FEATURE];
    mocks.api.mockRejectedValueOnce(new Error("busy"));
    await mount(
      <SessionInsightsPopover anchor={anchor} session={{ ...baseSession, assistant: true }} assistant onClose={onClose} />,
    );
    const asstBtn = document.querySelector<HTMLButtonElement>("[data-insights-compact]")!;
    await act(async () => {
      asstBtn.click();
    });
    expect(mocks.toast).toHaveBeenCalledWith(expect.any(String), "error");
    expect(onClose).not.toHaveBeenCalled();
  });

  it("renders separate rows when the same model has both normal and fast speed usage", async () => {
    const anchor = { current: host };
    const dualSpeedItems: Item[] = [
      {
        id: "a1",
        seq: 1,
        role: "assistant",
        kind: "text",
        usage: [
          { model: "claude-opus-4-5", in: 2000, out: 1000 },
          { model: "claude-opus-4-5", fast: true, in: 1000, out: 500 },
        ],
      },
    ];
    await mount(
      <SessionInsightsPopover anchor={anchor} session={baseSession} items={dualSpeedItems} onClose={() => {}} />,
    );
    const rows = [...document.querySelectorAll("[data-insights-models] li")].map((li) => li.textContent ?? "");
    expect(rows).toHaveLength(2);
    expect(rows[0]).toContain("Opus 4.5");
    expect(rows[0]).not.toContain("Fast");
    expect(rows[1]).toContain("Opus 4.5");
    expect(rows[1]).toContain("Fast");
  });

  it("displays identical cumulative totals in the ContextMeter pill and popover when subagent report fields move in opposite directions", async () => {
    const noWindow: Session = { ...baseSession, context_tokens: undefined, context_window: undefined };
    const reportItems: Item[] = [
      {
        id: "1",
        seq: 1,
        role: "assistant",
        kind: "text",
        usage: [{ id: "sub-1", model: "claude-opus-4-5", in: 1200, out: 400 }],
      },
      {
        id: "2",
        seq: 2,
        role: "assistant",
        kind: "text",
        usage: [{ id: "sub-1", model: "claude-opus-4-5", in: 900, out: 700 }],
      },
    ];
    await mount(<ContextMeter session={noWindow} items={reportItems} />);
    const trigger = host.querySelector("button")!;
    expect(trigger.textContent).toContain("1.9K tok");

    await act(async () => {
      trigger.click();
    });
    const dialog = await waitForPopover();
    expect(dialog.querySelector("[data-insights-tokens]")?.textContent).toContain("1.9K");
    expect(dialog.querySelector("[data-insights-input]")?.textContent).toBe("1.2K");
    expect(dialog.querySelector("[data-insights-output]")?.textContent).toBe("700");
  });

  it("renders an estimated agy breakdown with labeled turn rates and observed TTFT", async () => {
    const anchor = { current: host };
    const sessionWithBreakdown: Session = {
      ...baseSession,
      agent: "agy",
      context_tokens: 100_000,
      context_window: 200_000,
      context_breakdown: {
        source: "estimated",
        system_and_rules: 15_000,
        tools_and_mcp: 10_000,
        conversation: 25_000,
        tool_outputs: 50_000,
        free: 100_000,
        auto_compact_threshold: 160_000,
      },
    };
    const itemsWithTtft: Item[] = [
      { id: "u1", seq: 1, role: "user", kind: "text", ts: "2026-11-20T10:00:00Z", text: "go" },
      { id: "a1", seq: 2, role: "assistant", kind: "text", ts: "2026-11-20T10:00:08Z", ttft_ms: 1450, usage: [{ out: 320 }] },
    ];
    await mount(
      <SessionInsightsPopover anchor={anchor} session={sessionWithBreakdown} items={itemsWithTtft} onClose={() => {}} />,
    );
    const dialog = document.querySelector("[data-session-insights]")!;
    expect(dialog.querySelector('[data-insights-stacked-bar] [data-breakdown-segment="tools_and_mcp"]')).not.toBeNull();
    expect(dialog.querySelector('[data-breakdown-source="estimated"]')?.textContent).toContain("~");
    expect(dialog.querySelector('[data-breakdown-row="turns_and_outputs"]')?.textContent).toContain("~75K");
    expect(dialog.querySelector('[data-breakdown-row="free"]')?.textContent).toContain("100K");
    expect(dialog.querySelector("[data-breakdown-auto-compact]")?.textContent).toContain("160K");
    expect(dialog.querySelector('[data-breakdown-top-consumer="turns_and_outputs"]')?.textContent).toContain("75%");
    expect(dialog.querySelector("[data-insights-ttft]")?.textContent).toBe("1.45 s");
    expect(dialog.querySelector("[data-insights-speed-latest]")?.textContent).toBe("40 tok/s");
    expect(dialog.querySelector("[data-insights-speed-avg]")?.textContent).toBe("40 tok/s");
    expect(dialog.querySelector("[data-insights-speed-latest]")?.previousElementSibling?.textContent).toBe("最近实测轮次速率");
    expect(dialog.querySelector("[data-insights-speed-peak]")).toBeNull();
  });

  it("preserves observed 0 ms TTFT in the performance section", async () => {
    const anchor = { current: host };
    await mount(
      <SessionInsightsPopover
        anchor={anchor}
        session={baseSession}
        items={[{ id: "a1", seq: 1, role: "assistant", kind: "text", ttft_ms: 0 }]}
        onClose={() => {}}
      />,
    );
    expect(document.querySelector("[data-insights-ttft]")?.textContent).toBe("0 ms");
  });

  it("widens to 440px on desktop, pins Compact context in the top header before scrollable metrics, and optimizes grids", async () => {
    const prevWidth = Object.getOwnPropertyDescriptor(document.documentElement, "clientWidth");
    Object.defineProperty(document.documentElement, "clientWidth", { configurable: true, value: 1280 });
    try {
      let h = emptyRateHistory();
      h = recordTokens(h, { turn: "t1", tokens: 40, at: 1000, now: 1000 });
      h = recordTokens(h, { turn: "t1", tokens: 100, at: 3000, now: 3000 });
      h = recordTokens(h, { turn: "t1", tokens: 220, at: 5000, now: 5000 });
      h = recordTokens(h, { turn: "t1", tokens: 340, at: 7000, now: 7000 });

      const anchor = { current: host };
      await mount(
        <SessionInsightsPopover
          anchor={anchor}
          session={baseSession}
          items={sampleItems}
          onCompact={vi.fn()}
          rateHistory={h}
          ttftMs={420}
          onClose={() => {}}
        />,
      );

      const dialog = document.querySelector<HTMLElement>("[data-session-insights]")!;
      const header = dialog.querySelector<HTMLElement>("[data-insights-header]")!;
      const body = dialog.querySelector<HTMLElement>("[data-insights-body]")!;
      const compactBtn = dialog.querySelector<HTMLButtonElement>("[data-insights-compact]")!;

      expect(dialog.style.width).toBe("440px");
      expect(dialog.className).toContain("flex-col");
      expect(header.className).toContain("shrink-0");
      expect(body.className).toContain("overflow-y-auto");
      expect(header.contains(compactBtn)).toBe(true);
      expect(body.contains(compactBtn)).toBe(false);
      expect(compactBtn.compareDocumentPosition(body) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

      // 4 token tiles use a 4-column row on wide desktop cards
      const tokenGrid = dialog.querySelector("[data-insights-tokens] dl")!;
      expect(tokenGrid.className).toContain("grid-cols-4");

      // 5 performance metrics split 2 (span 3) + 3 (span 2) on a 6-track grid with no orphan cell
      const perfGrid = dialog.querySelector<HTMLElement>("[data-insights-performance] dl")!;
      expect(perfGrid.style.gridTemplateColumns).toBe("repeat(6, minmax(0, 1fr))");
      expect(perfGrid.children).toHaveLength(5);

      // 3 streaming performance metrics (no duration or ttft) use a single 3-column row
      await mount(
        <SessionInsightsPopover
          anchor={anchor}
          session={baseSession}
          items={[]}
          onCompact={vi.fn()}
          rateHistory={h}
          onClose={() => {}}
        />,
      );
      const threePerfGrid = document.querySelector<HTMLElement>("[data-insights-performance] dl")!;
      expect(threePerfGrid.className).toContain("grid-cols-3");
      expect(threePerfGrid.children).toHaveLength(3);
    } finally {
      if (prevWidth) Object.defineProperty(document.documentElement, "clientWidth", prevWidth);
      else delete (document.documentElement as unknown as Record<string, unknown>).clientWidth;
    }
  });

  it("clamps popover width to narrow viewports and keeps Compact context pinned at the top without orphan grid cells", async () => {
    const prevWidth = Object.getOwnPropertyDescriptor(document.documentElement, "clientWidth");
    Object.defineProperty(document.documentElement, "clientWidth", { configurable: true, value: 360 });
    try {
      let h = emptyRateHistory();
      h = recordTokens(h, { turn: "t1", tokens: 40, at: 1000, now: 1000 });
      h = recordTokens(h, { turn: "t1", tokens: 100, at: 3000, now: 3000 });
      h = recordTokens(h, { turn: "t1", tokens: 220, at: 5000, now: 5000 });
      h = recordTokens(h, { turn: "t1", tokens: 340, at: 7000, now: 7000 });

      const anchor = { current: host };
      await mount(
        <SessionInsightsPopover
          anchor={anchor}
          session={baseSession}
          items={sampleItems}
          onCompact={vi.fn()}
          rateHistory={h}
          onClose={() => {}}
        />,
      );

      const dialog = document.querySelector<HTMLElement>("[data-session-insights]")!;
      const header = dialog.querySelector<HTMLElement>("[data-insights-header]")!;
      const body = dialog.querySelector<HTMLElement>("[data-insights-body]")!;
      const compactBtn = dialog.querySelector<HTMLButtonElement>("[data-insights-compact]")!;

      // 360px viewport minus 16px margin = 344px
      expect(dialog.style.width).toBe("344px");
      expect(header.contains(compactBtn)).toBe(true);
      expect(body.contains(compactBtn)).toBe(false);
      expect(compactBtn.className).toContain("w-full");

      // Narrow cards keep 2-column token grid so labels never squish
      const tokenGrid = dialog.querySelector("[data-insights-tokens] dl")!;
      expect(tokenGrid.className).toContain("grid-cols-2");

      // 3 performance metrics on a narrow card span the odd card full width instead of leaving a half-row orphan
      await mount(
        <SessionInsightsPopover
          anchor={anchor}
          session={baseSession}
          items={[]}
          onCompact={vi.fn()}
          rateHistory={h}
          onClose={() => {}}
        />,
      );
      const narrowPerfGrid = document.querySelector<HTMLElement>("[data-insights-performance] dl")!;
      expect(narrowPerfGrid.className).toContain("grid-cols-2");
      expect(narrowPerfGrid.children[2].className).toContain("col-span-2");
    } finally {
      if (prevWidth) Object.defineProperty(document.documentElement, "clientWidth", prevWidth);
      else delete (document.documentElement as unknown as Record<string, unknown>).clientWidth;
    }
  });
});


describe("progressive context inspector", () => {
  const visible: Item[] = [
    { id: "u", seq: 1, role: "user", kind: "text", text: '<persona-context kind="memory" title="Saved facts">Only real text</persona-context>Question' },
    { id: "call", seq: 2, role: "assistant", kind: "tool_use", tool_name: "read_notes", tool_use_id: "c", tool_input: { path: "notes.txt" } },
    { id: "result", seq: 3, role: "user", kind: "tool_result", tool_use_id: "c", text: "<script>bad()</script>" + "x".repeat(20000) },
  ];
  const click = async (selector: string) => { await act(async () => document.querySelector<HTMLButtonElement>(selector)!.click()); };
  it("prefetches details when opened, reuses them on expansion, and searches rule bodies, skills, tools and injections in the chat pane", async () => {
    host.setAttribute("data-chat-pane", "");
    const session: Session = { ...baseSession, context_breakdown: {
      source: "estimated", system_and_rules: 400, tools_and_mcp: 100, conversation: 200, tool_outputs: 300,
    } };
    const doc = { id: "global", label: "AGENTS.md", scope: "global", estimated_tokens: 120, preview: "Project guidance" };
    mocks.api.mockResolvedValue({
      rules: [doc], skills: [{ ...doc, id: "user", scope: "user", name: "Plan", description: "Plan ahead", preview: "Plan details" }],
      mcp_servers: [{ name: "docs", eager_tools: 1, lazy_tools: 1, estimated_tokens: 60, eager_tool_names: ["write"], lazy_tool_names: ["find_notes"] }],
      memory_index: { ...doc, id: "memory", label: "MEMORY.md", preview: "Remember this" },
    });
    const close = vi.fn();
    await mount(<SessionInsightsPopover anchor={{ current: host }} session={session} items={visible} onClose={close} />);
    expect(mocks.api).toHaveBeenCalledWith("/sessions/m1/s1/context-detail", expect.objectContaining({ signal: expect.any(AbortSignal) }));
    await click("[data-insights-expand]");
    expect(mocks.api).toHaveBeenCalledOnce();
    expect(document.querySelector("[data-session-insights]")).toBeNull();
    const view = host.querySelector("[data-context-inspector]")!;
    expect(view.querySelectorAll("[data-inspector-group] > button[aria-expanded=true]")).toHaveLength(4);
    expect(view.querySelector('[data-inspector-group="turns_and_outputs"] > button')?.getAttribute("aria-expanded")).toBe("false");
    const payload = () => view.querySelector("[data-inspector-payload]")?.textContent;
    expect(payload()).toContain("Project guidance");
    const input = view.querySelector("input")!;
    for (const [query, text] of [["ahead", "Plan details"], ["FIND_NOTES", "write"], ["Remember", "MEMORY.md"], ["Only real", "Saved facts"], ["guidance", "AGENTS.md"]]) {
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, query);
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
      expect(payload()).toContain(text);
    }
    await click('[data-breakdown-segment="tools_and_mcp"]');
    expect(payload()).toContain("find_notes");
    expect(mocks.api).toHaveBeenCalledOnce();
    await click("[data-insights-back]");
    expect(close).toHaveBeenCalledOnce();
  });

  it("falls back to the existing catalog and injected text on an older node", async () => {
    mocks.api.mockRejectedValue({ status: 404 });
    const session: Session = { ...baseSession, context_breakdown: {
      source: "estimated", system_and_rules: 400, tools_and_mcp: 100,
      mcp_servers: [{ name: "docs", eager_tools: 0, lazy_tools: 24, estimated_tokens: 60 }],
      rule_sources: [{ label: "AGENTS.md", estimated_tokens: 120 }, { label: "skills", estimated_tokens: 30 }],
    } };
    await mount(<SessionInsightsPopover anchor={{ current: host }} session={session} items={visible} onClose={() => {}} />);
    await click('[data-breakdown-row="tools_and_mcp"] button');
    expect(document.querySelector("[data-inspector-payload]")?.textContent).toContain("docs");
    expect(document.querySelector("[data-inspector-tree]")?.textContent).toContain("AGENTS.md");
    expect(document.querySelector("[data-inspector-tree]")?.textContent).toContain("250");
    await click('[data-inspector-segment="context"]');
    expect(document.querySelector("[data-inspector-payload]")?.textContent).toContain("Only real text");
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("does not show unreported categories as zero or label a partial total as dominant", async () => {
    const session: Session = { ...baseSession, context_tokens: 40_000, context_window: 100_000,
      context_breakdown: { source: "estimated", conversation: 3_000, tool_outputs: 37_000, free: 60_000 } };
    await mount(<SessionInsightsPopover anchor={{ current: host }} session={session}
      items={[{ id: "s", seq: 1, role: "system", kind: "text", text: "Recorded event" }]} onClose={() => {}} />);
    for (const key of ["system_and_rules", "skills", "tools_and_mcp", "injections"]) {
      const row = document.querySelector(`[data-breakdown-row="${key}"]`)!;
      expect(row.textContent).toContain(t("chat-sessioninsights.breakdown_not_reported"));
      expect(row.textContent).not.toContain("0%");
    }
    expect(document.querySelector("[data-breakdown-top-consumer]")).toBeNull();
    await click('[data-breakdown-row="system_and_rules"] button');
    expect(document.querySelector('[data-inspector-group="system_and_rules"]')?.textContent).toContain("—");
    expect(document.querySelector('[data-inspector-segment="system"]')?.textContent).not.toContain("0%");
  });

  it("opens tool output separately in Labs and returns to chat on Escape", async () => {
    localStorage.setItem(SESSION_INSIGHTS_LAB_KEY, "1");
    const close = vi.fn();
    try {
      const session: Session = { ...baseSession, context_tokens: 40_000, context_window: 100_000,
        context_breakdown: { source: "estimated", system_and_rules: 0, conversation: 3_000, tool_outputs: 37_000 } };
      await mount(<SessionInsightsPopover anchor={{ current: host }} session={session} items={visible} onClose={close} />);
      expect(document.querySelector('[data-breakdown-row="system_and_rules"]')?.textContent).toContain("0%");
      expect(document.querySelector('[data-breakdown-row="tool_outputs"]')?.textContent).toContain("37K");
      await click('[data-breakdown-row="tool_outputs"] button');
      expect(document.activeElement).toBe(document.querySelector("[data-context-inspector]"));
      await click('[data-inspector-segment="tool"]');
      const payload = document.querySelector("[data-inspector-payload]")!;
      expect(payload.textContent).toContain("<script>bad()</script>");
      expect(payload.textContent).not.toContain("notes.txt");
      expect(payload.querySelector("script")).toBeNull();
      await act(async () => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
      expect(close).toHaveBeenCalledOnce();
    } finally {
      localStorage.removeItem(SESSION_INSIGHTS_LAB_KEY);
    }
  });

  it("opens the injection reader directly and returns to chat from the meter", async () => {
    await mount(<ContextMeter session={baseSession} items={visible} />);
    await act(async () => host.querySelector("button")!.click());
    await waitForPopover();
    await click('[data-breakdown-row="injections"] button');
    expect(document.querySelector("[data-inspector-payload]")?.textContent).toContain("Only real text");
    await click("[data-insights-back]");
    expect(document.querySelector("[data-context-inspector]")).toBeNull();
    expect(document.querySelector("[data-session-insights]")).toBeNull();
  });
  it("opens from a bar, truncates unsafe large output as text, and closes before jumping to the actual call", async () => {
    const events: string[] = [];
    await mount(<ContextMeter session={{ ...baseSession, context_breakdown: { source: "estimated", system_and_rules: 100, tools_and_mcp: 200, conversation: 300, tool_outputs: 1000 } }} items={visible} onJumpToItem={id => events.push(id)} onOpenChange={open => { if (!open) events.push("close"); }} />);
    await act(async () => host.querySelector<HTMLButtonElement>("button")!.click());
    await waitForPopover();
    await click('[data-breakdown-segment="turns_and_outputs"]');
    await click('[data-inspector-top] [data-inspector-segment="tool"]');
    const payload = document.querySelector<HTMLElement>("[data-inspector-payload]")!;
    expect(payload.querySelector("pre")!.textContent!.length).toBeLessThanOrEqual(6000);
    expect(payload.querySelector("script")).toBeNull();
    expect(payload.textContent).toContain(t("chat-sessioninsights.inspector_truncated"));
    await click('[data-inspector-payload] button');
    expect(events).toEqual(["close", "call"]);
    expect(document.querySelector("[data-session-insights]")).toBeNull();
  });
  it("shows estimated runtime and empty content honestly, hides unavailable jumps, and supports Escape at depth", async () => {
    const onClose = vi.fn();
    await mount(<SessionInsightsPopover anchor={{ current: host }} session={{ ...baseSession, context_breakdown: { source: "estimated", system_and_rules: 100, tools_and_mcp: 200, conversation: 300, tool_outputs: 0 } }} items={[]} onClose={onClose} />);
    await click('[data-breakdown-row="system_and_rules"] button');
    await click('[data-inspector-segment="runtime"]');
    expect(document.querySelector("[data-inspector-payload]")?.textContent).toContain(t("chat-sessioninsights.inspector_runtime_missing"));
    expect(document.querySelector("[data-inspector-payload] pre")).toBeNull();
    expect(document.querySelector("[data-context-inspector]")?.textContent).toContain(t("chat-sessioninsights.inspector_empty"));
    await act(async () => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    expect(onClose).toHaveBeenCalledTimes(1);
    await mount(<SessionInsightsPopover anchor={{ current: host }} session={baseSession} items={visible} onClose={onClose} />);
    await click('[data-inspector-group="turns_and_outputs"] > button');
    await click('[data-inspector-top] [data-inspector-segment="tool"]');
    expect(document.querySelector("[data-inspector-payload] button")).toBeNull();
  });
});


describe("context inspector review regressions", () => {
  it("does not infer remaining capacity from a partial transcript below a nearly full meter", async () => {
    await mount(<SessionInsightsPopover anchor={{ current: host }} session={{ ...baseSession, context_tokens: 190_000 }}
      items={[{ id: "u", seq: 1, role: "user", kind: "text", text: "hello" }]} onClose={() => {}} />);
    expect(document.querySelector('[role="progressbar"]')?.getAttribute("aria-valuenow")).toBe("95");
    expect(document.querySelector('[data-breakdown-row="free"]')).toBeNull();
    expect(document.querySelector('[data-breakdown-source="estimated"]')).not.toBeNull();
    await act(async () => document.querySelector<HTMLButtonElement>("[data-insights-expand]")!.click());
    const bar = document.querySelector("[data-context-inspector] [data-insights-stacked-bar]")!;
    const filled = [...bar.querySelectorAll<HTMLElement>("[data-breakdown-segment], [data-inspector-unattributed]")];
    expect(filled.reduce((sum, item) => sum + parseFloat(item.style.width), 0)).toBeCloseTo(95);
  });
  it("marks the split of exact totals into transcript estimates and keeps headroom", async () => {
    const items: Item[] = [{ id: "u", seq: 1, role: "user", kind: "text", text: '<persona-context kind="memory">visible</persona-context>hi' }];
    await mount(<SessionInsightsPopover anchor={{ current: host }} session={{ ...baseSession, context_breakdown: {
      source: "exact", system_and_rules: 1000, tools_and_mcp: 2000, conversation: 3000, tool_outputs: 4000,
    } }} items={items} onClose={() => {}} />);
    expect(document.querySelector('[data-breakdown-source="estimated"]')).not.toBeNull();
    expect(document.querySelector('[data-breakdown-row="injections"]')?.textContent).toContain("~");
    expect(document.querySelector('[data-breakdown-row="conversation"]')?.textContent).toContain("~");
    expect(document.querySelector('[data-breakdown-row="free"]')?.textContent).toContain("190K");
    await act(async () => document.querySelector<HTMLButtonElement>('[data-breakdown-segment="conversation"]')!.click());
    expect(document.querySelector('[data-context-inspector]')?.textContent).toContain(t("chat-sessioninsights.inspector_scope"));
    expect(document.querySelectorAll("[data-inspector-group]")).toHaveLength(6);
  });
  it("keeps Assistant segment labels plain and category labels on one line", async () => {
    await mount(<SessionInsightsPopover anchor={{ current: host }} session={{ ...baseSession, assistant: true }}
      items={[{ id: "u", seq: 1, role: "user", kind: "text", text: "hello" }]} onClose={() => {}} />);
    await act(async () => document.querySelector<HTMLButtonElement>('[data-breakdown-row="turns_and_outputs"] button')!.click());
    const inspector = document.querySelector('[data-context-inspector]')!;
    expect(inspector.textContent).not.toMatch(/R--|INJ|RW\+/);
    expect(inspector.textContent).toContain(t("chat-sessioninsights.inspector_label_RW+"));
    expect(inspector.querySelectorAll("[data-inspector-group] > button .truncate")).toHaveLength(5);
  });
  it("leaves initial focus to the modal hook and refocuses only when the category changes", async () => {
    const focus = vi.spyOn(HTMLElement.prototype, "focus");
    try {
      await mount(<SessionInsightsPopover anchor={{ current: host }} session={baseSession} items={sampleItems} onClose={() => {}} />);
      const dialog = document.querySelector('[data-session-insights]')!;
      expect(focus.mock.contexts.filter(el => el === dialog)).toHaveLength(1);
      await act(async () => document.querySelector<HTMLButtonElement>('[data-breakdown-row="turns_and_outputs"] button')!.click());
      expect(document.activeElement).toBe(document.querySelector("[data-context-inspector]"));
    } finally { focus.mockRestore(); }
  });
});
