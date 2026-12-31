package healthhost

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"pgregory.net/rapid"
)

const (
	testWorkoutID   = "abcdef01-1234-1234-1234-123456789abc"
	testWorkoutTask = "workout-" + testWorkoutID
	testWorkout     = `{"id":"ABCDEF01-1234-1234-1234-123456789ABC","title":"Run","future":{"keep":true}}`
)

type stubWorkoutTransport struct {
	mu      sync.Mutex
	status  int
	body    string
	methods []string
	paths   []string
	headers []http.Header
	bodies  [][]byte
}

func (t *stubWorkoutTransport) ServeInternalHTTP(w http.ResponseWriter, r *http.Request, _, path string, header http.Header) error {
	return t.respond(w, r, path, header, t.status)
}

func (t *stubWorkoutTransport) respond(w http.ResponseWriter, r *http.Request, path string, header http.Header, status int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.methods = append(t.methods, r.Method)
	t.paths = append(t.paths, path)
	t.headers = append(t.headers, header.Clone())
	var raw []byte
	if r.Body != nil {
		raw, _ = io.ReadAll(r.Body)
	}
	t.bodies = append(t.bodies, raw)
	w.WriteHeader(status)
	_, _ = io.WriteString(w, t.body)
	return nil
}

type workoutRequestIndex struct{}

type workoutResponse struct {
	request     int // index of the caller that received this response
	status      int
	duplicate   bool
	dispatchErr error
	during      func()
}

// stubWorkoutPlugin is an installed plugin that answers each upload with status, and duplicate as an earlier one does.
type stubWorkoutPlugin struct {
	stubWorkoutTransport
	mu          sync.Mutex
	version     string
	missing     bool
	versionErr  error
	duplicate   bool
	dispatchErr error
	during      func() // runs while the upload is with the plugin
	responses   []workoutResponse
	responseAt  int
}

func (p *stubWorkoutPlugin) ExtensionDataSnapshot(_ context.Context, id, _ string, readState bool) (*extwire.ExtensionDataSnapshot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if id != ProviderID || readState {
		return nil, errors.New("asked for something else")
	}
	if p.versionErr != nil || p.missing {
		return nil, p.versionErr
	}
	return &extwire.ExtensionDataSnapshot{Version: p.version}, nil
}

func (p *stubWorkoutPlugin) nextResponse(ctx context.Context) workoutResponse {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.responseAt < len(p.responses) {
		resp := &p.responses[p.responseAt]
		resp.request, _ = ctx.Value(workoutRequestIndex{}).(int)
		p.responseAt++
		return *resp
	}
	return workoutResponse{status: p.status, duplicate: p.duplicate, dispatchErr: p.dispatchErr, during: p.during}
}

func (p *stubWorkoutPlugin) ServeInternalHTTP(w http.ResponseWriter, r *http.Request, _, path string, header http.Header) error {
	resp := p.nextResponse(r.Context())
	if resp.during != nil {
		resp.during()
	}
	if resp.duplicate {
		w.Header().Set("X-Health-Workout-Duplicate", "1")
	}
	err := p.respond(w, r, path, header, resp.status)
	return errors.Join(err, resp.dispatchErr)
}

// answering is a plugin of version that answers every upload with status.
func answering(version string, status int) *stubWorkoutPlugin {
	return &stubWorkoutPlugin{version: version, stubWorkoutTransport: stubWorkoutTransport{status: status}}
}

// stubWorkoutTasks is the schedule: it makes a task unless one is there or its workout is retired.
type stubWorkoutTasks struct {
	mu             sync.Mutex
	there          bool
	retired        bool
	ensureErr      error
	deleteErr      error
	discardErr     error
	asked          [][]string
	deleted        []string
	discarded      []string
	discardExisted []bool
	deleteCtx      error
	discardCtx     error
	deleteExisted  []bool
}

func (s *stubWorkoutTasks) EnsureClaimedTask(_ context.Context, taskID, workoutID, title, activity, report string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, []string{taskID, workoutID, title, activity, report})
	if s.ensureErr != nil {
		return "", false, s.ensureErr
	}
	created := !s.there && !s.retired
	s.there = s.there || created
	return taskID, created, nil
}

func (s *stubWorkoutTasks) DeleteTask(ctx context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleted = append(s.deleted, id)
	s.deleteCtx = ctx.Err()
	existed := s.there
	s.deleteExisted = append(s.deleteExisted, existed)
	if s.deleteErr != nil {
		return false, s.deleteErr
	}
	s.there, s.retired = false, true
	return existed, nil
}

func (s *stubWorkoutTasks) DiscardTask(ctx context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discarded = append(s.discarded, id)
	existed := s.there
	s.discardExisted = append(s.discardExisted, existed)
	s.discardCtx = ctx.Err()
	if s.discardErr != nil {
		return false, s.discardErr
	}
	s.there = false
	return existed, nil
}

func resetWorkoutCleanup(t *testing.T) {
	t.Helper()
	pendingWorkoutMu.Lock()
	clear(pendingWorkoutCleanup)
	pendingWorkoutMu.Unlock()
}

func hasPendingWorkout(taskID string) bool {
	pendingWorkoutMu.Lock()
	defer pendingWorkoutMu.Unlock()
	_, ok := pendingWorkoutCleanup[taskID]
	return ok
}

func boolCount(v bool) int {
	if v {
		return 1
	}
	return 0
}

func submitWorkout(ctx context.Context, p any, s *stubWorkoutTasks, report string) error {
	return NewClaimedWorkouts(p, s, s).SubmitClaimedWorkout(ctx, []byte(report))
}

// Which plugin gets a task made for it: only an official release before 0.1.22, compared as numbers.
func TestWorkoutTaskIsMadeForAnEarlierPluginOnly(t *testing.T) {
	for version, earlier := range map[string]bool{
		"0.1.0": true, "0.1.4": true, "0.1.5": true, "0.1.9": true, "0.1.17": true, "0.1.21": true, "0.0.99": true,
		"0.1.22": false, "0.1.24": false, "0.1.100": false, "0.2.0": false, "0.10.0": false, "1.0.0": false,
		"0.1.21-dev": false, "0.1.3-rc.1": false, "dev": false, "v0.1.4": false, "0.1": false,
	} {
		p, s := answering(version, http.StatusOK), &stubWorkoutTasks{}
		if err := submitWorkout(t.Context(), p, s, testWorkout); err != nil {
			t.Fatalf("%s: %v", version, err)
		}
		wantTask := ""
		if earlier {
			wantTask = testWorkoutTask
		}
		if len(p.paths) != 1 || p.headers[0].Get("X-Health-Workout-Task") != wantTask || (len(s.asked) == 1) != earlier || len(s.deleted) != 0 {
			t.Errorf("%s: %d uploads, task %q, asked %v, deleted %v; want an earlier plugin %v",
				version, len(p.paths), p.headers[0].Get("X-Health-Workout-Task"), s.asked, s.deleted, earlier)
		}
	}
}

// A version that cannot be read is not guessed: the phone sends the report again, and nothing was made or sent.
func TestWorkoutUploadWaitsForThePluginVersion(t *testing.T) {
	for name, p := range map[string]*stubWorkoutPlugin{
		"read failed": {versionErr: errors.New("registry away")}, "not installed": {missing: true}, "empty": {},
	} {
		s := &stubWorkoutTasks{}
		if err := submitWorkout(t.Context(), p, s, testWorkout); err == nil || errors.Is(err, ErrWorkoutRefused) || len(p.paths)+len(s.asked) != 0 {
			t.Errorf("%s: %v, sent %v, asked %v; want a retryable error alone", name, err, p.paths, s.asked)
		}
	}
	transportOnly := struct{ CompatTransport }{&stubWorkoutTransport{status: http.StatusOK}}
	for name, source := range map[string]any{"no plugin": nil, "no version source": transportOnly} {
		if err := submitWorkout(t.Context(), source, &stubWorkoutTasks{}, testWorkout); err == nil || errors.Is(err, ErrWorkoutRefused) {
			t.Errorf("%s: %v, want a retryable error", name, err)
		}
	}
}

// A current plugin gets the upload as it came, and makes and keeps everything itself.
func TestCurrentPluginGetsTheUploadAsItCame(t *testing.T) {
	for status, refused := range map[int]bool{http.StatusOK: false, http.StatusBadRequest: true, http.StatusServiceUnavailable: false, http.StatusNotFound: false} {
		p, s := answering("0.1.22", status), &stubWorkoutTasks{}
		p.duplicate = true
		err := submitWorkout(t.Context(), p, s, `{"id":"workout"}`)
		if (err == nil) != (status == http.StatusOK) || errors.Is(err, ErrWorkoutRefused) != refused {
			t.Errorf("status %d = %v, refused for good %v", status, err, refused)
		}
		if len(p.paths) != 1 || p.methods[0] != http.MethodPost || p.paths[0] != compatInternalPrefix+compatWorkoutsSuffix || string(p.bodies[0]) != `{"id":"workout"}` ||
			p.headers[0].Get(compatMarkerHeader) != "1" || p.headers[0].Get("X-Health-Workout-Task") != "" || len(s.asked)+len(s.deleted) != 0 {
			t.Errorf("status %d: %v %v %q, asked %v, deleted %v", status, p.paths, p.headers, p.bodies, s.asked, s.deleted)
		}
	}
}

// What an earlier plugin's answer does to the task: only one this upload made goes, and only when the plugin refused the
// report or had the workout already.
func TestEarlierPluginAnswerDecidesTheTask(t *testing.T) {
	resetWorkoutCleanup(t)
	away := errors.New("the plugin stopped")
	for name, tc := range map[string]struct {
		status         int
		duplicate      bool
		dispatchErr    error
		there, retired bool
		refused, retry bool
		deletes        bool
	}{
		"accepted":                        {status: 200},
		"accepted, task was there":        {status: 200, there: true},
		"accepted, report was deleted":    {status: 200, retired: true},
		"refused":                         {status: 400, refused: true, deletes: true},
		"refused, task was there":         {status: 400, there: true, refused: true},
		"refused, report was deleted":     {status: 400, retired: true, refused: true},
		"had the workout":                 {status: 200, duplicate: true, deletes: true},
		"had the workout, task was there": {status: 200, duplicate: true, there: true},
		"unavailable":                     {status: 503, retry: true},
		"unknown answer":                  {status: 404, retry: true},
		"not reached":                     {status: 503, dispatchErr: away, retry: true},
	} {
		t.Run(name, func(t *testing.T) {
			resetWorkoutCleanup(t)
			p, s := answering("0.1.17", tc.status), &stubWorkoutTasks{there: tc.there, retired: tc.retired}
			p.duplicate, p.dispatchErr = tc.duplicate, tc.dispatchErr
			err := submitWorkout(t.Context(), p, s, testWorkout+` {"id":"a second value"}`)
			if errors.Is(err, ErrWorkoutRefused) != tc.refused || (err != nil) != (tc.refused || tc.retry) {
				t.Fatalf("err = %v, want refused %v, retry %v", err, tc.refused, tc.retry)
			}
			if want := []string{testWorkoutTask, testWorkoutID, "Run", "", testWorkout}; len(s.asked) != 1 || !slices.Equal(s.asked[0], want) {
				t.Fatalf("asked %q, want %q", s.asked, want)
			}
			if len(p.paths) != 1 || p.headers[0].Get("X-Health-Workout-Task") != testWorkoutTask {
				t.Fatalf("sent %v with %v, want once with the task", p.paths, p.headers)
			}
			if want := !tc.retired && !tc.deletes; s.there != want {
				t.Fatalf("task there %v; want %v", s.there, want)
			}
			wantDelete := tc.deletes && !tc.refused
			wantDiscard := tc.deletes && tc.refused
			if len(s.deleted) != boolCount(wantDelete) || len(s.discarded) != boolCount(wantDiscard) {
				t.Fatalf("deleted %v, discarded %v; want delete=%v discard=%v", s.deleted, s.discarded, wantDelete, wantDiscard)
			}
			if wantRetired := tc.retired || wantDelete; s.retired != wantRetired {
				t.Fatalf("retired receipt %v; want %v", s.retired, wantRetired)
			}
		})
	}
}

// Without a workout id there is no task to name, and every plugin refuses such a report for good.
func TestUnreadableWorkoutMakesNoTask(t *testing.T) {
	for _, report := range []string{``, `{`, `null`, `[]`, `{}`, `{"id":7}`, `{"id":"workout"}`, `{"id":"` + testWorkoutID + `x"}`,
		`{"id":"` + testWorkoutID + `","title":7}`} {
		p, s := answering("0.1.17", http.StatusOK), &stubWorkoutTasks{}
		if err := submitWorkout(t.Context(), p, s, report); !errors.Is(err, ErrWorkoutRefused) || len(p.paths)+len(s.asked) != 0 {
			t.Errorf("%s: %v, sent %v, asked %v", report, err, p.paths, s.asked)
		}
	}
}

func TestWorkoutTaskFailuresAreRetryable(t *testing.T) {
	resetWorkoutCleanup(t)
	p, s := answering("0.1.17", http.StatusOK), &stubWorkoutTasks{ensureErr: errors.New("schedule away")}
	if err := submitWorkout(t.Context(), p, s, testWorkout); !errors.Is(err, s.ensureErr) || len(p.paths) != 0 {
		t.Fatalf("task not made: %v, sent %v", err, p.paths)
	}
	// The phone would drop a refused report for good, and the task would stay.
	p, s = answering("0.1.17", http.StatusBadRequest), &stubWorkoutTasks{discardErr: errors.New("disk full")}
	if err := submitWorkout(t.Context(), p, s, testWorkout); !errors.Is(err, s.discardErr) || errors.Is(err, ErrWorkoutRefused) {
		t.Fatalf("task not discarded: %v", err)
	}
	if pendingWorkout(testWorkoutTask) != workoutPendingDiscard {
		t.Fatal("a failed discard must remain pending for retry")
	}
	// The phone hung up while the plugin answered: the unused task still goes.
	resetWorkoutCleanup(t)
	ctx, cancel := context.WithCancel(t.Context())
	p, s = answering("0.1.17", http.StatusBadRequest), &stubWorkoutTasks{}
	p.during = cancel
	if err := submitWorkout(ctx, p, s, testWorkout); !errors.Is(err, ErrWorkoutRefused) || s.there || s.discardCtx != nil {
		t.Fatalf("after a hang-up: %v, task left %v, discard context %v", err, s.there, s.discardCtx)
	}
}

// An earlier upload holds the exclusive gate. Current-plugin uploads wait for it, but current uploads share the read
// gate with each other; an upload waiting for the write gate can be given up.
func TestEarlierPluginUploadsTakeTurns(t *testing.T) {
	resetWorkoutCleanup(t)
	s := &stubWorkoutTasks{}
	sent, release := make(chan struct{}), make(chan struct{})
	first := answering("0.1.17", http.StatusOK)
	first.during = func() { close(sent); <-release }
	done := make(chan error, 1)
	go func() { done <- submitWorkout(t.Context(), first, s, testWorkout) }()
	<-sent

	gone, cancel := context.WithCancel(t.Context())
	cancel()
	second := answering("0.1.17", http.StatusOK)
	if err := submitWorkout(gone, second, s, testWorkout); !errors.Is(err, context.Canceled) || len(s.asked) != 1 || len(second.paths) != 0 {
		t.Errorf("second upload = %v, asked %v, sent %v; want it to wait for the first", err, s.asked, second.paths)
	}

	current := answering("0.1.22", http.StatusOK)
	currentDone := make(chan error, 1)
	go func() { currentDone <- submitWorkout(t.Context(), current, s, testWorkout) }()
	waitForGateState(t, workoutUploads, func() bool { return workoutUploads.readWaiters == 1 })
	if len(current.paths) != 0 || len(s.asked) != 1 {
		t.Fatalf("current upload entered while an old upload was active: sent %v, asked %v", current.paths, s.asked)
	}

	currentCancel, cancelCurrent := context.WithCancel(t.Context())
	cancelCurrent()
	canceledCurrent := answering("0.1.22", http.StatusOK)
	if err := submitWorkout(currentCancel, canceledCurrent, s, testWorkout); !errors.Is(err, context.Canceled) || len(canceledCurrent.paths) != 0 {
		t.Fatalf("canceled current upload = %v, sent %v; want cancellation while waiting", err, canceledCurrent.paths)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-currentDone; err != nil || len(current.paths) != 1 || current.headers[0].Get("X-Health-Workout-Task") != "" {
		t.Fatalf("current upload after the old one = %v, sent %v", err, current.paths)
	}
	if err := submitWorkout(t.Context(), second, s, testWorkout); err != nil || len(s.asked) != 2 || len(second.paths) != 1 {
		t.Fatalf("the next old upload = %v, asked %v, sent %v", err, s.asked, second.paths)
	}
	if len(s.deleted) != 0 || len(s.discarded) != 0 {
		t.Fatalf("accepted tasks were removed: deleted %v discarded %v", s.deleted, s.discarded)
	}
}

func waitForGateState(t *testing.T, g *workoutUploadGate, match func() bool) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	expired := false
	timer := time.AfterFunc(3*time.Second, func() {
		g.mu.Lock()
		expired = true
		g.cond.Broadcast()
		g.mu.Unlock()
	})
	defer timer.Stop()
	for !match() {
		if expired {
			t.Fatal("timed out waiting for the upload gate")
		}
		g.cond.Wait()
	}
}

// Current-plugin uploads share the read lock and can both be inside the plugin at once.
func TestCurrentPluginUploadsShareReadGate(t *testing.T) {
	resetWorkoutCleanup(t)
	s := &stubWorkoutTasks{there: true}
	markPendingWorkout(testWorkoutTask, workoutPendingUnknown)
	const otherTask = "workout-abcdef01-1234-1234-1234-123456789abd"
	markPendingWorkout(otherTask, workoutPendingUnknown)
	defer resetWorkoutCleanup(t)
	p := answering("0.1.22", http.StatusOK)
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	p.during = func() {
		entered <- struct{}{}
		<-release
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- submitWorkout(t.Context(), p, s, testWorkout)
		}()
	}
	for range 2 {
		<-entered
	}
	if len(s.asked) != 0 {
		t.Fatalf("current plugin uploads created tasks: %v", s.asked)
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(p.paths) != 2 || len(s.deleted)+len(s.discarded) != 0 {
		t.Fatalf("paths=%v deleted=%v discarded=%v", p.paths, s.deleted, s.discarded)
	}
	if hasPendingWorkout(testWorkoutTask) || pendingWorkout(otherTask) != workoutPendingUnknown {
		t.Fatal("current uploads must clear only the accepted workout")
	}
}

func TestFailedCurrentUploadKeepsPendingCleanup(t *testing.T) {
	resetWorkoutCleanup(t)
	defer resetWorkoutCleanup(t)
	s := &stubWorkoutTasks{there: true}
	markPendingWorkout(testWorkoutTask, workoutPendingUnknown)
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusBadRequest} {
		err := submitWorkout(t.Context(), answering("0.1.22", status), s, testWorkout)
		if err == nil || pendingWorkout(testWorkoutTask) != workoutPendingUnknown {
			t.Fatalf("status %d: err=%v pending=%v", status, err, pendingWorkout(testWorkoutTask))
		}
	}
}

// receiptPlugin keeps receipts as an earlier plugin does.
type receiptPlugin struct {
	mu   sync.Mutex
	kept map[string]bool
}

func (*receiptPlugin) ExtensionDataSnapshot(context.Context, string, string, bool) (*extwire.ExtensionDataSnapshot, error) {
	return &extwire.ExtensionDataSnapshot{Version: "0.1.17"}, nil
}

func (p *receiptPlugin) ServeInternalHTTP(w http.ResponseWriter, _ *http.Request, _, _ string, header http.Header) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	id := strings.TrimPrefix(header.Get("X-Health-Workout-Task"), "workout-")
	if p.kept[id] {
		w.Header().Set("X-Health-Workout-Duplicate", "1")
	}
	p.kept[id] = true
	w.WriteHeader(http.StatusOK)
	return nil
}

// One workout uploaded many times at once keeps the one task it got.
func TestTogetherUploadsKeepTheWorkoutTask(t *testing.T) {
	resetWorkoutCleanup(t)
	for range 50 {
		p, s := &receiptPlugin{kept: map[string]bool{}}, &stubWorkoutTasks{}
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if err := submitWorkout(t.Context(), p, s, testWorkout); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if !s.there || len(s.deleted) != 0 {
			t.Fatalf("task there %v, deleted %v", s.there, s.deleted)
		}
	}
}

// A 400 refusal discards only the unaccepted task and writes no permanent receipt, so a corrected report can create
// the same UUID's task again.
func TestRefusedWorkoutCanBeRetriedWithAValidReport(t *testing.T) {
	resetWorkoutCleanup(t)
	s := &stubWorkoutTasks{}
	p := answering("0.1.17", http.StatusBadRequest)
	if err := submitWorkout(t.Context(), p, s, testWorkout); !errors.Is(err, ErrWorkoutRefused) {
		t.Fatalf("refusal = %v", err)
	}
	if s.there || s.retired || len(s.discarded) != 1 || len(s.deleted) != 0 {
		t.Fatalf("after refusal: there=%v retired=%v discarded=%v deleted=%v", s.there, s.retired, s.discarded, s.deleted)
	}

	p.status = http.StatusOK
	if err := submitWorkout(t.Context(), p, s, testWorkout); err != nil {
		t.Fatalf("valid retry = %v", err)
	}
	if !s.there || s.retired || len(s.asked) != 2 || len(s.discarded) != 1 || len(s.deleted) != 0 {
		t.Fatalf("after valid retry: there=%v retired=%v asked=%d discarded=%v deleted=%v",
			s.there, s.retired, len(s.asked), s.discarded, s.deleted)
	}
}

// A retry cannot distinguish a lost reply from an older receipt. Only a refusal can discard this task.
func TestPendingWorkoutAfterLostReply(t *testing.T) {
	for _, duplicate := range []bool{true, false} {
		resetWorkoutCleanup(t)
		s := &stubWorkoutTasks{}
		p := answering("0.1.17", http.StatusServiceUnavailable)
		for range 2 {
			err := submitWorkout(t.Context(), p, s, testWorkout)
			if err == nil || errors.Is(err, ErrWorkoutRefused) || !s.there || pendingWorkout(testWorkoutTask) != workoutPendingUnknown {
				t.Fatalf("503: err=%v there=%v pending=%v", err, s.there, pendingWorkout(testWorkoutTask))
			}
		}
		if duplicate {
			p.status, p.duplicate = http.StatusOK, true
			if err := submitWorkout(t.Context(), p, s, testWorkout); err != nil || !s.there || hasPendingWorkout(testWorkoutTask) {
				t.Fatalf("duplicate after 503: err=%v there=%v pending=%v", err, s.there, pendingWorkout(testWorkoutTask))
			}
		}
		p.status, p.duplicate = http.StatusBadRequest, false
		if err := submitWorkout(t.Context(), p, s, testWorkout); !errors.Is(err, ErrWorkoutRefused) {
			t.Fatalf("refusal = %v", err)
		}
		if s.there != duplicate || s.retired || len(s.deleted) != 0 || len(s.discarded) != boolCount(!duplicate) || hasPendingWorkout(testWorkoutTask) {
			t.Fatalf("duplicate=%v: there=%v retired=%v deleted=%v discarded=%v pending=%v",
				duplicate, s.there, s.retired, s.deleted, s.discarded, pendingWorkout(testWorkoutTask))
		}
	}
}

// A confirmed cleanup runs before the next ensure or upload, even when the new report would be accepted.
func TestFailedWorkoutCleanupIsRetried(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		state  pendingWorkoutState
	}{
		{"refused", http.StatusBadRequest, workoutPendingDiscard},
		{"historical duplicate", http.StatusOK, workoutPendingDelete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetWorkoutCleanup(t)
			cleanupErr := errors.New("schedule is away")
			s := &stubWorkoutTasks{deleteErr: cleanupErr, discardErr: cleanupErr}
			p := answering("0.1.17", tc.status)
			retire := tc.state == workoutPendingDelete
			p.duplicate = retire
			for range 2 {
				if err := submitWorkout(t.Context(), p, s, testWorkout); !errors.Is(err, cleanupErr) || errors.Is(err, ErrWorkoutRefused) {
					t.Fatalf("cleanup = %v, want retryable error", err)
				}
				if !s.there || s.retired || pendingWorkout(testWorkoutTask) != tc.state || len(s.asked) != 1 || len(p.paths) != 1 {
					t.Fatalf("failed cleanup: there=%v retired=%v pending=%v ensures=%d uploads=%d",
						s.there, s.retired, pendingWorkout(testWorkoutTask), len(s.asked), len(p.paths))
				}
				p.status, p.duplicate = http.StatusOK, false
			}
			s.deleteErr, s.discardErr = nil, nil
			if err := submitWorkout(t.Context(), p, s, testWorkout); err != nil {
				t.Fatalf("retry = %v", err)
			}
			if s.there == retire || s.retired != retire || hasPendingWorkout(testWorkoutTask) ||
				len(s.asked) != 2 || len(p.paths) != 2 || len(s.deleted) != 3*boolCount(retire) || len(s.discarded) != 3*boolCount(!retire) {
				t.Fatalf("retry: there=%v retired=%v pending=%v ensures=%d uploads=%d deleted=%v discarded=%v",
					s.there, s.retired, pendingWorkout(testWorkoutTask), len(s.asked), len(p.paths), s.deleted, s.discarded)
			}
		})
	}
}

// An old upload waiting for the exclusive gate rechecks the installed version after acquiring it. If the plugin was
// updated while it waited, it takes the current-plugin path without making or naming a task.
func TestWaitingOldUploadRechecksVersionAfterUpgrade(t *testing.T) {
	resetWorkoutCleanup(t)
	s := &stubWorkoutTasks{}
	p := answering("0.1.17", http.StatusOK)
	oldDone := make(chan error, 1)

	if err := workoutUploads.writeLock(t.Context()); err != nil {
		t.Fatal(err)
	}
	go func() { oldDone <- submitWorkout(t.Context(), p, s, testWorkout) }()
	waitForGateState(t, workoutUploads, func() bool { return workoutUploads.writeWaiters == 1 })

	p.mu.Lock()
	p.version = "0.1.22"
	p.mu.Unlock()
	workoutUploads.writeUnlock()

	if err := <-oldDone; err != nil {
		t.Fatalf("old upload after upgrade = %v", err)
	}
	if len(p.paths) != 1 || p.headers[0].Get("X-Health-Workout-Task") != "" || len(s.asked) != 0 {
		t.Fatalf("upgraded path: paths=%v headers=%v asked=%v", p.paths, p.headers, s.asked)
	}
}

// The exact in-place switch while an old request is in flight keeps the current request behind the old writer and
// prevents either request from using the other's task outcome.
func TestUpgradeDuringOldUploadBlocksCurrentUpload(t *testing.T) {
	resetWorkoutCleanup(t)
	s := &stubWorkoutTasks{}
	p := answering("0.1.17", http.StatusOK)
	sent, release := make(chan struct{}), make(chan struct{})
	p.during = func() { close(sent); <-release }
	oldDone := make(chan error, 1)
	go func() { oldDone <- submitWorkout(t.Context(), p, s, testWorkout) }()
	<-sent

	p.mu.Lock()
	p.version = "0.1.22"
	p.during = nil
	p.mu.Unlock()

	currentDone := make(chan error, 1)
	go func() { currentDone <- submitWorkout(t.Context(), p, s, testWorkout) }()
	waitForGateState(t, workoutUploads, func() bool { return workoutUploads.readWaiters == 1 })
	if len(p.paths) != 0 {
		t.Fatalf("current upload entered while the old upload owned the gate: %v", p.paths)
	}

	close(release)
	if err := <-oldDone; err != nil {
		t.Fatal(err)
	}
	if err := <-currentDone; err != nil {
		t.Fatal(err)
	}
	if len(p.paths) != 2 || p.headers[0].Get("X-Health-Workout-Task") != testWorkoutTask || p.headers[1].Get("X-Health-Workout-Task") != "" {
		t.Fatalf("headers %v, want old task then no task", p.headers)
	}
	if len(s.asked) != 1 || len(s.deleted)+len(s.discarded) != 0 {
		t.Fatalf("task writes %v, cleanup %v/%v", s.asked, s.deleted, s.discarded)
	}
}

// Match outcomes to callers in dispatch order. An old upload runs alone, so this order also tells us
// whether a duplicate was the first answer for a task or followed an uncertain delivery.
func TestWorkoutUploadGateProperty(t *testing.T) {
	defer resetWorkoutCleanup(t)
	rapid.Check(t, func(rt *rapid.T) {
		resetWorkoutCleanup(t)
		s := &stubWorkoutTasks{}
		initialOld := rapid.Bool().Draw(rt, "initial-old")
		seeded := rapid.Bool().Draw(rt, "seeded-task")
		failCleanup := rapid.Bool().Draw(rt, "fail-cleanup")
		switchDuring := rapid.Bool().Draw(rt, "switch-during-first-response")
		uploads := rapid.IntRange(2, 12).Draw(rt, "uploads")
		s.there = seeded

		p := answering("0.1.22", http.StatusOK)
		if initialOld {
			p.version = "0.1.17"
		}
		statuses := []int{http.StatusOK, http.StatusBadRequest, http.StatusServiceUnavailable}
		p.responses = make([]workoutResponse, uploads)
		for i := range p.responses {
			status := statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, "status")]
			p.responses[i] = workoutResponse{
				status:    status,
				duplicate: status == http.StatusOK && rapid.Bool().Draw(rt, "duplicate"),
			}
		}
		if switchDuring && initialOld {
			p.responses[0].during = func() {
				p.mu.Lock()
				p.version = "0.1.22"
				p.mu.Unlock()
			}
		}
		cleanupErr := errors.New("schedule unavailable")
		if failCleanup {
			s.deleteErr = cleanupErr
			s.discardErr = cleanupErr
		}

		cancelIndex := -1
		if rapid.Bool().Draw(rt, "cancel-one") {
			cancelIndex = rapid.IntRange(0, uploads-1).Draw(rt, "cancel-index")
		}
		var wg sync.WaitGroup
		errs := make([]error, uploads)
		for i := range uploads {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				ctx := context.WithValue(t.Context(), workoutRequestIndex{}, i)
				if i == cancelIndex {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				errs[i] = submitWorkout(ctx, p, s, testWorkout)
			}(i)
		}
		wg.Wait()

		sent := make([]bool, uploads)
		there, accepted, retired := seeded, seeded, false
		var blocked bool
		var ensures, deletes, discards int
		for i, resp := range p.responses[:p.responseAt] {
			j := resp.request
			if sent[j] || j == cancelIndex || blocked {
				rt.Fatalf("unexpected dispatch %d to caller %d (canceled=%d, cleanup blocked=%v)", i, j, cancelIndex, blocked)
			}
			sent[j] = true
			old := initialOld && (i == 0 || !switchDuring)
			ensures += boolCount(old)
			fresh := old && !there && !retired
			there = there || fresh
			discard := old && resp.status == http.StatusBadRequest && there && !accepted
			remove := fresh && resp.duplicate
			discards += boolCount(discard)
			deletes += boolCount(remove)
			err := errs[j]
			switch {
			case failCleanup && (discard || remove):
				if !errors.Is(err, cleanupErr) || errors.Is(err, ErrWorkoutRefused) {
					rt.Fatalf("caller %d: cleanup failure returned %v", j, err)
				}
				blocked = !switchDuring
			case resp.status == http.StatusBadRequest:
				if !errors.Is(err, ErrWorkoutRefused) {
					rt.Fatalf("caller %d: refusal returned %v", j, err)
				}
				there = there && !discard
			case resp.status == http.StatusServiceUnavailable:
				if err == nil || !strings.Contains(err.Error(), "status 503") || errors.Is(err, ErrWorkoutRefused) {
					rt.Fatalf("caller %d: 503 returned %v", j, err)
				}
			case resp.status == http.StatusOK:
				if err != nil {
					rt.Fatalf("caller %d: success (duplicate=%v) returned %v", j, resp.duplicate, err)
				}
				retired = retired || remove
				there = there && !remove
				accepted = there
			}
		}
		for i, err := range errs {
			switch {
			case i == cancelIndex:
				if !errors.Is(err, context.Canceled) {
					rt.Fatalf("canceled caller %d returned %v", i, err)
				}
			case !sent[i]:
				if !blocked || !errors.Is(err, cleanupErr) || errors.Is(err, ErrWorkoutRefused) {
					rt.Fatalf("caller %d skipped dispatch with %v (cleanup blocked=%v)", i, err, blocked)
				}
				if deletes > 0 {
					deletes++
				} else {
					discards++
				}
			}
		}
		if len(p.paths) != p.responseAt || len(s.asked) != ensures {
			rt.Fatalf("uploads=%d ensures=%d, want %d %d", len(p.paths), len(s.asked), p.responseAt, ensures)
		}
		if seeded && (!s.there || len(s.deleted)+len(s.discarded) != 0) {
			rt.Fatalf("pre-existing task changed: there=%v deleted=%v discarded=%v", s.there, s.deleted, s.discarded)
		}
		if s.there != there || s.retired != retired || len(s.deleted) != deletes || len(s.discarded) != discards {
			rt.Fatalf("there=%v retired=%v deletes=%d discards=%d, want %v %v %d %d after %+v",
				s.there, s.retired, len(s.deleted), len(s.discarded), there, retired, deletes, discards, p.responses[:p.responseAt])
		}
		if slices.Contains(s.deleteExisted, false) || slices.Contains(s.discardExisted, false) {
			rt.Fatal("cleanup ran without a task")
		}
	})
}

func gateResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("waiter did not return while the original lock was held")
		return nil
	}
}

func TestCancelledWriteWaiterWakesWaitingReader(t *testing.T) {
	g := newWorkoutUploadGate()
	if err := g.readLock(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer g.readUnlock() // No unlock broadcast until the queued reader has entered.

	writeCtx, cancelWrite := context.WithCancel(t.Context())
	defer cancelWrite()
	writeDone := make(chan error, 1)
	go func() { writeDone <- g.writeLock(writeCtx) }()
	waitForGateState(t, g, func() bool { return g.writeWaiters == 1 })

	readDone := make(chan error, 1)
	go func() { readDone <- g.readLock(t.Context()) }()
	waitForGateState(t, g, func() bool { return g.readWaiters == 1 })

	cancelWrite()
	if err := gateResult(t, writeDone); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled writeLock = %v", err)
	}
	if err := gateResult(t, readDone); err != nil {
		t.Fatalf("waiting readLock = %v", err)
	}
	g.readUnlock()
}

func TestCancelledWorkoutWaitersReturnWhileWriterHoldsGate(t *testing.T) {
	for _, kind := range []string{"read", "write"} {
		t.Run(kind, func(t *testing.T) {
			g := newWorkoutUploadGate()
			if err := g.writeLock(t.Context()); err != nil {
				t.Fatal(err)
			}
			defer g.writeUnlock()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			if kind == "read" {
				go func() { done <- g.readLock(ctx) }()
				waitForGateState(t, g, func() bool { return g.readWaiters == 1 })
			} else {
				go func() { done <- g.writeLock(ctx) }()
				waitForGateState(t, g, func() bool { return g.writeWaiters == 1 })
			}
			cancel()
			if err := gateResult(t, done); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled %s waiter = %v", kind, err)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if !g.writer || g.writeWaiters != 0 || g.readWaiters != 0 {
				t.Fatalf("writer=%v writeWaiters=%d readWaiters=%d", g.writer, g.writeWaiters, g.readWaiters)
			}
		})
	}
}
