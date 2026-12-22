package supervisequeue

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestIdleShellEvidence(t *testing.T) {
	now := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	row := func() proto.Session {
		return proto.Session{MachineID: "node", SessionID: "worker", Status: proto.StatusDone, State: proto.StateUnread,
			Background: []proto.BackgroundTask{{Kind: proto.BackgroundTaskKindShell, ID: "job", StartedAt: now.Add(-time.Hour)}}}
	}
	for _, waiting := range []bool{false, true} {
		c := row()
		c.BackgroundWaiting = waiting
		if key, live := IdleShell(c, now); !live || key != "" {
			t.Fatalf("waiting=%v: expected a live shell", waiting)
		}
	}
	for name, change := range map[string]func(*proto.Session){
		"missing":          func(c *proto.Session) { c.Background = nil },
		"unknown identity": func(c *proto.Session) { c.Background[0].ID = "" },
		"unknown start":    func(c *proto.Session) { c.Background[0].StartedAt = time.Time{} },
		"replacement":      func(c *proto.Session) { c.Background[0].StartedAt = now.Add(time.Second) },
		"monitor":          func(c *proto.Session) { c.Background[0].Kind = proto.BackgroundTaskKindMonitor },
		"daemon":           func(c *proto.Session) { c.Background[0].Daemon = true },
		"ambiguous":        func(c *proto.Session) { c.Background = append(c.Background, c.Background[0]) },
		"offline":          func(c *proto.Session) { c.State = proto.StateOffline },
		"question":         func(c *proto.Session) { c.PendingInteractions = 1 },
		"decision":         func(c *proto.Session) { c.Work = &proto.WorkState{On: proto.WaitUser} },
		"foreground":       func(c *proto.Session) { c.Status = proto.StatusWorking },
		"queued":           func(c *proto.Session) { c.Queued = []string{"input"} },
		"failed turn":      func(c *proto.Session) { c.TurnError = "failure" },
		"failed shell":     func(c *proto.Session) { c.Background[0].Status = proto.BackgroundTaskStatusFailed },
		"ended shell":      func(c *proto.Session) { c.Background[0].EndedAt = &now },
		"terminal observation": func(c *proto.Session) {
			c.SetBackgroundEnded([]proto.BackgroundTask{{ID: "job", Status: proto.BackgroundTaskStatusCompleted, EndedAt: &now}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := row()
			change(&c)
			for _, stall := range []proto.UnixTime32{0, proto.UnixTime32Of(now.Add(-time.Minute))} {
				c.BackgroundStalledSince = stall
				if key, live := IdleShell(c, now); live || key != "" {
					t.Fatalf("unexpected hold or dedup: %v %q", live, key)
				}
			}
		})
	}
}

func TestIdleShellStallIdentity(t *testing.T) {
	now := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	c := proto.Session{MachineID: "node", SessionID: "worker", Status: proto.StatusDone, State: proto.StateUnread,
		Background:             []proto.BackgroundTask{{ID: "job", Kind: proto.BackgroundTaskKindShell, StartedAt: now.Add(-time.Hour)}},
		BackgroundStalledSince: proto.UnixTime32Of(now.Add(-12 * time.Minute))}
	first, live := IdleShell(c, now)
	if first == "" || live {
		t.Fatal("first stall must be deliverable")
	}
	for _, name := range []string{"same", "machine", "session", "job", "start", "stall"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			next := c
			next.LastText = "another update"
			next.Background = []proto.BackgroundTask{c.Background[0]}
			switch name {
			case "machine":
				next.MachineID = "other"
			case "session":
				next.SessionID = "other"
			case "job":
				next.Background[0].ID = "other"
			case "start":
				next.Background[0].StartedAt = now.Add(-30 * time.Minute)
			case "stall":
				next.BackgroundStalledSince++
			}
			if key, live := IdleShell(next, now.Add(time.Minute)); live || key == "" || (key == first) != (name == "same") {
				t.Fatalf("wrong stall identity %q", key)
			}
		})
	}
}
