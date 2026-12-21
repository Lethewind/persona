//go:build !node_shard || node_assistant

package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// liveSwitchStart is a conversation idle on fakeCLI, started on model m1 at process fingerprint proc.
func liveSwitchStart(t *testing.T) (*cliFixture, string, *assistantProc) {
	t.Helper()
	f := cliTestBash(t)
	modelProbeCache.Lock()
	for _, m := range []string{"m1", "m2"} {
		modelProbeCache.results[f.n.home+"\x00claude\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "default", "", modelExecution{Model: "m1", Fingerprint: "fp-m1", ProcFingerprint: "proc"})
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	return f, id, f.proc(id)
}

// L0 (docs/assistant/execution-spec.md, "Switch levels"): another model on the same process key goes into the running
// Claude Code by set_model, and its effort by apply_flag_settings, with no new process.
func TestLiveSwitchModelAndEffortInTheRunningProcess(t *testing.T) {
	f, id, p := liveSwitchStart(t)
	cwd := p.cwd
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "again", nil, "", "", modelExecution{Model: "m2", Effort: "high", UseEffort: true, Fingerprint: "fp-m2", ProcFingerprint: "proc"}); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("the model switch restarted the process (%d starts)", f.starts())
	}
	stdin := f.file("stdin.jsonl")
	if !strings.Contains(stdin, `"subtype":"set_model"`) || !strings.Contains(stdin, `"model":"m2"`) || !strings.Contains(stdin, `"effortLevel":"high"`) {
		t.Fatalf("no live switch requests: %s", stdin)
	}
	p.mu.Lock()
	model, effort := p.model.Model, p.effort
	p.mu.Unlock()
	if model != "m2" || effort != "high" {
		t.Fatalf("process records %s/%s", model, effort)
	}
	// The next message on the same choice goes in as it is: nothing is left to switch.
	before := strings.Count(f.file("stdin.jsonl"), "set_model")
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "third", nil, "", "", modelExecution{Model: "m2", Effort: "high", UseEffort: true, Fingerprint: "fp-m2", ProcFingerprint: "proc"}); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || strings.Count(f.file("stdin.jsonl"), "set_model") != before {
		t.Fatal("a send on the switched model switched or restarted again")
	}
}

// What is not the turn key restarts as before, and so does a set_model Claude Code refuses (check_rejected).
func TestLiveSwitchFallsBackToARestart(t *testing.T) {
	t.Run("another process key", func(t *testing.T) {
		f, id, p := liveSwitchStart(t)
		if _, err := f.n.assistantSend(context.Background(), id, p.cwd, "claude", "again", nil, "", "", modelExecution{Model: "m2", Fingerprint: "fp-m2", ProcFingerprint: "other"}); err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		if f.proc(id) == p || strings.Contains(f.file("stdin.jsonl"), `"subtype":"set_model"`) {
			t.Fatal("a changed process key went in live")
		}
	})
	t.Run("refused set_model", func(t *testing.T) {
		f, id, p := liveSwitchStart(t)
		if err := os.WriteFile(filepath.Join(f.dir, "control-model-error.json"), []byte(`"model not changed"`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := f.n.assistantSend(context.Background(), id, p.cwd, "claude", "again", nil, "", "", modelExecution{Model: "m2", Fingerprint: "fp-m2", ProcFingerprint: "proc"}); err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		if f.proc(id) == p || f.starts() != 2 {
			t.Fatalf("a refused live switch kept the old process (%d starts)", f.starts())
		}
	})
}

// With a hub that sends ProcRev, the process key leaves the model list but keeps what the model in use takes of it.
func TestProcessKeySplitsTheCatalogRevision(t *testing.T) {
	n, _ := testNode(t)
	base := proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: "https://gw.example.com", Model: "m", ProcRev: "r1", Rev: "1",
		Models: []proto.ProviderModel{{ID: "m", ContextWindow: 200000}, {ID: "big", ContextWindow: 1000000}}}
	n.setManaged([]proto.ManagedLauncher{base})
	opt := modelExecution{Model: "m", Fingerprint: "b"}
	plain, key := n.executionFingerprint("p", opt), n.processKey("p", opt)
	if n.processKey("p", modelExecution{Model: "m", Effort: "high", UseEffort: true, Fingerprint: "b"}) != key {
		t.Fatal("an effort change is in the process key")
	}
	if n.processKey("p", modelExecution{Model: "big", Fingerprint: "b"}) == key {
		t.Fatal("a model with a 1M window shares the 200K one's process key")
	}
	added := base
	added.Rev, added.Models = "2", append(append([]proto.ProviderModel{}, base.Models...), proto.ProviderModel{ID: "new"})
	n.setManaged([]proto.ManagedLauncher{added})
	if n.executionFingerprint("p", opt) != plain || n.processKey("p", opt) != key {
		t.Fatal("a model added to the list restarts a process on another model")
	}
	resized := base
	resized.Rev, resized.Models = "3", []proto.ProviderModel{{ID: "m", ContextWindow: 1000000}}
	n.setManaged([]proto.ManagedLauncher{resized})
	if n.processKey("p", opt) == key {
		t.Fatal("the window of the model in use changed and kept the process")
	}
	moved := base
	moved.ProcRev = "r2"
	n.setManaged([]proto.ManagedLauncher{moved})
	if n.processKey("p", opt) == key {
		t.Fatal("a new ProcRev kept the process")
	}
}

// Explicit small_model / tier routes must stay in modelStartKey even when the session switches to that same model ID,
// so switching claude-sonnet-5-5 -> claude-haiku-5-5 or gemini-4-neon-high -> gemini-4-neon-xhigh hits liveSwitch
// (set_model) instead of drifting processKey and restarting.
func TestModelStartKeyKeepsConfiguredSmallModelRouteAndLiveSwitches(t *testing.T) {
	f := cliTestBash(t)
	f.fakeLaunch(t)
	gw := proto.ManagedLauncher{
		Name:       "gw",
		Kind:       "api",
		API:        "messages",
		BaseURL:    "https://gw.example.com",
		APIKey:     "sk-test",
		Model:      "claude-sonnet-5-5",
		SmallModel: "claude-haiku-5-5",
		ProcRev:    "r1",
		Rev:        "1",
		Models: []proto.ProviderModel{
			{ID: "claude-sonnet-5-5", ContextWindow: 200000},
			{ID: "claude-haiku-5-5", ContextWindow: 200000},
			{ID: "gemini-4-neon-high", ContextWindow: 1000000, MaxOutputTokens: 65536},
			{ID: "gemini-4-neon-xhigh", ContextWindow: 1000000, MaxOutputTokens: 65536},
		},
	}
	f.n.setManaged([]proto.ManagedLauncher{gw})
	modelProbeCache.Lock()
	for _, m := range []string{"claude-sonnet-5-5", "claude-haiku-5-5", "gemini-4-neon-high", "gemini-4-neon-xhigh"} {
		modelProbeCache.results[f.n.home+"\x00gw\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()

	sonnetKey := f.n.processKey("gw", modelExecution{Model: "claude-sonnet-5-5", Fingerprint: "fp-s", ProcFingerprint: "proc"})
	haikuKey := f.n.processKey("gw", modelExecution{Model: "claude-haiku-5-5", Fingerprint: "fp-h", ProcFingerprint: "proc"})
	if sonnetKey != haikuKey {
		t.Fatalf("small_model match drifted processKey: diff=%s", f.n.processKeyDiff("gw", modelExecution{Model: "claude-sonnet-5-5", ProcFingerprint: "proc"}, modelExecution{Model: "claude-haiku-5-5", ProcFingerprint: "proc"}))
	}
	gHighKey := f.n.processKey("gw", modelExecution{Model: "gemini-4-neon-high", Fingerprint: "fp-gh", ProcFingerprint: "proc"})
	gXHighKey := f.n.processKey("gw", modelExecution{Model: "gemini-4-neon-xhigh", Fingerprint: "fp-gx", ProcFingerprint: "proc"})
	if gHighKey != gXHighKey {
		t.Fatalf("same-window folded gemini variants drifted processKey: diff=%s", f.n.processKeyDiff("gw", modelExecution{Model: "gemini-4-neon-high", ProcFingerprint: "proc"}, modelExecution{Model: "gemini-4-neon-xhigh", ProcFingerprint: "proc"}))
	}

	// End-to-end live switch: claude-sonnet-5-5 -> claude-haiku-5-5 -> launcher default "" stays in 1 process.
	cwd := t.TempDir()
	id, err := f.n.assistantSend(context.Background(), "", cwd, "gw", "turn 1", nil, "default", "", modelExecution{Model: "claude-sonnet-5-5", Fingerprint: "fp-s", ProcFingerprint: "proc"})
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p := f.proc(id)
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "gw", "turn 2", nil, "", "", modelExecution{Model: "claude-haiku-5-5", Fingerprint: "fp-h", ProcFingerprint: "proc"}); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("sonnet -> haiku (small_model) restarted process (%d starts)", f.starts())
	}
	// Returning to launcher default "" resolves gw.Model and switches live too.
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "gw", "turn 3", nil, "", "", modelExecution{Model: "", Fingerprint: "fp-def", ProcFingerprint: "proc"}); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("haiku -> launcher default restarted process (%d starts)", f.starts())
	}
	stdin := f.file("stdin.jsonl")
	if !strings.Contains(stdin, `"model":"claude-haiku-5-5"`) || !strings.Contains(stdin, `"model":"claude-sonnet-5-5"`) {
		t.Fatalf("expected set_model requests in stdin: %s", stdin)
	}
}

// Switching from a standard-effort model (medium) to a folded-suffix model (gemini-4-neon-high -> gemini-4-neon-xhigh)
// must update displayed effort (modesOf / sessionInfo) without sending redundant apply_flag_settings to Claude Code.
func TestFoldedSuffixEffortUpdatesDisplayedEffortWithoutWireControl(t *testing.T) {
	f := cliTestBash(t)
	modelProbeCache.Lock()
	for _, m := range []string{"claude-sonnet-5-5", "gemini-4-neon-high", "gemini-4-neon-xhigh"} {
		modelProbeCache.results[f.n.home+"\x00claude\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()
	cwd := t.TempDir()
	id, err := f.n.assistantSend(context.Background(), "", cwd, "claude", "turn 1", nil, "default", "medium",
		modelExecution{Model: "claude-sonnet-5-5", Effort: "medium", UseEffort: true, Fingerprint: "fp-1", ProcFingerprint: "proc"})
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if _, eff := f.n.modesOf(id); eff != "medium" {
		t.Fatalf("initial effort = %q, want medium", eff)
	}
	p := f.proc(id)

	// Switch to folded gemini-4-neon-high: wire effort is "" (omitted), Exec.Spec.Effort is "high".
	beforeFlagCount := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`)
	highExec := &proto.ExecTurn{
		Spec:      proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "gemini-4-neon", Effort: "high"},
		WireModel: "gemini-4-neon-high",
	}
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "turn 2", nil, "", "",
		(modelExecution{Model: "gemini-4-neon-high", Effort: "", UseEffort: true, Fingerprint: "fp-2", ProcFingerprint: "proc"}).withExec(highExec)); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("folded switch restarted process (%d starts)", f.starts())
	}
	if _, eff := f.n.modesOf(id); eff != "high" {
		t.Fatalf("effort after folded high = %q, want high (stale effort must not linger)", eff)
	}
	if got := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`); got != beforeFlagCount {
		t.Fatalf("folded model sent extra apply_flag_settings (%d -> %d)", beforeFlagCount, got)
	}

	// Switch to folded gemini-4-neon-xhigh: displayed effort moves to xhigh, still zero apply_flag_settings and zero restart.
	xhighExec := &proto.ExecTurn{
		Spec:      proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "gemini-4-neon", Effort: "xhigh"},
		WireModel: "gemini-4-neon-xhigh",
	}
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "turn 3", nil, "", "",
		(modelExecution{Model: "gemini-4-neon-xhigh", Effort: "", UseEffort: true, Fingerprint: "fp-3", ProcFingerprint: "proc"}).withExec(xhighExec)); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("folded high -> xhigh restarted process (%d starts)", f.starts())
	}
	if _, eff := f.n.modesOf(id); eff != "xhigh" {
		t.Fatalf("effort after folded xhigh = %q, want xhigh", eff)
	}
	if got := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`); got != beforeFlagCount {
		t.Fatalf("folded xhigh sent extra apply_flag_settings (%d -> %d)", beforeFlagCount, got)
	}
}

// liveSwitch does not switch a process live (the caller falls back to --resume) for another process's key, a working
// process, or an empty wire model.
func TestLiveSwitchFallsBackWhereItCannotSwitchLive(t *testing.T) {
	f, _, p := liveSwitchStart(t)

	// 1. procKey mismatch.
	if f.n.liveSwitch(context.Background(), p, "claude", modelExecution{Model: "m2", Fingerprint: "fp-m2", ProcFingerprint: "other"}) {
		t.Fatal("procKey mismatch should not live switch")
	}

	// 2. a working process.
	p.mu.Lock()
	p.busy = true
	p.mu.Unlock()
	if f.n.liveSwitch(context.Background(), p, "claude", modelExecution{Model: "m2", Fingerprint: "fp-m2", ProcFingerprint: "proc"}) {
		t.Fatal("working process should not live switch")
	}
	p.mu.Lock()
	p.busy = false
	p.mu.Unlock()

	// 3. empty wire model (unmanaged launcher default "").
	if f.n.liveSwitch(context.Background(), p, "claude", modelExecution{Model: "", Fingerprint: "fp-def", ProcFingerprint: "proc"}) {
		t.Fatal("empty wire model should not live switch")
	}
}

func TestLiveSwitchClearsEffortBackToAuto(t *testing.T) {
	t.Run("explicit effort to default sends effortLevel null and stays idle on repeat", func(t *testing.T) {
		f := cliTestBash(t)
		modelProbeCache.Lock()
		for _, m := range []string{"m1", "m2"} {
			modelProbeCache.results[f.n.home+"\x00claude\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
		}
		modelProbeCache.Unlock()
		cwd := t.TempDir()
		highExec := modelExecution{Model: "m1", Effort: "high", UseEffort: true, Fingerprint: "fp-high", ProcFingerprint: "proc"}
		id, err := f.n.assistantSend(context.Background(), "", cwd, "claude", "turn 1", nil, "default", "high", highExec)
		if err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		p := f.proc(id)

		defExec := modelExecution{Model: "m2", Effort: "", UseEffort: true, Fingerprint: "fp-default", ProcFingerprint: "proc"}
		if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "turn 2", nil, "", "", defExec); err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		if f.proc(id) != p || f.starts() != 1 {
			t.Fatalf("clearing effort restarted process (%d starts)", f.starts())
		}
		stdin := f.file("stdin.jsonl")
		if !strings.Contains(stdin, `"effortLevel":null`) {
			t.Fatalf("expected apply_flag_settings effortLevel:null, got:\n%s", stdin)
		}
		p.mu.Lock()
		gotProcEffort := p.effort
		p.mu.Unlock()
		if gotProcEffort != effortAuto {
			t.Fatalf("p.effort = %q, want %q", gotProcEffort, effortAuto)
		}
		if _, eff := f.n.modesOf(id); eff != effortAuto {
			t.Fatalf("modesOf effort = %q, want %q", eff, effortAuto)
		}

		// Repeating the same default-effort execution must neither re-trigger liveSwitch nor send another control request.
		if f.n.liveSwitch(context.Background(), p, "claude", defExec) {
			t.Fatal("repeated default-effort execution redundantly triggered liveSwitch")
		}
		beforeFlags := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`)
		if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "turn 3", nil, "", "", defExec); err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		if f.proc(id) != p || f.starts() != 1 {
			t.Fatalf("repeated default-effort turn restarted process (%d starts)", f.starts())
		}
		if got := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`); got != beforeFlags {
			t.Fatalf("repeated default-effort turn sent extra apply_flag_settings (%d -> %d)", beforeFlags, got)
		}
	})

	t.Run("folded suffix back to non-folded default clears prior wire effort", func(t *testing.T) {
		f := cliTestBash(t)
		modelProbeCache.Lock()
		for _, m := range []string{"claude-sonnet-5-5", "gemini-4-neon-high"} {
			modelProbeCache.results[f.n.home+"\x00claude\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
		}
		modelProbeCache.Unlock()
		cwd := t.TempDir()
		id, err := f.n.assistantSend(context.Background(), "", cwd, "claude", "turn 1", nil, "default", "medium",
			modelExecution{Model: "claude-sonnet-5-5", Effort: "medium", UseEffort: true, Fingerprint: "fp-1", ProcFingerprint: "proc"})
		if err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		p := f.proc(id)

		beforeFlags := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`)
		folded := &proto.ExecTurn{
			Spec:      proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "gemini-4-neon", Effort: "high"},
			WireModel: "gemini-4-neon-high",
		}
		if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "turn 2", nil, "", "",
			(modelExecution{Model: "gemini-4-neon-high", Effort: "", UseEffort: true, Fingerprint: "fp-2", ProcFingerprint: "proc"}).withExec(folded)); err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		if got := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`); got != beforeFlags {
			t.Fatalf("folded switch sent unexpected apply_flag_settings (%d -> %d)", beforeFlags, got)
		}

		if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "turn 3", nil, "", "",
			modelExecution{Model: "claude-sonnet-5-5", Effort: "", UseEffort: true, Fingerprint: "fp-3", ProcFingerprint: "proc"}); err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		if f.proc(id) != p || f.starts() != 1 {
			t.Fatalf("switching back from folded restarted process (%d starts)", f.starts())
		}
		if !strings.Contains(f.file("stdin.jsonl"), `"effortLevel":null`) {
			t.Fatalf("expected effortLevel:null when leaving folded model for non-folded default:\n%s", f.file("stdin.jsonl"))
		}
		if _, eff := f.n.modesOf(id); eff != effortAuto {
			t.Fatalf("modesOf effort = %q, want %q", eff, effortAuto)
		}
	})
}
