package taskapp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestStoppedForReview(t *testing.T) {
	history := proto.Session{Status: proto.StatusOffline, SourceKind: "codex_history"}
	archived := proto.Session{Status: proto.StatusOffline, Archived: true}
	for _, tc := range []struct {
		name string
		row  proto.Session
		want bool
	}{
		{"history", history, true},
		{"archived", archived, true},
		{"read-only terminal exit", proto.Session{Status: proto.StatusOffline, Capabilities: &proto.SessionCapabilities{Read: true, StopCause: proto.StopExit}}, true},
		{"network loss", proto.Session{Status: proto.StatusOffline}, false},
		{"unknown runtime", proto.Session{Status: proto.StatusUnknown, Archived: true}, false},
		{"interactive idle", proto.Session{Status: proto.StatusIdle, Archived: true}, false},
		{"working", proto.Session{Status: proto.StatusWorking, Archived: true}, false},
		{"conflicting state", proto.Session{Status: proto.StatusOffline, Archived: true, State: proto.StateWorking}, false},
		{"identity conflict", proto.Session{Status: proto.StatusOffline, Archived: true, SourceKind: "identity_conflict"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := stoppedForReview(tc.row); got != tc.want {
				t.Fatalf("stopped = %v, want %v", got, tc.want)
			}
		})
	}
	for name, change := range map[string]func(*proto.Session){
		"send":             func(c *proto.Session) { c.Capabilities.Send = true },
		"restart":          func(c *proto.Session) { c.Capabilities.StopCause = proto.StopRestart },
		"takeover running": func(c *proto.Session) { c.Capabilities.Takeover = &proto.CodexTakeover{Running: true} },
		"pane":             func(c *proto.Session) { c.PaneID = "pane" },
		"queued":           func(c *proto.Session) { c.QueuedRelayed = 1 },
		"pending input":    func(c *proto.Session) { c.Undelivered = &[]proto.UndeliveredMessage{{State: proto.UndeliveredWaiting}} },
		"starting":         func(c *proto.Session) { c.Starting = true },
		"question":         func(c *proto.Session) { c.PendingInteractions = 1 },
		"retry":            func(c *proto.Session) { c.TurnErrorResumes = true },
		"background":       func(c *proto.Session) { c.BackgroundWorking = true },
		"compacting":       func(c *proto.Session) { c.Compaction = &proto.Compaction{State: proto.CompactionRunning} },
	} {
		t.Run(name, func(t *testing.T) {
			c := history
			c.Archived = true
			c.Capabilities = &proto.SessionCapabilities{Read: true}
			change(&c)
			if stoppedForReview(c) {
				t.Fatal("archive hid pending or recoverable work")
			}
		})
	}
}

func TestReviewStopsRequiresEveryLinkAndCurrentConnection(t *testing.T) {
	a := proto.Session{SessionID: "old", Status: proto.StatusOffline, SourceKind: "codex_history"}
	b := proto.Session{SessionID: "peer", Status: proto.StatusOffline, Archived: true}
	rows := []proto.Session{a, b}
	var live proto.Session
	fresh, complete, queued, epoch := true, true, 0, uint64(1)
	check := func() func() bool {
		return ReviewStops(t.Context(), 2, func(i int) (string, string) { return "box", []string{"old", "peer"}[i] },
			func(context.Context, string) ([]proto.Session, map[string]bool, bool, error) {
				return rows, nil, complete, nil
			},
			func(string, string) (proto.Session, bool, error) { return live, live.SessionID != "", nil },
			func(string) bool { return fresh }, func(string) (uint64, time.Time) { return epoch, time.Time{} },
			func(string) int { return queued }, func(proto.Session) bool { return false })
	}
	proof := check()
	if proof == nil || !proof() {
		t.Fatal("two stopped workers must permit review")
	}
	live = proto.Session{SessionID: "peer", Status: proto.StatusWorking}
	if proof() {
		t.Fatal("missed a start before the turn callback")
	}
	live = proto.Session{}
	queued = 1
	if proof() {
		t.Fatal("ignored a new relay")
	}
	queued = 0
	epoch++
	if proof() {
		t.Fatal("reused proof after reconnect")
	}
	fresh = false
	if check() != nil {
		t.Fatal("stale machine")
	}
	fresh, complete = true, false
	if check() != nil {
		t.Fatal("partial list")
	}
	complete = true
	rows = rows[:1]
	if check() != nil {
		t.Fatal("missing peer")
	}
	for _, status := range []string{proto.StatusWorking, proto.StatusIdle, proto.StatusDone} {
		peer := proto.Session{SessionID: "peer", Title: "Live worker", Status: status}
		rows = []proto.Session{a, peer}
		if check() != nil {
			t.Fatalf("accepted %s peer", status)
		}
		err := ResumedReviewError("task", rows, rows, false, 2, func(i int) (string, string, string, bool) {
			return "box", rows[i].SessionID, "", false
		}, func(c proto.Session) (bool, bool, bool) { return c.Status != proto.StatusWorking, false, false })
		if !strings.Contains(err.Error(), "Live worker") {
			t.Fatalf("missing %s peer in %v", status, err)
		}
	}
	alias := proto.Session{SessionID: "live", Status: proto.StatusWorking}
	alias.SetAliases([]string{"old"})
	rows = []proto.Session{a, b, alias}
	if check() != nil {
		t.Fatal("history masked a working alias")
	}
	if ReviewStops(t.Context(), 0, nil, nil, nil, nil, nil, nil, nil) != nil {
		t.Fatal("ReviewStops(count=0) must remain nil")
	}
}

func TestReviewNoActiveAgents(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	proof := ReviewNoActiveAgents(ctx, 1, 0, false, false, false, false)
	if proof == nil || !proof() {
		t.Fatal("released agent task with no in-flight work must permit explicit review")
	}
	for _, tc := range []struct {
		name             string
		total, active    int
		starting         bool
		settling         bool
		unconfirmedStart bool
		interrupted      bool
	}{
		{"never linked", 0, 0, false, false, false, false},
		{"active link remains", 2, 1, false, false, false, false},
		{"start in flight", 1, 0, true, false, false, false},
		{"settling in flight", 1, 0, false, true, false, false},
		{"unconfirmed start", 1, 0, false, false, true, false},
		{"interrupted round", 1, 0, false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ReviewNoActiveAgents(ctx, tc.total, tc.active, tc.starting, tc.settling, tc.unconfirmedStart, tc.interrupted) != nil {
				t.Fatalf("%s must refuse review bypass", tc.name)
			}
		})
	}
	cancel()
	if proof() {
		t.Fatal("cancelled context must invalidate proof")
	}
	if ReviewNoActiveAgents(ctx, 1, 0, false, false, false, false) != nil {
		t.Fatal("cancelled context must refuse before proof creation")
	}
}
