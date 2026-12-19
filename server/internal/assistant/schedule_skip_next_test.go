//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
)

func skipFixture(t *testing.T, task schedule.Task) (*Service, *fakeHub, *memOver, *atomic.Bool) {
	t.Helper()
	failBatch := new(atomic.Bool)
	st := &memOver{memStore: &memStore{}}
	st.putSettings = func(ctx context.Context, values map[string]any) error {
		if failBatch.Load() {
			return errors.New("injected failure persisting owner skip and schedule")
		}
		return st.memStore.PutSettings(ctx, values)
	}
	if err := st.PutSetting(t.Context(), schedule.TasksKey, []schedule.Task{task}); err != nil {
		t.Fatal(err)
	}
	f := readyHub()
	f.settings = &Settings{Timezone: "UTC"}
	return newServiceOn(t, f, st), f, st, failBatch
}

func skipRequest(t *testing.T, s *Service, method, path, role, body string, status int) schedule.Task {
	t.Helper()
	r := httptest.NewRequest(method, "/api/v1/assistant/tasks"+path, strings.NewReader(body))
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s got %d, want %d: %s", method, path, w.Code, status, w.Body)
	}
	var out struct {
		Task  schedule.Task   `json:"task"`
		Tasks []schedule.Task `json:"tasks"`
	}
	if status == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Tasks) == 1 {
			return out.Tasks[0]
		}
	}
	return out.Task
}

func markSkip(t *testing.T, s *Service, id string, at time.Time) schedule.Task {
	t.Helper()
	return skipRequest(t, s, "POST", "/"+id+"/skip-next", "", fmt.Sprintf(`{"at":%q}`, at.Format(time.RFC3339Nano)), 200)
}

func TestScheduleSkipNextConsumesOnlyOneOccurrence(t *testing.T) {
	for _, repeat := range []string{schedule.RepeatDaily, schedule.RepeatInterval, schedule.RepeatCron} {
		t.Run(repeat, func(t *testing.T) {
			now := time.Now().UTC()
			minute := (now.Minute() + 15) % 30
			task := schedule.Task{ID: "plan", Title: "Follow progress", Prompt: "Check the work.", Repeat: repeat, Enabled: true,
				At: now.Add(time.Hour), Time: now.Add(2 * time.Hour).Format("15:04"), EveryMinutes: 30,
				Cron: fmt.Sprintf("%d,%d * * * *", minute, minute+30)}
			s, f, st, _ := skipFixture(t, task)
			ctx := t.Context()
			at := task.Next(now, time.UTC)
			markSkip(t, s, task.ID, at)
			if f.sent() != 0 {
				t.Fatal("marking a skip dispatched a task")
			}
			s.schedule().RunDue(ctx, at)
			s.schedule().SchedState().Inflight.Wait()
			got, history := scheduleState(s)
			if len(history) != 1 || len(got) != 1 || !got[0].SkipNextAt.IsZero() || !got[0].Enabled ||
				!history[0].OwnerSkipped || !history[0].Due.Equal(at) || history[0].Status != schedule.RunSkipped ||
				schedule.Counted(history[0]) || f.sent() != 0 || len(f.pushed()) != 0 {
				t.Fatalf("unexpected skip outcome: tasks=%+v history=%+v sends=%d", got, history, f.sent())
			}
			restarted := newServiceOn(t, f, st)
			restarted.schedule().RunDue(ctx, at)
			restarted.schedule().SchedState().Inflight.Wait()
			restored, runs := scheduleState(restarted)
			if len(restored) != 1 || len(runs) != 1 || runs[0].ID != history[0].ID || f.sent() != 0 {
				t.Fatalf("restart duplicated the run or receipt: tasks=%+v runs=%+v", restored, runs)
			}
			next := restored[0].Next(at, time.UTC)
			want := at.Add(30 * time.Minute)
			if repeat == schedule.RepeatDaily {
				want = at.Add(24 * time.Hour)
			}
			if !next.Equal(want) {
				t.Fatalf("the later cadence changed: next=%s want=%s", next, want)
			}
			restarted.schedule().RunDue(ctx, next)
			restarted.schedule().SchedState().Inflight.Wait()
			if _, runs = scheduleState(restarted); len(runs) != 2 || runs[1].OwnerSkipped || !runs[1].Due.Equal(next) {
				t.Fatalf("the later occurrence was not picked normally: %+v", runs)
			}
		})
	}
}

func TestScheduleSkipNextOlderMarkDoesNotSuppressOverdueRun(t *testing.T) {
	for _, repeat := range []string{schedule.RepeatDaily, schedule.RepeatInterval, schedule.RepeatCron} {
		t.Run(repeat, func(t *testing.T) {
			now := time.Now().UTC()
			minute := (now.Minute() + 15) % 30
			task := schedule.Task{ID: "plan", Title: "Follow progress", Prompt: "Check the work.", Repeat: repeat, Enabled: true,
				At: now.Add(time.Hour), Time: now.Add(2 * time.Hour).Format("15:04"), EveryMinutes: 30,
				Cron: fmt.Sprintf("%d,%d * * * *", minute, minute+30)}
			s, _, _, _ := skipFixture(t, task)
			at := task.Next(now, time.UTC)
			markSkip(t, s, task.ID, at)
			n := 30 * time.Minute
			if repeat == schedule.RepeatDaily {
				n = 24 * time.Hour
			}
			s.schedule().RunDue(t.Context(), at.Add(n+time.Minute))
			s.schedule().SchedState().Inflight.Wait()
			_, runs := scheduleState(s)
			if len(runs) != 2 || !runs[0].OwnerSkipped || !runs[0].Due.Equal(at) ||
				runs[1].OwnerSkipped || !runs[1].Due.Equal(at.Add(n)) {
				t.Fatalf("the older mark suppressed a newer occurrence: %+v", runs)
			}
		})
	}
}

func TestScheduleSkipNextRunNowAndAtomicWriteFailure(t *testing.T) {
	at := time.Now().UTC().Add(time.Hour)
	task := schedule.Task{ID: "plan", Title: "Follow progress", Prompt: "Check the work.", Repeat: schedule.RepeatInterval, Enabled: true, At: at, EveryMinutes: 30}
	s, f, st, failBatch := skipFixture(t, task)
	ctx := t.Context()
	saved := markSkip(t, s, task.ID, at)
	if w := scheduleRequest(s, "POST", "tasks/plan/run", "{}"); w.Code != 200 {
		t.Fatalf("manual run while pending: %d %s", w.Code, w.Body)
	}
	tasks, runs := scheduleState(s)
	if len(runs) != 1 || !runs[0].Manual || len(tasks) != 1 || tasks[0].SkipNextToken != saved.SkipNextToken || !tasks[0].At.Equal(at) {
		t.Fatalf("Run now consumed the marked occurrence: tasks=%+v runs=%+v", tasks, runs)
	}
	failBatch.Store(true)
	s.schedule().RunDue(ctx, at.Add(time.Minute))
	s.schedule().SchedState().Inflight.Wait()
	if tasks, runs = scheduleState(s); len(runs) != 1 || tasks[0].SkipNextToken != saved.SkipNextToken ||
		!s.schedule().NextDue(ctx, at.Add(time.Minute)).Equal(at) {
		t.Fatalf("failure did not retain the pending operation for retry: tasks=%+v runs=%+v", tasks, runs)
	}
	failBatch.Store(false)
	restarted := newServiceOn(t, f, st)
	restarted.schedule().RunDue(ctx, at.Add(time.Minute))
	restarted.schedule().SchedState().Inflight.Wait()
	if tasks, runs = scheduleState(restarted); len(runs) != 2 || !runs[1].OwnerSkipped || !tasks[0].SkipNextAt.IsZero() ||
		!tasks[0].At.Equal(at.Add(30*time.Minute)) || f.sent() != 1 {
		t.Fatalf("retry after restart duplicated or lost work: tasks=%+v runs=%+v sends=%d", tasks, runs, f.sent())
	}
}

func TestScheduleSkipNextConcurrentMarksArmOnceAndConsumeBeforeOwnerHold(t *testing.T) {
	at := time.Now().UTC().Add(time.Hour)
	task := schedule.Task{ID: "plan", Title: "Follow progress", Prompt: "Check the work.", Repeat: schedule.RepeatInterval,
		Enabled: true, At: at, EveryMinutes: 30, SessionID: "owner-chat"}
	s, f, _, _ := skipFixture(t, task)
	ctx := t.Context()
	type result struct {
		changed bool
		err     error
	}
	begin := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-begin
			changed, err := s.schedule().ChangeNextSkip(ctx, task.ID, at, "", false)
			results <- result{changed, err}
		}()
	}
	close(begin)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.changed == second.changed {
		t.Fatalf("concurrent identical marks must reserve exactly once: %+v %+v", first, second)
	}
	s.ownersPresent(at) // initialize the relay book before simulating owner activity
	s.relays.mu.Lock()
	s.relays.ownerSpokeLocked(task.SessionID, at.Add(-time.Second))
	s.relays.mu.Unlock()
	if h := s.relays.timings().runHold(s.ownersPresent(at), task, at, at); h <= 0 {
		t.Fatal("fixture does not exercise the owner-presence hold")
	}
	s.schedule().RunDue(ctx, at)
	s.schedule().SchedState().Inflight.Wait()
	tasks, runs := scheduleState(s)
	if len(tasks) != 1 || !tasks[0].SkipNextAt.IsZero() || len(runs) != 1 || !runs[0].OwnerSkipped || f.sent() != 0 {
		t.Fatalf("owner hold consumed the wrong operation: tasks=%+v runs=%+v", tasks, runs)
	}
}
