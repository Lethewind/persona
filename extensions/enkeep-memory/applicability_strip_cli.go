package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type applicabilityStripOpts struct {
	StateDir string
	Apply    bool
	DryRun   bool
}

// applicabilityStripCmd: enkeep-memory applicability-strip-import -state <state dir> [-apply]
//
// Previews (default) or atomically strips every line carrying origin="import"
// together with any revoke_applicability lines that transitively point at
// stripped events, preserving kept lines byte-for-byte. Preferred rollback path
// before downgrading to versions that reject the origin field.
func applicabilityStripCmd(args []string) error {
	fs := flag.NewFlagSet("applicability-strip-import", flag.ContinueOnError)
	var o applicabilityStripOpts
	fs.StringVar(&o.StateDir, "state", "", "extension data directory containing applicability-corrections.jsonl")
	fs.BoolVar(&o.Apply, "apply", false, "atomically rewrite applicability-corrections.jsonl (default: read-only preview)")
	fs.BoolVar(&o.DryRun, "dry-run", false, "read-only preview (default; cannot be combined with -apply)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rep, err := runApplicabilityStrip(o)
	if rep != nil {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		_ = enc.Encode(rep)
	}
	return err
}

func runApplicabilityStrip(o applicabilityStripOpts) (*store.ApplicabilityStripReport, error) {
	dir := strings.TrimSpace(o.StateDir)
	if dir == "" {
		return nil, errors.New("-state is required")
	}
	if o.Apply && o.DryRun {
		return nil, errors.New("pass either -apply or -dry-run, not both")
	}
	rep, err := store.StripImportedApplicabilityCorrections(dir, o.Apply)
	if err != nil {
		return rep, fmt.Errorf("strip imported applicability corrections: %w", err)
	}
	return rep, nil
}
