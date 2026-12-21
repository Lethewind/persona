//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
	"testing"
	"time"
)

func TestParkWatchReviewPersistsBeforeSuccess(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	st := &parkWatchTestStore{memStore: &memStore{}}
	s.setStore(func() Store { return st })
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MainMachineID = "box" })
	a := parkEvidenceArgs("external_event")
	a["todo_id"] = task.ID
	e := a["evidence"].(map[string]any)
	e["kind"] = "watch"
	delete(e, "url")
	e["watch"] = map[string]any{"machine": "box", "command": "gh run list", "trigger": "changed", "interval_s": 60, "timeout_s": 10}
	raw, _ := json.Marshal(a)
	reply, err := s.toolTaskReview(t.Context(), "conv1", raw)
	if err != nil {
		t.Fatal(err)
	}
	got := todoNow(s, task.ID)
	if p := got.Supervision.parking(); p == nil || p.Evidence == nil || p.Evidence.Watch == nil {
		t.Fatalf("success without watch: %s; supervision=%+v", reply, got.Supervision)
	}
}

func TestParkWatchSurvivesAgentReply(t *testing.T) {
	for _, event := range []string{"working", "native loop reply", "judged done", "stale judged done"} {
		t.Run(event, func(t *testing.T) {
			s, _, task := newSupervisedService(t)
			holdDigest(s)
			before := task
			now := time.Now().UTC()
			_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
				v.State = reviewParked
				v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: &parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed"}}})
				return true
			})
			if err != nil {
				t.Fatal(err)
			}
			task = todoNow(s, task.ID)
			switch event {
			case "working":
				s.supervisedWorking(t.Context(), task)
			case "native loop reply":
				s.finishNativeLoopPark(t.Context(), task, now.Add(time.Second))
			case "judged done":
				s.superviseJudged(t.Context(), task, now.Add(time.Second), taskDoneCheck{Verdict: verdictDone, Reason: "Reported status"}, nil)
			case "stale judged done":
				s.superviseJudged(t.Context(), before, now.Add(-time.Second), taskDoneCheck{Verdict: verdictDone, Reason: "Reported status"}, nil)
			}
			got := todoNow(s, task.ID)
			if p := got.Supervision.parking(); p == nil || !p.At.Equal(now) {
				t.Fatalf("%s ended watch: %+v", event, got.Supervision)
			}
			if got.DoneAt != nil {
				t.Fatal("reply completed task")
			}
		})
	}
}

func TestParkWatchAutoApproveAdmitsRestoredExecutionWithoutGrant(t *testing.T) {
	st := &parkWatchTestStore{memStore: &memStore{}, granted: map[string]bool{}}
	d := &parkWatchReplyDevices{fleetDevs: newFleetDevs(), hash: strings.Repeat("a", 64)}
	s, _ := newQuietServiceWithOpts(t, st, heldSuperviseTimings(), Options{Devices: d.devs()})
	on, now := true, time.Now().UTC()
	setSettings(t, s, func(v *Settings) { v.ParkWatchAutoApprove = &on })
	task := Todo{ID: "todo_watch_auto_approve_restored", Title: "Watch restored command", Origin: "conv1", CreatedAt: now, UpdatedAt: now,
		Agents:      []TodoAgent{{MachineID: "box", SessionID: "s1", Cwd: "/code/app"}},
		Supervision: &Supervision{Supervisor: "conv1", DoneWhen: []string{"Build completes"}, ExpectMinutes: 30}}
	putTodo(s, task)
	spec := &parkWatch{Machine: "box", Command: "custom-cli jobs get 42", Trigger: "changed", Interval: 60, Timeout: 10}
	_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: spec}})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	condition, _ := json.Marshal(spec)
	row := db.ParkWatchRow{TodoID: task.ID, ParkAt: now, Condition: condition, Observation: json.RawMessage(`{}`), Until: now.Add(time.Hour)}
	s.checkParkWatch(t.Context(), st, row, now)
	if d.calls != 1 || len(st.granted) != 0 {
		t.Fatalf("node calls = %d, grants %v: want the restored high-risk watch to execute without an exact-command approval", d.calls, st.granted)
	}
}

type parkWatchReplyDevices struct {
	fleetDevs *fleetDevs
	hash      string
	calls     int
}

func (d *parkWatchReplyDevices) devs() *devsOver {
	o := overDevs(d.fleetDevs)
	o.nodeAnnounced = func(_, capability string) bool { return capability == nodeproto.ParkWatch }
	o.callNode = d.CallNode
	return o
}
func (d *parkWatchReplyDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if method != proto.MethodWatchCheck {
		return d.fleetDevs.CallNode(ctx, id, method, params)
	}
	d.calls++
	return json.Marshal(proto.RoutineCheckResult{OutputHash: d.hash})
}

func TestParkWatchChangedStillWakesAfterAgentReply(t *testing.T) {
	st := &parkWatchTestStore{memStore: &memStore{}}
	d := &parkWatchReplyDevices{fleetDevs: newFleetDevs(), hash: strings.Repeat("a", 64)}
	s, _ := newQuietServiceWithOpts(t, st, heldSuperviseTimings(), Options{Devices: d.devs()})
	now := time.Now().UTC()
	task := Todo{
		ID:        "todo_watch_reply",
		Title:     "Watch build status",
		Origin:    "conv1",
		CreatedAt: now,
		UpdatedAt: now,
		Agents:    []TodoAgent{{MachineID: "box", SessionID: "s1", Cwd: "/code/app"}},
		Supervision: &Supervision{
			Supervisor:    "conv1",
			DoneWhen:      []string{"Build completes"},
			ExpectMinutes: 30,
		},
	}
	putTodo(s, task)
	spec := &parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed", Interval: 60, Timeout: 10}
	_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: spec}})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	condition, _ := json.Marshal(spec)
	row := db.ParkWatchRow{TodoID: task.ID, ParkAt: now, Condition: condition, Observation: json.RawMessage(`{}`), Until: now.Add(time.Hour)}
	s.checkParkWatch(t.Context(), st, row, now)
	if d.calls != 1 || todoNow(s, task.ID).Supervision.parking() == nil {
		t.Fatal("first observation failed to preserve parked baseline")
	}
	s.supervisedWorking(t.Context(), todoNow(s, task.ID))
	s.superviseJudged(t.Context(), todoNow(s, task.ID), now, taskDoneCheck{Verdict: verdictDone, Reason: "Status reply"}, nil)
	row = st.row
	d.hash = strings.Repeat("b", 64)
	s.checkParkWatch(t.Context(), st, row, now.Add(time.Minute))
	got := todoNow(s, task.ID)
	if d.calls != 2 || got.Supervision.State != reviewPending || got.DoneAt != nil || st.row.WakeKey == "" {
		t.Fatalf("changed result lost after reply: calls=%d state=%s row=%+v", d.calls, got.Supervision.State, st.row)
	}
}

func TestParkWatchPreflightRejectsParseErrorWithOutput(t *testing.T) {
	s, f, task := newSupervisedService(t)
	st := &parkWatchTestStore{memStore: &memStore{}}
	s.setStore(func() Store { return st })
	w := &parkWatch{Machine: "box", Command: "gh run list", Trigger: "match", Match: "ready", Interval: 60, Timeout: 10}
	ask := parkWatchAsk{Todo: task, Session: "conv1", Target: "queue", Wake: "ready"}
	f.answerNode(proto.MethodWatchCheck, func(string, json.RawMessage) (any, error) {
		return proto.RoutineCheckResult{ExitCode: 1, OutputHash: strings.Repeat("a", 64), Summary: "CLI_PARSE_ERROR: unknown option --jq"}, nil
	})
	if err := s.approveParkWatch(t.Context(), ask, w); err == nil ||
		!strings.Contains(err.Error(), "CLI_PARSE_ERROR") || !strings.Contains(err.Error(), "unknown option --jq") {
		t.Fatalf("parse preflight err = %v", err)
	}
	f.answerNode(proto.MethodWatchCheck, func(string, json.RawMessage) (any, error) {
		return proto.RoutineCheckResult{ExitCode: 0, OutputHash: strings.Repeat("b", 64)}, nil
	})
	if err := s.approveParkWatch(t.Context(), ask, w); err != nil {
		t.Fatalf("valid preflight failed: %v", err)
	}
}

func TestParkWatchApprovalRecheck(t *testing.T) {
	const source = "https://github.com/example/project/issues/42"
	for _, tool := range []string{"task_review", "wait_until"} {
		for _, tc := range []struct {
			name, command, recheckURL, wantError string
			omitOption, omitTarget, omitUntil    bool
			past, approved                       bool
			cards                                int
		}{
			{name: "approval required", recheckURL: source},
			{name: "forbidden", command: "rm example", recheckURL: source, wantError: "watch command refused"},
			{name: "missing source", wantError: "recheck_url_if_approval_required"},
			{name: "invalid source", recheckURL: "https://example.com/", wantError: "recheck_url_if_approval_required"},
			{name: "missing target", recheckURL: source, omitTarget: true, wantError: "target"},
			{name: "missing until", recheckURL: source, omitUntil: true, wantError: "until"},
			{name: "past until", recheckURL: source, past: true, wantError: "until"},
			{name: "default requests approval", omitOption: true, wantError: "pending approval", cards: 1},
			{name: "already approved keeps the watch", recheckURL: source, approved: true},
		} {
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				const target = "Job 42"
				const reason = "Job 42 reports a terminal result"
				command := cmp.Or(tc.command, "example-cli jobs describe 42")
				st := &parkWatchTestStore{memStore: &memStore{}, granted: map[string]bool{}}
				if tc.approved {
					st.granted = map[string]bool{"box\n" + command: true}
				}
				s, _, task := newSupervisedService(t)
				holdDigest(s)
				s.setStore(func() Store { return st })
				setSettings(t, s, func(v *Settings) { v.Main, v.MainMachineID = "conv1", "server" })
				enableWaitUntilForTest(t, s)
				when := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
				if tc.past {
					when = when.Add(-2 * time.Hour)
				}
				watch := map[string]any{"machine": "box", "command": command, "trigger": "changed"}
				args := map[string]any{"reason": reason}
				evidence := args
				machine, session, assistant := "box", "s1", false
				if tool == "task_review" {
					machine, session, assistant = "server", "conv1", true
					evidence = map[string]any{"kind": "watch", "wake": reason, "next_actor": "external"}
					args["todo_id"], args["verdict"], args["waiting_on"], args["evidence"] = task.ID, "parked", "external_event", evidence
				}
				evidence["watch"] = watch
				if !tc.omitTarget {
					evidence["target"] = target
				}
				if !tc.omitUntil {
					args["until"] = when.Format(time.RFC3339)
				}
				if !tc.omitOption {
					args["recheck_url_if_approval_required"] = tc.recheckURL
				}
				raw, err := json.Marshal(args)
				if err != nil {
					t.Fatal(err)
				}
				res := s.mcpCall(t.Context(), machine, session, tool, raw, assistant)
				out := resultText(res)
				p := todoNow(s, task.ID).Supervision.parking()
				s.askLaters.Lock()
				cards := len(s.askLaters.List())
				s.askLaters.Unlock()
				if cards != tc.cards {
					t.Errorf("approval cards = %d, want %d", cards, tc.cards)
				}
				if (len(st.granted) > 0) != tc.approved {
					t.Errorf("command grants = %v", st.granted)
				}
				if tc.wantError != "" {
					if !res.IsError || !strings.Contains(out, tc.wantError) || p != nil {
						t.Fatalf("result = %q, park = %+v, want error containing %q", out, p, tc.wantError)
					}
					return
				}
				if res.IsError || p == nil || p.Evidence == nil || !p.Until.Equal(when) {
					t.Fatalf("result = %q, park = %+v, want park at %s", out, p, when)
				}
				if tc.approved {
					if p.Evidence.Kind != "watch" || p.Evidence.Watch == nil || strings.Contains(out, "watch_fallback") {
						t.Fatalf("approved watch replaced: %+v, %q", p.Evidence, out)
					}
					return
				}
				if p.Evidence.Kind != "external_event" || p.Evidence.Watch != nil || p.Evidence.Target != target || p.Evidence.URL != source || p.Evidence.Wake != reason {
					t.Fatalf("scheduled recheck evidence = %+v", p.Evidence)
				}
				s.sweepParkWatches(t.Context(), when.Add(-time.Minute))
				if st.row.TodoID != "" || parkIssueURL(p) != "" {
					t.Fatalf("a scheduled recheck created an observer: %+v", st.row)
				}
				var receipt struct {
					Until         time.Time `json:"until"`
					WatchFallback string    `json:"watch_fallback"`
				}
				if err := json.Unmarshal([]byte(out), &receipt); err != nil || receipt.WatchFallback != "approval_required" || !receipt.Until.Equal(when) {
					t.Fatalf("missing scheduled recheck receipt: %q (%v)", out, err)
				}
				if tool == "wait_until" {
					retry := s.mcpCall(t.Context(), machine, session, tool, raw, assistant)
					if retry.IsError || !strings.Contains(resultText(retry), `"watch_fallback":"approval_required"`) || !strings.Contains(resultText(retry), `"state":"already_waiting"`) {
						t.Fatalf("retry lost the scheduled recheck receipt: %q", resultText(retry))
					}
				}
			})
		}
	}
}

func TestParkWatchUnapprovedAdmissionDoesNotClaimSuccess(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	st := &parkWatchTestStore{memStore: &memStore{}}
	s.setStore(func() Store { return st })
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MainMachineID = "box" })
	a := parkEvidenceArgs("external_event")
	a["todo_id"] = task.ID
	e := a["evidence"].(map[string]any)
	e["kind"] = "watch"
	delete(e, "url")
	e["watch"] = map[string]any{"machine": "box", "command": "custom-cli get jobs", "trigger": "changed", "interval_s": 60, "timeout_s": 10}
	raw, _ := json.Marshal(a)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	reply, err := s.toolTaskReview(ctx, "conv1", raw)
	if err == nil || !strings.Contains(err.Error(), "pending approval") || !strings.Contains(err.Error(), "not parked") || strings.Contains(reply, "is parked") {
		t.Fatalf("unapproved admission claimed success: %q %v", reply, err)
	}
	if todoNow(s, task.ID).Supervision.parking() != nil {
		t.Fatal("unapproved watch persisted")
	}
}

func TestParkWatchAutoApproveSettingToolAndView(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t, newFakeHub().withMachine())
	tool := settingsToolAs(ctx, s, "conv1")
	if got, isErr := tool(`{"action":"get","key":"assistant.park_watch_auto_approve"}`); isErr || got != "false" {
		t.Fatalf("default readback: %q error=%v", got, isErr)
	}
	testGo(t, func() {
		q, ok := awaitCard(s)
		if !ok {
			return
		}
		allowed := true
		answer, _ := json.Marshal(proto.Resolution{Allow: &allowed})
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); err != nil {
			t.Errorf("approve setting: %v", err)
		}
	})
	out, isErr := tool(`{"action":"set","key":"assistant.park_watch_auto_approve","value":true}`)
	if got, _ := tool(`{"action":"get","key":"assistant.park_watch_auto_approve"}`); isErr || !strings.Contains(out, "true") || got != "true" {
		t.Fatalf("approved setting: %q error=%v; persisted readback = %q, want true", out, isErr, got)
	}
	rec := placeDo(s, "", "GET", "/api/v1/assistant", "")
	var view map[string]any
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &view) != nil || view["park_watch_auto_approve"] != true {
		t.Fatalf("API view: %d %s", rec.Code, rec.Body.String())
	}
}

func TestParkWatchAutoApproveSetting(t *testing.T) {
	for _, tc := range []struct {
		name, command, wantError string
		on                       bool
		wantCards                int
	}{
		{name: "off keeps a high risk command at the approval card", command: "custom-cli get jobs", wantError: "pending approval", wantCards: 1},
		{name: "on admits a high risk command without a card", on: true, command: "custom-cli get jobs", wantCards: 0},
		{name: "on still refuses a forbidden credential read", on: true, command: "cat .persona/hub.json", wantError: "forbidden", wantCards: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, task := newSupervisedService(t)
			f.setSessions("execution-box")
			holdDigest(s)
			st := &parkWatchTestStore{memStore: &memStore{}, granted: map[string]bool{}}
			s.setStore(func() Store { return st })
			setSettings(t, s, func(v *Settings) { v.Main, v.MainMachineID, v.ParkWatchAutoApprove = "conv1", "supervisor-box", &tc.on })
			w := &parkWatch{Machine: "execution-box", Command: tc.command, Trigger: "changed"}
			err := s.approveParkWatch(t.Context(), parkWatchAsk{Todo: task, Session: "conv1"}, w)
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantError)
			}
			if got := len(s.askLaters.List()); got != tc.wantCards || len(st.granted) != 0 {
				t.Fatalf("approval cards = %d, want %d; grants %v, want none (the setting writes no exact-command approval)", got, tc.wantCards, st.granted)
			}
		})
	}
}

func TestParkWatchPendingApprovalRoutesToReviewerAndRequiresRetry(t *testing.T) {
	s, f, task := newSupervisedService(t)
	f.setSessions("execution-box")
	holdDigest(s)
	st := &parkWatchTestStore{memStore: &memStore{}, granted: map[string]bool{}}
	s.setStore(func() Store { return st })
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MainMachineID = "supervisor-box" })
	w := &parkWatch{Machine: "execution-box", Command: "kubectl get jobs", Trigger: "changed"}
	for i := 0; i < 2; i++ {
		err := s.approveParkWatch(t.Context(), parkWatchAsk{Todo: task, Session: "conv1"}, w)
		if err == nil || !strings.Contains(err.Error(), "pending approval") || !strings.Contains(err.Error(), "not parked") {
			t.Fatalf("pending receipt: %v", err)
		}
	}
	if len(s.askLaters.List()) != 1 {
		t.Fatalf("duplicate approval cards: %d", len(s.askLaters.List()))
	}
	ix := s.askLaters.List()[0].Interaction
	in, reviewed := parkWatchReviewInput(ix)
	if ix.SessionID != "conv1" || ix.MachineID != "supervisor-box" || !ix.Resumable || questionOwnerSource(ix) != "" ||
		!reviewed || in.Reviewer == "conv1" || in.Requester != "conv1" || in.Scope != parkWatchScopeReviewer {
		t.Fatalf("approval not raised for an independent reviewer on the asker's computer: %+v", ix)
	}
	if err := s.recordParkWatchPermission(t.Context(), ix, proto.Resolution{}); err != nil {
		t.Fatal(err)
	}
	if len(st.granted) != 0 {
		t.Fatal("unanswered card granted approval")
	}
	allow := false
	for _, r := range []proto.Resolution{{Allow: &allow}, {Allow: &allow, AnsweredBy: proto.AnsweredByAssistant}} {
		if err := s.recordParkWatchPermission(t.Context(), ix, r); err != nil {
			t.Fatal(err)
		}
	}
	if len(st.granted) != 0 {
		t.Fatal("denied card granted approval")
	}
	allow = true
	for _, r := range []proto.Resolution{{Allow: &allow, Late: true}, {Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Late: true}} {
		if err := s.recordParkWatchPermission(t.Context(), ix, r); err != nil {
			t.Fatal(err)
		}
	}
	if len(st.granted) != 0 {
		t.Fatal("expired card granted approval")
	}
	// The reviewer's allow covers only a read-only query on a card whose reviewer is not its asker.
	for _, mutate := range []func(*parkWatchPermission){
		func(p *parkWatchPermission) { p.Scope = parkWatchScopeOwner },
		func(p *parkWatchPermission) { p.Reviewer = p.Requester },
		func(p *parkWatchPermission) { p.Requester = "someone-else" },
	} {
		other, bound := ix, in
		mutate(&bound)
		other.ToolInput, _ = json.Marshal(bound)
		if err := s.recordParkWatchPermission(t.Context(), other, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant}); err != nil {
			t.Fatal(err)
		}
	}
	if len(st.granted) != 0 {
		t.Fatal("assistant substituted for the owner outside a reviewer's read-only scope")
	}
	restored, _ := newQuietServiceOn(t, st)
	holdDigest(restored)
	restored.loadAskLater(t.Context())
	cards := restored.pendingQuestions()
	if len(cards) != 1 || cards[0].ID != ix.ID || cards[0].SessionID != "conv1" || cards[0].MachineID != "supervisor-box" {
		t.Fatalf("pending card lost on restore: %+v", cards)
	}
	s.questions.mu.Lock()
	q := s.questions.m[ix.ID]
	s.questions.mu.Unlock()
	if err := s.askLaterEnded(t.Context(), q, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	if len(st.granted) != 1 {
		t.Fatal("permission lifecycle did not persist owner approval")
	}
	if todoNow(s, task.ID).Supervision.parking() != nil {
		t.Fatal("approval silently parked a task")
	}
	if err := s.approveParkWatch(t.Context(), parkWatchAsk{Todo: task, Session: "conv1"}, w); err != nil {
		t.Fatalf("approved retry: %v", err)
	}
	changed := *w
	changed.Command += " --other"
	if yes, _ := st.ParkWatchApproved(t.Context(), changed.Machine, changed.Command); yes {
		t.Fatal("approval matched changed arguments")
	}
	changed = *w
	changed.Machine = "other-box"
	if yes, _ := st.ParkWatchApproved(t.Context(), changed.Machine, changed.Command); yes {
		t.Fatal("approval matched another computer")
	}
}
