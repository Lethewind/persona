package claude

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type activityHost struct{ BgHost }

func (activityHost) PaneEnvOfPID(int) map[string]string            { return map[string]string{"pane": "w1:p1"} }
func (activityHost) EnginePaneRefs(env map[string]string) []string { return []string{env["pane"]} }
func (activityHost) LastPane(string) string                        { return "w1:p1" }
func (activityHost) HostKindEnabled(string) bool                   { return true }
func (activityHost) ClaudeAgentInRefs([]string) bool               { return false }

func TestBusyCLIPaneActivity(t *testing.T) {
	f := NewBgFlow(activityHost{})
	const id = "00000000-0000-4000-8000-000000000001"
	live := BgProc{sessionID: id, pid: 42, kind: "interactive", entrypoint: "cli", status: "busy"}
	row := proto.Session{Agent: "claude", SessionID: id, PaneID: "w1:p1", Status: proto.StatusUnknown}
	for _, tc := range []struct {
		name string
		edit func(*BgProc)
	}{
		{"idle", func(c *BgProc) { c.status = "idle" }},
		{"waiting", func(c *BgProc) { c.status = "waiting" }},
		{"spare", func(c *BgProc) { c.spare = true }},
		{"parked", func(c *BgProc) { c.parkedJobID = "job" }},
		{"background", func(c *BgProc) { c.kind = "bg" }},
		{"SDK", func(c *BgProc) { c.entrypoint = "sdk-go" }},
		{"missing PID", func(c *BgProc) { c.pid = 0 }},
	} {
		c := live
		tc.edit(&c)
		rows := []proto.Session{row}
		f.recoverPaneActivity(rows, []BgProc{c})
		if rows[0].Status != row.Status || f.unplacedBusyCLI(c) {
			t.Errorf("%s counted as busy", tc.name)
		}
	}
	for _, status := range []string{proto.StatusUnknown, proto.StatusOffline, "", proto.StatusBlocked, proto.StatusIdle, proto.StatusDone, proto.StatusInterrupted} {
		rows := []proto.Session{row, row, row}
		rows[0].Status = status
		rows[1].PaneID = "w1:p2"
		rows[2].SessionID = "00000000-0000-4000-8000-000000000002"
		f.recoverPaneActivity(rows[:1], []BgProc{live})
		f.recoverPaneActivity(rows[1:], []BgProc{live})
		want := status
		if status == proto.StatusUnknown || status == proto.StatusOffline || status == "" {
			want = proto.StatusWorking
		}
		if rows[0].Status != want || rows[1].Status != row.Status || rows[2].Status != row.Status {
			t.Errorf("host status %q became %q, wrong pane %q, wrong session %q", status, rows[0].Status, rows[1].Status, rows[2].Status)
		}
	}
	if !f.unplacedBusyCLI(live) {
		t.Fatal("lost the last known pane of a busy session")
	}
}
