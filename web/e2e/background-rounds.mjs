// Real app browser check of unified background folding in the main conversation (#4314, #35466), with synthetic HTTP/WS only.
// node web/e2e/background-rounds.mjs <web URL> --shots <directory> [--folded on|off] [--runtime claude|codex|dsh] [--expect before|after] [--chromium <executable>] [--text-size standard|large]
// --folded: the hub's main_background_folded (on by default). When on, routine completed relay replies and scheduled
// rounds both collapse into one-line groups; when off, every background round shows in full. The retired --relay
// flag (assistant.fold_routine_relay_replies) is no longer accepted or read: that opt-in was merged into the master
// switch by #35991.
// --expect before: only take screenshots (a build without the feature); after: also assert the folded/opened states,
// the session-only ··· full-log toggle and the settings read/write/linkage.
import assert from "node:assert/strict";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const flag = (name) => { const i = args.indexOf(name); return i < 0 ? undefined : args[i + 1]; };
const base = args[0]?.replace(/\/$/, "");
const shots = flag("--shots");
const folded = (flag("--folded") ?? "on") === "on";
const runtime = flag("--runtime") ?? "claude";
const textSize = flag("--text-size") ?? "standard";
const expect = flag("--expect") ?? "after";
if (!base || !shots) {
  console.error("usage: node web/e2e/background-rounds.mjs <web URL> --shots <directory> [--folded on|off] [--runtime claude|codex|dsh] [--expect before|after] [--chromium <executable>] [--text-size standard|large]");
  process.exit(2);
}
mkdirSync(shots, { recursive: true });
const watchdog = setTimeout(() => { console.error("TIMEOUT background-rounds browser verification (180s)"); process.exit(124); }, 180_000);
const AT = "2026-11-01T10:00:00Z";
const sid = "demo-main";
const item = (seq, role, kind, extra) => ({ id: `demo-${seq}#0`, seq, ts: AT, role, kind, ...extra });
const source = (meta) => `<persona-context kind="message-source">${JSON.stringify(meta)}</persona-context>\n`;
const prompt = "Read every example inbox, list what changed since yesterday and draft a three-line brief.";
const items = [
  item(1, "user", "text", { text: "Plan the example launch for Friday.", client_msg_id: "demo-1" }),
  item(2, "assistant", "text", { text: "Here is the plan for the example launch on Friday." }),
  item(3, "user", "text", { text: source({ kind: "conversation", conversation_id: "demo-side", title: "Release desk" }) + "Check that the fictional release notes mention the new export button." }),
  item(4, "assistant", "tool_use", { tool_name: "mcp__persona__notify_user", tool_use_id: "demo-notify-failed", tool_input: { text: "The export button is listed." } }),
  item(5, "user", "tool_result", { tool_use_id: "demo-notify-failed", text: "Unavailable", is_error: true }),
  item(6, "assistant", "text", { text: "The fictional release notes mention the export button." }),
  item(7, "user", "text", { text: prompt, injected: { kind: "followup", state: "daily", title: "Morning brief", line: "Scheduled task “Morning brief” started", detail: prompt }, source: { kind: "patrol", title: "Morning brief" } }),
  item(8, "assistant", "text", { text: "Checking the example inboxes.", narration: true }),
  item(9, "user", "text", { text: prompt, injected: { kind: "followup", state: "daily", title: "Evening brief", line: "Scheduled task “Evening brief” started", detail: prompt }, source: { kind: "patrol", title: "Evening brief" } }),
  item(10, "assistant", "tool_use", { tool_name: "mcp__persona__notify_user", tool_use_id: "demo-notify", tool_input: { title: "Example billing reminder", text: "Two example invoices are due tomorrow.\n**No action is needed today.**" } }),
  item(11, "user", "tool_result", { tool_use_id: "demo-notify", text: "sent" }),
  item(12, "assistant", "text", { text: "I told you about the two example invoices due tomorrow." }),
  item(13, "user", "text", { text: "Thanks, what is left for the launch?", client_msg_id: "demo-13" }),
  item(14, "assistant", "text", { text: "Only the example screenshots are left." }),
];

async function waitForCount(locator, expected, label, timeoutMs = 15_000) {
  const deadline = Date.now() + timeoutMs;
  let count = await locator.count();
  while (count !== expected && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 120));
    count = await locator.count();
  }
  assert.equal(count, expected, label);
}

async function run(browser, size, theme) {
  // The mock hub's single master switch. PUTs update it so the settings → chat linkage can be observed.
  let foldState = folded;
  const writes = [];
  const session = { machine_id: "demo", session_id: sid, agent: runtime, title: "Persona", cwd: "/tmp/fictional-project", assistant: true, started_by_persona: true, state: "idle", status: "idle", updated_at: AT, state_since: AT, capabilities: { send: true, read: true } };
  const side = { ...session, session_id: "demo-side", title: "Release desk" };
  const context = await browser.newContext({ viewport: size === "wide" ? { width: 1280, height: 1100 } : { width: 390, height: 1100 }, colorScheme: theme, reducedMotion: "reduce" });
  await context.addInitScript(({ theme, now, textSize }) => {
    const NativeDate = Date;
    globalThis.Date = class extends NativeDate {
      constructor(...args) { super(...(args.length ? args : [now])); }
      static now() { return now; }
    };
    localStorage.setItem("persona.token", "synthetic-demo-token");
    localStorage.setItem("persona.language", "zh-Hans");
    localStorage.setItem("persona.theme", theme);
    if (textSize !== "standard") localStorage.setItem("persona.text-size", textSize);
  }, { theme, now: Date.parse(AT) + 1000, textSize });
  await context.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace(/^\/api\/v1/, "");
    let body = {};
    if (path === "/machines") body = { machines: [{ id: "demo", name: "Example computer", online: true, os: "linux" }] };
    else if (path === "/sessions") body = { sessions: [session, side] };
    else if (path === "/interactions") body = { interactions: [] };
    else if (path === "/assistant") {
      if (route.request().method() === "PUT") {
        const update = route.request().postDataJSON();
        writes.push(update);
        if (typeof update.main_background_folded === "boolean") foldState = update.main_background_folded;
      }
      // The current hub exposes only the unified master switch; the retired fold_routine_relay_replies field is
      // intentionally absent here (server-side decode compat is covered by Go tests).
      body = { machine_id: "demo", manager: route.request().headers()["x-persona-manager"] || undefined, main: sid, conversations: [session, side], tasks: [], memory: [], main_background_folded: foldState };
    }
    else if (path === "/todos") body = { todos: [] };
    else if (path === `/sessions/demo/${sid}`) body = { session };
    else if (path.endsWith("/feed")) body = { items: [] };
    else if (path.endsWith("/items")) body = { items: url.searchParams.has("after_seq") ? [] : items, has_more: false };
    else if (path === "/extensions/ui") body = { slots: [] };
    else if (path === "/extensions") body = { extensions: [] };
    else if (path === "/managers") body = { managers: [] };
    await route.fulfill({ contentType: "application/json", body: JSON.stringify(body) });
  });
  await context.routeWebSocket("**/api/v1/ws**", (ws) => {
    ws.send(JSON.stringify({ type: "hello", server_version: "synthetic", hub_name: "Example hub", features: [] }));
    ws.onMessage((rawMessage) => {
      const message = JSON.parse(String(rawMessage));
      if (message.type === "app_ping") ws.send(JSON.stringify({ type: "pong" }));
    });
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(String(error)));
  page.setDefaultTimeout(12_000);
  await page.goto(`${base}/`);
  const chat = page.locator("[data-chat-scroll]");
  await chat.waitFor();
  await page.getByText("Only the example screenshots are left.", { exact: false }).waitFor();
  const tag = `${size}-${theme}${textSize === "standard" ? "" : `-${textSize}-text`}`;
  const shot = async (name) => {
    assert.equal(await page.locator("vite-error-overlay").count(), 0, "no Vite overlay");
    assert.deepEqual(errors, [], "no page errors");
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth), false, "no sideways page overflow");
    await page.screenshot({ path: join(shots, `${tag}-${name}.png`) });
  };
  if (expect === "after") {
    const cards = chat.locator("[data-notify-user]");
    await cards.waitFor();
    assert.equal(await cards.count(), 1, "only the successful notification becomes a visible card");
    const card = cards.first();
    assert((await card.textContent()).includes("Example billing reminder"), "the notification title is visible");
    assert.equal(await card.locator("strong").textContent(), "No action is needed today.", "notification Markdown is rendered");
    assert(!(await card.textContent()).includes("The export button is listed."), "a failed notification is not promoted");
  }
  await shot("chat");
  if (expect === "after") {
    const rounds = chat.locator("[data-background-round]");
    const text = await chat.textContent();
    assert(text.includes("Only the example screenshots are left."), "the user's own rounds stay shown");
    assert(text.includes("Two example invoices") || text.includes("two example invoices"), "a round that told the user stays shown");
    // The Evening brief round explicitly notifies the owner, so it stays inline regardless of the master switch;
    // the two non-owner rounds below are the routine conversation relay and the quiet scheduled patrol.
    const relayRequest = chat.getByText("Check that the fictional release notes mention the new export button.", { exact: false });
    const patrolNarration = chat.getByText("Checking the example inboxes.", { exact: true });
    if (folded) {
      await waitForCount(rounds, 2, "the routine relay and the scheduled patrol both fold under the master switch");
      assert.equal(await rounds.nth(0).getAttribute("data-background-round"), "conversation", "the first fold is the other-conversation relay");
      assert.equal(await rounds.nth(1).getAttribute("data-background-round"), "patrol", "the second fold is the scheduled patrol");
      assert.equal(await relayRequest.count(), 0, "a folded relay's full request body is not rendered");
      assert.equal(await patrolNarration.count(), 0, "a folded patrol's narration is not rendered");
      assert(!text.includes(prompt), "no scheduled prompt in the main chat");
      // Expand the relay group: its request, work trace and reply become available; the collapsed header already
      // previews the reply's one-line excerpt by design.
      await rounds.nth(0).locator(":scope > button").click();
      await relayRequest.first().waitFor();
      let opened = await chat.textContent();
      assert(opened.includes("The fictional release notes mention the export button."), "the routine relay reply remains available when opened");
      assert(!opened.includes("persona-context"), "an opened round draws its source as a block, not raw model input");
      // Expand the scheduled patrol group: its narration shows but the hidden prompt never does.
      await rounds.nth(1).locator(":scope > button").click();
      await patrolNarration.first().waitFor();
      opened = await chat.textContent();
      assert(opened.includes("Scheduled task “Morning brief” started"), "the scheduled round's line shows when opened");
      assert(opened.includes("Checking the example inboxes."), "the scheduled round's work shows when opened");
      assert(!opened.includes(prompt), "the scheduled prompt stays hidden when opened");
      assert(!opened.includes("persona-context"), "an opened round draws its inputs as source blocks, not raw model input");
      await shot("opened");
    } else {
      await waitForCount(rounds, 0, "nothing folds with the master switch off");
      assert.equal(await patrolNarration.count(), 1, "the patrol narration shows in full when folding is off");
      assert(await patrolNarration.first().isVisible(), "the patrol narration is visible when folding is off");
      assert(await chat.getByText("The fictional release notes mention the export button.", { exact: true }).first().isVisible(), "the routine relay reply shows in full when folding is off");
    }

    // The conversation ··· menu carries the session-only full-log escape hatch (#35466). It overrides the default
    // fold for this conversation only and must not write hub settings.
    const moreButton = page.locator("header button[aria-label='更多操作']").first(); // i18n-ignore: zh-Hans label under test
    await moreButton.waitFor();
    if (folded) {
      // Let the one-time device timezone PUT settle so the no-write snapshot isolates the menu action.
      const writeDeadline = Date.now() + 8_000;
      while (Date.now() < writeDeadline && !writes.some((w) => "timezone" in w)) {
        await new Promise((resolve) => setTimeout(resolve, 100));
      }
      const writesBeforeMenu = writes.length;
      await moreButton.click();
      const expandItem = page.getByRole("menuitemcheckbox", { name: "展开完整日志", exact: true }); // i18n-ignore: zh-Hans label under test
      await expandItem.waitFor();
      assert.equal(await expandItem.getAttribute("aria-checked"), "false", "the full-log row starts unchecked under the default fold");
      await shot("menu");
      await expandItem.click();
      await waitForCount(rounds, 0, "expanding the full log removes the fold groups");
      assert(await patrolNarration.first().isVisible(), "the session full log reveals the patrol narration");
      await shot("menu-full-log");
      assert.equal(writes.length, writesBeforeMenu, "the session full-log toggle issues no settings write");
      assert.equal(writes.filter((w) => "main_background_folded" in w || "fold_routine_relay_replies" in w).length, 0, "the session toggle never changes fold settings");
      // Reopen: the same stable row now offers restoring the default fold and is checked.
      await moreButton.click();
      const restoreItem = page.getByRole("menuitemcheckbox", { name: "恢复默认折叠", exact: true }); // i18n-ignore: zh-Hans label under test
      await restoreItem.waitFor();
      assert.equal(await restoreItem.getAttribute("aria-checked"), "true", "the restore row is checked while the full log is expanded");
      await restoreItem.click();
      await waitForCount(rounds, 2, "restoring the default fold brings the two groups back");
      assert.equal(writes.length, writesBeforeMenu, "restoring the default fold issues no settings write");
    } else {
      await moreButton.click();
      const fullLogItem = page.getByRole("menuitemcheckbox", { name: /展开完整日志|恢复默认折叠/ }); // i18n-ignore: zh-Hans labels under test
      assert.equal(await fullLogItem.count(), 0, "the session full-log row is absent when the master switch is off");
      await page.keyboard.press("Escape");
    }
  }
  if (expect === "after") {
    // Settings › Assistant: the unified master switch reads the hub value and writes exactly that key, while the
    // retired relay-replies switch is gone. Toggling it links back to the chat fold state.
    await page.goto(`${base}/assistant`);
    const settingsTab = page.getByRole("tab", { name: "助手设置" }); // i18n-ignore: zh-Hans tab label under test
    await settingsTab.click();
    const toggle = page.getByRole("switch", { name: "后台轮次默认折叠" }); // i18n-ignore: the zh-Hans label under test
    await toggle.waitFor();
    assert.equal(await toggle.getAttribute("aria-checked"), String(folded), "the master switch reflects the hub value");
    await toggle.scrollIntoViewIfNeeded();
    const relayToggle = page.getByRole("switch", { name: "折叠其他对话的常规回复" }); // i18n-ignore: the retired zh-Hans label
    assert.equal(await relayToggle.count(), 0, "the retired relay-replies switch is no longer rendered");
    assert.equal(await page.getByText("折叠其他对话的常规回复").count(), 0, "the retired relay-replies label is no longer rendered");
    await shot("settings");
    const next = !folded;
    const putRequest = page.waitForRequest((request) => {
      if (request.method() !== "PUT" || !request.url().endsWith("/assistant")) return false;
      try { return request.postDataJSON()?.main_background_folded === next; } catch { return false; }
    });
    await toggle.click();
    const request = await putRequest;
    assert.deepEqual(request.postDataJSON(), { main_background_folded: next }, "the master switch writes only its own key");
    assert.equal(await toggle.getAttribute("aria-checked"), String(next), "the switch reflects the optimistic/new value");
    assert.ok(!writes.some((w) => "fold_routine_relay_replies" in w), "the retired relay key is never written by the web client");
    await page.waitForResponse((response) => response.url().endsWith("/assistant") && response.request().method() === "GET").catch(() => {});
    // The new hub value drives the chat on the next load.
    await page.goto(`${base}/`);
    await page.getByText("Only the example screenshots are left.", { exact: true }).waitFor();
    const roundsAfter = chat.locator("[data-background-round]");
    if (next === false) {
      await waitForCount(roundsAfter, 0, "switching the master off unfolds the chat after reload");
      assert(await chat.getByText("Checking the example inboxes.", { exact: true }).first().isVisible(), "patrol content shows after the master switch is turned off");
    } else {
      await waitForCount(roundsAfter, 2, "switching the master on folds the chat after reload");
    }
  }
  console.log(`PASS ${tag} (${expect}, folded ${folded ? "on" : "off"}, runtime ${runtime})`);
  await context.close();
}

let browser;
try {
  browser = await chromium.launch({ executablePath: flag("--chromium") ?? process.env.PERSONA_E2E_CHROMIUM ?? "/usr/bin/google-chrome", args: ["--no-sandbox"] });
  for (const size of ["wide", "narrow"]) for (const theme of ["light", "dark"]) await run(browser, size, theme);
  console.log("PASS background-rounds browser verification");
} catch (error) {
  console.error("FAIL background-rounds browser verification", error);
  process.exitCode = 1;
} finally {
  await browser?.close();
  clearTimeout(watchdog);
}
