package usagequota_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestApplyClaudeLocalPlanMatrix is the pure apply/name matrix split out of the
// node root's TestReadClaudeLocalPlanAndApply (#33387, W10-1b4). The root test
// keeps the filesystem/stat-cache half; these assertions run directly against
// the exported rule with no Node or filesystem host. Every case and message is
// preserved verbatim from the root block.
func TestApplyClaudeLocalPlanMatrix(t *testing.T) {
	// applyClaudeLocalPlan fills empty plans, refines matching families, prefers explicit planDisplayName,
	// and preserves an unrelated CLI plan when local only has an inferred tier.
	empty := proto.UsageAccount{Provider: "claude", Name: "Claude"}
	usagequota.ApplyClaudeLocalPlan(&empty, "max 20x", false, "")
	if empty.Plan != "max 20x" || empty.Name != "Claude Max 20x" {
		t.Errorf("empty account = %+v", empty)
	}
	maxAcct := proto.UsageAccount{Provider: "claude", Name: "Claude Max", Plan: "max"}
	usagequota.ApplyClaudeLocalPlan(&maxAcct, "ultra", true, "")
	if maxAcct.Plan != "ultra" || maxAcct.Name != "Claude Ultra" {
		t.Errorf("displayName override = %+v", maxAcct)
	}
	maxFamily := proto.UsageAccount{Provider: "claude", Name: "Claude Max", Plan: "max"}
	usagequota.ApplyClaudeLocalPlan(&maxFamily, "max 20x", false, "")
	if maxFamily.Plan != "max 20x" || maxFamily.Name != "Claude Max 20x" {
		t.Errorf("family refinement = %+v", maxFamily)
	}
	proAcct := proto.UsageAccount{Provider: "claude", Name: "Claude Pro", Plan: "pro"}
	usagequota.ApplyClaudeLocalPlan(&proAcct, "max", false, "")
	if proAcct.Plan != "pro" || proAcct.Name != "Claude Pro" {
		t.Errorf("unrelated non-display local tier overwrote CLI plan: %+v", proAcct)
	}
	// A generic same-family planDisplayName ("max") must never downgrade a more specific tier ("max 20x").
	max20x := proto.UsageAccount{Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x"}
	usagequota.ApplyClaudeLocalPlan(&max20x, "max", true, "")
	if max20x.Plan != "max 20x" || max20x.Name != "Claude Max 20x" {
		t.Errorf("generic same-family planDisplayName downgraded tier: %+v", max20x)
	}
}
