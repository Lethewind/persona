package curate

// The daily pass's own checkpoint: a small per-day directory next to the state, never the state itself.
//
//	<dataDir>/checkpoints/daily-YYYY-MM-DD/
//	  meta.json                 atomic: stage, completed stages, unit counts, graceful stop, commit in progress
//	  stage1-triage.json        atomic: the triage replies, the digest request inputs, the stance units
//	  stage2-delta.jsonl        append+fsync: one line per digested unit (the answers stay in raw/)
//	  stage3-consolidate.jsonl  append+fsync: the consolidation replies
//	  stage4a-gather.json       atomic: what the signals gather read
//	  stage4a-signals.jsonl     append+fsync: the correction, issue and dig replies
//	  stage4a-signals-side.json atomic: signals.json as it was before the day (the staged copy's baseline)
//	  signals-staged/           the signals run's side ledger, promoted over signals.json after the commit
//	  stage4c-export.jsonl      append+fsync: the exit rewrite and emptiness replies
//	  stage6-stance.jsonl       append+fsync: the stance replies and the pass summary
//
// Beside the days' directories, checkpoints/usage.jsonl keeps what the passes' model calls used until a saved state
// holds it (usage_journal.go).
//
// Until Stage 5 commits, a daily pass writes nothing to state.json (nor to events.jsonl, items-v3.json, the Done
// index, the cold tier or the exits: the store's transaction, daily_txn.go): everything it changes stays in memory, and
// every model reply it receives is appended to the running stage's file before it is used. A pass stopped at any
// point (a shutdown, a crash) therefore restarts from the state it started from, builds the same requests, and is
// answered from the checkpoint without calling the model again: the already finished stages and batches cost no
// call, and what they write is written once, by the one commit. Replies are matched by a hash of the request and
// the number of times the pass made that same request, so a retry after an unreadable answer still sees the reply
// it saw the first time. The directory is removed once Stage 6 completes; directories older than a week go then.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/signals"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	// DailyCheckpointRoot is the directory under the data directory that holds the per-day checkpoints.
	DailyCheckpointRoot = "checkpoints"
	dailyStage1Sources  = "stage1-sources.json"
	// DailyCheckpointVersion is the on-disk format of meta.json and the stage files.
	DailyCheckpointVersion = 1
	// dailyCheckpointKeepDays bounds how long a completed day's checkpoint is kept.
	dailyCheckpointKeepDays = 7
	// DefaultUnfinishedDailyMaxAgeDays bounds which unfinished checkpoints the
	// scheduler automatically resumes. Retention warnings still account for all.
	DefaultUnfinishedDailyMaxAgeDays = 14
	// dailyUnfinishedMaxAgeDays keeps the internal default concise.
	dailyUnfinishedMaxAgeDays = DefaultUnfinishedDailyMaxAgeDays
	// Default limits for unfinished checkpoint directories. They never trigger
	// deletion on their own: crossing either bound only raises an explicit alert.
	DefaultUnfinishedCheckpointCountLimit = 7
	DefaultUnfinishedCheckpointBytesLimit = int64(128 << 20)
	unfinishedCheckpointWarnPercent       = 80
	// dailyDrainBudget is what a running pass needs to stop at a cancel: the in-flight call is abandoned, the
	// workers exit and the last records are already on disk, so only meta.json is written.
	dailyDrainBudget = 1500 * time.Millisecond
	// dailyMetaThrottle bounds how often unit progress rewrites meta.json between stage changes.
	dailyMetaThrottle = 5 * time.Second
)

// The daily stages a checkpoint records.
const (
	DailyStageS1 = "S1_read_triage"
	DailyStageS2 = "S2_digest"
	// DailyStageS2Replay is a display stage, not a completed stage: a resumed
	// pass is rebuilding the transaction from the raw answer cache.
	DailyStageS2Replay = "S2_replay"
	DailyStageS3       = "S3_consolidate"
	// DailyStageS3b marks settle_v2 done; it makes no model call.
	DailyStageS3b = "S3b_settle_v2"
	DailyStageS4a = "S4a_signals"
	DailyStageS4c = "S4c_exports"
	DailyStageS5  = "S5_commit"
	DailyStageS6  = "S6_stance"
)

// DailyStages lists the stages in execution order.
var DailyStages = []string{DailyStageS1, DailyStageS2, DailyStageS3, DailyStageS3b, DailyStageS4a, DailyStageS4c, DailyStageS5, DailyStageS6}

const (
	dailyMetaFile       = "meta.json"
	dailyStage1File     = "stage1-triage.json"
	dailyStage2File     = "stage2-delta.jsonl"
	dailyStage3File     = "stage3-consolidate.jsonl"
	dailyStage4aGather  = "stage4a-gather.json"
	dailyStage4aFile    = "stage4a-signals.jsonl"
	dailyStage4cFile    = "stage4c-export.jsonl"
	dailyStage6File     = "stage6-stance.jsonl"
	dailyStage4aSide    = "stage4a-signals-side.json"
	dailySignalsStaged  = "signals-staged"
	dailyStage4aFrame   = "stage4a-frame.json"
	dailyCheckpointPref = "daily-"
	dailyCacheTagFile   = "CACHEDIR.TAG"
	dailyCacheTagBody   = "Signature: 8a477f597d28d172789f06886806bc55\n" +
		"# This directory is a disposable daily-pass cache and can be excluded from backups.\n"
)

// dailyStageFiles maps a recording stage to the append-only file its replies go to. Stage 1 keeps its replies in
// stage1-triage.json, written at the end of the stage and on a graceful stop.
var dailyStageFiles = map[string]string{
	DailyStageS2:       dailyStage2File,
	DailyStageS2Replay: dailyStage2File,
	DailyStageS3:       dailyStage3File,
	DailyStageS3b:      dailyStage3File,
	DailyStageS4a:      dailyStage4aFile,
	DailyStageS4c:      dailyStage4cFile,
	DailyStageS6:       dailyStage6File,
}

// DailyCheckpointMeta is meta.json.
type DailyCheckpointMeta struct {
	Version         int      `json:"version"`
	Day             string   `json:"day"`
	RunID           string   `json:"run_id,omitempty"`
	PromptVer       string   `json:"prompt_ver"`
	Ruleset         string   `json:"ruleset"`
	Forced          bool     `json:"forced,omitempty"`
	Stage           string   `json:"stage,omitempty"`
	CompletedStages []string `json:"completed_stages,omitempty"`
	Done            int      `json:"done"`
	Total           int      `json:"total"`
	// StageDone/StageTotal mirror the monotonic Stage 2 high-water mark for
	// status readers that want the stage explicitly. ReplayedUnits is the number
	// of already-finished units observed during the current raw-cache rebuild.
	StageDone     int `json:"stage_done,omitempty"`
	StageTotal    int `json:"stage_total,omitempty"`
	ReplayedUnits int `json:"replayed_units,omitempty"`
	// Finished is set before a completed checkpoint directory is removed. A
	// directory left behind by a failed removal is therefore distinguishable
	// from an unfinished day and remains eligible for the normal age cleanup.
	Finished        bool                                 `json:"finished,omitempty"`
	Counts          map[string]int                       `json:"counts,omitempty"`
	Digest          *DailyDigestProgress                 `json:"digest,omitempty"`
	RecordingByKind map[string]*store.RecordingKindStats `json:"recording_by_kind,omitempty"`
	ActiveDayMarked bool                                 `json:"active_day_marked,omitempty"`
	// Running is true while a process is inside the pass; a graceful stop or the end of the pass clears it. PID is
	// that process: a probe that finds it gone reads the pass as stopped (a crash or a kill leaves Running set).
	Running bool `json:"running"`
	PID     int  `json:"pid,omitempty"`
	// Committing is true only while Stage 5 writes state.json: the one window a cutover should wait for.
	Committing   bool   `json:"committing,omitempty"`
	GracefulStop bool   `json:"graceful_stop,omitempty"`
	StopReason   string `json:"stop_reason,omitempty"`
	LastError    string `json:"last_error,omitempty"`
	Resumes      int    `json:"resumes,omitempty"`
	Replayed     int    `json:"replayed,omitempty"`
	Recorded     int    `json:"recorded,omitempty"`
	Started      string `json:"started,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
	// SideBaseline is the hash of the signals side ledger before the day's first Stage 4a ("absent": there was
	// none); every attempt's staged copy starts from it (stageSignalsSide).
	SideBaseline string `json:"side_baseline,omitempty"`
}

// DailyDigestProgress counts work in the last Stage 2 attempt. Saved parts are validated raw
// answers on disk. The checkpoint's Done field counts completed units.
type DailyDigestProgress struct {
	ModelAttempts int `json:"model_attempts"`
	VisitedUnits  int `json:"visited_units"`
	SavedParts    int `json:"saved_parts"`
	PendingParts  int `json:"pending_parts"`
}

func (cp *dailyCheckpoint) setDigestProgress(progress DailyDigestProgress) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.meta.Digest = &progress
	cp.metaDirty = true
}

// HasCompleted reports whether stage is recorded as completed.
func (m *DailyCheckpointMeta) HasCompleted(stage string) bool {
	return m != nil && slices.Contains(m.CompletedStages, stage)
}

// dailyCkptRecord is one line of a stage file.
type dailyCkptRecord struct {
	Seq   int64          `json:"seq"`
	Kind  string         `json:"kind"` // reply | unit | pass | usage
	Key   string         `json:"key,omitempty"`
	Step  string         `json:"step,omitempty"`
	Text  string         `json:"text,omitempty"`
	Model string         `json:"model,omitempty"`
	Unit  string         `json:"unit,omitempty"`
	Done  []string       `json:"done,omitempty"`
	Stats map[string]int `json:"stats,omitempty"`
	At    string         `json:"at,omitempty"`
	Usage *ckptUsage     `json:"usage,omitempty"` // kind usage (usage_journal.go)
}

// dailyStage1 is stage1-triage.json.
type dailyStage1 struct {
	Version  int    `json:"version"`
	Day      string `json:"day"`
	Complete bool   `json:"complete"`
	Units    int    `json:"units"`
	Admitted int    `json:"admitted"`
	Refused  int    `json:"refused_skipped,omitempty"`
	// StageLedger and RecordingLexicon are the digest requests' inputs taken from the state before Stage 2, kept so a
	// resumed pass builds byte-identical requests even if the state was written in between.
	StageLedger      *string `json:"stage_ledger,omitempty"`
	RecordingLexicon *string `json:"recording_lexicon,omitempty"`
	// UnitFrame is what the first read of the day read, without the words: a resumed pass keeps only that.
	UnitFrame *unitFrame `json:"unit_frame,omitempty"`
	// KBProjects is the project metadata snapshot resolved during Stage 1. The ordinary ledger cache update is
	// staged with the daily transaction, so an interrupted pass can lose it before Stage 5; keeping the compact
	// performance snapshot here lets the resume avoid another full project fan-out. It is not authoritative
	// project data and is discarded with the checkpoint after the pass.
	KBProjects *store.KBProjectsCache `json:"kb_projects,omitempty"`
	// StanceUnits is the capped stance slice taken after Stage 2, so Stage 6 can resume after the commit.
	StanceUnits    []stance.Unit     `json:"stance_units,omitempty"`
	StanceUnitsSet bool              `json:"stance_units_set,omitempty"`
	Replies        []dailyCkptRecord `json:"replies,omitempty"`
	At             string            `json:"at,omitempty"`
}

// unitFrame is what a pass's first read of the day read, without the words: each unit's last line number and, for a
// recording, its revision. A resumed pass reads the hub again and keeps exactly these units, each cut at that line,
// so its requests are the first ones; what came in meanwhile (a late message, a newly changed recording) waits for
// the next pass. A recording whose revision changed is read as it is now (its old words are not kept).
type unitFrame struct {
	Lines map[string]int    `json:"lines"`
	Revs  map[string]string `json:"revs,omitempty"`
}

func newUnitFrame(units []Unit) *unitFrame {
	f := &unitFrame{Lines: map[string]int{}}
	for _, u := range units {
		top := 0
		for _, l := range u.Lines {
			top = max(top, l.N)
		}
		f.Lines[u.Ref] = top
		if u.CurrRev != "" {
			if f.Revs == nil {
				f.Revs = map[string]string{}
			}
			f.Revs[u.Ref] = u.CurrRev
		}
	}
	return f
}

// apply keeps of units those f read, each cut at the line f read last; changed counts the recordings read again
// with another revision.
func (f *unitFrame) apply(units []Unit) (kept []Unit, dropped, changed int) {
	for _, u := range units {
		top, ok := f.Lines[u.Ref]
		if !ok {
			dropped++
			continue
		}
		if rev := f.Revs[u.Ref]; rev != "" && u.CurrRev != rev {
			changed++
		} else {
			u.Lines = slices.DeleteFunc(slices.Clone(u.Lines), func(l norm.Line) bool { return l.N > top })
		}
		kept = append(kept, u)
	}
	return kept, dropped, changed
}

// signalsFrame is what Stage 4a's first gather read (stage4a-frame.json), or nil.
func (cp *dailyCheckpoint) signalsFrame() *signals.Frame {
	if cp == nil {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(cp.dir, dailyStage4aFrame))
	if err != nil {
		return nil
	}
	var f signals.Frame
	if err := json.Unmarshal(b, &f); err != nil || f.Sessions == nil {
		cp.logf("daily %s checkpoint %s unreadable, the gather is read as it is: %v", cp.day, dailyStage4aFrame, err)
		return nil
	}
	return &f
}

// writeSignalsFrame keeps what Stage 4a's gather read, before its first call to the model.
func (cp *dailyCheckpoint) writeSignalsFrame(f *signals.Frame) {
	if cp == nil || f == nil {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.closed {
		return
	}
	if err := store.WriteJSONAtomic(filepath.Join(cp.dir, dailyStage4aFrame), f); err != nil {
		cp.logf("daily %s checkpoint %s not written: %v", cp.day, dailyStage4aFrame, err)
	}
}

type stage1SourceCache struct {
	cp            *dailyCheckpoint
	reused        int
	Day           string                     `json:"day"`
	Since         string                     `json:"since"`
	Until         string                     `json:"until"`
	PromptVersion string                     `json:"prompt_version"`
	Ruleset       string                     `json:"ruleset"`
	Sources       map[string]json.RawMessage `json:"sources"`
}

func (cp *dailyCheckpoint) openStage1Sources(since, until time.Time, promptVersion, ruleset string) *stage1SourceCache {
	if cp == nil {
		return nil
	}
	sc := &stage1SourceCache{
		cp:            cp,
		Day:           cp.day,
		Since:         since.UTC().Format(time.RFC3339),
		Until:         until.UTC().Format(time.RFC3339),
		PromptVersion: promptVersion,
		Ruleset:       ruleset,
		Sources:       map[string]json.RawMessage{},
	}
	path := filepath.Join(cp.dir, dailyStage1Sources)
	if b, err := os.ReadFile(path); err == nil {
		var got stage1SourceCache
		if json.Unmarshal(b, &got) == nil && got.Day == sc.Day && got.Since == sc.Since &&
			got.Until == sc.Until && got.PromptVersion == sc.PromptVersion && got.Ruleset == sc.Ruleset && got.Sources != nil {
			sc.Sources = got.Sources
		} else {
			_ = os.Remove(path)
		}
	}
	return sc
}

func (sc *stage1SourceCache) load(key string, dst any) bool {
	sc.cp.mu.Lock()
	defer sc.cp.mu.Unlock()
	if raw := sc.Sources[key]; len(raw) == 0 || json.Unmarshal(raw, dst) != nil {
		return false
	}
	sc.reused++
	return true
}

func (sc *stage1SourceCache) save(key string, val any) {
	raw, err := json.Marshal(val)
	if err != nil {
		return
	}
	sc.cp.mu.Lock()
	defer sc.cp.mu.Unlock()
	sc.Sources[key] = raw
	if !sc.cp.closed {
		_ = store.WriteJSONAtomic(filepath.Join(sc.cp.dir, dailyStage1Sources), sc)
	}
}

// dailyGather is stage4a-gather.json: what the signals gather read, for the status probe and the resume log.
type dailyGather struct {
	Version      int    `json:"version"`
	Day          string `json:"day"`
	Completed    bool   `json:"completed"`
	FoldBytes    int    `json:"fold_bytes"`
	SegmentBytes int    `json:"segment_bytes,omitempty"`
	UserMsgs     int    `json:"user_msgs"`
	Missing      int    `json:"missing,omitempty"`
	At           string `json:"at,omitempty"`
}

type dailyReply struct {
	text, model string
}

// dailyCheckpoint is one day's open checkpoint. Its methods are safe for concurrent use (prefetch workers record
// replies while the pass goes on).
type dailyCheckpoint struct {
	dir  string
	day  string
	now  func() time.Time
	logf func(string, ...any)

	mu               sync.Mutex
	meta             DailyCheckpointMeta
	stage            string
	replies          map[string]dailyReply
	occ              map[string]int
	seq              int64
	s1               dailyStage1
	s1Pending        []dailyCkptRecord
	lastMeta         time.Time
	metaDirty        bool
	resumed          bool
	prog             *passProgress
	priorStepReplies map[string]int
	priorStepMatched map[string]int
	priorCompleted   map[string]bool
	replayMisses     int
	failed           error // the first write error; the pass goes on without the checkpoint
	closed           bool  // finished or discarded: nothing is written any more
}

// DailyCheckpointDir is the directory of day's checkpoint under dataDir.
func DailyCheckpointDir(dataDir, day string) string {
	return filepath.Join(dataDir, DailyCheckpointRoot, dailyCheckpointPref+day)
}

// ensureDailyCheckpointCacheTag marks the checkpoint root as a cache for
// backup tools that implement the CACHEDIR.TAG convention. It never follows a
// symlink and is best-effort: checkpointing still works without the marker.
func ensureDailyCheckpointCacheTag(root string) {
	path := filepath.Join(root, dailyCacheTagFile)
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode().IsRegular() {
			return
		}
		return // do not follow or replace an untrusted non-regular entry
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(dailyCacheTagBody)
	_ = f.Sync()
	_ = f.Close()
}

// openDailyCheckpoint opens day's checkpoint, resuming one left by an earlier pass with the same prompt, ruleset and
// force flag, or starting a new one (a stale or unreadable directory is removed first). A directory that cannot be
// created returns an error; the caller then runs without a checkpoint, as before.
func openDailyCheckpoint(dataDir, day string, forced bool, now func() time.Time, logf func(string, ...any)) (*dailyCheckpoint, error) {
	if dataDir == "" || day == "" {
		return nil, errors.New("daily checkpoint: no data directory")
	}
	if now == nil {
		now = time.Now
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	cp := &dailyCheckpoint{dir: DailyCheckpointDir(dataDir, day), day: day, now: now, logf: logf,
		replies: map[string]dailyReply{}, occ: map[string]int{},
		priorStepReplies: map[string]int{}, priorStepMatched: map[string]int{}, priorCompleted: map[string]bool{}}
	if err := verifyCheckpointDirSafe(cp.dir); err != nil {
		return nil, err
	}
	meta, err := readDailyMeta(cp.dir)
	switch {
	case err == nil && meta.Version == DailyCheckpointVersion && meta.Day == day && meta.PromptVer == schema.DailyPrompt &&
		meta.Ruleset == schema.Ruleset && (meta.Forced == forced || meta.HasCompleted(DailyStageS5)):
		// A committed day (only its stance pass left) resumes whatever its force flag is now: the commit itself took
		// the forced day off the list.
		cp.meta = *meta
		cp.resumed = true
		for _, st := range meta.CompletedStages {
			cp.priorCompleted[st] = true
		}
		if err := cp.load(); err != nil {
			logf("daily %s checkpoint unreadable, starting over: %v", day, err)
			if rerr := os.RemoveAll(cp.dir); rerr != nil {
				return nil, rerr
			}
			cp.reset(forced)
		}
	case err == nil || !errors.Is(err, os.ErrNotExist):
		// Another prompt, ruleset, force flag or an unreadable meta.json: what is there answers other requests.
		if err != nil {
			logf("daily %s checkpoint meta unreadable, starting over: %v", day, err)
		} else {
			logf("daily %s checkpoint from %s/%s (forced=%t) does not match the current run, starting over", day, meta.PromptVer, meta.Ruleset, meta.Forced)
		}
		if rerr := os.RemoveAll(cp.dir); rerr != nil {
			return nil, rerr
		}
		cp.reset(forced)
	default:
		cp.reset(forced)
	}
	if err := ensureRealPrivateDir(cp.dir); err != nil {
		return nil, err
	}
	ensureDailyCheckpointCacheTag(filepath.Dir(cp.dir))
	if !cp.resumed {
		// A fresh or reset checkpoint must never inherit an orphan refusal-retry snapshot.
		cp.removeStage1RefusalRetrySnapshot()
	}
	if cp.resumed {
		cp.meta.Resumes++
		cp.meta.GracefulStop = false
		cp.meta.StopReason = ""
		logf("daily %s resumes from its checkpoint: completed=%v replies=%d units=%d", day, cp.meta.CompletedStages, len(cp.replies), cp.meta.Done)
	}
	cp.meta.Running = true
	cp.meta.PID = os.Getpid()
	cp.meta.Committing = false
	cp.mu.Lock()
	err = cp.writeMetaLocked()
	cp.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return cp, nil
}

func (cp *dailyCheckpoint) reset(forced bool) {
	cp.meta = DailyCheckpointMeta{Version: DailyCheckpointVersion, Day: cp.day, PromptVer: schema.DailyPrompt,
		Ruleset: schema.Ruleset, Forced: forced, Started: cp.now().UTC().Format(time.RFC3339)}
	cp.resumed = false
	cp.replies = map[string]dailyReply{}
	cp.priorStepReplies = map[string]int{}
	cp.priorStepMatched = map[string]int{}
	cp.priorCompleted = map[string]bool{}
	cp.replayMisses = 0
	cp.metaDirty = false
	cp.s1 = dailyStage1{}
	cp.s1Pending = nil
	cp.seq = 0
}

// load reads the stage files of a resumed checkpoint, repairing a torn last line of each.
func (cp *dailyCheckpoint) load() error {
	if b, err := os.ReadFile(filepath.Join(cp.dir, dailyStage1File)); err == nil {
		var s1 dailyStage1
		if err := json.Unmarshal(b, &s1); err != nil {
			return fmt.Errorf("%s: %w", dailyStage1File, err)
		}
		if s1.Day == cp.day {
			cp.s1 = s1
			for _, r := range s1.Replies {
				cp.addReplyLocked(r)
			}
			cp.s1Pending = slices.Clone(s1.Replies)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	files := []string{dailyStage2File, dailyStage3File, dailyStage4aFile, dailyStage4cFile, dailyStage6File}
	for _, f := range files {
		n, rep, err := readDailyJSONLReport(filepath.Join(cp.dir, f), func(r dailyCkptRecord) {
			if r.Seq > cp.seq {
				cp.seq = r.Seq
			}
			cp.addReplyLocked(r)
		})
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		if rep.skipped > 0 {
			cp.logf("daily %s checkpoint %s: %d unreadable line(s) in the middle skipped, %d record(s) kept", cp.day, f, rep.skipped, n)
		}
		if rep.cut > 0 {
			cp.logf("daily %s checkpoint %s: torn last line cut at offset %d (%d byte(s)), %d record(s) kept", cp.day, f, rep.at, rep.cut, n)
		}
	}
	return nil
}

func (cp *dailyCheckpoint) addReplyLocked(r dailyCkptRecord) {
	if r.Kind == "reply" && r.Key != "" {
		if _, exists := cp.replies[r.Key]; !exists && r.Step != "" {
			cp.priorStepReplies[r.Step]++
		}
		cp.replies[r.Key] = dailyReply{text: r.Text, model: r.Model}
	}
}

func readDailyMeta(dir string) (*DailyCheckpointMeta, error) {
	b, err := os.ReadFile(filepath.Join(dir, dailyMetaFile))
	if err != nil {
		return nil, err
	}
	var m DailyCheckpointMeta
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// readDailyJSONL reads a stage file record by record. A last line that is cut short or is not valid JSON (an append
// a crash interrupted) is cut off the file at the end of the last complete record, which every reader keeps. It
// returns the number of complete records and whether the file was repaired.
func readDailyJSONL(path string, fn func(dailyCkptRecord)) (int, bool, error) {
	n, rep, err := readDailyJSONLReport(path, fn)
	return n, rep.cut > 0, err
}

// jsonlRepair is what readDailyJSONLReport found wrong in a checkpoint file: a torn or unreadable last line is cut
// (cut bytes from offset at), an unreadable line in the middle is skipped and kept (skipped).
type jsonlRepair struct {
	at, cut int64
	skipped int
}

func readDailyJSONLReport(path string, fn func(dailyCkptRecord)) (int, jsonlRepair, error) {
	var rep jsonlRepair
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, rep, nil
		}
		return 0, rep, err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 64*1024)
	var off int64
	n := 0
	badAt := int64(-1) // the start of an unreadable line not known yet to be the last one
	for {
		line, rerr := br.ReadBytes('\n')
		if len(line) > 0 {
			if badAt >= 0 {
				rep.skipped++ // the unreadable line was not the last: skipped, not a torn tail
				badAt = -1
			}
			complete := line[len(line)-1] == '\n'
			var r dailyCkptRecord
			if complete && json.Unmarshal(bytes.TrimSpace(line), &r) == nil {
				fn(r)
				n++
			} else {
				badAt = off
			}
			off += int64(len(line))
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return n, rep, rerr
		}
	}
	if badAt < 0 {
		return n, rep, nil
	}
	rep.at, rep.cut = badAt, off-badAt
	if err := f.Truncate(badAt); err != nil {
		return n, rep, err
	}
	if err := f.Sync(); err != nil {
		return n, rep, err
	}
	return n, rep, nil
}

// requestHash identifies a model request by everything that shapes the answer (not the cache hint or the timeout).
func requestHash(r model.Request) string {
	b, _ := json.Marshal(struct {
		Step         string            `json:"step"`
		Tier         model.Tier        `json:"tier"`
		System       string            `json:"system"`
		User         string            `json:"user"`
		MaxTokens    int               `json:"max_tokens"`
		Schema       json.RawMessage   `json:"schema,omitempty"`
		Models       []string          `json:"models,omitempty"`
		StrictModels bool              `json:"strict_models,omitempty"`
		Effort       string            `json:"effort,omitempty"`
		Efforts      map[string]string `json:"efforts,omitempty"`
	}{r.Step, r.Tier, r.System, r.User, r.MaxTokens, r.Schema, r.Models, r.StrictModels, r.Effort, r.Efforts})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// replyKey returns the request's key for this occurrence of it in the pass.
// releaseKey gives back the occurrence number replyKey took for a call that failed, unless a later occurrence of the
// same request was numbered meanwhile.
func (cp *dailyCheckpoint) releaseKey(key string) {
	h, num, ok := strings.Cut(key, "#")
	if !ok {
		return
	}
	n, err := strconv.Atoi(num)
	if err != nil {
		return
	}
	cp.mu.Lock()
	if cp.occ[h] == n {
		cp.occ[h] = n - 1
	}
	cp.mu.Unlock()
}

func (cp *dailyCheckpoint) replyKey(r model.Request) string {
	h := requestHash(r)
	cp.mu.Lock()
	cp.occ[h]++
	n := cp.occ[h]
	cp.mu.Unlock()
	return h + "#" + strconv.Itoa(n)
}

func (cp *dailyCheckpoint) setProgress(p *passProgress) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	cp.prog = p
	cp.mu.Unlock()
}

func (cp *dailyCheckpoint) priorRepliesForStep(step string) int {
	if cp == nil {
		return 0
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.priorStepReplies[step]
}

func (cp *dailyCheckpoint) replayStats() (replayed, recorded, misses int) {
	if cp == nil {
		return 0, 0, 0
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.meta.Replayed, cp.meta.Recorded, cp.replayMisses
}

// flushMetaIfDirty writes meta.json only when checkpoint-persisted counters
// genuinely changed since the last write.
func (cp *dailyCheckpoint) flushMetaIfDirty() {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if !cp.metaDirty || cp.closed {
		return
	}
	cp.saveMetaLocked()
}

func (cp *dailyCheckpoint) lookup(key string) (dailyReply, bool) {
	return cp.lookupForStep(key, "")
}

func (cp *dailyCheckpoint) lookupForStep(key, step string) (dailyReply, bool) {
	cp.mu.Lock()
	r, ok := cp.replies[key]
	prog := cp.prog
	var missed bool
	var missCount int
	var stage string
	if ok {
		cp.meta.Replayed++
		cp.metaDirty = true
		if step != "" {
			cp.priorStepMatched[step]++
		}
		if time.Since(cp.lastMeta) >= dailyMetaThrottle {
			cp.saveMetaLocked()
		}
	} else if cp.resumed && step != "" && cp.priorStepReplies[step] > 0 &&
		(cp.priorCompleted[cp.stage] || cp.priorStepMatched[step] < cp.priorStepReplies[step]) {
		cp.replayMisses++
		missed = true
		missCount = cp.replayMisses
		stage = cp.stage
	}
	cp.mu.Unlock()

	if ok {
		if prog != nil {
			prog.NoteReplayed(1)
		}
	} else if missed {
		cp.logf("daily %s replay key miss: stage=%s step=%s misses=%d", cp.day, stage, step, missCount)
		if prog != nil {
			prog.NoteReplayMiss()
		}
	}
	return r, ok
}

// recordReply keeps a reply before the pass uses it: in the running stage's file, or with Stage 1's replies.
func (cp *dailyCheckpoint) recordReply(key, step string, resp model.Response) {
	cp.mu.Lock()
	rec := dailyCkptRecord{Kind: "reply", Key: key, Step: step, Text: resp.Text, Model: resp.Model, At: cp.now().UTC().Format(time.RFC3339)}
	cp.replies[key] = dailyReply{text: resp.Text, model: resp.Model}
	cp.meta.Recorded++
	cp.metaDirty = true
	prog := cp.prog
	if cp.stage == "" || cp.stage == DailyStageS1 {
		cp.s1Pending = append(cp.s1Pending, rec)
	} else {
		cp.appendLocked(cp.stage, rec)
	}
	if time.Since(cp.lastMeta) >= dailyMetaThrottle {
		cp.saveMetaLocked()
	}
	cp.mu.Unlock()
	if prog != nil {
		prog.NoteRecorded(1)
	}
}

// appendLocked appends one record to stage's file and syncs it.
func (cp *dailyCheckpoint) appendLocked(stage string, rec dailyCkptRecord) {
	name := dailyStageFiles[stage]
	if name == "" || cp.failed != nil || cp.closed {
		return
	}
	cp.seq++
	rec.Seq = cp.seq
	b, err := json.Marshal(rec)
	if err == nil {
		b = append(b, '\n')
		err = appendSync(filepath.Join(cp.dir, name), b)
	}
	if err != nil {
		cp.failed = err
		cp.logf("daily %s checkpoint %s not written, the pass goes on without it: %v", cp.day, name, err)
	}
}

func appendSync(path string, b []byte) error {
	_, statErr := os.Stat(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if errors.Is(statErr, os.ErrNotExist) {
		defer func() { _ = syncDir(filepath.Dir(path)) }() // the file's first create survives a crash
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func (cp *dailyCheckpoint) writeMetaLocked() error {
	cp.meta.UpdatedAt = cp.now().UTC().Format(time.RFC3339Nano)
	cp.lastMeta = time.Now()
	err := store.WriteJSONAtomic(filepath.Join(cp.dir, dailyMetaFile), &cp.meta)
	if err == nil {
		cp.metaDirty = false
	}
	return err
}

func (cp *dailyCheckpoint) saveMetaLocked() {
	if cp.closed {
		return
	}
	if err := cp.writeMetaLocked(); err != nil {
		cp.logf("daily %s checkpoint meta not written: %v", cp.day, err)
	}
}

// begin sets the stage the next replies are recorded for.
func (cp *dailyCheckpoint) begin(stage string) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	cp.stage = stage
	cp.meta.Stage = stage
	if stage == DailyStageS2 || stage == DailyStageS2Replay {
		cp.meta.ReplayedUnits = 0
	}
	cp.saveMetaLocked()
	prog := cp.prog
	cp.mu.Unlock()
	if prog != nil {
		prog.EnterStage(stage)
	}
}

// complete records stage as done.
func (cp *dailyCheckpoint) complete(stage string) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if !slices.Contains(cp.meta.CompletedStages, stage) {
		cp.meta.CompletedStages = append(cp.meta.CompletedStages, stage)
	}
	cp.saveMetaLocked()
}

func (cp *dailyCheckpoint) hasCompleted(stage string) bool {
	if cp == nil {
		return false
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.meta.HasCompleted(stage)
}

// setRecordingByKind snapshots per-kind recording metrics onto checkpoint metadata so
// read-only probes (daily-status) can inspect day vs meeting counts during and after a pass.
func (cp *dailyCheckpoint) setRecordingByKind(stats map[string]*store.RecordingKindStats) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	cp.meta.RecordingByKind = store.CloneRecordingByKind(stats)
	cp.mu.Unlock()
}

// setRunID keeps the run's id; a resumed pass keeps the first id so its reports line up.
func (cp *dailyCheckpoint) setRunID(id string) string {
	if cp == nil {
		return id
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.meta.RunID == "" {
		cp.meta.RunID = id
		cp.saveMetaLocked()
	}
	return cp.meta.RunID
}

// progress records Stage 2's unit counts. Both values are high-water marks: a
// resumed pass rebuilding the raw answer cache must never make the displayed
// progress fall backwards.
func (cp *dailyCheckpoint) progress(done, total int) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	prevDone, prevTotal := cp.meta.Done, cp.meta.Total
	if done < prevDone {
		done = prevDone
	}
	if total < prevTotal {
		total = prevTotal
	}
	if done != prevDone || total != prevTotal {
		cp.meta.Done, cp.meta.Total = done, total
		cp.meta.StageDone, cp.meta.StageTotal = done, total
		cp.metaDirty = true
	}
	firstAtEnd := done == total && (done != prevDone || total != prevTotal)
	if cp.metaDirty && (time.Since(cp.lastMeta) >= dailyMetaThrottle || firstAtEnd) {
		cp.saveMetaLocked()
	}
}

// s2HighWater returns the durable Stage 2 progress high-water mark.
func (cp *dailyCheckpoint) s2HighWater() (done, total int) {
	if cp == nil {
		return 0, 0
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.meta.Done, cp.meta.Total
}

// noteReplayedUnits records how many already-finished units the current resume
// has rebuilt. It is informational and is persisted with the next progress write.
func (cp *dailyCheckpoint) noteReplayedUnits(n int) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	if n > cp.meta.ReplayedUnits {
		cp.meta.ReplayedUnits = n
		cp.metaDirty = true
	}
	cp.mu.Unlock()
}

// beginS2Replay marks the raw-cache rebuild phase without adding a completed
// stage or changing the durable done/total high-water marks.
func (cp *dailyCheckpoint) beginS2Replay() {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	cp.stage = DailyStageS2Replay
	cp.meta.Stage = DailyStageS2Replay
	cp.meta.ReplayedUnits = 0
	cp.saveMetaLocked()
	prog := cp.prog
	cp.mu.Unlock()
	if prog != nil {
		prog.EnterStage(DailyStageS2Replay)
	}
}

// unitDone appends Stage 2's record of a finished unit.
func (cp *dailyCheckpoint) unitDone(ref string, doneKeys []string) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.appendLocked(DailyStageS2, dailyCkptRecord{Kind: "unit", Unit: ref, Done: doneKeys, At: cp.now().UTC().Format(time.RFC3339)})
}

// passSummary appends a stage's summary line (Stage 6's report, Stage 4a's counts).
func (cp *dailyCheckpoint) passSummary(stage string, stats map[string]int) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.appendLocked(stage, dailyCkptRecord{Kind: "pass", Stats: stats, At: cp.now().UTC().Format(time.RFC3339)})
}

// stage1 returns what Stage 1 kept for a resumed pass (zero value when nothing was kept).
func (cp *dailyCheckpoint) stage1() dailyStage1 {
	if cp == nil {
		return dailyStage1{}
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.s1
}

// writeStage1 rewrites stage1-triage.json with the triage replies so far and update applied.
func (cp *dailyCheckpoint) writeStage1(complete bool, update func(*dailyStage1)) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.writeStage1Locked(complete, update)
}

func (cp *dailyCheckpoint) writeStage1Locked(complete bool, update func(*dailyStage1)) {
	if cp.closed {
		return
	}
	cp.s1.Version = DailyCheckpointVersion
	cp.s1.Day = cp.day
	if complete {
		cp.s1.Complete = true
	}
	if update != nil {
		update(&cp.s1)
	}
	cp.s1.Replies = slices.Clone(cp.s1Pending)
	cp.s1.At = cp.now().UTC().Format(time.RFC3339)
	if err := store.WriteJSONAtomic(filepath.Join(cp.dir, dailyStage1File), &cp.s1); err != nil {
		cp.logf("daily %s checkpoint %s not written: %v", cp.day, dailyStage1File, err)
	}
}

// writeGather keeps what the signals gather read.
func (cp *dailyCheckpoint) writeGather(g dailyGather) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.closed {
		return
	}
	g.Version, g.Day, g.At = DailyCheckpointVersion, cp.day, cp.now().UTC().Format(time.RFC3339)
	if err := store.WriteJSONAtomic(filepath.Join(cp.dir, dailyStage4aGather), &g); err != nil {
		cp.logf("daily %s checkpoint %s not written: %v", cp.day, dailyStage4aGather, err)
	}
}

// setCommitting marks the Stage 5 write window, the one moment a cutover should wait for.
func (cp *dailyCheckpoint) setCommitting(on bool) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.meta.Committing = on
	cp.saveMetaLocked()
}

func (cp *dailyCheckpoint) markActiveDay() {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.meta.ActiveDayMarked = true
}

// stop records why the pass ended before completing. A cancel is a graceful stop: what was answered is on disk, the
// next pass resumes from it and no failure is counted.
func (cp *dailyCheckpoint) stop(graceful bool, reason string) {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if !cp.meta.HasCompleted(DailyStageS1) && len(cp.s1Pending) > 0 {
		cp.writeStage1Locked(false, nil)
	}
	cp.meta.Running = false
	cp.meta.Committing = false
	cp.meta.GracefulStop = graceful
	if graceful {
		cp.meta.StopReason = reason
		cp.meta.LastError = ""
	} else {
		cp.meta.StopReason = ""
		cp.meta.LastError = reason
	}
	cp.saveMetaLocked()
}

// finish removes the completed day's checkpoint and the completed ones abandoned more than a week ago.
func (cp *dailyCheckpoint) finish() {
	if cp == nil {
		return
	}
	cp.mu.Lock()
	if err := verifyCheckpointDirSafe(cp.dir); err != nil {
		cp.closed = true
		cp.logf("daily %s checkpoint skipped removal: directory is not safe", cp.day)
		cp.mu.Unlock()
		return
	}
	cp.meta.Finished = true
	_ = cp.writeMetaLocked()
	// The frozen read material is removed before the directory itself so a
	// failure to remove the directory still does not retain it.
	cp.removeStage1Snapshot()
	cp.removeStage1RefusalRetrySnapshot()
	cp.closed = true
	if err := os.RemoveAll(cp.dir); err != nil {
		// Do not log the directory path or filesystem error here.
		cp.logf("daily %s checkpoint not removed", cp.day)
	}
	root := filepath.Dir(cp.dir)
	pruneDailyCheckpoints(root, cp.now(), cp.logf)
	_ = os.Remove(root) // only when no other day's checkpoint is left
	cp.mu.Unlock()
}

func (cp *dailyCheckpoint) removeStage1Sources() {
	if cp == nil {
		return
	}
	if err := verifyCheckpointDirSafe(cp.dir); err != nil {
		return
	}
	_ = os.Remove(filepath.Join(cp.dir, dailyStage1Sources))
}

// signalsSideFile is the signals package's side ledger in the data directory.
const signalsSideFile = "signals.json"

const sideAbsent = "absent"

// The signals run writes its side ledger (signals.json) whether or not the stage completes, while the state it
// belongs with is written only at the commit. With a checkpoint the run works on a staged copy in the checkpoint:
// the first attempt keeps the file as it was before the day (stage4a-signals-side.json, its hash in SideBaseline),
// every attempt starts its staged copy from that baseline, and the staged copy replaces signals.json only after the
// commit (promoteSignalsSide), once. signals.json itself is never one stage ahead of state.json, and a crash at any
// point leaves either the old file (and the staged copy for the resume to promote) or the promoted one.

// stageSignalsSide prepares the staged copy for an attempt of Stage 4a and returns its directory.
func (cp *dailyCheckpoint) stageSignalsSide(dataDir string) (string, bool) {
	if cp == nil || dataDir == "" {
		return "", false
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.closed {
		return "", false
	}
	base := filepath.Join(cp.dir, dailyStage4aSide)
	if cp.meta.SideBaseline == "" {
		cur, curHash, err := readSideHash(filepath.Join(dataDir, signalsSideFile))
		if err != nil {
			cp.logf("daily %s signals side ledger not read: %v", cp.day, err)
			return "", false
		}
		if curHash != sideAbsent {
			if err := writeFileSync(base, cur); err != nil {
				cp.logf("daily %s checkpoint %s not written: %v", cp.day, dailyStage4aSide, err)
				return "", false
			}
		}
		cp.meta.SideBaseline = curHash
		cp.saveMetaLocked()
	}
	dir := filepath.Join(cp.dir, dailySignalsStaged)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		cp.logf("daily %s signals staging not made: %v", cp.day, err)
		return "", false
	}
	_ = syncDir(cp.dir)
	staged := filepath.Join(dir, signalsSideFile)
	var err error
	if cp.meta.SideBaseline == sideAbsent {
		if err = os.Remove(staged); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	} else {
		var b []byte
		var h string
		if b, h, err = readSideHash(base); err == nil && h != cp.meta.SideBaseline {
			err = fmt.Errorf("%s does not match its recorded hash", dailyStage4aSide)
		}
		if err == nil {
			err = writeFileSync(staged, b)
		}
	}
	if err != nil {
		cp.logf("daily %s signals staging not reset: %v", cp.day, err)
		return "", false
	}
	return dir, true
}

// promoteSignalsSide puts the staged side ledger over signals.json (keeping the user's own words added to the live
// file meanwhile) and drops the staged copy. It runs right after the commit and again on a resume after it; with
// nothing staged it does nothing.
func (cp *dailyCheckpoint) promoteSignalsSide(dataDir string) {
	if cp == nil || dataDir == "" {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	dir := filepath.Join(cp.dir, dailySignalsStaged)
	staged, err := os.ReadFile(filepath.Join(dir, signalsSideFile))
	if errors.Is(err, os.ErrNotExist) {
		_ = os.RemoveAll(dir)
		return
	}
	if err == nil {
		live := filepath.Join(dataDir, signalsSideFile)
		if cur, rerr := os.ReadFile(live); rerr == nil {
			staged, err = mergeSideWords(staged, cur)
		}
		if err == nil {
			err = writeFileSync(live, staged)
		}
	}
	if err != nil {
		cp.logf("daily %s signals side ledger not promoted: %v", cp.day, err)
		return
	}
	_ = os.RemoveAll(dir)
	cp.logf("daily %s signals side ledger promoted after the commit", cp.day)
}

// mergeSideWords adds to the staged side ledger the user's own words (the "words" field) that the live file has and
// the staged one does not: the page may add a word while the day runs. Every other field is the staged one's.
func mergeSideWords(staged, live []byte) ([]byte, error) {
	var st map[string]json.RawMessage
	if err := json.Unmarshal(staged, &st); err != nil {
		return nil, err
	}
	var lv struct {
		Words map[string][]string `json:"words"`
	}
	if json.Unmarshal(live, &lv) != nil || len(lv.Words) == 0 {
		return staged, nil
	}
	words := map[string][]string{}
	if raw, ok := st["words"]; ok {
		if err := json.Unmarshal(raw, &words); err != nil {
			return nil, err
		}
	}
	changed := false
	for sig, ws := range lv.Words {
		for _, w := range ws {
			if !slices.Contains(words[sig], w) {
				words[sig] = append(words[sig], w)
				changed = true
			}
		}
	}
	if !changed {
		return staged, nil
	}
	raw, err := json.Marshal(words)
	if err != nil {
		return nil, err
	}
	st["words"] = raw
	return json.MarshalIndent(st, "", " ")
}

func readSideHash(path string) ([]byte, string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, sideAbsent, nil
	}
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:]), nil
}

// writeFileSync replaces path with b through a synced temporary file.
func writeFileSync(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path)) // the rename itself survives a crash
}

// syncDir fsyncs a directory so a rename or a first create in it is durable.
func syncDir(dir string) error { return store.SyncDir(dir) }

func pruneDailyCheckpoints(root string, now time.Time, logf func(string, ...any)) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	ents, err := os.ReadDir(root)
	if err != nil {
		return
	}
	cut := now.AddDate(0, 0, -dailyCheckpointKeepDays).Format("2006-01-02")
	for _, e := range ents {
		day, ok := strings.CutPrefix(e.Name(), dailyCheckpointPref)
		if !ok || !e.IsDir() || !validCheckpointDay(day) || day >= cut {
			continue
		}
		dir := filepath.Join(root, e.Name())
		m, merr := readDailyMeta(dir)
		if merr != nil || m == nil || !m.Finished {
			// Age alone never removes an unfinished or unreadable checkpoint.
			// The scheduler may still resume it, and the explicit limits report
			// asks the user or operator to decide when it is truly abandoned.
			logf("WARN daily checkpoint %s is older than %d days and unfinished; retained", day, dailyCheckpointKeepDays)
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			logf("daily checkpoint %s not removed: %v", e.Name(), err)
		}
	}
	report := assessUnfinishedCheckpointRoot(root, now, DefaultUnfinishedCheckpointCountLimit, DefaultUnfinishedCheckpointBytesLimit)
	if report.Level == UnfinishedCheckpointLevelOK {
		return
	}
	logf("%s unfinished daily checkpoints: count=%d/%d bytes=%d/%d level=%s days=%s",
		report.Level, report.Count, report.CountLimit, report.Bytes, report.BytesLimit, report.Level, strings.Join(report.Days, ","))
}

const (
	UnfinishedCheckpointLevelOK    = "OK"
	UnfinishedCheckpointLevelWarn  = "WARN"
	UnfinishedCheckpointLevelError = "ERROR"
)

// UnfinishedCheckpointReport is the on-demand status of every unfinished
// checkpoint directory. Bytes are recursive so staged signal directories also
// count toward the disk limit.
type UnfinishedCheckpointReport struct {
	Days       []string `json:"days"`
	Count      int      `json:"count"`
	CountLimit int      `json:"count_limit"`
	Bytes      int64    `json:"bytes"`
	BytesLimit int64    `json:"bytes_limit"`
	Level      string   `json:"level"`
	Reasons    []string `json:"reasons,omitempty"`
	OldDays    []string `json:"older_than_keep_days,omitempty"`
}

// Summary is a content-free English status line. Dates, counts and byte totals
// are the only dynamic values.
func (r UnfinishedCheckpointReport) Summary() string {
	return fmt.Sprintf("Unfinished daily checkpoints: count=%d/%d bytes=%d/%d bytes_mib=%d/%d level=%s days=%s older_than_%dd=%s reasons=%s.",
		r.Count, r.CountLimit, r.Bytes, r.BytesLimit, r.Bytes>>20, r.BytesLimit>>20, r.Level,
		strings.Join(r.Days, ","), dailyCheckpointKeepDays, strings.Join(r.OldDays, ","), strings.Join(r.Reasons, ","))
}

// AssessUnfinishedDailyCheckpoints scans dataDir's checkpoint root without
// taking the store or checkpoint locks. countLimit/bytesLimit values <= 0 use
// the defaults.
func AssessUnfinishedDailyCheckpoints(dataDir string, countLimit int, bytesLimit int64) UnfinishedCheckpointReport {
	return AssessUnfinishedDailyCheckpointsAt(dataDir, time.Now(), countLimit, bytesLimit)
}

// AssessUnfinishedDailyCheckpointsAt is the clock-injectable form used by the app.
func AssessUnfinishedDailyCheckpointsAt(dataDir string, now time.Time, countLimit int, bytesLimit int64) UnfinishedCheckpointReport {
	if dataDir == "" {
		return UnfinishedCheckpointReport{Level: UnfinishedCheckpointLevelOK}
	}
	return assessUnfinishedCheckpointRoot(filepath.Join(dataDir, DailyCheckpointRoot), now, countLimit, bytesLimit)
}

func assessUnfinishedCheckpointRoot(root string, now time.Time, countLimit int, bytesLimit int64) UnfinishedCheckpointReport {
	if countLimit <= 0 {
		countLimit = DefaultUnfinishedCheckpointCountLimit
	}
	if bytesLimit <= 0 {
		bytesLimit = DefaultUnfinishedCheckpointBytesLimit
	}
	r := UnfinishedCheckpointReport{CountLimit: countLimit, BytesLimit: bytesLimit, Level: UnfinishedCheckpointLevelOK}
	cut := now.AddDate(0, 0, -dailyCheckpointKeepDays).Format("2006-01-02")
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		day, ok := strings.CutPrefix(e.Name(), dailyCheckpointPref)
		if !ok || !e.IsDir() || !validCheckpointDay(day) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		m, err := readDailyMeta(dir)
		if err == nil && m != nil && m.Finished {
			continue
		}
		r.Days = append(r.Days, day)
		r.Bytes += dirBytes(dir)
		if day < cut {
			r.OldDays = append(r.OldDays, day)
		}
	}
	sort.Strings(r.Days)
	sort.Strings(r.OldDays)
	r.Count = len(r.Days)
	if r.Count >= countLimit || r.Bytes >= bytesLimit {
		r.Level = UnfinishedCheckpointLevelError
		if r.Count >= countLimit {
			r.Reasons = append(r.Reasons, "count_limit")
		}
		if r.Bytes >= bytesLimit {
			r.Reasons = append(r.Reasons, "bytes_limit")
		}
	} else if r.Count*100 >= unfinishedCheckpointWarnPercent*countLimit ||
		r.Bytes*100 >= int64(unfinishedCheckpointWarnPercent)*bytesLimit {
		r.Level = UnfinishedCheckpointLevelWarn
		if r.Count*100 >= unfinishedCheckpointWarnPercent*countLimit {
			r.Reasons = append(r.Reasons, "count_warning")
		}
		if r.Bytes*100 >= int64(unfinishedCheckpointWarnPercent)*bytesLimit {
			r.Reasons = append(r.Reasons, "bytes_warning")
		}
	}
	if len(r.OldDays) > 0 && r.Level == UnfinishedCheckpointLevelOK {
		r.Level = UnfinishedCheckpointLevelWarn
		r.Reasons = append(r.Reasons, "older_than_keep_days")
	}
	return r
}

// PendingUnfinishedDailyCheckpointDays lists unfinished checkpoint days within
// maxAgeDays using the current local date.
func PendingUnfinishedDailyCheckpointDays(dataDir string, maxAgeDays int) []string {
	return PendingUnfinishedDailyCheckpointDaysAt(dataDir, maxAgeDays, time.Now())
}

// PendingUnfinishedDailyCheckpointDaysAt is the clock-injectable form used by
// the scheduler and tests.
func PendingUnfinishedDailyCheckpointDaysAt(dataDir string, maxAgeDays int, now time.Time) []string {
	if dataDir == "" {
		return nil
	}
	if maxAgeDays <= 0 {
		maxAgeDays = dailyUnfinishedMaxAgeDays
	}
	today := now.Format("2006-01-02")
	cut := now.AddDate(0, 0, -maxAgeDays).Format("2006-01-02")
	root := filepath.Join(dataDir, DailyCheckpointRoot)
	ents, _ := os.ReadDir(root)
	var days []string
	for _, e := range ents {
		day, ok := strings.CutPrefix(e.Name(), dailyCheckpointPref)
		if !ok || !e.IsDir() || !validCheckpointDay(day) || day < cut || day > today {
			continue
		}
		m, err := readDailyMeta(filepath.Join(root, e.Name()))
		if err == nil && m != nil && m.Finished {
			continue
		}
		days = append(days, day)
	}
	sort.Strings(days)
	return days
}

func validCheckpointDay(day string) bool {
	if len(day) != len("2006-01-02") {
		return false
	}
	_, err := time.Parse("2006-01-02", day)
	return err == nil
}

// model wraps m so every reply it gives is recorded before use and every request already answered in this day's
// checkpoint is answered from it. Requests made for the digest step itself are left alone: their answers are kept in
// raw/ by request key and reused from there.
func (cp *dailyCheckpoint) model(m model.Model) model.Model {
	if cp == nil || m == nil {
		return m
	}
	return &ckptModel{inner: m, cp: cp}
}

type ckptModel struct {
	inner model.Model
	cp    *dailyCheckpoint
}

func (m *ckptModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	if r.Step == "daily" {
		return m.inner.Complete(ctx, r)
	}
	if err := ctx.Err(); err != nil {
		return model.Response{}, err
	}
	key := m.cp.replyKey(r)
	if rep, ok := m.cp.lookupForStep(key, r.Step); ok {
		return model.Response{Text: rep.text, Model: rep.model}, nil
	}
	resp, err := m.inner.Complete(ctx, r)
	if err != nil {
		// A failed call is not an occurrence: its retry takes the same number, so a resumed pass (where the call may
		// not fail) numbers the same requests the same way.
		m.cp.releaseKey(key)
		return resp, err
	}
	m.cp.recordReply(key, r.Step, resp)
	return resp, nil
}

// CacheSystemSupported forwards the wrapped model's capability (model.ModelSupportsCacheSystem).
func (m *ckptModel) CacheSystemSupported() bool { return model.ModelSupportsCacheSystem(m.inner) }

// DailyCheckpointStatus is what the cutover probe reports about one day's checkpoint.
type DailyCheckpointStatus struct {
	RunningKind      string                               `json:"running_kind"`
	Day              string                               `json:"day"`
	Stage            string                               `json:"stage"`
	CompletedStages  []string                             `json:"completed_stages"`
	Done             int                                  `json:"done"`
	Total            int                                  `json:"total"`
	Pending          bool                                 `json:"pending"`
	Digest           *DailyDigestProgress                 `json:"digest,omitempty"`
	GracefulStop     bool                                 `json:"graceful_stop"`
	Committing       bool                                 `json:"committing"`
	Stale            bool                                 `json:"stale,omitempty"`
	SafeToCutover    bool                                 `json:"safe_to_cutover"`
	EstimatedDrainMS int64                                `json:"estimated_drain_ms"`
	LastCheckpointAt string                               `json:"last_checkpoint_at,omitempty"`
	CheckpointBytes  int64                                `json:"checkpoint_bytes"`
	StateFileBytes   int64                                `json:"state_file_bytes"`
	Resumes          int                                  `json:"resumes,omitempty"`
	Replayed         int                                  `json:"replayed,omitempty"`
	ReplayedUnits    int                                  `json:"replayed_units,omitempty"`
	StopReason       string                               `json:"stop_reason,omitempty"`
	LastError        string                               `json:"last_error,omitempty"`
	RecordingByKind  map[string]*store.RecordingKindStats `json:"recording_by_kind,omitempty"`
}

// pidAlive says whether the process pid still runs (true when it cannot tell, or for 0: a meta from before PID).
func pidAlive(pid int) bool {
	if pid <= 0 || pid == os.Getpid() {
		return true
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	switch {
	case err == nil:
		return true
	case errors.Is(err, os.ErrProcessDone), errors.Is(err, syscall.ESRCH):
		return false
	}
	return true
}

// DailyProbe is the whole answer of the cutover probe: safe when no checkpoint is inside its Stage 5 write.
type DailyProbe struct {
	SafeToCutover    bool                    `json:"safe_to_cutover"`
	EstimatedDrainMS int64                   `json:"estimated_drain_ms"`
	StateFileBytes   int64                   `json:"state_file_bytes"`
	Days             []DailyCheckpointStatus `json:"days"`
}

// ReadDailyProbe reads every day's meta.json under dataDir without any lock: the files are only ever replaced whole.
func ReadDailyProbe(dataDir string) DailyProbe {
	p := DailyProbe{SafeToCutover: true}
	if fi, err := os.Stat(filepath.Join(dataDir, "state.json")); err == nil {
		p.StateFileBytes = fi.Size()
	}
	root := filepath.Join(dataDir, DailyCheckpointRoot)
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		day, ok := strings.CutPrefix(e.Name(), dailyCheckpointPref)
		if !ok || !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		m, err := readDailyMeta(dir)
		if err != nil || m.Finished {
			continue
		}
		st := DailyCheckpointStatus{Day: day, Stage: m.Stage, CompletedStages: slices.Clone(m.CompletedStages), Done: m.Done, Total: m.Total,
			Pending: !m.HasCompleted(DailyStageS6), Digest: m.Digest, GracefulStop: m.GracefulStop, Committing: m.Committing,
			LastCheckpointAt: m.UpdatedAt, CheckpointBytes: dirBytes(dir), StateFileBytes: p.StateFileBytes,
			Resumes: m.Resumes, Replayed: m.Replayed, ReplayedUnits: m.ReplayedUnits, StopReason: m.StopReason, LastError: m.LastError,
			RecordingByKind: store.CloneRecordingByKind(m.RecordingByKind)}
		if m.Running && !pidAlive(m.PID) {
			// The process that ran it is gone (a crash or a kill): nothing is running, the checkpoint waits to resume.
			m.Running, m.Committing = false, false
			st.Committing, st.Stale = false, true
		}
		if m.Running {
			st.RunningKind = "daily"
		}
		st.EstimatedDrainMS = dailyDrainEstimate(m, p.StateFileBytes)
		st.SafeToCutover = !m.Running || !m.Committing
		if !st.SafeToCutover {
			p.SafeToCutover = false
		}
		p.EstimatedDrainMS = max(p.EstimatedDrainMS, st.EstimatedDrainMS)
		p.Days = append(p.Days, st)
	}
	sort.Slice(p.Days, func(i, j int) bool { return p.Days[i].Day < p.Days[j].Day })
	return p
}

// dailyDrainEstimate is how long a running pass needs to stop: the drain budget, or the rest of a Stage 5 write
// (sized from state.json at a conservative 64 MiB/s) while one is in progress.
func dailyDrainEstimate(m *DailyCheckpointMeta, stateBytes int64) int64 {
	if !m.Running {
		return 0
	}
	ms := dailyDrainBudget.Milliseconds()
	if m.Committing {
		ms += stateBytes * 1000 / (64 << 20)
	}
	return ms
}

func dirBytes(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if fi, ierr := d.Info(); ierr == nil && fi.Mode().IsRegular() {
			n += fi.Size()
		}
		return nil
	})
	return n
}

// PendingDailyCheckpoint reports whether day has a checkpoint whose pass has not completed Stage 6, and whether its
// commit (Stage 5) is already done, so only the stance pass is left.
func PendingDailyCheckpoint(dataDir, day string) (pending, committed bool) {
	if dataDir == "" || day == "" {
		return false, false
	}
	m, err := readDailyMeta(DailyCheckpointDir(dataDir, day))
	if err != nil || m.Finished || m.Day != day || m.PromptVer != schema.DailyPrompt || m.Ruleset != schema.Ruleset {
		return false, false
	}
	return !m.HasCompleted(DailyStageS6), m.HasCompleted(DailyStageS5)
}

// CommittedDailyCheckpointDays lists the days whose commit is done but whose stance pass is not.
func CommittedDailyCheckpointDays(dataDir string) []string {
	var out []string
	ents, _ := os.ReadDir(filepath.Join(dataDir, DailyCheckpointRoot))
	for _, e := range ents {
		day, ok := strings.CutPrefix(e.Name(), dailyCheckpointPref)
		if !ok || !e.IsDir() {
			continue
		}
		if pending, committed := PendingDailyCheckpoint(dataDir, day); pending && committed {
			out = append(out, day)
		}
	}
	sort.Strings(out)
	return out
}

// forgetInDailyCheckpoints takes a forgotten source out of the daily checkpoints (the run lock is held: no pass is
// writing one). A checkpoint before its commit that holds anything of the source (any file naming one of its ids) is
// removed whole: its replies may carry the source's words, and the day is read again without it. A checkpoint past
// its commit keeps only Stage 6's stance units: those of the source are dropped, and Stage 6's replies with them
// (the remaining units are asked again), so the resumed stance pass cannot bring the source back.
func forgetInDailyCheckpoints(dataDir string, needles [][]byte, from func(ref string) bool, logf func(string, ...any)) error {
	if dataDir == "" || len(needles) == 0 {
		return nil
	}
	root := filepath.Join(dataDir, DailyCheckpointRoot)
	ents, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		day, ok := strings.CutPrefix(e.Name(), dailyCheckpointPref)
		if !ok || !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		hit, herr := dirContainsAny(dir, needles)
		if herr != nil {
			errs = append(errs, herr)
			continue
		}
		if !hit {
			continue
		}
		m, merr := readDailyMeta(dir)
		if merr != nil || !m.HasCompleted(DailyStageS5) {
			if rerr := os.RemoveAll(dir); rerr != nil {
				errs = append(errs, rerr)
				continue
			}
			logf("daily %s checkpoint removed: it held a forgotten source", day)
			continue
		}
		if ferr := forgetInCommittedCheckpoint(dir, from); ferr != nil {
			errs = append(errs, ferr)
			continue
		}
		logf("daily %s checkpoint: a forgotten source's stance units dropped", day)
	}
	return errors.Join(errs...)
}

// isCompressedStage1File identifies every gzip-compressed Stage-1 snapshot file
// (both the frozen S1 snapshot and the refusal-retry snapshot, plus any orphan
// atomic-write temp files left behind by a crash).
func isCompressedStage1File(name string) bool {
	return name == dailyStage1SnapshotFile ||
		name == dailyStage1RefusalRetryFile ||
		strings.HasPrefix(name, dailyStage1SnapshotTempPrefix) ||
		strings.HasPrefix(name, dailyStage1RefusalRetryTempPrefix)
}

// forgetInCommittedCheckpoint drops the stance units from or about a forgotten source from a committed day's
// stage1-triage.json, and Stage 6's replies; whatever else still names the source goes with them.
func forgetInCommittedCheckpoint(dir string, from func(ref string) bool) error {
	if err := verifyCheckpointDirSafe(dir); err != nil {
		return errors.New("checkpoint directory is not a real directory")
	}
	// A committed day no longer needs its frozen read material, whatever it held.
	if err := os.Remove(filepath.Join(dir, dailyStage1SnapshotFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("frozen stage-1 snapshot removal failed")
	}
	if err := os.Remove(filepath.Join(dir, dailyStage1RefusalRetryFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("stage-1 refusal-retry snapshot removal failed")
	}
	ents, rerr := os.ReadDir(dir)
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return errors.New("stage-1 snapshot directory scan failed")
	}
	for _, ent := range ents {
		if strings.HasPrefix(ent.Name(), dailyStage1SnapshotTempPrefix) ||
			strings.HasPrefix(ent.Name(), dailyStage1RefusalRetryTempPrefix) {
			if err := os.Remove(filepath.Join(dir, ent.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return errors.New("stage-1 snapshot temp removal failed")
			}
		}
	}
	path := filepath.Join(dir, dailyStage1File)
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		var s1 dailyStage1
		if err := json.Unmarshal(b, &s1); err != nil {
			return err
		}
		s1.StanceUnits = slices.DeleteFunc(s1.StanceUnits, func(u stance.Unit) bool { return from(u.Ref) })
		// What the commit already used is not needed after it: the triage replies and request inputs go.
		s1.Replies, s1.StageLedger, s1.RecordingLexicon, s1.UnitFrame = nil, nil, nil, nil
		out, err := json.Marshal(s1)
		if err != nil {
			return err
		}
		if err := writeFileSync(path, out); err != nil {
			return err
		}
	}
	for _, f := range []string{dailyStage6File, dailyStage2File, dailyStage3File, dailyStage4aFile, dailyStage4cFile, dailyStage4aGather, dailyStage4aSide,
		dailyStage4aFrame} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// dirContainsAny reports whether any regular file under dir contains one of needles.
func dirContainsAny(dir string, needles [][]byte) (bool, error) {
	hit := false
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || hit || d.IsDir() {
			return err
		}
		if isCompressedStage1File(d.Name()) && !d.Type().IsRegular() {
			// Never follow a symlink or another non-regular snapshot entry. An
			// unauthentic snapshot is treated as containing the forgotten source so
			// the whole uncommitted checkpoint is removed.
			hit = true
			return filepath.SkipAll
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if isCompressedStage1File(d.Name()) {
			f, oerr := os.Open(path)
			if oerr != nil {
				hit = true // fail closed: an unreadable snapshot must not preserve the source
				return filepath.SkipAll
			}
			gz, gerr := gzip.NewReader(f)
			if gerr != nil {
				_ = f.Close()
				hit = true
				return filepath.SkipAll
			}
			found, rerr := readerContainsAny(gz, needles, maxDailyStage1SnapshotBytes)
			_ = gz.Close()
			_ = f.Close()
			if rerr != nil {
				// Corrupt/truncated gzip, a checksum failure or an over-limit
				// decompression is unverifiable: clean the checkpoint rather than
				// skipping the forget pass.
				hit = true
				return filepath.SkipAll
			}
			if found {
				hit = true
				return filepath.SkipAll
			}
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		for _, n := range needles {
			if bytes.Contains(b, n) {
				hit = true
				return filepath.SkipAll
			}
		}
		return nil
	})
	return hit, err
}
