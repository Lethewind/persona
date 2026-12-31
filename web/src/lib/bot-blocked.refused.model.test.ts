// @vitest-environment jsdom
// A hub that contradicts itself about the chat of a bot (docs/web/web.md "Bots kept to Orca"): its lists, its row and its card say that
// the chat is open, and what is asked in it is refused, in random orders with new blocks, their ends and answers that are late. What
// must hold whatever comes: a chat that is shut has a card that is counted and says nothing, unless the hub has answered three times that
// it has no row of the chat, and no failed read counts for that. A row opens a chat three times in one block at most, a refusal that goes
// on comes to an end, and the next real end opens both. The page is the real one from the socket to the store, and only the hub is made
// up. A failure prints its seed and the shortest order that shows it.
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { runMbtAsync, runSequenceAsync, type AsyncMbtModel } from "../test/mbt-engine";
import { setToken } from "./api";
import { resetBotBlockedForTests } from "./bot-blocked";
import { botNews, shut } from "./bot-shut";
import { connect, getState, reset } from "./store";
import type { Interaction, Session } from "./types";

const MIDS = ["m1", "m2"] as const, ROW_OPENS = 3, EMPTY = 3;
type Mid = (typeof MIDS)[number];
const DOES = ["block", "end", "end", "card again", "refusal", "refusal", "refusal", "list", "list without news", "list without news", "list without news", "answer of the cards", "answer of the cards", "answer of a row", "answer of a row", "the cards are lost", "a row is lost", "a row is lost", "a row is lost", "the row goes", "the row comes"] as const;
/** What can come while a card only waits: answers, lost ones, and changes of the list that have nothing to do with it. */
const WAITS = ["list without news", "card again", "answer of a row", "answer of a row", "a row is lost", "answer of the cards", "the cards are lost"] as const;
interface Action { does: (typeof DOES)[number]; mid: Mid }
/** What the hub says of the card, whether it has a row of the chat, and since it said last that the card is blocked: how often a row has
 *  opened the chat, and how often the page was answered that there is none. */
interface Chat { marked: boolean; away: boolean; opens: number; empty: number }
type State = Record<Mid, Chat>;
interface Seen { shut: boolean; card: "words" | "neutral" | "gone" }
interface Page { chats: Record<Mid, Seen>; asks: number; other: string[] }

class Socket {
  static OPEN = 1;
  static last: Socket;
  readyState = 1;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  constructor(public url: string) { Socket.last = this; }
  send() {}
  close() { this.readyState = 3; }
  push(value: unknown) { this.onmessage?.({ data: JSON.stringify(value) }); }
}
const bot = { id: "b1", name: "Helper" };
const chat = (mid: string) => ({ machine_id: mid, session_id: "side", title: "Login page", cwd: "/w", status: "idle", state: "idle", bot }) as unknown as Session;
const card = (mid: Mid, marked: boolean) => ({ id: `i-${mid}`, machine_id: mid, session_id: "side", kind: "question", session_title: "Login page", created_at: "2026-12-31T00:00:00Z", questions: [{ question: "Roll back?", options: [{ label: "Now" }] }], ...(marked && { terminal_only: true, answer_in: "orca" }), bot: { ...bot, ...(marked && { blocked: true }) } }) as unknown as Interaction;
const START: Chat = { marked: false, away: false, opens: 0, empty: 0 };
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
/** The ways in which an answer is lost, in turn: none of them says anything of the chat. */
const LOST = [() => json({ error: "away" }, 502), () => Promise.reject(new TypeError("Failed to fetch")), () => Promise.reject(new DOMException("The operation timed out.", "TimeoutError")), () => json({ error: "no", code: "bot_blocked" }, 403), () => json({}), () => json({ sessions: [{ ...chat("m1"), session_id: "home" }] })];
const settle = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setImmediate(r)); };

let hub: State, asks: number, other: string[], spent = false, waiting = false, lost = 0;
/** The answers that are out, each with what the hub had when it was asked. */
let cards: ((lost?: boolean) => void)[], rows: { mid: Mid; tell: (lost?: boolean) => void }[];
const page = (): Page => ({
  chats: Object.fromEntries(MIDS.map((mid) => {
    const ix = getState().interactions.find((x) => x.id === `i-${mid}`), says = /Roll back|Now|Login page/.test(JSON.stringify(ix) ?? "");
    return [mid, { shut: shut.has(`${mid}/side`), card: !ix ? "gone" : says ? "words" : "neutral" }];
  })) as Page["chats"],
  asks, other,
});
const push = (mid: Mid) => Socket.last.push({ type: "interaction", interaction: card(mid, hub[mid].marked) });

async function tell({ does, mid }: Action) {
  switch (does) {
    case "block": hub = { ...hub, [mid]: { ...hub[mid], marked: true, opens: 0, empty: 0 } }; push(mid); break;
    case "end": if (!hub[mid].marked) return; hub = { ...hub, [mid]: { ...hub[mid], marked: false } }; push(mid); break;
    case "card again": push(mid); break;
    case "refusal": botNews({ refused: `/sessions/${mid}/side/items` }); break;
    case "list": botNews({ chats: [chat(mid)], change: true }); break;
    case "list without news": botNews({ chats: [], change: true }); break;
    case "answer of the cards": cards.shift()?.(); break;
    case "answer of a row": { const at = rows.findIndex((row) => row.mid === mid); if (at >= 0) rows.splice(at, 1)[0].tell(); break; }
    case "the cards are lost": cards.shift()?.(true); break;
    case "a row is lost": { const at = rows.findIndex((row) => row.mid === mid); if (at >= 0) rows.splice(at, 1)[0].tell(true); break; }
    case "the row goes": case "the row comes": hub = { ...hub, [mid]: { ...hub[mid], away: does === "the row goes" } }; break;
  }
  await settle();
}
/** Every answer comes, until none is out. A page that draws the chat as it opens asks in it, and `refuse` is what it gets. */
async function drain(refuse: Mid[] = []): Promise<number> {
  let rounds = 0;
  for (; rounds < 60; rounds++) {
    const drawn = refuse.filter((mid) => !shut.has(`${mid}/side`));
    if (!cards.length && !rows.length && !drawn.length) break;
    for (const mid of drawn) await tell({ does: "refusal", mid });
    if (cards.length) await tell({ does: "answer of the cards", mid: "m1" });
    if (rows.length) await tell({ does: "answer of a row", mid: rows[0].mid });
  }
  return rounds;
}

const hits: Record<string, number> = {};
const count = (name: string, on: unknown = true) => { if (on) hits[name] = (hits[name] ?? 0) + 1; };
const model: AsyncMbtModel<State, Action, Page> = {
  name: "a chat that is refused though it is open",
  initial: async () => {
    reset();
    localStorage.clear();
    resetBotBlockedForTests();
    [cards, rows, asks, other] = [[], [], 0, []];
    lost = 0;
    hub = { m1: START, m2: START };
    connect();
    Socket.last.onopen?.();
    Socket.last.push({ type: "hello", features: ["sessions_list", "sessions_lookup"] });
    for (const mid of MIDS) push(mid);
    await settle();
    await drain();
    // a third of the orders begin where the three times are over
    if (spent) {
      await drain([...MIDS]);
      hub = { m1: { ...START, opens: ROW_OPENS }, m2: { ...START, opens: ROW_OPENS } };
    }
    // and a third where both cards wait for a row that the hub does not have
    if (waiting) for (const mid of MIDS) for (const does of ["block", "the row goes", "end"] as const) await tell({ does, mid });
    [asks, other] = [0, []];
    return hub;
  },
  actions: (state) => MIDS.flatMap((mid) => (waiting ? WAITS : DOES).map((does) => ({ does, mid }))).filter(({ does, mid }) => (does === "end" ? state[mid].marked : does === "answer of the cards" || does === "the cards are lost" ? cards.length > 0 : does === "answer of a row" || does === "a row is lost" ? rows.some((row) => row.mid === mid) : does === "the row goes" ? !state[mid].away : does === "the row comes" ? state[mid].away : true)),
  step: async (_, action) => {
    const before = page();
    await tell(action);
    const observed = page();
    for (const mid of MIDS) if (before.chats[mid].shut && !observed.chats[mid].shut && !(action.does === "list" && action.mid === mid)) hub = { ...hub, [mid]: { ...hub[mid], opens: hub[mid].opens + 1 } };
    return { state: hub, observed };
  },
  invariants: ({ stateBefore, stateAfter, action: { does, mid }, observed, trace }) => {
    const wrong: string[] = [], before = trace.at(-2)?.observed, was = before?.chats[mid], twin = mid === "m1" ? "m2" : "m1";
    for (const at of MIDS) {
      const now = observed.chats[at];
      if (now.card === "gone") wrong.push(`the card of ${at} is not counted any more`);
      if (now.shut && now.card === "words" && stateAfter[at].empty < EMPTY) wrong.push(`${at} is shut, and its card says what it asks after ${stateAfter[at].empty} answers that there is no row`);
      count("a card that goes by no row", now.shut && now.card === "words");
      if (stateAfter[at].marked && now.card === "words") wrong.push(`the card of ${at} is blocked, and says what it asks`);
      if (stateAfter[at].opens > ROW_OPENS) wrong.push(`rows opened ${at} more than ${ROW_OPENS} times in one block`);
    }
    if (does === "refusal" && !observed.chats[mid].shut) wrong.push(`${mid} was refused, and is open`);
    if (["block", "end", "card again", "refusal"].includes(does) && before && ((!before.chats[twin].shut && observed.chats[twin].shut) || (before.chats[twin].card === "words" && observed.chats[twin].card !== "words"))) wrong.push("the chat of the same id on the other computer closed too");
    if (observed.other.length) wrong.push(`asked for by itself: ${observed.other.join(", ")}`);
    count("a row lost while a card waits", does === "a row is lost" && was?.shut && was.card === "neutral");
    count("refused with its card open", does === "refusal" && was?.card === "words");
    count("refused while its cards or its row were read", does === "refusal" && was?.card === "neutral" && (cards.length || rows.length));
    count("refused past the three times", does === "refusal" && stateBefore[mid].opens === ROW_OPENS);
    return wrong;
  },
};

beforeEach(() => {
  setToken("t1");
  vi.stubGlobal("WebSocket", Socket);
  vi.stubGlobal("fetch", vi.fn(async (url: string, init: RequestInit = {}) => {
    const at = new URL(String(url), "http://demo"), path = at.pathname.replace("/api/v1", ""), had = hub, mid = at.searchParams.get("machine_id") as Mid;
    if ((init.method ?? "GET") !== "GET") other.push(`${init.method} ${path}`);
    if (path === "/interactions") { asks++; return new Promise<Response>((r) => { cards.push((gone) => r(gone ? json({}, 502) : json({ interactions: MIDS.map((m) => card(m, had[m].marked)) }))); }); }
    if (path !== "/sessions") return json({});
    if (!at.searchParams.has("session_id")) { other.push(path); return json({ sessions: MIDS.map(chat), remove: [], added: [], has_more: false, total: 2, revision: "s1" }); }
    return new Promise<Response>((r) => {
      rows.push({ mid, tell: (gone) => {
        if (gone) return r(LOST[lost++ % LOST.length]());
        const none = had[mid].marked || had[mid].away;
        if (none) hub = { ...hub, [mid]: { ...hub[mid], empty: hub[mid].empty + 1 } };
        r(json({ sessions: none ? [] : [chat(mid)], remove: [], has_more: false, total: none ? 0 : 1, revision: "s1" }));
      } });
    });
  }));
});
afterEach(() => { reset(); vi.unstubAllGlobals(); });

it("keeps the card of a refused chat closed with it, asks no more than it may, and opens both at the next real end", async () => {
  const open = { shut: false, card: "words" }, closed = { shut: true, card: "neutral" };
  for (let seed = 1; seed <= 200; seed++) {
    [spent, waiting] = [seed % 3 === 0, seed % 3 === 1];
    const run = await runMbtAsync(model, seed, { steps: 30 });
    if (!run.ok) {
      let least = run.steps.map((s) => s.action);
      for (let i = 0; i < least.length;) {
        const without = least.filter((_, at) => at !== i);
        if ((await runSequenceAsync(model, without)).ok) i++;
        else least = without;
      }
      expect.fail(`seed ${seed}: ${run.violation?.message}\n${least.map((a) => `${a.does} ${a.mid}`).join(", ")}`);
    }
    const mid = MIDS[seed % 2], says = (what: string) => `seed ${seed}: ${what}`, at = () => page().chats[mid];
    if (waiting) {
      // lost answers do not count, however many. The hub answers from here on: the first change can only have it asked again
      for (let i = 0; i <= EMPTY; i++) { await drain(); await tell({ does: "list without news", mid }); }
      await drain();
      expect(at(), says("the hub has no row")).toEqual({ shut: true, card: "words" });
    }
    if (hub[mid].marked) await tell({ does: "end", mid });
    hub = { ...hub, [mid]: { ...hub[mid], away: false } };
    if (at().shut && at().card === "words") await tell({ does: "refusal", mid }); // it went by no row: the hub has one again
    // refused on, whenever it is drawn: that comes to an end by itself
    expect(await drain([mid]), says("a chat that is refused on is asked for without an end")).toBeLessThan(40); // the answers that were out come one by one
    expect(at(), says("refused on")).toEqual(closed);
    count("refused until nothing asks any more");
    // a list opens it, and its card with it. The next refusal closes both at once, and asks for nothing once the three times are over
    for (let i = 0; i < 4; i++) {
      await tell({ does: "list", mid });
      await drain();
      expect(at(), says("a list has it")).toEqual(open);
      await tell({ does: "refusal", mid });
      expect(at(), says("refused again with its card open")).toEqual(closed);
      count("closed with its card open past the three times", !cards.length);
      await drain([mid]);
      expect(at(), says("refused on, once more")).toEqual(closed);
    }
    const before = asks;
    for (const does of ["refusal", "card again", "list without news", "refusal"] as const) { await tell({ does, mid }); expect(at(), says(`${does} past the three times`)).toEqual(closed); await drain([mid]); expect(at(), says(`after ${does}`)).toEqual(closed); }
    expect(asks - before, says("a refusal past the three times has the cards read")).toBe(0);
    // the next block and its end, or a list that has the chat: both are open, and nothing is out
    if (seed % 4 > 1) for (const does of ["block", "end"] as const) await tell({ does, mid });
    else await tell({ does: "list", mid });
    await drain();
    expect([at(), cards.length + rows.length], says("the real end")).toEqual([open, 0]);
    expect(other, says("sent or read by itself")).toEqual([]);
  }
  for (const [name, least] of Object.entries({ "a card that goes by no row": 25, "a row lost while a card waits": 200, "refused with its card open": 100, "refused while its cards or its row were read": 300, "refused past the three times": 200, "refused until nothing asks any more": 199, "closed with its card open past the three times": 500 })) expect(hits[name] ?? 0, name).toBeGreaterThan(least);
}, 60_000);
