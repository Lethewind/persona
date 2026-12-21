package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/secrets"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

// New sets up models. A Service built as a literal in tests gets the same empty component on first use (#23574).
func (s *Service) models() *models.Component {
	if c := s.modelsComponent.Load(); c != nil {
		return c
	}
	s.modelsComponent.CompareAndSwap(nil, models.New(modelsHost{s, s, s, s, s}))
	return s.modelsComponent.Load()
}

// OrcaChats is what the manager reads of the computers' switches: the devices'. The models ask it through their
// Host's OrcaChatStarts ("Start new Agents as Orca chats", models/orca_chat_default.go).
type OrcaChats interface {
	// OrcaChatStarts: the switch is on for machine id and Orca is in its engine set.
	OrcaChatStarts(ctx context.Context, id string) bool
}

// routeOrcaChat is the models' RouteOrcaChat, under the name agents_start.go calls it by.
func (s *Service) routeOrcaChat(ctx context.Context, m Device, own models.StartPick, params map[string]any, agent models.StartAgent) (models.StartAgent, string) {
	return s.models().RouteOrcaChat(ctx, m, own, params, agent)
}

// presetsOn and writePresets are the models' PresetsOn and WritePresets (models/agent_presets.go), under the names
// dispatch.go's overview for dispatch_read calls them by; a2aComputer is the models' A2AComputer, a row of
// a2a_sessions' computers.
func (s *Service) presetsOn(ctx context.Context, machines []Device) models.Presets {
	return s.models().PresetsOn(ctx, machines)
}

var writePresets = models.WritePresets

type a2aComputer = models.A2AComputer

// modelsHost is the models component's Host: the Service it forwards to, held in a field (platform_host.go says why).
type modelsHost struct {
	platform.Base
	platform.Routes
	platform.SessionLookup
	platform.Request
	s *Service
}

var _ models.Host = modelsHost{}

func (h modelsHost) AdmissionLauncherGroups(ctx context.Context) ([]models.LauncherGroup, bool) {
	return h.s.admissionLauncherGroups(ctx)
}

func (h modelsHost) AgyNodeConfigureCall(ctx context.Context, machine string) (devicewire.NodeCall, bool) {
	return h.s.agyNodeConfigureCall(ctx, machine)
}

func (h modelsHost) AssistantDefaultLauncher(ctx context.Context) string {
	return h.s.assistantDefaultLauncher(ctx)
}

func (h modelsHost) AssistantID() string { return h.s.id }

// ModelPurposeAllowed applies the Inbox triage master switch at the common model-resolution checkpoint. Other
// purposes, including manual translation and draft replies, are unaffected.
func (h modelsHost) ModelPurposeAllowed(ctx context.Context, purpose string) bool {
	v, _ := h.s.settingsLastGood(ctx)
	return models.InboxTriageModelAllowed(ctx, inboxTriageEnabledOf(v), purpose)
}

func (h modelsHost) BotmuxOwnerNodeCall(ctx context.Context, machine string) (devicewire.NodeCall, bool) {
	return h.s.botmuxOwner().NodeCall(ctx, machine)
}

func (h modelsHost) Canonical(machine string) string { return h.s.canonical(machine) }

func (h modelsHost) ConversationMachine(ctx context.Context, sid string, machine string) string {
	return h.s.conversationMachine(ctx, sid, machine)
}

func (h modelsHost) DeviceLayer() models.DeviceLayer { return h.s.devs }

func (h modelsHost) ExternalScope(ctx context.Context, machine string, sid string) bool {
	return h.s.externalScope(ctx, machine, sid)
}

func (h modelsHost) ExternalStartScope(ctx context.Context, machine string, sid string, pick models.ModelPick) bool {
	return h.s.externalStartScope(ctx, machine, sid, pick)
}

func (h modelsHost) FleetOn() bool { return h.s.fleetOn() }

func (h modelsHost) GatewayPool(ctx context.Context, launcher string) (models.GatewayQuotaPool, bool) {
	return h.s.gatewayPool(ctx, launcher)
}

func (h modelsHost) LauncherNow(ctx context.Context) string { return h.s.launcherNow(ctx) }

func (h modelsHost) LogicalAdapterPick(ctx context.Context, machine string, row proto.Session, launcher string) error {
	return h.s.logicalAdapterPick(ctx, machine, row, launcher)
}

func (h modelsHost) LogicalExecutionMachine(ctx context.Context, machine string, session string) string {
	return h.s.logicalExecutionMachine(ctx, machine, session)
}

func (h modelsHost) LogicalIndex() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	return h.s.logicalHistory().LogicalIndex()
}

func (h modelsHost) LogicalLiveTarget(machine string) (string, string, bool) {
	return h.s.logicalHistory().LogicalLiveTarget(machine)
}

func (h modelsHost) LogicalPickConversation(ctx context.Context, machine string, session string) (*db.LogicalConversation, error) {
	return h.s.logicalPickConversation(ctx, machine, session)
}

func (h modelsHost) LogicalUpdatePick(ctx context.Context, session string, change func(models.ModelPick, bool) (*models.ModelPick, bool)) (bool, error) {
	return h.s.logicalUpdatePick(ctx, session, change)
}

func (h modelsHost) MachineByName(ctx context.Context, id string) (Device, bool) {
	return h.s.machineByName(ctx, id)
}

func (h modelsHost) MachinePending(ctx context.Context, machine string) bool {
	return h.s.machinePending(ctx, machine)
}

func (h modelsHost) MainMachine(ctx context.Context) string { return h.s.mainMachine(ctx) }

func (h modelsHost) NameDesktopStart(machine string, started StartedSession) {
	h.s.agentNaming().NameDesktopStart(machine, started)
}

func (h modelsHost) NewLinkedTodo(ctx context.Context, title string, notes string, machine string, sid string, cwd string, agent string) (string, error) {
	return h.s.newLinkedTodo(ctx, title, notes, machine, sid, cwd, agent)
}

func (h modelsHost) NodeSessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, int) {
	return h.s.nodeSessionsWhere(machine, keep)
}

// OrcaChatStarts reads s.orcaChats on each call, not once when the component is made: a test sets the field after.
func (h modelsHost) OrcaChatStarts(ctx context.Context, machine string) bool {
	return h.s.orcaChats != nil && h.s.orcaChats.OrcaChatStarts(ctx, machine)
}

func (h modelsHost) PhysicalDeviceLayer() models.DeviceLayer {
	return h.s.logicalHistory().PhysicalDevices()
}

func (h modelsHost) PlacementCandidate(ctx context.Context, machine string, rank *int) {
	h.s.placementCandidate(ctx, machine, rank)
}

func (h modelsHost) PlacementHit(ctx context.Context, machine string, key string, args i18n.Args) {
	h.s.placementHit(ctx, machine, key, args)
}

func (h modelsHost) PlacementReason(ctx context.Context, key string) { h.s.placementReason(ctx, key) }
func (h modelsHost) ProfileChanged(p0 context.Context)               { h.s.ProfileChanged(p0) }
func (h modelsHost) ModelPickChanged(ctx context.Context, sid string) {
	h.s.resumeSetupRelays(ctx, "", sid, true)
}
func (h modelsHost) SameMachine(a string, b string) bool { return h.s.sameMachine(a, b) }

func (h modelsHost) SavedEffectiveLauncher(ctx context.Context) (string, bool) {
	return h.s.savedEffectiveLauncher(ctx)
}

func (h modelsHost) SavedLauncher(ctx context.Context) (string, bool) { return h.s.savedLauncher(ctx) }
func (h modelsHost) SecretRefs() models.LauncherSecrets               { return secrets.ForModels(h.s.refs) }

func (h modelsHost) SendOnPick(ctx context.Context, machine string, sid string, p map[string]any, pick models.ModelPick, lang i18n.Lang) error {
	return h.s.sendOnPick(ctx, machine, sid, p, pick, lang)
}

func (h modelsHost) Settings(ctx context.Context) models.SettingsView { return h.s.modelSettings(ctx) }
func (h modelsHost) SettleDelay(ctx context.Context) time.Duration    { return h.s.settleDelay(ctx) }

func (h modelsHost) SpaceDispatchDefaults(ctx context.Context, space string) assistantwire.LaunchDefaultsInput {
	return h.s.spaceDispatchDefaults(ctx, space)
}

func (h modelsHost) Standalone() bool             { return h.s.standalone() }
func (h modelsHost) StartEventWrite(write func()) { h.s.startEventWrite(write) }

func (h modelsHost) StartResolvedFrom(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, origin string) (proto.Session, error) {
	return h.s.startResolvedFrom(ctx, r, params, origin)
}

func (h modelsHost) StoreInstalled() bool { return h.s.storeInstalled() }

func (h modelsHost) SupervisionPickerLaunchers(list []ConfiguredLauncher, unavailable []models.UnavailableLauncher, lang i18n.Lang) ([]ConfiguredLauncher, []models.UnavailableLauncher) {
	return h.s.supervisionPickerLaunchers(list, unavailable, lang)
}

func (h modelsHost) TaskModelOn(ctx context.Context, machine string, inherited ModelBinding) (ModelBinding, error) {
	return h.s.schedule().TaskModelOn(ctx, machine, inherited)
}

func (h modelsHost) TaskTierCandidates(ctx context.Context, tier string, machine string, candidates []assistantwire.TierCandidate, requireCatalog bool) ([]assistantwire.TierCandidate, error) {
	return h.s.schedule().TaskTierCandidates(ctx, tier, machine, candidates, requireCatalog)
}

func (h modelsHost) TaskViews(ctx context.Context) []TaskView     { return h.s.schedule().TaskViews(ctx) }
func (h modelsHost) LimitOfTurn(sess proto.Session) proto.Session { return limitOfTurn(sess) }

func (h modelsHost) LatestTurnError(sess proto.Session) (text, kind string) {
	return latestTurnError(sess)
}

func (h modelsHost) LogicalRefusal(ctx context.Context, code string) error {
	return logicalRefusal(ctx, code)
}

func (h modelsHost) HistoryTimeout() time.Duration        { return historyTimeout }
func (h modelsHost) TaskStartTimeout() time.Duration      { return taskStartTimeout }
func (h modelsHost) AgentStartListTimeout() time.Duration { return agentStartListTimeout }

func (h modelsHost) WithRequestDeviceMemo(ctx context.Context) context.Context {
	return withRequestDeviceMemo(ctx)
}

func (h modelsHost) WithoutRequestDeviceMemo(ctx context.Context) context.Context {
	return withoutRequestDeviceMemo(ctx)
}

func (h modelsHost) WithRequestDevices(ctx context.Context, devs ...Device) context.Context {
	return withRequestDevices(ctx, devs...)
}

func (h modelsHost) InRequestDeviceMemo(ctx context.Context) bool {
	return requestDevicesMemo(ctx) != nil
}
func (h modelsHost) WorkflowBudgetController() *workflowbudget.Controller { return budgetCtrl(h.s) }
func (h modelsHost) OnWorkflowBudgetResumed(ctx context.Context, wf assistantwire.WorkflowID) {
	wakeBudgetPausedTasks(h.s, ctx, wf)
}
