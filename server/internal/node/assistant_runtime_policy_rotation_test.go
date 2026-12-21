//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// A runtime that starts a new native session when a conversation's policy changes (caps.supervision_policy_rotates,
// OpenCode 2.x): the node sends that input with the full context and the compaction recovery. Both sides decide with
// the cases in spec/fixtures/runtime-policy-rotation; the OpenCode companion replays the same file
// (integrations/opencode/test/supervision-rotate.test.js).

type rotationCase struct {
	Name    string `json:"name"`
	Running struct {
		Policy string `json:"policy"`
		Style  string `json:"style"`
	} `json:"running"`
	Sending struct {
		Policy string `json:"policy"`
		Style  string `json:"style"`
	} `json:"sending"`
	RunningText string `json:"running_text"`
	SendingText string `json:"sending_text"`
	Rotates     bool   `json:"rotates"`
}

func rotationCases(t *testing.T) []rotationCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "runtime-policy-rotation", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []rotationCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no rotation cases")
	}
	return file.Cases
}

func TestRuntimePolicyRotatesMatchesSharedCases(t *testing.T) {
	for _, c := range rotationCases(t) {
		running := joinInstructionRemainderAndPolicy(c.Running.Policy, c.Running.Style)
		sending := joinInstructionRemainderAndPolicy(c.Sending.Policy, c.Sending.Style)
		if running != c.RunningText || sending != c.SendingText {
			t.Fatalf("%s: the node joins %q and %q, the shared case says %q and %q", c.Name, running, sending, c.RunningText, c.SendingText)
		}
		if got := runtimePolicyRotates(true, true, sending, running); got != c.Rotates {
			t.Fatalf("%s: rotates %v, want %v", c.Name, got, c.Rotates)
		}
		if runtimePolicyRotates(false, true, sending, running) || runtimePolicyRotates(true, false, sending, running) {
			t.Fatalf("%s: rotated without a rotating runtime or without a policy on this input", c.Name)
		}
	}
}

const rotationSession = "ses_rotation000000000000000000"

type rotationRuntime struct {
	t    *testing.T
	n    *Node
	host *fakeRuntime
	dir  string

	mu        sync.Mutex
	recovery  []string // the recovery_id of each assistant.context request, "" for none
	resetNext bool     // the next session.send answers context_reset
}

func newRotationRuntime(t *testing.T, rotating bool) *rotationRuntime {
	n, hub := runtimeNode(t)
	r := &rotationRuntime{t: t, n: n}
	hub.mu.Lock()
	hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
		switch method {
		case "assistant.context":
			var p struct {
				RecoveryID string `json:"recovery_id"`
			}
			_ = json.Unmarshal(params, &p)
			r.mu.Lock()
			r.recovery = append(r.recovery, p.RecoveryID)
			r.mu.Unlock()
			answer := map[string]any{"text": "CONTEXT_BLOCK"}
			if p.RecoveryID != "" {
				answer["recovery_id"], answer["recovery"] = p.RecoveryID, "RECOVERY_BLOCK"
			}
			return answer, nil, true
		case "assistant.lark":
			return map[string]any{}, nil, true
		case "mcp.tools":
			return map[string]any{"tools": []any{}}, nil, true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	caps := map[string]any{"start": true, "send": true, "interrupt": true, "assistant": true, "supervision_policy": true}
	if rotating {
		caps["supervision_policy_rotates"] = true
	}
	r.host = dialRuntime(t, n, map[string]any{"runtime": "opencode", "name": "OpenCode", "launcher": "opencode", "caps": caps})
	r.dir = filepath.Join(n.home, ".persona", "assistant")
	r.host.answer = func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{"session": map[string]any{"session_id": rotationSession, "cwd": r.dir, "status": "idle"}}, nil
		case "session.send":
			r.mu.Lock()
			reset := r.resetNext
			r.resetNext = false
			r.mu.Unlock()
			if reset {
				return map[string]any{"context_reset": true}, nil
			}
			return map[string]any{}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	return r
}

func (r *rotationRuntime) send(text, policy, style string) {
	r.t.Helper()
	p := map[string]any{"launcher": "opencode", "cwd": r.dir, "text": text, "supervision_instructions": policy, "style_instructions": style}
	if _, ok := r.n.state.get(rotationSession); ok {
		p["session_id"] = rotationSession
	}
	if _, err := nodeCall(r.t, r.n, "assistant.send", p); err != nil {
		r.t.Fatal(err)
	}
	r.idle()
}

// idle lists the session as idle, as a runtime does when its turn ends, so the next policy change is not refused as busy.
func (r *rotationRuntime) idle() {
	r.t.Helper()
	_ = r.host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": rotationSession, "cwd": r.dir, "status": "idle"},
	}})
	waitFor(r.t, "session idle", func() bool { return listed(r.t, r.n)[rotationSession].Status == "idle" })
}

// lastContext is the context the last session.send carried.
func (r *rotationRuntime) lastContext() string {
	r.t.Helper()
	sends := r.host.got("session.send")
	if len(sends) == 0 {
		r.t.Fatal("no session.send")
	}
	var p struct {
		Context string `json:"context"`
	}
	if err := json.Unmarshal(sends[len(sends)-1], &p); err != nil {
		r.t.Fatal(err)
	}
	return p.Context
}

func (r *rotationRuntime) recoveryPending() bool {
	st, _ := r.n.state.get(rotationSession)
	return st.RecoveryPending != ""
}

func TestRotatingRuntimeGetsFullContextWithItsNewSession(t *testing.T) {
	r := newRotationRuntime(t, true)
	r.send("first", "POLICY_A", "")
	r.send("same policy", "POLICY_A", "")
	if strings.Contains(r.lastContext(), "RECOVERY_BLOCK") || r.recoveryPending() {
		t.Fatal("an unchanged policy must not reset the conversation's context")
	}
	for _, step := range []struct{ name, policy, style string }{
		{"changed policy", "POLICY_B", ""},
		{"changed style card", "POLICY_B", "CARD_A"},
		{"demotion", "", ""},
	} {
		r.send(step.name, step.policy, step.style)
		if !strings.Contains(r.lastContext(), "RECOVERY_BLOCK") {
			t.Fatalf("%s: the input that starts a new native session must carry the compaction recovery, got %q", step.name, r.lastContext())
		}
		r.send("after "+step.name, step.policy, step.style)
		if strings.Contains(r.lastContext(), "RECOVERY_BLOCK") {
			t.Fatalf("after %s: the recovery goes with one input only", step.name)
		}
	}
}

func TestNonRotatingRuntimeKeepsContextWhenPolicyChanges(t *testing.T) {
	r := newRotationRuntime(t, false)
	r.send("first", "POLICY_A", "")
	r.send("changed", "POLICY_B", "CARD_A")
	if strings.Contains(r.lastContext(), "RECOVERY_BLOCK") || r.recoveryPending() {
		t.Fatal("a runtime that keeps its native session keeps the context")
	}
}

func TestUnexpectedContextResetResendsEverythingNext(t *testing.T) {
	r := newRotationRuntime(t, true)
	r.send("first", "POLICY_A", "")
	r.mu.Lock()
	r.resetNext = true
	r.mu.Unlock()
	r.send("same policy, but the runtime started a new session", "POLICY_A", "")
	if !r.recoveryPending() {
		t.Fatal("context_reset the node did not expect must leave a recovery pending")
	}
	r.send("next", "POLICY_A", "")
	if !strings.Contains(r.lastContext(), "RECOVERY_BLOCK") {
		t.Fatalf("the input after an unexpected reset must carry the recovery, got %q", r.lastContext())
	}
}
