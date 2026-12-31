// A bot kept to Orca (docs/web/web.md "Bots kept to Orca") in the built app against synthetic data: its folder is blocked
// while its chat, its dialog, its card or its row is open, and later it is open again. Nothing of it is shown, asked for
// or sent meanwhile, what was typed stays here, and the bot of the same name on another computer works as ever.
// PERSONA_BOT_SHOTS=<directory> keeps the screenshots.
import type { Page, Route } from "@playwright/test";
import { AT, expect, MACHINE, MAIN_SESSION, test } from "./fixtures/mock-hub";

const SIZES = [["wide", { width: 1280, height: 860 }, "light"], ["phone", { width: 390, height: 844 }, "dark"]] as const;
const NOW = Date.parse(AT);
const REFUSED = { error: "This Bot is handled in Orca only, because its folder is blocked in Persona.", code: "bot_blocked", retryable: false, delivered: "none" };
const TITLE = "Handle this bot in Orca";
const SAID = "The login page needs a new form.";
const ASK = "Roll back or fix first?";
type Json = Record<string, unknown>;

/** Two computers with a bot of the same name and id; the one on `studio` can be blocked. */
function hub() {
  const row = (mid: string, facts: Json = {}): Json => ({
    id: `bot_${mid}:endpoint`, source: `bot_${mid}`, sessionKey: "endpoint", accountId: mid, provider: "bot", kind: "bot", title: "Helper", canSend: true, unreadCount: 0, rankTimeMs: NOW - 60_000, previewText: mid === "attic" ? "The backup finished." : "",
    bot: { botId: "b1", machineId: mid, machineName: mid === "attic" ? "Attic PC" : "Studio", sessionId: "home", agent: "claude", status: "needs_you", needsYou: 1, openItems: 1, ask: ASK, chatsAvailable: true, waiting: [{ id: "q1", sessionId: "side", chatTitle: "Login page", ask: ASK }], ...facts },
  });
  const chat = (mid: string, sid: string, title: string): Json => ({
    machine_id: mid, session_id: sid, title, agent: "claude", state: "idle", status: "idle", cwd: "/home/me/helper", updated_at: AT, state_since: AT, started_by_persona: true, pending_interactions: 0, space_kind: "orca",
    capabilities: { read: true, send: true, interrupt: true, approve: true }, bot: { id: "b1", name: "Helper", home: sid === "home" },
  });
  const card: Json = {
    id: "i1", machine_id: "studio", session_id: "side", session_title: "Login page", kind: "question", agent: "claude", created_at: AT, bot: { id: "b1", name: "Helper", home: false }, tool_name: "AskUserQuestion",
    questions: [{ question: ASK, header: "Next step", multi_select: false, options: [{ label: "Roll back", description: "" }, { label: "Fix first", description: "" }] }],
  };
  const idle = { status: "idle", needsYou: 0, openItems: 0, ask: undefined, waiting: [] };
  const state = {
    rows: [row("studio"), row("attic", idle)], cards: [card], refuse: undefined as RegExp | undefined,
    chats: [chat("studio", "home", "Helper"), chat("studio", "side", "Login page"), chat("attic", "home", "Helper")],
    asked: [] as string[], send: undefined as undefined | ((m: Json) => void),
  };
  const push = () => state.send?.({ type: "sessions", machine_id: "studio", sessions: state.chats.filter((c) => c.machine_id === "studio") });
  const api = ({ path, method }: { path: string; method: string }) => {
    if (path === "/machines") return { body: { machines: [MACHINE, { id: "studio", name: "Studio", online: true, os: "linux", host: "orca" }, { id: "attic", name: "Attic PC", online: true, os: "linux", host: "orca" }] } };
    if (path === "/agents") return { body: { sources: state.rows.map((r) => ({ source: r.source, enabled: true, accounts: [{ accountId: r.accountId, provider: "bot", displayName: r.title }] })) } };
    if (path === "/agents/sessions") return { body: { sessions: state.rows } };
    if (path === "/agents/prefs") return { body: { pins: [], view: {}, sections: [], assign: {} } };
    if (path === "/interactions") return { body: { interactions: state.cards } };
    if (path === "/sessions" && method === "GET") return { body: { sessions: [MAIN_SESSION, ...state.chats] } };
    const [, own, rest = ""] = /^(\/agents\/sessions\/bot_studio(?::|%3A)endpoint|\/sessions\/studio\/[^/]+|\/interactions\/i1)(\/.*)?$/.exec(path) ?? [];
    if (own) {
      if (rest) state.asked.push(`${method} ${path}`);
      if (rest && state.refuse?.test(path)) return { status: 403, body: REFUSED };
    }
    if (/\/chats$/.test(path)) return { body: { machineId: "studio", botId: "b1", canCreate: true, chats: [{ chatId: "c1", sessionId: "home", home: true, title: "Home" }, { chatId: "c2", sessionId: "side", title: "Login page" }] } };
    if (/^\/agents\/sessions\/bot_/.test(path) && !rest) return { body: { session: state.rows.find((r) => path.includes(String(r.accountId))) } };
    const session = /^\/sessions\/(studio|attic)\/([^/]+)(\/.*)?$/.exec(path);
    if (!session) return undefined;
    const found = state.chats.find((c) => c.machine_id === session[1] && c.session_id === session[2]);
    if (session[3] === "/items") return { body: { has_more: false, items: [{ id: "u", seq: 1, role: "user", kind: "text", text: "What is wrong?", ts: AT }, { id: "a", seq: 2, role: "assistant", kind: "text", text: SAID, ts: AT }] } };
    return session[3] ? { body: { ok: true } } : found ? { body: { session: found } } : { status: 404, body: { error: "no such session", code: "session_gone" } };
  };
  /** The folder is blocked: the bot's row, its chats and its card as the hub tells them then. */
  const block = () => {
    state.refuse = /./;
    state.rows = [{ ...row("studio", { sessionId: undefined, chatsAvailable: undefined, ask: undefined, blocked: true, waiting: [{ id: "q1", terminalOnly: true }] }), canSend: false }, state.rows[1]];
    state.chats = state.chats.filter((c) => c.machine_id !== "studio");
    state.cards = [{ ...card, terminal_only: true, answer_in: "orca", bot: { ...(card.bot as Json), blocked: true } }];
  };
  const tell = () => { state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] }); push(); state.send!({ type: "interaction", interaction: state.cards[0] }); };
  const lift = () => {
    state.refuse = undefined;
    state.rows = [row("studio", { ...idle, sessionId: undefined }), state.rows[1]];
  };
  const back = () => { state.chats = [chat("studio", "home", "Helper"), chat("studio", "side", "Login page"), ...state.chats]; };
  return { state, options: { api, onSocketMessage: (_: Json, send: (m: Json) => void) => { state.send = send; } }, block, tell, lift, back, push, card };
}

const main = (page: Page) => page.locator("main");
const notice = (page: Page) => page.locator("[data-bot-blocked]");
const composer = async (page: Page) => {
  const box = page.locator("textarea[data-composer-input]").first(), folded = page.locator("[data-composer-collapsed-bar]");
  await expect(box.or(folded).first()).toBeVisible();
  if (!(await box.isVisible())) await folded.click();
  return box;
};
const shot = async (page: Page, name: string) => { if (process.env.PERSONA_BOT_SHOTS) { await page.waitForTimeout(350); await page.screenshot({ path: `${process.env.PERSONA_BOT_SHOTS}/blocked-${name}.png` }); } };
/** What of the waiting question the page has anywhere, attributes included: its words, its choices, its chat's name. */
const told = async (page: Page) => { const html = await page.content(); return [ASK, "Roll back", "Fix first", "Next step", "Login page"].filter((word) => html.includes(word)); };
const refusals = (page: Page, ...more: number[]) => page.on("response", (r) => { if ([403, ...more].includes(r.status())) test.info().annotations.push({ type: `expected-http-${r.status()}`, description: r.url() }); });

for (const [size, viewport, theme] of SIZES) {
  test(`an open chat gives way at once, keeps what was typed and comes back by itself later (${size})`, async ({ openApp, page }) => {
    refusals(page);
    const h = hub();
    await openApp({ ...h.options, viewport, theme, path: "/s/studio/side" });
    await expect(main(page).getByText(SAID)).toBeVisible();
    await expect(page.locator("[data-pending-card]")).toContainText(ASK);
    const own = page.locator("[data-pending-card] textarea").first();
    await own.fill("Neither, wait");
    const box = await composer(page);
    await box.fill("Ask Mia before Friday");
    await page.waitForTimeout(400);
    // a page of it that is on its way when the block comes
    let land = () => {};
    await page.route("**/sessions/studio/side/**", async (route) => { await new Promise<void>((r) => { land = r; }); await route.fulfill({ json: { has_more: false, items: [{ id: "z", seq: 3, role: "assistant", kind: "text", text: "Late words", ts: AT }] } }); });
    h.state.send!({ type: "items", machine_id: "studio", session_id: "side", from_seq: 9, items: [{ id: "n", seq: 9, role: "assistant", kind: "text", text: "Half a reply", ts: AT }] });
    h.block();
    h.tell();
    await expect(notice(page)).toContainText(TITLE);
    await expect(main(page).getByRole("heading", { level: 1 })).toHaveText("Helper");
    land();
    await expect(notice(page)).toContainText("Ask Mia before Friday");
    for (const gone of [SAID, ASK, "Late words", "Half a reply", "Login page"]) await expect(main(page)).not.toContainText(gone);
    await expect(page.locator("textarea, [data-pending-card], [data-composer-collapsed-bar]")).toHaveCount(0);
    expect(new URL(page.url()).pathname).toBe("/s/studio/side");
    await expect(page).not.toHaveTitle(/Login page/);
    await page.unroute("**/sessions/studio/side/**");
    // no key reaches it, and nothing is asked for it by itself
    h.state.asked = [];
    await page.keyboard.press("1");
    await page.keyboard.press("Enter");
    h.state.send!({ type: "items", machine_id: "studio", session_id: "side", from_seq: 10, items: [{ id: "n2", seq: 10, role: "assistant", kind: "text", text: "More of it", ts: AT }] });
    h.push();
    await page.waitForTimeout(800);
    expect(h.state.asked).toEqual([]);
    await expect(main(page)).not.toContainText("More of it");
    expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1);
    await shot(page, `chat-${size}`);

    // still so after a reload that reads nothing
    const away = async (route: Route) => { test.info().annotations.push({ type: "expected-http-502", description: route.request().url() }); await route.fulfill({ status: 502, json: { error: "away" } }); };
    await page.route("**/api/v1/agents/sessions", away);
    await page.route("**/api/v1/sessions**", away);
    await page.addInitScript(({ said }) => {
      new MutationObserver(() => { if (document.body?.innerText.includes(said)) (window as { flashed?: boolean }).flashed = true; }).observe(document, { subtree: true, childList: true, characterData: true });
    }, { said: SAID });
    await page.reload();
    await expect(notice(page)).toContainText("Ask Mia before Friday");
    expect(await page.evaluate(() => (window as { flashed?: boolean }).flashed)).toBeUndefined();
    await page.unroute("**/api/v1/agents/sessions");
    await page.unroute("**/api/v1/sessions**");

    // open again: the bot first, the chat once a list has it
    h.lift();
    h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
    await page.waitForTimeout(600);
    await expect(notice(page)).toBeVisible();
    h.back();
    h.state.cards = [h.card];
    h.push();
    h.state.send!({ type: "interaction", interaction: h.card });
    await expect(main(page).getByText(SAID)).toBeVisible();
    await expect(notice(page)).toHaveCount(0);
    await expect(await composer(page)).toHaveValue("Ask Mia before Friday");
    await expect(own).toHaveValue("Neither, wait"); // the card is open for an answer again, with the one begun
    expect(h.state.asked.filter((a) => a.startsWith("POST") && !a.endsWith("/seen"))).toEqual([]);
  });

  test(`its row stays in its place and opens nothing of it, and its twin works (${size})`, async ({ openApp, page }) => {
    const h = hub();
    h.block();
    await openApp({ ...h.options, viewport, theme, path: "/inbox" });
    const phone = size === "phone", drawer = () => page.getByRole("button", { name: /^Sidebar/ }).first().click();
    // the card is there, and says where to handle it: nothing of what it asks, though this server sends that
    await expect(main(page).locator("a, button").filter({ hasText: TITLE }).first()).toBeVisible();
    expect(await told(page)).toEqual([]);
    if (phone) await drawer();
    const rows = page.locator("[data-sidebar-column] a:has([data-bot-avatar])").filter({ hasText: "Helper" });
    await expect(rows).toHaveCount(2);
    await expect(page.locator("[data-bot-question]")).toContainText("Open it in Orca"); // what waits, still one
    if (!phone) {
      await rows.first().hover();
      await expect(page.locator("[data-sidebar-row-hover-card]")).toContainText(TITLE);
    }
    await shot(page, `row-${size}`);
    await rows.first().click();
    await expect(notice(page)).toContainText(TITLE);
    await expect(main(page)).not.toContainText(SAID);
    await page.waitForTimeout(500);
    expect(h.state.asked).toEqual([]);
    if (phone) await drawer();
    await rows.last().click();
    await expect.poll(() => new URL(page.url()).pathname).toBe("/s/attic/home");
    await expect(main(page).getByText(SAID)).toBeVisible();
    await expect(await composer(page)).toBeEnabled();
  });

  test(`a link nobody has a row for is told by the refusal, and an answer that is refused stays unanswered (${size})`, async ({ openApp, page }) => {
    refusals(page);
    const h = hub();
    await openApp({ ...h.options, viewport, theme, path: "/s/studio/side" });
    await expect(page.locator("[data-pending-card]")).toContainText(ASK);
    h.state.refuse = /\/resolve$/; // blocked, and nothing has told this page
    await page.locator("[data-pending-card]").getByText("Roll back", { exact: true }).click();
    await expect(notice(page)).toContainText(TITLE);
    expect(h.state.asked.filter((a) => a.endsWith("/resolve"))).toHaveLength(1);
    await page.goto(new URL("/inbox", page.url()).href);
    await expect(main(page).locator("a, button").filter({ hasText: ASK }).first()).toBeVisible(); // it waits as before
    h.state.refuse = /./;
    h.state.chats = h.state.chats.filter((c) => c.machine_id !== "studio");
    h.state.rows = h.state.rows.slice(1);
    await page.evaluate(() => { for (const k of Object.keys(localStorage)) if (k.endsWith(":bots-blocked")) localStorage.removeItem(k); });
    await page.goto(new URL("/s/studio/side", page.url()).href);
    await expect(notice(page)).toContainText(TITLE);
    await expect(main(page)).not.toContainText(SAID);
    await shot(page, `link-${size}`);
  });
}

test("a bot nobody blocked is not taken for one: a hidden, offline or older one", async ({ openApp, page }) => {
  const h = hub();
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/s/studio/side" });
  await expect(main(page).getByText(SAID)).toBeVisible();
  const [studio, attic] = h.state.rows as [Json, Json];
  h.state.rows = [{ ...studio, canSend: false, bot: { ...(studio.bot as Json), status: "unavailable", sessionId: undefined, chatsAvailable: undefined, ask: undefined, waiting: [{ id: "q1", terminalOnly: true }] } }, attic];
  h.state.send!({ type: "agents", session_ids: [] });
  await page.waitForTimeout(600);
  await expect(main(page).getByText(SAID)).toBeVisible();
  await expect(notice(page)).toHaveCount(0);
});

test("its list of chats closes with it, and by account the group's own row tells it", async ({ openApp, page }) => {
  const h = hub();
  const owner = { kind: "hub_public", hub_scope: "mock", manager_id: "mock" };
  const shown = [{ scope: "web:regular", region_id: "core/conversation.header", entries: [{ id: "core/conversation.bot-chats", visibility: "pinned", binding: { hosts: ["web"] } }] }];
  let revision = 1;
  // the whole list hears nothing new: it goes on with the row it had
  const old = [...h.state.rows];
  const api: typeof h.options.api = (request) => {
    const q = new URLSearchParams((request as { search?: string }).search);
    if (request.path === "/navigation/placements") return { body: { layout: { owner, revision: "mock-1", baseline: [], overrides: shown }, recommendation: { digest: "mock", baseline: [] }, effective: shown } };
    if (request.path === "/agents/sessions") {
      const group = q.get("group"), rows = group ? h.state.rows.filter((r) => r.accountId === group) : old;
      if (q.has("counts")) return { body: { total: rows.length, revision: `r${revision}`, machine: {}, project: {}, state: {}, group: group ? {} : { studio: 1, attic: 1 } } };
      return { body: { sessions: q.has("since") && (!group || q.get("since") === `r${revision}`) ? [] : rows, remove: [], added: [], has_more: false, total: rows.length, revision: `r${revision}` } };
    }
    if (request.path === "/sessions" && q.has("counts")) return { body: { total: 0, revision: "s1", machine: {}, project: {}, state: {}, group: {} } };
    if (request.path === "/sessions") return { body: { sessions: h.state.chats, remove: [], added: [], has_more: false, total: h.state.chats.length, revision: "s1" } };
    return h.options.api(request);
  };
  await openApp({
    ...h.options, api, viewport: SIZES[0][1], path: "/s/studio/home", storage: { "persona.personalBrowseBy": "group" },
    features: ["sessions_list", "ui_placements_v1", "ui_placements_entry_presentation_v1"], hello: { ui_placements_owner: owner },
  });
  await page.getByTestId("bot-chats-action").click();
  await expect(page.getByTestId("bot-chat-new")).toBeVisible();
  h.block();
  h.state.refuse = undefined; // so that no refusal says it first
  revision++;
  await page.clock.setFixedTime(new Date(NOW + 5_000)); // a list reads once in two seconds at most
  h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
  await expect(notice(page)).toContainText(TITLE);
  await expect(page.locator("[data-bot-chats], [role=dialog]")).toHaveCount(0);
  await expect(main(page).getByRole("heading", { level: 1 })).toHaveText("Helper");
});

for (const [how, end] of [["refused", { status: 403, json: REFUSED }], ["taken", { json: { ok: true } }], ["without an answer", { status: 502, json: { error: "away", code: "node_unreachable", delivered: "unknown" } }]] as const) {
  test(`a message on its way when the block comes: ${how}`, async ({ openApp, page }) => {
    refusals(page);
    page.on("response", (r) => { if (r.status() === 502) test.info().annotations.push({ type: "expected-http-502", description: r.url() }); });
    const h = hub();
    h.state.cards = [];
    await openApp({ ...h.options, viewport: SIZES[0][1], path: "/s/studio/home" });
    let land = () => {}, posts = 0;
    await page.route("**/sessions/studio/home/messages", async (route) => { posts++; await new Promise<void>((r) => { land = r; }); await route.fulfill(end); });
    const box = await composer(page);
    await box.fill("Water the plants");
    await box.press("Enter");
    await expect.poll(() => posts).toBe(1);
    h.block();
    h.tell();
    await expect(notice(page)).toContainText(TITLE);
    land();
    await page.waitForTimeout(500);
    const kept = notice(page).locator("[data-bot-kept]");
    if (how === "taken") await expect(kept.locator("li")).toHaveCount(0);
    else await expect(kept).toContainText("Water the plants");
    if (how === "without an answer") await expect(kept).toContainText("It isn’t certain whether this one arrived.");
    await shot(page, `sent-${how.split(" ")[0]}`);
    // open again: it is there with its Retry, and nothing went by itself
    h.lift();
    h.back();
    h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
    h.push();
    await expect(main(page).getByText(SAID)).toBeVisible();
    await page.waitForTimeout(500);
    expect(posts).toBe(1);
    if (how === "refused") await expect(main(page).getByText("Water the plants")).toBeVisible();
  });
}

// An open subscription only goes quiet: each of the three things the hub sends then says it alone, with nothing refused.
for (const [size, viewport, theme] of SIZES) for (const word of ["the bot's row", "the card", "a refused subscription"]) {
  test(`an open chat that only goes quiet closes with ${word} (${size})`, async ({ openApp, page }) => {
    const h = hub();
    await openApp({ ...h.options, viewport, theme, path: "/s/studio/side" });
    await expect(main(page).getByText(SAID)).toBeVisible();
    await expect(page.locator("[data-pending-card]")).toContainText(ASK);
    // quiet, or a history that cannot be read for another reason: neither says that it is blocked
    h.state.send!({ type: "error", machine_id: "studio", session_id: "side", backlog: true, incomplete: true, code: "node_unreachable", retryable: true, error: "The computer did not answer." });
    h.state.send!({ type: "error", machine_id: "attic", session_id: "side", backlog: true, incomplete: true, code: "bot_blocked", retryable: false, delivered: "none", error: REFUSED.error }); // another computer's
    await page.waitForTimeout(600);
    await expect(notice(page)).toHaveCount(0);
    h.block();
    h.state.refuse = undefined;
    if (word === "the bot's row") h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
    else if (word === "the card") h.state.send!({ type: "interaction", interaction: h.state.cards[0] });
    else h.state.send!({ type: "error", machine_id: "studio", session_id: "side", backlog: true, incomplete: true, code: "bot_blocked", retryable: false, delivered: "none", error: REFUSED.error });
    await expect(notice(page)).toContainText(TITLE);
    await expect(main(page)).not.toContainText(SAID);
  });
}

// The owner's decision: while the folder is blocked a question that waits says that it waits and where it is handled, and nothing else.
for (const how of ["its card, with all it asks (an older server)", "its card, without that", "the bot's row alone", "a refusal of its chat alone"] as const) {
  test(`a question that waits says no more what it asks, told by ${how}`, async ({ openApp, page }) => {
    refusals(page);
    const h = hub(), posts: string[] = [], full = h.card, row = how === "the bot's row alone", refusal = how === "a refusal of its chat alone";
    let held: Promise<void> | undefined;
    await page.route("**/api/v1/interactions", async (route) => { const late = held; if (!late) return route.fallback(); await late; await route.fulfill({ json: { interactions: [full] } }).catch(() => {}); });
    await openApp({ ...h.options, viewport: SIZES[0][1], path: "/requests/i1" });
    page.on("request", (r) => { if (r.method() !== "GET" && /\/(messages|chats|resolve)/.test(r.url())) posts.push(r.url()); });
    const card = page.locator("[data-pending-card]"), inbox = main(page).locator("a").filter({ hasText: "Studio" }), count = page.locator("[data-sidebar-column] a:has([data-bot-avatar])").first();
    await expect(card).toContainText(ASK);
    await card.locator("textarea, input[type=text]").first().fill("Ask Mia first");
    // a list of the waiting questions that left before the block, and comes after it
    let release = () => {};
    held = new Promise((done) => { release = done; });
    h.state.send!({ type: "hello", server_version: "demo", hub_name: "Demo hub", features: [], stream: "second" });
    await page.waitForTimeout(300);
    h.block();
    if (row) h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
    else if (refusal) h.state.send!({ type: "error", machine_id: "studio", session_id: "side", backlog: true, incomplete: true, code: "bot_blocked", retryable: false, delivered: "none", error: REFUSED.error });
    else h.state.send!({ type: "interaction", interaction: how.includes("older") ? h.state.cards[0] : { ...h.state.cards[0], questions: undefined, session_title: undefined } });
    await expect(card).toContainText(TITLE);
    release();
    held = undefined;
    await page.waitForTimeout(500);
    await expect(card).toContainText(TITLE);
    await count.hover();
    // only the bot's row speaks for the bot; a card and a refusal say it of this one chat
    if (row) await expect(page.locator("[data-sidebar-row-hover-card]")).toContainText(TITLE);
    else await expect(page.locator("[data-sidebar-row-hover-card]")).toContainText("Needs you");
    expect(await told(page)).toEqual([]);
    expect(await page.content()).not.toContain("Ask Mia first");
    await expect(card.getByRole("button", { name: /Roll back|Submit|Send/ })).toHaveCount(0);
    await expect(main(page)).not.toContainText("Answered");
    await page.evaluate(() => { history.pushState(null, "", "/inbox"); dispatchEvent(new PopStateEvent("popstate")); });
    await expect(inbox).toHaveCount(1); // in its place, once
    await expect(inbox).toContainText(TITLE);
    await expect(inbox).not.toContainText(/Untitled|New chat/); // its name is left out, not missing
    expect(await told(page)).toEqual([]);
    if (!refusal) await expect(count).toContainText("1");
    // it is over: the hub tells the card again, or this page asks for it where nobody told it of the card
    h.lift();
    h.back();
    h.state.cards = [full];
    h.state.rows = [{ ...h.state.rows[0], bot: { ...(h.state.rows[0].bot as Json), status: "needs_you", needsYou: 1, openItems: 1, waiting: [{ id: "q1", sessionId: "side", chatTitle: "Login page", ask: ASK }], ask: ASK } }, h.state.rows[1]];
    h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
    h.push();
    if (!row && !refusal) h.state.send!({ type: "interaction", interaction: full });
    await expect(inbox).toContainText(ASK);
    await page.evaluate(() => { history.pushState(null, "", "/requests/i1"); dispatchEvent(new PopStateEvent("popstate")); });
    await expect(card).toContainText(ASK);
    await expect(card.locator("textarea, input[type=text]").first()).toHaveValue("Ask Mia first");
    expect(posts).toEqual([]);
  });
}

// Two rows can be of one bot, and a list can have a copy from before the block: what one row says of the bot holds for both.
test("a row from before the block says nothing of what its bot asks once another row of the bot says that it is blocked", async ({ openApp, page }) => {
  refusals(page);
  const h = hub(), [studio, attic] = h.state.rows as [Json, Json];
  h.state.cards = [];
  // the chat that asks is in no list of sessions, so nothing but the bot's block speaks for it; the third has no waiting entries at all
  const copy = (name: string, bot: Json): Json => ({ ...studio, id: `bot_${name}:endpoint`, source: `bot_${name}`, accountId: name, title: `${name} helper`, previewText: "The key is under the mat.", bot: { ...(studio.bot as Json), sessionId: undefined, ...bot } });
  const old = copy("second", { waiting: [{ id: "q9", sessionId: "elsewhere", chatTitle: "Login page", ask: ASK }] }), plain = copy("third", { waiting: undefined });
  h.state.rows = [studio, old, plain, attic];
  let changed: Json[] = [], revision = 1, late: Promise<void> | undefined;
  const read: string[] = [];
  await page.route(/\/api\/v1\/agents\/sessions\?/, async (route) => {
    const q = new URL(route.request().url()).searchParams, since = q.get("since"), was = { sessions: h.state.rows, changed, revision: `r${revision}` };
    if (q.has("counts")) return route.fulfill({ json: { total: 3, revision: was.revision, machine: {}, project: {}, state: {}, group: {} } });
    const wait = late;
    late = undefined;
    if (wait) await wait; // what it had when it was asked
    return route.fulfill({ json: { sessions: since ? (since === was.revision ? [] : was.changed) : was.sessions, remove: [], added: [], has_more: false, total: 3, revision: was.revision } });
  });
  page.on("request", (r) => { if (/bot_second.*messages/.test(r.url())) read.push(r.url()); });
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/inbox", features: ["sessions_list", "agents_sessions_list"] });
  const rows = page.locator("[data-sidebar-column] a:has([data-bot-avatar])"), line = page.locator("[data-sidebar-column] a[href*=elsewhere]"), second = rows.filter({ hasText: "second helper" }), third = rows.filter({ hasText: "third helper" });
  await expect(line).toContainText(ASK);
  await expect(third).toContainText(ASK);
  const go = (path: string) => page.evaluate((to) => { history.pushState(null, "", to); dispatchEvent(new PopStateEvent("popstate")); }, path);
  const tell = async (row: Json) => { changed = [row]; revision++; await page.clock.setFixedTime(new Date(NOW + revision * 5_000)); h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] }); };
  h.block();
  const blocked = h.state.rows[0];
  h.state.rows = [blocked, old, plain, attic];
  await tell(blocked);
  await expect(line).toContainText("Open it in Orca");
  expect(await told(page)).toEqual([]);
  for (const row of [second, third]) await expect(row).toContainText("1"); // counted as before
  for (const row of [second, line, third]) {
    await row.hover();
    await expect(page.locator("[data-sidebar-row-hover-card]")).toContainText(TITLE);
  }
  expect(await told(page)).toEqual([]);
  await go("/a/bot_second%3Aendpoint");
  await expect(notice(page)).toContainText(TITLE); // its own page is of that bot too
  expect(read).toEqual([]);
  expect(await page.content()).not.toContain("under the mat");
  // over with the row that said so, in every copy
  h.state.refuse = undefined;
  h.state.rows = [studio, old, plain, attic];
  await tell(studio);
  await expect(notice(page)).toHaveCount(0);
  await expect(line).toContainText(ASK);
  await expect(third).toContainText(ASK);
  // a list that was asked before the block and answers after it: what is read next has the last word
  let answer = () => {};
  late = new Promise((done) => { answer = done; });
  await tell(studio);
  await page.waitForTimeout(200);
  h.block();
  h.state.rows = [h.state.rows[0], old, plain, attic];
  await tell(h.state.rows[0]);
  answer();
  await expect(line).toContainText("Open it in Orca");
  await page.waitForTimeout(600);
  expect(await told(page)).toEqual([]);
});

test("the Inbox still has five of five when one is of a blocked bot, without what a rule hides, a copy, or a word to find", async ({ openApp, page }) => {
  const h = hub(), [, side, attic] = h.state.chats as [Json, Json, Json], ordinary = (sid: string, over: Json = {}): Json => ({ ...h.card, id: `i-${sid}`, session_id: sid, session_title: `Chat ${sid}`, bot: undefined, questions: [{ question: `Ready with ${sid}?`, header: "", multi_select: false, options: [{ label: "Yes", description: "" }] }], ...over });
  const chats = (hidden: Json): Json[] => ["one", "two", "three", "four", "away"].map((sid) => ({ ...attic, machine_id: "studio", session_id: sid, title: `Chat ${sid}`, bot: undefined, ...(sid === "away" && { hidden_by_directory: true }) })).concat([{ ...side, ...hidden }]);
  const five = [h.card, ...["one", "two", "three", "four"].map((sid) => ordinary(sid))];
  h.state.cards = [...five, ordinary("away"), ordinary("one", { id: "i-copy", mirror_of: "i-one" })];
  h.state.rows = [h.state.rows[1]]; // the card alone says it
  h.state.chats = [...chats({}), attic];
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/inbox" });
  const inbox = main(page), rows = inbox.locator("a").filter({ hasText: "Studio" }), count = inbox.getByRole("heading", { name: /^Needs you/ });
  await expect(rows).toHaveCount(5);
  await expect(count).toContainText("5 agents");
  await expect(inbox).not.toContainText("Ready with away?");
  // the row of the chat as it is read just as the rule is set, then the card
  h.state.send!({ type: "sessions", machine_id: "studio", sessions: chats({ hidden_by_directory: true }) });
  h.state.cards = [{ ...h.card, terminal_only: true, answer_in: "orca", bot: { ...(h.card.bot as Json), blocked: true } }, ...h.state.cards.slice(1)];
  h.state.send!({ type: "interaction", interaction: h.state.cards[0] });
  await expect(rows.filter({ hasText: TITLE })).toHaveCount(1);
  await expect(rows).toHaveCount(5);
  await expect(count).toContainText("5 agents");
  await expect(inbox.getByText("Ready with one?")).toHaveCount(1); // not its copy too
  await expect(inbox).not.toContainText("Ready with away?");
  expect(await told(page)).toEqual([]);
  expect(await page.content()).not.toContain("/home/me/helper");
  // nothing of it to find, and nothing to answer with
  const search = inbox.getByRole("textbox").first();
  for (const word of ["Roll back", "Fix first", "Login page"]) {
    await search.fill(word);
    await expect(rows).toHaveCount(0);
  }
  await search.fill("Ready with two");
  await expect(rows).toHaveCount(1);
  await page.evaluate(() => { history.pushState(null, "", "/requests/i1"); dispatchEvent(new PopStateEvent("popstate")); });
  const card = page.locator("[data-pending-card]");
  await expect(card).toContainText(TITLE);
  await expect(card.locator("textarea, input, button")).toHaveCount(0);
});

test("a card without a bot keeps the name of the bot that its chat's row gave, and nothing of the chat", async ({ openApp, page }) => {
  const h = hub(), { bot: _, ...bare } = h.card;
  h.state.cards = [bare];
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/inbox" });
  const card = main(page).locator("a").filter({ hasText: "Studio" });
  await expect(card).toContainText("Helper");
  await expect(card).toContainText(ASK);
  h.block();
  h.state.cards = [bare];
  h.push(); // its chat leaves the list first
  h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
  await expect(card).toContainText(TITLE);
  await expect(card).toContainText("Helper has a question");
  expect(await told(page)).toEqual([]);
  h.lift();
  h.back();
  h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
  h.push();
  await expect(card).toContainText(ASK); // read again, as nobody told of it
  await expect(card).toHaveCount(1);
});

/** Notes each time one of `words` is anywhere in the page, from its first paint on, and what the Inbox counts. */
const watch = (page: Page, words: string[]) => page.addInitScript((all) => {
  const seen = { words: [] as string[], counts: [] as string[] };
  (window as { seen?: typeof seen }).seen = seen;
  new MutationObserver(() => {
    const html = document.documentElement?.outerHTML ?? "", count = /(\d+) agents?/.exec(document.querySelector("main")?.textContent ?? "")?.[1];
    for (const word of all) if (html.includes(word) && !seen.words.includes(word)) seen.words.push(word);
    if (count && seen.counts.at(-1) !== count) seen.counts.push(count);
  }).observe(document, { subtree: true, childList: true, characterData: true, attributes: true });
}, words);
const watched = (page: Page) => page.evaluate(() => (window as { seen?: { words: string[]; counts: string[] } }).seen!);
const WORDS = [ASK, "Roll back", "Next step", "Login page", "The summary of it", "/home/me/helper"];

// An older hub's card says nothing of a bot. What the page kept of its chat has to be enough, before any list is there and whatever comes late.
for (const [size, viewport, theme] of SIZES) {
  test(`a card without a bot has none of its words from the first paint of a reload on, and is back with its chat (${size})`, async ({ openApp, page }) => {
    refusals(page);
    const h = hub(), { bot: _, ...bare } = { ...h.card, summary: "The summary of it", cwd: "/home/me/helper" } as Json, posts: string[] = [];
    // the same session id on the other computer, and a chat that nobody said anything of
    const other = (id: string, over: Json): Json => ({ ...bare, id, summary: undefined, cwd: undefined, ...over });
    const twin = other("i2", { machine_id: "attic", session_title: "Backups", questions: [{ question: "Keep the old backup?", header: "", multi_select: false, options: [{ label: "Keep it", description: "" }] }] });
    const unknown = other("i3", { session_id: "elsewhere", session_title: "Ports", questions: [{ question: "Which port?", header: "", multi_select: false, options: [{ label: "8080", description: "" }] }] });
    h.state.cards = [bare, twin, unknown];
    page.on("request", (r) => { if (r.method() !== "GET" && /\/(messages|chats|resolve)/.test(r.url())) posts.push(r.url()); });
    await openApp({ ...h.options, viewport, theme, path: "/requests/i1" });
    const card = page.locator("[data-pending-card]"), inbox = main(page), rows = inbox.locator("a").filter({ hasText: /Studio|Attic PC/ });
    const go = (path: string) => page.evaluate((to) => { history.pushState(null, "", to); dispatchEvent(new PopStateEvent("popstate")); }, path);
    await expect(card).toContainText(ASK);
    await card.locator("textarea, input[type=text]").first().fill("Ask Mia first");
    await go("/inbox");
    await expect(rows).toHaveCount(3);
    h.block();
    h.state.cards = [bare, twin, unknown];
    h.push();
    h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
    await expect(rows.filter({ hasText: TITLE })).toHaveCount(1);
    // the hub sends every waiting card again now and then
    h.state.send!({ type: "interaction", interaction: bare });
    await page.waitForTimeout(300);
    await expect(rows.filter({ hasText: TITLE })).toContainText("Helper has a question");
    expect(await told(page)).toEqual([]);
    // a reload before the list of bots answers, then that, and the card once more
    let answer = () => {};
    const late = new Promise<void>((done) => { answer = done; }), hold = async (route: Route) => { await late; await route.fallback(); };
    await page.route("**/api/v1/agents/sessions**", hold);
    await watch(page, WORDS);
    await page.reload();
    await expect(rows.filter({ hasText: TITLE })).toHaveCount(1);
    await expect(rows).toHaveCount(3);
    h.state.send!({ type: "interaction", interaction: bare });
    answer();
    await expect(rows.filter({ hasText: TITLE })).toContainText("Helper has a question"); // its bot's row says that, by its id
    await expect(inbox.getByText("Keep the old backup?")).toBeVisible();
    await expect(inbox.getByText("Which port?")).toBeVisible();
    await shot(page, `card-reload-${size}`);
    await go("/requests/i1");
    await expect(card).toContainText(TITLE);
    await expect(card.locator("textarea, input, button")).toHaveCount(0);
    expect(await watched(page)).toMatchObject({ words: [] });
    await go("/inbox");
    await inbox.getByRole("textbox").first().fill("Roll back");
    await expect(rows).toHaveCount(0); // nothing of it to find
    expect(await page.evaluate(() => Object.entries(localStorage).filter(([key]) => key.endsWith(":bots-blocked")).map(([, value]) => value).join())).not.toMatch(/Helper|Login|Roll|helper/);
    // the block ended while no page was open
    h.lift();
    h.back();
    h.state.chats.push({ ...h.state.chats[0], machine_id: "attic", title: "Helper", bot: { id: "b1", name: "Helper", home: true } });
    await page.goto(new URL("/requests/i1", page.url()).href);
    await expect(card).toContainText(ASK);
    await expect(card.locator("textarea, input[type=text]").first()).toHaveValue("Ask Mia first");
    await go("/inbox");
    await expect(rows).toHaveCount(3);
    await expect(rows.filter({ hasText: TITLE })).toHaveCount(0);
    expect(posts).toEqual([]);
  });

  // The row of the asking chat was read as the rule was set, and says hidden. The card without the mark comes first, the list much later.
  for (const after of ["nothing hides it", "nothing hides it, and a refusal from inside the block is the last to come", "a rule still hides its folder", "a rule hides its folder from then on", "it is blocked once more, and a rule hides its folder after that", "a refusal alone tells of the next block, and a rule hides its folder after that", "the bot's row alone tells of the next block, and a rule hides its folder after that", "the bot's row alone tells of both blocks, its card alone whose the chat is, and a rule hides its folder after that", "a refusal alone tells of the next block, and nothing hides it after that"] as const) test(`the Inbox counts a card through the end of the block, when ${after} (${size})`, async ({ openApp, page }) => {
    const h = hub(), hides = !after.includes("nothing hides it"), rowOnly = after.includes("both blocks"), again = after.endsWith("after that"), posts: string[] = [], side = h.state.chats[1], open = h.card;
    const ordinary = (sid: string, over: Json = {}): Json => ({ ...h.card, id: `i-${sid}`, session_id: sid, session_title: `Chat ${sid}`, bot: undefined, questions: [{ question: `Ready with ${sid}?`, header: "", multi_select: false, options: [{ label: "Yes", description: "" }] }], ...over });
    const row = (sid: string, over: Json = {}): Json => ({ ...side, session_id: sid, title: `Chat ${sid}`, bot: undefined, ...over });
    const four = ["one", "two", "three", "four"], hidden = [row("away", { hidden_by_directory: true }), row("own", { session_hidden: true })];
    let listed = [...(rowOnly ? [] : [side]), ...four.map((sid) => row(sid))], exact: Json[] = [side, ...hidden], delta: { sessions: Json[]; remove: string[] } = { sessions: [], remove: [] }, revision = 1;
    const asked: string[] = [];
    const api: typeof h.options.api = (request) => {
      const { path, search = "" } = request as { path: string; search?: string }, q = new URLSearchParams(search);
      if (path !== "/sessions") return h.options.api(request);
      if (q.has("counts")) return { body: { total: listed.length, revision: `s${revision}`, machine: {}, project: {}, state: {}, group: {} } };
      if (q.has("session_id")) asked.push(q.get("session_id")!);
      const rows = q.has("session_id") ? exact.filter((c) => c.machine_id === q.get("machine_id") && c.session_id === q.get("session_id")) : q.has("since") ? (q.get("since") === `s${revision}` ? [] : delta.sessions) : listed;
      return { body: { sessions: rows, remove: q.has("since") && q.get("since") !== `s${revision}` ? delta.remove : [], added: [], has_more: false, total: listed.length, revision: `s${revision}` } };
    };
    /** The list of chats changed, and is read, once in two seconds at most. */
    const change = async (next: typeof delta) => {
      delta = next;
      revision++;
      await page.clock.setFixedTime(new Date(NOW + revision * 5_000));
      h.state.send!({ type: "sessions_list", revision: `s${revision}`, since: `s${revision - 1}`, changed: [["studio", "side"]] });
      await page.waitForTimeout(400);
    };
    h.state.cards = [open, ...four.map((sid) => ordinary(sid)), ordinary("away"), ordinary("own"), ordinary("one", { id: "i-copy", mirror_of: "i-one" })];
    page.on("request", (r) => { if (r.method() !== "GET" && /\/(messages|chats|resolve)/.test(r.url())) posts.push(r.url()); });
    await openApp({ ...h.options, api, viewport, theme, path: "/requests/i1", features: ["sessions_list", "sessions_lookup", "sessions_list_changes"] });
    const card = page.locator("[data-pending-card]"), rows = main(page).locator("a").filter({ hasText: "Studio" }), count = main(page).getByRole("heading", { name: /^Needs you/ });
    const go = (path: string) => page.evaluate((to) => { history.pushState(null, "", to); dispatchEvent(new PopStateEvent("popstate")); }, path);
    await expect(card).toContainText(ASK);
    await card.locator("textarea, input[type=text]").first().fill("Ask Mia first");
    await go("/inbox");
    await expect(rows).toHaveCount(5);
    h.block();
    h.state.cards = [h.state.cards[0], ...four.map((sid) => ordinary(sid)), ordinary("away"), ordinary("own"), ordinary("one", { id: "i-copy", mirror_of: "i-one" })];
    exact = after.endsWith("from then on") ? hidden : [{ ...side, hidden_by_directory: true }, ...hidden]; // or no row at all, which says as little
    listed = listed.filter((c) => c !== side);
    if (!rowOnly) h.state.send!({ type: "interaction", interaction: h.state.cards[0] });
    h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
    await change({ sessions: [], remove: [JSON.stringify(["studio", "side"])] });
    expect(asked).toContain("side");
    await expect(rows.filter({ hasText: TITLE })).toHaveCount(1);
    await expect(count).toContainText("5 agents");
    // from here on: what the Inbox counts, and whether it ever says the words
    await page.evaluate((words) => {
      const seen = { words: [] as string[], counts: [] as string[] };
      (window as { seen?: typeof seen }).seen = seen;
      const look = () => {
        const text = document.querySelector("main")?.textContent ?? "", now = /(\d+) agents?/.exec(text)?.[1] ?? "none";
        for (const word of words) if (text.includes(word) && !seen.words.includes(word)) seen.words.push(word);
        if (seen.counts.at(-1) !== now) seen.counts.push(now);
      };
      look();
      new MutationObserver(look).observe(document, { subtree: true, childList: true, characterData: true, attributes: true });
    }, [ASK, "Login page"]);
    h.lift();
    h.state.rows = [{ ...h.state.rows[0], bot: { ...(h.state.rows[0].bot as Json), status: "needs_you", needsYou: 1, openItems: 1, waiting: [{ id: "q1", terminalOnly: true }] } }, h.state.rows[1]];
    let answer = () => {}, tell = () => {};
    if (again) {
      // the first end: nothing hides the folder, and the answer that says so is late
      let read = 0;
      // what the hub says of its cards inside the block is late as well
      if (!hides) await page.route("**/api/v1/interactions", async (route) => { const has = h.state.cards, wait = new Promise<void>((done) => { tell = done; }); await wait; await route.fulfill({ json: { interactions: has } }).catch(() => {}); }, { times: 1 });
      const late = new Promise<void>((done) => { answer = done; });
      await page.route(/\/api\/v1\/sessions\?.*session_id=side/, async (route) => { if (read++) return route.fallback(); await late; await route.fulfill({ json: { sessions: [side], remove: [], added: [], has_more: false, total: 1, revision: "s2" } }); });
      h.state.send!({ type: "interaction", interaction: open });
      await expect.poll(() => read).toBe(1);
      if (after.startsWith("it is")) h.state.send!({ type: "interaction", interaction: h.state.cards[0] });
      else if (after.startsWith("a refusal")) h.state.send!({ type: "error", machine_id: "studio", session_id: "side", backlog: true, incomplete: true, code: "bot_blocked", retryable: false, delivered: "none", error: REFUSED.error });
      else {
        const lifted = h.state.rows;
        h.state.rows = [{ ...lifted[0], canSend: false, bot: { ...(lifted[0].bot as Json), blocked: true } }, lifted[1]];
        const told = page.waitForResponse((r) => new URL(r.url()).pathname.endsWith("/agents/sessions"));
        h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
        await told;
        await page.waitForTimeout(200);
        h.state.rows = lifted;
      }
      if (!hides) await page.waitForTimeout(300);
    }
    exact = hides ? [{ ...side, hidden_by_directory: true }, ...hidden] : hidden; // the hub has no row of it for the first moment, and sends the card again with that
    asked.length = 0;
    h.state.cards = [open, ...h.state.cards.slice(1)];
    h.state.send!({ type: "interaction", interaction: open });
    if (!hides) {
      await expect.poll(() => asked.includes("side")).toBe(true);
      await page.waitForTimeout(200);
      await expect(rows.filter({ hasText: TITLE })).toHaveCount(1); // still there, and says nothing yet
      exact = [side, ...hidden];
    }
    h.state.send!({ type: "interaction", interaction: open });
    h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
    answer();
    tell();
    if (again) await page.waitForTimeout(300);
    if (hides) await expect(rows).toHaveCount(4);
    else await expect(rows.filter({ hasText: ASK })).toHaveCount(1);
    expect(asked.filter((sid) => sid === "side").length).toBeGreaterThan(0); // its row was read, without waiting for the list
    if (!hides) { listed = [side, ...listed]; await change({ sessions: [side], remove: [] }); }
    if (after.includes("the last to come")) {
      asked.length = 0;
      for (let i = 0; i < 2; i++) h.state.send!({ type: "error", machine_id: "studio", session_id: "side", backlog: true, incomplete: true, code: "bot_blocked", retryable: false, delivered: "none", error: REFUSED.error });
      await expect.poll(() => asked.filter((sid) => sid === "side").length).toBe(1); // the hub says that the card is open, and has the row
      await expect(rows.filter({ hasText: ASK })).toHaveCount(1);
    }
    await page.waitForTimeout(500);
    expect(await watched(page)).toEqual(hides ? { words: [], counts: ["5", "4"] } : { words: [ASK, "Login page"], counts: ["5"] });
    await expect(main(page)).not.toContainText(/Ready with (away|own)\?|Answered/);
    await expect(main(page).getByText("Ready with one?")).toHaveCount(1); // not its copy too
    if (!hides) {
      await go("/s/studio/side"); // its chat is open too
      await expect(main(page).getByText(SAID)).toBeVisible();
      await expect(notice(page)).toHaveCount(0);
    }
    await go("/requests/i1");
    await expect(card.locator("textarea, input[type=text]").first()).toHaveValue("Ask Mia first");
    expect(posts).toEqual([]);
  });
}

// A rule can be about the folder that one chat works in alone: its card or a refusal says so, the bot's row does not. The samples are
// what the server sends then (docs/web/web.md "Bots kept to Orca"): Orca itself has no such chat to show.
for (const how of ["its card", "a refusal"] as const) {
  test(`one chat that is kept to Orca by itself closes alone, told by ${how}, and opens with a list that has it`, async ({ openApp, page }) => {
    refusals(page);
    const h = hub(), posts: string[] = [], [studio, attic] = h.state.rows as [Json, Json], all = h.state.chats;
    const pane = (id: string, sid: string) => ({ id, kind: "pane", target: { mid: "studio", sid } });
    const split = JSON.stringify({ layout: { kind: "split", id: "r", direction: "horizontal", sizes: [50, 50], children: [pane("p1", "side"), pane("p2", "home")] }, focusedPaneId: "p1", activePreset: "cols-2" });
    await openApp({ ...h.options, viewport: { width: 1500, height: 860 }, path: "/inbox", storage: { "persona.splitStage.v1": split } });
    await page.goto(new URL("/split", page.url()).href);
    const panes = page.locator("[data-split-pane]"), side = panes.first(), home = panes.last(), line = page.locator("[data-bot-question]").first(), row = page.locator("[data-sidebar-column] a:has([data-bot-avatar])").first();
    await expect(said(page)).toHaveCount(2);
    // a pane's box is folded until it is used
    const box = async (pane: typeof side) => { const input = pane.locator("textarea[data-composer-input]"), bar = pane.locator("[data-composer-collapsed-bar]"); await expect(input.or(bar).first()).toBeVisible(); if (!(await input.isVisible())) await bar.click(); return input; };
    await (await box(side)).fill("half a thought");
    page.on("request", (r) => { if (r.method() !== "GET" && /\/(messages|chats|resolve)/.test(r.url())) posts.push(r.url()); });
    h.state.refuse = /\/sessions\/studio\/side\//;
    h.state.chats = all.filter((c) => c.session_id !== "side");
    h.state.cards = [{ id: "i1", manager: "assistant", machine_id: "studio", session_id: "side", bot: { id: "b1", name: "Helper", home: false, blocked: true }, kind: "question", created_at: AT, terminal_only: true, answer_in: "orca", questions: [{ question: "Answer it in Orca, on the computer or in its phone app.", multi_select: false, options: [] }], resumable: true, agent: "claude", agent_label: "Claude", card: { card_class: "answer" } }];
    if (how === "its card") h.state.send!({ type: "interaction", interaction: h.state.cards[0] });
    else h.state.send!({ type: "error", machine_id: "studio", session_id: "side", backlog: true, incomplete: true, code: "bot_blocked", retryable: false, delivered: "none", error: REFUSED.error });
    await expect(side.locator("[data-bot-blocked]")).toContainText(TITLE);
    await expect(side).toContainText("half a thought");
    await expect(home).toContainText(SAID);
    await expect(await box(home)).toBeEnabled();
    await expect(line).toContainText("Open it in Orca"); // the row from before that is in the sidebar still
    expect((await told(page)).filter((word) => word !== "Login page")).toEqual([]);
    await row.hover(); // the bot itself is not blocked
    await expect(page.locator("[data-sidebar-row-hover-card]")).toBeVisible();
    await expect(page.locator("[data-sidebar-row-hover-card]")).not.toContainText(TITLE);
    // the bot's row comes without the mark, and names its Home Chat; the list lacks the one chat
    const now = (over: Json) => { h.state.rows = [{ ...studio, bot: { ...(studio.bot as Json), ask: undefined, waiting: [{ id: "q1", terminalOnly: true }], ...over } }, attic]; h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] }); h.push(); };
    now({});
    await page.waitForTimeout(2300); // a list reads once in two seconds at most
    await expect(page.locator("[data-bot-blocked]")).toHaveCount(1);
    await expect(home).toContainText(SAID);
    expect(await told(page)).toEqual([]);
    // then its bot is blocked as well, and is open again: the one chat still is not
    now({ blocked: true, sessionId: undefined, chatsAvailable: undefined });
    await expect(page.locator("[data-bot-blocked]")).toHaveCount(2);
    now({});
    await expect(home).toContainText(SAID);
    await expect(side.locator("[data-bot-blocked]")).toContainText(TITLE);
    await page.reload();
    await expect(home).toContainText(SAID);
    await expect(side.locator("[data-bot-blocked]")).toContainText("half a thought");
    // a list has it again
    h.state.refuse = undefined;
    h.state.chats = all;
    h.push();
    await expect(said(page)).toHaveCount(2);
    await expect(await box(side)).toHaveValue("half a thought");
    expect(posts).toEqual([]);
  });
}

test("a row by hand with the mark and no bot's id is shut by itself, and no chat with it", async ({ openApp, page }) => {
  const h = hub(), hand = (bot?: Json): Json => ({ id: "bot_hand:endpoint", source: "bot_hand", sessionKey: "endpoint", accountId: "hand", provider: "bot", kind: "bot", title: "Site helper", canSend: !bot, unreadCount: 0, rankTimeMs: NOW - 30_000, previewText: "", ...(bot && { bot }) });
  const base = h.options.api, own = h.state.rows;
  let row = hand();
  h.state.rows = [row, ...own];
  const api: typeof base = (request) => (decodeURIComponent(request.path).startsWith("/agents/sessions/bot_hand:endpoint") ? { body: request.path.endsWith("/messages") ? { messages: [] } : { session: row } } : base(request));
  await openApp({ ...h.options, api, viewport: SIZES[0][1], path: "/s/studio/side" });
  await expect(main(page).getByText(SAID)).toBeVisible();
  row = hand({ machineId: "studio", status: "idle", needsYou: 0, openItems: 0, blocked: true });
  h.state.rows = [row, ...own];
  h.state.send!({ type: "agents", session_ids: ["bot_hand:endpoint"] });
  const link = page.locator("[data-sidebar-column] a").filter({ hasText: "Site helper" });
  await expect(link).toBeVisible();
  await page.waitForTimeout(2300);
  await expect(notice(page)).toHaveCount(0); // whose chat it is, the row does not say
  await expect(main(page).getByText(SAID)).toBeVisible();
  await link.click();
  await expect(notice(page)).toContainText(TITLE);
  h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] }); // the bot's own row, which is open
  await page.waitForTimeout(2300);
  await expect(notice(page)).toContainText(TITLE);
  row = hand();
  h.state.rows = [row, ...own];
  h.state.send!({ type: "agents", session_ids: ["bot_hand:endpoint"] });
  await expect(notice(page)).toHaveCount(0);
});

test("a question without its words is not taken for one of a blocked bot, and its twin keeps its own", async ({ openApp, page }) => {
  const h = hub(), twin = { ...h.card, id: "i2", machine_id: "attic", session_id: "home", session_title: "Backups", questions: [{ question: "Keep the old backup?", header: "", multi_select: false, options: [{ label: "Keep it", description: "" }] }] };
  h.state.cards = [{ ...h.card, questions: undefined, session_title: undefined }, twin];
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/inbox" });
  const rows = main(page).locator("a").filter({ hasText: /Studio|Attic PC/ });
  await expect(rows).toHaveCount(2);
  await expect(main(page)).not.toContainText(TITLE);
  h.block();
  h.tell();
  await expect(rows.filter({ hasText: "Studio" })).toContainText(TITLE);
  await expect(rows.filter({ hasText: "Attic PC" })).toContainText("Keep the old backup?");
});

test("the server or the computer starts again while it is blocked: the card is gone, not answered, and stays gone", async ({ openApp, page }) => {
  refusals(page);
  const h = hub();
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/inbox" });
  const waits = page.locator("[data-bot-question]");
  await expect(main(page).locator("a, button").filter({ hasText: ASK }).first()).toBeVisible();
  h.block();
  h.tell();
  const card = main(page).locator("a, button").filter({ hasText: TITLE });
  await expect(waits).toContainText("Open it in Orca");
  await expect(card.first()).toBeVisible(); // it still waits
  await expect(main(page)).not.toContainText(ASK);
  // it starts again: another stream, and a list of cards without it
  h.state.cards = [];
  h.state.send!({ type: "hello", server_version: "demo", hub_name: "Demo hub", features: [], stream: "second" });
  await expect(card).toHaveCount(0);
  await expect(main(page)).not.toContainText("Answered");
  const row = page.locator("[data-sidebar-column] a:has([data-bot-avatar])").first();
  await expect(row).toContainText("1"); // what waits is still counted, and its line says where
  await expect(waits).toContainText("Open it in Orca");
  await page.reload();
  await expect(waits).toContainText("Open it in Orca");
  await expect(card).toHaveCount(0);
  // open again: the question still waits in Orca, and is not put up here
  h.state.refuse = undefined;
  h.back();
  h.state.rows = [{ ...h.state.rows[0], canSend: true, bot: { ...(h.state.rows[0].bot as Json), blocked: undefined, sessionId: "home", chatsAvailable: true } }, h.state.rows[1]];
  h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
  h.push();
  await row.click();
  await expect(main(page).getByText(SAID)).toBeVisible();
  await expect(page.locator("[data-pending-card]")).toHaveCount(0);
  await expect(waits).toContainText("Open it in Orca");
});

test("a message nobody could account for goes when the computer says later that it has it", async ({ openApp, page }) => {
  refusals(page);
  page.on("response", (r) => { if (r.status() === 502) test.info().annotations.push({ type: "expected-http-502", description: r.url() }); });
  const h = hub();
  h.state.cards = [];
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/s/studio/home" });
  let posts = 0, id = "", has = false;
  await page.route("**/sessions/studio/home/messages", (route) => { posts++; id = (route.request().postDataJSON() as { client_msg_id: string }).client_msg_id; return route.fulfill({ status: 502, json: { error: "away", code: "node_unreachable", delivered: "unknown" } }); });
  await page.route("**/ops/*", (route) => route.fulfill({ json: { id, op_id: id, kind: "message", state: has ? "done" : "pending", terminal: has, target: { path: "/api/v1/sessions/studio/home/messages" }, created_at: AT, ...(has && { result: { status: 200, body: "{}" } }) } }));
  const box = await composer(page);
  await box.fill("Water the plants");
  await box.press("Enter");
  await expect.poll(() => posts).toBe(1);
  h.block();
  h.tell();
  await expect(notice(page).locator("[data-bot-kept]")).toContainText("It isn’t certain whether this one arrived.");
  has = true;
  for (let i = 1; i < 40 && (await notice(page).locator("[data-bot-kept] li").count()); i++) {
    await page.clock.setFixedTime(new Date(NOW + i * 30_000)); // the page asks for a receipt less and less often
    h.state.send!({ type: "sessions", machine_id: "attic", sessions: h.state.chats.filter((c) => c.machine_id === "attic") });
    await page.waitForTimeout(150);
  }
  await expect(notice(page).locator("[data-bot-kept] li")).toHaveCount(0);
  expect(posts).toBe(1);
});

// As the server does it: the bot's row is on no page of the list that was loaded and no card waits. The open subscription goes
// quiet, the chat's own row is read again while it still stands in the index, without the mark, and nothing is refused. What
// says it is the row in the list's next change, which this page shows nowhere.
const PANES = JSON.stringify({ layout: { kind: "split", id: "r", direction: "horizontal", sizes: [50, 50], children: [{ id: "p1", kind: "pane", target: { mid: "studio", sid: "home" } }, { id: "p2", kind: "pane", target: { mid: "attic", sid: "home" } }] }, focusedPaneId: "p1", activePreset: "cols-2" });
const PLACES = [["a page", SIZES[0][1]], ["a phone", SIZES[1][1]], ["a split view", { width: 1500, height: 860 }]] as const;
/** The hub above with 60 other bots before the two, so that a first page has neither, and the open chat of the one on `studio`. */
function farOff() {
  const h = hub();
  h.state.cards = [];
  const [studio, attic] = h.state.rows as [Json, Json];
  const idle = { status: "idle", needsYou: 0, openItems: 0, ask: undefined, waiting: [] };
  const listed = Array.from({ length: 60 }, (_, i) => ({ ...attic, id: `bot_n${i}:endpoint`, source: `bot_n${i}`, title: `Bot ${i}`, rankTimeMs: NOW - i * 1000, bot: { ...(attic.bot as Json), botId: `n${i}`, sessionId: `n${i}` } }));
  const f = {
    h, read: [] as string[], revision: 1, delta: { sessions: [] as Json[], remove: [] as string[] },
    target: { ...studio, rankTimeMs: NOW - 9_000_000, bot: { ...(studio.bot as Json), ...idle } } as Json,
    /** The hub does not have the list's changes since then any more. */
    expired: false,
    /** What the hub says of the bot's row by its id, when that is not `target`. */
    row: undefined as undefined | { status?: number; body: Json },
  };
  const api: typeof h.options.api = (request) => {
    const { path, search = "" } = request as { path: string; search?: string }, q = new URLSearchParams(search);
    if (path.startsWith("/agents/sessions") || /^\/sessions\/(studio|attic)\//.test(path)) f.read.push(path + search);
    if (decodeURIComponent(path) === "/agents/sessions/bot_studio:endpoint") return f.row ?? { body: { session: f.target } };
    if (path === "/agents/sessions") {
      if (q.has("counts")) return { body: { total: 62, revision: `r${f.revision}`, machine: {}, project: {}, state: {}, group: {} } };
      if (q.has("since") && f.expired) return { status: 409, body: { code: "revision_expired", error: "expired" } };
      const from = Number(q.get("cursor") ?? 0), all = [...listed, attic, f.target];
      return { body: { ...(q.has("since") ? { ...(q.get("since") === `r${f.revision}` ? { sessions: [], remove: [] } : f.delta), has_more: false } : { sessions: all.slice(from, from + 50), remove: [], has_more: from === 0, ...(from === 0 && { next_cursor: "50" }) }), added: [], total: 62, revision: `r${f.revision}` } };
    }
    if (path === "/sessions" && q.has("counts")) return { body: { total: 3, revision: `s${f.revision}`, machine: {}, project: {}, state: {}, group: {} } };
    if (path === "/sessions") {
      const rows = q.has("session_id") ? h.state.chats.filter((c) => c.machine_id === q.get("machine_id") && c.session_id === q.get("session_id")) : q.has("since") ? [] : h.state.chats;
      return { body: { sessions: rows, remove: [], added: [], has_more: false, total: 3, revision: `s${f.revision}` } };
    }
    return h.options.api(request);
  };
  /** The list changed: the hub names the chat and the bot's row, and the page reads on from where it was. */
  const change = async (page: Page, delta: typeof f.delta = { sessions: [], remove: [] }) => {
    f.delta = delta;
    f.revision++;
    await page.clock.setFixedTime(new Date(NOW + f.revision * 5_000)); // a list reads once in two seconds at most
    h.state.send!({ type: "sessions_list", revision: `s${f.revision}`, since: `s${f.revision - 1}`, changed: [["studio", "home"]] });
    h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
    await expect.poll(() => f.read.filter((r) => r.includes(`since=r${f.revision - 1}`)).length).toBeGreaterThan(0);
    await page.waitForTimeout(400);
  };
  const block = () => { f.target = { ...f.target, canSend: false, bot: { ...(f.target.bot as Json), sessionId: undefined, chatsAvailable: undefined, blocked: true } }; };
  return Object.assign(f, { change, block, options: { ...h.options, api, path: "/inbox", features: ["sessions_list", "sessions_lookup", "sessions_list_changes"], storage: { "persona.splitStage.v1": PANES } } });
}
const said = (page: Page) => page.locator("[data-answer]").filter({ hasText: SAID });
for (const [where, viewport] of PLACES) {
  const split = where === "a split view", shown = split ? 2 : 1;
  test(`a bot on no loaded page of the list closes its chat on ${where}, and only the mark does`, async ({ openApp, page }) => {
    const f = farOff();
    await openApp({ ...f.options, viewport });
    await page.goto(new URL(split ? "/split" : "/s/studio/home", page.url()).href);
    await expect(said(page)).toHaveCount(shown);
    expect(f.read.some((r) => r.includes("cursor="))).toBe(false); // the first page alone
    // the row changed and has less in it, as of a computer that is away; then the list has no such row at all
    await f.change(page, { sessions: [{ ...f.target, canSend: false, bot: { ...(f.target.bot as Json), status: "unavailable", sessionId: undefined, chatsAvailable: undefined } }], remove: [] });
    await f.change(page, { sessions: [], remove: ["bot_studio:endpoint"] });
    await expect(notice(page)).toHaveCount(0);
    await expect(said(page)).toHaveCount(shown);
    f.block();
    f.read.length = 0;
    await f.change(page, { sessions: [f.target], remove: [] });
    await expect(notice(page)).toContainText(TITLE);
    await expect(said(page)).toHaveCount(shown - 1); // the bot of the same id on the other computer keeps its pane
    if (split) await expect(page.locator("textarea[data-composer-input]")).toHaveCount(1);
    await page.waitForTimeout(600);
    expect(f.read.filter((r) => r.includes("/messages") || r.includes("cursor=") || /\/chats|\/info/.test(r))).toEqual([]); // neither the chat nor the rest of the list is read for it
  });

  test(`a list that starts anew has the row that changed read by its id on ${where}: that closes the chat and opens it`, async ({ openApp, page }) => {
    refusals(page, 409, 404, 502);
    const f = farOff(), posts: string[] = [], open = f.target;
    await openApp({ ...f.options, viewport });
    await page.goto(new URL(split ? "/split" : "/s/studio/home", page.url()).href);
    await expect(said(page)).toHaveCount(shown);
    if (!split) await (await composer(page)).fill("half a thought");
    page.on("request", (r) => { if (r.method() !== "GET" && /\/(messages|chats|resolve)/.test(r.url())) posts.push(r.url()); });
    const rows = () => f.read.map(decodeURIComponent).filter((r) => r.startsWith("/agents/sessions/"));
    expect(rows()).toEqual([]); // the page's own first list asks for nothing more
    f.expired = true;
    const change = async () => {
      f.read.length = 0;
      await f.change(page);
      await expect.poll(rows).toEqual(["/agents/sessions/bot_studio:endpoint"]); // once, and no other row
      expect(f.read.filter((r) => /\/messages|cursor=|\/chats|\/info/.test(r))).toEqual([]);
    };
    // the bot is on the new first page no more than on the old one; its row is open, gone, out of reach, or a bot of nobody
    for (const row of [undefined, { status: 404, body: { error: "no such row", code: "not_found" } }, { status: 502, body: { error: "away", code: "node_unreachable" } }, { body: { session: { ...open, bot: { machineId: "studio", status: "idle", needsYou: 0, openItems: 0, blocked: true } } } }]) {
      f.row = row;
      await change();
      await expect(notice(page)).toHaveCount(0);
      await expect(said(page)).toHaveCount(shown);
    }
    f.row = undefined;
    f.block();
    await change();
    await expect(notice(page)).toContainText(TITLE);
    await expect(said(page)).toHaveCount(shown - 1); // the bot of the same id on the other computer keeps its pane
    if (!split) await expect(notice(page).locator("[data-bot-kept]")).toContainText("half a thought");
    f.row = { status: 404, body: { error: "no such row", code: "not_found" } };
    await change();
    await expect(notice(page)).toHaveCount(1); // a row that is not there opens nothing
    f.row = undefined;
    f.target = open;
    await change();
    await expect(said(page)).toHaveCount(shown);
    if (!split) await expect(await composer(page)).toHaveValue("half a thought");
    expect(posts).toEqual([]);
  });
}

test("a bot that its owner registered by hand opens again with a row that says nothing of a bot", async ({ openApp, page }) => {
  const f = farOff(), { bot: _, ...plain } = f.target, posts: string[] = [];
  f.target = plain;
  await openApp({ ...f.options, viewport: SIZES[0][1] });
  await page.goto(new URL("/s/studio/home", page.url()).href);
  await expect(said(page)).toHaveCount(1);
  await (await composer(page)).fill("half a thought");
  page.on("request", (r) => { if (r.method() !== "GET" && /\/(messages|chats|resolve)/.test(r.url())) posts.push(r.url()); });
  const facts = { machineId: "studio", status: "idle", needsYou: 0, openItems: 0, blocked: true }, home = f.h.state.chats;
  const block = async (bot: Json) => { f.target = { ...plain, canSend: false, bot }; await f.change(page, { sessions: [f.target], remove: [] }); };
  // as after a restart of the server: whose chat it is, its computer says a moment later
  await block(facts);
  await expect(notice(page)).toHaveCount(0);
  f.h.state.chats = home.filter((c) => c.machine_id !== "studio");
  await block({ ...facts, botId: "b1" });
  await expect(notice(page)).toContainText(TITLE);
  await page.reload();
  await expect(notice(page)).toContainText("half a thought");
  // the row first, the chat a moment later
  f.target = plain;
  await f.change(page, { sessions: [plain], remove: [] });
  await expect(notice(page)).toHaveCount(1);
  f.h.state.chats = home;
  f.h.push();
  await expect(said(page)).toHaveCount(1);
  await expect(await composer(page)).toHaveValue("half a thought");
  // the same while nobody looks: a new page has the row read by its id, as the list's first page does not have it
  f.h.state.chats = home.filter((c) => c.machine_id !== "studio");
  await block({ ...facts, botId: "b1" });
  await expect(notice(page)).toContainText(TITLE);
  f.target = plain;
  f.h.state.chats = home;
  await page.reload();
  await expect(said(page)).toHaveCount(1);
  await expect(await composer(page)).toHaveValue("half a thought");
  expect(posts).toEqual([]);
});

test("a row from before the block, read late, opens nothing", async ({ openApp, page }) => {
  refusals(page, 409);
  const f = farOff(), before = f.target;
  await openApp({ ...f.options, viewport: SIZES[0][1] });
  await page.goto(new URL("/s/studio/home", page.url()).href);
  await expect(said(page)).toHaveCount(1);
  let answer = async () => {}, asked = 0;
  await page.route(/\/agents\/sessions\/bot_studio/, (route) => {
    asked++;
    answer = () => route.fulfill({ json: { session: before } }).catch(() => {}); // the page has let go of it by then
  });
  f.expired = true;
  await f.change(page);
  await expect.poll(() => asked).toBe(1);
  f.expired = false;
  f.block();
  await f.change(page, { sessions: [f.target], remove: [] });
  await expect(notice(page)).toContainText(TITLE);
  await answer();
  await page.waitForTimeout(600);
  await expect(notice(page)).toContainText(TITLE);
});

test("with Data Saver on an open chat closes, stays closed over a reload and opens again all the same", async ({ openApp, page }) => {
  await page.addInitScript(() => Object.defineProperty(navigator, "connection", { value: { saveData: true, addEventListener() {}, removeEventListener() {} } }));
  const h = hub();
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/s/studio/side" });
  await expect(main(page).getByText(SAID)).toBeVisible();
  h.block();
  h.state.refuse = undefined;
  h.tell();
  await expect(notice(page)).toContainText(TITLE);
  await page.reload();
  await expect(notice(page)).toContainText(TITLE);
  h.lift();
  h.back();
  h.state.cards = [];
  h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
  h.push();
  await expect(main(page).getByText(SAID)).toBeVisible();
});

test("a chat closed by its card or a refusal alone reads nothing by itself", async ({ openApp, page }) => {
  refusals(page);
  const h = hub();
  const others = h.state.rows.slice(1); // no list has a row for it
  h.state.rows = others;
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/s/studio/side" });
  await expect(main(page).getByText(SAID)).toBeVisible();
  await page.waitForTimeout(2500);
  h.block();
  h.state.rows = others;
  const read: string[] = [];
  page.on("request", (r) => { const { pathname, search } = new URL(r.url()); if (/\/agents\/sessions|\/sessions(\/studio|\?|$)/.test(pathname + search)) read.push(pathname + search); });
  h.state.send!({ type: "interaction", interaction: h.state.cards[0] });
  await expect(notice(page)).toContainText(TITLE);
  await page.waitForTimeout(1200);
  expect(read).toEqual([]);
  await notice(page).getByRole("button", { name: "Try again" }).click(); // only when asked to
  await expect.poll(() => read.length).toBeGreaterThan(0);
  await expect(notice(page)).toContainText(TITLE);
});

// A hub that contradicts itself: the lists, the row and the card say that the chat is open, and what is asked in it is refused.
for (const [size, viewport, theme] of SIZES) {
  test(`a chat that is refused although every list has it is asked for no more than the lists bring it, and says nothing of its card (${size})`, async ({ openApp, page }) => {
    refusals(page);
    const h = hub(), asked: string[] = [], posts: string[] = [], inChat = () => asked.filter((path) => path.startsWith("/sessions/studio/side/items")).length;
    const api: typeof h.options.api = (request) => {
      const { path, search = "" } = request as { path: string; search?: string }, q = new URLSearchParams(search);
      if (path !== "/sessions") return h.options.api(request);
      const rows = h.state.chats.filter((c) => !q.has("session_id") || (c.machine_id === q.get("machine_id") && c.session_id === q.get("session_id")));
      return { body: { sessions: q.has("since") ? [] : rows, remove: [], added: [], has_more: false, total: rows.length, revision: "s1" } };
    };
    await openApp({ ...h.options, api, viewport, theme, path: "/requests/i1", features: ["sessions_list", "sessions_lookup", "sessions_list_changes"] });
    const card = page.locator("[data-pending-card]"), go = (path: string) => page.evaluate((to) => { history.pushState(null, "", to); dispatchEvent(new PopStateEvent("popstate")); }, path);
    await card.locator("textarea, input[type=text]").first().fill("Ask Mia first");
    page.on("request", (r) => { const { pathname } = new URL(r.url()); asked.push(pathname.replace("/api/v1", "")); if (r.method() !== "GET" && /\/(messages|chats|resolve)/.test(pathname)) posts.push(pathname); });
    h.state.refuse = /^\/sessions\/studio\/side\//;
    await go("/s/studio/side");
    await expect.poll(inChat).toBeGreaterThan(0);
    await page.waitForTimeout(1500);
    asked.length = 0;
    await page.waitForTimeout(4000);
    // the list is read once in two seconds at most, and each time the chat asks for its page anew
    expect([inChat() < 12, asked.filter((path) => path === "/interactions").length < 8, asked.length < 120]).toEqual([true, true, true]);
    await expect(notice(page)).toContainText(TITLE);
    await go("/inbox");
    await expect(main(page).getByRole("heading", { name: /^Needs you/ })).toContainText("1 agent");
    await expect(main(page).locator("a").filter({ hasText: "Studio" })).toContainText(TITLE);
    await expect(main(page)).not.toContainText(ASK);
    // the refusals just stop: what opens the chat opens its card
    h.state.refuse = undefined;
    await go("/s/studio/side");
    await notice(page).getByRole("button", { name: "Try again" }).click();
    await expect(main(page).getByText(SAID)).toBeVisible();
    await go("/requests/i1");
    await expect(card).toContainText(ASK);
    await expect(card.locator("textarea, input[type=text]").first()).toHaveValue("Ask Mia first");
    expect(posts).toEqual([]);
  });
}
