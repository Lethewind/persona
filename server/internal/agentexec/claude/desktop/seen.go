package desktop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// SeenFile is the state-directory file holding when the node found someone
// attending a desktop session (ms, by transcript), kept across restarts.
const SeenFile = "desktop-seen.json"

// SeenStore remembers the last time a desktop session was found attended. It
// is a process-local, file-backed monotonic book: a note only retains a session
// whose last turn edge is still after the time the app last brought it into
// view, so stale entries are pruned as turns move on.
type SeenStore struct {
	mu     sync.Mutex
	loaded bool
	seenAt map[string]int64
}

func (s *SeenStore) load(dir string) {
	if s.loaded {
		return
	}
	s.loaded, s.seenAt = true, map[string]int64{}
	if dir == "" {
		return
	}
	if b, err := os.ReadFile(filepath.Join(dir, SeenFile)); err == nil {
		_ = json.Unmarshal(b, &s.seenAt)
	}
}

// At reports when id was last seen attended (ms, 0 unknown).
func (s *SeenStore) At(dir, id string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load(dir)
	return s.seenAt[id]
}

// Note keeps that id was seen at; it keeps only what still matters (a session
// of x whose last turn edge is after it was last brought into view).
func (s *SeenStore) Note(dir, id string, at int64, x ClaudeDesktopIndex) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load(dir)
	s.seenAt[id] = at
	seen := x.Seen
	for k := range s.seenAt {
		if e, ok := seen[k]; !ok || e.TurnEdge <= e.Focused {
			delete(s.seenAt, k)
		}
	}
	if dir == "" {
		return
	}
	b, _ := json.Marshal(s.seenAt)
	tmp := filepath.Join(dir, "."+SeenFile+".tmp")
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(dir, SeenFile))
	}
}

// TurnUnread reports whether id's last turn of the resting session is unread:
// it ended after the app last brought the session into view and the node has no
// record of someone attending it since. When the session is shown and someone
// is attending now, the turn is kept seen (and recorded) instead. attended and
// now are asked only then: on macOS the attendance probe starts processes.
func (s *SeenStore) TurnUnread(dir, id string, x ClaudeDesktopIndex, attended func() bool, now func() int64) bool {
	e, ok := x.Seen[id]
	if !ok || e.TurnEdge <= max(e.Focused, s.At(dir, id)) { // no turn yet: 0
		return false
	}
	if x.Shown(id) && attended() {
		s.Note(dir, id, now(), x)
		return false
	}
	return true
}
