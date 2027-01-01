package wire

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// nodesView is benchView as JSON in keyed sections of 25 items, the shape a page
// sends and a stream snapshot accepts.
func nodesView(tb testing.TB, items int) []byte {
	tb.Helper()
	all := benchView(items).Sections[0].Items
	for i := range all {
		if all[i].Type == ComponentText {
			all[i].Title = "" // a stream's text has none
		}
	}
	v := View{Title: "Bench"}
	for i := 0; i < len(all); i += 25 {
		v.Sections = append(v.Sections, Section{
			Key: fmt.Sprintf("s%d", i/25), Title: "Section", Items: all[i:min(i+25, len(all))],
		})
	}
	raw, err := json.Marshal(v)
	if err != nil {
		tb.Fatal(err)
	}
	return raw
}

func nodesSnapshot(view []byte) []byte {
	return []byte(`{"protocol":1,"session":"session-a","epoch":"epoch-a","version":7,"root_key":"page","view":` + string(view) + `}`)
}

func BenchmarkValidateNodes(b *testing.B) {
	unknown := strings.ReplaceAll(string(nodesView(b, 60)), `"type":"stat_grid"`, `"type":"nope"`)
	for _, c := range []struct {
		name, def string
		raw       []byte
		fails     bool
	}{
		{"View/items=10", "View", nodesView(b, 10), false},
		{"View/items=250", "View", nodesView(b, 250), false},
		{"Snapshot/items=10", "UIStreamSnapshot", nodesSnapshot(nodesView(b, 10)), false},
		{"Snapshot/items=250", "UIStreamSnapshot", nodesSnapshot(nodesView(b, 250)), false},
		{"Key", "UIStreamKey", []byte(`"s1-i3"`), false},
		{"UnknownVariant", "View", []byte(unknown), true},
		{"UnknownIcon", "NavIcon", []byte(`"zzz"`), true},
	} {
		if err := ValidateJSON(c.def, c.raw); (err != nil) != c.fails {
			b.Fatalf("%s: %v", c.name, err)
		}
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = ValidateJSON(c.def, c.raw)
			}
		})
	}
}

// BenchmarkLoadSchemas is the work done once per process before the first check.
func BenchmarkLoadSchemas(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		loadSchemas()
	}
	if loadErr != nil {
		b.Fatal(loadErr)
	}
}
