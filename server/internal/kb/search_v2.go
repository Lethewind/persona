package kb

import (
	"cmp"
	"context"
	"encoding/json"
	"math/bits"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

func (x *v2Snapshot) rowFile(id int) *v2File { return &x.files[x.rows[id].fileIdx] }

func (x *v2Snapshot) rowText(id int) string {
	r := x.rows[id]
	return x.files[r.fileIdx].parsed.lineText(int(r.lineIdx))
}

func (x *v2Snapshot) rowLower(id int) string {
	r := x.rows[id]
	return x.files[r.fileIdx].parsed.lineLower(int(r.lineIdx))
}

func (x *v2Snapshot) rowNormal(id int) string {
	r := x.rows[id]
	return x.files[r.fileIdx].parsed.lineNormal(int(r.lineIdx))
}

func (x *v2Snapshot) rowLine(id int) *v2Line {
	r := x.rows[id]
	return &x.files[r.fileIdx].parsed.lines[r.lineIdx]
}

// build eagerly materializes all snapshot indices (used by direct unit tests).
func (x *v2Snapshot) build() {
	var work sync.WaitGroup
	work.Go(func() { x.ensureLex() })
	work.Go(func() { x.ensureLiteral() })
	work.Wait()
	x.ensureGraph()
}

func (x *v2Snapshot) ensureLex() *v2Lex {
	x.lexOnce.Do(func() {
		x.lex = buildV2Lex(x)
		x.lexBuilt.Store(true)
		x.memBytes.Add(x.lex.memBytes)
	})
	return x.lex
}

func (x *v2Snapshot) ensureGraph() *v2Graph {
	x.graphOnce.Do(func() {
		g := x.buildGraph()
		if len(g.lines) > 0 {
			g.project(x.ensureLex())
		}
		x.graph = g
		x.memBytes.Add(g.memBytes)
	})
	return x.graph
}

// Literal substring searches include punctuation, JSON keys and pieces
// of identifiers that would otherwise be absent from the word index.
// Store ASCII membership directly as compact uint64 bitsets (16x smaller than []uint16).
func (x *v2Snapshot) ensureLiteral() {
	x.literalOnce.Do(func() {
		blocks := (len(x.rows) + 63) / 64
		var uni map[rune][]uint16
		var mem int64
		for id, r := range x.rows {
			mask := uint64(1) << (id & 63)
			block := id >> 6
			lower := x.files[r.fileIdx].parsed.lineLower(int(r.lineIdx))
			for _, ch := range lower {
				if ch < 128 {
					w := x.literalASCII[ch]
					if w == nil {
						w = make([]uint64, blocks)
						x.literalASCII[ch] = w
						mem += int64(blocks) * 8
					}
					w[block] |= mask
					continue
				}
				if uni == nil {
					uni = make(map[rune][]uint16)
				}
				list := uni[ch]
				if len(list) == 0 || list[len(list)-1] != uint16(id) {
					uni[ch] = append(list, uint16(id))
				}
			}
		}
		for ch, w := range x.literalASCII {
			if w == nil {
				continue
			}
			cnt := 0
			for _, word := range w {
				cnt += bits.OnesCount64(word)
			}
			x.literalCount[ch] = cnt
		}
		for _, list := range uni {
			mem += int64(len(list))*2 + 48
		}
		x.literalUni = uni
		x.memBytes.Add(mem)
	})
}

func (x *v2Snapshot) literalPostings(r rune) []uint16 {
	x.ensureLiteral()
	if r < 128 {
		w := x.literalASCII[r]
		if w == nil {
			return nil
		}
		ids := make([]uint16, 0, x.literalCount[r])
		for i, word := range w {
			for ; word != 0; word &= word - 1 {
				ids = append(ids, uint16(i*64+bits.TrailingZeros64(word)))
			}
		}
		return ids
	}
	return x.literalUni[r]
}

// A line matching all terms must contain the least frequent query rune.
// Only verify those candidates, preserving original substring semantics.
func (x *v2Snapshot) candidates(terms []string) []uint16 {
	x.ensureLiteral()
	bestCount := len(x.rows) + 1
	bestASCII := rune(-1)
	var bestUni []uint16
	for _, term := range terms {
		for _, r := range term {
			if r < 128 {
				c := x.literalCount[r]
				if c == 0 {
					return nil
				}
				if c < bestCount {
					bestCount = c
					bestASCII = r
					bestUni = nil
				}
			} else {
				ids := x.literalUni[r]
				if len(ids) == 0 {
					return nil
				}
				if len(ids) < bestCount {
					bestCount = len(ids)
					bestASCII = -1
					bestUni = ids
				}
			}
		}
	}
	if bestASCII >= 0 {
		return x.literalPostings(bestASCII)
	}
	return bestUni
}

// fileMayContainAll uses SIMD whole-file checks to skip non-matching files without
// building a rune literal table. Every line's lower text lives wholly in p.raw or p.lowerBuf.
func fileMayContainAll(p *v2Parsed, terms []string) bool {
	if hasAll(p.raw, terms) {
		return true
	}
	return p.lowerBuf != "" && hasAll(p.lowerBuf, terms)
}

func fileMayContainTerm(p *v2Parsed, term string) bool {
	if strings.Contains(p.raw, term) {
		return true
	}
	return p.lowerBuf != "" && strings.Contains(p.lowerBuf, term)
}

func fileMayContainNormalTerm(p *v2Parsed, term string) bool {
	if strings.Contains(p.raw, term) {
		return true
	}
	if p.lowerBuf != "" && strings.Contains(p.lowerBuf, term) {
		return true
	}
	return p.normBuf != "" && strings.Contains(p.normBuf, term)
}

// fileMayContainEach reports whether every term appears in p.raw or p.lowerBuf.
// Unlike fileMayContainAll (sound only for single-line matches), multi-line
// proximity matches can pair a case-folded line in p.lowerBuf with a lowercase
// or pure-CJK line present only in p.raw.
func fileMayContainEach(p *v2Parsed, terms []string) bool {
	for _, term := range terms {
		if !fileMayContainTerm(p, term) {
			return false
		}
	}
	return true
}

func (x *v2Snapshot) exact(terms []string) []int {
	if len(terms) == 0 || len(x.rows) == 0 {
		return nil
	}
	var ids []int
	for i := range x.files {
		f := &x.files[i]
		if f.first == f.end {
			continue
		}
		p := f.parsed
		if !fileMayContainAll(p, terms) {
			continue
		}
		for id := f.first; id < f.end; id++ {
			li := int(x.rows[id].lineIdx)
			if hasAll(p.lineLower(li), terms) {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// A nearby-line answer must include a candidate and its neighbors in
// the same file. Let the existing formatter build the minimal snippets.
func (x *v2Snapshot) nearby(terms []string) bool {
	if len(terms) < 2 {
		return false
	}
	for i := range x.files {
		f := &x.files[i]
		if f.first == f.end {
			continue
		}
		p := f.parsed
		if !fileMayContainEach(p, terms) {
			continue
		}
		for id := f.first; id < f.end; id++ {
			if !hasAny(p.lineLower(int(x.rows[id].lineIdx)), terms) {
				continue
			}
			for start := max(f.first, id-proximityWindow+1); start <= id; start++ {
				end := min(f.end, start+proximityWindow)
				allFound := true
				for _, term := range terms {
					found := false
					for k := start; k < end; k++ {
						if strings.Contains(p.lineLower(int(x.rows[k].lineIdx)), term) {
							found = true
							break
						}
					}
					if !found {
						allFound = false
						break
					}
				}
				if allFound {
					return true
				}
			}
		}
	}
	return false
}

// The bounded view and its overflow compete at the same stage. Rejected
// rows keep their original text in the request until this pass consumes it.
func (p *searchPlan) scanOverflow(files []*dirEnt) {
	if len(files) == 0 {
		return
	}
	s := p.stages[0]
	s.filter = s.engine.searchFilterAnyContext(s.ctx, p.terms)
	var order searchOrder
	for _, d := range files {
		if h := s.req.handoff; h != nil && h.scored[d.rel] {
			continue
		}
		order.addRanked(d, s.kindFilter, s.req.messages)
	}
	order.sortRanked()
	p.scan(order, nil)
}

// Select the strongest stage that has a match anywhere in the archive.
// In particular an old, exact day beats a partial hit in a newer file.
func (e *Engine) searchHybrid(ctx context.Context, epoch uint64, report searchReport, coverage *searchCoverage, kind string, messages bool, limit int, skipPath func(string) bool, skips []func(string) bool) (searchReport, bool) {
	stats := searchStatsFromContext(ctx)
	if skipPath != nil {
		stats.redactForVisibility()
	}
	req := newSearchRequest(ctx, e, kind, messages, skipPath)
	req.folded = e.foldedMeetingFiles(ctx)
	s := tieredScan{engine: e, ctx: ctx, stats: stats, req: req, kindFilter: kind, skipPath: skipPath, skips: skips, folded: req.folded,
		zone: e.Store.Zone(),
		gen:  e.find.begin(), coverage: coverage, limit: limit, entityCap: max(3, limit/8), now: e.now()}
	req.handoff, _ = ctx.Value(searchHandoffKey{}).(*searchHandoff)
	s.spill = make(map[string]*findText)
	if req.handoff != nil {
		s.spill = req.handoff.texts
		s.recording = req.handoff.recording
	}
	x, overflow := s.snapshot(messages, epoch)
	if x == nil {
		if ctx.Err() != nil && req.handoff == nil && len(s.spill) != 0 {
			plan := s.plan(report, nil)
			for _, d := range v2Order(req.order) {
				if t := s.spill[d.rel]; t != nil {
					plan.consume(d.rel, t, true)
				}
			}
			return plan.finish(report, coverage), true
		}
		return report, ctx.Err() == nil
	}
	plan := s.plan(report, nil)
	if h := req.handoff; h != nil && h.disk != nil {
		stage := plan.stages[0]
		stage.buckets, stage.coverage, stage.matched = h.disk.buckets, h.disk.coverage, h.disk.matched
	}
	var exact []int
	var exactStage *tieredScan
	// A strict in-memory hit also retires weaker disk predicates.
	for i, stage := range plan.stages {
		if stage.mode != fallbackNone {
			break
		}
		if ids := x.exact(stage.ws); len(ids) > 0 {
			exact, exactStage = ids, stage
			plan.stages = plan.stages[:i+1]
			break
		}
	}
	plan.scanOverflow(overflow)
	plan.refresh(req.order)
	var hits []tieredHit
	strict := false
	relaxed := plan.relaxed
	for _, stage := range plan.stages {
		if stage.mode == fallbackNone {
			if stage.matched == 0 && stage != exactStage {
				continue
			}
			// A stronger disk stage may have superseded the view's first hit.
			if stage != exactStage {
				exact = nil
			}
			strict = true
		} else if stage.mode == fallbackProximity {
			if x.nearby(stage.ws) {
				for _, f := range x.files {
					if f.first != f.end && fileMayContainEach(f.parsed, stage.ws) {
						var ft *findText
						if f.parsed.lowerBuf == "" {
							ft = &findText{stat: f.parsed.stat, raw: f.parsed.raw, same: true}
						} else {
							ft = newFindText(f.parsed.stat, f.parsed.raw)
						}
						stage.scanText(f.rel, ft, true)
					}
				}
			}
			if stage.matched == 0 {
				continue
			}
			report.Hits = selectTiered(stage.hits(&report, coverage), limit, kind == "")
			return report, true
		} else if stage.matched == 0 {
			break
		}
		hits = stage.hits(&report, coverage)
		break
	}
	if !strict && len(hits) == 0 && coverage != nil {
		*coverage = searchCoverage{maxCount: coverage.maxCount, outward: coverage.outward, ids: []string{}}
	}
	scores := x.rank(report.Query, relaxed, exact, strict)
	if x.lexBuilt.Load() {
		// Re-check resident budget after lazy index materialization.
		c := &e.Store.search.hybrid
		c.mu.Lock()
		c.trimBudgetLocked()
		c.mu.Unlock()
	}
	// Compare disk and memory hits on the same scale. A literal hit on
	// disk must outrank an inferred alias, regardless of the day's age.
	diskDay := false
	if strict {
		for i := range hits {
			if hits[i].kind == KindChat && strings.Contains(hits[i].Path, "/messages/") {
				diskDay = true
			}
			hits[i].Score = 1
		}
	} else if len(hits) > 0 {
		slices.SortStableFunc(hits, compareHits)
		rank := 1
		for i := range hits {
			if i > 0 && (hits[i-1].WordHits != hits[i].WordHits || hits[i-1].WindowHits != hits[i].WindowHits) {
				rank = i + 1
			}
			w := min(hits[i].WordHits, max(1, len(relaxed)))
			if w <= 1 {
				hits[i].Score = 1.0 / (rrfK + float64(rank))
			} else {
				capped := min(w, min(4, max(2, len(relaxed))))
				hits[i].Score = float64(capped) / (rrfK + float64(rank))
			}
		}
	}
	hits = x.appendMatches(hits, scores, relaxed, diskDay, max(3, limit/8), coverage)
	report.Hits = selectTiered(hits, limit, kind == "")
	for i := range report.Hits {
		h := &report.Hits[i]
		h.Line = strings.Clone(clip(h.Line, 300))
	}
	if !strict && len(hits) > 0 {
		report.Fallback = true
		report.Hybrid = true
		report.FallbackMode = fallbackRelaxedOR
		report.Words = relaxed
	}
	return report, true
}

// v2ScoreSet avoids Go map overhead for both large fallback queries (dense)
// and strict exact queries whose row IDs are already sorted (exactIDs/exactScores).
type v2ScoreSet struct {
	dense       []float64
	exactIDs    []int
	exactScores []float64
	sparse      map[int]float64
}

func (s *v2ScoreSet) add(id int, delta float64) {
	if s.dense != nil {
		s.dense[id] += delta
		return
	}
	s.sparse[id] += delta
}

func (s *v2ScoreSet) get(id int) float64 {
	if s.dense != nil {
		return s.dense[id]
	}
	return s.sparse[id]
}

// appendMatches adds resident hits before the shared cross-file selection.
func (x *v2Snapshot) appendMatches(hits []tieredHit, scores v2ScoreSet, relaxed []string, diskDay bool, capPerEntity int, coverage *searchCoverage) []tieredHit {
	type match struct {
		id, overlap int
		score       float64
	}
	normalRelaxed, normalChanged := v2NormalizeTermsChecked(relaxed)
	rowOverlap := func(id int) int {
		overlap := countWordHits(x.rowLower(id), relaxed)
		if normalChanged || x.rowLine(id).flags&v2FlagNormDiff != 0 {
			if n := countWordHits(x.rowNormal(id), normalRelaxed); n > overlap {
				overlap = n
			}
		}
		return overlap
	}
	top := make([]match, 0, capPerEntity)
	offer := func(id int, score float64, f *v2File, day bool) {
		coverage.match(f.rel, f.metadata())
		dayStrict := day && score >= 1
		if dayStrict {
			score = 1
		}
		overlap := 0
		if len(top) == capPerEntity {
			worst := top[capPerEntity-1]
			if score < worst.score {
				return
			}
			if dayStrict {
				if score == worst.score && 0 <= worst.overlap {
					return
				}
			} else {
				if score == worst.score && worst.overlap >= len(relaxed) {
					return
				}
				overlap = rowOverlap(id)
				if score == worst.score && overlap <= worst.overlap {
					return
				}
			}
			m := match{id: id, overlap: overlap, score: score}
			pos := capPerEntity - 1
			for pos > 0 {
				prev := top[pos-1]
				if cmp.Or(cmp.Compare(prev.score, m.score), cmp.Compare(prev.overlap, m.overlap), cmp.Compare(m.id, prev.id)) >= 0 {
					break
				}
				top[pos] = prev
				pos--
			}
			top[pos] = m
			return
		}
		if !dayStrict {
			overlap = rowOverlap(id)
		}
		m := match{id: id, overlap: overlap, score: score}
		top = append(top, m)
		pos := len(top) - 1
		for pos > 0 {
			prev := top[pos-1]
			if cmp.Or(cmp.Compare(prev.score, m.score), cmp.Compare(prev.overlap, m.overlap), cmp.Compare(m.id, prev.id)) >= 0 {
				break
			}
			top[pos] = prev
			pos--
		}
		top[pos] = m
	}

	if scores.dense != nil {
		dense := scores.dense
		for i := range x.files {
			f := &x.files[i]
			if f.first == f.end {
				continue
			}
			top = top[:0]
			k, entity := searchEntity(f.rel)
			layer := searchLayerOf(f.rel)
			day := diskDay && k == KindChat && strings.Contains(f.rel, "/messages/")
			for id := f.first; id < f.end; id++ {
				if sc := dense[id]; sc > 0 {
					offer(id, sc, f, day)
				}
			}
			for _, m := range top {
				line := int(x.rows[m.id].lineIdx) + 1
				hits = append(hits, tieredHit{Hit: Hit{Path: f.rel, Line: x.rowText(m.id)}, startLine: line, endLine: line,
					kind: k, entity: entity, Layer: layer, Recency: f.at, Score: m.score, WordHits: m.overlap})
			}
		}
		return hits
	}

	if len(scores.exactIDs) > 0 {
		ids := scores.exactIDs
		scs := scores.exactScores
		hits = slices.Grow(hits, min(len(ids), len(x.files)*min(len(ids), capPerEntity)))
		for off := 0; off < len(ids); {
			fi := x.rows[ids[off]].fileIdx
			f := &x.files[fi]
			k, entity := searchEntity(f.rel)
			layer := searchLayerOf(f.rel)
			day := diskDay && k == KindChat && strings.Contains(f.rel, "/messages/")
			end := off + 1
			for end < len(ids) && x.rows[ids[end]].fileIdx == fi {
				end++
			}
			top = top[:0]
			for i := off; i < end; i++ {
				offer(ids[i], scs[i], f, day)
			}
			off = end
			for _, m := range top {
				line := int(x.rows[m.id].lineIdx) + 1
				hits = append(hits, tieredHit{Hit: Hit{Path: f.rel, Line: x.rowText(m.id)}, startLine: line, endLine: line,
					kind: k, entity: entity, Layer: layer, Recency: f.at, Score: m.score, WordHits: m.overlap})
			}
		}
		return hits
	}

	if len(scores.sparse) == 0 {
		return hits
	}
	// Coverage groups contiguous matches by file and equal scores retain
	// source order. Iterating a map here would make both nondeterministic.
	ids := make([]int, 0, len(scores.sparse))
	for id := range scores.sparse {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	hits = slices.Grow(hits, min(len(ids), len(x.files)*min(len(ids), capPerEntity)))
	for len(ids) > 0 {
		fi := x.rows[ids[0]].fileIdx
		f := &x.files[fi]
		k, entity := searchEntity(f.rel)
		layer := searchLayerOf(f.rel)
		day := diskDay && k == KindChat && strings.Contains(f.rel, "/messages/")
		n := 1
		for n < len(ids) && x.rows[ids[n]].fileIdx == fi {
			n++
		}
		top = top[:0]
		for _, id := range ids[:n] {
			offer(id, scores.sparse[id], f, day)
		}
		ids = ids[n:]
		for _, m := range top {
			line := int(x.rows[m.id].lineIdx) + 1
			hits = append(hits, tieredHit{Hit: Hit{Path: f.rel, Line: x.rowText(m.id)}, startLine: line, endLine: line,
				kind: k, entity: entity, Layer: layer, Recency: f.at, Score: m.score, WordHits: m.overlap})
		}
	}
	return hits
}

// Keep a small everyday bridge for unsegmented and spaced scripts.
// Specialized vocabulary belongs in the owner's lexicon or visible aliases.
var everydayTerms = map[string]string{
	"会议": "meeting", "meeting": "会议",
	"日程": "schedule", "schedule": "日程",
	"预算": "budget", "budget": "预算",
	"发票": "invoice", "invoice": "发票",
	"报销": "reimbursement", "reimbursement": "报销",
}

const rrfK = 60.0

// ensureChatRarity precomputes 1 + mean(1/df(term)) for every chat row in one
// linear pass over the lexical postings, avoiding per-query map lookups on fallback.
func (x *v2Snapshot) ensureChatRarity() []float64 {
	x.rarityOnce.Do(func() {
		nRows := len(x.rows)
		if nRows == 0 {
			return
		}
		isChatFile := make([]bool, len(x.files))
		anyChat := false
		for i := range x.files {
			if strings.HasPrefix(x.files[i].rel, KindChat+"/") {
				isChatFile[i] = true
				anyChat = true
			}
		}
		if !anyChat {
			return
		}
		lex := x.ensureLex()
		rarity := make([]float64, nRows)
		rows := x.rows
		for s := range lex.shards {
			sh := &lex.shards[s]
			for term, sp := range sh.postings {
				invDF := 1.0 / float64(sp.len)
				sh.forEach(sp, func(p v2CompactPosting) {
					if !isChatFile[rows[p.row].fileIdx] {
						return
					}
					var totalTF int
					if p.fieldAndTF < v2PostingMulti {
						totalTF = int(p.fieldAndTF & v2PostingTFMask)
					} else {
						for _, n := range sh.postingTF(term, p) {
							totalTF += int(n)
						}
					}
					rarity[p.row] += float64(totalTF) * invDF
				})
			}
		}
		for id, r := range rows {
			if !isChatFile[r.fileIdx] {
				continue
			}
			l := &x.files[r.fileIdx].parsed.lines[r.lineIdx]
			termCount := int(l.lengths[0]) + int(l.lengths[1]) + int(l.lengths[2])
			if termCount > 0 {
				rarity[id] = 1 + rarity[id]/float64(termCount)
			} else {
				rarity[id] = 1
			}
		}
		x.chatRarity = rarity
		x.memBytes.Add(int64(len(rarity)) * 8)
	})
	return x.chatRarity
}

func v2IsPureASCIIAlnum(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf || !v2ASCIIAlnum[s[i]] {
			return false
		}
	}
	return true
}

func v2ASCIIBoundaryLeft(s string, pos int) bool {
	if pos == 0 {
		return true
	}
	b := s[pos-1]
	if b < utf8.RuneSelf {
		return !v2ASCIIAlnum[b]
	}
	r, _ := utf8.DecodeLastRuneInString(s[:pos])
	if !unicode.IsLetter(r) && !unicode.IsNumber(r) {
		return true
	}
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func v2ASCIIBoundaryRight(s string, end int) bool {
	if end == len(s) {
		return true
	}
	b := s[end]
	if b < utf8.RuneSelf {
		return !v2ASCIIAlnum[b]
	}
	r, _ := utf8.DecodeRuneInString(s[end:])
	if !unicode.IsLetter(r) && !unicode.IsNumber(r) {
		return true
	}
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// v2CountASCIITerm counts whole-token occurrences of a pure lowercase ASCII alphanumeric term
// using SIMD strings.Index, matching v2ForEachToken(..., true, ...) exactly.
func v2CountASCIITerm(s, term string) uint16 {
	var count uint16
	off := 0
	tlen := len(term)
	for off < len(s) {
		idx := strings.Index(s[off:], term)
		if idx < 0 {
			break
		}
		pos := off + idx
		end := pos + tlen
		if v2ASCIIBoundaryLeft(s, pos) && v2ASCIIBoundaryRight(s, end) {
			if count < 0xFFFF {
				count++
			}
		}
		off = pos + 1
	}
	return count
}

// rankStrictWithoutLex computes exact BM25 ordinal ranks for strict hits without
// materializing the full inverted index whenever every exact row has equal per-term
// field-TF across query terms (an algebraic identity: sum(idf_t)*f(r) preserves order).
// Returns (exactScores aligned with exact, true) if exact; returns (nil, false) if full IDF weights are required.
func (x *v2Snapshot) rankStrictWithoutLex(terms []string, exact []int) ([]float64, bool) {
	out := make([]float64, len(exact))
	for i := range out {
		out[i] = 1
	}
	if len(exact) == 0 || len(terms) == 0 {
		return out, true
	}
	const k1, b = 1.2, 0.65
	var invAvg [v2LexFieldCount]float64
	for field := range v2LexFieldCount {
		if x.fieldTotal[field] > 0 {
			invAvg[field] = float64(x.fieldCount[field]) / float64(x.fieldTotal[field])
		}
	}
	allASCII := true
	for _, t := range terms {
		if !v2IsPureASCIIAlnum(t) {
			allASCII = false
			break
		}
	}
	var termSet map[string]int
	if !allASCII && len(terms) > 8 {
		termSet = make(map[string]int, len(terms))
		for i, t := range terms {
			termSet[t] = i
		}
	}
	now := time.Now()
	fileBoost := make([]float64, len(x.files))
	boosted := make([]bool, len(x.files))
	hits := make([]v2Rank, 0, len(exact))
	tfPerTerm := make([][v2LexFieldCount]uint16, len(terms))
	uniformScore := true
	firstScore := 0.0

	for idx, id := range exact {
		r := x.rows[id]
		f := &x.files[r.fileIdx]
		p := f.parsed
		li := int(r.lineIdx)
		l := &p.lines[li]
		normal := p.lineNormal(li)
		var tf float64
		if allASCII && !(p.isJSON && len(normal) > 0 && (normal[0] == '{' || normal[0] == '"')) {
			field := int(p.baseField)
			if len(normal) > 0 && normal[0] == '#' && strings.HasPrefix(strings.TrimLeft(normal, "#"), " ") {
				field = v2LexTitle
			}
			firstCnt := v2CountASCIITerm(normal, terms[0])
			for ti := 1; ti < len(terms); ti++ {
				if v2CountASCIITerm(normal, terms[ti]) != firstCnt {
					return nil, false
				}
			}
			if firstCnt > 0 {
				relative := float64(l.lengths[field]) * invAvg[field]
				tf = float64(int(firstCnt)<<field) / (1 - b + b*max(0.5, relative))
			}
		} else {
			clear(tfPerTerm)
			matchTok := func(field int, tok string) {
				if termSet != nil {
					if ti, ok := termSet[tok]; ok {
						tfPerTerm[ti][field]++
					}
					return
				}
				for ti, t := range terms {
					if tok == t {
						tfPerTerm[ti][field]++
						return
					}
				}
			}
			if p.isJSON && len(normal) > 0 && (normal[0] == '{' || normal[0] == '"') {
				v2ForEachFieldToken(f.rel, true, p.baseField, normal, matchTok)
			} else {
				field := int(p.baseField)
				if len(normal) > 0 && normal[0] == '#' && strings.HasPrefix(strings.TrimLeft(normal, "#"), " ") {
					field = v2LexTitle
				}
				v2ForEachToken(normal, true, func(tok string) {
					matchTok(field, tok)
				})
			}
			// Check whether all query terms share the exact same field-TF vector on this row.
			first := tfPerTerm[0]
			for ti := 1; ti < len(terms); ti++ {
				if tfPerTerm[ti] != first {
					return nil, false
				}
			}
			for field, n := range first {
				if n == 0 {
					continue
				}
				relative := float64(l.lengths[field]) * invAvg[field]
				tf += float64(int(n)<<field) / (1 - b + b*max(0.5, relative))
			}
		}
		if tf == 0 {
			continue
		}
		if !boosted[r.fileIdx] {
			fileBoost[r.fileIdx] = v2LexBoost(f.rel, f.at, now)
			boosted[r.fileIdx] = true
		}
		sc := ((k1 + 1) * tf / (k1 + tf)) * fileBoost[r.fileIdx]
		if len(hits) == 0 {
			firstScore = sc
		} else if sc != firstScore {
			uniformScore = false
		}
		hits = append(hits, v2Rank{id: idx, score: sc})
	}
	if uniformScore {
		const rank1 = 1 / (rrfK + 1)
		for _, h := range hits {
			out[h.id] += rank1
		}
		return out, true
	}
	sortV2(hits)
	rank := 1
	for i, h := range hits {
		if i > 0 && hits[i-1].score != h.score {
			rank = i + 1
		}
		out[h.id] += 1 / (rrfK + float64(rank))
	}
	return out, true
}

// Fuse only ordinal ranks. The usual RRF constant smooths small movements
// at the top of each list. Equal component scores share the same rank.
func (x *v2Snapshot) rank(raw string, relaxed []string, exact []int, strict bool) v2ScoreSet {
	q := prepareV2Query(raw)
	terms := q.terms
	if !strict {
		for _, t := range q.terms {
			if alt := everydayTerms[t]; alt != "" {
				terms = append(terms, alt)
			}
		}
		if len(terms) > len(q.terms) {
			terms = slices.Clone(terms)
			slices.Sort(terms)
			terms = slices.Compact(terms)
		}
	}
	if strict {
		if !x.hasAliases && !x.lexBuilt.Load() {
			if exactScores, ok := x.rankStrictWithoutLex(terms, exact); ok {
				return v2ScoreSet{exactIDs: exact, exactScores: exactScores}
			}
		}
		scores := v2ScoreSet{sparse: make(map[int]float64, len(exact))}
		for _, id := range exact {
			scores.sparse[id] = 1
		}
		add := func(hits []v2Rank, graph bool) {
			rank := 1
			for i, h := range hits {
				if i > 0 && hits[i-1].score != h.score {
					rank = i + 1
				}
				if scores.sparse[h.id] == 0 && (!graph || h.score < 2 || len(relaxed) > 1 && !hasAny(x.rowLower(h.id), relaxed)) {
					continue
				}
				scores.sparse[h.id] += 1 / (rrfK + float64(rank))
			}
		}
		lex := x.ensureLex()
		if len(exact) > 0 {
			add(lex.scoresForExact(terms, exact), false)
		}
		if x.hasAliases {
			add(x.ensureGraph().scores(q), true)
		}
		return scores
	}

	lex := x.ensureLex()
	lexHits := lex.scores(terms, 1)
	graphHits := x.ensureGraph().scores(q)
	compounds := v2CompoundTokens(raw)
	var compoundHits []v2Rank
	if len(compounds) > 0 {
		compoundHits = x.rankSubstrings(compounds)
	}
	var relaxedHits []v2Rank
	if len(relaxed) > 1 {
		relaxedHits = x.rankSubstrings(v2NormalizeTerms(relaxed))
	}

	var scores v2ScoreSet
	if (len(lexHits)+len(relaxedHits)) >= len(x.rows)/8 && len(x.rows) >= 256 {
		scores.dense = make([]float64, len(x.rows))
	} else {
		scores.sparse = make(map[int]float64, len(lexHits)+len(graphHits)+len(compoundHits)+len(relaxedHits))
	}
	add := func(hits []v2Rank) {
		rank := 1
		for i, h := range hits {
			if i > 0 && hits[i-1].score != h.score {
				rank = i + 1
			}
			scores.add(h.id, 1/(rrfK+float64(rank)))
		}
	}
	add(lexHits)
	add(graphHits)
	add(compoundHits)
	if len(relaxedHits) > 0 {
		rank := 1
		for i, h := range relaxedHits {
			if i > 0 && relaxedHits[i-1].score != h.score {
				rank = i + 1
			}
			matched := int(h.score) / 8
			scale := 0.5
			if matched >= 2 {
				scale = float64(min(matched, 4) - 1)
			}
			scores.add(h.id, scale/(rrfK+float64(rank)))
		}
	}
	// For unsegmented text a paraphrase may break every bigram.
	// Only admit single-character evidence with two distinct witnesses.
	var chars []string
	for _, t := range q.terms {
		if isAllCJK(t) {
			for _, r := range t {
				chars = append(chars, string(r))
			}
		}
	}
	slices.Sort(chars)
	if chars = slices.Compact(chars); len(chars) > 2 {
		charHits := lex.scores(chars, 2)
		hasStrong := len(lexHits) > 0 || len(graphHits) > 0 || len(compoundHits) > 0 || len(relaxedHits) > 0
		filterCharsOnly := len(q.terms) >= 3 && hasStrong
		rank := 1
		for i, h := range charHits {
			if i > 0 && charHits[i-1].score != h.score {
				rank = i + 1
			}
			if filterCharsOnly && scores.get(h.id) == 0 {
				continue
			}
			scores.add(h.id, 1/(rrfK+float64(rank)))
		}
	}
	// A visible heading provides context only inside its own summary.
	chatRarity := x.ensureChatRarity()
	titles := make(map[*v2File]float64)
	if scores.dense != nil {
		dense := scores.dense
		for i := range x.files {
			f := &x.files[i]
			if f.first == f.end {
				continue
			}
			isChat := len(chatRarity) > 0 && strings.HasPrefix(f.rel, KindChat+"/")
			isDerived := searchLayerOf(f.rel) == layerDerived
			for id := f.first; id < f.end; id++ {
				sc := dense[id]
				if sc == 0 {
					continue
				}
				if isChat {
					sc *= 1 + 0.002*(chatRarity[id]-1)
					dense[id] = sc
				}
				if isDerived && strings.HasPrefix(x.rowText(id), "# ") {
					titles[f] = max(titles[f], sc)
				}
			}
		}
	} else {
		for id, score := range scores.sparse {
			f := x.rowFile(id)
			if len(chatRarity) > 0 && strings.HasPrefix(f.rel, KindChat+"/") {
				score *= 1 + 0.002*(chatRarity[id]-1)
				scores.sparse[id] = score
			}
			if strings.HasPrefix(x.rowText(id), "# ") && searchLayerOf(f.rel) == layerDerived {
				titles[f] = max(titles[f], score)
			}
		}
	}
	for f, score := range titles {
		hasBodyHit := false
		for i := f.first; i < f.end; i++ {
			if !strings.HasPrefix(x.rowText(i), "#") && scores.get(i) > 0 {
				hasBodyHit = true
				break
			}
		}
		if hasBodyHit {
			bonus := 0.25 * score
			for i := f.first; i < f.end; i++ {
				if !strings.HasPrefix(x.rowText(i), "#") && scores.get(i) > 0 {
					scores.add(i, bonus)
				}
			}
			continue
		}
		for i := f.first; i < f.end; i++ {
			if !strings.HasPrefix(x.rowText(i), "# ") {
				continue
			}
			hs := scores.get(i)
			if hs <= 0 {
				continue
			}
			bonus := 0.25 * hs
			for j := i + 1; j < f.end; j++ {
				txt := x.rowText(j)
				if strings.HasPrefix(txt, "#") {
					break
				}
				if strings.TrimSpace(txt) != "" {
					scores.add(j, bonus)
					break
				}
			}
		}
	}
	return scores
}

func v2IsASCIILowerBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= utf8.RuneSelf || (b >= 'A' && b <= 'Z') {
			return false
		}
	}
	return true
}

func v2NormalizeTermsChecked(terms []string) ([]string, bool) {
	for i, t := range terms {
		if v2IsASCIILowerBytes(t) {
			continue
		}
		nt := v2Normalize(t)
		if nt == t {
			continue
		}
		out := make([]string, 0, len(terms))
		out = append(out, terms[:i]...)
		if nt != "" && !slices.Contains(out, nt) {
			out = append(out, nt)
		}
		for _, rest := range terms[i+1:] {
			nr := v2Normalize(rest)
			if nr != "" && !slices.Contains(out, nr) {
				out = append(out, nr)
			}
		}
		return out, true
	}
	return terms, false
}

func v2NormalizeTerms(terms []string) []string {
	out, _ := v2NormalizeTermsChecked(terms)
	return out
}

func v2CompoundTokens(raw string) []string {
	if raw == "" {
		return nil
	}
	hasTrigger := false
	hasNonASCII := false
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if b >= utf8.RuneSelf {
			hasNonASCII = true
			break
		}
		switch b {
		case '_', '/', '.', '-', ':':
			hasTrigger = true
		}
	}
	if !hasNonASCII && !hasTrigger {
		return nil
	}
	normal := v2Normalize(raw)
	if normal == "" {
		return nil
	}
	var out []string
	add := func(tok string) {
		if tok != "" && !slices.Contains(out, tok) {
			out = append(out, tok)
		}
	}
	isCompoundDelim := func(r rune) bool {
		switch r {
		case '_', '/', '.', '-', ':':
			return true
		}
		return false
	}
	isSentenceEdge := func(r rune) bool {
		switch r {
		case ',', ';', '!', '?', '(', ')', '[', ']', '{', '}', '<', '>', '"', '\'':
			return true
		}
		return false
	}
	qualifies := func(tok string) bool {
		hasDelim := false
		hasCJK := false
		hasASCIIAlnum := false
		alnumCount := 0
		for _, r := range tok {
			if isCompoundDelim(r) {
				hasDelim = true
				continue
			}
			if isCJKRune(r) {
				hasCJK = true
				alnumCount++
				continue
			}
			if r < utf8.RuneSelf && v2ASCIIAlnum[r] {
				hasASCIIAlnum = true
				alnumCount++
				continue
			}
			if unicode.IsLetter(r) || unicode.IsNumber(r) {
				alnumCount++
			}
		}
		return alnumCount >= 2 && (hasDelim || (hasCJK && hasASCIIAlnum))
	}
	var start int
	inSeg := false
	flush := func(end int) {
		if !inSeg {
			return
		}
		inSeg = false
		seg := strings.TrimRight(strings.TrimFunc(normal[start:end], isSentenceEdge), ".:")
		if seg == "" {
			return
		}
		if qualifies(seg) {
			add(seg)
		}
		subStart := -1
		for i, r := range seg {
			if isCJKRune(r) {
				if subStart >= 0 {
					sub := strings.TrimRight(strings.TrimFunc(seg[subStart:i], isSentenceEdge), ".:")
					if qualifies(sub) {
						add(sub)
					}
					subStart = -1
				}
			} else if subStart < 0 {
				subStart = i
			}
		}
		if subStart > 0 {
			sub := strings.TrimRight(strings.TrimFunc(seg[subStart:], isSentenceEdge), ".:")
			if qualifies(sub) {
				add(sub)
			}
		}
	}
	for i, r := range normal {
		if isCJKQuerySeparator(r) {
			flush(i)
			continue
		}
		if !inSeg {
			start = i
			inSeg = true
		}
	}
	flush(len(normal))
	return out
}

func v2RowFieldWeight(f *v2File, normal string, terms []string) int {
	p := f.parsed
	if p.isJSON && len(normal) > 0 && (normal[0] == '{' || normal[0] == '"') {
		if normal[0] == '{' {
			var fields struct {
				Title, Name, Summary, Minutes string
				OneLine                       string `json:"one_line"`
			}
			if json.Unmarshal([]byte(normal), &fields) == nil {
				if hasAny(v2Normalize(fields.Title), terms) || hasAny(v2Normalize(fields.Name), terms) {
					return 4
				}
				if hasAny(v2Normalize(fields.Summary), terms) || hasAny(v2Normalize(fields.Minutes), terms) || hasAny(v2Normalize(fields.OneLine), terms) {
					return 2
				}
				return 1
			}
		}
		key, _, _ := strings.Cut(normal, ":")
		switch strings.TrimSpace(key) {
		case `"title"`, `"name"`:
			return 4
		case `"summary"`, `"minutes"`, `"one_line"`:
			return 2
		}
		return 1
	}
	if len(normal) > 0 && normal[0] == '#' && strings.HasPrefix(strings.TrimLeft(normal, "#"), " ") {
		return 4
	}
	if p.baseField == v2LexSummary {
		return 2
	}
	return 1
}

func (x *v2Snapshot) rankSubstrings(terms []string) []v2Rank {
	if len(terms) == 0 || len(x.rows) == 0 {
		return nil
	}
	var hits []v2Rank
	var active []string
	for i := range x.files {
		f := &x.files[i]
		if f.first == f.end {
			continue
		}
		p := f.parsed
		active = active[:0]
		for _, term := range terms {
			if fileMayContainNormalTerm(p, term) {
				active = append(active, term)
			}
		}
		if len(active) == 0 {
			continue
		}
		for id := f.first; id < f.end; id++ {
			normal := p.lineNormal(int(x.rows[id].lineIdx))
			matched := 0
			for _, term := range active {
				if strings.Contains(normal, term) {
					matched++
				}
			}
			if matched == 0 {
				continue
			}
			w := v2RowFieldWeight(f, normal, active)
			hits = append(hits, v2Rank{id: id, score: float64(matched*8 + w)})
		}
	}
	sortV2(hits)
	return hits
}
