package cutovertrace_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/upgrade/cutovertrace"
)

func TestOpenDisabledByDefault(t *testing.T) {
	t.Setenv(cutovertrace.EnvOut, "")
	r := cutovertrace.Open("anything")
	if r.Enabled() {
		t.Fatal("recorder must be disabled when PERSONA_UPGRADE_TRACE_OUT is empty")
	}
	r.Checkpoint(nil, cutovertrace.State{Phase: "prepared"})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRecordsNormalizedCheckpointsOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(cutovertrace.EnvOut, dir)
	r := cutovertrace.Open("claim/rollback scenario")
	defer r.Close()
	guard := true
	r.Checkpoint([]string{"Reserve", "Prepare"}, cutovertrace.State{
		Site: "Hub", Phase: "prepared", Marker: "reserved", Image: "old", Run: "up",
		GuardPrev: &guard, Receipt: "none",
	})
	r.Checkpoint([]string{"Claim"}, cutovertrace.State{
		Site: "Hub", Phase: "rolling_back", Marker: "reserved", Image: "old", Run: "up",
	})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "claim_rollback_scenario.jsonl")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		line := sc.Text()
		if strings.Contains(line, dir) || strings.Contains(line, "/home/") {
			t.Fatalf("trace leaked a raw path: %s", line)
		}
		var cp cutovertrace.Checkpoint
		if err := json.Unmarshal([]byte(line), &cp); err != nil {
			t.Fatalf("line %d not JSON: %v", n+1, err)
		}
		if cp.Scenario != "claim_rollback_scenario" || cp.Seq != n {
			t.Fatalf("bad checkpoint identity: %+v", cp)
		}
		n++
	}
	if n != 2 {
		t.Fatalf("checkpoints = %d, want 2", n)
	}
}

func TestSingleFileMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.jsonl")
	t.Setenv(cutovertrace.EnvOut, path)
	r := cutovertrace.Open("a")
	r.Checkpoint([]string{"Init"}, cutovertrace.State{Site: "Solo"})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"scenario":"a"`) {
		t.Fatalf("single-file trace missing scenario: %s", b)
	}
}

// TestSingleFileAppendsIndependentStreams locks the append contract the
// validator splits on: several scenarios and repeated runs of one scenario all
// append to one .jsonl, each recorder restarting its own seq at 0.
func TestSingleFileAppendsIndependentStreams(t *testing.T) {
	path := filepath.Join(t.TempDir(), "append.jsonl")
	t.Setenv(cutovertrace.EnvOut, path)

	first := cutovertrace.Open("alpha")
	first.Checkpoint(nil, cutovertrace.State{Site: "Hub", Phase: "none"})
	first.Checkpoint([]string{"Reserve"}, cutovertrace.State{Site: "Hub", Phase: "prepared"})
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second := cutovertrace.Open("beta")
	second.Checkpoint(nil, cutovertrace.State{Site: "Solo", Phase: "none"})
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}

	// A repeated run of the same scenario appends a fresh seq-0 stream.
	again := cutovertrace.Open("alpha")
	again.Checkpoint(nil, cutovertrace.State{Site: "Hub", Phase: "none"})
	if err := again.Close(); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var got []cutovertrace.Checkpoint
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var cp cutovertrace.Checkpoint
		if err := json.Unmarshal(sc.Bytes(), &cp); err != nil {
			t.Fatalf("invalid checkpoint line: %v", err)
		}
		got = append(got, cp)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("appended checkpoints = %d, want 4", len(got))
	}
	want := []struct {
		scenario string
		seq      int
	}{
		{"alpha", 0}, {"alpha", 1}, {"beta", 0}, {"alpha", 0},
	}
	for i, w := range want {
		if got[i].Scenario != w.scenario || got[i].Seq != w.seq {
			t.Fatalf("checkpoint %d = (%q,%d), want (%q,%d)",
				i, got[i].Scenario, got[i].Seq, w.scenario, w.seq)
		}
	}
}
