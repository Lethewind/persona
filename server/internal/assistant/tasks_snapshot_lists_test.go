//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// tasksOn300 is fleetOf300 with n open tasks from conversation "c1", each on one of the machine's sessions.
func tasksOn300(logf func(string, ...any), n int) *Service {
	s := fleetOf300(logf)
	now := time.Now()
	for i := range n {
		putTodo(s, Todo{ID: fmt.Sprintf("t%02d", i), Title: "a task", Origin: "c1", CreatedAt: now, UpdatedAt: now,
			Agents: []TodoAgent{{MachineID: "mac", SessionID: fmt.Sprintf("s%03d", i), LinkedAt: now}}})
	}
	return s
}

// BenchmarkSnapshotTasks: the tasks part of the assistant's live snapshot (taken for the next message every 45 s),
// for 30 open tasks on a machine listing 300 sessions.
func BenchmarkSnapshotTasks(b *testing.B) {
	s := tasksOn300(b.Logf, 30)
	b.ReportAllocs()
	for b.Loop() {
		s.snapshotTasks(context.Background(), "")
	}
}

// BenchmarkSnapshotTasksOrigin: the same, with the conversation the tasks came from among the machine's sessions.
func BenchmarkSnapshotTasksOrigin(b *testing.B) {
	s := tasksOn300(b.Logf, 30)
	d := s.devs.(*fleetDevs)
	m, _ := s.fleetMachine("mac")
	d.setSessions("mac", append(d.machines["mac"].sessions,
		proto.Session{SessionID: "c1", Agent: "claude", Cwd: m.assistantCwd(), Title: "First chat"}))
	b.ReportAllocs()
	for b.Loop() {
		s.snapshotTasks(context.Background(), "")
	}
}

// The tasks in the snapshot read each machine's sessions once, however many tasks have an agent there.
func TestSnapshotTasksListsEachMachineOnce(t *testing.T) {
	s := tasksOn300(func(string, ...any) {}, 30)
	d := s.devs.(*fleetDevs)
	if got := scopeSnapshot(prompts.Snapshot{Tasks: s.snapshotTasks(context.Background(), "")}, "").Tasks; len(got) != snapshotTaskLimit {
		t.Fatalf("%d tasks in the snapshot, want %d", len(got), snapshotTaskLimit)
	}
	if n := d.machines["mac"].lists; n != 1 {
		t.Errorf("the machine's sessions were listed %d times for 30 tasks, want 1", n)
	}
}

// lookupDevs counts how often each session is looked up.
type lookupDevs struct {
	*fleetDevs
	mu     sync.Mutex
	looked map[string]int
}

func (d *lookupDevs) Session(id, session string) (proto.Session, bool) {
	d.mu.Lock()
	d.looked[session]++
	d.mu.Unlock()
	return d.fleetDevs.Session(id, session)
}

// The tasks in the snapshot look a conversation up as often for 30 tasks it handed out as for one, and each task still
// names the conversation it came from.
func TestSnapshotTasksLooksUpEachOriginOnce(t *testing.T) {
	s := tasksOn300(func(string, ...any) {}, 30)
	now := time.Now()
	putTodo(s, Todo{ID: "other", Title: "a task", Origin: "c2", CreatedAt: now, UpdatedAt: now})
	d := s.devs.(*fleetDevs)
	m, _ := s.fleetMachine("mac")
	d.setSessions("mac", append(d.machines["mac"].sessions,
		proto.Session{SessionID: "c1", Agent: "claude", Cwd: m.assistantCwd(), Title: "First chat"},
		proto.Session{SessionID: "c2", Agent: "claude", Cwd: m.assistantCwd(), Title: "Second chat"}))
	counted := &lookupDevs{fleetDevs: d, looked: map[string]int{}}
	s.devs = counted
	tasks := s.snapshotTasks(context.Background(), "")
	if len(tasks) != 31 {
		t.Fatalf("%d tasks, want 31", len(tasks))
	}
	for _, task := range tasks {
		id, title := "c1", "First chat"
		if task.ID == "other" {
			id, title = "c2", "Second chat"
		}
		if task.OriginID != id || task.OriginTitle != title {
			t.Errorf("task %s comes from %q (%q), want %q (%q)", task.ID, task.OriginID, task.OriginTitle, id, title)
		}
	}
	counted.mu.Lock()
	defer counted.mu.Unlock()
	if one, many := counted.looked["c2"], counted.looked["c1"]; one == 0 || many != one {
		t.Errorf("looked up %d times for 30 tasks and %d times for one, want the same", many, one)
	}
}

// The supervision watch (every superviseTick) also reads each machine's sessions once for all the supervised tasks.
func TestSuperviseWatchListsEachMachineOnce(t *testing.T) {
	s := tasksOn300(func(string, ...any) {}, 0)
	now := time.Now()
	for i := range 10 {
		putTodo(s, Todo{ID: fmt.Sprintf("v%02d", i), Title: "a task", Origin: "c1", CreatedAt: now, UpdatedAt: now,
			Supervision: &Supervision{}, Agents: []TodoAgent{{MachineID: "mac", SessionID: fmt.Sprintf("s%03d", i), LinkedAt: now}}})
	}
	d := s.devs.(*fleetDevs)
	s.superviseWatch(context.Background(), now)
	if n := d.machines["mac"].lists; n != 1 {
		t.Errorf("the machine's sessions were listed %d times for 10 supervised tasks, want 1", n)
	}
}
