package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/pressure"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/rulebook"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type app struct {
	mu              sync.Mutex
	c               *curate.Curator
	hub             *ext.Hub
	running         string // the run in progress, if any
	lastErr         string
	paused          []string     // a.tried keys of passes that found the model unavailable: tried again after the pause
	tried           []string     // days a daily run started since this process did
	member          bool         // a member hub of a group: the curator runs only on the centre
	changed         int          // kb.changed events since start
	dataDir         string       // the extension's data directory (trials leave their report there)
	asOfDay         string       // optional explicit as-of day (YYYY-MM-DD) from `serve -as-of`; never read from env
	lastTrial       string       // the last trial's summary (dryrun_hub.go)
	source          kbsrc.Source // tests can inject a source before init; production uses the hub
	hubAPI          hubapi.Hub   // the hub beyond the knowledge base: the assistant's runtime, the weekly report's notify
	hubLoc          *time.Location
	readLoc         atomic.Pointer[time.Location]         // hot override for localDay; collectors keep their startup clock
	hubCaps         atomic.Pointer[[]string]              // immutable snapshot of hub capabilities reported at initialize
	wireAuditEpoch  atomic.Uint64                         // monotonic epoch bumped on cache invalidation to reject stale in-flight audit writes
	wireAudit       atomic.Pointer[wireAuditBoard]        // latest snapshot-scoped per-pool wire applicability audits
	wirePlaceIndex  atomic.Pointer[memsrc.WirePlaceIndex] // latest immutable coordinate alignment snapshot for memory.entries
	spaceDomainsMu  sync.RWMutex
	hubSpaceDomains map[string]string
	spaceDomainsFP  string
	wireReader      memsrc.WireEntriesReader // immutable after construction; nil in production (defaults to exitline.ReadingFromEntriesResolved)
	wireReaderKey   string                   // immutable after construction; optional cache key paired with wireReader in tests
	rt              string                   // the assistant's runtime, cached (page_v4.go)
	rtAt            time.Time
	exitDir         string           // where the exit files are when not in the store's directory (the page subcommand)
	route           *model.Route     // initial model route (runtime readers use currentRoute())
	routeRef        *model.RouteRef  // atomic active model route swapped by UpdateConfig without disturbing in-flight calls
	routeStats      *model.Stats     // shared model-routes.json stats preserved across hot route rebuilds
	curationLimit   model.Limiter    // pass-scoped curation concurrency; the shared limiter keeps the process RPM
	recalls         *store.RecallLog // the old enkeep_recall's counts (recall.json, up to 0.2.0-beta.43), with their own lock
	marksMu         sync.Mutex       // the queued marks' file (marks.go)
	rerunsMu        sync.Mutex       // the queued reruns' file (rerun_queue.go)
	rerunsApplyMu   sync.Mutex       // one applyReruns at a time: it releases the store lock while saving
	writes          map[string]*writeResult
	done            []string         // completed actions.do request IDs in eviction order
	ov              *overview.Holder // the periodic overview's state (overview_app.go); nil: off
	ovRefreshMu     sync.Mutex       // protects ovRefreshValid/ovRefreshKey for immutable-snapshot dedup
	ovRefreshValid  bool
	ovRefreshKey    overviewRefreshKey
	ledMu           sync.RWMutex          // guards lazy init/reads of led across warmMemoryPoolAsync and UI/RPC goroutines
	led             *ledger.Holder        // v0.5 rule & anti-misread guardrail ledger (ledger-state.json); nil: off
	portraitIOMu    sync.Mutex            // serializes portrait.json disk reads/writes with snapshot swaps; never blocks portraitLoadedSnapshot()
	portraitMu      sync.RWMutex          // protects portraitSnap and its disk/refresh tracking state
	portraitSnap    *portrait.Portrait    // cached portrait.json snapshot for lock-free UI & memory.entries reads
	portraitSeq     uint64                // monotonic sequence bumped on every snapshot swap or config reset for CAS validation
	portraitDiskFP  store.FileFingerprint // fingerprint of portrait.json matching portraitSnap
	portraitHasFP   bool                  // true once portraitDiskFP has been recorded for portraitDir
	portraitDir     string                // directory for which portraitDiskFP was recorded
	portraitRefOK   bool                  // true when portraitRefKey already ran on an immutable projection
	portraitRefKey  portraitLightRefreshKey
	memCacheMu      sync.RWMutex          // protects snapshot-keyed PersonPortraits, extras, and ExitTrace caches
	viewMu          sync.Mutex            // protects recentServedViews
	recentViews     []servedView          // recently read room/verification views to prebuild before a swap
	memCache        memorySourceCache     // immutable snapshot-keyed cache (memory_source.go)
	memoryNotify    memoryChangedNotifier // coalesced, non-blocking memory.changed delivery (memory_changed_notify.go)
	ppSF            personPortraitsSF     // singleflight guard for cold PersonPortraits rebuilds
	extrasSF        extrasBuildSF         // singleflight guard for cold buildExtras rebuilds
	// Frozen self-card/atlas surface: selfCardFreezeMu serializes compilation and the
	// freeze sidecar writes so concurrent memory.entries pages (the hub pages
	// the pool) cannot race the ledger or rebuild the surface per page.
	// selfCardFreezeCache is the process-local dedup for one freeze key;
	// invalidateMemoryCaches clears it (the disk sidecars stay the durable
	// same-day freeze across restarts).
	selfCardFreezeMu       sync.Mutex
	selfCardFreezeCache    *selfCardFreezeCacheEntry
	lastFast               time.Time          // the correction fast path's last look (curate.RunFast)
	fastFailures           int                // consecutive scheduled fast-path failures; a success resets it
	fastBackoffUntil       time.Time          // do not start another scheduled fast look before this time
	fastRunning            bool               // true while RunFast executes concurrently with Daily/Weekly
	fastScheduled          bool               // true while an async first run waits for its startup delay or starts
	fastCancel             context.CancelFunc // cancels the scheduled or running fast path
	fastWG                 sync.WaitGroup     // tracks delayed and running async fast-path goroutines
	firstTickDone          bool               // startup daily-priority yield applies to the first active tick only
	checkpointWarnMu       sync.Mutex         // throttles recursive unfinished-checkpoint size scans
	checkpointWarnAt       time.Time
	checkpointWarnCount    int
	checkpointWarnKnown    bool
	fastStartupDelay       time.Duration // test override; zero uses the production startup yield
	fastRunTimeout         time.Duration // test override; zero uses five minutes
	fastRun                func(context.Context) error
	startPassForTest       func(ctx context.Context, kind, period string) bool
	deltaHooksOnce         sync.Once           // binds LiveDelta callbacks onto a.c once
	deltaDrainMu           sync.Mutex          // protects singleflight background LiveDelta drainer & Close() wakeup
	deltaDrainActive       bool                // true while runLiveDeltaDrainWorker is running
	deltaDrainPaused       bool                // temporary drain pause (cleared on resume; never closes deltaCloseCh)
	deltaDrainClosed       bool                // set by Close() before closing deltaCloseCh
	deltaCloseCh           chan struct{}       // closed by Close() to unblock waiting LiveDelta drainer
	deltaPauseCh           chan struct{}       // closed by drain to pause LiveDelta drainer without closing deltaCloseCh
	deltaDrainWG           sync.WaitGroup      // tracks active runLiveDeltaDrainWorker goroutine
	readOnly               bool                // the page subcommand draws views without changing state
	serveLock              *os.File            // shared process flock (enkeep-memory.serve.lock) held while writable service is running
	pendingShown           map[string]struct{} // proposal ids displayed while the store lock was busy
	flushingShown          bool                // one background worker is waiting to flush pendingShown
	shownWG                sync.WaitGroup      // tracks any active flushPendingShown worker
	pendingDirtyRecordings map[string]string   // recording id -> reason queued while the store lock was busy
	flushingDirty          bool                // one background worker is waiting to flush pendingDirtyRecordings
	dirtyWG                sync.WaitGroup      // tracks any active flushPendingDirtyRecordings worker
	forgetMu               sync.Mutex          // protects kb.forgotten debounce coalescing queue & timer
	pendingForget          map[string]struct{} // forgotten sources coalesced during debounce window
	forgetTimer            *time.Timer         // debounce timer for kb.forgotten batching
	forgetDebounce         time.Duration       // defaults to kbForgottenDebounceDefault (5s); overridable in tests
	flushingForget         bool                // true while a flushForgottenSources batch is executing
	forgetWG               sync.WaitGroup      // tracks active flushForgottenSources workers
	onForgetBatch          func(sources []string, removed int, err error)
	pubMu                  sync.Mutex            // protects singleflight coalescing async onPublish & pool-warm workers
	pubLatest              *store.State          // latest snapshot pending async overview/portrait refresh
	pubNextStartup         bool                  // marks the next onPublish as the initial startup publish from init()
	pubStartupState        *store.State          // initial startup snapshot published by init() when sidecars are fresh and consistent
	pubStartupCfgGen       uint64                // pubCfgGen captured when pubStartupState was enqueued
	pubCfgGen              uint64                // monotonic counter bumped when UpdateConfig changes refresh-relevant settings
	pubDirty               bool                  // true when pubLatest has not yet been picked up by runPublishWorker
	pubImmediate           bool                  // a queued refresh must invalidate derived projections immediately
	pubRunning             bool                  // true while the single runPublishWorker goroutine is active
	pubClosed              bool                  // set by Close()/Stop() to prevent new timers/workers during shutdown
	pubDebounce            time.Duration         // defaults to publishRefreshDebounceDefault; <0 skips debounce in tests
	pubTimer               *time.Timer           // coalescing debounce timer before launching runPublishWorker
	pubDoneCh              chan struct{}         // broadcast channel closed whenever pubGenDone advances or closes
	pubGenQueued           uint64                // monotonic counter incremented on each onPublish enqueue
	pubGenDone             uint64                // highest queued generation completed by runPublishWorker
	pubWG                  sync.WaitGroup        // tracks active runPublishWorker goroutine
	servedPub              servedPublisher       // guarded by pubMu: versioned served-set publication and warm builds
	onPublishRefreshHook   func(st *store.State) // optional test observer invoked inside runPublishWorker
	onPublishWorkerStart   func()                // optional test hook invoked when runPublishWorker starts
	onCfgPublishSnap       func()                // optional test observer invoked under pubMu before config refresh reads Live.Snapshot
	onWarmMemoryPoolDone   func()                // optional test hook invoked when warmMemoryPoolForSnapshot returns
	onWarmBuildError       func() error          // optional test hook simulating a background build failure
	onServedCheckpoint     func(stage string)    // optional test hook before the served snapshot read
	onPublisherExit        func()                // optional test hook while the publisher holds its exit decision lock
	idleReclaimMu          sync.Mutex            // protects one-shot idle memguard.Reclaim timer & shutdown flag
	idleReclaimTimer       *time.Timer           // single-shot timer fired once after idleReclaimDelay of inactivity
	idleReclaimClosed      bool                  // set by Close() under idleReclaimMu before waiting on idleReclaimWG
	idleReclaimDelay       time.Duration         // defaults to idleReclaimDelayDefault (30s); overridable in tests
	idleReclaimFn          func(phase string) bool
	idleReclaimWG          sync.WaitGroup
	rbMu                   sync.Mutex             // protects lazily initialized managed rulebook service
	rb                     *rulebook.Service      // zero-local-SSOT managed rulebook service + in-memory short cache
	rbFBMu                 sync.Mutex             // protects transient in-memory UI feedback banners for rulebook actions
	rbFB                   map[string]*rbFeedback // feedback id -> structured write feedback (never persisted to disk)
	rbFBOrder              []string               // FIFO order for bounded feedback eviction
	rbFBSeq                uint64                 // monotonic feedback id sequence
	reviewFBMu             sync.Mutex             // protects transient review batch result banners
	reviewFB               map[string]*reviewFeedback
	reviewFBOrder          []string
	reviewFBSeq            uint64
	reviewBatchMu          sync.Mutex                     // protects review batch selection sessions and one-shot confirm tickets
	reviewBatch            map[string]*reviewBatchSession // selection token -> cross-page checks and rendered-page snapshots
	reviewBatchOrder       []string
	reviewTickets          map[string]*reviewConfirmTicket // one-shot confirmation token -> immutable action/id/fingerprint snapshot
	reviewTicketsOrder     []string
	rbJobsMu               sync.Mutex         // protects rulebook-jobs worker lifecycle
	rbJobsExecMu           sync.Mutex         // serializes rulebook-jobs pending directory execution
	rbJobsClosed           bool               // set by Close() before waiting on rbJobsWG
	rbJobsCtx              context.Context    // parent lifecycle ctx saved for restarting after drain resume
	rbJobsGen              uint64             // monotonic generation guarding worker exit cleanup of rbJobsCancel
	rbJobsCancel           context.CancelFunc // cancels active rulebook-jobs polling goroutine
	rbJobsWG               sync.WaitGroup     // tracks active rulebook-jobs polling goroutine
	rbJobsInterval         time.Duration      // defaults to rulebookJobPollInterval (5s); overridable in tests
	mainSessionResolver    func(context.Context) (string, error)

	appWarnMu      sync.Mutex
	lastAppWarnKey string

	// History Lane discovery sidecar root (history/ under the data dir), lazily opened only when
	// history_lane.enabled is true and a chats kb.changed hint arrives. Nil until then, so
	// a default install creates no history/ directory and performs zero sidecar writes.
	histMu    sync.Mutex
	histStore *history.Store
	// histSink is shared by executor rounds so unsaved history-entry byte accounting and
	// the last observed state-save generation survive across rounds. Its fields are
	// guarded by the runtime store lock.
	histSink *historyStateSink
	// histBundle is the mounted lane model chain (dedicated model override + private
	// model.Limiter), rebuilt only when the lane routing/limit signature changes.
	histBundle *historyLaneBundle
	// histRunning guards one in-process executor round at a time; histNightKey/
	// histNightCalls implement the per-night model-call budget across rounds;
	// histLastDiscover throttles the scheduled discovery reconciliation.
	histRunning      bool
	histClosed       bool
	histCancel       context.CancelFunc
	histWG           sync.WaitGroup
	histFlushMu      sync.Mutex
	histNightKey     string
	histNightCalls   int
	histLastDiscover time.Time
	// histSeams overrides the production ports in tests (fake caller/sink/population/clock).
	histSeams *historyRunSeams
	// dailyBackoff tracks per-day consecutive non-paused daily failure backoff under a.mu (0.7.8).
	dailyBackoff map[string]dailyBackoffState
	// suspended holds, under a.mu, the passes host pressure suspended (pressure_retry.go), by their triedKey.
	suspended map[string]suspendedPass
	// draining is set by DrainBackground (extension.drain): no background pass starts until it is cleared.
	draining bool
	// wirePlaces keeps the persisted wire-places-cache.json copy and singleflight
	// async refresher for WirePlaceIndex snapshots (wire_places_cache.go).
	wirePlaces wirePlacesState
	// tensionBrief holds lock-free lazy read-only snapshots and concurrency bounds for memory.tension_brief.
	tensionBrief tensionBriefState
	// exitQuarantine holds a temporary throttled read-only loader for exit-quarantine.json.
	exitQuarantineMu  sync.Mutex
	exitQuarantineDir string
	exitQuarantine    *entry.ExitQuarantineLoader
	// recallIndex holds the unified immutable snapshot of both the bounded hot
	// projection (RecallIndex) and the compact live inverted index built together
	// in the single-flight background worker (never inside recallDerivedFor).
	// Swapped via a single atomic store; nil before the first build.
	recallIndex           atomic.Pointer[recallIndexBundle]
	recallIndexSnapSeq    uint64            // guarded by memCacheMu; monotonic snapshot seq of stored recallIndex
	recallIndexDeltaGen   uint64            // guarded by memCacheMu; monotonic LiveDelta gen of stored recallIndex
	recallIndexBuildGen   uint64            // guarded by memCacheMu; revision of the recall projection inputs
	recallInputKey        recallSnapshotKey // guarded by memCacheMu; last observed recall-only inputs
	recallInputSeq        uint64            // guarded by memCacheMu; monotonic revision of recallInputKey
	recallBuildMu         sync.Mutex
	recallBuildClosed     bool
	recallBuildRunning    bool
	recallBuildPending    bool
	recallBuildHasVer     bool
	recallBuildSnapSeq    uint64
	recallBuildDeltaGen   uint64
	recallBuildMemGen     uint64
	recallBuildCancel     context.CancelFunc // cancels active background builder on Close
	recallBuildDone       chan struct{}      // closed when the active background builder exits
	recallBuildFallback   *store.State       // optional state for publish callers when Live snapshot is absent
	recallBuildReclaimFn  func(phase string) bool
	recallDerived         atomic.Pointer[recallSnapshotDerived]
	recallRestoredToolMu  sync.Mutex
	recallRestoredToolIDs []string // bounded FIFO of recently restored/confirmed entry IDs for tool_error before index rebuild
	recallRestoredToolSeq uint64   // snapshot seq when recallRestoredToolIDs was last updated
	// recallSessMu guards recallSess (per-session anti-repeat / tool-error budget).
	recallSessMu sync.Mutex
	recallSess   map[string]*recallSessionState
	// recallMaxSessions overrides the default registry cap in tests; 0 uses const.
	recallMaxSessions int
	// recallFB is the best-effort append-only miss-recall feedback sink.
	recallFBmu sync.Mutex
	recallFB   *recallFeedbackSink
	// claimsLogMu protects the latest content-free applicability-corrections log
	// readability status surfaced in enkeep_rerun_status when claims_read=on.
	claimsLogMu     sync.Mutex
	claimsLogHealth claimsLogHealthSnapshot
	// Optional test hooks (nil in production).
	statCorrectionLog          func(string) (os.FileInfo, error)
	onAfterClaimsSnapshot      func()
	onBeforeStoreRecallIndex   func()
	onBeforeStoreRecallDerived func()
	onRecallIndexBuildStart    func()
	onRecallIndexBuildStartCtx func(context.Context)
	convergeAfterStartupFn     func()
	stateSplitMigrateOpts      func() store.SplitMigrateOptions
	// Async first-time split migration lifecycle: decoupled from init() readiness so cold starts never
	// block on migrating a large single-file state.json, while deferring memguard.ConvergeAfterStartup()
	// until the migration finishes (success, fallback, or cancellation).
	splitMigMu     sync.Mutex
	splitMigClosed bool
	splitMigCancel context.CancelFunc
	splitMigDone   chan struct{}
	splitMigActive atomic.Bool
	splitMigWG     sync.WaitGroup
	// Shutdown coordination for active background curation passes (daily/weekly/backfill/synth/overview).
	closeOnce       sync.Once
	closing         atomic.Bool                   // lock-free mirror of runClosed for status/resume probes
	runClosed       bool                          // protected by a.mu; rejects new passes once Close begins
	runGen          uint64                        // protected by a.mu; guards exit cleanup of runCancel & activeRunKind
	runCancel       context.CancelFunc            // protected by a.mu; cancels active pass started by start()
	tickGen         uint64                        // protected by a.mu; tracks active tick() executions
	tickCancels     map[uint64]context.CancelFunc // protected by a.mu; cancels in-flight tick() Hub RPCs on drain/close
	runWG           sync.WaitGroup                // tracks active pass goroutine started by start()
	bootMu          sync.Mutex                    // protects startup one-shot goroutine tracking & cancellation
	bootClosed      bool
	bootCancel      context.CancelFunc
	bootWG          sync.WaitGroup
	schedWakeCh     chan struct{} // buffered(1) wakeup nudged on drain resume so schedule() ticks promptly
	drain           drainController
	shutdownWait    time.Duration // total Close() deadline; defaults to shutdownTotalWaitDefault in prod
	shutdownRunWait time.Duration // active-run slice of Close() deadline; defaults to shutdownRunWaitDefault
}

type claimsLogHealthSnapshot struct {
	unreadable bool
	stopped    bool
	issueCount int
	reason     string
}

type overviewRefreshKey struct {
	st         *store.State
	ov         *overview.State
	appMerge   string
	claimsRead string
	corrSize   int64
	corrMod    int64
}

type portraitLightRefreshKey struct {
	st           *store.State
	led          *ledger.State
	pt           *portrait.Portrait
	lang         string
	appMerge     string
	asOfDay      string
	promoteMode  string
	s6FourFacets bool
	recallTier1  bool
	liveDeltaGen uint64
}

const (
	kbForgottenDebounceDefault    = 5 * time.Second
	publishRefreshDebounceDefault = 50 * time.Millisecond
	idleReclaimDelayDefault       = 30 * time.Second
	// shutdownTotalWaitDefault bounds the entire Close() drain (active run, background
	// workers, and store close) beneath the host's ~10s two-stage stop window (stdin EOF,
	// termination signal, then forced kill) so shutdown flushes cleanly without hanging.
	shutdownTotalWaitDefault = 8 * time.Second
	// shutdownRunWaitDefault caps the share of shutdownTotalWaitDefault spent waiting for
	// an active background pass to flush its final checkpoint, leaving headroom for workers.
	shutdownRunWaitDefault = 6 * time.Second
)

func newApp() *app { return &app{schedWakeCh: make(chan struct{}, 1)} }

func serveStoreOpenOptions() store.OpenOptions {
	return store.OpenOptions{
		LazyEvidence:       true,
		LazyLedgers:        true,
		LazyMemberSummary:  true,
		SlimServeEntries:   true,
		BuildGraphHotIndex: buildServeGraphHotIndex,
	}
}

func (a *app) init(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	cfg, err := parseAppConfig(in.InitializeParams.Config)
	if err != nil {
		return nil, err
	}
	info := in.Info()
	dir := info.DataDir
	if dir == "" { // a hub always gives one; without it (tests, a remote run) the state lives in a fresh temp dir
		if dir, err = os.MkdirTemp("", "enkeep-memory-"); err != nil {
			return nil, err
		}
	}
	if info.DataDir != "" && !a.readOnly {
		lock, lerr := acquireServeSharedLock(dir)
		if lerr != nil {
			return nil, lerr
		}
		a.serveLock = lock
	}
	installOpsTerms(dir) // before the store loads: classification reads the deployment's own ops terms
	if n := store.StartupStateBytes(dir); n > 0 {
		memguard.PrepareStartupLimit(n) // the split layout hydrates its sidecars too
	}
	st, err := store.OpenWithOptions(dir, serveStoreOpenOptions())
	if err != nil {
		releaseServeLock(a.serveLock)
		a.serveLock = nil
		return nil, err
	}
	deferSplitMigration := false
	if info.DataDir != "" && !a.readOnly {
		need, reason := needsStateSplitMigration(st, dir)
		if need {
			deferSplitMigration = true
		} else if reason != "" {
			log.Printf("enkeep-memory: state split: skipped (%s)", reason)
		}
	}
	if !deferSplitMigration {
		a.convergeMemguardAfterStartup()
	}
	tz := cfg.Timezone
	if tz == "" {
		tz = in.Hub.Timezone
	}
	loc, err := time.LoadLocation(tz)
	if err != nil || tz == "" {
		loc = time.Local
	}
	a.hub = hub
	a.dataDir = info.DataDir
	a.hubLoc = time.Local // clearing timezone falls back to the hub, never the old override
	if hl, err := time.LoadLocation(in.Hub.Timezone); err == nil && in.Hub.Timezone != "" {
		a.hubLoc = hl
	}
	a.member = in.Hub.Role == "member"
	a.setHubCapabilities(in.Hub.Capabilities)
	// The knowledge base, and the user's Persona conversations (assistant.read; without the grant they are left out).
	// The hub's other sources (agent sessions, cards, to-dos, "about me", memory) over its HTTP API with the
	// extension's token; without one, none of them, each noted on the sources card.
	var collect curate.Collector
	var src kbsrc.Source = a.source
	if src == nil {
		conversations := convsrc.Hub{H: hub}
		withConversations := convsrc.With(kbsrc.Hub{H: hub, Ext: info.ID}, conversations, loc)
		withConversations.Logf = func(f string, args ...any) { log.Printf("enkeep-memory: "+f, args...) }
		var h hubapi.Hub = hubapi.None{}
		if hh := hubapi.FromInit(in); hh != nil {
			hh.Call = hub.Call
			if a.hubSupportsSessionPlaces() {
				hh.LookupRoots = conversations.SessionRoots
			}
			hh.ItemsBackoff = hubapi.OpenItemsBackoff(dir, withConversations.Logf)
			h = hh
		}
		a.hubAPI = h
		more := sources.With(withConversations, h, loc)
		more.Logf = withConversations.Logf
		more.ProvenanceRules = entry.NewSessionProvenanceRulesLoader(dir, more.Logf)
		src, collect = more, more
	}
	// The model route (docs/model-routes.md): each call names its model and falls back by length; its counts are kept
	// in model-routes.json beside the state and shown by enkeep_rerun_status.
	a.routeStats = model.OpenStats(dir, time.Now())
	a.routeStats.Loc = loc // the cost lines' days are the hub's
	route := a.buildRoute(cfg, dir, loc)
	a.route = route
	a.routeRef = model.NewRouteRef(route)
	a.c = &curate.Curator{Src: src, Model: model.Hub{H: hub, Extension: info.ID, Route: route, RouteRef: a.routeRef,
		SupportsCandidateEffort: model.SupportsCandidateEffort(a.hubCapabilities()),
		SupportsCacheSystem:     model.SupportsCacheSystem(a.hubCapabilities())}, St: st, Cfg: cfg, Loc: loc,
		Lang: in.Hub.Locale, Extension: info.ID, Logf: func(f string, args ...any) { log.Printf(f, args...) }, Live: &curate.Live{},
		Collect: collect, Hub: a.hubAPI, Cards: curate.PeopleCards{}, Workers: cfg.CurationConcurrency}
	if hub != nil {
		// The daily pass gives way to the hub's foreground through the typed Hub.HostPressure; a hub without
		// host.pressure reads as no pressure (fail-open L0).
		a.c.Pressure = pressure.NewClient(hub.HostPressure, func(f string, args ...any) { log.Printf("enkeep-memory: "+f, args...) })
	}
	overview.SetExitApplicabilityMerge(a.applicabilityMergeMode())
	a.c.SetPauseBackground(cfg.PauseBackground)
	a.c.OnKBProjects = a.noteKBProjectsFetched
	a.ensurePostWeeklyHooks()
	a.openOverview(st.Dir) // before the first snapshot: its light refresh runs on every one
	a.openLedger(st.Dir)   // v0.5 rule & guardrail ledger sidecar; missing file initializes smoothly
	a.openPortrait(st.Dir) // v0.5 10-dimension self-portrait sidecar; missing file initializes smoothly
	a.installColdKeep()    // the cold tier leaves hot what the ledger, overview and portrait rest on
	a.c.OnPublish = a.onPublish
	a.ensureLiveDeltaHooks()
	st.Lock() // nothing runs yet: the health page's first snapshot
	claimsRecovered := false
	if !a.readOnly {
		if curate.NeedsClaimsRollbackRecovery(st) {
			if recRep, rerr := curate.RecoverClaimsFromEvents(st); rerr != nil {
				log.Printf("enkeep-memory: claims rollback recovery: %v", rerr)
			} else if recRep.Rebuilt > 0 || recRep.Refrozen > 0 || recRep.Refused > 0 {
				claimsRecovered = true
				log.Printf("enkeep-memory: claims rollback recovery: rebuilt=%d refrozen=%d refused=%d archive_truncated=%d",
					recRep.Rebuilt, recRep.Refrozen, recRep.Refused, recRep.ArchiveTruncated)
				if serr := st.Save(); serr != nil {
					log.Printf("enkeep-memory: save after claims rollback recovery: %v", serr)
				}
			}
		}
		a.recalls = store.OpenRecall(st.Dir, st.S.Recall)
		st.S.Recall = nil // moved to recall.json; dropped from state.json at its next save
		if prev, err := profile.Load(st.Dir); err == nil && prev == nil && len(st.S.Entries) > 0 {
			lang := cfg.Language
			if lang == "" {
				lang = in.Hub.Locale
			}
			_ = profile.Save(st.Dir, profile.BuildWith(st.S, a.c.ProfileInput, time.Now(), lang))
		}
		a.seedPortraitAtStart(st.S, st.Dir)
	}
	a.openWirePlaces(st.Dir, st.S)
	if !claimsRecovered && (a.readOnly || a.startupSidecarsFresh(st.Dir)) {
		a.markNextPublishStartup()
	}
	a.c.Publish()
	st.Unlock()
	// The initial snapshot/portrait/ledger loading above only warms local state. Enable hub invalidation after
	// the first publish, once initialize is about to return and the hub has attached the child process; a slow
	// cold start must not send a redundant memory.changed before that handshake completes.
	a.memoryNotify.enable(hub)
	if !deferSplitMigration {
		memguard.Reclaim("startup")
	}
	// Start the normal publish path before the first background recall build.
	a.kickStartupPublishWorker()
	if !a.readOnly {
		bootCtx, bootCancel := context.WithCancel(ctx)
		a.bootMu.Lock()
		if !a.bootClosed {
			a.bootCancel = bootCancel
		} else {
			bootCancel()
		}
		a.bootMu.Unlock()
		if deferSplitMigration {
			a.startStateSplitMigration(ctx, st, dir)
		} else {
			a.launchBootWorker(func() {
				if a.isClosed() || a.isDraining() || a.c == nil || bootCtx.Err() != nil {
					return
				}
				st.Lock()
				retiered := false
				if st.NeedsColdRetier() {
					var rerr error
					retiered, rerr = st.RetierIfNeededLocked()
					if rerr != nil {
						log.Printf("enkeep-memory: startup cold re-tier: %v", rerr)
					} else if retiered {
						a.c.Publish()
					}
				}
				st.Unlock()
				if retiered && !a.isClosed() && !a.isDraining() {
					if a.drainPublishContext(bootCtx) && !a.isClosed() && !a.isDraining() {
						a.reclaimOrScheduleIdle("startup_retier")
					}
				}
			})
		}
		a.scheduleWirePlacesRefresh("startup", false)
		a.launchBootWorker(func() { a.applyMarks(context.WithoutCancel(ctx)) }) // marks a pass's run left queued when the process stopped
		a.scheduleLiveDeltaDrain()                                              // replay any un-drained live-delta.jsonl left by a prior crash
		a.launchBootWorker(func() { a.applyReruns() })                          // rerun requests a pass's run left queued when the process stopped
		a.launchBootWorker(func() { a.recover(bootCtx) })
		a.launchBootWorker(func() { a.migrate(bootCtx) })
		if !a.member {
			go a.schedule(ctx)
			a.startRulebookJobWorker(ctx)
		}
	}
	go func() {
		<-ctx.Done()
		a.Close()
	}()
	// The connector the manifest declares (the rerun tools, tools.go), said back to the hub as the program's own.
	return map[string]any{"connectors": manifestConnectors()}, nil
}

func (a *app) launchBootWorker(fn func()) {
	if a == nil || fn == nil {
		return
	}
	a.bootMu.Lock()
	if a.bootClosed || a.isDraining() {
		a.bootMu.Unlock()
		return
	}
	a.bootWG.Add(1)
	a.drain.activeBoot.Add(1)
	a.bootMu.Unlock()
	go func() {
		defer a.drain.activeBoot.Add(-1)
		defer a.bootWG.Done()
		fn()
	}()
}

func (a *app) isClosed() bool {
	if a == nil {
		return true
	}
	a.pubMu.Lock()
	closed := a.pubClosed
	a.pubMu.Unlock()
	return closed
}

// Stop stops background async refresh/debounce timers and waits gracefully for all background workers to exit.
func (a *app) Stop() {
	a.Close()
}

func (a *app) shutdownTotalWaitDuration() time.Duration {
	if a != nil && a.shutdownWait > 0 {
		return a.shutdownWait
	}
	return shutdownTotalWaitDefault
}

func (a *app) shutdownRunWaitDuration(totalWait time.Duration) time.Duration {
	w := shutdownRunWaitDefault
	if a != nil && a.shutdownRunWait > 0 {
		w = a.shutdownRunWait
	}
	if w > totalWait {
		w = totalWait
	}
	return w
}

func runWithTimeout(fn func(), timeout time.Duration) bool {
	if timeout <= 0 {
		return false
	}
	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// Close stops pending timers, cancels any active background curation pass so it can flush its final
// checkpoint, and drains background workers plus store close within a single shared total deadline
// (shutdownTotalWaitDefault). If either the active pass or any background worker exceeds its budget,
// Close returns without closing the store underneath the live goroutine so the caller can release
// signal masking and exit; atomic rename of state.json and daily state-before-done ordering keep
// on-disk state consistent on exit.
func (a *app) Close() {
	if a == nil {
		return
	}
	a.closeOnce.Do(func() {
		// Stops the debounce timer and briefly drains an in-flight notification on every return
		// path, including the early shutdown-timeout returns below.
		defer a.memoryNotify.close()
		defer memguard.StopPostBuildScavenge()
		totalWait := a.shutdownTotalWaitDuration()
		deadline := time.Now().Add(totalWait)

		a.mu.Lock()
		a.runClosed = true
		a.closing.Store(true)
		cancelRun := a.runCancel
		a.runCancel = nil
		var tickCancels []context.CancelFunc
		for k, fn := range a.tickCancels {
			if fn != nil {
				tickCancels = append(tickCancels, fn)
			}
			delete(a.tickCancels, k)
		}
		a.mu.Unlock()

		a.drain.mu.Lock()
		a.drain.closed = true
		a.drain.epoch.Add(1)
		a.drain.mu.Unlock()

		if cancelRun != nil {
			cancelRun()
		}
		for _, fn := range tickCancels {
			fn()
		}
		a.cancelFast()

		a.bootMu.Lock()
		a.bootClosed = true
		cancelBoot := a.bootCancel
		a.bootCancel = nil
		a.bootMu.Unlock()
		if cancelBoot != nil {
			cancelBoot()
		}

		// Stop new scheduled history rounds and cancel any active round before waiting.
		// histWG.Add and this flag are serialized by histMu, so Wait cannot race an Add.
		a.histMu.Lock()
		a.histClosed = true
		cancelHist := a.histCancel
		a.histCancel = nil
		a.histMu.Unlock()
		if cancelHist != nil {
			cancelHist()
		}

		a.pubMu.Lock()
		a.pubClosed = true
		if a.servedPub.retryTimer != nil {
			a.servedPub.retryTimer.Stop()
		}
		if a.pubTimer != nil {
			a.pubTimer.Stop()
			a.pubTimer = nil
		}
		a.pubLatest = nil
		a.pubDirty = false
		a.notifyPubWaitersLocked()
		a.pubMu.Unlock()

		a.recallBuildMu.Lock()
		a.recallBuildClosed = true
		a.recallBuildPending = false
		cancelRecallBuild := a.recallBuildCancel
		a.recallBuildCancel = nil
		a.recallBuildMu.Unlock()
		if cancelRecallBuild != nil {
			cancelRecallBuild()
		}

		a.forgetMu.Lock()
		if a.forgetTimer != nil {
			a.forgetTimer.Stop()
			a.forgetTimer = nil
		}
		clear(a.pendingForget)
		a.forgetMu.Unlock()

		a.idleReclaimMu.Lock()
		a.idleReclaimClosed = true
		if a.idleReclaimTimer != nil {
			a.idleReclaimTimer.Stop()
			a.idleReclaimTimer = nil
		}
		a.idleReclaimMu.Unlock()

		a.rbJobsMu.Lock()
		a.rbJobsClosed = true
		if a.rbJobsCancel != nil {
			a.rbJobsCancel()
			a.rbJobsCancel = nil
		}
		a.rbJobsMu.Unlock()

		a.deltaDrainMu.Lock()
		a.deltaDrainClosed = true
		if a.deltaCloseCh != nil {
			close(a.deltaCloseCh)
			a.deltaCloseCh = nil
		}
		if a.deltaPauseCh != nil {
			close(a.deltaPauseCh)
			a.deltaPauseCh = nil
		}
		a.deltaDrainMu.Unlock()

		a.beginCloseWirePlaces()

		a.splitMigMu.Lock()
		a.splitMigClosed = true
		if a.splitMigCancel != nil {
			a.splitMigCancel()
			a.splitMigCancel = nil
		}
		a.splitMigMu.Unlock()

		runBudget := a.shutdownRunWaitDuration(totalWait)
		if rem := time.Until(deadline); runBudget > rem {
			runBudget = rem
		}
		if !runWithTimeout(a.runWG.Wait, runBudget) {
			log.Printf("enkeep-memory: shutdown timed out waiting %s for active background run; skipping store close", runBudget)
			return
		}

		if !runWithTimeout(func() {
			a.splitMigWG.Wait()
			a.histWG.Wait()
			a.pubWG.Wait()
			a.waitRecallIndexBuild()
			a.waitWarmPool()
			a.fastWG.Wait()
			a.forgetWG.Wait()
			a.shownWG.Wait()
			a.dirtyWG.Wait()
			a.idleReclaimWG.Wait()
			a.rbJobsWG.Wait()
			a.deltaDrainWG.Wait()
			a.bootWG.Wait()
			a.waitWirePlacesSaveBarrier()
			a.waitWirePlaces()
			a.drain.flushWG.Wait()
		}, time.Until(deadline)) {
			log.Printf("enkeep-memory: shutdown timed out waiting for background workers within %s total deadline; skipping store close", totalWait)
			return
		}

		// The executor's own round-end flush has completed with the goroutine. This is a
		// best-effort retry for a checkpoint left pending by an earlier failed round; it
		// runs only after histWG.Wait, so it cannot race an active executor.
		if !runWithTimeout(a.flushHistoryOnClose, time.Until(deadline)) {
			log.Printf("enkeep-memory: shutdown timed out flushing the history checkpoint; skipping store close")
			return
		}

		if a.c != nil && a.c.St != nil {
			st := a.c.St
			if !runWithTimeout(func() { _ = st.Close() }, time.Until(deadline)) {
				log.Printf("enkeep-memory: shutdown timed out closing store within %s total deadline", totalWait)
				return
			}
		}
		if a.serveLock != nil {
			releaseServeLock(a.serveLock)
			a.serveLock = nil
		}
	})
}

// closingNow reports whether Close began: a pass stopped then leaves the store as it is for the process to end.
func (a *app) closingNow() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runClosed
}

func (a *app) convergeMemguardAfterStartup() {
	if a != nil && a.convergeAfterStartupFn != nil {
		a.convergeAfterStartupFn()
		return
	}
	memguard.ConvergeAfterStartup()
}

func (a *app) stateSplitMigrating() bool {
	return a != nil && a.splitMigActive.Load()
}

func (a *app) splitMigDoneCh() <-chan struct{} {
	if a == nil {
		return nil
	}
	a.splitMigMu.Lock()
	ch := a.splitMigDone
	a.splitMigMu.Unlock()
	return ch
}

func (a *app) waitStateSplitMigration() {
	if ch := a.splitMigDoneCh(); ch != nil {
		<-ch
	}
}

func (a *app) cancelStateSplitMigration() {
	if a == nil {
		return
	}
	a.splitMigMu.Lock()
	if !a.isDraining() && !a.closing.Load() {
		a.splitMigMu.Unlock()
		return
	}
	cancel := a.splitMigCancel
	a.splitMigCancel = nil
	a.splitMigMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *app) startStateSplitMigration(ctx context.Context, st *store.Store, dir string) {
	migCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	a.splitMigMu.Lock()
	if a.splitMigClosed || a.isDraining() {
		a.splitMigMu.Unlock()
		cancel()
		close(done)
		a.convergeMemguardAfterStartup()
		return
	}
	a.splitMigCancel = cancel
	a.splitMigDone = done
	a.splitMigActive.Store(true)
	a.splitMigWG.Add(1)
	a.splitMigMu.Unlock()

	go func() {
		defer a.splitMigWG.Done()
		defer cancel()
		defer func() {
			a.splitMigActive.Store(false)
			close(done)
			a.splitMigMu.Lock()
			a.splitMigCancel = nil
			a.splitMigMu.Unlock()
		}()
		defer a.convergeMemguardAfterStartup()

		if err := migCtx.Err(); err != nil {
			log.Printf("enkeep-memory: state split: skipped (cancelled before start: %v)", err)
			return
		}
		var opts store.SplitMigrateOptions
		if a.stateSplitMigrateOpts != nil {
			opts = a.stateSplitMigrateOpts()
		}
		opts.Context = migCtx
		migrated := maybeMigrateStateSplitWith(st, dir, opts)
		published := false
		if migrated && st.SplitActive() && a.c != nil && !a.isClosed() {
			// Refresh the published read snapshot immediately so the pre-migration snapshot
			// (which still pinned raw Graph, full Evidence, MemberSummary, and cold entry fields)
			// becomes eligible for GC.
			st.Lock()
			a.c.Publish()
			st.Unlock()
			published = true
		}
		// If startup opened a flattened state.json beside cold/manifest.json (e.g. after an
		// interrupted pass), safely re-tier now while coldRefs == 0 so steady-state live heap
		// converges to the hot tier.
		if !a.readOnly && !a.isClosed() && !a.isDraining() && migCtx.Err() == nil && a.c != nil {
			st.Lock()
			if st.NeedsColdRetier() {
				if retiered, rerr := st.RetierIfNeededLocked(); rerr != nil {
					log.Printf("enkeep-memory: post-migration cold re-tier: %v", rerr)
				} else if retiered {
					a.c.Publish()
					published = true
				}
			}
			st.Unlock()
		}
		if published && !a.isClosed() && !a.isDraining() && migCtx.Err() == nil {
			// Wait (cancelably, never holding st.Lock()) for any pre-migration publish worker
			// holding the fat v3 snapshot to exit before defer convergeMemguardAfterStartup()
			// runs GC and measures steady-state live heap.
			a.drainPublishContext(migCtx)
		}
	}()
}

// cancelIdleReclaim stops any pending one-shot idle reclaim timer when new write activity starts.
func (a *app) cancelIdleReclaim() {
	if a == nil {
		return
	}
	a.idleReclaimMu.Lock()
	if a.idleReclaimTimer != nil {
		a.idleReclaimTimer.Stop()
		a.idleReclaimTimer = nil
	}
	a.idleReclaimMu.Unlock()
}

// reclaimOrScheduleIdle attempts an immediate memguard.Reclaim; if skipped by cooldown, it arms a single
// one-shot timer (default 30s) that runs memguard.Reclaim("idle") once without spinning or repeating.
func (a *app) reclaimOrScheduleIdle(phase string) {
	if a == nil || a.isClosed() || a.isDraining() {
		return
	}
	a.idleReclaimMu.Lock()
	if a.idleReclaimClosed || a.isDraining() {
		a.idleReclaimMu.Unlock()
		return
	}
	fn := a.idleReclaimFn
	if fn == nil {
		fn = memguard.Reclaim
	}
	if a.idleReclaimTimer != nil {
		a.idleReclaimTimer.Stop()
		a.idleReclaimTimer = nil
	}
	delay := a.idleReclaimDelay
	if delay <= 0 {
		delay = idleReclaimDelayDefault
	}
	a.idleReclaimMu.Unlock()

	if fn(phase) {
		return
	}
	a.idleReclaimMu.Lock()
	if a.idleReclaimClosed || a.isClosed() || a.isDraining() {
		a.idleReclaimMu.Unlock()
		return
	}
	if a.idleReclaimTimer != nil {
		a.idleReclaimTimer.Stop()
	}
	a.idleReclaimTimer = time.AfterFunc(delay, a.runIdleReclaim)
	a.idleReclaimMu.Unlock()
}

func (a *app) runIdleReclaim() {
	a.idleReclaimMu.Lock()
	a.idleReclaimTimer = nil
	if a.idleReclaimClosed || a.isClosed() || a.isDraining() {
		a.idleReclaimMu.Unlock()
		return
	}
	fn := a.idleReclaimFn
	if fn == nil {
		fn = memguard.Reclaim
	}
	a.idleReclaimWG.Add(1)
	a.drain.activeReclaim.Add(1)
	a.idleReclaimMu.Unlock()
	defer a.drain.activeReclaim.Add(-1)
	defer a.idleReclaimWG.Done()

	if a.runningNow() != "" {
		return
	}
	fn("idle")
}

// manifestConnectors is the manifest's contributes.connectors, as written there.
func manifestConnectors() json.RawMessage {
	var m struct {
		Contributes struct {
			Connectors json.RawMessage `json:"connectors"`
		} `json:"contributes"`
	}
	_ = json.Unmarshal(manifest, &m)
	return m.Contributes.Connectors
}

// schedule runs the daily pass at daily_at for the day before, and the weekly pass on Mondays at weekly_at for the
// ISO week before. After a restart it catches up the most recent missed run of each, not every missed one.
func (a *app) schedule(ctx context.Context) {
	if done := a.splitMigDoneCh(); done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return
		}
		if a.closingNow() {
			return
		}
	}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		a.tick(ctx)
		// History Lane executor: after primary-pass scheduling, launch a low-priority
		// lane round when enabled/in-window; the hook itself is a zero-cost no-op
		// for the default disabled config and yields to any primary pass.
		a.maybeRunHistory(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-a.schedWakeCh:
		}
	}
}

const (
	fastRunDefaultTimeout = 5 * time.Minute
	fastStartupDailyYield = 30 * time.Second
	fastBackoffMax        = time.Hour
)

// fastFailureBackoff grows the pause after each consecutive failed fast look: twice the regular cadence after
// the first failure, then 4x, 8x, ... capped at one hour. A slow or unavailable knowledge base therefore does
// not get rescanned from the beginning every regular interval.
func fastFailureBackoff(base time.Duration, failures int) time.Duration {
	if base <= 0 || failures <= 0 {
		return 0
	}
	d := base
	for i := 0; i < failures; i++ {
		if d >= fastBackoffMax/2 {
			return fastBackoffMax
		}
		d *= 2
	}
	return min(d, fastBackoffMax)
}

// fastScheduleNow is the scheduler's clock: tests can pin it through Curator.Now.
func (a *app) fastScheduleNow() time.Time {
	if a.c != nil && a.c.Now != nil {
		return a.c.Now()
	}
	return time.Now()
}

func (a *app) recordFastResult(err error, cancelled bool) {
	now := a.fastScheduleNow()
	a.mu.Lock()
	defer a.mu.Unlock()
	if cancelled {
		return // shutdown, drain and hot-pause cancellation neither penalize nor clear the streak
	}
	if err == nil {
		a.fastFailures = 0
		a.fastBackoffUntil = time.Time{}
		return
	}
	a.fastFailures++
	base := time.Duration(0)
	if a.c != nil {
		base = time.Duration(a.c.Config().FastMinutes) * time.Minute
	}
	wait := fastFailureBackoff(base, a.fastFailures)
	if wait > 0 {
		a.fastBackoffUntil = now.Add(wait)
		log.Printf("enkeep-memory: fast path backoff: failure #%d, next look in %s", a.fastFailures, wait)
	}
}

// fastDueLocked reports whether the cadence and the failure backoff both allow a new run.
func (a *app) fastDueLocked(now time.Time, every time.Duration) bool {
	return now.Sub(a.lastFast) >= every && !now.Before(a.fastBackoffUntil)
}

// fast runs the correction fast path synchronously (tests and direct callers). Scheduled ticks use scheduleFast so
// a slow hub read cannot hold up daily scheduling.
func (a *app) fast(ctx context.Context) {
	if !a.beginFast() {
		return
	}
	defer a.endFast()
	_ = a.executeFast(ctx)
}

func (a *app) beginFast() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fastRunning {
		return false
	}
	a.fastRunning = true
	return true
}

func (a *app) endFast() {
	a.mu.Lock()
	a.fastRunning = false
	a.mu.Unlock()
}

func (a *app) executeFast(ctx context.Context) error {
	if a.hostPressureHigh(ctx) {
		return nil
	}
	a.ensureLiveDeltaHooks()
	var err error
	if a.fastRun != nil {
		err = a.fastRun(ctx)
	} else if a.c != nil {
		_, err = a.c.RunFast(ctx)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("enkeep-memory: fast path: %v", err)
	}
	return err
}

// scheduleFast launches at most one delayed async fast run. The context is cancelled by Close and DrainBackground,
// and every launch is tracked by fastWG.
func (a *app) scheduleFast(ctx context.Context, delay time.Duration) {
	if a == nil {
		return
	}
	fctx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	if a.runClosed || a.draining || a.isDraining() || a.fastScheduled || a.fastRunning {
		a.mu.Unlock()
		cancel()
		return
	}
	a.fastScheduled = true
	a.fastCancel = cancel
	a.fastWG.Add(1)
	a.drain.activeFast.Add(1)
	a.mu.Unlock()

	go func() {
		defer a.drain.activeFast.Add(-1)
		defer a.fastWG.Done()
		defer cancel()
		defer func() {
			a.mu.Lock()
			a.fastScheduled = false
			a.fastCancel = nil
			a.mu.Unlock()
		}()
		if delay > 0 {
			t := time.NewTimer(delay)
			select {
			case <-fctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
		if fctx.Err() != nil || !a.beginFast() {
			return
		}
		defer a.endFast()
		timeout := a.fastRunTimeout
		if timeout <= 0 {
			timeout = fastRunDefaultTimeout
		}
		runCtx, stop := context.WithTimeout(fctx, timeout)
		defer stop()
		err := a.executeFast(runCtx)
		// Shutdown, drain and a hot pause cancel the parent context; they are not downstream failures and
		// must not push the next scheduled run into backoff.
		a.recordFastResult(err, fctx.Err() != nil || errors.Is(err, context.Canceled))
	}()
}

func (a *app) cancelFast() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if !a.isDraining() && !a.closing.Load() {
		a.mu.Unlock()
		return
	}
	cancel := a.fastCancel
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *app) backgroundPaused() bool {
	return a.c != nil && a.c.BackgroundPaused()
}

// SetPauseBackground toggles pause_background at runtime so an in-progress pass yields at the next safe
// checkpoint boundary and automatic scheduling suspends immediately.
func (a *app) SetPauseBackground(paused bool) {
	if a.c == nil {
		return
	}
	a.c.SetPauseBackground(paused)
}

// cfg returns a shallow copy of the active curator configuration under Curator.cfgMu.
// When a or a.c is nil, cfg returns the zero curate.Config{} (not curate.Defaults()).
// cfg never acquires a.mu, so callers already holding a.mu may call it safely (lock order: a.mu -> c.cfgMu).
func (a *app) cfg() curate.Config {
	if a == nil || a.c == nil {
		return curate.Config{}
	}
	return a.c.Config()
}

// withCurationLimit bounds background passes; fast-path contexts do not inherit it.
func (a *app) withCurationLimit(ctx context.Context) context.Context {
	a.curationLimit.SetGateConcurrency(a.cfg().CurationConcurrency)
	return model.WithGate(ctx, &a.curationLimit)
}

// UpdateConfig publishes a new runtime configuration before invalidating its dependent views.
// TestUpdateConfigFields classifies all settings, including those kept at their startup values.
func (a *app) UpdateConfig(raw json.RawMessage) error {
	if a.c == nil {
		return nil
	}
	cfg, err := parseAppConfig(raw)
	if err != nil {
		return err
	}
	var rawFields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &rawFields)
	_, hasResidentBytes := rawFields["resident_bytes"]
	var readLoc *time.Location
	if cfg.Timezone != "" {
		readLoc, err = time.LoadLocation(cfg.Timezone)
		if err != nil {
			readLoc = time.Local // same fallback as init
		}
	} else {
		readLoc = a.hubLoc
	}
	wasPaused := a.c.BackgroundPaused()
	a.c.SetPauseBackground(cfg.PauseBackground)
	a.mu.Lock()
	old := a.cfg()
	fastMinutesChanged := old.FastMinutes != cfg.FastMinutes
	if old.FastMinutes == 0 && cfg.FastMinutes > 0 {
		a.c.ArmFastNextRun()
	}
	dailyAtChanged := old.DailyAt != cfg.DailyAt
	curationConcurrencyChanged := old.CurationConcurrency != cfg.CurationConcurrency
	languageChanged := old.Language != cfg.Language
	timezoneChanged := old.Timezone != cfg.Timezone
	// Compare the resolved policy, including the default-true S6 switch, by value.
	oldPolicy, newPolicy := old.LedgerPolicy(), cfg.LedgerPolicy()
	promoteChanged := oldPolicy.StandingAutoPromoteMode != newPolicy.StandingAutoPromoteMode
	peopleChanged := old.FocusLimit() != cfg.FocusLimit() ||
		old.PeoplePortraitDualChannel != cfg.PeoplePortraitDualChannel
	overviewStatusChanged := slices.Contains(old.AutoApplyKinds, "person_card") != slices.Contains(cfg.AutoApplyKinds, "person_card")
	privacyChanged := !slices.Equal(old.PrivateKeywords, cfg.PrivateKeywords)
	ovStandingChanged := old.OverviewStanding != cfg.OverviewStanding
	standingProfileChanged := old.StandingProfile != cfg.StandingProfile
	residentBytesChanged := hasResidentBytes && old.ResidentBytes != cfg.ResidentBytes
	settleV2Changed := old.SettleV2 != cfg.SettleV2
	applicabilityMergeChanged := old.ApplicabilityMerge != cfg.ApplicabilityMerge
	claimsReadChanged := old.ClaimsReadMode() != cfg.ClaimsReadMode()
	overviewPrincipleV2Changed := old.OverviewPrincipleV2 != cfg.OverviewPrincipleV2 ||
		old.OverviewPrincipleV2Error != cfg.OverviewPrincipleV2Error
	selfcardAtlasChanged := old.SelfcardAtlas != cfg.SelfcardAtlas
	wireApplicabilityChanged := old.WireApplicability != cfg.WireApplicability
	stanceLayerChanged := old.StanceLayer != cfg.StanceLayer || old.StanceLayerMode() != cfg.StanceLayerMode()
	oldStanceV2Mode := old.EffectiveStanceV2Mode()
	newStanceV2Mode := cfg.EffectiveStanceV2Mode()
	stanceV2Changed := old.StanceV2Mode != cfg.StanceV2Mode || oldStanceV2Mode != newStanceV2Mode
	modelRouteChanged := old.ModelRoute != cfg.ModelRoute ||
		!slices.Equal(old.ModelPrimary, cfg.ModelPrimary) ||
		old.ModelLong != cfg.ModelLong ||
		old.ModelShort != cfg.ModelShort ||
		!slices.Equal(old.ModelFallback, cfg.ModelFallback) ||
		old.ModelLongAbove != cfg.ModelLongAbove ||
		old.ModelTimeout != cfg.ModelTimeout ||
		old.ModelEffort != cfg.ModelEffort
	nextKeywords := slices.Clone(cfg.PrivateKeywords)
	nextKinds := slices.Clone(cfg.AutoApplyKinds)
	nextS6 := cfg.AllowS6CorroboratedFourFacets
	if nextS6 != nil {
		v := *nextS6
		nextS6 = &v
	}
	nextHistory := cfg.HistoryLane
	nextHistory.Sources = slices.Clone(nextHistory.Sources)
	nextHistory.Windows = slices.Clone(nextHistory.Windows)
	nextHistory.PilotMonths = slices.Clone(nextHistory.PilotMonths)
	nextHistory.PilotChats = slices.Clone(nextHistory.PilotChats)
	nextPrimary := slices.Clone(cfg.ModelPrimary)
	nextFallback := slices.Clone(cfg.ModelFallback)
	nextResidentBytes := old.ResidentBytes
	if hasResidentBytes {
		nextResidentBytes = cfg.ResidentBytes
	}
	// Update all hot-reloaded fields under Curator.cfgMu with pure field assignments only;
	// slice fields are replaced wholesale (never mutated in place).
	a.c.UpdateConfig(func(cf *curate.Config) {
		cf.Timezone = cfg.Timezone
		cf.Language = cfg.Language
		cf.PrivateKeywords = nextKeywords
		cf.AutoApplyKinds = nextKinds
		cf.FocusPeopleLimit = cfg.FocusPeopleLimit
		cf.PeoplePortraitDualChannel = cfg.PeoplePortraitDualChannel
		cf.AllowS6CorroboratedFourFacets = nextS6
		cf.PauseBackground = cfg.PauseBackground
		cf.ReviewArchiveDays = cfg.ReviewArchiveDays
		cf.ReviewArchiveThrough = cfg.ReviewArchiveThrough
		cf.DailyAt = cfg.DailyAt
		cf.WeeklyAt = cfg.WeeklyAt
		cf.CurationConcurrency = cfg.CurationConcurrency
		cf.HistoryLane = nextHistory
		cf.StandingAutoPromote = cfg.StandingAutoPromote
		cf.OverviewStanding = cfg.OverviewStanding
		cf.StandingProfile = cfg.StandingProfile
		cf.ResidentBytes = nextResidentBytes
		cf.SettleV2 = cfg.SettleV2
		cf.ApplicabilityMerge = cfg.ApplicabilityMerge
		cf.ApplicabilityMergeCoercedFromConfig = cfg.ApplicabilityMergeCoercedFromConfig
		cf.ClaimsRead = cfg.ClaimsRead
		cf.OverviewPrincipleV2 = cfg.OverviewPrincipleV2
		cf.OverviewPrincipleV2Error = cfg.OverviewPrincipleV2Error
		cf.SelfcardAtlas = cfg.SelfcardAtlas
		cf.WireApplicability = cfg.WireApplicability
		cf.StanceLayer = cfg.StanceLayer
		cf.StanceV2Mode = cfg.StanceV2Mode
		cf.StanceV2 = cfg.StanceV2
		cf.ModelRoute = cfg.ModelRoute
		cf.ModelPrimary = nextPrimary
		cf.ModelLong = cfg.ModelLong
		cf.ModelShort = cfg.ModelShort
		cf.ModelFallback = nextFallback
		cf.ModelLongAbove = cfg.ModelLongAbove
		cf.ModelTimeout = cfg.ModelTimeout
		cf.ModelEffort = cfg.ModelEffort
		cf.Sources = cfg.Sources
		cf.FastIncludeAgents = cfg.FastIncludeAgents
		cf.FastMinutes = cfg.FastMinutes
		cf.IncludeMachines = cfg.IncludeMachines
		cf.ExcludeMachines = cfg.ExcludeMachines
	})
	if curationConcurrencyChanged {
		a.c.SetWorkers(cfg.CurationConcurrency)
	}
	if timezoneChanged {
		a.readLoc.Store(readLoc)
	}
	if fastMinutesChanged {
		a.fastFailures = 0
		a.fastBackoffUntil = time.Time{}
	}
	if dailyAtChanged || (wasPaused && !cfg.PauseBackground) {
		clear(a.dailyBackoff)
		// A manual pause can stop an older unfinished day after midnight. Its
		// process-local attempt marker must not survive the resume.
		// a.mu is already held here until the model-route update below.
		a.tried = slices.DeleteFunc(a.tried, isDailyTriedKey)
	}
	// Model route hot-apply: rebuild an immutable *model.Route sharing persistent routeStats and
	// swap it atomically via routeRef so in-flight calls finish on their snapshotted route while
	// the next call uses the updated settings without restarting the extension.
	if modelRouteChanged {
		dir := a.dataDir
		if dir == "" && a.c.St != nil {
			dir = a.c.St.Dir
		}
		loc := a.c.Loc
		if loc == nil {
			loc = a.hubLoc
		}
		if a.routeStats == nil && a.route != nil && a.route.Stats != nil {
			a.routeStats = a.route.Stats
		}
		nextRoute := a.buildRoute(cfg, dir, loc)
		if a.routeRef != nil {
			a.routeRef.Set(nextRoute)
		} else {
			a.routeRef = model.NewRouteRef(nextRoute)
			if h, ok := a.c.Model.(model.Hub); ok {
				h.Route = nextRoute
				h.RouteRef = a.routeRef
				a.c.Model = h
			}
		}
	}
	a.mu.Unlock()
	if applicabilityMergeChanged {
		overview.SetExitApplicabilityMerge(a.applicabilityMergeMode())
	}
	// The saved portrait consumes ledger items as of the local cutoff. People
	// exports have a separate cache, cleared by invalidateMemoryCaches.
	portraitChanged := languageChanged || timezoneChanged || oldPolicy != newPolicy ||
		applicabilityMergeChanged || claimsReadChanged
	refreshCfgChanged := portraitChanged || ovStandingChanged || overviewPrincipleV2Changed
	readChanged := refreshCfgChanged || peopleChanged || overviewStatusChanged || privacyChanged ||
		standingProfileChanged || residentBytesChanged || selfcardAtlasChanged || wireApplicabilityChanged || stanceLayerChanged
	if refreshCfgChanged {
		a.clearStartupPublishState()
		a.portraitMu.Lock()
		a.portraitRefOK = false
		if portraitChanged {
			// Keep serving the previous portrait until the publish refresh rebuilds it.
			// Dropping the pointer here leaves memory.entries without a portrait carrier
			// whenever no later state publish occurs, including read-only instances.
			a.portraitHasFP = false
			a.portraitSeq++
		}
		a.portraitMu.Unlock()
		a.ovRefreshMu.Lock()
		a.ovRefreshValid = false
		a.ovRefreshMu.Unlock()
	}
	if stanceLayerChanged {
		if a.c.St != nil && a.c.Live != nil && a.c.St.TryLock() {
			a.c.Publish()
			a.c.St.Unlock()
		}
		log.Printf("enkeep-memory: stance_layer is now %s", cfg.StanceLayerMode())
	}
	if stanceV2Changed {
		// Switching stance_v2_mode (especially off <-> shadow) never mutates
		// primary state or memory.entries caches.
		log.Printf("enkeep-memory: stance_v2_mode is now %s", newStanceV2Mode)
	}
	if readChanged {
		a.invalidateMemoryCaches("config")
	}
	if refreshCfgChanged {
		a.scheduleConfigPublishRefresh()
	}
	if modelRouteChanged {
		log.Printf("enkeep-memory: model route updated (mode=%s, primary=%d, fallback=%d)",
			cfg.ModelRoute, len(cfg.ModelPrimary), len(cfg.ModelFallback))
	}
	if promoteChanged {
		log.Printf("enkeep-memory: standing_auto_promote is now %s", a.standingPromoteMode())
	}
	if ovStandingChanged {
		log.Printf("enkeep-memory: overview_standing is now %s", a.overviewStandingMode())
	}
	if standingProfileChanged {
		log.Printf("enkeep-memory: standing_profile is now %s", a.standingProfile())
	}
	if standingProfileChanged || claimsReadChanged || residentBytesChanged {
		a.logApplicabilityProfileWarnings(a.standingProfile(), cfg, nil)
	}
	if settleV2Changed {
		log.Printf("enkeep-memory: settle_v2 is now %s", cfg.SettleV2Mode())
	}
	if applicabilityMergeChanged {
		log.Printf("enkeep-memory: applicability_merge is now %s", a.applicabilityMergeMode())
	}
	if claimsReadChanged {
		mode := cfg.ClaimsReadMode()
		log.Printf("enkeep-memory: claims_read is now %s", mode)
	}
	if overviewPrincipleV2Changed {
		mode, source, perr := a.cfg().ResolveOverviewPrincipleV2()
		if perr != nil {
			log.Printf("enkeep-memory: config error (%s): %v", source, perr)
		}
		log.Printf("enkeep-memory: overview_principle_v2 is now %s", mode)
	}
	if selfcardAtlasChanged {
		log.Printf("enkeep-memory: selfcard_atlas is now %t", cfg.SelfcardAtlasOn())
	}
	if wireApplicabilityChanged {
		enabled := cfg.WireApplicabilityOn()
		caps := a.hubCapabilities()
		active := enabled && memsrc.HubSupportsWireApplicability(caps)
		reincluded := active && memsrc.HubSupportsWireReincluded(caps)
		if active {
			if a.c != nil && a.c.Live != nil {
				if snap := a.c.Live.Snapshot(); snap != nil && snap.State != nil {
					if a.syncWirePlaceIndexProjectsSync(snap.State) {
						a.invalidateMemoryCaches("config")
					}
				}
			}
			a.scheduleWirePlacesRefresh("config.changed", false)
		} else {
			a.cancelWirePlacesRefresh()
		}
		log.Printf("enkeep-memory: wire_applicability is now %t (active=%t, reincluded=%t)",
			enabled, active, reincluded)
	}
	if cfg.PauseBackground {
		log.Printf("enkeep-memory: pause_background enabled; automatic background tasks paused")
	} else {
		log.Printf("enkeep-memory: pause_background disabled; automatic scheduling active")
	}
	return nil
}

func (a *app) scheduleTimes() (dailyAt, weeklyAt string) {
	cfg := a.cfg()
	return cfg.DailyAt, cfg.WeeklyAt
}

// hasPendingWeeklyCheckpoint reports whether an unfinished weekly-checkpoint.json exists for week (including
// the S11->S12 boundary where S11 already wrote State.Runs but S12a/S12b/S12c have not all finished yet).
func (a *app) hasPendingWeeklyCheckpoint(week string) bool {
	if a.c == nil || a.c.St == nil || a.c.St.Dir == "" {
		return false
	}
	cp, err := curate.LoadWeeklyCheckpoint(a.c.St.Dir)
	if err != nil || cp == nil {
		return false
	}
	if week != "" && cp.Week != week {
		return false
	}
	return !cp.HasCompleted(curate.StageS11AutoApplyFinalize) || !cp.HasCompleted(curate.StageS12SynthPostWeekly)
}

// hasPendingDailyCheckpoint reports whether day's daily checkpoint exists and has not completed its last stage.
func (a *app) hasPendingDailyCheckpoint(day string) bool {
	if a.c == nil || a.c.St == nil || a.c.St.Dir == "" {
		return false
	}
	pending, _ := curate.PendingDailyCheckpoint(a.c.St.Dir, day)
	return pending
}

// committedDailyCheckpointDays lists the days whose commit is done but whose stance pass was stopped.
func (a *app) committedDailyCheckpointDays() []string {
	if a.c == nil || a.c.St == nil || a.c.St.Dir == "" {
		return nil
	}
	return curate.CommittedDailyCheckpointDays(a.c.St.Dir)
}

// pendingUnfinishedDailyDays reads the durable unfinished set. Unlike the
// committed-only view this includes a pass stopped before its commit, so a
// restart or midnight does not forget it.
func (a *app) pendingUnfinishedDailyDays(now time.Time) []string {
	if a.c == nil || a.c.St == nil || a.c.St.Dir == "" {
		return nil
	}
	return curate.PendingUnfinishedDailyCheckpointDaysAt(a.c.St.Dir, curate.DefaultUnfinishedDailyMaxAgeDays, now)
}

// unfinishedCheckpointReport is computed on demand for the status page and the
// read-only rerun tool; it never takes the store lock.
func (a *app) unfinishedCheckpointReport() curate.UnfinishedCheckpointReport {
	if a.c == nil || a.c.St == nil || a.c.St.Dir == "" {
		return curate.UnfinishedCheckpointReport{Level: curate.UnfinishedCheckpointLevelOK}
	}
	now := time.Now()
	if a.c.Now != nil {
		now = a.c.Now()
	}
	if a.c.Loc != nil {
		now = now.In(a.c.Loc)
	}
	return curate.AssessUnfinishedDailyCheckpointsAt(a.c.St.Dir, now,
		curate.DefaultUnfinishedCheckpointCountLimit, curate.DefaultUnfinishedCheckpointBytesLimit)
}

// maybeLogUnfinishedCheckpointWarning emits threshold reports when the pending
// count changes immediately, and otherwise rechecks byte growth every five
// minutes. UI and tool reads compute a fresh report on demand.
func (a *app) maybeLogUnfinishedCheckpointWarning(now time.Time) {
	if a.c == nil || a.c.St == nil {
		return
	}
	pendingCount := len(a.pendingUnfinishedDailyDays(now))
	a.checkpointWarnMu.Lock()
	countChanged := !a.checkpointWarnKnown || pendingCount != a.checkpointWarnCount
	due := a.checkpointWarnAt.IsZero() || now.Sub(a.checkpointWarnAt) >= 5*time.Minute
	if !countChanged && !due {
		a.checkpointWarnMu.Unlock()
		return
	}
	a.checkpointWarnAt = now
	a.checkpointWarnCount = pendingCount
	a.checkpointWarnKnown = true
	a.checkpointWarnMu.Unlock()
	report := a.unfinishedCheckpointReport()
	if report.Level == curate.UnfinishedCheckpointLevelOK {
		return
	}
	log.Printf("enkeep-memory: unfinished daily checkpoint alert level=%s count=%d/%d bytes=%d/%d days=%s reasons=%s",
		report.Level, report.Count, report.CountLimit, report.Bytes, report.BytesLimit,
		strings.Join(report.Days, ","), strings.Join(report.Reasons, ","))
}

// historyYieldsForDailyResume reports whether a daily pass is running or an
// unfinished day is currently eligible to run. A day in failure backoff does not
// block the history lane; it yields again when the backoff expires.
func (a *app) historyYieldsForDailyResume(now time.Time) bool {
	if a.runningNow() != "" {
		return true
	}
	for _, day := range a.pendingUnfinishedDailyDays(now) {
		if !a.dailyInBackoff(day, now) {
			return true
		}
	}
	return false
}

// DrainBackground is the graceful drain helper shared by tests and legacy callers: no new
// background pass starts, active long-running passes are cancelled, and it waits until all
// managed workers and in-flight disk critical sections settle, or until ctx ends first.
func (a *app) DrainBackground(ctx context.Context) (bool, error) {
	if a == nil {
		return true, nil
	}
	waitCh := a.beginDrain("drain_background")
	if waitCh == nil {
		snap := a.drainStatusSnapshot()
		return snap.SafeToCutover, nil
	}
	select {
	case <-waitCh:
		return a.drainStatusSnapshot().SafeToCutover, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// resumeBackground lets passes start again after DrainBackground (a cutover that did not happen).
func (a *app) resumeBackground() {
	if a == nil {
		return
	}
	_, _ = a.handleDrainResume()
}

func (a *app) weeklyCheckpoint() *curate.WeeklyCheckpoint {
	if a.c == nil || a.c.St == nil || a.c.St.Dir == "" {
		return nil
	}
	cp, err := curate.LoadWeeklyCheckpoint(a.c.St.Dir)
	if err != nil {
		return nil
	}
	return cp
}

// runtimeHealth computes lock-free runtime memory, hot/cold storage sizes, and health alerts.
func (a *app) runtimeHealth() memguard.RuntimeHealth {
	sample := memguard.Sample()
	var stateBytes int64
	var evStats store.EventLogStats
	if a.c != nil && a.c.St != nil {
		stateBytes = a.c.St.StateFileBytes()
		evStats = a.c.St.EventStats()
	}
	return memguard.EvaluateHealth(sample, stateBytes, evStats.ActiveBytes, evStats.ArchiveCount, evStats.ArchiveBytes)
}

func (a *app) ensurePostWeeklyHooks() {
	if a.c == nil || a.c.PostWeekly != nil {
		return
	}
	a.c.PostWeekly = &curate.PostWeeklyHooks{
		LedgerMap:       a.runPostWeeklyLedgerMap,
		PortraitRefresh: a.runPostWeeklyPortraitRefresh,
	}
}

func (a *app) tick(ctx context.Context) {
	c := a.c
	if c == nil {
		return
	}
	backgroundPaused := a.backgroundPaused()
	if backgroundPaused && c.Config().FastMinutes <= 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.mu.Lock()
	if a.runClosed || a.draining || a.isDraining() || a.closing.Load() {
		a.mu.Unlock()
		return
	}
	tickCtx, tickCancel := context.WithCancel(ctx)
	a.tickGen++
	myTickGen := a.tickGen
	if a.tickCancels == nil {
		a.tickCancels = map[uint64]context.CancelFunc{}
	}
	a.tickCancels[myTickGen] = tickCancel
	a.drain.activeTick.Add(1)
	a.mu.Unlock()
	defer func() {
		tickCancel()
		a.mu.Lock()
		delete(a.tickCancels, myTickGen)
		a.mu.Unlock()
		a.drain.activeTick.Add(-1)
	}()

	nowFn := c.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().In(c.Loc)
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	a.maybeLogUnfinishedCheckpointWarning(now)
	// The model was unavailable to the last pass: nothing that needs it starts before the next try (State.ModelPause).
	// Read non-blockingly (TryLock else published snapshot) so schedule() never stalls RunFast during Daily/Weekly.
	if _, wait := a.modelWaitNonBlocking(nowFn()); wait {
		return
	}
	if a.isDraining() || a.closing.Load() || tickCtx.Err() != nil {
		return
	}
	a.mu.Lock()
	firstTick := !a.firstTickDone
	if firstTick {
		a.firstTickDone = true
	}
	draining := a.draining
	a.mu.Unlock()
	if draining || a.isDraining() || a.closing.Load() || tickCtx.Err() != nil {
		return
	}
	startupYield := firstTick && a.startupDailyShouldYield(now, yesterday)
	if !backgroundPaused {
		a.retryAfterPause()
	}
	// Fast-Path runs lock-free via LiveDelta / fast-seen.json and MUST NOT be blocked by Daily/Weekly/Backfill.
	if every := time.Duration(c.Config().FastMinutes) * time.Minute; every > 0 {
		a.mu.Lock()
		due := false
		if !draining && !a.draining && !a.isDraining() && !a.runClosed {
			due = a.fastDueLocked(nowFn(), every)
			if due {
				a.lastFast = nowFn()
			}
		}
		a.mu.Unlock()
		if due {
			delay := time.Duration(0)
			if startupYield {
				delay = a.fastStartupDelay
				if delay <= 0 {
					delay = fastStartupDailyYield
				}
			}
			a.scheduleFast(ctx, delay)
		}
	}
	if backgroundPaused {
		// Only the independent fast correction lane runs while paused; every primary pass stays stopped.
		return
	}
	// Only one primary pass may run at a time; return immediately while a primary pass is active so schedule()
	// never blocks on a.c.St.Lock() and keeps firing RunFast on cadence.
	if a.runningNow() != "" {
		return
	}
	if a.isDraining() || a.closing.Load() || tickCtx.Err() != nil {
		return
	}
	a.releaseProfiles(tickCtx)
	if a.isDraining() || a.closing.Load() || tickCtx.Err() != nil {
		return
	}
	// The first-run replay of the history (4.1) goes first, a day at a time, oldest first; a day that failed is
	// tried again on the next start.
	c.TryStartBackfill(now.Format("2006-01-02"))
	if a.isDraining() || a.closing.Load() || tickCtx.Err() != nil {
		return
	}
	pressureBlocked := a.hostPressureHigh(tickCtx)
	if next := a.backfillNext(); next != "" && !a.attempted("backfill@"+next) {
		if !pressureBlocked && !a.pressureHeld(tickCtx, "backfill@"+next, nowFn()) {
			a.startPass(ctx, "backfill", next)
			return
		}
		if !pressureBlocked {
			return
		}
	}
	dailyAtStr, weeklyAtStr := a.scheduleTimes()
	// One ordered daily queue: durable unfinished checkpoints, pressure-owed
	// days, and a newly due yesterday. Dedup and sort oldest first; each tick
	// starts at most one pass and start()/runMu keep execution single-flight.
	dailyAt, dailyEnabled := curate.ParseScheduleTime(dailyAtStr, now, c.Loc)
	yesterdayDue := dailyEnabled && !now.Before(dailyAt) &&
		(!a.ran("daily", yesterday) || a.hasPendingDailyCheckpoint(yesterday))
	dailySet := map[string]bool{}
	for _, day := range a.pendingUnfinishedDailyDays(now) {
		dailySet[day] = true
	}
	for _, day := range a.owedDays() {
		dailySet[day] = true
	}
	if yesterdayDue {
		dailySet[yesterday] = true
	}
	dailyDays := make([]string, 0, len(dailySet))
	for day := range dailySet {
		dailyDays = append(dailyDays, day)
	}
	slices.Sort(dailyDays)
	for _, day := range dailyDays {
		// A day that is temporarily waiting never blocks another date. The
		// queue is revisited on the next tick, and yesterday's due slot keeps
		// its old priority for weekly work only while it remains runnable.
		if pressureBlocked || a.dailyInBackoff(day, nowFn()) || a.pressureHeld(tickCtx, day, nowFn()) {
			continue
		}
		a.startPass(ctx, "daily", day)
		return
	}
	if yesterdayDue && !pressureBlocked {
		return
	}
	// The weekly pass, once due, goes before the reruns (reruns are the low-priority queue; a long
	// backfill must not hold the week's consolidation back). If weekly-checkpoint.json still exists for lastWeek
	// (e.g. crash between S11 and S12c), weeklyDone stays false even though S11 wrote Runs, guaranteeing S12 resumes.
	monday := now.AddDate(0, 0, -int((now.Weekday()+6)%7))
	lastWeek := curate.ISOWeek(monday.AddDate(0, 0, -1).Format("2006-01-02"))
	weeklyAt, weeklyEnabled := curate.ParseScheduleTime(weeklyAtStr, now, c.Loc)
	weeklyDue := weeklyEnabled && (now.Weekday() != time.Monday || !now.Before(weeklyAt))
	weeklyDone := a.ran("weekly", lastWeek) && !a.hasPendingWeeklyCheckpoint(lastWeek)
	if weeklyDue && !weeklyDone && !pressureBlocked {
		a.startPass(ctx, "weekly", lastWeek)
		return
	}
	// The periodic overview (overview_app.go): the week's cross-event synthesis once the week's pass has run, and on
	// the first Monday of a month the month's consolidation; before the report, which carries them, and the reruns.
	if weeklyDue && weeklyDone && a.overviewDue(lastWeek) && !pressureBlocked {
		a.startPass(withBackgroundCuration(ctx), kindOverview, lastWeek)
		return
	}
	if weeklyDue {
		if month := a.monthDue(monday, lastWeek); month != "" {
			if !pressureBlocked {
				a.startPass(withBackgroundCuration(ctx), kindOverviewMonth, month)
			}
			return
		}
	}
	if a.isDraining() || a.closing.Load() || tickCtx.Err() != nil {
		return
	}
	// The weekly report to the user, once the week's pass has run (weekly_report.go): not held back by reruns either.
	if err := a.weeklyTick(tickCtx, time.Now()); err != nil {
		log.Printf("enkeep-memory: weekly report: %v", err)
	}
	if a.isDraining() || a.closing.Load() || tickCtx.Err() != nil {
		return
	}
	// Merge any enkeep_rerun requests persisted while a previous pass held the lock before choosing the next day
	// (so force-queued days jump ahead before the next normal day starts).
	a.applyReruns()
	if a.isDraining() || a.closing.Load() || tickCtx.Err() != nil {
		return
	}
	// rerun_range: only completed local days are rerun, one at a time with the current daily prompt. An early daily
	// must not suppress the formal pass after the day ends. Each day runs only once per prompt.
	// The days asked for by the enkeep_rerun tool (State.RerunQueue) run the same way.
	if c.DailyInFlight() || !c.St.TryLock() {
		return
	}
	if c.DailyInFlight() {
		c.St.Unlock()
		return
	}
	days := c.RerunPlan()
	forced := slices.Clone(c.St.S.ForceReruns)
	c.St.Unlock()
	today := now.Format("2006-01-02")
	for i, day := range days {
		if day >= today {
			days = days[:i]
			break
		}
	}
	// Days queued with force (enkeep_rerun force) run first, although they carry the current prompt's marker.
	for _, day := range forced {
		if pressureBlocked || day >= today || a.attempted(day) || a.dailyInBackoff(day, nowFn()) || a.pressureHeld(tickCtx, day, nowFn()) {
			continue
		}
		a.startPass(ctx, "daily", day)
		return
	}
	for _, day := range days {
		if pressureBlocked || a.reran(day) || a.attempted(day) || a.dailyInBackoff(day, nowFn()) {
			continue
		}
		if a.pressureHeld(tickCtx, day, nowFn()) {
			continue
		}
		a.startPass(ctx, "daily", day)
		return
	}
	// After the days of rerun_range are digested with the current prompt, their judgements are filed once.
	if !pressureBlocked && len(days) > 0 && a.reran(days[len(days)-1]) && !a.synthAfterDaily(days[len(days)-1]) && !a.attempted("synth@"+days[len(days)-1]) {
		a.startPass(ctx, "synth", days[len(days)-1])
		return
	}
	if len(days) > 0 && a.reran(days[len(days)-1]) && a.synthAfterDaily(days[len(days)-1]) {
		if a.isDraining() || a.closing.Load() || tickCtx.Err() != nil {
			return
		}
		a.pruneRerunQueue()
	}
}

// pruneRerunQueue takes the days that are done out of the enkeep_rerun queue, once the planned reruns are all
// digested and filed (the synth after the last one ran). Their markers in State.Reruns stay, so asking for them
// again still skips them; enkeep_rerun_status then lists only rerun_range's days and what is still waiting.
func (a *app) pruneRerunQueue() {
	if a.isDraining() || a.closing.Load() {
		return
	}
	if a.c.DailyInFlight() {
		return // pruned on a later tick, once the daily pass committed
	}
	a.c.St.Lock()
	queue := slices.Clone(a.c.St.S.RerunQueue)
	a.c.St.Unlock()
	var done []string
	for _, d := range queue {
		if a.reran(d) {
			done = append(done, d)
		}
	}
	if len(done) == 0 {
		return
	}
	a.c.St.Lock()
	if a.c.DailyInFlight() || a.isDraining() || a.closing.Load() {
		a.c.St.Unlock()
		return // a daily pass or drain began meanwhile: pruned on a later tick
	}
	a.c.St.S.RerunQueue = slices.DeleteFunc(a.c.St.S.RerunQueue, func(d string) bool { return slices.Contains(done, d) })
	if err := a.c.St.Save(); err != nil {
		log.Printf("enkeep-memory: rerun queue: %v", err)
	}
	a.c.St.Unlock()
	if a.isDraining() || a.closing.Load() {
		return
	}
	// Days were read again: every entry's status is settled again as of today, counting only the days really
	// read (resettle after the reruns, not only at the end of the batch, so the long
	// backfill never leaves entries dormant on days still waiting); what enkeep_resettle applies. Idempotent.
	if r, err := a.c.Resettle(a.localDay(), true); err != nil {
		log.Printf("enkeep-memory: resettle after the reruns: %v", err)
	} else {
		log.Printf("enkeep-memory: resettled after the reruns: %d entr(ies) moved", r.Changed())
	}
}

// withStateNonBlocking reads the live state via TryLock when uncontended (zero staleness) and falls back
// to the lock-free published read-only snapshot when a background run holds a.c.St.Lock().
func (a *app) withStateNonBlocking(fn func(s *store.State)) bool {
	if a == nil || a.c == nil || a.c.St == nil {
		return false
	}
	// While a daily pass's transaction is open the state in memory is its uncommitted work: the published snapshot
	// is what readers see.
	if !a.c.DailyInFlight() && a.c.St.TryLock() {
		if !a.c.DailyInFlight() {
			defer a.c.St.Unlock()
			fn(a.c.St.S)
			return true
		}
		a.c.St.Unlock()
	}
	if a.c.Live != nil {
		if snap := a.c.Live.Snapshot(); snap != nil && snap.State != nil {
			fn(snap.State)
			return true
		}
	}
	return false
}

func (a *app) modelWaitNonBlocking(now time.Time) (time.Time, bool) {
	var (
		next time.Time
		wait bool
	)
	a.withStateNonBlocking(func(s *store.State) {
		p := s.ModelPause
		if p == nil {
			return
		}
		t, err := time.Parse(time.RFC3339, p.NextTry)
		if err != nil {
			return
		}
		next, wait = t, now.Before(t)
	})
	return next, wait
}

// backfillNext is the next day of the first-run replay, or "" when there is none to run.
// Uses TryLock with read-only published snapshot fallback so schedule() never blocks RunFast during Daily/Weekly.
func (a *app) backfillNext() string {
	var next string
	a.withStateNonBlocking(func(s *store.State) {
		if b := s.Backfill; b != nil && b.Finished == "" {
			next = b.Next
		}
	})
	return next
}

func (a *app) reran(day string) bool {
	a.c.St.Lock()
	marked := slices.Contains(a.c.St.S.Reruns, day+"@"+schema.DailyPrompt)
	a.c.St.Unlock()
	// A marker alone does not prove the day completed after its local day end.
	return marked && a.ran("daily", day)
}

// validDailyFinishLocked returns the finish time of a daily that really completed after its local day end.
// a.c.St must be locked by the caller.
func (a *app) validDailyFinishLocked(r *store.Run, day string) (time.Time, bool) {
	if r.Kind != "daily" || r.Period != day || r.Finished == "" || r.DryRun {
		return time.Time{}, false
	}
	started, startErr := time.Parse(time.RFC3339, r.Started)
	finished, finishErr := time.Parse(time.RFC3339, r.Finished)
	periodDay, dayErr := time.ParseInLocation("2006-01-02", day, a.c.Loc)
	if startErr != nil || finishErr != nil || dayErr != nil {
		return time.Time{}, false
	}
	if started.Before(periodDay.AddDate(0, 0, 1)) || finished.Before(started) {
		return time.Time{}, false
	}
	return finished, true
}

// synthAfterDaily reports whether a synth started after the latest valid daily for day finished.
func (a *app) synthAfterDaily(day string) bool {
	a.c.St.Lock()
	defer a.c.St.Unlock()
	var latest time.Time
	for _, r := range a.c.St.S.Runs {
		finished, ok := a.validDailyFinishLocked(r, day)
		if ok && finished.After(latest) {
			latest = finished
		}
	}
	if latest.IsZero() {
		return false
	}
	for _, r := range a.c.St.S.Runs {
		if r.Kind != "synth" || r.Period != day || r.Finished == "" || r.DryRun {
			continue
		}
		started, startErr := time.Parse(time.RFC3339, r.Started)
		finished, finishErr := time.Parse(time.RFC3339, r.Finished)
		if startErr == nil && finishErr == nil && !finished.Before(started) && !started.Before(latest) {
			return true
		}
	}
	return false
}

// triedKey is the a.tried key of a pass.
func triedKey(kind, period string) string {
	switch kind {
	case "daily":
		return period
	case "synth", "backfill", kindOverview, kindOverviewMonth, kindBacktest, kindAudit:
		return kind + "@" + period
	}
	return kind + " " + period
}

// retryAfterPause forgets, once the pause is over, that the passes the model was unavailable to were tried: the
// tick starts them again.
func (a *app) retryAfterPause() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.paused) == 0 {
		return
	}
	a.tried = slices.DeleteFunc(a.tried, func(k string) bool { return slices.Contains(a.paused, k) })
	a.paused = nil
}

// dailyBackoffState tracks consecutive non-paused daily failures for one calendar day so a failing
// daily pass backs off instead of restarting every scheduler minute (0.7.8).
type dailyBackoffState struct {
	failures       int
	refusalRetries int
	nextTry        time.Time
}

// dailyBackoffSchedule defines the cooldown after consecutive non-paused failures of the same daily
// period: 5m -> 15m -> 30m -> 60m -> 120m (capped at 2h). A successful daily completion, a daily_at
// change, unpausing background scheduling, or a process restart clears the backoff.
var dailyBackoffSchedule = []time.Duration{
	5 * time.Minute,
	15 * time.Minute,
	30 * time.Minute,
	60 * time.Minute,
	120 * time.Minute,
}

func dailyBackoffDuration(failures int) time.Duration {
	if failures <= 0 {
		return 0
	}
	idx := failures - 1
	if idx >= len(dailyBackoffSchedule) {
		idx = len(dailyBackoffSchedule) - 1
	}
	return dailyBackoffSchedule[idx]
}

func (a *app) dailyInBackoff(day string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	st, ok := a.dailyBackoff[day]
	return ok && now.Before(st.nextTry)
}

func (a *app) dailyBackoffUntil(day string) (time.Time, int, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	st, ok := a.dailyBackoff[day]
	if !ok {
		return time.Time{}, 0, false
	}
	return st.nextTry, st.failures, true
}

func (a *app) dailyRefusalRetries(day string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dailyBackoff[day].refusalRetries
}

// recordDailyFailureLocked records one scheduled daily failure under a.mu and returns (attempts, wait, nextTry).
func (a *app) recordDailyFailureLocked(day string, now time.Time, refusalRetry bool) (int, time.Duration, time.Time) {
	if a.dailyBackoff == nil {
		a.dailyBackoff = map[string]dailyBackoffState{}
	}
	now = now.In(a.c.Loc)
	cutoff := now.AddDate(0, 0, -curate.DefaultUnfinishedDailyMaxAgeDays).Format("2006-01-02")
	for k := range a.dailyBackoff {
		if k < cutoff {
			delete(a.dailyBackoff, k)
		}
	}
	st := a.dailyBackoff[day]
	st.failures++
	if refusalRetry {
		st.refusalRetries++
	}
	wait := dailyBackoffDuration(st.failures)
	st.nextTry = now.Add(wait)
	a.dailyBackoff[day] = st
	return st.failures, wait, st.nextTry
}

// clearDailyBackoffLocked resets daily failure backoff for day under a.mu.
func (a *app) clearDailyBackoffLocked(day string) {
	delete(a.dailyBackoff, day)
}

// holdDailyBackoffLocked waits the first tier without counting a failure. It
// is used when a pass made progress but left its checkpoint unfinished, such as
// a graceful Stage 6 yield. Existing failure counts are preserved.
func (a *app) holdDailyBackoffLocked(day string, now time.Time) time.Time {
	if a.dailyBackoff == nil {
		a.dailyBackoff = map[string]dailyBackoffState{}
	}
	st := a.dailyBackoff[day]
	st.nextTry = now.Add(dailyBackoffSchedule[0])
	a.dailyBackoff[day] = st
	return st.nextTry
}

func (a *app) dailyBackoffStatus(now time.Time) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.dailyBackoff) == 0 {
		return ""
	}
	var days []string
	for d, st := range a.dailyBackoff {
		if now.Before(st.nextTry) || st.failures > 0 {
			days = append(days, d)
		}
	}
	if len(days) == 0 {
		return ""
	}
	sort.Strings(days)
	parts := make([]string, 0, len(days))
	for _, d := range days {
		st := a.dailyBackoff[d]
		if now.Before(st.nextTry) {
			parts = append(parts, fmt.Sprintf("%s (failures=%d, next_try=%s)", d, st.failures, st.nextTry.UTC().Format(time.RFC3339)))
		} else {
			parts = append(parts, fmt.Sprintf("%s (failures=%d, retry_due)", d, st.failures))
		}
	}
	return "Daily failure backoff: " + strings.Join(parts, "; ") + "."
}

func (a *app) readRefusedStatus() string {
	if a == nil || a.c == nil || a.c.Live == nil {
		return ""
	}
	st := a.c.Live.ReadRefused()
	if snap := a.c.Live.Snapshot(); snap != nil && snap.Daily != nil && snap.Daily.ReadRefusedSkipped > 0 && st.DailyDay == "" {
		st.DailyDay = snap.Daily.Period
		st.DailySkipped = snap.Daily.ReadRefusedSkipped
	}
	var parts []string
	if st.DailySkipped > 0 {
		parts = append(parts, fmt.Sprintf("daily %s=%d (这些会话当天的内容不会自动补读；平台分段的内容已包含在所属对话里不丢；其他拒读需要时用 enkeep_rerun 重跑这一天)", st.DailyDay, st.DailySkipped))
	}
	if st.FastSkipped > 0 {
		parts = append(parts, fmt.Sprintf("fast %s=%d", st.FastDay, st.FastSkipped))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Read-refused skips: " + strings.Join(parts, "; ") + "."
}

// attempted says whether a daily run of the day already started since this process did: a rerun that failed is
// not retried every minute, the next start (or a change of settings) tries again.
func (a *app) attempted(day string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Contains(a.tried, day)
}

// isDailyTriedKey reports whether k is a bare day key used by a daily attempt;
// other kinds use a "kind@period" prefix.
func isDailyTriedKey(k string) bool {
	_, err := time.Parse("2006-01-02", k)
	return err == nil
}

// forcedDailyReruns returns the days explicitly queued for a forced reread.
func (a *app) forcedDailyReruns() map[string]bool {
	out := map[string]bool{}
	if a == nil || a.c == nil || a.c.St == nil {
		return out
	}
	a.withStateNonBlocking(func(s *store.State) {
		for _, day := range s.ForceReruns {
			out[day] = true
		}
	})
	return out
}

func (a *app) ran(kind, period string) bool {
	done := false
	a.withStateNonBlocking(func(s *store.State) {
		for _, r := range s.Runs {
			if r.Kind != kind || r.Period != period || r.Finished == "" || r.DryRun {
				continue
			}
			if kind == "daily" {
				if _, ok := a.validDailyFinishLocked(r, period); !ok {
					continue
				}
				done = true
				return
			}
			if kind == "synth" {
				started, startErr := time.Parse(time.RFC3339, r.Started)
				finished, finishErr := time.Parse(time.RFC3339, r.Finished)
				day, dayErr := time.ParseInLocation("2006-01-02", period, a.c.Loc)
				if startErr != nil || finishErr != nil || dayErr != nil {
					continue // an unknown time does not prove the synth completed
				}
				if finished.Before(started) || started.Before(day.AddDate(0, 0, 1)) {
					continue // an unfinished or inverted run is not the formal completion for this period
				}
			}
			done = true
			return
		}
	})
	return done
}

// startupDailyShouldYield reports whether this process's first tick has a daily pass to catch up or resume. The
// first fast-path run then waits briefly so it does not compete with Stage 1 for hub connections and memory.
func (a *app) startupDailyShouldYield(now time.Time, yesterday string) bool {
	if days := a.pendingUnfinishedDailyDays(now); len(days) > 0 {
		for _, day := range days {
			if !a.dailyInBackoff(day, now) {
				return true
			}
		}
	}
	dailyAtStr, _ := a.scheduleTimes()
	dailyAt, enabled := curate.ParseScheduleTime(dailyAtStr, now, a.c.Loc)
	if !enabled || now.Before(dailyAt) {
		return false
	}
	if a.ran("daily", yesterday) && !a.hasPendingDailyCheckpoint(yesterday) && len(a.committedDailyCheckpointDays()) == 0 {
		return false
	}
	return !a.dailyInBackoff(yesterday, now)
}

func (a *app) startPass(ctx context.Context, kind, period string) bool {
	if a.startPassForTest != nil {
		return a.startPassForTest(ctx, kind, period)
	}
	return a.start(ctx, kind, period)
}

// start runs a pass in the background; one at a time.
func (a *app) start(ctx context.Context, kind, period string) bool {
	if a.stateSplitMigrating() {
		return false
	}
	a.mu.Lock()
	if a.runClosed || a.draining || a.isDraining() || a.running != "" {
		a.mu.Unlock()
		return false
	}
	runCtx, runCancel := context.WithCancel(ctx)
	a.runGen++
	myGen := a.runGen
	a.running = kind + " " + period
	a.runCancel = runCancel
	a.runWG.Add(1)
	a.drain.activeRunKind.Store(int32(drainRunKindFrom(kind)))
	a.drain.activeRun.Add(1)
	if kind == "daily" {
		a.tried = append(a.tried, period)
	}
	if kind == "synth" {
		a.tried = append(a.tried, "synth@"+period)
	}
	if kind == "backfill" {
		a.tried = append(a.tried, "backfill@"+period)
	}
	if strings.HasPrefix(kind, kindOverview) {
		a.tried = append(a.tried, kind+"@"+period)
	}
	a.mu.Unlock()
	// A rerun (a past day read again, its synthesis, the first-run replay) is counted apart in the cost line and waits
	// behind the scheduled passes for a model turn (model.Limiter).
	nowFn := a.c.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	loc := a.c.Loc
	if loc == nil {
		loc = time.UTC
	}
	yesterday := nowFn().In(loc).AddDate(0, 0, -1).Format("2006-01-02")
	forced := a.forcedDailyReruns()[period]
	unfinished := slices.Contains(a.pendingUnfinishedDailyDays(nowFn().In(loc)), period) || slices.Contains(a.owedDays(), period)
	scheduledDaily := kind == "daily" && !a.ran("daily", period) && !forced && (period == yesterday || unfinished)
	rerun := kind == "backfill" || kind == "synth" || kind == "daily" && !scheduledDaily
	if rerun {
		runCtx = model.WithPriority(model.WithClass(runCtx, model.ClassRerun), model.PriorityLow)
	}
	runCtx = a.withCurationLimit(runCtx)
	prompt := map[string]string{"daily": schema.DailyPrompt, "backfill": schema.DailyPrompt, "weekly": schema.WeeklyPrompt, "synth": schema.SynthPrompt,
		kindOverview: overview.Prompt, kindOverviewMonth: overview.Prompt, kindBacktest: overview.Prompt, kindAudit: overview.Prompt}[kind]
	log.Printf("enkeep-memory: %s %s starts (prompt=%s ruleset=%s)", kind, period, prompt, schema.Ruleset)
	go func() {
		defer func() {
			a.drain.activeRun.Add(-1)
			a.runWG.Done()
		}()
		defer func() {
			runCancel()
			a.mu.Lock()
			if a.runGen == myGen {
				a.runCancel = nil
				a.drain.activeRunKind.Store(int32(drainRunNone))
			}
			a.mu.Unlock()
		}()
		var err error
		if kind == "backfill" {
			_, err = a.c.BackfillStep(runCtx)
		} else if kind == "daily" {
			// The day's markers and cost line are written by the pass's own commit (never by a second save after it),
			// and the shadow standing diff only follows a commit that was not stopped.
			dailyCtx := curate.WithDailyCommitHooks(runCtx, curate.DailyCommitHooks{
				PreCommit: func(day string, run *store.Run) {
					if run == nil || run.Counts["digest_replayed_prior_prompt"] == 0 {
						if key := day + "@" + schema.DailyPrompt; !slices.Contains(a.c.St.S.Reruns, key) {
							a.c.St.S.Reruns = append(a.c.St.S.Reruns, key)
						}
					}
					// A day queued with force is done once its daily run completes.
					a.c.St.S.ForceReruns = slices.DeleteFunc(a.c.St.S.ForceReruns, func(d string) bool { return d == day })
					if !rerun {
						a.costLine(day) // the day's cost line in the run log
					}
				},
				Committed: func(day string) {
					if !rerun {
						a.writeShadowStanding(day) // v0.7: the day's old/new standing diff (0 model calls)
					}
				},
			})
			var run *store.Run
			if scheduledDaily {
				run, err = a.c.RunDailyWithPriorRefusals(dailyCtx, period, false, a.dailyRefusalRetries(period))
			} else {
				run, err = a.c.RunDaily(dailyCtx, period, false)
			}
			if err == nil && run != nil && run.Counts["daily_stance_resume"] > 0 {
				// Only the stance pass of a day committed earlier ran: the day's markers and cost line were kept then.
				log.Printf("enkeep-memory: daily %s stance pass resumed from its checkpoint", period)
			}
			if errors.Is(err, context.Canceled) && !a.closingNow() {
				// Stopped by a drain while the process goes on: the state is read again from the disk.
				if rerr := a.c.RecoverStoppedDaily(); rerr != nil {
					log.Printf("enkeep-memory: daily %s: reading the state again: %v", period, rerr)
				}
			}
		} else if kind == "synth" {
			_, err = a.c.RunSynth(runCtx, period, false)
		} else if strings.HasPrefix(kind, kindOverview) {
			err = a.runOverview(runCtx, kind, period)
		} else {
			a.ensurePostWeeklyHooks()
			_, err = a.c.RunWeekly(runCtx, period, false)
		}
		rawErr := err
		checkpointPending := kind == "daily" && a.hasPendingDailyCheckpoint(period)
		finishNow := nowFn().In(loc)
		a.finishRun(func() {
			a.lastErr = ""
			if errors.Is(rawErr, context.Canceled) || errors.Is(rawErr, curate.ErrBackgroundPaused) ||
				errors.Is(rawErr, model.ErrPaused) || errors.Is(rawErr, pressure.ErrSuspended) {
				// A drain, a user pause, a model hold or host pressure did not consume
				// this day's attempt. This matters after midnight too: an older unfinished
				// formal day must not remain permanently blocked by its process-local key.
				key := triedKey(kind, period)
				a.tried = slices.DeleteFunc(a.tried, func(k string) bool { return k == key })
			}
			if errors.Is(err, curate.ErrBackgroundPaused) {
				log.Printf("enkeep-memory %s %s: paused cleanly at checkpoint boundary", kind, period)
				err = nil
			}
			if errors.Is(err, pressure.ErrSuspended) {
				// The host stayed under high pressure: not a try and not a failure; the tick runs it again later.
				a.suspendLocked(kind, period, nowFn(), scheduledDaily)
				err = nil
			} else if rawErr == nil {
				delete(a.suspended, triedKey(kind, period))
			}
			if errors.Is(err, curate.ErrModelDown) {
				a.paused = append(a.paused, triedKey(kind, period)) // tried again after the pause, not only at the next start
			}
			if errors.Is(err, model.ErrPaused) {
				// The hub held the model's connection (busy or quota): the day waits for the hold to let go and runs
				// again; not a failed run (the page says it waits, State.ModelPause).
				log.Printf("enkeep-memory %s %s: waits for the hub's hold: %v", kind, period, err)
				err = nil
			}
			if kind == "daily" {
				interrupted := errors.Is(rawErr, context.Canceled) ||
					errors.Is(rawErr, curate.ErrBackgroundPaused) ||
					errors.Is(rawErr, model.ErrPaused) ||
					errors.Is(rawErr, curate.ErrModelDown) ||
					errors.Is(rawErr, model.ErrUnavailable) ||
					errors.Is(rawErr, convsrc.ErrAway) ||
					errors.Is(rawErr, pressure.ErrSuspended)
				switch {
				case interrupted:
					// Interruption, pause, model unavailability and host pressure
					// keep their existing retry handling and never add a failure.
				case rawErr != nil && (scheduledDaily || checkpointPending):
					attempts, wait, nextTry := a.recordDailyFailureLocked(period, finishNow, errors.Is(rawErr, curate.ErrDailyReadRefusedRetry))
					a.lastErr = fmt.Sprintf("%s %s：%v（第 %d 次失败，%s 后重试）", kind, period, err, attempts, wait)
					log.Printf("enkeep-memory %s %s: %v (backoff %s, failure #%d, next try %s)", kind, period, err, wait, attempts, nextTry.In(loc).Format("15:04:05"))
					return
				case rawErr == nil && checkpointPending:
					// A graceful stop (for example the Stage 6 yield) left work
					// pending. Wait the first tier without counting a failure.
					nextTry := a.holdDailyBackoffLocked(period, finishNow)
					log.Printf("enkeep-memory %s %s: checkpoint unfinished after a clean stop; retry at %s without increasing failures",
						kind, period, nextTry.In(loc).Format("15:04:05"))
				case rawErr == nil:
					a.clearDailyBackoffLocked(period)
				}
			}
			if err != nil {
				a.lastErr = kind + " " + period + "：" + err.Error()
				log.Printf("enkeep-memory %s %s: %v", kind, period, err)
			}
		})
		if !a.isClosed() {
			a.badge()
			if a.hub != nil {
				_ = a.hub.Invalidate("enkeep-memory")
				_ = a.hub.Invalidate("enkeep-memory-today")
			}
		}
	}()
	return true
}

// currentRoute returns the active model route safely for concurrent readers.
func (a *app) currentRoute() *model.Route {
	if a == nil {
		return nil
	}
	if a.routeRef != nil {
		return a.routeRef.Get()
	}
	return a.route
}

// currentRouteSnapshot returns the active model route and its matching generation atomically.
func (a *app) currentRouteSnapshot() (*model.Route, uint64) {
	if a == nil {
		return nil, 0
	}
	if a.routeRef != nil {
		return a.routeRef.Snapshot()
	}
	return a.route, 0
}

func (a *app) buildRoute(cfg curate.Config, dir string, loc *time.Location) *model.Route {
	rt := cfg.Route()
	if rt == nil {
		return nil
	}
	if a.routeStats == nil && dir != "" {
		a.routeStats = model.OpenStats(dir, time.Now())
		a.routeStats.Loc = loc
	}
	rt.Stats = a.routeStats
	rt.Logf = func(f string, args ...any) { log.Printf(f, args...) }
	return rt
}

// costLine writes the cost of the calendar day period (in the hub's time zone), the total and the reruns' total
// into the run log, as notes of the day's daily run. The store's lock is held by the caller.
func (a *app) costLine(period string) {
	rt := a.currentRoute()
	if rt == nil || rt.Stats == nil {
		return
	}
	lines := rt.Stats.Snapshot().CostLines(period)
	for i := len(a.c.St.S.Runs) - 1; i >= 0; i-- {
		if r := a.c.St.S.Runs[i]; r.Kind == "daily" && r.Period == period && !r.DryRun {
			r.Notes = append(r.Notes, lines...)
			log.Printf("enkeep-memory: %s", strings.Join(lines, " "))
			return
		}
	}
}

// publish takes a new snapshot for the pages after the user changed something and returns whether
// the lock was free to publish immediately. A run that took the lock meanwhile takes its own when
// it ends: no waiting for it here.
func (a *app) publish() bool {
	if !a.c.St.TryLock() {
		return false
	}
	a.c.Publish()
	a.c.St.Unlock()
	return true
}

// markShown records displayed proposals' first-shown date without blocking a UI render on a running pass.
// When the store lock is free it persists synchronously; when a run holds the lock it deduplicates the ids so
// finishRun flushes them before clearing a.running; if another holder briefly owns the lock while idle, at most
// one background worker waits to flush the queue once the lock frees.
func (a *app) markShown(ids []string) {
	if len(ids) == 0 || a.readOnly || a.c == nil || a.c.St == nil {
		return
	}
	if a.c.TryMarkShown(ids) {
		return
	}
	a.mu.Lock()
	if a.pendingShown == nil {
		a.pendingShown = map[string]struct{}{}
	}
	for _, id := range ids {
		a.pendingShown[id] = struct{}{}
	}
	if a.running != "" || a.flushingShown {
		a.mu.Unlock()
		return
	}
	queued := a.takePendingShownLocked()
	a.mu.Unlock()
	if a.c.TryMarkShown(queued) {
		return
	}
	a.mu.Lock()
	for _, id := range queued {
		a.pendingShown[id] = struct{}{}
	}
	if a.running != "" || a.flushingShown || a.isDraining() || a.runClosed {
		a.mu.Unlock()
		return
	}
	a.flushingShown = true
	a.shownWG.Add(1)
	a.drain.activeShown.Add(1)
	a.mu.Unlock()
	go a.flushPendingShown()
}

func (a *app) flushPendingShown() {
	defer a.drain.activeShown.Add(-1)
	defer a.shownWG.Done()
	for {
		a.mu.Lock()
		if len(a.pendingShown) == 0 || a.running != "" || a.isDraining() || a.runClosed {
			a.flushingShown = false
			a.mu.Unlock()
			return
		}
		ids := a.takePendingShownLocked()
		a.mu.Unlock()
		a.c.MarkShown(ids)
	}
}

// finishRun flushes any proposals shown or dirty recordings queued while the run held the store lock,
// then clears a.running and applies fn under a.mu.
func (a *app) finishRun(fn func()) {
	for {
		a.mu.Lock()
		if !a.runClosed && len(a.pendingShown) > 0 && a.c != nil && a.c.St != nil {
			ids := a.takePendingShownLocked()
			a.mu.Unlock()
			a.c.MarkShown(ids)
			continue
		}
		if !a.runClosed && len(a.pendingDirtyRecordings) > 0 && a.c != nil && a.c.St != nil {
			dirty := a.takePendingDirtyLocked()
			a.mu.Unlock()
			if a.persistDirtyRecordings(dirty) {
				continue
			}
			a.mu.Lock() // a stopped daily pass left the store to be read again: the marks wait for the next run's end
		}
		a.running = ""
		if fn != nil {
			fn()
		}
		a.mu.Unlock()
		a.reclaimOrScheduleIdle("run_done")
		return
	}
}

func (a *app) takePendingShownLocked() []string {
	ids := make([]string, 0, len(a.pendingShown))
	for id := range a.pendingShown {
		ids = append(ids, id)
	}
	clear(a.pendingShown)
	return ids
}

func (a *app) takePendingDirtyLocked() map[string]string {
	out := make(map[string]string, len(a.pendingDirtyRecordings))
	for id, reason := range a.pendingDirtyRecordings {
		out[id] = reason
	}
	clear(a.pendingDirtyRecordings)
	return out
}

// markRecordingDirty records a changed recording ID in State.DirtyRecordings without blocking on a running pass.
// Only ledger/dirty-recordings.json is written: a dirty mark changes nothing memory.entries serves, so state.json is
// not rewritten and no snapshot is published. While a pass holds the store the mark is written to the sidecar at once
// (durable across a restart) and joins State.DirtyRecordings when the store frees.
func (a *app) markRecordingDirty(id, reason string) {
	id = strings.TrimSpace(id)
	if id == "" || a.readOnly || a.c == nil || a.c.St == nil {
		return
	}
	// While a daily pass's transaction is open the store's saves are fenced: the mark goes to the durable busy-time
	// file and the pending set instead, never only into memory a stopped pass may drop.
	if !a.c.DailyInFlight() && a.c.St.TryLock() {
		if a.c.DailyInFlight() {
			a.c.St.Unlock()
			a.deferDirtyRecordings(map[string]string{id: reason})
			return
		}
		curate.MarkRecordingDirty(a.c.St.S, id, reason)
		if err := a.c.St.SaveDirtyRecordingsLocked(map[string]string{id: reason}); err != nil {
			log.Printf("enkeep-memory: dirty recording save: %v", err)
		}
		a.c.St.Unlock()
		return
	}
	if err := a.c.St.MarkRecordingsDirtyDurable(map[string]string{id: reason}); err != nil {
		log.Printf("enkeep-memory: dirty recording save: %v", err)
	}
	a.mu.Lock()
	if a.pendingDirtyRecordings == nil {
		a.pendingDirtyRecordings = map[string]string{}
	}
	a.pendingDirtyRecordings[id] = reason
	if a.running != "" || a.flushingDirty {
		a.mu.Unlock()
		return
	}
	dirty := a.takePendingDirtyLocked()
	a.mu.Unlock()
	if a.tryPersistDirtyRecordings(dirty) {
		return
	}
	a.mu.Lock()
	for k, v := range dirty {
		a.pendingDirtyRecordings[k] = v
	}
	if a.running != "" || a.flushingDirty || a.isDraining() || a.runClosed {
		a.mu.Unlock()
		return
	}
	a.flushingDirty = true
	a.dirtyWG.Add(1)
	a.drain.activeDirty.Add(1)
	a.mu.Unlock()
	go a.flushPendingDirtyRecordings()
}

func (a *app) tryPersistDirtyRecordings(dirty map[string]string) bool {
	if len(dirty) == 0 || a.readOnly || a.c == nil || a.c.St == nil {
		return true
	}
	if a.c.DailyInFlight() || !a.c.St.TryLock() {
		return false // kept for after the daily pass's commit
	}
	defer a.c.St.Unlock()
	for id, reason := range dirty {
		curate.MarkRecordingDirty(a.c.St.S, id, reason)
	}
	if err := a.c.St.SaveDirtyRecordingsLocked(dirty); err != nil {
		log.Printf("enkeep-memory: dirty recordings save: %v", err)
	}
	return true
}

// persistDirtyRecordings writes dirty into the state. It reports false when a daily pass's transaction keeps the
// state off the disk: the marks then go back to the durable busy-time file and the pending set, for after the pass.
func (a *app) persistDirtyRecordings(dirty map[string]string) bool {
	if len(dirty) == 0 || a.readOnly || a.c == nil || a.c.St == nil {
		return true
	}
	a.c.St.Lock()
	if a.c.DailyInFlight() {
		a.c.St.Unlock()
		a.deferDirtyRecordings(dirty)
		return false
	}
	defer a.c.St.Unlock()
	for id, reason := range dirty {
		curate.MarkRecordingDirty(a.c.St.S, id, reason)
	}
	if err := a.c.St.SaveDirtyRecordingsLocked(dirty); err != nil {
		log.Printf("enkeep-memory: dirty recordings save: %v", err)
	}
	return true
}

// deferDirtyRecordings keeps dirty for after a daily pass: in the durable busy-time file (a restart reads it) and
// in the pending set the end of a run flushes.
func (a *app) deferDirtyRecordings(dirty map[string]string) {
	if err := a.c.St.MarkRecordingsDirtyDurable(dirty); err != nil {
		log.Printf("enkeep-memory: dirty recording save: %v", err)
	}
	a.mu.Lock()
	if a.pendingDirtyRecordings == nil {
		a.pendingDirtyRecordings = map[string]string{}
	}
	for id, reason := range dirty {
		a.pendingDirtyRecordings[id] = reason
	}
	a.mu.Unlock()
}

func (a *app) flushPendingDirtyRecordings() {
	defer a.drain.activeDirty.Add(-1)
	defer a.dirtyWG.Done()
	for {
		a.mu.Lock()
		if len(a.pendingDirtyRecordings) == 0 || a.running != "" || a.isDraining() || a.runClosed {
			a.flushingDirty = false
			a.mu.Unlock()
			return
		}
		dirty := a.takePendingDirtyLocked()
		a.mu.Unlock()
		if !a.persistDirtyRecordings(dirty) {
			a.mu.Lock()
			a.flushingDirty = false
			a.mu.Unlock()
			return
		}
	}
}

// resumePendingShownAndDirtyAfterDrain restarts deferred shown-proposal and dirty-recording
// flush workers after a drain resume if items were queued while draining.
func (a *app) resumePendingShownAndDirtyAfterDrain() {
	if a == nil || a.readOnly || a.c == nil || a.c.St == nil || a.closing.Load() {
		return
	}
	var startShown, startDirty bool
	a.mu.Lock()
	if !a.runClosed && !a.isDraining() && a.running == "" {
		if len(a.pendingShown) > 0 && !a.flushingShown {
			a.flushingShown = true
			a.shownWG.Add(1)
			a.drain.activeShown.Add(1)
			startShown = true
		}
		if len(a.pendingDirtyRecordings) > 0 && !a.flushingDirty {
			a.flushingDirty = true
			a.dirtyWG.Add(1)
			a.drain.activeDirty.Add(1)
			startDirty = true
		}
	}
	a.mu.Unlock()
	if startShown {
		go a.flushPendingShown()
	}
	if startDirty {
		go a.flushPendingDirtyRecordings()
	}
}

// badge clears the sidebar count. The redesign stopped advertising the raw pending
// total (hundreds of items created cleanup anxiety); the home page shows only the small
// high-impact set. Clearing an empty string also removes a badge written by an older
// version, so upgrade users do not keep the old number.
func (a *app) badge() {
	if a.hub == nil {
		return
	}
	_ = a.hub.Badge("enkeep-memory", "", "")
}

// event: kb.forgotten coalesces bursts in a 5-second debounce window before removing derived records;
// kb.changed is only counted (and marks recordings dirty); config.changed hot-applies scheduling switches.
func (a *app) event(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "extension.drain":
		// Deprecated compatibility delegate for legacy callers that still invoke event("extension.drain").
		// New hosts call the top-level "drain" RPC routed to Program.Drain (handleDrain).
		// Compatibility boundaries: timeout_ms > 2000 is capped at the bounded 2s initial wait window
		// (matching Program.Drain's non-blocking poll contract), and timeout_ms < 0 returns invalid_params.
		log.Printf("enkeep-memory: deprecated event extension.drain invoked; delegating to top-level drain controller")
		var p struct {
			Resume    bool   `json:"resume"`
			TimeoutMS int    `json:"timeout_ms"`
			Reason    string `json:"reason"`
		}
		if len(params) > 0 {
			_ = json.Unmarshal(params, &p)
		}
		if p.Resume {
			res, err := a.handleDrain(ctx, wire.DrainParams{Action: wire.DrainActionResume, Reason: p.Reason})
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"drained":         res.Drained,
				"resumed":         res.Resumed,
				"safe_to_cutover": res.SafeToCutover,
				"detail":          res.Detail,
			}, nil
		}
		reason := p.Reason
		if reason == "" {
			reason = "legacy_event"
		}
		res, err := a.handleDrain(ctx, wire.DrainParams{
			Action:    wire.DrainActionDrain,
			TimeoutMS: p.TimeoutMS,
			Reason:    reason,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"drained":            res.Drained,
			"safe_to_cutover":    res.SafeToCutover,
			"committing":         res.Committing,
			"estimated_drain_ms": res.EstimatedDrainMS,
			"detail":             res.Detail,
		}, nil
	case "kb.forgotten":
		doneWrite := a.beginWrite()
		defer doneWrite()
		var e wire.KBForgottenEvent
		if err := json.Unmarshal(params, &e); err != nil {
			return nil, err
		}
		a.enqueueForget(e.Source)
		return nil, nil
	case "config.changed", "extension.config.changed":
		doneWrite := a.beginWrite()
		defer doneWrite()
		var env struct {
			Config json.RawMessage `json:"config"`
		}
		if len(params) > 0 && json.Unmarshal(params, &env) == nil && len(env.Config) > 0 {
			return nil, a.UpdateConfig(env.Config)
		}
		if len(params) > 0 {
			return nil, a.UpdateConfig(params)
		}
		return nil, nil
	case "kb.changed":
		doneWrite := a.beginWrite()
		defer doneWrite()
		a.mu.Lock()
		a.changed++
		a.mu.Unlock()
		// The wire event is {kind, id, what}; decode a superset that also accepts an
		// optional source hint so future/extended payloads can filter at event time.
		var e struct {
			wire.KBChangedEvent
			Source string `json:"source"`
		}
		if len(params) > 0 && json.Unmarshal(params, &e) == nil {
			kind := strings.ToLower(strings.TrimSpace(e.Kind))
			if (kind == "recordings" || kind == "recording") && strings.TrimSpace(e.ID) != "" {
				reason := strings.TrimSpace(e.What)
				if reason == "" {
					reason = "kb.changed"
				} else {
					reason = "kb.changed:" + reason
				}
				a.markRecordingDirty(strings.TrimSpace(e.ID), reason)
			}
			if kind == "projects" || kind == "project" {
				if a.c != nil {
					// Memory-only invalidation: the project cache is a ledger sidecar and this event must not rewrite
					// the main state file.
					a.c.MarkKBProjectsDirty(e.ID)
				}
				a.scheduleWirePlacesRefresh("kb.changed:projects", true)
			}
			// History Lane discovery: durable chats message-change hint. Disabled by default and
			// fully best-effort; the watermark/fingerprint reconciliation is authoritative.
			a.noteHistoryDirty(e.KBChangedEvent, e.Source)
		}
	case hubapi.LedgerChanged:
		doneWrite := a.beginWrite()
		defer doneWrite()
		// An owner's "wrong" mark or managed rulebook update on a ledger entry: forget cached ledger reads and
		// immediately invalidate the in-memory rulebook short cache so subsequent reads reflect the Hub SSOT.
		if a.c != nil {
			a.c.LedgerChanged()
		}
		var ev struct {
			ID       string `json:"id"`
			RecordID string `json:"record_id"`
			Status   string `json:"status"`
			Rulebook string `json:"rulebook"`
			Text     string `json:"text"`
			Reason   string `json:"reason"`
		}
		if len(params) > 0 && json.Unmarshal(params, &ev) == nil {
			rb := strings.TrimSpace(ev.Rulebook)
			a.logLedgerChangedEvent(ledgerStatusClass(ev.Status), rb == "")
			if rb != "" {
				a.invalidateRulebookCache(rb)
			} else {
				a.invalidateRulebookCache("")
			}
			// Hub mark-wrong path: Hub assistant.entries.changed(status="wrong") for non-rulebook entries
			// propagates into shared lineage tombstones across local L0, ledger, and portrait + invalidates caches.
			if strings.EqualFold(strings.TrimSpace(ev.Status), "wrong") && rb == "" {
				a.handleHubMarkWrong(ctx, ev.ID, ev.RecordID, ev.Text, ev.Reason)
			}
		} else {
			statusClass := "malformed"
			if len(params) == 0 {
				statusClass = "empty"
			}
			a.logLedgerChangedEvent(statusClass, true)
			a.invalidateRulebookCache("")
		}
	}
	return nil, nil
}

// rulebookService returns the stateless managed-rulebook orchestration service backed by the Hub RPC client
// and an in-memory short read cache (never persisting local SSOT files).
func (a *app) rulebookService() *rulebook.Service {
	a.rbMu.Lock()
	defer a.rbMu.Unlock()
	if a.rb != nil {
		return a.rb
	}
	var client hubapi.RulebookClient
	if rc, ok := a.hubAPI.(hubapi.RulebookClient); ok && rc != nil {
		client = rc
	} else if a.hub != nil {
		client = &hubapi.HTTP{Call: a.hub.Call}
	}
	var mdl model.Model
	loc := a.hubLoc
	if a.c != nil {
		mdl = a.c.Model
		if a.c.Loc != nil {
			loc = a.c.Loc
		}
	}
	svc := rulebook.NewService(client, mdl, loc)
	svc.Logf = a.logf
	a.rb = svc
	return svc
}

// invalidateRulebookCache clears the in-memory rulebook read cache immediately (empty slug clears all rulebooks).
// Managed rulebook entries participate in the memory-source dedup/standing projection, so every successful
// rulebook write or hub-ledger change also drops the memory-source projections and notifies the hub.
func (a *app) hubSpaceDomainsSnapshot() map[string]string {
	if a == nil {
		return nil
	}
	a.spaceDomainsMu.RLock()
	defer a.spaceDomainsMu.RUnlock()
	if len(a.hubSpaceDomains) == 0 {
		return nil
	}
	out := make(map[string]string, len(a.hubSpaceDomains))
	for k, v := range a.hubSpaceDomains {
		out[k] = v
	}
	return out
}

func (a *app) hubSpaceDomainsFingerprint() string {
	if a == nil {
		return ""
	}
	a.spaceDomainsMu.RLock()
	fp := a.spaceDomainsFP
	a.spaceDomainsMu.RUnlock()
	return fp
}

// observeHubSpaceDomain records a Hub-resolved (space, domain) pair observed on
// a live memory RPC and immediately invalidates local projection/recall caches
// when the space's domain changes so the update takes effect on the current turn.
func (a *app) observeHubSpaceDomain(space, domain string, allowGeneral bool) bool {
	if a == nil {
		return false
	}
	sp := strings.ToLower(strings.TrimSpace(space))
	if sp == "" {
		return false
	}
	dom := memsrc.NormalizeHubSpaceDomain(domain)
	if sp == memsrc.WireDomainHealth {
		dom = memsrc.WireDomainHealth
	}
	if dom == "" || (dom == memsrc.WireDomainGeneral && !allowGeneral) {
		return false
	}
	a.spaceDomainsMu.Lock()
	if a.hubSpaceDomains[sp] == dom {
		a.spaceDomainsMu.Unlock()
		return false
	}
	if a.hubSpaceDomains == nil {
		a.hubSpaceDomains = make(map[string]string, 4)
	}
	a.hubSpaceDomains[sp] = dom
	a.spaceDomainsFP = memsrc.SpaceDomainsFingerprint(a.hubSpaceDomains)
	a.spaceDomainsMu.Unlock()
	a.invalidateMemoryCaches("space_domain")
	a.scheduleRecallIndexBuild()
	return true
}

// mergeHubSpaceDomains merges Hub-resolved space domains from assistant.conversations
// or assistant.session_places refreshes and invalidates local caches on any change.
func (a *app) mergeHubSpaceDomains(domains map[string]string) bool {
	if a == nil || len(domains) == 0 {
		return false
	}
	changed := false
	a.spaceDomainsMu.Lock()
	for rawSpace, rawDom := range domains {
		sp := strings.ToLower(strings.TrimSpace(rawSpace))
		if sp == "" {
			continue
		}
		dom := memsrc.NormalizeHubSpaceDomain(rawDom)
		if sp == memsrc.WireDomainHealth {
			dom = memsrc.WireDomainHealth
		}
		if dom == "" {
			continue
		}
		if a.hubSpaceDomains == nil {
			a.hubSpaceDomains = make(map[string]string, len(domains))
		}
		if a.hubSpaceDomains[sp] != dom {
			a.hubSpaceDomains[sp] = dom
			changed = true
		}
	}
	if changed {
		a.spaceDomainsFP = memsrc.SpaceDomainsFingerprint(a.hubSpaceDomains)
	}
	a.spaceDomainsMu.Unlock()
	if changed {
		a.invalidateMemoryCaches("space_domain")
		a.scheduleRecallIndexBuild()
	}
	return changed
}

func (a *app) invalidateRulebookCache(slug string) {
	a.rbMu.Lock()
	svc := a.rb
	a.rbMu.Unlock()
	if svc != nil {
		svc.InvalidateCache(slug)
	}
	a.invalidateMemoryCaches("rule_update")
}

// enqueueForget coalesces bursts of kb.forgotten notifications over forgetDebounce (default 5s)
// so N rapid notifications trigger one streaming ForgetSources pass instead of N full scans.
func (a *app) enqueueForget(source string) {
	source = strings.TrimSpace(source)
	if source == "" || a.readOnly || a.c == nil {
		return
	}
	a.forgetMu.Lock()
	if a.pendingForget == nil {
		a.pendingForget = map[string]struct{}{}
	}
	a.pendingForget[source] = struct{}{}
	if a.isDraining() || a.closing.Load() {
		a.forgetMu.Unlock()
		return
	}
	delay := a.forgetDebounce
	if delay <= 0 {
		delay = kbForgottenDebounceDefault
	}
	if a.forgetTimer != nil {
		a.forgetTimer.Stop()
	}
	a.forgetTimer = time.AfterFunc(delay, a.flushForgottenSources)
	a.forgetMu.Unlock()
}

func (a *app) flushForgottenSources() {
	a.forgetMu.Lock()
	if a.flushingForget || a.isDraining() || a.closing.Load() {
		// Active flusher will pick up remaining sources once its pass finishes, or drain will defer until resume.
		a.forgetTimer = nil
		a.forgetMu.Unlock()
		return
	}
	a.flushingForget = true
	a.forgetTimer = nil
	a.forgetWG.Add(1)
	a.drain.activeForget.Add(1)
	a.forgetMu.Unlock()
	defer a.drain.activeForget.Add(-1)
	defer a.forgetWG.Done()
	for {
		a.forgetMu.Lock()
		if len(a.pendingForget) == 0 || a.forgetTimer != nil || a.isDraining() || a.closing.Load() {
			a.flushingForget = false
			a.forgetMu.Unlock()
			return
		}
		srcs := make([]string, 0, len(a.pendingForget))
		for s := range a.pendingForget {
			srcs = append(srcs, s)
		}
		clear(a.pendingForget)
		cb := a.onForgetBatch
		a.forgetMu.Unlock()

		sort.Strings(srcs)
		n, err := a.c.ForgetSources(srcs)
		if err != nil {
			log.Printf("enkeep-memory: batch forget %d source(s) (%s): %v", len(srcs), strings.Join(srcs, ", "), err)
		} else {
			log.Printf("enkeep-memory: batch forgotten %d source(s) (%s), %d derived records removed", len(srcs), strings.Join(srcs, ", "), n)
		}
		if cb != nil {
			cb(srcs, n, err)
		}
	}
}

func short(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return string(r)
}

// recover replays interrupted proposal writes without holding up initialization. Curator.Recover holds the store's
// lock; individual failures are logged and left for the next recovery or proposal retry.
func (a *app) recover(ctx context.Context) {
	if err := a.c.Recover(ctx); err != nil {
		log.Printf("enkeep-memory: proposal recovery will be tried again: %v", err)
	}
}

// migrate cleans a state written before source roles, once, holding the store's lock (migrateSources). A failure is
// logged and leaves the state as it was: the next start tries again.
func (a *app) migrate(ctx context.Context) {
	st := a.c.St
	st.Lock()
	defer st.Unlock()
	sc, err := migrateSources(ctx, st, a.c.Src, time.Now())
	switch {
	case err != nil:
		log.Printf("enkeep-memory: clean of the old state not done, tried again at the next start: %v", err)
	case sc != nil:
		log.Printf("enkeep-memory: cleaned the old state: %s", cleanSummary(sc))
		a.c.Publish()
	}
}

// releaseProfiles asks the hub whether it takes person profiles (at most once a day, only while a card waits;
// curate.TryCheckProfileCapability writes nothing to anyone) and lets the waiting cards through when it does.
func (a *app) releaseProfiles(ctx context.Context) {
	if a.isDraining() || a.closing.Load() || ctx.Err() != nil {
		return
	}
	a.c.TryCheckProfileCapability(ctx)
	if a.isDraining() || a.closing.Load() || ctx.Err() != nil {
		return
	}
	if a.c.DailyInFlight() || !a.c.St.TryLock() {
		return // a run holds the state: the next tick
	}
	defer a.c.St.Unlock()
	if a.c.DailyInFlight() || a.isDraining() || a.closing.Load() || ctx.Err() != nil {
		return // a daily pass or drain began meanwhile: the next tick
	}
	if a.c.ReleaseProfiles() > 0 {
		if err := a.c.St.Save(); err != nil {
			log.Printf("enkeep-memory: release person profiles: %v", err)
		} else {
			a.c.Publish()
		}
	}
}

// ---- v0.5 sidecar holders (ledger-state.json & portrait.json) -----------------------------------------------------

func (a *app) prefLang() string {
	if a.c != nil {
		if lang := a.cfg().Language; lang != "" {
			return lang
		}
		if a.c.Lang != "" {
			return a.c.Lang
		}
	}
	return "zh-Hans"
}

func latestActiveDay(st *store.State) string {
	if st == nil || len(st.ActiveDays) == 0 {
		return ""
	}
	return st.ActiveDays[len(st.ActiveDays)-1]
}

// openLedger opens ledger-state.json beside state.json. Missing files initialize an empty state cleanly;
// unreadable files log a warning and leave the ledger off rather than blocking startup.
func (a *app) openLedger(dir string) {
	if dir == "" {
		return
	}
	h, err := ledger.Open(dir)
	if err != nil {
		log.Printf("enkeep-memory: ledger state not read, ledger off until fixed: %v", err)
		return
	}
	a.ledMu.Lock()
	a.led = h
	a.ledMu.Unlock()
}

func (a *app) ensureLedger() *ledger.Holder {
	a.ledMu.RLock()
	h := a.led
	a.ledMu.RUnlock()
	if h != nil {
		return h
	}
	if a.c != nil && a.c.St != nil && a.c.St.Dir != "" {
		a.openLedger(a.c.St.Dir)
	}
	a.ledMu.RLock()
	h = a.led
	a.ledMu.RUnlock()
	return h
}

func (a *app) ledgerHolder() *ledger.Holder {
	if a == nil {
		return nil
	}
	a.ledMu.RLock()
	h := a.led
	a.ledMu.RUnlock()
	return h
}

func (a *app) ledgerSnapshot() *ledger.State {
	h := a.ledgerHolder()
	if h == nil {
		return nil
	}
	return h.Snapshot()
}

func (a *app) reloadLedger() {
	a.reloadLedgerChanged()
}

// reloadLedgerChanged reloads ledger-state.json only when the on-disk file fingerprint
// changed. Unchanged files keep the exact existing immutable *ledger.State pointer so
// snapshot-keyed caches and singleflight coalescing remain intact.
func (a *app) reloadLedgerChanged() bool {
	h := a.ledgerHolder()
	if h == nil {
		return false
	}
	prev := h.Snapshot()
	if err := h.Reload(); err != nil {
		log.Printf("enkeep-memory: ledger reload: %v", err)
		return false
	}
	next := h.Snapshot()
	if next != prev {
		a.invalidateMemoryCaches("rule_update")
		return true
	}
	return false
}

func (a *app) ledgerPolicy() ledger.Policy {
	if a != nil && a.c != nil {
		return a.cfg().LedgerPolicy()
	}
	return ledger.DefaultPolicy()
}

// serviceAsOfDay returns the explicit as-of day (YYYY-MM-DD) for the service exit path:
// when `serve -as-of` is explicitly provided it returns that day; otherwise it returns yesterday
// (today - 1 day) in the curator's local timezone so online and offline cutoff slices share one
// explicit as-of definition without any environment variable override.
func (a *app) serviceAsOfDay() string {
	if a != nil && a.asOfDay != "" {
		return a.asOfDay
	}
	if a == nil || a.c == nil {
		return prevDay(time.Now().Format("2006-01-02"))
	}
	return prevDay(a.localDay())
}

// filterPortraitLedgerItems strips non-hot Tier 1 recall-only proposed rules
// before syncing into portrait.json so portrait claims and ProposedCount only
// reflect Tier 2/3 rules and Band 0 hot-slot winners.
func filterPortraitLedgerItems(items []entry.ResidentLedgerItem) []entry.ResidentLedgerItem {
	if len(items) == 0 {
		return items
	}
	out := make([]entry.ResidentLedgerItem, 0, len(items))
	for _, it := range items {
		if it.Status == entry.LedgerStatusProposed && !it.HotSlotEligible {
			continue
		}
		out = append(out, it)
	}
	return out
}

// ledgerResidentItems projects the ledger for portrait builds: st backs each rule's provenance
// (user quotes counted by MeetsSchemeA, scene types, high-start corrections) while non-hot
// Tier 1 recall-only proposed rules stay out of portrait.json.
func (a *app) ledgerResidentItems(st *store.State) []entry.ResidentLedgerItem {
	if ls := a.ledgerSnapshot(); ls != nil {
		return filterPortraitLedgerItems(ls.ExportResidentWithPolicy(st, a.serviceAsOfDay(), a.ledgerPolicy()))
	}
	return nil
}

// startupSidecarsFresh reports whether persisted overview-state.json and portrait.json are
// both present, at least as fresh as state.json, ledger-state.json, and (when claims_read != off)
// applicability-corrections.jsonl, and consistent with the current applicability_merge mode.
func (a *app) startupSidecarsFresh(dir string) bool {
	if a == nil || dir == "" {
		return false
	}
	pt := a.portraitLoadedSnapshot()
	if pt == nil {
		return false
	}
	wantPreserve := a.applicabilityMergeMode() == curate.ApplicabilityMergeOn
	if pt.PreserveGuardrailOrigin != wantPreserve {
		return false
	}
	ovInfo, err := os.Stat(filepath.Join(dir, overview.File))
	if err != nil {
		return false
	}
	ptInfo, err := os.Stat(filepath.Join(dir, portrait.FileName))
	if err != nil {
		return false
	}
	ovMod := ovInfo.ModTime()
	ptMod := ptInfo.ModTime()
	notOlderThan := func(path string, statFn func(string) (os.FileInfo, error)) bool {
		if statFn == nil {
			statFn = os.Stat
		}
		fi, serr := statFn(path)
		if serr != nil {
			return errors.Is(serr, os.ErrNotExist)
		}
		m := fi.ModTime()
		return !ovMod.Before(m) && !ptMod.Before(m)
	}
	if !notOlderThan(filepath.Join(dir, "state.json"), nil) {
		return false
	}
	if !notOlderThan(filepath.Join(dir, ledger.File), nil) {
		return false
	}
	if a.claimsReadMode() != curate.ClaimsReadOff {
		if !notOlderThan(filepath.Join(dir, store.ApplicabilityCorrectionsFile), a.statCorrectionLog) {
			return false
		}
	}
	return true
}

// seedPortraitAtStart writes a first deterministic portrait.json at start-up when none exists yet. Only a missing
// file is seeded: an existing one (a model portrait above all) is never rebuilt here, and an unreadable one is left
// for the owner rather than overwritten.
func (a *app) seedPortraitAtStart(st *store.State, dir string) {
	if st == nil || a.portraitLoadedSnapshot() != nil || len(st.Entries) == 0 || portrait.Exists(dir) {
		return
	}
	pt := portrait.Build(st, portrait.BuildOptions{
		Now:                time.Now(),
		Lang:               a.prefLang(),
		DataThrough:        latestActiveDay(st),
		LedgerItems:        a.ledgerResidentItems(st),
		RejectedLineages:   a.sharedRejectedLineages(),
		ApplicabilityMerge: a.applicabilityMergeMode(),
	})
	if pt.ConfirmedCount > 0 || pt.ProposedCount > 0 || pt.SensitiveCount > 0 || pt.BioOverview != "" {
		if err := a.saveAndSetPortrait(dir, pt, true); err != nil {
			a.setPortrait(pt)
		}
	}
}

// saveAndSetPortrait serializes saving portrait.json via SaveBytes with building its verified
// post-rename FileFingerprint and swapping portraitSnap under portraitIOMu so concurrent reloads
// cannot clobber a newer write or bind a mismatched fingerprint.
func (a *app) saveAndSetPortrait(dir string, pt *portrait.Portrait, notify bool, background ...bool) error {
	if a == nil || pt == nil {
		return nil
	}
	a.portraitIOMu.Lock()
	var fp store.FileFingerprint
	hasFP := false
	if dir != "" {
		raw, dev, ino, err := portrait.SaveBytes(dir, pt)
		if err != nil {
			a.portraitIOMu.Unlock()
			return err
		}
		fp = store.StatFingerprintWithHashAndIdentity(filepath.Join(dir, portrait.FileName), raw, dev, ino)
		hasFP = fp.Exists
		if serr := portrait.RecordShadowSnapshot(dir, pt, time.Now()); serr != nil {
			log.Printf("enkeep-memory: portrait shadow snapshot not written: %v", serr)
		}
	}
	a.swapPortraitLocked(pt, dir, fp, hasFP)
	a.portraitIOMu.Unlock()
	a.notePortraitMemoryChange(notify, len(background) > 0 && background[0])
	return nil
}

func (a *app) notePortraitMemoryChange(notify, background bool) {
	if background {
		a.servedChanged(false, "portrait")
	} else if notify {
		a.invalidateMemoryCaches("portrait")
	} else {
		a.servedChanged(true, "local")
	}
}

// commitRefreshedPortrait commits the result of an out-of-lock portrait.RefreshWithFingerprint
// (such as a model-assisted refresh) under portraitIOMu, verifying that a saved file was not
// already superseded on disk by a newer concurrent edit before swapping portraitSnap.
func (a *app) commitRefreshedPortrait(dir string, pt *portrait.Portrait, fp store.FileFingerprint, saved bool, notify bool, background ...bool) {
	if a == nil || pt == nil {
		return
	}
	a.portraitIOMu.Lock()
	swapped := false
	if saved {
		if dir != "" && fp.Exists && (fp.Dev != 0 || fp.Ino != 0) {
			fi, err := os.Stat(filepath.Join(dir, portrait.FileName))
			if err != nil {
				a.portraitIOMu.Unlock()
				return
			}
			dev, ino := store.StatIdentity(fi)
			if dev != fp.Dev || ino != fp.Ino || fi.Size() != fp.Size {
				// Disk moved to a newer file while the refresh ran; do not overwrite the newer state.
				a.portraitIOMu.Unlock()
				return
			}
		}
		a.swapPortraitLocked(pt, dir, fp, fp.Exists)
		swapped = true
	} else {
		a.portraitMu.Lock()
		if a.portraitSnap == nil {
			a.portraitSnap = pt
			a.portraitSeq++
			a.portraitRefOK = false
			if fp.Exists && dir != "" {
				a.portraitDiskFP = fp
				a.portraitHasFP = true
				a.portraitDir = dir
			}
			swapped = true
		}
		a.portraitMu.Unlock()
	}
	a.portraitIOMu.Unlock()
	if !swapped {
		return
	}
	a.notePortraitMemoryChange(notify, len(background) > 0 && background[0])
}

// openPortrait loads portrait.json beside state.json if it exists and records its disk fingerprint.
// Missing files are not an error. Serialized under portraitIOMu with portraitSeq CAS so concurrent
// writes or UpdateConfig resets can never be overwritten by an older disk read.
func (a *app) openPortrait(dir string) {
	if dir == "" {
		return
	}
	path := filepath.Join(dir, portrait.FileName)
	a.portraitIOMu.Lock()
	a.portraitMu.RLock()
	startSeq := a.portraitSeq
	hasFP := a.portraitHasFP && a.portraitDir == dir
	prevFP := a.portraitDiskFP
	a.portraitMu.RUnlock()

	if hasFP {
		changed, raw, nextFP, err := store.CheckFileChanged(path, prevFP)
		if err != nil {
			a.portraitIOMu.Unlock()
			log.Printf("enkeep-memory: portrait state not read: %v", err)
			return
		}
		if !changed {
			a.portraitMu.Lock()
			if a.portraitSeq == startSeq && a.portraitDir == dir && a.portraitDiskFP == prevFP {
				a.portraitDiskFP = nextFP
			}
			a.portraitMu.Unlock()
			a.portraitIOMu.Unlock()
			return
		}
		if !nextFP.Exists {
			committed := a.commitPortraitIfSeqLocked(startSeq, nil, dir, nextFP, true)
			a.portraitIOMu.Unlock()
			if committed {
				a.invalidateMemoryCaches("portrait")
			}
			return
		}
		pt, perr := portrait.ParseBytes(raw)
		if perr != nil {
			a.portraitIOMu.Unlock()
			log.Printf("enkeep-memory: portrait state not read: %v", perr)
			return
		}
		committed := a.commitPortraitIfSeqLocked(startSeq, pt, dir, nextFP, true)
		a.portraitIOMu.Unlock()
		if committed {
			a.invalidateMemoryCaches("portrait")
		}
		return
	}

	raw, fp, err := store.ReadFileWithFingerprint(path)
	if err != nil {
		a.portraitIOMu.Unlock()
		log.Printf("enkeep-memory: portrait state not read: %v", err)
		return
	}
	if !fp.Exists {
		a.portraitMu.Lock()
		if a.portraitSeq == startSeq {
			a.portraitDiskFP = fp
			a.portraitHasFP = true
			a.portraitDir = dir
		}
		a.portraitMu.Unlock()
		a.portraitIOMu.Unlock()
		return
	}
	pt, perr := portrait.ParseBytes(raw)
	if perr != nil {
		a.portraitIOMu.Unlock()
		log.Printf("enkeep-memory: portrait state not read: %v", perr)
		return
	}
	committed := a.commitPortraitIfSeqLocked(startSeq, pt, dir, fp, true)
	a.portraitIOMu.Unlock()
	if committed {
		a.invalidateMemoryCaches("portrait")
	}
}

// reloadPortraitFromDisk checks portrait.json against the last recorded disk fingerprint and
// refreshes portraitSnap only when the file on disk actually changed (including creation,
// deletion, atomic rename, or same-second overwrite). Unchanged files keep the exact pointer.
// Serialized under portraitIOMu with portraitSeq CAS so concurrent writes or UpdateConfig resets
// cannot suffer lost updates.
func (a *app) reloadPortraitFromDisk(dir string) bool {
	if a == nil || dir == "" {
		return false
	}
	a.portraitIOMu.Lock()
	changed := a.reloadPortraitFromDiskLocked(dir)
	a.portraitIOMu.Unlock()
	if changed {
		a.invalidateMemoryCaches("portrait")
	}
	return changed
}

// reloadPortraitFromDiskLocked performs the fingerprinted disk check and snapshot swap while
// the caller holds a.portraitIOMu. Callers must notify memory caches after unlocking portraitIOMu
// when it returns true.
func (a *app) reloadPortraitFromDiskLocked(dir string) bool {
	if a == nil || dir == "" {
		return false
	}
	path := filepath.Join(dir, portrait.FileName)
	a.portraitMu.RLock()
	startSeq := a.portraitSeq
	hasFP := a.portraitHasFP && a.portraitDir == dir
	prevFP := a.portraitDiskFP
	a.portraitMu.RUnlock()

	if hasFP {
		changed, raw, nextFP, err := store.CheckFileChanged(path, prevFP)
		if err != nil {
			log.Printf("enkeep-memory: portrait reload: %v", err)
			return false
		}
		if !changed {
			a.portraitMu.Lock()
			if a.portraitSeq == startSeq && a.portraitDir == dir && a.portraitDiskFP == prevFP {
				a.portraitDiskFP = nextFP
			}
			a.portraitMu.Unlock()
			return false
		}
		if !nextFP.Exists {
			return a.commitPortraitIfSeqLocked(startSeq, nil, dir, nextFP, true)
		}
		pt, perr := portrait.ParseBytes(raw)
		if perr != nil {
			log.Printf("enkeep-memory: portrait reload: %v", perr)
			return false
		}
		return a.commitPortraitIfSeqLocked(startSeq, pt, dir, nextFP, true)
	}

	raw, fp, err := store.ReadFileWithFingerprint(path)
	if err != nil {
		log.Printf("enkeep-memory: portrait reload: %v", err)
		return false
	}
	if !fp.Exists {
		a.portraitMu.Lock()
		if a.portraitSeq == startSeq {
			a.portraitDiskFP = fp
			a.portraitHasFP = true
			a.portraitDir = dir
		}
		a.portraitMu.Unlock()
		return false
	}
	pt, perr := portrait.ParseBytes(raw)
	if perr != nil {
		log.Printf("enkeep-memory: portrait reload: %v", perr)
		return false
	}
	return a.commitPortraitIfSeqLocked(startSeq, pt, dir, fp, true)
}

func (a *app) portraitLoadedSnapshot() *portrait.Portrait {
	a.portraitMu.RLock()
	defer a.portraitMu.RUnlock()
	return a.portraitSnap
}

// setPortrait replaces the cached portrait and notifies the hub after a standalone durable portrait refresh.
func (a *app) setPortrait(pt *portrait.Portrait) {
	a.setPortraitLocal(pt)
	a.notifyMemoryChanged("portrait")
}

// setPortraitLocal swaps the portrait snapshot and drops local memory projections without notifying the hub.
// It is used inside multi-store mark-wrong/restore transactions whose outer commit sends one notification,
// and never performs an unserialized second disk read that could mismatch pointer and fingerprint.
func (a *app) setPortraitLocal(pt *portrait.Portrait) {
	a.portraitIOMu.Lock()
	a.swapPortraitLocked(pt, "", store.FileFingerprint{}, false)
	a.portraitIOMu.Unlock()
	a.servedChanged(true, "local")
}

func (a *app) swapPortraitLocked(pt *portrait.Portrait, dir string, fp store.FileFingerprint, hasFP bool) {
	a.portraitMu.Lock()
	a.portraitSnap = pt
	a.portraitSeq++
	a.portraitRefOK = false
	if hasFP && dir != "" {
		a.portraitDiskFP = fp
		a.portraitHasFP = true
		a.portraitDir = dir
	} else {
		a.portraitDiskFP = store.FileFingerprint{}
		a.portraitHasFP = false
		a.portraitDir = ""
	}
	a.portraitMu.Unlock()
}

func (a *app) commitPortraitIfSeqLocked(startSeq uint64, pt *portrait.Portrait, dir string, fp store.FileFingerprint, hasFP bool) bool {
	a.portraitMu.Lock()
	defer a.portraitMu.Unlock()
	if a.portraitSeq != startSeq {
		return false
	}
	a.portraitSnap = pt
	a.portraitSeq++
	a.portraitRefOK = false
	if hasFP && dir != "" {
		a.portraitDiskFP = fp
		a.portraitHasFP = true
		a.portraitDir = dir
	} else {
		a.portraitDiskFP = store.FileFingerprint{}
		a.portraitHasFP = false
		a.portraitDir = ""
	}
	return true
}

// applicabilityMergeOnFolded counts the times the app read applicability_merge
// on (configuration or environment) and ran it as shadow; the warning is
// logged once per process.
var (
	applicabilityMergeOnFolded     atomic.Int64
	applicabilityMergeOnFoldedWarn sync.Once
)

func noteApplicabilityMergeOnFolded() {
	applicabilityMergeOnFolded.Add(1)
	applicabilityMergeOnFoldedWarn.Do(func() {
		log.Printf("enkeep-memory: applicability_merge=on (config) is not available yet; running shadow")
	})
}

// parseAppConfig parses raw extension configuration and folds any configured
// applicability_merge="on" to "shadow" in one shared place so app.init,
// app.UpdateConfig, and app-layer tests all exercise the exact same clamping
// path.
func parseAppConfig(raw json.RawMessage) (curate.Config, error) {
	cfg, err := curate.ParseConfig(raw)
	if err != nil {
		return curate.Config{}, err
	}
	cfg.ApplicabilityMerge, cfg.ApplicabilityMergeCoercedFromConfig = foldConfiguredApplicabilityMergeWithFlag(cfg.ApplicabilityMerge)
	if cfg.OverviewPrincipleV2Error != "" {
		log.Printf("enkeep-memory: config error: %s", cfg.OverviewPrincipleV2Error)
	}
	return cfg, nil
}

func foldConfiguredApplicabilityMergeWithFlag(raw string) (mode string, coerced bool) {
	if curate.NormalizeApplicabilityMerge(raw) != curate.ApplicabilityMergeOn {
		return raw, false
	}
	noteApplicabilityMergeOnFolded()
	return curate.ApplicabilityMergeShadow, true
}

// foldConfiguredApplicabilityMerge runs a configured applicability_merge on as
// shadow; any other value is kept as given.
func foldConfiguredApplicabilityMerge(raw string) string {
	mode, _ := foldConfiguredApplicabilityMergeWithFlag(raw)
	return mode
}

// applicabilityMergeMode is the applicability_merge the app runs. on is not
// open yet: the configured value was folded when it was parsed, and an on from
// the environment is folded here too, so every package the app hands this
// mode to gets shadow.
func (a *app) applicabilityMergeMode() string {
	mode := a.cfg().ApplicabilityMergeMode()
	if mode == curate.ApplicabilityMergeOn {
		noteApplicabilityMergeOnFolded()
		return curate.ApplicabilityMergeShadow
	}
	return mode
}

// claimsReadMode resolves the effective claims_read mode ($ENKEEP_CLAIMS_READ >
// saved configuration > "off") through the Config accessor guard.
func (a *app) claimsReadMode() string {
	if a == nil || a.c == nil {
		return curate.NormalizeClaimsRead(os.Getenv(curate.ClaimsReadEnv))
	}
	return a.cfg().ClaimsReadMode()
}

// overviewPrincipleV2Mode resolves the effective overview_principle_v2 mode
// ("off" | "shadow") through the Config accessor guard. Invalid values (including
// "on") fall back to "off" and log a configuration error.
func (a *app) overviewPrincipleV2Mode() string {
	var cfg curate.Config
	if a != nil && a.c != nil {
		cfg = a.cfg()
	}
	mode, source, err := cfg.ResolveOverviewPrincipleV2()
	if err != nil && source == "env" {
		log.Printf("enkeep-memory: config error (env %s): %v", curate.OverviewPrincipleV2Env, err)
	}
	return mode
}

// portraitSnapshot returns the cached portrait.json snapshot or builds a deterministic in-memory view without blocking.
func (a *app) portraitSnapshot(st *store.State) *portrait.Portrait {
	if pt := a.portraitLoadedSnapshot(); pt != nil {
		return pt
	}
	return portrait.Build(st, portrait.BuildOptions{
		Now:                time.Now(),
		Lang:               a.prefLang(),
		DataThrough:        latestActiveDay(st),
		LedgerItems:        a.ledgerResidentItems(st),
		RejectedLineages:   a.sharedRejectedLineages(),
		ApplicabilityMerge: a.applicabilityMergeMode(),
	})
}

// portraitRefreshLight refreshes portrait.json deterministically (0 LLM) on snapshot publish, preserving user edits
// and decisions. Skips writing when a brand-new state has no entries or ledger rules yet.
func (a *app) portraitRefreshLight(st *store.State) {
	a.portraitRefreshLightCore(st, true)
}

func (a *app) portraitRefreshLightCore(st *store.State, checkDisk bool, background ...bool) {
	if a.readOnly || st == nil || a.c == nil || a.c.St == nil || a.c.St.Dir == "" {
		return
	}
	dir := a.c.St.Dir
	a.portraitIOMu.Lock()
	reloaded := false
	if checkDisk {
		reloaded = a.reloadPortraitFromDiskLocked(dir)
	}
	pol := a.ledgerPolicy()
	lang := a.prefLang()
	appMerge := a.applicabilityMergeMode()
	asOfDay := a.serviceAsOfDay()
	liveGen := a.liveDeltaGen()
	ledSnap := a.ledgerSnapshot()
	recallTier1 := ledger.RecallTier1Enabled()

	a.portraitMu.RLock()
	startSeq := a.portraitSeq
	prev := a.portraitSnap
	refKey := portraitLightRefreshKey{
		st:           st,
		led:          ledSnap,
		pt:           prev,
		lang:         lang,
		appMerge:     appMerge,
		asOfDay:      asOfDay,
		promoteMode:  pol.StandingAutoPromoteMode,
		s6FourFacets: pol.AllowS6CorroboratedFourFacets,
		recallTier1:  recallTier1,
		liveDeltaGen: liveGen,
	}
	skip := st.IsProjection() && a.portraitRefOK && a.portraitRefKey == refKey
	a.portraitMu.RUnlock()
	if skip {
		a.portraitIOMu.Unlock()
		if reloaded {
			a.invalidateMemoryCaches("portrait")
		}
		return
	}

	var ledItems []entry.ResidentLedgerItem
	if ledSnap != nil {
		ledItems = filterPortraitLedgerItems(ledSnap.ExportResidentWithPolicy(st, asOfDay, pol))
	}
	if len(st.Entries) == 0 && len(ledItems) == 0 && prev == nil {
		a.portraitIOMu.Unlock()
		if reloaded {
			a.invalidateMemoryCaches("portrait")
		}
		return
	}
	pt, nextFP, saved, err := portrait.RefreshWithFingerprint(context.Background(), st, dir, portrait.RefreshOptions{
		Lang:               lang,
		DataThrough:        latestActiveDay(st),
		LedgerItems:        ledItems,
		RejectedLineages:   a.sharedRejectedLineages(),
		SkipModel:          true,
		ApplicabilityMerge: appMerge,
	})
	if err != nil {
		a.portraitIOMu.Unlock()
		if reloaded {
			a.invalidateMemoryCaches("portrait")
		}
		log.Printf("enkeep-memory: portrait light refresh: %v", err)
		return
	}

	notify := reloaded
	notifyMemory := func() {
		if len(background) > 0 && background[0] && !reloaded && !checkDisk {
			a.servedChanged(false, "portrait")
		} else {
			a.invalidateMemoryCaches("portrait")
		}
	}
	if pt != nil {
		if saved {
			if a.commitPortraitIfSeqLocked(startSeq, pt, dir, nextFP, nextFP.Exists) {
				notify = true
			}
			a.portraitIOMu.Unlock()
			if notify {
				notifyMemory()
			}
			return
		}
		if prev == nil {
			if a.commitPortraitIfSeqLocked(startSeq, pt, dir, nextFP, nextFP.Exists) {
				notify = true
			}
			a.portraitIOMu.Unlock()
			if notify {
				notifyMemory()
			}
			return
		}
		if nextFP.Exists {
			a.portraitMu.Lock()
			if a.portraitSeq == startSeq && a.portraitSnap == prev {
				a.portraitDiskFP = nextFP
				a.portraitHasFP = true
				a.portraitDir = dir
			}
			a.portraitMu.Unlock()
		}
	}
	if st.IsProjection() {
		a.portraitMu.Lock()
		if a.portraitSeq == startSeq && a.portraitSnap == prev {
			a.portraitRefKey = refKey
			a.portraitRefOK = true
		}
		a.portraitMu.Unlock()
	}
	a.portraitIOMu.Unlock()
	if notify {
		notifyMemory()
	}
}

// runLedgerMap executes ledger.Map on a read-only CoW snapshot so no model call holds the store lock and
// no full State.Clone() is allocated, then persists ledger-state.json and syncs LinkedRefs + Tier 2 ledger
// proposals back to state.json via CoW MutateEntry under a short lock.
func (a *app) runLedgerMap(ctx context.Context, asOfDay string, skipModel bool, force bool) (*ledger.MapResult, error) {
	if a.c == nil || a.c.St == nil {
		return nil, errors.New("curator not ready")
	}
	if a.c.DailyInFlight() {
		// The daily pass keeps its own ledger-state.json and the state off the disk until its commit: a map now
		// would be overwritten by it (or lost with a stop).
		return nil, curate.ErrBusy
	}
	h := a.ensureLedger()
	if h == nil {
		return nil, errors.New("ledger unavailable")
	}
	_ = h.Reload()
	snap, err := a.snapshotState()
	if err != nil {
		a.c.St.Lock()
		snap = a.c.St.ReadProjection(time.Now())
		a.c.St.Unlock()
	}
	startLedger := h.Snapshot()
	ls := startLedger.Clone()
	var m model.Model
	if !skipModel {
		m = a.c.Model
	}
	pol := a.ledgerPolicy()
	res, err := ledger.Map(ctx, snap, ls, ledger.MapOptions{
		Model:              m,
		Tier:               model.Medium,
		Lang:               a.prefLang(),
		Now:                a.c.Now,
		AsOfDay:            asOfDay,
		Force:              force,
		ReadOnlyEntries:    true,
		Policy:             &pol,
		Logf:               a.logf,
		ApplicabilityMerge: a.applicabilityMergeMode(),
		StateDir:           a.c.St.Dir,
	})
	if err != nil {
		return res, err
	}
	if res == nil || res.SkippedUnchanged {
		return res, nil
	}
	if a.c.DailyInFlight() {
		return res, curate.ErrBusy // a daily pass began meanwhile: its commit would write over this map
	}
	if uerr := h.Update(func(cur *ledger.State) (bool, error) {
		if h.Snapshot() != startLedger {
			return false, curate.ErrBusy
		}
		*cur = *ls
		return true, nil
	}); uerr != nil {
		return res, uerr
	}
	if !a.readOnly {
		a.c.St.Lock()
		if a.c.DailyInFlight() {
			a.c.St.Unlock()
			return res, curate.ErrBusy // the links are made again by the next map
		}
		changed := false
		linked := make([]string, 0, len(res.LinkedRefs))
		for id := range res.LinkedRefs {
			linked = append(linked, id)
		}
		if cerr := a.c.St.EnsureColdFor(linked...); cerr != nil {
			log.Printf("enkeep-memory: ledger map sync: cold tier: %v", cerr)
		}
		for id, ref := range res.LinkedRefs {
			if ref == "" {
				continue
			}
			if live := a.c.St.S.Entries[id]; live != nil && live.LedgerRef != ref {
				live = a.c.St.MutateEntry(id)
				live.LedgerRef = ref
				changed = true
			}
		}
		for id, sug := range res.Suggestions {
			live := a.c.St.S.Entries[id]
			if live == nil {
				continue
			}
			if old := live.MapSuggestion; old == nil || *old != sug {
				live = a.c.St.MutateEntry(id)
				cp := sug
				live.MapSuggestion = &cp
				changed = true
			}
		}
		if len(res.Proposals) > 0 && a.c.ProposeLedgerActions(res.Proposals) > 0 {
			changed = true
		}
		if changed {
			if serr := a.c.St.Save(); serr != nil {
				log.Printf("enkeep-memory: ledger map sync save: %v", serr)
			}
			a.c.Publish()
		}
		a.c.St.Unlock()
	}
	// The ledger holder was saved above even when no L0 LinkedRef/proposal changed, so its standing/dedup
	// projection still needs a memory-source invalidation and hub refresh.
	a.invalidateMemoryCaches("rule_update")
	return res, nil
}

// runPostWeeklyLedgerMap executes S12b_ledger_map inside RunWeekly under weekly-checkpoint.json protection.
func (a *app) runPostWeeklyLedgerMap(ctx context.Context, asOfDay string) error {
	if a.readOnly || a.c == nil || a.c.St == nil || a.c.St.Dir == "" {
		return nil
	}
	if a.backfillNext() != "" {
		return nil
	}
	res, err := a.runLedgerMap(ctx, asOfDay, false, false)
	if err != nil {
		log.Printf("enkeep-memory: weekly ledger map: %v", err)
		return err
	}
	if res != nil && !res.SkippedUnchanged {
		log.Printf("enkeep-memory: weekly ledger map: candidates=%d created=%d attached=%d merged=%d compacted=%d refused=%d",
			res.Candidates, res.Created, res.Attached, res.Merged, res.Compacted, res.Refused)
	}
	return nil
}

// runPostWeeklyPortraitRefresh executes S12c_portrait_refresh inside RunWeekly under weekly-checkpoint.json protection.
func (a *app) runPostWeeklyPortraitRefresh(ctx context.Context, asOfDay string) error {
	if a.readOnly || a.c == nil || a.c.St == nil || a.c.St.Dir == "" {
		return nil
	}
	if a.backfillNext() != "" {
		return nil
	}
	st, err := a.snapshotState()
	if err != nil {
		a.c.St.Lock()
		st = a.c.St.ReadProjection(time.Now())
		a.c.St.Unlock()
	}
	pt, fp, saved, err := portrait.RefreshWithFingerprint(ctx, st, a.c.St.Dir, portrait.RefreshOptions{
		Model:              a.c.Model,
		Tier:               model.Medium,
		Lang:               a.prefLang(),
		DataThrough:        asOfDay,
		LedgerItems:        a.ledgerResidentItems(st),
		RejectedLineages:   a.sharedRejectedLineages(),
		Now:                a.c.Now,
		Logf:               a.logf,
		ApplicabilityMerge: a.applicabilityMergeMode(),
	})
	if err != nil {
		log.Printf("enkeep-memory: weekly portrait refresh: %v", err)
		return err
	}
	if pt != nil {
		a.commitRefreshedPortrait(a.c.St.Dir, pt, fp, saved, true)
	}
	return nil
}

// runV05PostWeekly runs ledger.Map and model-assisted portrait.Refresh after the weekly curation + synth passes.
func (a *app) runV05PostWeekly(ctx context.Context, asOfDay string) {
	_ = a.runPostWeeklyLedgerMap(ctx, asOfDay)
	_ = a.runPostWeeklyPortraitRefresh(ctx, asOfDay)
}

// --- Shared Lineage Tombstone Writebacks (UI/Marks/Tool/Hub) & Collateral Observability ---

type lineageSpec struct {
	LedgerRef   string
	EvidenceIDs []string
	Text        string
	OriginID    string
}

type tombstoneHealthSummary struct {
	TombstoneCount     int
	CollateralCount    int
	CollateralRuleIDs  []string
	CollateralClaimIDs []string
}

func stripMemoryIDPrefix(id string) string {
	id = strings.TrimSpace(id)
	for _, pre := range []string{"memory-extension:", "id:", "pt:", "led:", "st:", "ov:", "graph:", "ledger:", "portrait:"} {
		id = strings.TrimPrefix(id, pre)
	}
	return strings.TrimSpace(id)
}

func isLedgerRuleIDStr(id string) bool {
	s := strings.TrimSpace(id)
	return strings.HasPrefix(s, "lr-") || strings.HasPrefix(s, "lg-") || strings.HasPrefix(s, "lp-")
}

// sharedRejectedLineages returns the merged read-only slice of shared lineage tombstones across ledger,
// portrait, and any un-drained LiveDelta tombstones/restores.
func (a *app) sharedRejectedLineages() []entry.LineageTombstone {
	var out []entry.LineageTombstone
	if ls := a.ledgerSnapshot(); ls != nil && len(ls.RejectedLineages) > 0 {
		out = append(out, ls.RejectedLineages...)
	}
	if pt := a.portraitLoadedSnapshot(); pt != nil && len(pt.RejectedLineages) > 0 {
		out = append(out, pt.RejectedLineages...)
	}
	if a.c != nil && a.c.St != nil {
		var base *store.State
		if snap := a.c.Live.Snapshot(); snap != nil {
			base = snap.State
		}
		if base != nil {
			_, added, restored := a.c.EffectiveState(base)
			out = store.MergeLineageTombstones(out, added, restored)
		} else if ldSnap := a.c.St.LiveDelta().Snapshot(); ldSnap != nil && (len(ldSnap.ActiveTombstones) > 0 || len(ldSnap.RestoredSpecs) > 0) {
			out = store.MergeLineageTombstones(out, ldSnap.ActiveTombstones, ldSnap.RestoredSpecs)
		}
	}
	return out
}

// syncLedgerRejection writes a shared lineage tombstone into ledger-state.json, retires all matching rules,
// optionally appends a counter sighting on retired rules (Path A), and drops local memory caches. Hub notification
// stays with the caller's outer committed operation so a failed primary state save does not announce a commit.
// Lock order note: acquires only ledger.Holder.mu; never acquires a.c.St.Lock().
func (a *app) syncLedgerRejection(ledgerRef string, evidenceIDs []string, text, markedBy, at, reason, counterID string) []string {
	h := a.ensureLedger()
	if h == nil {
		return nil
	}
	_ = h.Reload()
	day := strings.TrimSpace(at)
	if len(day) >= 10 {
		day = day[:10]
	}
	if day == "" && a.c != nil {
		day = a.localDay()
	}
	var retired []string
	if err := h.Update(func(ls *ledger.State) (bool, error) {
		retired = ls.RetireByLineage(ledgerRef, evidenceIDs, text, markedBy, day, reason)
		if counterID != "" {
			targets := slices.Clone(retired)
			if r := ls.Resolve(ledgerRef); r != nil && !slices.Contains(targets, r.ID) {
				targets = append(targets, r.ID)
			}
			for _, rid := range targets {
				r := ls.Resolve(rid)
				if r == nil {
					continue
				}
				if !slices.Contains(r.CounterIDs, counterID) {
					r.CounterIDs = append(r.CounterIDs, counterID)
				}
				if len(r.CounterIDs) > r.CounterCount {
					r.CounterCount = len(r.CounterIDs)
				}
				if day != "" && !slices.Contains(r.CounterDays, day) {
					r.CounterDays = append(r.CounterDays, day)
					sort.Strings(r.CounterDays)
				}
				if !slices.ContainsFunc(r.CounterEvents, func(ev ledger.SightingEvent) bool { return ev.ID == counterID }) {
					r.CounterEvents = append(r.CounterEvents, ledger.SightingEvent{
						ID:    counterID,
						Day:   day,
						Quote: reason,
					})
				}
			}
		}
		return true, nil
	}); err != nil {
		a.logf("enkeep-memory: sync ledger rejection: %v", err)
	}
	a.servedChanged(true, "local")
	return retired
}

// syncPortraitRejectionLocked writes a shared lineage tombstone into portrait.json, marks matching claims rejected,
// saves portrait.json, swaps the in-memory snapshot, and invalidates memory caches. Caller holds a.c.St.Lock().
func (a *app) syncPortraitRejectionLocked(ledgerRef string, evidenceIDs []string, text, markedBy, now, reason string) []string {
	if a.c == nil || a.c.St == nil {
		return nil
	}
	var rejected []string
	err := a.mutatePortraitLocked(func(st *store.State, pt *portrait.Portrait, tsNow string) (bool, error) {
		at := strings.TrimSpace(now)
		if at == "" {
			at = tsNow
		}
		rejected = pt.RejectByLineage(ledgerRef, evidenceIDs, text, markedBy, at, reason)
		// Always persist when a valid tombstone lineage was provided so future rebuilds cannot resurrect it.
		return ledgerRef != "" || len(evidenceIDs) > 0 || strings.TrimSpace(text) != "", nil
	})
	if err != nil {
		a.logf("enkeep-memory: sync portrait rejection: %v", err)
	}
	return rejected
}

// syncPortraitRejection acquires a.c.St.Lock() and runs syncPortraitRejectionLocked.
func (a *app) syncPortraitRejection(ledgerRef string, evidenceIDs []string, text, markedBy, now, reason string) []string {
	if a.c == nil || a.c.St == nil {
		return nil
	}
	a.c.St.Lock()
	defer a.c.St.Unlock()
	return a.syncPortraitRejectionLocked(ledgerRef, evidenceIDs, text, markedBy, now, reason)
}

// markWrongAndSyncLineageLocked processes one or more entry / ledger-rule / portrait-claim IDs under a.c.St.Lock():
// marks L0 entries wrong (where present), writes shared lineage tombstones to BOTH ledger and portrait,
// retires matching ledger rules, rejects matching portrait claims, and drops local memory caches. The caller is
// responsible for the primary Save/Publish and only then sending the hub notification.
func (a *app) markWrongAndSyncLineageLocked(ids []string, markedBy, reason string) (markedLabels []string, missing []string, l0Changed bool) {
	if a.c == nil || a.c.St == nil {
		return nil, ids, false
	}
	now := time.Now().UTC().Format(time.RFC3339)
	today := a.localDay()

	// Load current portrait & ledger snapshots for ID resolution across all 3 stores.
	var pt *portrait.Portrait
	if loaded, err := portrait.LoadExisting(a.c.St.Dir); err == nil && loaded != nil {
		pt = loaded
	} else {
		pt = a.portraitLoadedSnapshot()
	}
	if h := a.ensureLedger(); h != nil {
		_ = h.Reload()
	}
	ls := a.ledgerSnapshot()

	var specs []lineageSpec
	// tombEntries are the entries that actually received a NEW wrong verdict in
	// this call; the corrections.jsonl double-key tombstone sync uses them
	// (an entry already marked wrong is a no-op and must not duplicate events).
	var tombEntries []*entry.Entry
	for _, rawID := range ids {
		id := stripMemoryIDPrefix(rawID)
		if id == "" {
			continue
		}
		if a.c.St.S.Entries[id] == nil {
			_, _ = a.c.St.FaultIn(id) // an entry the cold tier holds is marked like any other
		}
		if e := a.c.St.S.Entries[id]; e != nil {
			verdictsBefore := len(e.Verdicts)
			markedE, err := a.c.MarkWrongBy(id, markedBy, reason)
			if err == nil {
				l0Changed = true
				if markedE != nil && len(markedE.Verdicts) > verdictsBefore {
					tombEntries = append(tombEntries, markedE)
				}
				line := recall.Line(e)
				specs = append(specs, lineageSpec{
					LedgerRef:   strings.TrimSpace(e.LedgerRef),
					EvidenceIDs: []string{e.ID},
					Text:        line,
					OriginID:    e.ID,
				})
				markedLabels = append(markedLabels, fmt.Sprintf("%s (%s)", id, cut(line, 60)))
				continue
			}
		}
		if ls != nil {
			if r := ls.Resolve(id); r != nil {
				baseIDs := r.BaseEvidenceIDs()
				// Mark directly-linked L0 entries whose LedgerRef explicitly points to r.ID wrong as well.
				for _, eid := range baseIDs {
					if e := a.c.St.S.Entries[eid]; e != nil && strings.TrimSpace(e.LedgerRef) == r.ID {
						if _, err := a.c.MarkWrongBy(eid, markedBy, reason); err == nil {
							l0Changed = true
						}
					}
				}
				specs = append(specs, lineageSpec{
					LedgerRef:   r.ID,
					EvidenceIDs: baseIDs,
					Text:        r.Text,
					OriginID:    r.ID,
				})
				markedLabels = append(markedLabels, fmt.Sprintf("%s (%s)", r.ID, cut(r.EffectiveText(), 60)))
				continue
			}
		}
		if pt != nil {
			if cl, ok := pt.FindClaim(id); ok {
				evIDs := portrait.ClaimBaseEvidenceIDs(cl)
				ref := portrait.ClaimLedgerRef(cl)
				for _, eid := range evIDs {
					if e := a.c.St.S.Entries[eid]; e != nil && ref == "" && strings.TrimSpace(e.LedgerRef) != "" {
						ref = strings.TrimSpace(e.LedgerRef)
					}
				}
				if !slices.Contains(evIDs, cl.ID) {
					evIDs = append(evIDs, cl.ID)
				}
				specs = append(specs, lineageSpec{
					LedgerRef:   ref,
					EvidenceIDs: evIDs,
					Text:        cl.Shown(),
					OriginID:    cl.ID,
				})
				markedLabels = append(markedLabels, fmt.Sprintf("%s (%s)", cl.ID, cut(cl.Shown(), 60)))
				continue
			}
		}
		if a.ov != nil {
			if ovSnap := a.ov.Snapshot(); ovSnap != nil {
				if p := ovSnap.Patterns[id]; p != nil && p.Used() && p.Withdrawn == "" {
					evIDs := slices.Clone(p.EvidenceIDs)
					if !slices.Contains(evIDs, p.ID) {
						evIDs = append(evIDs, p.ID)
					}
					txt := overviewPatternText(p)
					specs = append(specs, lineageSpec{
						LedgerRef:   p.ID,
						EvidenceIDs: evIDs,
						Text:        txt,
						OriginID:    p.ID,
					})
					markedLabels = append(markedLabels, fmt.Sprintf("%s (%s)", p.ID, cut(txt, 60)))
					continue
				}
			}
		}
		if a.c != nil {
			if views, _ := a.c.StancesSnapshot(); len(views) > 0 {
				var matchedStance *entry.StanceExportView
				for i := range views {
					if views[i].ID == id {
						matchedStance = &views[i]
						break
					}
				}
				if matchedStance != nil {
					txt := strings.TrimSpace(matchedStance.Text)
					specs = append(specs, lineageSpec{
						LedgerRef:   matchedStance.ID,
						EvidenceIDs: []string{matchedStance.ID},
						Text:        txt,
						OriginID:    matchedStance.ID,
					})
					markedLabels = append(markedLabels, fmt.Sprintf("%s (%s)", matchedStance.ID, cut(txt, 60)))
					continue
				}
			}
		}
		if a.c.St.S.Graph != nil {
			if ga := a.c.St.S.Graph.Assertions[id]; ga != nil && ga.Status == "active" && strings.TrimSpace(ga.ValidTo) == "" {
				txt := strings.TrimSpace(ga.P)
				specs = append(specs, lineageSpec{
					LedgerRef:   ga.ID,
					EvidenceIDs: []string{ga.ID},
					Text:        txt,
					OriginID:    ga.ID,
				})
				markedLabels = append(markedLabels, fmt.Sprintf("%s (%s)", ga.ID, cut(txt, 60)))
				continue
			}
		}
		missing = append(missing, id)
	}

	for _, sp := range specs {
		a.syncLedgerRejection(sp.LedgerRef, sp.EvidenceIDs, sp.Text, markedBy, today, reason, "")
		a.syncPortraitRejectionLocked(sp.LedgerRef, sp.EvidenceIDs, sp.Text, markedBy, now, reason)
	}
	// Persist double-key tombstones (value fingerprint + primary
	// evidence coordinate) for slot-identifiable entries. This runs for the
	// enkeep_mark_wrong tool, the marks-queue drain and Hub mark-wrong events
	// alike; it is unconditional on settle_v2 so marks made while the switch
	// is off still protect replays once shadow/on is enabled.
	a.syncCorrectionTombstonesForEntries(tombEntries)
	if len(specs) > 0 || l0Changed {
		a.servedChanged(true, "local")
	}
	return markedLabels, missing, l0Changed
}

// handleHubMarkWrong handles Hub mark-wrong notifications: when Hub emits assistant.entries.changed with
// status="wrong" for a non-rulebook entry, propagate the rejection into local L0, ledger, portrait,
// shared lineage tombstones, and invalidate memory caches immediately.
func (a *app) handleHubMarkWrong(ctx context.Context, eventID, recordID, text, reason string) {
	if a == nil {
		return
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "hub_mark_wrong"
	}
	var candIDs []string
	for _, raw := range []string{recordID, eventID} {
		if id := stripMemoryIDPrefix(raw); id != "" && !slices.Contains(candIDs, id) {
			candIDs = append(candIDs, id)
		}
	}
	if len(candIDs) == 0 && strings.TrimSpace(text) == "" {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	today := a.localDay()

	fallbackSpec := func() (ledgerRef string, evIDs []string) {
		for _, id := range candIDs {
			if isLedgerRuleIDStr(id) {
				if ledgerRef == "" {
					ledgerRef = id
				}
			} else if !strings.HasPrefix(id, "pt-") {
				evIDs = append(evIDs, id)
			}
		}
		return ledgerRef, entry.NormalizeLineageIDs(evIDs)
	}

	notifyPrimaryCommit := false
	if a.c != nil && a.c.St != nil {
		a.ensureLiveDeltaHooks()
		// Step 1: durably append LiveDelta tombstone lock-free so local exits suppress immediately (< 1s).
		deltaEvs, _ := a.buildLiveDeltaTombstoneEvents(store.LiveDeltaMarkWrong, candIDs, "hub_mark_wrong", reason, text)
		appended, _, aerr := a.c.St.LiveDelta().AppendBatch(deltaEvs)
		if aerr != nil {
			a.logf("enkeep-memory: hub mark wrong live-delta append: %v", aerr)
		} else if len(appended) > 0 {
			// The append itself is the durable commit for the fast overlay; nothing is announced when it failed
			// or when there was no event to persist.
			a.invalidateMemoryCaches("delta")
		}

		// Step 2: Try non-blocking primary commit; if Daily/Weekly holds runMu/St.Lock(), leave LiveDelta active
		// and schedule background drain without blocking the Hub event handler.
		if unlock, ok := a.c.TryLockPrimary(); ok {
			marked, _, l0Changed := a.markWrongAndSyncLineageLocked(candIDs, "hub_mark_wrong", reason)
			if len(marked) == 0 {
				// No existing local entity matched by ID yet: still persist a lineage tombstone so future builds
				// or seed re-imports carrying this ID or text never resurrect it.
				ref, evIDs := fallbackSpec()
				a.syncLedgerRejection(ref, evIDs, text, "hub_mark_wrong", today, reason, "")
				a.syncPortraitRejectionLocked(ref, evIDs, text, "hub_mark_wrong", now, reason)
			}
			var maxSeq uint64
			if len(appended) > 0 {
				if a.c.St.S.AppliedLiveDelta == nil {
					a.c.St.S.AppliedLiveDelta = map[string]string{}
				}
				for _, ev := range appended {
					a.c.St.S.AppliedLiveDelta[ev.EventID] = ev.At
					if ev.Seq > maxSeq {
						maxSeq = ev.Seq
					}
				}
			}
			drainSeq, _, _ := a.c.DrainLiveDeltaLocked()
			if drainSeq > maxSeq {
				maxSeq = drainSeq
			}
			if l0Changed {
				a.withdraw(ctx)
			}
			saveOK := true
			if l0Changed || maxSeq > 0 {
				if err := a.c.St.Save(); err != nil {
					a.logf("enkeep-memory: hub mark wrong save: %v", err)
					saveOK = false
				} else {
					a.c.Publish()
					_ = a.c.TruncateLiveDeltaAfterPublish(maxSeq)
				}
			}
			unlock()
			// Announce the primary-state change only when no save was needed or the save and publish completed.
			notifyPrimaryCommit = saveOK
		} else {
			// Primary writer busy (e.g. Daily/Weekly): LiveDelta already suppresses all local exits immediately;
			// persist ledger tombstone now (own lock) and schedule background drain for primary state + portrait.
			// The drain sends the next notification after its own successful Save/Publish.
			a.scheduleLiveDeltaDrain()
			// A daily pass's commit would replace a ledger written now with the pass's staged copy: the appended
			// event carries the tombstone into that commit (the pass drains it into its staged ledger) instead.
			if len(appended) == 0 || !a.c.DailyInFlight() {
				ref, evIDs := fallbackSpec()
				a.syncLedgerRejection(ref, evIDs, text, "hub_mark_wrong", today, reason, "")
			}
			if len(appended) == 0 {
				a.invalidateMemoryCaches("mark_wrong")
			}
		}
	} else {
		ref, evIDs := fallbackSpec()
		a.syncLedgerRejection(ref, evIDs, text, "hub_mark_wrong", today, reason, "")
		notifyPrimaryCommit = true
	}
	if notifyPrimaryCommit {
		a.invalidateMemoryCaches("mark_wrong")
	}
}

// tombstoneHealthSummary computes lock-free shared tombstone counts and non-origin collateral hits
// across both ledger-state.json and portrait.json for display on the health page.
func (a *app) tombstoneHealthSummary() tombstoneHealthSummary {
	var out tombstoneHealthSummary
	if a == nil {
		return out
	}
	ls := a.ledgerSnapshot()
	pt := a.portraitLoadedSnapshot()

	// Collect unique canonical tombstones across ledger & portrait.
	seenTS := map[string]bool{}
	var allTS []entry.LineageTombstone
	addTS := func(raw entry.LineageTombstone) {
		c := raw.Canonical()
		if c.TextFingerprint != "" {
			c.TextFingerprint = norm.Q(c.TextFingerprint)
		}
		if c.Empty() {
			return
		}
		k := c.LedgerRef + "|" + strings.Join(c.EvidenceIDs, ",") + "|" + c.TextFingerprint
		if seenTS[k] {
			return
		}
		seenTS[k] = true
		allTS = append(allTS, c)
	}
	if ls != nil {
		for _, ts := range ls.RejectedLineages {
			addTS(ts)
		}
	}
	if pt != nil {
		for _, ts := range pt.RejectedLineages {
			addTS(ts)
		}
	}
	out.TombstoneCount = len(allTS)
	if len(allTS) == 0 {
		return out
	}

	// 1. Collateral ledger rules matched solely via shared EvidenceIDs (non-origin rules).
	if ls != nil && len(ls.Rules) > 0 {
		isExplicitRuleOrigin := func(r *ledger.LedgerRule) bool {
			rq := norm.Q(r.Text)
			for _, ts := range allTS {
				if ts.LedgerRef != "" && ts.LedgerRef == r.ID {
					return true
				}
				if ts.TextFingerprint != "" && rq != "" && rq == ts.TextFingerprint {
					return true
				}
			}
			return false
		}
		collRules := map[string]bool{}
		for _, ts := range allTS {
			if len(ts.EvidenceIDs) == 0 {
				continue
			}
			var evHits []*ledger.LedgerRule
			for _, r := range ls.Rules {
				if r == nil || r.MergedInto != "" {
					continue
				}
				baseIDs := r.BaseEvidenceIDs()
				hit := false
				for _, id := range baseIDs {
					if slices.Contains(ts.EvidenceIDs, id) {
						hit = true
						break
					}
				}
				if hit {
					evHits = append(evHits, r)
				}
			}
			if len(evHits) == 0 {
				continue
			}
			if ts.LedgerRef != "" || ts.TextFingerprint != "" {
				for _, r := range evHits {
					if isExplicitRuleOrigin(r) {
						continue
					}
					// A 1-to-1 sole ledger rule synced from a portrait_reject tombstone without a LedgerRef
					// represents the same underlying guardrail rather than collateral damage.
					if len(evHits) == 1 && ts.LedgerRef == "" && ts.MarkedBy == "portrait_reject" {
						continue
					}
					collRules[r.ID] = true
				}
			} else if len(evHits) >= 2 {
				sort.Slice(evHits, func(i, j int) bool { return evHits[i].ID < evHits[j].ID })
				for _, r := range evHits[1:] {
					if !isExplicitRuleOrigin(r) {
						collRules[r.ID] = true
					}
				}
			}
		}
		for id := range collRules {
			out.CollateralRuleIDs = append(out.CollateralRuleIDs, id)
		}
		sort.Strings(out.CollateralRuleIDs)
	}

	// 2. Collateral portrait claims matched solely via shared EvidenceIDs.
	if pt != nil {
		out.CollateralClaimIDs = pt.ComputeCollateralClaimIDs(allTS)
	}
	out.CollateralCount = len(out.CollateralRuleIDs) + len(out.CollateralClaimIDs)
	return out
}

func buildServeGraphHotIndex(st *store.State) *store.GraphHotIndex {
	if st == nil || st.Graph == nil {
		return nil
	}
	return &store.GraphHotIndex{
		Skeleton:          recall.NewDetachedSkeletonLookup(st.Graph),
		ProjectNodes:      store.ExtractGraphProjectNodes(st.Graph),
		PersonAliases:     graph.PersonDerivedAliasesFromGraph(st),
		PersonMerges:      graph.PersonMergesFromGraph(st),
		EntityDir:         store.ExtractGraphEntityDir(st.Graph),
		GraphEntities:     store.ExtractGraphHotEntities(st.Graph, graph.IsDisallowedNodeType),
		ProjectTaskCounts: store.ExtractGraphProjectTaskCounts(st.Graph),
		NodeCount:         len(st.Graph.Nodes),
		MergeCount:        len(st.Graph.Merges),
	}
}

const readWithLedgersMaxWait = 250 * time.Millisecond

func domainsContain(domains []store.LedgerDomain, want store.LedgerDomain) bool {
	for _, d := range domains {
		if d == want {
			return true
		}
	}
	return false
}

// sanitizeDegradedProposalFallback strips slimmed proposal summaries when a
// caller explicitly requested LedgerDomainProposals but ledger hydration failed,
// so stripped proposals (Change == nil) are never fed to proposalDirection or
// batchConfirmSections.
func sanitizeDegradedProposalFallback(st *store.State, domains []store.LedgerDomain) *store.State {
	if st == nil || !domainsContain(domains, store.LedgerDomainProposals) || !st.ProposalsSlimmed() {
		return st
	}
	cp := *st
	cp.Proposals = nil
	return &cp
}

// readWithLedgersChecked acquires a read projection populated with domains, waiting briefly
// for Store.mu so short lock contention never silently returns empty ledgers. When Store.mu
// stays busy past the bounded deadline, it reports busy=true (and for read-only callers still
// hydrates committed sidecars from disk into a shallow copy of the published snapshot).
func (a *app) readWithLedgersChecked(domains ...store.LedgerDomain) (*store.State, func(), bool) {
	if a.c == nil || a.c.St == nil || !a.c.St.LazyLedgersActive() || len(domains) == 0 {
		st, done := a.read()
		return st, done, false
	}
	deadline := time.Now().Add(readWithLedgersMaxWait)
	locked := a.c.St.TryLock()
	for !locked && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		locked = a.c.St.TryLock()
	}
	if !locked {
		st, done := a.read()
		hydrated, err := store.LoadReadOnlyLedgers(a.c.St.Dir, st, domains...)
		if err == nil && hydrated != nil {
			return sanitizeDegradedProposalFallback(hydrated, domains), done, true
		}
		if err != nil {
			a.logf("enkeep-memory: readWithLedgers(%v): disk fallback failed after lock timeout: %v", domains, err)
		}
		return sanitizeDegradedProposalFallback(st, domains), done, true
	}
	rel, err := a.c.St.AcquireLedger(domains...)
	if err != nil {
		a.c.St.Unlock()
		st, done := a.read()
		hydrated, rerr := store.LoadReadOnlyLedgers(a.c.St.Dir, st, domains...)
		if rerr == nil && hydrated != nil {
			return sanitizeDegradedProposalFallback(hydrated, domains), done, true
		}
		if rerr != nil {
			a.logf("enkeep-memory: readWithLedgers(%v): acquire failed (%v) and disk fallback failed: %v", domains, err, rerr)
		} else {
			a.logf("enkeep-memory: readWithLedgers(%v): acquire failed: %v", domains, err)
		}
		return sanitizeDegradedProposalFallback(st, domains), done, true
	}
	st := a.c.St.ReadProjection(time.Now())
	rel()
	a.c.St.Unlock()
	return st, func() {}, false
}

func (a *app) readWithLedgers(domains ...store.LedgerDomain) (*store.State, func()) {
	st, done, _ := a.readWithLedgersChecked(domains...)
	return st, done
}

// readWithItems acquires a read projection populated with legacy v3 Items on
// demand when lazy ledgers or the items sidecar omit Items from the published
// serving snapshot. When items-v3.json exists, it reads the committed sidecar
// directly via LoadReadOnlyItems without acquiring Store.mu or rewriting disk,
// logging and returning any load error so callers render a load failure rather
// than a misleading empty list.
func (a *app) readWithItems() (*store.State, func(), error) {
	if a.c == nil || a.c.St == nil || (!a.c.St.LazyLedgersActive() && !a.c.St.HasItemsSidecar()) {
		st, done := a.read()
		return st, done, nil
	}
	if a.c.St.HasItemsSidecar() {
		st, done := a.read()
		items, err := store.LoadReadOnlyItems(a.c.St.Dir)
		if err != nil {
			log.Printf("enkeep-memory: read-only items load failed: %v", err)
			return st, done, err
		}
		cp := *st
		cp.Items = items
		return &cp, done, nil
	}
	deadline := time.Now().Add(readWithLedgersMaxWait)
	locked := a.c.St.TryLock()
	for !locked && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		locked = a.c.St.TryLock()
	}
	if !locked {
		st, done := a.read()
		return st, done, nil
	}
	st := a.c.St.ReadProjection(time.Now())
	a.c.St.Unlock()
	return st, func() {}, nil
}
