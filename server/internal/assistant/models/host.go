// Package models is the assistant's model configuration and execution (docs/assistant/model-config.md,
// docs/integrations/launchers.md): the providers and launchers each computer runs, the model profiles and purposes, the
// launcher health and fit that pick a candidate, the execution channels and declarations, key rotation and the launch
// catalog. It moved out of the root package as one component (#23574): it reaches the rest of the assistant only
// through its Host, and the root reaches it only through its exported methods.
//
//persona:layer application
package models

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models/pace"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the models take from the rest of the assistant: the platform's base, and what they ask of the other
// parts, each the root Service's member or helper it names (docs/server/architecture.md "The assistant root
// package"). The root's models_wire.go implements it.
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup
	platform.Request

	// AdmissionLauncherGroups is Service.admissionLauncherGroups.
	AdmissionLauncherGroups(ctx context.Context) ([]LauncherGroup, bool)
	// AgyNodeConfigureCall is Service.agyNodeConfigureCall.
	AgyNodeConfigureCall(ctx context.Context, machine string) (devicewire.NodeCall, bool)
	// AssistantDefaultLauncher is Service.assistantDefaultLauncher.
	AssistantDefaultLauncher(ctx context.Context) string
	// AssistantID is Service.id.
	AssistantID() string
	// BotmuxOwnerNodeCall is the botmuxowner component's NodeCall.
	BotmuxOwnerNodeCall(ctx context.Context, machine string) (devicewire.NodeCall, bool)
	// Canonical is Service.canonical.
	Canonical(machine string) string
	// ConversationMachine is Service.conversationMachine.
	ConversationMachine(ctx context.Context, sid string, machine string) string
	// DeviceLayer is Service.devs.
	DeviceLayer() DeviceLayer
	// ExternalScope is Service.externalScope.
	ExternalScope(ctx context.Context, machine string, sid string) bool
	// ExternalStartScope is Service.externalStartScope.
	ExternalStartScope(ctx context.Context, machine string, sid string, pick ModelPick) bool
	// FleetOn is Service.fleetOn.
	FleetOn() bool
	// GatewayPool is Service.gatewayPool.
	GatewayPool(ctx context.Context, launcher string) (GatewayQuotaPool, bool)
	// LauncherNow is Service.launcherNow.
	LauncherNow(ctx context.Context) string
	// LogicalAdapterPick is Service.logicalAdapterPick.
	LogicalAdapterPick(ctx context.Context, machine string, row proto.Session, launcher string) error
	// LogicalExecutionMachine is Service.logicalExecutionMachine.
	LogicalExecutionMachine(ctx context.Context, machine string, session string) string
	// LogicalIndex is Service.logicalIndex.
	LogicalIndex() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error)
	// LogicalLiveTarget is Service.logicalLiveTarget.
	LogicalLiveTarget(machine string) (string, string, bool)
	// LogicalPickConversation is Service.logicalPickConversation.
	LogicalPickConversation(ctx context.Context, machine string, session string) (*db.LogicalConversation, error)
	// LogicalUpdatePick is Service.logicalUpdatePick.
	LogicalUpdatePick(ctx context.Context, session string, change func(ModelPick, bool) (*ModelPick, bool)) (bool, error)
	// MachineByName is Service.machineByName.
	MachineByName(ctx context.Context, id string) (assistantwire.Device, bool)
	// MachinePending is Service.machinePending.
	MachinePending(ctx context.Context, machine string) bool
	// MainMachine is Service.mainMachine.
	MainMachine(ctx context.Context) string
	// NameDesktopStart is the naming component's (agentnaming.Component.NameDesktopStart).
	NameDesktopStart(machine string, started assistantwire.StartedSession)
	// NewLinkedTodo is Service.newLinkedTodo.
	NewLinkedTodo(ctx context.Context, title string, notes string, machine string, sid string, cwd string, agent string) (string, error)
	// NodeSessionsWhere is Service.nodeSessionsWhere.
	NodeSessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, int)
	// OrcaChatStarts is Service.orcaChats' (the devices'): machine starts a person's New Agents as Orca chats
	// (orca_chat_default.go); false when the Service has none.
	OrcaChatStarts(ctx context.Context, machine string) bool
	// PhysicalDeviceLayer is Service.physicalDevices.
	PhysicalDeviceLayer() DeviceLayer
	// PlacementCandidate is Service.placementCandidate.
	PlacementCandidate(ctx context.Context, machine string, rank *int)
	// PlacementHit is Service.placementHit.
	PlacementHit(ctx context.Context, machine string, key string, args i18n.Args)
	// PlacementReason is Service.placementReason.
	PlacementReason(ctx context.Context, key string)
	// ProfileChanged is Service.ProfileChanged.
	ProfileChanged(p0 context.Context)
	// SameMachine is Service.sameMachine.
	SameMachine(a string, b string) bool
	// SavedEffectiveLauncher is Service.savedEffectiveLauncher.
	SavedEffectiveLauncher(ctx context.Context) (string, bool)
	// SavedLauncher is Service.savedLauncher.
	SavedLauncher(ctx context.Context) (string, bool)
	// SecretRefs is Service.refs.
	SecretRefs() LauncherSecrets
	// SendOnPick is Service.sendOnPick.
	SendOnPick(ctx context.Context, machine string, sid string, p map[string]any, pick ModelPick, lang i18n.Lang) error
	// Settings is Service.modelSettings.
	Settings(ctx context.Context) SettingsView
	// SettleDelay is Service.settleDelay.
	SettleDelay(ctx context.Context) time.Duration
	// SpaceDispatchDefaults is Service.spaceDispatchDefaults.
	SpaceDispatchDefaults(ctx context.Context, space string) assistantwire.LaunchDefaultsInput
	// Standalone is Service.standalone.
	Standalone() bool
	// StartResolvedFrom is Service.startResolvedFrom.
	StartResolvedFrom(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, origin string) (proto.Session, error)
	// StartEventWrite is Service.startEventWrite.
	StartEventWrite(write func())
	// StoreInstalled is Service.storeInstalled.
	StoreInstalled() bool
	// SupervisionPickerLaunchers is Service.supervisionPickerLaunchers.
	SupervisionPickerLaunchers(list []assistantwire.ConfiguredLauncher, unavailable []UnavailableLauncher, lang i18n.Lang) ([]assistantwire.ConfiguredLauncher, []UnavailableLauncher)
	// TaskModelOn projects an inherited conversation binding onto the task's execution machine.
	TaskModelOn(ctx context.Context, machine string, inherited assistantwire.ModelBinding) (assistantwire.ModelBinding, error)
	// TaskTierCandidates is Service.taskTierCandidates.
	TaskTierCandidates(ctx context.Context, tier string, machine string, candidates []assistantwire.TierCandidate, requireCatalog bool) ([]assistantwire.TierCandidate, error)
	// TaskViews is Service.taskViews.
	TaskViews(ctx context.Context) []assistantwire.TaskView

	// The root's start, fleet and usage-limit rules the models apply as the rest of the assistant does.

	// LimitOfTurn is the root's limitOfTurn: sess's latest turn error decorated with what it says of a usage limit.
	LimitOfTurn(sess proto.Session) proto.Session
	// LatestTurnError is the root's latestTurnError: sess's turn error and its kind, whatever its state now.
	LatestTurnError(sess proto.Session) (text, kind string)
	// LogicalRefusal is the root's logicalRefusal: the error a logical conversation refuses a call with for code.
	LogicalRefusal(ctx context.Context, code string) error
	// HistoryTimeout is the root's historyTimeout now (tests shorten it).
	HistoryTimeout() time.Duration
	// TaskStartTimeout is the root's taskStartTimeout now (tests shorten it).
	TaskStartTimeout() time.Duration
	// AgentStartListTimeout is the root's agentStartListTimeout now (tests shorten it).
	AgentStartListTimeout() time.Duration

	// The root's per-request device list memo (devices_list_cache.go).

	// WithRequestDeviceMemo is ctx with a device list memo of its own.
	WithRequestDeviceMemo(ctx context.Context) context.Context
	// WithoutRequestDeviceMemo is ctx without the request's device list memo.
	WithoutRequestDeviceMemo(ctx context.Context) context.Context
	// WithRequestDevices is ctx with a device list memo that already holds devs.
	WithRequestDevices(ctx context.Context, devs ...assistantwire.Device) context.Context
	// InRequestDeviceMemo: ctx carries a request's device list memo.
	InRequestDeviceMemo(ctx context.Context) bool
}

// DeviceLayer is what the models read of the assistant's device layer (the root's Devices): the computers'
// identities, the account pool's capacity and usage, and their node calls.
type DeviceLayer interface {
	Has(id string) bool
	CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error)
	Summary(id string) (devices.Summary, bool)
	Canonical(id string) string
	ConnectedAt(id string) time.Time
	CapacitySnapshot(ctx context.Context) proto.CapacitySnapshot
	UsageAccounts(ctx context.Context) []proto.UsageAccount
	UsageGatewayAccounts() proto.GatewayAccounts
	UsageGatewaySourceForURL(baseURL string) (string, bool)
}

// Component is the assistant's model configuration and execution, with the state that was the Service's.
type Component struct {
	host               Host
	discoveredAllowAll bool
	execChannels       execChannelBook
	health             healthBook
	lastGood           lastGoodBook
	modelPicks         ModelPickBook
	follow             followBook  // conversations Switch all models made follow the defaults (models_switch_follow_book.go)
	pickPinsBook       pickPinBook // conversations whose own model is pinned (model_pick_pins.go)
	dirPins            dirPinCache // the direction pins as the snapshot reads them (model_pick_pins.go)
	models             modelsState
	gatewayModels      gatewayModelRefreshes
	purposeHealth      PurposeHealthBook
	terminalCooldown   terminalCooldownBook
	canary             modelCanaryBook
	ratePace           pace.Coordinator
	terminalCfgMu      sync.Mutex
	terminalCfgAt      time.Time
	terminalCfg        terminalCooldownConfig
	poolPort           PurposePoolPort
	refPrices          referencePrices
	tierRank           tierRanker
	quotaRouting       quotaRoutingState // the quota routing setting as last read and the quality holds (quota_routing.go)
	agyRunCooling      agyRunCooldowns   // Antigravity accounts a model.run found out of quota (agy_run_rotation.go)
	// cursorPushMu sends one Cursor CLI history switch to the computers at a time (discovered_cursor_history.go).
	cursorPushMu sync.Mutex
}

// New is the models component on h, its books empty as the Service's were.
func New(h Host) *Component { return &Component{host: h} }
