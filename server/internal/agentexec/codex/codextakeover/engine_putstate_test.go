package codextakeover

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestCommitPutStateKeepsLauncherCwdAndPane pins the W9-A4 split boundary:
// after a successful takeover the engine must hand the complete SessionState
// (launcher, cwd and pane) to PutState. The node leaf persists that whole
// value; passing only the pane dropped the launcher and working directory.
func TestCommitPutStateKeepsLauncherCwdAndPane(t *testing.T) {
	const (
		id   = "sess-takeover-1"
		cwd  = "/workspace/project"
		pane = "%12"
	)
	src := SourceInfo{Home: "/home/tester", Thread: "thread-1", Path: "/home/tester/.codex/sessions/rollout.jsonl"}
	now := time.Unix(1_700_000_000, 0)
	plan := NewPlan(
		proto.CodexTakeover{CanResume: true},
		"token-1", cwd, src.Path, "continue prompt", id, src, nil, now.Add(time.Minute),
	)
	store := stubPlanStore{plan: plan}

	var putCalls int
	var gotID string
	var gotState SessionState

	p := TakeoverPorts{
		Refusal: func(key string) error { return errors.New("refusal: " + key) },
		Now:     func() time.Time { return now },

		Source:        func(string) (SourceInfo, bool) { return src, true },
		SourceMatches: func(string, SourceInfo) bool { return true },
		Host:          func(context.Context) (context.Context, error) { return context.Background(), nil },

		DesktopConflict: func(SourceInfo) bool { return false },
		Writers:         func(SourceInfo) ([]WriterInfo, error) { return nil, nil },
		SharedArgv:      func(context.Context, SourceInfo) ([]string, error) { return []string{"codex"}, nil },
		HasLeadingEnvArg: func([]string, string) bool {
			return false
		},
		WriterLockHeld:    func(SourceInfo) bool { return false },
		SettledTranscript: func(context.Context, string) error { return nil },
		RestoreArchived:   func(context.Context, string) error { return nil },
		CodexPath:         func(string) string { return "" },

		LauncherFor: func(string) (any, error) { return "codex-launcher", nil },
		WorkspaceFor: func(context.Context, any, string) (string, error) {
			return cwd, nil
		},
		HomeArgv: func(argv []string, _ string) []string { return argv },
		ResumeCodex: func(context.Context, any, string, SessionState, []string, string, string, string) error {
			return nil
		},
		AgentPane:    func(string) (string, bool) { return pane, true },
		WaitTakeover: func(context.Context, string, string) error { return nil },
		PutState: func(id string, st SessionState) {
			putCalls++
			gotID = id
			gotState = st
		},
		SessionFor: func(string) *proto.Session { return &proto.Session{SessionID: id} },

		StartKind:     func(context.Context) string { return "terminal" },
		ResumeTabName: func(string) string { return "codex" },
	}

	out, err := Commit(context.Background(), id, "token-1", false, p, store)
	if err != nil {
		t.Fatalf("Commit returned error: %v", err)
	}
	if out == nil {
		t.Fatal("Commit returned a nil session")
	}
	if putCalls != 1 {
		t.Fatalf("PutState calls = %d, want exactly 1", putCalls)
	}
	if gotID != id {
		t.Errorf("PutState id = %q, want %q", gotID, id)
	}
	if gotState.Launcher != "codex" {
		t.Errorf("PutState Launcher = %q, want %q", gotState.Launcher, "codex")
	}
	if gotState.Cwd != cwd {
		t.Errorf("PutState Cwd = %q, want plan.Cwd %q", gotState.Cwd, cwd)
	}
	if gotState.Pane != pane {
		t.Errorf("PutState Pane = %q, want %q", gotState.Pane, pane)
	}
}

type stubPlanStore struct {
	plan Plan
}

func (s stubPlanStore) Put(Plan, time.Time, time.Duration) {}

func (s stubPlanStore) Consume(string) (Plan, bool) { return s.plan, true }
