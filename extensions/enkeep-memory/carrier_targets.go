package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitaudit"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// maxCarrierMergeHops bounds merge-chain resolution across curated entries,
// ledger rules, and overview patterns, matching ledger.State.Resolve's 5-hop
// bound while guarding against cycles with an explicit visited set.
const maxCarrierMergeHops = 5

type carrierTargetKind string

const (
	carrierTargetEntry    carrierTargetKind = "entry"
	carrierTargetLedger   carrierTargetKind = "ledger"
	carrierTargetOverview carrierTargetKind = "overview"
)

// carrierTarget is the single shared classification of an entry or carrier ID
// used by applicability-import, exit-audit, and runtime alias resolution.
//
// Reason precedence is strictly mutually exclusive:
// merge_cycle / merge_hop_limit > merged > tombstoned > retired > demoted >
// era_closed > inactive:<status> > not_exported >
// class_changed / category_changed > no_live_backing > missing.
type carrierTarget struct {
	id               string
	kind             carrierTargetKind
	entry            *entry.Entry
	backing          []*entry.Entry
	origBackingIDs   []string
	skipReason       string
	transitionReason string
	mergedInto       string
	successorLive    bool
	mergeChainBroken bool
	hasMergeHop      bool
	hasExitClass     bool
	refuse           string
}

func (t carrierTarget) isActive() bool {
	return t.id != "" && t.refuse == "" && t.skipReason == "" && !t.mergeChainBroken && len(t.backing) > 0
}

// resolveCarrierTarget resolves id across curated entries (hot and cold tiers),
// portrait carriers, exported overview exit IDs (all five ExitID shapes), and
// ledger rules using one shared set of predicates.
func resolveCarrierTarget(id string, st, ovSt *store.State, src offlineExitSources, lookupOpt ...func(string) *entry.Entry) carrierTarget {
	id = strings.TrimSpace(id)
	if id == "" {
		return carrierTarget{skipReason: "missing"}
	}
	lookup := store.EntryLookup(st)
	if len(lookupOpt) > 0 && lookupOpt[0] != nil {
		lookup = lookupOpt[0]
	}
	// Carrier-shaped IDs live in the ledger/overview namespaces and can never
	// be curated entries. Skipping the entry lookup here avoids a full cold
	// segment scan for every such correction group on the runtime path.
	if !isCarrierShapedID(id) && lookup != nil {
		if e := lookup(id); e != nil {
			if e.Live() {
				return carrierTarget{
					id:             id,
					kind:           carrierTargetEntry,
					entry:          e,
					backing:        []*entry.Entry{e},
					origBackingIDs: []string{id},
				}
			}
			origBacking := entryBackingIDs(e)
			if strings.TrimSpace(e.MergedInto) != "" {
				target, live, broken := walkEntryMergeChain(lookup, id, e.MergedInto)
				if broken != "" {
					return carrierTarget{
						id:               id,
						kind:             carrierTargetEntry,
						origBackingIDs:   origBacking,
						skipReason:       broken,
						transitionReason: broken,
						mergeChainBroken: true,
						hasMergeHop:      true,
					}
				}
				return carrierTarget{
					id:               id,
					kind:             carrierTargetEntry,
					origBackingIDs:   origBacking,
					skipReason:       "merged",
					transitionReason: "merged",
					mergedInto:       target,
					successorLive:    live,
					hasMergeHop:      true,
				}
			}
			reason := inactiveEntryReason(e)
			return carrierTarget{
				id:               id,
				kind:             carrierTargetEntry,
				origBackingIDs:   origBacking,
				skipReason:       reason,
				transitionReason: reason,
			}
		}
	}
	if isPortraitCarrierID(id, src.Portrait) {
		return carrierTarget{
			id:     id,
			refuse: fmt.Sprintf("portrait carrier %q is not supported by applicability-import; record user-grade corrections on the backing curated entry IDs instead", id),
		}
	}
	if strings.HasPrefix(id, "ov:") {
		baseID, hasExitClass, valid := parseOverviewCarrierID(id)
		if !valid || src.Overview == nil {
			return carrierTarget{id: id, kind: carrierTargetOverview, skipReason: "missing"}
		}
		p := src.Overview.Patterns[baseID]
		if p == nil {
			return carrierTarget{id: id, kind: carrierTargetOverview, skipReason: "missing"}
		}
		origBacking := overviewCarrierBackingIDs(p)
		if p.Lifecycle == overview.Retired {
			if firstNext := extractOverviewMergeTarget(p.Reason); firstNext != "" {
				target, live, broken := walkOverviewMergeChain(st, ovSt, src.Overview, baseID, firstNext, lookup)
				if broken != "" {
					return carrierTarget{
						id:               id,
						kind:             carrierTargetOverview,
						origBackingIDs:   origBacking,
						skipReason:       broken,
						transitionReason: broken,
						mergeChainBroken: true,
						hasMergeHop:      true,
					}
				}
				return carrierTarget{
					id:               id,
					kind:             carrierTargetOverview,
					origBackingIDs:   origBacking,
					skipReason:       "merged",
					transitionReason: "merged",
					mergedInto:       target,
					successorLive:    live,
					hasMergeHop:      true,
				}
			}
			return carrierTarget{id: id, kind: carrierTargetOverview, origBackingIDs: origBacking, skipReason: "retired", transitionReason: "retired"}
		}
		if p.Lifecycle == overview.EraClosed {
			return carrierTarget{id: id, kind: carrierTargetOverview, origBackingIDs: origBacking, skipReason: "era_closed", transitionReason: "era_closed"}
		}
		if !p.Used() {
			reason := "inactive:" + strings.TrimSpace(p.Lifecycle)
			return carrierTarget{id: id, kind: carrierTargetOverview, origBackingIDs: origBacking, skipReason: reason, transitionReason: reason}
		}
		wantExitID := overview.ExitID(ovSt, p)
		if wantExitID == "" {
			return carrierTarget{id: id, kind: carrierTargetOverview, origBackingIDs: origBacking, skipReason: "not_exported", transitionReason: "not_exported"}
		}
		backing := liveEntriesByIDsLookup(lookup, origBacking)
		if !hasExitClass || id != wantExitID {
			trReason := "class_changed"
			if hasExitClass && strings.HasPrefix(id, "ov:cat:") && strings.HasPrefix(wantExitID, "ov:cat:") {
				trReason = "category_changed"
			}
			return carrierTarget{
				id:               id,
				kind:             carrierTargetOverview,
				origBackingIDs:   origBacking,
				transitionReason: trReason,
				mergedInto:       wantExitID,
				successorLive:    len(backing) > 0,
				hasExitClass:     hasExitClass,
				refuse:           fmt.Sprintf("overview carrier %q does not match its runtime exit ID %q (use the exported exit ID with its exit class)", id, wantExitID),
			}
		}
		if len(backing) == 0 {
			return carrierTarget{id: id, kind: carrierTargetOverview, origBackingIDs: origBacking, skipReason: "no_live_backing", transitionReason: "no_live_backing"}
		}
		return carrierTarget{id: id, kind: carrierTargetOverview, backing: backing, origBackingIDs: origBacking}
	}
	if src.Ledger != nil {
		if r := src.Ledger.Rules[id]; r != nil {
			baseIDs := r.BaseEvidenceIDs()
			if strings.TrimSpace(r.MergedInto) != "" {
				target, live, broken := walkLedgerMergeChain(st, src.Ledger, id, r.MergedInto, lookup)
				if broken != "" {
					return carrierTarget{
						id:               id,
						kind:             carrierTargetLedger,
						origBackingIDs:   baseIDs,
						skipReason:       broken,
						transitionReason: broken,
						mergeChainBroken: true,
						hasMergeHop:      true,
					}
				}
				return carrierTarget{
					id:               id,
					kind:             carrierTargetLedger,
					origBackingIDs:   baseIDs,
					skipReason:       "merged",
					transitionReason: "merged",
					mergedInto:       target,
					successorLive:    live,
					hasMergeHop:      true,
				}
			}
			if src.Ledger.IsLineageTombstoned(r.ID, baseIDs, r.Text) {
				return carrierTarget{id: id, kind: carrierTargetLedger, origBackingIDs: baseIDs, skipReason: "tombstoned", transitionReason: "tombstoned"}
			}
			if r.Status == ledger.StatusRetired {
				return carrierTarget{id: id, kind: carrierTargetLedger, origBackingIDs: baseIDs, skipReason: "retired", transitionReason: "retired"}
			}
			if r.Status == ledger.StatusDemoted {
				return carrierTarget{id: id, kind: carrierTargetLedger, origBackingIDs: baseIDs, skipReason: "demoted", transitionReason: "demoted"}
			}
			if !r.Status.Live() {
				reason := "inactive:" + string(r.Status)
				return carrierTarget{id: id, kind: carrierTargetLedger, origBackingIDs: baseIDs, skipReason: reason, transitionReason: reason}
			}
			backing := liveEntriesByIDsLookup(lookup, baseIDs)
			if len(backing) == 0 {
				return carrierTarget{id: id, kind: carrierTargetLedger, origBackingIDs: baseIDs, skipReason: "no_live_backing", transitionReason: "no_live_backing"}
			}
			return carrierTarget{id: id, kind: carrierTargetLedger, backing: backing, origBackingIDs: baseIDs}
		}
	}
	return carrierTarget{id: id, skipReason: "missing"}
}

// collectActiveCarrierGroups returns the active ledger and exported overview
// carrier groups mapped to their declared backing entry IDs using the exact
// same resolveCarrierTarget predicates used by applicability-import.
func collectActiveCarrierGroups(st, ovSt *store.State, src offlineExitSources) map[string][]string {
	out := map[string][]string{}
	if src.Ledger != nil {
		ids := make([]string, 0, len(src.Ledger.Rules))
		for id := range src.Ledger.Rules {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			tgt := resolveCarrierTarget(id, st, ovSt, src)
			if tgt.kind == carrierTargetLedger && tgt.isActive() {
				out[tgt.id] = tgt.origBackingIDs
			}
		}
	}
	if src.Overview != nil {
		ids := make([]string, 0, len(src.Overview.Patterns))
		for id := range src.Overview.Patterns {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			p := src.Overview.Patterns[id]
			if p == nil || !p.Used() {
				continue
			}
			exitID := overview.ExitID(ovSt, p)
			if exitID == "" {
				continue
			}
			tgt := resolveCarrierTarget(exitID, st, ovSt, src)
			if tgt.kind == carrierTargetOverview && tgt.isActive() {
				out[tgt.id] = tgt.origBackingIDs
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// newCarrierResolutionLookup returns an on-demand hot+cold entry lookup backed
// by a shared pass-scoped EntryLookupCache lease (instead of streaming entire
// cold segments via ColdEntriesByIDSet). Carrier-shaped IDs and hot entries
// never touch the cold tier, and callers must defer the returned release func.
func newCarrierResolutionLookup(st *store.State) (func(string) *entry.Entry, func()) {
	if st == nil {
		return nil, func() {}
	}
	if !st.HasColdStore() {
		return func(id string) *entry.Entry {
			id = strings.TrimSpace(id)
			if id == "" || isCarrierShapedID(id) {
				return nil
			}
			return st.Entries[id]
		}, func() {}
	}
	lc, release := store.AcquireScopedEntryLookupCache(st)
	return func(id string) *entry.Entry {
		id = strings.TrimSpace(id)
		if id == "" || isCarrierShapedID(id) {
			return nil
		}
		if e := st.Entries[id]; e != nil {
			return e
		}
		return lc.Lookup(id)
	}, release
}

// resolveCarrierTransitionsAndAliases inspects only the distinct group keys
// present in log and resolves every inactive, transitioned, or broken-chain
// entry/carrier through resolveCarrierTarget. It is the single constructor
// shared by offline exit-audit and online runtime alias resolution.
//
// Broken merge chains (cycles or > maxCarrierMergeHops hops) produce a
// ChainBroken transition with empty Successor and NEVER produce a runtime alias.
// Zero-transition logs return (nil, nil) without scanning full state maps.
func resolveCarrierTransitionsAndAliases(
	log []settle.ApplicabilityLogEvent,
	st, ovSt *store.State,
	src offlineExitSources,
	groupOf func(string) string,
	runtimeOnly ...bool,
) (map[string]exitaudit.CarrierTransition, map[string][]settle.CorrectionAlias) {
	runtime := len(runtimeOnly) > 0 && runtimeOnly[0]
	if len(log) == 0 {
		return nil, nil
	}
	seenGroups := map[string]bool{}
	var groups []string
	for _, ev := range log {
		g := strings.TrimSpace(ev.Group)
		if g == "" || seenGroups[g] {
			continue
		}
		seenGroups[g] = true
		groups = append(groups, g)
	}
	sort.Strings(groups)
	lookup, releaseLookup := newCarrierResolutionLookup(st)
	defer releaseLookup()

	var transitions map[string]exitaudit.CarrierTransition
	var aliasByTarget map[string]map[string]settle.CorrectionAliasKind

	for _, g := range groups {
		tgt := resolveCarrierTarget(g, st, ovSt, src, lookup)
		if tgt.isActive() {
			continue
		}
		if tgt.skipReason == "missing" {
			continue
		}
		// Non-merged inactive curated entries keep the mainline audit behavior:
		// their corrections remain missing_groups. Only an actual merge target
		// produces a transition alias/inactive-carrier record.
		if tgt.kind == carrierTargetEntry && !tgt.hasMergeHop {
			continue
		}
		if tgt.refuse != "" && (tgt.transitionReason == "" || (tgt.kind == carrierTargetOverview && !tgt.hasExitClass)) {
			continue
		}
		reason := tgt.transitionReason
		if reason == "" {
			reason = tgt.skipReason
		}
		tr := exitaudit.CarrierTransition{
			Reason:      reason,
			OrigBacking: resolveBackingIDsAlongMerges(tgt.origBackingIDs, st, lookup),
			ChainBroken: tgt.mergeChainBroken,
			HasMergeHop: tgt.hasMergeHop,
		}
		if !tgt.mergeChainBroken && tgt.successorLive && strings.TrimSpace(tgt.mergedInto) != "" {
			succ := strings.TrimSpace(tgt.mergedInto)
			tr.Successor = succ
			if !runtime && tgt.hasMergeHop {
				tr.OtherMergedSources = countOtherMergedSources(tgt, succ, st, ovSt, src)
			}
			fromGroup := settle.ApplicabilityGroupOf(g, groupOf)
			toGroup := settle.ApplicabilityGroupOf(succ, groupOf)
			if fromGroup != "" && toGroup != "" && fromGroup != toGroup {
				kind := settle.CorrectionAliasOneToOne
				if tgt.hasMergeHop {
					kind = settle.CorrectionAliasMerged
				}
				if aliasByTarget == nil {
					aliasByTarget = map[string]map[string]settle.CorrectionAliasKind{}
				}
				if aliasByTarget[toGroup] == nil {
					aliasByTarget[toGroup] = map[string]settle.CorrectionAliasKind{}
				}
				if prev, exists := aliasByTarget[toGroup][fromGroup]; !exists || prev == settle.CorrectionAliasOneToOne {
					aliasByTarget[toGroup][fromGroup] = kind
				}
			}
		}
		if transitions == nil {
			transitions = map[string]exitaudit.CarrierTransition{}
		}
		transitions[g] = tr
	}

	if len(aliasByTarget) == 0 {
		return transitions, nil
	}
	aliases := make(map[string][]settle.CorrectionAlias, len(aliasByTarget))
	for toGroup, froms := range aliasByTarget {
		list := make([]settle.CorrectionAlias, 0, len(froms))
		for fromGroup, kind := range froms {
			list = append(list, settle.CorrectionAlias{From: fromGroup, Kind: kind})
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].From != list[j].From {
				return list[i].From < list[j].From
			}
			return list[i].Kind < list[j].Kind
		})
		aliases[toGroup] = list
	}
	return transitions, aliases
}

// carrierAliasesFingerprint returns a deterministic 16-hex SHA-256 digest over
// the sorted (from, to, kind) alias triples, or "" when aliases is empty. It
// never includes timestamps or depends on map iteration order so cache keys
// and same-day resident freeze decisions stay stable across requests and
// unchanged when zero transitions exist.
func carrierAliasesFingerprint(aliases map[string][]settle.CorrectionAlias) string {
	if len(aliases) == 0 {
		return ""
	}
	targets := make([]string, 0, len(aliases))
	for to := range aliases {
		targets = append(targets, to)
	}
	sort.Strings(targets)
	h := sha256.New()
	wrote := false
	for _, to := range targets {
		list := aliases[to]
		if len(list) == 0 {
			continue
		}
		cp := make([]settle.CorrectionAlias, len(list))
		copy(cp, list)
		sort.Slice(cp, func(i, j int) bool {
			if cp[i].From != cp[j].From {
				return cp[i].From < cp[j].From
			}
			return cp[i].Kind < cp[j].Kind
		})
		for _, a := range cp {
			wrote = true
			_, _ = h.Write([]byte(a.From))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(to))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(a.Kind))
			_, _ = h.Write([]byte{'\n'})
		}
	}
	if !wrote {
		return ""
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

// countOtherMergedSources counts other predecessors (outside tgt's own merge
// chain) that also merged into succ, plus distinct backing entries on succ not
// present in tgt.origBackingIDs.
func countOtherMergedSources(tgt carrierTarget, succ string, st, ovSt *store.State, src offlineExitSources) int {
	otherPreds := 0
	switch tgt.kind {
	case carrierTargetLedger:
		if src.Ledger != nil {
			chain := ledgerMergeChainMembers(src.Ledger, tgt.id)
			for id, r := range src.Ledger.Rules {
				if r == nil || chain[id] || strings.TrimSpace(r.MergedInto) == "" {
					continue
				}
				target, live, broken := walkLedgerMergeChain(st, src.Ledger, id, r.MergedInto)
				if broken == "" && live && target == succ {
					otherPreds++
				}
			}
		}
	case carrierTargetOverview:
		if src.Overview != nil {
			startBase, _, valid := parseOverviewCarrierID(tgt.id)
			if valid {
				chain := overviewMergeChainMembers(src.Overview, startBase)
				for id, p := range src.Overview.Patterns {
					if p == nil || chain[id] || p.Lifecycle != overview.Retired {
						continue
					}
					next := extractOverviewMergeTarget(p.Reason)
					if next == "" {
						continue
					}
					target, live, broken := walkOverviewMergeChain(st, ovSt, src.Overview, id, next)
					if broken == "" && live && target == succ {
						otherPreds++
					}
				}
			}
		}
	case carrierTargetEntry:
		lookup := store.EntryLookup(st)
		if lookup != nil && st != nil {
			chain := entryMergeChainMembers(lookup, tgt.id)
			for id, e := range st.Entries {
				if e == nil || chain[id] || strings.TrimSpace(e.MergedInto) == "" {
					continue
				}
				target, live, broken := walkEntryMergeChain(lookup, id, e.MergedInto)
				if broken == "" && live && target == succ {
					otherPreds++
				}
			}
		}
	}

	extraBacking := 0
	succTgt := resolveCarrierTarget(succ, st, ovSt, src)
	if len(succTgt.origBackingIDs) > 0 {
		origSet := make(map[string]bool, len(tgt.origBackingIDs))
		for _, id := range tgt.origBackingIDs {
			if id = strings.TrimSpace(id); id != "" {
				origSet[id] = true
			}
		}
		for _, id := range succTgt.origBackingIDs {
			if id = strings.TrimSpace(id); id != "" && !origSet[id] {
				extraBacking++
			}
		}
	}
	return otherPreds + extraBacking
}

func ledgerMergeChainMembers(s *ledger.State, startID string) map[string]bool {
	seen := map[string]bool{startID: true}
	cur := startID
	for hop := 0; hop < maxCarrierMergeHops; hop++ {
		r := s.Rules[cur]
		if r == nil {
			break
		}
		next := strings.TrimSpace(r.MergedInto)
		if next == "" || seen[next] {
			break
		}
		seen[next] = true
		cur = next
	}
	return seen
}

func overviewMergeChainMembers(s *overview.State, startBaseID string) map[string]bool {
	seen := map[string]bool{startBaseID: true}
	cur := startBaseID
	for hop := 0; hop < maxCarrierMergeHops; hop++ {
		p := s.Patterns[cur]
		if p == nil || p.Lifecycle != overview.Retired {
			break
		}
		next := extractOverviewMergeTarget(p.Reason)
		if next == "" || seen[next] {
			break
		}
		seen[next] = true
		cur = next
	}
	return seen
}

func entryMergeChainMembers(lookup func(string) *entry.Entry, startID string) map[string]bool {
	seen := map[string]bool{startID: true}
	cur := startID
	for hop := 0; hop < maxCarrierMergeHops; hop++ {
		e := lookup(cur)
		if e == nil {
			break
		}
		next := strings.TrimSpace(e.MergedInto)
		if next == "" || seen[next] {
			break
		}
		seen[next] = true
		cur = next
	}
	return seen
}

func entryBackingIDs(e *entry.Entry) []string {
	if e == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	add(e.ID)
	for _, mid := range e.Members {
		add(mid)
	}
	return out
}

// resolveBackingIDsAlongMerges maps original carrier evidence IDs to the
// terminal entry IDs reached through Entry.MergedInto chains. Orphan overlap
// checks compare these terminals with active carrier backing sets; otherwise
// an old merged evidence ID can never intersect a rebuilt carrier.
func resolveBackingIDsAlongMerges(ids []string, st *store.State, lookupOpt ...func(string) *entry.Entry) []string {
	if len(ids) == 0 || st == nil {
		return ids
	}
	lookup := store.EntryLookup(st)
	if len(lookupOpt) > 0 && lookupOpt[0] != nil {
		lookup = lookupOpt[0]
	}
	if lookup == nil {
		return ids
	}
	seenOut := map[string]bool{}
	out := make([]string, 0, len(ids))
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seenOut[id] {
			return
		}
		seenOut[id] = true
		out = append(out, id)
	}
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" || isCarrierShapedID(id) {
			add(id)
			continue
		}
		cur := id
		visited := map[string]bool{cur: true}
		for hop := 0; hop < maxCarrierMergeHops; hop++ {
			e := lookup(cur)
			if e == nil {
				break
			}
			next := strings.TrimSpace(e.MergedInto)
			if next == "" || visited[next] {
				break
			}
			visited[next] = true
			cur = next
		}
		add(cur)
	}
	return out
}

func walkEntryMergeChain(lookup func(string) *entry.Entry, startID, firstNext string) (target string, live bool, broken string) {
	seen := map[string]bool{startID: true}
	cur := strings.TrimSpace(firstNext)
	for hop := 1; hop <= maxCarrierMergeHops; hop++ {
		if cur == "" {
			return "", false, ""
		}
		if seen[cur] {
			return "", false, "merge_cycle"
		}
		seen[cur] = true
		e := lookup(cur)
		if e == nil {
			return cur, false, ""
		}
		if next := strings.TrimSpace(e.MergedInto); next != "" {
			if hop == maxCarrierMergeHops {
				return "", false, "merge_hop_limit"
			}
			cur = next
			continue
		}
		return cur, e.Live(), ""
	}
	return "", false, "merge_hop_limit"
}

func walkLedgerMergeChain(st *store.State, s *ledger.State, startID, firstNext string, lookupOpt ...func(string) *entry.Entry) (target string, live bool, broken string) {
	lookup := store.EntryLookup(st)
	if len(lookupOpt) > 0 && lookupOpt[0] != nil {
		lookup = lookupOpt[0]
	}
	seen := map[string]bool{startID: true}
	cur := strings.TrimSpace(firstNext)
	for hop := 1; hop <= maxCarrierMergeHops; hop++ {
		if cur == "" {
			return "", false, ""
		}
		if seen[cur] {
			return "", false, "merge_cycle"
		}
		seen[cur] = true
		r := s.Rules[cur]
		if r == nil {
			return cur, false, ""
		}
		if next := strings.TrimSpace(r.MergedInto); next != "" {
			if hop == maxCarrierMergeHops {
				return "", false, "merge_hop_limit"
			}
			cur = next
			continue
		}
		baseIDs := r.BaseEvidenceIDs()
		active := r.Status.Live() && !s.IsLineageTombstoned(r.ID, baseIDs, r.Text) && len(liveEntriesByIDsLookup(lookup, baseIDs)) > 0
		return r.ID, active, ""
	}
	return "", false, "merge_hop_limit"
}

func walkOverviewMergeChain(st, ovSt *store.State, s *overview.State, startBaseID, firstNext string, lookupOpt ...func(string) *entry.Entry) (target string, live bool, broken string) {
	lookup := store.EntryLookup(st)
	if len(lookupOpt) > 0 && lookupOpt[0] != nil {
		lookup = lookupOpt[0]
	}
	seen := map[string]bool{startBaseID: true}
	cur := strings.TrimSpace(firstNext)
	for hop := 1; hop <= maxCarrierMergeHops; hop++ {
		if cur == "" {
			return "", false, ""
		}
		if seen[cur] {
			return "", false, "merge_cycle"
		}
		seen[cur] = true
		p := s.Patterns[cur]
		if p == nil {
			return cur, false, ""
		}
		if p.Lifecycle == overview.Retired {
			if next := extractOverviewMergeTarget(p.Reason); next != "" {
				if hop == maxCarrierMergeHops {
					return "", false, "merge_hop_limit"
				}
				cur = next
				continue
			}
			return cur, false, ""
		}
		if p.Used() {
			if exitID := overview.ExitID(ovSt, p); exitID != "" {
				active := len(liveEntriesByIDsLookup(lookup, overviewCarrierBackingIDs(p))) > 0
				return exitID, active, ""
			}
		}
		return cur, false, ""
	}
	return "", false, "merge_hop_limit"
}

// extractOverviewMergeTarget extracts the target pattern ID from overview
// merge reasons written by both overview/monthly.go ("merged into <id>") and
// overview/reconcile.go ("reconciled: merged into <id>").
func extractOverviewMergeTarget(reason string) string {
	r := strings.TrimSpace(reason)
	for _, prefix := range []string{"reconciled: merged into ", "merged into "} {
		if strings.HasPrefix(r, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(r, prefix))
		}
	}
	return ""
}

func overviewCarrierBackingIDs(p *overview.Pattern) []string {
	if p == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, list := range [][]string{p.EvidenceIDs, p.CoveredIDs} {
		for _, eid := range list {
			eid = strings.TrimSpace(eid)
			if eid == "" || seen[eid] {
				continue
			}
			seen[eid] = true
			out = append(out, eid)
		}
	}
	return out
}

func inactiveEntryReason(e *entry.Entry) string {
	if e == nil {
		return "missing"
	}
	switch {
	case e.Deleted:
		return "deleted"
	case e.Status == entry.Retired:
		return "retired"
	case len(e.Verdicts) > 0 && e.Verdicts[len(e.Verdicts)-1].Mark == "wrong":
		return "marked_wrong"
	case e.ValidTo != "":
		return "expired_valid_to"
	default:
		return "inactive"
	}
}

func isPortraitCarrierID(id string, pt *portrait.Portrait) bool {
	if strings.HasPrefix(id, "pt-") || strings.HasPrefix(id, "portrait:") {
		return true
	}
	if pt == nil {
		return false
	}
	for _, sec := range pt.Sections {
		for _, cl := range sec.Claims {
			if strings.TrimSpace(cl.ID) == id {
				return true
			}
		}
	}
	return false
}

// parseOverviewCarrierID parses bare overview IDs (ov:<hex>) and all five
// overview.ExitID shapes: ov:pattern:<hex>, ov:guardrail:<hex>,
// ov:profile:<hex>, ov:runbook:<hex>, and ov:cat:<category>:<hex>.
func parseOverviewCarrierID(id string) (baseID string, hasExitClass bool, valid bool) {
	if !strings.HasPrefix(id, "ov:") {
		return "", false, false
	}
	rest := strings.TrimPrefix(id, "ov:")
	if rest == "" {
		return "", false, false
	}
	parts := strings.Split(rest, ":")
	switch len(parts) {
	case 1:
		if parts[0] == "" {
			return "", false, false
		}
		return "ov:" + parts[0], false, true
	case 2:
		switch parts[0] {
		case "pattern", "guardrail", "profile", "runbook":
			if parts[1] == "" {
				return "", false, false
			}
			return "ov:" + parts[1], true, true
		default:
			return "", false, false
		}
	case 3:
		if parts[0] == "cat" && parts[1] != "" && parts[2] != "" {
			return "ov:" + parts[2], true, true
		}
		return "", false, false
	default:
		return "", false, false
	}
}

func isCarrierShapedID(id string) bool {
	id = strings.TrimSpace(id)
	return strings.HasPrefix(id, "lr-") || strings.HasPrefix(id, "lg-") || strings.HasPrefix(id, "lp-") ||
		strings.HasPrefix(id, "ov:") || strings.HasPrefix(id, "pt-") || strings.HasPrefix(id, "portrait:")
}

func liveEntriesByIDs(st *store.State, idLists ...[]string) []*entry.Entry {
	return liveEntriesByIDsLookup(store.EntryLookup(st), idLists...)
}

func liveEntriesByIDsLookup(lookup func(string) *entry.Entry, idLists ...[]string) []*entry.Entry {
	if lookup == nil {
		return nil
	}
	var out []*entry.Entry
	seen := map[string]bool{}
	for _, list := range idLists {
		for _, id := range list {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] || isCarrierShapedID(id) {
				continue
			}
			seen[id] = true
			if e := lookup(id); e != nil && e.Live() {
				out = append(out, e)
			}
		}
	}
	return out
}
