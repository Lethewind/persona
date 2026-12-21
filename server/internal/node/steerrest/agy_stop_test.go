package steerrest

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestAgyStopAllow_BackgroundHeldWorking is the deterministic node-adapter
// regression for #32423: a Working row whose only hold is a background
// projection and with no active foreground driving call is allowed to forward
// stop_background. The ambiguous Working row (background tasks but no positive
// held projection) stays fail-closed, matching the pinned root test.
func TestAgyStopAllow_BackgroundHeldWorking(t *testing.T) {
	tests := []struct {
		name       string
		row        proto.Session
		turnActive bool
		wantAllow  bool
		wantReason string
	}{
		{
			name: "background_waiting_working_not_turn_active_allows",
			row: proto.Session{
				Status:            proto.StatusWorking,
				BackgroundWaiting: true,
			},
			wantAllow:  true,
			wantReason: "allow_stop_background",
		},
		{
			name: "background_working_working_allows",
			row: proto.Session{
				Status:            proto.StatusWorking,
				BackgroundWorking: true,
				BackgroundWaiting: false,
			},
			wantAllow:  true,
			wantReason: "allow_stop_background",
		},
		{
			// The real Node registry row: runtime.sessions carries the live
			// Background task list but neither Hub projection flag is set.
			name: "raw_working_with_live_background_task_allows",
			row: proto.Session{
				Status: proto.StatusWorking,
				Background: []proto.BackgroundTask{{
					ID: "task-1", Kind: proto.BackgroundTaskKindShell, Command: "make check",
				}},
			},
			wantAllow:  true,
			wantReason: "allow_stop_background",
		},
		{
			name: "raw_working_background_task_with_turn_active_denies",
			row: proto.Session{
				Status: proto.StatusWorking,
				Background: []proto.BackgroundTask{{
					ID: "task-1", Kind: proto.BackgroundTaskKindShell, Command: "make check",
				}},
			},
			turnActive: true,
			wantAllow:  false,
			wantReason: "busy_reason_turn",
		},
		{
			// Daemons outlive the turn and are excluded from the blocking set;
			// a Working row held only by a daemon stays ambiguous and fail-closed.
			name: "raw_working_daemon_only_denies",
			row: proto.Session{
				Status: proto.StatusWorking,
				Background: []proto.BackgroundTask{{
					ID: "svc-1", Kind: proto.BackgroundTaskKindShell, Command: "serve", Daemon: true,
				}},
			},
			wantAllow:  false,
			wantReason: "busy_reason_turn",
		},
		{
			name: "background_held_but_foreground_turn_active_denies",
			row: proto.Session{
				Status:            proto.StatusWorking,
				BackgroundWaiting: true,
			},
			turnActive: true,
			wantAllow:  false,
			wantReason: "busy_reason_turn",
		},
		{
			name: "ambiguous_working_without_held_projection_denies",
			row: proto.Session{
				Status: proto.StatusWorking,
			},
			wantAllow:  false,
			wantReason: "busy_reason_turn",
		},
		{
			name: "blocked_approval_always_denies_even_if_background_held",
			row: proto.Session{
				Status:            proto.StatusBlocked,
				BackgroundWaiting: true,
			},
			wantAllow:  false,
			wantReason: "busy_reason_approval",
		},
		{
			name: "pending_interactions_denies",
			row: proto.Session{
				Status:              proto.StatusWorking,
				BackgroundWorking:   true,
				PendingInteractions: 1,
			},
			wantAllow:  false,
			wantReason: "busy_reason_approval",
		},
		{
			name:       "done_allows",
			row:        proto.Session{Status: proto.StatusDone},
			wantAllow:  true,
			wantReason: "allow_stop_background",
		},
		{
			name:       "idle_allows",
			row:        proto.Session{Status: proto.StatusIdle},
			wantAllow:  true,
			wantReason: "allow_stop_background",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := AgyStopAllow(tc.row, tc.turnActive); got != tc.wantAllow {
				t.Fatalf("AgyStopAllow=%v, want %v", got, tc.wantAllow)
			}
			d := decideAgyStop(tc.row, tc.turnActive)
			if d.Allowed() != tc.wantAllow || d.Reason().String() != tc.wantReason {
				t.Fatalf("decision allow=%v reason=%q, want allow=%v reason=%q",
					d.Allowed(), d.Reason(), tc.wantAllow, tc.wantReason)
			}
		})
	}
}
