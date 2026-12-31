// @vitest-environment jsdom
// The states of a bot kept to Orca and of its chats (docs/web/web.md "Bots kept to Orca"), against a plain model of what the hub
// has told: random orders of rules and their end, rows, chats, cards, refusals, old copies and reloads. A rule can be about the
// bot's folder or only about the one its side chat works in. The bot of the same id on another computer has rules of its own, and a
// row that its owner registered by hand for that side chat. Each bot has a question that waits in its side chat, and what that asks
// is shown to nobody meanwhile. A failure prints its seed and the shortest order that shows it.
import { afterAll, beforeEach, expect, it, vi } from "vitest";
import { minimizeCounterexample, runMbt, type MbtModel } from "../test/mbt-engine";
import type { AgentSession } from "./agents";
import { setToken } from "./api";
import { resetBotBlockedForTests } from "./bot-blocked";
import { again, botNews, shut } from "./bot-shut";
import { changeInteraction, interactionByID } from "./store";
import type { Interaction, Session } from "./types";

const hub = vi.hoisted(() => ({ read: () => {} }));
vi.mock("./store", async (original) => ({ ...(await original<object>()), refreshCards: () => hub.read() }));

const MIDS = ["m1", "m2"] as const, CHATS = ["home", "side"] as const, HAND = "bot_hand:endpoint";
type Mid = (typeof MIDS)[number];
type Sid = (typeof CHATS)[number];
const DOES = ["rule", "rule for the side chat", "row", "row", "row read late", "hand row", "hand row", "hand row without an id", "chats", "chats", "card", "card again", "card of an older hub", "refusal of home", "refusal of the side chat", "refusal of the hand row", "reload"] as const;
type Does = (typeof DOES)[number];
interface Action { does: Does; mid: Mid }
/** What a page may go by. `own`: it was told of this chat alone. `of`: the page has seen whose chat it is. `by`: that is known of the shut one. */
interface Chat { shut: boolean; own: boolean; waits: boolean; listed: boolean; of: boolean; by: boolean }
/** `ruled`, `alone`: the hub's rules, for the bot and for its side chat. `blocked`: a row said it of the bot. `row`, `hand`: that row is
 *  shut, `own` when it is about itself alone, `said` when it has named the bot. `words`: the page has what the question asks. `guess`:
 *  something else than the hub's own copy of it took them away. `older`: the hub's copy says nothing of a bot, whatever its rules are. */
interface Told { older: boolean; ruled: boolean; alone: boolean; blocked: boolean; row: boolean; hand: { shut: boolean; own: boolean; said: boolean }; words: boolean; guess: boolean; chats: Record<Sid, Chat> }
type State = Record<Mid, Told>;
type Seen = { shut: string[]; again: string[]; words: string[] };

const ROW = { m1: "bot_one:endpoint", m2: "bot_two:endpoint" };
const row = (mid: Mid, blocked: boolean) => ({ id: ROW[mid], title: "Helper", bot: { machineId: mid, botId: "b1", status: "idle", ...(blocked ? { blocked } : { sessionId: "home" }) } }) as AgentSession;
const handRow = (blocked: boolean, id: boolean) => ({ id: HAND, title: "My helper", ...(blocked && { bot: { machineId: "m2", status: "idle", blocked, ...(id && { botId: "b1" }) } }) }) as AgentSession;
const chat = (mid: Mid, sid: string) => ({ machine_id: mid, session_id: sid, bot: { id: "b1", name: "Helper" } }) as Session;
const card = (mid: Mid, blocked: boolean) => ({ id: `i-${mid}`, machine_id: mid, session_id: "side", kind: "question", session_title: "Login page", questions: [{ question: "Roll back?", options: [] }], bot: { id: "b1", name: "Helper", ...(blocked && { blocked }) } }) as unknown as Interaction;
const OPEN = { shut: false, own: false, waits: false, listed: false, by: false }, NO_HAND = { shut: false, own: false, said: false };
const kept = (told: Told) => told.ruled || told.alone;

/** Whether the hub can say it now: it lists no chat that it keeps, and refuses no other. */
function can(told: Told, { does, mid }: Action): boolean {
  switch (does) {
    case "hand row": return mid === "m2";
    case "hand row without an id": return mid === "m2" && told.ruled; // right after a restart
    case "refusal of the hand row": return mid === "m2" && kept(told);
    case "card": case "refusal of the side chat": return kept(told);
    case "card again": return !kept(told);
    case "refusal of home": return told.ruled;
    case "chats": return !told.ruled;
    default: return true;
  }
}

/** The rules, as the document has them. */
function rules(state: State, action: Action): State {
  if (!can(state[action.mid], action)) return state;
  const next = { ...states(state, action) };
  if (action.does.startsWith("rule")) return next;
  // a card without a bot is of a chat, and that one is shut
  for (const mid of MIDS) if (next[mid].older && next[mid].words && next[mid].chats.side.shut) next[mid] = { ...next[mid], words: false, guess: true };
  // what was taken away without the hub's word on the question is read once nothing says any more that it is blocked
  // and so it is when something else than the card took it away: that can be a late word, and the hub's cards say which
  let read = !["card", "reload"].includes(action.does) && MIDS.some((mid) => state[mid].words && !next[mid].words && !next[mid].older);
  for (const mid of MIDS) {
    const told = next[mid];
    if (!told.guess || (!told.words && ((told.blocked && !told.older) || told.chats.side.shut))) continue;
    read ||= !told.words;
    next[mid] = { ...told, guess: false };
  }
  if (read) for (const mid of MIDS) next[mid] = { ...next[mid], ...hubCard(next[mid]) }; // all that wait
  return next;
}
/** The page has the hub's copy of the card alone, as after a reload. */
const hubCard = (told: Told): Partial<Told> => (told.older ? { words: !told.chats.side.shut, guess: told.chats.side.shut } : { words: !kept(told) });
const each = (told: Told, change: (c: Chat, sid: Sid) => Partial<Chat>): Told => ({ ...told, chats: Object.fromEntries(CHATS.map((sid) => [sid, { ...told.chats[sid], ...change(told.chats[sid], sid) }])) as Told["chats"] });
/** A row says that the bot is blocked: all of it is, and what was told of one chat alone still is. */
const block = (was: Told): Told => ({ ...(was.blocked ? was : each(was, (c) => ({ waits: c.waits && !c.by, ...(c.of && { shut: true, by: true, waits: false }) }))), blocked: true, ...(!was.older && { words: false, guess: was.guess || was.words }) });
/** The row that said so does not any more: a chat that a list had since is open, any other is asked for. */
const lift = (was: Told): Told => (was.blocked ? { ...each(was, (c) => (!c.shut || !c.by ? {} : c.listed ? OPEN : { waits: true })), blocked: false, row: false, hand: was.hand.own || !was.hand.said ? was.hand : NO_HAND } : was);
const alone = (was: Told, only: Sid, by?: true): Told => each(was, (c, sid) => (sid === only ? { shut: true, own: true, waits: false, listed: false, by: by ?? (c.by || c.of) } : {}));
function states(state: State, { does, mid }: Action): State {
  const was = state[mid], now = (told: Told): State => ({ ...state, [mid]: told });
  switch (does) {
    case "rule": return now({ ...was, ruled: !was.ruled });
    case "rule for the side chat": return now({ ...was, alone: !was.alone });
    case "row read late": return state;
    case "row":
      if (was.ruled) return now({ ...block(was), row: true });
      // it names the Home Chat: whose that is, and that it is open, but not when it was told of alone
      return now({ ...each(lift(was), (c, sid) => (sid !== "home" ? {} : c.own ? { waits: true, of: true } : { ...OPEN, of: true })), row: false });
    case "hand row":
      if (was.ruled) return now({ ...block(was), hand: { shut: true, own: false, said: true } });
      if (was.alone) return now({ ...was, hand: { ...was.hand, shut: true, own: true } });
      return now({ ...(was.hand.said ? lift(was) : was), hand: NO_HAND });
    case "hand row without an id": case "refusal of the hand row": return now({ ...was, hand: { ...was.hand, shut: true, own: true } }); // about itself
    case "chats": return now(each(was, (_, sid) => (sid === "side" && was.alone ? {} : was.blocked ? { ...OPEN, shut: true, listed: true, of: true, by: true } : { ...OPEN, of: true })));
    case "card": return now({ ...alone(was, "side", true), words: false, older: false, guess: was.guess || (was.older && was.words) });
    case "card again": return now({ ...was, words: true, older: false });
    case "card of an older hub": return now({ ...was, words: true, older: true });
    case "refusal of home": return now(alone(was, "home"));
    case "refusal of the side chat": return now({ ...alone(was, "side"), words: false, guess: was.guess || was.words });
    case "reload": return Object.fromEntries(MIDS.map((m) => [m, { ...each(state[m], () => ({ listed: false, of: false })), guess: false, ...hubCard(state[m]) }])) as unknown as State;
  }
}

const rows = new Map<Mid, AgentSession>(); // the copy a list still holds
/** An older hub: it says that the bot is blocked, and what the question asks all the same. */
const push = (mid: Mid, ix: Interaction) => { botNews({ cards: [ix] }); changeInteraction(`i-${mid}`, ix); };
/** What a hub has that knows nothing of a card's bot. */
const olderCard = (mid: Mid): Interaction => ({ ...card(mid, false), bot: undefined });
const listedCard = (mid: Mid, told: Told) => (told.older ? olderCard(mid) : card(mid, kept(told)));
let truth: State;
function tell(action: Action) {
  const { does, mid } = action, told = truth[mid];
  if (!can(told, action)) return;
  switch (does) {
    case "row":
      rows.set(mid, row(mid, told.ruled));
      return botNews({ rows: [rows.get(mid)!] });
    case "row read late": return botNews({ rows: rows.has(mid) ? [rows.get(mid)!] : [] });
    case "hand row": return botNews({ rows: [handRow(kept(told), told.ruled)] });
    case "hand row without an id": return botNews({ rows: [handRow(true, false)] });
    case "chats": return botNews({ chats: CHATS.filter((sid) => sid === "home" || !told.alone).map((sid) => chat(mid, sid)) });
    case "card": case "card again": return push(mid, card(mid, kept(told)));
    case "card of an older hub": return push(mid, olderCard(mid));
    case "refusal of home": return botNews({ refused: `/sessions/${mid}/home/items` });
    case "refusal of the side chat": return botNews({ refused: `/sessions/${mid}/side/items` });
    case "refusal of the hand row": return botNews({ refused: `/agents/sessions/${encodeURIComponent(HAND)}/messages` });
    case "reload":
      rows.clear();
      resetBotBlockedForTests();
      return hub.read();
  }
}
const page = (): Seen => ({ shut: [...shut.keys()].sort(), again: [...again].sort(), words: MIDS.filter((mid) => JSON.stringify(interactionByID(`i-${mid}`)).match(/Roll back|Login page/)) });
const chats = (state: State, is: (c: Chat) => boolean) => MIDS.flatMap((mid) => CHATS.filter((sid) => is(state[mid].chats[sid])).map((sid) => `${mid}/${sid}`));
const expected = (state: State): Seen => ({
  shut: [...MIDS.filter((mid) => state[mid].row).map((mid) => ROW[mid]), ...(state.m2.hand.shut ? [HAND] : []), ...chats(state, (c) => c.shut)].sort(),
  again: chats(state, (c) => c.waits).sort(),
  words: MIDS.filter((mid) => state[mid].words),
});

const hits: Record<string, number> = {};
const model: MbtModel<State, Action, Seen> = {
  name: "bot kept to Orca",
  initial: () => {
    localStorage.clear();
    rows.clear();
    resetBotBlockedForTests();
    const told = (): Told => ({ older: false, ruled: false, alone: false, blocked: false, row: false, hand: NO_HAND, words: true, guess: false, chats: { home: { ...OPEN, of: false }, side: { ...OPEN, of: false } } });
    truth = { m1: told(), m2: told() };
    hub.read = () => { for (const mid of MIDS) changeInteraction(`i-${mid}`, listedCard(mid, truth[mid])); };
    hub.read();
    return truth;
  },
  actions: (state) => MIDS.flatMap((mid) => DOES.map((does) => ({ does, mid })).filter((action) => can(state[mid], action))),
  step: (state, action) => {
    truth = state;
    tell(action);
    truth = rules(state, action);
    return { state: truth, observed: page() };
  },
  reference: (state, action) => expected(rules(state, action)),
  invariants: ({ stateBefore, action: { does, mid }, observed, expected: want, trace }) => {
    const before = trace.at(-2)?.observed ?? { shut: [], again: [], words: [...MIDS] }, wrong: string[] = [], was = stateBefore[mid];
    const opened = before.shut.filter((k) => !observed.shut.includes(k)), closed = observed.shut.filter((k) => !before.shut.includes(k));
    const ours = (k: string) => k === ROW[mid] || (mid === "m2" && k === HAND) || k.startsWith(`${mid}/`), own = (sid: Sid) => was.chats[sid].own && was.chats[sid].shut;
    const count = (name: string, on: unknown) => { if (on) hits[name] = (hits[name] ?? 0) + 1; };
    count("opened", opened.length);
    count("closed", closed.length);
    count("asked for", observed.again.length > before.again.length);
    count("one chat of an open bot", !was.blocked && !observed.shut.includes(ROW[mid]) && observed.shut.includes(`${mid}/side`) && !observed.shut.includes(`${mid}/home`));
    count("one chat outlasts its bot's block", does === "row" && was.blocked && !was.ruled && own("side"));
    count("a hand row outlasts its bot's block", does === "row" && mid === "m2" && was.blocked && !was.ruled && was.hand.own && was.hand.said);
    // the hub's own copy of the card says nothing of the bot, before this and after it
    const older = does === "card of an older hub" || (was.older && does !== "card" && does !== "card again"), side = `${mid}/side`;
    count("a card without a bot whose chat is shut", older && observed.shut.includes(side));
    count("the same over a reload", older && does === "reload" && observed.shut.includes(side));
    if (older && observed.shut.includes(side) && observed.words.includes(mid)) wrong.push("a card without a bot says what it asks though its chat is shut");
    count("words gone", before.words.length > observed.words.length);
    count("words back by a read", !does.startsWith("card") && does !== "reload" && before.words.length < observed.words.length);
    if (JSON.stringify(observed) !== JSON.stringify(want)) wrong.push(`page has ${JSON.stringify(observed)}, the rules say ${JSON.stringify(want)}`);
    if (![...opened, ...closed].every(ours)) wrong.push("the bot of the same id on the other computer changed");
    if (kept(was) && !older && ["card", ...(was.ruled ? ["row"] : [])].includes(does) && observed.words.includes(mid)) wrong.push("what the question asks is shown though the page was told");
    if (!was.ruled && !was.blocked && closed.some((k) => k !== `${mid}/side` && k !== HAND)) wrong.push("a word about the side chat closed more than that");
    for (const sid of CHATS) if (own(sid) && opened.includes(`${mid}/${sid}`) && does !== "chats") wrong.push(`${sid} was told of alone, and something else than a list that has it opened it`);
    if (closed.length && ["row read late", "reload", "chats"].includes(does) && !was.blocked) wrong.push("closed without a word that it is blocked");
    if (!observed.again.every((k) => observed.shut.includes(k))) wrong.push("a chat that is open is asked for");
    return wrong;
  },
};

beforeEach(() => setToken("t1"));
afterAll(() => localStorage.clear());

it("goes by what the hub said last, in any order, and by what that was about", () => {
  for (let seed = 1; seed <= 1500; seed++) {
    const result = runMbt(model, seed, { steps: 40 });
    if (!result.ok) {
      const least = minimizeCounterexample(model, result.steps.map((s) => s.action));
      expect.fail(`seed ${seed}: ${result.violation?.message}\n${least.minimized.map((a) => `${a.does} ${a.mid}`).join(", ")}`);
    }
    // whatever came before: once the rules are gone, the rows, a list and the cards open everything
    const last = result.steps.at(-1)!.stateAfter;
    truth = Object.fromEntries(MIDS.map((mid) => [mid, { ...last[mid], ruled: false, alone: false }])) as unknown as State;
    for (const mid of MIDS) {
      tell({ does: "row", mid });
      tell({ does: "hand row", mid });
      if (last[mid].blocked) for (const sid of CHATS) if (last[mid].chats[sid].by && shut.has(`${mid}/${sid}`)) expect(again.has(`${mid}/${sid}`), `seed ${seed}: ${mid}/${sid} is closed and nobody asks for it`).toBe(true);
      tell({ does: "chats", mid });
      if (last[mid].guess && !last[mid].words) expect(page().words, `seed ${seed}: nobody reads the question of ${mid}`).toContain(mid);
      tell({ does: "card again", mid });
    }
    expect(page(), `seed ${seed}`).toEqual({ shut: [], again: [], words: ["m1", "m2"] });
  }
  for (const [name, least] of Object.entries({ opened: 1000, closed: 1000, "asked for": 300, "one chat of an open bot": 300, "one chat outlasts its bot's block": 50, "a hand row outlasts its bot's block": 25, "words gone": 1000, "words back by a read": 25, "a card without a bot whose chat is shut": 1000, "the same over a reload": 100 })) expect(hits[name] ?? 0, name).toBeGreaterThan(least);
});
