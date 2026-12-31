package platformtest

import (
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

// LinkModel tracks successful, active sessions only. A failed start removes
// an active worker without starting a new round. A handover also leaves Someday.
type LinkModel map[string]*LinkState

type LinkState struct {
	Revision int64
	someday  bool
	runnable bool
	workers  map[string]bool
}

func (m LinkModel) Add(id string, revision int64, someday, runnable bool) {
	m[id] = &LinkState{Revision: revision, someday: someday, runnable: runnable, workers: make(map[string]bool)}
}

func (m LinkModel) Link(target, session string, handover, started bool) {
	for id, row := range m {
		if id != target && row.workers[session] {
			delete(row.workers, session)
			if row.runnable && len(row.workers) == 0 {
				row.Revision++
			}
		}
	}
	row := m[target]
	if started && (len(row.workers) == 0 || handover && row.someday) {
		row.Revision++
	}
	if handover {
		row.someday = false
	}
	if started {
		row.workers[session] = true
	} else {
		delete(row.workers, session)
	}
}

// RaceLinks races session transfers and optimistic edits against readers of
// individual revisions, the list, and the service snapshot.
func RaceLinks(t *testing.T, read func(string) int64, snapshot func(), link func(string) error, edit func(string, int64) error) {
	t.Helper()
	ids := []string{"todoA", "todoB"}
	var readers, writers, ready sync.WaitGroup
	stop := make(chan struct{})
	ready.Add(4)
	for range 4 {
		readers.Go(func() {
			seen := make(map[string]int64)
			for _, id := range ids {
				seen[id] = read(id)
			}
			ready.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				for _, id := range ids {
					current := read(id)
					if current < seen[id] {
						t.Errorf("%s revision decreased: %d < %d", id, current, seen[id])
						return
					}
					seen[id] = current
				}
				snapshot()
			}
		})
	}
	ready.Wait()
	writers.Go(func() {
		for i := range 20 {
			id := ids[1-i%2]
			if err := link(id); err != nil {
				t.Errorf("link %s: %v", id, err)
				return
			}
		}
	})
	writers.Go(func() {
		for range 20 {
			err := edit("todoA", read("todoA"))
			var conflict *db.TodoVersionConflictError
			if err != nil && !errors.As(err, &conflict) {
				t.Errorf("edit todoA: %v", err)
				return
			}
		}
	})
	writers.Wait()
	close(stop)
	readers.Wait()
}
