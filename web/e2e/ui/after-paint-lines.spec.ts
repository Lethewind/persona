// The rare lines of a chat load after the first screen (#50952): where the conversation moved to another engine, what a
// card was answered with, and what to do about a model error. A chat opened before they are in keeps their room, and the
// error offers nothing that would change under the pointer.
import { AT, expect, MACHINE, MAIN_ID, MAIN_SESSION, test } from "./fixtures/mock-hub";

const LINES = /\/assets\/(EngineSwitchDivider|CardReplyNote|turn-error-help)-/;
const item = (seq: number, role: "user" | "assistant", text: string) => ({ id: `i${seq}`, seq, role, kind: "text", text, ts: AT });
const ITEMS = [
  item(1, "user", "Plan the release"),
  item(2, "assistant", "Pick a day."),
  item(3, "user", 'Friday\n<persona-action view="i2/0" action="friday">{"values":{}}</persona-action>'),
  item(4, "assistant", "Friday it is."),
  item(5, "user", '<persona-context kind="engine-switch" title="Handoff" from="claude" to="codex" model="gpt-5.5">\nThe release is on Friday.\n</persona-context>\n\nWrite the notes'),
  item(6, "assistant", "Here are the notes."),
  item(7, "user", "Send them"),
  // i18n-ignore: Claude Code's words
  item(8, "assistant", "There's an issue with the selected model (haiku). It may not exist or you may not have access to it."),
];

for (const [width, viewport, theme] of [["wide", { width: 1280, height: 860 }, "light"], ["phone", { width: 390, height: 844 }, "dark"]] as const) {
  test(`the rare lines of a chat come after the first screen, in the room kept for them (${width})`, async ({ openApp, page }) => {
    let release = () => {};
    const held = new Promise<void>((resolve) => { release = resolve; });
    const asked: string[] = [];
    await page.route(LINES, async (route) => { asked.push(route.request().url()); await held; await route.continue(); });
    await openApp({
      viewport, theme, path: `/s/${MACHINE.id}/${MAIN_ID}`,
      api: ({ path }: { path: string }) => path === `/sessions/${MACHINE.id}/${MAIN_ID}/items` ? { body: { items: ITEMS, has_more: false } }
        : path === "/sessions" ? { body: { sessions: [{ ...MAIN_SESSION, turn_error: ITEMS[7].text, turn_error_code: "model_route" }] } } : undefined,
    });
    const notes = page.getByText("Here are the notes.");
    await expect(notes).toBeVisible(); // the chat is drawn without them
    await expect.poll(() => new Set(asked.map((url) => LINES.exec(url)![1])).size).toBe(3);
    await expect(page.locator("[data-engine-switch], [data-card-reply]")).toHaveCount(0);
    const banner = page.locator("[data-error-banner]");
    await expect(banner).toBeVisible();
    await expect(banner.getByRole("button", { name: /^(Retry|Fix it|重试|修复)$/ })).toHaveCount(0);
    // from above both lines to below them, and down to the banner, read in one frame once the chat has come to rest
    const spans = () => page.evaluate(() => {
      const top = (text: string) => [...document.querySelectorAll("p")].find((p) => p.textContent === text)?.getBoundingClientRect().top;
      const [first, last, card] = [top("Pick a day."), top("Here are the notes."), document.querySelector("[data-error-banner]")?.getBoundingClientRect().top];
      return first === undefined || last === undefined || card === undefined ? [] : [last - first, card - last].map(Math.round);
    });
    const rested = async () => {
      let seen: number[] = [];
      await expect.poll(async () => { const last = seen; seen = await spans(); return seen.length > 0 && seen.join() === last.join(); }, { intervals: [200] }).toBe(true);
      return seen;
    };
    const kept = await rested();

    release();
    await expect(page.locator("[data-engine-switch]")).toBeVisible();
    await expect(page.locator("[data-card-reply]")).toHaveCount(1);
    await expect(banner.getByRole("button", { name: /^(Fix it|修复)$/ })).toBeVisible();
    const drawn = await rested();
    for (const [i, span] of drawn.entries()) expect(Math.abs(span - kept[i]), `${kept} became ${drawn}`).toBeLessThanOrEqual(1);
    expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1);
    if (process.env.PERSONA_BOT_SHOTS) await page.screenshot({ path: `${process.env.PERSONA_BOT_SHOTS}/after-paint-${width}.png` });
  });
}
