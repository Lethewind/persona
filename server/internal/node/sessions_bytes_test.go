//go:build !node_shard || node_session

package node

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// sentRows is rows sessions as a busy machine sends them in sessions.changed, about 700 bytes each.
func sentRows(rows int) []proto.Session {
	list := make([]proto.Session, rows)
	reply := strings.Repeat("The build passes and every test is green; the branch is ready for review. ", 3)[:200]
	for i := range list {
		list[i] = proto.Session{SessionID: listID(i), Agent: "claude", Launcher: "claude", Host: "herdr", Status: proto.StatusIdle,
			PaneID: fmt.Sprintf("w%d:p%d", i/8, i), Title: fmt.Sprintf("Fix the flaky upload test %d", i), Cwd: fmt.Sprintf("/work/repo%d", i%6),
			RepoRoot: fmt.Sprintf("/work/repo%d", i%6), Worktree: fmt.Sprintf("/work/repo%d", i%6), Branch: "main", Model: "claude-sonnet-4-5",
			LastText: reply, AsksRead: true, ContextTokens: int32(41000 + i), ContextWindow: 200000, UpdatedAt: listT0.Add(time.Duration(i) * time.Second),
			Rev: int64(20000 + 37*i)}
	}
	return list
}

// A node with no session, or none its scope keeps, lists null, not [], as it always did: the manager takes [] from a
// sessions.list as its list emptied and null as no list given (devices.go).
func TestSessionListOfNoneSendsNull(t *testing.T) {
	for _, rows := range []int{0, 5} {
		n := runtimeListNode(t, rows)
		if rows > 0 { // every row outside the scope
			n.sessionScope = &nodeSessionScope{dir: "/nowhere", claude: filepath.Join(n.home, ".claude"), codex: filepath.Join(n.home, ".codex")}
		}
		w := &wireRec{}
		n.peer = rpc.New("n", w)
		n.sendSessions(n.sessionList(context.Background(), false), false, false, 0)
		got := w.changed()
		if want := `{"event":"sessions.changed","params":{"sessions":null}}` + "\n"; len(got) != 1 || string(got[0]) != want {
			t.Errorf("%d rows, none kept: wrote %q, want %q", rows, got, want)
		}
	}
}
