package memsrc

import (
	"regexp"
	"strings"
	"testing"
)

func TestV07SyntheticIDStrictHubRegexAndStability(t *testing.T) {
	hubIDRe := regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

	cases := []struct {
		name string
		kind string
		key  string
	}{
		{"project_rules_ascii", "project:rules", "demo-service"},
		{"project_rules_non_ascii", "project:rules", "示例项目-核心平台/模块A"},
		{"project_anchors_spaces_punct", "project:anchors", "repo / alpha & beta (v2)!"},
		{"repo_non_ascii_basename", "repo", "文档仓库_2026"},
		{"portrait_guardrail", "portrait:guardrail", "pt-0123456789"},
		{"empty_kind_and_key", "", ""},
		{"punct_only_kind", "---:::...", "key-1"},
		{"non_ascii_kind", "项目:规则", "key-2"},
		{"very_long_kind_and_key", strings.Repeat("segment:", 30), strings.Repeat("long-key-value-", 40)},
		{"whitespace_trimmed_equivalently", "  project:rules  ", "  alpha-service  "},
	}

	seen := map[string]string{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id1 := syntheticID(tc.kind, tc.key)
			id2 := SyntheticID(tc.kind, tc.key)
			if id1 != id2 {
				t.Fatalf("unstable ID: %q != %q", id1, id2)
			}
			if !hubIDRe.MatchString(id1) || !ValidID(id1) {
				t.Fatalf("ID %q violates Hub regex %s (len=%d)", id1, hubIDRe.String(), len(id1))
			}
			if len(id1) > 128 {
				t.Fatalf("ID length %d exceeds 128: %q", len(id1), id1)
			}
			if prev, dup := seen[id1]; dup {
				t.Fatalf("collision between %s and %s: %q", prev, tc.name, id1)
			}
			seen[id1] = tc.name
		})
	}

	// Trimming whitespace produces identical stable IDs.
	if a, b := syntheticID("project:rules", "alpha-service"), syntheticID(" project:rules ", " alpha-service "); a != b {
		t.Fatalf("whitespace trimming mismatch: %q vs %q", a, b)
	}
	// Distinct non-ASCII kinds that both sanitize to "syn" still produce distinct hashes.
	if a, b := syntheticID("类别甲", "same-key"), syntheticID("类别乙", "same-key"); a == b {
		t.Fatalf("distinct non-ASCII kinds collided: %q", a)
	}
}
