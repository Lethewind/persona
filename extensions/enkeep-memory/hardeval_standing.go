package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
)

// hardevalStanding prints the standing set memory.entries answers for a copy of the state and the overview, and why
// each overview pattern is in it or not (its score against the set's lowest, or the template filter): a diagnosis,
// read only.
func hardevalStanding(args []string) error {
	fs := flag.NewFlagSet("hardeval standing", flag.ContinueOnError)
	statePath := fs.String("state", "", "a copy of state.json (read only)")
	ovPath := fs.String("overview", "", "a copy of overview-state.json (read only)")
	ledgerPath := fs.String("ledger", "", "optional v0.5 ledger-state.json (read only)")
	portraitPath := fs.String("portrait", "", "optional v0.5 portrait.json (read only)")
	includePeopleFlag := fs.Bool("include-people-portraits", false, "include Focus people dual-channel exports in memory.entries pool (defaults to true when -ledger or -portrait is set)")
	asOfFlag := fs.String("as-of", "", "explicit as-of evaluation day (YYYY-MM-DD; default: latest active day in state)")
	room := fs.Int("room", 4096, "the standing room in bytes (resident_bytes)")
	promoteModeFlag := addPromoteModeFlag(fs)
	withRefresh := fs.Bool("with-refresh", false, "run the light overview refresh on an in-memory copy without writing state or sidecars")
	traceOut := fs.String("trace-out", "", "write every candidate's text-free exit disposition as JSONL to this path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *statePath == "" {
		return errors.New("-state is required")
	}
	promoteMode, err := resolvePromoteMode(*promoteModeFlag)
	if err != nil {
		return err
	}
	promoteFlagSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "promote-mode" {
			promoteFlagSet = true
		}
	})
	// The legacy report stays byte-identical when none of the new diagnostic
	// options is present. Any explicit diagnostic option enables the full carrier
	// disposition table in addition to the legacy sections.
	diagnosticDetails := *traceOut != "" || *withRefresh || promoteFlagSet
	st, err := readState(*statePath)
	if err != nil {
		return err
	}
	asOfDay := heDay(*asOfFlag)
	if asOfDay == "" {
		asOfDay = asOfDayForCutoff(st, "")
	}
	var ov *overview.State
	if *ovPath != "" {
		b, err := os.ReadFile(*ovPath)
		if err != nil {
			return err
		}
		ov = &overview.State{}
		if err := json.Unmarshal(b, ov); err != nil {
			return err
		}
	}
	if *withRefresh {
		ov = refreshOverviewInMemory(st, ov, asOfDay)
	}
	ls, err := loadLedgerFile(*ledgerPath)
	if err != nil {
		return err
	}
	pt, err := loadPortraitFile(*portraitPath)
	if err != nil {
		return err
	}
	v05 := heV05Options{
		Ledger:                 ls,
		Portrait:               pt,
		IncludePeoplePortraits: parseIncludePeopleFlag(fs, *includePeopleFlag, *ledgerPath, *portraitPath),
		SourceState:            st,
		PromoteMode:            hardevalPromoteModeForReport(promoteMode, promoteFlagSet, *withRefresh, *traceOut),
	}
	var extras []memsrc.Extra
	var bundle heV05DayBundle
	if v05.enabled() {
		bundle = buildHeV05DayBundle(st, ov, heFilter{}, "", asOfDay, v05)
		extras = bundle.extras
	} else if ov != nil {
		extras = overview.ExitsWithState(overview.ExitStateFor(st, false), ov)
	}
	var standing []memsrc.Entry
	after := ""
	for {
		r, _, err := memsrc.PageWith(st, nil, extras, memsrc.Params{Contribution: "memory", Limit: memsrc.MaxLimit, After: after, ResidentBytes: *room, AsOfDay: asOfDay})
		if err != nil {
			return err
		}
		for _, e := range r.Entries {
			if e.Standing {
				standing = append(standing, e)
			}
		}
		if !r.HasMore || len(r.Entries) == 0 || !r.Entries[len(r.Entries)-1].Standing {
			break
		}
		after = r.After
	}
	byID := map[string]memsrc.Extra{}
	for _, x := range extras {
		if x.Entry.ID != "" {
			byID[x.Entry.ID] = x
		}
	}
	in := map[string]bool{}
	low := 1000
	bytes := 0
	bucketCount := map[string]int{}
	bucketBytes := map[string]int{}
	polCount := map[string]int{}
	dimCount := map[string]int{}
	clippedCount := 0
	fmt.Printf("standing set, room %d bytes:\n", *room)
	for _, e := range standing {
		in[e.ID] = true
		sc := -1
		bucket := "unknown"
		tag := ""
		if x, ok := byID[e.ID]; ok {
			sc = x.Score
			bucket = x.L1Kind
			if bucket == memsrc.BucketContract {
				tag = "pol=" + x.Polarity
				if x.Hard {
					tag += ",hard"
				}
				polCount[x.Polarity]++
			} else {
				tag = "dim=" + x.Dimension
				dimCount[x.Dimension]++
			}
		} else if strings.HasPrefix(e.Text, memsrc.GuardrailTag) {
			bucket = memsrc.BucketGuardrail
			tag = "guardrail"
		} else if strings.HasPrefix(e.Text, memsrc.ProfileTag) {
			bucket = memsrc.BucketProfile
			tag = "portrait"
		} else if strings.HasPrefix(e.ID, "lr-") || strings.HasPrefix(e.ID, "ledger:") {
			if e.Rank >= 990 {
				bucket = memsrc.BucketHot
				tag = "ledger_hot"
			} else {
				bucket = memsrc.BucketContract
				tag = "ledger"
				if strings.HasPrefix(e.Text, memsrc.HardTag) {
					tag += ",hard"
				}
			}
		} else if x := st.Entries[e.ID]; x != nil {
			sc = st.EntryScore(x)
			if e.Rank >= 990 {
				bucket = memsrc.BucketHot
				if x.Pinned {
					tag = "pinned"
				} else {
					tag = "fast_hot"
				}
			} else if entry.KindOf(x) == entry.KindRules {
				bucket = "cold_contract"
			} else {
				bucket = "cold_principle"
			}
		}
		if strings.Contains(e.Text, "…") {
			clippedCount++
		}
		if sc >= 0 {
			low = min(low, sc)
		}
		sz := len(e.Text) + 3
		bytes += sz
		bucketCount[bucket]++
		bucketBytes[bucket] += sz
		fmt.Printf("  %4d  score %3d  %-10s %-18s %3dB  %-22s %s\n", e.Rank, sc, bucket, tag, sz, e.ID, clipRunes(strings.ReplaceAll(e.Text, "\n", " "), 70))
	}
	fmt.Printf("  total: %d lines, %d/%d bytes (unused %d B), lowest score %d, clipped %d\n", len(standing), bytes, *room, *room-bytes, low, clippedCount)
	fmt.Printf("  buckets: hot=%d (%d B), guardrail=%d (%d B), profile=%d (%d B), principle=%d (%d B), contract=%d (%d B)\n",
		bucketCount[memsrc.BucketHot], bucketBytes[memsrc.BucketHot],
		bucketCount[memsrc.BucketGuardrail], bucketBytes[memsrc.BucketGuardrail],
		bucketCount[memsrc.BucketProfile], bucketBytes[memsrc.BucketProfile],
		bucketCount[memsrc.BucketPrinciple], bucketBytes[memsrc.BucketPrinciple],
		bucketCount[memsrc.BucketContract], bucketBytes[memsrc.BucketContract])
	fmt.Printf("  contract polarities: %v | principle dimensions: %v\n\npatterns:\n", polCount, dimCount)
	tpl := st.TemplateQuotes()
	// Sort a shallow copy so the carrier slice retained for trace compilation keeps
	// its original order and remains independently replaceable.
	extras = append([]memsrc.Extra(nil), extras...)
	sort.Slice(extras, func(i, j int) bool { return extras[i].Score > extras[j].Score })
	for _, x := range extras {
		if x.Entry.ID == "" {
			continue
		}
		why := "in"
		switch {
		case in[x.Entry.ID]:
		case x.Kind == "":
			why = "not standing by kind (a category or space pattern, or a facet with no side)"
		case entry.TemplateBackedWithEvidence(st.Entries, st.EntryEvidence, x.Evidence, tpl, st.QuoteOf):
			why = "template-backed"
		case x.Score < low:
			why = "score below the set's lowest"
		default:
			why = "alike to a chosen line, or no room"
		}
		fmt.Printf("  score %3d  %-10s %-40s %s | %s\n", x.Score, x.Kind, x.Entry.ID, why, clipRunes(strings.ReplaceAll(x.Entry.Text, "\n", " "), 50))
	}
	if diagnosticDetails {
		traceExtras := extras
		if ls != nil {
			// Use the original ledger state, not the as-of-sliced copy: slicing
			// intentionally drops demoted rules and does not retain lineage
			// tombstones, both of which the full disposition report must show.
			allItems := ls.ExportAllWithPolicy(st, asOfDay, v05.policy())
			traceExtras = extrasWithAllLedgerItems(extras, allItems)
		}
		traceRoom := memsrc.ClampResidentBytesForProfile(*room, memsrc.StandingProfileLegacy)
		cands, traces := memsrc.CompileResidentWithOptions(st, traceExtras, traceRoom, memsrc.CompileOptions{AsOfDay: asOfDay})
		lines := makeExitTraceIDLines(traces, cands)
		if *traceOut != "" {
			if err := writeExitTraceIDLines(*traceOut, lines); err != nil {
				return err
			}
		}
		fmt.Printf("\nexit traces (id-only, non-standing):\n")
		for _, tr := range traces {
			if tr.Disposition == entry.ExitDispStanding {
				continue
			}
			fmt.Printf("  %-24s %-18s %-24s reason=%-30s covered_by=%-24s slot=%s\n",
				tr.ID, tr.Kind, tr.Disposition, tr.ExcludeReason, tr.CoveredBy, tr.Slot)
		}
	}
	return nil
}

// hardevalPromoteModeForReport preserves the legacy zero-value policy when no new
// diagnostic option is present. The previous command always normalized that zero
// value to shadow and did not read the ambient promotion environment. As soon as a
// new option is used, the shared resolver's flag/environment default applies.
func hardevalPromoteModeForReport(resolved string, explicit, withRefresh bool, traceOut string) string {
	if !explicit && !withRefresh && traceOut == "" {
		return ""
	}
	return resolved
}

// extrasWithAllLedgerItems replaces the resident-only ledger projection on the
// v0.5 carrier with the full non-retired projection so traces can explain proposed,
// demoted, and otherwise non-standing rules. Other carrier views stay untouched.
func extrasWithAllLedgerItems(extras []memsrc.Extra, items []entry.ResidentLedgerItem) []memsrc.Extra {
	out := append([]memsrc.Extra(nil), extras...)
	carrier := -1
	for i := range out {
		if out[i].LedgerItems != nil {
			carrier = i
			break
		}
	}
	if carrier < 0 {
		for i := range out {
			if out[i].Portrait != nil || len(out[i].PersonPortraits) > 0 {
				carrier = i
				break
			}
		}
	}
	if carrier >= 0 {
		out[carrier].LedgerItems = items
		return out
	}
	if len(items) > 0 {
		out = append(out, memsrc.Extra{LedgerItems: items})
	}
	return out
}
