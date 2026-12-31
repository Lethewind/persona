package node

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestNodeNamingMetadataIncremental(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	n := &Node{}
	padding := `{"type":"api-request-blob","data":"` + strings.Repeat("x", quickTail+1) + `"}` + "\n"
	head := `{"type":"user","cwd":"/work/project","message":{"role":"user","content":"Fix the build"}}` + "\n" +
		`{"type":"custom-title","customTitle":"Claude Code"}` + "\n" +
		`{"type":"assistant","message":{"id":"a1","role":"assistant","content":[],"usage":{"input_tokens":1000,"output_tokens":20}}}` + "\n"
	writeFile(t, path, head+padding+`{"type":"ai-title","aiTitle":"Generated again"}`+"\n")
	read := func() quickMeta {
		t.Helper()
		m := n.transcriptMetaCache.Metas().Value(path)
		m.readAt = time.Time{} // advance the existing throttled refresh without waiting
		n.transcriptMetaCache.Metas().Put(path, m)
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return n.meta(path, st)
	}
	m := read()
	if m.title != "Claude Code" || !m.titleManual || m.titleSource != "manual" || m.outputTokens != 20 {
		t.Fatalf("historical metadata: title=%q manual=%v source=%q output=%d", m.title, m.titleManual, m.titleSource, m.outputTokens)
	}
	// An input/context change and repeated usage do not count as new generated output.
	appendLine(t, path, `{"type":"assistant","message":{"id":"a1","role":"assistant","content":[],"usage":{"input_tokens":8000,"output_tokens":20}}}`)
	if got := read().outputTokens; got != 20 {
		t.Fatalf("repeated usage output=%d", got)
	}
	// Output counts even when a screenshot pushes the usage fields outside the scanner's first buffer.
	appendLine(t, path, `{"type":"assistant","message":{"id":"a2","role":"assistant","content":[{"type":"text","text":"`+
		strings.Repeat("x", 300<<10)+`"}],"usage":{"input_tokens":9000,"output_tokens":7}}}`)
	m = read()
	s := proto.Session{Title: m.title}
	setContext(&s, m)
	if s.OutputTokensValue() != 27 || !s.TitleManual || s.TitleSource.String() != "manual" {
		t.Fatalf("session metadata: output=%d manual=%v source=%q", s.OutputTokensValue(), s.TitleManual, s.TitleSource)
	}
	before := listKey([]proto.Session{s})
	s.SetOutputTokens(int(s.OutputTokensValue()) + 1)
	if before == listKey([]proto.Session{s}) {
		t.Fatal("generated output did not change the published list key")
	}
	before = listKey([]proto.Session{s})
	s.TitleSource = proto.TitleSourceAuto
	if before == listKey([]proto.Session{s}) {
		t.Fatal("title provenance did not change the published list key")
	}
}

func TestNodeNamingMetadataSources(t *testing.T) {
	for _, tc := range []struct {
		name, rows, source string
		output             int
	}{
		{"automatic", `{"type":"ai-title","aiTitle":"Generated"}` + "\n", "auto", 0},
		{"prompt", `{"type":"user","cwd":"/work/project","message":{"role":"user","content":"Fix the build"}}` + "\n", "prompt", 0},
		{"codex", `{"type":"session_meta","payload":{"cwd":"/work/project"}}` + "\n" + `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"output_tokens":321},"last_token_usage":{"input_tokens":5000}}}}` + "\n", "", 321},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			writeFile(t, path, tc.rows)
			st, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			n := &Node{}
			m := n.meta(path, st)
			s := proto.Session{Title: m.title}
			untitled(&s, m)
			setContext(&s, m)
			if s.TitleManual || s.TitleSource.String() != tc.source || int(s.OutputTokensValue()) != tc.output {
				t.Fatalf("source=%q manual=%v output=%d", s.TitleSource, s.TitleManual, s.OutputTokensValue())
			}
		})
	}
}

func TestToolOnlyTitleKeepsKnownPromptProvenance(t *testing.T) {
	s := proto.Session{Title: "◐ Claude Code"}
	setContext(&s, quickMeta{titleSource: "prompt", outputTokens: 10})
	if s.TitleSource != proto.TitleSourcePrompt || s.OutputTokensValue() != 10 {
		t.Fatal("tool fallback lost its proved transcript provenance")
	}
	unknown := proto.Session{Title: "◐ Claude Code"}
	setContext(&unknown, quickMeta{})
	if unknown.TitleSource != proto.TitleSourceUnknown || unknown.TitleManual {
		t.Fatal("missing metadata implied known title provenance")
	}
}

func TestIncompleteNamingScanDoesNotProveAutomaticTitle(t *testing.T) {
	m := quickMeta{title: "Generated", titleSource: "auto", size: 100}
	n := &Node{}
	n.transcriptMetaCache.Scans().Replace(map[string]*bgScan{"s": {off: 50}})
	n.mergeNamingMetadata("s", &m)
	if m.titleSource != "" {
		t.Fatal("an incomplete or failed historical scan proved automatic provenance")
	}
}

func TestPendingNamingScanDoesNotProveAutomaticTitle(t *testing.T) {
	m := quickMeta{title: "Generated", size: 100}
	n := &Node{}
	n.transcriptMetaCache.Scans().Replace(map[string]*bgScan{"s": {pending: true, meta: transcript.Meta{Title: "Manual", TitleManual: true, TitleSource: "manual", OutputTokens: 42}}})
	n.mergeNamingMetadata("s", &m)
	if m.titleSource != "" || m.outputTokens != 0 {
		t.Fatal("pending scan published unverified metadata")
	}
	n.transcriptMetaCache.Scans().Value("s").pending = false
	n.transcriptMetaCache.Scans().Value("s").off = m.size // the historical scan really completed, not merely stopped
	n.mergeNamingMetadata("s", &m)
	if m.title != "Manual" || !m.titleManual || m.titleSource != "manual" || m.outputTokens != 42 {
		t.Fatal("completed scan did not restore historical manual title and cumulative output")
	}
}

// The streamed background-task scan finds what parsing every short marker line finds, across a line far larger than
// its read buffer and a last line that is only half written when one scan runs.
func TestBackgroundTasksStreamed(t *testing.T) {
	for _, name := range []string{"claude-notifications.jsonl", "claude-session.jsonl", "claude-subagent.jsonl"} {
		src, err := os.ReadFile(filepath.Join("..", "transcript", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		lines := bytes.Split(bytes.TrimRight(src, "\n"), []byte("\n"))
		var want transcript.Meta
		for _, l := range lines {
			if len(l) <= 64<<10 && nodeassistant.ContainsAny(l, nodeassistant.BackgroundMarkers) {
				transcript.ParseLine(0, l, &want)
			}
		}
		huge := append(append([]byte(`{"type":"user","note":"`), bytes.Repeat([]byte("run_in_background "), 40000)...), `"}`...)
		half := len(lines) / 2
		head := bytes.Join(append(lines[:half:half], huge, nil), []byte("\n"))
		rest := append(bytes.Join(lines[half:], []byte("\n")), '\n')

		path := filepath.Join(t.TempDir(), "s.jsonl")
		n := &Node{}
		for _, upto := range []int{len(rest) / 2, len(rest)} {
			writeFile(t, path, string(head)+string(rest[:upto]))
			n.backgroundTasks(path)
		}
		if got := n.transcriptMetaCache.Scans().Value(path).meta.Background; !reflect.DeepEqual(got, want.Background) {
			t.Errorf("%s: background tasks\n got %+v\nwant %+v", name, got, want.Background)
		}
		if got := n.transcriptMetaCache.Scans().Value(path).meta.BackgroundEnded; !reflect.DeepEqual(got, want.BackgroundEnded) {
			t.Errorf("%s: ended background tasks\n got %+v\nwant %+v", name, got, want.BackgroundEnded)
		}
		if st, _ := os.Stat(path); n.transcriptMetaCache.Scans().Value(path).off != st.Size() {
			t.Errorf("%s: scanned up to %d of %d bytes", name, n.transcriptMetaCache.Scans().Value(path).off, st.Size())
		}
	}
}

func TestBackgroundSplitNotification(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	sc := &bgScan{}
	sc.meta.Background = []proto.BackgroundTask{{ID: "done", Kind: "shell"}, {ID: "live", Kind: "shell"}}
	n := &Node{}
	n.transcriptMetaCache.Scans().Replace(map[string]*bgScan{path: sc})
	line := `{"message":{"role":"user","content":"<task-notification><task-id>done</task-id><status>completed</status><result>\"api-request-blob\"` +
		strings.Repeat("x", 600<<10) + `</result></task-notification>"},"type":"user"}`
	writeFile(t, path, line)
	n.backgroundTasks(path)
	if sc.off != 0 || len(sc.meta.Background) != 2 || len(sc.meta.BackgroundEnded) != 0 {
		t.Fatal("consumed a partial notification")
	}
	appendLine(t, path, "")
	n.backgroundTasks(path)
	running, ended := sc.meta.Background, sc.meta.BackgroundEnded
	if sc.off != int64(len(line)+1) || len(running) != 1 || running[0].ID != "live" ||
		len(ended) != 1 || ended[0].ID != "done" || ended[0].Status != "completed" {
		t.Fatalf("offset %d, running %+v, ended %+v", sc.off, running, ended)
	}
}

func TestBackgroundStopResultIncremental(t *testing.T) {
	for _, tc := range []struct {
		tool, input string
	}{
		{"TaskStop", `{"task_id":"shell"}`},
		{"KillShell", `{"shell_id":"shell"}`},
		{"KillBash", `{"shell_id":"shell"}`},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			ts := time.Now().UTC().Format(time.RFC3339Nano)
			call := func(id, tool, input string) string {
				return `{"type":"assistant","timestamp":"` + ts + `","message":{"role":"assistant","content":[{"type":"tool_use","id":"` + id + `","name":"` + tool + `","input":` + input + `}]}}` + "\n"
			}
			result := func(id, text string, isError bool) string {
				return `{"type":"user","timestamp":"` + ts + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"` + text + `","is_error":` + strconv.FormatBool(isError) + `}]}}` + "\n"
			}
			n := &Node{}
			rows := call("launch", "Bash", `{"command":"sleep 60","run_in_background":true}`) +
				result("launch", "Command running in background with ID: shell. Output is being written to: /tmp/shell.out", false)
			writeFile(t, path, rows)
			if tasks, _, _, _ := n.backgroundTasks(path); len(tasks) != 1 {
				t.Fatalf("launch: %+v", tasks)
			}

			// A result names only the pending call's id. Read the call and result in separate appends.
			appendFile(t, path, call("denied", tc.tool, tc.input))
			n.backgroundTasks(path)
			appendFile(t, path, result("denied", "Permission denied", true))
			if tasks, _, _, _ := n.backgroundTasks(path); len(tasks) != 1 || len(n.bgEnded(path)) != 0 {
				t.Fatalf("denied stop: running %+v ended %+v", tasks, n.bgEnded(path))
			}
			appendFile(t, path, call("stopped", tc.tool, tc.input))
			n.backgroundTasks(path)
			appendFile(t, path, result("stopped", "Stopped background task shell", false))
			tasks, _, _, _ := n.backgroundTasks(path)
			ended := n.bgEnded(path)
			if len(tasks) != 0 || len(ended) != 1 || ended[0].Status != "stopped" || ended[0].ExitCode != nil {
				t.Fatalf("successful stop: running %+v ended %+v", tasks, ended)
			}
		})
	}
}

func TestBackgroundEndedRetention(t *testing.T) {
	now := time.Now()
	recent, old := now.Add(-time.Hour), now.Add(-subagentlife.WorkflowKeep-time.Hour)
	n := &Node{}
	n.transcriptMetaCache.Scans().Replace(map[string]*bgScan{"s": {meta: transcript.Meta{BackgroundEnded: []proto.BackgroundTask{
		{ID: "old", Kind: "shell", EndedAt: &old},
		{ID: "recent", Kind: "shell", Status: "completed", EndedAt: &recent},
	}}}})
	ended := n.bgEnded("s")
	if len(ended) != 1 || ended[0].ID != "recent" {
		t.Fatalf("retained outcomes: %+v", ended)
	}
	path := filepath.Join(t.TempDir(), "cached.jsonl")
	writeFile(t, path, "{}\n")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	n.transcriptMetaCache.Metas().Replace(map[string]quickMeta{path: {size: st.Size(), mtime: st.ModTime(), readAt: now, bgEnded: []proto.BackgroundTask{{ID: "old", EndedAt: &old}, {ID: "recent", EndedAt: &recent}}}})
	if cached := n.meta(path, st).bgEnded; len(cached) != 1 || cached[0].ID != "recent" {
		t.Fatalf("cached meta kept expired outcomes: %+v", cached)
	}
	var s proto.Session
	n.setBackground(&s, quickMeta{bgEnded: ended})
	if got := s.BackgroundEnded(); len(got) != 1 || got[0].ID != "recent" {
		t.Fatalf("session outcomes: %+v", got)
	}
	n.transcriptMetaCache.Scans().Value("s").pending = true
	if got := n.bgEnded("s"); got != nil {
		t.Fatalf("pending scan published outcomes: %+v", got)
	}
}

// A big transcript's first read runs off the caller's path: the first call answers "not known yet" at once, a later
// one has the tasks, and appended lines are read in line again.
func TestBackgroundTasksBigFirstReadIsAsync(t *testing.T) {
	defer func(v int64) { bgSyncLimit = v }(bgSyncLimit)
	bgSyncLimit = 1 << 10
	src, err := os.ReadFile(filepath.Join("..", "transcript", "testdata", "claude-notifications.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var want transcript.Meta
	for _, l := range bytes.Split(bytes.TrimRight(src, "\n"), []byte("\n")) {
		if len(l) <= 64<<10 && nodeassistant.ContainsAny(l, nodeassistant.BackgroundMarkers) {
			transcript.ParseLine(0, l, &want)
		}
	}
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, string(src))
	n := &Node{}
	if _, _, _, pending := n.backgroundTasks(path); !pending {
		t.Fatal("a big first read should not run on the caller's path")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, _, pending := n.backgroundTasks(path); !pending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the background read never finished")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := n.transcriptMetaCache.Scans().Value(path).meta.Background; !reflect.DeepEqual(got, want.Background) {
		t.Errorf("background tasks\n got %+v\nwant %+v", got, want.Background)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"type":"user","message":{"role":"user","content":"hi"}}` + "\n")
	f.Close()
	if _, _, _, pending := n.backgroundTasks(path); pending {
		t.Fatal("a small append should be read in line")
	}
}

// A subagent transcript that has not changed is not read again for the session list.
func TestSubagentEdgesCached(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-x.jsonl")
	write := func(text string) os.FileInfo {
		line := `{"type":"assistant","timestamp":"2026-10-29T01:00:00Z","isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
		writeFile(t, path, line)
		st, _ := os.Stat(path)
		return st
	}
	st := write("one")
	first := subagentlife.EdgeLast(path, st, false)
	again := subagentlife.EdgeLast(path, st, false)
	if first != again {
		t.Fatalf("cached read differs: %q vs %q", first, again)
	}
	subagentlife.ExpireEdgeReadForTest(path) // as if read long ago
	st = write("two, longer")
	if last := subagentlife.EdgeLast(path, st, false); last == first && first != "" {
		t.Fatalf("a changed file should be read again, still %q", last)
	}
}

// A goal set at the start of a long transcript is still known once the start is out of the quick tail
// (docs/integrations/agent-goal.md), and its later check is read from the appended lines.
func TestBackgroundTasksKeepsGoal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	set := `{"type":"attachment","uuid":"g1","timestamp":"2026-11-05T08:00:00Z","attachment":{"type":"goal_status","met":false,"sentinel":true,"condition":"ship it"}}` + "\n"
	filler := bytes.Repeat([]byte(`{"type":"assistant","uuid":"x","message":{"role":"assistant","content":[{"type":"text","text":"working"}]}}`+"\n"), quickTail/64)
	writeFile(t, path, string(append([]byte(set), filler...)))
	n := &Node{}
	if _, _, g, _ := n.backgroundTasks(path); g == nil || g.Objective != "ship it" || g.Status != "active" {
		t.Fatalf("goal after the first read: %+v", g)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"type":"attachment","uuid":"g2","timestamp":"2026-11-05T09:00:00Z","attachment":{"type":"goal_status","met":true,"condition":"ship it","reason":"shipped"}}` + "\n")
	f.Close()
	if _, _, g, _ := n.backgroundTasks(path); g == nil || g.Status != "complete" || g.Reason != "shipped" {
		t.Fatalf("goal after the appended check: %+v", g)
	}
}

// The agent's plan (docs/integrations/agent-goal.md "Plan") written far before the quick tail is known, and follows the calls
// appended later, through the result lines that do not name their tool; the session list's meta carries it.
func TestBackgroundTasksKeepsPlan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	call := func(id, tool, input string) string {
		return `{"type":"assistant","uuid":"c` + id + `","timestamp":"2026-11-06T08:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"` + id + `","name":"` + tool + `","input":` + input + `}]}}` + "\n"
	}
	result := func(id, at string) string {
		return `{"type":"user","uuid":"r` + id + `","timestamp":"` + at + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"ok"}]}}` + "\n"
	}
	list := `{"todos":[{"content":"a","status":"completed","activeForm":"Doing a"},{"content":"b","status":"completed","activeForm":"Doing b"},` +
		`{"content":"c","status":"completed","activeForm":"Doing c"},{"content":"d","status":"in_progress","activeForm":"Reproducing the crash"},` +
		`{"content":"e","status":"pending","activeForm":"Doing e"}]}`
	filler := bytes.Repeat([]byte(`{"type":"assistant","uuid":"x","message":{"role":"assistant","content":[{"type":"text","text":"working"}]}}`+"\n"), quickTail/64)
	head := call("toolu_1", "TodoWrite", list) + result("toolu_1", "2026-11-06T08:00:01Z")
	writeFile(t, path, string(append([]byte(head), filler...)))
	n := &Node{}
	st, _ := os.Stat(path)
	m := n.meta(path, st)
	if p := m.plan; p == nil || p.Done != 3 || p.Total != 5 || p.Current != "Reproducing the crash" {
		t.Fatalf("plan from far back: %+v", p)
	}

	// The next step: the result line comes in a later write than its call, with filler between them.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	next := strings.Replace(strings.Replace(list, `"d","status":"in_progress"`, `"d","status":"completed"`, 1), `"e","status":"pending"`, `"e","status":"in_progress"`, 1)
	f.WriteString(call("toolu_2", "TodoWrite", next))
	n.bgPlan(path) // nothing new yet
	n.backgroundTasks(path)
	f.Write(filler[:bytes.Index(filler[4096:], []byte("\n"))+4097]) // whole lines
	f.WriteString(result("toolu_2", "2026-11-06T08:05:00Z"))
	f.Close()
	n.backgroundTasks(path)
	if p, _ := n.bgPlan(path); p == nil || p.Done != 4 || p.Current != "Doing e" || !p.At.Equal(time.Date(2026, 11, 6, 8, 5, 0, 0, time.UTC)) {
		t.Fatalf("plan after the appended call: %+v", p)
	}
}

// A foreground command backgrounded by hand (a message sent mid-turn, #3278) is background work in the session's scan
// too, which reads only the lines that name background work: a Lark turn that ends meanwhile waits for it.
func TestBackgroundTasksSeesManuallyBackgrounded(t *testing.T) {
	lines := []string{
		`{"type":"assistant","uuid":"a1","timestamp":"2026-11-10T09:25:52Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"python3 slow.py","description":"Run a slow test"}}]}}`,
		`{"type":"user","uuid":"u1","timestamp":"2026-11-10T09:26:07Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"Command was manually backgrounded by user with ID: beg3p1s7d. Output is being written to: /tmp/tasks/beg3p1s7d.output. If it is still running after 30m in the background, it will be stopped and you will be notified."}]}}`,
	}
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{}
	n.backgroundTasks(path)
	if got := n.transcriptMetaCache.Scans().Value(path).meta.Background; len(got) != 1 || got[0].ID != "beg3p1s7d" || got[0].Kind != "shell" {
		t.Fatalf("background tasks: %+v", got)
	}
}

// The scan reads a PowerShell command's lines as it reads a Bash command's: by what starts or ends background work, never
// by the tool's name. A call run in the background, a timeout's move and a move by hand are all seen, the same way for
// both tools; a foreground call is not read at all, so a task moved by hand carries its id alone (#23497 added a
// "name":"PowerShell" marker that read every PowerShell call and outgrew the matcher's table).
func TestBackgroundTasksReadPowerShellAsBash(t *testing.T) {
	call := func(tool, id, input string) string {
		return `{"type":"assistant","timestamp":"2026-12-08T09:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"` +
			id + `","name":"` + tool + `","input":` + input + `}]}}`
	}
	result := func(id, text string) string {
		return `{"type":"user","timestamp":"2026-12-08T09:00:05Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` +
			id + `","content":"` + text + `"}]}}`
	}
	scan := func(tool string) []proto.BackgroundTask {
		t.Helper()
		foreground := call(tool, "tu-fg", `{"command":"go vet ./...","description":"Vet"}`)
		if nodeassistant.BackgroundMatch().Match([]byte(foreground)) {
			t.Fatalf("%s: a foreground call is read by the background scan", tool)
		}
		lines := []string{
			call(tool, "tu-bg", `{"command":"go test ./...","description":"Run the tests","run_in_background":true}`),
			result("tu-bg", "Command running in background with ID: bg1. Output is being written to: /tmp/tasks/bg1.output"),
			call(tool, "tu-moved", `{"command":"go build ./...","description":"Build"}`),
			result("tu-moved", "Command did not complete within its 120s timeout and was moved to the background (ID: mv1). Output is being written to: /tmp/tasks/mv1.output"),
			call(tool, "tu-hand", `{"command":"python3 slow.py","description":"Run a slow test"}`),
			result("tu-hand", "Command was manually backgrounded by user with ID: hd1. Output is being written to: /tmp/tasks/hd1.output"),
			foreground,
			result("tu-fg", "ok"),
		}
		path := filepath.Join(t.TempDir(), "s.jsonl")
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		n := &Node{}
		n.backgroundTasks(path)
		return n.transcriptMetaCache.Scans().Value(path).meta.Background
	}
	bash, ps := scan("Bash"), scan("PowerShell")
	if len(bash) != 3 || bash[0].ID != "bg1" || bash[0].Command != "go test ./..." || bash[1].ID != "mv1" || bash[2].ID != "hd1" ||
		bash[2].Command != "" {
		t.Fatalf("Bash background tasks: %+v", bash)
	}
	if !reflect.DeepEqual(ps, bash) {
		t.Fatalf("PowerShell background tasks\n got %+v\nwant %+v (as Bash)", ps, bash)
	}
}

func TestBackgroundTasksKeepsCodexPlans(t *testing.T) {
	filler := bytes.Repeat([]byte(`{"timestamp":"2026-11-22T10:00:05Z","type":"event_msg","payload":{"type":"agent_message","message":"working"}}`+"\n"), quickTail/64)

	t.Run("wire update_plan and functions.update_plan across filler and append", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "rollout-wire.jsonl")
		head := `{"timestamp":"2026-11-22T10:00:00Z","type":"session_meta","payload":{"id":"t1","cwd":"/work"}}` + "\n" +
			`{"timestamp":"2026-11-22T10:00:01Z","type":"response_item","payload":{"type":"function_call","name":"update_plan","call_id":"call_wire_1","arguments":"{\"plan\":[{\"step\":\"Read\",\"status\":\"completed\"},{\"step\":\"Patch\",\"status\":\"in_progress\"}]}"}}` + "\n" +
			`{"timestamp":"2026-11-22T10:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wire_1","output":"Plan updated"}}` + "\n"
		writeFile(t, path, string(append([]byte(head), filler...)))
		n := &Node{}
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		m := n.meta(path, st)
		if p := m.plan; p == nil || p.Done != 1 || p.Total != 2 || p.Current != "Patch" {
			t.Fatalf("wire update_plan from far back = %+v", p)
		}

		// Append functions.update_plan in two writes separated by filler so PlanPending must bridge the gap.
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(`{"timestamp":"2026-11-22T10:01:00Z","type":"response_item","payload":{"type":"function_call","name":"functions.update_plan","call_id":"call_wire_2","arguments":"{\"plan\":[{\"step\":\"Read\",\"status\":\"completed\"},{\"step\":\"Patch\",\"status\":\"completed\"},{\"step\":\"Verify\",\"status\":\"in_progress\"}]}"}}` + "\n"); err != nil {
			f.Close()
			t.Fatal(err)
		}
		n.backgroundTasks(path)
		if _, err := f.Write(filler[:bytes.Index(filler[4096:], []byte("\n"))+4097]); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if _, err := f.WriteString(`{"timestamp":"2026-11-22T10:01:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wire_2","output":"Plan updated"}}` + "\n"); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()

		n.backgroundTasks(path)
		if p, _ := n.bgPlan(path); p == nil || p.Done != 2 || p.Total != 3 || p.Current != "Verify" ||
			!p.At.Equal(time.Date(2026, 11, 22, 10, 1, 5, 0, time.UTC)) {
			t.Fatalf("functions.update_plan after append = %+v", p)
		}
	})

	t.Run("native plan_update event", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "rollout-native.jsonl")
		head := `{"timestamp":"2026-11-22T10:00:00Z","type":"session_meta","payload":{"id":"t2","cwd":"/work"}}` + "\n" +
			`{"timestamp":"2026-11-22T10:00:01Z","type":"event_msg","payload":{"type":"plan_update","plan":[{"step":"Inspect","status":"completed"},{"step":"Ship","status":"in_progress"}]}}` + "\n"
		writeFile(t, path, string(append([]byte(head), filler...)))
		n := &Node{}
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		m := n.meta(path, st)
		if p := m.plan; p == nil || p.Done != 1 || p.Total != 2 || p.Current != "Ship" {
			t.Fatalf("native plan_update from far back = %+v", p)
		}
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = file.WriteString(`{"timestamp":"2026-11-22T10:02:00Z","type":"event_msg","payload":{"type":"plan_update","plan":[]}}` + "\n")
		closeErr := file.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("append clear: %v / %v", err, closeErr)
		}
		n.backgroundTasks(path)
		if plan, at := n.bgPlan(path); plan != nil || !at.Equal(time.Date(2026, 11, 22, 10, 2, 0, 0, time.UTC)) {
			t.Fatalf("clear revision = %+v at %v", plan, at)
		}
	})
}

func TestUltracodeBackgroundScanRetainsEarlyState(t *testing.T) {
	n, home := testNode(t)
	n.transcriptMetaCache.ClearMetaAndScans()
	path := filepath.Join(home, "session.jsonl")
	on := []byte(`{"type":"attachment","timestamp":"2026-01-01T08:00:00Z","attachment":{"type":"ultra_effort_enter","reminderType":"full"}}` + "\n")
	filler := bytes.Repeat([]byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"working"}]}}`+"\n"), quickTail/64)
	if err := os.WriteFile(path, append(on, filler...), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() <= quickTail {
		t.Fatal("fixture must place the toggle before the quick tail")
	}
	if tail := readQuickMeta(path, st); tail.ultracode != nil {
		t.Fatal("fixture accidentally left evidence in the head/tail read")
	}
	m := n.meta(path, st)
	if m.ultracode == nil || !*m.ultracode || m.ultracodeAt.Format(time.RFC3339) != "2026-01-01T08:00:00Z" {
		t.Fatalf("cold read lost early evidence: %+v", m)
	}
	appendLine := func(line string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(line + "\n")
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		n.backgroundTasks(path)
	}
	appendLine(`{"type":"attachment","timestamp":"2026-01-01T09:00:00Z","attachment":{"type":"ultra_effort_exit"}}`)
	if value, at := n.bgUltracode(path); value == nil || *value || at.Hour() != 9 {
		t.Fatalf("appended off was not observed: %v at %v", value, at)
	}
	appendLine(`{"type":"attachment","timestamp":"2026-01-01T10:00:00Z","isSidechain":true,"attachment":{"type":"ultra_effort_enter","reminderType":"full"}}`)
	appendLine(`{"type":"attachment","timestamp":"2026-01-01T08:30:00Z","attachment":{"type":"ultra_effort_enter","reminderType":"sparse"}}`)
	if value, at := n.bgUltracode(path); value == nil || *value || at.Hour() != 9 {
		t.Fatalf("sidechain or older evidence replaced off: %v at %v", value, at)
	}
}
