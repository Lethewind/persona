package foldadapt

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestLaunchCanExpandFailsClosedForRestrictedRecipients(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name    string
		policy  *assistantwire.ToolVisibilityPolicies
		ready   bool
		reserve bool
		read    bool
		want    bool
	}{
		{name: "open ordinary launch", policy: &assistantwire.ToolVisibilityPolicies{}, ready: true, reserve: true, read: true, want: true},
		{name: "ordinary deny rule", policy: &assistantwire.ToolVisibilityPolicies{Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
			assistantwire.ToolRoleOrdinary: {Denylist: []string{assistantwire.ExpandEventTool}},
		}}, ready: true, reserve: true, read: true},
		{name: "non-ordinary role rule fails closed", policy: &assistantwire.ToolVisibilityPolicies{Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
			assistantwire.ToolRoleLeader: {},
		}}, ready: true, reserve: true, read: true},
		{name: "session rule fails closed", policy: &assistantwire.ToolVisibilityPolicies{
			Sessions: make([]assistantwire.SessionToolVisibility, 1),
		}, ready: true, reserve: true, read: true},
		{name: "visibility unavailable", policy: &assistantwire.ToolVisibilityPolicies{}, reserve: true, read: true},
		{name: "reserve unavailable", policy: &assistantwire.ToolVisibilityPolicies{}, ready: true, read: true},
		{name: "read unavailable", policy: &assistantwire.ToolVisibilityPolicies{}, ready: true, reserve: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := LaunchCanExpand(tc.policy, tc.ready, tc.reserve, tc.read, now); got != tc.want {
				t.Fatalf("LaunchCanExpand = %v, want %v", got, tc.want)
			}
		})
	}
}
