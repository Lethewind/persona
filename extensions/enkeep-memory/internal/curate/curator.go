// Package curate runs the curator: the daily pass (triage, digest with citations, deterministic checks, items and
// graph), the weekly pass (consolidation, promotion and ageing, conflicts, health checks, spot checks), and the
// proposal queue with its writes to the knowledge base and their undo.
package curate

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/pressure"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Curator holds what a run needs.
type Curator struct {
	// Cards, when set, places the people facet's card lines by the people package's own dimensions (P9);
	// otherwise the consolidation's model judges them like every other facet.
	Cards CardFiler
	Src   kbsrc.Source
	Model model.Model // nil: no model; only the deterministic steps run
	St    *store.Store
	Cfg   Config
	Loc   *time.Location
	Lang  string
	Now   func() time.Time
	Logf  func(format string, args ...any)
	// Extension is the extension id, for the source written into timelines.
	Extension string
	// Live is what pages read without the store's lock: the run's progress and the last snapshot (nil: none).
	Live *Live
	// OnPublish, when set, is called with each new snapshot's state (never to be changed) as it is published, with
	// the store's lock held: the periodic overview's light refresh (internal/overview, L3). It must be quick.
	OnPublish func(st *store.State)
	// ProfileInput, when set, feeds the profile summary instead of the curated entries alone (the periodic overview's
	// patterns first, internal/overview).
	ProfileInput profile.InputProvider
	// Workers > 1: the daily pass makes up to this many model calls at once (curate/prefetch.go); 0 or 1: one at a time.
	Workers   int
	workersMu sync.RWMutex
	// Pressure, when set, is the host's pressure: the daily pass gives way to it (curate/yield.go). nil: never.
	Pressure pressure.Source
	// TuneGovernor adjusts a pass's governor before it starts (tests replace its clock; nil in production).
	TuneGovernor func(*pressure.Governor)
	// prefetchOpts overrides windowSize/probe in package-internal bounded-window tests;
	// always zero-valued in production (written only by tests; default K = 3*W with internal watermark probe).
	prefetchOpts prefetchOpts
	// Hub is the hub beyond the knowledge base (agents, cards, to-dos, memory, the exits' readback); nil: none.
	Hub hubapi.Hub
	// ledger caches the ledger's by=user quotes for ledgerFresh (relays.go); made on first use.
	ledger *ledgerCache
	// ledgerDigestMemo memoizes the compact ledger digest injected into daily requests, keyed by the
	// ledger-state.json mtime+size, so the hundreds of digestRequest calls in one daily pass parse the
	// file at most once per change (0.7.7 build-path CPU fix). Value field: Curator is always used by
	// pointer and the memo's mutex must not be copied after first use.
	ledgerDigestMemo ledgerDigestCache
	// who caches what speaker resolution reads from the knowledge base (curate/speakers.go).
	who *whoCache
	// Collect is the sources' ledger (State.Sources, Cursors, ActiveDays); nil: none kept.
	Collect Collector
	// PostWeekly supplies S12b (ledger.Map) and S12c (portrait.Refresh) hooks executed inside
	// RunWeekly's S12_synth_post_weekly stage under weekly-checkpoint.json protection.
	PostWeekly *PostWeeklyHooks
	// IsPaused, when set, dynamically reports whether pause_background is active (checked at safe batch/stage
	// boundaries for graceful checkpointed pause).
	IsPaused func() bool
	// WeeklyHook, when set (primarily for tests), is invoked after each stage or batch checkpoint commit;
	// returning an error aborts RunWeekly cleanly at that boundary without deleting weekly-checkpoint.json.
	WeeklyHook func(stage string, cp *WeeklyCheckpoint) error
	// OnKBProjects, when set, is called after a successful project-list refresh with the resolved projects.
	// The host app uses it to refresh the wire-place index without another list/Get fan-out.
	OnKBProjects func(projects []entry.KBProject)
	// OnLiveDeltaChange, when set, is called after any LiveDelta append or truncation (outside LiveDeltaLog.mu)
	// so the host app can immediately invalidate memory caches.
	OnLiveDeltaChange func()
	// OnLiveDeltaTombstone and OnLiveDeltaRestore, when set, are called while draining LiveDelta under
	// runMu + c.St.Lock() so the host app synchronizes ledger and portrait lineage tombstones cleanly.
	OnLiveDeltaTombstone func(ev store.LiveDeltaEvent)
	OnLiveDeltaRestore   func(ev store.LiveDeltaEvent)
	// LiveDeltaBeforeTruncateHook, when set (primarily for crash-replay tests), runs strictly after primary
	// state Save()+Publish() and before LiveDelta.TruncateThrough(drainSeq). Returning a non-nil error aborts
	// truncation to simulate a process crash between primary persistence and LiveDelta truncation.
	LiveDeltaBeforeTruncateHook func(drainSeq uint64) error
	// BetweenCommitPhasesHook runs strictly after Phase 1 Save/Retier+Publish (and live-delta
	// truncation) and before Phase 2 acquires fastMu, while runMu and St.mu remain held.
	// For tests only; callers must only set or clear this field when no commit is in flight.
	BetweenCommitPhasesHook func()
	// Phase2SaveHook runs inside Phase 2 right before SaveHotStateOnly(); returning a non-nil
	// error simulates a Phase 2 save failure after Phase 1 has already committed.
	// For tests only; callers must only set or clear this field when no commit is in flight.
	Phase2SaveHook func() error
	// DailyStageHook runs after a non-dry daily pass completes one of its checkpointed stages (DailyStageS1, S2, S3,
	// S4c, S5), on the pass's goroutine; the store's lock is held except after S5. DailyUnitHook runs after each
	// finished Stage 2 unit with the number finished so far. For tests only (they stop a pass at a chosen point);
	// set them only when no pass is running.
	DailyStageHook func(stage string)
	DailyUnitHook  func(done int)
	// CommitPhaseObserver records the S5 commit ordering (save, ledger release,
	// publish, unlock, post-commit reclaim). For tests only; nil in production.
	CommitPhaseObserver func(phase, detail string)
	// DailyHeartbeatInterval overrides the 60s daily progress heartbeat cadence
	// (0 uses DefaultDailyHeartbeatInterval). Intended for tests.
	DailyHeartbeatInterval time.Duration
	// Stage1ReadTimeout overrides the 120s per-call timeout on Stage-1 platform
	// reads (0 uses DefaultStage1ReadTimeout).
	Stage1ReadTimeout time.Duration
	// Stage1OptionalSourceTimeout overrides the 10m fallback ceiling per multi-page Stage-1 source or unit Day read.
	Stage1OptionalSourceTimeout time.Duration

	// runMu strictly serializes primary background write passes (RunDaily, RunWeekly, RunSynth, Forget, Revalidate,
	// and LiveDelta drain commits) so releasing c.St.Lock() between weekly stages/batches never lets concurrent
	// primary writers corrupt state or race on weekly-checkpoint.json.
	// Fast-Path (RunFast) and mark_wrong/restore append to live-delta.jsonl WITHOUT acquiring runMu.
	runMu sync.Mutex
	// fastMu serializes concurrent RunFast invocations against each other without ever contending on runMu.
	fastMu          sync.Mutex
	fastOuterMu     sync.Mutex   // serializes the optional yesterday + today RunFast sequence
	fastArmRequired atomic.Bool  // one 0 -> enabled transition advances existing cursors without model calls
	fastPending     atomic.Int64 // owner-speaking units left for the next fast run
	fastSweptDay    string       // previous day whose unfinished fast units were checked in this process
	forgetMu        sync.Mutex
	forgetEpoch     uint64
	forgottenEpoch  map[string]uint64
	authReadEpoch   map[string]uint64
	hooksMu         sync.RWMutex
	// cfgMu is a leaf lock protecting concurrent reads and hot-reload updates to Cfg.
	// Invariants:
	//   - Never acquire any other lock or invoke external callbacks while holding cfgMu.
	//   - UpdateConfig callbacks must only assign Config fields (replacing slice fields wholesale,
	//     never mutating elements in place); side effects (route rebuilds, cache invalidation,
	//     logging) stay outside cfgMu.
	//   - Never call Config() while holding cfgMu (sync.RWMutex re-entrant RLock deadlocks if a
	//     writer is waiting).
	//   - Cross-package lock order is strictly app.mu -> Curator.cfgMu.
	// Only Config() and UpdateConfig() may reference cfgMu directly.
	cfgMu      sync.RWMutex
	pauseBg    atomic.Bool
	pauseBgSet atomic.Bool
	// dailyCommitting mirrors DailyCheckpointMeta.Committing in memory for lock-free drain status polling.
	dailyCommitting atomic.Bool
	claimsReread    *claimsRereadPass
	// Per-run watermark for Curator.batch: live digested count when the last all-400 batch was skipped.
	all400Run      *store.Run
	all400LastLive int
	// bodyStateSkipMu tracks units skipped by KB completeness envelope (Contract 1)
	// so terminal skip states are recorded without writing Done and clear automatically
	// once the body arrives (body_state becomes complete/truncated or body_bytes > 0).
	bodyStateSkipMu        sync.Mutex
	bodyStateSkips         map[string]string
	bodyStateSkipRunCounts map[string]int
	bodyStateSkipRunByRef  map[string]string
	// fastObsSink captures per-sighting ClaimObs on isolated staging Curators during RunFast
	// so LiveDeltaFastObserve carries strictly this fast sighting's observations rather than
	// the whole cloned entry's historical groups.
	fastObsSink map[string][]entry.ClaimObs
	// stancesSnap caches the immutable stance export view slice built in Publish() keyed by
	// stances-state.json (dir, exists, size, modTime) so serving paths never touch disk or
	// live maps and Publish() avoids reloading unchanged sidecars.
	stancesSnap stancesSnapCache
	// txf holds the files a daily pass writes beside the state until its commit (daily_txn.go).
	txf txnFiles
	// kbMu guards the persistent project-cache runtime and the dirty IDs from kb.changed. It is a leaf lock:
	// never hold it across hub calls or the store lock. kbOnce initializes the runtime lazily; an isolated
	// fast-path curator shares both with its parent so a staging store without a data directory still uses
	// the disk cache loaded by the scheduled passes.
	kbOnce sync.Once
	kbMu   *sync.Mutex
	kb     *kbProjectsRuntime
	// stanceV2Hook holds test-only RSS sampler / unit-cap overrides for the
	// isolated post-daily stance-v2 shadow pipeline.
	stanceV2Hook stanceV2HookState
}

// Config returns a shallow value copy of the curator's current configuration under cfgMu.
// When c is nil, Config returns the zero Config{} (not Defaults()).
// Callers must not mutate slice elements in place; writers replace slice fields wholesale.
func (c *Curator) Config() Config {
	if c == nil {
		return Config{}
	}
	c.cfgMu.RLock()
	cfg := c.Cfg
	c.cfgMu.RUnlock()
	return cfg
}

// UpdateConfig runs fn with exclusive access to c.Cfg under cfgMu.
// cfgMu is a leaf lock: fn must only assign Config fields (replacing slice fields wholesale
// rather than mutating elements in place) and must never call Config(), acquire other locks,
// or perform side effects.
func (c *Curator) UpdateConfig(fn func(*Config)) {
	if c == nil || fn == nil {
		return
	}
	c.cfgMu.Lock()
	fn(&c.Cfg)
	c.cfgMu.Unlock()
}

// SetLiveDeltaHooks installs LiveDelta change/tombstone/restore callbacks safely under hooksMu.
func (c *Curator) SetLiveDeltaHooks(onChange func(), onTombstone, onRestore func(store.LiveDeltaEvent)) {
	if c == nil {
		return
	}
	c.hooksMu.Lock()
	c.OnLiveDeltaChange = onChange
	c.OnLiveDeltaTombstone = onTombstone
	c.OnLiveDeltaRestore = onRestore
	c.hooksMu.Unlock()
}

func (c *Curator) liveDeltaChangeHook() func() {
	if c == nil {
		return nil
	}
	c.hooksMu.RLock()
	fn := c.OnLiveDeltaChange
	c.hooksMu.RUnlock()
	return fn
}

func (c *Curator) liveDeltaTombstoneHook() func(store.LiveDeltaEvent) {
	if c == nil {
		return nil
	}
	c.hooksMu.RLock()
	fn := c.OnLiveDeltaTombstone
	c.hooksMu.RUnlock()
	return fn
}

func (c *Curator) liveDeltaRestoreHook() func(store.LiveDeltaEvent) {
	if c == nil {
		return nil
	}
	c.hooksMu.RLock()
	fn := c.OnLiveDeltaRestore
	c.hooksMu.RUnlock()
	return fn
}

// CloneForIsolatedRun constructs a fresh Curator sharing read-only dependencies and configuration with c,
// bound to st (and optional src override), with Live/OnPublish/caches cleared and fresh sync primitives
// so isolated dry-runs and backup diffs never copy runMu or mutate live state.
func (c *Curator) CloneForIsolatedRun(st *store.Store, src kbsrc.Source) *Curator {
	if c == nil {
		return &Curator{St: st, Src: src}
	}
	if src == nil {
		src = c.Src
	}
	cp := &Curator{
		Cards:        c.Cards,
		Src:          src,
		Model:        c.Model,
		St:           st,
		Cfg:          c.Config(),
		Loc:          c.Loc,
		Lang:         c.Lang,
		Now:          c.Now,
		Logf:         c.Logf,
		Extension:    c.Extension,
		ProfileInput: c.ProfileInput,
		Workers:      c.workers(),
		Hub:          c.Hub,
		Collect:      c.Collect,
		PostWeekly:   c.PostWeekly,
		IsPaused:     c.IsPaused,
		WeeklyHook:   c.WeeklyHook,
	}
	if c.pauseBgSet.Load() {
		cp.pauseBg.Store(c.pauseBg.Load())
		cp.pauseBgSet.Store(true)
	}
	c.shareKBProjects(cp)
	return cp
}

// SetPauseBackground atomically updates the pause_background runtime switch so running background passes
// notice a hot toggle cleanly at the next safe batch/stage boundary.
func (c *Curator) SetPauseBackground(paused bool) {
	if c == nil {
		return
	}
	c.pauseBg.Store(paused)
	c.pauseBgSet.Store(true)
}

// BackgroundPaused reports whether pause_background is currently enabled.
func (c *Curator) BackgroundPaused() bool {
	if c == nil {
		return false
	}
	if c.IsPaused != nil && c.IsPaused() {
		return true
	}
	if c.pauseBgSet.Load() {
		return c.pauseBg.Load()
	}
	return c.Config().PauseBackground
}

// SetWorkers updates the worker width used by subsequent curation stages.
func (c *Curator) SetWorkers(n int) {
	c.workersMu.Lock()
	c.Workers = n
	c.workersMu.Unlock()
}

// workers bounds concurrent curation model work to [1, model.LimitConcurrent].
func (c *Curator) workers() int {
	c.workersMu.RLock()
	w := c.Workers
	c.workersMu.RUnlock()
	return min(max(w, 1), model.LimitConcurrent)
}

func (c *Curator) weeklyWorkers() int { return c.workers() }

// Kinds of entities the daily pass reads. Every source goes through one pipeline: chats of any source (Lark, mail,
// WeChat, GitHub…), documents, meetings, events and recordings, and the hub's other sources (internal/sources: agent
// sessions, ask_user cards, to-dos, "about me", the hand-written memory), which read a day at a time like a chat.
var unitKinds = append([]string{"chats", "docs", "meetings", "events", "recordings"}, srcs.Kinds...)

// Collector is a source that keeps a ledger of what it read (internal/sources): the daily pass hands it the state
// before reading the day's units and after, holding the store's lock.
type Collector interface {
	Begin(st *store.State, day string)
	End(st *store.State, day string, units int)
}

// Unit is one entity's material for one day.
type Unit struct {
	Ref    string // "<kind>/<id>"
	Entity string
	Meta   kbsrc.Meta
	Day    string
	Lines  []norm.Line
	// OwnerRecently: chats only; the owner wrote in it within activity_days before Day.
	OwnerRecently bool
	// Who is each line's speaker after resolution (design 3.2, internal/speaker): line number → entry.WhoSelf,
	// "person:<kb id>", or "" (unresolved: never attributed to anyone, never used for ③④⑥ or ⑤′). Nil until resolved.
	Who map[int]string
	// WhoWhy says how each line got its Who (speaker.Why*), for the attribution table and checks.
	WhoWhy map[int]string
	// SelfOff, when set, is why the user's own lines here may not teach ③④⑥ (a weak kb.owner in a group or mail,
	// design 5.0); the text is the page's hint. The assistant's and agents' conversations never have it.
	SelfOff string
	// OwnerLast: groups only; how many days before Day the owner last wrote in it, within the lookback (activity_days,
	// or engaged_days with tiers); 0: not within it.
	OwnerLast int
	// Recording revision tracking and speaker epistemic provenance.
	PrevRev       string                         // previous S11/<id> cursor signature (empty on first read)
	CurrRev       string                         // current recording version signature (legacy fields plus optional recap markers)
	EntryUpdated  time.Time                      // kb.list/kb.recent entry Updated timestamp for recording skip cursors
	WhoAuthority  map[int]entry.SpeakerAuthority // line number → speaker epistemic authority
	WhoReportedBy map[int]string                 // line number → attribution source when Authority == AuthReportedByOther
	// StaleFetchedAt is populated when the KB completeness envelope reports a stale body
	// (body_source_updated_at or modified_at > body_fetched_at) and propagated into Evidence.Note.
	StaleFetchedAt string
	// ObsFP and ObsHash are, for a document or meeting unit, its entry's fingerprint and its content's hash: what the
	// commit of the day's daily pass records (docobserved.go) so a later day's pickup of it can be told unchanged.
	ObsFP, ObsHash string
	// Era, when set (e.g. entry.EraHistory), stamps every evidence row emitted by entryEvidenceWith.
	Era string
	// docSuspect is the whole-document suspect category that held back self-attribution for an authored doc.
	docSuspect string
}

func (c *Curator) recordBodyStateSkip(ref, state string) {
	if c == nil || ref == "" {
		return
	}
	c.bodyStateSkipMu.Lock()
	defer c.bodyStateSkipMu.Unlock()
	if c.bodyStateSkips == nil {
		c.bodyStateSkips = map[string]string{}
	}
	if c.bodyStateSkipRunCounts == nil {
		c.bodyStateSkipRunCounts = map[string]int{}
	}
	if c.bodyStateSkipRunByRef == nil {
		c.bodyStateSkipRunByRef = map[string]string{}
	}
	c.bodyStateSkips[ref] = state
	c.bodyStateSkipRunCounts[state]++
	c.bodyStateSkipRunByRef[ref] = state
}

func (c *Curator) clearBodyStateSkip(ref string) {
	if c == nil || ref == "" {
		return
	}
	c.bodyStateSkipMu.Lock()
	delete(c.bodyStateSkips, ref)
	delete(c.bodyStateSkipRunByRef, ref)
	c.bodyStateSkipMu.Unlock()
}

// SkippedBodyState returns the last recorded KB completeness skip state for ref, or "".
func (c *Curator) SkippedBodyState(ref string) string {
	if c == nil || ref == "" {
		return ""
	}
	c.bodyStateSkipMu.Lock()
	defer c.bodyStateSkipMu.Unlock()
	return c.bodyStateSkips[ref]
}

// RetiredSourcesFile is the optional state-directory registry listing explicitly
// retired source paths/KB refs (either ["docs/old.md"], {"sources":["docs/old.md"]},
// or {"docs/old.md":false}). Unknown/unregistered paths are never treated as retired.
const RetiredSourcesFile = "retired_sources.json"

// CollectRetiredSources constructs an immutable explicit-retired map (ref -> false)
// from persisted terminal bodystate:not_found recording cursors and the optional
// <stateDir>/retired_sources.json registry. Callers MUST either hold the store lock
// (such as Curator.Publish) or exclusively own cursors (such as offline CLI reads).
func CollectRetiredSources(stateDir string, cursors map[string]string) map[string]bool {
	var out map[string]bool
	markRetired := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			return
		}
		if out == nil {
			out = make(map[string]bool, 4)
		}
		out[ref] = false
	}
	if len(cursors) > 0 {
		recPrefix := entry.SrcRecording + "/"
		notFoundPrefix := RecordingBodyStateCursorPrefix + kbsrc.BodyStateNotFound + ":"
		for k, v := range cursors {
			if strings.HasPrefix(k, recPrefix) && strings.HasPrefix(v, notFoundPrefix) {
				markRetired("recordings/" + strings.TrimPrefix(k, recPrefix))
			}
		}
	}
	if dir := strings.TrimSpace(stateDir); dir != "" {
		if raw, err := os.ReadFile(filepath.Join(dir, RetiredSourcesFile)); err == nil && len(raw) > 0 {
			var arr []string
			if json.Unmarshal(raw, &arr) == nil && len(arr) > 0 {
				for _, s := range arr {
					markRetired(s)
				}
			} else {
				var obj struct {
					Sources []string `json:"sources"`
				}
				if json.Unmarshal(raw, &obj) == nil && len(obj.Sources) > 0 {
					for _, s := range obj.Sources {
						markRetired(s)
					}
				} else {
					var m map[string]bool
					if json.Unmarshal(raw, &m) == nil {
						for k, active := range m {
							if !active {
								markRetired(k)
							}
						}
					}
				}
			}
		}
	}
	return out
}

// buildRetiredSourcesLocked builds the immutable retired-sources set once per
// Publish() while the caller holds the store lock. It combines persisted
// bodystate:not_found cursors, runtime bodyStateSkips observations, and
// <stateDir>/retired_sources.json. The returned map must never be mutated after
// publication.
func (c *Curator) buildRetiredSourcesLocked() map[string]bool {
	if c == nil {
		return nil
	}
	var dir string
	var cursors map[string]string
	if c.St != nil {
		dir = c.St.Dir
		if c.St.S != nil {
			cursors = c.St.S.Cursors
		}
	}
	out := CollectRetiredSources(dir, cursors)
	c.bodyStateSkipMu.Lock()
	for ref, st := range c.bodyStateSkips {
		if strings.EqualFold(strings.TrimSpace(st), kbsrc.BodyStateNotFound) {
			ref = strings.TrimSpace(ref)
			if ref != "" {
				if out == nil {
					out = make(map[string]bool, 4)
				}
				out[ref] = false
			}
		}
	}
	c.bodyStateSkipMu.Unlock()
	return out
}

// RetiredSourcesSnapshot returns the immutable explicit-retired map (ref -> false)
// captured on the current published Live snapshot. Serving paths read only this
// published map and never touch live c.St.S.Cursors or perform disk I/O.
func (c *Curator) RetiredSourcesSnapshot() map[string]bool {
	if c == nil || c.Live == nil {
		return nil
	}
	if snap := c.Live.Snapshot(); snap != nil {
		return snap.RetiredSources
	}
	return nil
}

// RecordingBodyStateCursorPrefix prefixes synthetic recording cursors committed
// for terminal non-extractable KB body states so subsequent runs avoid repeating
// kb.get RPCs and skip logs while still waking up on body_state/body_bytes/updated changes.
const RecordingBodyStateCursorPrefix = "bodystate:"

// RecordingSkipCursorPrefix prefixes synthetic recording cursors committed for
// deterministic non-admitted recordings (private metadata, empty body, triage-skipped,
// or stale not_found listing) so subsequent runs avoid repeating kb.get RPCs while
// still waking up when Updated advances or DirtyRecordings is marked again.
const RecordingSkipCursorPrefix = "skip:"

func formatRecordingBodyStateCursor(state string, bodyBytes int, updated time.Time) string {
	if !updated.IsZero() {
		return fmt.Sprintf("%s%s:%d:%d", RecordingBodyStateCursorPrefix, state, bodyBytes, updated.UTC().Unix())
	}
	return fmt.Sprintf("%s%s:%d", RecordingBodyStateCursorPrefix, state, bodyBytes)
}

func recordingSkipReason(reason string) string {
	reason = strings.ToLower(strings.TrimSpace(reason))
	if reason == "" {
		return "skipped"
	}
	return reason
}

func formatRecordingSkipCursor(reason string, updated time.Time) string {
	if updated.IsZero() {
		return ""
	}
	return fmt.Sprintf("%s%s:%d", RecordingSkipCursorPrefix, recordingSkipReason(reason), updated.UTC().Unix())
}

// formatRecordingNonContentCursor keeps every deterministic non-content outcome in the synthetic
// skip namespace, even when the listing has no Updated timestamp. A content signature must never
// be reused as the cursor for an empty, private, missing, or triage-skipped recording: doing so
// could make a later body arrival look unchanged.
func formatRecordingNonContentCursor(reason string, updated time.Time) string {
	if cur := formatRecordingSkipCursor(reason, updated); cur != "" {
		return cur
	}
	return fmt.Sprintf("%s%s:0", RecordingSkipCursorPrefix, recordingSkipReason(reason))
}

// recordingContentSigUnchanged reports whether prev is the exact content signature currently
// reported by the KB. Synthetic skip/body-state cursors never qualify. An empty current signature
// fails open so recordings without version markers are still read and digested.
func recordingContentSigUnchanged(prevRev, currRev string) bool {
	prevRev = strings.TrimSpace(prevRev)
	currRev = strings.TrimSpace(currRev)
	if prevRev == "" || currRev == "" || prevRev != currRev {
		return false
	}
	return !strings.HasPrefix(prevRev, RecordingSkipCursorPrefix) &&
		!strings.HasPrefix(prevRev, RecordingBodyStateCursorPrefix)
}

func recordingBodyStateCursorUnchanged(prevRev string, updated time.Time) bool {
	if updated.IsZero() || !strings.HasPrefix(prevRev, RecordingBodyStateCursorPrefix) {
		return false
	}
	parts := strings.Split(prevRev, ":")
	if len(parts) != 4 {
		return false
	}
	return parts[3] == strconv.FormatInt(updated.UTC().Unix(), 10)
}

func recordingSkipCursorUnchanged(prevRev string, updated time.Time) bool {
	if recordingBodyStateCursorUnchanged(prevRev, updated) {
		return true
	}
	if updated.IsZero() || !strings.HasPrefix(prevRev, RecordingSkipCursorPrefix) {
		return false
	}
	parts := strings.Split(prevRev, ":")
	if len(parts) != 3 {
		return false
	}
	return parts[2] == strconv.FormatInt(updated.UTC().Unix(), 10)
}

// recordingDirtyResolution captures one deterministic non-admitted recording
// discovered during Stage 1 read or triage so RunDaily can clear its DirtyRecordings
// mark and commit any skip/body-state cursor at Stage 5 commit (never in dry-run,
// and guarded against concurrent kb.changed marks).
type recordingDirtyResolution struct {
	id         string
	reason     string
	cursor     string
	clearDirty bool
}

func (c *Curator) drainBodyStateSkipCounts() map[string]int {
	if c == nil {
		return nil
	}
	c.bodyStateSkipMu.Lock()
	defer c.bodyStateSkipMu.Unlock()
	if len(c.bodyStateSkipRunCounts) == 0 {
		c.bodyStateSkipRunByRef = nil
		return nil
	}
	out := c.bodyStateSkipRunCounts
	c.bodyStateSkipRunCounts = nil
	c.bodyStateSkipRunByRef = nil
	return out
}

// drainBodyStateSkipRunRefs returns per-ref body-state skips recorded in the current read
// attempt (replacing duplicates on retry) and clears both run-scoped skip maps.
func (c *Curator) drainBodyStateSkipRunRefs() map[string]string {
	if c == nil {
		return nil
	}
	c.bodyStateSkipMu.Lock()
	defer c.bodyStateSkipMu.Unlock()
	c.bodyStateSkipRunCounts = nil
	if len(c.bodyStateSkipRunByRef) == 0 {
		return nil
	}
	out := c.bodyStateSkipRunByRef
	c.bodyStateSkipRunByRef = nil
	return out
}

func metaHasBodyContent(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var m struct {
		Note    string `json:"note"`
		Content string `json:"content"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	return strings.TrimSpace(m.Note) != "" || strings.TrimSpace(m.Content) != ""
}

// IsRecordingUpgrade reports whether u is a recording unit whose version signature changed since the last committed
// cursor (enabling downstream ingest to retire stale claims from the previous revision).
func (u Unit) IsRecordingUpgrade() bool {
	return u.Entity == "recordings" && u.PrevRev != "" && u.CurrRev != "" && u.PrevRev != u.CurrRev
}

const (
	maxRecordingTextRunes = 16000
	maxMetaEntityRunes    = 12000
)

// RecordingCursorKey returns the State.Cursors key for a recording id ("S11/<id>").
func RecordingCursorKey(id string) string {
	return entry.SrcRecording + "/" + strings.TrimSpace(id)
}

// MarkRecordingDirty flags a recording id in st.DirtyRecordings so subsequent daily passes re-read it even when
// its StartedAt predates the daily window (called on kb.changed events by downstream wiring).
func MarkRecordingDirty(st *store.State, id, reason string) {
	if st == nil {
		return
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	if st.DirtyRecordings == nil {
		st.DirtyRecordings = map[string]string{}
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "changed"
	}
	st.DirtyRecordings[id] = reason
}

// CommitRecordingCursor persists the recording's version cursor ("S11/<id>") and clears any DirtyRecordings flag
// after the recording unit has been successfully digested.
func CommitRecordingCursor(st *store.State, id, rev string) {
	if st == nil {
		return
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	if rev = strings.TrimSpace(rev); rev != "" {
		if st.Cursors == nil {
			st.Cursors = map[string]string{}
		}
		st.Cursors[RecordingCursorKey(id)] = rev
	}
	if st.DirtyRecordings != nil {
		delete(st.DirtyRecordings, id)
	}
}

// CommitRecordingUnit commits the cursor and clears DirtyRecordings for a digested recording unit.
func CommitRecordingUnit(st *store.State, u Unit) {
	if st == nil || u.Entity != "recordings" {
		return
	}
	id := strings.TrimSpace(strings.TrimPrefix(u.Ref, "recordings/"))
	if id == "" {
		id = strings.TrimSpace(u.Meta.ID)
	}
	rev := strings.TrimSpace(u.CurrRev)
	if rev == "" {
		rev = strings.TrimSpace(u.Meta.SourceRev)
	}
	CommitRecordingCursor(st, id, rev)
}

func (c *Curator) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

func (c *Curator) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Curator) language() string {
	if lang := c.Config().Language; lang != "" {
		return lang
	}
	if c.Lang != "" {
		return c.Lang
	}
	return "zh-Hans"
}

// ownerNames: the hub's owner (name, aliases) plus the user's additions, without the generic words ("用户", "我",
// "owner"…) that the hub uses as a default name or that a configuration may list: they are in half the lines of
// any group, and every check downstream (triage's mentions, the window's "owner named", the graph's owner node)
// would take them for the owner. Lines by the owner are recognised by their speaker (norm.Me), not by name.
func (c *Curator) ownerNames(ctx context.Context) []string {
	out, _ := c.ownerNamesWithBudget(ctx)
	return out
}

func (c *Curator) ownerNamesWithBudget(ctx context.Context) ([]string, error) {
	var out []string
	var o wire.KBOwner
	var err error
	if src := c.src(ctx); src != nil {
		o, err = src.Owner(ctx)
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, ErrDailyStage1ReadTimeout) {
		return nil, err
	}
	if err == nil {
		out = append(out, o.Name)
		out = append(out, o.Aliases...)
		for _, h := range o.Handles {
			if h.Kind == "email" {
				if local, _, ok := strings.Cut(h.Value, "@"); ok && len(local) >= 3 {
					out = append(out, local)
				}
			}
		}
	}
	out = append(out, c.Config().OwnerAliases...)
	var clean []string
	for _, n := range out {
		n = strings.TrimSpace(n)
		if n != "" && !slices.ContainsFunc(clean, func(x string) bool { return norm.Q(x) == norm.Q(n) }) {
			clean = append(clean, n)
		}
	}
	return voice.Names(clean), nil
}

// units lists every entity with material on day, from every source at once (kb.recent). A chat's entry carries
// the time of its newest message, so a chat that also had messages after the day is listed too: the window runs
// from the start of the day to now, and kb.day says whether the chat had messages that day. Other kinds count only
// when they changed within the day.
func (c *Curator) units(ctx context.Context, day string) ([]Unit, error) {
	us, _, err := c.unitsWithStats(ctx, day)
	return us, err
}

// unitsWithStats is units, also reporting how many single conversations/entities were skipped because
// the platform explicitly refused reading them (kbsrc.ErrReadRefused).
func (c *Curator) unitsWithStats(ctx context.Context, day string) ([]Unit, int, error) {
	return c.unitsWhereForKindsWithStats(ctx, day, nil, nil)
}

// unitsWhere is units, only those keep (by kind and id) wants read; nil: every one.
func (c *Curator) unitsWhere(ctx context.Context, day string, keep func(kind, id string) bool) ([]Unit, error) {
	us, _, err := c.unitsWhereForKindsWithStats(ctx, day, nil, keep)
	return us, err
}

// unitsWhereForKinds is unitsWhere restricted to kinds at the source Recent query level (nil: all kinds).
func (c *Curator) unitsWhereForKinds(ctx context.Context, day string, kinds []string, keep func(kind, id string) bool) ([]Unit, error) {
	us, _, err := c.unitsWhereForKindsWithStats(ctx, day, kinds, keep)
	return us, err
}

// unitsWithStatsAndRecordingResolutions is unitsWithStats, also returning deterministic
// non-admitted recording resolutions to be committed (cursor + DirtyRecordings cleanup)
// at Stage 5 of a non-dry RunDaily pass instead of mutating state during Stage 1 read.
func (c *Curator) unitsWithStatsAndRecordingResolutions(ctx context.Context, day string) ([]Unit, int, []recordingDirtyResolution, error) {
	return c.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(ctx, day, nil)
}

// unitsWithStatsAndRecordingResolutionsAllowingPastEnd is the resume path for a
// legacy checkpoint without a frozen snapshot. A non-day entity whose ref is in
// the existing unit frame remains readable even when a later edit moved its
// Updated timestamp past the target-day end.
func (c *Curator) unitsWithStatsAndRecordingResolutionsAllowingPastEnd(ctx context.Context, day string, allowPastEnd func(kind, id string) bool) ([]Unit, int, []recordingDirtyResolution, error) {
	us, refused, _, _, resolutions, err := c.unitsWithStatsAndRecordingResolutionsAndRefusals(ctx, day, allowPastEnd, false)
	return us, refused, resolutions, err
}

func (c *Curator) unitsWithStatsAndRecordingResolutionsAndRefusals(ctx context.Context, day string, allowPastEnd func(kind, id string) bool, deferRelayVerify bool) ([]Unit, int, []dailyRefusedEntry, int, []recordingDirtyResolution, error) {
	var resolutions []recordingDirtyResolution
	us, refused, refusedEntries, pickups, err := c.unitsWhereForKindsWithStatsAndResolutionsAndRefusals(ctx, day, nil, nil, &resolutions, allowPastEnd, deferRelayVerify)
	return us, refused, refusedEntries, pickups, resolutions, err
}

type convMetaStore interface {
	ExportConversationMeta(chatID string) (convsrc.ConversationSnapshot, bool)
	SeedConversationMeta(snaps []convsrc.ConversationSnapshot)
}

func (c *Curator) convMetaSource() convMetaStore {
	if c == nil {
		return nil
	}
	cur := c.Src
	for cur != nil {
		if cms, ok := cur.(convMetaStore); ok {
			return cms
		}
		switch s := cur.(type) {
		case *kbsrc.DryRun:
			cur = s.Source
		case *srcs.Source:
			cur = s.Source
		default:
			return nil
		}
	}
	return nil
}

func (c *Curator) captureRefusedEntry(e wire.KBEntry, isExtraRec, pickup bool, fp string, hadDocObsRec bool) dailyRefusedEntry {
	item := dailyRefusedEntry{
		Entry:        e,
		IsExtraRec:   isExtraRec,
		Pickup:       pickup,
		FP:           fp,
		HadDocObsRec: hadDocObsRec,
	}
	if e.Kind == "chats" && strings.HasPrefix(e.ID, convsrc.Prefix) {
		if cms := c.convMetaSource(); cms != nil {
			if snap, ok := cms.ExportConversationMeta(e.ID); ok && convsrc.Prefix+strings.TrimSpace(snap.ID) == e.ID {
				item.ConvMeta = &snap
			}
		}
		if item.ConvMeta == nil {
			id := strings.TrimPrefix(e.ID, convsrc.Prefix)
			item.ConvMeta = &convsrc.ConversationSnapshot{
				ID:         id,
				Title:      e.Name,
				Updated:    e.Updated,
				Space:      convsrc.InferSpace(e.ID, e.Name),
				Unverified: e.Extra == "assistant:unverified",
			}
		}
	}
	return item
}

func (c *Curator) seedRefusedConvMeta(entries []dailyRefusedEntry) {
	cms := c.convMetaSource()
	if cms == nil || len(entries) == 0 {
		return
	}
	var snaps []convsrc.ConversationSnapshot
	for _, item := range entries {
		if item.Entry.Kind == "chats" && strings.HasPrefix(item.Entry.ID, convsrc.Prefix) {
			if item.ConvMeta != nil && convsrc.Prefix+strings.TrimSpace(item.ConvMeta.ID) == item.Entry.ID {
				snaps = append(snaps, *item.ConvMeta)
			} else {
				snaps = append(snaps, convsrc.ConversationSnapshot{
					ID:         strings.TrimPrefix(item.Entry.ID, convsrc.Prefix),
					Title:      item.Entry.Name,
					Updated:    item.Entry.Updated,
					Space:      convsrc.InferSpace(item.Entry.ID, item.Entry.Name),
					Unverified: item.Entry.Extra == "assistant:unverified",
				})
			}
		}
	}
	if len(snaps) > 0 {
		cms.SeedConversationMeta(snaps)
	}
}

// stage1ErrorCode returns only a fixed content-free error code (never platform error
// prose, titles, or file paths) for Stage-1 logs and checkpoint LastError metadata.
func stage1ErrorCode(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, ErrDailyStage1ReadTimeout):
		return "stage1_timeout"
	case errors.Is(err, convsrc.ErrAway):
		return "assistant_away"
	case errors.Is(err, ErrBackgroundPaused):
		return "background_paused"
	case errors.Is(err, pressure.ErrSuspended):
		return "host_suspended"
	case errors.Is(err, ErrDailyReadRefusedRetry):
		return "read_refused_retry"
	case errors.Is(err, kbsrc.ErrNotFound):
		return "not_found"
	case errors.Is(err, kbsrc.ErrReadRefused):
		return readRefusedCode(err)
	}
	var e *ext.Error
	if errors.As(err, &e) {
		switch e.Code {
		case "bad_request", "forbidden", "refused", "conversation_deleted",
			"internal", "unavailable", "rate_limited", "timeout", "unauthorized",
			wire.AssistantErrorCodeNotFound, wire.ErrorCodePermissionDenied:
			return e.Code
		}
		return "rpc_error"
	}
	return "read_error"
}

// sanitizeCheckpointError ensures raw platform *ext.Error prose never reaches checkpoint meta.LastError.
func sanitizeCheckpointError(err error) string {
	if err == nil {
		return ""
	}
	var extErr *ext.Error
	if errors.As(err, &extErr) {
		return "rpc_error:" + stage1ErrorCode(err)
	}
	return err.Error()
}

// sanitizeStage1ReadError strips raw platform error prose/paths while preserving errors.Is
// classification for cancellation, timeouts, pause, host pressure, and assistant-away errors.
func sanitizeStage1ReadError(day string, err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("daily %s stage-1 read: %w", day, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("daily %s stage-1 read: %w", day, context.DeadlineExceeded)
	case errors.Is(err, convsrc.ErrAway):
		return fmt.Errorf("daily %s stage-1 read: %w", day, convsrc.ErrAway)
	case errors.Is(err, ErrBackgroundPaused):
		return fmt.Errorf("daily %s stage-1 read: %w", day, ErrBackgroundPaused)
	case errors.Is(err, pressure.ErrSuspended):
		return fmt.Errorf("daily %s stage-1 read: %w", day, pressure.ErrSuspended)
	case errors.Is(err, ErrDailyStage1ReadTimeout):
		return fmt.Errorf("daily %s stage-1 read: %w", day, ErrDailyStage1ReadTimeout)
	case errors.Is(err, ErrDailyReadRefusedRetry):
		return fmt.Errorf("daily %s stage-1 read: %w", day, ErrDailyReadRefusedRetry)
	default:
		return fmt.Errorf("daily %s stage-1 read failed (code=%s)", day, stage1ErrorCode(err))
	}
}

// stage1FoldState shares doc/meeting pickup filtering, content-hash dedup, 60-pickup cap,
// and ObsFP assignment identically between the initial Stage-1 pass and retryRefusedUnits.
type stage1FoldState struct {
	pickups             int
	pickupsCapped       int
	pickupsUnchanged    int
	pickupsMentionsOnly int
	authoredSuspect     map[string]int
}

func (f *stage1FoldState) fold(c *Curator, day, kind string, pickup bool, fp string, rec *docObsRecord, u Unit, ok bool) (Unit, bool) {
	if !ok {
		return Unit{}, false
	}
	if pickup && kind == "docs" && isMentionsOnlyDoc(u.Meta.Signals) {
		f.pickupsMentionsOnly++
		return Unit{}, false
	}
	if fp != "" && u.ObsHash != "" {
		u.ObsFP = fp
		if pickup {
			if cur := c.docObsOf(u.Ref); cur != nil && cur.hash == u.ObsHash && cur.day != day {
				f.pickupsUnchanged++ // the entry moved, the text did not
				return Unit{}, false
			}
		}
	}
	if pickup && rec == nil {
		if f.pickups >= docObsPickupCap {
			f.pickupsCapped++
			return Unit{}, false
		}
		f.pickups++
	}
	if u.docSuspect != "" {
		if f.authoredSuspect == nil {
			f.authoredSuspect = map[string]int{}
		}
		f.authoredSuspect[u.docSuspect]++
	}
	return u, true
}

// retryRefusedUnits re-reads only the previously refused (or re-dirtied) Stage-1 entries
// without calling kb.recent or re-reading already-read units. It shares the same doc/meeting
// folding rules, convsrc metadata seeding, unit timeout retry, and unverified degradation as
// the initial Stage-1 read.
func (c *Curator) retryRefusedUnits(ctx context.Context, day string, entries []dailyRefusedEntry, initialPickups int, resolutions *[]recordingDirtyResolution) (recovered []Unit, stillRefused []dailyRefusedEntry, pickups int, err error) {
	c.seedRefusedConvMeta(entries)
	tracker := stage1TrackerOf(ctx)
	fstate := stage1FoldState{pickups: initialPickups}
	pickupsReserved := 0
	var tstate stage1TimeoutState

	for _, item := range entries {
		if err := yieldStep(ctx); err != nil {
			return nil, stillRefused, fstate.pickups, err
		}
		e := item.Entry
		kind := e.Kind
		if kind == "recordings" && !c.recordingsEnabled() {
			continue
		}
		var rec *docObsRecord
		if item.Pickup {
			rec = c.docObsOf(kind + "/" + e.ID)
			if rec != nil && item.FP != "" && rec.fp == item.FP && rec.day != day {
				fstate.pickupsUnchanged++
				continue
			}
			if rec == nil && !item.HadDocObsRec && fstate.pickups+pickupsReserved >= docObsPickupCap {
				fstate.pickupsCapped++
				continue
			}
		}
		unitRef := kind + "/" + e.ID
		unitCtx := withStage1UnitScope(ctx, unitRef)
		resLen := 0
		if resolutions != nil {
			resLen = len(*resolutions)
		}
		var (
			u    Unit
			ok   bool
			uErr error
		)
		if item.IsExtraRec {
			u, ok, uErr = c.recordingUnitWithResolutions(unitCtx, e, day, false, resolutions)
		} else {
			u, ok, uErr = c.unitWithResolutions(unitCtx, kind, e, day, resolutions)
		}
		if ctx != nil && ctx.Err() != nil {
			return nil, stillRefused, fstate.pickups, ctx.Err()
		}
		if cerr := tracker.commonTimeoutErr(); cerr != nil {
			return nil, stillRefused, fstate.pickups, cerr
		}
		uTimedOut := tracker.hasUnitTimeout(unitRef) || errors.Is(uErr, ErrDailyStage1ReadTimeout)
		if uTimedOut {
			if resolutions != nil && len(*resolutions) > resLen {
				*resolutions = (*resolutions)[:resLen]
			}
			isUnverified := kind == "chats" && (e.Extra == "assistant:unverified" || (item.ConvMeta != nil && item.ConvMeta.Unverified))
			if isUnverified {
				tracker.resolveUnit(unitRef)
				tstate.items = append(tstate.items, stage1TimeoutItem{
					kind:         kind,
					entry:        e,
					pickup:       item.Pickup,
					fp:           item.FP,
					rec:          rec,
					hadDocObsRec: item.HadDocObsRec || rec != nil,
					isExtraRec:   item.IsExtraRec,
					unverified:   true,
					convMeta:     item.ConvMeta,
				})
				continue
			}
			if item.Pickup && rec == nil && !item.HadDocObsRec {
				pickupsReserved++
			}
			tstate.total++
			tstate.consecutive++
			tstate.items = append(tstate.items, stage1TimeoutItem{
				kind:         kind,
				entry:        e,
				pickup:       item.Pickup,
				fp:           item.FP,
				rec:          rec,
				hadDocObsRec: item.HadDocObsRec || rec != nil,
				isExtraRec:   item.IsExtraRec,
				convMeta:     item.ConvMeta,
			})
			if tstate.consecutive >= stage1MaxConsecutiveTimeouts {
				return nil, stillRefused, fstate.pickups, fmt.Errorf("%w: daily %s stage-1 aborted after %d consecutive unit timeouts (total=%d)",
					ErrDailyStage1ReadTimeout, day, tstate.consecutive, tstate.total)
			}
			continue
		}
		tstate.consecutive = 0
		if uErr != nil {
			if errors.Is(uErr, kbsrc.ErrReadRefused) {
				stillRefused = append(stillRefused, item)
				c.logf("read %s: skipped refused %s/%s (code=%s)", day, kind, e.ID, readRefusedCode(uErr))
				continue
			}
			if item.IsExtraRec {
				c.logf("daily %s stage S1 refusal retry: recording skipped (code=%s)", day, stage1ErrorCode(uErr))
				continue
			}
			return nil, stillRefused, fstate.pickups, sanitizeStage1ReadError(day, uErr)
		}
		if item.IsExtraRec {
			if ok {
				recovered = append(recovered, u)
			}
		} else {
			effectiveRec := rec
			if effectiveRec == nil && item.HadDocObsRec {
				effectiveRec = &docObsRecord{}
			}
			if folded, keep := fstate.fold(c, day, kind, item.Pickup, item.FP, effectiveRec, u, ok); keep {
				recovered = append(recovered, folded)
			}
		}
	}

	if len(tstate.items) > 0 {
		c.logf("daily %s stage S1 retrying %d timed-out unit(s)", day, len(tstate.items))
		stillTimedOut := 0
		unverifiedSkipped := 0
		retryConsecutive := 0
		for _, item := range tstate.items {
			if err := yieldStep(ctx); err != nil {
				return nil, stillRefused, fstate.pickups, err
			}
			unitRef := item.kind + "/" + item.entry.ID
			tracker.beginUnitRetry(unitRef)
			unitCtx := withStage1UnitScope(ctx, unitRef)
			resLen := 0
			if resolutions != nil {
				resLen = len(*resolutions)
			}
			var (
				u    Unit
				ok   bool
				uErr error
			)
			if item.isExtraRec {
				u, ok, uErr = c.recordingUnitWithResolutions(unitCtx, item.entry, day, false, resolutions)
			} else {
				u, ok, uErr = c.unitWithResolutions(unitCtx, item.kind, item.entry, day, resolutions)
			}
			if ctx != nil && ctx.Err() != nil {
				return nil, stillRefused, fstate.pickups, ctx.Err()
			}
			if cerr := tracker.commonTimeoutErr(); cerr != nil {
				return nil, stillRefused, fstate.pickups, cerr
			}
			uTimedOut := tracker.hasUnitRetryTimeout(unitRef) || errors.Is(uErr, ErrDailyStage1ReadTimeout)
			if uTimedOut {
				if resolutions != nil && len(*resolutions) > resLen {
					*resolutions = (*resolutions)[:resLen]
				}
				if item.unverified {
					tracker.resolveUnit(unitRef)
					unverifiedSkipped++
					continue
				}
				stillTimedOut++
				retryConsecutive++
				if retryConsecutive >= stage1MaxConsecutiveTimeouts {
					break
				}
				continue
			}
			if !item.unverified {
				retryConsecutive = 0
			}
			tracker.resolveUnit(unitRef)
			if item.pickup && !item.hadDocObsRec && item.rec == nil && pickupsReserved > 0 {
				pickupsReserved--
			}
			if uErr != nil {
				if errors.Is(uErr, kbsrc.ErrReadRefused) {
					re := c.captureRefusedEntry(item.entry, item.isExtraRec, item.pickup, item.fp, item.hadDocObsRec || item.rec != nil)
					if item.convMeta != nil {
						re.ConvMeta = item.convMeta
					}
					stillRefused = append(stillRefused, re)
					c.logf("read %s: skipped refused %s/%s (code=%s)", day, item.kind, item.entry.ID, readRefusedCode(uErr))
					continue
				}
				if item.isExtraRec {
					c.logf("daily %s stage S1 refusal retry: recording skipped (code=%s)", day, stage1ErrorCode(uErr))
					continue
				}
				return nil, stillRefused, fstate.pickups, sanitizeStage1ReadError(day, uErr)
			}
			if item.isExtraRec {
				if ok {
					recovered = append(recovered, u)
				}
			} else {
				effectiveRec := item.rec
				if effectiveRec == nil && item.hadDocObsRec {
					effectiveRec = &docObsRecord{}
				}
				if folded, keep := fstate.fold(c, day, item.kind, item.pickup, item.fp, effectiveRec, u, ok); keep {
					recovered = append(recovered, folded)
				}
			}
		}
		if unverifiedSkipped > 0 {
			c.logf("daily %s stage1 read: source=assistant.conversations unverified_skipped=%d", day, unverifiedSkipped)
		}
		if stillTimedOut > 0 {
			return nil, stillRefused, fstate.pickups, fmt.Errorf("%w: daily %s stage-1 read timed out on %d unit(s) after retry (initial_timeouts=%d)",
				ErrDailyStage1ReadTimeout, day, stillTimedOut, tstate.total)
		}
	}
	if fstate.pickupsUnchanged > 0 || fstate.pickupsCapped > 0 || fstate.pickupsMentionsOnly > 0 {
		c.logf("read %s: document pickups skipped: unchanged=%d over_cap=%d mentions_only=%d", day, fstate.pickupsUnchanged, fstate.pickupsCapped, fstate.pickupsMentionsOnly)
	}
	if len(fstate.authoredSuspect) > 0 {
		c.logf("read %s: authored doc attribution held: %s", day, formatSuspectCounts(fstate.authoredSuspect))
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, stillRefused, fstate.pickups, ctx.Err()
	}
	if terr := tracker.unresolvedErr(); terr != nil {
		return nil, stillRefused, fstate.pickups, terr
	}
	return recovered, stillRefused, fstate.pickups, nil
}

// unitsReadOnly reads units without mutating recording cursors or DirtyRecordings
// (used by auxiliary warmup and read-only scans such as observeContacts, observeRhythm,
// PeopleCatchUp, and Triage).
func (c *Curator) unitsReadOnly(ctx context.Context, day string) ([]Unit, error) {
	var discard []recordingDirtyResolution
	us, _, err := c.unitsWhereForKindsWithStatsAndResolutions(ctx, day, nil, nil, &discard, nil)
	return us, err
}

// unitsWhereForKindsWithStats reads the day's units for kinds, skipping individual units whose read the
// platform explicitly refused (kbsrc.ErrReadRefused) with a content-free log line and returning the skip count.
// Transient network, timeout, offline, and unexpected errors still fail the read.
func (c *Curator) unitsWhereForKindsWithStats(ctx context.Context, day string, kinds []string, keep func(kind, id string) bool) ([]Unit, int, error) {
	return c.unitsWhereForKindsWithStatsAndResolutions(ctx, day, kinds, keep, nil, nil)
}

type stage1TimeoutItem struct {
	kind         string
	entry        wire.KBEntry
	pickup       bool
	fp           string
	rec          *docObsRecord
	hadDocObsRec bool
	isExtraRec   bool
	unverified   bool
	convMeta     *convsrc.ConversationSnapshot
}

type stage1TimeoutState struct {
	total       int
	consecutive int
	items       []stage1TimeoutItem
}

func (c *Curator) unitsWhereForKindsWithStatsAndResolutions(ctx context.Context, day string, kinds []string, keep func(kind, id string) bool, resolutions *[]recordingDirtyResolution, allowPastEnd func(kind, id string) bool) ([]Unit, int, error) {
	us, refused, _, _, err := c.unitsWhereForKindsWithStatsAndResolutionsAndRefusals(ctx, day, kinds, keep, resolutions, allowPastEnd, false)
	return us, refused, err
}

func (c *Curator) unitsWhereForKindsWithStatsAndResolutionsAndRefusals(ctx context.Context, day string, kinds []string, keep func(kind, id string) bool, resolutions *[]recordingDirtyResolution, allowPastEnd func(kind, id string) bool, deferRelayVerify bool) ([]Unit, int, []dailyRefusedEntry, int, error) {
	start, err := time.ParseInLocation("2006-01-02", day, c.loc())
	if err != nil {
		return nil, 0, nil, 0, err
	}
	if src := c.agentSource(); src != nil {
		src.SetAgents(c.Config().AgentFilter())
		defer src.LogItemReads(day)
	}
	// The next local midnight, not start+24h: a day is 23 or 25 hours long when daylight saving time changes.
	end := start.AddDate(0, 0, 1)
	var entries []wire.KBEntry
	// What the hub took in is listed up to the day's end only: chats and the like are read open-ended (by day), but
	// the documents and meetings it took in after this day belong to the days after it, and listed here they would
	// crowd out the day's own once the per-read cap cuts the newest first.
	rctx := kbsrc.WithObservedUntil(ctx, end)
	entries, callErr := c.kbRecent(rctx, start, time.Time{}, kinds)
	if ctx != nil && ctx.Err() != nil {
		return nil, 0, nil, 0, ctx.Err()
	}
	if errors.Is(callErr, ErrDailyStage1ReadTimeout) || errors.Is(callErr, ErrBackgroundPaused) || errors.Is(callErr, pressure.ErrSuspended) {
		return nil, 0, nil, 0, callErr
	}
	if callErr != nil {
		return nil, 0, nil, 0, fmt.Errorf("kb.recent: %w", callErr)
	}
	if _, ok := stage1ReadBudgetOf(ctx); ok {
		if _, err := c.ensurePeopleNames(ctx, true); err != nil {
			return nil, 0, nil, 0, err
		}
	}
	tracker := stage1TrackerOf(ctx)
	var out []Unit
	refusedSkipped := 0
	var refusedEntries []dailyRefusedEntry
	seenRecs := map[string]bool{}
	fstate := stage1FoldState{}
	pickupsReserved, pickupReads := 0, 0
	var tstate stage1TimeoutState

	for _, e := range entries {
		kind := e.Kind
		byDay := kind == "chats" || srcs.DayKind(kind) // read with Day: listed whenever active since the day began
		movedPastEnd := !byDay && !e.Updated.Before(end)
		if kind == "" || !slices.Contains(unitKinds, kind) ||
			(movedPastEnd && (allowPastEnd == nil || !allowPastEnd(kind, e.ID))) ||
			(keep != nil && !keep(kind, e.ID)) {
			continue
		}
		// A document or meeting the hub listed only because it took it in on or after this day, though it was written
		// before the day began (a pickup): it belongs to the day it was taken in, is not read again while it stays as
		// it was read, and no more than docObsPickupCap are taken of a day that have never been read. What counts
		// against the cap is a pickup that gave a unit, not one the read found empty or refused; reads are bounded all
		// the same (docObsPickupReads), so a hub full of such shells cannot flood the day either.
		pickup := isDocPickup(kind, e, start)
		var fp string
		var rec *docObsRecord
		if pickup {
			if !kbsrc.ObservedAt(e).Before(end) {
				continue // taken in on a later day: that day reads it
			}
			fp = entryFingerprint(e)
			rec = c.docObsOf(kind + "/" + e.ID)
			if rec != nil && rec.fp == fp && rec.day != day {
				fstate.pickupsUnchanged++
				continue
			}
			if rec == nil {
				if fstate.pickups+pickupsReserved >= docObsPickupCap || pickupReads >= docObsPickupReads {
					fstate.pickupsCapped++
					continue
				}
				pickupReads++
			}
		} else if slices.Contains(kbsrc.ObservedKinds, kind) {
			fp = entryFingerprint(e)
		}
		if err := yieldStep(ctx); err != nil {
			return nil, 0, nil, fstate.pickups, err
		}
		if kind == "recordings" {
			if !c.recordingsEnabled() {
				continue
			}
			seenRecs[e.ID] = true
		}
		unitRef := kind + "/" + e.ID
		unitCtx := withStage1UnitScope(ctx, unitRef)
		resLen := 0
		if resolutions != nil {
			resLen = len(*resolutions)
		}
		u, ok, uErr := c.unitWithResolutions(unitCtx, kind, e, day, resolutions)
		if ctx != nil && ctx.Err() != nil {
			return nil, refusedSkipped, refusedEntries, fstate.pickups, ctx.Err()
		}
		if cerr := tracker.commonTimeoutErr(); cerr != nil {
			return nil, refusedSkipped, refusedEntries, fstate.pickups, cerr
		}
		uTimedOut := tracker.hasUnitTimeout(unitRef) || errors.Is(uErr, ErrDailyStage1ReadTimeout)
		if uTimedOut {
			if resolutions != nil && len(*resolutions) > resLen {
				*resolutions = (*resolutions)[:resLen]
			}
			if kind == "chats" && e.Extra == "assistant:unverified" {
				tracker.resolveUnit(unitRef)
				tstate.items = append(tstate.items, stage1TimeoutItem{kind: kind, entry: e, unverified: true})
				continue
			}
			if pickup && rec == nil {
				pickupsReserved++
			}
			tstate.total++
			tstate.consecutive++
			tstate.items = append(tstate.items, stage1TimeoutItem{
				kind:         kind,
				entry:        e,
				pickup:       pickup,
				fp:           fp,
				rec:          rec,
				hadDocObsRec: rec != nil,
			})
			if tstate.consecutive >= stage1MaxConsecutiveTimeouts {
				return nil, refusedSkipped, refusedEntries, fstate.pickups, fmt.Errorf("%w: daily %s stage-1 aborted after %d consecutive unit timeouts (total=%d)",
					ErrDailyStage1ReadTimeout, day, tstate.consecutive, tstate.total)
			}
			continue
		}
		tstate.consecutive = 0
		if uErr != nil {
			if errors.Is(uErr, kbsrc.ErrReadRefused) {
				refusedSkipped++
				refusedEntries = append(refusedEntries, c.captureRefusedEntry(e, false, pickup, fp, rec != nil))
				c.logf("read %s: skipped refused %s/%s (code=%s)", day, kind, e.ID, readRefusedCode(uErr))
				continue
			}
			return nil, refusedSkipped, refusedEntries, fstate.pickups, sanitizeStage1ReadError(day, uErr)
		}
		if folded, keep := fstate.fold(c, day, kind, pickup, fp, rec, u, ok); keep {
			out = append(out, folded)
		}
	}
	if keep == nil || keep("recordings", "") {
		extraRecs, err := c.scanRecordingUnitsWithResolutionsAndRefusals(ctx, day, keep, seenRecs, resolutions, &tstate, &refusedSkipped, &refusedEntries)
		if err != nil {
			return nil, refusedSkipped, refusedEntries, fstate.pickups, err
		}
		out = append(out, extraRecs...)
	}
	if len(tstate.items) > 0 {
		c.logf("daily %s stage S1 retrying %d timed-out unit(s)", day, len(tstate.items))
		stillTimedOut := 0
		unverifiedSkipped := 0
		retryConsecutive := 0
		for _, item := range tstate.items {
			if err := yieldStep(ctx); err != nil {
				return nil, refusedSkipped, refusedEntries, fstate.pickups, err
			}
			unitRef := item.kind + "/" + item.entry.ID
			tracker.beginUnitRetry(unitRef)
			unitCtx := withStage1UnitScope(ctx, unitRef)
			resLen := 0
			if resolutions != nil {
				resLen = len(*resolutions)
			}
			var u Unit
			var ok bool
			var uErr error
			if item.isExtraRec {
				u, ok, uErr = c.recordingUnitWithResolutions(unitCtx, item.entry, day, false, resolutions)
			} else {
				u, ok, uErr = c.unitWithResolutions(unitCtx, item.kind, item.entry, day, resolutions)
			}
			if ctx != nil && ctx.Err() != nil {
				return nil, refusedSkipped, refusedEntries, fstate.pickups, ctx.Err()
			}
			if cerr := tracker.commonTimeoutErr(); cerr != nil {
				return nil, refusedSkipped, refusedEntries, fstate.pickups, cerr
			}
			uTimedOut := tracker.hasUnitRetryTimeout(unitRef) || errors.Is(uErr, ErrDailyStage1ReadTimeout)
			if uTimedOut {
				if resolutions != nil && len(*resolutions) > resLen {
					*resolutions = (*resolutions)[:resLen]
				}
				if item.unverified {
					tracker.resolveUnit(unitRef)
					unverifiedSkipped++
					continue
				}
				stillTimedOut++
				retryConsecutive++
				if retryConsecutive >= stage1MaxConsecutiveTimeouts {
					break
				}
				continue
			}
			if !item.unverified {
				retryConsecutive = 0
			}
			tracker.resolveUnit(unitRef)
			if item.pickup && item.rec == nil && pickupsReserved > 0 {
				pickupsReserved--
			}
			if uErr != nil {
				if errors.Is(uErr, kbsrc.ErrReadRefused) {
					refusedSkipped++
					refusedEntries = append(refusedEntries, c.captureRefusedEntry(item.entry, item.isExtraRec, item.pickup, item.fp, item.rec != nil))
					c.logf("read %s: skipped refused %s/%s (code=%s)", day, item.kind, item.entry.ID, readRefusedCode(uErr))
					continue
				}
				if item.isExtraRec {
					c.logf("read %s: skipped recording %s (code=%s)", day, item.entry.ID, stage1ErrorCode(uErr))
					continue
				}
				return nil, refusedSkipped, refusedEntries, fstate.pickups, sanitizeStage1ReadError(day, uErr)
			}
			if item.isExtraRec {
				if ok {
					out = append(out, u)
				}
			} else if folded, keep := fstate.fold(c, day, item.kind, item.pickup, item.fp, item.rec, u, ok); keep {
				out = append(out, folded)
			}
		}
		if unverifiedSkipped > 0 {
			c.logf("daily %s stage1 read: source=assistant.conversations unverified_skipped=%d", day, unverifiedSkipped)
		}
		if stillTimedOut > 0 {
			return nil, refusedSkipped, refusedEntries, fstate.pickups, fmt.Errorf("%w: daily %s stage-1 read timed out on %d unit(s) after retry (initial_timeouts=%d)",
				ErrDailyStage1ReadTimeout, day, stillTimedOut, tstate.total)
		}
	}
	if fstate.pickupsUnchanged > 0 || fstate.pickupsCapped > 0 || fstate.pickupsMentionsOnly > 0 {
		c.logf("read %s: document pickups skipped: unchanged=%d over_cap=%d mentions_only=%d", day, fstate.pickupsUnchanged, fstate.pickupsCapped, fstate.pickupsMentionsOnly)
	}
	if len(fstate.authoredSuspect) > 0 {
		c.logf("read %s: authored doc attribution held: %s", day, formatSuspectCounts(fstate.authoredSuspect))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	if !deferRelayVerify {
		c.verifyRelays(ctx, out)
		if ctx != nil && ctx.Err() != nil {
			return nil, refusedSkipped, refusedEntries, fstate.pickups, ctx.Err()
		}
		if terr := tracker.unresolvedErr(); terr != nil {
			return nil, refusedSkipped, refusedEntries, fstate.pickups, terr
		}
	}
	return out, refusedSkipped, refusedEntries, fstate.pickups, nil
}

// readRefusedCode returns only a fixed protocol error code (never platform message text, titles,
// or conversation bodies) for content-free read-refusal skip logs.
func readRefusedCode(err error) string {
	var e *ext.Error
	if errors.As(err, &e) {
		switch e.Code {
		case "bad_request", "forbidden", "refused", "conversation_deleted",
			wire.AssistantErrorCodeNotFound, wire.ErrorCodePermissionDenied:
			return e.Code
		}
	}
	return "read_refused"
}

func (c *Curator) unit(ctx context.Context, kind string, e wire.KBEntry, day string) (u Unit, ok bool, err error) {
	return c.unitWithResolutions(ctx, kind, e, day, nil)
}

func (c *Curator) unitWithResolutions(ctx context.Context, kind string, e wire.KBEntry, day string, resolutions *[]recordingDirtyResolution) (u Unit, ok bool, err error) {
	if kind == srcs.KindMemory {
		return Unit{}, false, nil
	}
	if kind == "recordings" {
		return c.recordingUnitWithResolutions(ctx, e, day, true, resolutions)
	}
	defer func() {
		if ok && err == nil {
			c.attribute(ctx, &u) // who each line is by (design 3.2)
			if u.Entity == "meetings" {
				c.enrichRecordingAttribution(ctx, &u, nil)
			}
		}
	}()
	d, err := c.src(ctx).Get(ctx, kind, e.ID)
	if errors.Is(err, kbsrc.ErrNotFound) {
		return Unit{}, false, nil
	}
	if err != nil {
		return Unit{}, false, err
	}
	u = Unit{Ref: kind + "/" + e.ID, Entity: kind, Meta: kbsrc.DecodeMeta(d), Day: day}
	if u.Meta.Name == "" {
		u.Meta.Name = e.Name
	}
	if u.Meta.Relevance == 0 {
		u.Meta.Relevance = e.Relevance
	}
	if u.Meta.Importance == "" {
		u.Meta.Importance = e.Importance
	}
	if u.Meta.Source == "" {
		u.Meta.Source = e.Source
	}
	if kind != "chats" && !srcs.DayKind(kind) {
		hasBody := strings.TrimSpace(d.Summary) != "" || strings.TrimSpace(d.Recent) != "" || metaHasBodyContent(d.Meta)
		// On older Hubs that do not emit body_state, calendar events and meetings are
		// inherently metadata-bearing (title, time, location, attendees) and must not
		// be dropped as empty shells. Explicit non-extractable body_state values from
		// newer Hubs are still honored for all kinds.
		legacyMetadataKind := (kind == "events" || kind == "meetings") && strings.TrimSpace(u.Meta.BodyState) == ""
		if !legacyMetadataKind && u.Meta.IsMetadataOnly(hasBody) {
			stLabel := strings.ToLower(strings.TrimSpace(u.Meta.BodyState))
			if stLabel == "" {
				stLabel = "metadata_only"
			}
			c.logf("read %s: skipped %s/%s (body_state=%s)", day, kind, e.ID, stLabel)
			c.recordBodyStateSkip(u.Ref, stLabel)
			return Unit{}, false, nil
		}
		c.clearBodyStateSkip(u.Ref)
		if u.Meta.IsStale() {
			u.StaleFetchedAt = strings.TrimSpace(u.Meta.BodyFetchedAt)
		}
		// A document, meeting, or event: render its summary/recent plus structured meta.json fields
		// (title, at, where, url, projects, signals, note, content) so single-file KB items with empty
		// d.Summary/d.Recent are never silently dropped.
		authored := kind == "docs" && triage.IsAuthoredDoc(u.Meta.Signals)
		rendered, own, suspect := renderMetaEntity(d, c.loc(), authored)
		if authored && suspect != "" {
			u.docSuspect = suspect
		}
		for i, l := range rendered {
			line := norm.Line{N: i + 1, Body: l}
			if authored && i < len(own) && own[i] {
				line.Speaker = norm.Me
			}
			u.Lines = append(u.Lines, line)
		}
		if slices.Contains(kbsrc.ObservedKinds, kind) {
			u.ObsHash = docContentHash(d, u.Meta)
		}
		return u, len(u.Lines) > 0, nil
	}
	if kind == "chats" && strings.HasPrefix(e.ID, convsrc.Prefix) {
		if u.Meta.Space == "" {
			if sp := conversationSpace(c.Src, e.ID); sp != "" {
				u.Meta.Space = sp
			} else if sp := convsrc.InferSpace(e.ID, u.Meta.Name); sp != "" {
				u.Meta.Space = sp
			}
		}
		if u.Meta.Space != "" && u.Meta.SpaceDomain == "" {
			if dom := conversationSpaceDomain(c.Src, e.ID); dom != "" {
				u.Meta.SpaceDomain = dom
			}
		}
	}
	chat := e.ID
	if srcs.DayKind(kind) {
		chat = kind + "/" + e.ID // the sources' units are told apart by their kind
	}
	r, err := c.src(ctx).Day(ctx, chat, day)
	if errors.Is(err, kbsrc.ErrNotFound) {
		return Unit{}, false, nil
	}
	if err != nil {
		return Unit{}, false, err
	}
	u.Lines = parseChatDayLines(u.Meta, r.Messages)
	if len(u.Lines) == 0 {
		return Unit{}, false, nil
	}
	if u.Meta.Kind == "group" && !slices.ContainsFunc(u.Lines, func(l norm.Line) bool { return l.Speaker == norm.Me }) {
		cfg := c.Config()
		back := cfg.ActivityDays
		if cfg.Tiers && cfg.EngagedDays > back {
			back = cfg.EngagedDays
		}
		u.OwnerLast = c.ownerLast(ctx, e.ID, r.Prev, day, back)
		u.OwnerRecently = u.OwnerLast > 0 && u.OwnerLast <= cfg.ActivityDays
	}
	return u, true, nil
}

// parseChatDayLines normalizes a day's chat messages into lines, dropping recalled messages,
// relabelling agent/AI-sent lines, and applying code-thread heuristics when applicable.
func parseChatDayLines(meta kbsrc.Meta, msgs []wire.KBDayMessage) []norm.Line {
	lines := make([]norm.Line, 0, len(msgs))
	for _, m := range msgs {
		// A sent-as-user message that the user later recalled is no longer evidence of anything.
		if !m.RecalledAt.IsZero() {
			continue
		}
		// A line under the user's name that an agent wrote is not the user's: it is relabelled here, once, so the
		// triage, the checks and the prompts all see it as someone else's.
		l := voice.Relabel(norm.Parse(m.N, m.Text))
		l.AutomatedAuthor = m.AuthorType == wire.KBAuthorTypeBot || m.AuthorType == wire.KBAuthorTypeApp
		// With sent.read, the hub marks archived messages Persona sent in the user's name: keep them as context
		// under Ghost so AI-drafted sends are never taken for the user's own words.
		if m.SentBy != "" && l.Speaker == norm.Me {
			l.Speaker = voice.Ghost
		}
		lines = append(lines, l)
	}
	if isCode(meta) {
		lines = voice.AgentThread(lines)
	}
	return lines
}

// kbChatsSource unwraps non-KB source wrappers (*srcs.Source, *convsrc.Source, *kbsrc.DryRun)
// so read-only KB chat queries hit the underlying KB source directly without triggering
// assistant conversations or hub-API sources (agents, asks, todos, about, memory, ledger).
func kbChatsSource(src kbsrc.Source) kbsrc.Source {
	cur := src
	for i := 0; i < 8 && cur != nil; i++ {
		switch w := cur.(type) {
		case *srcs.Source:
			if w.Source == nil {
				return cur
			}
			cur = w.Source
		case *convsrc.Source:
			if w.Source == nil {
				return cur
			}
			cur = w.Source
		case *kbsrc.DryRun:
			if w.Source == nil {
				return cur
			}
			cur = w.Source
		default:
			return cur
		}
	}
	return cur
}

// agentSource is the source that reads the agent sessions, also under a trial's *kbsrc.DryRun; nil when there is none.
func (c *Curator) agentSource() *srcs.Source {
	cur := c.Src
	for {
		dry, ok := cur.(*kbsrc.DryRun)
		if !ok || dry == nil {
			break
		}
		cur = dry.Source
	}
	src, _ := cur.(*srcs.Source)
	return src
}

// cachedChatMeta memoizes Get("chats", id) metadata across days within one rhythm pass.
type cachedChatMeta struct {
	meta    kbsrc.Meta
	present bool
}

// recentKBChats lists KB "chats" active on or after since via a single RecentForKinds call,
// excluding assistant conversations (convsrc.Prefix) and all non-chat kinds, deduplicated and
// sorted deterministically by chat ID.
func (c *Curator) recentKBChats(ctx context.Context, since time.Time) ([]wire.KBEntry, error) {
	kbSrc := kbChatsSource(c.Src)
	if kbSrc == nil {
		return nil, nil
	}
	var (
		entries []wire.KBEntry
		err     error
	)
	if kr, ok := kbSrc.(interface {
		RecentForKinds(context.Context, time.Time, time.Time, []string) ([]wire.KBEntry, error)
	}); ok {
		storeIOOf(ctx).do(func() { entries, err = kr.RecentForKinds(ctx, since, time.Time{}, []string{"chats"}) })
	} else {
		storeIOOf(ctx).do(func() { entries, err = kbSrc.Recent(ctx, since, time.Time{}) })
	}
	if err != nil {
		return nil, fmt.Errorf("kb.recent: %w", err)
	}
	byID := make(map[string]wire.KBEntry, len(entries))
	for _, e := range entries {
		if e.Kind != "chats" || e.ID == "" || strings.HasPrefix(e.ID, convsrc.Prefix) {
			continue
		}
		if prev, ok := byID[e.ID]; ok {
			// Keep the newest known Updated timestamp (zero means unknown -> check every day).
			if prev.Updated.IsZero() || (!e.Updated.IsZero() && prev.Updated.After(e.Updated)) {
				continue
			}
		}
		byID[e.ID] = e
	}
	out := make([]wire.KBEntry, 0, len(byID))
	for _, e := range byID {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// dmChatUnitsForDay builds attributed Unit values for direct-message ("dm") chats on day from
// pre-fetched chat candidates, caching Get("chats", id) metadata in metaCache across days.
// Non-DM chats (groups, channels, mail, assistant) are skipped immediately after the single
// metadata lookup with zero Day, ownerLast, attribute, or verifyRelays RPCs.
func (c *Curator) dmChatUnitsForDay(ctx context.Context, day string, candidates []wire.KBEntry, metaCache map[string]cachedChatMeta) ([]Unit, error) {
	kbSrc := kbChatsSource(c.Src)
	if kbSrc == nil || len(candidates) == 0 {
		return nil, nil
	}
	dayStart, err := time.ParseInLocation("2006-01-02", day, c.loc())
	if err != nil {
		return nil, err
	}
	var out []Unit
	for _, e := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// byDay (curator.go:795): a chat's Updated timestamp tracks its newest message,
		// so any chat whose Updated strictly precedes dayStart has no messages on day.
		if !e.Updated.IsZero() && e.Updated.Before(dayStart) {
			continue
		}
		cm, ok := metaCache[e.ID]
		if !ok {
			var (
				d    wire.KBDetail
				gerr error
			)
			storeIOOf(ctx).do(func() { d, gerr = kbSrc.Get(ctx, "chats", e.ID) })
			if gerr != nil {
				if cerr := ctx.Err(); cerr != nil {
					return nil, cerr
				}
				if errors.Is(gerr, context.Canceled) {
					return nil, gerr
				}
				if errors.Is(gerr, kbsrc.ErrNotFound) {
					metaCache[e.ID] = cachedChatMeta{present: false}
					continue
				}
				if errors.Is(gerr, kbsrc.ErrReadRefused) {
					c.logf("read %s: skipped refused chats/%s (code=%s)", day, e.ID, readRefusedCode(gerr))
					metaCache[e.ID] = cachedChatMeta{present: false}
					continue
				}
				return nil, gerr
			}
			meta := kbsrc.DecodeMeta(d)
			if meta.Name == "" {
				meta.Name = e.Name
			}
			if meta.Relevance == 0 {
				meta.Relevance = e.Relevance
			}
			if meta.Importance == "" {
				meta.Importance = e.Importance
			}
			if meta.Source == "" {
				meta.Source = e.Source
			}
			cm = cachedChatMeta{meta: meta, present: true}
			metaCache[e.ID] = cm
		}
		if !cm.present || cm.meta.Kind != "dm" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var (
			r    wire.KBDayResult
			derr error
		)
		storeIOOf(ctx).do(func() { r, derr = kbSrc.Day(ctx, e.ID, day) })
		if derr != nil {
			if cerr := ctx.Err(); cerr != nil {
				return nil, cerr
			}
			if errors.Is(derr, context.Canceled) {
				return nil, derr
			}
			if errors.Is(derr, kbsrc.ErrNotFound) {
				continue
			}
			if errors.Is(derr, kbsrc.ErrReadRefused) {
				c.logf("read %s: skipped refused chats/%s (code=%s)", day, e.ID, readRefusedCode(derr))
				continue
			}
			return nil, derr
		}
		lines := parseChatDayLines(cm.meta, r.Messages)
		if len(lines) == 0 {
			continue
		}
		u := Unit{
			Ref:    "chats/" + e.ID,
			Entity: "chats",
			Meta:   cm.meta,
			Day:    day,
			Lines:  lines,
		}
		c.attribute(ctx, &u)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, nil
}

// ownerLast walks back through the chat's earlier days within back days and says how many days before day the owner
// last wrote in it (0: not within them). Only days with messages are read.
func (c *Curator) ownerLast(ctx context.Context, chat, prev, day string, back int) int {
	limit := addDays(day, -back)
	for i := 0; prev != "" && prev >= limit && i < back; i++ {
		if ctx != nil && ctx.Err() != nil {
			return 0
		}
		r, err := c.src(ctx).Day(ctx, chat, prev)
		if err != nil {
			return 0
		}
		for _, m := range r.Messages {
			if voice.Relabel(norm.Parse(m.N, m.Text)).Speaker == norm.Me {
				return daysBetween(prev, day)
			}
		}
		prev = r.Prev
	}
	return 0
}

func daysBetween(a, b string) int {
	ta, err1 := time.Parse("2006-01-02", a)
	tb, err2 := time.Parse("2006-01-02", b)
	if err1 != nil || err2 != nil {
		return 0
	}
	return int(tb.Sub(ta).Hours()/24 + 0.5)
}

func (c *Curator) builder(today string, owner []string) *graph.Builder {
	cfg := c.Config()
	reg, problems := graph.NewRegistry(cfg.CustomTypes, cfg.CustomPredicates)
	for _, p := range problems {
		c.logf("graph registry: %s", p)
	}
	// The open relation types (5.4): the packs the first-run answer starts (both when unanswered), plus what the
	// user's table learned. The table starts with the packs' types.
	use := ""
	if ob := c.St.S.Onboarding; ob != nil {
		use = ob.Use
	}
	reg = reg.WithPacks(graph.Packs(use), c.St.S.Types[entry.World])
	if len(c.St.S.Types[entry.World]) == 0 {
		c.St.S.Types[entry.World] = reg.Seeds()
	}
	b := &graph.Builder{G: c.St.MutateGraph(), Reg: reg, Owner: owner, Today: today}
	b.EnsureMe()
	return b
}

func hash(parts ...string) string {
	h := sha1.Sum([]byte(strings.Join(parts, "\x1f")))
	return hex.EncodeToString(h[:])
}

func addDays(day string, n int) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return t.AddDate(0, 0, n).Format("2006-01-02")
}

// ISOWeek is "2006-W01" for a day.
func ISOWeek(day string) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return ""
	}
	y, w := t.ISOWeek()
	return fmt.Sprintf("%d-W%02d", y, w)
}

// WeekDays are the seven days (Monday first) of an ISO week "2006-W01".
func WeekDays(week string) ([]string, error) {
	var y, w int
	if _, err := fmt.Sscanf(week, "%d-W%d", &y, &w); err != nil {
		return nil, fmt.Errorf("week %q: %w", week, err)
	}
	t := time.Date(y, 1, 4, 0, 0, 0, 0, time.UTC) // 4 January is always in week 1
	t = t.AddDate(0, 0, -int((t.Weekday()+6)%7)+(w-1)*7)
	out := make([]string, 7)
	for i := range out {
		out[i] = t.AddDate(0, 0, i).Format("2006-01-02")
	}
	return out, nil
}

func (c *Curator) today() string { return c.now().In(c.Loc).Format("2006-01-02") }

// isCode says whether a chat is a code review or issue thread.
func isCode(m kbsrc.Meta) bool {
	return m.Source == "github" || strings.HasPrefix(m.ID, "github-") || strings.HasPrefix(m.ID, "gh-")
}

// collectBegin and collectEnd bracket a daily pass's reading for the sources' ledger (the caller holds the lock).
func (c *Curator) collectBegin(day string) {
	if c.Collect != nil {
		c.Collect.Begin(c.St.S, day)
	}
}

func (c *Curator) collectEnd(day string, units int) {
	if c.Collect != nil {
		c.Collect.End(c.St.S, day, units)
	}
}

func (c *Curator) loc() *time.Location {
	if c.Loc != nil {
		return c.Loc
	}
	return time.UTC
}

func (c *Curator) recordingsEnabled() bool {
	return c.St == nil || c.St.S == nil || entry.On(c.St.S.Switches, entry.K11Recordings)
}

func (c *Curator) recordingCursor(id string) string {
	if c.St == nil || c.St.S == nil || c.St.S.Cursors == nil {
		return ""
	}
	return c.St.S.Cursors[RecordingCursorKey(id)]
}

func (c *Curator) isRecordingDirty(id string) bool {
	if c.St == nil || c.St.S == nil || c.St.S.DirtyRecordings == nil {
		return false
	}
	return strings.TrimSpace(c.St.S.DirtyRecordings[id]) != ""
}

// scanRecordingUnits scans kb.list("recordings") merged with State.DirtyRecordings and compares each recording's
// version signature against State.Cursors["S11/<id>"]. Any valid recording with a missing cursor, changed revision
// signature, or DirtyRecordings flag is admitted under its original StartedAt date (falling back to day), regardless
// of whether StartedAt falls on day (covering rewritten historical minutes without waiting for Hub changes).
func (c *Curator) scanRecordingUnits(ctx context.Context, day string, keep func(kind, id string) bool, seenRecs map[string]bool) ([]Unit, error) {
	return c.scanRecordingUnitsWithResolutions(ctx, day, keep, seenRecs, nil, nil)
}

func (c *Curator) scanRecordingUnitsWithResolutions(ctx context.Context, day string, keep func(kind, id string) bool, seenRecs map[string]bool, resolutions *[]recordingDirtyResolution, tstate *stage1TimeoutState) ([]Unit, error) {
	return c.scanRecordingUnitsWithResolutionsAndRefusals(ctx, day, keep, seenRecs, resolutions, tstate, nil, nil)
}

func (c *Curator) scanRecordingUnitsWithResolutionsAndRefusals(ctx context.Context, day string, keep func(kind, id string) bool, seenRecs map[string]bool, resolutions *[]recordingDirtyResolution, tstate *stage1TimeoutState, refusedSkipped *int, refusedEntries *[]dailyRefusedEntry) ([]Unit, error) {
	if !c.recordingsEnabled() {
		return nil, nil
	}
	candidates := map[string]wire.KBEntry{}
	listed, err := c.src(ctx).List(ctx, "recordings")
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, ErrDailyStage1ReadTimeout) {
		return nil, err
	}
	if err != nil {
		c.logf("kb.list recordings: %v", err)
	} else {
		for _, e := range listed {
			if e.ID == "" {
				continue
			}
			e.Kind = "recordings"
			candidates[e.ID] = e
		}
	}
	if c.St != nil && c.St.S != nil {
		for id := range c.St.S.DirtyRecordings {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if _, ok := candidates[id]; !ok {
				candidates[id] = wire.KBEntry{Kind: "recordings", ID: id}
			}
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(candidates))
	for id := range candidates {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	tracker := stage1TrackerOf(ctx)
	var out []Unit
	for _, id := range ids {
		if seenRecs[id] {
			continue
		}
		if keep != nil && !keep("recordings", id) {
			continue
		}
		if !c.isRecordingDirty(id) && recordingSkipCursorUnchanged(c.recordingCursor(id), candidates[id].Updated) {
			continue
		}
		// Each recording left is a read from the hub: give way between them.
		if err := yieldStep(ctx); err != nil {
			return nil, err
		}
		unitRef := "recordings/" + id
		unitCtx := withStage1UnitScope(ctx, unitRef)
		resLen := 0
		if resolutions != nil {
			resLen = len(*resolutions)
		}
		u, ok, uErr := c.recordingUnitWithResolutions(unitCtx, candidates[id], day, false, resolutions)
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if cerr := tracker.commonTimeoutErr(); cerr != nil {
			return nil, cerr
		}
		uTimedOut := tracker.hasUnitTimeout(unitRef) || errors.Is(uErr, ErrDailyStage1ReadTimeout)
		if uTimedOut {
			if resolutions != nil && len(*resolutions) > resLen {
				*resolutions = (*resolutions)[:resLen]
			}
			if tstate == nil {
				if uErr != nil {
					return nil, uErr
				}
				return nil, tracker.unresolvedErr()
			}
			tstate.total++
			tstate.consecutive++
			tstate.items = append(tstate.items, stage1TimeoutItem{
				kind:       "recordings",
				entry:      candidates[id],
				isExtraRec: true,
			})
			if tstate.consecutive >= stage1MaxConsecutiveTimeouts {
				return nil, fmt.Errorf("%w: daily %s stage-1 aborted after %d consecutive unit timeouts (total=%d)",
					ErrDailyStage1ReadTimeout, day, tstate.consecutive, tstate.total)
			}
			continue
		}
		if tstate != nil {
			tstate.consecutive = 0
		}
		if uErr != nil {
			if errors.Is(uErr, kbsrc.ErrReadRefused) {
				if refusedSkipped != nil {
					*refusedSkipped++
				}
				if refusedEntries != nil {
					*refusedEntries = append(*refusedEntries, c.captureRefusedEntry(candidates[id], true, false, "", false))
				}
				c.logf("read %s: skipped refused recordings/%s (code=%s)", day, id, readRefusedCode(uErr))
				continue
			}
			c.logf("read %s: skipped recording %s (code=%s)", day, id, stage1ErrorCode(uErr))
			continue
		}
		if ok {
			out = append(out, u)
		}
	}
	return out, nil
}

func (c *Curator) recordingUnit(ctx context.Context, e wire.KBEntry, fallbackDay string, forceInclude bool) (Unit, bool, error) {
	return c.recordingUnitWithResolutions(ctx, e, fallbackDay, forceInclude, nil)
}

func (c *Curator) recordingUnitWithResolutions(ctx context.Context, e wire.KBEntry, fallbackDay string, forceInclude bool, resolutions *[]recordingDirtyResolution) (Unit, bool, error) {
	recID := strings.TrimSpace(e.ID)
	addRes := func(reason, cursor string) {
		if resolutions == nil || recID == "" {
			return
		}
		if !c.isRecordingDirty(recID) && cursor == "" {
			return
		}
		*resolutions = append(*resolutions, recordingDirtyResolution{
			id:         recID,
			reason:     reason,
			cursor:     cursor,
			clearDirty: true,
		})
	}
	if hasPrivateTag(e.Tags) {
		addRes("private", "")
		return Unit{}, false, nil
	}
	d, err := c.src(ctx).Get(ctx, "recordings", e.ID)
	if errors.Is(err, kbsrc.ErrNotFound) {
		addRes("not_found", formatRecordingNonContentCursor("not_found", e.Updated))
		return Unit{}, false, nil
	}
	if err != nil {
		// Transient/RPC/refusal error: preserve DirtyRecordings for the next pass.
		return Unit{}, false, err
	}
	if isPrivateMeta(d.Meta) {
		skipCur := formatRecordingNonContentCursor("private", e.Updated)
		addRes("private", skipCur)
		return Unit{}, false, nil
	}
	meta := kbsrc.DecodeMeta(d)
	currRev, minVer := RecordingVersionSig(d)
	prevRev := c.recordingCursor(e.ID)
	dirty := c.isRecordingDirty(e.ID)
	if !forceInclude && !dirty && prevRev != "" && currRev != "" && prevRev == currRev {
		return Unit{}, false, nil
	}
	rendered, attendees, recTitle, minStart := extractRecordingContent(d, c.loc())
	if meta.IsMetadataOnly(len(rendered) > 0) {
		stLabel := strings.ToLower(strings.TrimSpace(meta.BodyState))
		if stLabel == "" {
			stLabel = "metadata_only"
		}
		if meta.IsTerminalSkippedBodyState() {
			termCursor := formatRecordingBodyStateCursor(stLabel, meta.BodyBytes, e.Updated)
			if !forceInclude && !dirty && prevRev == termCursor {
				return Unit{}, false, nil
			}
			c.logf("read %s: skipped recordings/%s (body_state=%s)", fallbackDay, e.ID, stLabel)
			c.recordBodyStateSkip("recordings/"+e.ID, stLabel)
			if resolutions != nil {
				addRes("body_state", termCursor)
			} else if c.St != nil && c.St.S != nil {
				CommitRecordingCursor(c.St.S, e.ID, termCursor)
			}
			return Unit{}, false, nil
		}
		c.logf("read %s: skipped recordings/%s (body_state=%s)", fallbackDay, e.ID, stLabel)
		c.recordBodyStateSkip("recordings/"+e.ID, stLabel)
		// Only legacy recordings without an explicit body_state may resolve as empty once their
		// version is confirmed unchanged; any non-empty non-terminal body_state (pending_sync,
		// no_minutes without transcript, or unknown future waiting states) fails closed by
		// preserving DirtyRecordings and cursors for retry.
		if strings.TrimSpace(meta.BodyState) == "" {
			if (prevRev != "" && currRev != "" && prevRev == currRev) || recordingSkipCursorUnchanged(prevRev, e.Updated) {
				emptyCur := formatRecordingNonContentCursor("empty", e.Updated)
				addRes("empty", emptyCur)
			}
		}
		return Unit{}, false, nil
	}
	if len(rendered) == 0 {
		emptyCur := formatRecordingNonContentCursor("empty", e.Updated)
		addRes("empty", emptyCur)
		return Unit{}, false, nil
	}
	c.clearBodyStateSkip("recordings/" + e.ID)
	// A metadata-only change can dirty a recording whose content signature did not move. The body
	// is known to be present here and the previous cursor is that same content signature, so no
	// extraction or upgrade pass is needed. Returning no Unit also keeps prior entries out of the
	// recording-upgrade retirement path. Skip/body-state cursors and empty signatures fail open.
	if resolutions != nil && dirty && recordingContentSigUnchanged(prevRev, currRev) {
		addRes("unchanged", "")
		return Unit{}, false, nil
	}
	if currRev == "" {
		currRev = "content:" + hash(strings.Join(rendered, "\n"))[:12]
		if !forceInclude && !dirty && prevRev != "" && prevRev == currRev {
			return Unit{}, false, nil
		}
	}
	if meta.Name == "" {
		meta.Name = recTitle
	}
	if meta.Name == "" {
		meta.Name = e.Name
	}
	if meta.Relevance == 0 {
		meta.Relevance = e.Relevance
	}
	if meta.Importance == "" {
		meta.Importance = e.Importance
	}
	if meta.Source == "" {
		meta.Source = e.Source
	}
	meta.SourceRev = currRev
	if minVer > 0 {
		meta.MinutesVersion = minVer
	}
	if len(attendees) > 0 {
		meta.Attendees = attendees
		meta.People = c.resolveAttendeePeople(ctx, attendees, meta.People)
	}
	recDay := recordingDay(meta, minStart, e, fallbackDay, c.loc())
	u := Unit{
		Ref:          "recordings/" + e.ID,
		Entity:       "recordings",
		Meta:         meta,
		Day:          recDay,
		PrevRev:      prevRev,
		CurrRev:      currRev,
		EntryUpdated: e.Updated,
	}
	if meta.IsStale() {
		u.StaleFetchedAt = strings.TrimSpace(meta.BodyFetchedAt)
	}
	for i, l := range rendered {
		u.Lines = append(u.Lines, norm.Line{N: i + 1, Body: l})
	}
	c.attribute(ctx, &u)
	c.enrichRecordingAttribution(ctx, &u, d.Minutes)
	return u, true, nil
}

// RecordingVersionSig parses a recording's meta.json, minutes.json fallback and recap.json version markers into the
// canonical version signature "revision|minutes_version|writer_sum|updated[|recap=...]" plus its integer
// minutes_version. The legacy four fields are returned unchanged when the recap has no version marker, so recordings
// without recap metadata keep their existing cursor signature.
func RecordingVersionSig(d wire.KBDetail) (sig string, minutesVersion int) {
	var m struct {
		Revision       int64           `json:"revision"`
		MinutesVersion int             `json:"minutes_version"`
		WriterSum      string          `json:"writer_sum"`
		Writer         json.RawMessage `json:"writer"`
		Updated        string          `json:"updated"`
	}
	_ = json.Unmarshal(d.Meta, &m)

	rev := m.Revision
	minutesVersion = m.MinutesVersion
	writerSum := strings.TrimSpace(m.WriterSum)
	if writerSum == "" && len(m.Writer) > 0 {
		var w struct {
			Sum    string `json:"sum"`
			Hash   string `json:"hash"`
			SHA256 string `json:"sha256"`
		}
		if json.Unmarshal(m.Writer, &w) == nil {
			for _, v := range []string{w.Sum, w.Hash, w.SHA256} {
				if v = strings.TrimSpace(v); v != "" {
					writerSum = v
					break
				}
			}
		}
	}
	if len(d.Minutes) > 0 {
		var minMeta struct {
			Version        int   `json:"version"`
			MinutesVersion int   `json:"minutes_version"`
			Revision       int64 `json:"revision"`
		}
		if json.Unmarshal(d.Minutes, &minMeta) == nil {
			if minutesVersion == 0 {
				if minMeta.MinutesVersion > 0 {
					minutesVersion = minMeta.MinutesVersion
				} else if minMeta.Version > 0 {
					minutesVersion = minMeta.Version
				}
			}
			if rev == 0 && minMeta.Revision > 0 {
				rev = minMeta.Revision
			}
		}
	}
	updated := strings.TrimSpace(m.Updated)
	if updated != "" {
		if t, err := time.Parse(time.RFC3339Nano, updated); err == nil && !t.IsZero() {
			updated = t.UTC().Format(time.RFC3339)
		}
	}
	// recap.json is rewritten independently of meta.json and can become final without advancing meta.updated. Keep
	// its write counter, source revision, generation time and final state in the cursor signature.
	var recap struct {
		Version     int64  `json:"version"`
		Revision    int64  `json:"revision"`
		GeneratedAt string `json:"generated_at"`
		Final       *bool  `json:"final"`
		FinalReason string `json:"final_reason"`
	}
	var recapVersion, recapRevision int64
	var recapFinal bool
	recapGeneratedAt, recapFinalReason := "", ""
	hasRecapVersion := false
	if len(d.Recap) > 0 && json.Unmarshal(d.Recap, &recap) == nil {
		recapVersion = recap.Version
		recapRevision = recap.Revision
		recapGeneratedAt = canonicalRecapTime(recap.GeneratedAt)
		recapFinalReason = strings.TrimSpace(recap.FinalReason)
		if recap.Final != nil {
			recapFinal = *recap.Final
		}
		hasRecapVersion = recapVersion != 0 || recapRevision != 0 || recapGeneratedAt != "" ||
			recap.Final != nil || recapFinalReason != ""
	}
	if rev == 0 && minutesVersion == 0 && writerSum == "" && updated == "" && !hasRecapVersion {
		return "", minutesVersion
	}
	base := fmt.Sprintf("%d|%d|%s|%s", rev, minutesVersion, writerSum, updated)
	if !hasRecapVersion {
		return base, minutesVersion
	}
	return base + fmt.Sprintf("|recap=%d,%d,%t,%q,%q",
		recapVersion, recapRevision, recapFinal, recapGeneratedAt, recapFinalReason), minutesVersion
}

// canonicalRecapTime normalizes an RFC3339 timestamp for signature comparisons; an unrecognized value is trimmed and
// used as-is so a changed upstream field still changes the signature instead of disappearing.
func canonicalRecapTime(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil && !t.IsZero() {
		return t.UTC().Format(time.RFC3339Nano)
	}
	return s
}

type recordingMinutesDoc struct {
	Title     string            `json:"title"`
	When      string            `json:"when"`
	Where     string            `json:"where"`
	Start     string            `json:"start"`
	End       string            `json:"end"`
	Summary   string            `json:"summary"`
	Attendees []json.RawMessage `json:"attendees"`
	Points    []struct {
		Text  string `json:"text"`
		Topic string `json:"topic"`
		Who   string `json:"who"`
	} `json:"points"`
	Decisions []json.RawMessage `json:"decisions"`
	Actions   []struct {
		Who     string `json:"who"`
		Owner   string `json:"owner"`
		What    string `json:"what"`
		Text    string `json:"text"`
		By      string `json:"by"`
		DueDate string `json:"due_date"`
		Due     string `json:"due"`
	} `json:"actions"`
	Open     []json.RawMessage `json:"open"`
	Markdown string            `json:"markdown"`
}

type recordingRecapDoc struct {
	Day      string            `json:"day"`
	Title    string            `json:"title"`
	Summary  string            `json:"summary"`
	Timeline []json.RawMessage `json:"timeline"`
	Actions  []json.RawMessage `json:"actions"`
	Entries  []json.RawMessage `json:"entries"`
	Todos    []json.RawMessage `json:"todos"`
	Markdown string            `json:"markdown"`
}

const minimalRecordingSummaryLines = 2

// extractRecordingContent extracts recording lines with strict priority:
//  1. d.Minutes (minutes.json structured fields or markdown)
//  2. d.Recap (recap.json summary + timeline + actions + legacy entries/todos, or markdown)
//  3. d.Summary (summary.md)
//  4. d.Recent (transcript.md, fallback when 1–3 are empty, or supplemental excerpt when
//     a day recap or all-day summary renders only a minimal <=2-line stub)
func extractRecordingContent(d wire.KBDetail, loc *time.Location) (lines []string, attendees []string, title string, startedAt time.Time) {
	meta := kbsrc.DecodeMeta(d)
	isAllDay := speaker.IsAllDayRecording(speaker.Unit{
		Entity: "recordings",
		Source: meta.Source,
		Kind:   meta.Kind,
		Tags:   meta.Tags,
	})

	// 1. Minutes (always parse metadata like attendees/title/start first).
	if len(d.Minutes) > 0 {
		var rawStr string
		if json.Unmarshal(d.Minutes, &rawStr) == nil {
			if ls := splitNonEmpty(rawStr); len(ls) > 0 {
				return clipRenderedLines(ls, maxRecordingTextRunes), nil, "", time.Time{}
			}
		} else {
			var doc recordingMinutesDoc
			if json.Unmarshal(d.Minutes, &doc) == nil {
				title = strings.TrimSpace(doc.Title)
				attendees = decodeStringOrNameList(doc.Attendees)
				startedAt = parseFlexTime(doc.Start, doc.When, loc)
				if ls := renderMinutesLines(doc, attendees); len(ls) > 0 {
					return clipRenderedLines(ls, maxRecordingTextRunes), attendees, title, startedAt
				}
			}
		}
	}

	// 2. Recap (only when Minutes produced no content).
	if len(d.Recap) > 0 {
		var rawStr string
		if json.Unmarshal(d.Recap, &rawStr) == nil {
			if ls := splitNonEmpty(rawStr); len(ls) > 0 {
				if len(ls) <= minimalRecordingSummaryLines {
					if recent := splitNonEmpty(d.Recent); len(recent) > 0 {
						ls = append(ls, recent...)
					}
				}
				return clipRenderedLines(ls, maxRecordingTextRunes), attendees, title, startedAt
			}
		} else {
			var rec recordingRecapDoc
			if json.Unmarshal(d.Recap, &rec) == nil {
				if title == "" {
					title = strings.TrimSpace(rec.Title)
				}
				if startedAt.IsZero() && strings.TrimSpace(rec.Day) != "" {
					startedAt = parseFlexTime(rec.Day, "", loc)
				}
				if ls, hasStructured := renderRecapContent(rec); len(ls) > 0 {
					if len(ls) <= minimalRecordingSummaryLines && (!hasStructured || isAllDay) {
						if recent := splitNonEmpty(d.Recent); len(recent) > 0 {
							ls = append(ls, recent...)
						}
					}
					return clipRenderedLines(ls, maxRecordingTextRunes), attendees, title, startedAt
				}
			}
		}
	}

	// 3. Summary (only when Minutes and Recap are empty).
	if ls := splitNonEmpty(d.Summary); len(ls) > 0 {
		if len(ls) <= minimalRecordingSummaryLines && isAllDay {
			if recent := splitNonEmpty(d.Recent); len(recent) > 0 {
				ls = append(ls, recent...)
			}
		}
		return clipRenderedLines(ls, maxRecordingTextRunes), attendees, title, startedAt
	}

	// 4. Recent transcript.md (strict fallback ONLY when Minutes, Recap, and Summary are all empty).
	if ls := splitNonEmpty(d.Recent); len(ls) > 0 {
		return clipRenderedLines(ls, maxRecordingTextRunes), attendees, title, startedAt
	}

	return nil, attendees, title, startedAt
}

func renderMinutesLines(doc recordingMinutesDoc, attendees []string) []string {
	var body []string
	for _, s := range splitNonEmpty(doc.Summary) {
		body = append(body, "摘要："+s)
	}
	for _, p := range doc.Points {
		text := strings.TrimSpace(p.Text)
		if text == "" {
			text = strings.TrimSpace(p.Topic)
		} else if topic := strings.TrimSpace(p.Topic); topic != "" && !strings.Contains(text, topic) {
			text = topic + "：" + text
		}
		if text == "" {
			continue
		}
		body = append(body, appendWhoSuffix("要点："+text, p.Who))
	}
	for _, raw := range doc.Decisions {
		if text, who := decodeTextWho(raw); text != "" {
			body = append(body, appendWhoSuffix("决议："+text, who))
		}
	}
	for _, a := range doc.Actions {
		what := strings.TrimSpace(a.What)
		if what == "" {
			what = strings.TrimSpace(a.Text)
		}
		if what == "" {
			continue
		}
		who := strings.TrimSpace(a.Who)
		if who == "" {
			who = strings.TrimSpace(a.Owner)
		}
		due := firstNonEmptyStr(a.DueDate, a.By, a.Due)
		line := "行动项：" + what
		if due != "" {
			line += " [截止：" + due + "]"
		}
		body = append(body, appendWhoSuffix(line, who))
	}
	for _, raw := range doc.Open {
		if text, who := decodeTextWho(raw); text != "" {
			body = append(body, appendWhoSuffix("待定："+text, who))
		}
	}

	var header []string
	if t := strings.TrimSpace(doc.Title); t != "" {
		header = append(header, "标题："+t)
	}
	if w := firstNonEmptyStr(doc.When, doc.Start); w != "" {
		header = append(header, "时间："+w)
	}
	if w := strings.TrimSpace(doc.Where); w != "" {
		header = append(header, "地点："+w)
	}
	if len(attendees) > 0 {
		header = append(header, "参会人："+strings.Join(attendees, ", "))
	}

	if len(body) > 0 {
		return append(header, body...)
	}
	mdLines := splitNonEmpty(doc.Markdown)
	if len(mdLines) == 0 {
		return nil
	}
	var out []string
	if len(attendees) > 0 && !containsAttendeeLine(mdLines) {
		out = append(out, "参会人："+strings.Join(attendees, ", "))
	}
	return append(out, mdLines...)
}

func renderRecapLines(rec recordingRecapDoc) []string {
	ls, _ := renderRecapContent(rec)
	return ls
}

func renderRecapContent(rec recordingRecapDoc) (lines []string, hasStructured bool) {
	var body []string
	for _, s := range splitNonEmpty(rec.Summary) {
		body = append(body, "摘要："+s)
	}
	for _, raw := range rec.Timeline {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if s = strings.TrimSpace(s); s != "" {
				body = append(body, "记录："+s)
				hasStructured = true
			}
			continue
		}
		var ev struct {
			From    string          `json:"from"`
			To      string          `json:"to"`
			Kind    string          `json:"kind"`
			Title   string          `json:"title"`
			Points  json.RawMessage `json:"points"`
			Meeting json.RawMessage `json:"meeting"`
		}
		if json.Unmarshal(raw, &ev) != nil {
			continue
		}
		from := strings.TrimSpace(ev.From)
		to := strings.TrimSpace(ev.To)
		when := ""
		if from != "" && to != "" && from != to {
			when = from + "-" + to
		} else {
			when = firstNonEmptyStr(from, to)
		}
		head := strings.TrimSpace(ev.Title)
		pts := decodeRecapPoints(ev.Points)
		if head == "" && len(pts) == 0 {
			head = strings.TrimSpace(ev.Kind)
		}
		if head != "" {
			prefix := "记录："
			if when != "" {
				prefix += "[" + when + "] "
			}
			body = append(body, prefix+head)
			hasStructured = true
		}
		for i, p := range pts {
			prefix := "要点："
			if head == "" && i == 0 && when != "" {
				prefix += "[" + when + "] "
			}
			body = append(body, appendWhoSuffix(prefix+p.text, p.who))
			hasStructured = true
		}
	}
	for _, raw := range rec.Actions {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if s = strings.TrimSpace(s); s != "" {
				body = append(body, "行动项："+s)
				hasStructured = true
			}
			continue
		}
		var act struct {
			At      string `json:"at"`
			ID      string `json:"id"`
			What    string `json:"what"`
			Text    string `json:"text"`
			Title   string `json:"title"`
			Who     string `json:"who"`
			Owner   string `json:"owner"`
			By      string `json:"by"`
			DueDate string `json:"due_date"`
			Due     string `json:"due"`
		}
		if json.Unmarshal(raw, &act) == nil {
			what := firstNonEmptyStr(act.What, act.Text, act.Title)
			if what == "" {
				continue
			}
			line := "行动项："
			if at := strings.TrimSpace(act.At); at != "" {
				line += "[" + at + "] "
			}
			line += what
			if due := firstNonEmptyStr(act.DueDate, act.Due, act.By); due != "" {
				line += " [截止：" + due + "]"
			}
			body = append(body, appendWhoSuffix(line, firstNonEmptyStr(act.Who, act.Owner)))
			hasStructured = true
		}
	}
	for _, raw := range rec.Entries {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if s = strings.TrimSpace(s); s != "" {
				body = append(body, "记录："+s)
				hasStructured = true
			}
			continue
		}
		var item struct {
			Time    string `json:"time"`
			At      string `json:"at"`
			Start   string `json:"start"`
			Title   string `json:"title"`
			Topic   string `json:"topic"`
			Text    string `json:"text"`
			Summary string `json:"summary"`
			Body    string `json:"body"`
			Who     string `json:"who"`
			Speaker string `json:"speaker"`
		}
		if json.Unmarshal(raw, &item) == nil {
			when := firstNonEmptyStr(item.Time, item.At, item.Start)
			head := firstNonEmptyStr(item.Title, item.Topic)
			content := firstNonEmptyStr(item.Text, item.Summary, item.Body)
			if head != "" && content != "" && !strings.Contains(content, head) {
				content = head + "：" + content
			} else if content == "" {
				content = head
			}
			if content == "" {
				continue
			}
			prefix := "记录："
			if when != "" {
				prefix += "[" + when + "] "
			}
			body = append(body, appendWhoSuffix(prefix+content, firstNonEmptyStr(item.Who, item.Speaker)))
			hasStructured = true
		}
	}
	for _, raw := range rec.Todos {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if s = strings.TrimSpace(s); s != "" {
				body = append(body, "待办："+s)
				hasStructured = true
			}
			continue
		}
		var todo struct {
			What    string `json:"what"`
			Text    string `json:"text"`
			Title   string `json:"title"`
			Who     string `json:"who"`
			Owner   string `json:"owner"`
			DueDate string `json:"due_date"`
			Due     string `json:"due"`
			By      string `json:"by"`
		}
		if json.Unmarshal(raw, &todo) == nil {
			what := firstNonEmptyStr(todo.What, todo.Text, todo.Title)
			if what == "" {
				continue
			}
			line := "待办：" + what
			if due := firstNonEmptyStr(todo.DueDate, todo.Due, todo.By); due != "" {
				line += " [截止：" + due + "]"
			}
			body = append(body, appendWhoSuffix(line, firstNonEmptyStr(todo.Who, todo.Owner)))
			hasStructured = true
		}
	}
	var out []string
	if len(body) > 0 {
		if t := strings.TrimSpace(rec.Title); t != "" {
			out = append(out, "标题："+t)
		}
		out = append(out, body...)
	}
	if len(out) <= minimalRecordingSummaryLines {
		if mdLines := splitNonEmpty(rec.Markdown); len(mdLines) > len(out) {
			return mdLines, hasStructured
		}
	}
	if len(out) > 0 {
		return out, hasStructured
	}
	return splitNonEmpty(rec.Markdown), false
}

type recapPointLine struct {
	text string
	who  string
}

// decodeRecapPoints decodes timeline[].points tolerating array (string or object elements),
// single string (split on non-empty lines), single object, or null/malformed shapes so a
// non-array points field never causes the enclosing timeline event to be dropped.
func decodeRecapPoints(raw json.RawMessage) []recapPointLine {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		var pts []recapPointLine
		for _, item := range list {
			if text, who := decodeTextWho(item); text != "" {
				pts = append(pts, recapPointLine{text: text, who: who})
			}
		}
		return pts
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		var pts []recapPointLine
		for _, line := range splitNonEmpty(s) {
			pts = append(pts, recapPointLine{text: line})
		}
		return pts
	}
	if text, who := decodeTextWho(raw); text != "" {
		return []recapPointLine{{text: text, who: who}}
	}
	return nil
}

// formatSuspectCounts formats content-free category counts ("chat=1 forward=2") in deterministic key order.
func formatSuspectCounts(counts map[string]int) string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, counts[k]))
	}
	return strings.Join(parts, " ")
}

// renderMetaEntity renders docs, meetings, and events from d.Summary/d.Recent and/or d.Meta JSON fields
// with a 12,000-rune safety cap, and when attribute is true classifies body lines via speaker.AttributeDocBody.
func renderMetaEntity(d wire.KBDetail, loc *time.Location, attribute bool) ([]string, []bool, string) {
	var m struct {
		Title    string   `json:"title"`
		Name     string   `json:"name"`
		At       string   `json:"at"`
		Where    string   `json:"where"`
		URL      string   `json:"url"`
		Note     string   `json:"note"`
		Content  string   `json:"content"`
		Signals  []string `json:"signals"`
		Projects []string `json:"projects"`
	}
	_ = json.Unmarshal(d.Meta, &m)

	var lines []string
	bodyAt := -1
	finish := func() ([]string, []bool, string) {
		rawBodyCount := 0
		if bodyAt >= 0 {
			rawBodyCount = len(lines) - bodyAt
		}
		lines = clipRenderedLines(lines, maxMetaEntityRunes)
		if !attribute || bodyAt < 0 || bodyAt >= len(lines) {
			return lines, nil, ""
		}
		bodyOwn, suspect := speaker.AttributeDocBody(m.Content)
		if suspect != "" || len(bodyOwn) != rawBodyCount {
			return lines, nil, suspect
		}
		own := make([]bool, len(lines))
		copy(own[bodyAt:], bodyOwn)
		return lines, own, ""
	}
	hasBase := strings.TrimSpace(d.Summary) != "" || strings.TrimSpace(d.Recent) != ""
	if hasBase {
		lines = append(lines, splitNonEmpty(d.Summary)...)
		lines = append(lines, splitNonEmpty(d.Recent)...)
		if note := strings.TrimSpace(m.Note); note != "" && !strings.Contains(d.Summary, note) {
			for _, l := range splitNonEmpty(note) {
				lines = append(lines, "备注："+l)
			}
		}
		if content := strings.TrimSpace(m.Content); content != "" && !strings.Contains(d.Summary, content) {
			bodyAt = len(lines)
			for _, l := range splitNonEmpty(content) {
				lines = append(lines, "正文："+l)
			}
		}
		return finish()
	}

	if title := firstNonEmptyStr(m.Title, m.Name); title != "" {
		lines = append(lines, "标题："+title)
	}
	if at := strings.TrimSpace(m.At); at != "" {
		if t, err := time.Parse(time.RFC3339Nano, at); err == nil && !t.IsZero() {
			at = t.In(loc).Format("2006-01-02 15:04")
		}
		lines = append(lines, "时间："+at)
	}
	if where := strings.TrimSpace(m.Where); where != "" {
		lines = append(lines, "地点："+where)
	}
	if u := strings.TrimSpace(m.URL); u != "" {
		lines = append(lines, "链接："+u)
	}
	if len(m.Projects) > 0 {
		lines = append(lines, "项目："+strings.Join(m.Projects, ", "))
	}
	if len(m.Signals) > 0 {
		lines = append(lines, "信号："+strings.Join(m.Signals, ", "))
	}
	for _, l := range splitNonEmpty(m.Note) {
		lines = append(lines, "备注："+l)
	}
	if strings.TrimSpace(m.Content) != "" {
		bodyAt = len(lines)
		for _, l := range splitNonEmpty(m.Content) {
			lines = append(lines, "正文："+l)
		}
	}
	return finish()
}

func (c *Curator) resolveAttendeePeople(ctx context.Context, attendees, existing []string) []string {
	out := slices.Clone(existing)
	names, err := c.ensurePeopleNames(ctx, false)
	if err != nil || len(names) == 0 {
		return out
	}
	byName := map[string][]string{}
	for id, name := range names {
		if q := norm.Q(name); q != "" {
			byName[q] = append(byName[q], id)
		}
	}

	for _, raw := range attendees {
		clean := stripAttendeeTags(raw)
		if clean == "" {
			continue
		}
		if ids := byName[norm.Q(clean)]; len(ids) == 1 && !slices.Contains(out, ids[0]) {
			out = append(out, ids[0])
		}
	}
	return out
}

func (c *Curator) enrichRecordingAttribution(ctx context.Context, u *Unit, minutesRaw json.RawMessage) {
	o := c.speakerOwner(ctx)
	su := speakerUnit(u)
	full := len(u.Meta.People) <= fullMembers
	su.Members = c.members(ctx, u.Meta.People, full)
	su.Attendees = u.Meta.Attendees
	su.Minutes = minutesRaw
	r := speaker.Resolve(su, o)
	u.Who, u.WhoWhy = r.Who, r.Why
	u.WhoAuthority, u.WhoReportedBy = r.Authority, r.ReportedBy
	u.SelfOff = speaker.SelfOff(su, o)
	for i := range u.Lines {
		l := &u.Lines[i]
		if l.Speaker == voice.Ghost || l.Speaker == voice.AI {
			continue
		}
		if r.Who[l.N] == entry.WhoSelf && r.Why[l.N] == speaker.WhySelf && r.Authority[l.N] == entry.AuthDirectSelfStatement {
			l.Speaker = norm.Me
		}
	}
}

func conversationSpace(src kbsrc.Source, chatID string) string {
	cur := src
	for i := 0; i < 8 && cur != nil; i++ {
		if sl, ok := cur.(interface{ SpaceOf(string) string }); ok {
			if sp := strings.TrimSpace(sl.SpaceOf(chatID)); sp != "" {
				return sp
			}
		}
		switch w := cur.(type) {
		case *srcs.Source:
			cur = w.Source
		case *kbsrc.DryRun:
			cur = w.Source
		default:
			return ""
		}
	}
	return ""
}

func conversationSpaceDomain(src kbsrc.Source, chatID string) string {
	cur := src
	for i := 0; i < 8 && cur != nil; i++ {
		if sl, ok := cur.(interface{ SpaceDomainOf(string) string }); ok {
			if dom := strings.TrimSpace(sl.SpaceDomainOf(chatID)); dom != "" {
				return dom
			}
		}
		switch w := cur.(type) {
		case *srcs.Source:
			cur = w.Source
		case *kbsrc.DryRun:
			cur = w.Source
		default:
			return ""
		}
	}
	return ""
}

func recordingDay(meta kbsrc.Meta, minutesStarted time.Time, e wire.KBEntry, fallbackDay string, loc *time.Location) string {
	if !meta.StartedAt.IsZero() {
		return meta.StartedAt.In(loc).Format("2006-01-02")
	}
	if !minutesStarted.IsZero() {
		return minutesStarted.In(loc).Format("2006-01-02")
	}
	if !e.Updated.IsZero() {
		return e.Updated.In(loc).Format("2006-01-02")
	}
	return fallbackDay
}

func hasPrivateTag(tags []string) bool {
	return slices.ContainsFunc(tags, func(t string) bool {
		return strings.EqualFold(strings.TrimSpace(t), "private") || strings.TrimSpace(t) == "私密"
	})
}

func isPrivateMeta(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var m struct {
		Private bool     `json:"private"`
		Tags    []string `json:"tags"`
	}
	_ = json.Unmarshal(raw, &m)
	return m.Private || hasPrivateTag(m.Tags)
}

func decodeStringOrNameList(items []json.RawMessage) []string {
	var out []string
	for _, raw := range items {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
				out = append(out, s)
			}
			continue
		}
		var obj struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			if n := strings.TrimSpace(obj.Name); n != "" && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

func decodeTextWho(raw json.RawMessage) (text, who string) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s), ""
	}
	var obj struct {
		Text  string `json:"text"`
		Who   string `json:"who"`
		Owner string `json:"owner"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return strings.TrimSpace(obj.Text), firstNonEmptyStr(obj.Who, obj.Owner)
	}
	return "", ""
}

func appendWhoSuffix(line, who string) string {
	who = strings.TrimSpace(who)
	if who == "" {
		return line
	}
	return line + " (who: " + who + ")"
}

func splitNonEmpty(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func clipRenderedLines(lines []string, maxRunes int) []string {
	if maxRunes <= 0 || len(lines) == 0 {
		return lines
	}
	used := 0
	var out []string
	for i, l := range lines {
		n := utf8.RuneCountInString(l)
		if i > 0 {
			n++ // newline separator
		}
		if used+n <= maxRunes {
			out = append(out, l)
			used += n
			continue
		}
		rem := maxRunes - used
		if i > 0 {
			rem--
		}
		if rem > 8 {
			r := []rune(l)
			if len(r) > rem {
				out = append(out, string(r[:rem])+"…[已截断]")
			}
		}
		break
	}
	return out
}

func containsAttendeeLine(lines []string) bool {
	for _, l := range lines {
		low := strings.ToLower(strings.TrimSpace(l))
		if strings.HasPrefix(low, "参会人") || strings.HasPrefix(low, "attendees:") || strings.HasPrefix(low, "participants:") {
			return true
		}
	}
	return false
}

func stripAttendeeTags(raw string) string {
	s := strings.TrimSpace(raw)
	for _, tag := range []string{"（本人）", "(本人)", "[本人]", "【本人】", "(self)", "(me)", "（主持人）", "(host)"} {
		s = strings.ReplaceAll(s, tag, "")
	}
	return strings.TrimSpace(s)
}

func parseFlexTime(primary, secondary string, loc *time.Location) time.Time {
	for _, s := range []string{primary, secondary} {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil && !t.IsZero() {
			return t
		}
		if len(s) >= 10 {
			if t, err := time.ParseInLocation("2006-01-02", s[:10], loc); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
