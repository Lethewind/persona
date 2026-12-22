package history

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/provenance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// History-lane executor for the structured observation contract. It consumes
// the queue/sidecar infrastructure (TypedQueue, MonthlyRawArchive, day
// fingerprints), applies the lane dual rate limits (concurrency ≤2, RPM ≤8),
// the 240 MiB memory yield and the daily-lane yield signal, runs the SAME daily
// extraction contract and the SAME internal/settle pure settler, stamps every
// history evidence row with era=history, and keeps extraction-done markers
// strictly separate from queue collection/ack progress.
//
// The executor is a library engine over injected ports: KBReader reads day
// content, ContractCaller performs the model call (production adapter wraps
// model.Model), HistorySink persists entries/decisions into the extension
// state (the app wiring adapts the curator/store), and SlotPopulationProvider
// supplies the existing slot population so history-era isolation adjudicates
// against live incumbents. The package never writes state.json itself and never
// implements a read-time write-back state machine: reads never mutate entries.

// Checkpoint batching. The executor no longer rewrites the full memory state after every
// unit: commits stay in the store's in-memory entry map and become durable at round end,
// cancellation/exit, every five minutes of a long round, or when the pending serialized
// entry bytes reach the cap. A typical projected entry with text, impact and a few evidence
// rows is roughly 2-4 KiB of JSON, so 4 MiB represents about one to two thousand units and
// bounds the extra heap retained while saves are failing. These are internal safety
// limits, not configuration defaults, and do not change the unit/rate/time-window gates.
const (
	HistoryCheckpointInterval    = 5 * time.Minute
	HistoryMaxPendingCommitBytes = int64(4 << 20)
	historyCheckpointStopReason  = "checkpoint_save_failed"
)

// historyCheckpointDue decides whether one checkpoint trigger fired. Round-end and
// cancellation pass force=true; otherwise only the elapsed interval or the pending-byte
// cap starts a save.
func historyCheckpointDue(now, lastAttempt time.Time, pendingBytes int64, force bool) bool {
	if force || pendingBytes >= HistoryMaxPendingCommitBytes {
		return true
	}
	return !lastAttempt.IsZero() && now.Sub(lastAttempt) >= HistoryCheckpointInterval
}

// RunMode is the safe operating mode of one executor run.
type RunMode string

const (
	// ModeShadow extracts, archives, marks done and settles for the quality
	// comparison, but never commits entries to the memory state and never Acks
	// queue items. Archived answers are reusable by pilot/active with zero
	// model calls.
	ModeShadow RunMode = "shadow"
	// ModePilot runs the full pipeline but only for ExecConfig.PilotMonths /
	// PilotChats allow-lists; commits via Sink and Acks processed items.
	ModePilot RunMode = "pilot"
	// ModeActive runs the full queue under the per-run unit budget and gates.
	ModeActive RunMode = "active"
)

// NormalizeRunMode canonicalizes a mode string; unknown values safely default
// to shadow (the most conservative mode).
func NormalizeRunMode(s string) RunMode {
	switch RunMode(strings.ToLower(strings.TrimSpace(s))) {
	case ModePilot:
		return ModePilot
	case ModeActive:
		return ModeActive
	case ModeShadow:
		return ModeShadow
	default:
		return ModeShadow
	}
}

// ExecConfig tunes one RunExecute round. Zero values are filled by
// withDefaults; the whole lane remains off unless the app invokes the executor
// (the existing history_lane.enabled default false is the production gate).
type ExecConfig struct {
	Mode RunMode

	// Now is the run clock (defaults to time.Now); tests pin it.
	Now func() time.Time
	// Sleep injects the rate-limiter wait (tests use a fake advancing clock).
	Sleep SleepFunc

	// Dual rate limits; defaults are the locked 2 / 8.
	MaxConcurrency int
	MaxRPM         int

	// Memory yield threshold in MiB (default 240). MemorySample is the
	// optional deterministic sampler port; nil selects the production live
	// VmRSS sampler with the throttled GC recheck inside NewMemoryGuard.
	MemoryYieldMiB int64
	MemorySample   MemorySampler

	// MaxUnitsPerRun bounds the ranked EXECUTION batch of one round (default
	// 60, aligned with the HistoryLaneConfig MaxDaysPerNight default). Remaining items stay
	// pending for later rounds.
	MaxUnitsPerRun int

	// Horizon is the configured history/active day boundary. When non-empty, pending
	// current-era items left by older builds are terminated at round start because this
	// executor consumes only EraHistory. Empty keeps the legacy empty-horizon behavior.
	Horizon string

	// RankScanLimit bounds the larger deterministic SCAN window used to compute
	// event-priority signals before the four-level ranking and the top
	// MaxUnitsPerRun execution cut. It defaults to max(MaxUnitsPerRun*8, 500):
	// enough to lift early high-priority units out of a multi-year backlog,
	// while each scanned day's full text is released immediately so the
	// planning phase never retains hundreds of KBDay pages in memory.
	RankScanLimit int

	// Sources is the optional KB source allow-list applied to queued items in
	// every run mode. An empty list or a "*" entry allows every source. The
	// wiring passes a defensive copy of the hot-reloaded lane configuration.
	Sources []string

	// PrivacyKeywords and BlockSenders remove matching message lines before
	// event-word scoring and before any model request. BlockChats excludes a
	// whole queued conversation by chat id or readable display name. All three
	// use the shared triage matchers. Empty lists preserve the legacy read,
	// replay and request path unchanged; excluded chats stay pending.
	PrivacyKeywords []string
	BlockChats      []string
	BlockSenders    []string

	// Pilot scope (ModePilot): only items whose month is in PilotMonths or
	// whose chat is in PilotChats are processed. Empty lists mean no
	// restriction on that dimension.
	PilotMonths []string
	PilotChats  []string

	// EventPriorityEnabled enables four-tier event-priority ordering; false
	// falls back to the plain uniform baseline order (no four-tier reordering).
	EventPriorityEnabled bool

	// Language is the BCP-47 target language for the contract input.
	Language string

	// InWindow, when set, gates the whole run to configured low-peak windows;
	// a false result defers the run without processing anything.
	InWindow func(now time.Time) bool

	// YieldCheck is the seamless daily-run / pause cooperation signal.
	YieldCheck YieldFunc

	// VacantSlots supplies currently empty core slot bare names for tier ②.
	VacantSlots func() map[string]bool

	// Corrections is the shared corrections.jsonl log for settlement.
	Corrections []settle.CorrectionEvent
	// Aliases is the deterministic entity alias map applied at settlement.
	Aliases map[string]string

	// Ports.
	Sink       HistorySink
	Population SlotPopulationProvider
	Model      ContractCaller

	Logf func(format string, args ...any)
}

// DefaultExecConfig returns the engine config with the locked safe defaults:
// shadow mode (no state writes), concurrency 2, RPM 8, 240 MiB live-RSS yield
// with the throttled GC recheck (a nil MemorySample selects the production
// sampler inside NewMemoryGuard), 60 units/run, event-priority ordering on,
// English contract language. Callers override Mode and the ports as needed;
// the production app wiring maps curate.HistoryLaneConfig onto this struct.
func DefaultExecConfig() ExecConfig {
	return ExecConfig{
		Mode:                 ModeShadow,
		MaxConcurrency:       DefaultExecConcurrency,
		MaxRPM:               DefaultExecRPM,
		MemoryYieldMiB:       DefaultMemoryYieldMiB,
		MaxUnitsPerRun:       60,
		EventPriorityEnabled: true,
		Language:             "en",
		Now:                  time.Now,
		Sleep:                realSleep,
		Logf:                 func(string, ...any) {},
	}
}

func (c ExecConfig) withDefaults() ExecConfig {
	if c.Mode == "" {
		c.Mode = ModeShadow
	}
	c.Mode = NormalizeRunMode(string(c.Mode))
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.MaxConcurrency <= 0 {
		c.MaxConcurrency = DefaultExecConcurrency
	}
	if c.MaxRPM <= 0 {
		c.MaxRPM = DefaultExecRPM
	}
	if c.MemoryYieldMiB <= 0 {
		c.MemoryYieldMiB = DefaultMemoryYieldMiB
	}
	// MemorySample stays nil when the caller did not inject a sampler;
	// NewMemoryGuard then selects DefaultCurrentMemoryMiB (live VmRSS) plus
	// the throttled GC recheck. A non-nil injected sampler stays pure.
	if c.MaxUnitsPerRun <= 0 {
		c.MaxUnitsPerRun = 60
	}
	if c.RankScanLimit <= 0 {
		c.RankScanLimit = max(c.MaxUnitsPerRun*8, 500)
	}
	if c.Language == "" {
		c.Language = "en"
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
	return c
}

// ExecDeps are the injected dependencies of RunExecute.
type ExecDeps struct {
	Store *Store
	KB    KBReader
	// Queue defaults to Store.TypedQueue().
	Queue  *TypedQueue
	Config ExecConfig
}

// UnitOutcome is the per-unit result recorded in ExecReport.
type UnitOutcome struct {
	Chat        string `json:"chat"`
	Day         string `json:"day"`
	Fingerprint string `json:"fingerprint"`
	Key         string `json:"key"`
	Tier        int    `json:"tier"`
	Status      string `json:"status"` // processed | replayed | shadow | yielded | error | skipped
	Replayed    bool   `json:"replayed,omitempty"`
	ModelCalls  int    `json:"model_calls"`
	Entries     int    `json:"entries"`
	Slots       int    `json:"slots"`
	Current     int    `json:"current_values"`
	Historical  int    `json:"historical_values"`
	Acked       bool   `json:"acked"`
	Reason      string `json:"reason,omitempty"`
	Error       string `json:"error,omitempty"`
}

// ExecReport is the structured, deterministic outcome of one executor round.
type ExecReport struct {
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	Mode       string `json:"mode"`

	QueueTailRepaired bool `json:"queue_tail_repaired"`
	DoneTailRepaired  bool `json:"done_tail_repaired"`
	DeferredWindow    bool `json:"deferred_window"`

	BaselineHistoryItems int `json:"baseline_history_items"`
	// ExcludedBySource counts history-era pending items rejected by the
	// configured Sources allow-list before pilot scoping, ranking, reads,
	// extraction and queue terminal events. They remain pending.
	ExcludedBySource int `json:"excluded_by_source"`
	// ExcludedByBlockedChat counts items removed before planning because the
	// chat id or readable display name matched BlockChats. They remain pending
	// and are not counted as processing errors.
	ExcludedByBlockedChat int `json:"excluded_by_blocked_chat,omitempty"`
	// ExcludedByChatMetaError counts items excluded fail-closed because a
	// display-name block could not be evaluated after a non-not-found metadata
	// error. They also remain pending.
	ExcludedByChatMetaError int `json:"excluded_by_chat_meta_error,omitempty"`
	// SkippedByPrivacy counts ranked units with no visible message lines after
	// privacy-keyword/blocked-sender filtering. Such units never call a model,
	// replay an archive or commit.
	SkippedByPrivacy int `json:"skipped_by_privacy,omitempty"`
	// SkippedUnsafeArchive counts done-covered units whose old archived answer
	// may have been produced from text now excluded by the configured privacy
	// lists. They are skipped fail-closed instead of replayed.
	SkippedUnsafeArchive int `json:"skipped_unsafe_archive,omitempty"`
	// SkippedByRefusal counts units permanently skipped and acknowledged after a
	// content-policy refusal so later rounds never retry the refused input.
	SkippedByRefusal int `json:"skipped_by_refusal,omitempty"`
	Scanned          int `json:"scanned"`
	Planned          int `json:"planned"`
	Processed        int `json:"processed"`
	// Committed counts units whose projection reached the sink, even if the
	// later durable checkpoint/queue acknowledgement did not complete.
	Committed        int `json:"committed"`
	Shadow           int `json:"shadow"`
	Replayed         int `json:"replayed"`
	ModelCalls       int `json:"model_calls"`
	Archived         int `json:"archived"`
	DoneMarked       int `json:"done_marked"`
	EntriesProduced  int `json:"entries_produced"`
	SlotResults      int `json:"slot_results"`
	CurrentValues    int `json:"current_values"`
	HistoricalValues int `json:"historical_values"`
	Acked            int `json:"acked"`
	// CheckpointSaves counts full state saves performed by the history sink during this
	// round. It is zero in shadow mode and is independent of the number of units.
	CheckpointSaves         int `json:"checkpoint_saves"`
	CheckpointFlushFailures int `json:"checkpoint_flush_failures"`
	CurrentEraSkipped       int `json:"current_era_skipped"`

	Yielded       bool   `json:"yielded"`
	YieldReason   string `json:"yield_reason,omitempty"`
	MemoryPeakMiB int64  `json:"memory_peak_mib"`
	MemoryYields  int    `json:"memory_yields"`

	Outcomes []UnitOutcome `json:"outcomes"`
	Errors   []string      `json:"errors,omitempty"`
}

// HistorySink persists one processed unit's projection. The production adapter applies
// entries to the shared in-memory store immediately but deliberately defers the expensive
// full state save; tests use MemorySink.
type HistorySink interface {
	CommitHistoryUnit(ctx context.Context, p *UnitProjection, mode RunMode) error
	// FlushHistory makes all commits since the previous flush durable with one checkpoint
	// and publishes the updated snapshot once. saved reports that this call performed the
	// full state write; a save completed by another path may make it unnecessary. On error
	// the staged commits remain in memory and the executor must not acknowledge their queue
	// items.
	FlushHistory() (saved bool, err error)
	// PendingHistoryBytes estimates serialized entry bytes staged since the last observed
	// durable save. It is used only for the failure/backlog cap.
	PendingHistoryBytes() int64
	// NeedsHistoryPublish reports that at least one history commit remains unpublished
	// even if an external save already made its bytes durable.
	NeedsHistoryPublish() bool
}

// SlotPopulationProvider supplies the existing entries (live lane plus
// previously committed pilot/active entries) that settle alongside a new unit.
type SlotPopulationProvider interface {
	SlotPopulation(ctx context.Context) ([]*entry.Entry, error)
}

// SourceAllowed reports whether source is covered by a lane source allow-list.
// An empty list or a "*" entry allows every source. Otherwise surrounding
// whitespace is ignored and matching is case-insensitive. Under a restrictive
// list an empty item source is rejected, even if the raw configuration contains
// a blank entry. curate.HistoryLaneConfig.SourceAllowed delegates here so the
// discovery and execution paths share one implementation.
func SourceAllowed(sources []string, source string) bool {
	if len(sources) == 0 {
		return true
	}
	source = strings.TrimSpace(source)
	for _, raw := range sources {
		pattern := strings.TrimSpace(raw)
		if pattern == "*" {
			return true
		}
		if source != "" && pattern != "" && strings.EqualFold(pattern, source) {
			return true
		}
	}
	return false
}

// filterSourceScope keeps items whose source passes SourceAllowed and returns
// the number rejected by that filter.
func filterSourceScope(items []QueueItem, sources []string) ([]QueueItem, int) {
	if len(sources) == 0 {
		return items, 0
	}
	out := make([]QueueItem, 0, len(items))
	excluded := 0
	for _, it := range items {
		if SourceAllowed(sources, it.Source) {
			out = append(out, it)
		} else {
			excluded++
		}
	}
	return out, excluded
}

// FilterExecutionScope applies the source allow-list first and then the pilot
// month/chat scope. Both the executor and history-status use it so the
// read-only preflight counts exactly the queue population a round would plan.
func FilterExecutionScope(items []QueueItem, cfg ExecConfig) ([]QueueItem, int) {
	sourceKept, excluded := filterSourceScope(items, cfg.Sources)
	return filterPilotScope(sourceKept, cfg), excluded
}

// filterPilotScope keeps items inside the configured pilot months/chats.
func filterPilotScope(items []QueueItem, cfg ExecConfig) []QueueItem {
	if cfg.Mode != ModePilot || (len(cfg.PilotMonths) == 0 && len(cfg.PilotChats) == 0) {
		return items
	}
	months := map[string]bool{}
	for _, m := range cfg.PilotMonths {
		months[strings.TrimSpace(m)] = true
	}
	chats := map[string]bool{}
	for _, c := range cfg.PilotChats {
		chats[strings.TrimSpace(c)] = true
	}
	out := make([]QueueItem, 0, len(items))
	for _, it := range items {
		if len(months) > 0 && !months[it.Day[:min(7, len(it.Day))]] {
			continue
		}
		if len(chats) > 0 && !chats[it.Chat] {
			continue
		}
		out = append(out, it)
	}
	return out
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// RunExecute runs one history executor round. Per-unit errors are recorded in the
// report and do not abort the round (mirroring RunDiscover); fatal setup errors
// return a non-nil error together with the partial report.
func RunExecute(ctx context.Context, deps ExecDeps) (*ExecReport, error) {
	if deps.Store == nil {
		return nil, errors.New("history: RunExecute requires a Store")
	}
	if deps.KB == nil {
		return nil, errors.New("history: RunExecute requires a KBReader")
	}
	cfg := deps.Config.withDefaults()
	now := cfg.Now()
	nowRFC := now.UTC().Format(time.RFC3339Nano)
	guardID := privacyGuardID(cfg.PrivacyKeywords, cfg.BlockSenders)
	rep := &ExecReport{
		StartedAt: nowRFC,
		Mode:      string(cfg.Mode),
		Outcomes:  []UnitOutcome{},
		Errors:    []string{},
	}
	logf := cfg.Logf
	var errMu sync.Mutex
	addError := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		errMu.Lock()
		rep.Errors = append(rep.Errors, msg)
		errMu.Unlock()
		logf("history executor: %s", msg)
	}
	var committedUnits atomic.Int64
	finish := func() *ExecReport {
		rep.FinishedAt = cfg.Now().UTC().Format(time.RFC3339Nano)
		// Persist only the numeric/enum round summary. In particular this must
		// never carry chat ids, paths, answer text or error bodies.
		summary := LastRoundSummary{
			StartedAt:               rep.StartedAt,
			FinishedAt:              rep.FinishedAt,
			Mode:                    rep.Mode,
			EffectiveMemoryYieldMiB: cfg.MemoryYieldMiB,
			MemoryPeakMiB:           rep.MemoryPeakMiB,
			DeferredWindow:          rep.DeferredWindow,
			Yielded:                 rep.Yielded,
			YieldReason:             safeLastRoundYieldReason(rep.YieldReason),
			ExcludedBySource:        rep.ExcludedBySource,
			ExcludedByBlockedChat:   rep.ExcludedByBlockedChat,
			ExcludedByChatMetaError: rep.ExcludedByChatMetaError,
			SkippedByPrivacy:        rep.SkippedByPrivacy,
			SkippedUnsafeArchive:    rep.SkippedUnsafeArchive,
			Processed:               rep.Processed,
			Replayed:                rep.Replayed,
			ModelCalls:              rep.ModelCalls,
			Committed:               int(committedUnits.Load()),
			ErrorCount:              len(rep.Errors),
		}
		if werr := writeLastRound(deps.Store, summary); werr != nil {
			addError("write last-round summary: %v", werr)
		}
		return rep
	}

	queue := deps.Queue
	if queue == nil {
		queue = deps.Store.TypedQueue()
	}
	done := deps.Store.ExtractDone()
	refusalSkipStore := deps.Store.RefusalSkips()
	refusalSkipsLoaded := false
	if _, serr := refusalSkipStore.RepairTornTail(); serr != nil {
		addError("repair refusal skip tail: %v", serr)
	}
	if serr := refusalSkipStore.Load(); serr != nil {
		addError("load refusal skip markers: %v", serr)
	} else {
		refusalSkipsLoaded = true
	}
	privacySkipStore := deps.Store.PrivacySkips()
	privacySkipsLoaded := false
	if guardID != "" {
		// The skip log is an optional liveness cache. A failure is reported but
		// never weakens per-unit content filtering; it only means this round may
		// re-evaluate already known skips.
		if _, serr := privacySkipStore.RepairTornTail(); serr != nil {
			addError("repair privacy skip tail: %v", serr)
		}
		if serr := privacySkipStore.Load(); serr != nil {
			addError("load privacy skip markers: %v", serr)
		} else {
			privacySkipsLoaded = true
		}
	}

	if repaired, err := queue.RepairTornTail(); err != nil {
		return finish(), fmt.Errorf("repair queue tail: %w", err)
	} else {
		rep.QueueTailRepaired = repaired
	}
	if repaired, err := done.RepairTornTail(); err != nil {
		return finish(), fmt.Errorf("repair extract-done tail: %w", err)
	} else {
		rep.DoneTailRepaired = repaired
	}

	// With a horizon configured, current-era days are owned by the online lane. Terminate
	// any stale pending current items left by older builds before loading the queue. The
	// distinct skip reason is durable and the log line contains only counts.
	if validHorizon(cfg.Horizon) {
		skipped, serr := queue.SkipPendingEra(EraCurrent, SkipReasonCurrentEra)
		if serr != nil {
			return finish(), fmt.Errorf("skip current-era queue items: %w", serr)
		}
		rep.CurrentEraSkipped = skipped
		if skipped > 0 {
			logf("history queue: skipped %d pending current-era item(s), reason=%s", skipped, SkipReasonCurrentEra)
		}
	}
	if compacted, kept, cerr := queue.CompactIfNeeded(); cerr != nil {
		addError("automatic queue compaction: %v", cerr)
	} else if compacted {
		logf("history queue: compacted to %d pending item(s)", kept)
	}

	// Window gate: outside a configured low-peak window the round defers.
	if cfg.InWindow != nil && !cfg.InWindow(now) {
		rep.DeferredWindow = true
		logf("history executor: outside execution window; deferring")
		return finish(), nil
	}

	// Memory pre-check (run start).
	guard := NewMemoryGuard(cfg.MemoryYieldMiB, cfg.MemorySample)
	if yield, miB := guard.ShouldYield(); yield {
		rep.Yielded = true
		rep.YieldReason = "memory_pressure"
		rep.MemoryPeakMiB = miB
		rep.MemoryYields = 1
		logf("history executor: resident memory %d MiB > %d; yielding before run", miB, guard.Threshold())
		return finish(), nil
	} else {
		rep.MemoryPeakMiB = miB
	}

	// Daily-lane / pause yield pre-check.
	ys := &yieldState{}
	if cfg.YieldCheck != nil {
		if y, reason := cfg.YieldCheck(ctx); y {
			rep.Yielded = true
			rep.YieldReason = reason
			return finish(), nil
		}
	}

	// If a previous round ended with save failures and reached the staging cap, retry that
	// cap-triggered flush before taking any new work. A persistent failure yields without
	// model calls instead of growing the in-memory backlog further.
	if cfg.Mode != ModeShadow && cfg.Sink != nil && cfg.Sink.PendingHistoryBytes() >= HistoryMaxPendingCommitBytes {
		saved, ferr := cfg.Sink.FlushHistory()
		if saved {
			rep.CheckpointSaves++
		}
		if ferr != nil {
			rep.CheckpointFlushFailures++
			addError("history checkpoint retry at round start: %v", ferr)
			rep.Yielded = true
			rep.YieldReason = historyCheckpointStopReason
			return finish(), nil
		}
	}

	pending, err := queue.Pending()
	if err != nil {
		return finish(), fmt.Errorf("load pending queue: %w", err)
	}
	historyItems := make([]QueueItem, 0, len(pending))
	for _, it := range pending {
		if it.Era == EraHistory {
			historyItems = append(historyItems, it)
		}
	}
	rep.BaselineHistoryItems = len(historyItems)
	scoped, excludedBySource := FilterExecutionScope(historyItems, cfg)
	rep.ExcludedBySource = excludedBySource
	// Blocked chats are removed before shadow-done filtering and the bounded
	// planning scan, so they cause neither day reads nor archive replay and
	// cannot consume an execution slot. They stay pending like source exclusions.
	chatNames := newChatNameResolver(deps.KB)
	scoped, excludedByBlockedChat, excludedByChatMetaError := filterBlockedChats(ctx, scoped, cfg.BlockChats, chatNames)
	rep.ExcludedByBlockedChat = excludedByBlockedChat
	rep.ExcludedByChatMetaError = excludedByChatMetaError
	if excludedByBlockedChat > 0 {
		logf("history executor: excluded %d pending item(s) from blocked chats", excludedByBlockedChat)
	}
	if excludedByChatMetaError > 0 {
		logf("history executor: excluded %d pending item(s) because blocked-chat metadata was unavailable", excludedByChatMetaError)
	}
	// Durable policy skips are removed before the scan-window cut as well.
	// Their exact (QueueKey, guardID) identity makes content and policy changes
	// automatically eligible for re-evaluation.
	if guardID != "" && privacySkipsLoaded {
		kept := make([]QueueItem, 0, len(scoped))
		for _, it := range scoped {
			key := QueueKey(it.Chat, it.Day, it.Fingerprint)
			if rec, ok := privacySkipStore.Match(key, guardID); ok {
				if rec.Reason == skipReasonUnsafeArchivedAnswer {
					rep.SkippedUnsafeArchive++
				} else {
					rep.SkippedByPrivacy++
				}
				continue
			}
			kept = append(kept, it)
		}
		scoped = kept
	}
	if refusalSkipsLoaded {
		kept := make([]QueueItem, 0, len(scoped))
		for _, it := range scoped {
			key := QueueKey(it.Chat, it.Day, it.Fingerprint)
			if refusalSkipStore.Has(key) {
				rep.SkippedByRefusal++
				if aerr := queue.Ack(it); aerr != nil {
					addError("ack previously refused queue item %s: %v", key, aerr)
				}
				continue
			}
			kept = append(kept, it)
		}
		scoped = kept
	}

	// Shadow rounds make cumulative progress across a large backlog: exclude
	// units that already have an extraction-done marker BEFORE bounding the
	// scan window. Otherwise, when the backlog exceeds RankScanLimit and the
	// first window is already done, later units could never enter the scan and
	// done units would still be re-read for signals. A done-lookup error fails
	// open (the unit stays eligible) so a sidecar hiccup cannot stall the lane.
	eligible := scoped
	if cfg.Mode == ModeShadow {
		filtered := make([]QueueItem, 0, len(scoped))
		for _, it := range scoped {
			has, herr := done.Has(QueueKey(it.Chat, it.Day, it.Fingerprint))
			if herr != nil {
				addError("done filter %s: %v", it.Chat, herr)
				filtered = append(filtered, it)
				continue
			}
			if !has {
				filtered = append(filtered, it)
			}
		}
		eligible = filtered
	}

	// Planning scan: walk a BOUNDED window of the eligible baseline order and
	// extract only lightweight priority signals. Each day's full KBDay text is
	// used for the scan and then released (never retained in a dayCache), so
	// the planning phase cannot pin hundreds of day pages against the 240 MiB
	// yield line. The four-level ranker then promotes high-priority units
	// (correction/conflict, core-slot vacancy, event lexicon) from anywhere in
	// the scan window before the execution cut.
	scanWindow := eligible
	if len(scanWindow) > cfg.RankScanLimit {
		scanWindow = scanWindow[:cfg.RankScanLimit]
	}
	rep.Scanned = len(scanWindow)
	signals := make(map[string]QueuePrioritySignal, len(scanWindow))
	inputPrivacy := InputPrivacy{
		Keywords:     cfg.PrivacyKeywords,
		BlockSenders: cfg.BlockSenders,
	}
	policySkipped := make(map[string]bool)
	scanPrivacySkips := 0
	scanUnsafeArchiveSkips := 0
	recordSkip := func(it QueueItem, reason string) {
		if guardID == "" {
			return
		}
		if werr := privacySkipStore.Append(PrivacySkipRecord{
			Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Guard: guardID,
			Reason: reason, At: nowRFC,
		}); werr != nil {
			addError("write privacy skip marker: %v", werr)
		}
	}
	for _, it := range scanWindow {
		key := QueueKey(it.Chat, it.Day, it.Fingerprint)
		day, derr := deps.KB.ReadDay(ctx, it.Chat, it.Day)
		if derr != nil {
			addError("scan day for priority %s/%s: %v", it.Chat, it.Day, derr)
			signals[key] = QueuePrioritySignal{}
			continue
		}
		messages := day.Messages
		if inputPrivacy.contentActive() {
			var removedLines int
			messages, removedLines = inputPrivacy.filterMessages(messages)
			if !dayHasVisibleText(messages) {
				// Persist the skip before ranking so this unit stops consuming a
				// scan-window slot in later rounds under the same guard.
				recordSkip(it, skipReasonPrivacyNoVisibleLines)
				policySkipped[key] = true
				scanPrivacySkips++
				continue
			}
			chatPrivate, _ := inputPrivacy.privateChatIdentity(it.Chat)
			if removedLines > 0 || chatPrivate {
				rec, has, lerr := done.Latest(it.Chat, it.Day, it.Fingerprint)
				if lerr != nil {
					addError("done lookup during privacy scan %s: %v", key, lerr)
				} else if has && rec.PrivacyGuard != guardID {
					// A legacy/differently guarded archive may contain the newly
					// excluded line or private chat id. Move this decision into the
					// scan so unsafe units cannot consume MaxUnitsPerRun slots.
					// Display names are deliberately not considered: old requests
					// never sent the readable display name as ChatName.
					recordSkip(it, skipReasonUnsafeArchivedAnswer)
					policySkipped[key] = true
					scanUnsafeArchiveSkips++
					continue
				}
			}
		}
		text := strings.Join(CanonicalDayLines(messages), "\n")
		sig := ScanEventSignals(text)
		ps := QueuePrioritySignal{
			CorrectionConflict: ScanCorrectionConflict(text),
			EventHits:          sig.HitCount,
		}
		if cfg.VacantSlots != nil {
			ps.CoreSlotVacancy = UnitCoreVacancy(text, cfg.VacantSlots())
		}
		signals[key] = ps
		// day and text are local to this iteration and become unreachable here.
	}
	rankWindow := scanWindow
	if len(policySkipped) > 0 {
		rankWindow = make([]QueueItem, 0, len(scanWindow)-len(policySkipped))
		for _, it := range scanWindow {
			if !policySkipped[QueueKey(it.Chat, it.Day, it.Fingerprint)] {
				rankWindow = append(rankWindow, it)
			}
		}
	}
	signalFn := func(it QueueItem) QueuePrioritySignal {
		if s, ok := signals[QueueKey(it.Chat, it.Day, it.Fingerprint)]; ok {
			return s
		}
		return QueuePrioritySignal{}
	}
	ranked := RankQueueDetailed(rankWindow, signalFn, cfg.EventPriorityEnabled)
	rep.SkippedByPrivacy += scanPrivacySkips
	rep.SkippedUnsafeArchive += scanUnsafeArchiveSkips
	if len(ranked) > cfg.MaxUnitsPerRun {
		ranked = ranked[:cfg.MaxUnitsPerRun]
	}
	rep.Planned = len(ranked)
	if len(ranked) == 0 {
		return finish(), nil
	}

	gate := NewModelGate(cfg.MaxConcurrency, cfg.MaxRPM, cfg.Now, cfg.Sleep)
	var modelCalls atomic.Int64
	var archived atomic.Int64
	var doneMarked atomic.Int64
	var privacySkips atomic.Int64
	var unsafeArchiveSkips atomic.Int64
	var refusalSkips atomic.Int64
	var memPeak atomic.Int64
	var memYields atomic.Int64
	memPeak.Store(rep.MemoryPeakMiB)
	// commitMu serializes the state-touching tail (population read + settle +
	// sink commit + checkpoint flush + queue Ack) across workers. The runtime store.State
	// is not thread-safe and two workers settling the same slot must observe each other's
	// committed population; the slow model calls and archive appends stay concurrent
	// outside this lock.
	var commitMu sync.Mutex

	// Queue acknowledgement is deferred until the state checkpoint covering the unit is
	// durable. pendingAcks contains committed items not yet known to be durable; all maps
	// and the slice are guarded by commitMu until the worker pool has finished.
	var (
		pendingAcks           []QueueItem
		committedKeys         = map[string]bool{}
		ackedKeys             = map[string]bool{}
		lastCheckpointAttempt = cfg.Now()
		checkpointErr         error
		checkpointStop        atomic.Bool
		popIdx                *populationSlotIndex
		popIdxLoaded          bool
	)
	var ackPendingLocked func() error
	var flushCheckpointLocked func(force bool, reason string) error

	ackPendingLocked = func() error {
		for i, it := range pendingAcks {
			if err := queue.Ack(it); err != nil {
				pendingAcks = pendingAcks[i:]
				return fmt.Errorf("ack queue item: %w", err)
			}
			ackedKeys[QueueKey(it.Chat, it.Day, it.Fingerprint)] = true
		}
		pendingAcks = nil
		return nil
	}

	flushCheckpointLocked = func(force bool, reason string) error {
		pendingBytes := cfg.Sink.PendingHistoryBytes()
		needsPublish := cfg.Sink.NeedsHistoryPublish()
		if pendingBytes == 0 && !needsPublish {
			// No entry mutation needs a full state write or snapshot publication (or an
			// external save already reset the sink): acknowledging is safe.
			if err := ackPendingLocked(); err != nil {
				checkpointErr = err
				return err
			}
			checkpointErr = nil
			return nil
		}
		now := cfg.Now()
		if !historyCheckpointDue(now, lastCheckpointAttempt, pendingBytes, force) {
			return nil
		}
		lastCheckpointAttempt = now
		saved, err := cfg.Sink.FlushHistory()
		if saved {
			rep.CheckpointSaves++
		}
		if err != nil {
			rep.CheckpointFlushFailures++
			checkpointErr = err
			addError("history checkpoint (%s): %v", reason, err)
			if pendingBytes >= HistoryMaxPendingCommitBytes {
				checkpointStop.Store(true)
				ys.trigger(historyCheckpointStopReason)
				logf("history executor: checkpoint save failed at the pending-byte cap; stopping new units")
			}
			return err
		}
		if err := ackPendingLocked(); err != nil {
			checkpointErr = err
			addError("history checkpoint acknowledgement (%s): %v", reason, err)
			return err
		}
		checkpointErr = nil
		return nil
	}

	processOne := func(r RankedQueueItem) UnitOutcome {
		it := r.Item
		oc := UnitOutcome{
			Chat: it.Chat, Day: it.Day, Fingerprint: it.Fingerprint,
			Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Tier: int(r.Tier),
		}
		if cfg.Mode != ModeShadow && checkpointStop.Load() {
			oc.Status = "yielded"
			oc.Reason = historyCheckpointStopReason
			return oc
		}
		// Per-unit memory check: yield and leave the item pending.
		if yield, miB := guard.ShouldYield(); yield {
			ys.trigger("memory_pressure")
			recordMemPeak(&memPeak, miB)
			memYields.Add(1)
			oc.Status = "yielded"
			oc.Reason = "memory_pressure"
			return oc
		}
		recordMemPeak(&memPeak, guard.Sample())
		// Per-unit daily-lane yield signal.
		if cfg.YieldCheck != nil {
			if y, reason := cfg.YieldCheck(ctx); y {
				ys.trigger(reason)
				oc.Status = "yielded"
				oc.Reason = reason
				return oc
			}
		}
		if ctx.Err() != nil {
			oc.Status = "skipped"
			oc.Reason = ctx.Err().Error()
			return oc
		}

		nowRFCUnit := cfg.Now().UTC().Format(time.RFC3339Nano)
		month := it.Day
		if len(month) >= 7 {
			month = month[:7]
		}
		var raw string
		answerPrompt := schema.DailyPrompt
		replayed := false
		archiveKey := ArchiveKeyFor(it.Chat, it.Day, it.Fingerprint)
		var existingRec ExtractDoneRecord
		hadDone := false
		privacy := inputPrivacy

		// 1. Extraction-done marker. The archived answer is not loaded until the
		// current day has passed the same privacy filter when those lists are
		// active: a legacy shadow answer may contain lines now excluded.
		if rec, has, derr := done.Latest(it.Chat, it.Day, it.Fingerprint); derr != nil {
			addError("done lookup %s: %v", oc.Key, derr)
		} else if has {
			existingRec, hadDone = rec, true
		}

		var day KBDay
		dayLoaded := false
		removedLines := 0
		if privacy.contentActive() {
			var derr error
			day, derr = deps.KB.ReadDay(ctx, it.Chat, it.Day)
			if derr != nil {
				// Fail closed: without a fresh look at the source lines, neither
				// an old archive nor a fresh request can be proven safe.
				oc.Status = "error"
				oc.Error = derr.Error()
				return oc
			}
			dayLoaded = true
			day.Messages, removedLines = privacy.filterMessages(day.Messages)
			if !dayHasVisibleText(day.Messages) {
				recordSkip(it, skipReasonPrivacyNoVisibleLines)
				oc.Status = "skipped"
				oc.Reason = skipReasonPrivacyNoVisibleLines
				privacySkips.Add(1)
				return oc
			}
			chatPrivate, _ := privacy.privateChatIdentity(it.Chat)
			if hadDone && existingRec.PrivacyGuard != guardID &&
				(removedLines > 0 || chatPrivate) {
				// The marker predates the exact active input guard (or was made
				// without one), and this unit has content the old request may
				// have included. Skip the whole unit rather than replaying that
				// answer into state. A fresh filtered extraction is deliberately
				// not attempted in this fail-closed branch. Display-name matches
				// do not invalidate old archives because those requests never
				// included the readable display name.
				recordSkip(it, skipReasonUnsafeArchivedAnswer)
				oc.Status = "skipped"
				oc.Reason = skipReasonUnsafeArchivedAnswer
				unsafeArchiveSkips.Add(1)
				return oc
			}
		}

		// 1b. Zero-model archive replay, only after the safety checks above.
		if hadDone {
			if archived, aerr := loadArchivedAnswer(deps.Store, existingRec.Month, existingRec.ArchiveKey); aerr == nil && archived.Text != "" {
				raw = archived.Text
				replayed = true
				month = existingRec.Month
				archiveKey = existingRec.ArchiveKey
				// Preserve the answer's own prompt version. Missing legacy metadata stays
				// empty (unknown) rather than being replaced by the current binary's prompt.
				answerPrompt = archived.Prompt
				if answerPrompt == "" {
					answerPrompt = existingRec.Prompt
				}
			} else if aerr != nil {
				addError("archive replay %s: %v", oc.Key, aerr)
			}
		}

		// 2. Fresh contract extraction through the dual rate gate.
		var prov *schema.Provenance
		if raw == "" {
			if cfg.Model == nil {
				oc.Status = "error"
				oc.Error = "history executor: model caller not configured"
				return oc
			}
			// Only the selected batch's days are read here (the planning scan
			// released its copies); at most MaxUnitsPerRun reads per round.
			if !dayLoaded {
				var derr error
				day, derr = deps.KB.ReadDay(ctx, it.Chat, it.Day)
				if derr != nil {
					oc.Status = "error"
					oc.Error = derr.Error()
					return oc
				}
			}
			// One shared provenance value feeds BOTH the model input and the
			// archive row below (same source as the live evidence stamping).
			prov = archiveProvenance(ctx, deps, it, day)
			if len(cfg.PrivacyKeywords) > 0 {
				// Privacy-only runs do not prefetch the whole backlog's metadata.
				// Resolve just for units reaching a fresh request, once per chat.
				privacy.DisplayName = chatNames.name(ctx, it.Chat)
			}
			in := BuildDailyInput(it, day, "", cfg.Language, prov, privacy)
			req, rerr := RenderContractRequest(it, in)
			if rerr != nil {
				oc.Status = "error"
				oc.Error = rerr.Error()
				return oc
			}
			req.Multiple = len(ranked) >= 2
			release, gerr := gate.Acquire(ctx)
			if gerr != nil {
				oc.Status = "error"
				oc.Error = gerr.Error()
				return oc
			}
			answer, merr := cfg.Model.CallContract(ctx, req)
			release()
			if merr != nil {
				if errors.Is(merr, model.ErrRefused) {
					modelCalls.Add(1)
					oc.ModelCalls = 1
					oc.Status = "skipped"
					oc.Reason = skipReasonModelRefused
					refusalSkips.Add(1)
					if werr := refusalSkipStore.Append(RefusalSkipRecord{
						Key:    oc.Key,
						Reason: skipReasonModelRefused,
						At:     nowRFCUnit,
					}); werr != nil {
						addError("write refusal skip marker %s: %v", oc.Key, werr)
					}
					commitMu.Lock()
					if aerr := queue.Ack(it); aerr != nil {
						addError("ack refused queue item %s: %v", oc.Key, aerr)
					} else {
						ackedKeys[oc.Key] = true
					}
					commitMu.Unlock()
					return oc
				}
				oc.Status = "error"
				oc.Error = merr.Error()
				return oc
			}
			raw = answer
			modelCalls.Add(1)
		}
		oc.Replayed = replayed
		if replayed {
			oc.ModelCalls = 0
		} else {
			oc.ModelCalls = 1
		}

		// 3. Project (era stamping + entry/record build) before archiving fresh answers so
		// unparseable or type-mismatched replies never land in history/raw/*.jsonl.gz.
		p, perr := ProjectUnitWithPrompt(it, raw, nowRFCUnit, answerPrompt)
		if perr != nil {
			oc.Status = "error"
			oc.Error = "project answer: " + perr.Error()
			return oc
		}
		if !replayed {
			arch, aerr := deps.Store.RawArchive()
			if aerr != nil {
				oc.Status = "error"
				oc.Error = "open raw archive: " + aerr.Error()
				return oc
			}
			if aerr := arch.Append(month, RawEntry{
				Key: archiveKey, Chat: it.Chat, Day: it.Day, At: nowRFCUnit,
				Step: "daily", Prompt: schema.DailyPrompt, Text: raw, Provenance: prov,
			}); aerr != nil {
				oc.Status = "error"
				oc.Error = "archive raw answer: " + aerr.Error()
				return oc
			}
			archived.Add(1)
		}

		// 4-6. State-touching tail serialized across workers: population read,
		// pure settlement, done marker, sink commit and queue Ack all run under
		// commitMu so the non-thread-safe runtime store sees a consistent
		// order and two workers on the same slot observe each other's commit.
		commitMu.Lock()
		defer commitMu.Unlock()

		// 4. Settle through the shared pure settler with the existing population.
		// Build the slot index once per round under commitMu and append committed
		// unit entries below so multi-unit rounds do not re-sort and re-resolve the
		// entire store on every unit.
		if cfg.Population != nil && !popIdxLoaded {
			pop, perr := cfg.Population.SlotPopulation(ctx)
			if perr != nil {
				addError("slot population %s: %v", oc.Key, perr)
			} else {
				popIdx = indexPopulationBySlot(pop)
				popIdxLoaded = true
			}
		}
		asOf := cfg.Now().Format("2006-01-02")
		settleUnitProjectionWithIndex(p, popIdx, cfg.Corrections, asOf, cfg.Aliases)

		cur, hist := 0, 0
		for _, sr := range p.SlotResults {
			cur += len(sr.Decision.Current)
			hist += len(sr.Decision.Historical)
		}
		oc.Entries = len(p.Entries)
		oc.Slots = len(p.SlotResults)
		oc.Current = cur
		oc.Historical = hist

		// 5. Durable extraction-done marker (separate from queue ack). A fresh
		// extraction always records one; a replay only records a mode-transition
		// marker (e.g. shadow -> pilot/active) so repeated same-mode replays do
		// not append duplicate lines.
		appendMarker := !replayed || (hadDone && existingRec.Mode != string(cfg.Mode))
		if appendMarker {
			donePrompt := answerPrompt
			if replayed && existingRec.Prompt != "" {
				// Zero-model replay preserves the original extraction's prompt
				// version (including "" for older shadow records) and never
				// stamps the current binary's prompt onto an older answer.
				donePrompt = existingRec.Prompt
			}
			guardForMarker := guardID
			if replayed {
				// A mode-transition marker describes the archived answer, not a
				// fresh request under this round's lists.
				guardForMarker = existingRec.PrivacyGuard
			}
			doneRec := ExtractDoneRecord{
				Key: oc.Key, Chat: it.Chat, Day: it.Day, Fingerprint: it.Fingerprint,
				Batch: it.Batch, Mode: string(cfg.Mode), Prompt: donePrompt, At: nowRFCUnit,
				Month: month, ArchiveKey: archiveKey, AnswerBytes: len(raw),
				Observations: p.Observations, NonRealFiltered: p.NonRealFiltered,
				Entries: len(p.Entries), Slots: len(p.SlotResults),
				ModelCalls: oc.ModelCalls, Replayed: replayed,
				PrivacyGuard: guardForMarker,
			}
			if derr := done.Append(doneRec); derr != nil {
				oc.Status = "error"
				oc.Error = "write done marker: " + derr.Error()
				return oc
			}
			doneMarked.Add(1)
		}

		// 6. Commit to the in-memory state outside shadow. Durability and queue Ack are
		// deferred to the checkpoint coordinator: a full Save+Publish happens only at the
		// round boundary, every five minutes, at the pending-byte cap, or on an external
		// save observed by the sink. If a flush fails, this item stays pending and is
		// replayed from its archive/done marker on a later round without a model call.
		if cfg.Mode == ModeShadow {
			oc.Status = "shadow"
			return oc
		}
		if cfg.Sink == nil {
			oc.Status = "error"
			oc.Error = "history executor: sink not configured for " + string(cfg.Mode) + " mode"
			return oc
		}
		if cerr := cfg.Sink.CommitHistoryUnit(ctx, p, cfg.Mode); cerr != nil {
			oc.Status = "error"
			oc.Error = "commit unit: " + cerr.Error()
			return oc
		}
		if popIdxLoaded {
			popIdx.appendEntries(p.Entries)
		}
		committedKeys[oc.Key] = true
		committedUnits.Add(1)
		pendingAcks = append(pendingAcks, it)
		if ferr := flushCheckpointLocked(false, "periodic batch"); ferr != nil {
			// Keep the base outcome; the round-end flush retries and finalization marks
			// this unit unacked if no later attempt succeeds.
			checkpointErr = ferr
		}
		if replayed {
			oc.Status = "replayed"
		} else {
			oc.Status = "processed"
		}
		return oc
	}

	// Worker pool bounded by the concurrency limit.
	workers := cfg.MaxConcurrency
	if workers > len(ranked) {
		workers = len(ranked)
	}
	jobs := make(chan RankedQueueItem)
	var wg sync.WaitGroup
	var mu sync.Mutex
	outcomes := make([]UnitOutcome, 0, len(ranked))
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range jobs {
				oc := processOne(r)
				mu.Lock()
				outcomes = append(outcomes, oc)
				mu.Unlock()
			}
		}()
	}
dispatch:
	for _, r := range ranked {
		if ys.stopped() || checkpointStop.Load() {
			break
		}
		select {
		case jobs <- r:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(jobs)
	wg.Wait()

	// Round-end / cancellation / exit checkpoint: one final Save+Publish covers every
	// unit committed during the round, then their queue terminal events are appended.
	commitMu.Lock()
	if len(pendingAcks) > 0 {
		_ = flushCheckpointLocked(true, "round end")
	}
	for i := range outcomes {
		oc := &outcomes[i]
		oc.Acked = ackedKeys[oc.Key]
		if committedKeys[oc.Key] && !oc.Acked && oc.Status != "error" && oc.Status != "yielded" {
			oc.Status = "error"
			if checkpointErr != nil {
				oc.Error = "checkpoint not durable: " + checkpointErr.Error()
			} else {
				oc.Error = "queue acknowledgement not completed"
			}
		}
	}
	commitMu.Unlock()

	rep.Outcomes = outcomes
	for _, oc := range outcomes {
		switch oc.Status {
		case "processed":
			rep.Processed++
		case "replayed":
			rep.Replayed++
			rep.Processed++
		case "shadow":
			rep.Shadow++
		case "yielded":
			if rep.YieldReason == "" {
				rep.YieldReason = oc.Reason
			}
			rep.Yielded = true
		case "error":
			addError("unit %s/%s: %s", oc.Chat, oc.Day, oc.Error)
		}
		if oc.Acked {
			rep.Acked++
		}
		rep.EntriesProduced += oc.Entries
		rep.SlotResults += oc.Slots
		rep.CurrentValues += oc.Current
		rep.HistoricalValues += oc.Historical
	}
	rep.ModelCalls = int(modelCalls.Load())
	rep.Committed = int(committedUnits.Load())
	rep.Archived = int(archived.Load())
	rep.DoneMarked = int(doneMarked.Load())
	rep.SkippedByPrivacy += int(privacySkips.Load())
	rep.SkippedUnsafeArchive += int(unsafeArchiveSkips.Load())
	rep.SkippedByRefusal += int(refusalSkips.Load())
	rep.MemoryPeakMiB = memPeak.Load()
	rep.MemoryYields = int(memYields.Load())
	if ys.stopped() && rep.YieldReason == "" {
		rep.YieldReason = ys.reasonOr("yield_signal")
		rep.Yielded = true
	}
	if ctx.Err() != nil {
		return finish(), ctx.Err()
	}
	return finish(), nil
}

// loadArchivedAnswer streams one month archive and returns the last parseable
// RawEntry matching archiveKey (matching ReplayArchiveMonth last-wins semantics),
// including its original prompt metadata. A missing or unparseable key returns an
// error so the caller can fall back to a fresh extraction.
func loadArchivedAnswer(store *Store, month, key string) (RawEntry, error) {
	arch, err := store.RawArchive()
	if err != nil {
		return RawEntry{}, err
	}
	var matched []RawEntry
	err = arch.StreamMonth(month, func(e RawEntry) error {
		if e.Key == key {
			matched = append(matched, e)
		}
		return nil
	})
	if err != nil {
		return RawEntry{}, err
	}
	if len(matched) == 0 {
		return RawEntry{}, fmt.Errorf("archived answer key %q not found in %s", key, month)
	}
	return selectLastValidRawEntry(matched)
}

// archiveProvenance resolves the birth-context block for one history unit through
// the SAME shared derivation as the live daily lane (internal/provenance): the
// ref-prefix -> system-code table, tag normalization and metadata session-class
// derivation live in that package, so the history channel keeps no second
// mapping. Bare queue chat IDs are normalized to "chats/<id>" solely in SplitRef
// here; the KB metadata is fetched through the injected adapter with the split
// (entityKind, id). For S1 assistant chats, day.Messages runs the exact shared
// CheckS1Lines cron check when lines are present, and leaves SessionClass empty
// when no lines are available (likewise for untagged S3 agent sessions whose
// SeenSessions/line heuristics are live-only). The shared Derive returns nil
// when every dimension is empty, so the archive row and the model input omit the
// block instead of storing {}.
func archiveProvenance(ctx context.Context, deps ExecDeps, it QueueItem, day KBDay) *schema.Provenance {
	entityKind, id, normRef := provenance.SplitRef(it.Chat)
	var m kbsrc.Meta
	if entityKind != "" && id != "" {
		if ad, ok := deps.KB.(*KBSourceAdapter); ok && ad != nil && ad.Src != nil {
			if detail, err := ad.Src.Get(ctx, entityKind, id); err == nil {
				m = kbsrc.DecodeMeta(detail)
			}
		}
	}
	s1Lines := provenance.S1LinesUnknown
	if strings.HasPrefix(normRef, "chats/persona-") && len(day.Messages) > 0 {
		bodies := make([]string, len(day.Messages))
		for i, msg := range day.Messages {
			bodies[i] = norm.Parse(msg.N, msg.Text).Body
		}
		s1Lines = provenance.CheckS1Lines(bodies)
	}
	return provenance.Derive(provenance.Input{
		Ref:       normRef,
		Kind:      m.Kind,
		Name:      m.Name,
		Space:     m.Space,
		Workspace: provenance.TagValue(m.Tags, "workspace:"),
		Tags:      m.Tags,
		S1Lines:   s1Lines,
	})
}

// recordMemPeak atomically raises the shared peak-memory counter to miB.
func recordMemPeak(peak *atomic.Int64, miB int64) {
	for {
		cur := peak.Load()
		if miB <= cur || peak.CompareAndSwap(cur, miB) {
			return
		}
	}
}

// sortedOutcomeKeys is a test/report helper kept for deterministic ordering
// expectations; outcomes already follow ranked dispatch completion order under
// the worker pool, so callers that need a stable view sort by Key.
func SortOutcomes(out []UnitOutcome) {
	sort.SliceStable(out, func(i, j int) bool { return out[i].Key < out[j].Key })
}
