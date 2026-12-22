package proto

import (
	"strconv"
	"strings"
	"testing"
)

func TestValidModelID(t *testing.T) {
	for _, ok := range []string{
		"opus", "glm-5", "vendor/model-x", "opus[1m]", "claude-opus-4-6[1m]", "qwen3:32b", "claude-x@20250101",
		"gpt-5.1-codex", "meta-llama/Llama-3.1-8B-Instruct", "a_b", "7b",
		"~anthropic/claude-opus-latest", "~anthropic/claude-sonnet-latest[1m]", "~openai/gpt-mini-latest", "~x",
		"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-x-v1:0",
		strings.Repeat("a", MaxModelIDLen),
	} {
		if !ValidModelID(ok) {
			t.Errorf("ValidModelID(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{
		"", " ", "opus ", " opus", "a b", "a\tb", "a\nb", "a\rb", "a\x00b", "a\x7fb",
		"-x", "--dangerously-skip-permissions", ".hidden", "/abs", "[1m]", "_x",
		"$(id)", "a$b", "a`id`", "a'b", `a"b`, `a\b`, "a;b", "a|b", "a&b", "a>b", "a<b", "a*", "a?",
		"~", "~~x", "~-x", "~/x", "~.x", "~ x", "a~b", "x~",
		"a,b", "a=b", "a+b", "a#b", "a(b)", "a{b}", "a!b", "a%b", "模型", "é",
		strings.Repeat("a", MaxModelIDLen+1),
	} {
		if ValidModelID(bad) {
			t.Errorf("ValidModelID(%q) = true, want false", bad)
		}
	}
}

// The rule as the assistant's tools say it has the same bound.
func TestModelIDRuleText(t *testing.T) {
	if !strings.Contains(ModelIDRule, strconv.Itoa(MaxModelIDLen)) || !strings.Contains(ModelIDRule, "~") {
		t.Fatalf("ModelIDRule: %s", ModelIDRule)
	}
}

func TestTrimModelWindow(t *testing.T) {
	for in, want := range map[string]string{
		"  claude-opus-5-5  ":  "claude-opus-5-5",
		"claude-opus-5-5[1m]":  "claude-opus-5-5",
		"claude-opus-5-5[1M]":  "claude-opus-5-5",
		"gemini-4-carbon":      "gemini-4-carbon",
		"gemini-4-carbon[1m] ": "gemini-4-carbon",
		"":                     "",
		"   ":                  "",
		"[1m]":                 "",
	} {
		if got := TrimModelWindow(in); got != want {
			t.Errorf("TrimModelWindow(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeSessionModel(t *testing.T) {
	const carbon = "gemini-4-carbon"
	for _, c := range []struct {
		name, raw string
		declared  []string
		want      string
	}{
		{"empty", "", []string{carbon}, ""},
		{"blank", "   ", []string{carbon}, ""},
		{"placeholder", "<synthetic>", []string{carbon}, ""},
		{"nothing declared keeps the raw id", "gateway/echo", nil, "gateway/echo"},
		{"trims the raw id", "  " + carbon + " ", []string{carbon}, carbon},
		{"exact hit adopts the declared spelling", "Gemini-4-Carbon", []string{carbon}, carbon},
		{"whole id before any suffix", "group/auto-large", []string{"group/auto-large", "auto/large"}, "group/auto-large"},
		{"gateway prefix folds to the clean id", "passthrough/route-gemini-4-carbon/" + carbon, []string{carbon}, carbon},
		{"declared id with a slash wins as the longer suffix", "passthrough/vendor/model", []string{"vendor/model", "model"}, "vendor/model"},
		{"a plain echo does not gain [1m]", carbon, []string{carbon + "[1m]"}, carbon},
		{"a [1m] echo keeps it on the clean base", carbon + "[1m]", []string{carbon}, carbon + "[1m]"},
		{"a prefixed [1m] echo keeps it", "passthrough/x/" + carbon + "[1m]", []string{carbon}, carbon + "[1m]"},
		{"no match keeps the whole id", "group/auto-large", []string{"auto/large"}, "group/auto-large"},
		{"no match on a bare suffix keeps it", "gateway/echo", []string{"m1"}, "gateway/echo"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := NormalizeSessionModel(c.raw, c.declared); got != c.want {
				t.Fatalf("NormalizeSessionModel(%q, %v) = %q, want %q", c.raw, c.declared, got, c.want)
			}
		})
	}
}

func TestSameLauncherModel(t *testing.T) {
	const opus = "claude-opus-5-5"
	for _, c := range []struct {
		name, reported, declared string
		want                     bool
	}{
		{"same id", opus, opus, true},
		{"ignores case", "Claude-Opus-5-5", opus, true},
		{"ignores the 1m marker", opus + "[1m]", opus, true},
		{"gateway prefix before the model", "passthrough/route-a/gemini-4-carbon", "gemini-4-carbon", true},
		{"gateway prefix against the 1m variant", "passthrough/route-a/gemini-4-carbon", "gemini-4-carbon[1m]", true},
		{"launcher's vendored id against the bare echo", opus, "route-a/" + opus, true},
		{"unrelated ids", "gw-small", "gw-gone", false},
		{"a slash alone is no match", "group/auto-large", "auto/large", false},
		{"empty on either side", "", opus, false},
		{"a placeholder on either side", "<synthetic>", opus, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := SameLauncherModel(c.reported, c.declared); got != c.want {
				t.Fatalf("SameLauncherModel(%q, %q) = %v, want %v", c.reported, c.declared, got, c.want)
			}
		})
	}
}

func TestResolveEffortVariantModel(t *testing.T) {
	for _, c := range []struct {
		name, model, effort, want string
		wantOK                    bool
	}{
		{"replaces effort suffix with target level", "gemini-test-neon-medium", "xhigh", "gemini-test-neon-xhigh", true},
		{"preserves 1m window marker", "gemini-test-neon-medium[1m]", "xhigh", "gemini-test-neon-xhigh[1m]", true},
		{"case insensitive suffix and effort", "GEMINI-TEST-NEON-MEDIUM", "XHIGH", "GEMINI-TEST-NEON-xhigh", true},
		{"matching suffix still reports variant", "gemini-test-neon-xhigh", "xhigh", "gemini-test-neon-xhigh", true},
		{"ignores empty effort", "gemini-test-neon-medium", "", "gemini-test-neon-medium", false},
		{"ignores auto effort", "gemini-test-neon-medium", "auto", "gemini-test-neon-medium", false},
		{"ignores unknown effort word", "gemini-test-neon-medium", "bogus", "gemini-test-neon-medium", false},
		{"ignores codex-only effort word", "gemini-test-neon-medium", "minimal", "gemini-test-neon-medium", false},
		{"ignores orchestrator models", "gemini-pro-orchestrator-neon", "xhigh", "gemini-pro-orchestrator-neon", false},
		{"ignores unsuffixed base model", "gemini-test-neon", "xhigh", "gemini-test-neon", false},
		{"ignores empty base before hyphen", "-medium", "xhigh", "-medium", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := ResolveEffortVariantModel(c.model, c.effort)
			if got != c.want || ok != c.wantOK {
				t.Fatalf("ResolveEffortVariantModel(%q, %q) = (%q, %v), want (%q, %v)", c.model, c.effort, got, ok, c.want, c.wantOK)
			}
		})
	}
}

func TestResolveCatalogModelEffort(t *testing.T) {
	rows := []AgentModel{
		{ID: "Sample-low"}, {ID: "Sample-high"}, {ID: "Sample-xhigh"},
		{ID: "choice-high"}, {ID: "choice-medium", Default: true}, {ID: "limited-low"}, {ID: "limited-medium"},
		{ID: "solo-max"}, {ID: "solo-high", Custom: true}, {ID: "plain", Efforts: []string{"low", "high"}, Resolved: "actual", Aliases: []string{"alias"}},
		{ID: "mixed"}, {ID: "mixed-low"}, {ID: "mixed-high"},
		{ID: "direct", Efforts: []string{"low"}}, {ID: "direct-low"}, {ID: "direct-high"},
		{ID: "gemini-orchestrator-example"}, {ID: "gemini-orchestrator-example-high"},
	}
	strict := CatalogResolveOptions{AllowDefaultEffort: true}
	switching := CatalogResolveOptions{AllowDefaultEffort: true, ClampUnsupported: true}
	aliases := CatalogResolveOptions{AllowAliasMatch: true}
	for _, tc := range []struct {
		model, effort             string
		opts                      CatalogResolveOptions
		wire, separate, effective string
		folded, unsupported       bool
	}{
		{" sample ", " HIGH ", strict, "Sample-high", "", "high", true, false},
		{"sample[1m]", "low", strict, "Sample-low[1m]", "", "low", true, false},
		{"sample-low[1M]", "xhigh", strict, "Sample-xhigh[1M]", "", "xhigh", true, false},
		{"Sample-low", "auto", strict, "Sample-low", "", "low", true, false},
		{"sample", "", strict, "Sample-high", "", "high", true, false},
		{"choice", "AUTO", strict, "choice-medium", "", "medium", true, false},
		{"limited", "", strict, "limited-medium", "", "medium", true, false},
		{"sample", "", CatalogResolveOptions{}, "", "", "", false, false},
		{"sample", "max", strict, "", "", "", false, true},
		{"sample", "bogus", strict, "", "", "", false, true},
		{"sample", "max", switching, "Sample-xhigh", "", "xhigh", true, false},
		{"sample", "bogus", switching, "", "", "", false, true},
		{"solo-max", "high", strict, "solo-max", "high", "high", false, false},
		{"solo", "max", strict, "solo-max", "", "max", true, false},
		{"mixed", "", strict, "mixed", "", "", false, false},
		{"mixed", "AUTO", strict, "mixed", "auto", "auto", false, false},
		{"direct", "low", strict, "direct", "low", "low", false, false},
		{"direct", "high", strict, "direct-high", "", "high", true, false},
		{"plain", "high", strict, "plain", "high", "high", false, false},
		{"plain", "max", strict, "", "", "", false, true},
		{"plain", "medium", switching, "plain", "low", "low", false, false},
		{"plain", "bogus", switching, "", "", "", false, true},
		{"actual", "", strict, "", "", "", false, false},
		{"actual", "", aliases, "plain", "", "", false, false},
		{"route/alias", "low", aliases, "plain", "low", "low", false, false},
		{"missing", "high", strict, "", "", "", false, false},
		{"gemini-orchestrator-example", "high", strict, "", "", "", false, true},
		{"gemini-orchestrator-example", "", strict, "gemini-orchestrator-example", "", "", false, false},
	} {
		got := ResolveCatalogModelEffort(rows, tc.model, tc.effort, tc.opts)
		if got.Matched != (tc.wire != "") || got.ConcreteModel != tc.wire || got.WireEffort != tc.separate ||
			got.EffectiveEffort != tc.effective || got.Folded != tc.folded || got.EffortUnsupported != tc.unsupported {
			t.Errorf("resolve %+v got %+v", tc, got)
		}
	}
	if got := ResolveCatalogModelEffort(rows, "sample", "max", strict); strings.Join(got.SupportedEfforts, ",") != "low,high,xhigh" {
		t.Errorf("supported efforts out of order: %+v", got)
	}
}

func TestCatalogVariantGroups(t *testing.T) {
	rows := []AgentModel{{ID: "Sample-high[1m]"}, {ID: "sample-low"}, {ID: "sample-max", Custom: true}, {ID: "default"}, {ID: "gemini-orchestrator-test-high"}, {ID: "sample-none"}}
	groups := CatalogVariantGroups(rows)
	if len(groups) != 1 || len(groups["sample"]) != 2 || groups["sample"]["high"] != "Sample-high[1m]" {
		t.Fatalf("groups = %v", groups)
	}
	if got := ResolveCatalogModelEffort(rows, "sample[1m]", "high", CatalogResolveOptions{}); got.ConcreteModel != "Sample-high[1m]" {
		t.Fatalf("window duplicated: %+v", got)
	}
}

func TestClampEffort(t *testing.T) {
	for _, tc := range []struct {
		name      string
		effort    string
		supported []string
		want      string
	}{
		{"empty supported returns request", "medium", nil, "medium"},
		{"exact match returned", "high", []string{"high", "medium"}, "high"},
		{"strongest below request in unsorted slice", "xhigh", []string{"max", "medium", "high"}, "high"},
		{"weakest when all offered are higher and unsorted", "low", []string{"high", "medium"}, "medium"},
		{"weakest skips unrecognized first entry", "low", []string{"custom", "max", "medium", "high"}, "medium"},
		{"all unrecognized falls back to first entry", "low", []string{"custom-a", "custom-b"}, "custom-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClampEffort(tc.effort, tc.supported); got != tc.want {
				t.Fatalf("ClampEffort(%q, %v) = %q, want %q", tc.effort, tc.supported, got, tc.want)
			}
		})
	}

	catalog := []AgentModel{{ID: "unsorted", Efforts: []string{"high", "medium"}}}
	got := ResolveCatalogModelEffort(catalog, "unsorted", "low", CatalogResolveOptions{ClampUnsupported: true})
	if !got.Matched || got.WireEffort != "medium" || got.EffectiveEffort != "medium" {
		t.Fatalf("ResolveCatalogModelEffort unsorted clamp = %+v, want medium", got)
	}
}
