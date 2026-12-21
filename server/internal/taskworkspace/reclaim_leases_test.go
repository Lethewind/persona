package taskworkspace

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/repositorywire"
)

func TestReclaimLeaseAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Record)
	}{
		{"old node", func(reply *Record) { reply.ReconciledAttempt = 0 }},
		{"other attempt", func(reply *Record) { reply.ReclaimAttempt++ }},
		{"other operation", func(reply *Record) { reply.NodeOperationID = "other" }},
		{"other plan", func(reply *Record) { reply.Plan.Digest = "other" }},
		{"live use", func(reply *Record) { reply.Uses = []string{"launch_new"} }},
		{"live launch", func(reply *Record) { reply.Launch = &Launch{UseID: "launch_old"} }},
		{"invalid checkout", func(reply *Record) { reply.Repositories = []Instance{{}} }},
		{"acknowledged", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testWorkspaceRecord("cleaning", []string{"launch_old"}, nil)
			r.ReclaimClaim = &ReclaimClaim{Attempt: 7, PriorState: repositorywire.WorkspaceReclaimFromReady}
			reply := *testWorkspaceRecord("ready", nil, nil)
			reply.ReclaimAttempt, reply.ReconciledAttempt = 7, 7
			if tc.change != nil {
				tc.change(&reply)
			}
			r.ApplyReclaimReply(time.Now(), reply)
			if (len(r.Uses) == 0) != (tc.change == nil) {
				t.Fatalf("unexpected lease state: %+v", r)
			}
		})
	}
}

func TestSelectedReclaimAuditAndActivationBoundary(t *testing.T) {
	closed := time.Now().UTC().Add(-time.Hour)
	window := ReclaimWindow{Setting: RetentionSetting{Since: closed.Add(time.Minute)}, Cutoff: time.Now()}
	if window.Includes(closed) {
		t.Fatal("automatic sweep included pre-activation task")
	}
	r := testWorkspaceRecord("cleaning", []string{"launch_old"}, nil)
	r.ReclaimClaim = &ReclaimClaim{
		Attempt: -9, PriorState: repositorywire.WorkspaceReclaimFromReady, StartedAt: time.Now().UTC(),
		Selected: []repositorywire.StorageTarget{{ResourceID: "selected"}},
	}
	reply := *testWorkspaceRecord("ready", nil, nil)
	reply.ReclaimAttempt, reply.ReconciledAttempt = 9, 9
	reply.StorageRemovals = []repositorywire.StorageRemoval{{ResourceID: "selected", Removed: true}}
	r.ApplyReclaimReply(closed, reply)
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var saved Record
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	audit := saved.LastSelection
	if saved.ReclaimClaim != nil || saved.ReconciledAttempt != 9 || len(saved.Uses) != 0 || audit == nil ||
		!audit.ClosedAt.Equal(closed) || audit.Attempt != 9 || audit.StartedAt.IsZero() ||
		len(audit.Targets) != 1 || audit.Targets[0].ResourceID != "selected" || len(audit.Results) != 1 || !audit.Results[0].Removed {
		t.Fatalf("lost confirmed selection: %s", data)
	}
}

func TestReleaseStoppedUsesProtectsConcurrentStartWithSession(t *testing.T) {
	r := testWorkspaceRecord("ready", []string{"launch_old"}, nil)
	obs := testWorkspaceRecord("ready", r.Uses, &Launch{UseID: r.Uses[0], SessionID: "old"})
	err := ReleaseStoppedUses(t.Context(), r, "", false,
		func(context.Context) (*Record, error) { return obs, nil },
		func(context.Context, string) error {
			t.Fatal("released during start")
			return nil
		},
		nil)
	if err == nil {
		t.Fatal("concurrent start was ignored")
	}
	for _, use := range []string{"manual", "launch_", "launch_invalid/use"} {
		r.Uses = []string{"launch_old", use}
		if r.OnlyLaunchUses() {
			t.Fatalf("unrecognized use %q permitted reconciliation", use)
		}
	}
}
