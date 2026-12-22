package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/instprep"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/reportline"
	"github.com/nwverse/persona/server/internal/assistant/settingcard"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/dispatchcatalog"
	"github.com/nwverse/persona/server/internal/assistant/settings/doneclose"
	"github.com/nwverse/persona/server/internal/assistant/settings/idlecompact"
	"github.com/nwverse/persona/server/internal/assistant/spacereview"
	"github.com/nwverse/persona/server/internal/assistant/tooltelemetry"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementshttp"
	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/assistant/webfonts"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// persona_settings routes reads and changes to their owner. Manager writes use an approval card
// or an audited reversible change. The hub's settings app handles its own approvals.

// personaSettingsInput is the complete built-in call, shared by direct and exact-batch execution.
type personaSettingsInput struct {
	Action string          `json:"action"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value"`
	ID     string          `json:"id"` // remove's, as the hub's own settings take it
	// Reason and UserQuote are what the approval card shows besides the change (settingcard): why the
	// assistant asks, and the owner's own words that asked for it. Optional; never the setting's value.
	Reason    string `json:"reason,omitempty"`
	UserQuote string `json:"user_quote,omitempty"`
}

// ownSetting is one of the assistant's own settings persona_settings offers.
type ownSetting struct {
	Setting
	catalogValue func(Settings) string
	get          func(ctx context.Context) (string, error)
	set          func(ctx context.Context, v json.RawMessage) (*ownChange, error)
	// cardTitle localizes a dynamic setting's title (direction.<id>.prompt); static keys use settingTitles instead.
	cardTitle func(l i18n.Lang) string
	// toolName is the managed wrapper's card name; empty is persona_settings.
	toolName string
	// change is a setting's other actions (a list's add and remove: tasks.trust), in place of set.
	change func(ctx context.Context, action string, v json.RawMessage) (*ownChange, error)
}

// ownChange is a change waiting for the phone: what the card says and how it is made (none: nothing to change).
type ownChange struct {
	// Batch edits only describe changes to a private snapshot. They never call apply.
	batchProfile *reversibleSetting
	stage        func(*settings.BatchRows) error
	summary      string                   // for the assistant: the change made nothing to do
	cardText     func(l i18n.Lang) string // what the card says, in the user's language
	apply        func(ctx context.Context) (string, error)
	// Exact batches advance the captured revision once per preceding modelProfileWrite.
	// An external write still conflicts.
	revision          *int64
	modelProfileWrite bool
	profileAfter      map[string]models.ModelProfile
	// Rebuilding an apply that checks its own approved revision would hide a conflict.
	applyChecksProposal bool
	// reversible is present only on the audited, exactly restorable settings. Its raw before-image distinguishes an
	// unset pointer from an explicitly saved default; applyAutomatic checks it again under the settings write lock.
	reversible    *reversibleSetting
	layoutRestore json.RawMessage
	// decisionClass optionally overrides proto.SettingDecisionClass when a setting's decision class depends on its
	// payload (e.g. standing authorizations adding an outward message or spending grant).
	decisionClass proto.DecisionClass
	// preview carries the full, non-sensitive before/after values for line-level diff preview and full-content
	// inspection on approval cards. Sensitive settings leave preview nil or set redacted: true.
	preview  *settingChangePreview
	cardDiff func(i18n.Lang) *settings.CardDiff
	// proposalDigest is an exact SHA-256 fingerprint of the complete before/after state captured when the card
	// was prepared, so concurrent edits beyond clipped summary text cannot slip past stale-write checks.
	proposalDigest string
}

// settingChangePreview holds the complete before/after representation for a non-sensitive setting approval card.
type settingChangePreview struct {
	before   string
	after    string
	note     string
	redacted bool
	details  json.RawMessage
}

func settingProposalDigest(key, action, before, after string) string {
	return settings.ProposalDigest(key, action, before, after)
}

func (c *ownChange) effectiveDigest(key, action, cardText string) string {
	if c == nil {
		return ""
	}
	if c.proposalDigest != "" {
		return c.proposalDigest
	}
	if c.preview != nil {
		return settingProposalDigest(key, action, c.preview.before, c.preview.after)
	}
	return settingProposalDigest(key, action, cardText, "")
}

func isSensitiveSettingKey(key string) bool { return settings.SensitiveKey(key) }

func (c *ownChange) approvalPreview(l i18n.Lang, title, footer string, sensitive bool) *settings.Preview {
	if sensitive {
		return nil
	}
	var p *settings.Preview
	if c.preview != nil && c.preview.details != nil {
		p = settings.NewDetailsPreview(c.preview.details)
	} else if c.preview != nil {
		p = settings.NewPreview(c.preview.before, c.preview.after, c.preview.note)
	}
	// The groups already name the setting. Keep the title in the plain summary for older clients.
	_, context, _ := strings.Cut(strings.TrimSpace(footer), "\n")
	if c.cardDiff != nil {
		return settings.WithCardDiff(p, c.cardDiff(l), context)
	}
	if c.preview != nil {
		return settings.WithCardDiff(p, settings.CompactCardDiff(l, title, c.preview.before, c.preview.after, c.preview.note), context)
	}
	return p
}

const autoApproveReversibleSettingsKey = settings.AutoApproveReversibleSettingsKey

func reversibleSettingAutoApproved(key string) bool {
	return settings.ReversibleSettingAutoApproved(key)
}

type reversibleSetting struct {
	menu        *settings.MenuIntent
	before      json.RawMessage
	after       json.RawMessage
	checkRaw    json.RawMessage
	current     func(Settings) json.RawMessage
	assign      func(*Settings) error
	applied     string
	customSave  func(context.Context) (string, error)
	afterSave   func(context.Context)
	toolName    string
	operation   string
	restoreTool string
	restoreArgs json.RawMessage
}

func (s *Service) settingsReversible(ctx context.Context, beforeVal, afterVal any, current func(Settings) any, assign func(*Settings) error, applied string, afterSave func(context.Context)) *reversibleSetting {
	saved := s.settings(ctx)
	return &reversibleSetting{
		before:    reversibleSettingJSON(beforeVal),
		after:     reversibleSettingJSON(afterVal),
		checkRaw:  reversibleSettingJSON(current(saved)),
		current:   func(v Settings) json.RawMessage { return reversibleSettingJSON(current(v)) },
		assign:    assign,
		applied:   applied,
		afterSave: afterSave,
	}
}

func reversibleSettingJSON(v any) json.RawMessage { return settings.SettingJSON(v) }

// card is what the approval card says in l.
func (c *ownChange) card(l i18n.Lang) string {
	if c.cardText != nil {
		return c.cardText(l)
	}
	return c.summary
}

func (s *Service) ownSettings(ctx context.Context) []ownSetting {
	values := moduleValues(s, ctx)
	return slices.DeleteFunc(s.allOwnSettings(ctx), func(o ownSetting) bool {
		return values.Hidden(ctx, o.Key)
	})
}

func moduleValues(service *Service, ctx context.Context) settings.ModuleValues {
	return settings.NewModuleValues(service.moduleKernel(ctx), weeklySettings{service.weeklyReviews()}, settingsHost{service, service})
}

func (s *Service) moduleSettingGet(key string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) { return moduleValues(s, ctx).Get(ctx, key) }
}

func bindModuleSetting(service *Service, key string) ownSetting {
	return ownSetting{Setting: settings.ManagerEntry(key, []string{"get", "set"}), get: service.moduleSettingGet(key),
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			proposal, summary, err := moduleValues(service, ctx).Prepare(ctx, key, raw)
			if err != nil {
				return nil, err
			}
			if proposal == nil {
				return &ownChange{summary: summary}, nil
			}
			before, after := proposal.Images()
			oldView, newView := proposal.Preview()
			change := &ownChange{cardText: proposal.CardText, apply: proposal.Apply,
				preview:        &settingChangePreview{before: oldView, after: newView},
				proposalDigest: settingProposalDigest(key, "set", string(before), string(after))}
			if proposal.ChecksRevision() {
				change.applyChecksProposal = true
				change.reversible = &reversibleSetting{before: before, after: after, customSave: proposal.Apply}
			} else if reversibleSettingAutoApproved(key) || settings.InternalFleetAutoApproved(key) {
				change.reversible = &reversibleSetting{before: before, after: after, applied: proposal.AppliedText(),
					current: func(profile Settings) json.RawMessage { return reversibleSettingJSON(moduleStored(profile, key)) },
					assign:  func(profile *Settings) error { return proposal.Assign(moduleField(profile, key)) }}
			}
			return change, nil
		}}
}

func (s *Service) setModuleSwitch(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	host := settingsHost{s, s}
	replacement, summary, err := s.moduleChanges.PrepareSwitch(ctx, host, raw)
	if err != nil {
		return nil, err
	}
	if replacement == nil {
		return &ownChange{summary: summary}, nil
	}
	before, after := replacement.ApprovalImages()
	details, _ := json.Marshal(map[string]json.RawMessage{"before": before, "after": after})
	return &ownChange{
		applyChecksProposal: true, cardText: replacement.CardText, cardDiff: replacement.CardDiff,
		preview:        &settingChangePreview{details: details},
		proposalDigest: settingProposalDigest(modulesKey, "set", string(before), string(after)),
		apply: func(ctx context.Context) (string, error) {
			return s.moduleChanges.ApplySwitch(ctx, host, *replacement)
		},
	}, nil
}

func (s *Service) layoutSetting() uiplacementshttp.Setting {
	return uiplacementshttp.NewBackgroundLinkedSetting(s.managerIdentity(), s.hello, s.uiPlacementsStore, s.publishPlacements, s.settingsChanged)
}

func (s *Service) allOwnSettings(ctx context.Context) []ownSetting {
	getSet := []string{"get", "set"}
	communicationSetting := ownSetting{Setting: settings.ManagerEntry(agentCommunicationKey, getSet),
		get: func(ctx context.Context) (string, error) {
			v, err := s.agentCommunicationEnabled(ctx)
			return fmt.Sprint(v), err
		}, set: s.setAgentCommunication}
	own := []ownSetting{
		{Setting: settings.ManagerEntry(outboundPrivacyKey, getSet),
			get: s.outboundPrivacyMode, set: s.setOutboundPrivacy,
			cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-outbound.privacy_title") }},
		{Setting: settings.ManagerEntry(outboundIdentityKey, getSet),
			get: s.outboundIdentity, set: s.setOutboundIdentity},
		{Setting: settings.ManagerEntry(outboundVoiceGateKey, getSet),
			get: func(ctx context.Context) (string, error) { return string(outboundVoiceGateMode(s, ctx)), nil },
			set: s.setOutboundVoiceGate},
		{Setting: settings.ManagerEntry(outboundComposeModeKey, getSet),
			get: func(ctx context.Context) (string, error) { return outboundComposeMode(s, ctx).String(), nil },
			set: s.setOutboundComposeMode},
		{Setting: settings.ManagerEntry(outboundDocBriefModeKey, getSet),
			get: func(ctx context.Context) (string, error) { return outboundDocBriefMode(s, ctx).String(), nil },
			set: s.setOutboundDocBriefMode},
		s.hiddenDirSetting(),
		s.blockedHerdrSessionsSetting(),
		{Setting: settings.ManagerEntry(modulesKey, getSet),
			get: func(ctx context.Context) (string, error) { return s.moduleChanges.JSON(ctx, s.store()) }, set: s.setModuleSwitch},
		{Setting: settings.ManagerEntry(standingAuthorizationsKey, getSet),
			get: s.getStandingAuthorizations, set: s.setStandingAuthorizations},
		{Setting: settings.ManagerEntry("assistant.notes", getSet),
			get: func(ctx context.Context) (string, error) { return orNone(s.notes(ctx)), nil },
			set: s.setNotes},
		s.offByDefaultBoolSetting("assistant.wait_until", "assistant-settings_tool.change_wait_until", getSet,
			func(v *Settings) **bool { return &v.WaitUntil }),
		s.offByDefaultBoolSetting(dispatchcatalog.UsageTaskOutcomesKey, "assistant-settings_tool.change_usage_task_outcomes", getSet, func(v *Settings) **bool { return &v.UsageTaskOutcomes }),
		s.offByDefaultBoolSetting(settings.AgentNotesDispatchKey, "assistant-settings_tool.change_agent_notes_dispatch", getSet,
			func(v *Settings) **bool { return &v.AgentNotesDispatch }),
		{Setting: settings.ManagerEntry(settings.AgentNotesDispatchBytesKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.settings(ctx).NotesBudget()), nil },
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				return s.setIntSetting(ctx, raw, settings.ValidAgentNotesDispatchBytes,
					"assistant-settings_tool.bad_agent_notes_dispatch_bytes", s.settings(ctx).NotesBudget(), true,
					"assistant-settings_tool.unchanged_agent_notes_dispatch_bytes", "assistant-settings_tool.change_agent_notes_dispatch_bytes", false,
					func(v *Settings) **int { return &v.AgentNotesDispatchBytes }, "assistant-settings_tool.saved_agent_notes_dispatch_bytes")
			}},
		s.offByDefaultBoolSetting(settings.AgentBackgroundSearchKey, "assistant-settings_tool.change_agent_background_search", getSet,
			func(v *Settings) **bool { return &v.AgentBackgroundSearch }),
		s.offByDefaultBoolSetting(spacereview.SettingKey, "assistant-settings_tool.change_space_local_review", getSet,
			func(v *Settings) **bool { return &v.SpaceLocalReview }),
		s.promptSlimSetting(settings.PromptRuntimeSlimKey, "assistant-settings_tool.change_prompt_runtime_slim", getSet,
			func(v *Settings) **bool { return &v.PromptRuntimeSlim }),
		{Setting: settings.ManagerEntry(settings.ExtensionInstructionsModeKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return instprep.NormalizeExtensionInstructionsMode(s.settings(ctx).ExtensionInstructionsMode), nil
			},
			set: s.setExtensionInstructionsMode},
		s.compactSetting(settings.CompactInstructionsModeKey, func(c prompts.CompactInstructionsConfig) string { return c.Mode }),
		s.compactSetting(settings.CompactInstructionsCustomKey, func(c prompts.CompactInstructionsConfig) string { return c.Custom }),
		s.compactSetting(settings.CompactSummaryMaxBytesKey, func(c prompts.CompactInstructionsConfig) string { return fmt.Sprint(c.MaxBytes) }),
		s.offByDefaultBoolSetting("assistant.conversation_topics_context", "assistant-settings_tool.change_conversation_topics_context", getSet,
			func(v *Settings) **bool { return &v.ConversationTopicsContext }),
		s.offByDefaultBoolSetting("assistant.conversation_topics_auto", "assistant-settings_tool.change_conversation_topics_auto", getSet,
			func(v *Settings) **bool { return &v.ConversationTopicsAuto }),
		{Setting: settings.ManagerEntry("assistant.main_tasks_quiet", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.mainTasksQuiet(ctx)), nil },
			set: s.setMainTasksQuiet},
		{Setting: settings.ManagerEntry(daemonalert.SettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return daemonalert.FormatTargets(s.settings(ctx).DaemonAlertTargets), nil
			},
			set: s.setDaemonAlertTargets},
		{Setting: settings.ManagerEntry("assistant.promise_check", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.promiseCheckEnabled(ctx)), nil },
			set: s.setPromiseCheck},
		{Setting: settings.ManagerEntry("assistant.approval_mirror_main", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.approvalMirrorMain(ctx)), nil },
			set: s.setApprovalMirrorMain},
		s.offByDefaultBoolSetting(approvalPlainExplainKey, "assistant-settings_tool.change_approval_plain_explain", getSet,
			func(v *Settings) **bool { return &v.ApprovalPlainExplain }),
		s.offByDefaultBoolSetting("assistant.cross_space_borrow_enabled", "assistant-settings_tool.change_cross_space_borrow", getSet,
			func(v *Settings) **bool { return &v.CrossSpaceBorrow }),
		sidebarDerivedNavSetting(s, getSet),
		// New key is absent from autonomy's autonomousOn map, so offByDefault stays off even under autonomous.
		s.offByDefaultBoolSetting(settings.VisualEvidenceAnyPathKey, "assistant-settings_tool.change_visual_evidence_any_path", getSet,
			func(v *Settings) **bool { return &v.VisualEvidenceAnyPath }),
		s.promptSlimSetting(settings.PromptWorkerSlimKey, "assistant-settings_tool.change_prompt_worker_slim", getSet,
			func(v *Settings) **bool { return &v.PromptWorkerSlim }),
		s.promptDirectSetting(getSet),
		{Setting: settings.ManagerEntry("assistant.start_requested_tasks", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.startRequestedTasks(ctx)), nil },
			set: s.setStartRequestedTasks},
		{Setting: settings.ManagerEntry("assistant.supervised_tasks_quiet_unread", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.supervisedTasksQuietUnread(ctx)), nil },
			set: s.setSupervisedTasksQuietUnread},
		{Setting: settings.ManagerEntry("assistant.idle_auto_compact", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.idleAutoCompact(ctx)), nil },
			set: s.setIdleAutoCompact},
		s.offByDefaultBoolSetting("assistant.idle_auto_compact_main_leads_only",
			"assistant-settings_tool.change_idle_auto_compact_main_leads_only", getSet,
			func(v *Settings) **bool { return &v.IdleAutoCompactMainLeadsOnly }),
		s.autoFreshSegmentSetting(getSet),
		{Setting: settings.ManagerEntry("assistant.idle_auto_compact_minutes", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.idleAutoCompactMinutes(ctx)), nil },
			set: s.setIdleAutoCompactMinutes},
		{Setting: settings.ManagerEntry("assistant.idle_auto_compact_tokens", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.idleAutoCompactTokens(ctx)), nil },
			set: s.setIdleAutoCompactTokens},
		{Setting: settings.ManagerEntry("assistant.main_auto_compact_tokens", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.mainAutoCompactTokens(ctx)), nil },
			set: s.setMainAutoCompactTokens},
		{Setting: settings.ManagerEntry("assistant.main_auto_compact_turn_end", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.mainAutoCompactTurnEnd(ctx)), nil },
			set: s.setMainAutoCompactTurnEnd},
		{Setting: settings.ManagerEntry("assistant.agy_idle_auto_compact", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.agyIdleAutoCompact(ctx)), nil },
			set: s.setAgyIdleAutoCompact},
		{Setting: settings.ManagerEntry("assistant.agy_idle_auto_compact_minutes", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.agyIdleAutoCompactMinutes(ctx)), nil },
			set: s.setAgyIdleAutoCompactMinutes},
		{Setting: settings.ManagerEntry("assistant.agy_idle_auto_compact_tokens", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.agyIdleAutoCompactTokens(ctx)), nil },
			set: s.setAgyIdleAutoCompactTokens},
		{Setting: settings.ManagerEntry("assistant.idle_release_minutes", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.idleReleaseMinutes(ctx)), nil },
			set: s.setIdleReleaseMinutes},
		{Setting: settings.ManagerEntry(readonlyModeKey, getSet),
			get: func(ctx context.Context) (string, error) { return readonlyModeOf(s.settings(ctx)), nil },
			set: s.setReadonlyMode},
		{Setting: settings.ManagerEntry(orchestrationPolicyKey, getSet),
			get: func(ctx context.Context) (string, error) { return orchestrationPolicyOf(s.settings(ctx)), nil },
			set: s.setOrchestrationPolicy},
		{Setting: settings.ManagerEntry(settings.CapabilityPinningKey, getSet), set: s.setCapabilityPinning,
			cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-capabilities.pinning_title") },
			get: func(ctx context.Context) (string, error) {
				p, err := s.fleet.telemetry.Pinning(ctx)
				return string(reversibleSettingJSON(p)), err
			}},
		{Setting: settings.ManagerEntry(settings.CapabilityUsageKey, []string{"get"}), get: func(ctx context.Context) (string, error) {
			return s.fleet.telemetry.WeeklyUsageForSettings(ctx, func() tooltelemetry.Catalog { return s.capabilityCatalog(ctx) }, s.capabilitySensitivity)
		}},
		{Setting: settings.ManagerEntry(settings.ToolSurfaceKey, getSet), get: func(ctx context.Context) (string, error) {
			return string(reversibleSettingJSON(s.ToolSurfaceStatus(ctx))), nil
		}, set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			return adaptSettingsChange(settings.SetToolSurface(ctx, raw, s))
		}, cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-capabilities.tool_surface_title") }},
		s.supervisionPromptSetting(leaderAcceptancePromptKey, "Lead acceptance guidance",
			"how direction leads divide verification work; acceptance and delivery requirements still apply",
			"assistant-settings_tool.effect_leader_acceptance_prompt", getSet,
			func(v *Settings) *string { return &v.LeaderAcceptancePrompt }),
		s.supervisionPromptSetting(autoReviewFocusPromptKey, "Automatic code review focus",
			"what automatic code reviewers should pay extra attention to when reviewing the task's changes",
			"assistant-settings_tool.effect_auto_review_focus_prompt", getSet,
			func(v *Settings) *string { return &v.AutoReviewFocusPrompt }),
		{Setting: settings.ManagerEntry(maxReworkRoundsKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.maxReworkRounds(ctx)), nil },
			set: s.setMaxReworkRounds},
		{Setting: dispatchcatalog.ManagerEntry(dispatchcatalog.DispatchSamplesKey, []string{"get"}), get: func(ctx context.Context) (string, error) { return dc.Samples(ctx, s.store()) }},
		{Setting: dispatchcatalog.ManagerEntry(dispatchcatalog.DispatchModeKey, getSet), get: s.getDispatchMode, set: s.setDispatchMode},
		{Setting: settings.ManagerEntry(settings.ReworkEscalationKey, getSet),
			get: s.getReworkEscalation,
			set: s.setReworkEscalation},
		{Setting: settings.ManagerEntry(settings.TerminalCooldownKey, getSet),
			get: s.getTerminalCooldown,
			set: s.setTerminalCooldown},
		{Setting: settings.ManagerEntry(settings.ReportLinesKey, getSet),
			get: func(ctx context.Context) (string, error) { return reportline.Document(ctx, s.store()) },
			set: func(ctx context.Context, v json.RawMessage) (*ownChange, error) {
				return adaptSettingsChange(reportline.Set(ctx, s.store(), v))
			}},
		{Setting: settings.ManagerEntry(settings.QuotaRoutingKey, getSet), get: s.models().QuotaRoutingDocument, set: s.setQuotaRouting},
		{Setting: settings.ManagerEntry(autopullIdleDirectionsKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(autopullIdleDirectionsOf(s.settings(ctx))), nil
			},
			set: s.setAutopullIdleDirections},
		{Setting: settings.ManagerEntry(autopullReplenishIdleDirectionsKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(autopullReplenishIdleDirectionsOf(s.settings(ctx))), nil
			},
			set: s.setAutopullReplenishIdleDirections},
		{Setting: settings.ManagerEntry(settings.PrioritizeOwnerRequestsKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(prioritizeOwnerRequestsOf(s.settings(ctx))), nil
			},
			set: s.setPrioritizeOwnerRequests},
		{Setting: settings.ManagerEntry("assistant.task_workspace_preference", getSet),
			get: func(ctx context.Context) (string, error) { return s.taskWorkspacePreference(ctx), nil },
			set: s.setTaskWorkspacePreference},
		{Setting: settings.ManagerEntry("assistant.recording_audio_days", getSet),
			get: func(ctx context.Context) (string, error) {
				return minutesDaysLabel(s.lang(ctx), s.recordingAudioDays(ctx)), nil
			},
			set: s.setRecordingAudioDays},
		{Setting: settings.ManagerEntry("assistant.recording_text_days", getSet),
			get: func(ctx context.Context) (string, error) {
				return minutesDaysLabel(s.lang(ctx), s.recordingTextDays(ctx)), nil
			},
			set: s.setRecordingTextDays},
		{Setting: settings.ManagerEntry("assistant.recording_days", getSet),
			get: func(ctx context.Context) (string, error) {
				return minutesDaysLabel(s.lang(ctx), s.recordingAudioDays(ctx)), nil
			},
			set: s.setRecordingAudioDays},
		{Setting: settings.ManagerEntry("assistant.minutes_days", getSet),
			get: func(ctx context.Context) (string, error) {
				return minutesDaysLabel(s.lang(ctx), s.minutesDays(ctx)), nil
			},
			set: s.setMinutesDays},
		{Setting: settings.ManagerEntry("assistant.kb_topics", getSet), set: s.setKBTopics,
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.kbTopics(ctx)), nil }},
		{Setting: settings.ManagerEntry(settings.KBRewritePacingKey, getSet), get: settings.KBRewritePacingGet(s.Store), set: settings.KBRewritePacingSet(s.Store, adaptSettingsChange)},
		{Setting: settings.ManagerEntry("assistant.main_background_folded", getSet), get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.mainBackgroundFolded(ctx)), nil }, set: s.setMainBackgroundFolded},
		s.boolSettingRow("assistant.fold_routine_relay_replies", "change_fold_routine_relay_replies", func(v *Settings) **bool { return &v.FoldRoutineRelayReplies }, "assistant.fold_routine_relay_replies is %v for routine reports in the main conversation."),
		s.boolSettingRow("assistant.main_background_holds_turn", "change_main_background_holds_turn", func(v *Settings) **bool { return &v.MainBackgroundHoldsTurn }, "assistant.main_background_holds_turn is %v: background messages into the main conversation wait for the owner's own next message there instead of starting a round."),
		s.boolSettingRow("assistant.main_background_to_notifications", "change_main_background_to_notifications", func(v *Settings) **bool { return &v.MainBackgroundToNotifications }, "assistant.main_background_to_notifications is %v: routine background updates and scheduled conclusions stay in Scheduled tasks and Background activity."),
		{Setting: settings.ManagerEntry("assistant.main_compact_window", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(mainCompactWindowOf(s.settings(ctx))), nil
			},
			set: s.setMainCompactWindow},
		{Setting: settings.ManagerEntry("assistant.recent_task_chats", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.recentTaskChats(ctx)), nil },
			set: s.setRecentTaskChats},
		{Setting: settings.ManagerEntry("assistant.meeting_attendance_default", getSet),
			get: func(ctx context.Context) (string, error) { return s.meetingAttendanceDefault(ctx), nil },
			set: s.setMeetingAttendanceDefault},
		{Setting: settings.ManagerEntry("assistant.meeting_transcription_default", getSet),
			get: s.getMeetingTranscriptionDefault, set: s.setMeetingTranscriptionDefault},
		{Setting: settings.ManagerEntry(settings.DeliveryGateKey, getSet),
			get: func(ctx context.Context) (string, error) { return s.deliveryGate(ctx), nil },
			set: s.setDeliveryGate},
		s.offByDefaultBoolSetting(settings.ExternalDeployVerifiersKey, "assistant-settings_tool.change_external_deploy_verifiers", getSet, func(v *Settings) **bool { return &v.ExternalDeployVerifiers }),
		{Setting: settings.ManagerEntry(settings.DoneNeedsDeliveryKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.doneNeedsDelivery(ctx)), nil },
			set: s.setDoneNeedsDelivery},
		{Setting: settings.ManagerEntry("assistant.review_sample_percent", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.reviewSamplePercent(ctx)), nil },
			set: s.setReviewSamplePercent},
		{Setting: settings.ManagerEntry("assistant.leaders", getSet),
			get: s.getLeaders,
			set: s.setLeaders},
		{Setting: settings.ManagerEntry("assistant.interject_background", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.interjectBackground(ctx)), nil },
			set: s.setInterjectBackground},
		{Setting: settings.ManagerEntry("assistant.claude_interactive", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.claudeInteractive(ctx)), nil },
			set: s.setClaudeInteractive},
		{Setting: settings.ManagerEntry("assistant.tui_submit_confirm", getSet), get: func(ctx context.Context) (string, error) {
			return fmt.Sprint(settings.SubmitConfirmOn(s.settings(ctx).TUISubmitConfirm)), nil
		}, set: s.setTUISubmitConfirm},
		{Setting: settings.ManagerEntry("assistant.follow_defaults_across_agents", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.followAcrossAgents(ctx)), nil },
			set: s.setFollowAcrossAgents},
		{Setting: settings.ManagerEntry("assistant.load_all_tools", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.loadAllTools(ctx)), nil },
			set: s.setLoadAllTools},
		{Setting: settings.ManagerEntry("assistant.tool_folding", getSet), get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.ToolFoldingOn(ctx)), nil }, set: s.setToolFolding},
		{Setting: settings.ManagerEntry("assistant.tool_folding_sensitive", getSet), get: func(ctx context.Context) (string, error) { return s.ToolFoldingSensitiveMode(ctx), nil }, set: s.setToolFoldingSensitive},
		{Setting: settings.ManagerEntry("assistant.agent_tasks", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.agentTasks(ctx)), nil },
			set: s.setAgentTasks},
		{Setting: settings.ManagerEntry("assistant.task_lessons", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.taskLessons(ctx)), nil },
			set: s.setTaskLessons},
		s.offByDefaultBoolSetting("assistant.accept_goal_landing_check", "assistant-settings_tool.change_accept_goal_landing_check", getSet, func(v *Settings) **bool { return &v.AcceptGoalLandingCheck }),
		s.offByDefaultBoolSetting("assistant.accept_unlanded_followup_required", "assistant-settings_tool.change_accept_unlanded_followup_required", getSet, func(v *Settings) **bool { return &v.AcceptUnlandedFollowupRequired }),
		s.offByDefaultBoolSetting("assistant.handoff_requires_structure", "assistant-settings_tool.change_handoff_requires_structure", getSet, func(v *Settings) **bool { return &v.HandoffRequiresStructure }),
		{Setting: settings.ManagerEntry("assistant.memory_dreaming", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.memoryDreaming(ctx)), nil },
			set: s.setMemoryDreaming},
		{Setting: settings.ManagerEntry("assistant.close_ended_terminals", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.closeEndedTerminals(ctx)), nil },
			set: s.setCloseEndedTerminals},
		{Setting: settings.ManagerEntry("assistant.agent_card_supervision", getSet),
			get: func(ctx context.Context) (string, error) { return s.agentCardSupervision(ctx), nil },
			set: s.setAgentCardSupervision},
		{Setting: settings.ManagerEntry("assistant.agent_cards_to_owner", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.agentCardsToOwner(ctx)), nil },
			set: s.setAgentCardsToOwner},
		{Setting: settings.ManagerEntry("assistant.inbox_signals", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.inboxSignalsOn(ctx)), nil },
			set: s.setInboxSignals},
		{Setting: settings.ManagerEntry("assistant.auto_supervision_mode", getSet),
			get: func(ctx context.Context) (string, error) { return s.supervisionMode(ctx), nil },
			set: s.setAutoSupervisionMode},
		{Setting: settings.ManagerEntry(supervisionTriageSettingKey, getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.supervisionTriageOn(ctx)), nil },
			set: s.setSupervisionTriage},
		s.promptSlimSetting(settings.PromptContextDedupKey, "assistant-settings_tool.change_prompt_context_dedup", getSet,
			func(v *Settings) **bool { return &v.PromptContextDedup }),
		s.promptSlimSetting(settings.ScheduleConclusionRelayKey, "assistant-settings_tool.change_schedule_conclusion_relay", getSet,
			func(v *Settings) **bool { return &v.ScheduleConclusionRelay }),
		s.promptSlimSetting(settings.ScheduleLauncherFallbackKey, "assistant-settings_tool.change_schedule_launcher_fallback", getSet,
			func(v *Settings) **bool { return &v.ScheduleLauncherFallback }),
		{Setting: settings.ManagerEntry("assistant.auto_supervision_messages", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.autoSupervisionOn(ctx)), nil },
			set: s.setAutoSupervisionMessages},
		{Setting: settings.ManagerEntry("inbox.todo_forward.enabled", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.inboxTodoForwardOn(ctx)), nil },
			set: s.setInboxTodoForward},
		{Setting: settings.ManagerEntry("assistant.pr_events_route_to_agent", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.prEventsRouteToAgentOn(ctx)), nil },
			set: s.setPREventsRouteToAgent},
		{Setting: settings.ManagerEntry("assistant.main_supervises_own_tasks", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.mainSupervisesOwnTasks(ctx)), nil },
			set: s.setMainSupervisesOwnTasks},
		{Setting: settings.ManagerEntry("assistant.supervision_batch_minutes", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(supervisionBatchMinutesOf(s.settings(ctx))), nil
			},
			set: s.setSupervisionBatchMinutes},
		{Setting: settings.ManagerEntry("assistant.question_timeout_minutes", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(questionTimeoutMinutesOf(s.settings(ctx))), nil
			},
			set: s.setQuestionTimeoutMinutes},
		{Setting: settings.ManagerEntry("assistant.park_watch_auto_approve", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(parkWatchAutoApproveOn(s.settings(ctx))), nil
			},
			set: s.setParkWatchAutoApprove},
		{Setting: settings.ManagerEntry("assistant.background_supervisor_keeps_context", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(backgroundKeepsContext(s.settings(ctx))), nil
			},
			set: s.setBackgroundSupervisorKeepsContext},
		{Setting: settings.ManagerEntry("assistant.main_handoff_skips_background", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).MainHandoffSkipsBackground), nil
			},
			set: s.setMainHandoffSkipsBackground},
		{Setting: settings.ManagerEntry("assistant.urgent_relay", getSet),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.settings(ctx).UrgentRelay), nil },
			set: s.setUrgentRelay},
		s.offByDefaultBoolSetting("assistant.relay_no_interrupt_owner_turn", "assistant-settings_tool.change_relay_no_interrupt_owner_turn", getSet, func(v *Settings) **bool { return &v.RelayNoInterruptOwnerTurn }),
		{Setting: settings.ManagerEntry("assistant.relay_queue_alert_minutes", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(relaypriority.AlertMinutesOf(s.settings(ctx).RelayQueueAlertMinutes)), nil
			},
			set: s.setRelayQueueAlertMinutes},
		{Setting: settings.ManagerEntry("assistant.chat_reply_relay", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(relaypriority.ChatReplyRelayOn(s.settings(ctx).ChatReplyRelay)), nil
			},
			set: s.setChatReplyRelay},
		s.chatReplyMutedChatsSetting(),
		{Setting: settings.ManagerEntry("assistant.launcher", getSet), get: s.getLauncher, set: s.setLauncher},
		{Setting: settings.ManagerEntry("assistant.limit_fallbacks", getSet), get: s.getLimitFallbacks, set: s.setLimitFallbacks},
		{Setting: settings.ManagerEntry("assistant.rulebooks", getSet), get: s.rulebooks().GetRulebooks, set: s.setRulebooks},
		{Setting: settings.ManagerEntry("assistant.factbooks", getSet), get: s.rulebooks().GetFactbooks, set: s.setFactbooks},
		{Setting: settings.ManagerEntry("assistant.machine_fallbacks", getSet), get: s.getMachineFallbacks, set: s.setMachineFallbacks},
		{Setting: settings.ManagerEntry("assistant.machine_fallback_minutes", getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(machineFallbackMinutesOf(s.settings(ctx))), nil
			},
			set: s.setMachineFallbackMinutes},
		{Setting: settings.ManagerEntry(modelProfileBindingsKey, getSet), get: s.getModelProfileBindings, set: s.setModelProfileBindings},
		{Setting: settings.ManagerEntry("model_profiles.tiers", getSet), get: s.getModelTiers, set: s.setModelTiers},
		{Setting: settings.ManagerEntry(models.DiscoveredOptInKey, getSet), get: s.models().GetDiscoveredOptInSetting,
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				p, err := s.models().PrepareDiscoveredOptInSetting(ctx, raw)
				if err != nil {
					return nil, err
				}
				if !p.HasApply() {
					return &ownChange{summary: p.Summary()}, nil
				}
				return &ownChange{
					cardText: p.CardText, apply: p.Apply,
					preview: &settingChangePreview{before: p.PreviewBefore(), after: p.PreviewAfter(), note: p.PreviewNote()},
					cardDiff: func(l i18n.Lang) *settings.CardDiff {
						return settings.NewCardDiff(l, []settings.CardDiffGroup{{
							Title: i18n.T(l, "assistant-settings_tool.title_execution_discovered_opt_in"),
							Note:  strings.TrimSpace(p.CardText(l) + "\n" + p.PreviewNote()),
						}})
					},
				}, nil
			}},
		{Setting: settings.ManagerEntry(admissionSettingsKey, getSet), get: s.getAdmission, set: s.setAdmission},
		// Dashboards (#15017, views/pages_tool.go): read only. The owner turns it on in Settings › Assistant; a change from
		// here would be a phone card the card ledger counts as a bug.
		{Setting: settings.ManagerEntry(dashboardsSettingKey, []string{"get"}),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(s.viewsComp().DashboardsOn(ctx)), nil }},
		{Setting: settings.ManagerEntry(todosV2AutoSeenSettingKey, getSet),
			get: func(ctx context.Context) (string, error) { return s.settings(ctx).todosV2AutoSeenMode(), nil },
			set: s.setTodosV2AutoSeen},
		{Setting: settings.ManagerEntry(todosV2PendingReviewSLASettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).todosV2PendingReviewSLAHours()), nil
			},
			set: s.setTodosV2PendingReviewSLAHours},
		{Setting: settings.ManagerEntry(todosV2CanWaitSLASettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).todosV2CanWaitSLAHours()), nil
			},
			set: s.setTodosV2CanWaitSLAHours},
		{Setting: settings.ManagerEntry(todosV2FoldChildrenSettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).todosV2FoldChildrenOn()), nil
			},
			set: s.setTodosV2FoldChildren},
		{Setting: settings.ManagerEntry(todosV2QuietHoursSettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return s.settings(ctx).todosV2QuietHours(), nil
			},
			set: s.setTodosV2QuietHours},
		{Setting: settings.ManagerEntry(todosV2DigestWindowMinutesSettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).todosV2DigestWindowMinutes()), nil
			},
			set: s.setTodosV2DigestWindowMinutes},
		{Setting: settings.ManagerEntry(memoryExtensionStandingSettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.settings(ctx).memoryExtensionStandingBytes()), nil
			},
			set: s.setMemoryExtensionStandingBytes},
		{Setting: settings.ManagerEntry(memoryEntityNonMainSettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.memoryEntityNonMainOn(ctx)), nil
			},
			set: s.setMemoryEntityNonMain},
		{Setting: settings.ManagerEntry(memoryApplicabilitySettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.memoryApplicabilityOn(ctx)), nil
			},
			set: s.setMemoryApplicability},
		{Setting: settings.ManagerEntry(memoryHandoffStandingSettingKey, getSet),
			get: func(ctx context.Context) (string, error) {
				return fmt.Sprint(s.memoryHandoffStandingOn(ctx)), nil
			},
			set: s.setMemoryHandoffStanding},
		s.trustSetting(),
	}
	for _, key := range settings.ModuleSettingKeys {
		own = append(own, bindModuleSetting(s, key))
	}
	own = append(own, ownSetting{Setting: settings.ManagerEntry(settings.RecordingDayAudioUploadKey, getSet), get: settings.RecordingDayAudioUploadGet(s.Store), set: settings.RecordingDayAudioUploadSet(s.Store, adaptSettingsChange, s.settingsChanged)}, ownSetting{Setting: settings.ManagerEntry(settings.MemoryDreamLeadersKey, getSet), get: settings.MemoryDreamLeadersGet(s.Store), set: settings.MemoryDreamLeadersSet(s.Store, adaptSettingsChange, s.settingsChanged)})
	own = append(own, s.inboxRunSettings()...)
	if layout := s.layoutSetting(); layout.Available(ctx) {
		own = append(own, ownSetting{Setting: settings.ManagerEntry(settings.UIPlacementsKey, []string{"get", "set", "reset"}), get: layout.Get,
			change: func(ctx context.Context, action string, v json.RawMessage) (*ownChange, error) {
				edit, err := layout.Prepare(ctx, action, v)
				if err != nil || edit == nil {
					return &ownChange{summary: settings.UIPlacementsKey + " is unchanged"}, err
				}
				before, after, undo := edit.Audit()
				return &ownChange{applyChecksProposal: true, cardText: edit.Card, apply: edit.Apply, proposalDigest: edit.Digest(), layoutRestore: undo,
					stage: func(b *settings.BatchRows) error {
						b.AfterCommit(edit.Publish)
						if folded, sync := edit.BackgroundFold(); sync {
							settings.BatchFrom[Settings, storedSettings](ctx).Fold(func(v *Settings) error { v.MainBackgroundFolded = &folded; return nil })
						}
						return edit.Stage(ctx, b.Replace)
					},
					reversible: &reversibleSetting{before: before, after: after, restoreArgs: undo, customSave: edit.Apply}}, nil
			}})
	}
	own = append(own, urgentCallOwnSettings(s)...)
	own = append(own, s.labsOwnSettings()...)
	if s.managerIdentity() == assistantwire.AssistantID {
		own = append(own, s.webFontSetting("sans"), s.webFontSetting("mono"))
	}
	own = append(own, s.staleTodoOwnSettings()...)
	own = append(own, s.idleAutoRotateSettings(getSet)...)
	own = append(own, s.watchStallSettings(getSet)...)
	own = append(own, intOwnSettings(s, getSet, []string{"done_close_minutes"}, doneclose.CatalogKey, doneclose.Bounds, doneclose.Messages,
		func(v Settings, _ string) int { return doneclose.Value(v.DoneCloseMinutes) },
		func(v *Settings, _ string) **int { return &v.DoneCloseMinutes })...)
	own = append(own, intOwnSettings(s, getSet, triagepace.IntNames, triagepace.CatalogKey, triagepace.IntRange, triagepace.IntKeys,
		func(v Settings, name string) int { return triagepace.IntValue(v.InboxPaceSettings, name) },
		func(v *Settings, name string) **int { return triagepace.Field(&v.InboxPaceSettings, name) })...) // the Inbox's pacing
	own = append(own, intOwnSettings(s, getSet, settings.BudgetIntNames, settings.BudgetCatalogKey, settings.BudgetIntRange, settings.BudgetIntKeys,
		func(v Settings, name string) int { return settings.BudgetIntValue(v.ToolBudgets, name) },
		func(v *Settings, name string) **int { return settings.BudgetIntField(&v.ToolBudgets, name) })...) // compact tool and pinned skill budgets
	return append(own, communicationSetting)
}

// intOwnSettings binds a component's bounded whole-number settings by short name: their catalog key, the range they
// take, their messages (bad, unchanged, change, saved), the value in effect and the stored field.
func intOwnSettings(s *Service, a, names []string, key func(string) string, bounds func(string) (int, int),
	msgs func(string) (string, string, string, string), value func(Settings, string) int, field func(*Settings, string) **int) []ownSetting {
	out := make([]ownSetting, 0, len(names))
	for _, name := range names {
		lo, hi := bounds(name)
		bad, same, ch, sv := msgs(name)
		out = append(out, ownSetting{Setting: settings.ManagerEntry(key(name), a),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(value(s.settings(ctx), name)), nil },
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				return s.setIntSetting(ctx, raw, func(n int) bool { return n >= lo && n <= hi }, bad, value(s.settings(ctx), name), true, same, ch, false,
					func(v *Settings) **int { return field(v, name) }, sv)
			}})
	}
	return out
}

func (s *Service) watchStallSettings(a []string) []ownSetting {
	c := func(ctx context.Context) watchstall.Settings { return s.settings(ctx).Settings }
	guard := ownSetting{Setting: settings.ManagerEntry(watchstall.CatalogKey(watchstall.GuardName), a),
		get: func(ctx context.Context) (string, error) { return fmt.Sprint(watchstall.GuardOn(c(ctx))), nil },
		set: func(ctx context.Context, r json.RawMessage) (*ownChange, error) {
			return s.setBoolSetting(ctx, r, func(ctx context.Context) bool { return watchstall.GuardOn(c(ctx)) }, watchstall.GuardUnchanged,
				func(l i18n.Lang, b, x string) string {
					return i18n.T(l, watchstall.GuardChangeKey, i18n.Args{"before": b, "after": x})
				},
				func(v *Settings) **bool { return &v.WatchStallGuard }, watchstall.GuardApplied)
		}}
	fields := map[string]func(*Settings) **int{"watch_max_wait_minutes": func(v *Settings) **int { return &v.WatchMaxWaitMinutes }, "watch_stall_after_minutes": func(v *Settings) **int { return &v.WatchStallAfterMinutes }, "watch_stall_escalate_minutes": func(v *Settings) **int { return &v.WatchStallEscalateMinutes }}
	return append([]ownSetting{guard}, intOwnSettings(s, a, watchstall.IntNames, watchstall.CatalogKey, watchstall.IntRange, watchstall.IntKeys,
		func(v Settings, name string) int { return watchstall.IntValue(v.Settings, name) }, func(v *Settings, name string) **int { return fields[name](v) })...)
}

func (s *Service) labsOwnSettings() []ownSetting {
	catalog := settings.NewLabCatalog(s.settingsLastGood, s.savedSettings, s.autoApproveReversibleSettings, s.prepareLabsChange, errAssistantSettingsUnread)
	entries := catalog.UI(func(v *Settings) *assistantwire.UILabs { return &v.UILabs })
	entries = append(entries,
		catalog.Bool("timeline_highlights", func(v *Settings) **bool { return &v.TimelineHighlights }, false),
		catalog.Bool("agents_highlights", func(v *Settings) **bool { return &v.AgentsHighlights }, false),
		catalog.Density(func(v *Settings) *string { return &v.VisualAnswersDensity }),
		catalog.Bool("intelligent_ui_v1", func(v *Settings) **bool { return &v.IntelligentUIV1 }, false),
		catalog.Bool("visual_answers_lane2b", func(v *Settings) **bool { return &v.VisualAnswersLane2B }, false),
		catalog.Bool("workspace_checkpoint_rewind", func(v *Settings) **bool { return &v.WorkspaceCheckpointRewind }, false),
		catalog.Approval(func(v *Settings) **bool { return &v.AutoApproveReversibleSettings }),
	)
	result := make([]ownSetting, 0, len(entries))
	for _, entry := range entries {
		result = append(result, settings.BindLab(entry, func(spec assistantwire.Setting, title func(i18n.Lang) string,
			value func(Settings) string, get func(context.Context) (string, error), set func(context.Context, json.RawMessage) (*ownChange, error)) ownSetting {
			return ownSetting{Setting: spec, cardTitle: title, catalogValue: value, get: get, set: set}
		}))
	}
	return result
}

func (s *Service) updateApprovedSetting(ctx context.Context, assign func(*Settings) error, check func(Settings) error, menu *settings.MenuIntent) error {
	_, err := s.updateSettingsSaveChecked(ctx, assign, profileEditOptions{check: check, menu: menu})
	if menu != nil && errors.Is(err, settings.ErrProfileConflict) {
		return approvalops.ErrStale
	}
	return err
}

func (s *Service) prepareLabsChange(lab settings.LabChange[Settings]) (*ownChange, error) {
	if summary, unchanged := lab.Unchanged(); unchanged {
		return &ownChange{summary: summary}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	before, after := lab.Preview()
	broadcast := func(ctx context.Context) { broadcastSettingsChanged(ctx, s) }
	change := &ownChange{decisionClass: proto.DecisionInPerson, applyChecksProposal: true, proposalDigest: lab.Digest(),
		preview: &settingChangePreview{before: before, after: after}, cardText: lab.CardText,
		apply:        lab.Apply(s.updateApprovedSetting, broadcast, s.settingsChanged),
		batchProfile: &reversibleSetting{assign: lab.Assign, applied: lab.Applied(), afterSave: broadcast, menu: lab.Menu()},
	}
	if before, after, current, reversible := lab.Reversible(); reversible {
		change.decisionClass = proto.DecisionOwnerKnows
		change.reversible = &reversibleSetting{before: before, after: after, current: current, assign: lab.Assign, menu: lab.Menu(),
			applied: lab.Applied(), afterSave: broadcast}
	}
	return change, nil
}

func (s *Service) webFontSetting(role string) ownSetting {
	key := "web.fonts." + role
	return ownSetting{Setting: settings.ManagerEntry(key, []string{"get", "set"}),
		get: func(ctx context.Context) (string, error) { return webfonts.Current(ctx, s.store(), key) },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			before, after, apply, err := webfonts.Prepare(ctx, func() webfonts.Store { return s.store() }, role, raw)
			if err != nil {
				return nil, err
			}
			if apply == nil {
				return &ownChange{summary: after}, nil
			}
			return &ownChange{applyChecksProposal: true, apply: apply,
				stage:        func(b *settings.BatchRows) error { b.Put(key, json.RawMessage(after)); return nil },
				batchProfile: &reversibleSetting{applied: after},
				cardText: func(l i18n.Lang) string {
					return i18n.T(l, "assistant-settings_tool."+settingTitles[key]) + " · " + before + " → " + after
				},
				preview: &settingChangePreview{before: before, after: after}}, nil
		}}
}

func (s *Service) managedOwnSettings(ctx context.Context) []ownSetting {
	own := append(s.ownSettings(ctx), s.modelGroupOwnSettings()...)
	return append(own, s.directionOwnSettings(ctx)...)
}

func (s *Service) lookupManagedOwnSetting(ctx context.Context, key string) (ownSetting, bool, error) {
	key = settings.ManagerKey(key)
	for _, setting := range s.managedOwnSettings(ctx) {
		if setting.Key == key {
			return setting, true, nil
		}
	}
	return s.orphanTaskOwnSetting(ctx, key)
}

func (s *Service) checkPersonaSettingLocation(ctx context.Context, call ToolCall, a personaSettingsInput) error {
	cfg := s.settings(ctx)
	return settings.CheckSettingLocation(a.Action, a.Key, call.MachineID, call.SessionID, cfg.Main, cfg.mainRouteMachine(), s.sameMachine, func(id string) bool {
		seat, ok := s.activeSupervisor(ctx, id)
		d, host := s.directionOf(id), s.directionMachine(ctx, cfg, id)
		if call.SessionID != id || !ok || !seat.IsDirection() || d == nil || d.EndedAt != nil || d.Outside != nil ||
			host != "" && !s.sameMachine(call.MachineID, host) {
			return false
		}
		inactive, err := s.inactiveDirectionLeaders(ctx, []string{id})
		return err == nil && len(inactive) == 0
	})
}

func (s *Service) toolPersonaSettings(ctx context.Context, call ToolCall, args json.RawMessage) proto.ToolResult {
	if batchReq, isBatch, err := settings.ParseBatchRequest(args); err != nil {
		return proto.TextResult(fmt.Sprintf("invalid arguments: %v", err), true)
	} else if isBatch {
		call.Arguments = args
		return s.runBatchPersonaSettings(ctx, call, batchReq)
	}
	var a personaSettingsInput
	if err := json.Unmarshal(args, &a); err != nil {
		return proto.TextResult(fmt.Sprintf("invalid arguments: %v", err), true)
	}
	if a.Action == "remove" && len(a.Value) == 0 && a.ID != "" {
		a.Value, _ = json.Marshal(a.ID)
	}
	call.Arguments = args
	return settings.Tool(ctx, settingsHost{s, s}, call, a.Action, func() (proto.ToolResult, bool) {
		return s.managedSettingTool(ctx, call, a)
	})
}

func settingCardTitle(o ownSetting, l i18n.Lang) string {
	if o.cardTitle != nil {
		return o.cardTitle(l)
	}
	if k, ok := settingTitles[o.Key]; ok {
		return i18n.T(l, "assistant-settings_tool."+k)
	}
	return o.Title
}

func (s *Service) batchSettingsHooks(call ToolCall) settings.BatchHooks {
	return settings.NewBatchHooks(
		func(ctx context.Context, req settings.BatchRequest) (context.Context, error) {
			ctx, err := settings.BeginBatch[Settings, storedSettings](models.WithOwnerProfilePlan(ctx), req, s.store(),
				models.BatchRows(req), s.layoutSetting().StorageKey, new(map[string]*direction), s.guardBatchWrite)
			if err != nil {
				return nil, err
			}
			return ctx, s.prefs.profile.PrepareBatchProfile(ctx, req, s.store, withProfileDigest, s.logf, errAssistantSettingsUnread)
		},
		func(ctx context.Context, action, key string, value json.RawMessage) error {
			return s.checkPersonaSettingLocation(ctx, call, personaSettingsInput{Action: action, Key: key, Value: value})
		},
		func(ctx context.Context) (map[string]bool, map[string]settings.TrustHome, error) {
			if s.store() == nil {
				return nil, nil, errors.New("no database on this hub")
			}
			have, err := s.trustedKindsErr(ctx)
			if err != nil {
				return nil, nil, err
			}
			return have, toSettingsTrustHomes(s.trustHomes(ctx)), nil
		},
		func(ctx context.Context, query string) settings.TrustDevice { return s.trustDeviceLookup(ctx)(query) },
		s.machineIDs,
		s.applyTrustBatch,
		s.prepareManagedSettingForBatch,
	).WithAtomicCommit(func(ctx context.Context, trust map[string]bool) (settings.BatchCommit, error) {
		b := settings.BatchFrom[Settings, storedSettings](ctx)
		return b.Prepare(trust, func(ctx context.Context) error {
			_, err := s.updateSettingsSave(ctx, b.Assign, b.Save)
			return err
		}, s.settingsChanged)
	})
}

// Keep the ordinary writers out of their read-modify-write sections during
// the comparison. The database checks concurrent writers on other managers.
func (s *Service) guardBatchWrite(values map[string]any, write func() error) error {
	unlock := s.models().LockBatchWrites(values)
	defer unlock()
	if values[trustSetting] != nil {
		s.tasks.trustMu.Lock()
		defer s.tasks.trustMu.Unlock()
	}
	if values[directionsKey] != nil {
		s.directions.mu.Lock()
		defer s.directions.mu.Unlock()
	}
	if err := write(); err != nil {
		return err
	}
	if values[directionsKey] != nil {
		s.directions.loaded = false
		s.directions.seats.Invalidate()
	}
	return nil
}

func missingManagedSettingErr(key string) error {
	if key == settings.UIPlacementsKey {
		return uiplacementshttp.ErrUnavailable
	}
	if key == settings.RetiredModelLedBundleKey {
		return settings.ErrModelLedBundleRetired
	}
	if _, ok := settings.DirectionPromptID(key); ok {
		return errNoDirection
	}
	if _, ok := directionAutoReviewPolicySettingID(key); ok {
		return errNoDirection
	}
	return settings.MissingModuleSetting(key)
}

func (s *Service) prepareManagedSettingForBatch(ctx context.Context, action, key string, value json.RawMessage, l i18n.Lang) (settings.PreparedSetting, error) {
	o, found, err := s.lookupManagedOwnSetting(ctx, key)
	if err != nil {
		return settings.PreparedSetting{}, err
	}
	if !found {
		if err := missingManagedSettingErr(key); err != nil {
			return settings.PreparedSetting{}, err
		}
		return settings.PreparedSetting{}, errors.New("not a managed built-in setting; use a single persona_settings call")
	}
	if o.toolName != "" && o.toolName != settings.ToolName {
		return settings.PreparedSetting{}, errors.New("must be changed in its own call")
	}
	ch, err := s.prepareOwnSettingAction(ctx, o, action, value)
	if err != nil {
		return settings.PreparedSetting{}, err
	}
	if ch == nil || ch.apply == nil {
		msg := key + " is unchanged"
		if ch != nil && strings.TrimSpace(ch.summary) != "" {
			msg = ch.summary
		}
		return settings.NewPreparedSettingNoop(msg), nil
	}
	if ch.modelProfileWrite {
		ch.stage = s.models().StageProfiles(ctx, ch.profileAfter)
	}
	// A custom single-item save can also provide a checked batch assignment.
	edit := cmp.Or(ch.batchProfile, ch.reversible, &reversibleSetting{})
	settings.BatchFrom[Settings, storedSettings](ctx).Stage(o.Key, ch.stage, edit.assign, edit.applied, edit.afterSave, edit.menu != nil)
	if ch.modelProfileWrite {
		if err := models.AdvanceOwnerProfilePlan(ctx, ch.revision, ch.profileAfter, false); err != nil {
			return settings.PreparedSetting{}, err
		}
	}
	proposal := ch.card(l)
	digest := ch.effectiveDigest(o.Key, action, proposal)
	if ch.revision != nil && ch.modelProfileWrite {
		digest = settingProposalDigest(o.Key, action, digest, fmt.Sprint(*ch.revision))
	}
	sensitive := settings.SensitiveKey(o.Key) || (ch.preview != nil && ch.preview.redacted)
	title := settingCardTitle(o, l)
	cardSummary := proposal
	if sensitive {
		cardSummary = settings.RedactSensitiveSummary(title, action)
	}
	prev := ch.approvalPreview(l, title, "", sensitive)
	entry := settings.NewBatchCardEntry(title, o.Key, action, cardSummary, value, prev, sensitive, digest)
	return settings.NewPreparedSetting(entry, ch.decisionClass, ch.applyChecksProposal, ch.apply).WithLayoutRestore(ch.layoutRestore), nil
}

func (s *Service) runBatchPersonaSettings(ctx context.Context, call ToolCall, req settings.BatchRequest) proto.ToolResult {
	l := s.lang(ctx)
	return settings.RunBatch(ctx, settingsHost{s, s}, call, req, l, "ix_"+randomHex(6), settingCardWait, s.batchSettingsHooks(call),
		func(card proto.Interaction, replacement, denied, unanswered string, plan *settings.BatchPlan) *approvalops.Durable {
			rawBatch, err := settings.MarshalBatchDurable(req)
			if err != nil {
				return nil
			}
			return s.buildAssistantSettingDurable(call, settings.ToolName, settings.BatchAction, "", rawBatch, l, plan.Summary(), plan.Digest(), plan.Sensitive(), false, card, replacement, denied, unanswered)
		})
}

// managedSettingTool binds the settings tool to the manager's setters and exact owner grants.
func (s *Service) managedSettingTool(ctx context.Context, call ToolCall, a personaSettingsInput) (proto.ToolResult, bool) {
	if a.Key == settings.RetiredModelLedBundleKey { // retired with model_led: say so, store nothing
		return proto.TextResult(settings.ErrModelLedBundleRetired.Error(), true), true
	}
	var execution *ownerActionExecution
	if a.Action == "set" || a.Action == "add" || a.Action == "remove" || a.Action == "reset" {
		var err error
		execution, err = s.consumeOwnerBuiltin(ctx, call.MachineID, call.SessionID, settings.ToolName, call.Arguments)
		if err != nil {
			return proto.TextResult(err.Error(), true), true
		}
	}
	fail := func(err error) (proto.ToolResult, bool) {
		if execution != nil {
			_, finishErr := s.finishOwnerBuiltin(ctx, *execution, "", err)
			if finishErr != nil {
				return proto.TextResult(finishErr.Error(), true), true
			}
		}
		return proto.TextResult(err.Error(), true), true
	}
	if err := s.checkPersonaSettingLocation(ctx, call, a); err != nil {
		return fail(err)
	}
	ctx = settingcard.With(ctx, a.Reason, a.UserQuote)
	setting, found, err := s.lookupManagedOwnSetting(ctx, a.Key)
	if err != nil {
		return fail(err)
	}
	if found {
		text, err := s.ownSettingActionExact(ctx, call, setting, a.Action, a.Value, execution)
		if err != nil {
			return proto.TextResult(err.Error(), true), true
		}
		return proto.TextResult(text, false), true
	}
	if execution != nil {
		return fail(fmt.Errorf("%s is no longer a managed built-in setting", a.Key))
	}
	if err := missingManagedSettingErr(a.Key); err != nil {
		return proto.TextResult(err.Error(), true), true
	}
	return proto.ToolResult{}, false
}

// settingCardWait is how long a change's approval card waits for the user before it expires (and changes nothing).
var settingCardWait = 15 * time.Minute

// prepareOwnSettingAction runs a setter's validation without publishing a card or writing anything.
func (s *Service) prepareOwnSettingAction(ctx context.Context, o ownSetting, action string, value json.RawMessage) (*ownChange, error) {
	switch {
	case action == "set" && o.set != nil:
		return o.set(ctx, value)
	case o.change != nil && slices.Contains(o.Actions, action):
		return o.change(ctx, action, value)
	default:
		return nil, fmt.Errorf("%s does not take %q (it takes %s)", o.Key, action, strings.Join(o.Actions, ", "))
	}
}

// ownSettingAction reads one of the assistant's settings, or changes it once the user approves on the phone.
func (s *Service) ownSettingAction(ctx context.Context, call ToolCall, o ownSetting, action string, value json.RawMessage) (string, error) {
	return s.ownSettingActionExact(ctx, call, o, action, value, nil)
}

// ownSettingActionExact executes an optional grant already consumed by toolPersonaSettings. Consuming before setting
// resolution and validation ensures that every failure of an approved item records its position and stops later items.
// Without a grant the ordinary approval path is byte-for-byte unchanged.
func (s *Service) ownSettingActionExact(ctx context.Context, call ToolCall, o ownSetting, action string, value json.RawMessage, execution *ownerActionExecution) (string, error) {
	if action == "get" {
		return o.get(ctx)
	}
	change, err := s.prepareOwnSettingAction(ctx, o, action, value)
	if err != nil {
		if execution != nil {
			return s.finishOwnerBuiltin(ctx, *execution, "", err)
		}
		return "", err
	}
	l := s.lang(ctx)
	proposal := change.card(l)
	expectedDigest := change.effectiveDigest(o.Key, action, proposal)
	sensitive := settings.SensitiveKey(o.Key) || (change.preview != nil && change.preview.redacted)
	title := settingCardTitle(o, l)
	cardSummary := proposal
	if sensitive {
		cardSummary = settings.RedactSensitiveSummary(title, action)
	}
	if execution != nil {
		if change.apply == nil || !ownerChangeMatches(change, cardSummary, expectedDigest, execution.Item) {
			return s.finishOwnerBuiltin(ctx, *execution, "", fmt.Errorf("the setting changed after the batch card was shown: %w", approvalops.ErrStale))
		}
		text, runErr := change.apply(ctx)
		return s.finishOwnerBuiltin(ctx, *execution, text, runErr)
	}
	if change.apply == nil {
		return change.summary, nil // nothing to change
	}
	class := change.decisionClass
	if !class.Valid() {
		class = proto.SettingDecisionClass(o.Key, action, false)
	}
	tier := settings.SettingRiskTier(o.Key, action, sensitive, class == proto.DecisionDirection || class == proto.DecisionOwnerKnows)
	if _, ok := s.fleetStore().(resolvedInteractionInserter); ok && change.reversible != nil && tier == settings.Tier1InternalReversible &&
		!s.autonomousOrchestration(ctx) && s.trustedInternalCaller(ctx, call.MachineID, call.SessionID) {
		source := settings.ReversibleSource(o.Key, s.reversibleSettingsEnabled(ctx), s.hello(ctx).Assistant.InternalFleetAutonomy)
		return s.applyAutomaticReversibleSetting(ctx, call, o.Key, action, source, class, cardSummary, change.reversible)
	}
	card, op := s.buildOwnSettingCardOp(ctx, call, o, action, value, change, l, proposal, expectedDigest, sensitive, cardSummary, title, class, "")
	return settings.Confirm(ctx, settingsHost{s, s}, card, op)
}

func (s *Service) buildOwnSettingCardOp(ctx context.Context, call ToolCall, o ownSetting, action string, value json.RawMessage, change *ownChange, l i18n.Lang, proposal, expectedDigest string, sensitive bool, cardSummary, title string, class proto.DecisionClass, cardID string) (proto.Interaction, approvalops.Operation) {
	toolName := o.toolName
	if toolName == "" {
		toolName = "persona_settings"
	}
	now := time.Now().UTC()
	if cardID == "" {
		cardID = "ix_" + randomHex(6)
	}
	footer := settingcard.Text(ctx, l, title, o.Key, class, sensitive)
	shown := settings.CardToolInput(toolName, o.Key, title, action, value, change.approvalPreview(l, title, footer, sensitive), sensitive)
	card := proto.Interaction{ID: cardID, MachineID: call.MachineID, SessionID: call.SessionID, Kind: proto.IxPermission, ToolName: toolName, Summary: cardSummary + footer, ToolInput: shown, SessionTitle: "Persona", Private: s.justMeNow(call.MachineID, call.SessionID), DecisionClass: class, CreatedAt: now, ExpiresAt: now.Add(settingCardWait)}
	replacement := call.MachineID + "\x00" + call.SessionID + "\x00setting\x00" + o.Key
	deniedText := "The user declined the change: nothing changed."
	unansweredText := prompts.RenderSettingUnanswered()
	op := approvalops.Operation{LayoutRestore: change.layoutRestore, Replacement: replacement, Denied: deniedText, Unanswered: unansweredText, Durable: s.buildAssistantSettingDurable(call, toolName, action, o.Key, value, l, proposal, expectedDigest, sensitive, change.applyChecksProposal, card, replacement, deniedText, unansweredText), Apply: func(ctx context.Context, _ proto.Resolution) (string, error) {
		if change.applyChecksProposal {
			return change.apply(ctx)
		}
		fresh, err := s.prepareOwnSettingAction(ctx, o, action, value)
		if err != nil {
			return "", fmt.Errorf("%w: validate the approved operation against current state: %v", approvalops.ErrNotApplied, err)
		}
		if fresh == nil || fresh.apply == nil {
			return "", approvalops.ErrStale
		}
		freshProposal := fresh.card(l)
		if freshProposal != proposal || fresh.effectiveDigest(o.Key, action, freshProposal) != expectedDigest {
			return "", approvalops.ErrStale
		}
		return fresh.apply(ctx)
	}}
	return card, op
}

func (s *Service) trustedInternalCaller(ctx context.Context, machine, session string) bool {
	caller := s.autonomousCaller(ctx, machine, session)
	return caller.CanAudit() && caller.Role() != assistantwire.AutonomousCallerTrustedSchedule && !s.sessionSpacePolicyBlocked(ctx, machine, session) && s.eligibleInternalCaller(ctx, machine, session)
}
func (s *Service) internalFleetAutonomyCallerOK(ctx context.Context, machine, session string) bool {
	return s.hello(ctx).Assistant.InternalFleetAutonomy && s.eligibleInternalCaller(ctx, machine, session)
}
func (s *Service) eligibleInternalCaller(ctx context.Context, machine, session string) bool {
	space := s.agentCallerSpace(ctx, machine, session)
	if space == "" {
		space, _ = s.selfSpace(ctx, session)
	}
	return cardpolicy.FleetCallerEligible(cardpolicy.NewFleetCallerInput(
		true, machine, session,
		s.machineTrust(ctx, machine), s.schedule().IsUnattended(ctx, machine, session),
		s.isGuest(ctx, machine, session), s.isInboxAgent(session) || s.isInboxModelCall(ctx, machine, session, ""),
		s.isAsideModelCall(ctx, machine, session, ""), s.meetingTurnNow(machine, session), space,
	))
}

func (s *Service) confirmedFleetMachine(ctx context.Context, machine string) bool {
	_, hasDevice := s.device(ctx, machine)
	return cardpolicy.ConfirmedFleetMachine(machine, s.machineTrust(ctx, machine) == nil, hasDevice, s.hello(ctx).Assistant.Machines)
}

func (s *Service) auditFleetAutonomy(ctx context.Context, machine, session, toolName, op, setting, summary string,
	before, after json.RawMessage, restoreTool string, restoreArgs json.RawMessage, class proto.DecisionClass, save func(context.Context) error) error {
	writer, ok := s.fleetStore().(resolvedInteractionInserter)
	if !ok {
		return fmt.Errorf("%w: this store cannot record a reversible decision and outcome", approvalops.ErrNotApplied)
	}
	card := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: machine, SessionID: session,
		Private: s.justMeNow(machine, session), Summary: summary}
	return settings.ApplyReversibleWith(ctx, writer, card, settings.NewReversibleAudit(
		settings.InternalFleetAutonomyKey, toolName, op, setting, before, after, restoreTool, restoreArgs, class,
	), s.logf, save)
}

// applyAutomaticReversibleSetting records through the guarded history writer and saves under the settings owner's lock.
func (s *Service) applyAutomaticReversibleSetting(ctx context.Context, call ToolCall, key, action, switchKey string, class proto.DecisionClass, proposal string, r *reversibleSetting) (string, error) {
	card := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: call.MachineID, SessionID: call.SessionID,
		Private: s.justMeNow(call.MachineID, call.SessionID), Summary: proposal}
	return settings.AutoReversible(ctx, s.fleetStore(), s.logf,
		settings.NewAutoReversibleSave(s.updateApprovedSetting, s.settingsChanged, s.autoApproveReversibleSettings),
		card, key, action, switchKey, class,
		r.toolName, r.operation, r.restoreTool, r.restoreArgs, r.before, r.after, r.checkRaw,
		r.applied, r.customSave, r.afterSave, r.assign, r.current, r.menu)
}

func (s *Service) setCapabilityPinning(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	catalog := func() tooltelemetry.Catalog { return s.capabilityCatalog(ctx) }
	edit, err := s.fleet.telemetry.PreparePinEdit(ctx, raw, s.capabilitySensitivity, catalog)
	if err != nil {
		return nil, err
	}
	before, after, restore := edit.Preview()
	if before == after {
		return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-capabilities.pinning_unchanged")}, nil
	}
	undo := personaSettingsInput{Action: "set", Key: settings.CapabilityPinningKey, Value: reversibleSettingJSON(restore)}
	apply := func(ctx context.Context) (string, error) {
		p, err := s.fleet.telemetry.CommitPinEdit(ctx, edit, s.capabilitySensitivity, func() tooltelemetry.Catalog { return s.capabilityCatalog(ctx) })
		if errors.Is(err, tooltelemetry.ErrPinsChanged) {
			return "", approvalops.ErrStale
		}
		if err != nil {
			return "", err
		}
		s.capabilityPinningChanged(ctx)
		return string(reversibleSettingJSON(map[string]any{"overrides": p.Overrides, "reversible": true, "restore": undo})), nil
	}
	group := func(l i18n.Lang) settings.CardDiffGroup {
		titleKey := "pinning_change"
		if edit.Reset() {
			titleKey = "pinning_reset"
		}
		return settings.CardDiffGroup{Title: i18n.T(l, "assistant-capabilities."+titleKey), Fields: edit.CardFields(l)}
	}
	return &ownChange{applyChecksProposal: true, apply: apply, preview: &settingChangePreview{before: before, after: after},
		cardDiff: func(l i18n.Lang) *settings.CardDiff {
			return settings.NewCardDiff(l, []settings.CardDiffGroup{group(l)})
		},
		cardText: func(l i18n.Lang) string {
			content := group(l)
			lines := []string{content.Title}
			for _, field := range content.Fields {
				lines = append(lines, field.Label+" · "+field.Before+" → "+*field.After)
			}
			return strings.Join(lines, "\n")
		}, reversible: &reversibleSetting{before: json.RawMessage(before), after: json.RawMessage(after), customSave: apply,
			restoreTool: settings.ToolName, restoreArgs: reversibleSettingJSON(undo)}}, nil
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "（无）"
	}
	return s
}

// settingTitles supplies localized titles for approval cards.
var settingTitles = settings.CardTitleKeys

// dashboardsSettingKey is the Dashboards switch as persona_settings names it (Settings.Dashboards, `dashboards` in
// GET/PUT /api/v1/assistant).
const dashboardsSettingKey = "assistant.dashboards"

const (
	todosV2AutoSeenSettingKey            = "assistant.todos_v2_auto_seen"
	todosV2PendingReviewSLASettingKey    = "assistant.todos_v2_pending_review_sla_hours"
	todosV2CanWaitSLASettingKey          = "assistant.todos_v2_can_wait_sla_hours"
	todosV2FoldChildrenSettingKey        = "assistant.todos_v2_fold_children"
	todosV2QuietHoursSettingKey          = "assistant.todos_v2_quiet_hours"
	todosV2DigestWindowMinutesSettingKey = "assistant.todos_v2_digest_window_minutes"
	memoryExtensionStandingSettingKey    = "assistant.memory_extension_standing_bytes"
	memoryEntityNonMainSettingKey        = "assistant.memory_entity_non_main"
	memoryApplicabilitySettingKey        = "assistant.memory_applicability"
	memoryHandoffStandingSettingKey      = "assistant.memory_handoff_standing"
)

// memoryExtensionStandingBytesInvalid is the refusal of a standing budget that is not one of
// memoryExtensionStandingOptions, from PUT /api/v1/assistant and persona_settings alike.
const memoryExtensionStandingBytesInvalid = "memory_extension_standing_bytes must be 4096, 8192, 16384 or 32768 (bytes: 4 KB, 8 KB, 16 KB or 32 KB)"

// clipped is a value as the card shows it, in l.
func clipped(l i18n.Lang, s string) string {
	return settings.ClipCardValue(l, s)
}

func (s *Service) setIdleAutoCompact(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var value *bool
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return nil, i18n.Err("assistant-settings_tool.bad_idle_auto_compact")
	}
	return s.setBoolSetting(ctx, raw, s.idleAutoCompact, i18n.T(s.lang(ctx), "assistant-settings_tool.idle_auto_compact_unchanged"), func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_idle_auto_compact", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.IdleAutoCompact },
		"Idle compaction setting saved (%v).")
}

func (s *Service) setIntSetting(ctx context.Context, raw json.RawMessage, valid func(int) bool, badKey string, before int, unchanged bool, unchangedKey, changeKey string, tokenFormat bool, field func(*Settings) **int, savedKey string) (*ownChange, error) {
	var in *int // null is no number, not zero
	if err := json.Unmarshal(raw, &in); err != nil || in == nil || !valid(*in) {
		return nil, i18n.Err(badKey)
	}
	value := *in
	if unchanged && value == before {
		return &ownChange{summary: i18n.T(s.lang(ctx), unchangedKey)}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		if tokenFormat {
			return i18n.T(l, changeKey, i18n.Args{"before": i18n.TokenCount(int64(before)), "after": i18n.TokenCount(int64(value))})
		}
		return i18n.T(l, changeKey, i18n.Args{"before": before, "after": value})
	}, apply: func(ctx context.Context) (string, error) {
		if _, err := s.updateSettings(ctx, func(v *Settings) error { *field(v) = &value; return nil }); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		return i18n.T(s.lang(ctx), savedKey), nil
	}, reversible: s.settingsReversible(ctx, before, value, func(v Settings) any { return *field(&v) },
		func(v *Settings) error { *field(v) = &value; return nil }, i18n.T(s.lang(ctx), savedKey), nil)}, nil
}

func (s *Service) setIdleAutoCompactMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, func(v int) bool { return v >= idlecompact.MinMinutes && v <= idlecompact.MaxMinutes },
		"assistant-settings_tool.bad_idle_auto_compact_minutes", s.idleAutoCompactMinutes(ctx), true, "assistant-settings_tool.idle_auto_compact_unchanged", "assistant-settings_tool.change_idle_auto_compact_minutes", false,
		func(v *Settings) **int { return &v.IdleAutoCompactMinutes }, "assistant-settings_tool.idle_auto_compact_saved")
}

func (s *Service) setIdleAutoCompactTokens(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	// Saving the default is a change while unset: a saved value is also the main chat's release-time threshold.
	return s.setIntSetting(ctx, raw, func(v int) bool { return v >= idlecompact.MinTokens && v <= idlecompact.MaxTokens },
		"assistant-settings_tool.bad_idle_auto_compact_tokens", s.idleAutoCompactTokens(ctx), s.settings(ctx).IdleAutoCompactTokens != nil, "assistant-settings_tool.idle_auto_compact_unchanged", "assistant-settings_tool.change_idle_auto_compact_tokens", true,
		func(v *Settings) **int { return &v.IdleAutoCompactTokens }, "assistant-settings_tool.idle_auto_compact_saved")
}

func (s *Service) setMainAutoCompactTokens(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var n *int
	if err := json.Unmarshal(raw, &n); err != nil || n == nil || !validMainAutoCompactTokens(*n) {
		return nil, i18n.Err("assistant-settings_tool.bad_main_auto_compact_tokens")
	}
	value := *n
	before := s.mainAutoCompactTokens(ctx)
	if value == before {
		return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-settings_tool.main_auto_compact_tokens_unchanged")}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	label := func(l i18n.Lang, v int) string {
		if v == 0 {
			return i18n.T(l, "assistant-settings_tool.main_auto_compact_tokens_default")
		}
		return i18n.T(l, "assistant-settings_tool.main_auto_compact_tokens_value", i18n.Args{"tokens": i18n.TokenCount(int64(v))})
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_main_auto_compact_tokens", i18n.Args{"before": label(l, before), "after": label(l, value)})
	}, apply: func(ctx context.Context) (string, error) {
		if _, err := s.updateSettings(ctx, func(v *Settings) error {
			if value == 0 {
				v.MainAutoCompactTokens = nil
			} else {
				v.MainAutoCompactTokens = &value
			}
			return nil
		}); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		return i18n.T(s.lang(ctx), "assistant-settings_tool.main_auto_compact_tokens_saved"), nil
	}, reversible: s.settingsReversible(ctx, before, value, func(v Settings) any { return v.MainAutoCompactTokens },
		func(v *Settings) error {
			if value == 0 {
				v.MainAutoCompactTokens = nil
			} else {
				v.MainAutoCompactTokens = &value
			}
			return nil
		}, i18n.T(s.lang(ctx), "assistant-settings_tool.main_auto_compact_tokens_saved"), nil)}, nil
}

func (s *Service) setMainAutoCompactTurnEnd(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var value *bool
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return nil, i18n.Err("assistant-settings_tool.bad_main_auto_compact_turn_end")
	}
	return s.setBoolSetting(ctx, raw, s.mainAutoCompactTurnEnd, i18n.T(s.lang(ctx), "assistant-settings_tool.main_auto_compact_turn_end_unchanged"), func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_main_auto_compact_turn_end", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MainAutoCompactTurnEnd },
		i18n.T(s.lang(ctx), "assistant-settings_tool.main_auto_compact_turn_end_saved"))
}

func (s *Service) setAgyIdleAutoCompact(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var value *bool
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return nil, i18n.Err("assistant-settings_tool.bad_agy_idle_auto_compact")
	}
	before := s.agyIdleAutoCompact(ctx)
	change, err := s.setBoolSetting(ctx, raw, s.agyIdleAutoCompact, i18n.T(s.lang(ctx), "assistant-settings_tool.agy_idle_auto_compact_unchanged"), func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_agy_idle_auto_compact", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.AgyIdleAutoCompact },
		"Antigravity idle compaction setting saved (%v).")
	if err == nil && change != nil && change.apply != nil {
		orig := change.apply
		after := *value
		logChange := func(context.Context) {
			if before != after {
				s.logf("assistant: agy_idle_auto_compact changed: %v -> %v (via persona_settings)", before, after)
			}
		}
		change.apply = func(ctx context.Context) (string, error) {
			out, aerr := orig(ctx)
			if aerr == nil {
				logChange(ctx)
			}
			return out, aerr
		}
		if change.reversible != nil {
			change.reversible.afterSave = logChange
		}
	}
	return change, err
}

func (s *Service) setAgyIdleAutoCompactMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, assistantwire.AgyIdleMinutesValid,
		"assistant-settings_tool.bad_agy_idle_auto_compact_minutes", s.agyIdleAutoCompactMinutes(ctx), true, "assistant-settings_tool.agy_idle_auto_compact_unchanged", "assistant-settings_tool.change_agy_idle_auto_compact_minutes", false,
		func(v *Settings) **int { return &v.AgyIdleAutoCompactMinutes }, "assistant-settings_tool.agy_idle_auto_compact_saved")
}

func (s *Service) setAgyIdleAutoCompactTokens(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, assistantwire.AgyIdleTokensValid,
		"assistant-settings_tool.bad_agy_idle_auto_compact_tokens", s.agyIdleAutoCompactTokens(ctx), true, "assistant-settings_tool.agy_idle_auto_compact_unchanged", "assistant-settings_tool.change_agy_idle_auto_compact_tokens", true,
		func(v *Settings) **int { return &v.AgyIdleAutoCompactTokens }, "assistant-settings_tool.agy_idle_auto_compact_saved")
}

func (s *Service) setIdleReleaseMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, func(v int) bool { return v >= idlecompact.MinReleaseMinutes && v <= idlecompact.MaxReleaseMinutes },
		"assistant-settings_tool.bad_idle_release_minutes", s.idleReleaseMinutes(ctx), true, "assistant-settings_tool.idle_release_unchanged", "assistant-settings_tool.change_idle_release_minutes", false,
		func(v *Settings) **int { return &v.IdleReleaseMinutes }, "assistant-settings_tool.idle_release_saved")
}

func (s *Service) setNotes(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var text string
	if err := json.Unmarshal(v, &text); err != nil {
		return nil, errors.New("value must be a string")
	}
	text = strings.TrimSpace(text)
	before := s.notes(ctx)
	if text == before {
		return &ownChange{summary: "关于我没有变化"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	shownBefore, shownAfter := settings.ChangedExcerpt(before, text)
	assign := func(v *Settings) error {
		current := s.hello(ctx).OwnerNotes
		if v.Notes != nil {
			current = *v.Notes
		}
		if strings.TrimSpace(current) != before {
			return fmt.Errorf("%w: assistant.notes changed concurrently", approvalops.ErrStale)
		}
		v.Notes = &text
		return nil
	}
	applyFn := func(ctx context.Context) (string, error) {
		if _, err := s.updateSettings(ctx, assign); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		return "关于我 updated; new conversations read it (this one keeps what it started with).", nil
	}
	return &ownChange{
		preview:        &settingChangePreview{before: before, after: text},
		proposalDigest: settingProposalDigest("assistant.notes", "set", before, text),
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_notes", i18n.Args{"before": clipped(l, shownBefore), "after": clipped(l, shownAfter)})
		},
		apply: applyFn,
		reversible: &reversibleSetting{
			before:     reversibleSettingJSON(before),
			after:      reversibleSettingJSON(text),
			assign:     assign,
			customSave: applyFn,
		},
	}, nil
}

func sidebarDerivedNavSetting(s *Service, actions []string) ownSetting {
	base := s.offByDefaultBoolSetting("assistant.sidebar_derived_nav", "assistant-settings_tool.change_sidebar_derived_nav", actions,
		func(v *Settings) **bool { return &v.SidebarDerivedNav })
	origSet := base.set
	base.set = func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
		ch, err := origSet(ctx, raw)
		if err != nil || ch == nil || ch.apply == nil {
			return ch, err
		}
		origApply := ch.apply
		ch.apply = func(ctx context.Context) (string, error) {
			out, err := origApply(ctx)
			if err == nil {
				broadcastSettingsChanged(ctx, s)
			}
			return out, err
		}
		if ch.reversible != nil {
			origAfter := ch.reversible.afterSave
			ch.reversible.afterSave = func(ctx context.Context) {
				if origAfter != nil {
					origAfter(ctx)
				}
				broadcastSettingsChanged(ctx, s)
			}
		}
		return ch, nil
	}
	return base
}

func broadcastSettingsChanged(ctx context.Context, s *Service) {
	s.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{
		Type: assistantwire.SettingsChangedEventType, Manager: assistantwire.ManagerID(s.managerIdentity()),
	})
}

// setBoolSetting changes one of the assistant's on/off settings: v is the new value, current reads it, unchanged is
// the summary when v is what it already is, card the approval card's text (before → after, each "on" or "off" in the
// card's language), field where Settings keeps it, and applied the tool's answer once it is (a format of the value).
func (s *Service) setBoolSetting(ctx context.Context, v json.RawMessage, current func(context.Context) bool, unchanged string,
	card func(l i18n.Lang, before, after string) string, field func(*Settings) **bool, applied string) (*ownChange, error) {
	return s.setBoolSettingWith(ctx, v, current, unchanged, card, func(v Settings) any { return *field(&v) }, func(v *Settings, on bool) { *field(v) = &on }, applied)
}

// setBoolSettingWith is setBoolSetting for a setting kept some other way than a *bool (write stores on).
func (s *Service) setBoolSettingWith(ctx context.Context, v json.RawMessage, current func(context.Context) bool, unchanged string,
	card func(l i18n.Lang, before, after string) string, read func(Settings) any, write func(v *Settings, on bool), applied string) (*ownChange, error) {
	var on bool
	if err := json.Unmarshal(v, &on); err != nil {
		return nil, errors.New("value must be true or false")
	}
	before := current(ctx)
	if on == before {
		return &ownChange{summary: unchanged}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	return &ownChange{cardText: func(l i18n.Lang) string { return card(l, i18n.T(l, word[before]), i18n.T(l, word[on])) },
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { write(v, on); return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf(applied, on), nil
		},
		reversible: s.settingsReversible(ctx, before, on, read, func(v *Settings) error { write(v, on); return nil }, fmt.Sprintf(applied, on), nil),
	}, nil
}

// setReversibleBoolSetting is deliberately separate from setBoolSetting: only the two display-only candidates accept
// null as raw unset, and only while the administrator switch is on. Switch-on changes compare raw state so an explicit
// default and unset remain exactly restorable even when their effective values match. Switch-off keeps the legacy
// decoder (including null as false) and effective-value no-op.
func (s *Service) setReversibleBoolSetting(ctx context.Context, v json.RawMessage, defaultValue bool,
	current func(context.Context) bool, unchanged string, card func(l i18n.Lang, before, after string) string,
	field func(*Settings) **bool, applied string) (*ownChange, error) {
	auto := s.reversibleSettingsEnabled(ctx) || s.hello(ctx).Assistant.InternalFleetAutonomy
	var next *bool
	if err := json.Unmarshal(v, &next); err != nil {
		return nil, errors.New("value must be true or false")
	}
	if next == nil && !auto {
		next = new(bool) // encoding/json historically decoded null into a non-pointer false for these two settings.
	}
	before := current(ctx)
	after := defaultValue
	if next != nil {
		after = *next
	}
	saved := s.settings(ctx)
	beforeRaw := reversibleSettingJSON(*field(&saved))
	if auto {
		if bytes.Equal(beforeRaw, reversibleSettingJSON(next)) {
			return &ownChange{summary: unchanged}, nil
		}
	} else if after == before {
		return &ownChange{summary: unchanged}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	return &ownChange{
		cardText: func(l i18n.Lang) string { return card(l, i18n.T(l, word[before]), i18n.T(l, word[after])) },
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { *field(v) = next; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf(applied, after), nil
		},
		reversible: &reversibleSetting{
			before: beforeRaw,
			after:  reversibleSettingJSON(next),
			current: func(v Settings) json.RawMessage {
				return reversibleSettingJSON(*field(&v))
			},
			assign:  func(v *Settings) error { *field(v) = next; return nil },
			applied: fmt.Sprintf(applied, after),
		},
	}, nil
}

func (s *Service) setDaemonAlertTargets(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	change, err := daemonalert.PrepareTargetsSetting(raw, s.settings(ctx).DaemonAlertTargets, s.lang(ctx))
	if err != nil {
		return nil, err
	}
	if change.Unchanged() {
		return &ownChange{summary: change.Summary()}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	targets := change.Targets()
	assign := func(v *Settings) error { v.DaemonAlertTargets = targets; return nil }
	return &ownChange{
		cardText: change.CardText,
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, assign); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return change.Applied(), nil
		},
	}, nil
}

func (s *Service) setMainTasksQuiet(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.mainTasksQuiet, "「主对话派的任务只在主对话里通知」没有变化", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_main_tasks_quiet", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MainTasksQuiet },
		"assistant.main_tasks_quiet is %v for tasks opened from now on (existing ones keep theirs).")
}

func (s *Service) setSupervisedTasksQuietUnread(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var value *bool
	if err := json.Unmarshal(v, &value); err != nil || value == nil {
		return nil, i18n.Err("assistant-settings_tool.bad_supervised_tasks_quiet_unread")
	}
	return s.setBoolSetting(ctx, v, s.supervisedTasksQuietUnread, i18n.T(s.lang(ctx), "assistant-settings_tool.supervised_tasks_quiet_unread_unchanged"), func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_supervised_tasks_quiet_unread", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.SupervisedTasksQuietUnread },
		"assistant.supervised_tasks_quiet_unread is %v now.")
}

func (s *Service) setExtensionInstructionsMode(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	mode, err := instprep.ParseExtensionInstructionsModeSetting(raw)
	if err != nil {
		return nil, err
	}
	before := instprep.NormalizeExtensionInstructionsMode(s.settings(ctx).ExtensionInstructionsMode)
	if mode == before {
		return &ownChange{summary: settings.ExtensionInstructionsModeKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, fmt.Errorf("no database on this manager")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_extension_instructions_mode", i18n.Args{"before": before, "after": mode})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.ExtensionInstructionsMode = mode; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return settings.ExtensionInstructionsModeKey + " is " + mode, nil
		},
	}, nil
}

func (s *Service) offByDefaultBoolSetting(key, changeKey string, actions []string, field func(*Settings) **bool) ownSetting {
	current := func(ctx context.Context) bool {
		v := s.settings(ctx)
		return autonomy.BoolSetting(v.OrchestrationPolicy, key, *field(&v))
	}
	return ownSetting{
		Setting: dispatchcatalog.ManagerEntry(key, actions),
		get:     func(ctx context.Context) (string, error) { return fmt.Sprint(current(ctx)), nil },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				return nil, errors.New("value must be true or false")
			}
			return s.setBoolSetting(ctx, raw, current, key+" is unchanged", func(l i18n.Lang, before, after string) string {
				return i18n.T(l, changeKey, i18n.Args{"before": before, "after": after})
			}, field, key+" is %v.")
		},
	}
}

// conversationTopicsContextOn reports whether open conversation topics are added to the model's context (#24589).
func (s *Service) conversationTopicsContextOn(ctx context.Context) bool {
	return settings.BoolOn(s.settings(ctx).ConversationTopicsContext)
}

func (s *Service) conversationTopicsAutoOn(ctx context.Context) bool {
	return settings.BoolOn(s.settings(ctx).ConversationTopicsAuto)
}

const approvalPlainExplainKey = "assistant.approval_plain_explain"

func (s *Service) approvalPlainExplainOn(ctx context.Context) bool {
	on := s.settings(ctx).ApprovalPlainExplain
	return on != nil && *on
}

func (s *Service) promptWorkerSlimOn(ctx context.Context) bool {
	return s.settings(ctx).promptWorkerSlimOn()
}

// promptSlimSetting is one of the three prompt-slimming switches, or another switch of their form. Its effective value is the saved one, or on under
// autonomous (autonomy.PromptSlimSetting), and get says which. set works on the saved value alone: under autonomous
// a change is stored even though the effective value stays on, and it takes effect once the tier is guided
// again. A tier change never rewrites what is saved.
func (s *Service) promptSlimSetting(key, changeKey string, actions []string, field func(*Settings) **bool) ownSetting {
	return ownSetting{
		Setting: settings.ManagerEntry(key, actions),
		get:     func(ctx context.Context) (string, error) { return s.promptSlimStatus(ctx, field), nil },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				if key == settings.PromptWorkerSlimKey {
					return nil, i18n.Err("assistant-settings_tool.bad_prompt_worker_slim")
				}
				return nil, errors.New("value must be true or false")
			}
			stored := func(ctx context.Context) bool { v := s.settings(ctx); return settings.BoolOn(*field(&v)) }
			applied, autonomous := key+" is stored as %v.", s.autonomousOrchestration(ctx)
			if autonomous {
				applied += " It stays in effect (true) while " + orchestrationPolicyKey + " is autonomous, and the stored value applies once it is guided again."
			}
			unchanged := key + " is unchanged"
			if key == settings.PromptWorkerSlimKey {
				unchanged = i18n.T(s.lang(ctx), "assistant-settings_tool.prompt_worker_slim_unchanged")
			}
			unchanged += " (" + s.promptSlimStatus(ctx, field) + ")"
			return s.setBoolSetting(ctx, raw, stored, unchanged, func(l i18n.Lang, before, after string) string {
				card := i18n.T(l, changeKey, i18n.Args{"before": before, "after": after})
				if autonomous {
					card += " " + i18n.T(l, "assistant-settings_tool.prompt_slim_stored_under_autonomous")
				}
				return card
			}, field, applied)
		},
	}
}

// promptDirectSetting is assistant.prompt_direct (docs/assistant/assistant.md "Prompt profiles"): its effective value is
// on under autonomous unless false is stored, and off under guided (autonomy.PromptDirectSetting); get says which. set
// works on the stored value, where unset reads as true, so storing false under guided is a real change that applies once
// the tier is autonomous.
func (s *Service) promptDirectSetting(actions []string) ownSetting {
	stored := func(ctx context.Context) bool { v := s.settings(ctx); return v.PromptDirect == nil || *v.PromptDirect }
	status := func(ctx context.Context) string {
		v := s.settings(ctx)
		return autonomy.PromptDirectStatus(v.OrchestrationPolicy, v.PromptDirect)
	}
	return ownSetting{
		Setting: settings.ManagerEntry(settings.PromptDirectKey, actions),
		get:     func(ctx context.Context) (string, error) { return status(ctx), nil },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				return nil, errors.New("value must be true or false")
			}
			applied := settings.PromptDirectKey + " is stored as %v."
			if !s.autonomousOrchestration(ctx) {
				applied += " It has no effect until " + orchestrationPolicyKey + " is autonomous."
			}
			return s.setBoolSetting(ctx, raw, stored, settings.PromptDirectKey+" is unchanged ("+status(ctx)+")",
				func(l i18n.Lang, before, after string) string {
					return i18n.T(l, "assistant-settings_tool.change_prompt_direct", i18n.Args{"before": before, "after": after})
				}, func(v *Settings) **bool { return &v.PromptDirect }, applied)
		},
	}
}

func (s *Service) promptSlimStatus(ctx context.Context, field func(*Settings) **bool) string {
	v := s.settings(ctx)
	return autonomy.PromptSlimStatus(v.OrchestrationPolicy, *field(&v))
}

func (s *Service) setApprovalMirrorMain(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.approvalMirrorMain, "assistant.approval_mirror_main is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_approval_mirror_main", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.ApprovalMirrorMain },
		"assistant.approval_mirror_main is %v for new cards.")
}

func (s *Service) setStartRequestedTasks(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.startRequestedTasks, "「我在对话里说过的，直接开始」没有变化", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_start_requested_tasks", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.StartRequestedTasks },
		"assistant.start_requested_tasks is %v for plans from now on.")
}

func (s *Service) setTaskWorkspacePreference(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || !validWorkspacePreference(value) {
		return nil, fmt.Errorf("value must be prefer-existing or prefer-new")
	}
	before := s.taskWorkspacePreference(ctx)
	if before == value {
		return &ownChange{summary: "assistant.task_workspace_preference is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, fmt.Errorf("no database on this manager")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_task_workspace_preference", i18n.Args{"before": before, "after": value})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.TaskWorkspacePreference = value; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return "assistant.task_workspace_preference is " + value + " for new task plans", nil
		},
		reversible: s.settingsReversible(ctx, before, value, func(v Settings) any { return v.TaskWorkspacePreference },
			func(v *Settings) error { v.TaskWorkspacePreference = value; return nil },
			"assistant.task_workspace_preference is "+value+" for new task plans", nil),
	}, nil
}

func (s *Service) setMainBackgroundFolded(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setReversibleBoolSetting(ctx, v, true, s.mainBackgroundFolded, "assistant.main_background_folded is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_main_background_folded", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MainBackgroundFolded },
		"assistant.main_background_folded is %v; the apps redraw the main conversation with it.")
}

func (s *Service) boolSettingRow(key, cardKey string, field func(*Settings) **bool, applied string) ownSetting {
	read := func(ctx context.Context) bool { cur := s.settings(ctx); return settings.BoolOn(*field(&cur)) }
	return ownSetting{
		Setting: settings.ManagerEntry(key, []string{"get", "set"}),
		get:     func(ctx context.Context) (string, error) { return fmt.Sprint(read(ctx)), nil },
		set: func(ctx context.Context, v json.RawMessage) (*ownChange, error) {
			return s.setBoolSetting(ctx, v, read, key+" is unchanged", func(l i18n.Lang, before, after string) string {
				return i18n.T(l, "assistant-settings_tool."+cardKey, i18n.Args{"before": before, "after": after})
			}, field, applied)
		},
	}
}

func (s *Service) setRecentTaskChats(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setReversibleBoolSetting(ctx, v, false, s.recentTaskChats, "assistant.recent_task_chats is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_recent_task_chats", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.RecentTaskChats },
		"assistant.recent_task_chats is %v; the apps' sidebar Recent follows it on every device.")
}

func (s *Service) setKBTopics(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.kbTopics, "assistant.kb_topics is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_kb_topics", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.KBTopics },
		"assistant.kb_topics is %v from the knowledge base's next round on.")
}

// parseRetentionDays reads a retention value of persona_settings: 0 or "forever", or 1–3650 days.
func parseRetentionDays(v json.RawMessage) (int, bool) {
	var word string
	if json.Unmarshal(v, &word) == nil && strings.EqualFold(strings.TrimSpace(word), "forever") {
		return 0, true
	}
	var days int
	if strings.TrimSpace(string(v)) == "null" || json.Unmarshal(v, &days) != nil || !recordingDaysValid(&days, false) {
		return 0, false
	}
	return days, true
}

// setRecordingAudioDays changes recording_audio_days (also the old recording_days): the phone's window.
func (s *Service) setRecordingAudioDays(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setRecordingRetention(ctx, v, s.recordingAudioDays(ctx), "assistant.recording_audio_days",
		"change_recording_audio_days", func(v *Settings, days *int) { v.RecordingAudioDays = days },
		"the phone deletes its own recordings older than that")
}

// setRecordingTextDays changes recording_text_days: how long the knowledge base keeps a recording's text.
func (s *Service) setRecordingTextDays(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setRecordingRetention(ctx, v, s.recordingTextDays(ctx), "assistant.recording_text_days",
		"change_recording_text_days", func(v *Settings, days *int) { v.RecordingTextDays = days },
		"recording text older than that leaves the knowledge base")
}

func (s *Service) setRecordingRetention(ctx context.Context, v json.RawMessage, before int, key, card string,
	save func(*Settings, *int), effect string) (*ownChange, error) {
	days, ok := parseRetentionDays(v)
	if !ok {
		return nil, i18n.Err("assistant-profile.bad_recording_days")
	}
	if days == before {
		return &ownChange{summary: key + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool."+card, i18n.Args{"before": minutesDaysLabel(l, before), "after": minutesDaysLabel(l, days)})
	},
		batchProfile: &reversibleSetting{assign: func(v *Settings) error { save(v, &days); return nil }, afterSave: func(context.Context) { s.knowledge.Wake() }},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { save(v, &days); return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.knowledge.Wake() // a shorter retention prunes now
			if days == 0 {
				return key + " is forever: nothing is deleted for its age.", nil
			}
			return fmt.Sprintf("%s is %d days: %s.", key, days, effect), nil
		}}, nil
}

// minutesDaysLabel spells out the forever sentinel instead of showing a misleading zero-day retention.
func minutesDaysLabel(l i18n.Lang, days int) string {
	if days == 0 {
		return i18n.T(l, "assistant-settings_tool.minutes_forever")
	}
	return i18n.T(l, "assistant-settings_tool.minutes_days_value", i18n.Args{"days": days})
}

// setMinutesDays compares the saved setting, not its recording_text_days floor. A finite value below that floor is
// saved for when recording_text_days becomes shorter. Unset and 0 both mean forever; the card names the effective before/after.
func (s *Service) setMinutesDays(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var days int
	var word string
	forever := json.Unmarshal(v, &word) == nil && strings.EqualFold(strings.TrimSpace(word), "forever")
	if !forever && (strings.TrimSpace(string(v)) == "null" || json.Unmarshal(v, &days) != nil || days < minMinutesDays || days > maxMinutesDays) {
		return nil, i18n.Err("assistant-profile.bad_minutes_days")
	}
	cur := s.settings(ctx)
	saved, recording := minutesDaysSetting(cur), recordingTextDaysOf(cur)
	before, after := kb.MinutesDaysFor(saved, recording), kb.MinutesDaysFor(days, recording)
	args := func(l i18n.Lang) i18n.Args {
		return i18n.Args{"before": minutesDaysLabel(l, before), "after": minutesDaysLabel(l, after),
			"saved": minutesDaysLabel(l, days), "previous": minutesDaysLabel(l, saved)}
	}
	if days == saved {
		return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-settings_tool.minutes_unchanged", args(s.lang(ctx)))}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		if after == before {
			return i18n.T(l, "assistant-settings_tool.change_minutes_days_saved", args(l))
		}
		return i18n.T(l, "assistant-settings_tool.change_minutes_days", args(l))
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MinutesDays = &days; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.knowledge.Wake() // a shorter retention prunes now
			return i18n.T(s.lang(ctx), "assistant-settings_tool.minutes_applied", args(s.lang(ctx))), nil
		}}, nil
}

// setMeetingAttendanceDefault changes the role meeting recordings pre-select; the card names the roles in the
// user's language.
func (s *Service) setMeetingAttendanceDefault(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var role string
	if err := json.Unmarshal(v, &role); err != nil || !slices.Contains(meetingRoles, strings.TrimSpace(role)) {
		return nil, errors.New("value must be off, listener or participant")
	}
	role = strings.TrimSpace(role)
	before := s.meetingAttendanceDefault(ctx)
	if role == before {
		return &ownChange{summary: "assistant.meeting_attendance_default is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	name := func(l i18n.Lang, role string) string { return i18n.T(l, "assistant-settings_tool.meeting_role_"+role) }
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_meeting_attendance_default", i18n.Args{"before": name(l, before), "after": name(l, role)})
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MeetingAttendanceDefault = &role; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.meeting_attendance_default is %s for meeting recordings started from now on.", role), nil
		}}, nil
}

func (s *Service) setDeliveryGate(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var gate string
	if err := json.Unmarshal(v, &gate); err != nil || !slices.Contains(deliveryGates, gate) {
		return nil, errors.New("value must be off, merged or live")
	}
	before := s.deliveryGate(ctx)
	if gate == before {
		return &ownChange{summary: "assistant.delivery_gate is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	name := func(l i18n.Lang, tier string) string { return i18n.T(l, "assistant-settings_tool.delivery_gate_"+tier) }
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_delivery_gate", i18n.Args{"before": name(l, before), "after": name(l, gate)})
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				v.DeliveryGate = &gate
				v.DoneNeedsDelivery = nil
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.delivery_gate is %s from the next judgment and review on.", gate), nil
		},
		reversible: s.settingsReversible(ctx, before, gate, func(v Settings) any { return [2]any{v.DeliveryGate, v.DoneNeedsDelivery} },
			func(v *Settings) error { v.DeliveryGate = &gate; v.DoneNeedsDelivery = nil; return nil },
			fmt.Sprintf("assistant.delivery_gate is %s from the next judgment and review on.", gate), nil),
	}, nil
}

func (s *Service) setDoneNeedsDelivery(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var onPtr *bool
	if err := json.Unmarshal(v, &onPtr); err != nil || onPtr == nil {
		return nil, errors.New("value must be true or false")
	}
	on := *onPtr
	target := deliveryGateOff
	if on {
		target = deliveryGateLive
	}
	beforeGate := s.deliveryGate(ctx)
	if beforeGate == target {
		return &ownChange{summary: "「上线并实测才算做完」没有变化"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	beforeBool := beforeGate == deliveryGateLive
	rev := s.settingsReversible(ctx, beforeBool, on, func(v Settings) any { return [2]any{v.DeliveryGate, v.DoneNeedsDelivery} },
		func(v *Settings) error { v.DoneNeedsDelivery = &on; v.DeliveryGate = nil; return nil },
		fmt.Sprintf("assistant.done_needs_delivery is %v from the next judgment and task on.", on), nil)
	if beforeGate == deliveryGateMerged {
		rev.restoreArgs = reversibleSettingJSON(map[string]any{"action": "set", "key": settings.DeliveryGateKey, "value": beforeGate})
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		if beforeGate == deliveryGateMerged && !on {
			return i18n.T(l, "assistant-settings_tool.change_delivery_gate", i18n.Args{
				"before": i18n.T(l, "assistant-settings_tool.delivery_gate_"+beforeGate),
				"after":  i18n.T(l, "assistant-settings_tool.delivery_gate_"+target),
			})
		}
		return i18n.T(l, "assistant-settings_tool.change_done_needs_delivery", i18n.Args{
			"before": i18n.T(l, word[beforeBool]),
			"after":  i18n.T(l, word[on]),
		})
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				v.DoneNeedsDelivery = &on
				v.DeliveryGate = nil
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.done_needs_delivery is %v from the next judgment and task on.", on), nil
		},
		reversible: rev,
	}, nil
}

func (s *Service) setReviewSamplePercent(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var pct int
	if err := json.Unmarshal(v, &pct); err != nil || pct < 0 || pct > 100 {
		return nil, errors.New("value must be a whole number, 0–100")
	}
	before := s.reviewSamplePercent(ctx)
	if pct == before {
		return &ownChange{summary: "assistant.review_sample_percent is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_review_sample_percent", i18n.Args{"before": before, "after": pct})
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.ReviewSamplePercent = &pct; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.review_sample_percent is %d from the next judgment on.", pct), nil
		},
		reversible: s.settingsReversible(ctx, before, pct, func(v Settings) any { return v.ReviewSamplePercent },
			func(v *Settings) error { v.ReviewSamplePercent = &pct; return nil },
			fmt.Sprintf("assistant.review_sample_percent is %d from the next judgment on.", pct), nil),
	}, nil
}

func (s *Service) setInterjectBackground(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.interjectBackground, "assistant.interject_background is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_interject_background", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.InterjectBackground },
		"assistant.interject_background is %v from the next message on.")
}

func (s *Service) setClaudeInteractive(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.claudeInteractive, "assistant.claude_interactive is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_claude_interactive", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.ClaudeInteractive },
		"assistant.claude_interactive is %v from each conversation's next start on.")
}

func (s *Service) setTUISubmitConfirm(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, func(context.Context) bool { return settings.SubmitConfirmOn(s.settings(ctx).TUISubmitConfirm) }, settings.SubmitConfirmKey+" is unchanged", settings.SubmitConfirmChangeText, func(v *Settings) **bool { return &v.TUISubmitConfirm }, settings.SubmitConfirmKey+" is %v from the next interactive message.")
}

func (s *Service) setFollowAcrossAgents(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.followAcrossAgents, "assistant.follow_defaults_across_agents is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_follow_defaults_across_agents", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.FollowDefaultsAcrossAgents },
		"assistant.follow_defaults_across_agents is %v from each conversation's next message on.")
}

func (s *Service) setAgentTasks(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.agentTasks, "assistant.agent_tasks is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_agent_tasks", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.AgentTasks },
		"assistant.agent_tasks is %v from the next start, turn end and report on (to-dos made before keep what they have).")
}

func (s *Service) setTaskLessons(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.taskLessons, "assistant.task_lessons is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_task_lessons", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.TaskLessons },
		"assistant.task_lessons is %v from the next accepted task and the next new Agent on (lessons already learned stay on the project's page).")
}

func (s *Service) setMemoryDreaming(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.memoryDreaming, "assistant.memory_dreaming is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_memory_dreaming", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MemoryDreaming },
		"assistant.memory_dreaming is %v from the next idle main-chat check on (existing memory notes stay).")
}

func (s *Service) setOutboundChoice(ctx context.Context, v json.RawMessage, key, msgKey, errMsg, before string, parse func(string) (string, bool), save func(*Settings, string), invalidateLark bool) (*ownChange, error) {
	var raw string
	if json.Unmarshal(v, &raw) != nil {
		return nil, errors.New(errMsg)
	}
	after, ok := parse(raw)
	if !ok {
		return nil, errors.New(errMsg)
	}
	if after == before {
		return &ownChange{summary: key + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string { return i18n.T(l, msgKey, i18n.Args{"before": before, "after": after}) },
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(st *Settings) error { save(st, after); return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			if invalidateLark {
				_, _ = s.invalidateAssistantLark(ctx)
			}
			return fmt.Sprintf("%s is %s from the next outbound message on.", key, after), nil
		},
	}, nil
}

func (s *Service) setOutboundVoiceGate(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setOutboundChoice(ctx, v, outboundVoiceGateKey, "assistant-settings_tool.change_outbound_voice_gate",
		"value must be off, advisory or strict", string(outboundVoiceGateMode(s, ctx)),
		func(r string) (string, bool) { m, ok := outboundvoice.ParseGateMode(r); return string(m), ok },
		func(st *Settings, val string) { m := proto.OutboundVoiceGateMode(val); st.OutboundVoiceGate = &m }, true)
}

func (s *Service) setOutboundComposeMode(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setOutboundChoice(ctx, v, outboundComposeModeKey, "assistant-settings_tool.change_outbound_compose_mode",
		"value must be off, shadow or enforce", outboundComposeMode(s, ctx).String(),
		func(r string) (string, bool) { m, ok := outboundcompose.ParseMode(r); return m.String(), ok },
		func(st *Settings, val string) { st.OutboundComposeMode = &val }, false)
}

func (s *Service) setOutboundDocBriefMode(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setOutboundChoice(ctx, v, outboundDocBriefModeKey, "assistant-settings_tool.change_outbound_doc_brief_mode",
		"value must be off, shadow or enforce", outboundDocBriefMode(s, ctx).String(),
		func(r string) (string, bool) { m, ok := outboundcompose.ParseMode(r); return m.String(), ok },
		func(st *Settings, val string) { st.OutboundDocBriefMode = &val }, false)
}

// setMemoryEntityNonMain opens entity-mentioned memory outside the main chat.
func (s *Service) setMemoryEntityNonMain(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.memoryEntityNonMainOn, memoryEntityNonMainSettingKey+" is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_memory_entity_non_main", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MemoryEntityNonMain },
		memoryEntityNonMainSettingKey+" is %v from the next message on (entity-mentioned memory also reaches the owner's direction leaders, space/track and ordinary non-main conversations; the main chat is unchanged).")
}

func (s *Service) setMemoryApplicability(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.memoryApplicabilityOn, memoryApplicabilitySettingKey+" is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_memory_applicability", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MemoryApplicability },
		memoryApplicabilitySettingKey+" is %v from the next message on (triple-carrying memory entries are checked against the current place, actor and time, and delivered entry ids are journaled without text).")
}

func (s *Service) setMemoryHandoffStanding(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.memoryHandoffStandingOn, memoryHandoffStandingSettingKey+" is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_memory_handoff_standing", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MemoryHandoffStanding },
		memoryHandoffStandingSettingKey+" is %v from the next dispatched task on (it expands the worker's standing rules only while assistant.memory_applicability is on; fact details keep the word match and 1536-byte cap).")
}

func (s *Service) setCloseEndedTerminals(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.closeEndedTerminals, "assistant.close_ended_terminals is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_close_ended_terminals", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.CloseEndedTerminals },
		"assistant.close_ended_terminals is %v for Agents that end from now on (terminals already left open stay).")
}

// setAgentCardsToOwner is the older on/off form: true is scope off, false is main_only (the default).
// A value already in effect is a no-op, so false leaves supervised or all as it is.
func (s *Service) setAgentCardsToOwner(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.agentCardsToOwner, "assistant.agent_cards_to_owner is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_agent_cards_to_owner", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool {
		v.AgentCardSupervision = "" // the saved switch decides again (agentCardSupervisionOf): true is off, false is main_only
		return &v.AgentCardsToOwner
	}, "assistant.agent_cards_to_owner is %v from the next card on (cards a supervisor held outside this scope are handed to the user now).")
}

// setAgentCardSupervision changes which ordinary Agents' cards go to a supervising conversation first (ask_owner.go).
// The older switch is kept in step (scope == off) for older readers and downgrades.
func (s *Service) setAgentCardSupervision(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var scope string
	if err := json.Unmarshal(v, &scope); err != nil || !slices.Contains(agentCardSupervisionScopes, scope) {
		return nil, errors.New("value must be off, main_only, supervised or all")
	}
	before := s.agentCardSupervision(ctx)
	if scope == before {
		return &ownChange{summary: "assistant.agent_card_supervision is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	name := func(l i18n.Lang, m string) string {
		return i18n.T(l, "assistant-settings_tool.agent_card_supervision_"+m)
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_agent_card_supervision", i18n.Args{"before": name(l, before), "after": name(l, scope)})
	},
		apply: func(ctx context.Context) (string, error) {
			toOwner := scope == agentCardSupervisionOff
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				v.AgentCardSupervision, v.AgentCardsToOwner = scope, &toOwner
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.agent_card_supervision is %s now (from the next card on; held cards outside this scope are handed to the user now).", scope), nil
		}}, nil
}

func (s *Service) setInboxSignals(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.inboxSignalsOn, "assistant.inbox_signals is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_inbox_signals", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.InboxSignals },
		"assistant.inbox_signals is %v from the next new Inbox message on (signals already waiting go out only while it is on).")
}

func (s *Service) setSupervisionTriage(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.supervisionTriageOn, supervisionTriageSettingKey+" is unchanged",
		func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_supervision_triage", i18n.Args{"before": before, "after": after})
		}, func(v *Settings) **bool { return &v.SupervisionTriage }, supervisionTriageSettingKey+" is %v.")
}

func (s *Service) promptContextDedupOn(ctx context.Context) bool {
	return s.settings(ctx).promptContextDedupOn()
}

// setAutoSupervisionMessages is the older on/off form: true is the mode all, false off. A value already in effect is a
// no-op, so true leaves outcomes as it is.
func (s *Service) setAutoSupervisionMessages(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	beforeMode := s.supervisionMode(ctx)
	saved := s.settings(ctx)
	ch, err := s.setBoolSetting(ctx, v, s.autoSupervisionOn, "assistant.auto_supervision_messages is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_auto_supervision_messages", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool {
		v.AutoSupervisionMode = "" // the saved switch decides again (supervisionModeOf): true is all, false off
		return &v.AutoSupervisionMessages
	}, "assistant.auto_supervision_messages is %v now (settingsChanged applies the switch at once; turning it off withdraws what waited, turning it on replays nothing).")
	if err == nil && ch != nil && ch.reversible != nil {
		ch.reversible.checkRaw = reversibleSettingJSON([2]any{saved.AutoSupervisionMode, saved.AutoSupervisionMessages})
		ch.reversible.current = func(v Settings) json.RawMessage {
			return reversibleSettingJSON([2]any{v.AutoSupervisionMode, v.AutoSupervisionMessages})
		}
		if beforeMode == supervisionModeOutcomes {
			ch.reversible.restoreArgs = reversibleSettingJSON(map[string]any{"action": "set", "key": "assistant.auto_supervision_mode", "value": beforeMode})
		}
	}
	return ch, err
}

// setAutoSupervisionMode changes which automatic supervision messages are sent (supervise_switch.go). The older switch
// is kept in step (mode != off) for older readers and downgrades.
func (s *Service) setAutoSupervisionMode(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var mode string
	if err := json.Unmarshal(v, &mode); err != nil || !slices.Contains(supervisionModes, mode) {
		return nil, errors.New("value must be all, outcomes or off")
	}
	before := s.supervisionMode(ctx)
	if mode == before {
		return &ownChange{summary: "assistant.auto_supervision_mode is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	name := func(l i18n.Lang, m string) string {
		return i18n.T(l, "assistant-settings_tool.auto_supervision_mode_"+m)
	}
	on := mode != supervisionModeOff
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_auto_supervision_mode", i18n.Args{"before": name(l, before), "after": name(l, mode)})
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				v.AutoSupervisionMode, v.AutoSupervisionMessages = mode, &on
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.auto_supervision_mode is %s now (applied at once; what the new mode drops is withdrawn, nothing withdrawn is replayed).", mode), nil
		},
		reversible: s.settingsReversible(ctx, before, mode, func(v Settings) any { return [2]any{v.AutoSupervisionMode, v.AutoSupervisionMessages} },
			func(v *Settings) error { v.AutoSupervisionMode, v.AutoSupervisionMessages = mode, &on; return nil },
			fmt.Sprintf("assistant.auto_supervision_mode is %s now (applied at once; what the new mode drops is withdrawn, nothing withdrawn is replayed).", mode), nil),
	}, nil
}

func (s *Service) setInboxTodoForward(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.inboxTodoForwardOn, "inbox.todo_forward.enabled is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_inbox_todo_forward", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.InboxTodoForward },
		"inbox.todo_forward.enabled is %v from the next Inbox round on.")
}

func (s *Service) setPREventsRouteToAgent(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.prEventsRouteToAgentOn, "assistant.pr_events_route_to_agent is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_pr_events_route_to_agent", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.PREventsRouteToAgent },
		"assistant.pr_events_route_to_agent is %v from the next PR status sweep on.")
}

func (s *Service) setMainSupervisesOwnTasks(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, s.mainSupervisesOwnTasks, "assistant.main_supervises_own_tasks is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_main_supervises_own_tasks", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.MainSupervisesOwnTasks },
		"assistant.main_supervises_own_tasks is %v for the signals raised from now on (open tasks keep running; what the "+
			"background supervisor was already sent it finishes).")
}

func (s *Service) setParkWatchAutoApprove(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, func(ctx context.Context) bool { return parkWatchAutoApproveOn(s.settings(ctx)) },
		"assistant.park_watch_auto_approve is unchanged", func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_park_watch_auto_approve", i18n.Args{"before": before, "after": after})
		}, func(v *Settings) **bool { return &v.ParkWatchAutoApprove },
		"assistant.park_watch_auto_approve is %v from the next watch admission or execution on; commands Persona forbids are still refused.")
}

func (s *Service) setBackgroundSupervisorKeepsContext(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, v, func(ctx context.Context) bool { return backgroundKeepsContext(s.settings(ctx)) },
		"assistant.background_supervisor_keeps_context is unchanged", func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_background_supervisor_keeps_context", i18n.Args{"before": before, "after": after})
		}, func(v *Settings) **bool { return &v.BackgroundSupervisorKeepsContext },
		"assistant.background_supervisor_keeps_context is %v from the background supervisor's next round (one running now "+
			"finishes as it is).")
}

func (s *Service) setMainHandoffSkipsBackground(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSettingWith(ctx, v, func(ctx context.Context) bool { return s.settings(ctx).MainHandoffSkipsBackground },
		"assistant.main_handoff_skips_background is unchanged", func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_main_handoff_skips_background", i18n.Args{"before": before, "after": after})
		}, func(v Settings) any { return v.MainHandoffSkipsBackground }, func(v *Settings, on bool) { v.MainHandoffSkipsBackground = on },
		"assistant.main_handoff_skips_background is %v from the next new main conversation (the current one is unchanged).")
}

func (s *Service) setUrgentRelay(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	return s.setBoolSettingWith(ctx, v, func(ctx context.Context) bool { return s.settings(ctx).UrgentRelay },
		"assistant.urgent_relay is unchanged", func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_urgent_relay", i18n.Args{"before": before, "after": after})
		}, func(v Settings) any { return v.UrgentRelay }, func(v *Settings, on bool) { v.UrgentRelay = on },
		"assistant.urgent_relay is %v from the next conversation_send on.")
}

func (s *Service) setRelayQueueAlertMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var input *int
	if err := json.Unmarshal(raw, &input); err != nil || input == nil || *input < 0 || *input > relaypriority.MaxQueueAlertMinutes {
		return nil, i18n.Err("assistant-settings_tool.bad_relay_queue_alert_minutes")
	}
	return s.setIntSetting(ctx, raw, func(v int) bool { return v >= 0 && v <= relaypriority.MaxQueueAlertMinutes },
		"assistant-settings_tool.bad_relay_queue_alert_minutes", relaypriority.AlertMinutesOf(s.settings(ctx).RelayQueueAlertMinutes), true,
		"assistant-settings_tool.relay_queue_alert_minutes_unchanged", "assistant-settings_tool.change_relay_queue_alert_minutes", false,
		func(v *Settings) **int { return &v.RelayQueueAlertMinutes }, "assistant-settings_tool.relay_queue_alert_minutes_saved")
}

func (s *Service) setChatReplyRelay(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	ch, err := s.setBoolSetting(ctx, v, func(ctx context.Context) bool { return relaypriority.ChatReplyRelayOn(s.settings(ctx).ChatReplyRelay) },
		"assistant.chat_reply_relay is unchanged", func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_chat_reply_relay", i18n.Args{"before": before, "after": after})
		}, func(v *Settings) **bool { return &v.ChatReplyRelay },
		"assistant.chat_reply_relay is %v from now on.")
	if err != nil || ch == nil || ch.apply == nil {
		return ch, err
	}
	ch.reversible.afterSave = func(ctx context.Context) {
		if !relaypriority.ChatReplyRelayOn(s.settings(ctx).ChatReplyRelay) {
			s.dropQueuedChatReplies(ctx, "", time.Time{})
		}
	}
	apply := ch.apply
	ch.apply = func(ctx context.Context) (string, error) {
		out, err := apply(ctx)
		if err == nil {
			ch.reversible.afterSave(ctx)
		}
		return out, err
	}
	return ch, nil
}

func (s *Service) setTodosV2AutoSeen(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var mode string
	if err := json.Unmarshal(v, &mode); err != nil {
		return nil, errors.New("todos_v2_auto_seen must be off, subtasks or all_autonomous")
	}
	mode = strings.TrimSpace(mode)
	if !slices.Contains(todosV2AutoSeenModes, mode) {
		return nil, errors.New("todos_v2_auto_seen must be off, subtasks or all_autonomous")
	}
	before := s.settings(ctx).todosV2AutoSeenMode()
	if mode == before {
		return &ownChange{summary: todosV2AutoSeenSettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %s → %s", todosV2AutoSeenSettingKey, before, mode)
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.TodosV2AutoSeen = mode; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.todosChanged(ctx)
			return fmt.Sprintf("%s is %s.", todosV2AutoSeenSettingKey, mode), nil
		},
		reversible: s.settingsReversible(ctx, before, mode, func(v Settings) any { return v.TodosV2AutoSeen },
			func(v *Settings) error { v.TodosV2AutoSeen = mode; return nil },
			fmt.Sprintf("%s is %s.", todosV2AutoSeenSettingKey, mode), s.todosChanged),
	}, nil
}

func (s *Service) setTodosV2PendingReviewSLAHours(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var hours *int
	if err := json.Unmarshal(v, &hours); err != nil || hours == nil || !slices.Contains(todosV2PendingReviewSLAOptions, *hours) {
		return nil, errors.New("todos_v2_pending_review_sla_hours must be 0, 12, 24 or 48")
	}
	next := *hours
	before := s.settings(ctx).todosV2PendingReviewSLAHours()
	if next == before {
		return &ownChange{summary: todosV2PendingReviewSLASettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %d → %d", todosV2PendingReviewSLASettingKey, before, next)
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.TodosV2PendingReviewSLAHours = &next; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.todosChanged(ctx)
			return fmt.Sprintf("%s is %d.", todosV2PendingReviewSLASettingKey, next), nil
		},
		reversible: s.settingsReversible(ctx, before, next, func(v Settings) any { return v.TodosV2PendingReviewSLAHours },
			func(v *Settings) error { v.TodosV2PendingReviewSLAHours = &next; return nil },
			fmt.Sprintf("%s is %d.", todosV2PendingReviewSLASettingKey, next), s.todosChanged),
	}, nil
}

func (s *Service) setTodosV2CanWaitSLAHours(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var hours *int
	if err := json.Unmarshal(v, &hours); err != nil || hours == nil || !slices.Contains(todosV2CanWaitSLAOptions, *hours) {
		return nil, errors.New("todos_v2_can_wait_sla_hours must be 0, 24, 48 or 72")
	}
	next := *hours
	before := s.settings(ctx).todosV2CanWaitSLAHours()
	if next == before {
		return &ownChange{summary: todosV2CanWaitSLASettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %d → %d", todosV2CanWaitSLASettingKey, before, next)
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.TodosV2CanWaitSLAHours = &next; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.todosChanged(ctx)
			return fmt.Sprintf("%s is %d.", todosV2CanWaitSLASettingKey, next), nil
		},
		reversible: s.settingsReversible(ctx, before, next, func(v Settings) any { return v.TodosV2CanWaitSLAHours },
			func(v *Settings) error { v.TodosV2CanWaitSLAHours = &next; return nil },
			fmt.Sprintf("%s is %d.", todosV2CanWaitSLASettingKey, next), s.todosChanged),
	}, nil
}

// setMemoryExtensionStandingBytes is persona_settings' set of assistant.memory_extension_standing_bytes: one of
// memoryExtensionStandingOptions, a JSON number; anything else is refused, never rounded or capped.
func (s *Service) setMemoryExtensionStandingBytes(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var bytes *int
	if err := json.Unmarshal(v, &bytes); err != nil || bytes == nil || !slices.Contains(memoryExtensionStandingOptions, *bytes) {
		return nil, errors.New(memoryExtensionStandingBytesInvalid)
	}
	next := *bytes
	before := s.settings(ctx).memoryExtensionStandingBytes()
	if next == before {
		return &ownChange{summary: memoryExtensionStandingSettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_memory_extension_standing_bytes", i18n.Args{"before": before / 1024, "after": next / 1024})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MemoryExtensionStandingBytes = &next; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("%s is %d (bytes; applies from the next message).", memoryExtensionStandingSettingKey, next), nil
		},
		reversible: s.settingsReversible(ctx, before, next, func(v Settings) any { return v.MemoryExtensionStandingBytes },
			func(v *Settings) error { v.MemoryExtensionStandingBytes = &next; return nil },
			fmt.Sprintf("%s is %d (bytes; applies from the next message).", memoryExtensionStandingSettingKey, next), nil),
	}, nil
}

func (s *Service) setTodosV2FoldChildren(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var onPtr *bool
	if err := json.Unmarshal(v, &onPtr); err != nil || onPtr == nil {
		return nil, errors.New("value must be true or false")
	}
	on := *onPtr
	before := s.settings(ctx).todosV2FoldChildrenOn()
	if on == before {
		return &ownChange{summary: todosV2FoldChildrenSettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %v → %v", todosV2FoldChildrenSettingKey, before, on)
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.TodosV2FoldChildren = &on; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.todosChanged(ctx)
			return fmt.Sprintf("%s is %v.", todosV2FoldChildrenSettingKey, on), nil
		},
		reversible: s.settingsReversible(ctx, before, on, func(v Settings) any { return v.TodosV2FoldChildren },
			func(v *Settings) error { v.TodosV2FoldChildren = &on; return nil },
			fmt.Sprintf("%s is %v.", todosV2FoldChildrenSettingKey, on), s.todosChanged),
	}, nil
}

func (s *Service) setTodosV2QuietHours(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var rawPtr *string
	if err := json.Unmarshal(v, &rawPtr); err != nil || rawPtr == nil {
		return nil, errors.New("todos_v2_quiet_hours must be empty or HH:MM-HH:MM (24-hour range with distinct start and end)")
	}
	next := strings.TrimSpace(*rawPtr)
	if next != "" {
		if _, ok := settings.ParseQuietHours(next); !ok {
			return nil, errors.New("todos_v2_quiet_hours must be empty or HH:MM-HH:MM (24-hour range with distinct start and end)")
		}
	}
	before := s.settings(ctx).todosV2QuietHours()
	if next == before {
		return &ownChange{summary: todosV2QuietHoursSettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	display := func(val string) string {
		if val == "" {
			return "off"
		}
		return val
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %s → %s", todosV2QuietHoursSettingKey, display(before), display(next))
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.TodosV2QuietHours = next; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			s.todosChanged(ctx)
			return fmt.Sprintf("%s is %s.", todosV2QuietHoursSettingKey, display(next)), nil
		},
		reversible: s.settingsReversible(ctx, before, next, func(v Settings) any { return v.TodosV2QuietHours },
			func(v *Settings) error { v.TodosV2QuietHours = next; return nil },
			fmt.Sprintf("%s is %s.", todosV2QuietHoursSettingKey, display(next)), s.todosChanged),
	}, nil
}

func (s *Service) setTodosV2DigestWindowMinutes(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var mins *int
	if err := json.Unmarshal(v, &mins); err != nil || mins == nil || !slices.Contains(todosV2DigestWindowOptions, *mins) {
		return nil, errors.New("todos_v2_digest_window_minutes must be 0, 30, 60 or 120")
	}
	next := *mins
	before := s.settings(ctx).todosV2DigestWindowMinutes()
	if next == before {
		return &ownChange{summary: todosV2DigestWindowMinutesSettingKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	saveDigest := func(ctx context.Context, expected *int) (string, error) {
		if _, err := s.updateAttentionDigest(ctx, next, false, expected); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		s.todosChanged(ctx)
		return fmt.Sprintf("%s is %d.", todosV2DigestWindowMinutesSettingKey, next), nil
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("Change %s: %d → %d", todosV2DigestWindowMinutesSettingKey, before, next)
		},
		apply: func(ctx context.Context) (string, error) { return saveDigest(ctx, nil) },
		reversible: &reversibleSetting{
			before:     reversibleSettingJSON(before),
			after:      reversibleSettingJSON(next),
			customSave: func(ctx context.Context) (string, error) { return saveDigest(ctx, &before) },
		},
	}, nil
}

// launchers are the launchers of the assistant's machine, as the apps list them.
func (s *Service) launchers(ctx context.Context) ([]proto.Launcher, error) {
	machine := s.settings(ctx).MachineID
	if _, ok := s.device(ctx, machine); !ok {
		return nil, errors.New("the assistant's machine is not configured")
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ls, err := s.models().AssistantLaunchers(cctx, machine)
	if err != nil {
		return nil, err
	}
	out := make([]proto.Launcher, 0, len(ls))
	for _, l := range ls {
		out = append(out, l.Launcher)
	}
	return out, nil
}

func (s *Service) getLauncher(ctx context.Context) (string, error) {
	now := s.launcherNow(ctx)
	ls, err := s.launchers(ctx)
	if err != nil {
		return "now: " + now + " (the machine's launchers could not be listed: " + err.Error() + ")", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "now: %s\navailable:\n", now)
	for _, l := range ls {
		fmt.Fprintf(&b, "- %s (model %s)\n", l.Name, orNone(l.Model))
	}
	return b.String(), nil
}

// setLauncher writes the launcher into Model configuration › Main chat, inheriting its own default model and effort.
func (s *Service) setLauncher(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var name string
	if err := json.Unmarshal(v, &name); err != nil || strings.TrimSpace(name) == "" {
		return nil, errors.New("value must be a launcher name")
	}
	name = strings.TrimSpace(name)
	if proto.IsExternalLauncher(name) {
		return nil, i18n.Err("external-adapter.purpose_unsupported")
	}
	ls, err := s.launchers(ctx)
	if err != nil {
		return nil, err
	}
	known := false
	for _, l := range ls {
		known = known || l.Name == name
	}
	if !known {
		return nil, fmt.Errorf("no launcher %q on the assistant's machine (get lists them): %w", name, i18n.Err("assistant-models.err_provider_unsupported"))
	}
	provider, _ := json.Marshal(models.LauncherProvider(name))
	prep, err := s.models().PrepareModelGroupPatch(ctx, "assistant", models.ModelPatch{Provider: provider}, false, false)
	if err != nil {
		return nil, err
	}
	before := strings.TrimPrefix(prep.Before().Provider, "launcher.")
	if name == before {
		return &ownChange{summary: "启动器没有变化"}, nil
	}
	verdict := prep.Guard()
	revision := prep.Revision()
	applyFn := func(ctx context.Context) (string, error) {
		if err := s.models().CommitModelGroupPatch(ctx, prep); err != nil {
			return "", err
		}
		return "New Persona conversations start with " + name + ".", nil
	}
	ch := &ownChange{
		applyChecksProposal: true, revision: &revision, proposalDigest: prep.Digest(), stage: prep.Stage,
		decisionClass: verdict.DecisionClass(),
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_launcher", i18n.Args{"before": before, "after": name})
		},
		apply: applyFn,
	}
	if verdict.ReversibleOK() && before != "" {
		ch.reversible = &reversibleSetting{
			before:     reversibleSettingJSON(before),
			after:      reversibleSettingJSON(name),
			customSave: applyFn,
		}
	}
	return ch, nil
}

func (s *Service) getModelTiers(ctx context.Context) (string, error) {
	return settings.ListModelTiers(ctx, settingsHost{s, s})
}

func (s *Service) setModelTiers(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	proposal, err := settings.PrepareTierEdit(ctx, settingsHost{s, s}, raw)
	if err != nil {
		return nil, err
	}
	if summary := proposal.Summary(); summary != "" {
		return &ownChange{summary: summary}, nil
	}
	revision := proposal.Revision()
	after := proposal.ProfilesAfter()
	for id, p := range after {
		after[id] = models.CloneModelProfile(p)
	}
	verdict := proposal.EvaluateGuard(
		func(launcher string) bool { return s.models().IsAPILauncher(ctx, launcher) },
		func(launcher, model string) string { return s.models().LauncherAPIWarning(ctx, launcher, model) },
	)
	ch := &ownChange{
		cardText: proposal.CardText, cardDiff: proposal.CardDiff, apply: proposal.Apply, decisionClass: verdict.DecisionClass(),
		revision: &revision, modelProfileWrite: !proposal.EditsLiveRoles(), profileAfter: after, applyChecksProposal: true,
	}
	if verdict.ReversibleOK() {
		ch.reversible = &reversibleSetting{
			before:      proposal.BeforeSnapshot(),
			after:       proposal.AfterSnapshot(),
			restoreArgs: proposal.RestoreArgs(),
			customSave:  proposal.Apply,
		}
	}
	return ch, nil
}

// compactSetting binds one independent-key compact setting; validation/card/apply live in settings (#32648).
func (s *Service) compactSetting(key string, get func(prompts.CompactInstructionsConfig) string) ownSetting {
	return ownSetting{Setting: settings.ManagerEntry(key, []string{"get", "set"}),
		get: func(ctx context.Context) (string, error) { return get(settings.ReadCompact(ctx, s.store())), nil },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			sum, card, apply, err := settings.CompactWrite(ctx, s.store(), key, raw, s.lang(ctx), s.settingsChanged)
			return &ownChange{summary: sum, cardText: card, apply: apply}, err
		}}
}

func (s *Service) getDispatchMode(ctx context.Context) (string, error) {
	return dc.ReadMode(ctx, s.store())
}
func (s *Service) setDispatchMode(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	mc, err := dc.PrepareModeChange(ctx, s.store(), raw)
	if err != nil {
		return nil, err
	}
	if mc.Unchanged() {
		return &ownChange{summary: "Dispatch policy unchanged"}, nil
	}
	return &ownChange{cardText: func(l i18n.Lang) string { return dc.ModeChangeCard(l, mc.Before(), mc.After()) }, preview: &settingChangePreview{before: mc.Before(), after: mc.After()}, apply: mc.Apply()}, nil
}
