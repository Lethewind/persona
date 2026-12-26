//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Regression for the orphaned Antigravity worker stuck continues: after its companion restarts, an
// agy- row vanishes from the machine's session list while the to-do still links it. A continues
// takeover called session.stop, the node answered "invalid session id", and that hard error kept
// the stale link forever, so every retry failed the same way.

// goneAgySessionID stands in for a short pane/worker-derived row id (the production incident's
// agy-<8hex> form), not the companion's agy-<conversation-uuid> form.
const goneAgySessionID = "agy-ab12cd34"

// A session the computer authoritatively does not have any more is let go idempotently, both for a
// current typed not_found answer and the legacy "invalid session id" text older nodes send.
func TestStopContinuedTaskAgentsReleasesAGoneSession(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stopErr error
	}{
		{"legacy invalid session id text", &rpc.Error{Message: fmt.Sprintf("invalid session id %q", goneAgySessionID)}},
		{"typed not_found code", &rpc.Error{Code: codeSessionNotFound, Message: "session is not on this computer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTodoEnv(t, nil) // its only machine "server" lists no sessions
			armStopAnswer(e, tc.stopErr)
			todo := Todo{ID: "todo_gone", Agents: []TodoAgent{{MachineID: "server", SessionID: goneAgySessionID}}}

			stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todo)
			if err != nil {
				t.Fatalf("an authoritative gone answer must be tolerated as idempotent stop, got %v", err)
			}
			if len(stopped) != 1 {
				t.Fatalf("stopped agents = %d, want the one stale link", len(stopped))
			}
			assertOneStopFor(t, e, goneAgySessionID)
		})
	}
}

// Uncertain or unrelated stop answers stay hard errors: a computer that cannot be reached is not an
// answer, and another session's invalid-id text says nothing about this link.
func TestStopContinuedTaskAgentsKeepsUncertainStopsHard(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stopErr error
		want    string
	}{
		{"plain node unreachable", errors.New("server: node_unreachable: dial tcp: i/o timeout"), "cannot stop agent"},
		{"context deadline", context.DeadlineExceeded, "cannot stop agent"},
		{"another rpc refusal code", &rpc.Error{Code: "not_retirable", Message: "still starting"}, "cannot stop agent"},
		{"invalid id of another session", &rpc.Error{Message: `invalid session id "agy-some-other-row"`}, "cannot stop agent"},
		{"exact legacy text carrying a code", &rpc.Error{Code: "weird_refusal", Message: fmt.Sprintf("invalid session id %q", goneAgySessionID)}, "cannot stop agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTodoEnv(t, nil)
			armStopAnswer(e, tc.stopErr)
			todo := Todo{ID: "todo_uncertain", Agents: []TodoAgent{{MachineID: "server", SessionID: goneAgySessionID}}}

			stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todo)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
			if len(stopped) != 0 {
				t.Fatalf("stopped agents = %d, want none released on an uncertain stop", len(stopped))
			}
			assertOneStopFor(t, e, goneAgySessionID)
		})
	}
}

// A session the fresh list still shows as live must never be released on a contradictory stop
// answer: fail closed, and a retry reconciles once the session really is gone.
func TestStopContinuedTaskAgentsDoesNotForgiveAnErrorWhileListedLive(t *testing.T) {
	const liveID = "agy-live-row-id"
	e := newTodoEnv(t, nil)
	e.sessions("server", proto.Session{SessionID: liveID, Status: proto.StatusWorking})
	armStopAnswer(e, &rpc.Error{Message: fmt.Sprintf("invalid session id %q", liveID)})
	todo := Todo{ID: "todo_listed", Agents: []TodoAgent{{MachineID: "server", SessionID: liveID}}}

	stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todo)
	if err == nil {
		t.Fatal("a stop error for a session the list shows live must stay a hard error")
	}
	if len(stopped) != 0 {
		t.Fatalf("stopped agents = %d, want none", len(stopped))
	}
}

// A task can keep an old pane-derived agy id that the node later lists only as an alias of the live
// row (the engine gave the conversation another pane). For this short id form the legacy invalid-id
// text is otherwise trusted, so alias matching is the one thing that keeps a live conversation fail
// closed here. (The companion agy-<uuid> form is additionally guarded by
// stopErrSaysSessionGone's form check.)
func TestStopContinuedTaskAgentsDoesNotForgiveALiveAliasRow(t *testing.T) {
	const oldPaneID = "agy-oldpane01"
	const newPaneID = "agy-newpane02"
	e := newTodoEnv(t, nil)
	live := proto.Session{SessionID: newPaneID, Status: proto.StatusWorking}
	live.SetAliases([]string{oldPaneID})
	e.sessions("server", live)
	armStopAnswer(e, &rpc.Error{Message: fmt.Sprintf("invalid session id %q", oldPaneID)})
	todo := Todo{ID: "todo_alias_live", Agents: []TodoAgent{{MachineID: "server", SessionID: oldPaneID}}}

	stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todo)
	if err == nil {
		t.Fatal("a live row aliasing the linked id must keep the takeover fail-closed")
	}
	if len(stopped) != 0 {
		t.Fatalf("stopped agents = %d, want none while an alias row is live", len(stopped))
	}
	assertOneStopFor(t, e, oldPaneID)
}

// Two panes reporting one Antigravity conversation make the node leave the companion id out of both
// rows' aliases, so the list cannot connect the live pane rows to the stored agy-<conversation-uuid>.
// The node's plain invalid-id answer for that companion id does not certify the conversation is gone;
// the hub stays fail-closed on the legacy text (a typed not_found remains authoritative).
func TestStopContinuedTaskAgentsDoesNotForgiveCompanionUUIDLegacyText(t *testing.T) {
	const companionID = "agy-33333333-4444-5555-6666-777777777777"
	t.Run("no row at all", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		armStopAnswer(e, &rpc.Error{Message: fmt.Sprintf("invalid session id %q", companionID)})
		todo := Todo{ID: "todo_companion_uuid", Agents: []TodoAgent{{MachineID: "server", SessionID: companionID}}}

		stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todo)
		if err == nil {
			t.Fatal("legacy invalid-id text must not release a companion-uuid link: its live pane can be alias-ambiguous")
		}
		if len(stopped) != 0 {
			t.Fatalf("stopped agents = %d, want none", len(stopped))
		}
	})
	t.Run("two live panes without the alias", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		e.sessions("server",
			proto.Session{SessionID: "agy-w1-p1", Status: proto.StatusWorking},
			proto.Session{SessionID: "agy-w2-p2", Status: proto.StatusWorking},
		)
		armStopAnswer(e, &rpc.Error{Message: fmt.Sprintf("invalid session id %q", companionID)})
		todo := Todo{ID: "todo_double_pane", Agents: []TodoAgent{{MachineID: "server", SessionID: companionID}}}

		stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todo)
		if err == nil {
			t.Fatal("two live unaliased panes plus legacy invalid-id must stay fail-closed")
		}
		if len(stopped) != 0 {
			t.Fatalf("stopped agents = %d, want none", len(stopped))
		}
	})
	t.Run("typed not_found is still accepted", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		armStopAnswer(e, &rpc.Error{Code: codeSessionNotFound, Message: "no such session"})
		todo := Todo{ID: "todo_companion_typed", Agents: []TodoAgent{{MachineID: "server", SessionID: companionID}}}

		stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todo)
		if err != nil || len(stopped) != 1 {
			t.Fatalf("typed not_found should release the companion link: stopped=%d err=%v", len(stopped), err)
		}
	})
}

// When a stopped alias row sorts before the live exact row for one id, presence must still report the
// agent as not stopped: any live matching row wins.
func TestTodoAgentStopPresenceLiveRowWinsOverStoppedAlias(t *testing.T) {
	const id = "agy-deadbeef"
	e := newTodoEnv(t, nil)
	stoppedAlias := proto.Session{SessionID: "agy-offline-fork", Status: proto.StatusOffline}
	stoppedAlias.SetAliases([]string{id})
	liveExact := proto.Session{SessionID: id, Status: proto.StatusWorking}
	e.sessions("server", stoppedAlias, liveExact)
	a := TodoAgent{MachineID: "server", SessionID: id}

	stopped, listed := e.s.todoAgentStopPresence(context.Background(), a)
	if !listed {
		t.Fatal("listed = false, want true")
	}
	if stopped {
		t.Fatal("stopped = true with a live exact row, want false (any live match wins)")
	}
}

// Both an authoritative disappearance and a successful stop permit the next start.
func takeAndReplace(t *testing.T, e *todoEnv, oldID string) (string, TodoAgent) {
	t.Helper()
	const id = "todo_take"
	putTodo(e.s, Todo{ID: id, Title: "rework", Origin: "m1", Agents: []TodoAgent{{MachineID: "server", SessionID: oldID}}})
	task := PlanTask{ReuseTodo: id, Continues: id, TodoID: id}
	_, err := e.s.takeTodoForTask(t.Context(), "plan_next", "m1", &task)
	mustDo(t, err)
	defer e.s.releaseTakenTodo(id)
	assertOneStopFor(t, e, oldID)
	if _, ok := findActiveLinkedAgent(todoNow(e.s, id), "server", oldID); !ok {
		t.Fatal("predecessor released before confirmation")
	}
	mustDo(t, e.s.linkPlanAgent(t.Context(), task, "server", "replacement", false))
	got := todoNow(e.s, id)
	next, ok := findActiveLinkedAgent(got, "server", "replacement")
	if !ok || len(got.Agents) != 2 || got.Agents[0].SessionID != oldID || got.Agents[0].ReleasedAt == nil {
		t.Fatalf("handoff links: %+v", got.Agents)
	}
	return id, next
}

func TestContinuesTakeClearsTheOrphanedAgyLink(t *testing.T) {
	e := newTodoEnv(t, nil)
	armStopAnswer(e, &rpc.Error{Message: fmt.Sprintf("invalid session id %q", goneAgySessionID)})
	id, next := takeAndReplace(t, e, goneAgySessionID)
	mustDo(t, e.s.releaseStoppedAgents(t.Context(), id, []TodoAgent{next}))
	stopped, err := e.s.reusableTodo(t.Context(), "m1", id, false)
	if err != nil || len(stopped) != 0 {
		t.Fatalf("expected reuse after the replacement finished: stopped=%+v err=%v", stopped, err)
	}
}

func TestContinuesTakeStopsALiveAgent(t *testing.T) {
	const liveID = "agent-live-hex-id"
	e := newTodoEnv(t, nil)
	e.sessions("server", proto.Session{SessionID: liveID, Status: proto.StatusWorking})
	takeAndReplace(t, e, liveID)
}

// Exercise task_plan with both the current node's typed not_found for a companion
// UUID and an older node's pane-specific invalid-session answer.
func continueOrphan(t *testing.T, sid string, answer *rpc.Error) {
	t.Helper()
	e := newThreadEnv(t, nil)
	armStopAnswer(e.todoEnv, answer)
	const id = "todo_orphan_plan"
	putTodo(e.s, Todo{ID: id, Title: "rework", Origin: "m1", Agents: []TodoAgent{{MachineID: "box", SessionID: sid}}})
	_, err := e.s.toolTaskPlan(t.Context(), "m1", continuesArgs(id))
	mustDo(t, err)
	old := waitForReplacementAgent(t, e, id, sid)
	if old.ReleasedAt == nil || old.DismissedAt != nil || todoCount(e.s) != 1 {
		t.Fatalf("expected the orphan in the same task's history: link=%+v count=%d", old, todoCount(e.s))
	}
	assertOneStopFor(t, e.todoEnv, sid)
}

func TestTaskPlanContinuesReleasesOrphanedCompanionUUID(t *testing.T) {
	const id = "agy-44444444-5555-6666-7777-888888888888"
	continueOrphan(t, id, &rpc.Error{Code: codeSessionNotFound, Message: fmt.Sprintf("session %q is not on this computer", id)})
}

func TestTaskPlanContinuesRestartsAfterOrphanedAgySession(t *testing.T) {
	continueOrphan(t, goneAgySessionID, &rpc.Error{Message: fmt.Sprintf("invalid session id %q", goneAgySessionID)})
}

// A node answer {stopped:false} with no error is the ordinary idempotent "not running any more" success:
// the link is released exactly as after a stopped:true.
func TestStopContinuedTaskAgentsAcceptsIdempotentStoppedFalse(t *testing.T) {
	e := newTodoEnv(t, nil)
	e.f.answerNode(deviceSessionStop, func(string, json.RawMessage) (any, error) {
		return map[string]any{"stopped": false}, nil
	})
	todo := Todo{ID: "todo_stopped_false", Agents: []TodoAgent{{MachineID: "server", SessionID: goneAgySessionID}}}

	stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todo)
	if err != nil {
		t.Fatalf("a nil-error stopped:false answer must release idempotently, got %v", err)
	}
	if len(stopped) != 1 {
		t.Fatalf("stopped agents = %d, want the one link", len(stopped))
	}
}

// The subtlest double-pane case: a STOPPED exact companion row names agy-<uuid>, while two live panes
// run the conversation under unaliased pane rows (the node omitted the alias on double attribution).
// Presence alone would say stopped and skip the RPC; for the uuid form the hub must still ask the node,
// and the node's hard agy_in_terminal answer keeps the takeover fail-closed rather than releasing live work.
func TestStopContinuedCompanionUUIDStoppedExactRowPlusLivePanesStaysHard(t *testing.T) {
	const companionID = "agy-66666666-7777-8888-9999-aaaaaaaaaaaa"
	e := newTodoEnv(t, nil)
	e.sessions("server",
		proto.Session{SessionID: companionID, Status: proto.StatusOffline},
		proto.Session{SessionID: "agy-w1-p1", Status: proto.StatusWorking},
		proto.Session{SessionID: "agy-w2-p2", Status: proto.StatusWorking},
	)
	armStopAnswer(e, &rpc.Error{Code: "agy_in_terminal", Message: "multiple terminal panes"})
	todo := Todo{ID: "todo_stopped_row_double_pane", Agents: []TodoAgent{{MachineID: "server", SessionID: companionID}}}

	stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todo)
	if err == nil {
		t.Fatal("a stopped exact row plus two live unaliased panes must not be released without the node's say-so")
	}
	if len(stopped) != 0 {
		t.Fatalf("stopped agents = %d, want none", len(stopped))
	}
	assertOneStopFor(t, e, companionID)
}

// Cross-to-do alias ownership: another open to-do owns the live pane row that aliases the companion uuid.
// Continuing the uuid-linked to-do must release only its own stale link and never stop the other to-do's pane.
func TestStopContinuedCompanionUUIDAliasOwnedByAnotherTodo(t *testing.T) {
	const (
		companionID = "agy-88888888-9999-aaaa-bbbb-cccccccccccc"
		paneID      = "agy-w3-p3"
	)
	e := newTodoEnv(t, nil)
	row := proto.Session{SessionID: paneID, Status: proto.StatusWorking}
	row.SetAliases([]string{companionID})
	e.sessions("server", row)

	other := Todo{ID: "todo_owner_b", Agents: []TodoAgent{{MachineID: "server", SessionID: paneID}}}
	putTodo(e.s, other)
	todoA := Todo{
		ID:     "todo_uuid_a",
		Agents: []TodoAgent{{MachineID: "server", SessionID: companionID}},
	}
	putTodo(e.s, todoA)

	stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todoA)
	if err != nil {
		t.Fatalf("an alias owned by another to-do releases only this link without a stop, got %v", err)
	}
	if len(stopped) != 1 || stopped[0].SessionID != companionID {
		t.Fatalf("stopped = %+v, want only A's uuid link returned for release", stopped)
	}
	if ids := stopCallIDs(e); len(ids) != 0 {
		t.Fatalf("the other to-do's pane must not be stopped, stop targets=%v", ids)
	}
}

// Review P2: the legacy empty-code "invalid session id" forgiveness is AGY-pane/worker-only. Another
// non-hex otherSession row such as opencode's omp-w1-p2 must stay fail-closed even with the exact text.
func TestStopContinuedTaskAgentsDoesNotForgiveLegacyTextForNonAgyRow(t *testing.T) {
	const ompID = "omp-w1-p2"

	// Classifier-level pin: typed not_found is still accepted for the non-agy id, legacy text is not.
	legacy := &rpc.Error{Message: fmt.Sprintf("invalid session id %q", ompID)}
	if stopErrSaysSessionGone(legacy, ompID) {
		t.Fatal("legacy invalid-id text must not be forgiven for a non-agy otherSession id")
	}
	if !stopErrSaysSessionGone(&rpc.Error{Code: codeSessionNotFound, Message: "gone"}, ompID) {
		t.Fatal("typed not_found must remain authoritative for every id form")
	}
	if !legacyAgyPaneID(goneAgySessionID) || legacyAgyPaneID("agy-11111111-2222-3333-4444-555555555555") || legacyAgyPaneID(ompID) {
		t.Fatal("legacyAgyPaneID must accept a short agy pane id and reject companion uuid / non-agy ids")
	}

	// End-to-end through stopContinuedTaskAgents: exact legacy text for omp-w1-p2 is a hard error,
	// nothing is released, and the stop was attempted with the right target.
	e := newTodoEnv(t, nil)
	armStopAnswer(e, legacy)
	todo := Todo{ID: "todo_omp_legacy", Agents: []TodoAgent{{MachineID: "server", SessionID: ompID}}}

	stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todo)
	if err == nil || !strings.Contains(err.Error(), "cannot stop agent") {
		t.Fatalf("omp legacy text must stay a hard cannot-stop error, got %v", err)
	}
	if len(stopped) != 0 {
		t.Fatalf("stopped agents = %d, want none for a non-agy legacy id", len(stopped))
	}
	assertOneStopFor(t, e, ompID)
}
