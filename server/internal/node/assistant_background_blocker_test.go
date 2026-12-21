//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type busyRefusalPayload struct {
	Delivered            string                         `json:"delivered"`
	Reason               assistantwire.BusyReason       `json:"reason"`
	BackgroundTasks      []proto.BlockingBackgroundTask `json:"background_tasks"`
	BackgroundTasksCount int                            `json:"background_tasks_count"`
}

func decodeBusyRefusal(t *testing.T, err error) (*rpc.Error, busyRefusalPayload) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want *rpc.Error", err)
	}
	if re.Code != assistantwire.CodeConversationBusy {
		t.Fatalf("code = %q, want %q", re.Code, assistantwire.CodeConversationBusy)
	}
	var payload busyRefusalPayload
	if err := json.Unmarshal(re.Data, &payload); err != nil {
		t.Fatalf("unmarshal refusal data %s: %v", re.Data, err)
	}
	if payload.Delivered != deliveredNone {
		t.Fatalf("delivered = %q, want %q", payload.Delivered, deliveredNone)
	}
	return re, payload
}

func TestBusyRefusalDistinguishesBackgroundTasksTurnAndCompacting(t *testing.T) {
	started := time.Now().UTC().Add(-15 * time.Minute).Truncate(time.Second)
	longDesc := strings.Repeat("build-step-", 12) + "tail"

	t.Run("background_tasks_only", func(t *testing.T) {
		p := &assistantProc{
			tasks: []string{longDesc, "tail server logs"},
			taskDetails: []assistantBackgroundTask{
				{ID: "t1", Kind: proto.BackgroundTaskKindShell, Description: longDesc, StartedAt: started},
				{ID: "t2", Kind: proto.BackgroundTaskKindMonitor, Description: "tail server logs", StartedAt: started.Add(5 * time.Minute)},
			},
			tasksObserved: true,
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			ctx := i18n.With(context.Background(), lang)
			re, payload := decodeBusyRefusal(t, p.busyRefusal(ctx, "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks"))
			if payload.Reason != assistantwire.BusyReasonBackgroundTasks {
				t.Fatalf("lang=%s reason=%q, want %q", lang, payload.Reason, assistantwire.BusyReasonBackgroundTasks)
			}
			if payload.BackgroundTasksCount != 2 || len(payload.BackgroundTasks) != 2 {
				t.Fatalf("lang=%s tasks=%+v count=%d, want 2", lang, payload.BackgroundTasks, payload.BackgroundTasksCount)
			}
			if utf8.RuneCountInString(payload.BackgroundTasks[0].Description) > maxBlockingTaskDescRunes {
				t.Fatalf("description not truncated: len=%d %q", utf8.RuneCountInString(payload.BackgroundTasks[0].Description), payload.BackgroundTasks[0].Description)
			}
			if !strings.HasSuffix(payload.BackgroundTasks[0].Description, "…") {
				t.Fatalf("truncated description missing ellipsis: %q", payload.BackgroundTasks[0].Description)
			}
			if !payload.BackgroundTasks[0].StartedAt.Equal(started) {
				t.Fatalf("started_at = %v, want %v", payload.BackgroundTasks[0].StartedAt, started)
			}
			if !strings.Contains(re.Message, "tail server logs") || !strings.Contains(re.Message, "2") {
				t.Fatalf("lang=%s message %q should name task count and descriptions", lang, re.Message)
			}
		}
	})

	t.Run("turn_running_overrides_background_tasks", func(t *testing.T) {
		p := &assistantProc{
			busy:  true,
			tasks: []string{"tail server logs"},
		}
		re, payload := decodeBusyRefusal(t, p.busyRefusal(i18n.With(context.Background(), i18n.En), "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks"))
		if payload.Reason != assistantwire.BusyReasonTurn {
			t.Fatalf("reason = %q, want %q", payload.Reason, assistantwire.BusyReasonTurn)
		}
		if len(payload.BackgroundTasks) != 0 || payload.BackgroundTasksCount != 0 {
			t.Fatalf("turn-running refusal should not report background_tasks: %+v", payload)
		}
		if want := i18n.T(i18n.En, "rpc-errors.assistant_categories_busy"); re.Message != want {
			t.Fatalf("message = %q, want %q", re.Message, want)
		}
	})

	t.Run("compacting_only", func(t *testing.T) {
		p := &assistantProc{
			compacting: true,
			tasks:      []string{"tail server logs"},
		}
		_, payload := decodeBusyRefusal(t, p.busyRefusal(i18n.With(context.Background(), i18n.En), "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks"))
		if payload.Reason != assistantwire.BusyReasonCompacting {
			t.Fatalf("reason = %q, want %q", payload.Reason, assistantwire.BusyReasonCompacting)
		}
		if len(payload.BackgroundTasks) != 0 {
			t.Fatalf("compacting refusal should not report background_tasks: %+v", payload)
		}
	})
}

func TestCategoriesStaleBackgroundTaskRefusalLiveVisibilityAndStopAndSend(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	f := cliTest(t)
	ctx := i18n.With(context.Background(), i18n.En)
	cwd := prepareCategoriesDir(t, f.n, ".persona/assistant", []string{})

	id, err := f.n.assistantSend(ctx, "", cwd, "claude", "turn 1", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p1 := f.proc(id)
	if p1 == nil {
		t.Fatal("expected live resident process")
	}

	started := time.Now().UTC().Add(-12 * time.Minute).Truncate(time.Second)
	rawTasks, err := json.Marshal([]map[string]any{
		{"task_id": "bg-1", "task_type": "shell", "description": "long-running integration suite", "started_at": started.Format(time.RFC3339Nano)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p1.recordBackgroundTasksChanged(rawTasks); err != nil {
		t.Fatal(err)
	}
	p1.mu.Lock()
	p1.written = nil
	p1.mu.Unlock()

	// The session snapshot published by the node must include the live background task so the
	// conversation never looks plainly idle to hub/clients while the task runs.
	var sawBG bool
	for _, s := range f.n.assistantSessions() {
		if s.SessionID == id {
			if len(s.Background) == 1 && s.Background[0].Description == "long-running integration suite" && s.Background[0].StartedAt.Equal(started) {
				sawBG = true
			}
		}
	}
	if !sawBG {
		t.Fatalf("assistantSessions() did not include live background task: %+v", f.n.assistantSessions())
	}

	// Promote PERSONA_CATEGORIES: send must be refused with reason="background_tasks" and keep p1 alive (#13246).
	sensitive := []string{"finance"}
	f.n.setSessionCategories(id, &sensitive, false)
	_, err = f.n.assistantSend(ctx, id, cwd, "claude", "blocked message", nil, "", "", cliExec())
	re, payload := decodeBusyRefusal(t, err)
	if payload.Reason != assistantwire.BusyReasonBackgroundTasks || payload.BackgroundTasksCount != 1 || len(payload.BackgroundTasks) != 1 {
		t.Fatalf("unexpected refusal payload: %+v", payload)
	}
	if payload.BackgroundTasks[0].Description != "long-running integration suite" || !payload.BackgroundTasks[0].StartedAt.Equal(started) {
		t.Fatalf("unexpected task detail: %+v", payload.BackgroundTasks[0])
	}
	if !strings.Contains(re.Message, "long-running integration suite") {
		t.Fatalf("refusal message %q missing task description", re.Message)
	}
	if f.proc(id) != p1 {
		t.Fatal("refusal must leave live background process running (#13246)")
	}

	// Explicit owner action: stop background tasks and send with stopped-tasks notice.
	stopped, err := f.n.assistantStopBackgroundTasks(ctx, id)
	if err != nil {
		t.Fatalf("assistantStopBackgroundTasks: %v", err)
	}
	if len(stopped) != 1 || stopped[0] != "long-running integration suite" {
		t.Fatalf("stopped = %v, want [long-running integration suite]", stopped)
	}
	if f.proc(id) != nil {
		t.Fatal("expected old process detached after stopping background tasks")
	}

	sendCtx := withStoppedBackgroundTasks(ctx, stopped)
	if _, err := f.n.assistantSend(sendCtx, id, cwd, "claude", "proceed after stop", nil, "", "", cliExec()); err != nil {
		t.Fatalf("assistantSend after stop: %v", err)
	}
	f.idle(t, id)
	p2 := f.proc(id)
	if p2 == nil || p2 == p1 {
		t.Fatalf("expected fresh process with updated categories; p1=%p p2=%v", p1, p2)
	}
	if val, ok := envCategories(p2.cmd.Env); !ok || val != "finance" {
		t.Fatalf("recycled process categories = (%v, %q), want (true, finance)", ok, val)
	}
	stdin := f.file("stdin.jsonl")
	if !strings.Contains(stdin, "The owner chose to stop background tasks before sending the message below") ||
		!strings.Contains(stdin, "long-running integration suite") ||
		!strings.Contains(stdin, "proceed after stop") {
		t.Fatalf("stdin missing stopped-tasks notice or user message: %s", stdin)
	}
}

func TestStopBackgroundTasksRefusesActiveTurnAndCompaction(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	f := cliTest(t)
	ctx := i18n.With(context.Background(), i18n.En)
	cwd := prepareCategoriesDir(t, f.n, ".persona/assistant", []string{})

	id, err := f.n.assistantSend(ctx, "", cwd, "claude", "turn 1", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p := f.proc(id)

	p.mu.Lock()
	p.busy = true
	p.tasks = []string{"bg task"}
	p.mu.Unlock()
	if _, err := f.n.assistantStopBackgroundTasks(ctx, id); err == nil {
		t.Fatal("expected stop to refuse while foreground turn is active")
	} else {
		_, payload := decodeBusyRefusal(t, err)
		if payload.Reason != assistantwire.BusyReasonTurn {
			t.Fatalf("reason = %q, want %q", payload.Reason, assistantwire.BusyReasonTurn)
		}
	}
	if f.proc(id) != p {
		t.Fatal("active turn process must stay untouched")
	}

	p.mu.Lock()
	p.busy = false
	p.compacting = true
	p.mu.Unlock()
	if _, err := f.n.assistantStopBackgroundTasks(ctx, id); err == nil {
		t.Fatal("expected stop to refuse while compaction is active")
	} else {
		_, payload := decodeBusyRefusal(t, err)
		if payload.Reason != assistantwire.BusyReasonCompacting {
			t.Fatalf("reason = %q, want %q", payload.Reason, assistantwire.BusyReasonCompacting)
		}
	}
	if f.proc(id) != p {
		t.Fatal("compacting process must stay untouched")
	}
}

func TestSameRoleSupervisionPolicyRevisionDeliversAndRecyclesWhileRealRoleChangeRefuses(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	f := cliTest(t)
	ctx := i18n.With(context.Background(), i18n.En)
	cwd := prepareCategoriesDir(t, f.n, ".persona/assistant", []string{})

	policyV1 := "Supervision policy v1"
	policyV2 := "Supervision policy v2 (hub upgrade prose revision)"
	sidePolicy := "Side supervisor policy"
	roleMain := assistantwire.SupervisionRoleMain
	roleSide := assistantwire.SupervisionRoleSide

	execV1 := cliExec().withSupervision(&policyV1).withSupervisionRole(&roleMain)
	id, err := f.n.assistantSend(ctx, "", cwd, "claude", "initial", nil, "", "", execV1)
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p1 := f.proc(id)

	// Simulate an idle conversation with a running background task.
	p1.mu.Lock()
	p1.tasks = []string{"watch deployment"}
	p1.tasksObserved = true
	p1.written = nil
	p1.mu.Unlock()

	// Real role change (main -> side) MUST still be refused with reason="background_tasks".
	execSide := cliExec().withSupervision(&sidePolicy).withSupervisionRole(&roleSide)
	if _, err := f.n.assistantSend(ctx, id, cwd, "claude", "role change", nil, "", "", execSide); err == nil {
		t.Fatal("expected real role change to be refused while background task runs")
	} else {
		_, payload := decodeBusyRefusal(t, err)
		if payload.Reason != assistantwire.BusyReasonBackgroundTasks {
			t.Fatalf("real role change reason = %q, want %q", payload.Reason, assistantwire.BusyReasonBackgroundTasks)
		}
	}
	if f.proc(id) != p1 {
		t.Fatal("real role change must not kill live process")
	}

	// Same-role policy prose revision (main -> main, v1 -> v2) MUST deliver into p1 and arm p1.retire!
	execV2 := cliExec().withSupervision(&policyV2).withSupervisionRole(&roleMain)
	if _, err := f.n.assistantSend(ctx, id, cwd, "claude", "same role revision", nil, "", "", execV2); err != nil {
		t.Fatalf("same-role supervision policy revision refused while background task runs: %v", err)
	}
	f.idle(t, id)
	if f.proc(id) != p1 {
		t.Fatal("same-role revision must deliver into existing process without killing background task")
	}
	p1.mu.Lock()
	retireArmed := p1.retire
	p1.mu.Unlock()
	if !retireArmed || !p1.retiring.Load() {
		t.Fatalf("expected p1.retire armed for settle recycle (retire=%v retiring=%v)", retireArmed, p1.retiring.Load())
	}

	// Once background tasks clear and p1 settles, roundSettled retires p1 so the next send runs on v2.
	if _, _, err := p1.recordBackgroundTasksChanged(json.RawMessage(`[]`)); err != nil {
		t.Fatal(err)
	}
	p1.mu.Lock()
	p1.written = nil
	p1.mu.Unlock()
	f.n.settleSoon(p1)
	cliWait(t, "retiring process recycled once background task ends", func() bool {
		return f.proc(id) == nil
	})

	if _, err := f.n.assistantSend(ctx, id, cwd, "claude", "after recycle", nil, "", "", execV2); err != nil {
		t.Fatalf("post-recycle send: %v", err)
	}
	f.idle(t, id)
	p2 := f.proc(id)
	if p2 == nil || p2 == p1 || p2.model.SupervisionInstructions != policyV2 || p2.model.SupervisionRole != roleMain {
		t.Fatalf("expected fresh process on policy v2 / main; p2=%v model=%+v", p2, p2.model)
	}
}

// An Antigravity message that cannot join the request its background work holds open (#32474): the node words the
// runtime's refusal with the row's background tasks as for Claude, sends the owner's Stop background tasks and send as
// a stop-flagged Send now, and never stops a running turn that way.
func TestAgyBackgroundRefusalAndStop(t *testing.T) {
	const convRow = "agy-" + agyTestID
	n, _ := runtimeNode(t)
	host := dialAgyCompanionForStoppedTest(t, n, convRow, time.Now())
	list := func(status string) {
		bg := []map[string]any{{"id": "task-1", "kind": "shell", "command": "make check", "started_at": time.Now().UTC().Format(time.RFC3339)}}
		if err := host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": convRow, "cwd": n.home, "status": status, "background": bg}}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "row "+status, func() bool {
			row, _, ok := n.runtimes.rowOf(convRow)
			return ok && row.Status == status && len(row.Background) == 1
		})
	}
	list(proto.StatusDone)
	setRuntimeAnswer(host, func(string, json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: "busy", Message: "Antigravity session is busy", Data: json.RawMessage(`{"delivered":"none","reason":"background_tasks","retryable":true}`)}
	})
	_, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": convRow})
	if re, p := decodeBusyRefusal(t, err); p.Reason != assistantwire.BusyReasonBackgroundTasks || p.BackgroundTasksCount != 1 || p.BackgroundTasks[0].Description != "make check" || !strings.Contains(re.Message, "make check") {
		t.Fatalf("refusal %q %+v, want the background task named", re.Message, p)
	}
	setRuntimeAnswer(host, nil)
	if stopped, err := n.assistantStopBackgroundTasks(context.Background(), convRow); err != nil || len(stopped) != 1 || stopped[0] != "make check" {
		t.Fatalf("stop = %q, %v", stopped, err)
	}
	if sends := host.got("session.queue.send_now"); len(sends) != 2 || strings.Contains(string(sends[0]), `"stop_background":true`) || !strings.Contains(string(sends[1]), `"stop_background":true`) {
		t.Fatalf("send_now calls = %s", sends)
	}
	list(proto.StatusWorking)
	_, err = n.assistantStopBackgroundTasks(context.Background(), convRow)
	if _, p := decodeBusyRefusal(t, err); p.Reason != assistantwire.BusyReasonTurn || len(host.got("session.queue.send_now")) != 2 {
		t.Fatalf("stop during a turn = %+v", p)
	}
}
