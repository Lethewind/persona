import { stripLeadingContextBlocks } from "./compatibility";
import { agyQuotaLimit, inlineMediaBudgetError, parseAPIError } from "./api-errors";
import { injectedOf } from "./injected";
import { hasOwnerRequestContext, sourceMetadataKind, sourceOf } from "./message-source";
import { readPersonaToolCall } from "./persona-tool-call";
import type { Item, MessageSource } from "./types";

// Full-caliber background folding in the main conversation (#7711's push grading): which rounds the owner need not see,
// and which must stay visible. Pure functions shared by lib/turns.ts and the inline background grouping, so both read
// one classification (docs/assistant/assistant.md "Background rounds"). `pushGrading` off keeps the older rules exactly.

/** What a folded background round is. */
export type BackgroundFoldCategory =
  | "supervision"
  | "conversation"
  | "patrol"
  | "scheduled_task"
  | "internal_review"
  | "settled_approval"
  | "extension"
  | "notice";

/** Live pending approval/decision/plan identifiers for keeping active cards fail-visible while letting settled rounds fold. */
export interface ActivePendingSignals {
  activeToolUseIds?: ReadonlySet<string>;
  activeInteractionIds?: ReadonlySet<string>;
  activePlanIds?: ReadonlySet<string>;
}

export interface MainChatFoldSwitches {
  isMain?: boolean;
  /** `AssistantInfo.main_background_folded` is not off (lib/background-fold.ts). */
  foldBackground?: boolean;
  /** The hub's push grading switch (`hello.push_grading` / `push_grading`). */
  pushGrading?: boolean;
}

/** Full-caliber folding runs only in the main conversation with both switches on; anything else keeps the old rules. */
export function foldsMainChatBackground(s: MainChatFoldSwitches): boolean {
  return s.isMain === true && s.foldBackground === true && s.pushGrading === true;
}

/** A receipt as JSON, tolerating a runtime's leading timestamp headers (`{` … `}` taken as written). */
export function receiptOf(result: Item | undefined): Record<string, unknown> | undefined {
  const text = result?.text ?? "", start = text.indexOf("{"), end = text.lastIndexOf("}");
  if (start < 0 || end <= start) return undefined;
  try {
    const value: unknown = JSON.parse(text.slice(start, end + 1));
    return value && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : undefined;
  } catch { return undefined; }
}

const INTERRUPT_MARKERS = new Set(["已中断", "Interrupted", "中断しました"]); // i18n-ignore: transcript markers
const RETRY_SUFFIX = "（正在重试）"; // i18n-ignore: transcript.APIRetrying
const EXTRA_CUTOFF_RE = /^(?:Please run \/login|Login expired ·|OAuth token revoked ·|Login reached its time limit ·|Request rejected \(429\) · upstream account quota usage limit has been reached; an account becomes available again at |The '[^'\r\n]+' model is not supported when using [^\r\n]+$|You(?:'|’)ve hit your [^·\n.]{0,40}\blimit\b)|^(?:this conversation was compacted natively by |request inline media budget exceeded\b)/i;

function isCutOffReply(text: string | undefined): boolean {
  const s = text?.trim() ?? "";
  if (!s) return false;
  if (parseAPIError(s) !== null || agyQuotaLimit(s) !== undefined) return true;
  if (EXTRA_CUTOFF_RE.test(s)) return true;
  return inlineMediaBudgetError(s) && /^request inline media budget exceeded\b/i.test(s);
}

/** A terminal (not retrying) API error, an interruption or a refusal: the round must stay visible. */
function terminalNotice(it: Item, strictDetach = false): boolean {
  if (it.model_refusal) return true;
  if (strictDetach && it.kind === "notice" && it.is_error === true) return true;
  if (strictDetach && it.role === "assistant" && it.kind === "text" && !it.narration && (it.is_error === true || isCutOffReply(it.text))) return true;
  const text = it.kind === "notice" && !it.task && !it.wake ? it.text?.trimEnd() ?? "" : "";
  return !!text && (INTERRUPT_MARKERS.has(text) || !text.endsWith(RETRY_SUFFIX) && parseAPIError(text) !== null);
}

function pairedResult(use: Item, results?: ReadonlyMap<string, Item>): Item | undefined {
  return results?.get(use.id) ?? (use.tool_use_id ? results?.get(use.tool_use_id) : undefined);
}

function strictQuietReceipt(res: Item): boolean {
  const obj = strictReceiptObject(res);
  if (!obj || obj.quiet !== true) return false;
  if (obj.error !== undefined && (typeof obj.error !== "string" || obj.error.trim() !== "")) return false;
  if (obj.ok !== undefined && obj.ok !== true) return false;
  if (obj.status !== undefined && (typeof obj.status !== "string" || !/^(?:ok|quiet)$/i.test(obj.status.trim()))) return false;
  return true;
}

const isPlainObj = (v: unknown): v is Record<string, unknown> => Boolean(v && typeof v === "object" && !Array.isArray(v));
export const isClippedObj = (v: unknown): boolean => isPlainObj(v) && "zz_persona_clipped" in v;
export const isIncompleteTool = (it: Item) => it.stored?.complete === false || Boolean(it.full_size);
const isDispatcherName = (name?: string) => name === "persona_call" || name === "persona_tool_call";
export const isOwnerInjected = (inj: ReturnType<typeof injectedOf>): boolean =>
  inj?.level === "user" || inj?.state === "limit_continue" || inj?.state === "limit_fallback" || inj?.state === "wake";

/** Reports whether a fold carries unrecovered tool error evidence (or legacy fold errors without explicit "none"). */
export const foldHasUnrecoveredError = (fold: Item["fold"]): boolean =>
  Boolean(fold && (fold.unrecovered_error ? fold.unrecovered_error !== "none" : (fold.errors ?? 0) > 0));

function canonicalJSON(v: unknown): string {
  if (v === null || typeof v !== "object") return JSON.stringify(v);
  if (Array.isArray(v)) return `[${v.map(canonicalJSON).join(",")}]`;
  const rec = v as Record<string, unknown>;
  const keys = Object.keys(rec).sort();
  return `{${keys.filter((k) => rec[k] !== undefined).map((k) => `${JSON.stringify(k)}:${canonicalJSON(rec[k])}`).join(",")}}`;
}

/** Deterministic operation key (tool name + canonical input) so only a retry of the SAME operation recovers an error (R9-04). */
function canonicalToolOpKey(it: Item): string {
  if (it.kind !== "tool_use" || isIncompleteTool(it) || isClippedObj(it.tool_input)) return "";
  const { bareName, input } = readPersonaToolCall(it);
  const name = (bareName || it.tool_name || "").trim().toLowerCase();
  if (!name || input === undefined || isClippedObj(input)) return "";
  try {
    return `${name}\0${canonicalJSON(input)}`;
  } catch {
    return "";
  }
}

/** Whether a round ends with an unrecovered tool error or folded error block; only a later clean retry of the SAME operation recovers it (B06, R9-04). */
function hasUnrecoveredToolError(items: readonly Item[]): boolean {
  const useKey = new Map<string, string>(), useIdx = new Map<string, number>(), failed = new Map<string, number>();
  for (let i = 0; i < items.length; i++) {
    const it = items[i];
    if (it.kind === "tool_use" && it.tool_use_id) {
      useKey.set(it.tool_use_id, canonicalToolOpKey(it));
      useIdx.set(it.tool_use_id, i);
    } else if (it.kind === "tool_result") {
      const key = it.tool_use_id ? (useKey.get(it.tool_use_id) ?? "") : "";
      if (it.is_error === true) failed.set(key, i);
      else if (key) {
        const errIdx = failed.get(key);
        if (errIdx !== undefined && (useIdx.get(it.tool_use_id!) ?? -1) > errIdx) failed.delete(key);
      }
    }
    if (it.unrecoveredError || foldHasUnrecoveredError(it.fold)) failed.set("", i);
  }
  return failed.size > 0;
}

/** A round holding a successful `schedule_run_quiet` (`{"quiet":true}`): in strict mode every quiet call must succeed cleanly (B07). */
function quietScheduledRun(items: readonly Item[], results?: ReadonlyMap<string, Item>, strictDetach = false, ambiguous?: ReadonlySet<string>): boolean {
  if (!strictDetach) {
    return items.some((it) => {
      if (it.kind !== "tool_use" || !it.tool_use_id || readPersonaToolCall(it).bareName !== "schedule_run_quiet") return false;
      const res = pairedResult(it, results);
      return Boolean(res && !res.is_error && receiptOf(res)?.quiet === true);
    });
  }
  let sawValid = false;
  for (const it of items) {
    if (it.kind !== "tool_use") continue;
    const incomplete = isIncompleteTool(it);
    const rawBare = readPersonaToolCall({ tool_name: it.tool_name }).bareName;
    if (isDispatcherName(rawBare) && (incomplete || !isPlainObj(it.tool_input) || isClippedObj(it.tool_input))) return false;
    if (readPersonaToolCall(it).bareName !== "schedule_run_quiet") continue;
    if (!it.tool_use_id || incomplete || ambiguous?.has(it.id)) return false;
    const res = pairedResult(it, results);
    if (!res || res.is_error || !strictQuietReceipt(res)) return false;
    sawValid = true;
  }
  return sawValid;
}

/** An explicit P1 notify_user without the owner's own words: background news either classifier may fold. */
export const backgroundNewsNotice = (input: Item["tool_input"]): boolean => input?.push_level === "P1" && !input?.owner_quote;

function isPotentialOwnerTool(name?: string): boolean {
  return name === "ask_user" || name === "urgent_call" || name === "notify_user" ||
    name === "ask_escalate" || name === "task_review" || name === "supervision_finish" ||
    name === "task_plan" || name === "persona_call" || name === "persona_tool_call";
}

/** Reports whether a fold carries explicit owner-alert evidence (including unknown future non-"none" states). */
export const foldHasOwnerAlert = (fold: Item["fold"]): boolean =>
  Boolean(fold?.owner_alert && fold.owner_alert !== "none");

/** Conservative veto for legacy folds lacking owner_alert (missing/truncated tool inventory or owner/dispatcher tool). */
export function legacyFoldMayHideOwnerAlert(fold: Item["fold"]): boolean {
  if (!fold || fold.owner_alert) return false;
  if ((fold.tools ?? 0) > 0 && !(fold.tool_names?.length)) return true;
  if ((fold.tool_names?.length ?? 0) >= 10) return true;
  return Boolean(fold.tool_names?.some((tool_name) => isPotentialOwnerTool(readPersonaToolCall({ tool_name }).bareName)));
}

const AGY_TS_HDR = /^(?:Created At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\r?\nCompleted At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})(?:\r?\n|$))+/;

/** Strip leading Antigravity Created At / Completed At RFC3339 wrapper lines (and an immediate Output: line) from tool results. */
export function stripToolResultTimestampHeaders(text: string): string {
  if (!text.startsWith("Created At: ")) return text;
  const m = AGY_TS_HDR.exec(text);
  return m ? text.slice(m[0].length).replace(/^Output:\r?\n/, "") : text;
}

const LEGACY_ESCALATE_RE = /^(?:The card went one level up its custody chain, to [^\s.]+\.|[1-9]\d* card\(s\) of task [^\s,]+ went one level up, to [^\s,]+, with your reason; the owner is not asked\. Tell the main conversation how it ends with conversation_send when that matters\.)$/;
const PLAN_NEEDS_START_RE = /^Plan\s+([^\s]+)\s+needs the user's Start\b/;
const JSON_TOK = /"(?:\\.|[^"\\])*"|[{}[\],:]/g;

function hasDuplicateTopLevelKey(raw: string): boolean {
  const seen = new Set<string>();
  let depth = 0, expectKey = true;
  for (const [tok] of raw.matchAll(JSON_TOK)) {
    if (tok === "{" || tok === "[") { depth++; if (depth === 1) expectKey = true; }
    else if (tok === "}" || tok === "]") depth--;
    else if (tok === "," && depth === 1) expectKey = true;
    else if (tok === ":" && depth === 1) expectKey = false;
    else if (depth === 1 && expectKey && tok[0] === '"') {
      let key: string;
      try { key = JSON.parse(tok) as string; } catch { return true; }
      if (seen.has(key)) return true;
      seen.add(key);
      expectKey = false;
    }
  }
  return false;
}

function strictReceiptObject(result: Item | undefined): Record<string, unknown> | undefined {
  const raw = stripToolResultTimestampHeaders(result?.text ?? "").trim();
  if (!raw.startsWith("{") || hasDuplicateTopLevelKey(raw)) return undefined;
  try {
    const v: unknown = JSON.parse(raw);
    return v && typeof v === "object" && !Array.isArray(v) ? v as Record<string, unknown> : undefined;
  } catch { return undefined; }
}

export function strictInternalEscalate(result: Item | undefined): boolean {
  if (!result || result.is_error) return false;
  const raw = stripToolResultTimestampHeaders(result.text ?? "");
  const trimmed = raw.trim();
  if (trimmed.startsWith("{") || trimmed.startsWith("[")) {
    const obj = strictReceiptObject(result);
    return Boolean(obj && obj.background === true && Object.keys(obj).every((k) => k === "background" || (k === "message" && typeof obj.message === "string")));
  }
  return LEGACY_ESCALATE_RE.test(raw);
}

export function strictInternalReview(result: Item | undefined): boolean {
  if (!result || result.is_error) return false;
  const obj = strictReceiptObject(result);
  if (!obj || obj.background !== true) return false;
  return obj.error === undefined || (typeof obj.error === "string" && !obj.error.trim());
}

const isEscalatedReviewText = (raw: string): boolean =>
  raw.includes("The owner was asked whether to postpone it") || raw.includes("waits for the user") || raw.includes("started on the next model candidate");

/** Whether a task_review receipt shows the server converted parked/rework into an owner-facing decision (R9-03). */
export function taskReviewEscalatedToOwner(result: Item | undefined): boolean {
  if (!result || result.is_error) return false;
  const raw = stripToolResultTimestampHeaders(result.text ?? "").trim();
  if (!raw) return false;
  if (isEscalatedReviewText(raw)) return true;
  const obj = strictReceiptObject(result);
  return Boolean(obj && (obj.needs_user === true || obj.owner_action === true || obj.verdict === "needs_user"));
}

function taskPlanReceipt(result: Item | undefined): { planId?: string; needsStart: boolean } {
  const raw = stripToolResultTimestampHeaders(result?.text ?? "").trim();
  const textMatch = PLAN_NEEDS_START_RE.exec(raw);
  if (textMatch) return { planId: textMatch[1], needsStart: true };
  const rec = receiptOf(result);
  const planId = typeof rec?.plan_id === "string" ? rec.plan_id : typeof rec?.id === "string" ? rec.id : undefined;
  const needsStart = rec?.needs_start === true || rec?.state === "open";
  return { planId, needsStart };
}

/** Whether an ask_user tool call is still actively waiting for the owner (not yet settled). */
export function isActiveAskUserCall(
  it: Item,
  result: Item | undefined,
  active?: ActivePendingSignals,
): boolean {
  if (!result) return true;
  if (it.tool_use_id && active?.activeToolUseIds?.has(it.tool_use_id)) return true;
  const ixId = receiptOf(result)?.interaction_id;
  return typeof ixId === "string" && Boolean(active?.activeInteractionIds?.has(ixId));
}

/** Single-pass scan for owner-visible signals vs settled approval/decision calls. */
function roundSignal(items: readonly Item[], results?: ReadonlyMap<string, Item>, active?: ActivePendingSignals, strictDetach = false, ambiguous?: ReadonlySet<string>): "owner" | "settled" | false {
  if (strictDetach && hasUnrecoveredToolError(items)) return "owner";
  let settled = false;
  let useById: Map<string, Item | null> | undefined;
  if (strictDetach) {
    useById = new Map();
    for (const u of items) {
      if (u.kind === "tool_use" && u.tool_use_id) useById.set(u.tool_use_id, useById.has(u.tool_use_id) ? null : u);
    }
  }
  for (const it of items) {
    if (it.supervisionUser || it.supervision_user || it.fold?.supervision_user || terminalNotice(it, strictDetach)) return "owner";
    if (strictDetach && (
      it.ownerAlertAttempt || foldHasOwnerAlert(it.fold) || legacyFoldMayHideOwnerAlert(it.fold) ||
      it.role === "assistant" && !it.narration && it.is_error
    )) return "owner";
    if (strictDetach && it.kind === "tool_result" && !it.is_error) {
      const pairedUse = it.tool_use_id ? useById?.get(it.tool_use_id) : undefined;
      if (pairedUse === null) return "owner";
      if (pairedUse) {
        const inner = readPersonaToolCall(pairedUse).bareName;
        if (inner === "task_review" && taskReviewEscalatedToOwner(it) || inner === "task_plan" && taskPlanReceipt(it).needsStart) return "owner";
      } else {
        const raw = stripToolResultTimestampHeaders(it.text ?? "").trim();
        if (isEscalatedReviewText(raw) || PLAN_NEEDS_START_RE.test(raw)) return "owner";
      }
    }
    if (it.kind !== "tool_use") continue;
    const incomplete = isIncompleteTool(it);
    const rawBare = readPersonaToolCall({ tool_name: it.tool_name }).bareName;
    if (strictDetach && (
      ambiguous?.has(it.id) || isClippedObj(it.tool_input) ||
      isDispatcherName(rawBare) && !isPlainObj(it.tool_input) ||
      incomplete && (isDispatcherName(rawBare) || isPotentialOwnerTool(rawBare) || rawBare === "schedule_run_quiet")
    )) return "owner";
    const { bareName: name, input: rawInput } = readPersonaToolCall(it);
    const input = isPlainObj(rawInput) ? rawInput : undefined;
    // Unresolved, clipped, or incomplete Persona dispatch envelopes cannot prove the inner tool was non-owner.
    if (strictDetach && (isDispatcherName(name) || (incomplete || isClippedObj(input)) && isPotentialOwnerTool(name))) return "owner";
    const result = pairedResult(it, results);
    if (name === "urgent_call") return "owner";
    if (name === "ask_user") {
      if (strictDetach || isActiveAskUserCall(it, result, active)) return "owner";
      if (!result?.is_error) settled = true;
      continue;
    }
    if (!strictDetach && name === "task_review" && isIncompleteTool(it)) return "owner";
    // A task_review without a complete paired receipt is still live or has an unknowable verdict. The server treats
    // every unpaired tool_use as a hard fold boundary (fold_background.go pairedToolUseIDs), so fail closed in both
    // fold modes. This runs before the error-result skip so a truncated error receipt fails visible too (#36137).
    if (name === "task_review" && (!result || isIncompleteTool(result))) return "owner";
    if (!strictDetach && result?.is_error) continue;
    if (name === "task_plan") {
      if (!result) return "owner";
      if (result.is_error) continue;
      const { planId, needsStart } = taskPlanReceipt(result);
      if (planId && active?.activePlanIds?.has(planId)) return "owner";
      if (strictDetach && (needsStart || (!planId && Boolean(active?.activePlanIds?.size)))) return "owner";
      settled = true;
      continue;
    }
    // An explicit P1 notice without the owner's own words is background news; strict detachment keeps every notify_user.
    if (name === "notify_user") { if (strictDetach || !backgroundNewsNotice(input)) return "owner"; continue; }
    if (name === "supervision_finish") {
      if (input?.visibility === "user" || !result?.is_error && receiptOf(result ?? it)?.visibility === "user") return "owner";
    } else if (name === "task_review") {
      if (!input || isClippedObj(input)) return "owner";
      if (input.verdict === "needs_user") return "owner";
      if (input.verdict === "accepted") {
        if (input.user_check === true) return "owner";
        if (strictDetach && !strictInternalReview(result)) return "owner";
      } else if (input.verdict === "parked" || input.verdict === "rework") {
        if (taskReviewEscalatedToOwner(result)) return "owner";
        if (strictDetach && result?.is_error) return "owner";
      } else if (strictDetach && taskReviewEscalatedToOwner(result)) {
        return "owner";
      }
    } else if (name === "ask_escalate" && (strictDetach ? !strictInternalEscalate(result) : receiptOf(result ?? it)?.background !== true)) {
      return "owner";
    }
  }
  return settled ? "settled" : false;
}

export interface BackgroundRound {
  /** The round's items in arrival order, its opening input first; its display provenance (lib/message-source.ts). */
  items: readonly Item[];
  source?: MessageSource;
  results?: ReadonlyMap<string, Item>;
  ambiguous?: ReadonlySet<string>;
  active?: ActivePendingSignals;
}

// The original ask_later receipt is the same in every locale. Only card_wake_retry's outer prelude is localized.
const CARD_ANSWER_HEADER = /^🔔 你 \d{2}-\d{2} \d{2}:\d{2} 用 ask_user 问过用户（wait: false，当时没有等回答）：$/u; // i18n-ignore: transcript marker
const CARD_ANSWER_MARKER = "用户在卡片上回答了："; // i18n-ignore: transcript marker
const CARD_ANSWER_NEXT = "照用户的回答接着做，做了什么、还要用户做什么，简短告诉用户。"; // i18n-ignore: transcript marker
const CARD_ANSWER_PARTIAL = "当时问了几个问题，上面没列出的用户没有答，需要的话再问（ask_user）。"; // i18n-ignore: transcript marker
const CARD_ANSWER_FOOTER = "（这是 Persona 的通知，不是用户在这里发的消息。）"; // i18n-ignore: transcript marker
const CARD_ANSWER_RETRY = new Set([
  "The previous turn left this card unhandled. Take action in this turn. Check whether the user's choice was already carried out before proceeding, and tell the user the result.",
  "上一个回合没有处理这张卡片。请在本回合处理。先核对用户选定的操作是否已执行，再继续处理并告诉用户结果。", // i18n-ignore: transcript marker
  "前のターンでこのカードが処理されませんでした。このターンで対応してください。ユーザーが選んだ操作が実行済みか確認してから対応し、結果をユーザーに伝えてください。", // i18n-ignore: transcript marker
]);
const CARD_ANSWER_RELAY_ID = /^segment-once:relay-[a-f0-9]{24}(?:-retry)?$/;

function cardAnswerBullets(text: string): string[] {
  if (!text.startsWith("- ")) return [];
  const bullets = text.slice(2).split("\n- ");
  return bullets.every((entry) => !/\n(?! {6})/.test(entry)) ? bullets : [];
}

/** The complete manager-authored receipt can recover owner provenance from old Persona notices. */
function hasHistoricalCardAnswer(input: Item): boolean {
  const raw = input.text ?? "";
  const clientId = input.client_msg_id;
  if (input.from || clientId && !CARD_ANSWER_RELAY_ID.test(clientId)) return false;
  const metadata = sourceMetadataKind(raw);
  if (metadata.found && metadata.kind !== "notice" || clientId && metadata.relayId && clientId !== `segment-once:${metadata.relayId}`) return false;
  const sections = stripLeadingContextBlocks(raw).trim().split("\n\n");
  if (CARD_ANSWER_RETRY.has(sections[0])) sections.shift();
  if (sections.length !== 4) return false;
  const [questions, answers, next, footer] = sections;
  const headerEnd = questions.indexOf("\n");
  if (headerEnd < 0 || !CARD_ANSWER_HEADER.test(questions.slice(0, headerEnd))
      || !cardAnswerBullets(questions.slice(headerEnd + 1)).length || footer !== CARD_ANSWER_FOOTER
      || next !== CARD_ANSWER_NEXT && next !== CARD_ANSWER_NEXT + CARD_ANSWER_PARTIAL
      || !answers.startsWith(CARD_ANSWER_MARKER + "\n")) return false;
  const choices = cardAnswerBullets(answers.slice(CARD_ANSWER_MARKER.length + 1));
  return choices.length > 0 && choices.every((choice) => choice.includes(" → "));
}

function ownerVisibleInput(input: Item, source: MessageSource | undefined): boolean {
  if (!source) return false;
  if (source.owner_subscribed === true || source.owner_quoted === true) return true;
  if (input.role !== "user" || input.kind !== "text") return false;
  if (source.kind === "conversation") return hasOwnerRequestContext(input.text ?? "");
  return source.kind === "notice" && source.title === "Persona" && hasHistoricalCardAnswer(input);
}

/** Owner provenance keeps the entire round inline, including while the assistant is still replying. */
export function ownerVisibleBackgroundRound({ items, source }: BackgroundRound, strict = false): boolean {
  if (source?.owner_subscribed === true || source?.owner_quoted === true) return true;
  if (!strict && !source) return false;
  let first = true;
  for (const it of items) {
    if (it.role !== "user" || it.kind !== "text") continue;
    const inj = strict ? injectedOf(it) : null;
    const src = strict ? (sourceOf(it, inj) ?? (first ? source : undefined)) : source;
    if (ownerVisibleInput(it, src) || strict && isOwnerInjected(inj)) return true;
    if (!strict) return false;
    first = false;
  }
  return false;
}

export function recognizedAutomatedClientId(it: Item, src: MessageSource | undefined): boolean {
  const id = it.client_msg_id;
  if (!id) return true;
  if (!src) return false;
  const a2a = id.startsWith("persona-a2a-");
  if (!a2a && !id.startsWith("segment-once:relay-")) return false;
  if (a2a ? src.kind !== "conversation" : src.kind !== "supervision" && src.kind !== "notice") return false;
  const meta = sourceMetadataKind(it.text ?? "");
  if (!meta.found) return a2a ? it.source?.kind === "conversation" : Boolean(it.source);
  return meta.kind === src.kind && (a2a ? meta.relayId === id : !meta.relayId || id === `segment-once:${meta.relayId}`);
}

function strictCategoryForInput(
  it: Item,
  src: MessageSource | undefined,
  inj: ReturnType<typeof injectedOf>,
  items: readonly Item[],
  results?: ReadonlyMap<string, Item>,
  ambiguous?: ReadonlySet<string>,
): BackgroundFoldCategory | undefined {
  if (it.from || !recognizedAutomatedClientId(it, src) || ownerVisibleInput(it, src) || isOwnerInjected(inj)) return undefined;
  if (inj?.kind === "task_notice") return inj.state === "done" ? "notice" : undefined;
  if (inj?.kind === "extension_event") return inj.state === "info" ? "extension" : undefined;
  if (src?.kind === "supervision" || !src && inj?.state === "supervise") return "supervision";
  if (src?.kind === "conversation") return "conversation";
  if (src?.kind === "patrol") return src.push === "asked" || quietScheduledRun(items, results, true, ambiguous) ? "patrol" : undefined;
  if (src?.kind === "followup") {
    return Boolean(src.title?.trim()) && (src.push === "asked" || quietScheduledRun(items, results, true, ambiguous)) ? "patrol" : undefined;
  }
  if (src?.kind === "scheduled_task") return "scheduled_task";
  return undefined;
}

function strictDetachCategory(round: BackgroundRound): BackgroundFoldCategory | undefined {
  const { items, source, results, ambiguous } = round;
  if (items.some((it) => it.wake === true)) return undefined;
  const userItems = items.filter((it) => it.role === "user" && it.kind !== "tool_result");
  const opening = userItems[0];
  if (!opening) return undefined;
  const openingEntry = opening.id.split("#")[0] ?? "";
  let category: BackgroundFoldCategory | undefined;
  let textCount = 0;
  for (const it of userItems) {
    if (it.kind === "image") {
      if (it === opening || it.from || it.client_msg_id || it.id.split("#")[0] !== openingEntry) return undefined;
      continue;
    }
    if (it.kind !== "text" || isIncompleteTool(it)) return undefined;
    textCount++;
    const inj = injectedOf(it);
    const src = sourceOf(it, inj) ?? (it === opening ? source : undefined);
    const cat = strictCategoryForInput(it, src, inj, items, results, ambiguous);
    if (!cat) return undefined;
    if (!category) category = cat;
  }
  return textCount > 0 ? category : undefined;
}

/** The category this round folds under; undefined (fail-visible) keeps it: an unknown source, an owner signal, an
 *  unmarked legacy reminder, or a notice that is not done. */
export function backgroundFoldCategory(round: BackgroundRound, opts?: { leaderFocused?: boolean; strictDetach?: boolean }): BackgroundFoldCategory | undefined {
  const { items, source, results, ambiguous, active } = round;
  if (!items.length || ownerVisibleBackgroundRound(round, opts?.strictDetach)) return undefined;
  const sig = roundSignal(items, results, active, opts?.strictDetach, ambiguous);
  if (sig === "owner") return undefined;
  if (opts?.strictDetach) return strictDetachCategory(round);
  const input = items.find((it) => it.role === "user" && it.kind === "text"), injected = input ? injectedOf(input) : null;
  let cat: BackgroundFoldCategory | undefined;
  if (source?.kind === "supervision" || !source && injected?.state === "supervise") cat = "supervision";
  else if (source?.kind === "conversation") cat = "conversation";
  else if (source?.kind === "patrol") {
    if (injected?.state !== "limit_continue" && injected?.state !== "limit_fallback" && injected?.state !== "wake") {
      cat = "patrol";
    }
  } else if (source?.kind === "followup") {
    if (injected?.state !== "limit_continue" && injected?.state !== "limit_fallback" && injected?.state !== "wake"
      && (Boolean(source.title?.trim()) || (Boolean(injected) && !opts?.leaderFocused))) {
      cat = "patrol";
    }
  } else if (source?.kind === "scheduled_task") cat = "scheduled_task";
  else if (injected?.kind === "extension_event") cat = injected.state === "info" ? "extension" : undefined;
  else if (injected?.kind === "task_notice") cat = injected.state === "done" ? "notice" : undefined;
  else if (source?.kind === "notice") cat = "notice";
  return cat && sig === "settled" ? "settled_approval" : cat;
}
