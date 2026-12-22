# Model routes

Since 0.2.0-beta.30, enkeep memory can pick its model per call: a fast primary model first, and when it does not
answer, a fallback chosen by how long the call is. Every text step goes this way: the daily extraction and triage, the
weekly consolidation and synthesis, people cards, signals, and the rewriting of what goes to the assistant (exits).
The exits' format does not change. Since 0.2.0-beta.31 the whole chain goes to the hub in one call, which tries the
models in order (model.complete's `models`, persona #10398).

## What a call does

The chain of a call is (deduplicated, capped at 8 candidates — the hub's limit):

1. **Primary models** (`model_primary`, in order; none by default: set it to a fast, cheap model of your providers,
   a Flash-class one, say).
2. **One candidate by size**: `model_long` (default `""`) if the call's estimated size is above
   `model_long_above` (default 16000), else `model_short` (default `""`).
3. **Fallback models** (`model_fallback`, in order; empty by default). Shared by every routed step that uses the
   extension's candidate chain (callers that supply their own `Request.Models` chain, such as Overview weekly/monthly
   passes, and History Lane when a dedicated `history_lane.model` is set do not append `model_fallback`). Whenever
   earlier candidates fail for non-refusal candidate-level failures — upstream or network error, empty reply, timeout,
   schema mismatch (`invalid_output`), or a model not offered by configured providers — the hub continues through
   `model_fallback` in order. Content-policy refusals never trigger client-side continuation onto remaining candidates.
   No deployment-specific model id is shipped in the public package; operators configure model ids offered by their hub
   providers. When `model_fallback` is empty, the candidate list (`models`) sent to the hub is byte-for-byte unchanged.

### Passthrough refusals (`stop_reason: "refusal"`) and mixed refusal chains

Some upstreams return a normal response carrying `stop_reason: "refusal"` instead of an error, so the hub returns that
candidate as if it succeeded. When that happens on any call, the route records the refusal attempt and stops
immediately without continuing onto any remaining candidates and without entering `model_paused` wait/retry.

When no candidate answers, the route applies one ordered classification rule:

1. Context cancellation, transport errors, and hub-level unavailability (`assistant_offline`, `permission_denied`,
   `unknown_method`, `unsupported`) return immediately as cancellation/transport errors or `ErrUnavailable`.
2. If **any** candidate in the unanswered call refused (wire refusal or passthrough `stop_reason: "refusal"`, in any
   order, even when another candidate was held with `model_paused`), the route immediately records attempts/stats and
   returns `*RefusalError` (`ErrRefused`, not `ErrPaused` and not `ErrUnavailable`), carrying a content-free
   multi-candidate summary (`"<model>: <reason>; ..."`, model IDs and failure codes only). It never sleeps/retries via
   `waitHeld` and never hands over nonconforming replies. Single-candidate refusal messages stay byte-for-byte unchanged.
3. If any candidate in the call was held by the hub (`model_paused`) with no refusal anywhere in the chain, the route
   returns `*PausedError` (`ErrPaused` and `ErrUnavailable`) so `Hub.Complete` waits out the hold and retries the whole
   chain.
4. A single-candidate `invalid_output` reply containing a valid JSON object (with no refusal anywhere in the chain) is
   handed to the step for per-item checks.
5. Explicit candidate chains where every candidate was `not_offered` fail explicitly with `ErrUnavailable`, and chains
   where every candidate was `format`/`not_offered` fail with `*UnreadableOutputError`; neither silently falls back to
   the hub's legacy purpose model. The legacy purpose-model path is only used when `model_route` is `"purpose"`, when
   no route models are configured, or on an older hub that does not support `"models"`.

### Live configuration updates

Changes to `model_route`, `model_primary`, `model_long`, `model_short`, `model_fallback`, `model_long_above`, and
`model_timeout` applied via `UpdateConfig` take effect on the next model call without restarting the extension. Each
in-flight attempt snapshots its route at entry and completes unaffected by concurrent configuration updates (a
`model_paused` hold retry re-reads the active route on its next `once` attempt). History Lane includes the main route
generation in its bundle cache signature, so when `history_lane.model` is empty it also picks up live route updates on
the next caller lookup; when a dedicated `history_lane.model` is set it continues using that model.

The hub tries them in order, each on a provider you set up that offers it, and each for at most `model_timeout`
seconds (default 180, the schema's second try included; the whole call stops at 600). A candidate **fails**, and the
next one is tried, when:

| reason | the hub's code |
| --- | --- |
| `error` | `model_failed` (an upstream error, a gateway refusing the account, a network error) |
| `empty` | `model_failed`: the reply was empty |
| `timeout` | `timeout`: it took longer than `model_timeout` |
| `format` | `invalid_output`: the answer did not match the step's JSON schema after the hub's second try |
| `refused` | `model_refused`, or `model_failed` saying the model declined |
| `paused` | `model_paused`: the hub holds that model's connection for quota or load (nothing is sent); see below |
| `not_offered` | `model_unavailable`: no provider you set up offers the model (nothing is sent) |

The answer says which candidate answered (`candidate`), which model the upstream named (`model`) and the candidates
that failed before it (`attempts`); that is what is counted. You can switch the extension's lists off, or replace them
with your own, on its purpose in Settings › Model configuration: then the answer has no candidate (the purpose's model
answered, noted "candidates off") or names a candidate of your list (noted "the user's own list").

What is not a model's failure stops the call at once, as before: the hub cannot run any model for the extension
(`assistant_offline`, `permission_denied`, a hub without `model.complete`), or the run itself was cancelled.

### A hold is a wait, not a failure (0.2.0-beta.34)

`model_paused` means the upstream said the account is busy or its quota is used up, and the hub holds the whole
connection (address and key) for every extension and purpose: first 5 seconds, doubling while it stays busy, at most 5
minutes; the error says until when (`until`). The route's candidates usually share that connection, so trying the next
one does not help. When a candidate of the chain was held and none answered, the call is neither a failure nor sent
the old way: it waits until the hold lets go (`until`; else the seconds the message names; else 10 seconds; at most 5
minutes a wait) and asks the whole chain again, within 10 minutes of waiting per call, and ends when the run is
cancelled. A call still held after that comes back as held: the step puts its unit back (the day stays open and runs
again when the hold lets go, with no failure counted and no error logged). Only a model not offered, a timeout, a reply
that does not match and the like move on to the next candidate, as above.

`enkeep_rerun_status` counts the holds apart ("Held by the hub ..."; per model, "held N"): they are not in the calls,
the unanswered ones or a model's attempts.

When no candidate answers (`model_candidates_failed`, or one candidate's own error), the caller gets the classified
error: a refusal (skipped without splitting or retrying), an unreadable output (the batch may be split into smaller
ones), a pause (the day waits for the model), `ErrUnavailable` when no configured model is offered, or the underlying
error. Explicit candidate chains never silently fall back to the hub's legacy purpose model.

## Long and short

A call's size is estimated before it is sent, from what it sends and what it asks for:

- **input**: the system prompt, the user turn and the answer's JSON schema (the hub writes the schema into the system
  prompt). ASCII counts a quarter token a byte; every other character counts one token. Chinese runs at about a token
  a character, so the estimate errs on the long side for Chinese text and is close for English.
- **output**: the room the step asks for its answer (`max_tokens`; 4096, the hub's default, when unset). The steps
  size it to their answers: 6000 for daily extraction, consolidation and people cards, 3000 to 4000 for triage,
  signals and exit rewriting.

`estimate = input + output`. Above `model_long_above` the call is long.

Why 16000 (decided as recommended): the room for the answer is 3000 to 6000 tokens on every step, so the line falls on
the input. With 16000, the calls that read a lot at once (a busy chat's daily extraction, the corrections pass of the
signals, both around 10k to 20k tokens of input) go to the larger model, where a small model loses detail; triage,
exit rewriting, weekly synthesis and small daily units stay short. The line is a setting: a lower one sends more to
the larger model, a higher one more to the smaller.

## Hubs without "models"

Hubs before persona #10398 turn a call with `models` down as invalid params (`json: unknown field "models"`): the
route then sends the call the old way, on the model of the extension's purpose in Settings › Model configuration, and
keeps doing so for an hour before it tries `models` again (a hub upgrade restarts the extension anyway). Those calls
are counted as "sent the old way".

## Settings

| setting | default | |
| --- | --- | --- |
| `model_route` | `chain` | `purpose`: back to the behaviour before 0.2.0-beta.30, every call on the purpose's model |
| `model_primary` | `[]` | tried in order; empty: the size's fallback only |
| `model_long` | `""` | candidate for a long call |
| `model_short` | `""` | candidate for a short call |
| `model_fallback` | `[]` | ordered fallback models tried after `model_long`/`model_short` on non-refusal candidate failures (error, empty, timeout, format, not offered) for steps using the extension chain (excludes Overview caller-supplied chains and dedicated `history_lane.model`); no deployment-specific id is shipped |
| `model_long_above` | `16000` | the line between short and long, in estimated tokens |
| `model_timeout` | `180` | seconds each candidate may take, the schema's second try included (the hub stops the whole call at 600) |

With no model set at all the route is off.

## Where to see it

- **`enkeep_rerun_status`** (the `enkeep` connector) ends with the route and its counts since they started: calls,
  calls a fallback answered and the fallback rate, calls no model answered, calls sent the old way, and per model the
  attempts, answers (as fallback), failures by reason and the average time of an attempt.
- **`model-routes.json`** in the extension's data directory: the same counts, the last 50 calls, and per-day cost
  buckets (`days[YYYY-MM-DD]`), including per-step refusal counts (`refusals[step]` for unanswered calls where a
  candidate refused, and `refused_fallbacks[step]` for calls where a candidate refused and a later candidate answered)
  and `missing_raw` (forced-rerun Done chunks — current or prior prompt — re-sent because their raw answer was missing
  on disk, also surfaced in `CostLines`; omitted when zero).
- **`model-calls.jsonl`** beside it: one line per call: time, step, estimate, size, each candidate's attempt with its
  reason, the hub's code and message and seconds (and the upstream's model name when it differs), the candidate that
  answered, whether it was a fallback, a note (candidates off, the user's own list) and why a call went the old way. It never
  holds what was sent or answered. At 2 MiB it moves to `model-calls.jsonl.1`.
- The extension also logs one line per call (`enkeep-memory: model call daily: est 14210 tokens (short): answered by
  claude-haiku-5-5 after fallback; tried <primary model> timeout 180s, claude-haiku-5-5 ok 9s`).
