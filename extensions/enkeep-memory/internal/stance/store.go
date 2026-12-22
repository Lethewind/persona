package stance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

// FilePath returns the absolute path to stances-state.json under dir.
func FilePath(dir string) string {
	return filepath.Join(strings.TrimSpace(dir), StateFile)
}

// NewState initializes an empty State ready for deterministic upserts.
func NewState() *State {
	return &State{
		Version:       StateVersion,
		Records:       make(map[string]*Record),
		ProcessedRefs: make(map[string]string),
	}
}

// Stat returns lightweight file metadata (size, modTimeUnixNano, inode, exists)
// for <dir>/stances-state.json so Curator.Publish() reliably detects atomic
// renames even when coarse filesystems reuse the same mtime and byte length.
func Stat(dir string) (size int64, modNano int64, ino uint64, exists bool) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return 0, 0, 0, false
	}
	fi, err := os.Stat(FilePath(dir))
	if err != nil {
		return 0, 0, 0, false
	}
	var inode uint64
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st != nil {
		inode = st.Ino
	}
	return fi.Size(), fi.ModTime().UnixNano(), inode, true
}

// Load reads <dir>/stances-state.json. When the file does not exist it returns
// an initialized empty State and nil error. Corrupt JSON returns an error.
func Load(dir string) (*State, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return NewState(), nil
	}
	raw, err := os.ReadFile(FilePath(dir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return NewState(), nil
		}
		return nil, fmt.Errorf("read %s: %w", StateFile, err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return NewState(), nil
	}
	st := NewState()
	if err := json.Unmarshal(raw, st); err != nil {
		return nil, fmt.Errorf("decode %s: %w", StateFile, err)
	}
	if st.Version == 0 {
		st.Version = StateVersion
	}
	if st.Records == nil {
		st.Records = make(map[string]*Record)
	}
	if st.ProcessedRefs == nil {
		st.ProcessedRefs = make(map[string]string)
	}
	for id, rec := range st.Records {
		if rec == nil {
			delete(st.Records, id)
			continue
		}
		if rec.ID == "" {
			rec.ID = id
		}
		normalizeRecordSlices(rec)
	}
	return st, nil
}

// SaveAtomic atomically persists st to <dir>/stances-state.json using temp file
// creation (mode 0600), fsync, and rename.
func SaveAtomic(dir string, st *State) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return errors.New("stance store dir is empty")
	}
	if st == nil {
		st = NewState()
	}
	if st.Version == 0 {
		st.Version = StateVersion
	}
	if st.Records == nil {
		st.Records = make(map[string]*Record)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	// Normalize slices for deterministic serialized output.
	for _, rec := range st.Records {
		if rec != nil {
			normalizeRecordSlices(rec)
		}
	}
	payload, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", StateFile, err)
	}
	payload = append(payload, '\n')

	target := FilePath(dir)
	tmp, err := os.CreateTemp(dir, ".stances-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp for %s: %w", StateFile, err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod temp for %s: %w", StateFile, err)
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write temp for %s: %w", StateFile, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("sync temp for %s: %w", StateFile, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp for %s: %w", StateFile, err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		cleanup()
		return fmt.Errorf("rename temp to %s: %w", StateFile, err)
	}
	// Best-effort fsync of the parent directory so the atomic rename is durable
	// across power loss on filesystems that require directory sync.
	if df, err := os.Open(dir); err == nil {
		_ = df.Sync()
		_ = df.Close()
	}
	return nil
}

// DeterministicID computes the stable content-addressed record ID:
// "st-<10hex>" for stance or "dp-<10hex>" for domain_principle.
func DeterministicID(layer, domain, topic, summary string) string {
	prefix := "st-"
	if strings.EqualFold(strings.TrimSpace(layer), LayerDomainPrinciple) {
		prefix = "dp-"
	}
	canon := strings.Join([]string{
		strings.ToLower(strings.TrimSpace(layer)),
		strings.ToLower(strings.TrimSpace(domain)),
		normalizeKeyToken(topic),
		normalizeKeyToken(summary),
	}, "\x1f")
	sum := sha256.Sum256([]byte(canon))
	return prefix + hex.EncodeToString(sum[:5])
}

func normalizeKeyToken(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")
}

// Upsert inserts or idempotently merges rec into s and maintains the Supersedes chain.
// Actions returned: "inserted", "updated", "superseded", or "unchanged".
//
// Invariants enforced:
//   - Stale-only records never overwrite a fresher non-stale record's summary/status or supersede it.
//   - Unverified recap / reported records never downgrade or supersede a verified active record.
//   - Self-superseding and cycles in Supersedes are rejected.
func (s *State) Upsert(rec Record) (string, error) {
	if s == nil {
		return "", errors.New("stance state is nil")
	}
	if s.Records == nil {
		s.Records = make(map[string]*Record)
	}
	rec = rec.Clone()
	rec.Layer = strings.ToLower(strings.TrimSpace(rec.Layer))
	if rec.Layer != LayerStance && rec.Layer != LayerDomainPrinciple {
		return "", fmt.Errorf("invalid stance layer %q", rec.Layer)
	}
	rec.Domain = normalizeDomain(rec.Domain)
	if rec.Domain == "" {
		return "", errors.New("invalid stance domain")
	}
	rec.Topic = strings.TrimSpace(rec.Topic)
	rec.StanceSummary = strings.TrimSpace(rec.StanceSummary)
	if rec.StanceSummary == "" {
		return "", errors.New("stance_summary is empty")
	}
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = DeterministicID(rec.Layer, rec.Domain, rec.Topic, rec.StanceSummary)
	}
	if rec.UpdatedAt == "" {
		rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	// Enforce speaker verifiability invariant on every stored record.
	if !rec.HasVerifiedSelfSource() {
		if rec.Status != StatusSuperseded && rec.Status != StatusRetired {
			rec.Status = StatusTentativeUnverified
		}
		rec.Confidence = ConfidenceTentative
	} else if rec.Status == "" {
		rec.Status = StatusActive
	}
	if rec.Confidence == "" {
		if rec.Status == StatusTentativeUnverified {
			rec.Confidence = ConfidenceTentative
		} else {
			rec.Confidence = ConfidenceMedium
		}
	}
	if rec.Supersedes == rec.ID {
		rec.Supersedes = ""
	}
	normalizeRecordSlices(&rec)

	// Guard superseding chains against dangling targets, cycles, cross-layer/cross-topic
	// overwrites, reverse-chronological overrides, and unverified/stale downgrades.
	supersededPrior := false
	if rec.Supersedes != "" {
		prior, ok := s.Records[rec.Supersedes]
		if !ok || prior == nil {
			// Guard 1: Clear dangling Supersedes pointing to a non-existent record ID.
			rec.Supersedes = ""
		} else {
			if s.wouldCreateSupersedesCycle(rec.ID, rec.Supersedes) {
				return "", fmt.Errorf("supersedes cycle detected: %s -> %s", rec.ID, rec.Supersedes)
			}
			canSupersede := true
			// Guard 2: Only records of the same Layer with matching topic or intersecting aliases may supersede.
			if prior.Layer != rec.Layer || !topicsCompatible(rec, *prior) {
				canSupersede = false
			}
			// Guard 3: Only strictly newer records may supersede an existing record (never reverse-chronological).
			if !isNewerTimestamp(rec.UpdatedAt, prior.UpdatedAt) {
				canSupersede = false
			}
			// Never allow an unverified recap or stale-only source to supersede a verified active stance.
			if !rec.HasVerifiedSelfSource() && prior.HasVerifiedSelfSource() && prior.Status == StatusActive {
				canSupersede = false
			}
			if rec.IsStaleOnly() && !prior.IsStaleOnly() {
				canSupersede = false
			}
			if canSupersede && (prior.Status == StatusActive || prior.Status == StatusTentativeUnverified) {
				prior.Status = StatusSuperseded
				supersededPrior = true
			} else if !canSupersede {
				rec.Supersedes = ""
			}
		}
	}

	existing, exists := s.Records[rec.ID]
	if !exists || existing == nil {
		cp := rec.Clone()
		s.Records[rec.ID] = &cp
		if isNewerTimestamp(rec.UpdatedAt, s.UpdatedAt) || s.UpdatedAt == "" {
			s.UpdatedAt = rec.UpdatedAt
		}
		if supersededPrior {
			return "superseded", nil
		}
		return "inserted", nil
	}

	// Idempotent merge into existing record.
	beforeJSON, _ := json.Marshal(existing)
	merged := existing.Clone()

	merged.SourceRefs = mergeSourceRefs(merged.SourceRefs, rec.SourceRefs)
	merged.TopicAliases = mergeUniqueSortedStrings(merged.TopicAliases, rec.TopicAliases)
	merged.Projects = mergeUniqueSortedStrings(merged.Projects, rec.Projects)
	merged.Entities = mergeUniqueSortedStrings(merged.Entities, rec.Entities)

	// Guard 4: Only upgrade ReasoningPrinciple / Counterexample / Where / Supersedes when
	// incoming is not stale-overwriting fresh AND an unverified source never overwrites
	// fields on an already verified-self record.
	speakerCanUpdate := rec.HasVerifiedSelfSource() || !existing.HasVerifiedSelfSource()
	freshCanUpdate := !rec.IsStaleOnly() || existing.IsStaleOnly() || isNewerTimestamp(rec.UpdatedAt, existing.UpdatedAt)
	allowContentUpdate := speakerCanUpdate && freshCanUpdate
	if allowContentUpdate {
		if rec.ReasoningPrinciple != "" && (merged.ReasoningPrinciple == "" || isNewerTimestamp(rec.UpdatedAt, existing.UpdatedAt)) {
			merged.ReasoningPrinciple = rec.ReasoningPrinciple
		}
		if rec.Counterexample != "" && (merged.Counterexample == "" || isNewerTimestamp(rec.UpdatedAt, existing.UpdatedAt)) {
			merged.Counterexample = rec.Counterexample
		}
		if rec.OriginSpace != "" && merged.OriginSpace == "" {
			merged.OriginSpace = rec.OriginSpace
		}
		if rec.Where != nil && merged.Where == nil {
			merged.Where = rec.Where.Clone()
		}
		if rec.Supersedes != "" && merged.Supersedes == "" {
			merged.Supersedes = rec.Supersedes
		}
	}

	// Promote tentative_unverified -> active only when a verified self source arrives.
	if merged.Status == StatusTentativeUnverified && rec.HasVerifiedSelfSource() && rec.Status == StatusActive {
		merged.Status = StatusActive
		merged.Confidence = higherConfidence(merged.Confidence, rec.Confidence)
	} else if merged.Status == StatusActive && rec.HasVerifiedSelfSource() {
		merged.Confidence = higherConfidence(merged.Confidence, rec.Confidence)
		if countVerifiedDistinctRefs(merged.SourceRefs) >= 2 && merged.Confidence == ConfidenceMedium {
			merged.Confidence = ConfidenceHigh
		}
	}

	if isNewerTimestamp(rec.UpdatedAt, merged.UpdatedAt) {
		merged.UpdatedAt = rec.UpdatedAt
	}
	normalizeRecordSlices(&merged)

	afterJSON, _ := json.Marshal(&merged)
	if string(beforeJSON) == string(afterJSON) && !supersededPrior {
		return "unchanged", nil
	}
	s.Records[rec.ID] = &merged
	if isNewerTimestamp(merged.UpdatedAt, s.UpdatedAt) || s.UpdatedAt == "" {
		s.UpdatedAt = merged.UpdatedAt
	}
	if supersededPrior {
		return "superseded", nil
	}
	return "updated", nil
}

func (s *State) wouldCreateSupersedesCycle(newID, targetID string) bool {
	visited := map[string]bool{newID: true}
	cur := targetID
	for cur != "" {
		if visited[cur] {
			return true
		}
		visited[cur] = true
		rec := s.Records[cur]
		if rec == nil {
			break
		}
		cur = rec.Supersedes
	}
	return false
}

// topicsCompatible reports whether a and b refer to the same canonical topic or
// share at least one normalized topic/alias token.
func topicsCompatible(a, b Record) bool {
	tokens := func(r Record) map[string]bool {
		m := make(map[string]bool, 1+len(r.TopicAliases))
		if t := normalizeKeyToken(r.Topic); t != "" {
			m[t] = true
		}
		for _, al := range r.TopicAliases {
			if t := normalizeKeyToken(al); t != "" {
				m[t] = true
			}
		}
		return m
	}
	ta := tokens(a)
	if len(ta) == 0 {
		return false
	}
	for k := range tokens(b) {
		if ta[k] {
			return true
		}
	}
	return false
}

// SortedRecords returns all records in deterministic order independent of Go map iteration.
func (s *State) SortedRecords() []*Record {
	if s == nil || len(s.Records) == 0 {
		return nil
	}
	out := make([]*Record, 0, len(s.Records))
	for _, r := range s.Records {
		if r != nil {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		pi, pj := statusSortOrder(out[i].Status), statusSortOrder(out[j].Status)
		if pi != pj {
			return pi < pj
		}
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ActiveRecords returns active and tentative_unverified records in deterministic
// order, excluding superseded, retired, and any record targeted by another
// active record's Supersedes field.
func (s *State) ActiveRecords() []*Record {
	all := s.SortedRecords()
	if len(all) == 0 {
		return nil
	}
	supersededIDs := make(map[string]bool)
	for _, r := range all {
		if (r.Status == StatusActive || r.Status == StatusTentativeUnverified) && strings.TrimSpace(r.Supersedes) != "" {
			supersededIDs[strings.TrimSpace(r.Supersedes)] = true
		}
	}
	out := make([]*Record, 0, len(all))
	for _, r := range all {
		if r.Status != StatusActive && r.Status != StatusTentativeUnverified {
			continue
		}
		if supersededIDs[r.ID] {
			continue
		}
		out = append(out, r)
	}
	return out
}

// FindActiveByTopic returns active/tentative records matching layer, domain, and
// normalized topic (or topic alias) in deterministic order.
func (s *State) FindActiveByTopic(layer, domain, topic string) []*Record {
	wantLayer := strings.ToLower(strings.TrimSpace(layer))
	wantDom := strings.ToLower(strings.TrimSpace(domain))
	wantTopic := normalizeKeyToken(topic)
	if wantTopic == "" {
		return nil
	}
	var out []*Record
	for _, r := range s.ActiveRecords() {
		if wantLayer != "" && r.Layer != wantLayer {
			continue
		}
		if wantDom != "" && r.Domain != wantDom {
			continue
		}
		if normalizeKeyToken(r.Topic) == wantTopic {
			out = append(out, r)
			continue
		}
		for _, al := range r.TopicAliases {
			if normalizeKeyToken(al) == wantTopic {
				out = append(out, r)
				break
			}
		}
	}
	return out
}

func statusSortOrder(st string) int {
	switch st {
	case StatusActive:
		return 0
	case StatusTentativeUnverified:
		return 1
	case StatusSuperseded:
		return 2
	case StatusRetired:
		return 3
	default:
		return 4
	}
}

func normalizeRecordSlices(r *Record) {
	if r == nil {
		return
	}
	r.TopicAliases = mergeUniqueSortedStrings(nil, r.TopicAliases)
	r.Projects = mergeUniqueSortedLowerStrings(nil, r.Projects)
	r.Entities = mergeUniqueSortedStrings(nil, r.Entities)
	r.SourceRefs = mergeSourceRefs(nil, r.SourceRefs)
	if r.Where != nil {
		sortWherePlaces(r.Where.Places)
		sortWherePlaces(r.Where.Excluded)
		sortWherePlaces(r.Where.Reincluded)
		r.Where.Executors = mergeUniqueSortedLowerStrings(nil, r.Where.Executors)
	}
}

func sortWherePlaces(ps []WherePlace) {
	if len(ps) <= 1 {
		return
	}
	sort.Slice(ps, func(i, j int) bool {
		if ps[i].Kind != ps[j].Kind {
			return ps[i].Kind < ps[j].Kind
		}
		if ps[i].ID != ps[j].ID {
			return ps[i].ID < ps[j].ID
		}
		return ps[i].Name < ps[j].Name
	})
}

func mergeUniqueSortedStrings(base, extra []string) []string {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	seen := make(map[string]string, len(base)+len(extra))
	for _, s := range base {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		k := strings.ToLower(s)
		if _, ok := seen[k]; !ok {
			seen[k] = s
		}
	}
	for _, s := range extra {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		k := strings.ToLower(s)
		if _, ok := seen[k]; !ok {
			seen[k] = s
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for _, v := range seen {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i]), strings.ToLower(out[j])
		if li != lj {
			return li < lj
		}
		return out[i] < out[j]
	})
	return out
}

func mergeUniqueSortedLowerStrings(base, extra []string) []string {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(base)+len(extra))
	for _, list := range [][]string{base, extra} {
		for _, s := range list {
			s = strings.ToLower(strings.TrimSpace(s))
			if s != "" {
				seen[s] = true
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sourceRefKey(ref SourceRef) string {
	return strings.Join([]string{
		strings.ToLower(strings.TrimSpace(ref.Source)),
		strings.TrimSpace(ref.Ref),
		strings.TrimSpace(ref.Day),
		strings.TrimSpace(ref.Locator),
		normalizeKeyToken(ref.Quote),
	}, "\x1f")
}

func mergeSourceRefs(base, extra []SourceRef) []SourceRef {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	byKey := make(map[string]SourceRef, len(base)+len(extra))
	add := func(ref SourceRef) {
		ref.Source = strings.TrimSpace(ref.Source)
		ref.Ref = strings.TrimSpace(ref.Ref)
		ref.Day = strings.TrimSpace(ref.Day)
		ref.Locator = strings.TrimSpace(ref.Locator)
		ref.Quote = strings.TrimSpace(ref.Quote)
		ref.StaleFetchedAt = strings.TrimSpace(ref.StaleFetchedAt)
		if ref.SpeakerStatus == SpeakerVerifiedSelf {
			ref.SpeakerVerified = true
		} else {
			if ref.SpeakerStatus == "" {
				ref.SpeakerStatus = SpeakerUnverifiedRecap
			}
			ref.SpeakerVerified = false
		}
		if ref.Ref == "" && ref.Quote == "" {
			return
		}
		k := sourceRefKey(ref)
		if prev, ok := byKey[k]; ok {
			// Upgrade speaker verification if the same citation is now verified.
			if ref.SpeakerVerified && !prev.SpeakerVerified {
				prev.SpeakerStatus = SpeakerVerifiedSelf
				prev.SpeakerVerified = true
			}
			if prev.StaleFetchedAt != "" && ref.StaleFetchedAt == "" {
				prev.StaleFetchedAt = ""
			}
			byKey[k] = prev
			return
		}
		byKey[k] = ref
	}
	for _, r := range base {
		add(r)
	}
	for _, r := range extra {
		add(r)
	}
	out := make([]SourceRef, 0, len(byKey))
	for _, r := range byKey {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day > out[j].Day
		}
		if out[i].SpeakerVerified != out[j].SpeakerVerified {
			return out[i].SpeakerVerified
		}
		if out[i].Ref != out[j].Ref {
			return out[i].Ref < out[j].Ref
		}
		if out[i].Locator != out[j].Locator {
			return out[i].Locator < out[j].Locator
		}
		return out[i].Quote < out[j].Quote
	})
	return out
}

func countVerifiedDistinctRefs(refs []SourceRef) int {
	seen := make(map[string]bool, len(refs))
	for _, r := range refs {
		if r.SpeakerStatus == SpeakerVerifiedSelf && r.SpeakerVerified && r.Ref != "" {
			seen[r.Ref] = true
		}
	}
	return len(seen)
}

func higherConfidence(a, b string) string {
	order := map[string]int{
		ConfidenceTentative: 1,
		ConfidenceMedium:    2,
		ConfidenceHigh:      3,
	}
	if order[b] > order[a] {
		return b
	}
	if order[a] > 0 {
		return a
	}
	if order[b] > 0 {
		return b
	}
	return ConfidenceMedium
}

func isNewerTimestamp(cand, base string) bool {
	cand = strings.TrimSpace(cand)
	base = strings.TrimSpace(base)
	if cand == "" {
		return false
	}
	if base == "" {
		return true
	}
	tc, err1 := time.Parse(time.RFC3339Nano, cand)
	tb, err2 := time.Parse(time.RFC3339Nano, base)
	if err1 == nil && err2 == nil {
		return tc.After(tb)
	}
	return cand > base
}

func normalizeDomain(d string) string {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case DomainWork:
		return DomainWork
	case DomainLife:
		return DomainLife
	case DomainHealth:
		return DomainHealth
	case DomainGeneral, "":
		return DomainGeneral
	default:
		return ""
	}
}

func validExecutors(in []string) []string {
	var out []string
	for _, ex := range in {
		e := strings.ToLower(strings.TrimSpace(ex))
		switch e {
		case "main", "leader", "worker", "background":
			if !slices.Contains(out, e) {
				out = append(out, e)
			}
		}
	}
	sort.Strings(out)
	return out
}
