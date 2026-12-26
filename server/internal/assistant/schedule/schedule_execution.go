package schedule

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// resolvedTaskCwdWait bounds resolvedTaskCwd's one call: the node that just prepared the directory answers it at once,
// and a node that does not leaves the run its prepared path.
const resolvedTaskCwdWait = 10 * time.Second

func writeTaskExecutionError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, models.ErrModelConflict) {
		status = http.StatusConflict
	}
	apierr.Write(w, status, err)
}

// TaskExecution is the shared execution context for scheduled prompts and their content references.
// An empty model or effort means the launcher's own default, not another provider's default.
type TaskExecution struct {
	SourceTitle *string `json:"source_title,omitempty"` // present even for an untitled source, absent on older views and dedicated runs

	MachineID string `json:"machine_id"`
	Launcher  string `json:"launcher"`
	Agent     string `json:"agent,omitempty"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	Runtime   string `json:"runtime,omitempty"` // legacy Claude execution evidence; new Claude runs use the CLI
	Cwd       string `json:"cwd,omitempty"`
	// SpaceTargetWorkdir is the validated optional directory a Space task works in. Cwd remains the Space's own
	// directory, where the conversation starts and resumes; this is only a working-directory convention for prompts.
	SpaceTargetWorkdir string `json:"space_target_workdir,omitempty"`
	PermissionMode     string `json:"permission_mode,omitempty"`
	BindingFingerprint string `json:"binding_fingerprint,omitempty"` // independent of node discovery
	Fingerprint        string `json:"fingerprint,omitempty"`         // includes the observed launcher identity
	LegacyCompatible   bool   `json:"legacy_compatible,omitempty"`   // the conversation was admitted with inherited, ordinary execution
}

func (c *Component) TaskMachine(ctx context.Context, t Task) string {
	if t.ExecutionMachineID != "" {
		return t.ExecutionMachineID
	}
	def := c.host.SettingsMachineID(ctx)
	if t.Cwd == "" && !t.ContinuesSource() {
		return c.host.MachineFallbackScheduleMachine(ctx, def, time.Now())
	}
	return def
}

func (t Task) startsFresh() bool {
	return t.FreshEachRun && t.Repeat != RepeatOnce
}

func (t Task) ContinuesSource() bool {
	return t.SessionID != "" && !t.startsFresh()
}

func taskExecutionNeedsOwnChat(t Task, override assistantwire.ModelBinding) bool {
	// Legacy launcher/effort fields were inert when continuing a source conversation.
	// New changes to those fields are refused at save time; unchanged old records may still continue it.
	return t.ContinuesSource() && (t.ExecutionMachineID != "" || t.Cwd != "" || t.Tier != "" || override.Model != "" || override.ConfigDir != "")
}

// Schedule tools cannot clear the user's execution choices when restoring a task's source conversation.
func (c *Component) checkTaskSourceRestore(ctx context.Context, previous, next Task) error {
	if !previous.startsFresh() || !next.ContinuesSource() {
		return nil
	}
	record, err := c.host.Models().ModelRecord(ctx, "task."+next.ID)
	if err != nil {
		return err
	}
	if taskExecutionNeedsOwnChat(next, record.Binding) || record.Binding != (assistantwire.ModelBinding{}) {
		return i18n.Err("assistant-schedule.execution_own_chat")
	}
	return nil
}

// A space's task may choose its computer and model, but its conversation starts in the space directory. A non-sensitive
// space may additionally name a working directory inside its permitted work root (or outside every space); sensitive
// spaces keep the old "clear the directory" rule. Check edited candidates and stored tasks: validation in the editor
// alone cannot protect old records.
func (c *Component) checkTaskExecutionSpace(ctx context.Context, t Task, machine string) error {
	if t.Space == "" || t.Cwd == "" {
		return nil
	}
	if t.Space == identity.SpaceHealth {
		return i18n.Err("assistant-schedule.execution_health_directory")
	}
	if c.host.CrossSpaceDenied(ctx, "", t.Space) {
		return i18n.Err("assistant-schedule.execution_space_directory")
	}
	return c.host.CheckSpaceTaskCwd(ctx, machine, t.Space, t.Cwd)
}

// Before continuing a space's assistant, verify its actual cwd against the node's canonical directory of the space
// (a space without one fails: prepareSpace refuses it).
func (s *Component) TaskSourceCwd(ctx context.Context, t Task) (string, bool) {
	return s.taskSourceCwd(ctx, t, false)
}

func (s *Component) taskSourceCwd(ctx context.Context, t Task, ongoing bool) (string, bool) {
	if t.Space == "" {
		return "", true
	}
	c, known := s.host.Session(ctx, t.MachineID, t.SessionID)
	if !known || !c.Assistant || c.Space != t.Space {
		return "", false
	}
	machine := t.MachineID
	if ongoing && c.ExecutionMachineID() != "" {
		machine = string(c.ExecutionMachineID())
	}
	cwd, err := s.host.PrepareSpace(ctx, machine, t.Space)
	return cwd, err == nil && cwd != "" && c.Cwd == cwd
}

// resolvedTaskCwd is the prepared default (or space) directory a task without a directory of its own runs in, as the
// node resolves it (assistant.directory): the form preview and save gave the task's selections
// (taskInputDefaultDirectory). A skill's id includes the cwd and a file selection names it, so a symlink in the node's
// home or data directory path must not give the run another form of the same directory (#15004). When the node does
// not resolve it (an error, no answer, an older node), the run keeps the prepared path, as before: the call never waits
// for a node update as the run's own task-execution calls do (WaitTaskExecution), and is bounded by resolvedTaskCwdWait.
func (c *Component) resolvedTaskCwd(ctx context.Context, machine, cwd string) string {
	if cwd == "" {
		return cwd
	}
	ctx, cancel := context.WithTimeout(devicewire.WithoutTaskExecutionWait(ctx), resolvedTaskCwdWait)
	defer cancel()
	var result struct {
		Cwd string `json:"cwd"`
	}
	if c.host.Call(ctx, machine, assistantwire.DeviceAssistantDirectory, map[string]any{"path": cwd}, &result) != nil || result.Cwd == "" {
		return cwd
	}
	return result.Cwd
}

func (c *Component) TaskExecution(ctx context.Context, t Task, validate bool, binding ...assistantwire.ModelBinding) (TaskExecution, error) {
	if !validate && t.ContinuesSource() {
		return c.sourceExecutionView(t), nil
	}
	return c.taskExecutionOn(ctx, t, c.TaskMachine(ctx, t), validate, binding...)
}

// Use the same decorated conversation as the chat list. Preparing a send here could
// start a model handoff. An unavailable source tells us nothing about the defaults.
func (c *Component) sourceExecutionView(t Task) TaskExecution {
	ex := TaskExecution{MachineID: t.MachineID, PermissionMode: t.PermissionMode}
	row, ok := c.host.DecoratedSession(t.MachineID, t.SessionID)
	if !ok || row.IsDeleted() {
		return ex
	}
	ex.SourceTitle = new(row.Title)
	ex.MachineID = cmp.Or(string(row.ExecutionMachineID()), t.MachineID)
	ex.Agent, ex.Launcher, ex.Cwd = row.Agent, row.Launcher, row.Cwd
	ex.PermissionMode = cmp.Or(t.PermissionMode, row.PermissionMode)
	ex.Model, ex.Effort = row.Model, row.Effort
	if row.RequestedModel != nil {
		ex.Model = *row.RequestedModel
	}
	if pick := row.ModelPick; pick != nil {
		ex.Launcher = cmp.Or(pick.Launcher, row.Launcher)
		ex.Model, ex.Effort = pick.Model, pick.Effort
		ex.Runtime = pick.Runtime
	}
	return ex
}

func (c *Component) taskExecutionOn(ctx context.Context, t Task, machine string, validate bool, binding ...assistantwire.ModelBinding) (TaskExecution, error) {
	ex := TaskExecution{MachineID: machine, Cwd: t.Cwd, PermissionMode: cmp.Or(t.PermissionMode, c.host.DefaultPermissionMode(ctx), "bypassPermissions")}
	if err := c.checkTaskExecutionSpace(ctx, t, machine); err != nil {
		return ex, err
	}
	var b assistantwire.ModelBinding
	if len(binding) > 0 {
		b = binding[0]
	} else {
		var err error
		b, err = c.TaskBinding(ctx, t, machine)
		if err != nil {
			return ex, err
		}
	}
	ex.Launcher, ex.Model, ex.Effort = strings.TrimPrefix(b.Provider, "launcher."), b.Model, b.Effort
	ex.PermissionMode = cmp.Or(t.PermissionMode, b.PermissionMode, c.host.DefaultPermissionMode(ctx), "bypassPermissions")
	ex.BindingFingerprint, ex.Fingerprint = c.taskExecutionFingerprints(ctx, machine, b)
	if !validate {
		ex.Agent = c.host.Models().LauncherAgent(models.WithUnhidden(ctx, ex.Launcher), machine, ex.Launcher)
		if t.Space != "" {
			// Task views are read-only: report the stored target and the Space's pure directory projection, never
			// prepare instructions or ask the node to create anything.
			ex.SpaceTargetWorkdir = t.Cwd
			if d, ok := c.host.Device(ctx, machine); ok {
				ex.Cwd = c.host.SpaceCwd(ctx, d, t.Space)
			}
		} else if ex.Cwd == "" {
			if d, ok := c.host.Device(ctx, machine); ok {
				ex.Cwd = c.host.SpaceCwd(ctx, d, t.Space) // "" for a space without a directory, never the assistant's
			}
		}
		return ex, nil
	}
	if machine == "" {
		return ex, c.host.MissingAssistantMachine(ctx)
	}
	d, ok, err := c.lookupDevice(ctx, machine)
	if err != nil {
		return ex, deviceInventoryErr(err)
	}
	if !ok || !d.Online {
		return ex, i18n.Err("assistant-schedule.execution_offline")
	}
	p := models.TaskModelPurpose(t.ID, machine)
	if err := models.CheckModelID(b.Model); err != nil {
		return ex, err
	}
	previous := t.RunExecution
	if t.RunSessionID == "" {
		previous = nil
	}
	known, err := c.CheckTaskLauncher(ctx, machine, ex.Launcher, previous)
	if err != nil {
		return ex, err
	}
	if err := c.validateTaskExecutionModel(ctx, p, b, known); err != nil {
		return ex, err
	}
	match, err := c.host.Models().ResolvePickedModelEffort(ctx, machine, ex.Launcher, b.Model, b.Effort)
	if err != nil {
		return ex, err
	}
	// Both starts and resumes consume this snapshot. Leave the saved task or tier logical.
	if match.Folded {
		ex.Model, ex.Effort = match.ConcreteModel, ""
		b.Model, b.Effort = ex.Model, ex.Effort
		ex.BindingFingerprint, ex.Fingerprint = c.taskExecutionFingerprints(ctx, machine, b)
	}
	ex.Agent = c.host.Models().LauncherAgent(models.WithUnhidden(ctx, ex.Launcher), machine, ex.Launcher)
	if ex.Cwd != "" {
		var result struct {
			Cwd string `json:"cwd"`
		}
		if err := c.host.Call(ctx, machine, assistantwire.DeviceAssistantDirectory, map[string]any{"path": ex.Cwd}, &result); err != nil {
			if errors.Is(err, rpc.ErrNotSent) && strings.Contains(err.Error(), "task_execution_wait_timeout") {
				return ex, err
			}
			return ex, i18n.Err("assistant-schedule.execution_directory", i18n.Args{"error": err.Error()})
		}
		if result.Cwd == "" {
			return ex, i18n.Err("assistant-schedule.execution_directory", i18n.Args{"error": "directory validation is unavailable; update this computer"})
		}
		ex.Cwd = result.Cwd
		if t.Space != "" {
			// The node resolves links; judge the canonical path too before putting it in the run and prompt.
			if err := c.host.CheckSpaceTaskCwd(ctx, machine, t.Space, ex.Cwd); err != nil {
				return ex, err
			}
		}
	}
	if t.Space != "" {
		// The run path prepares the Space exactly once before dispatch. Keep the validated target separately and
		// leave Cwd empty for runTaskOnce's preparation step.
		ex.SpaceTargetWorkdir = ex.Cwd
		ex.Cwd = ""
	}
	return ex, nil
}

type taskExecutionEdit struct {
	revision int64
	record   *models.ModelRecord
}

// prepareTaskExecutionEdit reads the model revision that the node checks will validate against.
// The schedule and model writers remain free while the node answers.
func (c *Component) prepareTaskExecutionEdit(ctx context.Context, previous Task, t *Task, raw map[string]json.RawMessage) (taskExecutionEdit, error) {
	old, err := c.host.Models().ModelRecord(ctx, "task."+t.ID)
	if err != nil {
		return taskExecutionEdit{}, err
	}
	record, err := c.patchTaskExecution(ctx, t, raw, old, previous.startsFresh())
	return taskExecutionEdit{revision: old.Revision, record: record}, err
}

func (c *Component) patchTaskExecution(ctx context.Context, t *Task, raw map[string]json.RawMessage, old models.ModelRecord, wasFresh bool) (*models.ModelRecord, error) {
	changed := false
	destinationChanged := false
	for key, dst := range map[string]*string{"execution_machine_id": &t.ExecutionMachineID, "cwd": &t.Cwd} {
		if v, ok := raw[key]; ok {
			previous := *dst
			if err := json.Unmarshal(v, dst); err != nil {
				return nil, err
			}
			if key != "cwd" {
				*dst = strings.TrimSpace(*dst)
			}
			if strings.ContainsAny(*dst, "\x00\r\n") {
				return nil, i18n.Err("assistant-models.err_field_invalid")
			}
			destinationChanged = destinationChanged || *dst != previous
			changed = true
		}
	}
	if err := c.checkTaskExecutionSpace(ctx, *t, c.TaskMachine(ctx, *t)); err != nil {
		return nil, err
	}
	tierChanged, err := patchTaskTier(t, raw)
	if err != nil {
		return nil, err
	}
	changed = changed || tierChanged
	patch := models.ModelPatch{}
	for key, dst := range map[string]*json.RawMessage{"launcher": &patch.Provider, "model": &patch.Model, "effort": &patch.Effort} {
		if v, ok := raw[key]; ok {
			var text string
			if err := json.Unmarshal(v, &text); err != nil {
				return nil, err
			}
			if key == "launcher" && strings.ContainsAny(text, "\x00\r\n") {
				return nil, i18n.Err("assistant-models.err_field_invalid")
			}
			text = strings.TrimSpace(text)
			if key == "launcher" && text != "" {
				if !validTaskLauncherName(text) {
					return nil, i18n.Err("assistant-models.err_field_invalid")
				}
				text = models.LauncherProvider(text)
			}
			*dst = jsonStringOrNull(&text)
			changed = true
		}
	}
	if v, ok := raw["model_revision"]; ok {
		var rev int64
		if err := json.Unmarshal(v, &rev); err != nil {
			return nil, err
		}
		if rev != old.Revision {
			return nil, models.ErrModelConflict
		}
	}
	b, err := models.PatchModel(old.Binding, patch)
	if err != nil {
		return nil, err
	}
	// Old clients echo launcher/effort during unrelated saves, without the revision used by
	// execution-aware clients. Preserve an equal effective binding rather than creating new pins.
	if changed && raw["model_revision"] == nil && raw["model"] == nil && raw["cwd"] == nil && raw["execution_machine_id"] == nil && string(patch.Provider) != "null" && string(patch.Effort) != "null" {
		if b != old.Binding {
			base, err := c.TaskModelBaseline(ctx, t.ID, c.TaskMachine(ctx, *t))
			if err != nil {
				return nil, err
			}
			if models.MergeModel(base, b) == models.MergeModel(base, old.Binding) {
				b = old.Binding
			}
		}
		changed = tierChanged || b != old.Binding
	}
	if t.Tier != "" {
		b = assistantwire.ModelBinding{} // the tier decides the launcher, model and effort (schedule_tier.go)
	}
	source := t.ContinuesSource()
	if taskExecutionNeedsOwnChat(*t, b) || source && b != (assistantwire.ModelBinding{}) && (wasFresh || b != old.Binding) {
		return nil, i18n.Err("assistant-schedule.execution_own_chat")
	}
	// Echoing the stored execution fields with a selected prompt leaves its
	// destination and model unchanged, even if the computer is offline.
	if (!changed && !(t.Tier != "" && raw["tier"] != nil)) || (t.PromptSelections && !destinationChanged && !tierChanged && b == old.Binding) {
		return nil, nil
	}
	if source {
		// Clearing overrides restores the source conversation's context, even while its computer is offline.
		if b == old.Binding {
			return nil, nil
		}
		t.StartGrant = nil // a conversation-backed task cannot use a schedule start grant
		return &models.ModelRecord{Revision: old.Revision + 1, Binding: b, Fallbacks: old.Fallbacks}, nil
	}
	p := models.TaskModelPurpose(t.ID, c.TaskMachine(ctx, *t))
	base, _, err := c.host.Models().ModelBaseline(ctx, p)
	if err != nil {
		return nil, err
	}
	if err := c.checkTaskLauncherEdit(ctx, b.Provider, old.Binding.Provider, base.Provider); err != nil {
		return nil, err
	}
	if b.Provider == "" && (b.Model != "" || b.Effort != "") {
		b.Provider = base.Provider
	}
	effective := models.MergeModel(base, b)
	if t.Tier != "" {
		// Checked as its next run would resolve it: on this computer, in the profile in use now.
		effective, err = c.ResolveTaskTier(ctx, t.Tier, p.MachineID, true)
	} else {
		effective, err = c.previewTaskDefault(ctx, t.ID, p.MachineID, effective, b)
	}
	if err != nil {
		return nil, err
	}
	if err := models.CheckModelID(effective.Model); err != nil {
		return nil, err
	}
	d, ok, err := c.lookupDevice(ctx, p.MachineID)
	if err != nil {
		return nil, deviceInventoryErr(err)
	}
	if !ok || !d.Online {
		return nil, i18n.Err("assistant-schedule.execution_offline")
	}
	known, err := c.CheckTaskLauncher(ctx, p.MachineID, strings.TrimPrefix(effective.Provider, "launcher."))
	if err != nil {
		return nil, err
	}
	if err := c.validateTaskExecutionModel(ctx, p, effective, known); err != nil {
		return nil, err
	}
	// ResolveTaskTier already checked the selected candidate on this machine.
	if t.Tier == "" || effective.Model == "" {
		if err := c.checkTaskModelCapabilities(ctx, p.MachineID, effective); err != nil {
			return nil, err
		}
	}
	if t.Cwd != "" {
		var result struct {
			Cwd string `json:"cwd"`
		}
		if err := c.host.Call(ctx, p.MachineID, assistantwire.DeviceAssistantDirectory, map[string]any{"path": t.Cwd}, &result); err != nil {
			return nil, i18n.Err("assistant-schedule.execution_directory", i18n.Args{"error": err.Error()})
		}
		if result.Cwd == "" {
			return nil, i18n.Err("assistant-schedule.execution_directory", i18n.Args{"error": "directory validation is unavailable; update this computer"})
		}
		if t.Space != "" {
			if err := c.host.CheckSpaceTaskCwd(ctx, p.MachineID, t.Space, result.Cwd); err != nil {
				return nil, err
			}
		}
		// Keep the path the user chose. Each run resolves symlinks again on that computer.
	}
	if _, specified := raw["execution_machine_id"]; !specified && (b.Model != "" || b.Effort != "") {
		// Keep the computer on which this override was validated, just as we keep its provider.
		// An explicit empty computer still restores inheritance.
		t.ExecutionMachineID = p.MachineID
	}
	if b == old.Binding {
		return nil, nil
	}
	if t.StartGrant != nil {
		basis := t.GrantBasis()
		if b != (assistantwire.ModelBinding{}) {
			basis = t.GrantBasis(effective)
		}
		if t.LiveGrant(basis) == nil {
			t.StartGrant = nil
		}
	}
	return &models.ModelRecord{Revision: old.Revision + 1, Binding: b, Fallbacks: old.Fallbacks}, nil
}

func (c *Component) validateTaskExecutionModel(ctx context.Context, p models.ModelPurpose, b assistantwire.ModelBinding, catalogKnown bool) error {
	ctx = models.WithLauncherPurpose(ctx, "assistant")
	name, isLauncher := strings.CutPrefix(b.Provider, "launcher.")
	if isLauncher && name != "" {
		ctx = models.WithUnhidden(ctx, name)
	}
	providers := c.host.Models().ModelProviders(ctx)
	if !catalogKnown && strings.HasPrefix(b.Provider, "launcher.") && validTaskLauncherName(name) && !slices.ContainsFunc(providers, func(v models.ModelProvider) bool { return v.ID == b.Provider }) {
		// Unknown discovery cannot prove absence. Keep model, effort, capability and machine-scope checks.
		providers = append(providers, models.ModelProvider{ID: b.Provider, Kind: "launcher"})
	}
	return c.host.Models().ValidateModel(ctx, p, b, providers)
}

// A successful task catalog is authoritative, including an empty list. The ordinary assistant's legacy fallback
// treats an empty list as unknown; tasks must not silently retain a removed choice or substitute another launcher.
// Configured wrappers and managed providers are merged before checking. Failed discovery remains unknown.
func (c *Component) CheckTaskLauncher(ctx context.Context, machine, name string, previous ...*TaskExecution) (known bool, err error) {
	picker, fits, known := c.taskLauncherCatalog(ctx, machine, name)
	if !known {
		return false, nil
	}
	named := func(l assistantwire.ConfiguredLauncher) bool { return l.Name == name }
	if slices.ContainsFunc(fits, named) {
		return true, nil
	}
	if i := slices.IndexFunc(picker, named); i >= 0 {
		// The terminal agy entry remains discoverable when its Assistant companion is away.
		// Refuse this run without suggesting a different launcher or losing the conversation binding.
		bound := len(previous) > 0 && previous[0] != nil && previous[0].Agent == "agy" &&
			previous[0].MachineID == machine && previous[0].Launcher == name
		if bound && cmp.Or(picker[i].AgentType, picker[i].Agent) == "agy" && models.MachineSource(picker[i].Source) {
			d, _ := c.host.Device(ctx, machine)
			return true, i18n.Err("assistant-schedule.execution_antigravity_unavailable", i18n.Args{"machine": textfmt.FirstNonEmpty(d.Name, machine)})
		}
		return true, c.host.Models().MainChatRefusal(ctx, machine, name, "")
	}
	return true, i18n.Err("assistant-models.err_provider_missing")
}

// taskLauncherCatalog takes one authoritative snapshot for a direct launcher or all candidates
// of a tier, including hidden launchers that the saved configuration explicitly names.
func (c *Component) taskLauncherCatalog(ctx context.Context, machine string, names ...string) (picker, fits []assistantwire.ConfiguredLauncher, known bool) {
	stored, known := c.host.Models().StoredLaunchersKnown(ctx)
	if !known {
		return nil, nil, false
	}
	ctx, cancel := context.WithTimeout(models.WithUnhidden(models.WithManagedSnapshot(ctx, stored), names...), 10*time.Second)
	defer cancel()
	picker, known, err := c.host.Models().PickerLaunchersKnown(ctx, machine, "")
	if err != nil || !known {
		return nil, nil, false
	}
	fits, err = c.host.Models().AssistantLaunchersOf(ctx, machine, picker)
	if err != nil {
		return nil, nil, false
	}
	return picker, fits, true
}

var errTaskEditGone = i18n.Err("assistant-schedule.gone")

// taskEditConfig keeps the fields that identify the edit's validated configuration and authorization.
func taskEditConfig(t Task) Task {
	t.RunMachineID, t.RunSessionID, t.RunLauncher, t.RunExecution = "", "", "", nil
	t.LastRun, t.StatusRun = time.Time{}, time.Time{}
	t.CalendarCursor = nil
	t.LastPhase, t.LastPhaseAt = "", time.Time{}
	t.LastSessionID, t.LastStatus, t.LastError = "", "", ""
	t.TodoProgress, t.StateNote = nil, nil
	t.RadarFailureAck, t.RadarMissedAck = nil, nil // acknowledgement is runtime state, not edit configuration
	// A run recorded while the edit is validated may extend the empty-answer streak; MergeTaskEditRuntime keeps it.
	t.EmptyAnswerFails, t.EmptyAnswerUntil, t.EmptyAnswerInput = 0, time.Time{}, ""
	t.clearSkip() // a skip can be armed or consumed while a configuration edit is being validated
	if t.Repeat == RepeatInterval {
		t.At = time.Time{} // due runs advance At; ArmedAt records a deliberate retime
	}
	// A task saved without tags reads back nil, and CheckTask stores no tags as an empty list: the same tags.
	if len(t.Tags) == 0 {
		t.Tags = nil
	}
	return t
}

// A saved selection can be paused or renamed without contacting its node.
func taskInputEditNeedsValidation(before, after Task) bool {
	if (!before.Enabled && after.Enabled) || !reflect.DeepEqual(before.StateNote, after.StateNote) {
		return true
	}
	config := func(t Task) Task {
		t = taskEditConfig(t)
		t.Title, t.Enabled, t.DisabledAt = "", false, time.Time{}
		// Execution bindings are compared through the canonical model record.
		t.Launcher, t.Model, t.Effort = "", "", ""
		t.At, t.ArmedAt, t.Until = t.At.UTC(), t.ArmedAt.UTC(), t.Until.UTC()
		if len(t.Weekdays) == 0 {
			t.Weekdays = nil
		}
		return t
	}
	return !reflect.DeepEqual(config(before), config(after))
}

func MergeTaskEditRuntime(task *Task, before, current Task) error {
	if !reflect.DeepEqual(taskEditConfig(before), taskEditConfig(current)) {
		return models.ErrModelConflict
	}
	if reflect.DeepEqual(before.StateNote, task.StateNote) {
		task.StateNote = current.StateNote
	} else if !reflect.DeepEqual(before.StateNote, current.StateNote) {
		return errTaskStateChanged
	}
	if before.Visitor == task.Visitor { // else a conversation not the owner's changed it, which let go of them (markNotOwner)
		task.RunMachineID, task.RunSessionID = current.RunMachineID, current.RunSessionID
		task.RunLauncher, task.RunExecution = current.RunLauncher, current.RunExecution
	}
	task.LastRun, task.StatusRun = current.LastRun, current.StatusRun
	task.CalendarCursor = current.CalendarCursor
	if !task.Calendar() {
		task.CalendarCursor = nil
	}
	task.LastPhase, task.LastPhaseAt = current.LastPhase, time.Time{}
	task.LastSessionID, task.LastStatus, task.LastError = current.LastSessionID, current.LastStatus, current.LastError
	task.TodoProgress = current.TodoProgress
	task.RadarFailureAck, task.RadarMissedAck = current.RadarFailureAck, current.RadarMissedAck
	if task.EmptyAnswerFails == before.EmptyAnswerFails && task.EmptyAnswerUntil.Equal(before.EmptyAnswerUntil) {
		// Runs recorded while the edit was validated keep their empty-answer streak; an edit that reset it (switched
		// back on) keeps the reset (#26235).
		task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput =
			current.EmptyAnswerFails, current.EmptyAnswerUntil, current.EmptyAnswerInput
	}
	if before.Repeat == RepeatInterval && task.Repeat == RepeatInterval && task.EveryMinutes == before.EveryMinutes &&
		task.ArmedAt.Equal(before.ArmedAt) && task.Enabled == before.Enabled && !current.At.Equal(before.At) {
		task.At = current.At
	}
	task.keepSkipFrom(current)
	return nil
}

// commitTaskExecutionEdit commits the validated configuration with the scheduler's latest runtime state.
func (c *Component) commitTaskExecutionEdit(ctx context.Context, before *Task, task Task, edit taskExecutionEdit) error {
	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return err
	}
	defer sc.Mu.Unlock()
	i := sc.IndexLocked(task.ID)
	if before != nil && i < 0 {
		return errTaskEditGone
	}
	if before == nil && i >= 0 {
		return models.ErrModelConflict
	}
	current, err := c.host.Models().ModelRecord(ctx, "task."+task.ID)
	if err != nil {
		return err
	}
	if current.Revision != edit.revision {
		return models.ErrModelConflict
	}
	if before != nil {
		if err := MergeTaskEditRuntime(&task, *before, sc.Tasks[i]); err != nil {
			return err
		}
	}
	tasks := slices.Clone(sc.Tasks)
	if i < 0 {
		tasks = append(tasks, task)
	} else {
		tasks[i] = task
	}
	return c.saveTaskConfiguredLocked(ctx, sc, tasks, task.ID, edit.record)
}

func writeTaskExecutionCommitError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errTaskEditGone):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, errTaskStateChanged):
		writeTaskStateError(w, err)
	case errors.Is(err, models.ErrModelConflict):
		writeTaskExecutionError(w, err)
	default:
		apierr.Write(w, http.StatusServiceUnavailable, err)
	}
}

func (c *Component) saveTaskConfiguredLocked(ctx context.Context, sc *Schedule, tasks []Task, id string, record *models.ModelRecord) error {
	if record == nil {
		return c.SaveLocked(sc, tasks)
	}
	dropEditedTaskGrants(sc.Tasks, tasks)
	if cas, ok := c.host.Store().(settingBatchRevisionCAS); ok {
		baseTasks := sc.persistedTasks
		targetTasks := cloneTasks(tasks)
		curTasks := targetTasks
		modelKey := models.ModelRecordKey("task." + id)
		for range maxSettingCASAttempts {
			revs, saved, err := cas.CompareSettingsRevisions(ctx,
				map[string]int64{TasksKey: sc.tasksRev, modelKey: -1},
				map[string]any{TasksKey: curTasks, modelKey: *record})
			if err != nil {
				c.host.ObserveStoreWriteErr(err)
				return err
			}
			if saved {
				sc.tasksRev = revs[TasksKey]
				sc.acceptTasks(curTasks)
				return nil
			}
			var freshTasks []Task
			freshRev, _, err := cas.SettingWithRevision(ctx, TasksKey, &freshTasks)
			if err != nil {
				return err
			}
			curTasks = mergeTasksDelta(baseTasks, targetTasks, freshTasks)
			sc.tasksRev = freshRev
		}
		return ErrScheduleCASConflict
	}
	batch, ok := c.host.Store().(interface {
		PutSettings(context.Context, map[string]any) error
	})
	if !ok {
		return errors.New("atomic task configuration storage is unavailable")
	}
	if err := batch.PutSettings(ctx, map[string]any{TasksKey: tasks, models.ModelRecordKey("task." + id): *record}); err != nil {
		c.host.ObserveStoreWriteErr(err)
		return err
	}
	sc.acceptTasks(tasks)
	return nil
}

func compatibleTaskExecution(old, next TaskExecution) bool {
	if old.BindingFingerprint != "" && old.BindingFingerprint != next.BindingFingerprint {
		return false
	}
	// Older snapshots can still compare an observed digest. Their empty-identity digest only records the binding.
	if old.BindingFingerprint == "" && old.Fingerprint == next.BindingFingerprint {
		old.Fingerprint = ""
	}
	if old.Fingerprint == "" || next.Fingerprint == "" {
		old.Fingerprint, next.Fingerprint = "", ""
	}
	if old.Agent == "" || next.Agent == "" {
		old.Agent, next.Agent = "", ""
	}
	old.BindingFingerprint, next.BindingFingerprint = "", ""
	old.LegacyCompatible, next.LegacyCompatible = false, false
	// Permission changes can be applied to a compatible session; the agent, directory and model identity cannot.
	old.PermissionMode, next.PermissionMode = "", ""
	return old == next
}

type taskRunModel struct {
	effective    assistantwire.ModelBinding
	override     assistantwire.ModelBinding
	defaults     models.ModelRecord
	releaseProbe func()
	backup       bool
}

func (m *taskRunModel) abandonProbe() {
	if m.releaseProbe != nil {
		m.releaseProbe()
		m.releaseProbe = nil
	}
}

func (m taskRunModel) hasDefaultOverride() bool {
	return m.backup || m.defaults.Binding != (assistantwire.ModelBinding{})
}

func (m taskRunModel) hasDefaultRouteOverride() bool {
	return m.backup || m.defaults.Binding.Provider != "" || m.defaults.Binding.Model != ""
}

// taskRunSnapshot pairs the task's directory/computer with its model record under the writers' lock order. A task
// on a tier resolves it after the locks are released: a tier with several candidates asks the computer which one can
// start (tier_pick.go), and the tier's pick stands as the run's own choice. A launcher fallback rerun passes the
// launcher it starts on instead.
func (c *Component) taskRunSnapshot(ctx context.Context, t Task, fallback *assistantwire.ModelBinding) (Task, taskRunModel, error) {
	t, model, err := c.taskRecordSnapshot(ctx, t)
	if fallback != nil {
		// A launcher fallback rerun starts on the launcher it was given (schedule_launcher_fallback.go).
		return t, taskRunModel{effective: *fallback, override: *fallback}, err
	}
	if err != nil {
		return t, model, err
	}
	if t.Tier != "" {
		b, err := c.TaskTierBinding(ctx, t.Tier, c.TaskMachine(ctx, t))
		return t, taskRunModel{effective: b, override: b}, err
	}
	if !t.ContinuesSource() && inheritsTaskRoute(model.override) {
		primary := model.effective
		model.effective, model.releaseProbe = c.host.Models().SelectTaskDefault(ctx, t.ID, c.TaskMachine(ctx, t), primary, model.defaults, true)
		if model.effective != primary {
			model.backup = true
			t.RunGrantBasis = "" // a temporary substitute cannot use the original route's grant
		}
	}
	return t, model, nil
}

func (c *Component) taskRecordSnapshot(ctx context.Context, t Task) (Task, taskRunModel, error) {
	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return t, taskRunModel{}, err
	}
	if i := sc.IndexLocked(t.ID); i >= 0 {
		t = sc.Tasks[i]
	}
	sc.Mu.Unlock()
	if !t.agentMode() {
		return t, taskRunModel{}, errUnsupportedTaskMode
	}
	if err := c.checkTaskExecutionSpace(ctx, t, c.TaskMachine(ctx, t)); err != nil {
		return t, taskRunModel{}, err
	}
	r, err := c.host.Models().ModelRecord(ctx, "task."+t.ID)
	if err != nil {
		return t, taskRunModel{}, err
	}
	if taskExecutionNeedsOwnChat(t, r.Binding) {
		return t, taskRunModel{}, i18n.Err("assistant-schedule.execution_own_chat")
	}
	if t.Tier != "" {
		t.RunGrantBasis = t.GrantBasis() // a grant given under the tier, which grantBasis names
		return t, taskRunModel{}, nil
	}
	def, err := c.host.Models().ModelRecord(ctx, models.TaskDefaultPurpose(t.ID))
	if err != nil {
		return t, taskRunModel{}, err
	}
	b, err := c.host.Models().ResolveModelRecord(ctx, "task."+t.ID, &r)
	t.RunGrantBasis = t.GrantBasis()
	if r.Binding != (assistantwire.ModelBinding{}) {
		t.RunGrantBasis = t.GrantBasis(b)
	}
	return t, taskRunModel{effective: b, override: r.Binding, defaults: def}, err
}

// Only explicit pre-delivery refusals permit starting a replacement conversation.
func taskConversationUnavailable(err error, id string) bool {
	text := err.Error()
	return text == "conversation "+id+" is gone" ||
		text == "task execution context differs from this conversation; start a new conversation" ||
		strings.HasPrefix(text, "config_dir cannot move an existing conversation;")
}

// Use the launcher's own capability metadata when it advertises model-specific thinking levels.
func (c *Component) checkTaskModelCapabilities(ctx context.Context, machine string, b assistantwire.ModelBinding) error {
	return c.host.Models().PickedModelEffortRefusal(ctx, machine, strings.TrimPrefix(b.Provider, "launcher."), b.Model, b.Effort)
}

func (c *Component) lookupDevice(ctx context.Context, id string) (assistantwire.Device, bool, error) {
	if host, ok := c.host.(interface {
		DeviceWithErr(context.Context, string) (assistantwire.Device, bool, error)
	}); ok {
		return host.DeviceWithErr(ctx, id)
	}
	d, ok := c.host.Device(ctx, id)
	return d, ok, nil
}

// deviceInventoryErr wraps transient device-list query failures so pre-delivery retry recognizes them
// rather than misclassifying a hub RPC/DB timeout as an offline computer.
func deviceInventoryErr(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	return fmt.Errorf("device inventory temporarily unavailable: %w", err)
}
