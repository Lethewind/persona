//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// A supervised Agent's terminal command approval goes to its supervisor only: no push, the card shown as delegating,
// the supervisor told the command and the warning. The supervisor picks the option itself, kept as the assistant's
// answer; an unrelated conversation cannot. An unsupervised Agent's non-six-class dialog goes to the main conversation
// without pushing to the owner, while a six-class dialog (folder trust) still rings the owner.
func TestSupervisedCommandScreenStaysWithItsSupervisor(t *testing.T) {
	e := newRouteEnv(t, nil, false)
	// List the unsupervised screen sessions as blocked on mac so any concurrent
	// syncScreenInteractions pass sees them as live screen dialogs rather than stale cards.
	macSessions := append(append([]proto.Session(nil), e.agents...),
		proto.Session{SessionID: "unrelated-session", MachineID: "mac", Title: "Plain terminal", Cwd: "/code/other", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()},
		proto.Session{SessionID: "unrelated-session-2", MachineID: "mac", Title: "Trust folder", Cwd: "/code/other2", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()},
	)
	e.sessions("mac", macSessions...)
	e.f.setSessions("mac", macSessions...)
	plain := commandScreen("ordinary", "unrelated-session")
	plainAnswer := e.raise(plain)
	waitFor(t, "the unsupervised dialog routed to the main conversation", func() bool {
		return hasRelayFrom(e.s, "conv1", cardAgentQuestion, "interaction_id="+plain.ID)
	})
	waitFor(t, "the unsupervised dialog shown as delegating", func() bool {
		ix, ok := e.shown(plain.ID)
		return ok && ix.Delegating
	})

	trust := commandScreen("trust-folder", "unrelated-session-2")
	trust.Dialog.Command, trust.Dialog.Warning = "", ""
	trust.Dialog.Question = "Quick safety check: Is this a project you trust?"
	trust.Dialog.Options = []screen.Option{
		{Key: "1", Label: "Yes, I trust this folder", Keys: []string{"enter"}},
		{Key: "2", Label: "No, exit", Keys: []string{"down", "enter"}},
	}
	trustAnswer := e.raise(trust)
	waitFor(t, "the six-class trust dialog pushed to the owner", func() bool { return e.pushesOf(trust.ID) == 1 })
	if e.lastShown(trust.ID).Delegating {
		t.Fatal("a six-class folder trust dialog went to a supervisor")
	}

	ix := commandScreen("scr_mac_worker-1_r1", "worker-1")
	answered := e.raise(ix)
	notice := e.noticeWith("conv1", "interaction_id="+ix.ID)
	for _, want := range []string{"rmdir ~/work/pext", "Dangerous rmdir operation", "Yes / No"} {
		if !strings.Contains(notice, want) {
			t.Errorf("the supervisor was not told %q:\n%s", want, notice)
		}
	}
	if !e.lastShown(ix.ID).Delegating {
		t.Fatal("the supervised dialog is not shown as its supervisor's")
	}
	args := map[string]any{"machine": "mac", "session_id": "worker-1", "interaction_id": ix.ID, "answers": map[string]any{"Do you want to proceed?": "Yes"}}
	if _, err := runJSON(t, e.s, "unrelated", "interaction_answer", args); err == nil || !strings.Contains(err.Error(), "only the user") {
		t.Fatalf("a conversation the dialog was not handed to answered it: %v", err)
	}
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1",
		"interaction_id": ix.ID, "answers": map[string]any{"Do you want to proceed?": "Maybe"}}); err == nil || !strings.Contains(err.Error(), "1. Yes / 2. No") {
		t.Fatalf("an option the dialog does not have: %v", err)
	}
	args["reason"] = "the folder is the task's own scratch directory"
	res, err := runJSON(t, e.s, "conv1", "interaction_answer", args)
	if err != nil || !strings.Contains(res, "not the user's") {
		t.Fatalf("the supervisor's pick: %s %v", res, err)
	}
	got := answerOf(t, answered)
	if got.Option != "1" || got.AnsweredBy != proto.AnsweredByAssistant || got.Reason != "the folder is the task's own scratch directory" {
		t.Fatalf("the agent got %+v", got)
	}
	e.settle()
	if n := e.pushesOf(ix.ID); n != 0 {
		t.Fatalf("the supervised dialog rang the owner %d times", n)
	}
	if n := e.pushesOf(plain.ID); n != 0 {
		t.Fatalf("the unsupervised non-owner dialog rang %d times", n)
	}
	if n := e.pushesOf(trust.ID); n != 1 {
		t.Fatalf("the six-class trust dialog rang %d times, want 1", n)
	}
	if err := e.s.resolve(plain.ID, proto.Resolution{Option: "2"}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, plainAnswer)
	if err := e.s.resolve(trust.ID, proto.Resolution{Option: "2"}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, trustAnswer)
}

// A deletion dialog is the user's; the supervisor cannot allow it, and ask_escalate rings the owner once.
func TestSupervisorScreenAllowAndTheUsersDialogs(t *testing.T) {
	e := newRouteEnv(t, nil, false)
	no := commandScreen("scr_no", "worker-1")
	answered := e.raise(no)
	e.noticeWith("conv1", "interaction_id="+no.ID)
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-1",
		"interaction_id": no.ID, "allow": false, "reason": "not inside the task's directory"}); err != nil {
		t.Fatal(err)
	}
	if got := answerOf(t, answered); got.Option != "2" || got.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("allow false picked %+v", got)
	}

	rm := commandScreen("scr_rm", "worker-2")
	rm.Dialog.Warning, rm.Dialog.Risk = "Dangerous rm operation on possibly-empty variable", screen.RiskDelete
	rmAnswered := e.raise(rm)
	e.noticeWith("conv1", "interaction_id="+rm.ID)
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{"machine": "mac", "session_id": "worker-2",
		"interaction_id": rm.ID, "allow": true}); err == nil || !strings.Contains(err.Error(), "ask_escalate") {
		t.Fatalf("the supervisor allowed a deletion: %v", err)
	}
	if e.pushesOf(rm.ID) != 0 {
		t.Fatal("the user's dialog rang before its supervisor escalated it")
	}
	if _, err := runJSON(t, e.s, "conv1", "ask_escalate", map[string]any{"todo_id": e.todo.ID, "reason": "It may delete files.", "recommend": "Do not delete."}); err == nil || !strings.Contains(err.Error(), "prior_decision") {
		t.Fatalf("owner escalation without decision context: %v", err)
	}
	if _, err := runJSON(t, e.s, "conv1", "ask_escalate", map[string]any{"todo_id": e.todo.ID, "reason": "It may delete files.", "recommend": "Do not delete.",
		"prior_decision": "none", "new_context": "the directory is unknown"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the escalated dialog pushed once", func() bool { return e.pushesOf(rm.ID) == 1 })
	if err := e.s.resolve(rm.ID, proto.Resolution{Option: "2"}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, rmAnswered)
	e.settle()
}

func TestSupervisedScreenAndUserScreen(t *testing.T) {
	ix := commandScreen("id", "s")
	if !supervisedScreen(ix) || !routable(ix) || userScreen(ix) != "" || terminalQuestion(ix) {
		t.Fatal("a command approval is its supervisor's, not an ordinary terminal question")
	}
	for name, change := range map[string]func(*proto.Interaction){
		"raw":     func(v *proto.Interaction) { v.Dialog = nil },
		"secret":  func(v *proto.Interaction) { v.Secret = true },
		"private": func(v *proto.Interaction) { v.Private = true },
		"form":    func(v *proto.Interaction) { v.Fields = []proto.Field{{}} },
		"no options": func(v *proto.Interaction) {
			v.Dialog.Options = []screen.Option{{Key: "1", Label: "Other", Kind: screen.KindTypeSomething}}
		},
	} {
		v, d := ix, *ix.Dialog
		v.Dialog = &d
		change(&v)
		if routable(v) {
			t.Errorf("%s dialog went to a supervisor", name)
		}
	}
}

// An out-of-order sequenced snapshot from a concurrent publish must not revert fleet.rep
// or trigger a spurious sessionsChanged/syncScreenInteractions pass. Unsequenced direct
// snapshots (Seq == 0) remain authoritative.
func TestFleetTakeSnapshotIgnoresStaleSeq(t *testing.T) {
	ft := newFleetTest(t)
	s := ft.s
	ft.sessions("mac", proto.Session{SessionID: "worker-1", MachineID: "mac", Status: proto.StatusBlocked})

	s.fleetTakeSnapshot(Snapshot{
		Seq:   10,
		Todos: &TodoReport{Links: []TodoLink{{MachineID: "mac", SessionID: "worker-1", TodoID: "t1"}}},
	})

	ix := commandScreen("stale-check", "unlisted-session")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan proto.Resolution, 1)
	go func() {
		r, _ := s.waitInteraction(ctx, ix)
		done <- r
	}()
	waitFor(t, "card stale-check", func() bool { _, ok := s.pendingIx(ix.ID); return ok })

	// Stale sequenced snapshot arrives after Seq 10: must be dropped without reverting links
	// or cancelling pending screen cards via a spurious sessionsChanged("mac").
	s.fleetTakeSnapshot(Snapshot{
		Seq:   9,
		Todos: &TodoReport{Links: []TodoLink{}},
	})
	s.fleet.rep.mu.RLock()
	gotSeq := s.fleet.rep.seq
	gotLink := s.fleet.rep.links[[2]string{"mac", "worker-1"}]
	s.fleet.rep.mu.RUnlock()
	if gotSeq != 10 || gotLink.TodoID != "t1" {
		t.Fatalf("stale snapshot overwrote fleet.rep: seq=%d link=%+v", gotSeq, gotLink)
	}
	if _, ok := s.pendingIx(ix.ID); !ok {
		t.Fatal("stale snapshot triggered sessionsChanged and cancelled pending screen card")
	}
	if err := s.resolve(ix.ID, proto.Resolution{Option: "2"}); err != nil {
		t.Fatal(err)
	}
	<-done

	// Newer sequenced snapshot applies cleanly.
	s.fleetTakeSnapshot(Snapshot{
		Seq:   11,
		Todos: &TodoReport{Links: []TodoLink{}},
	})
	s.fleet.rep.mu.RLock()
	gotSeq = s.fleet.rep.seq
	gotLinks := len(s.fleet.rep.links)
	s.fleet.rep.mu.RUnlock()
	if gotSeq != 11 || gotLinks != 0 {
		t.Fatalf("newer snapshot not applied: seq=%d links=%d", gotSeq, gotLinks)
	}

	// Unsequenced direct snapshot (Seq == 0) remains authoritative.
	s.fleetTakeSnapshot(Snapshot{
		Todos: &TodoReport{Links: []TodoLink{{MachineID: "mac", SessionID: "worker-2", TodoID: "t2"}}},
	})
	s.fleet.rep.mu.RLock()
	gotLink2 := s.fleet.rep.links[[2]string{"mac", "worker-2"}]
	s.fleet.rep.mu.RUnlock()
	if gotLink2.TodoID != "t2" {
		t.Fatalf("unsequenced snapshot not applied: link=%+v", gotLink2)
	}
}

func TestMissedCardsDeliverThreeBoundedRemindersWithoutPushingOwner(t *testing.T) {
	for _, tc := range []struct {
		name, to string
		leaders  bool
		ix       proto.Interaction
	}{
		{"screen", "conv1", false, commandScreen("ix_scr_missed", "worker-1")},
		{"quiet_permission", "lead1", true, askPermission("ix_remind3", "worker-1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRouteEnv(t, nil, tc.leaders)
			shorten(t, &askHoldFor, time.Second)
			pushQuietFor(t, e.s, true)
			rows := append([]proto.Session(nil), e.agents...)
			rows[0].Status, rows[0].UpdatedAt = proto.StatusBlocked, time.Now().UTC()
			e.sessions("mac", rows...)
			done := e.raise(tc.ix)
			e.noticeWith(tc.to, "interaction_id="+tc.ix.ID)
			for step := 1; step <= 4; step++ {
				e.s.askTick(time.Now().Add(time.Duration(2*step) * askHoldFor))
				e.settle()
			}
			if len(workEventsOf(e.s, "ask_quiet_reminded")) != askRemindMax || len(e.f.noticesTo(tc.to)) != 1+askRemindMax || !e.lastShown(tc.ix.ID).Delegating || e.pushesOf(tc.ix.ID) != 0 {
				t.Fatalf("reminded=%d notices=%d pushes=%d", len(workEventsOf(e.s, "ask_quiet_reminded")), len(e.f.noticesTo(tc.to)), e.pushesOf(tc.ix.ID))
			}
			mustDo(t, e.s.resolve(tc.ix.ID, proto.Resolution{Dismiss: true}))
			answerOf(t, done)
		})
	}
}
