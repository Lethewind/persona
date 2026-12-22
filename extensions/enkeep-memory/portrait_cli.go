package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// portraitRefreshCmd runs, offline and with no model, the portrait steps the service takes when it starts or is
// hot-swapped: open the ledger and portrait.json, seed a missing portrait, then the deterministic light refresh every
// snapshot publish runs. It rewrites portrait.json in -state, so point it at a copy.
func portraitRefreshCmd(args []string) error {
	fs := flag.NewFlagSet("portrait-refresh", flag.ContinueOnError)
	stateDir := fs.String("state", "", "the state directory (state.json, ledger-state.json, portrait.json); use a copy")
	lang := fs.String("lang", "", "portrait language (default zh-Hans)")
	tz := fs.String("tz", "UTC", "the hub's time zone")
	times := fs.Int("times", 1, "how many start-ups to run back to back (2 = a second hot swap)")
	mode := addPromoteModeFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		return fmt.Errorf("-state is needed")
	}
	if _, err := os.Stat(filepath.Join(*stateDir, "state.json")); err != nil {
		return fmt.Errorf("no state.json in %s", *stateDir)
	}
	pm, err := resolvePromoteMode(*mode)
	if err != nil {
		return err
	}
	loc, err := time.LoadLocation(*tz)
	if err != nil {
		return err
	}
	type summary struct {
		Run                      int    `json:"run"`
		Mode                     string `json:"mode"`
		Confirmed                int    `json:"confirmed"`
		Guardrails               int    `json:"guardrails"`
		Proposed                 int    `json:"proposed"`
		Sensitive                int    `json:"sensitive"`
		ConfirmedNonSensNoQuotes int    `json:"confirmed_non_sensitive_without_quotes"`
		Bio                      bool   `json:"bio_overview"`
		BasisHash                string `json:"basis_hash"`
	}
	read := func(run int) (summary, error) {
		pt, err := portrait.LoadExisting(*stateDir)
		if err != nil || pt == nil {
			return summary{Run: run}, err
		}
		noQ := 0
		for _, sec := range pt.Sections {
			if sec.Group == portrait.GroupSensitive {
				continue
			}
			for _, cl := range sec.Claims {
				if cl.Status != "confirmed" || len(cl.Categories) > 0 {
					continue
				}
				if cl.SourceKind == portrait.SourceUserEdited || cl.SourceKind == portrait.SourceSeedConfirmed {
					continue
				}
				if len(cl.Quotes) == 0 {
					noQ++
				}
			}
		}
		return summary{Run: run, Mode: pt.Mode, Confirmed: pt.ConfirmedCount, Guardrails: pt.GuardrailCount,
			Proposed: pt.ProposedCount, Sensitive: pt.SensitiveCount, ConfirmedNonSensNoQuotes: noQ,
			Bio: pt.BioOverview != "", BasisHash: pt.BasisHash}, nil
	}
	var out []summary
	before, err := read(0)
	if err != nil {
		return err
	}
	out = append(out, before)
	for run := 1; run <= max(1, *times); run++ {
		st, err := store.Open(*stateDir)
		if err != nil {
			return err
		}
		cfg := curate.Defaults()
		cfg.Language = *lang
		cfg.StandingAutoPromote = pm
		a := &app{c: &curate.Curator{St: st, Cfg: cfg, Loc: loc, Live: &curate.Live{}}, hubLoc: loc}
		a.openLedger(*stateDir)
		a.openPortrait(*stateDir)
		st.Lock()
		a.seedPortraitAtStart(st.S, *stateDir)
		a.portraitRefreshLight(st.S)
		st.Unlock()
		after, err := read(run)
		if err != nil {
			return err
		}
		out = append(out, after)
	}
	b, _ := json.MarshalIndent(out, "", " ")
	fmt.Println(string(b))
	return nil
}
