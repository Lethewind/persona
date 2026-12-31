package memsrc

import (
	"encoding/hex"
	"hash/fnv"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Wire node-ID alignment omission and degradation reason codes recorded on
// WireApplicabilityAudit. Never collide with settle's FoldNoSend*,
// FoldViolation*, or existing WireNoSend* / WireDegrade* keys.
const (
	// WireNoSendUnalignedUserExclusion marks an entry omitted whole because a
	// user-grade excluded place could not be deterministically aligned to Hub
	// coordinates; dropping it would violate what the user explicitly excluded.
	WireNoSendUnalignedUserExclusion = "unaligned_user_exclusion"
	// WireNoSendUnalignedUserReincluded marks an entry omitted whole because a
	// user-grade reincluded place could not be aligned; dropping it would let a
	// parent exclusion silently block a place the user explicitly reopened.
	WireNoSendUnalignedUserReincluded = "unaligned_user_reincluded"
	// WireNoSendAlignCollisionUser marks an entry omitted whole because
	// many-to-one alignment mapped a user-grade excluded node and a user-grade
	// reincluded node onto the same Hub coordinate.
	WireNoSendAlignCollisionUser = "align_collision_user"

	WireDegradeUnalignedTask                     = "unaligned_task"
	WireDegradeUnalignedProject                  = "unaligned_project"
	WireDegradeUnalignedSpace                    = "unaligned_space"
	WireDegradeUnalignedReadingExclusionDropped  = "unaligned_reading_exclusion_dropped"
	WireDegradeUnalignedReadingReincludedDropped = "unaligned_reading_reincluded_dropped"
	WireDegradeAlignCollisionReadingDropped      = "align_collision_reading_dropped"
	WireDegradeReadingExclusionBoundsDropped     = "reading_exclusion_bounds_dropped"
	WireDegradeReadingReincludedBoundsDropped    = "reading_reincluded_bounds_dropped"
	WireDegradeReadingExclusionNotExpressible    = "reading_exclusion_not_expressible"
)

// Coarsening reason codes recorded in WireApplicabilityAudit.AlignedCoarsenedReasons.
const (
	WireCoarsenLogicalRoot  = "logical_root"
	WireCoarsenProjectSlug  = "project_slug"
	WireCoarsenSameSetMerge = "same_set_merge"
)

// WireSessionPlace holds the resolved Hub coordinates for one bare conversation
// or task-session ID returned by assistant.session_places, keyed by bare ID.
// Populated asynchronously from local cache; memory.entries reads only
// immutable snapshots with zero RPCs.
type WireSessionPlace struct {
	Found       bool   `json:"found"`
	LogicalID   string `json:"logical_id,omitempty"`
	Main        bool   `json:"main,omitempty"`
	Space       string `json:"space,omitempty"`
	SpaceDomain string `json:"space_domain,omitempty"`
	Project     string `json:"project,omitempty"`
}

// WireConversationPlace holds the resolved Hub space, space domain, and project slug for one
// assistant conversation keyed by its bare conversation ID (without "chats/persona-").
type WireConversationPlace struct {
	Space       string `json:"space,omitempty"`
	SpaceDomain string `json:"space_domain,omitempty"`
	Project     string `json:"project,omitempty"`
}

type wireLookupRes[T comparable] struct {
	v  T
	ok bool
}

// wirePlaceTrackerMaxKeys bounds the total number of distinct observed lookup
// keys retained across t.proj, t.sess, and t.conv while ImpactVersion stays
// unchanged. Once exceeded, the tracker marks itself overflowed and stops
// storing new keys so memory stays bounded; the next Reconcile fails closed,
// rotates ImpactVersion, and starts fresh on the new index's empty tracker.
const wirePlaceTrackerMaxKeys = 16384

type wirePlaceTracker struct {
	mu         sync.RWMutex
	owner      *WirePlaceIndex
	maxKeys    int // 0 uses wirePlaceTrackerMaxKeys
	overflowed bool
	proj       map[string]wireLookupRes[string]
	sess       map[string]wireLookupRes[WireSessionPlace]
	conv       map[string]wireLookupRes[WireConversationPlace]
}

func (t *wirePlaceTracker) limit() int {
	if t.maxKeys > 0 {
		return t.maxKeys
	}
	return wirePlaceTrackerMaxKeys
}

func (t *wirePlaceTracker) totalKeysLocked() int {
	return len(t.proj) + len(t.sess) + len(t.conv)
}

var wirePlaceImpactSeq atomic.Uint64

func nextImpactVer() string { return "imp:" + strconv.FormatUint(wirePlaceImpactSeq.Add(1), 10) }

// WirePlaceIndex is an immutable snapshot of deterministic coordinate mappings
// consumed by AlignWireWhereForHub on the memory.entries read path.
type WirePlaceIndex struct {
	Version       string                           // full index content fingerprint (swaps snapshot when changed)
	ImpactVersion string                           // cache-key version preserved across irrelevant index refreshes
	Sessions      map[string]WireSessionPlace      // normalized bare session/conversation ID -> resolved coords
	Conversations map[string]WireConversationPlace // normalized "<convID>" -> resolved coords
	// projectKeys maps normalized exact project keys (ID, KBSlug(ID), Name,
	// KBSlug(Name), Aliases, Dirs full paths and directory basenames) to a
	// unique KB project slug. An empty string value poisons an ambiguous key
	// shared by two or more KB projects. Substring matching is never used.
	projectKeys map[string]string
	tracker     *wirePlaceTracker
	superseded  atomic.Bool
}

func (idx *WirePlaceIndex) EffectiveVersion() string {
	if idx == nil {
		return ""
	}
	if idx.ImpactVersion != "" {
		return idx.ImpactVersion
	}
	return idx.Version
}

func (idx *WirePlaceIndex) Cacheable() bool { return idx == nil || !idx.superseded.Load() }

func wireFoldPlaceVersion(wo *WireFoldOptions) string {
	if wo == nil || wo.PlaceIndex == nil {
		return ""
	}
	return wo.PlaceIndex.Version
}

func recordWireLookup[T comparable](idx *WirePlaceIndex, m *map[string]wireLookupRes[T], k string, v T, ok bool) {
	t := idx.tracker
	if t == nil || idx.superseded.Load() {
		return
	}
	want := wireLookupRes[T]{v: v, ok: ok}
	t.mu.RLock()
	got, hit := (*m)[k]
	skip := t.owner == idx && ((hit && got == want) || t.overflowed)
	t.mu.RUnlock()
	if skip {
		return
	}
	t.mu.Lock()
	if t.owner == idx && !idx.superseded.Load() {
		if _, exists := (*m)[k]; exists {
			(*m)[k] = want
		} else if t.overflowed || t.totalKeysLocked() >= t.limit() {
			t.overflowed = true
		} else {
			if *m == nil {
				*m = make(map[string]wireLookupRes[T])
			}
			(*m)[k] = want
		}
	}
	t.mu.Unlock()
}

func wireLookupsChanged[T comparable](m map[string]wireLookupRes[T], fn func(string) (T, bool)) bool {
	for k, want := range m {
		if v, ok := fn(k); (wireLookupRes[T]{v: v, ok: ok}) != want {
			return true
		}
	}
	return false
}

// Reconcile replays keys observed on prev against idx; if all match it inherits
// prev's ImpactVersion and tracker (returning false), else allocates a fresh one.
func (idx *WirePlaceIndex) Reconcile(prev *WirePlaceIndex) bool {
	if idx == nil || prev == idx {
		return false
	}
	if prev == nil || prev.tracker == nil {
		if prev != nil {
			prev.superseded.Store(true)
		}
		if idx.ImpactVersion == "" {
			idx.ImpactVersion = nextImpactVer()
		}
		return true
	}
	t := prev.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	prev.superseded.Store(true)
	if t.owner != prev ||
		t.overflowed ||
		wireLookupsChanged(t.sess, func(k string) (WireSessionPlace, bool) { sp, ok := idx.Sessions[k]; return sp, ok }) ||
		wireLookupsChanged(t.conv, func(k string) (WireConversationPlace, bool) { cp, ok := idx.Conversations[k]; return cp, ok }) ||
		wireLookupsChanged(t.proj, idx.lookupKBProjectRaw) {
		if t.owner == prev {
			t.owner = nil
		}
		idx.ImpactVersion = nextImpactVer()
		return true
	}
	t.owner, idx.tracker, idx.ImpactVersion = idx, t, prev.EffectiveVersion()
	return false
}

// BuildWirePlaceIndex builds an immutable WirePlaceIndex from known KB
// projects, optional per-project local directory paths, resolved agent session
// places, and resolved assistant conversation places.
func BuildWirePlaceIndex(projects []entry.KBProject, projectDirs map[string][]string, sessions map[string]WireSessionPlace, conversations map[string]WireConversationPlace) *WirePlaceIndex {
	idx := &WirePlaceIndex{
		projectKeys: make(map[string]string, len(projects)*4),
	}
	addProjectKey := func(rawKey, slug string) {
		k := normalizeWirePlaceID(rawKey)
		if k == "" || slug == "" {
			return
		}
		if prev, exists := idx.projectKeys[k]; exists {
			if prev != slug {
				idx.projectKeys[k] = "" // poison ambiguous key
			}
			return
		}
		idx.projectKeys[k] = slug
	}
	for _, pr := range projects {
		slug := pr.ID
		if strings.TrimSpace(slug) == "" {
			slug = export.KBSlug(pr.Name)
		}
		if strings.TrimSpace(slug) == "" {
			continue
		}
		candidates := []string{
			pr.ID,
			slug,
			export.KBSlug(pr.ID),
			pr.Name,
			export.KBSlug(pr.Name),
		}
		for _, alias := range pr.Aliases {
			candidates = append(candidates, alias, export.KBSlug(alias))
		}
		for _, c := range candidates {
			addProjectKey(c, slug)
		}
		var dirs []string
		if len(pr.Dirs) > 0 {
			dirs = append(dirs, pr.Dirs...)
		}
		if len(projectDirs) > 0 {
			dirs = append(dirs, projectDirs[pr.ID]...)
			if normID := normalizeWirePlaceID(pr.ID); normID != "" && normID != pr.ID {
				dirs = append(dirs, projectDirs[normID]...)
			}
		}
		for _, d := range dirs {
			dirPath := parseWireKBDirPath(d)
			if dirPath == "" {
				continue
			}
			addProjectKey(dirPath, slug)
			if base := path.Base(dirPath); base != "" && base != "." && base != "/" {
				addProjectKey(base, slug)
			}
		}
	}
	if len(sessions) > 0 {
		idx.Sessions = make(map[string]WireSessionPlace, len(sessions))
		for k, v := range sessions {
			nk := normalizeWirePlaceID(k)
			if nk == "" {
				continue
			}
			idx.Sessions[nk] = WireSessionPlace{
				Found:       v.Found,
				LogicalID:   v.LogicalID,
				Main:        v.Main,
				Space:       v.Space,
				SpaceDomain: v.SpaceDomain,
				Project:     v.Project,
			}
		}
	}
	if len(conversations) > 0 {
		idx.Conversations = make(map[string]WireConversationPlace, len(conversations))
		for k, v := range conversations {
			nk := normalizeWirePlaceID(k)
			if nk == "" {
				continue
			}
			idx.Conversations[nk] = WireConversationPlace{
				Space:       v.Space,
				SpaceDomain: v.SpaceDomain,
				Project:     v.Project,
			}
		}
	}
	idx.Version = computeWirePlaceIndexVersion(idx)
	idx.tracker = &wirePlaceTracker{owner: idx}
	return idx
}

// parseWireKBDirPath mirrors the hub's kb.Engine.ProjectsForDir directory
// format ("<machine>:<path>" or bare "<path>"), returning the path with
// trailing slashes trimmed and no other rewriting.
func parseWireKBDirPath(raw string) string {
	_, p, ok := strings.Cut(raw, ":")
	if !ok {
		p = raw
	}
	p = strings.TrimRight(p, "/")
	if strings.TrimSpace(p) == "" {
		return ""
	}
	return p
}

func (idx *WirePlaceIndex) lookupSession(rawID string) (WireSessionPlace, bool) {
	if idx == nil {
		return WireSessionPlace{}, false
	}
	k := normalizeWirePlaceID(rawID)
	if k == "" {
		return WireSessionPlace{}, false
	}
	sp, ok := idx.Sessions[k]
	if idx.tracker != nil {
		recordWireLookup(idx, &idx.tracker.sess, k, sp, ok)
	}
	return sp, ok
}

func (idx *WirePlaceIndex) lookupConversation(convID string) (WireConversationPlace, bool) {
	if idx == nil {
		return WireConversationPlace{}, false
	}
	k := normalizeWirePlaceID(convID)
	if k == "" {
		return WireConversationPlace{}, false
	}
	cp, ok := idx.Conversations[k]
	if idx.tracker != nil {
		recordWireLookup(idx, &idx.tracker.conv, k, cp, ok)
	}
	return cp, ok
}

func (idx *WirePlaceIndex) lookupKBProjectRaw(trimmed string) (string, bool) {
	if idx == nil || len(idx.projectKeys) == 0 || trimmed == "" {
		return "", false
	}
	cands := []string{trimmed}
	if dirPath := parseWireKBDirPath(trimmed); dirPath != "" && dirPath != trimmed {
		cands = append(cands, dirPath)
	}
	stripped := stripWireProjectPrefix(trimmed)
	if stripped != "" && stripped != trimmed {
		cands = append(cands, stripped)
	}
	if sl := export.KBSlug(stripped); sl != "" {
		cands = append(cands, sl)
	}
	for _, c := range cands {
		k := normalizeWirePlaceID(c)
		if k == "" {
			continue
		}
		if slug, exists := idx.projectKeys[k]; exists {
			if slug == "" {
				return "", false // poisoned ambiguous key
			}
			return slug, true
		}
	}
	return "", false
}

// LookupKBProject resolves a project identifier deterministically against the
// exact poisoned KB project index (never using substring matching). Returns
// ("", false) when unknown or ambiguous across two or more projects.
func (idx *WirePlaceIndex) LookupKBProject(raw string) (string, bool) {
	if idx == nil {
		return "", false
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	slug, ok := idx.lookupKBProjectRaw(trimmed)
	if idx.tracker != nil {
		if nk := normalizeWirePlaceID(trimmed); nk != "" {
			recordWireLookup(idx, &idx.tracker.proj, nk, slug, ok)
		}
	}
	return slug, ok
}

func stripWireProjectPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	for {
		low := strings.ToLower(s)
		switch {
		case strings.HasPrefix(low, "scope:project:"):
			s = strings.TrimSpace(s[len("scope:project:"):])
		case strings.HasPrefix(low, "project:"):
			s = strings.TrimSpace(s[len("project:"):])
		case strings.HasPrefix(low, "projects/"):
			s = strings.TrimSpace(s[len("projects/"):])
		default:
			return s
		}
	}
}

func computeWirePlaceIndexVersion(idx *WirePlaceIndex) string {
	if idx == nil {
		return ""
	}
	h := fnv.New128a()
	writeSep := func(tag, val string) {
		_, _ = h.Write([]byte(tag))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(val))
		_, _ = h.Write([]byte{0})
	}
	if len(idx.projectKeys) > 0 {
		ks := make([]string, 0, len(idx.projectKeys))
		for k := range idx.projectKeys {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			writeSep("p:"+k, idx.projectKeys[k])
		}
	}
	if len(idx.Sessions) > 0 {
		ks := make([]string, 0, len(idx.Sessions))
		for k := range idx.Sessions {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			v := idx.Sessions[k]
			tag := "sess-miss:" + k
			if v.Found {
				tag = "sess-hit:" + k
			}
			mainFlag := "0"
			if v.Main {
				mainFlag = "1"
			}
			writeSep(tag, v.LogicalID+"|"+mainFlag+"|"+v.Space+"|"+v.SpaceDomain+"|"+v.Project)
		}
	}
	if len(idx.Conversations) > 0 {
		ks := make([]string, 0, len(idx.Conversations))
		for k := range idx.Conversations {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			v := idx.Conversations[k]
			writeSep("c:"+k, v.Space+"|"+v.SpaceDomain+"|"+v.Project)
		}
	}
	var sum [16]byte
	h.Sum(sum[:0])
	return "idx:" + hex.EncodeToString(sum[:])
}

// SpaceDomains extracts the normalized Hub-resolved space -> domain map from
// the index's cached conversations and sessions. Returns nil when no space
// carries a Hub-resolved domain (for example, on older hubs).
func (idx *WirePlaceIndex) SpaceDomains() map[string]string {
	if idx == nil {
		return nil
	}
	var out map[string]string
	record := func(space, domain string) {
		sp := strings.ToLower(strings.TrimSpace(space))
		if sp == "" {
			return
		}
		dom := NormalizeHubSpaceDomain(domain)
		if sp == WireDomainHealth {
			dom = WireDomainHealth
		}
		if dom == "" {
			return
		}
		if out == nil {
			out = make(map[string]string, 4)
		}
		out[sp] = dom
	}
	for _, c := range idx.Conversations {
		record(c.Space, c.SpaceDomain)
	}
	for _, s := range idx.Sessions {
		if s.Found && !s.Main {
			record(s.Space, s.SpaceDomain)
		}
	}
	return out
}

func wirePlaceKey(p settle.WirePlace) string {
	return strings.ToLower(strings.TrimSpace(p.Kind)) + "\x00" + normalizeWirePlaceID(p.ID)
}

// wireWhereGradeMeta tracks per-node reading-grade vs user-grade provenance and
// parent exclusion links for where.Excluded and where.Reincluded nodes. Any
// surviving node not listed in readingExcluded / readingReincluded is
// user-grade (matching settle.WireApplicability).
type wireWhereGradeMeta struct {
	readingExcluded   map[string]bool
	readingReincluded map[string]bool
	reincludedParents map[string][]string
}

func newWireWhereGradeMeta(w settle.WireApplicability) wireWhereGradeMeta {
	var m wireWhereGradeMeta
	if len(w.ReadingExcluded) > 0 {
		m.readingExcluded = make(map[string]bool, len(w.ReadingExcluded))
		for _, p := range w.ReadingExcluded {
			m.readingExcluded[wirePlaceKey(p)] = true
		}
	}
	if len(w.ReadingReincluded) > 0 {
		m.readingReincluded = make(map[string]bool, len(w.ReadingReincluded))
		for _, p := range w.ReadingReincluded {
			m.readingReincluded[wirePlaceKey(p)] = true
		}
	}
	if len(w.ReincludedParents) > 0 {
		m.reincludedParents = make(map[string][]string, len(w.ReincludedParents))
		for _, rp := range w.ReincludedParents {
			rk := wirePlaceKey(rp.Node)
			ps := make([]string, 0, len(rp.Excluded))
			for _, ex := range rp.Excluded {
				ek := wirePlaceKey(ex)
				if !slices.Contains(ps, ek) {
					ps = append(ps, ek)
				}
			}
			m.reincludedParents[rk] = ps
		}
	}
	return m
}

func (m wireWhereGradeMeta) clone() wireWhereGradeMeta {
	var out wireWhereGradeMeta
	if len(m.readingExcluded) > 0 {
		out.readingExcluded = make(map[string]bool, len(m.readingExcluded))
		for k, v := range m.readingExcluded {
			out.readingExcluded[k] = v
		}
	}
	if len(m.readingReincluded) > 0 {
		out.readingReincluded = make(map[string]bool, len(m.readingReincluded))
		for k, v := range m.readingReincluded {
			out.readingReincluded[k] = v
		}
	}
	if len(m.reincludedParents) > 0 {
		out.reincludedParents = make(map[string][]string, len(m.reincludedParents))
		for k, v := range m.reincludedParents {
			out.reincludedParents[k] = slices.Clone(v)
		}
	}
	return out
}

func (m wireWhereGradeMeta) isReadingExcluded(key string) bool {
	return len(m.readingExcluded) > 0 && m.readingExcluded[key]
}

func (m wireWhereGradeMeta) isReadingReincluded(key string) bool {
	return len(m.readingReincluded) > 0 && m.readingReincluded[key]
}

type wireNodeFailure struct {
	key       string
	reason    string
	fromAlign bool
}

// wireWhereIssues collects all where-dimension failures from both Hub
// pre-check validation and node-ID alignment so every failure flows through
// the single resolveWireWhereIssue disposal function.
type wireWhereIssues struct {
	droppedUserExclusions    []string
	droppedReadingExclusions []string
	badExcluded              []wireNodeFailure
	badReincluded            []wireNodeFailure
	collisions               []string
	wholeWhereReasons        []string
	wholeWhereFromAlign      bool
}

func (is *wireWhereIssues) empty() bool {
	return len(is.droppedUserExclusions) == 0 &&
		len(is.droppedReadingExclusions) == 0 &&
		len(is.badExcluded) == 0 &&
		len(is.badReincluded) == 0 &&
		len(is.collisions) == 0 &&
		len(is.wholeWhereReasons) == 0
}

func (is *wireWhereIssues) addWholeReason(reason string, fromAlign bool) {
	if reason == "" {
		return
	}
	if !slices.Contains(is.wholeWhereReasons, reason) {
		is.wholeWhereReasons = append(is.wholeWhereReasons, reason)
	}
	if fromAlign {
		is.wholeWhereFromAlign = true
	}
}

func (is *wireWhereIssues) addBadExcluded(key, reason string, fromAlign bool) {
	for i := range is.badExcluded {
		if is.badExcluded[i].key == key {
			if fromAlign {
				is.badExcluded[i].fromAlign = true
			}
			return
		}
	}
	is.badExcluded = append(is.badExcluded, wireNodeFailure{key: key, reason: reason, fromAlign: fromAlign})
}

func (is *wireWhereIssues) addBadReincluded(key, reason string, fromAlign bool) {
	for i := range is.badReincluded {
		if is.badReincluded[i].key == key {
			if fromAlign {
				is.badReincluded[i].fromAlign = true
			}
			return
		}
	}
	is.badReincluded = append(is.badReincluded, wireNodeFailure{key: key, reason: reason, fromAlign: fromAlign})
}

func (is *wireWhereIssues) addCollision(key string) {
	if key != "" && !slices.Contains(is.collisions, key) {
		is.collisions = append(is.collisions, key)
	}
}

func isOfflineTruncatedConvID(convID string) bool {
	if len(convID) != 8 {
		return false
	}
	for i := 0; i < len(convID); i++ {
		c := convID[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func resolveProjectFromEvidence(st *store.State, rawProjectID string, backing []*entry.Entry, idx *WirePlaceIndex) (slug string, found bool, conflict bool) {
	if idx == nil || len(backing) == 0 {
		return "", false, false
	}
	wantKey := normalizeWirePlaceID(stripWireProjectPrefix(rawProjectID))
	if wantKey == "" {
		return "", false, false
	}
	var resolved string
	for _, e := range backing {
		if e == nil {
			continue
		}
		for _, ev := range st.EntryEvidence(e) {
			wsKey := normalizeWirePlaceID(stripWireProjectPrefix(ev.Workspace))
			if wsKey != wantKey {
				continue
			}
			ref := strings.TrimSpace(ev.Ref)
			var proj string
			switch {
			case strings.HasPrefix(ref, "agents/"):
				rest := strings.TrimPrefix(ref, "agents/")
				if m, s, ok := strings.Cut(rest, "/"); ok && strings.TrimSpace(m) != "" && s != "" {
					if sp, ok := idx.lookupSession(s); ok && sp.Found {
						if sp.Project != "" {
							proj = sp.Project
						} else if sp.LogicalID != "" {
							if cp, ok := idx.lookupConversation(sp.LogicalID); ok && cp.Project != "" {
								proj = cp.Project
							}
						}
					}
				}
			case strings.HasPrefix(ref, "chats/persona-"):
				cid := strings.TrimPrefix(ref, "chats/persona-")
				if sp, ok := idx.lookupSession(cid); ok && sp.Found {
					if sp.Project != "" {
						proj = sp.Project
					} else if sp.LogicalID != "" {
						if cp, ok := idx.lookupConversation(sp.LogicalID); ok && cp.Project != "" {
							proj = cp.Project
						}
					}
				}
				if proj == "" {
					if cp, ok := idx.lookupConversation(cid); ok && cp.Project != "" {
						proj = cp.Project
					}
				}
			}
			if proj == "" {
				continue
			}
			if resolved == "" {
				resolved = proj
			} else if normalizeWirePlaceID(resolved) != normalizeWirePlaceID(proj) {
				return "", false, true
			}
		}
	}
	if resolved != "" {
		return resolved, true, false
	}
	return "", false, false
}

type wireAlignStats struct {
	coarsened             bool
	coarsenedReasons      []string
	unalignedAgentSession bool
}

func (s *wireAlignStats) addCoarsened(reason string) {
	s.coarsened = true
	if reason != "" && !slices.Contains(s.coarsenedReasons, reason) {
		s.coarsenedReasons = append(s.coarsenedReasons, reason)
	}
}

// alignWirePlaceNode deterministically converts one extension-internal
// WirePlace to Hub coordinates using idx and backing evidence. Never guesses on
// ambiguity or conflict, and never trims, lowercases, or collapses whitespace
// on emitted place IDs (the hub's placeCoord owns normalization).
func alignWirePlaceNode(st *store.State, node settle.WirePlace, backing []*entry.Entry, idx *WirePlaceIndex) (aligned settle.WirePlace, coarsenReason string, ok bool, unalignedReason string, unalignedAgentSession bool) {
	switch node.Kind {
	case settle.WirePlaceSystem:
		if !validWirePlaceID(node.ID) {
			return settle.WirePlace{}, "", false, WireDegradeUnalignedSpace, false
		}
		return node, "", true, "", false

	case settle.WirePlaceSpace:
		if !validWirePlaceID(node.ID) {
			return settle.WirePlace{}, "", false, WireDegradeUnalignedSpace, false
		}
		return node, "", true, "", false

	case settle.WirePlaceTask:
		raw := node.ID
		if raw == "" || !utf8.ValidString(raw) || strings.TrimSpace(raw) == "" || hasWireControlChar(raw) {
			return settle.WirePlace{}, "", false, WireDegradeUnalignedTask, false
		}
		switch {
		case strings.HasPrefix(raw, "chats/persona-"):
			convID := strings.TrimPrefix(raw, "chats/persona-")
			if convID == "" {
				return settle.WirePlace{}, "", false, WireDegradeUnalignedTask, false
			}
			if sp, hit := idx.lookupSession(convID); hit {
				if !sp.Found {
					return settle.WirePlace{}, "", false, WireDegradeUnalignedTask, false
				}
				targetID := sp.LogicalID
				if targetID == "" {
					targetID = convID
				}
				if !validWirePlaceID(targetID) {
					return settle.WirePlace{}, "", false, WireDegradeUnalignedTask, false
				}
				out := node
				out.ID = targetID
				if normalizeWirePlaceID(targetID) != normalizeWirePlaceID(convID) {
					return out, WireCoarsenLogicalRoot, true, "", false
				}
				return out, "", true, "", false
			}
			if isOfflineTruncatedConvID(convID) {
				if _, found := idx.lookupConversation(convID); !found {
					return settle.WirePlace{}, "", false, WireDegradeUnalignedTask, false
				}
			}
			out := node
			out.ID = convID
			return out, "", true, "", false

		case strings.HasPrefix(raw, "todos/"):
			todoID := strings.TrimPrefix(raw, "todos/")
			if todoID == "" {
				return settle.WirePlace{}, "", false, WireDegradeUnalignedTask, false
			}
			out := node
			out.ID = todoID
			return out, "", true, "", false

		case strings.HasPrefix(raw, "agents/"):
			rest := strings.TrimPrefix(raw, "agents/")
			machine, session, hasSlash := strings.Cut(rest, "/")
			if !hasSlash || strings.TrimSpace(machine) == "" || session == "" {
				return settle.WirePlace{}, "", false, WireDegradeUnalignedTask, true
			}
			sp, found := idx.lookupSession(session)
			if !found || !sp.Found {
				return settle.WirePlace{}, "", false, WireDegradeUnalignedTask, true
			}
			targetID := sp.LogicalID
			if targetID == "" {
				targetID = session
			}
			if !validWirePlaceID(targetID) {
				return settle.WirePlace{}, "", false, WireDegradeUnalignedTask, false
			}
			out := node
			out.ID = targetID
			if normalizeWirePlaceID(targetID) != normalizeWirePlaceID(session) {
				return out, WireCoarsenLogicalRoot, true, "", false
			}
			return out, "", true, "", false

		default:
			// External chats (chats/<non-persona>) and non-session units (asks/,
			// ledger/, about/me, memory/, docs/, etc.) are not Hub task IDs.
			return settle.WirePlace{}, "", false, WireDegradeUnalignedTask, false
		}

	case settle.WirePlaceProject:
		if !validWirePlaceID(node.ID) {
			return settle.WirePlace{}, "", false, WireDegradeUnalignedProject, false
		}
		origNorm := normalizeWirePlaceID(node.ID)
		if slug, found, conflict := resolveProjectFromEvidence(st, node.ID, backing, idx); conflict {
			return settle.WirePlace{}, "", false, WireDegradeUnalignedProject, false
		} else if found {
			out := node
			out.ID = slug
			if origNorm != normalizeWirePlaceID(slug) {
				return out, WireCoarsenProjectSlug, true, "", false
			}
			return out, "", true, "", false
		}
		if slug, found := idx.LookupKBProject(node.ID); found {
			out := node
			out.ID = slug
			if origNorm != normalizeWirePlaceID(slug) {
				return out, WireCoarsenProjectSlug, true, "", false
			}
			return out, "", true, "", false
		}
		return settle.WirePlace{}, "", false, WireDegradeUnalignedProject, false

	default:
		return settle.WirePlace{}, "", false, WireDegradeWhereOtherBounds, false
	}
}

// alignWireWhereForHub aligns where coordinates against idx using deterministic
// mappings, performs same-set deduplication (inheriting user-grade when user
// and reading nodes merge), and reports every unaligned node and cross-set
// collision in issues so resolveWireWhereIssue remains the single disposal
// function for both Hub pre-check and node-ID alignment.
func alignWireWhereForHub(st *store.State, where *settle.WireWhere, meta wireWhereGradeMeta, backing []*entry.Entry, idx *WirePlaceIndex) (*settle.WireWhere, wireWhereGradeMeta, wireWhereIssues, wireAlignStats) {
	var issues wireWhereIssues
	var stats wireAlignStats
	if where == nil {
		return nil, meta, issues, stats
	}
	out := &settle.WireWhere{Mode: where.Mode}
	outMeta := wireWhereGradeMeta{}

	// 1. Align and deduplicate positive Places.
	if len(where.Places) > 0 {
		seenPlaces := make(map[string]bool, len(where.Places))
		out.Places = make([]settle.WirePlace, 0, len(where.Places))
		for _, p := range where.Places {
			aligned, coarseReason, ok, reason, agentMiss := alignWirePlaceNode(st, p, backing, idx)
			if !ok {
				if where.Mode == settle.WireModeUnstated {
					// Unstated provenance places are for display tails only and never
					// filter; retain unaligned provenance nodes as-is without degrading.
					pk := wirePlaceKey(p)
					if seenPlaces[pk] {
						stats.addCoarsened(WireCoarsenSameSetMerge)
						continue
					}
					seenPlaces[pk] = true
					out.Places = append(out.Places, p)
					continue
				}
				if agentMiss {
					stats.unalignedAgentSession = true
				}
				invalidSyntax := false
				if !validWirePlaceKind(p.Kind) || utf8.RuneCountInString(p.Name) > wirePlaceNameMax {
					issues.addWholeReason(WireDegradeWhereOtherBounds, false)
					invalidSyntax = true
				}
				if !validWirePlaceID(p.ID) {
					issues.addWholeReason(invalidWirePlaceIDReason(p.Kind), false)
					invalidSyntax = true
				}
				if !invalidSyntax {
					issues.addWholeReason(reason, true)
				}
				continue
			}
			if coarseReason != "" {
				stats.addCoarsened(coarseReason)
			}
			ak := wirePlaceKey(aligned)
			if seenPlaces[ak] {
				stats.addCoarsened(WireCoarsenSameSetMerge)
				continue
			}
			seenPlaces[ak] = true
			out.Places = append(out.Places, aligned)
		}
		if len(out.Places) == 0 {
			out.Places = nil
		}
	}

	// 2. Align and deduplicate Excluded, recording original -> aligned key map
	// so ReincludedParents follow aligned parent coordinates.
	origToAlignedExcl := make(map[string]string, len(where.Excluded))
	seenExcl := make(map[string]bool, len(where.Excluded))
	unalignedExclKeys := make(map[string]bool)
	if len(where.Excluded) > 0 {
		out.Excluded = make([]settle.WirePlace, 0, len(where.Excluded))
		for _, x := range where.Excluded {
			origKey := wirePlaceKey(x)
			isReading := meta.isReadingExcluded(origKey)
			aligned, coarseReason, ok, _, agentMiss := alignWirePlaceNode(st, x, backing, idx)
			if !ok {
				if agentMiss {
					stats.unalignedAgentSession = true
				}
				origToAlignedExcl[origKey] = origKey
				unalignedExclKeys[origKey] = true
				if !seenExcl[origKey] {
					seenExcl[origKey] = true
					out.Excluded = append(out.Excluded, x)
					if isReading {
						if outMeta.readingExcluded == nil {
							outMeta.readingExcluded = make(map[string]bool)
						}
						outMeta.readingExcluded[origKey] = true
					}
				} else if !isReading && outMeta.readingExcluded != nil {
					delete(outMeta.readingExcluded, origKey)
				}
				if !validWirePlaceKind(x.Kind) || utf8.RuneCountInString(x.Name) > wirePlaceNameMax || !validWirePlaceID(x.ID) {
					issues.addBadExcluded(origKey, WireNoSendExcludedWhereBounds, false)
				} else {
					issues.addBadExcluded(origKey, WireNoSendUnalignedUserExclusion, true)
				}
				continue
			}
			if coarseReason != "" {
				stats.addCoarsened(coarseReason)
			}
			ak := wirePlaceKey(aligned)
			origToAlignedExcl[origKey] = ak
			if !seenExcl[ak] {
				seenExcl[ak] = true
				out.Excluded = append(out.Excluded, aligned)
				if isReading {
					if outMeta.readingExcluded == nil {
						outMeta.readingExcluded = make(map[string]bool)
					}
					outMeta.readingExcluded[ak] = true
				}
			} else {
				// Many-to-one merge inside Excluded: coarsened, and user-grade wins.
				stats.addCoarsened(WireCoarsenSameSetMerge)
				if !isReading && outMeta.readingExcluded != nil {
					delete(outMeta.readingExcluded, ak)
				}
			}
		}
	}

	// 3. Align and deduplicate Reincluded, updating ReincludedParents and
	// detecting cross-set collisions against aligned Excluded nodes.
	if len(where.Reincluded) > 0 {
		seenReinc := make(map[string]bool, len(where.Reincluded))
		out.Reincluded = make([]settle.WirePlace, 0, len(where.Reincluded))
		mergeParents := func(targetKey, origKey string) {
			rawParents := meta.reincludedParents[origKey]
			if len(rawParents) == 0 {
				return
			}
			if outMeta.reincludedParents == nil {
				outMeta.reincludedParents = make(map[string][]string)
			}
			dst := outMeta.reincludedParents[targetKey]
			for _, pk := range rawParents {
				mapped := pk
				if ak, ok := origToAlignedExcl[pk]; ok {
					mapped = ak
				}
				if !slices.Contains(dst, mapped) {
					dst = append(dst, mapped)
				}
			}
			outMeta.reincludedParents[targetKey] = dst
		}
		for _, r := range where.Reincluded {
			origKey := wirePlaceKey(r)
			isReading := meta.isReadingReincluded(origKey)
			aligned, coarseReason, ok, _, agentMiss := alignWirePlaceNode(st, r, backing, idx)
			if !ok {
				if agentMiss {
					stats.unalignedAgentSession = true
				}
				if !seenReinc[origKey] {
					seenReinc[origKey] = true
					out.Reincluded = append(out.Reincluded, r)
					if isReading {
						if outMeta.readingReincluded == nil {
							outMeta.readingReincluded = make(map[string]bool)
						}
						outMeta.readingReincluded[origKey] = true
					}
				} else if !isReading && outMeta.readingReincluded != nil {
					delete(outMeta.readingReincluded, origKey)
				}
				mergeParents(origKey, origKey)
				if !validWirePlaceKind(r.Kind) || utf8.RuneCountInString(r.Name) > wirePlaceNameMax || !validWirePlaceID(r.ID) {
					issues.addBadReincluded(origKey, WireNoSendExcludedWhereBounds, false)
				} else {
					issues.addBadReincluded(origKey, WireNoSendUnalignedUserReincluded, true)
				}
				continue
			}
			if coarseReason != "" {
				stats.addCoarsened(coarseReason)
			}
			ak := wirePlaceKey(aligned)
			if !seenReinc[ak] {
				seenReinc[ak] = true
				out.Reincluded = append(out.Reincluded, aligned)
				if isReading {
					if outMeta.readingReincluded == nil {
						outMeta.readingReincluded = make(map[string]bool)
					}
					outMeta.readingReincluded[ak] = true
				}
			} else {
				// Many-to-one merge inside Reincluded: coarsened, and user-grade wins.
				stats.addCoarsened(WireCoarsenSameSetMerge)
				if !isReading && outMeta.readingReincluded != nil {
					delete(outMeta.readingReincluded, ak)
				}
			}
			mergeParents(ak, origKey)
			if seenExcl[ak] && !unalignedExclKeys[ak] {
				issues.addCollision(ak)
			}
		}
	}

	return out, outMeta, issues, stats
}
