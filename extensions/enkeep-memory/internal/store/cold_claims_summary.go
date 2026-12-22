package store

import (
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

const coldClaimsMaxMergeHops = 16

// BackfillColdClaimsOptions configures BackfillColdClaimsState and Store.BackfillColdClaims.
type BackfillColdClaimsOptions struct {
	DryRun bool
	Force  bool
}

// BackfillColdClaimsReport summarizes one idempotent MemberSummary.ColdClaims
// backfill pass. All fields are strictly content-free counts and schema versions.
type BackfillColdClaimsReport struct {
	DryRun                    bool `json:"dry_run,omitempty"`
	Force                     bool `json:"force,omitempty"`
	TargetVersion             int  `json:"target_version"`
	HasColdStore              bool `json:"has_cold_store"`
	HotEntriesScanned         int  `json:"hot_entries_scanned"`
	ContainersEligible        int  `json:"containers_eligible"`
	ContainersAlreadyReady    int  `json:"containers_already_ready"`
	ContainersUpdated         int  `json:"containers_updated"`
	ContainersEmptyColdClaims int  `json:"containers_empty_cold_claims"`
	ContainersCleared         int  `json:"containers_cleared,omitempty"`
	ColdMembersSummarized     int  `json:"cold_members_summarized"`
	StateWritten              bool `json:"state_written"`
	HasColdEntriesIndex       bool `json:"has_cold_entries_index"`
	ColdEntriesIndexNeeded    bool `json:"cold_entries_index_needed"`
	ColdEntriesIndexBuilt     bool `json:"cold_entries_index_built"`
}

// containerNeedsColdClaimsSummary reports whether root is a class/abstract member
// container with at least one direct member reference that is not hot (cold or
// missing/dangling) or whose hot merge chain leaves the hot map.
func containerNeedsColdClaimsSummary(root *entry.Entry, hot map[string]bool, hotEntries map[string]*entry.Entry) bool {
	if !settle.EntryIsMemberContainer(root) {
		return false
	}
	for _, raw := range root.Members {
		sid := strings.TrimSpace(raw)
		if sid == "" {
			continue
		}
		if !hot[sid] {
			return true
		}
		he := hotEntries[sid]
		if he != nil && !he.Live() && hotMergeChainLeavesHot(he, hot, hotEntries) {
			return true
		}
	}
	return false
}

// hotMergeChainLeavesHot reports whether following e.MergedInto from a non-live
// hot entry ever steps onto a non-hot ID within coldClaimsMaxMergeHops.
func hotMergeChainLeavesHot(e *entry.Entry, hot map[string]bool, hotEntries map[string]*entry.Entry) bool {
	if e == nil || e.Live() {
		return false
	}
	nextID := strings.TrimSpace(e.MergedInto)
	if nextID == "" {
		return false
	}
	seen := map[string]bool{}
	if id := strings.TrimSpace(e.ID); id != "" {
		seen[id] = true
	}
	for hops := 0; hops < coldClaimsMaxMergeHops; hops++ {
		if nextID == "" || seen[nextID] {
			return false
		}
		if !hot[nextID] {
			return true
		}
		seen[nextID] = true
		cur := hotEntries[nextID]
		if cur == nil || cur.Live() {
			return false
		}
		nextID = strings.TrimSpace(cur.MergedInto)
	}
	return false
}

// buildColdClaimsForContainer builds the lossless MemberSummary.ColdClaims tree
// for root's non-hot direct members (and any hot dead direct member whose merge
// chain leaves hot), matching settle.BuildContractMembers up to ColdClaimsMaxDepth.
func buildColdClaimsForContainer(root *entry.Entry, hot map[string]bool, lookup func(string) *entry.Entry) []entry.ColdClaimMember {
	return buildColdClaimsForContainerWithState(nil, root, hot, lookup)
}

func buildColdClaimsForContainerWithState(st *State, root *entry.Entry, hot map[string]bool, lookup func(string) *entry.Entry) []entry.ColdClaimMember {
	if !settle.EntryIsMemberContainer(root) || lookup == nil {
		return nil
	}
	rootID := strings.TrimSpace(root.ID)
	seenSibling := map[string]bool{}
	pathVisited := map[string]bool{}
	if rootID != "" {
		seenSibling[rootID] = true
		pathVisited[rootID] = true
	}

	var buildNode func(refID string, e *entry.Entry, depth int) (entry.ColdClaimMember, bool)
	buildNode = func(refID string, e *entry.Entry, depth int) (entry.ColdClaimMember, bool) {
		if e == nil {
			return entry.ColdClaimMember{}, false
		}
		if !e.Live() {
			resolved, ok := settle.ResolveEntryMergeChain(e, lookup)
			if !ok || resolved == nil {
				deadID := strings.TrimSpace(e.ID)
				cm := entry.ColdClaimMember{ID: deadID, Dead: true}
				if refID != "" && refID != deadID {
					cm.RefID = refID
				}
				return cm, true
			}
			if !resolved.Live() {
				deadID := strings.TrimSpace(resolved.ID)
				cm := entry.ColdClaimMember{
					ID:        deadID,
					Dead:      true,
					DeadCause: settle.DeadCauseOfEntry(resolved),
				}
				if refID != "" && refID != deadID {
					cm.RefID = refID
				}
				return cm, true
			}
			e = resolved
		}

		id := strings.TrimSpace(e.ID)
		// If the resolved live entry lives in the hot tier, emit a hot pointer so
		// online readers always consult the live hot entry without freezing hot state.
		if id != "" && hot[id] {
			cm := entry.ColdClaimMember{ID: id, HotRefID: id}
			if refID != "" && refID != id {
				cm.RefID = refID
			}
			return cm, true
		}

		if id != "" {
			if pathVisited[id] {
				cm := entry.ColdClaimMember{ID: id, CycleRef: true}
				if refID != "" && refID != id {
					cm.RefID = refID
				}
				return cm, true
			}
			pathVisited[id] = true
			defer delete(pathVisited, id)
		}

		cm := entry.ColdClaimMember{ID: id}
		if refID != "" && refID != id {
			cm.RefID = refID
		}
		if !settle.EntryIsMemberContainer(e) {
			cm.PersonFact = st.EntrySelfFact(e) || e.MemoryClass == entry.ClassCoreProfile
			if ok, _ := st.ClaimsReadable(e, e.Claims); ok {
				if len(e.Claims.G) > 0 {
					cm.Groups = e.Claims.Clone().G
				}
			} else {
				evEntry := e
				if st != nil {
					if full := st.EntryEvidence(e); len(full) != len(e.Evidence) {
						cp := *e
						cp.Evidence = full
						evEntry = &cp
					}
				}
				lc, err := entry.LegacyClaims(evEntry, entry.ClaimBirthChannel(evEntry))
				if err != nil {
					cm.Fallback = buildColdClaimFallback(evEntry)
				} else if lc != nil && len(lc.G) > 0 {
					cm.Groups = lc.G
				}
			}
			if e.Seed != nil && coldClaimNeedsSeed(cm.Groups, cm.Fallback) {
				sd := *e.Seed
				sd.Text = ""
				cm.Seed = &sd
			}
			return cm, true
		}

		cm.Container = true
		if depth < entry.ColdClaimsMaxDepth {
			childSeen := map[string]bool{}
			if id != "" {
				childSeen[id] = true
			}
			for _, rawChild := range e.Members {
				cid := strings.TrimSpace(rawChild)
				if cid == "" || childSeen[cid] {
					continue
				}
				childSeen[cid] = true
				ce := lookup(cid)
				if ce == nil {
					continue
				}
				if hot[cid] && ce.Live() {
					cm.Members = append(cm.Members, entry.ColdClaimMember{
						ID:       cid,
						HotRefID: cid,
					})
					continue
				}
				if child, ok := buildNode(cid, ce, depth+1); ok {
					cm.Members = append(cm.Members, child)
				}
			}
		}
		return cm, true
	}

	var out []entry.ColdClaimMember
	for _, raw := range root.Members {
		sid := strings.TrimSpace(raw)
		if sid == "" || seenSibling[sid] {
			continue
		}
		seenSibling[sid] = true
		se := lookup(sid)
		if se == nil {
			continue
		}
		if hot[sid] {
			if se.Live() {
				continue
			}
			// Hot dead member whose merge chain stays strictly within hot is resolved
			// live from hotLookup online; only summarize chains that touch non-hot IDs.
			if !mergeChainLeavesHotWithLookup(se, hot, lookup) {
				continue
			}
		}
		if cm, ok := buildNode(sid, se, 2); ok {
			out = append(out, cm)
		}
	}
	return out
}

func mergeChainLeavesHotWithLookup(e *entry.Entry, hot map[string]bool, lookup func(string) *entry.Entry) bool {
	if e == nil || e.Live() {
		return false
	}
	nextID := strings.TrimSpace(e.MergedInto)
	if nextID == "" {
		return false
	}
	seen := map[string]bool{}
	if id := strings.TrimSpace(e.ID); id != "" {
		seen[id] = true
	}
	for hops := 0; hops < coldClaimsMaxMergeHops; hops++ {
		if nextID == "" || seen[nextID] {
			return false
		}
		if !hot[nextID] {
			return true
		}
		seen[nextID] = true
		cur := lookup(nextID)
		if cur == nil || cur.Live() {
			return false
		}
		nextID = strings.TrimSpace(cur.MergedInto)
	}
	return false
}

func coldClaimNeedsSeed(groups []entry.ClaimGroup, fb *entry.ColdClaimFallback) bool {
	if fb != nil {
		return true
	}
	for _, g := range groups {
		if g.K.B == entry.ClaimBornSeedConfirmed || g.K.B == entry.ClaimBornSeedOther || g.K.Ss == entry.ClaimLegacy {
			return true
		}
	}
	return false
}

func buildColdClaimFallback(e *entry.Entry) *entry.ColdClaimFallback {
	if e == nil {
		return nil
	}
	fb := &entry.ColdClaimFallback{}
	if len(e.Scopes) > 0 {
		fb.Scopes = slices.Clone(e.Scopes)
	}
	if e.Vt != nil {
		vt := *e.Vt
		fb.Vt = &vt
	} else if strings.TrimSpace(e.ValidFrom) != "" || strings.TrimSpace(e.ValidTo) != "" {
		fb.Vt = &entry.ValidTime{
			F: strings.TrimSpace(e.ValidFrom),
			T: strings.TrimSpace(e.ValidTo),
		}
	}
	if e.Leverage != nil {
		fb.Reach = e.Leverage.Reach
		fb.Horizon = e.Leverage.Horizon
	}
	if len(e.Evidence) > 0 {
		evs := make([]entry.Evidence, len(e.Evidence))
		for i, ev := range e.Evidence {
			evs[i] = entry.Evidence{
				Source:       ev.Source,
				Ref:          ev.Ref,
				Day:          ev.Day,
				N:            ev.N,
				Who:          ev.Who,
				Workspace:    ev.Workspace,
				Space:        ev.Space,
				SessionClass: ev.SessionClass,
				Authority:    ev.Authority,
				Role:         ev.Role,
				Era:          ev.Era,
				Ch:           ev.Ch,
				Chg:          ev.Chg,
			}
		}
		fb.Evidence = evs
	}
	return fb
}

func countColdClaimNodes(members []entry.ColdClaimMember) int {
	total := 0
	for i := range members {
		total++
		if len(members[i].Members) > 0 {
			total += countColdClaimNodes(members[i].Members)
		}
	}
	return total
}

func internColdClaims(members []entry.ColdClaimMember) []entry.ColdClaimMember {
	if len(members) == 0 {
		return nil
	}
	pool := make(stringPool, 16)
	return internColdClaimsWith(members, pool.intern)
}

func internColdClaimsWith(members []entry.ColdClaimMember, intern func(string) string) []entry.ColdClaimMember {
	if len(members) == 0 {
		return nil
	}
	if intern == nil {
		pool := make(stringPool, 16)
		intern = pool.intern
	}
	members = compactSlice(members)
	for i := range members {
		m := &members[i]
		m.RefID = intern(m.RefID)
		m.ID = intern(m.ID)
		m.HotRefID = intern(m.HotRefID)
		m.DeadCause = intern(m.DeadCause)
		if len(m.Groups) > 0 {
			m.Groups = compactSlice(m.Groups)
			for gi := range m.Groups {
				internClaimGroupWith(&m.Groups[gi], intern)
			}
		} else {
			m.Groups = nil
		}
		if m.Seed != nil {
			m.Seed.Source = intern(m.Seed.Source)
			m.Seed.Kind = intern(m.Seed.Kind)
			m.Seed.Category = intern(m.Seed.Category)
			m.Seed.Confirmed = intern(m.Seed.Confirmed)
			m.Seed.Effective = intern(m.Seed.Effective)
			m.Seed.Expiring = intern(m.Seed.Expiring)
		}
		if fb := m.Fallback; fb != nil {
			fb.Reach = intern(fb.Reach)
			fb.Horizon = intern(fb.Horizon)
			if len(fb.Scopes) > 0 {
				fb.Scopes = compactSlice(fb.Scopes)
				for si := range fb.Scopes {
					fb.Scopes[si].Kind = intern(fb.Scopes[si].Kind)
					fb.Scopes[si].Name = intern(fb.Scopes[si].Name)
				}
			} else {
				fb.Scopes = nil
			}
			if fb.Vt != nil {
				fb.Vt.F = intern(fb.Vt.F)
				fb.Vt.T = intern(fb.Vt.T)
				fb.Vt.P = intern(fb.Vt.P)
				fb.Vt.B = intern(fb.Vt.B)
			}
			if len(fb.Evidence) > 0 {
				fb.Evidence = compactSlice(fb.Evidence)
				for ei := range fb.Evidence {
					ev := &fb.Evidence[ei]
					ev.Source = intern(ev.Source)
					ev.Ref = intern(ev.Ref)
					ev.Day = intern(ev.Day)
					ev.Who = intern(ev.Who)
					ev.Workspace = intern(ev.Workspace)
					ev.Space = intern(ev.Space)
					ev.SessionClass = entry.SessionClass(intern(string(ev.SessionClass)))
					ev.Authority = entry.SpeakerAuthority(intern(string(ev.Authority)))
					ev.Role = intern(ev.Role)
					ev.Era = intern(ev.Era)
					ev.Ch = entry.Channel(intern(string(ev.Ch)))
				}
			} else {
				fb.Evidence = nil
			}
		}
		if len(m.Members) > 0 {
			m.Members = internColdClaimsWith(m.Members, intern)
		} else {
			m.Members = nil
		}
	}
	return members
}

func internClaimGroupWith(g *entry.ClaimGroup, intern func(string) string) {
	if g == nil {
		return
	}
	g.ID = intern(g.ID)
	g.Sit = intern(g.Sit)
	g.Exc = intern(g.Exc)
	g.K.Ss = intern(g.K.Ss)
	g.K.B = intern(g.K.B)
	g.K.R = intern(g.K.R)
	g.K.C = intern(g.K.C)
	if len(g.K.Sc) > 0 {
		g.K.Sc = compactSlice(g.K.Sc)
		for i := range g.K.Sc {
			g.K.Sc[i].K = intern(g.K.Sc[i].K)
			g.K.Sc[i].N = intern(g.K.Sc[i].N)
		}
	} else {
		g.K.Sc = nil
	}
	if len(g.K.To) > 0 {
		g.K.To = compactSlice(g.K.To)
		for i := range g.K.To {
			g.K.To[i] = intern(g.K.To[i])
		}
	} else {
		g.K.To = nil
	}
	if g.K.T != nil {
		g.K.T.F = intern(g.K.T.F)
		g.K.T.U = intern(g.K.T.U)
		g.K.T.Todo = intern(g.K.T.Todo)
		g.K.T.H = intern(g.K.T.H)
	}
	if len(g.SN) > 0 {
		g.SN = compactSlice(g.SN)
		for i := range g.SN {
			g.SN[i] = intern(g.SN[i])
		}
	} else {
		g.SN = nil
	}
	g.P = compactNonNilSlice(g.P)
	for i := range g.P {
		p := &g.P[i]
		p.S = intern(p.S)
		p.RK = intern(p.RK)
		p.T = intern(p.T)
		p.Sp = intern(p.Sp)
		p.Ws = intern(p.Ws)
		p.Cls = intern(p.Cls)
		p.Au = intern(p.Au)
		p.Ro = intern(p.Ro)
		p.Era = intern(p.Era)
	}
	g.U = compactNonNilSlice(g.U)
	for i := range g.U {
		u := &g.U[i]
		u.R = intern(u.R)
		u.C = intern(u.C)
		u.X = compactNonNilSlice(u.X)
		for j := range u.X {
			u.X[j].D = intern(u.X[j].D)
		}
	}
}

// MarkColdDirty records one or more entry IDs as dirty for cold-tier / ColdClaims
// reconciliation when callers modify or delete entries in s.S.Entries outside
// MutateEntry (e.g. offline era-purge). Call with the store lock held (or from
// an exclusive offline maintenance CLI).
func (s *Store) MarkColdDirty(ids ...string) {
	if s == nil {
		return
	}
	for _, raw := range ids {
		if id := strings.TrimSpace(raw); id != "" {
			s.markColdDirtyLocked(id)
		}
	}
}

// hotMemberMergeChainHitsDirty walks MergedInto starting from a non-live hot
// entry for up to coldClaimsMaxMergeHops hops and reports whether any node
// along the chain (including a non-hot hop whose ID was mutated/purged) is dirty.
func hotMemberMergeChainHitsDirty(start *entry.Entry, dirty map[string]bool, hotEntries map[string]*entry.Entry) bool {
	if start == nil || start.Live() {
		return false
	}
	seen := map[string]bool{}
	cur := start
	for hops := 0; hops < coldClaimsMaxMergeHops && cur != nil; hops++ {
		id := strings.TrimSpace(cur.ID)
		if id != "" {
			if seen[id] {
				return false
			}
			seen[id] = true
			if dirty[id] {
				return true
			}
		}
		if cur.Live() {
			return false
		}
		nextID := strings.TrimSpace(cur.MergedInto)
		if nextID == "" {
			return false
		}
		if dirty[nextID] {
			return true
		}
		cur = hotEntries[nextID]
	}
	return false
}

// reconcileDirtyColdClaimsLocked defensively invalidates ColdClaims on any
// hot container affected by mutations in s.coldDirty:
//   - a mutated container whose grain/members drifted from ColdClaims;
//   - any container whose ColdClaims references a mutated/faulted-in/purged entry;
//   - any container with a direct purged member or a non-live hot direct member
//     whose multi-hop MergedInto chain touches any dirty entry.
//
// Call with the store lock held.
func (s *Store) reconcileDirtyColdClaimsLocked() {
	if s == nil || s.S == nil || s.skipColdClaimsReconcile || len(s.coldDirty) == 0 {
		return
	}
	dirty := s.coldDirty
	hot := make(map[string]bool, len(s.S.Entries))
	for id, e := range s.S.Entries {
		if e != nil {
			hot[id] = true
		}
	}

	var toInvalidate []string
	for id, e := range s.S.Entries {
		if e == nil || s.S.EntryColdClaimsVersion(e) == 0 {
			continue
		}
		ms := s.S.MemberSummaryOf(e)
		if ms == nil || ms.ColdClaimsVersion == 0 {
			continue
		}
		if dirty[id] {
			if !settle.EntryIsMemberContainer(e) {
				toInvalidate = append(toInvalidate, id)
				continue
			}
			memberSet := make(map[string]bool, len(e.Members))
			for _, raw := range e.Members {
				if sid := strings.TrimSpace(raw); sid != "" {
					memberSet[sid] = true
				}
			}
			drifted := false
			covered := make(map[string]bool, len(ms.ColdClaims))
			for i := range ms.ColdClaims {
				ref := ms.ColdClaims[i].MemberRefID()
				if ref == "" || !memberSet[ref] {
					drifted = true
					break
				}
				covered[ref] = true
			}
			if !drifted {
				for sid := range memberSet {
					if covered[sid] {
						continue
					}
					he := s.S.Entries[sid]
					if he == nil || (!he.Live() && hotMergeChainLeavesHot(he, hot, s.S.Entries)) {
						drifted = true
						break
					}
				}
			}
			if drifted {
				toInvalidate = append(toInvalidate, id)
				continue
			}
		}
		if coldClaimTreeIntersects(ms.ColdClaims, dirty, s.S.Entries) {
			toInvalidate = append(toInvalidate, id)
			continue
		}
		for _, raw := range e.Members {
			sid := strings.TrimSpace(raw)
			if sid == "" {
				continue
			}
			he := s.S.Entries[sid]
			if he == nil {
				if dirty[sid] {
					toInvalidate = append(toInvalidate, id)
					break
				}
				continue
			}
			if !he.Live() && hotMemberMergeChainHitsDirty(he, dirty, s.S.Entries) {
				toInvalidate = append(toInvalidate, id)
				break
			}
		}
	}
	for _, id := range toInvalidate {
		s.MutateEntry(id).InvalidateColdClaimsSummary()
	}
}

func coldClaimTreeIntersects(members []entry.ColdClaimMember, ids map[string]bool, hotEntries map[string]*entry.Entry) bool {
	for i := range members {
		m := &members[i]
		if (m.ID != "" && ids[m.ID]) || (m.RefID != "" && ids[m.RefID]) {
			return true
		}
		if m.HotRefID != "" && hotEntries != nil {
			if he := hotEntries[m.HotRefID]; he != nil && !he.Live() && hotMemberMergeChainHitsDirty(he, ids, hotEntries) {
				return true
			}
		}
		if len(m.Members) > 0 && coldClaimTreeIntersects(m.Members, ids, hotEntries) {
			return true
		}
	}
	return false
}

// BackfillColdClaimsState computes and populates MemberSummary.ColdClaims (and
// stamps ColdClaimsVersion) on hot member containers in st without altering
// cold-tier partitioning or cold segment files. It is strictly idempotent: when
// all qualifying containers already carry ColdClaimsVersion == ColdClaimsSummaryVersion
// (or Force recomputes an equal projection), ContainersUpdated == 0 and no entries
// are modified. When opts.DryRun is true, st is never mutated.
func BackfillColdClaimsState(st *State, opts BackfillColdClaimsOptions) BackfillColdClaimsReport {
	return backfillColdClaimsWithMutator(st, opts, nil)
}

// BackfillColdClaims populates MemberSummary.ColdClaims on hot member containers
// and atomically builds a missing persisted sparse cold entries_index segment
// without triggering cold re-tiering or modifying existing cold data segments.
// It writes state.json atomically via SaveHotStateOnly only when at least one
// container changed (0 writes on idempotent re-run). Call with the store lock held.
func (s *Store) BackfillColdClaims(opts BackfillColdClaimsOptions) (BackfillColdClaimsReport, error) {
	if s == nil || s.S == nil {
		return BackfillColdClaimsReport{DryRun: opts.DryRun, Force: opts.Force, TargetVersion: entry.ColdClaimsSummaryVersion}, nil
	}
	if !opts.DryRun {
		s.reconcileDirtyColdClaimsLocked()
	}
	var idxHas, idxNeeded, idxBuilt bool
	if s.cold != nil && !s.coldLoaded {
		var err error
		idxHas, idxNeeded, idxBuilt, err = s.ensureColdEntriesIndexLocked(opts.DryRun, opts.Force)
		if err != nil {
			return BackfillColdClaimsReport{
				DryRun:                 opts.DryRun,
				Force:                  opts.Force,
				TargetVersion:          entry.ColdClaimsSummaryVersion,
				HasColdStore:           true,
				HasColdEntriesIndex:    idxHas,
				ColdEntriesIndexNeeded: idxNeeded,
			}, err
		}
	}
	var backfillDirtied []string
	var mutate func(string) *entry.Entry
	if !opts.DryRun {
		mutate = func(id string) *entry.Entry {
			wasDirty := s.coldDirty[id]
			e := s.MutateEntry(id)
			if !wasDirty {
				backfillDirtied = append(backfillDirtied, id)
			}
			return e
		}
	}
	rep := backfillColdClaimsWithMutator(s.S, opts, mutate)
	if s.cold != nil && !s.coldLoaded {
		rep.HasColdEntriesIndex = idxHas
		rep.ColdEntriesIndexNeeded = idxNeeded
		rep.ColdEntriesIndexBuilt = idxBuilt
	}
	if !opts.DryRun && (rep.ContainersUpdated > 0 || rep.ContainersCleared > 0) {
		s.skipColdClaimsReconcile = true
		wrote, err := s.SaveHotStateOnly()
		s.skipColdClaimsReconcile = false
		if err != nil {
			return rep, err
		}
		for _, id := range backfillDirtied {
			delete(s.coldDirty, id)
		}
		if len(s.coldDirty) == 0 {
			s.coldDirty = nil
		}
		rep.StateWritten = wrote
	}
	return rep, nil
}

func backfillColdClaimsWithMutator(st *State, opts BackfillColdClaimsOptions, mutate func(string) *entry.Entry) BackfillColdClaimsReport {
	rep := BackfillColdClaimsReport{
		DryRun:        opts.DryRun,
		Force:         opts.Force,
		TargetVersion: entry.ColdClaimsSummaryVersion,
	}
	if st == nil {
		return rep
	}
	rep.HasColdStore = st.HasColdStore()
	if rep.HasColdStore {
		rep.HasColdEntriesIndex = st.HasColdEntriesIndex()
		rep.ColdEntriesIndexNeeded = !rep.HasColdEntriesIndex || opts.Force
	}
	rep.HotEntriesScanned = len(st.Entries)

	hot := make(map[string]bool, len(st.Entries))
	ids := make([]string, 0, len(st.Entries))
	for id, e := range st.Entries {
		if e != nil {
			hot[id] = true
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	// Lazily initialize a pass-scoped cold lookup cache only if at least one
	// container actually needs cold resolution, so already-backfilled states
	// perform zero cold segment opens or reads.
	var lc *EntryLookupCache
	defer func() {
		if lc != nil {
			lc.Close()
		}
	}()
	lookup := func(id string) *entry.Entry {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		if e := st.Entries[id]; e != nil {
			return e
		}
		if !st.HasColdStore() {
			return nil
		}
		if lc == nil {
			lc = NewEntryLookupCache(st)
		}
		return lc.Lookup(id)
	}

	for _, id := range ids {
		e := st.Entries[id]
		if e == nil {
			continue
		}
		if !containerNeedsColdClaimsSummary(e, hot, st.Entries) {
			if st.EntryColdClaimsVersion(e) != 0 || st.EntryColdClaimsLen(e) > 0 {
				rep.ContainersCleared++
				if !opts.DryRun {
					target := e
					if mutate != nil {
						target = mutate(id)
					}
					target.InvalidateColdClaimsSummary()
				}
			}
			continue
		}

		rep.ContainersEligible++
		if !opts.Force && st.EntryColdClaimsReady(e) {
			rep.ContainersAlreadyReady++
			continue
		}

		coldClaims := buildColdClaimsForContainerWithState(st, e, hot, lookup)
		if len(coldClaims) > 0 {
			coldClaims = internColdClaims(coldClaims)
		}
		curMS := st.MemberSummaryOf(e)
		unchanged := curMS != nil &&
			curMS.ColdClaimsVersion == entry.ColdClaimsSummaryVersion &&
			entry.ColdClaimMembersEqual(curMS.ColdClaims, coldClaims)
		if unchanged {
			rep.ContainersAlreadyReady++
			continue
		}

		rep.ContainersUpdated++
		if len(coldClaims) == 0 {
			rep.ContainersEmptyColdClaims++
		} else {
			rep.ColdMembersSummarized += countColdClaimNodes(coldClaims)
		}
		if !opts.DryRun {
			target := e
			if mutate != nil {
				target = mutate(id)
			}
			if target.MemberSummary == nil {
				target.MemberSummary = &entry.MemberSummary{}
			}
			target.MemberSummary.ColdClaimsVersion = entry.ColdClaimsSummaryVersion
			target.MemberSummary.ColdClaims = coldClaims
			internMemberSummary(target.MemberSummary)
		}
	}
	return rep
}
