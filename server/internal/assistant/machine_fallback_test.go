//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"slices"
	"strings"
	"testing"
	"time"
)

func machineFallbackBatches(t *testing.T, s *Service) []convswitch.ConversationSwitchBatch {
	t.Helper()
	state, _, err := s.convswitch().Load(t.Context())
	mustDo(t, err)
	return slices.DeleteFunc(state.Batches, func(b convswitch.ConversationSwitchBatch) bool { return b.MachineFallback == nil })
}

func offlineMain(t *testing.T) *machineFallbackTestRig {
	t.Helper()
	r := newMachineFallbackRig(t)
	setSettings(t, r.s, func(cfg *Settings) {
		cfg.MachineID, cfg.MainMachineID, cfg.Main, cfg.Launcher = "server", "server", "main-chat", "claude"
		cfg.Fallbacks.SetMachines([]string{"backup-a", "backup-b"})
		cfg.Fallbacks.SetMachineMinutes(5)
	})
	r.setOnline("server", false)
	r.s.noteNodeOffline("server", time.Now().Add(-10*time.Minute))
	return r
}

func keepForFailover(t *testing.T, s *Service, id string) {
	t.Helper()
	_, err := s.keptMessages().KeepUndelivered(t.Context(), assistantwire.KeepUndeliveredParams{
		MachineID: "server",
		SessionID: id,
		Code:      "machine_offline",
		Params: map[string]any{
			"client_msg_id": "owner-offline-1",
			"text":          "are you still there?",
		},
	})
	mustDo(t, err)
}

func (r *machineFallbackTestRig) moveFromAlias(t *testing.T, id, target, summary string) string {
	t.Helper()
	ctx := t.Context()
	fleet := switchTestFleet(ctx, r.f, "server", "backup-a", "backup-b")
	fleet.machines["server"].away = true
	r.s.devs = &aliasDevs{fleet, map[string]string{"old-server": "server", "old-backup": target}}
	r.seedHistory(t, "server", id, summary)
	r.f.setSessions("server")
	mustDo(t, r.d.AdoptConversation(ctx, "server", id, "original", "claude", "pg-gen-"+id))
	if got := r.s.directionMachineNow(ctx, id); got != "old-server" {
		t.Fatalf("expected the configured alias, got %q", got)
	}
	if !r.s.isFailoverEligibleOffline(ctx, "server", id) {
		t.Error("configured alias lost its durable root")
	}
	if r.s.isFailoverEligibleOffline(ctx, "backup-a", id) || r.s.isFailoverEligibleOffline(ctx, "server", "ordinary") {
		t.Fatal("alias authorized a different computer or conversation")
	}
	r.s.machineFallbackSweep(ctx, time.Now())
	b := machineFallbackBatches(t, r.s)
	if len(b) != 1 || b[0].Items[0].Machine != "server" || b[0].Items[0].ConversationID != id || b[0].MachineFallback.TargetMachine != target || b[0].Items[0].Target.Machine != target {
		t.Fatalf("wrong failover route: %+v", b)
	}
	// Only the configured name changes between admission and preparation.
	setSettings(t, r.s, func(cfg *Settings) { cfg.Fallbacks.SetMachines([]string{"old-backup"}) })
	conversationSwitchTestDrive(t, r.s, b[0].ID, map[string]string{id: convswitch.Switched})
	r.s.undeliveredPass(ctx, time.Now())
	waitFor(t, "backlog to reach "+target, func() bool {
		r.s.logicalHistory().LogicalSweep(ctx)
		return len(r.sendsOn(target)) != 0
	})
	return fmt.Sprint(r.sendsOn(target)[0]["text"])
}

func TestMachineFallbackMovesMainWhenOfflinePastThresholdAndDrainsUndelivered(t *testing.T) {
	r, ctx := offlineMain(t), t.Context()
	setSettings(t, r.s, func(cfg *Settings) { cfg.Leaders, cfg.MainMachineID = nil, "old-server" })
	keepForFailover(t, r.s, "main-chat")
	text := r.moveFromAlias(t, "main-chat", "backup-a", "We are shipping v2 this week.")
	c, err := r.d.LogicalConversation(ctx, "server", "main-chat")
	mustDo(t, err)
	if active, ok := c.Active(); !ok || active.MachineID != "backup-a" || c.Epoch != 2 {
		t.Fatalf("expected active segment on backup-a at epoch 2, got active=%+v epoch=%d", active, c.Epoch)
	}
	if !strings.Contains(text, "are you still there?") || !strings.Contains(text, "We are shipping v2 this week.") {
		t.Fatalf("expected drained message with persisted summary on backup-a, got: %s", text)
	}
}

func TestMachineFallbackMovesLeaderPreservesSupervisionAndDrainsRelay(t *testing.T) {
	r, ctx := offlineMain(t), t.Context()
	setSettings(t, r.s, func(cfg *Settings) { cfg.Leaders = []string{"leader-1"} })
	setDirections(t, r.s, map[string]*directionowner.Direction{"leader-1": {MachineID: "old-server", By: directionowner.ByUser}})
	quiesceRelaysBeforeRestore(t, r.s)
	r.supervisionOK["backup-a"] = false
	// Keep the cached revision in sync so the first failover wake can claim the head.
	_, err := r.s.queueRelayDurable("leader-1", relayMsg{
		From: "todo_42", Tool: superviseTool, Text: "Task T-42 finished and awaits review.", At: time.Now().Add(-time.Minute),
	})
	mustDo(t, err)
	text := r.moveFromAlias(t, "leader-1", "backup-b", "Supervising task T-42.")
	if !strings.Contains(text, "Task T-42 finished") {
		t.Fatalf("expected relay text on backup-b, got %s", text)
	}
	waitFor(t, "leader relay queue to drain", func() bool { return len(queuedRelays(r.s, "leader-1")) == 0 })
	todo := Todo{ID: "todo_42", Supervision: &Supervision{Supervisor: "leader-1"}}
	role, err := r.s.logicalHistory().LogicalRoleRequired(ctx, "server", "leader-1")
	mustDo(t, err)
	if !role || !r.s.isLeader(ctx, "leader-1") || r.s.effectiveSupervisor(ctx, r.s.settings(ctx), todo) != "leader-1" {
		t.Fatal("leader-1 lost supervision ownership")
	}
}

func TestMachineFallbackReconnectNoSplitBrainAndEpochFenceProtectsManualChange(t *testing.T) {
	r, ctx := offlineMain(t), t.Context()
	setSettings(t, r.s, func(cfg *Settings) { cfg.Leaders = nil })
	r.seedHistory(t, "server", "main-chat", "Original context.")
	r.s.machineFallbackSweep(ctx, time.Now())
	batches := machineFallbackBatches(t, r.s)
	if len(batches) != 1 {
		t.Fatalf("expected 1 failover batch, got %+v", batches)
	}
	conversationSwitchTestDrive(t, r.s, batches[0].ID, map[string]string{"main-chat": convswitch.Switched})

	r.setOnline("server", true)
	r.s.nodeConnectedAt(ctx, "server", time.Now())
	r.s.logicalHistory().LogicalSweep(ctx)

	if _, _, _, err := r.s.logicalCaller(ctx, "server", "main-chat"); err == nil {
		t.Fatalf("expected retired source segment on server to be rejected by logicalCaller")
	}
	c, err := r.d.LogicalConversation(ctx, "server", "main-chat")
	mustDo(t, err)
	active, _ := c.Active()
	lm, ls, _, err := r.s.logicalCaller(ctx, active.MachineID, active.SessionID)
	if err != nil || lm != "server" || ls != "main-chat" {
		t.Fatalf("expected active backup-a segment to authenticate as server/main-chat, got %s/%s err=%v", lm, ls, err)
	}
	waitFor(t, "retired segment server/main-chat to be closed on reconnect", func() bool {
		r.s.logicalHistory().LogicalSweep(ctx)
		return slices.Contains(r.closedSessions(), "server/main-chat")
	})

	// Replay the original plan as a new operation after the epoch changed.
	state, _, err := r.s.convswitch().Load(ctx)
	mustDo(t, err)
	stale := batches[0]
	stale.ID = "stale-failover"
	stale.Items[0].OperationID, stale.Items[0].Outcome = "stale-op", convswitch.Queued
	mustDo(t, r.s.convswitch().Submit(ctx, &state, stale))
	mustDo(t, r.s.convswitch().Advance(ctx, &state))

	if got := state.Batches[len(state.Batches)-1].Items[0].Outcome; got != convswitch.Refused {
		t.Fatalf("stale epoch: %s", got)
	}

	// Reconnecting the public root does not move the active segment back.
	setSettings(t, r.s, func(cfg *Settings) { cfg.Fallbacks.SetMachines([]string{"backup-a", "backup-b", "server"}) })
	r.s.machineFallbackSweep(ctx, time.Now())
	if len(machineFallbackBatches(t, r.s)) != len(state.Batches) {
		t.Fatal("moved back to the reconnected root")
	}
	r.seedHistory(t, active.MachineID, active.SessionID, "On the backup.")
	r.setOnline(active.MachineID, false)
	r.s.noteNodeOffline(active.MachineID, time.Now().Add(-10*time.Minute))
	r.s.machineFallbackSweep(ctx, time.Now())
	next := machineFallbackBatches(t, r.s)[len(state.Batches)]
	if next.MachineFallback.SourceMachine != active.MachineID || next.MachineFallback.TargetMachine != "backup-b" {
		t.Fatalf("wrong physical route: %+v", next.MachineFallback)
	}
	conversationSwitchTestDrive(t, r.s, next.ID, map[string]string{"main-chat": convswitch.Switched})
}

func TestMachineFallbackRevalidation(t *testing.T) {
	for _, change := range []string{
		"missing history", "unproven tail", "gap", "unknown source", "unknown engine", "reconnected", "new outage", "signed out",
		"revoked", "unreachable", "policy", "unhealthy", "changed main", "moved main", "changed execution", "new tail", "during prepare", "before activation",
	} {
		t.Run(change, func(t *testing.T) {
			r, ctx := offlineMain(t), t.Context()
			const id = "main-chat"
			missing := change == "missing history" || change == "unproven tail" || change == "gap"
			switch change {
			case "missing history":
			case "unproven tail", "gap":
				page := db.ConversationPage{MachineID: "server", SessionID: id, History: "original", Revision: 1, ThroughSeq: 2}
				if change == "gap" {
					page.FromSeq, page.Tail = 1, true
				}
				mustDo(t, r.d.PutConversationPage(ctx, page))
			default:
				r.seedHistory(t, "server", id, "context")
			}
			method := cmp.Or(map[string]string{"signed out": "assistant.segment.prepare", "policy": "assistant.segment.prepare", "during prepare": "assistant.segment.prepare", "before activation": "assistant.segment.retire"}[change], "assistant.segment.check")
			called := false
			r.f.beforeNodeCall(method, func(context.Context, DeviceCall) error {
				r.f.beforeNodeCall(method, nil)
				called = true
				switch change {
				case "signed out":
					return &rpc.Error{Code: proto.TurnErrorNotLoggedIn, Data: json.RawMessage(`{"delivered":"none"}`)}
				case "unknown source":
					r.f.mu.Lock()
					r.f.devices = slices.DeleteFunc(r.f.devices, func(d Device) bool { return d.ID == "server" })
					r.f.mu.Unlock()
				case "reconnected", "during prepare", "before activation":
					r.setOnline("server", true)
				case "unknown engine":
					r.f.setSessions("server", proto.Session{MachineID: "server", SessionID: id, Assistant: true, Launcher: "claude", SourceKind: proto.SourceRuntime})
				case "changed execution":
					r.f.setSessions("server", proto.Session{MachineID: "server", SessionID: id, Assistant: true, Launcher: "codex"})
				case "new outage":
					r.s.noteNodeOnline("server", time.Now().Add(-8*time.Minute))
					r.s.noteNodeOffline("server", time.Now().Add(-7*time.Minute))
				case "revoked":
					setSettings(t, r.s, func(cfg *Settings) { cfg.Fallbacks.SetMachines(nil) })
				case "changed main":
					setSettings(t, r.s, func(cfg *Settings) { cfg.Main = "new-main" })
				case "moved main":
					setSettings(t, r.s, func(cfg *Settings) { cfg.MainMachineID = "backup-b" })
				case "unreachable":
					r.f.mu.Lock()
					r.f.devices[1].Reachable = false
					r.f.mu.Unlock()
				case "policy":
					r.mu.Lock()
					r.supervisionOK["backup-a"], r.supervisionOK["backup-b"] = false, false
					r.mu.Unlock()
				case "unhealthy":
					r.s.models().RecordHealth(ctx, "backup-a", "claude", models.HealthResult{Err: "API Error: Individual quota reached. Resets in 12h.", Source: models.HealthSourceCheck})
				case "new tail":
					mustDo(t, r.d.PutConversationPage(ctx, db.ConversationPage{MachineID: "server", SessionID: id, History: "pg-gen-" + id, ExpectedHistory: "pg-gen-" + id, Revision: 101, FromSeq: 2, ThroughSeq: 3, Tail: true}))
				}
				return nil
			})
			r.s.machineFallbackSweep(ctx, time.Now())
			c, err := r.d.LogicalConversation(ctx, "server", id)
			mustDo(t, err)
			if c != nil && c.Switch != nil {
				mustDo(t, r.s.logicalHistory().AdvanceLogicalConversation(ctx, r.d, c))
			}
			state, err := r.s.convswitch().Refresh(ctx)
			mustDo(t, err)
			if missing {
				if called || len(state.Batches) != 0 {
					t.Fatal("planned a switch without a proven history boundary")
				}
			} else if !called || len(state.Batches) != 1 || state.Batches[0].Items[0].Outcome != convswitch.Refused {
				t.Fatalf("probe called=%v, batches=%+v", called, state.Batches)
			} else if change == "signed out" {
				r.s.machineFallbackSweep(ctx, time.Now().Add(time.Hour))
				if batches := machineFallbackBatches(t, r.s); len(batches) != 2 || batches[1].Items[0].Target == batches[0].Items[0].Target {
					t.Fatalf("expected a different backup after refusal: %+v", batches)
				}
			}
		})
	}
}

func TestMachineFallbackWakesOnlyAcceptedItems(t *testing.T) {
	r, ctx := offlineMain(t), t.Context()
	fleet := newFleetDevs()
	fleet.add("server", "server")
	fleet.setSessions("server", []proto.Session{{SessionID: "neighbor", Assistant: true, Status: proto.StatusIdle}})
	r.s.devs = fleet
	b := &r.s.relays
	batch := convswitch.ConversationSwitchBatch{CreatedAt: time.Now(), MachineFallback: &convswitch.ConversationSwitchMachineFallback{}}
	for _, id := range []string{"accepted", "refused"} {
		keepForFailover(t, r.s, id)
		batch.Items = append(batch.Items, convswitch.ConversationSwitchItem{Machine: "server", ConversationID: id, Outcome: convswitch.Switching})
	}
	b.mu.Lock()
	r.s.relayLocked(ctx)
	for _, item := range batch.Items {
		setQueueIn(&b.st.Queue, item.ConversationID, []relayMsg{{Text: "pending"}})
	}
	setQueueIn(&b.st.Queue, "neighbor", []relayMsg{{Text: "waiting", Due: time.Now().Add(time.Hour)}})
	b.tries.Restore(db.DeliveryTries{Wait: map[string]bool{"neighbor": true}, Failed: map[string]time.Time{"neighbor": time.Now(), "accepted": time.Now(), "refused": time.Now()}}, time.Time{}, 9, 9)
	b.mu.Unlock()
	state := convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{batch}}
	before, _ := r.s.keptMessages().Views(ctx)
	batch.Items[1].Outcome = convswitch.Refused
	if r.s.settleMachineFallbacks(ctx, &state, time.Now()) {
		t.Fatal("settled before acceptance")
	}
	batch.Items[0].Outcome = convswitch.Switched
	if !r.s.settleMachineFallbacks(ctx, &state, time.Now()) || r.s.settleMachineFallbacks(ctx, &state, time.Now()) {
		t.Fatal("expected one settlement")
	}
	after, _ := r.s.keptMessages().Views(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, id := range []string{"accepted", "refused"} {
		want := id == "accepted"
		if !relayFacts(r.s).Wait["neighbor"] || relayFacts(r.s).Failed[id].IsZero() != want || after[id][0].NextAt.Before(before[id][0].NextAt) != want {
			t.Fatalf("incorrect wake for %s", id)
		}
	}
}

func TestMachineFallbackDoesNotMove(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backups []string
		minutes int
	}{{"empty list", nil, 5}, {"below threshold", []string{"backup-a"}, 20}} {
		t.Run(tc.name, func(t *testing.T) {
			r, ctx := offlineMain(t), t.Context()
			setSettings(t, r.s, func(cfg *Settings) {
				cfg.Fallbacks.SetMachines(tc.backups)
				cfg.Fallbacks.SetMachineMinutes(tc.minutes)
			})
			r.seedHistory(t, "server", "main-chat", "Context.")
			r.s.machineFallbackSweep(ctx, time.Now())
			if batches := machineFallbackBatches(t, r.s); len(batches) != 0 {
				t.Fatalf("expected no failover batches, got %+v", batches)
			}
			if got := r.s.schedule().TaskMachine(ctx, schedule.Task{ID: "t1"}); got != "server" {
				t.Fatalf("expected taskMachine to remain server, got %q", got)
			}
		})
	}
}

func TestMachineFallbackScheduleRoutineFallback(t *testing.T) {
	r, ctx := offlineMain(t), t.Context()
	setSettings(t, r.s, func(cfg *Settings) { cfg.Fallbacks.SetMachines([]string{"work-pc", "backup-a", "backup-b"}) })
	// Unbound routine falls back to work-pc (legacy WorkMachines is treated as personal).
	if got := r.s.schedule().TaskMachine(ctx, schedule.Task{ID: "unbound"}); got != "work-pc" {
		t.Fatalf("expected unbound routine to fall back to work-pc, got %q", got)
	}
	for _, pinned := range []schedule.Task{{ID: "pinned-machine", ExecutionMachineID: "server"}, {ID: "pinned-cwd", Cwd: "/tmp/repo"}} {
		if got := r.s.schedule().TaskMachine(ctx, pinned); got != "server" {
			t.Fatalf("expected %s to stay on server, got %q", pinned.ID, got)
		}
	}
}

func TestMachineFallbackSettingsValidation(t *testing.T) {
	r, ctx := newMachineFallbackRig(t), t.Context()
	// Accept a computer listed in legacy WorkMachines (treated as personal).
	if ch, err := r.s.setMachineFallbacks(ctx, json.RawMessage(`["work-pc"]`)); err != nil || ch == nil || ch.apply == nil {
		t.Fatalf("expected legacy work machine to be accepted: ch=%+v err=%v", ch, err)
	}
	if _, err := r.s.setMachineFallbacks(ctx, json.RawMessage(`["no-such-pc"]`)); err == nil {
		t.Fatalf("expected unknown machine to be rejected")
	}
	ch, err := r.s.setMachineFallbacks(ctx, json.RawMessage(`["backup-a", "backup-b", "backup-a"]`))
	if err != nil || ch == nil || ch.apply == nil {
		t.Fatalf("setMachineFallbacks valid: ch=%+v err=%v", ch, err)
	}
	_, err = ch.apply(ctx)
	mustDo(t, err)
	if got := r.s.settings(ctx).Fallbacks.Machines(); len(got) != 2 || got[0] != "backup-a" || got[1] != "backup-b" {
		t.Fatalf("saved machine_fallbacks: %+v", got)
	}
	if _, err := r.s.setMachineFallbackMinutes(ctx, json.RawMessage(`0`)); err == nil {
		t.Fatalf("expected 0 minutes to be rejected")
	}
	if _, err := r.s.setMachineFallbackMinutes(ctx, json.RawMessage(`1441`)); err == nil {
		t.Fatalf("expected 1441 minutes to be rejected")
	}
	mch, err := r.s.setMachineFallbackMinutes(ctx, json.RawMessage(`7`))
	if err != nil || mch == nil || mch.apply == nil {
		t.Fatalf("setMachineFallbackMinutes valid: ch=%+v err=%v", mch, err)
	}
	_, err = mch.apply(ctx)
	mustDo(t, err)
	if got := r.s.settings(ctx).Fallbacks.MachineMinutes(); got != 7 {
		t.Fatalf("saved machine_fallback_minutes: got %d, want 7", got)
	}
}
