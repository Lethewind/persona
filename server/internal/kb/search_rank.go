package kb

import (
	"cmp"
	"encoding/json"
	"math"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// A title has two half-lives of advantage over a body match. A summary
// has one. A future timestamp cannot boost a result beyond its field weight.
func searchDecay(now, at time.Time) float64 {
	return math.Exp2(-max(0, now.Sub(at).Hours()) / (30 * 24))
}

func fieldWeight(rel, line string, terms []string) float64 {
	switch {
	case strings.HasSuffix(rel, ".json"):
		// Stored metadata is normally indented, one field per line. For
		// compact JSON check the matching value, not just the presence of a key.
		if strings.HasPrefix(line, "{") {
			var fields struct {
				Title, Name, Summary, Minutes string
				OneLine                       string `json:"one_line"`
			}
			if json.Unmarshal([]byte(line), &fields) == nil {
				if hasAll(fold(fields.Title), terms) || hasAll(fold(fields.Name), terms) {
					return 4
				}
				if hasAll(fold(fields.Summary), terms) || hasAll(fold(fields.Minutes), terms) || hasAll(fold(fields.OneLine), terms) {
					return 2
				}
			}
		}
		key, _, _ := strings.Cut(line, ":")
		switch strings.TrimSpace(key) {
		case `"title"`, `"name"`:
			return 4
		case `"summary"`, `"minutes"`, `"one_line"`:
			return 2
		}
	case strings.HasSuffix(rel, "/summary.md"), strings.HasSuffix(rel, "/minutes.md"), strings.HasSuffix(rel, "/"+recapMarkdown):
		return 2
	}
	return 1
}

func fieldWeightAlias(rel, line string, groups [][]string) float64 {
	// Score a field with exactly the same original-word and alternative boundary rules as line matching.
	query := aliasQuery{groups: groups}
	return fieldWeightMatch(rel, line, func(raw string) bool { return query.hasAll(fold(raw)) })
}

func fieldWeightMatch(rel, line string, fieldMatches func(string) bool) float64 {
	switch {
	case strings.HasSuffix(rel, ".json"):
		// Stored metadata is normally indented, one field per line. For
		// compact JSON check the matching value, not just the presence of a key.
		if strings.HasPrefix(line, "{") {
			var fields struct {
				Title, Name, Summary, Minutes string
				OneLine                       string `json:"one_line"`
			}
			if json.Unmarshal([]byte(line), &fields) == nil {
				if fieldMatches(fields.Title) || fieldMatches(fields.Name) {
					return 4
				}
				if fieldMatches(fields.Summary) || fieldMatches(fields.Minutes) || fieldMatches(fields.OneLine) {
					return 2
				}
			}
		}
		key, _, _ := strings.Cut(line, ":")
		switch strings.TrimSpace(key) {
		case `"title"`, `"name"`:
			return 4
		case `"summary"`, `"minutes"`, `"one_line"`:
			return 2
		}
	case strings.HasSuffix(rel, "/summary.md"), strings.HasSuffix(rel, "/minutes.md"), strings.HasSuffix(rel, "/"+recapMarkdown):
		return 2
	}
	return 1
}

func searchEntity(rel string) (kind, entity string) {
	kind, rest, _ := strings.Cut(rel, "/")
	switch kind {
	case KindChat, KindRecording, KindProject, KindPerson, KindTopic:
		id, _, _ := strings.Cut(rest, "/")
		return kind, rel[:len(kind)+1+len(id)]
	case KindDoc, KindMeeting, KindEvent:
		return kind, strings.TrimSuffix(rel, filepath.Ext(rel))
	default:
		return "", rel
	}
}

// Strict hits use Score. Nearby and any-word hits leave Score zero and
// preserve the fallback order. Equal lines within a file retain source order.
func compareHits(a, b tieredHit) int { return orderHits(&a, &b) }

// orderHits is compareHits without copying either hit. It stops at the first
// field that differs, so most calls never compare the paths.
func orderHits(a, b *tieredHit) int {
	if c := cmp.Compare(b.Score, a.Score); c != 0 {
		return c
	}
	if c := cmp.Compare(b.WordHits, a.WordHits); c != 0 {
		return c
	}
	if c := b.Recency.Compare(a.Recency); c != 0 {
		return c
	}
	return cmp.Or(cmp.Compare(b.WindowHits, a.WindowHits), cmp.Compare(a.Layer, b.Layer), cmp.Compare(a.Path, b.Path))
}

type searchBucket struct {
	hits   []tieredHit
	counts map[string]int
}

// Keep at most limit hits per kind and layer, replacing weaker candidates
// even when the page or the entity is full. Only retained snippets own bytes.
func (b *searchBucket) replacement(h tieredHit, limit, entityCap int) int {
	n := len(b.hits)
	if n >= limit && orderHits(&h, &b.hits[limit-1]) >= 0 {
		return -1
	}
	drop := n
	if b.counts[h.entity] == entityCap {
		drop = n - 1
		for b.hits[drop].entity != h.entity {
			drop--
		}
		if orderHits(&h, &b.hits[drop]) >= 0 {
			return -1
		}
	} else if n == limit {
		drop--
	}
	return drop
}

func (b *searchBucket) offer(h tieredHit, limit, entityCap int) {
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
	} else {
		// One or two hits reserve nothing extra. Past that, grow quickly
		// toward the page, which is the most this bucket can hold.
		if n := len(b.hits); n > 1 && n == cap(b.hits) {
			b.hits = append(make([]tieredHit, 0, min(4*n, limit)), b.hits...)
		}
		b.hits = append(b.hits, tieredHit{})
	}
	h.Line = strings.Clone(clip(h.Line, 300))
	// The slot at drop is free. Shift the weaker hits before it down by one.
	pos := sort.Search(drop, func(i int) bool { return orderHits(&h, &b.hits[i]) < 0 })
	copy(b.hits[pos+1:drop+1], b.hits[pos:drop])
	b.hits[pos] = h
	b.counts[h.entity]++
}

func reservedKind(kind string) bool {
	return kind == KindDoc || kind == KindRecording || kind == KindChat || kind == KindProject
}

// Apply the entity cap across files and layers before allocating slots.
// Reserve the best hit of each requested source family in score order,
// then honor the original/derived split and backfill unused slots.
// Each kind and layer offers up to a page of candidates but only one page is
// kept, so sort pointers and copy just the winners. found is left unchanged.
func selectTiered(found []tieredHit, limit int, mixed bool) []tieredHit {
	if len(found) == 0 {
		return found
	}
	hits := make([]*tieredHit, len(found))
	for i := range found {
		hits[i] = &found[i]
	}
	slices.SortStableFunc(hits, orderHits)
	counts := make(map[string]int)
	hits = slices.DeleteFunc(hits, func(h *tieredHit) bool {
		counts[h.entity]++
		return counts[h.entity] > max(3, limit/8)
	})
	out := make([]tieredHit, 0, min(limit, len(hits)))
	if !mixed || len(hits) <= limit {
		for _, h := range hits[:min(limit, len(hits))] {
			out = append(out, *h)
		}
		return out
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
	for i, h := range hits {
		if selected[i] {
			out = append(out, *h)
		}
	}
	return out
}
