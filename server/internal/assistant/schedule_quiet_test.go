//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// quietFixture is a scheduled task that watches CI and pushes every run, whose round the hub has sent into its own
// conversation own-ci on server (#20495).
type quietFixture struct {
	s      *Service
	f      *fakeHub
	task   schedule.Task
	prompt proto.Item    // the round's scheduled prompt
	done   proto.Session // own-ci once the round's turn ended normally
}

func newQuietFixture(t *testing.T, s *Service, f *fakeHub, change func(*schedule.Task)) *quietFixture {
	t.Helper()
	task := schedule.Task{ID: "rt_ci", Title: "CI", Prompt: "Check CI on main; tell me only if it fails.", Repeat: schedule.RepeatInterval, EveryMinutes: 30,
		Enabled: true, RunMachineID: "server", RunSessionID: "own-ci", RunLauncher: "claude"}
	if change != nil {
		change(&task)
	}
	setTasks(s, task)
	basis, err := s.schedule().TaskGrantBasis(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s.schedule().NoteRound("server", task.RunSessionID, task.ID, basis, now)
	working := proto.Session{SessionID: task.RunSessionID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, Rev: 6, UpdatedAt: now}
	f.setSessions("server", working)
	return &quietFixture{s: s, f: f, task: task,
		prompt: proto.Item{ID: "u1", Role: "user", Kind: proto.KindText,
			Text: schedule.TaskPrompt(task, now, now, time.UTC, false, false, true), Source: schedule.TaskMessageSource(task), TS: now},
		done: proto.Session{SessionID: task.RunSessionID, MachineID: "server", Assistant: true, Status: proto.StatusDone,
			LastText: "CI on main passed.", Rev: 7, UpdatedAt: now.Add(time.Minute)},
	}
}

func quietUse(id, tool string) proto.Item {
	return proto.Item{ID: "use-" + id, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__" + tool, ToolUseID: id}
}

func quietResult(id string, failed bool) proto.Item {
	return proto.Item{ID: "res-" + id, Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: `{"quiet":true}`, IsError: failed}
}

func quietReply(text string) proto.Item {
	return proto.Item{ID: "reply", Role: "assistant", Kind: proto.KindText, Text: text}
}

// callQuiet is the round's turn calling schedule_run_quiet, as the hub's tool sees it mid-turn.
func (x *quietFixture) callQuiet(t *testing.T, summary string) error {
	t.Helper()
	x.f.setItems(x.prompt, quietUse("q1", schedule.ScheduleRunQuietTool))
	_, err := runToolOn(x.s, "server", x.task.RunSessionID, schedule.ScheduleRunQuietTool, map[string]any{"summary": summary})
	return err
}

// end ends the turn as sess with items after the prompt.
func (x *quietFixture) end(sess proto.Session, items ...proto.Item) {
	x.f.setItems(append([]proto.Item{x.prompt}, items...)...)
	x.f.setSessions("server", sess)
}

// quiet: the finished push (notifyFinishedNow) and the channels' mirror (quietTaskTurn) both leave the turn out.
func (x *quietFixture) quiet(sess proto.Session) bool {
	ctx := context.Background()
	_, pushQuiet := x.s.schedule().QuietRunTurn(ctx, "server", sess)
	mirrorQuiet := x.s.quietTaskTurn(ctx, "server", sess.SessionID)
	return pushQuiet && mirrorQuiet
}

func unreadRow(sess proto.Session) []proto.Session {
	sess.State = proto.StateUnread
	return []proto.Session{sess}
}

// A run whose task reports only on a condition, and that found it not met, ends as nothing to report: no finished
// push or channel mirror, its conversation stays read at that turn, and the run is in the history as quiet with its
// summary, left out of the notifications log.
func TestScheduleRunQuietEndsTheRunSilently(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newStorelessService(t, f)
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
	x := newQuietFixture(t, s, f, nil)

	if err := x.callQuiet(t, "  CI on main passed\n(all 12 jobs)  "); err != nil {
		t.Fatalf("a scheduled run's own turn may end quiet: %v", err)
	}
	x.end(x.done, quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false), quietReply("CI on main passed."))
	if !x.quiet(x.done) {
		t.Fatal("a quiet run's normal finish is neither pushed nor mirrored")
	}

	run := schedule.ScheduleRun{Kind: "routine", RefID: x.task.ID, Title: "CI", At: time.Now(), Status: schedule.RunOK, MachineID: "server", SessionID: "own-ci"}
	run.ID = s.schedule().RecordRun(run)
	call, ok := s.schedule().QuietRunTurn(context.Background(), "server", x.done)
	if !ok || call.Task != x.task.ID || call.Summary != "CI on main passed (all 12 jobs)" {
		t.Fatalf("the call is the run's, its summary one line: %+v %v", call, ok)
	}
	rows := unreadRow(x.done)
	s.schedule().ApplyQuietRunUnread(rows)
	if rows[0].State != proto.StateUnread {
		t.Fatal("before the run is recorded quiet its conversation reads as ever")
	}
	s.schedule().RecordQuietRun(run, call, "server", x.done)
	got := runByID(t, s, run.ID)
	if !got.Quiet || got.Status != schedule.RunOK || got.Summary != call.Summary || got.QuietRev != 7 {
		t.Fatalf("the history keeps the run, ok and quiet with its summary: %+v", got)
	}
	s.schedule().ApplyQuietRunUnread(rows)
	if rows[0].State != proto.StateIdle {
		t.Fatalf("its conversation does not turn unread for the quiet turn: %s", rows[0].State)
	}
	later := x.done
	later.Rev, later.UpdatedAt, later.LastText = 8, later.UpdatedAt.Add(time.Minute), "Here are the details."
	rows = unreadRow(later)
	s.schedule().ApplyQuietRunUnread(rows)
	if rows[0].State != proto.StateUnread {
		t.Fatal("a later turn in that conversation is unread as ever")
	}
	failed := x.done
	failed.TurnError = "overloaded"
	rows = unreadRow(failed)
	s.schedule().ApplyQuietRunUnread(rows)
	if rows[0].State != proto.StateUnread {
		t.Fatal("an error on the row keeps it unread")
	}

	// A restart rebuilds the mark from the history; a later run that was not quiet ends it.
	fresh := &schedule.QuietRunBook{}
	fresh.Restore([]schedule.ScheduleRun{got}, s.quietRowAt)
	if !fresh.Holds(x.done) {
		t.Fatal("the quiet mark survives a restart")
	}
	fresh.Restore([]schedule.ScheduleRun{got, {ID: "r2", SessionID: "own-ci", Status: schedule.RunOK}}, s.quietRowAt)
	if fresh.Holds(x.done) {
		t.Fatal("a later ordinary run of that conversation ends the mark")
	}
}

// Without the call, a run is pushed, mirrored and unread exactly as before; a task that pushes only what it asks
// for keeps its own quiet finish.
func TestScheduleRunWithoutQuietIsUnchanged(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newStorelessService(t, f)
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
	x := newQuietFixture(t, s, f, nil)
	x.end(x.done, quietReply("CI on main passed."))
	if _, ok := s.schedule().QuietRunTurn(context.Background(), "server", x.done); ok || s.quietTaskTurn(context.Background(), "server", "own-ci") {
		t.Fatal("a run that did not call schedule_run_quiet is pushed and mirrored")
	}
	rows := unreadRow(x.done)
	s.schedule().ApplyQuietRunUnread(rows)
	if rows[0].State != proto.StateUnread {
		t.Fatal("its conversation reads unread as before")
	}
}

// A failed run, or one that needs the user, is never quiet, whatever it called; nor is a turn that told the user
// something, one the user's own message came into, or one whose call was refused.
func TestScheduleRunQuietNeverHidesAFailureOrTheUser(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newStorelessService(t, f)
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
	quietTurn := []proto.Item{quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false), quietReply("CI on main passed.")}
	for _, c := range []struct {
		name  string
		sess  func(proto.Session) proto.Session
		items []proto.Item
	}{
		{"model error", func(s proto.Session) proto.Session { s.TurnError = "overloaded"; return s }, quietTurn},
		{"usage limit", func(s proto.Session) proto.Session {
			s.TurnError, s.TurnErrorKind = "limit reached", proto.TurnErrorUsageLimit
			return s
		}, quietTurn},
		{"cut off", func(s proto.Session) proto.Session { s.LastText = "API Error: 529 overloaded"; return s }, quietTurn},
		{"a card waits for the user", func(s proto.Session) proto.Session { s.PendingInteractions = 1; return s }, quietTurn},
		{"needs you", func(s proto.Session) proto.Session { s.State = proto.StateNeedsYou; return s }, quietTurn},
		{"asks for a reply", func(s proto.Session) proto.Session { s.AwaitsReply = true; return s }, quietTurn},
		{"blocked work", func(s proto.Session) proto.Session {
			s.Work = &proto.WorkState{Phase: proto.WorkBlocked}
			return s
		}, quietTurn},
		{"still working", func(s proto.Session) proto.Session { s.Status = proto.StatusWorking; return s }, quietTurn},
		{"a runtime that does not report its failures", func(s proto.Session) proto.Session { s.Agent = "dsh"; return s }, quietTurn},
		{"also told the user", nil, []proto.Item{quietUse("n1", "notify_user"), quietResult("n1", false), quietUse("q1", schedule.ScheduleRunQuietTool),
			quietResult("q1", false), quietReply("Told you.")}},
		{"also asked the user", nil, []proto.Item{quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false), quietUse("a1", "ask_user"),
			quietResult("a1", false), quietReply("Asked.")}},
		{"the quiet call failed", nil, []proto.Item{quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", true), quietReply("CI on main passed.")}},
		{"the user's message came in", nil, []proto.Item{quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false),
			{ID: "typed", Role: "user", Kind: proto.KindText, Text: "and the release branch?", Queued: true}, quietReply("Both passed.")}},
		{"another server's tool of that name", nil, []proto.Item{{ID: "use-x", Role: "assistant", Kind: proto.KindToolUse,
			ToolName: "mcp__other__schedule_run_quiet", ToolUseID: "x"}, quietResult("x", false), quietReply("CI on main passed.")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newQuietFixture(t, s, f, nil)
			if err := x.callQuiet(t, "CI on main passed"); err != nil {
				t.Fatal(err)
			}
			sess := x.done
			if c.sess != nil {
				sess = c.sess(sess)
			}
			x.end(sess, c.items...)
			if _, ok := s.schedule().QuietRunTurn(context.Background(), "server", sess); ok {
				t.Fatal("pushed as ever: not quiet")
			}
			if s.quietTaskTurn(context.Background(), "server", sess.SessionID) {
				t.Fatal("mirrored as ever: not quiet")
			}
		})
	}
}

// The tool ends only a scheduled run's own round, outside the main conversation and briefings.
func TestScheduleRunQuietIsRefusedOutsideARun(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newStorelessService(t, f)
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
	call := func(session string) error {
		_, err := runToolOn(s, "server", session, schedule.ScheduleRunQuietTool, map[string]any{"summary": "nothing new"})
		return err
	}

	x := newQuietFixture(t, s, f, nil)
	f.setItems(proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Is CI green?", TS: time.Now()}, quietUse("q1", schedule.ScheduleRunQuietTool))
	if err := call("own-ci"); err == nil || !strings.Contains(err.Error(), "not one") {
		t.Fatalf("the user's own turn cannot be hidden: %v", err)
	}
	if err := call("other"); err == nil {
		t.Fatal("a conversation with no round under way is refused")
	}
	if err := x.callQuiet(t, ""); err == nil {
		t.Fatal("a summary is required")
	}
	if err := x.callQuiet(t, strings.Repeat("x", schedule.QuietSummaryMax+1)); err == nil {
		t.Fatal("a summary is one short line")
	}

	b := newQuietFixture(t, s, f, func(t *schedule.Task) { t.Facts = true })
	if err := b.callQuiet(t, "nothing new"); err == nil || !strings.Contains(err.Error(), "briefing") {
		t.Fatalf("a briefing always reports: %v", err)
	}

	m := newQuietFixture(t, s, f, func(t *schedule.Task) { t.ID, t.RunSessionID = "rt_main", "main-1" })
	if err := m.callQuiet(t, "nothing new"); err == nil || !strings.Contains(err.Error(), "main conversation") {
		t.Fatalf("a run in the main conversation is never quiet: %v", err)
	}
	if !strings.Contains(toolDescription(t, s, schedule.ScheduleRunQuietTool), "nothing to report") {
		t.Fatal("the tool is listed with its description")
	}
}

// toolDescription is the description tool has in s's tool list.
func toolDescription(t *testing.T, s *Service, tool string) string {
	t.Helper()
	for _, it := range s.Tools(context.Background()) {
		if it.Name == tool {
			return it.Description
		}
	}
	t.Fatalf("no tool %s", tool)
	return ""
}

// The run's watcher records a quiet run as quiet once its turn ends; a run that did not call the tool, or failed,
// is recorded as before. With assistant.schedule_conclusion_relay in effect (#30415: stored on, or autonomous) the main
// conversation keeps the conclusion of every run but a quiet one, through the production scheduleHost.
func TestScheduleRunQuietWatcherRecordsTheRun(t *testing.T) {
	for _, c := range []struct {
		name, policy    string
		quiet           bool
		turnError, want string
		relayOn         bool
		closedState     string
		kept            int // messages the main conversation keeps for the run
	}{
		{"quiet", "", true, "", "quiet", true, "", 0},
		{"normal", "", false, "", "ok", false, "", 0},
		{"normal, relayed", "", false, "", "ok", true, "", 1},
		{"normal, autonomous", settings.OrchestrationAutonomous, false, "", "ok", false, "", 1},
		{"failed after the call", "", true, "authentication failed", schedule.RunFailed, true, "", 1}, // not transient; only its failure notice
		{"failed after acceptance", "", true, "authentication failed", schedule.RunFailed, true, reviewAccepted, 1},
		{"failed after cancellation", "", true, "authentication failed", schedule.RunFailed, true, reviewCancelled, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFakeHub().withMachine()
				s := New(Options{Hub: f, Logf: testLogf(t)})
				endWatchers(t)
				setSettings(t, s, func(v *Settings) {
					v.Main, v.OrchestrationPolicy, v.ScheduleConclusionRelay = "main-1", c.policy, map[bool]*bool{true: new(true)}[c.relayOn]
				})
				s.schedule().SetTurnPoll(time.Second)
				s.runRetry = time.Minute
				x := newQuietFixture(t, s, f, func(task *schedule.Task) {
					if c.closedState != "" {
						task.TodoID = "closed"
						putTodo(s, Todo{ID: task.TodoID, DoneAt: new(time.Now()), Supervision: &Supervision{Supervisor: "previous", State: c.closedState}})
					}
				})
				if c.quiet {
					if err := x.callQuiet(t, "CI on main passed"); err != nil {
						t.Fatal(err)
					}
				}
				// Retried: a failed run is not retried again, so the watcher ends with its outcome.
				run := schedule.ScheduleRun{Kind: "routine", RefID: x.task.ID, Title: "CI", At: time.Now(), Status: schedule.RunOK, MachineID: "server",
					SessionID: "own-ci", Retried: true}
				run.ID = s.schedule().RecordRun(run)
				ended := make(chan struct{})
				go func() {
					s.schedule().WatchScheduledRun(run, x.task, Device{ID: "server", Name: "Example computer"})
					close(ended)
				}()
				synctest.Wait()
				<-time.After(2 * s.schedule().TurnPoll())
				synctest.Wait()
				items := []proto.Item{quietReply("CI on main passed."), turnDurationItem()}
				if c.quiet {
					items = append([]proto.Item{quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false)}, items...)
				}
				done := x.done
				done.TurnError = c.turnError
				if c.turnError != "" {
					done.TurnErrorKind = proto.TurnErrorUser
				}
				x.end(done, items...)
				select {
				case <-ended:
				case <-time.After(10 * s.schedule().TurnPoll()):
					t.Fatal("the watcher did not end")
				}
				got := runByID(t, s, run.ID)
				status := got.Status
				if got.Quiet {
					status = "quiet"
				}
				if status != c.want || got.Quiet && got.Summary != "CI on main passed" {
					t.Fatalf("recorded %s (%+v), want %s", status, got, c.want)
				}
				if len(s.relays.st.Later["previous"]) != 0 {
					t.Fatal("a closed task received the failure in addition to the main conversation")
				}
				if kept := s.relays.st.Later["main-1"]; len(kept) != c.kept || c.kept > 0 && !strings.Contains(kept[0].Text, "task=rt_ci") {
					t.Fatalf("the main conversation kept %+v, want %d", kept, c.kept)
				}
			})
		})
	}
}

// The notifications log lists a scheduled run that has no notification of its own, but not one that ended as
// nothing to report.
func TestNotificationsLogLeavesOutQuietRuns(t *testing.T) {
	ft := newFleetTest(t)
	s := ft.s
	now := time.Now().UTC()
	sc, err := s.schedule().LockedSchedule(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sc.Tasks = []schedule.Task{{ID: "rt_ci", Title: "CI", Repeat: schedule.RepeatInterval, EveryMinutes: 30}}
	sc.Runs = []schedule.ScheduleRun{
		{ID: "r-ok", Kind: "routine", RefID: "rt_ci", Title: "CI", At: now.Add(-time.Hour), Status: schedule.RunOK, MachineID: "mac", SessionID: "own-ci"},
		{ID: "r-quiet", Kind: "routine", RefID: "rt_ci", Title: "CI", At: now.Add(-30 * time.Minute), Status: schedule.RunOK, MachineID: "mac",
			SessionID: "own-ci", Quiet: true, Summary: "CI on main passed"},
	}
	sc.Mu.Unlock()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, n := range list.Notifications {
		ids = append(ids, string(n.ID))
	}
	if strings.Join(ids, ",") != "run:r-ok" {
		t.Fatalf("notifications %v, want only run:r-ok", ids)
	}
}

func runByID(t *testing.T, s *Service, id string) schedule.ScheduleRun {
	t.Helper()
	sc, err := s.schedule().LockedSchedule(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Mu.Unlock()
	for _, r := range sc.Runs {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no run %s", id)
	return schedule.ScheduleRun{}
}
