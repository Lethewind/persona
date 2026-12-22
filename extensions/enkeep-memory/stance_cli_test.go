package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
)

type synthStanceCLIModel struct {
	calls int
}

func (m *synthStanceCLIModel) Complete(_ context.Context, _ model.Request) (model.Response, error) {
	m.calls++
	return model.Response{
		Text:  `{"candidates":[]}`,
		Model: "gemini-2.5-flash",
	}, nil
}

func TestStanceStatusCLI_EffectiveMemoryYieldMiB(t *testing.T) {
	t.Setenv(memguard.EnvMemoryLimitMiB, "320")
	t.Setenv(memguard.EnvStanceMemoryYieldMiB, "")
	dir := t.TempDir()

	var buf bytes.Buffer
	if err := runStanceStatusCommand([]string{"-state", dir}, &buf); err != nil {
		t.Fatalf("runStanceStatusCommand: %v", err)
	}
	var rep struct {
		EffectiveMemoryYieldMiB int    `json:"effective_memory_yield_mib"`
		StanceLayer             string `json:"stance_layer"`
	}
	if err := json.Unmarshal(buf.Bytes(), &rep); err != nil {
		t.Fatalf("decode stance-status JSON: %v", err)
	}
	if rep.StanceLayer != "off" {
		t.Errorf("default stance_layer = %q, want off", rep.StanceLayer)
	}
	if rep.EffectiveMemoryYieldMiB != 336 {
		t.Errorf("effective_memory_yield_mib = %d, want 336 under 320 MiB soft limit", rep.EffectiveMemoryYieldMiB)
	}

	t.Setenv(memguard.EnvStanceMemoryYieldMiB, "260")
	buf.Reset()
	if err := runStanceStatusCommand([]string{"-state", dir}, &buf); err != nil {
		t.Fatalf("runStanceStatusCommand with env override: %v", err)
	}
	if err := json.Unmarshal(buf.Bytes(), &rep); err != nil {
		t.Fatalf("decode stance-status override JSON: %v", err)
	}
	if rep.EffectiveMemoryYieldMiB != 260 {
		t.Errorf("effective_memory_yield_mib with override = %d, want 260", rep.EffectiveMemoryYieldMiB)
	}
}

func TestStanceBackfillCLI_MemoryYieldFlagValidationAndAdaptiveDefault(t *testing.T) {
	t.Setenv(memguard.EnvMemoryLimitMiB, "320")
	t.Setenv(memguard.EnvStanceMemoryYieldMiB, "")

	dir := t.TempDir()
	unitsPath := filepath.Join(dir, "units.json")
	units := []stance.Unit{
		{
			Source:           "docs",
			Ref:              "docs/synth-cli-1",
			Day:              "2026-12-15",
			Body:             "Always verify schema compatibility before deployment.",
			HasSummaryOrBody: true,
			SpeakerStatus:    stance.SpeakerVerifiedSelf,
			SpeakerVerified:  true,
		},
	}
	raw, err := json.Marshal(units)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unitsPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// Negative and below-floor non-zero values must be rejected.
	for _, bad := range []string{"-1", "64", "127"} {
		err := runStanceBackfillCommand([]string{
			"-state", dir,
			"-units", unitsPath,
			"-days", "0",
			"-dry-run",
			"-memory-yield-mib", bad,
		}, &synthStanceCLIModel{}, nil)
		if err == nil {
			t.Errorf("-memory-yield-mib=%s must fail validation", bad)
		}
	}

	// Default (0 = adaptive) and explicit >= 128 values (including high -race
	// thresholds such as 16384) are accepted cleanly.
	for _, tc := range []struct {
		args          []string
		requireCalled bool
	}{
		{[]string{"-state", dir, "-units", unitsPath, "-days", "0", "-dry-run"}, false},
		{[]string{"-state", dir, "-units", unitsPath, "-days", "0", "-dry-run", "-memory-yield-mib", "0"}, false},
		{[]string{"-state", dir, "-units", unitsPath, "-days", "0", "-dry-run", "-memory-yield-mib", "16384"}, true},
	} {
		mdl := &synthStanceCLIModel{}
		var out bytes.Buffer
		if err := runStanceBackfillCommand(tc.args, mdl, &out); err != nil {
			t.Fatalf("runStanceBackfillCommand(%v) failed: %v", tc.args, err)
		}
		if tc.requireCalled && mdl.calls != 1 {
			t.Errorf("runStanceBackfillCommand(%v) model calls = %d, want 1", tc.args, mdl.calls)
		}
	}
}
