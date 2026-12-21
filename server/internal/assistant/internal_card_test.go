package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	preparedapproval "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The source contract is the same for a waiting tool and a durable asynchronous
// question, including one raised by a direction lead or the main conversation.
func TestInternalAskUserSourceMatrix(t *testing.T) {
	for _, wait := range []bool{true, false} {
		for _, source := range []string{"worker-1", "lead1", "conv1"} {
			t.Run(fmt.Sprintf("wait=%t/%s", wait, source), func(t *testing.T) {
				e := newRouteEnv(t, nil, true)
				setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server" })
				e.f.mu.Lock()
				e.f.known["bg1"] = true
				e.f.mu.Unlock()
				convs := []proto.Session{{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
					{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
					{SessionID: "bg1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}}
				e.sessions("server", convs...)
				e.f.setSessions("server", convs...)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				done := make(chan error, 1)
				go func() {
					_, err := e.s.toolAskUser(ctx, "mac", source, json.RawMessage(fmt.Sprintf(`{"decision_scope":"internal","wait":%t,"questions":[{"question":"Which verification shard?","options":[{"label":"Affected"},{"label":"All"}]}]}`, wait)))
					done <- err
				}()
				var ix proto.Interaction
				waitFor(t, "question source published", func() bool {
					for _, q := range e.s.pendingQuestions() {
						if q.SessionID == source {
							ix = q
							_, up := e.s.pendingIx(q.ID)
							return up
						}
					}
					return false
				})
				to := "conv1"
				if source == "worker-1" {
					to = "lead1"
				}
				if source == "conv1" {
					to = "bg1"
				}
				waitFor(t, "active internal route", func() bool {
					return hasRelayFrom(e.s, to, cardAskUser, "interaction_id="+ix.ID)
				})
				e.noticeWith(to, "interaction_id="+ix.ID)
				if !wait {
					if err := <-done; err != nil {
						t.Fatal(err)
					}
					e.s.askLaters.Lock()
					kept := e.s.askLaters.List()[0].Interaction
					e.s.askLaters.Unlock()
					if !kept.Resumable || !strings.Contains(string(kept.ToolInput), `"decision_scope":"internal"`) {
						t.Fatal("async rights were not persisted")
					}
				}
				args := map[string]any{"machine": "mac", "session_id": source, "interaction_id": ix.ID,
					"answers": map[string]string{"Which verification shard?": "Affected"}, "reason": "Use the affected shards"}
				if _, err := runJSON(t, e.s, source, "interaction_answer", args); err == nil {
					t.Fatal("source answered its own internal question")
				}
				if _, err := runJSON(t, e.s, to, "interaction_answer", args); err != nil {
					t.Fatal(err)
				}
				if wait {
					if err := <-done; err != nil {
						t.Fatal(err)
					}
				}
				waitFor(t, "question reached terminal state", func() bool { return len(e.s.pendingQuestions()) == 0 })
				if e.pushesOf(ix.ID) != 0 {
					t.Fatal("internal source pushed to owner")
				}
			})
		}
	}
}

func TestAskUserOwnerDecisionSources(t *testing.T) {
	for _, wait := range []bool{true, false} {
		for _, tc := range []struct {
			meta   string
			source string
		}{
			{`"owner_action":"personal_unlock"`, cardSecretForm},
			{`"owner_action":"login"`, cardSecretForm},
			{`"owner_action":"spending"`, cardPlanMoney},
			{`"why_owner":"visible_to_others","prior_decision":"none","new_context":"new case"`, cardDecisionOutward},
			{`"why_owner":"irreversible","prior_decision":"none","new_context":"new case"`, cardDecisionIrreversible},
			{`"why_owner":"priority","prior_decision":"none","new_context":"new case"`, cardDecisionDirection},
			{`"why_owner":"only_owner_knows","prior_decision":"none","new_context":"new case"`, cardDecisionOwnerKnows},
		} {
			t.Run(fmt.Sprintf("wait=%t/%s", wait, tc.meta), func(t *testing.T) {
				e := newRouteEnv(t, nil, true)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				args := json.RawMessage(fmt.Sprintf(`{%s,"wait":%t,"questions":[{"question":"Owner action required","recommend":"Done","options":[{"label":"Done"},{"label":"Cancel"}]}]}`, tc.meta, wait))
				done := make(chan error, 1)
				go func() {
					_, err := e.s.toolAskUser(ctx, "server", "lead1", args)
					done <- err
				}()
				var ix proto.Interaction
				waitFor(t, "owner action remains visible", func() bool {
					qs := e.s.pendingQuestions()
					if len(qs) != 1 {
						return false
					}
					ix = qs[0]
					return e.pushesOf(ix.ID) == 1
				})
				if got := e.s.inputCardSource(ix, false); got != tc.source || e.s.internalCard(ix) {
					t.Fatalf("owner source = %q, want %q", got, tc.source)
				}
				if err := e.s.resolve(ix.ID, proto.Resolution{Cancel: true}); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				waitFor(t, "owner cancellation delivered", func() bool { return len(e.s.pendingQuestions()) == 0 })
			})
		}
	}
	e := newRouteEnv(t, nil, true)
	if _, err := e.s.toolAskUser(context.Background(), "server", "lead1", json.RawMessage(`{"questions":[{"question":"Please share your 1Password private key"}]}`)); err == nil {
		t.Fatal("unclassified private-key ask_user reached a card")
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.s.toolAskUser(context.Background(), "server", "lead1", json.RawMessage(`{"questions":[{"question":"Unclassified"}]}`))
		done <- err
	}()
	var ix proto.Interaction
	waitFor(t, "bare execution ask routes internally without owner push", func() bool {
		qs := e.s.pendingQuestions()
		if len(qs) != 1 {
			return false
		}
		ix = qs[0]
		return e.s.internalCard(ix)
	})
	if e.pushesOf(ix.ID) != 0 {
		t.Fatalf("bare execution ask pushed to owner: pushes=%d", e.pushesOf(ix.ID))
	}
	if err := e.s.resolve(ix.ID, proto.Resolution{Cancel: true}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSupervisorMaintenanceHasActiveWakeAndAnswer(t *testing.T) {
	for _, source := range []string{"", "lead1"} {
		t.Run(source, func(t *testing.T) {
			e := newRouteEnv(t, nil, true)
			ix := askPermission("ix_maintenance", source)
			ix.MachineID, ix.SessionTitle, ix.ToolName = "server", "Persona", "enkeep_rerun"
			ix.ToolInput = json.RawMessage(`{"from":"2026-10-20","to":"2026-10-22","force":true}`)
			done := e.raise(ix)
			e.noticeWith("conv1", "interaction_id="+ix.ID)
			if e.pushesOf(ix.ID) != 0 {
				t.Fatal("internal force rerun pushed to owner")
			}
			if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{"machine": "server", "session_id": source,
				"interaction_id": ix.ID, "allow": true, "reason": "Reviewed force and duplicate execution constraints"}); err != nil {
				t.Fatal(err)
			}
			if got := answerOf(t, done); !proto.MaintenanceAllowed(ix, got, time.Now()) {
				t.Fatalf("maintenance answer lost its authority: %+v", got)
			}
		})
	}
}

func TestInternalRouteRestoresAndRejectsStaleRelay(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	e.supervisorState(proto.StatusWorking, proto.StatusIdle)
	ix := askPermission("ix_lead_restore", "lead1")
	ix.MachineID = "server"
	ix.ToolInput = json.RawMessage(`{"command":"ls /tmp | head"}`)
	done := e.raise(ix)
	var old relayMsg
	waitFor(t, "first active relay queued", func() bool {
		for _, msg := range queuedRelays(e.s, "conv1") {
			if msg.Card == ix.ID {
				old = msg
				return true
			}
		}
		return false
	})
	e.s.fleet.mu.Lock()
	e.s.fleet.interactions[ix.ID].route = nil
	e.s.fleet.mu.Unlock()
	if !e.s.restoreRoute(context.Background(), ix) {
		t.Fatal("restored supervisor permission lost its route")
	}
	if _, ok := e.s.pendingStandalonePermission("conv1", old, time.Now()); ok {
		t.Fatal("pre-restart relay can still act on new route")
	}
	e.supervisorState(proto.StatusIdle, proto.StatusIdle)
	e.noticeWith("conv1", "interaction_id="+ix.ID)
	if err := e.s.resolve(ix.ID, proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}); err != nil {
		t.Fatal(err)
	}
	got := answerOf(t, done)
	if got.Allow != nil || got.Outcome() != proto.OutcomeExpired || e.pushesOf(ix.ID) != 0 {
		t.Fatalf("expiry authorized or pushed: %+v", got)
	}
}

func TestInternalAsyncTerminalReceiptNeverClaimsOwnerAnswer(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	for _, terminal := range []string{"answered", "cancelled", "expired"} {
		ix, _ := e.askLater(`{"decision_scope":"internal","wait":false,"questions":[{"question":"Which shard?","options":[{"label":"Affected"},{"label":"All"}]}]}`)
		r := proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, Answers: map[string]string{"Which shard?": "Affected"}}
		if terminal == "cancelled" {
			r = proto.Resolution{Cancel: true}
		}
		if terminal == "expired" {
			r = proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}
		}
		text := e.s.renderAskLater(context.Background(), ix, r)
		if !strings.Contains(text, "internal receipt") {
			t.Fatalf("dishonest internal receipt: %s", text)
		}
		if terminal != "answered" && !strings.Contains(text, "Nothing was authorized") {
			t.Fatalf("unanswered question authorized a default: %s", text)
		}
		e.mustEnd(ix.ID, `{"cancel":true}`)
	}
}

func TestInternalAsyncQuestionCanReceiveADirectOwnerAnswer(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	ix, _ := e.askLater(`{"decision_scope":"internal","wait":false,"questions":[{"question":"Which shard?","options":[{"label":"Affected"},{"label":"All"}]}]}`)
	e.mustEnd(ix.ID, `{"answers":{"Which shard?":"Affected"}}`)
	got := e.told(ix.SessionID)
	if len(got) != 1 || !strings.Contains(got[0], "Which shard? → Affected") {
		t.Fatalf("owner answer was not delivered: %q", got)
	}
	in := prompts.ParseInjected(got[0])
	if in == nil || in.State != "ask_answered" || in.Title != "Affected" {
		t.Fatalf("owner answer was not projected as a card answer: %+v", in)
	}
}

func TestQuietRemindNeverConstructsOwnerNotification(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		for _, nth := range []int{1, 2} {
			e := newRouteEnv(t, nil, true)
			e.s.setQuietForTest(&quiet)
			ix := askQuestion("ix_quiet_internal", "worker-1")
			e.s.quietRemind(e.todo.ID, "lead1", ix, nth)
			e.settle()
			if len(workEventsOf(e.s, "ask_quiet_reminded")) != 1 {
				t.Fatal("supervisor reminder audit was lost")
			}
			if len(e.f.pushed()) != 0 || cardsToday(t, e.s)[cardAskHeld].N != 0 || cardsToday(t, e.s)[cardAskHeld].Held != 0 {
				t.Fatal("internal held reminder constructed an owner notification")
			}
		}
	}
}

func TestInternalAsyncQuestionRestoresFromDurableRecord(t *testing.T) {
	for _, terminal := range []string{"answer", "cancel", "expire"} {
		t.Run(terminal, func(t *testing.T) {
			ctx := t.Context()
			e := newRouteEnv(t, nil, true)
			sending := make(chan struct{})
			send, resume := context.WithCancel(ctx)
			defer resume()
			e.f.mu.Lock()
			e.f.beforeAssistantSend = func() {
				close(sending)
				<-send.Done()
			}
			e.f.mu.Unlock()

			if _, err := e.s.toolAskUser(ctx, "mac", "worker-1", json.RawMessage(`{"decision_scope":"internal","wait":false,"questions":[{"question":"Which shard after restart?","options":[{"label":"Affected"},{"label":"All"}]}]}`)); err != nil {
				t.Fatal(err)
			}
			qs := e.s.pendingQuestions()
			if len(qs) != 1 {
				t.Fatal("async source did not persist a question")
			}
			ix := qs[0]
			t.Cleanup(func() { _ = e.s.resolve(ix.ID, proto.Resolution{Cancel: true}) })

			select {
			case <-sending:
			case <-time.After(5 * time.Second):
				t.Fatal("original supervisor wake did not reach the transport")
			}
			if msg, ok := storedInternalQuestionWake(t, e.st, ix.ID); !ok || msg.TriedAt.IsZero() {
				t.Fatalf("no durable in-flight supervisor wake for %s", ix.ID)
			}
			inFlight := snapshotInternalQuestion(t, e.st, ix.ID)
			resume()
			e.noticeWith("lead1", "interaction_id="+ix.ID)
			// Observing the send does not mean the durable queue head has left yet.
			waitFor(t, "original supervisor wake durably dequeued", func() bool {
				_, queued := storedInternalQuestionWake(t, e.st, ix.ID)
				return !queued
			})
			drained := snapshotInternalQuestion(t, e.st, ix.ID)
			t.Run("in-flight", func(t *testing.T) {
				checkRestoredInternalQuestion(t, e, inFlight, ix.ID, terminal)
			})
			t.Run("drained", func(t *testing.T) {
				checkRestoredInternalQuestion(t, e, drained, ix.ID, terminal)
			})
		})
	}
}

func storedInternalQuestionWake(t *testing.T, store *fleetMem, id string) (relayMsg, bool) {
	t.Helper()
	var state relayState
	if found, err := store.Setting(t.Context(), relayKey, &state); err != nil || !found {
		t.Fatalf("read persisted relay queue: found=%t, err=%v", found, err)
	}
	for _, msg := range state.Queue["lead1"] {
		if msg.Card == id {
			return msg, true
		}
	}
	return relayMsg{}, false
}

func snapshotInternalQuestion(t *testing.T, store *fleetMem, id string) *restoreMem {
	t.Helper()
	ctx := t.Context()
	restarted := &restoreMem{newFleetMem()}
	values, err := store.SettingsPrefix(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for key, raw := range values {
		restarted.SetRaw(key, raw)
	}
	rec, err := store.InteractionRecord(ctx, id)
	if err != nil || rec == nil || rec.Status != "pending" || !rec.Interaction.Resumable {
		t.Fatalf("source question was not durable: %+v, %v", rec, err)
	}
	if err := restarted.InsertInteraction(ctx, rec.Interaction); err != nil {
		t.Fatal(err)
	}
	return restarted
}

func checkRestoredInternalQuestion(t *testing.T, e *routeEnv, restarted *restoreMem, id, terminal string) {
	t.Helper()
	ctx := t.Context()
	next := &routeEnv{fleetTest: newFleetTestOn(t, restarted)}
	noDirectionsTimers(next.s)
	next.f.withMachine()
	next.f.known["conv1"], next.f.known["lead1"] = true, true
	next.d.add("server", "Server")
	for _, machine := range []string{"server", "mac"} {
		list, _ := e.d.Sessions(machine)
		next.d.setSessions(machine, list)
		next.f.setSessions(machine, list...)
	}
	// fleetMem keeps to-dos in memory. Seed the existing task and its worker links before
	// recovery, when a real manager can already read them from the database.
	putTodo(next.s, todoNow(e.s, e.todo.ID))
	next.s.restoreInteractions(ctx)
	next.s.loadAskLater(ctx)
	next.s.publish(ctx)
	waitFor(t, "durable internal question restored", func() bool {
		qs := next.s.pendingQuestions()
		p, ok := next.s.pendingIx(id)
		return len(qs) == 1 && qs[0].ID == id && qs[0].Resumable && ok && next.s.internalCard(p)
	})
	// The idle supervisor should wake on startup, before the periodic recovery sweep.
	next.noticeWith("lead1", "interaction_id="+id)

	r := proto.Resolution{Answers: map[string]string{"Which shard after restart?": "Affected"}, AnsweredBy: proto.AnsweredByAssistant}
	if terminal == "cancel" {
		r = proto.Resolution{Cancel: true}
	}
	if terminal == "expire" {
		r = proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}
	}
	if err := next.s.resolve(id, r); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "restored terminal result returned", func() bool { return len(next.s.pendingQuestions()) == 0 })
	next.s.askLaters.Lock()
	kept := len(next.s.askLaters.List())
	next.s.askLaters.Unlock()
	if kept != 0 || next.pushesOf(id) != 0 {
		t.Fatal("terminal question retained or pushed to owner")
	}
	if err := next.s.resolve(id, r); err == nil {
		t.Fatal("terminal question accepted a second answer")
	}
}

func TestMainCreatesIndependentInternalReviewer(t *testing.T) {
	s, _ := newQuietService(t)
	s.noBackground = false
	cfg := s.settings(context.Background())
	ix := proto.Interaction{MachineID: cfg.MachineID, SessionID: cfg.Main, Kind: proto.IxPermission, ToolName: "Read"}
	to, home := s.internalReviewer(context.Background(), ix)
	if to == "" || to == cfg.Main || home == "" || s.settings(context.Background()).BackgroundSupervisor != to {
		t.Fatalf("root reviewer was not independently registered: to=%q home=%q", to, home)
	}
}

func TestInternalRequestWithoutReviewerEndsUnanswered(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	setSettings(t, e.s, func(v *Settings) {
		v.Main, v.BackgroundSupervisor, v.Leaders = "", "", nil
	})
	ix := askPermission("ix_no_reviewer", "standalone-agent")
	ix.ToolInput = json.RawMessage(`{"command":"ls /tmp | head"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := e.s.waitInteraction(ctx, ix)
	if err != nil || r.Allow != nil || !r.Dismiss || r.Reason != "internal_reviewer_unavailable" {
		t.Fatalf("unavailable reviewer did not close unanswered: %+v %v", r, err)
	}
	if e.pushesOf(ix.ID) != 0 || len(workEventsOf(e.s, "ask_internal_unavailable")) != 1 {
		t.Fatal("unavailable reviewer pushed to owner or lost its terminal audit")
	}
	text, err := e.s.toolAskUser(ctx, "server", "standalone-agent", json.RawMessage(`{"decision_scope":"internal","questions":[{"question":"Which verification?","options":[{"label":"Read"},{"label":"Wait"}]}]}`))
	if err != nil || !strings.Contains(text, "internal question") || !strings.Contains(text, "Nothing was authorized") || strings.Contains(text, "The user") {
		t.Fatalf("internal unavailable receipt blamed the owner: %q, %v", text, err)
	}
	if len(e.s.pendingQuestions()) != 0 || len(e.f.pushed()) != 0 {
		t.Fatal("unavailable internal question remained pending or pushed to the owner")
	}
}

func TestInternalQuestionRetainsCredentialConstraintWithoutRequestingIt(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	args := json.RawMessage(`{"decision_scope":"internal","wait":false,"questions":[{"question":"Which verification can proceed without private key access?","options":[{"label":"Local checks"},{"label":"Wait"}]}]}`)
	if _, err := e.s.toolAskUser(context.Background(), "server", "lead1", args); err != nil {
		t.Fatal(err)
	}
	qs := e.s.pendingQuestions()
	if len(qs) != 1 || questionOwnerSource(qs[0]) != "" || !strings.Contains(string(qs[0].ToolInput), "without private key access") {
		t.Fatal("credential constraint was discarded or reclassified as a personal action")
	}
	e.noticeWith("conv1", "interaction_id="+qs[0].ID)
	if e.pushesOf(qs[0].ID) != 0 {
		t.Fatal("internal credential constraint pushed to owner")
	}
	if err := e.s.resolve(qs[0].ID, proto.Resolution{Cancel: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "internal constraint reached terminal state", func() bool { return len(e.s.pendingQuestions()) == 0 })
}

func TestMainInternalReviewerIsIndependentOfItsSourceTask(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor = "bg1" })
	e.f.mu.Lock()
	e.f.known["bg1"] = true
	e.f.mu.Unlock()
	serverConvs := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "bg1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
	}
	e.sessions("server", serverConvs...)
	e.f.setSessions("server", serverConvs...)
	ctx := context.Background()
	if err := e.s.linkTodoAgent(ctx, e.todo.ID, "server", "conv1", "Source conversation", assistantHome, "claude"); err != nil {
		t.Fatal(err)
	}
	ix := askPermission("ix_main_on_task", "conv1")
	ix.MachineID = "server"
	to, home := e.s.internalReviewer(ctx, ix)
	if to != "bg1" || home != "server" {
		t.Fatalf("main approval followed a lower task supervisor: %q on %q", to, home)
	}
	e.d.add("review-machine", "Review Machine")
	reviewConvs := []proto.Session{
		{SessionID: "bg1", MachineID: "review-machine", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
	}
	e.sessions("review-machine", reviewConvs...)
	e.f.setSessions("review-machine", reviewConvs...)
	setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisorMachineID = "review-machine" })
	to, home = e.s.internalReviewer(ctx, ix)
	if to != "bg1" || home != "review-machine" {
		t.Fatalf("background reviewer migration lost its machine: %q on %q", to, home)
	}
	setSettings(t, e.s, func(v *Settings) { v.MainMachineID = "main-machine" })
	ix.SessionID = "lead1"
	to, home = e.s.internalReviewer(ctx, ix)
	if to != "conv1" || home != "main-machine" {
		t.Fatalf("upward approval ignored main's confirmed machine: %q on %q", to, home)
	}
}

// The prepared entry must share one-shot maintenance authority and never turn an
// expired, remembered or synthetic answer into an Apply callback.
func TestPreparedMaintenanceRequiresFreshDecision(t *testing.T) {
	for _, mode := range []string{"owner", "assistant", "remembered", "default", "terminal", "late", "cancel", "expired"} {
		t.Run(mode, func(t *testing.T) {
			e := newRouteEnv(t, nil, true)
			ix := askPermission("ix_prepared_maintenance", "lead1")
			ix.MachineID, ix.SessionTitle, ix.ToolName = "server", "Persona", "enkeep_rerun"
			ix.ToolInput = json.RawMessage(`{"force":true}`)
			applied := make(chan struct{}, 1)
			done := make(chan error, 1)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			go func() {
				_, err := e.s.waitPreparedCard(ctx, ix, preparedapproval.Operation{Apply: func(context.Context, proto.Resolution) (string, error) {
					applied <- struct{}{}
					return "applied", nil
				}, Unanswered: "nothing executed"})
				done <- err
			}()
			e.noticeWith("conv1", "interaction_id="+ix.ID)
			yes := true
			r := proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}
			switch mode {
			case "owner":
				r.AnsweredBy = ""
			case "remembered":
				r.AnsweredBy, r.Remembered = "", true
			case "default":
				r.AnsweredBy = proto.AnsweredByDefault
			case "terminal":
				r.AnsweredBy = proto.AnsweredByTerminal
			case "late":
				r.Late = true
			case "cancel":
				r = proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn}
			case "expired":
				r.Dismiss, r.Reason = true, proto.DismissedExpired
			}
			if err := e.s.resolve(ix.ID, r); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			want := 0
			if mode == "owner" || mode == "assistant" {
				want = 1
			}
			if len(applied) != want || e.pushesOf(ix.ID) != 0 {
				t.Fatalf("prepared maintenance applied %d times, want %d; owner pushes %d", len(applied), want, e.pushesOf(ix.ID))
			}
		})
	}
}

// A generic extension source is not an authorization claim. Only the explicit
// maintenance operation can share the supervisor execution gate.
func TestExtensionOwnerOperationCannotEnterMaintenanceRoute(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	for _, tool := range []string{"enkeep_delete", "enkeep_unknown", "subscription_purchase", "agent_autoname"} {
		ix := askPermission("ix_extension_owner", "lead1")
		ix.MachineID, ix.SessionTitle, ix.ToolName = "server", "Persona", tool
		ix.ToolInput = json.RawMessage(`{"force":true}`)
		if e.s.internalCard(ix) {
			t.Fatalf("extension label authorized %s for the supervisor", tool)
		}
	}
}

func TestInternalQueuePersistenceFailureEndsWithoutAuthorization(t *testing.T) {
	store, fail := settingWriteFail(newFleetMem(), relayKey, "synthetic relay queue write failure")
	e := newRouteEnv(t, store, true)
	fail.Store(true)
	defer fail.Store(false)
	ix := askPermission("ix_internal_queue_down", "lead1")
	ix.MachineID = "server"
	ix.ToolInput = json.RawMessage(`{"command":"ls /tmp | head"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := e.s.waitInteraction(ctx, ix)
	if err != nil || r.Allow != nil || !r.Dismiss || r.Reason != "internal_queue_unavailable" {
		t.Fatalf("non-durable delivery did not end unanswered: %+v, %v", r, err)
	}
	if e.pushesOf(ix.ID) != 0 || len(workEventsOf(e.s, "ask_internal_delivery_failed")) != 1 {
		t.Fatal("queue failure pushed to the owner or lost its failure receipt")
	}
}

func TestInternalReviewerRebuildsStaleBackgroundSupervisor(t *testing.T) {
	ctx := context.Background()
	staleAt := time.Now().Add(-6 * 24 * time.Hour).UTC()
	mainRow := proto.Session{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}

	t.Run("missing_from_node_sessions", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		setSettings(t, e.s, func(v *Settings) {
			v.BackgroundSupervisor = "stale-codex-bg"
			v.BackgroundSupervisorMachineID = "server"
			v.BackgroundSupervisorAt = &staleAt
		})
		e.sessions("server", mainRow)
		e.f.setSessions("server", mainRow)

		ix := askPermission("ix_stale_missing", "conv1")
		ix.MachineID = "server"
		to, home := e.s.internalReviewer(ctx, ix)
		if to == "" || to == "stale-codex-bg" || to == "conv1" || home != "server" {
			t.Fatalf("internalReviewer = (%q, %q), want freshly started reviewer on server", to, home)
		}
		cfg := e.s.settings(ctx)
		if cfg.BackgroundSupervisor != to || cfg.BackgroundSupervisorMachineID != "server" || cfg.BackgroundSupervisorAt == nil {
			t.Fatalf("settings were not updated to the rebuilt reviewer: %+v", cfg)
		}
		if starts := len(conversationStarts(e.f)); starts != 1 {
			t.Fatalf("started %d replacement conversations, want 1", starts)
		}
		// Within backgroundGrace, a second call reuses the newly started reviewer even before the node lists it.
		to2, home2 := e.s.internalReviewer(ctx, ix)
		if to2 != to || home2 != "server" || len(conversationStarts(e.f)) != 1 {
			t.Fatalf("second internalReviewer = (%q, %q) with %d starts, want (%q, server) with 1 start", to2, home2, len(conversationStarts(e.f)), to)
		}
	})

	t.Run("missing_supervision_policy", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		noPolicy := proto.Session{
			SessionID: "bg-nopolicy", MachineID: "server", Cwd: assistantHome,
			Assistant: true, Status: proto.StatusIdle, SourceKind: proto.SourceRuntime,
		}
		setSettings(t, e.s, func(v *Settings) {
			v.BackgroundSupervisor = noPolicy.SessionID
			v.BackgroundSupervisorMachineID = "server"
			v.BackgroundSupervisorAt = &staleAt
		})
		e.sessions("server", mainRow, noPolicy)
		e.f.setSessions("server", mainRow, noPolicy)

		ix := askPermission("ix_stale_nopolicy", "conv1")
		ix.MachineID = "server"
		to, home := e.s.internalReviewer(ctx, ix)
		if to == "" || to == noPolicy.SessionID || to == "conv1" || home != "server" {
			t.Fatalf("internalReviewer = (%q, %q), want rebuilt reviewer replacing policy-less session", to, home)
		}
	})

	t.Run("signed_out_before_manager_start", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		e.s.born = time.Now().Add(-time.Hour)
		signedOut := proto.Session{
			SessionID: "bg-signedout", MachineID: "server", Cwd: assistantHome,
			Assistant: true, Status: proto.StatusDone, TurnErrorCode: proto.TurnErrorNotLoggedIn,
		}
		setSettings(t, e.s, func(v *Settings) {
			v.BackgroundSupervisor = signedOut.SessionID
			v.BackgroundSupervisorMachineID = "server"
			v.BackgroundSupervisorAt = &staleAt
		})
		e.sessions("server", mainRow, signedOut)
		e.f.setSessions("server", mainRow, signedOut)

		ix := askPermission("ix_stale_signedout", "conv1")
		ix.MachineID = "server"
		to, home := e.s.internalReviewer(ctx, ix)
		if to == "" || to == signedOut.SessionID || to == "conv1" || home != "server" {
			t.Fatalf("internalReviewer = (%q, %q), want rebuilt reviewer replacing signed-out session", to, home)
		}
	})

	t.Run("switched_to_new_machine_old_machine_offline", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		setSettings(t, e.s, func(v *Settings) {
			v.BackgroundSupervisor = "bg-old-box"
			v.BackgroundSupervisorMachineID = "old-box"
			v.BackgroundSupervisorAt = &staleAt
		})
		e.sessions("server", mainRow)
		e.f.setSessions("server", mainRow)

		ix := askPermission("ix_stale_switched", "conv1")
		ix.MachineID = "server"
		to, home := e.s.internalReviewer(ctx, ix)
		if to == "" || to == "bg-old-box" || to == "conv1" || home != "server" {
			t.Fatalf("internalReviewer = (%q, %q), want rebuilt reviewer on active home server", to, home)
		}
		if got := e.s.settings(ctx).BackgroundSupervisorMachineID; got != "server" {
			t.Fatalf("BackgroundSupervisorMachineID = %q, want server", got)
		}
	})

	t.Run("logical_placeholder_only_replaced", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		placeholder := proto.Session{
			SessionID: "bg-placeholder", MachineID: "server",
			Assistant: true, Status: proto.StatusOffline, LogicalPlaceholder: true,
		}
		setSettings(t, e.s, func(v *Settings) {
			v.BackgroundSupervisor = placeholder.SessionID
			v.BackgroundSupervisorMachineID = "server"
			v.BackgroundSupervisorAt = &staleAt
		})
		e.sessions("server", mainRow, placeholder)
		e.f.setSessions("server", mainRow, placeholder)

		ix := askPermission("ix_stale_placeholder", "conv1")
		ix.MachineID = "server"
		to, home := e.s.internalReviewer(ctx, ix)
		if to == "" || to == placeholder.SessionID || to == "conv1" || home != "server" {
			t.Fatalf("internalReviewer = (%q, %q), want rebuilt reviewer replacing placeholder", to, home)
		}
	})

	t.Run("empty_list_before_first_node_inventory_does_not_duplicate", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		setSettings(t, e.s, func(v *Settings) {
			v.BackgroundSupervisor = "bg-existing"
			v.BackgroundSupervisorMachineID = "server"
			v.BackgroundSupervisorAt = &staleAt
		})
		e.sessions("server")
		e.f.setSessions("server")

		ix := askPermission("ix_unlisted_boot", "conv1")
		ix.MachineID = "server"
		to, home := e.s.internalReviewer(ctx, ix)
		if to != "bg-existing" || home != "server" || len(conversationStarts(e.f)) != 0 {
			t.Fatalf("internalReviewer = (%q, %q) starts=%d, want (bg-existing, server) starts=0", to, home, len(conversationStarts(e.f)))
		}
	})
}

func TestUnattendedMainDeviceControlRebuildsStaleBackgroundSupervisor(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	staleAt := time.Now().Add(-6 * 24 * time.Hour).UTC()
	setSettings(t, e.s, func(v *Settings) {
		v.BackgroundSupervisor = "stale-codex-bg"
		v.BackgroundSupervisorMachineID = "server"
		v.BackgroundSupervisorAt = &staleAt
	})
	e.f.mu.Lock()
	e.f.items = []proto.Item{supervisionInput()}
	e.f.mu.Unlock()
	mainRow := proto.Session{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}
	e.sessions("server", mainRow)
	e.f.setSessions("server", mainRow)

	now := time.Now().UTC()
	ix := proto.Interaction{
		ID: "ix_dc_stale_bg", MachineID: "server", SessionID: "conv1",
		Kind: proto.IxPermission, ToolName: "computer_state", SessionTitle: "Persona", Cwd: assistantHome,
		Summary:   `Allow reading "Finder" on "Mac"?`,
		ToolInput: json.RawMessage(`{"machine":"mac","app":"Finder"}`),
		CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
	}
	done := e.raise(ix)

	var newBG string
	waitFor(t, "stale background supervisor replaced and card relayed", func() bool {
		bg := e.s.settings(context.Background()).BackgroundSupervisor
		if bg == "" || bg == "stale-codex-bg" || bg == "conv1" {
			return false
		}
		newBG = bg
		return hasRelayFrom(e.s, newBG, cardDeviceControl, "interaction_id="+ix.ID)
	})
	if hasRelayFrom(e.s, "stale-codex-bg", cardDeviceControl, "interaction_id="+ix.ID) {
		t.Fatal("device_control card was routed to the stale offline background supervisor")
	}

	// Once the newly created background supervisor appears idle on the node, drain delivers the wake and it approves the card.
	newRow := proto.Session{SessionID: newBG, MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}
	e.sessions("server", mainRow, newRow)
	e.f.setSessions("server", mainRow, newRow)
	e.noticeWith(newBG, "interaction_id="+ix.ID)

	if _, err := runJSON(t, e.s, newBG, "interaction_answer", map[string]any{
		"machine": "server", "session_id": "conv1", "interaction_id": ix.ID, "allow": true, "reason": "read-only state check",
	}); err != nil {
		t.Fatalf("rebuilt background supervisor could not answer card: %v", err)
	}
	if got := answerOf(t, done); got.Allow == nil || !*got.Allow || got.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("rebuilt reviewer answer = %+v, want assistant allow", got)
	}
}

func TestInternalReviewerStaleBackgroundStartFailureFailsClosed(t *testing.T) {
	staleAt := time.Now().Add(-6 * 24 * time.Hour).UTC()
	mainRow := proto.Session{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}

	t.Run("device_control_falls_back_to_app_without_hanging_on_stale_bg", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		setSettings(t, e.s, func(v *Settings) {
			v.BackgroundSupervisor = "stale-codex-bg"
			v.BackgroundSupervisorMachineID = "server"
			v.BackgroundSupervisorAt = &staleAt
		})
		e.f.mu.Lock()
		e.f.items = []proto.Item{supervisionInput()}
		e.f.mu.Unlock()
		e.sessions("server", mainRow)
		e.f.setSessions("server", mainRow)
		e.f.answerNode(DeviceAssistantSend, func(string, json.RawMessage) (any, error) {
			return nil, errors.New("start background failed")
		})

		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_dc_stale_fail", MachineID: "server", SessionID: "conv1",
			Kind: proto.IxPermission, ToolName: "computer_state", SessionTitle: "Persona", Cwd: assistantHome,
			Summary:   `Allow reading "Finder" on "Mac"?`,
			ToolInput: json.RawMessage(`{"machine":"mac","app":"Finder"}`),
			CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
		}
		done := e.raise(ix)
		waitFor(t, "unrouted device_control card shown in app", func() bool {
			shown, ok := e.shown(ix.ID)
			return ok && !shown.Delegating
		})
		e.settle()
		if hasRelayFrom(e.s, "stale-codex-bg", cardDeviceControl, "interaction_id="+ix.ID) {
			t.Fatal("failed rebuild fell back to the stale offline background supervisor")
		}
		if e.pushesOf(ix.ID) != 0 {
			t.Fatalf("unrouted internal device_control pushed %d times, want 0", e.pushesOf(ix.ID))
		}
		allow := true
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		if got := answerOf(t, done); !got.UserAllowed() {
			t.Fatalf("app resolution = %+v, want UserAllowed", got)
		}
	})

	t.Run("ordinary_internal_permission_closes_unanswered", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		setSettings(t, e.s, func(v *Settings) {
			v.BackgroundSupervisor = "stale-codex-bg"
			v.BackgroundSupervisorMachineID = "server"
			v.BackgroundSupervisorAt = &staleAt
		})
		e.f.mu.Lock()
		e.f.items = []proto.Item{supervisionInput()}
		e.f.mu.Unlock()
		e.sessions("server", mainRow)
		e.f.setSessions("server", mainRow)
		e.f.answerNode(DeviceAssistantSend, func(string, json.RawMessage) (any, error) {
			return nil, errors.New("start background failed")
		})

		ix := selfPermission("ix_perm_stale_fail", "conv1")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		r, err := e.s.waitInteraction(ctx, ix)
		if err != nil || r.Allow != nil || !r.Dismiss || r.Reason != "internal_reviewer_unavailable" {
			t.Fatalf("stale reviewer rebuild failure resolved as %+v, %v; want Dismiss(internal_reviewer_unavailable)", r, err)
		}
		if hasRelayFrom(e.s, "stale-codex-bg", cardAgentPermission, "interaction_id="+ix.ID) {
			t.Fatal("failed rebuild queued relay for stale offline background supervisor")
		}
		if e.pushesOf(ix.ID) != 0 {
			t.Fatalf("failed rebuild pushed %d times, want 0", e.pushesOf(ix.ID))
		}
	})
}

func TestInternalReviewerConcurrentStaleRebuildStartsOnce(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	staleAt := time.Now().Add(-6 * 24 * time.Hour).UTC()
	setSettings(t, e.s, func(v *Settings) {
		v.BackgroundSupervisor = "stale-codex-bg"
		v.BackgroundSupervisorMachineID = "server"
		v.BackgroundSupervisorAt = &staleAt
	})
	mainRow := proto.Session{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}
	e.sessions("server", mainRow)
	e.f.setSessions("server", mainRow)

	var sends atomic.Int32
	sendEntered := make(chan struct{}, 1)
	releaseSend := make(chan struct{})
	e.f.mu.Lock()
	e.f.beforeAssistantSend = func() {
		if sends.Add(1) == 1 {
			sendEntered <- struct{}{}
			<-releaseSend
		}
	}
	e.f.mu.Unlock()

	const workers = 8
	start := make(chan struct{})
	type result struct {
		to, home string
	}
	results := make([]result, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			ix := askPermission(fmt.Sprintf("ix_conc_%d", idx), "conv1")
			ix.MachineID = "server"
			to, home := e.s.internalReviewer(context.Background(), ix)
			results[idx] = result{to: to, home: home}
		}(i)
	}
	close(start)
	select {
	case <-sendEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("first stale rebuild did not reach assistant.send")
	}
	close(releaseSend)
	wg.Wait()

	if got := sends.Load(); got != 1 {
		t.Fatalf("concurrent stale rebuild invoked assistant.send %d times, want 1", got)
	}
	if got := len(conversationStarts(e.f)); got != 1 {
		t.Fatalf("concurrent stale rebuild started %d conversations, want 1", got)
	}
	want := e.s.settings(context.Background()).BackgroundSupervisor
	if want == "" || want == "stale-codex-bg" || want == "conv1" {
		t.Fatalf("unexpected rebuilt BackgroundSupervisor %q", want)
	}
	for i, r := range results {
		if r.to != want || r.home != "server" {
			t.Fatalf("worker %d got (%q, %q), want (%q, server)", i, r.to, r.home, want)
		}
	}
}
