package volcvideo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/ark"
)

// historyFile is where the recent tasks are kept in the extension's data directory.
const historyFile = "history.json"

// historyMost is how many tasks the page keeps; older ones are dropped.
const historyMost = 50

// Record is one task the extension made, as the page shows it. The API key is never part of it; a video link is, so
// the owner can open the result while the link lasts.
type Record struct {
	ID            string    `json:"id"`
	Model         string    `json:"model"`
	Prompt        string    `json:"prompt"`
	Resolution    string    `json:"resolution,omitempty"`
	Ratio         string    `json:"ratio,omitempty"`
	Duration      int       `json:"duration,omitempty"`
	Seed          *int64    `json:"seed,omitempty"`
	GenerateAudio *bool     `json:"generate_audio,omitempty"`
	State         ark.State `json:"state"`
	VideoURL      string    `json:"video_url,omitempty"`
	Error         string    `json:"error,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// history is the recent tasks, newest first, kept on disk.
type history struct {
	mu      sync.Mutex
	path    string
	records []Record
}

// load reads the tasks kept in dir (none when the file is absent or unreadable: a broken file costs the page's
// history, not the extension).
func (h *history) load(dir string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = nil
	if dir == "" {
		return
	}
	h.path = filepath.Join(dir, historyFile)
	raw, err := os.ReadFile(h.path)
	if err != nil {
		return
	}
	var kept []Record
	if json.Unmarshal(raw, &kept) != nil {
		return
	}
	for i := range kept {
		if kept[i].State == "" {
			continue
		}
		h.records = append(h.records, kept[i])
		if len(h.records) == historyMost {
			break
		}
	}
}

// add puts r first (a task with the same id replaces the one there).
func (h *history) add(r Record) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.put(r)
	h.save()
}

// update changes the task id, if it is kept, and saves. It reports whether the task was there.
func (h *history) update(id string, f func(*Record)) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.records {
		if h.records[i].ID == id {
			f(&h.records[i])
			h.records[i].UpdatedAt = time.Now().UTC()
			h.save()
			return true
		}
	}
	return false
}

// list is a copy of the tasks, newest first.
func (h *history) list() []Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Record(nil), h.records...)
}

// unfinished are the tasks that may still change, newest first, at most n.
func (h *history) unfinished(n int) []Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []Record
	for _, r := range h.records {
		if r.State.Terminal() {
			continue
		}
		out = append(out, r)
		if len(out) == n {
			break
		}
	}
	return out
}

func (h *history) put(r Record) {
	for i := range h.records {
		if h.records[i].ID == r.ID {
			h.records = append(h.records[:i], h.records[i+1:]...)
			break
		}
	}
	h.records = append([]Record{r}, h.records...)
	if len(h.records) > historyMost {
		h.records = h.records[:historyMost]
	}
}

// save writes the tasks atomically; a failure leaves the page's history in memory for this run.
func (h *history) save() {
	if h.path == "" {
		return
	}
	raw, err := json.Marshal(h.records)
	if err != nil {
		return
	}
	tmp := h.path + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) != nil {
		return
	}
	_ = os.Rename(tmp, h.path)
}
