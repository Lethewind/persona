package kb

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// The reference functions below state the ranking rules in their plainest
// form: copy hits, delete and insert, sort the values, split the whole path.
// Ranking must keep returning exactly what they return.

func referenceCompareHits(a, b tieredHit) int {
	return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(b.WordHits, a.WordHits),
		b.Recency.Compare(a.Recency), cmp.Compare(b.WindowHits, a.WindowHits),
		cmp.Compare(a.Layer, b.Layer), cmp.Compare(a.Path, b.Path))
}

type referenceBucket struct {
	hits   []tieredHit
	counts map[string]int
}

func (b *referenceBucket) replacement(h tieredHit, limit, entityCap int) int {
	n := len(b.hits)
	if n >= limit && referenceCompareHits(h, b.hits[limit-1]) >= 0 {
		return -1
	}
	drop := n
	if b.counts[h.entity] == entityCap {
		drop = n - 1
		for b.hits[drop].entity != h.entity {
			drop--
		}
		if referenceCompareHits(h, b.hits[drop]) >= 0 {
			return -1
		}
	} else if n == limit {
		drop--
	}
	return drop
}

func (b *referenceBucket) offer(h tieredHit, limit, entityCap int) {
	drop := b.replacement(h, limit, entityCap)
	if drop < 0 {
		return
	}
	if drop < len(b.hits) {
		id := b.hits[drop].entity
		b.counts[id]--
		if b.counts[id] == 0 {
			delete(b.counts, id)
		}
		b.hits = slices.Delete(b.hits, drop, drop+1)
	}
	h.Line = strings.Clone(clip(h.Line, 300))
	pos := sort.Search(len(b.hits), func(i int) bool { return referenceCompareHits(h, b.hits[i]) < 0 })
	b.hits = slices.Insert(b.hits, pos, h)
	b.counts[h.entity]++
}

func referenceSelectTiered(hits []tieredHit, limit int, mixed bool) []tieredHit {
	slices.SortStableFunc(hits, referenceCompareHits)
	counts := make(map[string]int)
	hits = slices.DeleteFunc(hits, func(h tieredHit) bool {
		counts[h.entity]++
		return counts[h.entity] > max(3, limit/8)
	})
	if !mixed || len(hits) <= limit {
		return hits[:min(limit, len(hits))]
	}
	selected := make([]bool, len(hits))
	seen := make(map[string]bool)
	n, derived := 0, 0
	for i, h := range hits {
		if n == limit {
			break
		}
		if reservedKind(h.kind) && !seen[h.kind] {
			seen[h.kind], selected[i] = true, true
			n++
			derived += h.Layer
		}
	}
	for i, h := range hits {
		if n == limit || derived >= derivedQuota(limit, len(hits)) {
			break
		}
		if !selected[i] && h.Layer == layerDerived {
			selected[i] = true
			n++
			derived++
		}
	}
	for _, layer := range []int{layerOriginal, layerDerived} {
		for i, h := range hits {
			if n == limit {
				break
			}
			if !selected[i] && h.Layer == layer {
				selected[i] = true
				n++
			}
		}
	}
	out := make([]tieredHit, 0, limit)
	for i, h := range hits {
		if selected[i] {
			out = append(out, h)
		}
	}
	return out
}

func referenceLayerOf(rel string) int {
	if isProjectLogShardRel(rel) {
		return layerDerived
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 3 && (parts[0] == KindProject || parts[0] == KindTopic) {
		if parts[2] == "summary.md" || parts[2] == "log.md" {
			return layerDerived
		}
	}
	return layerOriginal
}

// referencePrepare gives every file a record to decode, needed or not.
func referencePrepare(d *scanDocument, s *tieredScan) bool {
	rel, t := d.rel, d.text
	d.decoded = &hitJSON{}
	if !s.linkedTextVisible(rel, t.raw) || strings.HasPrefix(rel, KindDoc+"/") && isUntitledDocStubContentDecoded(rel, t.raw, d.decoded) {
		return false
	}
	d.metadata = visibleSearchMetadata(rel, t.raw, s.skips)
	if d.metadata == "" {
		d.decoded = &hitJSON{done: true}
	}
	kind, entity := searchEntity(rel)
	at := s.visibleRecency(rel, t.stat, d.metadata, d.decoded)
	d.hit = tieredHit{Hit: Hit{Path: rel}, kind: kind, entity: entity, Layer: referenceLayerOf(rel), Recency: at}
	return true
}

// tiedHit draws every ranking field from a few values, so most pairs tie on
// several of them. startLine is unique and shows which of two equals came first.
func tiedHit(r *rand.Rand, seq, entities int) tieredHit {
	at := time.Date(2026, 1, 1+r.Intn(2), 0, 0, 0, 0, time.UTC)
	if r.Intn(2) == 0 {
		at = at.In(time.FixedZone("ahead", 9*3600)) // the same instant, written differently
	}
	kinds := []string{KindDoc, KindRecording, KindChat, KindProject, KindTopic, KindPerson, ""}
	kind := kinds[r.Intn(len(kinds))]
	entity := fmt.Sprintf("entity-%d", r.Intn(entities))
	line := fmt.Sprintf("line %d", seq)
	if seq%7 == 0 {
		line += strings.Repeat(" \u6771", 200) // clipped when retained
	}
	return tieredHit{
		Hit:   Hit{Path: fmt.Sprintf("%s/%d", entity, r.Intn(2)), Line: line},
		Score: float64(r.Intn(3)), WordHits: r.Intn(2), WindowHits: r.Intn(2), Layer: r.Intn(2),
		Recency: at, kind: kind, entity: entity, startLine: seq, endLine: seq,
	}
}

func TestSearchBucketOfferParity(t *testing.T) {
	kept, rejected, capped := 0, 0, 0
	for _, limit := range []int{1, 2, 3, 5, 8, 40, 70} {
		// The cap may exceed the limit: a page of one still allows three per entity.
		for _, entityCap := range []int{1, 2, 3, limit, limit + 2} {
			for _, entities := range []int{1, 2, 30} {
				r := rand.New(rand.NewSource(int64(limit*1000 + entityCap*10 + entities)))
				got := &searchBucket{counts: map[string]int{}}
				want := &referenceBucket{counts: map[string]int{}}
				for seq := range 250 {
					h := tiedHit(r, seq, entities)
					drop := want.replacement(h, limit, entityCap)
					if n := got.replacement(h, limit, entityCap); n != drop {
						t.Fatalf("limit=%d cap=%d entities=%d step=%d: replaces %d, want %d", limit, entityCap, entities, seq, n, drop)
					}
					switch {
					case drop < 0:
						rejected++
					case want.counts[h.entity] == entityCap:
						capped++
					default:
						kept++
					}
					want.offer(h, limit, entityCap)
					got.offer(h, limit, entityCap)
					if limit > 2 && cap(got.hits) > limit { // smaller pages leave the room to append
						t.Fatalf("limit=%d cap=%d entities=%d step=%d: room for %d hits", limit, entityCap, entities, seq, cap(got.hits))
					}
					if !slices.Equal(got.hits, want.hits) || !maps.Equal(got.counts, want.counts) {
						t.Fatalf("limit=%d cap=%d entities=%d step=%d\ngot  %+v %v\nwant %+v %v", limit, entityCap, entities, seq, got.hits, got.counts, want.hits, want.counts)
					}
				}
			}
		}
	}
	if kept == 0 || rejected == 0 || capped == 0 {
		t.Fatalf("sequence misses a case: kept=%d rejected=%d capped=%d", kept, rejected, capped)
	}
}

func TestSelectTieredParity(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	cut := 0
	for _, n := range []int{0, 1, 2, 3, 8, 21, 90, 240} {
		for _, limit := range []int{0, 1, 2, 3, 7, 8, 20, 40, 300} {
			for _, entities := range []int{1, 4, 100} {
				hits := make([]tieredHit, 0, n)
				for seq := range n {
					hits = append(hits, tiedHit(r, seq, entities))
				}
				for _, mixed := range []bool{false, true} {
					want := referenceSelectTiered(slices.Clone(hits), limit, mixed)
					got := selectTiered(slices.Clone(hits), limit, mixed)
					if !slices.Equal(got, want) || (got == nil) != (want == nil) {
						t.Fatalf("n=%d limit=%d entities=%d mixed=%t\ngot  %+v\nwant %+v", n, limit, entities, mixed, got, want)
					}
					if len(want) < n {
						cut++
					}
				}
			}
		}
	}
	if cut == 0 {
		t.Fatal("no page was ever cut")
	}
	for _, mixed := range []bool{false, true} {
		if got := selectTiered(nil, 10, mixed); got != nil {
			t.Fatalf("mixed=%t: no candidates became %#v, want nil", mixed, got)
		}
	}
}

func TestTieredScanHitsWithoutCandidates(t *testing.T) {
	for name, buckets := range map[string]map[bucketKey]*searchBucket{
		"no bucket":    nil,
		"counted only": {bucketKey{KindDoc, layerOriginal}: {counts: map[string]int{}}},
	} {
		s := &tieredScan{ws: []string{"cedar"}, buckets: buckets}
		if got := s.hits(&searchReport{}, nil); got != nil {
			t.Fatalf("%s: got %#v, want nil", name, got)
		}
	}
}

func TestSearchLayerOfPathParity(t *testing.T) {
	parts := []string{
		"", ".", "..", KindProject, KindTopic, KindChat, "cedar", ".hidden", "Projects", "summary.md", "log.md", "SUMMARY.md",
		projectLogArchiveDir, "2026-01.md", ".md", ".2026.md", "a..b.md", "2026-01.txt", `cedar\summary.md`, `logs\2026-01.md`,
	}
	paths := []string{""}
	derived, checked := 0, 0
	for depth := 1; depth <= 4; depth++ {
		next := make([]string, 0, len(paths)*len(parts))
		for _, p := range paths {
			for _, part := range parts {
				rel := part
				if depth > 1 {
					rel = p + "/" + part
				}
				next = append(next, rel)
			}
		}
		paths = next
		for _, p := range paths {
			for _, rel := range []string{p, p + "/", "/" + p, p + "/2026-01.md"} {
				want := referenceLayerOf(rel)
				if got := searchLayerOf(rel); got != want {
					t.Fatalf("searchLayerOf(%q) = %d, want %d", rel, got, want)
				}
				derived += want
				checked++
			}
		}
	}
	if derived == 0 || derived == checked {
		t.Fatalf("%d of %d paths are derived, want some of each", derived, checked)
	}
}

// A file that is not an item record has nothing to decode. Its visibility,
// date and bodyless IDs must come out as if it had been given a record.
func TestScanDocumentPrepareParity(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "recordings/session/meta.json", `{"id":"session","title":"cedar","started_at":"2026-03-10T00:00:00Z","note":"secret"}`)
	tierWrite(t, dir, "chats/room/meta.json", `{"id":"room","name":"cedar"}`)
	raws := []string{
		"", "cedar\n", "{", `[]`, `null`,
		`{"id":"a","title":"cedar","modified_at":"2026-01-02T03:04:05Z"}`,
		`{"id":"a","title":"cedar","at":"2026-01-02T03:04:05Z","body_state":"pending_sync"}`,
		`{"title":"cedar","body_state":"pending_sync"}`,
		`{"id":"a","title":" ","content":"cedar"}`,                                 // untitled stub
		`{"id":"a","title":"","modified_at":"2026-01-02T03:04:05Z","kind":7}`,      // untitled, does not decode as an item
		`{"id":"a","title":"cedar","modified_at":"2026-01-02T03:04:05Z","kind":7}`, // dated, does not decode as an item
		"{\n\"id\":\"a\",\n\"title\":\"cedar\",\n\"modified_at\":\"2026-01-02T03:04:05Z\",\n\"body_state\":\"pending_sync\",\n\"note\":\"secret\"\n}",
		`{"slug":"field","name":"cedar","chats":["room"]}`,
		`{"slug":"field","name":"cedar","chats":["absent"]}`,
	}
	rels := []string{
		"README.md", "/outside/docs/a.json", "/outside/notes/a.md", "docs", "docs/", "docs/.json", "docs//a.json", `docs\a.json`,
		"chats/room/messages/2026-01-02.md", "chats/room/meta.json", "moments/posts/001.md",
		"recordings/session/meta.json", "recordings/session/transcript.md", "recordings/absent/minutes.md",
		"projects/field/meta.json", "projects/field/summary.md", "projects/field/logs/2026-01.md", "topics/field/meta.json", "people/ann/summary.md",
	}
	for _, kind := range []string{KindDoc, KindMeeting, KindEvent} {
		rels = append(rels, kind+"/a.json", kind+"/a.md", kind+"/nested/a.json", kind+"/a.json/b")
	}
	secret := func(line string) bool { return strings.Contains(line, "secret") }
	hidden, bodyless, dates := 0, 0, map[time.Time]bool{}
	for _, skipPath := range []func(string) bool{
		nil,
		func(string) bool { return false },
		func(rel string) bool { return strings.HasSuffix(rel, "/meta.json") },
	} {
		for _, skips := range [][]func(string) bool{nil, {secret}} {
			s := &tieredScan{engine: e, ctx: t.Context(), skipPath: skipPath, skips: skips, zone: time.UTC,
				recording: e.Store.recordingSearchSourceContext(t.Context()),
				dayRanks:  map[string]time.Time{"2026-01-02.md": time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}}
			for _, rel := range rels {
				for _, raw := range raws {
					name := fmt.Sprintf("restricted=%t redacted=%t %s %q", skipPath != nil, skips != nil, rel, raw)
					text := newFindText(fileStat{path: filepath.Join(dir, rel), mod: 1_700_000_000_000_000_000, size: int64(len(raw))}, raw)
					want, got := scanDocument{rel: rel, text: text}, scanDocument{rel: rel, text: text}
					visible := referencePrepare(&want, s)
					for range 2 { // later stages reuse the first answer
						if got.prepare(s) != visible {
							t.Fatalf("%s: visible=%t, want %t", name, !visible, visible)
						}
					}
					if !visible {
						hidden++
						continue
					}
					if !reflect.DeepEqual(got.hit, want.hit) || got.metadata != want.metadata {
						t.Fatalf("%s\ngot  %+v %q\nwant %+v %q", name, got.hit, got.metadata, want.hit, want.metadata)
					}
					a, b := &searchCoverage{maxCount: 5}, &searchCoverage{maxCount: 5}
					a.matchDecoded(rel, got.metadata, got.decoded)
					b.matchDecoded(rel, want.metadata, want.decoded)
					if !reflect.DeepEqual(a, b) {
						t.Fatalf("%s: coverage %+v, want %+v", name, a, b)
					}
					bodyless += len(b.ids)
					dates[want.hit.Recency.UTC()] = true
				}
			}
		}
	}
	// The file time, the record's own date, and the recording's start.
	if hidden == 0 || bodyless == 0 || len(dates) < 3 {
		t.Fatalf("cases too narrow: hidden=%d bodyless=%d dates=%v", hidden, bodyless, dates)
	}
}

func rankHit(i int, score float64) tieredHit {
	kind := []string{KindDoc, KindChat, KindProject, KindTopic}[i%4]
	entity := fmt.Sprintf("%s/entity-%03d", kind, i)
	return tieredHit{Hit: Hit{Path: entity + "/summary.md", Line: "a short matching line"}, Score: score, WordHits: 1,
		Recency: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Layer: i % 2, kind: kind, entity: entity, startLine: i, endLine: i}
}

// Small results show what a bucket reserves; full ones show the cost of
// growing and of replacing weaker hits.
func BenchmarkSearchBucketOffer(b *testing.B) {
	const limit = 40
	for _, bc := range []struct {
		name   string
		offers int
	}{{"one", 1}, {"two", 2}, {"five", 5}, {"page", limit}, {"replace", 25 * limit}} {
		hits := make([]tieredHit, bc.offers)
		for i := range hits {
			hits[i] = rankHit(i, float64(i)) // each beats all earlier ones
		}
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				bucket := &searchBucket{counts: make(map[string]int)}
				for _, h := range hits {
					bucket.offer(h, limit, 5)
				}
			}
		})
	}
}

func BenchmarkSelectTiered(b *testing.B) {
	const limit = 40
	for _, bc := range []struct {
		name  string
		n     int
		mixed bool
	}{{"mixed-few", 3, true}, {"mixed-full", 8 * limit, true}, {"kind-few", 3, false}, {"kind-full", 2 * limit, false}} {
		r := rand.New(rand.NewSource(1))
		hits := make([]tieredHit, bc.n)
		for i := range hits {
			hits[i] = rankHit(i, float64(r.Intn(50)))
		}
		scratch := make([]tieredHit, bc.n)
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				copy(scratch, hits) // sorting in place must not find its own output
				selectTiered(scratch, limit, bc.mixed)
			}
		})
	}
}

func BenchmarkSearchLayerOf(b *testing.B) {
	rels := []string{
		"chats/room/messages/2026-01-01.md", "docs/early.json", "recordings/session/transcript.md",
		"projects/field/meta.json", "projects/field/summary.md", "projects/field/logs/2026-01.md", "topics/field/summary.md",
	}
	b.ReportAllocs()
	for b.Loop() {
		for _, rel := range rels {
			searchLayerOf(rel)
		}
	}
}

// Whole queries over a warm store without an index: a word on every page, the
// same word within one kind, and a word found once.
func BenchmarkSearchTieredRanking(b *testing.B) {
	e := buildTierPerfEngine(b)
	tierWrite(b, e.Store.Dir, "docs/single.json", `{"id":"single","title":"Solitary note"}`)
	if err := ageFiles(e.Store.Dir, time.Hour); err != nil {
		b.Fatal(err)
	}
	for _, bc := range []struct{ name, query, kind string }{
		{"every-page", tierPerfTerm, ""}, {"one-kind", tierPerfTerm, KindChat}, {"one-hit", "solitary", ""},
	} {
		b.Run(bc.name, func(b *testing.B) {
			if len(e.searchTieredScoped(bc.query, bc.kind, true, 40, nil).Hits) == 0 {
				b.Fatal("no hits")
			}
			b.ReportAllocs()
			for b.Loop() {
				e.searchTieredScoped(bc.query, bc.kind, true, 40, nil)
			}
		})
	}
}
