package store

import (
	"strings"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

const maxTypeRenameHops = 8

type facetRenameEntry struct {
	first    *entry.TypeDef // typed pointer to &defs[0] prevents GC address reuse (ABA)
	len      int
	resolved map[string]string // norm.Q(oldName) -> norm.Q(finalTarget); nil when facet has no renames
}

type typeRenameCache struct {
	mu      sync.RWMutex
	byFacet map[entry.Facet]facetRenameEntry
}

func newTypeRenameCache() *typeRenameCache {
	return &typeRenameCache{}
}

func buildFacetRenameEntry(defs []entry.TypeDef) facetRenameEntry {
	if len(defs) == 0 {
		return facetRenameEntry{}
	}
	fe := facetRenameEntry{
		first: &defs[0],
		len:   len(defs),
	}
	hasRename := false
	for i := range defs {
		if defs[i].Renamed != "" {
			hasRename = true
			break
		}
	}
	if !hasRename {
		return fe
	}
	seen := make(map[string]struct{}, len(defs))
	direct := make(map[string]string)
	for i := range defs {
		q := norm.Q(defs[i].Name)
		if _, dup := seen[q]; dup {
			continue
		}
		seen[q] = struct{}{}
		if defs[i].Renamed != "" {
			direct[q] = defs[i].Renamed
		}
	}
	if len(direct) == 0 {
		return fe
	}
	resolved := make(map[string]string, len(direct))
	for startQ, firstTarget := range direct {
		cur := firstTarget
		for hop := 1; hop < maxTypeRenameHops; hop++ {
			next, ok := direct[norm.Q(cur)]
			if !ok {
				break
			}
			cur = next
		}
		resolved[startQ] = norm.Q(cur)
	}
	fe.resolved = resolved
	return fe
}

// BuildFacetTypeRenameMap computes the resolved norm.Q(old) -> norm.Q(target)
// map for defs (or nil when no TypeDef in defs carries a rename). Callers with
// bare State literals can use it to cache per-facet resolution locally.
func BuildFacetTypeRenameMap(defs []entry.TypeDef) map[string]string {
	return buildFacetRenameEntry(defs).resolved
}

// HasTypeRenameCache reports whether s carries a concurrency-safe per-State
// lazy type rename cache (true for all opened stores, projections, and clones).
func (s *State) HasTypeRenameCache() bool {
	return s != nil && s.typeRenames != nil
}

// InvalidateTypeRenameCache clears cached per-facet type rename mappings on s
// after an in-place TypeDef.Renamed mutation.
func (s *State) InvalidateTypeRenameCache() {
	if s == nil || s.typeRenames == nil {
		return
	}
	s.typeRenames.mu.Lock()
	s.typeRenames.byFacet = nil
	s.typeRenames.mu.Unlock()
}

// ResolveTypeGroup resolves rawType through s.Types[facet]'s rename chain (up
// to 8 hops) and returns (norm.Q(finalName), true), or ("", false) when rawType
// is blank.
func (s *State) ResolveTypeGroup(facet entry.Facet, rawType string) (string, bool) {
	name := strings.TrimSpace(rawType)
	if name == "" {
		return "", false
	}
	if s == nil {
		return norm.Q(name), true
	}
	defs := s.Types[facet]
	if len(defs) == 0 {
		return norm.Q(name), true
	}
	if c := s.typeRenames; c != nil {
		first := &defs[0]
		n := len(defs)
		c.mu.RLock()
		fe, ok := c.byFacet[facet]
		c.mu.RUnlock()
		if !ok || fe.first != first || fe.len != n {
			fe = buildFacetRenameEntry(defs)
			c.mu.Lock()
			if c.byFacet == nil {
				c.byFacet = make(map[entry.Facet]facetRenameEntry, len(s.Types))
			}
			c.byFacet[facet] = fe
			c.mu.Unlock()
		}
		q := norm.Q(name)
		if fe.resolved != nil {
			if target, hit := fe.resolved[q]; hit {
				return target, true
			}
		}
		return q, true
	}
	// Bare &State{} literal without an initialized cache: avoid NFKC completely
	// when the facet carries no renamed TypeDefs.
	hasRename := false
	for i := range defs {
		if defs[i].Renamed != "" {
			hasRename = true
			break
		}
	}
	if !hasRename {
		return norm.Q(name), true
	}
	for i := 0; i < maxTypeRenameHops; i++ {
		q := norm.Q(name)
		found := -1
		for j := range defs {
			if norm.Q(defs[j].Name) == q {
				found = j
				break
			}
		}
		if found < 0 || defs[found].Renamed == "" {
			break
		}
		name = defs[found].Renamed
	}
	return norm.Q(name), true
}
