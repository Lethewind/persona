package modelpool

// modesport.go holds the narrow dependency-inversion ports, DTOs and
// port-driven mode engines extracted from internal/node/modes.go (W9-B3b Part 3).
// Node adapters implement these over *Node; this package never imports internal/node.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// ErrEffortPickerNotOpen is the engine-side counterpart of the node's
// errEffortPickerNotOpen: the /effort picker never appeared. The node wrapper
// maps it back to its own sentinel so white-box errors.Is checks keep working.
var ErrEffortPickerNotOpen = errors.New("effort picker not open")

// ErrEffortPickerStuck is the engine-side counterpart of the node's
// errEffortPickerStuck: the picker stayed on screen after confirming.
var ErrEffortPickerStuck = errors.New("effort picker stuck open")

// Box is the typed state of Claude Code's input box as the TUI effort/mode
// engines need it. Its fields stay unexported: node builds it through NewBox
// and the engine reads it through accessors, so no raw box shape crosses the
// port as an exported record.
type Box struct {
	text    string
	draft   bool
	seen    bool
	plain   bool
	unclear bool
}

// NewBox builds a Box from the node's box probe result.
func NewBox(text string, draft, seen, plain, unclear bool) Box {
	return Box{text: text, draft: draft, seen: seen, plain: plain, unclear: unclear}
}

// Text is the box's shown text.
func (b Box) Text() string { return b.text }

// Draft reports that the box holds text the command must not be typed over.
func (b Box) Draft() bool { return b.draft }

// Seen reports the box was read with colors and identified directly.
func (b Box) Seen() bool { return b.seen }

// Plain reports the box was read without colors and judged by its words.
func (b Box) Plain() bool { return b.plain }

// Unclear reports the probe could not tell a draft from a suggestion.
func (b Box) Unclear() bool { return b.unclear }

// Waiter is the injectable clock behind every settle/poll delay in the mode
// engines. Production node wires time.Sleep; rapid tests wire a no-op.
type Waiter func(time.Duration)

// NoWait is a Waiter that returns immediately, for tests and property runs.
func NoWait(time.Duration) {}

// PaneDriver is the cohesive port for driving one Claude Code TUI pane through
// the permission-mode cycle and the /effort picker. Node implements it over
// its pane/host calls and refusal/i18n projection; the engine owns the loop
// and decision order. This package never imports internal/node.
type PaneDriver interface {
	// ReadPane reads the visible pane text (the node adapter binds its kind/limit).
	ReadPane(ctx context.Context, pane string) (string, error)
	// SendKeys sends one or more key sequences to the pane.
	SendKeys(ctx context.Context, pane string, keys ...string) error
	// SendText types literal text into a pane that accepts typed input.
	SendText(ctx context.Context, pane, text string) error
	// HostPrompt submits a whole prompt on a host that types only submissions.
	HostPrompt(ctx context.Context, pane, text string) error
	// CanTypeText reports whether the host accepts incremental typed text.
	CanTypeText(pane string) bool
	// StrayPicker closes an /effort picker left open before the command; closed
	// reports whether one was found and closed.
	StrayPicker(ctx context.Context, pane string) (closed bool, err error)
	// ClosePicker closes an /effort picker the engine left open on failure.
	ClosePicker(ctx context.Context, pane string) error
	// ReadBox reads and probes the input box before typing a command.
	ReadBox(ctx context.Context, pane string) (Box, error)
	// DraftRefusal projects the input-draft refusal for the box state.
	DraftRefusal(box Box) error
	// Wait sleeps for d (time.Sleep in production).
	Wait(d time.Duration)
	// PaneGone reports whether err means the pane/process finished or is not running.
	PaneGone(err error) bool
	// DeliveryRefusal maps a key delivery error to a refusal when it is one.
	DeliveryRefusal(err error) error
	// NoPaneForModes projects the no-pane refusal for a session id.
	NoPaneForModes(id string) error
	// Refuse builds a coded refusal with a literal message and detail data.
	Refuse(code, message string, data json.RawMessage) error
	// Logf records a best-effort diagnostic.
	Logf(format string, args ...any)
}

// PartialModesErr preserves an error's code and details while marking
// delivered="unknown", partial=true and retryable=false (with a partial-change
// summary) when an earlier change in the same request (model, launcher
// cancellation or permission mode) already took effect. Clients reconcile
// current settings while client_ops records the partial request as "unknown"
// instead of "failed". The delivered/not-delivered markers are node-owned
// delivery vocabulary passed in by the adapter.
func PartialModesErr(err error, deliveredUnknown, notDelivered string) error {
	if err == nil {
		return nil
	}
	var re *rpc.Error
	code := ""
	origMsg := err.Error()
	var data map[string]json.RawMessage
	if errors.As(err, &re) {
		code = re.Code
		origMsg = re.Message
		if len(re.Data) > 0 {
			_ = json.Unmarshal(re.Data, &data)
		}
	}
	if data == nil {
		data = map[string]json.RawMessage{}
	}
	partialKey, appendOrig := ApplyPartialMode(data, code, origMsg, deliveredUnknown, notDelivered)
	msg := i18n.T(i18n.Default, partialKey)
	if appendOrig {
		msg += "：" + origMsg
	}
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: msg, Data: b}
}

// TraexAgent is the canonical TRAE CLI agent family name (node's traex.Agent).
const TraexAgent = "traex"

// assistantEffortLevels is the closed Claude effort vocabulary including
// EffortAuto, matching the node package var effortLevels.
var assistantEffortLevels = append([]string{EffortAuto}, proto.EffortLevels...)

// AssistantValidationPort supplies the node-owned validation facts the
// assistant mode/effort gates need. Node implements it over its process and
// session state and its coded refusal projection.
type AssistantValidationPort interface {
	// ValidModes projects a mode/effort vocabulary failure into the node's
	// coded bad_request refusal (it is the node validModes helper).
	ValidModes(mode, effort string) error
	// AssistantAgent resolves a launcher name to its agent family.
	AssistantAgent(ctx context.Context, launcher string) (string, error)
	// LauncherAgentType maps a launcher/agent name to its canonical agent type.
	LauncherAgentType(name string) string
	// SessionProc reports the registered process agent and liveness for id.
	SessionProc(id string) (agent string, alive, found bool)
	// StateLauncher returns the persisted launcher for id ("" when absent).
	StateLauncher(id string) string
	// ConversationAgent returns the agent the conversation is bound to.
	ConversationAgent(id string) string
}

// ValidateAssistantModes validates a start's mode/effort against the launcher
// it runs on: a Codex start takes Codex's own effort list (ultra included),
// TRAE CLI uses the same vocabulary without auto. Ordinary Claude levels stay
// a cheap check; unknown levels never become valid through a probe.
func ValidateAssistantModes(ctx context.Context, launcher, mode, effort string, p AssistantValidationPort) error {
	if err := p.ValidModes(mode, ""); err != nil {
		return err
	}
	if effort == "" || slices.Contains(assistantEffortLevels, effort) {
		return nil
	}
	if !slices.Contains(proto.CodexEffortLevels, effort) {
		return p.ValidModes(mode, effort)
	}
	if launcher == "" {
		launcher = "claude"
	}
	agent, err := p.AssistantAgent(ctx, launcher)
	if err != nil {
		return err
	}
	return ValidateModesForAgent(p.LauncherAgentType(agent), mode, effort)
}

// ValidateAssistantSessionModes validates a mode/effort change for a live or
// persisted assistant session. A live Codex/TRAE process accepts its own
// vocabulary; an unknown effort on a non-Codex launcher falls back to the
// strict Claude check, preserving the historical tolerance.
func ValidateAssistantSessionModes(ctx context.Context, id, mode, effort string, p AssistantValidationPort) error {
	if err := p.ValidModes(mode, ""); err != nil {
		return err
	}
	if effort == "" || slices.Contains(assistantEffortLevels, effort) {
		return nil
	}
	if !slices.Contains(proto.CodexEffortLevels, effort) {
		return p.ValidModes(mode, effort)
	}
	if agent, alive, found := p.SessionProc(id); found && alive {
		if agent == "codex" || agent == TraexAgent {
			return nil
		}
		return p.ValidModes(mode, effort)
	}
	launcher := p.StateLauncher(id)
	if launcher == "" {
		if agent := p.ConversationAgent(id); agent == "codex" || agent == TraexAgent {
			return nil
		}
	}
	if err := ValidateAssistantModes(ctx, launcher, mode, effort, p); err != nil {
		if strings.Contains(err.Error(), "unknown effort level") {
			return p.ValidModes(mode, effort)
		}
		return err
	}
	return nil
}

// AutoModeServerEnv is the environment variable naming a configured
// auto-mode classifier server. A gateway start that already has one must not
// downgrade the default permission mode.
const AutoModeServerEnv = "CLAUDE_CODE_AUTO_MODE_SERVER"

// GatewayPort supplies the node-owned launcher/probe/settings facts the
// gateway default-mode decision needs. Every method is a thin bind over an
// existing Node or package helper; this package never imports internal/node.
type GatewayPort interface {
	// Home is the node's runtime home directory (used for ~/.claude defaults).
	Home() string
	// StartDirRaw returns the configured Claude start directory before home
	// expansion ("" when unset).
	StartDirRaw() string
	// KeptProbe returns the cached probe for a non-Claude launcher. probe is
	// the opaque node Probe value handed back to EffectiveEnv/Endpoint; args
	// and the CLAUDE_CONFIG_DIR entry are the fields the decision reads.
	KeptProbe(ctx context.Context, launcher string) (probe any, args []string, configDir string, ok bool)
	// ManagedBaseURL resolves a managed launcher's gateway base URL.
	ManagedBaseURL(managed proto.ManagedLauncher) string
	// AnthropicEndpoint reports whether endpoint is the official Anthropic API.
	AnthropicEndpoint(endpoint string) bool
	// SettingsArg returns the --settings path from argv ("" when absent).
	SettingsArg(args []string) string
	// ManagedConfigDir returns a managed launcher's CLAUDE_CONFIG_DIR.
	ManagedConfigDir(managed proto.ManagedLauncher) string
	// LauncherEnvVars parses a launcher's raw Env block into KEY=VALUE pairs.
	LauncherEnvVars(raw string) [][2]string
	// EffectiveEnv resolves the effective value of key across probe/env/settings.
	EffectiveEnv(probe any, ownSettings, configDir, cwd, home, key string) string
	// Endpoint resolves the gateway endpoint for a probe/settings combination.
	Endpoint(probe any, ownSettings, configDir, cwd, home string) string
	// SettingsDefaultMode reads permissions.defaultMode from the settings chain.
	SettingsDefaultMode(args []string, cwd, configDir, home string) string
	// AgentType resolves a launcher name to its agent type ("" when unknown).
	AgentType(launcher string) string
	// Getenv reads a process environment variable.
	Getenv(key string) string
}

// ClaudeGatewayDefaultMode returns proto.ModeDefault when a fresh Claude Code
// start with no explicit permission mode talks to a non-Anthropic gateway
// without a configured auto-mode classifier server and without a non-auto
// permissions.defaultMode. Newer Claude Code releases otherwise default to
// auto mode, where every tool call fails with no classifier verdict behind a
// model gateway.
func ClaudeGatewayDefaultMode(ctx context.Context, launcher, cwd, configDir string, managed proto.ManagedLauncher, managedHere bool, p GatewayPort) string {
	var args []string
	var ownSettings string
	var endpoint string
	var autoServer string
	var probe any
	if configDir == "" {
		if dir := p.StartDirRaw(); dir != "" {
			configDir = proto.ExpandHome(dir, p.Home())
		}
	}
	if managedHere {
		if managed.AgentType() != "claude" {
			return ""
		}
		args = managed.Args
		if ArgsPermissionMode(args) != "" {
			return ""
		}
		endpoint = p.ManagedBaseURL(managed)
		if p.AnthropicEndpoint(endpoint) {
			return ""
		}
		ownSettings = p.SettingsArg(args)
		if configDir == "" {
			configDir = p.ManagedConfigDir(managed)
		}
		if configDir == "" && p.Home() != "" {
			configDir = filepath.Join(p.Home(), ".claude")
		}
		envHasAutoServer := false
		for _, kv := range p.LauncherEnvVars(managed.Env) {
			if kv[0] == AutoModeServerEnv {
				autoServer, envHasAutoServer = strings.TrimSpace(kv[1]), true
			}
		}
		if !envHasAutoServer {
			autoServer = p.EffectiveEnv(nil, ownSettings, configDir, cwd, p.Home(), AutoModeServerEnv)
		}
	} else {
		if launcher != "" && launcher != "claude" {
			if agent := p.AgentType(launcher); agent != "" && agent != "claude" {
				return ""
			}
			if pr, probedArgs, probedConfigDir, ok := p.KeptProbe(ctx, launcher); ok {
				probe = pr
				args = probedArgs
				ownSettings = p.SettingsArg(args)
				if configDir == "" {
					configDir = probedConfigDir
				}
			}
		}
		if ArgsPermissionMode(args) != "" {
			return ""
		}
		if configDir == "" {
			configDir = p.Getenv("CLAUDE_CONFIG_DIR")
		}
		if configDir == "" && p.Home() != "" {
			configDir = filepath.Join(p.Home(), ".claude")
		}
		endpoint = p.Endpoint(probe, ownSettings, configDir, cwd, p.Home())
		if p.AnthropicEndpoint(endpoint) {
			return ""
		}
		autoServer = p.EffectiveEnv(probe, ownSettings, configDir, cwd, p.Home(), AutoModeServerEnv)
	}
	if strings.TrimSpace(autoServer) != "" {
		return ""
	}
	if cfgMode := p.SettingsDefaultMode(args, cwd, configDir, p.Home()); cfgMode != "" && cfgMode != "auto" {
		return ""
	}
	return proto.ModeDefault
}

// AssistantModesPort binds the node-owned assistant process and owner-node
// effects the mode/effort application loop needs. The process handle is opaque
// to this package; the node adapter asserts it to *assistantProc. The engine
// owns the field loop, request shapes, restart/skip decisions and failure
// ordering; the adapter keeps locks, owner routing and node error types.
type AssistantModesPort interface {
	// ProcAppServer reports an app-server launcher, whose settings arrive per turn.
	ProcAppServer(proc any) bool
	// LockSettings/UnlockSettings hold the process settingsMu across a sync.
	LockSettings(proc any)
	UnlockSettings(proc any)
	// ModesOf reads the owner node's current mode/effort projection for the proc id.
	ModesOf(proc any) (mode, effort string)
	// IsGuest reports whether the proc conversation is a guest session.
	IsGuest(proc any) bool
	// ProcMode reads the process's current mode under its mutex.
	ProcMode(proc any) string
	// ProcEffort reads the process's current effort under its mutex.
	ProcEffort(proc any) string
	// MemoryEffortAuto reports whether the owner memory records effort auto.
	MemoryEffortAuto(proc any) bool
	// ProcEffortResolution reads the model-effort override fields under the
	// process mutex: UseEffort, model.Effort, proc.effort and Exec.Spec.Effort.
	ProcEffortResolution(proc any) (useEffort bool, modelEffort, procEffort, execSpecEffort string)
	// ProcField returns the stored previous value for field and whether setting
	// want would require a restart (the locked needsRestart helpers).
	ProcField(proc any, field, want string) (previous string, restart bool)
	// ProcControl sends one settings control request and waits for acceptance.
	ProcControl(ctx context.Context, proc any, req json.RawMessage) error
	// RecordAssistantMode persists one accepted/restored field through the node
	// recordAssistantMode effect (which resolves the owner node itself).
	RecordAssistantMode(proc any, field, value string, explicit bool)
	// GuestAgentError is the refusal for a guest trying to leave default mode.
	GuestAgentError() error
	// ControlTimeout extracts the node control-timeout detail from err.
	ControlTimeout(err error) (stage string, wait time.Duration, ok bool)
	// ShortID returns the short log form of the proc id.
	ShortID(proc any) string
	// ProcBornAgeMS returns elapsed milliseconds since the process was born.
	ProcBornAgeMS(proc any) int64
	// Logf records a diagnostic through the owner node logger.
	Logf(format string, args ...any)
	// MarkStopReason records the failure reason on the process under its mutex.
	MarkStopReason(proc any, reason string)
	// StopProc stops the unconfirmed process so a late response cannot apply.
	StopProc(proc any)
	// UnconfirmedError projects an unconfirmed control failure into the node's
	// assistantControlUnconfirmed error carrying the coded refusal and cause.
	UnconfirmedError(err error) error
}

// SyncAssistantModes applies the settings for a new or resumed process before
// its next message. It skips app-server launchers (they receive settings with
// each turn) and resolves the effective mode/effort from the owner projection,
// guest policy, memory auto marker and the process model-effort override.
func SyncAssistantModes(ctx context.Context, proc any, p AssistantModesPort) error {
	if p.ProcAppServer(proc) {
		return nil // App-server launchers get their settings with each turn (codexPolicy).
	}
	p.LockSettings(proc)
	defer p.UnlockSettings(proc)
	mode, effort := p.ModesOf(proc)
	if p.IsGuest(proc) {
		curMode := p.ProcMode(proc)
		if curMode != "" && curMode != proto.ModeDefault {
			mode = proto.ModeDefault
		} else {
			mode = ""
		}
	}
	if p.MemoryEffortAuto(proc) {
		// The concrete level in the transcript is what auto resolved to, not a new choice.
		effort = EffortAuto
	}
	useEffort, modelEffort, procEffort, execSpecEffort := p.ProcEffortResolution(proc)
	if useEffort {
		effort = modelEffort
		if effort == "" && procEffort != "" && procEffort != EffortAuto && execSpecEffort == "" {
			// A running Claude process keeps its prior apply_flag_settings effortLevel
			// until cleared back to auto (effortLevel: null). Folded-suffix models carry
			// effort in WireModel (Exec.Spec.Effort != "") and skip wire control.
			effort = EffortAuto
		}
	}
	return SetAssistantModes(ctx, proc, mode, effort, false, p)
}

// SetAssistantModes commits each field only after Claude acknowledges it. A
// refused startup setting also restores the previously recorded choice, so the
// next message does not silently retry it. settingsMu is held by the caller for
// the sync path; this loop pushes no list itself.
func SetAssistantModes(ctx context.Context, proc any, mode, effort string, explicit bool, p AssistantModesPort) error {
	if p.IsGuest(proc) && mode != "" && mode != proto.ModeDefault {
		return p.GuestAgentError()
	}
	for _, field := range []string{"mode", "effort"} {
		want := mode
		if field == "effort" {
			want = effort
		}
		previous, restart := p.ProcField(proc, field, want)
		if want == "" || restart {
			continue
		}
		var err error
		if want != previous {
			req := rawJSON(procControlRequest{Subtype: "set_permission_mode", Mode: want})
			if field == "effort" {
				var level any = want
				if want == EffortAuto {
					level = nil
				}
				req = rawJSON(procControlRequest{Subtype: "apply_flag_settings", Settings: &flagSettings{EffortLevel: level}})
			}
			err = p.ProcControl(ctx, proc, req)
		}
		if err != nil {
			// Startup may already have recorded both requested values. Restore every field that was not
			// accepted, including an effort request we never reached after a refused mode.
			p.RecordAssistantMode(proc, field, previous, false)
			if field == "mode" && effort != "" {
				previousEffort := p.ProcEffort(proc)
				p.RecordAssistantMode(proc, "effort", previousEffort, false)
			}
			var refused *rpc.Error
			if !errors.As(err, &refused) {
				// An unconfirmed request might still apply later. Retire this process so a late response
				// cannot leave the conversation running with a setting the client was told had failed.
				if stage, wait, ok := p.ControlTimeout(err); ok {
					p.Logf("assistant %s: control_timeout stage=%s wait_ms=%d", p.ShortID(proc), stage, wait.Milliseconds())
				}
				p.MarkStopReason(proc, err.Error())
				p.Logf("assistant %s: control request %s failed after startup elapsed_ms=%d: %v; stopping process from node", p.ShortID(proc), field, p.ProcBornAgeMS(proc), err)
				p.StopProc(proc)
				return p.UnconfirmedError(err)
			}
			return err
		}
		p.RecordAssistantMode(proc, field, want, field == "mode" && explicit)
	}
	return nil
}

// EffortPickerDefaultHint is the hint under the /effort picker's marker when it
// sits on the model's default level.
const EffortPickerDefaultHint = "The default effort for this model"

// DriveTuiMode presses shift+tab until the footer shows target, reporting
// whether any key was pressed. It is the port-driven body of the node's
// tuiSetMode: every read, key send, delay and refusal is supplied by d.
func DriveTuiMode(ctx context.Context, d PaneDriver, id, pane, target string) (bool, error) {
	changed := false
	for range len(TuiModeCycle) + 1 {
		text, err := d.ReadPane(ctx, pane)
		if err != nil {
			if d.PaneGone(err) {
				return changed, d.NoPaneForModes(id)
			}
			return changed, err
		}
		switch step, dialogHead := DecideTuiModeStep(text, target); step {
		case TuiModeStepDone:
			return changed, nil
		case TuiModeStepDialog:
			return changed, d.Refuse(screen.DialogOpen, "终端里没看到 Claude Code 的输入框（可能有对话框挡着）", rawJSON(refusalData{Delivered: "none", Dialog: dialogHead}))
		case TuiModeStepNoComposer:
			return changed, d.Refuse(proto.CodeModesNoComposer, "终端里没看到 Claude Code 的输入框（可能有对话框挡着）", rawJSON(refusalData{Delivered: "none", Retryable: boolPtr(true)}))
		}
		if err := d.SendKeys(ctx, pane, "shift+tab"); err != nil {
			if d.PaneGone(err) {
				return changed, d.NoPaneForModes(id)
			}
			if r := d.DeliveryRefusal(err); r != nil {
				return changed, r
			}
			return changed, err
		}
		changed = true
		d.Wait(350 * time.Millisecond)
	}
	if target == proto.ModeBypass {
		return changed, d.Refuse(proto.CodeModesBypassUnavailable, "「全部放行」只能在新开 Agent 时选，运行中切不过去", rawJSON(refusalData{Delivered: "none"}))
	}
	return changed, d.Refuse(proto.CodeModesTUIFailed, fmt.Sprintf("切换权限模式没成功：终端里循环一圈也没出现 %s", target), rawJSON(refusalData{Mode: target, Retryable: boolPtr(true)}))
}

// DriveEffort opens /effort, moves to level and follows the picker's
// confirmation hints. A picker left open is closed first; once /effort is
// typed, every failure path that leaves the picker on screen closes it.
func DriveEffort(ctx context.Context, d PaneDriver, pane, effort string) (err error) {
	box, err := d.ReadBox(ctx, pane)
	if err != nil || box.Draft() && !box.Seen() {
		// No box seen with colors: a picker left open may hide it. Closed, the box is read again.
		if closed, cerr := d.StrayPicker(ctx, pane); cerr != nil {
			return cerr
		} else if closed {
			box, err = d.ReadBox(ctx, pane)
		}
	}
	if err != nil {
		return err
	}
	if box.Draft() {
		return d.DraftRefusal(box)
	}
	if !d.CanTypeText(pane) { // a host that types only whole submissions (herdr-core): the command is one
		if err := d.HostPrompt(ctx, pane, "/effort"); err != nil {
			if r := d.DeliveryRefusal(err); r != nil {
				return r
			}
			return err
		}
	} else {
		if err := d.SendText(ctx, pane, "/effort"); err != nil {
			return err
		}
		d.Wait(300 * time.Millisecond)
		if err := d.SendKeys(ctx, pane, "enter"); err != nil {
			return err
		}
	}
	// From here the picker may be on the screen, or come up late: whatever went wrong, it is not left there.
	pickerGone := false // seen closed after the confirm: what went wrong came after it
	defer func() {
		if err == nil || pickerGone {
			return
		}
		if cerr := d.ClosePicker(ctx, pane); cerr != nil {
			d.Logf("pane %s: the /effort picker may still be open after %v: %v", pane, err, cerr)
		}
	}()
	var picker string
	var refreshConfirmKey bool
	for range 15 {
		d.Wait(200 * time.Millisecond)
		if s, err := d.ReadPane(ctx, pane); err == nil {
			if picker = EffortPicker(s); picker != "" {
				refreshConfirmKey = EffortSliderConfirmKey(s) != ""
				break
			}
		}
	}
	if picker == "" {
		_ = d.SendKeys(ctx, pane, "esc") // as before; the picker may still come up, and is watched for below
		return ErrEffortPickerNotOpen
	}
	if effort == EffortAuto {
		if err := PickDefaultEffort(ctx, d, pane); err != nil {
			return err
		}
	} else if err := d.SendKeys(ctx, pane, EffortPickerKeys(effort)...); err != nil {
		return err
	}
	d.Wait(150 * time.Millisecond)
	confirm, _ := EffortConfirmKey(picker, false, "")
	if refreshConfirmKey {
		// The binding can change with the selected level in Claude Code 2.1.330 and later.
		s, err := d.ReadPane(ctx, pane)
		if err != nil {
			return err
		}
		var confirmNotOpen bool
		confirm, confirmNotOpen = EffortConfirmKey(picker, true, s)
		if confirmNotOpen {
			return ErrEffortPickerNotOpen
		}
	}
	if err := d.SendKeys(ctx, pane, confirm); err != nil {
		return err
	}
	for range 15 {
		d.Wait(200 * time.Millisecond)
		s, err := d.ReadPane(ctx, pane)
		if err == nil && EffortPicker(s) == "" {
			pickerGone = true
			return EffortOutcome(s, effort)
		}
	}
	return ErrEffortPickerStuck
}

// PickDefaultEffort walks the open /effort picker from the left until its
// marker is on the model's default level (the picker shows
// EffortPickerDefaultHint under it). That is auto for this session.
func PickDefaultEffort(ctx context.Context, d PaneDriver, pane string) error {
	if err := d.SendKeys(ctx, pane, EffortPickerKeys(EffortPickerLevels[0])...); err != nil {
		return err
	}
	for i := range EffortPickerLevels {
		if i > 0 {
			if err := d.SendKeys(ctx, pane, "right"); err != nil {
				return err
			}
		}
		d.Wait(200 * time.Millisecond)
		s, err := d.ReadPane(ctx, pane)
		if err != nil {
			return err
		}
		if strings.Contains(s, EffortPickerDefaultHint) {
			return nil
		}
	}
	return fmt.Errorf("思考强度的选择器里没找到模型的默认档位（可能被组织设置覆盖了），已取消")
}

// StoppedState is the slice of a session's persisted state the stopped-settings
// decision reads: its launcher (for model resolution) and its current model.
type StoppedState struct {
	launcher string
	model    string
}

// NewStoppedState builds a StoppedState from the node session record.
func NewStoppedState(launcher, model string) StoppedState {
	return StoppedState{launcher: launcher, model: model}
}

// Launcher is the session's launcher name.
func (s StoppedState) Launcher() string { return s.launcher }

// Model is the session's recorded model.
func (s StoppedState) Model() string { return s.model }

// StoppedSettingsPort is the cohesive store/gate the stopped-Claude settings
// engine runs against. Node implements every predicate, filesystem read and
// state write over its own records; the engine owns the eligibility order,
// model resolution/normalization and the patch decision.
type StoppedSettingsPort interface {
	ValidID(id string) bool
	IsAssistantSession(id string) bool
	IsRuntimeAssistant(id string) bool
	IsGuest(id string) bool
	OutsideClaude(id string) bool
	ExternalCodex(id string) bool
	HasCodexPath(id string) bool
	HasTraexPath(id string) bool
	RuntimeBelongsOrKnown(id string) bool
	SwitchingRefusal(id string) error
	StateAvailable() bool
	AwaitStateLoaded(ctx context.Context) error
	StateGet(id string) (StoppedState, bool)
	StoppedLauncherOK(launcher string) bool
	TranscriptPath(id string) string
	TranscriptCwd(path string) string
	SessionCwd(id string) string
	ValidateModes(mode, effort string) error
	ModelCommand(model string) error
	IsDefaultAlias(model string) bool
	ResolveModel(ctx context.Context, launcher, model string) (string, error)
	ModesOf(id string) (mode, effort string)
	PickedModel(id string) string
	NowNano() int64
	// UpdateExisting applies patch to an existing record; reports whether the
	// record was present and updated.
	UpdateExisting(id string, patch StoppedSettingsPatch) bool
	// CreateExternal creates the external-resume record carrying patch.
	CreateExternal(id, cwd string, patch StoppedSettingsPatch)
	SetRestartCleared(id string)
	NoteModes(id, mode, effort string)
	ClearMemoryModel(id string)
	NoteModel(id, model string)
	FollowResumeMode(id, mode string)
	ForgetOfflineScan()
	NotifySessions()
	Logf(format string, args ...any)
}

// SaveStoppedSettings records permission_mode, model and/or effort picks on a
// stopped Claude Code terminal session so they take effect on its next Resume
// or send-triggered start. It is the port-driven body of the node's
// saveStoppedClaudeSettings; the gate order and returned (saved, changed) are
// unchanged.
func SaveStoppedSettings(ctx context.Context, p StoppedSettingsPort, id, model, mode, effort string) (saved, changed bool, err error) {
	model = strings.TrimSpace(model)
	if !p.ValidID(id) || (model == "" && mode == "" && effort == "") || p.IsAssistantSession(id) || p.IsRuntimeAssistant(id) {
		return false, false, nil
	}
	if p.IsGuest(id) {
		return false, false, nil
	}
	if p.OutsideClaude(id) {
		return false, false, nil
	}
	if p.ExternalCodex(id) || p.HasCodexPath(id) || p.HasTraexPath(id) {
		return false, false, nil
	}
	if p.RuntimeBelongsOrKnown(id) {
		return false, false, nil
	}
	if err := p.SwitchingRefusal(id); err != nil {
		return false, false, err
	}
	if !p.StateAvailable() {
		return false, false, nil
	}
	if err := p.AwaitStateLoaded(ctx); err != nil {
		return false, false, err
	}
	if p.IsAssistantSession(id) || p.IsRuntimeAssistant(id) {
		return false, false, nil
	}
	if p.IsGuest(id) {
		return false, false, nil
	}
	st, had := p.StateGet(id)
	if had {
		if !p.StoppedLauncherOK(st.Launcher()) {
			return false, false, nil
		}
		if st.Launcher() == "" && p.TranscriptPath(id) == "" {
			return false, false, nil
		}
	} else if p.TranscriptPath(id) == "" {
		return false, false, nil
	}
	if mode != "" || effort != "" {
		if err := p.ValidateModes(mode, effort); err != nil {
			return false, false, err
		}
	}
	storedModel := ""
	if model != "" {
		if err := p.ModelCommand(model); err != nil {
			return false, false, err
		}
		if !p.IsDefaultAlias(model) {
			if had && st.Launcher() != "" {
				resolved, err := p.ResolveModel(ctx, st.Launcher(), model)
				if err != nil {
					return false, false, err
				}
				if resolved != "" {
					if err := p.ModelCommand(resolved); err != nil {
						return false, false, err
					}
					storedModel = resolved
				}
			} else {
				storedModel = model
			}
		}
	}
	prevMode, prevEffort := p.ModesOf(id)
	prevModel := st.Model()
	if picked := p.PickedModel(id); picked != "" {
		prevModel = picked
	}
	patch := NewStoppedSettingsPatch(mode, effort, model, storedModel, p.NowNano(), prevMode, prevEffort, prevModel)
	if had {
		if !p.UpdateExisting(id, patch) {
			return false, false, nil
		}
	} else {
		cwd := p.SessionCwd(id)
		if cwd == "" {
			if transcript := p.TranscriptPath(id); transcript != "" {
				cwd = p.TranscriptCwd(transcript)
			}
		}
		p.CreateExternal(id, cwd, patch)
	}
	p.SetRestartCleared(id)
	if mode != "" || effort != "" {
		p.NoteModes(id, mode, effort)
	}
	if model != "" {
		if storedModel == "" {
			p.ClearMemoryModel(id)
		} else {
			p.NoteModel(id, storedModel)
		}
	}
	if mode != "" && had {
		p.FollowResumeMode(id, mode)
	}
	p.ForgetOfflineScan()
	p.NotifySessions()
	changedAny := patch.ChangedAny()
	p.Logf("session %s: not running; recorded mode=%q effort=%q model=%q to apply on next start", id, mode, effort, model)
	return true, changedAny, nil
}

// GuestInfo is the guest-session facts the mode update gate needs.
type GuestInfo struct {
	isGuest bool
	isRoom  bool
	kind    string
	tools   []string
	cwd     string
}

// NewGuestInfo builds a GuestInfo from the node's guestSessionInfo result.
func NewGuestInfo(isGuest, isRoom bool, kind string, tools []string, cwd string) GuestInfo {
	return GuestInfo{isGuest: isGuest, isRoom: isRoom, kind: kind, tools: tools, cwd: cwd}
}

// IsGuest reports a guest conversation.
func (g GuestInfo) IsGuest() bool { return g.isGuest }

// IsRoom reports a room (meeting) guest.
func (g GuestInfo) IsRoom() bool { return g.isRoom }

// Kind is the guest runtime kind.
func (g GuestInfo) Kind() string { return g.kind }

// Tools are the guest's allowed tools.
func (g GuestInfo) Tools() []string { return g.tools }

// Cwd is the guest working directory.
func (g GuestInfo) Cwd() string { return g.cwd }

// RuntimeSession carries the session-state fields the runtime mode call needs.
type RuntimeSession struct {
	launcher  string
	guestRoom string
}

// NewRuntimeSession builds a RuntimeSession.
func NewRuntimeSession(launcher, guestRoom string) RuntimeSession {
	return RuntimeSession{launcher: launcher, guestRoom: guestRoom}
}

// Launcher is the session launcher.
func (s RuntimeSession) Launcher() string { return s.launcher }

// GuestRoom is the guest room id.
func (s RuntimeSession) GuestRoom() string { return s.guestRoom }

// ModesGate is the read/validation/refusal projection side of a mode update:
// session facts, origin/agent classification, the mode/effort validators and
// the node's coded/i18n error projection.
// UpdatePorts is the port the mode-update engine runs against.
type UpdatePorts interface {
	AwaitStateLoaded(ctx context.Context) error
	GuestInfo(id string) GuestInfo
	IsSubagentID(id string) bool
	GuestToolsRefusal(kind string, tools []string, isRoom bool) error
	IsAssistantSession(id string) bool
	SwitchingRefusal(id string) error
	TryCodexEffort(ctx context.Context, id, mode, effort string) (branch, applied bool, err error)
	ValidAssistantSessionModes(ctx context.Context, id, mode, effort string) error
	AssistantOrigin(id string) string
	ConversationAgent(id string) string
	RuntimeAssistant(id string) bool
	IsDispatchReadonly(id string) bool
	ValidModes(mode, effort string) error
	HasCodexPath(id string) bool
	HasTraexPath(id string) bool
	Refuse(code, message string, data json.RawMessage) error
	RefuseI18n(ctx context.Context, code, key string, data json.RawMessage) error
	PartialErr(err error) error
	NoPaneForModes(id string) error
	DialogMessage() string
	GuestAgentError() error
	NoteModes(id, mode, effort string)
	PersistModes(id, mode, effort string, explicit bool)
	PersistModesWithModelEffort(id, cwd, mode, effort string, explicit bool)
	NotifySessions()
	SetAutoDegraded(id string, degraded bool)
	SetRuntimeModeAck(id string, handle any, mode string)
	SetProcModelEffort(proc any, effort string, set bool)
	RevokeGuest(id, kind string)
	SessionProc(id string) any
	ProcAlive(proc any) bool
	ProcAgent(proc any) string
	LockProcSettings(proc any)
	UnlockProcSettings(proc any)
	ProcEffortRestart(proc any, effort string) bool
	ProcNeedsRestart(proc any, mode string) bool
	ProcTuiOnly(proc any) bool
	StopIdleForModeRestart(id string, proc any) (stopped, replaced bool)
	ApplyAssistantModes(ctx context.Context, proc any, mode, effort string) error
	CcPluginSetSettings(ctx context.Context, id, model, effort string) (handled bool, err error)
	CanBypassKnown(ctx context.Context, id string) (canBypass, procKnown bool)
	Restartable(ctx context.Context, id string) error
	QueueModeRestart(ctx context.Context, id, mode string) error
	IsRestartProcessUnknown(err error) bool
	PaneFor(ctx context.Context, id string) (string, error)
	PaneProcessStopped(ctx context.Context, id, pane string) bool
	SaveStopped(ctx context.Context, id, model, mode, effort string) (saved, changed bool, err error)
	DropModeRestart(id, mode string) bool
	InputTurn(ctx context.Context, id string) (unlock func(), err error)
	TakeModesInput(id string) func()
	DriveModes(id string) func()
	TuiSetMode(ctx context.Context, id, pane, mode string) (changed bool, err error)
	ModesOf(id string) (mode, effort string)
	PreservePlanThen(id, prevMode, newMode string)
	FollowResumeMode(id, mode string)
	QueuedModelInputReady(ctx context.Context, id, pane string, queued any) error
	OutsideStatus(id string) (status string, ok bool)
	SetTerminalEffort(ctx context.Context, id, pane, effort string, pending *bool, queued bool) error
	Belongs(id string) (handle any, label string)
	RuntimeSessionFields(id string) RuntimeSession
	OwnerOf(id string) any
	RuntimeSessionID(id string) bool
	RuntimeSupportsGuest(handle any) bool
	RuntimeSupportsInbox(handle any) bool
	ValidateGuestRuntimePolicy(isRoom bool, kind string, tools []string, cwd string) error
	GuestRuntimeKind(kind string) string
	RuntimeAssistantCwd(id string) string
	GuestEnv(handle any) any
	AssistantEnv(handle any, cwd, id string) any
	RuntimeAgent(handle any) string
	ApplyAgySessionParams(ctx context.Context, handle any, id, launcher string, params json.RawMessage) (json.RawMessage, error)
	BeginOrigin(handle any, token, origin, launcher, cwd, id string) any
	AbortOrigin(rec any)
	BeginGuest(handle any, token, kind string, tools []string, launcher, cwd, roomID, id string) any
	AbortGuest(rec any)
	AbortGuestIfUnattested(rec any) (attestedID string, ok bool)
	CloseUnattested(ctx context.Context, handle any, id string)
	CallSessionModes(ctx context.Context, handle any, params json.RawMessage) (permissionMode string, err error)
	IsAgyAutoUnavailable(err error) bool
	ClearPendingPlan(handle any, id string)
	InboxRuntimePolicy(cwd string) any
	GuestPolicy(kind string, tools []string, cwd string) any
	RandHex(n int) string
	RuntimeAwayError(ctx context.Context, label string) error
}

// UpdateModes is the port-driven body of the node's updateModesWithInput. It
// preserves the exact gate order, lock scope, call ordering and early returns;
// every effect, lock and projection is supplied by ports.
func UpdateModes(ctx context.Context, id, mode, effort string, pending, changed *bool, appliedKind *string, queued any, p UpdatePorts) error {
	markChanged := func() {
		if changed != nil {
			*changed = true
		}
	}
	if mode == "" && effort == "" {
		return nil
	}
	if err := p.AwaitStateLoaded(ctx); err != nil {
		return err
	}
	guest := p.GuestInfo(id)
	isGuest, isRoom := guest.IsGuest(), guest.IsRoom()
	guestKind, guestTools, guestCwd := guest.Kind(), guest.Tools(), guest.Cwd()
	if isGuest {
		if p.IsSubagentID(id) {
			return fmt.Errorf("guest subagent sessions do not support mode changes")
		}
		if err := p.GuestToolsRefusal(guestKind, guestTools, isRoom); err != nil {
			return err
		}
		if mode != "" && mode != "default" {
			return fmt.Errorf("guest sessions only support default permission mode")
		}
	}
	if !p.IsAssistantSession(id) && !isGuest {
		if err := p.SwitchingRefusal(id); err != nil { // a launcher switch, maybe on the last connection's Node
			return err
		}
		// A Codex thread on its app-server takes Codex's efforts, checked against its model (codex_effort.go).
		if branch, applied, err := p.TryCodexEffort(ctx, id, mode, effort); branch {
			if applied {
				markChanged()
			}
			return err
		}
	}
	if p.IsAssistantSession(id) || isGuest {
		if err := p.ValidAssistantSessionModes(ctx, id, mode, effort); err != nil {
			return err
		}
		isInbox := p.AssistantOrigin(id) == "inbox" && !isGuest
		if isInbox && mode == "plan" && p.ConversationAgent(id) == "traex" {
			return p.Refuse("modes_unsupported", "TRAE CLI Inbox does not support plan mode", rawJSON(refusalData{Delivered: "none"}))
		}
		if isInbox && (mode == "plan" || mode == "auto") && (p.RuntimeAssistant(id) || p.ConversationAgent(id) == "agy") {
			return fmt.Errorf("Antigravity Inbox does not support %s mode", mode)
		}
		proc := p.SessionProc(id)
		if proc != nil && p.ProcAlive(proc) && p.ProcAgent(proc) == "claude" {
			p.LockProcSettings(proc)
			defer p.UnlockProcSettings(proc)
			effortRestart := p.ProcEffortRestart(proc, effort) // an interactive process's effort (assistant_tui.go)
			prevMode := ""
			if mode == proto.ModePlan {
				prevMode, _ = p.ModesOf(id)
			}
			if effortRestart && !p.ProcNeedsRestart(proc, mode) {
				p.PreservePlanThen(id, prevMode, mode)
				p.NoteModes(id, mode, effort)
				p.PersistModesWithModelEffort(id, "", mode, effort, true)
				p.StopIdleForModeRestart(id, proc)
				p.NotifySessions()
				markChanged()
				return nil // an active one restarts with it at the next idle message
			}
			if p.ProcNeedsRestart(proc, mode) {
				// bypassPermissions requires a new process, as does any mode for interactive Claude Code. Record the
				// choice while holding the same lock as ordinary changes, so an older ACK cannot overwrite it.
				p.PreservePlanThen(id, prevMode, mode)
				p.NoteModes(id, mode, "")
				p.PersistModes(id, mode, "", true)
				tui := p.ProcTuiOnly(proc)
				stopped, replaced := p.StopIdleForModeRestart(id, proc)
				if stopped || replaced || tui {
					p.NoteModes(id, "", effort)
					p.PersistModesWithModelEffort(id, "", "", effort, false)
					p.NotifySessions()
					markChanged()
					return nil // an active or replaced process restarts with it at the next idle message
				}
				mode = "" // Keep the active turn; the next idle message restarts it in bypass mode.
			}
			p.PreservePlanThen(id, prevMode, mode)
			if err := p.ApplyAssistantModes(ctx, proc, mode, effort); err != nil {
				return err
			}
			markChanged()
			return nil
		}
		requestedMode := mode
		prevMode := ""
		if mode == proto.ModePlan {
			prevMode, _ = p.ModesOf(id)
		}
		autoDegraded := false
		if p.RuntimeAssistant(id) || (isGuest && (p.RuntimeSessionID(id) || p.OwnerOf(id) != nil)) {
			h, label := p.Belongs(id)
			if (isInbox || isGuest) && h == nil {
				st := p.RuntimeSessionFields(id)
				if label == "" {
					label = st.Launcher()
				}
				return p.RuntimeAwayError(ctx, label)
			}
			if h != nil {
				if isGuest && !p.RuntimeSupportsGuest(h) {
					return p.GuestAgentError()
				}
				if isInbox && !p.RuntimeSupportsInbox(h) {
					return p.RefuseI18n(ctx, "launcher_incompatible", "rpc-errors.inbox_launcher_unsupported",
						rawJSON(refusalData{Retryable: boolPtr(false), Reason: "inbox_launcher_unsupported"}))
				}
				st := p.RuntimeSessionFields(id)
				if isGuest {
					if err := p.ValidateGuestRuntimePolicy(isRoom, guestKind, guestTools, guestCwd); err != nil {
						return err
					}
					guestKind = p.GuestRuntimeKind(guestKind)
				}
				cwd := guestCwd
				if !isGuest {
					cwd = p.RuntimeAssistantCwd(id)
				}
				sendMode := mode
				if isGuest {
					sendMode = "default"
				}
				params := map[string]json.RawMessage{
					"session_id": rawJSON(id), "permission_mode": rawJSON(sendMode),
					"effort": rawJSON(effort), "assistant": rawJSON(true),
				}
				if isGuest {
					if env := p.GuestEnv(h); env != nil {
						params["env"] = rawJSON(env)
					}
				} else if env := p.AssistantEnv(h, cwd, id); env != nil {
					params["env"] = rawJSON(env)
				}
				if p.RuntimeAgent(h) == "agy" && p.IsDispatchReadonly(id) && mode != "" {
					return p.RefuseI18n(ctx, "modes_unsupported", "rpc-errors.session_modes_unavailable",
						rawJSON(refusalData{Delivered: "none", Reason: "session_modes_unavailable"}))
				}
				augmented, err := p.ApplyAgySessionParams(ctx, h, id, st.Launcher(), rawJSON(params))
				if err != nil {
					return err
				}
				var enriched map[string]json.RawMessage
				_ = json.Unmarshal(augmented, &enriched)
				maps.Copy(params, enriched)
				if isInbox {
					modeToken := p.RandHex(16)
					pendingOrigin := p.BeginOrigin(h, modeToken, "inbox", st.Launcher(), cwd, id)
					defer p.AbortOrigin(pendingOrigin)
					params["origin"] = rawJSON("inbox")
					params["origin_token"] = rawJSON(modeToken)
					params["inbox_policy"] = rawJSON(p.InboxRuntimePolicy(cwd))
				}
				var pendingGuest any
				if isGuest {
					modeGuestToken := p.RandHex(16)
					pendingGuest = p.BeginGuest(h, modeGuestToken, guestKind, guestTools, st.Launcher(), cwd, st.GuestRoom(), id)
					defer p.AbortGuest(pendingGuest)
					params["guest_policy"] = rawJSON(p.GuestPolicy(guestKind, slices.Clone(guestTools), cwd))
					params["guest_token"] = rawJSON(modeGuestToken)
				}
				if mode != "" {
					p.SetRuntimeModeAck(id, h, "") // a switch in flight confirms nothing until the runtime answers (#25843)
				}
				permMode, err := p.CallSessionModes(ctx, h, rawJSON(params))
				if err != nil && !isInbox && !isGuest && mode == "auto" && p.RuntimeAgent(h) == "agy" && p.IsAgyAutoUnavailable(err) {
					params["permission_mode"] = rawJSON("bypassPermissions")
					var retryErr error
					permMode, retryErr = p.CallSessionModes(ctx, h, rawJSON(params))
					err = retryErr
					if err == nil && permMode == "" {
						permMode = "bypassPermissions"
					}
				}
				if isGuest && err != nil {
					if attestedID, ok := p.AbortGuestIfUnattested(pendingGuest); ok && attestedID != "" {
						p.CloseUnattested(ctx, h, attestedID)
					}
					return err
				}
				if isInbox && err != nil {
					return err
				}
				if err == nil && isGuest && GuestModeEscalation(permMode) {
					p.RevokeGuest(id, guestKind)
					p.CloseUnattested(ctx, h, id)
					return errors.New("guest runtime session escalated permission mode")
				}
				if err == nil {
					mode, autoDegraded = ReconcileRuntimeMode(permMode, requestedMode, mode, isInbox, isGuest)
				}
				if err == nil && mode != "" {
					p.ClearPendingPlan(h, id)
					if !isGuest {
						p.SetRuntimeModeAck(id, h, mode) // what the runtime answered it applies (#25843)
					}
				}
			}
		}
		p.PreservePlanThen(id, prevMode, mode)
		p.NoteModes(id, mode, effort)
		p.PersistModesWithModelEffort(id, "", mode, effort, true)
		if autoDegraded {
			p.SetAutoDegraded(id, true)
		} else if requestedMode != "" {
			p.SetAutoDegraded(id, false)
		}
		if effort != "" && proc != nil && p.ProcAlive(proc) {
			p.SetProcModelEffort(proc, effort, false)
		}
		p.NotifySessions()
		markChanged()
		return nil
	}
	if err := p.ValidModes(mode, effort); err != nil {
		return err
	}
	if p.HasCodexPath(id) || p.HasTraexPath(id) { // not driven through an app-server: no way to set either
		return p.Refuse("modes_unsupported", "Codex / TRAE CLI 的会话不支持在手机上改权限模式和思考强度", rawJSON(refusalData{Delivered: "none"}))
	}
	if mode == "plan" && p.IsDispatchReadonly(id) {
		return p.RefuseI18n(ctx, "modes_unsupported", "rpc-errors.session_modes_unavailable",
			rawJSON(refusalData{Delivered: "none", Reason: "session_modes_unavailable"}))
	}
	if queued == nil && mode == "" && effort != "" {
		if handled, err := p.CcPluginSetSettings(ctx, id, "", effort); handled {
			if err != nil {
				return err
			}
			p.NoteModes(id, "", effort)
			p.NotifySessions()
			markChanged()
			return nil
		}
	}
	applied := false
	if mode != "" {
		// Allow All for a claude that has no bypass flag: no key reaches it, so it is restarted in it once its turn is
		// over (mode_restart.go, #6476). Any other pick drops such a restart that waits.
		if mode == "bypassPermissions" {
			canBypass, procKnown := p.CanBypassKnown(nil, id)
			if !canBypass {
				if restartErr := p.Restartable(ctx, id); restartErr == nil {
					if !procKnown {
						canBypass, _ = p.CanBypassKnown(ctx, id)
					}
					if !canBypass {
						if err := p.QueueModeRestart(ctx, id, mode); err != nil {
							if p.IsRestartProcessUnknown(err) {
								if pane, pErr := p.PaneFor(ctx, id); pErr == nil && p.PaneProcessStopped(ctx, id, pane) {
									if saved, changedAny, saveErr := p.SaveStopped(ctx, id, "", mode, effort); saveErr != nil {
										return saveErr
									} else if saved {
										if appliedKind != nil {
											*appliedKind = "resume"
										}
										if changedAny {
											markChanged()
										}
										return nil
									}
								}
							}
							return err
						}
						applied = true
						mode = ""
						if effort == "" {
							markChanged()
							return nil
						}
					}
				} else {
					var re *rpc.Error
					switch {
					case errors.As(restartErr, &re) && re.Code == proto.CodeModesOnComputer:
						return restartErr
					case errors.As(restartErr, &re) && re.Code == proto.CodeModesNotRunning:
						// Not running: fall through so stopped-session handling below can save for resume or refuse with modes_not_running.
					case procKnown:
						// We confirmed the running claude process has no bypass flag and cannot be restarted automatically;
						// do not press shift+tab blindly through the cycle.
						return p.Refuse(proto.CodeModesBypassUnavailable, "「全部放行」只能在新开 Agent 时选，运行中切不过去", rawJSON(refusalData{Delivered: "none"}))
					}
				}
			}
		} else if p.DropModeRestart(id, mode) {
			applied = true
		}
	}
	if effort != "" && queued == nil {
		unlock, err := p.InputTurn(ctx, id)
		if err != nil {
			if applied {
				return p.PartialErr(err)
			}
			return err
		}
		defer unlock()
	}
	if queued == nil {
		unlockModes := p.TakeModesInput(id)
		defer unlockModes()
	}
	pane, err := p.PaneFor(ctx, id)
	if err != nil {
		if !applied {
			if saved, changedAny, saveErr := p.SaveStopped(ctx, id, "", mode, effort); saveErr != nil {
				return saveErr
			} else if saved {
				if appliedKind != nil {
					*appliedKind = "resume"
				}
				if changedAny {
					markChanged()
				}
				return nil
			}
		}
		if applied {
			return p.PartialErr(p.NoPaneForModes(id))
		}
		return p.NoPaneForModes(id)
	}
	if !applied && p.PaneProcessStopped(ctx, id, pane) {
		if saved, changedAny, saveErr := p.SaveStopped(ctx, id, "", mode, effort); saveErr != nil {
			return saveErr
		} else if saved {
			if appliedKind != nil {
				*appliedKind = "resume"
			}
			if changedAny {
				markChanged()
			}
			return nil
		}
	}
	if mode != "" {
		prevMode := ""
		if mode == proto.ModePlan {
			prevMode, _ = p.ModesOf(id)
		}
		stopDriving := p.DriveModes(id)
		modeChanged, err := p.TuiSetMode(ctx, id, pane, mode)
		stopDriving()
		if err != nil {
			if applied || modeChanged {
				return p.PartialErr(err)
			}
			return err
		}
		p.PreservePlanThen(id, prevMode, mode)
		p.NoteModes(id, mode, "")
		p.FollowResumeMode(id, mode) // a herdr restore resumes it in the owner's pick (#18250)
		if modeChanged {
			applied = true
		}
	}
	if effort != "" {
		if queued != nil {
			if err := p.QueuedModelInputReady(ctx, id, pane, queued); err != nil {
				return err
			}
		}
		if status, ok := p.OutsideStatus(id); ok && (status == "busy" || status == "waiting") {
			err := p.Refuse("agent_busy", "Agent 正在工作，这一轮结束后再改思考强度", rawJSON(refusalData{Delivered: "none"}))
			if status == "waiting" { // a dialog holds it, not a turn (as a send to it is refused)
				err = p.Refuse("dialog_open", p.DialogMessage(), rawJSON(refusalData{Delivered: "none"}))
			}
			if applied {
				return p.PartialErr(err)
			}
			return err
		}
		if err := p.SetTerminalEffort(ctx, id, pane, effort, pending, queued != nil); err != nil {
			if applied {
				return p.PartialErr(err)
			}
			return err
		}
		applied = true
	}
	if applied {
		markChanged()
	}
	if queued == nil {
		p.NotifySessions()
	}
	return nil
}

// PlanWatchPort supplies the node operations planAfterTerminal needs while watching a terminal plan dialog.
type PlanWatchPort interface {
	PaneFor(ctx context.Context, id string) (string, error)
	ReadPane(ctx context.Context, pane string) (string, error)
	TuiSetMode(ctx context.Context, id, pane, mode string) (bool, error)
	NoteModes(id, mode, effort string)
	NotifySessions()
}

// WatchPlanAfterTerminal polls the TUI footer while a plan card is open: when the terminal decides the plan
// it calls decidedHere once and moves the session to want if the terminal picked another mode.
func WatchPlanAfterTerminal(watchDur, every, setDur time.Duration, id, shortID, want string, decidedHere func(), p PlanWatchPort) (stop func()) {
	ctx, cancel := context.WithTimeout(context.Background(), watchDur)
	go func() {
		defer cancel()
		t := time.NewTicker(every)
		defer t.Stop()
		told := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			pane, err := p.PaneFor(ctx, id)
			if err != nil {
				return
			}
			screenText, err := p.ReadPane(ctx, pane)
			if err != nil {
				return
			}
			cur := TuiMode(screenText)
			if cur == "" {
				continue
			}
			if !told && decidedHere != nil {
				told = true
				decidedHere()
			}
			switch {
			case cur == proto.ModePlan, want == "", cur == want:
				return
			default:
				sctx, done := context.WithTimeout(context.Background(), setDur)
				_, err := p.TuiSetMode(sctx, id, pane, want)
				done()
				if err != nil {
					log.Printf("plan %s: approved in the terminal in %s, could not move to %s: %v", shortID, cur, want, err)
					return
				}
				p.NoteModes(id, want, "")
				p.NotifySessions()
				log.Printf("plan %s: approved in the terminal in %s, moved to %s as its start said", shortID, cur, want)
				return
			}
		}
	}()
	return cancel
}
