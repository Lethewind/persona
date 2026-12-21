package supervisepure

import (
	"strings"
	"testing"
)

func TestDeliveryHoldAcceptError(t *testing.T) {
	t.Run("refuses_live_supervisor_hold", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			told     bool
			wantHint string
		}{
			{"signaled", true, "already signaled to its supervisor (delivery_hold)"},
			{"unreviewed", false, "unreviewed supervisor delivery hold"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := DeliveryHoldAcceptError("todo_1", true, "supervisor", "Approve docs/plan.md", tc.told, "looks fine", "")
				if err == nil {
					t.Fatal("expected refusal error, got nil")
				}
				msg := err.Error()
				for _, want := range []string{"todo_1", tc.wantHint, "Approve docs/plan.md", "needs_user", "parked", "rework", "stale marker:"} {
					if !strings.Contains(msg, want) {
						t.Errorf("error %q missing %q", msg, want)
					}
				}
			})
		}
	})

	t.Run("allows_non_supervisor_or_unheld", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			held    bool
			unblock string
		}{
			{"not_held", false, "supervisor"},
			{"owner_hold", true, "user"},
			{"agent_hold", true, "agent"},
			{"other_hold", true, "other"},
			{"empty_unblock", true, ""},
		} {
			if err := DeliveryHoldAcceptError("todo_1", tc.held, tc.unblock, "gate", true, "", ""); err != nil {
				t.Errorf("%s: unexpected error %v", tc.name, err)
			}
		}
	})

	t.Run("stale_marker_escape", func(t *testing.T) {
		for _, note := range []string{
			"stale marker: approval already recorded in issue #10",
			"- Stale hold: plan superseded by merged PR",
			"false positive: marker was an example in docs",
			"标记已过期：用户已在群里批准执行",
			"误报：文件内仅列出历史状态",
		} {
			if err := DeliveryHoldAcceptError("todo_1", true, "supervisor", "gate", true, note, ""); err != nil {
				t.Errorf("expected escape %q to pass, got %v", note, err)
			}
		}
		for _, bad := range []string{
			"stale marker:",
			"stale marker:   ",
			"The marker seems stale so accepting anyway",
			"标记已过期：",
			"looks done",
		} {
			if err := DeliveryHoldAcceptError("todo_1", true, "supervisor", "gate", true, bad, ""); err == nil {
				t.Errorf("expected non-escape %q to be refused", bad)
			}
		}
	})

	t.Run("leader_guidance_omits_unsupported_actions", func(t *testing.T) {
		err := LeaderDeliveryHoldAcceptError("todo_w", true, "supervisor", "Approve docs/worker.md", true, "done", "")
		if err == nil {
			t.Fatal("expected leader refusal error, got nil")
		}
		msg := err.Error()
		for _, want := range []string{"todo_w", "Approve docs/worker.md", "needs_user", "rework", "stale marker:"} {
			if !strings.Contains(msg, want) {
				t.Errorf("leader error %q missing %q", msg, want)
			}
		}
		for _, bad := range []string{"parked", "user_check"} {
			if strings.Contains(msg, bad) {
				t.Errorf("leader error %q should not mention %q", msg, bad)
			}
		}
		if err := LeaderDeliveryHoldAcceptError("todo_w", true, "supervisor", "Approve docs/worker.md", true, "stale marker: resolved", ""); err != nil {
			t.Errorf("leader stale-marker escape should pass, got %v", err)
		}
	})
}
