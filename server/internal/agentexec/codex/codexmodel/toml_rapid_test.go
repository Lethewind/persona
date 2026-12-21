package codexmodel_test

import (
	"reflect"
	"testing"

	"github.com/pelletier/go-toml/v2"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexmodel"
)

// TestRapidTomlTopLevelRoundTrip generates arbitrary top-level scalar values,
// writes them with TomlSet into a document that also contains a nested table and
// a multiline string, then checks the result is valid TOML (parsed by an
// independent decoder), the target key carries exactly the generated value, and
// unrelated tables survive semantically.
func TestRapidTomlTopLevelRoundTrip(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		key := rapid.SampledFrom([]string{"model", "sandbox_mode", "hide_agent_reasoning"}).Draw(rt, "key")
		kind := rapid.IntRange(0, 2).Draw(rt, "kind")
		var value any
		switch kind {
		case 0:
			value = rapid.StringMatching(`[a-z0-9_./-]{1,24}`).Draw(rt, "str")
		case 1:
			value = rapid.Bool().Draw(rt, "bool")
		default:
			value = "" // empty string means removal in TomlSet
		}

		base := "model = \"old\"\nhide_agent_reasoning = true\n\n[model_providers.p]\nname = \"provider\"\n"
		got := codexmodel.TomlSet(base, key, value)

		var doc map[string]any
		if err := toml.Unmarshal([]byte(got), &doc); err != nil {
			rt.Fatalf("TomlSet produced invalid TOML for %s=%v:\n%s\nerr=%v", key, value, got, err)
		}
		providers, ok := doc["model_providers"].(map[string]any)
		if !ok {
			rt.Fatalf("nested table lost after edit:\n%s", got)
		}
		p := providers["p"].(map[string]any)
		if p["name"] != "provider" {
			rt.Fatalf("unrelated table changed: %v", p)
		}

		if value == "" {
			if _, present := doc[key]; present {
				// Empty string removal: an explicit "" may survive when the caller
				// asked to set it; TomlSet treats "" as remove, so the key is gone.
				rt.Fatalf("empty value should remove %q:\n%s", key, got)
			}
			return
		}
		switch want := value.(type) {
		case string:
			if doc[key] != want {
				rt.Fatalf("%s = %v, want %q; doc=%v", key, doc[key], want, doc[key])
			}
		case bool:
			if doc[key] != want {
				rt.Fatalf("%s = %v, want %v", key, doc[key], want)
			}
		}
	})
}

// TestRapidTomlScalarFidelity checks TomlScalar accepts exactly the scalar
// spellings TomlValue emits and recovers the value, while triple-quoted and
// unsupported forms stay rejected.
func TestRapidTomlScalarFidelity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.StringMatching(`[A-Za-z0-9 _./:-]{0,40}`).Draw(rt, "s")
		rendered := codexmodel.TomlValue(s)
		got, ok := codexmodel.TomlScalar(rendered)
		if !ok {
			rt.Fatalf("TomlScalar rejected TomlValue(%q)=%q", s, rendered)
		}
		if got != s {
			rt.Fatalf("round trip %q -> %v, want %q", s, got, s)
		}

		b := rapid.Bool().Draw(rt, "b")
		gotB, ok := codexmodel.TomlScalar(codexmodel.TomlValue(b))
		if !ok || gotB != b {
			rt.Fatalf("bool round trip %v -> %v,%v", b, gotB, ok)
		}

		// Triple-quoted scalars are deliberately not top-level scalar settings.
		triple := "'''hello'''"
		if _, ok := codexmodel.TomlScalar(triple); ok {
			rt.Fatalf("triple literal accepted as scalar")
		}
	})
}

// TestRapidTomlDottedKeyMultilineSurvival puts a top-level dotted key whose
// multi-line value contains lookalike `key = value` and `[table]` lines, then
// edits the real bare model key. The result must stay valid TOML, the dotted
// value must survive semantically unchanged, and the real top-level model must
// carry the generated value. Covers basic strings, literal strings and arrays.
func TestRapidTomlDottedKeyMultilineSurvival(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		form := rapid.IntRange(0, 2).Draw(rt, "form")
		token := rapid.StringMatching(`[A-Za-z0-9_-]{1,16}`).Draw(rt, "token")
		newModel := rapid.StringMatching(`[a-z0-9_.-]{1,24}`).Draw(rt, "newModel")

		var dottedBlock string
		switch form {
		case 0: // multi-line basic string
			dottedBlock = "dotted.meta = \"\"\"\n" +
				"model = \"inside-" + token + "\"\n" +
				"[fake-" + token + "]\n" +
				"\"\"\"\n"
		case 1: // multi-line literal string
			dottedBlock = "dotted.meta = '''\n" +
				"model = \"inside-" + token + "\"\n" +
				"[fake-" + token + "]\n" +
				"'''\n"
		default: // multi-line array with the same lookalikes, kept valid TOML
			dottedBlock = "dotted.meta = [\n" +
				"  'model = \"inside-" + token + "\"',\n" +
				"  [\"fake-" + token + "\"],\n" +
				"  'keep',\n" +
				"]\n"
		}
		base := dottedBlock + "model = \"old-model\"\n\n[real_table]\nmodel = \"table-model\"\n"

		var wantDoc map[string]any
		if err := toml.Unmarshal([]byte(base), &wantDoc); err != nil {
			rt.Fatalf("base fixture is not valid TOML: %v\n%s", err, base)
		}
		wantDotted := wantDoc["dotted"]

		if vals := tomlMap(codexmodel.TomlTopLevel(base)); vals["model"] != "old-model" {
			rt.Fatalf("top-level model misread across dotted multiline value: %v", vals)
		}

		got := codexmodel.TomlSet(base, "model", newModel)
		var gotDoc map[string]any
		if err := toml.Unmarshal([]byte(got), &gotDoc); err != nil {
			rt.Fatalf("TomlSet produced invalid TOML: %v\n%s", err, got)
		}
		if gotDoc["model"] != newModel {
			rt.Fatalf("real model = %v, want %q\n%s", gotDoc["model"], newModel, got)
		}
		if !reflect.DeepEqual(gotDoc["dotted"], wantDotted) {
			rt.Fatalf("dotted multiline value changed:\nwant=%#v\ngot=%#v\noutput:\n%s", wantDotted, gotDoc["dotted"], got)
		}
		realTable, ok := gotDoc["real_table"].(map[string]any)
		if !ok || realTable["model"] != "table-model" {
			rt.Fatalf("real table lost or changed: %#v", gotDoc["real_table"])
		}
	})
}
