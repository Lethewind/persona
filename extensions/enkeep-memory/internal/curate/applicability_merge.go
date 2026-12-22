package curate

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	// ApplicabilityMergeOff keeps every merge, periodic pass, threshold,
	// compact text, and portrait behavior byte-identical to pre-change main.
	ApplicabilityMergeOff = "off"
	// ApplicabilityMergeShadow executes the legacy path as effective while
	// computing the new applicability-preserving path read-only and appending
	// content-free per-run snapshots to applicability-merge-shadow-curate.jsonl.
	ApplicabilityMergeShadow = "shadow"
	// ApplicabilityMergeOn is retained for unit tests that pass mode directly;
	// runtime configuration and ENKEEP_APPLICABILITY_MERGE coerce "on" to
	// ApplicabilityMergeShadow until per-reading storage and unified exit
	// rendering land.
	ApplicabilityMergeOn = "on"
	// ApplicabilityMergeEnv overrides Config.ApplicabilityMerge when non-empty.
	ApplicabilityMergeEnv = "ENKEEP_APPLICABILITY_MERGE"

	// Sidecar filenames in the enkeep-memory state directory (0o600 permissions,
	// matching state.json; retained when the switch reverts to off).
	PeriodicEvidenceFile         = "periodic-evidence.jsonl"
	PeriodicSuggestionsFile      = "periodic-suggestions.jsonl"
	ApplicabilityMergeShadowFile = "applicability-merge-shadow-curate.jsonl"

	// SourceTierPeriodic marks evidence and suggestions derived by periodic
	// passes (strictly lower authority than direct user statements).
	SourceTierPeriodic = "periodic"

	maxPeriodicProvenance = 20
)

var (
	applicabilityMergeOnCoercedEnvCount    atomic.Int64
	applicabilityMergeOnCoercedConfigCount atomic.Int64
	shadowDecisionPanicCount               atomic.Int64
	shadowEvictedPanicCount                atomic.Int64
)

// ApplicabilityMergeOnCoercedCount returns the total number of times an
// external "on" value (environment variable or app configuration) was
// downgraded to "shadow" in curate.
func ApplicabilityMergeOnCoercedCount() int64 {
	return applicabilityMergeOnCoercedEnvCount.Load() + applicabilityMergeOnCoercedConfigCount.Load()
}

// ApplicabilityMergeOnCoercedEnvCount returns how many times an environment
// variable value of "on" was downgraded to "shadow" in curate.
func ApplicabilityMergeOnCoercedEnvCount() int64 {
	return applicabilityMergeOnCoercedEnvCount.Load()
}

// ApplicabilityMergeOnCoercedConfigCount returns how many times an app-level
// configured "on" value was downgraded to "shadow".
func ApplicabilityMergeOnCoercedConfigCount() int64 {
	return applicabilityMergeOnCoercedConfigCount.Load()
}

// RecordApplicabilityMergeConfigCoercion increments the config-source coercion
// warning counter when app-level config loading folds configured "on" -> "shadow".
func RecordApplicabilityMergeConfigCoercion() {
	applicabilityMergeOnCoercedConfigCount.Add(1)
}

// ShadowDecisionPanicCount returns how many times read-only shadow evaluation
// or recording recovered from a panic without interrupting legacy execution.
func ShadowDecisionPanicCount() int64 {
	return shadowDecisionPanicCount.Load()
}

// ShadowEvictedPanicCount returns how many recovered shadow panics belonged to
// un-flushed per-run collectors evicted when active collectors exceeded the
// active cap (recorded separately from ShadowDecisionPanicCount so panics are
// never double-counted).
func ShadowEvictedPanicCount() int64 {
	return shadowEvictedPanicCount.Load()
}

// NormalizeApplicabilityMerge canonicalizes raw applicability_merge switch
// mode values. "on" is preserved here so internal callers and unit tests that
// pass ApplicabilityMergeOn directly still exercise the "on" branch; external
// environment overrides coerce "on" to "shadow" in Config.ApplicabilityMergeMode
// (and app-level config loading clamps configured "on" to "shadow").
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

func resolveApplicabilityMergeEnv(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ApplicabilityMergeShadow:
		return ApplicabilityMergeShadow
	case ApplicabilityMergeOn:
		applicabilityMergeOnCoercedEnvCount.Add(1)
		return ApplicabilityMergeShadow
	default:
		return ApplicabilityMergeOff
	}
}

// ApplicabilityMergeMode resolves the effective applicability_merge switch
// mode, honoring ENKEEP_APPLICABILITY_MERGE over Config.ApplicabilityMerge.
// An environment variable value of "on" coerces to ApplicabilityMergeShadow
// and increments ApplicabilityMergeOnCoercedEnvCount.
func (c Config) ApplicabilityMergeMode() string {
	if env := strings.TrimSpace(os.Getenv(ApplicabilityMergeEnv)); env != "" {
		return resolveApplicabilityMergeEnv(env)
	}
	return NormalizeApplicabilityMerge(c.ApplicabilityMerge)
}

func (c *Curator) applicabilityMergeMode() string {
	if c == nil {
		if env := strings.TrimSpace(os.Getenv(ApplicabilityMergeEnv)); env != "" {
			return resolveApplicabilityMergeEnv(env)
		}
		return ApplicabilityMergeOff
	}
	return c.Config().ApplicabilityMergeMode()
}

func (c *Curator) noteApplicabilityMergeCoercion(run *store.Run) {
	if c == nil {
		return
	}
	envOn := strings.EqualFold(strings.TrimSpace(os.Getenv(ApplicabilityMergeEnv)), ApplicabilityMergeOn)
	cfgOn := !envOn && c.Config().ApplicabilityMergeCoercedFromConfig
	if !envOn && !cfgOn {
		return
	}
	source := "config"
	if envOn {
		source = "env"
	}
	c.logf("curate: applicability_merge=on from %s coerced to shadow", source)
	if run == nil {
		return
	}
	if run.Counts == nil {
		run.Counts = map[string]int{}
	}
	run.Counts["applicability_merge_on_coerced_to_shadow"]++
	run.Counts["applicability_merge_on_coerced_"+source]++
}

func (c *Curator) stateDir() string {
	if c == nil || c.St == nil {
		return ""
	}
	return c.St.Dir
}

// PeriodicCitation is a compact structured evidence reference attached to
// periodic evidence and suggestion sidecar records.
type PeriodicCitation struct {
	EntryID   string `json:"entry_id,omitempty"`
	Source    string `json:"source,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Day       string `json:"day,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Space     string `json:"space,omitempty"`
	Era       string `json:"era,omitempty"`
}

// PeriodicEvidenceRecord is one append-only line in periodic-evidence.jsonl.
// Its source_tier ("periodic") ranks strictly below direct user statements.
type PeriodicEvidenceRecord struct {
	ID              string             `json:"id"`
	TargetID        string             `json:"target_id"`
	TargetKind      string             `json:"target_kind"` // "entry" | "pattern" | "ledger_rule"
	SourceTier      string             `json:"source_tier"` // "periodic"
	Pass            string             `json:"pass"`        // "curate_weekly" | "curate_observe" | "ledger_map" | "overview_weekly" | "overview_monthly" | "overview_refresh"
	Period          string             `json:"period"`
	Day             string             `json:"day"`
	Action          string             `json:"action,omitempty"`
	Summary         string             `json:"summary"`
	MemberIDs       []string           `json:"member_ids,omitempty"`
	Provenance      []PeriodicCitation `json:"provenance,omitempty"`
	ProvenanceTotal int                `json:"provenance_total,omitempty"`
	EvidenceDigest  string             `json:"evidence_digest,omitempty"`
}

// PeriodicSuggestionRecord is one append-only line in periodic-suggestions.jsonl.
// Suggestions never enter state.Proposals or any user-facing exit.
type PeriodicSuggestionRecord struct {
	ID              string             `json:"id"`
	TargetID        string             `json:"target_id"`
	TargetKind      string             `json:"target_kind"` // "entry" | "pattern" | "ledger_rule"
	SourceTier      string             `json:"source_tier"` // "periodic"
	Pass            string             `json:"pass"`
	Period          string             `json:"period"`
	Day             string             `json:"day"`
	Action          string             `json:"action"`
	RelatedIDs      []string           `json:"related_ids,omitempty"`
	Scenes          []string           `json:"scenes,omitempty"`
	Reason          string             `json:"reason,omitempty"`
	Provenance      []PeriodicCitation `json:"provenance,omitempty"`
	ProvenanceTotal int                `json:"provenance_total,omitempty"`
	EvidenceDigest  string             `json:"evidence_digest,omitempty"`
}

// CurateShadowSnapshot is one append-only snapshot line in
// applicability-merge-shadow-curate.jsonl (content-free: IDs, scopes, enum labels,
// and bounded per-flush/per-run counts only). Detail lines ("merge_diff") are
// capped per run across all flushes; each flush appends one "run_summary" line
// tagged with its 1-based flush_seq within run_id.
type CurateShadowSnapshot struct {
	Timestamp                           string               `json:"timestamp"`
	Kind                                string               `json:"kind"` // "run_summary" | "merge_diff"
	RunID                               string               `json:"run_id,omitempty"`
	FlushSeq                            int                  `json:"flush_seq,omitempty"`
	ShadowDecisionsTotal                int                  `json:"shadow_decisions_total,omitempty"`
	ShadowDecisionsDiff                 int                  `json:"shadow_decisions_diff,omitempty"`
	ShadowDetailLinesWritten            int                  `json:"shadow_detail_lines_written,omitempty"`
	ShadowDetailLinesDropped            int                  `json:"shadow_detail_lines_dropped,omitempty"`
	ShadowGroupTrackingCapped           int                  `json:"shadow_group_tracking_capped,omitempty"`
	ShadowDecisionPanics                *int                 `json:"shadow_decision_panic,omitempty"`
	ScopeMergeDiffIDs                   []string             `json:"scope_merge_diff_ids,omitempty"`
	ScopeMergeDiffs                     int                  `json:"scope_merge_diffs,omitempty"`
	ScopeMergeSamples                   []ScopeMergeDiffItem `json:"scope_merge_samples,omitempty"`
	ClassScopeDiffIDs                   []string             `json:"class_scope_diff_ids,omitempty"`
	ClassScopeDiffs                     int                  `json:"class_scope_diffs,omitempty"`
	ClassScopeDiffSamples               []ScopeMergeDiffItem `json:"class_scope_diff_samples,omitempty"`
	LeverageMergeDiffIDs                []string             `json:"leverage_merge_diff_ids,omitempty"`
	LeverageMergeDiffs                  int                  `json:"leverage_merge_diffs,omitempty"`
	LeverageMergeSamples                []LeverageDiffItem   `json:"leverage_merge_samples,omitempty"`
	MergeCellCounts                     map[string]int       `json:"merge_cell_counts,omitempty"`
	KeepSeparateReasonCounts            map[string]int       `json:"keep_separate_reason_counts,omitempty"`
	ReachCompareCounts                  map[string]int       `json:"reach_compare_counts,omitempty"`
	SameTextGroupSigUpperBound          map[string]int       `json:"same_text_group_sig_upper_bound,omitempty"`
	SameTextGroupSigUpperBoundHistogram map[string]int       `json:"same_text_group_sig_upper_bound_hist,omitempty"`
	WeeklyMutationsAvoided              map[string]int       `json:"weekly_mutations_avoided,omitempty"`
	ThresholdDiffIDs                    []string             `json:"threshold_diff_ids,omitempty"`
	ThresholdDiffs                      int                  `json:"threshold_diffs,omitempty"`
	QuietDormancyPreventedIDs           []string             `json:"quiet_dormancy_prevented_ids,omitempty"`
	QuietDormancyPreventedTotal         int                  `json:"quiet_dormancy_prevented_total,omitempty"`
	QuietDormancyPreventedByCategoryIDs map[string][]string  `json:"quiet_dormancy_prevented_by_category_ids,omitempty"`
	QuietDormancyPreventedByCategory    map[string]int       `json:"quiet_dormancy_prevented_by_category,omitempty"`
	ExplicitEndRetiredIDs               []string             `json:"explicit_end_retired_ids,omitempty"`
	ExplicitEndRetiredAdded             int                  `json:"explicit_end_retired_added,omitempty"`
	FutureStartKeptCandidateIDs         []string             `json:"future_start_kept_candidate_ids,omitempty"`
	FutureStartKeptCandidate            int                  `json:"future_start_kept_candidate,omitempty"`
}

type ScopeMergeDiffItem struct {
	TargetID     string        `json:"target_id"`
	LegacyScopes []entry.Scope `json:"legacy_scopes,omitempty"`
	ScopedScopes []entry.Scope `json:"scoped_scopes,omitempty"`
}

type LeverageDiffItem struct {
	TargetID      string `json:"target_id"`
	LegacyReach   string `json:"legacy_reach,omitempty"`
	LegacyHorizon string `json:"legacy_horizon,omitempty"`
	ScopedReach   string `json:"scoped_reach,omitempty"`
	ScopedHorizon string `json:"scoped_horizon,omitempty"`
}

const (
	maxShadowDiffSamples         = 40
	maxShadowDetailLinesPerRun   = 64
	maxShadowTrackedGroupsPerRun = 2048
	maxShadowSigsPerGroupPerRun  = 16
	maxShadowActiveRunCollectors = 8
)

func periodicRecordID(prefix string, parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return prefix + "-" + hex.EncodeToString(h.Sum(nil))[:12]
}

// capPeriodicCitations limits provenance citations to maxPeriodicProvenance and
// returns both the capped slice and the full uncapped total count.
func capPeriodicCitations(cites []PeriodicCitation) ([]PeriodicCitation, int) {
	total := len(cites)
	if total <= maxPeriodicProvenance {
		return cites, total
	}
	return slices.Clone(cites[:maxPeriodicProvenance]), total
}

// periodicEvidenceDigest computes a deterministic digest over the full
// (uncapped) citation set and related/member IDs for deduping periodic records.
func periodicEvidenceDigest(allCites []PeriodicCitation, ids []string) string {
	h := sha256.New()
	sortedIDs := slices.Clone(ids)
	sort.Strings(sortedIDs)
	for _, id := range sortedIDs {
		h.Write([]byte("id:"))
		h.Write([]byte(id))
		h.Write([]byte{0})
	}
	for _, c := range allCites {
		h.Write([]byte(c.EntryID))
		h.Write([]byte{1})
		h.Write([]byte(c.Source))
		h.Write([]byte{1})
		h.Write([]byte(c.Ref))
		h.Write([]byte{1})
		h.Write([]byte(c.Day))
		h.Write([]byte{1})
		h.Write([]byte(c.Workspace))
		h.Write([]byte{1})
		h.Write([]byte(c.Space))
		h.Write([]byte{1})
		h.Write([]byte(c.Era))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

type periodicDedupState struct {
	size    int64
	modNano int64
	exists  bool
	keys    map[string]bool
}

var (
	periodicDedupMu    sync.Mutex
	periodicDedupCache = map[string]*periodicDedupState{}
)

func periodicDedupKey(targetID, action, digest string) string {
	return targetID + "\x00" + action + "\x00" + digest
}

func invalidatePeriodicDedupCache(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	periodicDedupMu.Lock()
	delete(periodicDedupCache, filepath.Join(dir, PeriodicEvidenceFile))
	delete(periodicDedupCache, filepath.Join(dir, PeriodicSuggestionsFile))
	periodicDedupMu.Unlock()
}

func loadPeriodicDedupKeysLocked(path string) *periodicDedupState {
	fi, statErr := os.Stat(path)
	exists := statErr == nil
	var size, modNano int64
	if exists {
		size = fi.Size()
		modNano = fi.ModTime().UnixNano()
	}
	if st, ok := periodicDedupCache[path]; ok && st.exists == exists && st.size == size && st.modNano == modNano {
		return st
	}
	m := map[string]bool{}
	if exists {
		f, err := os.Open(path)
		if err == nil {
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" {
					continue
				}
				var hdr struct {
					TargetID       string             `json:"target_id"`
					Action         string             `json:"action"`
					Summary        string             `json:"summary"`
					EvidenceDigest string             `json:"evidence_digest"`
					MemberIDs      []string           `json:"member_ids"`
					RelatedIDs     []string           `json:"related_ids"`
					Provenance     []PeriodicCitation `json:"provenance"`
				}
				if json.Unmarshal([]byte(line), &hdr) != nil {
					continue
				}
				act := hdr.Action
				if act == "" {
					act = hdr.Summary
				}
				dig := hdr.EvidenceDigest
				if dig == "" {
					ids := hdr.RelatedIDs
					if len(ids) == 0 {
						ids = hdr.MemberIDs
					}
					dig = periodicEvidenceDigest(hdr.Provenance, ids)
				}
				m[periodicDedupKey(hdr.TargetID, act, dig)] = true
			}
			_ = f.Close()
		}
	}
	st := &periodicDedupState{size: size, modNano: modNano, exists: exists, keys: m}
	periodicDedupCache[path] = st
	return st
}

// appendDedupPeriodicJSONL appends rec to filepath.Join(dir, name) only if
// (targetID, action, digest) has not already been written to that file. Uses an
// in-memory per-file index validated by (size, mtime) so repeated writes never
// rescan the file while external rewrites (e.g. ForgetSources) invalidate cleanly.
// Returns (written, err). No-op when dir is empty.
func appendDedupPeriodicJSONL(dir, name, targetID, action, digest string, rec any) (bool, error) {
	if strings.TrimSpace(dir) == "" {
		return false, nil
	}
	path := filepath.Join(dir, name)
	key := periodicDedupKey(targetID, action, digest)
	periodicDedupMu.Lock()
	defer periodicDedupMu.Unlock()
	st := loadPeriodicDedupKeysLocked(path)
	if st.keys[key] {
		return false, nil
	}
	if err := appendSidecarJSONL(dir, name, rec); err != nil {
		return false, err
	}
	st.keys[key] = true
	if fi, err := os.Stat(path); err == nil {
		st.exists = true
		st.size = fi.Size()
		st.modNano = fi.ModTime().UnixNano()
	}
	return true, nil
}

// appendSidecarJSONL appends rec as one JSON line to filepath.Join(dir, name)
// with 0o600 permissions matching state.json. No-op when dir is empty.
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

// scrubPeriodicSidecarsForForget removes or trims records referencing forgotten
// sources or dropped entries from periodic-evidence.jsonl and
// periodic-suggestions.jsonl, preserving unrelated lines and corrupt lines
// verbatim. Rewrites atomically (0o600) only when at least one line changed.
func scrubPeriodicSidecarsForForget(dir string, from func(ref string) bool, droppedEntryIDs map[string]bool) error {
	if from == nil {
		return nil
	}
	return scrubPeriodicSidecars(dir, func(c PeriodicCitation) bool {
		return (c.Ref != "" && from(c.Ref)) || droppedEntryIDs[c.EntryID]
	}, droppedEntryIDs)
}

// ScrubPeriodicSidecarsForHistoryPurge removes history-era citations and
// records targeting purged history entries from periodic-evidence.jsonl and
// periodic-suggestions.jsonl.
func ScrubPeriodicSidecarsForHistoryPurge(dir string, droppedEntryIDs map[string]bool) error {
	return scrubPeriodicSidecars(dir, func(c PeriodicCitation) bool {
		return c.Era == entry.EraHistory || droppedEntryIDs[c.EntryID]
	}, droppedEntryIDs)
}

func scrubPeriodicSidecars(dir string, dropCitation func(c PeriodicCitation) bool, droppedEntryIDs map[string]bool) error {
	if strings.TrimSpace(dir) == "" || dropCitation == nil {
		return nil
	}
	scrubOne := func(name string, isSuggestion bool) error {
		path := filepath.Join(dir, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		lines := strings.Split(string(raw), "\n")
		var kept []string
		changed := false
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			if isSuggestion {
				var rec PeriodicSuggestionRecord
				if json.Unmarshal([]byte(trimmed), &rec) != nil {
					kept = append(kept, line)
					continue
				}
				if droppedEntryIDs[rec.TargetID] {
					changed = true
					continue
				}
				origProv := len(rec.Provenance)
				var nextProv []PeriodicCitation
				droppedProv := 0
				for _, c := range rec.Provenance {
					if dropCitation(c) {
						droppedProv++
						continue
					}
					nextProv = append(nextProv, c)
				}
				if origProv > 0 && len(nextProv) == 0 {
					changed = true
					continue
				}
				var nextRel []string
				droppedRel := 0
				for _, rid := range rec.RelatedIDs {
					if droppedEntryIDs[rid] {
						droppedRel++
						continue
					}
					nextRel = append(nextRel, rid)
				}
				if droppedProv == 0 && droppedRel == 0 {
					kept = append(kept, line)
					continue
				}
				changed = true
				rec.Provenance = nextProv
				if rec.ProvenanceTotal > 0 {
					rec.ProvenanceTotal -= droppedProv
					if rec.ProvenanceTotal < len(nextProv) {
						rec.ProvenanceTotal = len(nextProv)
					}
				}
				rec.RelatedIDs = nextRel
				if b, merr := json.Marshal(rec); merr == nil {
					kept = append(kept, string(b))
				}
			} else {
				var rec PeriodicEvidenceRecord
				if json.Unmarshal([]byte(trimmed), &rec) != nil {
					kept = append(kept, line)
					continue
				}
				if droppedEntryIDs[rec.TargetID] {
					changed = true
					continue
				}
				origProv := len(rec.Provenance)
				var nextProv []PeriodicCitation
				droppedProv := 0
				for _, c := range rec.Provenance {
					if dropCitation(c) {
						droppedProv++
						continue
					}
					nextProv = append(nextProv, c)
				}
				if origProv > 0 && len(nextProv) == 0 {
					changed = true
					continue
				}
				var nextMem []string
				droppedMem := 0
				for _, mid := range rec.MemberIDs {
					if droppedEntryIDs[mid] {
						droppedMem++
						continue
					}
					nextMem = append(nextMem, mid)
				}
				if droppedProv == 0 && droppedMem == 0 {
					kept = append(kept, line)
					continue
				}
				changed = true
				rec.Provenance = nextProv
				if rec.ProvenanceTotal > 0 {
					rec.ProvenanceTotal -= droppedProv
					if rec.ProvenanceTotal < len(nextProv) {
						rec.ProvenanceTotal = len(nextProv)
					}
				}
				rec.MemberIDs = nextMem
				if b, merr := json.Marshal(rec); merr == nil {
					kept = append(kept, string(b))
				}
			}
		}
		if !changed {
			return nil
		}
		var out []byte
		if len(kept) > 0 {
			out = []byte(strings.Join(kept, "\n") + "\n")
		}
		return writeFileAtomic0600(path, out)
	}
	errEv := scrubOne(PeriodicEvidenceFile, false)
	errSug := scrubOne(PeriodicSuggestionsFile, true)
	invalidatePeriodicDedupCache(dir)
	if errEv != nil {
		return errEv
	}
	return errSug
}

// collectEntryCitations gathers structured provenance citations from entries
// down to action depth (Abstract -> Class -> Action, excluding raw quotes),
// sorted deterministically.
func collectEntryCitations(st *store.State, entries ...*entry.Entry) []PeriodicCitation {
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
		if e == nil {
			return
		}
		if e.ID != "" {
			if visited[e.ID] {
				return
			}
			visited[e.ID] = true
		}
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
		if depth >= 2 || st == nil {
			return
		}
		for _, mid := range e.Members {
			walk(st.Entries[mid], depth+1)
		}
	}
	for _, e := range entries {
		walk(e, 0)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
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

// allEntriesHistoryOnly reports whether every non-nil entry in list is backed
// strictly by history-era evidence (never allowed to generate suggestions).
func allEntriesHistoryOnly(st *store.State, entries ...*entry.Entry) bool {
	seenAny := false
	for _, e := range entries {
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
		return st.EntryAllHistoryEvidence(e)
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

// evidenceIsDirectUser reports whether one evidence row is a live (non-history,
// non-reported, non-automated) direct human user statement. Evidence-local pure helper:
// evaluates evidence-local provenance via entry.IsExcludedOwnerQuoteAllowSeed without a
// store.State lookup. In agent/coding sessions (SrcAgent / S3), bare Who==WhoSelf
// is not trusted without an explicit direct-user authority or SessionDirectHuman
// classification.
func evidenceIsDirectUser(ev entry.Evidence) bool {
	return evidenceIsDirectUserWithHint(ev, entry.SessionQuoteHint{})
}

func evidenceIsDirectUserWithHint(ev entry.Evidence, hint entry.SessionQuoteHint) bool {
	if ev.Era == entry.EraHistory || entry.IsExcludedOwnerQuoteAllowSeed(ev, hint, entry.ProfileDefault) {
		return false
	}
	if ev.SessionClass.IsUntrusted() || hint.SessionClass.IsUntrusted() {
		return false
	}
	if ev.Authority.IsDirectUser() {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(ev.Source), entry.SrcAgent) {
		cls := ev.SessionClass
		if !cls.Valid() {
			cls = hint.SessionClass
		}
		return cls == entry.SessionDirectHuman && ev.Who == entry.WhoSelf
	}
	return ev.Who == entry.WhoSelf
}

// originVersionDailyAtLeast parses originVersion (e.g. "daily/21@rules/5") by
// stripping any "@<ruleset>" suffix before checking whether the daily prompt
// version is at least n. History-channel suffixes are checked separately.
func originVersionDailyAtLeast(originVersion string, n int) bool {
	prompt, _, _ := strings.Cut(strings.TrimSpace(originVersion), "@")
	return schema.DailyAtLeast(prompt, n)
}

func originVersionIsHistoryChannel(originVersion string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(originVersion)), "history")
}

// seedIsCurrentSystem reports whether a seed entry originates from the current
// Persona system itself. Seeds imported from external or legacy platforms
// ("enkeep", "archive", "notes", etc.) reflect only that platform's scope and
// never qualify as explicit global across Persona.
func seedIsCurrentSystem(e *entry.Entry) bool {
	if e == nil || e.Seed == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(e.Seed.Source), settle.SystemPersona)
}

// evidenceMatchesEntryBirthChannel conservatively requires at least one
// evidence row, every evidence row on e (including history-era rows) to match
// e's birth channel via the canonical entry.ClaimBirthChannel /
// entry.ClaimBornRowsOnly mapping and carry non-empty Ref and Day, and zero
// truncated non-history sightings (Count > 0 and Count <= distinct non-history
// (Ref, Day) sightings retained on e, matching recountOwn / HistoryFreeOccurrences).
// If e has no evidence, any row missing Ref or Day, any cross-channel row
// (including a history-channel behavior sighting), or missing/truncated Count,
// it returns false ("unknown") without storing new fields.
func evidenceMatchesEntryBirthChannel(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	return evidenceMatchesEntryBirthChannelWithEvidence(e, e.Evidence)
}

func evidenceMatchesEntryBirthChannelWithEvidence(e *entry.Entry, evs []entry.Evidence) bool {
	if e == nil || len(evs) == 0 {
		return false
	}
	if !entry.ClaimBornRowsOnly(entry.ClaimBirthChannel(e), evs) {
		return false
	}
	set := make(map[string]struct{}, len(evs))
	for _, ev := range evs {
		ref, day := strings.TrimSpace(ev.Ref), strings.TrimSpace(ev.Day)
		if ref == "" || day == "" {
			return false
		}
		if strings.TrimSpace(ev.Era) == entry.EraHistory {
			continue
		}
		set[strings.ToLower(ref)+"@"+day] = struct{}{}
	}
	return e.Count > 0 && e.Count <= len(set)
}

// channelBornExplicitGlobal computes live from e's own persisted origin fields
// whether e was born on one of the three user-global/system-global channels:
//   - SelfReport ("about me") and FromOnboarding: holder's own Scopes must
//     contain ScopeGlobal (default-filled global counts; empty scopes or
//     coexisting concrete scopes do not qualify), and all evidence rows must
//     originate from that birth channel.
//   - Seed: requires TrustLevel=="user_confirmed", ScopeGlobal, !ScopeDefaulted,
//     Seed.Source originating in the current system (settle.SystemPersona), and
//     all evidence rows originating from the seed channel; external/legacy
//     platform seeds remain unstated with platform provenance.
//
// Behavior entries (including direct-stated global), Pinned, World facts or
// relations, coexisting concrete+global scopes, empty-scope entries, entries
// with merged cross-channel evidence, and history-channel entries all return
// false ("unknown"). Flags are never read.
func channelBornExplicitGlobal(e *entry.Entry) bool {
	return channelBornExplicitGlobalInState(nil, e)
}

func channelBornExplicitGlobalInState(st *store.State, e *entry.Entry) bool {
	if e == nil || !hasGlobalScope(e.Scopes) || hasConcreteScope(e.Scopes) || st.EntryAllHistoryEvidence(e) {
		return false
	}
	if !evidenceMatchesEntryBirthChannelWithEvidence(e, st.EntryEvidence(e)) {
		return false
	}
	switch e.Origin {
	case entry.SelfReport, entry.FromOnboarding:
		return true
	case entry.Seed:
		return !e.ScopeDefaulted &&
			strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustUserConfirmed) &&
			seedIsCurrentSystem(e)
	default:
		return false
	}
}

// EntryHasExplicitGlobal reports live whether e carries a valid birth-channel
// "applies everywhere" ground (SelfReport, FromOnboarding, or current-system
// confirmed global Seed) with ScopeGlobal on its own Scopes. Never reads Flags;
// behavior-extracted globals always return false ("unknown") to prevent forging
// explicit global by merging two non-explicit sightings.
func EntryHasExplicitGlobal(e *entry.Entry) bool {
	return channelBornExplicitGlobal(e)
}

// EntryHasExplicitGlobalInState extends EntryHasExplicitGlobal to class and
// abstract entries by also inspecting live non-deleted member entries up to
// action depth when st is non-nil. The same invariant holds: the holder itself
// (and any member supplying the ground) must carry ScopeGlobal in its Scopes.
func EntryHasExplicitGlobalInState(st *store.State, e *entry.Entry) bool {
	if e == nil || !hasGlobalScope(e.Scopes) {
		return false
	}
	return entryHasExplicitGlobalDepth(st, e, 0)
}

func entryHasExplicitGlobalDepth(st *store.State, e *entry.Entry, depth int) bool {
	if e == nil {
		return false
	}
	if channelBornExplicitGlobalInState(st, e) {
		return true
	}
	if st == nil || depth >= 2 || len(e.Members) == 0 {
		return false
	}
	for _, mid := range e.Members {
		if m := st.Entries[mid]; m != nil && !m.Deleted {
			if entryHasExplicitGlobalDepth(st, m, depth+1) {
				return true
			}
		}
	}
	return false
}

func hasConcreteScope(scopes []entry.Scope) bool {
	return slices.ContainsFunc(scopes, func(s entry.Scope) bool {
		return s.Kind != "" && s.Kind != entry.ScopeGlobal
	})
}

// EntryLegacyDefaultGlobal reports the LegacyDefaultGlobal input for
// internal/settle applicability computation: true iff e carries ScopeGlobal
// without any valid explicit-global ground.
func EntryLegacyDefaultGlobal(e *entry.Entry) bool {
	return EntryLegacyDefaultGlobalInState(nil, e)
}

// EntryLegacyDefaultGlobalInState is the member-aware variant of
// EntryLegacyDefaultGlobal for class and abstract entries.
func EntryLegacyDefaultGlobalInState(st *store.State, e *entry.Entry) bool {
	if e == nil || !hasGlobalScope(e.Scopes) {
		return false
	}
	return !EntryHasExplicitGlobalInState(st, e)
}

func writeFileAtomic0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".applicability-merge-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func scopesEqual(a, b []entry.Scope) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Kind != b[i].Kind || norm.Q(a[i].Name) != norm.Q(b[i].Name) {
			return false
		}
	}
	return true
}

func sortedSetKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (c *Curator) appendCurateShadowSnapshot(snap CurateShadowSnapshot) {
	if c == nil || c.applicabilityMergeMode() != ApplicabilityMergeShadow {
		return
	}
	dir := c.stateDir()
	if strings.TrimSpace(dir) == "" {
		return
	}
	if snap.Timestamp == "" {
		snap.Timestamp = c.now().UTC().Format(time.RFC3339)
	}
	if err := appendSidecarJSONL(dir, ApplicabilityMergeShadowFile, snap); err != nil {
		c.logf("curate: shadow snapshot write (%s): %v", ApplicabilityMergeShadowFile, err)
	}
}

func (c *Curator) recordPeriodicSidecars(evRec *PeriodicEvidenceRecord, sugRec *PeriodicSuggestionRecord, allCites []PeriodicCitation, ids []string) (evWritten, sugWritten bool) {
	if c == nil {
		return false, false
	}
	dir := c.stateDir()
	capped, total := capPeriodicCitations(allCites)
	digest := periodicEvidenceDigest(allCites, ids)
	if evRec != nil {
		evRec.Provenance = capped
		evRec.ProvenanceTotal = total
		evRec.EvidenceDigest = digest
		act := evRec.Action
		if act == "" {
			act = evRec.Summary
		}
		if strings.TrimSpace(dir) == "" {
			evWritten = true
		} else {
			w, err := appendDedupPeriodicJSONL(dir, PeriodicEvidenceFile, evRec.TargetID, act, digest, evRec)
			if err != nil {
				c.logf("curate: periodic evidence write (%s): %v", PeriodicEvidenceFile, err)
			}
			evWritten = w
		}
	}
	if sugRec != nil {
		sugRec.Provenance = capped
		sugRec.ProvenanceTotal = total
		sugRec.EvidenceDigest = digest
		if strings.TrimSpace(dir) == "" {
			sugWritten = true
		} else {
			w, err := appendDedupPeriodicJSONL(dir, PeriodicSuggestionsFile, sugRec.TargetID, sugRec.Action, digest, sugRec)
			if err != nil {
				c.logf("curate: periodic suggestion write (%s): %v", PeriodicSuggestionsFile, err)
			}
			sugWritten = w
		}
	}
	return evWritten, sugWritten
}

// curateShadowSettleCollector gathers per-run deduplicated entry-ID sets for
// one settleSubset / settleSubsetStreaming pass under applicability_merge=shadow
// so every settle run appends one exact snapshot (never cross-run +=).
type curateShadowSettleCollector struct {
	runID            string
	thresholdDiffIDs map[string]bool
	quietIDs         map[string]bool
	quietByCatIDs    map[string]map[string]bool
	endRetiredIDs    map[string]bool
	futureCandIDs    map[string]bool
	classScopeIDs    map[string]bool
	classScopeSample []ScopeMergeDiffItem
}

func newCurateShadowSettleCollector(runID string) *curateShadowSettleCollector {
	return &curateShadowSettleCollector{
		runID:            runID,
		thresholdDiffIDs: map[string]bool{},
		quietIDs:         map[string]bool{},
		quietByCatIDs:    map[string]map[string]bool{},
		endRetiredIDs:    map[string]bool{},
		futureCandIDs:    map[string]bool{},
		classScopeIDs:    map[string]bool{},
	}
}

func (sc *curateShadowSettleCollector) recordClassScopeDiff(id string, legacy, scoped []entry.Scope) {
	if sc == nil || scopesEqual(legacy, scoped) {
		return
	}
	if !sc.classScopeIDs[id] {
		sc.classScopeIDs[id] = true
		if len(sc.classScopeSample) < maxShadowDiffSamples {
			sc.classScopeSample = append(sc.classScopeSample, ScopeMergeDiffItem{
				TargetID:     id,
				LegacyScopes: slices.Clone(legacy),
				ScopedScopes: slices.Clone(scoped),
			})
		}
	}
}

func (sc *curateShadowSettleCollector) recordThreshold(s *store.State, e *entry.Entry, legacyDec, scopedDec Decision) {
	if sc == nil || e == nil {
		return
	}
	cat, prevented := classifyQuietDormancyPrevented(s, e, legacyDec, scopedDec)
	if scopedDec.Status != legacyDec.Status || prevented {
		sc.thresholdDiffIDs[e.ID] = true
	}
	if prevented {
		sc.quietIDs[e.ID] = true
		if sc.quietByCatIDs[cat] == nil {
			sc.quietByCatIDs[cat] = map[string]bool{}
		}
		sc.quietByCatIDs[cat][e.ID] = true
	}
	if scopedDec.Status == entry.Retired && legacyDec.Status != entry.Retired {
		sc.endRetiredIDs[e.ID] = true
	}
	if scopedDec.Status == entry.Candidate && legacyDec.Status == entry.Stable && strings.Contains(scopedDec.Why, "start not yet reached") {
		sc.futureCandIDs[e.ID] = true
	}
}

func (sc *curateShadowSettleCollector) empty() bool {
	if sc == nil {
		return true
	}
	return len(sc.thresholdDiffIDs) == 0 &&
		len(sc.quietIDs) == 0 &&
		len(sc.endRetiredIDs) == 0 &&
		len(sc.futureCandIDs) == 0 &&
		len(sc.classScopeIDs) == 0
}

func (sc *curateShadowSettleCollector) snapshot(now time.Time) CurateShadowSnapshot {
	snap := CurateShadowSnapshot{
		Timestamp:                   now.UTC().Format(time.RFC3339),
		Kind:                        "settle",
		RunID:                       sc.runID,
		ThresholdDiffIDs:            sortedSetKeys(sc.thresholdDiffIDs),
		ThresholdDiffs:              len(sc.thresholdDiffIDs),
		QuietDormancyPreventedIDs:   sortedSetKeys(sc.quietIDs),
		QuietDormancyPreventedTotal: len(sc.quietIDs),
		ExplicitEndRetiredIDs:       sortedSetKeys(sc.endRetiredIDs),
		ExplicitEndRetiredAdded:     len(sc.endRetiredIDs),
		FutureStartKeptCandidateIDs: sortedSetKeys(sc.futureCandIDs),
		FutureStartKeptCandidate:    len(sc.futureCandIDs),
		ClassScopeDiffIDs:           sortedSetKeys(sc.classScopeIDs),
		ClassScopeDiffs:             len(sc.classScopeIDs),
		ClassScopeDiffSamples:       sc.classScopeSample,
	}
	if len(sc.quietByCatIDs) > 0 {
		snap.QuietDormancyPreventedByCategoryIDs = map[string][]string{}
		snap.QuietDormancyPreventedByCategory = map[string]int{}
		for cat, set := range sc.quietByCatIDs {
			ids := sortedSetKeys(set)
			snap.QuietDormancyPreventedByCategoryIDs[cat] = ids
			snap.QuietDormancyPreventedByCategory[cat] = len(ids)
		}
	}
	return snap
}

func reachCompareBucket(ra, rb string) string {
	ba := entry.IsBindingReach(ra)
	bb := entry.IsBindingReach(rb)
	same := strings.ToLower(strings.TrimSpace(ra)) == strings.ToLower(strings.TrimSpace(rb))
	switch {
	case (ba || bb) && same:
		return "binding_same"
	case ba || bb:
		return "binding_diff"
	case same:
		return "nonbinding_same"
	default:
		return "nonbinding_diff"
	}
}

// curateShadowRunCollector holds bounded per-run shadow telemetry for one
// Curator pass. Allocated on demand under shadow mode and deleted/freed as soon
// as the run flushes so process RSS never grows across runs.
type curateShadowRunCollector struct {
	runID                  string
	decisionsTotal         int
	decisionsDiff          int
	detailLinesWritten     int
	detailLinesDropped     int
	decisionPanics         int
	mergeCellCounts        map[string]int
	keepSeparateReasons    map[string]int
	reachCompareCounts     map[string]int
	scopeMergeDiffs        int
	leverageMergeDiffs     int
	groupSigs              map[string]map[string]struct{}
	groupSigTrackingCapped int
	weeklyAvoided          map[string]int
	seq                    uint64
}

func newCurateShadowRunCollector(runID string, seq uint64) *curateShadowRunCollector {
	return &curateShadowRunCollector{
		runID:               runID,
		mergeCellCounts:     map[string]int{},
		keepSeparateReasons: map[string]int{},
		reachCompareCounts:  map[string]int{},
		groupSigs:           map[string]map[string]struct{}{},
		weeklyAvoided:       map[string]int{},
		seq:                 seq,
	}
}

func (rc *curateShadowRunCollector) empty() bool {
	if rc == nil {
		return true
	}
	return rc.decisionsTotal == 0 && rc.decisionPanics == 0 && len(rc.weeklyAvoided) == 0
}

func (rc *curateShadowRunCollector) trackGroupSigs(grp string, sigs ...string) int {
	if rc == nil || grp == "" {
		return 0
	}
	set, exists := rc.groupSigs[grp]
	if !exists {
		if len(rc.groupSigs) >= maxShadowTrackedGroupsPerRun {
			rc.groupSigTrackingCapped++
			return 0
		}
		set = map[string]struct{}{}
		rc.groupSigs[grp] = set
	}
	for _, s := range sigs {
		if s == "" {
			continue
		}
		if _, ok := set[s]; ok {
			continue
		}
		if len(set) >= maxShadowSigsPerGroupPerRun {
			rc.groupSigTrackingCapped++
			continue
		}
		set[s] = struct{}{}
	}
	return len(set)
}

func (rc *curateShadowRunCollector) buildHistogramAndCappedUpper() (upper map[string]int, hist map[string]int) {
	if rc == nil || len(rc.groupSigs) == 0 {
		return nil, nil
	}
	hist = map[string]int{}
	var multiGroups []string
	for grp, set := range rc.groupSigs {
		n := len(set)
		if n <= 0 {
			continue
		}
		hist[fmt.Sprintf("%d", n)]++
		if n >= 2 {
			multiGroups = append(multiGroups, grp)
		}
	}
	if len(multiGroups) > 0 {
		sort.Strings(multiGroups)
		if len(multiGroups) > maxShadowDiffSamples {
			multiGroups = multiGroups[:maxShadowDiffSamples]
		}
		upper = make(map[string]int, len(multiGroups))
		for _, grp := range multiGroups {
			upper[grp] = len(rc.groupSigs[grp])
		}
	}
	return upper, hist
}

type shadowRunBudgetKey struct {
	curator *Curator
	runID   string
}

type shadowRunBudget struct {
	detailWritten int
	flushSeq      int
	seq           uint64
}

var (
	activeShadowRunMu        sync.Mutex
	activeShadowRuns         = map[*Curator]*curateShadowRunCollector{}
	activeShadowRunSeq       uint64
	activeShadowRunBudgets   = map[shadowRunBudgetKey]*shadowRunBudget{}
	activeShadowRunBudgetSeq uint64
	shadowRecordHookForTest  func()
	shadowCloneHookForTest   func()
)

// getOrCreateShadowRunBudgetLocked returns the per-(Curator, runID) detail-cap
// and flush-sequence budget under activeShadowRunMu, retaining at most
// maxShadowActiveRunCollectors recent runs so mid-run flushes never reset the
// per-run merge_diff line cap.
func getOrCreateShadowRunBudgetLocked(c *Curator, runID string) *shadowRunBudget {
	key := shadowRunBudgetKey{curator: c, runID: runID}
	if b, ok := activeShadowRunBudgets[key]; ok {
		activeShadowRunBudgetSeq++
		b.seq = activeShadowRunBudgetSeq
		return b
	}
	if len(activeShadowRunBudgets) >= maxShadowActiveRunCollectors {
		var oldestKey shadowRunBudgetKey
		var oldestSeq uint64
		first := true
		for k, v := range activeShadowRunBudgets {
			if first || v.seq < oldestSeq {
				oldestKey = k
				oldestSeq = v.seq
				first = false
			}
		}
		if !first {
			delete(activeShadowRunBudgets, oldestKey)
		}
	}
	activeShadowRunBudgetSeq++
	b := &shadowRunBudget{seq: activeShadowRunBudgetSeq}
	activeShadowRunBudgets[key] = b
	return b
}

func (c *Curator) nextShadowRunFlushSeq(runID string) int {
	activeShadowRunMu.Lock()
	defer activeShadowRunMu.Unlock()
	b := getOrCreateShadowRunBudgetLocked(c, runID)
	b.flushSeq++
	return b.flushSeq
}

func (c *Curator) getOrSwapShadowRunCollector(runID string) (cur, flushedPrev *curateShadowRunCollector, evictedCurator *Curator, evictedCol *curateShadowRunCollector) {
	activeShadowRunMu.Lock()
	defer activeShadowRunMu.Unlock()
	if existing, ok := activeShadowRuns[c]; ok {
		if runID == "" || existing.runID == "" || existing.runID == runID {
			if existing.runID == "" && runID != "" {
				existing.runID = runID
			}
			return existing, nil, nil, nil
		}
		flushedPrev = existing
		delete(activeShadowRuns, c)
	}
	if len(activeShadowRuns) >= maxShadowActiveRunCollectors {
		var oldestKey *Curator
		var oldestCol *curateShadowRunCollector
		for k, v := range activeShadowRuns {
			if oldestKey == nil || v.seq < oldestCol.seq {
				oldestKey = k
				oldestCol = v
			}
		}
		if oldestKey != nil {
			delete(activeShadowRuns, oldestKey)
			evictedCurator = oldestKey
			evictedCol = oldestCol
		}
	}
	activeShadowRunSeq++
	cur = newCurateShadowRunCollector(runID, activeShadowRunSeq)
	activeShadowRuns[c] = cur
	return cur, flushedPrev, evictedCurator, evictedCol
}

func flushEvictedShadowCollector(evictedCurator *Curator, evictedCol *curateShadowRunCollector) {
	if evictedCol == nil || evictedCol.empty() {
		return
	}
	defer func() { _ = recover() }()
	if evictedCol.decisionPanics > 0 {
		shadowEvictedPanicCount.Add(int64(evictedCol.decisionPanics))
		if evictedCurator != nil {
			evictedCurator.logf("curate: flushing evicted shadow collector (run=%s, panics=%d)", evictedCol.runID, evictedCol.decisionPanics)
		}
	}
	if evictedCurator != nil {
		evictedCurator.writeShadowRunSummarySnapshot(evictedCol.runID, evictedCol, nil)
	}
}

func (c *Curator) takeShadowRunCollector() *curateShadowRunCollector {
	activeShadowRunMu.Lock()
	defer activeShadowRunMu.Unlock()
	col := activeShadowRuns[c]
	delete(activeShadowRuns, c)
	return col
}

func (c *Curator) incrementShadowCollectorPanic(runID string) (evictedCurator *Curator, evictedCol *curateShadowRunCollector) {
	activeShadowRunMu.Lock()
	defer activeShadowRunMu.Unlock()
	col, ok := activeShadowRuns[c]
	if !ok {
		if len(activeShadowRuns) >= maxShadowActiveRunCollectors {
			var oldestKey *Curator
			var oldestCol *curateShadowRunCollector
			for k, v := range activeShadowRuns {
				if oldestKey == nil || v.seq < oldestCol.seq {
					oldestKey = k
					oldestCol = v
				}
			}
			if oldestKey != nil {
				delete(activeShadowRuns, oldestKey)
				evictedCurator = oldestKey
				evictedCol = oldestCol
			}
		}
		activeShadowRunSeq++
		col = newCurateShadowRunCollector(runID, activeShadowRunSeq)
		activeShadowRuns[c] = col
	}
	col.decisionPanics++
	return evictedCurator, evictedCol
}

func trackShadowGroupSigsLocked(col *curateShadowRunCollector, grp, s1, s2 string) int {
	activeShadowRunMu.Lock()
	defer activeShadowRunMu.Unlock()
	return col.trackGroupSigs(grp, s1, s2)
}

func (c *Curator) recordShadowMergeCountsLocked(col *curateShadowRunCollector, runID string, dec ApplicabilityMergeDecision, bucket string, scopeDiff, levDiff, decisionDiff bool) bool {
	activeShadowRunMu.Lock()
	defer activeShadowRunMu.Unlock()
	col.decisionsTotal++
	col.mergeCellCounts[string(dec.Cell)]++
	col.reachCompareCounts[bucket]++
	if !dec.Merge && dec.Reason != KeepSeparateNone {
		col.keepSeparateReasons[string(dec.Reason)]++
	}
	if scopeDiff {
		col.scopeMergeDiffs++
	}
	if levDiff {
		col.leverageMergeDiffs++
	}
	if !decisionDiff {
		return false
	}
	col.decisionsDiff++
	budgetRunID := runID
	if budgetRunID == "" && col != nil {
		budgetRunID = col.runID
	}
	budget := getOrCreateShadowRunBudgetLocked(c, budgetRunID)
	if budget.detailWritten < maxShadowDetailLinesPerRun {
		budget.detailWritten++
		col.detailLinesWritten++
		return true
	}
	col.detailLinesDropped++
	return false
}

func recordWeeklyAvoidedLocked(col *curateShadowRunCollector, action string, count int) {
	activeShadowRunMu.Lock()
	defer activeShadowRunMu.Unlock()
	col.weeklyAvoided[action] += count
}

func (c *Curator) recordShadowPanic(runID string, rec any) {
	defer func() { _ = recover() }()
	shadowDecisionPanicCount.Add(1)
	if c != nil {
		evictedCurator, evictedCol := c.incrementShadowCollectorPanic(runID)
		flushEvictedShadowCollector(evictedCurator, evictedCol)
		c.logf("curate: shadow evaluation/recording recovered panic: %v", rec)
	}
}

// cloneEntriesForShadow clones host and incoming before legacy mutation inside
// the shadow panic-recovery boundary so clone faults can never interrupt legacy
// Observe or Merge execution.
func (c *Curator) cloneEntriesForShadow(runID string, host, incoming *entry.Entry) (hostSnap, incomingSnap *entry.Entry, ok bool) {
	if c == nil || c.applicabilityMergeMode() != ApplicabilityMergeShadow {
		return nil, nil, false
	}
	defer func() {
		if r := recover(); r != nil {
			c.recordShadowPanic(runID, r)
			hostSnap, incomingSnap, ok = nil, nil, false
		}
	}()
	if shadowCloneHookForTest != nil {
		shadowCloneHookForTest()
	}
	if host != nil {
		hostSnap = host.Clone()
	}
	if incoming != nil {
		incomingSnap = incoming.Clone()
	}
	return hostSnap, incomingSnap, true
}

func (c *Curator) writeShadowRunSummarySnapshot(runID string, runCol *curateShadowRunCollector, settleCol *curateShadowSettleCollector) {
	if c == nil || c.applicabilityMergeMode() != ApplicabilityMergeShadow {
		return
	}
	hasSettle := settleCol != nil && !settleCol.empty()
	hasRun := runCol != nil && !runCol.empty()
	if !hasSettle && !hasRun {
		return
	}
	var snap CurateShadowSnapshot
	if hasSettle {
		snap = settleCol.snapshot(c.now())
	} else {
		snap = CurateShadowSnapshot{
			Timestamp: c.now().UTC().Format(time.RFC3339),
		}
	}
	snap.Kind = "run_summary"
	if runID != "" {
		snap.RunID = runID
	} else if runCol != nil && runCol.runID != "" {
		snap.RunID = runCol.runID
	}
	snap.FlushSeq = c.nextShadowRunFlushSeq(snap.RunID)
	panics := 0
	if runCol != nil {
		panics = runCol.decisionPanics
		snap.ShadowDecisionsTotal = runCol.decisionsTotal
		snap.ShadowDecisionsDiff = runCol.decisionsDiff
		snap.ShadowDetailLinesWritten = runCol.detailLinesWritten
		snap.ShadowDetailLinesDropped = runCol.detailLinesDropped
		snap.ShadowGroupTrackingCapped = runCol.groupSigTrackingCapped
		if len(runCol.mergeCellCounts) > 0 {
			snap.MergeCellCounts = runCol.mergeCellCounts
		}
		if len(runCol.keepSeparateReasons) > 0 {
			snap.KeepSeparateReasonCounts = runCol.keepSeparateReasons
		}
		if len(runCol.reachCompareCounts) > 0 {
			snap.ReachCompareCounts = runCol.reachCompareCounts
		}
		snap.ScopeMergeDiffs = runCol.scopeMergeDiffs
		snap.LeverageMergeDiffs = runCol.leverageMergeDiffs
		if len(runCol.weeklyAvoided) > 0 {
			snap.WeeklyMutationsAvoided = runCol.weeklyAvoided
		}
		snap.SameTextGroupSigUpperBound, snap.SameTextGroupSigUpperBoundHistogram = runCol.buildHistogramAndCappedUpper()
	}
	snap.ShadowDecisionPanics = &panics
	c.appendCurateShadowSnapshot(snap)
}

// FlushShadowRun finalizes and releases any active per-run shadow collector
// for c, writing shadow_decision_panic to run.Counts (when run is non-nil) and
// appending one bounded "run_summary" line (with per-run flush_seq) to
// applicability-merge-shadow-curate.jsonl.
func (c *Curator) FlushShadowRun(run *store.Run) {
	if c == nil || c.applicabilityMergeMode() != ApplicabilityMergeShadow {
		return
	}
	c.flushShadowRun(run, nil)
}

func (c *Curator) flushShadowRun(run *store.Run, settleCol *curateShadowSettleCollector) {
	runID := ""
	if run != nil {
		runID = run.ID
	}
	defer func() {
		if r := recover(); r != nil {
			c.recordShadowPanic(runID, r)
		}
	}()
	if c == nil || c.applicabilityMergeMode() != ApplicabilityMergeShadow {
		return
	}
	runCol := c.takeShadowRunCollector()
	panics := 0
	if runCol != nil {
		panics = runCol.decisionPanics
	}
	if run != nil {
		if run.Counts == nil {
			run.Counts = map[string]int{}
		}
		run.Counts["shadow_decision_panic"] += panics
	}
	c.writeShadowRunSummarySnapshot(runID, runCol, settleCol)
}

// evalAndRecordShadowMerge runs read-only applicability merge evaluation,
// signature tracking, and capped diff-line recording inside a single panic
// recovery boundary so shadow faults can never interrupt legacy Observe/Merge.
func (c *Curator) evalAndRecordShadowMerge(runID, targetID string, hostSnap, incomingSnap *entry.Entry, oldParty, newParty ScopeParty, withScopes bool, legacyScopes []entry.Scope, legacyLev *entry.Leverage) {
	if c == nil || c.applicabilityMergeMode() != ApplicabilityMergeShadow {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			c.recordShadowPanic(runID, r)
		}
	}()
	var st *store.State
	if c.St != nil {
		st = c.St.S
	}
	opts := ApplicabilityMergeOptions{State: st}
	dec := DecideApplicabilityMerge(hostSnap, incomingSnap, opts)

	var scopedLev *entry.Leverage
	probe := &entry.Entry{}
	if hostSnap != nil && hostSnap.Leverage != nil {
		lv := *hostSnap.Leverage
		probe.Leverage = &lv
	}
	if incomingSnap != nil {
		probe.MergeLeverageScoped(incomingSnap.Leverage)
	}
	scopedLev = probe.Leverage

	cmpScopes := legacyScopes
	if withScopes {
		if dec.Merge {
			cmpScopes = dec.MergedScopes
		} else {
			cmpScopes, _ = accumulateScopesScoped(oldParty, newParty)
		}
	}

	if shadowRecordHookForTest != nil {
		shadowRecordHookForTest()
	}

	col, prev, evictedCurator, evictedCol := c.getOrSwapShadowRunCollector(runID)
	if prev != nil {
		c.writeShadowRunSummarySnapshot(prev.runID, prev, nil)
	}
	flushEvictedShadowCollector(evictedCurator, evictedCol)

	var grp string
	var grpUpper int
	if hostSnap != nil && incomingSnap != nil {
		grp = SameTextGroupID(targetID)
		s1 := EntryDecisionSignature(hostSnap, opts)
		s2 := EntryDecisionSignature(incomingSnap, opts)
		grpUpper = trackShadowGroupSigsLocked(col, grp, s1, s2)
	}

	scopeDiff := !scopesEqual(legacyScopes, cmpScopes)
	lr, lh := "", ""
	if legacyLev != nil {
		lr, lh = legacyLev.Reach, legacyLev.Horizon
	}
	sr, sh := "", ""
	if scopedLev != nil {
		sr, sh = scopedLev.Reach, scopedLev.Horizon
	}
	levDiff := lr != sr || lh != sh
	decisionDiff := !dec.Merge || scopeDiff || levDiff
	bucket := reachCompareBucket(leverageReachOf(hostSnap), leverageReachOf(incomingSnap))

	writeDetail := c.recordShadowMergeCountsLocked(col, runID, dec, bucket, scopeDiff, levDiff, decisionDiff)
	if !writeDetail {
		return
	}
	snap := CurateShadowSnapshot{
		Kind:               "merge_diff",
		RunID:              runID,
		MergeCellCounts:    map[string]int{string(dec.Cell): 1},
		ReachCompareCounts: map[string]int{bucket: 1},
	}
	if !dec.Merge && dec.Reason != KeepSeparateNone {
		snap.KeepSeparateReasonCounts = map[string]int{string(dec.Reason): 1}
	}
	if scopeDiff {
		snap.ScopeMergeDiffIDs = []string{targetID}
		snap.ScopeMergeDiffs = 1
		snap.ScopeMergeSamples = []ScopeMergeDiffItem{{
			TargetID:     targetID,
			LegacyScopes: slices.Clone(legacyScopes),
			ScopedScopes: slices.Clone(cmpScopes),
		}}
	}
	if levDiff {
		snap.LeverageMergeDiffIDs = []string{targetID}
		snap.LeverageMergeDiffs = 1
		snap.LeverageMergeSamples = []LeverageDiffItem{{
			TargetID:      targetID,
			LegacyReach:   lr,
			LegacyHorizon: lh,
			ScopedReach:   sr,
			ScopedHorizon: sh,
		}}
	}
	if grp != "" && grpUpper > 0 {
		snap.SameTextGroupSigUpperBound = map[string]int{grp: grpUpper}
	}
	c.appendCurateShadowSnapshot(snap)
}

func (c *Curator) recordWeeklyShadowMutationAvoided(runID, action string, count int) {
	if c == nil || c.applicabilityMergeMode() != ApplicabilityMergeShadow || count <= 0 {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			c.recordShadowPanic(runID, r)
		}
	}()
	col, prev, evictedCurator, evictedCol := c.getOrSwapShadowRunCollector(runID)
	if prev != nil {
		c.writeShadowRunSummarySnapshot(prev.runID, prev, nil)
	}
	flushEvictedShadowCollector(evictedCurator, evictedCol)
	recordWeeklyAvoidedLocked(col, action, count)
}
