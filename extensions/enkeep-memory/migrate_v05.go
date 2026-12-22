package main

// v0.5 four-phase dry-runnable, idempotent, byte-exact rollback migration:
//
//	enkeep-memory migrate-v05 -state <dir> [-seed <seed.json>] [-dry] [-apply] [-rollback <backup-ts>] [-skip-llm]
//
// Phases:
//   - Phase 0: atomic backup of state.json, overview-state.json, profile-summary.json (and any existing
//     ledger-state.json / portrait.json) into <dir>/backups/v05-<ts>/ with SHA256SUMS + MANIFEST.json;
//     -rollback <ts> verifies SHA256SUMS first, atomically restores every original file byte-for-byte,
//     and removes newly created sidecar files recorded in Absent.
//   - Phase 1 (0 LLM, idempotent):
//     1) Backfill historical non-dispatched S3 SeenSessions & Evidence (SessionClass=direct_human,
//        Authority=direct_self_statement) using universal structural signals (!ByPersona, non-scheduled, non-meta_dev);
//     2) Revive wrongly dormant Clock A rules & guardrails (dormant -> stable);
//     3) Re-run v0.5 Payload-First sensitivity hygiene, guardrail exemption, and ClassifyOpsRunbook;
//     4) Compute and tag Focus Roster (Top 25 + manual);
//     5) Expire legacy stale person_fact proposals.
//   - Phase 2: optional -seed two-tier import + initial ledger.Map (deterministic offline when -skip-llm or Model==nil).
//   - Phase 3: build portrait.json, repair profile-summary.json, compute Focus people summaries, and emit structured
//     summary & sample previews (-dry writes ZERO files to StateDir).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

var (
	migrateV05TrackedFiles = []string{
		"state.json",
		overview.File,
		profile.FileName,
		ledger.File,
		portrait.FileName,
	}

	v05ScheduledTitleRe = regexp.MustCompile(`(?i)(^|\b)(cron|scheduled|patrol|daily\s+digest|morning\s+brief|evening\s+brief|batch\s+export|auto[-\s]?sync)(\b|$)|定时巡检|定时任务|每日简报|自动同步`)
	v05MetaDevRe        = regexp.MustCompile(`(?i)\b(enkeep-memory|persona-extensions|mcp\s+server|prompt\s+eval|system\s+prompt|agent\s+harness)\b|记忆扩展|记忆插件|提示词调试`)
)

// MigrateV05BackupManifest records exact file digests and absent files for byte-exact v0.5 rollback.
type MigrateV05BackupManifest struct {
	Timestamp string            `json:"timestamp"`
	CreatedAt string            `json:"created_at"`
	Files     map[string]string `json:"files"`            // filename -> sha256 hex
	Sizes     map[string]int64  `json:"sizes,omitempty"`  // filename -> byte size
	Absent    []string          `json:"absent,omitempty"` // tracked files absent prior to migration (removed on rollback)
}

// MigrateV05Phase1Report captures deterministic Phase 1 counters and sample previews.
type MigrateV05Phase1Report struct {
	S3SessionsClassified int      `json:"s3_sessions_classified"`
	S3SessionsHuman      int      `json:"s3_sessions_human"`
	S3EvidenceBackfilled int      `json:"s3_evidence_backfilled"`
	ClockARevived        int      `json:"clock_a_revived"`
	GuardrailsExempted   int      `json:"guardrails_exempted"`
	SensitivityFixed     int      `json:"sensitivity_fixed"`
	OpsUnmarked          int      `json:"ops_unmarked"`
	OpsMarked            int      `json:"ops_marked"`
	FocusCount           int      `json:"focus_count"`
	StandardCount        int      `json:"standard_count"`
	PersonFactExpired    int      `json:"person_fact_expired"`
	RevivedSamples       []string `json:"revived_samples,omitempty"`
	SensFixedSamples     []string `json:"sensitivity_fixed_samples,omitempty"`
	OpsUnmarkedSamples   []string `json:"ops_unmarked_samples,omitempty"`
	DurationMS           int64    `json:"duration_ms"`
}

// MigrateV05Phase2Report captures optional seed import and initial ledger mapping counts.
type MigrateV05Phase2Report struct {
	SeedSource      string         `json:"seed_source,omitempty"`
	SeedNew         int            `json:"seed_new,omitempty"`
	SeedMerged      int            `json:"seed_merged,omitempty"`
	SeedUpdated     int            `json:"seed_updated,omitempty"`
	SeedSame        int            `json:"seed_same,omitempty"`
	SeedSkipped     map[string]int `json:"seed_skipped,omitempty"`
	LedgerCreated   int            `json:"ledger_created"`
	LedgerMatched   int            `json:"ledger_matched"`
	LedgerMerged    int            `json:"ledger_merged"`
	LedgerCompacted int            `json:"ledger_compacted"`
	LedgerTotal     int            `json:"ledger_total"`
	LedgerHard      int            `json:"ledger_hard"`
	LedgerActive    int            `json:"ledger_active"`
	LedgerGuardrail int            `json:"ledger_guardrails"`
	DurationMS      int64          `json:"duration_ms"`
}

// MigrateV05Phase3Report captures portrait, profile-summary, and Focus people sync metrics.
type MigrateV05Phase3Report struct {
	PortraitMode       string   `json:"portrait_mode"`
	PortraitConfirmed  int      `json:"portrait_confirmed"`
	PortraitGuardrails int      `json:"portrait_guardrails"`
	PortraitProposed   int      `json:"portrait_proposed"`
	PortraitSensitive  int      `json:"portrait_sensitive"`
	BioPreview         string   `json:"bio_preview,omitempty"`
	ProfileDay         string   `json:"profile_day,omitempty"`
	ProfileCovered     int      `json:"profile_covered"`
	FocusExported      int      `json:"focus_exported"`
	FocusSamples       []string `json:"focus_samples,omitempty"`
	DurationMS         int64    `json:"duration_ms"`
}

// MigrateV05Report is the structured summary returned by RunMigrateV05.
type MigrateV05Report struct {
	Mode       string                 `json:"mode"` // dry | apply | rollback
	StateDir   string                 `json:"state_dir"`
	Today      string                 `json:"today"`
	BackupDir  string                 `json:"backup_dir,omitempty"`
	BackupTS   string                 `json:"backup_ts,omitempty"`
	Before     MigrateV04StateStats   `json:"before"`
	After      MigrateV04StateStats   `json:"after"`
	Phase1     MigrateV05Phase1Report `json:"phase1"`
	Phase2     MigrateV05Phase2Report `json:"phase2"`
	Phase3     MigrateV05Phase3Report `json:"phase3"`
	StartedAt  string                 `json:"started_at"`
	FinishedAt string                 `json:"finished_at"`
}

// MigrateV05Options configures a migrate-v05 run.
type MigrateV05Options struct {
	StateDir   string
	SeedPath   string
	DryRun     bool
	Apply      bool
	RollbackTS string
	Today      string
	Lang       string
	FocusLimit int
	ReportPath string
	SkipLLM    bool
	Model      model.Model
	Now        func() time.Time
	Logf       func(format string, args ...any)
}

// migrateV05Cmd is the CLI entry point:
//
//	enkeep-memory migrate-v05 -state <dir> [-seed <seed.json>] [-dry] [-apply] [-rollback <backup-ts>] [-skip-llm]
func migrateV05Cmd(args []string) error {
	fs := flag.NewFlagSet("migrate-v05", flag.ContinueOnError)
	dir := fs.String("state", "", "state directory holding state.json (required)")
	seedPath := fs.String("seed", "", "optional two-tier seed JSON file to import in Phase 2")
	dry := fs.Bool("dry", false, "dry run: compute changes and preview without writing to state directory")
	apply := fs.Bool("apply", false, "apply migration to state directory (creates Phase 0 backup with SHA256SUMS first)")
	rollbackTS := fs.String("rollback", "", "rollback timestamp to restore from <state>/backups/v05-<ts>/")
	skipLLM := fs.Bool("skip-llm", false, "run Phase 2 and Phase 3 deterministically with 0 LLM calls")
	today := fs.String("today", "", "reference date YYYY-MM-DD (default: latest active day in state or local today)")
	lang := fs.String("lang", "zh-Hans", "language for portrait and profile summary")
	focusLimit := fs.Int("focus-limit", people.DefaultFocusLimit, "Focus Roster auto-selection limit (5..100)")
	reportPath := fs.String("report", "", "optional path to write JSON migration report")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*dir) == "" {
		return fmt.Errorf("-state is required")
	}
	installOpsTerms(*dir)
	if *rollbackTS != "" {
		if *dry || *apply {
			return fmt.Errorf("-rollback cannot be combined with -dry or -apply")
		}
		if err := RollbackV05(*dir, *rollbackTS); err != nil {
			return err
		}
		fmt.Printf("migrate-v05 rollback %s: verified SHA256SUMS and restored state in %s\n", *rollbackTS, *dir)
		return nil
	}
	if !*dry && !*apply {
		*dry = true
	}
	if *dry && *apply {
		return fmt.Errorf("specify only one of -dry or -apply")
	}
	opts := MigrateV05Options{
		StateDir:   *dir,
		SeedPath:   *seedPath,
		DryRun:     *dry,
		Apply:      *apply,
		Today:      *today,
		Lang:       *lang,
		FocusLimit: *focusLimit,
		ReportPath: *reportPath,
		SkipLLM:    *skipLLM,
		Logf:       func(f string, a ...any) { fmt.Fprintf(os.Stderr, "[migrate-v05] "+f+"\n", a...) },
	}
	rep, err := RunMigrateV05(context.Background(), opts)
	if rep != nil && opts.ReportPath != "" {
		_ = writeMigrateJSON(opts.ReportPath, rep)
	}
	if rep != nil {
		printMigrateV05Summary(rep)
	}
	return err
}

func printMigrateV05Summary(rep *MigrateV05Report) {
	fmt.Printf("migrate-v05 (%s) state=%s today=%s\n", rep.Mode, rep.StateDir, rep.Today)
	if rep.BackupDir != "" {
		fmt.Printf("  Phase 0 backup: %s (ts=%s)\n", rep.BackupDir, rep.BackupTS)
	}
	fmt.Printf("  Entries: total=%d live=%d->%d stable=%d->%d dormant=%d->%d\n",
		rep.Before.EntriesTotal, rep.Before.EntriesLive, rep.After.EntriesLive,
		rep.Before.EntriesStable, rep.After.EntriesStable,
		rep.Before.EntriesDormant, rep.After.EntriesDormant)
	fmt.Printf("  Phase 1 (0 LLM): s3_sessions=%d(human=%d) s3_ev=%d clock_a_revived=%d guardrails_exempt=%d sens_fixed=%d ops_unmarked=%d ops_marked=%d focus=%d std=%d person_fact_expired=%d\n",
		rep.Phase1.S3SessionsClassified, rep.Phase1.S3SessionsHuman, rep.Phase1.S3EvidenceBackfilled,
		rep.Phase1.ClockARevived, rep.Phase1.GuardrailsExempted, rep.Phase1.SensitivityFixed,
		rep.Phase1.OpsUnmarked, rep.Phase1.OpsMarked, rep.Phase1.FocusCount, rep.Phase1.StandardCount,
		rep.Phase1.PersonFactExpired)
	fmt.Printf("  Phase 2: seed(new=%d merged=%d updated=%d same=%d) ledger(created=%d matched=%d merged=%d compacted=%d total=%d hard=%d active=%d guardrails=%d)\n",
		rep.Phase2.SeedNew, rep.Phase2.SeedMerged, rep.Phase2.SeedUpdated, rep.Phase2.SeedSame,
		rep.Phase2.LedgerCreated, rep.Phase2.LedgerMatched, rep.Phase2.LedgerMerged, rep.Phase2.LedgerCompacted,
		rep.Phase2.LedgerTotal, rep.Phase2.LedgerHard, rep.Phase2.LedgerActive, rep.Phase2.LedgerGuardrail)
	fmt.Printf("  Phase 3: portrait(%s confirmed=%d guardrails=%d proposed=%d sensitive=%d) profile(day=%s covered=%d/6) focus_exported=%d\n",
		rep.Phase3.PortraitMode, rep.Phase3.PortraitConfirmed, rep.Phase3.PortraitGuardrails,
		rep.Phase3.PortraitProposed, rep.Phase3.PortraitSensitive,
		rep.Phase3.ProfileDay, rep.Phase3.ProfileCovered, rep.Phase3.FocusExported)
}

// ---------- Phase 0: Atomic Backup & Byte-Exact Rollback ----------

// BackupV05 atomically copies all existing tracked v0.5 state files into <dir>/backups/v05-<ts>/
// alongside SHA256SUMS and MANIFEST.json (recording absent sidecars so rollback removes newly created files).
func BackupV05(dir string, now time.Time) (ts string, backupDir string, err error) {
	ts = now.UTC().Format("20060102T150405Z")
	backupsRoot := filepath.Join(dir, "backups")
	if err := os.MkdirAll(backupsRoot, 0o700); err != nil {
		return "", "", err
	}
	backupDir = filepath.Join(backupsRoot, "v05-"+ts)
	if _, err := os.Stat(backupDir); err == nil {
		ts = now.UTC().Format("20060102T150405.000000000Z")
		backupDir = filepath.Join(backupsRoot, "v05-"+ts)
	}
	tmpDir := backupDir + ".tmp"
	_ = os.RemoveAll(tmpDir)
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return "", "", err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	manifest := MigrateV05BackupManifest{
		Timestamp: ts,
		CreatedAt: now.UTC().Format(time.RFC3339),
		Files:     map[string]string{},
		Sizes:     map[string]int64{},
	}
	var sumBuf bytes.Buffer
	for _, name := range migrateV05TrackedFiles {
		src := filepath.Join(dir, name)
		info, statErr := os.Stat(src)
		if errors.Is(statErr, os.ErrNotExist) {
			manifest.Absent = append(manifest.Absent, name)
			continue
		}
		if statErr != nil {
			return "", "", statErr
		}
		if info.IsDir() {
			return "", "", fmt.Errorf("%s is a directory", src)
		}
		dst := filepath.Join(tmpDir, name)
		digest, size, copyErr := copyFileWithSHA256(src, dst)
		if copyErr != nil {
			return "", "", fmt.Errorf("backup %s: %w", name, copyErr)
		}
		manifest.Files[name] = digest
		manifest.Sizes[name] = size
		fmt.Fprintf(&sumBuf, "%s  %s\n", digest, name)
	}
	if _, ok := manifest.Files["state.json"]; !ok {
		return "", "", fmt.Errorf("state.json not found in %s", dir)
	}
	if err := writeFileAtomic0600(filepath.Join(tmpDir, "SHA256SUMS"), sumBuf.Bytes()); err != nil {
		return "", "", err
	}
	mBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := writeFileAtomic0600(filepath.Join(tmpDir, "MANIFEST.json"), mBytes); err != nil {
		return "", "", err
	}
	if err := os.Rename(tmpDir, backupDir); err != nil {
		return "", "", err
	}
	cleanup = false
	return ts, backupDir, nil
}

// RollbackV05 verifies SHA256SUMS in <dir>/backups/v05-<ts>/ before modifying any live file,
// atomically restores every backed-up file with post-restore digest verification, and removes
// newly created sidecars recorded as absent at backup time.
func RollbackV05(dir, ts string) error {
	ts = strings.TrimSpace(ts)
	if ts == "" || strings.ContainsAny(ts, `/\`) || strings.Contains(ts, "..") {
		return fmt.Errorf("invalid rollback timestamp %q", ts)
	}
	bdir := filepath.Join(dir, "backups", "v05-"+ts)
	sumBytes, err := os.ReadFile(filepath.Join(bdir, "SHA256SUMS"))
	if err != nil {
		return fmt.Errorf("read SHA256SUMS in %s: %w", bdir, err)
	}
	expected := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(sumBytes)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) != 2 {
			return fmt.Errorf("malformed SHA256SUMS line %q", line)
		}
		name := filepath.Base(parts[1])
		expected[name] = strings.ToLower(parts[0])
	}
	if len(expected) == 0 {
		return fmt.Errorf("empty SHA256SUMS in %s", bdir)
	}

	// Verify every backup file against SHA256SUMS BEFORE touching any live file.
	for name, want := range expected {
		got, err := fileSHA256(filepath.Join(bdir, name))
		if err != nil {
			return fmt.Errorf("verify backup %s: %w", name, err)
		}
		if got != want {
			return fmt.Errorf("backup checksum mismatch for %s: got %s want %s", name, got, want)
		}
	}

	var absent []string
	if raw, err := os.ReadFile(filepath.Join(bdir, "MANIFEST.json")); err == nil {
		var m MigrateV05BackupManifest
		if json.Unmarshal(raw, &m) == nil {
			absent = m.Absent
		}
	} else {
		// Fall back to removing any tracked sidecar not present in SHA256SUMS.
		for _, name := range migrateV05TrackedFiles {
			if _, ok := expected[name]; !ok {
				absent = append(absent, name)
			}
		}
	}

	names := make([]string, 0, len(expected))
	for name := range expected {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		src := filepath.Join(bdir, name)
		dst := filepath.Join(dir, name)
		digest, _, err := copyFileAtomic0600(src, dst)
		if err != nil {
			return fmt.Errorf("restore %s: %w", name, err)
		}
		if digest != expected[name] {
			return fmt.Errorf("restored checksum mismatch for %s: got %s want %s", name, digest, expected[name])
		}
	}
	for _, name := range absent {
		if !slices.Contains(migrateV05TrackedFiles, name) {
			continue
		}
		if _, ok := expected[name]; ok {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
	return nil
}

// ---------- Orchestrator ----------

// RunMigrateV05 executes Phases 0..3 of the v0.5 migration.
// In DryRun mode it writes ZERO files inside opts.StateDir.
func RunMigrateV05(ctx context.Context, opts MigrateV05Options) (*MigrateV05Report, error) {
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
	focusLimit := people.NormalizeFocusLimit(opts.FocusLimit)
	if opts.FocusLimit <= 0 {
		focusLimit = people.DefaultFocusLimit
	}

	mode := "dry"
	if opts.Apply {
		mode = "apply"
	}
	rep := &MigrateV05Report{
		Mode:      mode,
		StateDir:  opts.StateDir,
		StartedAt: nowFn().UTC().Format(time.RFC3339),
	}

	// Read state.json directly first so -dry never creates directories (not even raw/) or mutates StateDir.
	statePath := filepath.Join(opts.StateDir, "state.json")
	if _, err := os.Stat(statePath); err != nil {
		return nil, fmt.Errorf("stat %s: %w", statePath, err)
	}
	workDir := opts.StateDir
	if opts.DryRun {
		tmp, err := os.MkdirTemp("", "enkeep-migrate-v05-dry-*")
		if err != nil {
			return rep, err
		}
		defer os.RemoveAll(tmp)
		workDir = tmp
		for _, name := range migrateV05TrackedFiles {
			src := filepath.Join(opts.StateDir, name)
			if _, statErr := os.Stat(src); statErr == nil {
				if _, _, copyErr := copyFileWithSHA256(src, filepath.Join(workDir, name)); copyErr != nil {
					return rep, fmt.Errorf("copy %s for dry run: %w", name, copyErr)
				}
			}
		}
	}
	workStore, err := store.Open(workDir)
	if err != nil {
		return nil, fmt.Errorf("open state: %w", err)
	}
	st := workStore.S

	today := strings.TrimSpace(opts.Today)
	if today == "" {
		if len(st.ActiveDays) > 0 {
			today = st.ActiveDays[len(st.ActiveDays)-1]
		} else {
			today = nowFn().Format("2006-01-02")
		}
	}
	rep.Today = today
	rep.Before = CollectMigrateV04Stats(st)

	// Phase 0: atomic backup (only on -apply; -dry never writes to StateDir).
	if opts.Apply {
		ts, bdir, err := BackupV05(opts.StateDir, nowFn())
		if err != nil {
			return rep, fmt.Errorf("phase 0 backup: %w", err)
		}
		rep.BackupTS = ts
		rep.BackupDir = bdir
		logf("Phase 0 backup ready: %s", bdir)
	}

	// Phase 1: deterministic 0-LLM backfill, Clock A revival, sensitivity/ops cleanup, Focus Roster, person_fact expiry.
	p1Start := nowFn()
	rep.Phase1 = RunMigrateV05Phase1(st, today, focusLimit)
	rep.Phase1.DurationMS = nowFn().Sub(p1Start).Milliseconds()
	logf("Phase 1 done in %dms: s3_ev=%d revived=%d sens=%d ops_unmarked=%d focus=%d",
		rep.Phase1.DurationMS, rep.Phase1.S3EvidenceBackfilled, rep.Phase1.ClockARevived,
		rep.Phase1.SensitivityFixed, rep.Phase1.OpsUnmarked, rep.Phase1.FocusCount)

	// Persist Phase 1 changes into workDir's state.json (StateDir on -apply; isolated temp dir on -dry).
	if err := workStore.Save(); err != nil {
		return rep, fmt.Errorf("save after phase 1: %w", err)
	}

	// Phase 2: optional two-tier seed import + initial ledger mapping.
	p2Start := nowFn()
	ls, p2Rep, err := runMigrateV05Phase2(ctx, workStore, workDir, opts, today, nowFn, logf)
	p2Rep.DurationMS = nowFn().Sub(p2Start).Milliseconds()
	rep.Phase2 = p2Rep
	if err != nil {
		return rep, fmt.Errorf("phase 2: %w", err)
	}
	st = workStore.S

	// Phase 3: build portrait.json, repair profile-summary.json, compute Focus people summaries.
	p3Start := nowFn()
	p3Rep, err := runMigrateV05Phase3(ctx, st, ls, workDir, opts, today, focusLimit, nowFn, logf)
	p3Rep.DurationMS = nowFn().Sub(p3Start).Milliseconds()
	rep.Phase3 = p3Rep
	if err != nil {
		return rep, fmt.Errorf("phase 3: %w", err)
	}

	if opts.Apply {
		if err := workStore.Save(); err != nil {
			return rep, fmt.Errorf("final state save: %w", err)
		}
	}

	rep.After = CollectMigrateV04Stats(st)
	rep.FinishedAt = nowFn().UTC().Format(time.RFC3339)
	return rep, nil
}

// ---------- Phase 1: Deterministic 0-LLM Migration ----------

// RunMigrateV05Phase1 performs all deterministic v0.5 upgrades in place on st.
// Zero model calls; strictly idempotent across repeated invocations.
func RunMigrateV05Phase1(st *store.State, today string, focusLimit int) MigrateV05Phase1Report {
	var rep MigrateV05Phase1Report
	if st == nil {
		return rep
	}
	focusLimit = people.NormalizeFocusLimit(focusLimit)

	// 1. Classify legacy SeenSessions when strong structural signals are present;
	// unknown sessions stay unclassified (never defaulted to direct_human) so
	// unverified S3 sessions cannot be elevated into direct owner statements.
	for _, sid := range sortedKeys(st.SeenSessions) {
		ss := st.SeenSessions[sid]
		if ss == nil || ss.SessionClass.Valid() {
			continue
		}
		switch {
		case ss.ByPersona:
			ss.SessionClass = entry.SessionDispatchedTask
		case v05ScheduledTitleRe.MatchString(ss.Title):
			ss.SessionClass = entry.SessionScheduled
		case v05MetaDevRe.MatchString(ss.Title + " " + ss.Project):
			ss.SessionClass = entry.SessionMetaDev
		default:
			// Unknown session provenance: leave SessionClass empty rather than
			// assuming direct_human.
			continue
		}
		rep.S3SessionsClassified++
	}

	entryIDs := sortedKeys(st.Entries)
	for _, id := range entryIDs {
		e := st.Entries[id]
		if e == nil || e.Deleted || e.MergedInto != "" {
			continue
		}
		// 1b. Backfill historical S3 evidence using SeenSessions classification.
		// Only already-classified sessions propagate SessionClass; automated
		// sessions receive AuthAutomatedDispatch, while direct_human sessions
		// only receive direct authority when not excluded by ClassifyOwnerQuote.
		for i := range e.Evidence {
			ev := &e.Evidence[i]
			if ev.Source != entry.SrcAgent {
				continue
			}
			cls := ev.SessionClass
			if !cls.Valid() {
				sid := strings.TrimPrefix(strings.TrimSpace(ev.Ref), "agents/")
				if ss := st.SeenSessions[sid]; ss != nil && ss.SessionClass.Valid() {
					cls = ss.SessionClass
				}
			}
			if !cls.Valid() {
				continue
			}
			changed := false
			if ev.SessionClass == "" {
				ev.SessionClass = cls
				changed = true
			}
			if ev.Authority == "" {
				switch cls {
				case entry.SessionDirectHuman:
					hint := st.QuoteHint(ev.Ref)
					if !entry.IsExcludedOwnerQuote(*ev, hint, entry.ProfileDefault) &&
						(ev.Who == entry.WhoSelf || ev.Role == voice.RoleUser || ev.Role == "") &&
						relay.Classify(st.QuoteOf(*ev)) == relay.None {
						if (e.Facet == entry.Interaction || e.Facet == entry.Tools) && strings.EqualFold(e.Type, "correction") {
							ev.Authority = entry.AuthDirectSelfCorrection
						} else {
							ev.Authority = entry.AuthDirectSelfStatement
						}
						changed = true
					}
				case entry.SessionDispatchedTask, entry.SessionScheduled:
					ev.Authority = entry.AuthAutomatedDispatch
					changed = true
				}
			}
			if changed {
				rep.S3EvidenceBackfilled++
			}
		}

		// 2. Clock A guardrail/rule revival (dormant -> stable).
		clock := entry.ClockOf(e)
		if e.Clock == "" {
			e.Clock = clock
		}
		if clock == entry.ClockGuardrail && e.Status == entry.Dormant && !entry.IsOpsRunbookEntry(e) && lastMark(e.Verdicts) != "wrong" {
			e.Status = entry.Stable
			if today != "" {
				e.StatusAt = today
			}
			rep.ClockARevived++
			if len(rep.RevivedSamples) < 10 {
				rep.RevivedSamples = append(rep.RevivedSamples, fmt.Sprintf("%s: %s", e.ID, short(e.Shown(), 60)))
			}
		}

		// 3a. Guardrail exemption & Payload-First sensitivity cleanup.
		if entry.CanExemptGuardrail(e) {
			hadSens := e.IsSensitive()
			wasExempt := entry.IsGuardrailExempt(e)
			e.GuardrailExempt = true
			if !slices.Contains(e.Flags, entry.FlagGuardrailExempt) {
				e.Flags = append(e.Flags, entry.FlagGuardrailExempt)
			}
			e.SanitizeGuardrailCategories()
			if !wasExempt || (hadSens && !e.IsSensitive()) {
				rep.GuardrailsExempted++
			}
		}
		if fixEntrySensitivityV05(e) {
			rep.SensitivityFixed++
			if len(rep.SensFixedSamples) < 10 {
				rep.SensFixedSamples = append(rep.SensFixedSamples, fmt.Sprintf("%s: %s", e.ID, short(e.Shown(), 60)))
			}
		}

		// 3b. Re-evaluate ClassifyOpsRunbook (unmark over-classified universal rules; mark concrete runbooks).
		wasOps := e.MemoryClass == entry.ClassOpsRunbook
		probe := *e
		if probe.MemoryClass == entry.ClassOpsRunbook {
			probe.MemoryClass = ""
		}
		wantOps := entry.ClassifyOpsRunbook(&probe)
		if wasOps && !wantOps {
			e.MemoryClass = ""
			rep.OpsUnmarked++
			if len(rep.OpsUnmarkedSamples) < 10 {
				rep.OpsUnmarkedSamples = append(rep.OpsUnmarkedSamples, fmt.Sprintf("%s: %s", e.ID, short(e.Shown(), 60)))
			}
		} else if !wasOps && wantOps {
			e.MemoryClass = entry.ClassOpsRunbook
			rep.OpsMarked++
		}
	}

	// 4. Refresh Focus Roster tiers (Top N + manual).
	people.RefreshFocusTiers(st.Contacts, focusLimit, today)
	for _, ct := range st.Contacts {
		if ct == nil || ct.Manual == people.Removed || ct.PortraitTier == entry.PortraitTierExcluded {
			continue
		}
		if ct.PortraitTier == entry.PortraitTierFocus {
			rep.FocusCount++
		} else {
			rep.StandardCount++
		}
	}

	// 5. Expire legacy stale person_fact proposals (retired in v0.5).
	for _, p := range st.Proposals {
		if p == nil || p.Kind != "person_fact" {
			continue
		}
		if p.Status == "pending" || p.Status == "later" || p.Status == "blocked" {
			p.Status = "expired"
			p.Decided = today
			rep.PersonFactExpired++
		}
	}

	return rep
}

// fixEntrySensitivityV05 strips auto-added false-positive sensitive categories using v0.5 Payload-First rules
// while strictly preserving explicit user-assigned categories (ByUser).
func fixEntrySensitivityV05(e *entry.Entry) bool {
	if e == nil || !e.IsSensitive() {
		return false
	}
	payload := e.PayloadTexts()
	validPayloadCats := entry.PayloadCategories(e.Facet, payload...)
	isWork := entry.IsWorkMethodFacet(e.Facet)
	isFiction := entry.IsFictionContext(payload...)
	isAPIQuota := entry.IsAPIQuotaContext(payload...) && !entry.HasClinicalHealthPayload(payload...)
	isLegalFP := entry.LegalIDFalsePositive(payload...)

	changed := false
	keep := make([]entry.Category, 0, len(e.Categories))
	for _, c := range e.Categories {
		if c.By == entry.ByUser {
			keep = append(keep, c)
			continue
		}
		cn := entry.CategoryOf(c.Name)
		drop := false
		switch {
		case isWork && !slices.Contains(validPayloadCats, cn):
			drop = true
		case cn == entry.CatRelationships && isFiction:
			drop = true
		case cn == entry.CatHealth && isAPIQuota:
			drop = true
		case cn == entry.CatLegalID && isLegalFP:
			drop = true
		}
		if drop {
			changed = true
			continue
		}
		keep = append(keep, c)
	}
	if changed {
		e.Categories = keep
		if !e.IsSensitive() && e.Sensitive != "" {
			e.Sensitive = ""
		}
	}
	if e.Sensitive != "" && len(e.Categories) == 0 {
		cn := entry.CategoryOf(e.Sensitive)
		if (isWork && !slices.Contains(validPayloadCats, cn)) ||
			(cn == entry.CatRelationships && isFiction) ||
			(cn == entry.CatHealth && isAPIQuota) ||
			(cn == entry.CatLegalID && isLegalFP) {
			e.Sensitive = ""
			changed = true
		}
	}
	return changed
}

// ---------- Phase 2: Optional Two-Tier Seed Import + Initial Ledger Mapping ----------

// offlineSeedSensitivityModel satisfies ImportSeeds's model sensitivity check deterministically with 0 external calls
// when migrate-v05 runs with -skip-llm or without a configured model; Payload-First seedCats still tags sensitive items.
type offlineSeedSensitivityModel struct{}

func (offlineSeedSensitivityModel) Complete(_ context.Context, _ model.Request) (model.Response, error) {
	return model.Response{Text: `{"items":[]}`}, nil
}

func runMigrateV05Phase2(
	ctx context.Context,
	stStore *store.Store,
	workDir string,
	opts MigrateV05Options,
	today string,
	nowFn func() time.Time,
	logf func(string, ...any),
) (*ledger.State, MigrateV05Phase2Report, error) {
	var rep MigrateV05Phase2Report

	// 2.1 Optional two-tier seed import.
	if strings.TrimSpace(opts.SeedPath) != "" {
		raw, err := os.ReadFile(opts.SeedPath)
		if err != nil {
			return nil, rep, fmt.Errorf("read seed %s: %w", opts.SeedPath, err)
		}
		sf, err := curate.ParseSeeds(raw)
		if err != nil {
			return nil, rep, err
		}
		var seedModel model.Model = offlineSeedSensitivityModel{}
		if !opts.SkipLLM && opts.Model != nil {
			seedModel = opts.Model
		}
		c := &curate.Curator{
			St:    stStore,
			Model: seedModel,
			Cfg:   curate.Defaults(),
			Loc:   time.Local,
			Lang:  opts.Lang,
			Now:   nowFn,
			Logf:  logf,
		}
		sr, err := c.ImportSeeds(ctx, sf, true, 0)
		if err != nil {
			return nil, rep, fmt.Errorf("import seeds: %w", err)
		}
		rep.SeedSource = sr.Source
		rep.SeedNew = sr.New
		rep.SeedMerged = sr.Merged
		rep.SeedUpdated = sr.Updated
		rep.SeedSame = sr.Same
		if len(sr.Skipped) > 0 {
			rep.SeedSkipped = sr.Skipped
		}
	}

	// 2.2 Load ledger-state.json (with any absorbed seeds) and run initial ledger.Map.
	ls, err := ledger.LoadState(workDir)
	if err != nil {
		return nil, rep, fmt.Errorf("load ledger: %w", err)
	}
	var mapModel model.Model
	if !opts.SkipLLM && opts.Model != nil {
		mapModel = opts.Model
	}
	mres, err := ledger.Map(ctx, stStore.S, ls, ledger.MapOptions{
		Model:   mapModel,
		Tier:    model.Medium,
		Lang:    opts.Lang,
		Now:     nowFn,
		AsOfDay: today,
		Logf:    logf,
	})
	if err != nil {
		return ls, rep, fmt.Errorf("ledger.Map: %w", err)
	}
	if mres != nil {
		rep.LedgerCreated = mres.Created
		rep.LedgerMatched = mres.Attached
		rep.LedgerMerged = mres.Merged
		rep.LedgerCompacted = mres.Compacted
	}
	if err := ledger.SaveState(workDir, ls); err != nil {
		return ls, rep, fmt.Errorf("save ledger: %w", err)
	}
	hard, active, _, _, _ := ledgerCounts(ls)
	var totalLive, guardrails int
	for _, r := range ls.Rules {
		if r == nil || r.MergedInto != "" || r.Status == ledger.StatusRetired {
			continue
		}
		totalLive++
		if r.Kind == ledger.KindGuardrail && r.Status.StandingEligible() {
			guardrails++
		}
	}
	rep.LedgerTotal = totalLive
	rep.LedgerHard = hard
	rep.LedgerActive = active
	rep.LedgerGuardrail = guardrails
	return ls, rep, nil
}

// ---------- Phase 3: Build portrait.json, repair profile-summary.json, sync Focus summaries ----------

func runMigrateV05Phase3(
	ctx context.Context,
	st *store.State,
	ls *ledger.State,
	workDir string,
	opts MigrateV05Options,
	today string,
	focusLimit int,
	nowFn func() time.Time,
	logf func(string, ...any),
) (MigrateV05Phase3Report, error) {
	var rep MigrateV05Phase3Report
	skipModel := opts.SkipLLM || opts.Model == nil

	// 3.1 Build and persist portrait.json inside workDir.
	pt, err := portrait.Refresh(ctx, st, workDir, portrait.RefreshOptions{
		Model:       opts.Model,
		Tier:        model.Medium,
		Lang:        opts.Lang,
		DataThrough: today,
		LedgerItems: ls.ExportResident(),
		Now:         nowFn,
		Logf:        logf,
		SkipModel:   skipModel,
		Force:       true,
	})
	if err != nil {
		return rep, fmt.Errorf("portrait refresh: %w", err)
	}
	if pt != nil {
		rep.PortraitMode = pt.Mode
		rep.PortraitConfirmed = pt.ConfirmedCount
		rep.PortraitGuardrails = pt.GuardrailCount
		rep.PortraitProposed = pt.ProposedCount
		rep.PortraitSensitive = pt.SensitiveCount
		rep.BioPreview = short(pt.BioOverview, 120)
	}

	// 3.2 Repair profile-summary.json with real Day and cleaned state/overview.
	var provider profile.InputProvider
	if ovH, oerr := overview.Open(workDir); oerr == nil && ovH != nil {
		provider = overview.OverviewBackedProvider{Snapshot: ovH.Snapshot}
	}
	profTime := nowFn()
	if t, perr := time.Parse("2006-01-02", today); perr == nil {
		profTime = t
	}
	prof, err := profile.Refresh(ctx, st, workDir, profile.Options{
		Provider:  provider,
		Model:     opts.Model,
		Tier:      model.Small,
		Lang:      opts.Lang,
		Now:       func() time.Time { return profTime },
		Logf:      logf,
		SkipModel: skipModel,
		Force:     true,
	})
	if err != nil {
		return rep, fmt.Errorf("profile refresh: %w", err)
	}
	if prof != nil {
		rep.ProfileDay = prof.Day
		rep.ProfileCovered = prof.CoveredCount
	}

	// 3.3 Compute Focus people dual-channel summaries.
	pp := exportPersonPortraitsFromStateWithClaims(st, today, focusLimit, opts.Lang, true, sharedClaimsInput{}, nil)
	rep.FocusExported = len(pp)
	for i, p := range pp {
		if i >= 10 {
			break
		}
		rep.FocusSamples = append(rep.FocusSamples, fmt.Sprintf("%s (%s): %s", p.Name, p.Person, short(p.PortraitSummary, 60)))
	}
	return rep, nil
}
