package uistream

import (
	"fmt"
	"strings"
	"testing"
)

// boardView is a page of mixed components with its keys in the order an
// extension writes them. The first changed items carry a new text.
func boardView(sections, items, changed int) string {
	all := make([]string, sections)
	for s := range all {
		list := make([]string, items)
		for i := range list {
			key, mark := fmt.Sprintf("s%d-i%d", s, i), ""
			if s*items+i < changed {
				mark = " (updated)"
			}
			switch i % 6 {
			case 0, 1, 2:
				list[i] = fmt.Sprintf(`{"type":"row","key":%q,"title":"Pull request %d%s","subtitle":"Fix the <b> handling & more","value":"%d min","badge":{"text":"Open","tone":"positive"},"action":{"id":"open-%s","values":{"repo":"persona","number":"%d"}}}`, key, i, mark, i, key, i)
			case 3:
				list[i] = fmt.Sprintf(`{"type":"progress","key":%q,"label":"Build %d%s","ratio":0.5,"detail":"12 of 24 steps"}`, key, i, mark)
			case 4:
				list[i] = fmt.Sprintf(`{"type":"table","key":%q,"caption":"Jobs%s","columns":[{"title":"Name"},{"title":"State"},{"title":"Took","align":"end"}],"rows":[["lint","passed","12s"],["unit","passed","3m"],["e2e","running","9m"]]}`, key, mark)
			default:
				list[i] = fmt.Sprintf(`{"type":"markdown","key":%q,"text":"**Note %d%s** the run finished with *two* warnings.\n\n- first\n- second"}`, key, i, mark)
			}
		}
		all[s] = fmt.Sprintf(`{"key":"s%d","title":"Section %d","items":[%s]}`, s, s, strings.Join(list, ","))
	}
	return `{"title":"Board","sections":[` + strings.Join(all, ",") + `]}`
}

// BenchmarkPageSource decodes the frame an extension sends for its page.
func BenchmarkPageSource(b *testing.B) {
	for _, size := range []struct {
		name, view string
	}{
		{"items=12", boardView(2, 6, 0)},
		{"items=60", boardView(5, 12, 0)},
		{"items=250", boardView(10, 25, 0)},
		// Nearly all of the frame is one string: little is saved by not building values again.
		{"text=100KB", `{"sections":[{"key":"s","items":[{"type":"code","key":"c","text":"` + strings.Repeat("a line of code; ", 6400) + `"}]}]}`},
	} {
		b.Run(size.name, func(b *testing.B) {
			raw := []byte(`{"generation":"gen-1","version":7,"rootKey":"page","view":` + size.view + `}`)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := DecodePageSnapshot(raw); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkDecodeBoard decodes the frame the manager makes of a page.
func BenchmarkDecodeBoard(b *testing.B) {
	for _, size := range []struct{ sections, items int }{{5, 12}, {10, 25}} {
		b.Run(fmt.Sprintf("items=%d", size.sections*size.items), func(b *testing.B) {
			raw := managerFrame(b, boardView(size.sections, size.items, 0))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := DecodeSnapshot(raw); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkDiffBoard diffs two decoded pages; with one small item there is
// next to nothing to share between operations.
func BenchmarkDiffBoard(b *testing.B) {
	for _, size := range []struct{ sections, items, changed int }{{1, 1, 1}, {10, 25, 1}, {10, 25, 25}, {10, 25, 250}} {
		b.Run(fmt.Sprintf("items=%d/changed=%d", size.sections*size.items, size.changed), func(b *testing.B) {
			from := mustDecode(b, managerFrameAt(b, boardView(size.sections, size.items, 0), 1))
			to := mustDecode(b, managerFrameAt(b, boardView(size.sections, size.items, size.changed), 2))
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := Diff(from, to); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkApplyBoard applies a received delta to a page.
func BenchmarkApplyBoard(b *testing.B) {
	from := mustDecode(b, managerFrameAt(b, boardView(10, 25, 0), 1))
	to := mustDecode(b, managerFrameAt(b, boardView(10, 25, 25), 2))
	d, _, err := Diff(from, to)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Apply(from, d); err != nil {
			b.Fatal(err)
		}
	}
}
