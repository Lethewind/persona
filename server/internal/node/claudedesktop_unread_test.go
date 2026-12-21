//go:build !node_shard || node_claude

package node

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The desktop app's resting session is listed done (Unread) when its last turn ended unseen, idle once seen; a working
// one stays working, and a claude in another terminal stays idle, even one the app's index names.
func TestOutsideDesktopClaudeListedUnreadUntilSeen(t *testing.T) {
	n, _, home := herdrNode(t)
	noPaneEnv(t)
	_, third := useDesktopDirs(t)
	at := false
	attended(t, &at)
	now := time.Now().UnixMilli()
	for _, id := range []string{sidA, sidB} {
		writeTranscript(t, home, home, id, time.Now(),
			`{"type":"user","uuid":"u1","timestamp":"2026-11-13T09:00:00Z","cwd":"`+home+`","sessionId":"`+id+`","message":{"role":"user","content":"tidy the docs"}}`,
			strings.Repeat(" ", 4096))
	}
	writeDesktopEntry(t, third, "a", sidA, false, nil, desktopTimes(now-60_000, now-5_000))
	// sidB is a desktop session resumed in a terminal (claude --resume): the app's index names it, but it runs there.
	writeDesktopEntry(t, third, "b", sidB, false, nil, desktopTimes(now-90_000, now-5_000))
	desktop := map[string]any{"sessionId": sidA, "cwd": home, "kind": "interactive", "entrypoint": "claude-desktop-3p", "status": "idle"}
	writeClaudeProc(t, home, os.Getpid(), desktop)
	writeClaudeProc(t, home, os.Getppid(), map[string]any{"sessionId": sidB, "cwd": home, "kind": "interactive", "entrypoint": "cli", "status": "idle"})

	rows := byID(listSessions(t, n))
	if s := rows[sidA]; s.SourceKind != proto.SourceClaudeDesktop || s.Status != proto.StatusDone {
		t.Fatalf("an unseen finished turn: %s %s", s.SourceKind, s.Status)
	}
	if s := rows[sidB]; s.Status != proto.StatusIdle {
		t.Errorf("a claude in another terminal: %s", s.Status)
	}
	desktop["status"] = "busy"
	writeClaudeProc(t, home, os.Getpid(), desktop)
	if s := byID(listSessions(t, n))[sidA]; s.Status != proto.StatusWorking {
		t.Errorf("working: %s", s.Status)
	}
	desktop["status"] = "idle"
	writeClaudeProc(t, home, os.Getpid(), desktop)
	at = true // someone comes back to the app, which shows it
	if s := byID(listSessions(t, n))[sidA]; s.Status != proto.StatusIdle {
		t.Errorf("seen in the app: %s", s.Status)
	}
}
