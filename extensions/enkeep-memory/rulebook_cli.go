package main

import (
	"bytes"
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

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/rulebook"
)

type rulebookImportOpts struct {
	Rulebook   string
	InputPath  string
	DryRun     bool
	Apply      bool
	RenderOut  string
	HistoryOut string
	SkipLLM    bool
	MaxLines   int
	MaxBytes   int
}

// newRulebookImportClient allows host wiring or tests to supply a Hub RulebookClient to rulebookImportCmd.
var newRulebookImportClient func() hubapi.RulebookClient

func rulebookImportCmd(args []string) error {
	fs := flag.NewFlagSet("rulebook-import", flag.ContinueOnError)
	var opts rulebookImportOpts
	fs.StringVar(&opts.Rulebook, "rulebook", "", "target managed rulebook slug (overrides spec.rulebook when set)")
	fs.StringVar(&opts.InputPath, "input", "", "path to generic JSON rulebook import file")
	fs.BoolVar(&opts.DryRun, "dry", false, "preview import, dedup, budget, and rendered Markdown without writing to hub")
	fs.BoolVar(&opts.Apply, "apply", false, "apply idempotent rulebook import via hub RPC")
	fs.StringVar(&opts.RenderOut, "render-out", "", "optional file path to write rendered active Markdown preview")
	fs.StringVar(&opts.HistoryOut, "history-out", "", "optional file path to write rendered history Markdown preview")
	fs.BoolVar(&opts.SkipLLM, "skip-llm", true, "skip Tier 3 model adjudication during bulk import (deterministic Tier 1+2 only)")
	fs.IntVar(&opts.MaxLines, "max-lines", 0, "optional line budget override for offline -dry preview")
	fs.IntVar(&opts.MaxBytes, "max-bytes", 0, "optional byte budget override for offline -dry preview")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if opts.DryRun && opts.Apply {
		return errors.New("cannot specify both -dry and -apply")
	}
	if !opts.Apply {
		opts.DryRun = true
	}
	if strings.TrimSpace(opts.InputPath) == "" {
		return errors.New("-input PATH is required")
	}

	var client hubapi.RulebookClient
	if newRulebookImportClient != nil {
		client = newRulebookImportClient()
	}
	if opts.Apply && client == nil {
		// Standalone CLI mode has no stdio extension RPC channel unless wired by a host/caller.
		return errors.New("-apply requires an active Hub extension RPC channel (use -dry for offline validation/render, or invoke enkeep_rule_upsert through the hub)")
	}
	_, err := runRulebookImport(context.Background(), client, opts, os.Stdout)
	return err
}

// loadRulebookImportSpec parses a generic rulebook import file in either object form
// ({"rulebook":"...", "config":{...}, "items":[...]}) or bare array form ([{...}, ...]).
func loadRulebookImportSpec(path string) (rulebook.ImportSpec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return rulebook.ImportSpec{}, fmt.Errorf("read import file: %w", err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return rulebook.ImportSpec{}, errors.New("import file is empty")
	}
	if trimmed[0] == '[' {
		var items []rulebook.ImportItem
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return rulebook.ImportSpec{}, fmt.Errorf("decode import array: %w", err)
		}
		return rulebook.ImportSpec{Items: items}, nil
	}
	var spec rulebook.ImportSpec
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return rulebook.ImportSpec{}, fmt.Errorf("decode import spec: %w", err)
	}
	return spec, nil
}

// runRulebookImport executes a generic rulebook import against client (which may be nil for offline -dry),
// writes optional rendered Markdown previews, and prints the JSON ImportReport to stdout.
func runRulebookImport(ctx context.Context, client hubapi.RulebookClient, opts rulebookImportOpts, stdout io.Writer) (*rulebook.ImportReport, error) {
	if opts.DryRun && opts.Apply {
		return nil, errors.New("cannot specify both -dry and -apply")
	}
	dryRun := !opts.Apply
	spec, err := loadRulebookImportSpec(opts.InputPath)
	if err != nil {
		return nil, err
	}
	slug := strings.TrimSpace(opts.Rulebook)
	if slug == "" {
		slug = strings.TrimSpace(spec.Rulebook)
	}
	if !rulebook.ValidSlug(slug) {
		return nil, fmt.Errorf("valid -rulebook slug is required (got %q)", slug)
	}
	spec.Rulebook = slug
	if opts.MaxLines > 0 || opts.MaxBytes > 0 {
		if spec.Config == nil {
			spec.Config = &rulebook.Config{Slug: slug, Title: slug}
		}
		if opts.MaxLines > 0 {
			spec.Config.MaxLines = opts.MaxLines
		}
		if opts.MaxBytes > 0 {
			spec.Config.MaxBytes = opts.MaxBytes
		}
	}

	svc := rulebook.NewService(client, nil, time.Local)
	report, err := svc.Import(ctx, spec, rulebook.ImportOptions{
		Rulebook: slug,
		DryRun:   dryRun,
		SkipLLM:  opts.SkipLLM,
	})
	if err != nil {
		return nil, err
	}
	if outPath := strings.TrimSpace(opts.RenderOut); outPath != "" {
		if err := writeRulebookFileAtomic(outPath, []byte(report.Render.ActiveMarkdown)); err != nil {
			return report, fmt.Errorf("write -render-out: %w", err)
		}
	}
	if histPath := strings.TrimSpace(opts.HistoryOut); histPath != "" {
		if err := writeRulebookFileAtomic(histPath, []byte(report.Render.HistoryMarkdown)); err != nil {
			return report, fmt.Errorf("write -history-out: %w", err)
		}
	}
	if stdout != nil {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return report, err
		}
	}
	if report.Failed > 0 {
		return report, fmt.Errorf("rulebook-import completed with %d failed item(s)", report.Failed)
	}
	return report, nil
}

func writeRulebookFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".rulebook-render-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
