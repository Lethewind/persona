package main

// Single-source standing: the overview stops feeding the standing set directly.
// overview_standing (curate.OverviewStanding*) picks what the live memory source serves; this file holds the daily
// shadow diff that every completed daily run writes in shadow and single mode, and the weekly hand-over of new
// overview patterns to the ledger and the portrait in single mode. Both are deterministic: 0 model calls.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ovmigrate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	// shadowStandingDir holds one anonymous diff per day inside the data directory.
	shadowStandingDir = "shadow-standing"
	// shadowStandingKeep is how many daily diffs are kept.
	shadowStandingKeep = 21
	shadowStandingV    = "enkeep-v07-shadow-standing/1"
)

// overviewStandingMode is the resolved overview_standing mode.
func (a *app) overviewStandingMode() string {
	if a == nil || a.c == nil {
		return curate.OverviewStandingShadow
	}
	return a.cfg().OverviewStandingMode()
}

// ShadowStanding is one day's comparison of the 0.6 and the single-source standing sets: counts, invariants and
// opaque IDs only, never wording.
type ShadowStanding struct {
	Schema    string                 `json:"schema"`
	Day       string                 `json:"day"`
	Mode      string                 `json:"mode"`
	At        string                 `json:"at"`
	Room      int                    `json:"room"`
	Migration ovmigrate.Stats        `json:"migration"`
	Checks    ovmigrate.Checks       `json:"checks"`
	ChecksOK  bool                   `json:"checks_ok"`
	Diff      ovmigrate.StandingDiff `json:"diff"`
}

// ShadowInput is what one shadow compilation reads.
type ShadowInput struct {
	St         *store.State
	Overview   *overview.State
	Ledger     *ledger.State
	Portrait   *portrait.Portrait
	Policy     ledger.Policy
	Room       int
	Rulebook   []memsrc.RulebookRule
	Mode       string // curate.OverviewStanding*
	Day        string
	Thresholds ledger.ClassThresholds
}

// ShadowRun is a shadow compilation with everything the dry run reports on.
type ShadowRun struct {
	Report    ShadowStanding
	Migration *ovmigrate.Result
	Before    *ledger.State
	OldC      []memsrc.Candidate
	OldTraces []entry.ExitTraceItem
	NewC      []memsrc.Candidate
	NewTraces []entry.ExitTraceItem
}

// RunShadowStanding compiles the 0.6 standing set and the single-source one side by side. In single mode the ledger
// and portrait already hold the overview's products: the 0.6 side is compiled without them.
func RunShadowStanding(in ShadowInput) *ShadowRun {
	before, beforePt := in.Ledger, in.Portrait
	if in.Mode == curate.OverviewStandingSingle {
		before, beforePt = withoutSynth(in.Ledger, in.Portrait)
	}
	mig := ovmigrate.Migrate(ovmigrate.Input{St: in.St, Overview: in.Overview, Ledger: before, Portrait: beforePt},
		ovmigrate.Options{Today: in.Day, Thresholds: in.Thresholds, Policy: in.Policy, RebindLedger: true})
	oldIn := ovmigrate.CompileInput{St: in.St, Overview: in.Overview, Ledger: before, Portrait: beforePt, Policy: in.Policy,
		Room: in.Room, Rulebook: in.Rulebook}
	newIn := oldIn
	newIn.Ledger, newIn.Portrait, newIn.SingleSource = mig.Ledger, mig.Portrait, true
	oldC, oldT := ovmigrate.Compile(oldIn)
	newC, newT := ovmigrate.Compile(newIn)
	checks := ovmigrate.Evaluate(in.St, before, mig, in.Policy, "", oldC, oldT, newC, newT)
	diff := ovmigrate.Diff(oldC, newC, newT, mig)
	diff.Day, diff.Room = in.Day, memsrc.ClampResidentBytes(in.Room)
	return &ShadowRun{
		Report: ShadowStanding{Schema: shadowStandingV, Day: in.Day, Mode: in.Mode, At: time.Now().UTC().Format(time.RFC3339),
			Room: diff.Room, Migration: mig.Stats, Checks: checks, ChecksOK: checks.Zero(), Diff: diff},
		Migration: mig, Before: before, OldC: oldC, OldTraces: oldT, NewC: newC, NewTraces: newT,
	}
}

// withoutSynth returns copies of ls and pt without the overview's products (Origin/SourceKind overview_synth).
func withoutSynth(ls *ledger.State, pt *portrait.Portrait) (*ledger.State, *portrait.Portrait) {
	l := ls.Clone()
	for id, r := range l.Rules {
		if r != nil && r.Origin == ledger.OriginOverviewSynth {
			delete(l.Rules, id)
		}
	}
	if pt == nil {
		return l, nil
	}
	b, err := json.Marshal(pt)
	if err != nil {
		return l, pt
	}
	p := &portrait.Portrait{}
	if err := json.Unmarshal(b, p); err != nil {
		return l, pt
	}
	for i := range p.Sections {
		var keep []portrait.PortraitClaim
		for _, c := range p.Sections[i].Claims {
			if c.SourceKind != portrait.SourceOverviewSynth {
				keep = append(keep, c)
			}
		}
		p.Sections[i].Claims = keep
	}
	p.Normalize()
	return l, p
}

// writeShadowStanding writes the day's shadow diff (shadow and single mode) after a completed daily run.
func (a *app) writeShadowStanding(day string) {
	mode := a.overviewStandingMode()
	if mode == curate.OverviewStandingDirect || a.readOnly || a.c == nil || a.c.St == nil || a.c.St.Dir == "" || a.ov == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("enkeep-memory: shadow standing %s: %v", day, r)
		}
	}()
	st, err := a.snapshotState()
	if err != nil {
		return
	}
	room := memsrc.ResidentBytes
	if rb := a.cfg().ResidentBytes; rb > 0 {
		room = rb
	}
	run := RunShadowStanding(ShadowInput{St: st, Overview: a.ov.Snapshot(), Ledger: a.ledgerSnapshot(),
		Portrait: a.portraitLoadedSnapshot(), Policy: a.ledgerPolicy(), Room: room, Rulebook: a.cachedRulebookDedupRules(),
		Mode: mode, Day: day})
	dir := filepath.Join(a.c.St.Dir, shadowStandingDir)
	if err := writeShadowStandingFile(dir, run.Report); err != nil {
		log.Printf("enkeep-memory: shadow standing %s: %v", day, err)
		return
	}
	d := run.Report.Diff
	log.Printf("enkeep-memory: shadow standing %s (%s): old %d lines/%d B, new %d lines/%d B; kept %d moved %d removed %d added %d; ov direct new=%d; checks ok=%t",
		day, mode, d.OldLines, d.OldBytes, d.NewLines, d.NewBytes, d.Kept, d.Moved, d.Removed, d.Added, d.OvDirectNew, run.Report.ChecksOK)
}

// writeShadowStandingFile writes rep as <dir>/<day>.json (0600, through a temporary file and rename) and keeps the
// newest shadowStandingKeep files.
func writeShadowStandingFile(dir string, rep ShadowStanding) error {
	if len(rep.Day) != 10 {
		return fmt.Errorf("bad day %q", rep.Day)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic0600(filepath.Join(dir, rep.Day+".json"), append(b, '\n')); err != nil {
		return err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for len(names) > shadowStandingKeep {
		_ = os.Remove(filepath.Join(dir, names[0]))
		names = names[1:]
	}
	return nil
}

// syncOverviewSingleSource hands the overview's used patterns to the ledger and the portrait after a weekly or monthly
// pass in single mode, so new patterns keep reaching the standing set through the single source. Idempotent: rules,
// claims and versions already handed over are not written again.
func (a *app) syncOverviewSingleSource(st *store.State) {
	if a.overviewStandingMode() != curate.OverviewStandingSingle || a.readOnly || st == nil || a.ov == nil ||
		a.c == nil || a.c.St == nil || a.c.St.Dir == "" {
		return
	}
	h := a.ensureLedger()
	if h == nil {
		return
	}
	// Read policy outside h.Update to avoid nesting a.mu inside the ledger holder lock (#1650).
	pol := a.ledgerPolicy()
	dir := a.c.St.Dir
	var mig *ovmigrate.Result
	err := h.Update(func(s *ledger.State) (bool, error) {
		pt, _ := portrait.LoadExisting(dir)
		mig = ovmigrate.Migrate(ovmigrate.Input{St: st, Overview: a.ov.Snapshot(), Ledger: s, Portrait: pt},
			ovmigrate.Options{Today: latestActiveDay(st), Policy: pol, RebindLedger: true})
		if mig.Stats.RulesNew == 0 && len(mig.Rebinds) == 0 {
			return false, nil
		}
		*s = *mig.Ledger
		return true, nil
	})
	if err != nil || mig == nil {
		if err != nil {
			log.Printf("enkeep-memory: overview single-source sync: %v", err)
		}
		return
	}
	if mig.Stats.ClaimsNew > 0 {
		if err := a.saveAndSetPortrait(dir, mig.Portrait, true); err != nil {
			log.Printf("enkeep-memory: overview single-source sync: portrait: %v", err)
		}
	}
	if n, err := ledger.AppendVersions(dir, mig.Versions); err != nil {
		log.Printf("enkeep-memory: overview single-source sync: versions: %v", err)
	} else if n > 0 || mig.Stats.RulesNew > 0 || mig.Stats.ClaimsNew > 0 {
		log.Printf("enkeep-memory: overview single-source sync: %d rule(s), %d claim(s), %d version(s), %d review item(s)",
			mig.Stats.RulesNew, mig.Stats.ClaimsNew, n, mig.Stats.ReviewItems)
	}
	a.invalidateMemoryCaches()
}
