package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/rulebook"
)

func TestRulebookImportCLIDryAndApplyIdempotent(t *testing.T) {
	dir := t.TempDir()
	inputPath := filepath.Join(dir, "rules.json")
	renderPath := filepath.Join(dir, "rendered.md")

	payload := `{
  "rulebook": "demo-handbook",
  "config": {
    "slug": "demo-handbook",
    "title": "Demo Handbook",
    "groups": ["ops", "release"],
    "max_lines": 150,
    "max_bytes": 16384
  },
  "items": [
    {
      "key": "ops.smoke",
      "group": "ops",
      "text": "Run smoke checks before production cutover.",
      "priority": 90,
      "provenance_note": "12-01 policy",
      "ext_id": "import:demo-handbook:ops.smoke:v1"
    },
    {
      "key": "ops.smoke-duplicate",
      "group": "ops",
      "text": "Run smoke checks before production cutover!",
      "priority": 90
    },
    {
      "key": "release.tag",
      "group": "release",
      "text": "Tag every release commit with semantic version.",
      "priority": 70,
      "ext_id": "import:demo-handbook:release.tag:v1"
    }
  ]
}`
	if err := os.WriteFile(inputPath, []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Offline -dry run with -render-out works without a Hub connection.
	var dryOut bytes.Buffer
	dryRep, err := runRulebookImport(t.Context(), nil, rulebookImportOpts{
		Rulebook:  "demo-handbook",
		InputPath: inputPath,
		DryRun:    true,
		RenderOut: renderPath,
		SkipLLM:   true,
	}, &dryOut)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !dryRep.DryRun || dryRep.Created != 2 || dryRep.Skipped != 1 || dryRep.Failed != 0 || !dryRep.Budget.WithinBudget {
		t.Fatalf("dry report = %+v", dryRep)
	}
	// Verify JSON report was written to stdout.
	var decoded rulebook.ImportReport
	if err := json.Unmarshal(dryOut.Bytes(), &decoded); err != nil || decoded.Created != 2 {
		t.Fatalf("stdout JSON decode: %v (%s)", err, dryOut.String())
	}
	// Verify -render-out wrote deterministic Markdown preview.
	mdBytes, err := os.ReadFile(renderPath)
	if err != nil {
		t.Fatalf("read render-out: %v", err)
	}
	md := string(mdBytes)
	for _, want := range []string{"# Demo Handbook", "## ops", "Run smoke checks before production cutover.", "## release", "Tag every release commit"} {
		if !strings.Contains(md, want) {
			t.Errorf("render-out missing %q:\n%s", want, md)
		}
	}

	// 2. -apply against mock Hub writes once; repeated -apply is 100% idempotent.
	fh := newFakeRulebookHub()
	var apply1Out bytes.Buffer
	rep1, err := runRulebookImport(t.Context(), fh, rulebookImportOpts{
		Rulebook:  "demo-handbook",
		InputPath: inputPath,
		Apply:     true,
		SkipLLM:   true,
	}, &apply1Out)
	if err != nil || rep1.Created != 2 || rep1.Skipped != 1 || fh.writeCalls != 2 {
		t.Fatalf("apply 1: rep=%+v err=%v writes=%d", rep1, err, fh.writeCalls)
	}

	var apply2Out bytes.Buffer
	rep2, err := runRulebookImport(t.Context(), fh, rulebookImportOpts{
		Rulebook:  "demo-handbook",
		InputPath: inputPath,
		Apply:     true,
		SkipLLM:   true,
	}, &apply2Out)
	if err != nil || rep2.Created != 0 || rep2.Superseded != 0 || rep2.Skipped != 3 || fh.writeCalls != 2 {
		t.Fatalf("apply 2 idempotent: rep=%+v err=%v writes=%d", rep2, err, fh.writeCalls)
	}

	// 3. Bare JSON array format with -rulebook flag via rulebookImportCmd (-dry and -apply via hook).
	arrPath := filepath.Join(dir, "array-rules.json")
	arrPayload := `[{"key":"ops.audit","group":"ops","text":"Audit configuration diffs before apply.","priority":75}]`
	if err := os.WriteFile(arrPath, []byte(arrPayload), 0o644); err != nil {
		t.Fatal(err)
	}
	arrRender := filepath.Join(dir, "arr.md")
	if err := rulebookImportCmd([]string{"-rulebook", "demo-handbook", "-input", arrPath, "-dry", "-render-out", arrRender}); err != nil {
		t.Fatalf("rulebookImportCmd array -dry: %v", err)
	}
	if raw, err := os.ReadFile(arrRender); err != nil || !strings.Contains(string(raw), "Audit configuration diffs") {
		t.Fatalf("array render-out: %v %q", err, string(raw))
	}

	// Conflicting flags (-dry and -apply together) are rejected.
	if err := rulebookImportCmd([]string{"-rulebook", "demo-handbook", "-input", arrPath, "-dry", "-apply"}); err == nil {
		t.Fatal("expected error when both -dry and -apply are set")
	}

	// Hooked -apply through rulebookImportCmd.
	prevFactory := newRulebookImportClient
	newRulebookImportClient = func() hubapi.RulebookClient { return fh }
	t.Cleanup(func() { newRulebookImportClient = prevFactory })
	if err := rulebookImportCmd([]string{"-rulebook", "demo-handbook", "-input", arrPath, "-apply"}); err != nil {
		t.Fatalf("rulebookImportCmd -apply: %v", err)
	}
	if fh.writeCalls != 3 {
		t.Fatalf("expected 3 total writes after hooked -apply, got %d", fh.writeCalls)
	}
}
