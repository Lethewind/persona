package overview

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	settlepkg "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	ApplicabilityMergeOff    = "off"
	ApplicabilityMergeShadow = "shadow"
	ApplicabilityMergeOn     = "on"
	ApplicabilityMergeEnv    = "ENKEEP_APPLICABILITY_MERGE"

	PeriodicEvidenceFile    = "periodic-evidence.jsonl"
	PeriodicSuggestionsFile = "periodic-suggestions.jsonl"
	// OverviewShadowFile receives one append-only snapshot line per shadow pass
	// of this package; no other package writes it.
	OverviewShadowFile = "applicability-merge-shadow-overview.jsonl"
	SourceTierPeriodic = "periodic"

	SuggestionSingleSceneNotUniversal = "single_scene_not_universal"
	SuggestionUniversalGateUnmet      = "universal_gate_unmet"
	SuggestionPromoteUniversal        = "promote_universal"
	SuggestionScopeWidenReview        = "scope_widen_review"

	// maxPeriodicCitations caps the provenance carried by one sidecar record;
	// ProvenanceTotal keeps the full count.
	maxPeriodicCitations = 32
)

// NormalizeApplicabilityMerge canonicalizes raw into off | shadow | on.
func NormalizeApplicabilityMerge(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ApplicabilityMergeShadow:
		return ApplicabilityMergeShadow
	case ApplicabilityMergeOn:
		return ApplicabilityMergeOn
	default:
		return ApplicabilityMergeOff
	}
}

// envOnFolded counts the times an ENKEEP_APPLICABILITY_MERGE=on was read and
// run as shadow; the warning is logged once per process.
var (
	envOnFolded     atomic.Int64
	envOnFoldedWarn sync.Once
)

// EnvOnFoldedToShadow is how many times this package read an
// ENKEEP_APPLICABILITY_MERGE=on and ran it as shadow.
func EnvOnFoldedToShadow() int64 { return envOnFolded.Load() }

// resolveApplicabilityMerge is the mode in effect: the environment wins over
// configured. on is not open from outside the code, so an on read from the
// environment runs as shadow (counted, warned once); configured is taken as
// given, so code and tests that pass the on constant keep it (the app folds a
// configured on before it gets here).
func resolveApplicabilityMerge(configured string) string {
	if env := strings.TrimSpace(os.Getenv(ApplicabilityMergeEnv)); env != "" {
		mode := NormalizeApplicabilityMerge(env)
		if mode == ApplicabilityMergeOn {
			envOnFolded.Add(1)
			envOnFoldedWarn.Do(func() {
				log.Printf("enkeep-memory: overview: %s=on is not available yet; running shadow", ApplicabilityMergeEnv)
			})
			return ApplicabilityMergeShadow
		}
		return mode
	}
	return NormalizeApplicabilityMerge(configured)
}

func resolveClaimsRead(configured string) string {
	return (curate.Config{ClaimsRead: configured}).ClaimsReadMode()
}

func (r *Runner) claimsReadMode() string {
	if r == nil {
		return resolveClaimsRead("")
	}
	return resolveClaimsRead(r.ClaimsRead)
}

// passClaimsSource returns the fail-closed claims mode, an O(1) indexed source
// equipped with pass-scoped cold lookup and claims read caches, and a cleanup
// function callers must defer so transient caches are released at pass end.
func (r *Runner) passClaimsSource(st *store.State) (string, *exitline.ClaimsSource, func()) {
	var mode string
	var base *exitline.ClaimsSource
	if r == nil {
		mode, base = loadOverviewClaimsSource(st, "", resolveClaimsRead(""), nil)
	} else {
		raw := r.claimsReadMode()
		if r.passClaimsOK && r.passClaimsSt == st && r.passClaimsDir == r.StateDir && r.passClaimsRaw == raw {
			mode, base = r.passClaimsMode, r.passClaimsSrc
		} else {
			mode, base = loadOverviewClaimsSource(st, r.StateDir, raw, r.logf)
			r.passClaimsSt = st
			r.passClaimsDir = r.StateDir
			r.passClaimsRaw = raw
			r.passClaimsMode = mode
			r.passClaimsSrc = base
			r.passClaimsOK = true
		}
	}
	if base == nil || !base.Active() {
		return mode, base, func() {}
	}
	cp := *base
	var releaseLC func()
	if st != nil && st.HasColdStore() && (cp.Lookup == nil || cp.LookupUncached) {
		var lc *store.EntryLookupCache
		lc, releaseLC = store.AcquireScopedEntryLookupCache(st)
		cp.Lookup = lc.Func()
		cp.LookupUncached = false
	}
	var rc *exitline.ClaimsReadCache
	if cp.ReadCache == nil {
		rc = exitline.NewClaimsReadCache(0)
		cp.ReadCache = rc
	}
	cleanup := func() {
		if rc != nil {
			rc.Clear()
		}
		if releaseLC != nil {
			releaseLC()
		}
	}
	return mode, &cp, cleanup
}

// loadOverviewClaimsSource loads applicability-corrections.jsonl fail-closed
// once per overview pass and builds an O(1) indexed ClaimsSource. On any read
// error or malformed/truncated/stopped line, it logs a content-free warning and
// falls back to claims_read=off for this pass so promotion never acts on a
// partial log.
func loadOverviewClaimsSource(st *store.State, dir, claimsMode string, logf func(string, ...any)) (string, *exitline.ClaimsSource) {
	return loadOverviewClaimsSourceWithLookup(st, dir, claimsMode, logf, nil)
}

func loadOverviewClaimsSourceWithLookup(st *store.State, dir, claimsMode string, logf func(string, ...any), lookup func(string) *entry.Entry) (string, *exitline.ClaimsSource) {
	mode := curate.NormalizeClaimsRead(claimsMode)
	if mode == curate.ClaimsReadOff {
		return curate.ClaimsReadOff, nil
	}
	if strings.TrimSpace(dir) == "" {
		src := curate.BuildClaimsSource(st, curate.ClaimsReadOn, nil, nil, true, nil, nil)
		if src != nil && lookup != nil {
			src.Lookup = lookup
			src.LookupUncached = false
		}
		return mode, src
	}
	loaded, issues, ok, err := store.LoadApplicabilityCorrectionsStrict(dir)
	if !ok {
		if logf != nil {
			cnt, stopped, reason := store.FormatApplicabilityLogIssues(issues, err)
			logf("enkeep-memory: overview: applicability-corrections.jsonl unreadable (issues=%d stopped=%t reason=%s); falling back to claims_read=off", cnt, stopped, reason)
		}
		return curate.ClaimsReadOff, nil
	}
	corrIdx := settlepkg.NewApplicabilityCorrectionIndex(loaded)
	src := curate.BuildClaimsSource(st, curate.ClaimsReadOn, loaded, corrIdx, true, nil, nil)
	if src != nil && lookup != nil {
		src.Lookup = lookup
		src.LookupUncached = false
	}
	return mode, src
}

func (r *Runner) applicabilityMergeMode() string {
	if r == nil {
		return resolveApplicabilityMerge("")
	}
	return resolveApplicabilityMerge(r.ApplicabilityMerge)
}

// PeriodicCitation is a structured evidence reference written to periodic
// sidecar files without raw user quote text.
type PeriodicCitation struct {
	EntryID   string `json:"entry_id,omitempty"`
	Source    string `json:"source,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Day       string `json:"day,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Space     string `json:"space,omitempty"`
	Era       string `json:"era,omitempty"`
}

// PeriodicEvidenceRecord is an append-only line in periodic-evidence.jsonl.
type PeriodicEvidenceRecord struct {
	ID              string             `json:"id"`
	DedupKey        string             `json:"dedup_key"`
	TargetID        string             `json:"target_id"`
	TargetKind      string             `json:"target_kind"`
	SourceTier      string             `json:"source_tier"`
	Pass            string             `json:"pass"`
	Period          string             `json:"period"`
	Day             string             `json:"day"`
	Summary         string             `json:"summary"`
	MemberIDs       []string           `json:"member_ids,omitempty"`
	Provenance      []PeriodicCitation `json:"provenance,omitempty"`
	ProvenanceTotal int                `json:"provenance_total"`
}

// PeriodicSuggestionRecord is an append-only line in periodic-suggestions.jsonl.
type PeriodicSuggestionRecord struct {
	ID              string             `json:"id"`
	DedupKey        string             `json:"dedup_key"`
	TargetID        string             `json:"target_id"`
	TargetKind      string             `json:"target_kind"`
	SourceTier      string             `json:"source_tier"`
	Pass            string             `json:"pass"`
	Period          string             `json:"period"`
	Day             string             `json:"day"`
	Action          string             `json:"action"`
	RelatedIDs      []string           `json:"related_ids,omitempty"`
	Scenes          []string           `json:"scenes,omitempty"`
	Reason          string             `json:"reason,omitempty"`
	Provenance      []PeriodicCitation `json:"provenance,omitempty"`
	ProvenanceTotal int                `json:"provenance_total"`
}

func hashParts(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func periodicRecordID(prefix string, parts ...string) string {
	return prefix + "-" + hashParts(parts...)[:12]
}

// sidecarKeys is an in-process index of the dedup keys already present in a
// sidecar file, loaded by one streaming read the first time a file is used and
// kept current by every append, so a write never rescans the file. The index
// remembers the file's size and modification time after its own last read or
// write; when another writer has changed the file since (the forget flow
// rewriting it), the index is read again.
type sidecarKeys struct {
	mu    sync.Mutex
	files map[string]*sidecarIndex
}

type sidecarIndex struct {
	keys map[string]bool
	size int64
	mod  time.Time
}

var periodicKeys = &sidecarKeys{files: map[string]*sidecarIndex{}}

func sidecarStat(path string) (int64, time.Time) {
	fi, err := os.Stat(path)
	if err != nil {
		return -1, time.Time{}
	}
	return fi.Size(), fi.ModTime()
}

func (x *sidecarKeys) loadLocked(path string) *sidecarIndex {
	size, mod := sidecarStat(path)
	if idx, ok := x.files[path]; ok && idx.size == size && idx.mod.Equal(mod) {
		return idx
	}
	keys := map[string]bool{}
	if f, err := os.Open(path); err == nil {
		rd := bufio.NewReader(f)
		for {
			line, err := rd.ReadBytes('\n')
			if len(line) > 0 {
				var rec struct {
					DedupKey string `json:"dedup_key"`
				}
				if json.Unmarshal(line, &rec) == nil && rec.DedupKey != "" {
					keys[rec.DedupKey] = true
				}
			}
			if err != nil {
				break
			}
		}
		_ = f.Close()
	}
	idx := &sidecarIndex{keys: keys, size: size, mod: mod}
	x.files[path] = idx
	return idx
}

// appendOnce appends rec to dir/name unless a record with key is already there.
// It reports whether it wrote.
func (x *sidecarKeys) appendOnce(dir, name, key string, rec any) (bool, error) {
	if strings.TrimSpace(dir) == "" {
		return false, nil
	}
	path := filepath.Join(dir, name)
	x.mu.Lock()
	defer x.mu.Unlock()
	idx := x.loadLocked(path)
	if idx.keys[key] {
		return false, nil
	}
	if err := appendSidecarJSONL(dir, name, rec); err != nil {
		return false, err
	}
	idx.keys[key] = true
	idx.size, idx.mod = sidecarStat(path)
	return true, nil
}

func appendSidecarJSONL(dir, name string, rec any) error {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(raw)
	_ = f.Chmod(0o600)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func entryAllHistoryEvidence(st *store.State, e *entry.Entry) bool {
	return st.EntryAllHistoryEvidence(e)
}

// entriesAllHistoryOnly reports whether every known entry among ids rests only
// on history-lane evidence (members followed two levels down).
func entriesAllHistoryOnly(st *store.State, ids []string) bool {
	if st == nil || len(ids) == 0 {
		return false
	}
	seenAny := false
	for _, id := range ids {
		e := st.Entries[id]
		if e == nil {
			continue
		}
		seenAny = true
		if !entryOrMembersAllHistory(st, e, 0) {
			return false
		}
	}
	return seenAny
}

func entryOrMembersAllHistory(st *store.State, e *entry.Entry, depth int) bool {
	if e == nil {
		return false
	}
	if st.EntryEvidenceCount(e) > 0 {
		return entryAllHistoryEvidence(st, e)
	}
	if depth >= 2 || st == nil || len(e.Members) == 0 {
		return false
	}
	anyMember := false
	for _, mid := range e.Members {
		m := st.Entries[mid]
		if m == nil {
			continue
		}
		anyMember = true
		if !entryOrMembersAllHistory(st, m, depth+1) {
			return false
		}
	}
	return anyMember
}

// entryPlaceUnlimitedLegacy runs the pre-claims entry-level applicability
// calculation for entryPlaceUnlimited.
func entryPlaceUnlimitedLegacy(st *store.State, e *entry.Entry) bool {
	legacyDefault := curate.EntryLegacyDefaultGlobalInState(st, e)
	in := settlepkg.ApplicabilityFromEntryWithEvidence(e, st.EntryEvidence(e), legacyDefault, nil, nil)
	return settlepkg.ComputeApplicability(in).Place.Value == settlepkg.TriUnlimited
}

// entryPlaceUnlimitedClaims reads e through the single shared
// exitline.ReadingFromEntriesResolved entry point via curate.ReadStateEntryClaimsWithSource:
// an entry counts as unlimited in place when at least one live claim group
// reads as TriUnlimited (a valid birth-channel global or direct-stated global;
// a direct-stated rule limited to a concrete workspace reads as TriLimited and
// does not count as unlimited). It also returns any dropped member-level
// widening event IDs (no raw text).
func entryPlaceUnlimitedClaims(st *store.State, e *entry.Entry, src *exitline.ClaimsSource) (bool, []string) {
	if src == nil {
		src = curate.BuildClaimsSource(st, curate.ClaimsReadOn, nil, nil, true, nil, nil)
	}
	reading, _ := curate.ReadStateEntryClaimsWithSource(src, e)
	unlimited := false
	for _, g := range reading.Groups {
		if g.App.Place.Value == settlepkg.TriUnlimited {
			unlimited = true
			break
		}
	}
	return unlimited, reading.MemberWidensDropped
}

func patternHasExplicitUnlimitedPlaceWithMode(st *store.State, ids []string, claimsMode string, claimsSrc *exitline.ClaimsSource) (bool, []string) {
	if st == nil {
		return false, nil
	}
	useClaims := curate.NormalizeClaimsRead(claimsMode) == curate.ClaimsReadOn
	lookup := store.EntryLookup(st)
	if claimsSrc != nil && claimsSrc.Lookup != nil {
		lookup = claimsSrc.Lookup
	}
	seen := 0
	allUnlimited := true
	var dropped []string
	for _, id := range ids {
		e := lookup(id)
		if e == nil || !e.Live() || entryAllHistoryEvidence(st, e) {
			continue
		}
		seen++
		if useClaims {
			ok, w := entryPlaceUnlimitedClaims(st, e, claimsSrc)
			if len(w) > 0 {
				dropped = append(dropped, w...)
			}
			if !ok {
				allUnlimited = false
			}
		} else if !entryPlaceUnlimitedLegacy(st, e) {
			return false, nil
		}
	}
	if len(dropped) > 0 {
		dropped = sortedUnique(dropped)
	}
	return seen > 0 && allUnlimited, dropped
}

// profileCoreFactClass: every live backing entry is a fact about the user (the
// self-fact rule, or a confirmed seed of kind fact). Facts go with the person
// and skip the scene gate; anything else, or a mix, is rule-like and takes the
// tightened gate. The model's RuleType is never read here.
func profileCoreFactClass(st *store.State, live []string) bool {
	if st == nil || len(live) == 0 {
		return false
	}
	for _, id := range live {
		e := st.Entries[id]
		if e == nil {
			return false
		}
		if st.EntrySelfFact(e) {
			continue
		}
		if isConfirmedSeed(e) && e.Seed != nil && strings.EqualFold(strings.TrimSpace(e.Seed.Kind), "fact") {
			continue
		}
		return false
	}
	return true
}

// countScoped tallies evidence for the tightened gate: history-lane evidence
// lines are left out (history only goes into provenance). Sources are the union
// of the source keys of every entry, so same-text siblings add their different
// evidence and one evidence line on two siblings counts once; entries are
// counted per same-text group (an unquoted group is one unquoted item).
func countScoped(st *store.State, ids []string, cutoff string) tally {
	var t tally
	add := func(list *[]string, s string) {
		if s != "" && !slices.Contains(*list, s) {
			*list = append(*list, s)
		}
	}
	groupQuoted := map[string]bool{}
	var groups []string
	for _, id := range ids {
		e := st.Entries[id]
		if e == nil || !e.Live() || entryAllHistoryEvidence(st, e) {
			continue
		}
		g := curate.SameTextGroupID(id)
		if _, ok := groupQuoted[g]; !ok {
			groupQuoted[g] = false
			groups = append(groups, g)
		}
		if isUserOwned(e) {
			t.hasUserOwned = true
		}
		for _, ev := range evidenceOfCurrent(st, e, cutoff) {
			x := st.Entries[ev.entry]
			if x != nil {
				for _, p := range projects(x) {
					add(&t.scenes, "p:"+p)
					add(&t.projects, p)
				}
				if x.Person != "" {
					add(&t.people, x.Person)
				}
			}
			if !ev.quoted {
				continue
			}
			groupQuoted[g] = true
			add(&t.scenes, "s:"+ev.group)
			add(&t.groups, ev.group)
			add(&t.sources, ev.key)
			add(&t.uniqueQuotes, entry.QuoteNormHash(ev.quoteKey))
			add(&t.weeks, isoWeek(ev.day))
			if ev.day > t.last {
				t.last = ev.day
			}
		}
		for _, p := range projects(e) {
			add(&t.scenes, "p:"+p)
			add(&t.projects, p)
		}
		if e.Person != "" {
			add(&t.people, e.Person)
		}
	}
	for _, g := range groups {
		if !groupQuoted[g] {
			t.unquoted++
		}
	}
	sort.Strings(t.weeks)
	return t
}

// sameTextIndex maps a same-text group id to its live entries, for groups
// with more than one live entry (siblings exist only under on).
func sameTextIndex(st *store.State) map[string][]string {
	idx := map[string][]string{}
	if st == nil {
		return idx
	}
	for id, e := range st.Entries {
		if e == nil || !e.Live() {
			continue
		}
		g := curate.SameTextGroupID(id)
		if g != id {
			idx[g] = append(idx[g], id)
		}
	}
	for g, ids := range idx {
		if e := st.Entries[g]; e != nil && e.Live() && !slices.Contains(ids, g) {
			ids = append(ids, g)
		}
		sort.Strings(ids)
		idx[g] = ids
	}
	return idx
}

// groupOf is the live entries of id's same-text group (id alone without
// siblings).
func groupOf(idx map[string][]string, id string) []string {
	if ids, ok := idx[curate.SameTextGroupID(id)]; ok && len(ids) > 1 {
		return ids
	}
	return []string{id}
}

// expandSameText adds the live same-text siblings of ids, so a pattern backed
// by one entry of a group is backed by the whole group.
func expandSameText(st *store.State, ids []string) []string {
	idx := sameTextIndex(st)
	if len(idx) == 0 {
		return ids
	}
	out := slices.Clone(ids)
	for _, id := range ids {
		out = union(out, groupOf(idx, id)...)
	}
	return out
}

// groupCandidates turns a candidate list under on into one candidate per
// same-text group (the first in the list's order stands for the group), with
// the group's tally (the union of its entries), and sorts it as candidates do.
func groupCandidates(st *store.State, cands []candidate, cutoff string) []candidate {
	idx := sameTextIndex(st)
	if len(idx) == 0 {
		return cands
	}
	seen := map[string]bool{}
	var out []candidate
	for _, c := range cands {
		g := curate.SameTextGroupID(c.e.ID)
		if seen[g] {
			continue
		}
		seen[g] = true
		if ids := groupOf(idx, c.e.ID); len(ids) > 1 {
			c.t = count(st, ids, cutoff)
		}
		out = append(out, c)
	}
	sortCandidates(out)
	return out
}

// evidenceOfCurrent is evidenceOf without history-lane lines.
func evidenceOfCurrent(st *store.State, e *entry.Entry, cutoff string) []evid {
	var out []evid
	seen := map[string]bool{}
	var walk func(x *entry.Entry, depth int)
	walk = func(x *entry.Entry, depth int) {
		if seen[x.ID] {
			return
		}
		seen[x.ID] = true
		for _, ev := range st.EntryEvidence(x) {
			if ev.Day == "" || cutoff != "" && ev.Day >= cutoff || ev.Era == entry.EraHistory {
				continue
			}
			q := strings.TrimSpace(st.QuoteOf(ev))
			uq := isUserQuote(st, ev)
			qk := ""
			if uq {
				qk = norm.Q(q)
			}
			out = append(out, evid{entry: x.ID, key: ev.Ref + "@" + ev.Day, day: ev.Day, group: sourceGroup(ev.Source),
				quoted: uq, self: uq && ev.Who == entry.WhoSelf && !entry.IsExcludedOwnerQuoteAllowSeed(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault), quoteKey: qk})
		}
		if depth >= 2 {
			return
		}
		for _, id := range x.Members {
			if m := st.Entries[id]; m != nil && m.Live() {
				walk(m, depth+1)
			}
		}
	}
	walk(e, 0)
	return out
}

// collectPatternCitations gathers structured evidence provenance citations for
// pattern backing entries (never raw user quotes), members followed two levels.
func collectPatternCitations(st *store.State, ids []string) []PeriodicCitation {
	if st == nil {
		return nil
	}
	seen := map[PeriodicCitation]bool{}
	visited := map[string]bool{}
	var out []PeriodicCitation
	add := func(c PeriodicCitation) {
		if c.Source == "" && c.Ref == "" && c.Day == "" && c.Workspace == "" && c.Space == "" {
			return
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	var walk func(e *entry.Entry, depth int)
	walk = func(e *entry.Entry, depth int) {
		if e == nil || visited[e.ID] {
			return
		}
		visited[e.ID] = true
		for _, ev := range st.EntryEvidence(e) {
			add(PeriodicCitation{
				EntryID:   e.ID,
				Source:    strings.TrimSpace(ev.Source),
				Ref:       strings.TrimSpace(ev.Ref),
				Day:       strings.TrimSpace(ev.Day),
				Workspace: strings.TrimSpace(ev.Workspace),
				Space:     strings.TrimSpace(ev.Space),
				Era:       strings.TrimSpace(ev.Era),
			})
		}
		if e.Seed != nil && strings.TrimSpace(e.Seed.Source) != "" {
			add(PeriodicCitation{
				EntryID: e.ID,
				Source:  "seed:" + strings.TrimSpace(e.Seed.Source),
				Ref:     strings.TrimSpace(e.Seed.ID),
				Day:     strings.TrimSpace(e.First),
			})
		}
		if depth >= 2 {
			return
		}
		for _, mid := range e.Members {
			walk(st.Entries[mid], depth+1)
		}
	}
	for _, id := range ids {
		walk(st.Entries[id], 0)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day > out[j].Day
		}
		if out[i].EntryID != out[j].EntryID {
			return out[i].EntryID < out[j].EntryID
		}
		if out[i].Ref != out[j].Ref {
			return out[i].Ref < out[j].Ref
		}
		return out[i].Source < out[j].Source
	})
	return out
}

func patternScenesFromTally(t tally) []string {
	out := slices.Clone(t.scenes)
	sort.Strings(out)
	return out
}

// classifyLegacyBypassReason reports which legacy gate bypass let a pattern
// pass the legacy gate while the tightened gate blocks it.
func classifyLegacyBypassReason(st *store.State, p *Pattern, live []string, t tally) string {
	if p == nil {
		return "other"
	}
	if p.IsProfileCore() {
		return "profile_core"
	}
	baseLegacy := gate(p, t)
	if baseLegacy != "" {
		if patternIsGuardrailExempt(st, p) {
			return "guardrail_exempt"
		}
		if hasConfirmedSeedEvidence(st, live) {
			return "confirmed_seed"
		}
		return "other"
	}
	if p.IsContract() {
		if p.Hard {
			return "hard"
		}
		if t.hasUserOwned {
			return "user_owned"
		}
		if !t.crossScene() && (len(t.weeks) >= MinWeeks || len(p.EvidenceIDs) >= 2) {
			return "weeks_or_entries"
		}
		return "other"
	}
	if t.hasUserOwned && len(t.sources) >= 2 && !p.HoldsForAnyone {
		return "user_owned"
	}
	return "other"
}

func entryDirectlyCarried(e *entry.Entry) bool {
	return isUserOwned(e) || isConfirmedSeed(e) || strings.TrimSpace(e.LedgerRef) != "" || entry.IsGuardrailExempt(e)
}

// classifyPatternSourceClass classifies the backing entries: "direct_carried"
// when every live one is already carried directly by the current standing
// surface (user-owned, confirmed seed, ledger-backed, guardrail-exempt),
// "ordinary_behavior" when none is, and "mixed" otherwise. Read-only.
func classifyPatternSourceClass(st *store.State, live []string) string {
	if st == nil {
		return "ordinary_behavior"
	}
	direct, ordinary := 0, 0
	for _, id := range live {
		e := st.Entries[id]
		if e == nil || !e.Live() {
			continue
		}
		if entryDirectlyCarried(e) {
			direct++
		} else {
			ordinary++
		}
	}
	switch {
	case direct > 0 && ordinary > 0:
		return "mixed"
	case direct > 0:
		return "direct_carried"
	}
	return "ordinary_behavior"
}

// periodicEmit is one evidence record and, unless suppressed, one suggestion
// for a periodic pass.
type periodicEmit struct {
	Pass, Period, Day string
	TargetID          string
	EvidenceIDs       []string
	Summary           string
	Action            string
	RelatedIDs        []string
	Scenes            []string
	Reason            string
	// SuggestBasis are the entries the suggestion rests on; when every one of
	// them is history-only the suggestion is not written (evidence still is).
	// Empty means EvidenceIDs.
	SuggestBasis []string
}

func sortedUnique(ids []string) []string {
	out := slices.Clone(ids)
	sort.Strings(out)
	return slices.Compact(out)
}

func capCitations(c []PeriodicCitation) ([]PeriodicCitation, int) {
	if len(c) > maxPeriodicCitations {
		return c[:maxPeriodicCitations], len(c)
	}
	return c, len(c)
}

// emitPeriodic writes the evidence record and suggestion of e into dir, each at
// most once per target, action and evidence set. It reports what it wrote; an
// error is returned for the caller to log.
func emitPeriodic(dir string, st *store.State, e periodicEmit) (wroteEv, wroteSug bool, err error) {
	if strings.TrimSpace(dir) == "" || e.TargetID == "" {
		return false, false, nil
	}
	evSet := strings.Join(sortedUnique(e.EvidenceIDs), ",")
	relSet := strings.Join(sortedUnique(e.RelatedIDs), ",")
	cites, total := capCitations(collectPatternCitations(st, e.EvidenceIDs))
	evKey := hashParts("pev", e.TargetID, e.Action, evSet, relSet)
	evRec := PeriodicEvidenceRecord{
		ID:              periodicRecordID("pev", e.Pass, e.Period, e.TargetID, e.Action, relSet),
		DedupKey:        evKey,
		TargetID:        e.TargetID,
		TargetKind:      "pattern",
		SourceTier:      SourceTierPeriodic,
		Pass:            e.Pass,
		Period:          e.Period,
		Day:             e.Day,
		Summary:         e.Summary,
		MemberIDs:       sortedUnique(e.EvidenceIDs),
		Provenance:      cites,
		ProvenanceTotal: total,
	}
	var errs []error
	w, werr := periodicKeys.appendOnce(dir, PeriodicEvidenceFile, evKey, evRec)
	wroteEv = w
	if werr != nil {
		errs = append(errs, werr)
	}
	basis := e.SuggestBasis
	if len(basis) == 0 {
		basis = e.EvidenceIDs
	}
	if e.Action == "" || entriesAllHistoryOnly(st, basis) {
		return wroteEv, false, errors.Join(errs...)
	}
	sceneSet := strings.Join(sortedUnique(e.Scenes), ",")
	sugKey := hashParts("psg", e.TargetID, e.Action, evSet, relSet, sceneSet)
	sugRec := PeriodicSuggestionRecord{
		ID:              periodicRecordID("psg", e.Pass, e.Period, e.TargetID, e.Action, relSet),
		DedupKey:        sugKey,
		TargetID:        e.TargetID,
		TargetKind:      "pattern",
		SourceTier:      SourceTierPeriodic,
		Pass:            e.Pass,
		Period:          e.Period,
		Day:             e.Day,
		Action:          e.Action,
		RelatedIDs:      sortedUnique(e.RelatedIDs),
		Scenes:          sortedUnique(e.Scenes),
		Reason:          clip(strings.TrimSpace(e.Reason), 160),
		Provenance:      cites,
		ProvenanceTotal: total,
	}
	w, werr = periodicKeys.appendOnce(dir, PeriodicSuggestionsFile, sugKey, sugRec)
	wroteSug = w
	if werr != nil {
		errs = append(errs, werr)
	}
	return wroteEv, wroteSug, errors.Join(errs...)
}

// emit writes e for the runner, counts what was written under counter, and
// logs a failed write.
func (r *Runner) emit(run *Run, counter string, st *store.State, e periodicEmit) {
	wroteEv, wroteSug, err := emitPeriodic(r.StateDir, st, e)
	if err != nil {
		r.logf("enkeep-memory: overview: periodic sidecar write (%s %s): %v", e.Pass, e.TargetID, err)
	}
	if run != nil && run.Counts != nil {
		if wroteEv {
			run.Counts["periodic_"+counter+"_evidence"]++
		}
		if wroteSug {
			run.Counts["periodic_"+counter+"_suggestions"]++
		}
	}
}

// gateSuggestion turns a failed tightened gate into the suggestion action.
func gateSuggestion(sg string) string {
	if sg == GateScenes {
		return SuggestionSingleSceneNotUniversal
	}
	return SuggestionUniversalGateUnmet
}

// narrowOnly keeps a used pattern's categories and source space from widening
// under on: more categories or a newly set space are kept; a lost category or a
// cleared or changed space is put back. It binds the periodic passes and the
// model only: a category the user removed from a live backing entry
// (CatsRemoved) stays removed. It reports whether it put anything back.
func narrowOnly(st *store.State, p *Pattern, prevCats []string, prevOrigin string) bool {
	widened := false
	for _, c := range prevCats {
		if !slices.Contains(p.Categories, c) && !userRemovedCategory(st, p, c) {
			p.Categories = append(p.Categories, c)
			widened = true
		}
	}
	if widened {
		sort.Strings(p.Categories)
	}
	if prevOrigin != "" && p.OriginSpace != prevOrigin {
		p.OriginSpace = prevOrigin
		widened = true
	}
	return widened
}

// userRemovedCategory reports whether the user removed category c from a live
// entry backing p.
func userRemovedCategory(st *store.State, p *Pattern, c string) bool {
	if st == nil {
		return false
	}
	for _, id := range followMerges(st, p.EvidenceIDs) {
		if e := st.Entries[id]; e != nil && e.Live() && slices.Contains(e.CatsRemoved, c) {
			return true
		}
	}
	return false
}

// withEntryBasedExemption runs fn with the model-given RuleType hidden, so
// patternIsGuardrailExempt judges a profile-core pattern by its backing entries
// only (on).
func withEntryBasedExemption(p *Pattern, fn func()) {
	rt := p.RuleType
	p.RuleType = ""
	defer func() { p.RuleType = rt }()
	fn()
}

// recountLegacyOn is the legacy recount used under on for an existing (used or
// withdrawn) pattern: old gate, entry-based guardrail exemption, and categories
// and source space that may only narrow. It reports whether a widening was
// held back.
func recountLegacyOn(st *store.State, p *Pattern, cutoff string) bool {
	prevCats, prevOrigin := slices.Clone(p.Categories), p.OriginSpace
	withEntryBasedExemption(p, func() { recount(st, p, cutoff) })
	return narrowOnly(st, p, prevCats, prevOrigin)
}

// overviewShadow collects one shadow pass of this package; every field is a
// set of pattern ids, so a snapshot counts patterns, never runs.
type overviewShadow struct {
	mutations map[string][]string
	// contracts are the live contracts at the start of the pass; one that ends
	// it as an ops runbook was diverted by the pass.
	contracts map[string]bool
	// stock are the stock patterns at the start of the pass (see isStock): on
	// extends a candidate directly, so only extending these is avoided.
	stock map[string]bool
}

func newOverviewShadow(s *State) *overviewShadow {
	x := &overviewShadow{mutations: map[string][]string{}, contracts: map[string]bool{}, stock: map[string]bool{}}
	for id, p := range s.Patterns {
		if p == nil {
			continue
		}
		if p.Lifecycle != Retired && p.IsContract() {
			x.contracts[id] = true
		}
		if isStock(p) && p.Lifecycle != EraClosed {
			x.stock[id] = true
		}
	}
	return x
}

func (x *overviewShadow) avoided(action string, ids ...string) {
	if x == nil {
		return
	}
	if strings.HasPrefix(action, "extend_") {
		var kept []string
		for _, id := range ids {
			if x.stock[id] {
				kept = append(kept, id)
			}
		}
		if ids = kept; len(ids) == 0 {
			return
		}
	}
	x.mutations[action] = union(x.mutations[action], ids...)
}

// OverviewShadowSnapshot is one line of applicability-merge-shadow-overview.jsonl:
// what the tightened rules or claims_read would do differently in one pass, as
// sets of pattern/event ids (no user text). SourceSwitch distinguishes which
// shadow switch produced the record so applicability_merge and claims_read
// metrics are never mixed when only one switch is active.
type OverviewShadowSnapshot struct {
	At                       string              `json:"at"`
	Pass                     string              `json:"pass"`
	Period                   string              `json:"period,omitempty"`
	SourceSwitch             string              `json:"source_switch,omitempty"`
	NewBlocked               []string            `json:"new_patterns_blocked,omitempty"`
	NewBlockedByBypass       map[string][]string `json:"new_patterns_blocked_by_legacy_bypass,omitempty"`
	NewBlockedBySource       map[string][]string `json:"new_patterns_blocked_by_source_class,omitempty"`
	NewPassedOldBlocked      []string            `json:"new_gate_passes_old_gate_blocks,omitempty"`
	ExistingUsedFlagged      []string            `json:"existing_used_patterns_flagged,omitempty"`
	MutationsAvoided         map[string][]string `json:"mutations_avoided,omitempty"`
	ContractToOpsRunbook     []string            `json:"contract_to_ops_runbook,omitempty"`
	ProfileCoreTypedAsRule   []string            `json:"profile_core_identity_typed_as_rule,omitempty"`
	ClaimsReadUnlimitedDiffs []string            `json:"claims_read_unlimited_diffs,omitempty"`
	MemberWidensDropped      map[string][]string `json:"member_widens_dropped,omitempty"`
	Counts                   map[string]int      `json:"counts"`
}

func shadowSnapshotWithClaims(st *store.State, s *State, startUsed map[string]bool, x *overviewShadow, pass, period, at, cutoff, mergeMode, claimsMode string, claimsSrc *exitline.ClaimsSource) OverviewShadowSnapshot {
	includeMerge := NormalizeApplicabilityMerge(mergeMode) == ApplicabilityMergeShadow
	includeClaims := curate.NormalizeClaimsRead(claimsMode) != curate.ClaimsReadOff
	var sourceSwitch string
	switch {
	case includeMerge && includeClaims:
		sourceSwitch = "applicability_merge+claims_read"
	case includeClaims:
		sourceSwitch = "claims_read"
	}
	snap := OverviewShadowSnapshot{At: at, Pass: pass, Period: period, SourceSwitch: sourceSwitch, Counts: map[string]int{}}
	if includeMerge {
		snap.NewBlockedByBypass = map[string][]string{}
		snap.NewBlockedBySource = map[string][]string{}
	}
	var memberWidens map[string][]string
	if includeClaims {
		memberWidens = map[string][]string{}
		if claimsSrc == nil {
			claimsSrc = curate.BuildClaimsSource(st, curate.ClaimsReadOn, nil, nil, true, nil, nil)
		}
	}
	for _, p := range s.Sorted(nil) {
		if p.Lifecycle == Retired {
			continue
		}
		var live []string
		if includeMerge {
			var sg string
			sg, _, live = evaluateScopedGateWithClaims(st, p, cutoff, claimsMode, claimsSrc)
			switch {
			case p.Used() && startUsed[p.ID]:
				if sg != "" {
					snap.ExistingUsedFlagged = append(snap.ExistingUsedFlagged, p.ID)
				}
			case p.Used():
				if sg != "" {
					snap.NewBlocked = append(snap.NewBlocked, p.ID)
					b := classifyLegacyBypassReason(st, p, live, count(st, live, cutoff))
					snap.NewBlockedByBypass[b] = append(snap.NewBlockedByBypass[b], p.ID)
					c := classifyPatternSourceClass(st, live)
					snap.NewBlockedBySource[c] = append(snap.NewBlockedBySource[c], p.ID)
				}
			}
			if p.Gate != "" && sg == "" {
				snap.NewPassedOldBlocked = append(snap.NewPassedOldBlocked, p.ID)
			}
			if x != nil && x.contracts[p.ID] && p.IsOpsRunbook() {
				snap.ContractToOpsRunbook = append(snap.ContractToOpsRunbook, p.ID)
			}
			if p.IsProfileCore() && strings.EqualFold(strings.TrimSpace(p.RuleType), "identity") && !profileCoreFactClass(st, live) {
				snap.ProfileCoreTypedAsRule = append(snap.ProfileCoreTypedAsRule, p.ID)
			}
		} else if includeClaims {
			ids := followMerges(st, p.EvidenceIDs)
			live = scopedLive(st, p, ids)
		}
		if includeClaims {
			legUnlim, _ := patternHasExplicitUnlimitedPlaceWithMode(st, live, curate.ClaimsReadOff, nil)
			claimsUnlim, dropped := patternHasExplicitUnlimitedPlaceWithMode(st, live, curate.ClaimsReadOn, claimsSrc)
			if legUnlim != claimsUnlim {
				snap.ClaimsReadUnlimitedDiffs = append(snap.ClaimsReadUnlimitedDiffs, p.ID)
			}
			if len(dropped) > 0 {
				memberWidens[p.ID] = dropped
			}
		}
	}
	if includeMerge {
		if x != nil && len(x.mutations) > 0 {
			snap.MutationsAvoided = map[string][]string{}
			for k, v := range x.mutations {
				snap.MutationsAvoided[k] = sortedUnique(v)
				snap.Counts["mutations_avoided_"+k] = len(snap.MutationsAvoided[k])
			}
		}
		for k, v := range snap.NewBlockedByBypass {
			snap.Counts["new_blocked_by_bypass_"+k] = len(v)
		}
		for k, v := range snap.NewBlockedBySource {
			snap.Counts["new_blocked_by_source_"+k] = len(v)
		}
		snap.Counts["new_patterns_blocked"] = len(snap.NewBlocked)
		snap.Counts["new_gate_passes_old_gate_blocks"] = len(snap.NewPassedOldBlocked)
		snap.Counts["existing_used_patterns_flagged"] = len(snap.ExistingUsedFlagged)
		snap.Counts["contract_to_ops_runbook"] = len(snap.ContractToOpsRunbook)
		snap.Counts["profile_core_identity_typed_as_rule"] = len(snap.ProfileCoreTypedAsRule)
	}
	if includeClaims {
		if len(memberWidens) > 0 {
			snap.MemberWidensDropped = memberWidens
		}
		snap.Counts["claims_read_unlimited_diffs"] = len(snap.ClaimsReadUnlimitedDiffs)
		snap.Counts["member_widens_dropped_patterns"] = len(memberWidens)
		droppedTotal := 0
		for _, ids := range memberWidens {
			droppedTotal += len(ids)
		}
		snap.Counts["member_widens_dropped_events"] = droppedTotal
	}
	return snap
}

// shadowLast remembers the digest of the last snapshot written per file and
// pass, so a refresh that finds nothing new does not append a copy.
var shadowLast = struct {
	mu   sync.Mutex
	last map[string]string
}{last: map[string]string{}}

func shadowDigest(snap OverviewShadowSnapshot) string {
	c := snap
	c.At, c.Period = "", ""
	b, _ := json.Marshal(c)
	return hashParts(string(b))
}

// lastShadowDigests reads the file once and returns the digest of the last
// snapshot of every pass in it.
func lastShadowDigests(path string) map[string]string {
	out := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	rd := bufio.NewReader(f)
	for {
		line, err := rd.ReadBytes('\n')
		if len(line) > 0 {
			var snap OverviewShadowSnapshot
			if json.Unmarshal(line, &snap) == nil && snap.Pass != "" {
				out[snap.Pass] = shadowDigest(snap)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return out
			}
			break
		}
	}
	return out
}

// writeOverviewShadow appends snap to the package's shadow file. onlyIfChanged
// skips a snapshot equal to the last one of the same pass (refresh).
func writeOverviewShadow(dir string, snap OverviewShadowSnapshot, onlyIfChanged bool) error {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	path := filepath.Join(dir, OverviewShadowFile)
	d := shadowDigest(snap)
	shadowLast.mu.Lock()
	defer shadowLast.mu.Unlock()
	if onlyIfChanged {
		key := path + "\x00" + snap.Pass
		prev, ok := shadowLast.last[key]
		if !ok {
			for pass, dg := range lastShadowDigests(path) {
				shadowLast.last[path+"\x00"+pass] = dg
			}
			prev = shadowLast.last[key]
		}
		if prev == d {
			return nil
		}
	}
	if err := appendSidecarJSONL(dir, OverviewShadowFile, snap); err != nil {
		return err
	}
	shadowLast.last[path+"\x00"+snap.Pass] = d
	return nil
}

func usedSet(s *State) map[string]bool {
	out := map[string]bool{}
	for id, p := range s.Patterns {
		if p != nil && p.Used() {
			out[id] = true
		}
	}
	return out
}

func dayOfStamp(now string) string {
	if len(now) >= 10 {
		return now[:10]
	}
	return now
}

func stampDay(t time.Time) string {
	return t.UTC().Format("2006-01-02")
}

// sortCandidates orders candidates as candidatesInShard does: most spread
// first.
func sortCandidates(out []candidate) {
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if sa, sb := a.t.sceneCount(), b.t.sceneCount(); sa != sb {
			return sa > sb
		}
		if len(a.t.sources) != len(b.t.sources) {
			return len(a.t.sources) > len(b.t.sources)
		}
		if a.t.last != b.t.last {
			return a.t.last > b.t.last
		}
		return a.e.ID < b.e.ID
	})
}
