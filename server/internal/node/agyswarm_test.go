//go:build !node_shard || node_agy

package node

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A Swarm's working workers are its coordinator's background work (#34430) until they wait or their agy is gone.
func TestAgySwarmWorkersKeepTheirCoordinatorAtWork(t *testing.T) {
	const build = agyTestID + "/swarm/build"
	for _, c := range []struct {
		name, mode, status, report string // build's wake mode; the companion's row and agy_acp_active, "" for a pane
		lock                       agyLockState
		working                    bool
	}{
		{name: "pane, one works", mode: "working", working: true},
		{name: "pane, all wait", mode: "all"},
		{name: "companion runs it", mode: "working", status: "done", report: "true", working: true},
		{name: "companion's agy exited", mode: "working", status: "done", report: "false", lock: agyLockMissing},
		{name: "a terminal runs it", mode: "working", status: "idle", report: "false", lock: agyLockHeld, working: true},
		{name: "companion stopped it", mode: "working", status: "offline", report: "true"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, herdr, home := herdrNode(t)
			t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
			withAgyLockSweep(t, c.lock, nil)
			withAgyPresenceHooks(t, func(string) agyLockState { return c.lock }, nil)
			agyTestFile(t, n.agyDataRoot(), agyTestID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Start"}`+"\n")
			row := map[bool]string{true: agyTestRow, false: "agy-" + agyTestID}[c.status == ""]
			path := filepath.Join(n.agyDataRoot(), "brain", agyTestID, agySwarmMembersPath)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			agyTestWrite(t, path, `{"members":{"build":{"role":"worker","phase":"RUNNING","wake_mode":"`+c.mode+`"},
				"review":{"role":"worker","phase":"RUNNING","wake_mode":"mentions"}}}`)
			if c.status == "" {
				seedAgents(t, n, herdr, agyTestAgent(agyTestPane, home, agyTestID))
				info, _ := agyTestCall(t, n, "session.info", row, nil).(map[string]any)["swarm_workers"].([]agySwarmWorker)
				if want := map[bool]proto.SwarmMemberState{true: proto.SwarmMemberStateWorking, false: proto.SwarmMemberStateWaiting}[c.working]; len(info) != 2 || info[0].State != want {
					t.Fatalf("swarm workers = %+v, want build %s", info, want)
				}
			} else {
				(&RuntimeHost{reg: n.runtimes}).event(newAgyCompanion(n), "runtime.sessions", fmt.Appendf(nil,
					`{"sessions":[{"session_id":%q,"cwd":%q,"status":%q,"agy_acp_active":%s}]}`, row, home, c.status, c.report))
			}
			got := listed(t, n)[row].Background
			if slices.ContainsFunc(got, func(b proto.BackgroundTask) bool { return b.ID == build }) != c.working || len(got) > 1 {
				t.Fatalf("background work = %+v, want build working %v", got, c.working)
			}
		})
	}
}
