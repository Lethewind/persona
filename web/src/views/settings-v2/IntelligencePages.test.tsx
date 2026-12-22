// @vitest-environment jsdom
// Settings v2 Intelligence (Part 1) pages: AssistantPage, MemoryPage, KnowledgePage (#23508).
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n, t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { setRosterDefault } from "../../lib/manager-choice";
import { resetSavedPrompts } from "../../lib/saved-prompts";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const flush = async (times = 10) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function installMockObservers(scrollerWidth = 1052) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: scrollerWidth });
      this.cb([{ contentRect: { width: scrollerWidth } } as ResizeObserverEntry], {} as ResizeObserver);
    }
    unobserve() {}
    disconnect() {}
  }

  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }

  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

const SAMPLE_ASSISTANT = {
  manager: "assistant",
  machine_id: "mac-studio",
  main: "claude",
  main_machine_id: "mac-studio",
  cwd: "/workspace/persona",
  timezone: "Asia/Shanghai",
  notes: "Keep updates concise.",
  notes_effective: "Keep updates concise.",
  memory_dreaming: false,
  memory_extension_standing_bytes: 4096,
  task_lessons: false,
  kb_topics: true,
};

const SAMPLE_KB_SELECTION = {
  version: 1,
  items: [
    {
      source: "lark",
      kind: "chat",
      id: "oc_team",
      name: "Core Team",
      read: true,
      store: true,
      days: 30,
    },
  ],
  history: null,
  messages: {
    order: [["mentions"], ["mine", "dm"], ["group", "bot", "official", "muted", "collapsed", "done"]],
    rules: {
      mentions: { on: true, days: 90, attachment_days: 30, include_all: true },
      mine: { on: true, days: 60, attachment_days: null, context: 50 },
      dm: { on: false, days: null, attachment_days: null },
      group: { on: false, days: null, attachment_days: null },
      bot: { on: false, days: null, attachment_days: null },
      official: { on: false, days: null, attachment_days: null },
      muted: { on: false, days: null, attachment_days: null },
      collapsed: { on: false, days: null, attachment_days: null },
      done: { on: false, days: null, attachment_days: null },
    },
  },
  docs: {
    order: [["authored"], ["mentions", "comment_mentions", "viewed"]],
    rules: {
      authored: { on: true, days: 180 },
      mentions: { on: true, days: null },
      comment_mentions: { on: true, days: null },
      viewed: { on: false, days: null },
    },
  },
};

const knowledgeFoldAnchors = ["knowledge-messages", "knowledge-docs"] as const;

function knowledgeGroup(anchor: string) {
  const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`);
  expect(group, anchor).not.toBeNull();
  return group!;
}

function knowledgeGroupToggle(anchor: string) {
  const toggle = knowledgeGroup(anchor).querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]');
  expect(toggle, anchor).not.toBeNull();
  return toggle!;
}

function expectKnowledgeGroupOpen(anchor: string, open: boolean) {
  expect(knowledgeGroupToggle(anchor).getAttribute("aria-expanded"), anchor).toBe(String(open));
  const body = knowledgeGroup(anchor).querySelector(".rounded-card");
  expect(body, anchor).not.toBeNull();
  expect(body!.closest("[inert]") !== null, anchor).toBe(!open);
}

async function expandKnowledgeGroup(anchor: string) {
  const toggle = knowledgeGroupToggle(anchor);
  if (toggle.getAttribute("aria-expanded") !== "true") {
    await act(async () => toggle.click());
    await flush();
  }
  expectKnowledgeGroupOpen(anchor, true);
}

async function settleKnowledgeFold() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 500));
  });
  await flush();
}

async function renderKnowledge(path = "/settings?tab=knowledge") {
  history.replaceState(null, "", path);
  await act(async () => {
    root.render(
      <Suspense fallback={null}>
        <SettingsV2Shell onToggleSidebar={() => {}} />
      </Suspense>,
    );
  });
  await act(async () => vi.dynamicImportSettled());
  await flush(12);
}

function installHubFetch() {
  let assistantState = { ...SAMPLE_ASSISTANT };
  let kbSelection = structuredClone(SAMPLE_KB_SELECTION);
  const requests: { method: string; path: string; body?: unknown }[] = [];

  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const raw = String(input);
    const url = new URL(raw, "http://localhost");
    const path = url.pathname + url.search;
    const method = (init?.method ?? "GET").toUpperCase();
    const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
    requests.push({ method, path, body });

    if (url.pathname.endsWith("/assistant") && url.searchParams.get("view") === "main-runtime") {
      return json({
        machine_id: "mac-studio",
        place: "Mac Studio",
        runtime: "Claude Code",
      });
    }
    if (url.pathname.endsWith("/assistant") && method === "GET") {
      return json(assistantState);
    }
    if (url.pathname.endsWith("/assistant") && method === "PUT") {
      assistantState = { ...assistantState, ...(body as Record<string, unknown>) };
      return json(assistantState);
    }
    if (url.pathname.endsWith("/managers")) {
      return json({
        default: "assistant",
        managers: [
          { id: "assistant", name: "Primary", online: true, default: true, builtin: true, host: "mac-studio", os: "darwin", deploy: "child" },
        ],
      });
    }
    if (url.pathname.endsWith("/assistant/memory")) {
      return json({
        files: [
          {
            name: "preferences.md",
            updated_at: new Date().toISOString(),
            content: "---\ntitle: Reply style\ntype: user\n---\nPrefer concise bullets.",
            card: { title: "Reply style", category: "user", body: "Prefer concise bullets.", revision: "rev1", edit_metadata: true },
          },
        ],
      });
    }
    if (url.pathname.endsWith("/assistant/leaders")) {
      return json({
        leaders: [
          { id: "dir_1", name: "Settings v2", project: "persona", notes: "Ship clean pages." },
        ],
      });
    }
    if (url.pathname.endsWith("/saved-prompts") || url.pathname.endsWith("/assistant/saved-prompts")) {
      return json({
        prompts: [
          { id: "p1", name: "review", text: "Review the diff for regressions." },
        ],
      });
    }
    if (url.pathname.endsWith("/skills")) {
      return json({
        machine: "Mac Studio",
        skills: [
          { name: "frontend-motion", description: "UI polish skill", source: "builtin" },
        ],
      });
    }
    if (url.pathname.endsWith("/kb/selection") && method === "GET") {
      return json(kbSelection);
    }
    if (url.pathname.endsWith("/kb/selection") && method === "PUT") {
      kbSelection = structuredClone(body as typeof SAMPLE_KB_SELECTION);
      return json(kbSelection);
    }
    if (url.pathname.endsWith("/connectors")) {
      return json({
        connectors: [
          { id: "imchat", name: "Example IM", capabilities: ["history"], manager: "assistant" },
          { id: "mailchat", name: "Example Mail", capabilities: ["history"], manager: "assistant" },
        ],
      });
    }
    if (url.pathname.endsWith("/kb/selection/sources")) {
      return json({ available: true, sources: [{ id: "imchat" }, { id: "mailchat" }] });
    }
    return json({});
  });

  vi.stubGlobal("fetch", fetchMock);
  return { fetchMock, requests };
}

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  localStorage.clear();
  writeSettingsScrollMode(false);
  resetSavedPrompts();
  setRosterDefault("assistant");
  await initI18n("en");
  installMockObservers(1052);

  appShell = document.createElement("div");
  appShell.setAttribute("data-app-shell", "");
  host = document.createElement("div");
  appShell.append(host);
  document.body.append(appShell);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  appShell.remove();
  resetSavedPrompts();
  localStorage.clear();
  writeSettingsScrollMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("Settings v2 AssistantPage", () => {
  it("focuses on Avatar, Assistants, and Runs on with 1:1 TOC and zero About me/automation/safety leakage", async () => {
    installHubFetch();
    history.replaceState(null, "", "/settings?tab=assistant");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Renders the 3 focused sections + identity hero (About me moved to MemoryPage)
    expect(host.querySelector("[data-settings-assistant-hero]")).not.toBeNull();
    expect(host.querySelector('[data-settings-group="knows"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="avatar"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="managers"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="runs-on"]')).not.toBeNull();

    // Decoupled from legacy monolith: no automation, memory, permissions, or meetings controls leaked here
    expect(host.querySelector('[data-settings-group="proactive"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="dispatch-tasks"]')).toBeNull();
    expect(host.querySelector('[data-settings-row="default-permissions"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="memory-dreaming"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="meetings"]')).toBeNull();

    // SSOT Right-Rail TOC matches all 3 top-level <Group title> cards 1:1
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems).toEqual(["Persona appearance", "Assistants", "Runs on"]);

    expect(host.querySelector('[data-settings-row="runs-on-cwd"]')?.textContent).toContain("/workspace/persona");
  });
});

describe("Settings v2 MemoryPage", () => {
  it("places About me first, consolidates Memory cards, Automatic Memory, and Direction Notes without Skills or Saved Prompts", async () => {
    const { requests } = installHubFetch();
    history.replaceState(null, "", "/settings?tab=memory");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // All 4 Memory domain cards present in order (About me first); Skills & Saved Prompts moved to SkillsPage
    const groups = [...host.querySelectorAll<HTMLElement>("[data-settings-group]")].map((g) => g.dataset.settingsGroup);
    expect(groups).toEqual(["knows", "memory-files", "memory-dreaming", "direction-notes"]);
    expect(host.querySelector('[data-settings-group="saved-prompts"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="skills"]')).toBeNull();

    // Editing About me at top of MemoryPage enables Save and persists via PUT /assistant
    const textarea = host.querySelector<HTMLTextAreaElement>('[data-settings-group="knows"] textarea')!;
    expect(textarea.value).toBe("Keep updates concise.");
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(textarea, "Always include test counts.");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const saveBtn = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-group="knows"] button')].find(
      (b) => b.textContent === "Save",
    )!;
    expect(saveBtn.disabled).toBe(false);
    await act(async () => saveBtn.click());
    await flush();
    expect(requests.some((r) => r.method === "PUT" && r.path.endsWith("/assistant") && (r.body as { notes?: string })?.notes === "Always include test counts.")).toBe(true);

    // Consolidated Automatic Memory card holds all 3 rows inside one card (no single-switch fragmentation)
    const curationCard = host.querySelector('[data-settings-group="memory-dreaming"]')!;
    expect(curationCard.querySelector('[data-settings-row="memory-dreaming-switch"]')).not.toBeNull();
    expect(curationCard.querySelector('[data-settings-row="standing-memory"]')).not.toBeNull();
    expect(curationCard.querySelector('[data-settings-row="task-lessons"]')).not.toBeNull();

    // SSOT right-rail TOC registers all 4 groups cleanly with About me first
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems).toEqual(["About me", "Memory", "Automatic Memory", "Direction notes"]);

    // Toggle dreaming switch sends PUT /assistant
    const dreamingSwitch = curationCard.querySelector<HTMLButtonElement>('[data-settings-row="memory-dreaming-switch"] [role="switch"]')!;
    await act(async () => dreamingSwitch.click());
    await flush();
    expect(requests.some((r) => r.method === "PUT" && r.path.endsWith("/assistant") && (r.body as { memory_dreaming?: boolean })?.memory_dreaming === true)).toBe(true);

    // Direction permissions link jumps to Permissions category and highlights the rendered safety-approvals anchor
    const permRow = host.querySelector<HTMLButtonElement>('[data-settings-row="direction-permissions"]')!;
    await act(async () => permRow.click());
    await flush();
    expect(location.search).toContain("tab=safety");
    expect(location.hash).toBe("#safety-approvals");
    const safetyApprovals = host.querySelector<HTMLElement>('[data-settings-group="safety-approvals"]');
    expect(safetyApprovals).not.toBeNull();
    expect(safetyApprovals!.querySelector<HTMLElement>(":scope > .rounded-card")?.style.boxShadow).toContain("var(--accent)");
  });
});

describe("Settings v2 KnowledgePage", () => {
  it("renders 5 cohesive groups with 1:1 right-rail TOC, updates kb_topics, and saves selection rules", async () => {
    const { requests } = installHubFetch();
    history.replaceState(null, "", "/settings?tab=knowledge");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // All 5 cohesive groups present
    expect(host.querySelector('[data-settings-group="knowledge-topics"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="knowledge-items"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="knowledge-messages"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="knowledge-docs"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="knowledge-source-overrides"]')).not.toBeNull();

    for (const anchor of ["knowledge-topics", "knowledge-items", "knowledge-source-overrides"]) {
      const group = knowledgeGroup(anchor);
      expect(group.querySelector('[data-group-title] button[aria-expanded]'), anchor).toBeNull();
      expect(group.querySelector(".rounded-card")!.closest("[inert]"), anchor).toBeNull();
    }
    for (const anchor of knowledgeFoldAnchors) expectKnowledgeGroupOpen(anchor, false);
    expect(host.querySelector('[data-settings-row="knowledge-map"]')!.closest("[inert]")).toBeNull();

    // SSOT Right-Rail TOC matches all 5 groups 1:1
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems).toEqual([
      "Knowledge points",
      "Item overrides",
      "Chat rules",
      "Document rules",
      "Per-source rule overrides",
    ]);

    // Toggle kb_topics sends PUT /assistant
    const topicsSwitch = host.querySelector<HTMLButtonElement>('[data-settings-row="knowledge-topics-switch"] [role="switch"]')!;
    await act(async () => topicsSwitch.click());
    await flush();
    expect(requests.some((r) => r.method === "PUT" && r.path.endsWith("/assistant") && (r.body as { kb_topics?: boolean })?.kb_topics === false)).toBe(true);

    // Editing a rule after one outer click enables Save selection and submits PUT /kb/selection
    await expandKnowledgeGroup("knowledge-messages");
    const dmSwitch = host.querySelector<HTMLButtonElement>('[data-selection-rule="messages/dm"] [role="switch"]')!;
    await act(async () => dmSwitch.click());
    await flush();

    const saveBtn = host.querySelector<HTMLButtonElement>('[data-knowledge-actions] button[type="submit"]')!;
    expect(saveBtn.disabled).toBe(false);
    await act(async () => saveBtn.click());
    await flush();

    const putSel = requests.find((r) => r.method === "PUT" && r.path.endsWith("/kb/selection"));
    expect(putSel).toBeDefined();
    expect((putSel!.body as typeof SAMPLE_KB_SELECTION).messages.rules.dm.on).toBe(true);
  });

  it("reaches per-source rule overrides via search and edits/resets/removes one source without touching other sources", async () => {
    await initI18n("zh-Hans");
    type StoredKB = typeof SAMPLE_KB_SELECTION & {
      messages: typeof SAMPLE_KB_SELECTION.messages & {
        sources?: Record<string, Record<string, { on: boolean; days: number | null; attachment_days?: number | null }>> | null;
      };
    };
    let stored: StoredKB = {
      ...structuredClone(SAMPLE_KB_SELECTION),
      messages: {
        ...structuredClone(SAMPLE_KB_SELECTION.messages),
        sources: {
          mailchat: { dm: { on: true, days: 120, attachment_days: 30 } },
        },
      },
    };
    const puts: StoredKB[] = [];

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      const method = (init?.method ?? "GET").toUpperCase();
      if (url.pathname.endsWith("/assistant")) return json(SAMPLE_ASSISTANT);
      if (url.pathname.endsWith("/managers")) {
        return json({ default: "assistant", managers: [{ id: "assistant", name: "Primary", online: true, default: true }] });
      }
      if (url.pathname.endsWith("/kb/selection") && method === "GET") return json(stored);
      if (url.pathname.endsWith("/kb/selection") && method === "PUT") {
        stored = structuredClone(JSON.parse(String(init?.body ?? "{}")) as StoredKB);
        puts.push(structuredClone(stored));
        return json(stored);
      }
      if (url.pathname.endsWith("/connectors")) {
        return json({
          connectors: [
            { id: "imchat", name: "Example IM", capabilities: ["history"], manager: "assistant" },
            { id: "mailchat", name: "Example Mail", capabilities: ["history"], manager: "assistant" },
          ],
        });
      }
      if (url.pathname.endsWith("/kb/selection/sources")) {
        return json({ available: true, sources: [{ id: "imchat" }, { id: "mailchat" }] });
      }
      return json({});
    }));

    history.replaceState(null, "", "/settings");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });

    // Search direct jump to knowledge#knowledge-source-overrides
    const search = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, t("settings-knowledge.source_overrides"));
      search.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
      .find((b) => b.textContent?.includes(t("settings-knowledge.source_overrides")));
    expect(result).toBeDefined();
    await act(async () => result!.click());
    await flush();

    expect(location.search + location.hash).toBe("?tab=knowledge#knowledge-source-overrides");
    const group = host.querySelector<HTMLElement>('[data-settings-group="knowledge-source-overrides"]');
    expect(group).not.toBeNull();
    expect(group?.querySelector<HTMLElement>(":scope > .rounded-card")?.style.boxShadow).toContain("var(--accent)");

    // Select imchat and override its group rule days to 45
    const select = host.querySelector<HTMLSelectElement>("[data-source-override-select]")!;
    expect([...select.options].map((o) => o.value)).toEqual(["", "imchat", "mailchat"]);
    await act(async () => {
      select.value = "imchat";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const groupRow = host.querySelector<HTMLElement>('[data-source-override-rule="imchat/group"]')!;
    const daysInput = groupRow.querySelectorAll<HTMLInputElement>('input[type="number"]')[0];
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(daysInput, "45");
      daysInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    const saveBtn = () => host.querySelector<HTMLButtonElement>('[data-knowledge-actions] button[type="submit"]')!;
    expect(saveBtn().disabled).toBe(false);
    await act(async () => saveBtn().click());
    await flush();

    // Both imchat override AND untouched mailchat override persist together
    expect(puts.at(-1)?.messages.sources).toEqual({
      imchat: { group: { on: false, days: 45, attachment_days: null } },
      mailchat: { dm: { on: true, days: 120, attachment_days: 30 } },
    });

    // Resetting imchat/group clears imchat while preserving mailchat intact
    const resetBtn = host.querySelector<HTMLButtonElement>('[data-source-rule-reset="group"]')!;
    await act(async () => resetBtn.click());
    await flush();
    await act(async () => saveBtn().click());
    await flush();
    expect(puts.at(-1)?.messages.sources).toEqual({
      mailchat: { dm: { on: true, days: 120, attachment_days: 30 } },
    });

    // Re-mounting reads back canonical server state with mailchat intact
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();
    const rereadSelect = host.querySelector<HTMLSelectElement>("[data-source-override-select]")!;
    await act(async () => {
      rereadSelect.value = "mailchat";
      rereadSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    const mailDmDays = host.querySelectorAll<HTMLInputElement>('[data-source-override-rule="mailchat/dm"] input[type="number"]')[0];
    expect(mailDmDays.value).toBe("120");

    // Removing all overrides for mailchat sets sources to null cleanly
    const removeAllBtn = host.querySelector<HTMLButtonElement>("[data-source-remove-all]")!;
    await act(async () => removeAllBtn.click());
    await flush();
    await act(async () => saveBtn().click());
    await flush();
    expect(puts.at(-1)?.messages.sources ?? null).toBeNull();
  });
});

describe("Settings v2 Knowledge expert folds", () => {
  it("reveals each complete rule matrix with one outer click and supports a manual round trip", async () => {
    installHubFetch();
    await renderKnowledge();

    for (const anchor of knowledgeFoldAnchors) {
      const group = knowledgeGroup(anchor);
      expectKnowledgeGroupOpen(anchor, false);
      expect(group.querySelectorAll('[data-group-title] button[aria-expanded]')).toHaveLength(1);
      expect(group.querySelector("[data-settings-group]")).toBeNull();

      await expandKnowledgeGroup(anchor);
      const kind = anchor === "knowledge-messages" ? "messages" : "docs";
      const name = kind === "messages" ? "dm" : "authored";
      const rule = group.querySelector<HTMLElement>(`[data-selection-rule="${kind}/${name}"]`)!;
      expect(rule.closest("[inert]"), anchor).toBeNull();
      expect(rule.querySelector('[data-group-title] button[aria-expanded]'), anchor).toBeNull();

      if (kind === "messages") {
        const control = rule.querySelector<HTMLButtonElement>('[role="switch"]')!;
        expect(control.disabled).toBe(false);
        expect(control.getAttribute("aria-checked")).toBe("false");
        await act(async () => control.click());
        expect(control.getAttribute("aria-checked")).toBe("true");
      } else {
        const input = rule.querySelector<HTMLInputElement>('input[type="number"]')!;
        expect(input.disabled).toBe(false);
        await act(async () => {
          Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "181");
          input.dispatchEvent(new Event("input", { bubbles: true }));
        });
        expect(input.value).toBe("181");
      }

      await act(async () => knowledgeGroupToggle(anchor).click());
      await settleKnowledgeFold();
      expectKnowledgeGroupOpen(anchor, false);
    }
  });

  it.each(knowledgeFoldAnchors)("reveals the rule fields for a direct #%s link", async (anchor) => {
    installHubFetch();
    await renderKnowledge(`/settings?tab=knowledge#${anchor}`);
    expectKnowledgeGroupOpen(anchor, true);
    const kind = anchor === "knowledge-messages" ? "messages" : "docs";
    const name = kind === "messages" ? "dm" : "authored";
    expect(knowledgeGroup(anchor).querySelector(`[data-selection-rule="${kind}/${name}"]`)!.closest("[inert]")).toBeNull();
  });

  it("reveals Chat rules from a Settings search result", async () => {
    await initI18n("zh-Hans");
    installHubFetch();
    await renderKnowledge("/settings");
    const search = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, t("settings-knowledge.include_all"));
      search.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    const results = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")];
    const result = results
      .find((button) => button.textContent?.includes(t("settings-knowledge.messages")));
    expect(result).not.toBeUndefined();
    await act(async () => result!.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(location.search + location.hash).toBe("?tab=knowledge#knowledge-messages");
    expectKnowledgeGroupOpen("knowledge-messages", true);
    expect(host.querySelector('[data-selection-rule="messages/mentions"]')!.closest("[inert]")).toBeNull();
  });

  it("reveals both matrices for Modified only without undoing a later manual fold during edit and save", async () => {
    const { requests } = installHubFetch();
    await renderKnowledge();
    for (const anchor of knowledgeFoldAnchors) expectKnowledgeGroupOpen(anchor, false);

    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")!.click());
    await flush();
    expect(host.querySelector("[data-settings-modified-filter]")?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-settings-v2-tab="knowledge"]')).not.toBeNull();
    for (const anchor of knowledgeFoldAnchors) expectKnowledgeGroupOpen(anchor, true);

    await act(async () => knowledgeGroupToggle("knowledge-messages").click());
    await settleKnowledgeFold();
    expectKnowledgeGroupOpen("knowledge-messages", false);

    const itemDays = host.querySelector<HTMLInputElement>("[data-selection-item] input[type=\"number\"]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(itemDays, "31");
      itemDays.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    expectKnowledgeGroupOpen("knowledge-messages", false);

    await act(async () => host.querySelector<HTMLButtonElement>('[data-knowledge-actions] button[type="submit"]')!.click());
    await flush();
    expect(requests.some((r) => r.method === "PUT" && r.path.endsWith("/kb/selection"))).toBe(true);
    expectKnowledgeGroupOpen("knowledge-messages", false);
  });

  it("reveals both matrices for a validation alert and respects a later manual fold during unrelated updates", async () => {
    installHubFetch();
    await renderKnowledge();
    await expandKnowledgeGroup("knowledge-messages");
    const rule = knowledgeGroup("knowledge-messages").querySelector('[data-selection-rule="messages/dm"]')!;
    const days = rule.querySelector<HTMLInputElement>('input[type="number"]')!;
    const setDays = async (value: string) => {
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(days, value);
        days.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await flush();
    };

    await setDays("30");
    await act(async () => knowledgeGroupToggle("knowledge-messages").click());
    await settleKnowledgeFold();
    expectKnowledgeGroupOpen("knowledge-messages", false);
    expectKnowledgeGroupOpen("knowledge-docs", false);

    await setDays("0");
    const alert = [...host.querySelectorAll<HTMLElement>('[role="alert"]')]
      .find((element) => element.textContent === t("settings-knowledge.invalid_fields"));
    expect(alert).not.toBeUndefined();
    expect(alert!.closest("[inert]")).toBeNull();
    for (const anchor of knowledgeFoldAnchors) expectKnowledgeGroupOpen(anchor, true);

    for (const anchor of knowledgeFoldAnchors) {
      await act(async () => knowledgeGroupToggle(anchor).click());
      await settleKnowledgeFold();
      expectKnowledgeGroupOpen(anchor, false);
    }

    const itemDays = host.querySelector<HTMLInputElement>("[data-selection-item] input[type=\"number\"]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(itemDays, "31");
      itemDays.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    for (const anchor of knowledgeFoldAnchors) expectKnowledgeGroupOpen(anchor, false);
  });

  it("keeps a manually folded deep link closed through selection save and an unrelated topic update", async () => {
    const { requests } = installHubFetch();
    await renderKnowledge("/settings?tab=knowledge#knowledge-messages");
    expectKnowledgeGroupOpen("knowledge-messages", true);

    const dmSwitch = host.querySelector<HTMLButtonElement>('[data-selection-rule="messages/dm"] [role="switch"]')!;
    await act(async () => dmSwitch.click());
    await flush();
    await act(async () => knowledgeGroupToggle("knowledge-messages").click());
    await settleKnowledgeFold();
    expectKnowledgeGroupOpen("knowledge-messages", false);

    await act(async () => host.querySelector<HTMLButtonElement>('[data-knowledge-actions] button[type="submit"]')!.click());
    await flush();
    expect(requests.some((r) => r.method === "PUT" && r.path.endsWith("/kb/selection"))).toBe(true);
    expectKnowledgeGroupOpen("knowledge-messages", false);

    await act(async () => host.querySelector<HTMLButtonElement>('[data-settings-row="knowledge-topics-switch"] [role="switch"]')!.click());
    await flush();
    expectKnowledgeGroupOpen("knowledge-messages", false);
  });
});
