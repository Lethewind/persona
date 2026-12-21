//go:build !node_shard || node_assistant

package node

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestManagedCodexToolProgress(t *testing.T) {
	const id = "aaaaaaaa-0000-0000-0000-000000000129"
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	toolAt := base.Add(70 * time.Second)
	const (
		prompt   = `{"timestamp":"2026-01-01T00:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"Check the tests"}]}}}`
		tool     = `{"timestamp":"2026-01-01T00:01:10Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"cmd1","command":["go","test","./..."],"aggregated_output":"private tool output","exit_code":0}}}`
		reply    = `{"timestamp":"2026-01-01T00:01:15Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"reply1","content":[{"type":"text","text":"Finished checking"}]}}}`
		done     = `{"timestamp":"2026-01-01T00:01:16Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn1"}}`
		late     = `{"timestamp":"2026-01-01T00:01:55Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"cmd2","command":["go","build"],"exit_code":0}}}`
		metadata = `{"timestamp":"2026-01-01T00:03:00Z","type":"event_msg","payload":{"type":"token_count"}}`
	)
	for _, tc := range []struct {
		name            string
		active, updated int
		extra           []string
		show, settled   bool
	}{
		{"tool work before the next text delta", 3, 70, []string{metadata}, true, false},
		{"newer live text wins", 74, 74, nil, false, false},
		{"subsequent text clears activity", 3, 75, []string{reply}, false, false},
		{"previous completed tool cannot fill a new turn", 87, 87, []string{done, late}, false, false},
		{"idle uses the last exchange", 90, 75, []string{reply, done, late, metadata}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, home := testNode(t)
			n.metas = map[string]quickMeta{}
			n.bgScans = map[string]*bgScan{}
			lines := append([]string{event("task_started"), prompt, tool}, tc.extra...)
			writeRollout(t, home, id, home, base, base.Add(time.Hour), lines...)
			n.paths[id] = filepath.Join(home, ".codex", "sessions", "2026", "01", "01", "rollout-2026-01-01T00-00-00-"+id+".jsonl")
			procAt := base.Add(time.Duration(tc.active) * time.Second)
			p := &assistantProc{id: id, agent: "codex", launcher: "codex", cwd: home, busy: !tc.settled, lastActive: procAt, parentTextAt: procAt}
			n.processes.Register(id, "", p)
			row := n.assistantSessions()[0]
			want := base.Add(time.Duration(tc.updated) * time.Second)
			if !row.UpdatedAt.Equal(want) {
				t.Errorf("updated = %v, want %v", row.UpdatedAt, want)
			}
			if strings.Contains(row.Activity+row.LastText+row.ActivityOriginal(), "private tool output") {
				t.Fatal("tool output leaked into the session list")
			}
			if (row.Activity != "") != tc.show || (row.ActivityAt != nil) != tc.show || (tc.show && !row.ActivityAt.Equal(toolAt)) {
				t.Errorf("activity = %q at %v, expected visible = %v", row.Activity, row.ActivityAt, tc.show)
			}
			if row.Rev == 0 || !p.lastActive.Equal(procAt) || (row.Status == proto.StatusWorking) == tc.settled || row.TurnError != "" {
				t.Fatal("listing changed process state or turn outcome")
			}
		})
	}
}

func TestManagedClaudeToolResultKeepsCallTime(t *testing.T) {
	n, home := testNode(t)
	n.metas = map[string]quickMeta{}
	n.bgScans = map[string]*bgScan{}
	const id = "aaaaaaaa-0000-0000-0000-000000000130"
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	n.paths[id] = writeTranscript(t, home, home, id, base.Add(time.Hour),
		`{"timestamp":"2026-01-01T00:00:01Z","type":"user","message":{"role":"user","content":"Read the notes"}}`,
		`{"timestamp":"2026-01-01T00:01:10Z","type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"call","name":"Read","input":{"file_path":"notes.md"}}]}}`,
		`{"timestamp":"2026-01-01T00:01:17Z","type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call","content":"private tool output"}]}}`)
	p := &assistantProc{id: id, agent: "claude", launcher: "claude", cwd: home, busy: true, lastActive: base.Add(time.Second)}
	n.processes.Register(id, "", p)
	row := n.assistantSessions()[0]
	toolAt := base.Add(70 * time.Second)
	if !row.UpdatedAt.Equal(base.Add(77*time.Second)) || row.ActivityAt == nil || !row.ActivityAt.Equal(toolAt) ||
		!strings.Contains(row.Activity, "notes.md") || strings.Contains(row.Activity+row.LastText, "private tool output") {
		t.Errorf("tool result should advance the row and retain the start of the call: %v, %v", row.UpdatedAt, row.ActivityAt)
	}
	for _, line := range []string{
		`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"tool_use"}}}`,
		`{"type":"stream_event","parent_tool_use_id":"child","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"progress"}}}`,
	} {
		n.readAssistant(p, strings.NewReader(line+"\n"))
		r := n.assistantSessions()[0]
		if !p.lastActive.After(row.UpdatedAt) || !r.UpdatedAt.Equal(p.lastActive) || r.Activity != row.Activity || r.ActivityAt == nil || !r.ActivityAt.Equal(toolAt) {
			t.Error("non-text process activity hid the parent's tool")
		}
	}
	// During a handoff the previous transcript does not describe the replacement.
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: {running: true}})
	if r := n.assistantSessions()[0]; r.Activity != "" || r.ActivityAt != nil || !r.UpdatedAt.Equal(p.lastActive) || r.Status != proto.StatusWorking {
		t.Fatal("a recovery inherited activity from the old process")
	}
}
