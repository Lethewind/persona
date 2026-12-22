# enkeep-memory changelog

## 0.7.57 (2026-12-16)

- **Decouple stance and history memory-yield thresholds and compute adaptive container-safe thresholds (`internal/memguard/yield.go`).**
  - Introduce workload-aware adaptive yield threshold computation (`memguard.ComputeYieldThreshold` / `memguard.ResolveYieldThreshold`) derived from the active runtime memory budget (`memguard.Current()`, `ENKEEP_MEMORY_LIMIT_MIB`, `debug.SetMemoryLimit(-1)`, and Linux cgroup memory limits) with explicit container headroom reserves and ratio ceilings so neither the serial daily stance pass nor the concurrent history lane starves on large resident stores while preserving container OOM safety:
    - `YieldProfileStance` (serial single-unit incremental extraction): targets `floor(softMiB * 1.05)` bounded by `min(cgroupMiB - 48, floor(cgroupMiB * 0.88))` and clamped to `[128, 1024]` (with optional `ENKEEP_STANCE_MEMORY_YIELD_MIB` override still subject to the container safety ceiling). `runDailyStancePassUnlocked` no longer reads `history_lane.memory_yield_mib`, and `stance.RunBackfill` / `stance-backfill -memory-yield-mib` default to `0` (adaptive) while honoring explicit `>= 128` overrides within the container safety ceiling.
    - `YieldProfileHistory` (concurrent multi-unit backfill): targets `floor(softMiB * 0.975)` bounded by `min(cgroupMiB - 72, floor(cgroupMiB * 0.82))` and clamped to `[128, 1024]`. `history_lane.memory_yield_mib` now defaults to `0` (adaptive) while continuing to accept explicit `128..1024` overrides (capped by the container safety ceiling when running under a cgroup limit) and rejecting out-of-range non-zero values; `history-status` and `stance-status` expose `effective_memory_yield_mib`.
  - Keep `history.DefaultMemoryYieldMiB` (`240`) and the low-level `history.NewMemoryGuard` live-`VmRSS` + throttled GC/recheck contract unchanged for direct engine callers.
- **Release transient daily-pass allocations and slim stance handoff inputs before post-commit GC reclamation.**
  - Clear remaining daily-pass transient structures as each stage finishes (`contacts`/`topics` after triage; `sharedRecordingLexicon`, `known`, `owner`, `triage.Config`, and builder after Stage 2; `histPrevUpdated` after Stage 3; `metered`/model wrapper and `funnel` after report assembly; `stage1` after `commitTwoPhaseLocked`), end the event batch and release `St.Lock()` before calling `memguard.Reclaim("daily")`, and drop `stanceUnits` immediately when stance is inactive or as soon as `runDailyStancePassUnlocked` returns.
  - Project `kbsrc.Meta` in `buildStanceUnitsFromAdmitted` down to only the five completeness fields consumed by stance extraction (`BodyState`, `BodyBytes`, `BodyFetchedAt`, `BodySourceUpdatedAt`, `ModifiedAt`) and clone retained text slices (`strings.Clone`) so stance handoff units cannot pin large KB group metadata or raw document backing arrays across GC.
- Existing `state.json`, `stances-state.json`, and ledger schemas, `sdk/go/`, and the root marketplace catalog are unchanged.

## 0.7.56 (2026-12-16)

- **Add the isolated judgement-and-stance memory layer (`internal/stance/`, `stance_layer` default `"off"`).**
  - Persist `domain_principle` and `stance` records in a physically separate `<dataDir>/stances-state.json` sidecar (atomic temp+fsync+rename+parent-dir-fsync at mode `0600`, cross-process `stances-state.lock` flock serialization via `WithLock` / `ApplyUnitsLocked`, idempotent `Upsert` with dangling/cross-layer/topic/timestamp/verified-overwrite guards, cycle-checked `Supersedes` chains, deterministic ordering, and self-contained `last_run` telemetry), never mixing into `state.json`, `ledger-state.json`, or `interaction_rule`.
  - Enforce three validation gates before persistence: (1) two-layer AI-instruction separation combining the extraction model's explicit `is_assistant_instruction` flag with a high-precision Go explicit-assistant guardrail (`IsAIOperationRule`), (2) strict schema-only candidate decoding with topic/domain anchoring, verbatim quote presence in the source unit body, reasoning principles, and counterexample boundaries (blocking vague personality traits and near-verbatim paraphrases), and (3) speaker verifiability so quotes explicitly attributed to other speakers are rejected (`other_speaker`), while unattributed recaps and secondhand reported speech are downgraded to `status="tentative_unverified"`, `confidence="tentative"`, and `speaker_verified=false` with explicit confirmation caveats and cannot supersede verified active stances.
  - Enforce a fail-closed non-GPT model routing chain: `model.Request.StrictModels` disables all legacy/purpose fallbacks in `Route` and `Hub.once`, `ExtractUnit` post-asserts `resp.Model` against the allowed chain (permitting explicit offline `model.File` replay), `IsAllowedStanceModel` enforces a non-GPT prefix allowlist (`gemini-*`, `claude-*`) plus expanded OpenAI/GPT/o-series/Azure denylist, `resolveStanceRoute` fails closed with `ErrNoAllowedModel`, and CLI subcommands validate `-model`, `-provider`, and `-model-cmd`.
  - Consume KB completeness envelopes (`kbsrc.Meta.IsMetadataOnly` skips empty shells without marking refs processed; `IsStale()` propagates `stale_fetched_at` onto source citations).
- **Wire immutable snapshot serving, post-commit daily extraction, and dynamic recall.**
  - Add `stance_layer` (`"off" | "shadow" | "on"`, default `"off"`, overrideable via `ENKEEP_STANCE_LAYER`) with hot-reload support.
  - Feed daily stance extraction exclusively from triage-admitted decisions (`Include`/`Window`) strictly filtered by `d.Shown`, executing post-commit outside `St.Lock()` under `BackgroundPaused`, `MemoryGuard`, `ModelGate`, and a per-day cap (`64` units).
  - Build immutable `entry.StanceExportView` projections inside `Curator.Publish()` only when `stance_layer="on"` (skipping disk I/O in both `"off"` and `"shadow"`), memoized by `stances-state.json` `(size, mtime, ino)` so serving requests read only the published `Live.Snapshot().Stances`.
  - Expose active and `tentative_unverified` stances exclusively in the non-standing dynamic recall pool (`standing=false`, `status="active"`, rank `860..940`) when `stance_layer="on"`, with full `layers`, `domain`, `projects` (`scope:project:<slug>`), and `query` filtering, `WireApplicability`-gated `where`/`who`/`when`, explicit `speaker_verified` pointers, and `supersedes` wire metadata.
  - Add `stance-backfill` (rate-limited via `history.ModelGate` and memory-guarded via `history.MemoryGuard`, supporting `-units`, `-kb`, and `-model-dir` replay), `stance-status`, and `stance-audit` CLI subcommands.
- Existing `state.json` and ledger schemas, `internal/memsrc/wire_contract2.go`, global polarity/prefilter classifiers, `sdk/go/`, and the root marketplace catalog are unchanged.

## 0.7.55 (2026-12-16)

- **Restrict standing hot-slot overflow and sovereign budget reservation to genuine user-sovereign entries.**
  - Tighten `applicability` Step 1 hot-slot overflow routing, Step 2 `sovereignDemand` pre-deduction, and `nucleus4k` Segment 1 hot-slot overflow and Segment 2 routing to check `isUserSovereignStanding(c)` (covering user-authored, user-edited, pinned, seed-confirmed, and explicit `confirmed_by` `user`/`seed` non-hypothesis rules) rather than `standingImportanceClass(c) >= 3`, keeping non-sovereign `evidence_auto` auto-hard rules strictly bounded inside the hot-slot / Segment 1 cap so excess entries yield directly to dynamic recall without crowding out user-confirmed seeds, principle floors, or `nucleus4k` Segment 3 meta-principles.
  - Because `isUserSovereignStanding(c)` is shared across standing compilation, explicit `IsConfirmedHard()` and non-hypothesis `confirmed_by` `user`/`seed` rules receive the same user-sovereign protection along deduplication and lineage-consolidation paths.
- **Re-check Phase 0 generic admission gates on `nucleus4k` short-carrier fallbacks.**
  - Extract the shared Phase 0 generic admission helper in `nucleus4k` and enforce it inside `tryAdmit` before admitting `Candidate.FallbackShort`, preventing a `general` primary carrier from smuggling non-general (e.g. `work`, `life`, `health`), scoped/limited, personal-detail, `tools`/`env_procedure`, tombstoned, or retired-source short carriers into the standing nucleus.
- **Align offline CLI verification tools and live `exitTraces` with promotion mode and `nucleus4k` profile settings.**
  - Add an optional `-promote-mode` (`shadow` | `active`, defaulting to `ENKEEP_STANDING_AUTO_PROMOTE` and otherwise `ledger.DefaultPolicy()`) flag to `exit-gate`; explicit invalid CLI `-promote-mode` values return a non-zero error, whereas invalid `ENKEEP_STANDING_AUTO_PROMOTE` environment values continue falling back to `shadow` to match the existing service path.
  - Handle `memsrc.StandingProfileNucleus4K` explicitly in `review-bundle` (`-list nucleus4k`), `exits` (`-list nucleus4k`), and `newResidentCompileOptions` (`UnifiedLine=true`), aligning offline acceptance/exit-trace compilation and the live `exitTraces` `nucleus4k` path with `serve` instead of silently falling back to `legacy` or mixed non-unified inputs; guard `nucleus4KResident` against admitting or tracing duplicate candidate IDs across hot-slot and contract lanes so confirmed-hard entries cannot double-charge Segment 1 budget.
- `legacy` and `core15` standing outputs, prompt versions, ruleset versions, persisted `State.Version` and ledger schema versions, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.54 (2026-12-16)

- **Close history-lane pilot isolation, replay, and claims boundaries (#2029).**
  - Enforce history-lane pilot isolation, deterministic replay boundaries, and claims separation across backfill and daily passes.
- **Consume KB completeness envelopes during curation.**
  - Parse optional KB completeness metadata (`body_state`, `body_bytes`, `body_fetched_at`, `body_source_updated_at`, `modified_at`) with backward compatibility for older Hubs (preserving metadata-bearing calendar events and meetings when `body_state` is absent).
  - Skip non-extractable states (`pending_sync`, empty `no_minutes`, older Hub empty doc shells, `denied_permission`, `restricted_l4`, `unsupported_type`, `not_found`, `too_large`) without recording `Done` for retryable states and with a synthetic `bodystate:` cursor for terminal recording states so subsequent runs avoid repeated fetches/logs while still waking on state/timestamp changes; stamp stale bodies onto `Unit.StaleFetchedAt` and `Evidence.Note`.
- **Extend the `memory.entries` wire protocol with forward-compatible decoding and scene filtering.**
  - Replace strict unknown-field rejection on `memory.entries` with forward-compatible `decodeMemoryParams` (ignoring unknown future fields and tolerating syntactically valid unknown `domain`/`layers` enum tokens while strictly validating types and bounds), add optional scene parameters (`space`, `domain`, `query`, `projects`, `layers`) with scene-hash-bound pagination cursors and bounded per-page scanning, and emit additive `omitempty` entry metadata (`layer` in `interaction_rule|domain_principle|stance|portrait|fact`, `domain` in `work|life|health|general`, `topic`, `source_ref`, `updated_at`, `speaker_verified`) while keeping `where`/`who`/`when` schemas and frozen `legacy`/`core15` output unchanged.
- **Add the opt-in `nucleus4k` (<=4 KB) zero-loss standing profile, user-sovereign short-carrier fallback, and generic standing hygiene.**
  - Add `standing_profile="nucleus4k"` (default remains `"legacy"`) declaring `standing_bytes=4096` with a 3800 B four-segment content budget (identity, cross-scene hard/hot, user-sovereign core with unused-budget backfill ahead of general principles, general meta-principles only), pure generic admission filters (excluding personal details, tools/env procedures, scoped entries, and non-general domains), exitline tail stripping (`exitline.StripStandingScopeParens`) that strips only fixed provenance/unverified tags while preserving user rule bodies and condition sections untouched, explicit-retired-only source guarding (`entry.HasRetiredSourceRef`, read from the immutable published snapshot), mutually exclusive hard-rule conflict arbitration via `entry.ClassifyPermissionPolarity` plus local `nucleus4k` prohibition-prefix handling (leaving global polarity classification unchanged for `legacy`/`core15`), and full preservation of migrated active entries in the dynamic recall pool (`standing=false, status="active"`, rank floor `760..880`).
  - Prioritize `class >= 3` user-sovereign candidates ahead of non-sovereign principle floors, route sovereign hot-slot overflows into the main standing pool instead of immediately yielding, attach shortest confirmed lineage carriers to `Candidate.FallbackShort` during canonical lineage consolidation (affecting `applicability` selection as well whenever sovereign entries overflow or oversized carriers exceed budget), and add `exit-gate -verify-noloss-from` for zero-loss verification.
- Prompt versions, ruleset versions, persisted `State.Version` and ledger schema versions, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.53 (2026-12-16)

- **Raise the overview principle-v2 shadow timeout and add an environment override.**
  - Increase the default weekly and monthly overview principle-v2 shadow pass timeout (`DefaultPrincipleV2ShadowTimeout`) from 3m to 12m, with an optional positive Go duration override via `ENKEEP_OVERVIEW_PRINCIPLE_V2_TIMEOUT` (falling back to the default when empty or invalid).
- **Align the offline recall mirror, write-time scenario tagging, and overview project scope inheritance.**
  - Align the offline recall mirror with hub project resolution and letter-bearing subject filtering (along with per-call and per-turn diagnostics), propagate canonical `scenario:*` tags and `Situation` fields across curation and ledger mapping while preserving `UserEdited` fields and merge-replay convergence, and emit `scope:project:*` on overview patterns only when every resolved evidence member unanimously carries that single project scope.
- **Deduplicate standing memory across sources, balance core portrait dimensions, and add lightweight portrait cards with dual-track recall tags.**
  - Consolidate standing memory onto a single canonical carrier with cross-source lineage deduplication (protecting confirmed hard, pinned, and user-sovereign entries with entity-swap guards and preferring user-edited portrait wording over non-confirmed extracted ledger rules), allocate the five general non-sensitive core portrait dimensions evenly while keeping sensitive dimensions out of standing memory, emit lightweight content-addressed recall portrait dimension cards (`portrait:dim:<dim>:<8hex>`, bounded text budget of up to 450 B, or 420 B with wire backing, and `portrait:overview` up to 650 B), attach closed dual-track recall tags (`track:portrait`, `track:life`, `track:work`) and `space:<slug>` tags, promote stable Persona recall entries to a minimum rank of 620, and update `SKILL.md` retrieval guidance.
- **Harden indirect standing identity matching and backfill user-sovereign overflow candidates.**
  - Guard indirect expanded coverage ID matches in `strictIdentityCoverID` so candidates in different standing buckets or with distinct non-empty `LedgerRef` values do not fold strictly (falling back to text, entity, and polarity deduplication), and backfill deferred user-sovereign candidates into leftover standing budget while obeying band caps, coverage and deduplication invariants, and trace uniqueness.
- Prompt versions, ruleset versions, persisted `State.Version` and ledger schema versions, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.52 (2026-12-15)

- **Narrowly admit concrete external work decisions and commitments from all-day recordings.**
  - Allow genuine all-day recordings to release concrete external work decisions and commitments while keeping strict sensitivity checks and unit-context guards intact.
- **Enable qualified Tier 1 ledger rule recall by default and harden backing projection.**
  - Turn on qualified Tier 1 ledger rule recall visibility by default with hardened lossless backing projection, while keeping unconfirmed permission-granting or permission-relaxing rules withheld.
- **Balance applicability standing budgets and close same-day recall and notification gaps.**
  - Bound guardrail and profile lanes so principles, core portrait, active rules, and Band 0 hot slots remain visible under standing budget pressure, and close same-day recall and notification gaps.
- **Canonicalize project scope matching and harden project scope enrichment.**
  - Canonicalize project scope aliases without re-injecting raw alias scope markers, enforce `blockProjectScopes` across ledger recall enrichment, align generic project names (`main`) and compound directory/tool stopwords, fail closed on cross-field multi-project and universal-place entries, and compact the project slug index and hot-path allocations.
- **Bound standing situations, separate rune and UTF-8 byte caps, and pre-exclude wire `NoSend` candidates.**
  - Bound enumerated free-text situations with recall pointers, separate protocol rune limits (recall) from UTF-8 byte caps (standing) with rune-safe truncation and staged compaction instead of dropping lines, pre-exclude wire `NoSend` candidates before deducting standing budget across hub, trace, and CLI paths, and replace sticky early-stop with bounded same-class tail skipping.
- Prompt versions, ruleset versions, persisted `State.Version` and ledger schema versions, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.51 (2026-12-15)

- Review now groups suggestions into All, Priority, Normal, Later and Records. Home, the overview card and Review share counts. Shelved items stay out of priority reminders. Blocked, held and unread automatic decisions appear in Records. Only rows displayed on the current page start their first-shown timer.
- In Normal, select pending pins and mail updates across pages of 20. The picker reads the SDK multichoice JSON array, ignores duplicate and off-page IDs, and warns when candidates change or move. Confirmation lists selected changes, including the actual text to pin and mail settings. Deleted and shelved selections are skipped.
- Review alias deletions and graph merges individually, with the aliases or both node IDs shown in the detail. Profile changes, member removal, conflicts and shadow-period knowledge base proposals also stay out of ordinary batch review.
- Confirm or dismiss using a single-use snapshot valid for 15 minutes. Each write checks eligibility and the content fingerprint under the store lock. A stale detail cannot overwrite a completed decision. Feedback distinguishes applied, skipped, blocked and failed items using the current store state after each write.
- Group, selection and confirmation pages update in place. The picker adjusts its offset when the list shrinks and restores the original list position on cancel or completion. UI v3+ closes a decided detail with native Pop. UI v1/v2 redraw in place. Cached review links and the earlier high-leverage action remain supported.
- SDK tests exercise UI v1, v2, v3, v4 and v6 from Home through selection on two pages, confirmation and execution. UI v1 uses the legacy navigation row. Tests simulate the host's toggle collection for versions below 6. They do not run the host's Fit pass or native clients.

## 0.7.50 (2026-12-15)

- Read each listed conversation root once per signals pass. Remember item-read refusals across passes, retry changed sources, and back off briefly when a runtime is away or a session identity is ambiguous.

## 0.7.49 (2026-12-15)

- **Redesign the first-run information architecture (PR 1: navigation, home, topics, manage).**
  - Reduce the top bar from five sections to four: Home, Topics, People, Review. The counted navigation badge is removed from the bar and the sidebar badge is actively cleared (including stale counts left by older builds); Home and the overview card count only priority proposals. Review first filters before pagination and starts expiry only for displayed proposals. Users can switch back to the full list.
  - Rebuild Home around a concise "How I understand you" header with the last-updated day, a two-tile visual entry grid for My portrait and Assistant rules, the single high-impact review reminder, the conditional first-run questions, and the historical backfill progress. The skipped first-run card no longer stays on Home; zero managed rulebooks no longer render an empty Home card.
  - Add the Topics overview: a stacked bar chart of established vs learning entries per facet with a count/share segmented switch, with both shares zero for empty topics. Topic cards open the individual lists. Collaboration preferences opens the summary with its refresh action. UI v1/v2 receive navigation rows on Home, Topics and Manage. UI v1 also has Home links for the three other tabs. UI v1/v2 can return from lists and settings and refresh trial results on the embedded Health page. UI v3 and later use native back navigation from topic lists.
  - Add Manage memory (`page_manage.go`) collecting initial preferences, curation scope, accuracy checks, recent insights, assistant rules, managed rulebooks, memory health, run history, older pages, and the full source/delivery diagnostics previously stacked on Home.
  - Keep every legacy route value resolvable (`check`, `switches`, `reports`, `older`, `rulebooks`, `manage`, `overview`, `ledger`, `profile`, `onboarding` and deep links).
  - Reword page-facing ledger and overview copy away from engineering jargon (hard rule / violation-to-promote / shadow gate) into plain bilingual wording (required / everyday / mismatches / preview only). Internal persisted statuses, export markers and audit values are unchanged.
  - Compact the overview card to one header plus a stat grid with the priority count and update date, and an open row for UI v3+ (UI v1/v2 use the manifest link to keep the full page outside the card); the last-updated stat now uses the latest completed non-dry daily run or a saved profile summary. An in-memory summary created at startup does not count as a run.
  - Add regression tests for the four-tab bar without badges, legacy route compatibility, Home structure/copy, Manage entries, the Topics chart and cards, chart mode switching, and overview-card limits.
- Prompt versions, ruleset versions, persisted state versions, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.48 (2026-12-15)

- **Preserve bi-temporal claim ordering in `settle_v2` under `claims_read`.**
  - Separate valid-time start (`Vt.F`) from observation day (`max(ev.Day)`) when chronologically ordering live single-slot claims in `settle.Settle`, preventing newer confirmations or corrections that carry retroactive valid-time starts from sorting ahead of and being closed by older assertions while keeping forward-scheduled transitions and ended intervals intact.
  - Preserve already-started entry-level `Vt.F` values in `EntryToSettleRecordWithClaimsSource` when normalized claim keys omit `F`, without reopening future starts, end bounds, or `NoSend` exclusions.
- **Add pre-aggregated cold claims summaries, a persistent sparse cold ID index, and hardened cold lookup paths.**
  - Extend `entry.MemberSummary` with backward-compatible optional `ColdClaims` and `ColdClaimsVersion` fields populated during full and streaming `Retier` (with mutation invalidation and save-time reconciliation), enabling zero-cold-I/O online hot-path reads with transparent fallback for legacy snapshots, and add the idempotent offline `backfill-cold-claims` CLI (`-dry-run`/`-check`, `-force`, `-json`).
  - Write a persistent, ID-sorted, block-indexed sparse cold ID index segment (`entries_index`, `EKIX` v1) atomically alongside cold segments (and backfill missing indexes via `backfill-cold-claims`) so point lookups perform bounded single-block reads with overflow-safe validation and full-scan fallback on missing or corrupt indexes.
  - Extend pass-scoped `EntryLookupCache` lease coverage across unified-line, wire-applicability, and claims-reading paths; upgrade `EntryLookupCache` to a bounded concurrency-safe LRU with lightweight cold-entry projection that backfills `QuoteRef` before stripping inline quotes; short-circuit synthetic colon-namespaced carrier IDs before cold lookup; add indexed `ColdPersonLoader.LookupByID` lookup and single-loader reuse in portrait export; add a pass-scoped byte-budgeted summary cold lookup cache in `EnsureProvenanceCacheLocked`; and compact `QuoteSidecar` byte-span storage with an indexed negative miss cache.
- **Accelerate cold snapshot builds, lazy pagination, and hot-path evaluation.**
  - Fuse wire applicability and unified recall pool construction into a single pass (`buildWireAndUnifiedRecallState`) and defer per-slot wire folding and unified recall formatting for hot-ready recall entries to per-page lazy resolution (`fusedRecallLazy`), paired with zero-allocation plain-text fast paths, encoder-agnostic exact JSON byte sizing (`exactEntryJSONLen`), and deferred cursor encoding.
  - Parallelize standing wire evaluation and current-page pending recall prefetch across bounded worker pools (`min(4, GOMAXPROCS)`) with deterministic commit ordering, byte-identical paginated output, and caller-goroutine panic propagation.
  - Replace cubic session-matrix scans in `settle.FoldForWire` with equivalence-class compression, inline small node/project/actor collections, zero-map no-correction and provably equivalent multi-group fold fast paths, and an `O(G)` `settle.CheckFoldNoSend` check for synthesis filtering while retaining full uncompressed self-check via `FoldForWireWithFullSelfCheck`.
  - Add snapshot-scoped shared indexes and fast prefilters: an `O(1)` sealed skeleton graph index cache, fingerprinted sidecar reloads (`FileFingerprint`) with startup publish singleflight coalescing, single-pass indexed ledger batch exports, an `O(1)` per-snapshot type-rename index, an incremental standing coverage index, zero-false-negative ASCII-case-insensitive Aho-Corasick byte prefilters with Unicode case-fold guards for category, operational-runbook, and classification regexes, bounded pass-scoped classification and precomputed bigram-set dedup caches, and ASCII/CJK normalization fast paths.
- **Bound pass-scoped caches and compact steady-state memory.**
  - Share a single reference-counted, byte-budgeted pass-scoped container `ClaimsReadCache` across snapshot build phases—partitioned across reading LRU, wire-fold LRU, and a `MemberReadCache` restricted to snapshot-resident hot members and resident-host cold projections—caching pass-level context digests and using `weak.Pointer` fold-digest keys with dead-entry sweeping so evicted containers reclaim promptly.
  - Compact steady-state structures via interned `wirePoolState` palettes and pointer-free `unifiedRecallMeta` slot tables, flat span-indexed `recall.skeletonIdx` buffers with lazy directed adjacency construction, oversized backing-array shrinking, load-time string interning across `State` and `ColdClaimMember`, cancellation-aware singleflight pool builds (`DoCtx`), and pagination-aware, cooldown-throttled post-build OS memory scavenging with a max-defer starvation cap.
- Prompt versions, ruleset versions, persisted `State.Version` and ledger schema versions, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged (optional backward-compatible `MemberSummary.ColdClaims` fields and `entries_index` cold segments fall back transparently on legacy snapshots).

## 0.7.47 (2026-12-14)

- **Unify pass-scoped cold-tier lookup and claims read caches across live serve and offline CLI paths.**
  - Introduce a reference-counted shared cold lookup lease (`AcquireScopedEntryLookupCache`) for concurrent readers of the same immutable state snapshot so the cold offset index is built at most once per active pass and file handles plus transient heap memory are released immediately when the final borrower exits.
  - Mark bare default `store.EntryLookup` fallbacks with `LookupUncached` / `WithUncachedLookup` so pass-scoped cache wrappers attach `EntryLookupCache` reliably without overriding caller-supplied custom or cached lookups, and evaluate `ReadCache` and `EntryLookupCache` attachment independently.
  - Apply pass-scoped cold lookup and dynamically sized claims read caching with deferred cleanup across live serve, page withdrawal, static export, preview, person-card export, weekly overview/synthesis passes, and offline exit commands (`exit-gate`, `review-bundle`, `exit-audit`), coalesce concurrent `exitTraces` builds with singleflight, and route `EntryAllowedInSynthesis` through `FoldForWireCached`.
  - Add synthetic regression tests covering scoped read-cache attachment, lease reference counting and release, preview lease cleanup, and concurrent live cold-tier scan bounds.
- Prompt versions, ruleset versions, persisted state versions, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.46 — 2026-12-14

- **Protect confirmed guardrails and preserve standing and hot-slot visibility.**
  - Rank confirmed guardrails above transient hot entries, preserve the reserved standing floor unless a guardrail is confined to subordinate places or excluded, and keep user- or seed-confirmed contracts and basic identity ahead of unconfirmed temporary promotion entries. Fold legacy overview hard contracts covered by admitted ledger hard rules while exempting pinned entries and every guardrail lane.
  - Normalize standing wire status to active, reject generic workspace words as project scopes, and restore canonical project scope from registered state projects. Admit fresh directly quoted self-corrections into non-standing recall with owner-attribution and freshness guards. The hot-slot band now provides eight seats with canonical and lineage deduplication and collision-free rank bands.
- **Add gated ledger-rule recall with lossless backing projection.**
  - Qualified proposed ledger rules, including project and runtime scopes, can enter non-standing active recall behind opt-in environment switches while permanent and hot-slot standing budgets remain unchanged. Explicit confirmations bypass heuristic text withholding; unconfirmed permission-granting or relaxing, hypothesis, tombstone, incident-shell, reporting-script, and ungrounded rules stay withheld. The projection deterministically carries the backing facet, subjects, situation, action, and unambiguous exceptions, normalizes nested and placeholder scopes, includes recall rollout state in pool cache keys, and soft-lowers represented source observations for every active emitted ledger tier.
- **Structure collaboration situations and scenario tags across rules and recall.**
  - Ledger mapping now returns a concrete trigger situation, up to two closed-set collaboration scenario tags, and more actionable compact wording in the same model call with low reasoning effort, while preserving user-edited wording. A new offline `backfill-rule-meta` command previews or applies metadata backfill for hot-state rules with content-hash checkpointing, language-aware compact assembly, and content-free reports. Scenario flags are projected into non-standing recall subjects when tiered ledger recall is enabled; standing projections and output with the switch off remain unchanged.
- **Track recording recap revisions and narrowly admit ambient work facts.**
  - Recording version signatures include recap version, revision, generation time, final state, and final reason when those markers exist, while retaining the legacy four-field signature for recordings without recap metadata. Genuine all-day recordings can contribute non-sensitive work-domain world facts through the owner gate, excluding conventional and wearable-captured meetings, failing closed without unit context, and rechecking payload and finance sensitivity. Reported and third-party quotes are excluded from stable world-fact promotion so ambient observations remain candidates eligible for recap-upgrade retirement.
- **Add capability-gated model effort and repeated-batch system prompt caching.**
  - Hubs advertising per-candidate effort receive reasoning-effort hints for history-lane candidates and per-model overrides; unsupported hubs and unset values keep the legacy models payload unchanged. When the hub advertises system-prompt caching, eligible repeated batches request an explicit cache breakpoint on the fixed system prompt. Input token totals retain their established meaning, cache-read and cache-write usage is recorded when available, the daily prefetch window warms the cache before concurrent workers resume, and the ledger-map retry instruction moves into the user payload so the system prompt stays static.
- **Notify the hub after durable memory writes.**
  - A coalescing, monotonic-generation `memory.changed` event follows committed state, ledger, overview, portrait, and live-delta writes after initial startup publication, separating local-only cache invalidation from hub notification. Delivery is best effort and never changes the outcome of the write, and in-flight polling is no longer needed.
- **Improve recall diagnostics, offline replay fidelity, and audit cache use.**
  - Share the live recall admission predicate with offline yielded-probe diagnostics, propagate and enforce the hub-reincluded fold assumption in wire-unavailable drop accounting, and avoid allocating overview lookup caches when claims reading is disabled. Offline evaluation helpers mirror tiered selection, summary gating, turn-level budget capping, layered quotas, turn deduplication, and replay trace accounting behind the existing default-off switch.
- **Narrow weak core-slot alias matching.**
  - Text-only alias hints may bind a user core slot only when they contain a self-owned clause and an explicit value boundary, and the extracted value is settled instead of storing the whole statement. Explicit slot flags, structured subject and predicate resolution, high-trust seed fallback, and existing dispute safeguards for lower-confidence alternatives are preserved.
- **Record contract and version effects accurately.**
  - The ledger mapping prompt advances from `ledger_map/1` to `ledger_map/2`, and its model-facing JSON schema adds optional `situation`, `scenario_tags`, and `counter_action` fields. The new rule-metadata backfill path has its own `rule-backfill-meta/v2` prompt and metadata contract. Existing daily, triage, weekly, memory, synthesis, rewrite, and overview prompt versions, the deterministic ruleset (`rules/5`), persisted state version constants (including store version 2 and ledger state version 1), the manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged by this release.

## 0.7.45 — 2026-12-13

- **Reduce offline audit memory footprint and improve applicability trace visibility.**
  - Trim already-consumed slices from resolved claim-group readings and `ClaimsReadCache`, release unused digests and intermediate audit structures early, reuse in-memory entries when no cold store is present, clear page-pool caches on offline wire audit exit, and skip unused wire metadata construction. Cap the offline exit-audit read cache, merge live-entry wire-unavailable drop auditing into a single state pass, and attach pass-scoped `EntryLookupCache` instances during overview refresh and v2 settlement. Align review-bundle rendering with `standingProfile`, attribute absorbed duplicate candidates, split hard-yielded counters, export text-free JSONL exit traces, and follow `MergedInto` chains with text-free miss-reason counts.
- **Unify owner-quote classification, add sticky session provenance, and introduce backfill and cache-recompute tools.**
  - Introduce a unified owner-quote classifier with default and strict profiles that excludes non-owner, automated, dispatched, and scheduled sources ahead of authority or role fallbacks, splits strong and weak relay markers, and isolates pasted-content blocks. Persist session-class provenance on `SeenSession` with strong-signal stickiness and auditable content-free correction exits guarded against automated resync regression, while aligning channel resolution, write-side observation guards, direct speaker/role comparisons, and v0.5 unknown-session migration. Demote non-owner, relayed, and automated corrections in signals to normal observations with structured reason counters instead of silently dropping them, and add an idempotent content-free `session-backfill` CLI (with strictly read-only dry-run) alongside one-shot provenance-cache recomputation without bumping `State.Version`.
- **Add explicit hard-rule cue proposals, unify hard-promotion safety gates, tighten rejected-field guards, and add a read-only violation shadow CLI.**
  - Detect explicit hard-rule cues independently from contract hard cues with rune-safe UTF-8 clause-level negation and conditional guards, emitting at most one `PropRulePromoteHard` proposal (never directly setting `StatusHard`) only for strict direct owner quotes at root-entry granularity across account, map, and daily observation paths without double-counting deduplicated proposals. Apply `IsRuleBlockedBySafetyGates` uniformly across explicit-cue and violation-threshold hard-promotion proposals, including post-metadata re-validation on map attachment while respecting read-only entries. Remove non-correction `Rejected`-field authority bypasses in observation and entry curation while preserving correction authority and high-start provenance, guard authoritative platform correction exits against overwriting explicit overrides in both live merging and historical backfill, and add the strictly read-only, content-free `hard-violation-shadow` CLI for hot-tier violation shadow inspection.
- Prompt versions, ruleset versions, ledger schema version, manifest settings schema, and the root marketplace catalog are unchanged.

## 0.7.44

- **Control overview hard rules and review them offline.**
  - Mark an active overview contract hard or remove that state with a single action scoped to the targeted pattern, mirrored to its overview ledger rule with rollback on synchronization failure. Explicit step-down now accepts every hard-rule origin, and a new offline `hard-review` plan/apply workflow writes default-keep checklists, validates identifiers strictly, applies repeat-safe changes under the exclusive serve lock, and emits text-free receipts. Monthly `era_closed` batch runs gain a circuit breaker with deterministic pending-item closure and precise detection of user-deleted backing evidence.
- **Extract day recaps and guard all-day recording facts.**
  - Day-recap documents now decode `timeline[]` and `actions[]` alongside legacy entry and todo lists, tolerate non-array gaps and flexible point values, and fall back to minimal multi-line recap content within the recording text limit. All-day recordings are detected as non-whole units and retain their source metadata. Owner-targeted recording facts must cite a self-attributed speaker line and are otherwise rejected deterministically, preventing another speaker's statements from being attributed to the user.
- **Reduce repeated claims folding, container traversal, and cold-tier reads without changing results.**
  - Add semantic-preserving settlement fast paths, memoized bounded-depth container traversal with deterministic group deduplication, `ColdEntryBatchLookup` and `EntryLookupCache` with strict read-length and identifier validation, and a bounded concurrency-safe `ClaimsReadCache` for pass-scoped folds. Existing behavior and output remain unchanged.
- **Share audit caches and avoid redundant standing, pagination, and recall work.**
  - Exit-audit stages now share pass-scoped lookup and read caches, and standing-only export can skip full recall-pool materialization. Warm pages reuse prior folds and omit unnecessary wire metadata, while yielded-recall probes use an immutable inverted `recall.Index` with results identical to sequential search. Configuration changes trigger asynchronous pool warmup and discard results from stale generations; output and defaults are unchanged.
- Prompt versions, ruleset versions, ledger schema version, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.43

- **Record content-free shadow settlement differences.**
  - When `claims_read=shadow` is active, classify settlement status differences into a closed set of categories and append text-free counters to run notes and logs on both the consolidation and streaming daily paths. With shadow reading disabled, existing behavior and output are unchanged.
- **Resolve zero-group applicability readings and follow merged carriers.**
  - Distinguish unstated live leaves, explicit user rejection, and valid-time expiration when no applicability group is produced, with deterministic precedence and a separate rejection path. Bounded member-tree traversal detects cycles and follows successor links through merged carriers across runtime reads, audits, and imports; unstated containers no longer revive legacy scopes, blocked no-group readings remain filtered when session data is absent, and overview targets are validated against current store state during import. Exclusion rendering and localized messages now reflect the resolved reason.
- **Unify applicability standing admission and prioritize important rules under budget pressure.**
  - Reuse the shared standing admission safeguards across standing profiles and suppress duplicate non-ledger guardrails covered by confirmed-hard rules. Confirmed-hard ledger rules are reserved in a separate first allocation, and any unexpected absence, including insufficient total budget, emits a content-free alert. Remaining candidates are ranked by importance class before evidence tier so higher-importance material is retained first. Yield statistics retain per-tier yielded identifiers without rule text, and offline exit audits can probe yielded-recall reachability through overview carrier resolution and multi-place recall checks with `-probe-yielded-recall`.
- **Deduplicate synthesized carrier exit lines and apply rune-based two-level degradation.**
  - Shared exceptions and polarity lines are rendered once at the carrier level instead of being repeated or combined into member situations. Empty situations use a deterministic shortest representative sample with a count suffix, while hard rules and active guardrails record missing-situation markers. Line limits and citation trimming count UTF-8 runes consistently while preserving non-positive values as uncapped; deterministic exception-preserving two-level degradation packs whole clauses, and over-budget exit audits report content-free categorized counts.
- Prompt versions, ruleset versions, ledger schema version, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.42

- **Preserve confirmed hard rules through ledger writes, overview synthesis, and standing export.**
  - Stop copying observation-only categories and origin spaces onto aggregated rule rows. Protect hard rules from automatic merges and compact-text overwrites, and isolate portrait rejection and derived tombstones so a hard rule is withdrawn only by an explicit retirement of that rule. Confirmed-hard and automatically hardened rules now have separate standing qualification, including same-source leaf provenance and projected confirmation and disqualification reasons, while text-free exit traces identify tombstoned or absent rules without exporting rule text.
  - Add overview hard-pattern ratchets and write guards across recount, settlement, contract proposals, reconciliation, monthly archival, and refresh. Hard patterns keep their hard and rooted state and their stronger confirmation source through merges, cannot be diverted into operational-runbook handling or retired as merge sources, and only declared explicit user updates may bypass the guard; blocked transitions emit text-free audit events.
  - Align standing selection and wire export around payload-derived categories, origin handling, and operational-runbook classification so confirmed-hard ledger rules survive budget pressure. Reserve them before proportional budget reduction, suppress duplicate non-ledger guardrail lines, preserve line suffixes when truncation is unavoidable, and report unexpected absences with content-free alerts. Sensitive-scene handling remains based on the actual rule payload, and the wire-export sensitive-content stripping invariant is unchanged.
- **Make history checkpoints recoverable and bound the current-era queue.**
  - Batch full state saves and publication until round end, cancellation, shutdown, a periodic interval, or a pending-size threshold, and append queue acknowledgements only after the covering save succeeds. Save failures leave entries unacknowledged for retry and stop taking new units once the cap is reached; shutdown drains the active round and flushes a final checkpoint before the state store closes. Archived prompt versions are preserved during projection replay.
  - When a history horizon is configured, current-era fingerprints are recorded without enqueueing those days, stale pending current-era items are terminated with a retained skip reason, and the queue event log is compacted as the pending set grows. Existing state-file and queue-log formats are unchanged.
- **Add offline hard-rule recovery and read-only evaluation traces.**
  - Add an offline `hard-restore` command with dry-run inspection, apply, identifier export, and rollback modes, an exclusive state lock, strict overview identifier validation, atomic backup and write, and content-free JSON summaries. The serve path now takes a shared process lock so offline recovery cannot race a running extension.
  - Extend offline standing evaluation and review bundles with promotion-mode, refresh, and text-free trace-output options. Refresh runs on an in-memory overview copy, and the auxiliary trace contains identifiers, routing values, and wire byte counts without changing default reports.
- Prompt versions, ruleset versions, ledger schema version, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.41

- Publish the already-merged dual-lane overview principle v2 shadow switch (`overview_principle_v2`: `off` default / `shadow`) together with its manifest setting. The 0.7.40 catalog manifest predates that configuration addition, so the immutable 0.7.40 package is unchanged and this patch bump carries the current source manifest; default `off` behavior stays byte-for-byte identical to 0.7.40.

## 0.7.40

- **Follow applicability corrections across carrier and curated-entry transitions.**
  - Resolve ledger merges, both overview merge-reason forms, overview exit-class and primary-category changes, and curated entry merges through a bounded chain with cycle detection. Runtime reads under `claims_read=on`, daily static exits, page withdrawal, offline exits, exit-gate, review bundles, and exit-audit share the same alias resolution and attachment path, using the same overview render state as their output and a deterministic cache fingerprint.
  - Many-to-one merges inherit only active user-grade exclusions and revokes, never predecessor reinclusions or reading-grade events; one-to-one exit-class and category changes inherit both grades and all event types. Successor events keep their original log order and can override inherited exclusions.
  - `exit-audit` reports broken chains and unprotected overlapping retired exclusions as hard failures, marks potential over-exclusion in re-import candidates, and probes active successors in both wire-on and wire-off modes. Non-merged inactive curated entries remain `correction_group_missing` failures, while orphan overlap follows entry merge chains and ignores exclusions the user later lifted.
  - Carrier-shaped IDs skip curated-entry lookup, cold backing reads are batched into at most one stream per transition pass, runtime resolution skips operator-only source counts, and alias cache builds are single-flight and stable across equivalent shallow state copies.
- **Add offline import rollback and harden backup rotation.**
  - `applicability-strip-import -state <dir>` previews imported lines and their transitive revokes, including affected user-grade groups; `-apply` atomically rewrites the log, preserves kept event bytes, verifies the written prefix while tolerating concurrent appends, and still returns its report when post-write verification fails.
  - `applicability-import -apply` creates the pre-import snapshot only while no `origin="import"` line exists, treats the existing log as a byte snapshot even when it contains malformed lines, rotates prior snapshots by parsed timestamp and sequence, keeps three automatic snapshots, and reports pruning failures as warnings instead of aborting an otherwise valid import.
  - Rename internal identifiers to behavior-based names without changing runtime behavior, stored values, or persistence formats.
  - Prompt versions, ruleset versions, ledger schema version, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.39

- **Make historical discovery fair across sources and reliable for incremental and interrupted scans.**
  - **Raw-count early stop**: day fingerprints record the raw `kb.day` message count, including empty-text entries, and incremental early-stop compares that delta with metadata message growth. Early-stop additionally requires a previous full-chain raw-total/metadata match; legacy watermarks remain unreconciled until a full walk succeeds, `scan_raw_messages` preserves the total across resumed walks, and summaries report `early_stopped`, `delta_mismatch`, and `early_stop_unreconciled`. Legacy unchanged days whose raw and line counts differ refill the raw count and disable early-stop for that walk.
  - **Fair byte slicing**: the remaining read-byte budget is shared across waiting sources and chats just like the day budget, so one byte-heavy chat cannot consume the round before other sources are visited.
  - **Overdue reconciliation**: chats outside their daily hash bucket enter the full-chain tier only after at least two full reconciliation intervals, preserving bucket spread through the first interval; summaries report `full_due` and `full_done` with their per-pass and completed-full-scan semantics documented.
  - **Cancellation progress**: cancellation saves completed watermarks and resume checkpoints before returning and compacts consumed dirty hints only after that save succeeds.
  - **Regression coverage**: synthetic tests cover full-count mismatches and resume persistence, deleted days before the watermark, a crash continuation that did write its fingerprint and queue replacement, byte-heavy chats, and full-reconcile bucket distribution.
  - **Safe source labels**: summary source keys are limited to a short lowercase alphanumeric, dot, underscore, and dash alphabet; other values are grouped as `other`.
  - Prompt versions, ruleset versions, ledger schema version, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.38

- Reword daily extraction rule headings without changing the rules; the prompt version advances to `daily/23`. Days already in the rerun plan are read once more with this version, and no additional days are queued automatically.
- Reword an offline audit coverage note. The corresponding line in audit output is no longer byte-identical to earlier releases, and the pinned legacy output is updated accordingly.
- Use behavior-based names for tests and behavior descriptions in failure diagnostics for the self-card surface and owner-mention paths.

## 0.7.37

- Comments and report labels now describe runtime behavior.

## 0.7.36

- **Stop automatic violation-count hard escalation, narrow correction detection to explicit correction entries, and restrict automatic permission-polarity relaxation.**
  - Violation thresholds continue to be recorded and surfaced as hard-promotion proposals and shadow candidates, but no automatic path changes an active rule to hard; overview contracts require both cue evidence and user ownership or confirmation.
  - Entries that only carry a rejected field no longer count as corrections or violations, and self-correction authority alone, including authority recorded from fast-path cue words, does not enable day-one protection unless the entry type is `correction`.
  - A grant-or-relax observation or model hint is not adopted when the existing polarity or the rule text is restrict-or-verify; other hints retain prior behavior, and deterministic entry-derived polarity still fills an unset rule during hydration. Persisted hot-rule violation counters and cold-tier summary fields written by older versions are not rewritten.
  - Prompt versions, ruleset versions, ledger schema version, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.35

- **Add the `applicability` per-turn standing profile (`standing_profile=applicability`) with a 32768-byte ceiling, three-tier evidence-ordered yielding into entity recall, unified line formatting without condition truncation, monotonic wire rank alignment, and offline ceiling mismatch guard.**
  - Add `StandingProfileApplicability` (`"applicability"`) and `ApplicabilityMaxResidentBytes` (`32768`) in `internal/memsrc` (`applicability_standing.go`, `resident.go`, `trace.go`, `memsrc.go`, `unified_line.go`) while keeping defaults (`standing_profile=legacy`, `resident_bytes=1400`, legacy clamping at `16384`) and default legacy outputs byte-for-byte unchanged (pinned by previous-release test literals for `memory.entries`, compiled standing candidates and their trace, `exits.Preview` files, and `exit-audit -list legacy`, for both `claims_read=off` and `claims_read=on` with `wire_applicability=false`). Note on non-production recall filtering: `claimsRecallAllowBacking` (`internal/memsrc/unified_line.go`) now also applies when `UnifiedLine=true` is explicitly enabled alongside `claims_read=on` and `wire_applicability=false`; production `legacy` keeps `UnifiedLine=false` and is unaffected. Mark `core15` deprecated in manifest description and documentation while keeping it intact for compatibility.
  - Under `applicability`, select per-turn standing entries by applicability triple (`where`, `who`, `when`) and complete conditions through unified line formatting (`UnifiedLine=true`, `MaxBytes=MaxText`, never truncating body, situations, exceptions, poles, or active `applicability-pairs.jsonl` side-by-side notes; suppressing duplicate unstated citation tails on the wire when hub rendering is active). Preserve all hard safety gates (tombstones, rulebook dedup, ephemeral/incident shells, reporting scripts, sensitive categories and sensitive portrait dimensions, person portraits, ops runbooks, hypothesis seeds, unconfirmed `grant_or_relax` polarity) while removing legacy four-band percentage slicing, fixed item caps, and category-based quiet decay.
  - Evict whole lines from the weakest evidence tier first when over budget (`primarily_elsewhere` → `no_evidence_here` [external-system origins before same-system or unlocated origins] → `evidence_here`, including basic identity, pinned entries, and confirmed/exempt guardrails without subordinate place confinement), assign strictly descending wire `rank` values (`990` downward) and matching send order so hub-side tail skips also drop weakest tiers first, and preserve yielded entries in `memory.entries` as non-standing recall (`standing: false`) with their `subjects` (including project slugs and `scope:project:<slug>`) intact. Declare fixed `standing_bytes=32768` on `memory.entries` while `resident_bytes` (up to `32768`, hot-reloaded via `UpdateConfig`) controls compiled size and reserves `32768 - resident_bytes` headroom for hub-rendered citation tails; log deduplicated warnings when `applicability` runs with `claims_read != on` (including unreadable correction-log downgrade) or default `resident_bytes <= 1400`.
  - Retain non-sensitive confirmed personal details in standing until non-main entity recall is verified (`NonMainEntityRecallVerified=false` by default; basic identity always remains standing).
  - Fix ledger rules backed solely by `core_profile` entries falling through to `ephemeral` (`internal/ledger/v06_engine.go`, `v07_provenance.go`, `exits.go`, `unified_line.go`) and disable `workflow_policy` quiet decay when `PreserveCoreProfileClass` is enabled under `applicability`, leaving `legacy` byte-identical.
  - Extend `exit-audit` (`internal/exitaudit/exitaudit.go`, `exit_audit_cli.go`), `exits`, and `review-bundle` (`exits_cli.go`) to support `-list applicability` and budgets up to `32768`. Report `per_turn.yielded_by_tier`, `per_turn.budget_skipped`, and top-level `line_over_budget` (omitted when zero) separately, failing non-zero (`per_turn_budget_skipped`) whenever `-resident-bytes` is smaller than actual compiled applicability output; document the mandatory hub-first switch order and two-step rollback (reset both `standing_profile` and `resident_bytes`) in `docs/extensions/enkeep-memory.md` and `persona-extension.json`. Prompt versions, ruleset versions, `sdk/`, and the root marketplace catalog are unchanged.
  - Speed up reading under `claims_read=on` without changing any output: `settle.BoundStringSet` binds the normalized known-project and main-space lookup sets to the exact slice they were built from (replacing the slice invalidates the set, and readers rebuild locally without writing back), the exit compiler reuses one resolved reading and session-independent precheck per entry within a compile pass, and supersession and effective valid-time scans return early when no group can trigger them.

## 0.7.34

- **Carrier target resolution and explicit whole-system exclusions in `applicability-import` and `exit-audit`.**
  - Extend `applicability-import` (`applicability_import_cli.go`) to resolve live curated entries (hot and cold tiers via `store.EntryLookup`), active unmerged non-tombstoned ledger rules (`ledger.json`), and exported overview exit IDs (`overview-state.json` verified against `overview.ExitID` for the pattern's runtime exit class). Retired, merged (reporting the resolved `merged_into` successor), demoted, tombstoned, era-closed, inactive, unexported, and unbacked targets are skipped in `skipped_targets` without writing or rewriting to successors, while unknown targets missing from `state.json`, `ledger.json`, and `overview-state.json` refuse the whole batch. Active overview IDs without an exit class or with a mismatched exit class are refused naming the expected runtime exit ID; portrait carrier IDs (`pt-*` / `portrait:*`) are refused with guidance to record user-grade corrections on backing curated entries; and non-empty `"pairs"` batches are refused while no runtime path reads `applicability-pairs.jsonl` (keeping `-revoke` support for pre-existing pairs unchanged). `-expect` and before/after main-conversation checks evaluate active carriers through `applicabilityMainMatchTarget`.
  - Add optional `Origin` (`json:"origin,omitempty"`, accepting `""` or `"import"`) on `settle.ApplicabilityLogEvent` (`internal/settle/applicability_log.go`) and `whole_system` (`json:"whole_system,omitempty"`) on `applicability-import` event input. `whole_system: true` is permitted only on bare system-root `place` `not_applicable_here` events (both `user` and `reading` grades) on the import path, recording `"origin": "import"` exclusively on those lines while keeping non-`whole_system` imported lines byte-for-byte identical with unchanged content IDs. Bare system-root place exclusions without `whole_system: true` remain refused (instructing callers not to substitute `dimension: "place"` with `all: true`), and existing reading widening guards and live conversational/click correction paths are unchanged.
  - Surface per-row carrier scope notes (`scope`) on carrier rows, per-row runtime warnings (`warning`) on `whole_system` rows (noting that reading-grade whole-system exclusions have no runtime effect until `wire_applicability` is enabled, and that user-grade whole-system exclusions conservatively omit the item across all surfaces while `wire_applicability` is off), and a report note clarifying that `-expect` verification reflects runtime behavior once `wire_applicability` is enabled.
  - Register active ledger and exported overview carrier groups in offline `exit-audit` (`internal/exitaudit/exitaudit.go`, `internal/exitaudit/corrections.go`, `exit_audit_cli.go`) via `Input.CarrierGroups` with frontier-bounded two-level cold backing member loading (`exitAuditLoadCarrierColdEntries`), preventing false `correction_group_missing` and `correction_unverifiable` failures while probing active carrier regressions through `membersReading`, and count imported bare system-root exclusions in `LogReport.ImportedWholeSystemExclusions` (`json:"imported_whole_system_exclusions,omitempty"`, omitted when zero to preserve existing JSON output).
  - **Downgrade note**: `applicability-import` does not create backups automatically; before importing the first `whole_system: true` line carrying `origin="import"`, operators should manually save a copy of `applicability-corrections.jsonl`. If rolling back to `0.7.33` or earlier afterward, replace `applicability-corrections.jsonl` with that saved copy first; otherwise strict log validation on earlier versions drops the unknown `origin` field, fails content-ID verification, and disables all applicability corrections. Prompt versions, ruleset versions, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.33

- **Deterministic wire node-ID alignment, `assistant.session_places` resolution, and grade-aware disposal on `memory.entries`.**
  - Add a pure deterministic coordinate aligner (`internal/memsrc/wire_node_align.go`) backed by an immutable `WirePlaceIndex` (exact conflict-poisoned KB project index without substring matching, `system="persona"`, `space` slug preserving `{system:persona}` main-conversation provenance and `{space:main}` explicit exclusion, bare conversation/todo `task` IDs, two-tier evidence + KB `project` alignment, and same-set deduplication with user-grade inheritance and cross-set collision detection) without mutating emitted place IDs.
  - Wire bounded batch `assistant.session_places` resolution (`internal/convsrc/reader.go`, `wire_places_cache.go`, gated on `wire.HubCapabilityAssistantSessionPlaces`, `<= 200` bare IDs per request across assistant conversations and agent session IDs, silent fallback on absent capability or `unknown_method`, preserving cached coordinates on transient errors, and zero RPCs on the `memory.entries` read path). Remapping a segmented or child session to a different public `logical_id` is allowed for both user-grade and reading-grade entries and recorded as coarsened under the dedicated `logical_root` reason (`aligned_coarsened_reasons`, separated from `project_slug` and `same_set_merge`). External coding-agent sessions (`agents/<machine>/<session>`) are not resolved by `assistant.session_places`, route conservatively through `resolveWireWhereIssue`, and are counted separately under `aligned_unaligned_agent_sessions`.
  - Unify all Hub pre-check and coordinate alignment failures through `resolveWireWhereIssue` with user-grade vs reading-grade separation (user-grade exclusions, reinclusions, dropped exclusions, user×user collisions, and unaligned pure-seed or user-narrowed limited positive scopes omit the entry whole with entry ID recorded; reading-grade failures widen cleanly with zero orphan `reincluded` nodes) and expose `aligned_exact`, `aligned_coarsened`, `aligned_coarsened_reasons`, `aligned_degraded`, `aligned_no_send`, `aligned_no_send_ids`, and `aligned_unaligned_agent_sessions` on `WireApplicabilityAudit` and `exit-audit`.
  - Decode KB project `dirs` (`<machine>:<path>`) through `kbsrc.Meta`, `entry.KBProject`, `store.ReadProjection`, and `curate/exits.go`; expose `ConversationPlaces` and `SessionPlaces` on `internal/convsrc/reader.go` (leaving `Hub.Conversations` and `Conversation` unchanged from previous releases) with direction-leader `space=""` geometry, `include_archived=true`, `limit=200`, fixed early `ConversationPlacesDefaultSince`, and explicit pagination truncation errors.
  - Add a lightweight atomic sidecar (`wire-places-cache.json`) with singleflight async refresh on startup, `Publish` (TTL-gated), and `kb.changed(projects)` (KB-only refresh without re-paging conversations), monotonic index-publication generations, a dedicated write-barrier lock integrated into the bounded 8-second `app.Close()` shutdown window (atomic temp-file + sync + rename so timed-out shutdown never leaves a half-written sidecar), read-only loading in `exit-audit` gated on `memory_applicability` capability (omitting `places_cache_*` when `-wire-hub-caps none` and reporting filename-only `places_cache_reason` errors alongside `places_cache_status` as `loaded`, `missing`, or `discarded`), and wholesale discard of corrupt/truncated/expired sidecars. Prompt versions, ruleset versions, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.32

- **Collect class-member leaf provenance across hot and cold tiers, gate per-observation promotions on threshold crossing, and filter cold leaf summaries during cutoff slicing (`internal/ledger`, `hardeval_l1.go`).**
  - Extract shared read-only hot-member and cold `MemberSummary.Ledger.Leaves` visitors (`visitClassMemberLeaves`, `visitHotClassMemberLeaves`, `visitColdClassMemberLeaves`, `isLiveClassLeafMember`, `quoteDedupKey`) in `internal/ledger/v07_provenance.go`, reused by `LeafEntriesV07`, `CollectLeafProvenanceV07`, `ViolationRouteV07`, `CollectRuleProvenance`, `HydrateFromEntry`, `HydrateRule`, and `needsRehydration`.
  - When a live `grain == "class"` backing entry carries no inline `Evidence`, aggregate genuine non-S6 direct user quotes from live non-abstract hot member entries and cold `MemberSummary.Ledger.Leaves` (skipping inactive class roots and hot member IDs already present in `st.Entries`), deduplicating quotes across direct evidence, child members, and hot/cold tiers via the canonical `(day, ref, quote_hash)` key while merging days/weeks/scene types in a single sort pass (`mergeSortedUnique`). `grain == "abstract"` entries remain strictly 1-hop (no 2-hop drilldown), and missing cold summaries fail closed without reading cold-tier segment files (hot and direct evidence deduplication may resolve externalized quotes via `st.QuoteOf`).
  - Reuse the same class-member leaf visitor in `HydrateFromEntry`, `HydrateRule`, `hasDistinctCrossDomainEvents`, and `needsRehydration` (`internal/ledger/map.go`) so hydrated `nil`-state and live-state evaluations converge for class-backed rules (hydrated class-leaf days, weeks, and scene types are observed by subsequent `nil`-state evaluations).
  - Unify per-observation promotion checks across `RecordWithPolicy` and `AccountFromEntryWithPolicy` (`internal/ledger/account.go`) so in-place standing promotion and hard escalation fire only when a single direct observation itself transitions a rule from ineligible to eligible; pre-existing already-eligible backlog rules and aggregate entries (`Class` or `Abstract`) without direct inline evidence defer to bounded batch re-evaluation.
  - Preserve class-entry domain fallback in `hasDistinctCrossDomainEvents` when a class entry yields zero resolved leaf quotes (e.g., cold members without a materialized summary), keeping `nil`-state and live-state cross-domain results consistent.
  - Filter `MemberSummary.Ledger.Leaves` strictly before `cutoff` in `sliceStateBeforeOpt` (`hardeval_l1.go`) without mutating source entries so time-sliced offline evaluations never observe post-cutoff cold leaf quotes.
  - Prompt versions, ruleset versions, ledger schema version, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.31

- **Clarify inline comments, synthetic test fixtures, and descriptive UI/CLI wording.**
  - Rewrite comments and synthetic test fixtures across `extensions/enkeep-memory` entrypoints, `internal/hubapi`, `internal/signals`, and supporting packages, and use descriptive labels in ledger UI text, CLI help/report wording, and settle reason messages.
  - No changes to runtime behavior, CLI flags, persisted formats, manifest settings schema, prompt versions, ruleset versions, `sdk/`, or the root marketplace catalog.

## 0.7.30

- **Tighten ledger circuit-breaker resolution, add guarded redaction polarity cues, and bound weekly auto-promotions (`internal/ledger`, `internal/entry`).**
  - Update `ledger.State.CircuitBreakerFor` (`internal/ledger/v06_engine.go`) to skip rejected-lineage tombstones whose `LedgerRef` is empty or does not resolve via `s.Resolve` (after trimming whitespace), while continuing to count resolvable rules (including retired rules retained in `s.Rules`) in their own `(memory_class, origin)` sub-channel and leaving lineage resurrection blocking (`IsLineageTombstoned`) unchanged.
  - Add a standalone redaction branch (`redactVerbRe`) paired with a negation and waiver guard (`redactRelaxRe`) in `entry.ClassifyPermissionPolarity` (`internal/entry/v06_classify.go`), covering strict English and Chinese redaction verbs evaluated after the highest-priority `grant_or_relax` detection while falling back to pre-existing polarity checks when a waiver phrase matches and leaving `restrictVerifyRe` unchanged.
  - Add `ledger.State.EvaluateAutoPromotionsBounded` and per-pass batch caps (`AutoPromoteMaxTotalPerPass = 5`, `AutoPromoteMaxHardPerPass = 2`) ordered deterministically by origin tier (user-authored/edited/confirmed, confirmed seed, direct extracted/other, corroborated assistant-note clue), `restrict_or_verify` polarity, evidence count, earliest first-seen day, and rule ID; wire `ledger.Map` (`internal/ledger/map.go`) to the bounded pass, log per-pass promoted/hard/deferred counts in active mode via `MapOptions.Logf`, and add `hasPendingAutoPromotions` so rules deferred by the cap are re-evaluated on subsequent passes even without new evidence (keeping per-observation evidence accounting, rule merges, offline migration, and explicit manifest application uncapped).
  - Prompt versions, ruleset versions, ledger schema version, manifest settings schema, `sdk/`, and the root marketplace catalog are unchanged.

## 0.7.29

- **Clarify inline code comments, test names, assertion messages, and synthetic test fixtures.**
  - Rewrite Go comments across `extensions/enkeep-memory` so they describe runtime behavior directly and stay aligned with adjacent code, with zero non-comment production code changes.
  - Rename test functions, test files, test fixture identifiers, and assertion failure messages to describe tested behavior directly while keeping total test counts, assertion semantics, and CI-registered test names unchanged; switch offset-dependent `internal/convsrc` test zones to fixed UTC-8 and refresh synthetic test placeholders and documentation (`CHANGELOG.md`, `docs/claims-rollback-runbook.md`, `internal/entry/CONTRACT.md`).
  - No changes to runtime behavior, manifest settings schema, prompt versions, ruleset versions, `sdk/`, persisted file formats, or the root marketplace catalog.

## 0.7.28

- **Throttle daily Stage 2 checkpoint saves, enforce state-before-done persistence ordering, and drain active checkpoints on shutdown (`internal/curate`, `internal/store`, `app.go`, `main.go`).**
  - Replace unconditional per-unit `Store.Save()` in `Curator.RunDailyWithPriorRefusals` with a 60-second checkpoint interval (`dailyCheckpointInterval = 60 * time.Second`) triggered only when units mutate state (including digestion, replay, refusals, rejections, cleared stale unparsed rejections, claims reread marker/backup changes, cached re-ingestion, and recording tracks), while keeping mandatory checkpoints at Stage 2 end (before releasing `AcquireItems`/`AcquireDone`), background pause, model outage, and context cancellation (without recording `ModelPause`).
  - Persist `events.jsonl`, `quotes-v3.jsonl`, `items-v3.json`, and atomic `state.json` strictly before appending `done-index.jsonl` inside `Store.saveStateFileLocked()`, and call `Store.DiscardDirtyDone()` before releasing `AcquireDone()` on uncommitted exits in daily Stage 2 so `done-index.jsonl` never advances ahead of `state.json` on the daily path.
  - Reuse valid on-disk `raw/<key>.json` answers during daily crash recovery (and skip redundant prefetching in `prefetchWindow`) so re-processing uncommitted units issues zero daily model calls (stored rewrites are reused when present; a unit whose previous rewrite call failed may retry one rewrite call). Clear prior rejections scoped strictly to the re-ingested part key (`clearRejectionsForKeys([]string{key})`) so post-state/pre-done replay remains idempotent across items, entries, digests, rule ledger sightings, and rejections.
  - Coordinate active background passes in `app.Close()` with `runCtx`/`runCancel`/`runWG`, `sync.Once`, and a shared 8-second total shutdown deadline (6-second active-run budget) across active passes, background workers, and store close, keeping `SIGINT`/`SIGTERM` masked across `ext.Main` return until `a.Close()` finishes and skipping store close on timeout so atomic `state.json` rename and state-before-done ordering preserve consistency.
  - Prompt versions, ruleset versions, manifest settings schema, `sdk/`, persisted file formats, and the root marketplace catalog are unchanged.

## 0.7.27

- **Bounded reusable HTTP response buffer for paginated session reads and integer-only `signals.Run` diagnostics (`internal/hubapi`, `internal/signals`).**
  - Extract a shared `readResponseBody` helper and `HTTP.doBuf` path used by `HTTP.do` and `HTTP.items` while preserving the existing response size cap, route byte accounting, HTTP status mapping, client timeout, connection reuse, and full-page `json.Unmarshal` semantics and error messages.
  - Reuse a single response byte slice across pages inside `HTTP.items` when the next page fits in the existing capacity (using a 1-byte EOF probe for exact-capacity fits), falling back to `io.ReadAll` when a page is larger and retaining at most one cross-page buffer up to `4 MiB` (`maxReusableResponseBytes`) for the duration of an `HTTP.items` call; pages exceeding `4 MiB` release the buffer immediately after decoding, and non-paged `HTTP.do` calls delegate directly to `io.ReadAll`.
  - Add `RawBytes` and `MaxPageBytes` to `hubapi.ItemsPage` (recorded immediately after each completed page read) and emit three integer-only diagnostic log lines from `signals.Run` via `Options.Logf` (`signals diag gather:`, `signals diag ledger:`, `signals diag dig:`), computing `nofold_fold_bytes` outside the gather loop, `user_own_bytes` directly over `g.userMsgs()` in `ledger.run`, and sampling `runtime.ReadMemStats` and `/proc/self/status` `VmRSS` (`0` when unavailable) only at gather end and dig end without changing `signals.Result`, `signals.json`, `state.json`, or `run.Counts`.
  - Pre-serialize synthetic HTTP responses once during setup in `BenchmarkSignalsRunMemory` so local mock-server allocations do not obscure client allocation behavior.
  - Update `TestStateDigestToolVersionMatchesManifest` to compare `stateDigestToolVersion()` directly against the version read from `persona-extension.json`. Prompt versions, ruleset versions, manifest settings schema, and the root marketplace catalog are unchanged.

## 0.7.26

- **Add read-only `state-digest` and `state-digest-diff` offline CLI subcommands.**
  - Add `enkeep-memory state-digest -state DIR -day YYYY-MM-DD -exec-day YYYY-MM-DD [-runs-since YYYY-MM-DD] -out FILE` to stream `state.json`, `signals.json`, and `model-routes.json` read-only with bounded per-element decoding (`8 MiB` hard cap, sharing the token-skipper helper with `compact_cli.go`) and emit a content-free verification digest containing hot-tier entry version stamps, `reruns`/`force_reruns` lists, canonical SHA-256 correction hashes (`corr-core-v1`), target-day rejections with hot-window comparability metadata (including a 1-day tiering margin), target-day signal refusals and integer `day_stats`, execution-day model-route summaries, run records from `-runs-since` onward, file metadata, and a `hashed` counter for non-allowlisted tokens and malformed structural strings replaced with short hashes.
  - Enforce strict read-only and output-safety guards: reject symlinks and non-regular source files (including FIFOs) via `Lstat` + post-open `os.SameFile`, operate on resolved paths, reject parse errors without echoing file keys or tokens, require `-out` to lie outside the state directory and extension data root inside a private (`0700`, no group/other permission bits) parent directory, write exclusively with `O_CREATE|O_EXCL` (`0600`), and re-verify all three source files (`os.SameFile`, regular mode, size, and `ModTime`) before writing output.
  - Add `enkeep-memory state-digest-diff -before FILE -after FILE` to verify header compatibility (`schema_version`, `hash_spec`, `tool_version`, `prompt_version`, `target_day`, `runs_since`), check zero-regression invariants (duplicate or missing correction IDs, `h_core` changes, non-empty `entry` modifications, `issue` clearing or empty-to-non-empty fills, hot-tier entry `origin_version` changes, and prompt-version stamping on older days based on the latest finished non-dry target-day run), emit informational deltas on stdout, and exit non-zero listing only IDs and rule names on stderr when any invariant fails.
  - Run both subcommands under the minimum `128 MiB` / `GOGC=50` soft memory guardrail (`memguardConfigForArgs`, overridable via `ENKEEP_MEMORY_LIMIT_MIB`). No changes to the `serve` runtime path, extension settings, Hub tools, prompt versions, ruleset versions, persisted file formats, or the root marketplace catalog.

## 0.7.25

- **Refresh illustrative examples in the memory and tier-2 disambiguation prompts.**
  - Update illustrative examples in `internal/prompts/memory.md` (`memory/3` → `memory/4`) and `tier2SystemPrompt` (`internal/graph/resolve.go`), along with the prompt golden hash and tier-2 negative guardrail test literals; prompt rules are unchanged.
  - No changes to runtime behavior, daily/overview/curate prompt versions, ruleset versions, manifest settings schema, or the root marketplace catalog.

## 0.7.24

- **Refine configuration descriptions, documentation, and changelog wording.**
  - Update user-facing configuration titles and descriptions in `persona-extension.json`, the extension guide in `docs/extensions/enkeep-memory.md`, `README.md`, and historical entries in `CHANGELOG.md` to describe behavior in plain functional terms.
  - No changes to setting keys, defaults, enum values, runtime behavior, prompt versions, ruleset versions, or the root marketplace catalog.

## 0.7.23

- **Refresh synthetic test fixtures, comments, and manifest descriptive copy.**
  - Update test fixture strings, inline comments, and documentation wording to use consistent synthetic placeholders and neutral phrasing.
  - Refine the `history_lane.model` configuration description in `persona-extension.json` without changing any setting keys, defaults, enum values, runtime behavior, prompt versions, ruleset versions, or the root marketplace catalog.

## 0.7.22

- **Streaming cross-page work folding, incremental JSON byte counting, bounded dig shown retention, and post-digest reference cleanup (`internal/hubapi`, `internal/signals`, `internal/curate`).**
  - Extract a single `workFolder` state machine in `internal/hubapi` shared by `FoldWork` and `HTTP.items` so paginated folded reads (`q.Fold && q.Through == 0`) fold contiguous `tool_use`, `tool_result`, and `thinking` items across page boundaries without buffering raw work payloads in memory, flushing cleanly at every return point (mid-pagination errors, page-cap truncation, empty sentinel pages, stalled cursors, and loop completion) while preserving raw-item pagination cursors, `thinking`-first fold headers (`ID`/`Seq`/`At`), and unfolded `From..Through` reads unchanged.
  - Share `isEditWriteTool` across `editedFileBytes`, `workFolder.addItem`, and streaming HTTP folding with a zero-allocation ASCII fast path and `strings.ToLower` + `strings.Contains` Unicode fallback for non-ASCII bytes (`>= 0x80`) over the same keyword list, skipping `[]byte`/`string` input copies for unrelated tool calls while preserving the empty-`tool_input` fallback to `it.Text` and removing the unused `editedFile` helper.
  - Replace whole-slice `json.Marshal` byte-length calculations in `signals.gather` (`FoldBytes`) and `signals.ask` (`SegmentBytes`) with `jsonItemsBytes`, reusing a single `bytes.Buffer` and `json.NewEncoder` for exact byte-length parity (including `nil`, empty slice, HTML escaping, and encode-error `0`).
  - Record `minedAnswer.shownCount` before all four `signals.ask` return paths (empty early return, model error, reply parse error, and success) so `st.Sources["tools/segments"].Lines` stays unchanged while shrinking `got.shown` to only items referenced by mined entries and clearing `j.got.shown`/`j.got.entries` after `keepMined`.
  - Release Stage 1 slice references (`units`, `byRef`, `admitted`, `decisions`) after Stage 2 digestion in `Curator.RunDaily` while retaining `nUnits` for active-day and `collectEnd` accounting.
  - Register the three non-race allocation probes under `scripts/ci.sh` `limits`. Prompt versions, ruleset versions, manifest settings schema, and the root marketplace catalog are unchanged.

## 0.7.21

- **Never mark truncated or unparseable model replies as done; unify binary splitting, reporting, and forced-rerun recovery.**
  - Tighten `fromInvalidOutput` (`internal/model`) so only complete, valid JSON objects (such as missing or extra schema fields) are handed over to per-item step checks; empty, truncated, non-JSON, array, `null`, and markdown-fenced replies are rejected.
  - Introduce `model.ErrUnreadableOutput` / `*model.UnreadableOutputError` (distinct from `ErrRefused` and `ErrUnavailable`), classified in `Route.finishUnanswered` and `Hub.legacy` when no candidate answered, no candidate refused, and all failures are `format` or `not_offered`. Skip legacy fallback when single-candidate `fromInvalidOutput` fails or multi-candidate format failures carry the hub's verbatim unreadable/truncation messages (`the reply has no JSON value` or `(the reply was cut off at max_tokens)`), while preserving legacy fallback for schema-validation mismatches on valid JSON objects and keeping mixed chains such as `format` + `timeout`/`error` as transient raw errors. Record per-day per-step unreadable counts under `DayCost.Unreadable` (`unreadable`, omitted when zero).
  - Replace `SplitOnRefusal` with a single shared `model.SplitOn` fixed internally to `model.SplitCauseOf`, keeping existing batch sizes and split depths unchanged, logging split-tree call counts without content, and recording `daily_split_calls` and `signals_correct_split_calls` whenever a split tree runs (including refusal-only runs).
  - Reuse `store.Refusal` and `signals.RefusedCandidate` with an optional `cause` (`json:"cause,omitempty"`) field: refusal records omit `cause` and preserve existing `*_refused*`, `RefusedBatches`, and `RefusedSkipped` counters unchanged, while unreadable records carry `cause: "unreadable"` and render in separate sections on the daily report and health page.
  - Route every downstream step (`daily`, `triage`, `consolidate`, `cards`, `merge`, `abstract`, `review`, `signals_correct`, `ledger_map`, `overview`, `history`, `hardeval`, and `accept`) through the single `model.SplitCauseOf` entry point: validate live daily replies with `parseDailyOutput` before `PutRaw` / `PutDone`; leave unreadable single items in `consolidate` (batch and streaming) and `cards` (locked and unlocked) pending without `flagStandalone` while incrementing `consolidate_unreadable` / `consolidate_unreadable_pending` and `cards_unreadable` / `cards_unreadable_pending` and surfacing a content-free line in daily and weekly reports; keep `seed_sensitive` aborting import on any error; prevent `MergeGroupSigs` / `ContractsSig` from advancing when a batch is skipped as unreadable; record overview unreadable skip counts (`synth_unreadable`, `counter_unreadable`, `contracts_unreadable`, `profile_core_unreadable`, `reconcile_unreadable`, `merge_unreadable`) and surface a content-free notice in weekly and monthly overview reports pointing to manual periodic overview rerun; validate `ProjectUnit` before archiving fresh history replies; fix `consolidateItemsUnlocked` (`internal/curate/weekly.go`) so JSON field type mismatches run `deterministicMerges` instead of dropping merges; and have `Revalidate` skip daily `Done` records whose stored raw reply fails `parseDailyOutput`.
  - Recover historically unparseable zero-count daily `Done` chunks during forced reruns (`State.ForceReruns`) via `buildForcedDayDone` + `dailyForcedPlanWithLang` (shared by both bounded-window prefetch and sequential digestion) and `replayForcedWithTrack`: stream one zero-count raw file at a time, re-send only unparseable chunks (counted in `digest_unparsed_requeued`), replay intact siblings and valid empty replies with zero model calls, clear only stale hot `answer/schema` rejections on recovery while preserving newly recorded rejections, respect forgotten sources (deleted in the knowledge base and scrubbed by `ForgetSources`), and perform zero extra raw scans on normal daily runs.
  - Prompt versions, ruleset versions, split policies, and the manifest settings schema are unchanged.

## 0.7.20

- **Per-group applicability reading wired behind the transitional `claims_read` switch (default `off`).**
  - Add the `claims_read` setting (`off` | `shadow` | `on`, default `off`, overridable via `ENKEEP_CLAIMS_READ=off|shadow|on`, hot-reloaded on `UpdateConfig` with normalized change detection and single-snapshot request capture with no package-global mode mirrors; unknown runtime values normalize to `off`). Add explicit `-claims-read <off|shadow|on>` (flag > `ENKEEP_CLAIMS_READ` > command default, failing non-zero on unknown values across all offline commands including `review-bundle`) with `claims_read` / `claims_read_source` diagnostic provenance across `exit-audit`, `exit-gate`, `exits`, `applicability-import`, and `review-bundle` (`exit-audit` and `exit-gate` default to `on`, print `audited with claims_read=<mode> (source: <source>)` on stderr, and report `claims_audit.status="not_applicable"` with `reason="claims_read=<mode>"` when explicitly invoked with `off` or `shadow`; `exits`, `applicability-import`, and `review-bundle` default to `off`). Under `off` and `shadow`, all session/hub/static-exit payloads and persisted state (including durable self-card freeze keys and `off` overview shadow snapshots) remain byte-for-byte identical to prior releases, while offline diagnostic outputs intentionally include mode provenance (`exits` stdout `claims_read: <mode> (source: <source>)`, `review-bundle` `summary-v04.json` `claims_read` / `claims_read_source`, and `exit-audit` / `exit-gate` JSON fields + stderr line); `memory.entries` / self-card reads perform zero extra disk reads or `stat` calls under `shadow`, and background passes under `shadow` emit count- and ID-only telemetry (never raw entry text) with overview shadow snapshots tagged `source_switch: "claims_read"` separately from `applicability_merge`.
  - Implement `exitline.ReadingFromEntriesResolved` as the single reading entry point (using canonical `store.EntryLookup`, trimmed `settle.DefaultCorrectionGroupID` preserving `-ap<N>` split-sibling identity while `curate.SameTextGroupID` keeps `-ap<N>` stripping for `applicability_merge`, `settle.ContractTopEntries` pruning only direct live leaf overlaps while preserving sub-containers and grandchildren, `settle.BuildContractMembers` for 2-level live member expansion, and pass-scoped `O(1)` `settle.ApplicabilityCorrectionIndex` lookups), setting `PerEntryCorrections=true` iff `claims_read=on` and the correction log loaded cleanly. Wire `memsrc` (standing, recall, trace, self-card surface, and `wire_applicability`), static export files (`internal/export`: `instructions.md`, `projects/<slug>.md`, `skills/*.md`, `inbox/context.md`), person portrait cards (`internal/people`), KB person-page writeback and curator card/tip accessors (`curate/cards.go`, keeping the extension's own UI unfiltered), `overview`, `ledger`, `portrait`, `exitaudit` (pruning reached top leaves under `claims_read=on` while preserving raw baseline tops under `off`/`shadow`), `exit-gate`, `exits`, and `applicability-import` through this entry point.
  - Enforce unified conservative omission on context-unaware and synthesized exits under `claims_read=on`: evaluate all three applicability dimensions (`where`/`who`/`when`) independently (`settle.ReadingUserPartialExclusionReasons`) using one shared group restriction-grade classification (`where`/`who` log user exclusions, pure-seed limited place scopes under `seed_limited_scope_where`, direct/`about_me`/`onboarding` unresolved to-do bounds, and differing user-grade `when` windows where at `now` some occasions are active and some are already inactive — differing windows all currently active emit normally; reading-grade-only restrictions emit normally); verify every active dimension at the wire boundary so any degraded user-grade dimension omits the entry whole; emit widest `when` plus an untruncated per-place deadlines text clause when wire applicability is active (shortening only body text to fit `MaxText`, and omitting user-grade clause overflows whole under `deadlines_clause_over_max_text`); and route all synthesized surfaces (`profile:*`, `portrait:*`, self-card slots, person portrait cards, KB person-page writeback, and curator card/tip accessors) through `exitline.CheckSynthesisSources` regardless of `wire_applicability`, omitting untraceable synthesized items (`profile.Summary.Recent`) under `synthesis_source_untraceable` and reporting unified `synthesis_filtered_*` telemetry in offline `exit-audit`.
  - Make `applicability-corrections.jsonl` fail-closed across all exits and lifecycle passes (retirement, `settle_v2`, overview): align reader and writer on a 1 MiB max line length (`settle.MaxApplicabilityLogLineBytes`), reject partial prefixes on unreadable/malformed/truncated/oversized logs by skipping persistent KB person-page writeback proposals under `claims_read=on` (`people_writeback_skipped_log_unreadable`) while falling back read-only exits and lifecycle passes to `off` and withholding wire triples, surface count/stopped/reason status in `enkeep_rerun_status`, and fail the `log_unreadable` hard check in `exit-audit`.
  - Track normalized `claims_read` mode and correction-log version in memory cache keys (`extrasCacheKey`, person portraits cache, self-card freeze cache, `memsrc` pool/standing caches, wire pool keys) and in the durable daily self-card freeze ledger under `on` (keeping freeze keys under `off` and `shadow` and `overview` shadow snapshots under `off` byte-identical to prior releases). Wire per-group retirement (`curate/thresholds.go`), slot settlement (`curate/settle_v2.go`, self-card slot inputs), and overview promotion (`internal/overview`) through once-per-pass indexed lookups; deduplicate birth-channel checking onto `entry.ClaimBirthChannel` / `entry.ClaimBornRowsOnly`; add `settle.CheckHubSystemMapping` / `FoldForWireForHub`; and document `FoldForWire` `user_exclusions_over_32` omissions, `shadow` overhead, synthesis traceability, and `claims_read` + `wire_applicability` rollout guidance. Prompt versions, ruleset versions, and the root marketplace catalog are unchanged.

## 0.7.19

- **Bounded-window streaming prefetch for daily curation (`internal/curate`).**
  - Replace upfront batch prefetch (`prefetchWithLexiconAndPrior`) with a single on-demand streaming window (`prefetchWindow`, `W = min(Workers, model.LimitConcurrent)`, default result window `K = 3*W`, `12` at `W=4`) so live `model.Request` objects stay bounded to `<= W + 1` and completed unconsumed `model.Response` objects stay bounded to `<= K` regardless of the day's total admitted unit count (`Workers <= 1` continues using the direct sequential path with no configuration switch).
  - Snapshot all Stage 2 request-building inputs (`Config`, language, graph registry types and predicates, per-unit provenance, recording lexicon, and the pre-Stage-2 ledger digest) on the main goroutine before launching background producer and worker goroutines, keeping request construction in one shared pure helper (`buildDigestRequest`), keeping `Store.Record` usage accounting and progress logging strictly on the main goroutine, and limiting background store access to `DoneHas` (reads in-memory done state under `doneMu.RLock`, with `ensureDoneIndex` taking the write lock if the sidecar index needs initial build or torn-tail repair, serialized against writes).
  - Advance and evict old window slots per part via `Advance(seq)` so refusal splits, wording rewrites, or live registry updates never stall the window head, and cancel/drain all background goroutines cleanly in `Close()` on early aborts (model unavailability, errors, background pause, or context cancellation) so wasted lookahead calls stay bounded by the window instead of running the whole day upfront.
  - Keep on-disk artifacts equivalent to the single-threaded path (`done-index.jsonl`, `events.jsonl`, and `raw/*` raw byte-for-byte identical; `state.json` identical in raw byte length and canonical key-order JSON since streamed Go map iteration order is non-deterministic), preserve the `prefetched %d of %d calls with %d workers in %.1fs (skipped_done=%d)` summary log prefix on `Close()` while appending three integer peak watermarks (`max_live_reqs=%d max_buffered_resps=%d max_in_flight=%d`) at the line tail, and leave `requestKey`, global rate limiting, refusal binary splitting, prompt versions, ruleset versions, and manifest settings unchanged.

## 0.7.18

- **Unified refusal classification across candidate fallback chains.**
  - Consolidate unanswered candidate-chain classification into a single ordered rule in `internal/model` (`Route.finishUnanswered`): once transport/context errors, hub-level unavailability (`assistant_offline`, `permission_denied`, `unknown_method`, `unsupported`), hub holds (`model_paused`, preserved symmetrically across passthrough refusal continuations), all-`not_offered`, and format-only chains are ruled out, any unanswered call where at least one candidate refused classifies as `*model.RefusalError` (`ErrRefused`, not `ErrUnavailable`) regardless of candidate order or whether remaining candidates failed with `format`, `error`, `empty`, `timeout`, `not_offered`, or other candidate-level error codes.
  - Never hand a nonconforming single-candidate `invalid_output` reply to callers when an earlier candidate in the same chain refused; treat it as a `format` failure under the same ordered rule so callers still trigger refusal splitting and recording.
  - Format multi-candidate refusal messages concisely as `"<model>: <reason>; ..."` (model IDs and failure codes only, never message or reply text), while keeping single-candidate empty-fallback wire lists and refusal messages (including empty or whitespace-padded messages) byte-for-byte unchanged.
  - Do not advance cached skip signatures when any batch in the pass was skipped due to refusal across chunked weekly `mergeClasses` groups (`MergeGroupSigs`, which also skips advancing signatures on other batch errors or unreadable JSON replies), `ledger.Map` (`MappedSig`), and legacy/scoped `overview` contract passes (`ContractsSig`), and persist `ledger.Map` refusal counts (`MapResult.Refused`, `ledger.State.MappedRefused`) so declined batches surface on the health and ledger pages and retry on the next weekly pass.
  - Note on fallback outages: when a primary candidate declines and fallback candidates fail with transient errors or timeouts, the unanswered slice is skipped with a content-free refusal record rather than stalling the day; content declined during a fallback outage is not automatically re-read on later scheduled runs and can be recovered by queueing a forced rerun (`enkeep_rerun` with `force: true`) of those days.
  - Prompt versions, ruleset versions, split policies, and the manifest settings schema are unchanged.

## 0.7.17

- **Optional wire applicability triples on `memory.entries` behind capability- and reader-gated `wire_applicability` switch (default off).**
  - Add the `wire_applicability` boolean setting (`persona-extension.json`, default `false`, overridable via `ENKEEP_WIRE_APPLICABILITY=1|0`, hot-reloaded on `UpdateConfig` with pool cache-key isolation and atomic capability/audit snapshots read consistently per request). When off, when the hub does not advertise `memory_applicability` in `HubInfo.Capabilities`, or when `exitline.ReadingFromEntriesResolved` does not supply per-entry corrections (`PerEntryCorrections=false`), `memory.entries` omits `where`/`who`/`when` and remains byte-for-byte identical to previous releases.
  - Fold backing-entry applicability through `exitline.ReadingFromEntriesResolved` (`exitline.ClaimsSource` / `exitline.ResolvedReading`) and `settle.FoldForWire` (enabling `where.reincluded` only when the hub also advertises `memory_applicability_reincluded`, keeping pure synthetic summaries without backing entries unchanged), and convert exclusive valid-time end dates to inclusive hub end dates (`-1 day`) at the wire boundary.
  - Enforce a single conservative wire-boundary disposal path (`resolveWireWhereIssue`): omit entries whole (recording counts, reason codes, and entry IDs only — never entry text) on `FoldForWire` `NoSend` (recording `NoSendReason` verbatim, including `no_groups`, `excluded_everywhere`, and `user_exclusions_over_32`), any fold self-check violation, `exclusion_not_expressible` when `where.reincluded` is unavailable, user-grade `actor_exclusion_not_expressible`, end-date underflow or invalid end date, or any `where` validation/mapping failure while active exclusions are present; degrade only failing dimensions without active or dropped exclusions to explicit `{"mode":"unstated"}`.
  - Compute snapshot-scoped deduplicated `WireApplicabilityAudit` once per pool snapshot on both standard and self-card/atlas (`pageWithW2`) paths (gating per-dimension portrait backing slice allocation behind the switch), store per-pool audits with monotonic snapshot sequence numbers for Hub-serving pools in `enkeep_rerun_status` (preserving warm `poolBase` cache reuse under `selfcard_atlas`), and run the same wire-boundary function unconditionally in `enkeep-memory exit-audit` via one shared evaluation helper (`exitaudit.ResolveWireEvaluation`): `exit-audit` exits 0 only when wire evaluation actually ran and passed (both `-wire-hub-caps none` with `status="skipped"` and evaluation errors with `status="error"` fail `wire_not_evaluated` and exit non-zero, while `wire_fold_violation` fails solely on non-zero fold self-check violations rather than `NoSendReason` omissions; `exit-gate` checks the self-card/atlas surface only).

## 0.7.16

- **Read-only exit audit (`enkeep-memory exit-audit`).**
  - Audit every exit line against the applicability readings through `settle.ReadEntryClaims` / `settle.ReadClaimsMembers` and `settle.MatchClaims`, reading entries with members by the claims contract and listing apart where the exits read them differently today; count dangling references, expired lines, dropped conditions and unchecked lines; measure the per-turn set against its room.
  - Replay the user-grade applicability corrections still in force (after revocations and later opposite answers) by dimension, with probes for a bare system and for "everywhere", and report regressions with no model call.
  - Add a read-only export `Preview` returning the files a compile would write with each line's entry id; compile output is unchanged.
  - Assemble the per-turn extras for `exit-gate`, `exit-audit` and the review bundle through one shared offline function; take line-formatting counts as the shared formatter's `AuditStats`.
  - Nothing in the state directory is written; no setting, prompt version or ruleset version changes.

## 0.7.15

- **Unified exit-line formatting behind an internal switch (default off).**
  - Add the shared `internal/exitline` package assembling exit lines with fixed part ordering (optional prefix, body, protected clauses for applicability conditions/poles/exceptions/notes/unverified markers, and citation tail strictly last), emitting citation tails only for `unstated` place reach (suppressed when evidenced in the current session), never truncating body/condition/exception clauses under byte budgets, and merging same-body entries strictly within the same routing lane using one shared identity comparator.
  - Keep default online behavior byte-for-byte unchanged (`UnifiedLine: false`); when enabled, upstream carriers (`internal/ledger`, `internal/overview`, `internal/portrait`) emit raw fields (including structured poles on `entry.ResidentLedgerItem` and overview-supplied prefixes/clauses on `memsrc.Extra`) so only the final exit layer formats each line once, while standalone formatters call `internal/exitline` directly.
  - Route all overview exit state passing through a single rule (`overview.ExitStateFor`), delegate applicability readings to `settle.ReadEntryClaims` / `settle.ReadClaimsMembers` using `entry.ClaimBirthChannel`, map all unified drop/hide reasons onto canonical `entry.ExitReason*` constants, and cover every `entry.ExitReason*` constant with bilingual labels in `l10n.exitReasonLabel`.

## 0.7.14

- **Per-group claims write, forget, history-era purge, and rollback recovery.**
  - Write per-sighting grouped applicability claims (`Entry.Claims`) on `Observe`, `Merge`, seeds, confirmation proposals, and live-delta drain while keeping existing exit, recall, and retirement readers unchanged; keep `Entry.Count` monotonically non-decreasing across source forgetting, evidence trimming, migration, and history-era purging (except member-backed `Behavior` `Class` entries).
  - Enforce the authoritative day re-read forget-then-insert contract across hot and cold entries with multi-part partial-refusal and mid-unit model-unavailable rollback (`ClaimsReread`, `ClaimsRereadBackups`), and align seed direct-user standing in `internal/settle/applicability_claims.go`.
  - Track monotonic live-delta epoch watermarks (`ForgetEpoch`, `ForgottenSources`, `AuthoritativeReadEpochs`) with two-phase quiescent cleanup so concurrent `RunFast` passes never block behind cold-tier re-tiering and pure hot-state writes never re-tier or mix loaded cold tiers.
  - Add `claims-written.marker`-gated startup rollback recovery from event logs, `history-purge` guards for pending live-delta and active reread backups, `Entry.Claims` string interning, and `memprof -mode claims` for offline heap measurement.

## 0.7.13

- Fix a data race between config hot-reload and concurrent readers.

## 0.7.12

- **Shared `model_fallback` chain, passthrough refusal continuation, and live route reload.**
  - Add `model_fallback` (`[]string`, default `[]`, up to 8 model IDs, no deployment-specific IDs shipped) appended after `model_long`/`model_short` (deduplicated and capped at 8 candidates) on every step using the extension's candidate chain; when empty, the wire `models` list is byte-for-byte unchanged.
  - When a candidate returns a normal response with `stop_reason: "refusal"` on any multi-candidate chain and later candidates remain, record the refusal attempt and continue through the remaining tail (stopping immediately when candidate lists are off, replaced by a custom purpose list, or already at the last candidate). Mixed chains where every attempt either refused or was `not_offered` (with at least one refusal) classify as `ErrRefused` rather than `ErrUnavailable`.
  - Swap immutable `*model.Route` snapshots atomically through `model.RouteRef` on `UpdateConfig` while sharing persistent `routeStats`: in-flight attempts finish on the route they captured, the next call picks up the updated route immediately without restart, and `modelText`, `overviewRunner`, and History Lane's bundle cache (keyed by an atomic `(route, generation)` snapshot) reflect the live route safely under concurrent updates.
- **Deterministic binary-split refusal recovery and content-free trace for `signals_correct`.**
  - Extract shared binary-split refusal helpers (`model.SplitOnRefusal` and `model.ResolveSplit`) used by both `daily` and `signals_correct` while leaving `daily` refusal behavior unchanged.
  - Snapshot `open_issues` before parallel `signals_correct` passes and split refused batches down to single candidates without repeating already-issued calls; single candidates that are still refused are never rephrased or bypassed and persist content-free metadata in `signals.json` keyed solely by `(session, seq, at)` (no bytes derived from message text, cleared on verdict, bounded to 90 days and 500 entries), with counts and records surfaced in `run.Counts` and `run.Refusals`.
- **Cross-prompt forced-rerun backfill and per-day refusal observability.**
  - For days queued with `enkeep_rerun` `force: true` only, Stage 2 builds a key-only per-day index (released after Stage 2), walks the shared binary-split tree preferring current-prompt coverage first and prior prompts newest-first, replays intact stored answers while keeping their original prompt provenance, snapshots the pre-Stage-2 ledger digest so replay does not invalidate prefetched requests, sends only never-answered leaves or missing-raw chunks to the model, and avoids stamping `day@<current-prompt>` into `State.Reruns` when prior-prompt answers were replayed. Normal daily runs, non-forced reruns, and `rerun_range` are unchanged.
  - Count missing-raw re-sends (current or prior prompt) in `run.Counts["digest_raw_missing"]`, `run.Notes`, `model-routes.json` (`days[day].missing_raw`), and `CostLines`, alongside per-day per-step `refusals` and `refused_fallbacks` in `model-routes.json` (all omitted when zero).

## 0.7.11

- Replace the example sentences in the daily and memory prompts and the tier-2 disambiguation prompt with neutral wording; prompt versions move to `daily/22` and `memory/3`, so days in the rerun plan (`rerun_range` or queued reruns) are read once more with `daily/22`.

## 0.7.10

- **Add `applicability_merge` switch (`off` | `shadow`, default `off`), read-only shadow telemetry, and applicability-preserving scaffolding.**
  - **Online scope & unreachable `on`**: After upgrading, default `off` behavior stays byte-identical to `0.7.9`; `shadow` executes legacy effective behavior byte-identically (zero `Entries`/`Flags`/`Events` drift) while writing bounded, ID-, scope-, label- and count-only per-run shadow snapshots (no entry text) across `curate`, `ledger`, `overview`, and `portrait`. `on` is intentionally unreachable from configuration and `ENKEEP_APPLICABILITY_MERGE`: both coerce `"on"` to `"shadow"` with warning counters and source-labeled logs across all four packages (`app.go` folds configured `"on"` at init and `UpdateConfig`, keeping `shadow -> on` a cache-preserving no-op; each package folds `ENKEEP_APPLICABILITY_MERGE=on`).
  - **No split siblings or `applies:*` flags**: Writes and reads zero `applies:*` flags and creates no `-ap<N>` sibling entries (`SameTextGroupID` acts as an identity path). Live `EntryHasExplicitGlobal` computes explicit-global ground strictly from the three birth channels (`SelfReport`, `FromOnboarding`, and current-system confirmed non-defaulted `Seed`) with conservative evidence-channel verification (any cross-channel behavior evidence disqualifies birth-channel global to prevent forged-global widening on merge).
  - **Panic-safe, bounded shadow telemetry**: `curate` shadow input cloning, merge evaluation, signature tracking, and recording run inside panic-recovery boundaries reporting `shadow_decision_panic` in `run.Counts` and every `run_summary` line (evicted un-flushed collectors flush their `run_summary` and increment `ShadowEvictedPanicCount`). Per-flush signature tables are capped (2,048 groups × 16 signatures) and released on flush with histograms computed once at flush end. Only differing decisions write `merge_diff` detail lines, capped at **64 lines per `run_id`** across all mid-run flushes (tracked by a bounded 8-run budget table); each flush emits one `run_summary` line tagged with its 1-based `flush_seq` within `run_id` (when reading multi-flush runs, sum additive count fields such as `shadow_decisions_total`, `shadow_decisions_diff`, `shadow_detail_lines_written`, `shadow_detail_lines_dropped`, `shadow_decision_panic`, cell/reason/reach maps, and settle totals across flushes, noting that `same_text_group_sig_upper_bound` and its histogram are scoped to each individual flush). Each package appends to its own `0o600` sidecar (`applicability-merge-shadow-curate.jsonl`, `applicability-merge-shadow-ledger.jsonl`, `applicability-merge-shadow-overview.jsonl`, `applicability-merge-shadow-portrait.jsonl`).
  - **Scaffolding for follow-up packages**: Includes the pure 11-row `DecideApplicabilityMerge` decision engine, `accumulateScopesScoped`/`MergeLeverageScoped`, valid-time-only `settleScoped` with cold-tier streaming support, non-mutating periodic sidecars (`periodic-evidence.jsonl`, `periodic-suggestions.jsonl`, scrubbed by `ForgetSources`), condition-preserving ledger compacts (`map_scoped.md`), tightened overview universal gate (`contracts_scoped.md`, `gateScoped`, light refresh non-promotion), and portrait guardrail `OriginSpace` retention (with `on -> off` rollback rebuild).
- Tests: added pre-change `off` baseline goldens across `curate`, `ledger`, `overview`, and `portrait`, zero-exclusion `off == shadow == env_on` byte-identical parity suites across all modified paths, panic-recovery and per-run memory/disk bound tests, forged-global counterexamples, four-package app-layer `config=on` / `env=on` consistency tests, and `UpdateConfig` `shadow -> on` no-op verification.

## 0.7.9

- **Invert recording lexicon scoring and compute it once per daily pass.**
  Building the per-recording entity hint lexicon (`buildRecordingLexicon`) previously looped over
  every KB project and re-scanned every live entry inside `recordingProjectWeight`, re-running full
  Unicode NFKC normalization (`norm.Q`) on every entry blob and every project needle per project
  for every recording unit and split part (`O(R × |Projects| × |Entries| × |needles|)`).
  - **Inverted scan (`internal/curate/types.go`)**: `scoreRecordingProjects` now normalizes each
    project surface/ID/alias once and scans live `st.Entries` once, normalizing each entry blob at
    most once (and contact names/aliases once). Output of `buildRecordingLexicon(st, budget)` is
    byte-identical to the pre-change implementation (`40b8f26652603c700f50ccb39c7c61ffebf0091c`).
  - **Build once per daily pass (`internal/curate/daily.go`, `internal/curate/prefetch.go`)**:
    `Curator.RunDaily` now computes `sharedRecordingLexicon` at most once at Stage 2 entry (only
    when a model is active and at least one admitted unit is a recording) and shares that pre-digest
    snapshot across `prefetchWithLexicon` and sequential `digestWithTrackAndLexicon` (including
    split parts). Direct single-unit callers (`digestRequest`, `digest`, `digestWithTrack`) retain
    their signatures and compute on demand; direct `prefetch` callers lazily compute once per batch.
  - **Unified `Workers == 1` and `Workers > 1` request keys**: sharing the pre-digest snapshot
    eliminates prefetch cache misses when an earlier unit in the same day shifts project weights
    across the 1 KiB lexicon cutoff, and intentionally aligns single-threaded (`Workers == 1`)
    request keys with concurrent (`Workers > 1`) passes. Hub persisted keys (`Done`, raw
    response archives, recording cursors, `State.Reruns`) do not include the lexicon.
  - **Offline and evaluation cache note**: offline CLI and evaluation harnesses (`model.CLI`,
    `model.Pi`, `model.File` under `-cache` / `-model-dir`) key their on-disk response cache by the
    full request payload (which includes `RecordingLexicon`), so replaying a pre-0.7.9 `Workers == 1`
    cache after upgrading may incur a one-time extra call on recording units whose day crossed the
    1 KiB cutoff, with zero steady-state regression.
- Tests: added synthetic English regressions verifying byte-identical output against a pre-change
  baseline (independently verified against `40b8f26652603c700f50ccb39c7c61ffebf0091c`), exact
  additive `norm.Q` call counts across single builds and `RunDaily` (`Workers == 1` and `4`,
  `R = 0, 1, 6`), prefetch cache hits under a mid-run 1 KiB cutoff rank flip with explicit
  sequential call-order assertions, identical `Workers == 1` vs `Workers == 4` request keys, and
  direct on-demand `digestRequest` calls.

## 0.7.8

- **Isolate single-conversation platform read refusals with retry and proportional safeguards.**
  When the hub refuses reading one conversation or entity (`bad_request`, `forbidden`, `refused`,
  `conversation_deleted`, `permission_denied`, or `not_found` on `assistant.messages`),
  `convsrc.Hub.Messages` and `kbsrc.Hub.Get`/`Day` wrap the error with `ErrReadRefused`
  (`convsrc.ErrReadRefused` / `kbsrc.ErrReadRefused`) while preserving the original `*ext.Error`
  in the error chain (`errors.As`). `Curator.unitsWhereForKindsWithStats` skips the refused unit,
  logs only the unit id and fixed protocol error code (never platform message text, titles, or
  bodies), and continues reading remaining units.
  - **Fast path**: skipped conversations are not marked in `FastSeen` and are retried on later
    same-day fast ticks while other conversations advance their cursors normally.
  - **Daily pass retry-before-skip and proportional guard**: because the platform also reports
    transient logical refusals (`missing_generation`, `unavailable`) under `Code: "bad_request"`,
    the scheduled daily pass retries the first 2 attempts that encounter any refusal under backoff
    (5m, then 15m) before accepting skips on the 3rd attempt (`ErrDailyReadRefusedRetry`, returned
    before acquiring Done/Items). Additionally, whenever `refusedSkipped >= 3 && refusedSkipped > len(units)`,
    `RunDaily` leaves the day open and fails before acquiring Done/Items so a widespread refusal
    never silently drops a day.
  - **Honest skip accounting**: once a daily pass accepts partial skips and completes the day,
    those skipped conversations are **not** auto-retried for that day; private-segment messages
    are already included in their parent logical conversation without loss, and other refusals
    can be re-read when needed via `enkeep_rerun`. Skip counts remain visible (non-zero counts are
    not overwritten by later 0-skip rounds) in `run.Counts["read_refused_skipped"]`, `run.Notes` /
    `dailyReport`, daily/fast summary logs, `Live.ReadRefused()`, and `enkeep_rerun_status`.
  - **Non-refusal errors unchanged**: network/I/O failures, `context.DeadlineExceeded`/`Canceled`,
    `ext.ErrClosed`, `assistant_offline`/`machine_offline` (`convsrc.ErrAway`),
    `conversation_busy`, `rate_limited`, `queue_full`, `invalid_params`, and unstructured errors
    are not mapped to `ErrReadRefused` and keep existing failure/pause semantics unchanged.
- **Add exponential failure backoff for scheduled daily passes.**
  Consecutive non-paused failures of the scheduled daily pass (`period == yesterday`) now back off
  along `5m → 15m → 30m → 60m → 120m` (capped at 2 hours) instead of restarting on every 1-minute
  scheduler tick; historical reruns (`period != yesterday`) are not recorded in daily backoff.
  Successful completion, a `daily_at` change, unpausing `pause_background`, or a process restart
  clears the backoff. While a day waits in backoff, `a.running` stays idle so `history_lane`,
  `RunFast`, and `memory.entries` are not starved (while Monday `weekly` continues waiting for
  yesterday's daily pass to finish), `finishRun` idle reclaim (`memguard.Reclaim("run_done")`) no
  longer fires every minute, and `enkeep_rerun_status` reports active backoff windows.
- **Avoid loading or rewriting `items-v3.json` when the daily read stage fails.**
  `RunDaily` now acquires the `Done` and `Items` sidecars only after `unitsWithStats` and the
  proportional/retry refusal guards pass, so read-stage failures (including `ErrAway`, transient
  errors, proportional refusal failures, and refusal retries) never load `items-v3.json`
  into heap or rewrite it unchanged on deferred release.
- Tests: new synthetic unit and integration tests covering `convsrc`/`kbsrc` error classification
  and `*ext.Error` chain preservation, code-only skip logging, fast-path partial-skip + cursor
  advancement + recovery, daily proportional guard (3 refused vs 0–2 read), daily retry-before-skip
  (2 retries then accept on 3rd, and mid-retry recovery), daily positive Done/Funnel assertions,
  zero `items-v3.json` rewrite on read-stage failure, daily exponential backoff (including
  `ErrAway`/pause exclusion, config reset, rerun exclusion, non-starvation of `history_lane` and
  `memory.entries`, weekly deferral during backoff), and sticky non-zero status skip counts.

## 0.7.7

- **Remove the O(members × body) CPU hotspot in the daily request build.** When a daily unit's
  request was built, every member of a large chat was tested against the assembled shown-line
  body with `norm.Contains(text, name)`; each call re-ran full Unicode NFKC normalization and
  rune filtering over the whole body (tens of KiB) for that one name. On chats with hundreds to
  over a thousand members this made the serial prefetch request-build phase burn roughly one core
  for close to three hours on a day whose total chat input was under 1 MiB, with no model calls
  and no progress logs, and the same work was repeated by the sequential digest pass. The body is
  now canonicalized at most once per request (lazily, only when a member needs the substring
  test) and each member name is canonicalized once; the predicate is otherwise exactly the old
  one (speaker canonical match, the two-rune raw-name gate, `Q(name) != ""`, ordered substring),
  so the injected `Known` people and every request byte are unchanged. The speaker lookup in
  `whoOf` likewise canonicalizes the line speaker once per line instead of per member.
- **Parse the ledger digest at most once per file change.** `digestRequest` called
  `loadLedger().Digest(...)` for every part of every admitted unit, each time reading and
  JSON-unmarshalling `ledger-state.json` (~486 KiB). A new mtime+size-keyed memo on the Curator
  returns the identical digest bytes while the file is unchanged and reloads after an atomic
  ledger save; stat/load failures are not cached. Direct callers of `loadLedger` are unchanged.
- **Skip already-done parts before building the full request.** Prefetch now computes the
  lightweight Done key from the shared line signature first and asks the Done index; a key that
  already exists skips `digestRequest` entirely (JSON serialization, ledger digest, lexicon and
  request-key hashing). The key helper shares the exact signature format with `digestRequest`, and
  a regression test asserts the lightweight key and the two passes' `requestKey` values are
  byte-identical across small, NFKC and multi-part large units.
- **Make the build phase observable.** `RunDaily` logs the read+triage boundary with unit/admitted
  counts and elapsed time; prefetch logs throttled build progress (every 50 units or 15 seconds,
  counts and seconds only — no chat text or names), a build-done summary with parts/skipped/unique
  calls and build elapsed, and the prefetch call summary now carries the call-phase and build
  elapsed times. The end-of-day stage timing line is unchanged.
- Tests: new `internal/curate/daily_prefetch_perf_077_test.go` covering predicate equivalence
  against the pre-fix oracle (NFKC, case, punctuation, single-rune exclusion, speaker/body hits,
  order and one-append-per-member), `digestRequest` integration, key/`requestKey` byte equality
  including split parts, prefetch early Done skip with a control, ledger memo equivalence and
  invalidation, a 500-member × ~64 KiB scale guard, and old-vs-new benchmarks
  (`BenchmarkKnownPeopleOldLoop077` / `BenchmarkKnownPeopleNewLoop077`).

## 0.7.6

- **Fix the History Lane memory guard latching on the lifetime peak.** The
  guard sampled Linux `/proc/self/status` `VmHWM`, the process lifetime peak
  resident set that only rises: after one heavy daily extraction pushed the
  peak above the locked 240 MiB line, `VmHWM` stayed above it for the rest of
  the process lifetime, so every later history-lane round exited at the
  pre-run memory check with zero units (`memory_pressure`). The default
  sampler now reads the live `VmRSS` field through the independently testable
  `parseProcStatusFieldMiB(content, field)` parser (the trailing colon keeps
  sibling fields such as `VmRSSAnon` from matching); non-Linux platforms use
  the live `HeapInuse + StackInuse` estimate instead of `MemStats.Sys`. When
  the real sample is over the threshold, the default guard runs one
  cooldown-throttled (30 s, process-wide shared gate) `runtime.GC()` +
  `debug.FreeOSMemory()` and re-samples once; the round yields only if the
  post-reclaim RSS is still over the line. The reclaim hook and clock are
  optional struct fields, so tests that inject a custom `MemorySampler` stay
  fully deterministic and never trigger a real GC; the cooldown and
  recover/still-over paths are covered by new unit tests.
- **New optional `history_lane.memory_yield_mib` configuration.** The yield
  line is no longer hardcoded at the wiring layer: `HistoryLaneConfig` gains
  `memory_yield_mib` (`memory_yield_mib,omitempty`); `0`/omitted normalizes to
  the locked `history.DefaultMemoryYieldMiB` (240), and `Validate` accepts `0`
  (default) or `128..1024`, rejecting out-of-range values. The value is passed
  into `history.ExecConfig.MemoryYieldMiB` / `NewMemoryGuard`, included in the
  lane config signature and the round-done log (`mem_yield_mib=`), exposed by
  `history-status` (`config.memory_yield_mib`), and added to the manifest
  schema with bilingual descriptions (default 240, range 128..1024). The
  default behavior (240 MiB) is unchanged for existing installs.
- Tests: new `internal/history/memory_test.go` (VmRSS parsing with VmHWM
  ignored, sibling/malformed fields, reclaim-then-recover, still-over yield,
  30 s cooldown skipping repeat reclaim, concurrent gate, injected-sampler
  purity, default wiring); `internal/curate/history_config_lane_test.go`
  (default 240 tracking the engine constant, 128/1024 boundaries, invalid
  values, Normalize and ParseConfig); `history_wiring_test.go` (custom
  threshold passthrough in both directions and signature inclusion);
  `history_cli_test.go` (status exposes the effective value and rejects an
  out-of-range overlay).

## 0.7.5

- **History Lane app wiring and independent routing/limits.** The history executor
  (`RunExecute`, `PurgeHistoryEra`, `ReplayArchiveMonth` from 0.7.4) is now mounted in
  the runtime lifecycle. `history_lane` gains `mode` (`off|shadow|pilot|active`,
  default `shadow`), `model` (a dedicated lane model id that overrides the main
  route chain for lane calls only; empty inherits the route), `effort`
  (`""|low|medium|high`, default `low`) and `max_tokens` (default 16384, accepted
  4096..32768 with an 8192 safety floor). The lane's concurrency/RPM hard caps are
  widened from 4/20 to 8/60 while the conservative defaults stay 2/8, allowing higher
  concurrency and RPM settings without a code change. The lane mounts its own
  `model.Limiter` on a dedicated Hub transport and never uses the process-wide shared
  4/20 limiter; the online daily route is untouched. Scheduled rounds honor the
  low-peak windows, the per-night call budget, the daily-run/pause yield signal and the
  engine's 240 MiB memory yield; shadow mode only archives raw answers and writes
  extract-done markers (no state writes, no queue Ack), while pilot/active commit
  era=history entries through the locked store path with historical-era isolation. New
  `history-status`, `history-purge` (`-dry-run`) and `history-replay` (`-month`,
  `-dry-run`, `-as-of`) CLI subcommands emit structured JSON for observation and
  one-click rollback; purge preserves raw monthly archives and done markers.
- **Core15 hard-rule floor (generic quota balance).** `SelectCore15` now guarantees
  deterministic seats for active hard rules — `status="hard"` ledger rules including
  high-frequency violation-promoted extracted rules (recent 14-day violations or
  cumulative count ≥ 3, even without user confirmation) and lines carrying the `[硬]`
  marker — so a single `[界]` anti-misread layer can no longer monopolize the 15-seat /
  1600 B nucleus. Pinned lines stay first; floor candidates are ordered by violation
  frequency, then no-object-anchor, then stable ID; remaining seats fill by the locked
  cascade; the ≤15 count, ≤1600 B rule segment, ≤8192 B outer cap and cross-carrier
  dedup invariants are preserved with floor-aware byte trimming and deterministic
  `[硬]` tagging of hard-layer lines. Covered by new synthetic tests.

## 0.7.4

- **Self-card and value-free atlas consumption layer (`#1687`).** Adds the `selfcard_atlas` switch (default off). When enabled, the
  resident first block is the frozen self-card and atlas surface: a self card projected strictly from the deterministic settler's
  core-slot current values (≤12 lines / 1.2 KB, each line carrying a caliber qualifier and a channel/year-month
  source label; disputed and unconfirmed speech candidates excluded; the birth-year anchor rendered as-is), a
  value-free memory atlas (≤4 KB per-year timeline skeleton, entity/alias directory, project counts, ≤10
  rule-cluster directory rows and two data-fetch guides; zero slot-value substrings enforced by build-time substring
  filtering and the exit gate), and the ≤15-rule core nucleus with cross-carrier duplicate removal. The
  resident snapshot freezes once per day and breaks immediately on C0/C1 core corrections, with a mutex-protected
  process cache so concurrent pages compile once. The new `enkeep-memory exit-gate` CLI runs four deterministic
  hard checks (resident bytes ≤8192, resident rules ≤15, atlas slot-value leaks 0, self-card labels complete)
  with structured JSON and a non-zero exit. With the switch off, behavior is unchanged.
- **History Lane executor (`#1688`).** Lands the history executor, the event-priority word scan and
  historical-era isolation on top of the queue/fingerprint/dedup foundation; the history lane stays disabled by
  default (`history_lane.enabled=false`).

## 0.7.3

- **Publishes the manifest changes merged after 0.7.2 under a new version.** `0.7.2` was pushed to the package
  registry by the run for `#1684`. `#1685` then changed the manifest's `configuration` and kept `0.7.2`, so the main
  publication refused it again (`new-version archive manifest differs from source`). `0.7.3` carries the same code as
  the current source. What it adds over `0.7.2` is `#1685`: the `settle_v2` switch wiring, the corrections
  log and the shadow comparison.

## 0.7.2

- **Publishes the History Lane foundation under a new version.** `0.7.1` was already pushed to the package registry
  before `#1670` changed the manifest, and a pushed version cannot be replaced, so the main publication refused the
  changed `0.7.1` (`new-version archive manifest differs from source`). `0.7.2` carries the same code as the current
  source:
  - **History Lane configuration and storage primitives (`#1670`).** The `history_lane` settings block (off by default, `shadow` on), its
    validation and docs; a byte-offset index over `done-index.jsonl` so daily runs read Done records on demand
    instead of loading them all; streaming append upserts for Done records; and the `history/` sidecar primitives.
  - **History Lane discovery and dedup queue (`#1672`).** Event-driven dirty set from `kb.changed`, KB discovery and reconciliation
    planning, day fingerprints with `prev`-chain location and first-boot bootstrap, and a durable de-duplication
    queue. With `history_lane.enabled` off (the default), nothing changes.

## 0.7.1

- **Hot/cold storage slimming and streaming cold-tier Daily consolidation.**
  Added read-only `MemberSummary` projections on hot parent entries to cut `Members`/`Counters` transitive hot
  closures, unified `people` hot boundaries with on-demand cold person lookup via the v2 `person_index` segment,
  replaced duplicated 4K/16K page pools with a shared compact pool (`compactItem` + per-room standing overlay),
  persisted `min_reader_version` for explicit downgrade safety (`tier-cold -rehydrate` clears it cleanly), and
  switched Daily consolidation and re-tiering to stream cold segments in bounded batches instead of loading the full
  cold tier into memory.
- **Overview standing migration Policy propagation (`#1650`).** Propagated the active standing `Policy`
  into both `RunShadowStanding` and `syncOverviewSingleSource` migration calls (reading ledger policy outside the
  handler lock to preserve lock ordering), eliminating false `scheme_a_swallowed_new` diffs in shadow dual
  compilation.
- **`memory.entries` and `RunFast` hot-path optimization.**
  - `QuoteSidecar`: reused a single read-only file handle via `ReadAt`, throttled `os.Stat` checks to 1s on indexed
    hits, and added a bounded 4,096-entry (`< 1.5 MiB`) LRU cache.
  - `RunFast`: persisted cursor-only runs (`0` new observations) to an atomic `0600` `fast-seen.json` sidecar instead
    of rewriting `state.json` or invalidating memory caches, restricted fast fetches to `chats`/`agents` via
    `RecentForKinds`, and made `schedule()` non-blocking while primary passes hold store locks.
  - Hub paging: added an O(1) fast-path cache key for `pagePoolView`, singleflight deduplication for cold pool /
    extras / person portraits builds, `ctx.Err()` cancellation checks inside paging loops, and snapshot-scoped
    backfill tag caching for untagged entries.
- **Cleanup and offline evaluation hygiene.** Removed unshipped
  dead paths and added offline Hub/counterfactual evaluation mirrors with
  zero change to default runtime settings (`standing_auto_promote`, `resident_bytes`, `overview_standing=shadow`).

## 0.7.0

- **Hot/cold storage tiering and memory reduction.** Large states (`>= 20,000` entries or with
  an existing cold generation) tier retired, dormant, and older/low-signal candidate entries with their evidence and
  digest bodies into SHA-256-verified append-only segments under `cold/` (`cold/manifest.json`), while keeping hot
  state, exit sidecars, and transitive references in `state.json` (which remains readable by `0.6.2`). Added
  streaming `state.json` decode with string interning, admission-first hub page pool construction, weekly compaction,
  offline peak memory fixes, and the `tier-cold` CLI (`-dry`, `-compact`, `-verify`, `-rehydrate`; disable with
  `ENKEEP_COLD_TIER=off`).
- **Overview single-source foundation and 7-day shadow dual compilation.** Added `migrate-v07` (`-dry` /
  `-apply`), append-only `entity-versions.jsonl` (`ValidFrom` slicing), Depth-1 class-binding governance (never
  binding abstract nodes, committed-rule class quota), unified `CollectRuleProvenanceV07` day/week/scene accounting,
  and `overview_standing` defaulting to `shadow` (writing daily anonymous diffs to `shadow-standing/<day>.json`
  for 7-day review before cut-over to `single`).
- **Lock-free LiveDelta concurrency closure and Band 0 secondary gate.** `RunFast` appends extracted
  observations, Band 0 hot-slot tags, and cursors to `live-delta.jsonl` without blocking on `runMu` or primary store
  locks, opportunistically draining when idle; added the Band 0 secondary admission gate.
- **Correctness fixes.** Improved quote hydration, secret rejection tombstones, and cache clearing across
  updates and rollbacks.
- **Offline evaluation and default-off recall foundations.** Added `hardeval delivery-replay`,
  `f1-audit`, CAR/oracle metrics, and `memprof` heap attribution; merged default-off `recall_e1_min` (`false`),
  frozen `resident_hard_first` (`false`), and offline recall parity fixtures with Tier C unchanged and zero live
  recall behavior change by default.

## 0.6.2

- **One correction counts as one violation.** A correction the extraction split into several L0 entries (a work
  and a life copy of the same message) was counted once per entry, so a rule could read 3 violations on 2 days and
  reach `[硬]` on 2 real ones, and one correction inside 14 days could count as 2. Violations are now identified by
  `(day, normalized quote)` (by ID when the quote is empty): recording, merging rules, the 14-day window, the `[硬]`
  criterion and the exported violation count all count each one once, while different corrections on the same day
  still count separately. Ledgers stored before this read right as they are, and `migrate-v06` rewrites their
  duplicate events and counts (`violation_duplicates_dropped` in its report).
- **Offline evaluator day slices without hindsight.** `collab-run` and `people-delivery` slice the ledger and state
  before each incident day; four leaks are closed: a rule first seen after the day no longer enters through an
  older supporting L0 entry (and its `first_seen` is never rewritten), undated scene types and the promotion basis
  are recounted from the sliced state, an evidence_auto promotion confirmed after the day is proposed on that day,
  and a violation after the day no longer counts through a bare L0 ID older than the day. Runtime code paths are
  unchanged by this part.

## 0.6.1

- **A model portrait is never downgraded.** Start-up, a hot swap and every snapshot's deterministic light refresh
  rebuilt `portrait.json` and, once its basis hash no longer matched the stored one (as after an upgrade or a ledger
  change), saved the deterministic build over the model-polished portrait, losing its confirmed claims, anti-misread
  guardrails and `bio_overview`. A deterministic result (light refresh, forced refresh, or a skipped or failed model
  pass) is now merged into an existing `mode=model` portrait instead: it keeps `mode=model`, the model's overview and
  summaries and every confirmed claim and guardrail the owner has not rejected since, adds what the build found new,
  and keeps the model's basis hash so the next model refresh still polishes again. A second refresh on the same basis
  writes nothing. Start-up only seeds a portrait when `portrait.json` is missing, and an unreadable `portrait.json` is
  left as it is rather than overwritten.
- **`enkeep-memory portrait-refresh -state <copy>`.** Runs the start-up portrait steps offline with no model call
  (`-times 2` for a second hot swap) and prints mode and counts before and after, for checking a data copy.
- **Recency window for the cumulative `[硬]` criterion.** Violation escalation to `[硬]` still fires on 2 violations
  within 14 days; the cumulative criterion (3 violations across 2 days) now also needs the latest violation on or
  before the evaluation day to be at most 60 days old, so a rule that has stayed quiet for longer keeps its plain
  active status. The online accounting path, the promotion engine (and so `migrate-v06` and the shadow manifest),
  the ledger page and the offline evaluator's day slices share the one criterion, and violations after the
  evaluation day never count toward its recency.
- Includes the 0.6.0 follow-up fixes (people delivery reads every page, collab recall over the hub's complete
  read, `-promote-mode` for offline exports, Band 0 ledger rules on memory.entries).

## 0.6.0

- **Unified v0.6 memory architecture.** Forward-compatible types and offline memory tiers,
  the tiered promotion engine with unified idempotent backfill, portrait lineage dedup with shared
  rejection tombstones and read-only derived aliases, the elastic standing allocator with the managed-rulebook
  dedup gate, and ExitTrace lineage penetration.
- **`standing_auto_promote` shadow switch (default `shadow`).** In shadow mode automatic standing promotion,
  automatic `[硬]` escalation and new Band 0 hot-slot rules are recorded in the shadow promotion manifest only;
  `active` lets rules that pass every safety gate take effect. `ENKEEP_STANDING_AUTO_PROMOTE` overrides the setting; a
  settings change applies at once and drops the cached resident extras. In shadow mode an automatic rule no longer
  reaches Band 0 through its 14-day violation count alone.
- **`enkeep-memory migrate-v06`.** `-dry` (optionally keeping the migrated copy in `-out-dir`), `-apply` (atomic,
  idempotent: a second run writes nothing) and `-rollback`, which reverts to 0.5.4 semantics without losing data:
  it strips every v0.6-only field, reverts automatic promotions by `PromotionBasis.Method` and
  `violation_promoted` escalations, keeps legacy `memory_class = ops_runbook` for `env_procedure` /
  `workflow_policy`, and keeps every entry, event, user edit and lineage tombstone written after the migration.
  `-dry` and `-apply` export the shadow promotion manifest with the Stage A summary.
- **Ledger page.** Each rule shows its promotion basis (ISO weeks, scene types, non-S6 quotes, source);
  user/seed `[硬]` and `[硬·再犯升格]` (`violation_promoted`) get distinct badges, the latter with a one-tap
  step-down; the ledger and health pages show the shadow mode state and how many rules wait in the shadow manifest.
- **Rulebook write policies.** The `enkeep` connector declares `write_policies` for `enkeep_rule_upsert`,
  `enkeep_rule_import` and `enkeep_rule_retire` (`reversible`, `resource_arg: "rulebook"`, `ledger: "rulebook"`),
  so the hub runs a rulebook writer's call without a phone card. Hubs read manifests strictly, so the minimum hub
  build moves to one that knows `write_policies`.
- **One `[硬]` tier per pass.** Automatic `[硬]` escalation applies only to rules that were already active when the
  promotion pass began; a rule automatically promoted to standing in the same pass is listed in the shadow manifest as
  blocked (`promoted_to_standing_this_pass`) and may escalate on a later pass. Shadow and active modes now list the
  same `[硬]` escalations.
- **`hardeval people-delivery` follows the hub's recall path.** The people delivery check reads every
  `memory.entries` page (as the hub's complete read does) and ranks decisions_query recall the hub's way, instead of
  matching against page 1 only, where objective `person:fact:<id>` items ranked below page 1 were never found.
- **`hardeval collab-run` decisions-query-sim arm follows the hub's recall path too.** The arm recalls over the hub's
  complete read of `memory.entries` with the hub's ranking and 3,072 B text budget instead of matching page 1; the
  complete read is built once per budget and day and reused across that day's incidents and repeats. The `none`,
  `resident` and `scatter` arms are unchanged.
- **Offline exports follow the configured promotion policy.** `hardeval collab-run`, `hardeval people-delivery` and
  `review-bundle` take `-promote-mode shadow|active` (default `ENKEEP_STANDING_AUTO_PROMOTE`, else `shadow`) and
  project the ledger with the day's state the way the resident exit does, instead of always using shadow without
  state, which hid automatically promoted standing and Band 0 `[热]` rules in active mode. Time-sliced evaluations drop hydrated
  and observed weeks at or after the cutoff. Portrait builds also pass the state to the ledger projection.
- **Band 0 `[热]` ledger rules reach `memory.entries`.** A proposed rule the resident compiler admits to the hot
  slot (active mode only) is now marked standing on the page the hub reads; before, only active and hard ledger
  rules could be, so a hot-slot correction was compiled but never delivered.

## 0.5.4

- **Managed rulebook batch job queue and single-call bulk import tool (zero new hub permissions).**
  - Added an extension-local managed rulebook batch job queue (`<dataDir>/rulebook-jobs/{pending,done,failed}`)
    scanned on startup and every 5 seconds (ignoring hidden/`.tmp` files, rejecting symlinks and payloads over
    2 MiB, and writing `0600` `<job-id>.result.json` reports atomically). Supports single-op and sequential
    `ops[]` jobs (`import`, `upsert`, `retire`, `list`, `render`) through the full rulebook curation engine and
    Hub `assistant.entries.write` / `withdraw` RPCs, resolving the main conversation via `assistant.conversations`
    when `caller_session` is omitted for rulebooks authorizing role `"main"`.
  - Added single-call batch write action `enkeep_rule_import` (up to 200 rules per call, deterministic Tier 1+2
    by default, with pre-card credential validation and `dry_run` preview) to eliminate per-rule confirmation
    fatigue during bulk rulebook imports.

## 0.5.3

- **Managed rulebook curation, Hub SDK alignment, and interactive App UI.**
  - Synced `sdk/go/` from upstream `nwverse/persona@77592e9cd2` (managed rulebook RPC schemas
    `assistant.rulebooks.list`, `assistant.entries.write`, `assistant.entries.withdraw`, narrow scope
    `assistant.entries.write`, and `UIParams.owner_ui_token`) and declared `assistant.entries.write` in
    `persona-extension.json`.
  - Added stateless Hub-backed rulebook curation (`internal/rulebook`, `internal/hubapi/ledger_write.go`) with
    pre-write credential interception, three-tier deduplication and conflict detection, hard line/byte budget
    enforcement without silent truncation, deterministic Markdown rendering, `event.assistant.entries.changed`
    cache invalidation, and `rulebook:*` exclusion during daily personal-memory extraction.
  - Added write actions `enkeep_rule_upsert` and `enkeep_rule_retire` (forwarding `connector.actions.do`'s
    hub-authenticated `conversation_id` as `caller_session`), read-only `agent_tools` `enkeep_rule_list` and
    `enkeep_rulebook_render`, and generic batch import subcommand `enkeep-memory rulebook-import` (`-dry` / `-apply`).
  - Added `persona-view` rulebook management pages (overview, multi-rulebook switcher, grouped active list with
    line/byte budget bars, create/edit/retire/restore actions forwarding `UIParams.owner_ui_token`, Markdown
    preview, and archived supersede history chains) while keeping the 5-tab bar invariant and graceful degradation
    on hubs without the new RPCs or grant.
- **Resilient weekly `ledger.Map` batching and truncation recovery.**
  - Tuned `ledger.Map` defaults (`defaultMapBatchSize=15`, `defaultMapMaxTokens=12000`) and added adaptive binary
    batch splitting with deterministic single-entry (`AccountFromEntryWith`) and compact-only fallbacks on
    unreadable/truncated JSON replies—preventing infinite `S12b_ledger_map` retry loops while preserving T0
    `UserEdited` locks, idempotency, refusal handling, and strict propagation of context cancellation and transport
    errors.

## 0.5.2

- **O(1)-RAM storage, event-log rotation, and hot/cold state tiering.**
  - Upgraded `events.jsonl` to `EventPatch` delta records (`v: 2`) with buffered streaming appends, automatic 16 MiB
    gzip archival into `events-archive/` (with 12-month / 256 MiB retention pruning), and O(line) streaming `Replay`
    and `RewriteEvents` so `Forget` and recovery never read full event logs into memory.
  - Replaced whole-buffer `state.json` serialization and full `State.Clone()` snapshots with streaming `json.Encoder`
    atomic saves and Copy-on-Write read projections (`ReadProjection` + `MutateEntry`) while keeping on-disk JSON
    format 100% compatible.
  - Added `enkeep-memory compact-state` (with `-dry-run`, `-as-of`, and atomic reversible backup) to separate hot
    `state.json` from on-demand `done-index.jsonl` and cold `archive/` segments (`digests`, `rejections`, `digs`,
    `run-reports`, `proposals`, `items`, `entries-cold.jsonl`, and legacy v3 memory backups) with full `Forget`
    scrubbing across all cold archives.
  - Added process-level Go memory guardrails (`GOMEMLIMIT` + `GOGC=50`, cgroup-aware soft limits, and cooldown-throttled
    coarse-grained memory reclamation).
- **12-stage checkpointed weekly engine, lock decoupling, and concurrency optimizations.**
  - Replaced the single-shot locked weekly pass with a 12-stage + batch checkpoint state machine
    (`weekly-checkpoint.json`, `S01_items_age` through `S12_synth_post_weekly` including `S12a_synth`,
    `S12b_ledger_map`, and `S12c_portrait_refresh`). Each stage/batch commits atomically in order
    (`FlushEvents` → streaming `Save state.json` → `weekly-checkpoint.json`), resuming exact remaining stages and
    batches after any crash or restart—including the `S11`→`S12` boundary so `portrait.Refresh` is never skipped.
  - Introduced a dedicated background write mutex (`runMu`) to strictly serialize background passes (`RunDaily`,
    `RunWeekly`, `RunFast`, `RunSynth`, `Forget`, `Revalidate`) while releasing the store lock across all HTTP model
    calls and KB RPCs so foreground UI, `memory.entries`, and explicit tools stay responsive. Merged redundant full
    `settleAll` scans into targeted `settleSubset` updates.
  - Accelerated weekly bottlenecks: `mergeClasses` excludes `Dormant` classes, skips unchanged groups via deterministic
    `State.MergeGroupSigs` SHA-256 signatures, and executes with `<= 4` workers (checkpointing every 5 batches);
    `reviewImpact` runs with `<= 4` workers (checkpointing every 10 batches); `reconcile` deduplicates `Done` refs,
    skips non-KB prefixes, queries `kb.get` with 4-way concurrency while strictly protecting memory against transient
    RPC/timeout errors, and invokes a single streaming `forget`; `autoApply` retains per-proposal WAL durability while
    batching `state.json` saves every 10 proposals; `kb.forgotten` bursts coalesce over a 5-second debounce window.
- **Operational pause controls and runtime observability (zero new permissions).**
  - Relaxed `daily_at` and `weekly_at` regexes to accept `""` (disable automatic scheduling) and added
    `pause_background` (default `false`) to pause all automatic background scheduling and cleanly checkpoint-pause
    running passes at the next safe batch boundary while keeping `memory.entries`, UI, manual actions, and explicit
    on-demand tools 100% available.
  - Added process memory (`VmRSS`, `VmHWM`, `VmSwap`, `HeapAlloc`, `HeapInuse`, `GOMEMLIMIT`/`GOGC`), hot/cold file
    size metrics, threshold alerts (`events > 32/64 MiB`, `state > 110/150 MiB`, `VmRSS > 85% softLimit`), weekly
    checkpoint progress, and pause banners to `enkeep-memory-health`, `enkeep_rerun_status`, and structured per-stage
    / 5-minute heartbeat logs.

## 0.4.3

- **The hub reads the memory again.** `memory.entries` answers the hub only what it uses: the standing set and the
  active entries (candidate and dormant ones are dropped by the hub anyway), at most 25,000, cut in the page order past
  that. Pools above the hub's 250-page limit (200 entries per page) caused the hub to discard the whole read,
  so no entry of this extension reached a conversation's standing memory or a recall. The standing set, its order and
  every answered entry are unchanged; `enkeep_rerun_status` reports how many entries were left out and why.

## 0.4.2

- **Faster `memory.entries` paging.** The sorted page pool and its counts are cached per published state snapshot and
  warmed in the background after each publish, so later pages no longer rescan, re-rank and re-sort the whole store;
  quotes are formatted only for the entries on the returned page. Cheap eligibility checks now run before the
  hot-slot and ops-runbook regexes, the cold-start path is skipped once profile, principle and contract sections are
  all present, and the fast pass saves `state.json` only when something changed. Output, ordering and memory
  semantics are unchanged.

## 0.4.1

- **Profile isolation.** Sensitive `profile:cat:*` sections hold only the user's own records; people-facet records stay
  on the person's card. The world section leads with the user's own facts, and people cards and world relation lines
  between other contacts are capped at one line per person and two in total. `LOW_CONFIDENCE` entries and
  single-sighting `one_off` persona entries no longer reach the profile (the user's own entries are exempt). A
  work-method pattern keeps a stored category only while payload-first rules still find it, so bookkeeping is no
  longer read as personal finance.
- **Compact 4/8/16 KB standing set.** Section shares are now 22/43/35 with elastic profile/principle growth (at most
  25%/47%), shorter `[画]`/`[原]`/`[硬]` tags, compact two-pole principles, and clustering of near-duplicate cold-start
  lines. The `resident_bytes` maximum is raised to 16384.
- **migrate-v04 Phase 1 and graph clean-ups.** Stable persona entries flagged `LOW_CONFIDENCE` and seen once are
  demoted to candidate; known `legal_id` false positives on non-work facets are cleared while real labels are kept.
  Person nodes whose name ends in a software/service suffix are merged into the matching project/system node or
  retyped (reversible via Unmerge).

## 0.4.0

- **Four-tier source authority, six memory classes, and payload-first privacy (`daily/19`).**
  - Introduced four-tier source authority (`T0`–`T3`), six `MemoryClass` categories, `OriginAssistantNote` (demoting
    assistant reflection notes from standing privilege), `IsTrueUserOwned` as the single source of truth for user
    ownership, and `ClassifyOpsRunbook` for separating operational runbooks from standing memory.
  - Switched sensitivity tagging to payload-first classification (`PayloadCategories`), added cron boilerplate
    pre-cleaning, removed legacy `rules_merge.*` and `Handwritten` standing privilege, and upgraded the daily
    extraction prompt to `daily/19`.
- **Entity governance, reversible graph resolution, and dual-lifecycle decay.**
  - Added entity governance with prefix stripping, undirected `collaborates_with` relations, and sunsetting of
    `about`/`same_circle`.
  - Added reversible Tier 1/Tier 2 graph resolution (`resolve.go`) requiring strong naming/alias evidence with bounded
    Tier 2 candidate pairs (`tier2MaxPairs=240`), plus dual-lifecycle decay for transient status (14/30d) and ops
    runbooks (45/60d).
- **L1 profile & contract synthesis, 4 KB three-section standing, and `state.json`-SSOT sensitive profile sections.**
  - Added L1 event-shell stripping, `KindProfileCore`/`SyncProfileCore`, pre-routed chunked `SyncContracts`
    (`<=35` candidates/batch, `contractMaxTokens=12000`) eliminating `max_tokens` JSON truncation, and structured
    `Poles` tension reconciliation (`Reconcile`).
  - Adopted a three-section + hot-slot 4 KB standing layout with clean blank-user cold-start fallback, and enforced
    `state.json` as the single source of truth for profile sensitive sections—excluding `ops_runbook` entries and
    tightening cross-word regexes with gender-neutral wording.
- **In-place migration CLI and review-bundle exporter.**
  - Added `migrate-v04` for reversible in-place migration (Phase 0 atomic SHA-256 backup & byte-exact `-rollback`,
    Phase 1 deterministic clean, Phase 2 rate-limited small-tier resolution/audit/routing, Phase 3 L1 & profile rebuild)
    and `review-bundle` for exporting the 6-deliverable review package (PRs #1324, #1325, #1326, #1327, #1332, #1383,
    #1396).

## 0.3.0

- **Unified principle & contract aggregation architecture (L1).**
  - Refactored `internal/overview` into unified L1 cognitive principles (`judgement`/`workflow`/`persona`) and
    collaboration contracts (`interaction`/`tools` via `SyncContracts`), grounded in deduplicated first-person user
    quotes (`overview/3`), fixed cross-scene and quote-dedup evidence gates, counter-example search without `Choice`
    bias (capturing `Exception` and `Poles`), `Rooted` protection, and subject-ownership privacy tagging.
  - Added online per-contract violation recurrence counts and per-100-decision-cards recurrence rates to
    `enkeep_overview_status(from, to, query)` with no hardcoded rule names or new manifest permissions.
- **Verbatim pass-through for user-confirmed rules and three-bucket standing selection.**
  - User-owned rules (`handwritten`, `self_report`, user-edited) pass through verbatim with intact exceptions into
    standing (`4096 B`) and `memory.entries` Page 1 (`rank >= 820`, enriched occasion/tool subjects) rather than being
    rewritten by L1; L1 focuses on synthesizing new principles and contracts from scattered behavioral events and
    transferring cross-event `Hard`/`Polarity` signals.
  - Three-bucket standing outlet: Bucket 0 Hot Slot (`Pinned`, Fast-Path `fast_hot:<day>` TTL 7d, and post-L1
    unabsorbed high-certainty rules), Bucket 1 Contracts (80%, two-pass anti-monopoly polarity/group caps), and
    Bucket 2 Principles (20%, unified leverage score). Removed legacy `PatternShare=0.25`, `spillFloor=50`, and
    single-entry L0 90–99 hard-rule bidding.
- **Deterministic L0 pre-cleaning and high-purity 1-hop entity skeleton expansion.**
  - Added deterministic boilerplate/template stripping (`internal/relay`, `internal/curate/preclean.go`) and S3 agent
    facet scoping before L0 extraction.
  - Added high-purity 1-hop structural entity skeleton expansion (`internal/recall/expand.go`: whole-word ASCII
    matching `>= 3` chars, generic noun stoplist, shared-hub `depends_on` fan-in pruning), entity-anchored rule
    recall floor (`rank 750–891`), Chinese slug / T2 project block fixes, and enriched subjects on non-standing L1
    patterns for `decisions_query`.
- **Anti-overfit evaluation suite (`hardeval`).**
  - Added time-clean multi-checkpoint `hardeval l1-rebuild`, `-overview-dir`, `decisions-query-sim` real hub Page-1
    tag simulation, cross-pass semantic deduplication and entity-fact priority in two-layer recall, and multi-window
    non-overlapping holdout / entity-ablation extraction.

## 0.2.7

- **Read assistant structured ledger (`S12/ledger`) and sent-as-user provenance (`S13/sent`).** The manifest now requests
  `assistant.entries.read` and `sent.read` and subscribes to `assistant.entries.changed`.
  - Daily passes read active `assistant.entries.list` entries into `ledger/<day>` (and `ledger/<space>/<day>` when
    scoped to another assistant space) with entry-id deduplication, self-write exclusion (`by=enkeep`), per-unit content
    hash cursors, and structured decision details (`selected`, `rejected`, `reason`, `quote`) as high-evidence input.
  - With `sent.read`, archived `kb.day` messages sent by the assistant in the user's name (`SentBy != ""`) are
    relabelled as `voice.Ghost` so AI-drafted sends are not attributed to the user's own words, recalled sends are
    dropped, and `S13/sent` tracks deduplicated provenance counts and a monotonic `SentLedgerID` cursor.

## 0.2.6

- **Rules keep when they do not hold.** An entry's exception (read into its own field) was dropped at every exit, so
  a standing "do not stop to ask" went without "only when it is live, public or deletes data". Rules, ways of working
  and choices now carry it, `（例外：…）`, in the standing set, memory.entries and the exits; the standing line cuts its
  other words first, never the exception.
- **Rules saying one thing in other words are made one.** A rule merge puts the assistant's rules that compete for the
  standing set (settled or hard, across types and grains) to the model together, after each daily pass whose rules
  changed and in the weekly pass. Rules telling the assistant to do the same thing on the same kind of occasion become
  one: the strongest stays, with one sentence for the default and every condition under which it does not hold that
  any of them or the user's lines state. A rule the assistant's own memory or the user wrote is marked covered by it
  instead of merged away, and stands again if the covering rule goes. Every merge is an event and undoable.
- **One class takes at most a fifth of the standing room.** A facet and its type (as the type table names it) is a
  class; no class fills more than 20% of the room, whatever its scores.
- **Rules are found by their occasion.** A rule's subjects carry the words of its moment (派活 / dispatch, 汇报 /
  report, 提问 / ask, 开工 / task…) and its type, so a decisions_query tag of one occasion word brings them in; exit
  A's recall line says to query by occasion before dispatching, reporting or asking.
- **Evaluation.** `hardeval merge-rules` runs the rule merge on a copy of the state (`-before` an evaluation's cutoff).

## 0.2.5

- **The standing set ranks rules by leverage, and gives rules the larger share.** Hard rules scored exactly 90, and
  with over a hundred of them, which ones stood was decided by days of evidence and id: a complaint about slow replies
  stood while a cross-project rule seen on four days did not. Hard rules now score 90 to 99 by their own leverage.
  Times seen add at most 25 instead of 15, so a rule distilled from dozens of observations ranks above one seen seven
  times. Rules take 60% of the room and the understanding 40% (the reverse before) so rules receive more standing budget
  to prevent repeated mistakes.
- **Collaboration evaluation diagnosis.** `hardeval collab-run` records per incident how often an arm was judged a
  wrong action or a needless ask; `hardeval collab-why` lists, for named incidents, the entries closest to what they
  needed, whether each stood or was in the scatter memory, and why not, plus (`-show`, `-diff`) the standing set of
  the day and the scatter lines that did not stand.

## 0.2.4

- **Non-blocking queued `enkeep_mark_wrong`, cutoff enforcement in `patternOut`, and schema-safe report rendering.**
  `applyMarks` now releases `marksMu` before waiting on `St.Lock()` and trims only the applied queue prefix (matching
  `applyReruns`), while `queueMarks` reads the lock-free `Live` snapshot so concurrent or pre-snapshot calls never
  deadlock. `heFilter.patternOut` now passes the evaluation `cutoff` to `entryOut` (with `LastEvidence` fallback when
  evidence entries are absent), preventing post-cutoff overview patterns from leaking into evaluation arms.
  `reportPage` now validates each chunk via `wire.CheckView` with plain-text fallback and a chunk cap.

## 0.2.3

- **Queue `enkeep_rerun` requests while a pass holds the store lock.** Instead of returning `busy` after the user
  approves an `enkeep_rerun` card while a daily or fast pass is running, `enkeep_rerun` validates the date range,
  persists the request to `reruns-queue.json` beside `state.json`, and returns `Queued` immediately. Pending requests
  are merged into `State.RerunQueue` / `State.ForceReruns` (leaving already-queued days intact) as soon as the lock
  frees, before `tick` starts the next day (and on startup if the process restarted), and are surfaced by
  `enkeep_rerun_status`.

## 0.2.2

- **Collaboration evaluation: recall like a search, not every subject.** The recall arms weigh each name in an
  incident by how few entries it points at (a repository's own name over the platform's), and find a world fact by an
  identifier named only in its text. The first version matched every subject, and common names filled the recall
  budget with unrelated rules; weighting by specificity keeps world and people entries in recall when relevant.

## 0.2.1

- **Avoid untracked `MarkShown` writes when rendering the review tab.** Opening the review tab now records unseen
  proposals synchronously via a non-blocking lock when idle instead of spawning an untracked goroutine on every render,
  deduplicates and flushes pending marks when a curation run finishes (or via at most one tracked worker if another
  holder briefly owns the store lock), and skips state and overview writes in the read-only `enkeep-memory page`
  subcommand.

## 0.2.0

The first stable release. It ships what was prepared as 0.2.0-beta.53 (never published), listed below; from now on
releases are numbered without a pre-release suffix (0.2.1, …). The hub sees 0.2.0 as newer than every 0.2.0-beta.N,
so installs on a beta upgrade to it. The beta entries below keep their headings: those versions were published as
pre-releases.

The daily pass looks for the user's own thinking moves first, and the people-and-project skeleton is back in recall.

- **Daily prompt daily/18.** Before anything else it looks for how the user checks a claim (back to the first-hand
  source, a hunch marked as one and tested on data, an over-precise number taken as a weak sign), finds the holes (a
  premise that breaks the conclusion, the premise of a two-option question, what a limit really prevents) and keeps
  to the goal (stop detail that changes nothing, direction before strategy, the main contradiction first), also when
  the lines are not about the assistant. It writes the move, not the episode; how to use one machine or path is a
  tools observation at most. On the same raw input (19 day-batches, blind-judged, sentence only) the share of
  thinking moves goes from 21% (daily/16) to 57–61%, level with the old pipeline's 57%. The new version reads the
  rerun range again.
- **Rules hang on the person or project they are for.** daily/18 puts a rule that holds for one person, project,
  machine or chat in its scope and impact object; the impact object is now one of the subjects memory.entries
  answers, so mentioning that person or project brings the rule in.
- **Relation triples in three kinds.** The skeleton (assigned, depends_on, member_of, collaborates_with, with owns,
  role and reports_to) is in the pool again: ranked by its score in recall, fed to the overview and the evaluations,
  never standing. Only noise (about, same_circle) and passing edges (waiting_on, blocked_by, allocated, serves) not
  seen for 14 days are weak: answered last, out of the pool.
- **Cross-event patterns stand again.** A pattern scores at most 70, so in beta.52 the single entries above it (hard
  rules at 90) and the short lines filling what was left kept every pattern out of the standing set (none at 1400
  bytes, none on the rules side at 4096). Patterns are now offered a quarter of the room first, each side within its
  quota (live copy: 1 of 9 lines at 1400 bytes, 7 of 23 at 4096), and the room one side leaves takes no line scoring
  under 50 (it went to fragments such as a story character). `enkeep-memory hardeval standing` prints the set and why
  each pattern is in or out.
- **Collaboration evaluation.** Incidents are also tagged when avoiding them needs entity relations (mixing up people
  or projects, not knowing who is responsible, missing a dependency), reported in a column of their own; two recall
  arms answer with the standing set plus what the incident's names bring in, with and without the world and people
  entries (the ablation).

## 0.2.0-beta.52 (pre-release)

What stands in every turn is chosen by how far and how long an entry matters, not by how recent it is; the daily
prompt asks for the principle behind a choice. Design: the hub gives the extension's standing entries 1536 bytes and
packs them highest rank first, so the old "thousands standing, newest first" put short fragments in the turn.

- **Leverage (daily/17).** Each observation is labelled with its reach (one-off, a kind of task, a project, across
  projects, every turn), its horizon (days to lasting), the principle behind it (said, or inferred and marked so) and,
  for ③ and ⑥, the dimension of thinking (decision, thinking, reaction, attention, communication). The prompt asks
  not to keep a one-off detail without a principle, and to write an exception as the other pole's situation. Labels merge across
  sightings (the wider reach and longer horizon stay; a stated principle replaces an inferred one).
- **The standing set.** `memory.entries` marks only the set chosen by score as standing: the understanding of the user
  60% and the assistant's rules 40% of 1400 bytes, at most 12 lines, alike lines once, the two sides interleaved
  (docs/exits.md). Every other entry is recalled on demand and carries a line of the user's own words. Overview
  patterns compete for the same set on the entries' scale (at most 70, so long patterns do not fill it); the
  80-pattern standing cap is gone; the profile summary is no longer standing.
- **Two poles, not "unless".** The counter-example check may keep a contradiction as both ends, each in its situation
  (`两端：A时，X；B时，Y`), instead of an exception.
- **Rooted principles are not put to sleep.** A stable entry with evidence in four ISO weeks, or a lasting
  cross-project principle seen on two days, is not made dormant by 40 quiet days: the user is asked once instead.
- **Deep reading works again (S4).** The hub folds a conversation's tool work only when a page is read without
  `after_seq`, and the extension always pages with it, so every deep-reading signal was skipped as "no folded work
  near it". The extension now folds unfolded pages itself, as the hub would. Deep reading costs a model call per
  signal that finds work again.
- **Template lines are not the user's.** A line the user is said to have typed in agents' sessions (S3) that recurs
  word for word in three sessions or more is a dispatch prompt's or the platform's template, not the user's habit:
  an entry resting only on such lines never stands, nor a pattern resting mostly on them. The platform's task-brief
  boilerplate (the credential note, the supervisor's report tool and acceptance list, the result-file line) marks a
  whole text as Persona's. Nothing is deleted; a rerun reads the days again.
- **Corrections weigh, hard rules stand.** A correction of the assistant scores more for each day the user had to make
  it again; one made on two days within a week, or with a ban or anger in the user's words, is a hard rule: it stands
  at once, even as a candidate, and scores at least 90. Alike scores are ordered by days of evidence, then the
  latest, no longer by id.
- **Correction fast path.** Every `fast_minutes` (10; 0 off), when nothing else runs, today's assistant conversations
  are looked at past the last look; one where the user corrected the assistant is read at once with the daily prompt
  (one call, at most 24 a day) and the snapshot is published, so the correction stands in the next turns. The source
  cursors are not moved: the night's pass reads the whole day as always.
- **`resident_bytes`** (1400; 800–8192): the room the standing set is chosen for, so a wider standing room from the
  hub needs a setting, not a release; one more line per 120 bytes beyond 1400.
- **Hard and collaboration evaluations.** `enkeep-memory hardeval collab-build|collab-run` draws real collaboration
  incidents (the assistant's feedback memories, the user's corrections in its transcripts), answers each with every
  arm's memory as of the day before, and has another model judge blind whether the incident was avoided, with fewer
  questions, wrong actions and repeats. `enkeep-memory hardeval build|run` draws held-out questions from a copy of the state (real
  choices first seen after a cutoff: a trade-off, a correction of the assistant, the same judgement in another
  project), drops what a stranger model gets right both ways, and answers them with no memory, the scattered entries,
  the patterns, an external injection text and the new standing set, at the hub's budget and a wide one.

## 0.2.0-beta.51 (pre-release)

- **The profile synthesis is no longer cut off.** Its reply bound goes from 1,600 to 4,000 tokens so coherent
  per-facet descriptions fit within the output budget instead of truncating and falling back to
  the patterns strung together.

## 0.2.0-beta.50 (pre-release)

- **Recent highlights again.** With the overview feeding the profile summary, a facet with a pattern dropped its
  scattered entries, the current-work ones the recent highlights come from among them, so the live summary had none.
  What the user is doing now is kept.
- **Profile page on a phone.** Under each facet's description, at most four sources, each a one-line title cut with
  an ellipsis (a long line was clipped at the screen's edge); a cross-event pattern is marked and opens the periodic
  overview (it opened an entry page that did not exist).

## 0.2.0-beta.49 (pre-release)

- **The weekly report waits for the running overview.** A pass is recorded as tried when it starts, so the report
  took a running week's overview for a failed one and went out without its section (2026-W47). It now waits until
  the pass ends; a failed pass still does not hold it.
- **The profile summary from the overview is synthesised.** After an overview pass the summary is written again with
  the daily pass's one synthesis call, not left as the patterns strung together until the next daily pass.
- **Recent highlights: only what the user is doing.** Only ⑥ entries of a doing or focus type (current work, focus,
  goal) make them; a ⑤ line (a repository's status, a decision on a rule, a colleague's commitment) no longer does,
  even in the user's own words.

## 0.2.0-beta.48 (pre-release)

The periodic cross-event overview (docs/periodic-overview.md): a layer above the daily curation that finds the same
way of deciding across projects, people, sources and weeks, checks it against counter-examples, and keeps it in its
own file. The daily curation and `state.json` are unchanged.

- **Weekly synthesis (L1).** After the week's curation pass, each of the six facets' classes and actions with
  evidence in the four weeks before are projected by time, project, people and source kind and synthesised into
  patterns (at most two calls per facet). A pattern is used only when code counts at least two scenes (projects or
  source kinds), three independent quoted unit·days and two ISO weeks, a capable stranger's default that differs, and
  a counter-example search (likely contradicting entries over sixty days, judged by a model) that does not overturn
  it: an exception makes it `scoped`, recent counter-examples at 25% or more make it `drifting` (not used).
- **Monthly consolidation (L2).** On the first Monday of a month: quiet but often-seen classes looked at again, alike
  patterns merged, the counter-search again for every pattern through the gate; drifting two months running →
  retired, project-bound and quiet for ninety days → `era_closed`. A principle is no longer dropped by the 40-day
  dormancy alone.
- **Light refresh (L3).** On every published snapshot, without a model: a pattern whose evidence the user marked
  wrong, deleted or forgot is counted again and leaves the exits at once; marking it right brings it back.
- **Exit.** Used patterns are answered by `memory.entries` beside the curated entries, connector and contribution
  ids unchanged: `ov:pattern:<id>` standing, rank 950–985; a pattern resting on any categorised evidence or a
  restricted space as `ov:cat:<category>:<id>`, never standing, rank 900, with every category and the space.
- **Weekly report.** The push is a summary of at most 300 characters (the hub refuses a body over 1000, which is why
  the 2026-W47 report was not sent); the full report, with the overview's section, is on the new start-tab page
  Periodic overview, with the monthly ones.
- **Forward check and spot check.** Before each weekly synthesis, the patterns kept so far predict the week's real
  choices (two options, scored by code) against the scattered entries in as many characters and against no memory.
  `enkeep_overview_run` also runs a backtest (patterns from before a week only) and a model's blind spot check kept
  for the user to go over.
- **Tools.** `enkeep_overview_status` (read) and `enkeep_overview_run` (write: weekly, monthly, backtest, audit, or
  sending a week's report again).
- **Models.** The overview's calls name their own chain (`model.Request.Models`): Claude only, a configured long or
  short model of another family is not used for it. Within the shared limit (four at once).
- **Profile summary.** `OverviewBackedProvider` (`internal/overview`) feeds the six-facet summary from the used
  patterns first; a facet with a general pattern no longer lists the scattered entries it was made from, a facet
  with none falls back to the settled entries. The synthesis writes each facet as a coherent description built from
  the patterns, not a few entries strung together (summary version 2, so every summary is written again).
- **Recent highlights are the user's own.** Only ⑥ entries and ⑤ lines in the user's own words with no one else's
  make them, and the model drops any item about what someone else did, arranged or is pushing.
- **One `memory.entries` entry per facet.** `profile:<facet>` carries the facet's description alone, with its
  subjects, and is recalled on its own (not standing: `profile:overview` is the standing one).
- **`page` command.** Also draws the profile summary, the periodic overview and the latest weekly report.

## 0.2.0-beta.47 (pre-release)

Fix View schema validation failures (HTTP 502) on subpages with large data sets:

- **Review tab (`tab=review`)**: paginate pending proposals (100 per page via `Sub` offset) instead of emitting every
  pending proposal at once, which exceeded the hub's 300-item limit.
- **Judgement and workflow facet tabs (`tab=facets`, `facet=judgement|workflow`)**: enforce a page-wide component budget
  across all sections and paginate type groups via `Sub` offset so facets with hundreds or thousands of types stay well
  under 300 items.
- **Run report detail (`tab=reports`, `open=<run>`)**: split reports over 18,000 runes into multiple `markdown`
  components (within `MarkdownComponent.text`'s 20,000-char limit), handle empty reports, and fall back to plain text
  chunks if a report contains disallowed markdown.
- **Preventive schema hardening**: cap person card rows (`cardPage`), entry counter-examples (`entryPage`), graph node
  assertions (`nodePage`), refusal table rows (`health`), legacy judgement rows/members, and long quotes/fields; give
  `open:card`, `open:u7` and `open:u8` rows distinct action IDs.

## 0.2.0-beta.46 (pre-release)

Six-facet user profile summary, mobile-friendly subpage, and `memory.entries` export (no `state.json` schema change; no external seeds required).

- **Six-facet profile summary (`internal/profile`).** Compiles settled entries across all six facets (`interaction`, `tools`, `judgement`, `workflow`, `world` + factual `people`, `persona` + recent highlights) into a readable "Who I am" overview persisted in `profile-summary.json`. Refreshes after each daily pass (single model synthesis call when the input fingerprint changes, with automatic fallback to deterministic aggregation) and initializes deterministically on startup when absent.
- **Pluggable input source (`InputProvider`).** Decouples summary generation from `store.State` via `InputProvider` (default `EntriesProvider`), so future periodic cross-event overview pattern entries can be plugged in without rewriting the subpage or `memory.entries` outlet.
- **Scene-graded privacy isolation.** General overview and six-facet summaries include only non-sensitive general entries (`categories: []`, excluding `people` evaluations/inferences and `life` entries in work-only mode). Sensitive categories (`health`, `finance`, `relationships`, `emotion`, `legal_id`) are isolated per category with full `categories` and `origin_space` metadata and `standing: false` so the hub's scene filter withholds them on lockscreen, outbound, dispatch and third-party scenes.
- **Mobile-friendly profile subpage (`page_profile.go`).** Adds a "Who I am (profile summary)" entry card on the Start tab and a vertical, mobile-readable subpage with overview, recent highlights, all six facet sections, blank-user onboarding guidance, sensitive-section notice, and an instant refresh button.
- **Native `memory.entries` export (`internal/memsrc`).** Exports `profile:overview`, `profile:<facet>`, and scene-gated `profile:cat:<category>` through the existing `memory_sources` / `memory.entries` protocol without changing connector or contribution IDs.

## 0.2.0-beta.45 (pre-release)

Recall denoising, priority ranking and dormancy tuning (outlet filtering only; no entries are deleted from state).

- **Filter low-value weak relation triples from `memory.entries`.** Bare world-facet relation triples with weak
  predicates (`depends_on`, `collaborates_with`, `about`, `member_of`, `same_circle`, `serves`, `assigned`, `allocated`,
  `waiting_on`, `blocked_by`) are excluded from `memory.entries` unless explicitly pinned, edited or confirmed right by
  the user. Substantive relations (`owns`, `decides`, `decided`, `reports_to`, `mentors`, `means`, `committed`) and all
  underlying state entries are preserved.
- **Re-rank `memory.entries` by usefulness.** `Rank` (0–1000, pinned 1000) now weights facet tier (prioritizing
  `interaction`, `judgement`, `workflow`, `tools` and `persona`, balanced with substantive `people` and `world`
  entries), generalization grain (`abstract` > `class` > `durable` > `action`), user authority (self-reported,
  user-edited or confirmed), evidence strength and status so the hub's 1,000-entry fetch keeps the highest-value
  entries first.
- **Tune dormancy thresholds.** One-off/transient entries now go dormant after 90 active days (aligned with
  `ruleDormantDays` and `roleSeedDays`), and established/durable entries (`class`, `abstract`, `durable`, self/person
  facts or multi-day entries) after 180 active days, preventing established memory from sleeping prematurely after 40
  active days.

## 0.2.0-beta.44 (pre-release)

The tools follow the hub's rules for a memory extension (Persona #13532, #13586: `extmgr/memory_sources.go`
`memoryWithheld`, `extension_assistant.go` `assistantMCPServers`). With beta.42 every `enkeep_*` tool was a read tool
of the connector, so declaring `memory_sources` withheld all of them from the assistant's conversations; this
version reads only through `memory.entries`, and the writes are writes.

- **No recall tool.** `enkeep_recall` is removed: the hub reads the entries with `memory.entries`, puts what each
  scene may use in its context, and `decisions_query` recalls more (`memory: [{id, text}]`, ids as
  `memory-extension:<id>`). The per-turn block's look-up line and the package skill now point to `decisions_query`.
- **Writes are actions** (capability `actions`; `actions.list`, `actions.describe`, `actions.do`): `enkeep_rerun`,
  `enkeep_resettle` (applies; no `dry_run`), `enkeep_seed_import` (imports; no `apply`) and `enkeep_mark_wrong`
  (takes `memory-extension:<id>` too). The hub runs them only through its gate: a card on the phone, described from
  the checked arguments and the pages' snapshot (never the store's lock), unless a `connector_gate` rule allows the
  write. A repeated `request_id` answers the first result.
- **Reads are read tools, for coding Agents** (`agent_tools`): `enkeep_rerun_status`, `enkeep_seed_status`, and two
  new previews split off the writes, `enkeep_resettle_preview` (what `dry_run` reported) and `enkeep_seed_preview`
  (what `apply: false` reported). The writes are in `agent_tools` too, as every tool was before. The hub does not offer
  the reads in the assistant's conversations, by design. The connector id and the contribution keys are unchanged.
- **`memory.entries` is tagged.** An untagged page puts none of its entries in any scene (the hub takes each for
  sensitive everywhere), and beta.42's pages were untagged while any entry read before the 0.2.0-beta.40 tagging rules
  was in the pool. Such an entry is now tagged on reading by the same rules on what it carries: its old model label,
  the money words of its text and quotes when it has no label, the identity-paper and legal words, a class's members'
  categories and space, the space's default categories. Its space is the main one unless it or a member says otherwise
  (no unit carried its space before beta.40). The state is not changed. `enkeep_rerun_status` says how many were
  tagged so.

## 0.2.0-beta.43 (pre-release)

Only a tool schema fix; nothing else changes.

- **`enkeep_seed_import` no longer lists an empty string for `expiring`.** Its enum was `["", "recent", "role"]`;
  Gemini rejects an empty enum value (`enum[0]: cannot be empty`) and then refuses every request of a session that
  has the tool, so a Gemini agent with Persona's MCP tools could not call its model at all. The enum is now
  `["recent", "role"]`: leave `expiring` out for no expiry. A caller that still sends `""` imports as before.
  A test checks that no tool here declares an empty string or nothing in an enum.

## 0.2.0-beta.42 (pre-release)

Only the memory source; nothing else changes. This version does not read the unified entries ledger, does not add
to people and things, and carries none of the version planned as beta.42 before (declined by the user on 2026-11-22).

- **The memory source (`memory_sources`, `memory.entries`; Persona #13532, protocol of PR #13547).** The hub can read
  the curated entries one by one, read-only, and grade them by space and scene itself. A page is ordered standing
  first, then by rank, then newest; it ends early with `has_more` and `after` to stay under 1 MB, and is answered from
  the last published snapshot (the call has 5 seconds; a run holds the state's lock for its whole pass).
  - Every entry the text outlets could carry is answered, not filtered by scene: live, not an evaluation or inference
    about a person, not life content when the user chose work only. `status` is `active` for what the exits use today
    (stable, shifting, pinned, written by the user), else `candidate`, `dormant` or `retired`. `standing` is what goes
    into the resident block (the exits' own gate, K22 included). `rank` is the exits' order (sightings × source kinds,
    pinned 1000). `subjects` are the card's person, the object and the scopes' names.
  - `tagged` is true only when every entry in the pool had its categories and space decided by the 0.2.0-beta.40
    rules (a new mark, `tagged`, set when an entry is read or imported, and when one is read again; a class when all
    its members are). Entries from before carry no such decision, so the page says false, leaves out `origin_space`
    and `categories` everywhere, and nothing is made up. `enkeep_rerun_status` says how many are not tagged.
  - The types are local (`internal/memsrc`) until the SDK copy carries `wire.MemoryEntriesParams`,
    `MemoryEntriesResult` and `MemoryEntry`.
  - The four text outlets (the instructions, the project files, the Inbox context, `enkeep_recall`) are unchanged.
  - `enkeep_rerun_status` reads the source as the hub would and says what came back and how long it took.

## 0.2.0-beta.41 (pre-release)

- **Consolidation judges the facets at once.** The daily pass's filing step previously asked the model one batch at a time,
  making it the slowest serial stretch of a rerun day. With the daily pass's workers (4) the facets now have
  their calls out together; each facet's batches stay in order, and building a batch and applying its answer still
  take turns, so what is filed is the same. The process limiter still caps every model call at 4 at once and 20 a
  minute, with the scheduled daily and weekly passes ahead of the reruns.
- **A forced rerun checks the stored answers again.** `enkeep_rerun` with force reused the answers of units read
  before and skipped them, so a day queued after a switch changed showed nothing new. A forced day now runs the checks
  over the stored answers again, without a model call: the answer's old rejections go and what passes now is kept
  (a sighting kept before is found again, not counted twice).
- The daily run logs where its time went (read and triage, digest, consolidate, signals and exits), to find the time
  that is not a model call.

## 0.2.0-beta.40 (pre-release)

- **The ledger as the hub defines it.** The user's entries are read with the RPC `assistant.entries.list` (grant
  `assistant.entries.read`, persona #13106): pages by `after`, the time is `at`, the status says superseded, expired or
  wrong, probes carry the tag `probe`. The legacy route with `cursor` and `created_at` is gone. No personal entry
  visible (the hub shows them only to an extension proven to run on the assistant's computer) is a normal empty read;
  `enkeep_rerun_status` says what the last read found. An owner's "wrong" mark (`assistant.entries.changed`) makes the
  next read leave the entry out. The grant and the event are declared once the SDK's manifest schema (synced from
  persona #13106) lists them; until then the read answers "not granted", which is the same empty read.
- **Every space is collected; categories decide use by scene.** The
  health space's sessions, cards and to-dos are read like any other; nothing is dropped for being sensitive any more
  (K13 decided what was collected; it now decides nothing and is off the page). Entries carry their source space
  (`origin_space`) and categories (`categories`: health, finance, relationships, emotion, legal_id, each with who
  tagged it: the model's label, money words, identity and legal words, the space's default, or the user). The
  daily prompt is unchanged (daily/16).
  - Resident exits (the per-turn rules, the agents' rules, the profile and project files, the person pages) take an
    entry in a category only once the user turns on the new per-category switch K22.<category> (all off), or when
    the user wrote it about themself; a space's content goes there only as a way of working with the AI or as what
    the user is like. A class carries its members' categories.
  - `enkeep_recall` gives an entry in a category only when `categories` names every one of its categories, and
    shows them on the line; evaluations of and inferences about people never.
  - The weekly report and the commitments list leave entries in a category out.
  - The entry page shows the categories and the space, and the user can add or take off a category (only the user
    can take one off; one taken off is not added back by curation).
  - Seeds (E9): an item in a category is imported tagged, no longer left out; credentials and unconfirmed items
    still are.
  - Credentials are never kept, as before. The privacy words setting is renamed 不读名单: messages with them are
    still not read.

## 0.2.0-beta.39 (pre-release)

- **The tab bar fits a phone.** Eight tabs did not fit an iPhone's width; the app then draws them as a
  sideways-scrolling bar, which iOS shifts down by the navigation bar's height and draws under the first cards (half
  the labels hidden, "起步" twice). The bar now has five short tabs (起步 · 六面 · 人物 · 核对 · 待确认); the
  switches, the reports and the older pages are opened from a "更多" section at the end of the start page. The
  section under the bar is titled "各方面进度", no longer "起步" as the first tab is.
- **The start card says what its numbers mean.** Each facet's row counted every live entry not stable as "正在攒",
  dormant ones and the concrete actions under a class included, so ③ read 56 against 1411. It now shows the
  settled entries and those being watched (candidates, a class's actions not counted), and how many of those were
  seen more than once; the footer says once what "观察中" is and that the user has nothing to do. The line "离成条目最近
  的一条还差 1 次", on every row, is gone: it was right (almost every candidate was seen once, and two sightings on
  two days settle it) but said nothing.

## 0.2.0-beta.38 (pre-release)

- **Only days really read count.** A day the model never read (no model, or every unit screened out before any
  call) is no longer an active day, and statuses are settled again after every rerun step, not only when the
  queue empties: a long backfill cannot put entries to sleep on days still waiting.
- **Who said it, in three values.** Every line is the user's, the user's words relayed verbatim (verified), or
  someone else's (an agent, Persona, a probe, pasted material); what cannot be verified is never guessed. A task
  prompt or a relay Persona typed into a session stays Persona's, but the user's words it says it carries (a "用户原话"
  block, "用户说「…」") are now each a line of their own, kept as the user's when the day's own lines of the user (or,
  once the hub has it, its ledger of the user's entries) bear them out; before, K20 dropped them with the relay. The
  correction ledger reads the same way: a session Persona started, a relay or a probe no longer counts as the user's
  correction, and pasted material is taken out. In groups, words in a quote block or a referenced message are not the
  sender's (as in mail).
- **Extraction prompt daily/16.** Each of the six facets gets one line of what counts and a counter-example, at equal
  length. A unit over 12k tokens is read in parts that keep 1k tokens before and after each cut (the same observation
  seen in two parts is one). A short reply of the user's to the AI ("？？？", "又来了", "不是这个") goes to the
  correction judge whatever its words. Days already read are read with daily/16 only when rerun.
- **Marked wrong is a counter-example.** New evidence the consolidation matches with an entry marked wrong no longer
  adds up on it (and so cannot bring it back): it starts an entry of its own marked "once wrong", which earns its
  status from its own evidence.
- **One limit on model calls.** Every call of the process (daily, weekly, reruns, synthesis, exits, trials) waits for
  a turn: at most 4 at once and 20 a minute; the reruns wait behind the scheduled passes, and the weekly pass, once
  due, runs before them. The daily pass makes 4 calls at once; offline trials keep to at most 4 workers.
- **The cost line.** Calls and tokens are counted per day and per model, the reruns apart: each day's daily run notes
  the day's line and the totals, and `enkeep_rerun_status` shows today's and yesterday's lines, the totals, the call
  limit's state, and the reruns' progress (days done, days left, new usable entries resting on the days read). After
  every rerun step, every entry's status is settled again (what `enkeep_resettle` applies).
- **Seeds.** `enkeep_seed_import` imports the user's own profile and rules confirmed elsewhere, in a general format;
  it previews by default and writes with `apply`. Items in the four sensitive categories (by category, keywords and a
  model's reading), with a credential or not confirmed at the source are never imported; an item the curator already
  has marks that entry as confirmed; the rest become candidate entries of origin seed, which reach the exits only
  once the user's own records bear them out on an active day. A hard rule is not turned by counter-examples alone; a
  dating item (what the user does now, a role) goes dormant after 30 or 90 active days with nothing new.
  `enkeep_seed_status` says where the seeds stand. Seeds as a source are switch K21, on by default; a user with no
  seeds has nothing to do.
- **The hub's ledger, when it comes.** The extension reads `GET /api/v1/ledger?by=user` for the user's entries
  (quote, relayed_via, supersedes, expires_at, tag; probes and automation left out) to verify relayed words; a hub
  without it is skipped without a word.
- **The overview card counts entries.** The home card counted the old items (facts, practices and knowledge with
  status active or established), which the current curation no longer fills, so "做事方式" and "知识" read 0. It now
  shows the entries per facet that may go out to the assistant (live, stable, not sensitive: the exits' own gate) for
  the six facets of the plugin page, under the page's names (① 和 AI 的交互 … ⑥ 关于你), then 待确认 and the last
  daily pass in a second row (a stat grid holds six at most). People cards are not counted (they have their own tab).
- **The tools answer while a pass runs.** A daily pass holds the state's lock for its whole run, tens of minutes with
  a real model, and `enkeep_rerun_status`, `enkeep_recall` and `enkeep_mark_wrong` waited for it until the hub gave
  up. The status and `enkeep_recall` now read the pages' snapshot (the status says the snapshot's time and the pass in
  progress with its stage); `enkeep_recall`'s counts moved from the state to `recall.json` beside it (an upgrade moves
  them); `enkeep_mark_wrong` waits a few seconds, then queues its marks in `marks-queue.json` and applies them as soon
  as the pass lets go (or at the next start); `enkeep_rerun` and `enkeep_resettle` wait a few seconds, then say which
  pass is running.
- **A withdrawal is no longer held back by an addition.** Exit A is written at most once a day unless the change
  only takes entries out; a compile that withdrew an entry and also added one waited for the next day, so an entry
  marked wrong stayed in the assistant's block. Now the file is written at once whenever the one out there carries an
  entry that may no longer go out.

## 0.2.0-beta.37 (pre-release)

- **The long-term layer, said plainly.** The extension curates what holds over days; near-real-time working memory
  (what was decided an hour ago, which task runs) is the hub's to bring back after compaction. A ledger of the
  user's decisions, once the hub has one, will be read as a source the next day (interface in
  [docs/exits.md](docs/exits.md)); nothing is implemented for it yet.
- **No more ways-of-working skills.** The `enkeep-ways-of-working-<slug>` skills were loaded no time at all and agents
  never see them. ④ entries that hold across projects go into the per-turn block, those of a project into its
  project block, the rest stay in `enkeep_recall`; an upgrade removes the old directories. `enkeep-machines-and-tools`
  stays, a look-up handbook. The per-turn block is still at most 6 KB; its sections share it by proportion (① 22%,
  ② 8%, ③ 22%, ④ 18%, ⑤ 12%, ⑥ 18%), what one leaves going to the next. An action-grain judgement with its fork,
  choice and what was not chosen or why may go in. What holds only in a known project leaves the per-turn block.
  ⑤ adds a names index (K18) and a fixed line pointing at `enkeep_recall`.
- **`enkeep_recall`** (connector `enkeep`): look up curated entries about a person, a project, a system or a kind of
  task; candidates and dormant entries ranked lower; never a card's evaluation or inference. Only per-day counts are
  kept, shown by `enkeep_rerun_status`.
- **`enkeep_mark_wrong`**: the assistant or an agent marks entries wrong (by id, with a reason) without a card on the
  user's phone; recorded as the assistant's, undone by marking right on the page.
- **Who said it.** In a session Persona started every user-role line is Persona's (K20; before, only the first);
  texts with the hub's context block, the task-handoff boilerplate, a cross-session message or a marked relay are
  Persona's anywhere; short test prompts ("reply only OK, call no tool") are test prompts; pasted blocks are
  material. None of them teach anything about the user.
- **Agent project context reaches the agents.** Project files were named by an ASCII slug with a hash for any
  non-ASCII name, which no knowledge-base slug matched, so projects with Chinese names never got their block. Files
  are now named by the knowledge-base project's id (the slug the hub looks up), entries matched to projects by name,
  alias or id; a name the knowledge base does not have gets no file. ① entries of a project go to its block too, after
  a short general part (K19).

## 0.2.0-beta.34 (pre-release)

- **Sessions seen before are read on reruns.** A runtime lists only its recent sessions (enkeep: active in the last 7
  days, at most 80), so a rerun or replay of an older day did not find that day's agent sessions in the hub's list.
  Every session a pass found in the list is now kept (`seen_sessions` in the state: name, start, last active day) and
  a day up to its last active day reads it too; sessions read before this version are known from their cursors and the
  units a day admitted. The hub forwards a session's items to its runtime whether it lists it or not. Any runtime's
  sessions, not one's in particular. A session no pass ever listed is still not known.
- **The hub's session history is read** (nwverse/persona#11529: `GET /api/v1/sessions?include_inactive=1&since=…`):
  every pass also lists the sessions active from the day's start on, archived, finished and offline ones too, every
  page, and reads them with the live list's and the ones seen before, each once. Scheduled runs (`origin`
  `automation`, or no message of the user's) are left out; sessions that do not say (the node's own Claude Code and
  Codex sessions) are read, their speakers told apart as before. A source that did not list the window in full (not
  honored: unsupported, failed, node_unsupported, offline; or not complete) is recorded for the day and named by
  `enkeep_rerun_status` (day, machine, source, reason); its sessions are read as far as the live list and the seen
  ones have them, and a later pass of the day (a rerun) fills them in. A hub without session history (no `history` in
  its answer, or the query turned down) is read as before, and the status says so. A history row whose items the
  hub no longer lets the extension read (it keeps that for a day, in memory) is listed again and read once more.
  A session read from its start is not asked for on days before its first item.
- **A rerun of a day adds to what it admitted.** Before, it replaced the day's list of admitted units, so the units an
  earlier run read and the rerun no longer saw were dropped from it. Forgetting a source takes its units off every day.
- **A hold of the hub (`model_paused`) is a wait, not a failure.** The call waits until the hold lets go (the hub's
  `until`, at most 5 minutes a wait, 10 minutes a call, ending with the run) and asks the whole chain again, rather
  than count every candidate as unavailable. A call still held then puts its unit back: the day stays open and runs
  again when the hold lets go (daily, triage, consolidation, signals and exits alike), with no failure counted and no
  error logged; the exits stay as they were rather than go out with lines missing. `enkeep_rerun_status` counts holds
  apart from unanswered calls; the page says the day waits for the hold.

## 0.2.0-beta.33 (pre-release)

- **A unit the model could not read keeps its day open.** Before, a unit whose call failed with an error other than
  the model being unavailable was counted in `digest_errors` and passed over, and the day was finished and marked read
  with the current prompt, so a rerun skipped the unit for good. Now the day is not done, as when the model is away:
  what was read is kept, the pass waits with the same backoff, and the day runs again from where it stopped.
- **A chain with a candidate not offered and one not matching the schema** (`model_candidates_failed` with only
  `model_unavailable` and `invalid_output`) asks the purpose's model the old way, whose reply comes back even when it
  does not match, for the step's own checks of each item, as when every candidate did not match. Before, the call
  failed and the unit went unread (for example, when one candidate is not offered and another adds an unexpected extra key to a
  summary point). That extra key is not part of the schema (every summary point is `{text, evidence}` with
  `additionalProperties: false`); the daily prompt will say so with its next version, and the item checks already
  keep a point's text and evidence and drop the rest.
- **`enkeep_rerun` takes `force: true`**: the days are read again even if they already carry the current prompt's
  marker (still past days only, at most 31 per call). Units read before come from the ledger, so only what was not
  read calls the model. `enkeep_rerun_status` lists the days waiting with force; a day leaves the list once its daily
  run completes.

## 0.2.0-beta.32 (pre-release)

- **Builds on an SDK copy from before candidate models.** The candidate parts of model.complete (`models`, `candidate`,
  `attempts`, `model_candidates_failed`'s data) are declared in the extension (`internal/model/candidates.go`) rather
  than taken from the SDK copy, so a repository that has not synced its SDK builds it unchanged. The calls on the wire
  are the same as 0.2.0-beta.31's.
- The size line's setting is titled 「长短分界」 (no implementation word in a setting's title).

## 0.2.0-beta.31 (pre-release)

- **The hub runs the chain.** A call hands its whole chain (`model_primary`, then `model_long` or `model_short` by
  size) to model.complete's `models` (persona #10398), and the hub tries the candidates in order. Each candidate may
  take `model_timeout` seconds (180; the schema's second try included), which replaces 0.2.0-beta.30's
  `model_primary_timeout`. What is counted and logged is what the hub says: the candidate that answered, the model the
  upstream named, and each failed candidate's code and reason from `attempts` / `model_candidates_failed`. When the
  user switched the lists off or replaced them on the purpose, the call is noted "candidates off" or "the user's own
  list". When no candidate matched the schema, the purpose's model is asked the old way and its reply goes to the
  step's own checks, as before. A hub without `models` still gets the old call.
- The SDK copy is synced from persona f7c715f076 (`ModelCompleteParams.Models`, `ModelAttempt`,
  `ModelCandidatesFailed`, `ModelNotOffered`).

## 0.2.0-beta.30 (pre-release)

- **Model routes: a primary model first, a fallback by length.** On a hub whose model.complete takes `models`, every
  text step (daily extraction and triage, weekly consolidation and synthesis, people cards, signals, exit rewriting)
  asks `model_primary` first (none by default: set it to the connection's fast model, a Flash-class one, say). When it fails (an error, a timeout after
  `model_primary_timeout`, 120 s; an empty answer; an answer that does not match the schema; a refusal; the model
  paused), the call goes to `model_long` (default `claude-sonnet-5-5`) if its estimated size is above
  `model_long_above` (16000 tokens), else to `model_short` (default `claude-haiku-5-5`). The estimate is the input
  (system prompt, user turn and schema: a quarter token per ASCII byte, one per other character) plus the room the
  step asks for its answer (`max_tokens`). On a hub without `models`, or when none of the route's models is on the
  connection, a call runs on the purpose's model as before; `model_route: purpose` turns the route off. The exits'
  format does not change. See [docs/model-routes.md](docs/model-routes.md).
- **Each call is counted and logged.** `enkeep_rerun_status` ends with the route and its counts: calls, fallback
  rate, unanswered calls, calls sent the old way, and per model the attempts, answers, failures by reason and average
  time. `model-routes.json` keeps the counts and the last 50 calls, `model-calls.jsonl` a line per call (models tried,
  why each failed, which answered; never what was sent or answered).

## 0.2.0-beta.29 (pre-release)

- **`enkeep_resettle`: settle every entry's status again, as a tool.** The assistant and Agents can call it on the
  `enkeep` connector. It settles every entry (dormant ones too) as of today on the real active days: an active day the
  run ledger proves was never read with the model (daily runs, none with a model call) and no entry rests on is not
  counted, since such days put entries to sleep early before 0.2.0-beta.21. `dry_run` (the default) changes nothing,
  not even the event log, and reports the five statuses before and after, the stable entries per facet and what
  would move; `dry_run: false` applies it. A second call moves nothing. It deletes nothing.
- **Done reruns leave the queue.** Once the queued days are all digested with the current prompt and filed, they are
  taken out of the `enkeep_rerun` queue; their markers stay, so asking for them again still queues nothing, and
  `enkeep_rerun_status` lists only `rerun_range`'s days and what still waits.

## 0.2.0-beta.28 (pre-release)

- **The rerun tools reach the assistant and Agents.** In 0.2.0-beta.27 the connector was `enkeepmemory` and its tools
  `enkeep_rerun` / `enkeep_rerun_status`; the hub keeps only a connector's tools whose names start with its id and
  "_", so it dropped both and no conversation saw them. The connector is now `enkeep`. A test runs the hub's own
  connector checks (`exttest.CheckConnectors`), which fail on such a name.
- The program declares its connector when it starts, as the manifest does; the hub no longer logs that it fell back
  to the manifest's.

## 0.2.0-beta.27 (pre-release)

- **Reruns are a tool, not only a setting.** The assistant and coding Agents can call `enkeep_rerun` (`from`, `to`:
  days to read again with the current daily prompt) and `enkeep_rerun_status` (what is done, what waits, what runs
  now, whether the passes wait for the model or the assistant's computer), through the extension's connector
  `enkeepmemory` (capability `tools`; `agent_tools: enkeep_*`). A call queues the days in the state and returns at
  once; they run as `rerun_range`'s do: one at a time in the background, completed days only, each at most once per
  prompt version, waiting while the model or the assistant's computer is away. At most 31 days per call. A rerun
  reads the user's own sources again inside the extension, sends nothing and deletes nothing, and what it finds goes
  through the same thresholds and review as any day's, so it is a tool rather than a gated write. `rerun_range` (the
  setting) works as before.

## 0.2.0-beta.26 (pre-release)

- **A day the assistant's computer is away for is tried again after a wait.** When the assistant's conversations
  cannot be read because its computer is not connected, the day's pass ends unfinished and waits like when the model
  is unavailable (`model_pause`, now with `what: assistant`), then tries the same day again; before, the day was only
  tried again at the plugin's next start, so a rerun range could pass over it. The page says the assistant's computer
  is not connected, not that the model is unavailable.

## 0.2.0-beta.25 (pre-release)

- **A unit an upstream turns down is split, not lost.** An OpenAI-style upstream answers some requests with HTTP 400
  "the request was rejected as invalid" for what they contain (previously losing the whole unit
  for the day). That reply, and the hub's `model_refused` code, now count as a refusal: the unit is read
  again in smaller parts, and a part refused at the smallest size is recorded as skipped, as for any refusal.

## 0.2.0-beta.24 (pre-release)

- **People pages carry the user's own words and the inferred profile too.** The hub's privacy filter
  (nwverse/persona#6119) keeps a profile's private parts (`[用户原话]`, `[推断·仅供参考]`) out of conversations that
  write to other people: inbox drafting, the Lark agent and conversations an extension opens. With it, an accepted
  person card writes its evaluations and inferences to the knowledge base as well, not only facts and commitments
  (`ProfileViewsReleased`). `engines.persona` asks for a hub built with the filter (`>=202611122324`); a development
  build (0) is not checked. Not covered by the hub's filter, as #6119 says: a conversation reading `profiles.json`
  with its own file tools, an extension's own MCP tools, and paraphrases.

## 0.2.0-beta.22 (pre-release)

Improved compatibility with GPT-style models on the knowledge-base purpose.

- **An observation without its sentence is not lost.** A model that fills a judgement's or a way's fields
  (situation, choice, rejected, why; a machine's pitfall and fix) and leaves `text` out gets the sentence made of
  those fields, nothing added. `text` is no longer required by the daily schema, so the hub does not refuse the
  whole answer for it; an observation whose fields do not say enough is still a schema rejection. The prompt
  (`daily/15`) says every observation has `text`, also when the fields are filled.
- **A reply that does not match the schema is read, not dropped.** When the hub returns `invalid_output` after its
  second try, the reply it carries is taken and each item is checked on its own, as for any answer; before, the
  whole unit was lost for the day.
- **Room for a reasoning model.** The smallest answer limits (triage 400, weekly 1500, dig and rewrite 2000 tokens)
  are 4000: a reasoning model counts its reasoning in `max_completion_tokens` and could be cut off before answering.

## 0.2.0-beta.21 (pre-release)

- **A day the model is unavailable to is not done.** When the hub cannot run the model (model.complete busy or
  unavailable) before every admitted unit of a day was read, the day's pass ends with `ErrModelDown` instead of
  finishing on triage alone: no finished run is recorded, the first-run replay stays on that day, and a rerun_range
  day is not marked rerun. What was read before is kept (the state is saved after every unit). The passes then wait
  (`model_pause` in the state) 10 minutes, doubling up to 2 hours, and try the same day again; the first pass that
  reaches the model clears the pause and the replay goes on from there. Before, a replay ran on through days with
  no model and counted them as read.
- The plugin page says so: "模型暂时不可用" for the first failures, "模型不可用，暂停中" after three in a row, with
  the hub's reason, since when, the next try and the day it resumes from.
- A hub with no model configured for the extension still triages and checks without one, as before.
- Offline replay: a gateway's 429 (no capacity) through `-pi` counts as the model unavailable, so a replay stops on
  that day instead of reading on without the model.

## 0.2.0-beta.20 (pre-release)

- **Agent cursors cover trailing folds.** A day ending in `Fold[From..To]` resumes after `To`, so a folded Hub or
  offline incremental read cannot refold new work into the previous day and skip it.

## 0.2.0-beta.19 (pre-release)

- **Reruns wait for completed days.** `rerun_range` no longer runs today or future dates. Premature or invalid
  daily/synth records and stale rerun markers no longer block the formal daily recovery or post-rerun synthesis;
  synthesis must follow the latest valid daily run.

## 0.2.0-beta.18 (pre-release)

- **Cancellation no longer drops correction issues.** After a successful gather, `signals.Run` checkpoints
  `signals.json` on every later return. A later state save no longer loses those issues to cancellation alone. The
  original cancellation and checkpoint errors remain visible; gather failures still leave partial cursors unsaved.

## 0.2.0-beta.17 (pre-release)

- **Mining failures are not successful digs.** A `signals_mine` error or malformed answer is recorded as `DecSkip`
  with a bounded, redacted reason. The segment's read bytes stay counted, a valid empty answer stays `DecDig`, and
  the existing terminal Dig ID and waiting-hub behavior are unchanged.

## 0.2.0-beta.16 (pre-release)

- **Truncated assistant memory is not read as complete.** Files whose bodies the hub cut or omitted are skipped
  without caching or advancing a cursor. Complete files in the same response are still read, and a later complete
  version becomes eligible.

## 0.2.0-beta.15 (pre-release)

- **A Persona-started session keeps its speakers straight.** Its first message is labelled Persona rather than the
  user. Only the actual first item of a session read from the start changes; later user messages and incremental
  pages keep the user's attribution.

## 0.2.0-beta.14 (pre-release)

- **Private recordings stay private on direct reads.** `Get("recordings", id)` checks the privacy metadata returned
  by that read even when no `Recent` catalog pass has marked the ID. A private detail returns not found; a public
  recording still needs only one underlying read.

## 0.2.0-beta.13 (pre-release)

- **Concurrent tool calls keep their own results.** Signal digging pairs `tool_use` and `tool_result` by the hub's
  Call ID, so one call's failure and result sequence cannot be attached to another concurrent call. Results without
  a Call ID keep the existing sequential fallback.

## 0.2.0-beta.12 (pre-release)

- **Classes merge as broadly as before.** 0.2.0-beta.11 asked the merge for narrow kinds, and far fewer classes
  merged (machines-and-tools classes of the same pitfall stayed apart and never became stable). The merge prompt is
  back to broad kinds; the program still refuses, in ①③④⑥, a merge whose sentence needs two or more alternatives.
- **The AI's lines supply no detail.** When a fact's detail is in another line of the conversation, only the people's
  lines are cited for it, never the assistant's or an agent's draft, which a fact never rests on.

## 0.2.0-beta.11 (pre-release)

- **The user as a person has a test of its own.** A ⑥ line is not asked at which moment the assistant would act
  differently (understanding has no such moment) but whether it is a specific fact about this user: background, role,
  what they work on or aim at, their circumstances, a specific view or habit. Lines true of almost anyone are kept
  out as before (`emptiness/3`; the acceptance tool judges ⑥ lines the same way). A line saying how the user
  handles a kind of task or chooses at a fork is no longer held back for stating "no behaviour of the assistant's":
  the assistant follows it when it does, helps with or plans that kind of task.
- **One plain statement is enough for a fact.** A ⑥ fact the user states about themself (role, responsibility,
  situation, current work, a goal, the background) and a ⑤′ fact or promise on the person's or the user's own line
  are stable at once; views, values, preferences, habits, evaluations and readings still need a second sighting.
  The per-turn instructions take such ⑥ facts as well as classes.
- **Details checked further.** One-digit numbers count as details too (a quote's Chinese numerals match: "两" carries
  "2"); common words of software work ("issue", "release", "URL"…) do not, since a claim uses them for a quote's own
  wording. A rejected item's log line names the detail no line has. CJK descriptions are not checked word by word:
  a clause check refused mostly correct facts in other words.
- **No "A or B or C" classes.** In the facets of situations and ways (①③④⑥), merging classes whose shared sentence
  needs two or more alternatives is refused: the classes stay apart instead of becoming one class that says nothing
  the assistant can act on. The merge prompt no longer asks for few, broad kinds.
- **Extraction (`daily/14`).** An item says no more than its quotes, a question, wish, complaint or guess is not read
  as a statement, and a short guide says which facet a line goes to when two seem to fit (a standing request to the
  AI is interaction, a conditional choice is a judgement, an evaluation of a thing is a world fact).
- Acceptance tool: with `-agents-dir`, the fact judge also sees the titles of the agent sessions a fact cites.

## 0.2.0-beta.10 (pre-release)

- **A fact states no more than its lines.** A name in Latin letters, a number of two or more digits or a time of day
  in a fact or a person card must be in a line it cites. When it is in another line of the same conversation, that
  line is cited too; when the conversation does not have it anywhere (the unit's own name and its members' names
  count, the projects it is filed under do not), the item is rejected (`DETAIL_NOT_IN_EVIDENCE`).
- **Exit lines answer the empty-talk question on their own.** After the rewrite, each line the assistant will read is
  asked, alone, at which moment the assistant would act differently without it; a line with no answer is kept off
  the exits (`emptiness/1`). The rewrite (`export/4`) now says what the assistant would otherwise do, and writes an
  interaction entry as an instruction, not as a judgement. The user's own words go out as before.
- **No member twice.** The per-turn instructions leave out an action entry whose class is already there, so the
  section's budget goes to different things.
- **Agents' reports count for machines and tools.** In an agent's session, the agent's own text and its folded work
  are what a machines-and-tools entry may rest on; they were read as an unknown person's and dropped.
- Acceptance tool: the fact judge sees the names of the cited chats and is not handed an empty context.
- R4.overturn counts adoptions overturned: a recommendation taken, then a correction of that fork type's judgements
  before the next one taken, each adoption once. It counted every correction of a judgement entry, and could exceed
  the adoptions it is read against.

## 0.2.0-beta.9 (pre-release)

- **Moved to the public extension repository.** The extension now lives in `nwverse/persona-extensions` and is
  published to the official market; its id stays `enkeep-memory`, so a hub that has 0.2.0-beta.8 from another market
  upgrades in place and keeps its data. Its behaviour is unchanged. The offline replay and acceptance tools no
  longer carry environment defaults: `-model` is required, `-provider` is empty (the `pi` command's own default) and
  `-tz` defaults to UTC.

## 0.2.0-beta.8 (pre-release)

The curator is rebuilt around six things it learns about the user, all equally important, and the people the user
deals with: how the user works with the AI, how the AI works with machines and tools, the user's default judgements,
how the user handles kinds of tasks, the user's world (facts, relations, the landscape) and the user as a person.
Needs a hub from build 202611121555 on (data-directory contributions, read-only memory, question history paging and
decision fields, folded work with error counts).

- **One entry structure for every facet**, at three grains (one action, a kind of situation, an overall tendency),
  with evidence that says which source and who said it, an impact that names which assistant action changes and when,
  counts by chances and active days, an open type table per facet, and an append-only event log that replays to the
  same entries. The user's edits, pins, deletions (tombstones) and right / wrong marks are never overwritten.
- **More sources, read lightly.** Besides the knowledge base and the Persona chats: other agents' sessions (text and
  folded work only; a tool segment is opened only when a friction signal points at it), ask_user cards with their
  recommendations and who answered, to-dos and their decisions, "about me", and the assistant's hand-written memory.
  Every source that is missing (no grant, the hub lacks it, the assistant's computer away) is shown as such and
  nothing fails. A first-run replay of up to 90 days builds the start from the user's own history.
- **Speaker attribution before anything is learned from chit-chat.** Each line is resolved to the user, one person
  of the conversation, or nobody; chit-chat is kept when the speaker is known and the user deals with them, and the
  intersection list decides whom people cards are made for. Per-source attribution checks can stop a source from
  teaching people and relations.
- **One extraction prompt** (English instructions, the user's language as a parameter) for every facet, with real
  impact, language, sensitive-category (off by default, per category) and secret checks.
- **Consolidation**: model-judged recall and merging into kinds of situation, counter-examples, adaptive thresholds
  that count chances and active days, and an abstract gate that does not relax with little data. The old memory layer
  is migrated into entries once.
- **People cards**: role and responsibilities, how they work with the user, the user's own words about them, labelled
  inferences with their basis, and commitments either way; a separate tip for drafting that never quotes an
  evaluation. Facts go to people pages now; the full card waits for the hub's sectioned person profiles.
- **Exits**: a per-turn instructions block (6 KB, a budget per facet, empty sections left out), skills for machines
  and tools and for ways of working, agent project context, inbox context and never-quote lines, each rewritten line
  by line with a basis hash and read back from the hub.
- **The correction ledger and friction digs**: corrections filed against entries or as new issues, recurrences
  counted from when an entry took effect, and pitfalls learned from the segments a signal pointed at.
- **The page**: a start card per facet, a sources card, three skippable first-run questions, the facets and the
  cards, switches K1–K17 (per category, per fork type, per source where they apply), a check page for the user, and a
  weekly report through notify.
- **Acceptance tools**: `review` and `accept` work out the readings, samples and smoke checks from a state directory.

## 0.2.0-beta.6 (pre-release)

- **Proposal undo survives interrupted writes.** Each knowledge-base proposal records its original before-image in a
  durable write-ahead record before `kb.update`. Startup replays interrupted writes in the background without
  blocking initialization, one failed record stays queued without blocking later records, and every automatic
  application checkpoints separately, so retries preserve the value undo must restore.

## 0.2.0-beta.5 (pre-release)

- **Forgetting a source also scrubs migration backups.** `Forget` now applies the same source predicate to every
  `state.json.bak-*` without normalizing the rollback snapshot: unknown fields survive, unrelated backups keep their
  exact bytes and mtime, and only changed backups are atomically rewritten.

## 0.2.0-beta.3 (pre-release)

- **Digest past days again with the current prompt.** New setting `rerun_range` (`YYYY-MM-DD..YYYY-MM-DD`, at most 31
  days): each day in it gets a daily pass with the current daily prompt, one day at a time, once per prompt version.
  What an earlier prompt produced stays as it was (an item the new pass does not produce again is not touched, a
  rejected one stays rejected); a claim it produces again folds into the item that has it. It starts without the
  hub's UI: `personad extension config enkeep-memory rerun_range=…`. The log says
  `daily <day> starts (prompt=daily/6 …)` for each.

## 0.2.0-beta.2 (pre-release)

- **Group noise stays out of the memory.** A group's job postings, shop or campaign activities, giveaways and one
  member's answer to another were listed as facts, practices and knowledge ("待确认", "偶现") when the user neither
  said them nor was named in them. The extraction already throws such items away when they rest only on other
  people's lines that do not name the user (`NOT_ABOUT_OWNER`); a regression test now pins the cases. The daily prompt
  (`daily/6`) says so too, so the model stops proposing them.
- **Items from before the check are not left waiting.** The one-off start-up clean keeps an item that rests only on
  other people's words as a candidate. `clean-sources -reject-others` (extension stopped, `-dry` first) marks such
  items rejected instead: hidden, kept in the state with their citations, and backed up first. It never runs by
  itself.

## 0.2.0-beta.1 (pre-release)

A pre-release: for hubs that choose to try it. It replaces 0.1.x on upgrade (a pre-release is newer than 0.1.1, older
than 0.2.0).

### What changed since 0.1.0

- **Only the user's own words are the user's.** A memory entry rests only on lines the user wrote, and needs one that
  says something of its own (a bare "好" or "对" to the assistant does not count). An item rests on the user's words or
  on a person addressing the user by name. The assistant's replies, its paraphrases ("你之前说过…"), agents' drafts
  under the user's name, text pasted from an assistant, and bots are context, never evidence. Every cited line records
  its role (user, assistant, agent_draft, bot, other) and where it is.
- **Persona conversations** are read through the hub's `assistant.conversations` / `assistant.messages` (permission
  `assistant.read`, new): only conversations the user opened (origin user or channel), only words, and the hub's
  typed-in messages (task notices, supervision, inbox notes, wake-ups) dropped. Agents' own sessions are never read:
  what Persona sends them is role=user with no mark.
- **Tiers by source.** Own conversations give every layer; code review gives the user's own judgements and practices
  only; groups the user takes part in give facts and decisions that concern the user; groups the user keeps quiet in
  give people, projects and their relations only; noise days (feeds, alerts, big crowds) are skipped. Settings:
  `tiers`, `engaged_days`, `noise_members`.
- **Items are tightened.** No one-off actions or passing states, no money notices; two independent sources before an
  item is active or proposed for pinning; pins only on a person or project, never on the source chat; an item a
  memory entry already has is folded into it.
- **Fixes.** Generic words for the user ("用户", "我", "owner") never count as the user's name (mention windows); a
  weekly run touches only its own week; coverage alarms only for days a daily run covered.
- **Settings renamed** so the install preview no longer takes them for secrets: `admit_all_below_tokens` →
  `admit_all_below`, `private_keywords` → `privacy_keywords`. Values saved under the old names still count.
- **Upgrading from 0.1.x** cleans the old state once, on start: `state.json` is backed up in the extension's data
  directory (the newest three kept), and what rested on agents, the assistant or bots goes; the counts are on the
  health page and in the log.

### Needs

- A hub built from nwverse/persona at or after #1292 (`engines.persona >=202611090012`). An older hub shows the
  extension as incompatible.

### Known issues

- **Messages Persona sent as the user are not told apart.** A chat reply, comment or mail Persona sent in the user's
  name through a connector is archived like one the user typed. Only those with a recognisable mark (an agent's
  trace, pasted assistant text, the user named in the third person) are excluded; waiting on nwverse/persona#2814.
- **Mute, fold and done** are read when the hub reports them (nwverse/persona#1261, open); until then a group the user
  has not written in for `engaged_days` stands in for one the user never opens.
- **Background groups keep no entities yet**: the graph keeps people and projects only through relations, and there is
  no relation for "this person is in this group".
- **Items are the weakest layer**: in the blind evaluation (docs/extensions/enkeep-memory-tiers-eval.md) about half of
  them were useful. None is active or proposed for pinning from a single source.
- **Agents' drafts in code review** are recognised by their marks and shape (long, structured, status templates); a
  short drafted comment can pass as the user's.
- **Memory is not delivered to the assistant yet**: injection levels are computed and shown in the extension; giving
  them to the assistant needs hub interfaces that do not exist yet.
