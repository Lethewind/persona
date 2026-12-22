package convpins

import (
	"cmp"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	directionEndedTasksPage    = 20
	directionEndedTasksMaxPage = 100
)

type directionEndedTask struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	State       string     `json:"state"`
	DoneAt      *time.Time `json:"done_at,omitempty"`
	CancelledAt *time.Time `json:"cancelled_at,omitempty"`
	end         time.Time
}

type directionReadResult[S any] struct {
	ID         string                                `json:"id"`
	Name       string                                `json:"name"`
	EndedAt    *time.Time                            `json:"ended_at,omitempty"`
	Notes      string                                `json:"notes"`
	NotesAt    *time.Time                            `json:"notes_at,omitempty"`
	Progress   *assistantwire.LeaderProgressSnapshot `json:"progress,omitempty"`
	Sessions   []S                                   `json:"sessions"`
	EndedTasks []directionEndedTask                  `json:"ended_tasks"`
	More       bool                                  `json:"more"`
	// SessionsUnavailable: what places sessions (the filing book, the recorded openers, the deletion record) could not
	// be read, so Sessions is empty rather than partial; the ended tasks do not depend on it.
	SessionsUnavailable bool `json:"sessions_unavailable,omitempty"`
}

// NewDirectionRead builds the HTTP detail response. Sessions and ended tasks are independent reads.
func NewDirectionRead[S any](id, name string, endedAt *time.Time, notes string, notesAt *time.Time, progress *assistantwire.LeaderProgressSnapshot, sessions []S) directionReadResult[S] {
	return directionReadResult[S]{ID: id, Name: name, EndedAt: endedAt, Notes: notes, NotesAt: notesAt, Progress: progress, Sessions: sessions}
}

func (out *directionReadResult[S]) AddEnded(id, title string, done, cancelled *time.Time, isCancelled bool) {
	row := directionEndedTask{ID: id, Title: title, State: "done", DoneAt: done, CancelledAt: cancelled}
	if isCancelled {
		row.State = "cancelled"
	}
	if end := cmp.Or(cancelled, done); end != nil {
		row.end = *end
	}
	out.EndedTasks = append(out.EndedTasks, row)
}

func (out *directionReadResult[S]) Page(query url.Values) bool {
	limit, _ := strconv.Atoi(query.Get("limit"))
	if limit <= 0 {
		limit = directionEndedTasksPage
	}
	filter := strings.ToLower(strings.TrimSpace(query.Get("title")))
	all := slices.DeleteFunc(out.EndedTasks, func(t directionEndedTask) bool {
		return filter != "" && !strings.Contains(strings.ToLower(t.Title), filter)
	})
	slices.SortFunc(all, func(a, b directionEndedTask) int {
		return cmp.Or(b.end.Compare(a.end), cmp.Compare(a.ID, b.ID))
	})
	var ok bool
	out.EndedTasks, out.More, ok = DirectionSlicePage(all, query.Get("before"), min(limit, directionEndedTasksMaxPage), func(t directionEndedTask) string { return t.ID })
	return ok
}
