package store

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// OpenOptions tunes how OpenWithOptions loads a split state directory.
// Zero value matches Open (all ledger domains and evidence rows eagerly hydrated).
type OpenOptions struct {
	// LazyEvidence keeps externalized evidence rows on disk behind State.EntryEvidence
	// (each entry retains its latest representative row in memory plus precomputed
	// count and ClaimsSeenDigest metadata).
	LazyEvidence bool
	// LazyLedgers defers loading cold/historical ledger sidecars until a caller holds
	// an AcquireLedger lease, keeps Runs as header-only without hydrating inline run
	// report bodies from archive/run-reports, and allows releasing the raw Graph after
	// building its lightweight hot index.
	LazyLedgers bool
	// LazyMemberSummary releases MemberSummary pointer trees in v5 split directories after
	// open/publish/commit, resolving ad-hoc reads via State.MemberSummaryOf (transient batch
	// cache or EKIX sparse-index point lookup) without ever overwriting disk on Save.
	LazyMemberSummary bool
	// SlimServeEntries strips serve-mode cold fields from hot entries in v5 split directories,
	// resolving rare cold-field reads via State helpers (transient batch cache or EKIX point
	// lookup) and hydrating before MutateEntry / write passes / cold demotion.
	SlimServeEntries bool
	// BuildGraphHotIndex optionally derives a lightweight immutable GraphHotIndex from
	// State.Graph before releasing the raw graph in LazyLedgers mode.
	BuildGraphHotIndex func(st *State) *GraphHotIndex
}

// LedgerDomain identifies an on-demand historical ledger sidecar group.
type LedgerDomain string

const (
	LedgerDomainGraph        LedgerDomain = LedgerGraphFile
	LedgerDomainSeenSessions LedgerDomain = LedgerSeenSessionsFile // covers seen-sessions.json + seen-sessions-archive.json
	LedgerDomainTriage       LedgerDomain = LedgerTriageFile
	LedgerDomainDigs         LedgerDomain = LedgerDigsFile
	LedgerDomainCorrections  LedgerDomain = LedgerCorrectionsFile
	LedgerDomainApplied      LedgerDomain = LedgerAppliedFile
	LedgerDomainAdmitted     LedgerDomain = LedgerAdmittedFile
	LedgerDomainRejections   LedgerDomain = LedgerRejectionsFile
	LedgerDomainProposals    LedgerDomain = LedgerProposalsFile
	LedgerDomainDigests      LedgerDomain = LedgerDigestsFile
	LedgerDomainTelemetry    LedgerDomain = LedgerTelemetryFile
)

var allLazyLedgerDomains = []LedgerDomain{
	LedgerDomainGraph,
	LedgerDomainSeenSessions,
	LedgerDomainTriage,
	LedgerDomainDigs,
	LedgerDomainCorrections,
	LedgerDomainApplied,
	LedgerDomainAdmitted,
	LedgerDomainRejections,
	LedgerDomainProposals,
	LedgerDomainDigests,
	LedgerDomainTelemetry,
}

// AllLazyLedgerDomains returns a fresh slice of every on-demand ledger domain group.
func AllLazyLedgerDomains() []LedgerDomain {
	return slices.Clone(allLazyLedgerDomains)
}

func canonicalLedgerDomain(file string) (LedgerDomain, bool) {
	switch file {
	case LedgerGraphFile:
		return LedgerDomainGraph, true
	case LedgerSeenSessionsFile, LedgerSeenArchiveFile:
		return LedgerDomainSeenSessions, true
	case LedgerTriageFile:
		return LedgerDomainTriage, true
	case LedgerDigsFile:
		return LedgerDomainDigs, true
	case LedgerCorrectionsFile:
		return LedgerDomainCorrections, true
	case LedgerAppliedFile:
		return LedgerDomainApplied, true
	case LedgerAdmittedFile:
		return LedgerDomainAdmitted, true
	case LedgerRejectionsFile:
		return LedgerDomainRejections, true
	case LedgerProposalsFile:
		return LedgerDomainProposals, true
	case LedgerDigestsFile:
		return LedgerDomainDigests, true
	case LedgerTelemetryFile:
		return LedgerDomainTelemetry, true
	default:
		return "", false
	}
}

func ledgerDomainFiles(d LedgerDomain) []string {
	switch d {
	case LedgerDomainSeenSessions:
		return []string{LedgerSeenSessionsFile, LedgerSeenArchiveFile}
	default:
		return []string{string(d)}
	}
}

type ledgerSlot struct {
	loaded   bool   // currently materialized in Store.S
	dirty    bool   // mutated while loaded; stays resident until Save commits it
	inline   bool   // upgraded from legacy inline v3 state.json; no sidecar file exists on disk yet
	refs     int    // active AcquireLedger lease count
	dirtySeq uint64 // monotonically bumped on MarkLedgerDirty or detected mutation; checked on Save completion
}

// GraphProjectNode is the minimal immutable project node projection retained in GraphHotIndex
// after releasing the full Graph node/assertion maps.
type GraphProjectNode struct {
	Name    string
	Aliases []string
}

// GraphEntitySummary is the minimal person/org directory entry retained in GraphHotIndex.
type GraphEntitySummary struct {
	Name    string
	Aliases []string
	Kind    string
}

// GraphHotEntity holds an active canonical root node and all surface names/aliases
// (including merged child nodes) needed by recall entity indexing and matching when Graph is unloaded.
type GraphHotEntity struct {
	NodeID   string
	Name     string
	Type     string
	AllNames []string
}

// GraphProjectTaskCounts holds active/archived task counts attributed to a project name.
type GraphProjectTaskCounts struct {
	Active   int
	Archived int
}

// GraphHotIndex holds the lightweight derived structures hot read paths need from State.Graph
// without retaining any pointer to the raw *Graph tree.
type GraphHotIndex struct {
	Skeleton          any
	ProjectNodes      []GraphProjectNode
	PersonAliases     map[string][]entry.DerivedAlias
	PersonMerges      []entry.PersonMerge
	EntityDir         []GraphEntitySummary
	GraphEntities     []GraphHotEntity
	ProjectTaskCounts map[string]GraphProjectTaskCounts
	Digest            string
	NodeCount         int
	MergeCount        int
}

// SetGraphHotIndex attaches an immutable derived graph index to s (used in serve mode so hot
// read paths continue working after State.Graph is unloaded).
func (s *State) SetGraphHotIndex(idx *GraphHotIndex) {
	if s == nil {
		return
	}
	s.graphHot = idx
}

// GraphHotIndex returns the attached lightweight graph index, if any.
func (s *State) GraphHotIndex() *GraphHotIndex {
	if s == nil {
		return nil
	}
	return s.graphHot
}

// GraphSkeleton returns the prebuilt skeleton lookup attached to GraphHotIndex, if any.
func (s *State) GraphSkeleton() any {
	if s == nil || s.graphHot == nil {
		return nil
	}
	return s.graphHot.Skeleton
}

// HasGraphSkeleton reports whether s has a prebuilt skeleton lookup attached.
func (s *State) HasGraphSkeleton() bool {
	return s != nil && s.graphHot != nil && s.graphHot.Skeleton != nil
}

// LatestFunnel returns the newest day and token map recorded in Funnel (falling back to the
// lightweight cached summary when the telemetry ledger sidecar is unloaded).
func (s *State) LatestFunnel() (string, map[string]int) {
	if s == nil {
		return "", nil
	}
	maxDay := ""
	for d := range s.Funnel {
		if d > maxDay {
			maxDay = d
		}
	}
	if maxDay != "" {
		return maxDay, maps.Clone(s.Funnel[maxDay].Tokens)
	}
	if s.latestFunnelDay != "" {
		return s.latestFunnelDay, maps.Clone(s.latestFunnelToks)
	}
	return "", nil
}

func (s *State) captureLatestFunnel() {
	if s == nil {
		return
	}
	s.latestFunnelWarmed = true
	if len(s.Funnel) == 0 {
		return
	}
	maxDay := ""
	for d := range s.Funnel {
		if d > maxDay {
			maxDay = d
		}
	}
	if maxDay != "" {
		s.latestFunnelDay = maxDay
		s.latestFunnelToks = maps.Clone(s.Funnel[maxDay].Tokens)
	}
}

// ExtractGraphHotEntities projects active canonical root nodes and their merged surface names/aliases
// in sorted NodeID order so recall indexing/matching works identically after Graph is unloaded.
func ExtractGraphHotEntities(g *Graph, isDisallowedType func(string) bool) []GraphHotEntity {
	if g == nil || len(g.Nodes) == 0 {
		return nil
	}
	activeRoot := func(n *Node) bool {
		if n == nil || n.MergedInto != "" || n.Status == "not_entity" || n.Status == "archived" {
			return false
		}
		if isDisallowedType != nil && isDisallowedType(n.Type) {
			return false
		}
		return true
	}
	allNames := map[string][]string{}
	var ids []string
	for id, n := range g.Nodes {
		if n == nil || n.Status == "not_entity" || n.Status == "archived" || id == "me" {
			continue
		}
		rootID := g.Resolve(id)
		root := g.Nodes[rootID]
		if rootID == "me" || !activeRoot(root) {
			continue
		}
		if id == rootID {
			ids = append(ids, id)
		}
		allNames[rootID] = append(allNames[rootID], n.Name)
		for _, a := range n.Aliases {
			allNames[rootID] = append(allNames[rootID], a.Name)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	out := make([]GraphHotEntity, 0, len(ids))
	for _, id := range ids {
		n := g.Nodes[id]
		out = append(out, GraphHotEntity{
			NodeID:   id,
			Name:     n.Name,
			Type:     n.Type,
			AllNames: allNames[id],
		})
	}
	return out
}

// ExtractGraphProjectNodes builds the small project-node name/alias table from g.
func ExtractGraphProjectNodes(g *Graph) []GraphProjectNode {
	if g == nil || len(g.Nodes) == 0 {
		return nil
	}
	var out []GraphProjectNode
	for _, n := range g.Nodes {
		if n == nil || n.MergedInto != "" || !strings.EqualFold(strings.TrimSpace(n.Type), entry.ScopeProject) {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(n.Status))
		if status == "not_entity" || status == "archived" {
			continue
		}
		name := strings.TrimSpace(n.Name)
		if name == "" {
			continue
		}
		var aliases []string
		for _, a := range n.Aliases {
			if an := strings.TrimSpace(a.Name); an != "" {
				aliases = append(aliases, an)
			}
		}
		out = append(out, GraphProjectNode{Name: name, Aliases: aliases})
	}
	return out
}

// ExtractGraphEntityDir extracts sorted person/org directory summaries from g for Atlas projection.
func ExtractGraphEntityDir(g *Graph) []GraphEntitySummary {
	if g == nil || len(g.Nodes) == 0 {
		return nil
	}
	ids := make([]string, 0, len(g.Nodes))
	for id := range g.Nodes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var out []GraphEntitySummary
	for _, id := range ids {
		n := g.Nodes[id]
		if n == nil || n.MergedInto != "" || n.Status == "not_entity" {
			continue
		}
		if n.Type != "person" && n.Type != "org" && n.Type != "organization" {
			continue
		}
		name := strings.TrimSpace(n.Name)
		if name == "" {
			continue
		}
		aliases := make([]string, 0, len(n.Aliases))
		for _, a := range n.Aliases {
			if an := strings.TrimSpace(a.Name); an != "" {
				aliases = append(aliases, an)
			}
		}
		kind := n.Type
		if kind == "organization" {
			kind = "org"
		}
		out = append(out, GraphEntitySummary{Name: name, Aliases: aliases, Kind: kind})
	}
	return out
}

// ExtractGraphProjectTaskCounts aggregates active/archived task node counts keyed by lowercased project name.
func ExtractGraphProjectTaskCounts(g *Graph) map[string]GraphProjectTaskCounts {
	if g == nil || len(g.Nodes) == 0 {
		return nil
	}
	var out map[string]GraphProjectTaskCounts
	for _, n := range g.Nodes {
		if n == nil || n.Type != "task" || n.MergedInto != "" {
			continue
		}
		proj := strings.ToLower(strings.TrimSpace(n.Attrs["project"]))
		if proj == "" {
			continue
		}
		if out == nil {
			out = map[string]GraphProjectTaskCounts{}
		}
		c := out[proj]
		switch strings.ToLower(strings.TrimSpace(n.Attrs["status"])) {
		case "done", "archived", "dropped":
			c.Archived++
		default:
			if n.Status == "archived" {
				c.Archived++
			} else {
				c.Active++
			}
		}
		out[proj] = c
	}
	return out
}

func (s *Store) initLedgerSlotsLocked(rt *splitRuntime, lazyLedgers bool) {
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	if s.ledgerSlots == nil {
		s.ledgerSlots = make(map[LedgerDomain]*ledgerSlot, len(allLazyLedgerDomains))
	}
	for _, dom := range allLazyLedgerDomains {
		prev := s.ledgerSlots[dom]
		slot := &ledgerSlot{}
		if prev != nil {
			slot.refs = prev.refs
		}
		if rt == nil || !lazyLedgers {
			slot.loaded = true
		} else {
			files := ledgerDomainFiles(dom)
			allBacked := true
			for _, f := range files {
				if _, ok := rt.files[f]; !ok {
					allBacked = false
					break
				}
			}
			if !allBacked {
				// Legacy v3 split state whose inline data has not yet been written out as a sidecar.
				slot.loaded = true
				slot.inline = true
			} else {
				slot.loaded = false
			}
		}
		s.ledgerSlots[dom] = slot
	}
}

// LazyLedgersActive reports whether the store manages cold ledger domains on demand.
func (s *Store) LazyLedgersActive() bool {
	return s != nil && s.openOpts.LazyLedgers && s.split != nil
}

// LedgerLoaded reports whether dom is currently materialized in Store.S.
func (s *Store) LedgerLoaded(dom LedgerDomain) bool {
	if s == nil {
		return false
	}
	norm, ok := canonicalLedgerDomain(string(dom))
	if !ok {
		return true
	}
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	if !s.openOpts.LazyLedgers || s.split == nil || s.ledgerSlots == nil {
		return true
	}
	slot := s.ledgerSlots[norm]
	return slot == nil || slot.loaded
}

// LedgerRefs returns the active AcquireLedger lease count for dom.
func (s *Store) LedgerRefs(dom LedgerDomain) int {
	if s == nil {
		return 0
	}
	norm, ok := canonicalLedgerDomain(string(dom))
	if !ok {
		return 0
	}
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	if s.ledgerSlots == nil {
		return 0
	}
	if slot := s.ledgerSlots[norm]; slot != nil {
		return slot.refs
	}
	return 0
}

// isLedgerFileLoadedLocked reports whether the sidecar file's domain is currently loaded in Store.S.
// Call with s.mu held.
func (s *Store) isLedgerFileLoadedLocked(file string) bool {
	if s == nil || s.split == nil || !s.openOpts.LazyLedgers {
		return true
	}
	dom, ok := canonicalLedgerDomain(file)
	if !ok {
		return true
	}
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	if s.ledgerSlots == nil {
		return true
	}
	slot := s.ledgerSlots[dom]
	return slot == nil || slot.loaded
}

// MarkLedgerDirty records that domains were mutated in memory so they are not unloaded before the
// next Save commits them to disk. Call with s.mu held.
func (s *Store) MarkLedgerDirty(domains ...LedgerDomain) {
	if s == nil || !s.openOpts.LazyLedgers || s.split == nil {
		return
	}
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	for _, raw := range domains {
		dom, ok := canonicalLedgerDomain(string(raw))
		if !ok {
			continue
		}
		slot := s.ledgerSlots[dom]
		if slot == nil {
			slot = &ledgerSlot{loaded: true}
			s.ledgerSlots[dom] = slot
		}
		s.ledgerDirtySeq++
		slot.dirty = true
		slot.dirtySeq = s.ledgerDirtySeq
	}
}

// ensureLedgerLoadedLocked loads dom from its split sidecar if it is currently unloaded.
// Call with s.mu held.
func (s *Store) ensureLedgerLoadedLocked(dom LedgerDomain) error {
	if s == nil || s.S == nil || s.split == nil || !s.openOpts.LazyLedgers {
		return nil
	}
	norm, ok := canonicalLedgerDomain(string(dom))
	if !ok {
		return nil
	}
	s.ledgerMu.Lock()
	slot := s.ledgerSlots[norm]
	if slot == nil {
		slot = &ledgerSlot{loaded: true}
		s.ledgerSlots[norm] = slot
	}
	if slot.loaded {
		s.ledgerMu.Unlock()
		return nil
	}
	s.ledgerMu.Unlock()

	if err := s.loadLedgerDomainFromDiskLocked(norm); err != nil {
		return err
	}

	s.ledgerMu.Lock()
	slot.loaded = true
	s.ledgerMu.Unlock()
	return nil
}

func (s *Store) loadLedgerDomainFromDiskLocked(dom LedgerDomain) error {
	files := ledgerDomainFiles(dom)
	// Clear target first so SeenSessions hot+archive starts clean.
	clearLedgerDomainState(s.S, dom)
	for _, rel := range files {
		d, ok := ledgerDomainByFile(rel)
		if !ok {
			return fmt.Errorf("state split: unknown ledger domain %s", rel)
		}
		b, err := os.ReadFile(splitPath(s.Dir, rel))
		if err != nil {
			return fmt.Errorf("state split: load %s: %w", rel, err)
		}
		if err := d.decode(b, s.S, s.Dir); err != nil {
			return fmt.Errorf("state split: decode %s: %w", rel, err)
		}
	}
	switch dom {
	case LedgerDomainGraph:
		if s.S.Graph == nil {
			s.S.Graph = &Graph{}
		}
		s.S.Graph.init()
		if s.publishedGen > 0 {
			s.graphGen = s.publishedGen + 1
		}
	case LedgerDomainProposals:
		if s.publishedGen > 0 {
			s.proposalsGen = s.publishedGen + 1
		}
	case LedgerDomainDigests:
		if s.S.Digests == nil {
			s.S.Digests = map[string]*Digest{}
		}
	case LedgerDomainTriage:
		if s.S.Triage == nil {
			s.S.Triage = map[string]*TriageTag{}
		}
	case LedgerDomainAdmitted:
		if s.S.Admitted == nil {
			s.S.Admitted = map[string][]string{}
		}
	case LedgerDomainTelemetry:
		if s.S.Funnel == nil {
			s.S.Funnel = map[string]Funnel{}
		}
		if s.S.Samples == nil {
			s.S.Samples = map[string][]string{}
		}
		s.S.captureLatestFunnel()
	}
	return nil
}

func clearLedgerDomainState(st *State, dom LedgerDomain) {
	if st == nil {
		return
	}
	switch dom {
	case LedgerDomainGraph:
		st.Graph = nil
	case LedgerDomainSeenSessions:
		st.SeenSessions = nil
		st.SessionHistory = nil
	case LedgerDomainTriage:
		st.Triage = nil
	case LedgerDomainDigs:
		st.Digs = nil
	case LedgerDomainCorrections:
		st.Corrections = nil
	case LedgerDomainApplied:
		st.Applied = nil
	case LedgerDomainAdmitted:
		st.Admitted = nil
	case LedgerDomainRejections:
		st.Rejections = nil
	case LedgerDomainProposals:
		st.Proposals = nil
	case LedgerDomainDigests:
		st.Digests = nil
	case LedgerDomainTelemetry:
		st.Usage = nil
		st.Funnel = nil
		st.Samples = nil
		st.Readings = nil
		st.SpeakerChecks = nil
	}
}

func (s *Store) normalizeLedgerDomains(domains []LedgerDomain) []LedgerDomain {
	if len(domains) == 0 {
		return AllLazyLedgerDomains()
	}
	seen := make(map[LedgerDomain]bool, len(domains))
	out := make([]LedgerDomain, 0, len(domains))
	for _, raw := range domains {
		norm, ok := canonicalLedgerDomain(string(raw))
		if !ok || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}

// AcquireAllLedgers loads every on-demand historical ledger domain and returns an idempotent release function.
// Call both AcquireAllLedgers and the returned release function with the store's lock held.
func (s *Store) AcquireAllLedgers() (func(), error) {
	return s.AcquireLedger(allLazyLedgerDomains...)
}

// AcquireLedger loads the named on-demand ledger domains (all lazy domains when empty), increments
// their reference counts, and returns an idempotent release function. When a domain's reference count
// drops to zero and it has no uncommitted mutations, its in-memory slices/maps are released so serve
// mode stays lean. Call both AcquireLedger and the returned release function with the store's lock held.
func (s *Store) AcquireLedger(domains ...LedgerDomain) (func(), error) {
	if s == nil || s.S == nil {
		return func() {}, nil
	}
	want := s.normalizeLedgerDomains(domains)
	if len(want) == 0 {
		return func() {}, nil
	}
	acquired := make([]LedgerDomain, 0, len(want))
	for _, dom := range want {
		if err := s.ensureLedgerLoadedLocked(dom); err != nil {
			// Roll back already-incremented refs on partial failure.
			s.ReleaseLedger(acquired...)
			return func() {}, err
		}
		s.ledgerMu.Lock()
		if s.ledgerSlots == nil {
			s.ledgerSlots = make(map[LedgerDomain]*ledgerSlot, len(allLazyLedgerDomains))
		}
		slot := s.ledgerSlots[dom]
		if slot == nil {
			slot = &ledgerSlot{loaded: true}
			s.ledgerSlots[dom] = slot
		}
		slot.refs++
		s.ledgerMu.Unlock()
		acquired = append(acquired, dom)
	}
	released := false
	return func() {
		if released {
			return
		}
		released = true
		s.ReleaseLedger(acquired...)
	}, nil
}

// ReleaseLedger decrements the reference counts for domains and unloads any domain whose reference
// count reaches zero without uncommitted mutations or an active transaction. Call with s.mu held.
func (s *Store) ReleaseLedger(domains ...LedgerDomain) {
	if s == nil || s.S == nil {
		return
	}
	want := s.normalizeLedgerDomains(domains)
	if len(want) == 0 {
		return
	}
	txnActive := s.TxnActive()
	for _, dom := range want {
		shouldUnload := false
		candidateUnload := false
		s.ledgerMu.Lock()
		if s.ledgerSlots != nil {
			if slot := s.ledgerSlots[dom]; slot != nil {
				if slot.refs > 0 {
					slot.refs--
				}
				if slot.refs == 0 && s.openOpts.LazyLedgers && s.split != nil &&
					slot.loaded && !slot.dirty && !slot.inline && !txnActive {
					candidateUnload = true
				}
			}
		}
		s.ledgerMu.Unlock()
		if candidateUnload {
			// Check whether in-memory data matches committed sidecar before unloading (without
			// holding ledgerMu, preserving strict lock order mu -> saveMu -> ledgerMu).
			differs := s.ledgerDomainDiffersFromDiskLocked(dom)
			s.ledgerMu.Lock()
			if s.ledgerSlots != nil {
				if slot := s.ledgerSlots[dom]; slot != nil && slot.refs == 0 && slot.loaded && !slot.dirty && !slot.inline {
					if !differs {
						slot.loaded = false
						shouldUnload = true
					} else {
						s.ledgerDirtySeq++
						slot.dirty = true
						slot.dirtySeq = s.ledgerDirtySeq
					}
				}
			}
			s.ledgerMu.Unlock()
		}
		if shouldUnload {
			if dom == LedgerDomainGraph {
				s.refreshGraphHotIndexFromLoadedLocked()
			} else if dom == LedgerDomainTelemetry {
				s.S.captureLatestFunnel()
			} else if dom == LedgerDomainSeenSessions {
				s.S.captureSeenSessionHotSummaries()
			}
			clearLedgerDomainState(s.S, dom)
		}
	}
	if !txnActive && s.anyServeLazyActive() &&
		len(s.pendingDehydrateEntries) > 0 && s.totalLedgerRefs() == 0 {
		pending := s.pendingDehydrateEntries
		s.pendingDehydrateEntries = nil
		s.dehydrateCommittedServeEntriesLocked(pending)
	}
}

// ledgerDomainDiffersFromDiskLocked checks whether the in-memory contents of dom differ from the
// last committed sidecar hash on rt. Only invoked when unloading a refcount-0 domain in lazy mode.
// Caller holds s.mu (and does NOT hold s.ledgerMu); acquires s.saveMu briefly to read rt.sums.
func (s *Store) ledgerDomainDiffersFromDiskLocked(dom LedgerDomain) bool {
	if s.split == nil {
		return false
	}
	s.saveMu.Lock()
	rt := s.split
	if rt == nil {
		s.saveMu.Unlock()
		return false
	}
	expected := make(map[string]string, 2)
	for _, f := range ledgerDomainFiles(dom) {
		sum, ok := rt.sums[f]
		if !ok {
			s.saveMu.Unlock()
			return true
		}
		expected[f] = sum
	}
	s.saveMu.Unlock()

	now := s.nowTime()
	for _, f := range ledgerDomainFiles(dom) {
		d, ok := ledgerDomainByFile(f)
		if !ok {
			continue
		}
		b, _, err := d.encode(s.S, now)
		if err != nil {
			return true
		}
		if splitSHA256Hex(b) != expected[f] {
			return true
		}
	}
	return false
}

// FinishDetachedSaveLocked runs post-commit ledger cleanup and committed-entry evidence dehydration
// after a detached SaveSnapshot.Write() succeeded on disk. Only domains whose dirtySeq is covered
// by p and that still match the committed sidecar are cleared/unloaded, and only entries whose
// pointer matches p's frozen snapshot are dehydrated. Call with s.mu held.
func (s *Store) FinishDetachedSaveLocked(p *SaveSnapshot) {
	if s == nil || s.S == nil || p == nil || !p.committed {
		return
	}
	s.onLedgersSavedLocked(p)
}

// bindSplitSidecarsLocked mirrors the live splitRuntime sidecar handles onto s.S under s.mu
// (acquiring s.saveMu briefly in canonical mu -> saveMu order) so post-commit serve dehydration
// and lazy readers immediately observe newly created v5 sidecars after a cross-version Save.
func (s *Store) bindSplitSidecarsLocked() {
	if s == nil || s.S == nil || s.split == nil {
		return
	}
	s.saveMu.Lock()
	var (
		ev  *evidenceSidecar
		hot *hotEntriesSidecar
		ms  *memberSummarySidecar
	)
	if s.split != nil {
		ev = s.split.ev
		hot = s.split.hot
		ms = s.split.ms
	}
	s.saveMu.Unlock()
	if ev != nil {
		s.S.evSidecar = ev
	}
	if hot != nil {
		s.S.hotSidecar = hot
	}
	if ms != nil {
		s.S.msSidecar = ms
	}
	if (hot != nil || ms != nil) && s.S.transient == nil {
		s.S.transient = &serveTransientCache{}
	}
}

// onLedgersSavedLocked clears dirty/inline flags for domains persisted in p (whose dirtySeq is
// covered by p) and unloads any zero-ref domain when lazy ledgers are active, then strips
// committed run reports and dehydrates committed externalized evidence entries.
// Call with s.mu held strictly after p has committed to disk.
func (s *Store) onLedgersSavedLocked(p *SaveSnapshot) {
	if s == nil || s.S == nil || p == nil || !p.committed {
		return
	}
	s.bindSplitSidecarsLocked()
	txnActive := s.TxnActive()
	if len(p.loadedLedgers) > 0 {
		for _, dom := range allLazyLedgerDomains {
			files := ledgerDomainFiles(dom)
			saved := true
			for _, f := range files {
				if !p.loadedLedgers[f] {
					saved = false
					break
				}
			}
			if !saved {
				continue
			}
			snapDirtySeq := p.ledgerDirtySeq[dom]
			shouldUnload := false
			checkDisk := false
			s.ledgerMu.Lock()
			if s.ledgerSlots != nil {
				if slot := s.ledgerSlots[dom]; slot != nil {
					if slot.dirtySeq <= snapDirtySeq {
						if p.detached {
							// For detached saves, another caller may have mutated this loaded domain
							// without MarkLedgerDirty during the unlocked window; verify against disk
							// outside ledgerMu before clearing dirty/unloading.
							checkDisk = true
						} else {
							slot.dirty = false
							slot.inline = false
							if slot.refs == 0 && s.openOpts.LazyLedgers && s.split != nil && slot.loaded && !txnActive {
								slot.loaded = false
								shouldUnload = true
							}
						}
					} else {
						// Even if dirtied again during the unlocked window, the sidecar now exists on disk.
						slot.inline = false
					}
				}
			}
			s.ledgerMu.Unlock()
			if checkDisk {
				differs := s.ledgerDomainDiffersFromDiskLocked(dom)
				s.ledgerMu.Lock()
				if s.ledgerSlots != nil {
					if slot := s.ledgerSlots[dom]; slot != nil {
						slot.inline = false
						if slot.dirtySeq <= snapDirtySeq && !differs {
							slot.dirty = false
							if slot.refs == 0 && s.openOpts.LazyLedgers && s.split != nil && slot.loaded && !txnActive {
								slot.loaded = false
								shouldUnload = true
							}
						} else if differs {
							s.ledgerDirtySeq++
							slot.dirty = true
							slot.dirtySeq = s.ledgerDirtySeq
						}
					}
				}
				s.ledgerMu.Unlock()
			}
			if shouldUnload {
				if dom == LedgerDomainGraph {
					s.refreshGraphHotIndexFromLoadedLocked()
				} else if dom == LedgerDomainTelemetry {
					s.S.captureLatestFunnel()
				} else if dom == LedgerDomainSeenSessions {
					s.S.captureSeenSessionHotSummaries()
				}
				clearLedgerDomainState(s.S, dom)
			} else if dom == LedgerDomainGraph && s.S.Graph != nil {
				s.refreshGraphHotIndexFromLoadedLocked()
			} else if dom == LedgerDomainTelemetry && len(s.S.Funnel) > 0 {
				s.S.captureLatestFunnel()
			} else if dom == LedgerDomainSeenSessions && len(s.S.SeenSessions) > 0 {
				s.S.captureSeenSessionHotSummaries()
			}
		}
	}
	if s.openOpts.LazyLedgers && s.split != nil && !txnActive {
		s.stripCommittedRunReportsLocked()
	}
	if s.anyServeLazyActive() && !txnActive {
		if s.totalLedgerRefs() == 0 {
			s.pendingDehydrateEntries = nil
			if !p.detached {
				s.DehydrateServeEntriesLocked()
			} else {
				s.dehydrateCommittedServeEntriesLocked(p.entries)
			}
		} else {
			if !p.detached {
				// Freeze committed entry pointers so any MutateEntry after Save() and before
				// ReleaseLedger clones to a distinct pointer and is never prematurely dehydrated.
				s.publishedGen++
			}
			s.pendingDehydrateEntries = maps.Clone(p.entries)
		}
	}
}

func (s *Store) totalLedgerRefs() int {
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	total := 0
	for _, slot := range s.ledgerSlots {
		if slot != nil {
			total += slot.refs
		}
	}
	return total
}

func (s *Store) refreshGraphHotIndexFromLoadedLocked() {
	if s == nil || s.S == nil || s.S.Graph == nil || s.openOpts.BuildGraphHotIndex == nil {
		return
	}
	var digest string
	if s.split != nil {
		s.saveMu.Lock()
		if s.split != nil {
			if ref, ok := s.split.files[LedgerGraphFile]; ok {
				digest = ref.SHA256
			}
		}
		s.saveMu.Unlock()
	}
	s.refreshGraphHotIndexWithDigestLocked(digest)
}

func (s *Store) refreshGraphHotIndexWithDigestLocked(digest string) {
	if s == nil || s.S == nil || s.S.Graph == nil || s.openOpts.BuildGraphHotIndex == nil {
		return
	}
	idx := s.openOpts.BuildGraphHotIndex(s.S)
	if idx == nil {
		return
	}
	if digest != "" {
		idx.Digest = digest
	}
	s.S.SetGraphHotIndex(idx)
}

// warmLazyHotSummariesLocked derives lightweight GraphHotIndex and latest-funnel summaries in
// LazyLedgers mode without keeping raw Graph or Telemetry ledgers resident in memory.
// Call with s.mu held.
func (s *Store) warmLazyHotSummariesLocked() {
	if s == nil || s.S == nil || !s.openOpts.LazyLedgers || s.split == nil {
		return
	}
	if s.openOpts.BuildGraphHotIndex != nil {
		wantDigest := ""
		if ref, ok := s.split.files[LedgerGraphFile]; ok {
			wantDigest = ref.SHA256
		}
		needGraph := s.S.graphHot == nil || (wantDigest != "" && s.S.graphHot.Digest != wantDigest)
		if needGraph {
			if s.LedgerLoaded(LedgerDomainGraph) {
				s.refreshGraphHotIndexFromLoadedLocked()
			} else if _, ok := s.split.files[LedgerGraphFile]; ok {
				if err := s.ensureLedgerLoadedLocked(LedgerDomainGraph); err == nil {
					s.refreshGraphHotIndexFromLoadedLocked()
					s.unloadTransientLedgerLocked(LedgerDomainGraph)
				}
			}
		}
	}
	if len(s.S.Funnel) > 0 {
		s.S.captureLatestFunnel()
	} else if !s.S.latestFunnelWarmed && !s.LedgerLoaded(LedgerDomainTelemetry) {
		if _, ok := s.split.files[LedgerTelemetryFile]; ok {
			if err := s.ensureLedgerLoadedLocked(LedgerDomainTelemetry); err == nil {
				s.S.captureLatestFunnel()
				s.unloadTransientLedgerLocked(LedgerDomainTelemetry)
			}
		} else {
			s.S.latestFunnelWarmed = true
		}
	}
	if len(s.S.SeenSessions) > 0 {
		s.S.captureSeenSessionHotSummaries()
	} else if !s.S.quoteHintsWarmed && !s.LedgerLoaded(LedgerDomainSeenSessions) {
		if _, ok := s.split.files[LedgerSeenSessionsFile]; ok {
			if err := s.ensureLedgerLoadedLocked(LedgerDomainSeenSessions); err == nil {
				s.S.captureSeenSessionHotSummaries()
				s.unloadTransientLedgerLocked(LedgerDomainSeenSessions)
			}
		} else {
			s.S.quoteHintsWarmed = true
		}
	}
}

func (s *Store) unloadTransientLedgerLocked(dom LedgerDomain) {
	shouldUnload := false
	s.ledgerMu.Lock()
	if s.ledgerSlots != nil {
		if slot := s.ledgerSlots[dom]; slot != nil && slot.refs == 0 && !slot.dirty && !slot.inline && slot.loaded {
			slot.loaded = false
			shouldUnload = true
		}
	}
	s.ledgerMu.Unlock()
	if shouldUnload {
		clearLedgerDomainState(s.S, dom)
	}
}

func (s *Store) stripCommittedRunReportsLocked() {
	if s == nil || s.S == nil || s.split == nil || len(s.S.Runs) == 0 {
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.stripCommittedRunReportsSaveMuLocked()
}

// stripCommittedRunReportsSaveMuLocked clears in-memory Run.Report bodies already backed by
// archive/run-reports sidecars. Caller holds both s.mu and s.saveMu.
func (s *Store) stripCommittedRunReportsSaveMuLocked() {
	if s == nil || s.S == nil || s.split == nil || len(s.S.Runs) == 0 {
		return
	}
	rt := s.split
	if rt == nil || len(rt.reportSums) == 0 {
		return
	}
	var toStrip []int
	for i, r := range s.S.Runs {
		if r == nil || r.Report == "" || !safeRunReportID(r.ID) {
			continue
		}
		if rt.reportSums[r.ID] != "" {
			toStrip = append(toStrip, i)
		}
	}
	if len(toStrip) == 0 {
		return
	}
	if rt.inlineRunReports == nil {
		rt.inlineRunReports = make(map[string]bool, len(toStrip))
	}
	for _, idx := range toStrip {
		rt.inlineRunReports[s.S.Runs[idx].ID] = true
	}
	runs := slices.Clone(s.S.Runs)
	for _, idx := range toStrip {
		rc := *runs[idx]
		rc.Report = ""
		runs[idx] = &rc
	}
	s.S.Runs = runs
}

// HydrateEntryEvidenceLocked materializes full evidence for id in memory if it is currently lazy,
// cloning the entry and evLazy map under the CoW contract when a published snapshot shares them.
// Call with s.mu held.
func (s *Store) HydrateEntryEvidenceLocked(id string) {
	if s == nil || s.S == nil || len(s.S.evLazy) == 0 || s.S.evSidecar == nil {
		return
	}
	e := s.S.Entries[id]
	meta, lazy := entryIsLazy(e, s.S.evLazy)
	if !lazy {
		return
	}
	ev, ok, err := s.S.evSidecar.lookup(id)
	if err != nil || !ok || len(ev) == 0 {
		return
	}
	if s.publishedGen > 0 && e.Gen() <= s.publishedGen {
		orig := e
		cp := e.Clone()
		cp.SetGen(s.publishedGen + 1)
		s.S.Entries[id] = cp
		s.propagateEntryLazyPtrLocked(id, orig, cp)
		e = cp
	}
	e.Evidence = ev
	if len(e.Evidence) >= meta.count {
		s.deleteEvLazyKeyLocked(id)
	}
}

// HydrateAllEvidenceLocked loads all lazy externalized evidence rows back into s.S.Entries.
// Holds es.ioMu.RLock across reading the current generation metadata and streaming the sidecar
// so concurrent detached saves cannot remove the generation file mid-read.
// Call with s.mu held (e.g. before source-forget scrubs or full-evidence rewrites).
func (s *Store) HydrateAllEvidenceLocked() error {
	if s == nil || s.S == nil || len(s.S.evLazy) == 0 || s.S.evSidecar == nil {
		return nil
	}
	es := s.S.evSidecar
	es.ioMu.RLock()
	defer es.ioMu.RUnlock()
	gen, size := es.gen, es.size
	if gen <= 0 {
		s.clearEvLazyLocked()
		return nil
	}
	nextGen := uint64(0)
	if s.publishedGen > 0 {
		nextGen = s.publishedGen + 1
	}
	trackPending := s.openOpts.LazyEvidence && s.split != nil && !s.TxnActive() && s.totalLedgerRefs() > 0
	var hydrated map[string]*entry.Entry
	_, err := loadEvidenceSidecar(s.Dir, gen, size, func(id string, ev []entry.Evidence) {
		e := s.S.Entries[id]
		if e == nil {
			return
		}
		if _, lazy := entryIsLazy(e, s.S.evLazy); !lazy {
			return
		}
		if nextGen > 0 && e.Gen() <= s.publishedGen {
			orig := e
			cp := e.Clone()
			cp.SetGen(nextGen)
			s.S.Entries[id] = cp
			s.propagateEntryLazyPtrLocked(id, orig, cp)
			e = cp
		}
		e.Evidence = ev
		if trackPending {
			if hydrated == nil {
				hydrated = make(map[string]*entry.Entry, len(s.S.evLazy))
			}
			hydrated[id] = e
		}
	})
	if err != nil {
		return err
	}
	s.clearEvLazyLocked()
	if len(hydrated) > 0 {
		// Freeze freshly-hydrated committed pointers so subsequent MutateEntry clones to a new
		// pointer, while untouched entries re-dehydrate automatically when ledger leases reach zero.
		s.publishedGen++
		if s.pendingDehydrateEntries == nil {
			s.pendingDehydrateEntries = hydrated
		} else {
			maps.Copy(s.pendingDehydrateEntries, hydrated)
		}
	}
	return nil
}

// dehydrateCommittedEvidenceLocked dehydrates externalized entries that were committed in p.
// For synchronous in-lock saves (!p.detached), every externalized entry in s.S.Entries was
// committed; for detached saves (p.detached), only entries whose pointer matches p.entries[id]
// are dehydrated so concurrent mutations made while s.mu was released are never truncated.
func (s *Store) dehydrateCommittedEvidenceLocked(p *SaveSnapshot) {
	if s == nil || s.S == nil || s.split == nil || !s.openOpts.LazyEvidence || s.S.evSidecar == nil || p == nil || !p.committed {
		return
	}
	if !p.detached {
		s.DehydrateEvidenceLocked()
		return
	}
	s.dehydrateCommittedEntriesLocked(p.entries)
}

// dehydrateCommittedEntriesLocked dehydrates only externalized entries whose current pointer in
// s.S.Entries still strictly equals committed[id], guaranteeing unsaved post-commit mutations or
// newly inserted entries are never truncated. Call with s.mu held.
func (s *Store) dehydrateCommittedEntriesLocked(committed map[string]*entry.Entry) {
	if s == nil || s.S == nil || s.split == nil || !s.openOpts.LazyEvidence || s.S.evSidecar == nil || len(committed) == 0 {
		return
	}
	nextGen := uint64(0)
	if s.publishedGen > 0 {
		nextGen = s.publishedGen + 1
	}
	lazyMap := make(map[string]lazyEvidenceMeta, len(s.S.evLazy)+256)
	maps.Copy(lazyMap, s.S.evLazy)
	changed := false
	for id, e := range s.S.Entries {
		if e == nil {
			continue
		}
		if _, already := entryIsLazy(e, lazyMap); already {
			continue
		}
		if !evidenceExternal(e) {
			continue
		}
		snapE, ok := committed[id]
		if !ok || snapE != e {
			continue
		}
		if nextGen > 0 && e.Gen() <= s.publishedGen {
			orig := e
			cp := e.Clone()
			cp.SetGen(nextGen)
			s.S.Entries[id] = cp
			s.propagateEntryLazyPtrLocked(id, orig, cp)
			e = cp
		}
		meta := makeLazyEvidenceMeta(e, e.Evidence)
		e.Evidence = []entry.Evidence{e.Evidence[len(e.Evidence)-1]}
		lazyMap[id] = meta
		changed = true
	}
	if changed {
		s.S.evLazy = lazyMap
		if nextGen > 0 {
			s.evLazyGen = nextGen
		}
	}
}

// DehydrateEvidenceLocked trims externalized entries back to their latest representative row and
// populates State.evLazy when the store is split and LazyEvidence is enabled. Call with s.mu held
// strictly after Save/MigrateToSplit has committed the evidence sidecar on disk.
func (s *Store) DehydrateEvidenceLocked() {
	if s == nil || s.S == nil || s.split == nil || !s.openOpts.LazyEvidence || s.S.evSidecar == nil {
		return
	}
	s.pendingDehydrateEntries = nil
	nextGen := uint64(0)
	if s.publishedGen > 0 {
		nextGen = s.publishedGen + 1
	}
	lazyMap := make(map[string]lazyEvidenceMeta, len(s.S.evLazy)+256)
	maps.Copy(lazyMap, s.S.evLazy)
	for id, e := range s.S.Entries {
		if e == nil {
			continue
		}
		if _, already := entryIsLazy(e, lazyMap); already {
			continue
		}
		if !evidenceExternal(e) {
			continue
		}
		if nextGen > 0 && e.Gen() <= s.publishedGen {
			orig := e
			cp := e.Clone()
			cp.SetGen(nextGen)
			s.S.Entries[id] = cp
			s.propagateEntryLazyPtrLocked(id, orig, cp)
			e = cp
		}
		meta := makeLazyEvidenceMeta(e, e.Evidence)
		e.Evidence = []entry.Evidence{e.Evidence[len(e.Evidence)-1]}
		lazyMap[id] = meta
	}
	s.S.evLazy = lazyMap
	if nextGen > 0 {
		s.evLazyGen = nextGen
	}
}

func (s *Store) deleteEvLazyKeyLocked(id string) {
	if s == nil || s.S == nil || len(s.S.evLazy) == 0 {
		return
	}
	if _, ok := s.S.evLazy[id]; !ok {
		return
	}
	if s.publishedGen > 0 && s.evLazyGen <= s.publishedGen {
		s.S.evLazy = maps.Clone(s.S.evLazy)
		s.evLazyGen = s.publishedGen + 1
	}
	delete(s.S.evLazy, id)
	if len(s.S.evLazy) == 0 {
		s.S.evLazy = nil
	}
}

// LoadReadOnlyLedgers returns a shallow copy of base with the requested split ledger domains
// decoded directly from their atomically-written sidecars under dir, without acquiring Store.mu.
// Used as a lock-free read-only fallback when Store.mu is held by a long-running background pass.
func LoadReadOnlyLedgers(dir string, base *State, domains ...LedgerDomain) (*State, error) {
	if base == nil || dir == "" || len(domains) == 0 {
		return base, nil
	}
	out := *base
	seen := make(map[LedgerDomain]bool, len(domains))
	type filePayload struct {
		domain ledgerDomain
		data   []byte
	}
	for _, raw := range domains {
		dom, ok := canonicalLedgerDomain(string(raw))
		if !ok || seen[dom] {
			continue
		}
		seen[dom] = true
		files := ledgerDomainFiles(dom)
		payloads := make([]filePayload, 0, len(files))
		for _, f := range files {
			d, ok := ledgerDomainByFile(f)
			if !ok {
				continue
			}
			b, err := os.ReadFile(splitPath(dir, f))
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return base, err
			}
			payloads = append(payloads, filePayload{domain: d, data: b})
		}
		if len(payloads) == 0 {
			// Legacy v3 inline domain (no sidecar on disk): preserve base's read-only view.
			continue
		}
		// Reset target domain fields before decoding so decoders never mutate maps aliased from base.
		clearLedgerDomainState(&out, dom)
		for _, fp := range payloads {
			if err := fp.domain.decode(fp.data, &out, dir); err != nil {
				return base, err
			}
		}
		if dom == LedgerDomainGraph && out.Graph != nil {
			out.Graph.init()
		}
	}
	return &out, nil
}

func (s *Store) clearEvLazyLocked() {
	if s == nil || s.S == nil {
		return
	}
	s.S.evLazy = nil
	if s.publishedGen > 0 {
		s.evLazyGen = s.publishedGen + 1
	}
}
