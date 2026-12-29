//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistant/task/background"
	"github.com/nwverse/persona/server/internal/assistant/task/background/backgroundtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func setRoundSupervisor(t *testing.T, s *Service, machine string) {
	t.Helper()
	at := time.Now().Add(-time.Hour).UTC()
	setSettings(t, s, func(v *Settings) {
		v.MachineID, v.Main = "server", "conv1"
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID, v.BackgroundSupervisorAt = "bg1", machine, &at
	})
}

// Only manager-attested forks inherit the supervisor's tools, even across restarts and machine changes.
func TestBackgroundForkedRoundInheritsAuthAndSupervisionTools(t *testing.T) {
	s, d, f, _ := privacyService(t)
	st := &memStore{}
	s.setStore(func() Store { return st })
	ctx := t.Context()
	setRoundSupervisor(t, s, "other")
	todo := Todo{
		ID: "todo-fork-1", Title: "Investigate flaky check", Origin: "conv1",
		Agents:      []TodoAgent{{MachineID: "twin", SessionID: "agent1"}},
		Supervision: &Supervision{Supervisor: "conv1", State: "running", DoneWhen: []string{"Root cause documented"}},
	}
	requireSupervisionOK(t, s.ensureTodosLoaded(ctx))
	putTodo(s, todo)
	f.setSessions("twin", proto.Session{MachineID: "twin", SessionID: "agent1", Agent: "claude", Status: proto.StatusDone})
	const forkFromRelay = "bg1-round-fork-1"
	f.setSessions("other")
	f.mu.Lock()
	f.known["bg1"] = true
	f.assistantAnswer = func(a map[string]any) map[string]any {
		return map[string]any{"session_id": forkFromRelay, "context": "fresh"}
	}
	f.mu.Unlock()
	requireSupervisionOK(t, s.deliverRelay(ctx, "other", "bg1", relayMsg{
		From: superviseTool, Tool: superviseTool, Text: prompts.SuperviseRoundMarker + "\n📋 督办：检查任务", At: time.Now().UTC(),
	}))
	d.setSessions("other", []proto.Session{
		{SessionID: "bg1", MachineID: "other", Cwd: "/home/u/.persona/assistant", Status: proto.StatusIdle},
		{SessionID: forkFromRelay, MachineID: "other", Cwd: "/code/example", Status: proto.StatusWorking},
		{SessionID: "spoofed-parent-other", MachineID: "other", ParentSessionID: "bg1", Cwd: "/code/example", Status: proto.StatusWorking},
		{SessionID: "spoofed-root-other", MachineID: "other", RootSessionID: "bg1", Cwd: "/code/example", Status: proto.StatusWorking},
		{SessionID: "unrelated-agent-other", MachineID: "other", Cwd: "/code/example", Status: proto.StatusWorking},
		{SessionID: "unrelated-asst-dir-other", MachineID: "other", Cwd: "/home/u/.persona/assistant", Status: proto.StatusWorking},
		{SessionID: "bg1-pane-spoof", MachineID: "other", ParentSessionID: "bg1", Cwd: "/home/u/.persona/assistant", PaneID: "pane-1", Status: proto.StatusWorking},
	})
	d.setSessions("server", []proto.Session{
		{SessionID: "spoofed-parent-server", MachineID: "server", ParentSessionID: "bg1", Cwd: "/code/example", Status: proto.StatusWorking},
		{SessionID: "spoofed-root-server", MachineID: "server", RootSessionID: "bg1", Cwd: "/code/example", Status: proto.StatusWorking},
	})
	d.setSessions("work", []proto.Session{{SessionID: forkFromRelay, MachineID: "work", ParentSessionID: "bg1", Cwd: "/code/example", Status: proto.StatusWorking}})
	s.setSessions("other", append([]proto.Session(nil), d.machines["other"].sessions...))
	s.setSessions("server", append([]proto.Session(nil), d.machines["server"].sessions...))

	for _, sid := range []string{"bg1", forkFromRelay} {
		t.Run("authorized/"+sid, func(t *testing.T) {
			failSupervisionIf(t, !s.assistantCaller(ctx, "other", sid), "assistantCaller(other, %s) = false, want true", sid)
			failSupervisionIf(t, !s.assistantDiscovery(ctx, "other", sid), "assistantDiscovery(other, %s) = false, want true", sid)
			out := privacyRequest(t, s, "other", "mcp.tools", map[string]any{"session_id": sid, "assistant": true, "tool_set": toolSetSupervise})
			names := guardNamesOf(out.(map[string]any)["tools"].([]proto.Tool))
			for _, want := range []string{"task_review", "agent_send", "supervision_finish", "notify_user", "todo_get"} {
				failSupervisionIf(t, !slices.Contains(names, want), "supervise tool list for %s missing %q: %v", sid, want, names)
			}
			for _, unwanted := range []string{"report_to_supervisor", "todo_decisions", "todo_decision_add", "todo_bind_thread"} {
				failSupervisionIf(t, slices.Contains(names, unwanted), "supervise tool list for %s downgraded to ordinary agent tool %q: %v", sid, unwanted, names)
			}
		})
	}

	// Restart recovery: wiping in-memory fork state reloads the persisted manager-attested record from store.
	backgroundtest.Look(&s.background).ResetForks()
	base, ok := s.backgroundForkBase(ctx, "other", forkFromRelay)
	failSupervisionIf(t, !ok || base != "bg1", "after restart: fork base = %q, ok=%v", base, ok)
	failSupervisionIf(t, !s.assistantCaller(ctx, "other", forkFromRelay), "after simulated restart, assistantCaller(other, %s) = false, want true", forkFromRelay)

	// A machine match or a parent/root link alone grants no supervisor privileges.
	for machine, sessions := range map[string][]string{
		"other":  {"unrelated-agent-other", "unrelated-asst-dir-other", "unknown-session-on-other", "", "bg1-pane-spoof", "spoofed-parent-other", "spoofed-root-other"},
		"server": {"spoofed-parent-server", "spoofed-root-server"},
		"work":   {forkFromRelay},
	} {
		for _, sid := range sessions {
			t.Run("denied/"+machine+"/"+sid, func(t *testing.T) {
				failSupervisionIf(t, s.assistantCaller(ctx, machine, sid), "unexpected assistant caller: %s", sid)
				if sid != "" {
					_, recognized := s.backgroundForkBase(ctx, machine, sid)
					failSupervisionIf(t, recognized && machine != "work", "unexpected fork: %s", sid)
					res := privacyCall(t, s, machine, sid, "todo_list", true)
					failSupervisionIf(t, !res.IsError, "unexpected mcp.call success: %+v", res)
				}
			})
		}
	}

	call := func(name string, args map[string]any) proto.ToolResult {
		t.Helper()
		params := map[string]any{"session_id": forkFromRelay, "assistant": true, "name": name, "args": args}
		res := privacyRequest(t, s, "other", "mcp.call", params).(proto.ToolResult)
		failSupervisionIf(t, res.IsError, "%s from fork failed: %+v", name, res)
		return res
	}
	finish := call("supervision_finish", map[string]any{"visibility": "silent", "summary": "Round finished"})
	failSupervisionIf(t, len(finish.Content) == 0 || !strings.Contains(finish.Content[0].Text, `"level":"triage"`), "unexpected finish: %+v", finish)

	// The fork inherits the base's delivered legacy notice (#5732).
	s.rememberLegacyBackground("bg1", []superviseSignal{{Todo: todo.ID, Kind: sigReview, To: "bg1"}})
	call("task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "Verified", "checks": completeReviewChecks(todoNow(s, todo.ID))})
	done := todoNow(s, todo.ID)
	failSupervisionIf(t, done.DoneAt == nil, "fork failed to accept todo: %+v", done)
}

// Hide attested forks while keeping ordinary parent/root-linked agents visible.
func TestBackgroundForkedRoundsExcludedFromAgentsList(t *testing.T) {
	s, d, f, _ := privacyService(t)
	ctx := t.Context()
	setRoundSupervisor(t, s, "server")
	s.registerBackgroundRoundFork(ctx, "server", "bg1-fork-a", "bg1")
	now := time.Now()
	list := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Cwd: "/home/u/.persona/assistant", Status: proto.StatusIdle, Assistant: true, UpdatedAt: now},
		{SessionID: "bg1", MachineID: "server", Cwd: "/home/u/.persona/assistant", Status: proto.StatusIdle, Assistant: true, UpdatedAt: now},
		{SessionID: "bg1-fork-a", MachineID: "server", Cwd: "/code/example", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now},
		{SessionID: "agent-parent-linked", MachineID: "server", ParentSessionID: "bg1", Cwd: "/code/example", Status: proto.StatusWorking, State: proto.StateWorking, Title: "Parent Linked Agent", UpdatedAt: now},
		{SessionID: "agent-root-linked", MachineID: "server", RootSessionID: "bg1", Cwd: "/code/example", Status: proto.StatusWorking, State: proto.StateWorking, Title: "Root Linked Agent", UpdatedAt: now},
		{SessionID: "agent-real", MachineID: "server", Cwd: "/code/app", Status: proto.StatusWorking, State: proto.StateWorking, Title: "Real Agent", UpdatedAt: now},
	}
	d.setSessions("server", list)
	f.setSessions("server", list...)
	s.setSessions("server", list)

	byID := map[string]proto.Session{}
	for _, row := range s.publishList("server") {
		byID[row.SessionID] = row
	}
	_, leaked := byID["bg1-fork-a"]
	failSupervisionIf(t, leaked, "publishList leaked verified fork")
	for _, kept := range []string{"conv1", "bg1", "agent-real", "agent-parent-linked", "agent-root-linked"} {
		_, ok := byID[kept]
		failSupervisionIf(t, !ok, "publishList dropped %q", kept)
	}
	for _, id := range []string{"agent-parent-linked", "agent-root-linked"} {
		_, fork := s.backgroundForkBase(ctx, "server", id)
		failSupervisionIf(t, fork || byID[id].Assistant, "ordinary agent %q promoted to fork or assistant", id)
		row, ok := s.decoratedSession("server", id)
		failSupervisionIf(t, !ok || row.Assistant, "decoratedSession(%q) = (ok=%v, Assistant=%v)", id, ok, row.Assistant)
	}
	out, err := runJSON(t, s, "conv1", "agents_list", map[string]any{})
	requireSupervisionOK(t, err)
	failSupervisionIf(t, strings.Contains(out, "bg1-fork-a"), "agents_list leaked verified forked round bg1-fork-a:\n%s", out)
	failSupervisionIf(t, !strings.Contains(out, "agent-real"), "agents_list missing real agent:\n%s", out)
}

// Advance the stop timestamp each step to give checkedAllStopped a fresh valid signal key.
func setupAllStoppedBackground(t *testing.T) (*Service, *fakeHub, Todo, string, func(step int) superviseSignal) {
	t.Helper()
	s, f, todo, _ := newRoundService(t)
	presenceTimes(t, 0, 0)
	ownerTurnTimes(t, 0, 0)
	bg := withBackgroundBG1(t, s, f)
	todo = todoNow(s, todo.ID)
	todo.Supervision.ExpectMinutes = 1440
	putTodo(s, todo)
	baseStop := time.Now().Add(-superviseAllStoppedAfter - 10*time.Minute)
	nextSignal := func(step int) superviseSignal {
		t.Helper()
		stoppedAt := baseStop.Add(time.Duration(step) * time.Minute)
		agent := proto.Session{MachineID: "box", SessionID: "s1", Status: proto.StatusDone, State: proto.StateUnread, StateSince: stoppedAt,
			UpdatedAt: stoppedAt, LastText: "Stopped waiting for review"}
		f.setSessions("box", agent)
		g, ok := allStoppedSignal(todoNow(s, todo.ID), nil, []proto.Session{agent}, time.Now())
		failSupervisionIf(t, !ok, "step %d: fixture did not produce all_stopped signal", step)
		return g
	}
	return s, f, todo, bg, nextSignal
}

// backoffState is a backoff as a test compares it. For global authorization the reason is the denied tool.
type backoffState struct {
	noOps, trips int
	trippedUntil time.Time
	reason       string
	alerted      bool
}

func backgroundBackoffs(s *Service, id string) (auth, task backoffState) {
	look := backgroundtest.Look(&s.background)
	auth.trips, auth.trippedUntil, auth.reason, auth.alerted = look.Auth()
	task.noOps, task.trips, task.trippedUntil, task.reason, task.alerted = look.Task(id)
	return auth, task
}

func TestBackgroundBreakerTripsOnAssistantDeniedAndFallsBackOnce(t *testing.T) {
	for order, trips := range map[string]int{"reset-first": 1, "denial-first": 2} {
		for _, session := range []string{"bg1", "verified-fork"} {
			t.Run("AuthTaskReset/"+order+"/"+session, func(t *testing.T) {
				s, f, todo, bg, next := setupAllStoppedBackground(t)
				ctx := t.Context()
				s.registerBackgroundRoundFork(ctx, "server", "verified-fork", bg)
				wakeRound(s, next(1))
				failSupervisionIf(t, f.sentTo(bg) != 1, "first wake: bg=%d", f.sentTo(bg))
				s.noteAssistantDenied(ctx, "server", "unrelated-headless-agent", "task_review")
				auth, _ := backgroundBackoffs(s, todo.ID)
				failSupervisionIf(t, auth != (backoffState{}), "unrelated session tripped breaker: %+v", auth)
				resume := pauseBackgroundProgress(t, s, finishCall(session, "silent"))
				look := backgroundtest.Look(&s.background)
				look.SetTask(todo.ID, 0, 1, time.Time{}, "repeated_noop", false)
				if order == "reset-first" {
					s.resetBackgroundBreakerForTodo(todo.ID)
				}
				s.noteAssistantDenied(ctx, "server", "verified-fork", "task_review")
				want, _ := backgroundBackoffs(s, todo.ID)
				resume()
				auth, task := backgroundBackoffs(s, todo.ID)
				failSupervisionIf(t, auth != want || auth.trips != 1 || auth.trippedUntil.IsZero() || auth.alerted || auth.reason != "task_review", "lost denial: %+v", auth)
				want.reason, want.trips = "assistant_denied", trips
				failSupervisionIf(t, task != want, "task backoff: %+v, want %+v", task, want)
				checkBackgroundRound(t, s, todo.ID, 1, false, 0)
				if order == "denial-first" {
					want.alerted = true
					look.SetTask(todo.ID, task.noOps, task.trips, task.trippedUntil, task.reason, true)
					s.resetBackgroundBreakerForTodo(todo.ID)
				}
				_, before := backgroundBackoffs(s, todo.ID)
				checkSupervisionIf(t, before != want, "review reset: %+v, want %+v", before, want)
				s.backgroundRoundTurnEnded(ctx, bg, want.trippedUntil.Add(time.Minute-background.BreakerBase))
				_, after := backgroundBackoffs(s, todo.ID)
				want.noOps++
				failSupervisionIf(t, after != want, "settlement: %+v, want %+v", after, want)
				checkBreakerFallback(t, s, f, bg, next, 1, "assistant_denied", "task_review")
			})
		}
	}
}

func checkBreakerFallback(t *testing.T, s *Service, f *fakeHub, bg string, next func(int) superviseSignal, wakes int, reason, detail string) {
	t.Helper()
	wakeRound(s, next(wakes+1))
	mainSends := assistantSendsTo(f, "conv1")
	failSupervisionIf(t, f.sentTo(bg) != wakes || len(mainSends) != 1, "fallback: bg=%d main=%d", f.sentTo(bg), len(mainSends))
	text, _ := mainSends[0]["text"].(string)
	failSupervisionIf(t, !strings.Contains(text, reason) || !strings.Contains(text, detail), "fallback: %s", text)
	wakeRound(s, next(wakes+2))
	failSupervisionIf(t, f.sentTo(bg) != wakes || f.sentTo("conv1") != 1, "unexpected wake during backoff")
}

func checkBackgroundRound(t *testing.T, s *Service, id string, seq uint64, progressed bool, noOps int) {
	t.Helper()
	gotSeq, gotProgressed := backgroundtest.Look(&s.background).Round()
	_, task := backgroundBackoffs(s, id)
	checkSupervisionIf(t, gotSeq != seq || gotProgressed != progressed || task.noOps != noOps, "round=%d progressed=%v noOps=%d, want %d %v %d", gotSeq, gotProgressed, task.noOps, seq, progressed, noOps)
}

func finishCall(session, visibility string) ToolCall {
	args := mustJSON(map[string]string{"visibility": visibility, "summary": "Checked."})
	return ToolCall{MachineID: "server", SessionID: session, Name: "supervision_finish", Arguments: args}
}

// Pause a real result between tool completion and the breaker's locked write.
func pauseBackgroundProgress(t *testing.T, s *Service, call ToolCall) func() {
	t.Helper()
	ctx := t.Context()
	returned, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() {
		close(release)
		<-done
	})
	t.Cleanup(resume)
	go func() {
		defer close(done)
		result, err := s.runWithBackgroundProgress(ctx, call, func() (string, error) {
			res, err := s.runTool(ctx, call.MachineID, call.SessionID, call.Name, call.Arguments)
			close(returned)
			<-release
			return res, err
		})
		checkSupervisionIf(t, err != nil || !supervisepure.BackgroundToolProgress(call.Name, result), "%s receipt: %s, err=%v", call.Name, result, err)
	}()
	<-returned
	return resume
}

func TestBackgroundBreakerIdleEpoch(t *testing.T) {
	for _, caller := range []string{"bg1", "verified-fork"} {
		t.Run("IdleAuthOrder/"+caller, func(t *testing.T) {
			s, f, todo, bg, next := setupAllStoppedBackground(t)
			ctx := t.Context()
			s.registerBackgroundRoundFork(ctx, "server", "verified-fork", bg)
			s.rememberLegacyBackground(bg, []superviseSignal{{Todo: todo.ID, Kind: sigReview, To: bg}})
			args := reviewRaw(t, todo.ID, map[string]any{"change": "Clarify the scope", "why": "Record the criteria"})
			call := ToolCall{MachineID: "server", SessionID: bg, Name: "task_scope", Arguments: args}
			resume := pauseBackgroundProgress(t, s, call)
			wakeRound(s, next(1))
			s.backgroundRoundTurnEnded(ctx, bg, time.Now())
			checkBackgroundRound(t, s, todo.ID, 0, false, 1)
			resume()
			checkBackgroundRound(t, s, todo.ID, 0, false, 1)
			resume = pauseBackgroundProgress(t, s, call)
			s.noteAssistantDenied(ctx, "server", caller, "task_review")
			want, _ := backgroundBackoffs(s, todo.ID)
			resume()
			checkBackgroundRound(t, s, todo.ID, 0, false, 0)
			auth, _ := backgroundBackoffs(s, todo.ID)
			failSupervisionIf(t, auth != want || auth.trips != 1 || auth.trippedUntil.IsZero() || auth.alerted || auth.reason != "task_review", "idle denial: %+v, want %+v", auth, want)
			checkBreakerFallback(t, s, f, bg, next, 1, "assistant_denied", "task_review")
			want.alerted = true
			resume = pauseBackgroundProgress(t, s, call)
			s.noteAssistantDenied(ctx, "server", caller, "agent_send")
			resume()
			auth, _ = backgroundBackoffs(s, todo.ID)
			failSupervisionIf(t, auth != want, "already alerted: %+v, want %+v", auth, want)
			res := s.Tool(ctx, call)
			auth, _ = backgroundBackoffs(s, todo.ID)
			failSupervisionIf(t, res.IsError || auth != (backoffState{}), "recovery: %+v, auth=%+v", res, auth)
			wakeRound(s, next(4))
			failSupervisionIf(t, f.sentTo(bg) != 2, "background did not recover")
		})
	}
}

func TestBackgroundBreakerFinishTarget(t *testing.T) {
	s, _, todo, bg, next := setupAllStoppedBackground(t)
	other := supervisedTodo(t, s, "Unrelated task")
	for _, id := range []string{todo.ID, other.ID} {
		backgroundtest.Look(&s.background).SetTask(id, 1, 0, time.Time{}, "", false)
	}
	wakeRound(s, next(1))
	checkBackgroundRound(t, s, todo.ID, 1, false, 1)
	result, failed := toolFrom(t, s, bg, "supervision_finish", map[string]string{"visibility": "silent", "summary": "Checked.", "todo_id": other.ID})
	failSupervisionIf(t, failed || !supervisepure.BackgroundToolProgress("supervision_finish", result), "finish: %s", result)
	checkBackgroundRound(t, s, todo.ID, 1, true, 0)
	checkBackgroundRound(t, s, other.ID, 1, true, 1)
	s.backgroundRoundTurnEnded(t.Context(), bg, time.Now())
	checkBackgroundRound(t, s, other.ID, 0, false, 1)
}

func TestBackgroundBreakerLateFinish(t *testing.T) {
	for _, session := range []string{"bg1", "verified-fork"} {
		t.Run(session, func(t *testing.T) {
			s, f, todo, _, next := setupAllStoppedBackground(t)
			ctx := t.Context()
			roundAnswers(f, map[string]any{"session_id": session, "context": "fresh"})
			wakeRound(s, next(1))
			resume := pauseBackgroundProgress(t, s, finishCall(session, "silent"))
			checkBackgroundRound(t, s, todo.ID, 1, false, 0)
			closeRound(f, session, time.Now())
			s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: session})
			wakeRound(s, next(2))
			checkBackgroundRound(t, s, todo.ID, 2, false, 1)
			resume()
			checkBackgroundRound(t, s, todo.ID, 2, false, 1)
			res := s.Tool(ctx, finishCall(session, "silent"))
			failSupervisionIf(t, res.IsError, "current finish: %+v", res)
			checkBackgroundRound(t, s, todo.ID, 2, true, 0)
			closeRound(f, session, time.Now())
			s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: session})
			checkBackgroundRound(t, s, todo.ID, 0, false, 0)
		})
	}
}

func TestBackgroundBreakerTripsOnRepeatedNoOpAllStoppedAndResetsOnProgress(t *testing.T) {
	for _, mode := range []string{"direct", "noop", "downgraded"} {
		t.Run(mode, func(t *testing.T) {
			s, f, todo, bg, next := setupAllStoppedBackground(t)
			ctx := t.Context()
			finish := func(visibility, want string) {
				t.Helper()
				res := s.Tool(ctx, finishCall(bg, visibility))
				failSupervisionIf(t, res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, want), "want %s, got %+v", want, res)
			}
			clearHold := func() {
				_, err := s.clearSupervisionHold(ctx, bg, time.Now().Add(time.Minute))
				requireSupervisionOK(t, err)
			}
			for step := 1; step <= 2; step++ {
				wakeRound(s, next(step))
				failSupervisionIf(t, f.sentTo(bg) != step, "wake %d: bg=%d", step, f.sentTo(bg))
				switch mode {
				case "noop":
					clearHold()
					finish("silent", `"noop":true`)
				case "downgraded":
					requireSupervisionOK(t, s.promoteSupervision(bg))
					finish("silent", `"downgraded":true`)
				}
				checkBackgroundRound(t, s, todo.ID, uint64(step), false, step-1)
				s.backgroundRoundTurnEnded(ctx, bg, time.Now())
				checkBackgroundRound(t, s, todo.ID, 0, false, step)
			}
			checkBreakerFallback(t, s, f, bg, next, 2, "repeated_noop", "连续 2 轮无进展")
			s.resetBackgroundBreakerForTodo(todo.ID)
			checkBackgroundRound(t, s, todo.ID, 0, false, 0)
			wakeRound(s, next(5))
			failSupervisionIf(t, f.sentTo(bg) != 3, "after reset: bg=%d", f.sentTo(bg))
			for _, other := range []string{"conv1", "unrelated"} {
				s.runWithBackgroundProgress(ctx, finishCall(other, "silent"), func() (string, error) {
					return supervisepure.FinishReceipt("silent", "Checked.", "triage")
				})
			}
			checkBackgroundRound(t, s, todo.ID, 3, false, 0)
			finish("user", `"visibility":"user"`)
			checkBackgroundRound(t, s, todo.ID, 3, true, 0)
			finish("silent", `"downgraded":true`)
			clearHold()
			finish("silent", `"noop":true`)
			checkBackgroundRound(t, s, todo.ID, 3, true, 0)
			s.backgroundRoundTurnEnded(ctx, bg, time.Now())
			checkBackgroundRound(t, s, todo.ID, 0, false, 0)
			wakeRound(s, next(6))
			failSupervisionIf(t, f.sentTo(bg) != 4, "after progress: bg=%d", f.sentTo(bg))
		})
	}
}

// Discovery denial alone trips the breaker for a verified fork.
func TestBackgroundBreakerTripsOnMCPToolsDiscoveryDowngrade(t *testing.T) {
	s, d, f, _ := privacyService(t)
	ctx := t.Context()
	setRoundSupervisor(t, s, "server")
	const verifiedFork = "bg1-fork-verified"
	s.registerBackgroundRoundFork(ctx, "server", verifiedFork, "bg1")
	d.setSessions("server", []proto.Session{
		{SessionID: "bg1", MachineID: "server", Cwd: "/home/u/.persona/assistant", Status: proto.StatusWorking},
		{SessionID: verifiedFork, MachineID: "server", Cwd: "/code/example", Status: proto.StatusWorking},
		{SessionID: "pane-agent", MachineID: "server", Cwd: "/home/u/.persona/assistant", PaneID: "pane-1", Status: proto.StatusWorking},
		{SessionID: "unrelated-headless", MachineID: "server", ParentSessionID: "bg1", Cwd: "/code/example", Status: proto.StatusWorking},
	})
	s.backgroundRoundDelivered(ctx, "bg1", relayMsg{Tool: superviseTool}, time.Now())

	for _, sid := range []string{"pane-agent", "unrelated-headless"} {
		_ = privacyTools(t, s, "server", sid, true)
		auth, _ := backgroundBackoffs(s, "")
		failSupervisionIf(t, !auth.trippedUntil.IsZero(), "unrelated session %q tripped background supervisor breaker", sid)
	}

	f.setHello(func(h *Hello) { h.Assistant.MachineID = "" })
	setSettings(t, s, func(v *Settings) { v.MachineID, v.BackgroundSupervisorMachineID = "", "" })
	downgraded := privacyTools(t, s, "server", verifiedFork, true)
	failSupervisionIf(t, !slices.Contains(downgraded, "report_to_supervisor"), "expected denied caller to receive agent tools, got %v", downgraded)
	auth, _ := backgroundBackoffs(s, "")
	failSupervisionIf(t, auth.trippedUntil.IsZero() || auth.reason != "mcp.tools", "unexpected discovery backoff: %+v", auth)
}

// An outgrown base keeps its attested fork and breaker across a failed start and settings recovery (#5732).
func TestOutgrownBackgroundKeepsForkAndBreakerStateWithoutReplacement(t *testing.T) {
	s, f, _, bg, nextSignal := setupAllStoppedBackground(t)
	ctx := t.Context()
	const staleFork = "bg1-fork-stale"
	s.registerBackgroundRoundFork(ctx, "server", staleFork, bg)
	failSupervisionIf(t, !s.isBackgroundSession(ctx, staleFork), "registered fork should be recognized before the legacy round outgrows its anchor")
	for step := 1; step <= 2; step++ {
		wakeRound(s, nextSignal(step))
		s.backgroundRoundTurnEnded(ctx, bg, time.Now())
	}
	s.backgroundRoundDelivered(ctx, bg, relayMsg{Tool: superviseTool}, time.Now())
	s.noteAssistantDenied(ctx, "server", staleFork, "task_review")
	s.superviseRoundAnswered(bg, superviseRoundReply{Context: "kept", Why: "no_anchor"})

	look := backgroundtest.Look(&s.background)
	for _, err := range []error{errors.New("start failed"), nil} {
		f.mu.Lock()
		f.failAssistant = err
		f.mu.Unlock()
		id, gone := s.ensureBackground(ctx)
		failSupervisionIf(t, id != "" || gone != bg, "legacy route returned (%q, %q), want old id to move", id, gone)
		auth, _ := backgroundBackoffs(s, "")
		counts := [3]int{look.ForkCount(), look.ByTodoCount(), auth.trips}
		failSupervisionIf(t, counts != [3]int{1, 1, 1}, "after start (%v), forks/tasks/auth trips: %v", err, counts)
	}
	look.ResetForks()
	failSupervisionIf(t, !s.isBackgroundSession(ctx, staleFork), "the unchanged base lost its attested fork after reconstruction")

	// The next wake follows the moved legacy work to main, not to a newly started background supervisor.
	listRound(f, bg, proto.StatusIdle, false)
	beforeMain, beforeBackground := f.sentTo("conv1"), f.sentTo(bg)
	wakeRound(s, nextSignal(3))
	failSupervisionIf(t, f.sentTo("conv1") != beforeMain+1, "main sends after moving: %d", f.sentTo("conv1"))
	failSupervisionIf(t, f.sentTo(bg) != beforeBackground, "outgrown background received %d new sends", f.sentTo(bg)-beforeBackground)
}
