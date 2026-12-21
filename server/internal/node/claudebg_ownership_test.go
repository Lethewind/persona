//go:build !node_shard || node_claude

package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDrivenClaudePaneOwnership(t *testing.T) {
	pid := os.Getpid()
	mark := procStartMark(pid)
	_, start, _ := strings.Cut(mark, ":")
	verified := start != "" && claudeFileStart(start) == mark
	for _, tc := range []struct {
		name, session, start, kind string
		argvOnly, competing, want  bool
	}{
		{name: "clear or resume with lagging pane", session: sidA, start: start, want: verified},
		{name: "reused PID", session: sidA, start: start + "1"},
		{name: "missing start", session: sidA},
		{name: "true other session", session: sidB, start: start},
		{name: "argv alone cannot override ownership", argvOnly: true},
		{name: "another live session in same pane", session: sidA, start: start, competing: true},
		{name: "another runtime owns the pane", session: sidA, start: start, kind: "codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			writeFile := func(pid int, session, start string) {
				t.Helper()
				dir := filepath.Join(home, ".claude", "sessions")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				b, err := json.Marshal(map[string]any{"sessionId": session, "procStart": start, "kind": "interactive", "entrypoint": "cli"})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", pid)), b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.argvOnly {
				writeFile(pid, tc.session, tc.start)
			}
			otherPID := 0
			if tc.competing {
				if !verified {
					t.Skip("session-file start verification unavailable")
				}
				otherPID = os.Getppid()
				if otherPID <= 1 || procStartMark(otherPID) == "" {
					t.Skip("parent process identity unavailable")
				}
				_, otherStart, _ := strings.Cut(procStartMark(otherPID), ":")
				writeFile(otherPID, sidB, otherStart)
			}
			kind := tc.kind
			if kind == "" {
				kind = "claude"
			}
			seedAgents(t, n, f, agentOf(kind, sidB, proto.StatusIdle, "w1:p1", "w1:t1", "w1", home, ""))
			stubPaneEnvOfPID(t, func(p int) map[string]string {
				if p == pid || p == otherPID {
					return map[string]string{"HERDR_PANE_ID": "w1:p1"}
				}
				return nil
			})
			stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) {
				return map[int][]string{pid: {"claude", "--resume", sidA}}, true, true
			})
			pane, ok := n.drivenClaudePane(sidA)
			if ok != tc.want || (ok && pane != "w1:p1") {
				t.Fatalf("drivenClaudePane = (%q, %v), want allowed %v", pane, ok, tc.want)
			}
			if verified && tc.name == "clear or resume with lagging pane" {
				if pane, ok := n.drivenClaudePane(sidB); ok {
					t.Fatalf("old session adopted transitioned pane %q", pane)
				}
			}
		})
	}
}
