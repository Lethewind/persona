package healthhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const compatWorkoutsSuffix = "/assistant/health/workouts"

// ErrWorkoutRefused is the plugin's permanent refusal of a report.
var ErrWorkoutRefused = errors.New("health workout report refused")

var errWorkoutPluginUnknown = errors.New("the claimed Health plugin's version is unavailable")

// ClaimedWorkouts hands workout uploads to the claimed Health plugin, which checks them, asks for their task and keeps
// their receipts.
type ClaimedWorkouts struct {
	transport CompatTransport
	installed installedPlugin
	tasks     workoutTasks
	schedule  taskSchedule
}

type installedPlugin interface {
	ExtensionDataSnapshot(ctx context.Context, id, stateFile string, readState bool) (*extwire.ExtensionDataSnapshot, error)
}

// workoutTasks makes or finds a workout's report task and says whether it made one. It returns without the schedule's
// lock (assistant/workouts).
type workoutTasks interface {
	EnsureClaimedTask(ctx context.Context, taskID, workoutID, title, activity, report string) (string, bool, error)
}

// taskSchedule deletes a report task once its workout is on record, so no later upload makes it again.
// DiscardTask removes an unaccepted task without writing the permanent workout receipt.
type taskSchedule interface {
	DeleteTask(ctx context.Context, taskID string) (bool, error)
	DiscardTask(ctx context.Context, taskID string) (bool, error)
}

// NewClaimedWorkouts adapts the extension manager when the composition provides one. Without it every upload fails
// retryably instead of acknowledging one that was not stored. tasks and schedule serve only an earlier plugin.
func NewClaimedWorkouts(source any, tasks workoutTasks, schedule taskSchedule) ClaimedWorkouts {
	transport, _ := source.(CompatTransport)
	installed, _ := source.(installedPlugin)
	return ClaimedWorkouts{transport: transport, installed: installed, tasks: tasks, schedule: schedule}
}

// SubmitClaimedWorkout answers nil once the plugin has the report's task and receipt.
func (c ClaimedWorkouts) SubmitClaimedWorkout(ctx context.Context, report []byte) error {
	if c.transport == nil {
		return errors.New("claimed Health workout transport is unavailable")
	}
	needsTask, err := c.pluginNeedsWorkoutTask(ctx)
	if err != nil {
		return err
	}
	for {
		if needsTask {
			if err := workoutUploads.writeLock(ctx); err != nil {
				return err
			}
			needsTask, err = c.pluginNeedsWorkoutTask(ctx)
			if err != nil {
				workoutUploads.writeUnlock()
				return err
			}
			if needsTask {
				err = c.submitWithWorkoutTask(ctx, report)
				workoutUploads.writeUnlock()
				return err
			}
			workoutUploads.writeUnlock()
			continue
		}

		if err := workoutUploads.readLock(ctx); err != nil {
			return err
		}
		needsTask, err = c.pluginNeedsWorkoutTask(ctx)
		if err != nil {
			workoutUploads.readUnlock()
			return err
		}
		if needsTask {
			workoutUploads.readUnlock()
			continue
		}
		_, err = c.forward(ctx, report, "")
		if err == nil {
			clearAcceptedWorkout(report)
		}
		workoutUploads.readUnlock()
		return err
	}
}

// forward sends report once, naming taskID when there is one, and says whether the plugin already had its receipt.
func (c ClaimedWorkouts) forward(ctx context.Context, report []byte, taskID string) (duplicate bool, err error) {
	req, err := newCompatRequest(ctx, http.MethodPost, compatWorkoutsSuffix, bytes.NewReader(report))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if taskID != "" {
		req.Header.Set(compatWorkoutTaskHeader, taskID)
	}
	answer := httptest.NewRecorder()
	if err := dispatchCompat(c.transport, answer, req, compatWorkoutsSuffix); err != nil {
		return false, err
	}
	switch answer.Code {
	case http.StatusOK:
		return answer.Header().Get(compatWorkoutDuplicateHeader) == "1", nil
	case http.StatusBadRequest:
		return false, ErrWorkoutRefused
	}
	return false, fmt.Errorf("health workout upload failed: status %d", answer.Code)
}

// The rest serves a Health plugin before 0.1.22, the first release that asks for a report's task itself (#50667). An
// earlier one answers 503 to an upload that names no task, and it is not updated before the owner confirms its new
// permissions.

const (
	compatWorkoutTaskHeader      = "X-Health-Workout-Task"
	compatWorkoutDuplicateHeader = "X-Health-Workout-Duplicate"

	workoutTaskCleanupTimeout = 10 * time.Second
)

// workoutUploadGate admits current plugins concurrently with a read lock and serializes pre-0.1.22 uploads with an
// exclusive write lock. A writer waiting for old-plugin work blocks new readers so it cannot starve. Lock waits honor
// the request context; the schedule's own mutex is not part of this gate.
type workoutUploadGate struct {
	mu           sync.Mutex
	cond         *sync.Cond
	readers      int
	readWaiters  int
	writer       bool
	writeWaiters int
}

func newWorkoutUploadGate() *workoutUploadGate {
	g := &workoutUploadGate{}
	g.cond = sync.NewCond(&g.mu)
	return g
}

// Take the waiter's lock so cancellation cannot broadcast between its context check and Wait.
func (g *workoutUploadGate) wakeOnCancel() {
	g.mu.Lock()
	g.cond.Broadcast()
	g.mu.Unlock()
}

func (g *workoutUploadGate) readLock(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.readWaiters++
	g.cond.Broadcast()
	defer func() {
		g.readWaiters--
	}()
	stop := context.AfterFunc(ctx, g.wakeOnCancel)
	defer stop()
	for g.writer || g.writeWaiters > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		g.cond.Wait()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	g.readers++
	return nil
}

func (g *workoutUploadGate) readUnlock() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.readers--
	g.cond.Broadcast()
}

func (g *workoutUploadGate) writeLock(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.writeWaiters++
	g.cond.Broadcast()
	stop := context.AfterFunc(ctx, g.wakeOnCancel)
	defer stop()
	for g.writer || g.readers > 0 {
		if err := ctx.Err(); err != nil {
			g.writeWaiters--
			g.cond.Broadcast()
			return err
		}
		g.cond.Wait()
	}
	if err := ctx.Err(); err != nil {
		g.writeWaiters--
		g.cond.Broadcast()
		return err
	}
	g.writeWaiters--
	g.writer = true
	return nil
}

func (g *workoutUploadGate) writeUnlock() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.writer = false
	g.cond.Broadcast()
}

// The zero value means the task has no pending entry.
type pendingWorkoutState struct{ kind uint8 }

var (
	workoutPendingUnknown = pendingWorkoutState{kind: 1} // The plugin may have saved its receipt before the reply was lost.
	workoutPendingDiscard = pendingWorkoutState{kind: 2} // The plugin refused the report and discarding its task failed.
	workoutPendingDelete  = pendingWorkoutState{kind: 3} // The first upload found a prior receipt and deletion failed.
)

var (
	pluginMakesWorkoutTask = extension.Version{Major: 0, Minor: 1, Patch: 22}
	compatWorkoutUUID      = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

	// workoutUploadGate coordinates uploads across every ClaimedWorkouts: the composition makes one per request.
	workoutUploads = newWorkoutUploadGate()

	// Only the exclusive uploader adds entries. Current uploads can clear them concurrently under the read gate.
	pendingWorkoutMu      sync.Mutex
	pendingWorkoutCleanup = map[string]pendingWorkoutState{}
)

func pendingWorkout(taskID string) pendingWorkoutState {
	pendingWorkoutMu.Lock()
	defer pendingWorkoutMu.Unlock()
	return pendingWorkoutCleanup[taskID]
}

func markPendingWorkout(taskID string, state pendingWorkoutState) {
	pendingWorkoutMu.Lock()
	defer pendingWorkoutMu.Unlock()
	pendingWorkoutCleanup[taskID] = state
}

func clearPendingWorkout(taskID string) {
	pendingWorkoutMu.Lock()
	defer pendingWorkoutMu.Unlock()
	delete(pendingWorkoutCleanup, taskID)
}

// A current plugin can accept a task left by an earlier release. Only look up its ID while work is pending.
func clearAcceptedWorkout(report []byte) {
	pendingWorkoutMu.Lock()
	empty := len(pendingWorkoutCleanup) == 0
	pendingWorkoutMu.Unlock()
	if empty {
		return
	}
	var named struct{ ID string }
	if json.NewDecoder(bytes.NewReader(report)).Decode(&named) == nil {
		clearPendingWorkout("workout-" + strings.ToLower(named.ID))
	}
}

// pluginNeedsWorkoutTask is the one place that tells an earlier plugin by its installed version. A build without an
// official release's version is taken as current; a version that cannot be read is a retryable error, never a guess.
//
// Deprecated: health.pre-0.1.22-workout-upload. Remove when Health plugins before 0.1.22 leave the support window.
func (c ClaimedWorkouts) pluginNeedsWorkoutTask(ctx context.Context) (bool, error) {
	if c.installed == nil {
		return false, errWorkoutPluginUnknown
	}
	snapshot, err := c.installed.ExtensionDataSnapshot(ctx, ProviderID, "", false)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errWorkoutPluginUnknown, err)
	}
	if snapshot == nil || snapshot.Version == "" {
		return false, errWorkoutPluginUnknown
	}
	version, err := extension.ParseVersion(snapshot.Version)
	if err != nil || version.Pre != "" {
		return false, nil
	}
	return version.Compare(pluginMakesWorkoutTask) < 0, nil
}

// submitWithWorkoutTask holds the upload write gate, but releases the schedule's lock before sending the report.
// Only a duplicate on a newly created task proves that the receipt predates this upload. After a lost reply the
// receipt could belong to the task we kept, so a duplicate on retry must leave that task in place.
//
// Deprecated: health.pre-0.1.22-workout-upload. Remove when Health plugins before 0.1.22 leave the support window.
func (c ClaimedWorkouts) submitWithWorkoutTask(ctx context.Context, report []byte) error {
	var first json.RawMessage
	var named struct{ ID, Title string }
	if json.NewDecoder(bytes.NewReader(report)).Decode(&first) != nil || json.Unmarshal(first, &named) != nil {
		return ErrWorkoutRefused
	}
	workoutID := strings.ToLower(named.ID)
	if !compatWorkoutUUID.MatchString(workoutID) {
		return ErrWorkoutRefused
	}
	taskID := "workout-" + workoutID
	prevState := pendingWorkout(taskID)
	if prevState == workoutPendingDiscard || prevState == workoutPendingDelete {
		// EnsureClaimedTask reuses an existing task verbatim, including a refused report's measurements.
		if err := c.removeWorkoutTask(ctx, taskID, prevState == workoutPendingDelete); err != nil {
			return err
		}
	}
	taskID, created, err := c.tasks.EnsureClaimedTask(ctx, taskID, workoutID, named.Title, "", string(first))
	if err != nil {
		return err
	}
	duplicate, err := c.forward(ctx, report, taskID)
	if errors.Is(err, ErrWorkoutRefused) {
		if created || prevState == workoutPendingUnknown {
			return c.discardUnconfirmedWorkoutTask(ctx, taskID, err)
		}
		return err
	}
	if err != nil {
		if created {
			markPendingWorkout(taskID, workoutPendingUnknown)
		}
		return err
	}
	if duplicate && created {
		return c.deleteUnconfirmedWorkoutTask(ctx, taskID)
	}
	clearPendingWorkout(taskID)
	return nil
}

// discardUnconfirmedWorkoutTask removes a report the plugin permanently refused. DiscardTask deliberately writes no
// workout receipt, so a corrected report with the same UUID can still create its task.
func (c ClaimedWorkouts) discardUnconfirmedWorkoutTask(ctx context.Context, taskID string, refused error) error {
	if removeErr := c.removeWorkoutTask(ctx, taskID, false); removeErr != nil {
		return removeErr
	}
	return refused
}

// deleteUnconfirmedWorkoutTask removes a task after the plugin already has the report. DeleteTask keeps the permanent
// receipt so an old hub's deleted report cannot be recreated.
func (c ClaimedWorkouts) deleteUnconfirmedWorkoutTask(ctx context.Context, taskID string) error {
	return c.removeWorkoutTask(ctx, taskID, true)
}

// removeWorkoutTask uses a detached cleanup context bounded to workoutTaskCleanupTimeout. The deadline applies to the
// cleanup call and the I/O that honors it; it does not interrupt an uncancellable wait for the schedule mutex, and
// SaveLocked has its own five-second context. A failed removal stays pending for the next upload.
func (c ClaimedWorkouts) removeWorkoutTask(ctx context.Context, taskID string, keepReceipt bool) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), workoutTaskCleanupTimeout)
	defer cancel()
	var removeErr error
	if keepReceipt {
		_, removeErr = c.schedule.DeleteTask(cleanup, taskID)
	} else {
		_, removeErr = c.schedule.DiscardTask(cleanup, taskID)
	}
	if removeErr != nil {
		state := workoutPendingDiscard
		if keepReceipt {
			state = workoutPendingDelete
		}
		markPendingWorkout(taskID, state)
		return fmt.Errorf("remove the unused workout task: %w", removeErr)
	}
	clearPendingWorkout(taskID)
	return nil
}
