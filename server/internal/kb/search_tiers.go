package kb

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kb/kblexicon"
)

// Tier-quota interleaved search for the kb_search tool.
//
// The knowledge base holds two source layers:
//
//   - layerOriginal (primary records): chat message days, mail/message originals, meeting transcripts and minutes
//     originals, document originals and notes, plus the per-source profile pages and the ExtraDirs note files.
//   - layerDerived (curation pages): the distilled pages the knowledge curation writes from those records for
//     projects and topics — projects/<id>/summary.md, projects/<id>/log.md and topics/<slug>/summary.md.
//
// The search ranks across all matching files, reserves slots across kinds
// and layers, and relaxes the match only when no strict results exist.

// Source layers for a search hit. They are untyped constants rather than a named int type: the kb domain ratchet
// counts named primitive type declarations against a baseline that only shrinks.
const (
	// layerOriginal is a primary record or a per-source page (chat days, transcripts, docs, notes, …).
	layerOriginal = 0
	// layerDerived is a curated project/topic summary or log page distilled from primary records.
	layerDerived = 1

	fallbackNone      = 0
	fallbackProximity = 1
	fallbackRelaxedOR = 2
)

// searchLayerTag is the stable, English, model-facing label rendered before each hit line.
func searchLayerTag(layer int) string {
	if layer == layerDerived {
		return "[derived]"
	}
	return "[original]"
}

// tieredHit carries the source layer, strict score and fallback match metadata.
type tieredHit struct {
	Hit
	Layer        int
	WordHits     int
	WindowHits   int
	Recency      time.Time
	Score        float64
	kind, entity string
}

// searchReport is the result of searchTiered; FormatSearchReport renders it for the kb_search tool.
type searchReport struct {
	Query            string
	Words            []string
	Hits             []tieredHit
	Fallback         bool
	FallbackMode     int
	SkippedExtraDirs int
	AliasExpanded    bool
}

// aliasQuery keeps each original query word as one AND group. A group matches when the text contains the original
// word or any of its alternatives, so adding synonyms never requires every synonym on the same line.
type aliasQuery struct {
	groups [][]string
	terms  []string
}

func (q *aliasQuery) hasAll(lowered string) bool {
	if q == nil {
		return true
	}
	for _, group := range q.groups {
		matched := false
		for i, term := range group {
			if term == "" {
				continue
			}
			// The original query word keeps the default substring semantics. Boundary matching is only for
			// alternatives, so mixed-script text and inflected words do not lose the original recall.
			if (i == 0 && strings.Contains(lowered, term)) || (i > 0 && kblexicon.ContainsFolded(lowered, term)) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// searchLayerOf classifies a slash-form path relative to the data dir (or an absolute ExtraDir path) into the
// original or derived layer. Only the curation's distilled project/topic pages are derived; every other searched
// file is a primary record or a per-source profile.
func searchLayerOf(rel string) int {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 3 && (parts[0] == KindProject || parts[0] == KindTopic) {
		if parts[2] == "summary.md" || parts[2] == "log.md" {
			return layerDerived
		}
	}
	return layerOriginal
}

// hasAny reports whether lowered text contains at least one of the folded query words (the relaxed OR gate).
func hasAny(lowered string, ws []string) bool {
	for _, w := range ws {
		if strings.Contains(lowered, w) {
			return true
		}
	}
	return false
}

// countWordHits counts the distinct query words found in a folded line.
func countWordHits(foldedLine string, ws []string) int {
	n := 0
	for _, w := range ws {
		if strings.Contains(foldedLine, w) {
			n++
		}
	}
	return n
}

// Prefer source dates to the time an archive was copied. Recordings use
// the same accepted metadata snapshot as searchText (including journal undo).
func (s *tieredScan) hitRecency(rel string, st fileStat, raw string) time.Time {
	kind, id, _ := entryOf(rel)
	switch kind {
	case KindChat:
		if strings.Contains(rel, "/messages/") {
			if d := s.dayRanks[filepath.Base(rel)]; !d.IsZero() {
				return d
			}
		}
	case KindRecording:
		var meta struct {
			Started time.Time `json:"started_at"`
		}
		data := s.recording[id]["meta.json"]
		if r := dateOnlyRecording(data); r != nil {
			return s.calendarRank(r.DateOnly())
		}
		if json.Unmarshal(data, &meta) == nil && !meta.Started.IsZero() {
			return meta.Started
		}
		if st.mod == 0 {
			if f := statFile(st.path); f.ok {
				return time.Unix(0, f.mod)
			}
		}
	case KindDoc, KindMeeting, KindEvent:
		var meta struct {
			Modified time.Time `json:"modified_at"`
			At       time.Time `json:"at"`
		}
		if json.Unmarshal([]byte(raw), &meta) == nil {
			if !meta.Modified.IsZero() {
				return meta.Modified
			}
			if !meta.At.IsZero() {
				return meta.At
			}
		}
	}
	return time.Unix(0, st.mod)
}

func lineSkipped(l string, skips []func(line string) bool) bool {
	for _, f := range skips {
		if f(l) {
			return true
		}
	}
	return false
}

type bucketKey struct {
	kind  string
	layer int
}

type tieredScan struct {
	engine           *Engine
	ws               []string
	filter           *searchFilter
	kindFilter       string
	skipPath         func(string) bool
	skips            []func(string) bool
	folded           func(string) bool
	recording        map[string]map[string][]byte
	coverage         *searchCoverage
	alias            *aliasQuery
	now              time.Time
	zone             *time.Location
	dayRanks         map[string]time.Time
	gen              uint64
	limit, entityCap int
	mode             int
	buckets          map[bucketKey]*searchBucket
}

// calendarRank orders date-only sources by archive day, never by the UTC
// placeholder on an import. The boundary is a sort key, not a meeting time.
func (s *tieredScan) calendarRank(date string) time.Time {
	at, _ := time.ParseInLocation(time.DateOnly, date, s.zone)
	return at
}

// collectTiered visits every eligible file that can improve the result.
// Index pruning is independent of both the page size and the coverage counter.
func (e *Engine) collectTiered(ws []string, filter *searchFilter,
	extraDirs []string, messages bool, limit, mode int, kindFilter string,
	skipPath func(rel string) bool, skips []func(line string) bool, coverage *searchCoverage,
) []tieredHit {
	return e.collectTieredWithAlias(ws, filter, extraDirs, messages, limit, mode, kindFilter, skipPath, skips, coverage, nil)
}

func (e *Engine) collectTieredWithAlias(ws []string, filter *searchFilter,
	extraDirs []string, messages bool, limit, mode int, kindFilter string,
	skipPath func(rel string) bool, skips []func(line string) bool, coverage *searchCoverage, alias *aliasQuery,
) []tieredHit {
	s := tieredScan{engine: e, ws: ws, filter: filter, kindFilter: kindFilter, skipPath: skipPath, skips: skips,
		folded: e.foldedMeetingFiles(), coverage: coverage, alias: alias, now: e.now(), zone: e.Store.Zone(), gen: e.find.begin(), limit: limit,
		entityCap: max(3, limit/8), mode: mode, buckets: make(map[bucketKey]*searchBucket)}
	if kindFilter == "" || kindFilter == KindRecording {
		s.recording = e.Store.recordingSearchView()
	}
	o := e.rankedFiles(kindFilter, messages)
	if messages && (kindFilter == "" || kindFilter == KindChat) {
		// Rank each distinct date once. Pruning and scoring must agree even
		// across a zone change, and index workers only read this table.
		s.dayRanks = make(map[string]time.Time)
		for _, d := range o.days {
			if _, seen := s.dayRanks[d.name]; !seen {
				s.dayRanks[d.name] = s.calendarRank(strings.TrimSuffix(d.name, ".md"))
			}
		}
		s.scanEnts(o.days, true, limit)
	}
	var derived []*dirEnt
	files := o.files
	if mode == fallbackNone && kindFilter == "" {
		files = make([]*dirEnt, 0, len(o.files))
		for _, d := range o.files {
			if searchLayerOf(d.rel) == layerDerived {
				derived = append(derived, d)
			} else {
				files = append(files, d)
			}
		}
	}
	s.scanEnts(files, false, limit)
	// If enough originals from non-curated kinds already match, derived
	// pages cannot backfill. Keep a full pool when layers share entities.
	n := 0
	for k, b := range s.buckets {
		if k.kind != KindProject && k.kind != KindTopic {
			n += len(b.hits)
		}
	}
	capacity := limit
	if n >= limit && s.buckets[bucketKey{KindProject, layerOriginal}] == nil &&
		s.buckets[bucketKey{KindTopic, layerOriginal}] == nil {
		capacity = max(1, derivedQuota(limit, 1))
	}
	s.scanEnts(derived, false, capacity)
	if kindFilter == "" {
		for _, dir := range extraDirs {
			_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if d.IsDir() && p != dir && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				if !d.IsDir() && strings.HasSuffix(p, ".md") {
					rel, err := filepath.Rel(s.engine.Store.Dir, p)
					if err != nil || strings.HasPrefix(rel, "..") {
						if skipPath == nil || !skipPath(p) {
							s.scanFile(p, filepath.ToSlash(p))
						}
					} else if s.eligible(filepath.ToSlash(rel)) {
						s.scanFile(p, filepath.ToSlash(rel))
					}
				}
				return nil
			})
		}
		s.scanEnts(o.moments, false, limit)
	}
	var out []tieredHit
	for _, b := range s.buckets {
		out = append(out, b.hits...)
	}
	return selectTiered(out, limit, kindFilter == "")
}

func (s *tieredScan) eligible(rel string) bool {
	return (s.kindFilter == "" || strings.HasPrefix(rel, s.kindFilter+"/")) &&
		kbSearchAllowed(rel) && (s.skipPath == nil || !s.skipPath(rel)) && !s.folded(rel)
}

func (s *tieredScan) scanText(rel string, t *findText, ok bool) {
	if s.alias != nil && s.mode == fallbackNone {
		s.scanTextAlias(rel, t, ok)
		return
	}
	if !ok {
		return
	}
	if s.mode == fallbackRelaxedOR {
		if !hasAny(t.lower, s.ws) {
			return
		}
	} else if !hasAll(t.lower, s.ws) {
		return
	}
	if strings.HasPrefix(rel, KindDoc+"/") && isUntitledDocStubContent(rel, t.raw) {
		return
	}
	kind, entity := searchEntity(rel)
	at := s.hitRecency(rel, t.stat, t.raw)
	h := tieredHit{Hit: Hit{Path: rel}, kind: kind, entity: entity, Layer: searchLayerOf(rel), Recency: at}
	key := bucketKey{kind, h.Layer}
	b := s.buckets[key]
	if b == nil {
		b = &searchBucket{counts: make(map[string]int)}
		s.buckets[key] = b
	}
	if s.mode == fallbackProximity {
		// Every window in a file has the same rank.
		n := s.entityCap
		if s.coverage != nil {
			n = max(n, s.coverage.maxCount-s.coverage.total)
		}
		h.WordHits, h.WindowHits = len(s.ws), len(s.ws)
		for _, snippet := range proximitySnippets(t, s.ws, s.skips, n) {
			s.coverage.match(rel, t.raw)
			h.Line = snippet
			b.offer(h, s.limit, s.entityCap)
		}
		return
	}
	if s.mode == fallbackRelaxedOR {
		lines := nonEmptyLines(t, s.skips)
		for i, ln := range lines {
			if !hasAny(ln.folded, s.ws) {
				continue
			}
			s.coverage.match(rel, t.raw)
			h.Line = ln.trimmed
			h.WordHits = countWordHits(ln.folded, s.ws)
			h.WindowHits = windowWordHits(lines, i, s.ws)
			b.offer(h, s.limit, s.entityCap)
		}
		return
	}

	decay := searchDecay(s.now, at)
	uniform := !strings.HasSuffix(rel, ".json")
	matched := 0
	for l := range strings.SplitSeq(t.raw, "\n") {
		fl := l
		if !t.same {
			fl = fold(l)
		}
		if !hasAll(fl, s.ws) || lineSkipped(l, s.skips) {
			continue
		}
		s.coverage.match(rel, t.raw)
		if !uniform || matched < s.entityCap {
			h.Line = strings.TrimSpace(l)
			h.Score = fieldWeight(rel, h.Line, s.ws) * decay
			b.offer(h, s.limit, s.entityCap)
		}
		matched++
		if uniform && matched >= s.entityCap && (s.coverage == nil || s.coverage.full()) {
			break // later lines of this file cannot improve the rank
		}
	}
}

func (s *tieredScan) scanFile(p, rel string) {
	t, _, ok := s.engine.searchText(p, s.gen, s.recording)
	s.scanText(rel, t, ok)
}

// scanTextAlias is the strict same-line path with synonym OR groups. It is separate from scanText so the default
// path keeps its original loop and field scoring exactly.
func (s *tieredScan) scanTextAlias(rel string, t *findText, ok bool) {
	if !ok || !s.alias.hasAll(t.lower) {
		return
	}
	if strings.HasPrefix(rel, KindDoc+"/") && isUntitledDocStubContent(rel, t.raw) {
		return
	}
	kind, entity := searchEntity(rel)
	at := s.hitRecency(rel, t.stat, t.raw)
	h := tieredHit{Hit: Hit{Path: rel}, kind: kind, entity: entity, Layer: searchLayerOf(rel), Recency: at}
	key := bucketKey{kind, h.Layer}
	b := s.buckets[key]
	if b == nil {
		b = &searchBucket{counts: make(map[string]int)}
		s.buckets[key] = b
	}
	decay := searchDecay(s.now, at)
	uniform := !strings.HasSuffix(rel, ".json")
	matched := 0
	for l := range strings.SplitSeq(t.raw, "\n") {
		fl := l
		if !t.same {
			fl = fold(l)
		}
		if !s.alias.hasAll(fl) || lineSkipped(l, s.skips) {
			continue
		}
		s.coverage.match(rel, t.raw)
		if !uniform || matched < s.entityCap {
			h.Line = strings.TrimSpace(l)
			h.Score = fieldWeightAlias(rel, h.Line, s.alias.groups) * decay
			b.offer(h, s.limit, s.entityCap)
		}
		matched++
		if uniform && matched >= s.entityCap && (s.coverage == nil || s.coverage.full()) {
			break
		}
	}
}

// A day has a single score known before reading it. Once counting
// saturates, only days that can improve the chat bucket need opening.
func (s *tieredScan) dayCanRank(d *dirEnt) bool {
	if s.mode != fallbackNone || s.coverage != nil && !s.coverage.full() {
		return true
	}
	b := s.buckets[bucketKey{KindChat, layerOriginal}]
	if b == nil {
		return true
	}
	at := s.dayRanks[d.name]
	if at.IsZero() {
		return true
	}
	if len(b.hits) == s.limit && at.Before(b.hits[s.limit-1].Recency) {
		return false
	}
	_, entity := searchEntity(d.rel)
	if len(b.hits) < s.limit && b.counts[entity] < s.entityCap {
		return true
	}
	best := tieredHit{Hit: Hit{Path: d.rel}, entity: entity, Recency: at, Score: searchDecay(s.now, at)}
	return b.replacement(best, s.limit, s.entityCap) >= 0
}

func (s *tieredScan) scanEnts(l []*dirEnt, days bool, capacity int) {
	workers := min(8, runtime.GOMAXPROCS(0))
	strict := s.mode == fallbackNone
	type candidate struct {
		d     *dirEnt
		path  string
		st    fileTime
		score float64
	}
	if days && s.filter == nil {
		for _, d := range l {
			if d.kind() == KindChat && s.dayCanRank(d) && (s.skipPath == nil || !s.skipPath(d.rel)) {
				s.scanFile(d.fullPath(s.engine.Store.Dir), d.rel)
			}
		}
		return
	}
	for len(l) > 0 {
		part := l[:min(1024, len(l))]
		l = l[len(part):]
		candidates := make([]candidate, len(part))
		each(len(part), workers, func(i int) {
			d := part[i]
			if days && !s.dayCanRank(d) {
				return
			}
			if !s.eligible(d.rel) {
				return
			}
			path := d.fullPath(s.engine.Store.Dir)
			var st fileTime
			uniform := strict && !days && d.kind() != KindRecording && strings.HasSuffix(d.name, ".md")
			if (s.filter != nil || uniform) && !recordingViewFile(d.rel) {
				st = statFile(path)
				if s.filter != nil && st.ok && s.filter.skip(d.rel, st) {
					return
				}
			}
			c := candidate{d: d, path: path, st: st}
			if uniform && st.ok {
				c.score = fieldWeight(d.rel, "", s.ws) * searchDecay(s.now, time.Unix(0, st.mod))
			}
			candidates[i] = c
		})
		candidates = slices.DeleteFunc(candidates, func(c candidate) bool { return c.d == nil })
		if strict && !days {
			slices.SortFunc(candidates, func(a, b candidate) int {
				if a.score != b.score {
					return cmp.Compare(b.score, a.score)
				}
				if a.st.mod != b.st.mod {
					return cmp.Compare(b.st.mod, a.st.mod)
				}
				return cmp.Compare(a.d.rel, b.d.rel)
			})
		}
		for _, c := range candidates {
			d := c.d
			if days && !s.dayCanRank(d) {
				continue
			}
			if c.score > 0 && (s.coverage == nil || s.coverage.full()) {
				kind, _ := searchEntity(d.rel)
				layer := searchLayerOf(d.rel)
				if b := s.buckets[bucketKey{kind, layer}]; b != nil && len(b.hits) >= capacity {
					best := tieredHit{Hit: Hit{Path: d.rel}, Score: c.score, Layer: layer, Recency: time.Unix(0, c.st.mod)}
					if compareHits(best, b.hits[capacity-1]) >= 0 {
						continue
					}
				}
			}
			if c.st.ok {
				t, ok := s.engine.find.textAt(c.path, s.gen, fileStat{path: c.path, mod: c.st.mod, size: c.st.size})
				s.scanText(d.rel, t, ok)
			} else {
				s.scanFile(c.path, d.rel)
			}
		}
	}
}

// derivedQuota sets the mixed page's target share of curated results.
// Kind reservations take priority. Unused slots backfill across layers.
func derivedQuota(limit, derivedAvailable int) int {
	if limit <= 0 || derivedAvailable <= 0 {
		return 0
	}
	return min(max(limit/4, 2), limit/2)
}

// aliasQueryFor adds at most three alternatives across the whole query. It returns nil unless expansion is enabled
// and at least one normalized query word belongs to a configured equivalence class.
func (e *Engine) aliasQueryFor(ws []string) *aliasQuery {
	if e == nil || !e.AliasExpand {
		return nil
	}
	lex := e.lexicon()
	groups := make([][]string, len(ws))
	flat := make([]string, 0, len(ws)+3)
	added := 0
	for i, word := range ws {
		group := []string{word}
		flat = append(flat, word)
		for _, alternative := range lex.Equivalents(word, 3) {
			if added == 3 {
				break
			}
			term := fold(alternative)
			if term == "" || slices.Contains(group, term) {
				continue
			}
			group = append(group, term)
			flat = append(flat, term)
			added++
		}
		groups[i] = group
	}
	if added == 0 {
		return nil
	}
	return &aliasQuery{groups: groups, terms: flat}
}

// searchTiered is the all-kinds query entry: tier-quota interleaving with layer labels, .search/ index pruning,
// and zero-hit fallback (script-split AND -> paragraph/nearby-line proximity AND -> CJK bigram / multi-term OR).
func (e *Engine) searchTiered(query string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) searchReport {
	return e.searchTieredScoped(query, "", messages, limit, skipPath, skip...)
}

func (e *Engine) searchTieredScoped(query, kindFilter string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) searchReport {
	return e.searchTieredCovered(nil, query, kindFilter, messages, limit, skipPath, skip...)
}

func (e *Engine) searchTieredCovered(coverage *searchCoverage, query, kindFilter string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) searchReport {
	ws := words(query)
	report := searchReport{Query: query, Words: ws}
	if len(ws) == 0 || limit <= 0 {
		return report
	}

	// Both match modes use the same directory probes for this search.
	var extraDirs []string
	if kindFilter == "" {
		for _, dir := range e.ExtraDirs {
			readable, unanswered := e.extraDirAnswers(dir)
			if readable {
				extraDirs = append(extraDirs, dir)
			}
			if unanswered {
				report.SkippedExtraDirs++
			}
		}
	}

	// Stage 1: strict same-line AND on whitespace-split words (pruned by .search/ index when available). Alias
	// expansion broadens each word into an OR group inside this same scan; the index filter is an Any union because
	// requiring every alternative would reject valid synonym-only matches.
	aliases := e.aliasQueryFor(ws)
	andFilter := e.searchFilter(ws)
	if aliases != nil {
		andFilter = e.searchFilterAny(aliases.terms)
	}
	andHits := e.collectTieredWithAlias(ws, andFilter, extraDirs, messages, limit, fallbackNone, kindFilter, skipPath, skip, coverage, aliases)
	if len(andHits) > 0 {
		report.AliasExpanded = aliases != nil
		report.Hits = andHits
		return report
	}

	// Stage 1b: if CJK/script or punctuation splitting yields multiple sub-tokens (e.g. "iOS卡顿" -> ["ios", "卡顿"]),
	// try same-line AND on those sub-tokens before relaxing across lines.
	sTokens := scriptTokens(query)
	var sFilter *searchFilter
	if len(sTokens) >= 2 && !slices.Equal(sTokens, ws) {
		sFilter = e.searchFilter(sTokens)
		segHits := e.collectTiered(sTokens, sFilter, extraDirs, messages, limit, fallbackNone, kindFilter, skipPath, skip, coverage)
		if len(segHits) > 0 {
			report.Words = sTokens
			report.Hits = segHits
			return report
		}
	}

	// Stage 2: paragraph / nearby-line proximity AND when 2+ tokens exist (heading + bullets, adjacent lines),
	// or when an unspaced CJK compound of 4+ runes splits into boundary anchors (e.g. "知识库检索" -> "知识"+"检索").
	proxTerms := sTokens
	if len(proxTerms) < 2 {
		proxTerms = cjkAnchorTerms(sTokens)
	}
	if len(proxTerms) >= 2 {
		proxFilter := sFilter
		if proxFilter == nil || !slices.Equal(proxTerms, sTokens) {
			if slices.Equal(proxTerms, ws) {
				proxFilter = andFilter
			} else {
				proxFilter = e.searchFilter(proxTerms)
			}
		}
		// If CJK anchors differ from ws, first try same-line AND on the anchors (e.g. "知识库的检索优化").
		if !slices.Equal(proxTerms, sTokens) {
			anchorHits := e.collectTiered(proxTerms, proxFilter, extraDirs, messages, limit, fallbackNone, kindFilter, skipPath, skip, coverage)
			if len(anchorHits) > 0 {
				report.Words = proxTerms
				report.Fallback = true
				report.FallbackMode = fallbackProximity
				report.Hits = anchorHits
				return report
			}
		}
		proxHits := e.collectTiered(proxTerms, proxFilter, extraDirs, messages, limit, fallbackProximity, kindFilter, skipPath, skip, coverage)
		if len(proxHits) > 0 {
			report.Words = proxTerms
			report.Fallback = true
			report.FallbackMode = fallbackProximity
			report.Hits = proxHits
			return report
		}
	}

	// Stage 3: relaxed ranked OR over CJK-bigram-expanded terms (for multi-word queries or CJK compounds >= 3 chars).
	relaxedTerms := expandCJKTerms(sTokens)
	if len(relaxedTerms) < 2 {
		return report
	}

	// The union filter keeps files that can match even a single term.
	orFilter := e.searchFilterAny(relaxedTerms)
	orHits := e.collectTiered(relaxedTerms, orFilter, extraDirs, messages, limit, fallbackRelaxedOR, kindFilter, skipPath, skip, coverage)
	if len(orHits) == 0 {
		return report
	}
	report.Words = relaxedTerms
	report.Fallback = true
	report.FallbackMode = fallbackRelaxedOR
	report.Hits = orHits
	return report
}

// SearchTieredText runs the tiered search and returns the rendered kb_search tool output. It is the root-package
// entry point: the report types stay inside kb. The caller supplies the localized empty-result message when
// there are neither hits nor notices.
func (e *Engine) SearchTieredText(query string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) string {
	return FormatSearchReport(e.searchTiered(query, messages, limit, skipPath, skip...))
}

// SearchTieredResults runs the same tiered search as SearchTieredText (CJK segmentation, paragraph proximity AND, and
// relaxed OR fallback) and groups the matching lines into ranked Result entries (existing exported Result type) for
// callers such as GET /api/v1/kb-search?results=1&tiered=1.
func (e *Engine) SearchTieredResults(query, kind string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) []Result {
	if limit <= 0 || strings.TrimSpace(query) == "" {
		return nil
	}
	hitLimit := max(limit*hitsPerResult, 24)
	rep := e.searchTieredScoped(query, kind, messages, hitLimit, skipPath, skip...)
	if len(rep.Hits) == 0 {
		return nil
	}
	known := map[string]Entry{}
	listKind := func(k string) {
		for _, en := range e.List(k, "") {
			known[k+"/"+en.ID] = en
		}
	}
	if kind != "" {
		listKind(kind)
	} else {
		for _, k := range []string{KindProject, KindChat, KindPerson, KindDoc, KindMeeting, KindEvent, KindRecording, KindTopic} {
			listKind(k)
		}
	}
	byKey := map[string]*Result{}
	var order []*Result
	for _, h := range rep.Hits {
		ek, eid, ok := entryOf(h.Path)
		if !ok {
			parts := strings.Split(filepath.ToSlash(h.Path), "/")
			if len(parts) == 2 && parts[0] == KindDoc {
				if id, trimmed := strings.CutSuffix(parts[1], ".md"); trimmed && id != "" {
					ek, eid, ok = KindDoc, id, true
				}
			}
		}
		key := h.Path
		if ok {
			key = ek + "/" + eid
		}
		r := byKey[key]
		if r == nil {
			if len(order) >= limit {
				continue
			}
			en, found := known[key]
			if !found && ok {
				en = Entry{Kind: ek, ID: eid, Name: eid}
			}
			r = &Result{Entry: en}
			byKey[key] = r
			order = append(order, r)
		}
		r.Count = min(foundCap, r.Count+1)
		if len(r.Hits) < hitsPerResult {
			r.Hits = append(r.Hits, Found{Path: h.Path, Line: h.Line})
		}
	}
	out := make([]Result, 0, len(order))
	for _, r := range order {
		out = append(out, *r)
	}
	return out
}

// SearchKindText preserves the plain path and line format for strict hits.
func (e *Engine) SearchKindText(query, kind string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) string {
	return formatScopedSearch(e.searchTieredScoped(query, kind, messages, limit, skipPath, skip...), kind)
}

func formatScopedSearch(rep searchReport, kind string) string {
	if kind != "" && !rep.Fallback {
		hits := make([]Hit, len(rep.Hits))
		for i, h := range rep.Hits {
			hits[i] = h.Hit
		}
		return FormatSearchHits(hits)
	}
	return FormatSearchReport(rep)
}

// FormatSearchReport renders a tiered report in the kb_search tool's existing "path: line" style, with a stable
// source-layer tag on every hit and notices for unanswered extra directories and relaxed matching.
func FormatSearchReport(report searchReport) string {
	var b strings.Builder
	switch report.SkippedExtraDirs {
	case 0:
	case 1:
		fmt.Fprintf(&b, "[skipped] 1 extra notes folder did not answer within %s; its notes were not searched.\n", extraDirProbeBudget)
	default:
		fmt.Fprintf(&b, "[skipped] %d extra notes folders did not answer within %s; their notes were not searched.\n",
			report.SkippedExtraDirs, extraDirProbeBudget)
	}
	if report.Fallback {
		if report.FallbackMode == fallbackProximity {
			fmt.Fprintf(&b, "[fallback] no single line matched all %d query term(s) (%s); matched across nearby lines in the same entry/paragraph, ordered by recency.\n",
				len(report.Words), strings.Join(report.Words, " "))
		} else {
			fmt.Fprintf(&b, "[fallback] no line matched all %d query word(s) (%s); relaxed to any-word match, ordered by matched-word count then recency.\n",
				len(report.Words), strings.Join(report.Words, " "))
		}
	}
	for _, h := range report.Hits {
		fmt.Fprintf(&b, "%s %s: %s\n", searchLayerTag(h.Layer), h.Path, h.Line)
	}
	return b.String()
}

// FormatSearchHits renders plain line hits (the kind-filtered kb_search path) in the historical "path: line"
// format, keeping that output unchanged.
func FormatSearchHits(hits []Hit) string {
	var b strings.Builder
	for _, hit := range hits {
		fmt.Fprintf(&b, "%s: %s\n", hit.Path, hit.Line)
	}
	return b.String()
}
