package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
)

func stanceBackfillCmd(args []string) error {
	return runStanceBackfillCommand(args, nil, os.Stdout)
}

func runStanceBackfillCommand(args []string, injectedModel model.Model, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	fs := flag.NewFlagSet("stance-backfill", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state", "", "state directory holding stances-state.json")
	dirAlias := fs.String("dir", "", "alias for -state")
	unitsPath := fs.String("units", "", "JSON or JSONL file containing stance.Unit records")
	kbDir := fs.String("kb", "", "local knowledge-base directory to scan when -units is omitted")
	days := fs.Int("days", stance.DefaultBackfillDays, "trailing day window when -refs is empty (0: all)")
	refsRaw := fs.String("refs", "", "comma-separated list of explicit refs to backfill")
	dryRun := fs.Bool("dry-run", false, "preview extraction without writing stances-state.json")
	dryAlias := fs.Bool("dry", false, "alias for -dry-run")
	force := fs.Bool("force", false, "re-extract refs even if their fingerprint is already recorded")
	maxConc := fs.Int("max-concurrency", history.DefaultExecConcurrency, "max concurrent model calls")
	maxRPM := fs.Int("max-rpm", history.DefaultExecRPM, "max model calls per minute")
	memYield := fs.Int64("memory-yield-mib", 0, "yield when live RSS exceeds this MiB threshold (0: adaptive from runtime memory limit; or explicit >= 128)")
	modelCmd := fs.String("model-cmd", "claude", "offline model CLI command")
	modelName := fs.String("model", "", "explicit non-GPT model id (GPT/OpenAI/o1/o3/o4/codex models are rejected)")
	modelDir := fs.String("model-dir", "", "file-answer model directory instead of a CLI command")
	usePi := fs.Bool("pi", false, "use the pi coding-agent model connection")
	provider := fs.String("provider", "", "provider passed to -pi")
	modelCache := fs.String("model-cache", "", "offline answer cache directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		*stateDir = *dirAlias
	}
	if strings.TrimSpace(*stateDir) == "" {
		return errors.New("-state is required")
	}
	if *days < 0 {
		return errors.New("-days must be >= 0")
	}
	if *memYield < 0 || (*memYield > 0 && *memYield < memguard.YieldMinMiB) {
		return fmt.Errorf("-memory-yield-mib must be 0 (adaptive) or >= %d, got %d",
			memguard.YieldMinMiB, *memYield)
	}

	isDry := *dryRun || *dryAlias
	var refs []string
	for _, r := range strings.Split(*refsRaw, ",") {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			refs = append(refs, trimmed)
		}
	}

	rt := stance.DefaultNoGPTRoute()
	if mName := strings.TrimSpace(*modelName); mName != "" {
		if !stance.IsAllowedStanceModel(mName) {
			return fmt.Errorf("%w: disallowed model %q", stance.ErrNoAllowedModel, mName)
		}
		rt = &model.Route{
			Primary:   []string{mName},
			Long:      mName,
			Short:     mName,
			LongAbove: 16000,
			Timeout:   180,
		}
	}
	if err := stance.ValidateCLIProvider(*provider); err != nil {
		return err
	}
	if strings.TrimSpace(*modelDir) == "" && !*usePi {
		if err := stance.ValidateCLIModelCmd(*modelCmd); err != nil {
			return err
		}
	}
	cleanRoute, err := stance.SanitizeNoGPTRoute(rt)
	if err != nil {
		return err
	}

	var units []stance.Unit
	if strings.TrimSpace(*unitsPath) != "" {
		units, err = loadStanceUnitsFile(*unitsPath)
		if err != nil {
			return err
		}
	} else if strings.TrimSpace(*kbDir) != "" {
		units, err = loadStanceUnitsFromKB(context.Background(), *kbDir)
		if err != nil {
			return err
		}
	} else {
		return errors.New("either -units or -kb is required")
	}

	mdl := injectedModel
	if mdl == nil {
		cacheDir := strings.TrimSpace(*modelCache)
		if isDry {
			cacheDir = ""
		} else if cacheDir == "" {
			cacheDir = filepath.Join(*stateDir, "model-cache")
		}
		if strings.TrimSpace(*modelDir) != "" {
			mdl = model.File{Dir: *modelDir}
		} else if *usePi {
			mID := strings.TrimSpace(*modelName)
			if mID == "" && len(cleanRoute.Primary) > 0 {
				mID = cleanRoute.Primary[0]
			}
			mdl = model.Pi{
				Provider: *provider,
				Models:   map[model.Tier]string{model.Small: mID, model.Medium: mID},
				CacheDir: cacheDir,
				Limit:    model.Shared(),
			}
		} else {
			mID := strings.TrimSpace(*modelName)
			if mID == "" && len(cleanRoute.Primary) > 0 {
				mID = cleanRoute.Primary[0]
			}
			mdl = model.CLI{
				Command:  *modelCmd,
				Models:   map[model.Tier]string{model.Small: mID, model.Medium: mID},
				CacheDir: cacheDir,
				Limit:    model.Shared(),
			}
		}
	}

	rep, err := stance.RunBackfill(context.Background(), *stateDir, units, mdl, stance.BackfillOptions{
		Days:           *days,
		Refs:           refs,
		DryRun:         isDry,
		Force:          *force,
		MaxConcurrency: *maxConc,
		MaxRPM:         *maxRPM,
		MemoryYieldMiB: *memYield,
		Route:          cleanRoute,
	})
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	_ = enc.Encode(rep)
	return err
}

func loadStanceUnitsFile(path string) ([]stance.Unit, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read units %s: %w", path, err)
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var units []stance.Unit
		if err := json.Unmarshal([]byte(trimmed), &units); err != nil {
			return nil, fmt.Errorf("decode units JSON array: %w", err)
		}
		return units, nil
	}
	var units []stance.Unit
	sc := bufio.NewScanner(strings.NewReader(trimmed))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var u stance.Unit
		if err := json.Unmarshal([]byte(line), &u); err != nil {
			return nil, fmt.Errorf("decode units JSONL line %d: %w", lineNo, err)
		}
		units = append(units, u)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan units JSONL: %w", err)
	}
	return units, nil
}

func loadStanceUnitsFromKB(ctx context.Context, kbDir string) ([]stance.Unit, error) {
	fix := &kbsrc.Fixture{Dir: kbDir}
	var units []stance.Unit
	for _, kind := range []string{"recordings", "docs", "meetings"} {
		entries, err := fix.List(ctx, kind)
		if err != nil {
			continue
		}
		for _, e := range entries {
			det, err := fix.Get(ctx, kind, e.ID)
			if err != nil {
				continue
			}
			var meta kbsrc.Meta
			if len(det.Meta) > 0 {
				_ = json.Unmarshal(det.Meta, &meta)
			}
			body := strings.TrimSpace(det.Summary)
			if body == "" {
				body = strings.TrimSpace(det.Recent)
			}
			if body == "" && len(det.Log) > 0 {
				body = strings.TrimSpace(strings.Join(det.Log, "\n"))
			}
			ref := kind + "/" + e.ID
			day := ""
			if !meta.LastAt.IsZero() {
				day = meta.LastAt.UTC().Format("2006-01-02")
			} else if len(meta.ModifiedAt) >= 10 {
				day = meta.ModifiedAt[:10]
			} else {
				day = time.Now().UTC().Format("2006-01-02")
			}
			// Conservative speaker status: recordings/meetings without explicit diarized owner
			// stay unverified_recap; docs owned by user (meta.Mine) are verified_self.
			spkStatus := stance.SpeakerUnverifiedRecap
			spkVerified := false
			if kind == "docs" && meta.Mine {
				spkStatus = stance.SpeakerVerifiedSelf
				spkVerified = true
			}
			srcCode := "docs"
			if kind == "recordings" {
				srcCode = "S11"
			}
			metaCopy := meta
			units = append(units, stance.Unit{
				Source:           srcCode,
				Ref:              ref,
				Day:              day,
				Title:            strings.TrimSpace(meta.Title),
				Body:             body,
				HasSummaryOrBody: body != "",
				Meta:             &metaCopy,
				SpeakerStatus:    spkStatus,
				SpeakerVerified:  spkVerified,
				OriginSpace:      strings.TrimSpace(meta.Space),
				Projects:         meta.Projects,
			})
		}
	}
	return units, nil
}

func stanceStatusCmd(args []string) error {
	return runStanceStatusCommand(args, os.Stdout)
}

func runStanceStatusCommand(args []string, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	fs := flag.NewFlagSet("stance-status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state", "", "state directory holding stances-state.json")
	dirAlias := fs.String("dir", "", "alias for -state")
	configPath := fs.String("config", "", "optional extension config JSON file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		*stateDir = *dirAlias
	}
	if strings.TrimSpace(*stateDir) == "" {
		return errors.New("-state is required")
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

	st, err := stance.Load(*stateDir)
	if err != nil {
		return err
	}
	_, _, _, exists := stance.Stat(*stateDir)
	report := struct {
		StateFileExists         bool                 `json:"state_file_exists"`
		StanceLayer             string               `json:"stance_layer"`
		ConfigSource            string               `json:"config_source"`
		EffectiveMemoryYieldMiB int                  `json:"effective_memory_yield_mib"`
		Summary                 stance.StatusSummary `json:"summary"`
	}{
		StateFileExists:         exists,
		StanceLayer:             cfg.StanceLayerMode(),
		ConfigSource:            cfgSource,
		EffectiveMemoryYieldMiB: int(memguard.ResolveYieldThreshold(memguard.YieldProfileStance, 0)),
		Summary:                 stance.Summarize(st),
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}

func stanceAuditCmd(args []string) error {
	return runStanceAuditCommand(args, os.Stdout)
}

func runStanceAuditCommand(args []string, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	fs := flag.NewFlagSet("stance-audit", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state", "", "state directory holding stances-state.json")
	dirAlias := fs.String("dir", "", "alias for -state")
	strict := fs.Bool("strict", true, "return non-zero error when audit finds invariant violations")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		*stateDir = *dirAlias
	}
	if strings.TrimSpace(*stateDir) == "" {
		return errors.New("-state is required")
	}

	st, err := stance.Load(*stateDir)
	if err != nil {
		return err
	}
	rep := stance.Audit(st)
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rep); err != nil {
		return err
	}
	if *strict && !rep.OK {
		return fmt.Errorf("stance-audit failed with %d finding(s)", len(rep.Findings))
	}
	return nil
}
