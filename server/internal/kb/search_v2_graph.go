package kb

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kb/kblexicon"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Each graph belongs to one already-filtered snapshot. Row IDs refer to the
// input slice throughout, both for edge provenance and for ranked targets.
type v2Graph struct {
	lines    []v2GraphLine
	postings map[string][]uint16
	aliases  map[string]map[v2GraphAlias]int // first token -> complete pair -> witness row
	memBytes int64
}

type v2GraphLine struct {
	path, text  string
	isJSON      bool
	baseField   uint8
	declaration bool
}

type v2GraphAlias struct {
	from, to, targetKey string
}

// Match two names on the same line. Bare parentheses must enclose
// exactly one name, so a parenthetical sentence isn't a declaration.
const aliasLeft = `([\pL\pN][\pL\pN_.-]*?)`
const aliasName = `([\pL\pN][\pL\pN_.-]*)`
const aliasMarker = `(?:\b(?:aka|a\.k\.a|alias|also known as|codename)\b\.?|(?:的)?(?:别名|又名|又称|也叫|也称|简称|代号|曾用名|全称|英文名)(?:为|是)?)`

var aliasDeclaration = lazyre.New(aliasLeft + `(?:\s*[,(:]?\s*` + aliasMarker + `\s*[:=]?\s*|\s*=\s*)` + aliasName +
	`|` + aliasName + `\s*\(\s*` + aliasName + `\s*\)`)

type v2Pair struct{ a, b, keyA, keyB string }

func addPair(pairs []v2Pair, a, b string) []v2Pair {
	if a == b || a == "" || b == "" {
		return pairs
	}
	left, right := v2LexTokens(nil, a, false), v2LexTokens(nil, b, false)
	if len(left) == 0 || len(right) == 0 {
		return pairs
	}
	return append(pairs, v2Pair{a, b, left[0], right[0]})
}

// Only the full, visible metadata file may activate these features.
func (p *v2Parsed) readNames(rel string) {
	if !strings.HasSuffix(rel, "/meta.json") {
		return
	}
	switch {
	case strings.HasPrefix(rel, KindChat+"/"):
		var meta struct{ Kind string }
		p.group = json.Unmarshal([]byte(p.raw), &meta) == nil && meta.Kind == "group"
	case strings.HasPrefix(rel, KindProject+"/") && !PrivateProfileLine(p.raw):
		var meta struct {
			Name    string
			Aliases []string
		}
		if json.Unmarshal([]byte(p.raw), &meta) == nil {
			name := v2Normalize(strings.TrimSpace(meta.Name))
			for _, alias := range meta.Aliases[:min(len(meta.Aliases), 32)] {
				p.aliases = addPair(p.aliases, v2Normalize(strings.TrimSpace(alias)), name)
			}
		}
	}
}

func v2Declarations(text string) (pairs []v2Pair) {
	// Avoid running the name expression on ordinary prose.
	if !strings.Contains(text, "=") && !strings.Contains(text, "(") &&
		!strings.Contains(text, "名") && !strings.Contains(text, "称") && !strings.Contains(text, "叫") && !strings.Contains(text, "号") && !strings.Contains(text, "aka") &&
		!strings.Contains(text, "a.k.a") && !strings.Contains(text, "alias") &&
		!strings.Contains(text, "known as") && !strings.Contains(text, "codename") {
		return nil
	}
	for _, m := range aliasDeclaration.FindAllStringSubmatch(text, 32) {
		a, b := m[1], m[2]
		if a == "" {
			a, b = m[3], m[4]
		}
		a, b = strings.TrimRight(a, "."), strings.TrimRight(b, ".")
		if a == b || !strings.ContainsFunc(a, unicode.IsLetter) || !strings.ContainsFunc(b, unicode.IsLetter) {
			continue
		}

		pairs = addPair(pairs, a, b)
	}
	return pairs
}

// A DM can match literally for its owner, but cannot supply or receive
// cross-chat links. Missing or partly hidden group metadata fails closed.
func (x *v2Snapshot) buildGraph() *v2Graph {
	groups := make(map[string]bool)
	for _, f := range x.files {
		if strings.HasPrefix(f.rel, KindChat+"/") && strings.HasSuffix(f.rel, "/meta.json") {
			_, entity := searchEntity(f.rel)
			groups[entity] = f.parsed.group && len(f.hidden) == 0
		}
	}
	g := &v2Graph{aliases: make(map[string]map[v2GraphAlias]int)}
	for id, r := range x.rows {
		f := &x.files[r.fileIdx]
		p := f.parsed
		li := int(r.lineIdx)
		if f.rel == "" || p.linePrivate(li) {
			continue
		}
		if strings.HasPrefix(f.rel, KindChat+"/") {
			_, entity := searchEntity(f.rel)
			if !groups[entity] {
				continue
			}
		}
		if g.lines == nil {
			g.lines = make([]v2GraphLine, len(x.rows))
		}
		g.lines[id] = v2GraphLine{path: f.rel, text: p.lineNormal(li), isJSON: p.isJSON, baseField: p.baseField}
		for _, pair := range p.lineAliases(li) {
			g.link(pair, id)
		}
		if id == f.first && len(f.hidden) == 0 {
			for _, pair := range p.aliases {
				g.link(pair, id)
			}
		}
	}
	g.memBytes = int64(len(g.lines)) * 40
	return g
}

// Derive graph lists from the lexical index in one compact allocation.
// A private row may be a lexical match, but must never vote for an edge.
func (g *v2Graph) project(lex *v2Lex) {
	if len(g.lines) == 0 || lex == nil {
		return
	}
	total := 0
	termCount := 0
	for s := range lex.shards {
		sh := &lex.shards[s]
		termCount += len(sh.postings)
		for _, sp := range sh.postings {
			total += int(sp.len)
		}
	}
	ids := make([]uint16, 0, total)
	g.postings = make(map[string][]uint16, termCount)
	for s := range lex.shards {
		sh := &lex.shards[s]
		for term, sp := range sh.postings {
			start := len(ids)
			sh.forEach(sp, func(hit v2CompactPosting) {
				if g.lines[hit.row].path != "" {
					ids = append(ids, hit.row)
				}
			})
			if len(ids) > start {
				g.postings[term] = ids[start:len(ids):len(ids)]
			}
		}
	}
	g.memBytes += int64(len(ids))*2 + int64(len(g.postings))*48
}

func (g *v2Graph) link(p v2Pair, source int) {
	g.lines[source].declaration = true
	for _, edge := range []struct {
		key   string
		alias v2GraphAlias
	}{
		{p.keyA, v2GraphAlias{p.a, p.b, p.keyB}},
		{p.keyB, v2GraphAlias{p.b, p.a, p.keyA}},
	} {
		if g.aliases[edge.key] == nil {
			g.aliases[edge.key] = make(map[v2GraphAlias]int)
		}
		g.aliases[edge.key][edge.alias] = source
	}
}

func v2GraphTerm(term string) bool {
	switch term {
	case "aka", "alias", "the", "and", "for", "with", "from", "to", "of", "in", "is",
		"别名", "又名", "又称", "也叫", "也称", "简称", "代号", "项目", "今天", "这个":
		return false
	}
	return utf8.RuneCountInString(term) >= 2 && strings.ContainsFunc(term, unicode.IsLetter)
}

// Derive only the requested neighborhood from the posting lists. This
// keeps the index linear even for long rows with many distinct terms.
func (g *v2Graph) cooccurrences(seed string) map[string]float64 {
	// Bound query work for frequent terms. This limit never applies to
	// explicit aliases or to the text available for matching a target.
	const maxRows = 1024
	ids := g.postings[seed]
	if len(ids) < 2 || len(ids) > maxRows || !v2GraphTerm(seed) {
		return nil
	}
	// IDs are appended in file order. Consecutive observations in the
	// same file count once, even if a term repeats within a single line.
	type vote struct {
		last  string
		count int
	}
	support := make(map[string]vote)
	paths := make(map[string]bool)
	for _, id := range ids {
		line := g.lines[id]
		paths[line.path] = true
		if line.declaration {
			continue
		}
		isJSON := line.isJSON
		baseField := line.baseField
		if !isJSON && strings.HasSuffix(line.path, ".json") {
			isJSON = true
		}
		if baseField == 0 && (path.Base(line.path) == "summary.md" || path.Base(line.path) == "minutes.md" || path.Base(line.path) == "recap.md") {
			baseField = v2LexSummary
		}
		v2ForEachFieldToken(line.path, isJSON, baseField, line.text, func(_ int, term string) {
			n := len(g.postings[term])
			if term == seed || n < 2 || n > maxRows || !v2GraphTerm(term) {
				return
			}
			v := support[term]
			if v.last != line.path {
				support[term] = vote{line.path, v.count + 1}
			}
		})
	}
	sources := len(paths)
	if sources < 2 {
		return nil
	}
	// Require independent corroboration and at least half the sources of
	// each endpoint. Score by the fraction of their union supporting both.
	strength := make(map[string]float64)
	for term, v := range support {
		count := v.count
		if count < 2 || count*2 < sources {
			continue
		}
		clear(paths)
		for _, id := range g.postings[term] {
			paths[g.lines[id].path] = true
		}
		if count*2 >= len(paths) {
			strength[term] = float64(count) / float64(sources+len(paths)-count)
		}
	}
	return strength
}

func (g *v2Graph) scores(q v2Query) []v2Rank {
	if g == nil || len(g.lines) == 0 {
		return nil
	}
	query, terms := q.normal, q.terms
	scores := make(map[int]float64)
	// Only original query tokens seed a traversal. The fusion step treats
	// scores >= 2 as direct aliases. Inferred connections score at most 1
	// before the bounded query overlap bonus.
	for _, seed := range terms {
		for edge, source := range g.aliases[seed] {
			// Verify complete names, not just their first CJK bigram or
			// the first part of a compound identifier.
			if !kblexicon.ContainsFolded(query, edge.from) || kblexicon.ContainsFolded(query, edge.to) {
				continue
			}
			for _, id := range g.postings[edge.targetKey] {
				text := g.lines[id].text
				if int(id) != source && !kblexicon.ContainsFolded(text, edge.from) && kblexicon.ContainsFolded(text, edge.to) {
					scores[int(id)] = 2
				}
			}
		}
		for term, strength := range g.cooccurrences(seed) {
			if _, inQuery := slices.BinarySearch(terms, term); inQuery {
				continue
			}
			for _, id := range g.postings[term] {
				if _, witness := slices.BinarySearch(g.postings[seed], id); !witness {
					scores[int(id)] = max(scores[int(id)], strength)
				}
			}
		}
	}
	var hits []v2Rank
	for id, score := range scores {
		matches := 0
		for _, term := range terms {
			if _, ok := slices.BinarySearch(g.postings[term], uint16(id)); ok {
				matches++
			}
		}
		score += 0.25 * float64(matches) / float64(len(terms))
		hits = append(hits, v2Rank{id: id, score: score})
	}
	sortV2(hits)
	return hits
}
