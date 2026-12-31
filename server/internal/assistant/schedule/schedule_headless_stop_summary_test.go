package schedule

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule/scheduletest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

const schedHeadlessAnswer = `{"type":"assistant","uuid":"answer","sessionId":"chat-background","entrypoint":"sdk-cli","timestamp":"2026-10-28T08:43:00Z","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Ready."}]}}`

func schedStopSummary(fields string) string {
	return `{"type":"system","subtype":"stop_hook_summary","uuid":"stop","parentUuid":"answer","sessionId":"chat-background","entrypoint":"sdk-cli","timestamp":"2026-10-28T08:43:01Z"` + fields + `}`
}

func headlessDecisionCase(t *testing.T, lines []string) (*decisionLogHost, *Component, proto.Session, string, ScheduleRun) {
	t.Helper()
	task := Task{ID: "digest", Title: "Digest", Prompt: "Check updates.", Repeat: RepeatDaily, Time: "08:00", Enabled: true}
	row := proto.Session{MachineID: "mac", SessionID: "chat-background", Assistant: true, Agent: "claude", Status: proto.StatusDone, State: proto.StateIdle}
	h := &decisionLogHost{roundTrackingTestHost: &roundTrackingTestHost{runCtx: t.Context(), session: row}}
	c := New(h)
	key := c.OpenTaskStateDraft()
	chat := scheduletest.NewTranscriptChat(t, false)
	chat.User(settlementPrompt(task, key, time.Now()).Text)
	for _, line := range lines {
		chat.Write(line)
	}
	h.items = chat.Page(TaskStateTurns)
	run := ScheduleRun{ID: "run-digest", Kind: "routine", RefID: task.ID, Title: task.Title, At: time.Now().UTC(), MachineID: "mac", SessionID: row.SessionID}
	return h, c, row, key, run
}

func TestScheduledClaudeHeadlessStopSummaryAccepted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
	}{
		{"hook error allowed", []string{schedHeadlessAnswer,
			schedStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":["failed"],"failedHookErrorIndexes":[0],"preventedContinuation":false`)}},
		{"no hook command allowed", []string{schedHeadlessAnswer,
			schedStopSummary(`,"hookInfos":[],"hookErrors":[],"preventedContinuation":false`)}},
		{"metadata lines allowed", []string{schedHeadlessAnswer,
			`{"type":"api-request-route","sessionId":"chat-background"}`,
			`{"type":"atis-latch","sessionId":"chat-background"}`,
			`{"type":"last-prompt","sessionId":"chat-background","lastPrompt":"Check updates."}`,
			schedStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"preventedContinuation":false`)}},
		{"hook error with metadata lines allowed", []string{schedHeadlessAnswer,
			`{"type":"mode","sessionId":"chat-background","mode":"default"}`,
			schedStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":["failed"],"preventedContinuation":false`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, c, row, key, run := headlessDecisionCase(t, tc.lines)
			items, ok := c.runSucceeded(t.Context(), run, row, key)
			if !ok {
				t.Fatalf("runSucceeded rejected the completed turn: %v", h.lines)
			}
			if len(h.lines) != 0 {
				t.Fatalf("unexpected rejection log: %v", h.lines)
			}
			if len(items) == 0 {
				t.Fatal("runSucceeded returned no items")
			}
			old := ScheduleRun{ID: "run-old", RefID: "digest", At: run.At.Add(-24 * time.Hour), Status: RunFailed, Phase: assistantwire.ScheduleFailed}
			succeeded := ScheduleRun{ID: run.ID, RefID: old.RefID, At: run.At, Status: RunOK, Phase: assistantwire.ScheduleSucceeded}
			if missed := missedRuns([]ScheduleRun{old, succeeded}, old.At.Add(-time.Hour), nil); len(missed) != 0 {
				t.Fatalf("missedRuns = %+v, want cleared after confirmation", missed)
			}
		})
	}
}

func TestScheduledClaudeHeadlessStopSummaryStaysUnconfirmed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
	}{
		{"continuation prevented", []string{schedHeadlessAnswer,
			schedStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"preventedContinuation":true`)}},
		{"missing continuation flag", []string{schedHeadlessAnswer,
			schedStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[]`)}},
		{"unknown system line between", []string{schedHeadlessAnswer,
			`{"type":"system","subtype":"other","uuid":"other","sessionId":"chat-background","entrypoint":"sdk-cli"}`,
			schedStopSummary(`,"hookInfos":[],"hookErrors":[],"preventedContinuation":false`)}},
		{"pending tool blocks summary", []string{
			`{"type":"assistant","uuid":"call","sessionId":"chat-background","entrypoint":"sdk-cli","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"pending","name":"Read","input":{}}]}}`,
			schedHeadlessAnswer,
			schedStopSummary(`,"hookInfos":[],"hookErrors":[],"preventedContinuation":false`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, c, row, key, run := headlessDecisionCase(t, tc.lines)
			if _, ok := c.runSucceeded(t.Context(), run, row, key); ok {
				t.Fatal("unexpected confirmation")
			}
			if len(h.lines) != 1 || !strings.Contains(h.lines[0], "reason=") || strings.Contains(h.lines[0], key) {
				t.Fatalf("expected one redacted rejection log, got %v", h.lines)
			}
			old := ScheduleRun{ID: "run-old", RefID: "digest", At: run.At.Add(-24 * time.Hour), Status: RunFailed, Phase: assistantwire.ScheduleFailed}
			pending := ScheduleRun{ID: run.ID, RefID: "digest", At: run.At, Status: RunOK, Phase: assistantwire.ScheduleUnconfirmed}
			if missed := missedRuns([]ScheduleRun{old, pending}, old.At.Add(-time.Hour), nil); len(missed) != 1 || missed[0].ID != old.ID {
				t.Fatalf("missedRuns = %+v, want the earlier failure", missed)
			}
		})
	}
}

func newHeadlessWatcherFixture(t *testing.T, runCtx context.Context, task Task) (*stateWatcherFixture, ScheduleRun) {
	t.Helper()
	const sid = "chat-background"
	task.MachineID, task.SessionID, task.LastSessionID = "mac", sid, sid
	c, baseHost, base := newTransientHarness(t, task.ID, runCtx)
	host := &stateWatcherHost{transientTestHost: baseHost}
	c.host = host
	c.SetTurnPoll(time.Second)
	c.SetTransientRetryPolicy(1, 1, time.Minute, 2*time.Minute, time.Minute, 2*time.Minute)
	key := c.OpenTaskStateDraft()
	task.StateRunKey = key
	c.sched.Tasks = []Task{task}
	now := time.Now().UTC()
	old := ScheduleRun{ID: "run-old", Kind: "routine", RefID: task.ID, Title: task.Title, Due: now.Add(-24 * time.Hour), At: now.Add(-24 * time.Hour),
		Status: RunFailed, Phase: assistantwire.ScheduleFailed, Error: "failed", MachineID: "mac", SessionID: sid}
	run := ScheduleRun{Phase: assistantwire.ScheduleRunning, ID: "run-" + task.ID, Kind: "routine", RefID: task.ID, Title: task.Title, Due: now, At: now,
		Status: RunOK, MachineID: "mac", SessionID: sid}
	c.sched.Runs = []ScheduleRun{old, run}
	c.NoteRound("mac", sid, task.ID, "", now)
	f := &stateWatcherFixture{component: c, host: host, base: base, task: task, run: run, key: key, sid: sid,
		prompt: settlementPrompt(task, key, now), watched: make(chan struct{})}
	go func() {
		defer close(f.watched)
		c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "Example computer", Online: true})
	}()
	return f, old
}

func TestScheduledClaudeHeadlessConfirmationClearsMissedRun(t *testing.T) {
	for _, tc := range []struct {
		name   string
		extra  []string
		fields string
	}{
		{"hook error", nil, `,"hookInfos":[{"command":"personad hook"}],"hookErrors":["failed"],"failedHookErrorIndexes":[0],"preventedContinuation":false`},
		{"no hook command", nil, `,"hookInfos":[],"hookErrors":[],"preventedContinuation":false`},
		{"metadata lines", []string{
			`{"type":"api-request-route","sessionId":"chat-background"}`,
			`{"type":"atis-latch","sessionId":"chat-background"}`,
			`{"type":"last-prompt","sessionId":"chat-background","lastPrompt":"Check updates."}`,
		}, `,"hookInfos":[{"command":"personad hook"}],"hookErrors":["failed"],"preventedContinuation":false`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer func() { cancel(); synctest.Wait() }()
				task := Task{ID: "digest", Title: "Digest", Prompt: "Check updates.", Repeat: RepeatDaily, Time: "08:00", Enabled: true}
				f, old := newHeadlessWatcherFixture(t, ctx, task)
				synctest.Wait()
				f.component.sched.Mu.Lock()
				initial := missedRuns(f.component.sched.Runs, old.At.Add(-time.Hour), nil)
				f.component.sched.Mu.Unlock()
				if len(initial) != 1 || initial[0].ID != old.ID {
					t.Fatalf("initial missedRuns = %+v, want the earlier failure", initial)
				}
				chat := scheduletest.NewTranscriptChat(t, false)
				chat.User(f.prompt.Text)
				chat.ToolCall("ok")
				f.host.setItems(chat.Page(TaskStateTurns)...)
				f.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-background", Assistant: true, Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking})
				if _, err := f.stage(ctx, f.key, "cursor-2"); err != nil {
					t.Fatal(err)
				}
				chat.Write(schedHeadlessAnswer)
				for _, line := range tc.extra {
					chat.Write(line)
				}
				chat.Write(schedStopSummary(tc.fields))
				f.host.setItems(chat.Page(TaskStateTurns)...)
				f.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-background", Assistant: true, Agent: "claude", Status: proto.StatusDone, State: proto.StateIdle})
				select {
				case <-f.watched:
				case <-time.After(8 * f.component.TurnPoll()):
					t.Fatal("watch still open")
				}
				synctest.Wait()
				f.component.sched.Mu.Lock()
				runs := slices.Clone(f.component.sched.Runs)
				f.component.sched.Mu.Unlock()
				var got ScheduleRun
				for _, r := range runs {
					if r.ID == f.run.ID {
						got = r
					}
				}
				if got.Phase != assistantwire.ScheduleSucceeded {
					t.Fatalf("run phase = %s, want succeeded", got.Phase)
				}
				if missed := missedRuns(runs, old.At.Add(-time.Hour), nil); len(missed) != 0 {
					t.Fatalf("missedRuns after confirmation = %+v, want none", missed)
				}
				if note := f.note(); note == nil || note.Text != "cursor-2" || note.Revision != 1 {
					t.Fatalf("staged state = %+v, want cursor-2 at revision 1", note)
				}
			})
		})
	}
}

var rapidScheduleMetaTypes = []string{
	"ai-title", "api-request", "api-request-blob", "api-request-route", "api-request-shape", "atis-latch",
	"cost-state", "custom-title", "file-history-snapshot", "last-prompt", "mode", "permission-mode", "pr-link", "tools-used",
}

func TestRapidScheduleHeadlessStopSummary(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		task := Task{ID: "digest", Title: "Digest", Prompt: "Check updates.", Repeat: RepeatDaily, Time: "08:00", Enabled: true}
		row := proto.Session{MachineID: "mac", SessionID: "chat-background", Assistant: true, Agent: "claude", Status: proto.StatusDone, State: proto.StateIdle}
		h := &decisionLogHost{roundTrackingTestHost: &roundTrackingTestHost{runCtx: t.Context(), session: row}}
		c := New(h)
		key := c.OpenTaskStateDraft()
		now := time.Date(2026, 10, 28, 8, 0, 0, 0, time.UTC)
		promptText, err := json.Marshal(settlementPrompt(task, key, now).Text)
		if err != nil {
			rt.Fatal(err)
		}
		lines := []string{fmt.Sprintf(`{"type":"user","uuid":"prompt","sessionId":"chat-background","entrypoint":"sdk-cli","timestamp":"2026-10-28T07:59:59Z","message":{"role":"user","content":%s}}`, promptText)}

		replyEntrypoint := "sdk-cli"
		if rapid.IntRange(0, 7).Draw(rt, "badReplyEntrypoint") == 0 {
			replyEntrypoint = "cli"
		}
		stopReason := "end_turn"
		if rapid.IntRange(0, 7).Draw(rt, "badStopReason") == 0 {
			stopReason = "tool_use"
		}
		replyText := "Ready."
		if rapid.IntRange(0, 7).Draw(rt, "badReplyText") == 0 {
			replyText = "No response requested."
		}
		lines = append(lines, fmt.Sprintf(`{"type":"assistant","uuid":"answer","sessionId":"chat-background","entrypoint":%q,"timestamp":"2026-10-28T08:43:00Z","message":{"role":"assistant","stop_reason":%q,"content":[{"type":"text","text":%q}]}}`,
			replyEntrypoint, stopReason, replyText))

		metaCount := rapid.IntRange(0, 3).Draw(rt, "metaCount")
		for i := range metaCount {
			typ := rapidScheduleMetaTypes[rapid.IntRange(0, len(rapidScheduleMetaTypes)-1).Draw(rt, fmt.Sprintf("metaType%d", i))]
			lines = append(lines, fmt.Sprintf(`{"type":%q,"sessionId":"chat-background"}`, typ))
		}
		nonMeta := false
		if rapid.IntRange(0, 9).Draw(rt, "interveningDraw") >= 8 {
			nonMeta = true
			switch rapid.IntRange(0, 3).Draw(rt, "interveningKind") {
			case 0:
				lines = append(lines, `{"type":"progress","uuid":"progress","sessionId":"chat-background","entrypoint":"sdk-cli"}`)
			case 1:
				lines = append(lines, `{"type":"user","uuid":"more","sessionId":"chat-background","entrypoint":"sdk-cli","message":{"role":"user","content":"More."}}`)
			case 2:
				lines = append(lines, `{"type":"attachment","uuid":"queued","sessionId":"chat-background","entrypoint":"sdk-cli","attachment":{"type":"queued_command","prompt":"More.","commandMode":"prompt","origin":{"kind":"human"}}}`)
			default:
				lines = append(lines, `{"type":"system","subtype":"informational","uuid":"info","sessionId":"chat-background","entrypoint":"sdk-cli","content":"notice"}`)
			}
		}

		prevented := "false"
		if rapid.IntRange(0, 3).Draw(rt, "badPrevented") == 0 {
			prevented = rapid.SampledFrom([]string{"true", "absent", "null"}).Draw(rt, "preventedBad")
		}
		hookErrors := rapid.SampledFrom([]string{"absent", "empty", "failed"}).Draw(rt, "hookErrors")
		hookInfos := rapid.SampledFrom([]string{"absent", "empty", "blank", "command"}).Draw(rt, "hookInfos")
		summaryParent := "answer"
		if rapid.IntRange(0, 7).Draw(rt, "badSummaryParent") == 0 {
			summaryParent = "other"
		}
		summaryUUID := "stop"
		if rapid.IntRange(0, 7).Draw(rt, "badSummaryUUID") == 0 {
			summaryUUID = ""
		}
		var fields strings.Builder
		if hookErrors == "empty" {
			fields.WriteString(`,"hookErrors":[]`)
		} else if hookErrors == "failed" {
			fields.WriteString(`,"hookErrors":["failed"],"failedHookErrorIndexes":[0]`)
		}
		switch hookInfos {
		case "empty":
			fields.WriteString(`,"hookInfos":[]`)
		case "blank":
			fields.WriteString(`,"hookInfos":[{"command":"  "}]`)
		case "command":
			fields.WriteString(`,"hookInfos":[{"command":"personad hook"}]`)
		}
		switch prevented {
		case "false":
			fields.WriteString(`,"preventedContinuation":false`)
		case "true":
			fields.WriteString(`,"preventedContinuation":true`)
		case "null":
			fields.WriteString(`,"preventedContinuation":null`)
		}
		lines = append(lines, fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":%q,"parentUuid":%q,"sessionId":"chat-background","entrypoint":"sdk-cli","timestamp":"2026-10-28T08:43:01Z"%s}`,
			summaryUUID, summaryParent, fields.String()))

		meta := &transcript.Meta{}
		var items []proto.Item
		for i, line := range lines {
			items = append(items, transcript.ParseLine(i+1, []byte(line), meta)...)
		}
		h.items = items
		run := ScheduleRun{ID: "run-digest", Kind: "routine", RefID: task.ID, Title: task.Title, At: now, MachineID: "mac", SessionID: "chat-background"}
		_, ok := c.runSucceeded(t.Context(), run, row, key)
		wantAccepted := replyEntrypoint == "sdk-cli" && stopReason == "end_turn" && replyText == "Ready." &&
			prevented == "false" && summaryParent == "answer" && summaryUUID == "stop" && !nonMeta
		if ok != wantAccepted {
			rt.Fatalf("runSucceeded = %v, want %v (lines=%v, logs=%v)", ok, wantAccepted, lines, h.lines)
		}
		old := ScheduleRun{ID: "run-old", RefID: task.ID, At: now.Add(-time.Hour), Status: RunFailed, Phase: assistantwire.ScheduleFailed}
		phase := assistantwire.ScheduleUnconfirmed
		if ok {
			phase = assistantwire.ScheduleSucceeded
		}
		fresh := ScheduleRun{ID: run.ID, RefID: task.ID, At: now, Status: RunOK, Phase: phase}
		missed := missedRuns([]ScheduleRun{old, fresh}, now.Add(-2*time.Hour), nil)
		if ok && len(missed) != 0 {
			rt.Fatalf("missedRuns = %+v after confirmation, want none", missed)
		}
		if !ok && (len(missed) != 1 || missed[0].ID != old.ID) {
			rt.Fatalf("missedRuns = %+v while unconfirmed, want the earlier failure", missed)
		}
	})
}
