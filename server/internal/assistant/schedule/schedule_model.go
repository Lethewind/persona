package schedule

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// errTaskModelNeedsOwnConversation: a task that runs into the conversation it came from keeps that conversation's
// launcher, so its own launcher / model / effort would never be used.
var errTaskModelNeedsOwnConversation = errors.New("launcher / model / effort need the task to run in its own conversation (pass new_conversation: true for a follow-up)")

// hasTaskModel says whether a schedule tool set any of the task's own launcher, model or effort.
func hasTaskModel(launcher, model, effort *string) bool {
	return launcher != nil || model != nil || effort != nil
}

// HasOwnModel reports whether a task starts its own conversation with a dedicated model choice:
// its own tier or model record, or an explicit override on its scheduled-task default (schedule.default / health.workout).
func (c *Component) HasOwnModel(ctx context.Context, t Task) (bool, error) {
	if t.Tier != "" {
		return true, nil
	}
	record, err := c.host.Models().ModelRecord(ctx, "task."+t.ID)
	if err != nil || record.Binding != (assistantwire.ModelBinding{}) {
		return record.Binding != (assistantwire.ModelBinding{}), err
	}
	def, err := c.host.Models().ModelRecord(ctx, models.TaskDefaultPurpose(t.ID))
	return def.Binding != (assistantwire.ModelBinding{}), err
}

// withDefaultLauncher notes for t's start that its launcher is the owner's default for scheduled tasks, where t names nothing
// of its own. A record with a model or an effort alone counts as named: the launcher saved with it does not say who chose it.
func (c *Component) withDefaultLauncher(ctx context.Context, t Task) context.Context {
	record, err := c.host.Models().ModelRecord(ctx, "task."+t.ID)
	if err != nil || t.Tier != "" || record.Pool != "" || record.Binding != (assistantwire.ModelBinding{}) {
		return ctx
	}
	return models.WithScheduledDefault(ctx, models.TaskDefaultPurpose(t.ID))
}

// KeepsFollowupModel is FollowupKeepsModel for message p, as it is sent or as the queue kept it. One that can't be told
// keeps its own.
func (c *Component) KeepsFollowupModel(ctx context.Context, machine, sid string, p map[string]any) bool {
	msg, ok := p["message_source"].(*proto.MessageSource)
	if !ok && p["message_source"] != nil {
		raw, err := json.Marshal(p["message_source"])
		if err != nil || json.Unmarshal(raw, &msg) != nil {
			return true
		}
	}
	keep, err := c.FollowupKeepsModel(ctx, machine, sid, msg)
	return keep || err != nil
}

// FollowupKeepsModel covers task conversations created before pick seeding. The task identifies
// the exception to following defaults. The session supplies what actually ran, even after a task edit.
func (c *Component) FollowupKeepsModel(ctx context.Context, machine, sid string, msg *proto.MessageSource) (bool, error) {
	if msg == nil || msg.Kind != proto.SourceFollowup || c.host.Models().FollowsDefaults(ctx, machine, sid) {
		return false, nil
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false, err
	}
	for _, task := range sc.Tasks {
		if task.RunMachineID == machine && task.RunSessionID == sid {
			sc.Mu.Unlock()
			return c.HasOwnModel(ctx, task)
		}
	}
	sc.Mu.Unlock()
	return false, nil
}

// A hidden launcher can be kept or inherited, but cannot be newly selected.
// Check before validation, which includes configured launchers even when hidden.
func (c *Component) checkTaskLauncherEdit(ctx context.Context, provider, saved, inherited string) error {
	name, ok := strings.CutPrefix(provider, "launcher.")
	if ok && provider != cmp.Or(saved, inherited) && slices.Contains(c.host.Models().HiddenLaunchers(ctx), name) {
		return i18n.Err("assistant-models.err_provider_missing")
	}
	return nil
}

// taskModel is a scheduled task's own launcher / model / effort from the schedule tools (schedule_routine,
// schedule_followup). A nil field is left as it is; an empty launcher (or model, or effort) clears that part, and
// clearing the launcher returns the task to Main chat. Validation is the one PATCH /model-config applies: the launcher
// has to be one the task's machine starts, and a model is checked on that machine. With save false it only validates
// (an existing task, before its schedule is changed).
func (c *Component) taskModel(ctx context.Context, taskID string, launcher, model, effort *string, save bool) (assistantwire.ModelBinding, error) {
	if !hasTaskModel(launcher, model, effort) {
		return assistantwire.ModelBinding{}, nil
	}
	if launcher != nil && *launcher != "" && !validTaskLauncherName(*launcher) {
		return assistantwire.ModelBinding{}, i18n.Err("assistant-schedule.bad_launcher", i18n.Args{"launcher": strconv.Quote(*launcher)})
	}
	ctx = models.WithSettingsMemo(ctx)
	id := "task." + taskID
	m := c.host.Models()
	if save {
		// Snapshot the revision in the request memo. Provider discovery and
		// validation below must leave the writer free while the node answers.
		m.LockModels()
		err := c.checkTaskModelWrite(ctx, taskID)
		if err == nil {
			_, err = m.ModelRecord(ctx, id)
		}
		m.UnlockModels()
		if err != nil {
			return assistantwire.ModelBinding{}, err
		}
	}
	providers := m.ModelProviders(ctx)
	p, err := m.ModelPurpose(ctx, id, providers)
	if err != nil {
		return assistantwire.ModelBinding{}, err
	}
	if len(p.Fields) == 0 {
		return assistantwire.ModelBinding{}, i18n.Err("assistant-models.err_purpose_readonly")
	}
	in := models.ModelPatch{Model: jsonStringOrNull(model), Effort: jsonStringOrNull(effort)}
	if launcher != nil {
		if *launcher == "" {
			in.Provider = json.RawMessage("null")
		} else {
			in.Provider, _ = json.Marshal(models.LauncherProvider(*launcher))
		}
	}
	b, err := models.PatchModel(p.Override, in)
	if err != nil {
		return assistantwire.ModelBinding{}, err
	}
	base, _, err := m.ModelBaseline(ctx, p)
	if err != nil {
		return assistantwire.ModelBinding{}, err
	}
	if err := c.checkTaskLauncherEdit(ctx, b.Provider, p.Override.Provider, base.Provider); err != nil {
		return b, err
	}
	if b.Provider == "" && (nonEmpty(model) || nonEmpty(effort)) && base.Provider != "" {
		// A model or effort without a launcher is checked against the launcher the task runs on now; store that
		// launcher too, or a later change to Main chat could pair the model with another agent.
		b.Provider = base.Provider
	}
	if p.Kind == "launcher" {
		if err := models.CheckModelID(b.Model); err != nil {
			return assistantwire.ModelBinding{}, err
		}
	}
	effective := models.MergeModel(base, b)
	if b != (assistantwire.ModelBinding{}) {
		if err := m.ValidateLauncherModel(models.WithLauncherPurpose(ctx, "assistant"), p.MachineID, effective); err != nil {
			return assistantwire.ModelBinding{}, err
		}
		if err := c.validateTaskExecutionModel(ctx, p, effective, true); err != nil {
			return assistantwire.ModelBinding{}, err
		}
		if effective.Model != "" || effective.Effort != "" {
			if err := c.preflightTaskModel(ctx, p.MachineID, effective); err != nil {
				return assistantwire.ModelBinding{}, err
			}
		}
	}
	if !save {
		return b, nil
	}
	m.LockModels()
	defer m.UnlockModels()
	if err := c.checkTaskModelWrite(ctx, taskID); err != nil {
		return assistantwire.ModelBinding{}, err
	}
	return b, m.SaveModelRecord(ctx, id, p.Revision, b)
}

// The owner may have selected content or deleted the task during discovery.
func (c *Component) checkTaskModelWrite(ctx context.Context, taskID string) error {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return err
	}
	defer sc.Mu.Unlock()
	i := sc.IndexLocked(taskID)
	if i < 0 {
		return errTaskEditGone
	}
	if sc.Tasks[i].PromptSelections {
		return ErrTaskSelectionsOwner
	}
	return nil
}

func (c *Component) preflightTaskModel(ctx context.Context, machine string, b assistantwire.ModelBinding) error {
	if d, ok := c.host.Device(ctx, machine); ok && d.Online {
		return c.checkTaskModelCapabilities(ctx, machine, b)
	}
	return nil
}

// SetTaskModel writes the task's own model configuration from the schedule tools.
func (c *Component) SetTaskModel(ctx context.Context, taskID string, launcher, model, effort *string) error {
	_, err := c.taskModel(ctx, taskID, launcher, model, effort, true)
	return err
}

// validateTaskModel checks what setTaskModel would write without writing it.
func (c *Component) validateTaskModel(ctx context.Context, taskID string, launcher, model, effort *string) error {
	_, err := c.taskModel(ctx, taskID, launcher, model, effort, false)
	return err
}

// validateDraftTaskModel checks a new task's explicit model against its launcher before the task is first saved.
// The existing SetTaskModel call remains the full validation and persistence point.
func (c *Component) validateDraftTaskModel(ctx context.Context, machine string, launcher, model *string) error {
	if model == nil || *model == "" {
		return nil
	}
	b := assistantwire.ModelBinding{Model: *model}
	if launcher != nil && *launcher != "" {
		b.Provider = models.LauncherProvider(*launcher)
	} else {
		base, err := c.TaskModelBaseline(ctx, "", machine)
		if err != nil {
			return err
		}
		b.Provider = base.Provider
	}
	return c.host.Models().ValidateLauncherModel(models.WithLauncherPurpose(ctx, "assistant"), machine, b)
}

// forgetTaskModel makes a deleted task's override inert, so a later task that happened to get the same id does not
// inherit it. Best effort: a task without a record writes nothing.
func (c *Component) forgetTaskModel(ctx context.Context, taskID string) {
	id := "task." + taskID
	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	r, err := c.host.Models().ModelRecord(ctx, id)
	if err != nil || (r.Revision == 0 && r.Binding == (assistantwire.ModelBinding{})) {
		return
	}
	if err := c.host.Models().SaveModelRecord(ctx, id, r.Revision, assistantwire.ModelBinding{}); err != nil {
		c.host.Logf("task %s: clear its model configuration: %v", taskID, err)
	}
}

func nonEmpty(v *string) bool { return v != nil && *v != "" }

// jsonStringOrNull is a tool argument as a sparse patch field: nil leaves the field out, "" clears it (null).
func jsonStringOrNull(v *string) json.RawMessage {
	if v == nil {
		return nil
	}
	if *v == "" {
		return json.RawMessage("null")
	}
	raw, _ := json.Marshal(*v)
	return raw
}
