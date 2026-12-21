package modelpool

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// This file holds the state-machine decision cores extracted from the node's modes.go in the W9-B3b modes part-2
// slice: partial-failure classification, the shift+tab step decision, the /effort confirm-key decision, the stopped
// Claude settings patch/diff, the runtime session.modes reply reconciliation, and the transcript/app/memory mode
// merge. The node keeps all locks, persistence, pane/process effects, i18n and coded-error projection.

// ApplyPartialMode marks a partial modes failure's data with delivered="unknown", partial=true and retryable=false,
// fills the detail when absent, and returns the i18n key for the summary plus whether the original message must be
// appended (a non-RPC error with a message). The node owns the rpc.Error extraction, i18n lookup and JSON encoding;
// the delivery sentinel and the "not_delivered" code are passed in from the node so the constants stay single-sourced.
func ApplyPartialMode(data map[string]json.RawMessage, code, origMsg, deliveredUnknown, notDelivered string) (key string, appendOriginal bool) {
	data["delivered"] = rawJSON(deliveredUnknown)
	data["partial"] = rawJSON(true)
	data["retryable"] = rawJSON(false)
	key = "rpc-errors.modes_partial_failed"
	switch code {
	case notDelivered:
		var reason string
		_ = json.Unmarshal(data["reason"], &reason)
		if reason == "terminal_finished" {
			key = "rpc-errors.modes_partial_terminal_finished"
		} else {
			key = "rpc-errors.modes_partial_not_delivered"
		}
	case screen.DialogOpen:
		key = "rpc-errors.modes_partial_dialog_open"
	case proto.CodeModesBypassUnavailable:
		key = "rpc-errors.modes_bypass_unavailable"
	}
	if _, hasDetail := data["detail"]; !hasDetail && origMsg != "" {
		data["detail"] = rawJSON(origMsg)
	}
	return key, code == "" && origMsg != ""
}

// TuiModeCycle is the order shift+tab walks through (Claude Code 2.1.x); bypassPermissions is only in the cycle of
// sessions started with it.
var TuiModeCycle = []string{"default", "acceptEdits", "plan", "auto", "bypassPermissions"}

// TuiModeAttempts is the number of shift+tab reads the mode loop makes: one full cycle plus the starting read.
func TuiModeAttempts() int { return len(TuiModeCycle) + 1 }

// TUI mode-step decisions. The node maps each to its effect (a key press or a coded refusal) and owns the Chinese
// refusal copy and the rpc error.
const (
	TuiModeStepDone       = "done"        // footer already shows the target mode
	TuiModeStepPress      = "press"       // a recognized different mode: press shift+tab
	TuiModeStepDialog     = "dialog"      // no composer and a dialog is on screen
	TuiModeStepNoComposer = "no_composer" // no composer and no dialog
)

// DecideTuiModeStep classifies one read of the TUI during tuiSetMode. dialogHead carries the dialog title for the
// refusal's data when the step is TuiModeStepDialog.
func DecideTuiModeStep(screenText, target string) (step string, dialogHead string) {
	cur := TuiMode(screenText)
	if cur == target {
		return TuiModeStepDone, ""
	}
	if cur == "" {
		if screen.ParseDialog(screenText) != nil || screen.Choosing(screenText) {
			return TuiModeStepDialog, screen.DialogHead(screenText)
		}
		return TuiModeStepNoComposer, ""
	}
	return TuiModeStepPress, ""
}

// EffortConfirmKey decides the /effort picker's confirmation key after the level keys are sent. When the 2.1.330
// binding is refreshed (refresh=true) the node has just re-read the screen in refreshedScreen; an empty key means the
// picker is no longer open and the caller returns the not-open sentinel. Otherwise a 2.1.2xx slider confirms with
// Enter and every other picker (the list and the session-slider) with "s".
func EffortConfirmKey(picker string, refresh bool, refreshedScreen string) (key string, notOpen bool) {
	if refresh {
		if k := EffortSliderConfirmKey(refreshedScreen); k != "" {
			return k, false
		}
		return "", true
	}
	if picker == "slider" {
		return "enter", false
	}
	return "s", false
}

// StoppedSettingsPatch is the pure write plan and change diff for saveStoppedClaudeSettings: which fields the stop
// record should take and whether anything the caller asked for actually differs from the previous values.
type StoppedSettingsPatch struct {
	mode       string
	prevMode   string
	modeAt     int64
	setMode    bool
	effort     string
	setEffort  bool
	model      string // the stored model (may be "" when the request clears the model)
	setModel   bool
	changedAny bool
}

// NewStoppedSettingsPatch builds the patch from the requested mode/effort/model, the resolved storedModel, the clock
// stamp and the previous mode/effort/model the session had.
func NewStoppedSettingsPatch(mode, effort, requestedModel, storedModel string, nowNano int64, prevMode, prevEffort, prevModel string) StoppedSettingsPatch {
	p := StoppedSettingsPatch{
		mode:      mode,
		prevMode:  prevMode,
		modeAt:    nowNano,
		setMode:   mode != "",
		effort:    effort,
		setEffort: effort != "",
		model:     storedModel,
		setModel:  requestedModel != "",
	}
	p.changedAny = (mode != "" && mode != prevMode) ||
		(effort != "" && effort != prevEffort) ||
		(requestedModel != "" && storedModel != prevModel)
	return p
}

// SetMode reports whether the record takes the requested mode.
func (p StoppedSettingsPatch) SetMode() bool { return p.setMode }

// Mode is the requested mode.
func (p StoppedSettingsPatch) Mode() string { return p.mode }

// PrevMode is the session's previous mode before applying the patch.
func (p StoppedSettingsPatch) PrevMode() string { return p.prevMode }

// ModeAt is the Unix-nano stamp for the explicit mode pick.
func (p StoppedSettingsPatch) ModeAt() int64 { return p.modeAt }

// SetEffort reports whether the record takes the requested effort.
func (p StoppedSettingsPatch) SetEffort() bool { return p.setEffort }

// Effort is the requested effort.
func (p StoppedSettingsPatch) Effort() string { return p.effort }

// SetModel reports whether the record touches the model field.
func (p StoppedSettingsPatch) SetModel() bool { return p.setModel }

// Model is the model to store ("" clears it for a default alias).
func (p StoppedSettingsPatch) Model() string { return p.model }

// ChangedAny reports whether any requested value differs from the previous one.
func (p StoppedSettingsPatch) ChangedAny() bool { return p.changedAny }

// GuestModeEscalation reports whether a guest runtime reply named a permission mode beyond default, which the node
// treats as an escalation and revokes the guest.
func GuestModeEscalation(replyMode string) bool {
	return replyMode != "" && replyMode != proto.ModeDefault
}

// ReconcileRuntimeMode applies the two post-call rules to a runtime session.modes reply: an inbox reply may not land
// on auto/plan/bypass (the sanitized reply is ignored), and an auto request that comes back bypass on a normal
// (non-inbox, non-guest) runtime is recorded as a degradation. It returns the effective mode to record (the current
// mode when the reply is absent, equal, unknown or sanitized away) and whether the auto->bypass degradation happened.
func ReconcileRuntimeMode(reply, requested, current string, isInbox, isGuest bool) (effective string, autoDegraded bool) {
	if reply == "" || reply == current || !slices.Contains(proto.PermissionModes, reply) {
		return current, false
	}
	adopted := reply
	if isInbox && (adopted == "auto" || adopted == proto.ModePlan || (requested != proto.ModeBypass && adopted == proto.ModeBypass)) {
		adopted = ""
	}
	if adopted == "" {
		return current, false
	}
	degraded := !isInbox && !isGuest && requested == "auto" && adopted == proto.ModeBypass
	return adopted, degraded
}

// ModeMerge is the ordered mode/effort selection for currentModesWithEffort. All timestamps are the values the node
// read from its transcript meta, persisted session state and in-memory mode ledger.
type ModeMerge struct {
	transcriptMode     string
	transcriptEffort   string
	transcriptSandbox  string
	transcriptModeAt   time.Time
	transcriptEffortAt time.Time
	assistantSession   bool

	appMode                string
	appEffort              string
	resumeRecord           bool // the persisted AppMode is a terminal/external resume pick
	appModeAfterTranscript bool

	memoryMode     string
	memoryEffort   string
	memoryModeAt   time.Time
	memoryEffortAt time.Time

	confirmed  string
	observedAt time.Time

	dispatchReadonly bool
}

// NewModeMerge builds the merge inputs. appModeAfterTranscript is the node's precomputed
// "AppModeAt>0 && AppModeAt.After(transcriptModeAt)" clause (the zero stamp must not count as newer).
func NewModeMerge(
	transcriptMode, transcriptEffort, transcriptSandbox string,
	transcriptModeAt, transcriptEffortAt time.Time,
	assistantSession bool,
	appMode, appEffort string,
	resumeRecord, appModeAfterTranscript bool,
	memoryMode, memoryEffort string,
	memoryModeAt, memoryEffortAt time.Time,
	confirmed string, observedAt time.Time,
	dispatchReadonly bool,
) ModeMerge {
	return ModeMerge{
		transcriptMode:         transcriptMode,
		transcriptEffort:       transcriptEffort,
		transcriptSandbox:      transcriptSandbox,
		transcriptModeAt:       transcriptModeAt,
		transcriptEffortAt:     transcriptEffortAt,
		assistantSession:       assistantSession,
		appMode:                appMode,
		appEffort:              appEffort,
		resumeRecord:           resumeRecord,
		appModeAfterTranscript: appModeAfterTranscript,
		memoryMode:             memoryMode,
		memoryEffort:           memoryEffort,
		memoryModeAt:           memoryModeAt,
		memoryEffortAt:         memoryEffortAt,
		confirmed:              confirmed,
		observedAt:             observedAt,
		dispatchReadonly:       dispatchReadonly,
	}
}

// PlanModesWrite is the pure field-diff for writeModes: it compares the session state's current mode/effort/cwd with
// the requested write and reports which fields must change. The node applies the patch to its sessionState and owns
// persistence and the explicit/model-effort flags.
type ModesWritePatch struct {
	cwd            string
	setCwd         bool
	appMode        string
	setAppMode     bool
	setExplicit    bool
	appEffort      string
	setAppEffort   bool
	modelEffort    string
	setModelEffort bool
	changed        bool
}

// PlanModesWrite builds the patch from the current sessionState values and the requested write.
func PlanModesWrite(curCwd, curAppMode string, curAppModeExplicit bool, curAppEffort, curModelEffort, cwd, mode, effort string, explicit, modelEffort bool) ModesWritePatch {
	p := ModesWritePatch{}
	markExplicit := explicit && mode != ""
	if curCwd == "" && cwd != "" {
		p.cwd, p.setCwd, p.changed = cwd, true, true
	}
	if mode != "" && curAppMode != mode {
		p.appMode, p.setAppMode, p.changed = mode, true, true
	}
	if markExplicit && !curAppModeExplicit {
		p.setExplicit, p.changed = true, true
	}
	if effort != "" && curAppEffort != effort {
		p.appEffort, p.setAppEffort, p.changed = effort, true, true
	}
	if modelEffort && effort != "" && curModelEffort != effort {
		p.modelEffort, p.setModelEffort, p.changed = effort, true, true
	}
	return p
}

// SetCwd reports whether Cwd is set.
func (p ModesWritePatch) SetCwd() bool { return p.setCwd }

// Cwd is the cwd to set.
func (p ModesWritePatch) Cwd() string { return p.cwd }

// SetAppMode reports whether AppMode is set.
func (p ModesWritePatch) SetAppMode() bool { return p.setAppMode }

// AppMode is the mode to set.
func (p ModesWritePatch) AppMode() string { return p.appMode }

// SetExplicit reports whether AppModeExplicit must become true.
func (p ModesWritePatch) SetExplicit() bool { return p.setExplicit }

// SetAppEffort reports whether AppEffort is set.
func (p ModesWritePatch) SetAppEffort() bool { return p.setAppEffort }

// AppEffort is the effort to set.
func (p ModesWritePatch) AppEffort() string { return p.appEffort }

// SetModelEffort reports whether ModelEffort is set.
func (p ModesWritePatch) SetModelEffort() bool { return p.setModelEffort }

// ModelEffort is the model effort to set.
func (p ModesWritePatch) ModelEffort() string { return p.modelEffort }

// Changed reports whether any field differs.
func (p ModesWritePatch) Changed() bool { return p.changed }

// MergeModes resolves the authoritative mode and effort from transcript, persisted app state, the in-memory ledger and
// a confirmed terminal observation, in the same precedence order as the node's currentModesWithEffort.
func MergeModes(in ModeMerge) (mode, effort string) {
	mode, effort = in.transcriptMode, in.transcriptEffort
	effortAt := in.transcriptEffortAt
	if mode != "" && !slices.Contains(proto.PermissionModes, mode) && (in.transcriptSandbox != "" || in.assistantSession) {
		mode = ModeFromCodex(mode, in.transcriptSandbox)
	}
	if in.appMode != "" && (mode == "" || !in.resumeRecord || in.assistantSession || in.appModeAfterTranscript) {
		mode = in.appMode
	}
	if in.appEffort != "" {
		effort = in.appEffort
	}
	if in.memoryMode != "" && in.memoryModeAt.After(in.transcriptModeAt) {
		mode = in.memoryMode
	}
	if in.memoryEffort != "" && in.memoryEffortAt.After(effortAt) {
		effort = in.memoryEffort
		effortAt = in.memoryEffortAt
	}
	if in.observedAt.After(effortAt) {
		effort = in.confirmed
	}
	if in.dispatchReadonly {
		mode = proto.ModePlan
	}
	return mode, effort
}
