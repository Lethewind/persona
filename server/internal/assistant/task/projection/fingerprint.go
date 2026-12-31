package projection

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sync"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var fingerprintBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, 0, 512)
		return &buf
	},
}

var fingerprintJSONBufPool = sync.Pool{
	New: func() any {
		buf := new(bytes.Buffer)
		buf.Grow(256)
		return buf
	},
}

// Fingerprint is the stable digest of one Core summary together with its contribution to the list counts. The task
// revision and the live push change marker use it so a field or count change invalidates the cached revision.
//
// Scalar fields are encoded directly without reflection (zero allocations on cold closed rows where optional
// sub-objects are nil); non-nil nested pointer structs are JSON-encoded so any subfield change inside them is
// automatically covered. TestFingerprintCoversAllTaskSummaryFields enforces exhaustive coverage of every
// TaskSummary top-level field.
func Fingerprint(task assistantwire.TaskSummary) [32]byte {
	var counts assistantwire.TaskListCounts
	Count(&counts, task.Phase)

	bp := fingerprintBufPool.Get().(*[]byte)
	b := (*bp)[:0]
	b = append(b, 'v', '2')
	b = appendFPInt64(b, int64(counts.Open))
	b = appendFPInt64(b, int64(counts.Closed))
	b = appendFPInt64(b, int64(counts.NeedsYou))

	b = appendFPString(b, string(task.ID))
	b = appendFPString(b, string(task.Manager))
	b = appendFPString(b, string(task.Title))
	b = appendFPString(b, string(task.Phase))
	b = appendFPTime(b, task.UpdatedAt)
	b = appendFPOptJSON(b, task.Wait)
	b = appendFPOptJSON(b, task.Idle)
	b = appendFPOptJSON(b, task.Working)
	b = appendFPOptJSON(b, task.Needs)
	b = appendFPString(b, task.Freshness)
	b = appendFPString(b, task.FreshnessReason)
	b = appendFPTime(b, task.FreshnessCheckedAt)
	b = appendFPOptJSON(b, task.StoryProgress)
	b = appendFPOptJSON(b, task.RolePipeline)
	b = appendFPTime(b, task.CreatedAt)
	b = appendFPString(b, task.DoneBy)
	b = appendFPString(b, task.DoneReason)
	b = appendFPString(b, task.CancelledReason)
	b = appendFPTime(b, task.ReopenedAt)
	b = appendFPTime(b, task.DoneAt)
	b = appendFPTime(b, task.CancelledAt)
	b = appendFPTime(b, task.DueAt)
	b = appendFPTime(b, task.SeenAt)
	b = appendFPString(b, string(task.PartOf))
	b = appendFPString(b, task.Project)
	b = appendFPString(b, string(task.EffectiveDirectionID))
	b = appendFPString(b, task.EffectiveDirectionName)
	b = appendFPString(b, string(task.DirectionID))
	b = appendFPInt64(b, task.StateRevision)
	b = appendFPBool(b, task.OwnerRequested)
	b = appendFPString(b, string(task.Kind))
	b = appendFPString(b, string(task.InboxItem))
	b = appendFPString(b, string(task.SplitFrom))
	b = appendFPString(b, string(task.MergedInto))
	b = appendFPString(b, string(task.Origin))
	b = appendFPString(b, string(task.Supervisor))
	b = appendFPBool(b, task.AskPending)
	b = appendFPBool(b, task.Quiet)
	b = appendFPString(b, string(task.Priority))
	b = append(b, byte(task.FailedStartSuperseded))
	b = appendFPOptJSON(b, task.CloseGuard)
	b = appendFPOptJSON(b, task.Planning)

	sum := sha256.Sum256(b)
	if cap(b) <= 16<<10 {
		*bp = b[:0]
		fingerprintBufPool.Put(bp)
	}
	return sum
}

func appendFPString(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

func appendFPInt64(b []byte, v int64) []byte {
	return binary.LittleEndian.AppendUint64(b, uint64(v))
}

func appendFPBool(b []byte, v bool) []byte {
	if v {
		return append(b, 1)
	}
	return append(b, 0)
}

func appendFPTime(b []byte, t time.Time) []byte {
	if t.IsZero() {
		return append(b, 0)
	}
	_, off := t.Zone()
	b = append(b, 1)
	b = binary.LittleEndian.AppendUint64(b, uint64(t.Unix()))
	b = binary.LittleEndian.AppendUint32(b, uint32(t.Nanosecond()))
	b = binary.LittleEndian.AppendUint32(b, uint32(off))
	return b
}

func appendFPOptJSON[T any](b []byte, v *T) []byte {
	if v == nil {
		return append(b, 0)
	}
	b = append(b, 1)
	jb := fingerprintJSONBufPool.Get().(*bytes.Buffer)
	jb.Reset()
	enc := json.NewEncoder(jb)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	raw := jb.Bytes()
	b = binary.AppendUvarint(b, uint64(len(raw)))
	b = append(b, raw...)
	if jb.Cap() <= 16<<10 {
		fingerprintJSONBufPool.Put(jb)
	}
	return b
}

// CollectFingerprints gathers per-row task fingerprints, reusing already-computed non-zero digests.
func CollectFingerprints(n int, at func(i int) (include bool, cached [32]byte, summary assistantwire.TaskSummary), history ...func(int) bool) [][32]byte {
	var cold [][32]byte
	views := make([][32]byte, 0, n)
	for i := range n {
		include, fp, summary := at(i)
		if !include {
			continue
		}
		if fp == ([32]byte{}) {
			fp = Fingerprint(summary)
		}
		if len(history) > 0 && history[0](i) {
			cold = append(cold, fp)
		} else {
			views = append(views, fp)
		}
	}
	if len(cold) > 0 {
		views = append(views, HistoryFingerprint(cold))
	}
	return views
}

// Revision is the token of a task list: instance and writes name the manager's run and its last write, settings the ones
// that shape the list, and stale says that the views are being worked out again.
func Revision(instance string, writes uint64, settings any, stale bool, labels map[string]string, views [][32]byte) string {
	meta, _ := json.Marshal(struct {
		Instance string
		Writes   uint64
		Settings any
		Stale    bool
		Labels   map[string]string
	}{instance, writes, settings, stale, labels})
	return RevisionDigest(meta, views)
}

// RevisionSorted is Revision for pre-sorted immutable fingerprint slices (such as revision.View's cached slice),
// avoiding redundant slice cloning and sorting on steady-state 304 checks.
func RevisionSorted(instance string, writes uint64, settings any, stale bool, labels map[string]string, views [][32]byte) string {
	meta, _ := json.Marshal(struct {
		Instance string
		Writes   uint64
		Settings any
		Stale    bool
		Labels   map[string]string
	}{instance, writes, settings, stale, labels})
	return RevisionDigestSorted(meta, views)
}

// RevisionDigest builds the opaque Core task revision token from the already-encoded revision metadata and the
// per-row fingerprints. The metadata carries the instance, write counter, settings and live direction labels; the
// fingerprints carry the projected rows. Sorting the views keeps the token independent of map iteration.
func RevisionDigest(meta []byte, views [][32]byte) string {
	slices.SortFunc(views, func(a, b [32]byte) int { return bytes.Compare(a[:], b[:]) })
	return RevisionDigestSorted(meta, views)
}

// RevisionDigestSorted hashes meta and already-sorted views without mutating or re-sorting views.
func RevisionDigestSorted(meta []byte, views [][32]byte) string {
	digest := sha256.New()
	digest.Write(meta)
	for _, view := range views {
		digest.Write(view[:])
	}
	return `W/"tr-task-v1-` + hex.EncodeToString(digest.Sum(nil)[:16]) + `"`
}

// HistoryFingerprint makes the order of historical reads irrelevant. A
// change to any historical task still invalidates the global revision.
func HistoryFingerprint(views [][32]byte) [32]byte {
	if len(views) == 0 {
		return [32]byte{}
	}
	slices.SortFunc(views, func(a, b [32]byte) int { return bytes.Compare(a[:], b[:]) })
	digest := sha256.New()
	for _, v := range views {
		digest.Write(v[:])
	}
	var out [32]byte
	copy(out[:], digest.Sum(nil))
	return out
}

// ClassifyViews keeps active clocks and push classifications by ID. Stable
// history contributes one class and one task fingerprint to full snapshots.
func ClassifyViews[T any](facts []todoview.Facts, views []assistantwire.TodoSummary, whole bool,
	task func(int) (assistantwire.TaskSummary, bool, time.Time, *[32]byte), historical func(int) bool,
	makeRow func(todoview.Class, [32]byte, time.Time) T) (map[string]T, map[string]time.Time) {
	listed := make(map[string]T)
	next := map[string]time.Time{}
	var cold todoview.RevisionViews
	var fingerprints [][32]byte
	for i, f := range facts {
		summary, include, deadline, cache := task(i)
		var fp [32]byte
		if include {
			fp = Fingerprint(summary)
			*cache = fp
		} else {
			deadline = time.Time{}
		}
		class := todoview.ClassOf(views[i]).ForPush(f.DecisionLaterUntil, &summary)
		if whole && historical(i) {
			cold.Add(f.ID, class)
			if include {
				fingerprints = append(fingerprints, fp)
			}
			continue
		}
		listed[f.ID] = makeRow(class, fp, deadline)
		at := views[i].NextChangeAt
		if !deadline.IsZero() && (at.IsZero() || deadline.Before(at)) {
			at = deadline
		}
		if !at.IsZero() {
			next[f.ID] = at
		}
	}
	if len(cold) > 0 {
		listed[""] = makeRow(historyClass(cold), HistoryFingerprint(fingerprints), time.Time{})
	}
	return listed, next
}

func historyClass(views todoview.RevisionViews) todoview.Class {
	views.Sort()
	raw, _ := json.Marshal(views)
	digest := sha256.Sum256(raw)
	return todoview.HistoryClass(hex.EncodeToString(digest[:]))
}

// SnapshotClasses uses the same history boundary as the push tracker.
func SnapshotClasses(facts []todoview.Facts, views []assistantwire.TodoSummary, historical func(int) bool) todoview.RevisionViews {
	active := todoview.RevisionViews{} // never nil: the tracker hashes an empty list as [], not null
	var cold todoview.RevisionViews
	for i, f := range facts {
		if historical(i) {
			cold.Add(f.ID, todoview.ClassOf(views[i]))
		} else {
			active.Add(f.ID, todoview.ClassOf(views[i]))
		}
	}
	if len(cold) > 0 {
		active.Add("", historyClass(cold))
	}
	return active
}
