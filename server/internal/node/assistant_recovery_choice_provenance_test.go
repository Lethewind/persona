//go:build !node_shard || node_assistant

package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

const recoveryChoiceProvenanceID = "11111111-2222-3333-4444-555555555555"

func recoveryChoiceExecution(model, effort, fingerprint string) modelExecution {
	return modelExecution{Model: model, Effort: effort, UseEffort: true, Fingerprint: fingerprint, IsMain: true}
}

func recoveryChoiceRecord(n *Node, returning bool) *proto.ModelRecovery {
	serialized, err := json.Marshal(map[string]any{
		"from": "primary-model", "to": "fallback-model", "reason": proto.ModelRecoveryReasonServer,
		"at": time.Now().UTC(), "returning": returning,
		"choice": map[string]any{
			"launcher": "claude", "model": "primary-model", "effort": "high", "use_effort": true, "fingerprint": "fp-high",
		},
	})
	if err != nil {
		panic(err)
	}
	var record proto.ModelRecovery
	if err := json.Unmarshal(serialized, &record); err != nil {
		panic(err)
	}
	return &record
}

func recoveryChoiceHold(n *Node, from, to modelExecution, at time.Time) {
	n.processes.Hold(recoveryChoiceProvenanceID, "claude", from.Execution, to.Execution, to.opening, at)
}

// recoveryChoiceHeld is the chain that tried from twice, moved to to, and tried that twice.
func recoveryChoiceHeld(n *Node, from, to modelExecution) *nodeassistant.Recovery {
	start := agentexec.ProcessStart{ID: recoveryChoiceProvenanceID, Agent: "claude", Launcher: "claude"}
	first, second := testProcAt(start, agentexec.ProcessRun{}, from), testProcAt(start, agentexec.ProcessRun{}, to)
	n.processes.Register(recoveryChoiceProvenanceID, "", first)
	n.retried(first, to.Model)
	n.processes.Register(recoveryChoiceProvenanceID, "", second)
	r := n.retried(second)
	n.processes.Forget(recoveryChoiceProvenanceID, "", second)
	return r
}

// recoveryChoiceAllTools begins p's chain with the resend that loads every tool: its model still has its one more try.
func recoveryChoiceAllTools(n *Node, p *nodeassistant.Process) {
	const refused = "API Error: 400 tools.3.defer_loading: Extra inputs are not permitted"
	verdict := assistantrecovery.ClassifyFailure(true, false, false, false, false, false, "claude", refused, "", time.Time{}, time.Now(), 0, nil)
	attempt, _ := n.recoveries().Next(&n.processes, p, nil, nodeassistant.NewFailure(refused, nil), verdict)
	if !attempt.AllTools() {
		panic("the refusal of tool search began no resend with every tool")
	}
	attempt.Sent()
	attempt.Ended()
}

// recoveryChoiceClassify is the ordinary-send classification seam, before process selection or delivery.
func recoveryChoiceClassify(n *Node, launcher string, asked modelExecution) modelExecution {
	return classifyWithProbe(n, launcher, asked, func(context.Context, string, string) bool { return false })
}

func classifyWithProbe(n *Node, launcher string, asked modelExecution, probe nodeassistant.ModelProbe) modelExecution {
	const id = recoveryChoiceProvenanceID
	held := n.processes.FallbackFor(n.recoveryRecords(), id, launcher, asked.Execution)
	e, opening, _ := held.Execution()
	if n.processes.ReturnFor(context.Background(), n.recoveryRecords(), id, asked.Model, &e, held.Expired(), probe) {
		n.releaseModelRecovery(id, e.Model)
	}
	return modelExecution{Execution: e, opening: opening}
}

func recoveryChoiceFailure(p *nodeassistant.Process) string {
	p.MessageStarted(0, cmp.Or(nowOf(p).Model.Model, "primary-model"), true)
	return "There is an issue with the selected model (primary-model). It may not exist or you may not have access to it."
}

func recoveryChoiceFail(t *testing.T, n *Node, p *nodeassistant.Process) modelExecution {
	t.Helper()
	next, ok := recoveryPicks(t, n, p, recoveryChoiceFailure(p), "", assistantrecovery.RecordKind)
	if !ok {
		t.Fatal("the model failure did not enter recovery")
	}
	return next
}

// recoveryChoiceSwitch seeds a pre-upgrade switch for legacy provenance/serialization coverage; new protected conversations cannot enter it, and worker retry behavior is covered separately below.
func recoveryChoiceSwitch(t *testing.T, n *Node, from modelExecution) modelExecution {
	t.Helper()
	p := testProcAt(agentexec.ProcessStart{ID: recoveryChoiceProvenanceID, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{Busy: true}, from)
	n.mu.Lock()
	n.processes.Register(recoveryChoiceProvenanceID, "", p)
	n.mu.Unlock()
	n.retried(p)
	next := from
	next.Model = "fallback-model"
	n.recordRecoverySwitch(recoveryChoiceProvenanceID, "claude", from.Model, "", next.Model, proto.ModelRecoveryReasonServer, nil, []string{from.Model, next.Model}, from)
	return next
}

func recoveryChoiceJSON(t *testing.T, n *Node) string {
	t.Helper()
	st, ok := recordtest.Get(n.state, recoveryChoiceProvenanceID)
	if !ok || st.ModelRecovery == nil {
		t.Fatal("the recovery was not persisted")
	}
	b, err := json.Marshal(st.ModelRecovery)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(b, &record); err != nil {
		t.Fatal(err)
	}
	choice, ok := record["choice"]
	if !ok || len(choice) == 0 || string(choice) == "null" {
		t.Fatalf("persisted recovery has no choice identity: %s", b)
	}
	return string(choice)
}

func TestRecoveryChoiceProvenanceMatrix(t *testing.T) {
	from := recoveryChoiceExecution("primary-model", "high", "fp-high")
	to := recoveryChoiceExecution("fallback-model", "high", "fp-high")
	now := time.Now()
	t.Run("fresh hold unchanged request stays on fallback", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, recoveryChoiceRecord(n, false))
		recoveryChoiceHold(n, from, to, now)
		if got := recoveryChoiceClassify(n, "claude", from); got.Model != "fallback-model" {
			t.Fatalf("fresh exact request ran on %q, want active fallback", got.Model)
		}
	})

	t.Run("expired hold exact request expires naturally", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, recoveryChoiceRecord(n, false))
		recoveryChoiceHold(n, from, to, now.Add(-nodeassistant.HoldDuration-time.Minute))
		if got := recoveryChoiceClassify(n, "claude", from); got.Model != "primary-model" {
			t.Fatalf("expired exact request ran on %q, want configured model", got.Model)
		}
		if n.modelRecovery(recoveryChoiceProvenanceID) != nil {
			t.Fatal("natural expiry left the old recovery marker")
		}
	})

	t.Run("aged hold exact request does not become a cold fallback", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, recoveryChoiceRecord(n, false))
		recoveryChoiceHold(n, from, to, now.Add(-nodeassistant.RefusalSticky-time.Minute))
		if got := recoveryChoiceClassify(n, "claude", from); got.Model != "primary-model" {
			t.Fatalf("request past the two-hour sticky window ran on %q, want natural expiry to primary-model", got.Model)
		}
	})
	t.Run("fresh cold record unchanged request stays on fallback", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, recoveryChoiceRecord(n, false))
		n.processes.TakeHolds(n.processes.LeaveHolds())
		if got := recoveryChoiceClassify(n, "claude", from); got.Model != "fallback-model" {
			t.Fatalf("fresh cold exact request ran on %q, want persisted fallback", got.Model)
		}
	})

	t.Run("cold record without a choice follows the session's launcher", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, &proto.ModelRecovery{From: "primary-model", To: "fallback-model"})
		n.processes.TakeHolds(n.processes.LeaveHolds())
		for launcher, choice := range map[string]bool{"claude": false, "codex": true} { // the session ran on claude
			if got, _, _ := n.processes.FallbackFor(n.recoveryRecords(), recoveryChoiceProvenanceID, launcher, modelswitch.Execution{Model: "primary-model"}).Execution(); got.NewModelChoice != choice {
				t.Fatalf("on %s: a new choice: %v, want %v", launcher, got.NewModelChoice, choice)
			}
		}
	})

	t.Run("aged cold record exact request expires", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		marker := recoveryChoiceRecord(n, false)
		marker.At = now.Add(-nodeassistant.RefusalSticky - time.Minute)
		n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, marker)
		n.processes.TakeHolds(n.processes.LeaveHolds())
		if got := recoveryChoiceClassify(n, "claude", from); got.Model != "primary-model" {
			t.Fatalf("aged cold exact request ran on %q, want natural expiry to primary-model", got.Model)
		}
	})
	// Full execution identity, not just model text, decides continuation; cover every record age including records with no in-memory hold, which previously fell through the cold-restart branch.
	for _, record := range []struct {
		name string
		age  time.Duration
		cold bool
	}{
		{name: "fresh hold"},
		{name: "expired hold", age: nodeassistant.HoldDuration + time.Minute},
		{name: "aged hold", age: nodeassistant.RefusalSticky + time.Minute},
		{name: "fresh cold record", cold: true},
		{name: "stale cold record", age: nodeassistant.RefusalSticky + time.Minute, cold: true},
	} {
		for _, change := range []struct {
			name     string
			launcher string
			asked    modelExecution
		}{
			{name: "effort", launcher: "claude", asked: recoveryChoiceExecution("primary-model", "low", "fp-high")},
			{name: "fingerprint", launcher: "claude", asked: recoveryChoiceExecution("primary-model", "high", "fp-new")},
			{name: "full execution", launcher: "claude", asked: modelExecution{Model: "primary-model", Effort: "high", Fingerprint: "fp-high", IsMain: true}},
			{name: "launcher", launcher: "codex", asked: from},
		} {
			t.Run(record.name+"/"+change.name+" change is a new choice", func(t *testing.T) {
				n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
				marker := recoveryChoiceRecord(n, false)
				if record.age > 0 {
					marker.At = now.Add(-record.age)
				}
				n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, marker)
				if record.cold {
					n.processes.TakeHolds(n.processes.LeaveHolds())
				} else {
					at := now.Add(-record.age)
					recoveryChoiceHold(n, from, to, at)
				}
				got := recoveryChoiceClassify(n, change.launcher, change.asked)
				if got.Model != change.asked.Model || !nodeassistant.SameChoice(got.Execution, change.asked.Execution) {
					t.Fatalf("changed execution was classified as old-chain continuation: got %+v, want %+v", got, change.asked)
				}
			})
		}
	}

	for _, tc := range []struct {
		name      string
		returning bool
		reset     bool
		probe     bool
	}{
		{name: "Returning", returning: true},
		{name: "reset", reset: true},
		{name: "probe", probe: true},
	} {
		t.Run("explicit pick of old fallback wins over "+tc.name, func(t *testing.T) {
			n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
			marker := recoveryChoiceRecord(n, tc.returning)
			if tc.reset {
				past := now.Add(-time.Minute)
				marker.ResetsAt = &past
			}
			n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, marker)
			recoveryChoiceHold(n, from, to, now)
			probe := func(context.Context, string, string) bool { return tc.probe }
			picked := recoveryChoiceExecution("fallback-model", "low", "fp-explicit-fallback")
			if got := classifyWithProbe(n, "claude", picked, probe); !nodeassistant.SameChoice(got.Execution, picked.Execution) {
				t.Fatalf("automatic %s recovery overrode explicit old-fallback pick: got %+v, want %+v", tc.name, got, picked)
			}
		})
	}

	t.Run("rejected protected delivery cannot preserve a legacy fallback", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, recoveryChoiceRecord(n, false))
		recoveryChoiceHold(n, from, to, now)
		sentinel := errors.New("reject the explicit pick before delivery")
		probeKey := n.home + "\x00claude\x00last-model"
		modelProbeCache.Lock()
		modelProbeCache.results[probeKey] = modelProbeResult{at: now, agent: "claude", err: sentinel}
		modelProbeCache.Unlock()
		t.Cleanup(func() {
			modelProbeCache.Lock()
			delete(modelProbeCache.results, probeKey)
			modelProbeCache.Unlock()
		})
		st, _ := recordtest.Get(n.state, recoveryChoiceProvenanceID)
		picked := recoveryChoiceExecution("last-model", "low", "fp-new-pick")
		_, err := n.admitAssistant(context.Background(), assistantMessage{id: recoveryChoiceProvenanceID, cwd: st.Cwd, launcher: "claude", text: "not delivered"}, picked)
		if !errors.Is(err, sentinel) {
			t.Fatalf("admitAssistant did not reach the deterministic delivery rejection: %v", err)
		}
		if n.modelRecovery(recoveryChoiceProvenanceID) != nil || n.processes.Holding(recoveryChoiceProvenanceID) {
			t.Fatal("a protected request retained a legacy fallback after rejecting delivery")
		}
	})
	t.Run("exhausted chain then new chain cold and stale unchanged choice", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		recoveryChoiceSwitch(t, n, from)
		n.processes.MarkExhausted(n.recoveryRecords(), recoveryChoiceProvenanceID, proto.ModelRecoveryReasonServer, nil, []string{"primary-model", "fallback-model", "last-model"})
		low := recoveryChoiceExecution("primary-model", "low", "fp-low")
		recoveryChoiceSwitch(t, n, low)
		for _, stale := range []bool{false, true} {
			n.processes.TakeHolds(n.processes.LeaveHolds()) // persisted-record classification, with no live recovery
			if stale {
				// An inherited stale record must not turn the new chain's still-active hold into a new choice.
				marker := *n.modelRecovery(recoveryChoiceProvenanceID)
				marker.At = now.Add(-nodeassistant.RefusalSticky - time.Minute)
				n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, &marker)
				n.processes.TakeHolds(n.processes.LeaveHolds())
				recoveryChoiceHold(n, low, to, now)
			}
			if got := recoveryChoiceClassify(n, "claude", low); got.Model != "fallback-model" {
				t.Fatalf("unchanged new-chain choice (stale=%v) ran on %q, want its own active fallback", stale, got.Model)
			}
		}
	})

	t.Run("unavailable evidence remains launcher scoped", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, recoveryChoiceRecord(n, false))
		n.processes.ModelUnavailable("claude", now, "primary-model")
		n.processes.ModelUnavailable("codex", now, "primary-model")
		n.releaseModelRecovery(recoveryChoiceProvenanceID, "primary-model")
		if n.processes.Unavailable("claude", "primary-model", "") {
			t.Fatal("the recovered launcher's unavailable evidence was not released")
		}
		if !n.processes.Unavailable("codex", "primary-model", "") {
			t.Fatal("releasing Claude recovery erased Codex's independent unavailable evidence")
		}
	})
}

// Worker recovery retains its previous per-choice retry budgets and busy-turn provenance.
func workerRecoveryChoiceExecution(model, effort, fingerprint string) modelExecution {
	m := recoveryChoiceExecution(model, effort, fingerprint)
	m.IsMain = false
	return m
}

func TestWorkerRecoveryChoiceProvenanceRetries(t *testing.T) {
	from := workerRecoveryChoiceExecution("primary-model", "high", "fp-high")
	to := workerRecoveryChoiceExecution("fallback-model", "high", "fp-high")
	now := time.Now()
	t.Run("explicit new pick gets its own first retry", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, false, false)
		recoveryChoiceHold(n, from, to, now)
		picked := workerRecoveryChoiceExecution("last-model", "low", "fp-new-pick")
		p := testProcAt(agentexec.ProcessStart{ID: recoveryChoiceProvenanceID, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, picked)
		n.processes.Register(recoveryChoiceProvenanceID, "", p)
		if got := recoveryChoiceFail(t, n, p); !nodeassistant.SameChoice(got.Execution, picked.Execution) {
			t.Fatalf("explicit pick's first failure selected %+v, want one same-choice retry %+v", got, picked)
		}
		if began, ok := n.recoveries().AskedFor(recoveryChoiceProvenanceID); !ok || !nodeassistant.SameChoice(began, picked.Execution) {
			t.Fatalf("the new turn inherited the old chain's provenance: %+v", began)
		}
	})

	t.Run("explicit pick of old fallback gets its own first retry", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, false, false)
		n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, recoveryChoiceRecord(n, false))
		recoveryChoiceHold(n, from, to, now)
		picked := workerRecoveryChoiceExecution("fallback-model", "low", "fp-explicit-fallback")
		if got := recoveryChoiceClassify(n, "claude", picked); !nodeassistant.SameChoice(got.Execution, picked.Execution) {
			t.Fatalf("old-fallback pick was rewritten before its turn: %+v", got)
		}
		p := testProcAt(agentexec.ProcessStart{ID: recoveryChoiceProvenanceID, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, picked)
		n.processes.Register(recoveryChoiceProvenanceID, "", p)
		if got := recoveryChoiceFail(t, n, p); !nodeassistant.SameChoice(got.Execution, picked.Execution) {
			t.Fatalf("explicit old-fallback pick did not get its own first retry: got %+v, want %+v", got, picked)
		}
	})

	for _, tc := range []struct {
		name       string
		from, to   modelExecution
		legacyJSON bool
	}{
		{name: "new record exact held to identity", from: from, to: to},
		{name: "legacy unfingerprinted exact held to identity", from: modelExecution{Model: "primary-model", IsMain: false}, to: modelExecution{Model: "fallback-model", IsMain: false}, legacyJSON: true},
	} {
		t.Run(tc.name+" gets its own first retry after delivery", func(t *testing.T) {
			f := cliTest(t)
			script := `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init","claude_code_version":"2.1.322"}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
while IFS= read -r line; do
  case "$line" in
    *'"subtype":"initialize"'*)
      echo '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"default","displayName":"Default"},{"value":"primary-model","resolvedModel":"primary-model","displayName":"Primary"},{"value":"fallback-model","resolvedModel":"fallback-model","displayName":"Fallback"},{"value":"last-model","resolvedModel":"last-model","displayName":"Last"}]}}}' ;;
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$id" ;;
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"fallback-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered on explicit fallback"}},"parent_tool_use_id":null}'
      echo '{"type":"result","subtype":"success","is_error":false,"result":"answered on explicit fallback"}' ;;
  esac
done
`
			replaceFakeClaude(t, script)
			models := assistantRecoveryModels
			t.Cleanup(func() { assistantRecoveryModels = models })
			assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
				return proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}, {ID: "last-model"}}}, nil
			}
			cwd := t.TempDir()
			recordtest.Put(f.n.state, recoveryChoiceProvenanceID, recordtest.Row{Launcher: "claude", Cwd: cwd, Model: tc.from.Model, ModelEffort: tc.from.Effort, ModelFingerprint: tc.from.Fingerprint, IsMain: false})
			marker := recoveryChoiceRecord(f.n, false)
			if tc.legacyJSON {
				marker = &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonServer, At: now.UTC()}
			}
			f.n.processes.PutMark(f.n.recoveryRecords(), recoveryChoiceProvenanceID, marker)
			recoveryChoiceHold(f.n, tc.from, tc.to, now)
			// This is an ordinary explicit send, not a recovery resend: its execution is byte-for-byte the held to choice.
			id, err := f.n.admitAssistant(context.Background(), assistantMessage{id: recoveryChoiceProvenanceID, cwd: cwd, launcher: "claude", text: "explicit fallback pick"}, tc.to)
			if err != nil {
				t.Fatal(err)
			}
			if id != recoveryChoiceProvenanceID {
				t.Fatalf("delivered conversation %q, want %q", id, recoveryChoiceProvenanceID)
			}
			f.idle(t, id)
			p := f.proc(id)
			if p == nil || !nodeassistant.SameChoice(nowOf(p).Model.Execution, tc.to.Execution) {
				t.Fatalf("the delivered process did not retain the exact explicit execution: %+v", p)
			}
			if got := recoveryChoiceFail(t, f.n, p); !nodeassistant.SameChoice(got.Execution, tc.to.Execution) {
				t.Fatalf("delivered exact old-fallback pick did not get its own first retry: got %+v, want %+v", got, tc.to)
			}
			began, ok := f.n.recoveries().AskedFor(id)
			if !ok || !nodeassistant.SameChoice(began, tc.to.Execution) {
				t.Fatalf("delivered exact old-fallback pick kept conversation-wide instead of per-turn provenance: %+v", began)
			}
			if f.n.modelRecovery(id) != nil {
				t.Fatal("the delivered explicit pick left the old recovery chain active")
			}
		})
	}

	t.Run("unchanged old request keeps bounded sticky fallback", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, false, false)
		recoveryChoiceHold(n, from, to, now.Add(-nodeassistant.HoldDuration-time.Minute))
		p := testProcAt(agentexec.ProcessStart{ID: recoveryChoiceProvenanceID, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, from)
		n.processes.Register(recoveryChoiceProvenanceID, "", p)
		if got := recoveryChoiceFail(t, n, p); got.Model != "fallback-model" {
			t.Fatalf("unchanged request inside sticky window used %q, want direct bounded fallback", got.Model)
		}
	})
	t.Run("aged exact request earns a fresh same-model retry", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, false, false)
		recoveryChoiceHold(n, from, to, now.Add(-nodeassistant.RefusalSticky-time.Minute))
		p := testProcAt(agentexec.ProcessStart{ID: recoveryChoiceProvenanceID, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, from)
		n.processes.Register(recoveryChoiceProvenanceID, "", p)
		if got := recoveryChoiceFail(t, n, p); !nodeassistant.SameChoice(got.Execution, from.Execution) {
			t.Fatalf("aged request used %+v, want a fresh same-choice retry", got)
		}
	})

	t.Run("older busy held to real newer delivery exhausts original used chain", func(t *testing.T) {
		f := cliTest(t)
		script := `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init","claude_code_version":"2.1.322"}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
while IFS= read -r line; do
  case "$line" in
    *'"subtype":"initialize"'*)
      echo '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"primary-model","resolvedModel":"primary-model","displayName":"Primary"},{"value":"fallback-model","resolvedModel":"fallback-model","displayName":"Fallback"}]}}}' ;;
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$id" ;;
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl" ;;
  esac
done
`
		replaceFakeClaude(t, script)
		models := assistantRecoveryModels
		t.Cleanup(func() { assistantRecoveryModels = models })
		// Both models were used by the older chain. Its next step must exhaust, never wrap to primary or retry fallback.
		assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
			return proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}}}, nil
		}
		cwd := t.TempDir()
		recordtest.Put(f.n.state, recoveryChoiceProvenanceID, recordtest.Row{Launcher: "claude", Cwd: cwd, Model: from.Model, ModelEffort: from.Effort, ModelFingerprint: from.Fingerprint, IsMain: false})
		f.n.processes.PutMark(f.n.recoveryRecords(), recoveryChoiceProvenanceID, recoveryChoiceRecord(f.n, false))
		old := recoveryChoiceHeld(f.n, from, to)
		recoveryChoiceHold(f.n, from, to, now)
		id, err := f.n.admitAssistant(withAssistantRecovery(context.Background(), old, false), assistantMessage{id: recoveryChoiceProvenanceID, cwd: cwd, launcher: "claude", text: "older held fallback turn"}, to)
		if err != nil {
			t.Fatal(err)
		}
		p := f.proc(id)
		if p == nil || !nodeassistant.SameChoice(nowOf(p).Model.Execution, to.Execution) {
			t.Fatalf("the older held fallback turn was not delivered: %+v", p)
		}
		newer := workerRecoveryChoiceExecution("primary-model", "low", "fp-low")
		if _, err := f.n.admitAssistant(context.Background(), assistantMessage{id: id, cwd: cwd, launcher: "claude", text: "newer explicit primary low"}, newer); err != nil {
			t.Fatal(err)
		}
		cliWait(t, "both inputs on the retained busy process", func() bool {
			return strings.Count(f.file("user.jsonl"), `"type":"user"`) == 2
		})
		if got := f.proc(id); got != p || !nodeassistant.SameChoice(nowOf(got).Model.Execution, to.Execution) {
			t.Fatalf("the newer send replaced the older busy process or rewrote its execution: %+v", got)
		}
		if next, ok := recoveryPicks(t, f.n, p, recoveryChoiceFailure(p), "", assistantrecovery.RecordKind); ok || f.n.recoveries().Of(id) != nil {
			t.Fatalf("older used-up chain sent another attempt on %q instead of exhausting: %+v", next.Model, next)
		}
		if marker := f.n.modelRecovery(id); marker != nil && marker.ChainExhausted {
			t.Fatal("worker recovery published a protected-conversation marker")
		}
	})
	// A newer primary/low pick is delivered while the original primary/high turn is busy: cancelling the conversation-wide chain must not rewrite the older turn's own budget or its advance model.
	for _, tc := range []struct {
		name         string
		execution    modelExecution
		chain        func(n *Node, p *nodeassistant.Process)
		want         string
		wantSameTurn bool
	}{
		{name: "older busy from first failure", execution: from, chain: recoveryChoiceAllTools, want: "primary-model", wantSameTurn: true},
		{name: "older busy from after its retry", execution: from, chain: func(n *Node, p *nodeassistant.Process) { n.retried(p) }, want: "fallback-model"},
		{name: "older busy held to after its retry", execution: to, chain: func(n *Node, _ *nodeassistant.Process) { recoveryChoiceHeld(n, from, to) }, want: "last-model"},
	} {
		t.Run(tc.name+" survives newer pick", func(t *testing.T) {
			n := recoveryTestNode(t, recoveryChoiceProvenanceID, false, false)
			marker := recoveryChoiceRecord(n, true)
			n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, marker)
			p := testProcAt(agentexec.ProcessStart{ID: recoveryChoiceProvenanceID, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{Busy: true}, tc.execution)
			n.processes.Register(recoveryChoiceProvenanceID, "", p)
			tc.chain(n, p)
			n.processes.Register(recoveryChoiceProvenanceID, "", p)
			p.HoldTurn()
			recoveryChoiceHold(n, from, to, now)
			n.cancelAssistantRecovery(recoveryChoiceProvenanceID) // the ordinary newer send's takeover
			newer := workerRecoveryChoiceExecution("primary-model", "low", "fp-newer")
			newer = recoveryChoiceClassify(n, "claude", newer)
			st, _ := recordtest.Get(n.state, recoveryChoiceProvenanceID)
			st.Model, st.ModelEffort, st.ModelFingerprint = newer.Model, newer.Effort, newer.Fingerprint
			recordtest.Put(n.state, recoveryChoiceProvenanceID, st)
			got := recoveryChoiceFail(t, n, p)
			if got.Model != tc.want || tc.wantSameTurn && !nodeassistant.SameChoice(got.Execution, tc.execution.Execution) {
				t.Fatalf("older turn after newer pick selected %+v, want model %q with its original retry budget", got, tc.want)
			}
		})
	}
}

func TestRecoveryChoiceProvenancePersistence(t *testing.T) {
	from := recoveryChoiceExecution("primary-model", "high", "fp-high")
	t.Run("identity survives later switches exhaustion and restart", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		recoveryChoiceSwitch(t, n, from)
		choice := recoveryChoiceJSON(t, n)
		// Conversation-wide request state is not recovery's identity and must not overwrite it.
		st, _ := recordtest.Get(n.state, recoveryChoiceProvenanceID)
		st.Model, st.ModelEffort, st.ModelFingerprint = "last-model", "low", "fp-unrelated"
		recordtest.Put(n.state, recoveryChoiceProvenanceID, st)
		n.recordRecoverySwitch(recoveryChoiceProvenanceID, "claude", "primary-model", "", "fallback-model", proto.ModelRecoveryReasonServer, nil, []string{"primary-model", "fallback-model"})
		if got := recoveryChoiceJSON(t, n); got != choice {
			t.Fatalf("newer request state rewrote recovery choice: before %s, after %s", choice, got)
		}
		n.processes.MarkExhausted(n.recoveryRecords(), recoveryChoiceProvenanceID, proto.ModelRecoveryReasonServer, nil, []string{"primary-model", "fallback-model", "last-model"})
		if got := recoveryChoiceJSON(t, n); got != choice {
			t.Fatalf("chain exhaustion changed its choice identity: before %s, after %s", choice, got)
		}
		st, _ = recordtest.Get(n.state, recoveryChoiceProvenanceID)
		b, err := json.Marshal(map[string]recordtest.Row{recoveryChoiceProvenanceID: st})
		if err != nil {
			t.Fatal(err)
		}
		var loaded map[string]recordtest.Row
		if err := json.Unmarshal(b, &loaded); err != nil {
			t.Fatal(err)
		}
		restarted := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		recordtest.Put(restarted.state, recoveryChoiceProvenanceID, loaded[recoveryChoiceProvenanceID])
		restarted.processes.TakeHolds(restarted.processes.LeaveHolds())
		if got := recoveryChoiceJSON(t, restarted); got != choice {
			t.Fatalf("restart changed recovery choice: before %s, after %s", choice, got)
		}
	})
	t.Run("new chain does not inherit exhausted chain choice", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		recoveryChoiceSwitch(t, n, from)
		oldChoice := recoveryChoiceJSON(t, n)
		n.processes.MarkExhausted(n.recoveryRecords(), recoveryChoiceProvenanceID, proto.ModelRecoveryReasonServer, nil, []string{"primary-model", "fallback-model", "last-model"})
		if got := recoveryChoiceJSON(t, n); got != oldChoice {
			t.Fatalf("exhaustion changed the old chain's choice: before %s, after %s", oldChoice, got)
		}
		low := recoveryChoiceExecution("primary-model", "low", "fp-low")
		recoveryChoiceSwitch(t, n, low)
		newChoice := recoveryChoiceJSON(t, n)
		if newChoice == oldChoice {
			t.Fatalf("new primary/low chain inherited exhausted primary/high choice %s", oldChoice)
		}
		b, err := json.Marshal(map[string]recordtest.Row{recoveryChoiceProvenanceID: mustRecoveryChoiceState(t, n)})
		if err != nil {
			t.Fatal(err)
		}
		var loaded map[string]recordtest.Row
		if err := json.Unmarshal(b, &loaded); err != nil {
			t.Fatal(err)
		}
		restarted := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		recordtest.Put(restarted.state, recoveryChoiceProvenanceID, loaded[recoveryChoiceProvenanceID])
		restarted.processes.TakeHolds(restarted.processes.LeaveHolds())
		if got := recoveryChoiceJSON(t, restarted); got != newChoice {
			t.Fatalf("restart changed the new chain's choice: before %s, after %s", newChoice, got)
		}
	})

	t.Run("legacy record without choice remains compatible", func(t *testing.T) {
		legacyJSON := []byte(`{"11111111-2222-3333-4444-555555555555":{"launcher":"claude","cwd":"/tmp/legacy","model":"primary-model","model_effort":"high","model_fingerprint":"fp-high","is_main":true,"model_recovery":{"from":"primary-model","to":"fallback-model","reason":"server_error"}}}`)
		var loaded map[string]recordtest.Row
		if err := json.Unmarshal(legacyJSON, &loaded); err != nil {
			t.Fatal(err)
		}
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		recordtest.Put(n.state, recoveryChoiceProvenanceID, loaded[recoveryChoiceProvenanceID])
		n.processes.TakeHolds(n.processes.LeaveHolds())
		asked := recoveryChoiceExecution("primary-model", "high", "fp-high")
		if got := recoveryChoiceClassify(n, "claude", asked); got.Model != "fallback-model" {
			t.Fatalf("legacy unchanged cold request ran on %q, want its persisted fallback", got.Model)
		}
		changed := recoveryChoiceExecution("primary-model", "low", "fp-low")
		if got := recoveryChoiceClassify(n, "claude", changed); !nodeassistant.SameChoice(got.Execution, changed.Execution) {
			t.Fatalf("legacy record forced a changed full execution onto its fallback: got %+v, want %+v", got, changed)
		}
	})

	t.Run("legacy cold post recovery state keeps unchanged primary high on fallback", func(t *testing.T) {
		n := recoveryTestNode(t, recoveryChoiceProvenanceID, true, false)
		st, _ := recordtest.Get(n.state, recoveryChoiceProvenanceID)
		st.Model = "fallback-model"
		st.ModelEffort = effortAuto // fallback normalized the original unsupported high effort
		st.ModelFingerprint = "fp-high"
		recordtest.Put(n.state, recoveryChoiceProvenanceID, st)
		// Older records have no Choice. From/To and the actual post-recovery session row are all that survive restart.
		n.processes.PutMark(n.recoveryRecords(), recoveryChoiceProvenanceID, &proto.ModelRecovery{
			From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonServer, At: time.Now().UTC(),
		})
		n.processes.TakeHolds(n.processes.LeaveHolds())
		unchanged := recoveryChoiceExecution("primary-model", "high", "fp-high")
		if got := recoveryChoiceClassify(n, "claude", unchanged); got.Model != "fallback-model" {
			t.Fatalf("legacy cold unchanged primary/high request ran on %q, want persisted fallback until return/probe; execution %+v", got.Model, got)
		}
	})
}

func mustRecoveryChoiceState(t *testing.T, n *Node) recordtest.Row {
	t.Helper()
	st, ok := recordtest.Get(n.state, recoveryChoiceProvenanceID)
	if !ok {
		t.Fatal("missing recovery session state")
	}
	return st
}

// recoveryTestNode is a node with conversation id recorded as the main conversation on launcher "claude" asking for
// primary-model, and recovery pinned to an ordered list primary → fallback → last.
func recoveryTestNode(t *testing.T, id string, isMain, followsSetting bool) *Node {
	t.Helper()
	models := assistantRecoveryModels
	t.Cleanup(func() { assistantRecoveryModels = models })
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}, {ID: "last-model"}}}, nil
	}
	n := assistantNode(t)
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", Cwd: t.TempDir(), Model: "primary-model", IsMain: isMain, FollowsSetting: followsSetting})
	return n
}

// recordRecoverySwitch leaves the mark of a switch away from from, as a chain that began on original, or on the chain's own
// first model, does.
func (n *Node) recordRecoverySwitch(id, launcher, from, probeFrom, to, reason string, resets *time.Time, tried []string, original ...modelExecution) {
	if !n.recoveryRecords().Protected(id) {
		return
	}
	began, ok := n.recoveries().AskedFor(id)
	if len(original) > 0 {
		began, ok = original[0].Execution, true
	}
	var choice *proto.ModelRecoveryChoice
	if ok {
		choice = &proto.ModelRecoveryChoice{Effort: began.Effort, UseEffort: began.UseEffort, Fingerprint: began.Fingerprint, Launcher: launcher}
	}
	n.processes.PutMark(n.recoveryRecords(), id, assistantrecovery.BuildSwitch(n.modelRecovery(id), from, probeFrom, to, reason, resets, tried, choice, launcher, time.Now().UTC()))
	n.notifySessions()
}

// recoveryPicks has n decide on p's failed turn, and gives what the turn is sent again on; false when it is not. It stands
// for whoever sends the attempt.
func recoveryPicks(t *testing.T, n *Node, p *nodeassistant.Process, result string, kinds ...string) (modelExecution, bool) {
	t.Helper()
	n, attempt, _ := n.reserveRecovery(p, nil, true, result, kinds...)
	if attempt == nil {
		return modelExecution{}, false
	}
	defer attempt.Ended()
	if attempt.Switches() && !n.switchRecovery(t.Context(), p, attempt) {
		n.finishAssistantRecovery(p, attempt.Recovery(), attempt.End)
		return modelExecution{}, false
	}
	attempt.Sent()
	return executionOf(p, attempt.Execution()), true
}

// holdFallback keeps conversation id on to, which answered just now after a recovery moved it away from from.
func (n *Node) holdFallback(id, launcher string, from, to modelExecution) {
	n.processes.Hold(id, launcher, from.Execution, to.Execution, to.opening, time.Now())
}

func (n *Node) heldFallback(id, launcher string, asked modelExecution) modelExecution {
	e, opening, _ := n.processes.FallbackFor(n.recoveryRecords(), id, launcher, asked.Execution).Execution()
	return modelExecution{Execution: e, opening: opening}
}
