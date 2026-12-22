package main

// v0.7 overview single-source migration:
//
//	enkeep-memory migrate-v07 -state <dir> [-dry | -apply] [-today YYYY-MM-DD] [-report <file>]
//	                          [-resident-bytes 4096,16384] [-rulebook <file>] [-promote shadow|active]
//	                          [-class-jaccard F] [-class-overlap F]
//
//   - -dry (default) never writes inside -state: it copies the state to a temporary directory, hands every used
//     overview pattern to copies of the ledger and the portrait (internal/ovmigrate), compiles the 0.6 and the
//     single-source standing sets side by side for each budget, and reports the migration checks (overview lines
//     standing directly, standing-qualification bypass, strictly qualified rules covered away, rules resting on
//     abstract entries, day/week accounting, back-dated versions, grant_or_relax auto standing), the line-by-line
//     anonymous diff, the high-violation patterns' carry-over, the class threshold calibration on the ledger's own
//     abstract-bound rules, and the SHA-256 of every file under -state before and after (it must not change).
//   - -apply migrates -state in place (stop or pause the extension first): it writes ledger-state.json and
//     portrait.json only when they change and appends the new versions to entity-versions.jsonl. A second run writes
//     nothing. Switch overview_standing to "single" afterwards.
//
// Reports carry counts and opaque IDs only, never rule, claim or quote wording. 0 model calls.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ovmigrate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const migrateV07ReportV = "enkeep-v07-overview-migration/1"

// MigrateV07Options configures one migrate-v07 run.
type MigrateV07Options struct {
	StateDir      string
	Mode          string // dry | apply
	Today         string
	ReportPath    string
	RulebookPath  string
	ResidentBytes []int
	PromoteMode   string
	Thresholds    ledger.ClassThresholds
	Logf          func(format string, args ...any)
}

// MigrateV07Room is the comparison at one standing budget.
type MigrateV07Room struct {
	Room     int                    `json:"room"`
	Checks   ovmigrate.Checks       `json:"checks"`
	ChecksOK bool                   `json:"checks_ok"`
	Diff     ovmigrate.StandingDiff `json:"diff"`
}

// MigrateV07HighViolation is the carry-over of one high-violation contract (>= ovmigrate.HighViolationCount days).
type MigrateV07HighViolation struct {
	Pattern         string `json:"pattern"` // anonymous label
	ViolationCount  int    `json:"violation_count"`
	Class           string `json:"class"`
	Target          string `json:"target"`
	Status          string `json:"status,omitempty"`
	HardReason      string `json:"hard_reason,omitempty"`
	Route           string `json:"route,omitempty"`
	SchemeA         bool   `json:"scheme_a"`
	SchemeAReason   string `json:"scheme_a_reason,omitempty"`
	ViolationDays60 int    `json:"violation_days_60d"`
	StoodOld        bool   `json:"stood_old"`
	StandsNew       bool   `json:"stands_new"`
	Verdict         string `json:"verdict"` // carried_hard | carried | exits_recall | covered_existing
}

// MigrateV07StateTree is the SHA-256 of every regular file under -state.
type MigrateV07StateTree struct {
	Files       int    `json:"files"`
	FilesAfter  int    `json:"files_after"`
	SHA256      string `json:"sha256_before"`
	SHA256After string `json:"sha256_after"`
	Same        int    `json:"files_same"`
	Unchanged   bool   `json:"unchanged"`
}

// MigrateV07Report is the run report (counts and opaque IDs only).
type MigrateV07Report struct {
	Schema        string                      `json:"schema"`
	Mode          string                      `json:"mode"`
	Today         string                      `json:"today"`
	PromoteMode   string                      `json:"promote_mode"`
	Thresholds    ledger.ClassThresholds      `json:"thresholds"`
	ModelCalls    int                         `json:"model_calls"`
	Migration     ovmigrate.Stats             `json:"migration"`
	Outcomes      []ovmigrate.Outcome         `json:"outcomes"`
	Rebinds       []ledger.RebindResult       `json:"rebinds,omitempty"`
	Review        []ovmigrate.ReviewItem      `json:"review,omitempty"`
	Rooms         []MigrateV07Room            `json:"rooms"`
	HighViolation []MigrateV07HighViolation   `json:"high_violation"`
	Calibration   ovmigrate.CalibrationReport `json:"calibration"`
	StateTree     MigrateV07StateTree         `json:"state_tree"`
	Written       map[string]int              `json:"written"`
	StartedAt     string                      `json:"started_at"`
	FinishedAt    string                      `json:"finished_at"`
	AllChecksOK   bool                        `json:"all_checks_ok"`
	Notes         []string                    `json:"notes,omitempty"`
}

func migrateV07Cmd(args []string) error {
	fset := flag.NewFlagSet("migrate-v07", flag.ContinueOnError)
	dir := fset.String("state", "", "state directory holding state.json, ledger-state.json and overview-state.json (required)")
	dry := fset.Bool("dry", false, "migrate a temporary copy; never write inside -state (default)")
	apply := fset.Bool("apply", false, "migrate -state in place (stop or pause the extension first)")
	today := fset.String("today", "", "reference date YYYY-MM-DD (default: latest active day in state)")
	reportPath := fset.String("report", "", "write the JSON report here")
	rulebookPath := fset.String("rulebook", "", "optional JSON array of active managed-rulebook rules for the dedup check")
	rooms := fset.String("resident-bytes", "4096,16384", "comma-separated standing budgets to compare")
	promote := fset.String("promote", "", "standing auto-promotion mode: shadow | active (default: $"+curate.StandingAutoPromoteEnv+" or shadow)")
	cj := fset.Float64("class-jaccard", ledger.DefaultClassJaccard, "class/rule bigram Jaccard threshold")
	co := fset.Float64("class-overlap", ledger.DefaultClassOverlap, "class/rule overlap threshold")
	if err := fset.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*dir) == "" {
		return errors.New("-state is required")
	}
	if *dry && *apply {
		return errors.New("specify only one of -dry or -apply")
	}
	mode := "dry"
	if *apply {
		mode = "apply"
	}
	var budgets []int
	for _, f := range strings.Split(*rooms, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		n, err := strconv.Atoi(f)
		if err != nil || n <= 0 {
			return fmt.Errorf("-resident-bytes: bad budget %q", f)
		}
		budgets = append(budgets, n)
	}
	installOpsTerms(*dir)
	pm := defaultPromoteMode()
	if strings.TrimSpace(*promote) != "" {
		pm = ledger.NormalizeStandingAutoPromoteMode(*promote)
	}
	rep, err := RunMigrateV07(MigrateV07Options{StateDir: *dir, Mode: mode, Today: *today, ReportPath: *reportPath,
		RulebookPath: *rulebookPath, ResidentBytes: budgets, PromoteMode: pm,
		Thresholds: ledger.ClassThresholds{Jaccard: *cj, Overlap: *co},
		Logf:       func(f string, a ...any) { fmt.Fprintf(os.Stderr, "[migrate-v07] "+f+"\n", a...) }})
	if rep != nil {
		printMigrateV07Summary(rep)
	}
	return err
}

func printMigrateV07Summary(rep *MigrateV07Report) {
	s := rep.Migration
	fmt.Printf("migrate-v07 (%s) today=%s promote=%s thresholds=J%.2f/O%.2f model_calls=%d\n", rep.Mode, rep.Today,
		rep.PromoteMode, rep.Thresholds.Jaccard, rep.Thresholds.Overlap, rep.ModelCalls)
	fmt.Printf("  patterns used=%d by_class=%v by_target=%v\n", s.Patterns, s.ByClass, s.ByTarget)
	fmt.Printf("  rules new=%d (hard %d, active %d, proposed %d) claims new=%d (confirmed %d, proposed %d) covered_existing=%d grant_or_relax_held=%d violation_only=%d polarity same_source=%d unknown=%d\n",
		s.RulesNew, s.RulesHard, s.RulesActive, s.RulesProposed, s.ClaimsNew, s.ClaimsConfirmed, s.ClaimsProposed,
		s.CoveredExisting, s.GrantOrRelaxHeld, s.ViolationOnly, s.PolarityInherited, s.PolarityUnknown)
	fmt.Printf("  rebind rules=%d classes=%d abstract_bound_after=%d day_week_violations=%d versions=%d backdated=%d review=%d\n",
		s.RebindRules, s.RebindBound, s.AbstractBoundAfter, s.AuditViolations, s.Versions, s.BackdatedVersions, s.ReviewItems)
	for _, r := range rep.Rooms {
		c, d := r.Checks, r.Diff
		fmt.Printf("  room %d: old %d lines/%d B -> new %d lines/%d B (kept %d moved %d removed %d added %d) ov_direct old=%d new=%d i1_bypass new=%d legacy=%d swallowed new=%d legacy=%d checks_ok=%t\n",
			r.Room, d.OldLines, d.OldBytes, d.NewLines, d.NewBytes, d.Kept, d.Moved, d.Removed, d.Added, d.OvDirectOld,
			d.OvDirectNew, c.I1BypassNew, c.I1BypassLegacy, c.SchemeASwallowedNew, c.SchemeASwallowedOld, r.ChecksOK)
	}
	for _, h := range rep.HighViolation {
		fmt.Printf("  high-violation %s (%d): %s %s %s route=%s stood_old=%t stands_new=%t -> %s\n", h.Pattern,
			h.ViolationCount, h.Target, h.Status, h.HardReason, h.Route, h.StoodOld, h.StandsNew, h.Verdict)
	}
	cal := rep.Calibration
	fmt.Printf("  calibration: rules=%d pairs=%d positives=%d default F1=%.3f best J%.2f/O%.2f F1=%.3f beats_default=%t separable=%t (min_pos %.3f max_neg %.3f) insufficient=%t\n",
		cal.Rules, cal.Pairs, cal.Positives, cal.Default.F1, cal.Best.Thresholds.Jaccard, cal.Best.Thresholds.Overlap,
		cal.Best.F1, cal.BeatsDefault, cal.Separable, cal.MinPositive, cal.MaxNegative, cal.Insufficient)
	t := rep.StateTree
	fmt.Printf("  state tree: files %d/%d same=%d unchanged=%t written=%v all_checks_ok=%t\n", t.Files, t.FilesAfter, t.Same,
		t.Unchanged, rep.Written, rep.AllChecksOK)
}

// RunMigrateV07 runs one migrate-v07 mode.
func RunMigrateV07(opts MigrateV07Options) (*MigrateV07Report, error) {
	logf := opts.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if len(opts.ResidentBytes) == 0 {
		opts.ResidentBytes = []int{4096, 16384}
	}
	opts.Thresholds = opts.Thresholds.Normalized()
	mode := opts.Mode
	if mode == "" {
		mode = "dry"
	}
	if mode != "dry" && mode != "apply" {
		return nil, fmt.Errorf("unknown mode %q", mode)
	}
	rep := &MigrateV07Report{Schema: migrateV07ReportV, Mode: mode, Thresholds: opts.Thresholds,
		PromoteMode: ledger.NormalizeStandingAutoPromoteMode(opts.PromoteMode), Written: map[string]int{},
		StartedAt: time.Now().UTC().Format(time.RFC3339)}
	if _, err := os.Stat(filepath.Join(opts.StateDir, "state.json")); err != nil {
		return nil, fmt.Errorf("state.json: %w", err)
	}
	before, err := hashStateTree(opts.StateDir)
	if err != nil {
		return rep, fmt.Errorf("hash state: %w", err)
	}
	rep.StateTree.Files, rep.StateTree.SHA256 = len(before), treeDigest(before)

	workDir := opts.StateDir
	if mode == "dry" {
		tmp, err := os.MkdirTemp("", "enkeep-migrate-v07-dry-*")
		if err != nil {
			return rep, err
		}
		defer os.RemoveAll(tmp)
		if err := copyStateTree(opts.StateDir, tmp); err != nil {
			return rep, fmt.Errorf("copy state for dry run: %w", err)
		}
		workDir = tmp
	}

	stStore, err := store.Open(workDir)
	if err != nil {
		return rep, fmt.Errorf("open state: %w", err)
	}
	st := stStore.S
	ls, err := ledger.LoadState(workDir)
	if err != nil {
		return rep, fmt.Errorf("load ledger: %w", err)
	}
	ovh, err := overview.Open(workDir)
	if err != nil {
		return rep, fmt.Errorf("load overview: %w", err)
	}
	ov := ovh.Snapshot()
	pt, err := portrait.LoadExisting(workDir)
	if err != nil {
		return rep, fmt.Errorf("load portrait: %w", err)
	}
	today := strings.TrimSpace(opts.Today)
	if today == "" {
		if len(st.ActiveDays) > 0 {
			today = st.ActiveDays[len(st.ActiveDays)-1]
		} else {
			today = time.Now().Format("2006-01-02")
		}
	}
	rep.Today = today
	pol := ledger.DefaultPolicy()
	pol.StandingAutoPromoteMode = rep.PromoteMode
	pol = pol.Normalized()
	rbRules, err := loadRulebookSnapshot(opts.RulebookPath)
	if err != nil {
		logf("rulebook snapshot ignored: %v", err)
	}

	rep.Calibration = ovmigrate.Calibrate(ls, st)
	var mig *ovmigrate.Result
	rep.AllChecksOK = true
	for i, room := range opts.ResidentBytes {
		run := RunShadowStanding(ShadowInput{St: st, Overview: ov, Ledger: ls, Portrait: pt, Policy: pol, Room: room,
			Rulebook: rbRules, Mode: curate.OverviewStandingShadow, Day: today, Thresholds: opts.Thresholds})
		rep.Rooms = append(rep.Rooms, MigrateV07Room{Room: run.Report.Room, Checks: run.Report.Checks,
			ChecksOK: run.Report.ChecksOK, Diff: run.Report.Diff})
		rep.AllChecksOK = rep.AllChecksOK && run.Report.ChecksOK
		mig = run.Migration
		if i == len(opts.ResidentBytes)-1 {
			rep.HighViolation = highViolationCarry(ov, mig, run)
		}
	}
	if mig == nil {
		return rep, errors.New("no standing budget to compare")
	}
	rep.Migration, rep.Outcomes, rep.Rebinds, rep.Review = mig.Stats, mig.Outcomes, mig.Rebinds, mig.Review

	if mode == "apply" {
		if string(migrateJSONBytes(mig.Ledger)) != string(migrateJSONBytes(ls)) {
			if err := ledger.SaveState(workDir, mig.Ledger); err != nil {
				return rep, fmt.Errorf("save ledger: %w", err)
			}
			rep.Written["ledger"] = 1
		}
		if mig.Stats.ClaimsNew > 0 {
			if err := portrait.Save(workDir, mig.Portrait); err != nil {
				return rep, fmt.Errorf("save portrait: %w", err)
			}
			rep.Written["portrait"] = 1
		}
		n, err := ledger.AppendVersions(workDir, mig.Versions)
		if err != nil {
			return rep, fmt.Errorf("append versions: %w", err)
		}
		rep.Written["versions"] = n
		rep.Notes = append(rep.Notes, "set overview_standing to \"single\" (or $"+curate.OverviewStandingEnv+"=single) to serve the single-source standing set")
	}

	after, err := hashStateTree(opts.StateDir)
	if err != nil {
		return rep, fmt.Errorf("hash state after: %w", err)
	}
	rep.StateTree.FilesAfter, rep.StateTree.SHA256After = len(after), treeDigest(after)
	for p, h := range before {
		if after[p] == h {
			rep.StateTree.Same++
		}
	}
	rep.StateTree.Unchanged = rep.StateTree.SHA256 == rep.StateTree.SHA256After && rep.StateTree.Same == rep.StateTree.Files &&
		rep.StateTree.FilesAfter == rep.StateTree.Files
	if mode == "dry" && !rep.StateTree.Unchanged {
		rep.AllChecksOK = false
		rep.Notes = append(rep.Notes, "the state directory changed during a dry run")
	}
	rep.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	if opts.ReportPath != "" {
		if err := writeMigrateJSON(opts.ReportPath, rep); err != nil {
			return rep, fmt.Errorf("write report: %w", err)
		}
	}
	return rep, nil
}

// highViolationCarry lists the contracts with >= ovmigrate.HighViolationCount violation days and how the single
// source carries each (the 4 patterns of the review: carried by a [硬] rule, carried, or legitimately out).
func highViolationCarry(ov *overview.State, mig *ovmigrate.Result, run *ShadowRun) []MigrateV07HighViolation {
	if ov == nil || mig == nil {
		return nil
	}
	byPattern := map[string]ovmigrate.Outcome{}
	for _, o := range mig.Outcomes {
		byPattern[o.PatternID] = o
	}
	stoodOld := map[string]bool{}
	for _, c := range run.OldC {
		stoodOld[c.ID] = true
	}
	standsNew := map[string]bool{}
	for _, c := range run.NewC {
		standsNew[c.ID] = true
	}
	var out []MigrateV07HighViolation
	for _, p := range ov.Sorted(func(p *overview.Pattern) bool { return p.ViolationCount >= ovmigrate.HighViolationCount }) {
		o, ok := byPattern[p.ID]
		h := MigrateV07HighViolation{Pattern: ovmigrate.AnonID(p.ID), ViolationCount: p.ViolationCount, Target: "not_used"}
		if ok {
			h.Class, h.Target, h.Status, h.HardReason, h.Route = o.Class, o.Target, o.Status, o.HardReason, o.Route
			h.SchemeA, h.SchemeAReason, h.ViolationDays60 = o.SchemeA, o.SchemeAReason, o.ViolationDays60
			h.StoodOld = stoodOld[o.ExitID]
			h.StandsNew = o.TargetID != "" && standsNew[o.TargetID]
		}
		switch {
		case h.Target == ovmigrate.TargetCovered:
			h.Verdict = "covered_existing"
		case h.StandsNew && h.Status == string(ledger.StatusHard):
			h.Verdict = "carried_hard"
		case h.StandsNew:
			h.Verdict = "carried"
		default:
			h.Verdict = "exits_recall"
		}
		out = append(out, h)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ViolationCount < out[j].ViolationCount })
	return out
}

func migrateJSONBytes(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// hashStateTree returns the SHA-256 of every regular file under dir, by slash path relative to dir.
func hashStateTree(dir string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		h := sha256.New()
		_, cerr := io.Copy(h, f)
		f.Close()
		if cerr != nil {
			return cerr
		}
		out[filepath.ToSlash(rel)] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	return out, err
}

// treeDigest folds a file hash map into one SHA-256.
func treeDigest(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%s\x00%s\n", k, m[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}
