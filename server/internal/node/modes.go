package node

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"os"
	"strings"
	"time"
)

const effortAuto = modelpool.EffortAuto

var effortLevels = append([]string{effortAuto}, proto.EffortLevels...)
var effortPickerLevels = proto.EffortLevels

const effortPickerDefault = modelpool.EffortPickerDefaultHint

var errEffortPickerNotOpen = errors.New("没打开思考强度的选择器（这个 Claude Code 版本可能不支持 /effort）")
var permissionModes = proto.PermissionModes
var processArgv = updateProcessArgv

func claudeCanBypass(pid int) bool {
	if pid <= 0 {
		return false
	}
	args, err := processArgv(pid)
	return err == nil && argsCanBypass(args)
}
func argsCanBypass(args []string) bool        { return modelpool.ArgsCanBypass(args) }
func argsPermissionMode(args []string) string { return modelpool.ArgsPermissionMode(args) }

type sessionModes struct {
	Mode, Effort     string
	ModeAt, EffortAt time.Time
	agyEffortModel   string
	ack              runtimeModeAck
	AutoDegraded     bool
	AutoDegradedSet  bool
	Codex            *codexPending
	App              *codexAppPick
	Model            *pendingModel
	Awaited          *awaitedModel
	Ultracode        *ultracodeState // independent, session-only workflow switch (ultracode.go)
}

func validModes(mode, effort string) error {
	if err := modelpool.ValidateModeEffort(mode, effort, permissionModes, effortLevels); err != nil {
		return refusal("bad_request", err.Error(), map[string]any{"delivered": "none"})
	}
	return nil
}
func validModesFor(launcher, mode, effort string) error {
	return modelpool.ValidateModesForAgent(launcherAgentType(launcher), mode, effort)
}
func (n *Node) validAssistantModes(ctx context.Context, launcher, mode, effort string) error {
	return modelpool.ValidateAssistantModes(ctx, launcher, mode, effort, assistantValidationPort{n})
}
func (n *Node) validAssistantSessionModes(ctx context.Context, id, mode, effort string) error {
	return modelpool.ValidateAssistantSessionModes(ctx, id, mode, effort, assistantValidationPort{n})
}

type assistantValidationPort struct{ n *Node }

func (p assistantValidationPort) ValidModes(mode, effort string) error {
	return validModes(mode, effort)
}
func (p assistantValidationPort) AssistantAgent(ctx context.Context, launcher string) (string, error) {
	return p.n.assistantAgent(ctx, launcher)
}
func (p assistantValidationPort) LauncherAgentType(name string) string {
	return launcherAgentType(name)
}
func (p assistantValidationPort) SessionProc(id string) (string, bool, bool) {
	p.n.mu.Lock()
	proc := p.n.processes.Session(id)
	p.n.mu.Unlock()
	if proc == nil {
		return "", false, false
	}
	return proc.agent, proc.alive(), true
}
func (p assistantValidationPort) StateLauncher(id string) string {
	if p.n.state == nil {
		return ""
	}
	if st, ok := p.n.state.get(id); ok {
		return st.Launcher
	}
	return ""
}
func (p assistantValidationPort) ConversationAgent(id string) string {
	return p.n.conversationAgent(id)
}
func (n *Node) setProcModelEffort(p *assistantProc, effort string, setProcEffort bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if setProcEffort {
		p.effort = effort
	}
	next := p.model
	next.Effort = effort
	if sameTurn(p.model, next) {
		p.mu.Unlock()
		return
	}
	p.model.Effort = effort
	launcher, model, hasFP := p.launcher, p.model, p.fingerprint != ""
	p.mu.Unlock()
	if hasFP && launcher != "" {
		fp := n.executionFingerprint(launcher, model)
		p.mu.Lock()
		if p.model.Effort == effort {
			p.fingerprint = fp
		}
		p.mu.Unlock()
	}
}
func modeFlags(mode, effort string) string { return modelpool.ModeFlags(mode, effort) }

func (n *Node) claudeGatewayDefaultMode(ctx context.Context, launcher, cwd, configDir string, managed proto.ManagedLauncher, managedHere bool) string {
	return modelpool.ClaudeGatewayDefaultMode(ctx, launcher, cwd, configDir, managed, managedHere, gatewayPort{n})
}

type gatewayPort struct{ n *Node }

func (g gatewayPort) Home() string { return g.n.home }
func (g gatewayPort) StartDirRaw() string {
	if dir := g.n.claudeStartDir.Load(); dir != nil {
		return *dir
	}
	return ""
}
func (g gatewayPort) KeptProbe(ctx context.Context, launcher string) (any, []string, string, bool) {
	p, err := g.n.keptProbe(ctx, launcher)
	if err != nil {
		return nil, nil, "", false
	}
	return p, p.Args, p.Env["CLAUDE_CONFIG_DIR"], true
}
func (g gatewayPort) ManagedBaseURL(managed proto.ManagedLauncher) string {
	return managedBaseURL(managed)
}
func (g gatewayPort) AnthropicEndpoint(endpoint string) bool { return anthropicEndpoint(endpoint) }
func (g gatewayPort) SettingsArg(args []string) string       { return settingsArg(args) }
func (g gatewayPort) ManagedConfigDir(managed proto.ManagedLauncher) string {
	return managedSettingsEnv(managed)["CLAUDE_CONFIG_DIR"]
}
func (g gatewayPort) LauncherEnvVars(raw string) [][2]string { return launcherEnvVars(raw) }
func (g gatewayPort) EffectiveEnv(probe any, ownSettings, configDir, cwd, home, key string) string {
	p, _ := probe.(Probe)
	return claudeEffectiveEnv(p, ownSettings, configDir, cwd, home, key)
}
func (g gatewayPort) Endpoint(probe any, ownSettings, configDir, cwd, home string) string {
	p, _ := probe.(Probe)
	endpoint, _ := claudeEndpoint(p, ownSettings, configDir, cwd, home)
	return endpoint
}
func (g gatewayPort) SettingsDefaultMode(args []string, cwd, configDir, home string) string {
	return claudeSettingsDefaultMode(args, cwd, configDir, home)
}
func (g gatewayPort) AgentType(launcher string) string { return launcherAgentType(launcher) }
func (g gatewayPort) Getenv(key string) string         { return os.Getenv(key) }
func (n *Node) setAutoDegraded(id string, degraded bool) {
	if id == "" {
		return
	}
	n.mu.Lock()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	m := n.modes[id]
	m.AutoDegraded, m.AutoDegradedSet = degraded, true
	n.modes[id] = m
	n.mu.Unlock()
	if n.state != nil {
		n.state.update(id, func(st *sessionState) bool {
			if st.AutoDegraded == degraded {
				return false
			}
			st.AutoDegraded = degraded
			return true
		})
	}
}
func (n *Node) autoDegradedOf(id string) bool {
	if id == "" {
		return false
	}
	n.mu.Lock()
	m, ok := n.modes[id]
	n.mu.Unlock()
	if ok && m.AutoDegradedSet {
		return m.AutoDegraded
	}
	if n.state != nil {
		if st, found := n.state.get(id); found {
			return st.AutoDegraded
		}
	}
	return false
}

type runtimeModeAck struct {
	mode string
	host *runtimeConn
}

func (n *Node) setRuntimeModeAck(id string, h *runtimeConn, mode string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	m := n.modes[id]
	m.ack = runtimeModeAck{}
	if mode != "" && h != nil {
		m.ack = runtimeModeAck{mode: mode, host: h}
	}
	n.modes[id] = m
}
func (n *Node) runtimeModeAckOf(id string) runtimeModeAck {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.modes[id].ack
}
func (n *Node) noteModes(id, mode, effort string) {
	now := time.Now()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	m := n.modes[id]
	if mode != "" {
		m.Mode, m.ModeAt = mode, now
	}
	if effort != "" {
		m.Effort, m.EffortAt = effort, now
	}
	n.modes[id] = m
}
func (n *Node) persistModes(id, mode, effort string, explicit ...bool) {
	n.persistModesIn(id, "", mode, effort, explicit...)
}
func (n *Node) persistModesIn(id, cwd, mode, effort string, explicit ...bool) {
	n.writeModes(id, cwd, mode, effort, len(explicit) > 0 && explicit[0], false)
}
func (n *Node) persistModesWithModelEffort(id, cwd, mode, effort string, explicit bool) {
	n.writeModes(id, cwd, mode, effort, explicit, true)
}
func (n *Node) writeModes(id, cwd, mode, effort string, explicit, modelEffort bool) {
	if n.state == nil || id == "" || (mode == "" && effort == "") {
		return
	}
	var prevMode string
	if mode == proto.ModePlan {
		prevMode, _ = n.modesOf(id)
	}
	if cwd == "" {
		if _, ok := n.state.get(id); !ok {
			cwd = n.sessionCwd(id)
		}
	}
	n.state.updateOrCreate(id, sessionState{Cwd: cwd}, func(st *sessionState) bool {
		patch := modelpool.PlanModesWrite(st.Cwd, st.AppMode, st.AppModeExplicit, st.AppEffort, st.ModelEffort, cwd, mode, effort, explicit, modelEffort)
		changed := patch.Changed()
		if patch.SetCwd() {
			st.Cwd = patch.Cwd()
		}
		if preserveOrClearPlanThen(st, prevMode, mode) {
			changed = true
		}
		if patch.SetAppMode() {
			st.AppMode = patch.AppMode()
		}
		if patch.SetExplicit() {
			st.AppModeExplicit = true
		}
		if patch.SetAppEffort() {
			st.AppEffort = patch.AppEffort()
		}
		if patch.SetModelEffort() {
			st.ModelEffort = patch.ModelEffort()
		}
		return changed
	})
}
func claudeResumeRecord(st sessionState) bool {
	return st.AppModeExplicit && ((st.Pane != "" && st.Launcher != "" && launcherAgentType(st.Launcher) == "claude") || (st.ExternalResume && st.Launcher == ""))
}
func (n *Node) currentModes(id string, m quickMeta) (mode, effort string) {
	return n.currentModesWithEffort(id, m, "", time.Time{})
}
func (n *Node) currentModesWithEffort(id string, m quickMeta, confirmed string, observedAt time.Time) (mode, effort string) {
	appMode, appEffort := "", ""
	resumeRecord, appModeAfterTranscript := false, false
	if n.state != nil {
		if st, ok := n.state.get(id); ok {
			appMode, appEffort = st.AppMode, st.AppEffort
			resumeRecord = claudeResumeRecord(st)
			appModeAfterTranscript = st.AppModeAt > 0 && time.Unix(0, st.AppModeAt).After(m.modeAt)
		}
	}
	var memoryMode, memoryEffort string
	var memoryModeAt, memoryEffortAt time.Time
	n.mu.Lock()
	if set, ok := n.modes[id]; ok {
		memoryMode, memoryEffort = set.Mode, set.Effort
		memoryModeAt, memoryEffortAt = set.ModeAt, set.EffortAt
	}
	n.mu.Unlock()
	return modelpool.MergeModes(modelpool.NewModeMerge(
		m.mode, m.effort, m.sandbox, m.modeAt, m.effortAt, n.isAssistantSession(id),
		appMode, appEffort, resumeRecord, appModeAfterTranscript,
		memoryMode, memoryEffort, memoryModeAt, memoryEffortAt,
		confirmed, observedAt, n.isDispatchReadonly(id),
	))
}
func (n *Node) modesOf(id string) (mode, effort string) {
	var m quickMeta
	if p := n.transcriptPath(id); p != "" {
		if st, err := os.Stat(p); err == nil {
			m = n.meta(p, st)
		}
	}
	n.mu.Lock()
	a := n.agents[id]
	n.mu.Unlock()
	if a.Agent == "claude" && a.PaneID != "" {
		_, confirmed := n.switches().terminalEfforts(id)
		if confirmed.pane == a.PaneID {
			return n.currentModesWithEffort(id, m, confirmed.value, confirmed.at)
		}
		return n.currentModes(id, m)
	}
	if observed, pid := n.ccPlugins.observedEffort(id); pid != 0 {
		if c, ok := n.outsideClaude(id); ok && c.pid == pid && n.outsideSource(c) == proto.SourceClaudeDesktop {
			return n.currentModesWithEffort(id, m, observed.Level, time.UnixMilli(observed.AtMS))
		}
	}
	return n.currentModes(id, m)
}
func (n *Node) setModes(ctx context.Context, id, mode, effort string) error {
	return n.updateModes(ctx, id, mode, effort, nil, nil, nil)
}
func (n *Node) updateModes(ctx context.Context, id, mode, effort string, pending, changed *bool, appliedKind *string) error {
	return n.updateModesWithInput(ctx, id, mode, effort, pending, changed, appliedKind, nil)
}
func (n *Node) updateModesWithInput(ctx context.Context, id, mode, effort string, pending, changed *bool, appliedKind *string, queued *queuedModel) error {
	var q any
	if queued != nil {
		q = queued
	}
	return modelpool.UpdateModes(ctx, id, mode, effort, pending, changed, appliedKind, q, updateDeps{n})
}

type updateDeps struct{ n *Node }

func (d updateDeps) AwaitStateLoaded(ctx context.Context) error { return d.n.awaitStateLoaded(ctx) }
func (d updateDeps) GuestInfo(id string) modelpool.GuestInfo {
	g, room, kind, tools, cwd := d.n.guestSessionInfo(id, "")
	return modelpool.NewGuestInfo(g, room, kind, tools, cwd)
}
func (d updateDeps) IsSubagentID(id string) bool { return strings.Contains(id, subagentSep) }
func (d updateDeps) GuestToolsRefusal(kind string, tools []string, isRoom bool) error {
	if checkGuestToolsForKind(kind, tools) == nil {
		return nil
	}
	if isRoom {
		return errRoomRecord
	}
	return errGuestAgent
}
func (d updateDeps) IsAssistantSession(id string) bool { return d.n.isAssistantSession(id) }
func (d updateDeps) SwitchingRefusal(id string) error  { return d.n.switchingRefusal(id) }
func (d updateDeps) TryCodexEffort(ctx context.Context, id, mode, effort string) (bool, bool, error) {
	c, t, ok := d.n.codexEffortThread(id)
	if !ok {
		return false, false, nil
	}
	if mode != "" {
		return true, false, refusal(proto.CodeModesUnsupported, "Codex 的会话在手机上只能改思考强度和模型，权限模式要在电脑上改", map[string]any{"delivered": "none"})
	}
	if effort == "" {
		return true, false, nil
	}
	if err := d.n.setCodexEffort(ctx, id, c, t, effort); err != nil {
		return true, false, err
	}
	return true, true, nil
}
func (d updateDeps) ValidAssistantSessionModes(ctx context.Context, id, mode, effort string) error {
	return d.n.validAssistantSessionModes(ctx, id, mode, effort)
}
func (d updateDeps) AssistantOrigin(id string) string     { return d.n.assistantOrigin(id) }
func (d updateDeps) ConversationAgent(id string) string   { return d.n.conversationAgent(id) }
func (d updateDeps) RuntimeAssistant(id string) bool      { return d.n.runtimeAssistant(id) }
func (d updateDeps) IsDispatchReadonly(id string) bool    { return d.n.isDispatchReadonly(id) }
func (d updateDeps) ValidModes(mode, effort string) error { return validModes(mode, effort) }
func (d updateDeps) HasCodexPath(id string) bool          { return d.n.codexPath(id) != "" }
func (d updateDeps) HasTraexPath(id string) bool          { return d.n.traexPath(id) != "" }
func (d updateDeps) Refuse(code, message string, data json.RawMessage) error {
	return refusal(code, message, rawMap(data))
}
func (d updateDeps) RefuseI18n(ctx context.Context, code, key string, data json.RawMessage) error {
	return refusal(code, i18n.T(i18n.From(ctx), key), rawMap(data))
}
func (d updateDeps) PartialErr(err error) error        { return partialModesErr(err) }
func (d updateDeps) NoPaneForModes(id string) error    { return d.n.noPaneForModes(id) }
func (d updateDeps) DialogMessage() string             { return dialogMessage }
func (d updateDeps) GuestAgentError() error            { return errGuestAgent }
func (d updateDeps) NoteModes(id, mode, effort string) { d.n.noteModes(id, mode, effort) }
func (d updateDeps) PersistModes(id, mode, effort string, explicit bool) {
	d.n.persistModes(id, mode, effort, explicit)
}
func (d updateDeps) PersistModesWithModelEffort(id, cwd, mode, effort string, explicit bool) {
	d.n.persistModesWithModelEffort(id, cwd, mode, effort, explicit)
}
func (d updateDeps) NotifySessions()                          { d.n.notifySessions() }
func (d updateDeps) SetAutoDegraded(id string, degraded bool) { d.n.setAutoDegraded(id, degraded) }
func (d updateDeps) SetRuntimeModeAck(id string, h any, mode string) {
	d.n.setRuntimeModeAck(id, h.(*runtimeConn), mode)
}
func (d updateDeps) SetProcModelEffort(proc any, effort string, set bool) {
	d.n.setProcModelEffort(proc.(*assistantProc), effort, set)
}
func (d updateDeps) RevokeGuest(id, kind string) { d.n.state.revokeGuest(id, kind) }
func (d updateDeps) SessionProc(id string) any {
	d.n.mu.Lock()
	p := d.n.processes.Session(id)
	d.n.mu.Unlock()
	if p == nil {
		return nil
	}
	return p
}
func (d updateDeps) ProcAlive(proc any) bool     { return proc.(*assistantProc).alive() }
func (d updateDeps) ProcAgent(proc any) string   { return proc.(*assistantProc).agent }
func (d updateDeps) LockProcSettings(proc any)   { proc.(*assistantProc).settingsMu.Lock() }
func (d updateDeps) UnlockProcSettings(proc any) { proc.(*assistantProc).settingsMu.Unlock() }
func (d updateDeps) ProcEffortRestart(proc any, effort string) bool {
	p := proc.(*assistantProc)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.effortNeedsRestartLocked(effort)
}
func (d updateDeps) ProcNeedsRestart(proc any, mode string) bool {
	return proc.(*assistantProc).needsRestartFor(mode)
}
func (d updateDeps) ProcTuiOnly(proc any) bool {
	p := proc.(*assistantProc)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tui && p.tuiNote == ""
}
func (d updateDeps) StopIdleForModeRestart(id string, proc any) (bool, bool) {
	return d.n.stopIdleForModeRestart(id, proc.(*assistantProc))
}
func (d updateDeps) ApplyAssistantModes(ctx context.Context, proc any, mode, effort string) error {
	return d.n.applyAssistantModes(ctx, proc.(*assistantProc), mode, effort)
}
func (d updateDeps) CcPluginSetSettings(ctx context.Context, id, model, effort string) (bool, error) {
	return d.n.ccPluginSetSettings(ctx, id, model, effort)
}
func (d updateDeps) CanBypassKnown(ctx context.Context, id string) (bool, bool) {
	return d.n.canBypassKnown(ctx, id)
}
func (d updateDeps) Restartable(ctx context.Context, id string) error {
	return d.n.restartable(ctx, id)
}
func (d updateDeps) QueueModeRestart(ctx context.Context, id, mode string) error {
	return d.n.queueModeRestart(ctx, id, mode)
}
func (d updateDeps) IsRestartProcessUnknown(err error) bool {
	return errors.Is(err, errRestartProcessUnknown)
}
func (d updateDeps) PaneFor(ctx context.Context, id string) (string, error) {
	return d.n.paneFor(ctx, id)
}
func (d updateDeps) PaneProcessStopped(ctx context.Context, id, pane string) bool {
	return d.n.paneProcessStopped(ctx, id, pane)
}
func (d updateDeps) SaveStopped(ctx context.Context, id, model, mode, effort string) (bool, bool, error) {
	return d.n.saveStoppedClaudeSettings(ctx, id, model, mode, effort)
}
func (d updateDeps) DropModeRestart(id, mode string) bool { return d.n.dropModeRestart(id, mode) }
func (d updateDeps) InputTurn(ctx context.Context, id string) (func(), error) {
	return d.n.inputTurn(ctx, id)
}
func (d updateDeps) TakeModesInput(id string) func() { return d.n.switches().modesInput.Take(id) }
func (d updateDeps) DriveModes(id string) func()     { return d.n.driveModes(id) }
func (d updateDeps) TuiSetMode(ctx context.Context, id, pane, mode string) (bool, error) {
	return d.n.tuiSetMode(ctx, id, pane, mode)
}
func (d updateDeps) ModesOf(id string) (string, string) { return d.n.modesOf(id) }
func (d updateDeps) PreservePlanThen(id, prevMode, newMode string) {
	d.n.preserveSessionPlanThen(id, prevMode, newMode)
}
func (d updateDeps) FollowResumeMode(id, mode string) { d.n.followClaudeResumeMode(id, mode, true) }
func (d updateDeps) QueuedModelInputReady(ctx context.Context, id, pane string, queued any) error {
	_, err := d.n.queuedModelInputReady(ctx, id, pane, queued.(*queuedModel))
	return err
}
func (d updateDeps) OutsideStatus(id string) (string, bool) {
	c, ok := d.n.outsideClaude(id)
	return c.Status, ok
}
func (d updateDeps) SetTerminalEffort(ctx context.Context, id, pane, effort string, pending *bool, queued bool) error {
	return d.n.setTerminalEffort(ctx, id, pane, effort, pending, queued)
}
func (d updateDeps) Belongs(id string) (any, string) {
	h, label, _ := d.n.runtimes.belongs(id)
	if h == nil {
		return nil, label
	}
	return h, label
}
func (d updateDeps) RuntimeSessionFields(id string) modelpool.RuntimeSession {
	var st sessionState
	if d.n.state != nil {
		st, _ = d.n.state.get(id)
	}
	return modelpool.NewRuntimeSession(st.Launcher, st.GuestRoomID)
}
func (d updateDeps) OwnerOf(id string) any {
	h := d.n.runtimes.ownerOf(id)
	if h == nil {
		return nil
	}
	return h
}
func (d updateDeps) RuntimeSessionID(id string) bool { return runtimeSessionID(id) }
func (d updateDeps) RuntimeSupportsGuest(h any) bool {
	return d.n.runtimeSupportsGuest(h.(*runtimeConn))
}
func (d updateDeps) RuntimeSupportsInbox(h any) bool {
	return d.n.runtimeSupportsInbox(h.(*runtimeConn))
}
func (d updateDeps) ValidateGuestRuntimePolicy(isRoom bool, kind string, tools []string, cwd string) error {
	return d.n.validateGuestRuntimePolicy(isRoom, kind, tools, cwd)
}
func (d updateDeps) GuestRuntimeKind(kind string) string { return guestRuntimeKind(kind) }
func (d updateDeps) RuntimeAssistantCwd(id string) string {
	var st sessionState
	if d.n.state != nil {
		st, _ = d.n.state.get(id)
	}
	return d.n.runtimeAssistantCwd(id, "", st)
}
func (d updateDeps) GuestEnv(h any) any {
	env := d.n.guestEnvForRuntime(h.(*runtimeConn))
	if env == nil {
		return nil
	}
	return env
}
func (d updateDeps) AssistantEnv(h any, cwd, id string) any {
	env := d.n.assistantEnvForRuntime(h.(*runtimeConn), cwd, id)
	if env == nil {
		return nil
	}
	return env
}
func (d updateDeps) RuntimeAgent(h any) string { return h.(*runtimeConn).agent() }
func (d updateDeps) ApplyAgySessionParams(ctx context.Context, h any, id, launcher string, params json.RawMessage) (json.RawMessage, error) {
	data := rawMap(params)
	if err := d.n.applyAgySessionParams(ctx, h.(*runtimeConn), id, launcher, data, false, true); err != nil {
		return nil, err
	}
	b, err := json.Marshal(data)
	return b, err
}
func (d updateDeps) BeginOrigin(h any, token, origin, launcher, cwd, id string) any {
	return d.n.runtimes.beginOriginStart(h.(*runtimeConn), token, origin, launcher, cwd, id)
}
func (d updateDeps) AbortOrigin(rec any) { d.n.runtimes.abortOriginStart(rec.(*pendingOriginStart)) }
func (d updateDeps) BeginGuest(h any, token, kind string, tools []string, launcher, cwd, roomID, id string) any {
	return d.n.runtimes.beginGuestStart(h.(*runtimeConn), token, kind, tools, launcher, cwd, roomID, id)
}
func (d updateDeps) AbortGuest(rec any) { d.n.runtimes.abortGuestStart(rec.(*pendingGuestStart)) }
func (d updateDeps) AbortGuestIfUnattested(rec any) (string, bool) {
	return d.n.runtimes.abortGuestStartIfUnattested(rec.(*pendingGuestStart))
}
func (d updateDeps) CloseUnattested(ctx context.Context, h any, id string) {
	d.n.closeUnattestedRuntimeSession(ctx, h.(*runtimeConn), id)
}
func (d updateDeps) CallSessionModes(ctx context.Context, h any, params json.RawMessage) (string, error) {
	rc := h.(*runtimeConn)
	cctx, cancel := context.WithTimeout(ctx, runtimeSendCallTimeout(rc))
	defer cancel()
	var res struct {
		PermissionMode string `json:"permission_mode"`
	}
	err := rc.peer.Call(cctx, "session.modes", params, &res)
	return res.PermissionMode, err
}
func (d updateDeps) IsAgyAutoUnavailable(err error) bool {
	return runtimeextras.IsAgyAutoModeUnavailableErr(err)
}
func (d updateDeps) ClearPendingPlan(h any, id string) { h.(*runtimeConn).clearPendingPlanMode(id) }
func (d updateDeps) InboxRuntimePolicy(cwd string) any { return d.n.inboxRuntimePolicy(cwd) }
func (d updateDeps) GuestPolicy(kind string, tools []string, cwd string) any {
	return guestRuntimePolicy{
		Kind:              kind,
		Tools:             tools,
		Cwd:               cwd,
		StripBuiltinTools: true,
		IsolateOwnerSetup: true,
	}
}
func (d updateDeps) RandHex(n int) string { return randHex(n) }
func (d updateDeps) RuntimeAwayError(ctx context.Context, label string) error {
	return d.n.runtimeAway(ctx, label)
}
func (n *Node) stoppedClaudeLauncherOK(launcher string) bool {
	if launcher == "" {
		return true
	}
	if isDesktopLauncher(launcher) {
		return false
	}
	if h, _ := n.startRuntime(launcher); h != nil {
		return false
	}
	if l, ok := n.managedLauncher(launcher); ok {
		a := l.AgentType()
		return a == "" || a == "claude"
	}
	return launcherAgentType(launcher) == "claude"
}
func (n *Node) saveStoppedClaudeSettings(ctx context.Context, id, model, mode, effort string) (saved, changed bool, err error) {
	return modelpool.SaveStoppedSettings(ctx, stoppedSettingsPort{n}, id, model, mode, effort)
}
func applyStoppedSettingsPatch(v *sessionState, patch modelpool.StoppedSettingsPatch) {
	if patch.SetMode() {
		preserveOrClearPlanThen(v, patch.PrevMode(), patch.Mode())
		v.AppMode, v.AppModeExplicit, v.AppModeAt = patch.Mode(), true, patch.ModeAt()
	}
	if patch.SetEffort() {
		v.AppEffort, v.ModelEffort = patch.Effort(), patch.Effort()
	}
	if patch.SetModel() {
		v.Model, v.ModelFingerprint = patch.Model(), ""
	}
}

type stoppedSettingsPort struct{ n *Node }

func (p stoppedSettingsPort) ValidID(id string) bool            { return validID(id) }
func (p stoppedSettingsPort) IsAssistantSession(id string) bool { return p.n.isAssistantSession(id) }
func (p stoppedSettingsPort) IsRuntimeAssistant(id string) bool { return p.n.runtimeAssistant(id) }
func (p stoppedSettingsPort) IsGuest(id string) bool {
	g, _, _, _, _ := p.n.guestSessionInfo(id, "")
	return g
}
func (p stoppedSettingsPort) OutsideClaude(id string) bool {
	_, outside := p.n.outsideClaude(id)
	return outside
}
func (p stoppedSettingsPort) ExternalCodex(id string) bool { return p.n.externalCodex(id) }
func (p stoppedSettingsPort) HasCodexPath(id string) bool  { return p.n.codexPath(id) != "" }
func (p stoppedSettingsPort) HasTraexPath(id string) bool  { return p.n.traexPath(id) != "" }
func (p stoppedSettingsPort) RuntimeBelongsOrKnown(id string) bool {
	h, _, known := p.n.runtimes.belongs(id)
	return h != nil || known
}
func (p stoppedSettingsPort) SwitchingRefusal(id string) error { return p.n.switchingRefusal(id) }
func (p stoppedSettingsPort) StateAvailable() bool             { return p.n.state != nil }
func (p stoppedSettingsPort) AwaitStateLoaded(ctx context.Context) error {
	return p.n.awaitStateLoaded(ctx)
}
func (p stoppedSettingsPort) StateGet(id string) (modelpool.StoppedState, bool) {
	st, ok := p.n.state.get(id)
	return modelpool.NewStoppedState(st.Launcher, st.Model), ok
}
func (p stoppedSettingsPort) StoppedLauncherOK(launcher string) bool {
	return p.n.stoppedClaudeLauncherOK(launcher)
}
func (p stoppedSettingsPort) TranscriptPath(id string) string { return p.n.transcriptPath(id) }
func (p stoppedSettingsPort) TranscriptCwd(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return p.n.meta(path, fi).cwd
}
func (p stoppedSettingsPort) SessionCwd(id string) string { return p.n.sessionCwd(id) }
func (p stoppedSettingsPort) ValidateModes(mode, effort string) error {
	return validModes(mode, effort)
}
func (p stoppedSettingsPort) ModelCommand(model string) error {
	_, err := modelCommand(model)
	return err
}
func (p stoppedSettingsPort) IsDefaultAlias(model string) bool { return isDefaultAlias(model) }
func (p stoppedSettingsPort) ResolveModel(ctx context.Context, launcher, model string) (string, error) {
	return p.n.resolveClaudeModelArg(ctx, launcher, model)
}
func (p stoppedSettingsPort) ModesOf(id string) (string, string) { return p.n.modesOf(id) }
func (p stoppedSettingsPort) PickedModel(id string) string       { return p.n.pickedModel(id) }
func (p stoppedSettingsPort) NowNano() int64                     { return time.Now().UnixNano() }
func (p stoppedSettingsPort) UpdateExisting(id string, patch modelpool.StoppedSettingsPatch) bool {
	return p.n.state.update(id, func(v *sessionState) bool { applyStoppedSettingsPatch(v, patch); return true })
}
func (p stoppedSettingsPort) CreateExternal(id, cwd string, patch modelpool.StoppedSettingsPatch) {
	p.n.state.updateOrCreate(id, sessionState{Cwd: cwd, ExternalResume: true},
		func(v *sessionState) bool { applyStoppedSettingsPatch(v, patch); return true })
}
func (p stoppedSettingsPort) SetRestartCleared(id string) {
	p.n.switches().setRestart(id, "", time.Time{}, 0, "")
}
func (p stoppedSettingsPort) NoteModes(id, mode, effort string) { p.n.noteModes(id, mode, effort) }
func (p stoppedSettingsPort) ClearMemoryModel(id string) {
	p.n.mu.Lock()
	if m, ok := p.n.modes[id]; ok {
		m.Model, m.Awaited = nil, nil
		p.n.modes[id] = m
	}
	p.n.mu.Unlock()
}
func (p stoppedSettingsPort) NoteModel(id, model string) {
	p.n.noteModel(id, model, p.n.transcriptModel(id))
}
func (p stoppedSettingsPort) FollowResumeMode(id, mode string) {
	p.n.followClaudeResumeMode(id, mode, true)
}
func (p stoppedSettingsPort) ForgetOfflineScan()              { forgetOfflineScan() }
func (p stoppedSettingsPort) NotifySessions()                 { p.n.notifySessions() }
func (p stoppedSettingsPort) Logf(format string, args ...any) { p.n.logf(format, args...) }
func partialModesErr(err error) error {
	return modelpool.PartialModesErr(err, deliveredUnknown, notDelivered)
}
func (n *Node) noPaneForModes(id string) error {
	if _, outside := n.outsideClaude(id); outside {
		return refusal(proto.CodeModesOnComputer, i18n.T(i18n.Default, "rpc-errors.modes_on_computer"), nil)
	}
	return refusal(proto.CodeModesNotRunning, i18n.T(i18n.Default, "rpc-errors.modes_not_running"), nil)
}
func tuiComposerVisible(screen string) bool { return modelpool.TuiComposerVisible(screen) }
func tuiPromptingScreen(text string) bool   { return modelpool.TuiPromptingScreen(text) }
func tuiMode(screen string) string          { return modelpool.TuiMode(screen) }
func (n *Node) tuiSetMode(ctx context.Context, id, pane, mode string) (bool, error) {
	return modelpool.DriveTuiMode(ctx, modesPaneDriver{n}, id, pane, mode)
}
func tuiPromptEmpty(screen string) bool          { return modelpool.TuiPromptEmpty(screen) }
func promptTextEmpty(text string) bool           { return modelpool.PromptTextEmpty(text) }
func tuiPromptText(screen string) (string, bool) { return modelpool.TuiPromptText(screen) }

type boxState struct {
	text           string // the box's text as shown ("" for none)
	draft          bool   // nothing may be typed into the box: its text is typed, or may be
	seen           bool   // the box was found on a read with colors (nothing hides it)
	plain, unclear bool
}

func (n *Node) claudeBox(ctx context.Context, pane string, probe bool) (boxState, error) {
	if !n.plainScreen(pane) {
		if s, err := n.readPaneANSI(ctx, pane, "visible", 60); err == nil {
			if in := screen.ClaudeInput(s); in.Box {
				return boxState{text: in.Text, draft: in.Draft, seen: true}, nil
			}
		}
	}
	plain, err := n.readPane(ctx, pane, "visible", 60)
	if err != nil {
		return boxState{}, err
	}
	text, _ := tuiPromptText(plain)
	if tuiPromptEmpty(plain) {
		return boxState{text: text}, nil
	}
	if !probe {
		return boxState{text: text, draft: true, plain: true}, nil
	}
	b, _ := n.probedBox(ctx, pane, text)
	return b, nil
}
func (n *Node) probedBox(ctx context.Context, pane, text string) (boxState, error) {
	switch v, probed, err := n.probeClaudeBox(ctx, pane, text); {
	case !probed:
		return boxState{text: text, draft: true, plain: true}, nil
	case err != nil:
		return boxState{text: text, draft: true, unclear: true}, err
	case v == boxSuggestion():
		return boxState{text: text}, nil
	case v == boxDraft():
		return boxState{text: text, draft: true}, nil
	}
	return boxState{text: text, draft: true, unclear: true}, nil
}
func inputDraftRefusal(what string, b boxState) error {
	if b.unclear {
		return unclearBoxRefusal(b.text)
	}
	key := modelpool.InputDraftRefusalKey(what, b.plain)
	text := clipDraft(b.text)
	return refusal(screen.InputDraft, i18n.T(i18n.Default, key, i18n.Args{"draft": text}), map[string]any{"draft": text})
}
func unclearBoxRefusal(text string) error {
	text = clipDraft(text)
	return refusal(screen.InputDraft, i18n.T(i18n.Default, "rpc-errors.input_box_unclear", i18n.Args{"draft": text}),
		map[string]any{"draft": text})
}
func clipDraft(text string) string { return modelpool.ClipDraft(text) }
func (n *Node) tuiSetEffort(ctx context.Context, pane, effort string) error {
	err := modelpool.DriveEffort(ctx, modesPaneDriver{n}, pane, effort)
	switch {
	case errors.Is(err, modelpool.ErrEffortPickerNotOpen):
		return errEffortPickerNotOpen
	case errors.Is(err, modelpool.ErrEffortPickerStuck):
		return errEffortPickerStuck
	default:
		return err
	}
}

type modesPaneDriver struct{ n *Node }

func (d modesPaneDriver) ReadPane(ctx context.Context, pane string) (string, error) {
	return d.n.readPane(ctx, pane, "visible", 60)
}
func (d modesPaneDriver) SendKeys(ctx context.Context, pane string, keys ...string) error {
	return d.n.sendKeys(ctx, pane, keys...)
}
func (d modesPaneDriver) SendText(ctx context.Context, pane, text string) error {
	return d.n.sendText(ctx, pane, text)
}
func (d modesPaneDriver) HostPrompt(ctx context.Context, pane, text string) error {
	return d.n.hostPrompt(ctx, pane, text)
}
func (d modesPaneDriver) CanTypeText(pane string) bool { return d.n.canTypeText(pane) }
func (d modesPaneDriver) StrayPicker(ctx context.Context, pane string) (bool, error) {
	return d.n.strayEffortPicker(ctx, pane)
}
func (d modesPaneDriver) ClosePicker(ctx context.Context, pane string) error {
	return d.n.closeEffortPicker(ctx, pane)
}
func (d modesPaneDriver) ReadBox(ctx context.Context, pane string) (modelpool.Box, error) {
	b, err := d.n.claudeBox(ctx, pane, true)
	return modelpool.NewBox(b.text, b.draft, b.seen, b.plain, b.unclear), err
}
func (d modesPaneDriver) DraftRefusal(b modelpool.Box) error {
	return inputDraftRefusal("effort", boxState{text: b.Text(), draft: b.Draft(), seen: b.Seen(), plain: b.Plain(), unclear: b.Unclear()})
}
func (d modesPaneDriver) Wait(dur time.Duration) { time.Sleep(dur) }
func (d modesPaneDriver) PaneGone(err error) bool {
	return herdr.IsPaneNotFound(err) || errors.Is(err, errTerminalFinished) || errors.Is(err, host.ErrNotRunning)
}
func (d modesPaneDriver) DeliveryRefusal(err error) error { return deliveryRefusal(err) }
func (d modesPaneDriver) NoPaneForModes(id string) error  { return d.n.noPaneForModes(id) }
func (d modesPaneDriver) Refuse(code, message string, data json.RawMessage) error {
	return refusal(code, message, rawMap(data))
}
func (d modesPaneDriver) Logf(format string, args ...any) { d.n.logf(format, args...) }

var effortSliderTitle = lazyre.New(`(?m)^[\t ]*Effort[\t ]*\r?$`)

func effortOutcome(screen, effort string) error { return modelpool.EffortOutcome(screen, effort) }
func (n *Node) syncAssistantModes(ctx context.Context, p *assistantProc) error {
	return modelpool.SyncAssistantModes(ctx, p, assistantModesPort{p.ownerOr(n)})
}
func (n *Node) stopIdleForModeRestart(id string, p *assistantProc) (stopped, replaced bool) {
	unlock, ok := n.assistantExec().Life().TryTake(id)
	if !ok {
		n.mu.Lock()
		replaced = n.processes.Session(id) != p
		n.mu.Unlock()
		return false, replaced
	}
	defer unlock()
	if n.stopIdleAssistant(id, p) {
		n.forgetCacheWarm(id)
		return true, false
	}
	n.mu.Lock()
	replaced = n.processes.Session(id) != p
	n.mu.Unlock()
	return false, replaced
}
func (n *Node) applyAssistantModes(ctx context.Context, p *assistantProc, mode, effort string) error {
	defer func() { p.ownerOr(n).notifySessions() }()
	return n.setAssistantModes(ctx, p, mode, effort, true)
}
func (n *Node) setAssistantModes(ctx context.Context, p *assistantProc, mode, effort string, explicit ...bool) error {
	exp := len(explicit) > 0 && explicit[0]
	return modelpool.SetAssistantModes(ctx, p, mode, effort, exp, assistantModesPort{n})
}

type assistantModesPort struct{ n *Node }

func (a assistantModesPort) proc(proc any) *assistantProc { return proc.(*assistantProc) }
func (a assistantModesPort) owner(proc any) *Node         { return a.proc(proc).ownerOr(a.n) }
func (a assistantModesPort) ProcAppServer(proc any) bool  { return a.proc(proc).cx != nil }
func (a assistantModesPort) LockSettings(proc any)        { a.proc(proc).settingsMu.Lock() }
func (a assistantModesPort) UnlockSettings(proc any)      { a.proc(proc).settingsMu.Unlock() }
func (a assistantModesPort) ModesOf(proc any) (string, string) {
	p := a.proc(proc)
	return a.owner(proc).modesOf(p.id)
}
func (a assistantModesPort) IsGuest(proc any) bool {
	p := a.proc(proc)
	isGuest, _, _, _, _ := a.owner(proc).guestSessionInfo(p.id, p.cwd)
	return isGuest
}
func (a assistantModesPort) ProcMode(proc any) string {
	p := a.proc(proc)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mode
}
func (a assistantModesPort) ProcEffort(proc any) string {
	p := a.proc(proc)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.effort
}
func (a assistantModesPort) MemoryEffortAuto(proc any) bool {
	p := a.proc(proc)
	n := a.owner(proc)
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.modes[p.id].Effort == effortAuto
}
func (a assistantModesPort) ProcEffortResolution(proc any) (bool, string, string, string) {
	p := a.proc(proc)
	p.mu.Lock()
	defer p.mu.Unlock()
	var execSpecEffort string
	if p.model.Exec != nil {
		execSpecEffort = p.model.Exec.Spec.Effort
	}
	return p.model.UseEffort, p.model.Effort, p.effort, execSpecEffort
}
func (a assistantModesPort) ProcField(proc any, field, want string) (string, bool) {
	p := a.proc(proc)
	p.mu.Lock()
	defer p.mu.Unlock()
	if field == "effort" {
		return p.effort, p.effortNeedsRestartLocked(want)
	}
	return p.mode, p.needsRestartForLocked(want)
}
func (a assistantModesPort) ProcControl(ctx context.Context, proc any, req json.RawMessage) error {
	return a.proc(proc).control(ctx, rawMap(req))
}
func (a assistantModesPort) RecordAssistantMode(proc any, field, value string, explicit bool) {
	a.n.recordAssistantMode(a.proc(proc), field, value, explicit)
}
func (a assistantModesPort) GuestAgentError() error { return errGuestAgent }
func (a assistantModesPort) ControlTimeout(err error) (string, time.Duration, bool) {
	var timeout *assistantControlTimeoutError
	if errors.As(err, &timeout) {
		return timeout.stage, timeout.wait, true
	}
	return "", 0, false
}
func (a assistantModesPort) ShortID(proc any) string { return short(a.proc(proc).id) }
func (a assistantModesPort) ProcBornAgeMS(proc any) int64 {
	return time.Since(a.proc(proc).born).Milliseconds()
}
func (a assistantModesPort) Logf(format string, args ...any) { a.n.logf(format, args...) }
func (a assistantModesPort) MarkStopReason(proc any, reason string) {
	p := a.proc(proc)
	p.mu.Lock()
	p.stopReason = reason
	p.mu.Unlock()
}
func (a assistantModesPort) StopProc(proc any) { a.proc(proc).stop() }
func (a assistantModesPort) UnconfirmedError(err error) error {
	message := i18n.T(i18n.Default, "node-assistant-start.stopped_by_node", i18n.Args{"reason": err.Error()})
	return &assistantControlUnconfirmed{error: refusal("assistant_control_failed", message, nil), cause: err}
}
func (n *Node) recordAssistantMode(p *assistantProc, field, value string, explicit ...bool) {
	if value == "" {
		value = "default"
		if field == "effort" {
			value = effortAuto
		}
	}
	n = p.ownerOr(n)
	if field == "mode" {
		p.mu.Lock()
		p.mode = value
		p.mu.Unlock()
		n.noteModes(p.id, value, "")
		n.persistModesIn(p.id, p.cwd, value, "", explicit...)
	} else {
		n.setProcModelEffort(p, value, true)
		n.noteModes(p.id, "", value)
		n.persistModesWithModelEffort(p.id, p.cwd, "", value, false)
	}
}
