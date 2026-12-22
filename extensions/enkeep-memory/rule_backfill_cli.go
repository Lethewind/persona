package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

// ruleBackfillCmd runs the one-off offline rule/entry metadata backfill. The default is a
// read-only preview; -apply is required to write state, ledger, backups, and the meta cache.
func ruleBackfillCmd(args []string) error {
	return runRuleBackfillCommand(args, os.Stdout)
}

func runRuleBackfillCommand(args []string, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	fs := flag.NewFlagSet("backfill-rule-meta", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state", "", "state directory holding state.json and ledger-state.json")
	dirAlias := fs.String("dir", "", "alias for -state")
	dryRun := fs.Bool("dry-run", false, "preview without writing state, ledger, backups, or cache")
	dryAlias := fs.Bool("dry", false, "alias for -dry-run")
	apply := fs.Bool("apply", false, "persist changes; without this flag the command stays in preview mode")
	writeAlias := fs.Bool("write", false, "alias for -apply")
	batchSize := fs.Int("batch-size", 25, "objects per model batch (default 25)")
	limit := fs.Int("limit", 0, "maximum pending objects to process after cache filtering (0: all)")
	effort := fs.String("effort", "minimal", "reasoning effort for compatible candidate-chain models")
	cachePath := fs.String("cache", "", "content-hash checkpoint file (default <state>/backfill-rule-meta-cache.json)")
	lang := fs.String("lang", "zh-Hans", "language for generated situation and compact wording")
	asJSON := fs.Bool("json", false, "emit a content-free JSON summary")
	modelCmd := fs.String("model-cmd", "claude", "offline model command line")
	modelName := fs.String("model", "", "model name for the offline command line (empty: deterministic/cache-only)")
	modelDir := fs.String("model-dir", "", "file-answer model directory instead of a command line")
	usePi := fs.Bool("pi", false, "use the pi coding-agent model connection")
	provider := fs.String("provider", "", "provider passed to -pi")
	modelCache := fs.String("model-cache", "", "offline answer cache directory (default <state>/model-cache when applying)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		*stateDir = *dirAlias
	}
	if *stateDir == "" {
		return errors.New("-state is required")
	}
	if *limit < 0 {
		return errors.New("-limit must be >= 0")
	}

	willWrite := (*apply || *writeAlias) && !*dryRun && !*dryAlias
	opts := curate.RuleBackfillOptions{
		StateDir:  *stateDir,
		Effort:    *effort,
		BatchSize: *batchSize,
		Limit:     *limit,
		Lang:      *lang,
		DryRun:    !willWrite,
		CachePath: *cachePath,
	}
	answerCacheDir := *modelCache
	if !willWrite {
		// A preview must not populate the model answer cache either.
		answerCacheDir = ""
	} else if answerCacheDir == "" {
		answerCacheDir = filepath.Join(*stateDir, "model-cache")
	}

	if *modelDir != "" {
		if willWrite {
			opts.Model = model.File{Dir: *modelDir}
		} else {
			// model.File writes missing request files; a preview may only read existing answers.
			opts.Model = ruleBackfillReadOnlyFileModel{dir: *modelDir}
		}
	} else if *usePi {
		opts.Model = model.Pi{
			Provider: *provider,
			Models:   map[model.Tier]string{model.Small: *modelName, model.Medium: *modelName},
			Thinking: strings.TrimSpace(*effort),
			CacheDir: answerCacheDir,
			Limit:    model.Shared(),
		}
	} else if *modelName != "" {
		opts.Model = model.CLI{
			Command:  *modelCmd,
			Models:   map[model.Tier]string{model.Small: *modelName, model.Medium: *modelName},
			Effort:   ruleBackfillCLIEffort(*modelCmd, *effort),
			CacheDir: answerCacheDir,
			Limit:    model.Shared(),
		}
	}

	rep, err := curate.RunRuleBackfill(context.Background(), opts)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		return enc.Encode(rep)
	}
	fmt.Fprintf(out, "rule-meta backfill: mode=%s rules=%d/%d entries=%d/%d selected=%d updated_rules=%d updated_entries=%d situations=%d tags=%d compacts=%d batches=%d calls=%d cache_hits=%d cache_misses=%d hit_rate=%.1f%% unreadable=%d refused=%d failed=%d missing=%d backups=%d elapsed_ms=%d\n",
		rep.Mode, rep.RulesSeen, rep.RulesEligible, rep.EntriesSeen, rep.EntriesEligible,
		rep.Selected, rep.UpdatedRules, rep.UpdatedEntries, rep.SituationsFilled,
		rep.ScenarioTagsFilled, rep.CompactsFilled, rep.Batches, rep.ModelCalls,
		rep.CacheHits, rep.CacheMisses, rep.CacheHitRate*100, rep.UnreadableBatches,
		rep.RefusedBatches, rep.FailedBatches, rep.MissingResults, rep.StateBackups,
		rep.ElapsedMS)
	return nil
}

// ruleBackfillCLIEffort maps protocol-level minimal to claude's lowest supported CLI level.
// Other commands keep the value unchanged because their own supported set may differ.
func ruleBackfillCLIEffort(command, effort string) string {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort != "minimal" {
		return effort
	}
	base := strings.ToLower(filepath.Base(strings.TrimSpace(command)))
	if base == "" || base == "claude" {
		return "low"
	}
	return effort
}

// ruleBackfillReadOnlyFileModel reads pre-generated answers and never writes request files.
// It keeps -model-dir previews strictly read-only.
type ruleBackfillReadOnlyFileModel struct {
	dir string
}

func (m ruleBackfillReadOnlyFileModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	raw, err := os.ReadFile(filepath.Join(m.dir, "answers", model.FileKey(r)+".json"))
	if err != nil {
		return model.Response{}, err
	}
	return model.Response{Text: string(raw), Model: "file"}, nil
}
