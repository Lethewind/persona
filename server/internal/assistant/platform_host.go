package assistant

import (
	"context"
	"encoding/json"
	"errors"
	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/devicelist/machinetools"
	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/missingreply"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repository/catalogtools"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/secrets"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/idlecompact"
	"github.com/nwverse/persona/server/internal/assistant/trackdispatch"
	"github.com/nwverse/persona/server/internal/assistant/turnresume"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/workflowbudget"
	"iter"
	"net/http"
	"sync/atomic"
	"time"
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
	_ platform.ModelSource   = (*Service)(nil)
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
func (s *Service) ConversationModelSource(ctx context.Context, machine, sid string) modelhttp.Source {
	return s.conversationModelSource(ctx, machine, sid)
}

// settingsHost connects settings operations to their existing profile and model owners, the Service in a field.
type settingsHost struct {
	platform.Base
	s *Service
}

var _ settings.Host = settingsHost{}

func (h settingsHost) CopyManager() assistantwire.ManagerID {
	return assistantwire.ManagerID(h.s.managerIdentity())
}
func (v *Settings) copyPreferences(resolvedFold bool) settings.CopyPreferences {
	return settings.CopyPreferences{
		assistantwire.CopyMainTasksQuiet:             settings.OwnedCopyPreference(v.TaskQuiet.Saved(), v.TaskQuiet.Main(), v.TaskQuiet.Turn),
		assistantwire.CopySupervisedTasksQuietUnread: settings.BindCopyPreference(&v.SupervisedTasksQuietUnread, v.supervisedTasksQuietUnreadOn()),
		assistantwire.CopyMainBackgroundFolded:       settings.OwnedCopyPreference(v.MainBackground.SavedFold() != nil, resolvedFold, func(on bool) { v.MainBackground.SaveFold(&on) }),
		assistantwire.CopyRecentTaskChats:            settings.OwnedCopyPreference(v.Lists.SavedRecentTasks() != nil, v.Lists.RecentTasks(), func(on bool) { v.Lists.ListRecentTasks(&on) }),
		assistantwire.CopyIdleAutoCompact:            settings.OwnedCopyPreference(v.IdleCompact.Saved(idlecompact.OnKey), v.IdleCompact.On(idlecompact.OnKey), func(on bool) { v.IdleCompact.Turn(idlecompact.OnKey, on) }),
	}
}
func (h settingsHost) ReadCopyPreferences(ctx context.Context) (settings.CopyPreferences, error) {
	v, ok := h.s.savedSettings(ctx)
	if !ok {
		return nil, errAssistantSettingsUnread
	}
	return v.copyPreferences(h.s.resolvedMainBackgroundFolded(ctx, v.MainBackground.Folded())), nil
}
func (h settingsHost) UpdateCopyPreferences(ctx context.Context, fn func(settings.CopyPreferences) error) error {
	return settings.ApplyCopyWithFold(ctx, func(ctx context.Context, edit func(*Settings, settings.ProfileEdit) error) error {
		_, err := h.s.updateProfile(ctx, edit, profileEditOptions{})
		return err
	}, func(v *Settings) settings.BackgroundFold { return &v.MainBackground }, func(ctx context.Context, p *bool) bool { return h.s.resolvedMainBackgroundFolded(ctx, quietOn(p)) }, func(v *Settings, folded bool) settings.CopyPreferences { return v.copyPreferences(folded) }, h.s.applyLegacyBackgroundFold, fn)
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

func (h settingsHost) AcknowledgeLabs(ctx context.Context, receipts []string) (seen []string, added bool, err error) {
	saved, err := h.s.updateSettings(ctx, func(v *Settings) (err error) {
		added, err = v.Features.Acknowledge(receipts)
		return err
	})
	return saved.Features.LabsSeen(), added, err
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

func (h settingsHost) PrepareTemplateSetting(ctx context.Context, key, action string, value json.RawMessage, l i18n.Lang) (settings.TemplateAction, bool, bool, error) {
	o, found, err := h.s.lookupManagedOwnSetting(ctx, key)
	if err != nil || !found || action == "" {
		return settings.TemplateAction{}, found, false, err
	}
	title := settingCardTitle(o, l)
	ch, err := h.s.prepareOwnSettingAction(ctx, o, action, value)
	if err != nil {
		return settings.NewTemplateAction(title, "", nil, nil), true, !settings.IsTemplatePrepareFailure(ctx, h.s.store(), o.Key, err, errAssistantSettingsUnread), err
	}
	if ch == nil || ch.apply == nil {
		var summary string
		if ch != nil {
			summary = ch.summary
		}
		return settings.NewTemplateAction(title, summary, nil, nil), true, false, nil
	}
	return settings.NewTemplateAction(title, "", ch.card, ch.apply), true, false, nil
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
		turnresume.WithAdoptOrdinary(s.logicalHistory().AdoptLogicalSwitchSource),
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
	return turnresume.New(s.turnResumeHost(), turnresume.WithSystemTurnDone(s.schedule().ReconcileAnswer),
		turnresume.WithConversationDisabled(s.healthWriteDisabled),
		turnresume.WithFinishRestart(missingreply.RestartNotice(s, s.broadcastFeedItem)),
		turnresume.WithReplyAttempted(missingreply.ReplyAttempted(s)),
	)
}

func missingReplyOf(s *Service) *missingreply.Component {
	return missingreply.NewWired(s, s, missingreply.WithManagerStart(s.born), missingreply.WithProcessLive(turnresume.ProcessRunning(s.turnResumeHost())), missingreply.WithNoticePublisher(s.broadcastFeedItem), missingreply.WithAfterSettle(s.afterSettle), missingreply.WithAppendFeedOnce(s.appendFeedOnce), missingreply.WithHeldBy(s.heldBy), missingreply.WithHistorySource(s.historySource), missingreply.WithQueuedFor(s.queuedFor), missingreply.WithSendParams(s.sendParams), missingreply.WithClaimReply(s.humanSent.claimReply))
}

// wireCoreComponents eagerly wires core non-frozen assembly components during Service.New
// so missing port wiring fails fast at startup rather than on the first request.
func wireCoreComponents(s *Service) {
	_, _, _, _, _ = s.models(), s.agentNaming(), s.viewsComp(), s.logicalHistory(), s.durableHistory()
	_, _, _, _, _ = s.convswitch(), s.searchIndex(), s.healthTell(), s.notifyLog(), s.memoryDreams()
	_, _, _, _, _ = s.topics(), s.ownerstyle(), s.repoMirrors(), s.urgentcall(), s.northStar()
	_, _, _, _, _ = s.readiness(), s.availability(), s.conversationAttention(), s.fleetLive(), s.suggestNext()
	_, _, _, _ = s.rulebooks(), s.tonecards(), s.inboxtranslate(), s.workouts()
	_, _, _, _, _ = s.autoFresh(), s.externalSources(), s.extTranscribe(), feedOf(s), infoTagOf(s)
	_, _, _, _, _ = s.larkAgentModel(), s.machineHandoff(), s.notifyGate(), s.pageRoutine(), s.secretCards()
	_ = s.skillImport()
	registerModuleTools(s)
}

// registerModuleTools registers the tools whose rules live in their own packages, on the questions only the Service answers.
func registerModuleTools(s *Service) {
	assembly.RegisterTools(s.kernel, assembly.ToolComponents{Schedule: s.schedule(), Models: s.models(), Views: s.viewsComp()},
		schedule.ToolPorts{
			Limited: s.dispatchScheduleGuard,
			Compact: func(ctx context.Context, machine, self string) bool {
				return s.sotaToolSurfaceOn(ctx) && s.toolFoldingScene(ctx, machine, self, true, s.isGuest(ctx, machine, self), nil).SupportsSOTASurface()
			},
			FollowupAllowed: func(ctx context.Context, machine, self string) bool {
				return s.toolVisibilityDecision(ctx, machine, self, false).Allows("schedule_followup")
			},
			ListScope:   s.resolveListScopeJSON,
			CallerSpace: func(ctx context.Context, self string) string { space, _ := s.knownSpace(ctx, self); return space },
		},
		machinetools.Ports{
			Snapshots: func(ctx context.Context) ([]machineResourceSnapshot, bool, int, error) {
				return s.collectMachineSnapshots(ctx, false)
			},
			Recommend: func(ctx context.Context, snaps []machineResourceSnapshot) []assistantwire.MachinePlacementRecommendation {
				return s.machinePlacementRecommendations(ctx, snaps, false)
			},
			Devices: func(ctx context.Context) ([]Device, bool, error) {
				var listed struct {
					Devices  []Device `json:"devices"`
					Complete bool     `json:"complete"`
				}
				err := s.call(ctx, DeviceAll, DeviceDevicesList, map[string]any{}, &listed)
				return listed.Devices, listed.Complete, err
			},
			Redeployer: func() machinetools.Redeployer {
				d, _ := s.logicalHistory().PhysicalDevices().(machinetools.Redeployer)
				return d
			},
			Redeployed: s.invalidateDevicesList,
		},
		models.ToolPorts{
			Approval: s.consumeModelProfileApproval, Capture: s.captureModelProfile, Remove: s.toolModelProfileRemoval,
			ImportLauncher:   s.toolLauncherImport,
			AssistantMachine: func(ctx context.Context) string { return s.settings(ctx).MachineID },
			WithDevices:      withRequestDeviceMemo,
		},
		catalogtools.Ports{
			Saved: s.savedRepositoryEntries, Propose: s.proposeRepository, CheckNew: s.checkNewRepository, Explain: s.repositoryToolError,
			Lang: s.lang, NewCardID: func() string { return "ix_" + randomHex(6) },
			CardWait: func() time.Duration { return settingCardWait }, Confirm: s.waitPreparedCard,
		})
}

// viewsComp returns the views component, lazily initialized for zero-value Service literals in tests.
func (s *Service) viewsComp() *views.Component {
	if c := s.viewsComponent.Load(); c != nil {
		return c
	}
	s.viewsComponent.CompareAndSwap(nil, assembly.NewViews(s, s, s, assembly.ViewsPorts{
		AgentCallerSpace:      s.agentCallerSpace,
		AssistantID:           func() string { return s.id },
		BroadcastFeedItem:     s.broadcastFeedItem,
		CanonicalMachine:      s.canonical,
		ConfirmOutboundOrErr:  s.confirmOutboundOrErr,
		ConversationAvailable: s.conversationAvailable,
		ConversationEvent:     s.conversationEvent,
		ConversationSpace:     s.conversationSpace,
		DashboardsSetting:     s.dashboardsSetting,
		DenyMainRead:          s.denyMainRead,
		DetachPendingApprovalsOnOwnerMessage: func(machine, session string) {
			clarifyFlow.OwnerSpoke(resolvePortFor(s), machine, session)
		},
		ExitRedacts:      s.exitRedacts,
		GuestOf:          s.guestOf,
		HealthCardAction: s.healthTell().CardAction,
		InfoTagFailure:   infotag.Failure,
		IsBackground:     s.isBackground,
		TimelineHistory: func(ctx context.Context) views.TimelineHistoryStore {
			return s.historyDB(ctx)
		},
		LastTurnAPIError: func(ctx context.Context, machine, sid string) string {
			return s.schedule().LastTurnAPIError(ctx, machine, sid)
		},
		MainChat:                      s.mainChat,
		ModelPaused:                   modelPaused,
		OpenTaskPlansForSession:       s.openTaskPlansForSession,
		OutwardReader:                 s.outwardReader,
		OwnerInterjects:               s.ownerInterjects,
		OwnerWordsProgress:            s.ownerWordsProgress,
		PageRoutines:                  func() views.PageRoutines { return guardedPageRoutines{Component: s.pageRoutine(), s: s} },
		PendingInteractionsForSession: s.pendingInteractionsForSession,
		PushPageAlert:                 s.pushPageAlert,
		LogicalTimelinePage: func(ctx context.Context, conv *db.LogicalConversation, before *int, limit int) ([]proto.Item, bool, error) {
			st, ok := s.store().(logicalhistory.LogicalConversationStore)
			if !ok {
				return nil, false, nil
			}
			page, err := s.logicalHistory().Page(ctx, st, conv, historyParams{
				SessionID:  conv.SessionID,
				Before:     before,
				Limit:      limit,
				LazyImages: true,
			})
			if err != nil {
				return nil, false, err
			}
			return page.Items, page.HasMore != nil && *page.HasMore, nil
		},
		RedactedNotice: s.redactedNotice,
		RunTaskNow: func(ctx context.Context, id string, now time.Time) (proto.Session, error) {
			return s.schedule().RunTaskNow(ctx, id, now)
		},
		SameMachine:   s.sameMachine,
		SendModel:     s.sendModel,
		SendOnce:      s.sendOnce,
		ShowInSidebar: s.showInSidebar,
		StartingPageScope: func(ctx context.Context, machine, session string) (outward, routine, starting bool) {
			start, known, _ := s.startingToolCatalog(ctx, machine, session)
			return known && (start.Outward() || s.visitor(ctx, machine, session) != ""), start.Origin() == conversationhistory.OriginTask && known, known
		},
		SupervisionHoldKey:        s.supervisionHoldKey,
		TimelineHighlightsEnabled: s.timelineHighlightsEnabled,
		PurposeModelFingerprint: func(ctx context.Context, purpose string) (string, error) {
			return s.models().ModelFingerprint(ctx, purpose)
		},
		TimelineImportancePurposeModel: s.timelineImportancePurposeModel,
		UserSpoke:                      s.UserSpoke,
		ViewActionRetryable:            viewActionRetryable,
		WaitTurnEndTracked: func(ctx context.Context, machine string, sid string, onReady func(), rebuilt bool, baselines ...scheduledrun.Baseline) (bool, bool) {
			return s.schedule().WaitTurnEndTracked(ctx, machine, sid, onReady, rebuilt, baselines...)
		},
		ZoneName: s.zoneName,
	}))
	return s.viewsComponent.Load()
}

// models returns the model configuration and execution component, lazily initialized for zero-value Service literals.
func (s *Service) models() *models.Component {
	if c := s.modelsComponent.Load(); c != nil {
		return c
	}
	s.modelsComponent.CompareAndSwap(nil, assembly.NewModels(s, s, s, s, assembly.ModelsPorts{
		AdmissionLauncherGroups:  s.admissionLauncherGroups,
		AgyNodeConfigureCall:     s.agyNodeConfigureCall,
		AssistantDefaultLauncher: s.assistantDefaultLauncher,
		AssistantID:              func() string { return s.id },
		ModelPurposeAllowed: func(ctx context.Context, purpose string) bool {
			v, _ := s.settingsLastGood(ctx)
			return models.InboxTriageModelAllowed(ctx, inboxTriageEnabledOf(v), purpose)
		},
		BotmuxOwnerNodeCall: func(ctx context.Context, machine string) (devicewire.NodeCall, bool) {
			return s.botmuxOwner().NodeCall(ctx, machine)
		},
		Canonical:               s.canonical,
		ConversationMachine:     s.conversationMachine,
		RootMachine:             func(sid, machine string) string { return s.rootMachine(machine, sid) },
		SameConversationMachine: s.sameConversationMachine,
		DeviceLayer:             func() models.DeviceLayer { return s.devs },
		ExternalScope:           s.externalScope,
		ExternalStartScope:      s.externalStartScope,
		FleetOn:                 s.fleetOn,
		GatewayPool:             s.gatewayPool,
		LauncherNow:             s.launcherNow,
		LogicalAdapterPick:      s.logicalHistory().LogicalAdapterPick,
		LogicalExecutionMachine: s.logicalExecutionMachine,
		LogicalIndex: func() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
			return s.logicalHistory().LogicalIndex()
		},
		LogicalLiveTarget:       func(machine string) (string, string, bool) { return s.logicalHistory().LogicalLiveTarget(machine) },
		LogicalPickConversation: s.logicalHistory().LogicalPickConversation,
		LogicalUpdatePick:       s.logicalHistory().LogicalUpdatePick,
		MachineByName:           s.machineByName,
		MachinePending:          s.machinePending,
		MainMachine:             s.mainMachine,
		NameDesktopStart:        func(machine string, started StartedSession) { s.agentNaming().NameDesktopStart(machine, started) },
		NewLinkedTodo:           s.newLinkedTodo,
		NodeSessionsWhere:       s.nodeSessionsWhere,
		// Read s.orcaChats on each call so tests setting it after New see the updated value.
		OrcaChatStarts: func(ctx context.Context, machine string) bool {
			return s.orcaChats != nil && s.orcaChats.OrcaChatStarts(ctx, machine)
		},
		PhysicalDeviceLayer: func() models.DeviceLayer { return s.logicalHistory().PhysicalDevices() },
		PlacementCandidate:  s.placementCandidate,
		PlacementHit:        s.placementHit, PlacementReason: s.placementReason,
		ProfileChanged:   s.ProfileChanged,
		ModelPickChanged: func(ctx context.Context, sid string) { s.resumeSetupRelays(ctx, "", sid) },
		ReportedModelsChanged: func(context.Context, string) {
			for _, m := range s.listFleetMachines(true) {
				s.publishSessions(m.ID)
			}
		},
		SameMachine:            s.sameMachine,
		SavedEffectiveLauncher: s.savedEffectiveLauncher,
		SavedLauncher:          s.savedLauncher,
		SecretRefs:             func() models.LauncherSecrets { return secrets.ForModels(s.refs) },
		Settings:               s.modelSettings,
		SettleDelay:            s.settleDelay,
		SpaceDispatchDefaults: func(ctx context.Context, space string) assistantwire.LaunchDefaultsInput {
			return trackdispatch.LaunchDefaults(s.spaceConversationDispatch(ctx, space))
		},
		Standalone:        s.standalone,
		StartEventWrite:   s.startEventWrite,
		StartResolvedFrom: s.startResolvedFrom,
		StoreInstalled:    s.storeInstalled,
		TaskModelOn: func(ctx context.Context, machine string, inherited ModelBinding) (ModelBinding, error) {
			return s.schedule().TaskModelOn(ctx, machine, inherited)
		},
		TaskTierCandidates: func(ctx context.Context, tier, machine string, candidates []assistantwire.TierCandidate, requireCatalog bool) ([]assistantwire.TierCandidate, error) {
			return s.schedule().TaskTierCandidates(ctx, tier, machine, candidates, requireCatalog)
		},
		TaskViews:             func(ctx context.Context) []TaskView { return s.schedule().TaskViews(ctx) },
		LimitOfTurn:           limitOfTurn,
		LatestTurnError:       models.LatestTurnError,
		LogicalRefusal:        logicalRefusal,
		IsVisitorConversation: s.isConfirmedVisitor,
		SwitchAllConversation: func(ctx context.Context, machine, sid string) (string, assistantwire.ModelConversationRole, string) {
			return switchAllConversation(s, ctx, machine, sid)
		},
		DirectionLeads:  func(ctx context.Context) []string { return directionLeads(s, ctx) },
		IsDirectionLead: s.isLeader, DirectionPinPick: s.leadPinPick,
		FollowAcrossAgents:       s.followHandoffOn,
		HistoryTimeout:           func() time.Duration { return historyTimeout },
		TaskStartTimeout:         func() time.Duration { return taskStartTimeout },
		AgentStartListTimeout:    func() time.Duration { return agentStartListTimeout },
		WithRequestDeviceMemo:    withRequestDeviceMemo,
		WithoutRequestDeviceMemo: withoutRequestDeviceMemo,
		WithRequestDevices:       withRequestDevices,
		InRequestDeviceMemo:      func(ctx context.Context) bool { return requestDevicesMemo(ctx) != nil },
		WorkflowBudgetController: func() *workflowbudget.Controller { return budgetCtrl(s) },
		OnWorkflowBudgetResumed:  func(ctx context.Context, wf assistantwire.WorkflowID) { wakeBudgetPausedTasks(s, ctx, wf) },
	}))
	return s.modelsComponent.Load()
}

func (s *Service) agentNaming() *agentnaming.Component {
	if c := s.agentNames.Load(); c != nil {
		return c
	}
	s.agentNames.CompareAndSwap(nil, assembly.NewAgentNaming(s, s, s, assembly.AgentNamingPorts{
		ArchivedRow: s.archivedRow,
		Ask:         s.ask,
		FindAgent:   s.findAgent,
		FleetMachine: func(id string) (string, func(proto.Session) bool, bool) {
			m, ok := s.fleetMachineByID(id, false)
			if !ok {
				return "", nil, false
			}
			return m.ID, func(sess proto.Session) bool { return fleetIsAssistant(m, sess) }, true
		},
		FleetOn: s.fleetOn,
		InteractionPages: func() agentnaming.InteractionPager {
			st := s.fleetStore()
			if st == nil {
				return nil
			}
			return guardedStore{st}
		},
		IsMain: s.isMain,
		Models: s.models,
		NamingPrefs: func(ctx context.Context) (agentnaming.Prefs, bool) {
			v, ok := s.savedSettings(ctx)
			return v.Naming.Prefs(), ok
		},
		PublishSessions: s.publishSessions,
		UseHerdrTabName: s.useHerdrTabName,
		UserSpoke:       func(err error) bool { return errors.Is(err, errUserSpoke) },
	}))
	return s.agentNames.Load()
}

type logicalHistoryRef = atomic.Pointer[logicalhistory.Component]

// logicalHistory returns the logical history component, lazily initialized for zero-value Service literals.
func (s *Service) logicalHistory() *logicalhistory.Component {
	if c := s.branches.Load(); c != nil {
		return c
	}
	w := historyWire{s}
	c := logicalhistory.New(w,
		logicalhistory.WithDeviceServices(w),
		logicalhistory.WithDeliveryServices(w),
		logicalhistory.WithHistoryFeedServices(w),
		logicalhistory.WithModelServices(w),
		logicalhistory.WithSupervisionServices(w),
		logicalhistory.WithSpaceDirectionServices(w),
		logicalhistory.WithScheduleServices(w),
		logicalhistory.WithSwitchPlatformServices(w),
		logicalhistory.WithPendingInteractions(s.pendingInteractionsForSession),
		logicalhistory.WithOpenPlanIDs(s.openPlanIDsForSession),
		logicalhistory.WithReplyMarks(s.mainBackgroundFolded, func(ctx context.Context) bool {
			return s.settings(ctx).MainBackground.ToNotifications()
		}),
		logicalhistory.WithRewound(&s.supervise.digestMu, s.raiseRewound, s.tellRewound),
	)
	s.branches.CompareAndSwap(nil, c)
	return s.branches.Load()
}
