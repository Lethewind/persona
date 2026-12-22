package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// WeeklyCheckpointFile is the atomic checkpoint filename stored beside state.json.
const (
	WeeklyCheckpointFile    = "weekly-checkpoint.json"
	WeeklyCheckpointVersion = 1
	WeeklyTotalStages       = 12
)

// The 12 stages of the checkpointed RunWeekly state machine, plus the 3 sub-stages of S12.
const (
	StageS01ItemsAge          = "S01_items_age"
	StageS02Consolidate       = "S02_consolidate"
	StageS03MergeClasses      = "S03_merge_classes"
	StageS04LiftAbstracts     = "S04_lift_abstracts"
	StageS05ReviewImpact      = "S05_review_impact"
	StageS06ItemsConsolidate  = "S06_items_consolidate"
	StageS07GraphAge          = "S07_graph_age"
	StageS08Reconcile         = "S08_reconcile"
	StageS09HealthPropose     = "S09_health_propose"
	StageS10WeeklyPeople      = "S10_weekly_people"
	StageS11AutoApplyFinalize = "S11_auto_apply_finalize"
	StageS12SynthPostWeekly   = "S12_synth_post_weekly"

	// Sub-stages of S12_synth_post_weekly so crashes after S11 resume remaining post-weekly steps
	// without re-running S01–S11 or silently skipping portrait.Refresh.
	StageS12aSynth           = "S12a_synth"
	StageS12bLedgerMap       = "S12b_ledger_map"
	StageS12cPortraitRefresh = "S12c_portrait_refresh"
)

// WeeklyStages lists the 12 top-level stages in execution order.
var WeeklyStages = []string{
	StageS01ItemsAge,
	StageS02Consolidate,
	StageS03MergeClasses,
	StageS04LiftAbstracts,
	StageS05ReviewImpact,
	StageS06ItemsConsolidate,
	StageS07GraphAge,
	StageS08Reconcile,
	StageS09HealthPropose,
	StageS10WeeklyPeople,
	StageS11AutoApplyFinalize,
	StageS12SynthPostWeekly,
}

// WeeklyStageNumber returns the 1-based stage index (1..12) for any stage or S12 sub-stage.
func WeeklyStageNumber(stage string) int {
	switch stage {
	case StageS12aSynth, StageS12bLedgerMap, StageS12cPortraitRefresh:
		return 12
	}
	if i := slices.Index(WeeklyStages, stage); i >= 0 {
		return i + 1
	}
	return 0
}

// ErrBackgroundPaused is returned when pause_background becomes true during a background pass and the
// pass cleanly commits its checkpoint at a safe batch/stage boundary before yielding.
var ErrBackgroundPaused = errors.New("background curation paused")

// weeklyHookError distinguishes a test/diagnostic WeeklyHook abort from a recoverable model error.
type weeklyHookError struct{ err error }

func (e weeklyHookError) Error() string { return e.err.Error() }
func (e weeklyHookError) Unwrap() error { return e.err }

// weeklyCommitError distinguishes a state/checkpoint persistence failure from a recoverable model error.
type weeklyCommitError struct{ err error }

func (e weeklyCommitError) Error() string { return e.err.Error() }
func (e weeklyCommitError) Unwrap() error { return e.err }

// PostWeeklyHooks supplies S12b (ledger.Map) and S12c (model portrait.Refresh) callbacks executed inside
// RunWeekly's S12_synth_post_weekly stage under weekly-checkpoint.json protection.
type PostWeeklyHooks struct {
	LedgerMap       func(ctx context.Context, asOfDay string) error
	PortraitRefresh func(ctx context.Context, asOfDay string) error
}

// WeeklyStageCursor holds fine-grained batch/item completion cursors within long-running weekly stages.
type WeeklyStageCursor struct {
	MergeDoneGroups   []string `json:"merge_done_groups,omitempty"`
	ReviewDoneIDs     []string `json:"review_done_ids,omitempty"`
	PeopleDonePersons []string `json:"people_done_persons,omitempty"`
}

// WeeklyCheckpoint is the durable stage + batch execution checkpoint written atomically to $DIR/weekly-checkpoint.json.
type WeeklyCheckpoint struct {
	Version         int               `json:"version"`
	Week            string            `json:"week"`
	RunID           string            `json:"run_id"`
	StartedAt       string            `json:"started_at"`
	UpdatedAt       string            `json:"updated_at"`
	Stage           string            `json:"stage"`
	CompletedStages []string          `json:"completed_stages,omitempty"`
	StageCursor     WeeklyStageCursor `json:"stage_cursor"`
	Counts          map[string]int    `json:"counts,omitempty"`
	Notes           []string          `json:"notes,omitempty"`
	Findings        []Finding         `json:"findings,omitempty"`
	ModelCalls      int               `json:"model_calls,omitempty"`
	StateSavedAt    string            `json:"state_saved_at,omitempty"`
	Paused          bool              `json:"paused,omitempty"`
}

// HasCompleted reports whether stage (or S12 sub-stage) is recorded in CompletedStages.
func (cp *WeeklyCheckpoint) HasCompleted(stage string) bool {
	if cp == nil {
		return false
	}
	return slices.Contains(cp.CompletedStages, stage)
}

// MarkCompleted idempotently records stage in CompletedStages.
func (cp *WeeklyCheckpoint) MarkCompleted(stage string) {
	if cp == nil || stage == "" || cp.HasCompleted(stage) {
		return
	}
	cp.CompletedStages = append(cp.CompletedStages, stage)
}

// HasMergeGroup reports whether groupKey already completed in S03_merge_classes for this week.
func (cp *WeeklyCheckpoint) HasMergeGroup(groupKey string) bool {
	if cp == nil {
		return false
	}
	return slices.Contains(cp.StageCursor.MergeDoneGroups, groupKey)
}

// AddMergeGroup records groupKey in StageCursor.MergeDoneGroups idempotently.
func (cp *WeeklyCheckpoint) AddMergeGroup(groupKey string) {
	if cp == nil || groupKey == "" || cp.HasMergeGroup(groupKey) {
		return
	}
	cp.StageCursor.MergeDoneGroups = append(cp.StageCursor.MergeDoneGroups, groupKey)
}

// HasReviewID reports whether entryID already completed in S05_review_impact for this week.
func (cp *WeeklyCheckpoint) HasReviewID(entryID string) bool {
	if cp == nil {
		return false
	}
	return slices.Contains(cp.StageCursor.ReviewDoneIDs, entryID)
}

// AddReviewID records entryID in StageCursor.ReviewDoneIDs idempotently.
func (cp *WeeklyCheckpoint) AddReviewID(entryID string) {
	if cp == nil || entryID == "" || cp.HasReviewID(entryID) {
		return
	}
	cp.StageCursor.ReviewDoneIDs = append(cp.StageCursor.ReviewDoneIDs, entryID)
}

// HasPeoplePerson reports whether personKey already completed in S10_weekly_people for this week.
func (cp *WeeklyCheckpoint) HasPeoplePerson(personKey string) bool {
	if cp == nil {
		return false
	}
	return slices.Contains(cp.StageCursor.PeopleDonePersons, personKey)
}

// AddPeoplePerson records personKey in StageCursor.PeopleDonePersons idempotently.
func (cp *WeeklyCheckpoint) AddPeoplePerson(personKey string) {
	if cp == nil || personKey == "" || cp.HasPeoplePerson(personKey) {
		return
	}
	cp.StageCursor.PeopleDonePersons = append(cp.StageCursor.PeopleDonePersons, personKey)
}

// CompletedTopStages returns how many of the 12 top-level stages are complete.
func (cp *WeeklyCheckpoint) CompletedTopStages() int {
	if cp == nil {
		return 0
	}
	n := 0
	for _, st := range WeeklyStages {
		if cp.HasCompleted(st) {
			n++
		}
	}
	return n
}

// Clone returns a deep copy of cp safe for concurrent observers or test hooks.
func (cp *WeeklyCheckpoint) Clone() *WeeklyCheckpoint {
	if cp == nil {
		return nil
	}
	out := *cp
	out.CompletedStages = slices.Clone(cp.CompletedStages)
	out.StageCursor = WeeklyStageCursor{
		MergeDoneGroups:   slices.Clone(cp.StageCursor.MergeDoneGroups),
		ReviewDoneIDs:     slices.Clone(cp.StageCursor.ReviewDoneIDs),
		PeopleDonePersons: slices.Clone(cp.StageCursor.PeopleDonePersons),
	}
	out.Counts = maps.Clone(cp.Counts)
	out.Notes = slices.Clone(cp.Notes)
	out.Findings = slices.Clone(cp.Findings)
	return &out
}

// WeeklyCheckpointPath returns the full path to weekly-checkpoint.json in dir.
func WeeklyCheckpointPath(dir string) string {
	return filepath.Join(dir, WeeklyCheckpointFile)
}

// LoadWeeklyCheckpoint reads weekly-checkpoint.json from dir, returning (nil, nil) if absent or dir is empty.
func LoadWeeklyCheckpoint(dir string) (*WeeklyCheckpoint, error) {
	if dir == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(WeeklyCheckpointPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cp WeeklyCheckpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		return nil, err
	}
	if cp.Counts == nil {
		cp.Counts = map[string]int{}
	}
	return &cp, nil
}

// SaveWeeklyCheckpoint atomically writes cp to $DIR/weekly-checkpoint.json.
func SaveWeeklyCheckpoint(dir string, cp *WeeklyCheckpoint) error {
	if dir == "" || cp == nil {
		return nil
	}
	return store.WriteJSONAtomic(WeeklyCheckpointPath(dir), cp)
}

// RemoveWeeklyCheckpoint removes $DIR/weekly-checkpoint.json after S11 + S12 complete.
func RemoveWeeklyCheckpoint(dir string) error {
	if dir == "" {
		return nil
	}
	path := WeeklyCheckpointPath(dir)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_ = store.SyncDir(dir)
	return nil
}

// ArchiveExpiredWeeklyCheckpoint archives a stale checkpoint from an earlier ISO week under backups/ and removes it.
func ArchiveExpiredWeeklyCheckpoint(dir string, cp *WeeklyCheckpoint, now time.Time) error {
	if dir == "" || cp == nil {
		return nil
	}
	bakDir := filepath.Join(dir, "backups")
	if err := os.MkdirAll(bakDir, 0o700); err == nil {
		name := fmt.Sprintf("expired-weekly-checkpoint-%s-%s.json", cp.Week, now.UTC().Format("20060102T150405Z"))
		_ = store.WriteJSONAtomic(filepath.Join(bakDir, name), cp)
	}
	return RemoveWeeklyCheckpoint(dir)
}

// bufferedUsage implements model.Usage safely across concurrent lock-free model calls,
// flushing accumulated token records into Store.S.Usage only while c.St.Lock() is held.
type bufferedUsage struct {
	mu      sync.Mutex
	records []usageDelta
	// keepAll keeps every record also after Flush (all), so a daily pass that stops before its commit can note the
	// calls it paid for on the state read again from the disk (Replay).
	keepAll bool
	all     []usageDelta
}

type usageDelta struct {
	day, step             string
	in, out               int
	cacheRead, cacheWrite int
}

func (u *bufferedUsage) Record(day, step string, in, out int) {
	u.RecordCache(day, step, in, out, 0, 0)
}

func (u *bufferedUsage) RecordCache(day, step string, in, out, cacheRead, cacheWrite int) {
	u.mu.Lock()
	d := usageDelta{day: day, step: step, in: in, out: out, cacheRead: cacheRead, cacheWrite: cacheWrite}
	u.records = append(u.records, d)
	if u.keepAll {
		u.all = append(u.all, d)
	}
	u.mu.Unlock()
}

// Replay notes every record kept since the pass began (keepAll) on st, empties both lists and returns how many it
// noted. Caller MUST hold st.Lock().
func (u *bufferedUsage) Replay(st *store.Store) int {
	if u == nil || st == nil {
		return 0
	}
	u.mu.Lock()
	recs := u.all
	u.all, u.records = nil, nil
	u.mu.Unlock()
	for _, r := range recs {
		st.RecordCache(r.day, r.step, r.in, r.out, r.cacheRead, r.cacheWrite)
	}
	return len(recs)
}

// Flush drains accumulated usage deltas into st.S.Usage. Caller MUST hold st.Lock().
func (u *bufferedUsage) Flush(st *store.Store) {
	if u == nil || st == nil {
		return
	}
	u.mu.Lock()
	recs := u.records
	u.records = nil
	u.mu.Unlock()
	for _, r := range recs {
		st.RecordCache(r.day, r.step, r.in, r.out, r.cacheRead, r.cacheWrite)
	}
}
