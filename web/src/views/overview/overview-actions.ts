import { answeredSessions } from "../../lib/answered-lookup";
import { notYetTheUsers } from "../../lib/attention-reads";
import { requestHome, requestHomeMachine } from "../../lib/child-sessions";
import { agentsNeedsYouCountState, currentCountsHub } from "../../lib/counts-view";
import { scoped, type Scope } from "../../lib/current-assistant";
import type { CountsViewCount } from "../../lib/counts-wire";
import { foldedRow, homeKey } from "../../lib/folded-rows";
import { needsAnswer } from "../../lib/format";
import { homeNeedsYouDecisions, partitionDecisionTodos } from "../../lib/home-needs-you";
import { sameManager } from "../../lib/manager-choice";
import type { ManagerList } from "../../lib/managers";
import { agentKey } from "../../lib/pins";
import { runtimeNeedsYou } from "../../lib/runtime-list";
import { isMuted } from "../../lib/session-actions";
import { listedAgents } from "../../lib/sessions";
import { cardSessionRow, type State } from "../../lib/store";
import { makeSessionLookup, type Todo } from "../../lib/todos";
import type { Interaction, Session } from "../../lib/types";
import type { Snapshot } from "../pending-work-source";

export function agentCount(s: State, roster: ManagerList | null, manager: string) {
  const hub = currentCountsHub();
  if (s.readOnlySession || typeof agentsNeedsYouCountState(s.countsViews, hub, s.features, roster, manager) !== "number") return;
  return s.countsViews[hub]?.[manager]?.counts.agents_needs_you;
}

// Standalone card keys are valid alongside session keys. Only an uncarded Agent adds a wait.
// When the view is incomplete, the pending work pages supply the missing rows.
export function terminalKeys(count?: CountsViewCount) {
  if (!count || count.more || count.n !== (count.keys?.length ?? 0)) return;
  if (count.keys && !Array.isArray(count.keys)) return;
  const waits = new Set<string>();
  for (const row of count.keys ?? []) {
    if (typeof row?.id !== "string") return;
    if (row.id.startsWith("card:")) continue;
    if (!row.id.startsWith("agent:") || (row.cards && !Array.isArray(row.cards))) return;
    if (!row.cards?.length) waits.add(row.id.slice("agent:".length));
  }
  return waits;
}

/** One item per live request, uncarded terminal wait or current owner decision. The same request
 *  can be visible in a conversation, several tasks and both of the manager's counts. */
export function overviewActions(
  todos: Todo[], interactions: Interaction[], sessions: Session[], answered: State["answered"],
  mutes: State["mutes"], now: number, terminals?: ReadonlySet<string>,
  resolvedSessions: readonly Session[] = [],
) {
  // Pending-work rows are read separately from the bounded Agent page. Keep display/count filtering
  // on `sessions`, but let privacy and routing resolve off-page metadata from the raw pending read.
  const lookup = makeSessionLookup([...sessions, ...resolvedSessions]);
  const sessionFor = (ix: Interaction, mid = ix.machine_id, sid = ix.session_id) => {
    const row = lookup(mid, sid) ?? cardSessionRow(mid, sid);
    return row && sameManager(row.manager, ix.manager) ? row : undefined;
  };
  const occupied = new Set<string>();
  const byId = new Map<string, Interaction>();
  const standaloneCards = new Set<string>();
  for (const ix of interactions) {
    if (ix.mirror_of) continue;
    // Apply directory visibility to the issuing session before folding. A hidden child
    // must not claim a visible parent's independent terminal wait.
    const issuer = sessionFor(ix);
    if (issuer?.hidden_by_directory) continue;
    // Even a held or queued card should not appear again as an uncarded wait.
    occupied.add(homeKey(ix));
    occupied.add(agentKey(ix));
    if (!ix.id || notYetTheUsers(ix) || !needsAnswer(ix)) continue;
    const machine_id = requestHomeMachine(ix);
    const session_id = requestHome(ix);
    const home = sessionFor(ix, machine_id, session_id);
    if (isMuted(home ?? { machine_id, session_id }, mutes) || isMuted(issuer ?? ix, mutes)) continue;
    if (home?.hidden_by_directory) standaloneCards.add(ix.id);
    byId.set(ix.id, ix);
  }
  const cards = [...byId.values()];
  // A recent answer also folds into the parent's row. Ignore hidden children here too.
  const visibleAnswers = Object.fromEntries(Object.entries(answered).filter(
    ([, { ix }]) => !ix.folded_under || !sessionFor(ix)?.hidden_by_directory,
  ));
  const waiting = answeredSessions(sessions, cards, visibleAnswers);
  const dialogs = waiting.filter((s, index) => {
    // A locally answered copy overrides even a stale counted view until the next session update.
    if (s.hidden_by_directory || s !== sessions[index] || !runtimeNeedsYou(s) || s.quiet || isMuted(s, mutes)) return false;
    if (s.view?.reason?.kind === "cards" || occupied.has(agentKey(s)) || occupied.has(homeKey(s))) return false;
    return !terminals || terminals.has(agentKey(s));
  });
  // The agent_asks evidence belongs to the live card itself, never a second decision row.
  const decisions = homeNeedsYouDecisions(todos);
  const { current, recheck } = partitionDecisionTodos(decisions, now);
  const actionSessions = [...sessions, ...resolvedSessions];
  return { cards, standaloneCards, dialogs, current, recheck, actionSessions, count: cards.length + dialogs.length + current.length };
}

export function missingWaits(page: Session[], terminals?: ReadonlySet<string>) {
  if (!terminals) return true;
  const listed = new Set(page.map(agentKey));
  return [...terminals].some((key) => !listed.has(key));
}

// A single assistant's inputs, including the page used for ordinary follow-ups. A filtered read
// can replace the waiting rows, but it must never replace the regular task lookup.
export function overviewSource(scope: Scope, rows: Session[], whole: boolean, count?: CountsViewCount) {
  const page = scoped(rows, scope);
  const terminals = terminalKeys(count);
  const missing = !whole && missingWaits(page, terminals);
  return {
    missing,
    manager: scope.several ? scope.id : undefined,
    project(todos: Todo[], cards: Interaction[], answers: State["answered"], mutes: State["mutes"], now: number,
      pending?: Snapshot) {
      const answered = scope.several
        ? Object.fromEntries(Object.entries(answers).filter(([, a]) => scope.has(a.ix.manager))) : answers;
      // A legacy view derives its count per machine. Preserve a counted parent's cross-machine
      // rollup before deriving that view, without changing the raw children used for privacy.
      const homes = pending?.homes?.map((s) => terminals?.has(agentKey(s)) ? foldedRow(s) : s) ?? [];
      const pendingRows = pending?.loaded ? scoped([...pending.sessions, ...homes], scope) : [];
      const waits = pending?.loaded ? listedAgents(pendingRows, cards, mutes) : page;
      const items = overviewActions(todos, cards, waits, answered, mutes, now, terminals, pendingRows);
      return { ...items, todos, sessions: page, now, loading: missing && !pending?.loaded, error: pending?.error === true, retry: pending?.retry ?? (() => {}) };
    },
  };
}
