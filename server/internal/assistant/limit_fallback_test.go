//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings/savedtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The usage-limit fallback (#14435, limit_fallback.go) on the conversation-switch rig: real Postgres, the logical
// segment switch, and a fake node that prepares a target and takes sends.

// limitRow updates machine "server"'s row id as the node would list it.
func limitRow(r *conversationSwitchTestRig, id string, change func(*proto.Session)) {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	rows := r.f.sessions["server"]
	i := slices.IndexFunc(rows, func(row proto.Session) bool { return row.SessionID == id })
	if i < 0 {
		i = len(rows)
		rows = append(rows, proto.Session{SessionID: id, MachineID: "server", Assistant: true, Rev: 100})
		r.f.sessions["server"], r.f.known[id] = rows, true
	}
	change(&rows[i])
}

func usageLimitTurn(reset time.Time) func(*proto.Session) {
	return func(row *proto.Session) {
		row.MachineID, row.Assistant, row.Agent, row.Launcher, row.Effort = "server", true, "claude", "sub", "high"
		row.Model, row.RequestedModel = "transcript-model", ptr("old-model")
		row.Status, row.State = proto.StatusIdle, proto.StateIdle
		row.TurnError, row.TurnErrorKind, row.TurnErrorResetsAt = "You've hit your usage limit", proto.TurnErrorUsageLimit, &reset
	}
}

func gatewayFailureTurn(at time.Time, text string) func(*proto.Session) {
	return func(row *proto.Session) {
		row.Assistant, row.Agent, row.Launcher = true, "claude", "sub"
		row.Status, row.State = proto.StatusDone, proto.StateUnread
		row.UpdatedAt, row.TurnError, row.LastText = at, text, text
	}
}

// limitSends records the sends that reached a node, by physical session.
type limitSends struct {
	mu   sync.Mutex
	sent []map[string]any
}

func (l *limitSends) to(id string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(l.sent), func(p map[string]any) bool { return p["session_id"] != id })
}

func newLimitFallbackRig(t *testing.T) (*conversationSwitchTestRig, *limitSends) {
	t.Helper()
	r := newConversationSwitchTestRig(t)
	sends := &limitSends{}
	r.f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		sends.mu.Lock()
		sends.sent = append(sends.sent, p)
		sends.mu.Unlock()
		return map[string]any{"ok": true, "session_id": p["session_id"]}, nil
	})
	setSettings(t, r.s, func(cfg *Settings) { cfg.Fallbacks.SetLaunchers([]string{"sub", "backup"}) })
	return r, sends
}

func limitFallbackState(t *testing.T, s *Service) convswitch.ConversationSwitchState {
	t.Helper()
	state, _, err := s.convswitch().Load(context.Background())
	mustDo(t, err)
	return state
}

func setLimitHealth(s *Service, launcher string, reset time.Time) {
	health := s.models().HealthState()
	health.Mu.Lock()
	defer health.Mu.Unlock()
	s.models().HealthLoadLocked(context.Background())
	key := models.HealthKey("server", launcher)
	if reset.IsZero() {
		delete(health.Recs, key)
		return
	}
	health.Recs[key] = &models.LauncherHealth{Machine: "server", Launcher: launcher, State: models.HealthFailing,
		Kind: models.ErrKindUsageLimit, ResetsAt: &reset, CheckedAt: time.Now()}
}

// runDueLimitRestore moves the restore time into the past and runs one switch pass.
func runDueLimitRestore(t *testing.T, s *Service, id string) (fallbacks, restores []convswitch.ConversationSwitchBatch) {
	t.Helper()
	state := limitFallbackState(t, s)
	for i := range state.Batches {
		if state.Batches[i].ID == id {
			state.Batches[i].Fallback.RestoreAt = time.Now().Add(-time.Minute)
		}
	}
	mustDo(t, s.store().PutSetting(t.Context(), convswitch.SwitchesKey, state))
	conversationSwitchTestStatus(t, s, id)
	return limitFallbackBatches(limitFallbackState(t, s))
}

// limitFallbackBatches are the fallback batches, and the restores, in state.
func limitFallbackBatches(state convswitch.ConversationSwitchState) (fallbacks, restores []convswitch.ConversationSwitchBatch) {
	for _, b := range state.Batches {
		switch {
		case b.Fallback != nil:
			fallbacks = append(fallbacks, b)
		case b.RestoreOf != "":
			restores = append(restores, b)
		}
	}
	return fallbacks, restores
}
func wantLeaderDown(t *testing.T, s *Service, id string, want bool) {
	if _, ok := s.supervise.pending[sigLeaderDown+"@server/"+id]; ok != want {
		t.Fatalf("leader_down %s present=%v want %v", id, ok, want)
	}
}
func TestLimitFallbackLeaderDownWiring(t *testing.T) {
	ctx := context.Background()
	reset := time.Now().Add(2 * time.Hour)
	rig := func() *conversationSwitchTestRig { r, _ := newLimitFallbackRig(t); r.s.stopSuperviseTimers(); return r }
	t.Run("off once and repeated settles collapse", func(t *testing.T) {
		r := rig()
		setSettings(t, r.s, func(c *Settings) { c.Fallbacks.SetLaunchers(nil) })
		limitRow(r, "lead-chat", usageLimitTurn(reset))
		for range 3 {
			r.s.limitFallbackTurnSettled(ctx, "server", "lead-chat")
		}
		wantLeaderDown(t, r.s, "lead-chat", true)
		flushSuperviseDigest(t, ctx, r.s) // deliver and mark the key sent
		for range 3 {
			r.s.limitFallbackTurnSettled(ctx, "server", "lead-chat") // same failed turn, no clean recovery
		}
		wantLeaderDown(t, r.s, "lead-chat", false)
	})
	t.Run("no eligible backup notifies", func(t *testing.T) {
		r := rig()
		setLimitHealth(r.s, "backup", time.Now().Add(time.Hour))
		limitRow(r, "lead-chat", usageLimitTurn(reset))
		r.s.limitFallbackTurnSettled(ctx, "server", "lead-chat")
		wantLeaderDown(t, r.s, "lead-chat", true)
	})
	t.Run("backup takes over or also fails stays silent", func(t *testing.T) {
		r := rig()
		limitRow(r, "lead-chat", usageLimitTurn(reset))
		r.s.limitFallbackTurnSettled(ctx, "server", "lead-chat")
		bs, _ := limitFallbackBatches(limitFallbackState(t, r.s))
		wantLeaderDown(t, r.s, "lead-chat", false)
		conversationSwitchTestDrive(t, r.s, bs[0].ID, map[string]string{"lead-chat": convswitch.Switched})
		limitRow(r, "lead-chat", func(row *proto.Session) { row.Launcher = "backup"; row.UpdatedAt = time.Now() })
		r.s.limitFallbackTurnSettled(ctx, "server", "lead-chat")
		wantLeaderDown(t, r.s, "lead-chat", false) // backup-also-down notice paused: no Session failure record id yet
	})
	t.Run("queued switch refused after submit notifies", func(t *testing.T) {
		r := rig()
		limitRow(r, "lead-chat", usageLimitTurn(reset))
		limitRow(r, "lead-chat", func(row *proto.Session) { row.Background = []proto.BackgroundTask{{ID: "shell-1", Kind: "shell"}} })
		r.s.limitFallbackTurnSettled(ctx, "server", "lead-chat")
		setLimitHealth(r.s, "backup", time.Now().Add(time.Hour))
		limitRow(r, "lead-chat", func(row *proto.Session) { row.Background = nil })
		conversationSwitchTestStatus(t, r.s, limitFallbackState(t, r.s).Batches[0].ID)
		for range 3 {
			r.s.limitFallbackTurnSettled(ctx, "server", "lead-chat")
		}
		wantLeaderDown(t, r.s, "lead-chat", true)
	})
	t.Run("main chat is not a leader", func(t *testing.T) {
		r := rig()
		setSettings(t, r.s, func(c *Settings) { c.Fallbacks.SetLaunchers(nil) })
		limitRow(r, "main-chat", usageLimitTurn(reset))
		r.s.limitFallbackTurnSettled(ctx, "server", "main-chat")
		wantLeaderDown(t, r.s, "main-chat", false)
	})
	t.Run("resetless 503 re-arms after clean recovery (Q2)", func(t *testing.T) {
		r := rig()
		setSettings(t, r.s, func(c *Settings) { c.Fallbacks.SetLaunchers(nil) })
		r.s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
		gw := func() {
			limitRow(r, "lead-chat", gatewayFailureTurn(time.Now(), "503"))
			row, _ := r.s.session(ctx, "server", "lead-chat")
			r.s.tryGatewayFallback(ctx, "server", row)
		}
		gw()
		r.s.sendDigest(ctx)
		limitRow(r, "lead-chat", func(row *proto.Session) { row.TurnError = "" })
		r.s.limitFallbackTurnSettled(ctx, "server", "lead-chat")
		gw()
		wantLeaderDown(t, r.s, "lead-chat", true)
	})
}
func TestLimitFallbackMovesMainToABackupAndBack(t *testing.T) {
	r, sends := newLimitFallbackRig(t)
	ctx := context.Background()
	reset := time.Now().Add(2 * time.Hour)
	limitRow(r, "main-chat", usageLimitTurn(reset))
	limitRow(r, "main-chat", func(row *proto.Session) { row.PermissionMode = "bypassPermissions" })
	r.s.models().CacheLauncherModelRows(ctx, "server", "backup", []proto.AgentModel{{ID: "healthy", Default: true}})
	r.s.models().RecordModelCapacityCooldown(ctx, "server", "backup", "", "old-model", "other", "503", time.Now())

	r.s.limitFallbackTurnSettled(ctx, "server", "main-chat")
	fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s))
	if len(fallbacks) != 1 {
		t.Fatalf("fallback batches: %+v", fallbacks)
	}
	forward := fallbacks[0]
	item := forward.Items[0]
	// "sub" is the launcher it is on: the next one listed is the backup.
	if !forward.FirstTurn || item.Target.Launcher != "backup" || item.Target.Model != "" || item.Before.Launcher != "sub" || item.Before.Model != "old-model" ||
		item.Outcome != convswitch.Switching || !forward.Fallback.Continued || forward.Fallback.ContinueID != "limit-fallback:"+forward.ID {
		t.Fatalf("forward batch: %+v fallback %+v", forward, forward.Fallback)
	}
	if !forward.Fallback.ResetsAt.Equal(reset.UTC()) || forward.Fallback.RestoreAt.Before(reset) {
		t.Fatalf("restore time: %+v", forward.Fallback)
	}
	// The continuation waits in the switch's queue: nothing reached a node before the backup was ready.
	if pending, err := r.d.ConversationInputPending(ctx, "server", "main-chat"); err != nil || !pending || len(sends.to("main-chat")) != 0 {
		t.Fatalf("continuation pending=%v err=%v sends=%v", pending, err, sends.to("main-chat"))
	}

	conversationSwitchTestDrive(t, r.s, forward.ID, map[string]string{"main-chat": convswitch.Switched})
	first := sends.to("prepared-chat-1")
	if len(first) != 1 {
		t.Fatalf("backup's first input: %+v", first)
	}
	text := fmt.Sprint(first[0]["text"])
	if first[0]["client_msg_id"] != forward.Fallback.ContinueID || !strings.Contains(text, "<persona-context") || !strings.Contains(text, "<persona-limit-fallback />") {
		t.Fatalf("the continuation did not carry the switch's summary and its marker: %+v", first[0])
	}
	if in := prompts.ParseInjected(text); in == nil || in.State != "limit_fallback" {
		t.Fatalf("continuation not recognized as Persona's: %+v", in)
	}
	c, err := r.d.LogicalConversation(ctx, "server", "main-chat")
	mustDo(t, err)
	if a, ok := c.Active(); !ok || a.Launcher != "backup" || c.Switch != nil {
		t.Fatalf("not on the backup: %+v", c)
	}

	// Another limit while it is on the backup waits as before: one level only, no second batch.
	limitRow(r, "main-chat", usageLimitTurn(time.Now().Add(3*time.Hour)))
	r.s.limitFallbackTurnSettled(ctx, "server", "main-chat")
	if fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s)); len(fallbacks) != 1 {
		t.Fatalf("a second fallback opened while on the backup: %+v", fallbacks)
	}

	// The reset came: the restore batch is made on a pass, and starts on a later one.
	fallbacks, restores := runDueLimitRestore(t, r.s, forward.ID)
	if len(restores) != 1 || restores[0].RestoreOf != forward.ID || !restores[0].FirstTurn || !fallbacks[0].Fallback.Done || fallbacks[0].Fallback.RestoreBatch != restores[0].ID {
		t.Fatalf("restore: fallbacks %+v restores %+v", fallbacks, restores)
	}
	back := restores[0]
	if back.Items[0].Target != item.Before || item.Before.PermissionMode != "bypassPermissions" || item.Before.Effort != "high" {
		t.Fatalf("restore target: %+v", back.Items[0])
	}
	// Activated with no input, it is not accepted idle: the summary of the backup's work waits for the next input.
	waitFor(t, "the restore to activate", func() bool {
		r.s.logicalHistory().LogicalSweep(ctx)
		conversationSwitchTestStatus(t, r.s, back.ID)
		op, err := r.d.ConversationSwitch(ctx, "server", "main-chat", back.Items[0].OperationID)
		return err == nil && op != nil && op.Phase == "active"
	})
	for range 3 {
		r.s.logicalHistory().LogicalSweep(ctx)
		if got := conversationSwitchTestItemFor(t, conversationSwitchTestStatus(t, r.s, back.ID), "main-chat").Outcome; got != convswitch.Switching {
			t.Fatalf("restore accepted without its first input: %s", got)
		}
	}
	if got := sends.to("prepared-chat-2"); len(got) != 0 {
		t.Fatalf("the restore sent something by itself: %+v", got)
	}

	mustDo(t, r.s.call(ctx, "server", DeviceSessionSend, map[string]any{"session_id": "main-chat", "text": "the owner's next message", "client_msg_id": "owner-1"}, nil))
	conversationSwitchTestDrive(t, r.s, back.ID, map[string]string{"main-chat": convswitch.Switched})
	next := sends.to("prepared-chat-2")
	if len(next) != 1 || next[0]["client_msg_id"] != "owner-1" || !strings.Contains(fmt.Sprint(next[0]["text"]), "<persona-context") || !strings.Contains(fmt.Sprint(next[0]["text"]), "the owner's next message") {
		t.Fatalf("the owner's next message did not carry the summary back: %+v", next)
	}
	c, err = r.d.LogicalConversation(ctx, "server", "main-chat")
	mustDo(t, err)
	if a, ok := c.Active(); !ok || a.Launcher != "sub" || a.Model != "old-model" || c.Switch != nil {
		t.Fatalf("not back on its launcher: %+v", c)
	}
	if !r.s.convswitch().BookIdle() {
		t.Fatal("switch book not idle after the restore")
	}

	resetAgain := time.Now().Add(2 * time.Hour)
	limitRow(r, "main-chat", usageLimitTurn(resetAgain))
	r.s.limitFallbackTurnSettled(ctx, "server", "main-chat")
	fallbacks, _ = limitFallbackBatches(limitFallbackState(t, r.s))
	if len(fallbacks) != 2 || fallbacks[1].Fallback.ReturnRepeats != 1 || !fallbacks[1].Fallback.RestoreAt.Equal(resetAgain.Add(time.Hour)) {
		t.Fatalf("a quick repeated limit should defer the return an hour past reset: %+v", fallbacks)
	}
	repeat := fallbacks[1]
	conversationSwitchTestDrive(t, r.s, repeat.ID, map[string]string{"main-chat": convswitch.Switched})
	laterReset := time.Now().Add(3 * time.Hour)
	setLimitHealth(r.s, "sub", laterReset)
	fallbacks, restores = runDueLimitRestore(t, r.s, repeat.ID)
	if len(restores) != 1 || !fallbacks[1].Fallback.RestoreAt.Equal(laterReset.Add(time.Hour)) {
		t.Fatalf("a later reset should retain the cooldown: %+v, restores=%d", fallbacks[1].Fallback, len(restores))
	}
}

func TestLimitFallbackInheritsAgyModel(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	ctx, now := t.Context(), time.Now()
	source := convswitch.ConversationSwitchItem{Before: models.ConversationExecution{Machine: "server", Launcher: "agy@work", Model: "carbon"}}
	intent := convswitch.LimitIntent(source, []string{"agy@spare"}, now, convswitch.ConversationSwitchFallback{})
	s.models().RecordModelCapacityCooldown(ctx, "server", "agy@spare", "", "carbon", "other", "503", now)
	err := s.convswitch().SubmitIntent(ctx, &convswitch.ConversationSwitchState{}, intent, func(to *models.ConversationExecution) error {
		return s.models().CheckLimitFallbackTarget(ctx, *to, now)
	})
	if err == nil || !strings.Contains(err.Error(), "agy@spare: capacity_cooldown") {
		t.Fatalf("missing cooldown on inherited model: %v", err)
	}
}

func TestGatewayFallbackContinuesOnBackup(t *testing.T) {
	for _, tc := range []struct {
		name, errText string
		wantRetries   int
	}{
		{name: "retry budget exhausted", errText: "Request timed out", wantRetries: 1},
		{name: "launcher becomes unusable before wake", errText: "upstream request failed", wantRetries: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, sends := newLimitFallbackRig(t)
			ctx := context.Background()
			const id = "main-chat"
			key := [2]string{"server", id}
			r.f.setHello(func(h *Hello) { h.Agents.Triage.MaxRetries = 1 })
			setSettings(t, r.s, func(cfg *Settings) { cfg.Fallbacks.SetLaunchers([]string{"sub", "unusable", "backup"}) })
			setGatewayHealth(r.s, "server", "unusable")
			at := time.Now().Add(-time.Minute)
			limitRow(r, id, gatewayFailureTurn(at, tc.errText))
			r.s.workTurnSettled(ctx, "server", id)
			pending, ok := r.s.workEntry(key)
			if !ok || pending.WakeAt == nil {
				t.Fatalf("first failure should schedule a retry: %+v", pending)
			}
			if fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s)); len(fallbacks) != 0 {
				t.Fatalf("first failure switched launchers before trying again: %+v", fallbacks)
			}
			if tc.wantRetries == 0 {
				setGatewayHealth(r.s, "server", "sub")
			}
			r.s.workTick(ctx, *pending.WakeAt)
			if tc.wantRetries != 0 {
				if got := r.f.sentToAgents(); len(got) != 1 {
					t.Fatalf("first retry did not reach original launcher: %v", got)
				}
				r.s.workStarted(ctx, "server", id, time.Now())
				limitRow(r, id, func(row *proto.Session) { row.UpdatedAt = at.Add(30 * time.Second) })
				r.s.workTurnSettled(ctx, "server", id)
			}
			stopped, ok := r.s.workEntry(key)
			if !ok || stopped.WakeAt != nil || !stopped.Work.WakeAt.IsZero() {
				t.Fatalf("fallback left an automatic retry pending: %+v", stopped)
			}
			fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s))
			if len(fallbacks) != 1 || !fallbacks[0].FirstTurn || fallbacks[0].Items[0].Target.Launcher != "backup" {
				t.Fatalf("expected one FirstTurn switch to backup: %+v", fallbacks)
			}
			forward := fallbacks[0]
			if !forward.Fallback.ResetsAt.IsZero() || !forward.Fallback.RestoreAt.Equal(forward.CreatedAt.Add(convswitch.LimitFallbackRecheck)) {
				t.Fatalf("gateway fallback needs a recheck time without a quota reset: %+v", forward.Fallback)
			}
			conversationSwitchTestDrive(t, r.s, forward.ID, map[string]string{id: convswitch.Switched})
			first := sends.to("prepared-chat-1")
			if len(first) != 1 || first[0]["client_msg_id"] != forward.Fallback.ContinueID || !strings.Contains(fmt.Sprint(first[0]["text"]), "<persona-context") {
				t.Fatalf("backup did not get exactly one continuation with the summary: %+v", first)
			}
			requireAutoContinueSource(t, first[0])
			r.s.workTick(ctx, time.Now().Add(time.Hour))
			if len(sends.to(id)) != 0 || len(r.f.sentToAgents()) != tc.wantRetries {
				t.Fatalf("automatic retries continued on the original launcher: %v %v", sends.to(id), r.f.sentToAgents())
			}
			setGatewayHealth(r.s, "server", "sub")
			checkedAt := time.Now()
			fallbacks, restores := runDueLimitRestore(t, r.s, forward.ID)
			if len(restores) != 0 || fallbacks[0].Fallback.RestoreAt.Before(checkedAt.Add(convswitch.LimitFallbackRecheck)) {
				t.Fatalf("return was not postponed while the original launcher was unusable: %+v, restores=%+v", fallbacks, restores)
			}
		})
	}
}

func TestLimitFallbackQueuedRevalidation(t *testing.T) {
	for _, change := range []string{"working", "starting", "meeting", "resume", "lost scope", "expired", "expired while busy",
		"reset replaced", "revoked", "unhealthy", "target cooling", "new model", "gateway resumed", "new gateway turn", "new model-route turn"} {
		t.Run(change, func(t *testing.T) {
			r, sends := newLimitFallbackRig(t)
			ctx, at := t.Context(), time.Now().Add(-time.Minute)
			const id = "main-chat"
			turn, settle := usageLimitTurn(time.Now().Add(2*time.Hour)), r.s.limitFallbackTurnSettled
			switch change {
			case "gateway resumed", "new gateway turn":
				turn, settle = gatewayFailureTurn(at, "Request timed out"), r.s.workTurnSettled
				setGatewayHealth(r.s, "server", "sub")
			case "new model-route turn":
				turn = gatewayFailureTurn(at, unknownModelError)
			}
			target, level := "prepared-chat-1", proto.SwitchHandoff
			limitRow(r, id, turn)
			if change == "resume" {
				target, level = id, proto.SwitchResume
				launchers := []proto.Launcher{{Name: "codex", Agent: "codex", Source: "builtin", Assistant: true}, {Name: "backup", Agent: "codex", Source: "path", Assistant: true}}
				putRcLaunchers(t, r.s, map[string][]proto.Launcher{"server": launchers})
				setSettings(t, r.s, func(v *Settings) { v.Fallbacks.SetLaunchers([]string{"backup"}) })
				limitRow(r, id, func(row *proto.Session) {
					r.f.launcherList = launchers
					row.Agent, row.Launcher, row.Model, row.RequestedModel = "codex", "codex", "gpt", nil
				})
			}
			limitRow(r, id, func(row *proto.Session) { row.Background = []proto.BackgroundTask{{ID: "shell-1", Kind: "shell"}} })
			settle(ctx, "server", id)
			state := limitFallbackState(t, r.s)
			if len(state.Batches) != 1 || state.Batches[0].Items[0].Outcome != convswitch.Queued || state.Batches[0].Fallback.Continued {
				t.Fatalf("expected a queued fallback: %+v", state)
			}
			b := state.Batches[0]
			switch change {
			case "meeting":
				startRecording(r.s)
				_, err := r.s.meetingHooks().TurnSent(context.Background(), "server", id, "meeting", true)
				mustDo(t, err)
				r.s.meetingHooks().TurnStarted("server", id, true)
			case "expired", "expired while busy":
				b.Fallback.ResetsAt = at
				mustDo(t, r.d.PutSetting(ctx, convswitch.SwitchesKey, state))
			case "revoked":
				setSettings(t, r.s, func(v *Settings) { v.Fallbacks.SetLaunchers([]string{"third"}) })
			case "unhealthy":
				setLimitHealth(r.s, "backup", time.Now().Add(time.Hour))
			case "target cooling":
				r.s.models().CacheLauncherModelRows(ctx, "server", "backup", []proto.AgentModel{{ID: "busy", Default: true}})
				r.s.models().RecordModelCapacityCooldown(ctx, "server", "backup", "", "busy", "other", "503", time.Now())
			}
			limitRow(r, id, func(row *proto.Session) {
				if change != "expired while busy" {
					row.Background = nil
				}
				switch change {
				case "working", "resume", "gateway resumed":
					row.Status, row.State = proto.StatusWorking, proto.StateWorking
				case "starting":
					row.Starting = true
				case "lost scope":
					row.Space, row.Status = "shared", proto.StatusWorking
				case "expired":
					row.TurnErrorResetsAt = &at
				case "reset replaced":
					row.TurnErrorResetsAt = ptr(time.Now().Add(time.Hour))
				case "new model":
					row.RequestedModel = nil
				case "new gateway turn", "new model-route turn":
					row.UpdatedAt, row.TurnError, row.LastText = at.Add(time.Second), "", "Finished"
				}
			})
			item := conversationSwitchTestItemFor(t, conversationSwitchTestStatus(t, r.s, b.ID), id)
			switch change {
			case "working", "starting", "meeting", "resume":
				if item.Outcome != convswitch.Queued || item.OperationID != b.Items[0].OperationID ||
					len(conversationSwitchTestPreparations(r)) != 0 || len(sends.to(target)) != 0 {
					t.Fatalf("busy fallback did not keep its queued operation: %+v", item)
				}
				limitRow(r, id, func(row *proto.Session) {
					row.Starting, row.Status, row.State = false, proto.StatusIdle, proto.StateIdle
				})
				r.s.meetingHooks().TurnUserSpoke("server", id)
				final := conversationSwitchTestDrive(t, r.s, b.ID, map[string]string{id: convswitch.Switched})
				if got := sends.to(target); final.Items[0].Level != level || len(got) != 1 || got[0]["client_msg_id"] != b.Fallback.ContinueID {
					t.Fatalf("wanted one %s continuation, got %s: %+v", level, final.Items[0].Level, got)
				}
				return
			}
			if item.Outcome != convswitch.Refused || change == "expired" && !strings.Contains(item.Reason, "usage limit reset") {
				t.Fatalf("stale switch: %+v", item)
			}
			op, err := r.d.ConversationSwitch(ctx, "server", id, item.OperationID)
			fb := limitFallbackState(t, r.s).Batches[0].Fallback
			if err != nil || op != nil || !fb.Done || fb.Continued || fb.ContinueTries != 0 || len(sends.to(id)) != 0 || len(sends.to(target)) != 0 ||
				len(conversationSwitchTestPreparations(r)) != 0 || item.Target != b.Items[0].Target || item.OperationID != b.Items[0].OperationID {
				t.Fatalf("stale fallback acted: op=%+v err=%v fallback=%+v", op, err, fb)
			}
		})
	}
}

func TestLimitFallbackContinuationBudget(t *testing.T) {
	r, sends := newLimitFallbackRig(t)
	fb := &convswitch.ConversationSwitchFallback{ContinueID: "fixed", FailedTurnAt: time.Now()}
	b := convswitch.ConversationSwitchBatch{Fallback: fb, Items: []convswitch.ConversationSwitchItem{{Machine: "server", ConversationID: "main-chat", Outcome: convswitch.Switched, Level: models.SwitchLive}}}
	send := func(err error, tries int, done bool) {
		t.Helper()
		r.f.beforeNodeCall(DeviceSessionSend, func(_ context.Context, call DeviceCall) error {
			if !strings.Contains(string(call.Params), `"client_msg_id":"fixed"`) {
				t.Error("continuation changed identity")
			}
			return err
		})
		r.s.limitFallbackContinue(t.Context(), &b)
		if fb.Continued != done || fb.ContinueTries != tries {
			t.Fatalf("after %v: %+v", err, fb)
		}
	}
	for i := 1; i <= 5; i++ {
		send(rpc.NotSent(context.DeadlineExceeded), i, i == 5)
	}
	for _, err := range []error{context.DeadlineExceeded, &rpc.Error{Data: json.RawMessage(`{"delivered":"yes"}`)}, nil} {
		fb.ContinueTries, fb.Continued = 1, false
		send(err, 1, true)
	}
	if len(sends.to("main-chat")) != 1 {
		t.Fatal("missing successful continuation")
	}
}

func TestLimitFallbackOwnerInputWins(t *testing.T) {
	r, sends := newLimitFallbackRig(t)
	const id = "main-chat"
	ctx := t.Context()
	limitRow(r, id, usageLimitTurn(time.Now().Add(time.Hour)))
	limitRow(r, id, func(row *proto.Session) { row.Background = []proto.BackgroundTask{{ID: "work", Kind: "shell"}} })
	r.s.limitFallbackTurnSettled(ctx, "server", id)
	state := limitFallbackState(t, r.s)
	b := &state.Batches[0]
	limitRow(r, id, func(row *proto.Session) { row.Background = nil })
	// Start the durable operation, then let the owner speak before policy settlement.
	if !r.s.convswitch().RunSwitchItem(ctx, &state, b, &b.Items[0]) || b.Items[0].Outcome != convswitch.Switching {
		t.Fatalf("switch did not start: %+v", b)
	}
	_, handled, err := r.s.logicalCall(ctx, "server", DeviceSessionSend, json.RawMessage(`{"session_id":"main-chat","text":"resume here","client_msg_id":"owner"}`))
	if !handled || err != nil {
		t.Fatal(handled, err)
	}
	conversationSwitchTestDrive(t, r.s, b.ID, map[string]string{id: convswitch.Switched})
	if got := sends.to("prepared-chat-1"); len(got) != 1 || got[0]["client_msg_id"] != "owner" || !strings.Contains(fmt.Sprint(got[0]["text"]), "<persona-context") {
		t.Fatalf("expected only the owner's first input with the handoff, got %d sends", len(got))
	}
}

func TestLimitFallbackLeavesWhatItShould(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		id   string
		set  func(*conversationSwitchTestRig)
		row  func(*proto.Session)
	}{
		{name: "off", id: "main-chat", set: func(r *conversationSwitchTestRig) {
			setSettings(t, r.s, func(cfg *Settings) { cfg.Fallbacks = models.FallbackSettings{} })
		}},
		{name: "autonomous without a named backup", id: "main-chat", set: func(r *conversationSwitchTestRig) {
			setSettings(t, r.s, func(cfg *Settings) {
				cfg.Permissions, cfg.Fallbacks = savedtest.Autonomous(cfg.Permissions), models.FallbackSettings{}
			})
		}},
		{name: "resets soon", id: "main-chat", row: usageLimitTurn(time.Now().Add(5 * time.Minute))},
		{name: "no reset known", id: "main-chat", row: func(row *proto.Session) { row.TurnErrorResetsAt, row.TurnError = nil, "usage limit" }},
		{name: "another error", id: "main-chat", row: func(row *proto.Session) { row.TurnErrorKind = proto.TurnErrorTransient }},
		{name: "coding agent", id: "coding-agent", row: func(row *proto.Session) { row.PaneID = "pane-1" }},
		{name: "side chat a schedule started", id: "side-chat", set: func(r *conversationSwitchTestRig) {
			now := time.Now()
			r.s.availability().AvailInput("server", "side-chat", proto.SourceScheduledTask, now)
			r.s.availability().AvailTurnStarted("server", "side-chat", true, now)
			r.s.availability().AvailTurnEnded(ctx, "server", "side-chat", now)
		}},
		{name: "no backup but its own", id: "main-chat", set: func(r *conversationSwitchTestRig) {
			setSettings(t, r.s, func(cfg *Settings) { cfg.Fallbacks.SetLaunchers([]string{"sub"}) })
		}},
		{name: "its backup is limited too", id: "main-chat", set: func(r *conversationSwitchTestRig) {
			setLimitHealth(r.s, "backup", time.Now().Add(3*time.Hour))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, sends := newLimitFallbackRig(t)
			limitRow(r, tc.id, usageLimitTurn(time.Now().Add(2*time.Hour)))
			limitRow(r, tc.id, func(row *proto.Session) { row.Archived = false })
			if tc.row != nil {
				limitRow(r, tc.id, tc.row)
			}
			if tc.set != nil {
				tc.set(r)
			}
			r.s.limitFallbackTurnSettled(ctx, "server", tc.id)
			if fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s)); len(fallbacks) != 0 {
				t.Fatalf("fell back: %+v", fallbacks)
			}
			if c, err := r.d.LogicalConversation(ctx, "server", tc.id); err != nil || c != nil {
				t.Fatalf("a switch started: %+v %v", c, err)
			}
			if got := sends.to(tc.id); len(got) != 0 {
				t.Fatalf("sent: %+v", got)
			}
		})
	}
}

// A backup launcher health shows limited is passed over for the next one; the restore waits while the original
// launcher still shows a later reset, and leaves a conversation alone that someone changed meanwhile.
func TestLimitFallbackSkipsALimitedBackupAndKeepsALaterChoice(t *testing.T) {
	r, sends := newLimitFallbackRig(t)
	ctx := context.Background()
	setSettings(t, r.s, func(cfg *Settings) { cfg.Fallbacks.SetLaunchers([]string{"limited", "cooling", "backup"}) })
	setLimitHealth(r.s, "limited", time.Now().Add(3*time.Hour))
	r.s.models().CacheLauncherModelRows(ctx, "server", "cooling", []proto.AgentModel{{ID: "busy", Default: true}})
	r.s.models().RecordModelCapacityCooldown(ctx, "server", "cooling", "", "busy", "other", "503", time.Now())
	r.s.models().RecordModelCapacityCooldown(ctx, "server", "backup", "", "old-model", "other", "503", time.Now())
	limitRow(r, "main-chat", usageLimitTurn(time.Now().Add(2*time.Hour)))

	r.s.limitFallbackTurnSettled(ctx, "server", "main-chat")
	fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s))
	if len(fallbacks) != 1 || fallbacks[0].Items[0].Target.Launcher != "backup" {
		t.Fatalf("the limited backup was not passed over: %+v", fallbacks)
	}
	forward := fallbacks[0]
	conversationSwitchTestDrive(t, r.s, forward.ID, map[string]string{"main-chat": convswitch.Switched})
	if got := sends.to("prepared-chat-1"); len(got) != 1 {
		t.Fatalf("backup's first input: %+v", got)
	}

	// Its time came, but the original launcher still shows a limit resetting later: the restore waits for that one.
	subReset := time.Now().Add(time.Hour)
	setLimitHealth(r.s, "sub", subReset)
	fallbacks, restores := runDueLimitRestore(t, r.s, forward.ID)
	if len(restores) != 0 || fallbacks[0].Fallback.Done || fallbacks[0].Fallback.RestoreAt.Before(subReset) {
		t.Fatalf("restored while its launcher was still limited: %+v %+v", fallbacks[0].Fallback, restores)
	}

	// That limit is over too, but the conversation got a model of its own meanwhile: that choice stands.
	setLimitHealth(r.s, "sub", time.Time{})
	waitFor(t, "the conversation's own pick", func() bool {
		c, err := r.d.LogicalConversation(ctx, "server", "main-chat")
		mustDo(t, err)
		err = r.d.SetConversationPick(ctx, "server", "main-chat", c.Epoch, db.ConversationPick{Launcher: "backup", Model: "picked-model"})
		if errors.Is(err, db.ErrConversationSwitchBusy) {
			return false // NOWAIT can overlap a sweep
		}
		mustDo(t, err)
		return true
	})
	fallbacks, restores = runDueLimitRestore(t, r.s, forward.ID)
	if len(restores) != 0 || !fallbacks[0].Fallback.Done {
		t.Fatalf("restore over a later choice: %+v %+v", fallbacks[0].Fallback, restores)
	}
	c, err := r.d.LogicalConversation(ctx, "server", "main-chat")
	mustDo(t, err)
	if a, ok := c.Active(); !ok || a.Launcher != "backup" || a.Model != "picked-model" {
		t.Fatalf("the later choice was overwritten: %+v", c)
	}
}

// A restore is durable before its first live target check. A brief disconnect there can also
// hide the cached session on later passes. Reconnect must revalidate the same operation.
func TestLimitFallbackRestoreReconnect(t *testing.T) {
	for _, after := range []string{"recover", "owner pick", "unregistered launcher"} {
		t.Run(after, func(t *testing.T) {
			ctx := context.Background()
			r, _ := newLimitFallbackRig(t)
			const id = "main-chat"
			limitRow(r, id, usageLimitTurn(time.Now().Add(2*time.Hour)))
			r.s.limitFallbackTurnSettled(ctx, "server", id)
			fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s))
			if len(fallbacks) != 1 {
				t.Fatalf("fallbacks: %+v", fallbacks)
			}
			forward := fallbacks[0]
			conversationSwitchTestDrive(t, r.s, forward.ID, map[string]string{id: convswitch.Switched})
			noSession := func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": false}, nil }
			if after == "recover" {
				// A reset can also arrive while the node is already offline and its cached row is missing.
				r.f.mu.Lock()
				r.f.down = map[string]bool{"server": true}
				r.f.nodes[DeviceSessionGet] = noSession
				r.f.mu.Unlock()
				pending, restores := runDueLimitRestore(t, r.s, forward.ID)
				if len(restores) != 0 || pending[0].Fallback.Done || !pending[0].Fallback.RestoreAt.After(time.Now()) {
					t.Fatalf("restore was not postponed while its node was away: %+v, restores=%+v", pending, restores)
				}
				r.f.mu.Lock()
				delete(r.f.down, "server")
				delete(r.f.nodes, DeviceSessionGet)
				r.f.mu.Unlock()
			}
			_, restores := runDueLimitRestore(t, r.s, forward.ID)
			if len(restores) != 1 {
				t.Fatalf("restores: %+v", restores)
			}
			restore := restores[0]
			item := restore.Items[0]
			if item.Outcome != convswitch.Queued || item.OperationID == "" {
				t.Fatalf("restore was not queued: %+v", item)
			}

			// The cached row is still readable. Only the target check sees the disconnect.
			r.f.mu.Lock()
			check := r.f.nodes["assistant.segment.check"]
			r.f.mu.Unlock()
			r.f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
				r.f.down = map[string]bool{"server": true}
				if after == "owner pick" {
					return nil, rpc.ErrClosed
				}
				return nil, apierr.ErrOffline
			})
			assertQueued := func() {
				t.Helper()
				report := conversationSwitchTestStatus(t, r.s, restore.ID)
				got := conversationSwitchTestItemFor(t, report, id)
				if got.Outcome != convswitch.Queued || got.OperationID != item.OperationID {
					t.Fatalf("restore lost its queued operation: %+v", got)
				}
			}
			assertQueued()
			// The node's session list disappears while it remains offline.
			r.f.answerNode(DeviceSessionGet, noSession)
			assertQueued()
			assertQueued()

			r.f.mu.Lock()
			delete(r.f.down, "server")
			delete(r.f.nodes, DeviceSessionGet)
			r.f.nodes["assistant.segment.check"] = check
			r.f.mu.Unlock()
			if after == "owner pick" {
				waitFor(t, "the owner's pick to commit", func() bool {
					err := r.d.SetConversationPick(ctx, "server", id, item.ExpectedEpoch, db.ConversationPick{Launcher: "backup", Model: "owner-model"})
					if errors.Is(err, db.ErrConversationSwitchBusy) {
						return false // NOWAIT can overlap the fallback's final logical sweep.
					}
					mustDo(t, err)
					return true
				})
			}
			if after == "unregistered launcher" {
				r.f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) { return devicewire.SegmentTarget{}, nil })
			}
			if after == "recover" {
				// First-turn restores wait for input; the owner's next message accepts the original operation.
				waitFor(t, "original restore to activate", func() bool {
					conversationSwitchTestStatus(t, r.s, restore.ID)
					r.s.logicalHistory().LogicalSweep(ctx)
					op, err := r.d.ConversationSwitch(ctx, "server", id, item.OperationID)
					return err == nil && op != nil && op.Phase == "active"
				})
				mustDo(t, r.s.call(ctx, "server", DeviceSessionSend, map[string]any{"session_id": id, "text": "continue", "client_msg_id": "owner-reconnected"}, nil))
				conversationSwitchTestDrive(t, r.s, restore.ID, map[string]string{id: convswitch.Switched})
			} else {
				conversationSwitchTestDrive(t, r.s, restore.ID, map[string]string{id: convswitch.Refused})
			}
			_, restores = limitFallbackBatches(limitFallbackState(t, r.s))
			if len(restores) != 1 || restores[0].ID != restore.ID || restores[0].Items[0].OperationID != item.OperationID {
				t.Fatalf("restore replaced or duplicated: %+v", restores)
			}
			c, err := r.d.LogicalConversation(ctx, "server", id)
			mustDo(t, err)
			active, ok := c.Active()
			if !ok || c.Switch != nil {
				t.Fatalf("unsettled conversation: %+v", c)
			}
			switch after {
			case "recover":
				if active.Launcher != "sub" || active.Model != "old-model" || len(conversationSwitchTestPreparations(r)) != 2 {
					t.Fatalf("expected one fallback and one restore: %+v", active)
				}
			case "owner pick":
				if active.Launcher != "backup" || active.Model != "owner-model" {
					t.Fatalf("owner pick lost: %+v", active)
				}
			case "unregistered launcher":
				if active.Launcher != "backup" {
					t.Fatalf("unsupported launcher accepted: %+v", active)
				}
			}
		})
	}
}

func TestLimitFallbackTakesTheOwnersSideChat(t *testing.T) {
	r, _ := newLimitFallbackRig(t)
	ctx := context.Background()
	limitRow(r, "side-chat", usageLimitTurn(time.Now().Add(2*time.Hour)))
	limitRow(r, "side-chat", func(row *proto.Session) { row.Archived = false })
	now := time.Now()
	r.s.availability().AvailOwnerSpoke(SessionRef{MachineID: "server", SessionID: "side-chat"}, now)
	r.s.availability().AvailTurnStarted("server", "side-chat", true, now)
	r.s.availability().AvailTurnEnded(ctx, "server", "side-chat", now)
	r.s.limitFallbackTurnSettled(ctx, "server", "side-chat")
	fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s))
	if len(fallbacks) != 1 || fallbacks[0].Items[0].ConversationID != "side-chat" || fallbacks[0].Items[0].Target.Launcher != "backup" {
		t.Fatalf("the owner's side chat did not fall back: %+v", fallbacks)
	}
}

func TestLimitFallbacksSetting(t *testing.T) {
	ctx := context.Background()
	s := assistantLauncherFixture(t)
	for _, bad := range []string{`"fast"`, `["missing"]`, `["external:acme"]`, `["a","b","c","d","e","f","g","h","i"]`} {
		if change, err := s.setLimitFallbacks(ctx, json.RawMessage(bad)); err == nil || change != nil {
			t.Fatalf("%s: change=%+v err=%v", bad, change, err)
		}
	}
	change, err := s.setLimitFallbacks(ctx, json.RawMessage(`["fast"," codex ","fast"]`))
	if err != nil || change.apply == nil {
		t.Fatalf("set: %+v %v", change, err)
	}
	if card := change.cardText("en"); !strings.Contains(card, "(none) → fast → codex") {
		t.Fatalf("card: %s", card)
	}
	_, err = change.apply(ctx)
	mustDo(t, err)
	if got := s.settings(ctx).Fallbacks.Launchers(); strings.Join(got, ",") != "fast,codex" {
		t.Fatalf("saved: %v", got)
	}
	if change, err := s.setLimitFallbacks(ctx, json.RawMessage(`["fast","codex"]`)); err != nil || change.apply != nil || change.summary == "" {
		t.Fatalf("unchanged: %+v %v", change, err)
	}
	got, err := s.getLimitFallbacks(ctx)
	if err != nil || !strings.Contains(got, `now: ["fast","codex"]`) || !strings.Contains(got, "- fast ") {
		t.Fatalf("get: %s %v", got, err)
	}
	change, err = s.setLimitFallbacks(ctx, json.RawMessage(`[]`))
	if err != nil || change.apply == nil {
		t.Fatalf("off: %+v %v", change, err)
	}
	_, err = change.apply(ctx)
	mustDo(t, err)
	if got := s.settings(ctx).Fallbacks.Launchers(); len(got) != 0 {
		t.Fatalf("not off: %v", got)
	}
}

func TestGoldenLimitFallbackContinueLanguage(t *testing.T) {
	r, _ := newLimitFallbackRig(t)
	for _, locale := range append([]string{"zh-Hans"}, promptLocales...) {
		r.f.setHello(func(h *Hello) { h.Locale = locale })
		text := r.s.limitFallbackContinueText(context.Background())
		if in := prompts.ParseInjected(text); in == nil || in.Kind != proto.InjectedFollowup || in.State != "limit_fallback" {
			t.Fatalf("%s: not recognized: %+v", locale, in)
		}
		if locale == "zh-Hans" {
			golden(t, "limit_fallback_continue", text)
			continue
		}
		golden(t, "limit_fallback_continue."+locale, text)
	}
}
