// An Agent's chat under the right-hand workspace's tabs (#30419) keeps its composer inside the panel (#32531). The task's
// or the Agent's bar and banner sit over the chat in the same column; a chat long enough to need scrolling once made
// the chat as tall as the whole column, so the composer hung below the window's edge.
import type { Page } from "@playwright/test";
import { AGENT_ID, AT, expect, MACHINE, MAIN_ID, openSplitPanelAgent, test } from "./fixtures/mock-hub";
import type { Todo } from "../../src/lib/todos";

const LONG_ITEMS = {
  items: Array.from({ length: 40 }, (_, i) => ({
    id: `long-${i}#0`,
    seq: i + 1,
    role: i % 2 ? "assistant" : "user",
    kind: "text",
    text: i % 2
      ? `Step ${i}: the retry test passes.\n\n- Retries back off for 0.5, 1 and 2 seconds.\n- A request times out after 10 seconds.\n- Offline, the last forecast shows with its time.`
      : "Keep going.",
    ts: AT,
  })),
  has_more: false,
};

const TASK: Todo = {
  id: "fit-task",
  title: "Cover the network layer with tests",
  // listed with its notes, the panel shows the to-do as listed rather than asking the hub for its detail
  notes: "Retries and timeouts.",
  origin: MAIN_ID,
  created_at: AT,
  updated_at: AT,
  agents: [{ machine_id: MACHINE.id, session_id: AGENT_ID, linked_at: AT, title: "Cover the network layer with tests", cwd: "/demo/project", agent: "claude" }],
} as Todo;

/** The workspace's Chat tab shows the followed Agent's chat; opens the workspace from the chat's header or its ⋯ menu. */
async function openWorkspaceChat(page: Page): Promise<void> {
  const header = page.locator("[data-chat-header]").first();
  const button = header.getByRole("button", { name: "Workspace", exact: true });
  if (await button.count()) await button.click();
  else {
    await header.getByRole("button", { name: "More actions", exact: true }).click();
    await page.getByRole("menuitem", { name: "Workspace", exact: true }).click();
  }
  const chat = page.locator('aside[data-side-panel] [role="tab"][data-tab="chat"], aside[data-side-panel] [data-workspace-segment="chat"]').first();
  await chat.click();
}

/** The composer's box and the panel's bottom edge, and whether the chat's messages scroll on their own. */
async function measure(page: Page) {
  return page.evaluate(() => {
    const aside = document.querySelector("aside[data-side-panel]");
    const dock = aside?.querySelector("[data-chat-dock]");
    const scroll = aside?.querySelector<HTMLElement>("[data-chat-scroll]");
    if (!aside || !dock || !scroll) return { ready: false, inside: false, scrolls: false, overflow: 0 };
    const overflow = dock.getBoundingClientRect().bottom - aside.getBoundingClientRect().bottom;
    return { ready: true, inside: overflow <= 0.5, scrolls: scroll.scrollHeight > scroll.clientHeight + 1, overflow: Math.round(overflow) };
  });
}

test.describe("an Agent's chat in the right-hand workspace", () => {
  for (const viewport of [{ width: 1280, height: 800 }, { width: 390, height: 844 }]) {
    for (const via of ["task", "agent"] as const) {
      test(`keeps the composer inside the panel at ${viewport.width}x${viewport.height} (${via})`, async ({ openApp }) => {
        const page = await openApp({
          viewport,
          storage: { "persona.labs.side_workspace": "1" },
          todos: via === "task" ? [TASK] : [],
          api: ({ path }) => (path === `/sessions/${MACHINE.id}/${AGENT_ID}/items` ? { body: LONG_ITEMS } : undefined),
        });
        if (via === "task") await openWorkspaceChat(page);
        else await openSplitPanelAgent(page);
        const panel = page.locator("aside[data-side-panel]");
        await expect(panel).toHaveAttribute("data-panel-kind", via);
        await expect(panel.locator("[data-chat-dock]")).toBeVisible();
        // the chat lays out over a few frames (its items, then the dock's own measurements): wait for the invariant
        await expect.poll(async () => {
          const m = await measure(page);
          return m.ready && m.scrolls ? m.overflow : "not ready";
        }, { timeout: 10_000 }).toBeLessThanOrEqual(0);
        const m = await measure(page);
        expect(m.inside, `the composer ends ${m.overflow}px below the panel`).toBe(true);
        expect(m.scrolls, "the messages scroll inside the chat").toBe(true);
      });
    }
  }
});
