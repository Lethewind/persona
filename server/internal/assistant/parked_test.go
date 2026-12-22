//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func forgetUntold(s *Service) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer, b.timerAt = nil, time.Time{}
	}
	b.pending, b.sent = map[string]superviseSignal{}, map[string]string{}
}

func TestParkedIsRefusedWithoutEachRequiredField(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	for _, tc := range []struct {
		name string
		drop func(map[string]any)
		want string
	}{
		{"no reason", func(a map[string]any) { delete(a, "reason") }, "reason (one sentence: what the task waits for)"},
		{"a blank reason", func(a map[string]any) { a["reason"] = "  " }, "reason (one sentence: what the task waits for)"},
		{"no waiting_on", func(a map[string]any) { delete(a, "waiting_on") }, "waiting_on (what kind of thing it waits on: someone_else, external_event, date)"},
		{"a waiting_on that is none of them", func(a map[string]any) { a["waiting_on"] = "later" }, "waiting_on ("},
		{"an owner decision is not a park", func(a map[string]any) { a["waiting_on"] = parkOwnerPriority }, "owner_priority is an owner decision: use needs_user"},
		{"an until that is no time", func(a map[string]any) { a["until"] = "soon" }, `until "soon": give a duration`},
		{"an until past 14 days", func(a map[string]any) { a["until"] = "31d" }, "park_deadline_exceeded"},
		{"an until that passed", func(a map[string]any) { a["until"] = "2020-01-01T00:00:00Z" }, "must be between 1 minute and 14 days"},
	} {
		args := waitingPark()
		tc.drop(args)
		_, err := reviewErr(s, todo.ID, args)
		if err == nil || !strings.Contains(err.Error(), tc.want) || (tc.want != "park_deadline_exceeded" && !strings.Contains(err.Error(), "parked is refused")) {
			t.Errorf("%s: err = %v, want it to name %q", tc.name, err, tc.want)
		}
		if v := todoNow(s, todo.ID).Supervision; v.State != "" || len(v.Reviews) != 0 {
			t.Fatalf("%s: the ledger changed: %+v", tc.name, v)
		}
	}
	_, err := reviewErr(s, todo.ID, map[string]any{"verdict": "parked"})
	if err == nil || !strings.Contains(err.Error(), "reason (") || !strings.Contains(err.Error(), "waiting_on (") {
		t.Fatalf("err = %v", err)
	}
	if _, err := reviewErr(s, todo.ID, map[string]any{"verdict": "cancelled", "until": "3d"}); err == nil || !strings.Contains(err.Error(), "parked only") {
		t.Fatalf("until on another verdict: %v", err)
	}
	if _, err := reviewErr(s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "note": "waits for the experiment's scope"}); err == nil {
		t.Fatal("a needs_user that is no decision was not refused")
	}
	args := waitingPark()
	args["todo_id"] = todo.ID
	raw, _ := json.Marshal(args)
	if _, err := s.runTool(context.Background(), "server", "conv2", "task_review", raw); err == nil {
		t.Fatal("another conversation parked it")
	}
	if v := todoNow(s, todo.ID).Supervision; v.State != "" || len(v.Reviews) != 0 {
		t.Fatalf("another conversation's park changed the ledger: %+v", v)
	}
}

func TestTaskReviewParkUnlistedHistory(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	f.setSessions("box")
	id := todo.Agents[0].SessionID
	f.answerNode("session.info", func(string, json.RawMessage) (any, error) {
		return map[string]any{"session_id": id, "stop_cause": proto.StopTaskCompleted}, nil
	})
	if _, err := reviewErr(s, todo.ID, waitingPark()); err == nil || !strings.Contains(err.Error(), "cannot confirm") {
		t.Fatalf("old info passed: %v", err)
	}
	f.answerNode("session.info", func(_ string, raw json.RawMessage) (any, error) {
		if !strings.Contains(string(raw), `"check_stopped":true`) {
			t.Error("missing stop request")
		}
		return map[string]any{"session_id": id, "confirmed_stopped": true}, nil
	})
	if s.taskRuntimeSettled(t.Context(), todo) {
		t.Fatal("missing transcript settled a turn")
	}
	if _, err := reviewErr(s, todo.ID, waitingPark()); err != nil {
		t.Fatal(err)
	}
	cur := todoNow(s, todo.ID)
	if cur.Supervision.parking() == nil || !cur.Agents[0].active() || len(s.stuckWatch(t.Context(), time.Now().Add(2*time.Hour), nil)) != 0 {
		t.Fatal("park did not retain its Agent and silence the stuck watch")
	}
	if _, ok := allStoppedSignal(cur, []Todo{cur}, nil, time.Now().Add(time.Hour)); ok {
		t.Fatal("parked task escalated")
	}
}

func TestArchivedTurnStillNeedsNativeEnd(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	f.setSessions("box")
	id := todo.Agents[0].SessionID
	row := proto.Session{SessionID: id, Agent: "codex", SourceKind: "codex_history", Status: proto.StatusOffline, Rev: 14, UpdatedAt: time.Now(), Capabilities: &proto.SessionCapabilities{Read: true}}
	f.answerNode("session.info", func(string, json.RawMessage) (any, error) {
		return map[string]any{"session_id": id, "confirmed_stopped": true, "stopped_history": row}, nil
	})
	f.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: "waiting for review"})
	if s.taskRuntimeSettled(t.Context(), todo) {
		t.Fatal("open history was judged")
	}
	row.Rev++
	f.setItems(proto.Item{ID: "end", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "turn"}, TS: time.Now()})
	if !s.taskRuntimeSettled(t.Context(), todo) {
		t.Fatal("verified archive still holds settlement")
	}
	rows := s.stoppedHistory(t.Context(), todo, nil, nil)
	if holders := taskSettleHolders(todo, rows, s.roundProofs(t.Context(), todo, rows).ProvenSet(rows), nil); holders != "" {
		t.Fatal(holders)
	}
}

func TestTaskReviewParkRequiresExternalObjectAndIdleAgent(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	_, err := reviewErr(s, todo.ID, waitingPark())
	if err == nil || !strings.Contains(err.Error(), "still executing") || todoNow(s, todo.ID).Supervision.parking() != nil {
		t.Fatalf("working Agent was parked: %v", err)
	}
	agentTurn(s, f, proto.StatusIdle, "", 0)
	if _, err := reviewErr(s, todo.ID, waitingPark()); err != nil {
		t.Fatalf("idle Agent with external evidence: %v", err)
	}

	s2, _, todo2 := newSupervisedService(t)
	missing := waitingPark()
	missing["waiting_on"] = parkDate
	missing["until"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	missing["evidence"] = map[string]any{"kind": "date", "next_actor": "external", "target": "a clock", "wake": "time passes"}
	_, err = reviewErr(s2, todo2.ID, missing)
	if err == nil || !strings.Contains(err.Error(), "observable external object") {
		t.Fatalf("target-only date err = %v", err)
	}
}

// A parked task stays open and is nobody's to answer: its state and what it waits for are on the to-do, nothing asks
// the owner, and none of the signals that say work stopped are raised while it is parked.
func TestParkedTaskIsNotInNeedsYouAndSuppressesRoutineSignals(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := context.Background()
	agentTurn(s, f, proto.StatusWorking, "", 0)
	f.judge = `{"verdict":"waiting","reason":"waits for the design team"}`
	agentTurn(s, f, proto.StatusDone, "Blocked until the design team picks the icon set.", 0)
	waitFor(t, "the stop's signal", func() bool { return signalled(s, f, todo.ID, sigIdle, "Agent 停下了，但没做完") })
	forgetSignals(t, s)
	pushes := len(f.pushed())
	start := time.Now()
	args := waitingPark()
	args["until"] = "5d"
	got, err := reviewErr(s, todo.ID, args)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"is parked until", "It stays open", "supervision message (parked_due)", "parked 1 time(s) in a row"} {
		if !strings.Contains(got, want) {
			t.Errorf("the answer lacks %q: %s", want, got)
		}
	}
	cur := todoNow(s, todo.ID)
	v := cur.Supervision
	if cur.DoneAt != nil || v.state(cur) != reviewParked || v.Parked == nil {
		t.Fatalf("todo = %+v, ledger = %+v", cur, v)
	}
	if p := v.Parked; p.Reason != "The design team has to pick the icon set first" || p.WaitingOn != parkSomeoneElse || p.Count != 1 ||
		p.Until.Before(start.Add(5*24*time.Hour)) || p.Until.After(time.Now().Add(5*24*time.Hour)) {
		t.Fatalf("parked = %+v", p)
	}
	listed := listedTodos(t, s)[todo.ID]
	sup, _ := listed["supervision"].(map[string]any)
	parked, _ := sup["parked"].(map[string]any)
	if sup["state"] != "parked" || parked["reason"] != "The design team has to pick the icon set first" || parked["waiting_on"] != "someone_else" ||
		parked["count"] != float64(1) || parked["until"] == nil {
		t.Fatalf("supervision = %v", sup)
	}
	if ask := listedAsk(t, s, todo.ID); ask != nil || askOf(s, todo.ID) != nil {
		t.Fatalf("a parked task asks the owner: %v", ask)
	}
	if len(f.pushed()) != pushes {
		t.Fatalf("a parked task pushed: %+v", f.pushed()[pushes:])
	}
	if tr := triageTodo(listedTodo{Todo: cur}, noSessions, time.Now(), time.Time{}, time.UTC, false); tr.Section == triageWaiting {
		t.Fatalf("a parked task is filed as waiting on the owner: %+v", tr)
	}
	// Contact follow-up is actionable after three days. Routine stopped-work signals still stay suppressed.
	later := time.Now().Add(3 * 24 * time.Hour)
	stale := proto.Session{SessionID: "s1", MachineID: "box", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: time.Now().Add(-6 * time.Hour)}
	if sigs := watchSignals(cur, []proto.Session{stale}, later); len(sigs) != 1 || sigs[0].Kind != sigParkContactDue {
		t.Fatalf("signals while parked: %+v", sigs)
	}
	if o, ok := taskOrphan(cur, []orphanAgent{{machine: "box", session: "s1", reachable: true}}, later); ok {
		t.Fatalf("orphaned while parked: %+v", o)
	}
	s.superviseWatch(ctx, later)
	s.superviseJudged(ctx, cur, time.Now(), taskDoneCheck{Verdict: verdictNotDone, Reason: "not finished"}, nil)
	if got := pendingKinds(s, todo.ID); slices.ContainsFunc(got, func(kind string) bool { return kind != sigParkContactDue }) {
		t.Fatalf("signals while parked: %v", got)
	}
	if b, ok := s.briefOfTodo(todo.ID); !ok || !later.After(b.DueAt) || b.Overdue != nil {
		t.Fatalf("the brief's clock: %+v, %v", b, ok)
	}
	open := cur
	open.Supervision = v.clone()
	open.Supervision.State = ""
	if sigs := watchSignals(open, []proto.Session{stale}, later); len(sigs) != 1 || sigs[0].Kind != sigStalled {
		t.Fatalf("signals of the task when it is not parked: %+v", sigs)
	}
	if _, ok := taskOrphan(open, []orphanAgent{{machine: "box", session: "s1", reachable: true}}, later); !ok {
		t.Fatal("the task is not orphaned when it is not parked")
	}
	if h, _ := taskHealth(cur, nil, time.Now()); !strings.Contains(h, "已搁置到") || !strings.Contains(h, "等别人") ||
		!strings.Contains(h, "The design team has to pick the icon set first") {
		t.Fatalf("health = %q", h)
	}
	if _, err := reviewErr(s, todo.ID, map[string]any{"verdict": "cancelled", "note": "no longer wanted"}); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, todo.ID, waitingPark()); err == nil || !strings.Contains(err.Error(), "is done already") {
		t.Fatalf("parked a closed task: %v", err)
	}
}

// Parking also silences a stop the turn ledger had not told yet. The replay must acknowledge that obsolete signal,
// not emit it on every later sweep; without parking, the same untold ledger entry is the control and still replays.
func TestParkedTaskDoesNotReplayAnUntoldTurnSignal(t *testing.T) {
	for _, parked := range []bool{false, true} {
		t.Run(map[bool]string{false: "unparked control", true: "parked before ledger replay"}[parked], func(t *testing.T) {
			s, _, todo := newSupervisedService(t)
			s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			g := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "stop-before-park", Detail: "在等别人或别的事：旧决定"}
			markLeaderTurnSignalled(t, s, g)
			last := proto.Session{MachineID: "box", SessionID: "s1", Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()}
			s.tasks.turns.mu.Lock()
			s.tasks.turns.looked[turnRecoveryKey{Todo: todo.ID, Machine: last.MachineID, Session: last.SessionID}] = lookOf(last) // only the ledger replay is under test, not another transcript read
			s.tasks.turns.mu.Unlock()
			if parked {
				_, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *Supervision) bool {
					v.State = reviewParked
					v.Reviews = []TaskReview{{Verdict: reviewParked, At: time.Now().UTC(), Until: time.Now().UTC().Add(time.Hour),
						WaitingOn: parkSomeoneElse, Reason: "The design team decides"}}
					return true
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			s.watchTurn(context.Background(), todoNow(s, todo.ID), []proto.Session{last})
			got := pendingKinds(s, todo.ID)
			e, ok := s.turnOf(context.Background(), todo.ID)
			if !ok || e.Signal == nil {
				t.Fatalf("the turn signal is missing: %+v", e)
			}
			if parked {
				if len(got) != 0 {
					t.Fatalf("the pre-park turn replayed: %v", got)
				}
				if e.Signal.Told == nil {
					t.Fatal("the obsolete turn signal was left for every later sweep")
				}
			} else {
				if !slices.Contains(got, sigIdle) || e.Signal.Told != nil {
					t.Fatalf("the untold control did not replay: signals=%v turn=%+v", got, e.Signal)
				}
			}
		})
	}
}

func TestParkedDueComesOnceAtItsTimeAndAfterARestart(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := context.Background()
	args := waitingPark()
	args["until"] = "2h"
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s.superviseWatch(ctx, now.Add(time.Hour))
	if got := pendingKinds(s, todo.ID); len(got) != 0 {
		t.Fatalf("signals before its time: %v", got)
	}
	// Its time came, and the manager restarts before the supervision message goes out: the ledger still says it is
	// due and untold, so it is raised again.
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.last = time.Now() // a message just went: this one waits its turn, as after any other
	s.supervise.mu.Unlock()
	due := now.Add(3 * time.Hour)
	s.superviseWatch(ctx, due)
	if got := pendingKinds(s, todo.ID); !slices.Equal(got, []string{sigParkedDue}) {
		t.Fatalf("signals at its time: %v", got)
	}
	if r := todoNow(s, todo.ID).Supervision.parking(); r == nil || !r.DueAt.IsZero() {
		t.Fatalf("marked told before a message carried it: %+v", r)
	}
	forgetUntold(s)
	before := len(f.notices())
	s.superviseWatch(ctx, due.Add(time.Minute))
	waitFor(t, "the parked_due message", func() bool { return len(f.notices()) > before })
	n := f.notices()[before]
	for _, want := range []string{"搁置到期了", "The design team has to pick the icon set first", "等别人", "identical wait readings 1", "reminder only, no hard re-park limit",
		"signal=parked_due"} {
		if !strings.Contains(n, want) {
			t.Errorf("the message lacks %q:\n%s", want, n)
		}
	}
	if strings.Contains(n, "剩余搁置次数") || strings.Contains(n, "remaining identical readings") { // i18n-ignore: legacy supervision prompt
		t.Fatalf("external reply wait still advertises a hard re-park budget: %s", n)
	}
	waitFor(t, "the mark on the review", func() bool {
		r := todoNow(s, todo.ID).Supervision.parking()
		return r != nil && !r.DueAt.IsZero()
	})
	// Told: a manager that forgot what it told (a restart) does not tell it again while the supervisor has time to
	// act on it (an unanswered reminder is resent later: TestUnansweredParkedDueIsResentAndCapped).
	forgetSignals(t, s)
	told := todoNow(s, todo.ID).Supervision.parking().DueAt
	for _, d := range []time.Duration{time.Minute, 30 * time.Minute, parkedDueResendAfter - time.Minute} {
		s.superviseWatch(ctx, told.Add(d))
	}
	if got := pendingKinds(s, todo.ID); len(got) != 0 {
		t.Fatalf("told a second time: %v", got)
	}
	if got := len(f.notices()); got != before+1 {
		t.Fatalf("%d supervision messages, want one", got-before)
	}
	if st := todoNow(s, todo.ID).Supervision.State; st != reviewParked {
		t.Fatalf("state = %q", st)
	}
	args = waitingPark()
	args["reason"], args["until"] = "The design team moved its review to next week", "1h"
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	s.superviseWatch(ctx, time.Now().Add(30*time.Minute))
	if got := pendingKinds(s, todo.ID); len(got) != 0 {
		t.Fatalf("signals before the new time: %v", got)
	}
	s.superviseWatch(ctx, time.Now().Add(2*time.Hour))
	if got := pendingKinds(s, todo.ID); !slices.Equal(got, []string{sigParkedDue}) {
		t.Fatalf("signals at the new time: %v", got)
	}
}

// An unanswered reminder is retried up to the cap. A new park stops retries for the old one.
func TestUnansweredParkedDueIsResentAndCapped(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := context.Background()
	args := waitingPark()
	args["until"] = "2h"
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	forgetUntold(s)
	before := len(f.notices())
	s.superviseWatch(ctx, time.Now().Add(3*time.Hour))
	waitFor(t, "the first parked_due message", func() bool { return len(f.notices()) > before })
	waitFor(t, "the mark on the review", func() bool { return !todoNow(s, todo.ID).Supervision.parking().DueAt.IsZero() })
	if n := f.notices()[before]; strings.Contains(n, "次重发") {
		t.Fatalf("the first reminder reads as a resend:\n%s", n)
	}
	for n := 1; n <= maxParkedDueResends; n++ {
		forgetSignals(t, s)
		told := func() time.Time { r := todoNow(s, todo.ID).Supervision.parking(); return laterTime(r.DueAt, r.Until) }()
		s.superviseWatch(ctx, told.Add(parkedDueResendAfter-time.Minute))
		if got := pendingKinds(s, todo.ID); len(got) != 0 {
			t.Fatalf("resend %d before its time: %v", n, got)
		}
		forgetUntold(s)
		s.supervise.mu.Lock()
		s.supervise.last = time.Time{} // the earlier reminder's watch ran at a later clock than this one
		s.supervise.mu.Unlock()
		before = len(f.notices())
		s.superviseWatch(ctx, told.Add(parkedDueResendAfter+time.Minute))
		waitFor(t, fmt.Sprintf("resend %d", n), func() bool { return len(f.notices()) > before })
		msg := f.notices()[before]
		for _, want := range []string{"signal=parked_due", fmt.Sprintf("第 %d 次重发", n), "The design team has to pick the icon set first"} {
			if !strings.Contains(msg, want) {
				t.Errorf("resend %d lacks %q:\n%s", n, want, msg)
			}
		}
		waitFor(t, fmt.Sprintf("resend %d marked", n), func() bool {
			r := todoNow(s, todo.ID).Supervision.parking()
			return r != nil && r.DueResends == n
		})
	}
	forgetSignals(t, s)
	told := func() time.Time { r := todoNow(s, todo.ID).Supervision.parking(); return laterTime(r.DueAt, r.Until) }()
	for _, d := range []time.Duration{2 * parkedDueResendAfter, 24 * time.Hour, 20 * 24 * time.Hour} {
		s.superviseWatch(ctx, told.Add(d))
	}
	if got := pendingKinds(s, todo.ID); slices.Contains(got, sigParkedDue) {
		t.Fatalf("resent past the cap: %v", got)
	}
	forgetSignals(t, s) // an independent contact-age signal from the long clock advance is irrelevant to this timer
	args = waitingPark()
	args["reason"], args["until"] = "The design team moved its review to next week", "1h"
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	if r := todoNow(s, todo.ID).Supervision.parking(); r.DueResends != 0 || !r.DueAt.IsZero() {
		t.Fatalf("the new park inherited the old reminders: %+v", r)
	}
	s.superviseWatch(ctx, time.Now().Add(30*time.Minute))
	if got := pendingKinds(s, todo.ID); len(got) != 0 {
		t.Fatalf("signals before the new park's time: %v", got)
	}
}

func TestExternalReplyReparksOnlyRemind(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	for n := 1; n <= 6; n++ {
		agentTurn(s, f, proto.StatusIdle, "", 0)
		if _, err := reviewErr(s, todo.ID, waitingPark()); err != nil {
			t.Fatalf("park %d: %v", n, err)
		}
		if p := todoNow(s, todo.ID).Supervision.Parked; p == nil || p.Count != n {
			t.Fatalf("park %d: %+v", n, p)
		}
	}
	agentTurn(s, f, proto.StatusWorking, "", 0)
	if _, err := reviewErr(s, todo.ID, waitingPark()); err == nil || !strings.Contains(err.Error(), "still executing") {
		t.Fatalf("working Agent park err = %v", err)
	}
	agentTurn(s, f, proto.StatusIdle, "", 0)
	if _, err := reviewErr(s, todo.ID, waitingPark()); err != nil {
		t.Fatal(err)
	}
	if p := todoNow(s, todo.ID).Supervision.Parked; p == nil || p.Count != 7 {
		t.Fatalf("Agent turn reset event reading: %+v", p)
	}
}

func TestParkedTaskLeavesParkedWhenItsAgentWorksAgain(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := context.Background()
	args := waitingPark()
	args["until"] = "2h"
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.last = time.Now()
	s.supervise.mu.Unlock()
	s.superviseWatch(ctx, time.Now().Add(3*time.Hour))
	if got := pendingKinds(s, todo.ID); !slices.Equal(got, []string{sigParkedDue}) {
		t.Fatalf("signals at its time: %v", got)
	}
	if !s.parkedSession("box", "s1") {
		t.Fatal("the manager's own follow-ups are not held while it is parked")
	}
	agentTurn(s, f, proto.StatusWorking, "", 0)
	cur := todoNow(s, todo.ID)
	if v := cur.Supervision; v.State != "" || v.Parked != nil || v.state(cur) != "" {
		t.Fatalf("still parked: %+v", v)
	}
	if sup, _ := listedTodos(t, s)[todo.ID]["supervision"].(map[string]any); sup["state"] != "" || sup["parked"] != nil {
		t.Fatalf("supervision = %v", sup)
	}
	if got := pendingKinds(s, todo.ID); slices.Contains(got, sigParkedDue) {
		t.Fatalf("its parked_due still waits: %v", got)
	}
	if s.parkedSession("box", "s1") {
		t.Fatal("follow-ups still held")
	}
	f.judge = `{"verdict":"not_done","reason":"half way"}`
	agentTurn(s, f, proto.StatusDone, "Half of it is in.", 0)
	waitFor(t, "the stop's signal", func() bool { return signalled(s, f, todo.ID, sigIdle, "Agent 停下了，但没做完") })
	if sigs := watchSignals(todoNow(s, todo.ID), nil, time.Now().Add(30*24*time.Hour)); len(sigs) != 0 {
		t.Fatalf("its old time still brings it up: %+v", sigs)
	}
	if _, err := reviewErr(s, todo.ID, waitingPark()); err != nil {
		t.Fatal(err)
	}
	waitsForReview(t, s, f, todo.ID, "Fixed the landscape login crash and verified the regression test.")
}

func TestDigestListsATaskParkedForTheOwnersPriorityCall(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	ctx := context.Background()
	now := time.Now().Add(time.Minute)
	digest := func() []prompts.BriefTask {
		open, _ := s.briefDigest(ctx, now, now.Add(-time.Hour), time.UTC)
		return open
	}
	if open := digest(); len(open) != 0 {
		t.Fatalf("digest before = %+v", open)
	}
	if _, err := reviewErr(s, todo.ID, waitingPark()); err != nil {
		t.Fatal(err)
	}
	if open := digest(); len(open) != 0 {
		t.Fatalf("a task parked for someone else is in the owner's digest: %+v", open)
	}
	seedLegacyPark(t, s, todo.ID, "Whether this goes ahead of the billing work", parkOwnerPriority, "7d")
	open := digest()
	if len(open) != 1 || open[0].Parked != "Whether this goes ahead of the billing work" || open[0].Decide || open[0].Need != "" {
		t.Fatalf("digest = %+v", open)
	}
	facts := prompts.RenderBriefFacts(prompts.BriefFacts{Card: true, Hours: 12, Briefs: open})
	if !strings.Contains(facts, "；搁置中，等你定优先级：Whether this goes ahead of the billing work") || strings.Contains(facts, "等用户拍板") {
		t.Fatalf("the facts do not say it:\n%s", facts)
	}
	if ask := listedAsk(t, s, todo.ID); ask != nil {
		t.Fatalf("it asks the owner: %v", ask)
	}
	cur := todoNow(s, todo.ID)
	if tr := triageTodo(listedTodo{Todo: cur}, noSessions, time.Now(), time.Time{}, time.UTC, false); tr.Section == triageWaiting {
		t.Fatalf("filed as waiting on the owner: %+v", tr)
	}
}

// Queue admission records DueAt before delivery. The queued reminder must remain valid.
func TestParkedDueQueueReceiptKeepsReminderDeliverable(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := t.Context()
	args := waitingPark()
	args["until"] = "2h"
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.parking().Until = time.Now().Add(-3 * time.Hour); return true }); err != nil {
		t.Fatal(err)
	}
	current := todoNow(s, todo.ID)
	due, ok := parkedDueSignal(current, time.Now())
	if !ok {
		t.Fatal("missing due signal")
	}
	msg := relayMsg{Tool: superviseTool, Signals: encodeDigestSignals([]superviseSignal{due})}
	s.queueRelay("conv1", msg)
	msg = queuedRelays(s, "conv1")[0]
	s.parkedDueTold(ctx, []superviseSignal{due})
	if p := todoNow(s, todo.ID).Supervision.parking(); p == nil || p.DueAt.IsZero() || !p.DueDeliveredAt.IsZero() {
		t.Fatalf("expected queued but undelivered receipt: %+v", p)
	}
	nextKey := parkDueKey(todoNow(s, todo.ID).Supervision.parking())
	if nextKey != due.Key+"#resend=1" {
		t.Fatalf("admission did not advance the next key: queued=%s next=%s", due.Key, nextKey)
	}
	t.Logf("queued key=%s; next key after admission=%s", due.Key, nextKey)
	_, stale, retry := s.recheckQueuedDigest(ctx, "conv1", msg)
	if stale || retry {
		t.Fatalf("queue receipt discarded its own reminder: stale=%v retry=%v", stale, retry)
	}
	if entry, ok := s.digestEntry(ctx, due, ""); !ok || entry.Parked.Resent != 0 {
		t.Fatalf("initial reminder changed resend number: %+v, ok=%v", entry, ok)
	}
	before := len(f.noticesTo("conv1"))
	drainQueuedDigest(t, s, f)
	notices := f.noticesTo("conv1")
	if len(notices) != before+1 || !strings.Contains(notices[before], "signal=parked_due") {
		t.Fatalf("initial due reminder did not reach the supervisor: %q", notices[before:])
	}
	if p := todoNow(s, todo.ID).Supervision.parking(); p == nil || p.DueDeliveredAt.IsZero() || p.DueResends != 0 {
		t.Fatalf("delivery was not recorded: %+v", p)
	}
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.parking().DueAt = time.Now().Add(-2 * time.Hour); return true }); err != nil {
		t.Fatal(err)
	}
	resend, ok := parkedDueSignal(todoNow(s, todo.ID), time.Now())
	if !ok {
		t.Fatal("missing resend")
	}
	s.parkedDueTold(ctx, []superviseSignal{resend})
	if _, stale, retry := s.recheckQueuedDigest(ctx, "conv1", msg); !stale || retry {
		t.Fatalf("older admission remained valid: stale=%v retry=%v", stale, retry)
	}
	if entry, ok := s.digestEntry(ctx, resend, ""); !ok || entry.Parked.Resent != 1 {
		t.Fatalf("resend number changed after admission: %+v, ok=%v", entry, ok)
	}
	msg.Signals = encodeDigestSignals([]superviseSignal{resend})
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.State = ""; return true }); err != nil {
		t.Fatal(err)
	}
	if _, stale, retry := s.recheckQueuedDigest(ctx, "conv1", msg); !stale || retry {
		t.Fatalf("ended park still delivers: stale=%v retry=%v", stale, retry)
	}
}

// ownerAnswersCard answers a question from the task's bound Agent.
func ownerAnswersCard(s *Service, question, answer string) {
	s.InteractionResolved(context.Background(), InteractionResolved{
		Interaction: createdCard(s, proto.Interaction{ID: "ix_" + randomHex(4), MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion,
			Questions: []proto.Question{{Question: question}}}),
		Resolution: proto.Resolution{Answers: map[string]string{question: answer}}, Status: "resolved"})
}

func writeDecision(t *testing.T, s *Service, id, question, choice string) {
	t.Helper()
	rec := httptest.NewRecorder()
	body, _ := json.Marshal(map[string]string{"question": question, "choice": choice})
	s.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/todos/"+id+"/decisions", strings.NewReader(string(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST decisions: %d %s", rec.Code, rec.Body.String())
	}
}

// The owner answers the agent's question while the task is parked for their call: the parking ends, and the task's
// supervisor gets one message that says so and carries the decision. A restart tells it no second time.
func TestOwnersDecisionEndsAParkingThatWaitsForThem(t *testing.T) {
	s, f, todo := newSupervisedServiceOn(t, todoTestDB(t))
	ctx := context.Background()
	parkFor(t, s, todo.ID, "Whether this goes ahead of the billing work", "owner_priority", "3d")
	before := len(f.notices())

	ownerAnswersCard(s, "Do this now or after the billing work?", "Leave it until someone runs into it")

	cur := todoNow(s, todo.ID)
	if v := cur.Supervision; cur.DoneAt != nil || v.State != "" || v.Parked != nil || v.state(cur) == reviewParked {
		t.Fatalf("still parked after the owner's decision: todo = %+v, ledger = %+v", cur, v)
	}
	if sup, _ := listedTodos(t, s)[todo.ID]["supervision"].(map[string]any); sup["state"] != "" || sup["parked"] != nil {
		t.Fatalf("the apps still get it as parked: %v", sup)
	}
	if s.parkedSession("box", "s1") {
		t.Fatal("the manager's own follow-ups are still held")
	}
	waitFor(t, "the supervisor's message", func() bool { return len(f.notices()) > before })
	n := f.notices()[before]
	for _, want := range []string{"搁置期间用户在任务上记下了新的决定，搁置已经结束", "搁置时在等：Whether this goes ahead of the billing work",
		"这个任务已经定下的事", "Do this now or after the billing work?", "Leave it until someone runs into it", "signal=park_decided"} {
		if !strings.Contains(n, want) {
			t.Errorf("the message lacks %q:\n%s", want, n)
		}
	}
	for _, manual := range []string{"搁置期间记下决定的：", "agent_send", "task_review"} {
		if strings.Contains(n, manual) {
			t.Errorf("the event repeats handling policy %q:\n%s", manual, n)
		}
	}
	waitFor(t, "the mark on the review", func() bool {
		r := todoNow(s, todo.ID).Supervision.decidedPark()
		return r != nil && !r.DecidedTold.IsZero()
	})
	// Told: a manager that forgot what it told (a restart) does not tell it again, however often it looks.
	forgetSignals(t, s)
	for _, d := range []time.Duration{time.Minute, time.Hour, 24 * time.Hour} {
		s.superviseWatch(ctx, time.Now().Add(d))
	}
	if got := pendingKinds(s, todo.ID); slices.Contains(got, sigParkDecided) || slices.Contains(got, sigParkedDue) {
		t.Fatalf("told a second time, or still due: %v", got)
	}
	// The count of parks in a row starts again, as after an agent's turn: the owner's answer is news.
	parkFor(t, s, todo.ID, "The owner said to leave it: until the next report of it", "external_event", "7d")
	if p := todoNow(s, todo.ID).Supervision.Parked; p == nil || p.Count != 1 {
		t.Fatalf("parked again = %+v, want a first park", p)
	}
}

// The decision is recorded and the manager restarts before its supervision message goes out: the ledger still says a
// decision ended the park and nobody was told, so the signal is raised again. A park's time that was waiting is moot.
func TestDecisionThatEndedAParkingIsToldAfterARestart(t *testing.T) {
	s, _, todo := newSupervisedServiceOn(t, todoTestDB(t))
	// Both signals are immediate. Keep delivery stopped while the decision
	// replaces parked_due and while the watch recovers park_decided.
	stopSupervisionTimers(s)
	ctx := context.Background()
	parkFor(t, s, todo.ID, "Ada has to say which region goes first", "someone_else", "2h")
	s.superviseWatch(ctx, time.Now().Add(3*time.Hour))
	if got := pendingKinds(s, todo.ID); !slices.Equal(got, []string{sigParkedDue}) {
		t.Fatalf("signals at its time: %v", got)
	}

	writeDecision(t, s, todo.ID, "Which region goes first?", "Ada says the EU region")

	cur := todoNow(s, todo.ID)
	if v := cur.Supervision; v.State != "" || v.Parked != nil {
		t.Fatalf("still parked: %+v", v)
	}
	if got := pendingKinds(s, todo.ID); !slices.Equal(got, []string{sigParkDecided}) {
		t.Fatalf("signals after the decision: %v", got)
	}
	if r := cur.Supervision.decidedPark(); r == nil || !r.DecidedTold.IsZero() {
		t.Fatalf("marked told before a message carried it: %+v", r)
	}
	forgetUntold(s)
	s.superviseWatch(ctx, time.Now())
	if got := pendingKinds(s, todo.ID); !slices.Equal(got, []string{sigParkDecided}) {
		t.Fatalf("signals after the restart: %v", got)
	}
	if _, err := reviewErr(s, todo.ID, map[string]any{"verdict": "cancelled", "note": "Ada took it over"}); err != nil {
		t.Fatal(err)
	}
	s.superviseWatch(ctx, time.Now())
	if got := pendingKinds(s, todo.ID); len(got) != 0 {
		t.Fatalf("signals after the review: %v", got)
	}
}

// A task parked for something outside or for a date does not wait for a decision, and a row that is not the owner's own
// call (an agent's note, an outcome) is not what a task parked for the owner waits for: the parking stays.
func TestOtherDecisionsLeaveAParkingAlone(t *testing.T) {
	for _, on := range []string{parkExternalEvent, parkDate} {
		t.Run(on, func(t *testing.T) {
			s, _, todo := newSupervisedServiceOn(t, todoTestDB(t))
			parkFor(t, s, todo.ID, "The upstream release with the fix", on, "3d")
			holdDigest(s)
			ownerAnswersCard(s, "Wait for the upstream release?", "Yes, wait for it")
			writeDecision(t, s, todo.ID, "Scope", "Only the login page")
			cur := todoNow(s, todo.ID)
			if v := cur.Supervision; v.state(cur) != reviewParked || v.Parked == nil || v.decidedPark() != nil {
				t.Fatalf("a decision ended a parking that waits on %s: %+v", on, v)
			}
			if got := pendingKinds(s, todo.ID); len(got) != 0 {
				t.Fatalf("signals: %v", got)
			}
		})
	}
	t.Run("not the owner's call", func(t *testing.T) {
		database := todoTestDB(t)
		s, _, todo := newSupervisedServiceOn(t, database)
		parkFor(t, s, todo.ID, "Whether this goes ahead of the billing work", "owner_priority", "3d")
		holdDigest(s)
		for i, source := range []string{db.DecisionAgent, db.DecisionOutcome} {
			at := decisionNow().Add(time.Duration(i) * time.Microsecond)
			if ok, err := s.insertDecision(context.Background(), database, db.TodoDecisionRow{ID: "dec_" + source, TodoID: todo.ID,
				Question: "Order", Choice: "After the billing work", Source: source, CreatedAt: at}); err != nil || !ok {
				t.Fatalf("%s: %v, %v", source, ok, err)
			}
		}
		cur := todoNow(s, todo.ID)
		if v := cur.Supervision; v.state(cur) != reviewParked || v.decidedPark() != nil {
			t.Fatalf("a row that is not the owner's ended the parking: %+v", v)
		}
		if got := pendingKinds(s, todo.ID); len(got) != 0 {
			t.Fatalf("signals: %v", got)
		}
	})
}

// A parked task's time comes: the message that hands it back carries the decisions recorded on the task, so its
// supervisor sees an answer that came meanwhile before parking it again.
func TestParkedDueCarriesTheRecordedDecisions(t *testing.T) {
	s, f, todo := newSupervisedServiceOn(t, todoTestDB(t))
	parkFor(t, s, todo.ID, "The upstream release with the fix", "external_event", "2h")
	writeDecision(t, s, todo.ID, "What if upstream slips?", "Ship our own patch after Friday")
	if cur := todoNow(s, todo.ID); cur.Supervision.state(cur) != reviewParked {
		t.Fatalf("no longer parked: %+v", cur.Supervision)
	}
	before := len(f.notices())
	s.superviseWatch(context.Background(), time.Now().Add(3*time.Hour))
	waitFor(t, "the parked_due message", func() bool { return len(f.notices()) > before })
	n := f.notices()[before]
	for _, want := range []string{"搁置到期了", "The upstream release with the fix", "这个任务已经定下的事", "What if upstream slips?",
		"Ship our own patch after Friday"} {
		if !strings.Contains(n, want) {
			t.Errorf("the message lacks %q:\n%s", want, n)
		}
	}
}

// The watch ends the park and notifies its supervisor once the stored decision can update the ledger.
func TestDecisionStoredWhileTheLedgerFailsStillEndsTheParking(t *testing.T) {
	database := &ledgerDown{DB: todoTestDB(t)}
	s, f, todo := newSupervisedServiceOn(t, overrideDB(database.DB, database))
	ctx := context.Background()
	parkFor(t, s, todo.ID, "Whether this goes ahead of the billing work", "owner_priority", "3d")
	holdDigest(s)

	database.down.Store(true)
	writeDecision(t, s, todo.ID, "Do this now or after the billing work?", "After the billing work") // a 200, or it fails
	stored, err := database.DB.ListTodoDecisions(ctx, todo.ID, false)
	if err != nil || len(stored) != 1 {
		t.Fatalf("decisions stored = %+v, %v", stored, err)
	}
	if cur := todoNow(s, todo.ID); cur.Supervision.state(cur) != reviewParked {
		t.Fatalf("the parking ended with no ledger write: %+v", cur.Supervision)
	}
	s.superviseWatch(ctx, time.Now()) // the ledger is still down: tried, and left for the next look
	if cur := todoNow(s, todo.ID); cur.Supervision.state(cur) != reviewParked {
		t.Fatalf("the parking ended with no ledger write: %+v", cur.Supervision)
	}

	database.down.Store(false)
	s.superviseWatch(ctx, time.Now())
	cur := todoNow(s, todo.ID)
	if v := cur.Supervision; v.state(cur) == reviewParked || v.Parked != nil {
		t.Fatalf("still parked after the ledger came back: %+v", v)
	}
	if r := cur.Supervision.decidedPark(); r == nil || r.Decided != stored[0].ID {
		t.Fatalf("the park the decision ended = %+v, want decision %s", r, stored[0].ID)
	}
	if got := pendingKinds(s, todo.ID); !slices.Equal(got, []string{sigParkDecided}) {
		t.Fatalf("signals: %v", got)
	}
	before := len(f.notices())
	releaseDigest(s)
	waitFor(t, "the supervisor's message", func() bool { return len(f.notices()) > before })
	if n := f.notices()[before]; !strings.Contains(n, "搁置期间用户在任务上记下了新的决定") || !strings.Contains(n, "After the billing work") {
		t.Fatalf("the message lacks the decision:\n%s", n)
	}
}

// The decision ends the parking, and its supervisor parks the task again before the message that tells it went out:
// the decision still reaches it, saying the task was parked again, and the new park is not ended by the old decision.
func TestDecisionReachesTheSupervisorThatParkedAgainBeforeItWasTold(t *testing.T) {
	s, f, todo := newSupervisedServiceOn(t, todoTestDB(t))
	stopSupervisionTimers(s)
	ctx := context.Background()
	parkFor(t, s, todo.ID, "Whether this goes ahead of the billing work", "owner_priority", "3d")
	writeDecision(t, s, todo.ID, "Do this now or after the billing work?", "After the billing work")
	if got := pendingKinds(s, todo.ID); !slices.Equal(got, []string{sigParkDecided}) {
		t.Fatalf("signals after the decision: %v", got)
	}

	parkFor(t, s, todo.ID, "The billing work lands first", "someone_else", "5d")
	if got := pendingKinds(s, todo.ID); !slices.Equal(got, []string{sigParkDecided}) {
		t.Fatalf("signals after parking again: %v", got)
	}
	forgetUntold(s) // a restart in between: the ledger still knows nobody was told
	s.superviseWatch(ctx, time.Now())
	if got := pendingKinds(s, todo.ID); !slices.Equal(got, []string{sigParkDecided}) {
		t.Fatalf("signals after a restart: %v", got)
	}
	if cur := todoNow(s, todo.ID); cur.Supervision.state(cur) != reviewParked {
		t.Fatalf("the decision from before ended the new parking: %+v", cur.Supervision)
	}

	before := len(f.notices())
	s.sendDigest(ctx)
	notices := f.notices()[before:]
	if len(notices) != 1 {
		t.Fatalf("notices after digest = %v, want one", notices)
	}
	n := notices[0]
	for _, want := range []string{"搁置期间用户在任务上记下了新的决定", "这条消息到之前你又搁置了它", "The billing work lands first",
		"Do this now or after the billing work?", "After the billing work"} {
		if !strings.Contains(n, want) {
			t.Errorf("the message lacks %q:\n%s", want, n)
		}
	}
	if r := todoNow(s, todo.ID).Supervision.decidedPark(); r == nil || r.DecidedTold.IsZero() {
		t.Fatalf("decision delivery left no receipt: %+v", r)
	}
	forgetSignals(t, s)
	s.superviseWatch(ctx, time.Now())
	if got := pendingKinds(s, todo.ID); len(got) != 0 {
		t.Fatalf("told a second time: %v", got)
	}
	if cur := todoNow(s, todo.ID); cur.Supervision.state(cur) != reviewParked {
		t.Fatalf("no longer parked: %+v", cur.Supervision)
	}
}

func TestParkRestoreAfterSideTurn(t *testing.T) {
	supervisedBubble(t, exerciseParkRestoreTimeline)
}

func exerciseParkRestoreTimeline(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	time.Sleep(time.Until(time.Date(2000, 1, 1, 12, 16, 0, 0, time.UTC))) // sleep-ok: advances the test clock to 20:16 CST
	args := waitingPark()
	args["until"] = "2h24m"
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	original := todoNow(s, todo.ID).Supervision.parking()
	time.Sleep(54 * time.Minute) // sleep-ok: 21:10 CST on the test clock
	agentTurn(s, f, proto.StatusWorking, "", 0)
	f.setItems(proto.Item{Kind: proto.KindText, Role: "user", From: "peer-agent", Text: "Check the other conversation"},
		proto.Item{Kind: proto.KindText, Role: "assistant", Text: "The other conversation's batch is done."})
	time.Sleep(2 * time.Minute) // sleep-ok: 21:12 CST on the test clock
	agentTurn(s, f, proto.StatusDone, "", 0)
	waitFor(t, "restored park", func() bool {
		r := todoNow(s, todo.ID).Supervision.parking()
		return r != nil && !r.ParkRestoredAt.IsZero()
	})
	cur := todoNow(s, todo.ID)
	r := cur.Supervision.parking()
	if !r.Until.Equal(original.Until) || r.Reason != original.Reason {
		t.Fatalf("restore changed the original wait: %+v", r)
	}
	if due, ok := parkedDueSignal(cur, original.Until); !ok || due.Kind != sigParkedDue || due.Key != parkDueKey(original) {
		t.Fatalf("original 22:40 reminder missing: %+v", due)
	}
}

func TestMatterReviewActiveDropsUnwokenParksPastUntil(t *testing.T) {
	now := time.Now().UTC()
	at, until := now.Add(-72*time.Hour), now.Add(-48*time.Hour)
	for _, tc := range []struct {
		name       string
		r          TaskReview
		wantActive bool
	}{
		{"handoff_park", TaskReview{Verdict: reviewParked, WaitingOn: parkSomeoneElse, Reason: "waiting on receiver", At: at, Until: until, Handoff: &taskHandoff{ID: "h1"}}, false},
		{"todo_handoff_park", TaskReview{Verdict: reviewParked, WaitingOn: parkTodoHandoff, Reason: "waiting on receiver", At: at, Until: until, Handoff: &taskHandoff{ID: "h2"}}, false},
		{"todo_wait_park", TaskReview{Verdict: reviewParked, WaitingOn: parkExternalEvent, Reason: "release", At: at, Until: until, By: todoWaitReviewBy}, false},
		{"due_resends_exhausted_undelivered", TaskReview{Verdict: reviewParked, WaitingOn: parkExternalEvent, Reason: "release", At: at, Until: until, DueAt: until, DueResends: maxParkedDueResends}, false},
		{"plain_due_not_yet_sent", TaskReview{Verdict: reviewParked, WaitingOn: parkExternalEvent, Reason: "release", At: at, Until: until}, true},
	} {
		for _, later := range []time.Duration{0, 30 * 24 * time.Hour} {
			todo := Todo{ID: "t1", Supervision: &Supervision{Supervisor: "lead", State: reviewParked, Reviews: []TaskReview{tc.r}}}
			if got := (&Service{}).matterReviewActive(todo, now.Add(later)); got != tc.wantActive {
				t.Errorf("%s +%v: matterReviewActive=%v, want %v", tc.name, later, got, tc.wantActive)
			}
		}
	}
}

func TestParkDiscardsUnattendedInFlight(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	holdDigest(s)
	f.setSessions("box", reviewWorker(proto.StatusIdle))
	at := time.Now().UTC()
	g := superviseSignal{Todo: todo.ID, Kind: truth.Unattended, At: at, Key: at.Format(time.RFC3339Nano), To: "conv1"}
	s.signal(g)
	pending := func() bool {
		s.supervise.mu.Lock()
		defer s.supervise.mu.Unlock()
		_, ok := s.supervise.pending[g.id()]
		return ok
	}
	if !pending() {
		t.Fatal("missing initial wake")
	}
	if _, err := reviewErr(s, todo.ID, waitingPark()); err != nil {
		t.Fatal(err)
	}
	if pending() || !s.parkedMatter(todo.ID, at.Add(11*time.Second)) {
		t.Fatal("unattended wake survived park")
	}
	if _, deliver, retry := s.digestEntryForCurrentSignal(t.Context(), g, ""); deliver || retry {
		t.Fatal("in-flight wake was not discarded")
	}
}

func TestParkAfterSettledReport(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	at := time.Now().UTC()
	row := reviewWorker(proto.StatusDone)
	row.State, row.BackgroundWorking = proto.StateWorking, true
	row.Background = []proto.BackgroundTask{{ID: "shell", Kind: "shell", MovedFromForeground: true, StartedAt: at.Add(-time.Minute)}}
	holdDigest(s)
	f.setSessions("box", row)
	if _, err := s.reportNow(t.Context(), todo, row.MachineID, row.SessionID, upReportDone, "Work delivered.", nil, 0, 0, at, true); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, todo.ID, waitingPark()); err != nil {
		t.Fatalf("settled turn blocked: %v", err)
	}
}
