//go:build !node_shard || node_agy

package node

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
)

func agyBackgroundLogURI(path string) string {
	return (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(path), "/")}).String()
}

func agyBackgroundStep(index int, status, started string, task int, description, logURI string) string {
	content := fmt.Sprintf("Created At: %s\n%s %s/task-%d\nTask Description: %s", started, agy.TaskPrefix, agyTestID, task, description)
	if logURI != "" {
		content += "\nTask logs are available at: " + logURI
	}
	return fmt.Sprintf(`{"step_index":%d,"type":"GENERIC","status":%q,"created_at":%q,"content":%q}`+"\n", index, status, started, content)
}

func TestAgyRuntimeBackgroundWaitingFromQuietShell(t *testing.T) {
	n := &Node{home: t.TempDir(), runtimes: newRuntimeRegistry()}
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	dir := n.agyDataRoot()
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	started := at.Format(time.RFC3339)
	planner := fmt.Sprintf(
		`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"example-check"}},{"name":"run_command","args":{"CommandLine":"example-format"}},{"name":"run_command","args":{"CommandLine":"preview","IsDaemon":true}},{"name":"schedule","args":{"IsDaemon":"true"}}]}`+"\n", started,
	)
	starts := agyBackgroundStep(1, "RUNNING", started, 1, "Check report output", "") +
		agyBackgroundStep(2, "RUNNING", started, 2, "Format the report", "") +
		agyBackgroundStep(3, "RUNNING", started, 3, "Preview", "") +
		agyBackgroundStep(4, "RUNNING", started, 4, "Cron: hourly", "")
	starts = strings.ReplaceAll(starts, fmt.Sprintf(`,"created_at":%q`, started), "")
	finished := at.Add(time.Minute)
	outcome := fmt.Sprintf(`{"step_index":5,"type":"SYSTEM_MESSAGE","status":"DONE","content":%q}`+"\n",
		fmt.Sprintf(`[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_HIGH content=Task id "%s/task-2" finished with result: OK`, finished.Format(time.RFC3339), agyTestID))
	agyTestFile(t, dir, agyTestID, planner+starts+outcome)
	logPath := filepath.Join(dir, "brain", agyTestID, ".system_generated", "tasks", "task-1.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	agyTestWrite(t, logPath, "")
	if err := os.Chtimes(logPath, at, at); err != nil {
		t.Fatal(err)
	}
	h := n.runtimes.add(nil)
	h.ready, h.hello.Runtime, h.pid = true, agyRuntimeID, 100
	saidHello(h)
	s := proto.Session{SessionID: agyAgent + "-" + agyTestID, Status: proto.StatusDone,
		Background: []proto.BackgroundTask{
			{ID: agyTestID + "/task-1", Kind: "shell", StartedAt: at},
			{ID: agyTestID + "/task-4", Kind: "monitor", StartedAt: at},
			{ID: agyTestID + "/task-3", Kind: "shell", StartedAt: at},
		}}
	extras := agyRowExtrasFrom(fmt.Appendf(nil, `{"sessions":[{"session_id":%q,"agy_acp_pid":101}]}`, s.SessionID))
	n.runtimes.setSessionList(h, []proto.Session{s}, extras, nil)

	var cpu time.Duration
	processes := func(age time.Duration) map[int]subagentlife.ProcessRow {
		return map[int]subagentlife.ProcessRow{
			100: subagentlife.NewProcessRow(1, 0, age+time.Minute, "node companion.mjs"),
			101: subagentlife.NewProcessRow(100, 0, age+time.Minute, "agy acp"),
			102: subagentlife.NewProcessRow(101, cpu, age, "example-check"),
		}
	}
	n.backgroundWatch.SeedLookForTest(time.Now().Add(-subagentlife.WaitEvery), processes(time.Hour))
	n.backgroundWatch.SetProcessProbe(func() map[int]subagentlife.ProcessRow {
		return processes(time.Hour + subagentlife.WaitEvery)
	})
	n.agyRuntimeTaskLogs(&s, agyTestID, nil)
	if !s.BackgroundWaiting || s.BackgroundStalledSince != 0 {
		t.Fatalf("quiet background shell with a finished foreground reply: waiting %v, stalled %v", s.BackgroundWaiting, s.BackgroundStalledSince)
	}
	meta, ok := n.agyTranscriptMeta(agyTestID)
	if !ok || meta.background.FiniteShellCount() != 1 || s.Background[0].Daemon || !s.Background[1].Daemon || !s.Background[2].Daemon {
		t.Fatalf("expected one finite command and two daemons: %+v", s.Background)
	}
	if running, ended := meta.background.Running(), meta.background.Ended(); len(running) != 3 ||
		!running[0].StartedAt.Equal(at) || len(ended) != 1 || !ended[0].EndedAt.Equal(finished) ||
		running[1].Kind != "shell" || !running[1].Daemon || running[2].Kind != "monitor" || !running[2].Daemon {
		t.Fatalf("native task metadata: running %+v, ended %+v", running, ended)
	}
	lookAt, lookWindow := n.backgroundWatch.LookTimeForTest()
	quietSince := lookAt.Add(-lookWindow)
	sampleAt := lookAt
	probe := func(status string, tasks []proto.BackgroundTask) proto.Session {
		next := proto.Session{SessionID: s.SessionID, Status: status, Background: tasks}
		n.setAgyBackgroundWait(&next, agyTestID, meta.background, sampleAt)
		return next
	}
	for sampleAt.Sub(quietSince) < subagentlife.StallAfter {
		sampleAt = sampleAt.Add(subagentlife.WaitEvery)
		stalled := probe(proto.StatusDone, s.Background).BackgroundStalledSince
		if sampleAt.Sub(quietSince) < subagentlife.StallAfter && stalled != 0 {
			t.Fatal("reported a stall before the quiet interval")
		}
	}
	if got := probe(proto.StatusDone, s.Background); got.BackgroundWaiting || got.BackgroundStalledSince != proto.UnixTime32Of(quietSince) {
		t.Fatalf("quiet shell after the stall interval: waiting %v, stalled %v", got.BackgroundWaiting, got.BackgroundStalledSince)
	}
	if got := probe(proto.StatusDone, s.Background[1:]); got.BackgroundWaiting || got.BackgroundStalledSince != 0 {
		t.Fatal("daemon-only session reported waiting or stalled")
	}
	if got := probe(proto.StatusWorking, s.Background); got.BackgroundWaiting || got.BackgroundStalledSince != 0 {
		t.Fatalf("foreground work: waiting %v, stalled %v", got.BackgroundWaiting, got.BackgroundStalledSince)
	}
	agyTestWrite(t, logPath, "More output\n")
	if err := os.Chtimes(logPath, sampleAt, sampleAt); err != nil {
		t.Fatal(err)
	}
	if got := probe(proto.StatusDone, s.Background); got.BackgroundWaiting || got.BackgroundStalledSince != 0 {
		t.Fatalf("a new log write left a stall: %+v", got.BackgroundStalledSince)
	}
	if err := os.Chtimes(logPath, at, at); err != nil {
		t.Fatal(err)
	}
	cpu = time.Second
	sampleAt = sampleAt.Add(subagentlife.WaitEvery)
	if got := probe(proto.StatusDone, s.Background); got.BackgroundWaiting || got.BackgroundStalledSince != 0 {
		t.Fatalf("CPU activity left a stall: %+v", got.BackgroundStalledSince)
	}
}

func TestAgyBackgroundSessionListMerge(t *testing.T) {
	n, herdr, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	dir := n.agyDataRoot()
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	logPath := filepath.Join(dir, "brain", agyTestID, ".system_generated", "tasks", "task-1.log")
	logURI := agyBackgroundLogURI(logPath)
	agyTestFile(t, dir, agyTestID, `{"step_index":0,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"schedule"}]}`+"\n"+
		agyBackgroundStep(1, "RUNNING", stamp, 1, "Timer: 2h, Prompt: Check status", logURI))

	const sid = "agy-" + agyTestID
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	readyAs(h, agyRuntimeID, "")
	runtimeHost := &RuntimeHost{reg: n.runtimes}
	setRuntimeRow := func(status, backgroundField string) {
		t.Helper()
		raw := fmt.Sprintf(`{"sessions":[{"session_id":%q,"cwd":%q,"model":"gemini-test","status":%q,%q:[{"id":%q,"kind":"monitor","output_file":"/unrelated.log"}],"background_ended":[{"id":%q,"kind":"workflow","status":"completed","ended_at":%q,"output_file":"/unrelated.log"}]}]}`,
			sid, home, status, backgroundField, agyTestID+"/task-1", agyTestID+"/task-2", stamp)
		runtimeHost.event(h, "runtime.sessions", json.RawMessage(raw))
	}
	setRuntimeRow(proto.StatusIdle, "background")
	rows := listed(t, n)
	acp := rows[sid]
	if !acp.BackgroundWaiting || len(acp.Background) != 1 || acp.Background[0].Kind != "monitor" || acp.Background[0].OutputFile != logPath ||
		len(acp.BackgroundEnded()) != 1 || acp.BackgroundEnded()[0].Kind != "workflow" || acp.BackgroundEnded()[0].OutputFile != "" {
		t.Fatalf("ACP fields after normalization: %+v / %+v", acp.Background, acp.BackgroundEnded())
	}

	setRuntimeRow(proto.StatusIdle, "agy_pane_background") // The companion sees a transcript without an ACP process.
	if acp := listed(t, n)[sid]; acp.Model != "gemini-test" || len(acp.Background) != 0 {
		t.Fatalf("history row shows pane-only work: %+v", acp)
	}
	pane := agyTestAgent(agyTestPane, home, agyTestID)
	herdr.reply("session.snapshot", snapshot(nil, nil, []any{pane}, nil))
	rows = listed(t, n)
	row := rows[agyTestRow]
	if _, duplicate := rows[sid]; duplicate || row.Model != "gemini-test" || len(row.Background) != 1 || row.Background[0].Kind != "monitor" || row.Loop != nil {
		t.Fatalf("live pane merge: pane=%+v, duplicate=%v", row, duplicate)
	}
	if !row.BackgroundWaiting || row.Background[0].OutputFile != logPath || len(row.BackgroundEnded()) != 1 || row.BackgroundEnded()[0].OutputFile != "" {
		t.Fatalf("pane did not keep projected tasks with verified logs: %+v / %+v", row.Background, row.BackgroundEnded())
	}

	setRuntimeRow(proto.StatusOffline, "background")
	pane["agent_status"] = proto.StatusOffline
	herdr.reply("session.snapshot", snapshot(nil, nil, []any{pane}, nil))
	rows = listed(t, n)
	if len(rows[sid].Background) != 0 || len(rows[agyTestRow].Background) != 0 {
		t.Fatalf("stopped sessions show running work: %+v / %+v", rows[sid].Background, rows[agyTestRow].Background)
	}
}

func TestAgyPaneKeepsCompanionBackgroundAfterRewind(t *testing.T) {
	n, herdr, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	dir := n.agyDataRoot()
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	const kept, ended, abandoned = proto.BackgroundTaskID(agyTestID + "/task-1"), proto.BackgroundTaskID(agyTestID + "/task-2"), proto.BackgroundTaskID(agyTestID + "/task-3")
	logPath := filepath.Join(dir, "brain", agyTestID, ".system_generated", "tasks", "task-1.log")
	// The compact export still contains a running task and a completion past the native rewind cut.
	agyTestFile(t, dir, agyTestID,
		agyBackgroundStep(0, "RUNNING", stamp, 1, "Kept task", agyBackgroundLogURI(logPath))+
			agyBackgroundStep(1, "DONE", stamp, 2, "Finished before the cut", "")+
			agyBackgroundStep(2, "RUNNING", stamp, 3, "Abandoned task", "")+
			fmt.Sprintf(`{"step_index":3,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", stamp,
				fmt.Sprintf(`Task id "%s" was killed.`, kept)))
	seedAgents(t, n, herdr, agyTestAgent(agyTestPane, home, agyTestID))
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	readyAs(h, agyRuntimeID, "")

	companion := proto.Session{SessionID: agyAgent + "-" + agyTestID, Status: proto.StatusIdle, Cwd: home}
	companion.Background = []proto.BackgroundTask{{ID: kept, Kind: "monitor", StartedAt: now}}
	companion.SetBackgroundEnded([]proto.BackgroundTask{{ID: ended, Kind: "workflow", Status: proto.BackgroundTaskStatusCompleted, EndedAt: &now}})
	n.runtimes.setSessions(h, normalizeRuntimeSessions(h, []proto.Session{companion}))

	row := listed(t, n)[agyTestRow]
	if len(row.Background) != 1 || row.Background[0].ID != kept || row.Background[0].Kind != "monitor" || row.Background[0].OutputFile != logPath {
		t.Errorf("pane should keep the projected running task and attach its local log: %+v", row.Background)
	}
	if outcomes := row.BackgroundEnded(); len(outcomes) != 1 || outcomes[0].ID != ended || outcomes[0].Status != proto.BackgroundTaskStatusCompleted || row.Loop != nil {
		t.Errorf("pane should keep the projected outcomes without adding a loop: %+v / %+v", outcomes, row.Loop)
	}

	companion.Background = nil
	companion.SetBackgroundEnded(nil)
	n.runtimes.setSessions(h, normalizeRuntimeSessions(h, []proto.Session{companion}))
	row = listed(t, n)[agyTestRow]
	if len(row.Background) != 0 || len(row.BackgroundEnded()) != 0 {
		t.Errorf("a full rewind should keep the pane inventory empty: %+v / %+v", row.Background, row.BackgroundEnded())
	}

	n.runtimes.setSessions(h, nil)
	row = listed(t, n)[agyTestRow]
	if len(row.Background) != 1 || row.Background[0].ID != abandoned || len(row.BackgroundEnded()) != 2 {
		t.Errorf("pane without a companion row should still read local tasks: %+v / %+v", row.Background, row.BackgroundEnded())
	}
}

func TestAgyBackgroundTimerExpiryWithoutTranscriptUpdate(t *testing.T) {
	n := &Node{home: t.TempDir()}
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	start := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	started := start.Format(time.RFC3339)
	deadline := start.Add(time.Minute)
	expiry := deadline.Add(agy.TimerExpiryGrace)
	fallbackDeadline := start.Add(90 * time.Second)
	fallbackExpiry := fallbackDeadline.Add(agy.TimerExpiryGrace)
	planner := `{"step_index":0,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"schedule","args":{"DurationSeconds":60}},{"name":"schedule","args":{"DurationSeconds":60,"CronExpression":"0 * * * *"}}]}` + "\n"
	path := agyTestFile(t, n.agyDataRoot(), agyTestID, planner+
		agyBackgroundStep(1, "RUNNING", started, 1, "Timer: 60s", "")+
		agyBackgroundStep(2, "RUNNING", started, 2, "Cron: 0 * * * *", "")+
		agyBackgroundStep(9, "RUNNING", started, 3, "Timer: 1m 30s, Prompt: Fallback", ""))
	if err := os.Chtimes(path, start, start); err != nil {
		t.Fatal(err)
	}
	meta, ok := n.agyTranscriptMetaAt(agyTestID, expiry.Add(-time.Nanosecond))
	if tasks := meta.background; !ok || len(tasks.Running()) != 3 || len(tasks.Ended()) != 0 || !tasks.NextExpiry().Equal(expiry) {
		t.Fatalf("unexpected state during grace period: %+v", tasks)
	}
	meta, ok = n.agyTranscriptMetaAt(agyTestID, expiry)
	if tasks := meta.background; !ok || len(tasks.Running()) != 2 || len(tasks.Ended()) != 1 || !tasks.NextExpiry().Equal(fallbackExpiry) ||
		tasks.Ended()[0].ID != agyTestID+"/task-1" || tasks.Ended()[0].Status != proto.BackgroundTaskStatusCompleted || !tasks.Ended()[0].EndedAt.Equal(deadline) {
		t.Fatalf("expected first timer expired at grace boundary: %+v", tasks)
	}
	meta, ok = n.agyTranscriptMetaAt(agyTestID, fallbackExpiry)
	if tasks := meta.background; !ok || len(tasks.Running()) != 1 || tasks.Running()[0].ID != agyTestID+"/task-2" || len(tasks.Ended()) != 2 || !tasks.NextExpiry().IsZero() {
		t.Fatalf("expected only cron to stay running after both timers expire: %+v", tasks)
	}
}
