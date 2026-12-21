//go:build !node_shard || node_claude

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const offlineDesktopLocal = "cccccccc-0000-4000-8000-000000000001"

func assertDesktopOfflineCaps(t *testing.T, label string, c *proto.SessionCapabilities, wantSend bool) {
	t.Helper()
	if c == nil {
		t.Fatalf("%s: Capabilities is nil (clients treat sourced sessions with nil capabilities as non-sendable)", label)
	}
	if !c.Read || c.Send != wantSend || c.Interrupt || c.Approve || c.Terminal || c.Attach {
		t.Fatalf("%s: Capabilities = %+v, want Read=true Send=%v Interrupt/Approve/Terminal/Attach=false", label, *c, wantSend)
	}
	if c.Modes == nil || *c.Modes {
		t.Fatalf("%s: Modes = %v, want explicit false", label, c.Modes)
	}
	if c.QueueEdit == nil || *c.QueueEdit || c.QueueSendNow == nil || *c.QueueSendNow {
		t.Fatalf("%s: QueueEdit=%v QueueSendNow=%v, want explicit false", label, c.QueueEdit, c.QueueSendNow)
	}
}

func TestOfflineClaudeDesktopSessionAdvertisesSendableCapabilities(t *testing.T) {
	n, f, home := herdrNode(t)
	noPaneEnv(t)
	first, _ := useDesktopDirs(t)
	cwd := mkdir(t, filepath.Join(home, "project"))
	writeDesktopEntry(t, first, offlineDesktopLocal, sidA, false, nil, "")
	line, _ := json.Marshal(map[string]any{
		"type": "user", "uuid": "u1", "cwd": cwd, "entrypoint": "claude-desktop",
		"message": map[string]string{"role": "user", "content": "Review the release notes"},
	})
	writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour), string(line),
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"`+strings.Repeat("ready ", 400)+`"}]}}`)

	forgetOfflineScan()
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	row := byID(n.sessionList(context.Background(), false))[sidA]
	if row.SessionID != sidA || row.Status != proto.StatusOffline || row.SourceKind != proto.SourceClaudeDesktop ||
		row.AgentName != "Claude Desktop" || row.AgentSurface != transcript.SurfaceDesktop {
		t.Fatalf("offline desktop row = %+v", row)
	}
	if row.ReadOnlyReason != "" {
		t.Fatalf("unexpected ReadOnlyReason = %q", row.ReadOnlyReason)
	}
	assertDesktopOfflineCaps(t, "offline indexed desktop session", row.Capabilities, true)
}

func TestOfflineClaudeDesktopCapabilitiesRespectBoundaries(t *testing.T) {
	t.Run("platform without background open is read-only", func(t *testing.T) {
		n, _, home := herdrNode(t)
		first, _ := useDesktopDirs(t)
		claudeDesktopOpens = false
		cwd := mkdir(t, filepath.Join(home, "project"))
		writeDesktopEntry(t, first, offlineDesktopLocal, sidA, false, nil, "")
		writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
			`{"type":"user","uuid":"u1","cwd":"`+filepath.ToSlash(cwd)+`","entrypoint":"claude-desktop","message":{"role":"user","content":"hi"}}`,
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"`+strings.Repeat("ok ", 800)+`"}]}}`)
		row := byID(n.scanOffline())[sidA]
		if row.SourceKind != proto.SourceClaudeDesktop {
			t.Fatalf("source_kind = %q, want %q", row.SourceKind, proto.SourceClaudeDesktop)
		}
		assertDesktopOfflineCaps(t, "claudeDesktopOpens=false", row.Capabilities, false)
	})

	t.Run("live desktop session capabilities are preserved", func(t *testing.T) {
		n, home := testNode(t)
		first, _ := useDesktopDirs(t)
		cwd := mkdir(t, filepath.Join(home, "project"))
		writeDesktopEntry(t, first, offlineDesktopLocal, sidA, false, nil, "")
		index := readClaudeDesktopIndex(home)
		liveCaps := &proto.SessionCapabilities{
			Read: true, Send: false, Interrupt: true, Modes: proto.CanModes(false),
		}
		s := proto.Session{
			SessionID: sidA, Agent: "claude", Cwd: cwd, Status: proto.StatusWorking,
			SourceKind: proto.SourceClaudeDesktop, Capabilities: liveCaps, ReadOnlyReason: proto.ReadOnlyClaudeNoInbox,
		}
		n.decorateClaudeDesktop(&s, index, map[string]string{})
		if s.Capabilities != liveCaps || s.Capabilities.Send || !s.Capabilities.Interrupt || s.ReadOnlyReason != proto.ReadOnlyClaudeNoInbox {
			t.Fatalf("decorateClaudeDesktop clobbered live capabilities: caps=%+v reason=%q", s.Capabilities, s.ReadOnlyReason)
		}
	})

	t.Run("desktop transcript without local id or pending import is read-only", func(t *testing.T) {
		n, home := testNode(t)
		useDesktopDirs(t)
		cwd := mkdir(t, filepath.Join(home, "project"))
		s := proto.Session{
			SessionID: sidA, Agent: "claude", Cwd: cwd, Status: proto.StatusOffline,
			AgentSurface: transcript.SurfaceDesktop,
		}
		n.decorateClaudeDesktop(&s, readClaudeDesktopIndex(home), map[string]string{})
		if s.SourceKind != proto.SourceClaudeDesktop {
			t.Fatalf("source_kind = %q, want %q", s.SourceKind, proto.SourceClaudeDesktop)
		}
		assertDesktopOfflineCaps(t, "unindexed desktop transcript", s.Capabilities, false)
	})

	t.Run("pending desktop import is sendable unless archived or deleted", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			setup    func(t *testing.T, home, first string)
			wantKind string
			wantSend bool
		}{
			{
				name:     "active pending import",
				setup:    func(*testing.T, string, string) {},
				wantKind: proto.SourceClaudeDesktop,
				wantSend: true,
			},
			{
				name: "archived pending import",
				setup: func(t *testing.T, _, first string) {
					writeDesktopEntry(t, first, sidA, sidA, true, nil, "")
				},
				wantKind: "",
			},
			{
				name: "deleted pending import",
				setup: func(t *testing.T, home, first string) {
					entry := writeDesktopEntry(t, first, sidB, sidA, false, nil, "")
					readClaudeDesktopIndex(home)
					if err := os.Remove(entry); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(filepath.Dir(entry), "deleted_"+sidB), []byte("1"), 0o600); err != nil {
						t.Fatal(err)
					}
				},
				wantKind: "",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				n, home := testNode(t)
				first, _ := useDesktopDirs(t)
				cwd := mkdir(t, filepath.Join(home, "project"))
				n.state.put(sidA, sessionState{Launcher: claudeDesktopLauncher, Cwd: cwd})
				tc.setup(t, home, first)
				s := proto.Session{SessionID: sidA, Agent: "claude", Cwd: cwd, Status: proto.StatusOffline}
				n.decorateClaudeDesktop(&s, readClaudeDesktopIndex(home), map[string]string{})
				if s.SourceKind != tc.wantKind {
					t.Fatalf("source_kind = %q, want %q", s.SourceKind, tc.wantKind)
				}
				if tc.wantKind != "" {
					assertDesktopOfflineCaps(t, tc.name, s.Capabilities, tc.wantSend)
				} else if s.Capabilities != nil {
					t.Fatalf("unexpected capabilities on non-desktop row: %+v", s.Capabilities)
				}
			})
		}
	})

	t.Run("earlier transcript follows unarchived successor", func(t *testing.T) {
		for _, archived := range []bool{false, true} {
			name := "unarchived successor"
			if archived {
				name = "archived successor"
			}
			t.Run(name, func(t *testing.T) {
				n, home := testNode(t)
				first, _ := useDesktopDirs(t)
				cwd := mkdir(t, filepath.Join(home, "project"))
				writeDesktopEntry(t, first, sidB, sidB, archived, []string{sidA}, "")
				s := proto.Session{
					SessionID: sidA, Agent: "claude", Cwd: cwd, Status: proto.StatusOffline,
					AgentSurface: transcript.SurfaceDesktop,
				}
				n.decorateClaudeDesktop(&s, readClaudeDesktopIndex(home), map[string]string{})
				assertDesktopOfflineCaps(t, name, s.Capabilities, !archived)
			})
		}
	})

	t.Run("scoped node leaves session untouched", func(t *testing.T) {
		n, home := testNode(t)
		first, _ := useDesktopDirs(t)
		cwd := mkdir(t, filepath.Join(home, "project"))
		writeDesktopEntry(t, first, offlineDesktopLocal, sidA, false, nil, "")
		n.sessionScope = &nodeSessionScope{dir: cwd}
		s := proto.Session{SessionID: sidA, Agent: "claude", Cwd: cwd, Status: proto.StatusOffline}
		n.decorateClaudeDesktop(&s, readClaudeDesktopIndex(home), map[string]string{})
		if s.SourceKind != "" || s.Capabilities != nil {
			t.Fatalf("scoped node decorated desktop session: %+v", s)
		}
	})
}

func TestDesktopStartAndResumeReturnSendableCapabilities(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	newFakeDesktopApp(t, home)
	fakeClaudeOnPath(t)
	shellLaunchers(t)
	dir := mkdir(t, filepath.Join(home, "work"))

	created, err := startDesktop(t, n, map[string]any{"cwd": dir, "launcher": claudeDesktopLauncher})
	if err != nil {
		t.Fatal(err)
	}
	if created.SourceKind != proto.SourceClaudeDesktop {
		t.Fatalf("created SourceKind = %q", created.SourceKind)
	}
	assertDesktopOfflineCaps(t, "newDesktopSession", created.Capabilities, true)

	resumed, err := n.resumeDesktopSession(context.Background(), runtimeStartParams{
		Launcher: claudeDesktopLauncher,
		Resume:   created.SessionID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resumed.SourceKind != proto.SourceClaudeDesktop {
		t.Fatalf("resumed SourceKind = %q", resumed.SourceKind)
	}
	assertDesktopOfflineCaps(t, "resumeDesktopSession", resumed.Capabilities, true)
}
