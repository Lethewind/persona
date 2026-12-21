package assistant

import (
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/turnresume"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// *Service is every component's platform.Base: each method forwards to the Service method of the same name, so a
// component reaches the store, the hub and the log without *Service. Nothing here holds logic: a change of behaviour
// goes in the method it forwards to. A component's Host adapter holds the Service in a field s and as its platform.Base
// ({s, s}), and adds only what the component takes from elsewhere; embedding *Service would make the compiler write the
// adapter a wrapper for each of the Service's thousands of methods (#23973, #24085).
var (
	_ platform.Base          = (*Service)(nil)
	_ platform.Routes        = (*Service)(nil)
	_ platform.SessionLookup = (*Service)(nil)
	_ platform.Request       = (*Service)(nil)
)

func (s *Service) Store() Store                                  { return s.store() }
func (s *Service) Lang(ctx context.Context) i18n.Lang            { return s.lang(ctx) }
func (s *Service) Location(ctx context.Context) *time.Location   { return s.location(ctx) }
func (s *Service) Hello(ctx context.Context) assistantwire.Hello { return s.hello(ctx) }
func (s *Service) Call(ctx context.Context, device, method string, params, out any) error {
	return s.call(ctx, device, method, params, out)
}
func (s *Service) AppCall(ctx context.Context, app, method string, params, out any) error {
	return s.appCall(ctx, app, method, params, out)
}
func (s *Service) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return s.session(ctx, machine, id)
}
func (s *Service) Sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	return s.sessions(ctx, machine)
}
func (s *Service) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	return s.device(ctx, id)
}
func (s *Service) DeviceList(ctx context.Context) []assistantwire.Device  { return s.devices(ctx) }
func (s *Service) Publish(ctx context.Context)                            { s.publish(ctx) }
func (s *Service) Event(ctx context.Context, ev map[string]any)           { s.event(ctx, ev) }
func (s *Service) Push(ctx context.Context, n assistantwire.Notification) { s.push(ctx, n) }
func (s *Service) RunCtx() context.Context                                { return s.runCtx() }
func (s *Service) Logf(format string, args ...any)                        { s.logf(format, args...) }
func (s *Service) WebBase(ctx context.Context) string                     { return s.webBase(ctx) }

// The ports (platform/ports.go), forwarded the same way.

func (s *Service) Handle(pattern string, fn http.HandlerFunc) { s.handle(pattern, fn) }
func (s *Service) NodeSession(machine, id string) (proto.Session, bool) {
	return s.nodeSession(machine, id)
}
func (s *Service) DecoratedSession(machine, sid string) (proto.Session, bool) {
	return s.decoratedSession(machine, sid)
}
func (s *Service) RequestLang(r *http.Request) i18n.Lang { return s.requestLang(r) }

// settingsHost connects settings operations to their existing profile and model owners, the Service in a field.
type settingsHost struct {
	platform.Base
	s *Service
}

var _ settings.Host = settingsHost{}

func (h settingsHost) CopyManager() assistantwire.ManagerID {
	return assistantwire.ManagerID(h.s.managerIdentity())
}
func (v *Settings) copyPreferences() settings.CopyPreferences {
	return settings.CopyPreferences{
		assistantwire.CopyMainTasksQuiet:             settings.BindCopyPreference(&v.MainTasksQuiet, quietOn(v.MainTasksQuiet)),
		assistantwire.CopySupervisedTasksQuietUnread: settings.BindCopyPreference(&v.SupervisedTasksQuietUnread, v.supervisedTasksQuietUnreadOn()),
		assistantwire.CopyMainBackgroundFolded:       settings.BindCopyPreference(&v.MainBackgroundFolded, quietOn(v.MainBackgroundFolded)),
		assistantwire.CopyRecentTaskChats:            settings.BindCopyPreference(&v.RecentTaskChats, v.RecentTaskChats != nil && *v.RecentTaskChats),
		assistantwire.CopyIdleAutoCompact:            settings.BindCopyPreference(&v.IdleAutoCompact, idleAutoCompactOf(*v)),
	}
}
func (h settingsHost) ReadCopyPreferences(ctx context.Context) (settings.CopyPreferences, error) {
	v, ok := h.s.savedSettings(ctx)
	if !ok {
		return nil, errAssistantSettingsUnread
	}
	return v.copyPreferences(), nil
}
func (h settingsHost) UpdateCopyPreferences(ctx context.Context, fn func(settings.CopyPreferences) error) error {
	_, err := h.s.updateSettings(ctx, func(v *Settings) error { return fn(v.copyPreferences()) })
	return err
}
func (h settingsHost) CopySettingsChanged(ctx context.Context) {
	h.s.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{Type: assistantwire.SettingsChangedEventType, Manager: h.CopyManager()})
	h.s.settingsChanged(ctx)
}
func (h settingsHost) RelayCopyTarget(ctx context.Context, req assistantwire.SettingsCopyRelay) (assistantwire.SettingsCopyOutcome, error) {
	var out assistantwire.SettingsCopyOutcome
	err := h.s.appCall(ctx, assistantwire.AppSettings, assistantwire.AppSettingsCopyTarget, req, &out)
	return out, err
}

func (h settingsHost) FleetAutonomyDevicePref(ctx context.Context, call assistantwire.ToolCall, card proto.Interaction, key, action string, before, after devicewire.DevicePrefValue, target devicewire.DevicePrefTargetID, save func(context.Context) error) (bool, error) {
	if !h.s.internalFleetAutonomyCallerOK(ctx, call.MachineID, call.SessionID) {
		return false, nil
	}
	restore := reversibleSettingJSON(map[string]any{
		"action": "set", "scope": "device", "key": key, "target": target, "value": before,
	})
	return true, h.s.auditFleetAutonomy(ctx, call.MachineID, call.SessionID, settings.ToolName, settings.ToolName+"."+action, key, card.Summary,
		reversibleSettingJSON(before), reversibleSettingJSON(after), settings.ToolName, restore, card.DecisionClass, save)
}

func (h settingsHost) ManagerSettings(ctx context.Context) iter.Seq[assistantwire.Setting] {
	return func(yield func(assistantwire.Setting) bool) {
		lang := h.Lang(ctx)
		v, readable := h.s.settingsLastGood(ctx)
		for _, s := range h.s.managedOwnSettings(ctx) {
			entry := settings.LocalizeAgentKnowledgeSetting(s.Setting, lang)
			if s.catalogValue != nil {
				entry.Title = s.cardTitle(lang)
				if readable {
					entry.Value = s.catalogValue(v)
				}
			}
			if !yield(entry) {
				return
			}
		}
	}
}

func (h settingsHost) ListExtensionSettings(ctx context.Context, filter assistantwire.SettingsFilter) (assistantwire.SettingsCatalog, error) {
	if ext, ok := h.s.ext.(interface {
		ListExtensionSettings(context.Context, assistantwire.SettingsFilter) (assistantwire.SettingsCatalog, error)
	}); ok {
		return ext.ListExtensionSettings(ctx, filter)
	}
	return assistantwire.SettingsCatalog{}, nil
}

func (h settingsHost) RunHubSetting(ctx context.Context, call assistantwire.ToolCall) proto.ToolResult {
	return h.s.appTool(ctx, AppSettings, call, call.Arguments)
}

func (h settingsHost) AskSetting(ctx context.Context, card proto.Interaction) (proto.Resolution, error) {
	if r, ok := h.s.tryAutonomousHubCard(ctx, card); ok {
		return r, nil
	}
	return h.s.ask(ctx, card)
}

func (h settingsHost) WaitSetting(ctx context.Context, card proto.Interaction, op approvalops.Operation) (approvalops.Outcome, error) {
	return h.s.waitPreparedCard(ctx, card, op)
}

func (h settingsHost) EnsureSettingsReadable(ctx context.Context) error {
	return h.s.ensureSettingsReadable(ctx)
}

func (h settingsHost) UpdateLabsSeen(ctx context.Context, update func([]string) ([]string, error)) ([]string, error) {
	saved, err := h.s.updateSettings(ctx, func(v *Settings) error {
		var err error
		v.LabsSeen, err = update(v.LabsSeen)
		return err
	})
	return saved.LabsSeen, err
}

func (h settingsHost) BroadcastLabsSeen(ctx context.Context, event assistantwire.LabsSeenEvent) {
	h.s.broadcastEvent(ctx, event)
}

func (h settingsHost) ReadTierProfiles(ctx context.Context, target string) (int64, []assistantwire.ModelProfile, error) {
	return h.s.models().ReadTierEditCatalog(ctx, target)
}

func (h settingsHost) ListTierProfiles(ctx context.Context) (string, []assistantwire.ModelProfile, error) {
	return h.s.models().ListTierEditCatalog(ctx)
}

func (h settingsHost) SaveTierProfiles(ctx context.Context, live bool, edit func(int64, []assistantwire.ModelProfile, time.Time) ([]string, error)) (string, error) {
	if live {
		return h.s.models().SaveLiveTiers(ctx, edit)
	}
	return h.s.models().SaveTierProfiles(ctx, edit)
}

func (h settingsHost) CheckEditedTiers(ctx context.Context, tiers map[string]assistantwire.ModelTier, edited string, before *assistantwire.ModelTier) error {
	return h.s.models().CheckSettingsRoleTiers(ctx, tiers, edited, before)
}

func (h settingsHost) ManagedTierLaunchers(ctx context.Context) iter.Seq2[string, bool] {
	return func(yield func(string, bool) bool) {
		for _, l := range h.s.models().StoredLaunchers(ctx) {
			if !yield(l.Name, l.Kind != "api" || models.MessagesAPI(l.API)) {
				return
			}
		}
	}
}

func (h settingsHost) ComputerTierLaunchers(ctx context.Context, refresh bool) []string {
	var names []string
	for _, m := range h.s.models().ZshrcLaunchers(ctx, refresh) {
		for _, l := range m.Launchers {
			names = append(names, l.Name)
		}
	}
	return names
}

func (h settingsHost) TierPermissionModes(ctx context.Context, launcher string) []string {
	return h.s.models().PermissionModesForLauncher(ctx, "", launcher, nil)
}

func (s *Service) turnResumeHost() turnresume.Host {
	return turnresume.NewHost(s,
		turnresume.WithReadOnlyPhysical(func(ctx context.Context, m, method string, p any) (json.RawMessage, error) {
			return s.logicalPhysical(readOnlyPhysical(ctx), m, method, p)
		}),
		turnresume.WithSameMachine(s.physicalSameMachine),
		turnresume.WithPhysicalLogicalConversation(s.physicalLogicalConversation),
		turnresume.WithHistorySession(s.historySession),
		turnresume.WithIsAssistantRow(s.isAssistantRow),
		turnresume.WithAdoptOrdinary(s.adoptLogicalSwitchSource),
		turnresume.WithLogicalChanged(s.logicalHistory().LogicalChanged),
		turnresume.WithMainRoute(s.mainRouteForResume),
		turnresume.WithDefaultLauncher(s.assistantDefaultLauncher),
		turnresume.WithLauncherAgent(func(ctx context.Context, m, l string) string { return s.models().LauncherAgent(ctx, m, l) }),
	)
}

func (s *Service) mainRouteForResume(ctx context.Context) (string, string) {
	c := s.settings(ctx)
	return c.Main, c.mainRouteMachine()
}

func (s *Service) turnResumeComponent() *turnresume.Component {
	return turnresume.New(s.turnResumeHost())
}
