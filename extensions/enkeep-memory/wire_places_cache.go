package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitaudit"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	wirePlacesCacheFile         = "wire-places-cache.json"
	wirePlacesCacheVersion      = 1
	wirePlacesRefreshTTL        = 6 * time.Hour
	wirePlacesSidecarMaxAge     = 7 * 24 * time.Hour
	wirePlacesRefreshTimeout    = 30 * time.Second
	wirePlacesKBRefreshTimeout  = 90 * time.Second
	wirePlacesKBDebounce        = 2 * time.Second
	wirePlacesKBDebounceMaxWait = 10 * time.Second
	wirePlacesKBBackoffBase     = 15 * time.Second
	wirePlacesKBBackoffMax      = 5 * time.Minute
)

// ErrWireSessionPlacesUnavailable is returned when the hub does not advertise
// assistant_session_places or rejects assistant.session_places with an
// access/unsupported error, signaling silent fallback without failing refresh.
var ErrWireSessionPlacesUnavailable = errors.New("hub session places lookup unavailable")

// WireSessionPlacesFetcher resolves a batch of bare conversation or
// task-session IDs through assistant.session_places. Production wires
// hubWireSessionPlacesFetcher whenever the hub advertises
// assistant_session_places and falls back silently to
// unavailableWireSessionPlacesFetcher otherwise.
type WireSessionPlacesFetcher interface {
	FetchSessionPlaces(ctx context.Context, ids []string) (map[string]memsrc.WireSessionPlace, error)
}

type unavailableWireSessionPlacesFetcher struct{}

func (unavailableWireSessionPlacesFetcher) FetchSessionPlaces(context.Context, []string) (map[string]memsrc.WireSessionPlace, error) {
	return nil, ErrWireSessionPlacesUnavailable
}

type hubWireSessionPlacesFetcher struct {
	hub *ext.Hub
}

func (f hubWireSessionPlacesFetcher) FetchSessionPlaces(ctx context.Context, ids []string) (map[string]memsrc.WireSessionPlace, error) {
	if f.hub == nil {
		return nil, ErrWireSessionPlacesUnavailable
	}
	items, err := convsrc.Hub{H: f.hub}.SessionPlaces(ctx, ids)
	if err != nil {
		if errors.Is(err, convsrc.ErrNoAccess) {
			return nil, ErrWireSessionPlacesUnavailable
		}
		return nil, err
	}
	out := make(map[string]memsrc.WireSessionPlace, len(items))
	for _, it := range items {
		if it.ID == "" {
			continue
		}
		out[it.ID] = memsrc.WireSessionPlace{
			Found:       it.Found,
			LogicalID:   it.LogicalID,
			Main:        it.Main,
			Space:       it.Space,
			SpaceDomain: it.SpaceDomain,
			Project:     it.Project,
		}
	}
	return out, nil
}

func isUnavailableWireSessionPlacesFetcher(f WireSessionPlacesFetcher) bool {
	if f == nil {
		return true
	}
	_, ok := f.(unavailableWireSessionPlacesFetcher)
	return ok
}

// wirePlacesSidecar is the lightweight on-disk sidecar keeping resolved hub
// conversation and session coordinates separate from state.json so
// memory.entries reads only immutable snapshots with zero synchronous RPCs.
//
// Concurrency and durability contract:
//   - Writer: exclusively the singleflight background worker via temp-file +
//     Sync + Close + atomic os.Rename (never written by memory.entries,
//     readOnly mode, or offline exit-audit).
//   - Readers: online startup (openWirePlaces) and offline exit-audit
//     (loadWirePlacesSidecarStatusAt) read atomically via os.ReadFile.
//   - Incomplete, corrupt, version-mismatched, or expired sidecars are
//     discarded wholesale (never partially loaded) and treated as unloaded so
//     resolveWireWhereIssue applies the conservative path.
//   - Retention note: Conversations and Sessions merge monotonically across
//     refreshes and UpdatedAt tracks whole-file freshness against
//     wirePlacesSidecarMaxAge rather than per-entry expiration.
type wirePlacesSidecar struct {
	Version       int                                     `json:"version"`
	UpdatedAt     string                                  `json:"updated_at,omitempty"`
	Conversations map[string]memsrc.WireConversationPlace `json:"conversations,omitempty"`
	Sessions      map[string]memsrc.WireSessionPlace      `json:"sessions,omitempty"`
}

func (sc *wirePlacesSidecar) hasEntries() bool {
	return sc != nil && (len(sc.Conversations) > 0 || len(sc.Sessions) > 0)
}

func (sc *wirePlacesSidecar) isExpired(now time.Time) bool {
	if !sc.hasEntries() || now.IsZero() {
		return false
	}
	if sc.UpdatedAt == "" {
		return true
	}
	ts, err := time.Parse(time.RFC3339, sc.UpdatedAt)
	if err != nil {
		return true
	}
	return now.Sub(ts) > wirePlacesSidecarMaxAge
}

// wirePlacesState holds the app's in-memory sidecar copy and singleflight
// async refresher state.
//
// Lock order: saveMu -> mu (never reversed).
//   - saveMu serializes the sidecar validity check + disk write in
//     executeWirePlacesRefresh against cancelWirePlacesRefresh and
//     closeWirePlaces barriers (which release mu before acquiring saveMu) so no
//     sidecar write can occur after cancellation or close returns.
//   - mu is a leaf mutex and must never be held across RPCs, disk I/O, store
//     locks, saveMu, or cache invalidation.
type wirePlacesState struct {
	mu                sync.Mutex
	saveMu            sync.Mutex
	cache             *wirePlacesSidecar
	stateProjects     []entry.KBProject
	stateProjHash     string
	stateProjGen      uint64
	liveProjects      []entry.KBProject
	indexGen          uint64
	publishedGen      uint64
	cancelGen         uint64
	lastRefresh       time.Time
	dirty             bool
	needKB            bool
	needConvs         bool
	running           bool
	closed            bool
	cancel            context.CancelFunc
	doneCh            chan struct{}
	wakeCh            chan struct{}
	wg                sync.WaitGroup
	kbFailCount       int
	kbNextAllowed     time.Time
	kbLastEnd         time.Time
	kbBurstStart      time.Time
	kbDebounceUntil   time.Time
	kbDebounce        time.Duration
	kbDebounceMaxWait time.Duration
	kbBackoffBase     time.Duration
	kbBackoffMax      time.Duration
	kbTimeout         time.Duration
	convTimeout       time.Duration
	sessionFetcher    WireSessionPlacesFetcher
	fetchConvs        func(ctx context.Context) ([]convsrc.ConversationPlace, error)
	fetchProjects     func(ctx context.Context) ([]entry.KBProject, error)
	// saveSidecar writes wire-places-cache.json; production leaves this nil
	// (defaulting to saveWirePlacesSidecar) and only tests override it.
	saveSidecar func(dir string, sc *wirePlacesSidecar) error
}

func emptyWirePlacesSidecar() *wirePlacesSidecar {
	return &wirePlacesSidecar{Version: wirePlacesCacheVersion}
}

func cloneWirePlacesSidecar(sc *wirePlacesSidecar) *wirePlacesSidecar {
	out := emptyWirePlacesSidecar()
	if sc == nil {
		return out
	}
	out.UpdatedAt = sc.UpdatedAt
	if len(sc.Conversations) > 0 {
		out.Conversations = make(map[string]memsrc.WireConversationPlace, len(sc.Conversations))
		for k, v := range sc.Conversations {
			out.Conversations[k] = v
		}
	}
	if len(sc.Sessions) > 0 {
		out.Sessions = make(map[string]memsrc.WireSessionPlace, len(sc.Sessions))
		for k, v := range sc.Sessions {
			out.Sessions[k] = v
		}
	}
	return out
}

func cloneKBProjects(in []entry.KBProject) []entry.KBProject {
	return entry.SealKBProjects(in)
}

// loadWirePlacesSidecar reads wire-places-cache.json read-only from dir at the
// current wall-clock time.
func loadWirePlacesSidecar(dir string) (*wirePlacesSidecar, error) {
	return loadWirePlacesSidecarAt(dir, time.Now().UTC())
}

// loadWirePlacesSidecarAt reads wire-places-cache.json read-only from dir and
// validates completeness, version, and freshness against now. A missing file
// returns an empty sidecar and nil error. Any corrupt, truncated, trailing-data,
// version-mismatched, or expired file is discarded wholesale and returned as
// an empty sidecar alongside an error so callers fall back to the unloaded
// conservative path rather than using partial or stale data.
func loadWirePlacesSidecarAt(dir string, now time.Time) (*wirePlacesSidecar, error) {
	sc, _, err := loadWirePlacesSidecarStatusAt(dir, now)
	return sc, err
}

// loadWirePlacesSidecarStatusAt reads wire-places-cache.json read-only from dir
// and returns the loaded sidecar alongside its explicit cache status
// (loaded / missing / discarded) so offline exit-audit can distinguish a
// missing sidecar from a discarded corrupt or expired sidecar.
func loadWirePlacesSidecarStatusAt(dir string, now time.Time) (*wirePlacesSidecar, string, error) {
	if strings.TrimSpace(dir) == "" {
		return emptyWirePlacesSidecar(), exitaudit.WirePlacesCacheMissing, nil
	}
	p := filepath.Join(dir, wirePlacesCacheFile)
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return emptyWirePlacesSidecar(), exitaudit.WirePlacesCacheMissing, nil
		}
		var pe *os.PathError
		if errors.As(err, &pe) {
			return emptyWirePlacesSidecar(), exitaudit.WirePlacesCacheDiscarded, fmt.Errorf("%s %s: %w", pe.Op, wirePlacesCacheFile, pe.Err)
		}
		return emptyWirePlacesSidecar(), exitaudit.WirePlacesCacheDiscarded, fmt.Errorf("read %s: %w", wirePlacesCacheFile, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var sc wirePlacesSidecar
	if err := dec.Decode(&sc); err != nil {
		return emptyWirePlacesSidecar(), exitaudit.WirePlacesCacheDiscarded, fmt.Errorf("decode %s: %w", wirePlacesCacheFile, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return emptyWirePlacesSidecar(), exitaudit.WirePlacesCacheDiscarded, fmt.Errorf("decode %s: trailing data", wirePlacesCacheFile)
	}
	if sc.Version != wirePlacesCacheVersion {
		return emptyWirePlacesSidecar(), exitaudit.WirePlacesCacheDiscarded, fmt.Errorf("unsupported %s version %d", wirePlacesCacheFile, sc.Version)
	}
	if sc.hasEntries() {
		if sc.UpdatedAt == "" {
			return emptyWirePlacesSidecar(), exitaudit.WirePlacesCacheDiscarded, fmt.Errorf("%s missing updated_at", wirePlacesCacheFile)
		}
		ts, err := time.Parse(time.RFC3339, sc.UpdatedAt)
		if err != nil {
			return emptyWirePlacesSidecar(), exitaudit.WirePlacesCacheDiscarded, fmt.Errorf("%s invalid updated_at: %w", wirePlacesCacheFile, err)
		}
		if !now.IsZero() && now.Sub(ts) > wirePlacesSidecarMaxAge {
			return emptyWirePlacesSidecar(), exitaudit.WirePlacesCacheDiscarded, fmt.Errorf("%s expired (updated %s)", wirePlacesCacheFile, sc.UpdatedAt)
		}
	}
	clean := emptyWirePlacesSidecar()
	clean.UpdatedAt = sc.UpdatedAt
	if len(sc.Conversations) > 0 {
		clean.Conversations = make(map[string]memsrc.WireConversationPlace, len(sc.Conversations))
		for k, v := range sc.Conversations {
			if k == "" {
				continue
			}
			clean.Conversations[k] = memsrc.WireConversationPlace{
				Space:       v.Space,
				SpaceDomain: v.SpaceDomain,
				Project:     v.Project,
			}
		}
	}
	if len(sc.Sessions) > 0 {
		clean.Sessions = make(map[string]memsrc.WireSessionPlace, len(sc.Sessions))
		for k, v := range sc.Sessions {
			if k == "" {
				continue
			}
			clean.Sessions[k] = memsrc.WireSessionPlace{
				Found:       v.Found,
				LogicalID:   v.LogicalID,
				Main:        v.Main,
				Space:       v.Space,
				SpaceDomain: v.SpaceDomain,
				Project:     v.Project,
			}
		}
	}
	return clean, exitaudit.WirePlacesCacheLoaded, nil
}

// saveWirePlacesSidecar atomically writes wire-places-cache.json in dir via a
// synced temp file and atomic rename so concurrent read-only readers (such as
// offline exit-audit) see either the complete prior file or the complete new
// file, never a half-written payload.
func saveWirePlacesSidecar(dir string, sc *wirePlacesSidecar) error {
	if strings.TrimSpace(dir) == "" || sc == nil {
		return nil
	}
	cp := cloneWirePlacesSidecar(sc)
	cp.Version = wirePlacesCacheVersion
	raw, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, ".wire-places-cache-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(dir, wirePlacesCacheFile)); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func fingerprintKBProjects(projects []entry.KBProject) string {
	if len(projects) == 0 {
		return ""
	}
	cp := cloneKBProjects(projects)
	sort.Slice(cp, func(i, j int) bool {
		if cp[i].ID != cp[j].ID {
			return cp[i].ID < cp[j].ID
		}
		return cp[i].Name < cp[j].Name
	})
	h := fnv.New128a()
	write := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	for _, p := range cp {
		write("id:" + p.ID)
		write("name:" + p.Name)
		aliases := slices.Clone(p.Aliases)
		sort.Strings(aliases)
		for _, al := range aliases {
			write("al:" + al)
		}
		dirs := slices.Clone(p.Dirs)
		sort.Strings(dirs)
		for _, d := range dirs {
			write("dir:" + d)
		}
	}
	var sum [16]byte
	h.Sum(sum[:0])
	return hex.EncodeToString(sum[:])
}

func (a *app) wirePlacesDir() string {
	if a == nil {
		return ""
	}
	if a.c != nil && a.c.St != nil && strings.TrimSpace(a.c.St.Dir) != "" {
		return a.c.St.Dir
	}
	return a.dataDir
}

func (a *app) wireSessionPlacesFetcherLocked() WireSessionPlacesFetcher {
	if a.wirePlaces.sessionFetcher != nil {
		return a.wirePlaces.sessionFetcher
	}
	if a.hub != nil && a.hubSupportsSessionPlaces() {
		return hubWireSessionPlacesFetcher{hub: a.hub}
	}
	return unavailableWireSessionPlacesFetcher{}
}

func (a *app) publishWirePlaceIndex(gen uint64, idx *memsrc.WirePlaceIndex) bool {
	return a.publishWirePlaceIndexGuard(gen, 0, false, idx)
}
func (a *app) publishWirePlaceIndexForPass(gen, passCancelGen uint64, idx *memsrc.WirePlaceIndex) bool {
	return a.publishWirePlaceIndexGuard(gen, passCancelGen, true, idx)
}

func (a *app) publishWirePlaceIndexGuard(gen, passCancelGen uint64, checkCancel bool, idx *memsrc.WirePlaceIndex) bool {
	if a == nil || idx == nil {
		return false
	}
	a.wirePlaces.mu.Lock()
	defer a.wirePlaces.mu.Unlock()
	if a.wirePlaces.closed || (checkCancel && a.wirePlaces.cancelGen != passCancelGen) || gen <= a.wirePlaces.publishedGen {
		return false
	}
	a.wirePlaces.publishedGen = gen
	prev := a.wirePlaceIndexSnapshot()
	if prev != nil && prev.Version == idx.Version {
		return false
	}
	changed := idx.Reconcile(prev)
	a.setWirePlaceIndex(idx)
	if domains := idx.SpaceDomains(); len(domains) > 0 {
		// Release wirePlaces.mu before merging space domains (which may invalidate caches).
		defer a.mergeHubSpaceDomains(domains)
	}
	return changed
}

// openWirePlaces loads wire-places-cache.json at startup and publishes the
// initial immutable WirePlaceIndex without issuing any RPCs.
func (a *app) openWirePlaces(dir string, st *store.State) {
	if a == nil {
		return
	}
	sc, err := loadWirePlacesSidecar(dir)
	if err != nil {
		a.logf("enkeep-memory: wire places sidecar ignored (%s): %v", wirePlacesCacheFile, err)
	}
	var stateProjects []entry.KBProject
	if st != nil && st.Exits != nil {
		// st.Exits.Projects is capacity-clipped immutable via entry.SealKBProjects; share zero-copy.
		stateProjects = slices.Clip(st.Exits.Projects)
	}
	stateHash := fingerprintKBProjects(stateProjects)
	a.wirePlaces.mu.Lock()
	a.wirePlaces.cache = cloneWirePlacesSidecar(sc)
	a.wirePlaces.stateProjects = stateProjects
	a.wirePlaces.stateProjHash = stateHash
	a.wirePlaces.stateProjGen++
	a.wirePlaces.liveProjects = nil
	a.wirePlaces.indexGen++
	gen := a.wirePlaces.indexGen
	a.wirePlaces.mu.Unlock()

	idx := memsrc.BuildWirePlaceIndex(stateProjects, nil, sc.Sessions, sc.Conversations)
	a.publishWirePlaceIndex(gen, idx)
}

// syncWirePlaceIndexProjectsSync synchronously updates the published immutable
// WirePlaceIndex whenever st.Exits.Projects changes (such as inside onPublish).
// Pure in-memory (leaf mutex only; zero disk I/O, zero RPCs, safe while the
// caller holds c.St.Lock()) so memory.entries never observes a stale
// WirePlaceIndex during the async onPublish debounce window.
func (a *app) syncWirePlaceIndexProjectsSync(st *store.State) bool {
	if a == nil || st == nil {
		return false
	}
	var stateProjects []entry.KBProject
	if st.Exits != nil {
		// st.Exits.Projects is capacity-clipped immutable via entry.SealKBProjects; share zero-copy.
		stateProjects = slices.Clip(st.Exits.Projects)
	}
	stateHash := fingerprintKBProjects(stateProjects)
	now := time.Now().UTC()

	a.wirePlaces.mu.Lock()
	if a.wirePlaces.closed {
		a.wirePlaces.mu.Unlock()
		return false
	}
	cacheExpired := a.wirePlaces.cache != nil && a.wirePlaces.cache.isExpired(now)
	if a.wirePlaces.cache == nil || cacheExpired {
		a.wirePlaces.cache = emptyWirePlacesSidecar()
	}
	projChanged := stateHash != a.wirePlaces.stateProjHash
	if projChanged {
		a.wirePlaces.stateProjects = stateProjects
		a.wirePlaces.stateProjHash = stateHash
		a.wirePlaces.stateProjGen++
		a.wirePlaces.liveProjects = nil
	}
	if !projChanged && !cacheExpired && a.wirePlaceIndexSnapshot() != nil {
		a.wirePlaces.mu.Unlock()
		return false
	}
	effectiveProjects := a.wirePlaces.stateProjects
	if a.wirePlaces.liveProjects != nil {
		effectiveProjects = a.wirePlaces.liveProjects
	}
	sc := cloneWirePlacesSidecar(a.wirePlaces.cache)
	a.wirePlaces.indexGen++
	gen := a.wirePlaces.indexGen
	a.wirePlaces.mu.Unlock()

	idx := memsrc.BuildWirePlaceIndex(effectiveProjects, nil, sc.Sessions, sc.Conversations)
	return a.publishWirePlaceIndex(gen, idx)
}

// syncWirePlaceIndexForState updates the published immutable WirePlaceIndex
// whenever st.Exits.Projects changes (such as after a daily compile), drops
// any sidecar data that has crossed wirePlacesSidecarMaxAge, and schedules an
// async sidecar refresh if the cached hub coordinates are due for refresh.
// Skipped completely when wire_applicability is inactive.
func (a *app) syncWirePlaceIndexForState(st *store.State) {
	if a == nil || st == nil || a.isClosed() {
		return
	}
	active, _ := a.wireApplicabilityFlags()
	if !active {
		return
	}
	if a.syncWirePlaceIndexProjectsSync(st) {
		a.servedChanged(false, "wire_places")
	}
	now := time.Now().UTC()
	a.wirePlaces.mu.Lock()
	shouldRefresh := !a.wirePlaces.closed && !a.readOnly &&
		(a.hub != nil || a.wirePlaces.fetchConvs != nil || a.wirePlaces.sessionFetcher != nil) &&
		(a.wirePlaces.lastRefresh.IsZero() || now.Sub(a.wirePlaces.lastRefresh) >= wirePlacesRefreshTTL)
	a.wirePlaces.mu.Unlock()
	if shouldRefresh {
		a.scheduleWirePlacesRefresh("publish", false)
	}
}

// noteKBProjectsFetched shares a completed project refresh from the curator with the wire-place index, so the
// background refresh does not issue a second list/Get fan-out for the same entities. It is pure in-memory work plus
// the usual cache invalidation.
func (a *app) noteKBProjectsFetched(projects []entry.KBProject) {
	if a == nil || a.readOnly {
		return
	}
	if active, _ := a.wireApplicabilityFlags(); !active {
		return
	}
	a.wirePlaces.mu.Lock()
	if a.wirePlaces.closed {
		a.wirePlaces.mu.Unlock()
		return
	}
	current := a.wirePlaces.liveProjects
	if current == nil {
		current = a.wirePlaces.stateProjects
	}
	if fingerprintKBProjects(current) == fingerprintKBProjects(projects) && a.wirePlaceIndexSnapshot() != nil {
		a.wirePlaces.mu.Unlock()
		return // identical project coordinates: do not invalidate memory caches or notify the hub
	}
	a.wirePlaces.liveProjects = cloneKBProjects(projects)
	sc := cloneWirePlacesSidecar(a.wirePlaces.cache)
	a.wirePlaces.indexGen++
	gen := a.wirePlaces.indexGen
	a.wirePlaces.mu.Unlock()

	idx := memsrc.BuildWirePlaceIndex(projects, nil, sc.Sessions, sc.Conversations)
	if a.publishWirePlaceIndex(gen, idx) {
		a.servedChanged(false, "wire_places")
	}
}

// scheduleWirePlacesRefresh coalesces background wire-place refreshes onto one
// singleflight worker so kb.changed bursts and publishes never fan out RPCs or
// block the memory.entries read path. When refreshKB is true (kb.changed), only
// KB projects are refreshed without re-paging assistant.conversations; scheduled
// conversation/session refreshes pass refreshKB=false on startup, config
// activation, and wirePlacesRefreshTTL expiry.
func (a *app) scheduleWirePlacesRefresh(_ string, refreshKB bool) {
	if a == nil || a.readOnly {
		return
	}
	// Do not issue background hub coordinate RPCs while wire_applicability is
	// inactive (disabled by default or unsupported by the hub).
	if active, _ := a.wireApplicabilityFlags(); !active {
		return
	}
	a.wirePlaces.mu.Lock()
	if a.wirePlaces.closed || a.isDraining() {
		a.wirePlaces.mu.Unlock()
		return
	}
	hasKBWork := refreshKB && (a.wirePlaces.fetchProjects != nil || (a.c != nil && a.c.Src != nil))
	hasConvsWork := !refreshKB && (a.hub != nil || a.wirePlaces.fetchConvs != nil || a.wirePlaces.sessionFetcher != nil)
	if !hasKBWork && !hasConvsWork {
		a.wirePlaces.mu.Unlock()
		return
	}
	a.wirePlaces.dirty = true
	if hasKBWork {
		a.wirePlaces.needKB = true
		debounce := a.wirePlacesKBDebounceLocked()
		now := time.Now()
		if debounce > 0 && (a.wirePlaces.running || (!a.wirePlaces.kbLastEnd.IsZero() && now.Sub(a.wirePlaces.kbLastEnd) < debounce)) {
			if a.wirePlaces.kbBurstStart.IsZero() {
				a.wirePlaces.kbBurstStart = now
			}
			until := now.Add(debounce)
			if maxWait := a.wirePlacesKBDebounceMaxWaitLocked(); maxWait > 0 {
				capAt := a.wirePlaces.kbBurstStart.Add(maxWait)
				if until.After(capAt) {
					until = capAt
				}
			}
			a.wirePlaces.kbDebounceUntil = until
		}
	}
	if hasConvsWork {
		a.wirePlaces.needConvs = true
	}
	if a.wirePlaces.running {
		a.signalWirePlacesWakeLocked()
		a.wirePlaces.mu.Unlock()
		return
	}
	a.wirePlaces.running = true
	a.wirePlaces.wg.Add(1)
	a.drain.activeWirePlaces.Add(1)
	a.wirePlaces.mu.Unlock()

	go a.runWirePlacesRefreshWorker()
}

func (a *app) wirePlacesKBDebounceLocked() time.Duration {
	if a.wirePlaces.kbDebounce > 0 {
		return a.wirePlaces.kbDebounce
	}
	if a.wirePlaces.kbDebounce < 0 {
		return 0
	}
	return wirePlacesKBDebounce
}

func (a *app) wirePlacesKBDebounceMaxWaitLocked() time.Duration {
	if a.wirePlaces.kbDebounceMaxWait > 0 {
		return a.wirePlaces.kbDebounceMaxWait
	}
	if a.wirePlaces.kbDebounceMaxWait < 0 {
		return 0
	}
	return wirePlacesKBDebounceMaxWait
}

func (a *app) wirePlacesKBTimeoutLocked() time.Duration {
	if a.wirePlaces.kbTimeout > 0 {
		return a.wirePlaces.kbTimeout
	}
	return wirePlacesKBRefreshTimeout
}

func (a *app) wirePlacesConvTimeoutLocked() time.Duration {
	if a.wirePlaces.convTimeout > 0 {
		return a.wirePlaces.convTimeout
	}
	return wirePlacesRefreshTimeout
}

func wirePlacesKBBackoff(failCount int, base, maxDelay time.Duration) time.Duration {
	if failCount <= 0 {
		return 0
	}
	if base <= 0 {
		base = wirePlacesKBBackoffBase
	}
	if maxDelay <= 0 {
		maxDelay = wirePlacesKBBackoffMax
	}
	var d time.Duration
	switch failCount {
	case 1:
		d = base
	case 2:
		d = 2 * base
	case 3:
		d = 4 * base
	default:
		d = maxDelay
	}
	if d > maxDelay {
		return maxDelay
	}
	return d
}

func (a *app) signalWirePlacesWakeLocked() {
	if a.wirePlaces.wakeCh == nil {
		a.wirePlaces.wakeCh = make(chan struct{}, 1)
	}
	select {
	case a.wirePlaces.wakeCh <- struct{}{}:
	default:
	}
}

func (a *app) notifyWirePlacesDoneLocked() {
	if a.wirePlaces.doneCh != nil {
		close(a.wirePlaces.doneCh)
		a.wirePlaces.doneCh = nil
	}
}

func (a *app) runWirePlacesRefreshWorker() {
	defer a.drain.activeWirePlaces.Add(-1)
	defer a.wirePlaces.wg.Done()
	for {
		a.wirePlaces.mu.Lock()
		if a.wirePlaces.closed || !a.wirePlaces.dirty {
			a.wirePlaces.running = false
			a.wirePlaces.cancel = nil
			a.notifyWirePlacesDoneLocked()
			a.wirePlaces.mu.Unlock()
			return
		}
		if a.wirePlaces.wakeCh == nil {
			a.wirePlaces.wakeCh = make(chan struct{}, 1)
		}
		wakeCh := a.wirePlaces.wakeCh
		now := time.Now()
		kbReady := true
		var waitUntil time.Time
		if a.wirePlaces.needKB {
			if now.Before(a.wirePlaces.kbDebounceUntil) {
				waitUntil = a.wirePlaces.kbDebounceUntil
				kbReady = false
			}
			if now.Before(a.wirePlaces.kbNextAllowed) && a.wirePlaces.kbNextAllowed.After(waitUntil) {
				waitUntil = a.wirePlaces.kbNextAllowed
				kbReady = false
			}
		}
		if a.wirePlaces.needKB && !kbReady && !a.wirePlaces.needConvs {
			waitDur := time.Until(waitUntil)
			a.wirePlaces.mu.Unlock()
			if waitDur > 0 {
				timer := time.NewTimer(waitDur)
				select {
				case <-timer.C:
				case <-wakeCh:
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
				}
			}
			continue
		}
		needKB := a.wirePlaces.needKB && kbReady
		needConvs := a.wirePlaces.needConvs
		startProjGen := a.wirePlaces.stateProjGen
		passCancelGen := a.wirePlaces.cancelGen
		if needKB {
			a.wirePlaces.needKB = false
			a.wirePlaces.kbDebounceUntil = time.Time{}
			a.wirePlaces.kbBurstStart = time.Time{}
		}
		if needConvs {
			a.wirePlaces.needConvs = false
		}
		a.wirePlaces.dirty = a.wirePlaces.needKB || a.wirePlaces.needConvs
		fetchConvs := a.wirePlaces.fetchConvs
		fetchProjects := a.wirePlaces.fetchProjects
		sessionFetcher := a.wireSessionPlacesFetcherLocked()
		kbTimeout := a.wirePlacesKBTimeoutLocked()
		convTimeout := a.wirePlacesConvTimeoutLocked()
		workerCtx, cancel := context.WithCancel(context.Background())
		a.wirePlaces.cancel = cancel
		a.wirePlaces.mu.Unlock()

		a.executeWirePlacesRefresh(workerCtx, needKB, needConvs, kbTimeout, convTimeout, startProjGen, passCancelGen, fetchConvs, fetchProjects, sessionFetcher)
		cancel()

		a.wirePlaces.mu.Lock()
		a.wirePlaces.cancel = nil
		a.notifyWirePlacesDoneLocked()
		if a.wirePlaces.closed || !a.wirePlaces.dirty {
			a.wirePlaces.running = false
			a.wirePlaces.mu.Unlock()
			return
		}
		a.wirePlaces.mu.Unlock()
	}
}

func (a *app) executeWirePlacesRefresh(
	workerCtx context.Context,
	needKB bool,
	needConvs bool,
	kbTimeout time.Duration,
	convTimeout time.Duration,
	startProjGen uint64,
	passCancelGen uint64,
	fetchConvs func(context.Context) ([]convsrc.ConversationPlace, error),
	fetchProjects func(context.Context) ([]entry.KBProject, error),
	sessionFetcher WireSessionPlacesFetcher,
) {
	if a.isClosed() || workerCtx.Err() != nil {
		return
	}

	var refreshedProjects []entry.KBProject
	kbLoaded := false
	if needKB {
		kbCtx, kbCancel := context.WithTimeout(workerCtx, kbTimeout)
		var err error
		if fetchProjects != nil {
			refreshedProjects, err = fetchProjects(kbCtx)
		} else if a.c != nil && a.c.Src != nil {
			refreshedProjects, err = a.c.RefreshKBProjects(kbCtx)
		}
		kbTimedOut := errors.Is(err, context.DeadlineExceeded) || errors.Is(kbCtx.Err(), context.DeadlineExceeded)
		kbCancel()
		if err != nil {
			if workerCtx.Err() == nil && !a.isClosed() {
				a.wirePlaces.mu.Lock()
				a.wirePlaces.kbFailCount++
				backoff := wirePlacesKBBackoff(a.wirePlaces.kbFailCount, a.wirePlaces.kbBackoffBase, a.wirePlaces.kbBackoffMax)
				now := time.Now()
				a.wirePlaces.kbLastEnd = now
				a.wirePlaces.kbNextAllowed = now.Add(backoff)
				a.wirePlaces.mu.Unlock()
				if kbTimedOut {
					a.logf("enkeep-memory: wire_places: KB project refresh timed out after %s (next retry backoff %s): %v", kbTimeout, backoff, err)
				} else {
					a.logf("enkeep-memory: wire_places: KB project refresh failed (next retry backoff %s): %v", backoff, err)
				}
			}
		} else if fetchProjects != nil || (a.c != nil && a.c.Src != nil) {
			kbLoaded = true
			a.wirePlaces.mu.Lock()
			a.wirePlaces.kbFailCount = 0
			a.wirePlaces.kbNextAllowed = time.Time{}
			a.wirePlaces.kbLastEnd = time.Now()
			a.wirePlaces.mu.Unlock()
		}
	}

	var convPlaces []convsrc.ConversationPlace
	convsLoaded := false
	var convCtx context.Context
	var convCancel context.CancelFunc
	if needConvs {
		convCtx, convCancel = context.WithTimeout(workerCtx, convTimeout)
		defer convCancel()
	}
	if needConvs && (fetchConvs != nil || a.hub != nil) {
		var err error
		if fetchConvs != nil {
			convPlaces, err = fetchConvs(convCtx)
		} else {
			convPlaces, err = convsrc.Hub{H: a.hub}.ConversationPlaces(convCtx, time.Time{})
		}
		if err != nil {
			if workerCtx.Err() == nil && !a.isClosed() && !errors.Is(err, convsrc.ErrNoAccess) {
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(convCtx.Err(), context.DeadlineExceeded) {
					a.logf("enkeep-memory: wire_places: conversation refresh timed out after %s: %v", convTimeout, err)
				} else {
					a.logf("enkeep-memory: wire_places: conversation refresh: %v", err)
				}
			}
		} else {
			convsLoaded = true
		}
	}

	var fallbackProjects []entry.KBProject
	var sessionIDs []string
	wantSessions := needConvs && !isUnavailableWireSessionPlacesFetcher(sessionFetcher)
	if (wantSessions || startProjGen == 0) && a.c != nil && a.c.Live != nil {
		if snap := a.c.Live.Snapshot(); snap != nil && snap.State != nil {
			if startProjGen == 0 && snap.State.Exits != nil {
				fallbackProjects = slices.Clip(snap.State.Exits.Projects)
			}
			if wantSessions {
				sessionIDs = collectSessionPlaceIDs(snap.State, a.wirePlacesDir())
			}
		}
	}

	var sessionPlaces map[string]memsrc.WireSessionPlace
	sessionsLoaded := false
	if wantSessions && len(sessionIDs) > 0 {
		got, err := sessionFetcher.FetchSessionPlaces(convCtx, sessionIDs)
		if err != nil {
			if workerCtx.Err() == nil && !a.isClosed() && !errors.Is(err, ErrWireSessionPlacesUnavailable) {
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(convCtx.Err(), context.DeadlineExceeded) {
					a.logf("enkeep-memory: wire_places: session refresh timed out after %s: %v", convTimeout, err)
				} else {
					a.logf("enkeep-memory: wire_places: session refresh: %v", err)
				}
			}
		} else {
			sessionPlaces = got
			sessionsLoaded = true
		}
	}

	if a.isClosed() || workerCtx.Err() != nil {
		return
	}

	now := time.Now().UTC()

	var sidecarToSave *wirePlacesSidecar
	var effectiveProjects []entry.KBProject
	var sessions map[string]memsrc.WireSessionPlace
	var convs map[string]memsrc.WireConversationPlace
	var gen uint64

	a.wirePlaces.mu.Lock()
	if a.wirePlaces.closed || a.wirePlaces.cancelGen != passCancelGen || workerCtx.Err() != nil {
		a.wirePlaces.mu.Unlock()
		return
	}
	if a.wirePlaces.cache == nil || a.wirePlaces.cache.isExpired(now) {
		a.wirePlaces.cache = emptyWirePlacesSidecar()
	}
	if needConvs {
		a.wirePlaces.lastRefresh = now
	}

	sidecarChanged := false
	if convsLoaded {
		if a.wirePlaces.cache.Conversations == nil && len(convPlaces) > 0 {
			a.wirePlaces.cache.Conversations = make(map[string]memsrc.WireConversationPlace, len(convPlaces))
		}
		for _, cp := range convPlaces {
			if cp.ID == "" {
				continue
			}
			next := memsrc.WireConversationPlace{
				Space:       cp.Space,
				SpaceDomain: cp.SpaceDomain,
				Project:     cp.Project,
			}
			if prev, exists := a.wirePlaces.cache.Conversations[cp.ID]; !exists || prev != next {
				a.wirePlaces.cache.Conversations[cp.ID] = next
				sidecarChanged = true
			}
		}
	}
	if sessionsLoaded {
		if a.wirePlaces.cache.Sessions == nil && len(sessionPlaces) > 0 {
			a.wirePlaces.cache.Sessions = make(map[string]memsrc.WireSessionPlace, len(sessionPlaces))
		}
		for k, next := range sessionPlaces {
			if k == "" {
				continue
			}
			if prev, exists := a.wirePlaces.cache.Sessions[k]; !exists || prev != next {
				a.wirePlaces.cache.Sessions[k] = next
				sidecarChanged = true
			}
		}
	}
	if sidecarChanged || ((convsLoaded || sessionsLoaded) && a.wirePlaces.cache.hasEntries()) {
		a.wirePlaces.cache.UpdatedAt = now.Format(time.RFC3339)
		sidecarToSave = cloneWirePlacesSidecar(a.wirePlaces.cache)
	}

	// Never overwrite authoritative published stateProjects from a stale
	// snapshot read; only seed if startup/publish has not initialized it yet,
	// and only apply kb.changed liveProjects when no newer publish intervened.
	if a.wirePlaces.stateProjGen == 0 && len(fallbackProjects) > 0 {
		a.wirePlaces.stateProjects = fallbackProjects
		a.wirePlaces.stateProjHash = fingerprintKBProjects(fallbackProjects)
		a.wirePlaces.stateProjGen = 1
	}
	if kbLoaded && a.wirePlaces.stateProjGen == startProjGen {
		a.wirePlaces.liveProjects = entry.SealKBProjects(refreshedProjects)
	}

	if a.wirePlaces.liveProjects != nil {
		effectiveProjects = a.wirePlaces.liveProjects
	} else {
		effectiveProjects = a.wirePlaces.stateProjects
	}
	snapSidecar := cloneWirePlacesSidecar(a.wirePlaces.cache)
	sessions = snapSidecar.Sessions
	convs = snapSidecar.Conversations
	a.wirePlaces.indexGen++
	gen = a.wirePlaces.indexGen
	a.wirePlaces.mu.Unlock()

	if sidecarToSave != nil && !a.readOnly {
		a.wirePlaces.saveMu.Lock()
		active, _ := a.wireApplicabilityFlags()
		a.wirePlaces.mu.Lock()
		stillValid := !a.wirePlaces.closed && a.wirePlaces.cancelGen == passCancelGen && workerCtx.Err() == nil
		saveFn := a.wirePlaces.saveSidecar
		a.wirePlaces.mu.Unlock()
		if active && stillValid && !a.isClosed() {
			if dir := a.wirePlacesDir(); dir != "" {
				if saveFn == nil {
					saveFn = saveWirePlacesSidecar
				}
				if err := saveFn(dir, sidecarToSave); err != nil {
					a.logf("enkeep-memory: save %s: %v", wirePlacesCacheFile, err)
				}
			}
		}
		a.wirePlaces.saveMu.Unlock()
	}

	idx := memsrc.BuildWirePlaceIndex(effectiveProjects, nil, sessions, convs)
	if a.publishWirePlaceIndexForPass(gen, passCancelGen, idx) {
		a.servedChanged(false, "wire_places")
	}
}

func extractBareSessionPlaceID(ref string) string {
	ref = strings.TrimSpace(ref)
	switch {
	case strings.HasPrefix(ref, "chats/persona-"):
		id := strings.TrimPrefix(ref, "chats/persona-")
		if strings.TrimSpace(id) == "" {
			return ""
		}
		return id
	case strings.HasPrefix(ref, "agents/"):
		rest := strings.TrimPrefix(ref, "agents/")
		machine, session, ok := strings.Cut(rest, "/")
		if !ok || strings.TrimSpace(machine) == "" || strings.TrimSpace(session) == "" {
			return ""
		}
		return session
	default:
		return ""
	}
}

// collectSessionPlaceIDs gathers deduplicated bare assistant conversation IDs
// (from chats/persona-<id>) and bare agent session IDs (from
// agents/<machine>/<session>) across live entries, claims observations, and
// applicability correction targets for bounded assistant.session_places lookup.
func collectSessionPlaceIDs(st *store.State, dir string) []string {
	seen := make(map[string]bool)
	var out []string
	addRef := func(ref string) {
		id := extractBareSessionPlaceID(ref)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	if st != nil {
		st.ForEachEntryEvidence(
			func(e *entry.Entry) bool { return e != nil && e.Live() },
			func(e *entry.Entry, evs []entry.Evidence) {
				for _, ev := range evs {
					addRef(ev.Ref)
				}
				if e.Claims != nil {
					for _, g := range e.Claims.G {
						for _, u := range g.U {
							addRef(u.R)
						}
					}
				}
			},
		)
	}
	if strings.TrimSpace(dir) != "" {
		if events, _, err := store.LoadApplicabilityCorrections(dir); err == nil {
			for _, ev := range events {
				if ev.Place != nil && ev.Place.Task != "" {
					addRef(ev.Place.Task)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func fetchKBProjectsFromSource(ctx context.Context, src kbsrc.Source) ([]entry.KBProject, error) {
	if src == nil {
		return nil, nil
	}
	es, err := src.List(ctx, "projects")
	if err != nil {
		return nil, err
	}
	out := make([]entry.KBProject, 0, len(es))
	for _, e := range es {
		p := entry.KBProject{ID: e.ID, Name: e.Name}
		d, err := src.Get(ctx, "projects", e.ID)
		if err != nil {
			if errors.Is(err, kbsrc.ErrNotFound) {
				continue
			}
			// Never replace cached KB projects with an incomplete partial read.
			return nil, err
		}
		m := kbsrc.DecodeMeta(d)
		if m.MergedInto != "" {
			continue
		}
		p.Aliases = m.Aliases
		p.Dirs = m.Dirs
		out = append(out, p)
	}
	return out, nil
}

// cancelWirePlacesRefresh cancels any in-flight or queued background
// wire-place refresh (for example when wire_applicability is hot-reloaded off)
// without closing the worker permanently. After releasing mu, it acquires and
// releases saveMu as a barrier so any sidecar write already in flight finishes
// before returning and no subsequent write from the canceled pass can run.
func (a *app) cancelWirePlacesRefresh() {
	if a == nil {
		return
	}
	a.wirePlaces.mu.Lock()
	a.wirePlaces.dirty = false
	a.wirePlaces.needKB = false
	a.wirePlaces.needConvs = false
	a.wirePlaces.kbDebounceUntil = time.Time{}
	a.wirePlaces.cancelGen++
	if a.wirePlaces.cancel != nil {
		a.wirePlaces.cancel()
		a.wirePlaces.cancel = nil
	}
	a.signalWirePlacesWakeLocked()
	a.notifyWirePlacesDoneLocked()
	a.wirePlaces.mu.Unlock()

	a.wirePlaces.saveMu.Lock()
	a.wirePlaces.saveMu.Unlock()
}

// pauseWirePlacesForDrain cancels any in-flight wire-place refresh without permanently closing
// the worker or blocking on saveMu inline; the convergence monitor waits on waitWirePlacesSaveBarrier
// and waitWirePlaces separately.
func (a *app) pauseWirePlacesForDrain() {
	if a == nil {
		return
	}
	a.wirePlaces.mu.Lock()
	if !a.isDraining() && !a.closing.Load() {
		a.wirePlaces.mu.Unlock()
		return
	}
	a.wirePlaces.dirty = false
	a.wirePlaces.needKB = false
	a.wirePlaces.needConvs = false
	a.wirePlaces.kbDebounceUntil = time.Time{}
	a.wirePlaces.cancelGen++
	if a.wirePlaces.cancel != nil {
		a.wirePlaces.cancel()
		a.wirePlaces.cancel = nil
	}
	a.signalWirePlacesWakeLocked()
	a.notifyWirePlacesDoneLocked()
	a.wirePlaces.mu.Unlock()
}

func (a *app) beginCloseWirePlaces() {
	if a == nil {
		return
	}
	a.wirePlaces.mu.Lock()
	a.wirePlaces.closed = true
	a.wirePlaces.dirty = false
	a.wirePlaces.needKB = false
	a.wirePlaces.needConvs = false
	a.wirePlaces.kbDebounceUntil = time.Time{}
	a.wirePlaces.cancelGen++
	if a.wirePlaces.cancel != nil {
		a.wirePlaces.cancel()
		a.wirePlaces.cancel = nil
	}
	a.signalWirePlacesWakeLocked()
	a.notifyWirePlacesDoneLocked()
	a.wirePlaces.mu.Unlock()
}

func (a *app) waitWirePlacesSaveBarrier() {
	if a == nil {
		return
	}
	a.wirePlaces.saveMu.Lock()
	a.wirePlaces.saveMu.Unlock()
}

func (a *app) closeWirePlaces() {
	if a == nil {
		return
	}
	a.beginCloseWirePlaces()
	a.waitWirePlacesSaveBarrier()
}

func (a *app) waitWirePlaces() {
	if a == nil {
		return
	}
	a.wirePlaces.wg.Wait()
}
