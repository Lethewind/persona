package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestDailyStatusRecordingByKindCompatAndDisplay(t *testing.T) {
	// Case 1: Checkpoint without recording_by_kind preserves legacy JSON and text output.
	dirPlain := t.TempDir()
	const dayPlain = "2026-09-14"
	cpPlain := curate.DailyCheckpointDir(dirPlain, dayPlain)
	if err := os.MkdirAll(cpPlain, 0o700); err != nil {
		t.Fatal(err)
	}
	metaPlain, _ := json.Marshal(map[string]any{
		"version":          curate.DailyCheckpointVersion,
		"day":              dayPlain,
		"stage":            curate.DailyStageS2,
		"completed_stages": []string{curate.DailyStageS1},
		"done":             2,
		"total":            5,
		"running":          false,
	})
	if err := os.WriteFile(filepath.Join(cpPlain, "meta.json"), metaPlain, 0o600); err != nil {
		t.Fatal(err)
	}
	var jsonPlain, textPlain bytes.Buffer
	if err := dailyStatusCmd([]string{"-state", dirPlain, "-json"}, &jsonPlain); err != nil {
		t.Fatalf("daily-status -json (plain): %v", err)
	}
	if strings.Contains(jsonPlain.String(), "recording_by_kind") {
		t.Fatalf("expected recording_by_kind to be omitted when absent, got:\n%s", jsonPlain.String())
	}
	if err := dailyStatusCmd([]string{"-state", dirPlain}, &textPlain); err != nil {
		t.Fatalf("daily-status text (plain): %v", err)
	}
	if strings.Contains(textPlain.String(), "recordings=[") {
		t.Fatalf("expected recordings=[...] to be omitted when absent, got:\n%s", textPlain.String())
	}

	// Case 2: Checkpoint with recording_by_kind surfaces day and meeting counts in both JSON and text.
	dirKind := t.TempDir()
	const dayKind = "2026-09-15"
	cpKind := curate.DailyCheckpointDir(dirKind, dayKind)
	if err := os.MkdirAll(cpKind, 0o700); err != nil {
		t.Fatal(err)
	}
	metaKind, _ := json.Marshal(curate.DailyCheckpointMeta{
		Version:         curate.DailyCheckpointVersion,
		Day:             dayKind,
		Stage:           curate.DailyStageS2,
		CompletedStages: []string{curate.DailyStageS1},
		Done:            3,
		Total:           3,
		RecordingByKind: map[string]*store.RecordingKindStats{
			"day": {
				Scanned:      1,
				Admitted:     1,
				Digested:     1,
				Passed:       2,
				Rejected:     0,
				RejectByCode: map[string]int{},
			},
			"meeting": {
				Scanned:      2,
				Admitted:     2,
				Digested:     2,
				Passed:       1,
				Rejected:     4,
				RejectByCode: map[string]int{"NOT_ABOUT_OWNER": 4},
			},
		},
	})
	if err := os.WriteFile(filepath.Join(cpKind, "meta.json"), metaKind, 0o600); err != nil {
		t.Fatal(err)
	}

	var jsonKind, textKind bytes.Buffer
	if err := dailyStatusCmd([]string{"-state", dirKind, "-json"}, &jsonKind); err != nil {
		t.Fatalf("daily-status -json (with kind): %v", err)
	}
	var probe curate.DailyProbe
	if err := json.Unmarshal(jsonKind.Bytes(), &probe); err != nil {
		t.Fatalf("unmarshal daily-status JSON: %v\n%s", err, jsonKind.String())
	}
	if len(probe.Days) != 1 || probe.Days[0].RecordingByKind["day"] == nil || probe.Days[0].RecordingByKind["meeting"] == nil {
		t.Fatalf("daily-status JSON missing recording_by_kind: %+v", probe)
	}
	if probe.Days[0].RecordingByKind["meeting"].RejectByCode["NOT_ABOUT_OWNER"] != 4 {
		t.Fatalf("meeting NOT_ABOUT_OWNER = %d, want 4", probe.Days[0].RecordingByKind["meeting"].RejectByCode["NOT_ABOUT_OWNER"])
	}

	if err := dailyStatusCmd([]string{"-state", dirKind}, &textKind); err != nil {
		t.Fatalf("daily-status text (with kind): %v", err)
	}
	out := textKind.String()
	if !strings.Contains(out, "recordings=[day(scanned=1 admitted=1 digested=1 passed=2 flagged=0 rejected=0 not_about_owner=0) meeting(scanned=2 admitted=2 digested=2 passed=1 flagged=0 rejected=4 not_about_owner=4)]") {
		t.Fatalf("unexpected daily-status text output:\n%s", out)
	}
}
