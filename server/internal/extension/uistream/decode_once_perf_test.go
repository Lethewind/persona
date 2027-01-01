package uistream

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func frameOf(items string) string {
	return `{"protocol":1,"session":"session-a","epoch":"epoch-a","version":1,"root_key":"page","view":{"sections":[{"key":"s","items":[` + items + `]}]}}`
}
func deltaOf(ops string) string {
	return `{"protocol":1,"session":"session-a","epoch":"epoch-a","base_version":1,"version":2,"operations":` + ops + `}`
}

const (
	overflow     = `{"type":"code","key":"o","text":"","start_line":10000000000000000000}` // an integer, but not an int
	overflowText = "json: cannot unmarshal number 10000000000000000000 into Go struct field plain.start_line of type int"
	reserved     = `{"type":"button","key":"r","title":"T","action":{"id":"r","values":{"~x":""}}}`
	sliderOn     = `{"type":"row","key":"c","title":"T","control":{"kind":"slider","name":"n","on":false,"min":0,"max":1,"step":1,"value":0,"action":{"id":"c"}}}`
	noKey        = `{"type":"grid","key":"g","tiles":[{"title":"T"}]}`
	twoKeys      = `{"type":"divider","key":"d"},{"type":"divider","key":"d"}`
)

// Each frame fails one check, or two whose order decides the text.
func TestRejectedFramesKeepTheirTexts(t *testing.T) {
	wide := `{"type":"code","key":"w","text":"` + strings.Repeat("<", 150000) + `"}` // six bytes each once encoded
	wide += "," + strings.Replace(wide, `"w"`, `"x"`, 1)
	from := snapshot(t, `{"sections":[{"key":"s","items":[{"type":"divider","key":"a"},{"type":"divider","key":"b"}]}]}`, 1)
	decode := func(raw string) error { _, err := DecodeSnapshot([]byte(raw)); return err }
	apply := func(raw string) error {
		d, err := DecodeDelta([]byte(raw))
		if err == nil {
			_, err = Apply(from, d)
		}
		return err
	}
	for _, c := range []struct {
		name string
		call func(string) error
		raw  string
		want string
	}{
		{"raw size", decode, strings.Repeat(" ", FrameMost+1), `frame exceeds 1048576 bytes`},
		{"own size", decode, frameOf(wide), `frame exceeds 1048576 bytes`},
		{"own size before on", decode, frameOf(wide + "," + sliderOn), `frame exceeds 1048576 bytes`},
		{"overflow before own size", decode, frameOf(wide + "," + overflow), overflowText},
		{"utf-8", decode, "{\"\xff\":1}", `invalid UTF-8`},
		{"surrogate", decode, frameOf(`{"type":"text","key":"\ud800"}`), `unpaired Unicode surrogate`},
		{"duplicate member", decode, frameOf(`{"type":"divider","key":"a","key":"a"}`), `duplicate JSON member "key"`},
		{"number range", decode, frameOf(`{"type":"progress","key":"p","ratio":1e999}`), `number outside finite native range`},
		{"trailing", decode, frameOf("") + "{}", `trailing JSON data`},
		{"no object", decode, `[]`, `$: not of type object`},
		{"no view", decode, `{"protocol":1,"session":"s","epoch":"e","version":1,"root_key":"page"}`, `$: no view`},
		{"root key", decode, strings.Replace(frameOf(""), `"page"`, `7`, 1), `$.root_key: not of type string`},
		{"null item", decode, frameOf(`null`), `$.view.sections[0].items[0]: no variant with type null (and 3 more)`},
		{"empty grid", decode, frameOf(`{"type":"grid","key":"g","tiles":[]}`), `$.view.sections[0].items[0].tiles: fewer than 1 items (and 3 more)`},
		{"schema before overflow", decode, strings.Replace(frameOf(overflow), `"version":1`, `"version":1.5`, 1), `$.version: not of type integer`},
		{"unknown nested property", decode, frameOf(`{"type":"row","key":"r","title":"T","badge":{"text":"B","code":"x"}}`), `unknown native JSON property "code"`},
		{"overflow", decode, frameOf(overflow), overflowText},
		{"overflow before reserved name", decode, frameOf(reserved + "," + overflow), overflowText},
		{"state bytes", decode, strings.Replace(frameOf(reserved), `"sections"`, `"state":"`+strings.Repeat("界", 10000)+`","sections"`, 1), `state: more than 16384 bytes`},
		{"reserved name before on", decode, frameOf(sliderOn + "," + reserved), `action r value name: reserved native field name`},
		{"on before tile without key", decode, frameOf(noKey + "," + sliderOn), `on property is a switch's`},
		{"duplicate key before reserved name", decode, frameOf(reserved + "," + twoKeys), `section 0 item 2 (divider): key "d" twice`},
		{"duplicate tile key", decode, frameOf(`{"type":"grid","key":"g","tiles":[{"key":"g","title":"T"}]}`), `section 0 item 0 (grid): tile 0: key "g" twice`},
		{"tile without key", decode, frameOf(noKey), `$: shorter than 1`},
		{"duplicate action", decode, frameOf(`{"type":"row","key":"a","title":"T","action":{"id":"x"}},{"type":"row","key":"b","title":"T","action":{"id":"x"}}`), `duplicate action id "x"`},
		{"operations", apply, deltaOf(`{}`), `$.operations: not of type array`},
		{"null operation", apply, deltaOf(`[null]`), `$.operations[0]: no variant with op null`},
		{"unknown operation", apply, deltaOf(`[{"op":"patch","key":"a"}]`), `$.operations[0]: no variant with op "patch"`},
		{"operation overflow", apply, deltaOf(`[{"op":"replace","key":"o","item":` + overflow + `}]`), overflowText},
		{"applied duplicate key", apply, deltaOf(`[{"op":"remove","key":"a"},{"op":"insert","parent":"s","item":{"type":"divider","key":"a"}},{"op":"insert","parent":"s","item":{"type":"divider","key":"b"}}]`), `operation 2: duplicate key "b"`},
		{"applied on", apply, deltaOf(`[{"op":"insert","parent":"s","item":` + sliderOn + `}]`), `on property is a switch's`},
		{"applied reserved name", apply, deltaOf(`[{"op":"insert","parent":"s","item":` + reserved + `}]`), `action r value name: reserved native field name`},
		{"applied size", apply, deltaOf(`[{"op":"insert","parent":"s","item":` + strings.Replace(wide, `},`, `}},{"op":"insert","parent":"s","item":`, 1) + `}]`), `frame exceeds 1048576 bytes`},
	} {
		err := c.call(c.raw)
		if !errors.Is(err, ErrSnapshotRequired) || err.Error() != ErrSnapshotRequired.Error()+": "+c.want {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// canonical is raw encoded anew, with integral numbers as integers if asked.
func canonical(raw []byte, integers bool) json.RawMessage {
	value, _ := decodeValue(raw)
	if integers {
		value = integerProjection(value)
	}
	return mustJSON(value)
}

func decodeNormalizedDTO(raw []byte, out any) (json.RawMessage, error) {
	source, err := decodeValue(raw)
	if err != nil {
		return nil, err
	}
	return decodeSource(source, out)
}

// spell writes a decoded value as another encoder may: its members in any
// order, with spaces and escapes.
func spell(r *rand.Rand, v any) string {
	var parts []string
	switch v := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			parts = append(parts, spell(r, k)+" : "+spell(r, v[k]))
		}
		r.Shuffle(len(parts), func(i, j int) { parts[i], parts[j] = parts[j], parts[i] })
		return "{ " + strings.Join(parts, ", ") + "}"
	case []any:
		for _, c := range v {
			parts = append(parts, spell(r, c))
		}
		return "[" + strings.Join(parts, " ,") + " ]"
	case string:
		var b strings.Builder
		for _, c := range v {
			if c < 0x80 && (c < ' ' || c == '"' || c == '\\' || r.Intn(4) == 0) {
				fmt.Fprintf(&b, `\u%04x`, c)
			} else {
				b.WriteRune(c)
			}
		}
		return `"` + b.String() + `"`
	}
	return string(mustJSON(v))
}

// A tree, a delta and their projections hold the value of the frame, however
// it is spelled, and nothing of the frame's bytes.
func TestDecodedFramesHoldTheirValue(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	respelled := func(frame []byte) []byte {
		var v any
		if err := json.Unmarshal(frame, &v); err != nil {
			t.Fatal(err)
		}
		return []byte(spell(r, v))
	}
	// The two equal views in a row give a delta without operations.
	views := []string{boardView(3, 7, 0), `{"sections":[]}`, `{"sections":[]}`, `{"title":"\u2028<&>","sections":[{"key":"s","items":[{"type":"grid","key":"g","tiles":[{"key":"t","title":"é"},{"key":"u","title":"U"}]}]}]}`}
	for seed := int64(0); seed < 8; seed++ {
		views = append(views, string(randomTree(t, seed, 1).ViewJSON()))
	}
	for i, view := range views {
		frame := managerFrameAt(t, view, 1)
		loose := respelled(frame)
		tree := mustDecode(t, loose)
		clear(loose)
		if !bytes.Equal(encoded(t, tree), frame) {
			t.Fatalf("view %d:\n got %s\nwant %s", i, encoded(t, tree), frame)
		}
		var native wire.UIStreamSnapshot
		if err := json.Unmarshal(frame, &native); err != nil {
			t.Fatal(err)
		}
		if got, want := encoded(t, tree.Snapshot()), encoded(t, native); !bytes.Equal(got, want) {
			t.Fatalf("view %d projects\n     %s\nwant %s", i, got, want)
		}
		next := mustDecode(t, managerFrameAt(t, views[(i+1)%len(views)], 2))
		d, _, err := Diff(tree, next)
		if err != nil {
			t.Fatal(err)
		}
		loose = respelled(encoded(t, d))
		again, err := DecodeDelta(loose)
		if err != nil {
			t.Fatal(err)
		}
		clear(loose)
		if !bytes.Equal(encoded(t, again), encoded(t, d)) {
			t.Fatalf("delta %d:\n got %s\nwant %s", i, encoded(t, again), encoded(t, d))
		}
		applied, err := Apply(tree, again)
		if err != nil {
			t.Fatal(err)
		}
		assertSame(t, applied, next)
		if got, want := encoded(t, applied.Snapshot()), encoded(t, next.Snapshot()); !bytes.Equal(got, want) {
			t.Fatalf("applied %d projects\n     %s\nwant %s", i, got, want)
		}
	}
}

// Integral numbers stay as written in trees and deltas; only projections read
// them as integers.
func TestNumbersStayAsWritten(t *testing.T) {
	item := `{"key":"c","start_line":3e0,"text":"","type":"code"}`
	view := `{"refresh_after":60.0,"sections":[{"items":[` + item + `],"key":"s"}]}`
	tree := snapshot(t, view, 1)
	if got := tree.ViewJSON(); string(got) != view {
		t.Fatalf("view %s", got)
	}
	if v := tree.Snapshot().View; v.RefreshAfter != 60 || v.Sections[0].Items[0].StartLine != 3 {
		t.Fatalf("projection %+v", v)
	}
	ops := `[{"item":` + item + `,"key":"c","op":"replace"}]`
	d := delta(t, ops)
	if raw := encoded(t, d); !bytes.Contains(raw, []byte(ops)) {
		t.Fatalf("delta %s", raw)
	}
	if got := d.Frame().Operations[0].Item.StartLine; got != 3 {
		t.Fatalf("operation reads line %d", got)
	}
	if _, err := Apply(tree, d); err != nil {
		t.Fatal(err)
	}
}

// Diff replaces an item when it encodes differently, and only then.
func TestDiffReplacesJustTheChangedItem(t *testing.T) {
	grid := func(tiles string) string { return `{"key":"x","tiles":[` + tiles + `],"type":"grid"}` }
	const one, two = `{"key":"t","title":"T"}`, `{"key":"u","title":"U"}`
	for _, c := range []struct{ name, a, b string }{
		{"tile text", grid(one), grid(`{"key":"t","title":"U"}`)},
		{"tile order", grid(one + "," + two), grid(two + "," + one)},
		{"tile count", grid(one), grid(one + "," + two)},
		{"explicit false", `{"key":"x","text":"","type":"code"}`, `{"key":"x","text":"","truncated":false,"type":"code"}`},
		{"other member", `{"detail":"positive","key":"x","label":"L","ratio":1,"type":"progress"}`, `{"key":"x","label":"L","ratio":1,"tone":"positive","type":"progress"}`},
		{"number as written", `{"key":"x","label":"L","ratio":1,"type":"progress"}`, `{"key":"x","label":"L","ratio":1.0,"type":"progress"}`},
		{"type", `{"key":"x","type":"divider"}`, `{"key":"x","text":"T","type":"text"}`},
	} {
		page := func(item string, version int64) *Tree {
			return snapshot(t, `{"sections":[{"key":"s","items":[{"key":"g","tiles":[{"key":"h","title":"T"}],"type":"grid"},`+item+`]}]}`, version)
		}
		for _, edit := range [][2]string{{c.a, c.b}, {c.b, c.a}} {
			from, to := page(edit[0], 1), page(edit[1], 2)
			d, _, err := Diff(from, to)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if got, want := string(mustJSON(d.ops)), `[{"item":`+edit[1]+`,"key":"x","op":"replace"}]`; got != want {
				t.Fatalf("%s:\n got %s\nwant %s", c.name, got, want)
			}
			applied, err := Apply(from, d)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			assertSame(t, applied, to)
		}
	}
}

// The bound holds for the frame a tree encodes, not only for the one it came in.
func TestOwnFrameFitsToTheByte(t *testing.T) {
	frame := func(pad int) []byte {
		text := strings.Repeat("<", 85000)
		return []byte(frameOf(`{"type":"code","key":"a","text":"` + text + `"},{"type":"code","key":"b","text":"` + text + strings.Repeat("x", pad) + `"}`))
	}
	room := FrameMost - len(encoded(t, mustDecode(t, frame(0))))
	if got := len(encoded(t, mustDecode(t, frame(room)))); got != FrameMost {
		t.Fatalf("the tree's frame is %d bytes", got)
	}
	if _, err := DecodeSnapshot(frame(room + 1)); err == nil {
		t.Fatal("a tree whose own frame is a byte over the bound")
	}
	from, fill := mustDecode(t, frame(0)), strings.Repeat("<", 85000)
	grown := func(pad int) error {
		_, err := Apply(from, delta(t, `[{"op":"replace","key":"b","item":{"type":"code","key":"b","text":"`+fill+strings.Repeat("x", pad)+`"}}]`))
		return err
	}
	if err := grown(room); err != nil {
		t.Fatal(err)
	}
	if grown(room+1) == nil {
		t.Fatal("an applied tree whose own frame is a byte over the bound")
	}
	if _, err := DecodeSnapshot(append(frame(0), strings.Repeat(" ", FrameMost-len(frame(0)))...)); err != nil {
		t.Fatal(err)
	}
}
