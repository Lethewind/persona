package node

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/transcript/bgmatch"
)

const (
	bgMetaRefusal uint8 = 1 << iota
	bgMetaNaming
	bgMetaSpeed
	bgMetaModelSet
)

// bgMatch is built lazily so short-lived CLI invocations (personad hook) pay zero startup cost.
var bgMatch = sync.OnceValue(func() *bgmatch.Matcher {
	return bgmatch.New(slices.Concat(bgMarkers, transcript.GoalMarkers, transcript.UltracodeMarkers, transcript.PlanMarkers))
})

// bgMetaMatch groups refusal, naming, speed and model-switch markers into one byte-class table so scanBackground
// scans non-matching lines once instead of running 13 separate bytes.Contains passes.
var bgMetaMatch = sync.OnceValue(func() *bgmatch.Matcher {
	return bgmatch.NewGroups(transcript.ModelRefusalMarkers, transcript.NamingMarkers, transcript.SpeedMarkers, transcript.ClaudeModelSetMarkers)
})

// bgScan follows one transcript for background tasks. The quick meta only reads the tail, which in a long turn full
// of screenshots (base64 lines of a megabyte) holds just the last few items; this reads the whole file once and then
// only what was appended, parsing just the lines that can start or finish a background task.
type bgScan struct {
	mu      sync.Mutex
	off     int64
	meta    transcript.Meta
	pending bool   // the first read of a big transcript is running in the background
	seen    bgSeen // the file read, for the next connection of a resident node (carry.go)
}

// bgSyncLimit: up to this much unread transcript is scanned for background tasks right away. More than that (the
// first look at a big transcript, every busy one after a node restart) is read in the background, one file at a
// time: building the session list waited on reading gigabytes, and a machine showed no sessions for minutes.
var bgSyncLimit int64 = 4 << 20

// bgSlot lets one big first read run at a time.
var bgSlot = make(chan struct{}, 1)

// bgMarkers name the lines that can start or finish a background task; scanBackground looks for them together with
// transcript's goal, ultracode and plan markers (bgMatch).
var bgMarkers = [][]byte{[]byte("ScheduleWakeup"), []byte("Next wakeup scheduled"), []byte("CronCreate"), []byte("CronDelete"), []byte("task_fire"),
	[]byte("run_in_background"), []byte("in background with ID"), []byte("moved to the background"), []byte("manually ba"), []byte("Async agent launched"),
	[]byte("task-notification"), []byte(`"name":"Agent"`), []byte(`"name":"Task"`), []byte(`"TaskStop"`), []byte(`"Kill`),
	[]byte(`"name":"Workflow"`), []byte("Workflow launched in background"), []byte(`"name":"Monitor"`), []byte("Monitor started")}

func (n *Node) backgroundTasks(path string) (tasks []proto.BackgroundTask, loop *proto.LoopInfo, goal *proto.GoalInfo, pending bool) {
	if strings.HasSuffix(path, ".zst") {
		return nil, nil, nil, false
	}
	n.mu.Lock()
	sc := n.bgScans[path]
	if sc == nil {
		sc = &bgScan{}
		n.bgScans[path] = sc
	}
	n.mu.Unlock()
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.pending {
		return nil, nil, nil, true
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) { // deleted: the scan would stay for the node's whole uptime
			n.forgetBgScan(path, sc)
		}
		sc.checkCarried(nil, nil)
		return nil, nil, nil, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		sc.checkCarried(nil, nil)
		return nil, nil, nil, false
	}
	sc.checkCarried(f, st)
	if st.Size() < sc.off { // rewritten
		sc.off, sc.meta, sc.seen = 0, transcript.Meta{}, bgSeen{}
	}
	if st.Size()-sc.off > bgSyncLimit {
		startOff, startMeta, startSeen := sc.off, sc.meta, sc.seen
		sc.off, sc.meta, sc.pending = 0, transcript.Meta{}, true
		go n.scanBackgroundLater(path, sc, startOff, startMeta, startSeen)
		return nil, nil, nil, true
	}
	scanBackground(f, &sc.off, &sc.meta, st.Size())
	sc.seen.note(f, st, sc.off)
	for _, t := range sc.meta.Background {
		// Older ones are surely gone (claude restarted); a Monitor past its expiry has stopped.
		if time.Since(t.StartedAt) < 24*time.Hour && (t.ExpiresAt == nil || time.Now().Before(*t.ExpiresAt)) {
			tasks = append(tasks, t)
		}
	}
	loop = activeLoop(sc.meta.Loop, time.Now())
	if g := sc.meta.Goal; g != nil {
		c := *g
		goal = &c
	}
	return tasks, loop, goal, false
}

// activeLoop keeps recurring crons and finite wakes through the existing overdue grace period. The now argument makes
// cache-hit retention use the same rule as a fresh scan without changing the transcript parser's deterministic clock.
func activeLoop(l *proto.LoopInfo, now time.Time) *proto.LoopInfo {
	if l == nil || l.Kind != "cron" && !l.NextAt.IsZero() && now.Sub(l.NextAt) >= 15*time.Minute {
		return nil
	}
	c := *l
	return &c
}

func (n *Node) backgroundScan(path string) *bgScan {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.bgScans[path]
}

// bgWorkflows is the workflow runs the last backgroundTasks scan of path found, and their script files.
func (n *Node) bgWorkflows(path string) ([]proto.Workflow, map[string]string) {
	sc := n.backgroundScan(path)
	if sc == nil {
		return nil, nil
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.pending || len(sc.meta.Workflows) == 0 {
		return nil, nil
	}
	return slices.Clone(sc.meta.Workflows), maps.Clone(sc.meta.WorkflowScripts)
}

// bgEnded returns retained shell / Monitor outcomes from the last backgroundTasks scan, oldest first.
func (n *Node) bgEnded(path string) []proto.BackgroundTask {
	sc := n.backgroundScan(path)
	if sc == nil {
		return nil
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.pending {
		return nil
	}
	return recentBackgroundEnded(sc.meta.BackgroundEnded)
}

func recentBackgroundEnded(tasks []proto.BackgroundTask) []proto.BackgroundTask {
	var ended []proto.BackgroundTask
	for _, t := range tasks {
		if t.EndedAt != nil && time.Since(*t.EndedAt) < workflowKeep {
			ended = append(ended, t)
		}
	}
	return ended
}

// bgPlan returns the last scanned checklist and the Codex revision time, including a clear.
func (n *Node) bgPlan(path string) (*proto.PlanInfo, time.Time) {
	sc := n.backgroundScan(path)
	if sc == nil {
		return nil, time.Time{}
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.pending {
		return nil, time.Time{}
	}
	return sc.meta.Plan.Clone(), sc.meta.CodexPlanAt
}

// bgReaders are scanBackground's 256 KiB buffers: every session list scans each growing transcript, and a fresh
// buffer per scan was nearly all the bytes it allocated.
var bgReaders = sync.Pool{New: func() any { return bufio.NewReaderSize(nil, 256<<10) }}

// scanBackground reads the marker lines between *off and size into m, streamed (the first look at a 300 MB
// transcript once held all of it in memory). A last line not complete yet is read next time.
func scanBackground(f *os.File, off *int64, m *transcript.Meta, size int64) {
	r := bgReaders.Get().(*bufio.Reader)
	r.Reset(io.NewSectionReader(f, *off, size-*off))
	defer func() {
		r.Reset(nil) // drop the file; what m keeps of a line is a copy (below)
		bgReaders.Put(r)
	}()
	var lines bgmatch.Lines
	match, metaMatch := bgMatch(), bgMetaMatch()
	for {
		line, n, err := lines.Read(r)
		if err != nil {
			return
		}
		*off += n
		if line == nil {
			continue
		}
		// Split rows only need the notification marker and the existing fallback and naming observers.
		mask := bgMetaRefusal | bgMetaNaming
		hit, pending := false, false
		if len(line) > r.Size() {
			hit = bytes.Contains(line, bgmatch.NotificationMarker)
		} else {
			mask, hit = metaMatch.Mask(line), match.Match(line)
			// Plan and Stop result lines name only the pending call's id.
			pending = containsAny(line, m.PlanPending()) || containsAny(line, m.BackgroundPending())
		}
		raw := bytes.TrimSuffix(line, []byte("\n"))
		if bgmatch.ParseEligible(line, hit, pending) {
			// The parser retains raw records beyond the lifetime of both reusable buffers (#8440).
			transcript.ParseLine(0, bytes.Clone(raw), m)
		} else if m.ModelFallback != nil || mask&bgMetaRefusal != 0 {
			m.ObserveModelFallback(raw)
		}
		if mask&bgMetaNaming != 0 {
			m.ObserveNamingMetadata(line)
		}
		if mask&bgMetaSpeed != 0 {
			m.ObserveSpeed(line)
		}
		if mask&bgMetaModelSet != 0 {
			m.ObserveClaudeModelSet(line)
		}
	}
}

// scanBackgroundLater does a big read off the list's path, resuming from off when the file identity still holds.
func (n *Node) scanBackgroundLater(path string, sc *bgScan, off int64, m transcript.Meta, seen bgSeen) {
	bgSlot <- struct{}{}
	defer func() { <-bgSlot }()
	if f, err := os.Open(path); err == nil {
		if st, err := f.Stat(); err == nil {
			if off > 0 && !seen.matches(f, st, off) {
				off, m, seen = 0, transcript.Meta{}, bgSeen{}
			}
			scanBackground(f, &off, &m, st.Size())
			seen.note(f, st, off)
		} else {
			off, m, seen = 0, transcript.Meta{}, bgSeen{}
		}
		f.Close()
	} else {
		off, m, seen = 0, transcript.Meta{}, bgSeen{}
	}
	sc.mu.Lock()
	seen.carried = sc.seen.carried // handed to the next connection's Node meanwhile: checked on its first use there
	sc.off, sc.meta, sc.seen, sc.pending = off, m, seen, false
	sc.mu.Unlock()
}

func containsAny(b []byte, subs [][]byte) bool {
	for _, s := range subs {
		if bytes.Contains(b, s) {
			return true
		}
	}
	return false
}
