//go:build !windows

package agytranscripttest_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// Run Agent Here with an Antigravity CLI (agy) launcher (#37993, #38500): agy
// starts in the shell pane the user picked, with no first message, keeping the
// pane open if the start fails.

const agyHereHistory = "$ ls\nnotes.txt  src\n$ git status\nOn branch main\n$ "

func agyHereMock(cwd string) *herdrMock {
	shell := func(pane, tab string) map[string]any {
		return map[string]any{
			"pane_id":                 pane,
			"tab_id":                  tab,
			"workspace_id":            "w1",
			"cwd":                     cwd,
			"terminal_title":          "zsh",
			"terminal_title_stripped": "zsh",
		}
	}
	return &herdrMock{
		spaces: []map[string]any{
			{"workspace_id": "w1", "label": "proj", "number": 1, "cwd": cwd, "branch": "main"},
		},
		tabs: []map[string]any{
			{"tab_id": "w1:t1", "workspace_id": "w1", "label": "agent-1", "number": 1},
			{"tab_id": "w1:t2", "workspace_id": "w1", "label": "shell", "number": 2},
		},
		panes:       []map[string]any{shell("w1:p2", "w1:t2")},
		paneScreens: map[string]string{"w1:p2": agyHereHistory},
	}
}

func startAgyHereNode(t *testing.T) (*herdrMock, string, func(context.Context, string, any, any) error) {
	t.Helper()
	m := &herdrMock{}
	dir, _, call := newDesktopParityNode(t, m, false)
	seed := agyHereMock(dir)
	m.mu.Lock()
	m.spaces, m.tabs, m.panes, m.paneScreens = seed.spaces, seed.tabs, seed.panes, seed.paneScreens
	m.mu.Unlock()

	fakeexe.Write(t, filepath.Join(dir, "bin", "agy"), "#!/bin/sh\nexit 0\n")
	for _, rc := range []string{".bashrc", ".bash_profile", ".zshrc"} {
		if err := os.WriteFile(filepath.Join(dir, rc), []byte("export PATH=\"$HOME/bin:$PATH\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var listed struct {
		Launchers []proto.Launcher `json:"launchers"`
	}
	if err := call(nil, "launchers.list", map[string]any{"refresh": true}, &listed); err != nil {
		t.Fatalf("launchers.list: %v", err)
	}
	found := false
	for _, l := range listed.Launchers {
		if l.Name == "agy" && l.Agent == "agy" && l.RunHere {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("launchers.list missing RunHere agy launcher: %+v", listed.Launchers)
	}
	return m, dir, call
}

func TestRunAgyInAShellPane(t *testing.T) {
	m, dir, call := startAgyHereNode(t)
	var typed string
	m.mu.Lock()
	m.onSendInput = func(paneID, text string) {
		if paneID != "w1:p2" || !strings.Contains(text, "HERDR_AGENT=agy") {
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		typed = text
		m.paneScreens["w1:p2"] = "> \n? for shortcuts"
		agyRow := map[string]any{
			"agent":                   "agy",
			"agent_status":            proto.StatusIdle,
			"pane_id":                 "w1:p2",
			"tab_id":                  "w1:t2",
			"workspace_id":            "w1",
			"cwd":                     dir,
			"terminal_title":          "Antigravity CLI",
			"terminal_title_stripped": "Antigravity CLI",
		}
		m.agents = []map[string]any{agyRow}
		m.panes = []map[string]any{agyRow}
	}
	m.mu.Unlock()

	var res struct {
		SessionID string `json:"session_id"`
	}
	if err := call(nil, "panes.agent", map[string]any{"pane": "w1:p2", "launcher": "agy"}, &res); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.SessionID, "agy-") {
		t.Fatalf("panes.agent answered %+v, want an agy session_id", res)
	}
	m.mu.Lock()
	gotTyped, created, closes, closedPanes := typed, append([]string(nil), m.created...), append([]string(nil), m.closes...), append([]string(nil), m.closedPanes...)
	m.mu.Unlock()
	if gotTyped == "" {
		t.Fatal("expected agy start command to be typed into w1:p2")
	}
	if len(created) != 0 || len(closes) != 0 || len(closedPanes) != 0 {
		t.Errorf("a tab or pane was opened or closed: created=%v closes=%v closedPanes=%v", created, closes, closedPanes)
	}
	var rows []proto.Session
	for _, s := range listedSessions(t, call) {
		if s.PaneID == "w1:p2" {
			rows = append(rows, s)
		}
	}
	if len(rows) != 1 || rows[0].SessionID != res.SessionID || rows[0].Agent != "agy" || rows[0].Cwd != dir {
		t.Fatalf("rows for w1:p2 = %+v", rows)
	}
}

func TestRunAgyInAShellPaneKeepsItWhenTheStartFails(t *testing.T) {
	for _, tc := range []struct {
		name    string
		screen  string
		timeout time.Duration
		wantSub string
	}{
		{
			name:    "startup error",
			screen:  agyHereHistory + "agy\nCLI error: bad config\n$ ",
			wantSub: "CLI error: bad config",
		},
		{
			name:    "registration timeout",
			screen:  agyHereHistory + "agy\n",
			timeout: 700 * time.Millisecond,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, call := startAgyHereNode(t)
			m.mu.Lock()
			m.onSendInput = func(paneID, _ string) {
				if paneID == "w1:p2" {
					m.mu.Lock()
					m.paneScreens["w1:p2"] = tc.screen
					m.mu.Unlock()
				}
			}
			m.mu.Unlock()

			var ctx context.Context
			if tc.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(t.Context(), tc.timeout)
				defer cancel()
			}
			var res map[string]any
			err := call(ctx, "panes.agent", map[string]any{"pane": "w1:p2", "launcher": "agy"}, &res)
			if err == nil {
				t.Fatal("expected failed start error")
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantSub)
			}
			m.mu.Lock()
			created, closes, closedPanes, sentKeys := append([]string(nil), m.created...), append([]string(nil), m.closes...), append([]string(nil), m.closedPanes...), append([]string(nil), m.sentKeys...)
			m.mu.Unlock()
			if len(created) != 0 || len(closes) != 0 || len(closedPanes) != 0 {
				t.Errorf("the user's pane was closed or a tab opened: created=%v closes=%v closedPanes=%v", created, closes, closedPanes)
			}
			if len(sentKeys) != 0 {
				t.Errorf("keys pressed in the user's shell: %v", sentKeys)
			}
		})
	}
}

func TestRunAgyProfileInAShellPaneRefused(t *testing.T) {
	m, _, call := startAgyHereNode(t)
	var res map[string]any
	err := call(nil, "panes.agent", map[string]any{"pane": "w1:p2", "launcher": "agy@work"}, &res)
	if err == nil || !strings.Contains(err.Error(), "agy-profile") {
		t.Fatalf("panes.agent(agy@work) error = %v, want agy-profile refusal", err)
	}
	m.mu.Lock()
	sentText, created, closes, closedPanes := append([]string(nil), m.sentText...), append([]string(nil), m.created...), append([]string(nil), m.closes...), append([]string(nil), m.closedPanes...)
	m.mu.Unlock()
	if len(sentText) != 0 || len(created) != 0 || len(closes) != 0 || len(closedPanes) != 0 {
		t.Errorf("refused agy profile touched herdr: sentText=%v created=%v closes=%v closedPanes=%v", sentText, created, closes, closedPanes)
	}
}
