package main

import (
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// coldKeepIDs names the tight set of entries the exits' sidecars and Focus Roster person portraits rest on,
// which the cold tier must leave hot:
//   - Ledger: EvidenceIDs + ViolationIDs of live unmerged rules (CounterIDs, RejectedLineages, retired/merged rules omitted).
//   - Overview: EvidenceIDs + CounterIDs of non-retired patterns (+ CoveredIDs of used patterns); for retired patterns
//     only currently usable entries (preserving overview.Refresh's dead set without keeping retired evidence hot).
//   - Portrait: non-rejected existing claim EvidenceIDs + exact surviving/merged entries from portrait.KeepEntryIDs
//     across configured languages and ledger promote modes (replacing the unbounded EntryMayClaim full-state scan).
//   - Focus Roster people: live card-visible entries (folded lines, pending non-standalone actions, advice, summary,
//     commitments, and live conflict targets) so ExportPersonPortraits executes with zero cold I/O while long-tail
//     people entries move to cold and resolve on demand via the v2 person_index.
func coldKeepIDs(st *store.State, ls *ledger.State, ov *overview.State, pt *portrait.Portrait, langs []string) map[string]bool {
	keep := map[string]bool{}
	add := func(ids []string) {
		for _, id := range ids {
			if b := ledger.BaseEntryID(id); b != "" {
				keep[b] = true
			}
		}
	}
	if ls != nil {
		for _, r := range ls.Rules {
			if r == nil || r.MergedInto != "" || r.Status == ledger.StatusRetired {
				continue
			}
			add(r.EvidenceIDs)
			add(r.ViolationIDs)
		}
	}
	var retiredCheckIDs map[string]bool
	if ov != nil {
		for _, p := range ov.Patterns {
			if p == nil {
				continue
			}
			if p.Lifecycle == overview.Retired {
				if st != nil {
					checkRetired := func(ids []string) {
						for _, id := range ids {
							if e := st.Entries[id]; e != nil {
								if memsrc.Pool(st, e) && !e.Inferred {
									keep[id] = true
								}
							} else if id != "" && st.HasColdStore() {
								if retiredCheckIDs == nil {
									retiredCheckIDs = map[string]bool{}
								}
								retiredCheckIDs[id] = true
							}
						}
					}
					checkRetired(p.EvidenceIDs)
					checkRetired(p.CounterIDs)
				}
				continue
			}
			add(p.EvidenceIDs)
			add(p.CounterIDs)
			if p.Used() {
				add(p.CoveredIDs)
			}
		}
	}
	if pt != nil {
		for _, cl := range pt.AllClaims() {
			if cl.Status == entry.PortraitStatusRejected {
				continue
			}
			add(cl.EvidenceIDs)
		}
	}
	if st != nil {
		day := latestActiveDay(st)
		groups := focusPeopleGroups(st, day)
		var extraPortraitCold []*entry.Entry
		var coldConflictCheck map[string]bool

		addFocusPeopleHot(st, groups, keep, &coldConflictCheck)

		if st.HasColdStore() {
			_ = st.StreamColdEntries(true, func(e *entry.Entry) error {
				if retiredCheckIDs != nil && retiredCheckIDs[e.ID] {
					if memsrc.Pool(st, e) && !e.Inferred {
						keep[e.ID] = true
					}
				}
				if portrait.EntryProducesClaim(st, e, langs) {
					extraPortraitCold = append(extraPortraitCold, e)
				}
				if len(groups) > 0 && matchFocusPeopleEntry(e, groups) {
					keep[e.ID] = true
					for _, f := range e.Flags {
						if cid, ok := strings.CutPrefix(f, people.FlagConflict); ok && cid != "" {
							if x := st.Entries[cid]; x != nil {
								if x.Live() {
									keep[cid] = true
								}
							} else {
								if coldConflictCheck == nil {
									coldConflictCheck = map[string]bool{}
								}
								coldConflictCheck[cid] = true
							}
						}
					}
				}
				return nil
			})
			if len(coldConflictCheck) > 0 {
				if resolved, err := st.LookupColdBatch(coldConflictCheck, false); err == nil {
					for cid, x := range resolved {
						if x != nil && x.Live() {
							keep[cid] = true
						}
					}
				}
			}
		}

		var rej []entry.LineageTombstone
		if ls != nil {
			rej = ls.RejectedLineages
		}
		var ledgerSets [][]entry.ResidentLedgerItem
		if ls != nil {
			ledgerSets = [][]entry.ResidentLedgerItem{
				ls.ExportResidentWithPolicy(st, day, ledgerPolicyFor(ledger.StandingAutoPromoteShadow)),
				ls.ExportResidentWithPolicy(st, day, ledgerPolicyFor(ledger.StandingAutoPromoteActive)),
			}
		} else {
			ledgerSets = [][]entry.ResidentLedgerItem{nil}
		}
		for _, lang := range langs {
			for _, litems := range ledgerSets {
				for id := range portrait.KeepEntryIDs(st, portrait.BuildOptions{
					Lang:             lang,
					LedgerItems:      litems,
					Existing:         pt,
					RejectedLineages: rej,
					ExtraEntries:     extraPortraitCold,
				}) {
					keep[id] = true
				}
			}
		}
	}
	return keep
}

type focusPersonGroup struct {
	persons     []string
	aliasTokens map[string]bool
	name        string
}

func focusPeopleGroups(st *store.State, day string) []focusPersonGroup {
	if st == nil || len(st.Contacts) == 0 {
		return nil
	}
	roster := people.FocusRoster(st.Contacts, people.DefaultFocusLimit, day)
	if len(roster) == 0 {
		return nil
	}
	in := people.Input{
		Entries:         st.Entries,
		Contacts:        st.Contacts,
		Merges:          st.PersonMerges,
		GraphMerges:     graph.PersonMergesFromGraph(st),
		Switches:        st.Switches,
		Rhythm:          st.Rhythm,
		QuoteOf:         st.QuoteOf,
		EvidenceOf:      st.EntryEvidence,
		MemberSummaryOf: st.MemberSummaryOf,
		QuoteHint:       st.QuoteHintLookup(),
		Today:           day,
	}
	idx := people.NewCardIndex(in)
	var groups []focusPersonGroup
	seenKey := map[string]bool{}
	for _, ct := range roster {
		if ct == nil {
			continue
		}
		key := idx.Key(ct.Person)
		if seenKey[key] {
			continue
		}
		seenKey[key] = true
		persons, _, aliasTokens, _ := idx.ExpandGroup(ct.Person)
		groups = append(groups, focusPersonGroup{
			persons:     persons,
			aliasTokens: aliasTokens,
			name:        idx.DisplayName(ct.Person),
		})
	}
	return groups
}

func matchFocusPeopleEntry(e *entry.Entry, groups []focusPersonGroup) bool {
	if e == nil || !e.Live() {
		return false
	}
	if e.Facet != entry.People && e.Commitment == nil {
		return false
	}
	for _, g := range groups {
		if !people.OfWithAliases(e, g.persons, g.aliasTokens) {
			continue
		}
		if e.Commitment == nil && !e.Pinned && e.User == nil {
			if entry.IsEphemeral(e) || entry.IsGenericPeopleNoise(e, g.name) {
				continue
			}
		}
		folded := e.Grain != entry.Action || e.Commitment != nil || e.Part == people.PartAdvice || e.Part == people.PartPortraitSummary
		if !folded && (e.Parent != "" || slices.Contains(e.Flags, people.Standalone)) {
			continue
		}
		return true
	}
	return false
}

// addFocusPeopleHot retains live card-visible hot entries of the Focus Roster and records any cold
// conflict targets to check during the streaming cold pass.
func addFocusPeopleHot(st *store.State, groups []focusPersonGroup, keep map[string]bool, coldConflictCheck *map[string]bool) {
	if st == nil || len(groups) == 0 {
		return
	}
	for id, e := range st.Entries {
		if !matchFocusPeopleEntry(e, groups) {
			continue
		}
		keep[id] = true
		for _, f := range e.Flags {
			if cid, ok := strings.CutPrefix(f, people.FlagConflict); ok && cid != "" {
				if x := st.Entries[cid]; x != nil {
					if x.Live() {
						keep[cid] = true
					}
				} else if st.HasColdStore() {
					if *coldConflictCheck == nil {
						*coldConflictCheck = map[string]bool{}
					}
					(*coldConflictCheck)[cid] = true
				}
			}
		}
	}
}

// installColdKeep hooks coldKeepIDs into the store's re-tiering, reading the sidecars as they are at that moment.
func (a *app) installColdKeep() {
	if a == nil || a.c == nil || a.c.St == nil {
		return
	}
	a.c.St.SetColdKeep(func(st *store.State) map[string]bool {
		var ov *overview.State
		if a.ov != nil {
			ov = a.ov.Snapshot()
		}
		pt := a.portraitLoadedSnapshot()
		if pt == nil && a.c.St.Dir != "" {
			if loaded, err := portrait.LoadExisting(a.c.St.Dir); err == nil {
				pt = loaded
			}
		}
		return coldKeepIDs(st, a.ledgerSnapshot(), ov, pt, coldKeepLangs(a.prefLang()))
	})
}

// coldKeepLangs is the portrait languages a claim is checked in: the user's and both built-in ones, so a language
// switch never finds a claim's entry cold.
func coldKeepLangs(pref string) []string {
	out := []string{pref}
	for _, l := range []string{"zh", "en"} {
		if l != pref {
			out = append(out, l)
		}
	}
	return out
}
