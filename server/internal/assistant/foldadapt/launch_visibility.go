package foldadapt

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// LaunchCanExpand reports whether a new conversation can safely receive a retained-event summary.
// The recipient session is not known yet, so any non-ordinary role rule or session rule fails closed.
func LaunchCanExpand(policy *assistantwire.ToolVisibilityPolicies, ready, reserve, read bool, now time.Time) bool {
	if !ready || !reserve || !read || policy == nil || len(policy.Sessions) > 0 {
		return false
	}
	for role := range policy.Roles {
		if role != assistantwire.ToolRoleOrdinary {
			return false
		}
	}
	decision := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityCheck}
	ApplyVisibilityRule(&decision, policy.Roles[assistantwire.ToolRoleOrdinary], now)
	return decision.Allows(assistantwire.ExpandEventTool)
}
