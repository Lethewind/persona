package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/analogy"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
)

// StanceV2StatusReport is the lock-free, read-only, content-free status
// report emitted by `enkeep-memory stancev2-status`.
type StanceV2StatusReport struct {
	StanceV2Mode            string                 `json:"stance_v2_mode"`
	ConfigSource            string                 `json:"config_source"`
	EffectiveMemoryYieldMiB int                    `json:"effective_memory_yield_mib"`
	StanceV2                StanceV2StoreStatus    `json:"stance_v2"`
	Analogy                 analogy.StoreStatus    `json:"analogy"`
	RecentDailyMetrics      []stancev2.DailyMetric `json:"recent_daily_metrics"`
}

// StanceV2StoreStatus summarizes <dataDir>/stance-shadow-v2/ without locking.
type StanceV2StoreStatus struct {
	DirExists           bool                     `json:"dir_exists"`
	EventsFileBytes     int64                    `json:"events_file_bytes"`
	PositionsFileBytes  int64                    `json:"positions_file_bytes"`
	ProcessedRefsBytes  int64                    `json:"processed_refs_bytes"`
	MetricsDailyBytes   int64                    `json:"metrics_daily_bytes"`
	ArchiveFilesCount   int                      `json:"archive_files_count"`
	EventsTotal         int                      `json:"events_total"`
	ProcessedRefsTotal  int                      `json:"processed_refs_total"`
	PendingForgetsCount int                      `json:"pending_forgets_count"`
	Positions           stancev2.PositionSummary `json:"positions"`
}

// StanceV2AuditCounts records how many artifacts were verified during audit.
type StanceV2AuditCounts struct {
	EventsChecked    int `json:"events_checked"`
	PositionsChecked int `json:"positions_checked"`
	MetricsChecked   int `json:"metrics_checked"`
	FramesChecked    int `json:"frames_checked"`
	RulersChecked    int `json:"rulers_checked"`
}

// StanceV2AuditReport is the lock-free, read-only invariant report emitted by
// `enkeep-memory stancev2-audit`.
type StanceV2AuditReport struct {
	OK       bool                   `json:"ok"`
	Strict   bool                   `json:"strict"`
	Checked  StanceV2AuditCounts    `json:"checked"`
	Findings []analogy.AuditFinding `json:"findings"`
}

func stanceV2StatusCmd(args []string) error {
	return runStanceV2StatusCommand(args, os.Stdout)
}

func stanceV2AuditCmd(args []string) error {
	return runStanceV2AuditCommand(args, os.Stdout)
}

func stanceV2TensionBriefCmd(args []string) error {
	return runStanceV2TensionBriefCommand(args, os.Stdout)
}

func stanceV2ReportCmd(args []string) error {
	return runStanceV2ReportCommand(args, os.Stdout)
}

func runStanceV2StatusCommand(args []string, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	fs := flag.NewFlagSet("stancev2-status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dataDir := fs.String("data-dir", "", "extension data directory holding stance-shadow-v2/ and analogy/")
	stateAlias := fs.String("state", "", "alias for -data-dir")
	dirAlias := fs.String("dir", "", "alias for -data-dir")
	configPath := fs.String("config", "", "optional extension config JSON file")
	asJSON := fs.Bool("json", true, "emit structured JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir := resolveDataDirFlag(*dataDir, *stateAlias, *dirAlias)
	if dir == "" {
		return errors.New("--data-dir (or -state) is required")
	}

	cfg := curate.Defaults()
	cfgSource := "shipped_defaults"
	if p := strings.TrimSpace(*configPath); p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("read config %s: %w", p, err)
		}
		parsed, err := curate.ParseConfig(raw)
		if err != nil {
			return fmt.Errorf("parse config: %w", err)
		}
		cfg = parsed
		cfgSource = "config_file"
	}

	sv2Status, err := loadStanceV2StatusReadOnly(dir)
	if err != nil {
		return err
	}
	anStatus, err := analogy.LoadStatusReadOnly(dir)
	if err != nil {
		return err
	}
	metrics, err := loadStanceV2DailyMetricsReadOnly(dir, 7)
	if err != nil {
		return err
	}
	if metrics == nil {
		metrics = []stancev2.DailyMetric{}
	}

	rep := StanceV2StatusReport{
		StanceV2Mode:            cfg.EffectiveStanceV2Mode(),
		ConfigSource:            cfgSource,
		EffectiveMemoryYieldMiB: int(memguard.ResolveYieldThreshold(memguard.YieldProfileStance, 0)),
		StanceV2:                sv2Status,
		Analogy:                 anStatus,
		RecentDailyMetrics:      metrics,
	}

	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	_, err = fmt.Fprintf(out,
		"stance_v2_mode=%s events=%d positions=%d (held=%d contested=%d archived_contested=%d) frames=%d (active=%d) rulers=%d (active=%d/%dB)\n",
		rep.StanceV2Mode,
		rep.StanceV2.EventsTotal,
		rep.StanceV2.Positions.Total,
		rep.StanceV2.Positions.Held,
		rep.StanceV2.Positions.Contested,
		rep.StanceV2.Positions.ArchivedContested,
		rep.Analogy.Frames.Total,
		rep.Analogy.Frames.Active,
		rep.Analogy.Rulers.Total,
		rep.Analogy.Rulers.Active,
		rep.Analogy.Rulers.ActiveBytes,
	)
	return err
}

func runStanceV2AuditCommand(args []string, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	fs := flag.NewFlagSet("stancev2-audit", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dataDir := fs.String("data-dir", "", "extension data directory holding stance-shadow-v2/ and analogy/")
	stateAlias := fs.String("state", "", "alias for -data-dir")
	dirAlias := fs.String("dir", "", "alias for -data-dir")
	strict := fs.Bool("strict", true, "return non-zero error when audit finds invariant violations")
	asJSON := fs.Bool("json", true, "emit structured JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir := resolveDataDirFlag(*dataDir, *stateAlias, *dirAlias)
	if dir == "" {
		return errors.New("--data-dir (or -state) is required")
	}

	rep, err := auditStanceV2AndAnalogyReadOnly(dir, *strict)
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(out, "ok=%v findings=%d events=%d positions=%d frames=%d rulers=%d\n",
			rep.OK, len(rep.Findings),
			rep.Checked.EventsChecked, rep.Checked.PositionsChecked,
			rep.Checked.FramesChecked, rep.Checked.RulersChecked); err != nil {
			return err
		}
		for _, f := range rep.Findings {
			if _, err := fmt.Fprintf(out, "  [%s] %s (%s): %s\n", f.Layer, f.Code, f.Target, f.Detail); err != nil {
				return err
			}
		}
	}

	if *strict && !rep.OK {
		return fmt.Errorf("stancev2-audit failed with %d finding(s)", len(rep.Findings))
	}
	return nil
}

func resolveDataDirFlag(dataDir, stateAlias, dirAlias string) string {
	for _, cand := range []string{dataDir, stateAlias, dirAlias} {
		if trimmed := strings.TrimSpace(cand); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func loadStanceV2StatusReadOnly(dataDir string) (StanceV2StoreStatus, error) {
	var st StanceV2StoreStatus
	sub := stancev2.StoreDir(dataDir)
	if sub == "" {
		return st, nil
	}
	if _, err := os.Stat(sub); err == nil {
		st.DirExists = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return st, err
	}

	st.EventsFileBytes = statFileSize(stancev2.EventsPath(dataDir))
	st.PositionsFileBytes = statFileSize(stancev2.PositionsPath(dataDir))
	st.ProcessedRefsBytes = statFileSize(stancev2.ProcessedRefsPath(dataDir))
	st.MetricsDailyBytes = statFileSize(stancev2.MetricsDailyPath(dataDir))

	if entries, err := os.ReadDir(stancev2.ArchivePath(dataDir)); err == nil {
		for _, de := range entries {
			if !de.IsDir() && strings.HasPrefix(de.Name(), "events-") && strings.HasSuffix(de.Name(), ".jsonl.gz") {
				st.ArchiveFilesCount++
			}
		}
	}

	events, _, err := stancev2.LoadEventsReadOnly(dataDir)
	if err != nil {
		return st, err
	}
	st.EventsTotal = len(events)

	posSnap, err := stancev2.LoadPositions(dataDir)
	if err != nil {
		return st, err
	}
	st.Positions = stancev2.SummarizePositions(posSnap.Positions)
	st.PendingForgetsCount = len(posSnap.PendingForgets)

	proc, err := stancev2.LoadProcessedRefs(dataDir)
	if err != nil {
		return st, err
	}
	st.ProcessedRefsTotal = len(proc.Refs)
	return st, nil
}

func loadStanceV2DailyMetricsReadOnly(dataDir string, limitDays int) ([]stancev2.DailyMetric, error) {
	path := stancev2.MetricsDailyPath(dataDir)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var all []stancev2.DailyMetric
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m stancev2.DailyMetric
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			continue
		}
		all = append(all, m)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if limitDays > 0 && len(all) > limitDays {
		all = all[len(all)-limitDays:]
	}
	return all, nil
}

// auditStanceV2AndAnalogyReadOnly checks all redline invariants across both
// <dataDir>/stance-shadow-v2/ and <dataDir>/analogy/ without locking or writing.
func auditStanceV2AndAnalogyReadOnly(dataDir string, strict bool) (StanceV2AuditReport, error) {
	findings := []analogy.AuditFinding{}
	addSV2 := func(code, target, detail string) {
		findings = append(findings, analogy.AuditFinding{
			Layer:  "stance_v2",
			Code:   code,
			Target: target,
			Detail: detail,
		})
	}

	events, tornEvents, err := stancev2.LoadEventsReadOnly(dataDir)
	if err != nil {
		return StanceV2AuditReport{}, err
	}
	if tornEvents {
		addSV2("corrupt_event_stream", stancev2.EventsFile, "events.jsonl contains a torn tail or corrupt line")
	}

	// Verify any stance-shadow-v2 quarantine files are strictly metadata-only.
	if matches, gerr := filepath.Glob(filepath.Join(stancev2.StoreDir(dataDir), "events.corrupt-*.jsonl")); gerr == nil {
		sort.Strings(matches)
		for _, fp := range matches {
			if !analogy.IsMetadataOnlyQuarantineFile(fp) {
				addSV2("raw_quarantine_leak", filepath.Base(fp), "quarantine file contains non-metadata fields or raw content")
			}
		}
	}

	posSnap, err := stancev2.LoadPositions(dataDir)
	if err != nil {
		return StanceV2AuditReport{}, err
	}

	// Track explicit supersede events per target position ID.
	validSupersedeTargets := make(map[string]bool)
	for _, ev := range events {
		// Redline 1: zero other-speaker lines attributed to owner.
		if strings.EqualFold(ev.EpistemicAuth, stancev2.AuthVerifiedSelf) {
			if strings.TrimSpace(ev.ReactionQuote) == "" {
				addSV2("other_speaker_attributed", ev.EventID, "verified_self event is missing reaction_quote")
			}
		}
		if ev.Stimulus != nil {
			if strings.EqualFold(strings.TrimSpace(ev.Stimulus.SpeakerRole), "owner") {
				addSV2("other_speaker_attributed", ev.EventID, "stimulus speaker_role must never be owner")
			}
			if strings.TrimSpace(ev.ReactionQuote) != "" &&
				strings.EqualFold(strings.TrimSpace(ev.ReactionQuote), strings.TrimSpace(ev.Stimulus.Quote)) {
				addSV2("other_speaker_attributed", ev.EventID, "reaction_quote duplicates stimulus quote verbatim")
			}
		}

		// Redline 2: explicit supersede events MUST satisfy one of the 3 allowed paths.
		if strings.EqualFold(ev.LinkerRelation, stancev2.RelExplicitSupersede) ||
			strings.EqualFold(ev.Kind, stancev2.EventKindSupersedeConfirmed) {
			targetID := strings.TrimSpace(ev.LinkedPositionID)
			if targetID == "" {
				targetID = strings.TrimSpace(ev.ExplicitTargetID)
			}
			target := posSnap.Positions[targetID]
			if target == nil && targetID != "" {
				target = &stancev2.Position{
					PositionID:  targetID,
					Topic:       ev.Topic,
					Proposition: ev.Proposition,
					Projects:    ev.Projects,
				}
			}
			if !stancev2.IsExplicitSupersedeAllowed(ev, target) {
				addSV2("silent_supersede", ev.EventID, fmt.Sprintf("explicit_supersede event lacks allowed explicit path (basis=%q)", ev.SupersedeBasis))
			} else if targetID != "" {
				validSupersedeTargets[targetID] = true
			}
		}
	}

	// Inspect positions.json in deterministic ID order.
	posIDs := make([]string, 0, len(posSnap.Positions))
	for id := range posSnap.Positions {
		posIDs = append(posIDs, id)
	}
	sort.Strings(posIDs)
	for _, id := range posIDs {
		pos := posSnap.Positions[id]
		if pos == nil {
			continue
		}
		// Redline 2: every superseded position MUST have an explicit supersede event.
		if strings.EqualFold(pos.Status, stancev2.PosSuperseded) {
			if !validSupersedeTargets[pos.PositionID] {
				addSV2("silent_supersede", pos.PositionID, "superseded position has no verified explicit supersede event")
			}
		}
		// Redline 3: exploring / open / unverified positions MUST NEVER be held.
		if strings.EqualFold(pos.Status, stancev2.PosHeld) {
			if !strings.EqualFold(pos.EpistemicAuth, stancev2.AuthVerifiedSelf) {
				addSV2("exploring_promoted_to_held", pos.PositionID, fmt.Sprintf("held position has non-verified epistemic_auth=%q", pos.EpistemicAuth))
			}
			c := strings.ToLower(strings.TrimSpace(pos.Commitment))
			if c != stancev2.CommitHardDecision && c != stancev2.CommitConditional {
				addSV2("exploring_promoted_to_held", pos.PositionID, fmt.Sprintf("held position has non-decision commitment=%q", pos.Commitment))
			}
		}
	}

	// Check daily metrics for any forbidden/GPT model invocations.
	metrics, err := loadStanceV2DailyMetricsReadOnly(dataDir, 0)
	if err != nil {
		return StanceV2AuditReport{}, err
	}
	for _, m := range metrics {
		for modelID, calls := range m.ModelCallsByID {
			if calls > 0 && !stance.IsAllowedStanceModel(modelID) {
				addSV2("forbidden_gpt_model_used", m.Day, fmt.Sprintf("disallowed model %q recorded %d call(s)", modelID, calls))
			}
		}
	}

	// Check metrics-daily.jsonl raw parse cleanliness (non-empty unparseable lines).
	if rawMetrics, rerr := os.ReadFile(stancev2.MetricsDailyPath(dataDir)); rerr == nil {
		for idx, line := range bytes.Split(rawMetrics, []byte{'\n'}) {
			t := bytes.TrimSpace(line)
			if len(t) == 0 {
				continue
			}
			var tmp stancev2.DailyMetric
			if uerr := json.Unmarshal(t, &tmp); uerr != nil {
				addSV2("corrupt_metrics_stream", fmt.Sprintf("%s:%d", stancev2.MetricsDailyFile, idx+1), "unparseable daily metric line")
			}
		}
	}

	// Audit analogy layer (domain hard wall, Frame guards, Ruler admission & caps, corruption).
	anFindings, framesChecked, rulersChecked, err := analogy.AuditReadOnly(dataDir, posSnap.Positions)
	if err != nil {
		return StanceV2AuditReport{}, err
	}
	findings = append(findings, anFindings...)

	return StanceV2AuditReport{
		OK:     len(findings) == 0,
		Strict: strict,
		Checked: StanceV2AuditCounts{
			EventsChecked:    len(events),
			PositionsChecked: len(posSnap.Positions),
			MetricsChecked:   len(metrics),
			FramesChecked:    framesChecked,
			RulersChecked:    rulersChecked,
		},
		Findings: findings,
	}, nil
}

func runStanceV2TensionBriefCommand(args []string, out io.Writer) error {
	return runStanceV2TensionBriefCommandWithModel(args, nil, nil, nil, out)
}

func runStanceV2TensionBriefCommandWithModel(
	args []string,
	mdl model.Model,
	rt *model.Route,
	nowFn func() time.Time,
	out io.Writer,
) error {
	if out == nil {
		out = io.Discard
	}
	fs := flag.NewFlagSet("stancev2-tension-brief", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dataDir := fs.String("data-dir", "", "extension data directory holding stance-shadow-v2/ and analogy/")
	stateAlias := fs.String("state", "", "alias for -data-dir")
	dirAlias := fs.String("dir", "", "alias for -data-dir")
	inputPath := fs.String("input", "", "path to JSON request file matching MemoryTensionBriefParams")
	configPath := fs.String("config", "", "optional extension config JSON file")
	dryRun := fs.Bool("dry-run", true, "strictly read-only inspection (do not write analogy-trace.jsonl)")
	asJSON := fs.Bool("json", true, "emit structured JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir := resolveDataDirFlag(*dataDir, *stateAlias, *dirAlias)
	if dir == "" {
		return errors.New("--data-dir (or -state) is required")
	}
	inFile := strings.TrimSpace(*inputPath)
	if inFile == "" {
		return errors.New("-input REQ.json is required")
	}
	rawReq, err := os.ReadFile(inFile)
	if err != nil {
		return fmt.Errorf("read input %s: %w", inFile, err)
	}
	var req analogy.TensionBriefRequest
	if err := strictDecode(rawReq, &req); err != nil {
		return fmt.Errorf("decode input %s: %w", inFile, err)
	}
	if strings.TrimSpace(req.Contribution) == "" {
		req.Contribution = memorySourceID
	}
	if err := analogy.ValidateAndNormalizeTensionBriefRequest(&req); err != nil {
		return err
	}

	cfg := curate.Defaults()
	if p := strings.TrimSpace(*configPath); p != "" {
		rawCfg, rerr := os.ReadFile(p)
		if rerr != nil {
			return fmt.Errorf("read config %s: %w", p, rerr)
		}
		parsed, perr := curate.ParseConfig(rawCfg)
		if perr != nil {
			return fmt.Errorf("parse config: %w", perr)
		}
		cfg = parsed
	}
	if rt == nil {
		rt = cfg.Route()
	}

	mode := cfg.EffectiveStanceV2Mode()
	if nowFn == nil {
		nowFn = time.Now
	}

	var res analogy.TensionBriefRunResult
	if mode == curate.StanceV2Off {
		now := nowFn().UTC()
		resp := analogy.TensionBriefResponse{
			SchemaVersion:   analogy.TensionBriefSchemaVersion,
			Mode:            curate.StanceV2Off,
			Status:          analogy.BriefStatusNoAnalogy,
			NoAnalogyReason: analogy.NoAnalogyShadowHoldout,
			TraceID:         analogy.DeterministicTraceID(now, req.SessionID, req.Domain, req.CurrentFork),
			Fork:            req.CurrentFork,
			EvidenceGaps:    analogy.BuildEvidenceGaps(req.KnownEvidenceStates),
			Analogies:       []analogy.GatedAnalogy{},
			Warnings:        []string{"stance_v2_mode_off"},
		}
		raw, aerr := analogy.AssembleTensionBrief(&resp, req.MaxBytes)
		if aerr != nil {
			return aerr
		}
		res = analogy.TensionBriefRunResult{Response: resp, RawJSON: raw}
	} else {
		res, err = analogy.RunTensionBrief(context.Background(), dir, mdl, rt, req, analogy.EngineOptions{
			Mode:            mode,
			PrivateKeywords: cfg.PrivateKeywords,
			Now:             nowFn,
			PersistTrace:    !*dryRun,
		})
		if err != nil {
			return err
		}
	}

	if res.Response.Bytes > req.MaxBytes || len(res.RawJSON) > req.MaxBytes {
		return fmt.Errorf("tension brief exceeded max_bytes=%d (got %d)", req.MaxBytes, len(res.RawJSON))
	}
	if analogy.HasForbiddenSummaryKey(res.RawJSON) {
		return errors.New("tension brief violated zero-summary invariant")
	}

	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(res.Response)
	}
	_, err = fmt.Fprintf(out, "status=%s mode=%s bytes=%d/%d analogies=%d conflicts=%d gaps=%d reason=%s\n",
		res.Response.Status, res.Response.Mode, res.Response.Bytes, req.MaxBytes,
		len(res.Response.Analogies), len(res.Response.ConflictPairs), len(res.Response.EvidenceGaps),
		res.Response.NoAnalogyReason)
	return err
}

func runStanceV2ReportCommand(args []string, out io.Writer) error {
	return runStanceV2ReportCommandAt(args, nil, out)
}

func runStanceV2ReportCommandAt(args []string, nowFn func() time.Time, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	fs := flag.NewFlagSet("stancev2-report", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dataDir := fs.String("data-dir", "", "extension data directory holding stance-shadow-v2/ and analogy/")
	stateAlias := fs.String("state", "", "alias for -data-dir")
	dirAlias := fs.String("dir", "", "alias for -data-dir")
	days := fs.Int("days", 7, "trailing report window in days")
	asJSON := fs.Bool("json", true, "emit structured JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir := resolveDataDirFlag(*dataDir, *stateAlias, *dirAlias)
	if dir == "" {
		return errors.New("--data-dir (or -state) is required")
	}
	if *days < 1 || *days > 90 {
		return errors.New("-days must be between 1 and 90")
	}
	now := time.Now().UTC()
	if nowFn != nil {
		now = nowFn().UTC()
	}

	rep, err := analogy.BuildHealthReport(dir, *days, now)
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	_, err = fmt.Fprintf(out,
		"window=%dd (%s..%s) active_days=%d events=%d frames_active=%d rulers_active=%d/%dB briefs=%d brief_max=%dB audit_ok=%v findings=%d\n",
		rep.WindowDays, rep.WindowStartDay, rep.WindowEndDay, rep.ActiveDays,
		rep.ExchangeEventsTotal, rep.ActiveFramesTotal, rep.RulersActiveCount, rep.RulersActiveBytes,
		rep.BriefCalls, rep.BriefBytesMax, rep.AuditOK, rep.AuditFindingsCount)
	return err
}

func statFileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}
