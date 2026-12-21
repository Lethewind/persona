//go:build !node_shard || node_agy

package node

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyRecoverySnapshot = "- Current time\n- Current tasks"
	agyRecoveryBlock    = `<persona-context kind="compaction-recovery" title="Compaction recovery" checkpoint="test">Remember this</persona-context>`
	agyRecoveryHistory  = `{"step_index":0,"type":"CHECKPOINT","source":"SYSTEM","created_at":"2026-11-21T10:00:00Z"}` + "\n" +
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Prior question"}` + "\n"
)

func agyRecoveryRuntime(t *testing.T) (*Node, *fakeRuntime) {
	t.Helper()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, hub := runtimeNode(t)
	hub.mu.Lock()
	hub.answer = func(method string, raw json.RawMessage) (any, error, bool) {
		if method != "assistant.context" {
			return nil, nil, false
		}
		var request struct {
			RecoveryID string `json:"recovery_id"`
		}
		_ = json.Unmarshal(raw, &request)
		answer := contextAnswer{Text: agyRecoverySnapshot, RecoveryID: request.RecoveryID}
		if request.RecoveryID != "" {
			answer.Recovery = agyRecoveryBlock
		}
		return answer, nil, true
	}
	hub.mu.Unlock()
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"] = agyAgent, "Antigravity", agyAgent
	return n, dialRuntime(t, n, hello)
}

func refreshAgyRecoveryRow(t *testing.T, n *Node, host *fakeRuntime, row proto.Session) {
	t.Helper()
	pushAgyRow(t, n, host, row)
	select {
	case <-n.publishSessionsSoon():
	case <-time.After(5 * time.Second):
		t.Fatal("runtime row was not published")
	}
}

func assertAgyRecoveryInput(t *testing.T, host *fakeRuntime) {
	t.Helper()
	var input struct {
		Context string `json:"context"`
	}
	sends := host.got("session.send")
	if len(sends) == 0 || json.Unmarshal(sends[len(sends)-1], &input) != nil {
		t.Fatalf("runtime sends: %s", sends)
	}
	if !strings.Contains(input.Context, agyRecoverySnapshot) || !strings.Contains(input.Context, agyRecoveryBlock) {
		t.Fatalf("input after CHECKPOINT lacks the full snapshot or recovery block: %q", input.Context)
	}
}

func TestAgyNativeCompactionRecoversNextInput(t *testing.T) {
	n, host := agyRecoveryRuntime(t)
	const id = "agy-" + agyTestID
	cwd := filepath.Join(n.home, ".persona", "assistant")
	n.state.put(id, sessionState{Cwd: cwd, Launcher: agyAgent, RuntimeAssistant: true})
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, agyRecoveryHistory)
	row := proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusDone, Rev: 1}
	refreshAgyRecoveryRow(t, n, host, row)
	if st, _ := n.state.get(id); st.RecoveryPending != "" {
		t.Fatal("reading history at startup armed recovery")
	}
	_, commit := n.turnContext(id, contextAnswer{Text: agyRecoverySnapshot})
	commit()

	const checkpoint = `{"step_index":2,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-21T10:00:02Z"}` + "\n"
	const nextPlanner = `{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","content":"Done","input_tokens":46000}` + "\n"
	agyTestAppend(t, file, checkpoint+nextPlanner)
	row.Rev++
	refreshAgyRecoveryRow(t, n, host, row)
	st, _ := n.state.get(id)
	n.mu.Lock()
	_, hasBaseline := n.ctxSent[id]
	n.mu.Unlock()
	if st.RecoveryPending == "" || hasBaseline {
		t.Fatalf("row refresh after CHECKPOINT left recovery pending = %t, snapshot baseline = %t", st.RecoveryPending != "", hasBaseline)
	}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{"session_id": id, "text": "Follow up"}); err != nil {
		t.Fatal(err)
	}
	assertAgyRecoveryInput(t, host)
	if st, _ := n.state.get(id); st.RecoveryPending != "" {
		t.Fatal("delivery did not consume recovery")
	}
	agyTestWrite(t, file, agyRecoveryHistory)
	row.Rev++
	refreshAgyRecoveryRow(t, n, host, row)
	agyTestAppend(t, file, checkpoint+nextPlanner)
	row.Rev++
	refreshAgyRecoveryRow(t, n, host, row)
	if st, _ := n.state.get(id); st.RecoveryPending != "" {
		t.Fatal("another observation of the same checkpoint armed recovery")
	}
}

func TestAgySupervisedCompactionBeforeRowRefresh(t *testing.T) {
	n, host := agyRecoveryRuntime(t)
	const id = "agy-" + agyTestID
	cwd := t.TempDir()
	row := proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusIdle}
	host.mu.Lock()
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": row}, nil
		}
		return nil, nil
	}
	host.mu.Unlock()
	prepared, err := n.assistantSend(t.Context(), "", cwd, agyAgent, "", nil, "", "", modelExecution{Strict: true})
	if err != nil || prepared != id {
		t.Fatalf("prepare supervised conversation = %q, %v", prepared, err)
	}
	refreshAgyRecoveryRow(t, n, host, row)
	if _, err := n.assistantSend(t.Context(), id, cwd, agyAgent, "First question", nil, "", "", modelExecution{Strict: true}); err != nil {
		t.Fatal(err)
	}

	// The first saved export can already contain a checkpoint. This input starts before its row update.
	agyTestFile(t, n.agyDataRoot(), agyTestID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"First question"}`+"\n"+
			`{"step_index":1,"type":"CHECKPOINT","source":"SYSTEM","created_at":"2026-11-21T10:00:02Z"}`+"\n")
	if _, err := n.assistantSend(t.Context(), id, cwd, agyAgent, "Follow up", nil, "", "", modelExecution{Strict: true}); err != nil {
		t.Fatal(err)
	}
	assertAgyRecoveryInput(t, host)
}

func TestAgyExplicitCompactionRecoversOnce(t *testing.T) {
	for _, tc := range []struct {
		name, method, commandExport string
	}{
		{"assistant compact", "assistant.compact", `{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\n/compact\n</USER_REQUEST>"}` + "\n"},
		{"typed command with no command export", "assistant.send", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, host := agyRecoveryRuntime(t)
			const id = "agy-" + agyTestID
			cwd := filepath.Join(n.home, ".persona", "assistant")
			n.state.put(id, sessionState{Cwd: cwd, Launcher: agyAgent, RuntimeAssistant: true})
			file := agyTestFile(t, n.agyDataRoot(), agyTestID, agyRecoveryHistory)
			row := proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusDone, Rev: 1}
			refreshAgyRecoveryRow(t, n, host, row)

			if _, err := nodeCall(t, n, tc.method, map[string]any{"session_id": id, "text": "/compact"}); err != nil {
				t.Fatal(err)
			}
			row.Rev++
			refreshAgyRecoveryRow(t, n, host, row)
			waitFor(t, "explicit compaction to settle", func() bool { return !n.runtimes.compacting(id) })
			if _, err := nodeCall(t, n, "assistant.send", map[string]any{"session_id": id, "text": "Follow up"}); err != nil {
				t.Fatal(err)
			}
			assertAgyRecoveryInput(t, host)

			// The checkpoint can be exported after the next input already carried recovery.
			agyTestAppend(t, file, tc.commandExport+
				`{"step_index":3,"type":"CHECKPOINT","source":"SYSTEM","created_at":"2026-11-21T10:00:03Z"}`+"\n"+
				`{"step_index":4,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Follow up"}`+"\n")
			row.Rev++
			refreshAgyRecoveryRow(t, n, host, row)
			st, _ := n.state.get(id)
			n.mu.Lock()
			_, hasBaseline := n.ctxSent[id]
			n.mu.Unlock()
			if st.RecoveryPending != "" || !hasBaseline {
				t.Fatalf("late explicit checkpoint left recovery pending = %t, snapshot baseline = %t", st.RecoveryPending != "", hasBaseline)
			}

			agyTestAppend(t, file, `{"step_index":5,"type":"CHECKPOINT","source":"SYSTEM","created_at":"2026-11-21T10:00:05Z"}`+"\n")
			row.Rev++
			refreshAgyRecoveryRow(t, n, host, row)
			if st, _ := n.state.get(id); st.RecoveryPending == "" {
				t.Fatal("the next native checkpoint did not arm recovery")
			}
		})
	}
}

func TestAgyNonAssistantCompactionLeavesContextAlone(t *testing.T) {
	n, host := agyRecoveryRuntime(t)
	const id = "agy-" + agyTestID
	cwd := filepath.Join(n.home, "project")
	n.state.put(id, sessionState{Cwd: cwd, Launcher: agyAgent})
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, agyRecoveryHistory)
	row := proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusDone, Rev: 1, StartedByPersona: true}
	refreshAgyRecoveryRow(t, n, host, row)
	agyTestAppend(t, file, `{"step_index":2,"type":"CHECKPOINT","source":"SYSTEM","created_at":"2026-11-21T10:00:02Z"}`+"\n")
	row.Rev++
	refreshAgyRecoveryRow(t, n, host, row)
	if st, _ := n.state.get(id); st.RecoveryPending != "" {
		t.Fatal("a non-assistant session armed recovery")
	}
}
