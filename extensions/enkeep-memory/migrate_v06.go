package main

// v0.6 idempotent migration, shadow promotion manifest and true lossless rollback:
//
//	enkeep-memory migrate-v06 -state <dir> [-dry [-out-dir <dir>] | -apply | -rollback]
//	                          [-promote shadow|active] [-today YYYY-MM-DD] [-manifest <file>] [-report <file>]
//	                          [-rulebook <file>] [-resident-bytes N]
//
//   - -dry (default) never writes inside -state: it migrates a copy (in -out-dir when given, kept for offline
//     Stage A checks and same-data re-evaluation; otherwise in a temporary directory removed afterwards).
//   - -apply migrates -state in place (0 model calls): fills memory_class_v06 and the observed scene types / user ISO
//     weeks of live entries that lack them, hydrates hydrated_* sets of live ledger rules, and runs the v0.6 promotion
//     engine under -promote (default: ENKEEP_STANDING_AUTO_PROMOTE, else "shadow": zero status changes). Every file
//     is written through a temporary file, fsync and rename, and only when it changed: a second run writes nothing.
//   - -rollback reverts -state to 0.5.4 semantics while the 0.6 binary is still installed: it strips every v0.6-only
//     omitempty field (hydrated_*, promotion_basis, permission_polarity, supersedes_rule_id, review_by,
//     memory_class_v06, observed_*), reverts automatic promotions by PromotionBasis.Method and violation_promoted
//     [硬] escalations, keeps legacy memory_class = ops_runbook for env_procedure / workflow_policy, and keeps every
//     L0 entry, event, user edit and lineage tombstone written after the migration.
//
// Stop the extension (or pause it) before -apply or -rollback: the running extension holds its own copy of the
// ledger and would write it back.
//
// -dry and -apply both write the ShadowPromotionManifest (-manifest): standing promotion candidates with their
// PromotionBasis (ISO weeks, scene types, non-S6 quote count, from_s6), corroborated S6 backflow candidates, legacy
// evidence_auto rules that fail standing qualification, [硬] escalation candidates (passed and blocked), and the Stage A summary.
// The manifest carries anonymous IDs and counts only, never rule or quote text.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Stage A pre-registered hard limits for shadow promotion manifests.
const (
	StageAMaxNewStanding = 35
	migrateV06ManifestV  = "enkeep-v06-shadow-manifest/1"
)

// MigrateV06Options configures one migrate-v06 run.
type MigrateV06Options struct {
	StateDir      string
	Mode          string // dry | apply | rollback
	OutDir        string // -dry only: keep the migrated copy here
	PromoteMode   string // shadow | active
	Today         string
	ManifestPath  string
	ReportPath    string
	RulebookPath  string // optional JSON array of active managed-rulebook rules for the Stage A dedup check
	ResidentBytes int
	Lang          string
	Now           func() time.Time
	Logf          func(format string, args ...any)
}

// MigrateV06Summary is the Stage A health check (counts only).
type MigrateV06Summary struct {
	StandingCandidates          int  `json:"standing_candidates"`
	HardCandidates              int  `json:"hard_candidates"`
	HardBlocked                 int  `json:"hard_blocked"`
	HotSlotCandidates           int  `json:"hot_slot_candidates"`
	LegacyNonQualifying         int  `json:"legacy_non_qualifying"`
	LegacyEvidenceAutoNonQual   int  `json:"legacy_evidence_auto_non_qualifying"`
	S6Backflow                  int  `json:"s6_backflow"`
	S6BackflowWithNonS6Quote    int  `json:"s6_backflow_with_non_s6_quote"`
	S6ReportingScriptsListed    int  `json:"s6_reporting_scripts_listed"`
	S6UnledgeredStableGlobal    int  `json:"s6_unledgered_stable_global"`
	NewStandingUpperBound       int  `json:"new_standing_upper_bound"`
	SingleDayPromotions         int  `json:"single_day_promotions"`
	PermissionBlocked           int  `json:"permission_blocked"`
	GuardrailDualSourceDups     int  `json:"guardrail_dual_source_duplicates"`
	ExitTraceFalseBudgetFull    int  `json:"exit_trace_false_budget_full"`
	RulebookDedupIntercepted    int  `json:"rulebook_dedup_intercepted"`
	RulebookDuplicatesStanding  int  `json:"rulebook_duplicates_in_standing"`
	RulebookSnapshotRules       int  `json:"rulebook_snapshot_rules"`
	StatusChangesThisRun        int  `json:"status_changes_this_run"`
	StageAPass                  bool `json:"stage_a_pass"`
	StageANewStandingLimit      int  `json:"stage_a_new_standing_limit"`
	ShadowModeZeroStatusChanges bool `json:"shadow_mode_zero_status_changes"`
}

// MigrateV06Manifest is the exported shadow promotion manifest.
type MigrateV06Manifest struct {
	Schema     string                            `json:"schema"`
	Mode       string                            `json:"mode"`
	AsOfDay    string                            `json:"as_of_day"`
	Ledger     *ledger.ShadowPromotionManifest   `json:"ledger"`
	S6Backflow []ledger.S6BackflowCandidate      `json:"s6_backflow,omitempty"`
	Summary    MigrateV06Summary                 `json:"summary"`
	Basis      map[string]*ledger.PromotionBasis `json:"promotion_basis,omitempty"` // rule ID -> basis of standing candidates
}

// MigrateV06Report is the structured run report.
type MigrateV06Report struct {
	Mode                       string                   `json:"mode"`
	PromoteMode                string                   `json:"promote_mode,omitempty"`
	Today                      string                   `json:"today"`
	WorkDir                    string                   `json:"work_dir,omitempty"`
	EntriesClassified          int                      `json:"entries_classified"`
	EntriesProvenance          int                      `json:"entries_provenance"`
	RulesHydrated              int                      `json:"rules_hydrated"`
	ViolationDuplicatesDropped int                      `json:"violation_duplicates_dropped,omitempty"`
	EntriesStripped            int                      `json:"entries_stripped"`
	PortraitStripped           bool                     `json:"portrait_stripped,omitempty"`
	Rollback                   *ledger.RollbackV06Stats `json:"rollback,omitempty"`
	StateWritten               bool                     `json:"state_written"`
	LedgerWritten              bool                     `json:"ledger_written"`
	PortraitWritten            bool                     `json:"portrait_written"`
	Manifest                   *MigrateV06Manifest      `json:"-"`
	DerivedAliasesNote         string                   `json:"derived_aliases_note,omitempty"`
	StartedAt                  string                   `json:"started_at"`
	FinishedAt                 string                   `json:"finished_at"`
}

// defaultPromoteMode resolves the standing_auto_promote default for offline tools: the environment, else shadow.
func defaultPromoteMode() string {
	return ledger.NormalizeStandingAutoPromoteMode(os.Getenv(curate.StandingAutoPromoteEnv))
}

func migrateV06Cmd(args []string) error {
	fset := flag.NewFlagSet("migrate-v06", flag.ContinueOnError)
	dir := fset.String("state", "", "state directory holding state.json and ledger-state.json (required)")
	dry := fset.Bool("dry", false, "migrate a copy; never write inside -state (default mode)")
	apply := fset.Bool("apply", false, "migrate -state in place (atomic writes, idempotent)")
	rollback := fset.Bool("rollback", false, "revert -state to 0.5.4 semantics, keeping everything written after the migration")
	outDir := fset.String("out-dir", "", "-dry: keep the migrated copy in this new or empty directory")
	promote := fset.String("promote", "", "standing auto-promotion mode: shadow | active (default: $"+curate.StandingAutoPromoteEnv+" or shadow)")
	today := fset.String("today", "", "reference date YYYY-MM-DD (default: latest active day in state)")
	manifestPath := fset.String("manifest", "", "write the shadow promotion manifest JSON here")
	reportPath := fset.String("report", "", "write the JSON run report here")
	rulebookPath := fset.String("rulebook", "", "optional JSON array of active managed-rulebook rules for the dedup check")
	residentBytes := fset.Int("resident-bytes", 4096, "standing budget used for the ExitTrace check")
	if err := fset.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*dir) == "" {
		return errors.New("-state is required")
	}
	n := 0
	mode := "dry"
	for _, m := range []struct {
		on   bool
		name string
	}{{*dry, "dry"}, {*apply, "apply"}, {*rollback, "rollback"}} {
		if m.on {
			n++
			mode = m.name
		}
	}
	if n > 1 {
		return errors.New("specify only one of -dry, -apply or -rollback")
	}
	if *outDir != "" && mode != "dry" {
		return errors.New("-out-dir only goes with -dry")
	}
	installOpsTerms(*dir)
	pm := defaultPromoteMode()
	if strings.TrimSpace(*promote) != "" {
		pm = ledger.NormalizeStandingAutoPromoteMode(*promote)
	}
	rep, err := RunMigrateV06(MigrateV06Options{
		StateDir: *dir, Mode: mode, OutDir: *outDir, PromoteMode: pm, Today: *today,
		ManifestPath: *manifestPath, ReportPath: *reportPath, RulebookPath: *rulebookPath, ResidentBytes: *residentBytes,
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, "[migrate-v06] "+f+"\n", a...) },
	})
	if rep != nil {
		printMigrateV06Summary(rep)
	}
	return err
}

func printMigrateV06Summary(rep *MigrateV06Report) {
	fmt.Printf("migrate-v06 (%s) today=%s promote=%s\n", rep.Mode, rep.Today, rep.PromoteMode)
	if rep.Rollback != nil {
		rb := rep.Rollback
		fmt.Printf("  rollback: rules=%d stripped=%d auto_promotions_reverted=%d hard_reverted=%d tombstones_kept=%d entries_stripped=%d\n",
			rb.RulesScanned, rb.RulesStripped, rb.AutoPromotionsReverted, rb.HardEscalationsReverted, rb.TombstonesPreserved, rep.EntriesStripped)
	} else {
		fmt.Printf("  entries: classified=%d provenance=%d  rules hydrated=%d\n", rep.EntriesClassified, rep.EntriesProvenance, rep.RulesHydrated)
	}
	fmt.Printf("  written: state=%t ledger=%t portrait=%t\n", rep.StateWritten, rep.LedgerWritten, rep.PortraitWritten)
	if m := rep.Manifest; m != nil {
		s := m.Summary
		fmt.Printf("  stage A: standing=%d hard=%d(blocked %d) hot=%d legacy_non_qual=%d s6=%d(unledgered stable global %d) new<=%d single_day=%d perm_blocked=%d guard_dups=%d false_budget_full=%d rulebook(intercepted %d, residual %d) pass=%t\n",
			s.StandingCandidates, s.HardCandidates, s.HardBlocked, s.HotSlotCandidates, s.LegacyNonQualifying, s.S6Backflow,
			s.S6UnledgeredStableGlobal, s.NewStandingUpperBound, s.SingleDayPromotions, s.PermissionBlocked, s.GuardrailDualSourceDups,
			s.ExitTraceFalseBudgetFull, s.RulebookDedupIntercepted, s.RulebookDuplicatesStanding, s.StageAPass)
	}
}

// RunMigrateV06 runs one migrate-v06 mode.
func RunMigrateV06(opts MigrateV06Options) (*MigrateV06Report, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logf := opts.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if opts.Lang == "" {
		opts.Lang = "zh-Hans"
	}
	if opts.ResidentBytes <= 0 {
		opts.ResidentBytes = 4096
	}
	opts.PromoteMode = ledger.NormalizeStandingAutoPromoteMode(opts.PromoteMode)
	mode := opts.Mode
	if mode == "" {
		mode = "dry"
	}
	rep := &MigrateV06Report{Mode: mode, StartedAt: nowFn().UTC().Format(time.RFC3339)}
	if _, err := os.Stat(filepath.Join(opts.StateDir, "state.json")); err != nil {
		return nil, fmt.Errorf("state.json: %w", err)
	}

	workDir := opts.StateDir
	switch mode {
	case "dry":
		if opts.OutDir != "" {
			if err := ensureEmptyDir(opts.OutDir); err != nil {
				return rep, err
			}
			workDir = opts.OutDir
			rep.WorkDir = opts.OutDir
		} else {
			tmp, err := os.MkdirTemp("", "enkeep-migrate-v06-dry-*")
			if err != nil {
				return rep, err
			}
			defer os.RemoveAll(tmp)
			workDir = tmp
		}
		if err := copyStateTree(opts.StateDir, workDir); err != nil {
			return rep, fmt.Errorf("copy state for dry run: %w", err)
		}
	case "apply", "rollback":
	default:
		return rep, fmt.Errorf("unknown mode %q", mode)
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
	pt, err := portrait.LoadExisting(workDir)
	if err != nil {
		return rep, fmt.Errorf("load portrait: %w", err)
	}
	today := strings.TrimSpace(opts.Today)
	if today == "" {
		if len(st.ActiveDays) > 0 {
			today = st.ActiveDays[len(st.ActiveDays)-1]
		} else {
			today = nowFn().Format("2006-01-02")
		}
	}
	rep.Today = today
	rep.DerivedAliasesNote = "derived_aliases are computed in memory from the graph and never persisted: nothing to strip"
	ledgerBefore := ledgerBytes(ls)

	if mode == "rollback" {
		rb := ls.RollbackV06()
		rep.Rollback = &rb
		for _, e := range st.Entries {
			if entry.StripV06Fields(e) {
				rep.EntriesStripped++
			}
		}
		if pt != nil && pt.TombstoneCollateralCount != 0 {
			pt.TombstoneCollateralCount = 0 // observability counter only; rejected_lineages are kept
			rep.PortraitStripped = true
		}
		if err := persistV06(stStore, workDir, ls, ledgerBefore, pt, rep.EntriesStripped > 0, rep.PortraitStripped, rep); err != nil {
			return rep, err
		}
		rep.FinishedAt = nowFn().UTC().Format(time.RFC3339)
		if opts.ReportPath != "" {
			_ = writeMigrateJSON(opts.ReportPath, rep)
		}
		logf("rollback done: %d auto promotions and %d hard escalations reverted, %d rules and %d entries stripped",
			rb.AutoPromotionsReverted, rb.HardEscalationsReverted, rb.RulesStripped, rep.EntriesStripped)
		return rep, nil
	}

	rep.PromoteMode = opts.PromoteMode
	pol := ledger.DefaultPolicy()
	pol.StandingAutoPromoteMode = opts.PromoteMode
	pol = pol.Normalized()

	// 1. L0 entries: v0.6 class (N-1 safe: legacy memory_class keeps ops_runbook) and observed provenance sets.
	ids := make([]string, 0, len(st.Entries))
	for id := range st.Entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		e := st.Entries[id]
		if e == nil || !e.Live() {
			continue
		}
		if e.MemoryClassV06 == "" {
			if mc := entry.ClassifyMemoryClassV06(e); mc != "" {
				entry.ApplyMemoryClassV06(e, mc)
				rep.EntriesClassified++
			}
		}
		nScenes, nWeeks := len(e.ObservedSceneTypes), len(e.ObservedUserWeeks)
		entry.AccumulateObservedProvenance(e, st.EntryEvidence(e), st.QuoteHintLookup())
		if len(e.ObservedSceneTypes) != nScenes || len(e.ObservedUserWeeks) != nWeeks {
			rep.EntriesProvenance++
		}
	}

	// 2. Ledger: hydrate hydrated_* (never distinct_days), then run the v0.6 promotion engine under pol.
	rep.RulesHydrated = ledger.HydrateState(ls, st)
	// One correction split into several L0 entries counted as several violations before 0.6.2: count it once.
	rep.ViolationDuplicatesDropped = ledger.NormalizeViolationCounts(ls, today)
	statusBefore := ruleStatuses(ls)
	lm := ls.EvaluateAutoPromotions(st, today, pol)
	statusChanges := countStatusChanges(statusBefore, ruleStatuses(ls))

	manifest := buildV06Manifest(ls, st, pt, lm, pol, today, opts, statusChanges, logf)
	rep.Manifest = manifest

	if opts.ManifestPath != "" {
		if err := writeMigrateJSON(opts.ManifestPath, manifest); err != nil {
			return rep, fmt.Errorf("write manifest: %w", err)
		}
	}
	entriesChanged := rep.EntriesClassified > 0 || rep.EntriesProvenance > 0
	if err := persistV06(stStore, workDir, ls, ledgerBefore, nil, entriesChanged, false, rep); err != nil {
		return rep, err
	}
	rep.FinishedAt = nowFn().UTC().Format(time.RFC3339)
	if opts.ReportPath != "" {
		_ = writeMigrateJSON(opts.ReportPath, rep)
	}
	return rep, nil
}

// persistV06 writes only what changed, each through a temporary file, fsync and rename.
func persistV06(stStore *store.Store, dir string, ls *ledger.State, ledgerBefore []byte, pt *portrait.Portrait,
	entriesChanged, portraitChanged bool, rep *MigrateV06Report) error {
	if after := ledgerBytes(ls); string(after) != string(ledgerBefore) {
		if err := ledger.SaveState(dir, ls); err != nil {
			return fmt.Errorf("save ledger: %w", err)
		}
		rep.LedgerWritten = true
	}
	if entriesChanged {
		if err := stStore.Save(); err != nil {
			return fmt.Errorf("save state: %w", err)
		}
		rep.StateWritten = true
	}
	if portraitChanged && pt != nil {
		b, err := json.MarshalIndent(pt, "", "  ")
		if err != nil {
			return err
		}
		if err := writeFileAtomic0600(filepath.Join(dir, portrait.FileName), b); err != nil {
			return fmt.Errorf("save portrait: %w", err)
		}
		rep.PortraitWritten = true
	}
	return nil
}

func ledgerBytes(ls *ledger.State) []byte {
	b, _ := json.Marshal(ls)
	return b
}

func ruleStatuses(ls *ledger.State) map[string]string {
	out := map[string]string{}
	for id, r := range ls.Rules {
		if r != nil {
			out[id] = string(r.Status) + "|" + r.HardReason
		}
	}
	return out
}

func countStatusChanges(before, after map[string]string) int {
	n := 0
	for id, a := range after {
		if before[id] != a {
			n++
		}
	}
	return n
}

func buildV06Manifest(ls *ledger.State, st *store.State, pt *portrait.Portrait, lm *ledger.ShadowPromotionManifest,
	pol ledger.Policy, today string, opts MigrateV06Options, statusChanges int, logf func(string, ...any)) *MigrateV06Manifest {
	m := &MigrateV06Manifest{Schema: migrateV06ManifestV, Mode: pol.StandingAutoPromoteMode, AsOfDay: today, Ledger: lm,
		Basis: map[string]*ledger.PromotionBasis{}}
	s := &m.Summary
	s.StandingCandidates = len(lm.StandingCandidates)
	s.HardCandidates = len(lm.HardCandidates)
	s.HardBlocked = len(lm.BlockedHardCandidates)
	s.HotSlotCandidates = len(lm.HotSlotCandidates)
	s.LegacyNonQualifying = len(lm.LegacyNonQualifying)
	for _, c := range lm.LegacyNonQualifying {
		if r := ls.Rules[c.RuleID]; r != nil && r.ConfirmedBy == "evidence_auto" {
			s.LegacyEvidenceAutoNonQual++
		}
	}
	for _, c := range append(slices.Clone(lm.StandingCandidates), lm.HardCandidates...) {
		r := ls.Rules[c.RuleID]
		if r == nil {
			continue
		}
		if ledger.RuleEvidenceDayCount(r, st) <= 1 {
			s.SingleDayPromotions++
		}
		if c.TargetLayer == "standing_active" {
			if _, basis, _ := ls.MeetsSchemeA(r, st, today); basis != nil {
				m.Basis[r.ID] = basis
			}
		}
	}
	for _, r := range ls.Sorted(func(r *ledger.LedgerRule) bool { return r.MergedInto == "" && r.Status == ledger.StatusProposed }) {
		if why := ls.SchemeABlockReason(r, st, today); strings.HasPrefix(why, "permission_") {
			s.PermissionBlocked++
		}
	}
	m.S6Backflow = ledger.S6BackflowManifest(st, pol)
	s.S6Backflow = len(m.S6Backflow)
	for _, c := range m.S6Backflow {
		if c.NonS6UserQuoteCount > 0 || c.UserVerdictRight {
			s.S6BackflowWithNonS6Quote++
		}
		if c.ReportingScript {
			s.S6ReportingScriptsListed++
		}
		if c.LedgerRef == "" && c.Stable && c.Global {
			s.S6UnledgeredStableGlobal++
		}
	}
	s.NewStandingUpperBound = s.StandingCandidates + s.S6UnledgeredStableGlobal

	// [界] dual-source duplicates in a rebuilt portrait, and the ExitTrace / rulebook checks of compiled standing.
	tombstones := append(slices.Clone(ls.RejectedLineages), portraitTombstones(pt)...)
	// No applicability merge is passed on purpose: this rebuild only counts
	// guardrail duplicates for the migration report, is never saved and writes
	// no shadow snapshot. It runs off unless ENKEEP_APPLICABILITY_MERGE says
	// otherwise (the environment override wins for every caller).
	built := portrait.Build(st, portrait.BuildOptions{
		Now: time.Now().UTC(), Lang: opts.Lang, DataThrough: today, Existing: pt,
		LedgerItems: ls.ExportResidentWithPolicy(st, today, pol), RejectedLineages: tombstones,
	})
	s.GuardrailDualSourceDups = guardrailLineageDuplicates(built)

	rbRules, err := loadRulebookSnapshot(opts.RulebookPath)
	if err != nil {
		logf("rulebook snapshot ignored: %v", err)
	}
	s.RulebookSnapshotRules = len(rbRules)
	var extras []memsrc.Extra
	carrier := memsrc.Extra{LedgerItems: ls.ExportAllWithPolicy(st, today, pol)}
	if built != nil {
		pv := built.ExportView()
		carrier.Portrait = &pv
	}
	extras = append(extras, carrier)
	extras = append(extras, memsrc.RulebookDedupExtras(rbRules)...)
	extras = append(extras, memsrc.LineageTombstoneExtras(tombstones)...)
	cands, traces := memsrc.CompileResident(st, extras, opts.ResidentBytes)
	s.ExitTraceFalseBudgetFull = falseBudgetFull(cands, traces, built, ls)
	for _, tr := range traces {
		if strings.HasPrefix(tr.CoveredBy, "rulebook:") {
			s.RulebookDedupIntercepted++
		}
	}
	for _, c := range cands {
		if dup, _ := memsrc.HubRulebookDuplicate(c, rbRules); dup {
			s.RulebookDuplicatesStanding++
		}
	}

	s.StatusChangesThisRun = statusChanges
	s.ShadowModeZeroStatusChanges = pol.IsShadow() && statusChanges == 0
	s.StageANewStandingLimit = StageAMaxNewStanding
	s.StageAPass = s.NewStandingUpperBound <= StageAMaxNewStanding && s.SingleDayPromotions == 0 &&
		s.GuardrailDualSourceDups == 0 && s.ExitTraceFalseBudgetFull == 0 && s.RulebookDuplicatesStanding == 0 &&
		s.S6ReportingScriptsListed == 0 && s.S6BackflowWithNonS6Quote == s.S6Backflow &&
		(!pol.IsShadow() || statusChanges == 0)
	return m
}

func portraitTombstones(pt *portrait.Portrait) []entry.LineageTombstone {
	if pt == nil {
		return nil
	}
	return slices.Clone(pt.RejectedLineages)
}

// guardrailLineageDuplicates counts non-rejected [界] claims that share lineage (ledger ref or a backing L0 entry)
// with another non-rejected [界] claim: each extra member of a lineage group is one duplicate.
func guardrailLineageDuplicates(p *portrait.Portrait) int {
	if p == nil {
		return 0
	}
	var claims []portrait.PortraitClaim
	for _, sec := range p.Sections {
		if sec.Dimension != entry.PortraitDimGuardrails {
			continue
		}
		for _, c := range sec.Claims {
			if c.Status != entry.PortraitStatusRejected {
				claims = append(claims, c)
			}
		}
	}
	parent := make([]int, len(claims))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	owner := map[string]int{}
	link := func(key string, i int) {
		if key == "" {
			return
		}
		if j, ok := owner[key]; ok {
			parent[find(i)] = find(j)
			return
		}
		owner[key] = i
	}
	for i, c := range claims {
		if c.LedgerRef != "" {
			link("ref:"+c.LedgerRef, i)
		}
		for _, id := range c.EvidenceIDs {
			if b := ledger.BaseEntryID(id); b != "" {
				link("ev:"+b, i)
			}
		}
	}
	groups := map[int]int{}
	for i := range claims {
		groups[find(i)]++
	}
	dups := 0
	for _, n := range groups {
		dups += n - 1
	}
	return dups
}

// falseBudgetFull counts budget_full traces of items whose lineage is already carried by standing: a standing ID
// itself, or a portrait claim whose ledger ref or backing L0 entry belongs to a standing ledger rule.
func falseBudgetFull(cands []memsrc.Candidate, traces []entry.ExitTraceItem, p *portrait.Portrait, ls *ledger.State) int {
	standing := map[string]bool{}
	standingEv := map[string]bool{}
	for _, c := range cands {
		if c.ID == "" {
			continue
		}
		standing[c.ID] = true
		if r := ls.Rules[c.ID]; r != nil {
			for _, b := range r.BaseEvidenceIDs() {
				standingEv[b] = true
			}
		}
	}
	claims := map[string]portrait.PortraitClaim{}
	if p != nil {
		for _, sec := range p.Sections {
			for _, c := range sec.Claims {
				claims[c.ID] = c
			}
		}
	}
	n := 0
	for _, tr := range traces {
		if tr.ExcludeReason != entry.ExitReasonBudgetFull {
			continue
		}
		if standing[tr.ID] {
			n++
			continue
		}
		c, ok := claims[tr.ID]
		if !ok {
			continue
		}
		if c.LedgerRef != "" && standing[c.LedgerRef] {
			n++
			continue
		}
		for _, id := range c.EvidenceIDs {
			if standingEv[ledger.BaseEntryID(id)] {
				n++
				break
			}
		}
	}
	return n
}

// rulebookSnapshotRule is one entry of the optional -rulebook JSON file.
type rulebookSnapshotRule struct {
	ID          string   `json:"id"`
	Rulebook    string   `json:"rulebook"`
	Key         string   `json:"key,omitempty"`
	Group       string   `json:"group,omitempty"`
	Text        string   `json:"text"`
	CompactText string   `json:"compact_text,omitempty"`
	Tags        []string `json:"tags,omitempty"`
}

func loadRulebookSnapshot(path string) ([]memsrc.RulebookRule, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var in []rulebookSnapshotRule
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	out := make([]memsrc.RulebookRule, 0, len(in))
	for _, r := range in {
		if strings.TrimSpace(r.Text) == "" {
			continue
		}
		out = append(out, memsrc.RulebookRule{ID: r.ID, Rulebook: r.Rulebook, Key: r.Key, Group: r.Group,
			Text: r.Text, CompactText: r.CompactText, Tags: r.Tags})
	}
	return out, nil
}

// ensureEmptyDir creates dir (0700) or accepts an existing empty one.
func ensureEmptyDir(dir string) error {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(dir, 0o700)
	}
	if err != nil {
		return err
	}
	if len(ents) > 0 {
		return fmt.Errorf("-out-dir %s is not empty", dir)
	}
	return nil
}

// copyStateTree copies every regular file under src into dst (0700 dirs, 0600 files), skipping backups/ and
// temporary files; symlinks are not followed.
func copyStateTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if rel == "backups" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".tmp") {
			return nil
		}
		_, _, err = copyFileWithSHA256(path, filepath.Join(dst, rel))
		return err
	})
}
