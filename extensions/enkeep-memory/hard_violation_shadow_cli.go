package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// HardViolationShadowCLIOptions configures RunHardViolationShadowCLI.
type HardViolationShadowCLIOptions struct {
	StateDir string
	AsOfDay  string
	Promote  string // "shadow" (default) | "active"
	JSON     bool
	Out      io.Writer
}

// HardViolationShadowCLIReport is the strictly read-only, content-free report
// emitted by `enkeep-memory hard-violation-shadow`. It contains only IDs,
// reason codes, dates, booleans, and counts — never quotes, text, or titles.
type HardViolationShadowCLIReport struct {
	ledger.ViolationShadowReport
	SelectedOld              []string `json:"selected_old"`
	SelectedNew              []string `json:"selected_new"`
	SelectedDroppedIDs       []string `json:"selected_dropped_ids,omitempty"`
	SelectedAddedIDs         []string `json:"selected_added_ids,omitempty"`
	SelectedProtectedHardOld int      `json:"selected_protected_hard_old"`
	SelectedProtectedHardNew int      `json:"selected_protected_hard_new"`
}

func hardViolationShadowCmd(args []string) error {
	fs := flag.NewFlagSet("hard-violation-shadow", flag.ContinueOnError)
	stateDir := fs.String("state", "", "state directory holding state.json and ledger-state.json")
	asOf := fs.String("as-of", "", "as-of date YYYY-MM-DD (default: latest active/ledger day)")
	promote := fs.String("promote", "shadow", "ledger promotion policy for resident selection diff: shadow or active")
	asJSON := fs.Bool("json", true, "emit content-free JSON report")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*stateDir) == "" {
		return errors.New("-state is required")
	}
	_, err := RunHardViolationShadowCLI(HardViolationShadowCLIOptions{
		StateDir: *stateDir,
		AsOfDay:  *asOf,
		Promote:  *promote,
		JSON:     *asJSON,
		Out:      os.Stdout,
	})
	return err
}

// RunHardViolationShadowCLI loads state.json strictly read-only via store.Load
// (never store.Open, zero directory creation, zero disk writes), recomputes
// hot-tier ledger violations under correction-only semantics in memory, compares
// core15 hard-floor qualification and actual selected seat IDs, and writes a
// strictly content-free report to Out.
func RunHardViolationShadowCLI(opts HardViolationShadowCLIOptions) (HardViolationShadowCLIReport, error) {
	var out HardViolationShadowCLIReport
	if strings.TrimSpace(opts.StateDir) == "" {
		return out, errors.New("state directory is required")
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}

	// Strictly read-only load via store.Load (never store.Open): zero mkdir, zero writes.
	st, err := store.Load(filepath.Join(opts.StateDir, "state.json"))
	if err != nil {
		return out, fmt.Errorf("load state: %w", err)
	}
	ls, err := ledger.LoadState(opts.StateDir)
	if err != nil {
		return out, fmt.Errorf("load ledger state: %w", err)
	}
	ovHolder, err := overview.Open(opts.StateDir)
	if err != nil {
		return out, fmt.Errorf("load overview state: %w", err)
	}
	pt, err := portrait.LoadExisting(opts.StateDir)
	if err != nil {
		return out, fmt.Errorf("load portrait state: %w", err)
	}

	shadowRep, shadowLS := ledger.ComputeViolationShadow(ls, st, opts.AsOfDay)
	out.ViolationShadowReport = shadowRep

	pol := ledger.DefaultPolicy()
	if strings.EqualFold(strings.TrimSpace(opts.Promote), ledger.StandingAutoPromoteActive) {
		pol.StandingAutoPromoteMode = ledger.StandingAutoPromoteActive
	}
	today := shadowRep.AsOfDay
	persons := offlinePersonPortraitsWithClaims(st, nil, today, "en", sharedClaimsInput{}, nil)
	compileOpts := newResidentCompileOptions(today, memsrc.StandingProfileCore15, sharedClaimsInput{})

	srcOld := offlineExitSources{Overview: ovHolder.Snapshot(), Ledger: ls, Portrait: pt}
	srcNew := offlineExitSources{Overview: ovHolder.Snapshot(), Ledger: shadowLS, Portrait: pt}

	extrasOld := offlineExitExtras(st, srcOld, persons, today, pol)
	candsOld, _ := memsrc.CompileResidentWithOptions(st, extrasOld, memsrc.Core15TotalBudgetBytes, compileOpts)

	extrasNew := offlineExitExtras(st, srcNew, persons, today, pol)
	candsNew, _ := memsrc.CompileResidentWithOptions(st, extrasNew, memsrc.Core15TotalBudgetBytes, compileOpts)

	out.SelectedOld, out.SelectedProtectedHardOld = extractSelectedIDsAndProtectedHard(candsOld)
	out.SelectedNew, out.SelectedProtectedHardNew = extractSelectedIDsAndProtectedHard(candsNew)
	out.SelectedDroppedIDs, out.SelectedAddedIDs = diffSelectedIDs(out.SelectedOld, out.SelectedNew)

	if opts.JSON {
		enc := json.NewEncoder(opts.Out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return out, err
		}
		return out, nil
	}

	writeHardViolationShadowSummary(opts.Out, out)
	return out, nil
}

func extractSelectedIDsAndProtectedHard(cands []memsrc.Candidate) ([]string, int) {
	ids := make([]string, 0, len(cands))
	protectedHard := 0
	for _, c := range cands {
		if strings.TrimSpace(c.ID) != "" {
			ids = append(ids, c.ID)
		}
		if memsrc.IsCore15ProtectedHard(c) {
			protectedHard++
		}
	}
	return ids, protectedHard
}

func diffSelectedIDs(oldIDs, newIDs []string) (dropped, added []string) {
	oldSet := make(map[string]bool, len(oldIDs))
	for _, id := range oldIDs {
		oldSet[id] = true
	}
	newSet := make(map[string]bool, len(newIDs))
	for _, id := range newIDs {
		newSet[id] = true
	}
	for id := range oldSet {
		if !newSet[id] {
			dropped = append(dropped, id)
		}
	}
	for id := range newSet {
		if !oldSet[id] {
			added = append(added, id)
		}
	}
	sort.Strings(dropped)
	sort.Strings(added)
	return dropped, added
}

func writeHardViolationShadowSummary(w io.Writer, rep HardViolationShadowCLIReport) {
	fmt.Fprintf(w, "hard-violation-shadow (as_of=%s): scanned=%d with_violations=%d affected_rules=%d affected_events=%d high_start_sustained=%d\n",
		rep.AsOfDay, rep.RulesScanned, rep.RulesWithViolations, rep.AffectedRulesCount, rep.AffectedEventsCount, rep.HighStartSustainedByOldCount)
	fmt.Fprintf(w, "  core15_hard_floor_qualifies: old=%d new=%d (violation_only: old=%d new=%d)\n",
		rep.QualifiesByOldCount, rep.WouldQualifyAfterCorrectionOnly,
		rep.QualifiesByOldViolationOnly, rep.WouldQualifyAfterCorrectionOnlyViolationOnly)
	fmt.Fprintf(w, "  core15_selected_seats: old=%d new=%d dropped=%d added=%d protected_hard_old=%d protected_hard_new=%d\n",
		len(rep.SelectedOld), len(rep.SelectedNew), len(rep.SelectedDroppedIDs), len(rep.SelectedAddedIDs),
		rep.SelectedProtectedHardOld, rep.SelectedProtectedHardNew)
	fmt.Fprintf(w, "  promote_hard_now: old=%d new=%d historical_repeat=%s (%s)\n",
		rep.WouldEmitPromoteHardOld, rep.WouldEmitPromoteHardNow,
		rep.HistoricalRepeatProposalCount, rep.HistoricalRepeatProposalSource)
	fmt.Fprintf(w, "  unknown_events_upper_bound: count=%d rules=%d note=%s\n",
		rep.UnknownEventCount, rep.RulesWithUnknownEvents, rep.ColdTierUpperBoundNote)
}
