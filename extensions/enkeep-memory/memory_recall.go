package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/provenance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
)

// recallIndexBundle pairs the bounded hot RecallIndex and the compact live
// inverted index into one immutable snapshot installed via a single atomic
// pointer swap so cold startup never exposes a partial hot-only state.
type recallIndexBundle struct {
	hot  *memsrc.RecallIndex
	live *recallLiveInvertedIndex
}

func (b *recallIndexBundle) IncludesSidecars() bool {
	return b != nil && b.hot != nil && b.hot.IncludesSidecars()
}

func (b *recallIndexBundle) ItemsView() []memsrc.RecallItem {
	if b == nil || b.hot == nil {
		return nil
	}
	return b.hot.ItemsView()
}

// recallSessionState is the process-local per-session anti-repeat book. It stores
// only item ids/lineage markers and byte counters, never conversation text.
type recallSessionState struct {
	mu             sync.Mutex
	injected       map[string]struct{}
	order          []string // FIFO item ids for per-session cap eviction
	toolErrorBytes int
	lastSeen       time.Time
}

const (
	recallMaxSessions           = 256
	recallSessionTTL            = 30 * time.Minute
	recallMaxInjectedPerSession = 512
	recallFeedbackFileName      = "recall-feedback.jsonl"
	recallFeedbackMaxBytes      = 256 << 10 // rotate guard for the append-only closure log
	recallFeedbackEventLimit    = 4096
)

func newRecallSessionState(now time.Time) *recallSessionState {
	return &recallSessionState{injected: map[string]struct{}{}, lastSeen: now}
}

// recallSessionFor returns the session book, sweeping expired sessions and
// evicting the least-recently-seen session when the registry is full. It never
// randomly deletes an active session.
func (a *app) recallSessionFor(id string) *recallSessionState {
	if id == "" {
		// Empty session ids are not persisted across calls; return an ephemeral book.
		return newRecallSessionState(time.Now())
	}
	a.recallSessMu.Lock()
	defer a.recallSessMu.Unlock()
	if a.recallSess == nil {
		a.recallSess = map[string]*recallSessionState{}
	}
	now := time.Now()
	for k, s := range a.recallSess {
		if now.Sub(s.lastSeen) > recallSessionTTL {
			delete(a.recallSess, k)
		}
	}
	if s, ok := a.recallSess[id]; ok {
		s.lastSeen = now
		return s
	}
	cap := a.recallMaxSessions
	if cap <= 0 {
		cap = recallMaxSessions
	}
	if len(a.recallSess) >= cap {
		var oldestKey string
		var oldest time.Time
		first := true
		for k, s := range a.recallSess {
			if first || s.lastSeen.Before(oldest) {
				oldestKey, oldest, first = k, s.lastSeen, false
			}
		}
		delete(a.recallSess, oldestKey)
	}
	s := newRecallSessionState(now)
	a.recallSess[id] = s
	return s
}

// commitLocked records delivered ids and lineage markers and enforces the
// per-session injected-key cap. Both item ids and "lineage:<key>" markers go
// through one FIFO queue so every map key is bounded and a lineage marker can
// never outlive the cap as a permanent block. Caller holds book.mu.
func (s *recallSessionState) commitLocked(items []memsrc.RecallItem, trigger string) {
	addKey := func(k string) {
		if k == "" {
			return
		}
		if _, exists := s.injected[k]; exists {
			return
		}
		s.injected[k] = struct{}{}
		s.order = append(s.order, k)
	}
	for _, it := range items {
		addKey(it.ID)
		if it.LineageKey != "" {
			addKey("lineage:" + it.LineageKey)
		}
		if trigger == memsrc.RecallTriggerToolError {
			s.toolErrorBytes += memsrc.RenderRecallItemBytes(it)
		}
	}
	for len(s.order) > recallMaxInjectedPerSession {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.injected, oldest)
	}
}

// memoryRecall handles the read-only memory.recall method. It is pure-rule on
// the hot projection: no model call, deterministic, far below the first-token
// budget. An optional async light-model refiner is intentionally not wired in
// this slice (capacity confirmation is pending); see recall_refine.go.
func (a *app) memoryRecall(ctx context.Context, raw json.RawMessage) (any, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	var req memsrc.RecallRequest
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: "invalid memory.recall parameters: " + err.Error()}
	}
	if req.Contribution != memorySourceID {
		return nil, ext.NoContribution(req.Contribution)
	}
	req.Trigger = strings.TrimSpace(req.Trigger)
	if !memsrc.ValidRecallTrigger(req.Trigger) {
		return nil, &ext.Error{Code: "invalid", Message: "trigger must be one of turn_open|phase_shift|tool_error|miss_retry"}
	}
	if len(req.SessionID) > 128 {
		return nil, &ext.Error{Code: "invalid", Message: "session_id at most 128 bytes"}
	}
	if len(req.Query) > 1024 {
		return nil, &ext.Error{Code: "invalid", Message: "query at most 1024 bytes"}
	}
	if len(req.ToolScopes) > 8 || len(req.Kinds) > 8 || len(req.ItemIDs) > 16 || len(req.ExcludeIDs) > 64 || len(req.Entities) > 16 || len(req.Projects) > 16 {
		return nil, &ext.Error{Code: "invalid", Message: "too many recall list items"}
	}
	if len(req.CatalogHandle) > 128 {
		return nil, &ext.Error{Code: "invalid", Message: "catalog_handle at most 128 bytes"}
	}
	if req.MaxBytes != 0 && (req.MaxBytes < 128 || req.MaxBytes > memsrc.RecallDefaultTotalBytes) {
		return nil, &ext.Error{Code: "invalid", Message: "max_bytes out of range"}
	}
	a.observeHubSpaceDomain(req.Space, req.Domain, false)
	req.SpaceDomains = a.hubSpaceDomainsSnapshot()
	bundle := a.recallIndex.Load()
	if bundle == nil || bundle.hot == nil {
		// Never block the RPC on a synchronous cold index build or trigger a
		// rebuild from the query path: startup and publish drive construction.
		// Return a structured not_ready error before any snapshot, derived-state,
		// or exit-quarantine work.
		return nil, &ext.Error{Code: "not_ready", Message: "enkeep recall index is still warming up"}
	}
	idx := bundle.hot
	if req.ExitQuarantine == nil {
		req.ExitQuarantine = a.currentExitQuarantine()
	}

	// Validate hot-index candidates against the current effective state and
	// sidecar snapshots for every trigger (including tool_error) before ranking,
	// explicit expansion, or O(1) error selection. Also run ephemeral
	// query-scoped lookup on non-tool_error triggers and O(k) restored-entry
	// lookup on tool_error so withdrawn items disappear immediately and restored
	// items return without full hot-index rebuilds.
	var liveExtras []memsrc.RecallItem
	var corpusStats *memsrc.RecallCorpusStats
	var filterHot func(memsrc.RecallItem) (memsrc.RecallItem, bool)
	if a.c != nil && a.c.Live != nil {
		memGen := a.memCacheGeneration()
		if snap := a.c.Live.Snapshot(); snap != nil && snap.State != nil {
			liveIn, stancesGen := a.recallProjectionInputs(a.effectiveState(snap.State))
			derived := a.recallDerivedFor(liveIn, stancesGen, memGen)
			allowLife := memsrc.RecallRequestAllowsLife(req)
			filterHot = func(it memsrc.RecallItem) (memsrc.RecallItem, bool) {
				return validateHotRecallItem(liveIn, derived, allowLife, it)
			}
			if req.Trigger == memsrc.RecallTriggerToolError {
				liveExtras = a.restoredLiveToolErrorCandidates(snap.State, liveIn, derived, allowLife, memsrc.DefaultRecallIndexOptions())
			} else {
				liveExtras, corpusStats = queryLiveRecallCandidatesWithIndex(ctx, bundle.live, liveIn, derived, req, memsrc.DefaultRecallIndexOptions())
			}
		} else {
			return nil, &ext.Error{Code: "not_ready", Message: "enkeep memory has not loaded its entries yet"}
		}
	} else {
		return nil, &ext.Error{Code: "not_ready", Message: "enkeep memory has not loaded its entries yet"}
	}

	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	book := a.recallSessionFor(req.SessionID)

	// Hold the session lock across selection, the cumulative tool-error cap
	// check and commit so concurrent same-session calls cannot race the
	// anti-repeat / byte accounting. Re-check ctx before mutating the book so a
	// cancelled RPC never pollutes session anti-repeat state.
	book.mu.Lock()
	var resp memsrc.RecallResponse
	capBlocked := false
	if req.Trigger == memsrc.RecallTriggerToolError && book.toolErrorBytes >= memsrc.RecallToolErrorSessionMaxBytes {
		capBlocked = true
	} else {
		resp = memsrc.SelectRecallWithFilter(req, idx, filterHot, liveExtras, corpusStats, book.injected, time.Now())
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				book.mu.Unlock()
				return nil, err
			}
		}
		if req.Trigger == memsrc.RecallTriggerToolError && resp.TotalBytes > 0 &&
			book.toolErrorBytes+resp.TotalBytes > memsrc.RecallToolErrorSessionMaxBytes {
			resp.Items = []memsrc.RecallItem{}
			resp.TotalBytes = 0
			resp.Warnings = append(resp.Warnings, "tool_error_session_cap")
		} else if len(resp.Items) > 0 {
			book.commitLocked(resp.Items, req.Trigger)
		}
	}
	book.mu.Unlock()

	if capBlocked {
		resp = memsrc.RecallResponse{
			Items:    []memsrc.RecallItem{},
			Warnings: []string{"tool_error_session_cap"},
		}
	}

	// Miss-recall closure: record a content-free feedback event. No raw utterance
	// is stored; only a session hash, trigger, task type and item/handle hint.
	// File IO happens outside the session lock.
	if req.Trigger == memsrc.RecallTriggerMissRetry {
		fb := a.newRecallFeedback(req, resp)
		resp.Feedback = &fb
		a.appendRecallFeedback(fb)
	}

	return &resp, nil
}

func (a *app) newRecallFeedback(req memsrc.RecallRequest, resp memsrc.RecallResponse) memsrc.RecallFeedback {
	h := sha256.Sum256([]byte(req.SessionID))
	injected := make([]string, 0, len(resp.Items))
	for _, it := range resp.Items {
		injected = append(injected, it.ID)
	}
	missed := strings.TrimSpace(req.CatalogHandle)
	if missed == "" && len(req.ItemIDs) > 0 {
		missed = strings.TrimSpace(req.ItemIDs[0])
	}
	return memsrc.RecallFeedback{
		SessionHash:   hex.EncodeToString(h[:])[:16],
		Trigger:       req.Trigger,
		TaskType:      strings.TrimSpace(req.TaskType),
		MissedItemID:  missed,
		CatalogHandle: strings.TrimSpace(req.CatalogHandle),
		InjectedIDs:   injected,
		Kind:          "miss_report",
		Day:           time.Now().Format("2006-01-02"),
	}
}

// RecallProjectionInputs bundles the read-only state and published sidecar
// snapshots projected into the single unified recall index.
type RecallProjectionInputs struct {
	State        *store.State
	Overview     *overview.State
	Portrait     *portrait.Portrait
	Ledger       *ledger.State
	Stances      []entry.StanceExportView
	Tombstones   []entry.LineageTombstone
	SpaceDomains map[string]string
}

type recallSnapshotKey struct {
	state          *store.State
	overview       *overview.State
	portrait       *portrait.Portrait
	ledger         *ledger.State
	stancesPtr     *entry.StanceExportView
	stancesLen     int
	stancesGen     uint64
	memGen         uint64
	tombstonesHash [32]byte
	spaceDomainsFP string
}

type recallSnapshotDerived struct {
	key         recallSnapshotKey
	excluded    excludedContactSet
	entityNames map[string][]string
	sidecars    []memsrc.RecallSource
	sidecarCls  []memsrc.RecallPrivacyClass
	sidecarByID map[string]int
}

func tombstonesDigest(ts []entry.LineageTombstone) [32]byte {
	if len(ts) == 0 {
		return [32]byte{}
	}
	h := sha256.New()
	for _, t := range ts {
		h.Write([]byte(t.LedgerRef + "\x00" + t.TextFingerprint + "\x00" + t.MarkedAt + "\x00"))
		for _, id := range t.EvidenceIDs {
			h.Write([]byte(id + "\x01"))
		}
	}
	return sha256.Sum256(h.Sum(nil))
}

func buildRecallSnapshotDerived(in RecallProjectionInputs, key recallSnapshotKey) *recallSnapshotDerived {
	excluded := excludedContactRefs(in.State)
	entityNames := buildRecallEntityNameLookup(in.State, excluded)
	sidecars := collectRecallSidecarSources(in, entityNames, excluded)
	var sidecarCls []memsrc.RecallPrivacyClass
	var sidecarByID map[string]int
	if len(sidecars) > 0 {
		sidecarCls = make([]memsrc.RecallPrivacyClass, len(sidecars))
		sidecarByID = make(map[string]int, len(sidecars))
		for i, s := range sidecars {
			sidecarCls[i] = memsrc.ClassifyRecallSourcePrivacy(s)
			sidecarByID[s.ID] = i
		}
	}
	return &recallSnapshotDerived{
		key:         key,
		excluded:    excluded,
		entityNames: entityNames,
		sidecars:    sidecars,
		sidecarCls:  sidecarCls,
		sidecarByID: sidecarByID,
	}
}

func (a *app) storeRecallDerived(d *recallSnapshotDerived, memGen uint64) {
	if a == nil || d == nil {
		return
	}
	if fn := a.onBeforeStoreRecallDerived; fn != nil {
		fn()
	}
	a.memCacheMu.Lock()
	if a.memCache.gen == memGen {
		a.recallDerived.Store(d)
	}
	a.memCacheMu.Unlock()
}

// storeRecallIndex installs a bundle only when its snapshot, delta and input revisions are not older.
// Withdrawal safety is enforced by per-request live validation.
func (a *app) storeRecallIndex(idx *memsrc.RecallIndex, liveIdx *recallLiveInvertedIndex, snapSeq, deltaGen, buildGen uint64) bool {
	if a == nil || idx == nil || liveIdx == nil {
		return false
	}
	if fn := a.onBeforeStoreRecallIndex; fn != nil {
		fn()
	}
	a.memCacheMu.Lock()
	cur := a.recallIndex.Load()
	shouldStore := false
	if cur == nil || cur.hot == nil || cur.live == nil {
		shouldStore = true
	} else if cur.hot.IncludesSidecars() && !idx.IncludesSidecars() {
		shouldStore = false
	} else if !cur.hot.IncludesSidecars() && idx.IncludesSidecars() {
		shouldStore = true
	} else if snapSeq != a.recallIndexSnapSeq {
		shouldStore = snapSeq > a.recallIndexSnapSeq
	} else if deltaGen != a.recallIndexDeltaGen {
		shouldStore = deltaGen > a.recallIndexDeltaGen
	} else {
		shouldStore = buildGen >= a.recallIndexBuildGen
	}
	if shouldStore {
		a.recallIndex.Store(&recallIndexBundle{hot: idx, live: liveIdx})
		a.recallIndexSnapSeq = snapSeq
		a.recallIndexDeltaGen = deltaGen
		a.recallIndexBuildGen = buildGen
	}
	a.memCacheMu.Unlock()
	if shouldStore {
		if idx.IncludesSidecars() {
			a.pruneRestoredToolErrorIDs(snapSeq)
		}
	}
	return shouldStore
}

const maxRecentRestoredToolIDs = 32

// noteRecallRestoredToolIDs records entry IDs explicitly restored or confirmed
// on the idle primary-commit path (when LiveDelta is truncated or bypassed) so
// tool_error can immediately recall them in O(k) time before the async hot
// index rebuild finishes.
func (a *app) noteRecallRestoredToolIDs(ids ...string) {
	if a == nil || len(ids) == 0 {
		return
	}
	var snapSeq uint64
	if a.c != nil && a.c.Live != nil {
		if snap := a.c.Live.Snapshot(); snap != nil {
			snapSeq = snap.Seq
		}
	}
	a.recallRestoredToolMu.Lock()
	defer a.recallRestoredToolMu.Unlock()
	for _, raw := range ids {
		id := stripMemoryIDPrefix(raw)
		if id == "" {
			continue
		}
		found := false
		for i, existing := range a.recallRestoredToolIDs {
			if existing == id {
				// Move to back as most recently restored.
				copy(a.recallRestoredToolIDs[i:], a.recallRestoredToolIDs[i+1:])
				a.recallRestoredToolIDs[len(a.recallRestoredToolIDs)-1] = id
				found = true
				break
			}
		}
		if !found {
			a.recallRestoredToolIDs = append(a.recallRestoredToolIDs, id)
		}
	}
	if len(a.recallRestoredToolIDs) > maxRecentRestoredToolIDs {
		a.recallRestoredToolIDs = a.recallRestoredToolIDs[len(a.recallRestoredToolIDs)-maxRecentRestoredToolIDs:]
	}
	if snapSeq > a.recallRestoredToolSeq {
		a.recallRestoredToolSeq = snapSeq
	}
}

func (a *app) pruneRestoredToolErrorIDs(rebuiltSnapSeq uint64) {
	if a == nil {
		return
	}
	a.recallRestoredToolMu.Lock()
	if rebuiltSnapSeq >= a.recallRestoredToolSeq {
		a.recallRestoredToolIDs = nil
	}
	a.recallRestoredToolMu.Unlock()
}

func (a *app) recentRestoredToolIDs() []string {
	if a == nil {
		return nil
	}
	a.recallRestoredToolMu.Lock()
	defer a.recallRestoredToolMu.Unlock()
	if len(a.recallRestoredToolIDs) == 0 {
		return nil
	}
	out := make([]string, len(a.recallRestoredToolIDs))
	copy(out, a.recallRestoredToolIDs)
	return out
}

func (a *app) recallDerivedFor(in RecallProjectionInputs, stancesGen, memGen uint64) *recallSnapshotDerived {
	key := recallSnapshotKey{
		state:          in.State,
		overview:       in.Overview,
		portrait:       in.Portrait,
		ledger:         in.Ledger,
		stancesLen:     len(in.Stances),
		stancesGen:     stancesGen,
		memGen:         memGen,
		tombstonesHash: tombstonesDigest(in.Tombstones),
		spaceDomainsFP: memsrc.SpaceDomainsFingerprint(in.SpaceDomains),
	}
	if len(in.Stances) > 0 {
		key.stancesPtr = &in.Stances[0]
	}
	if a != nil {
		if cur := a.recallDerived.Load(); cur != nil && cur.key == key {
			return cur
		}
	}
	d := buildRecallSnapshotDerived(in, key)
	a.storeRecallDerived(d, memGen)
	return d
}

func (a *app) recallProjectionInputs(st *store.State) (RecallProjectionInputs, uint64) {
	in := RecallProjectionInputs{
		State:        st,
		Tombstones:   a.sharedRejectedLineages(),
		SpaceDomains: a.hubSpaceDomainsSnapshot(),
	}
	if a == nil {
		return in, 0
	}
	if a.ov != nil {
		in.Overview = a.ov.Snapshot()
	}
	in.Portrait = a.portraitLoadedSnapshot()
	in.Ledger = a.ledgerSnapshot()
	var stancesGen uint64
	if a.c != nil {
		// Consume only the published immutable stance snapshot governed by
		// stance_layer (off/shadow yield nil with zero disk IO).
		in.Stances, stancesGen = a.c.StancesSnapshot()
	}
	return in, stancesGen
}

func (a *app) recallInputVersion(st *store.State, in RecallProjectionInputs, stancesGen uint64) uint64 {
	key := recallSnapshotKey{
		state: st, overview: in.Overview, portrait: in.Portrait, ledger: in.Ledger,
		stancesLen: len(in.Stances), stancesGen: stancesGen,
		tombstonesHash: tombstonesDigest(in.Tombstones),
		spaceDomainsFP: memsrc.SpaceDomainsFingerprint(in.SpaceDomains),
	}
	a.memCacheMu.Lock()
	if key != a.recallInputKey {
		a.recallInputSeq++
		a.recallInputKey = key
	}
	version := a.recallInputSeq
	a.memCacheMu.Unlock()
	return version
}

type recallBuildStatus uint8

const (
	recallBuildOK recallBuildStatus = iota
	recallBuildNoSnapshot
	recallBuildCanceled
	recallBuildFailed
)

// buildRecallIndexFromSnapshot projects the current published state and
// read-only sidecars through the six gates. It never mutates state or cold data.
func (a *app) buildRecallIndexFromSnapshot() *memsrc.RecallIndex {
	idx, _, _, _, _, _ := a.buildRecallIndexFromSnapshotWithVersionCtx(nil)
	return idx
}

func (a *app) buildRecallIndexFromSnapshotWithVersionCtx(ctx context.Context) (idx *memsrc.RecallIndex, liveIdx *recallLiveInvertedIndex, snapSeq, deltaGen, memGen uint64, status recallBuildStatus) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, 0, 0, 0, recallBuildCanceled
	}
	if a == nil || a.c == nil || a.c.Live == nil {
		return nil, nil, 0, 0, 0, recallBuildNoSnapshot
	}
	memGen = a.memCacheGeneration()
	snap := a.c.Live.Snapshot()
	if snap == nil || snap.State == nil {
		return nil, nil, 0, 0, memGen, recallBuildNoSnapshot
	}
	snapSeq = snap.Seq
	deltaGen = a.liveDeltaGen()
	st := a.effectiveState(snap.State)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.IncludesSidecars = true
	in, stancesGen := a.recallProjectionInputs(st)
	inputGen := a.recallInputVersion(st, in, stancesGen)
	if hook := a.onRecallIndexBuildStart; hook != nil {
		hook()
	}
	if hookCtx := a.onRecallIndexBuildStartCtx; hookCtx != nil {
		hookCtx(ctx)
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, snapSeq, deltaGen, memGen, recallBuildCanceled
	}
	derived := a.recallDerivedFor(in, stancesGen, memGen)
	idx = buildRecallIndexWithDerivedCtx(ctx, in, derived, opts)
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, snapSeq, deltaGen, memGen, recallBuildCanceled
	}
	if idx == nil {
		return nil, nil, snapSeq, deltaGen, memGen, recallBuildFailed
	}
	var liveErr error
	liveIdx, liveErr = buildRecallLiveIndexCtxErrWithSpaces(ctx, in.State, derived.entityNames, derived.excluded, in.SpaceDomains, snapSeq, deltaGen, memGen)
	if liveErr != nil {
		log.Printf("enkeep-memory: recall live index build failed (keeping previous index): %v", liveErr)
		return nil, nil, snapSeq, deltaGen, memGen, recallBuildFailed
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, snapSeq, deltaGen, memGen, recallBuildCanceled
	}
	if liveIdx == nil {
		return nil, nil, snapSeq, deltaGen, memGen, recallBuildFailed
	}
	return idx, liveIdx, snapSeq, deltaGen, inputGen, recallBuildOK
}

func (a *app) currentRecallBuildVersion() (snapSeq, deltaGen, inputGen uint64, ok bool) {
	if a == nil || a.c == nil || a.c.Live == nil {
		return 0, 0, 0, false
	}
	snap := a.c.Live.Snapshot()
	if snap == nil || snap.State == nil {
		return 0, 0, 0, false
	}
	st := a.effectiveState(snap.State)
	in, stancesGen := a.recallProjectionInputs(st)
	inputGen = a.recallInputVersion(st, in, stancesGen)
	return snap.Seq, a.liveDeltaGen(), inputGen, true
}

func (a *app) recallIndexMatchesVersion(snapSeq, deltaGen, inputGen uint64) bool {
	a.memCacheMu.RLock()
	defer a.memCacheMu.RUnlock()
	cur := a.recallIndex.Load()
	return cur != nil && cur.hot != nil && cur.live != nil && cur.hot.IncludesSidecars() &&
		a.recallIndexSnapSeq == snapSeq &&
		a.recallIndexDeltaGen == deltaGen &&
		a.recallIndexBuildGen == inputGen
}

// scheduleRecallIndexBuild ensures at most one background goroutine builds the
// unified recall hot index at a time. Concurrent callers on the same snapshot
// version coalesce onto the single active worker without scheduling duplicate
// rebuilds; if the snapshot or sidecar generation advances while a build is in
// flight, recallBuildPending triggers one follow-up pass. Request cancellation
// never cancels the background worker; Close() cancels it cleanly.
func (a *app) scheduleRecallIndexBuild() {
	a.triggerRecallIndexBuild(nil)
}

// triggerRecallIndexBuild starts or coalesces onto the single-flight background
// recall index builder and returns a done channel closed when that worker exits
// (nil if closed, if no snapshot/fallback state is available, or if the current
// snapshot version is already stored with sidecars).
func (a *app) triggerRecallIndexBuild(fallbackState *store.State) <-chan struct{} {
	if a == nil {
		return nil
	}
	snapSeq, deltaGen, memGen, hasVer := a.currentRecallBuildVersion()
	if !hasVer && fallbackState == nil {
		return nil
	}
	if hasVer && a.recallIndexMatchesVersion(snapSeq, deltaGen, memGen) {
		return nil
	}

	a.recallBuildMu.Lock()
	if a.recallBuildClosed {
		a.recallBuildMu.Unlock()
		return nil
	}
	if a.recallBuildRunning {
		if fallbackState != nil {
			a.recallBuildFallback = fallbackState
		}
		if !hasVer || !a.recallBuildHasVer ||
			snapSeq != a.recallBuildSnapSeq ||
			deltaGen != a.recallBuildDeltaGen ||
			memGen != a.recallBuildMemGen {
			a.recallBuildPending = true
		}
		done := a.recallBuildDone
		a.recallBuildMu.Unlock()
		return done
	}
	done := make(chan struct{})
	buildCtx, buildCancel := context.WithCancel(context.Background())
	a.recallBuildRunning = true
	a.recallBuildPending = false
	a.recallBuildSnapSeq = snapSeq
	a.recallBuildDeltaGen = deltaGen
	a.recallBuildMemGen = memGen
	a.recallBuildHasVer = hasVer
	a.recallBuildFallback = fallbackState
	a.recallBuildCancel = buildCancel
	a.recallBuildDone = done
	a.recallBuildMu.Unlock()

	go a.runRecallIndexBuilder(buildCtx, buildCancel, done)
	return done
}

func (a *app) reclaimAfterRecallIndexBuild() {
	if a == nil || a.isClosed() || a.isDraining() {
		return
	}
	fn := a.recallBuildReclaimFn
	if fn == nil {
		fn = memguard.ReclaimCritical
	}
	fn("recall_index_build")
}

func (a *app) clearRecallBuildLocked(done chan struct{}) {
	a.recallBuildRunning = false
	a.recallBuildPending = false
	a.recallBuildHasVer = false
	a.recallBuildFallback = nil
	if a.recallBuildDone == done {
		a.recallBuildCancel = nil
		a.recallBuildDone = nil
	}
}

func (a *app) runRecallIndexBuilder(ctx context.Context, cancel context.CancelFunc, done chan struct{}) {
	// Pause any pending pool_build post-build scavenge while this builder runs
	// so GC/headroom sampling does not collide with the recall build peak.
	endActivity := memguard.BeginPostBuildActivity()
	cleaned := false
	defer func() {
		endActivity()
		cancel()
		if !cleaned {
			a.recallBuildMu.Lock()
			a.clearRecallBuildLocked(done)
			a.recallBuildMu.Unlock()
		}
		close(done)
	}()

	builtAny := false
	for {
		closed := a.isClosed()
		a.recallBuildMu.Lock()
		stop := a.recallBuildClosed || closed || ctx.Err() != nil
		var fallback *store.State
		if !stop {
			fallback = a.recallBuildFallback
			a.recallBuildFallback = nil
		}
		a.recallBuildMu.Unlock()

		if !stop {
			if snapSeq, deltaGen, memGen, ok := a.currentRecallBuildVersion(); ok {
				a.recallBuildMu.Lock()
				a.recallBuildSnapSeq = snapSeq
				a.recallBuildDeltaGen = deltaGen
				a.recallBuildMemGen = memGen
				a.recallBuildHasVer = true
				a.recallBuildMu.Unlock()
			}
			built, liveBuilt, snapSeq, deltaGen, builtGen, status := a.buildRecallIndexFromSnapshotWithVersionCtx(ctx)
			switch status {
			case recallBuildOK:
				if ctx.Err() == nil && !a.isClosed() {
					if a.storeRecallIndex(built, liveBuilt, snapSeq, deltaGen, builtGen) {
						builtAny = true
					}
				}
				built = nil
				liveBuilt = nil
			case recallBuildNoSnapshot:
				if ctx.Err() == nil && !a.isClosed() && fallback != nil {
					if a.rebuildRecallIndexAfterPublishCtx(ctx, fallback) {
						builtAny = true
					}
				}
			}
		}

		closed = a.isClosed()
		draining := a.isDraining()
		a.recallBuildMu.Lock()
		if !a.recallBuildClosed && ctx.Err() == nil && !closed {
			if a.recallBuildPending {
				a.recallBuildPending = false
				a.recallBuildMu.Unlock()
				continue
			}
			if builtAny && !draining {
				a.recallBuildMu.Unlock()
				builtAny = false
				a.reclaimAfterRecallIndexBuild()
				a.recallBuildMu.Lock()
			}
			if !a.recallBuildClosed && ctx.Err() == nil && !a.isClosed() && a.recallBuildPending {
				a.recallBuildPending = false
				a.recallBuildMu.Unlock()
				continue
			}
		}
		endActivity()
		a.clearRecallBuildLocked(done)
		cleaned = true
		a.recallBuildMu.Unlock()
		return
	}
}

// waitRecallIndexBuild waits until any active background recall index build finishes.
// Uses per-build done channels under recallBuildMu so concurrent triggers and
// Close can never race a reused WaitGroup.
func (a *app) waitRecallIndexBuild() {
	if a == nil {
		return
	}
	for {
		a.recallBuildMu.Lock()
		done := a.recallBuildDone
		a.recallBuildMu.Unlock()
		if done == nil {
			return
		}
		<-done
	}
}

// rebuildRecallIndexAfterPublish swaps a fresh bounded index. Called directly
// by deterministic unit tests and as a fallback when no Live snapshot exists;
// older in-flight builds never overwrite a newer stored index.
func (a *app) rebuildRecallIndexAfterPublish(st *store.State) {
	a.rebuildRecallIndexAfterPublishCtx(nil, st)
}

func (a *app) rebuildRecallIndexAfterPublishCtx(ctx context.Context, st *store.State) bool {
	if a == nil || st == nil || (ctx != nil && ctx.Err() != nil) {
		return false
	}
	memGen := a.memCacheGeneration()
	base := st
	var snapSeq uint64
	if a.c != nil && a.c.Live != nil {
		if snap := a.c.Live.Snapshot(); snap != nil && snap.State != nil {
			base = snap.State
			snapSeq = snap.Seq
		}
	}
	deltaGen := a.liveDeltaGen()
	eff := a.effectiveState(base)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.IncludesSidecars = true
	in, stancesGen := a.recallProjectionInputs(eff)
	inputGen := a.recallInputVersion(eff, in, stancesGen)
	if hook := a.onRecallIndexBuildStart; hook != nil {
		hook()
	}
	if hookCtx := a.onRecallIndexBuildStartCtx; hookCtx != nil {
		hookCtx(ctx)
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	derived := a.recallDerivedFor(in, stancesGen, memGen)
	idx := buildRecallIndexWithDerivedCtx(ctx, in, derived, opts)
	if idx == nil || (ctx != nil && ctx.Err() != nil) || a.isClosed() {
		return false
	}
	liveIdx, liveErr := buildRecallLiveIndexCtxErrWithSpaces(ctx, in.State, derived.entityNames, derived.excluded, in.SpaceDomains, snapSeq, deltaGen, memGen)
	if liveErr != nil {
		log.Printf("enkeep-memory: recall live index build failed (keeping previous index): %v", liveErr)
		return false
	}
	if liveIdx != nil && (ctx == nil || ctx.Err() == nil) && !a.isClosed() {
		return a.storeRecallIndex(idx, liveIdx, snapSeq, deltaGen, inputGen)
	}
	return false
}

// recallFeedbackSink serializes append-only, privacy-minimized feedback events.
type recallFeedbackSink struct {
	mu     sync.Mutex
	path   string
	bytes  int64
	events int
}

func (a *app) appendRecallFeedback(fb memsrc.RecallFeedback) {
	if a == nil || a.readOnly || a.dataDir == "" {
		return
	}
	a.recallFBmu.Lock()
	if a.recallFB == nil {
		a.recallFB = newRecallFeedbackSink(filepath.Join(a.dataDir, recallFeedbackFileName))
	}
	s := a.recallFB
	a.recallFBmu.Unlock()
	s.append(fb)
}

// newRecallFeedbackSink opens the append-only closure log and accounts for its
// existing size/event count so the rotation bounds are correct across restarts.
func newRecallFeedbackSink(path string) *recallFeedbackSink {
	s := &recallFeedbackSink{path: path}
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		s.bytes = info.Size()
		if data, err := os.ReadFile(path); err == nil {
			for _, b := range data {
				if b == '\n' {
					s.events++
				}
			}
		}
	}
	return s
}

func (s *recallFeedbackSink) append(fb memsrc.RecallFeedback) {
	if s == nil || s.path == "" {
		return
	}
	b, err := json.Marshal(fb)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.events >= recallFeedbackEventLimit || s.bytes >= recallFeedbackMaxBytes {
		// Rotate once: start a fresh log rather than growing unbounded.
		_ = os.Rename(s.path, s.path+".1")
		s.bytes = 0
		s.events = 0
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	n, _ := f.Write(append(b, '\n'))
	s.bytes += int64(n)
	s.events++
}

// ---- state -> RecallSource adapter ----

// BuildRecallIndexFromState is the thin adapter from the curated store state to
// the gate-driven projection. It is exported for tests and the publish worker.
func BuildRecallIndexFromState(st *store.State, tombstones []entry.LineageTombstone, opts memsrc.RecallIndexOptions) *memsrc.RecallIndex {
	return BuildRecallIndexFromInputs(RecallProjectionInputs{
		State:      st,
		Tombstones: tombstones,
	}, opts)
}

// BuildRecallIndexFromInputs projects state entries, contacts/graph relations,
// overview patterns, confirmed portrait claims (excluding health), active
// ledger rules, and verified legacy stances through the single unified recall
// pipeline.
func BuildRecallIndexFromInputs(in RecallProjectionInputs, opts memsrc.RecallIndexOptions) *memsrc.RecallIndex {
	return buildRecallIndexWithDerived(in, buildRecallSnapshotDerived(in, recallSnapshotKey{}), opts)
}

func buildRecallIndexWithDerived(in RecallProjectionInputs, derived *recallSnapshotDerived, opts memsrc.RecallIndexOptions) *memsrc.RecallIndex {
	return buildRecallIndexWithDerivedCtx(nil, in, derived, opts)
}

func buildRecallIndexWithDerivedCtx(ctx context.Context, in RecallProjectionInputs, derived *recallSnapshotDerived, opts memsrc.RecallIndexOptions) *memsrc.RecallIndex {
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	capHint := len(derived.sidecars)
	if in.State != nil {
		capHint += len(in.State.Entries)
	}
	sources := make([]memsrc.RecallSource, 0, capHint)
	if in.State != nil {
		scanned := 0
		for _, e := range in.State.Entries {
			if scanned&255 == 0 && ctx != nil && ctx.Err() != nil {
				return nil
			}
			scanned++
			if e == nil || derived.excluded.matchEntry(e) {
				continue
			}
			// Preserve people-card privacy line: only objective facts and
			// commitments enter recall unless user-authored.
			if e.Facet == entry.People && e.User == nil &&
				(e.Inferred || e.ReportedOnly || (e.Part != "" && e.Part != entry.PartFact && e.Part != entry.PartCommitment)) {
				continue
			}
			src := recallSourceFromEntryWithLookupSpaces(in.State, e, derived.entityNames, derived.excluded, in.SpaceDomains)
			if e.Deleted || e.MergedInto != "" {
				src.Tombstoned = true
			}
			if entryTombstoned(in.State, e, derived.excluded, in.Tombstones) {
				src.Tombstoned = true
			}
			sources = append(sources, src)
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	sources = append(sources, derived.sidecars...)
	if opts.SpaceDomains == nil && len(in.SpaceDomains) > 0 {
		opts.SpaceDomains = in.SpaceDomains
	}
	return memsrc.BuildRecallIndexCtx(ctx, sources, opts)
}

func collectRecallSidecarSources(in RecallProjectionInputs, entityNames map[string][]string, excluded excludedContactSet) []memsrc.RecallSource {
	var out []memsrc.RecallSource
	if in.State != nil {
		out = append(out, recallSourcesFromContactsAndGraph(in.State, entityNames, excluded, in.Tombstones)...)
	}
	out = append(out, recallSourcesFromOverviewWithSpaces(in.Overview, in.Tombstones, in.SpaceDomains)...)
	out = append(out, recallSourcesFromPortraitWithSpaces(in.Portrait, in.Tombstones, in.SpaceDomains)...)
	out = append(out, recallSourcesFromLedgerWithSpaces(in.Ledger, in.Tombstones, in.SpaceDomains)...)
	out = append(out, recallSourcesFromStancesWithSpaces(in.Stances, in.Tombstones, in.SpaceDomains)...)
	return out
}

func recallSourceFromEntry(st *store.State, e *entry.Entry) memsrc.RecallSource {
	excluded := excludedContactRefs(st)
	return recallSourceFromEntryWithLookupSpaces(st, e, buildRecallEntityNameLookup(st, excluded), excluded, nil)
}

// classifySingleEntryPrivacy delegates directly to memsrc.ClassifyRecallPrivacy
// using stack-backed buffers so 60k-entry live scans allocate zero heap per entry.
func classifySingleEntryPrivacy(e *entry.Entry, entityNames map[string][]string, spaceDomains map[string]string) memsrc.RecallPrivacyClass {
	if e == nil {
		return memsrc.RecallPrivacyPublicOrWork
	}
	spBuf := [1]string{e.OriginSpace}
	var spaces, cats []string
	if e.OriginSpace != "" {
		spaces = spBuf[:]
	}
	var catBuf [4]string
	if len(e.Categories) > 0 || e.Sensitive != "" {
		cats = catBuf[:0]
		for i := range e.Categories {
			if e.Categories[i].Name != "" {
				cats = append(cats, e.Categories[i].Name)
			}
		}
		if e.Sensitive != "" {
			cats = append(cats, e.Sensitive)
		}
	}
	var entBuf [16]string
	ents := entBuf[:0]
	for _, s := range [...]string{e.ID, e.Type, e.OriginVersion, e.WorkflowKind, e.LedgerRef, e.Updated, e.Last, e.Impact.Object} {
		if s != "" {
			ents = append(ents, s)
		}
	}
	ents = memsrc.AppendEntryEntityAnchors(ents, e, entityNames)
	textBuf := [8]string{e.Text, e.Situation, e.Choice, e.Object, e.TaskHint, e.Pitfall, e.Fix}
	texts := textBuf[:7]
	if e.User != nil && e.User.Text != "" {
		textBuf[7] = e.User.Text
		texts = textBuf[:8]
	}
	if len(e.Steps) > 0 {
		texts = append(texts, e.Steps...)
	}
	if len(e.AntiPatterns) > 0 {
		texts = append(texts, e.AntiPatterns...)
	}
	return memsrc.ClassifyRecallPrivacy(memsrc.RecallPrivacyInput{Domain: e.Domain, Categories: cats, OriginSpaces: spaces, Entities: ents, Texts: texts, SpaceDomains: spaceDomains})
}

// classifyEntryPrivacy returns the strictest privacy tier across e and all live,
// non-excluded-contact direct members.
func classifyEntryPrivacy(st *store.State, e *entry.Entry, entityNames map[string][]string, excluded excludedContactSet) memsrc.RecallPrivacyClass {
	return classifyEntryPrivacyWithSpaces(st, e, entityNames, excluded, nil)
}

func classifyEntryPrivacyWithSpaces(st *store.State, e *entry.Entry, entityNames map[string][]string, excluded excludedContactSet, spaceDomains map[string]string) memsrc.RecallPrivacyClass {
	cls := classifySingleEntryPrivacy(e, entityNames, spaceDomains)
	if cls == memsrc.RecallPrivacyBlock || e == nil || len(e.Members) == 0 || st == nil {
		return cls
	}
	for _, mid := range e.Members {
		me := st.Entries[mid]
		if me == nil || !me.Live() || excluded.matchEntry(me) {
			continue
		}
		if mcls := classifySingleEntryPrivacy(me, entityNames, spaceDomains); mcls > cls {
			cls = mcls
			if cls == memsrc.RecallPrivacyBlock {
				return cls
			}
		}
	}
	return cls
}

// entryResolvedEvidence returns e's own evidence or, for cluster entries whose
// own evidence slice is empty, a newly allocated slice of evidence collected
// from live, non-excluded-contact direct members.
func entryResolvedEvidence(st *store.State, e *entry.Entry, excluded excludedContactSet) []entry.Evidence {
	if e == nil {
		return nil
	}
	evs := st.EntryEvidence(e)
	if len(evs) > 0 || len(e.Members) == 0 || st == nil {
		return evs
	}
	var merged []entry.Evidence
	for _, mid := range e.Members {
		me := st.Entries[mid]
		if me == nil || !me.Live() || excluded.matchEntry(me) {
			continue
		}
		merged = append(merged, st.EntryEvidence(me)...)
	}
	return merged
}

func recallSourceFromEntryWithLookup(st *store.State, e *entry.Entry, entityNames map[string][]string, excluded excludedContactSet) memsrc.RecallSource {
	return recallSourceFromEntryWithLookupSpaces(st, e, entityNames, excluded, nil)
}

func recallSourceFromEntryWithLookupSpaces(st *store.State, e *entry.Entry, entityNames map[string][]string, excluded excludedContactSet, spaceDomains map[string]string) memsrc.RecallSource {
	bodyText := strings.TrimSpace(e.Text)
	if e.User != nil && strings.TrimSpace(e.User.Text) != "" {
		bodyText = strings.TrimSpace(e.User.Text)
	}
	if e.Facet == entry.People && e.Person != "" && bodyText != "" {
		if names := entityNames[strings.ToLower(strings.TrimSpace(e.Person))]; len(names) > 0 {
			primary := names[0]
			if primary != "" && !memsrc.ContainsQueryTokenFold(bodyText, strings.ToLower(primary)) {
				bodyText = primary + ": " + bodyText
			}
		}
	}
	var cats []string
	for _, c := range e.Categories {
		if c.Name != "" {
			cats = append(cats, c.Name)
		}
	}
	if e.Sensitive != "" {
		cats = append(cats, e.Sensitive)
	}
	cls := classifyEntryPrivacyWithSpaces(st, e, entityNames, excluded, spaceDomains)
	dom := memsrc.RecallPrivacyToWireDomain(e.Domain, cls)

	src := memsrc.RecallSource{
		ID:           e.ID,
		Facet:        string(e.Facet),
		MemoryClass:  string(e.MemoryClassV06),
		Text:         bodyText,
		Situation:    e.Situation,
		Choice:       e.Choice,
		Fix:          e.Fix,
		Pitfall:      e.Pitfall,
		Object:       e.Object,
		Domain:       dom,
		OriginSpace:  e.OriginSpace,
		SpaceDomains: spaceDomains,
		TaskType:     e.TaskType,
		TaskHint:     e.TaskHint,
		WorkflowKind: e.WorkflowKind,
		Steps:        e.Steps,
		AntiPatterns: e.AntiPatterns,
		LineageKey:   e.LedgerRef,
		SourceRef:    e.OriginVersion,
		UpdatedAt:    e.Updated,
		LastDay:      e.Last,
		FirstDay:     e.First,
		ActiveDays:   e.ActiveDays,
		Sessions:     e.Sessions,
		Count:        e.Count,
		Origin:       string(e.Origin),
		Flags:        e.Flags,
		Rejected:     !e.Live(),
		Durable:      e.Status == entry.Stable && !e.Inferred && !e.ReportedOnly,
		CounterCount: len(e.Counters),
	}
	// Prefer the v0.6 class; fall back to the legacy MemoryClass only when the
	// v0.6 field is absent. The condition must test the projected value, not
	// the legacy field.
	if src.MemoryClass == "" {
		src.MemoryClass = string(e.MemoryClass)
	}
	if e.User != nil || e.Pinned {
		src.UserEdited = true
		src.UserCorrected = e.User != nil
		src.Confirmed = e.Pinned
	}
	for _, v := range e.Verdicts {
		if v.Mark == "right" {
			src.Confirmed = true
			src.AgainstCount = 0
			if v.By == "user" {
				src.UserCorrected = true
			}
		}
		if v.Mark == "wrong" {
			src.AgainstCount++
		}
	}
	src.Categories = cats

	userEvidence, hasAgentEvidence := false, false
	ordinaryUserCount, s3Count := 0, 0
	var sessionClasses []string
	evs := entryResolvedEvidence(st, e, excluded)
	if len(evs) > src.Count {
		src.Count = len(evs)
	}
	var extraDays []string
	seenDays := map[string]bool{}
	for _, d := range src.ActiveDays {
		if d != "" {
			seenDays[d] = true
		}
	}
	for _, ev := range evs {
		if ev.Role == "user" || ev.Who == entry.WhoSelf {
			userEvidence = true
		}
		role := strings.ToLower(strings.TrimSpace(ev.Role))
		if role == "assistant" || role == "agent" || role == "agent_draft" || role == "bot" || strings.EqualFold(strings.TrimSpace(ev.Speaker), "agent") {
			hasAgentEvidence = true
		}
		var hint entry.SessionQuoteHint
		if st != nil {
			hint = st.QuoteHint(ev.Ref)
		}
		if sc := entry.ResolveEvidenceSessionProvenance(ev, hint).Class; sc != "" {
			sessionClasses = append(sessionClasses, string(sc))
		}
		if provenance.IsAgentSessionEvidence(ev.Source, ev.Ref) {
			s3Count++
		}
		if isOrdinaryUserEvidence(st, ev) {
			ordinaryUserCount++
		}
		if ev.Day != "" && len(seenDays) < 2 && !seenDays[ev.Day] {
			seenDays[ev.Day] = true
			extraDays = append(extraDays, ev.Day)
		}
	}
	if len(extraDays) > 0 {
		mergedDays := make([]string, 0, len(src.ActiveDays)+len(extraDays))
		mergedDays = append(mergedDays, src.ActiveDays...)
		mergedDays = append(mergedDays, extraDays...)
		src.ActiveDays = mergedDays
	}
	src.SpeakerUser = userEvidence
	src.AssistantOnly = hasAgentEvidence && !userEvidence && e.User == nil
	src.HasOrdinaryUserEvidence = ordinaryUserCount >= 1 && ordinaryUserCount >= s3Count
	// Preserve evidence session classes so Gate 3 blocks noise-only entries
	// when direct owner evidence does not meet or exceed S3 evidence count.
	src.SessionClasses = sessionClasses

	// Tool scope / error signature derivation for the narrowed pitfall family.
	if scope := deriveRecallToolScope(e); scope != "" {
		src.ToolScope = scope
		src.ErrorSigs = deriveRecallErrorSigs(e)
	} else if e.Facet == entry.Tools && !isPersonaMCPEntry(e) && (strings.TrimSpace(src.Text) != "" || strings.TrimSpace(src.Fix) != "") {
		// Operational environment procedures without a narrow cli:/host:/shell:/runtime:
		// O(1) tool-error scope participate in turn_open recall as rule_scoped
		// through the same six safety gates (without entering the O(1) error index).
		src.Kind = memsrc.RecallKindRuleScoped
		if strings.TrimSpace(src.Text) == "" {
			src.Text = strings.TrimSpace(src.Fix)
		}
	}
	// Prose workflow principles without structured Steps or explicit step
	// separators participate as scoped rules through the same six safety gates
	// instead of being discarded for lacking arrow syntax.
	if e.Facet == entry.Workflow && len(src.Steps) == 0 && !memsrc.HasMultiStepSeparator(firstNonEmptyStr(src.Choice, src.Text)) {
		src.Kind = memsrc.RecallKindRuleScoped
	}
	src.Entities = deriveRecallEntitiesWithLookup(e, entityNames)
	return src
}

// isOrdinaryUserEvidence reports whether ev comes from an allowlisted direct
// human channel (S1 assistant chat, S2 ask card, or S8 instant chat — never S3
// agent sessions, code-hosting comments, S12 ledger, or unknown channels),
// represents a direct non-excluded owner utterance, and carries no noise
// session class. Source and role checks run before st.QuoteHint so S3 and
// non-allowlisted rows skip the session-hint lookup.
func isOrdinaryUserEvidence(st *store.State, ev entry.Evidence) bool {
	channel := provenance.DirectHumanSourceClass(ev.Source, ev.Ref)
	if channel == "" {
		return false
	}
	role := strings.ToLower(strings.TrimSpace(ev.Role))
	if role != "" && role != "user" {
		return false
	}
	who := strings.TrimSpace(ev.Who)
	if channel == entry.SrcChat {
		// Group quote blocks in instant chats clear Who while leaving Role="user"
		// (curate/observe.go); require explicit self attribution on S8 chats.
		if who != entry.WhoSelf {
			return false
		}
	} else if role != "user" && who != entry.WhoSelf {
		return false
	}
	hint := st.QuoteHint(ev.Ref)
	if entry.IsExcludedOwnerQuote(ev, hint, entry.ProfileDefault) {
		return false
	}
	if memsrc.IsNoiseSessionClass(string(ev.SessionClass)) || memsrc.IsNoiseSessionClass(string(hint.SessionClass)) {
		return false
	}
	return true
}

func isPersonaMCPEntry(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	for _, s := range []string{e.Object, e.Type, e.Impact.Object, e.Pitfall, e.Text} {
		if s == "" {
			continue
		}
		if memsrc.ContainsQueryTokenFold(s, "mcp:persona") ||
			memsrc.ContainsQueryTokenFold(s, "persona_tool") ||
			memsrc.ContainsQueryTokenFold(s, "report_to_supervisor") {
			return true
		}
	}
	for _, sc := range e.Scopes {
		if memsrc.ContainsQueryTokenFold(sc.Name, "mcp:persona") {
			return true
		}
	}
	return false
}

func evidenceIDs(st *store.State, e *entry.Entry, excluded excludedContactSet) []string {
	evs := entryResolvedEvidence(st, e, excluded)
	out := make([]string, 0, len(evs))
	for _, ev := range evs {
		if ev.Ref != "" {
			out = append(out, ev.Ref)
		}
	}
	return out
}

func entryTexts(e *entry.Entry) []string {
	return []string{e.Text, e.Pitfall, e.Choice, e.Fix}
}

// deriveRecallToolScope normalizes an existing tool/host anchor into one of the
// four allowed families. It scans every anchor (and the pitfall text) for the
// Persona MCP blacklist first, then prefers an explicit family-prefixed scope
// and only falls back to conservative family inference. It never fabricates a
// scope for Persona's own MCP tools or for anchor-free prose.
func deriveRecallToolScope(e *entry.Entry) string {
	// Structured anchors only: free-text Pitfall must never be treated as a
	// scope token (it can contain phrases like "cli: something failed").
	structured := []string{e.Object, e.Type, e.Impact.Object}
	for _, sc := range e.Scopes {
		if sc.Kind == entry.ScopeObject {
			structured = append(structured, sc.Name)
		}
	}

	// Persona MCP blacklist is checked over structured anchors AND pitfall text
	// (a protocol error may only appear in the pitfall). This short-circuits
	// before any prefix matching so a persona error cannot synthesize a scope.
	allText := strings.ToLower(strings.Join(append(append([]string{}, structured...), e.Pitfall), " "))
	personaError := strings.Contains(allText, "mcp:persona") ||
		strings.Contains(allText, "persona_tool") ||
		strings.Contains(allText, "report_to_supervisor")
	if personaError {
		return ""
	}

	// Pass 1: explicit family-prefixed structured scopes, normalized to one token.
	for _, c := range structured {
		tok := normalizeScopeToken(c)
		if tok == "" || memsrc.IsBlacklistedToolScope(tok) {
			continue
		}
		for _, fam := range []string{"cli:", "host:", "shell:", "runtime:"} {
			if strings.HasPrefix(tok, fam) && len(tok) > len(fam) {
				return tok
			}
		}
	}

	// Pass 2: conservative family inference from structured anchors only.
	blob := strings.ToLower(strings.Join(structured, " "))
	switch {
	case strings.Contains(blob, "ssh") || strings.Contains(blob, "remote host") || strings.Contains(blob, "host-"):
		return "host:" + firstAnchorToken(structured)
	case strings.Contains(blob, "docker") || strings.Contains(blob, "container") || strings.Contains(blob, "podman"):
		return "runtime:" + firstAnchorToken(structured)
	case strings.Contains(blob, "zsh") || strings.Contains(blob, "bash") || strings.Contains(blob, "heredoc") || strings.Contains(blob, "alias"):
		return "shell:" + firstAnchorToken(structured)
	case strings.Contains(blob, "git"):
		return "cli:git"
	}
	return ""
}

// normalizeScopeToken lower-cases an anchor and collapses it to a single
// allowed token (family prefixes and [a-z0-9._:-]).
func normalizeScopeToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == ':' || r == '_' || r == '.' || r == '-':
			b.WriteRune(r)
		case r == ' ' || r == '\t':
			b.WriteByte('-')
		default:
			// Drop punctuation / path separators that are not scope tokens.
		}
	}
	return strings.Trim(b.String(), ":-._-")
}

func firstAnchorToken(candidates []string) string {
	for _, c := range candidates {
		c = normalizeScopeToken(c)
		if c != "" && len(c) <= 48 && !strings.Contains(c, ":") {
			return c
		}
	}
	return "env"
}

func deriveRecallErrorSigs(e *entry.Entry) []string {
	raw := strings.TrimSpace(e.Pitfall)
	if raw == "" {
		raw = strings.TrimSpace(e.Text)
	}
	if raw == "" {
		return nil
	}
	sig := memsrc.NormalizeErrorSignature(raw)
	if sig == "" {
		return nil
	}
	return []string{sig}
}

func isContactExcluded(c *entry.Contact) bool {
	return c == nil || c.Manual == "removed" || c.PortraitTier == "excluded"
}

// excludedContactSet holds the single excluded-contact lookup built once per
// projection or live query: IDs always exclude; names/aliases exclude unless
// another active contact shares that same name/alias.
type excludedContactSet map[string]bool

func excludedContactRefs(st *store.State) excludedContactSet {
	if st == nil || len(st.Contacts) == 0 {
		return nil
	}
	var out excludedContactSet
	put := func(v string) {
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			if out == nil {
				out = excludedContactSet{}
			}
			out[v] = true
		}
	}
	for _, c := range st.Contacts {
		if c != nil && isContactExcluded(c) {
			put(c.Name)
			for _, al := range c.Aliases {
				put(al)
			}
		}
	}
	if len(out) > 0 {
		for _, c := range st.Contacts {
			if !isContactExcluded(c) {
				delete(out, strings.ToLower(strings.TrimSpace(c.Name)))
				for _, al := range c.Aliases {
					delete(out, strings.ToLower(strings.TrimSpace(al)))
				}
			}
		}
	}
	for k, c := range st.Contacts {
		if isContactExcluded(c) {
			put(k)
			if c != nil {
				put(c.Person)
			}
		}
	}
	return out
}

func (ex excludedContactSet) matchRef(v string) bool {
	return len(ex) > 0 && v != "" && ex[strings.ToLower(strings.TrimSpace(v))]
}

func (ex excludedContactSet) matchEntry(e *entry.Entry) bool {
	return len(ex) > 0 && e != nil && ex.matchRef(e.Person)
}

func (ex excludedContactSet) matchGraphNode(id string, n *store.Node) bool {
	if len(ex) == 0 || n == nil {
		return false
	}
	if ex.matchRef(id) || ex.matchRef(n.Name) {
		return true
	}
	for _, ref := range n.Refs {
		if ex.matchRef(ref) {
			return true
		}
	}
	for _, al := range n.Aliases {
		if ex.matchRef(al.Name) {
			return true
		}
	}
	return false
}

func deriveRecallEntitiesWithLookup(e *entry.Entry, entityNames map[string][]string) []string {
	var rawBuf [16]string
	raw := memsrc.AppendEntryEntityAnchors(rawBuf[:0], e, entityNames)
	if sp := strings.TrimSpace(e.OriginSpace); sp != "" {
		raw = append(raw, "space:"+sp)
	}
	var out []string
	seen := make(map[string]bool, len(raw))
	for _, v := range raw {
		v = strings.ToLower(strings.TrimSpace(v))
		if v != "" && !seen[v] && !memsrc.IsOpaqueRecallRef(v) {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// buildRecallEntityNameLookup builds a read-only map from canonical entity keys
// (e.g. "person:<id>", "project:<id>", graph node IDs) to display names and
// aliases so name-based queries resolve against structured references.
func buildRecallEntityNameLookup(st *store.State, excluded excludedContactSet) map[string][]string {
	if st == nil {
		return nil
	}
	out := map[string][]string{}
	addNames := func(key string, names ...string) {
		key = strings.ToLower(strings.TrimSpace(key))
		if key == "" {
			return
		}
		cur := out[key]
		for _, n := range names {
			n = strings.TrimSpace(n)
			if n == "" {
				continue
			}
			dup := false
			for _, existing := range cur {
				if strings.EqualFold(existing, n) {
					dup = true
					break
				}
			}
			if !dup {
				cur = append(cur, n)
			}
		}
		if len(cur) > 0 {
			out[key] = cur
		}
	}
	for k, c := range st.Contacts {
		if isContactExcluded(c) {
			continue
		}
		names := append([]string{c.Name}, c.Aliases...)
		addNames(k, names...)
		if c.Person != "" {
			addNames(c.Person, names...)
		}
	}
	if st.Exits != nil {
		for _, pr := range st.Exits.Projects {
			names := append([]string{pr.Name}, pr.Aliases...)
			if pr.ID != "" {
				addNames("project:"+pr.ID, names...)
				addNames(pr.ID, names...)
			}
		}
	}
	if st.Graph != nil {
		for id, n := range st.Graph.Nodes {
			if n == nil || n.MergedInto != "" || n.Status == "not_entity" || excluded.matchGraphNode(id, n) {
				continue
			}
			names := make([]string, 0, 1+len(n.Aliases))
			if n.Name != "" {
				names = append(names, n.Name)
			}
			for _, al := range n.Aliases {
				if al.Name != "" {
					names = append(names, al.Name)
				}
			}
			addNames(id, names...)
			for _, ref := range n.Refs {
				addNames(ref, names...)
			}
		}
	}
	return out
}

// recallSourcesFromContactsAndGraph projects active, non-expired, non-health
// graph relations into the shared entity_fact / person_profile pools, skipping
// any removed or excluded contacts via the shared excludedContactSet.
func recallSourcesFromContactsAndGraph(st *store.State, entityNames map[string][]string, excluded excludedContactSet, tombstones []entry.LineageTombstone) []memsrc.RecallSource {
	if st == nil || st.Graph == nil || len(st.Graph.Assertions) == 0 {
		return nil
	}
	g := st.Graph
	ids := make([]string, 0, len(g.Assertions))
	for id := range g.Assertions {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	nodeLabel := func(nodeID string) (string, []string) {
		resID := g.Resolve(nodeID)
		n := g.Nodes[resID]
		if n == nil || n.Status == "not_entity" || excluded.matchGraphNode(resID, n) {
			return "", nil
		}
		names := make([]string, 0, 2+len(n.Aliases))
		if n.Name != "" {
			names = append(names, n.Name)
		}
		for _, al := range n.Aliases {
			if al.Name != "" {
				names = append(names, al.Name)
			}
		}
		for _, ref := range n.Refs {
			if !memsrc.IsOpaqueRecallRef(ref) {
				names = append(names, ref)
			}
			for _, extra := range entityNames[strings.ToLower(strings.TrimSpace(ref))] {
				if !memsrc.IsOpaqueRecallRef(extra) {
					names = append(names, extra)
				}
			}
		}
		label := strings.TrimSpace(n.Name)
		if label == "" && len(names) > 0 {
			label = names[0]
		}
		return label, names
	}

	var out []memsrc.RecallSource
	for _, id := range ids {
		a := g.Assertions[id]
		if a == nil || a.Status != "active" || strings.TrimSpace(a.ValidTo) != "" {
			continue
		}
		pred := strings.TrimSpace(a.P)
		if pred == "" || strings.EqualFold(pred, "collaborates_with") {
			continue
		}
		sLabel, sNames := nodeLabel(a.S)
		oLabel, oNames := nodeLabel(a.O)
		if sLabel == "" || oLabel == "" {
			continue
		}
		text := sLabel + " " + pred + " " + oLabel
		if role := strings.TrimSpace(a.Attrs["role"]); role != "" {
			text += " (" + role + ")"
		}
		if len(tombstones) > 0 && matchesAnyLineageTombstone(a.ID, []string{a.ID, "graph:" + a.ID}, []string{text}, tombstones) {
			continue
		}
		cats := make([]string, 0, 1+2*len(a.Attrs))
		cats = append(cats, pred)
		for k, v := range a.Attrs {
			cats = append(cats, k, v)
		}
		cls := memsrc.ClassifyRecallPrivacy(memsrc.RecallPrivacyInput{Categories: cats, Texts: []string{text}})
		if cls == memsrc.RecallPrivacyBlock {
			continue
		}
		dom := memsrc.RecallPrivacyToWireDomain("", cls)
		taskType := ""
		kind := memsrc.RecallKindEntityFact
		if dom == memsrc.WireDomainLife {
			taskType = "personal_affair"
			sNode := g.Nodes[g.Resolve(a.S)]
			oNode := g.Nodes[g.Resolve(a.O)]
			if (sNode != nil && sNode.Type == "person") || (oNode != nil && oNode.Type == "person") {
				kind = memsrc.RecallKindPersonProfile
			}
		}
		ents := make([]string, 0, len(sNames)+len(oNames)+1)
		ents = append(ents, sNames...)
		ents = append(ents, oNames...)
		ents = append(ents, pred)
		confirmed := a.Source == "user" || a.Source == "kb_import" || a.Confidence == "high"
		count := len(a.Evidence)
		if count == 0 {
			count = 1
		}
		out = append(out, memsrc.RecallSource{
			ID:         "graph:" + a.ID,
			Kind:       kind,
			Facet:      "world",
			Text:       text,
			Domain:     dom,
			Categories: cats,
			TaskType:   taskType,
			LineageKey: a.ID,
			SourceRef:  "contact:graph",
			UpdatedAt:  firstNonEmptyStr(a.Observed, a.ValidFrom),
			LastDay:    firstNonEmptyStr(a.Observed, a.ValidFrom),
			Count:      count,
			Confirmed:  confirmed,
			Entities:   ents,
		})
	}
	return out
}

func recallSourcesFromOverview(ov *overview.State, tombstones []entry.LineageTombstone) []memsrc.RecallSource {
	return recallSourcesFromOverviewWithSpaces(ov, tombstones, nil)
}

func recallSourcesFromOverviewWithSpaces(ov *overview.State, tombstones []entry.LineageTombstone, spaceDomains map[string]string) []memsrc.RecallSource {
	if ov == nil || len(ov.Patterns) == 0 {
		return nil
	}
	ids := make([]string, 0, len(ov.Patterns))
	for id := range ov.Patterns {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	out := make([]memsrc.RecallSource, 0, len(ids))
	for _, id := range ids {
		p := ov.Patterns[id]
		if p == nil || !p.Used() || p.Withdrawn != "" {
			continue
		}
		text := overviewPatternText(p)
		if text == "" {
			continue
		}
		cats := append(append(append([]string(nil), p.Categories...), p.Subjects...), p.Dimension)
		cls := memsrc.ClassifyRecallPrivacy(memsrc.RecallPrivacyInput{Categories: cats, OriginSpaces: []string{p.OriginSpace}, Texts: []string{text, p.Situation, p.Choice}, SpaceDomains: spaceDomains})
		if cls == memsrc.RecallPrivacyBlock {
			continue
		}
		if len(tombstones) > 0 && matchesAnyLineageTombstone(p.ID, appendSidecarTombstoneIDs(p.EvidenceIDs, p.ID, "ov:"+p.ID), []string{text, p.Choice}, tombstones) {
			continue
		}
		kind := memsrc.RecallKindStanceTension
		switch p.KindOf() {
		case overview.KindContract, overview.KindOpsRunbook:
			kind = memsrc.RecallKindRuleScoped
		case overview.KindProfileCore:
			kind = memsrc.RecallKindPersonProfile
		}
		dom := memsrc.RecallPrivacyToWireDomain("", cls)
		ents := make([]string, 0, len(p.Subjects)+3)
		ents = append(ents, p.Subjects...)
		if p.Dimension != "" {
			ents = append(ents, "dim:"+p.Dimension)
		}
		if p.OriginSpace != "" {
			ents = append(ents, "space:"+p.OriginSpace)
		}
		count := max(p.SourcesCount, p.ScenesCount, 2)
		out = append(out, memsrc.RecallSource{
			ID:           "ov:" + p.ID,
			Kind:         kind,
			Facet:        p.Facet,
			Text:         text,
			Situation:    p.Situation,
			Choice:       p.Choice,
			Domain:       dom,
			OriginSpace:  p.OriginSpace,
			SpaceDomains: spaceDomains,
			Categories:   p.Categories,
			TaskType:     overviewPatternTaskType(p, dom),
			TaskHint:     firstNonEmptyStr(p.Situation, p.Dimension, p.RuleType),
			LineageKey:   p.ID,
			SourceRef:    "overview:" + p.KindOf(),
			UpdatedAt:    firstNonEmptyStr(p.UpdatedAt, p.LastEvidence),
			LastDay:      p.LastEvidence,
			ActiveDays:   p.ActiveWeeks,
			Sessions:     count,
			Count:        count,
			CounterCount: len(p.CounterIDs),
			Confirmed:    p.Lifecycle == overview.Core || p.Rooted || p.Hard,
			Entities:     ents,
		})
	}
	return out
}

func recallSourcesFromPortrait(pt *portrait.Portrait, tombstones []entry.LineageTombstone) []memsrc.RecallSource {
	return recallSourcesFromPortraitWithSpaces(pt, tombstones, nil)
}

func recallSourcesFromPortraitWithSpaces(pt *portrait.Portrait, tombstones []entry.LineageTombstone, spaceDomains map[string]string) []memsrc.RecallSource {
	if pt == nil || len(pt.Sections) == 0 {
		return nil
	}
	var out []memsrc.RecallSource
	for _, sec := range pt.Sections {
		dim := strings.ToLower(strings.TrimSpace(sec.Dimension))
		kind, defaultDom, defaultTaskType := portraitDimensionMapping(dim)
		if kind == "" {
			continue
		}
		for _, cl := range sec.Claims {
			if cl.Status != entry.PortraitStatusConfirmed {
				continue
			}
			text := cl.Shown()
			if text == "" {
				continue
			}
			cats := append(append([]string{dim}, cl.Categories...), cl.Subjects...)
			cls := memsrc.ClassifyRecallPrivacy(memsrc.RecallPrivacyInput{Domain: defaultDom, Categories: cats, OriginSpaces: []string{cl.OriginSpace}, Texts: []string{text}, SpaceDomains: spaceDomains})
			if cls == memsrc.RecallPrivacyBlock {
				continue
			}
			lineage := firstNonEmptyStr(cl.LedgerRef, cl.ID)
			if len(tombstones) > 0 && matchesAnyLineageTombstone(lineage, appendSidecarTombstoneIDs(cl.EvidenceIDs, cl.ID, "pt:"+cl.ID), []string{text}, tombstones) {
				continue
			}
			dom := memsrc.RecallPrivacyToWireDomain(defaultDom, cls)
			ents := make([]string, 0, len(cl.Subjects)+2)
			ents = append(ents, cl.Subjects...)
			ents = append(ents, "dim:"+dim)
			if cl.OriginSpace != "" {
				ents = append(ents, "space:"+cl.OriginSpace)
			}
			out = append(out, memsrc.RecallSource{
				ID:           "pt:" + cl.ID,
				Kind:         kind,
				Facet:        "persona",
				Text:         text,
				Domain:       dom,
				OriginSpace:  cl.OriginSpace,
				SpaceDomains: spaceDomains,
				Categories:   cl.Categories,
				TaskType:     defaultTaskType,
				TaskHint:     dim,
				LineageKey:   lineage,
				SourceRef:    "portrait:" + dim,
				UpdatedAt:    cl.UpdatedAt,
				LastDay:      cl.UpdatedAt,
				Count:        2,
				Sessions:     2,
				Confirmed:    true,
				UserEdited:   cl.UserEdit != nil,
				Entities:     ents,
			})
		}
	}
	return out
}

func recallSourcesFromLedger(led *ledger.State, tombstones []entry.LineageTombstone) []memsrc.RecallSource {
	return recallSourcesFromLedgerWithSpaces(led, tombstones, nil)
}

func recallSourcesFromLedgerWithSpaces(led *ledger.State, tombstones []entry.LineageTombstone, spaceDomains map[string]string) []memsrc.RecallSource {
	if led == nil || len(led.Rules) == 0 {
		return nil
	}
	ids := make([]string, 0, len(led.Rules))
	for id := range led.Rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	out := make([]memsrc.RecallSource, 0, len(ids))
	for _, id := range ids {
		r := led.Rules[id]
		if r == nil || r.MergedInto != "" || !r.Status.StandingEligible() {
			continue
		}
		text := r.EffectiveText()
		if text == "" {
			continue
		}
		if sit := strings.TrimSpace(r.Situation); sit != "" && !strings.Contains(strings.ToLower(text), strings.ToLower(sit)) {
			text = sit + ": " + text
		}
		rawDom := ""
		sc := strings.ToLower(strings.TrimSpace(r.Scope))
		if strings.HasPrefix(sc, "project:") || strings.HasPrefix(sc, "runtime:") {
			rawDom = memsrc.WireDomainWork
		}
		cats := append(append(append([]string(nil), r.Categories...), r.Subjects...), r.ScenarioTags...)
		cls := memsrc.ClassifyRecallPrivacy(memsrc.RecallPrivacyInput{Domain: rawDom, Categories: cats, OriginSpaces: []string{r.OriginSpace}, Texts: []string{text, r.Situation}, SpaceDomains: spaceDomains})
		if cls == memsrc.RecallPrivacyBlock {
			continue
		}
		if len(tombstones) > 0 && matchesAnyLineageTombstone(r.ID, appendSidecarTombstoneIDs(r.EvidenceIDs, r.ID, "led:"+r.ID), []string{text, r.Text}, tombstones) {
			continue
		}
		kind := memsrc.RecallKindRuleScoped
		if r.Kind == ledger.KindPrinciple {
			kind = memsrc.RecallKindStanceTension
		}
		dom := memsrc.RecallPrivacyToWireDomain(rawDom, cls)
		ents := make([]string, 0, len(r.Subjects)+len(r.ScenarioTags)+3)
		ents = append(ents, r.Subjects...)
		ents = append(ents, r.ScenarioTags...)
		if rawScope := strings.TrimSpace(r.Scope); rawScope != "" && rawScope != "global" {
			ents = append(ents, rawScope)
			if _, rest, ok := strings.Cut(rawScope, ":"); ok && rest != "" {
				ents = append(ents, rest)
			}
		}
		if r.OriginSpace != "" {
			ents = append(ents, "space:"+r.OriginSpace)
		}
		count := max(r.EvidenceCount, 2)
		confirmed := r.Status == ledger.StatusHard || entry.HasConfirmedBy(r.ConfirmedBy) || r.UserEdited
		out = append(out, memsrc.RecallSource{
			ID:           "led:" + r.ID,
			Kind:         kind,
			Facet:        "interaction",
			Text:         text,
			Situation:    r.Situation,
			Domain:       dom,
			OriginSpace:  r.OriginSpace,
			SpaceDomains: spaceDomains,
			Categories:   r.Categories,
			TaskHint:     firstNonEmptyStr(r.Situation, string(r.Kind)),
			LineageKey:   r.ID,
			SourceRef:    "ledger:" + firstNonEmptyStr(r.Scope, "global"),
			UpdatedAt:    r.LastEvidenceAt,
			LastDay:      r.LastEvidenceAt,
			ActiveDays:   r.DistinctDays,
			Sessions:     count,
			Count:        count,
			CounterCount: r.CounterCount,
			Confirmed:    confirmed,
			UserEdited:   r.UserEdited,
			Entities:     ents,
		})
	}
	return filterEffectiveLedgerRecallSources(led, tombstones, out)
}

func filterEffectiveLedgerRecallSources(led *ledger.State, tombstones []entry.LineageTombstone, srcs []memsrc.RecallSource) []memsrc.RecallSource {
	if led == nil || len(srcs) == 0 {
		return srcs
	}
	sup := led.SupersededRuleSetWithTombstones(tombstones)
	kept := srcs[:0]
	for _, src := range srcs {
		r := led.Rules[src.LineageKey]
		if r == nil || !r.Active() || led.IsRuleTombstonedWithExtra(r, tombstones) || sup[r.ID] {
			continue
		}
		kept = append(kept, src)
	}
	return kept
}

// recallSourcesFromStances projects only published, active, non-superseded
// StanceExportView records from the immutable curator snapshot (respecting
// stance_layer off|shadow|on without reading stances-state.json from disk).
func recallSourcesFromStances(views []entry.StanceExportView, tombstones []entry.LineageTombstone) []memsrc.RecallSource {
	return recallSourcesFromStancesWithSpaces(views, tombstones, nil)
}

func recallSourcesFromStancesWithSpaces(views []entry.StanceExportView, tombstones []entry.LineageTombstone, spaceDomains map[string]string) []memsrc.RecallSource {
	if len(views) == 0 {
		return nil
	}
	superseded := make(map[string]bool)
	for _, v := range views {
		if v.Supersedes == "" {
			continue
		}
		if (v.Status == "" || v.Status == "active") && (v.RecordStatus == "" || v.RecordStatus == "active") {
			superseded[v.Supersedes] = true
		}
	}

	sorted := append([]entry.StanceExportView(nil), views...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	var out []memsrc.RecallSource
	for _, v := range sorted {
		if v.ID == "" || superseded[v.ID] || !v.SpeakerVerified ||
			(v.Status != "" && v.Status != "active") ||
			(v.RecordStatus != "" && v.RecordStatus != "active") {
			continue
		}
		summary := strings.TrimSpace(v.Text)
		if summary == "" {
			continue
		}
		text := summary
		if topic := strings.TrimSpace(v.Topic); topic != "" && !strings.Contains(strings.ToLower(summary), strings.ToLower(topic)) {
			text = topic + ": " + summary
		}
		spaces := []string{v.OriginSpace}
		if v.Where != nil {
			for _, pl := range v.Where.Places {
				spaces = append(spaces, pl.ID, pl.Name)
			}
			for _, pl := range v.Where.Reincluded {
				spaces = append(spaces, pl.ID, pl.Name)
			}
		}
		cls := memsrc.ClassifyRecallPrivacy(memsrc.RecallPrivacyInput{Domain: v.Domain, Categories: v.Subjects, OriginSpaces: spaces, Texts: []string{text, v.Topic}, SpaceDomains: spaceDomains})
		if cls == memsrc.RecallPrivacyBlock {
			continue
		}
		if len(tombstones) > 0 && matchesAnyLineageTombstone(v.ID, []string{v.ID, "st:" + v.ID}, []string{text, summary}, tombstones) {
			continue
		}
		dom := memsrc.RecallPrivacyToWireDomain(v.Domain, cls)
		tt := "open_deliberation"
		if dom == memsrc.WireDomainLife {
			tt = "personal_affair"
		}
		ents := make([]string, 0, 1+len(v.Subjects))
		if v.Topic != "" {
			ents = append(ents, v.Topic)
		}
		for _, sub := range v.Subjects {
			if sub != "" {
				ents = append(ents, sub)
				if strings.HasPrefix(sub, "project:") {
					ents = append(ents, strings.TrimPrefix(sub, "project:"))
				}
			}
		}
		out = append(out, memsrc.RecallSource{
			ID:           "st:" + v.ID,
			Kind:         memsrc.RecallKindStanceTension,
			Facet:        "judgement",
			Text:         text,
			Domain:       dom,
			OriginSpace:  v.OriginSpace,
			SpaceDomains: spaceDomains,
			TaskType:     tt,
			TaskHint:     v.Topic,
			LineageKey:   v.ID,
			SourceRef:    "stance:" + firstNonEmptyStr(v.Layer, "stance"),
			UpdatedAt:    v.UpdatedAt,
			LastDay:      v.UpdatedAt,
			Count:        2,
			Sessions:     2,
			Confirmed:    v.Confidence == "high" || v.Confidence == "medium",
			SpeakerUser:  true,
			Entities:     ents,
		})
	}
	return out
}

func portraitDimensionMapping(dim string) (kind, domain, taskType string) {
	switch dim {
	case entry.PortraitDimThinkingDecision, entry.PortraitDimValuesBeliefs:
		return memsrc.RecallKindStanceTension, memsrc.WireDomainGeneral, "open_deliberation"
	case entry.PortraitDimGuardrails:
		return memsrc.RecallKindRuleScoped, memsrc.WireDomainGeneral, ""
	case entry.PortraitDimCommunicationCognition:
		return memsrc.RecallKindPersonProfile, memsrc.WireDomainGeneral, "open_deliberation"
	case entry.PortraitDimIdentityStage:
		return memsrc.RecallKindPersonProfile, memsrc.WireDomainGeneral, ""
	case entry.PortraitDimNonWorkInterests, entry.PortraitDimRelationshipsFamily, entry.PortraitDimEmotionStress:
		// Private life profiles are strictly query/entity-driven; never stamp
		// a blanket task_type that would drag unrelated personal items in.
		return memsrc.RecallKindPersonProfile, memsrc.WireDomainLife, ""
	case entry.PortraitDimFinanceLegal:
		return memsrc.RecallKindEntityFact, memsrc.WireDomainLife, ""
	default:
		return "", "", ""
	}
}

func overviewPatternText(p *overview.Pattern) string {
	if t := strings.TrimSpace(p.Text); t != "" {
		return t
	}
	if c := strings.TrimSpace(p.Choice); c != "" {
		if s := strings.TrimSpace(p.Situation); s != "" {
			return s + ": " + c
		}
		return c
	}
	if len(p.Poles) > 0 {
		var parts []string
		for _, pole := range p.Poles {
			if w := strings.TrimSpace(pole.When); w != "" && strings.TrimSpace(pole.Choice) != "" {
				parts = append(parts, w+" -> "+strings.TrimSpace(pole.Choice))
			}
		}
		return strings.Join(parts, "; ")
	}
	return ""
}

func overviewPatternTaskType(p *overview.Pattern, dom string) string {
	if dom == memsrc.WireDomainLife {
		return "personal_affair"
	}
	switch strings.ToLower(strings.TrimSpace(p.Dimension)) {
	case "decision", "thinking", "communication", "attention", "reaction":
		return "open_deliberation"
	}
	switch strings.ToLower(strings.TrimSpace(p.RuleType)) {
	case "dispatch", "report":
		return "cross_party_coord"
	case "correction":
		return "problem_discovery"
	}
	if p.IsPrinciple() {
		return "open_deliberation"
	}
	return ""
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

type liveRecallHit struct {
	e     *entry.Entry
	score int
}

type liveScanCand struct {
	e          *entry.Entry
	sidecarIdx int
	termMask   uint64
	entMask    uint16
	projMask   uint16
}

// QueryLiveRecallCandidatesFromInputs is a context-free wrapper over
// QueryLiveRecallCandidatesFromInputsCtx.
func QueryLiveRecallCandidatesFromInputs(in RecallProjectionInputs, req memsrc.RecallRequest, opts memsrc.RecallIndexOptions) ([]memsrc.RecallItem, *memsrc.RecallCorpusStats) {
	return QueryLiveRecallCandidatesFromInputsCtx(context.Background(), in, req, opts)
}

// QueryLiveRecallCandidatesFromInputsCtx builds a compact live inverted index
// for in and evaluates req through the single production inverted-index path.
// Live lookup intentionally does not support ToolScopes; tool-scope matching
// runs on the hot index only.
func QueryLiveRecallCandidatesFromInputsCtx(ctx context.Context, in RecallProjectionInputs, req memsrc.RecallRequest, opts memsrc.RecallIndexOptions) ([]memsrc.RecallItem, *memsrc.RecallCorpusStats) {
	if in.State == nil && in.Overview == nil && in.Portrait == nil && in.Ledger == nil && len(in.Stances) == 0 {
		return nil, nil
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, nil
	}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{})
	inv := buildRecallLiveIndexCtxWithSpaces(ctx, in.State, derived.entityNames, derived.excluded, in.SpaceDomains, 0, 0, 0)
	if inv == nil && ctx != nil && ctx.Err() != nil {
		return nil, nil
	}
	return queryLiveRecallCandidatesWithIndex(ctx, inv, in, derived, req, opts)
}

func projectExplicitLiveIDs(in RecallProjectionInputs, wantIDs map[string]bool, derived *recallSnapshotDerived, allowLife bool, opts memsrc.RecallIndexOptions, day string) []memsrc.RecallItem {
	if len(wantIDs) == 0 {
		return nil
	}
	wantLower := make(map[string]bool, len(wantIDs))
	for id := range wantIDs {
		wantLower[strings.ToLower(id)] = true
	}
	var out []memsrc.RecallItem
	seen := make(map[string]bool, len(wantIDs))
	matchedWant := make(map[string]bool, len(wantIDs))
	projectEntry := func(e *entry.Entry) bool {
		if e == nil || seen[e.ID] || !liveEligibleEntryWithSpaces(in.State, e, derived.entityNames, derived.excluded, in.SpaceDomains, allowLife) {
			return false
		}
		src := recallSourceFromEntryWithLookupSpaces(in.State, e, derived.entityNames, derived.excluded, in.SpaceDomains)
		if entryTombstoned(in.State, e, derived.excluded, in.Tombstones) {
			src.Tombstoned = true
		}
		if it, _, ok := memsrc.ProjectRecallSource(src, opts, day); ok {
			out = append(out, it)
			seen[it.ID] = true
			return true
		}
		return false
	}

	if in.State != nil {
		for id := range wantIDs {
			if e := in.State.Entries[id]; e != nil {
				matchedWant[strings.ToLower(id)] = true
				projectEntry(e)
			}
		}
	}
	for i, src := range derived.sidecars {
		cls := derived.sidecarCls[i]
		if cls == memsrc.RecallPrivacyBlock || (cls == memsrc.RecallPrivacyOwnerPrivate && !allowLife) {
			continue
		}
		idKey := strings.ToLower(src.ID)
		lkKey := strings.ToLower(strings.TrimSpace(src.LineageKey))
		if !wantLower[idKey] && (lkKey == "" || !wantLower[lkKey]) {
			continue
		}
		if !seen[src.ID] {
			if it, _, ok := memsrc.ProjectRecallSource(src, opts, day); ok {
				out = append(out, it)
				seen[it.ID] = true
				if wantLower[idKey] {
					matchedWant[idKey] = true
				}
				if lkKey != "" && wantLower[lkKey] {
					matchedWant[lkKey] = true
				}
			}
		}
	}
	if in.State != nil && len(matchedWant) < len(wantLower) {
		for _, e := range in.State.Entries {
			if e == nil || e.LedgerRef == "" {
				continue
			}
			lk := strings.ToLower(strings.TrimSpace(e.LedgerRef))
			if wantLower[lk] && !matchedWant[lk] {
				projectEntry(e)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func liveEligibleEntry(st *store.State, e *entry.Entry, entityNames map[string][]string, excluded excludedContactSet, allowLife bool) bool {
	return liveEligibleEntryWithSpaces(st, e, entityNames, excluded, nil, allowLife)
}

func liveEligibleEntryWithSpaces(st *store.State, e *entry.Entry, entityNames map[string][]string, excluded excludedContactSet, spaceDomains map[string]string, allowLife bool) bool {
	_, ok := liveEligibleEntryClassWithSpaces(st, e, entityNames, excluded, spaceDomains, allowLife)
	return ok
}

func liveEligibleEntryClass(st *store.State, e *entry.Entry, entityNames map[string][]string, excluded excludedContactSet, allowLife bool) (memsrc.RecallPrivacyClass, bool) {
	return liveEligibleEntryClassWithSpaces(st, e, entityNames, excluded, nil, allowLife)
}

func liveEligibleEntryClassWithSpaces(st *store.State, e *entry.Entry, entityNames map[string][]string, excluded excludedContactSet, spaceDomains map[string]string, allowLife bool) (memsrc.RecallPrivacyClass, bool) {
	if e == nil || !e.Live() || excluded.matchEntry(e) {
		return memsrc.RecallPrivacyBlock, false
	}
	if e.Facet == entry.People && e.User == nil &&
		(e.Inferred || e.ReportedOnly || (e.Part != "" && e.Part != entry.PartFact && e.Part != entry.PartCommitment)) {
		return memsrc.RecallPrivacyBlock, false
	}
	// Fail-closed fast reject: when life is disallowed, any non-public domain
	// classifies as either Block (health) or OwnerPrivate (life), so skip body scan.
	if !allowLife && !memsrc.IsKnownPublicRecallDomain(e.Domain) {
		return memsrc.RecallPrivacyBlock, false
	}
	if e.Text == "" && (e.User == nil || e.User.Text == "") &&
		e.Fix == "" && e.Choice == "" && e.TaskHint == "" && e.Pitfall == "" && len(e.Steps) == 0 {
		return memsrc.RecallPrivacyBlock, false
	}
	cls := classifyEntryPrivacyWithSpaces(st, e, entityNames, excluded, spaceDomains)
	if cls == memsrc.RecallPrivacyBlock || (cls == memsrc.RecallPrivacyOwnerPrivate && !allowLife) {
		return cls, false
	}
	return cls, true
}

func entryTombstoned(st *store.State, e *entry.Entry, excluded excludedContactSet, tombstones []entry.LineageTombstone) bool {
	if len(tombstones) == 0 || e == nil {
		return false
	}
	if store.IsEntrySuppressedByTombstones(e, e.ID, tombstones) {
		return true
	}
	return matchesAnyLineageTombstone(e.LedgerRef, evidenceIDs(st, e, excluded), entryTexts(e), tombstones)
}

func appendSidecarTombstoneIDs(base []string, extra ...string) []string {
	out := make([]string, 0, len(base)+len(extra))
	out = append(out, extra...)
	out = append(out, base...)
	return out
}

func isRecallSidecarID(id string) bool {
	return strings.HasPrefix(id, "graph:") ||
		strings.HasPrefix(id, "ov:") ||
		strings.HasPrefix(id, "pt:") ||
		strings.HasPrefix(id, "led:") ||
		strings.HasPrefix(id, "st:")
}

// validateHotRecallItem verifies a single hot-index candidate against the
// current effective state, shared tombstones, excluded contacts, privacy wall,
// and live sidecar snapshots in O(1) without scanning the full store.
// Fails closed when derived is nil so stale candidates can never bypass checks.
func validateHotRecallItem(in RecallProjectionInputs, derived *recallSnapshotDerived, allowLife bool, it memsrc.RecallItem) (memsrc.RecallItem, bool) {
	if derived == nil {
		return it, false
	}
	if isRecallSidecarID(it.ID) {
		si, ok := derived.sidecarByID[it.ID]
		if !ok {
			return it, false
		}
		cls := derived.sidecarCls[si]
		if cls == memsrc.RecallPrivacyBlock || (cls == memsrc.RecallPrivacyOwnerPrivate && !allowLife) {
			return it, false
		}
		if curDom := derived.sidecars[si].Domain; curDom != "" && it.Domain != curDom {
			it.Domain = curDom
		}
		if curSpace := derived.sidecars[si].OriginSpace; it.OriginSpace != curSpace {
			it.OriginSpace = curSpace
		}
		return it, true
	}
	if in.State == nil {
		return it, false
	}
	e := in.State.Entries[it.ID]
	cls, ok := liveEligibleEntryClassWithSpaces(in.State, e, derived.entityNames, derived.excluded, in.SpaceDomains, allowLife)
	if !ok {
		return it, false
	}
	if entryTombstoned(in.State, e, derived.excluded, in.Tombstones) {
		return it, false
	}
	if curDom := memsrc.RecallPrivacyToWireDomain(e.Domain, cls); it.Domain != curDom {
		it.Domain = curDom
	}
	if it.OriginSpace != e.OriginSpace {
		it.OriginSpace = e.OriginSpace
	}
	return it, true
}

// restoredLiveToolErrorCandidates projects un-drained LiveDeltaRestore target
// and evidence IDs plus recently restored/confirmed entry IDs on the idle path
// into tool_pitfall extras for tool_error triggers in O(k) time (never scanning
// the full store) so restored pitfalls are immediately recallable even before
// the async hot-index rebuild finishes.
func (a *app) restoredLiveToolErrorCandidates(base *store.State, in RecallProjectionInputs, derived *recallSnapshotDerived, allowLife bool, opts memsrc.RecallIndexOptions) []memsrc.RecallItem {
	if a == nil || a.c == nil || a.c.St == nil || in.State == nil {
		return nil
	}
	var ids []string
	var seenID map[string]bool
	addID := func(raw string) {
		id := stripMemoryIDPrefix(raw)
		if id == "" {
			return
		}
		if seenID == nil {
			seenID = make(map[string]bool, 4)
		}
		if !seenID[id] {
			seenID[id] = true
			ids = append(ids, id)
		}
	}
	if ldSnap := a.c.St.LiveDelta().Snapshot(); ldSnap != nil && len(ldSnap.Events) > 0 {
		for _, ev := range ldSnap.Events {
			if ev.Kind != store.LiveDeltaRestore {
				continue
			}
			if base != nil && base.AppliedLiveDelta != nil && base.AppliedLiveDelta[ev.EventID] != "" {
				continue
			}
			for _, raw := range ev.TargetIDs {
				addID(raw)
			}
			for _, raw := range ev.EvidenceIDs {
				addID(raw)
			}
		}
	}
	for _, id := range a.recentRestoredToolIDs() {
		addID(id)
	}
	if len(ids) == 0 {
		return nil
	}
	day := opts.NowDay
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}
	var out []memsrc.RecallItem
	for _, id := range ids {
		e := in.State.Entries[id]
		if !liveEligibleEntryWithSpaces(in.State, e, derived.entityNames, derived.excluded, in.SpaceDomains, allowLife) {
			continue
		}
		if entryTombstoned(in.State, e, derived.excluded, in.Tombstones) {
			continue
		}
		src := recallSourceFromEntryWithLookupSpaces(in.State, e, derived.entityNames, derived.excluded, in.SpaceDomains)
		if it, _, ok := memsrc.ProjectRecallSource(src, opts, day); ok && memsrc.NormalizeRecallKind(it.Kind) == memsrc.RecallKindToolPitfall {
			out = append(out, it)
		}
	}
	return out
}
