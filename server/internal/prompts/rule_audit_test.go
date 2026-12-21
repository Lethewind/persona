package prompts

import (
	"os"
	"strings"
	"testing"
)

func TestRuleAuditGoldens(t *testing.T) {
	for name, got := range map[string]string{
		"rule_audit":      RenderRuleAudit(),
		"rule_correction": RenderRuleCorrection(`{"rule_id":"sample","count":2}`),
	} {
		raw, err := os.ReadFile("testdata/" + name + ".golden")
		if err != nil || got != strings.TrimSuffix(string(raw), "\n") {
			t.Fatalf("%s prompt changed: %q (%v)", name, got, err)
		}
	}
}
