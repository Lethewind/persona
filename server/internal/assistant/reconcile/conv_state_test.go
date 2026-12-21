package reconcile_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDeriveConversationStateMatrix(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	pendingSwitch := &proto.SessionPending{PendingSwitch: &proto.PendingSwitch{Launcher: "codex", At: now}}
	waitingInput := []proto.UndeliveredMessage{{ID: "m1", State: proto.UndeliveredWaiting, Reason: proto.UndeliveredQueued}}
	bgSubagent := []proto.Subagent{{ID: "sub1", Running: true}}

	cases := []struct {
		name                 string
		row                  proto.Session
		pendingInteract      bool
		managerQueued        int
		managerQueueKnown    bool
		draining             bool
		logicalSwitchPending bool
		userPaused           bool
		patrolRecovering     bool
		patrolBlocker        string
		wantState            reconcile.ExecutionState
		wantReason           string
		wantQueued           int
		wantRuntimeQ         int
		wantManagerQ         int
		wantNeedsYou         bool
		wantSwitchBlk        bool
		wantBusySwitch       bool
		wantDrain            bool
		wantSuppress         bool
		wantListMark         string
		wantReadSuffix       string
	}{
		{
			name:              "idle",
			row:               proto.Session{Status: proto.StatusIdle, State: proto.StateIdle},
			managerQueueKnown: true,
			wantState:         reconcile.StateIdle,
			wantReason:        "",
			wantDrain:         true,
			wantSuppress:      false,
			wantListMark:      "",
			wantReadSuffix:    "",
		},
		{
			name:              "idle_later_only_queued_relayed_with_authoritative_empty_manager_queue",
			row:               proto.Session{Status: proto.StatusIdle, State: proto.StateIdle, Queued: []string{"来自「Peer」（不唤醒）：fyi"}, QueuedRelayed: 1},
			managerQueued:     0,
			managerQueueKnown: true,
			wantState:         reconcile.StateIdle,
			wantReason:        "",
			wantQueued:        0,
			wantRuntimeQ:      0,
			wantManagerQ:      0,
			wantSwitchBlk:     true,
			wantBusySwitch:    true,
			wantDrain:         true,
			wantSuppress:      false,
			wantListMark:      "",
			wantReadSuffix:    "",
		},
		{
			name:              "paused_unknown_manager_queue_falls_back_to_queued_relayed",
			row:               proto.Session{Status: proto.StatusIdle, State: proto.StateIdle, Queued: []string{"督办消息"}, QueuedRelayed: 1},
			managerQueueKnown: false,
			wantState:         reconcile.StatePaused,
			wantReason:        "manager_queue_waiting",
			wantQueued:        1,
			wantRuntimeQ:      0,
			wantManagerQ:      1,
			wantSwitchBlk:     true,
			wantBusySwitch:    true,
			wantDrain:         true,
			wantSuppress:      false,
			wantListMark:      "paused",
			wantReadSuffix:    " · execution=paused, queued=1, reason=manager_queue_waiting",
		},
		{
			name:           "running_pure_working_preserves_fresh_segment_queue_contract",
			row:            proto.Session{Status: proto.StatusWorking, State: proto.StateWorking},
			wantState:      reconcile.StateRunning,
			wantReason:     "turn_running",
			wantSwitchBlk:  false,
			wantBusySwitch: true,
			wantDrain:      false,
			wantSuppress:   false,
		},
		{
			name:           "running_working_with_runtime_queue_blocks_switch_and_suppresses_direct_send",
			row:            proto.Session{Status: proto.StatusWorking, State: proto.StateWorking, Queued: []string{"next"}},
			wantState:      reconcile.StateRunning,
			wantReason:     "turn_running",
			wantQueued:     1,
			wantRuntimeQ:   1,
			wantSwitchBlk:  true,
			wantBusySwitch: true,
			wantDrain:      false,
			wantSuppress:   true,
		},
		{
			name:           "running_starting",
			row:            proto.Session{Status: proto.StatusIdle, Starting: true},
			wantState:      reconcile.StateRunning,
			wantReason:     "session_starting",
			wantSwitchBlk:  true,
			wantBusySwitch: true,
			wantDrain:      false,
		},
		{
			name:           "running_background",
			row:            proto.Session{Status: proto.StatusDone, Subagents: bgSubagent},
			wantState:      reconcile.StateRunning,
			wantReason:     "background_running",
			wantSwitchBlk:  true,
			wantBusySwitch: true,
			wantDrain:      false,
		},
		{
			name:           "running_compaction",
			row:            proto.Session{Status: proto.StatusIdle, Compaction: &proto.Compaction{State: proto.CompactionRunning}},
			wantState:      reconcile.StateRunning,
			wantReason:     "compaction_running",
			wantSwitchBlk:  true,
			wantBusySwitch: true,
			wantDrain:      false,
		},
		{
			name:           "recovering_pending_switch",
			row:            proto.Session{Status: proto.StatusIdle, State: proto.StateIdle, SessionPending: pendingSwitch},
			wantState:      reconcile.StateRecovering,
			wantReason:     "switch_pending",
			wantDrain:      false,
			wantListMark:   "recovering",
			wantReadSuffix: " · execution=recovering, queued=0, reason=switch_pending",
		},
		{
			name:                 "recovering_logical_switch_pending",
			row:                  proto.Session{Status: proto.StatusIdle, State: proto.StateIdle},
			logicalSwitchPending: true,
			wantState:            reconcile.StateRecovering,
			wantReason:           "switch_pending",
			wantDrain:            false,
			wantListMark:         "recovering",
			wantReadSuffix:       " · execution=recovering, queued=0, reason=switch_pending",
		},
		{
			name:             "recovering_patrol_recovering_suppresses_concurrent_direct_send",
			row:              proto.Session{Status: proto.StatusIdle, State: proto.StateIdle, Queued: []string{"wake"}},
			patrolRecovering: true,
			wantState:        reconcile.StateRecovering,
			wantReason:       "patrol_recovering",
			wantQueued:       1,
			wantRuntimeQ:     1,
			wantSwitchBlk:    true,
			wantBusySwitch:   true,
			wantDrain:        false,
			wantSuppress:     true,
			wantListMark:     "recovering",
			wantReadSuffix:   " · execution=recovering, queued=1, reason=patrol_recovering",
		},
		{
			name:              "recovering_draining",
			row:               proto.Session{Status: proto.StatusIdle, State: proto.StateIdle},
			managerQueued:     1,
			managerQueueKnown: true,
			draining:          true,
			wantState:         reconcile.StateRecovering,
			wantReason:        "relay_draining",
			wantQueued:        1,
			wantManagerQ:      1,
			wantSwitchBlk:     true,
			wantBusySwitch:    true,
			wantDrain:         false,
			wantSuppress:      false,
			wantListMark:      "recovering",
			wantReadSuffix:    " · execution=recovering, queued=1, reason=relay_draining",
		},
		{
			name:           "recovering_undelivered_input",
			row:            proto.Session{Status: proto.StatusIdle, State: proto.StateIdle, Undelivered: &waitingInput},
			wantState:      reconcile.StateRecovering,
			wantReason:     "input_delivery_pending",
			wantDrain:      false,
			wantSuppress:   false,
			wantListMark:   "recovering",
			wantReadSuffix: " · execution=recovering, queued=0, reason=input_delivery_pending",
		},
		{
			name:           "recovering_undelivered_with_runtime_queue_still_suppresses",
			row:            proto.Session{Status: proto.StatusIdle, State: proto.StateIdle, Queued: []string{"stuck item"}, Undelivered: &waitingInput},
			wantState:      reconcile.StateRecovering,
			wantReason:     "input_delivery_pending",
			wantQueued:     1,
			wantRuntimeQ:   1,
			wantSwitchBlk:  true,
			wantBusySwitch: true,
			wantDrain:      false,
			wantSuppress:   true,
			wantListMark:   "recovering",
			wantReadSuffix: " · execution=recovering, queued=1, reason=input_delivery_pending",
		},
		{
			name:           "paused_sigkill_runtime_queue",
			row:            proto.Session{Status: proto.StatusIdle, State: proto.StateIdle, Queued: []string{"stuck item"}, QueuedRelayed: 0},
			wantState:      reconcile.StatePaused,
			wantReason:     "runtime_queue_paused",
			wantQueued:     1,
			wantRuntimeQ:   1,
			wantSwitchBlk:  true,
			wantBusySwitch: true,
			wantDrain:      false,
			wantSuppress:   true,
			wantListMark:   "paused",
			wantReadSuffix: " · execution=paused, queued=1, reason=runtime_queue_paused",
		},
		{
			name:              "paused_manager_queue_only_still_accepts_drain",
			row:               proto.Session{Status: proto.StatusIdle, State: proto.StateIdle, Queued: []string{"督办消息"}, QueuedRelayed: 1},
			managerQueued:     1,
			managerQueueKnown: true,
			wantState:         reconcile.StatePaused,
			wantReason:        "manager_queue_waiting",
			wantQueued:        1,
			wantRuntimeQ:      0,
			wantManagerQ:      1,
			wantSwitchBlk:     true,
			wantBusySwitch:    true,
			wantDrain:         true,
			wantSuppress:      false,
			wantListMark:      "paused",
			wantReadSuffix:    " · execution=paused, queued=1, reason=manager_queue_waiting",
		},
		{
			name:              "paused_user_paused_suppresses_drain",
			row:               proto.Session{Status: proto.StatusIdle, State: proto.StateIdle},
			managerQueued:     2,
			managerQueueKnown: true,
			userPaused:        true,
			wantState:         reconcile.StatePaused,
			wantReason:        "user_paused",
			wantQueued:        2,
			wantManagerQ:      2,
			wantSwitchBlk:     true,
			wantBusySwitch:    true,
			wantDrain:         false,
			wantSuppress:      true,
			wantListMark:      "paused",
			wantReadSuffix:    " · execution=paused, queued=2, reason=user_paused",
		},
		{
			name:           "blocked_pending_interaction_does_not_freeze_manager_drain",
			row:            proto.Session{Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 1},
			wantState:      reconcile.StateBlocked,
			wantReason:     "pending_interaction",
			wantNeedsYou:   true,
			wantSwitchBlk:  true,
			wantBusySwitch: true,
			wantDrain:      false,
			wantSuppress:   false,
			wantListMark:   "blocked",
			wantReadSuffix: "",
		},
		{
			name:           "blocked_status_blocked_without_needs_you_preserves_reason_blocked_and_drain",
			row:            proto.Session{Status: proto.StatusBlocked},
			wantState:      reconcile.StateBlocked,
			wantReason:     "session_blocked",
			wantNeedsYou:   false,
			wantSwitchBlk:  true,
			wantBusySwitch: true,
			wantDrain:      false,
			wantSuppress:   false,
			wantListMark:   "blocked",
			wantReadSuffix: " · execution=blocked, queued=0, reason=session_blocked",
		},
		{
			name:           "blocked_patrol_isolation_zero_popup_friction",
			row:            proto.Session{Status: proto.StatusIdle, State: proto.StateIdle, Queued: []string{"stuck item"}},
			patrolBlocker:  reconcile.ReasonMissingResumeKeyReviewRequired,
			wantState:      reconcile.StateBlocked,
			wantReason:     reconcile.ReasonMissingResumeKeyReviewRequired,
			wantQueued:     1,
			wantRuntimeQ:   1,
			wantNeedsYou:   false,
			wantSwitchBlk:  true,
			wantBusySwitch: true,
			wantDrain:      false,
			wantSuppress:   true,
			wantListMark:   "blocked",
			wantReadSuffix: " · execution=blocked, queued=1, reason=missing_resume_key_review_required",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sig := reconcile.NewConversationSignals(
				tc.row,
				tc.pendingInteract,
				tc.managerQueued,
				tc.managerQueueKnown,
				tc.draining,
				tc.logicalSwitchPending,
				tc.userPaused,
				tc.patrolRecovering,
				tc.patrolBlocker,
			)
			view := reconcile.DeriveConversationState(sig)
			if view.State() != tc.wantState || !view.State().Valid() {
				t.Fatalf("State = %q, want %q", view.State().String(), tc.wantState.String())
			}
			if view.Reason() != tc.wantReason {
				t.Fatalf("Reason = %q, want %q", view.Reason(), tc.wantReason)
			}
			if view.QueuedTotal() != tc.wantQueued || view.RuntimeQueued() != tc.wantRuntimeQ || view.ManagerQueued() != tc.wantManagerQ {
				t.Fatalf("queues = (total=%d rt=%d mgr=%d), want (%d %d %d)",
					view.QueuedTotal(), view.RuntimeQueued(), view.ManagerQueued(),
					tc.wantQueued, tc.wantRuntimeQ, tc.wantManagerQ)
			}
			if view.NeedsYou() != tc.wantNeedsYou || view.SwitchBlocked() != tc.wantSwitchBlk || view.BusyForSwitch() != tc.wantBusySwitch {
				t.Fatalf("switch flags = (needsYou=%v blocked=%v busy=%v), want (%v %v %v)",
					view.NeedsYou(), view.SwitchBlocked(), view.BusyForSwitch(),
					tc.wantNeedsYou, tc.wantSwitchBlk, tc.wantBusySwitch)
			}
			if view.AcceptsDrain() != tc.wantDrain || view.SuppressDirectSend() != tc.wantSuppress {
				t.Fatalf("drain flags = (accepts=%v suppress=%v), want (%v %v)",
					view.AcceptsDrain(), view.SuppressDirectSend(), tc.wantDrain, tc.wantSuppress)
			}
			if got := view.ListMark(); got != tc.wantListMark {
				t.Fatalf("ListMark = %q, want %q", got, tc.wantListMark)
			}
			if got := view.ReadHeaderSuffix(tc.row.State); got != tc.wantReadSuffix {
				t.Fatalf("ReadHeaderSuffix(%q) = %q, want %q", tc.row.State, got, tc.wantReadSuffix)
			}
		})
	}
}
