package main

import (
	"flag"
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

// addPromoteModeFlag registers -promote-mode on an offline evaluator or export command. The offline tools must
// project the ledger under the same standing_auto_promote policy the running service uses, otherwise a hard-coded
// shadow policy hides automatic standing promotions and Band 0 hot-slot rules that are live in active mode.
func addPromoteModeFlag(fs *flag.FlagSet) *string {
	return fs.String("promote-mode", "", "standing auto-promotion policy for ledger exports: shadow | active (default: $"+curate.StandingAutoPromoteEnv+", else shadow)")
}

// resolvePromoteMode validates an explicit -promote-mode value and falls back to the environment, then shadow.
func resolvePromoteMode(v string) (string, error) {
	switch s := strings.ToLower(strings.TrimSpace(v)); s {
	case "":
		return defaultPromoteMode(), nil
	case ledger.StandingAutoPromoteShadow, ledger.StandingAutoPromoteActive:
		return s, nil
	default:
		return "", fmt.Errorf("-promote-mode must be shadow or active, got %q", v)
	}
}

// ledgerPolicyFor returns the default v0.6 ledger policy with the given standing auto-promotion mode
// (empty means shadow), matching the service's Config.LedgerPolicy for the same mode.
func ledgerPolicyFor(mode string) ledger.Policy {
	pol := ledger.DefaultPolicy()
	pol.StandingAutoPromoteMode = mode
	return pol.Normalized()
}

// isoWeeksBefore keeps the ISO weeks ("YYYY-Www") that end before cutoff's own week, so undated week sets carried
// on rules and entries cannot leak sightings from cutoff or later into a time-sliced evaluation. Weeks of the
// cutoff's own week are re-derived from dated, already sliced evidence.
func isoWeeksBefore(weeks []string, cutoff string) []string {
	if cutoff == "" || len(weeks) == 0 {
		return weeks
	}
	cw := entry.ISOWeekOfDay(heDay(cutoff))
	if cw == "" {
		return weeks
	}
	var out []string
	for _, w := range weeks {
		if w = strings.TrimSpace(w); w != "" && w < cw {
			out = append(out, w)
		}
	}
	return out
}

// daysBefore keeps the days strictly before cutoff.
func daysBefore(days []string, cutoff string) []string {
	if cutoff == "" || len(days) == 0 {
		return days
	}
	var out []string
	for _, d := range days {
		if dd := heDay(d); dd != "" && dd < cutoff {
			out = append(out, dd)
		}
	}
	return out
}
