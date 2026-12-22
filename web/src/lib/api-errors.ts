// A model API error in a chat (iOS APIErrorInfo): read from the text Claude Code writes when it gives up
// ("API Error: 502 …", an answer) or from the hub's notice ("API error: Overloaded (gave up after 10 retries)", in Chinese). What a person
// needs first is in front: why, in words, the status code, and whether it is likely to pass by itself.

import { t } from "../i18n";

export interface APIErrorInfo {
  status?: number;
  /** One line, in words. */
  reason: string;
  /** Likely to pass if tried again later (5xx, rate limits, timeouts); false when someone has to act (login, a bad
   *  request); undefined when the text does not say. */
  transient?: boolean;
  requestId?: string;
  session?: string;
  /** What to fix, when the words say (not_logged_in / auth_failed / model_route / tool_search_unsupported): the hub's
   *  turn_error_code for the same turn wins over it. */
  code?: string;
  raw: string;
}

/** Two errors are "the same" for folding when these match. */
export function errorSignature(e: APIErrorInfo): string {
  return `${e.status ?? 0}|${e.reason}`;
}

/** The starts of Claude Code's answer when the model call itself failed, besides "API Error:" (the hub's
 *  APIErrorMarkers): the turn did not run. */
const MODEL_MARKERS = ["There's an issue with the selected model", "Failed to authenticate", "OAuth token has expired", "Invalid API key", "Not logged in ·", "Request too large"];

/** What a gateway that can't take Claude Code's on-demand tool loading names in its 400 (the hub's
 *  tool_search_unsupported, read here too for an older hub). */
const TOOL_SEARCH = ["toolsearch", "tool_search", "tool search", "defer_loading", "tool_reference"];
const STATUS_400 = /^\s*400\b/;

/** Model API failures caused by accumulated pictures in a conversation exceeding API size/count/dimension limits (#13045). */
const IMAGE_LIMIT_MARKERS = ["request too large", "request_too_large", "could not be processed and was removed", "many-image requests"];

export const IMAGE_LIMIT_CODE = "images_too_large";

/** Antigravity inline media budget failures (mediaresolve: request inline media budget exceeded) caused by
 *  accumulated media files (video, audio, PDF, or images) in a conversation exceeding the 24 MiB inline payload limit. */
export const MEDIA_BUDGET_CODE = "media_budget_exceeded";

// Only the runtime knows that multiple attempts failed without a reply.
export const CONTEXT_STALLED_CODE = "context_stalled";

export const RUNTIME_STEP_DESYNC_CODE = "runtime_step_desync";

const RUNTIME_STEP_DESYNC_RE =
  /^agent executor error: expected (?:pending )?tool step at index \d+, got (?:status cortex_step_status_[a-z_]+|cortex_step_type_[a-z_]+)(?:\s+\(not run: [\w.:-]{1,80}(?:,\s*[\w.:-]{1,80}){0,7}\))?$/i;

/** Whether the failed turn's text describes an agent runtime step desync (e.g. cancelled tool batch). */
export function runtimeStepDesyncError(text?: string | null): boolean {
  return RUNTIME_STEP_DESYNC_RE.test((text ?? "").trim());
}

const INLINE_MEDIA_BUDGET_RE =
  /mediaresolve[^.\n]{0,120}(?:inline media budget exceeded|media exceeds limit)|request inline media budget exceeded|inline media budget exceeded/i;

const BARE_INLINE_MEDIA_BUDGET_PREFIX_RE =
  /^(?:resolving message\[\d+\]\s*media:\s*|mediaresolve:\s*|pre-invocation hook:\s*context summarization:\s*)/i;

/** Whether the failed turn's text or error code describes an inline media budget exhaustion error. */
export function inlineMediaBudgetError(text?: string | null): boolean {
  const s = (text ?? "").toLowerCase().trim();
  if (!s) return false;
  return s.includes(MEDIA_BUDGET_CODE) || INLINE_MEDIA_BUDGET_RE.test(s);
}

/** Whether the failed turn's text describes an image-limit failure (#13045). */
export function imageLimitError(text?: string): boolean {
  const s = (text ?? "").toLowerCase();
  return IMAGE_LIMIT_MARKERS.some((m) => s.includes(m));
}

/** Model API failures caused by the conversation growing past the model's context window (#24951): the hub's
 *  `context_too_long` code or the gateway's own wording, including older hubs that only forward the raw gateway text.
 *  The text classifier is a line-by-line port of the hub's `assistantwire.ContextTooLongErrorText`
 *  (server/internal/assistantwire/turn_failure.go): the same phrase alternatives and bounded numeric
 *  span, with the output-token veto applied only to the numeric branch over the whole text. The bounded character
 *  classes (no unbounded spans crossing clauses) keep the patterns linear and make the web decision agree with the
 *  server on mixed input/output text. The web function additionally recognizes the wire code literal itself, because
 *  `fixCode` normalizes error text that carries the code; the session `turn_error_code` is classified separately by
 *  `compactResendKind`. */
export const CONTEXT_TOO_LONG_CODE = "context_too_long";

const CONTEXT_TOO_LONG_PHRASE_RE =
  /(?:prompt|input|request|message) is too long|context_length_exceeded|maximum (?:context|prompt) length|context.{0,20}(?:length|window).{0,40}(?:exceed|too)|(?:prompt|input|request|message).{0,20}exceeds?.{0,40}context.{0,20}(?:length|window)/;

const CONTEXT_LENGTH_EXCEEDS_MAX_RE =
  /(?:prompt|input|request|message)[^a-z0-9\n]{0,30}?length[^0-9\n]{0,20}?\d[\d,]*[^a-z\n]{0,30}?exceeds?[^a-z\n]{0,30}?max(?:imum)?[^a-z\n]{0,12}?(?:length|tokens?)[^0-9\n]{0,12}?\d[\d,]*/;

/** Output-budget wording (max_tokens / maximum output / output length / completion tokens) vetoes the numeric
 *  input-context branch, mirroring the server's whole-text veto. The phrase branch is not vetoed by the broad
 *  marker, as in the Go code. */
const OUTPUT_TOKEN_LIMIT_RE = /max_tokens|max-completion-tokens|maximum output|max output|output token|output length|completion token/;

/** Narrow, parameter-first output-budget refusal priority, a line-by-line port of the server's
 *  `outputBudgetParamRe` (assistantwire/turn_failure.go and the ai package's contextOutputBudgetParamWords): the
 *  max_tokens / max_completion_tokens parameter is explicitly rejected as too large/illegal or over its ceiling,
 *  even when the same text also says "maximum context length" (the vLLM samples). The bounded clause gap keeps the
 *  input-ceiling shape "input length N exceeds max tokens M" (spaced ceiling noun, not the parameter name) and an
 *  incidental max_tokens mention in another clause classified as an input overflow. */
const OUTPUT_BUDGET_PARAM_RE =
  /(?:max[-_]?completion[-_]?tokens?|max[-_]?tokens?)[^.\n]{0,160}?(?:too\s+(?:large|big|high|long)|invalid|illegal|not\s+valid|out\s+of\s+range|must\s+be\s+(?:<=?|at\s+most|no\s+more\s+than)|exceeds?\s+(?:the\s+)?(?:maximum|max|allowed|permitted|limit|ceiling|supported)|greater\s+than\s+(?:the\s+)?(?:maximum|max|allowed|permitted|limit|ceiling|supported)|above\s+(?:the\s+)?(?:model'?s\s+)?(?:maximum|max|allowed|permitted|limit|ceiling|supported)|is\s+(?:too\s+)?(?:large|big|high|long|invalid|illegal))/i;

/** Output-budget-only accounting shape "(16 in the messages, 8192 in the completion)" where the completion share
 *  alone crosses the context ceiling and the input share is explicitly small (the second vLLM sample). */
const OUTPUT_COMPLETION_SPLIT_RE =
  /\(\s*\d[\d,]*\s+in\s+the\s+(?:messages?|input)[^()]{0,80}?\d[\d,]*\s+in\s+the\s+completion\s*\)/i;

/** The context ceiling named by a vLLM-style "This model's maximum context length is 4096 tokens." sentence. */
const CONTEXT_MAX_LENGTH_CEILING_RE =
  /maximum\s+context\s+length\s+(?:is|of)\s+([0-9][0-9,]*)\s+tokens?/i;

/** The captured (input/messages share, completion share) counts of the split accounting shape. */
const OUTPUT_COMPLETION_SPLIT_COUNTS_RE =
  /\(\s*([0-9][0-9,]*)\s+in\s+the\s+(?:messages?|input)[^()]{0,80}?([0-9][0-9,]*)\s+in\s+the\s+completion\s*\)/i;

function parseCount(raw: string): number | null {
  const n = Number(raw.replace(/,/g, ""));
  return Number.isSafeInteger(n) && n >= 0 ? n : null;
}

/** Whether the split accounting's input share is itself larger than the same sentence's context ceiling
 *  (vLLM's max=4096 with "(8192 in the messages, 16 in the completion)"): the input already overflows the
 *  window, so the split is not an output-budget exclusion and the text is a real context_too_long. When the
 *  input share fits the ceiling the split veto stands. False when either number is absent/unparseable, keeping
 *  the established veto for a bare split shape (three-end parity with ai and assistantwire). */
function splitInputExceedsCeiling(text: string): boolean {
  const ceiling = CONTEXT_MAX_LENGTH_CEILING_RE.exec(text);
  const split = OUTPUT_COMPLETION_SPLIT_COUNTS_RE.exec(text);
  if (!ceiling || !split) return false;
  const max = parseCount(ceiling[1]);
  const messages = parseCount(split[1]);
  return max !== null && messages !== null && messages > max;
}

/** Whether the text's explicit refusal is the output budget rather than an input context overflow. Runs before
 *  the phrase branch so the three classifiers (ai, assistantwire, web) agree on the vLLM mixed sentences. The
 *  split shape is vetoed only while its broken-out input share fits the named context ceiling. */
export function outputBudgetRejection(text?: string | null): boolean {
  const s = (text ?? "").toLowerCase();
  if (OUTPUT_BUDGET_PARAM_RE.test(s)) return true;
  if (!OUTPUT_COMPLETION_SPLIT_RE.test(s)) return false;
  return !splitInputExceedsCeiling(s);
}

/** Canonical whole-line context-overflow markers Claude Code writes as a failed turn's own text: the bare
 *  "Prompt is too long" line (case-insensitive, surrounding whitespace allowed, one optional trailing period)
 *  and the same line with the "· automatic compaction failed" suffix, either bare or followed by a concrete
 *  reason after ":" / " - " / " (". Anchored to the whole trimmed line so a normal answer that merely discusses
 *  the phrase ("Prompt is too long means your request exceeds the model window.") stays ordinary prose and does
 *  not become an error card. */
const BARE_CONTEXT_TOO_LONG_LINE_RE =
  /^prompt is too long(?:\s*·\s*automatic compaction failed(?:(?::\s*| - |\s*\()\S[^\r\n]*)?)?\.?$/i;

/** Whether text is exactly the canonical bare context-overflow line (with its compaction-failed suffix). */
export function isBareContextTooLongLine(text?: string | null): boolean {
  return BARE_CONTEXT_TOO_LONG_LINE_RE.test((text ?? "").trim());
}

/** Whether the failed turn's text or a turn error code describes a context-too-long failure (#24951). */
export function contextTooLongError(text?: string | null): boolean {
  const s = (text ?? "").toLowerCase().trim();
  if (!s) return false;
  if (s.includes(CONTEXT_TOO_LONG_CODE)) return true;
  // An explicit output-parameter/output-budget refusal wins over the phrase branch, matching the Go classifiers.
  if (outputBudgetRejection(s)) return false;
  if (CONTEXT_TOO_LONG_PHRASE_RE.test(s)) return true;
  return CONTEXT_LENGTH_EXCEEDS_MAX_RE.test(s) && !OUTPUT_TOKEN_LIMIT_RE.test(s);
}

/** The recovery kind named by the chat line's parsed code or the session's `turn_error_code`, if either names one:
 *  repeated timeouts, inline media budget exceeded, context too long (#24951), or image limits (#13045). */
export function compactResendKind(
  lineCode?: string | null,
  sessionCode?: string | null,
): typeof CONTEXT_STALLED_CODE | typeof MEDIA_BUDGET_CODE | typeof IMAGE_LIMIT_CODE | typeof CONTEXT_TOO_LONG_CODE | null {
  if (sessionCode === CONTEXT_STALLED_CODE || lineCode === CONTEXT_STALLED_CODE) return CONTEXT_STALLED_CODE;
  if (lineCode === MEDIA_BUDGET_CODE || sessionCode === MEDIA_BUDGET_CODE) return MEDIA_BUDGET_CODE;
  if (lineCode === CONTEXT_TOO_LONG_CODE || sessionCode === CONTEXT_TOO_LONG_CODE) return CONTEXT_TOO_LONG_CODE;
  if (lineCode === IMAGE_LIMIT_CODE || sessionCode === IMAGE_LIMIT_CODE) return IMAGE_LIMIT_CODE;
  return null;
}

/** Antigravity's quota refusal at the start of an error's text, as the hub reads it (assistantwire.AgyQuotaText): a
 *  usage limit, not a failed request. Its "Resets in 91h5m36s" counts from when it was said. */
const AGY_QUOTA_RE = /^(?:⚠\uFE0F?[ \t]*)?(?:RESOURCE_EXHAUSTED(?: \(code 429\))?:[ \t]*)?(?:individual|third-party) quota reached\b/i;
const RESETS_IN_RE = /\bresets in (?=\d)(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?(?![\w])/i;

/** An Antigravity quota refusal (#26984): the text is one, after an "API Error:" prefix or none, and how long after it
 *  was said the quota resets, when the text says. Undefined for any other text. */
export function agyQuotaLimit(text?: string): { resetsInMs?: number } | undefined {
  let body = (text ?? "").trim();
  if (body.startsWith("API Error:")) body = body.slice("API Error:".length).trim();
  if (!AGY_QUOTA_RE.test(body)) return undefined;
  const m = RESETS_IN_RE.exec(body);
  if (!m || !(m[1] || m[2] || m[3])) return {};
  const [h, min, sec] = [m[1], m[2], m[3]].map((v) => Number(v ?? 0));
  return { resetsInMs: ((h * 60 + min) * 60 + sec) * 1000 };
}

function fixCode(s: string): string | undefined {
  if (s.includes("safeguards flagged this message") || s.includes("[frontier_llm]")) return "safeguards";
  if ((STATUS_400.test(s) || s.includes("not representable")) && TOOL_SEARCH.some((m) => s.includes(m))) return "tool_search_unsupported";
  if (inlineMediaBudgetError(s)) return MEDIA_BUDGET_CODE;
  if (imageLimitError(s)) return IMAGE_LIMIT_CODE;
  if (contextTooLongError(s)) return CONTEXT_TOO_LONG_CODE;
  if (runtimeStepDesyncError(s)) return RUNTIME_STEP_DESYNC_CODE;
  if (s.trimStart().startsWith("not logged in")) return "not_logged_in";
  if (s.includes("issue with the selected model")) return "model_route";
  if (s.includes("invalid api key") || s.includes("failed to authenticate") || s.includes("oauth token has expired")) return "auth_failed";
  return undefined;
}

const STATUS_RE = /^\s*(\d{3})\b/;
// A bare "Request" followed by ordinary prose is not an ID label. Keep explicit labels and the
// legacy "Req <id>" / "Request <numeric or digit-bearing id>" forms.
const REQUEST_RE = /\b(?:req(?:[ _-]?id)?[:=\s"]+|request[ _-]?id[:=\s"]+|request["\s]*[:=][\s"]*|request\s+(?=[A-Za-z0-9_-]*\d))([A-Za-z0-9_-]{8,})/i;
const SESSION_RE = /\bsession(?:[ _-]?id)?[:=\s"]+([A-Za-z0-9_:-]{6,})/i;

/** Permanent conversation failures take precedence over generic upstream statuses and retry hints. */
export function unrecoverableError(text?: string): boolean {
  const s = (text ?? "").toLowerCase();
  return s.includes("compacted natively") && s.includes("compaction is sealed") && s.includes("to that account");
}

export function parseAPIError(text?: string): APIErrorInfo | null {
  const t = (text ?? "").trim();
  let body: string;
  if (t.startsWith("API Error:")) body = t.slice("API Error:".length);
  // i18n-ignore: the hub's notice for a model API error starts with these words
  else if (t.startsWith("API 错误：")) body = t.slice("API 错误：".length);
  // what Claude Code answers when it could not call the model at all (the hub's APIErrorMarkers, assistantwire/handler.go)
  else if (MODEL_MARKERS.some((m) => t.startsWith(m))) body = t;
  // Claude Code's own one-line context-overflow marker, bare or with the automatic-compaction-failed suffix, as a
  // historical answer/notice from an older hub that forwards no "API Error:" prefix (#24951). The anchored
  // whole-line matcher keeps ordinary sentences discussing the phrase out of the error card.
  else if (isBareContextTooLongLine(t)) body = t;
  else if (inlineMediaBudgetError(t) && BARE_INLINE_MEDIA_BUDGET_PREFIX_RE.test(t)) body = t;
  else if (unrecoverableError(t) && t.toLowerCase().startsWith("this conversation was compacted natively by ")) body = t;
  else return null;
  const m = STATUS_RE.exec(body);
  const status = m ? Number(m[1]) : undefined;
  const [reason, transient] = explain(body.toLowerCase(), status);
  return {
    status,
    reason,
    transient,
    requestId: REQUEST_RE.exec(body)?.[1],
    session: SESSION_RE.exec(body)?.[1],
    code: fixCode(body.toLowerCase()),
    raw: t,
  };
}

/** A request or model stream cut off part-way, with no status: agy's "stream reading error: unexpected EOF" and
 *  "request failed: Post …: EOF" (#30411), a reset or broken connection. */
const DROPPED_RE = /\beof\b|connection reset|broken pipe/i;

/** A retry banner carries the same error without Claude's final-answer prefix. Normalize only that new input shape;
 * keep the observed text as the detail and leave final-answer parsing unchanged. A connection that dropped part-way
 * says so in everyday words rather than as a failed request. */
export function parseRetryAPIError(text?: string): APIErrorInfo | null {
  const raw = (text ?? "").trim();
  if (!raw) return null;
  const normalized = raw.startsWith("API Error:") ? raw : raw === "API Error" ? "API Error:" : `API Error: ${raw}`;
  const info = parseAPIError(normalized);
  if (!info) return null;
  const dropped = info.status === undefined && info.code === undefined && DROPPED_RE.test(raw) && !/time(?:d )?out/i.test(raw);
  return dropped ? { ...info, reason: t("lib-api-errors.connection_dropped"), transient: true, raw } : { ...info, raw };
}

function explain(s: string, status?: number): [string, boolean | undefined] {
  if (unrecoverableError(s)) return [t("lib-api-errors.conversation_invalid"), false];
  if (agyQuotaLimit(s)) return [t("lib-usage-limit.short"), false];
  if (fixCode(s) === "safeguards") return [t("lib-api-errors.safeguards"), false];
  if (inlineMediaBudgetError(s)) return [t("lib-api-errors.media_budget_exceeded"), false];
  if (imageLimitError(s)) return [t("lib-api-errors.images_too_large"), false];
  if (contextTooLongError(s)) return [t("lib-api-errors.context_too_long"), false];
  if (runtimeStepDesyncError(s)) return [t("lib-api-errors.runtime_step_desync"), true];
  if (s.trimStart().startsWith("not logged in")) return [t("lib-api-errors.not_logged_in"), false];
  if (s.includes("invalid api key")) return [t("lib-api-errors.bad_key"), false];
  if (s.includes("issue with the selected model")) return [t("lib-api-errors.bad_model"), false];
  if (s.includes("no available gpu")) return [t("lib-api-errors.no_gpu"), true];
  if (s.includes("overloaded") || status === 529) return [t("lib-api-errors.overloaded"), true];
  if (status === 401 || status === 403 || s.includes("authentication") || s.includes("/login") || s.includes("login expire")) {
    return [t("lib-api-errors.login_expired"), false];
  }
  if (status === 429 || s.includes("rate limit") || s.includes("rate_limit")) return [t("lib-api-errors.rate_limited"), true];
  if (s.includes("timed out") || s.includes("timeout")) return [t("lib-api-errors.timeout"), true];
  if (s.includes("connection")) return [t("lib-api-errors.no_connection"), true];
  if (status === 400) return [t("lib-api-errors.bad_request"), false];
  if (status !== undefined && status >= 500 && status < 600) return [t("lib-api-errors.unavailable"), true];
  const temporary = s.includes("temporary") || s.includes("try again");
  return [t("lib-api-errors.failed"), temporary ? true : undefined];
}

/** Whether the card's "Retry" can help: a login or a bad request is not fixed by trying again. */
export function retryable(e: APIErrorInfo): boolean {
  return e.transient !== false;
}

// i18n-ignore: what a person types to ask for a retry, in any language
const RETRIES = new Set(["继续", "重试", "再试一次", "continue", "retry", "go on"]);

/** A message that only asks to try again ("Continue"): between two of the same error it folds into the card. */
export function isRetryText(text: string): boolean {
  return RETRIES.has(text.trim().toLowerCase());
}
