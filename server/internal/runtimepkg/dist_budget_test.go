//go:build releasecheck

package runtimepkg

import (
	"os"
	"testing"
)

// TestDistBudget bounds what personad, persona-node and persona-manager embed of the runtime packages: every file
// Generate writes from integrations/. It is a release check, not part of `go test ./...`: it builds only with the
// releasecheck tag, and the release builds run it (scripts/release/publish.sh, scripts/release/build_hub_release.py):
//
//	cd server && go test -tags releasecheck -count=1 -run '^TestDistBudget$' -v ./internal/runtimepkg
//
// A release over the budget fails there. The budget only goes down, except by a deliberate raise of this check in its
// own change. The complete Antigravity package, including the image guard (#11790),
// measured 192,060 B; preserving delivered replies through a background wake (#11756) added 1,822 B. Claude Code
// plugin 0.2.0 session settings overrides brought the total to 196,211 B; busy owner input queueing + turn interrupts
// add 2,129 B on their branch. Main measured 196,937 B on 2026-11-21, and keeping an Antigravity send from rewriting
// the conversation's history (#12014) adds 738 B (199,188 B ceiling). Embedding persona-opencode-runtime
// (opencode/package.json, index.js, companion.mjs, lib/*.js including #12504/#12545; shared runtime-sdk blob reused)
// measured 248,704 B on 2026-11-21. Session-bound A2A tool bridges bring the generated total to about 251.3 kB.
// Minifying the remaining non-compat Antigravity lib sources (acp.js, file-links.js, models.js; #12781, #13123)
// brings the generated total from 254,085 B back to 251,311 B under the unchanged 252,000 B ceiling.
// Antigravity's empty-response retry and interrupted-turn notices (#13957) use the remaining room and add 850 B.
// Runtime fixes merged on 2026-11-24 add 872 B (253,709 B): the runtime-sdk's shell gates reading quoted $(…) and
// $'…' words (#14040, 574 B), opencode's JSONC comma-brace strings and provider:org/model split (#14091, 189 B), pi's
// top-level oldText/newText (#14092, 11 B) and paseo's WebSocket RSV-bit and Close-payload checks (#14095, 98 B).
// OpenCode live ACP tool-call normalization (#14130) adds 383 B on main (254,092 B).
// The dedicated-Assistant environment handoff (#14068) adds 114 B (254,206 B).
// Claude Code plugin 0.3.0 permission / question / plan approval bridging (#14214) adds 6,363 B (260,569 B).
// Antigravity multi-instance companion flags and --agy-dir env propagation (#14483) add 373 B (260,942 B).
// An Antigravity CLI without session/set_mode: checks skip the switch and starts say to update agy (#14533), 149 B (261,091 B).
// Antigravity Gemini API-key gateway model discovery routes through HTTP(S)_PROXY and honors NO_PROXY (#14552), 1,497 B (262,588 B).
// Keeping agy's live text ahead of later thoughts (#14745) measured 262,673 B on main, 85 B over the ceiling.
// Keeping Antigravity steps at a reused lower index when the export goes on past them, dropping them again once the run re-covers them (#14626), adds 230 B (262,818 B).
// Antigravity native error backfill at every unexported index, loading conversations another agy process created, with read failures in the history token (#14627), 427 B (263,245 B).
// Antigravity subagent reports and background task results as task notices, invoke_subagent Role / Prompt (#14625), 749 B (263,994 B).
// Untitled Antigravity conversations take a short title from their first prompt line (#14629), 218 B (264,212 B).
// An API error agy streams as message text becomes the turn's error, kept in history and settled idle (#14628), 231 B (264,443 B).
// Antigravity GENERIC timestamp header stripping (#13662) adds 176 B (264,619 B).
// An agy main chat on Windows finding personad.exe and a cmd.exe media-guard hook that also checks Node.js (#14511) add 182 B (264,801 B).
// Subsequent runtime fixes on main (#15269, #15275, #13312, #12952, #15475) bring the total to 265,362 B.
// Antigravity shared ACP exit cleanup (#15756) and always-allow permission choices (#15785) bring the total to 265,686 B.
// Antigravity permission mode persistence across companion restarts and resume re-application (#15807) add 273 B (265,959 B).
// Antigravity agent-mode MCP proxy budgeting for non-assistant leader and worker catalogs (#15822) adds 253 B (266,212 B).
// Antigravity launchers.check honoring explicit params.model (#15905) adds 1 B (266,213 B).
// Antigravity withoutStaleWorking coverage for send policy, fork, rewind, modes, and native error reads (#15924) adds 48 B (266,261 B).
// Runtime package lifecycle support for preserving tools across upgrades (#16016) adds 4,368 B (270,629 B).
// An agy main chat on Windows finding personad.exe and a cmd.exe media-guard hook that also checks Node.js (#14511) add 163 B (270,792 B).
// ACP instruction fitting to the mounted device tools and supervision role (#16052) adds 244 B (270,873 B).
// Antigravity settled-turn recovery across delayed shifted-index exports and structured agy_turn_end turn_duration items (#15619) add 1,169 B (272,042 B).
// Antigravity non-rewind negative cache for summary_behind GetCascadeTrajectory checks + summarizeTranscript prefix summary reuse (#13086) add 872 B (272,914 B).
// Antigravity Desktop session.start (ConversationService/CreateConversation), model discovery, and lifecycle controls (#15994) add 4,922 B (277,836 B).
// Antigravity Assistant run_command command-gate routing, unclipped command & per-call Cwd forwarding, fail-closed reconnect, tracks Assistant detection, and Assistant allow_always bypass guard (#16202) add 511 B (278,347 B).
// After preserving Antigravity modes (#16300), the packages measured 278,334 B. Filtering botmux marker
// lines before shortening runtime previews adds 549 B (#16310).
// Antigravity detached pending approval turn cancellation (including sibling-ask withdrawal and stale-turn/racing-ask/refusal guards) and explicit deny-with-note refusal follow-up add 436 B (279,319 B).
// Antigravity native usage account name and subscription plan enrichment via GetUserStatus (#16277) adds 286 B (279,605 B).
// Main then measured 280,046 B (#16595): #16490 (+21 B), #15678 (+406 B) and #16027 (+22 B) grew the packages without raising
// the budget, and #16285 adds 278 B on main (its 286 B was measured on its own branch).
// Later runtime changes on main (#16591, #16122) bring the total to 280,892 B.
// Following an Antigravity conversation past a rewind's abandoned export tail and rewinding a cut that hides ranges at
// its matching visible step (#14297) add 304 B (281,196 B).
// Applying the configured Antigravity model before the first prompt after ACP resume (#15537) adds 67 B (281,263 B).
// Claude Code plugin 0.3.1 reports classic hook pass-over and disables permission bridging under managed settings
// (#15546), adding 1,397 B (282,660 B).
// Antigravity form elicitation (#16645) and background task and schedule tracking (#13594) bring the total to 286,998 B,
// including the 182 B Windows media-guard change above.
// The Antigravity companion running the node's program from --personad-bin, else persona-node beside personad (#14582), 204 B (287,202 B).
// Antigravity incremental transcript append (tail anchor + rolling SHA-256 + deferred/periodic verification),
// sub-second fileMeta fast hit, watched-poll idle backoff, and bounded summary/cache weights (with decoupled
// raw-byte and object-weight transcriptCache caps) add 1,969 B (289,171 B).
// Merging #16001 onto that main keeps its settled list-summary / .persona-turn-completion keying and static summary_behind readListedTranscript cache, restores dev/ino/ctime wake-receipt detection, and adds a fixed
// 4 KiB head-sample integrity check inside the racy window alongside the tail anchor. The union measures
// 290,316 B exactly. The merge also restores one missing ASI semicolon in main's runtime.js.
// With the compat.js declaration fix (#16771), main measured 290,321 B.
// Keeping legacy effort-only requests in the selected model family adds 694 B (291,015 B).
// Antigravity keep_always declaration, Assistant allow_once-absent fail-closed guard, and MultiEdit/NotebookEdit tool mapping add 101 B (291,116 B).
// Treating epoch-zero resetTime on untouched Antigravity quota buckets as unset and emitting a SHA-256 account_key for
// signed-in Antigravity accounts add 180 B (291_296 B).
// Antigravity unknown-status jitter fixes (CANCELING/BUSY native working, empty 0-step idle, fresh empty-transcript
// start, settled-turn recovery across transient empty/UNSPECIFIED summary_not_idle and tool-only turns with
// autonomous-wake cleanup, cached GetCascadeTrajectory idle verification for summary_behind, last_modified_time
// listed cache invalidation, and sanitized unrecognized-status logging) add 1,066 B (292,362 B).
// Antigravity Run-prefixed Persona MCP permission normalization (with shell/file/a2a guards), fork mode/model/effort preservation with RPC-gated implicit-option recovery, and assistant capabilities.rewind=false advertisement add 1,976 B (294,338 B).
// Antigravity idle auto-compaction `/compact` divider mapping and empty-prompt exemption (#16604) add 174 B (294,512 B).
// OpenCode unconditional interruptVersion queued-turn cancellation and status refresh add 71 B (294,583 B).
// Keeping Antigravity media-guard fail-closed when the optional partial JPEG copy fails, races, or receives a non-string state adds 55 B (294,638 B).
// PR #16425 (P0-1) reuses one read-only conversation_summaries connection with a stat-validated parsed snapshot,
// prepared primary-key lookup and the watch-poll short-circuit (the nativeWorking gate stays open so the active
// interval keeps evaluating). It uses main's object-shaped transcriptVersion key, keeps main's #16604 compact,
// CHECKPOINT and availability-model edits through the merge, and ships summary-db.js through the antigravity/lib/*.js
// glob. Re-aligned onto the main carrying #16604, the union measures 296,417 B exactly (+1,779 B over 294,638 B).
// Main carrying #17140 (Antigravity background-task restart/list reconciliation, +2,241 B) measured 298,658 B.
// Deterministic runtime compaction settlement (`session.compaction.settled` in runtime-sdk and antigravity runtime) adds 211 B (298,869 B).
// Main carrying #17145 (Antigravity ACP pool isolation) plus hardening runtime-sdk shell-gates against POSIX/zsh/ksh -c/operand option bypasses, standalone +, unquoted command substitutions, and line continuations measures 301,379 B (+2,510 B over 298,869 B).
// Checking conversation existence before serving Antigravity session.items (fail-closed on stat/metadata read errors) adds 272 B (301,651 B, #16410).
// Antigravity session model persistence and reload restoration after idle ACP recycle or companion restart (#16393) adds 313 B over main (301,651 B -> 301,964 B).
// Making runtime-sdk light() idempotent and avoiding double light() in dsh-files adds 58 B (302,022 B).
// Registering integer and number A2A tool parameters with numeric TypeBox schemas in pi adds 172 B (302,194 B).
// Hardening opencode pre-prompt interrupt/close guards and post-close snapshot/streamEnd suppression adds 644 B (302,838 B).
// Pausing the Antigravity prompt inactivity watchdog once a matched foreground reply is settled and the only open
// work is a same-turn live background task (six fail-closed predicates, wake re-arm and T1-T5 tests; #17214) adds
// 1,424 B of gzipped-package budget (302,838 B -> 304,262 B).
// Preserving delivered replies across live Antigravity background wakes, in-place RUNNING->DONE updates, and runtime-sdk catch-up/batch delta ordering (#14920) adds 1,015 B over main (304,262 B -> 305,277 B).
// Keeping Antigravity summary-db connection() atomic and closing on probe() error adds 48 B (305,277 B -> 305,325 B).
// Persisting the model after the first turn and restoring older Antigravity sessions from their transcript adds 100 B (#16458).
// Targeted Antigravity stepsToItems lookup (targetItemId), per-session sentMsgVersions, and lazy transcriptOf projection (#16152) add 567 B (305,425 B -> 305,992 B).
// Antigravity unavailable-Auto permission-mode fallback, restricted permission_modes advertisement, and runtime-sdk session.modes permission_mode forwarding (#17239) add 703 B (305,992 B -> 306,695 B).
// Hardening dsh assistant memoryWrite against relative-path, clipInput truncation, and symlink escapes (#17339) adds 739 B (306,695 B -> 307,434 B).
// Isolating managed Antigravity channel model catalogs, stripping ambient/extension provider env across channels, preserving Assistant channel and extension env snapshots across respawns, and rotating warm idle Assistant channels add 181 B (307,434 B -> 307,615 B).
// Routing dsh assistant shell gates through runtime-sdk shell-gates with fail-closed hubReady/disconnect/phoneTools=false guards adds 794 B (307,615 B -> 308,409 B).
// Guarding Antigravity ACP stdout/nativeRequest against JSON null/non-object payloads and rejecting stale _start() after stop/process replacement add 107 B (308,409 B -> 308,516 B).
// Hardening opencode companion & plugin assistant isMemoryWrite with symlink/namei/multi-resource/allowlisted-rawInput/diff/metadata containment (opencode/lib/memory-write.js) adds 2,064 B (308,516 B -> 310,580 B).
// Persona-owned prepared identity persistence, scoped marker validation, lazy restoration and fail-closed
// supervision-policy recovery (#17348) grew the packed size; its Antigravity part is unchanged by the separately
// packed OpenCode change above, so the two additions are counted independently.
// Fixing Antigravity supervision policy >24KB early-newline split fallback and hardening policyRoot/session/file symlink + O_NOFOLLOW checks add 337 B (312,684 B -> 313,021 B).
// Hardening Paseo read-only (plan) start and takeover (withholding initialPrompt until verified, active-receiver resolution, pre-mutation pendingReadonly eviction, 0..callWait op/send coordination, and zombie inFlight cleanup) adds 2,516 B (313,021 B -> 315,537 B).
// Refreshing expired native Antigravity OAuth through bounded ACP authentication (#17537) brought main to 317,692 B (+2,155 B); Antigravity readNativeError reload-on-not_found, fail-fast permanent loss, and non-API local notice / timeout formatting (#17577) add 271 B (317,692 B -> 317,963 B).
// Hardening Antigravity Desktop hub discovery/RPC/context wrapping, workspacePathOf UNC/NUL/host checks, and custom-channel fork/rewind isolation with rollback adds 1,012 B (317,963 B -> 318,975 B).
// Anchoring Antigravity one-shot timer heartbeat detection and returning turn_over_background when interrupting background-only sessions (#17619) add 222 B (318,975 B -> 319,197 B).
// Preserving active native Antigravity interrupts alongside running background tasks (#17652) adds 15 B (319,197 B -> 319,212 B).
// Runtime command input (#14573) adds 2,657 B to the runtime SDK package
// on top of the 319,212 B upstream total (321,869 B combined).
// Reaping idle assistant ACP workers independently of coding agents and storing compact background summaries instead of full exported.steps in listedTranscriptCache add 8 B (321,869 B -> 321,877 B).
// Replacing resident Antigravity ACP processes after a new agy sign-in (metadata-only sign-in stamp, lib/sign-in.js) or a
// quota or sign-in error (#17860) adds 1,809 B (321,877 B -> 323,686 B).
// Reconciling Antigravity silent background task terminations (TimerCondition cancellation, JSON-array manage_task(list), manage_task(status), one-shot timer expiry with cache invalidation/refresh, schedule MaxIterations, and manage_subagents; #17891) adds 2,393 B (323,686 B -> 326,079 B).
// The Antigravity agy compatibility probe of the native port and methods, summaries schema and transcript fields, run once per
// agy version (#16311), adds 3,435 B (326,079 B -> 329,514 B).
// The supervised native AGY proxy and macOS guard add 1,274 B (329,514 B -> 330,788 B, #17373).
// Deferring the Antigravity companion's agy models catalog refreshes while a turn runs, so another agy process cannot revive
// and cancel the turn's queued tool steps, adds 226 B (330,788 B -> 331,014 B).
// Marking a turn the runtime ended by cancelling its own queued tool steps as recoverable, with the cancelled tool names, so
// the manager continues it once, adds 472 B (331,014 B -> 331,486 B, #18239).
// Recovering the DONE / PLANNER_RESPONSE step-desync variants without naming tools as not run, and never cold-starting an
// agy acp worker for quota while a conversation runs natively or a turn is busy, add 129 B (331,407 B -> 331,536 B on main).
// Bounded Antigravity model discovery diagnostics, cross-platform timeout classification, per-channel backoff,
// and last-known-good catalog retention increase the budget from 331,536 B to 332,459 B.
// Publishing validated model IDs instead of display names in Antigravity launcher announcements (#18503) adds 62 B (332,459 B -> 332,521 B).
// Bounded cold-start waits, cancellable single-flight startup and capped Assistant idle retention add
// 1,033 B of required runtime code on the current discovery/model-ID baseline (332,521 B -> 333,554 B).
// Returning structured not_found / session_unreadable when Antigravity reload still fails before typing (#17176) adds 53 B (333,554 B -> 333,607 B).
// Subsequent main runtime fixes (#18650, #18693) brought main to 333,826 B, and skipping automated injected prompts in runtime-sdk page(turns) adds 1,135 B (333,826 B -> 334,961 B).
// Depth-aware top-level stripSnapshotBlocks in runtime-sdk (keeping literal context tags inside attributed quote/forward blocks intact) adds 522 B (334,961 B -> 335,483 B).
// Guarding external Antigravity sessions during background reads (#18837, +157 B on top of #17028's 335,469 B -> 335,626 B)
// and isolating Antigravity ACP workers by working directory (#19011, +1,137 B -> 336,763 B) bring main to 336,763 B.
// Antigravity Orchestrator catalog metadata and planner/executor role routing (#18799, +1,433 B) bring main to 338,196 B.
// Antigravity Assistant conversation-only rewind by target_item_id and expected_history (#18238, +264 B) brings the total to 338,460 B.
// Antigravity Inbox origin attestation (`session.attest_origin`, `caps.inbox_policy`), isolated `--settings`/`--gemini-dir` policy generation (`antigravity/lib/inbox-policy.js`, concrete CoversPath deny rules), step-by-step symlink & hostile-glob secret-path deny, pre-MCP attestation guards, mandatory command gating, and elicitation cancellation add 8,244 B (338,460 B -> 346,704 B).
// Returning acceptance from runtime-sdk append() without postponing earlier session pushes and advancing Antigravity companion lastPushedSeq/lastPushedHistory/dirtyLiveSeqs only after append acceptance (#19272) add 104 B (346,704 B -> 346,808 B).
// Dropping the phantom /compact line agy appends to a request that already quotes /compact or was truncated (#14686) adds 163 B (346,808 B -> 346,971 B).
// Immediately recycling stalled Antigravity ACP processes on promptInactive and making usageWindowsTtlMs configurable (15m default) brings the total to 347,842 B.
// Backfilling missing Antigravity Desktop cwd (workspace context, subagent parent inheritance, home fallback) and untitled stand-in titles from transcript prompts adds 865 B (347,842 B -> 348,707 B).
// Built-in Antigravity Desktop supervision support (--parent-stdin, --instance, ANTIGRAVITY_APP_DATA_DIR, and active store lease registration in desktop.mjs and lib/desktop.js; #19757) adds 137 B (348,707 B -> 348,844 B).
// Mapping Antigravity update_steps tool calls (live ACP stream and transcript replay with incremental summary-state caching) to Session.plan (#19626) adds 1,068 B (348,844 B -> 349,912 B).
// Main's DSH opt-in provider-launcher guard (#19897) brought generated packages to 349,969 B (+57 B);
// emitting bounded PlanInfo.items (<= 12 active-window steps with 120-rune single-line clipping and list-summary byte accounting; #19903) adds 427 B (349,969 B -> 350,396 B).
// Antigravity agent_introduced classification (summary-db optional parent/depth columns, opening subagent step detection, and runtime/desktop agent_introduced row flagging, #19545), combined with main's agy file sign-in env (#19916), brings the generated total to 351,421 B (350,396 B -> 351,421 B).
// Antigravity opt-in guest isolation attestation (`session.attest_guest`, `caps.guest_isolation`), isolated `--settings`/`--gemini-dir` guest policy denying all built-in host tools, fail-closed Persona MCP allowlist permission gate, and direct `PERSONA_GUEST=1` MCP wiring (#20011) add 3,184 B (351,421 B -> 354,605 B).
// Antigravity P0 pending approvals, native plans, URL elicitation, media-guard path stability, and companion handshake (#17414) add 838 B (354,605 B -> 355,443 B).
// Claiming Antigravity detached grants, applying the selected post-plan mode and validating elicitation URLs add 371 B (355,443 B -> 355,814 B).
// Runtime `session.live` push support in runtime-sdk and pure-local Antigravity streaming TPS estimation, tool-phase pause, and transcript step-end calibration (`antigravity/lib/live-tps.js`) add 1,992 B (354,605 B -> 356,597 B).
// The merged changes measure 358,285 B (3,680 B over the 354,605 B shared baseline).
// Main measured 359,493 B. Reserving a private Assistant ACP launch directory adds 719 B (360,212 B total).
// Subsequent main runtime change (#20930, +229 B) plus Antigravity lightweight history-reset spans for non-trivial rewrites, uninitialized watch cursor seeding, runtime-sdk `append({ reset })`, and depth-aware context-resource leading block stripping in `isPagePrompt` (#20749, +667 B) bring the total to 361,108 B (budget 360,212 B -> 361,108 B).
// Antigravity Inbox Persona MCP allowlist (`mcp(persona/*)` in isolated settings + strict `isInboxPersonaMcpAllowed` single-call gate + `mcp(persona/<tool>)` normalization + live-turn read flight invalidation, #20879) brings the total to 361,806 B (budget 361,108 B -> 361,806 B).
// Antigravity startup-chain hardening (#21106: memory-estimated PERSONA_AGY_SHARED_MAX with cgroup caps, sustained-busy cold-start gate, live runtime.binary_update cutover, bounded update drain, fast-fail agy_pool_full/agy_upgrading/agy_incompatible admission, started_by_persona emission, and runtime-sdk rpc.cancel propagation) brings the total to 367,593 B (budget 361,806 B -> 367,593 B).
// Antigravity session.start cancel/deadline hardening (caller-refcounted ensureStarted with abortable _start, race-window undelivered-session orphan rollback with noSpawn closeSession and persistent closed:true, startFlights/dying/waitingLeases shared-worker lifecycle guards, openSession signal propagation, coldStartBusy permissionRequests exclusion, runtime-sdk timeout_ms + 32-bit timeout clamp + fail-safe rpc.cancel write) adds 2,607 B (budget 367,593 B -> 370,200 B).
// Marking clean Antigravity worker exits (`0`/`SIGTERM`/`SIGKILL`) with `turn_error_kind: "stopped"` (#21106) adds 60 B (370,200 B -> 370,260 B).
// Model-scoped quota recovery and native refresh acknowledgement (#19387) add 196 B
// to the measured upstream total of 370,260 B (370,456 B after integration).
// Raise the budget only for code a runtime needs, never to embed the packages raw again.
func TestDistBudget(t *testing.T) {
	// Antigravity subagent receipt tracking, report activity and stalled-worker recovery bring the total to 371,600 B (#21208).
	// Targeted native quota refresh and readback status (#19387) add 203 B over main.
	// Reusing active transcript snapshots and their projections under the parsed-history limit adds 1,357 B (#21350).
	// Starting from #21361's measured 373,160 B, reusing cold Companion history (#21438) adds 4,545 B (377,705 B).
	// Pausing interactive OAuth recovery after an outage (#21469) adds 531 B (378,236 B).
	// Settling late responses and unresolved retries (#21486) adds 53 B (378,289 B).
	// Isolating remote agents in their own Companion instance (#21503) adds 3,482 B in Antigravity and 89 B
	// in runtime-sdk (3,571 B total), bringing the generated packages to 381,860 B.
	// Saying which Antigravity rows are conversations Persona neither started nor continued (`agy_native`), and
	// recording the ones it continues (`.persona-driven`, #21257), adds 175 B (382,035 B).
	// Assistant 48 KiB reply paging threshold, external output.txt detection without truncated_fields, and desktop :compact history suffix add 309 B (382,035 B -> 382,344 B).
	// Acknowledging cancellations before native session creation adds 106 B.
	// Antigravity bounded sign-in grace replacement, auth-generation worker cutover, stale-process token reversion guard, and darwin active-file Keychain bypass add 2,501 B (382,450 B -> 384,951 B).
	// Antigravity transcript admission, watched retention, and bounded single-flight reads add 1,644 B in map.js (384,948 B -> 386,592 B).
	// The previous budget had 3 B of headroom, so increase it by 1,641 B.
	// An explicit switch for the Antigravity Assistant Bash command gate in Full access adds 57 B in the merged
	// build (388,364 B).
	// Single-use origin_token consumption in Antigravity companion (openSession/runTurn/modes) and inbox-scoped in-flight client_msg_id origin_token refresh with settle-time params release in runtime-sdk add 144 B (388,364 B -> 388,508 B).
	// Antigravity Desktop / IDE 2.0 dual-directory & multi-hub discovery, cross-platform PID/TCP liveness, image send,
	// empty-session first-message config, and CORTEX_STEP_STATUS_WAITING + HandleCascadeUserInteraction bridging (#20814)
	// measured 362,108 B against the 358,285 B baseline, adding 3,823 B. Reserve that delta above main's
	// 388,508 B budget (392,331 B combined); verify the merged package size on the build machine.
	// Antigravity persona-agy-* launch directory cleanup on child exit/SIGKILL with safe PID/lstat/UID startup orphan sweeping (acp.js) and bounded summary_behind status/context_tokens retention with lightweight DB catch-up retries (runtime.js, map.js, summary-db.js) bring the merged runtime packages to 395,611 B (392,331 B -> 395,611 B, +3,280 B).
	// Keeping the Antigravity poll short-circuit across retry/dirty markers (#22070) adds 12 B (395,611 B -> 395,623 B).
	// Antigravity ALL_PROXY (socks5/socks5h) tunneling in integrations/antigravity/lib/provider.js (#22142) adds 1,762 B (395,623 B -> 397,385 B).
	// Antigravity Desktop companion pre-filtered compact list caching, itemsCache clientMsgKey reuse, idle watch backoff,
	// >16 MiB GetCascadeTrajectorySteps tailing/fallbacks, agy 1.5.22+ quiet empty-status handling, and Keychain cdat
	// fallback (#22223) add 2,317 B (397,385 B -> 399,702 B).
	// Antigravity mid-turn steer delivery via concurrent ACP session/prompt (integrations/antigravity/lib/runtime.js) adds 425 B (399,702 B -> 400,127 B).
	// Antigravity large-transcript backfill priority scheduling, cooperative event-loop yielding, streaming chunked SHA-256/JSONL parsing, single-slot >64 MiB paging lease, expanded coldTailPage/cursor O(1) fast paths, and runtime-sdk signal/priority forwarding add 6,103 B (400,127 B -> 406,230 B).
	// Antigravity quota through the zero-token `agy usage --json` (agy 1.5.22+) in place of a cold ACP worker, with the
	// ACP fallback for older agy and the sign-in-stamped GetUserStatus cache (acp.js, usage.js, runtime.js) adds 1,489 B
	// (406,230 B -> 407,719 B).
	// Rereading the small files a session list reads only after they change, and keying a watched poll on its own
	// conversation (#21676), add 586 B measured on that main (407,719 B -> 408,305 B).
	// Antigravity zero-blackout queue-to-turn handoff flush and early turn preparation with setup-failure rollback (#22388) add 178 B (408,305 B -> 408,483 B).
	// Antigravity unchanged-option mid-turn steer guard for interjection preemption (#22475) adds 267 B (408,483 B -> 408,750 B).
	// Merged Antigravity updates since #22475 plus persisted steered inputs, non-destructive send_now steer, and targeted lookup fixes (#23266) bring the generated runtime packages from 408,750 B to 411,303 B.
	// Leaving Antigravity print-mode (`agy -p`) conversations out of the companion's list, read from agy's interaction mode in the summary database (summary-db.js, runtime.js), adds 453 B (411,303 B -> 411,756 B).
	// Skipping the Antigravity wake rescan of an unchanged transcript while a turn streams (wakeCleanKey) and ignoring
	// zero-year native timestamps in session list times (parseValidMs) add 298 B (411,756 B -> 412,054 B).
	// Failing closed on explicit falsy or malformed guest_policy across Antigravity runtime entry points (wantGuestOf, #23600) adds 42 B (412,054 B -> 412,096 B).
	// Preserving worker-local connection_changed without pausing pool-wide NativeOAuthRecovery (#23650) adds 93 B (412,096 B -> 412,189 B).
	// Checking worker-isolation/channel constraints on mid-turn steer and send_now, preserving setupPending steers on send_now,
	// bounding steeredPromises drain, and hardening ACP prompt/cancel ordering (#23668) add 1,019 B (412,189 B -> 413,208 B).
	// Including media items during Antigravity target_item_id rewind lookup, aligning rewind step/history with modeNotices,
	// pruning stale auto-refusal notices on rewind, and clearing stale read flights (#23709) add 248 B (413,208 B -> 413,456 B).
	// Guarding optional array defaults against null across Antigravity Desktop, ACP, DSH, OpenCode, Paseo, Pi, and runtime-sdk (#23821) adds 193 B (413,456 B -> 413,649 B).
	// Forwarding trailing opts (signal, cancelled, expectedProc, onSent) through Antigravity prompt-order.js (#23877) adds 8 B (413,649 B -> 413,657 B).
	// Emitting post-apply session.mode_set from runtime-sdk/antigravity and syncing runner.activeMode after plan approval (#23878) adds 130 B (413,657 B -> 413,787 B).
	// Excluding guest workers from refreshUsageWindows in Antigravity runtime.js (#23919) adds 5 B (413,787 B -> 413,792 B).
	// Merged worker-pool admission control (#23614) adds 926 B (413,792 B -> 414,718 B), and guarding prompt-order.js
	// against Inbox and Guest workers (#23944) adds 15 B (414,718 B -> 414,733 B).
	// Merged MCP tool folding in antigravity mcp-proxy.mjs (#23885) adds 1,311 B (414,733 B -> 416,044 B).
	// Mapping Antigravity fork rewind cuts to dense native steps, reconciling odd/stale cuts before fork, and rejecting
	// interrupt/close/modes while rewinding or forking (#23966) add 1,706 B (416,044 B -> 417,750 B).
	// Measured on main before #24118: 418,380 B. Answering the hub's tail probes of unchanged Antigravity transcripts
	// from a size-independent cold-history tip (#24118) adds 564 B (418,380 B -> 418,944 B).
	// The 2026-12-05/06 Antigravity merge wave (through main 0e39288dc4) makes the generated package set measure
	// 419,161 B with the releasecheck tag, reproduced locally and in cli-web-release run 47623937617 (v0.10.1);
	// raise the budget to the measured size rather than weakening the gate (#24179).
	// Hydrating OpenCode 2.4+ assistant message parts from `session_part` (opencode/lib/map.js, opencode.js,
	// companion.js; #24280) adds 1,177 B (419,161 B -> 420,338 B).
	// Replacing stale globalThis.__personaOpencode.host across plugin module hot-reloads (opencode/index.js; #24300)
	// adds 65 B (420,338 B -> 420,403 B).
	// Excluding downstream-archived Antigravity Desktop trajectories via bounded GetConversation checks
	// (antigravity/lib/desktop.js) and filtering archived OpenCode rows in pinned/createdSessions fallbacks
	// (opencode/lib/opencode.js; #23113) adds 855 B (420,403 B -> 421,258 B).
	// The runtime-history window wave (#24570: Antigravity lib/history.js plus runtime.js/mcp-proxy.mjs and
	// dsh/lib/files.js) and the bounded deferred tool-discovery contract (#24574: antigravity/mcp-proxy.mjs)
	// grow the generated set to 426,173 B. Measured byte-identically by the beta.2 CLI/Web rerun
	// 47673637513 (macOS runner, releasecheck) and locally at its source cdf1a34b11 with Go 1.27.1;
	// raise the budget to the measured size rather than weakening the gate (#24619).
	// Forwarding node keep_sessions to runtimes (runtime.hello keep_sessions + runtime.keep in runtime-sdk,
	// rt.recent kept protection without consuming the 80-row quota, and rt.kept guards in antigravity runtime.js)
	// adds 182 B (426,173 B -> 426,355 B).
	// Letting an Antigravity Inbox conversation read its own spilled step outputs under the policy directory
	// (antigravity/lib/inbox-policy.js inboxOwnSteps, runtime.js; #24923) adds 508 B (426,355 B -> 426,863 B).
	// The 2026-12-07 runtime wave (#25049 protected physical segments, #25083 Inbox truncated step outputs and the
	// intervening runtime changes) grows the generated set to 430,779 B on latest main, reproduced locally with
	// Go 1.27.1 and byte-identical at 430,709 B by the v0.11.0-beta.2 CLI/Web run 47801671663 (macOS runner,
	// releasecheck) at the web-gate fix 6706ca7385; raise the budget to the measured size rather than weakening
	// the gate (#25263, #25264).
	// Recovering Antigravity Assistant command-gate gate_rule denials with a single bounded policy follow-up and a
	// fallback system notice on repeated block without reply (antigravity/lib/runtime.js; issue #25312, PR #25346) adds
	// 733 B (430,779 B -> 431,512 B).
	// Merging PR #25258 (issue #25251: clamp the logical conversation time against the persisted activity floor and
	// harden zero-year timestamp parsing) onto latest main (through 451178ddd7, which already carries #25257, #25314,
	// #25341 and the #25346 recovery above) preserves every main change and adds only the zero-year hardening:
	// parseValidMs and historyMs trim their input before the 0000/0001 prefix guard and Date.parse, rejecting the
	// space-separated Go zero form "0001-01-01 00:00:00+00:00" that V8's legacy parser mis-reads as 2001-01-01; the
	// Desktop live list uses firstValidUpdatedMs over conversation state.updateTime, trajectory lastModifiedTime /
	// createdTime, conversation metadata.createTime and session meta.createdAt, so a non-empty zero-time string cannot
	// short-circuit the later valid fallbacks and an updated_at is emitted only for a real time. Regression tests for
	// the space-separated form ship in the Antigravity status/desktop/history tests. The union generated set measures
	// 431,991 B with Go 1.27.4 on the releasecheck generation path (pristine origin/main measures 431,581 B with the
	// same toolchain, so the hardening adds 410 packed bytes on this merged base). Raise the budget to the measured
	// union size rather than weakening the gate.
	// PR #25402 (issue #25370, commit 2d435a8dec: reclaim closed runtime launch leases on continuation) reports
	// `closed: true` on Antigravity session.items for irreversibly closed sessions and flushes runtime-sdk
	// session.close list updates with schedulePush(0); the only integrations/ change between the #25258 budget raise
	// and the v0.11.0-beta.4 source 0fec159ed0. The generated set measures 432,022 B with the module-pinned
	// Go 1.27.1 on both the macOS CLI/Web release runner (run 47868293557, job 146805189808:
	// "generated runtime packages are 432022 bytes, over the budget of 431991") and a Linux host at origin/main
	// 23ecf0c892 (the five later commits do not touch integrations/). Raise the budget by the measured 31 B rather
	// than weakening the gate (#25523).
	// The v0.12.0 stable CLI/Web run 47951550686 (dispatched from 09376629b9, job 147090659311, step 8) failed at
	// 433,177 B against this 432,022 ceiling. The growth is the #25622 runtime wave (commit a0b3263af1,
	// "fix(update,nodeupdate,devices): reject node binaries built without embedded runtime packages"): it adds the
	// new integrations/runtime-sdk/lib/powershell.js PowerShell 7 helper (+51 lines) with its test and a
	// package.js entry, plus small Antigravity runtime.js and dsh/companion.mjs additions. The same deterministic
	// measurement reproduces at 433,177 B on a Linux host with the module-pinned Go 1.27.1 (GOTOOLCHAIN=auto) at
	// the budget branch base 5022dee5db (current origin/main); the macOS release runner reported the identical
	// number. Raise the budget by the measured 1,155 B rather than weakening the gate (#25683).
	// Skipping content-search tool (Grep/grep_search/ripgrep) regex `pattern` in the Inbox path-glob check
	// (antigravity/lib/inbox-policy.js isContentSearchTool; #25728) adds 121 B (433,177 B -> 433,298 B).
	// Classifying Antigravity `Verification Required` streamed/native errors, preserving owner `prompt_notice.error`
	// across intermediate tool calls in `map.js`/`transcriptStateEvidence`, and rotating stale ACP workers on
	// `Verification Required` in `runtime.js` (issue #25726) adds 393 B (433,298 B -> 433,691 B).
	// Gating refreshUsageWindows and launchers.check quota refresh on isNativeOAuthChannel in
	// antigravity/lib/runtime.js (#25755) adds 19 B (433,691 B -> 433,710 B).
	// Enforcing Agy declaration budgets and #10756 meta-tool protection in folded mode (`mcp-proxy.mjs`), merging
	// proxy-hidden core tools into `persona_tools_search`, and rewriting `persona_tool_call` for withheld core tools
	// to direct upstream `tools/call` (issue #25770) adds 1,742 B (433,710 B -> 435,452 B).
	// Pi model listing and thinking-level switching in `integrations/pi/lib/pi.js` (#25768, landed before #25788)
	// plus cutting over queued/exited assistant ACP workers on runtime.binary_update and avoiding old-binary respawn
	// in recycleStale (`antigravity/lib/runtime.js`, #25794, +20 B) bring the measured total to 436,988 B.
	// Eliminating Antigravity `output.txt` sync `statSync` storms via deferred window-only async hydration and an
	// independent bounded `extOutputSizeCache`, plus breaking multi-session >64 MiB / >256 MiB LRU cache thrashing
	// with incremental tail-window delta cursors (`rollingTails`, `listedIncStates`, and `turn.exportCursor` in
	// `antigravity/lib/{map,runtime,desktop}.js`) adds 16,242 B (436,988 B -> 453,230 B, measured with Go 1.27.1).
	// Clearing cached usage windows on account switch and discarding stale-account usage responses in
	// `antigravity/lib/runtime.js` (#25962) adds 185 B (453,230 B -> 453,415 B).
	// Unwrapping Antigravity lazy-loaded `call_mcp_tool` / `default_api:call_mcp_tool` and folded `persona_call` /
	// `persona_tool_call` calls for exact `ServerName === "persona"` with fail-closed Inbox/Guest auto-allow gates,
	// prototype/own-property guards, envelope-smuggling checks, and dual-name/dual-container conflict handling
	// (`antigravity/lib/{map,inbox-policy}.js`, #26003) adds 1,209 B (453,415 B -> 454,624 B, measured with Go 1.27.1).
	// Auto-allowing attested Antigravity Inbox reads/greps of a session's own `.system_generated/steps/<N>/` outputs
	// and media via `allow_once` only (`isInboxOwnStepsReadAllowed` with fail-closed structured-name, prototype/own-prop,
	// non-read-key, expanded path-key, absolute/trimmed path, and strict field/location checks in
	// `antigravity/lib/{inbox-policy,runtime}.js`) adds 1,007 B (454,624 B -> 455,631 B, measured with Go 1.27.1).
	// Clearing model-discovery backoffs, channel catalogs, and the 24h `usage --json` blacklist on
	// `runtime.binary_update` in `antigravity/lib/runtime.js` (#26007) adds 127 B (455,631 B -> 455,758 B).
	// Accepting `agy 1.5.26` nameless `kind:"read"` `"Read <target>"` titles, cwd-relative `"File ..."` titles,
	// strict `rawToolCall.args` & non-empty raw-path checks, path-like `"Read <path>"` hard-deny extraction,
	// and bidirectional symlinked `$HOME` / `policyDir` / `brain` resolution in `antigravity/lib/inbox-policy.js`
	// adds 1,053 B (455,758 B -> 456,811 B, measured with Go 1.27.1).
	// Auto-allowing strictly scoped `mcp/persona/*.json` and `instructions.md` schema reads for attested Inbox and
	// Guest sessions (with `launchCwd`-relative title resolution across variable-depth symlinks, non-symlink
	// direct-child/allowlist checks, shared strict scoped-read validation, and Inbox `settings.json` forward-hardening
	// in `antigravity/lib/{inbox-policy,runtime}.js`) adds 3,048 B (456,811 B -> 459,859 B, measured with Go 1.27.1).
	// Capping `page(turns > 0)` at `maxItems` and avoiding double `light()` `Buffer.from` allocations in
	// `runtime-sdk/lib/items.js`, deduplicating identical `runtime.sessions` payloads in `runtime-sdk/lib/runtime.js`,
	// serving automated and `before_seq > 1` tail reads from `coldTailPage`/`rollingTails` with accurate
	// `windowBaseItems` byte accounting, protecting small-file cache quotas without count lockout or tier inversion
	// and serializing >16 MiB parses in `antigravity/lib/map.js`, incrementally caching cold `brain/` candidate stats,
	// coalescing `summaryStamp` stats, and stopping `summary_behind` flip-flops in
	// `antigravity/lib/{runtime,summary-db,cold-history}.js` adds 3,637 B (459,859 B -> 463,496 B, measured with Go 1.27.1).
	// Refreshing `invokedSubagents` on successful post-restart `send_message` (and `@children` broadcast, including
	// partial delivery failure tails) wakes to verified direct child subagents tracked chronologically (with
	// `pendingSends` promotion) across single/batch `invoke_subagent` receipts, `manage_subagents(list/kill/kill_all)`
	// (including headered, spilled `output.txt` overflow preview, and truncated list outputs), and server restart
	// notices (`antigravity/lib/{background,runtime}.js`) adds 1,068 B (463,496 B -> 464,564 B, measured with Go 1.27.1).
	// Keeping parked supervision intact across idle /compact and tracking delivery PRs through plain Worker replies
	// (#26376, merge b0a04c81d7, closes #26344) extends the Antigravity session-row/report path in
	// `antigravity/lib/runtime.js` with the standalone-compaction maintenance state and verified delivery-link
	// fields (+6/-2 net lines; its compact.test.js change is a test file and is not packed). Measured in clean
	// detached worktrees with Go 1.27.1: the #26376 parent 5653597612 is exactly 464,564 B (PASS), the #26376
	// merge b0a04c81d7 is 464,643 B (over 464,564), and current main ecdaa48ac4 reproduces 464,643 B; the budget
	// test file itself is unchanged in the interval and no other integrations/ packed file changed. Raise by the
	// measured 79 B rather than weakening the gate (issue #26412).
	// Prioritizing core leader supervision tools under the 26 KB folded-mode budget, validating wrongly nested
	// top-level envelopes, forwarding `persona_call({query})`, and compacting default query search replies to <= 8 KiB
	// in `integrations/antigravity/mcp-proxy.mjs` (#26405) adds 1,017 B (464,643 B -> 465,660 B, measured with Go 1.27.1).
	// Classifying Antigravity HTTP 503 / "No capacity" errors as `turn_error_kind: "transient"` with
	// `turn_error_code: "capacity_unavailable"` in `integrations/antigravity/lib/errors.js` (#26409) adds 26 B
	// (465,660 B -> 465,686 B).
	// Versioning supervision policy metadata (`.policy-meta.json`), refreshing stale templates on `!hasPolicy`
	// resume while preserving direction notes, and startup/periodic orphan policy directory GC in
	// `integrations/antigravity/lib/{policy,runtime}.js` (#26423) was first accounted as +2,204 B
	// (465,686 B -> 467,890 B). That accounting omitted the already-merged #26520 growth below, and its
	// increment against the actual #26520-inclusive tree measures 2,206 B.
	// Scoped Persona tools (`web_publish`) for Antigravity Desktop conversations (#26520, merge 9ffa38e8)
	// extends `integrations/antigravity/lib/desktop.js` (+243 lines) and
	// `integrations/runtime-sdk/lib/runtime.js` (+39 lines; the added test files are not packed) by a measured
	// 3,036 B (465,686 B -> 468,722 B, clean detached worktree, Go 1.27.1); the releasecheck-only gate did not
	// run in ordinary PR CI so the ceiling was not moved in that PR.
	// Correcting the chain to the measured generated size at the 2026-12-09 beta.10 preflight source
	// (622cc99fa7, reproduced at main e263c54547): 468,722 B + 2,206 B = 470,928 B. Raise by the measured
	// amount rather than weakening the gate (issue #26590).
	// Clearing stale archivedIds in `integrations/antigravity/lib/desktop.js` when conversations are unarchived
	// directly in Antigravity Desktop (#26705) adds 91 B (470,928 B -> 471,019 B).
	// Throttling repeated/oscillating `summary_behind` unknown-status log churn, coalescing concurrent
	// `createColdStartGate()` waits onto a single-flight window with adaptive cooldown backoff and busy-source
	// reporting, attributing ACP `SIGTERM`/exit logs with explicit teardown reasons, and adding UTC RFC3339
	// timestamps to `companion.mjs` (`antigravity/{companion.mjs,lib/{acp,runtime,start-gate}.js}`, #26408)
	// adds 1,381 B (471,019 B -> 472,400 B, measured with Go 1.27.1).
	// Settling stale native-working summaries in `integrations/antigravity/lib/runtime.js` when `session.interrupt`
	// runs with no active turn adds 41 B (472,400 B -> 472,441 B).
	// Tail-preserving read modes and task-boundary rotation in `integrations/antigravity/mcp-proxy.mjs` (#26505,
	// commit 3280b58fb3) added 1,468 B without raising the budget (main a360c05565 measures 473,909 B).
	// Reconciling Antigravity background-only server restart notices while preserving auto-resumed subagents in
	// `integrations/antigravity/lib/background.js` (#26753) adds 55 B (473,909 B -> 473,964 B).
	// Aligning Antigravity ACP background task liveness with ACP process lifetime and session load boundaries
	// (`integrations/antigravity/lib/{acp,background,runtime}.js`, #17132) adds 624 B (473,964 B -> 474,588 B).
	// Scaling Antigravity companion huge active sessions — O(1) sampled interior anchor verification with
	// cross-cursor verification sharing, 16 MiB Never-Drop rolling tails with single-pass slideBy and
	// turn-aware lightweight coldHistory, sparse step checkpoint byte-slice paging with 2-slot paging leases,
	// 4-tier priority queue, and incremental navHighlightIndex for compact user_inputs/highlights
	// (`antigravity/lib/{cold-history,map,runtime}.js`) — adds 16,540 B (474,588 B -> 491,128 B, measured
	// with Go 1.27.1).
	// Tracking the actual ACP child in `ensureSessionLoaded`, fencing MCP preload retries with `expectedProc`,
	// and honoring `AbortSignal` in `usageCli` (`integrations/antigravity/lib/acp.js`, #26884) adds 46 B
	// (491,128 B -> 491,174 B).
	// Keeping the former product name's file tag and MCP server in the compatibility files (#26967) exports
	// the shared `fileTagPattern` literal in `integrations/antigravity/lib/compat.js` and builds the nav-index
	// regex from it in `integrations/antigravity/lib/runtime.js`; the packed regular files grow 79 B
	// (491,174 B -> 491,253 B, measured with Go 1.27.1; issue #26976).
	// Auto-allowing Inbox reads of persona data and installed skills for Antigravity (#26947, merged via
	// #26958) adds the `isInboxKnowledgeReadAllowed` predicate plus its scoped-root helpers to the packed
	// inbox-policy/runtime ESM; the measured packed total grows 556 B
	// (491,253 B -> 491,809 B, Go 1.27.1 at c4b7761c9c). The ARK review on #26958 flagged the missing
	// ceiling raise as its one non-blocking finding.
	// Excluding Antigravity built-in subagents inside assistant directories from assistant classification and
	// reporting is_subagent/parent_session_id in listSessions/listHistory adds 381 B (491,809 B -> 492,190 B,
	// measured with Go 1.27.1).
	// Rolling back permission mode, effort, and failed model restores consistently in `applySessionOptions`
	// and clearing stale `appliedModel` before reverting an effort-triggered family switch
	// (`integrations/antigravity/lib/runtime.js`, #27068) adds 346 B (492,190 B -> 492,536 B).
	// Handling shell redirections in `matchShellGate` (`integrations/runtime-sdk/lib/shell-gates.js`, #27154)
	// adds 374 B (492,536 B -> 492,910 B, measured with Go 1.27.1).
	// Fast-failing unreadable Antigravity sessions with `retryable: false` (including pre-spawn `sendTurn`
	// fast-fail with direct self-heal, post-`loadSession` `resumed` guard, and `discardPending`/`deferredStarts`
	// cleanup), retiring dedicated assistant/inbox ACP workers on `session_unreadable`, excluding empty/0-step
	// DB-less zombies, protecting active loaded `session.start` and fresh external sessions, and marking
	// historical DB-less transcripts read-only with cached `conversations/` detection in
	// `integrations/antigravity/lib/runtime.js` adds 1,320 B (492,910 B -> 494,230 B, measured with Go 1.27.1).
	// Packed runtime drift after the #27161 accounting (opencode supervision
	// hardening #27265 and the shell-gates/grok/opencode fixes) nets +293 B
	// (494,230 B -> 494,523 B, Go 1.27.1 at c8ed6fc72e; issue #27219).
	// Subsequent runtime fixes on main (#27307, #27334, #27361, #27368, #27383, #27403, #27426)
	// brought main to 494,855 B (+332 B at c27b0529e1); filtering deleted/probe conversations,
	// deduplicating mixed-case UUIDs, and preserving sessionMeta.cwd for recentlyCreated rows in
	// Desktop listHistory (`integrations/antigravity/lib/desktop.js`, #27476) adds 124 B
	// (494,855 B -> 494,979 B).
	// Subsequent runtime fixes on main (#27477, #27495) brought main to 495,082 B (+103 B at 9ac1811c2f);
	// clearing stale effort on `applySessionOptions` orchestrator rollback when the session had no prior
	// effort (`integrations/antigravity/lib/runtime.js`, #27538) adds 21 B (495,082 B -> 495,103 B).
	// Exact-tip measurement at e86f54a5b3 (the tip immediately after the 495,103 accounting
	// landed): packed runtime packages measure 495,410 B, i.e. +307 B of concurrent runtime
	// drift merged in the same minute window that the prior accounting could not see on its
	// measurement base (Go 1.27.1, releasecheck tag). Issue #27219.
	// Preserving persisted explicit session models across companion restarts on Antigravity fork
	// and clearing them on rejected-model fallback (`integrations/antigravity/lib/runtime.js`,
	// #27631) adds 76 B packed (495,410 B -> 495,486 B at f35961279e).
	// Subsequent runtime-sdk fixes on main (#27700, #27759) brought main to 496,545 B (+1,059 B
	// at 896a445482); deferring local Antigravity rewind state teardown until RevertToCascadeStep
	// succeeds (`integrations/antigravity/lib/runtime.js`, #27879) adds 8 B packed (496,545 B ->
	// 496,553 B).
	// Marking Antigravity CLI listHistory incomplete on summary DB failure and filtering deleted
	// persona-check probes, unowned internal stubs, and unowned print-mode one-shots
	// (`integrations/antigravity/lib/runtime.js`, #27965) adds 125 B packed (496,553 B -> 496,678 B).
	// Syncing active turn steer options on mid-turn session.modes updates
	// (`integrations/antigravity/lib/runtime.js`, #27990) adds 181 B packed (496,678 B -> 496,859 B).
	// Advertising fork: false for Antigravity Guest and Inbox sessions
	// (`integrations/antigravity/lib/runtime.js`, #28011) adds 3 B packed (496,859 B -> 496,862 B).
	// Honoring follow-up send model/effort overrides, canonicalizing mixed-case UUIDs in listSessions,
	// and clearing archive caches/waiting asks (`integrations/antigravity/lib/desktop.js`, #28020)
	// adds 381 B packed (496,862 B -> 497,243 B).
	// Canonicalizing mixed-case hub conversation IDs across Desktop start/listHistory/rename/unarchive
	// and GetConversation exclusion probes (`integrations/antigravity/lib/desktop.js`, #28049)
	// adds 47 B packed (497,243 B -> 497,290 B).
	// Preserving Desktop hub cascadeId casing across send/interrupt/waiting/resolveCall, persisting
	// initial send model overrides, and canonicalizing disk brain IDs in listHistory
	// (`integrations/antigravity/lib/desktop.js`, #28090) adds 305 B packed (497,290 B -> 497,595 B).
	// Aborting active cold-start gate flights on reset(), guarding omitted signal, and clearing cached
	// printMode on summary DB reopen/invalidate (`integrations/antigravity/src/{start-gate,summary-db}.ts`, #28202)
	// adds 23 B packed (497,595 B -> 497,618 B).
	// Retaining both model name and baseModelId in gatewayModelNames and trimming
	// whitespace-only fallback env vars in proxyUrlFor adds 32 B packed
	// (497,618 B -> 497,650 B).
	// Keeping a transient node/hub or runtime-update failure distinct from a dismissed permission ask, and answering
	// ACP with an error instead of a cancellation (`integrations/runtime-sdk/lib/runtime.js`,
	// `integrations/antigravity/lib/runtime.js`, #28359) adds 375 B packed (497,650 B -> 498,025 B).
	// Settling an Antigravity /compact turn's compaction at its exported checkpoint, and steering queued and new
	// messages into a /compact turn agy keeps working in afterwards (`integrations/antigravity/lib/runtime.js`,
	// #28400), adds 705 B packed (498,025 B -> 498,730 B, measured at 2f23e692a9).
	// Writing that code in the file's compact style, with its explanation moved to docs/integrations/runtimes.md, and
	// removing two functions nothing calls (`extractPermissionPaths` in `lib/inbox-policy.js`, `stepsPrefixMatches` in
	// `lib/map.js`) take 391 B back (498,730 B -> 498,339 B, measured at 7428bff835).
	// Guarding concurrent refreshWaiting asks/clearWaiting races in `integrations/antigravity/lib/desktop.js` and
	// `createCompatProbe` observe/reset generation races in `integrations/antigravity/lib/probe.js` (#28498)
	// adds 254 B packed (498,339 B -> 498,593 B).
	// Pairing out-of-order parallel GENERIC tool and plan results by step_index in `integrations/antigravity/lib/map.js`
	// (#28668) adds 226 B packed (498,593 B -> 498,819 B).
	// Aborting in-flight refreshWaiting queries on offline and removed Desktop sessions in
	// `integrations/antigravity/lib/desktop.js` (#28698) adds 34 B packed (498,819 B -> 498,853 B).
	// Looping readSync across short reads in `integrations/antigravity/lib/media-guard.js` (#28767)
	// adds 50 B packed (498,853 B -> 498,903 B).
	// Packing runtime packages without their JavaScript comments (`jscomments.go`, #28442) brings them from 498,877 B
	// to 437,677 B (Go 1.27.3, after merging 6c5e4e8bc5). This lowers the budget; it does not loosen it: 440,000 B is
	// 58,903 B under the 498,903 B before it and leaves 2,323 B (about 0.5 %) for toolchain drift and concurrent merges.
	// Skipping text-edit Target snippet keys in Inbox path checks in `integrations/antigravity/lib/inbox-policy.js`
	// (#29182) adds 112 B packed (439,999 B -> 440,111 B).
	// Embedding persona-kiro-runtime so the node can supervise the Kiro CLI companion when kiro-cli is installed
	// (#28619: kiro/package.json, companion.mjs and lib/*.js, without tests or the README; the shared runtime-sdk blob
	// is reused) adds 12,663 B packed, with comments stripped (440,111 B -> 452,774 B, measured after merging
	// e29baf8074). The node starts this companion itself, as it does opencode's, so its code has to ship.
	// The OpenCode 2.x ACP startup/permission-ask fix (#29327) grows the packed acp.js and companion.js lib files
	// (its test files are not packed) by 774 B (452,774 B -> 453,548 B), measured at main tip 365fe8f78a with the
	// releasecheck tag and the module-pinned Go toolchain (issue #29350).
	// Main at 296342a39 measured 453,936 B after later runtime merges, and #29416 adds 58 B. Preserving a
	// current_mode_update observed during an explicit set_mode request adds 95 B packed; the union measures
	// 454,089 B after merging main b71868653. Raise the ceiling to that size rather than weakening the check.
	// Counting a Swarm coordinator's running workers as live work for the agy prompt watchdog and the stalled-worker
	// replacement in `integrations/antigravity/lib/runtime.js` (#29258) adds 441 B packed (454,089 B -> 454,530 B),
	// measured after merging main 0ec0fb6d02.
	// Adding strict `isInboxPersonaMcpEnvelope` verification with three-channel (`rawInput`/`input`/`args`) parity
	// in `integrations/antigravity/lib/{inbox-policy,runtime}.js` (preventing Inbox `bypassPermissions` from
	// misclassifying verified Persona MCP envelopes as shell commands on `kind: "execute"` while validating
	// `agy 1.5.29` `toolCall.args` consistently across Inbox and Guest gates) measures 454,907 B packed on main
	// b9c15936bd (+404 B over clean base 454,503 B; +377 B over the 454,530 B ceiling, Go 1.27.1).
	// Distinguishing the same-value set_mode acknowledgement echo from a differing native mode update and keeping
	// the requested explicit mode across a real drift in `integrations/antigravity/lib/runtime.js` (regression of
	// #29431) adds 101 B packed on clean main 99e83f91dc (454,826 B -> 454,927 B, Go 1.27.1). The previous ceiling
	// had 81 B of headroom, so raise it by the measured 20 B rather than weakening the check.
	// Profile-scoped Antigravity OAuth recovery and conversation indexes add 3,556 B
	// (454,923 B -> 458,479 B, measured with Go 1.27.1); follow-up multi-account profile
	// metadata and cooldown wiring adds 129 B (458,479 B -> 458,608 B, measured on CI Go 1.27.1).
	// Antigravity account-bound resumes and profile worker draining add 1,030 B (459,638 B with Go 1.27.1).
	// Refreshing idle dedicated assistant ACP workers on assistant env changes (with canonical env normalization,
	// monotonic pending-env ordering across busy/protected/steered turns, and fresh token checks for attested
	// inbox/guest workers) in `integrations/antigravity/lib/runtime.js` adds 861 B packed on clean main de8e09b501
	// (454,923 B -> 455,784 B, +857 B over the 454,927 B ceiling, Go 1.27.1).
	// Combining managed profiles with assistant environment refresh and cross-workspace quota reads
	// adds 907 B over the profile build (459,638 B -> 460,545 B, Go 1.27.1).
	// Letting main chats and direction leaders run on OpenCode 2.x with task follow-up (#30545: the 2.x probe, the
	// rotate channel with its persisted native-session chain and merged transcripts in `opencode/lib/{supervision,
	// companion}.js`, and the supervision_policy_rotates cap and context_reset passthrough in runtime-sdk) adds
	// 2,553 B packed (460,545 B -> 463,098 B, measured by the releasecheck job on PR #30546 head 321ab734d4).
	// Reporting Antigravity's observed effective mode (`mode_info.mode`) as an additive `observed_mode` runtime row
	// field for drift observation adds 13 B packed on clean main e4a55cdc24 (463,098 B -> 463,111 B, Go 1.27.1).
	// Kiro per-turn credit notices and subscription usage windows (`integrations/kiro/lib/runtime.js`, `items.js`,
	// `acp.js` and the new `usage.js`) add 2,493 B packed (463,111 B -> 465,604 B, measured on 0228ac340).
	// Running the Persona assistant on Kiro (`integrations/kiro/lib/assistant.js`, with `runtime.js`, `identity.js` and
	// `items.js`) adds 3,526 B packed (465,604 B -> 469,130 B, measured on 23070c4ab).
	// Follow-ups to the #30765 and #30808 reviews and a self-review of the Kiro assistant
	// (`integrations/kiro/lib/items.js`, `assistant.js`, `runtime.js`) adds 122 B packed (469,130 B -> 469,252 B,
	// measured on ba8357e9a).
	// Detecting Antigravity workflow and parallel subagent trajectories via raw_summary parent/root lineage,
	// parent invoke_subagent/manage_subagents receipts, and cold-start transcript head fallback in
	// `integrations/antigravity/{src/summary-db.ts,lib/{summary-db,background,runtime}.js}` adds 1,164 B packed
	// (469,252 B -> 470,416 B, measured with Go 1.27.1 on upstream/main ce6ae5e448).
	// Checking only the 12-byte image magic header before reading the full file in
	// `integrations/antigravity/lib/media-guard.js` adds 157 B packed (470,416 B -> 470,573 B, measured on 1938d50c0a).
	// Preserving prior lastText across standalone /compact post-checkpoint PLANNER_RESPONSE steps in
	// `integrations/antigravity/lib/map.js` (#30951) adds 82 B packed (470,573 B -> 470,655 B, measured on
	// 87ac53e553 with Go 1.27.1).
	// Checking an Antigravity launcher can resume the existing session before saving a switch (#31035)
	// and routing a return to the native channel in antigravity and runtime-sdk add 326 B packed
	// (470,655 B on 5d0251151a to 470,981 B on 13c3468337, measured with Go 1.27.1).
	// Separating silent Antigravity checkpoint notifications from prompt settlement (#31119) in
	// antigravity and runtime-sdk adds 86 B packed (470,981 B to 471,067 B with Go 1.27.1).
	// Supporting OpenCode 2.x `opencode api model.list` fallback with allowlisted metadata extraction and
	// ACP `effort`/`thought_level` option parsing in `integrations/opencode/lib/{models,companion}.js` (#31226)
	// adds 613 B packed (471,067 B to 471,680 B, measured on upstream/main 8db61337cd).
	// Keeping acknowledged Antigravity follow-ups across companion restarts (#17774), including the
	// shared runtime-sdk queue journal, adds 4,315 B packed (471,680 B on 7aba74b4e7 to 475,995 B
	// on 3bdc9fdd2a, measured with Go 1.27.1).
	// Handing agy's ACP-reported version to the Antigravity MCP proxy (`PERSONA_AGY_VERSION`, `lib/acp.js`) and the
	// proxy's check that keeps the whole folded tool list for agy 1.5.26 and later (`mcp-proxy.mjs`, #31520) add
	// 167 B packed (475,995 B on main d4e5e00bd6 to 476,162 B); the owner approved this raise on 2026-12-14.
	// Lowering a read tool's max_bytes above the Antigravity MCP proxy's result cap before forwarding, and starting the
	// result with a note saying so (`mcp-proxy.mjs`, #31561), adds 329 B packed (476,162 B on main 5046a376b8 to
	// 476,491 B, measured with Go 1.27.1).
	// Supporting unprivileged Windows directory junctions in `installCurrent` and `currentHash`
	// (`integrations/runtime-sdk/lib/package.js`, #31702) adds 154 B packed (477,004 B on main 8b8bb55c07 to
	// 477,158 B, measured with Go 1.27.1).
	// #31689 had grown the packages 513 B past the 476,491 B budget (476,491 B on bf9033d9f5 to 477,004 B on
	// 079e00e077), and the 477,158 B above counted those 513 B in. Building `integrations/antigravity/lib/provider.js`
	// minified from `src/provider.js` (#31729) takes the packages to 476,276 B, so the budget comes back to 476,491 B
	// plus the 154 B of the Windows junction change above (#31711), without #31689's 513 B: 476,645 B, 369 B above the
	// measured size (Go 1.27.3).
	// Subsequent Antigravity changes on main (087d293b2d) measured 476,853 B; surfacing OpenCode 2.x background shell
	// jobs from the `job` table and refreshing on job/shell events (`integrations/opencode/lib/{map,opencode,companion}.js`,
	// #32087) adds 1,482 B packed (476,853 B -> 478,335 B, Go 1.27.3).
	// Per-conversation cumulative image payload budget in `integrations/antigravity/{src,lib}/media-guard.js` and
	// compaction/rewind budget reset in `integrations/antigravity/lib/runtime.js` (#31201) add 861 B packed over
	// origin/main (477,858 B on 0d78e40f -> 478,719 B, Go 1.27.4).
	// #32317 (replace an agy process whose start directory was deleted; `integrations/antigravity/src/acp.js` ->
	// `lib/acp.js`) and #32094 landed as squashes 15 s apart and both edit the same packed module. Measured separately
	// each PR was green: #32317 alone moves 477,858 B on 4a37d7df to 478,116 B on f12ffc1 (+258 B, Go 1.27.1), and
	// #32094's CI merge-ref ffbc41f7 measured exactly 478,719 B against its own ceiling. The combined main tree
	// (c5fb8c92) measures 478,966 B, i.e. +247 B over the 478,719 ceiling once gzip-window reuse and archive ordering
	// are shared; go1.27.1 (the pinned toolchain), go1.27.3 and go1.27.4 all report 478,966 B. Issue #32349 carries
	// the accounting; this is the exact measured size, not a headroom raise.
	// Recognizing agy 1.5.31 unified OAuth token files (`antigravity-oauth-token-unified` +
	// `antigravity-oauth-token-unified-session`) in `integrations/antigravity/{src/sign-in.ts,lib/sign-in.js,lib/inbox-policy.js}`
	// (#32446) adds 137 B packed (478,966 B -> 479,103 B, measured on d7c198e301 with Go 1.27.1).
	// Awaiting an in-flight update and waking the idle-wait timer in `createLoader().stop()`
	// (`integrations/runtime-sdk/lib/loader.js`, #32543) adds 86 B packed (478,966 B on main 70ef752de1 to
	// 479,052 B, measured with Go 1.27.1).
	// The merge keeps both raises in separate packed parts: #32446 only repacks the antigravity directory part
	// and #32543 only the runtime-sdk directory part, and `byDirectory`/`pack` writes each directory as its own
	// gzip stream, so the two measured deltas add exactly (478,966 + 137 + 86 = 479,189 B); the fixed-length
	// 16-char part hashes leave index.json the same size. This is the exact combined ceiling, not a headroom raise.
	// Antigravity ACP failure diagnostics and bounded session recovery add 1,863 B on top of 479,189 B.
	// The generated archives measure 481,052 B with the pinned toolchain.
	// Extending `integrations/antigravity/{src,lib}/media-guard.js` to budget mixed inline media (QuickTime/MP4/WebM/
	// audio/PDF alongside images), classifying `mediaresolve: request inline media budget exceeded` as non-transient
	// `media_budget_exceeded` in `integrations/antigravity/{src,lib}/errors.js` and `lib/map.js`, and retaining
	// completed live tool steps on failed turns in `integrations/antigravity/lib/runtime.js` (#32515) add 982 B
	// packed over origin/main (481,052 B on ba6f25deb5 -> 482,034 B, exact measured size).
	// A person's Stop acknowledged before the turn ends: the Antigravity runtime's two-phase interrupt, its cancelled
	// settle fence, the zero-drain cancel path in prompt-session, and the runtime-sdk forwarding state "cancelling"
	// add 62 B packed (482,034 B -> 482,096 B, measured with Go 1.27.4 rather than weakening the gate).
	// Implementing OpenCode companion `driver.check` (`launchers.check`) and graceful ACP effort/variant fallback
	// in `integrations/opencode/lib/companion.js` (#32795) adds 3,289 B packed (482,096 B -> 485,385 B, exact measured size).
	// Persisting Antigravity turn completion after context compaction and starting fresh continuation turns
	// (`integrations/antigravity/lib/{runtime,prompt-session,turn-lifecycle,work-progress}.js`) adds 517 B packed
	// (485,352 B on current main -> 485,869 B, exact measured size; main had only 33 B of headroom). This is runtime
	// code the bridge needs, so raise to the measured size rather than weakening the gate.
	// Separating trailing Antigravity snapshot resources with a newline (`antigravity/src/prompt-session.ts`,
	// `antigravity/lib/prompt-order.js`), O(n log n) paragraph-boundary and quote-aware linear-time tag/view-errors
	// stripping with single-pass leading close-tag consumption, strict balanced compaction-recovery parsing, and
	// faithful HEAD^ legacy migration (`runtime-sdk/lib/compat.js`, `antigravity/lib/map.js`,
	// `antigravity/src/prompt-session.ts`), unified whole-step media verification (`resolveStepMedia`) with
	// validated dual compact/full queue echo digests, textDigest/mediaDigests backfill, transient media read retry
	// backoff, same-pass path signature conflict detection, receipt-preserving clear(), tracked-file cache
	// invalidation, dedicated mediaProjectionHandoffs watched-session updates/unwatch cleanup, and receipt
	// amendment (`runtime-sdk/lib/queue-journal.js`, `antigravity/src/{media,queued-inputs}.ts`,
	// `antigravity/lib/runtime.js`), and `content-v4` history version bumps (`antigravity/lib/{runtime,desktop}.js`;
	// #32429) bring the packed size on origin/main cae031f065 (including #32936, #32957, #32955, #33005, and #33049)
	// to 498,636 B (+12,767 B over the 485,869 B ceiling, measured with go1.27.4; exact measured size).
	// Keeping OpenCode companion live sessions on a monotonic seq and stable per-session live generation across
	// multi-turn v2 SQLite updates and rotated chains (`integrations/opencode/lib/companion.js`, #33203) adds 683 B
	// packed (498,636 B -> 499,319 B, exact measured size).
	// Tracking a consistent chain-wide revert key across rotated native segments and preserving cached live items
	// when a transient DB read fails on liveMode=false (`integrations/opencode/lib/companion.js`, #33217) adds 30 B
	// packed (499,319 B -> 499,349 B, exact measured size).
	// Handling `/compact` commands as compaction notices without skewing `userInputCount` and aligning OpenCode
	// v1/v2 compaction records and ACP `opencode/compaction` updates to the standard divider contract
	// (`integrations/opencode/lib/{companion,map}.js`, #33226) adds 710 B packed (499,349 B -> 500,059 B, exact
	// measured size).
	// Distinguishing transient SQLite read failures from legitimately missing unflushed non-root segments across
	// rotated OpenCode session chains (`integrations/opencode/lib/companion.js`, #33283) adds 208 B packed
	// (500,059 B -> 500,267 B, exact measured size).
	// Distinguishing aborted SQLite chain reads and non-ENOENT DB open failures from genuine session absence on
	// uncached OpenCode cold reads (`integrations/opencode/lib/companion.js`, #33315) adds 296 B packed
	// (500,267 B -> 500,563 B, exact measured size).
	// Persisting Antigravity stale-working step marks and crashed-turn owner PIDs, marking lagging non-idle native
	// summaries when a turn settles, and recovering abandoned quiet native-working rows across companion restarts
	// while keeping live owner/child turns protected (`integrations/antigravity/src/work-progress.ts`,
	// `integrations/antigravity/lib/{work-progress,runtime}.js`) add 1,039 B packed over origin/main
	// (500,563 B -> 501,602 B, exact measured size).
	// Listing pinned assistant conversations on top of the agy companion's 14-day / 80-session window instead of
	// inside it, so they cannot leave ordinary coding sessions no place (`integrations/antigravity/lib/runtime.js`,
	// #33405), adds 28 B packed (501,602 B -> 501,630 B, exact measured size).
	// Matching compact Antigravity replies without the marker's synthetic newlines (#33494) saves 2 B packed
	// in integrations/antigravity/lib/turn-lifecycle.js (501,630 B on f14085cb8f -> 501,628 B, Go 1.27.3).
	// Persisting Antigravity prompt failure notices to a bounded atomic receipt, reloading them across restarts, and
	// emitting them at the tail of their turn (`integrations/antigravity/src/prompt-notice.ts`,
	// `integrations/antigravity/lib/{prompt-notice,map,runtime}.js`) and mapping PLANNER_RESPONSE errors in map.js add
	// 2,090 B packed (501,628 B -> 503,718 B, exact measured size with Go 1.27.4).
	// Extracting ExitPlanMode plan text from edit_file Replacement/Edits, multi_replace_file_content
	// ReplacementChunks, and ArtifactMetadata.Summary in `integrations/antigravity/lib/map.js` (#33608) adds 180 B
	// packed (503,718 B -> 503,898 B, exact measured size with Go 1.27.4).
	// Reconciling stale OpenCode 2.x running background shell jobs via DB settlement proof, framed opencode-pty pipe
	// probing, cross-platform PID liveness, and ACP/server process lifecycle boundaries
	// (`integrations/opencode/{index.js,lib/{acp,companion,db,map,opencode}.js}`, #33603) adds 3,820 B packed
	// (503,718 B -> 507,538 B, exact measured size).
	// Re-checking head() after expiring an incompatible queue head in `integrations/antigravity/src/prompt-session.ts`
	// (`lib/prompt-session.js`, #33670) adds 2 B packed (507,718 B -> 507,720 B, exact measured size with Go 1.27.4).
	// Bounding foreground latency: waiting a bounded native-error window in Antigravity prepareTranscript and
	// preempting lower-priority huge transcript reads for foreground reads (`integrations/antigravity/lib/{runtime,map}.js`)
	// add 401 B packed (507,720 B -> 508,121 B, exact measured size with Go 1.27.4).
	// Normalizing CORTEX_STEP_STATUS_* failure/cancelled statuses in `integrations/antigravity/src/{live-tps,prompt-session,queued-inputs}.ts`
	// (`lib/{live-tps,prompt-session,queued-inputs}.js`, #33696) adds 58 B packed (508,121 B -> 508,179 B, exact measured size with Go 1.27.4).
	// Scanning column-0 multi-line JSON objects in `integrations/antigravity/src/usage.ts` (`lib/usage.js`, #33722)
	// adds 235 B packed (508,179 B -> 508,414 B, exact measured size with Go 1.27.4).
	// Flag a warm Antigravity worker whose reconnect receipt never confirms the Persona tools so the existing idle
	// worker replacement path recycles it once busy work is clear (#33248): acp.js stale marker/hook plus the
	// runtime.js staleReason branch add 166 B packed on top of the latest main tree
	// (508,414 B -> 508,580 B, exact measured size).
	// Keeping listedIncStates and live.listedExportCache O(delta) with compact bgSteps folding and
	// settledTurns reclamation, routing background transcript scans at low priority with foreground queueCheck
	// promotion, removing sync >16 MiB reads from reaper/poll timers while carrying rollingTails across turn
	// starts, and scoping summary-db invalidation and dormant listDays lookups
	// (`integrations/antigravity/src/{summary-db,work-progress,queued-inputs,turn-lifecycle}.ts`,
	// `integrations/antigravity/lib/{runtime,summary-db,work-progress,queued-inputs,turn-lifecycle}.js`) adds
	// 8,088 B packed over origin/main (508,580 B -> 516,668 B, exact measured size).
	// Normalizing default_api: tool names, CORTEX_STEP_* enums, failed PLANNER_RESPONSE, and errored DONE
	// GENERIC steps in `integrations/antigravity/src/background.js` (`lib/background.js`, #33869) adds
	// 115 B packed (516,668 B -> 516,783 B, exact measured size).
	// Aligning `integrations/antigravity/lib/runtime.js` `foldBgSteps`/`slimBgToolCall` with `background.js`
	// (`default_api:` tool names, `CORTEX_STEP_TYPE_SYSTEM_MESSAGE`, failed `PLANNER_RESPONSE`, #33878) adds
	// 61 B packed (516,783 B -> 516,844 B, exact measured size).
	// Handling `CORTEX_STEP_STATUS_*` and `CORTEX_STEP_TYPE_SYSTEM_MESSAGE` in
	// `integrations/antigravity/lib/{map,desktop}.js` (#33890) adds 49 B packed
	// (516,844 B -> 516,893 B, exact measured size).
	// Recognizing `default_api:swarm_wait`, `CORTEX_STEP_STATUS_*`, and `CORTEX_STEP_TYPE_SYSTEM_MESSAGE`
	// in `integrations/antigravity/src/{work-progress,turn-lifecycle}.ts` (#33898) adds 77 B packed
	// (516,893 B -> 516,970 B, exact measured size).
	// Publishing silent AGY background completion during an open native prompt
	// (#33980) adds 149 B packed (516,970 B -> 517,119 B, exact measured size).
	// Persisting Antigravity automatic-retry markers to a bounded atomic receipt and reloading them in the runtime
	// (`integrations/antigravity/src/{prompt-notice,prompt-session}.ts`, `lib/{prompt-notice,prompt-session,runtime}.js`)
	// adds 753 B packed (517,119 B -> 517,872 B, exact measured size with Go 1.27.4).
	// Completing the #33717 prompt-notice review fixes in the same files (#34004) adds 6 B packed on top of the
	// merged tree (517,872 B -> 517,878 B, exact measured size with Go 1.27.4); the earlier raise left no headroom.
	// Recovering terminal errors missing from AGY Desktop exports (#33960)
	// adds 784 B packed (517,872 B -> 518,656 B, exact measured size).
	// Reading a changed AGY export at the native error wait boundary (#33999)
	// adds 12 B packed (518,656 B -> 518,668 B, exact measured size).
	// The merged tree includes both increases, for a combined budget of 518,674 B.
	// Keeping Antigravity segment history tokens stable across equivalent projection handoffs, normal appends
	// and transient tail metadata, with structural rewrite tracking and structured rotation logging
	// (`integrations/antigravity/lib/{runtime,map}.js`, #33784) adds 1,773 B packed on top of that tree
	// (518,674 B -> 520,447 B, exact measured size with Go 1.27.4).
	// Eliminating full 0..N stepsToItems remaps in Antigravity syncTranscriptAppend (bounded itemsStateCache with
	// minSeq skip-emit, F===stepCount prefix reuse, oversized captureStepIds bypass, lazy renderedSeqMap, live-overlay
	// and unwatched early exits, async huge-transcript yielded poll path) and replacing unbounded applyTranscriptLine
	// argument spreads in integrations/antigravity/lib/{map,runtime}.js add 2,723 B packed
	// (520,447 B -> 523,170 B, exact measured size with Go 1.27.1).
	// Resolving managed-profile conversationDir in Antigravity work-progress (`quiet`, `activityAt`, `swarmProgress`)
	// and stripping optional `default_api:` tool prefixes in `integrations/antigravity/lib/map.js` (#34272) add
	// 171 B packed (523,170 B -> 523,341 B, exact measured size with Go 1.27.4).
	// Forcing Antigravity meta-dirty removal pushes past the stale append guards and consulting the
	// pending meta-dirty set in the rolling-tail append calculation (#34140 review;
	// `integrations/antigravity/lib/runtime.js`) add 93 B packed (523,170 B -> 523,263 B, exact
	// measured size with Go 1.27.4).
	// Keeping the last OpenCode session list when a read of opencode.db fails, in the companion and the plugin host
	// (`integrations/opencode/lib/{companion,db,opencode}.js`, #34549), adds 230 B packed (524,350 B -> 524,580 B,
	// exact measured size with Go 1.27.1).
	// Passing a per-process ANTIGRAVITY_SERVER_CSRF_TOKEN and X-Codeium-Csrf-Token header for agy 1.6.0 native RPCs
	// (`integrations/antigravity/lib/acp.js`, #34579) adds 89 B packed on top of main after #34557
	// (525,888 B -> 525,977 B, exact measured size).
	// Letting ordinary Assistant/direction Antigravity queues keep a recoverable resume fingerprint
	// across companion restarts (safe env/channel fingerprint plus legacy missing-key migration),
	// while inbox/guest and real authority/content drift still require Edit. Merged normally onto
	// the latest main (which already carries #34579); the merged tree with this fix measures
	// 526,290 B packed, the exact ceiling below (Go 1.27.1).
	// Bounding cold-worker MCP discovery replacement with a generation budget/cooldown and enlarging the
	// cold-start receipt/backoff windows (`integrations/antigravity/lib/acp.js`, cold discovery incident
	// 2026-12-18) adds 369 B packed (526,290 B -> 526,659 B, exact measured size, Go 1.27.1).
	// Follow-up to #34537 after its ma-review P0/P1 findings and the live context/write-generation
	// review lock: accept both the original six-element and #34537 seven-element fingerprints, keep
	// the enqueue review classification, and let an explicit owner Send Now clear opaque historical
	// review/keyless markers only when the Node's persisted write-boundary record proves off;
	// orchestrator overrides and active/unknown boundaries stay review-gated. The runtime.js state
	// machine grows the packed tree 526,290 B -> 526,882 B (exact measured ceiling, Go 1.27.1).
	// After #34785 landed on main, both Antigravity deltas coexist in one packed tree; the merged
	// tree (cold discovery replacement/window change plus the Send-Now queue state machine) measures
	// 527,250 B packed, the exact ceiling below (Go 1.27.1).
	// Redacted Antigravity queue rejection and deduplicated reconciliation logs (#35019) add
	// 714 B packed (526,868 B -> 527,582 B, exact measured ceiling, Go 1.27.1).
	// Antigravity verifies transcoded JPEG receipts and tracks shifted dispatches (#34999).
	// Main measured 527,578 B. This adds 205 B for an exact ceiling of 527,783 B (Go 1.27.1).
	// Paseo reads timelines in bounded pages (tail/before for a whole read, after until caught up), retrying a
	// page Paseo cannot send with fewer entries (#35026). Main measured 527,783 B; this adds 859 B for an exact
	// ceiling of 528,642 B.
	// Bounded cold MCP discovery replacement widens cold-start window (#34899). Main measured 528,642 B -> 529,064 B.
	// Antigravity enforced read-only gates companion sessions via runtime-sdk caps, hello readonly_sandbox,
	// isolated ACP pool scope, and local write/dispatch guards (#34995). Main measured 529,064 B; this adds
	// 3,372 B for an exact measured ceiling of 532,436 B.
	// ARK review follow-up for #34785 (F2/F3): resolve the write-boundary seed through the shared
	// state dir (PERSONA_HOME) and commit resume-key migrations atomically only after the whole queue
	// validates. Exact combined ceiling 532,558 B as measured by CI (Go 1.27); the local Go 1.24
	// toolchain packs the same tree at 532,504 B, which stays under the ceiling.
	// Sanitizing pre-execution Antigravity sign-in refusals in integrations/antigravity/lib/runtime.js
	// (#33481) adds 115 B packed (532,558 B -> 532,673 B, exact measured size with Go 1.27.1).
	// The Antigravity foreground timeout changes (#35207) bring main to 533,085 B packed (Go 1.27.1).
	// Journaled supervision relays, rollback-compatible receipts and separate client and relay
	// send keys (#33163) add 617 B packed (533,085 B -> 533,702 B, exact measured size).
	// Preserving the `:s<scope>` suffix in `AgyAcpPool.rekeyAuth` (`integrations/antigravity/src/pool.js`, #35259)
	// adds 14 B packed (533,702 B -> 533,716 B, exact measured size).
	// Preserving truncated Antigravity `agy models` Google/refresh-token sign-in detection and rethrowing
	// sign-out/timeout errors from `recycleForModel` (`integrations/antigravity/lib/{models,runtime}.js`, #34438)
	// adds 147 B packed (533,716 B -> 533,863 B, exact measured size).
	// Preserving live-to-export step identities across whole-second CLI timestamp shifts and branched rewrites
	// (`integrations/antigravity/lib/{map,runtime}.js`) adds 2,308 B packed (533,863 B -> 536,171 B, exact measured size).
	// Keeping Antigravity workers alive on quota exhaustion (#19409) saves 104 B against
	// main at bb8890cf02 (533,986 B -> 533,882 B packed with Go 1.27.1).
	// The cap was subsequently overtaken by upstream Antigravity growth (#31478/#35333):
	// pristine latest main packs 534,748 B with Go 1.27.1.
	// The cross-client cold-replacement generation ledger (ma-review P2 follow-up to #34899) coexists
	// with the #35225 receipt-inode/retry-on-replacement cold recovery in the same packed acp.js; the
	// merged tree measures 535,634 B packed (Go 1.27.1).
	// The #35225 ma-review follow-up keeps the warm-reconnect receipt inode on recovery retries and records
	// the stale cause so the in-request retry stays cold-only; the packed tree measures 535,759 B.
	// Resetting the Antigravity media-guard budget per USER_INPUT turn / CHECKPOINT compaction via a bounded
	// transcript tail scan, adding remaining/file byte counts, and deduplicating same-batch denial boilerplate
	// (`integrations/antigravity/{src,lib}/media-guard.js`, #35445) adds 884 B packed (535,759 B -> 536,643 B).
	// The #35467 fractional-timeout floor (`integrations/runtime-sdk/lib/wire.js`, merged 20d61bed54) landed
	// after that accounting and its PR-time check ran on the older 535,759 ceiling merge ref, so the combined
	// main tree is 536,647 B packed with Go 1.27.1 (measured at eebb87e55a + 20d61bed54 and at current main,
	// repeated -count=1). Exact combined ceiling; no headroom added (#35520).
	// Preserving manual Antigravity renames across ACP session_info_update and companion restarts (including
	// native/terminal-started sessions via .persona-title with ensureBrainDir, whitespace/size normalization,
	// O_NONBLOCK reads, and title_manual/title_source provenance in `integrations/antigravity/lib/{runtime,session-state}.js`)
	// adds 373 B packed (536,647 B -> 537,020 B, exact measured size).
	// Kiro context usage on session rows (#35800, +231 B) and choosing Kiro reasoning effort when starting a
	// session (#35801, +233 B) in `integrations/kiro/lib/{catalog,runtime}.js` together pack to 537,679 B
	// (537,020 B -> 537,679 B, exact measured size by CI on the PR merge ref).
	// Preferring persona-node over legacy personad/jarvisd and accepting --personad-bin in the Kiro companion
	// (`integrations/kiro/{companion.mjs,lib/assistant.js}`, #35857) adds 23 B packed (537,679 B -> 537,702 B,
	// exact measured size by CI on the PR merge ref).
	// Reporting Kiro session effort on rows and refusing mid-chat effort changes in `session.modes`
	// (#35801 follow-up to #35841, `integrations/kiro/lib/runtime.js`) adds 71 B packed
	// (537,702 B -> 537,773 B, exact measured size by CI on the PR merge ref).
	// #35511 PR 2 adds the typed Antigravity send-now escape and the preserved
	// FIFO queue-handoff decision to the packed runtime; the releasecheck
	// generation path measures 538,009 B on Linux (537,773 B -> 538,009 B,
	// +236 B). Raise the measured ceiling rather than weakening the gate.
	// Antigravity Desktop native archive/unarchive, dedicated session.archive_guarded with compensating unarchive
	// recovery, reversible guarded/force close, strict step/settlement/conversation validation, evidence-ledger &
	// retirement-token fencing, live-LS prompt-less 404/cold-rehydration handling, and SDK AbortSignal/data_dir
	// handling (`integrations/antigravity/lib/desktop.js`, `integrations/runtime-sdk/lib/runtime.js`, #35263): exact
	// measured packed runtime size on the rebased tree is 554,114 B (+16,105 B over 538,009 B, zero spare headroom).
	// Mapping an older agy settings.json model label to the catalog ID it spells, and sending a settings model to ACP only
	// once the catalog resolves it, on every entry including effort-only mode changes and their rollback, with the
	// catalog's retry backoff lifted once the sign-in differs from the one a failed discovery started with (#35881,
	// `integrations/antigravity/{src,lib}/models.{ts,js}` and `lib/runtime.js`), adds 604 B packed (main measured
	// 554,114 B at 6792437212; 554,718 B with this change, exact measured size).
	// Binding Antigravity companion model catalog caching, live ACP fallback, and sign-out latching to
	// verified OAuth credential stamps with monotonic flight supersession (`integrations/antigravity/lib/runtime.js`)
	// adds 737 B packed (554,718 B -> 555,455 B, exact measured size).
	// The Antigravity MCP receipt watcher fallback brings the measured packed size to 555,591 B on Linux (Go 1.27.1).
	// Hardening OpenCode companion permission shell gates, abort checks, and the gate epoch
	// (`integrations/opencode/lib/companion.js`, #37178) adds 224 B packed (555,386 B -> 555,610 B, exact measured
	// size with Go 1.27.1); it is the only packed-package change after de45022edf.
	// That ceiling was already overtaken at its squash merge b570cc1c81 (555,663 B): paseo's WebSocket reconnect
	// recovery (#36995) merged between the #37346 branch base 433ac68a15 and the squash merge (+53 B). Main then
	// measured 559,466 B packed with Go 1.27.1 at 129f7ef47c (+3,803 B over b570cc1c81), from merged runtime fixes:
	// pi +1,093 B (#37056/#37094/#37167/#37460/#37585/#37623/#37680/#37736), runtime-sdk +737 B
	// (#37098/#37505/#37584/#37694, one shared part embedded by all six runtime packages), kiro +548 B
	// (#37427/#37541/#37629/#37672/#37797/#37828/#37920), opencode +482 B
	// (#37266/#37818/#37853/#37863/#37872/#37892/#37898/#37901), paseo +297 B
	// (#37077/#37482/#37730/#37810/#37844/#37867/#37910/#37927), dsh +256 B
	// (#37245/#37367/#37443/#37528/#37624/#37756/#37774), antigravity +215 B (#37353), and
	// claude-code-plugin +175 B (#37425/#37549/#37696). After that, short-circuiting Antigravity silent
	// supervision_finish turns and folding trailing empty-reply/generation-error noise in
	// `integrations/antigravity/lib/{map,runtime}.js` (#37345) added 1,489 B packed and #37937
	// (`integrations/opencode/lib/models.js`) added 107 B; main measures 561,062 B at 95fb910e9a.
	// Raise the ceiling to the exact measured size (#37912).
	const budget = 561_062
	_, out := generateIntegrations(t)
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	size := int64(0)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().IsRegular() {
			size += info.Size()
		}
	}
	if size > budget {
		t.Fatalf("generated runtime packages are %d bytes, over the budget of %d", size, budget)
	}
	t.Logf("generated runtime packages: %d bytes (budget %d)", size, budget)
}
