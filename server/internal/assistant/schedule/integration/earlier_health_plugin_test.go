package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/healthhost"
)

const (
	uploadedWorkout     = "abcdef01-1234-1234-1234-123456789abc"
	uploadedWorkoutTask = "workout-" + uploadedWorkout
)

// earlierHealthPlugin keeps its receipts across in-place updates. Only the current release calls the host for a task.
type earlierHealthPlugin struct {
	platformtest.ClaimedHealthProvider
	service *assistant.Service
	store   *workoutStore

	mu          sync.Mutex
	version     string
	receipts    map[string]bool
	down        bool
	loseReply   bool
	failDiscard bool
	duplicates  int
	hostTasks   []assistantwire.HealthWorkoutTaskResult
	tasks       [][]string // the tasks the manager listed while each upload was with the plugin
	named       []string
}

func (p *earlierHealthPlugin) ExtensionDataSnapshot(context.Context, string, string, bool) (*extwire.ExtensionDataSnapshot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return &extwire.ExtensionDataSnapshot{Version: p.version}, nil
}

func (p *earlierHealthPlugin) ServeInternalHTTP(w http.ResponseWriter, r *http.Request, _, path string, header http.Header) error {
	if r.Method != http.MethodPost || path != "/__health_compat/v1/assistant/health/workouts" {
		http.NotFound(w, r)
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	task := header.Get("X-Health-Workout-Task")
	p.named = append(p.named, task)
	p.tasks = append(p.tasks, listedTasks(p.service)) // answers only while nobody holds the schedule's lock
	current := p.version == "0.1.22"
	if p.down || current && task != "" || !current && task == "" {
		w.WriteHeader(http.StatusServiceUnavailable)
		return nil
	}
	raw, err := io.ReadAll(r.Body)
	var report platformtest.WorkoutUpload
	if err != nil || json.Unmarshal(raw, &report) != nil || report.Duration < 600 {
		if p.failDiscard {
			// The schedule already contains the task. Fail only the save that should remove it.
			p.store.FailPuts(errors.New("schedule unavailable"))
		}
		w.WriteHeader(http.StatusBadRequest)
		return nil
	}
	id := strings.ToLower(report.ID)
	wantTask := "workout-" + id
	if !current && task != wantTask {
		w.WriteHeader(http.StatusServiceUnavailable)
		return nil
	}
	if p.receipts[wantTask] {
		p.duplicates++
		w.Header().Set("X-Health-Workout-Duplicate", "1")
	} else if current {
		params, err := json.Marshal(assistantwire.HealthWorkoutTaskParams{
			TaskID: assistantwire.HealthWorkoutTaskID(wantTask), WorkoutID: assistantwire.HealthWorkoutID(id),
			IdempotencyKey: wantTask, Title: report.Title, Activity: report.Activity,
			Report: assistantwire.HealthWorkoutReportDocument(raw),
		})
		if err != nil {
			return err
		}
		ctx := assistantwire.WithExtensionCaller(r.Context(), healthhost.ProviderID)
		out, handled, err := p.service.HealthBridgeForTest().Request(ctx, "host.health.workout.task", params)
		result, ok := out.(assistantwire.HealthWorkoutTaskResult)
		if err != nil || !handled || !ok || string(result.TaskID) != wantTask {
			w.WriteHeader(http.StatusServiceUnavailable)
			return nil
		}
		p.hostTasks = append(p.hostTasks, result)
	}
	p.receipts[wantTask] = true
	if p.loseReply {
		p.loseReply = false
		w.WriteHeader(http.StatusServiceUnavailable)
		return nil
	}
	_, _ = w.Write([]byte(`{"accepted":true}`))
	return nil
}

func scheduleRequest(s *assistant.Service, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/v1/assistant/"+path, strings.NewReader(body))
	r.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func listedTasks(s *assistant.Service) []string {
	w := scheduleRequest(s, http.MethodGet, "followups", "")
	var out struct {
		Followups []struct {
			ID string `json:"id"`
		} `json:"followups"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
		return []string{"unreadable: " + w.Body.String()}
	}
	ids := make([]string, 0, len(out.Followups))
	for _, f := range out.Followups {
		ids = append(ids, f.ID)
	}
	return ids
}

type workoutStore struct {
	*platformtest.MemStore
	platformtest.SendReceipts
}

func newEarlierHealthPlugin(t *testing.T) *earlierHealthPlugin {
	t.Helper()
	st := &workoutStore{MemStore: new(platformtest.MemStore)}
	s := assistant.New(assistant.Options{Hub: &quietHub{}, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})
	p := &earlierHealthPlugin{service: s, store: st, version: "0.1.17", receipts: map[string]bool{}}
	s.SetExtensions(p)
	return p
}

// upload sends the workout as the phone does and checks the answer and the report tasks left after it.
func (p *earlierHealthPlugin) upload(t *testing.T, step string, duration string, code, tasks int) {
	t.Helper()
	body := `{"id":"` + strings.ToUpper(uploadedWorkout) + `","title":"Run","activity":"Running","duration":` + duration + `}`
	w := scheduleRequest(p.service, http.MethodPost, "health/workouts", body)
	left := listedTasks(p.service)
	if w.Code != code || len(left) != tasks || tasks == 1 && left[0] != uploadedWorkoutTask {
		t.Fatalf("%s: %d %s, tasks %v; want %d and %d tasks", step, w.Code, w.Body, left, code, tasks)
	}
}

func (p *earlierHealthPlugin) deleteReport(t *testing.T) {
	t.Helper()
	if w := scheduleRequest(p.service, http.MethodDelete, "followups/"+uploadedWorkoutTask, ""); w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
}

func (p *earlierHealthPlugin) checkRetired(t *testing.T, want bool) {
	t.Helper()
	receipt, found, err := p.store.ReadSendReceipt(t.Context(), "health-workout:"+uploadedWorkout)
	if err != nil || found != want || found && receipt.State != db.SendStateDelivered {
		t.Fatalf("retirement receipt: found=%v state=%q err=%v, want retired=%v", found, receipt.State, err, want)
	}
}

func (p *earlierHealthPlugin) taskPrompt(t *testing.T) string {
	t.Helper()
	var tasks []schedule.Task
	if ok, err := p.store.Setting(t.Context(), schedule.TasksKey, &tasks); err != nil || !ok {
		t.Fatalf("read stored schedule: ok=%v err=%v", ok, err)
	}
	for _, task := range tasks {
		if task.ID == uploadedWorkoutTask {
			return task.Prompt
		}
	}
	t.Fatal("no stored workout task")
	return ""
}

const (
	validDuration   = "3600"
	refusedDuration = "5"
)

// The manager names a task it has already saved, and its schedule can be read while the plugin works on the upload.
func TestEarlierHealthPluginGetsANamedTask(t *testing.T) {
	p := newEarlierHealthPlugin(t)
	p.upload(t, "first upload", validDuration, http.StatusOK, 1)
	p.upload(t, "again", validDuration, http.StatusOK, 1)
	for i := range p.named {
		if p.named[i] != uploadedWorkoutTask || len(p.tasks[i]) != 1 || p.tasks[i][0] != uploadedWorkoutTask {
			t.Errorf("upload %d named %q while the schedule listed %v", i, p.named[i], p.tasks[i])
		}
	}
}

func TestRefusedWorkoutLeavesNoTask(t *testing.T) {
	p := newEarlierHealthPlugin(t)
	p.upload(t, "refused", refusedDuration, http.StatusBadRequest, 0)
	if len(p.named) != 1 || len(p.tasks[0]) != 1 {
		t.Fatalf("the plugin saw %v with tasks %v, want one named upload", p.named, p.tasks)
	}

	// The same UUID can be accepted after the refusal: DiscardTask wrote no permanent receipt.
	p.upload(t, "valid retry", validDuration, http.StatusOK, 1)

	// A bad copy of an accepted workout does not take the accepted one's report away.
	p.upload(t, "bad copy", refusedDuration, http.StatusBadRequest, 1)
}

func TestLostWorkoutReplyKeepsTheOnlyTask(t *testing.T) {
	p := newEarlierHealthPlugin(t)
	p.loseReply = true
	p.upload(t, "reply lost after storing receipt", validDuration, http.StatusServiceUnavailable, 1)
	if !p.receipts[uploadedWorkoutTask] || p.duplicates != 0 {
		t.Fatal("expected a new plugin receipt before the failed reply")
	}
	p.checkRetired(t, false)
	prompt := p.taskPrompt(t)
	p.upload(t, "duplicate after recovery", validDuration, http.StatusOK, 1)
	if p.duplicates != 1 || len(p.named) != 2 || p.named[0] != uploadedWorkoutTask || p.named[1] != uploadedWorkoutTask || p.taskPrompt(t) != prompt {
		t.Fatalf("retry: named=%v duplicates=%d, want one unchanged task", p.named, p.duplicates)
	}
	p.checkRetired(t, false)
}

func TestCorrectedWorkoutReplacesFailedDiscard(t *testing.T) {
	p := newEarlierHealthPlugin(t)
	p.failDiscard = true
	p.upload(t, "refused but discard failed", refusedDuration, http.StatusServiceUnavailable, 1)
	p.checkRetired(t, false)
	if p.receipts[uploadedWorkoutTask] || !strings.Contains(p.taskPrompt(t), `"duration":5`) {
		t.Fatal("expected the refused measurements to remain after the failed discard")
	}
	p.failDiscard = false
	p.store.FailPuts(nil)
	p.upload(t, "corrected report", validDuration, http.StatusOK, 1)
	prompt := p.taskPrompt(t)
	if !p.receipts[uploadedWorkoutTask] || !strings.Contains(prompt, `"duration":3600`) || strings.Contains(prompt, `"duration":5`) {
		t.Fatalf("corrected task has stale measurements: %q", prompt)
	}
	p.upload(t, "bad copy", refusedDuration, http.StatusBadRequest, 1)
	p.upload(t, "different valid copy", "7200", http.StatusOK, 1)
	if p.taskPrompt(t) != prompt || p.duplicates != 1 {
		t.Fatal("an accepted task changed on a later copy")
	}
	p.checkRetired(t, false)
}

func TestFailedWorkoutUploadMakesNoSecondTask(t *testing.T) {
	p := newEarlierHealthPlugin(t)
	p.down = true
	p.upload(t, "plugin down", validDuration, http.StatusServiceUnavailable, 1)
	p.upload(t, "still down", validDuration, http.StatusServiceUnavailable, 1)
	p.down = false
	p.upload(t, "plugin back", validDuration, http.StatusOK, 1)
	if !p.receipts[uploadedWorkoutTask] {
		t.Fatal("the plugin has no receipt")
	}
}

// A deleted report stays deleted, whether this manager deleted it or an earlier one did and left only the plugin's
// receipt; the upload is still accepted.
func TestDeletedWorkoutReportIsNotMadeAgain(t *testing.T) {
	p := newEarlierHealthPlugin(t)
	p.down = true
	p.upload(t, "receipt not written", validDuration, http.StatusServiceUnavailable, 1)
	p.deleteReport(t)
	p.down = false
	p.upload(t, "after deletion", validDuration, http.StatusOK, 0)
	if p.named[1] != uploadedWorkoutTask || !p.receipts[uploadedWorkoutTask] {
		t.Fatalf("named %v, receipts %v", p.named, p.receipts)
	}

	p = newEarlierHealthPlugin(t)
	p.receipts[uploadedWorkoutTask] = true
	for _, step := range []string{"known to the plugin alone", "again"} {
		p.upload(t, step, validDuration, http.StatusOK, 0)
		p.checkRetired(t, true)
	}
	if len(p.tasks) != 2 || len(p.tasks[0]) != 1 || len(p.tasks[1]) != 0 {
		t.Fatalf("tasks seen by the plugin: %v, want the provisional task only once", p.tasks)
	}
}

func TestHistoricalWorkoutDuplicateRetriesDeletionBeforeUpload(t *testing.T) {
	p := newEarlierHealthPlugin(t)
	p.receipts[uploadedWorkoutTask] = true
	p.store.LoseSettles = 1
	p.upload(t, "failed retirement", validDuration, http.StatusServiceUnavailable, 1)
	p.upload(t, "retry deletion", validDuration, http.StatusOK, 0)
	p.checkRetired(t, true)
	if len(p.tasks) != 2 || len(p.tasks[0]) != 1 || len(p.tasks[1]) != 0 {
		t.Fatalf("tasks visible during uploads: %v, want deletion completed before retry", p.tasks)
	}
}

// The current plugin accepts the waiting task through the host. A downgrade must not restore cleanup rights.
func TestUpdatedHealthPluginIsSentNoTask(t *testing.T) {
	p := newEarlierHealthPlugin(t)
	p.down = true
	p.upload(t, "before upgrade", validDuration, http.StatusServiceUnavailable, 1)
	prompt := p.taskPrompt(t)

	p.mu.Lock()
	p.down = false
	p.version = "0.1.22"
	p.mu.Unlock()
	p.upload(t, "current release", validDuration, http.StatusOK, 1)
	if len(p.hostTasks) != 1 || p.hostTasks[0].Created || string(p.hostTasks[0].TaskID) != uploadedWorkoutTask || !p.receipts[uploadedWorkoutTask] {
		t.Fatalf("host tasks %v, receipts %v, want acceptance of the existing task", p.hostTasks, p.receipts)
	}

	if len(p.named) != 2 || p.named[0] != uploadedWorkoutTask || p.named[1] != "" {
		t.Fatalf("named %v, want the old task then no task", p.named)
	}
	if len(p.tasks[1]) != 1 || p.tasks[1][0] != uploadedWorkoutTask {
		t.Fatalf("tasks seen after upgrade %v, want the existing task untouched", p.tasks[1])
	}
	p.mu.Lock()
	p.version = "0.1.17"
	p.mu.Unlock()
	p.upload(t, "bad copy after downgrade", refusedDuration, http.StatusBadRequest, 1)
	p.upload(t, "duplicate after downgrade", validDuration, http.StatusOK, 1)
	if p.duplicates != 1 || p.taskPrompt(t) != prompt {
		t.Fatal("the accepted workout must survive downgrade unchanged")
	}
	p.checkRetired(t, false)
}
