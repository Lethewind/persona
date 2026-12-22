interface PromptResult {
  stopReason?: string;
}

interface PromptOptions {
  cancelled: () => boolean;
  signal?: AbortSignal;
  expectedProc?: object;
  onSent?: () => void;
  prepareParams?: (params: object) => object;
  detached?: () => boolean;
  confirmNoActivity?: () => boolean;
}

interface PromptTransport {
  proc: object;
  assertWritable?(): void;
  prompt(sessionId: string, blocks: readonly unknown[], options: PromptOptions): Promise<PromptResult>;
}

type Outcome = { result?: PromptResult; failure?: unknown; semantic?: never } |
  { semantic: true; result?: never; failure?: never };

interface Request {
  controller: AbortController;
  done: Promise<void>;
  sent: boolean;
  detached: boolean;
}

interface SteerOptions {
  cancelled?: () => boolean;
  beforeSend?: () => void;
  onSent: () => void;
  onUnsent?: () => void;
}

export class PromptSession {
  readonly acp: PromptTransport;
  readonly #sessionId: string;
  readonly #child: object;
  #observer?: Request;
  #wake?: () => void;
  #settle?: (observe: boolean) => void;

  constructor(acp: PromptTransport, sessionId: string) {
    this.acp = acp;
    this.#sessionId = sessionId;
    this.#child = acp.proc;
  }

  get open() {
    return !!this.#observer && this.acp.proc === this.#child;
  }

  wake() {
    this.#wake?.();
  }

  settle(observe = true) {
    if (!observe) {
      this.#observer?.controller.abort();
      this.#observer = undefined;
    }
    this.#settle?.(observe);
    this.wake();
  }

  async run(blocks: readonly unknown[], options: {
    cancelled: () => boolean;
    continuing: boolean;
    beforeSend?: () => void;
    onSent?: () => void;
    confirmNoActivity?: () => boolean;
    startSteering?: (send: (blocks: readonly unknown[], options: SteerOptions) => void) => void;
    stopSteering: () => void;
    onLatestReply?: (reply: PromptResult) => void;
    drain: (pending: Promise<unknown>, failure: unknown) => Promise<boolean>;
  }): Promise<Outcome> {
    const pending = new Set<Request>();
    let resolve!: (outcome: Outcome) => void;
    const promise = new Promise<Outcome>(done => { resolve = done; });
    let outcome: Outcome | undefined;
    let latest: Request | undefined;
    let result: PromptResult | undefined;
    const send = (blocks: readonly unknown[], expectedProc: object | undefined, steer?: SteerOptions) => {
      const controller = new AbortController();
      const request: Request = { controller, sent: false, detached: false, done: Promise.resolve() };
      pending.add(request);
      const completed = (reply?: PromptResult, failure?: unknown) => {
        pending.delete(request);
        if (this.#observer === request) {
          this.#observer = undefined;
          this.wake();
        }
        if (request.detached) return;
        if (!request.sent && steer?.onUnsent) {
          steer.onUnsent();
          if (!pending.size) resolve({ result });
          return;
        }
        // A cancel applies to the whole session: whichever sibling answers it first is the turn's outcome, even when
        // the latest prompt has not returned yet.
        if (latest === request || reply?.stopReason === "cancelled") result = reply;
        if (failure || reply?.stopReason === "cancelled" || !pending.size) resolve({ result, failure });
        else if (latest === request && reply) options.onLatestReply?.(reply);
      };
      request.done = this.acp.prompt(this.#sessionId, blocks, {
        cancelled: () => request.detached || options.cancelled() || !!steer?.cancelled?.(),
        expectedProc, signal: controller.signal,
        detached: () => request.detached,
        confirmNoActivity: options.confirmNoActivity,
        prepareParams: steer?.beforeSend && (params => {
          // beforeSend can mark a queued input dispatched. Refuse a write that cannot happen first, so an input that
          // never reached agy stays sendable instead of in doubt (#38490). Nothing awaits between here and the write.
          this.acp.assertWritable?.();
          steer.beforeSend?.();
          return params;
        }),
        onSent: () => { request.sent = true; latest = request; steer?.onSent(); },
      }).then(reply => completed(reply), failure => completed(undefined, failure));
    };
    this.#settle = observe => {
      // Keep one native receipt for the open session. Only this foreground owns the other requests.
      if (observe) this.#observer ??= [...pending].find(request => request.sent);
      for (const request of pending) {
        request.detached = true;
        if (request !== this.#observer) request.controller.abort();
      }
      pending.clear();
      resolve({ semantic: true });
    };
    try {
      send(blocks, options.continuing ? this.#child : undefined, options.onSent ? {
        beforeSend: options.beforeSend, onSent: options.onSent,
      } : undefined);
      options.startSteering?.((blocks, steer) => send(blocks, this.#child, steer));
      outcome = await promise;
      return outcome;
    } finally {
      this.#settle = undefined;
      options.stopSteering();
      // A cancelled turn owes its remaining prompts nothing: they belong to the turn that is over. Abort them at once
      // instead of draining them, which used to hold a Stop for up to 2 s after the reply had already ended.
      const cancelledOutcome = outcome?.result?.stopReason === "cancelled" || options.cancelled();
      if (pending.size && (!outcome || cancelledOutcome ||
          !(await options.drain(Promise.all([...pending].map(request => request.done)), outcome.failure)))) {
        for (const request of pending) request.controller.abort();
      }
    }
  }

  async next<Entry>(head: () => Entry | undefined, options: {
    abandoned: () => boolean;
    ready: () => boolean;
    compatible: (entry: Entry) => boolean;
    timeoutMs: number;
    expired: (entry: Entry) => void;
  }): Promise<Entry | undefined> {
    let waiting: Entry | undefined;
    let deadline = 0;
    while (!options.abandoned()) {
      const entry = head();
      if (options.ready() && (!this.open || entry && options.compatible(entry))) return entry;
      if (entry !== waiting) {
        waiting = entry;
        deadline = entry ? performance.now() + options.timeoutMs : 0;
      }
      if (entry && deadline && performance.now() >= deadline) {
        options.expired(entry);
        deadline = 0;
        continue;
      }
      await new Promise<void>(resolve => {
        const timer = deadline ? setTimeout(() => this.wake(), Math.max(0, deadline - performance.now())) : undefined;
        this.#wake = () => {
          clearTimeout(timer);
          this.#wake = undefined;
          resolve();
        };
      });
    }
    return undefined;
  }
}
import { setTimeout as delay } from "node:timers/promises";
import { contextWrapped, findContextBlocks, findLeadingContextBlocks, hasContextKind } from "../../runtime-sdk/lib/compat.js";
import { inspectImage } from "./media-guard.js";
import { cleanUserText, completedReply, isCompactCommand } from "./map.js";
import { explicitInput, lastRelevantStep } from "./turn-lifecycle.js";
import type { TurnStep } from "./turn-lifecycle.js";

export const EMPTY_RESPONSE = "No response returned. Please try again.";

interface PromptSource { text?: string; context?: string }
interface ImageInput { mime: string; data: string }
interface PromptImage { type: "image"; mimeType: string; data: string }
type PromptBlock = PromptImage | { type: "text"; text: string } |
  { type: "resource"; resource: { uri: string; mimeType: string; text: string } };

// Only durable user-request and provenance records stay in persona-context:///typed.txt, which agy
// copies into USER_REQUEST and future checkpoints. Ephemeral per-turn or one-shot context blocks
// (compaction-recovery, skill-instructions, file-instructions, pinned-shared-skills, transient
// context/connector envelopes, live snapshots) travel in file:///.persona-snapshot so agy delivers
// them to the current turn in ADDITIONAL_METADATA without replaying them into every CHECKPOINT.
const DURABLE_REQUEST_CONTEXT_KINDS = [
  "forward",
  "quote",
  "quoted-message",
  "message-source",
  "owner-request",
  "side-conversation",
  "engine-switch",
  "meeting-speech",
  "selection",
  "file",
  "skill",
  "workspace",
] as const;

export function buildPromptBlocks({ context, text }: PromptSource, images: readonly ImageInput[]): PromptBlock[] {
  const blocks: PromptBlock[] = [];
  if (typeof context === "string" && context.trim()) {
    const resource = (uri: string, text: string) => blocks.push({ type: "resource", resource: { uri, mimeType: "text/plain", text } });
    // Keep only durable request/provenance records in USER_REQUEST; keep ephemeral typed context
    // alongside the live snapshot in the virtual whole-file buffer.
    const remaining: string[] = [];
    let snapshot = context.trim(), start = 0;
    for (const block of findLeadingContextBlocks(snapshot).blocks) {
      if (!block.attrs.trim() || block.name !== block.closeName ||
          !hasContextKind(block.attrs, DURABLE_REQUEST_CONTEXT_KINDS, true)) continue;
      resource("persona-context:///typed.txt", snapshot.slice(block.start, block.end));
      const gap = snapshot.slice(start, block.start).trim();
      if (gap) remaining.push(gap);
      start = block.end;
    }
    const tail = snapshot.slice(start).trim();
    if (tail) remaining.push(tail);
    snapshot = remaining.join("\n\n");
    // agy copies non-file resources into USER_REQUEST and then into every checkpoint.
    // A whole-file URI puts the supplied editor buffer in ADDITIONAL_METADATA. No file is written.
    if (snapshot) {
      const wrapped = contextWrapped(snapshot) || findLeadingContextBlocks(snapshot).end === snapshot.length;
      resource("file:///.persona-snapshot", wrapped ? snapshot : `<persona-context>\n${snapshot}\n</persona-context>`);
    }
  }
  if (text) {
    if (typeof text === "string" && !text.trimStart().startsWith("/")) {
      // Real agy concatenates [text, resource] without a separator; ensure a newline boundary before any
      // trailing persona-context:// resource so its exported label stays on its own line. Whole-file
      // snapshots (file:///.persona-snapshot) export as virtual editor mentions and need no newline.
      const hasContextResource = blocks.some(
        block => block.type === "resource" && block.resource.uri.startsWith("persona-context://"),
      );
      blocks.unshift({ type: "text", text: hasContextResource && !text.endsWith("\n") ? `${text}\n` : text });
    } else {
      blocks.push({ type: "text", text });
    }
  }
  let refused = 0;
  for (const image of images) {
    if (inspectImage(Buffer.from(image.data, "base64")).ok) {
      blocks.push({ type: "image", mimeType: image.mime, data: image.data });
    } else {
      refused++;
    }
  }
  if (refused) blocks.push({ type: "text", text: `[${refused} attached picture${refused > 1 ? "s were" : " was"} incomplete or damaged and not sent; tell the user and go on without it]` });
  return blocks;
}

export function exportedWork(step: TurnStep) {
  return step.type === "GENERIC" || step.type === "CHECKPOINT" || step.tool_calls?.length ||
    step.type === "PLANNER_RESPONSE" && typeof step.content === "string" && step.content.trim();
}

interface RetryTurn {
  userText: string;
  streamingText: string;
  toolActivity?: boolean;
  exportedBaseMax: number;
  inputCount: number;
  priorPending: readonly TurnStep[];
  liveSteps: readonly TurnStep[];
  startedIso: string;
  activeThoughtStep: TurnStep | null;
  pendingThought: string;
  retry?: AbortController;
}

interface RetryMarker {
  base: number;
  inputCount: number;
  text: string;
  startedAt: number;
  retriedAt: number;
  endedAt: number;
}

interface PromptError extends Error {
  code?: string;
  noPromptReplay?: boolean;
  signInReplaced?: boolean;
}

export function promptWork(turn: Pick<RetryTurn, "streamingText" | "toolActivity">, steps: readonly TurnStep[]) {
  return !!(turn.streamingText.trim() || turn.toolActivity || steps.some(exportedWork));
}

export function atOrAfter(at: number, bound: number) {
  return at >= (at % 1_000 === 0 ? Math.floor(bound / 1_000) * 1_000 : bound);
}

// The hub can append a recovery record after compaction. Saved queue and retry text never carry it.
// Match strictly balanced context blocks (quote-aware, nested name-checked) and require a standalone
// ASCII-folded kind="compaction-recovery" attribute so quotes with embedded ">" / data-kind / U+212A
// or mismatched inner tags never lose user prose.
const COMPACTION_RECOVERY_KINDS = ["compaction-recovery"] as const;

function stripCompactionRecovery(text: string): string {
  const blocks = findContextBlocks(text, true);
  if (!blocks.length) return text;
  let out = "", prev = 0, changed = false;
  for (const b of blocks) {
    if (b.name !== b.closeName || !hasContextKind(b.attrs, COMPACTION_RECOVERY_KINDS, true)) continue;
    changed = true;
    out += text.slice(prev, b.start);
    prev = b.end;
  }
  return changed ? out + text.slice(prev) : text;
}

export function comparableInput(text: string) {
  return text.replace(/^\/plan(?:\s+|$)/, "").replace(/<attached_images>[\s\S]*?<\/attached_images>/g, "").trim();
}

export function comparablePromptText(text: unknown) {
  return comparableInput(stripCompactionRecovery(cleanUserText(text)));
}

// Keep only the evidence needed after the prompt returns. A pending export must
// not retain the live turn, its tools or the previous transcript.
export function capturePendingInput(turn: RetryTurn & { exportBaseInputs: number; exportBranch: string }, prior: {
  expiresAt: number;
  replyText: string;
}) {
  if (!turn.priorPending.length || turn.inputCount <= turn.exportBaseInputs + 1) return;
  const text = comparablePromptText(turn.userText);
  const startedAt = Date.parse(turn.startedIso);
  const inputs = turn.priorPending.filter(explicitInput);
  const priorReplies = new Set(turn.priorPending.filter(completedReply).map(step => step.content.trim()));
  priorReplies.add(prior.replyText.trim());
  return {
    expectedOrdinal: turn.inputCount,
    branch: turn.exportBranch,
    exportBaseInputs: turn.exportBaseInputs,
    exportedBaseMax: turn.exportedBaseMax,
    repeated: inputs.some(step => comparablePromptText(step.content) === text),
    priorLastInputMs: Date.parse(inputs.at(-1)?.created_at ?? ""),
    priorExpiresAt: prior.expiresAt,
    priorReplies,
    matches(step: TurnStep, ms: number) {
      return (Number.isFinite(ms) ? atOrAfter(ms, startedAt) : !!text) && comparablePromptText(step.content) === text;
    },
  };
}

function emptyPrompt(turn: RetryTurn, result: PromptResult | undefined, steps: readonly TurnStep[]) {
  return !isCompactCommand(turn.userText) && result?.stopReason === "end_turn" &&
    turn.liveSteps[0]?.type === "USER_INPUT" && !promptWork(turn, steps) && !steps.some(step =>
      step.type === "ERROR_MESSAGE" ||
      ["ERROR", "CANCELLED", "CANCELED"].includes((step.status ?? "").replace(/^CORTEX_STEP_STATUS_/, "")));
}

export function createPromptRetries(options: {
  exported: (id: string, turn: RetryTurn) => readonly TurnStep[];
  signInRequired: RegExp;
  delayMs: number;
  onRetries?: (id: string, markers: readonly RetryMarker[]) => void;
}) {
  const promptRetries = new Map<string, RetryMarker[]>();

  function transient401(error: unknown) {
    if (!error) return false;
    const fields = error as { message?: string; error?: string; code?: string; turn_error?: string; content?: string; data?: unknown };
    const text = typeof error === "string" ? error : `${fields.message ?? fields.error ?? ""} ${fields.code ?? ""} ${fields.turn_error ?? ""} ${fields.content ?? ""} ${JSON.stringify(fields.data ?? "")}`;
    return /\b401\b/.test(text) && /\bUNAUTHENTICATED\b/i.test(text) &&
      /missing (?:the )?(?:required )?(?:authentication |auth )?credentials?\b/i.test(text) && !options.signInRequired.test(text);
  }

  function withoutRetriedInputs(id: string, steps: TurnStep[]) {
    const retries = promptRetries.get(id);
    if (!retries) return steps;
    const hidden = new Set<TurnStep>();
    for (const retry of retries) {
      let inputs = 0;
      let first = false;
      for (const step of steps) {
        if (hidden.has(step)) continue;
        const input = explicitInput(step);
        if (input) inputs++;
        if (step.step_index! <= retry.base || inputs < retry.inputCount) continue;
        const at = Date.parse(step.created_at!);
        if (!Number.isNaN(at) && (!atOrAfter(at, retry.startedAt) || at > retry.endedAt)) break;
        if (input) {
          if (comparablePromptText(step.content) !== retry.text) break;
          if (first) {
            if (atOrAfter(at, retry.retriedAt)) hidden.add(step);
            break;
          }
          first = true;
        } else {
          if (exportedWork(step)) break;
          if (step.type === "ERROR_MESSAGE" && at <= retry.retriedAt && transient401(step)) hidden.add(step);
        }
      }
    }
    return hidden.size ? steps.filter(step => !hidden.has(step)) : steps;
  }

  function promptSteps(id: string, turn: RetryTurn) {
    let inputs = 0;
    return options.exported(id, turn).filter(step => {
      if (explicitInput(step)) inputs++;
      return step.step_index! > turn.exportedBaseMax &&
        (turn.priorPending.length ? inputs === turn.inputCount : inputs <= turn.inputCount);
    });
  }

  async function retryPrompt(id: string, turn: RetryTurn, optionsForTurn: Outcome & {
    cancelled: () => boolean;
    closeError: () => PromptError | undefined;
    send: () => Promise<Outcome>;
    allowAuthRetry: boolean;
  }): Promise<Outcome | undefined> {
    const { result, failure, cancelled, closeError, send, allowAuthRetry } = optionsForTurn;
    if ((failure as PromptError | undefined)?.noPromptReplay || cancelled() || result?.stopReason === "cancelled" ||
        promptWork(turn, []) || failure && (!allowAuthRetry || !transient401(failure))) return;
    const steps = promptSteps(id, turn);
    const last = lastRelevantStep(steps);
    const authRetry = allowAuthRetry && (failure || last?.type === "ERROR_MESSAGE" &&
      atOrAfter(Date.parse(last.created_at!), Date.parse(turn.startedIso)) && transient401(last));
    if (promptWork(turn, steps) || !authRetry && !emptyPrompt(turn, result, steps)) return;
    const before = closeError();
    if (before?.signInReplaced) return { failure: before };
    const retry = turn.retry = new AbortController();
    try {
      await delay(options.delayMs, undefined, { signal: retry.signal });
    } catch (error) {
      if (!retry.signal.aborted) throw error;
    } finally {
      turn.retry = undefined;
    }
    if (retry.signal.reason?.signInReplaced) return { failure: retry.signal.reason };
    const after = closeError();
    if (after?.signInReplaced) return { failure: after };
    if (cancelled()) return;
    const settled = promptSteps(id, turn);
    if (authRetry ? promptWork(turn, settled) : !emptyPrompt(turn, result, settled)) return;
    const marker = { base: turn.exportedBaseMax, inputCount: turn.inputCount, text: comparablePromptText(turn.userText),
      startedAt: Date.parse(turn.startedIso), retriedAt: Date.now(), endedAt: Infinity };
    const markers = [...promptRetries.get(id) ?? [], marker];
    promptRetries.set(id, markers);
    options.onRetries?.(id, markers);
    turn.streamingText = turn.pendingThought = "";
    turn.activeThoughtStep = null;
    try {
      const outcome = await send();
      return outcome.result && emptyPrompt(turn, outcome.result, promptSteps(id, turn))
        ? { failure: Object.assign(new Error(EMPTY_RESPONSE), { emptyResponse: true }) }
        : outcome;
    } finally {
      marker.endedAt = Date.now();
      options.onRetries?.(id, promptRetries.get(id) ?? []);
    }
  }

  return { promptRetries, withoutRetriedInputs, retryPrompt };
}
