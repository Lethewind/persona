//go:build !windows && (!node_shard || node_claude)

package node

import (
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestListSessionsClaudePlaceholder(t *testing.T) {
	for _, tc := range []struct {
		entrypoint, kind, status, source, wantStatus string
		plugin                                       bool
	}{
		{"cli", "interactive", "busy", proto.SourceClaudeTerminal, proto.StatusWorking, false},
		{"claude-desktop", "interactive", "idle", proto.SourceClaudeDesktop, proto.StatusIdle, false},
		{"cli", "bg", "waiting", sourceClaudeBg, proto.StatusBlocked, false},
		{"claude-desktop-3p", "interactive", "busy", proto.SourceClaudeDesktop, proto.StatusWorking, true},
		{"cli", "interactive", "waiting", proto.SourceClaudeTerminal, proto.StatusBlocked, true},
		{"claude-desktop", "interactive", "shell", proto.SourceClaudeDesktop, proto.StatusIdle, true},
	} {
		t.Run(tc.entrypoint+"/"+tc.kind+"/"+tc.status, func(t *testing.T) {
			n, f, home := herdrNode(t)
			noPaneEnv(t)
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			updated := time.Now().Truncate(time.Millisecond).UTC()
			writeClaudeProc(t, home, os.Getpid(), map[string]any{"sessionId": sidA, "cwd": home,
				"kind": tc.kind, "entrypoint": tc.entrypoint, "status": tc.status, "name": "New session",
				"nameSource": "user", "startedAt": updated.Add(-time.Minute).UnixMilli(), "statusUpdatedAt": updated.UnixMilli()})
			writeClaudeProc(t, home, deadPID, map[string]any{"sessionId": sidB, "cwd": home,
				"entrypoint": "cli", "kind": "interactive", "status": "busy"})
			if tc.plugin {
				status, out := pluginPost(t, pluginSocket(t, n), "poll", map[string]any{"session_id": sidA,
					"capabilities": []string{"permissions", "settings", "interrupt", "busy_input"}, "wait_ms": 1})
				if status != http.StatusOK || out["permissions"] != true {
					t.Fatalf("plugin authorization: %d %v", status, out)
				}
			}
			rows := byID(listSessions(t, n))
			s, ok := rows[sidA]
			if !ok || s.SessionID != sidA || s.Cwd != home || s.Title != "New session" || s.Agent != "claude" ||
				s.SourceKind != tc.source || s.Status != tc.wantStatus || !s.UpdatedAt.Equal(updated) || s.Rev != 0 || s.LastText != "" {
				t.Fatalf("placeholder: %+v", s)
			}
			if _, ok := rows[sidB]; ok {
				t.Fatal("exited process listed as a placeholder")
			}
			if !n.isOutsideListed(sidA) || s.Capabilities == nil || !s.Capabilities.Read {
				t.Fatalf("placeholder availability: %+v", s)
			}
			if tc.plugin && (!s.Capabilities.Send || !s.Capabilities.PluginInput || !s.Capabilities.Approve) {
				t.Fatalf("plugin placeholder capabilities: %+v", s.Capabilities)
			}
			if items := pageItems(t, n, sidA); items == nil || len(items) != 0 {
				t.Fatalf("placeholder history = %#v, want an empty page", items)
			}
			bgTranscript(t, home, home, sidA, "Transcript title")
			if items := pageItems(t, n, sidA); len(items) == 0 {
				t.Fatal("history stayed empty after the transcript appeared")
			}
			count := 0
			for _, row := range listSessions(t, n) {
				if row.SessionID == sidA {
					count++
					if row.Title != "Transcript title" || row.LastText != "on it" || row.Rev == 0 || row.SourceKind != tc.source {
						t.Fatalf("placeholder reconciliation: %+v", row)
					}
				}
			}
			if count != 1 {
				t.Fatalf("session listed %d times after transcript creation", count)
			}
		})
	}
}

func TestClaudeBgPlaceholderStartedAtAndGuards(t *testing.T) {
	n, _, home := herdrNode(t)
	noPaneEnv(t)
	started := time.Now().Add(-time.Minute).Truncate(time.Millisecond).UTC()
	c := claudeProc{SessionID: sidA, Cwd: home, Kind: "bg", Status: "busy", Name: "Starting session", StartedAt: started.UnixMilli()}
	rows := n.claudeSessions([]claudeProc{c, c}, nil, nil)
	if len(rows) != 1 || !rows[0].UpdatedAt.Equal(started) || rows[0].Title != c.Name {
		t.Fatalf("started placeholder: %+v", rows)
	}
	if rows := n.claudeSessions([]claudeProc{c}, map[string]bool{sidA: true}, nil); len(rows) != 0 {
		t.Fatalf("pane-owned placeholder duplicated: %+v", rows)
	}
	for _, field := range []string{"sdk", "spare", "parked", "invalid"} {
		other := c
		switch field {
		case "sdk":
			other.Kind, other.Entrypoint = "interactive", "sdk-go"
		case "spare":
			other.Spare = true
		case "parked":
			other.ParkedJobID = "parked"
		case "invalid":
			other.SessionID = "../invalid"
		}
		if rows := n.claudeSessions([]claudeProc{other}, nil, nil); len(rows) != 0 {
			t.Fatalf("%s process listed: %+v", field, rows)
		}
	}
}

func TestClaudeBgEmptyTranscriptPlaceholder(t *testing.T) {
	n, _, home := herdrNode(t)
	noPaneEnv(t)
	p := writeTranscript(t, home, home, sidA, time.Now())
	if err := os.Truncate(p, 0); err != nil {
		t.Fatal(err)
	}
	rows := n.claudeSessions([]claudeProc{{SessionID: sidA, Cwd: home, Kind: "bg", Status: "busy", Name: "Starting session"}}, nil, nil)
	if len(rows) != 1 || rows[0].Title != "Starting session" || rows[0].Rev != 0 || rows[0].LastText != "" || rows[0].UpdatedAt.IsZero() {
		t.Fatalf("empty transcript placeholder: %+v", rows)
	}
}
