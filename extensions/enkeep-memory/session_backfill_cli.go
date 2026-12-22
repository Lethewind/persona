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

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// SessionBackfillCLIOptions configures RunSessionBackfillCLI.
type SessionBackfillCLIOptions struct {
	StateDir                    string
	ObservationsPath            string
	DryRun                      bool
	RecomputeProvenance         bool
	RevokeUnverifiedDirectHuman bool
	JSON                        bool
	Out                         io.Writer
}

// SessionBackfillCLIReport is the strictly content-free report printed by
// `enkeep-memory session-backfill` (zero quotes, titles, paths, or bodies).
type SessionBackfillCLIReport struct {
	Backfill   store.SessionBackfillReport   `json:"backfill"`
	StoreCache *store.ProvenanceCacheReport  `json:"store_cache,omitempty"`
	Ledger     *ledger.ProvenanceCacheReport `json:"ledger_cache,omitempty"`
}

func sessionBackfillCmd(args []string) error {
	fs := flag.NewFlagSet("session-backfill", flag.ContinueOnError)
	stateDir := fs.String("state", "", "state directory holding state.json (and optional ledger-state.json)")
	obsPath := fs.String("observations", "", "optional JSON file mapping '<machine>/<session>' -> SessionBackfillObservation")
	dryRun := fs.Bool("dry-run", false, "preview changes without writing state.json or ledger-state.json")
	dryAlias := fs.Bool("dry", false, "alias for -dry-run")
	recompute := fs.Bool("recompute-provenance", true, "recompute store and ledger provenance caches when backfill or cache version requires it")
	revokeUnverified := fs.Bool("revoke-unverified-direct-human", false, "clear legacy unverified direct_human class on enkeep.ses_* sessions")
	asJSON := fs.Bool("json", false, "emit content-free JSON report")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		return errors.New("-state is required")
	}
	_, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir:                    *stateDir,
		ObservationsPath:            *obsPath,
		DryRun:                      *dryRun || *dryAlias,
		RecomputeProvenance:         *recompute,
		RevokeUnverifiedDirectHuman: *revokeUnverified,
		JSON:                        *asJSON,
		Out:                         os.Stdout,
	})
	return err
}

// RunSessionBackfillCLI executes the offline SeenSessions backfill and
// optional provenance-cache recompute against StateDir. It never mutates
// entry.Evidence and never writes any quote, title, or message body to Out.
// In DryRun mode it loads state.json strictly read-only via store.Load with
// zero directory creation or disk writes.
func RunSessionBackfillCLI(opts SessionBackfillCLIOptions) (SessionBackfillCLIReport, error) {
	var cliRep SessionBackfillCLIReport
	if opts.StateDir == "" {
		return cliRep, errors.New("state directory is required")
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}

	var observations map[string]store.SessionBackfillObservation
	if opts.ObservationsPath != "" {
		raw, err := os.ReadFile(opts.ObservationsPath)
		if err != nil {
			return cliRep, fmt.Errorf("read observations: %w", err)
		}
		if err := json.Unmarshal(raw, &observations); err != nil {
			return cliRep, fmt.Errorf("parse observations: %w", err)
		}
	}

	var (
		stStore *store.Store
		st      *store.State
		err     error
	)
	if opts.DryRun {
		st, err = store.Load(filepath.Join(opts.StateDir, "state.json"))
		if err != nil {
			return cliRep, fmt.Errorf("load state: %w", err)
		}
	} else {
		stStore, err = store.Open(opts.StateDir)
		if err != nil {
			return cliRep, fmt.Errorf("open state: %w", err)
		}
		defer stStore.Close()
		st = stStore.S
	}

	bfRep := store.BackfillSeenSessions(st, store.SessionBackfillOptions{
		DryRun:                      opts.DryRun,
		Observations:                observations,
		RevokeUnverifiedDirectHuman: opts.RevokeUnverifiedDirectHuman,
	})
	cliRep.Backfill = bfRep

	stateDirty := !opts.DryRun && (bfRep.Updated > 0 || bfRep.VersionFrom != bfRep.VersionTo)

	if opts.RecomputeProvenance {
		if opts.DryRun {
			// Preview store/ledger provenance cache status without mutating state.
			sc := store.ProvenanceCacheReport{
				Skipped:            bfRep.Updated == 0 && st.ProvenanceCacheVersion >= store.CurrentProvenanceCacheVersion,
				VersionFrom:        st.ProvenanceCacheVersion,
				VersionTo:          store.CurrentProvenanceCacheVersion,
				EntriesScanned:     len(st.Entries),
				OwnerQuotesDefault: bfRep.OwnerQuotesDefault,
				OwnerQuotesStrict:  bfRep.OwnerQuotesStrict,
			}
			cliRep.StoreCache = &sc
		} else {
			var sc store.ProvenanceCacheReport
			if bfRep.Updated > 0 {
				sc = store.RecomputeProvenanceCache(st)
			} else {
				sc = store.EnsureProvenanceCache(st)
			}
			cliRep.StoreCache = &sc
			if !sc.Skipped {
				stateDirty = true
			}
		}

		ledgerPath := filepath.Join(opts.StateDir, ledger.File)
		if _, statErr := os.Stat(ledgerPath); statErr == nil {
			ls, lerr := ledger.LoadState(opts.StateDir)
			if lerr != nil {
				return cliRep, fmt.Errorf("load ledger state: %w", lerr)
			}
			if opts.DryRun {
				lr := ledger.ProvenanceCacheReport{
					Skipped:      bfRep.Updated == 0 && ls.ProvenanceCacheVersion >= ledger.CurrentProvenanceCacheVersion,
					VersionFrom:  ls.ProvenanceCacheVersion,
					VersionTo:    ledger.CurrentProvenanceCacheVersion,
					RulesScanned: len(ls.Rules),
				}
				cliRep.Ledger = &lr
			} else {
				var lr ledger.ProvenanceCacheReport
				if bfRep.Updated > 0 {
					lr = ledger.RecomputeProvenanceCache(ls, st)
				} else {
					lr = ledger.EnsureProvenanceCache(ls, st)
				}
				cliRep.Ledger = &lr
				if !lr.Skipped {
					if err := ledger.SaveState(opts.StateDir, ls); err != nil {
						return cliRep, fmt.Errorf("save ledger state: %w", err)
					}
				}
			}
		}
	}

	if stateDirty {
		if err := stStore.Save(); err != nil {
			return cliRep, fmt.Errorf("save state: %w", err)
		}
	}

	if opts.JSON {
		enc := json.NewEncoder(opts.Out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(cliRep); err != nil {
			return cliRep, err
		}
		return cliRep, nil
	}

	writeSessionBackfillSummary(opts.Out, cliRep)
	return cliRep, nil
}

func writeSessionBackfillSummary(w io.Writer, rep SessionBackfillCLIReport) {
	mode := "apply"
	if rep.Backfill.DryRun {
		mode = "dry-run"
	}
	fmt.Fprintf(w, "session-backfill (%s): scanned=%d updated=%d corrected_from_valid=%d version=%d->%d\n",
		mode, rep.Backfill.Scanned, rep.Backfill.Updated, rep.Backfill.CorrectedFromValid,
		rep.Backfill.VersionFrom, rep.Backfill.VersionTo)
	if len(rep.Backfill.ByTransition) > 0 {
		keys := make([]string, 0, len(rep.Backfill.ByTransition))
		for k := range rep.Backfill.ByTransition {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(w, "  transition %s: %d\n", k, rep.Backfill.ByTransition[k])
		}
	}
	fmt.Fprintf(w, "  owner_quotes_default: direct=%d legacy_unknown=%d automated=%d not_owner=%d\n",
		rep.Backfill.OwnerQuotesDefault.Direct, rep.Backfill.OwnerQuotesDefault.LegacyUnknown,
		rep.Backfill.OwnerQuotesDefault.Automated, rep.Backfill.OwnerQuotesDefault.NotOwner)
	fmt.Fprintf(w, "  owner_quotes_strict: direct=%d legacy_unknown=%d automated=%d not_owner=%d\n",
		rep.Backfill.OwnerQuotesStrict.Direct, rep.Backfill.OwnerQuotesStrict.LegacyUnknown,
		rep.Backfill.OwnerQuotesStrict.Automated, rep.Backfill.OwnerQuotesStrict.NotOwner)
	if rep.StoreCache != nil {
		fmt.Fprintf(w, "  store_cache: skipped=%t version=%d->%d entries_updated=%d weeks_removed=%d scenes_removed=%d summaries_rebuilt=%d summaries_scrubbed=%d\n",
			rep.StoreCache.Skipped, rep.StoreCache.VersionFrom, rep.StoreCache.VersionTo,
			rep.StoreCache.EntriesUpdated, rep.StoreCache.WeeksRemoved, rep.StoreCache.ScenesRemoved,
			rep.StoreCache.SummariesRebuilt, rep.StoreCache.SummariesScrubbed)
	}
	if rep.Ledger != nil {
		fmt.Fprintf(w, "  ledger_cache: skipped=%t version=%d->%d rules_updated=%d weeks_removed=%d scenes_removed=%d promotion_bases_updated=%d\n",
			rep.Ledger.Skipped, rep.Ledger.VersionFrom, rep.Ledger.VersionTo,
			rep.Ledger.RulesUpdated, rep.Ledger.HydratedWeeksRemoved, rep.Ledger.HydratedScenesRemoved,
			rep.Ledger.PromotionBasesUpdated)
	}
}
