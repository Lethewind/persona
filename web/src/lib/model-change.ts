// Where the chat marks that the replies' model changed (#5034, cindy's model-only switch divider): between two visible
// replies whose models are both known and differ. Only what the transcript says wrote a reply counts (Item.model), never
// the model picker; a reply whose model is unknown is skipped, and nothing goes inside an exchange.

import { legacyEngineSwitch } from "./engine-switch";
import { cleanModelRef, modelDisplayName, sameModelId } from "./model-display";
import { resolveAgyEffortVariant, splitAgyEffortVariant } from "./model-variant-groups";
import { isOrchestratorModelId } from "./orchestrator-models";
import type { ChatLine, ChatLinesOptions, Segment } from "./turns";
import type { Item, Session } from "./types";

export { resolveAgyEffortVariant };

/** The model the replies were written by before an exchange (`from`) and in it (`to`), as the transcript names them.
 *  `refusal`: the switch was an upstream refusal's fallback (#23233), the refusal record's category with it. */
export interface ModelChange {
  from: string;
  to: string;
  refusal?: { category?: string };
}

/** A model id without what only says where it runs or which snapshot it is, its case kept: a gateway's vendor path
 *  ("vendor/glm-5.1"), Bedrock's region and vendor prefix and version suffix ("us.anthropic.…-v1:0"), Vertex's
 *  "@<date>", a trailing "-YYYYMMDD". A context-size suffix ("[1m]") stays: it names another model to compare with. */
export function bareModel(id: string): string {
  let s = id.trim();
  s = s.slice(s.lastIndexOf("/") + 1);
  s = s.replace(/^(?:[a-z]+\.)?anthropic\./i, "");
  s = s.replace(/@[^@]*$/, "");
  s = s.replace(/-v\d+:\d+(?=(?:\[[^\]]*\])?$)/i, ""); // only with the colon: "deepseek-v3" is a model
  s = s.replace(/-\d{8}(?=(?:\[[^\]]*\])?$)/, "");
  return s || id.trim();
}

/** A model id as the chat names it, its name for people (#26534, lib/model-display.ts): "claude-sonnet-4-5-20250929" →
 *  "Sonnet 4.5", "model_api/seed-lite-20261124-1" → "Seed Lite". The id itself is the reply's model detail. */
export function replyModelName(id: string): string {
  return modelIdentity(id).name;
}

/** What the chat compares and shows of a model id: the same id written another way (an alias, a pinned snapshot,
 *  Bedrock's or Vertex's form, another case) has the same `canonical`. */
export interface ModelIdentity {
  canonical: string;
  name: string;
}

// Every push builds the chat's lines again and asks this of each exchange's model: a few ids, asked over and over.
const IDENTITIES = new Map<string, ModelIdentity>();
const MAX_IDENTITIES = 256;

export function modelIdentity(id: string): ModelIdentity {
  const known = IDENTITIES.get(id);
  if (known) return known;
  const bare = bareModel(id);
  const identity = { canonical: bare.toLowerCase(), name: modelDisplayName(id) || bare };
  if (IDENTITIES.size >= MAX_IDENTITIES) IDENTITIES.delete(IDENTITIES.keys().next().value!);
  IDENTITIES.set(id, identity);
  return identity;
}

function later(a: Item, b: Item): boolean {
  if (a.seq !== b.seq) return a.seq > b.seq;
  return Number(a.id.split("#")[1] ?? 0) > Number(b.id.split("#")[1] ?? 0);
}

/** The model that wrote an exchange's reply: that of its latest assistant item that names one, its answer and every
 *  step alike (a tool call included), so work a fallback model did after the last words counts. */
export function replyModel(seg: Segment): string | undefined {
  let latest: Item | undefined;
  const see = (it: Item | undefined) => {
    if (it?.role === "assistant" && it.model && (!latest || later(it, latest))) latest = it;
  };
  see(seg.answer);
  for (const st of seg.steps) see(st.kind === "tool" ? st.use : st.item);
  return latest?.model;
}

/** The switch an upstream refusal's fallback record names (#2528): the model it moved to; undefined for any other
 *  notice, a refusal without a fallback, or one whose fallback model is not recorded. */
function refusalSwitch(item: Item): { to: string; category?: string } | undefined {
  const r = item.model_refusal;
  return r?.subtype === "model_refusal_fallback" && r.fallback_model ? { to: r.fallback_model, category: r.category } : undefined;
}

const sameModel = (a: ModelIdentity, b: ModelIdentity) => a.canonical === b.canonical || a.name === b.name;

/** `lines` with each visible exchange whose reply's model differs from the previous visible reply's marked
 *  (Segment.modelChange). The same model written another way is no change (modelIdentity), nor are two ids the chat
 *  names alike. A folded round (supervision, background) is no visible reply; an exchange whose model is unknown
 *  neither gets a mark nor ends the run. The first exchange on another engine (Segment.engineSwitch, #5054) gets none:
 *  its switch divider names the model already; the next exchange is compared with it.
 *  An upstream refusal's fallback notice after an exchange whose divider names the same switch puts its reason on that
 *  divider (`refusal`) and is marked `onDivider`, so the chat says the switch once (#23233, #24276); one with no
 *  such divider is the switch's mark itself, so the next reply on its model gets none. */
export function markModelChanges(lines: ChatLine[], collaborationRoles = true): ChatLine[] {
  let previous: { id: string; identity: ModelIdentity } | undefined;
  let lastSegment = -1;
  const out: ChatLine[] = [];
  for (const line of lines) {
    if (line.kind === "notice") {
      const refused = refusalSwitch(line.item);
      if (refused) {
        const to = modelIdentity(refused.to);
        const seg = out[lastSegment];
        const change = seg?.kind === "segment" ? seg.seg.modelChange : undefined;
        if (seg?.kind === "segment" && change && sameModel(modelIdentity(change.to), to)) {
          out[lastSegment] = { ...seg, seg: { ...seg.seg, modelChange: { ...change, refusal: { category: refused.category } } } };
          out.push({ ...line, onDivider: true });
          continue;
        }
        previous = { id: refused.to, identity: to };
      }
      out.push(line);
      continue;
    }
    if (line.kind !== "segment") {
      out.push(line);
      continue;
    }
    const model = replyModel(line.seg);
    if (model) {
      const from = previous;
      const identity = modelIdentity(model);
      previous = { id: model, identity };
      const sw = collaborationRoles ? line.seg.engineSwitch : legacyEngineSwitch(line.seg.engineSwitch);
      if (from && !sw && !sameModel(from.identity, identity)) {
        out.push({ ...line, seg: { ...line.seg, modelChange: { from: from.id, to: model } } });
        lastSegment = out.length - 1;
        continue;
      }
    }
    out.push(line);
    lastSegment = out.length - 1;
  }
  return out;
}

/** What an exchange's footer says of the model that wrote its reply (#26534, docs/web/web.md "Model names"): `answered`
 *  the id the transcript reports (the real upstream name, shown with the reply's model detail); `picked` the id that was
 *  asked for then, where known; `switched` the model a switch just before the exchange went to; `off` the model
 *  differs from the pick and this reply shows the warning. Orchestrator attribution can carry both IDs quietly. */
export interface ReplyModel {
  answered: string;
  picked?: string;
  switched?: string;
  off?: boolean;
}

/** The model a switch's notice went to (Item.model_switch, #26534); undefined for any other item. */
const switchOf = (item: Item | undefined): string | undefined =>
  item?.role === "system" && item.kind === "notice" && typeof item.model_switch === "string" ? item.model_switch : undefined;

const orchestratorSelection = (agent: string | undefined, pick: string | undefined) =>
  agent === "agy" && isOrchestratorModelId(cleanModelRef(pick));

const VARIANT_EFFORT_LEVELS = new Set(["low", "medium", "high", "xhigh", "max"]);

/** Effective requested model for reply-model mismatch detection: folds a persisted `model_pick.effort` into a legacy
 *  misaligned Antigravity variant pick (e.g. `requested_model="...-medium"`, `model_pick={model:"...-medium",
 *  effort:"xhigh"}` -> `"...-xhigh"`) or a canonical folded base pick when the session answers with a suffixed variant
 *  of that base. Never reads `session.effort` on its own, so genuine downgrades from `xhigh` to `medium` still warn. */
export function effectiveRequestedModel(
  session: Pick<Session, "agent" | "launcher" | "model" | "requested_model" | "model_pick"> | undefined,
): string | undefined {
  const requested = session?.requested_model;
  if (!requested) return requested;
  const pick = session?.model_pick;
  const effort = pick?.effort?.trim().toLowerCase();
  if (!pick?.model || !effort || !VARIANT_EFFORT_LEVELS.has(effort)) return requested;
  if (!sameModelId(requested, pick.model)) return requested;
  const isAgy =
    session.agent === "agy" ||
    session.launcher === "agy" ||
    pick.runtime === "agy" ||
    pick.launcher === "agy";
  if (isAgy) {
    const resolved = resolveAgyEffortVariant(requested, effort);
    if (resolved) return resolved;
  }
  const actualParts = splitAgyEffortVariant(session.model);
  if (actualParts && sameModelId(requested, actualParts.base)) {
    const windowMatch = /\[1m\]$/i.exec(requested.trim());
    const window = windowMatch ? windowMatch[0] : "";
    return `${actualParts.base}-${effort}${window}`;
  }
  return requested;
}

/** A recorded Orchestrator pick stays attached across answering model changes until a recorded switch. For ordinary
 *  picks, an unexplained model change still ends the known run. Live `asked` can name the pick in the latest ordinary
 *  run, but for Orchestrator it can only describe the newest reply because the answering model can change at any time.
 *  A pending switch or unanswered exchange prevents using that live snapshot. The label shows known attribution;
 *  only explicit fallback evidence turns an Orchestrator mismatch into a warning. */
export function markReplyModels(
  lines: ChatLine[],
  { asked, replyModelAgent, activeModelFallback, stale }: Pick<ChatLinesOptions, "asked" | "replyModelAgent" | "activeModelFallback" | "stale"> = {},
): ChatLine[] {
  const out = lines.slice();
  const latestEngineStart = lines.findLastIndex((line) => line.kind === "segment" && line.seg.engineSwitch);
  let agent = latestEngineStart === -1 ? replyModelAgent : undefined;
  const eras: { pick?: string; marked: boolean; agent?: string }[] = [{ marked: false, agent }];
  const marks: { at: number; answered: string; switched?: string; era: number; fallback: boolean }[] = [];
  let pending: string | undefined;
  let previous: string | undefined;
  let fallbackTo: string | undefined;
  let latestAnswered = false;
  out.forEach((line, i) => {
    if (line.kind === "notice") {
      const switched = switchOf(line.item);
      if (switched !== undefined) {
        pending = switched;
        fallbackTo = undefined;
        out[i] = { ...line, onDivider: true };
      }
      const refused = refusalSwitch(line.item);
      if (refused) {
        // The transcript places this notice after its exchange, including when the answering model stayed the same.
        const lastReply = marks.at(-1);
        if (latestAnswered && lastReply && sameModelId(lastReply.answered, refused.to)) lastReply.fallback = true;
        if (line.item.model_refusal?.scope === "session") fallbackTo = refused.to;
      }
      return;
    }
    if (line.kind !== "segment") return;
    if (line.seg.engineSwitch) {
      agent = (i === latestEngineStart ? replyModelAgent : undefined) ?? line.seg.engineSwitch.to;
      eras.push({ marked: false, agent });
      pending = undefined;
      previous = undefined;
      fallbackTo = undefined;
    }
    const answered = replyModel(line.seg);
    latestAnswered = Boolean(answered);
    if (answered) {
      let to: string | undefined;
      if (pending !== undefined) {
        to = pending || undefined;
        eras.push({ pick: to, marked: true, agent });
        pending = undefined;
      } else if (previous && !sameModelId(previous, answered) && modelIdentity(previous).canonical !== modelIdentity(answered).canonical &&
          !orchestratorSelection(agent, eras.at(-1)?.pick)) {
        eras.push({ marked: false, agent });
      }
      if (fallbackTo && !sameModelId(fallbackTo, answered)) fallbackTo = undefined;
      marks.push({ at: i, answered, switched: to, era: eras.length - 1, fallback: Boolean(fallbackTo) });
      previous = answered;
    }
    // a switch inside the exchange's own work applies from the next one
    for (const st of line.seg.steps) {
      const inner = st.kind === "notice" ? switchOf(st.item) : undefined;
      if (inner !== undefined) {
        pending = inner;
        fallbackTo = undefined;
      }
    }
  });
  const last = eras[eras.length - 1];
  const currentReply = latestAnswered && pending === undefined;
  const latest = currentReply && !stale ? marks.at(-1) : undefined;
  const currentFallback = latest && activeModelFallback?.subtype === "model_refusal_fallback" &&
    activeModelFallback.fallback_model && sameModelId(activeModelFallback.fallback_model, latest.answered)
    ? activeModelFallback : undefined;
  const orchestratorAsk = orchestratorSelection(agent, asked) ? asked : undefined;
  const fallbackAsk = orchestratorSelection(agent, currentFallback?.original_model) ? currentFallback?.original_model : undefined;
  if (currentReply && !last.marked && !orchestratorAsk && !fallbackAsk) last.pick = asked;
  for (const m of marks) {
    const line = out[m.at];
    if (line.kind !== "segment") continue;
    const era = eras[m.era];
    const pick = era.pick ?? (!era.marked && m === latest ? fallbackAsk ?? orchestratorAsk : undefined);
    const orchestrated = orchestratorSelection(era.agent, pick);
    const rm: ReplyModel = { answered: m.answered };
    if (pick) rm.picked = pick;
    if (m.switched && !orchestrated) rm.switched = m.switched;
    if (pick && !sameModelId(pick, m.answered) && (!orchestrated || m.fallback || (m === latest && currentFallback))) rm.off = true;
    out[m.at] = { ...line, seg: { ...line.seg, replyModel: rm } };
  }
  return out;
}
