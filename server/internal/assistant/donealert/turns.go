package donealert

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/proto"
)

// Turns follows each session's turns between status snapshots: when the turn started, which end is the latest
// (gen), and whether it is held for background work.
type Turns struct {
	mu    sync.Mutex
	turns map[string]*turn
}

type turn struct {
	start      time.Time
	endedAt    time.Time
	gen        int
	background bool // ended once with background work still running; the next end decides
	// sawBackground: background work was seen running during the turn (HoldIfBackground)
	sawBackground bool
}

func NewTurns() *Turns { return &Turns{turns: map[string]*turn{}} }

// Working: the session is working (again). A turn that ended moments ago and resumes is the same turn, so its start
// is kept; any pending end is cancelled.
func (t *Turns) Working(key string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.turns[key]
	if tr == nil {
		tr = &turn{start: now}
		t.turns[key] = tr
	}
	tr.gen++
}

// StartOf: when the session's current (or last held) turn started; zero when not tracked.
func (t *Turns) StartOf(key string) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tr := t.turns[key]; tr != nil {
		return tr.start
	}
	return time.Time{}
}

// Ended: working → done / idle; background is whether background work still runs as it stops. Returns the generation
// the delayed check must still see. A turn that stops on background work is held work from here on, not only once the
// delayed check sees it still running: work that reports back within the delay wakes the agent, the check of this end
// is stale by then, and the woken turn's end is the one push (#4187).
func (t *Turns) Ended(key string, now time.Time, background bool) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.turns[key]
	if tr == nil { // the manager came up mid-turn: count from now
		tr = &turn{start: now}
		t.turns[key] = tr
	}
	tr.gen++
	tr.endedAt = now
	if background {
		tr.background = true
	}
	return tr.gen
}

// SawBackground: the session's turn has background work running (as a working session's list shows it).
func (t *Turns) SawBackground(key string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.turns[key]
	if tr == nil { // the manager came up mid-turn: count from now
		tr = &turn{start: now}
		t.turns[key] = tr
	}
	tr.sawBackground = true
}

// HoldIfBackground: the session's turn stopped and a report woke it unseen (stop and wake in one list): held as
// Ended would have, when the turn had background work running.
func (t *Turns) HoldIfBackground(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tr := t.turns[key]; tr != nil && tr.sawBackground {
		tr.background = true
	}
}

// Drop forgets the session's turn that ended as gen, when nothing happened since, and says when it started (ok): a
// turn told elsewhere is over all the same, and left tracked its start would be the next turn's (#4133).
func (t *Turns) Drop(key string, gen int) (start time.Time, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.turns[key]
	if tr == nil || tr.gen != gen {
		return time.Time{}, false
	}
	delete(t.turns, key)
	return tr.start, true
}

// EndedAt is when the session's followed turn ended; false when none is followed or it has not ended.
func (t *Turns) EndedAt(key string) (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tr := t.turns[key]; tr != nil && !tr.endedAt.IsZero() {
		return tr.endedAt, true
	}
	return time.Time{}, false
}

// Verdict is what the delayed check decided.
type Verdict = int

const (
	FinishStale Verdict = iota // something happened since; a later check decides
	FinishDrop                 // no push for this turn
	FinishHold                 // background work still running: wait for the turn its reports start
	FinishPush                 // push, to the devices whose prefs take a turn this long
)

// Settle runs after the delay. sess is the session now, seen whether the user has looked at it since it finished
// (in herdr or in the app). Everything that makes a push pointless is checked here, at the last moment.
func (t *Turns) Settle(key string, gen int, sess proto.Session, seen, muted, assistantPushed bool, now time.Time, hold time.Duration) (Verdict, time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.turns[key]
	if tr == nil || tr.gen != gen {
		return FinishStale, 0
	}
	if sess.Status == proto.StatusWorking {
		return FinishStale, 0
	}
	took := tr.endedAt.Sub(tr.start)
	if CompletionChild(sess) || sess.Status != proto.StatusDone || sess.Archived || muted || assistantPushed {
		delete(t.turns, key)
		return FinishDrop, took
	}
	// Reading an interim reply says nothing about whether the user sees the final result.
	if todoruntime.BackgroundRunning(sess) {
		if now.Sub(tr.start) > hold {
			delete(t.turns, key)
			return FinishDrop, took
		}
		tr.background = true
		return FinishHold, took
	}
	// A turn started by a background task's report: on its own the user did not ask for anything; as the end of
	// held work it is exactly the "all done" they want.
	if seen || (sess.WokeByTask && !tr.background) {
		delete(t.turns, key)
		return FinishDrop, took
	}
	delete(t.turns, key)
	return FinishPush, took
}

// Completion policy uses source ancestry, never a title, workspace or task category.
// Claude's native subagents are carried in Subagents; independent child sessions
// from a runtime can carry the same explicit ancestry as Codex.
func CompletionChild(sess proto.Session) bool {
	return sess.IsSubagent || sess.ParentSessionID != "" || sess.ParentThreadID != "" ||
		(sess.RootSessionID != "" && sess.RootSessionID != sess.SessionID)
}

const (
	turnsHandoverMaxEntries = 2048
	turnsHandoverMaxAge     = 24 * time.Hour
)

type turnHandoverRecord struct {
	Start         time.Time `json:"start"`
	EndedAt       time.Time `json:"ended_at,omitzero"`
	Gen           int       `json:"gen,omitempty"`
	Background    bool      `json:"background,omitempty"`
	SawBackground bool      `json:"saw_background,omitempty"`
}

// HandoverSnapshot encodes active/recent turn tracking records for restart recovery.
func (t *Turns) HandoverSnapshot(now time.Time) ([]byte, error) {
	if t == nil {
		return []byte("{}"), nil
	}
	cutoff := now.Add(-turnsHandoverMaxAge)
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]turnHandoverRecord, min(len(t.turns), turnsHandoverMaxEntries))
	for _, k := range slices.Sorted(maps.Keys(t.turns)) {
		if len(out) >= turnsHandoverMaxEntries {
			break
		}
		tr := t.turns[k]
		if tr == nil || (tr.start.Before(cutoff) && tr.endedAt.Before(cutoff)) {
			continue
		}
		out[k] = turnHandoverRecord{
			Start: tr.start.UTC(), EndedAt: tr.endedAt.UTC(), Gen: tr.gen,
			Background: tr.background, SawBackground: tr.sawBackground,
		}
	}
	return json.Marshal(out)
}

// HandoverRestore merges non-expired turn tracking records into t.
func (t *Turns) HandoverRestore(payload []byte, now time.Time) error {
	if t == nil || len(payload) == 0 {
		return nil
	}
	var in map[string]turnHandoverRecord
	if err := json.Unmarshal(payload, &in); err != nil {
		return err
	}
	cutoff := now.Add(-turnsHandoverMaxAge)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.turns == nil {
		t.turns = map[string]*turn{}
	}
	for k, r := range in {
		if r.Start.Before(cutoff) && r.EndedAt.Before(cutoff) {
			continue
		}
		t.turns[k] = &turn{
			start: r.Start.UTC(), endedAt: r.EndedAt.UTC(), gen: r.Gen,
			background: r.Background, sawBackground: r.SawBackground,
		}
	}
	return nil
}

// StopSigs tracks per-(machine, session) Stop reply signatures and already-pushed completion signatures.
type StopSigs struct {
	mu     sync.Mutex
	stop   map[[2]string]string
	pushed map[[2]string]string
}

func (s *StopSigs) NoteHook(machine, sid, event, sig string) {
	k := [2]string{machine, sid}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch event {
	case "UserPromptSubmit":
		delete(s.pushed, k)
		delete(s.stop, k)
	case "Stop":
		if sig == "" {
			delete(s.stop, k)
			return
		}
		if s.stop == nil {
			s.stop = map[[2]string]string{}
		}
		s.stop[k] = sig
	}
}

func (s *StopSigs) FinishedDuplicate(machine string, sess proto.Session) bool {
	if (sess.Agent != "codex" && !strings.HasPrefix(sess.SourceKind, "codex_")) || sess.Rev <= 0 {
		return s.StopDuplicate(machine, sess.SessionID)
	}
	k := [2]string{machine, sess.SessionID}
	sig := fmt.Sprintf("codex-rev:%d", sess.Rev)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pushed[k] == sig {
		return true
	}
	if s.pushed == nil {
		s.pushed = map[[2]string]string{}
	}
	s.pushed[k] = sig
	return false
}

func (s *StopSigs) StopDuplicate(machine, sid string) bool {
	k := [2]string{machine, sid}
	s.mu.Lock()
	defer s.mu.Unlock()
	sig := s.stop[k]
	if sig == "" {
		return false
	}
	if s.pushed[k] == sig {
		return true
	}
	if s.pushed == nil {
		s.pushed = map[[2]string]string{}
	}
	s.pushed[k] = sig
	return false
}

type stopSigsSnapV1 struct {
	Stop   map[string]string `json:"stop,omitempty"`
	Pushed map[string]string `json:"pushed,omitempty"`
}

func (s *StopSigs) HandoverSnapshot() ([]byte, error) {
	pack := func(src map[[2]string]string) map[string]string {
		if len(src) == 0 {
			return nil
		}
		out := make(map[string]string, min(len(src), turnsHandoverMaxEntries))
		for k, v := range src {
			if v != "" {
				b, _ := json.Marshal([2]string{k[0], k[1]})
				out[string(b)] = v
			}
		}
		if len(out) > turnsHandoverMaxEntries {
			trimmed := make(map[string]string, turnsHandoverMaxEntries)
			for _, k := range slices.Sorted(maps.Keys(out))[:turnsHandoverMaxEntries] {
				trimmed[k] = out[k]
			}
			return trimmed
		}
		return out
	}
	s.mu.Lock()
	snap := stopSigsSnapV1{Stop: pack(s.stop), Pushed: pack(s.pushed)}
	s.mu.Unlock()
	return json.Marshal(snap)
}

func (s *StopSigs) HandoverRestore(payload []byte) error {
	if len(payload) == 0 {
		return nil
	}
	var snap stopSigsSnapV1
	if err := json.Unmarshal(payload, &snap); err != nil {
		return err
	}
	unpack := func(dst *map[[2]string]string, src map[string]string) {
		for k, v := range src {
			var p [2]string
			if json.Unmarshal([]byte(k), &p) == nil && v != "" {
				if *dst == nil {
					*dst = map[[2]string]string{}
				}
				(*dst)[p] = v
			}
		}
	}
	s.mu.Lock()
	unpack(&s.stop, snap.Stop)
	unpack(&s.pushed, snap.Pushed)
	s.mu.Unlock()
	return nil
}
