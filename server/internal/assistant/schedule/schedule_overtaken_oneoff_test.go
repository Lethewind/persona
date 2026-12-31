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

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	overtakenRunID  = "run_once"
	overtakenAnswer = "The build passed."
	overtakenError  = "API Error: 503 upstream unavailable"
)

// overtakenTurnItems is one finished Antigravity turn: its end shares the reply's sequence and timestamp.
func overtakenTurnItems(seq int, src *proto.MessageSource, ask, reply string, start, end time.Time) []proto.Item {
	in, out := fmt.Sprintf("%d@a", seq), fmt.Sprintf("%d@a", seq+1)
	return []proto.Item{
		{ID: in + "#0", Seq: seq, Role: "user", Kind: proto.KindText, Text: ask, TS: start, Source: src},
		{ID: out + "#0", Seq: seq + 1, Role: "assistant", Kind: proto.KindText, Text: reply, TS: end},
		{ID: out + "#turn_duration", Seq: seq + 1, Role: "system", Kind: TurnDurationKind, TS: end,
			TurnDuration: &proto.TurnDuration{Source: "agy_turn_end", ParentUUID: out, UserItemID: in + "#0"}},
	}
}

func overtakenOwnTurn(start time.Time, reply string) []proto.Item {
	return overtakenTurnItems(1, &proto.MessageSource{Kind: proto.SourceFollowup, ScheduleRunID: overtakenRunID},
		"Check the build", reply, start, start.Add(32*time.Second))
}

func overtakenSupervision(seq int, start time.Time, reply string) []proto.Item {
	return overtakenTurnItems(seq, &proto.MessageSource{Kind: proto.SourceSupervision}, "How far is the task?", reply, start, start.Add(5*time.Second))
}

// overtakenWatch follows a one-off run from its dispatch until the watch returns. The later input lands 39 s in, before
// two idle polls could see the gap after the run's own reply, and everything is in the transcript after a minute.
type overtakenWatch struct {
	whole bool // the runtime writes whole-second timestamps, as Antigravity does; the hub's run time keeps fractions
	own   func(start time.Time) []proto.Item
	later func(start time.Time) []proto.Item
	after func(*proto.Session) // the conversation after a minute; nil: it never goes idle
	wrap  func(*transientTestHost) Host
	// prepare changes the run before its watch starts; play replaces own, later and after with a sequence of its own.
	prepare func(*Component, *ScheduleRun)
	play    func(*overtakenStage)
	// settled looks at the component once the watch returned, still inside the bubble.
	settled func(*Component, ScheduleRun, Task)
}

// overtakenStage is the conversation a play moves on while the watch follows its run.
type overtakenStage struct {
	start   time.Time // when the run's prompt was written
	host    *transientTestHost
	base    *platformtest.FakeBase
	session proto.Session
	items   []proto.Item
}

// show adds items to the transcript and moves the session row on, as its computer reports both.
func (s *overtakenStage) show(change func(*proto.Session), items ...proto.Item) {
	s.items = slices.Concat(s.items, items)
	s.host.setItems(s.items...)
	change(&s.session)
	s.session.Rev++
	s.base.SetSessions("mac", s.session)
}

type overtakenResult struct {
	run    ScheduleRun
	pushes []assistantwire.Notification
	sends  int
	took   time.Duration
}

func overtakenIdle(s *proto.Session) { s.Status, s.State = proto.StatusDone, proto.StateIdle }

func (w overtakenWatch) follow(t *testing.T) (res overtakenResult) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		at := time.Now().UTC().Add(700 * time.Millisecond)
		advance(time.Until(at))
		start := at
		if w.whole {
			start = at.Truncate(time.Second)
		}
		session := proto.Session{MachineID: "mac", SessionID: "chat-once", Assistant: true, Agent: "antigravity",
			Status: proto.StatusWorking, State: proto.StateWorking}
		c, host, base := newTransientHarness(t, "fu_once", runCtx, session)
		if w.wrap != nil {
			c = NewWithFeatures(w.wrap(host), nil, nil, host.PushRoutine, fakeWaits{}.wired())
			c.sched.Loaded = true
		}
		run := ScheduleRun{ID: overtakenRunID, Kind: "followup", RefID: "fu_once", Title: "Follow up", Due: at, Of: at, At: at,
			Status: RunOK, Phase: assistantwire.ScheduleAccepted, MachineID: "mac", SessionID: session.SessionID}
		task := Task{ID: run.RefID, Title: run.Title, Prompt: "Check the build", Repeat: RepeatOnce, At: at,
			MachineID: "mac", SessionID: session.SessionID, promptRunID: run.ID}
		c.sched.Tasks, c.sched.Runs = []Task{task}, []ScheduleRun{run}
		if w.prepare != nil {
			w.prepare(c, &run)
			c.sched.Runs[0] = run
		}
		var own, later []proto.Item
		if w.play == nil {
			own, later = w.own(start), w.later(start.Add(39*time.Second))
			host.setItems(own[:1]...)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true})
		}()
		if w.play != nil {
			w.play(&overtakenStage{start: start, host: host, base: base, session: session})
		} else {
			advance(39 * time.Second)
			host.setItems(slices.Concat(own, later[:1])...)
			advance(21 * time.Second)
			host.setItems(slices.Concat(own, later)...)
			if w.after != nil {
				w.after(&session)
				base.SetSessions("mac", session)
			}
		}
		<-done
		sends, _ := host.sendRecords()
		c.sched.Mu.Lock()
		res = overtakenResult{run: c.sched.Runs[0], pushes: host.pushList(), sends: len(sends), took: time.Since(at)}
		c.sched.Mu.Unlock()
		if w.settled != nil {
			w.settled(c, run, task)
		}
	})
	return res
}

func (r overtakenResult) check(t *testing.T, phase assistantwire.ScheduleRunPhase, status string, pushes int) {
	t.Helper()
	if r.run.Phase != phase || r.run.Status != status {
		t.Errorf("recorded %s/%s %q after %s, want %s/%s", r.run.Phase, r.run.Status, r.run.Error, r.took, phase, status)
	}
	if len(r.pushes) != pushes {
		t.Errorf("pushed %d notices, want %d: %+v", len(r.pushes), pushes, r.pushes)
	}
	if r.sends != 0 {
		t.Errorf("the run was sent again %d times", r.sends)
	}
}

func eachTimestampPrecision(t *testing.T, test func(t *testing.T, whole bool)) {
	t.Run("fractional seconds", func(t *testing.T) { test(t, false) })
	t.Run("whole seconds", func(t *testing.T) { test(t, true) })
}

// A one-off that answered is done, whatever the conversation went on to: its watch only ever saw the latest turn, waited
// out its 30 minutes and told the owner the result was unknown.
func TestOneOffRunOvertakenAfterItsReply(t *testing.T) {
	finished := func(start time.Time) []proto.Item { return overtakenOwnTurn(start, overtakenAnswer) }
	supervised := func(start time.Time) []proto.Item { return overtakenSupervision(3, start, "Noted.") }
	for _, tc := range []struct {
		name  string
		later func(time.Time) []proto.Item
		after func(*proto.Session)
	}{
		{"supervision", supervised, overtakenIdle},
		{"owner message", func(start time.Time) []proto.Item {
			items := overtakenTurnItems(3, nil, "And the release?", "Tomorrow.", start, start.Add(5*time.Second))
			items[0].ClientMsgID = "manual"
			return items
		}, overtakenIdle},
		{"another scheduled run", func(start time.Time) []proto.Item {
			return overtakenTurnItems(3, &proto.MessageSource{Kind: proto.SourceFollowup, ScheduleRunID: "run_other"},
				"Check the build", "Still green.", start, start.Add(5*time.Second))
		}, overtakenIdle},
		{"several later inputs", func(start time.Time) (items []proto.Item) {
			for i := range 6 {
				items = append(items, overtakenSupervision(3+2*i, start.Add(time.Duration(i)*6*time.Second), "Noted.")...)
			}
			return items
		}, overtakenIdle},
		{"later turn failed", func(start time.Time) []proto.Item { return overtakenSupervision(3, start, overtakenError) },
			func(s *proto.Session) { overtakenIdle(s); s.TurnError = overtakenError }},
		{"later turn stopped", func(start time.Time) []proto.Item { return supervised(start)[:1] },
			func(s *proto.Session) { s.Status, s.State = proto.StatusInterrupted, proto.StateIdle }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachTimestampPrecision(t, func(t *testing.T, whole bool) {
				res := overtakenWatch{whole: whole, own: finished, later: tc.later, after: tc.after}.follow(t)
				res.check(t, assistantwire.ScheduleSucceeded, RunOK, 0)
				if res.took > 2*time.Minute {
					t.Errorf("settled %s after the run started", res.took)
				}
			})
		})
	}
}

// The conversation can stay busy with later work for the rest of the watch. Look once more before calling it unknown.
func TestOneOffRunOvertakenUntilTheWatchEnds(t *testing.T) {
	eachTimestampPrecision(t, func(t *testing.T, whole bool) {
		res := overtakenWatch{whole: whole,
			own:   func(start time.Time) []proto.Item { return overtakenOwnTurn(start, overtakenAnswer) },
			later: func(start time.Time) []proto.Item { return overtakenSupervision(3, start, "Noted.") },
		}.follow(t)
		res.check(t, assistantwire.ScheduleSucceeded, RunOK, 0)
	})
}

// Without its own finished reply a run stays unknown: a later turn's answer is not its answer.
func TestOneOffRunOvertakenBeforeItsReply(t *testing.T) {
	for _, tc := range []struct {
		name string
		own  func(time.Time) []proto.Item
	}{
		{"no reply", func(start time.Time) []proto.Item { return overtakenOwnTurn(start, overtakenAnswer)[:1] }},
		{"only a tool call", func(start time.Time) []proto.Item {
			return append(overtakenOwnTurn(start, overtakenAnswer)[:1:1],
				proto.Item{ID: "2@a#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "t1", TS: start.Add(time.Second)})
		}},
		{"reply without its end", func(start time.Time) []proto.Item { return overtakenOwnTurn(start, overtakenAnswer)[:2] }},
		{"interrupted", func(start time.Time) []proto.Item {
			items := overtakenOwnTurn(start, "Checking")
			return slices.Insert(items, 1, proto.Item{ID: "stop", Seq: 1, Role: "system", Kind: proto.KindNotice,
				Text: transcript.InterruptedNotice, TS: start.Add(time.Second)})
		}},
		{"another run's reply", func(start time.Time) []proto.Item {
			items := overtakenOwnTurn(start, overtakenAnswer)
			items[0].Source.ScheduleRunID = "run_before"
			return items
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachTimestampPrecision(t, func(t *testing.T, whole bool) {
				res := overtakenWatch{whole: whole, own: tc.own, after: overtakenIdle,
					later: func(start time.Time) []proto.Item { return overtakenSupervision(3, start, "Noted.") }}.follow(t)
				res.check(t, assistantwire.ScheduleUnconfirmed, RunFailed, 1)
				if want := i18n.T(i18n.Default, "assistant-schedule.watch_unknown"); res.run.Error != want {
					t.Errorf("error %q, want %q", res.run.Error, want)
				}
			})
		})
	}
}

// The run's own terminal error is a failure the owner hears about once. It is not sent again: the later input may
// already have picked the work up.
func TestOneOffRunOvertakenAfterItsError(t *testing.T) {
	for name, after := range map[string]func(*proto.Session){"idle": overtakenIdle, "until the watch ends": nil} {
		t.Run(name, func(t *testing.T) {
			eachTimestampPrecision(t, func(t *testing.T, whole bool) {
				res := overtakenWatch{whole: whole, after: after,
					own:   func(start time.Time) []proto.Item { return overtakenOwnTurn(start, overtakenError) },
					later: func(start time.Time) []proto.Item { return overtakenSupervision(3, start, "Noted.") },
				}.follow(t)
				res.check(t, assistantwire.ScheduleFailed, RunFailed, 1)
				if res.run.Error != overtakenError {
					t.Errorf("error %q, want the run's own", res.run.Error)
				}
			})
		})
	}
}

// overtakenFlaggedError ends a turn on an error only the item's own flag tells: turnAPIError does not know the wording.
const overtakenFlaggedError = "The provider closed the stream."

func overtakenFlagged(turn []proto.Item) []proto.Item {
	for i := range turn {
		if turn[i].Role == "assistant" && turn[i].Kind == proto.KindText {
			turn[i].IsError = true
		}
	}
	return turn
}

// overtakenWorked puts a finished tool call before the reply of turn.
func overtakenWorked(turn []proto.Item) []proto.Item {
	at := turn[0].TS.Add(time.Second)
	return slices.Insert(turn, 1,
		proto.Item{ID: turn[0].ID + "/call", Seq: turn[0].Seq, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: turn[0].ID, TS: at},
		proto.Item{ID: turn[0].ID + "/result", Seq: turn[0].Seq, Role: "user", Kind: proto.KindToolResult, ToolUseID: turn[0].ID, Text: "ok", TS: at})
}

// An error the runtime only flags is no more a result for an overtaken run than for one that is still the latest turn,
// whatever the run did before it. It is not recorded as done or relayed, by the watch or by the checks after it.
func TestOneOffRunOvertakenAfterAFlaggedError(t *testing.T) {
	flagged := func(start time.Time) []proto.Item {
		return overtakenFlagged(overtakenOwnTurn(start, overtakenFlaggedError))
	}
	for _, tc := range []struct {
		name string
		own  func(time.Time) []proto.Item
	}{
		{"only the error", flagged},
		{"after a tool call", func(start time.Time) []proto.Item { return overtakenWorked(flagged(start)) }},
		{"after an answer that was cut off", func(start time.Time) []proto.Item {
			items := flagged(start)
			return slices.Insert(items, 1, proto.Item{ID: "1@a#1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "Checking", TS: start})
		}},
		{"continued after a model error", func(start time.Time) []proto.Item {
			own := overtakenWorked(overtakenTurnItems(1, &proto.MessageSource{Kind: proto.SourceFollowup, ScheduleRunID: overtakenRunID},
				"Check the build", overtakenError, start, start.Add(5*time.Second)))
			return slices.Concat(own, overtakenFlagged(continuedAttempt(3, start.Add(10*time.Second), overtakenFlaggedError)))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachTimestampPrecision(t, func(t *testing.T, whole bool) {
				var host *continuedHost
				var again ScheduleRun
				res := overtakenWatch{whole: whole, after: overtakenIdle, own: tc.own,
					wrap:  func(h *transientTestHost) Host { host = newContinuedHost(h); return host },
					later: func(start time.Time) []proto.Item { return overtakenSupervision(7, start, "Noted.") },
					settled: func(c *Component, run ScheduleRun, _ Task) {
						c.ReconcileRun(context.Background(), run.MachineID, run.SessionID)
						c.ReconcileMachineRuns(context.Background(), run.MachineID)
						again = c.sched.Runs[0]
					},
				}.follow(t)
				res.check(t, assistantwire.ScheduleUnconfirmed, RunOK, 0)
				if again.Phase != assistantwire.ScheduleUnconfirmed {
					t.Errorf("a later check recorded %s", again.Phase)
				}
				if _, _, kept, _ := host.snapshot(); len(kept) != 0 {
					t.Errorf("relayed %+v", kept)
				}
				if res.took > 2*time.Minute {
					t.Errorf("settled %s after the run started", res.took)
				}
			})
		})
	}
}

// The live watch is the reference: the same flagged reply, with nothing after it, ends the same way.
func TestOneOffRunEndsOnAFlaggedError(t *testing.T) {
	res := overtakenWatch{whole: true, play: func(s *overtakenStage) {
		turn := overtakenFlagged(overtakenOwnTurn(s.start, overtakenFlaggedError))
		s.show(continuedWorking, turn[0])
		advance(32 * time.Second)
		s.show(overtakenIdle, turn[1:]...)
	}}.follow(t)
	res.check(t, assistantwire.ScheduleUnconfirmed, RunOK, 0)
}

// overtakenPagedHost serves history one turn per page, as a node does when the later turns fill its page.
type overtakenPagedHost struct{ *transientTestHost }

func (h overtakenPagedHost) Call(ctx context.Context, machine, method string, params, out any) error {
	args, _ := params.(map[string]any)
	if method != assistantwire.DeviceSessionItems || args["turns"] != TaskStateTurns {
		return h.transientTestHost.Call(ctx, machine, method, params, out)
	}
	items, _ := h.LastTurnItems(ctx, machine, "")
	if before, _ := args["before_seq"].(int); before > 0 {
		items = slices.DeleteFunc(items, func(it proto.Item) bool { return it.Seq >= before })
	}
	start := len(items) - 1
	for start > 0 && items[start].Role != "user" {
		start--
	}
	page := map[string]any{"items": items[start:], "has_more": start > 0, "history": "h", "next_before_seq": items[start].Seq}
	raw, err := json.Marshal(page)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func TestOneOffRunOvertakenBeyondTheLatestPage(t *testing.T) {
	eachTimestampPrecision(t, func(t *testing.T, whole bool) {
		res := overtakenWatch{whole: whole, after: overtakenIdle,
			wrap: func(h *transientTestHost) Host { return overtakenPagedHost{h} },
			own:  func(start time.Time) []proto.Item { return overtakenOwnTurn(start, overtakenAnswer) },
			later: func(start time.Time) (items []proto.Item) {
				for i := range 3 {
					items = append(items, overtakenSupervision(3+2*i, start.Add(time.Duration(i)*6*time.Second), "Noted.")...)
				}
				return items
			}}.follow(t)
		res.check(t, assistantwire.ScheduleSucceeded, RunOK, 0)
	})
}

// Settling from history does what an ordinary success does, once: the main conversation gets this run's conclusion, and
// a watch rebuilt after a restart or a later reconcile adds nothing.
func TestOneOffRunOvertakenRelaysItsConclusionOnce(t *testing.T) {
	var relay *fallbackHost
	var again ScheduleRun
	res := overtakenWatch{whole: true, after: overtakenIdle,
		wrap: func(h *transientTestHost) Host {
			relay = &fallbackHost{transientTestHost: h, relay: true}
			return relay
		},
		own:   func(start time.Time) []proto.Item { return overtakenOwnTurn(start, overtakenAnswer) },
		later: func(start time.Time) []proto.Item { return overtakenSupervision(3, start, "Noted.") },
		settled: func(c *Component, run ScheduleRun, task Task) {
			c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true}, ScheduledRunWatch{rebuilt: true})
			c.ReconcileRun(context.Background(), run.MachineID, run.SessionID)
			c.ReconcileMachineRuns(context.Background(), run.MachineID)
			c.sched.Mu.Lock()
			again = c.sched.Runs[0]
			c.sched.Mu.Unlock()
		},
	}.follow(t)
	res.check(t, assistantwire.ScheduleSucceeded, RunOK, 0)
	if again.Phase != res.run.Phase || !again.CompletedAt.Equal(res.run.CompletedAt) || len(relay.pushList()) != 0 {
		t.Errorf("a second look changed the result: %s at %s, then %s at %s, %d pushes", res.run.Phase, res.run.CompletedAt,
			again.Phase, again.CompletedAt, len(relay.pushList()))
	}
	_, _, kept, _ := relay.snapshot()
	if len(kept) != 1 || kept[0].to != "main-chat" || !strings.Contains(kept[0].text, overtakenAnswer) {
		t.Errorf("relayed %+v, want this run's conclusion once", kept)
	}
}

// Whole-second timestamps put the prompt up to a second before the hub's own run time. Only that rounding is allowed:
// the run ID still has to match, and an earlier second is still an earlier input.
func TestReceiptTurnAcceptsWholeSecondInput(t *testing.T) {
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second).Add(700 * time.Millisecond)
	run := ScheduleRun{ID: overtakenRunID, RefID: "fu_once", At: at, Of: at, MachineID: "mac", SessionID: "chat-once"}
	second := at.Truncate(time.Second)
	for _, tc := range []struct {
		name  string
		items []proto.Item
		ok    bool
	}{
		{"same second", overtakenOwnTurn(second, overtakenAnswer), true},
		{"after the run started", overtakenOwnTurn(at.Add(time.Millisecond), overtakenAnswer), true},
		{"the second before", overtakenOwnTurn(second.Add(-time.Second), overtakenAnswer), false},
		{"just before that second", overtakenOwnTurn(second.Add(-time.Millisecond), overtakenAnswer), false},
		{"another run in the same second", overtakenTurnItems(1, &proto.MessageSource{Kind: proto.SourceFollowup, ScheduleRunID: "run_other"},
			"Check the build", overtakenAnswer, second, second.Add(time.Second)), false},
		{"the same input twice", append(overtakenOwnTurn(second, overtakenAnswer), overtakenTurnItems(5,
			&proto.MessageSource{Kind: proto.SourceFollowup, ScheduleRunID: overtakenRunID}, "Check the build", overtakenAnswer, second, second)...), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := append(tc.items, overtakenSupervision(9, second.Add(39*time.Second), "Noted.")...)
			turn, current := receiptTurn(items, run)
			if (len(turn) > 0) != tc.ok || current {
				t.Errorf("recognized %d items, current=%v, want ok=%v", len(turn), current, tc.ok)
			}
			if tc.ok && (len(turn) != 3 || turn[1].Text != overtakenAnswer) {
				t.Errorf("the turn is not the run's own: %+v", turn)
			}
		})
	}
}
