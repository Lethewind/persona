package transcript

import (
	"cmp"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Background tasks: Bash with run_in_background and subagents launched async answer with a task id right away
// ("Command running in background with ID: b85polnoj. Output is being written to: …" / "Async agent launched …
// agentId: …") and report back later with a <task-notification> carrying the same id. TaskStop / KillShell end them too.
// A workflow answers "Workflow launched in background. Task ID: w5k2nd1ap\nSummary: …\nTranscript dir: …\nScript file:
// …\nRun ID: wf_…"; a Monitor "Monitor started (task bqke1prjm, expires in 30m unless …)".
var (
	// agentId needs its colon: newer results first warn about "the agentId below", whose next word is not the id.
	bgIDRe     = lazyre.New(`(?:running in background with ID:?|agentId:|in background\. Task ID:?|Monitor started \(task:?)\s*([A-Za-z0-9_-]+)`)
	wfRunRe    = lazyre.New(`(?m)^Run ID:\s*(wf_[A-Za-z0-9_-]+)`)
	wfSumRe    = lazyre.New(`(?m)^Summary:\s*(.+)$`)
	wfScriptRe = lazyre.New(`(?m)^Script file:\s*(\S+\.js)\s*$`)
	wfDirRe    = lazyre.New(`(?m)^Transcript dir:\s*\S*/(wf_[A-Za-z0-9_-]+)\s*$`)
	wfNameRe   = lazyre.New("\\bname:\\s*['\"`]([^'\"`\\n]+)['\"`]")
	expiresRe  = lazyre.New(`expires in (\d+)(ms|s|m|h)\b`)
	wakeInRe   = lazyre.New(`Next wakeup scheduled for [^(]*\(in (\d+)s\)`)
	// A foreground command moved to the background, timed out ("Command did not complete within its 120s timeout and
	// was moved to the background (ID: b1). …") or by hand ("Command was manually backgrounded by user with ID:
	// bmk9rnfdz. Output is being written to: …"). Claude Code starts a line with the notice, alone or after the output
	// so far; the same words inside a line are the output quoting them (grep hits, a numbered Read, a test table), and
	// taking those for a launch kept a finished session Working for a day (#9091).
	bgMovedRe  = lazyre.New(`(?m)^Command\b[^\n]*?moved to the background \(ID: ([A-Za-z0-9_-]+)\)`)
	bgManualRe = lazyre.New(`(?m)^Command\b[^\n]*?manually backgrounded by user with ID:?[ \t]*([A-Za-z0-9_-]+)`)
	bgOutputRe = lazyre.New(`Output is being written to:\s*(\S+?)\.?(?:\s|$)`)
)

// bgPendingStopKind is an internal sentinel in bgPending for TaskStop/KillShell/KillBash calls; it never reaches the wire.
const bgPendingStopKind proto.BackgroundTaskKind = "stop"

func (m *Meta) trackBackground(toolUseID, name string, raw json.RawMessage, ts time.Time) {
	var in struct {
		Command     string `json:"command"`
		Description string `json:"description"`
		Background  bool   `json:"run_in_background"`
		TaskID      string `json:"task_id"`
		ShellID     string `json:"shell_id"`
		// ScheduleWakeup / CronCreate (the /loop skill)
		Delay     float64 `json:"delaySeconds"`
		Prompt    string  `json:"prompt"`
		Reason    string  `json:"reason"`
		Stop      bool    `json:"stop"`
		Cron      string  `json:"cron"`
		ID        string  `json:"id"`
		Recurring *bool   `json:"recurring"`
		// Workflow
		WorkflowName string `json:"name"`
		Script       string `json:"script"`
		ScriptPath   string `json:"scriptPath"`
	}
	_ = json.Unmarshal(raw, &in)
	switch name {
	case "ScheduleWakeup":
		if in.Stop {
			m.setLoop(nil, "")
			return
		}
		delay := min(time.Duration(in.Delay)*time.Second, time.Hour)
		m.pendLoop(toolUseID, proto.LoopInfo{Kind: "wakeup", Prompt: in.Prompt, Reason: in.Reason,
			IntervalSeconds: int(in.Delay), NextAt: ts.Add(delay)})
	case "CronCreate":
		if (in.Recurring != nil && !*in.Recurring) || onceCron(in.Cron) {
			// A one-shot cron is a finite wake, not a recurring loop. Its exact time arrives with the formal result.
			m.pendLoop(toolUseID, proto.LoopInfo{Kind: "wakeup", Prompt: in.Prompt, Cron: in.Cron})
			return
		}
		m.setLoop(&proto.LoopInfo{Kind: "cron", Prompt: in.Prompt, Cron: in.Cron}, "")
		m.loopCronCall = toolUseID
		m.pendLoop(toolUseID, *m.Loop)
	case "CronDelete":
		if m.Loop == nil || m.Loop.Kind != "cron" && (m.Loop.Kind != "wakeup" || m.Loop.Cron == "") {
			return // a regular ScheduleWakeup is not a cron job
		}
		if m.loopCronID != "" && in.ID != "" && m.loopCronID != in.ID {
			return // an older job's deletion must not clear the schedule that replaced it
		}
		m.setLoop(nil, "")
	case "Bash", "PowerShell":
		if !in.Background {
			if m.fgBash == nil {
				m.fgBash = map[string]proto.BackgroundTask{}
			}
			m.fgBash[toolUseID] = proto.BackgroundTask{Kind: proto.BackgroundTaskKindShell, Command: in.Command, Description: in.Description, StartedAt: ts}
			return
		}
		m.pend(toolUseID, proto.BackgroundTask{Kind: proto.BackgroundTaskKindShell, Command: in.Command, Description: in.Description, StartedAt: ts})
	case "Agent", "Task":
		m.rememberAgentCall(toolUseID, in.Description)
		// Whether it went to the background shows in the result ("Async agent launched").
		m.pend(toolUseID, proto.BackgroundTask{Kind: proto.BackgroundTaskKindAgent, Description: in.Description, StartedAt: ts})
	case "Monitor":
		m.pend(toolUseID, proto.BackgroundTask{Kind: proto.BackgroundTaskKindMonitor, Command: in.Command, Description: in.Description, StartedAt: ts})
	case "Workflow":
		name := in.WorkflowName
		if mm := wfNameRe.FindStringSubmatch(in.Script); name == "" && mm != nil {
			name = mm[1]
		}
		if name == "" {
			name = scriptName(in.ScriptPath)
		}
		m.pend(toolUseID, proto.BackgroundTask{Kind: proto.BackgroundTaskKindWorkflow, Description: name, StartedAt: ts})
	case "TaskStop", "KillShell", "KillBash":
		// The call is only a request. Its result decides whether the task actually stopped.
		m.pend(toolUseID, proto.BackgroundTask{ID: proto.BackgroundTaskID(cmp.Or(in.TaskID, in.ShellID)), Kind: bgPendingStopKind})
	}
}

// manualBackground is bgManualRe's match in a tool result, nil without one; the cheap check first keeps the regexp
// off every other result (TestToolUseResultNotCopied counts what parsing a line allocates).
func manualBackground(result string) []string {
	if !strings.Contains(result, "manually backgrounded") {
		return nil
	}
	return bgManualRe.FindStringSubmatch(result)
}

// movedBackground is bgMovedRe's match in a tool result, nil without one. Like manualBackground, it looks for the words
// first: the regexp walks the whole text.
func movedBackground(result string) []string {
	if !strings.Contains(result, "moved to the background (ID: ") {
		return nil
	}
	return bgMovedRe.FindStringSubmatch(result)
}

// LaunchedBackgroundID is the id of the background task a tool result says its call started (a backgrounded command,
// an async agent, a workflow, a Monitor, a command moved or sent to the background), "" for any other result. The id is
// read whole, so "bash_1" is not the id of a result that started "bash_12".
func LaunchedBackgroundID(result string) string {
	if mm := manualBackground(result); mm != nil {
		return mm[1]
	}
	if mm := bgIDRe.FindStringSubmatch(result); mm != nil {
		return mm[1]
	}
	if mm := movedBackground(result); mm != nil {
		return mm[1]
	}
	return ""
}

// onceCron reports a cron expression pinned to one date ("33 17 21 10 *": day of month and month both fixed).
func onceCron(expr string) bool {
	f := strings.Fields(expr)
	if len(f) < 5 {
		return false
	}
	_, errDay := strconv.Atoi(f[2])
	_, errMonth := strconv.Atoi(f[3])
	return errDay == nil && errMonth == nil
}

// setLoop replaces the single reported schedule and clears the identities of calls that could restore an older one.
func (m *Meta) setLoop(l *proto.LoopInfo, cronID string) {
	m.Loop, m.loopCronID, m.loopCronCall, m.loopCall = l, cronID, "", ""
}

func (m *Meta) pendLoop(toolUseID string, l proto.LoopInfo) {
	if m.loopPending == nil {
		m.loopPending = map[string]proto.LoopInfo{}
	}
	m.loopPending[toolUseID], m.loopCall = l, toolUseID
	m.noteBackgroundPending()
}

// cronFired clears only the one-shot cron that actually fired. Recurring crons and ordinary wakeups stay reported.
func (m *Meta) cronFired(id, cron string) {
	l := m.Loop
	if l == nil || l.Kind != "wakeup" || l.Cron == "" {
		return
	}
	if m.loopCronID != "" && id != "" {
		if m.loopCronID != id {
			return
		}
	} else if l.Cron != cron {
		return
	}
	m.setLoop(nil, "")
}

func (m *Meta) pend(toolUseID string, t proto.BackgroundTask) {
	if m.bgPending == nil {
		m.bgPending = map[string]proto.BackgroundTask{}
	}
	m.bgPending[toolUseID] = t
	m.noteBackgroundPending()
}

// BackgroundPending is the ids of background or scheduled-wake tool calls still waiting for their result, for readers
// that skip lines. Callers must not change it.
func (m *Meta) BackgroundPending() [][]byte { return m.bgPendingIDs }

func (m *Meta) noteBackgroundPending() {
	m.bgPendingIDs = nil // a new slice: a copy of the Meta may hold the old one
	for id := range m.bgPending {
		m.bgPendingIDs = append(m.bgPendingIDs, []byte(id))
	}
	for id := range m.loopPending {
		m.bgPendingIDs = append(m.bgPendingIDs, []byte(id))
	}
}

func (m *Meta) backgroundStarted(toolUseID, result string, isError bool, ts time.Time, record *claudeToolResult) {
	if l, ok := m.loopPending[toolUseID]; ok {
		delete(m.loopPending, toolUseID)
		m.noteBackgroundPending()
		latest := m.loopCall == toolUseID
		if l.Kind == "cron" {
			// Recurring creation keeps its historical tool_use behavior; only its native id waits for the result.
			if m.loopCronCall == toolUseID {
				m.loopCronCall = ""
				if !isError && m.Loop != nil && m.Loop.Kind == "cron" && record != nil {
					m.loopCronID = record.ID
				}
			}
			if latest {
				m.loopCall = ""
			}
			return
		}
		if !latest {
			return // a newer create owns the single Loop slot; this old result must not restore its schedule
		}
		m.loopCall = ""
		if isError {
			return
		}
		cronID := ""
		if l.Cron != "" {
			// A one-shot has no reliable text or timezone fallback: only its formal structured result proves a future fire.
			if record == nil || record.NextFireAt <= 0 {
				return
			}
			next := time.UnixMilli(record.NextFireAt)
			if !next.After(ts) {
				return
			}
			l.NextAt, cronID = next, record.ID
		} else if mm := wakeInRe.FindStringSubmatch(result); mm != nil { // "Next wakeup scheduled for 11:57:00 (in 1859s)"
			if n, err := strconv.Atoi(mm[1]); err == nil {
				l.NextAt = ts.Add(time.Duration(n) * time.Second)
			}
		}
		if m.Loop != nil && m.Loop.Kind == "wakeup" {
			l.Ticks = m.Loop.Ticks
		}
		l.Ticks++
		loop := l
		m.setLoop(&loop, cronID)
		return
	}
	if mm := manualBackground(result); mm != nil && !isError {
		// Its call is known when every line is read; the node's scan for background work reads only the lines that
		// name it (node/bgscan.go), so there it is the id alone.
		f := m.fgBash[toolUseID]
		delete(m.fgBash, toolUseID)
		f.Kind, f.ID, f.OutputFile = proto.BackgroundTaskKindShell, proto.BackgroundTaskID(mm[1]), outputFile(result)
		if f.StartedAt.IsZero() {
			f.StartedAt = ts
		}
		m.removeBackground(f.ID)
		m.Background = append(m.Background, f)
		return
	}
	delete(m.fgBash, toolUseID)
	t, ok := m.bgPending[toolUseID]
	if !ok && !isError && workflowLaunch(result) {
		// A workflow's launch whose call was not read: the node's background scan skips lines over 64 KiB
		// (node/bgscan.go), and a call with its script inline is as long as the script (#6003). The result names the
		// task, the run and the script file, whose meta block has the name and phases.
		t, ok = proto.BackgroundTask{Kind: proto.BackgroundTaskKindWorkflow}, true
	}
	if !ok {
		if mv := movedBackground(result); mv != nil && !isError {
			id := proto.BackgroundTaskID(mv[1])
			m.removeBackground(id)
			// Only the timeout's move: a command the turn waited for and could not is the likeliest to hang (#16418).
			m.Background = append(m.Background, proto.BackgroundTask{ID: id, Kind: proto.BackgroundTaskKindShell, Description: "超时转到后台的命令",
				OutputFile: outputFile(result), StartedAt: ts, MovedFromForeground: true})
		}
		return
	}
	delete(m.bgPending, toolUseID)
	m.noteBackgroundPending()
	if t.Kind == bgPendingStopKind {
		if !isError {
			m.finishBackground(t.ID, proto.BackgroundTaskStatusStopped, nil, "", ts)
			m.workflowEnded(t.ID, proto.WorkflowKilled, ts)
		}
		return
	}
	match := bgIDRe.FindStringSubmatch(result)
	if isError || match == nil {
		return // ran in the foreground after all, or failed to start
	}
	t.ID = proto.BackgroundTaskID(match[1])
	t.OutputFile = outputFile(result)
	if t.StartedAt.IsZero() {
		t.StartedAt = ts
	}
	switch t.Kind {
	case proto.BackgroundTaskKindMonitor:
		if e := expiresRe.FindStringSubmatch(result); e != nil {
			n, _ := strconv.Atoi(e[1])
			unit := map[string]time.Duration{"ms": time.Millisecond, "s": time.Second, "m": time.Minute, "h": time.Hour}[e[2]]
			at := ts.Add(time.Duration(n) * unit)
			t.ExpiresAt = &at
		}
	case proto.BackgroundTaskKindWorkflow:
		m.workflowStarted(&t, toolUseID, result)
	}
	m.removeBackground(t.ID)
	m.Background = append(m.Background, t)
}

// wfLaunched starts the Workflow tool's result.
const wfLaunched = "Workflow launched in background. Task ID:"

// workflowLaunch reports a Workflow tool's result: its first words, and the run it names. A result that only quotes
// one (a command printing a transcript, a search) does not start with them.
func workflowLaunch(result string) bool {
	return strings.HasPrefix(result, wfLaunched) && (wfRunRe.MatchString(result) || wfDirRe.MatchString(result))
}

// workflowsKept: how many workflow runs a session's Meta remembers.
const workflowsKept = 8

// backgroundEndedKept bounds retained shell / Monitor outcomes independently of running tasks.
const backgroundEndedKept = 8

func (m *Meta) workflowStarted(t *proto.BackgroundTask, toolUseID, result string) {
	w := proto.Workflow{TaskID: t.ID, Name: t.Description, Status: proto.WorkflowRunning, Running: true, StartedAt: t.StartedAt,
		ToolUseID: proto.WorkflowToolUseID(toolUseID)}
	if r := wfRunRe.FindStringSubmatch(result); r != nil {
		w.RunID = proto.WorkflowRunID(r[1])
	} else if r := wfDirRe.FindStringSubmatch(result); r != nil {
		w.RunID = proto.WorkflowRunID(r[1])
	}
	if r := wfSumRe.FindStringSubmatch(result); r != nil {
		w.Summary = strings.TrimSpace(r[1])
	}
	if r := wfScriptRe.FindStringSubmatch(result); r != nil && w.RunID != "" {
		if m.WorkflowScripts == nil {
			m.WorkflowScripts = map[string]string{}
		}
		m.WorkflowScripts[string(w.RunID)] = r[1]
		if w.Name == "" {
			w.Name = scriptName(r[1])
		}
	}
	t.RunID = proto.WorkflowRunID(w.RunID)
	if t.Description == "" {
		t.Description = cmp.Or(w.Name, w.Summary)
	}
	for i, o := range m.Workflows {
		if o.TaskID == w.TaskID {
			m.Workflows = append(m.Workflows[:i:i], m.Workflows[i+1:]...)
			break
		}
	}
	m.Workflows = append(m.Workflows, w)
	if n := len(m.Workflows) - workflowsKept; n > 0 {
		for _, o := range m.Workflows[:n] {
			delete(m.WorkflowScripts, string(o.RunID))
		}
		m.Workflows = append([]proto.Workflow(nil), m.Workflows[n:]...)
	}
}

// workflowEnded records that the workflow with task id ended with status (its notification, a TaskStop).
func (m *Meta) workflowEnded(id proto.BackgroundTaskID, status proto.WorkflowStatus, ts time.Time) {
	for i := range m.Workflows {
		w := &m.Workflows[i]
		if w.TaskID != id || !w.Running {
			continue
		}
		switch status {
		case proto.WorkflowFailed, proto.WorkflowKilled:
			status = proto.WorkflowStatus(strings.Clone(string(status))) // a piece of the notification, which it would keep whole
		case "stopped":
			status = proto.WorkflowKilled
		default:
			status = proto.WorkflowCompleted
		}
		w.Status, w.Running, w.EndedAt = status, false, ts
	}
}

// scriptName is a workflow's name from its script file: "<name>-wf_<run>.js" (a saved one: "<name>.js").
func scriptName(path string) string {
	base := strings.TrimSuffix(path[strings.LastIndexAny(path, "/\\")+1:], ".js")
	if i := strings.Index(base, "-wf_"); i > 0 {
		base = base[:i]
	}
	return base
}

func outputFile(result string) string {
	if o := bgOutputRe.FindStringSubmatch(result); o != nil {
		return o[1]
	}
	return ""
}

func (m *Meta) taskFinished(notification string, ts time.Time) {
	n, _ := taskNote(notification)
	if n.Kind == "agent" && !agentTerminal(n.Status) {
		return
	}
	if n.Status == "event" {
		for i := range m.Background {
			if m.Background[i].ID == proto.BackgroundTaskID(n.TaskID) && n.OutputFile != "" {
				m.Background[i].OutputFile = n.OutputFile
			}
		}
		return
	}
	if id := firstTag(notification, "task-id"); id != "" {
		m.finishBackground(proto.BackgroundTaskID(id), proto.BackgroundTaskStatus(n.Status), n.ExitCode, n.OutputFile, ts)
		m.workflowEnded(proto.BackgroundTaskID(id), proto.WorkflowStatus(n.Status), ts)
	}
}

// finishBackground moves a shell / Monitor to bounded outcome history. Agents and workflows keep their own histories.
func (m *Meta) finishBackground(id proto.BackgroundTaskID, status proto.BackgroundTaskStatus, exitCode *int, output string, ts time.Time) {
	if key := m.taskCalls[string(id)]; key != "" && agentTerminal(string(status)) {
		if call, ok := m.agentCalls[key]; ok && !agentTerminal(call.Status) {
			call.Status = string(status)
			m.agentCalls[key] = call
		}
	}
	for i, t := range m.Background {
		if t.ID != id {
			continue
		}
		m.Background = append(m.Background[:i:i], m.Background[i+1:]...)
		m.removeBackgroundEnded(id)
		if t.Kind != proto.BackgroundTaskKindShell && t.Kind != proto.BackgroundTaskKindMonitor {
			return
		}
		t.Status, t.EndedAt, t.ExitCode = proto.BackgroundTaskStatus(strings.Clone(string(status))), &ts, exitCode
		if output != "" {
			t.OutputFile = output
		}
		m.BackgroundEnded = append(m.BackgroundEnded, t)
		if n := len(m.BackgroundEnded) - backgroundEndedKept; n > 0 {
			m.BackgroundEnded = append([]proto.BackgroundTask(nil), m.BackgroundEnded[n:]...)
		}
		return
	}
	// A stop result can precede the terminal notification. Add its details without moving the first end time.
	for i := range m.BackgroundEnded {
		t := &m.BackgroundEnded[i]
		if t.ID != id {
			continue
		}
		if output != "" {
			t.OutputFile = output
		}
		if exitCode != nil {
			t.ExitCode = exitCode
		}
		return
	}
}

// A reused task id supersedes both its running entry and any retained outcome.
func (m *Meta) removeBackground(id proto.BackgroundTaskID) {
	if id == "" {
		return
	}
	for i, t := range m.Background {
		if t.ID == id {
			m.Background = append(m.Background[:i:i], m.Background[i+1:]...)
			break
		}
	}
	m.removeBackgroundEnded(id)
}

func (m *Meta) removeBackgroundEnded(id proto.BackgroundTaskID) {
	for i, t := range m.BackgroundEnded {
		if t.ID == id {
			m.BackgroundEnded = append(m.BackgroundEnded[:i:i], m.BackgroundEnded[i+1:]...)
			return
		}
	}
}

// markWake flags a background task's notice that arrives as a user message: the agent was idle and the notice
// started a new turn (ones absorbed mid-turn come as queued_command attachments instead).
func markWake(items []proto.Item) {
	for i := range items {
		if items[i].Kind == proto.KindNotice || items[i].Kind == proto.KindToolResult && items[i].Task != nil {
			items[i].Wake = true
		}
	}
}
