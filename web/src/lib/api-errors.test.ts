// @vitest-environment jsdom
// Unit tests for #24951: context_too_long recognition mirroring images_too_large (#13045). The hub sends the wire
// code `context_too_long`; older hubs may only forward the gateway's raw text, so the matcher covers both the code and
// the established gateway wordings while leaving output-token and unrelated 400 text alone.
import { afterEach, describe, expect, it } from "vitest";
import {
  CONTEXT_TOO_LONG_CODE,
  MEDIA_BUDGET_CODE,
  RUNTIME_STEP_DESYNC_CODE,
  compactResendKind,
  contextTooLongError,
  inlineMediaBudgetError,
  isBareContextTooLongLine,
  outputBudgetRejection,
  agyQuotaLimit,
  parseAPIError,
  parseRetryAPIError,
  retryable,
  runtimeStepDesyncError,
} from "./api-errors";
import { initI18n, t } from "../i18n";

// The exact numeric gateway string from the #24951 report.
const NUMERIC_GATEWAY = "prompt length 1202961 exceeds max length 1040384";

// Parity table for the web port of the hub's assistantwire.ContextTooLongErrorText classifier, plus the
// web-only recognition of the `context_too_long` wire code literal. Every row was cross-checked against the Go
// regexes in server/internal/assistantwire/turn_failure.go.
const POSITIVE_TEXTS = [
  // Claude Code's own line, every casing and with its compaction suffix / API prefix.
  "prompt is too long",
  "Prompt is too long",
  "PROMPT IS TOO LONG",
  "Prompt is too long · automatic compaction failed: no assistant message in summarization response",
  "API Error: 400 Prompt is too long",
  "input is too long",
  "Request is too long for this gateway",
  "message is too long",
  // The observed numeric fixture and its generalized siblings.
  NUMERIC_GATEWAY,
  `API Error: 400 ${NUMERIC_GATEWAY}`,
  "input length 500000 exceeds max tokens 200000",
  "input length 900001 exceeds maximum length 800000",
  "request length 1200000 exceeds max tokens 1040384",
  "message length 500000 exceeds maximum tokens 200000",
  "prompt  length  1202961  exceeds  max  length  1040384",
  "prompt length 100 exceeds max length 50",
  // Punctuation/colon with thousands separators, underscore field names with '=', comparator form.
  "request length: 12,029,610 exceeds maximum length: 1,040,384",
  "message_length=999 exceeds max_length=888",
  "context length exceeded: 200001 > 200000",
  // Machine code and provider sentences, including the verb-first window shape.
  "context_length_exceeded",
  '{"error":{"code":"context_length_exceeded","message":"request rejected"}}',
  "maximum context length",
  "This model's maximum context length is 200000 tokens.",
  "maximum prompt length reached",
  "Maximum Prompt Length Exceeded",
  "context window exceeded",
  "the context window is exceeded by this request",
  "This model's context window of 200000 tokens has been exceeded",
  "API Error: 400 input exceeds the model context window of this model",
  // The web matcher also normalizes the hub wire code when it appears in error text (fixCode).
  "context_too_long",
  'API Error: 400 {"error":{"code":"context_too_long","message":"..."}}',
];

const NEGATIVE_TEXTS = [
  // Unrelated "too long" phrases.
  "command too long",
  "the command too long failure came from the shell wrapper",
  "line too long",
  "this line too long warning is from the linter",
  "The build passes and the tests are green.",
  "I fixed the prompt length issue by shortening the system prompt in our docs.",
  "I fixed the prompt length warning by trimming the file",
  // Generic HTTP / unrelated envelopes.
  "API Error: 400 Bad Request",
  '{"error":{"message":"invalid request"}}',
  "API Error: 429 Too Many Requests",
  "API Error: 401 Invalid API key",
  'API Error: 400 {"error":{"message":"Invalid parameter: temperature"}}',
  // Output-side token budgets: the numeric branch is vetoed by the whole-text output marker.
  "API Error: 400 max_tokens: 1000000 exceeds the maximum output token limit of 64000",
  "The max_tokens parameter (8192) is greater than the maximum output tokens (4096) supported by this model",
  "maximum output token limit exceeded: requested 16384, limit 8192",
  "Output length 9000 exceeds max output length 8192",
  "Error: completion tokens 9000 exceed the completion token limit 8192",
  "max_completion_tokens=99999 is above the model's maximum output of 32768 tokens",
  "API Error: 400 max_tokens 12000 exceeds maximum output tokens 8192",
  "This model's maximum output tokens is 8192; the requested max_tokens was 12000",
  "output length 12000 exceeds max tokens 8192",
  // Mixed parity probes: the web decision must equal the server classifier's.
  // A: the input-subject clause has no in-bounds digits; the numeric clause is output-side ("output length").
  "the request length limit is fine; output length 9000 exceeds max tokens 8192",
  // B: the input numeric shape matches, but the whole text carries the `max_tokens` output veto.
  "message length 100000 exceeds max length 50000; max_tokens output limit 64000",
  // vLLM output-budget rejections that also contain the phrase "maximum context length": the explicit
  // output-parameter / completion-split priority must win over the phrase branch (three-end parity, #24951).
  "'max_tokens' or 'max_completion_tokens' is too large: 8192. This model's maximum context length is 4096 tokens and your request has 16 input tokens",
  "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (16 in the messages, 8192 in the completion).",
  // Split accounting with the input share inside the ceiling: the completion/output budget caused the refusal.
  "This model's maximum context length is 4096 tokens. However, you requested 5100 tokens (100 in the messages, 5000 in the completion).",
  "This model's maximum context length is 4096 tokens. However, you requested 5000 tokens (3000 in the messages, 2000 in the completion).",
  "This model's maximum context length is 4096 tokens. However, you requested 4096 tokens (4096 in the messages, 0 in the completion).",
  // The image-limit family stays the image classifier's job.
  "Request too large (max 32MB). Accumulated images and attachments pushed the request over the limit.",
  "API Error: an image in the conversation could not be processed and was removed.",
  // The strict bounded spans do not cross a newline between the subject and "length" (server parity).
  "prompt\nlength 1202961\nexceeds max length 1040384",
];

// The swapped vLLM accounting: the broken-out INPUT share is above the named ceiling, so the input itself is
// over the window and the split veto must be suppressed by the numeric size comparison (three-end parity, #24951).
const VLLM_INPUT_OVERFLOW_TEXTS = [
  "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (8192 in the messages, 16 in the completion).",
  "This model's maximum context length is 4,096 tokens. However, you requested 8,208 tokens (8,192 in the messages, 16 in the completion).",
];

afterEach(async () => {
  await initI18n("zh-Hans");
});

describe("contextTooLongError matcher (#24951, server parity)", () => {
  it.each(POSITIVE_TEXTS)("recognizes the context-too-long wording: %j", (text) => {
    expect(contextTooLongError(text)).toBe(true);
  });

  it.each(NEGATIVE_TEXTS)("does not misclassify unrelated, output-side or mixed text: %j", (text) => {
    expect(contextTooLongError(text)).toBe(false);
  });

  it("matches the exact numeric gateway string with its digits and a trailing newline", () => {
    expect(contextTooLongError(NUMERIC_GATEWAY)).toBe(true);
    expect(contextTooLongError(`${NUMERIC_GATEWAY}\n`)).toBe(true);
  });

  it("accepts punctuation and separator variants explicitly", () => {
    expect(contextTooLongError("request length: 12,029,610 exceeds maximum length: 1,040,384")).toBe(true);
    expect(contextTooLongError("message_length=999 exceeds max_length=888")).toBe(true);
    expect(contextTooLongError("context length exceeded: 200001 > 200000")).toBe(true);
    expect(contextTooLongError("input exceeds the model context window")).toBe(true);
  });

  it("applies the output-token veto to the numeric branch but keeps the phrase branch", () => {
    // Mixed probe B: numeric input shape + whole-text max_tokens veto -> false (matches assistantwire).
    expect(contextTooLongError("message length 100000 exceeds max length 50000; max_tokens output limit 64000")).toBe(false);
    // A phrase match with only an incidental max_tokens note is not vetoed by the narrow parameter priority.
    expect(contextTooLongError("maximum context length reached; max_tokens output limit 64000")).toBe(true);
  });

  it("gives explicit output-budget refusals priority over the phrase branch (vLLM parity)", () => {
    const vllmParam =
      "'max_tokens' or 'max_completion_tokens' is too large: 8192. This model's maximum context length is 4096 tokens and your request has 16 input tokens";
    const vllmSplit =
      "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (16 in the messages, 8192 in the completion).";
    expect(contextTooLongError(vllmParam)).toBe(false);
    expect(contextTooLongError(vllmSplit)).toBe(false);
    // The same samples through the retry/raw normalization stay non-context errors.
    const viaRetry = parseRetryAPIError(vllmParam);
    expect(viaRetry).not.toBeNull();
    expect(viaRetry!.code).toBeUndefined();
    // A genuine input numeric overflow that names the spaced ceiling "max tokens" stays positive: the narrow
    // parameter-first pattern must not mistake the ceiling noun for the max_tokens parameter rejection.
    expect(contextTooLongError("input length 500000 exceeds max tokens 200000")).toBe(true);
  });

  it("compares the split counts with the vLLM ceiling: an input share above the ceiling is input overflow", () => {
    for (const text of VLLM_INPUT_OVERFLOW_TEXTS) {
      expect(outputBudgetRejection(text)).toBe(false);
      expect(contextTooLongError(text)).toBe(true);
      // Claude Code carries gateway sentences behind its "API Error:" answer prefix; the session turn-error path
      // normalizes a raw line through parseRetryAPIError. Both wire the classifier to the context code.
      const info = parseAPIError(`API Error: ${text}`);
      expect(info).not.toBeNull();
      expect(info!.code).toBe(CONTEXT_TOO_LONG_CODE);
      expect(info!.transient).toBe(false);
      expect(parseRetryAPIError(text)?.code).toBe(CONTEXT_TOO_LONG_CODE);
    }
    // The symmetric output-budget shapes keep the exclusion when the input share fits the ceiling.
    for (const text of [
      "This model's maximum context length is 4096 tokens. However, you requested 5100 tokens (100 in the messages, 5000 in the completion).",
      "This model's maximum context length is 4096 tokens. However, you requested 5000 tokens (3000 in the messages, 2000 in the completion).",
      "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (16 in the messages, 8192 in the completion).",
    ]) {
      expect(outputBudgetRejection(text)).toBe(true);
      expect(contextTooLongError(text)).toBe(false);
    }
  });

  it("treats missing or empty text as not a context error", () => {
    expect(contextTooLongError()).toBe(false);
    expect(contextTooLongError(null)).toBe(false);
    expect(contextTooLongError(undefined)).toBe(false);
    expect(contextTooLongError("")).toBe(false);
    expect(contextTooLongError("   ")).toBe(false);
  });
});

describe("parseRetryAPIError: a connection that dropped part-way (#30411)", () => {
  it("says the connection dropped, in everyday words, for agy's cut-off streams and requests", () => {
    const dropped = t("lib-api-errors.connection_dropped");
    for (const text of [
      "stream reading error: unexpected EOF",
      'request failed: Post "https://model.example.com/v1:streamGenerateContent?alt=sse": EOF',
      "request failed: write: connection reset by peer",
      "request failed: write: broken pipe",
    ]) {
      const info = parseRetryAPIError(text);
      expect(info?.reason, text).toBe(dropped);
      expect(info?.transient, text).toBe(true);
      expect(info?.raw, text).toBe(text);
    }
  });

  it("keeps the other classifications and leaves final answers alone", () => {
    expect(parseRetryAPIError("stream reading error: stream idle timeout (5m0s): context deadline exceeded")?.reason).toBe(t("lib-api-errors.timeout"));
    expect(parseRetryAPIError("503 upstream closed: EOF")?.reason).toBe(t("lib-api-errors.unavailable"));
    expect(parseRetryAPIError("tls: bad record MAC")?.reason).toBe(t("lib-api-errors.failed"));
    expect(parseAPIError("API Error: stream reading error: unexpected EOF")?.reason).toBe(t("lib-api-errors.failed"));
  });
});

describe("model error request IDs", () => {
  it.each([
    "transport error (InvalidArgument, HTTP 400): Request contains an invalid argument.: INVALID_ARGUMENT (code 400): Request contains an invalid argument.",
    "400 Request validation failed",
    "400 Request rejected by the gateway",
    "request failed: write: connection reset by peer",
  ])("does not turn ordinary error prose into a request ID: %j", (raw) => {
    expect(parseAPIError(`API Error: ${raw}`)?.requestId).toBeUndefined();
    expect(parseRetryAPIError(raw)?.requestId).toBeUndefined();
  });

  it.each([
    ["502 upstream error: Req 202610302115A1B2C3D4E5F6", "202610302115A1B2C3D4E5F6"],
    ["500 Request 1234567890", "1234567890"],
    ["500 Request ID abcdefgh", "abcdefgh"],
    ["500 Request-ID: req-12345678", "req-12345678"],
    ['500 {"request_id":"req_12345678"}', "req_12345678"],
    ["500 req=abcd1234", "abcd1234"],
    ["500 Request: abcdefgh", "abcdefgh"],
    ["400 Request contains an invalid argument. Request ID: req-12345678", "req-12345678"],
  ])("preserves actual request identifiers and skips earlier prose: %j", (raw, id) => {
    expect(parseAPIError(`API Error: ${raw}`)?.requestId).toBe(id);
    expect(parseRetryAPIError(raw)?.requestId).toBe(id);
  });
});

describe("compactResendKind", () => {
  it("names context_too_long from either the line code or the session code", () => {
    expect(compactResendKind(CONTEXT_TOO_LONG_CODE, undefined)).toBe(CONTEXT_TOO_LONG_CODE);
    expect(compactResendKind(undefined, CONTEXT_TOO_LONG_CODE)).toBe(CONTEXT_TOO_LONG_CODE);
    expect(compactResendKind("context_too_long", "images_too_large")).toBe(CONTEXT_TOO_LONG_CODE);
  });

  it("keeps images_too_large and returns null for other codes", () => {
    expect(compactResendKind(MEDIA_BUDGET_CODE, undefined)).toBe(MEDIA_BUDGET_CODE);
    expect(compactResendKind(undefined, MEDIA_BUDGET_CODE)).toBe(MEDIA_BUDGET_CODE);
    expect(compactResendKind(MEDIA_BUDGET_CODE, CONTEXT_TOO_LONG_CODE)).toBe(MEDIA_BUDGET_CODE);
    expect(compactResendKind("images_too_large", undefined)).toBe("images_too_large");
    expect(compactResendKind(undefined, "images_too_large")).toBe("images_too_large");
    expect(compactResendKind("auth_failed", "bad_request")).toBeNull();
    expect(compactResendKind(undefined, undefined)).toBeNull();
  });
});

describe("media_budget_exceeded wiring through parseAPIError (#32515)", () => {
  const RAW = "resolving message[261] media: mediaresolve: request inline media budget exceeded: request media exceeds limit 25165824";
  const COMPACT_HOOK = "pre-invocation hook: context summarization: mediaresolve: request inline media budget exceeded: request media exceeds limit 25165824";

  it("classifies bare, prefixed, and compaction-hook mediaresolve errors as non-transient media_budget_exceeded", () => {
    for (const text of [RAW, `API Error: ${RAW}`, COMPACT_HOOK]) {
      expect(inlineMediaBudgetError(text)).toBe(true);
      const info = parseAPIError(text);
      expect(info).not.toBeNull();
      expect(info!.code).toBe(MEDIA_BUDGET_CODE);
      expect(info!.transient).toBe(false);
      expect(retryable(info!)).toBe(false);
      expect(info!.reason).toBe(t("lib-api-errors.media_budget_exceeded"));
    }
    const retryInfo = parseRetryAPIError(RAW);
    expect(retryInfo?.code).toBe(MEDIA_BUDGET_CODE);
    expect(retryInfo?.transient).toBe(false);
  });

  it("does not turn ordinary prose mentioning mediaresolve into an error card", () => {
    expect(parseAPIError("I inspected the mediaresolve: request inline media budget exceeded log entry.")).toBeNull();
  });
});

describe("context_too_long wiring through parseAPIError", () => {
  it("maps the coded wire string and raw gateway text to CONTEXT_TOO_LONG_CODE and marks it non-retryable", () => {
    const coded = parseAPIError("API Error: context_too_long");
    expect(coded).not.toBeNull();
    expect(coded!.code).toBe(CONTEXT_TOO_LONG_CODE);
    expect(coded!.transient).toBe(false);
    expect(retryable(coded!)).toBe(false);

    const numeric = parseAPIError(`API Error: ${NUMERIC_GATEWAY}`);
    expect(numeric).not.toBeNull();
    expect(numeric!.code).toBe(CONTEXT_TOO_LONG_CODE);
    expect(numeric!.transient).toBe(false);
    expect(retryable(numeric!)).toBe(false);
    expect(numeric!.raw).toBe(`API Error: ${NUMERIC_GATEWAY}`);

    // An older hub's bare raw text reaches the same normalization through the retry/session-turn path.
    const bare = parseRetryAPIError(NUMERIC_GATEWAY);
    expect(bare).not.toBeNull();
    expect(bare!.code).toBe(CONTEXT_TOO_LONG_CODE);
    expect(bare!.transient).toBe(false);
    expect(bare!.raw).toBe(NUMERIC_GATEWAY);
  });

  it("explains the failure with the localized zh-Hans title (the suite's catalog)", () => {
    const info = parseAPIError(`API Error: ${NUMERIC_GATEWAY}`)!;
    expect(info.reason).toBe(t("lib-api-errors.context_too_long"));
    expect(info.reason).toBe("这个对话已经超出模型的上下文长度上限。");
    expect(t("lib-api-errors.context_too_long_hint")).toBe("Persona 可以压缩较早的消息，然后重新发送你刚才的消息。");
  });

  it("returns the English title and hint under the en catalog", async () => {
    await initI18n("en");
    const info = parseAPIError(`API Error: ${NUMERIC_GATEWAY}`)!;
    expect(info.reason).toBe("This conversation has grown beyond the model's context limit.");
    expect(t("lib-api-errors.context_too_long_hint")).toBe("Persona can compact the earlier messages and resend your last message.");
  });

  it("keeps the images_too_large classification and copy unchanged", () => {
    const info = parseAPIError("API Error: Request too large (max 32MB). Accumulated images pushed the request over the limit.")!;
    expect(info.code).toBe("images_too_large");
    expect(info.reason).toBe(t("lib-api-errors.images_too_large"));
    expect(contextTooLongError("Request too large (max 32MB)")).toBe(false);
  });
});

describe("bare canonical Prompt is too long lines (#24951)", () => {
  it.each([
    "Prompt is too long",
    "prompt is too long",
    "PROMPT IS TOO LONG",
    "  Prompt is too long  ",
    "\tprompt is too long\n",
    "Prompt is too long.",
    "prompt is too long.",
    "Prompt is too long · automatic compaction failed",
    "prompt is too long · automatic compaction failed",
    "PROMPT IS TOO LONG · AUTOMATIC COMPACTION FAILED",
    "Prompt is too long · automatic compaction failed: no assistant message in summarization response",
    "Prompt is too long · automatic compaction failed - the summarization response had no assistant message",
    "Prompt is too long · automatic compaction failed (no assistant message in summarization response)",
  ])("parses the whole canonical line %j as context_too_long and marks it non-retryable", (text) => {
    const info = parseAPIError(text);
    expect(info).not.toBeNull();
    expect(info!.code).toBe(CONTEXT_TOO_LONG_CODE);
    expect(info!.transient).toBe(false);
    expect(retryable(info!)).toBe(false);
    expect(info!.reason).toBe(t("lib-api-errors.context_too_long"));
    expect(isBareContextTooLongLine(text)).toBe(true);
  });

  it("accepts the bare line through the retry/turn normalization too", () => {
    const info = parseRetryAPIError("Prompt is too long · automatic compaction failed");
    expect(info).not.toBeNull();
    expect(info!.code).toBe(CONTEXT_TOO_LONG_CODE);
  });

  it("parses the historical full compaction-failed suffix as a context error on its own line", () => {
    const full =
      "Prompt is too long · automatic compaction failed: no assistant message in summarization response";
    const info = parseAPIError(full);
    expect(info).not.toBeNull();
    expect(info!.code).toBe(CONTEXT_TOO_LONG_CODE);
    expect(info!.raw).toBe(full);
    expect(parseRetryAPIError(full)?.code).toBe(CONTEXT_TOO_LONG_CODE);
  });

  it("does not turn ordinary sentences discussing the phrase into an error card", () => {
    const prose = [
      // The exact explanation sentence from the #24951 final tuning must stay a normal reply.
      "Prompt is too long means your request exceeds the model window.",
      'I saw a "Prompt is too long" error and compacted the chat.',
      "The docs explain what a Prompt is too long failure means.",
      "Prompt is too long because the conversation grew beyond the window.",
      "She asked why the log said Prompt is too long · automatic compaction failed after the retry.",
      "We discussed the line \"Prompt is too long · automatic compaction failed\" in the postmortem.",
      "The user typed: Prompt is too long, please shorten the history.",
      "Prompt is too long\nsecond line of a real reply",
    ];
    for (const text of prose) {
      expect(parseAPIError(text)).toBeNull();
      expect(isBareContextTooLongLine(text)).toBe(false);
    }
  });
});

describe("Antigravity quota refusals (#26984, the hub's AgyQuotaText)", () => {
  const individual = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 91h5m36s.";
  const thirdParty = "Third-party quota reached. Please switch to Gemini models or upgrade your subscription to increase your limits. Resets in 5h38m11s.";

  it("reads the refusal and its reset after an API Error prefix, a warning sign or the status", () => {
    expect(agyQuotaLimit(`API Error: ${individual}`)).toEqual({ resetsInMs: (91 * 3600 + 5 * 60 + 36) * 1000 });
    expect(agyQuotaLimit(`⚠️ ${thirdParty}`)).toEqual({ resetsInMs: (5 * 3600 + 38 * 60 + 11) * 1000 });
    expect(agyQuotaLimit("RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 30m.")).toEqual({ resetsInMs: 30 * 60 * 1000 });
    expect(agyQuotaLimit("API Error: Individual quota reached.")).toEqual({});
  });

  it("leaves other texts alone", () => {
    expect(agyQuotaLimit("API Error: 429 rate limit exceeded, resets in 5m")).toBeUndefined();
    expect(agyQuotaLimit("The CLI said Individual quota reached earlier.")).toBeUndefined();
    expect(agyQuotaLimit("You've hit your usage limit · resets 3pm")).toBeUndefined();
    expect(agyQuotaLimit(undefined)).toBeUndefined();
  });

  it("names the limit and offers no retry", () => {
    const info = parseAPIError(`API Error: ${individual}`)!;
    expect(info.reason).toBe(t("lib-usage-limit.short"));
    expect(info.transient).toBe(false);
  });
});

describe("runtime_step_desync recognition", () => {
  const cancelledWithTools =
    "agent executor error: expected pending tool step at index 13714, got status CORTEX_STEP_STATUS_CANCELED (not run: run_command)";
  const doneCollision =
    "agent executor error: expected pending tool step at index 293, got status CORTEX_STEP_STATUS_DONE";
  const plannerCollision =
    "agent executor error: expected tool step at index 781, got CORTEX_STEP_TYPE_PLANNER_RESPONSE";

  it("classifies desync errors with API Error prefix or retry form as retryable runtime_step_desync", () => {
    for (const raw of [cancelledWithTools, doneCollision, plannerCollision]) {
      expect(runtimeStepDesyncError(raw)).toBe(true);
      for (const info of [parseAPIError(`API Error: ${raw}`), parseRetryAPIError(raw)]) {
        expect(info).not.toBeNull();
        expect(info!.code).toBe(RUNTIME_STEP_DESYNC_CODE);
        expect(info!.transient).toBe(true);
        expect(retryable(info!)).toBe(true);
        expect(info!.reason).toBe(t("lib-api-errors.runtime_step_desync"));
      }
    }
  });

  it("leaves unrelated executor errors and trailing prose alone", () => {
    expect(runtimeStepDesyncError("agent executor error: something else")).toBe(false);
    expect(runtimeStepDesyncError(`${cancelledWithTools} extra`)).toBe(false);
    const generic = parseAPIError("API Error: agent executor error: something else")!;
    expect(generic.code).toBeUndefined();
    expect(generic.reason).toBe(t("lib-api-errors.failed"));
  });
});
