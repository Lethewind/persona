// Package memsrc answers the hub's memory_sources call memory.entries (Persona #13532, schema/extension/memory.schema.json,
// docs/extensions/extensions.md "Memory sources"): the curated entries one by one, read-only, for the hub to grade by
// scene. It reads a snapshot of the state and never changes it. Nothing is filtered by scene here: every entry the
// text outlets (the resident block, the project files, the Inbox context, enkeep_recall) could carry is answered,
// with what the hub needs to grade it.
package memsrc

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash"
	"hash/fnv"
	"log"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// The protocol's bounds (memory.schema.json).
const (
	MaxLimit    = 500
	MaxText     = 4096
	MaxCats     = 8
	MaxSubjects = 16
	MaxSubject  = 80
	MaxAfter    = 512
	// MaxBytes: a page ends before its answer passes this (the hub's limit is 1 MB; room for the envelope).
	MaxBytes = 900 << 10
	// ProjectScopePrefix is the project-scope subject marker consumed by Hub projectScopeMatch.
	ProjectScopePrefix = "scope:project:"
	// SpaceSubjectPrefix indexes OriginSpace slugs into Subjects for recall matching.
	SpaceSubjectPrefix = "space:"
	// Closed-set dual-track namespace tags for work vs portrait/life recall separation.
	TrackPortrait = "track:portrait"
	TrackLife     = "track:life"
	TrackWork     = "track:work"
	// UTF-8 byte caps for recallable general portrait summaries so every card
	// stays comfortably below Hub's 768 B LayerSummary threshold and 3,072 B drop cap.
	// PortraitCardWireMaxBytes reserves extra headroom for Hub-appended Where
	// provenance tails when wire applicability backing is active.
	PortraitOverviewMaxBytes = 650
	PortraitCardMaxBytes     = 450
	PortraitCardWireMaxBytes = 420
)

// genericProjectSlugs are scope names that describe a kind of workspace rather than a named project.
// Emitting scope:project:<one of these> would make unrelated entries look project-scoped.
var genericProjectSlugs = map[string]struct{}{
	"project": {}, "projects": {},
	"runtime": {}, "runtimes": {},
	"workspace": {}, "workspaces": {},
	"repo": {}, "repos": {}, "repository": {}, "repositories": {},
	"system": {}, "systems": {},
	"default": {}, "defaults": {},
	"general": {},
	"tool":    {}, "tools": {},
	"work":   {},
	"object": {}, "objects": {},
	"global": {},
	"main":   {},
}

func hasASCIIFoldPrefix(s, lowerPrefix string) bool {
	if len(s) < len(lowerPrefix) {
		return false
	}
	for i := 0; i < len(lowerPrefix); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerPrefix[i] {
			return false
		}
	}
	return true
}

// collapseSpaces trims leading/trailing whitespace and collapses internal whitespace runs to a single space.
func collapseSpaces(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	needsCollapse := false
	prevSpace := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= utf8.RuneSelf || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f' {
			needsCollapse = true
			break
		}
		if c == ' ' {
			if prevSpace {
				needsCollapse = true
				break
			}
			prevSpace = true
		} else {
			prevSpace = false
		}
	}
	if !needsCollapse {
		return s
	}
	return strings.Join(strings.Fields(s), " ")
}

// NormalizeProjectSlug canonicalizes a project scope name to match Hub normalizeRecallProject
// (trim, strip any leading project:/scope:project: prefixes, collapse internal whitespace, lowercase).
// Generic workspace words yield "" because they are not named projects.
func NormalizeProjectSlug(raw string) string {
	s := strings.TrimSpace(raw)
	for {
		switch {
		case hasASCIIFoldPrefix(s, ProjectScopePrefix):
			s = strings.TrimSpace(s[len(ProjectScopePrefix):])
		case hasASCIIFoldPrefix(s, "project:"):
			s = strings.TrimSpace(s[len("project:"):])
		default:
			s = collapseSpaces(strings.ToLower(s))
			if s == "" {
				return ""
			}
			if _, generic := genericProjectSlugs[s]; generic {
				return ""
			}
			return s
		}
	}
}

// ProjectScopeSubject builds the bounded subject tag "scope:project:<slug>" (<= MaxSubject bytes)
// for a ScopeProject name, returning "" when raw yields no valid project slug.
func ProjectScopeSubject(raw string) string {
	slug := NormalizeProjectSlug(raw)
	if slug == "" {
		return ""
	}
	return clipUTF8Bytes(ProjectScopePrefix+slug, MaxSubject)
}

func isProjectScopeSubject(s string) bool {
	trimmed := strings.TrimSpace(s)
	return len(trimmed) > len(ProjectScopePrefix) &&
		hasASCIIFoldPrefix(trimmed, ProjectScopePrefix) &&
		NormalizeProjectSlug(trimmed) != ""
}

// projectSlugIndex holds compact, read-only project slug lookup views for one state snapshot:
//   - authoritative: KB project rows (priority 0) and unmerged Graph project nodes (priority 2)
//     only, excluding priority 1 self-registered ScopeProject entries. Same-priority conflicts
//     targeting distinct canonical slugs store sentinel "" so callers never silently pick one
//     competing project. Used for explicit ScopeProject alias canonicalization, separator-variant
//     lookup, and compound matching.
//   - self: priority 1 live ScopeProject slugs absent from authoritative, consulted strictly for
//     direct exact whole-string lookup (never separator variants or compound matching) without
//     duplicating authoritative keys.
//   - authFirstTokens: leading atomic tokens across authoritative keys for O(1) fast-reject in
//     compound span scans, built lazily on the first compound lookup.
type projectSlugIndex struct {
	authoritative   map[string]string
	self            map[string]struct{}
	firstTokensOnce sync.Once
	authFirstTokens map[string]struct{}
}

func (idx *projectSlugIndex) empty() bool {
	return idx == nil || (len(idx.authoritative) == 0 && len(idx.self) == 0)
}

func (idx *projectSlugIndex) firstTokens() map[string]struct{} {
	if idx == nil || len(idx.authoritative) == 0 {
		return nil
	}
	idx.firstTokensOnce.Do(func() {
		toks := make(map[string]struct{}, max(1, len(idx.authoritative)/2))
		for k := range idx.authoritative {
			if tok := firstAtomicToken(k); tok != "" {
				toks[tok] = struct{}{}
			}
		}
		idx.authFirstTokens = toks
	})
	return idx.authFirstTokens
}

func (idx *projectSlugIndex) exactMap() map[string]string {
	if idx == nil {
		return nil
	}
	out := make(map[string]string, len(idx.authoritative)+len(idx.self))
	for k, v := range idx.authoritative {
		out[k] = v
	}
	for k := range idx.self {
		if _, exists := out[k]; !exists {
			out[k] = k
		}
	}
	return out
}

// projectSlugRegistry memoizes the named projects registered in one large immutable state. Small mutable
// states are scanned directly so in-place fixture edits never observe a stale registry.
var projectSlugRegistry struct {
	sync.RWMutex
	clearGen uint64
	st       *store.State
	entries  int
	idx      *projectSlugIndex
}

// registeredProjectSlugs returns normalized alias -> canonical project slug mappings for projects
// known to the current state: knowledge-base project rows, unmerged project graph nodes, and
// explicit live ScopeProject names. Plain object names are deliberately not registered: matching one
// of those must not invent a project. Same-priority conflicting aliases store sentinel "".
func registeredProjectSlugs(st *store.State) map[string]string {
	idx := registeredProjectIndex(st)
	if idx == nil {
		return nil
	}
	return idx.exactMap()
}

func registeredProjectIndex(st *store.State) *projectSlugIndex {
	if st == nil {
		return nil
	}
	if len(st.Entries) <= smallStateFingerprintMax {
		return buildProjectSlugIndex(st)
	}
	entriesLen := len(st.Entries)
	projectSlugRegistry.RLock()
	if projectSlugRegistry.st == st && projectSlugRegistry.entries == entriesLen && projectSlugRegistry.idx != nil {
		idx := projectSlugRegistry.idx
		projectSlugRegistry.RUnlock()
		return idx
	}
	startGen := projectSlugRegistry.clearGen
	projectSlugRegistry.RUnlock()

	idx := buildProjectSlugIndex(st)
	projectSlugRegistry.Lock()
	if projectSlugRegistry.clearGen != startGen {
		projectSlugRegistry.Unlock()
		return idx
	}
	if projectSlugRegistry.st == st && projectSlugRegistry.entries == entriesLen && projectSlugRegistry.idx != nil {
		existing := projectSlugRegistry.idx
		projectSlugRegistry.Unlock()
		return existing
	}
	projectSlugRegistry.st = st
	projectSlugRegistry.entries = entriesLen
	projectSlugRegistry.idx = idx
	projectSlugRegistry.Unlock()
	return idx
}

func firstAtomicToken(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' || s[i] == '-' || s[i] == '_' {
			return s[:i]
		}
	}
	return s
}

func buildRegisteredProjectSlugs(st *store.State) map[string]string {
	if st == nil {
		return nil
	}
	return buildProjectSlugIndex(st).exactMap()
}

func buildProjectSlugIndex(st *store.State) *projectSlugIndex {
	if st == nil {
		return &projectSlugIndex{}
	}
	var auth map[string]string
	if st.Exits != nil && len(st.Exits.Projects) > 0 {
		auth = make(map[string]string, len(st.Exits.Projects)*3)
		addKB := func(slug, canonical string) {
			if slug == "" {
				return
			}
			if prev, exists := auth[slug]; exists {
				if prev != "" && prev != canonical {
					auth[slug] = ""
				}
				return
			}
			auth[slug] = canonical
		}
		for _, p := range st.Exits.Projects {
			idSlug := NormalizeProjectSlug(p.ID)
			canonical := idSlug
			nameSlug := ""
			if canonical == "" {
				nameSlug = NormalizeProjectSlug(p.Name)
				canonical = nameSlug
			} else if p.Name != "" && p.Name != p.ID {
				nameSlug = NormalizeProjectSlug(p.Name)
			}
			if canonical == "" {
				continue
			}
			addKB(idSlug, canonical)
			addKB(nameSlug, canonical)
			for _, alias := range p.Aliases {
				addKB(NormalizeProjectSlug(alias), canonical)
			}
		}
	}
	if st.Graph != nil && len(st.Graph.Nodes) > 0 {
		var graphOwned map[string]struct{}
		addGraph := func(slug, canonical string) {
			if slug == "" {
				return
			}
			if prev, exists := auth[slug]; exists {
				if _, isGraph := graphOwned[slug]; isGraph && prev != "" && prev != canonical {
					auth[slug] = ""
				}
				return
			}
			if auth == nil {
				auth = make(map[string]string, 16)
			}
			if graphOwned == nil {
				graphOwned = make(map[string]struct{}, 16)
			}
			auth[slug] = canonical
			graphOwned[slug] = struct{}{}
		}
		for _, n := range st.Graph.Nodes {
			if n == nil || n.MergedInto != "" || !strings.EqualFold(strings.TrimSpace(n.Type), entry.ScopeProject) {
				continue
			}
			status := strings.ToLower(strings.TrimSpace(n.Status))
			if status == "not_entity" || status == "archived" {
				continue
			}
			canonical := NormalizeProjectSlug(n.Name)
			if canonical == "" {
				continue
			}
			addGraph(canonical, canonical)
			for _, alias := range n.Aliases {
				addGraph(NormalizeProjectSlug(alias.Name), canonical)
			}
		}
	} else if gh := st.GraphHotIndex(); gh != nil && len(gh.ProjectNodes) > 0 {
		var graphOwned map[string]struct{}
		addGraph := func(slug, canonical string) {
			if slug == "" {
				return
			}
			if prev, exists := auth[slug]; exists {
				if _, isGraph := graphOwned[slug]; isGraph && prev != "" && prev != canonical {
					auth[slug] = ""
				}
				return
			}
			if auth == nil {
				auth = make(map[string]string, 16)
			}
			if graphOwned == nil {
				graphOwned = make(map[string]struct{}, 16)
			}
			auth[slug] = canonical
			graphOwned[slug] = struct{}{}
		}
		for _, n := range gh.ProjectNodes {
			canonical := NormalizeProjectSlug(n.Name)
			if canonical == "" {
				continue
			}
			addGraph(canonical, canonical)
			for _, alias := range n.Aliases {
				addGraph(NormalizeProjectSlug(alias), canonical)
			}
		}
	}
	var self map[string]struct{}
	for _, e := range st.Entries {
		if e == nil || !e.Live() {
			continue
		}
		for _, sc := range e.Scopes {
			if sc.Kind != entry.ScopeProject {
				continue
			}
			slug := NormalizeProjectSlug(sc.Name)
			if slug == "" {
				continue
			}
			if _, exists := auth[slug]; exists {
				continue
			}
			if self == nil {
				self = make(map[string]struct{}, 16)
			}
			self[slug] = struct{}{}
		}
	}
	return &projectSlugIndex{
		authoritative: auth,
		self:          self,
	}
}

var (
	projectEntityPrefixes = [...]string{ProjectScopePrefix, "project:", "object:", "system:", "runtime:"}
	ledgerScopePrefixes   = [...]string{ProjectScopePrefix, "project:", "runtime:", "object:"}
)

// normalizeProjectEntitySlug canonicalizes an object/entity reference for matching against
// the registered project set. Entity prefixes are accepted because Object, ScopeObject, and
// ScopeRuntime values may carry them; ordinary free text is not shortened or fuzzy matched.
func normalizeProjectEntitySlug(raw string) string {
	s := strings.TrimSpace(raw)
	for {
		matched := ""
		for _, prefix := range projectEntityPrefixes {
			if hasASCIIFoldPrefix(s, prefix) {
				matched = prefix
				break
			}
		}
		if matched == "" {
			return NormalizeProjectSlug(s)
		}
		s = strings.TrimSpace(s[len(matched):])
	}
}

func hasProjectScopePrefix(s string) bool {
	trimmed := strings.TrimSpace(s)
	return len(trimmed) >= len(ProjectScopePrefix) &&
		hasASCIIFoldPrefix(trimmed, ProjectScopePrefix)
}

func collapseProjectSep(s string, sep byte) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSep := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '-' || c == '_' {
			if !lastSep {
				b.WriteByte(sep)
				lastSep = true
			}
			continue
		}
		b.WriteByte(c)
		lastSep = false
	}
	out := b.String()
	if len(out) > 0 && out[len(out)-1] == sep {
		out = out[:len(out)-1]
	}
	return out
}

// lookupTableExact resolves an already-normalized, lowercased, space-collapsed slug against table
// (exact key or space/hyphen/underscore separator variants). A key present with sentinel ""
// represents a same-priority conflict and immediately reports ambiguous=true.
func lookupTableExact(slug string, table map[string]string) (canonical string, matched bool, ambiguous bool) {
	if slug == "" || len(table) == 0 {
		return "", false, false
	}
	if c, exists := table[slug]; exists {
		if c == "" {
			return "", false, true
		}
		return c, true, false
	}
	if !strings.ContainsAny(slug, " -_") {
		return "", false, false
	}
	var found string
	for _, sep := range [3]byte{'-', ' ', '_'} {
		v := collapseProjectSep(slug, sep)
		if v == "" || v == slug {
			continue
		}
		if _, generic := genericProjectSlugs[v]; generic {
			continue
		}
		c, exists := table[v]
		if !exists {
			continue
		}
		if c == "" {
			return "", false, true
		}
		if found == "" {
			found = c
		} else if found != c {
			return "", false, true
		}
	}
	if found != "" {
		return found, true, false
	}
	return "", false, false
}

// canonicalRegisteredProjectSlug normalizes a ScopeProject or ledger project: name and maps known
// aliases and separator variants against authoritative registered projects (KB/graph). Ambiguous
// conflicts, unregistered names, and empty registries fall back to their own normalized slug so
// explicit project scopes remain backward-compatible; generic workspace words yield "".
func canonicalRegisteredProjectSlug(raw string, idx *projectSlugIndex) string {
	slug := NormalizeProjectSlug(raw)
	if slug == "" {
		return ""
	}
	if idx != nil && len(idx.authoritative) > 0 {
		if c, ok, amb := lookupTableExact(slug, idx.authoritative); ok && !amb {
			return c
		}
	}
	return slug
}

// isCompoundProjectStopword reports whether s is a common technical or environment word that
// must never trigger compound/sub-fragment project locking even if registered. Exact whole-string
// matches do not consult this list.
func isCompoundProjectStopword(s string) bool {
	switch s {
	case "app", "apps", "api", "apis", "web", "doc", "docs", "cli",
		"core", "common", "lib", "libs", "util", "utils",
		"test", "tests", "dev", "prod", "production", "staging", "stage",
		"main", "master", "server", "client", "service", "services",
		"data", "config", "configs", "linux", "macos", "windows", "docker",
		"local", "remote", "cloud", "infra", "build", "deploy", "release",
		"script", "scripts", "bin", "cmd", "pkg", "internal", "src", "ops",
		"tool", "tools", "ci", "cd", "assets", "static", "public", "private",
		"tmp", "temp", "log", "logs", "cache", "backup", "backups",
		"worker", "agent", "bot", "hub", "ui", "ux", "sdk", "mcp":
		return true
	default:
		return false
	}
}

// lookupCompoundProjectToken resolves an already-normalized, lowercased candidate token inside
// a compound object name against authoritative sources (KB + graph only, excluding self-registered
// ScopeProject entries). Generic words, compound stopwords, and tokens below minRunes are rejected.
func lookupCompoundProjectToken(norm string, idx *projectSlugIndex, minRunes int) (canonical string, matched bool, ambiguous bool) {
	if norm == "" || idx == nil || len(idx.authoritative) == 0 {
		return "", false, false
	}
	if utf8.RuneCountInString(norm) < minRunes {
		return "", false, false
	}
	if _, generic := genericProjectSlugs[norm]; generic {
		return "", false, false
	}
	if isCompoundProjectStopword(norm) {
		return "", false, false
	}
	c, ok, amb := lookupTableExact(norm, idx.authoritative)
	if amb {
		return "", false, true
	}
	if !ok {
		return "", false, false
	}
	if isCompoundProjectStopword(c) || utf8.RuneCountInString(c) < minRunes {
		return "", false, false
	}
	return c, true, false
}

type projectSpan struct {
	start     int
	end       int
	canonical string
	anchored  bool
}

// filterMaximalProjectSpans discards any matched span strictly contained inside a longer matched span,
// preventing a shorter registered project prefix from falsely conflicting with a longer registered
// project covering the same tokens.
func filterMaximalProjectSpans(spans []projectSpan) []projectSpan {
	if len(spans) <= 1 {
		return spans
	}
	out := make([]projectSpan, 0, len(spans))
	for i, a := range spans {
		contained := false
		for j, b := range spans {
			if i == j {
				continue
			}
			if b.start <= a.start && a.end <= b.end && (b.start < a.start || a.end < b.end) {
				contained = true
				break
			}
		}
		if !contained {
			out = append(out, a)
		}
	}
	return out
}

func splitCompoundIdentParts(seg string) []string {
	return strings.FieldsFunc(seg, func(r rune) bool {
		return r == '-' || r == '_'
	})
}

// matchCompoundIdentToken returns all distinct canonical projects matched on exact or
// hyphen/underscore boundaries within a single token, plus the subset of spans anchored either
// at part 0 or at the final part for multi-part project names (e.g. "staging-orchard-app").
// Single-part sub-fragments require >= 4 runes so short names never lock common English compounds.
func matchCompoundIdentToken(seg string, idx *projectSlugIndex, wholeMinRunes int) (allCanonicals []string, anchoredCanonicals []string, ambiguous bool) {
	seg = strings.TrimSpace(seg)
	if seg == "" || idx == nil || len(idx.authoritative) == 0 {
		return nil, nil, false
	}
	if len(seg) > 4 && strings.HasSuffix(seg, ".git") {
		seg = seg[:len(seg)-4]
	}
	if c, ok, amb := lookupCompoundProjectToken(seg, idx, wholeMinRunes); amb {
		return nil, nil, true
	} else if ok {
		return []string{c}, []string{c}, false
	}
	parts := splitCompoundIdentParts(seg)
	if len(parts) <= 1 {
		return nil, nil, false
	}
	if len(parts) > 16 {
		return nil, nil, true
	}
	firstTokens := idx.firstTokens()
	const maxSpanParts = 6
	var spans []projectSpan
	for i := 0; i < len(parts); i++ {
		if _, ok := firstTokens[parts[i]]; !ok {
			continue
		}
		limit := min(len(parts), i+maxSpanParts)
		for j := i; j < limit; j++ {
			if i == 0 && j == len(parts)-1 {
				continue
			}
			var cand string
			if i == j {
				cand = parts[i]
			} else {
				cand = strings.Join(parts[i:j+1], "-")
			}
			c, ok, amb := lookupCompoundProjectToken(cand, idx, 4)
			if amb {
				return nil, nil, true
			}
			if ok {
				anchored := i == 0 || (j == len(parts)-1 && j > i)
				spans = append(spans, projectSpan{start: i, end: j, canonical: c, anchored: anchored})
			}
		}
	}
	spans = filterMaximalProjectSpans(spans)
	for _, sp := range spans {
		if !slices.Contains(allCanonicals, sp.canonical) {
			allCanonicals = append(allCanonicals, sp.canonical)
		}
		if sp.anchored && !slices.Contains(anchoredCanonicals, sp.canonical) {
			anchoredCanonicals = append(anchoredCanonicals, sp.canonical)
		}
	}
	return allCanonicals, anchoredCanonicals, len(allCanonicals) > 1
}

func isSecondaryCompoundSep(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', ',', ';', '|', '(', ')', '[', ']', '{', '}',
		'（', '）', '【', '】', '、', '，', '；', '+', '&', '→', '—', '–', '·':
		return true
	default:
		return false
	}
}

func splitCompoundWords(s string) []string {
	raw := strings.FieldsFunc(s, isSecondaryCompoundSep)
	out := make([]string, 0, len(raw))
	for _, w := range raw {
		w = strings.Trim(w, "\"'`")
		if w == "" || strings.Trim(w, "-<>=") == "" {
			continue
		}
		out = append(out, w)
	}
	return out
}

func scanCompoundWords(words []string, idx *projectSlugIndex, singleWordMinRunes int) (spans []projectSpan, canonicals []string, ambiguous bool) {
	if idx == nil || len(idx.authoritative) == 0 {
		return nil, nil, false
	}
	const maxSpanWords = 5
	var firstTokens map[string]struct{}
	for i := 0; i < len(words); i++ {
		allC, anchC, amb := matchCompoundIdentToken(words[i], idx, singleWordMinRunes)
		if amb {
			return nil, nil, true
		}
		for _, c := range allC {
			spans = append(spans, projectSpan{
				start:     i,
				end:       i,
				canonical: c,
				anchored:  slices.Contains(anchC, c),
			})
		}
		if i+1 >= len(words) {
			continue
		}
		if firstTokens == nil {
			firstTokens = idx.firstTokens()
		}
		if _, ok := firstTokens[firstAtomicToken(words[i])]; !ok {
			continue
		}
		limit := min(len(words), i+maxSpanWords)
		for j := i + 1; j < limit; j++ {
			cand := strings.Join(words[i:j+1], " ")
			c, ok, amb := lookupCompoundProjectToken(cand, idx, 4)
			if amb {
				return nil, nil, true
			}
			if ok {
				spans = append(spans, projectSpan{start: i, end: j, canonical: c, anchored: true})
			}
		}
	}
	spans = filterMaximalProjectSpans(spans)
	for _, sp := range spans {
		if !slices.Contains(canonicals, sp.canonical) {
			canonicals = append(canonicals, sp.canonical)
		}
	}
	return spans, canonicals, len(canonicals) > 1
}

func splitStructuralSegments(slug string) []string {
	normalized := strings.ReplaceAll(slug, " - ", "|")
	normalized = strings.ReplaceAll(normalized, " — ", "|")
	normalized = strings.ReplaceAll(normalized, " – ", "|")
	return strings.FieldsFunc(normalized, func(r rune) bool {
		return r == '/' || r == '\\' || r == ':' || r == '|'
	})
}

type projectMatchResult struct {
	canonical string
	ambiguous bool
}

// matchRegisteredProjectSlug resolves an object, runtime, or world entity reference to a single
// canonical registered project slug. Exact matches consult authoritative sources first (including
// separator variants), then direct exact self-registered ScopeProject keys (without separator
// variants). Compound matches consult authoritative sources (KB + graph) only, apply strict
// anchoring, short-name (<4 rune), length-bound, and stopword guards, and fail closed ("") on
// ambiguity, generic words, person: references, non-boundary substrings, ordinary free text, or
// multi-project compounds.
func matchRegisteredProjectSlug(raw string, idx *projectSlugIndex) string {
	return matchRegisteredProjectSlugResult(raw, idx).canonical
}

func matchRegisteredProjectSlugResult(raw string, idx *projectSlugIndex) projectMatchResult {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || idx == nil || idx.empty() {
		return projectMatchResult{}
	}
	if hasASCIIFoldPrefix(trimmed, "person:") {
		return projectMatchResult{}
	}
	slug := normalizeProjectEntitySlug(trimmed)
	if slug == "" {
		return projectMatchResult{}
	}
	// 1. Exact whole-string match: authoritative first (including separator variants so they beat
	// self-registration), followed by direct exact lookup against self-registered names only
	// (never expanding separator variants for self-registered entries).
	if c, ok, amb := lookupTableExact(slug, idx.authoritative); amb {
		return projectMatchResult{ambiguous: true}
	} else if ok {
		return projectMatchResult{canonical: c}
	}
	if _, ok := idx.self[slug]; ok {
		return projectMatchResult{canonical: slug}
	}

	// Compound matching uses authoritative sources (KB + graph) exclusively.
	if len(idx.authoritative) == 0 {
		return projectMatchResult{}
	}

	hasStructuralSep := strings.ContainsAny(slug, "/\\:|") ||
		strings.Contains(slug, " - ") ||
		strings.Contains(slug, " — ") ||
		strings.Contains(slug, " – ")
	if hasStructuralSep {
		segments := splitStructuralSegments(slug)
		var allFound []string
		var anchoredFound []string
		for _, seg := range segments {
			words := splitCompoundWords(seg)
			if len(words) == 0 {
				continue
			}
			if len(words) > 12 {
				return projectMatchResult{ambiguous: true}
			}
			singleWordMinRunes := 2
			if len(words) > 1 {
				singleWordMinRunes = 4
			}
			spans, canonicals, amb := scanCompoundWords(words, idx, singleWordMinRunes)
			if amb {
				return projectMatchResult{ambiguous: true}
			}
			for _, c := range canonicals {
				if !slices.Contains(allFound, c) {
					allFound = append(allFound, c)
				}
			}
			if len(allFound) > 1 {
				return projectMatchResult{ambiguous: true}
			}
			if len(words) == 1 {
				for _, sp := range spans {
					if sp.anchored && !slices.Contains(anchoredFound, sp.canonical) {
						anchoredFound = append(anchoredFound, sp.canonical)
					}
				}
			} else if len(words) <= 6 {
				for _, sp := range spans {
					if sp.start == 0 && sp.anchored && !slices.Contains(anchoredFound, sp.canonical) {
						anchoredFound = append(anchoredFound, sp.canonical)
					}
				}
			}
		}
		if len(allFound) != 1 || len(anchoredFound) != 1 || allFound[0] != anchoredFound[0] {
			return projectMatchResult{}
		}
		return projectMatchResult{canonical: anchoredFound[0]}
	}

	words := splitCompoundWords(slug)
	if len(words) == 0 || len(words) > 6 {
		return projectMatchResult{}
	}
	spans, canonicals, amb := scanCompoundWords(words, idx, 4)
	if amb || len(canonicals) > 1 {
		return projectMatchResult{ambiguous: true}
	}
	if len(canonicals) != 1 {
		return projectMatchResult{}
	}
	if len(words) == 1 {
		for _, sp := range spans {
			if sp.anchored && sp.canonical == canonicals[0] {
				return projectMatchResult{canonical: canonicals[0]}
			}
		}
		return projectMatchResult{}
	}
	for _, sp := range spans {
		if sp.start == 0 && sp.anchored && sp.canonical == canonicals[0] {
			return projectMatchResult{canonical: canonicals[0]}
		}
	}
	return projectMatchResult{}
}

func stripLedgerScopePrefixes(raw string) string {
	bare := strings.TrimSpace(raw)
	for {
		stripped := false
		for _, p := range ledgerScopePrefixes {
			if hasASCIIFoldPrefix(bare, p) {
				bare = strings.TrimSpace(bare[len(p):])
				stripped = true
				break
			}
		}
		if !stripped {
			return bare
		}
	}
}

// isGlobalLedgerScope reports whether a ledger rule's Scope is global (empty, "global",
// or project:/scope:project: resolving to "global").
func isGlobalLedgerScope(scope string) bool {
	sc := strings.TrimSpace(scope)
	if sc == "" || strings.EqualFold(sc, "global") {
		return true
	}
	low := strings.ToLower(sc)
	if !strings.HasPrefix(low, "project:") && !strings.HasPrefix(low, ProjectScopePrefix) {
		return false
	}
	return strings.EqualFold(stripLedgerScopePrefixes(sc), "global")
}

func filterLedgerRuleSubjects(subjs []string, blockProjectScopes bool, allowedProjectScopes []string, idx *projectSlugIndex) []string {
	if len(subjs) == 0 {
		return subjs
	}
	needsRewrite := false
	for _, s := range subjs {
		if hasProjectScopePrefix(s) {
			needsRewrite = true
			break
		}
	}
	if !needsRewrite {
		return subjs
	}
	out := make([]string, 0, len(subjs))
	for _, s := range subjs {
		if !hasProjectScopePrefix(s) {
			out = append(out, s)
			continue
		}
		if blockProjectScopes {
			continue
		}
		canonical := canonicalRegisteredProjectSlug(s, idx)
		if canonical == "" {
			continue
		}
		ps := ProjectScopeSubject(canonical)
		if ps == "" {
			continue
		}
		if len(allowedProjectScopes) > 0 && !slices.Contains(allowedProjectScopes, ps) {
			continue
		}
		out = append(out, ps)
	}
	return out
}

// Params is memory.entries' parameters (wire.MemoryEntriesParams; local until the SDK copy carries the types).
type Params struct {
	Contribution string `json:"contribution"`
	Limit        int    `json:"limit"`
	After        string `json:"after,omitempty"`
	// Optional Contract 2 scene-query parameters (all omitempty; omitted by older Hubs).
	Space    string   `json:"space,omitempty"`
	Domain   string   `json:"domain,omitempty"`
	Query    string   `json:"query,omitempty"`
	Projects []string `json:"projects,omitempty"`
	Layers   []string `json:"layers,omitempty"`
	// Unified recall scene parameters (all omitempty). They are
	// part of the scene fingerprint so pagination cursors never leak across
	// task/tool/error/kinds scenes.
	TaskType   string   `json:"task_type,omitempty"`
	ToolScopes []string `json:"tool_scopes,omitempty"`
	ErrorSig   string   `json:"error_sig,omitempty"`
	Kinds      []string `json:"kinds,omitempty"`
	// ResidentBytes is the room the standing set is chosen for (the resident_bytes setting; 0: ResidentBytes).
	ResidentBytes int `json:"-"`
	// AsOfDay (YYYY-MM-DD) is the explicit evaluation day for time-dependent standing/decay rules
	// (Band 0 hot-slot TTL, 60-day workflow_policy decay, ops_runbook decay, stale passing edges).
	// Empty defaults to nowFn().Format("2006-01-02"). Wire-invisible (json:"-").
	AsOfDay string `json:"-"`
	// ExtrasGen is an optional monotonic generation identifying an immutable cached extras slice from
	// memory_source.go so pagePoolView can take its O(1) pointer fast path even on page 1. Wire-invisible (json:"-").
	ExtrasGen uint64 `json:"-"`
	// StandingProfile selects the standing nucleus ("" / "legacy" = the unchanged v05/v06
	// selection; "core15" = the deterministic <=15-rule core with standing_bytes=8192). Set server-side
	// from the extension configuration/environment; wire-invisible (json:"-").
	StandingProfile string `json:"-"`
	// The optional frozen first-block surface (self card + core
	// nucleus + value-free atlas) compiled by CompileSelfCardSurface and frozen by
	// the once-per-day freeze gate in memory_source.go. When non-nil with entries, the page's
	// standing prefix is the self-card surface instead of the allocator standing set;
	// nil (the default, including selfcard_atlas=false) keeps the legacy path
	// byte-identical. Wire-invisible (json:"-").
	SelfCardSurface *SelfCardSurface `json:"-"`
	// UnifiedLine switches standing line formatting onto the shared exitline formatter
	// (false keeps the legacy path byte-identical). Wire-invisible (json:"-").
	UnifiedLine bool `json:"-"`
	// UnifiedLineSession optionally provides session facts when UnifiedLine is true.
	// Wire-invisible (json:"-").
	UnifiedLineSession *settle.SessionFacts `json:"-"`
	// ClaimsSource supplies per-entry claims resolution inputs when claims_read
	// is "on". Wire-invisible (json:"-").
	ClaimsSource *exitline.ClaimsSource `json:"-"`
	// WireApplicability switches optional where/who/when applicability triples onto
	// emitted memory.entries items via settle.FoldForWire (false keeps the wire output
	// byte-for-byte unchanged). Wire-invisible (json:"-").
	WireApplicability bool `json:"-"`
	// WireHubReincluded mirrors settle.FoldForWire's hubReincluded switch when
	// WireApplicability is true; defaults to false. Wire-invisible (json:"-").
	WireHubReincluded bool `json:"-"`
	// WireSystemID optionally specifies the Hub's current system id checked against
	// settle.HubSystemPersona when WireApplicability is true. Wire-invisible (json:"-").
	WireSystemID string `json:"-"`
	// WireBase optionally supplies read-only shared deployment context (KnownProjects,
	// MainSpaceNames, TodoClosed) without page-wide corrections. Wire-invisible (json:"-").
	WireBase WireReadingBase `json:"-"`
	// WireSource optionally supplies the shared exitline.ClaimsSource forwarded to
	// exitline.ReadingFromEntriesResolved when WireApplicability is true. Wire-invisible (json:"-").
	WireSource *exitline.ClaimsSource `json:"-"`
	// WireReader optionally supplies the per-entry reading + corrections loader when
	// WireApplicability is true; nil defaults to exitline.ReadingFromEntriesResolved.
	// Wire-invisible (json:"-").
	WireReader WireEntriesReader `json:"-"`
	// WireReaderKey optionally identifies a deterministic non-nil WireReader in the
	// snapshot pool cache key. Wire-invisible (json:"-").
	WireReaderKey string `json:"-"`
	// WirePlaceIndex optionally supplies the immutable deterministic coordinate
	// alignment index for AlignWireWhereForHub. When nil and WireApplicability
	// is true, HubPageWith builds a default index from st.Exits.Projects so the
	// production and offline audit paths never bypass node-ID alignment.
	// Wire-invisible (json:"-").
	WirePlaceIndex *WirePlaceIndex `json:"-"`
	// WireAudit optionally receives a copy of the snapshot-level deduplicated wire
	// applicability audit when WireApplicability is true. Wire-invisible (json:"-").
	WireAudit *WireApplicabilityAudit `json:"-"`
	// NonMainEntityRecallVerified mirrors ResidentOptions.NonMainEntityRecallVerified
	// under StandingProfileApplicability. Wire-invisible (json:"-").
	NonMainEntityRecallVerified bool `json:"-"`
	// SkipUnifiedMeta skips building and caching poolRoomView.unifiedMeta when the
	// caller only inspects standing/wire counts (such as offline wire-applicability
	// audits) and never pages unified recall items. Wire-invisible (json:"-").
	SkipUnifiedMeta bool `json:"-"`
	// ActiveSources optionally maps explicitly retired source refs/paths to false
	// (forwarded to CompileOptions.ActiveSources under StandingProfileNucleus4K).
	// Wire-invisible (json:"-").
	ActiveSources map[string]bool `json:"-"`
	// SceneScanCap optionally overrides the per-page base-item scan cap when scene
	// filtering is active (0 uses max(limit*20, 400)). Wire-invisible (json:"-").
	SceneScanCap       int                   `json:"-"`
	ExitQuarantine     *entry.ExitQuarantine `json:"-"`
	InvalidationReason string                `json:"-"`
	// Views owns the immutable snapshot's pool and standing slots. Nil selects
	// the process default used by CLI and offline audits; service reads must
	// supply their published view set. Wire-invisible (json:"-").
	Views        *ViewSet          `json:"-"`
	PrePoolDiag  [3]int64          `json:"-"` // [preMS, preEvReads, preMSReads]
	SpaceDomains map[string]string `json:"-"` // Hub-resolved space -> domain overrides; nil/absent keys preserve older-Hub fallback
}

// Result is one page (wire.MemoryEntriesResult).
type Result struct {
	Entries []Entry `json:"entries"`
	Tagged  bool    `json:"tagged"`
	HasMore bool    `json:"has_more"`
	After   string  `json:"after,omitempty"`
	// StandingBytes declares the standing-channel byte budget the program wants the Hub to carry
	// (wire.MemoryEntriesResult.standing_bytes). The legacy profile leaves it 0 so the field is
	// omitted and behavior is unchanged; the core15 profile declares Core15TotalBudgetBytes
	// (8192), which the Hub caps at 8192 regardless of the owner's 4096/8192/16384 setting.
	StandingBytes int `json:"standing_bytes,omitempty"`
}

// Entry is one entry (wire.MemoryEntry).
// Where/Who/When preserve the existing closed wire schema untouched.
// Layer/Domain/Topic/SourceRef/UpdatedAt/SpeakerVerified are additive Contract 2
// fields (all omitempty; omitted on legacy/core15/applicability calls without scene params).
type Entry struct {
	ID              string            `json:"id"`
	Text            string            `json:"text"`
	Facet           string            `json:"facet,omitempty"`
	Status          string            `json:"status"`
	OriginSpace     string            `json:"origin_space,omitempty"`
	Categories      []string          `json:"categories,omitempty"`
	Standing        bool              `json:"standing,omitempty"`
	Rank            int               `json:"rank,omitempty"`
	Subjects        []string          `json:"subjects,omitempty"`
	Where           *settle.WireWhere `json:"where,omitempty"`
	Who             *settle.WireWho   `json:"who,omitempty"`
	When            *settle.WireWhen  `json:"when,omitempty"`
	Layer           string            `json:"layer,omitempty"`
	Domain          string            `json:"domain,omitempty"`
	Topic           string            `json:"topic,omitempty"`
	SourceRef       string            `json:"source_ref,omitempty"`
	UpdatedAt       string            `json:"updated_at,omitempty"`
	SpeakerVerified *bool             `json:"speaker_verified,omitempty"`
	Supersedes      string            `json:"supersedes,omitempty"`
	PrivacyTier     entry.PrivacyTier `json:"-"`
	ruleExecutors   []string
}

// ErrBadAfter is an after this source did not give.
var ErrBadAfter = errors.New("after is not a cursor this source gave")

var (
	idRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	facetRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	spaceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
)

// validEntryID matches idRe (`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`) with a pure ASCII byte scan.
func validEntryID(s string) bool {
	n := len(s)
	if n == 0 || n > 128 {
		return false
	}
	c := s[0]
	if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
		return false
	}
	for i := 1; i < n; i++ {
		c = s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == ':' || c == '-') {
			return false
		}
	}
	return true
}

// validFacet matches facetRe (`^[a-z][a-z0-9_]{0,31}$`) with a pure ASCII byte scan.
func validFacet(s string) bool {
	n := len(s)
	if n == 0 || n > 32 {
		return false
	}
	c := s[0]
	if !(c >= 'a' && c <= 'z') {
		return false
	}
	for i := 1; i < n; i++ {
		c = s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

// isValidSpace matches spaceRe (`^[a-z0-9][a-z0-9-]{0,63}$`) with a pure ASCII byte scan.
func isValidSpace(s string) bool {
	n := len(s)
	if n == 0 || n > 64 {
		return false
	}
	c := s[0]
	if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
		return false
	}
	for i := 1; i < n; i++ {
		c = s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

// item is a pooled entry with its order key: a curated entry (e), or one made elsewhere in the extension (x):
// the profile summary's, the overview's, the ledger's, or the portrait's. Used for the small per-room standing
// slice; non-standing items live in the shared compactItem base pool (24 B/item, zero cached line string).
type item struct {
	e           *entry.Entry
	x           *Entry
	standing    bool
	forceActive bool // the non-standing recall pool admitted this entry with wire status active
	rank        int
	last        string
	text        string   // a curated standing entry's pre-formatted line; empty for non-standing entries (formatted lazily in entryOf)
	sourceRef   string   // precomputed Contract 2 source reference for curated entries
	backingIDs  []string // live store entry IDs backing a synthetic item (nil for pure summaries)
	poolStatus  string   // wire status before a standing winner is normalized to active (ledger items only)
}

// compactExtra wraps a synthetic Entry and its last-seen day for the small non-curated share of the base pool.
type compactExtra struct {
	x          Entry
	last       string
	backingIDs []string
}

const (
	compactActive     uint8 = 1 << 0
	compactBackfilled uint8 = 1 << 1
)

// compactItem is a 40-byte non-standing pool record shared across 4K and 16K resident budgets.
// Curated entries reference *entry.Entry directly without caching formatted line strings (computed lazily in entryOf),
// while caching the precomputed Contract 2 sourceRef so reads never re-scan hot evidence.
type compactItem struct {
	e         *entry.Entry
	cx        *compactExtra
	sourceRef string
	rank      int32
	flags     uint8
}

func (ci compactItem) id() string {
	if ci.cx != nil {
		return ci.cx.x.ID
	}
	return ci.e.ID
}

func (ci compactItem) last() string {
	if ci.cx != nil {
		return ci.cx.last
	}
	return ci.e.Last
}

func (ci compactItem) key() key {
	return key{S: false, R: int(ci.rank), L: ci.last(), I: ci.id()}
}

// Extra is an entry made elsewhere in the extension (the periodic overview's L1 principles and contracts,
// internal/overview), answered beside the curated ones in the same order: Last is its newest evidence day.
type Extra struct {
	Entry Entry
	Last  string
	// Score and Kind (entry.KindRules or KindUnderstanding) make it a candidate for the standing set; Kind "" never
	// stands. Entry.Standing is decided here, not by the maker.
	Score int
	Kind  string
	// Evidence are the curated entries it rests on: a pattern resting mostly on template lines never stands.
	Evidence []string
	// L1 metadata for three-bucket standing selection.
	L1Kind     string   // "contract" or "principle"
	Hard       bool     // contract: hard rule
	Polarity   string   // contract: act / check / communicate / route
	Dimension  string   // principle: decision / thinking / reaction / attention / communication
	Group      string   // normalized "<facet>:<rule_type>" (empty for generic types)
	Quotes     int      // distinct normalised user quotes (tie-breaker)
	Body       string   // core statement without prefix/suffix (clipped first when over budget)
	Suffix     string   // "（例外：…）" or "（两端：…）" (never clipped)
	CoveredIDs []string // L0 entries covered by this L1 contract (used to retire absorbed hot-slot entries)
	// Raw structured overview boundary fields carried when UnifiedLine is enabled
	// so the final exit layer formats every line once without pre-formatting upstream.
	Prefix    string
	Situation string
	Exception string
	Poles     []exitline.Pole

	// v0.5 optional read-only views and metadata (zero values remain 100% compatible with 0.4.3 callers).
	// Callers may pass LedgerItems, Portrait, and/or PersonPortraits on a carrier Extra (even with empty Entry.ID)
	// so memsrc consumes entry.* read-only views with zero imports of ledger/portrait/people.
	ViolationCount   int                          // L1 contract cumulative violation count
	GuardrailExempt  bool                         // pure interaction guardrail exempt from sensitive eviction
	LedgerItems      []entry.ResidentLedgerItem   // active/hard/proposed ledger rules & guardrails
	Portrait         *entry.PortraitExportView    // 10-dimension user portrait snapshot
	PersonPortraits  []entry.PersonPortraitExport // Focus people dual-channel portrait exports
	RejectedLineages []entry.LineageTombstone     // shared rejection tombstones blocking resurrection
	Stances          []entry.StanceExportView     `json:"Stances,omitempty"` // isolated stance/domain_principle projections (dynamic recall only)
}

func (it item) id() string {
	if it.x != nil {
		return it.x.ID
	}
	return it.e.ID
}

// key is the cursor: the last answered entry's place in the order.
// H binds the cursor to the scene-filter parameter hash when Contract 2 scene
// parameters are present (omitted when empty so legacy cursors stay identical).
type key struct {
	S bool   `json:"s"`
	R int    `json:"r"`
	L string `json:"l"`
	I string `json:"i"`
	H string `json:"h,omitempty"`
}

func (it item) key() key { return key{S: it.standing, R: it.rank, L: it.last, I: it.id()} }

// before says whether a comes before b: standing first, then rank, then newest, then id.
func before(a, b key) bool {
	if a.S != b.S {
		return a.S
	}
	if a.R != b.R {
		return a.R > b.R
	}
	if a.L != b.L {
		return a.L > b.L
	}
	return a.I < b.I
}

// Relation predicates come in three kinds (0.2.0):
//   - the skeleton (assigned, depends_on, member_of, collaborates_with, with owns, role and reports_to): who is
//     responsible for what, which team, what depends on what, who works with whom. Never standing (a world entry has
//     no standing kind), but ranked by its score in recall and fed to the overview and the evaluations like any entry;
//   - noise (about, same_circle): "X is about Y", a shared circle; ranked last, kept out of Pool;
//   - passing edges (waiting_on, blocked_by, allocated, serves): what holds now; weak only once stale, when last seen
//     more than staleDays ago.
//
// Up to beta.52 all ten were weak alike. Nothing is deleted from state; user-pinned, user-edited or user-confirmed
// entries are never weak.
var noisePredicates = map[string]bool{
	"about":       true,
	"same_circle": true,
}

var passingPredicates = map[string]bool{
	"allocated":  true,
	"blocked_by": true,
	"serves":     true,
	"waiting_on": true,
}

// staleDays is how long a passing edge stays strong after it was last seen.
const staleDays = 14

// nowFn is the clock IsWeakRelation reads a passing edge's age by (tests set it).
var nowFn = time.Now

// substantiveWorldTypes are world-facet types that carry durable project/ownership/decision value over transient status.
var substantiveWorldTypes = map[string]bool{
	"committed":  true,
	"decided":    true,
	"decides":    true,
	"decision":   true,
	"means":      true,
	"mentors":    true,
	"owns":       true,
	"reports_to": true,
	"role":       true,
	"term":       true,
}

func userConfirmedRight(e *entry.Entry) bool {
	for i := len(e.Verdicts) - 1; i >= 0; i-- {
		if e.Verdicts[i].By == "user" {
			return e.Verdicts[i].Mark == "right"
		}
	}
	return false
}

// resolveAsOf normalizes an explicit YYYY-MM-DD as-of day into (day, time.Time), falling back to nowFn() when empty or invalid.
func resolveAsOf(asOfDay string) (string, time.Time) {
	d := strings.TrimSpace(asOfDay)
	if len(d) > 10 {
		d = d[:10]
	}
	if len(d) == 10 {
		if t, err := time.Parse("2006-01-02", d); err == nil {
			return d, t
		}
	}
	now := nowFn()
	return now.Format("2006-01-02"), now
}

// IsWeakRelation says whether e is a low-value relation triple: a noise edge, or a passing edge not seen for
// staleDays (see noisePredicates). Weak triples are answered by memory.entries ranked last and kept out of Pool. The
// skeleton edges are never weak.
func IsWeakRelation(e *entry.Entry) bool {
	return IsWeakRelationAsOf(e, nowFn())
}

// IsWeakRelationAsOf evaluates IsWeakRelation against an explicit reference timestamp asOf.
func IsWeakRelationAsOf(e *entry.Entry, asOf time.Time) bool {
	if e == nil || e.Facet != entry.World || e.Predicate == "" {
		return false
	}
	p := strings.ToLower(strings.TrimSpace(e.Predicate))
	switch {
	case noisePredicates[p]:
	case passingPredicates[p]:
		last, err := time.Parse("2006-01-02", e.Last)
		if err == nil && asOf.Sub(last) <= staleDays*24*time.Hour {
			return false
		}
	default:
		return false
	}
	if e.Pinned || (e.User != nil && strings.TrimSpace(e.User.Text) != "") || userConfirmedRight(e) {
		return false
	}
	return true
}

// Pool says whether an entry is answered: live, settled or on its way (not one the user deleted, merged, retired or
// marked wrong), never a card's evaluation or inference about a person, never a low-value weak relation triple, and
// not life content when the user chose "work only". The same gate as enkeep_recall's, without its category look-up:
// grading by category is the hub's.
func Pool(st *store.State, e *entry.Entry) bool { return pool(st, e) && !IsWeakRelation(e) }

// Pageable is what memory.entries answers: the pool, and the weak relation triples too, ranked last (0.2.0-beta.52:
// the hub reads every page now, nwverse/persona#15170, so they no longer crowd the first thousand; the record is kept
// whole and recalled on demand).
func Pageable(st *store.State, e *entry.Entry) bool { return pool(st, e) }

func init() {
	// The cold tier counts, per entry it holds, whether the hub read would have withheld it (HubPageWith reports
	// them beside the hot ones): pageable, answerable, not active. Cold entries are never standing.
	store.ColdWithheld = func(st *store.State, e *entry.Entry) bool {
		if e == nil || !Pageable(st, e) || !idRe.MatchString(e.ID) || StatusInState(st, e) == "active" {
			return false
		}
		return strings.TrimSpace(recall.Line(e)) != ""
	}
}

func pool(st *store.State, e *entry.Entry) bool {
	if !e.Live() {
		return false
	}
	switch e.Status {
	case entry.Stable, entry.Shifting, entry.Candidate, entry.Dormant:
	default:
		if !e.Pinned {
			return false
		}
	}
	if e.Facet == entry.People && (e.Part == entry.PartUserEval || e.Part == entry.PartInferred || e.Inferred) {
		return false
	}
	if e.Domain == entry.Life && st.Onboarding != nil && st.Onboarding.Use == entry.Work {
		return false
	}
	return true
}

// Status maps the plugin's states to the protocol's: active is what the exits use today (stable, shifting, pinned,
// written by the user); candidate, dormant and retired as they are.
// Prefer StatusInState when a store.State is available so lazy serve-mode evidence is consulted in O(1).
func Status(e *entry.Entry) string {
	return StatusInState(nil, e)
}

// StatusInState is Status using lazy-aware State accessors (export.StableInState) so multi-row
// dehydrated Candidate entries preserve their active promotion under serve mode.
func StatusInState(st *store.State, e *entry.Entry) string {
	switch {
	case !e.Live() || e.Status == entry.Retired:
		return "retired"
	case e.Status == entry.Stable || e.Status == entry.Shifting || export.StableInState(st, e):
		return "active"
	case e.Status == entry.Dormant:
		return "dormant"
	}
	return "candidate"
}

const (
	recentCorrectionWindowDays = 7
	recentCorrectionMaxBonus   = 120
	recentCorrectionRankCap    = 945
	// recentLedgerCorrectionRankCap bounds boosted Tier 1 proposed ledger rules
	// strictly below default active (910), guardrail (935), and hard (945) ranks
	// while still outranking baseline Tier 1 proposed items (860..895).
	recentLedgerCorrectionRankCap = 905
)

// recentExplicitCorrectionRecall admits a fresh, directly quoted self-correction to the non-standing
// recall pool even when its lifecycle status is still candidate. It never promotes the entry to standing;
// the returned rank bonus decays linearly across the seven-day window.
func recentExplicitCorrectionRecall(st *store.State, e *entry.Entry, asOfDay string) (int, bool) {
	return recentExplicitCorrectionRecallResolved(st, e, asOfDay, false)
}

func recentExplicitCorrectionRecallResolved(st *store.State, e *entry.Entry, asOfDay string, asOfResolved bool) (int, bool) {
	if e == nil || !e.Live() || e.Status == entry.Dormant || e.Inferred ||
		entry.IsAssistantNote(e.Origin) || st.EntryEvidenceCount(e) == 0 {
		return 0, false
	}
	fastDay := st.EntryCorrectionDay(e)
	isCorrection := strings.EqualFold(strings.TrimSpace(e.Type), "correction")
	if !st.EntryIsCorrectionForCount(e) {
		return 0, false
	}
	if slices.ContainsFunc(e.Flags, func(f string) bool {
		return strings.EqualFold(strings.TrimSpace(f), entry.PermissionGrantOrRelax)
	}) {
		return 0, false
	}
	if !asOfResolved {
		asOfDay, _ = resolveAsOf(asOfDay)
	}
	if hasCand, maxDay, known := st.EntryMaxDirectOwnerQuoteDay(e); known {
		if !hasCand {
			return 0, false
		}
		if a, ok := entry.AgeDays(fastDay, asOfDay); !ok || a < 0 || a > recentCorrectionWindowDays {
			if a2, ok2 := entry.AgeDays(maxDay, asOfDay); !isCorrection || (maxDay != "" && ok2 && a2 > recentCorrectionWindowDays) {
				return 0, false
			}
		}
	}

	age := recentCorrectionWindowDays + 1
	consider := func(day string) {
		a, ok := entry.AgeDays(day, asOfDay)
		if !ok || a < 0 || a > recentCorrectionWindowDays {
			return
		}
		if a < age {
			age = a
		}
	}
	hasOwnerQuote := false
	for _, ev := range st.EntryEvidence(e) {
		if !isDirectOwnerQuoteRow(st, ev) {
			continue
		}
		hasOwnerQuote = true
		// Only qualifying owner-quote rows may establish correction freshness.
		if isCorrection {
			consider(ev.Day)
		}
	}
	if !hasOwnerQuote {
		return 0, false
	}
	if fastDay != "" {
		consider(fastDay)
	}
	if age > recentCorrectionWindowDays {
		return 0, false
	}
	// Run expensive Unicode regex polarity/script guards only after all O(1) eligibility
	// and 7-day owner-quote freshness checks pass.
	if entry.IsAdhocIncidentShell(e) || entry.IsAssistantReportingScript(e) ||
		entry.ClassifyEntryPermissionPolarity(e, "") == entry.PermissionGrantOrRelax {
		return 0, false
	}
	bonus := recentCorrectionMaxBonus * (recentCorrectionWindowDays - age) / recentCorrectionWindowDays
	return bonus, true
}

// recentLedgerCorrectionRecallBonus computes the decaying 7-day priority boost
// for a Tier 1 proposed ledger rule backed by a fresh direct owner-quoted
// correction, while enforcing the fail-closed Tier 0 safety floor across rule
// fields and every live backing entry.
//
// Performance: performs only O(1) freshness and owner-quote checks first and
// returns immediately when no backing entry has a fresh (0..7d) direct
// correction, avoiding Unicode regex polarity/shell scans on the common path.
func recentLedgerCorrectionRecallBonus(st *store.State, r entry.ResidentLedgerItem, asOfDay string, asOfResolved bool) (int, bool) {
	if st == nil || len(r.CoveredIDs) == 0 {
		return 0, false
	}
	if strings.EqualFold(strings.TrimSpace(r.Origin), "seed_hypothesis") {
		return 0, false
	}
	if strings.EqualFold(strings.TrimSpace(r.PermissionPolarity), entry.PermissionGrantOrRelax) {
		return 0, false
	}
	if !asOfResolved {
		asOfDay, _ = resolveAsOf(asOfDay)
	}

	// Pass 1 (O(1) only): collect live backing entries and check whether any
	// backing entry carries a fresh (0..7d) direct owner-quoted correction.
	type freshBacking struct {
		e   *entry.Entry
		age int
	}
	var liveBacking []*entry.Entry
	var freshCandidates []freshBacking
	seen := make(map[string]bool, len(r.CoveredIDs))
	for _, rawID := range r.CoveredIDs {
		id := baseLineageID(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		e := st.Entries[id]
		if e == nil || !e.Live() {
			continue
		}
		if slices.ContainsFunc(e.Flags, func(f string) bool {
			return strings.EqualFold(strings.TrimSpace(f), entry.PermissionGrantOrRelax)
		}) {
			return 0, false
		}
		liveBacking = append(liveBacking, e)
		if e.Status == entry.Dormant || e.Inferred || entry.IsAssistantNote(e.Origin) || st.EntryEvidenceCount(e) == 0 {
			continue
		}
		if !st.EntryIsCorrectionForCount(e) {
			continue
		}
		isCorr := strings.EqualFold(strings.TrimSpace(e.Type), "correction")
		age := recentCorrectionWindowDays + 1
		consider := func(day string) {
			a, ok := entry.AgeDays(day, asOfDay)
			if !ok || a < 0 || a > recentCorrectionWindowDays {
				return
			}
			if a < age {
				age = a
			}
		}
		for _, ev := range st.EntryEvidence(e) {
			if !isDirectOwnerQuoteRow(st, ev) {
				continue
			}
			// Only fresh (0..7d) direct owner-quoted correction evidence qualifies:
			// type=="correction" rows, or fast_hot entries carrying a fresh
			// direct_self_correction owner quote (durable fast_hot + stale/ordinary
			// quotes never earn the correction boost).
			if isCorr || (!ev.Reported && ev.Authority == entry.AuthDirectSelfCorrection) || st.SupervisorMarkedEvidence(e, ev) {
				consider(ev.Day)
			}
		}
		if age <= recentCorrectionWindowDays {
			freshCandidates = append(freshCandidates, freshBacking{e: e, age: age})
		}
	}
	if len(freshCandidates) == 0 {
		return 0, false
	}

	// Pass 2 (only when a fresh 0..7d direct correction exists): enforce the
	// full fail-closed Tier 0 safety floor across rule fields and every live
	// backing entry.
	for _, field := range []string{r.Text, r.CompactText, r.Exception, r.Situation} {
		if strings.TrimSpace(field) != "" && entry.ClassifyPermissionPolarity(field, "") == entry.PermissionGrantOrRelax {
			return 0, false
		}
	}
	rawText := r.EffectiveText()
	if entry.IsAdhocIncidentShellText(rawText) || entry.IsAssistantReportingScriptText(rawText) {
		return 0, false
	}
	for _, e := range liveBacking {
		if entry.ClassifyEntryPermissionPolarity(e, "") == entry.PermissionGrantOrRelax {
			return 0, false
		}
	}
	bestAge := recentCorrectionWindowDays + 1
	for _, fc := range freshCandidates {
		if entry.IsAdhocIncidentShell(fc.e) || entry.IsAssistantReportingScript(fc.e) {
			continue
		}
		if fc.age < bestAge {
			bestAge = fc.age
		}
	}
	if bestAge > recentCorrectionWindowDays {
		return 0, false
	}
	bonus := recentCorrectionMaxBonus * (recentCorrectionWindowDays - bestAge) / recentCorrectionWindowDays
	return bonus, true
}

// isDirectOwnerQuoteRow applies the shared owner-attribution guard to one evidence row.
// Historical backfill, blank quotes, unresolved or non-self speakers, mismatched roles,
// reported/inferred material, and automated sessions never qualify.
func isDirectOwnerQuoteRow(st *store.State, ev entry.Evidence) bool {
	if strings.EqualFold(strings.TrimSpace(ev.Era), entry.EraHistory) {
		return false
	}
	if strings.TrimSpace(ev.Quote) == "" && strings.TrimSpace(ev.QuoteRef) == "" {
		return false
	}
	if ev.Who != entry.WhoSelf {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(ev.Role), "other") {
		return false
	}
	hint := st.QuoteHint(ev.Ref)
	if entry.IsExcludedOwnerQuote(ev, hint, entry.ProfileDefault) {
		return false
	}
	if strings.TrimSpace(ev.Source) == entry.SrcAgent &&
		strings.Contains(strings.ToLower(strings.TrimSpace(ev.Ref)), "enkeep.ses_") {
		return entry.IsOwnerQuote(ev, hint, entry.ProfileDefault)
	}
	return true
}

// Rank orders entries by how much they matter (0 to 940; pinned 1000), not by how new they are:
//   - Active ops_runbook entries keep high on-demand recall rank (840–940) modulated by entry.OpsRunbookWeight
//     (45d demote 0.5x, 60d dormant 0.25x) so operational rules stay out of 4 KB standing yet recall reliably when
//     relevant and naturally decay when stale.
//   - Active genuinely user-owned entries keep rank >= 820; entity-anchored local rules >= 750.
//   - Weak relation triples rank last (<= 9).
//   - Standing entries receive their own ranks (999..989 down) in workStandingSet.
func Rank(e *entry.Entry) int {
	return RankAsOfInState(nil, e, nowFn().Format("2006-01-02"))
}

// RankInState evaluates Rank using lazy-aware State accessors.
func RankInState(st *store.State, e *entry.Entry) int {
	return RankAsOfInState(st, e, nowFn().Format("2006-01-02"))
}

// RankAsOf evaluates Rank with an explicit asOfDay (YYYY-MM-DD) for ops_runbook decay.
func RankAsOf(e *entry.Entry, asOfDay string) int {
	return RankAsOfInState(nil, e, asOfDay)
}

// RankAsOfInState evaluates RankAsOf using lazy-aware State accessors.
func RankAsOfInState(st *store.State, e *entry.Entry, asOfDay string) int {
	if e.Pinned {
		return 1000
	}
	active := StatusInState(st, e) == "active"
	return rankAsOfResolved(st, e, asOfDay, false, nowFn(), active, ledger.RecallTier1Enabled())
}

func rankAsOfResolved(st *store.State, e *entry.Entry, asOfDay string, asOfResolved bool, weakNow time.Time, active bool, recallTier1On bool) int {
	if e.Pinned {
		return 1000
	}
	if active && entry.IsOpsRunbookEntry(e) {
		base := 840 + min(100, st.EntryScore(e))
		today := asOfDay
		if !asOfResolved {
			today, _ = resolveAsOf(asOfDay)
		}
		w := entry.OpsRunbookWeightForKnown(e, today)
		return max(0, min(940, int(float64(base)*w)))
	}
	r := st.EntryScore(e) * 9
	weak := IsWeakRelationAsOf(e, weakNow)
	if weak {
		r = min(r, 9)
	} else if active && IsUserOwned(e) && entry.KindOf(e) != "" {
		r = max(r, 820)
	} else if active && entityAnchoredRule(e) {
		r = max(r, 750)
	} else if e.Facet == entry.World && e.Predicate != "" && entry.IsSkeletonPredicate(e.Predicate) && !IsUserOwned(e) {
		// Lower pure single-edge skeleton triples below entity-anchored rules and substantive facts
		// so decisions_query surfaces actionable rules first within Hub's 3,072 B truncation window.
		r = min(r, 450)
	}
	if recallTier1On && active && !weak {
		// Durable behavior-backed methodology and substantive world facts were
		// previously stranded in the weak-fact rank band. Keep them below ledger
		// rules but above transient status, skeleton, and filler entries.
		if r < 720 && stableWorkMethodRecall(e) {
			r = 720
		}
		if r < 620 && (substantiveWorldRecall(e) || substantivePersonaRecall(st, e)) {
			r = 620
		}
	}
	return max(0, min(891, r))
}

func isTransientWorkPersona(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(e.Domain), entry.Life) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(e.Type)) {
	case "current_work", "在做的事", "status", "wip", "temp", "temporary", "incident", "current_task":
		return true
	}
	return false
}

// substantivePersonaRecall grants durable, non-transient Persona facts the same
// 620 recall rank floor as substantiveWorldRecall so stable personal facts are
// not starved below Hub's Tier1MinRank threshold.
func substantivePersonaRecall(st *store.State, e *entry.Entry) bool {
	if e == nil || e.Facet != entry.Persona || e.Status != entry.Stable || !e.Live() {
		return false
	}
	if strings.TrimSpace(e.Text) == "" || entry.IsEphemeral(e) || st.EntryIsUntrustedAgentOnly(e) {
		return false
	}
	return !isTransientWorkPersona(e)
}

func stableRecallEntry(e *entry.Entry) bool {
	return e != nil && e.Status == entry.Stable && e.Live() &&
		strings.TrimSpace(e.Text) != "" && !entry.IsEphemeral(e)
}

func stableWorkMethodRecall(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	switch e.Facet {
	case entry.Interaction, entry.Workflow, entry.Judgement:
	default:
		return false
	}
	if e.Origin != entry.Behavior && !IsUserOwned(e) {
		return false
	}
	return stableRecallEntry(e)
}

func substantiveWorldRecall(e *entry.Entry) bool {
	if e == nil || e.Facet != entry.World || e.Status != entry.Stable || !e.Live() {
		return false
	}
	if e.Predicate != "" && entry.IsSkeletonPredicate(e.Predicate) && !IsUserOwned(e) {
		return false
	}
	typ := strings.ToLower(strings.TrimSpace(e.Type))
	pred := strings.ToLower(strings.TrimSpace(e.Predicate))
	qualifies := substantiveWorldTypes[typ] || substantiveWorldTypes[pred] || typ == "evaluation" || pred == "evaluation" ||
		(e.Origin == entry.Behavior &&
			(strings.TrimSpace(e.Object) != "" || strings.TrimSpace(e.Impact.Object) != ""))
	if !qualifies {
		return false
	}
	return strings.TrimSpace(e.Text) != "" && !entry.IsEphemeral(e)
}

// entityAnchoredRule says whether e is a rule or decision explicitly anchored to a person, project, machine or tool
// (non-global scope, impact.object, or object), so it stays out of global standing while ranking high in recall.
func entityAnchoredRule(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	switch e.Facet {
	case entry.Interaction, entry.Tools, entry.Judgement, entry.Workflow:
	default:
		return false
	}
	if strings.TrimSpace(e.Impact.Object) != "" || strings.TrimSpace(e.Object) != "" {
		return true
	}
	for _, sc := range e.Scopes {
		if sc.Kind != entry.ScopeGlobal && strings.TrimSpace(sc.Name) != "" {
			return true
		}
	}
	return false
}

// LegacyRank is Rank before 0.2.0-beta.52 (facet, grain and count, ties broken by the newest), kept for the hard
// evaluation's baseline arm (hardeval): the order memory.entries answered in up to beta.49.
func LegacyRank(e *entry.Entry) int {
	return LegacyRankInState(nil, e)
}

// LegacyRankInState evaluates LegacyRank using lazy-aware State accessors.
func LegacyRankInState(st *store.State, e *entry.Entry) int {
	if e.Pinned {
		return 1000
	}
	var score int
	switch e.Facet {
	case entry.Interaction, entry.Judgement, entry.Workflow, entry.Tools, entry.Persona:
		score = 400
	case entry.People:
		score = 200
	default:
		typ := strings.ToLower(strings.TrimSpace(e.Type))
		pred := strings.ToLower(strings.TrimSpace(e.Predicate))
		switch {
		case substantiveWorldTypes[typ] || substantiveWorldTypes[pred]:
			score = 220
		case typ == "status":
			score = 80
		default:
			score = 180
		}
	}
	switch e.Grain {
	case entry.Abstract:
		score += 160
	case entry.Class:
		score += 100
	default:
		if slices.Contains(e.Flags, "durable") {
			score += 60
		}
	}
	if (e.Origin != entry.Behavior && e.Origin != "" && e.Origin != entry.Seed) ||
		(e.User != nil && strings.TrimSpace(e.User.Text) != "") ||
		userConfirmedRight(e) {
		score += 120
	}
	score += min(120, max(0, e.Count)*max(1, len(e.Kinds))*12)
	switch StatusInState(st, e) {
	case "dormant":
		score /= 2
	case "candidate":
		score = score * 3 / 4
	}
	return max(0, min(999, score))
}

// Tagged says whether the entry's categories and space were decided by the tagging rules: its own mark, or, for a
// class or an abstract entry, every member's.
func Tagged(st *store.State, e *entry.Entry) bool { return tagged(st, e, 0) }

func tagged(st *store.State, e *entry.Entry, depth int) bool {
	if len(e.Members) == 0 || depth > 2 {
		return e.Tagged
	}
	if depth == 0 {
		if resolved, allTagged, hasSummary := st.EntryMemberSummaryTaggedMeta(e); hasSummary {
			if resolved > 0 {
				return allTagged
			}
			return e.Tagged
		}
	}
	n := 0
	for _, id := range e.Members {
		m := st.Entries[id]
		if m == nil {
			continue
		}
		if !tagged(st, m, depth+1) {
			return false
		}
		n++
	}
	return n > 0 || e.Tagged
}

// Tags are the categories and the source space an entry is answered with, and whether they were decided now rather
// than when it was read. An entry tagged by the 0.2.0-beta.40 rules (Tagged) keeps its own. One read before them is
// tagged here by the same rules on what it carries (curate.CategoriesOf): its old model label, the money words of its
// text and quotes when it has no label, the identity-paper and legal words; a class or an abstract entry also takes
// every member's categories and, without a space of its own, the first member's space. The state is not changed
// (memory.entries is read-only). Space: before 0.2.0-beta.40 no unit carried its space, so such an entry is answered
// from the main space unless it or a member says otherwise; what it is about still tags it (a health matter is
// health wherever it was said), and the hub never carries a sensitive entry outside its track.
const maxBackfillTagsCache = 65536

type cachedTagResult struct {
	cats  []string
	space string
}

// backfillTagsCache caches Tags(st, e) backfill regex results for untagged entries (Tagged == false)
// within one immutable large snapshot *store.State (len(st.Entries) > smallStateFingerprintMax).
// Cleared by ClearPagePoolCache() and replaced automatically on snapshot switch.
var backfillTagsCache struct {
	mu        sync.RWMutex
	gen       uint64
	st        *store.State
	vals      map[*entry.Entry]cachedTagResult
	catIntern map[string][]string
	strIntern map[string]string
}

var (
	backfillTagsHits   atomic.Int64
	backfillTagsMisses atomic.Int64
)

// Tags returns e's categories and origin space, falling back to Payload-First
// classification cached per immutable snapshot. Callers MUST treat the returned
// cats slice as read-only because cached snapshots may return an interned
// immutable slice shared across entries.
func Tags(st *store.State, e *entry.Entry) (cats []string, space string, backfilled bool) {
	if Tagged(st, e) {
		return e.Cats(), e.OriginSpace, false
	}
	if st != nil && len(st.Entries) > smallStateFingerprintMax {
		backfillTagsCache.mu.RLock()
		gen := backfillTagsCache.gen
		if backfillTagsCache.st == st {
			if res, ok := backfillTagsCache.vals[e]; ok {
				backfillTagsCache.mu.RUnlock()
				backfillTagsHits.Add(1)
				return res.cats, res.space, true
			}
		}
		backfillTagsCache.mu.RUnlock()

		backfillTagsMisses.Add(1)
		cats, space = backfill(st, e, 0)
		if len(cats) > 0 {
			cats = cats[:len(cats):len(cats)]
		}
		backfillTagsCache.mu.Lock()
		if backfillTagsCache.gen == gen {
			if backfillTagsCache.st != st {
				backfillTagsCache.st = st
				backfillTagsCache.vals = make(map[*entry.Entry]cachedTagResult, 256)
				backfillTagsCache.catIntern = make(map[string][]string, 16)
				backfillTagsCache.strIntern = make(map[string]string, 16)
			}
			if len(backfillTagsCache.vals) < maxBackfillTagsCache {
				if space != "" {
					if s, ok := backfillTagsCache.strIntern[space]; ok {
						space = s
					} else {
						cp := strings.Clone(space)
						backfillTagsCache.strIntern[cp] = cp
						space = cp
					}
				}
				if len(cats) > 0 {
					key := lengthPrefixedStringsKey(cats)
					if existing, ok := backfillTagsCache.catIntern[key]; ok {
						cats = existing
					} else {
						cp := make([]string, len(cats))
						for i, c := range cats {
							if s, ok := backfillTagsCache.strIntern[c]; ok {
								cp[i] = s
							} else {
								sc := strings.Clone(c)
								backfillTagsCache.strIntern[sc] = sc
								cp[i] = sc
							}
						}
						cp = cp[:len(cp):len(cp)]
						backfillTagsCache.catIntern[key] = cp
						cats = cp
					}
				}
				backfillTagsCache.vals[e] = cachedTagResult{cats: cats, space: space}
			}
		}
		backfillTagsCache.mu.Unlock()
		return cats, space, true
	}
	cats, space = backfill(st, e, 0)
	if len(cats) > 0 {
		cats = cats[:len(cats):len(cats)]
	}
	return cats, space, true
}

func lengthPrefixedStringsKey(ss []string) string {
	var b strings.Builder
	total := 0
	for _, s := range ss {
		total += len(s) + 4
	}
	b.Grow(total)
	for _, s := range ss {
		b.WriteString(strconv.Itoa(len(s)))
		b.WriteByte(':')
		b.WriteString(s)
		b.WriteByte(';')
	}
	return b.String()
}

// backfill classifies untagged legacy entries strictly by Payload-First:
//   - NEVER scans raw Evidence quotes (ev.Quote), only the entry's own PayloadTexts().
//   - Work-methodology facets (interaction, tools, workflow, judgement) do NOT inherit OriginSpace or member
//     conversation-topic sensitivity unless their own payload discloses personal privacy or was explicitly tagged ByUser.
func backfill(st *store.State, e *entry.Entry, depth int) ([]string, string) {
	if entry.IsGuardrailExempt(e) && entry.CanExemptGuardrail(e) {
		var cats []string
		for _, c := range e.Categories {
			if c.By != entry.ByUser {
				continue
			}
			if cn := entry.CategoryOf(c.Name); cn != "" && !slices.Contains(cats, cn) && !slices.Contains(e.CatsRemoved, cn) {
				cats = append(cats, cn)
			}
		}
		return cats, ""
	}
	workMethod := entry.IsWorkMethodFacet(e.Facet)
	var cats []string
	space := ""
	if !workMethod {
		space = e.OriginSpace
	}
	add := func(list []string) {
		for _, c := range list {
			if c != "" && !slices.Contains(cats, c) && !slices.Contains(e.CatsRemoved, c) {
				cats = append(cats, c)
			}
		}
	}
	// Preserve explicit user-authored categories and Payload-First supported categories.
	ownPayload := entry.PayloadCategories(e.Facet, e.PayloadTexts()...)
	add(ownPayload)
	for _, c := range e.Categories {
		cn := entry.CategoryOf(c.Name)
		if cn == "" {
			continue
		}
		if c.By == entry.ByUser || (!workMethod && (c.By == entry.BySpaceDefault || slices.Contains(ownPayload, cn))) {
			add([]string{cn})
		}
	}
	if !workMethod {
		if cn := entry.CategoryOf(e.Sensitive); cn != "" && slices.Contains(ownPayload, cn) {
			add([]string{cn})
		}
	}
	if !workMethod && depth < 2 {
		if ms := func() *entry.MemberSummary {
			if depth == 0 {
				return st.MemberSummaryOf(e)
			}
			return nil
		}(); ms != nil {
			add(ms.BackfillCats)
			if space == "" {
				space = ms.BackfillSpace
			}
		} else {
			for _, id := range e.Members {
				m := st.Entries[id]
				if m == nil {
					continue
				}
				var mc []string
				var ms string
				if Tagged(st, m) {
					mc, ms = m.Cats(), m.OriginSpace
				} else {
					mc, ms = backfill(st, m, depth+1)
				}
				add(mc)
				if space == "" {
					space = ms
				}
			}
		}
	}
	if !workMethod {
		for _, c := range entry.SpaceDefaults(space) {
			add([]string{c})
		}
	}
	return cats, space
}

const maxProjectMatchMemo = 4096

// sharedPageRenderIndex holds immutable, read-only per-snapshot lookup indexes
// attached to one poolBase so paginated memory.entries reads share project slug
// resolution, bounded compound-match memoization, 1-hop skeleton graph lookup, and
// fallback type rename maps across pages without per-page full-state scans or global
// uncollected maps. It is collected automatically when the owning poolBase is replaced or cleared.
type sharedPageRenderIndex struct {
	recallTier1 bool

	regOnce  sync.Once
	regIdx   *projectSlugIndex
	matchMu  sync.RWMutex
	matchMem map[string]projectMatchResult

	skelOnce sync.Once
	skel     *recall.SkeletonLookup

	renameOnce  sync.Once
	typeRenames map[entry.Facet]map[string]string
}

func (idx *sharedPageRenderIndex) projectIndex(st *store.State) *projectSlugIndex {
	idx.regOnce.Do(func() {
		idx.regIdx = registeredProjectIndex(st)
	})
	return idx.regIdx
}

func (idx *sharedPageRenderIndex) matchProjectSlug(st *store.State, raw string) string {
	return idx.matchProjectSlugResult(st, raw).canonical
}

func (idx *sharedPageRenderIndex) matchProjectSlugResult(st *store.State, raw string) projectMatchResult {
	pidx := idx.projectIndex(st)
	if pidx == nil || pidx.empty() || raw == "" {
		return projectMatchResult{}
	}
	idx.matchMu.RLock()
	full := false
	if idx.matchMem != nil {
		if got, ok := idx.matchMem[raw]; ok {
			idx.matchMu.RUnlock()
			return got
		}
		full = len(idx.matchMem) >= maxProjectMatchMemo
	}
	idx.matchMu.RUnlock()

	got := matchRegisteredProjectSlugResult(raw, pidx)
	if full {
		return got
	}

	idx.matchMu.Lock()
	if idx.matchMem == nil {
		idx.matchMem = make(map[string]projectMatchResult, 32)
	}
	if len(idx.matchMem) < maxProjectMatchMemo {
		idx.matchMem[raw] = got
	}
	idx.matchMu.Unlock()
	return got
}

func (idx *sharedPageRenderIndex) skeletonNeighbors(st *store.State, entityNames []string, limit int) []string {
	idx.skelOnce.Do(func() {
		idx.skel = recall.NewSkeletonLookup(st)
	})
	return idx.skel.Neighbors(entityNames, limit)
}

func (idx *sharedPageRenderIndex) typeRenameMap(st *store.State, facet entry.Facet) map[string]string {
	idx.renameOnce.Do(func() {
		if st == nil || len(st.Types) == 0 {
			return
		}
		m := make(map[entry.Facet]map[string]string, len(st.Types))
		for f, defs := range st.Types {
			m[f] = store.BuildFacetTypeRenameMap(defs)
		}
		idx.typeRenames = m
	})
	return idx.typeRenames[facet]
}

// pageRenderCtx memoizes snapshot-invariant lookups lazily within a single page render call
// (or delegates to the poolBase's shared immutable index for large snapshots) so hot
// pagination never repeats per-page registry, graph, or type-rename scans.
type pageRenderCtx struct {
	shared          *sharedPageRenderIndex
	regLoaded       bool
	regIdx          *projectSlugIndex
	matchMem        map[string]projectMatchResult
	skelDone        bool
	skel            *recall.SkeletonLookup
	recallTier1Done bool
	recallTier1     bool
	typeRenames     map[entry.Facet]map[string]string
	spaceDomains    map[string]string
}

func newPageRenderCtx(base *poolBase) pageRenderCtx {
	if base != nil && base.renderIdx != nil {
		return pageRenderCtx{shared: base.renderIdx}
	}
	return pageRenderCtx{}
}

func (rc *pageRenderCtx) groupOf(st *store.State, e *entry.Entry) string {
	if e == nil {
		return ""
	}
	if rc == nil || st == nil || st.HasTypeRenameCache() {
		return GroupOf(st, e)
	}
	name := strings.TrimSpace(e.Type)
	if name == "" {
		return ""
	}
	var resolved map[string]string
	if rc.shared != nil {
		resolved = rc.shared.typeRenameMap(st, e.Facet)
	} else {
		if rc.typeRenames == nil {
			rc.typeRenames = make(map[entry.Facet]map[string]string, len(st.Types))
		}
		var cached bool
		resolved, cached = rc.typeRenames[e.Facet]
		if !cached {
			resolved = store.BuildFacetTypeRenameMap(st.Types[e.Facet])
			rc.typeRenames[e.Facet] = resolved
		}
	}
	q := norm.Q(name)
	if resolved != nil {
		if target, hit := resolved[q]; hit {
			q = target
		}
	}
	return string(e.Facet) + ":" + q
}

func (rc *pageRenderCtx) recallTier1Enabled() bool {
	if rc == nil {
		return ledger.RecallTier1Enabled()
	}
	if rc.shared != nil {
		return rc.shared.recallTier1
	}
	if !rc.recallTier1Done {
		rc.recallTier1 = ledger.RecallTier1Enabled()
		rc.recallTier1Done = true
	}
	return rc.recallTier1
}

func (rc *pageRenderCtx) projectIndex(st *store.State) *projectSlugIndex {
	if rc == nil {
		return registeredProjectIndex(st)
	}
	if rc.shared != nil {
		return rc.shared.projectIndex(st)
	}
	if !rc.regLoaded {
		rc.regIdx = registeredProjectIndex(st)
		rc.regLoaded = true
	}
	return rc.regIdx
}

func (rc *pageRenderCtx) matchProjectSlug(st *store.State, raw string) string {
	return rc.matchProjectSlugResult(st, raw).canonical
}

func (rc *pageRenderCtx) matchProjectSlugResult(st *store.State, raw string) projectMatchResult {
	if raw == "" {
		return projectMatchResult{}
	}
	if rc == nil {
		return matchRegisteredProjectSlugResult(raw, registeredProjectIndex(st))
	}
	if rc.shared != nil {
		return rc.shared.matchProjectSlugResult(st, raw)
	}
	pidx := rc.projectIndex(st)
	if pidx == nil || pidx.empty() {
		return projectMatchResult{}
	}
	if rc.matchMem != nil {
		if got, ok := rc.matchMem[raw]; ok {
			return got
		}
	}
	got := matchRegisteredProjectSlugResult(raw, pidx)
	if len(rc.matchMem) >= maxProjectMatchMemo {
		return got
	}
	if rc.matchMem == nil {
		rc.matchMem = make(map[string]projectMatchResult, 32)
	}
	rc.matchMem[raw] = got
	return got
}

func (rc *pageRenderCtx) skeletonNeighbors(st *store.State, entityNames []string, limit int) []string {
	if rc == nil {
		return recall.SkeletonNeighbors(st, entityNames, limit)
	}
	if rc.shared != nil {
		return rc.shared.skeletonNeighbors(st, entityNames, limit)
	}
	if !rc.skelDone {
		rc.skel = recall.NewSkeletonLookup(st)
		rc.skelDone = true
	}
	return rc.skel.Neighbors(entityNames, limit)
}

// Subjects are the names whose mention brings the entry in: the person of a card, its object, the person or project
// its impact is for, its scopes' names (plus "scope:project:<slug>" markers for ScopeProject, preserving bare names),
// skeleton endpoints, occasion words, and 1-hop skeleton neighbors (up to MaxSubjects, reserving 1 slot for
// scope:project:<slug> via collectBoundedSubjects).
func Subjects(st *store.State, e *entry.Entry) []string {
	return subjectsWithCtx(st, e, true, nil)
}

// BaseSubjects returns e's canonical subjects without opt-in recall enrichment
// (scenario flags and deep behavior/world identifier extraction). Standing
// projections and persisted overview patterns use this so enabling recall
// enrichment cannot alter standing wire bytes or crowd out project scope markers.
func BaseSubjects(st *store.State, e *entry.Entry) []string {
	return subjectsWithCtx(st, e, false, nil)
}

// subjects is the shared projection. allowRecallEnrichment is false for a
// permanent-standing wire entry so the opt-in recall identifier extraction
// cannot change the standing set's bytes.
func subjects(st *store.State, e *entry.Entry, allowRecallEnrichment bool) []string {
	return subjectsWithCtx(st, e, allowRecallEnrichment, nil)
}

func entryHasInferredProjectCandidate(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	hasCandidate := strings.TrimSpace(e.Object) != "" || strings.TrimSpace(e.Impact.Object) != "" ||
		(e.Facet == entry.World && (strings.TrimSpace(e.Subject) != "" || strings.TrimSpace(e.Target) != ""))
	for _, sc := range e.Scopes {
		if sc.Kind == entry.ScopeGlobal || (sc.Kind == entry.ScopeProject && strings.EqualFold(stripLedgerScopePrefixes(sc.Name), entry.ScopeGlobal)) {
			return false
		}
		if sc.Kind == entry.ScopeProject && NormalizeProjectSlug(sc.Name) != "" {
			return false
		}
		if (sc.Kind == entry.ScopeObject || sc.Kind == entry.ScopeRuntime) && strings.TrimSpace(sc.Name) != "" {
			hasCandidate = true
		}
	}
	return hasCandidate
}

func entryHasExplicitGlobalClaims(st *store.State, e *entry.Entry) bool {
	if e == nil || e.Claims == nil || len(e.Claims.G) == 0 {
		return false
	}
	if e.Claims.Seen == entry.ClaimsSeenRejected || e.Claims.V < 1 || e.Claims.V > entry.ClaimsVersion {
		return false
	}
	hasGlobal := false
	for _, g := range e.Claims.G {
		for _, sc := range g.K.Sc {
			if sc.K == entry.ScopeGlobal && !settle.ClaimGroupLegacyDefaultGlobal(g) {
				hasGlobal = true
			}
			if sc.K == entry.ScopeProject && NormalizeProjectSlug(sc.N) != "" {
				return false
			}
		}
	}
	if !hasGlobal {
		return false
	}
	ok, _ := st.ClaimsReadable(e, e.Claims)
	return ok
}

func stripInferredProjectScopesIfUniversalWhere(st *store.State, it item, ent Entry, renderCtx *pageRenderCtx) Entry {
	if it.e == nil || ent.Where == nil || ent.Where.Mode != settle.WireModeAny || len(ent.Where.Places) > 0 {
		return ent
	}
	if !entryHasInferredProjectCandidate(it.e) {
		return ent
	}
	hasMarker := false
	for _, s := range ent.Subjects {
		if hasProjectScopePrefix(s) {
			hasMarker = true
			break
		}
	}
	if !hasMarker {
		return ent
	}
	ent.Subjects = subjectsWithCtxOpts(st, it.e, !it.standing, renderCtx, true, false)
	return ent
}

func subjectsWithCtx(st *store.State, e *entry.Entry, allowRecallEnrichment bool, renderCtx *pageRenderCtx) []string {
	return subjectsWithCtxOpts(st, e, allowRecallEnrichment, renderCtx, true, true)
}

func subjectsWithCtxOpts(st *store.State, e *entry.Entry, allowRecallEnrichment bool, renderCtx *pageRenderCtx, includeProjectScopes bool, allowInferredProjectScope bool) []string {
	var regular []string
	var projectScopeTags []string
	var entityNames []string
	hasNamedProjectScope := false
	hasGlobalScope := false
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len(regular) >= MaxSubjects || slices.Contains(regular, s) {
			return
		}
		regular = append(regular, clipUTF8Bytes(s, MaxSubject))
	}
	addEntity := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if strings.HasPrefix(s, "person:") && st != nil {
			if k := st.Contacts[s]; k != nil && k.Manual != "removed" && k.Name != "" {
				s = k.Name
			} else {
				s = strings.TrimPrefix(s, "person:")
			}
		} else {
			for _, p := range []string{"project:", "system:", "object:"} {
				s = strings.TrimPrefix(s, p)
			}
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		add(s)
		if !slices.Contains(entityNames, s) {
			entityNames = append(entityNames, s)
		}
	}
	if st != nil && e.Person != "" {
		if k := st.Contacts[e.Person]; k != nil && k.Manual != "removed" {
			addEntity(k.Name)
			for _, alias := range k.Aliases {
				add(alias)
			}
		}
	}
	addEntity(e.Object)
	// The person or project a rule is for (impact.object: rules hang on entities): mentioning
	// them brings the rule in. A kind of task named there is a short phrase too and does no harm.
	if o := strings.TrimSpace(e.Impact.Object); utf8.RuneCountInString(o) <= 24 {
		addEntity(o)
	}
	var projIdx *projectSlugIndex
	var regLoaded bool
	getProjIndex := func() *projectSlugIndex {
		if !regLoaded {
			regLoaded = true
			if st != nil {
				projIdx = renderCtx.projectIndex(st)
			}
		}
		return projIdx
	}
	var deferredScopeObjects []string
	scopeObjCount := 0
	for _, sc := range e.Scopes {
		if sc.Kind == entry.ScopeGlobal || (sc.Kind == entry.ScopeProject && strings.EqualFold(stripLedgerScopePrefixes(sc.Name), entry.ScopeGlobal)) {
			hasGlobalScope = true
			continue
		}
		if sc.Kind == entry.ScopeObject {
			scopeObjCount++
			if scopeObjCount > 8 {
				deferredScopeObjects = append(deferredScopeObjects, sc.Name)
				continue
			}
		}
		addEntity(sc.Name)
		if includeProjectScopes && sc.Kind == entry.ScopeProject {
			if canonical := canonicalRegisteredProjectSlug(sc.Name, getProjIndex()); canonical != "" {
				if ps := ProjectScopeSubject(canonical); ps != "" {
					if !slices.Contains(projectScopeTags, ps) {
						projectScopeTags = append(projectScopeTags, ps)
					}
					hasNamedProjectScope = true
				}
			}
		}
	}
	if includeProjectScopes && allowInferredProjectScope && !hasNamedProjectScope && !hasGlobalScope && st != nil {
		// An object, runtime, or world entity reference inherits a project-scope marker only when
		// all candidate fields together resolve to a single canonical registered project without
		// ambiguity and the entry does not declare explicit global claims. Unknown words, generic
		// terms, non-boundary substrings, multi-project intersections, and ambiguous candidates
		// fail closed across the entire field set.
		pidx := getProjIndex()
		if pidx != nil && !pidx.empty() {
			var matchedCanonical string
			ambiguous := false
			visit := func(raw string) bool {
				if strings.TrimSpace(raw) == "" {
					return true
				}
				var res projectMatchResult
				if renderCtx != nil {
					res = renderCtx.matchProjectSlugResult(st, raw)
				} else {
					res = matchRegisteredProjectSlugResult(raw, pidx)
				}
				if res.ambiguous {
					ambiguous = true
					return false
				}
				if res.canonical == "" {
					return true
				}
				if matchedCanonical == "" {
					matchedCanonical = res.canonical
				} else if matchedCanonical != res.canonical {
					ambiguous = true
					return false
				}
				return true
			}
			for _, sc := range e.Scopes {
				if sc.Kind == entry.ScopeObject || sc.Kind == entry.ScopeRuntime {
					if !visit(sc.Name) {
						break
					}
				}
			}
			if !ambiguous && visit(e.Object) && visit(e.Impact.Object) && e.Facet == entry.World {
				if visit(e.Subject) {
					visit(e.Target)
				}
			}
			if !ambiguous && matchedCanonical != "" && !entryHasExplicitGlobalClaims(st, e) {
				if ps := ProjectScopeSubject(matchedCanonical); ps != "" && !slices.Contains(projectScopeTags, ps) {
					projectScopeTags = append(projectScopeTags, ps)
				}
			}
		}
	}
	if e.Facet == entry.World && entry.IsSkeletonPredicate(e.Predicate) {
		addEntity(e.Subject)
		addEntity(e.Target)
	}
	// The occasion a rule is for (0.2.6): decisions_query matches its tag's words as substrings of the text, the
	// subjects, the facet and the categories, so "派活" or "汇报" in a tag brings the rules for that moment in.
	if entry.KindOf(e) == entry.KindRules || e.Facet == entry.Workflow {
		for _, w := range momentWords[e.Impact.Moment] {
			add(w)
		}
		if g := renderCtx.groupOf(st, e); g != "" && !genericTypes[e.Type] {
			add(strings.TrimPrefix(g, string(e.Facet)+":"))
		}
	}
	// Structured scenario flags extend the few impact moments to the full closed
	// set for non-standing recall, including Workflow and Judgement entries that
	// carry no Impact.Moment. Standing projections never enter this path.
	recallTier1 := renderCtx.recallTier1Enabled()
	var trackTags []string
	if allowRecallEnrichment && recallTier1 {
		for _, w := range entry.ScenarioSubjects(entry.EntryScenarioTags(e.Flags)) {
			add(w)
		}
		originSpace := validSpace(e.OriginSpace)
		if originSpace != "" {
			add(SpaceSubjectPrefix + originSpace)
		}
		var spaceDomains map[string]string
		if renderCtx != nil {
			spaceDomains = renderCtx.spaceDomains
		}
		if strings.EqualFold(strings.TrimSpace(e.Domain), entry.Life) || isLifeSpace(originSpace, spaceDomains) {
			add("life")
			add("生活")
			add("个人")
		}
		if e.Facet == entry.Persona || e.Facet == entry.People {
			for _, w := range personaPeopleTypeSynonyms(e.Type) {
				add(w)
			}
			if e.Facet == entry.Persona && !strings.EqualFold(strings.TrimSpace(e.Domain), entry.Work) && !isWorkPersonaType(e.Type) {
				add("个人")
				add("关于我")
			}
		}
		if tr := entryTrackTagWithSpaces(e, originSpace, len(projectScopeTags) > 0, spaceDomains); tr != "" {
			trackTags = append(trackTags, tr)
		}
	}
	for _, objName := range deferredScopeObjects {
		addEntity(objName)
	}
	// Enrich user-owned rules, env_procedure / ops_runbook entries, and open project decisions with concrete
	// tool/host/command identifiers and occasion cues so non-standing items stay
	// 100% reachable via Hub decisions_query(tag).
	// Check the O(1) substantiveWorldTypes map before calling regex-backed entry.IsEphemeral(e).
	isOpenDecision := e.Facet == entry.World && e.ValidTo == "" &&
		substantiveWorldTypes[strings.ToLower(strings.TrimSpace(e.Type))] && !entry.IsEphemeral(e)
	if isOpenDecision {
		addEntity(e.Subject)
		addEntity(e.Target)
	}
	opsRunbookChecked := false
	isOpsRunbook := false
	checkOpsRunbook := func() bool {
		if !opsRunbookChecked {
			isOpsRunbook = entry.IsOpsRunbookEntry(e)
			opsRunbookChecked = true
		}
		return isOpsRunbook
	}
	if len(regular) < MaxSubjects {
		deepRecallSubjects := allowRecallEnrichment && recallTier1 &&
			(stableWorkMethodRecall(e) || substantiveWorldRecall(e) || substantivePersonaRecall(st, e))
		needEnrich := isOpenDecision || deepRecallSubjects ||
			(IsUserOwned(e) && (entry.KindOf(e) != "" || e.Facet == entry.Tools)) ||
			e.EffectiveMemoryClass() == entry.ClassEnvProcedure ||
			checkOpsRunbook()
		if needEnrich {
			pitfall, fix := st.EntryPitfallFix(e)
			body := recall.Head(e) + " " + e.Exception + " " + e.Object + " " + pitfall + " " + fix
			if deepRecallSubjects {
				// Stable behavior and substantive world entries often carry their
				// strongest retrieval identifiers in the concrete action/situation
				// fields rather than in Object or Impact.Object alone.
				body += " " + e.Situation + " " + e.Choice + " " + st.EntryImpactAction(e) + " " + e.Impact.Object
			}
			enrichUserOwnedSubjects(body, add)
		}
	}
	// 1-hop skeleton neighbors: for entity-anchored rules and ops_runbooks, attach up to 4
	// structural 1-hop neighbor names from the entity graph so querying a related project/person/repo surfaces the rule.
	if st != nil && (st.Graph != nil || st.HasGraphSkeleton()) && len(entityNames) > 0 && len(regular) < MaxSubjects &&
		(entityAnchoredRule(e) || (e.Facet == entry.World && entry.IsSkeletonPredicate(e.Predicate)) || checkOpsRunbook()) {
		for _, nb := range renderCtx.skeletonNeighbors(st, entityNames, 4) {
			add(nb)
		}
	}
	return collectBoundedSubjects(regular, projectScopeTags, trackTags)
}

var (
	uoIdentStop = map[string]bool{
		"the": true, "and": true, "for": true, "not": true, "all": true, "true": true, "false": true,
		"ttl": true, "api": true, "cli": true, "url": true, "pdf": true, "json": true, "md": true,
	}
	uoOccasions = []struct {
		cues []string
		tags []string
	}{
		{cues: []string{"派活", "派发", "派 Agent", "安排 Agent", "主管", "task_plan", "agent_start", "agent_send", "conversation_send"}, tags: []string{"派活", "dispatch"}},
		{cues: []string{"汇报", "交付", "结论", "摘要", "进展", "耗时", "时间戳"}, tags: []string{"汇报", "report"}},
		{cues: []string{"提问", "追问", "请示", "确认", "待定", "选项", "大白话", "授权卡", "卡片"}, tags: []string{"提问", "ask"}},
		{cues: []string{"开工", "执行", "Plan Mode", "大纲", "框架", "方案"}, tags: []string{"开工", "task"}},
		{cues: []string{"验收", "核实", "核对", "源头", "门禁", "测试", "编译"}, tags: []string{"验收", "门禁"}},
		{cues: []string{"排期", "估时间", "工期", "估计交付"}, tags: []string{"排期", "估时间"}},
		{cues: []string{"密钥", "凭据", "token", "密码管理器", "password manager", "secret_env"}, tags: []string{"密钥", "凭据"}},
		{cues: []string{"配置", "升级", "回滚", "镜像", "备份"}, tags: []string{"配置", "升级"}},
		{cues: []string{"待办", "todo_complete", "STATE.md"}, tags: []string{"待办"}},
		{cues: []string{"飞书", "云文档", "多维表格"}, tags: []string{"飞书"}},
		{cues: []string{"评审", "质疑", "分歧", "独立判断"}, tags: []string{"评审", "review"}},
	}
	uoOccasionsLower = func() []struct {
		cues []string
		tags []string
	} {
		out := make([]struct {
			cues []string
			tags []string
		}, len(uoOccasions))
		for i, r := range uoOccasions {
			cues := make([]string, len(r.cues))
			for j, c := range r.cues {
				cues[j] = strings.ToLower(c)
			}
			out[i] = struct {
				cues []string
				tags []string
			}{cues: cues, tags: r.tags}
		}
		return out
	}()
)

func isUOIdentStart(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func isUOIdentCont(b byte) bool {
	return isUOIdentStart(b) || b == '_' || b == '.' || b == '-'
}

func isUOStopWordFold(s string) bool {
	if len(s) > 5 {
		return false
	}
	var buf [5]byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		buf[i] = c
	}
	return uoIdentStop[string(buf[:len(s)])]
}

func enrichUserOwnedSubjects(body string, add func(string)) {
	n := len(body)
	for i := 0; i < n; {
		if !isUOIdentStart(body[i]) {
			i++
			continue
		}
		j := i + 1
		for j < n && isUOIdentCont(body[j]) {
			j++
		}
		if j-i >= 3 {
			m := strings.Trim(body[i:j], ".-_")
			if len(m) >= 3 && !isUOStopWordFold(m) {
				hasLetter := false
				for k := 0; k < len(m); k++ {
					c := m[k]
					if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
						hasLetter = true
						break
					}
				}
				if hasLetter {
					add(m)
				}
			}
		}
		i = j
	}
	lowBody := body
	for i := 0; i < len(body); i++ {
		c := body[i]
		if (c >= 'A' && c <= 'Z') ||
			(c == 0xc4 && i+1 < len(body) && body[i+1] == 0xb0) || // U+0130 'İ' -> 'i'
			(c == 0xe2 && i+2 < len(body) && body[i+1] == 0x84 && body[i+2] == 0xaa) { // U+212A 'K' -> 'k'
			lowBody = strings.ToLower(body)
			break
		}
	}
	for _, r := range uoOccasionsLower {
		for _, cue := range r.cues {
			if strings.Contains(lowBody, cue) {
				for _, t := range r.tags {
					add(t)
				}
				break
			}
		}
	}
}

// momentWords are the words a query for an occasion would use, in both languages.
var momentWords = map[string][]string{
	"ask_user":     {"提问", "问用户", "ask"},
	"report":       {"汇报", "report"},
	"dispatch":     {"派活", "dispatch"},
	"task_start":   {"开工", "task"},
	"reply_person": {"回复", "reply"},
	"use_object":   {"工具", "tool"},
	"review":       {"评审", "review"},
}

// genericTypes name no occasion: a correction can be of anything.
var genericTypes = map[string]bool{"": true, "correction": true, "preference": true, "纠正": true}

// Counts summarises a source's pool: entries, active, standing, and Backfilled: read before the 0.2.0-beta.40 tagging
// rules and tagged by them now (Tags). For the hub's read (HubPageWith), Withheld counts the candidate and dormant
// entries left out because the hub takes only active ones, and Capped the active ones past HubPoolMost; neither is
// in Entries.
type Counts struct {
	Entries, Active, Standing, Backfilled, Withheld, Capped int
	WireAudit                                               *WireApplicabilityAudit
}

// HubPoolMost bounds the entries the hub's read is answered (HubPageWith). The hub follows at most 250 pages of 200
// entries and throws the whole read away past that (nwverse/persona server/internal/assistant
// memory_extension_wire.go memoryExtensionMaxPages, extmgr/memory_sources.go): no entry at all then reaches a standing
// channel or a recall. 25,000 is 125 pages, half of that bound, leaving ample headroom for large active pools; past it
// the lowest in the page order (standing first, then rank, then newest) are left out, so the read always completes.
const HubPoolMost = 25000

// hubPoolMost is the bound hubPool applies: HubPoolMost, smaller in tests.
var hubPoolMost = HubPoolMost

// Page answers one memory.entries page of st. The order is standing first, then rank, then newest; after is the
// last answered entry's place, so pages stay consistent while entries come and go between them.
func Page(st *store.State, p Params) (Result, Counts, error) { return PageWith(st, nil, nil, p) }

// PageWithProfile is Page with the user profile summary's entries.
func PageWithProfile(st *store.State, sum *profile.Summary, p Params) (Result, Counts, error) {
	return PageWith(st, sum, nil, p)
}

// PageWith is Page with the profile summary's entries and extras answered among the curated entries. An extra whose
// id, facet or space the protocol would refuse, or whose text is empty or taken, is left out; its text, categories and
// subjects are cut to the protocol's bounds.
func PageWith(st *store.State, sum *profile.Summary, extras []Extra, p Params) (Result, Counts, error) {
	return pageWithCtx(context.Background(), st, sum, extras, p, false)
}

// PageWithContext is PageWith honoring ctx cancellation before pool lookup and within the paging loop.
func PageWithContext(ctx context.Context, st *store.State, sum *profile.Summary, extras []Extra, p Params) (Result, Counts, error) {
	return pageWithCtx(ctx, st, sum, extras, p, false)
}

// HubPageWith is PageWith as the hub's memory.entries is answered: only what the hub uses. The hub keeps only entries
// whose status is active (memoryExtensionEntryOf drops the others before the standing channel, the recall and the
// Inbox see any of them), so candidate and dormant entries are left out unless they are in the standing set or
// qualify for the recent-correction recall channel, and the pool is cut to HubPoolMost in the page order. Everything else (order, standing set, texts, cursors) is PageWith's.
func HubPageWith(st *store.State, sum *profile.Summary, extras []Extra, p Params) (Result, Counts, error) {
	return pageWithCtx(context.Background(), st, sum, extras, p, true)
}

// HubPageWithContext is HubPageWith honoring ctx cancellation before pool lookup and within the paging loop.
func HubPageWithContext(ctx context.Context, st *store.State, sum *profile.Summary, extras []Extra, p Params) (Result, Counts, error) {
	return pageWithCtx(ctx, st, sum, extras, p, true)
}

// StandingEntriesWith compiles and returns the full standing entry set for p
// without scanning or materializing the full non-standing recall pool. Unlike
// PageWith, it returns all standing entries without p.Limit or MaxBytes
// pagination truncation; entry order, text, subjects, and wire applicability
// fields match the Standing==true entries of PageWith byte-for-byte.
func StandingEntriesWith(st *store.State, sum *profile.Summary, extras []Extra, p Params) ([]Entry, error) {
	return StandingEntriesWithContext(context.Background(), st, sum, extras, p)
}

// StandingEntriesWithContext is StandingEntriesWith honoring ctx cancellation
// while waiting on an in-flight standing-set build.
func StandingEntriesWithContext(ctx context.Context, st *store.State, sum *profile.Summary, extras []Extra, p Params) ([]Entry, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if st == nil {
		return nil, nil
	}
	asOfDay, _ := resolveAsOf(p.AsOfDay)
	profileName := NormalizeStandingProfile(p.StandingProfile)
	effectiveUnified := p.UnifiedLine || profileName == StandingProfileApplicability
	nonMainVerified := profileName == StandingProfileApplicability && p.NonMainEntityRecallVerified
	room := ClampResidentBytesForProfile(p.ResidentBytes, profileName)
	wireBacking := p.WireApplicability

	rawWireSrc := p.WireSource
	if rawWireSrc == nil {
		rawWireSrc = p.ClaimsSource
	}
	effSrc, cleanupCaches := withScopedReadCachesForMode(st, p.ClaimsSource, effectiveUnified || wireBacking)
	defer cleanupCaches()

	wireAppKey := ""
	var wireOpts *WireFoldOptions
	var standWireOpts *WireFoldOptions
	if p.WireApplicability {
		placeIndex := p.WirePlaceIndex
		if placeIndex == nil {
			var projects []entry.KBProject
			if st.Exits != nil {
				projects = st.Exits.Projects
			}
			placeIndex = BuildWirePlaceIndex(projects, nil, nil, nil)
		}
		wireReaderKey := p.WireReaderKey
		if wireReaderKey == "" && p.WireReader == nil && rawWireSrc != nil {
			wireReaderKey = "src:" + rawWireSrc.EffectiveMode() + "|" + claimsSourceCacheKey(rawWireSrc)
		}
		wireSrc := p.WireSource
		if wireSrc == nil || wireSrc == p.ClaimsSource {
			wireSrc = effSrc
		} else {
			wSrc, wCleanup := withScopedReadCachesForMode(st, wireSrc, effectiveUnified || wireBacking)
			defer wCleanup()
			wireSrc = wSrc
		}
		wo := WireFoldOptions{
			State:               st,
			Now:                 asOfDay,
			HubReincluded:       p.WireHubReincluded,
			ExpectedHubSystemID: p.WireSystemID,
			Base:                p.WireBase,
			Source:              wireSrc,
			Reader:              p.WireReader,
			ReaderKey:           wireReaderKey,
			UnifiedLine:         effectiveUnified,
			PlaceIndex:          placeIndex,
		}
		wireOpts = &wo
		cacheable := p.WireReader == nil || wireReaderKey != ""
		if cacheable && (p.SelfCardSurface == nil || len(p.SelfCardSurface.Entries) == 0) {
			wireAppKey = wireApplicabilityCacheKey(true, p.WireHubReincluded, effectiveUnified, p.WireSystemID, p.WireBase, wireReaderKey, placeIndex.EffectiveVersion())
			standWireOpts = wireOpts
		}
	}

	standingItems, _, _, preAudit, err := buildStandingItems(ctx, st, extras, nil, room, false, asOfDay, profileName, effectiveUnified, nonMainVerified, p.UnifiedLineSession, effSrc, wireBacking, wireAppKey, standWireOpts, p.ActiveSources, p.ExitQuarantine, p.Views)
	if err != nil {
		return nil, err
	}
	if len(standingItems) == 0 {
		if wireOpts != nil && p.WireAudit != nil {
			if preAudit != nil {
				*p.WireAudit = preAudit.Clone()
			} else {
				*p.WireAudit = WireApplicabilityAudit{}
			}
		}
		return nil, nil
	}

	var wireState *wirePoolState
	if wireOpts != nil {
		wireState = buildWirePoolState(st, standingItems, nil, 0, nil, *wireOpts)
		if p.WireAudit != nil {
			*p.WireAudit = wireState.audit.Clone()
			if preAudit != nil {
				p.WireAudit.Merge(preAudit)
			}
		}
	}

	renderCtx := pageRenderCtx{spaceDomains: p.SpaceDomains}
	out := make([]Entry, 0, len(standingItems))
	for _, it := range standingItems {
		ent := entryOfWithCtx(st, it, &renderCtx)
		var keep bool
		ent, keep = applyWirePoolState(ent, wireState, effectiveUnified)
		if !keep {
			continue
		}
		if wireState != nil {
			ent = stripInferredProjectScopesIfUniversalWhere(st, it, ent, &renderCtx)
		}
		if profileName == StandingProfileCore15 {
			ent.Subjects = Core15WeldSubjects(ent.Subjects)
		}
		out = append(out, ent)
	}
	return out, nil
}

func pageWithCtx(ctx context.Context, st *store.State, sum *profile.Summary, extras []Extra, p Params, hub bool) (Result, Counts, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return Result{}, Counts{}, err
		}
	}
	// Keep any pending post-build scavenge timer paused while pagination is in
	// flight and reset its quiet window on exit so back-to-back pages never
	// collide with forced GC/FreeOSMemory.
	defer memguard.BeginPostBuildActivity()()
	wantSceneHash := sceneParamHash(p)
	var from *key
	if p.After != "" {
		b, err := base64.RawURLEncoding.DecodeString(p.After)
		var k key
		if err != nil || json.Unmarshal(b, &k) != nil || k.I == "" {
			return Result{}, Counts{}, ErrBadAfter
		}
		if k.H != wantSceneHash {
			return Result{}, Counts{}, ErrBadAfter
		}
		from = &k
	}
	limit := min(max(p.Limit, 1), MaxLimit)
	asOfDay, _ := resolveAsOf(p.AsOfDay)
	profile := NormalizeStandingProfile(p.StandingProfile)
	isUnifiedProfile := profile == StandingProfileApplicability || profile == StandingProfileNucleus4K
	effectiveUnified := p.UnifiedLine || isUnifiedProfile
	nonMainVerified := profile == StandingProfileApplicability && p.NonMainEntityRecallVerified
	room := ClampResidentBytesForProfile(p.ResidentBytes, profile)
	emitContract2Meta := profile == StandingProfileNucleus4K || p.HasSceneParams()
	selfCardSurfaceActive := p.SelfCardSurface != nil && len(p.SelfCardSurface.Entries) > 0
	var wireOpts *WireFoldOptions
	var poolWireOpts *WireFoldOptions
	wireAppKey := ""
	selfCardWireKey := ""
	wireBacking := p.WireApplicability
	if p.WireApplicability {
		placeIndex := p.WirePlaceIndex
		if placeIndex == nil {
			var projects []entry.KBProject
			if st != nil && st.Exits != nil {
				projects = st.Exits.Projects
			}
			placeIndex = BuildWirePlaceIndex(projects, nil, nil, nil)
		}
		wireSrc := p.WireSource
		if wireSrc == nil {
			wireSrc = p.ClaimsSource
		}
		wireReaderKey := p.WireReaderKey
		if wireReaderKey == "" && p.WireReader == nil && wireSrc != nil {
			wireReaderKey = "src:" + wireSrc.EffectiveMode() + "|" + claimsSourceCacheKey(wireSrc)
		}
		wo := WireFoldOptions{
			State:               st,
			Now:                 asOfDay,
			HubReincluded:       p.WireHubReincluded,
			ExpectedHubSystemID: p.WireSystemID,
			Base:                p.WireBase,
			Source:              wireSrc,
			Reader:              p.WireReader,
			ReaderKey:           wireReaderKey,
			UnifiedLine:         effectiveUnified,
			PlaceIndex:          placeIndex,
		}
		wireOpts = &wo
		cacheable := p.WireReader == nil || wireReaderKey != ""
		if cacheable {
			ck := wireApplicabilityCacheKey(true, p.WireHubReincluded, effectiveUnified, p.WireSystemID, p.WireBase, wireReaderKey, placeIndex.EffectiveVersion())
			if selfCardSurfaceActive {
				selfCardWireKey = ck
			} else {
				wireAppKey = ck
				poolWireOpts = wireOpts
			}
		}
	}
	base, view, built, err := pagePoolViewCtxWithQuarantine(ctx, st, sum, extras, room, hub, asOfDay, p.ExtrasGen, from != nil, profile, effectiveUnified, nonMainVerified, p.UnifiedLineSession, p.ClaimsSource, wireBacking, wireAppKey, poolWireOpts, selfCardSurfaceActive || p.SkipUnifiedMeta, p.ActiveSources, p.ExitQuarantine, p.InvalidationReason, p.PrePoolDiag, p.SpaceDomains, p.Views)
	if err != nil {
		return Result{}, Counts{}, err
	}
	if built {
		// Schedule trailing-edge OS memory scavenging only after this page render
		// returns and drops all transient render context and temporary buffers.
		defer memguard.SchedulePostBuildScavenge("pool_build")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return Result{}, Counts{}, err
		}
	}
	// Self-card/atlas consumption surface: when the app supplies a compiled frozen
	// self-card + core + atlas surface, emit it as the standing prefix. The
	// default (no self-card surface supplied) is the untouched legacy/core15 path.
	if selfCardSurfaceActive {
		return pageWithSelfCardSurface(ctx, st, base, view, p, p.SelfCardSurface, hub, wireOpts, selfCardWireKey)
	}
	// Every entry's categories and space are decided (Tags), so the page keeps the protocol's promise: tagged.
	res := Result{Entries: make([]Entry, 0, min(limit, 64)), Tagged: true}
	// core15 declares 8192 B; applicability declares the hub's maximum 32768 B tier
	// so the hub carries up to the owner's selected standing tier; legacy leaves
	// StandingBytes 0 so omitempty drops the field and the wire answer is unchanged.
	switch profile {
	case StandingProfileCore15:
		res.StandingBytes = Core15TotalBudgetBytes
	case StandingProfileApplicability:
		res.StandingBytes = ApplicabilityMaxResidentBytes
	case StandingProfileNucleus4K:
		res.StandingBytes = Nucleus4KTotalBudgetBytes
	}
	size := 64
	emittedKeys := make([]key, 0, min(limit, 64))
	emit := func(x Entry, k key) bool {
		// In core15 mode every emitted rule/fact carries deterministically welded,
		// wire-compliant subjects (the existing Subjects() extraction already feeds the same terms;
		// this final weld enforces the 16 x 80 contract and dedup/order on the wire boundary).
		if profile == StandingProfileCore15 {
			x.Subjects = Core15WeldSubjects(x.Subjects)
		}
		if len(res.Entries) == limit {
			res.HasMore = true
			return false
		}
		entryLen := exactEntryJSONLen(x)
		if size+entryLen+1 > MaxBytes && len(res.Entries) > 0 {
			res.HasMore = true
			return false
		}
		size += entryLen + 1
		res.Entries = append(res.Entries, x)
		k.H = wantSceneHash
		emittedKeys = append(emittedKeys, k)
		return true
	}

	var recallUOpts exitline.Options
	if effectiveUnified {
		recallUOpts = recallUnifiedLineOptions(asOfDay, p.UnifiedLineSession)
		if isUnifiedProfile && wireBacking && p.UnifiedLineSession == nil {
			recallUOpts.SuppressUnstatedTail = true
		}
	}
	var wireState *wirePoolState
	if wireOpts != nil {
		wireState = view.wireState
		if wireState == nil {
			wireState = buildWirePoolState(st, view.standing, base.items, view.baseEnd, view.promotedIDs, *wireOpts)
		}
	}
	renderCtx := newPageRenderCtx(base)
	renderCtx.spaceDomains = p.SpaceDomains
	var pageReadCache *exitline.ClaimsReadCache
	ensurePageReadCache := func() *exitline.ClaimsReadCache {
		if pageReadCache == nil {
			pageReadCache = exitline.NewContainerClaimsReadCache(128)
		}
		return pageReadCache
	}
	defer func() {
		if pageReadCache != nil {
			pageReadCache.Clear()
		}
	}()
	resolveBaseEntry := func(i int, ci compactItem) (Entry, bool) {
		if wireState != nil && wireState.lazy != nil {
			if wireState.lazy.isSlotPending(i) {
				wireState.lazy.resolveSlot(i, ensurePageReadCache())
			}
			if wireState.isNoSendAt(i, ci.id()) {
				return Entry{}, false
			}
		}
		var ent Entry
		if effectiveUnified {
			var ok bool
			if view.unifiedMeta != nil {
				var cache *exitline.ClaimsReadCache
				if view.unifiedMeta.isSlotPending(i) {
					cache = ensurePageReadCache()
				}
				ent, ok = entryOfCompactUnifiedFromMetaAtWithCtxCache(st, ci, i, view.unifiedMeta, &renderCtx, cache)
			} else {
				ent, ok = entryOfCompactUnifiedWithProfileCtx(st, ci, recallUOpts, p.ClaimsSource, isUnifiedProfile, &renderCtx)
			}
			if !ok {
				return Entry{}, false
			}
		} else {
			ent = entryOfCompactWithCtx(st, ci, &renderCtx)
		}
		var keep bool
		ent, keep = applyWirePoolStateAt(ent, wireState, i, effectiveUnified)
		if !keep {
			return Entry{}, false
		}
		if wireState != nil && !effectiveUnified {
			ent = stripInferredProjectScopesIfUniversalWhere(st, item{e: ci.e, forceActive: ci.flags&compactActive != 0}, ent, &renderCtx)
		}
		if emitContract2Meta {
			ent = enrichContract2WireEntryWithSpaces(st, ent, ci.e, ci.last(), ci.sourceRef, p.SpaceDomains)
		}
		if p.HasSceneParams() && !matchesSceneParams(ent, p) {
			return Entry{}, false
		}
		return ent, true
	}
	// Virtual sequence: [view.standing..., base.items[0..view.baseEnd) \ view.promotedIDs].
	// Standing items always have S=true and strictly precede all base.items (S=false).
	hasScene := p.HasSceneParams()
	sceneScanCap := 0
	if hasScene {
		sceneScanCap = effectiveSceneScanCap(limit, p.SceneScanCap)
	}
	sceneScanned := 0
	var lastScannedKey key
	hasLastScanned := false
	var scanStopKey *key
	scanBaseRange := func(startIdx int) bool {
		for i := startIdx; i < view.baseEnd; i++ {
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					return false
				}
			}
			ci := base.items[i]
			if (len(view.promotedIDs) > 0 && view.promotedIDs[ci.id()]) || p.ExitQuarantine.Has(ci.id()) {
				continue
			}
			if hasScene {
				if sceneScanned >= sceneScanCap && hasLastScanned {
					res.HasMore = true
					k := lastScannedKey
					k.H = wantSceneHash
					scanStopKey = &k
					return true
				}
				sceneScanned++
				k := ci.key()
				if !cheapBaseItemMayMatchScene(st, ci, p) {
					lastScannedKey = k
					hasLastScanned = true
					continue
				}
				ent, ok := resolveBaseEntry(i, ci)
				lastScannedKey = k
				hasLastScanned = true
				if !ok {
					continue
				}
				if !emit(ent, k) {
					return true
				}
				continue
			}
			ent, ok := resolveBaseEntry(i, ci)
			if !ok {
				continue
			}
			if !emit(ent, ci.key()) {
				return true
			}
		}
		return true
	}
	if from == nil || from.S {
		startStand := 0
		if from != nil {
			startStand = sort.Search(len(view.standing), func(i int) bool { return before(*from, view.standing[i].key()) })
		}
		for i := startStand; i < len(view.standing); i++ {
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					return Result{}, Counts{}, err
				}
			}
			it := view.standing[i]
			ent := entryOfWithCtx(st, it, &renderCtx)
			var keep bool
			ent, keep = applyWirePoolState(ent, wireState, effectiveUnified)
			if !keep {
				continue
			}
			if wireState != nil {
				ent = stripInferredProjectScopesIfUniversalWhere(st, it, ent, &renderCtx)
			}
			if emitContract2Meta {
				ent = enrichContract2WireEntryWithSpaces(st, ent, it.e, it.last, it.sourceRef, p.SpaceDomains)
			}
			if hasScene && !matchesSceneParams(ent, p) {
				continue
			}
			if !emit(ent, it.key()) {
				goto done
			}
		}
		if remaining := limit - len(res.Entries); remaining > 0 && wireState != nil && wireState.lazy != nil {
			wireState.lazy.prefetchPageWindow(ctx, 0, view.baseEnd, view.promotedIDs, remaining+1, ensurePageReadCache)
		}
		if !scanBaseRange(0) {
			return Result{}, Counts{}, ctx.Err()
		}
	} else {
		startBase := sort.Search(view.baseEnd, func(i int) bool { return before(*from, base.items[i].key()) })
		if wireState != nil && wireState.lazy != nil {
			wireState.lazy.prefetchPageWindow(ctx, startBase, view.baseEnd, view.promotedIDs, limit+1, ensurePageReadCache)
		}
		if !scanBaseRange(startBase) {
			return Result{}, Counts{}, ctx.Err()
		}
	}
done:
	if !res.HasMore {
		res.After = ""
	} else if scanStopKey != nil {
		kb, _ := json.Marshal(*scanStopKey)
		if a := base64.RawURLEncoding.EncodeToString(kb); len(a) <= MaxAfter {
			res.After = a
		}
	} else {
		for i := len(emittedKeys) - 1; i >= 0; i-- {
			kb, _ := json.Marshal(emittedKeys[i])
			if a := base64.RawURLEncoding.EncodeToString(kb); len(a) <= MaxAfter {
				res.After = a
				break
			}
		}
	}
	counts := view.counts
	if wireState != nil {
		if p.WireAudit != nil && wireState.hasLazy() {
			wireState.materializeWireOnly(ensurePageReadCache())
		}
		snapAudit := wireState.cloneAudit()
		counts.WireAudit = &snapAudit
		if p.WireAudit != nil {
			*p.WireAudit = snapAudit.Clone()
		}
	}
	return res, counts, nil
}

// exactEntryJSONLen computes the exact byte length of encoding/json.Marshal(x)
// without reflection or heap allocations so hot pagination enforces MaxBytes
// identically without marshaling every emitted Entry twice.
func exactEntryJSONLen(x Entry) int {
	// `{"id":` (6) + `,"text":` (8) + `,"status":` (10) + `}` (1) = 25
	n := 25 + jsonStringEncodedLen(x.ID) + jsonStringEncodedLen(x.Text) + jsonStringEncodedLen(x.Status)
	if x.Facet != "" {
		n += 9 + jsonStringEncodedLen(x.Facet) // `,"facet":`
	}
	if x.OriginSpace != "" {
		n += 16 + jsonStringEncodedLen(x.OriginSpace) // `,"origin_space":`
	}
	if len(x.Categories) > 0 {
		n += 14 + jsonStringSliceEncodedLen(x.Categories) // `,"categories":`
	}
	if x.Standing {
		n += 16 // `,"standing":true`
	}
	if x.Rank != 0 {
		n += 8 + jsonIntEncodedLen(x.Rank) // `,"rank":`
	}
	if len(x.Subjects) > 0 {
		n += 12 + jsonStringSliceEncodedLen(x.Subjects) // `,"subjects":`
	}
	if x.Where != nil {
		n += 9 + jsonWireWhereEncodedLen(x.Where) // `,"where":`
	}
	if x.Who != nil {
		n += 7 + jsonWireWhoEncodedLen(x.Who) // `,"who":`
	}
	if x.When != nil {
		n += 8 + jsonWireWhenEncodedLen(x.When) // `,"when":`
	}
	if x.Layer != "" {
		n += 9 + jsonStringEncodedLen(x.Layer) // `,"layer":`
	}
	if x.Domain != "" {
		n += 10 + jsonStringEncodedLen(x.Domain) // `,"domain":`
	}
	if x.Topic != "" {
		n += 9 + jsonStringEncodedLen(x.Topic) // `,"topic":`
	}
	if x.SourceRef != "" {
		n += 14 + jsonStringEncodedLen(x.SourceRef) // `,"source_ref":`
	}
	if x.UpdatedAt != "" {
		n += 14 + jsonStringEncodedLen(x.UpdatedAt) // `,"updated_at":`
	}
	if x.SpeakerVerified != nil {
		if *x.SpeakerVerified {
			n += 24 // `,"speaker_verified":true`
		} else {
			n += 25 // `,"speaker_verified":false`
		}
	}
	if x.Supersedes != "" {
		n += 14 + jsonStringEncodedLen(x.Supersedes) // `,"supersedes":`
	}
	return n
}

// jsonInvalidByteLen is what json.Marshal writes for one byte of invalid
// UTF-8: the escape \ufffd (6 bytes) with the legacy encoder
// (GOEXPERIMENT=nojsonv2), the replacement character itself (3 bytes) with
// Go 1.27's default one. Measured once, so the count follows the encoder the
// program is built with.
var jsonInvalidByteLen = func() int {
	b, _ := json.Marshal("\xff")
	return len(b) - 2
}()

func jsonStringEncodedLen(s string) int {
	n := 2 // surrounding quotes
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			switch {
			case b == '\\' || b == '"' || b == '\n' || b == '\r' || b == '\t' || b == '\b' || b == '\f':
				n += 2
			case b < 0x20 || b == '<' || b == '>' || b == '&':
				n += 6 // \u00xx (escapeHTML is true for json.Marshal)
			default:
				n++
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			n += jsonInvalidByteLen
			i++
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			n += 6 // \u2028 / \u2029
		} else {
			n += size
		}
		i += size
	}
	return n
}

func jsonIntEncodedLen(v int) int {
	if v == 0 {
		return 1
	}
	n := 0
	var u uint64
	if v < 0 {
		n = 1
		u = uint64(-v)
	} else {
		u = uint64(v)
	}
	for u > 0 {
		n++
		u /= 10
	}
	return n
}

func jsonStringSliceEncodedLen(ss []string) int {
	n := 2 + len(ss) - 1 // `[` + `]` + commas
	for _, s := range ss {
		n += jsonStringEncodedLen(s)
	}
	return n
}

func jsonWirePlaceEncodedLen(p settle.WirePlace) int {
	// `{"kind":` (8) + `,"id":` (6) + `}` (1) = 15
	n := 15 + jsonStringEncodedLen(p.Kind) + jsonStringEncodedLen(p.ID)
	if p.Name != "" {
		n += 8 + jsonStringEncodedLen(p.Name) // `,"name":`
	}
	return n
}

func jsonWirePlacesEncodedLen(ps []settle.WirePlace) int {
	n := 2 + len(ps) - 1 // `[` + `]` + commas
	for _, p := range ps {
		n += jsonWirePlaceEncodedLen(p)
	}
	return n
}

func jsonWireWhereEncodedLen(w *settle.WireWhere) int {
	// `{"mode":` (8) + `}` (1) = 9
	n := 9 + jsonStringEncodedLen(w.Mode)
	if len(w.Places) > 0 {
		n += 10 + jsonWirePlacesEncodedLen(w.Places) // `,"places":`
	}
	if len(w.Excluded) > 0 {
		n += 12 + jsonWirePlacesEncodedLen(w.Excluded) // `,"excluded":`
	}
	if len(w.Reincluded) > 0 {
		n += 14 + jsonWirePlacesEncodedLen(w.Reincluded) // `,"reincluded":`
	}
	return n
}

func jsonWireWhoEncodedLen(w *settle.WireWho) int {
	// `{"mode":` (8) + `}` (1) = 9
	n := 9 + jsonStringEncodedLen(w.Mode)
	if len(w.Executors) > 0 {
		n += 13 + jsonStringSliceEncodedLen(w.Executors) // `,"executors":`
	}
	return n
}

func jsonWireWhenEndEncodedLen(end *settle.WireWhenEnd) int {
	n := 2 // `{}`
	first := true
	addField := func(keyLen int, val string) {
		if val == "" {
			return
		}
		if !first {
			n++ // `,`
		}
		first = false
		n += keyLen + jsonStringEncodedLen(val)
	}
	addField(7, end.Date)  // `"date":`
	addField(8, end.Event) // `"event":`
	addField(6, end.Ref)   // `"ref":`
	addField(8, end.Label) // `"label":`
	return n
}

func jsonWireWhenEncodedLen(w *settle.WireWhen) int {
	// `{"mode":` (8) + `}` (1) = 9
	n := 9 + jsonStringEncodedLen(w.Mode)
	if w.Start != "" {
		n += 9 + jsonStringEncodedLen(w.Start) // `,"start":`
	}
	if w.End != nil {
		n += 7 + jsonWireWhenEndEncodedLen(w.End) // `,"end":`
	}
	return n
}

// poolBaseKey identifies the room-independent non-standing compact base pool for a given *store.State.
// 4K and 16K resident budgets share one base pool (24 B/item, zero cached line strings) and keep only a tiny
// per-room standing overlay (poolRoomView) on top.
type poolBaseKey struct {
	entriesLen           int
	smallHash            uint64
	hub                  bool
	hubMost              int
	today                string
	hasSum               bool
	sumHash              [16]byte
	extrasLen            int
	extrasHash           [16]byte
	ledgerLen            int
	ledgerHash           [16]byte
	hasPortrait          bool
	portraitHash         [16]byte
	peoplePortraitLen    int
	peoplePortraitHash   [16]byte
	tombstonesLen        int
	tombstonesHash       [16]byte
	stancesLen           int
	stancesHash          [16]byte
	unifiedKey           string
	wireBacking          bool
	applicabilityProfile bool
	nucleus4KProfile     bool
	recallTier1          bool
	spaceDomainsKey      string
}

// poolBase holds the sorted, immutable non-standing compactItem slice shared across resident budgets.
type poolBase struct {
	key             poolBaseKey
	items           []compactItem
	profileIDs      []string
	withheldCurated int
	withheldExtra   int
	renderIdx       *sharedPageRenderIndex
}

// poolRoomView holds the small per-room standing overlay (typically 20-100 items) over a shared poolBase.
type poolRoomView struct {
	room              int
	profile           string // standing profile ("legacy" | "core15" | "applicability" | "nucleus4k"); views are cached per room AND profile
	nonMainVerified   bool
	unifiedKey        string // "" for legacy formatting; non-empty when UnifiedLine is enabled
	wireAppKey        string // "" when wire applicability is off; non-empty when enabled
	activeSrcKey      string // "" when no explicitly retired sources are configured
	quarantineKey     string // "" when exit quarantine is inactive; immutable hash when active
	standing          []item
	promotedIDs       map[string]bool
	baseEnd           int
	counts            Counts
	wireState         *wirePoolState
	unifiedMeta       *unifiedRecallMeta // sparse immutable unified-line delta for warm pagination
	selfCardWireCache atomic.Pointer[[]selfCardWireCacheEntry]
	selfCardWireSF    poolSFGroup[selfCardWireBuildKey, *wirePoolState]
}

type poolFastKey struct {
	st              *store.State
	entriesLen      int
	sum             *profile.Summary
	extrasPtr       *Extra
	extrasLen       int
	extrasGen       uint64
	hub             bool
	hubMost         int
	asOfDay         string
	profile         string
	nonMainVerified bool
	unifiedKey      string
	wireBacking     bool
	wireAppKey      string
	recallTier1     bool
	spaceDomainsKey string
}

func makePoolFastKey(st *store.State, sum *profile.Summary, extras []Extra, extrasGen uint64, hub bool, asOfDay, profile string, nonMainVerified bool, unifiedKey string, wireBacking bool, wireAppKey string) poolFastKey {
	return makePoolFastKeyWithSpaces(st, sum, extras, extrasGen, hub, asOfDay, profile, nonMainVerified, unifiedKey, wireBacking, wireAppKey, "")
}

func makePoolFastKeyWithSpaces(st *store.State, sum *profile.Summary, extras []Extra, extrasGen uint64, hub bool, asOfDay, profile string, nonMainVerified bool, unifiedKey string, wireBacking bool, wireAppKey, spaceDomainsKey string) poolFastKey {
	var ep *Extra
	if len(extras) > 0 {
		ep = unsafe.SliceData(extras)
	}
	hm := 0
	if hub {
		hm = hubPoolMost
	}
	return poolFastKey{
		st:              st,
		entriesLen:      len(st.Entries),
		sum:             sum,
		extrasPtr:       ep,
		extrasLen:       len(extras),
		extrasGen:       extrasGen,
		hub:             hub,
		hubMost:         hm,
		asOfDay:         asOfDay,
		profile:         NormalizeStandingProfile(profile),
		nonMainVerified: nonMainVerified,
		unifiedKey:      unifiedKey,
		wireBacking:     wireBacking,
		wireAppKey:      wireAppKey,
		recallTier1:     ledger.RecallTier1Enabled(),
		spaceDomainsKey: spaceDomainsKey,
	}
}

type poolBaseEntry struct {
	base     *poolBase
	views    []*poolRoomView
	fastKeys []poolFastKey
}

func (be *poolBaseEntry) hasFastKey(fk poolFastKey) bool {
	for i := range be.fastKeys {
		if be.fastKeys[i] == fk {
			return true
		}
	}
	return false
}

func (be *poolBaseEntry) addFastKey(fk poolFastKey) {
	if be.hasFastKey(fk) {
		return
	}
	const maxFastKeys = 4
	if len(be.fastKeys) >= maxFastKeys {
		copy(be.fastKeys, be.fastKeys[1:])
		be.fastKeys[len(be.fastKeys)-1] = fk
		return
	}
	be.fastKeys = append(be.fastKeys, fk)
}

const (
	// ServedViewSlots is the shared LRU capacity for recently used rooms,
	// per-served pool views and per-served standing sets.
	ServedViewSlots = 4
	// maxPoolCache bounds per-base room views.
	maxPoolCache = ServedViewSlots
	// maxPoolBaseCache keeps a single live pool base per active snapshot. The
	// 4K/16K views share that base; switching snapshots atomically drops the
	// previous base and state pointers instead of keeping two large bases.
	maxPoolBaseCache = 1
	// maxStandingCacheSlots keeps up to 4 distinct standing-set slots per active
	// snapshot (e.g. 4K, 16K, applicability, core15) so concurrent rooms or
	// profiles never evict each other.
	maxStandingCacheSlots = ServedViewSlots

	// DefaultSlowWaitLogThreshold logs poolViewSF / standingSF waits at or above this duration.
	DefaultSlowWaitLogThreshold = 2 * time.Second
	// DefaultSlowBuildLogThreshold logs pool / standing builds at or above this duration.
	DefaultSlowBuildLogThreshold = 500 * time.Millisecond
)

// pagePoolCache caches the shared compact non-standing base pool and per-room standing views for the active
// snapshot *store.State so paginated 4K and 16K memory.entries RPCs share one compact base instead of duplicating
// ~17K items and cached line strings across rooms. Switching to a new *store.State replaces the active state and
// releases the old snapshot for GC.
type pagePoolCacheState struct {
	mu    sync.RWMutex
	gen   uint64
	st    *store.State
	bases []poolBaseEntry
}

// ViewSet is one served snapshot's view cache. It never shares pool bases or
// standing slots with another published version.
type ViewSet struct {
	page           pagePoolCacheState
	standing       standingCacheState
	poolViewBuilds atomic.Int64
}

// PoolViewBuildCount returns actual pool-room builds performed for this view set,
// including both background warming and foreground cache misses.
func (v *ViewSet) PoolViewBuildCount() int64 {
	if v == nil {
		return 0
	}
	return v.poolViewBuilds.Load()
}

var defaultViewSet ViewSet
var pagePoolCache = &defaultViewSet.page

// NewViewSet returns an empty cache owned by one served input set.
func NewViewSet() *ViewSet { return &ViewSet{} }

var (
	poolFastPathHits atomic.Int64
	poolHashComputes atomic.Int64
	poolBaseBuilds   atomic.Int64

	cacheDiag struct {
		mu              sync.RWMutex
		slowWait        time.Duration
		slowBuild       time.Duration
		logf            func(string, ...any)
		onBuild         func()
		onBeforeInstall func()
	}
)

func diagThresholds() (wait, build time.Duration) {
	cacheDiag.mu.RLock()
	wait = cacheDiag.slowWait
	build = cacheDiag.slowBuild
	cacheDiag.mu.RUnlock()
	if wait <= 0 {
		wait = DefaultSlowWaitLogThreshold
	}
	if build <= 0 {
		build = DefaultSlowBuildLogThreshold
	}
	return wait, build
}

func diagLogf(format string, args ...any) {
	cacheDiag.mu.RLock()
	fn := cacheDiag.logf
	cacheDiag.mu.RUnlock()
	if fn == nil {
		fn = log.Printf
	}
	fn(format, args...)
}

// SetStandingBuildHooksForTest installs optional hooks invoked inside standingSF
// builds (during computation and immediately before cache install) and returns a
// restore function.
func SetStandingBuildHooksForTest(onBuild, onBeforeInstall func()) func() {
	cacheDiag.mu.Lock()
	prevBuild := cacheDiag.onBuild
	prevInstall := cacheDiag.onBeforeInstall
	cacheDiag.onBuild = onBuild
	cacheDiag.onBeforeInstall = onBeforeInstall
	cacheDiag.mu.Unlock()
	return func() {
		cacheDiag.mu.Lock()
		cacheDiag.onBuild = prevBuild
		cacheDiag.onBeforeInstall = prevInstall
		cacheDiag.mu.Unlock()
	}
}

// PagePoolCacheStats returns monotonic diagnostic counters for pagePoolView fast-path hits,
// full FNV-128a hash computations, and cold poolBase builds.
func PagePoolCacheStats() (fastHits, hashComputes, baseBuilds int64) {
	return poolFastPathHits.Load(), poolHashComputes.Load(), poolBaseBuilds.Load()
}

type poolSFCall[V any] struct {
	done     chan struct{}
	val      V
	panicked bool
	panicVal any
}

type poolSFGroup[K comparable, V any] struct {
	mu    sync.Mutex
	calls map[K]*poolSFCall[V]
}

func (g *poolSFGroup[K, V]) Do(key K, fn func() V) V {
	v, _ := g.DoCtx(context.Background(), key, fn)
	return v
}

// DoCtx coalesces concurrent calls for key onto a single detached background
// execution of fn so subsequent callers benefit from the completed build, while
// allowing any waiting caller to exit immediately on ctx.Done() and return
// ctx.Err() without blocking on the in-flight build or retaining caller leases.
func (g *poolSFGroup[K, V]) DoCtx(ctx context.Context, key K, fn func() V) (V, error) {
	return g.DoCtxRetained(ctx, key, nil, fn)
}

// DoCtxRetained behaves like DoCtx, and when this caller initiates the
// background build it synchronously invokes retain() before returning or
// spawning fn, releasing the returned cleanup inside the background goroutine
// before signaling completion.
func (g *poolSFGroup[K, V]) DoCtxRetained(ctx context.Context, key K, retain func() func(), fn func() V) (V, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			var zero V
			return zero, err
		}
	}
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[K]*poolSFCall[V])
	}
	c, ok := g.calls[key]
	if !ok {
		c = &poolSFCall[V]{done: make(chan struct{})}
		g.calls[key] = c
		var release func()
		if retain != nil {
			release = retain()
		}
		go func() {
			defer func() {
				if r := recover(); r != nil {
					c.panicked = true
					c.panicVal = r
				}
				if release != nil {
					release()
				}
				g.mu.Lock()
				delete(g.calls, key)
				g.mu.Unlock()
				close(c.done)
			}()
			c.val = fn()
		}()
	}
	g.mu.Unlock()

	if ctx == nil || ctx.Done() == nil {
		<-c.done
		if c.panicked {
			panic(c.panicVal)
		}
		return c.val, nil
	}
	select {
	case <-c.done:
		if c.panicked {
			panic(c.panicVal)
		}
		return c.val, nil
	case <-ctx.Done():
		var zero V
		return zero, ctx.Err()
	}
}

type poolBaseBuildKey struct {
	st    *store.State
	views *ViewSet
	key   poolBaseKey
}

type poolViewBuildKey struct {
	st              *store.State
	views           *ViewSet
	key             poolBaseKey
	room            int
	profile         string
	nonMainVerified bool
	unifiedKey      string
	wireAppKey      string
	placeVer        string
	activeSrcKey    string
	wantUnifiedMeta bool
	quarantineKey   string
}

type poolPair struct {
	base  *poolBase
	view  *poolRoomView
	built bool
}

var (
	poolBaseSF poolSFGroup[poolBaseBuildKey, *poolBase]
	poolViewSF poolSFGroup[poolViewBuildKey, poolPair]
)

// ClearPagePoolCache releases any cached *store.State, standing set, backfill Tags cache, and recall skeleton
// graph references immediately so old snapshots become eligible for GC right after Publish instead of waiting
// for the next RPC.
func ClearPagePoolCache() {
	pagePoolCache.mu.Lock()
	pagePoolCache.gen++
	pagePoolCache.st = nil
	pagePoolCache.bases = nil
	pagePoolCache.mu.Unlock()

	backfillTagsCache.mu.Lock()
	backfillTagsCache.gen++
	backfillTagsCache.st = nil
	backfillTagsCache.vals = nil
	backfillTagsCache.catIntern = nil
	backfillTagsCache.strIntern = nil
	backfillTagsCache.mu.Unlock()

	standingCache.mu.Lock()
	standingCache.gen++
	standingCache.st = nil
	standingCache.slots = nil
	standingCache.mu.Unlock()

	projectSlugRegistry.Lock()
	projectSlugRegistry.clearGen++
	projectSlugRegistry.st = nil
	projectSlugRegistry.entries = 0
	projectSlugRegistry.idx = nil
	projectSlugRegistry.Unlock()

	recall.ClearSkeletonCache()
}

// CacheRetained reports whether any package-level snapshot cache currently retains a state or graph pointer.
func CacheRetained() (poolState, standingState, skeletonGraph bool) {
	pagePoolCache.mu.RLock()
	poolState = pagePoolCache.st != nil || len(pagePoolCache.bases) > 0
	pagePoolCache.mu.RUnlock()

	backfillTagsCache.mu.RLock()
	if backfillTagsCache.st != nil || len(backfillTagsCache.vals) > 0 {
		poolState = true
	}
	backfillTagsCache.mu.RUnlock()

	standingCache.mu.RLock()
	standingState = standingCache.st != nil || len(standingCache.slots) > 0
	standingCache.mu.RUnlock()

	projectSlugRegistry.RLock()
	if projectSlugRegistry.st != nil || projectSlugRegistry.idx != nil {
		poolState = true
	}
	projectSlugRegistry.RUnlock()

	skeletonGraph = recall.SkeletonCacheRetained()
	return poolState, standingState, skeletonGraph
}

func buildBackgroundReadCacheRetainer(claimsSrc *exitline.ClaimsSource, wireOpts *WireFoldOptions) func() func() {
	var rcs []*exitline.ClaimsReadCache
	if claimsSrc != nil && claimsSrc.Active() && claimsSrc.ReadCache != nil {
		rcs = append(rcs, claimsSrc.ReadCache)
	}
	if wireOpts != nil && wireOpts.Source != nil && wireOpts.Source != claimsSrc && wireOpts.Source.Active() && wireOpts.Source.ReadCache != nil && !slices.Contains(rcs, wireOpts.Source.ReadCache) {
		rcs = append(rcs, wireOpts.Source.ReadCache)
	}
	if len(rcs) == 0 {
		return nil
	}
	return func() func() {
		rels := make([]func(), len(rcs))
		for i, rc := range rcs {
			rels[i] = rc.Retain()
		}
		return func() {
			for i := len(rels) - 1; i >= 0; i-- {
				rels[i]()
			}
		}
	}
}

func detachBackgroundReadSources(st *store.State, claimsSrc *exitline.ClaimsSource, wireOpts *WireFoldOptions, needColdLookup bool) (*exitline.ClaimsSource, *WireFoldOptions, func()) {
	bgEffSrc, bgCleanup := withScopedReadCachesForMode(st, detachScopedLookupForBackground(st, claimsSrc), needColdLookup)
	var wCleanup func()
	var bgWireOpts *WireFoldOptions
	if wireOpts != nil {
		wo := *wireOpts
		if wo.Source == nil || wo.Source == claimsSrc {
			wo.Source = bgEffSrc
		} else {
			wo.Source, wCleanup = withScopedReadCachesForMode(st, detachScopedLookupForBackground(st, wo.Source), needColdLookup)
		}
		bgWireOpts = &wo
	}
	return bgEffSrc, bgWireOpts, func() {
		if wCleanup != nil {
			wCleanup()
		}
		bgCleanup()
	}
}

func unifiedLineCacheKey(unifiedLine bool, session *settle.SessionFacts) string {
	if !unifiedLine {
		return ""
	}
	if session == nil {
		return "1"
	}
	return "1|" + sessionCacheKey(session)
}

func pagePoolView(st *store.State, sum *profile.Summary, extras []Extra, room int, hub bool, asOfDay string, extrasGen uint64, continuation bool, profile string, unifiedLine bool, nonMainVerified bool, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool, wireAppKey string, wireOpts *WireFoldOptions, skipUnifiedMeta bool) (*poolBase, *poolRoomView) {
	base, view, built, _ := pagePoolViewCtx(context.Background(), st, sum, extras, room, hub, asOfDay, extrasGen, continuation, profile, unifiedLine, nonMainVerified, session, claimsSrc, wireBacking, wireAppKey, wireOpts, skipUnifiedMeta, nil)
	if built {
		memguard.SchedulePostBuildScavenge("pool_build")
	}
	return base, view
}

func pagePoolViewCtx(ctx context.Context, st *store.State, sum *profile.Summary, extras []Extra, room int, hub bool, asOfDay string, extrasGen uint64, continuation bool, profile string, unifiedLine bool, nonMainVerified bool, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool, wireAppKey string, wireOpts *WireFoldOptions, skipUnifiedMeta bool, activeSources map[string]bool) (*poolBase, *poolRoomView, bool, error) {
	return pagePoolViewCtxWithQuarantine(ctx, st, sum, extras, room, hub, asOfDay, extrasGen, continuation, profile, unifiedLine, nonMainVerified, session, claimsSrc, wireBacking, wireAppKey, wireOpts, skipUnifiedMeta, activeSources, nil, "", [3]int64{}, nil)
}

func pagePoolViewCtxWithQuarantine(ctx context.Context, st *store.State, sum *profile.Summary, extras []Extra, room int, hub bool, asOfDay string, extrasGen uint64, continuation bool, profile string, unifiedLine bool, nonMainVerified bool, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool, wireAppKey string, wireOpts *WireFoldOptions, skipUnifiedMeta bool, activeSources map[string]bool, q *entry.ExitQuarantine, invReason string, preDiag [3]int64, spaceDomains map[string]string, viewSets ...*ViewSet) (*poolBase, *poolRoomView, bool, error) {
	viewSet := &defaultViewSet
	if len(viewSets) > 0 && viewSets[0] != nil {
		viewSet = viewSets[0]
	}
	pagePoolCache := &viewSet.page
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, nil, false, err
		}
	}
	profile = NormalizeStandingProfile(profile)
	unifiedKey := unifiedAndClaimsCacheKey(unifiedLine, session, claimsSrc)
	activeSrcKey := activeSourcesFingerprint(activeSources)
	spaceDomKey := SpaceDomainsFingerprint(spaceDomains)
	qKey := q.Fingerprint()
	wantUnifiedMeta := unifiedLine && !skipUnifiedMeta
	// For large immutable snapshots (> 64 entries):
	//   - Continuation pages (After != "") and callers passing an immutable ExtrasGen take the O(1)
	//     pointer/header fast path, skipping full FNV-128a hashing on pages 2..95 (and repeat reads);
	//   - Direct page-1 calls with ExtrasGen == 0 still hash once so tests that mutate sum/extras in place
	//     invalidate immediately.
	recordFast := len(st.Entries) > smallStateFingerprintMax
	useFast := recordFast && (extrasGen != 0 || continuation)
	var fkey poolFastKey
	if recordFast {
		fkey = makePoolFastKeyWithSpaces(st, sum, extras, extrasGen, hub, asOfDay, profile, nonMainVerified, unifiedKey, wireBacking, wireAppKey, spaceDomKey)
	}
	if useFast {
		pagePoolCache.mu.RLock()
		if pagePoolCache.st == st {
			for i := range pagePoolCache.bases {
				be := &pagePoolCache.bases[i]
				if be.hasFastKey(fkey) {
					for _, v := range be.views {
						if v.room == room && v.profile == profile && v.nonMainVerified == nonMainVerified && v.unifiedKey == unifiedKey && v.wireAppKey == wireAppKey && v.activeSrcKey == activeSrcKey && v.quarantineKey == qKey && (!wantUnifiedMeta || v.unifiedMeta != nil) {
							base, view := be.base, v
							pagePoolCache.mu.RUnlock()
							poolFastPathHits.Add(1)
							return base, view, false, nil
						}
					}
					break
				}
			}
		}
		pagePoolCache.mu.RUnlock()
	}

	poolHashComputes.Add(1)
	bkey := makePoolBaseKey(st, sum, extras, asOfDay)
	bkey.unifiedKey = unifiedKey
	bkey.wireBacking = wireBacking
	bkey.applicabilityProfile = profile == StandingProfileApplicability
	bkey.nucleus4KProfile = profile == StandingProfileNucleus4K
	bkey.spaceDomainsKey = spaceDomKey
	if hub {
		bkey.hub, bkey.hubMost = true, hubPoolMost
	}

	pagePoolCache.mu.RLock()
	gen := pagePoolCache.gen
	if pagePoolCache.st == st {
		for i := range pagePoolCache.bases {
			be := &pagePoolCache.bases[i]
			if be.base.key == bkey {
				for _, v := range be.views {
					if v.room == room && v.profile == profile && v.nonMainVerified == nonMainVerified && v.unifiedKey == unifiedKey && v.wireAppKey == wireAppKey && v.activeSrcKey == activeSrcKey && v.quarantineKey == qKey && (!wantUnifiedMeta || v.unifiedMeta != nil) {
						base, view := be.base, v
						needRecordFast := recordFast && !be.hasFastKey(fkey)
						pagePoolCache.mu.RUnlock()
						if needRecordFast {
							pagePoolCache.mu.Lock()
							if pagePoolCache.gen == gen && pagePoolCache.st == st {
								for j := range pagePoolCache.bases {
									if pagePoolCache.bases[j].base == base {
										pagePoolCache.bases[j].addFastKey(fkey)
										break
									}
								}
							}
							pagePoolCache.mu.Unlock()
						}
						return base, view, false, nil
					}
				}
				break
			}
		}
	}
	pagePoolCache.mu.RUnlock()

	// Singleflight cold build OUTSIDE pagePoolCache.mu so concurrent cache hits never block
	// and duplicate concurrent misses coalesce into one build. The background build detaches
	// caller-owned LookupScoped cold-FD leases (acquiring its own paired lease) while
	// retaining a ref-counted lease on the caller's bounded ClaimsReadCache so all cold-build
	// phases share one bounded read/member cache and still release cleanly on early ctx cancel.
	retainReadCaches := buildBackgroundReadCacheRetainer(claimsSrc, wireOpts)
	waitStart := time.Now()
	pair, err := poolViewSF.DoCtxRetained(ctx, poolViewBuildKey{st: st, views: viewSet, key: bkey, room: room, profile: profile, nonMainVerified: nonMainVerified, unifiedKey: unifiedKey, wireAppKey: wireAppKey, placeVer: wireFoldPlaceVersion(wireOpts), activeSrcKey: activeSrcKey, wantUnifiedMeta: wantUnifiedMeta, quarantineKey: qKey}, retainReadCaches, func() poolPair {
		// Re-check cache in case another singleflight build just installed it.
		pagePoolCache.mu.RLock()
		curGen := pagePoolCache.gen
		var existingBase *poolBase
		if pagePoolCache.st == st {
			for i := range pagePoolCache.bases {
				be := &pagePoolCache.bases[i]
				if be.base.key == bkey {
					existingBase = be.base
					for _, v := range be.views {
						if v.room == room && v.profile == profile && v.nonMainVerified == nonMainVerified && v.unifiedKey == unifiedKey && v.wireAppKey == wireAppKey && v.activeSrcKey == activeSrcKey && v.quarantineKey == qKey && (!wantUnifiedMeta || v.unifiedMeta != nil) {
							base, view := be.base, v
							pagePoolCache.mu.RUnlock()
							return poolPair{base: base, view: view}
						}
					}
					break
				}
			}
		}
		pagePoolCache.mu.RUnlock()

		buildStarted := time.Now()
		viewSet.poolViewBuilds.Add(1)
		evReadsBefore := st.EvidenceDiskReads()
		msReadsBefore := st.MemberSummaryDiskReads()
		rcBefore := st.ServeReadCacheStats()
		coldBuild := existingBase == nil

		bgEffSrc, bgWireOpts, bgCleanup := detachBackgroundReadSources(st, claimsSrc, wireOpts, unifiedLine || wireBacking)
		defer bgCleanup()

		base := existingBase
		var baseDiag [3]int64
		if base == nil {
			bStart, bEv0, bMS0 := time.Now(), st.EvidenceDiskReads(), st.MemberSummaryDiskReads()
			base = poolBaseSF.Do(poolBaseBuildKey{st: st, views: viewSet, key: bkey}, func() *poolBase {
				pagePoolCache.mu.RLock()
				if pagePoolCache.st == st {
					for i := range pagePoolCache.bases {
						if pagePoolCache.bases[i].base.key == bkey {
							b := pagePoolCache.bases[i].base
							pagePoolCache.mu.RUnlock()
							return b
						}
					}
				}
				pagePoolCache.mu.RUnlock()

				poolBaseBuilds.Add(1)
				b := buildPoolBaseWithSpaces(st, sum, extras, hub, asOfDay, profile, unifiedLine, session, bgEffSrc, wireBacking, spaceDomains)
				b.key = bkey
				return b
			})
			baseDiag = [3]int64{time.Since(bStart).Milliseconds(), st.EvidenceDiskReads() - bEv0, st.MemberSummaryDiskReads() - bMS0}
		}

		var stageStats [6]int64
		view := buildPoolRoomView(st, base, sum, extras, room, hub, asOfDay, profile, unifiedLine, nonMainVerified, session, bgEffSrc, wireBacking, wireAppKey, bgWireOpts, wantUnifiedMeta, activeSources, q, &stageStats, viewSet)

		buildElapsed := time.Since(buildStarted)
		if _, slowBuild := diagThresholds(); coldBuild || buildElapsed >= slowBuild {
			rcAfter := st.ServeReadCacheStats()
			if invReason == "" {
				invReason = "none"
			}
			diagLogf("memsrc: pool build: cold=%t reason=%s elapsed_ms=%d pre_ms=%d pre_ev_reads=%d pre_ms_reads=%d base_ms=%d base_ev_reads=%d base_ms_reads=%d standing_ms=%d standing_ev_reads=%d standing_ms_reads=%d post_ms=%d post_ev_reads=%d post_ms_reads=%d room=%d profile=%s hub=%t entries=%d standing=%d ev_reads=%d ms_reads=%d read_cache_hits=%d read_cache_misses=%d read_cache_evictions=%d read_cache_bytes=%d read_cache_entries=%d",
				coldBuild, invReason, buildElapsed.Milliseconds(), preDiag[0], preDiag[1], preDiag[2],
				baseDiag[0], baseDiag[1], baseDiag[2],
				stageStats[0], stageStats[1], stageStats[2], stageStats[3], stageStats[4], stageStats[5],
				room, profile, hub, view.counts.Entries, view.counts.Standing, st.EvidenceDiskReads()-evReadsBefore, st.MemberSummaryDiskReads()-msReadsBefore,
				rcAfter.Hits-rcBefore.Hits, rcAfter.Misses-rcBefore.Misses, rcAfter.Evictions-rcBefore.Evictions, rcAfter.Bytes, rcAfter.Entries)
		}

		pagePoolCache.mu.Lock()
		if pagePoolCache.gen == curGen && (bgWireOpts == nil || bgWireOpts.PlaceIndex.Cacheable()) {
			if pagePoolCache.st != st {
				pagePoolCache.st = st
				pagePoolCache.bases = nil
			}
			baseIdx := -1
			for i := range pagePoolCache.bases {
				if pagePoolCache.bases[i].base.key == bkey {
					baseIdx = i
					break
				}
			}
			if baseIdx < 0 {
				pbe := poolBaseEntry{base: base}
				if recordFast {
					pbe.addFastKey(fkey)
				}
				if len(pagePoolCache.bases) >= maxPoolBaseCache {
					copy(pagePoolCache.bases, pagePoolCache.bases[1:])
					pagePoolCache.bases[len(pagePoolCache.bases)-1] = pbe
					baseIdx = len(pagePoolCache.bases) - 1
				} else {
					pagePoolCache.bases = append(pagePoolCache.bases, pbe)
					baseIdx = len(pagePoolCache.bases) - 1
				}
			} else if recordFast {
				pagePoolCache.bases[baseIdx].addFastKey(fkey)
			}
			be := &pagePoolCache.bases[baseIdx]
			foundView := false
			for i, v := range be.views {
				if v.room == room && v.profile == profile && v.nonMainVerified == nonMainVerified && v.unifiedKey == unifiedKey && v.wireAppKey == wireAppKey && v.activeSrcKey == activeSrcKey && v.quarantineKey == qKey {
					if v.unifiedMeta == nil && view.unifiedMeta != nil {
						be.views[i] = view
					}
					foundView = true
					break
				}
			}
			if !foundView {
				if len(be.views) >= maxPoolCache {
					copy(be.views, be.views[1:])
					be.views[len(be.views)-1] = view
				} else {
					be.views = append(be.views, view)
				}
			}
		}
		pagePoolCache.mu.Unlock()
		return poolPair{base: base, view: view, built: recordFast}
	})
	if slowWait, _ := diagThresholds(); time.Since(waitStart) >= slowWait {
		outcome := "rebuilt"
		if err != nil {
			outcome = "canceled"
		}
		diagLogf("memsrc: poolViewSF wait: wait_ms=%d room=%d profile=%s hub=%t outcome=%s",
			time.Since(waitStart).Milliseconds(), room, profile, hub, outcome)
	}
	if err != nil {
		return nil, nil, false, err
	}
	return pair.base, pair.view, pair.built, nil
}

// buildPoolBase builds the room-independent sorted compactItem base pool (24 B/item, zero cached line strings).
// With hub set, non-active items are counted in withheldCurated/withheldExtra and omitted from items; any item
// later promoted into a room's standing set is surfaced by buildPoolRoomView and adjusts Withheld accordingly.
func buildPoolBase(st *store.State, sum *profile.Summary, extras []Extra, hub bool, asOfDay, profile string, unifiedLine bool, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool) *poolBase {
	return buildPoolBaseWithSpaces(st, sum, extras, hub, asOfDay, profile, unifiedLine, session, claimsSrc, wireBacking, nil)
}

func buildPoolBaseWithSpaces(st *store.State, sum *profile.Summary, extras []Extra, hub bool, asOfDay, profile string, unifiedLine bool, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool, spaceDomains map[string]string) *poolBase {
	views := collectV05Views(extras)
	tombstones := collectRejectedLineages(extras)
	recallTier1On := ledger.RecallTier1Enabled()
	coveredByRecallRule := make(map[string]bool)
	effSrc, cleanupCaches := withScopedReadCachesForMode(st, claimsSrc, unifiedLine || wireBacking)
	defer cleanupCaches()
	isNucleus4K := profile == StandingProfileNucleus4K
	isUnifiedProfile := profile == StandingProfileApplicability || isNucleus4K
	var recallUOpts exitline.Options
	if unifiedLine {
		recallUOpts = recallUnifiedLineOptions(asOfDay, session)
		if isUnifiedProfile && wireBacking && session == nil {
			recallUOpts.SuppressUnstatedTail = true
		}
	}
	claimsOn := !wireBacking && effSrc.Active()
	size := len(st.Entries)
	if hub {
		size = min(size, hubPoolMost+64)
	}
	items := make([]compactItem, 0, size+len(extras)+len(views.ledger)+len(views.people)*2+16)
	seenIDs := make(map[string]bool, len(st.Entries)+len(extras)+len(views.ledger)+len(views.people)*2)
	withheldCurated := 0
	withheldExtra := 0

	addSynthetic := func(it item) bool {
		id := it.id()
		if id == "" || seenIDs[id] {
			return false
		}
		seenIDs[id] = true
		active := it.statusInState(st) == "active"
		if hub && !active {
			withheldExtra++
			return false
		}
		var flags uint8
		if active {
			flags |= compactActive
		}
		x := *it.x
		if cap(x.Categories) > len(x.Categories) {
			cp := make([]string, len(x.Categories))
			copy(cp, x.Categories)
			x.Categories = cp
		}
		if cap(x.Subjects) > len(x.Subjects) {
			cp := make([]string, len(x.Subjects))
			copy(cp, x.Subjects)
			x.Subjects = cp
		}
		backing := it.backingIDs
		if cap(backing) > len(backing) {
			cp := make([]string, len(backing))
			copy(cp, backing)
			backing = cp
		}
		cx := &compactExtra{x: x, last: it.last, backingIDs: backing}
		items = append(items, compactItem{cx: cx, rank: int32(it.rank), flags: flags})
		return true
	}

	resolvedAsOf, _ := resolveAsOf(asOfDay)
	weakNow := nowFn()
	tombstoneIdx := newTombstoneMatcher(tombstones)

	for _, e := range st.Entries {
		if !Pageable(st, e) || !validEntryID(e.ID) {
			continue
		}
		line := strings.TrimSpace(recall.Line(e))
		if line == "" {
			continue
		}
		if tombstoneIdx != nil && tombstoneIdx.matchesEntry(e, line) {
			continue
		}
		if claimsOn && !claimsRecallAllowEntryResolved(e, asOfDay, session, effSrc) {
			continue
		}
		seenIDs[e.ID] = true
		baseActive := StatusInState(st, e) == "active"
		recallBonus, recallVisible := recentExplicitCorrectionRecallResolved(st, e, resolvedAsOf, true)
		active := baseActive || recallVisible
		if hub && !active {
			withheldCurated++
			continue
		}
		rank := rankAsOfResolved(st, e, resolvedAsOf, true, weakNow, baseActive, recallTier1On)
		if recallVisible {
			rank = min(recentCorrectionRankCap, rank+recallBonus)
		}
		if isNucleus4K {
			rank = nucleus4KDemotedRankForEntry(st, e, rank)
		}
		var flags uint8
		if active {
			flags |= compactActive
		}
		if !Tagged(st, e) {
			flags |= compactBackfilled
		}
		items = append(items, compactItem{
			e:     e,
			rank:  int32(rank),
			flags: flags,
		})
	}
	if len(items) > 0 {
		idxByID := make(map[string]int, len(items))
		for i, ci := range items {
			idxByID[ci.e.ID] = i
		}
		intern := make(map[string]string, 1024)
		st.ForEachEntryEvidence(
			func(e *entry.Entry) bool { _, ok := idxByID[e.ID]; return ok },
			func(e *entry.Entry, evs []entry.Evidence) {
				sr := formatSourceRefFromEvidence(evs)
				if sr != "" {
					if cached, ok := intern[sr]; ok {
						sr = cached
					} else {
						intern[sr] = sr
					}
				}
				items[idxByID[e.ID]].sourceRef = sr
			},
		)
	}
	var profileIDs []string
	for _, pit := range profileItems(st, sum, extras, tombstones, asOfDay, effSrc, nil) {
		if id := pit.id(); id != "" {
			profileIDs = append(profileIDs, id)
		}
		addSynthetic(pit)
	}
	for _, x := range extras {
		e, ok := normalizeExtraEntry(st, x, seenIDs)
		if !ok {
			continue
		}
		if unifiedLine {
			txt, keep := formatOverviewRecallUnifiedWithResolvedSource(st, x, recallUOpts, effSrc)
			if !keep {
				continue
			}
			if claimsOn {
				backingIDs := mergeUniqueStrings(x.CoveredIDs, x.Evidence)
				if !claimsRecallAllowBackingResolved(st, e.ID, backingIDs, asOfDay, session, effSrc) {
					continue
				}
			}
			e.Text = txt
		} else if claimsOn {
			backingIDs := mergeUniqueStrings(x.CoveredIDs, x.Evidence)
			if !claimsRecallAllowBackingResolved(st, e.ID, backingIDs, asOfDay, session, effSrc) {
				continue
			}
		}
		if isNucleus4K && e.Status == "active" {
			e.Rank = nucleus4KDemotedRankForSynthetic(e.Rank, x.Hard, x.GuardrailExempt || x.Kind != "")
		}
		addSynthetic(item{x: &e, standing: false, rank: e.Rank, last: x.Last, backingIDs: x.Evidence})
	}
	reconciledLedger := reconcileLedgerItemsForTombstones(views.ledger, tombstones)
	for _, it := range ledgerPoolItemsWithUnifiedSpaces(st, reconciledLedger, nil, seenIDs, unifiedLine, recallUOpts, asOfDay, session, effSrc, wireBacking, isUnifiedProfile, spaceDomains) {
		if isNucleus4K && it.x != nil && it.statusInState(st) == "active" {
			isHard := strings.HasPrefix(strings.TrimSpace(it.x.Text), HardTag)
			it.rank = nucleus4KDemotedRankForSynthetic(it.rank, isHard, true)
			it.x.Rank = it.rank
		}
		if !addSynthetic(it) || !recallTier1On || it.statusInState(st) != "active" {
			continue
		}
		// Only ledger rules actually emitted into the active recall pool may
		// represent and soft-lower their covered L0 originals. This naturally
		// includes active/hard carriers and excludes filtered candidates.
		for _, id := range it.backingIDs {
			if base := baseLineageID(id); base != "" {
				coveredByRecallRule[base] = true
			}
		}
	}
	for _, it := range portraitPoolItemsWithAuditOpts(st, views.portrait, nil, seenIDs, unifiedLine, recallUOpts, asOfDay, session, effSrc, wireBacking, nil, isNucleus4K, spaceDomains) {
		addSynthetic(it)
	}
	for _, it := range personPortraitPoolItems(st, views.people, seenIDs) {
		addSynthetic(it)
	}
	for _, it := range stancePoolItems(st, views.stances, seenIDs, wireBacking) {
		addSynthetic(it)
	}
	if recallTier1On && len(coveredByRecallRule) > 0 {
		// Apply the representation cap after ledger emission so the covered set
		// reflects the rules that actually entered the active pool, then sort.
		for i := range items {
			ci := &items[i]
			if ci.e == nil || ci.rank <= 600 || !coveredByRecallRule[ci.e.ID] {
				continue
			}
			ci.rank = 600
		}
	}
	sort.Slice(items, func(i, j int) bool { return before(items[i].key(), items[j].key()) })
	if cap(items) > len(items) {
		trimmed := make([]compactItem, len(items))
		copy(trimmed, items)
		items = trimmed
	}
	if cap(profileIDs) > len(profileIDs) {
		trimmed := make([]string, len(profileIDs))
		copy(trimmed, profileIDs)
		profileIDs = trimmed
	}
	var renderIdx *sharedPageRenderIndex
	if len(st.Entries) > smallStateFingerprintMax {
		renderIdx = &sharedPageRenderIndex{recallTier1: recallTier1On}
	}
	return &poolBase{
		items:           items,
		profileIDs:      profileIDs,
		withheldCurated: withheldCurated,
		withheldExtra:   withheldExtra,
		renderIdx:       renderIdx,
	}
}

func normalizeExtraEntry(st *store.State, x Extra, seenIDs map[string]bool) (Entry, bool) {
	e := x.Entry
	if !idRe.MatchString(e.ID) || strings.TrimSpace(e.Text) == "" || st.Entries[e.ID] != nil || strings.HasPrefix(e.ID, "profile:") || seenIDs[e.ID] {
		return Entry{}, false
	}
	e.Text = clip(strings.TrimSpace(e.Text), MaxText)
	if !facetRe.MatchString(e.Facet) {
		e.Facet = ""
	}
	if !spaceRe.MatchString(e.OriginSpace) {
		e.OriginSpace = ""
	}
	e.Categories = e.Categories[:min(len(e.Categories), MaxCats)]
	e.Subjects = collectBoundedSubjects(e.Subjects)
	e.Rank = min(max(e.Rank, 0), 1000)
	e.Standing = false
	if e.Status == "" {
		e.Status = "active"
	}
	return e, true
}

func buildStandingItems(
	ctx context.Context,
	st *store.State,
	extras []Extra,
	profileIDs []string,
	room int,
	hub bool,
	asOfDay, profile string,
	unifiedLine bool,
	nonMainVerified bool,
	session *settle.SessionFacts,
	effSrc *exitline.ClaimsSource,
	wireBacking bool,
	wireAppKey string,
	wireOpts *WireFoldOptions,
	activeSources map[string]bool,
	q *entry.ExitQuarantine,
	viewSet *ViewSet,
) ([]item, map[string]bool, int, *WireApplicabilityAudit, error) {
	profile = NormalizeStandingProfile(profile)
	views := collectV05Views(extras)
	tombstones := collectRejectedLineages(extras)
	stand, preAudit, err := standingSet(ctx, st, extras, room, asOfDay, profile, unifiedLine, nonMainVerified, session, effSrc, wireBacking, wireAppKey, wireOpts, activeSources, q, viewSet)
	if err != nil {
		return nil, nil, 0, nil, err
	}

	var standingItems []item
	var promotedIDs map[string]bool
	promotedWithheld := 0

	if len(stand) > 0 {
		standingItems = make([]item, 0, len(stand))
		promotedIDs = make(map[string]bool, len(stand))
		// Track ID precedence matching buildPoolBase (curated -> profile -> extras -> ledger -> portrait)
		// without allocating an O(len(st.Entries)) map.
		taken := make(map[string]bool, len(stand)+len(extras)+len(views.ledger)+16)

		// 1. Curated entries promoted to standing.
		for id, c := range stand {
			e := st.Entries[id]
			if e == nil || !Pageable(st, e) || !idRe.MatchString(e.ID) {
				continue
			}
			line := strings.TrimSpace(recall.Line(e))
			if line == "" || isEntryTombstoned(e, line, tombstones) {
				continue
			}
			taken[id] = true
			baseActive := StatusInState(st, e) == "active"
			if !baseActive {
				_, baseActive = recentExplicitCorrectionRecall(st, e, asOfDay)
			}
			if hub && !baseActive {
				promotedWithheld++
			} else {
				promotedIDs[id] = true
			}
			standingItems = append(standingItems, item{
				e:         e,
				standing:  true,
				rank:      c.rank,
				last:      e.Last,
				text:      c.text,
				sourceRef: formatSourceRefFromEvidence(st.EntryEvidence(e)),
			})
		}

		// Record profile item IDs already computed for poolBase so later synthetic
		// layers respect precedence without recomputing profileItems. When called
		// without a poolBase (StandingEntriesWith), normalizeExtraEntry,
		// ledgerItemID, and portraitClaimID already forbid the "profile:" prefix.
		for _, id := range profileIDs {
			if id != "" {
				taken[id] = true
			}
		}

		// Check whether a non-curated ID is shadowed by an existing valid curated entry.
		shadowedByCurated := func(id string) bool {
			if taken[id] {
				return true
			}
			e := st.Entries[id]
			if e == nil || !Pageable(st, e) || !idRe.MatchString(e.ID) {
				return false
			}
			line := strings.TrimSpace(recall.Line(e))
			if line == "" || isEntryTombstoned(e, line, tombstones) {
				return false
			}
			taken[id] = true
			return true
		}

		// 2. Extras (overview contracts/principles) promoted to standing.
		for _, x := range extras {
			e, ok := normalizeExtraEntry(st, x, taken)
			if !ok {
				continue
			}
			taken[e.ID] = true
			if c, ok := stand[e.ID]; ok {
				if hub && e.Status != "active" {
					promotedWithheld++
				} else {
					promotedIDs[e.ID] = true
				}
				e.Standing, e.Rank, e.Text = true, c.rank, c.text
				if x.GuardrailExempt {
					e.Categories = nil
					e.OriginSpace = ""
				}
				standingItems = append(standingItems, item{x: &e, standing: true, rank: e.Rank, last: x.Last, backingIDs: x.Evidence})
			}
		}

		// 3. Ledger items promoted to standing (also record valid ledger IDs in taken for portrait precedence).
		// Pre-filter to rules present in stand so non-standing recall rules do not repeat backing-entry scans.
		reconciledLedger := reconcileLedgerItemsForTombstones(views.ledger, tombstones)
		var standingLedger []entry.ResidentLedgerItem
		var eligibleLedgerIDs []string
		seenLedger := make(map[string]bool, len(reconciledLedger))
		for _, r := range reconciledLedger {
			switch strings.ToLower(strings.TrimSpace(r.Status)) {
			case entry.LedgerStatusActive, entry.LedgerStatusHard, entry.LedgerStatusProposed:
			default:
				continue
			}
			id := ledgerItemID(st, r)
			if id == "" || taken[id] || seenLedger[id] || r.EffectiveText() == "" {
				continue
			}
			seenLedger[id] = true
			if shadowedByCurated(id) {
				continue
			}
			eligibleLedgerIDs = append(eligibleLedgerIDs, id)
			if _, inStand := stand[id]; inStand {
				standingLedger = append(standingLedger, r)
			}
		}
		for _, it := range ledgerPoolItems(st, standingLedger, stand, taken) {
			if it.standing {
				id := it.id()
				if hub && !it.basePoolActiveInState(st) {
					promotedWithheld++
				} else {
					promotedIDs[id] = true
				}
				standingItems = append(standingItems, it)
			}
		}
		for _, id := range eligibleLedgerIDs {
			taken[id] = true
		}

		// 4. Portrait standing claims (only emitted when present in stand; mark promotedIDs
		// so nucleus4k individual recall portrait items never duplicate standing winners).
		for _, it := range portraitPoolItems(st, views.portrait, stand, taken) {
			id := it.id()
			if id == "" || !it.standing || shadowedByCurated(id) {
				continue
			}
			taken[id] = true
			promotedIDs[id] = true
			standingItems = append(standingItems, it)
		}

		sort.Slice(standingItems, func(i, j int) bool { return before(standingItems[i].key(), standingItems[j].key()) })
	}
	return standingItems, promotedIDs, promotedWithheld, preAudit, nil
}

// buildPoolRoomView computes the small room-specific standing overlay and exact Counts over a shared poolBase.
func buildPoolRoomView(st *store.State, base *poolBase, sum *profile.Summary, extras []Extra, room int, hub bool, asOfDay, profile string, unifiedLine bool, nonMainVerified bool, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool, wireAppKey string, wireOpts *WireFoldOptions, buildUnifiedMeta bool, activeSources map[string]bool, q *entry.ExitQuarantine, stats *[6]int64, viewSet *ViewSet) *poolRoomView {
	profile = NormalizeStandingProfile(profile)
	unifiedKey := unifiedAndClaimsCacheKey(unifiedLine, session, claimsSrc)
	activeSrcKey := activeSourcesFingerprint(activeSources)
	effSrc, cleanupCaches := withScopedReadCachesForMode(st, claimsSrc, unifiedLine || wireBacking)
	defer cleanupCaches()

	var fusedWireOpts *WireFoldOptions
	if wireOpts != nil {
		wOpts := *wireOpts
		if wOpts.Source == nil || wOpts.Source == claimsSrc {
			wOpts.Source = effSrc
		} else {
			wSrc, wCleanup := withScopedReadCachesForMode(st, wOpts.Source, unifiedLine || wireBacking)
			defer wCleanup()
			wOpts.Source = wSrc
		}
		fusedWireOpts = &wOpts
	}

	standingStart, standingEv0, standingMS0 := time.Now(), st.EvidenceDiskReads(), st.MemberSummaryDiskReads()
	standingItems, promotedIDs, promotedWithheld, _, _ := buildStandingItems(context.Background(), st, extras, base.profileIDs, room, hub, asOfDay, profile, unifiedLine, nonMainVerified, session, effSrc, wireBacking, wireAppKey, fusedWireOpts, activeSources, q, viewSet)
	stats[0], stats[1], stats[2] = time.Since(standingStart).Milliseconds(), st.EvidenceDiskReads()-standingEv0, st.MemberSummaryDiskReads()-standingMS0
	postStart, postEv0, postMS0 := time.Now(), st.EvidenceDiskReads(), st.MemberSummaryDiskReads()
	var n Counts
	if hub {
		n.Withheld = base.withheldCurated + base.withheldExtra - promotedWithheld + st.ColdPageable()
		if len(standingItems) > hubPoolMost {
			n.Capped += len(standingItems) - hubPoolMost
			standingItems = standingItems[:hubPoolMost]
		}
	}
	for _, it := range standingItems {
		n.Entries++
		n.Standing++
		if it.statusInState(st) == "active" {
			n.Active++
		}
		if it.e != nil && !Tagged(st, it.e) {
			n.Backfilled++
		}
	}
	baseEnd := 0
	for i, ci := range base.items {
		if len(promotedIDs) > 0 && promotedIDs[ci.id()] {
			continue
		}
		if hub && n.Entries >= hubPoolMost {
			n.Capped++
			continue
		}
		n.Entries++
		if ci.flags&compactActive != 0 {
			n.Active++
		}
		if ci.flags&compactBackfilled != 0 {
			n.Backfilled++
		}
		baseEnd = i + 1
	}
	if len(promotedIDs) == 0 {
		promotedIDs = nil
	}
	isUnifiedProfile := profile == StandingProfileApplicability || profile == StandingProfileNucleus4K
	var recallUOpts exitline.Options
	if buildUnifiedMeta {
		recallUOpts = recallUnifiedLineOptions(asOfDay, session)
		if isUnifiedProfile && wireBacking && session == nil {
			recallUOpts.SuppressUnstatedTail = true
		}
	}
	wireState, unifiedMeta := buildWireAndUnifiedRecallState(
		st,
		standingItems,
		base.items,
		baseEnd,
		promotedIDs,
		fusedWireOpts,
		buildUnifiedMeta,
		recallUOpts,
		effSrc,
		isUnifiedProfile,
	)
	stats[3], stats[4], stats[5] = time.Since(postStart).Milliseconds(), st.EvidenceDiskReads()-postEv0, st.MemberSummaryDiskReads()-postMS0
	standingItems = slices.Clip(standingItems)
	return &poolRoomView{
		room:            room,
		profile:         profile,
		nonMainVerified: nonMainVerified,
		unifiedKey:      unifiedKey,
		wireAppKey:      wireAppKey,
		activeSrcKey:    activeSrcKey,
		quarantineKey:   q.Fingerprint(),
		standing:        standingItems,
		promotedIDs:     promotedIDs,
		baseEnd:         baseEnd,
		counts:          n,
		wireState:       wireState,
		unifiedMeta:     unifiedMeta,
	}
}

// statusInState is the protocol status the item is answered with: standing winners and explicitly admitted
// recent corrections are active; curated entries otherwise use StatusInState and synthetic entries their own
// value (active when unset).
func (it item) statusInState(st *store.State) string {
	if it.standing || it.forceActive {
		return "active"
	}
	if it.e != nil {
		return StatusInState(st, it.e)
	}
	if it.x.Status == "" {
		return "active"
	}
	return it.x.Status
}

// basePoolActiveInState reports whether the item was active in the room-independent non-standing base pool.
// It preserves withheld-count accounting after a standing winner's wire status is normalized to active.
func (it item) basePoolActiveInState(st *store.State) bool {
	if it.poolStatus != "" {
		return it.poolStatus == "active"
	}
	if it.e != nil {
		return StatusInState(st, it.e) == "active"
	}
	return it.x == nil || it.x.Status == "" || it.x.Status == "active"
}

func makePoolBaseKey(st *store.State, sum *profile.Summary, extras []Extra, asOfDay string) poolBaseKey {
	k := poolBaseKey{
		entriesLen:  len(st.Entries),
		smallHash:   smallStateFingerprint(st),
		today:       asOfDay,
		hasSum:      sum != nil,
		extrasLen:   len(extras),
		recallTier1: ledger.RecallTier1Enabled(),
	}
	if sum != nil {
		k.sumHash = profileFingerprint(sum)
	}
	if len(extras) > 0 {
		k.extrasHash = extrasFingerprint(extras)
		views := collectV05Views(extras)
		if len(views.ledger) > 0 {
			k.ledgerLen = len(views.ledger)
			k.ledgerHash = ledgerFingerprint(views.ledger)
		}
		if len(views.portrait) > 0 {
			k.hasPortrait = true
			k.portraitHash = portraitFingerprint(views.portrait)
		}
		if len(views.people) > 0 {
			k.peoplePortraitLen = len(views.people)
			k.peoplePortraitHash = peoplePortraitFingerprint(views.people)
		}
		if ts := collectRejectedLineages(extras); len(ts) > 0 {
			k.tombstonesLen = len(ts)
			k.tombstonesHash = tombstonesFingerprint(ts)
		}
		if len(views.stances) > 0 {
			k.stancesLen = len(views.stances)
			k.stancesHash = stancesFingerprint(views.stances)
		}
	}
	return k
}

func collectRejectedLineages(extras []Extra) []entry.LineageTombstone {
	var out []entry.LineageTombstone
	add := func(ts entry.LineageTombstone) {
		c := ts.Canonical()
		if c.TextFingerprint != "" {
			c.TextFingerprint = norm.Q(c.TextFingerprint)
		}
		if !c.Empty() {
			out = append(out, c)
		}
	}
	for _, x := range extras {
		if x.L1Kind == extraKindTombstone {
			add(entry.LineageTombstone{
				LedgerRef:       x.Group,
				EvidenceIDs:     x.CoveredIDs,
				TextFingerprint: x.Body,
				MarkedBy:        strings.TrimSpace(x.Dimension),
				MarkedAt:        x.Last,
				Reason:          x.Suffix,
			})
		}
		for _, ts := range x.RejectedLineages {
			add(ts)
		}
	}
	return out
}

func tombstonesFingerprint(list []entry.LineageTombstone) [16]byte {
	h := fnv.New128a()
	hashInt(h, len(list))
	for i := range list {
		ts := &list[i]
		hashString(h, ts.LedgerRef)
		hashStrings(h, ts.EvidenceIDs)
		hashString(h, ts.TextFingerprint)
		hashString(h, ts.MarkedBy)
	}
	var out [16]byte
	h.Sum(out[:0])
	return out
}

type tombstoneMatcher struct {
	ledgerRefs map[string]struct{}
	evIDs      map[string]struct{}
	textFPs    map[string]struct{}
}

func newTombstoneMatcher(tombstones []entry.LineageTombstone) *tombstoneMatcher {
	if len(tombstones) == 0 {
		return nil
	}
	m := &tombstoneMatcher{}
	for _, ts := range tombstones {
		if ref := strings.TrimSpace(ts.LedgerRef); ref != "" {
			if m.ledgerRefs == nil {
				m.ledgerRefs = make(map[string]struct{}, len(tombstones))
			}
			m.ledgerRefs[ref] = struct{}{}
		}
		for _, id := range ts.EvidenceIDs {
			if id != "" {
				if m.evIDs == nil {
					m.evIDs = make(map[string]struct{}, len(tombstones)*2)
				}
				m.evIDs[id] = struct{}{}
			}
		}
		if ts.TextFingerprint != "" {
			if m.textFPs == nil {
				m.textFPs = make(map[string]struct{}, len(tombstones))
			}
			m.textFPs[ts.TextFingerprint] = struct{}{}
		}
	}
	return m
}

func (m *tombstoneMatcher) matchesEntry(e *entry.Entry, line string) bool {
	if m == nil || e == nil {
		return false
	}
	if len(m.ledgerRefs) > 0 {
		if ref := strings.TrimSpace(e.LedgerRef); ref != "" {
			if _, ok := m.ledgerRefs[ref]; ok {
				return true
			}
		}
	}
	if len(m.evIDs) > 0 {
		if id := strings.TrimSpace(e.ID); id != "" {
			if _, ok := m.evIDs[id]; ok {
				return true
			}
		}
		for _, mid := range e.Members {
			if mid = strings.TrimSpace(mid); mid != "" {
				if _, ok := m.evIDs[mid]; ok {
					return true
				}
			}
		}
	}
	if len(m.textFPs) > 0 {
		if lineQ := norm.Q(line); lineQ != "" {
			if _, ok := m.textFPs[lineQ]; ok {
				return true
			}
		}
		if e.Text != line {
			if textQ := norm.Q(e.Text); textQ != "" {
				if _, ok := m.textFPs[textQ]; ok {
					return true
				}
			}
		}
	}
	return false
}

func isEntryTombstoned(e *entry.Entry, line string, tombstones []entry.LineageTombstone) bool {
	if e == nil || len(tombstones) == 0 {
		return false
	}
	ids := make([]string, 0, 1+len(e.Members))
	if e.ID != "" {
		ids = append(ids, e.ID)
	}
	ids = append(ids, e.Members...)
	lineQ := norm.Q(line)
	textQ := norm.Q(e.Text)
	for _, ts := range tombstones {
		if ts.MatchesLineage(e.LedgerRef, ids) {
			return true
		}
		if ts.TextFingerprint != "" && ((lineQ != "" && lineQ == ts.TextFingerprint) || (textQ != "" && textQ == ts.TextFingerprint)) {
			return true
		}
	}
	return false
}

const smallStateFingerprintMax = 64

// smallStateFingerprint computes an order-independent fingerprint of entry metadata for small states (<= 64 entries)
// so tests that mutate entry fields in-place on the same *store.State never see stale cached counts; large production
// states are immutable snapshots from Live.Snapshot() and skip this O(N) scan.
func smallStateFingerprint(st *store.State) uint64 {
	if len(st.Entries) > smallStateFingerprintMax {
		return 0
	}
	var acc uint64
	for id, e := range st.Entries {
		h := fnv.New64a()
		hashString(h, id)
		if e != nil {
			hashBool(h, e.Tagged)
			hashBool(h, e.Pinned)
			hashString(h, string(e.Status))
			hashString(h, e.Text)
			hashString(h, e.Updated)
			hashString(h, e.Last)
			hashInt(h, e.Count)
			hashString(h, e.LedgerRef)
			// Recall admission, rank decay, and project-scope enrichment also read these fields.
			hashString(h, e.Type)
			hashString(h, e.Object)
			hashString(h, e.Impact.Object)
			hashString(h, e.Situation)
			hashString(h, e.Choice)
			hashString(h, string(e.Origin))
			hashBool(h, e.Inferred)
			hashBool(h, e.Deleted)
			hashString(h, e.MergedInto)
			hashString(h, e.ValidTo)
			hashStrings(h, e.Flags)
			hashInt(h, len(e.Scopes))
			for _, sc := range e.Scopes {
				hashString(h, sc.Kind)
				hashString(h, sc.Name)
			}
			hashInt(h, st.EntryEvidenceCount(e))
			if lazySeen, ok := st.EntryEvidenceLazySeen(e); ok {
				hashString(h, lazySeen)
			}
			for _, ev := range st.EntryResidentEvidence(e) {
				hashString(h, ev.Day)
				hashString(h, ev.Source)
				hashString(h, ev.Ref)
				hashInt(h, ev.N)
				hashString(h, ev.Who)
				hashString(h, ev.Role)
				hashString(h, string(ev.Authority))
				hashString(h, string(ev.SessionClass))
				hashString(h, ev.Era)
				hashBool(h, ev.Reported)
				hashBool(h, strings.TrimSpace(ev.Quote) != "" || strings.TrimSpace(ev.QuoteRef) != "")
			}
			if n := len(e.Verdicts); n > 0 {
				hashString(h, e.Verdicts[n-1].Mark)
			}
		}
		acc ^= h.Sum64()
	}
	// QuoteHint reads these session fields when deciding whether a direct-looking quote is automated.
	for key, ss := range st.SeenSessions {
		sh := fnv.New64a()
		hashString(sh, "ss:"+key)
		if ss != nil {
			hashString(sh, string(ss.SessionClass))
			hashBool(sh, ss.ByPersona)
			hashString(sh, ss.SessionClassReason)
			hashString(sh, ss.Cwd)
			hashString(sh, ss.FirstMsgOrigin)
			hashString(sh, ss.FirstMsgRelay)
		}
		acc ^= sh.Sum64()
	}
	if st.Exits != nil {
		eh := fnv.New64a()
		hashInt(eh, len(st.Exits.Projects))
		for _, p := range st.Exits.Projects {
			hashString(eh, p.ID)
			hashString(eh, p.Name)
			hashStrings(eh, p.Aliases)
		}
		acc ^= eh.Sum64()
	}
	if st.Graph != nil && len(st.Graph.Nodes) <= smallStateFingerprintMax {
		for id, n := range st.Graph.Nodes {
			h := fnv.New64a()
			hashString(h, "gn:"+id)
			if n != nil {
				hashString(h, n.Name)
				hashString(h, n.Type)
				hashString(h, n.Status)
				hashString(h, n.MergedInto)
				hashInt(h, len(n.Aliases))
				for _, al := range n.Aliases {
					hashString(h, al.Name)
					hashString(h, al.From)
				}
			}
			acc ^= h.Sum64()
		}
	}
	return acc
}

func hashString(h hash.Hash, s string) {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(len(s)))
	_, _ = h.Write(b[:])
	_, _ = h.Write([]byte(s))
}

func hashInt(h hash.Hash, v int) {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(v))
	_, _ = h.Write(b[:])
}

func hashBool(h hash.Hash, v bool) {
	if v {
		_, _ = h.Write([]byte{1})
	} else {
		_, _ = h.Write([]byte{0})
	}
}

func hashStrings(h hash.Hash, ss []string) {
	hashInt(h, len(ss))
	for _, s := range ss {
		hashString(h, s)
	}
}

func profileFingerprint(sum *profile.Summary) [16]byte {
	h := fnv.New128a()
	hashInt(h, sum.SourceCount)
	hashString(h, sum.Day)
	hashString(h, sum.GeneratedAt)
	hashString(h, sum.Overview)
	hashStrings(h, sum.Recent)
	hashInt(h, len(sum.Sections))
	for _, sec := range sum.Sections {
		hashString(h, string(sec.Facet))
		hashString(h, sec.Summary)
		hashInt(h, len(sec.Points))
		for _, pt := range sec.Points {
			hashString(h, pt.Text)
		}
		hashStrings(h, sec.Subjects)
	}
	hashInt(h, len(sum.Sensitive))
	for _, sens := range sum.Sensitive {
		hashString(h, sens.Category)
		hashString(h, sens.Summary)
		hashString(h, sens.OriginSpace)
		hashInt(h, len(sens.Points))
	}
	var out [16]byte
	h.Sum(out[:0])
	return out
}

func extrasFingerprint(extras []Extra) [16]byte {
	h := fnv.New128a()
	hashInt(h, len(extras))
	for i := range extras {
		x := &extras[i]
		e := &x.Entry
		hashString(h, e.ID)
		hashString(h, e.Text)
		hashString(h, e.Facet)
		hashString(h, e.Status)
		hashString(h, e.OriginSpace)
		hashStrings(h, e.Categories)
		hashBool(h, e.Standing)
		hashInt(h, e.Rank)
		hashStrings(h, e.Subjects)
		hashString(h, x.Last)
		hashInt(h, x.Score)
		hashString(h, x.Kind)
		hashStrings(h, x.Evidence)
		hashString(h, x.L1Kind)
		hashBool(h, x.Hard)
		hashString(h, x.Polarity)
		hashString(h, x.Dimension)
		hashString(h, x.Group)
		hashInt(h, x.Quotes)
		hashString(h, x.Body)
		hashString(h, x.Suffix)
		hashStrings(h, x.CoveredIDs)
		hashInt(h, x.ViolationCount)
		hashBool(h, x.GuardrailExempt)
		if x.Prefix != "" || x.Situation != "" || x.Exception != "" || len(x.Poles) > 0 {
			hashString(h, x.Prefix)
			hashString(h, x.Situation)
			hashString(h, x.Exception)
			hashInt(h, len(x.Poles))
			for _, po := range x.Poles {
				hashString(h, po.Context)
				hashString(h, po.Choice)
			}
		}
	}
	var out [16]byte
	h.Sum(out[:0])
	return out
}

func ledgerFingerprint(items []entry.ResidentLedgerItem) [16]byte {
	h := fnv.New128a()
	hashInt(h, len(items))
	for i := range items {
		r := &items[i]
		hashString(h, r.ID)
		hashString(h, r.Kind)
		hashString(h, r.Scope)
		hashString(h, r.Polarity)
		hashString(h, r.Text)
		hashString(h, r.CompactText)
		hashString(h, r.Exception)
		hashString(h, r.Status)
		hashString(h, r.Origin)
		hashString(h, r.ConfirmedBy)
		hashString(h, r.HardReason)
		hashBool(h, r.GuardrailExempt)
		hashBool(h, r.StandingDisqualified)
		hashString(h, r.StandingDisqualifiedReason)
		hashBool(h, r.ReopenStandingQualified)
		hashBool(h, r.DemotedByConflict)
		hashBool(h, r.HotSlotEligible)
		hashString(h, r.PermissionPolarity)
		hashString(h, r.SupersedesRuleID)
		hashStrings(h, r.SupersedesRuleIDs)
		hashString(h, r.MemoryClassV06)
		hashInt(h, r.EvidenceCount)
		hashInt(h, r.ViolationCount)
		hashInt(h, r.RecentViol14d)
		hashInt(h, r.CounterCount)
		hashStrings(h, r.CoveredIDs)
		hashStrings(h, r.Categories)
		hashString(h, r.OriginSpace)
		hashStrings(h, r.Subjects)
		hashString(h, r.LastEvidenceAt)
		hashString(h, r.LastViolationAt)
		hashBool(h, r.UserEdited)
		hashStrings(h, r.Executors)
		hashBool(h, r.RecallQualified)
		hashInt(h, r.VisibilityTier)
		hashString(h, r.BackingFacet)
		hashString(h, r.Situation)
		hashString(h, r.Action)
		hashStrings(h, r.ScenarioTags)
		hashString(h, strconv.FormatFloat(r.RankScore, 'g', -1, 64))
		if len(r.Poles) > 0 {
			hashInt(h, len(r.Poles))
			for _, po := range r.Poles {
				hashString(h, po.When)
				hashString(h, po.Choice)
			}
		}
	}
	var out [16]byte
	h.Sum(out[:0])
	return out
}

func portraitFingerprint(views []*entry.PortraitExportView) [16]byte {
	h := fnv.New128a()
	hashInt(h, len(views))
	for _, pv := range views {
		if pv == nil {
			hashBool(h, false)
			continue
		}
		hashBool(h, true)
		hashString(h, pv.GeneratedAt)
		hashString(h, pv.DataThrough)
		hashString(h, pv.BioOverview)
		hashInt(h, len(pv.Claims))
		for i := range pv.Claims {
			c := &pv.Claims[i]
			hashString(h, c.ID)
			hashString(h, c.Dimension)
			hashString(h, c.Text)
			hashString(h, c.Status)
			hashString(h, c.SourceKind)
			hashString(h, c.Confidence)
			hashBool(h, c.GuardrailExempt)
			hashStrings(h, c.Categories)
			hashString(h, c.OriginSpace)
			hashStrings(h, c.EvidenceIDs)
			hashStrings(h, c.Subjects)
			hashString(h, c.UpdatedAt)
		}
	}
	var out [16]byte
	h.Sum(out[:0])
	return out
}

func peoplePortraitFingerprint(items []entry.PersonPortraitExport) [16]byte {
	h := fnv.New128a()
	hashInt(h, len(items))
	for i := range items {
		p := &items[i]
		hashString(h, p.Person)
		hashString(h, p.Name)
		hashStrings(h, p.Aliases)
		hashInt(h, len(p.DerivedAliases))
		for _, da := range p.DerivedAliases {
			hashString(h, da.Token)
			hashString(h, da.From)
			hashString(h, da.Evidence)
		}
		hashString(h, p.PortraitTier)
		hashBool(h, p.LocalOnly)
		hashStrings(h, p.Subjects)
		hashString(h, p.PortraitSummary)
		hashStrings(h, p.Facts)
		hashStrings(h, p.Commitments)
		hashString(h, p.Advice)
		hashStrings(h, p.Inferred)
		hashStrings(h, p.UserEvals)
		hashStrings(h, p.ReportedMentions)
		hashStrings(h, p.EvidenceIDs)
		hashString(h, p.OriginSpace)
		hashString(h, p.UpdatedAt)
	}
	var out [16]byte
	h.Sum(out[:0])
	return out
}

func clipDay(ts string) string {
	ts = strings.TrimSpace(ts)
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

func validSpace(space string) string {
	space = strings.TrimSpace(space)
	if isValidSpace(space) {
		return space
	}
	return ""
}

func appendUniqueBoundedSubjectKey(seen *[MaxSubjects]string, seenN *int, raw string) {
	if *seenN >= MaxSubjects {
		return
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return
	}
	isPS := isProjectScopeSubject(s)
	if hasProjectScopePrefix(s) && !isPS {
		return
	}
	clipped := clipUTF8Bytes(s, MaxSubject)
	if isPS {
		clipped = ProjectScopeSubject(s)
	}
	if clipped == "" {
		return
	}
	k := strings.ToLower(clipped)
	for i := 0; i < *seenN; i++ {
		if seen[i] == k {
			return
		}
	}
	seen[*seenN] = k
	*seenN++
}

func isTrackSubject(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case TrackPortrait, TrackLife, TrackWork:
		return true
	}
	return false
}

func canonicalTrackSubject(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case TrackPortrait:
		return TrackPortrait
	case TrackLife:
		return TrackLife
	case TrackWork:
		return TrackWork
	default:
		return ""
	}
}

func isPersonalLifeSpace(space string) bool {
	sp := strings.ToLower(strings.TrimSpace(space))
	if sp == "" {
		return false
	}
	switch sp {
	case "life", "life-space", "personal", "health", "family", "home", "private":
		return true
	}
	return strings.HasPrefix(sp, "life-") || strings.HasPrefix(sp, "personal-")
}

func isWorkPersonaType(typ string) bool {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "current_work", "在做的事", "role", "responsibility", "background", "career",
		"work", "job", "project", "team", "org", "company", "title", "position",
		"workspace", "work_style", "engineering",
		"角色", "职位", "职责", "岗位", "背景", "项目角色":
		return true
	}
	return false
}

func entryTrackTag(e *entry.Entry, originSpace string, hasProjectScope bool) string {
	return entryTrackTagWithSpaces(e, originSpace, hasProjectScope, nil)
}

func entryTrackTagWithSpaces(e *entry.Entry, originSpace string, hasProjectScope bool, spaceDomains map[string]string) string {
	if e == nil {
		return ""
	}
	dom := strings.ToLower(strings.TrimSpace(e.Domain))
	if dom == entry.Life || isLifeSpace(originSpace, spaceDomains) {
		return TrackLife
	}
	if e.Facet == entry.Persona && dom != entry.Work && !isWorkPersonaType(e.Type) && !hasProjectScope {
		return TrackLife
	}
	if hasProjectScope || e.Facet == entry.Tools || dom == entry.Work ||
		e.Facet == entry.World || e.Facet == entry.Workflow ||
		(e.Facet == entry.Persona && isWorkPersonaType(e.Type)) {
		return TrackWork
	}
	return ""
}

func personaPeopleTypeSynonyms(typ string) []string {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "interests", "interest", "hobby", "hobbies", "兴趣", "爱好", "非工作":
		return []string{"兴趣", "爱好", "非工作", "interests"}
	case "values", "value", "belief", "beliefs", "看重什么", "价值观", "信念":
		return []string{"价值观", "信念", "values"}
	case "habit", "habits", "routine", "lifestyle", "习惯", "作息":
		return []string{"习惯", "作息", "habit"}
	case "goal", "goals", "plan", "目标":
		return []string{"目标", "goal"}
	case "situation", "stage", "identity", "处境", "身份", "现状":
		return []string{"身份", "处境", "关于我", "个人"}
	case "看法", "view", "opinion", "thinking", "cognition", "思维", "认知":
		return []string{"思维风格", "看法", "认知"}
	case "communication", "style", "表达", "沟通":
		return []string{"沟通模式", "表达风格"}
	case "health", "sleep", "健康", "睡眠":
		return []string{"健康", "作息", "health"}
	case "emotion", "mood", "stress", "情绪", "压力":
		return []string{"情绪", "压力", "emotion"}
	case "family", "relationship", "relationships", "家庭", "关系", "亲友":
		return []string{"关系", "家庭", "relationships"}
	case "finance", "财务":
		return []string{"财务", "finance"}
	case "preference", "偏好":
		return []string{"偏好", "个人"}
	case "role", "career", "current_work", "在做的事":
		return []string{"身份", "工作"}
	default:
		return nil
	}
}

// collectBoundedSubjects deduplicates and bounds subjects to MaxSubjects (16) and MaxSubject (80 B).
// When inputs carry a valid "scope:project:<slug>" marker or a closed-set "track:*" marker,
// up to 1 slot each is strictly reserved so entity/occasion names can never crowd them out.
func collectBoundedSubjects(raws ...[]string) []string {
	var reservedProjectScope string
	var reservedTrack string
	for _, list := range raws {
		for _, s := range list {
			if reservedProjectScope == "" && isProjectScopeSubject(s) {
				if ps := ProjectScopeSubject(s); ps != "" {
					reservedProjectScope = ps
				}
			}
			if reservedTrack == "" && isTrackSubject(s) {
				if tr := canonicalTrackSubject(s); tr != "" {
					reservedTrack = tr
				}
			}
			if reservedProjectScope != "" && reservedTrack != "" {
				break
			}
		}
		if reservedProjectScope != "" && reservedTrack != "" {
			break
		}
	}

	var out []string
	var seen [MaxSubjects]string
	hasProjectScope := false
	hasTrack := false
	pendingReserved := func() int {
		n := 0
		if reservedProjectScope != "" && !hasProjectScope {
			n++
		}
		if reservedTrack != "" && !hasTrack {
			n++
		}
		return n
	}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len(out) >= MaxSubjects {
			return
		}
		isPS := isProjectScopeSubject(s)
		if hasProjectScopePrefix(s) && !isPS {
			// Generic or malformed project markers are never forwarded verbatim.
			return
		}
		isTr := isTrackSubject(s)
		clipped := clipUTF8Bytes(s, MaxSubject)
		if isPS {
			clipped = ProjectScopeSubject(s)
		} else if isTr {
			clipped = canonicalTrackSubject(s)
		}
		if clipped == "" {
			return
		}
		k := strings.ToLower(clipped)
		for i := 0; i < len(out); i++ {
			if seen[i] == k {
				return
			}
		}
		// Keep slots reserved for unplaced project-scope and track markers.
		need := pendingReserved()
		if (isPS && reservedProjectScope != "" && !hasProjectScope) ||
			(isTr && reservedTrack != "" && !hasTrack) {
			need--
		}
		if len(out)+need >= MaxSubjects {
			return
		}
		seen[len(out)] = k
		out = append(out, clipped)
		if isPS {
			hasProjectScope = true
		}
		if isTr {
			hasTrack = true
		}
	}
	for _, list := range raws {
		for _, s := range list {
			add(s)
		}
	}
	appendReserved := func(tok string, already bool) {
		if tok == "" || already || len(out) >= MaxSubjects {
			return
		}
		k := strings.ToLower(tok)
		for i := 0; i < len(out); i++ {
			if seen[i] == k {
				return
			}
		}
		seen[len(out)] = k
		out = append(out, tok)
	}
	appendReserved(reservedProjectScope, hasProjectScope)
	appendReserved(reservedTrack, hasTrack)
	return out
}

// clipUTF8Bytes truncates s to at most maxBytes UTF-8 bytes without splitting multi-byte runes.
func clipUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := 0
	for i := range s {
		if i > maxBytes {
			break
		}
		n = i
	}
	return s[:n]
}

// clipUTF8BytesEllipsis truncates s to at most maxBytes UTF-8 bytes, appending "…" when truncated.
func clipUTF8BytesEllipsis(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	const ell = "…"
	if maxBytes <= len(ell) {
		return clipUTF8Bytes(s, maxBytes)
	}
	return strings.TrimRight(clipUTF8Bytes(s, maxBytes-len(ell)), " 、，,.;；:|") + ell
}

// maxPersonEntryBytes keeps person:fact and person:portrait bodies compact (<= 280 B each)
// so Hub decisions_query (3,072 B truncation window) reliably fits multiple entities/people in one answer.
const (
	maxPersonEntryBytes       = 280
	maxPersonExtraProjSubject = 3
)

// formatBoundedPersonText joins prefix + parts with " | " under a strict UTF-8 byte budget using water-filling
// across parts so shorter sections keep full text and longer sections trim fairly without dropping later sections.
func formatBoundedPersonText(prefix string, parts []string, maxBytes int) string {
	if len(parts) == 0 {
		return ""
	}
	const sep = " | "
	joined := prefix + strings.Join(parts, sep)
	if len(joined) <= maxBytes {
		return joined
	}
	// If prefix itself is unusually long, bound prefix while leaving room for body.
	if len(prefix) > maxBytes/2 {
		prefix = clipUTF8BytesEllipsis(prefix, maxBytes/2)
	}
	avail := maxBytes - len(prefix) - len(sep)*(len(parts)-1)
	if avail <= 0 {
		return clipUTF8BytesEllipsis(joined, maxBytes)
	}
	// Water-filling allocation: parts shorter than the fair share take only what they need,
	// redistributing unused bytes to longer parts.
	caps := make([]int, len(parts))
	fixed := make([]bool, len(parts))
	rem := avail
	remCount := len(parts)
	for remCount > 0 {
		share := rem / remCount
		progressed := false
		for i, p := range parts {
			if fixed[i] {
				continue
			}
			if len(p) <= share {
				caps[i] = len(p)
				fixed[i] = true
				rem -= len(p)
				remCount--
				progressed = true
			}
		}
		if !progressed {
			extra := rem % remCount
			for i := range parts {
				if fixed[i] {
					continue
				}
				c := share
				if extra > 0 {
					c++
					extra--
				}
				caps[i] = c
				fixed[i] = true
			}
			break
		}
	}
	clipped := make([]string, len(parts))
	for i, p := range parts {
		clipped[i] = clipUTF8BytesEllipsis(p, caps[i])
	}
	out := prefix + strings.Join(clipped, sep)
	if len(out) > maxBytes {
		return clipUTF8BytesEllipsis(out, maxBytes)
	}
	return out
}

func personDerivedAliases(st *store.State) map[string][]entry.DerivedAlias {
	if st == nil {
		return nil
	}
	if st.Graph != nil {
		return graph.PersonDerivedAliasesFromGraph(st)
	}
	if gh := st.GraphHotIndex(); gh != nil && len(gh.PersonAliases) > 0 {
		return gh.PersonAliases
	}
	return nil
}

// AttachDerivedAliases returns a shallow copy of items with read-only graph DerivedAliases attached from st.
// It NEVER mutates st, st.Contacts, Contact.Aliases, or any input item's Aliases slice.
func AttachDerivedAliases(st *store.State, items []entry.PersonPortraitExport) []entry.PersonPortraitExport {
	if len(items) == 0 {
		return items
	}
	out := make([]entry.PersonPortraitExport, len(items))
	copy(out, items)
	byPerson := personDerivedAliases(st)
	if len(byPerson) == 0 {
		return out
	}
	for i := range out {
		derived := byPerson[out[i].Person]
		if len(derived) == 0 {
			continue
		}
		merged := slices.Clone(out[i].DerivedAliases)
		seen := map[string]bool{}
		for _, da := range merged {
			if k := strings.ToLower(strings.TrimSpace(da.Token)); k != "" {
				seen[k] = true
			}
		}
		for _, da := range derived {
			if k := strings.ToLower(strings.TrimSpace(da.Token)); k != "" && !seen[k] {
				seen[k] = true
				merged = append(merged, da)
			}
		}
		out[i].DerivedAliases = merged
	}
	return out
}

// ledgerPoolItems converts v0.5 ResidentLedgerItems into memory.entries items, honoring standing winners,
// guardrail exemption, ops-runbook recall rank, and sensitive scene gating.
func ledgerPoolItems(st *store.State, items []entry.ResidentLedgerItem, stand map[string]standing, seenIDs map[string]bool) []item {
	return ledgerPoolItemsWithUnifiedSpaces(st, items, stand, seenIDs, false, exitline.Options{}, "", nil, nil, false, false, nil)
}

func ledgerPoolItemsWithUnified(st *store.State, items []entry.ResidentLedgerItem, stand map[string]standing, seenIDs map[string]bool, unifiedLine bool, uOpts exitline.Options, asOfDay string, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool, enrichAppSubjects bool) []item {
	return ledgerPoolItemsWithUnifiedSpaces(st, items, stand, seenIDs, unifiedLine, uOpts, asOfDay, session, claimsSrc, wireBacking, enrichAppSubjects, nil)
}

func ledgerPoolItemsWithUnifiedSpaces(st *store.State, items []entry.ResidentLedgerItem, stand map[string]standing, seenIDs map[string]bool, unifiedLine bool, uOpts exitline.Options, asOfDay string, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool, enrichAppSubjects bool, spaceDomains map[string]string) []item {
	if len(items) == 0 {
		return nil
	}
	effSrc := memsrcClaimsSource(st, claimsSrc)
	recallTier1On := ledger.RecallTier1Enabled()
	resolvedAsOf, _ := resolveAsOf(asOfDay)
	ledgerRenderCtx := pageRenderCtx{spaceDomains: spaceDomains}
	getProjIndex := func() *projectSlugIndex {
		if st == nil {
			return nil
		}
		return ledgerRenderCtx.projectIndex(st)
	}
	out := make([]item, 0, len(items))
	superseded := entry.BuildSupersededRuleSet(items)
	localSeen := map[string]bool{}
	for _, r := range items {
		if entry.IsResidentLedgerItemSuperseded(r, superseded) {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(r.Status))
		tier1 := recallTier1On && (r.VisibilityTier == 1 || (r.VisibilityTier == 0 && r.RecallQualified))
		var wireStatus string
		switch status {
		case entry.LedgerStatusActive, entry.LedgerStatusHard:
			wireStatus = "active"
		case entry.LedgerStatusProposed:
			if recallTier1On && (r.RecallQualified || r.VisibilityTier > 0) {
				wireStatus = "active"
			} else {
				wireStatus = "candidate"
			}
		default:
			continue // demoted and retired ledger rules never enter memory.entries
		}
		id := ledgerItemID(st, r)
		if id == "" || seenIDs[id] || localSeen[id] {
			continue
		}
		rawText := r.EffectiveText()
		if rawText == "" {
			continue
		}
		localSeen[id] = true

		text := rawText + ledgerExceptionSuffix(r.Exception)
		var reading *settle.ClaimsReading
		if unifiedLine && stand == nil {
			var uText string
			var keep bool
			if tier1 && !r.HotSlotEligible && strings.TrimSpace(r.Situation) != "" {
				uText, reading, keep = formatLedgerRecallWithSituationResolved(st, id, r, uOpts, effSrc)
			} else {
				uText, reading, keep = formatLedgerRecallUnifiedReadingResolved(st, id, r, uOpts, effSrc)
			}
			if !keep {
				continue
			}
			if !wireBacking && effSrc.Active() && !claimsRecallAllowBackingResolved(st, id, r.CoveredIDs, asOfDay, session, effSrc) {
				continue
			}
			text = uText
		} else if !unifiedLine && !wireBacking && stand == nil && effSrc.Active() {
			if !claimsRecallAllowBackingResolved(st, id, r.CoveredIDs, asOfDay, session, effSrc) {
				continue
			}
		}
		kind := strings.ToLower(strings.TrimSpace(r.Kind))
		ops := isLedgerOpsRunbook(r)
		cats := ledgerEffectiveCategories(r)
		space := ledgerEffectiveOriginSpace(r)

		facet := string(entry.Interaction)
		switch {
		case ops:
			facet = string(entry.Tools)
		case kind == entry.LedgerKindGuardrail || kind == entry.LedgerKindCognitivePattern:
			facet = string(entry.Persona)
		case kind == entry.LedgerKindPrinciple:
			facet = string(entry.Judgement)
		}
		legacyFacet := facet
		if recallTier1On && facetRe.MatchString(strings.TrimSpace(r.BackingFacet)) {
			// Recover the actual backing L0 facet instead of treating every rule
			// as interaction. The ledger only sets this for recall-active items.
			facet = strings.TrimSpace(r.BackingFacet)
		}

		rank := 910
		switch {
		case tier1:
			score := min(1, max(0, r.RankScore))
			rank = 860 + int(35*score+0.5)
			if status == entry.LedgerStatusProposed {
				if bonus, ok := recentLedgerCorrectionRecallBonus(st, r, resolvedAsOf, true); ok && bonus > 0 && rank < recentLedgerCorrectionRankCap {
					scaled := (recentLedgerCorrectionRankCap - rank) * bonus / recentCorrectionMaxBonus
					if scaled == 0 {
						scaled = 1
					}
					rank = min(recentLedgerCorrectionRankCap, rank+scaled)
				}
			}
		case status == entry.LedgerStatusHard:
			rank = 945
		case kind == entry.LedgerKindGuardrail:
			rank = 935
		case len(cats) > 0 || space != "":
			rank = 900
		case ops:
			rank = 880
		}

		var scopeTags []string
		var projectScopeTags []string
		sc := strings.TrimSpace(r.Scope)
		isGlobal := isGlobalLedgerScope(sc)
		isGenericProj := false
		isRuntimeOrObjectScope := false
		universalReading := false
		if !isGlobal {
			isProjectScope := hasASCIIFoldPrefix(sc, "project:") || hasASCIIFoldPrefix(sc, ProjectScopePrefix)
			isRuntimeOrObjectScope = hasASCIIFoldPrefix(sc, "runtime:") || hasASCIIFoldPrefix(sc, "object:")
			if isRuntimeOrObjectScope {
				universalReading = readingIsUniversalPlace(reading)
			}
			bare := stripLedgerScopePrefixes(sc)
			if isProjectScope && NormalizeProjectSlug(bare) == "" {
				isGenericProj = true
			}
			if bare != "" {
				scopeTags = append(scopeTags, bare)
				if isProjectScope && !isGenericProj {
					if canonical := canonicalRegisteredProjectSlug(bare, getProjIndex()); canonical != "" {
						if ps := ProjectScopeSubject(canonical); ps != "" {
							projectScopeTags = append(projectScopeTags, ps)
						}
					}
				} else if isRuntimeOrObjectScope && !universalReading {
					if canonical := ledgerRenderCtx.matchProjectSlug(st, bare); canonical != "" {
						if ps := ProjectScopeSubject(canonical); ps != "" {
							projectScopeTags = append(projectScopeTags, ps)
						}
					}
				}
			}
		}
		blockProjectScopes := isGlobal || isGenericProj || (isRuntimeOrObjectScope && universalReading)
		var enriched []string
		enrichInput := rawText
		if r.Exception != "" {
			enrichInput = rawText + " " + r.Exception
		}
		enrichUserOwnedSubjects(enrichInput, func(s string) { enriched = append(enriched, s) })
		ruleSubjects := r.Subjects
		if len(r.Subjects) > 0 {
			for _, s := range r.Subjects {
				if hasProjectScopePrefix(s) {
					var pidx *projectSlugIndex
					if !blockProjectScopes {
						pidx = getProjIndex()
					}
					ruleSubjects = filterLedgerRuleSubjects(r.Subjects, blockProjectScopes, projectScopeTags, pidx)
					break
				}
			}
		}
		// A proposed rule reaches standing only through Band 0: compileStanding admits it when the ledger marked it
		// HotSlotEligible (which already applies the shadow switch), exactly as a candidate L0 Fast-Path entry.
		liveOrHot := wireStatus == "active" || (status == entry.LedgerStatusProposed && r.HotSlotEligible)
		allowStandingWinner := true
		if !stand[id].prequalified && recallTier1On && (tier1 || r.StandingDisqualified) && !r.HotSlotEligible {
			// Recall-active and otherwise disqualified rules never capture a
			// permanent standing slot. Only the existing Band 0 hot path may
			// promote a proposed rule temporarily.
			allowStandingWinner = false
		}
		var standingCand standing
		isStandingWinner := false
		if liveOrHot && allowStandingWinner && !ops && (r.GuardrailExempt || (len(cats) == 0 && space == "")) {
			standingCand, isStandingWinner = stand[id]
		}
		var ledgerSpaceTrack []string
		if recallTier1On {
			if sp := validSpace(space); sp != "" {
				ledgerSpaceTrack = append(ledgerSpaceTrack, SpaceSubjectPrefix+sp)
			}
			switch {
			case isLifeSpace(space, spaceDomains):
				ledgerSpaceTrack = append(ledgerSpaceTrack, "life", "生活", TrackLife)
			case ops || len(projectScopeTags) > 0 || facet == string(entry.Tools) || facet == string(entry.Workflow) || facet == string(entry.World):
				ledgerSpaceTrack = append(ledgerSpaceTrack, TrackWork)
			}
		}
		var subjs []string
		if isStandingWinner || !tier1 {
			subjs = collectBoundedSubjects(ruleSubjects, scopeTags, enriched, projectScopeTags, ledgerSpaceTrack)
		} else {
			scenarioWords := entry.ScenarioSubjects(r.ScenarioTags)
			var prefixSeen [MaxSubjects]string
			prefixSeenN := 0
			for _, s := range scenarioWords {
				appendUniqueBoundedSubjectKey(&prefixSeen, &prefixSeenN, s)
			}
			for _, s := range scopeTags {
				appendUniqueBoundedSubjectKey(&prefixSeen, &prefixSeenN, s)
			}
			for _, s := range projectScopeTags {
				appendUniqueBoundedSubjectKey(&prefixSeen, &prefixSeenN, s)
			}
			skipRuleProjInSeed := !blockProjectScopes && len(projectScopeTags) == 0
			for _, s := range ruleSubjects {
				if skipRuleProjInSeed && hasProjectScopePrefix(s) {
					continue
				}
				appendUniqueBoundedSubjectKey(&prefixSeen, &prefixSeenN, s)
			}
			for _, s := range enriched {
				appendUniqueBoundedSubjectKey(&prefixSeen, &prefixSeenN, s)
			}
			backingSubjects, unanimousBackingProject := backingSubjectsForLedgerFiltered(st, r.CoveredIDs, &ledgerRenderCtx, blockProjectScopes, projectScopeTags, &prefixSeen, prefixSeenN)
			// When a non-global runtime/object rule has no own project scope, prevent stale
			// non-unanimous scope:project:* markers in r.Subjects from locking it to one project.
			if !blockProjectScopes && len(projectScopeTags) == 0 && len(r.CoveredIDs) > 0 && len(ruleSubjects) > 0 {
				var allowed []string
				if unanimousBackingProject != "" {
					allowed = []string{unanimousBackingProject}
				}
				ruleSubjects = filterLedgerRuleSubjects(ruleSubjects, unanimousBackingProject == "", allowed, getProjIndex())
			}
			// Explicit project scope tags precede backing-derived subjects so backing entries
			// cannot crowd out or hijack the reserved project-scope slot.
			subjs = collectBoundedSubjects(scenarioWords, scopeTags, projectScopeTags, ruleSubjects, enriched, backingSubjects, ledgerSpaceTrack)
		}

		e := Entry{
			ID:            id,
			Text:          clip(text, MaxText),
			Facet:         facet,
			Status:        wireStatus,
			OriginSpace:   space,
			Categories:    cats[:min(len(cats), MaxCats)],
			Standing:      false,
			Rank:          rank,
			Subjects:      subjs,
			ruleExecutors: slices.Clone(r.Executors),
		}
		if enrichAppSubjects && !blockProjectScopes && readingHasLimitedProject(reading) {
			bare, scoped := extractRecallProjectSubjectsWithIndex(reading, getProjIndex())
			if len(bare) > 0 || len(scoped) > 0 {
				e.Subjects = collectBoundedSubjects(e.Subjects, bare, scoped)
			}
		}
		if isStandingWinner {
			e.Standing = true
			e.Rank = standingCand.rank
			e.Text = clip(standingCand.text, MaxText)
			if standingCand.who != nil {
				e.ruleExecutors = slices.Clone(standingCand.who)
			}
			e.Categories = nil
			e.OriginSpace = ""
			// Band 0 and permanent standing winners keep the exact legacy
			// wire facet and subjects, independent of recall enrichment. Their
			// wire status is active because Hub only reports active entries onward.
			e.Facet = legacyFacet
			e.Status = "active"
		}
		lastDay := clipDay(r.LastEvidenceAt)
		if lv := clipDay(r.LastViolationAt); lv > lastDay {
			lastDay = lv
		}
		out = append(out, item{x: &e, standing: e.Standing, rank: e.Rank, last: lastDay, backingIDs: r.CoveredIDs, poolStatus: wireStatus})
	}
	return out
}

// backingSubjectsForLedgerFiltered reuses the canonical L0 subject projection for the
// entries covered by a recall-active ledger rule while enforcing strict project-scope
// isolation:
//   - When blockProjectScopes is true (global or pure generic project rules), no scope:project:*
//     marker is inherited from backing entries.
//   - When allowedProjectScopes is non-empty (rule owns explicit project scope(s)), foreign
//     scope:project:* markers from backing entries are stripped.
//   - Otherwise (unregistered runtime/object rule with no own project scope), a scope:project:*
//     marker is inherited only when every live backing entry unanimously carries the exact same
//     single canonical project scope.
func backingSubjectsForLedgerFiltered(st *store.State, ids []string, renderCtx *pageRenderCtx, blockProjectScopes bool, allowedProjectScopes []string, prefixSeen *[MaxSubjects]string, prefixSeenN int) (out []string, unanimousProject string) {
	if st == nil || len(ids) == 0 {
		return nil, ""
	}
	consistent := !blockProjectScopes && len(allowedProjectScopes) == 0
	seenSubjN := prefixSeenN
	if !consistent && seenSubjN >= MaxSubjects {
		return nil, ""
	}
	seen := make(map[string]bool, min(len(ids), 64))
	liveCount := 0
	includeProjectScopes := !blockProjectScopes
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		e := st.Entries[id]
		if e == nil {
			if base := baseLineageID(id); base != "" {
				e = st.Entries[base]
			}
		}
		if e == nil || !e.Live() || seen[e.ID] {
			continue
		}
		seen[e.ID] = true
		liveCount++
		entrySubjs := subjectsWithCtxOpts(st, e, true, renderCtx, includeProjectScopes, includeProjectScopes)
		var entryProjects []string
		for _, s := range entrySubjs {
			if !hasProjectScopePrefix(s) {
				if seenSubjN < MaxSubjects {
					out = append(out, s)
					if prefixSeen != nil {
						appendUniqueBoundedSubjectKey(prefixSeen, &seenSubjN, s)
					}
				}
				continue
			}
			if blockProjectScopes {
				continue
			}
			ps := ProjectScopeSubject(s)
			if ps == "" {
				continue
			}
			if len(allowedProjectScopes) > 0 {
				if slices.Contains(allowedProjectScopes, ps) {
					out = append(out, ps)
					if prefixSeen != nil {
						appendUniqueBoundedSubjectKey(prefixSeen, &seenSubjN, ps)
					}
				}
				continue
			}
			if !slices.Contains(entryProjects, ps) {
				entryProjects = append(entryProjects, ps)
			}
		}
		if consistent {
			if len(entryProjects) != 1 {
				consistent = false
				unanimousProject = ""
			} else if unanimousProject == "" {
				unanimousProject = entryProjects[0]
			} else if unanimousProject != entryProjects[0] {
				consistent = false
				unanimousProject = ""
			}
		}
		if !consistent && seenSubjN >= MaxSubjects {
			break
		}
	}
	if !consistent || liveCount == 0 {
		unanimousProject = ""
	}
	if unanimousProject != "" {
		out = append(out, unanimousProject)
	}
	return out, unanimousProject
}

// formatLedgerRecallWithSituationResolved is the same unified recall path as the
// shared ledger adapter, with the lossless inherited carrier situation attached.
// exitline gives an explicit synthesized-carrier situation precedence over member
// group situations, so one concise clause is rendered instead of duplicated tails.
func formatLedgerRecallWithSituationResolved(st *store.State, id string, r entry.ResidentLedgerItem, opts exitline.Options, effSrc *exitline.ClaimsSource) (string, *settle.ClaimsReading, bool) {
	if opts.ReadCache == nil && effSrc != nil && effSrc.ReadCache != nil {
		opts.ReadCache = effSrc.ReadCache
	}
	covIDs := expandLineageIDs(st, r.CoveredIDs)
	itemBacking := covIDs
	if effSrc.Active() {
		itemBacking = normalizeLineageIDsForClaims(st, r.CoveredIDs)
	}
	it := ledgerItemToExitItemWithResolvedSource(st, id, "", "", r, itemBacking, settle.ClaimsContext{}, effSrc)
	it.Situation = strings.TrimSpace(r.Situation)
	if effSrc != nil && len(effSrc.Pairs) > 0 {
		it.SideBySideNote = effSrc.SideBySideNoteFor(id, covIDs, opts.Lang)
	}
	res := memsrcFormatLine(it, opts)
	if res.Dropped || res.Text == "" {
		return "", nil, false
	}
	logHardLineProtectedTrimmed(res)
	return res.Text, it.Reading, true
}

var portraitDimMeta = map[string]struct {
	title        string
	rank         int
	subjects     []string
	recallExtras []string
}{
	entry.PortraitDimGuardrails:             {title: "我的画像·防误读边界", rank: 988, subjects: []string{"我的画像", "防误读边界", "护栏", "边界", "portrait", "guardrails"}, recallExtras: []string{"个人", "关于我", "画像", TrackPortrait}},
	entry.PortraitDimIdentityStage:          {title: "我的画像·身份与转型处境", rank: 985, subjects: []string{"我的画像", "我是谁", "身份", "处境", "关于我", "portrait", "identity"}, recallExtras: []string{"个人", "生活", "life", "画像", TrackPortrait}},
	entry.PortraitDimValuesBeliefs:          {title: "我的画像·价值观与信念", rank: 975, subjects: []string{"我的画像", "我是谁", "价值观", "信念", "原则", "portrait", "values"}, recallExtras: []string{"个人", "关于我", "生活", "life", "画像", TrackPortrait}},
	entry.PortraitDimThinkingDecision:       {title: "我的画像·思维与决策风格", rank: 975, subjects: []string{"我的画像", "思维风格", "决策风格", "判断方式", "portrait", "thinking", "decision"}, recallExtras: []string{"个人", "关于我", "画像", TrackPortrait}},
	entry.PortraitDimCommunicationCognition: {title: "我的画像·沟通与认知模式", rank: 980, subjects: []string{"我的画像", "沟通模式", "认知模式", "表达风格", "portrait", "communication"}, recallExtras: []string{"个人", "关于我", "画像", TrackPortrait}},
	entry.PortraitDimNonWorkInterests:       {title: "我的画像·非工作特质与兴趣", rank: 965, subjects: []string{"我的画像", "兴趣", "爱好", "非工作", "portrait", "interests"}, recallExtras: []string{"个人", "关于我", "生活", "life", "画像", TrackPortrait, TrackLife}},
	entry.PortraitDimEmotionStress:          {title: "我的画像·情绪与压力模式", rank: 920, subjects: []string{"我的画像", "情绪", "压力", "心理", "portrait", "emotion"}, recallExtras: []string{"个人", "生活", "life", "画像", TrackPortrait}},
	entry.PortraitDimRelationshipsFamily:    {title: "我的画像·关系与家庭", rank: 920, subjects: []string{"我的画像", "关系", "家庭", "亲友", "portrait", "relationships"}, recallExtras: []string{"个人", "生活", "life", "画像", TrackPortrait}},
	entry.PortraitDimHealthLifestyle:        {title: "我的画像·健康与作息", rank: 920, subjects: []string{"我的画像", "健康", "作息", "睡眠", "portrait", "health"}, recallExtras: []string{"个人", "生活", "life", "画像", TrackPortrait}},
	entry.PortraitDimFinanceLegal:           {title: "我的画像·财务与身份事务", rank: 920, subjects: []string{"我的画像", "财务", "身份事务", "税务", "portrait", "finance"}, recallExtras: []string{"个人", "生活", "life", "画像", TrackPortrait}},
}

func splitPortraitSentences(s string) []string {
	var out []string
	start := 0
	runes := []rune(s)
	byteOff := make([]int, len(runes)+1)
	off := 0
	for i, r := range runes {
		byteOff[i] = off
		off += utf8.RuneLen(r)
	}
	byteOff[len(runes)] = off
	for i, r := range runes {
		endSentence := false
		switch r {
		case '。', '！', '？', '；':
			endSentence = true
		case '.', '!', '?', ';':
			if i+1 == len(runes) || runes[i+1] == ' ' || runes[i+1] == '\t' || runes[i+1] == '\n' {
				endSentence = true
			}
		}
		if endSentence {
			seg := strings.TrimSpace(s[start:byteOff[i+1]])
			if seg != "" {
				out = append(out, seg)
			}
			start = byteOff[i+1]
		}
	}
	if tail := strings.TrimSpace(s[start:]); tail != "" {
		out = append(out, tail)
	}
	return out
}

func trimPortraitOverviewBytes(prefix, bio string, maxBytes int) string {
	bio = strings.TrimSpace(bio)
	if bio == "" {
		return ""
	}
	full := prefix + bio
	if maxBytes <= 0 || len(full) <= maxBytes {
		return full
	}
	avail := maxBytes - len(prefix)
	if avail <= 0 {
		return clipUTF8Bytes(prefix, maxBytes)
	}
	sentences := splitPortraitSentences(bio)
	var b strings.Builder
	for _, s := range sentences {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		sep := ""
		if b.Len() > 0 {
			prev := b.String()
			if !strings.HasSuffix(prev, "。") && !strings.HasSuffix(prev, "！") &&
				!strings.HasSuffix(prev, "？") && !strings.HasSuffix(prev, "；") {
				sep = " "
			}
		}
		if b.Len()+len(sep)+len(s) > avail {
			break
		}
		b.WriteString(sep)
		b.WriteString(s)
	}
	if b.Len() > 0 {
		return prefix + b.String()
	}
	const ell = "…"
	if avail <= len(ell) {
		return prefix + clipUTF8Bytes(bio, avail)
	}
	return prefix + strings.TrimRight(clipUTF8Bytes(bio, avail-len(ell)), " ,;；，、") + ell
}

type portraitCardClaim struct {
	claimID    string
	text       string
	tail       string
	subjects   []string
	backingIDs []string
	last       string
	topicKey   string
}

type portraitCard struct {
	anchorID   string
	text       string
	subjects   []string
	backingIDs []string
	last       string
}

// PortraitDimCardID returns the content-derived stable sub-card ID
// ("portrait:dim:<dim>:<8hex>") for a general portrait dimension card.
func PortraitDimCardID(dim, anchorID string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(dim))))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(anchorID)))
	hex := strconv.FormatUint(uint64(uint32(h.Sum64())), 16)
	if len(hex) < 8 {
		hex = strings.Repeat("0", 8-len(hex)) + hex
	}
	return "portrait:dim:" + dim + ":" + hex
}

func portraitClaimTopicKey(dim string, dimSubjects []string, claimSubjects []string) string {
	if len(claimSubjects) == 0 {
		return ""
	}
	generic := make(map[string]bool, len(dimSubjects)+4)
	generic["我的画像"] = true
	generic["portrait"] = true
	generic[strings.ToLower(strings.TrimSpace(dim))] = true
	for _, s := range dimSubjects {
		generic[strings.ToLower(strings.TrimSpace(s))] = true
	}
	for _, s := range claimSubjects {
		t := strings.TrimSpace(s)
		if t == "" {
			continue
		}
		k := strings.ToLower(t)
		if generic[k] || strings.HasPrefix(k, "track:") || strings.HasPrefix(k, "scope:") {
			continue
		}
		return k
	}
	return ""
}

func looksLikePortraitApplicabilityTail(inner string) bool {
	low := strings.ToLower(strings.TrimSpace(inner))
	if low == "" {
		return false
	}
	for _, cue := range []string{
		"适用", "仅限", "不适用", "例外", "情境", "两端", "并排", "范围", "出自",
		"applies:", "except:", "situation:", "poles:", "note:",
		"only in", "not in", "scope unverified", "actor unverified",
	} {
		if strings.Contains(low, cue) {
			return true
		}
	}
	return false
}

// splitPortraitBodyAndTail splits a trailing unified-line applicability or
// citation tail (such as "（适用：…）", "（仅限：…；不适用：…）", "〔出自…〕", or
// " (Applies: ...)") from the claim body so clipping can shrink only the body
// without ever silently discarding scope restrictions.
func splitPortraitBodyAndTail(part string) (body, tail string) {
	s := strings.TrimRight(strings.TrimSpace(part), "。.;；")
	if s == "" {
		return "", ""
	}
	// Peel one or more trailing applicability/citation parenthetical blocks.
	cur := s
	var tails []string
	for {
		trimmed := strings.TrimRight(cur, " \t")
		matched := false
		for _, pair := range [][2]string{
			{"（", "）"},
			{"〔", "〕"},
			{"(", ")"},
		} {
			openTok, closeTok := pair[0], pair[1]
			if !strings.HasSuffix(trimmed, closeTok) {
				continue
			}
			idx := strings.LastIndex(trimmed, openTok)
			if idx <= 0 {
				continue
			}
			inner := trimmed[idx+len(openTok) : len(trimmed)-len(closeTok)]
			if !looksLikePortraitApplicabilityTail(inner) {
				continue
			}
			seg := trimmed[idx:]
			prefix := trimmed[:idx]
			if openTok == "(" && strings.HasSuffix(prefix, " ") {
				seg = " " + seg
				prefix = strings.TrimRight(prefix, " ")
			}
			tails = append([]string{seg}, tails...)
			cur = strings.TrimRight(prefix, "。.;； ")
			matched = true
			break
		}
		if !matched {
			break
		}
	}
	if len(tails) == 0 {
		return s, ""
	}
	return cur, strings.Join(tails, "")
}

func shrinkPortraitBodyText(body string, avail int) string {
	body = strings.TrimRight(strings.TrimSpace(body), "。.;；")
	if avail <= 0 {
		return ""
	}
	if len(body) <= avail {
		return body
	}
	// Try fitting complete leading sentences first so Chinese/English prose
	// stays grammatical whenever a sentence boundary fits.
	sentences := splitPortraitSentences(body)
	if len(sentences) > 1 {
		var b strings.Builder
		for _, seg := range sentences {
			seg = strings.TrimSpace(seg)
			if seg == "" {
				continue
			}
			sep := ""
			if b.Len() > 0 {
				prev := b.String()
				if !strings.HasSuffix(prev, "。") && !strings.HasSuffix(prev, "！") &&
					!strings.HasSuffix(prev, "？") && !strings.HasSuffix(prev, "；") {
					sep = " "
				}
			}
			if b.Len()+len(sep)+len(seg) > avail {
				break
			}
			b.WriteString(sep)
			b.WriteString(seg)
		}
		if b.Len() > 0 {
			return strings.TrimRight(b.String(), "。.;；")
		}
	}
	const ell = "…"
	if avail <= len(ell) {
		return clipUTF8Bytes(body, avail)
	}
	return strings.TrimRight(clipUTF8Bytes(body, avail-len(ell)), " ,;；，、。.") + ell
}

func clipPortraitCardPartWithTail(part, explicitTail string, maxBody int) string {
	body := strings.TrimRight(strings.TrimSpace(part), "。.;；")
	tail := strings.TrimSpace(explicitTail)
	if tail == "" {
		body, tail = splitPortraitBodyAndTail(body)
	} else {
		if strings.HasPrefix(tail, "(") && body != "" {
			tail = " " + tail
		}
	}
	if body == "" && tail == "" {
		return ""
	}
	full := body + tail
	if maxBody <= 0 || len(full) <= maxBody {
		return full
	}
	if tail == "" {
		return shrinkPortraitBodyText(body, maxBody)
	}
	// Preserve the entire applicability tail whenever body still has meaningful room.
	if len(tail)+16 <= maxBody {
		shrunk := shrinkPortraitBodyText(body, maxBody-len(tail))
		if shrunk != "" {
			return shrunk + tail
		}
	}
	// Extreme case: tail itself nearly fills or exceeds maxBody. Keep a readable
	// body prefix plus an explicit scope notice so scope limits are never silently dropped.
	notice := "（范围见详情）"
	if strings.HasPrefix(strings.TrimSpace(tail), "(") {
		notice = " (scope details in metadata)"
	}
	if len(notice)+12 <= maxBody {
		shrunk := shrinkPortraitBodyText(body, maxBody-len(notice))
		if shrunk != "" {
			return shrunk + notice
		}
	}
	return shrinkPortraitBodyText(full, maxBody)
}

func clipPortraitCardPart(part string, maxBody int) string {
	return clipPortraitCardPartWithTail(part, "", maxBody)
}

// buildPortraitGeneralCards packs general-dimension portrait claims into
// lightweight cards strictly bounded by maxBytes (450 B, or 420 B when wire
// applicability backing reserves headroom for Hub provenance tails). When all
// claims fit in one card, original claim order is preserved verbatim; when
// splitting is required, claims sharing a specific sub-topic subject are grouped
// together so each emitted card stays topically cohesive, carries its own
// focused subjects, and derives a stable anchorID from its first claim.
func buildPortraitGeneralCards(title string, claims []portraitCardClaim, fallbackDay string, maxBytes int) []portraitCard {
	if len(claims) == 0 {
		return nil
	}
	prefix := title + "："
	const sep = "；"
	const suffix = "。"
	maxBody := maxBytes - len(prefix) - len(suffix)
	if maxBody < 32 {
		maxBody = 32
	}

	claimAnchor := func(cl portraitCardClaim, rendered string) string {
		if id := strings.TrimSpace(cl.claimID); id != "" {
			return id
		}
		if q := norm.Q(rendered); q != "" {
			return q
		}
		return strings.TrimSpace(cl.text)
	}

	// Fast path: if all claims fit inside one single card, preserve exact original order.
	totalBody := 0
	rawParts := make([]string, 0, len(claims))
	for i, cl := range claims {
		part := strings.TrimRight(strings.TrimSpace(cl.text), "。.;；")
		if cl.tail != "" {
			if strings.HasPrefix(strings.TrimSpace(cl.tail), "(") && part != "" {
				part += " " + strings.TrimSpace(cl.tail)
			} else {
				part += strings.TrimSpace(cl.tail)
			}
		}
		rawParts = append(rawParts, part)
		if i > 0 {
			totalBody += len(sep)
		}
		totalBody += len(part)
	}
	if totalBody <= maxBody {
		var subjs, backing []string
		last := fallbackDay
		anchor := ""
		for i, cl := range claims {
			if anchor == "" {
				anchor = claimAnchor(cl, rawParts[i])
			}
			subjs = append(subjs, cl.subjects...)
			backing = append(backing, cl.backingIDs...)
			if cl.last > last {
				last = cl.last
			}
		}
		return []portraitCard{{
			anchorID:   anchor,
			text:       prefix + strings.Join(rawParts, sep) + suffix,
			subjects:   subjs,
			backingIDs: backing,
			last:       last,
		}}
	}

	// Sub-topic grouping in deterministic first-seen topic order.
	var topicOrder []string
	byTopic := make(map[string][]portraitCardClaim, len(claims))
	for _, cl := range claims {
		tk := cl.topicKey
		if _, exists := byTopic[tk]; !exists {
			topicOrder = append(topicOrder, tk)
		}
		byTopic[tk] = append(byTopic[tk], cl)
	}
	ordered := make([]portraitCardClaim, 0, len(claims))
	for _, tk := range topicOrder {
		ordered = append(ordered, byTopic[tk]...)
	}

	var cards []portraitCard
	var curParts []string
	var curSubjs []string
	var curBacking []string
	curAnchor := ""
	curLast := fallbackDay
	curBodyLen := 0
	flush := func() {
		if len(curParts) == 0 {
			return
		}
		cards = append(cards, portraitCard{
			anchorID:   curAnchor,
			text:       prefix + strings.Join(curParts, sep) + suffix,
			subjects:   curSubjs,
			backingIDs: curBacking,
			last:       curLast,
		})
		curParts = nil
		curSubjs = nil
		curBacking = nil
		curAnchor = ""
		curLast = fallbackDay
		curBodyLen = 0
	}
	for _, cl := range ordered {
		part := clipPortraitCardPartWithTail(cl.text, cl.tail, maxBody)
		if part == "" {
			continue
		}
		addLen := len(part)
		if len(curParts) > 0 {
			addLen += len(sep)
		}
		if len(curParts) > 0 && curBodyLen+addLen > maxBody {
			flush()
			addLen = len(part)
		}
		if curAnchor == "" {
			curAnchor = claimAnchor(cl, part)
		}
		curParts = append(curParts, part)
		curBodyLen += addLen
		curSubjs = append(curSubjs, cl.subjects...)
		curBacking = append(curBacking, cl.backingIDs...)
		if cl.last > curLast {
			curLast = cl.last
		}
	}
	flush()
	return cards
}

// portraitPoolItems converts v0.5 PortraitExportView snapshots into memory.entries items:
//   - portrait:overview & general portrait:<dim> (Standing=false, Categories=nil, Rank 965-990)
//   - standing-selected Band 1A guardrails and Band 1B core positioning claims (Standing=true)
//   - sensitive 4 dimensions -> portrait:cat:<cat>:<id> (100% Standing=false, exact sensitive Categories, Rank 920)
func portraitPoolItems(st *store.State, views []*entry.PortraitExportView, stand map[string]standing, seenIDs map[string]bool) []item {
	return portraitPoolItemsWithClaims(st, views, stand, seenIDs, false, exitline.Options{}, "", nil, nil, false)
}

func portraitPoolItemsWithUnified(st *store.State, views []*entry.PortraitExportView, stand map[string]standing, seenIDs map[string]bool, unifiedLine bool, uOpts exitline.Options, wireBacking bool) []item {
	return portraitPoolItemsWithClaims(st, views, stand, seenIDs, unifiedLine, uOpts, "", nil, nil, wireBacking)
}

func portraitPoolItemsWithClaims(st *store.State, views []*entry.PortraitExportView, stand map[string]standing, seenIDs map[string]bool, unifiedLine bool, uOpts exitline.Options, asOfDay string, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool) []item {
	return portraitPoolItemsWithAudit(st, views, stand, seenIDs, unifiedLine, uOpts, asOfDay, session, claimsSrc, wireBacking, nil)
}

func portraitPoolItemsWithAudit(st *store.State, views []*entry.PortraitExportView, stand map[string]standing, seenIDs map[string]bool, unifiedLine bool, uOpts exitline.Options, asOfDay string, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool, synthAudit *exitline.SynthesisFilterAudit) []item {
	return portraitPoolItemsWithAuditOpts(st, views, stand, seenIDs, unifiedLine, uOpts, asOfDay, session, claimsSrc, wireBacking, synthAudit, false, nil)
}

func portraitPoolItemsWithAuditOpts(st *store.State, views []*entry.PortraitExportView, stand map[string]standing, seenIDs map[string]bool, unifiedLine bool, uOpts exitline.Options, asOfDay string, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool, synthAudit *exitline.SynthesisFilterAudit, emitIndividualRecall bool, spaceDomains map[string]string) []item {
	if len(views) == 0 {
		return nil
	}
	var out []item
	localSeen := map[string]bool{}
	day := ""
	bioOverview := ""
	var bioSentences []entry.PortraitBioSentence
	dimClaims := map[string][]entry.PortraitExportClaim{}
	claimByID := map[string]entry.PortraitExportClaim{}
	var sensClaims []entry.PortraitExportClaim
	seenClaimID := map[string]bool{}
	effSrc := memsrcClaimsSource(st, claimsSrc)
	synthActive := effSrc != nil && effSrc.Active()
	recallTier1On := ledger.RecallTier1Enabled()

	for _, pv := range views {
		if pv == nil {
			continue
		}
		if d := clipDay(pv.DataThrough); d > day {
			day = d
		}
		if d := clipDay(pv.GeneratedAt); d > day {
			day = d
		}
		if bio := strings.TrimSpace(pv.BioOverview); bio != "" {
			bioOverview = bio
			bioSentences = pv.BioSentences
		}
		for _, cl := range pv.Claims {
			if !strings.EqualFold(strings.TrimSpace(cl.Status), entry.PortraitStatusConfirmed) {
				continue
			}
			text := strings.TrimSpace(cl.Text)
			if text == "" {
				continue
			}
			cid := portraitClaimID(st, cl)
			if cid != "" && seenClaimID[cid] {
				continue
			}
			if cid != "" {
				seenClaimID[cid] = true
			}
			if rawID := strings.TrimSpace(cl.ID); rawID != "" {
				claimByID[rawID] = cl
			}
			dim := strings.ToLower(strings.TrimSpace(cl.Dimension))
			cats := portraitClaimCategories(cl)
			isSens := entry.IsSensitivePortraitDim(dim) || (!cl.GuardrailExempt && (len(cats) > 0 || strings.TrimSpace(cl.OriginSpace) != ""))
			if isSens {
				sensClaims = append(sensClaims, cl)
				continue
			}
			// Emit individual standing item if selected in Band 1A or Band 1B, or as an
			// active recall item when emitIndividualRecall is true (nucleus4k zero-loss pool).
			if cid != "" && !seenIDs[cid] && !localSeen[cid] {
				if c, ok := stand[cid]; ok {
					localSeen[cid] = true
					meta := portraitDimMeta[dim]
					var recallExtras []string
					if recallTier1On {
						recallExtras = meta.recallExtras
					}
					e := Entry{
						ID:       cid,
						Text:     clip(c.text, MaxText),
						Facet:    string(entry.Persona),
						Status:   "active",
						Standing: true,
						Rank:     c.rank,
						Subjects: collectBoundedSubjects(meta.subjects, cl.Subjects, recallExtras),
					}
					last := clipDay(cl.UpdatedAt)
					if last == "" {
						last = day
					}
					out = append(out, item{x: &e, standing: true, rank: e.Rank, last: last, backingIDs: cl.EvidenceIDs})
				} else if emitIndividualRecall && len(stand) == 0 {
					localSeen[cid] = true
					meta := portraitDimMeta[dim]
					var recallExtras []string
					if recallTier1On {
						recallExtras = meta.recallExtras
					}
					r := nucleus4KDemotedRankForSynthetic(790, false, true)
					e := Entry{
						ID:       cid,
						Text:     clip(text, MaxText),
						Facet:    string(entry.Persona),
						Status:   "active",
						Standing: false,
						Rank:     r,
						Subjects: collectBoundedSubjects(meta.subjects, cl.Subjects, recallExtras),
					}
					last := clipDay(cl.UpdatedAt)
					if last == "" {
						last = day
					}
					out = append(out, item{x: &e, standing: false, rank: e.Rank, last: last, backingIDs: cl.EvidenceIDs})
				}
			}
			dimClaims[dim] = append(dimClaims[dim], cl)
		}
	}

	// Unified synthesis filtering for portrait:overview under claims_read=on
	// (applies regardless of whether wire_applicability is active).
	if bioOverview != "" && synthActive {
		bioOverview = filterPortraitBioOverview(effSrc, asOfDay, bioOverview, bioSentences, claimByID, dimClaims, synthAudit)
	}

	if bioOverview != "" && !seenIDs["portrait:overview"] && !localSeen["portrait:overview"] {
		localSeen["portrait:overview"] = true
		overviewSubjs := []string{"我的画像", "我是谁", "关于我", "portrait", "overview"}
		if recallTier1On {
			overviewSubjs = collectBoundedSubjects(overviewSubjs, []string{"个人", "生活", "life", "画像", TrackPortrait})
		}
		e := Entry{
			ID:       "portrait:overview",
			Text:     trimPortraitOverviewBytes("我的画像总览：", bioOverview, PortraitOverviewMaxBytes),
			Facet:    string(entry.Persona),
			Status:   "active",
			Standing: false,
			Rank:     990,
			Subjects: overviewSubjs,
		}
		out = append(out, item{x: &e, standing: false, rank: e.Rank, last: day})
	}

	// Emit lightweight recallable cards per populated general dimension (<= 450 B each, Standing=false, Categories=nil).
	// Single-card dimensions preserve the canonical "portrait:<dim>" ID; multi-card dimensions emit
	// traceable sub-cards "portrait:dim:<dim>:1..N".
	generalDims := []string{
		entry.PortraitDimGuardrails,
		entry.PortraitDimIdentityStage,
		entry.PortraitDimValuesBeliefs,
		entry.PortraitDimThinkingDecision,
		entry.PortraitDimCommunicationCognition,
		entry.PortraitDimNonWorkInterests,
	}
	for _, dim := range generalDims {
		cls := dimClaims[dim]
		if len(cls) == 0 {
			continue
		}
		meta := portraitDimMeta[dim]
		cardClaims := make([]portraitCardClaim, 0, len(cls))
		for _, cl := range cls {
			if synthActive {
				if ok, _ := portraitClaimAllowedInSynthesis(effSrc, asOfDay, cl, synthAudit); !ok {
					continue
				}
			}
			var part, tail string
			rawBody := strings.TrimRight(strings.TrimSpace(cl.Text), "。.;；")
			if unifiedLine && stand == nil {
				if uText, keep := formatPortraitClaimRecallUnifiedWithResolvedSource(st, cl, uOpts, effSrc); keep {
					uTrim := strings.TrimRight(strings.TrimSpace(uText), "。.;；")
					if rawBody != "" && strings.HasPrefix(uTrim, rawBody) {
						part = rawBody
						tail = strings.TrimSpace(uTrim[len(rawBody):])
					} else {
						part, tail = splitPortraitBodyAndTail(uTrim)
					}
				}
			} else if !unifiedLine && !wireBacking && stand == nil && effSrc.Active() {
				if claimsRecallAllowBackingResolved(st, cl.ID, cl.EvidenceIDs, asOfDay, session, effSrc) {
					part = rawBody
				}
			} else {
				part = rawBody
			}
			if part == "" {
				continue
			}
			var bk []string
			if wireBacking {
				bk = cl.EvidenceIDs
			}
			cardClaims = append(cardClaims, portraitCardClaim{
				claimID:    strings.TrimSpace(cl.ID),
				text:       part,
				tail:       tail,
				subjects:   cl.Subjects,
				backingIDs: bk,
				last:       clipDay(cl.UpdatedAt),
				topicKey:   portraitClaimTopicKey(dim, meta.subjects, cl.Subjects),
			})
		}
		if len(cardClaims) == 0 {
			continue
		}
		cardLimit := PortraitCardMaxBytes
		if wireBacking {
			cardLimit = PortraitCardWireMaxBytes
		}
		cards := buildPortraitGeneralCards(meta.title, cardClaims, day, cardLimit)
		var recallExtras []string
		if recallTier1On {
			recallExtras = meta.recallExtras
		}
		for _, card := range cards {
			var id string
			if recallTier1On {
				baseID := PortraitDimCardID(dim, card.anchorID)
				id = baseID
				for suffix := 2; seenIDs[id] || localSeen[id]; suffix++ {
					id = baseID + "-" + strconv.Itoa(suffix)
				}
			} else {
				id = "portrait:" + dim
				if len(cards) > 1 {
					baseID := PortraitDimCardID(dim, card.anchorID)
					id = baseID
					for suffix := 2; seenIDs[id] || localSeen[id]; suffix++ {
						id = baseID + "-" + strconv.Itoa(suffix)
					}
				}
			}
			if !idRe.MatchString(id) || seenIDs[id] || localSeen[id] {
				continue
			}
			localSeen[id] = true
			var subjs []string
			if recallTier1On {
				subjs = collectBoundedSubjects(meta.subjects, recallExtras, card.subjects)
			} else {
				subjs = collectBoundedSubjects(meta.subjects, card.subjects)
			}
			e := Entry{
				ID:       id,
				Text:     card.text,
				Facet:    string(entry.Persona),
				Status:   "active",
				Standing: false,
				Rank:     meta.rank,
				Subjects: subjs,
			}
			out = append(out, item{x: &e, standing: false, rank: e.Rank, last: card.last, backingIDs: card.backingIDs})
		}
	}

	// Emit sensitive portrait claims as portrait:cat:<cat>:<id> — 100% Standing=false with exact sensitive Categories.
	for i, cl := range sensClaims {
		dim := strings.ToLower(strings.TrimSpace(cl.Dimension))
		cats := portraitClaimCategories(cl)
		cat := "space"
		if len(cats) > 0 {
			cat = cats[0]
		}
		rawID := sanitizeIDToken(cl.ID)
		if rawID == "" {
			rawID = strconv.Itoa(i + 1)
		}
		id := "portrait:cat:" + cat + ":" + rawID
		if !idRe.MatchString(id) || seenIDs[id] || localSeen[id] {
			continue
		}
		localSeen[id] = true
		meta := portraitDimMeta[dim]
		title := meta.title
		if title == "" {
			title = "我的画像（" + cat + "）"
		}
		last := clipDay(cl.UpdatedAt)
		if last == "" {
			last = day
		}
		claimText := strings.TrimSpace(cl.Text)
		if unifiedLine && stand == nil {
			uText, keep := formatPortraitClaimRecallUnifiedWithResolvedSource(st, cl, uOpts, effSrc)
			if !keep {
				continue
			}
			claimText = uText
		} else if !unifiedLine && !wireBacking && stand == nil && effSrc.Active() {
			if !claimsRecallAllowBackingResolved(st, cl.ID, cl.EvidenceIDs, asOfDay, session, effSrc) {
				continue
			}
		}
		var sensRecallExtras []string
		if recallTier1On {
			sensRecallExtras = append(sensRecallExtras, meta.recallExtras...)
			if sp := validSpace(cl.OriginSpace); sp != "" {
				sensRecallExtras = append(sensRecallExtras, SpaceSubjectPrefix+sp)
				if isLifeSpace(sp, spaceDomains) {
					sensRecallExtras = append(sensRecallExtras, TrackLife)
				}
			}
		}
		e := Entry{
			ID:          id,
			Text:        clip(title+"："+claimText, MaxText),
			Facet:       string(entry.Persona),
			Status:      "active",
			OriginSpace: validSpace(cl.OriginSpace),
			Categories:  cats[:min(len(cats), MaxCats)],
			Standing:    false, // HARD INVARIANT: sensitive portrait claims NEVER stand
			Rank:        920,
			Subjects:    collectBoundedSubjects(meta.subjects, []string{cat}, cl.Subjects, sensRecallExtras),
		}
		out = append(out, item{x: &e, standing: false, rank: e.Rank, last: last, backingIDs: cl.EvidenceIDs})
	}
	return out
}

// personPortraitPoolItems converts v0.5/v0.6 PersonPortraitExports into dual-channel memory.entries items:
//   - person:fact:<id>:     Standing=false, Categories=nil, Rank=860; strictly objective Facts/Commitments/Advice only
//     (0 PortraitSummary, 0 Inferred, 0 UserEvals, 0 ReportedMentions), body bounded <= 280 B.
//   - person:portrait:<id>: Standing=false, Categories=["relationships"], Rank=890; Focus people deep portrait
//     (PortraitSummary + Inferred + UserEvals + speaker-attributed ReportedMentions), strictly scene-gated by hub,
//     body bounded <= 280 B.
//   - Subjects strictly enforce MaxSubjects=16 & MaxSubject=80 B in priority order:
//     CanonicalName > user-bound Contact.Aliases > read-only graph DerivedAliases > up to 3 core project subjects.
func personPortraitPoolItems(st *store.State, items []entry.PersonPortraitExport, seenIDs map[string]bool) []item {
	if len(items) == 0 {
		return nil
	}
	out := make([]item, 0, len(items)*2)
	localSeen := map[string]bool{}
	var graphDerived map[string][]entry.DerivedAlias
	graphDerivedLoaded := false

	for _, pp := range items {
		tier := strings.ToLower(strings.TrimSpace(pp.PortraitTier))
		if tier == entry.PortraitTierExcluded {
			continue
		}
		rawID := personExportRawID(pp)
		if rawID == "" {
			continue
		}
		name := strings.TrimSpace(pp.Name)
		if name == "" {
			name = rawID
		}

		// Read-only DerivedAliases resolution (NEVER written back to Contact.Aliases or card merges).
		derived := pp.DerivedAliases
		if len(derived) == 0 && st != nil && pp.Person != "" {
			if !graphDerivedLoaded {
				graphDerived = personDerivedAliases(st)
				graphDerivedLoaded = true
			}
			derived = graphDerived[pp.Person]
		}
		var derivedTokens []string
		for _, da := range derived {
			if tok := strings.TrimSpace(da.Token); tok != "" {
				derivedTokens = append(derivedTokens, tok)
			}
		}
		// Keep extra subjects (e.g. core projects) bounded to <= 3 non-duplicate tokens after name & aliases.
		priorSeen := map[string]bool{strings.ToLower(name): true}
		for _, al := range pp.Aliases {
			if k := strings.ToLower(strings.TrimSpace(al)); k != "" {
				priorSeen[k] = true
			}
		}
		for _, tok := range derivedTokens {
			if k := strings.ToLower(strings.TrimSpace(tok)); k != "" {
				priorSeen[k] = true
			}
		}
		var extraProjSubjs []string
		for _, s := range pp.Subjects {
			s = strings.TrimSpace(s)
			k := strings.ToLower(s)
			if s == "" || priorSeen[k] {
				continue
			}
			priorSeen[k] = true
			extraProjSubjs = append(extraProjSubjs, s)
			if len(extraProjSubjs) >= maxPersonExtraProjSubject {
				break
			}
		}
		subjs := collectBoundedSubjects([]string{name}, pp.Aliases, derivedTokens, extraProjSubjs)
		space := validSpace(pp.OriginSpace)
		last := clipDay(pp.UpdatedAt)

		// Channel 1: Objective person:fact:<id> (strictly zero user_eval / inferred / reported_mentions).
		factID := "person:fact:" + rawID
		if idRe.MatchString(factID) && !seenIDs[factID] && !localSeen[factID] {
			var parts []string
			if fs := trimNonEmpty(pp.Facts); len(fs) > 0 {
				parts = append(parts, "事实："+strings.Join(fs, "；"))
			}
			if cs := trimNonEmpty(pp.Commitments); len(cs) > 0 {
				parts = append(parts, "承诺："+strings.Join(cs, "；"))
			}
			if adv := strings.TrimSpace(pp.Advice); adv != "" {
				parts = append(parts, "建议："+adv)
			}
			if len(parts) > 0 {
				localSeen[factID] = true
				body := formatBoundedPersonText("人物客观信息（"+name+"）：", parts, maxPersonEntryBytes)
				e := Entry{
					ID:          factID,
					Text:        clip(body, MaxText),
					Facet:       string(entry.People),
					Status:      "active",
					OriginSpace: space,
					Categories:  nil,
					Standing:    false, // HARD INVARIANT: person facts NEVER stand
					Rank:        860,
					Subjects:    subjs,
				}
				out = append(out, item{x: &e, standing: false, rank: e.Rank, last: last, backingIDs: pp.EvidenceIDs})
			}
		}

		// Channel 2: Private person:portrait:<id> (Focus tier or default pre-filtered Focus input).
		if tier != "" && tier != entry.PortraitTierFocus {
			continue
		}
		portID := "person:portrait:" + rawID
		if idRe.MatchString(portID) && !seenIDs[portID] && !localSeen[portID] {
			var parts []string
			if sum := strings.TrimSpace(pp.PortraitSummary); sum != "" {
				parts = append(parts, "总览："+sum)
			}
			if inf := trimNonEmpty(pp.Inferred); len(inf) > 0 {
				parts = append(parts, "风格（仅供参考）："+strings.Join(inf, "；"))
			}
			if evs := trimNonEmpty(pp.UserEvals); len(evs) > 0 {
				parts = append(parts, "评价："+strings.Join(evs, "；"))
			}
			if reps := trimNonEmpty(pp.ReportedMentions); len(reps) > 0 {
				parts = append(parts, "转述："+strings.Join(reps, "；"))
			}
			if len(parts) > 0 {
				localSeen[portID] = true
				body := formatBoundedPersonText("人物画像（"+name+"）：", parts, maxPersonEntryBytes)
				e := Entry{
					ID:          portID,
					Text:        clip(body, MaxText),
					Facet:       string(entry.People),
					Status:      "active",
					OriginSpace: space,
					Categories:  []string{entry.CatRelationships}, // HARD INVARIANT: always relationships-gated
					Standing:    false,                            // HARD INVARIANT: person portraits NEVER stand
					Rank:        890,
					Subjects:    subjs,
				}
				out = append(out, item{x: &e, standing: false, rank: e.Rank, last: last, backingIDs: pp.EvidenceIDs})
			}
		}
	}
	return out
}

func trimNonEmpty(xs []string) []string {
	var out []string
	for _, s := range xs {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func profilePointTombstoned(pt profile.Point, tombstones []entry.LineageTombstone) bool {
	if len(tombstones) == 0 {
		return false
	}
	tq := norm.Q(pt.Text)
	for _, ts := range tombstones {
		if pt.ID != "" && ts.MatchesLineage("", []string{pt.ID}) {
			return true
		}
		if ts.TextFingerprint != "" && tq != "" && (tq == ts.TextFingerprint || strings.Contains(tq, ts.TextFingerprint)) {
			return true
		}
	}
	return false
}

func profileTextMatchesTombstone(text string, tombstones []entry.LineageTombstone) bool {
	if len(tombstones) == 0 {
		return false
	}
	tq := norm.Q(text)
	if tq == "" {
		return false
	}
	for _, ts := range tombstones {
		if ts.TextFingerprint != "" && (tq == ts.TextFingerprint || strings.Contains(tq, ts.TextFingerprint)) {
			return true
		}
	}
	return false
}

// profileItems converts a profile summary into memory.entries items. Profile summaries (general overview, six-facet
// summaries, and sensitive category summaries) are never standing: they stay in the recallable
// pool for on-demand lookup and UI views, with sensitive summaries carrying their exact categories and origin_space.
// Any point or overview sentence hitting a shared lineage rejection tombstone is suppressed.
// When claims_read is active (regardless of wire_applicability), every point is filtered through the shared
// exitline.CheckSynthesisSources rule, cached summary prose is deterministically rebuilt from kept points whenever
// any point drops (or model overview may reflect untraceable Recent), and untraceable Recent highlights are omitted
// and counted on synthAudit.
var testProfileItemsHook atomic.Pointer[func()]

func setTestProfileItemsHook(fn func()) func() {
	var p *func()
	if fn != nil {
		p = &fn
	}
	prev := testProfileItemsHook.Swap(p)
	return func() {
		testProfileItemsHook.Store(prev)
	}
}

func profileItems(st *store.State, sum *profile.Summary, extras []Extra, tombstones []entry.LineageTombstone, asOfDay string, claimsSrc *exitline.ClaimsSource, synthAudit *exitline.SynthesisFilterAudit) []item {
	if fn := testProfileItemsHook.Load(); fn != nil && *fn != nil {
		(*fn)()
	}
	if sum == nil || sum.SourceCount == 0 {
		return nil
	}
	day := sum.Day
	if day == "" && len(sum.GeneratedAt) >= 10 {
		day = sum.GeneratedAt[:10]
	}

	effSrc := memsrcClaimsSource(st, claimsSrc)
	synthActive := effSrc != nil && effSrc.Active()
	recallTier1On := ledger.RecallTier1Enabled()
	var (
		expandPatternID func(string) []string
		evalCache       *exitline.SynthesisEvalCache
		pointCache      map[string]struct {
			ok     bool
			reason string
		}
	)
	if synthActive {
		evalCache = exitline.NewSynthesisEvalCache()
		pointCache = make(map[string]struct {
			ok     bool
			reason string
		}, 32)
	}
	if synthActive && len(extras) > 0 {
		patternBacking := make(map[string][]string, len(extras)*2)
		for _, x := range extras {
			ids := mergeUniqueStrings(x.CoveredIDs, x.Evidence)
			if len(ids) == 0 {
				continue
			}
			eid := strings.TrimSpace(x.Entry.ID)
			if eid != "" {
				patternBacking[eid] = ids
				if rest, ok := strings.CutPrefix(eid, "ov:pattern:"); ok && rest != "" {
					patternBacking["ov:"+rest] = ids
				}
				if rest, ok := strings.CutPrefix(eid, "ov:guardrail:"); ok && rest != "" {
					patternBacking["ov:"+rest] = ids
				}
				if rest, ok := strings.CutPrefix(eid, "ov:profile:"); ok && rest != "" {
					patternBacking["ov:"+rest] = ids
				}
			}
		}
		if len(patternBacking) > 0 {
			expandPatternID = func(id string) []string {
				return patternBacking[strings.TrimSpace(id)]
			}
		}
	}
	allowPoint := func(pt profile.Point) bool {
		if !synthActive {
			return true
		}
		pid := strings.TrimSpace(pt.ID)
		if pid != "" {
			if cached, hit := pointCache[pid]; hit {
				if !cached.ok && synthAudit != nil {
					synthAudit.Record(cached.reason, pt.ID)
				}
				return cached.ok
			}
		}
		ok, reason := exitline.CheckSynthesisSources(effSrc, settle.ClaimsContext{}, asOfDay, exitline.SynthesisSourceSpec{
			ItemID:            pt.ID,
			SourceIDs:         []string{pt.ID},
			ExpandCompositeID: expandPatternID,
			Cache:             evalCache,
		}, synthAudit)
		if pid != "" {
			pointCache[pid] = struct {
				ok     bool
				reason string
			}{ok: ok, reason: reason}
		}
		return ok
	}

	// Filter sections against shared lineage tombstones and claims synthesis rules
	// up front so rejected or user-excluded entries never surface via cached
	// profile:overview or profile:<facet> summaries.
	type filteredSec struct {
		sec     profile.Section
		points  []profile.Point
		dropped bool
	}
	anyDropped := false
	fsecs := make([]filteredSec, 0, len(sum.Sections))
	for _, sec := range sum.Sections {
		if len(sec.Points) == 0 {
			continue
		}
		var kept []profile.Point
		dropped := false
		for _, pt := range sec.Points {
			if profilePointTombstoned(pt, tombstones) || !allowPoint(pt) {
				dropped = true
				anyDropped = true
				continue
			}
			kept = append(kept, pt)
		}
		if len(kept) > 0 {
			fsecs = append(fsecs, filteredSec{sec: sec, points: kept, dropped: dropped})
		}
	}

	var out []item
	overviewText := strings.TrimSpace(sum.Overview)
	modelRecentRebuild := synthActive && len(sum.Recent) > 0 && sum.Mode == profile.ModeModel
	if anyDropped || modelRecentRebuild || profileTextMatchesTombstone(overviewText, tombstones) {
		var rebuilt []string
		for _, fs := range fsecs {
			for i, pt := range fs.points {
				if i >= 2 {
					break
				}
				if s := strings.TrimRight(strings.TrimSpace(pt.Text), "。.;；"); s != "" {
					rebuilt = append(rebuilt, s)
				}
			}
		}
		if len(rebuilt) > 0 {
			overviewText = strings.Join(rebuilt, "；") + "。"
		} else {
			overviewText = ""
		}
	}
	var keptRecent []string
	if synthActive {
		// profile.Summary.Recent carries plain strings without source entry IDs;
		// under claims_read=on omit the Recent tail and record untraceable telemetry.
		if len(sum.Recent) > 0 {
			synthAudit.Record(exitline.SynthesisReasonUntraceable, "profile:overview:recent")
		}
	} else {
		for _, r := range sum.Recent {
			if !profileTextMatchesTombstone(r, tombstones) {
				keptRecent = append(keptRecent, r)
			}
		}
	}
	if overviewText != "" {
		text := "用户侧写汇总（我是怎样的人）：" + overviewText
		if len(keptRecent) > 0 {
			text += " 近况：" + strings.Join(keptRecent[:min(len(keptRecent), 3)], "；")
		}
		profOvSubjs := []string{"用户侧写", "我是怎样的人", "关于我", "profile", "summary"}
		if recallTier1On {
			profOvSubjs = collectBoundedSubjects(profOvSubjs, []string{"个人", "生活", "life", TrackPortrait})
		}
		e := Entry{
			ID:       "profile:overview",
			Text:     clip(text, MaxText),
			Facet:    string(entry.Persona),
			Status:   "active",
			Standing: false, // longer than the hub's standing room (1536 bytes): recalled, never standing (beta.52)
			Rank:     995,
			Subjects: profOvSubjs,
		}
		out = append(out, item{x: &e, standing: e.Standing, rank: e.Rank, last: day})
	}
	facetKeywords := map[entry.Facet][]string{
		entry.Interaction: {"用户侧写", "和AI交互", "偏好", "规矩", "interaction"},
		entry.Tools:       {"用户侧写", "工具", "环境", "机器", "tools"},
		entry.Judgement:   {"用户侧写", "默认判断", "决策", "取舍", "judgement"},
		entry.Workflow:    {"用户侧写", "做事方式", "处理流程", "workflow"},
		entry.World:       {"用户侧写", "项目", "实体", "联系人", "world"},
		entry.Persona:     {"用户侧写", "关于我", "近况", "个人风格", "persona"},
	}
	facetTitles := map[entry.Facet]string{
		entry.Interaction: "用户侧写·和AI交互",
		entry.Tools:       "用户侧写·AI与工具",
		entry.Judgement:   "用户侧写·默认判断",
		entry.Workflow:    "用户侧写·处理流程与方式",
		entry.World:       "用户侧写·实体与来往的人",
		entry.Persona:     "用户侧写·人物理解与近况",
	}
	for _, fs := range fsecs {
		sec := fs.sec
		id := "profile:" + string(sec.Facet)
		if !idRe.MatchString(id) {
			continue
		}
		// One entry per facet, recalled on its own: the section's synthesized description; the points joined only when
		// there is none (no model yet) or when a tombstoned/claims-filtered point was removed from the cached summary.
		text := strings.TrimSpace(sec.Summary)
		if text == "" || fs.dropped || profileTextMatchesTombstone(text, tombstones) {
			var parts []string
			for i, pt := range fs.points {
				if i >= 5 {
					break
				}
				parts = append(parts, strings.TrimRight(strings.TrimSpace(pt.Text), "。.;；"))
			}
			text = strings.Join(parts, "；") + "。"
		}
		var b strings.Builder
		b.WriteString(facetTitles[sec.Facet])
		b.WriteString("：")
		b.WriteString(text)
		subjs := append([]string(nil), facetKeywords[sec.Facet]...)
		for _, s := range sec.Subjects {
			if len(subjs) >= MaxSubjects {
				break
			}
			if !slices.Contains(subjs, s) {
				subjs = append(subjs, clip(s, MaxSubject))
			}
		}
		if recallTier1On {
			switch sec.Facet {
			case entry.Persona:
				subjs = collectBoundedSubjects(subjs, []string{TrackPortrait, "个人", "生活", "life"})
			case entry.Tools, entry.Workflow, entry.World:
				subjs = collectBoundedSubjects(subjs, []string{TrackWork})
			}
		}
		e := Entry{
			ID:       id,
			Text:     clip(b.String(), MaxText),
			Facet:    string(sec.Facet),
			Status:   "active",
			Standing: false, // the overview entry is the standing one; each facet comes in by its subjects
			Rank:     990,
			Subjects: subjs,
		}
		out = append(out, item{x: &e, standing: e.Standing, rank: e.Rank, last: day})
	}
	for _, sens := range sum.Sensitive {
		if len(sens.Points) == 0 || sens.Category == "" {
			continue
		}
		var keptPts []profile.Point
		sensDropped := false
		for _, pt := range sens.Points {
			if profilePointTombstoned(pt, tombstones) || !allowPoint(pt) {
				sensDropped = true
				continue
			}
			keptPts = append(keptPts, pt)
		}
		if len(keptPts) == 0 {
			continue
		}
		id := "profile:cat:" + sens.Category
		if !idRe.MatchString(id) {
			continue
		}
		var b strings.Builder
		b.WriteString("用户侧写（敏感分类 ")
		b.WriteString(sens.Category)
		b.WriteString("）：")
		sumTxt := strings.TrimSpace(sens.Summary)
		if sumTxt != "" && !sensDropped && !profileTextMatchesTombstone(sumTxt, tombstones) {
			b.WriteString(sumTxt)
		} else {
			var parts []string
			for i, pt := range keptPts {
				if i >= 5 {
					break
				}
				parts = append(parts, strings.TrimRight(strings.TrimSpace(pt.Text), "。.;；"))
			}
			b.WriteString(strings.Join(parts, "；") + "。")
		}
		sensSubjs := []string{"用户侧写", sens.Category, "profile"}
		if recallTier1On {
			extra := []string{TrackPortrait}
			if spaceRe.MatchString(sens.OriginSpace) {
				extra = append(extra, SpaceSubjectPrefix+sens.OriginSpace)
			}
			sensSubjs = collectBoundedSubjects(sensSubjs, extra)
		}
		e := Entry{
			ID:         id,
			Text:       clip(b.String(), MaxText),
			Facet:      string(entry.Persona),
			Status:     "active",
			Categories: []string{sens.Category},
			Standing:   false,
			Rank:       900,
			Subjects:   sensSubjs,
		}
		if spaceRe.MatchString(sens.OriginSpace) {
			e.OriginSpace = sens.OriginSpace
		}
		out = append(out, item{x: &e, standing: e.Standing, rank: e.Rank, last: day})
	}
	return out
}

func portraitClaimAllowedInSynthesis(effSrc *exitline.ClaimsSource, asOfDay string, cl entry.PortraitExportClaim, synthAudit *exitline.SynthesisFilterAudit) (bool, string) {
	userAuthored := cl.UserEdited || strings.EqualFold(strings.TrimSpace(cl.SourceKind), "user_edited")
	return exitline.CheckSynthesisSources(effSrc, settle.ClaimsContext{}, asOfDay, exitline.SynthesisSourceSpec{
		ItemID:       cl.ID,
		SourceIDs:    cl.EvidenceIDs,
		UserAuthored: userAuthored,
	}, synthAudit)
}

func filterPortraitBioOverview(
	effSrc *exitline.ClaimsSource,
	asOfDay string,
	bioOverview string,
	bioSentences []entry.PortraitBioSentence,
	claimByID map[string]entry.PortraitExportClaim,
	dimClaims map[string][]entry.PortraitExportClaim,
	synthAudit *exitline.SynthesisFilterAudit,
) string {
	// 1. Sentence-level traceability when BioSentences bindings are present.
	if len(bioSentences) > 0 {
		var kept []string
		for _, bs := range bioSentences {
			txt := strings.TrimSpace(bs.Text)
			if txt == "" {
				continue
			}
			if len(bs.ClaimIDs) == 0 {
				synthAudit.Record(exitline.SynthesisReasonUntraceable, "portrait:overview")
				continue
			}
			sentenceOK := true
			for _, cid := range bs.ClaimIDs {
				cl, ok := claimByID[strings.TrimSpace(cid)]
				if !ok {
					synthAudit.Record(exitline.SynthesisReasonUntraceable, "portrait:overview")
					sentenceOK = false
					break
				}
				if okCl, reasonCl := portraitClaimAllowedInSynthesis(effSrc, asOfDay, cl, nil); !okCl {
					synthAudit.Record(reasonCl, "portrait:overview")
					sentenceOK = false
					break
				}
			}
			if sentenceOK {
				kept = append(kept, txt)
			}
		}
		if len(kept) == 0 {
			return ""
		}
		var b strings.Builder
		for i, s := range kept {
			if i > 0 {
				prev := kept[i-1]
				if !strings.HasSuffix(prev, "。") && !strings.HasSuffix(prev, "！") && !strings.HasSuffix(prev, "？") {
					b.WriteByte(' ')
				}
			}
			b.WriteString(s)
		}
		return b.String()
	}

	// 2. Paragraph-level fallback when BioSentences is absent: treat all
	// confirmed general-dimension claims (excluding guardrails and sensitive)
	// as the paragraph's generation input set.
	bioGeneralDims := []string{
		entry.PortraitDimIdentityStage,
		entry.PortraitDimValuesBeliefs,
		entry.PortraitDimThinkingDecision,
		entry.PortraitDimCommunicationCognition,
		entry.PortraitDimNonWorkInterests,
	}
	count := 0
	for _, dim := range bioGeneralDims {
		for _, cl := range dimClaims[dim] {
			count++
			if okCl, reasonCl := portraitClaimAllowedInSynthesis(effSrc, asOfDay, cl, nil); !okCl {
				synthAudit.Record(reasonCl, "portrait:overview")
				return ""
			}
		}
	}
	if count == 0 {
		synthAudit.Record(exitline.SynthesisReasonUntraceable, "portrait:overview")
		return ""
	}
	return bioOverview
}

func entryOfCompact(st *store.State, ci compactItem) Entry {
	return entryOfCompactWithCtx(st, ci, nil)
}

func entryOfCompactWithCtx(st *store.State, ci compactItem, renderCtx *pageRenderCtx) Entry {
	if ci.cx != nil {
		x := ci.cx.x
		if x.Standing {
			x.Status = "active"
		}
		return x
	}
	return entryOfWithCtx(st, item{
		e:           ci.e,
		rank:        int(ci.rank),
		forceActive: ci.flags&compactActive != 0,
	}, renderCtx)
}

// entryOf is what the protocol carries of an entry, with its categories and space (Tags). A space slug the protocol
// would refuse is left out; the entry's categories still grade it.
func entryOf(st *store.State, it item) Entry {
	return entryOfWithCtx(st, it, nil)
}

func entryOfWithCtx(st *store.State, it item, renderCtx *pageRenderCtx) Entry {
	return entryOfWithCtxOpts(st, it, renderCtx, true)
}

func entryOfWithCtxOpts(st *store.State, it item, renderCtx *pageRenderCtx, allowInferredProjectScope bool) Entry {
	if it.x != nil {
		x := *it.x
		if it.standing || it.forceActive || x.Standing {
			x.Standing = x.Standing || it.standing
			x.Status = "active"
		}
		return x
	}
	e := it.e
	text := it.text
	if text == "" {
		line := strings.TrimSpace(recall.Line(e))
		if !it.standing {
			if q := QuoteWith(st, e); q != "" {
				text = clip(line, MaxText-utf8.RuneCountInString(q)-1) + " " + q
			} else {
				text = line
			}
		} else {
			text = line
		}
	}
	status := StatusInState(st, e)
	if it.standing || it.forceActive {
		status = "active"
	}
	x := Entry{ID: e.ID, Text: clip(text, MaxText), Status: status, Standing: it.standing,
		Rank: it.rank, Subjects: subjectsWithCtxOpts(st, e, !it.standing, renderCtx, true, allowInferredProjectScope)}
	if f := string(e.Facet); validFacet(f) {
		x.Facet = f
	}
	cats, space, _ := Tags(st, e)
	if isValidSpace(space) {
		x.OriginSpace = space
	}
	x.Categories = slices.Clone(cats[:min(len(cats), MaxCats)])
	return x
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

// standing is one entry of the standing set: its rank and its line.
type standing struct {
	rank int
	text string
	// prequalified means the selector already decided standing eligibility.
	// Delivery must not reapply recall-tier disqualification to this entry;
	// tombstone, privacy, scope and visibility gates still apply.
	prequalified bool
	who          []string
}

type standingCacheEntry struct {
	key      string
	set      map[string]standing
	preAudit *WireApplicabilityAudit
}

type standingBuildKey struct {
	gen      uint64
	views    *ViewSet
	st       *store.State
	key      string
	placeVer string
}

// standingCache keeps up to maxStandingCacheSlots standing sets for the active
// *store.State; misses compute outside standingCache.mu via standingSF with ctx
// cancellation. Snapshot switches drop old slots; clear during build skips install.
type standingCacheState struct {
	mu    sync.RWMutex
	gen   uint64
	st    *store.State
	slots []standingCacheEntry
}

var standingCache = &defaultViewSet.standing

var (
	standingSF     poolSFGroup[standingBuildKey, standingCacheEntry]
	standingBuilds atomic.Int64
)

func lookupStandingSlotLocked(cache *standingCacheState, st *store.State, key string) (standingCacheEntry, bool) {
	if cache.st == st {
		if idx := slices.IndexFunc(cache.slots, func(e standingCacheEntry) bool { return e.key == key }); idx >= 0 {
			return cache.slots[idx], true
		}
	}
	return standingCacheEntry{}, false
}

// standingSet returns the standing set of st and extras by id, honoring ctx
// cancellation while waiting on an in-flight standingSF build.
func standingSet(ctx context.Context, st *store.State, extras []Extra, room int, asOfDay string, profile string, unifiedLine bool, nonMainVerified bool, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool, wireAppKey string, wireOpts *WireFoldOptions, activeSources map[string]bool, q *entry.ExitQuarantine, viewSets ...*ViewSet) (map[string]standing, *WireApplicabilityAudit, error) {
	views := &defaultViewSet
	if len(viewSets) > 0 && viewSets[0] != nil {
		views = viewSets[0]
	}
	standingCache := &views.standing
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	profile = NormalizeStandingProfile(profile)
	asOf, _ := resolveAsOf(asOfDay)
	unifiedKey := unifiedAndClaimsCacheKey(unifiedLine, session, claimsSrc)
	activeSrcKey := activeSourcesFingerprint(activeSources)
	var kb strings.Builder
	kb.WriteString(strconv.Itoa(room))
	kb.WriteByte('|')
	kb.WriteString(asOf)
	kb.WriteByte('|')
	kb.WriteString(profile)
	if nonMainVerified {
		kb.WriteString("|nmv1")
	}
	kb.WriteByte('|')
	kb.WriteString(unifiedKey)
	if activeSrcKey != "" {
		kb.WriteString("|as:")
		kb.WriteString(activeSrcKey)
	}
	if wireBacking && claimsSrc.Active() {
		kb.WriteString("|wb1")
		if wireAppKey != "" {
			kb.WriteByte('|')
			kb.WriteString(wireAppKey)
		}
	}
	kb.WriteByte('|')
	kb.WriteString(strconv.Itoa(len(st.Entries)))
	kb.WriteByte('|')
	kb.WriteString(strconv.FormatUint(smallStateFingerprint(st), 16))
	kb.WriteByte('|')
	if len(extras) > 0 {
		eh := extrasFingerprint(extras)
		kb.Write(eh[:])
		views := collectV05Views(extras)
		if len(views.ledger) > 0 {
			lh := ledgerFingerprint(views.ledger)
			kb.Write(lh[:])
		}
		if len(views.portrait) > 0 {
			ph := portraitFingerprint(views.portrait)
			kb.Write(ph[:])
		}
		if len(views.people) > 0 {
			pph := peoplePortraitFingerprint(views.people)
			kb.Write(pph[:])
		}
	}
	if qKey := q.Fingerprint(); qKey != "" {
		kb.WriteString("|eq:")
		kb.WriteString(qKey)
	}
	key := kb.String()

	standingCache.mu.RLock()
	startGen := standingCache.gen
	if hit, ok := lookupStandingSlotLocked(standingCache, st, key); ok {
		standingCache.mu.RUnlock()
		return hit.set, hit.preAudit, nil
	}
	standingCache.mu.RUnlock()

	retainReadCaches := buildBackgroundReadCacheRetainer(claimsSrc, wireOpts)
	waitStart := time.Now()
	res, err := standingSF.DoCtxRetained(ctx, standingBuildKey{gen: startGen, views: views, st: st, key: key, placeVer: wireFoldPlaceVersion(wireOpts)}, retainReadCaches, func() standingCacheEntry {
		standingCache.mu.RLock()
		coldBuild := standingCache.st != st || len(standingCache.slots) == 0
		if standingCache.gen == startGen {
			if hit, ok := lookupStandingSlotLocked(standingCache, st, key); ok {
				standingCache.mu.RUnlock()
				return hit
			}
		}
		standingCache.mu.RUnlock()

		bgEffSrc, bgWireOpts, bgCleanup := detachBackgroundReadSources(st, claimsSrc, wireOpts, unifiedLine || wireBacking)
		defer bgCleanup()

		cacheDiag.mu.RLock()
		onBuild, onBeforeInstall := cacheDiag.onBuild, cacheDiag.onBeforeInstall
		cacheDiag.mu.RUnlock()
		if onBuild != nil {
			onBuild()
		}

		buildStarted := time.Now()
		standingBuilds.Add(1)
		set, preAudit := workStandingSet(st, extras, room, asOf, profile, unifiedLine, nonMainVerified, session, bgEffSrc, wireBacking, bgWireOpts, activeSources, q)
		if _, slowBuild := diagThresholds(); coldBuild || time.Since(buildStarted) >= slowBuild {
			diagLogf("memsrc: standing build: cold=%t elapsed_ms=%d room=%d profile=%s standing=%d",
				coldBuild, time.Since(buildStarted).Milliseconds(), room, profile, len(set))
		}
		if onBeforeInstall != nil {
			onBeforeInstall()
		}

		entry := standingCacheEntry{key: key, set: set, preAudit: preAudit}
		standingCache.mu.Lock()
		if standingCache.gen == startGen && (bgWireOpts == nil || bgWireOpts.PlaceIndex.Cacheable()) {
			if standingCache.st != st {
				standingCache.st = st
				standingCache.slots = nil
			}
			idx := slices.IndexFunc(standingCache.slots, func(e standingCacheEntry) bool { return e.key == key })
			if idx >= 0 {
				standingCache.slots[idx] = entry
			} else if len(standingCache.slots) >= maxStandingCacheSlots {
				copy(standingCache.slots, standingCache.slots[1:])
				standingCache.slots[len(standingCache.slots)-1] = entry
			} else {
				standingCache.slots = append(standingCache.slots, entry)
			}
		}
		standingCache.mu.Unlock()
		return entry
	})
	if slowWait, _ := diagThresholds(); time.Since(waitStart) >= slowWait {
		outcome := "ready"
		if err != nil {
			outcome = "canceled"
		}
		diagLogf("memsrc: standingSF wait: wait_ms=%d room=%d profile=%s outcome=%s",
			time.Since(waitStart).Milliseconds(), room, profile, outcome)
	}
	if err != nil {
		return nil, nil, err
	}
	return res.set, res.preAudit, nil
}

// ResidentMostFor is how many lines a room holds: ResidentMost for the default, one more per 120 bytes beyond it.
func ResidentMostFor(room int) int {
	if room <= ResidentBytes {
		return ResidentMost
	}
	return ResidentMost + (room-ResidentBytes)/120
}

func workStandingSet(st *store.State, extras []Extra, room int, asOfDay, profile string, unifiedLine bool, nonMainVerified bool, session *settle.SessionFacts, claimsSrc *exitline.ClaimsSource, wireBacking bool, wireOpts *WireFoldOptions, activeSources map[string]bool, q *entry.ExitQuarantine) (map[string]standing, *WireApplicabilityAudit) {
	profile = NormalizeStandingProfile(profile)
	var preAuditBuf WireApplicabilityAudit
	opts := CompileOptions{AsOfDay: asOfDay, UnifiedLine: unifiedLine, ClaimsSource: claimsSrc, WireApplicabilityActive: wireBacking, WireFoldOptions: wireOpts, NonMainEntityRecallVerified: nonMainVerified, ActiveSources: activeSources, ExitQuarantine: q}
	if wireBacking && wireOpts != nil && (profile == StandingProfileApplicability || profile == StandingProfileNucleus4K) {
		opts.wirePreExcludeAudit = &preAuditBuf
	}
	if claimsSrc != nil {
		opts.UnifiedLineContext = settle.ClaimsContext{
			KnownProjects:  claimsSrc.KnownProjects,
			MainSpaceNames: claimsSrc.MainSpaceNames,
			TodoClosed:     claimsSrc.TodoClosed,
		}
	}
	opts.UnifiedLineContext = bindStateClaimsContext(st, opts.UnifiedLineContext)
	if session != nil {
		opts.UnifiedLineOptions = &exitline.Options{Session: session}
	}
	switch profile {
	case StandingProfileCore15:
		// The compileStandingWithOptions effective-options projection copies AllocMode (and the
		// carrier-derived alloc mode) but not the newer StandingProfile field; the reserved
		// "core15" alloc mode is the channel that reaches residentWithinWithTrace's core15 branch.
		opts.AllocMode = StandingProfileCore15
	case StandingProfileApplicability:
		opts.StandingProfile = StandingProfileApplicability
		opts.AllocMode = StandingProfileApplicability
		opts.UnifiedLine = true
	case StandingProfileNucleus4K:
		opts.StandingProfile = StandingProfileNucleus4K
		opts.AllocMode = StandingProfileNucleus4K
		opts.UnifiedLine = true
	}
	chosen, _ := compileStandingWithOptions(st, extras, room, false, opts)
	var preAudit *WireApplicabilityAudit
	if preAuditBuf.NoSend > 0 {
		cp := preAuditBuf.Clone()
		preAudit = &cp
	}
	out := make(map[string]standing, len(chosen))
	if profile == StandingProfileCore15 {
		// Assign ranks in selector priority order (descending) so the page's standing-first rank
		// sort emits the core15 order unchanged; at most Core15MaxRules lines -> ranks >= 976.
		for i, c := range chosen {
			out[c.ID] = standing{rank: Core15RankBase - i, text: c.Text}
		}
		return out, preAudit
	}
	if profile == StandingProfileApplicability {
		// Assign ranks in descending retention-priority order so the hub standing
		// sort preserves the evidence-ordered selection.
		for i, c := range chosen {
			out[c.ID] = standing{rank: max(1, ApplicabilityRankBase-i), text: c.Text}
		}
		return out, preAudit
	}
	if profile == StandingProfileNucleus4K {
		for i, c := range chosen {
			out[c.ID] = standing{rank: max(1, Nucleus4KRankBase-i), text: c.Text, prequalified: true, who: slices.Clone(c.ruleExecutors)}
		}
		return out, preAudit
	}
	hotCount := 0
	for _, c := range chosen {
		if c.Bucket == BucketHot {
			hotCount++
		}
	}
	hotBase := hotRankBase(hotCount)
	hotIdx, standIdx := 0, 0
	for _, c := range chosen {
		if c.Bucket == BucketHot {
			out[c.ID] = standing{rank: hotBase - hotIdx, text: c.Text}
			hotIdx++
		} else {
			out[c.ID] = standing{rank: max(1, rankStand-standIdx), text: c.Text}
			standIdx++
		}
	}
	return out, preAudit
}
