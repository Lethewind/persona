package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/kb/kblexicon"
	"github.com/nwverse/persona/server/internal/kbwire"
	"golang.org/x/text/unicode/norm"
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
	Layer              int
	WordHits           int
	WindowHits         int
	Recency            time.Time
	Score              float64
	kind, entity       string
	startLine, endLine int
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
	Hybrid           bool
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
	kind, rest, _ := strings.Cut(filepath.ToSlash(rel), "/")
	if kind != KindProject && kind != KindTopic {
		return layerOriginal
	}
	_, page, _ := strings.Cut(rest, "/")
	if page == "summary.md" || page == "log.md" || strings.HasPrefix(page, projectLogArchiveDir+"/") && isProjectLogShardRel(rel) {
		return layerDerived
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
func (s *tieredScan) hitRecency(rel string, st fileStat, raw string, decoded *hitJSON) time.Time {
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
		var data []byte
		if s.recording != nil {
			data = s.recording.get(id)["meta.json"]
		}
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
		if it, ok := decoded.decode(raw); ok {
			if !it.ModifiedAt.IsZero() {
				return it.ModifiedAt
			}
			if !it.At.IsZero() {
				return it.At
			}
		} else {
			// Preserve the narrow metadata parse for JSON whose unrelated fields cannot decode into a full Item.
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
	ctx              context.Context
	stats            *searchRunStats
	req              *searchRequest
	ws               []string
	filter           *searchFilter
	kindFilter       string
	skipPath         func(string) bool
	scrubText        func(rel, raw string) string
	skips            []func(string) bool
	folded           func(string) bool
	recording        *recordingSearchCache
	coverage         *searchCoverage
	alias            *aliasQuery
	now              time.Time
	zone             *time.Location
	dayRanks         map[string]time.Time
	gen              uint64
	limit, entityCap int
	mode, reportMode int
	minRelaxedHits   int
	matched          int
	spill            map[string]*findText
	buckets          map[bucketKey]*searchBucket
}

// calendarRank orders date-only sources by archive day, never by the UTC
// placeholder on an import. The boundary is a sort key, not a meeting time.
func (s *tieredScan) calendarRank(date string) time.Time {
	at, _ := time.ParseInLocation(time.DateOnly, date, s.zone)
	return at
}

func (s *tieredScan) stopped() bool {
	if s.ctx != nil && s.ctx.Err() != nil {
		s.stats.noteInterrupted()
		return true
	}
	return s.stats != nil && s.stats.interrupted.Load()
}

// Each stage owns its ranking and coverage. A match retires weaker
// stages, but a stronger match in the last file can still win.
type searchPlan struct {
	stages  []*tieredScan
	terms   []string
	relaxed []string
}

func decomposedCodeMinHits(query string, codeTokens []string) int {
	if strings.Contains(norm.NFKC.String(query), "/") {
		return max(2, len(codeTokens)-1)
	}
	return len(codeTokens)
}

func (s *tieredScan) plan(report searchReport, alias *aliasQuery) *searchPlan {
	p := &searchPlan{stages: make([]*tieredScan, 0, 5)}
	add := func(ws []string, mode, reported int, aliases *aliasQuery) {
		stage := *s
		stage.ws, stage.mode, stage.reportMode, stage.alias = ws, mode, reported, aliases
		stage.buckets = nil
		if c := s.coverage; c != nil {
			stage.coverage = &searchCoverage{maxCount: c.maxCount, ids: []string{}, outward: c.outward}
		}
		p.stages = append(p.stages, &stage)
		if aliases != nil {
			ws = aliases.terms
		}
		for _, term := range ws {
			if !slices.Contains(p.terms, term) {
				p.terms = append(p.terms, term)
			}
		}
	}
	add(report.Words, fallbackNone, fallbackNone, alias)
	tokens := scriptTokens(report.Query)
	prox := tokens
	if len(tokens) >= 2 && !slices.Equal(tokens, report.Words) {
		add(tokens, fallbackNone, fallbackNone, nil)
	}
	if anchors := cjkAnchorTerms(tokens); len(anchors) > 1 {
		prox = anchors
		add(anchors, fallbackNone, fallbackProximity, nil)
	}
	codeTokens := codeIdentifierTokens(report.Query)
	hasCodeTokens := len(codeTokens) > 1 && !slices.Equal(codeTokens, report.Words) && !slices.Equal(codeTokens, tokens)
	if hasCodeTokens {
		add(codeTokens, fallbackNone, fallbackProximity, nil)
	}
	if len(prox) > 1 {
		add(prox, fallbackProximity, fallbackProximity, nil)
	}
	if hasCodeTokens {
		add(codeTokens, fallbackProximity, fallbackProximity, nil)
	}
	p.relaxed = expandCJKTerms(tokens)
	if hasCodeTokens {
		for _, tok := range codeTokens {
			if !slices.Contains(p.relaxed, tok) {
				p.relaxed = append(p.relaxed, tok)
			}
		}
	}
	if len(p.relaxed) > 1 {
		add(p.relaxed, fallbackRelaxedOR, fallbackRelaxedOR, nil)
		if len(report.Words) == 1 && hasCodeTokens {
			p.stages[len(p.stages)-1].minRelaxedHits = decomposedCodeMinHits(report.Query, codeTokens)
		}
	}
	return p
}

func (p *searchPlan) consume(rel string, t *findText, rank bool) {
	if t == nil {
		return
	}
	if scrub := p.stages[0].scrubText; scrub != nil {
		if raw := scrub(rel, t.raw); raw != t.raw {
			t = newFindText(t.stat, raw)
		}
	}
	doc := scanDocument{rel: rel, text: t}
	for i, stage := range p.stages {
		stage.evaluate(&doc, rank)
		if stage.matched > 0 {
			p.stages = p.stages[:i+1]
			break
		}
	}
}

func (s *tieredScan) hits(report *searchReport, coverage *searchCoverage) []tieredHit {
	n := 0
	for _, b := range s.buckets {
		n += len(b.hits)
	}
	hits := slices.Grow([]tieredHit(nil), n)
	for _, b := range s.buckets {
		hits = append(hits, b.hits...)
	}
	if s.stats != nil {
		s.stats.matched.Store(int64(s.matched))
	}
	if coverage != nil {
		*coverage = *s.coverage
	}
	report.Words, report.AliasExpanded = s.ws, s.alias != nil
	report.FallbackMode, report.Fallback = s.reportMode, s.reportMode != fallbackNone
	return hits
}

func (p *searchPlan) finish(report searchReport, coverage *searchCoverage) searchReport {
	for _, stage := range p.stages {
		if stage.matched > 0 {
			report.Hits = selectTiered(stage.hits(&report, coverage), stage.limit, stage.kindFilter == "")
			break
		}
	}
	return report
}

// rankDays ranks each distinct date once. Pruning and scoring must agree even
// across a zone change, and index workers only read this table.
func (s *tieredScan) rankDays(days []*dirEnt) {
	s.dayRanks = make(map[string]time.Time)
	last := ""
	for _, d := range days {
		if d.name == last { // the days come sorted by date, one run of files for each
			continue
		}
		last = d.name
		if _, seen := s.dayRanks[d.name]; !seen {
			s.dayRanks[d.name] = s.calendarRank(strings.TrimSuffix(d.name, ".md"))
		}
	}
}

func (s *tieredScan) eligible(rel string) bool {
	return (s.kindFilter == "" || strings.HasPrefix(rel, s.kindFilter+"/")) &&
		kbSearchAllowed(rel) && (s.skipPath == nil || !s.skipPath(rel)) && !s.folded(rel)
}

// One request-local projection per candidate. Defer metadata, JSON
// decoding and line folding until a predicate actually needs them.
type scanDocument struct {
	rel              string
	text             *findText
	checked, visible bool
	metadata         string
	decoded          *hitJSON
	hit              tieredHit
	lines            []scannedLine
}

func (d *scanDocument) prepare(s *tieredScan) bool {
	if d.checked {
		return d.visible
	}
	d.checked = true
	rel, t := d.rel, d.text
	// Stub checks, source dates and bodyless IDs only decode item records.
	if sourceItem(rel) {
		d.decoded = &hitJSON{}
	}
	if !s.linkedTextVisible(rel, t.raw) || strings.HasPrefix(rel, KindDoc+"/") && isUntitledDocStubContentDecoded(rel, t.raw, d.decoded) {
		return false
	}
	d.metadata = visibleSearchMetadata(rel, t.raw, s.skips)
	if d.metadata == "" && d.decoded != nil {
		*d.decoded = hitJSON{done: true}
	}
	kind, entity := searchEntity(rel)
	at := s.visibleRecency(rel, t.stat, d.metadata, d.decoded)
	d.hit = tieredHit{Hit: Hit{Path: rel}, kind: kind, entity: entity, Layer: searchLayerOf(rel), Recency: at}
	d.visible = true
	return true
}

func (s *tieredScan) matches(t *findText, raw string) bool {
	if s.alias == nil {
		return t.matchesWords(raw, s.ws, s.mode == fallbackRelaxedOR)
	}
	if !t.same {
		raw = fold(raw)
	}
	return s.alias.hasAll(raw)
}

func (s *tieredScan) scanText(rel string, t *findText, rank bool) {
	s.evaluate(&scanDocument{rel: rel, text: t}, rank)
}

// Pruned files can still contribute visible lines and bodyless IDs.
func (s *tieredScan) evaluate(d *scanDocument, rank bool) {
	rel, t := d.rel, d.text
	if !s.matches(t, t.raw) || !d.prepare(s) {
		return
	}
	if s.mode != fallbackNone && d.lines == nil {
		d.lines = nonEmptyLines(t, s.skips)
	}
	h, metadata, metaDecoded := d.hit, d.metadata, d.decoded
	key := bucketKey{h.kind, h.Layer}
	b := s.buckets[key]
	if b == nil {
		if s.buckets == nil {
			s.buckets = make(map[bucketKey]*searchBucket)
		}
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
		for _, snippet := range proximitySnippets(d.lines, s.ws, n) {
			s.coverage.matchDecoded(rel, metadata, metaDecoded)
			s.matched++
			h.Line, h.startLine, h.endLine = snippet.text, snippet.start, snippet.end
			b.offer(h, s.limit, s.entityCap)
		}
		return
	}
	if s.mode == fallbackRelaxedOR {
		lines := d.lines
		for i, ln := range lines {
			if !hasAny(ln.folded, s.ws) {
				continue
			}
			wordHits := countWordHits(ln.folded, s.ws)
			winHits := windowWordHits(lines, i, s.ws)
			if s.minRelaxedHits > 1 && wordHits < s.minRelaxedHits && winHits < s.minRelaxedHits {
				continue
			}
			s.coverage.matchDecoded(rel, metadata, metaDecoded)
			s.matched++
			h.Line, h.startLine, h.endLine = ln.trimmed, ln.number, ln.number
			h.WordHits = wordHits
			h.WindowHits = winHits
			b.offer(h, s.limit, s.entityCap)
		}
		return
	}

	decay := searchDecay(s.now, h.Recency)
	uniform := !strings.HasSuffix(rel, ".json")
	matched, line := 0, 0
	for l := range strings.SplitSeq(t.raw, "\n") {
		line++
		if !s.matches(t, l) || lineSkipped(l, s.skips) {
			continue
		}
		s.coverage.matchDecoded(rel, metadata, metaDecoded)
		s.matched++
		if !rank {
			if s.coverage.full() {
				return
			}
			continue
		}
		if !uniform || matched < s.entityCap {
			h.Line, h.startLine, h.endLine = strings.TrimSpace(l), line, line
			if s.alias == nil {
				h.Score = fieldWeight(rel, h.Line, s.ws) * decay
			} else {
				h.Score = fieldWeightAlias(rel, h.Line, s.alias.groups) * decay
			}
			b.offer(h, s.limit, s.entityCap)
		}
		matched++
		if uniform && matched >= s.entityCap && (s.coverage == nil || s.coverage.full()) {
			break // later lines of this file cannot improve the rank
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

// kindAllowed is the cheap path/type boundary. It deliberately does not include skipPath or meeting folding: those
// may read full entity metadata and run only after the index has failed to exclude the file.
func (s *tieredScan) kindAllowed(rel string) bool {
	return (s.kindFilter == "" || strings.HasPrefix(rel, s.kindFilter+"/")) && kbSearchAllowed(rel)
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
	return e.searchTieredCovered(context.Background(), nil, query, kindFilter, messages, limit, skipPath, skip...)
}

func (e *Engine) searchTieredCovered(ctx context.Context, coverage *searchCoverage, query, kindFilter string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) searchReport {
	return e.searchTieredCoveredWithScrub(ctx, coverage, query, kindFilter, messages, limit, skipPath, nil, false, skip...)
}

func (e *Engine) searchTieredCoveredWithScrub(ctx context.Context, coverage *searchCoverage, query, kindFilter string, messages bool, limit int, skipPath func(rel string) bool,
	scrubText func(rel, raw string) string, skipExtraDirs bool, skip ...func(line string) bool,
) searchReport {
	epoch := e.Store.search.purgeEpoch.Load()
	// A document body shares its JSON record's access decision, including
	// on the streaming and configured-lexicon paths.
	if skipPath != nil {
		deny := skipPath
		skipPath = func(rel string) bool {
			if deny(rel) {
				return true
			}
			id, md := strings.CutSuffix(rel, ".md")
			return md && strings.HasPrefix(id, KindDoc+"/") && deny(id+".json")
		}
	}
	stats := searchStatsFromContext(ctx)
	if stats == nil {
		stats = newSearchRunStats()
		ctx = contextWithSearchStats(ctx, stats)
	}
	var used directoryUse
	ctx = context.WithValue(ctx, directoryUseKey{}, &used)
	report := e.searchTieredOnce(ctx, epoch, coverage, query, kindFilter, messages, limit, skipPath, scrubText, skipExtraDirs, skip...)
	stale := used.stale(e.Store)
	if stale {
		searchStatsFromContext(ctx).noteInterrupted()
	}
	// Check the final page again if visibility could have changed during
	// incremental reconciliation. Never return a revoked row or its counts.
	revoked := (stale || used.refreshed) && skipPath != nil && slices.ContainsFunc(report.Hits, func(h tieredHit) bool { return skipPath(h.Path) })
	if revoked {
		searchStatsFromContext(ctx).noteInterrupted()
	}
	if stats.interrupted.Load() || revoked || stale || ctx.Err() != nil || epoch != e.Store.search.purgeEpoch.Load() {
		searchStatsFromContext(ctx).noteInterrupted()
		if coverage != nil {
			*coverage = searchCoverage{maxCount: coverage.maxCount, ids: []string{}, outward: coverage.outward}
		}
		return searchReport{Query: query, Words: words(query)}
	}
	return report
}

func (e *Engine) searchTieredOnce(ctx context.Context, epoch uint64, coverage *searchCoverage, query, kindFilter string, messages bool, limit int, skipPath func(rel string) bool,
	scrubText func(rel, raw string) string, skipExtraDirs bool, skip ...func(line string) bool,
) searchReport {
	ws := words(query)
	report := searchReport{Query: query, Words: ws}
	if len(ws) == 0 || limit <= 0 {
		return report
	}
	if ctx.Err() != nil {
		searchStatsFromContext(ctx).noteInterrupted()
		return report
	}

	skipPath = e.archiveSkip(skipPath)
	// Both match modes use the same directory probes for this search. Group scopes skip probing
	// extraDirs entirely so neither files nor timeout notices leak; meeting rooms keep main's behavior.
	var extraDirs []string
	if kindFilter == "" && !skipExtraDirs {
		for _, dir := range e.ExtraDirs {
			started := time.Now()
			readable, unanswered := e.extraDirAnswers(ctx, dir)
			searchStatsFromContext(ctx).walkDone(started, 0)
			if unanswered || !readable {
				searchStatsFromContext(ctx).noteInterrupted()
				return report
			}
			extraDirs = append(extraDirs, dir)
		}
	}

	// Stage 1: strict same-line AND on whitespace-split words (pruned by .search/ index when available). Alias
	// expansion broadens each word into an OR group inside this same scan; the index filter is an Any union because
	// requiring every alternative would reject valid synonym-only matches.
	aliases := e.aliasQueryFor(ws)
	// A single plain identifier often saturates an entire page. Preserve
	// the streaming search's early exit and avoid touching older chat days.
	plain := len(ws) == 1 && strings.IndexFunc(ws[0], isCJKRune) < 0
	// Scrubbed text belongs to one reader and must never enter the shared
	// view, so scoped readers keep the streaming path.
	hybrid := len(extraDirs) == 0 && aliases == nil && len(query) <= 1024 && scrubText == nil && !skipExtraDirs
	if hybrid && !plain {
		result, _ := e.searchHybrid(ctx, epoch, report, coverage, kindFilter, messages, limit, skipPath, skip)
		return result
	}
	stats := searchStatsFromContext(ctx)
	if skipPath != nil {
		stats.redactForVisibility()
	}
	req := newSearchRequest(ctx, e, kindFilter, messages, skipPath)
	base := tieredScan{engine: e, ctx: ctx, stats: stats, req: req, kindFilter: kindFilter, skipPath: skipPath, scrubText: scrubText, skips: skip, coverage: coverage, limit: limit, entityCap: max(3, limit/8), now: e.now(), zone: e.Store.Zone()}
	plan := base.plan(report, aliases)
	filter := e.searchFilterAnyContext(ctx, plan.terms)
	req.prepare(filter)
	for _, s := range plan.stages {
		s.filter, s.folded, s.gen, s.recording, s.dayRanks = filter, req.folded, req.gen, req.recording, req.dayRanks
	}
	if req.recDuration > 0 {
		e.logSearchPhase("recording snapshot", req.recDuration)
	}
	if req.didWalk {
		e.logSearchPhase("directory walk", req.walkDuration)
	}
	nfkcQuery := norm.NFKC.String(query)
	camel := hasCamelCase(nfkcQuery)
	hasCodeSep := strings.ContainsAny(fold(nfkcQuery), "_/@:-")
	codeTokens := codeIdentifierTokens(nfkcQuery)
	decomposedID := len(codeTokens) >= 2 && !slices.Equal(codeTokens, ws)
	promote := hybrid && plain && (!hasCodeSep || camel)
	if promote {
		req.handoff = newSearchHandoff(req.recording)
	}
	plan.scan(req.order, extraDirs)
	plan.refresh(req.order)
	result := plan.finish(report, coverage)
	// The handoff scores overflow only for stage zero. Reusing it would
	// skip those files when reconstructing a successful fallback.
	if result.Fallback && req.handoff != nil && req.handoff.disk != nil {
		return result
	}
	andHits := result.Hits
	stage0Missed := plan.stages[0].matched == 0
	canPromoteMissing := stage0Missed && (filter == nil || everydayTerms[ws[0]] != "" || !v2IsPureASCIIAlnum(ws[0]) || camel)
	canPromoteAlias := req.handoff != nil && !result.Fallback && len(andHits) > 0 && len(andHits) < limit && slices.ContainsFunc(andHits, func(h tieredHit) bool {
		return strings.Contains(h.Path, "/meta.json") && strings.HasPrefix(h.Path, KindProject+"/") || strings.ContainsAny(h.Line, "(（=") || strings.Contains(fold(h.Line), "aka ") || strings.Contains(h.Line, "别名")
	})
	allowMissingSep := hybrid && plain && hasCodeSep && decomposedID && stage0Missed
	if ctx.Err() == nil && ((req.handoff != nil && (canPromoteMissing || canPromoteAlias)) || allowMissingSep) {
		if req.handoff != nil {
			ctx = context.WithValue(ctx, searchHandoffKey{}, req.handoff)
		}
		hybridCov := coverage
		if stage0Missed && decomposedID && coverage != nil {
			hybridCov = &searchCoverage{maxCount: coverage.maxCount, ids: []string{}, outward: coverage.outward}
		}
		if expanded, ok := e.searchHybrid(ctx, epoch, report, hybridCov, kindFilter, messages, limit, skipPath, skip); ok {
			if stage0Missed && decomposedID && expanded.Fallback && expanded.FallbackMode == fallbackRelaxedOR {
				minHits := decomposedCodeMinHits(query, codeTokens)
				kept := expanded.Hits[:0]
				for _, h := range expanded.Hits {
					if max(h.WordHits, h.WindowHits) >= minHits {
						kept = append(kept, h)
					}
				}
				// Ranked resident rows lack window counts. Keep the original
				// page and its coverage if filtering would lose matches.
				if len(kept) == 0 || len(kept) < len(result.Hits) {
					return result
				}
				expanded.Hits = kept
			}
			if hybridCov != coverage && coverage != nil {
				*coverage = *hybridCov
			}
			return expanded
		}
	}
	return result
}

// SearchTieredText runs the tiered search and returns the rendered kb_search tool output. It is the root-package
// entry point: the report types stay inside kb. The caller supplies the localized empty-result message when
// there are neither hits nor notices.
func (e *Engine) SearchTieredText(query string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) (text string) {
	revision := memorypurge.Revision()
	defer func() {
		if revision != memorypurge.Revision() {
			text = ""
		}
	}()
	ctx, release, err := e.beginSearchContext(context.Background())
	if err != nil {
		return ""
	}
	defer release()
	return FormatSearchReport(e.searchTieredCovered(ctx, nil, query, "", messages, limit, skipPath, skip...))
}

// SearchTieredResults runs the same tiered search as SearchTieredText (CJK segmentation, paragraph proximity AND, and
// relaxed OR fallback) and groups the matching lines into ranked Result entries (existing exported Result type) for
// callers such as GET /api/v1/kb-search?results=1&tiered=1.
func (e *Engine) SearchTieredResults(query, kind string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) []Result {
	return e.SearchTieredResultsContext(context.Background(), query, kind, messages, limit, skipPath, skip...)
}

// SearchTieredResultsContext is SearchTieredResults with foreground admission and cancellation. It returns the
// results gathered before the context ends.
func (e *Engine) SearchTieredResultsContext(ctx context.Context, query, kind string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) []Result {
	out, _, _, _ := e.SearchTieredResultsContextOutcome(ctx, query, kind, messages, limit, skipPath, skip...)
	return out
}

// SearchTieredResultsContextOutcome is SearchTieredResultsContext with the observed stop outcome, cause and admission
// error. The route uses it so an interrupted zero-hit search cannot become a successful empty array.
func (e *Engine) SearchTieredResultsContextOutcome(ctx context.Context, query, kind string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) (out []Result, reason, cause string, err error) {
	revision := memorypurge.Revision()
	defer func() {
		if revision != memorypurge.Revision() {
			out, reason, cause = nil, kbwire.SearchStopIncomplete, kbwire.SearchCauseUnknown
			err = memorypurge.ErrRevoked
		}
	}()
	stats := newSearchRunStats()
	ctx = contextWithSearchStats(ctx, stats)
	ctx, release, err := e.beginSearchContext(ctx)
	if err != nil {
		reason, cause = classifySearchAdmission(ctx, err)
		e.logSlowSearch(stats, 0, 0, reason, cause)
		return nil, reason, cause, err
	}
	defer release()
	if limit <= 0 || strings.TrimSpace(query) == "" {
		reason, cause = kbwire.SearchStopComplete, kbwire.SearchCauseNone
		e.logSlowSearch(stats, 0, 0, reason, cause)
		return nil, reason, cause, nil
	}
	epoch := e.Store.search.purgeEpoch.Load()
	hitLimit := max(limit*hitsPerResult, 24)
	rep := e.searchTieredCovered(ctx, nil, query, kind, messages, hitLimit, skipPath, skip...)
	reason, cause = classifySearchStop(ctx.Err(), stats.interrupted.Load(), len(rep.Hits), false)
	e.logSlowSearch(stats, len(rep.Hits), int(stats.matched.Load()), reason, cause)
	if kbwire.SearchStopIsIncomplete(reason) {
		return nil, reason, cause, searchFailure(ctx)
	}
	if len(rep.Hits) == 0 {
		return nil, reason, cause, nil
	}
	known := map[string]Entry{}
	scope := searchEvidence{e: e, ctx: ctx, deny: skipPath, skips: skip}
	scope.catalog = sync.OnceValue(scope.visibleCatalog)
	listKind := func(k string) {
		// Resolve scoped joins only for selected entries. List uses all sources.
		if scope.scopedJoin(k) {
			return
		}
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
		ek, eid, ok := searchEntryOf(h.Path)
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
			// A hit in one file does not grant access to its entry metadata.
			if ok && scope.scopedJoin(ek) {
				en, found = scope.entry(ek, eid)
			} else if ok && found && !e.searchEntryVisible(ek, eid, skipPath, skip) {
				found = false
			}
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
	out = make([]Result, 0, len(order))
	for _, r := range order {
		out = append(out, *r)
	}
	if ctx.Err() != nil && reason == kbwire.SearchStopComplete {
		reason, cause = classifySearchStop(ctx.Err(), true, len(out), false)
		return nil, reason, cause, searchFailure(ctx)
	}
	// A purge may also land during metadata lookup or grouping.
	if epoch != e.Store.search.purgeEpoch.Load() {
		return nil, kbwire.SearchStopIncomplete, kbwire.SearchCauseUnknown, memorypurge.ErrRevoked
	}
	return out, reason, cause, nil
}

// SearchKindText preserves the plain path and line format for strict hits.
func (e *Engine) SearchKindText(query, kind string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) (text string) {
	revision := memorypurge.Revision()
	defer func() {
		if revision != memorypurge.Revision() {
			text = ""
		}
	}()
	ctx, release, err := e.beginSearchContext(context.Background())
	if err != nil {
		return ""
	}
	defer release()
	return formatScopedSearch(e.searchTieredCovered(ctx, nil, query, kind, messages, limit, skipPath, skip...), kind)
}

// Search also indexes Markdown bodies alongside document metadata.
func searchEntryOf(rel string) (string, string, bool) {
	if stem, ok := strings.CutSuffix(filepath.ToSlash(rel), ".md"); ok && strings.HasPrefix(stem, KindDoc+"/") {
		return entryOf(stem + ".json")
	}
	return entryOf(rel)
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
// source-layer tag on every hit and a notice for relaxed matching.
func FormatSearchReport(report searchReport) string {
	var b strings.Builder
	if report.Hybrid {
		fmt.Fprintln(&b, "[fallback] related results ranked using local terms, aliases and subwords.")
	} else if report.Fallback {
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

// Only a complete JSON snapshot can supply coverage IDs and source dates.
// The original stub exclusion still applies before this projection.
func visibleSearchMetadata(rel, raw string, skips []func(string) bool) string {
	if len(skips) > 0 && strings.HasSuffix(rel, ".json") {
		for line := range strings.SplitSeq(raw, "\n") {
			if lineSkipped(line, skips) {
				return ""
			}
		}
	}
	return raw
}

// Recording dates come from a separate committed snapshot, even for text hits.
func (s *tieredScan) visibleRecency(rel string, st fileStat, metadata string, decoded *hitJSON) time.Time {
	if strings.HasPrefix(rel, KindRecording+"/") && s.recording != nil && (s.skipPath != nil || len(s.skips) != 0) {
		_, id, _ := entryOf(rel)
		meta := KindRecording + "/" + id + "/meta.json"
		if (s.skipPath != nil && s.skipPath(meta)) || visibleSearchMetadata(meta, string(s.recording.get(id)["meta.json"]), s.skips) == "" {
			restricted := *s
			restricted.recording = nil
			return restricted.hitRecency(rel, st, metadata, decoded)
		}
	}
	return s.hitRecency(rel, st, metadata, decoded)
}

func (e *Engine) searchEntryVisible(kind, id string, skipPath func(string) bool, skips []func(string) bool) bool {
	if skipPath == nil && len(skips) == 0 {
		return true
	}
	p := e.Store.entityPath(kind, id)
	rel, err := filepath.Rel(e.Store.Dir, p)
	if err != nil || (skipPath != nil && skipPath(filepath.ToSlash(rel))) {
		return false
	}
	if len(skips) == 0 {
		return true
	}
	var raw []byte
	if kind == KindRecording {
		raw, err = e.Store.recordingRead(id, "meta.json")
		if err != nil {
			return false
		}
	} else {
		var ok bool
		raw, ok, err = readRegularFileStrict(p)
		if !ok || err != nil {
			return false
		}
	}
	return visibleSearchMetadata(rel, string(searchableReplayText(p, raw)), skips) != ""
}

// SearchTieredHits returns complete line evidence without joining entity
// catalogs. The caller must authorize each hit before using its text.
func (e *Engine) SearchTieredHits(ctx context.Context, query string, limit int, skipPath func(string) bool) []Hit {
	if limit <= 0 || strings.TrimSpace(query) == "" {
		return nil
	}
	revision := memorypurge.Revision()
	stats := newSearchRunStats()
	ctx, release, err := e.beginSearchContext(contextWithSearchStats(ctx, stats))
	if err != nil {
		return nil
	}
	defer release()
	epoch := e.Store.search.purgeEpoch.Load()
	rep := e.searchTieredCovered(ctx, nil, query, "", false, limit, skipPath)
	if ctx.Err() != nil || stats.interrupted.Load() || epoch != e.Store.search.purgeEpoch.Load() || revision != memorypurge.Revision() {
		return nil
	}
	hits := make([]Hit, 0, len(rep.Hits))
	for _, h := range rep.Hits {
		hits = append(hits, h.Hit)
	}
	return hits
}
