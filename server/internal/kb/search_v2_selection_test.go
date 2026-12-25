package kb

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Compare with stable selection over all rows, including disk hits,
// equal scores, several files per entity and layer quotas.
func TestHybridFileSelection(t *testing.T) {
	x := &v2Snapshot{}
	paths := []string{"chats/a/messages/2024-01-01.md", "chats/a/messages/2024-01-02.md", "topics/b/summary.md", "topics/b/notes.md", "docs/d.md", "docs/d.json", "meetings/e.json"}
	for i, path := range paths {
		var b strings.Builder
		for j := range 97 {
			if j > 0 {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "row%d %s", j, strings.Repeat("coast ", j%3))
		}
		p := &v2Parsed{raw: b.String(), lines: make([]v2Line, 97)}
		p.parse(path)
		first := len(x.rows)
		for j := range 97 {
			x.rows = append(x.rows, v2Row{fileIdx: uint16(i), lineIdx: uint32(j)})
		}
		x.files = append(x.files, v2File{rel: path, parsed: p, at: time.Unix(int64(i), 0), first: first, end: len(x.rows)})
	}
	terms := []string{"coast", "row"}
	for _, diskDay := range []bool{false, true} {
		for _, limit := range []int{1, 3, 10, 40, 256, 1000} {
			for seed := range 7 {
				scores := map[int]float64{}
				disk := tieredHit{Hit: Hit{Path: "chats/a/messages/2024-01-03.md", Line: "disk"}, Score: 1, kind: KindChat, entity: "chats/a", Recency: time.Unix(9, 0)}
				all := []tieredHit{disk}
				for id := range x.rows {
					if (id+seed)%7 == 0 {
						continue
					}
					score := float64((id*seed)%5) / 2
					scores[id] = score
					f := x.rowFile(id)
					kind, entity := searchEntity(f.rel)
					overlap := countWordHits(x.rowLower(id), terms)
					if diskDay && kind == KindChat && score >= 1 {
						score, overlap = 1, 0
					}
					all = append(all, tieredHit{Hit: Hit{Path: f.rel, Line: x.rowText(id)}, Score: score, WordHits: overlap, kind: kind, entity: entity, Recency: f.at, Layer: searchLayerOf(f.rel)})
				}
				c := &searchCoverage{maxCount: len(x.rows) + 1}
				got := x.appendMatches([]tieredHit{disk}, v2ScoreSet{sparse: scores}, terms, diskDay, max(3, limit/8), c)
				if c.total != len(scores) {
					t.Fatalf("coverage %d want %d", c.total, len(scores))
				}
				for _, mixed := range []bool{false, true} {
					if !reflect.DeepEqual(selectTiered(slices.Clone(got), limit, mixed), selectTiered(slices.Clone(all), limit, mixed)) {
						t.Fatalf("diskDay=%t limit=%d seed=%d mixed=%t", diskDay, limit, seed, mixed)
					}
				}
			}
		}
	}
}

func TestHybridLiteralBlockEdges(t *testing.T) {
	want := []uint16{0, 63, 64, 127, 128, 65535}
	var b strings.Builder
	for i := range v2MaxRows {
		if i > 0 {
			b.WriteByte('\n')
		}
		if slices.Contains(want, uint16(i)) {
			b.WriteString("zzzz泉泉")
		} else {
			b.WriteString("plain")
		}
	}
	p := &v2Parsed{raw: b.String(), lines: make([]v2Line, v2MaxRows)}
	p.parse("docs/a.md")
	x := &v2Snapshot{
		files: []v2File{{rel: "docs/a.md", parsed: p, first: 0, end: v2MaxRows}},
		rows:  make([]v2Row, v2MaxRows),
	}
	for i := range x.rows {
		x.rows[i] = v2Row{fileIdx: 0, lineIdx: uint32(i)}
	}
	x.build()
	for _, r := range "z泉" {
		if got := x.literalPostings(r); !slices.Equal(got, want) {
			t.Fatalf("postings for %q: %v", r, got)
		}
	}
}
