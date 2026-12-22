package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A node that has no write-boundary policy to go by (its fetch from the manager fails) checks a conversation started
// with the boundary as under an enforced boundary with no writable roots: its writes are refused as unverifiable, a
// read-only command still runs. A policy fetched with the boundary off lets the writes through again, and a
// conversation without the boundary is unchanged.
func TestWriteBoundaryWithoutAPolicy(t *testing.T) {
	n, hub := runtimeNode(t)
	hub.mu.Lock()
	hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
		if method == "assistant.lark" {
			return nil, errors.New("the manager cannot answer now"), true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	outside := filepath.Join(t.TempDir(), "notes.txt")
	cwd := t.TempDir()
	hook := func(tool string, input map[string]any) json.RawMessage {
		b, _ := json.Marshal(hookInput{HookEventName: "PreToolUse", ToolName: tool, ToolInput: hookFixturePayload(input), SessionID: "wb-no-policy", Cwd: cwd})
		return b
	}
	decision := func(t *testing.T, input json.RawMessage, protected bool) string {
		t.Helper()
		resp, err := n.handleHook(context.Background(), sockRequest{Kind: "hook", Input: input, WriteBoundary: protected})
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Specific struct {
				Decision string `json:"permissionDecision"`
				Reason   string `json:"permissionDecisionReason"`
			} `json:"hookSpecificOutput"`
		}
		b, _ := json.Marshal(resp)
		_ = json.Unmarshal(b, &out)
		if out.Specific.Decision == "deny" && out.Specific.Reason != i18n.T(i18n.From(context.Background()), "node-write-boundary.policy_unknown") {
			t.Fatalf("refused with %q, want the no-policy reason", out.Specific.Reason)
		}
		return out.Specific.Decision
	}
	edit := hook("Edit", map[string]any{"file_path": outside, "old_string": "a", "new_string": "b"})
	write := hook("Bash", map[string]any{"command": "touch " + outside})
	read := hook("Bash", map[string]any{"command": "ls -la"})

	for _, tc := range []struct {
		name      string
		input     json.RawMessage
		protected bool
		deny      bool
	}{
		{name: "protected Edit", input: edit, protected: true, deny: true},
		{name: "protected Bash read", input: read, protected: true},
		{name: "unprotected Edit", input: edit},
		{name: "unprotected Bash write", input: write},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decision(t, tc.input, tc.protected); (got == "deny") != tc.deny {
				t.Fatalf("decision %q, want deny=%v", got, tc.deny)
			}
		})
	}

	t.Run("a policy fetched with the boundary off", func(t *testing.T) {
		n.setPolicy(proto.AssistantLark{}, time.Now())
		if got := decision(t, edit, true); got == "deny" {
			t.Fatal("a protected Edit was refused under a fetched policy with the boundary off")
		}
	})
}

// A Claude process taken out (stopped, replaced, reaped) leaves the boundary it was started with for its replacement
// while the node has no policy to go by, however many starts that takes; a start with a known policy uses that policy
// and forgets the kept one.
func TestWriteLaunchPolicyWithoutAPolicy(t *testing.T) {
	n, _ := testNode(t) // no manager: nothing can be fetched
	main := modelExecution{IsMain: true}
	ctx := context.Background()
	if policy, known := n.assistantWriteLaunchPolicyKnown(ctx, main); !policy.IsZero() || known {
		t.Fatalf("no policy fetched: got %+v known=%v, want none and unknown", policy, known)
	}
	enforced := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	n.mu.Lock()
	n.processes.Register("conv", "", &assistantProc{id: "conv", agent: "claude", writeLaunchPolicy: enforced, exited: make(chan struct{})})
	n.processes.Register("codex-conv", "", &assistantProc{id: "codex-conv", agent: "codex", writeLaunchPolicy: enforced, exited: make(chan struct{})})
	n.takeAssistantLocked("conv")
	n.takeAssistantLocked("codex-conv")
	n.mu.Unlock()
	for range 2 { // a start that fails and is tried again keeps it
		if got := n.launchWritePolicy(ctx, "conv", main); !got.Equal(enforced) {
			t.Fatalf("replacement of a protected process without a policy starts with %+v, want %+v", got, enforced)
		}
	}
	if got := n.launchWritePolicy(ctx, "codex-conv", main); !got.Equal(enforced) { // Codex's is kept as Claude's
		t.Fatalf("replacement of a protected Codex process without a policy starts with %+v, want %+v", got, enforced)
	}
	if got := n.launchWritePolicy(ctx, "conv", modelExecution{}); !got.IsZero() { // not started as the main conversation
		t.Fatalf("a start that is not the main conversation's took the kept boundary %+v", got)
	}
	if got := n.launchWritePolicy(ctx, "conv", main); !got.Equal(enforced) {
		t.Fatalf("a start that is not the main conversation's dropped what was kept: %+v", got)
	}
	// A process that crashes is taken out by its exit, not by a stop: its replacement keeps the boundary too.
	crashed := &assistantProc{id: "crashed", agent: "claude", writeLaunchPolicy: enforced, exited: make(chan struct{})}
	n.mu.Lock()
	n.processes.Register("crashed", "", crashed)
	n.mu.Unlock()
	n.detachReaped(crashed, "crashed", "", nil)
	if got := n.launchWritePolicy(ctx, "crashed", main); !got.Equal(enforced) {
		t.Fatalf("replacement of a crashed protected process starts with %+v, want %+v", got, enforced)
	}
	n.setPolicy(n.policyConfig(), time.Now()) // a policy fetched, with the boundary off
	if got := n.launchWritePolicy(ctx, "conv", main); !got.IsZero() {
		t.Fatalf("a known policy with the boundary off started with %+v", got)
	}
	n.setPolicy(n.policyConfig(), time.Time{}) // unknown again: what was kept is gone
	if got := n.launchWritePolicy(ctx, "conv", main); !got.IsZero() {
		t.Fatalf("a start after a known policy still used the kept boundary %+v", got)
	}
}

// What is kept for the replacements of protected Claude processes outlives the connection: a resident node's next
// connection starts them with it, whether the process ended before the connection did, at the hand-over, or between the
// two connections.
func TestWriteLaunchPolicyKeptAcrossConnections(t *testing.T) {
	before, _ := testNode(t)
	enforced := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	k := newAssistantKeeper()
	stopped := &assistantProc{id: "stopped", agent: "claude", writeLaunchPolicy: enforced, exited: make(chan struct{})}
	stopped.reaped.Store(true) // a process that cannot be kept is stopped at the hand-over
	before.mu.Lock()
	before.policy.Keep("ended-before", enforced)
	stop := k.keep(before, map[string]*assistantProc{"stopped": stopped})
	before.mu.Unlock()
	if len(stop) != 1 {
		t.Fatalf("hand-over stops %d processes, want 1", len(stop))
	}
	between := &assistantProc{id: "between", agent: "claude", writeLaunchPolicy: enforced, exited: make(chan struct{})}
	k.mu.Lock()
	k.sessions.Set("between", between)
	k.mu.Unlock()
	k.forget(between, false) // exited between the two connections

	if got := before.launchWritePolicy(context.Background(), "ended-before", modelExecution{IsMain: true}); !got.Equal(enforced) {
		t.Fatalf("a start still under way on the old connection lost the kept boundary: %+v", got)
	}

	after, _ := testNode(t) // no manager: no policy to go by
	k.adopt(after)
	main := modelExecution{IsMain: true}
	for _, id := range []string{"ended-before", "stopped", "between"} {
		if got := after.launchWritePolicy(context.Background(), id, main); !got.Equal(enforced) {
			t.Errorf("%s: the next connection starts its replacement with %+v, want %+v", id, got, enforced)
		}
	}
}

// A cold compaction starts the main conversation as the main one, with its write boundary, even when its stored state
// lacks the mark: by the manager's word, or, when the manager gives no decision of its own, by the boundary kept for it;
// the manager's word that it is not the main conversation forgets that.
func TestCompactStartsMainWithoutTheStoredMark(t *testing.T) {
	n, _ := testNode(t)
	n.policy.Keep("kept", proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce})
	for _, tc := range []struct {
		name     string
		id       string
		stored   bool
		current  modelExecution
		answered bool
		want     bool
	}{
		{"stored as main", "plain", true, modelExecution{}, true, true},
		{"the manager says main", "plain", false, modelExecution{IsMain: true}, true, true},
		{"an empty answer, a boundary kept", "kept", false, modelExecution{}, true, true},
		{"no answer, a boundary kept", "kept", false, modelExecution{}, false, true},
		{"no answer, nothing kept", "plain", false, modelExecution{}, false, false},
		{"stored as main, the manager says not main", "plain", true, modelExecution{OriginKnown: true}, true, false},
		{"the manager says not main", "kept", false, modelExecution{OriginKnown: true}, true, false}, // and forgets it
		{"no answer after the manager said not main", "kept", false, modelExecution{}, false, false},
	} {
		if got := n.startsAsMain(tc.id, tc.stored, tc.current, tc.answered); got != tc.want {
			t.Errorf("%s: main=%v, want %v", tc.name, got, tc.want)
		}
	}
}
