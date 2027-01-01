package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

// eachNode calls visit for every object of the embedded schemas.
func eachNode(t *testing.T, visit func(s map[string]any, here string)) {
	t.Helper()
	loadOnce.Do(loadSchemas)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	var walk func(node any, here string)
	walk = func(node any, here string) {
		switch value := node.(type) {
		case map[string]any:
			visit(value, here)
			for _, m := range value {
				walk(m, here)
			}
		case []any:
			for _, m := range value {
				walk(m, here)
			}
		}
	}
	for name, doc := range files {
		walk(doc, name)
	}
}

// Validate finds a definition by its name alone, so two files must not define
// the same one.
func TestDefinitionNamesAreUnique(t *testing.T) {
	loadOnce.Do(loadSchemas)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	in := map[string]string{}
	for name, doc := range files {
		for def, node := range defs(doc) {
			if other, ok := in[def]; ok {
				t.Errorf("%s is defined in %s and in %s", def, other, name)
			}
			in[def] = name
			s, _ := node.(map[string]any)
			if d := definitions[def]; s == nil || d.file != name || mapKey(d.schema) != mapKey(s) {
				t.Errorf("definitions has %s from %q, the schemas from %q", def, d.file, name)
			}
		}
	}
	if len(in) == 0 || len(definitions) != len(in) {
		t.Fatalf("definitions holds %d names, the schemas %d", len(definitions), len(in))
	}
}

// A branch is found by its x-discriminator value, so each must be a string of
// its own. It must not be empty, which is how a missing value is looked up.
func TestDiscriminatorValuesAreDistinctStrings(t *testing.T) {
	plain, overlaid := 0, 0
	eachNode(t, func(s map[string]any, here string) {
		disc, ok := s["x-discriminator"].(string)
		if !ok {
			return
		}
		node := s
		if _, ok := s["$ref"].(string); ok {
			node = links[mapKey(s)].rest
			overlaid++
		} else {
			plain++
		}
		l, ok := links[mapKey(node)]
		if !ok {
			t.Fatalf("%s: links lacks a node with x-discriminator %s", here, disc)
		}
		seen := map[string]bool{}
		for _, o := range asList(s["oneOf"]) {
			option := o.(map[string]any)
			ref, _ := option["$ref"].(string)
			target, _ := walkRef(ref, here)
			props, _ := target["properties"].(map[string]any)
			d, _ := props[disc].(map[string]any)
			tag, _ := d["const"].(string)
			if tag == "" || seen[tag] {
				t.Errorf("%s: %s of %s is %v, want a distinct non-empty string", here, disc, ref, d["const"])
			}
			seen[tag] = true
			if mapKey(l.variants[tag]) != mapKey(option) {
				t.Errorf("%s: %s %q does not lead to %s", here, disc, tag, ref)
			}
		}
		if len(seen) == 0 || len(l.variants) != len(seen) {
			t.Errorf("%s: %d branches by %s, the node has %d", here, len(l.variants), disc, len(seen))
		}
	})
	if plain == 0 || overlaid == 0 {
		t.Fatalf("%d plain nodes and %d beside a $ref have an x-discriminator; want both kinds", plain, overlaid)
	}
}

// Every $ref node leads to the schema the pointer walk finds and to its own
// other keywords, which are a collected node too.
func TestLinksMatchSchemaRefs(t *testing.T) {
	found := 0
	eachNode(t, func(s map[string]any, here string) {
		if _, ok := s["$ref"]; !ok {
			return
		}
		ref, ok := s["$ref"].(string)
		if !ok {
			t.Fatalf("%s: $ref is %v, want a string", here, s["$ref"])
		}
		found++
		l, ok := links[mapKey(s)]
		target, file := walkRef(ref, here)
		if !ok || l.target.file != file || mapKey(l.target.schema) != mapKey(target) {
			t.Fatalf("%s: %s leads to %q, the walk to %q", here, ref, l.target.file, file)
		}
		if !reflect.DeepEqual(l.rest, refSiblings(s)) {
			t.Fatalf("%s: %s has siblings %v, want %v", here, ref, l.rest, refSiblings(s))
		}
		if have, ok := present[mapKey(l.rest)]; len(l.rest) > 0 && (!ok || have != keywordsIn(l.rest)) {
			t.Fatalf("%s: the siblings of %s are not collected", here, ref)
		}
	})
	if found == 0 {
		t.Fatal("the schemas carry no $ref")
	}
}

// nodeValues makes values that mostly hold to a schema; with faults, some part
// is now and then of another kind.
type nodeValues struct {
	rng    *rand.Rand
	faults bool
}

func (g nodeValues) value(s map[string]any, here string, depth int) any {
	if g.faults && g.rng.IntN(40) == 0 || depth > 12 {
		return []any{nil, "x", 1.5, -1.0, true, []any{}, map[string]any{}, strings.Repeat("y", 300), "\u00e9\u2028", []any{"a", "a"}}[g.rng.IntN(10)]
	}
	if ref, ok := s["$ref"].(string); ok {
		target, file := resolve(ref, here)
		v := g.value(target, file, depth)
		if object, ok := v.(map[string]any); ok {
			g.members(object, refSiblings(s), here, depth)
		}
		return v
	}
	if c, ok := s["const"]; ok {
		return c
	}
	for _, name := range []string{"enum", "oneOf", "anyOf"} {
		if options := asList(s[name]); len(options) > 0 {
			option := options[g.rng.IntN(len(options))]
			if name == "enum" {
				return option
			}
			return g.value(option.(map[string]any), here, depth)
		}
	}
	switch s["type"] {
	case "string":
		return []any{"a", "abc", "https://example.com/x", "", "A_B-1", "2026-01-01"}[g.rng.IntN(6)]
	case "integer", "number":
		least, _ := num(s["minimum"])
		return least + float64(g.rng.IntN(3))
	case "boolean":
		return g.rng.IntN(2) == 0
	case "array":
		items, _ := s["items"].(map[string]any)
		list := []any{}
		for range g.rng.IntN(4) {
			list = append(list, g.value(items, here, depth+1))
		}
		return list
	case "object":
		object := map[string]any{}
		g.members(object, s, here, depth)
		return object
	}
	return "any"
}

// members adds the required properties of s to object, some others, and with
// faults leaves one out or adds an unknown one.
func (g nodeValues) members(object, s map[string]any, here string, depth int) {
	props, _ := s["properties"].(map[string]any)
	for _, name := range sortedKeys(props) {
		p, _ := props[name].(map[string]any)
		if p == nil {
			continue
		}
		if slices.Contains(asList(s["required"]), any(name)) {
			if g.faults && g.rng.IntN(20) == 0 {
				continue
			}
		} else if g.rng.IntN(4) != 0 {
			continue
		}
		object[name] = g.value(p, here, depth+1)
	}
	if g.faults && g.rng.IntN(12) == 0 {
		object["zz_unknown"] = "z"
	}
}

// ValidateJSON gives the errors of the checker that looked everything up on
// each visit, in the same order and with the same text.
func TestValidateJSONMatchesLegacyChecker(t *testing.T) {
	loadOnce.Do(loadSchemas)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	passing, failing, capped := map[string]int{}, map[string]int{}, 0
	compare := func(def string, v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		if strings.HasPrefix(def, "UIStream") {
			decoder.UseNumber()
		}
		var decoded any
		if err := decoder.Decode(&decoded); err != nil {
			t.Fatal(err)
		}
		want := legacyErrors(t, def, decoded)
		err = ValidateJSON(def, raw)
		if len(want) == 0 {
			if err != nil {
				t.Fatalf("%s %s: %v, want no error", def, raw, err)
			}
			passing[def]++
			return
		}
		var got *ValidationError
		if !errors.As(err, &got) || got.Def != def || !slices.Equal(got.Errors, want) {
			t.Fatalf("%s %s\ngot  %v\nwant %q", def, raw, err, want)
		}
		failing[def]++
		if len(want) >= errorsMost {
			capped++
		}
	}
	rng := rand.New(rand.NewPCG(3, 5))
	for _, page := range []struct {
		def string
		raw []byte
	}{
		{"View", nodesView(t, 40)},
		{"UIStreamSnapshot", nodesSnapshot(nodesView(t, 40))},
	} {
		var v any
		if err := json.Unmarshal(page.raw, &v); err != nil {
			t.Fatal(err)
		}
		compare(page.def, v)
		if passing[page.def] != 1 {
			t.Fatalf("%s: the page is not valid", page.def)
		}
		for _, m := range mutations(v, rng, 200) {
			compare(page.def, m)
		}
	}
	var items []any
	for range errorsMost {
		items = append(items, map[string]any{"type": "text", "zz": 1.0, "aa": 2.0})
	}
	compare("View", map[string]any{"sections": []any{map[string]any{"items": items}}})
	for _, def := range []string{
		"View", "UIStreamSnapshot", "UIStreamDelta", "Component", "UIStreamItem", "UIStreamOperation", "UIStreamRequest",
		"UIStreamServerEnvelope", "SurfaceStreamFrame", "MessagingPart", "SceneShape", "ActivityReadParams",
		"UIStreamKey", "UIStreamVersion", "NavIcon", "Tone",
	} {
		d, ok := definitions[def]
		if !ok {
			t.Fatalf("no definition %s", def)
		}
		for i := range 120 {
			compare(def, nodeValues{rng: rng, faults: i%2 == 0}.value(d.schema, d.file, 0))
		}
		if failing[def] == 0 {
			for _, v := range []any{nil, 1.5, map[string]any{}} {
				compare(def, v)
			}
		}
	}
	t.Logf("passing %v, failing %v, capped %d", passing, failing, capped)
	if len(failing) < 16 || len(passing) < 12 || capped == 0 {
		t.Fatalf("passing %v, failing %v, capped %d: too few to tell the checkers apart", passing, failing, capped)
	}
}

// A discriminator of any JSON kind, or none, picks the branch it picked before.
func TestDiscriminatorOfEveryKind(t *testing.T) {
	for def, disc := range map[string]string{
		"Component": "type", "UIStreamItem": "type", "SceneShape": "kind", "MessagingPart": "kind",
		"SurfaceStreamFrame": "op", "UIStreamOperation": "op", "ActivityReadParams": "selector",
	} {
		values := []any{nil, "text", map[string]any{}, []any{}}
		for _, tag := range []any{nil, "", "text", "nope", "\xff", 1.0, json.Number("1"), true, []any{"text"}, map[string]any{"a": 1.0}} {
			values = append(values, map[string]any{disc: tag})
		}
		for _, v := range values {
			got := currentErrors(def, v)
			if want := legacyErrors(t, def, v); !slices.Equal(got, want) {
				t.Errorf("%s %#v\ngot  %q\nwant %q", def, v, got, want)
			}
		}
	}
}

// The branches of one anyOf or oneOf share a checker: a branch that fails deep
// inside a value must not reach the next one or the keywords after them.
func TestBranchesDoNotAffectEachOther(t *testing.T) {
	text := map[string]any{"type": "string"}
	number := map[string]any{"type": "number"}
	nested := map[string]any{"type": "object", "properties": map[string]any{
		"a": map[string]any{"type": "object", "properties": map[string]any{"b": text}, "additionalProperties": false},
	}}
	open := map[string]any{"type": "object", "required": []any{"a"}}
	schemas := map[string]map[string]any{}
	for _, name := range []string{"anyOf", "oneOf"} {
		schemas[name] = map[string]any{name: []any{number, nested, open, text}}
		schemas[name+" twice"] = map[string]any{name: []any{text, number, text}}
		schemas[name+" in members"] = map[string]any{
			"properties": map[string]any{"x": schemas[name], "y": text}, "additionalProperties": schemas[name],
		}
	}
	var values []any
	for _, v := range []any{
		nil, "s", 1.0, true, map[string]any{}, map[string]any{"a": map[string]any{"b": "s"}},
		map[string]any{"a": map[string]any{"b": 1.0}}, map[string]any{"a": map[string]any{"b": "s", "c": 1.0, "d": 2.0}},
	} {
		values = append(values, v, map[string]any{"x": v, "y": 1.0, "w": v, "z": v})
	}
	for name, s := range schemas {
		for _, v := range values {
			want, got := legacyChecker{}, checker{}
			want.check(s, v, "", "$")
			got.check(s, v, "")
			if !slices.Equal(got.errs, want.errs) {
				t.Errorf("%s %v\ngot  %q\nwant %q", name, v, got.errs, want.errs)
			}
		}
	}
}

// What the schemas were read into is shared by all checks and never written.
func TestValidateJSONConcurrently(t *testing.T) {
	snapshot := string(nodesSnapshot(nodesView(t, 20)))
	unknown := strings.Replace(snapshot, `"type":"chart"`, `"type":"nope"`, 1)
	want := fmt.Sprint(ValidateJSON("UIStreamSnapshot", []byte(unknown)))
	if !strings.Contains(want, `no variant with type "nope"`) {
		t.Fatalf("error %q", want)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				if err := ValidateJSON("UIStreamSnapshot", []byte(snapshot)); err != nil {
					t.Error(err)
				}
				if got := fmt.Sprint(ValidateJSON("UIStreamSnapshot", []byte(unknown))); got != want {
					t.Errorf("error %q, want %q", got, want)
				}
			}
		}()
	}
	wg.Wait()
}
