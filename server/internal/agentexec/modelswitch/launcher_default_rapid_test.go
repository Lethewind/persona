package modelswitch_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// rapidOracleSelection is the independent specification of ConfiguredModelDefault:
// exact ID wins when it exists uniquely; otherwise a unique Resolved match
// stands; duplicate matches make the selection ambiguous. It is written
// straight from the rule's contract, not by calling the implementation.
// status is "selected" (idx >= 0), "missing" (-1) or "ambiguous" (-2).
func rapidOracleSelection(model string, catalog []proto.AgentModel) (idx int, status int) {
	exact := []int{}
	resolved := []int{}
	for i, m := range catalog {
		if m.ID == model {
			exact = append(exact, i)
		}
		if m.Resolved == model {
			resolved = append(resolved, i)
		}
	}
	if len(exact) == 1 {
		return exact[0], 0
	}
	if len(exact) > 1 {
		return -2, -2
	}
	if len(resolved) == 1 {
		return resolved[0], 0
	}
	if len(resolved) > 1 {
		return -2, -2
	}
	return -1, -1
}

// TestRapidConfiguredModelDefaultOracle is a differential oracle over
// randomized catalogs and model ids: the domain rule's selected index and the
// Default projection must agree with the independent specification, the input
// catalog must never be mutated, and exactly one row is marked default on a
// successful selection.
func TestRapidConfiguredModelDefaultOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 8).Draw(rt, "rows")
		catalog := make([]proto.AgentModel, n)
		ids := []string{"opus", "sonnet", "fable", "same", "claude-opus-5-5[1m]"}
		for i := range catalog {
			catalog[i] = proto.AgentModel{
				ID:       rapid.SampledFrom(ids).Draw(rt, "id"),
				Resolved: rapid.SampledFrom(ids).Draw(rt, "resolved"),
				Efforts:  []string{"low", "high"},
			}
		}
		model := rapid.SampledFrom(append(slices.Clone(ids), "missing-id")).Draw(rt, "model")
		before := slices.Clone(catalog)
		out, selected := modelswitch.ConfiguredModelDefault(model, catalog)
		wantIdx, wantErr := rapidOracleSelection(model, catalog)
		if wantErr == 0 {
			if selected != wantIdx {
				t.Fatalf("selected=%d want index %d for model=%q catalog=%+v", selected, wantIdx, model, catalog)
			}
		} else if selected != wantErr {
			t.Fatalf("selected=%d want %d for model=%q catalog=%+v", selected, wantErr, model, catalog)
		}
		if !reflect.DeepEqual(catalog, before) {
			t.Fatal("ConfiguredModelDefault mutated the input catalog")
		}
		if selected < 0 {
			if !reflect.DeepEqual(out, catalog) {
				t.Fatalf("failed selection must return the same catalog: %+v vs %+v", out, catalog)
			}
			return
		}
		if selected != wantIdx {
			t.Fatalf("index %d != oracle %d", selected, wantIdx)
		}
		defaults := 0
		for i, m := range out {
			if m.Default {
				defaults++
				if i != selected {
					t.Fatalf("row %d marked default; selected %d", i, selected)
				}
			}
		}
		if defaults != 1 {
			t.Fatalf("expected exactly one default, got %d", defaults)
		}
		if !reflect.DeepEqual(out[selected].Efforts, catalog[selected].Efforts) {
			t.Fatal("effort capabilities were altered")
		}
	})
}

// rapidOracleEffort is the independent effort-precedence specification:
// a non-empty inherited env wins outright (even if unsupported); otherwise a
// non-empty argv effort wins; otherwise the persisted settings effort is
// accepted only from the Claude settings enum (auto excluded). The candidate
// is projected only when the selected model's catalog supports it; the native
// DefaultEffort ("low") stands otherwise.
func rapidOracleEffort(envEffort, argEffort, settingEffort string, catalogLevels []string, native string) string {
	candidate := ""
	switch {
	case envEffort != "":
		candidate = envEffort
	case argEffort != "":
		candidate = argEffort
	case settingEffort != "" && settingEffort != "auto" &&
		slices.Contains([]string{"low", "medium", "high", "xhigh"}, settingEffort):
		candidate = settingEffort
	}
	if candidate != "" && slices.Contains(catalogLevels, candidate) {
		return candidate
	}
	return native
}

// TestRapidClaudeDefaultEffortPrecedence is a property test for the effort
// precedence chain over randomized env/argv/settings combinations.
func TestRapidClaudeDefaultEffortPrecedence(t *testing.T) {
	levels := []string{"low", "high", "max"}
	rapid.Check(t, func(rt *rapid.T) {
		envEffort := rapid.SampledFrom(append(slices.Clone(levels), "xhigh", "unknown", "")).Draw(rt, "envEffort")
		argEffort := rapid.SampledFrom(append(slices.Clone(levels), "xhigh", "unknown", "")).Draw(rt, "argEffort")
		settingEffort := rapid.SampledFrom([]string{"low", "medium", "high", "xhigh", "max", "auto", ""}).Draw(rt, "settingEffort")
		catalog := []proto.AgentModel{{ID: "default", Default: true}, {ID: "chosen", Efforts: levels, DefaultEffort: "low"}}
		settings := modelswitch.ClaudeDefaultSettings{Model: "chosen", EffortLevel: settingEffort}
		env := map[string]string{}
		if envEffort != "" {
			env["CLAUDE_CODE_EFFORT_LEVEL"] = envEffort
		}
		args := []string{}
		if argEffort != "" {
			args = []string{"--effort", argEffort}
		}
		out, selected := modelswitch.ConfiguredClaudeModelDefault(settings, env, args, catalog)
		if selected != 1 {
			t.Fatalf("selected=%d want 1", selected)
		}
		want := rapidOracleEffort(envEffort, argEffort, settingEffort, levels, "low")
		if got := out[selected].DefaultEffort; got != want {
			t.Fatalf("effort=%q want %q (env=%q arg=%q setting=%q)", got, want, envEffort, argEffort, settingEffort)
		}
	})
}
