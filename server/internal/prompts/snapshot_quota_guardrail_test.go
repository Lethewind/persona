package prompts

import (
	"strings"
	"testing"
	"time"
)

func TestSnapshotQuotaGuardrailRenderingOmitsFinePercentages(t *testing.T) {
	now := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	quota := &SnapshotQuota{Guardrails: []SnapshotQuotaGuardrail{
		{Provider: "example", Level: "pause_background", Warning: true},
	}}
	text := RenderSnapshot(Snapshot{Now: now, Zone: "UTC", Quota: quota})
	if !strings.Contains(text, "just to check): example guardrail pause_background (warning)\n") {
		t.Fatalf("rendered snapshot lacks the coarse guardrail: %q", text)
	}
	if strings.Contains(text, "observed_percent") || strings.Contains(text, "70.1") {
		t.Fatalf("fine guardrail data leaked into the prompt: %q", text)
	}
}

func TestSnapshotQuotaGuardrailSeparators(t *testing.T) {
	q := SnapshotQuota{Guardrails: []SnapshotQuotaGuardrail{
		{Provider: "first", Level: "pause_background", Warning: true},
		{Provider: "second", Level: "interactive_only"},
	}}
	const warnings = "first guardrail pause_background (warning) | second guardrail interactive_only"
	if line := render("assistant/snapshot_quota", q); line != warnings {
		t.Fatalf("guardrails alone = %q", line)
	}
	q.Accounts = []SnapshotQuotaAccount{{Name: "account"}}
	if line := render("assistant/snapshot_quota", q); line != "account | "+warnings {
		t.Fatalf("guardrails after accounts = %q", line)
	}
	q.More = 1
	if line := render("assistant/snapshot_quota", q); line != "account | 1 more account | "+warnings {
		t.Fatalf("guardrails after count = %q", line)
	}
}
