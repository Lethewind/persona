package schedule

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	migrationTaskSnapshotVersion = 1
	migrationOwnChatRequired     = "own_chat_required"
)

// migrationTaskSnapshot is the opaque before/after value held by the migration orchestrator. Task is the complete
// persisted Task JSON, not a projection, so rollback does not lose fields introduced by other schedule features.
type migrationTaskSnapshot struct {
	Version int                        `json:"version"`
	TaskID  string                     `json:"task_id"`
	Task    json.RawMessage            `json:"task"`
	Model   migrationTaskModelSnapshot `json:"model"`
	task    Task
}

type migrationTaskModelSnapshot struct {
	Present bool               `json:"present"`
	Record  models.ModelRecord `json:"record"`
}

type migrationTaskState struct {
	task  Task
	model migrationTaskModelSnapshot
}

const (
	migrationTaskNotSelected int = iota
	migrationTaskExecution
	migrationTaskSourceConversation
)

// migrationTaskSelection selects only enabled user tasks explicitly pinned to source or attached to a selected source
// conversation. Module-owned schedules have their own lifecycle and never move through the generic migration path.
func migrationTaskSelection(t Task, source string, selectedConversations map[string]struct{}) int {
	if !t.Enabled || t.hasModuleOwner() {
		return migrationTaskNotSelected
	}
	if source != "" && t.ExecutionMachineID == source {
		return migrationTaskExecution
	}
	if t.SessionID != "" {
		if _, ok := selectedConversations[t.SessionID]; ok {
			return migrationTaskSourceConversation
		}
	}
	return migrationTaskNotSelected
}

// migrationSnapshotRebindMode mirrors selection for a captured task. A source continuation has no execution override
// when it is eligible, so its source reference moves. Independent and fresh-run tasks move their execution computer.
func migrationSnapshotRebindMode(t Task) int {
	if t.ContinuesSource() {
		return migrationTaskSourceConversation
	}
	return migrationTaskExecution
}

func migrationReboundTask(t Task, mode int, target string) Task {
	switch mode {
	case migrationTaskSourceConversation:
		t.MachineID = target
	case migrationTaskExecution:
		t.ExecutionMachineID = target
	}
	return t
}

func migrationTaskOwnedMachine(t Task, mode int) string {
	if mode == migrationTaskSourceConversation {
		return t.MachineID
	}
	return t.ExecutionMachineID
}

func decodeMigrationTaskSnapshot(raw json.RawMessage, taskID string) (migrationTaskSnapshot, error) {
	invalid := func(reason string) (migrationTaskSnapshot, error) {
		return migrationTaskSnapshot{}, fmt.Errorf("invalid scheduled task migration snapshot for %q: %s", taskID, reason)
	}
	if taskID == "" || len(raw) == 0 {
		return invalid("empty task id or snapshot")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var snapshot migrationTaskSnapshot
	if err := dec.Decode(&snapshot); err != nil {
		return migrationTaskSnapshot{}, fmt.Errorf("decode scheduled task migration snapshot for %q: %w", taskID, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return invalid("trailing JSON value")
	}
	if snapshot.Version != migrationTaskSnapshotVersion {
		return invalid(fmt.Sprintf("unsupported version %d", snapshot.Version))
	}
	if snapshot.TaskID != taskID {
		return invalid("task id does not match the migration step")
	}
	if len(snapshot.Task) == 0 || bytes.Equal(bytes.TrimSpace(snapshot.Task), []byte("null")) {
		return invalid("missing task definition")
	}
	if err := json.Unmarshal(snapshot.Task, &snapshot.task); err != nil {
		return migrationTaskSnapshot{}, fmt.Errorf("decode scheduled task %q: %w", taskID, err)
	}
	if snapshot.task.ID != taskID {
		return invalid("task definition id does not match the migration step")
	}
	if snapshot.Model.Record.Revision < 0 {
		return invalid("negative model revision")
	}
	if !snapshot.Model.Present && !reflect.DeepEqual(snapshot.Model.Record, models.ModelRecord{}) {
		return invalid("an absent model record must be zero-valued")
	}
	return snapshot, nil
}

func (c *Component) readMigrationTaskModel(ctx context.Context, taskID string) (migrationTaskModelSnapshot, error) {
	st := c.host.Store()
	if st == nil {
		return migrationTaskModelSnapshot{}, nil
	}
	var record models.ModelRecord
	present, err := st.Setting(ctx, models.ModelRecordKey("task."+taskID), &record)
	if err != nil {
		return migrationTaskModelSnapshot{}, err
	}
	if !present {
		return migrationTaskModelSnapshot{}, nil
	}
	return migrationTaskModelSnapshot{Present: true, Record: record}, nil
}

func makeMigrationTaskSnapshot(t Task, model migrationTaskModelSnapshot) (migrationTaskSnapshot, error) {
	raw, err := json.Marshal(t)
	if err != nil {
		return migrationTaskSnapshot{}, err
	}
	return migrationTaskSnapshot{
		Version: migrationTaskSnapshotVersion,
		TaskID:  t.ID,
		Task:    raw,
		Model:   model,
		task:    t,
	}, nil
}

func marshalMigrationTaskSnapshot(t Task, model migrationTaskModelSnapshot) (json.RawMessage, error) {
	snapshot, err := makeMigrationTaskSnapshot(t, model)
	if err != nil {
		return nil, err
	}
	return json.Marshal(snapshot)
}

func cloneMigrationTask(t Task) (Task, error) {
	raw, err := json.Marshal(t)
	if err != nil {
		return Task{}, err
	}
	var cloned Task
	if err := json.Unmarshal(raw, &cloned); err != nil {
		return Task{}, err
	}
	return cloned, nil
}

func (c *Component) readMigrationTaskState(ctx context.Context, taskID string) (migrationTaskState, error) {
	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return migrationTaskState{}, err
	}
	defer sc.Mu.Unlock()
	i := sc.IndexLocked(taskID)
	if i < 0 {
		return migrationTaskState{}, fmt.Errorf("%w: scheduled task %s no longer exists", errTaskEditGone, taskID)
	}
	if sc.Tasks[i].hasModuleOwner() {
		// Module-owned tasks stay untouched by the generic migration capture/rebind/restore path.
		return migrationTaskState{}, ErrOwnedTask
	}
	task, err := cloneMigrationTask(sc.Tasks[i])
	if err != nil {
		return migrationTaskState{}, err
	}
	model, err := c.readMigrationTaskModel(ctx, taskID)
	if err != nil {
		return migrationTaskState{}, err
	}
	return migrationTaskState{task: task, model: model}, nil
}

func migrationTaskConfigEqual(before, current Task) bool {
	return reflect.DeepEqual(taskEditConfig(before), taskEditConfig(current))
}

func migrationModelEqual(before, current migrationTaskModelSnapshot, ignoreRevision bool) bool {
	if before.Present != current.Present {
		return false
	}
	if !before.Present {
		return true
	}
	if !ignoreRevision && before.Record.Revision != current.Record.Revision {
		return false
	}
	beforeRecord, currentRecord := before.Record, current.Record
	if ignoreRevision {
		beforeRecord.Revision = 0
		currentRecord.Revision = 0
	}
	return reflect.DeepEqual(beforeRecord, currentRecord)
}

func migrationTaskConflict(taskID, detail string) error {
	return fmt.Errorf("%w: scheduled task %s %s", models.ErrModelConflict, taskID, detail)
}

func migrationRebindError(taskID string, err error) error {
	if errors.Is(err, models.ErrModelConflict) {
		return fmt.Errorf("scheduled task %s task or model revision changed: %w", taskID, err)
	}
	return err
}

// MigrationInspect lists eligible tasks for the migration preflight. It never creates or changes settings.
func (c *Component) MigrationInspect(ctx context.Context, source string, conversationIDs []string) (
	[]assistantwire.AssistantMigrationItem, error) {
	tasks, _, _, err := c.PeekSchedule(ctx)
	if err != nil {
		return nil, err
	}
	selected := make(map[string]struct{}, len(conversationIDs))
	for _, id := range conversationIDs {
		if id != "" {
			selected[id] = struct{}{}
		}
	}
	items := make([]assistantwire.AssistantMigrationItem, 0)
	for _, task := range tasks {
		if migrationTaskSelection(task, source, selected) == migrationTaskNotSelected {
			continue
		}
		record, err := c.host.Models().ModelRecord(ctx, "task."+task.ID)
		if err != nil {
			return nil, err
		}
		item := assistantwire.AssistantMigrationItem{
			ID:    assistantwire.AssistantMigrationItemID(task.ID),
			Kind:  assistantwire.AssistantMigrationTask,
			Title: task.Title,
		}
		if taskExecutionNeedsOwnChat(task, record.Binding) {
			item.Status = assistantwire.AssistantMigrationBlocked
			item.ReasonCode = migrationOwnChatRequired
		} else {
			item.Status = assistantwire.AssistantMigrationReady
			item.Selected = true
		}
		items = append(items, item)
	}
	return items, nil
}

// MigrationCapture captures the whole task and its independent model record while both write locks are held.
func (c *Component) MigrationCapture(ctx context.Context, taskID string) (json.RawMessage, error) {
	state, err := c.readMigrationTaskState(ctx, taskID)
	if err != nil {
		return nil, err
	}
	return marshalMigrationTaskSnapshot(state.task, state.model)
}

func preserveMigrationModelFields(edit *taskExecutionEdit, old models.ModelRecord) {
	if edit == nil || edit.record == nil {
		return
	}
	// patchTaskExecution constructs a fresh record for its binding change. Keep the purpose-level settings that are
	// not part of the binding patch; otherwise a machine move could silently discard them.
	edit.record.Candidates = old.Candidates
	edit.record.Fallbacks = old.Fallbacks
	edit.record.Pool = old.Pool
	edit.record.Role = old.Role
}

// commitMigrationTaskRebind mirrors the ordinary task execution commit, but serializes the image accepted by the
// schedule CAS before releasing the model and schedule locks. The orchestrator must persist that exact after-image;
// a later read could already contain the next scheduler run or a user edit.
func (c *Component) commitMigrationTaskRebind(ctx context.Context, before migrationTaskSnapshot, next Task,
	edit taskExecutionEdit) (json.RawMessage, error) {
	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return nil, err
	}
	defer sc.Mu.Unlock()
	i := sc.IndexLocked(next.ID)
	if i < 0 {
		return nil, errTaskEditGone
	}
	currentModel, err := c.readMigrationTaskModel(ctx, next.ID)
	if err != nil {
		return nil, err
	}
	if currentModel.Record.Revision != edit.revision || !migrationModelEqual(before.Model, currentModel, false) {
		return nil, migrationTaskConflict(next.ID, "or its model record changed before rebinding")
	}
	if err := MergeTaskEditRuntime(&next, before.task, sc.Tasks[i]); err != nil {
		return nil, err
	}
	tasks := slices.Clone(sc.Tasks)
	tasks[i] = next
	if err := c.saveTaskConfiguredLocked(ctx, sc, tasks, next.ID, edit.record); err != nil {
		return nil, err
	}

	i = sc.IndexLocked(next.ID)
	if i < 0 {
		return nil, fmt.Errorf("%w: scheduled task %s disappeared during rebinding", errTaskEditGone, next.ID)
	}
	committedTask, err := cloneMigrationTask(sc.Tasks[i])
	if err != nil {
		return nil, err
	}
	committedModel, err := c.readMigrationTaskModel(ctx, next.ID)
	if err != nil {
		return nil, err
	}
	return marshalMigrationTaskSnapshot(committedTask, committedModel)
}

// MigrationRebind moves one captured task to target. The original snapshot is the optimistic concurrency base; a
// retry after a committed response recognizes the target state and returns a fresh authoritative snapshot.
func (c *Component) MigrationRebind(ctx context.Context, taskID, target string, beforeRaw json.RawMessage) (json.RawMessage, error) {
	before, err := decodeMigrationTaskSnapshot(beforeRaw, taskID)
	if err != nil {
		return nil, err
	}
	if target == "" {
		return nil, fmt.Errorf("migration target computer is required")
	}
	state, err := c.readMigrationTaskState(ctx, taskID)
	if err != nil {
		return nil, err
	}
	modelUnchanged := migrationModelEqual(before.Model, state.model, false)
	if modelUnchanged && migrationTaskConfigEqual(before.task, state.task) {
		mode := migrationSnapshotRebindMode(before.task)
		if reflect.DeepEqual(migrationReboundTask(before.task, mode, target), before.task) {
			return marshalMigrationTaskSnapshot(state.task, state.model)
		}
	} else {
		mode := migrationSnapshotRebindMode(before.task)
		want := migrationReboundTask(before.task, mode, target)
		if !modelUnchanged || !reflect.DeepEqual(taskEditConfig(want), taskEditConfig(state.task)) {
			return nil, migrationTaskConflict(taskID, "or its model record changed before rebinding")
		}
		// The first attempt committed; only scheduler runtime fields may have moved since then.
		return marshalMigrationTaskSnapshot(state.task, state.model)
	}

	mode := migrationSnapshotRebindMode(before.task)
	next := before.task
	raw := map[string]json.RawMessage{}
	revision, err := json.Marshal(before.Model.Record.Revision)
	if err != nil {
		return nil, err
	}
	raw["model_revision"] = revision
	if mode == migrationTaskExecution {
		next.ExecutionMachineID = target
		encodedTarget, err := json.Marshal(target)
		if err != nil {
			return nil, err
		}
		raw["execution_machine_id"] = encodedTarget
	} else {
		next.MachineID = target
	}
	edit, err := c.prepareTaskExecutionEdit(ctx, before.task, &next, raw)
	if err != nil {
		return nil, migrationRebindError(taskID, err)
	}
	preserveMigrationModelFields(&edit, before.Model.Record)
	afterRaw, err := c.commitMigrationTaskRebind(ctx, before, next, edit)
	if err != nil {
		return nil, migrationRebindError(taskID, err)
	}
	c.BroadcastSchedule()
	return afterRaw, nil
}

// MigrationRestore reverses only the machine field owned by the migration. Runtime progress and unrelated user edits
// in the latest task stay intact. The destination and model revision are checked first; a retry after a committed
// restore recognizes the restored destination and advanced model revision.
func (c *Component) MigrationRestore(ctx context.Context, taskID string, beforeRaw, afterRaw json.RawMessage) error {
	before, err := decodeMigrationTaskSnapshot(beforeRaw, taskID)
	if err != nil {
		return err
	}
	after, err := decodeMigrationTaskSnapshot(afterRaw, taskID)
	if err != nil {
		return err
	}
	if !before.Model.Present && after.Model.Present {
		// Forward rebinds preserve absence, so snapshots produced by this package never require an atomic delete of a
		// newly created model row. Reject a foreign snapshot rather than claiming a restore we cannot make atomic.
		return fmt.Errorf("scheduled task %s migration snapshot changes an absent model record to a present one", taskID)
	}

	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return err
	}
	i := sc.IndexLocked(taskID)
	if i < 0 {
		sc.Mu.Unlock()
		return fmt.Errorf("%w: scheduled task %s no longer exists", errTaskEditGone, taskID)
	}
	currentTask, err := cloneMigrationTask(sc.Tasks[i])
	if err != nil {
		sc.Mu.Unlock()
		return err
	}
	currentModel, err := c.readMigrationTaskModel(ctx, taskID)
	if err != nil {
		sc.Mu.Unlock()
		return err
	}

	mode := migrationSnapshotRebindMode(before.task)
	beforeMachine := migrationTaskOwnedMachine(before.task, mode)
	afterMachine := migrationTaskOwnedMachine(after.task, mode)
	currentMachine := migrationTaskOwnedMachine(currentTask, mode)
	taskBefore := currentMachine == beforeMachine
	taskAfter := currentMachine == afterMachine
	if !taskBefore && !taskAfter {
		sc.Mu.Unlock()
		return migrationTaskConflict(taskID, "destination changed after migration")
	}
	modelAfter := migrationModelEqual(after.Model, currentModel, false)
	modelBefore := migrationModelEqual(before.Model, currentModel, true)
	if !modelAfter && !modelBefore {
		sc.Mu.Unlock()
		return migrationTaskConflict(taskID, "or its model record changed after migration")
	}
	if taskBefore && modelBefore {
		sc.Mu.Unlock()
		return nil
	}

	// Start from the latest task, not before.task: only the migration-owned destination is reversed.
	restoredTask := currentTask
	if !taskBefore {
		restoredTask = migrationReboundTask(currentTask, mode, beforeMachine)
	}
	tasks := slices.Clone(sc.Tasks)
	tasks[i] = restoredTask
	var record *models.ModelRecord
	if modelAfter && before.Model.Present {
		restored := before.Model.Record
		// Revisions are optimistic-concurrency tokens, not configuration. The conditional write advances it just as
		// every other model update does; retries recognize the restored content without requiring the old token again.
		restored.Revision = currentModel.Record.Revision + 1
		record = &restored
	}
	if err := c.saveTaskConfiguredLocked(ctx, sc, tasks, taskID, record); err != nil {
		sc.Mu.Unlock()
		return err
	}
	sc.Mu.Unlock()
	c.BroadcastSchedule()
	return nil
}
