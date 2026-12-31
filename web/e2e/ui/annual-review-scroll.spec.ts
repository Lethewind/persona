import type { AnnualReview } from "../../src/lib/annual-review";
import { expectNoHorizontalOverflow } from "./fixtures/assertions";
import { expect, test } from "./fixtures/mock-hub";

const agentNames = ["claude", "codex", "gemini", "opencode", "pi", "cursor"];
const agents = agentNames.map((agent, index) => {
  const input = (agentNames.length - index) * 1_000_000;
  return { agent, input, output: 0, cache_read: 0, cache_write: 0, total_tokens: input };
});
const total = agents.reduce((sum, agent) => sum + agent.total_tokens, 0);
const review: Partial<AnnualReview> = {
  year: 2026,
  stored: true,
  total: { in: total },
  total_tokens: total,
  agents,
};

for (const viewport of [{ width: 1440, height: 900 }, { width: 390, height: 844 }]) {
  test(`Annual Review scrolls to the last Agent and year-end letter at ${viewport.width}px`, async ({ openApp }) => {
    const phone = viewport.width === 390;
    const page = await openApp({
      path: phone ? "/agents" : "/annual-review",
      viewport,
      storage: phone ? { "persona.phone-nav": "tabs" } : {},
      apiOverride: (path) => (path === "/usage/annual-review" ? review : undefined),
    });
    const tabs = page.locator("[data-phone-tabs]");
    if (phone) {
      await expect(tabs).toBeVisible();
      await page.goto("/annual-review");
    }

    const scroller = page.locator(".ar-page");
    const rows = page.getByTestId("annual-review-breakdown-row");
    const letter = page.getByTestId("annual-review-letter-card");
    await expect(rows).toHaveCount(agents.length);
    await expect(letter).not.toBeInViewport();

    await scroller.hover({ position: { x: 20, y: 100 } });
    await page.mouse.wheel(0, 3000);

    await expect.poll(() => scroller.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
    await expect(rows.last()).toBeInViewport({ ratio: 1 });
    await expect(letter).toBeInViewport({ ratio: 1 });
    await expectNoHorizontalOverflow(page, ".ar-page");

    if (phone) {
      await expect(tabs).toHaveCount(0);
      await page.getByTestId("annual-review-close").click();
      await expect(tabs).toBeVisible();
    }
  });
}
