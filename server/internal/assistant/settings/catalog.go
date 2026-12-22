package settings

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	UIPlacementsKey              = "appearance.ui_placements"
	AutoFreshSegmentKey          = "assistant.auto_fresh_segment"
	ExtensionInstructionsModeKey = "assistant.extension_instructions_mode"
	DiscoveredOptInKey           = "execution.discovered_opt_in"
	PromptWorkerSlimKey          = "assistant.prompt_worker_slim"
	PromptRuntimeSlimKey         = "assistant.prompt_runtime_slim"
	PromptContextDedupKey        = "assistant.prompt_context_dedup"
	ParkWatchAutoApproveKey      = "assistant.park_watch_auto_approve"
	DeliveryGateKey              = "assistant.delivery_gate"
	ExternalDeployVerifiersKey   = "assistant.delivery.external_deploy_verifiers"
	DoneNeedsDeliveryKey         = "assistant.done_needs_delivery"
	CapabilityPinningKey         = "assistant.capability_pinning"
	CapabilityUsageKey           = "assistant.capability_usage"
	AgentNotesDispatchKey        = "assistant.agent_notes_dispatch"
	AgentNotesDispatchBytesKey   = "assistant.agent_notes_dispatch_bytes"
	// ToolStartupBudgetBytesKey, ToolDiscoveryBudgetBytesKey, PinnedSkillSummaryBytesKey and
	// PinnedSkillSummaryItemBytesKey bound the compact Assistant tool surface and pinned skill summaries (budget.go).
	ToolStartupBudgetBytesKey      = "assistant.tool_startup_budget_bytes"
	ToolDiscoveryBudgetBytesKey    = "assistant.tool_discovery_budget_bytes"
	PinnedSkillSummaryBytesKey     = "assistant.pinned_skill_summary_bytes"
	PinnedSkillSummaryItemBytesKey = "assistant.pinned_skill_summary_item_bytes"
	AgentBackgroundSearchKey       = "assistant.agent_background_search"
	// CrossSpaceBorrowKey lets the main conversation read a private space (spaceborrow.Key). Its on or off value shows on
	// the approval card, and under Autonomous the card still waits for the owner (autonomy's settings gate).
	CrossSpaceBorrowKey = "assistant.cross_space_borrow_enabled"
	// ScheduleConclusionRelayKey puts a scheduled run's conclusion into the main conversation as a quiet message (#30415).
	ScheduleConclusionRelayKey = "assistant.schedule_conclusion_relay"
	// ScheduleLauncherFallbackKey reruns a scheduled run once on the role's next launcher when it hits a usage limit
	// or fails to start, and escalates repeated failures (#30414).
	ScheduleLauncherFallbackKey = "assistant.schedule_launcher_fallback"
	// ReworkEscalationKey is the opt-in per-tier rework ladder (#31963); the validated document shape lives in
	// internal/assistant/reworkescalation.Config, whose SettingKey is this same literal.
	ReworkEscalationKey = "assistant.rework_escalation"
	// TerminalCooldownKey is the terminal-model-unavailable cooldown document (#32524); the resolved config and
	// validation live in internal/assistant/models.
	TerminalCooldownKey = "assistant.model_terminal_cooldown"
	// ReportLinesKey paces, or turns off, the one-line paraphrase of a task's progress reports (agent.triage); the
	// document and its checks live in internal/assistant/reportline, whose Key is this same literal.
	ReportLinesKey = "assistant.report_lines"
	// QuotaRoutingKey is the quota routing document (quotaroute.SettingKey): its mode (off, shadow, on) and the
	// scorer's numbers. The resolved config, defaults and validation live in internal/assistant/quotaroute.
	QuotaRoutingKey = "assistant.quota_routing"
	// VisualEvidenceAnyPathKey permits task_review screenshot paths anywhere on the manager host after the
	// content/size/symlink/credential checks. Default off; the historical fixed roots stay the default.
	VisualEvidenceAnyPathKey = "assistant.visual_evidence_any_path"
	// Urgent-call oncall trigger & auto-tightening settings declared in the manager settings catalog and settingsmeta.
	UrgentCallOncallEnabledKey        = "assistant.urgent_call.oncall.enabled"
	UrgentCallOncallP0BreakQuietKey   = "assistant.urgent_call.oncall.p0_break_quiet"
	UrgentCallOncallPushWindowKey     = "assistant.urgent_call.oncall.push_window_minutes"
	UrgentCallOncallMinSeverityKey    = "assistant.urgent_call.oncall.min_severity"
	UrgentCallOncallTrustedSendersKey = "assistant.urgent_call.oncall.trusted_senders"
	UrgentCallOncallTrustedChatsKey   = "assistant.urgent_call.oncall.trusted_chats"
	UrgentCallAutoTighteningsKey      = "assistant.urgent_call.auto_tightenings"
)

// promptSlimTierNote ends the catalog entry of each prompt-slimming switch (autonomy.PromptSlimSetting).
const promptSlimTierNote = " Always in effect while assistant.orchestration_policy is autonomous, which turns it on together with it whatever is stored; a tier change never rewrites the stored value, and under guided the stored value applies. get shows the effective value, its source and the stored value; set changes the stored value"

// ManagerEntry gives a manager setting its catalog description. The owner binds the key to the supported actions.
func ManagerEntry(key string, actions []string) assistantwire.Setting {
	entry, ok := managerCatalog()[key]
	if !ok {
		panic(fmt.Sprintf("no settings catalog entry for %q", key))
	}
	entry.Key, entry.Actions = key, actions
	return entry
}

// CatalogKeys returns every key described by the manager settings catalog, sorted. It lets guards verify that each
// catalog entry is actually bound to the settings tool instead of remaining catalog-only.
func CatalogKeys() []string {
	catalog := managerCatalog()
	keys := make([]string, 0, len(catalog))
	for key := range catalog {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

var managerCatalog = sync.OnceValue(func() map[string]assistantwire.Setting {
	return map[string]assistantwire.Setting{
		UIPlacementsKey: {
			Title: "Interface Layout",
			About: "Appearance and placement of controls by screen. Get entry IDs, recommendations and legal choices.",
			Value: `set {"operations":[…]} with {"op":"set_visibility","target":{"scope":"…","region_id":"…","id":"…"},"visibility":"more"} or {"op":"set_indent","target":{"scope":"…","region_id":"…"},"indent":{"heading_units":0,"row_units":4,"anchor":"dot"}}. Reset with a target or {"all":true}.`,
		},
		"web.fonts.sans": {
			Title: "Shared Web interface font",
			About: "Interface font in Appearance. The serif preset affects reading text only. Browser-specific overrides take precedence.",
			Value: `{"preset":"jetbrains"} (choose one of ` + strings.Join(assistantwire.WebFontPresets("sans"), ", ") + `) or {"preset":"custom","family":"installed name"}`,
		},
		"web.fonts.mono": {
			Title: "Shared Web code font",
			About: "Code font in Appearance. Browser-specific overrides take precedence. Reopen terminals for the new font.",
			Value: `{"preset":"jetbrains"} (choose one of ` + strings.Join(assistantwire.WebFontPresets("mono"), ", ") + `) or {"preset":"custom","family":"installed name"}`,
		},
		"assistant.wait_until": {
			Title: "Let Agents wait for external results",
			About: "off (the default): execution Agents keep their existing report and polling behavior. on: a verified Agent bound to its own open supervised task may call wait_until for a command watch, PR event or deployment containment; the hub checks without a model, resumes that exact session on a hit or timeout, and suppresses ordinary supervisor nudges while the wait is active. Command watches keep the existing exact-command approval rules",
			Value: "true or false (default false)",
		},
		"assistant.watch_stall_guard": {
			Title: "Watch stall guard",
			About: "on (the default): a command watch or parked external wait that runs past its maximum wait, or keeps returning the same reading past the no-change limit, wakes its supervisor with the elapsed time, bound and latest reading; if the supervisor does not act within the escalation window, the main conversation is told once. off: watches behave exactly as before (hit and repeated-failure wakes only). Per-watch max_wait_s / stall_after_s override the defaults; -1 disables one detector for that watch.",
			Value: "true or false (default true)",
		},
		"assistant.watch_max_wait_minutes": {
			Title: "Watch default maximum wait (minutes)",
			About: "Default outer bound for a command watch or parked wait, independent of the park until. 1-1440; nil or an invalid value uses 240 minutes; 0 disables the default maximum-wait detector (per-watch max_wait_s still applies).",
			Value: "integer minutes 0-1440 (default 240)",
		},
		"assistant.watch_stall_after_minutes": {
			Title: "Watch unchanged-reading limit (minutes)",
			About: "A successful watch whose output hash stays unchanged for this long is reported as stalled before the maximum wait. 1-1440; nil or an invalid value uses 90 minutes; 0 disables the unchanged-reading detector by default (per-watch stall_after_s still applies).",
			Value: "integer minutes 0-1440 (default 90)",
		},
		"assistant.watch_stall_escalate_minutes": {
			Title: "Watch stall supervisor escalation (minutes)",
			About: "How long the woken supervisor may leave a watch stall unhandled before the main conversation receives the escalation once. 1-120; nil or an invalid value uses 30 minutes.",
			Value: "integer minutes 1-120 (default 30)",
		},
		AgentNotesDispatchKey:             LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: AgentNotesDispatchKey}, i18n.En),
		AgentNotesDispatchBytesKey:        LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: AgentNotesDispatchBytesKey}, i18n.En),
		ToolStartupBudgetBytesKey:         LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: ToolStartupBudgetBytesKey}, i18n.En),
		ToolDiscoveryBudgetBytesKey:       LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: ToolDiscoveryBudgetBytesKey}, i18n.En),
		PinnedSkillSummaryBytesKey:        LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: PinnedSkillSummaryBytesKey}, i18n.En),
		PinnedSkillSummaryItemBytesKey:    LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: PinnedSkillSummaryItemBytesKey}, i18n.En),
		AgentBackgroundSearchKey:          LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: AgentBackgroundSearchKey}, i18n.En),
		UrgentCallOncallEnabledKey:        LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: UrgentCallOncallEnabledKey}, i18n.En),
		UrgentCallOncallP0BreakQuietKey:   LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: UrgentCallOncallP0BreakQuietKey}, i18n.En),
		UrgentCallOncallPushWindowKey:     LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: UrgentCallOncallPushWindowKey}, i18n.En),
		UrgentCallOncallMinSeverityKey:    LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: UrgentCallOncallMinSeverityKey}, i18n.En),
		UrgentCallOncallTrustedSendersKey: LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: UrgentCallOncallTrustedSendersKey}, i18n.En),
		UrgentCallOncallTrustedChatsKey:   LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: UrgentCallOncallTrustedChatsKey}, i18n.En),
		UrgentCallAutoTighteningsKey:      LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: UrgentCallAutoTighteningsKey}, i18n.En),
		"assistant.space_local_review_enabled": {
			Title: "Quick draft review in private spaces",
			About: "off (the default): nothing changes. on: conversations inside an isolated space (the health space, or one whose information stays out of the knowledge base and is confirmed before it leaves) may ask the plan review model for one stateless, tool-free second look at a draft they pass, only in a turn the user sent; nothing else is sent, nothing is stored, and no outbound confirmation is raised because the draft never leaves the space",
			Value: "true or false (default false)",
		},
		"assistant.agent_communication": {
			Title: "Agent communication",
			About: "allow owner-confirmed, exact-session communication grants; disabled by default; no purchase, delete or approval actions",
			Value: "true or false (default false)",
		},
		"assistant.outbound_privacy": {
			Title: "Outbound privacy screening",
			About: "how Persona checks content before using an existing external send authorization",
			Value: `"off", "rules_only", "model_only" or "rules_and_model" (default)`,
		},
		"assistant.outbound_identity": {
			Title: "Outward-message identity",
			About: "default Lark message sender; bot preserves existing behavior; changing it never broadens a standing message grant",
			Value: `"bot" or "user"; only supported identity-aware transports use this setting`,
		},
		"assistant.outbound_voice_gate": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_outbound_voice_gate"),
			About: "off (the default, or follows manager.json's assistant.outbound_voice_gate until changed here): skips outbound voice lint and auto-fixes while keeping silent SHA-256 tamper binding. " +
				"advisory: runs calibrated voice lint and shows all findings as collapsed non-blocking soft hints without locking Allow or blocking standing grants. " +
				"strict: enforces blocking acknowledgement on remaining high-precision fact/polarity/commitment hard blocks while keeping calibrated heuristics non-blocking",
			Value: `"off", "advisory" or "strict" (default "off")`,
		},
		"assistant.outbound_compose_mode": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_outbound_compose_mode"),
			About: "off (the default, or follows manager.json's assistant.outbound_compose_mode until changed here): disables stateless outbound message composition. " +
				"shadow: runs the stateless outbound composer and dialect/integrity guards asynchronously in the background and logs anonymous telemetry with zero visible card changes. " +
				"enforce: enables composed outbound drafts subject to deterministic integrity guards and automatic fallback to baseline",
			Value: `"off", "shadow" or "enforce" (default "off")`,
		},
		"assistant.outbound_doc_brief_mode": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_outbound_doc_brief_mode"),
			About: "off (the default, or follows manager.json's assistant.outbound_doc_brief_mode until changed here): disables proposal Decision Brief insertion and local doc link freshness hints. " +
				"shadow: runs deterministic local doc prechecks and single-pass Decision Brief generation for telemetry without modifying documents or approval cards. " +
				"enforce: prepends a guarded Decision Brief to explicit proposal_review new/full drafts while keeping the body untouched, and shows non-blocking stale-doc hints from local write logs",
			Value: `"off", "shadow" or "enforce" (default "off")`,
		},
		"modules": {
			Title: "Built-in modules",
			About: "built-in feature modules switched off, and the opt-in ones switched on; a change applies when the manager next starts, not to the running process",
			Value: `{"disabled": ["<module id>", …], "enabled": ["<opt-in module id>", …]}; null or empty lists restore the default: every compiled-in module but the opt-in ones (execution-pools)`,
		},
		"assistant.standing_authorizations": {
			Title: "Standing authorizations",
			About: "user-confirmed computer/directory actions or exact outward-message scopes; only the main conversation may set them, and every change requires the user’s own permission approval",
			Value: "{revision, authorizations: [{id?, machine_id, directory, actions, conditions, quote, source, reversible, messages?}]}; messages: {channel: larkcli, target: exact oc_ chat or empty for all chats, scenario: inbox_reply or assistant_message, identity: bot or user}; message grants require actions [send], reversible true, empty conditions/computer/directory. Get first; retain existing entries unchanged or remove them; omit id for new grants; granted_at is set by the server",
		},
		"assistant.notes": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_notes"),
			About: "what Persona knows about the user (" + i18n.T(i18n.Default, "assistant-settings_tool.label_notes_path") + "), Markdown appended to the assistant's instructions; new conversations read it",
			Value: "a string (Markdown; the whole text)",
		},
		PromptRuntimeSlimKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_prompt_runtime_slim"),
			About: "off by default; enable shorter Assistant instructions tailored to the active runtime. Applies when the conversation loads its instructions again." +
				promptSlimTierNote,
			Value: "true or false",
		},
		ExtensionInstructionsModeKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_extension_instructions_mode"),
			About: "inline (the default): keep every extension's instructions inline in CLAUDE.md and AGENTS.md, byte-for-byte unchanged. " +
				"indexed (opt-in): keep extension blocks up to 512 UTF-8 bytes inline, materialize larger blocks to 1-hop managed skill reference files " +
				"(.claude/skills/persona-ext-guides/references/ and .agents/skills/persona-ext-guides/references/), and leave compact index lines in CLAUDE.md and AGENTS.md. " +
				"Older nodes and write/conflict errors fall back automatically to full inline instructions; switching back to inline removes the managed reference directory",
			Value: `"inline" (default) or "indexed"`,
		},
		CompactInstructionsModeKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_compact_instructions_mode"),
			About: "default (the upstream template, unchanged): the additional instruction appended to /compact and the runtime compact prompts. " +
				"custom: use assistant.compact_instructions_custom verbatim. none: send a bare /compact and use the runtime's built-in compact prompt. " +
				"Applies to the main conversation and direction leaders alike on the next context load",
			Value: `"default" (default), "custom" or "none"`,
		},
		CompactInstructionsCustomKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_compact_instructions_custom"),
			About: "The owner's own additional compact instruction text, used only when assistant.compact_instructions_mode is custom. " +
				"Up to 16 KiB; it is appended to /compact and embedded in CLAUDE.md verbatim",
			Value: "a string up to 16384 bytes",
		},
		CompactSummaryMaxBytesKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_compact_summary_max_bytes"),
			About: "Delivery limit in UTF-8 bytes. Zero removes the limit. Discussions use 10240. Ignored in custom and none modes",
			Value: "0 for no limit, or 256–65536. Default 4096",
		},
		"assistant.conversation_topics_context": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_conversation_topics_context"),
			About: "off by default; when on, each turn's context and compaction recovery list the conversation's open topics. " +
				"The topics bar and topic organization work either way. Applies from the next turn",
			Value: "true or false",
		},
		"assistant.conversation_topics_auto": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_conversation_topics_auto"),
			About: "Off by default. Enable automatic topic updates after a conversation turn ends. You can refresh topics yourself at any time.",
			Value: "true or false",
		},
		"assistant.main_tasks_quiet": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_main_tasks_quiet"),
			About: "on (the default): tasks the main conversation opens (task_plan, agent_start) send no pushes, stay off the Live Activity and " +
				"task badges, and the main conversation is told when one is done, waits for the user or fails instead; off: they notify like any agent. " +
				"Applies to tasks opened from now on",
			Value: "true or false",
		},
		"assistant.daemon_alert_targets": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_daemon_alert_targets"),
			About: "Explicit conversation ids allowed to receive personad daemon-alert wake requests. Empty denies every alert. " +
				"Only active, non-Space, non-outside direction supervisors are eligible; main, ordinary, guest, background, archived and side conversations are refused",
			Value: "JSON array of conversation ids, or a comma-separated string",
		},
		"assistant.promise_check": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_promise_check"),
			About: "on (the default): after a main or direction-lead reply with a narrow explicit follow-up promise and no recorded to-do, task dispatch, follow-up schedule or question card in the same turn, queue one advisory to record the work or explicitly decline it; never blocks or rewrites the reply",
			Value: "true or false",
		},
		"assistant.approval_mirror_main": {
			Title: "Show approvals in the main chat",
			About: "on (the default): a non-private approval for a change in another Assistant conversation also appears in the main conversation; " +
				"read-only requests stay in their original conversation, and answering either copy of a routed request resolves the same request. Off applies to new cards. Agent, private and health conversations are unchanged",
			Value: "true or false",
		},
		"assistant.approval_plain_explain": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_approval_plain_explain"),
			About: "Off by default. When on, the Sorting model receives the tool name and arguments of hard-to-summarize Web approvals to explain their effects.",
			Value: "true or false",
		},
		"assistant.cross_space_borrow_enabled": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_cross_space_borrow"),
			About: "Off by default. When on, the user's own turn in the main conversation may read a private space's conversation (such as health) once, read-only, after a fresh confirmation on the phone each time; the turn that holds it is skipped by memory dreaming and chat search, and it cannot write the shared knowledge base",
			Value: "true or false (default false)",
		},
		PromptDirectKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_prompt_direct"),
			About: "Only has an effect while assistant.orchestration_policy is autonomous, where unset means on: the main conversation gets the direct prompt " +
				"(a minimal instruction file, a short pointer to its supervision policy, which is kept in a file beside the instructions, and each turn's " +
				"context cut to the time and what needs the owner; the rest comes from tools and the persona-work skill). Direction leaders get the direct " +
				"per-turn context too (their role, the time, what needs the owner, and the owner's rulebooks and decisions) while their complete " +
				"supervision policy and direction notes stay in their system prompt. Store false to keep the standard " +
				"prompt under autonomous. Under guided the standard prompt always applies, whatever is stored. The main conversation and the leaders change prompt when they " +
				"next restart while idle. get shows the effective value, its source and the stored value; set changes the stored value",
			Value: "true or false (unset: on under autonomous)",
		},
		PromptWorkerSlimKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_prompt_worker_slim"),
			About: "Off by default. When on, newly started task workers receive shorter instructions tailored to their assignment." +
				promptSlimTierNote,
			Value: "true or false",
		},
		"assistant.start_requested_tasks": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_start_requested_tasks"),
			About: "on (the default): task_plan tasks marked user_requested (the user asked for that very task in this turn) start at once " +
				"instead of waiting for " + i18n.T(i18n.Default, "assistant-settings_tool.label_plan_start") + " on the plan card; off: only read-only tasks and remembered kinds start without asking",
			Value: "true or false",
		},
		"assistant.supervised_tasks_quiet_unread": {
			Title: "Keep supervised task sessions out of Unread",
			About: "off (the default): supervised task sessions (agent_start / task_plan) appear in Unread as usual. " +
				"on: treat assistant/leader-dispatched supervised task sessions as digested by their supervisor so they stay out of Unread and finished-turn pushes unless escalated (needs_you) or replied to directly by the owner",
			Value: "true or false",
		},
		"assistant.idle_auto_compact": {
			Title: "Compact idle conversations",
			About: "on (the default): compact an idle conversation when the idle time and context size thresholds are both reached. " +
				"Antigravity assistant chats (the main chat and leader chats among them) follow it and the two settings below too",
			Value: "true or false",
		},
		"assistant.idle_auto_compact_main_leads_only": {
			Title: "Compact idle only the main and direction conversations",
			About: "off (the default): every idle Assistant conversation can be compacted before release. " +
				"on: proactive idle compaction applies only to the main conversation and direction (leader) conversations; " +
				"other one-off Assistant conversations are released at their idle timeout without an idle compaction. " +
				"Compaction before a message when the context is nearly full is unchanged, as are task Agent sessions and their own thresholds",
			Value: "true or false",
		},
		AutoFreshSegmentKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_auto_fresh_segment"),
			About: "Off by default. Start a new section within an idle long-running chat, keeping its earlier messages and carrying a summary forward. Only named fields change; the file still supplies the other policy settings.",
			Value: fmt.Sprintf("partial object {enabled?, idle_minutes? (%d–%d, default %d), min_compactions? (0–%d, default %d), max_items? (0–%d, default %d), max_tokens? (0–%d, default %d)}",
				segmentrotate.MinIdleMinutes, segmentrotate.MaxIdleMinutes, segmentrotate.DefaultIdleMinutes,
				segmentrotate.MaxMinCompactions, segmentrotate.DefaultMinCompactions,
				segmentrotate.MaxItemsLimit, segmentrotate.DefaultMaxItems, segmentrotate.MaxTokensLimit, segmentrotate.DefaultMaxTokens),
		},
		"assistant.idle_auto_compact_minutes": {
			Title: "Idle time before compaction",
			About: "minimum idle time before automatic compaction; 30 minutes by default",
			Value: "a whole number from 1 to 1440",
		},
		"assistant.idle_auto_compact_tokens": {
			Title: "Context size before compaction",
			About: "minimum context size before idle automatic compaction; 300000 tokens by default. Once saved, it is also the size " +
				"at which the main chat is compacted before its idle process is let go (assistant.idle_release_minutes), " +
				"whatever assistant.idle_auto_compact says; never saved, that compaction stays at 75% of the conversation's window. " +
				"Does not control post-turn main-chat auto-compaction (use assistant.main_auto_compact_tokens instead)",
			Value: "a whole number from 10000 to 10000000",
		},
		"assistant.main_auto_compact_tokens": {
			Title: "Post-turn compaction threshold for the main chat",
			About: "0 (the default): post-turn auto-compaction of the main chat triggers at 75% of the effective compaction window " +
				"(the smaller of context_window and assistant.main_compact_window, or context_window when main_compact_window is 0). " +
				"Set a token count to override that threshold explicitly, or 0 to restore the 75% default. " +
				"Independent of assistant.idle_auto_compact_tokens, which governs idle-time and pre-release compaction",
			Value: "0 (default 75% of effective window), or a whole number from 10000 to 10000000",
		},
		"assistant.main_auto_compact_turn_end": {
			Title: "Compact main chat at turn end before supervision wakes",
			About: "off (the default): keeps the standard settle delay and waits for queued relays to clear before post-turn " +
				"auto-compaction. When on (with assistant.idle_auto_compact enabled), an over-threshold main chat compacts " +
				"shortly after turn end (5s settle cap) and ahead of queued or direct unattended supervision wakes, " +
				"without interrupting owner messages or card answers. Pair with assistant.main_auto_compact_tokens (down to 10000) " +
				"for a lower threshold",
			Value: "true or false",
		},
		"assistant.agy_idle_auto_compact": {
			Title: "Compact idle Antigravity sessions",
			About: "on (the default): proactively compact Persona-managed Antigravity sessions once both their idle time and context size thresholds are reached. " +
				"Task agents use assistant.agy_idle_auto_compact_minutes and _tokens. Antigravity assistant chats (including the main chat and leader chats) " +
				"use assistant.idle_auto_compact, assistant.idle_auto_compact_minutes and _tokens, like other main chats. Off stops both",
			Value: "true or false",
		},
		"assistant.agy_idle_auto_compact_minutes": {
			Title: "Antigravity task agent idle time before compaction",
			About: "An Antigravity task agent must be idle for at least this long before automatic compaction. The default is 10 minutes. " +
				"Antigravity assistant chats use assistant.idle_auto_compact_minutes instead",
			Value: "a whole number from 1 to 1440",
		},
		"assistant.agy_idle_auto_compact_tokens": {
			Title: "Antigravity task agent context size before compaction",
			About: "An Antigravity task agent needs at least this much context before automatic compaction. The default is 200,000 tokens. " +
				"Antigravity assistant chats use assistant.idle_auto_compact_tokens instead",
			Value: "a whole number from 10000 to 10000000",
		},
		"assistant.idle_release_minutes": {
			Title: "Main chat stays loaded when idle",
			About: "how long the main chat's process stays loaded after its last activity before it is let go (it resumes on the " +
				"next message); 20 minutes by default. Just before, it is compacted when its context is large (assistant.idle_auto_compact_tokens " +
				"once saved). Kept below an hour so that compaction still reads the prompt cache. Applies from the main chat's next message",
			Value: "a whole number of minutes from 5 to 55",
		},
		"assistant.readonly_mode": {
			Title: "Read-only task protection",
			About: "sandbox (the default) keeps current runtime protection: Codex uses a read-only sandbox, while Claude uses " +
				"bypassPermissions and a first-message read-only instruction. prompt keeps the instruction without forcing plan " +
				"mode or a read-only sandbox; normal launcher permissions still apply. Instructions are not a security boundary. " +
				"Applies to new task starts and retries, not running agents. Switch back to sandbox to restore the default",
			Value: "sandbox or prompt",
		},
		"assistant.orchestration_policy": {
			Title: "Task orchestration policy",
			About: "two tiers. guided (Default) keeps step-by-step workflow instructions and strict ceremony checks. autonomous " +
				"(full autonomy, opt-in) keeps all safety, ownership, delivery-gate, and anti-runaway guardrails while replacing " +
				"tactical workflow scripts with concise principles, softening non-safety ceremony refusals into advisories, " +
				"and surfacing unstarted backlog after task closeout; only the owner can enable it, directly in App or Web Settings " +
				"with explicit confirmation, and it can never be escalated via persona_settings or any AI/MCP tool. Switching down " +
				"to guided takes effect immediately. autonomous also turns on assistant.prompt_runtime_slim, assistant.prompt_context_dedup " +
				"and assistant.prompt_worker_slim whatever they store, without rewriting them; under guided each applies as stored. " +
				"autonomous also gives the main conversation the direct prompt unless assistant.prompt_direct is stored false. " +
				"The retired balanced tier model_led is accepted on write and saved as guided",
			Value: "guided or autonomous (persona_settings may only set guided)",
		},
		CapabilityPinningKey: {
			Title: i18n.T(i18n.Default, "assistant-capabilities.pinning_title"),
			About: "show or change which Persona tools, external MCP servers and skills stay loaded; writes require owner approval and return the exact undo update",
			Value: `{kind: "tool"|"mcp_server"|"skill", name, mode: "default"|"pinned"|"folded", scene?: "*"|"main"|"leader"|"ordinary"|"space"}; or {updates: [...]}; or {reset_all: true}`,
		},
		CapabilityUsageKey: {
			Title: "Tool and skill usage",
			About: "the main chat's last seven days of capability calls, always-loaded context budget, and pin or fold recommendations",
			Value: "read-only (get)",
		},
		ToolSurfaceKey: {
			Title: i18n.T(i18n.Default, "assistant-capabilities.tool_surface_title"),
			About: "load common Assistant tools first in the main chat and direction chats. Owner approval is required. An explicit manager.json value takes precedence",
			Value: `"legacy" (default) or "compact". Get reports the configured and effective modes`,
		},
		"assistant.max_rework_rounds": {
			Title: "Maximum rework rounds",
			About: "how many consecutive stalled or low-ROI rework rounds a task may take before escalating to needs_user, " +
				"and the round at which autonomous begins adding rework ROI reminders. 2 by default; always capped at 10 (the " +
				"hard overall rework safety valve). Applies to subsequent task reviews",
			Value: "a whole number from 1 to 10",
		},
		ReworkEscalationKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_rework_escalation"),
			About: "off by default. On, a task sent back for rework follows a per-collaboration-role ladder: retry the same " +
				"candidate with the review feedback, raise effort one level (skipped for models without effort levels such as " +
				"seed), or continue on the tier's next ordered candidate with a handoff brief. Idle/no-progress stalls count as " +
				"one failure by default; external input and new/changed requirements do not. At the ladder's end it keeps " +
				"retrying the top candidate or hands the task to the owner. The existing maximum-rework-rounds safety cap to " +
				"needs_user stays in force. When off, model choice is unchanged and follows quota/availability only",
			Value: `{"enabled":bool,"idle_failure":bool,"top_action":"retry_top"|"owner","excluded_kinds":[…],` +
				`"ladders":{"<tier>":["retry"|"effort+"|"next"|"stay",…]}}; an empty document is the off default`,
		},
		ReportLinesKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_report_lines"),
			About: "The one-line summary a model writes of each progress report a task's Agent sends, shown in Progress. " +
				"enabled (default true): off writes no summary and the report's own text shows. debounce_seconds " +
				"(default 60, 0-3600): at most one summary per task per window; the newest report in a window gets it " +
				"when the window ends. Reports are kept and shown either way",
			Value: `{"enabled":bool,"debounce_seconds":0-3600}; omitted fields keep the current value`,
		},
		TerminalCooldownKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_terminal_cooldown"),
			About: "Pause background requests to a model that answers with a deterministic unsupported/unavailable " +
				"terminal error, then probe once after the cooldown and resume if it works again. enabled (default true) " +
				"gates the pause; match strict (default) trips only on strong unavailable wording, broad keeps the shipped " +
				"trigger set; notify (default true) sends the owner one reminder per period. cooldown is a Go duration " +
				"from 1m to 2h (default 15m); the operator PERSONA_MODEL_TERMINAL_COOLDOWN override still wins for the term",
			Value: `{"enabled":bool,"match":"strict"|"broad","notify":bool,"cooldown":"15m"}; omitted fields keep the current value`,
		},
		KBRewritePacingKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_kb_rewrite_pacing"),
			About: "How often the knowledge base may rewrite its summaries in the background. A chat is summarized again at most " +
				"every chat_min_interval (default 3h) unless chat_min_lines new messages wait (default 50); a project's summary is " +
				"rewritten at most every project_cooldown (default 4h), with the news in between folded into one rewrite (a " +
				"kb_update of the project with refresh true goes first); a project's knowledge points are distilled at most every " +
				"distill_cooldown (default 6h); a topic is merged once merge_batch candidates wait (default 20) or the oldest has " +
				"waited merge_wait (default 12h). Nothing is dropped: what waits is rewritten when its wait ends. Durations are " +
				"from 0s (no wait, as before pacing) to 168h. Applies within five minutes",
			Value: `{"chat_min_interval":"3h","chat_min_lines":50,"project_cooldown":"4h","distill_cooldown":"6h",` +
				`"merge_batch":20,"merge_wait":"12h"}; omitted fields take their defaults`,
		},
		RecordingDayAudioUploadKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_recording_day_audio_upload"),
			About: "Allow compatible phones to upload all-day recording audio to this hub's temporary staging area. " +
				"false (the default) leaves audio on the phone; true enables upload only on hubs that also opt into " +
				"day-audio staging. Staged audio keeps the existing retention and acknowledgement rules",
			Value: "true or false",
		},
		QuotaRoutingKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_quota_routing"),
			About: "How quota weighs on which candidate of a role a dispatch runs on. mode shadow (default) keeps the " +
				"earlier chooser deciding and records next to each decision what quota routing would have chosen; on lets " +
				"quota routing decide for roles whose candidate policy is not ordered; off turns it off entirely. A change " +
				"applies to the next dispatch, with no restart. lambda (default 2, 0 to 10) is how strongly a candidate's " +
				"routing score weighs on its measured efficiency. unlimited_execution_score (default 60) and " +
				"unlimited_judgment_score (default 10) are an unlimited pool's routing score, 0 to 100, for execution and " +
				"judgment roles. A candidate with at least quality_min_samples (default 8) accepted rounds on a role and a " +
				"first-pass rate under quality_first_pass (default 0.35) is used only as a last resort for " +
				"quality_hold_hours (default 24). auto_include_unlimited (default true) lets execution roles add healthy " +
				"unlimited pools as candidates while mode is on",
			Value: `{"mode":"off"|"shadow"|"on","lambda":number,"unlimited_execution_score":number,` +
				`"unlimited_judgment_score":number,"quality_min_samples":int,"quality_first_pass":number,` +
				`"quality_hold_hours":int,"auto_include_unlimited":bool}; omitted fields keep the current value`,
		},
		"assistant.autopull_idle_directions": {
			Title: "Idle direction autopull",
			About: "off by default (false). Active only when assistant.orchestration_policy is autonomous and " +
				"auto_supervision_mode is all or outcomes: periodically scans " +
				"active directions with open capacity and quietly wakes idle direction leaders that have unattended-eligible " +
				"ready to-dos. Skips during usage-limit cooldowns or when execution nodes lack headroom, stays quiet during " +
				"todos_v2_quiet_hours, and never bypasses P0 owner-approval gates",
			Value: "true or false",
		},
		"assistant.autopull_replenish_idle_directions": {
			Title: "Idle direction autopull replenishment",
			About: "off by default (false). Active only when assistant.orchestration_policy is autonomous, " +
				"auto_supervision_mode is all, and assistant.autopull_idle_directions is true: quietly wakes " +
				"idle repo-bound direction leaders with zero active agents and zero unattended-eligible ready to-dos " +
				"(at most once per 24h per direction, with exponential quality backoff) to run a read-only repo scan " +
				"and create 2-3 strictly internal ready engineering to-dos. Never triggers for non-repo directions, " +
				"stays quiet during todos_v2_quiet_hours, and never permits outbound messages, production releases, " +
				"spending, or P0 approval bypass",
			Value: "true or false",
		},
		"assistant.prioritize_owner_requests": {
			Title: "Prioritize direct owner requests",
			About: "off by default (false). When enabled, hub-verified owner-requested to-dos (created via authenticated " +
				"owner APIs, verified owner conversation turns, or owner-utterance triage) without an explicit owner " +
				"priority override automatically rank ahead of non-owner-requested items in supervisor ready-backlog hints, " +
				"idle-direction autopull selection, competing admission/placement/workspace retry queues, and priority-ordered " +
				"to-do views, while still honoring dependency prerequisites, due-date constraints, and admission limits",
			Value: "true or false",
		},
		"assistant.task_workspace_preference": {
			Title: "Task workspace preference",
			About: "prefer-existing (default) reuses a free task directory. prefer-new isolates writable Git tasks. Read-only tasks use their original directory. Busy Git directories use a new workspace. Explicit choices take precedence. New workspaces follow naming rules on supported computers",
			Value: "prefer-existing or prefer-new",
		},
		"assistant.recording_audio_days": {
			Title: "Keep recording audio",
			About: "how many days recording audio is kept: the phone and watch delete their local recordings (audio and their " +
				"copy of the text) older than this; the hub keeps no meeting audio past its minutes. 14 by default. " +
				"The text in the knowledge base follows assistant.recording_text_days",
			Value: "0 or forever, or a whole number of days, 1–3650",
		},
		"assistant.recording_text_days": {
			Title: "Keep recording text",
			About: "how many days a recording's text stays in the knowledge base (kind recordings): its transcript, summary and " +
				"live log, whether a phone, a watch or an extension wrote it (meeting notes, imported transcripts). Past it the " +
				"text is deleted; minutes follow assistant.minutes_days. 0 (or forever) keeps it until the user deletes it, " +
				"which is the default",
			Value: "0 or forever, or a whole number of days, 1–3650",
		},
		"assistant.recording_days": {
			Title: "Keep recording audio (old name)",
			About: "old name of assistant.recording_audio_days, kept for compatibility: reads and sets the same value",
			Value: "0 or forever, or a whole number of days, 1–3650",
		},
		"assistant.minutes_days": {
			Title: "Keep meeting minutes",
			About: "how many days a meeting recording's minutes stay in the knowledge base. Past a finite " +
				"assistant.recording_text_days its transcript, summary and live log are deleted and only the minutes (and the " +
				"recording's metadata) stay, still searchable and readable with kb_get, until this many days after the meeting; " +
				"then the rest goes too. Never fewer than assistant.recording_text_days (forever while the text is kept " +
				"forever). 0 (or forever) keeps minutes until the user deletes them, which is the default",
			Value: "0 or forever, or a whole number of days, 1–3650",
		},
		"assistant.kb_topics": {
			Title: "Organize knowledge points by topic",
			About: "on (the default): the knowledge base pulls durable knowledge (concepts, decisions, practices, pitfalls, facts, open " +
				"questions) out of the projects' timelines and the chats' summaries and files it by topic (kind topics), a few model calls " +
				"a round on the knowledge base's model; off: no more calls, the topics already written stay",
			Value: "true or false",
		},
		"assistant.main_background_folded": {
			Title: "Fold background rounds",
			About: "on (the default): in the apps, a main-conversation round the user did not start (another conversation's " +
				"conversation_send / conversation_new message, a scheduled task or follow-up) is one line that opens on request, and " +
				"a scheduled task's prompt is not shown; rounds that asked or told the user something (ask_user, notify_user, a " +
				"task_review verdict card) stay shown. Off: every round is shown in full. Display only: what runs is unchanged",
			Value: "true or false",
		},
		"assistant.fold_routine_relay_replies": {
			Title: "Fold routine relay replies",
			About: "off by default. When background rounds are folded in the main chat, keep routine replies from other conversations in their expandable round and skip their ordinary finished notification. Explicit owner notifications and errors retain their normal behavior.",
			Value: "true or false",
		},
		"assistant.main_background_holds_turn": {
			Title: "Background rounds wait for my next message",
			About: "off (the default): every message the hub puts into the main conversation starts a round there. on: a background message into the main conversation waits beside it, above the composer, and goes in with the owner's own next message there instead of starting a round: an unmanaged supervision digest with no decision in it, a quiet task's finished notice, another conversation's ordinary message, a spawned conversation's silent end or task end, and a delivery PR's news. What waits on the owner's decision (needs_you, a task that needs, was interrupted or failed, a failed spawned conversation, an escalated or failed start, a stuck task), is an urgent conversation relay, carries their own words, answers them, is any card relay, or is tracked for delivery (an outbox-owned to-do delivery or a deferred task-result report) still goes in at once. What waits shows above the composer and keeps the most recent 20, expiring after 7 days like any kept message. Delivery only: how a round runs, its context and compaction are unchanged. Applies at once",
			Value: "true or false",
		},
		scheduledrun.MainBackgroundToNotificationsKey: scheduledrun.SettingCatalogEntry(),
		"assistant.main_compact_window": {
			Title: "Compaction window for the main chat and directions",
			About: "400000 (the default): the main conversation and each leader conversation (a direction's lead, " +
				"assistant.leaders) are compacted at about this many tokens (and sent /compact when idle at 75% of it) instead " +
				"of their model's whole window, when they run on a launcher Persona manages that declares a larger one; fewer " +
				"tokens re-read every turn and rewritten after a long pause, while early details stay in the task ledger and the " +
				"old conversation. 0: the launcher's window, as for every other conversation and Agent. Applies from each one's " +
				"next message while it is idle. On Antigravity every Assistant conversation, not only these, also compacts " +
				"silently between turns at this size",
			Value: "0, or a whole number of tokens, 100000–10000000",
		},
		"assistant.recent_task_chats": {
			Title: "Show scheduled task chats in Recent",
			About: "off (the default): the sidebar's Recent in the apps leaves out the chats a scheduled task or the background " +
				"supervisor started (they stay in All chats and under Scheduled Tasks); on: Recent lists them by last activity with " +
				"the user's other chats, within its usual count. One value for all of the user's devices. Display only: what runs " +
				"is unchanged",
			Value: "true or false",
		},
		"assistant.sidebar_derived_nav": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_sidebar_derived_nav"),
			About: "off (the default): uses the standard unified sidebar and navigation. on: splits the sidebar into Chats, Dispatched, " +
				"and Local tabs with origin filters, inline derived work popovers, and session lineage links across connected clients. " +
				"Display only: no conversations, to-dos, or sessions are altered",
			Value: "true or false",
		},
		VisualEvidenceAnyPathKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_visual_evidence_any_path"),
			About: "off (the default): task_review screenshot paths are limited to the task agent workspace, the hub artifact root " +
				"and the manager scratch directory. on: any absolute path on this computer is admitted after magic-byte image checks " +
				"(PNG, JPEG, WebP, GIF, BMP), the 5 MiB cap, symlink/directory/empty-file refusal and credential-location denial " +
				"(.ssh, .env, keys/certificates, the Persona data directory except its assistant scratch tree). Validated bytes are " +
				"copied into the task's private evidence store",
			Value: "true or false (default false)",
		},
		"assistant.meeting_attendance_default": {
			Title: "Persona in recorded meetings",
			About: "the role a meeting recording on the phone pre-selects (the user can still change it when it starts): off (the " +
				"default) only records and makes minutes afterwards; listener follows the meeting in a session and answers questions " +
				"on the phone's screen; participant also says the answers aloud. Applies to recordings started from now on",
			Value: "off, listener or participant",
		},
		"assistant.meeting_transcription_default": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_meeting_transcription_default"),
			About: prompts.RenderMeetingTranscriptionSetting(),
			Value: "device or hub",
		},
		DeliveryGateKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_delivery_gate"),
			About: "Minimum delivery requirement for supervised code tasks. Opening a PR is not completion. " +
				"merged (default): wait for delivery PRs to merge and related issues to close. live: also verify deployment. " +
				"off: no global requirement. Stricter task commitments still apply. Tasks without code delivery are unaffected. Changes require owner confirmation.",
			Value: "off, merged or live",
		},
		ExternalDeployVerifiersKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_external_deploy_verifiers"),
			About: "Use installed deployment verifier extensions for live delivery reviews and to wait for external deployments. Live reviews require a single matching environment. External waits name their environment explicitly.",
			Value: "true or false (default false)",
		},
		DoneNeedsDeliveryKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_done_needs_delivery"),
			About: "Legacy alias for assistant.delivery_gate: true sets live, false sets off. Prefer assistant.delivery_gate for merged. Changes require owner confirmation.",
			Value: "true or false",
		},
		"assistant.review_sample_percent": {
			Title: "Share of finished tasks to spot-check",
			About: "100 (the default): the done judge adds no per-criterion check. Below 100 it also checks each done_when criterion " +
				"and the delivery as evidence for review. Passing, failing, sampled and unsampled work all stay open as delivered, " +
				"awaiting their supervisor's task_review; the judge never accepts or closes a task. Applies from the next judgment on",
			Value: "a whole number, 0–100",
		},
		"assistant.leaders": {
			Title: "Directions",
			About: "empty (the default): ordinary conversations use main for supervision. A direction lead supervises the tasks it " +
				"plans or starts, and Agents explicitly assigned to it: ordinary signals, question cards, failed starts, retries, " +
				"task_review and cancellation stay with that lead. Only needs_user escalations go to the main conversation. " +
				"Main supervises its own tasks; explicit agent_transfer assignments persist across manager restarts",
			Value: "the whole list of leader conversation ids (conversations_list), [] for none",
		},
		BriefingWaitsKey: {
			Title: "Briefing wait rows",
			About: "thresholds for the deterministic per-direction wait rows in morning/evening facts. Defaults come from the existing " +
				"supervision floors: stalled_minutes=20 (superviseStallMin), silent_minutes=120 (superviseSilentMin), " +
				"orphan_minutes=10 (orphanOfflineAfter), card_minutes=3 (superviseNeedsAfter); max_rows=15 bounds only non-owner " +
				"rows per direction, and every owner-wait row is kept. These values do not change supervision notifications",
			Value: "the whole object {stalled_minutes, silent_minutes, orphan_minutes, card_minutes, max_rows}; minutes 1–10080, max_rows 1–100; null restores the defaults",
		},
		WeeklyReviewKey: {
			Title: "Weekly review",
			About: "whether Persona prepares a review of the owner's last seven days on its own each week, on which weekday and at " +
				"what local time, and which sources it may read; a review asked for by hand is prepared either way",
			Value: "the whole object {enabled, weekday 1 (Monday)–7 (Sunday), time \"HH:MM\", sources {todos, assistant}}; null restores the defaults (off, Friday 17:00, every source)",
		},
		"assistant.progress_away_hours": {
			Title: "Summary when I come back",
			About: "after how many hours away Persona sums up, when you come back, what became of your messages and tasks (Task Workspace)",
			Value: "hours: 0 (off) or 0.5–24; null restores the default, 2",
		},
		modapi.OwnerWordsTriageEveryKey: {
			Title: "How long my messages wait to be sorted",
			About: "with automatic task creation from your messages on (Task Workspace), the longest a message waits before " +
				"Persona sorts the waiting ones into tasks in one go; 20 waiting messages are sorted at once. Each sort is one " +
				"model call, so a longer wait makes fewer calls",
			Value: "whole minutes from 5 to 240; null restores the default, 15",
		},
		modapi.OwnerWordsTriageEnabledKey: {
			Title: i18n.T(i18n.En, "assistant-settings_tool.owner_words_triage_title"),
			About: i18n.T(i18n.En, "assistant-settings_tool.owner_words_triage_about"),
			Value: i18n.T(i18n.En, "assistant-settings_tool.owner_words_triage_value"),
		},
		"assistant.interject_background": {
			Title: "Follow-up messages while replying",
			About: "false (the default, Queue): a message the user sends while the assistant is still replying waits in queue on runtimes " +
				"(such as Antigravity) or until the foreground command or subagent ends in a Claude conversation; true (Send immediately): " +
				"follow-ups steer into the active turn at once on Antigravity (falling back to queue if options changed or an approval is open), " +
				"and on Claude Code 2.1.139 or later move foreground work to the background (it keeps running and reports when done) so " +
				"the message is answered at once. " +
				"Either way, a message the user sends into a round they did not start (supervision, a scheduled task or follow-up, another " +
				"conversation's message, a task's notice) preempts that round at once. " +
				"Applies from the next message",
			Value: "true or false",
		},
		"assistant.follow_defaults_across_agents": {
			Title: "Hand conversations off when the defaults move to another kind of agent",
			About: "off (the default): a conversation that follows the defaults keeps its own agent when they move to another kind of " +
				"agent (Claude Code and Codex, say). on: it is handed off to the defaults' launcher on its next message, through the " +
				"conversation switch, with that message as the new agent's first turn. It never interrupts a turn, a queue or another " +
				"switch; a handoff that fails waits 30 minutes before the same launcher is tried again. Applies from each " +
				"conversation's next message",
			Value: "true or false",
		},
		"assistant.claude_interactive": {
			Title: "Run Claude chats in interactive Claude Code",
			About: "off (the default): Claude assistant conversations run Claude Code in print mode (claude -p), as always. on: they run " +
				"the real interactive Claude Code in a private terminal on their computer instead, with the same instructions, tools, " +
				"permission mode and settings. Why: people report that on a Claude subscription print mode uses the 5-hour limit faster " +
				"than interactive use (Anthropic does not document this). Risk: Persona then drives a program made for a person, which " +
				"Anthropic may treat as a different kind of use than it is; an account restriction is possible. Changes: replies show " +
				"a block at a time instead of word by word; images reach Claude as files it reads; cancelling a queued message or Send " +
				"now is not available. Needs tmux on that computer; when the interactive start fails the conversation runs in print mode " +
				"and says why (Settings › Assistant › Runs on), trying again 10 minutes later. Applies to each conversation's next " +
				"start; a running idle one restarts with its next message",
			Value: "true or false",
		},
		"assistant.tui_submit_confirm": {
			Title: "Confirm messages submitted to interactive Claude Code",
			About: "on (the default): after pasting a message into interactive Claude Code and pressing Enter, Persona waits about three seconds and checks that the input box cleared and the transcript received the message. If the Enter was lost, it sends Enter again without re-pasting, up to three times; if that fails it marks the message undelivered instead of leaving the conversation showing thinking. off: the previous box-only check. Applies to interactive Claude Code conversations from the next message",
			Value: "true or false",
		},
		"assistant.load_all_tools": {
			Title: "Load every Persona tool up front",
			About: "off (the default): only the Persona tools conversations use often are sent in full with every request; the " +
				"others are listed by name and loaded with ToolSearch when needed, which keeps every request smaller. on: every " +
				"Persona tool is sent in full with every request, as before. Applies at once: running conversations are sent their " +
				"new tool list and new ones start with it (a conversation on a computer whose Persona is older than tool refresh " +
				"keeps its tools until its process restarts)",
			Value: "true or false",
		},
		"assistant.tool_folding": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_tool_folding"),
			About: "off: the manager marks tools with the established core/leader loading rule and the tool reply is " +
				"unchanged. on (the default): the manager decides per conversation scene with the shared toolfold policy " +
				"(a small fixed core set per scene; coding Agents are marked too) and marks the reply with folding; the protocol " +
				"meta-tools (persona_tools_search / persona_tool_call) are advertised by personad mcp. " +
				"assistant.load_all_tools=true still forces every tool direct. Applies at once: running conversations are " +
				"sent their new tool list",
			Value: "true or false",
		},
		"assistant.tool_folding_sensitive": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_tool_folding_sensitive"),
			About: "exclude (the default): high-sensitivity tools (privileged execution, credential stores, network operations, " +
				"desktop/device control, endpoint probing; an exact reviewed table, never name heuristics) are excluded by default " +
				"from unrelated scenes' tool lists, search and calls; Main and Leader fold " +
				"them but keep them discoverable, and an explicit allowlist can reopen a tool. fold: high-sensitivity tools are " +
				"only folded behind the discovery meta-tools. Orthogonal to assistant.tool_folding so it can be rolled back independently.",
			Value: "exclude or fold (default exclude)",
		},
		"assistant.agent_tasks": {
			Title: "Every Agent Persona starts is a supervised task",
			About: "off (the default): assistant-dispatched task_plan, agent_start and agent_send task work is still supervised by its planning lead or main. " +
				"on: manually linked user to-dos and reporting-Agent compatibility are supervised too; an Agent opened by hand on the Agents " +
				"page is not adopted merely because it did work. Agents started by hand in a terminal are left alone. Costs model calls " +
				"(the done judge, supervision turns). Applies from the next start, turn end and report",
			Value: "true or false",
		},
		"assistant.task_lessons": {
			Title: "Learn from finished tasks",
			About: "off (the default): nothing is learned from accepted tasks. on: when the supervisor accepts a task that needed " +
				"corrections (a rework round, a criterion not met, the user's answer to one of its questions, a scope change, far " +
				"more time than estimated), a background model (Information processing) writes up to three lessons for the task's " +
				"project (a mistake that came back, background the user had to add, a step that wasted time, a better way to work), " +
				"and every new Agent of that project gets the most repeated ones before its first prompt. A smooth task makes no " +
				"model call. The user sees, edits and deletes the lessons on the project's page in Knowledge; a deleted one is not " +
				"learned again. Applies from the next acceptance and the next new Agent",
			Value: "true or false",
		},
		"assistant.accept_goal_landing_check": {
			Title: "Check accepted work against its landing goal",
			About: "off (the default): task_review accepted closes a task on its criteria and the delivery gate as before. " +
				"on: when the brief goal or completion mode asks for a merge, pull request, release or deployment and the delivery " +
				"has no PR, merge or deploy evidence (only a local branch/commit or report), bare accepted is refused with the remedy " +
				"(linked landing follow-up, rework, or needs_user). Deterministic keyword and delivery-state rules only; no model call. " +
				"Applies from the next task review",
			Value: "true or false",
		},
		"assistant.accept_unlanded_followup_required": {
			Title: "Require a follow-up for unlanded deliveries",
			About: "off (the default): a task whose delivery is only a local commit, draft, proposal or report can be accepted without " +
				"another to-do. on: such a delivery must carry an open linked follow_up_todo_id with deferred_scope before accepted " +
				"closes the task, unless landing evidence (PR, merge or deploy) exists. Pure research/report goals are exempt. " +
				"Applies from the next task review",
			Value: "true or false",
		},
		"assistant.handoff_requires_structure": {
			Title: "Require structured cross-conversation handoffs",
			About: "off (the default): a chat sentence saying another conversation handles the remaining PR/CI/release work is enough " +
				"for acceptance as before. on: when the review or final report delegates closeout to the main or another conversation, " +
				"accepted is refused unless the handoff is structural: a linked follow-up, a successful agent_transfer or todo_update " +
				"transfer_supervision, or an agent_send handoff. Applies from the next task review",
			Value: "true or false",
		},
		"assistant.memory_dreaming": {
			Title: "Consolidate preferences into memory",
			About: "off (the default, or follows manager.json's assistant.memory_dreaming until changed here): nothing runs in the background. " +
				"on: while the main chat on a personal computer is idle, a background pass (at most once a day, using the Information processing model) " +
				"summarizes durable preferences and explicit corrections from recent user messages into an editable dreaming.md note in Memory, " +
				"excluding Health, other chats, tool output, and automated messages. Turning off stops future passes while keeping existing notes. " +
				"Applies from the next idle check",
			Value: "true or false",
		},
		"assistant.memory_dreaming_leaders": {
			Title: "Also learn from direction-leader chats",
			About: "off by default. When assistant.memory_dreaming is on, turning this on lets the same background consolidation also read the " +
				"owner's explicit corrections in active direction-leader conversations on the assistant's computer (at most a few leaders per idle " +
				"tick, each with its own daily watermark). The distilled rules still go into the assistant's single dreaming.md note; leader chats " +
				"are only a source and are never written. Applies from the next idle check.",
			Value: "true or false",
		},
		"assistant.done_close_minutes": {
			Title: "Stop completed Agents after",
			About: "How many quiet minutes a done or idle Agent with explicit completed work evidence may wait before " +
				"Persona closes its terminal; the transcript and conversation stay available. Waiting on the owner, " +
				"running work, unresolved cards and open responsible to-dos still protect it. 0 turns this completed-tier " +
				"close off; the default is 30 minutes. Changes apply to the next idle-close evaluation",
			Value: "a whole number of minutes from 0 to 525600 (default 30; 0 disables this tier)",
		},
		"assistant.close_ended_terminals": {
			Title: "Close an Agent's terminal when it ends",
			About: "off (the default): an Agent's terminal tab stays open after it stops, with the shell it ran in, until the user " +
				"closes it. on: when an Agent Persona started ends, Persona closes the tab it opened for it, the way Archive and " +
				"close does: when its task is done or cancelled (an idle Agent), when it is stopped for being idle or completed " +
				"(idle_close_hours / done_close_minutes), " +
				"and when it quits by itself or is told to (/exit). " +
				"Never closed: a busy Agent (working, waiting for an answer, background work, subagents or workflows running, a " +
				"/loop, queued messages, a server it runs), one the user stopped with Stop, and " +
				"terminals Persona did not open. The conversation is kept and can be resumed in a new tab. Applies from the next " +
				"Agent that ends",
			Value: "true or false",
		},
		"assistant.agent_card_supervision": {
			Title: "Which Agents go to a supervisor first",
			About: "controls which ordinary Agents' questions, tool permissions, plans and terminal dialogs go to a supervising " +
				"conversation first before reaching the user. main_only (the default): only ordinary Agents on an open supervised " +
				"to-do originated by Persona's main conversation go to a supervisor first; manual standalone Agents and Agents " +
				"started by other conversations go straight to the user. supervised: any ordinary Agent on an open supervised " +
				"to-do (main, direction leads, live side conversations) goes to its supervisor first; standalone Agents go " +
				"straight to the user. all: every ordinary Agent goes to a supervisor first (supervised tasks via their " +
				"supervisor, standalone Agents' ordinary permissions/questions via the main conversation). off: no ordinary " +
				"Agent goes to a supervisor first (every ordinary Agent's card goes straight to the user; also skips question " +
				"delegation). Narrowing the scope hands over cards a supervisor is currently holding outside the new scope. " +
				"Unchanged in every scope: the assistant's own conversations' internal cards keep their reviewer, and owner-only " +
				"cards always reach the user. Applies from the next card",
			Value: "off, main_only, supervised or all",
		},
		"assistant.agent_cards_to_owner": {
			Title: "Agents' cards come straight to me",
			About: "older on/off form of assistant.agent_card_supervision: reads true only when the scope is off; true sets the " +
				"scope to off (every ordinary Agent's card goes straight to the user, releasing held cards), false sets it to " +
				"main_only (the default). Prefer assistant.agent_card_supervision (off / main_only / supervised / all). " +
				"Applies from the next card",
			Value: "true or false",
		},
		"assistant.inbox_signals": {
			Title: "Tell a task's supervisor about new Inbox messages on it",
			About: "off (the default): an Inbox message the AI twin's judge links to a task only reaches the twin's handling chat " +
				"(and a message card once it drafts a reply). on: new messages from other people linked to a supervised task also " +
				"reach the task's supervisor (its leader conversation, else the main conversation) as an inbox entry of the next " +
				"supervision message, several collapsed into one per task with their count. Needs the Inbox AI twin, which makes the " +
				"link; Persona's own sends, bot chats and tasks waiting for the user's decision never raise one. Costs supervisor " +
				"turns. Applies from the next new message",
			Value: "true or false",
		},
		"assistant.auto_supervision_mode": {
			Title: "Automatic supervision messages",
			About: "all (the default): the assistant sends every follow-up message about supervised tasks on its own (they wake the " +
				"main conversation, a leader or the background supervisor, and each costs a model turn). outcomes: only the one-shot " +
				"ones a supervisor has to act on, when a task finishes for review, stops unfinished, fails, its Agent reports done, " +
				"blocked or a question, or a decision or the user's attention is needed; the routine checks while a task runs " +
				"(stalled, no progress, estimates, review nudges, schedule checks, the parked summary, PR and Inbox side signals) " +
				"are dropped, and those still waiting are withdrawn once. off: it sends none, queues none and schedules none, and " +
				"what was waiting is withdrawn once. Not affected: the task ledger and states, the user's own questions and " +
				"task_review, approval and permission cards, and the safety checks. A wider mode takes only what happens " +
				"afterwards. Applies at once",
			Value: "all, outcomes or off",
		},
		"assistant.supervision_triage": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_supervision_triage"),
			About: "off (the default) sends eligible routine reminders through ordinary delivery. on asks the Sorting model " +
				"whether each eligible reminder should wake the supervisor or wait for the morning and evening briefings. " +
				"Applies to new decisions as soon as the owner approves the change",
			Value: "true or false",
		},
		PromptContextDedupKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_prompt_context_dedup"),
			About: "off by default. On groups follow-up signals for the same task and skips repeating About Me notes when recovering after compaction." +
				promptSlimTierNote,
			Value: "true or false",
		},
		ScheduleConclusionRelayKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_schedule_conclusion_relay"),
			About: "off by default. On puts each scheduled run's conclusion (the task title, the answer up to a length cap " +
				"and a link to its conversation) into the main conversation as a quiet message that does not wake it, unless " +
				"the run ended with schedule_run_quiet or ran in the main conversation itself; a failed run is relayed too. " +
				"Applies from the next run" + promptSlimTierNote,
			Value: "true or false",
		},
		ScheduleLauncherFallbackKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_schedule_launcher_fallback"),
			About: "off by default. On reruns a scheduled run that hit its usage limit or failed to start once, at once, on " +
				"the next launcher of its role (the task's tier, else the default collaboration role) in a new conversation " +
				"for that round only. When that rerun fails too, or a task fails twice in a row, the main conversation gets a " +
				"quiet message that does not wake it and the Inbox a row. Applies from the next run" + promptSlimTierNote,
			Value: "true or false",
		},
		"assistant.auto_supervision_messages": {
			Title: "Automatic supervision messages",
			About: "older on/off form of assistant.auto_supervision_mode: reads true unless the mode is off; true sets the mode " +
				"to all, false to off (withdrawing what was waiting once). Prefer assistant.auto_supervision_mode (all / outcomes / " +
				"off). Applies at once",
			Value: "true or false",
		},
		"inbox.todo_forward.enabled": {
			Title: "Auto-forward PR/Issue Inbox events to the bound to-do's Agent",
			About: "off (the default): Inbox ingestion performs zero automatic forwards to task Agents. on: incoming Inbox items " +
				"with an exact canonical GitHub PR or Issue URL bound to an open to-do's pr_url or todo_repositories are " +
				"deterministically forwarded (zero LLM calls) to that to-do's latest bound Agent (direct send if idle, queued if " +
				"working, resumed on non-user stops), wrapped in an untrusted-content envelope with self-author suppression and " +
				"idempotent deduplication; unavailable Agents fall back to the supervising conversation. Applies from the next " +
				"Inbox round",
			Value: "true or false",
		},
		"inbox.triage_cooldown_minutes": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_inbox_triage_cooldown_minutes"),
			About: "10 by default. When new activity reaches an Inbox item the triage model already sorted, the item waits " +
				"at least this many minutes after the model's last sort before the model is asked again, and everything that " +
				"came meanwhile is sorted at once. A direct message, an @ of the owner, a message naming the owner or one of " +
				"their aliases (owner_aliases), a reply to or in the thread of the owner's own message, or a message a policy " +
				"of the owner's puts in \"Needs you\", or holds there, is sorted at once. In a group chat whose rules grade the activity FYI " +
				"or noise, with none of these and no @all, the item keeps its grade by rule with no model call, unless it is " +
				"in \"Needs you\" or under rules of the owner's own (inbox.rules, its source's, or a policy that would grade " +
				"it otherwise): those wait out the cooldown and are then sorted. 0 turns this pacing " +
				"off: every change is sorted again and nothing is kept by rule. Applies from the next Inbox round",
			Value: "a whole number from 0 to 1440 minutes",
		},
		"inbox.recheck_minutes": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_inbox_recheck_minutes"),
			About: "60 by default. How often an open \"Needs you\" Inbox item is looked at again for being handled elsewhere " +
				"(answered or closed in its source). The triage model is asked only when a message newer than what it last " +
				"saw concerns the owner: any message of a direct chat; in a group the owner's own, one from whoever wrote " +
				"the item's messages, a reply to or in the thread of them or of the owner's messages (following reply " +
				"chains), or one naming the owner or an alias. Any message the group's grouping model did not read (it is " +
				"off or failing, its word on the message's batch was lost, or the message came after its last batch) counts " +
				"too, so a third party closing it is seen. " +
				"Otherwise the item keeps its grade. A recheck the model failed on, including one of the owner's own reply " +
				"in the source, is tried again after this interval. Applies from the next pass",
			Value: "a whole number from 5 to 1440 minutes",
		},
		"assistant.pr_events_route_to_agent": {
			Title: "Route PR events directly to the bound to-do Agent",
			About: "off (the default): pr_status keeps existing supervision behavior unchanged. on: new PR merge conflicts, current-head " +
				"CI failures, and current-head changes_requested or actionable review events on an open to-do route deterministically " +
				"to its bound Agent (direct send when idle, queued behind the current turn when working, or non-user resume when stopped), " +
				"deduplicated per event, with fallback to the supervisor wake path when no usable Agent is available",
			Value: "true or false",
		},
		"assistant.main_supervises_own_tasks": {
			Title: "The main chat supervises its own tasks",
			About: "compatibility only, whether off (the default) or on: the main conversation supervises every new task no leader " +
				"supervises and receives its supervision messages. The main conversation still hears of failed starts with no current " +
				"leader and of what an already configured background conversation hands to the user; that background only finishes its " +
				"previously assigned supervision notices, and no background conversation is created or selected for new work. Changing " +
				"the setting does not move existing notices or stop tasks",
			Value: "true or false",
		},
		"assistant.supervision_batch_minutes": {
			Title: "Routine supervision batching per recipient",
			About: "0 (the default) keeps the existing supervision gather and shared spacing. A nonzero interval batches routine signals independently for each final recipient conversation, anchored at that recipient's first routine signal. needs_you, ask, escalated, decide, decision_reply, park_decided, owner_cannot_answer, recheck, undecidable and failed bypass the batch after the existing 15-second gather; any one of them releases that recipient's whole digest. Due batches still use the recipient's existing busy queue",
			Value: "a whole number from 0 to 1440 minutes",
		},
		"assistant.stale_todo_enabled": {
			Title: "Stalled to-do supervision",
			About: "on by default. Open to-dos with no Agent, current wait/decision, future reminder, prerequisite, queued start or linked future schedule reach the supervisor at the first threshold, the briefing at the second, and the owner at the third. Off suppresses all three paths, including queued signals and briefing rows",
			Value: "true or false (default true)",
		},
		"assistant.stale_todo_after_minutes": {
			Title: "Stalled to-do supervisor threshold",
			About: "minutes since the last to-do update or supervision progress before one unchanged stagnation phase is sent to its supervisor. Must be no greater than the briefing and owner thresholds",
			Value: "a whole number from 1 to 10080; default 1440",
		},
		"assistant.stale_todo_brief_after_minutes": {
			Title: "Stalled to-do briefing threshold",
			About: "minutes before an unplanned stalled to-do appears in morning/evening briefing waits. Must be no less than the supervisor threshold and no greater than the owner threshold",
			Value: "a whole number from 1 to 10080; default 4320",
		},
		"assistant.stale_todo_owner_after_minutes": {
			Title: "Stalled to-do owner escalation threshold",
			About: "minutes before the owner receives a direct next-step decision for an unplanned stalled to-do. Must be no less than the briefing threshold",
			Value: "a whole number from 1 to 10080; default 10080",
		},
		"assistant.question_timeout_minutes": {
			Title: "Agents go on when nobody answers a question",
			About: "0 (the default): an Agent's question waits until someone answers it, as before. A number of minutes: an " +
				"Agent's question (Claude Code's AskUserQuestion, Codex's request_user_input) that nobody has answered after that " +
				"long, or one minute before its card would go back to the terminal when that comes first, is answered for the " +
				"user: nobody answered, do not wait, go on with your best judgment and state the assumption you made. The card " +
				"closes as answered by the timeout, never as the user's answer or decision. Never applies to tool approvals, plans, " +
				"terminal dialogs, forms or passwords, the assistant's own questions, a question in a turn the user started, " +
				"or one of the user's six decisions (escalated to them, or classified so). Costs the Agent's turn going on. " +
				"Applies from the next check (every 30 seconds), to questions already waiting too",
			Value: "a whole number from 0 to 1440 minutes",
		},
		ParkWatchAutoApproveKey: {
			Title: "Allow all permitted command watches without approval",
			About: "off (the default): command watches keep the usual reviewer and owner approval cards, except built-in " +
				"read-only queries and commands already approved for the same computer and exact command. on: every watch " +
				"command except the commands Persona already forbids is admitted without a card, including commands that " +
				"would otherwise need the owner. Forbidden credential and secret-path reads, destructive or privileged " +
				"operations, redirection and shell pipelines stay refused. The switch applies to new admissions and restored " +
				"watches at their next execution; turning it off restores the usual approval requirement. Only the owner " +
				"can change this key: even in autonomous mode persona_settings asks for the owner's card. Execution timeouts " +
				"and watch round limits never change. Each automatic admission is written to the hub log",
			Value: "true or false",
		},
		"assistant.background_supervisor_keeps_context": {
			Title: "The background supervisor keeps every round in context",
			About: "off (the default): each round of the background supervisor starts from its first turn, in the same conversation: " +
				"it reads its start brief and that round's supervision message, with only the tools supervision uses; what " +
				"earlier rounds settled is on the tasks (brief, scope changes, decisions, the last review). on: from the next " +
				"round, one long conversation again that keeps each later round in context, with all of the assistant's tools, " +
				"as before (rounds already run from the first " +
				"turn stay on their own branches, out of that context). Applies from the next round (one already running " +
				"finishes as it is)",
			Value: "true or false",
		},
		"assistant.main_handoff_skips_background": {
			Title: "A new main chat carries over only my own conversation",
			About: "off (the default): a new main conversation (New main chat, or the idle rotation) carries over the old " +
				"one's summary and its recent messages, whoever started each round. on: the recent messages it carries over " +
				"are only the owner's own exchanges; the rounds the owner did not start (supervision, other conversations' " +
				"messages, patrols, follow-ups, task notices) are left out, so the next conversation starts lighter. The " +
				"summary is carried over either way, and nothing is deleted. Applies from the next new main conversation",
			Value: "true or false",
		},
		"assistant.urgent_relay": {
			Title: "Urgent inter-conversation messages",
			About: "off (the default): conversation_send messages keep standard FIFO queueing and no mid-turn interruption. " +
				"on: main or verified-owner urgent and p0 messages jump ahead of routine queued relays, with aging to prevent starvation; " +
				"authorized interrupt: true requests also reuse native Interject preemption on " +
				"busy non-owner turns while keeping active owner turns protected. Applies from the next send",
			Value: "true or false",
		},
		"assistant.relay_no_interrupt_owner_turn": {
			Title: "Relay messages wait behind the owner's turn",
			About: "off (the default): urgent relay and supervision messages may interrupt a running turn with the existing steer policy. " +
				"on: machine-generated relay, supervision and task-callback messages never press Escape or interrupt an active owner turn; " +
				"they queue and are delivered at the turn boundary. The owner's own explicit Steer / Send now still interrupts. " +
				"Applies from the next relay delivery",
			Value: "true or false",
		},
		"assistant.relay_queue_alert_minutes": {
			Title: "Queue-wait timeout reminder for conversation messages",
			About: "0 (the default): queued wake-intended conversation_send messages wait silently until delivered. " +
				"A number of minutes (1-1440): sends a single observable reminder back to the sender once a queued message waits " +
				"at least that long without delivery, naming the target conversation's current wait reason and elapsed wait",
			Value: "a whole number from 0 to 1440 minutes",
		},
		"assistant.chat_reply_relay": {
			Title: "Tell chats where it wrote as me about new replies",
			About: "off (the default): nothing is passed on. on: after a conversation wrote into a Lark chat as the user, other " +
				"people's new messages in that chat are told to that conversation (once, at most every 10 minutes per chat), until " +
				"the owner personally speaks in that chat or mutes the chat via assistant.chat_reply_relay_muted_chats. Turning it off drops those still waiting in a conversation's queue",
			Value: "true or false",
		},
		"assistant.launcher": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_launcher"),
			About: "which launcher (model) new Persona conversations start with by default",
			Value: "a launcher name from this setting's get",
		},
		"assistant.limit_fallbacks": {
			Title: "Backup launchers for a usage limit",
			About: "[] (the default): a conversation a subscription's usage limit stops waits for the reset, and the main chat, the " +
				"leaders and the background supervisor are continued a minute after it, as before. A list of the assistant's " +
				"launchers, first choice first: when the limit stops the main chat, a leader, the background supervisor or a " +
				"side chat answering the owner, and it resets 10 minutes or more later, the conversation moves to the first " +
				"listed launcher it is not on that is not itself failing (launcher health) and that its role can run on, with " +
				"the usual summary of what went before, and goes on with the work there; a minute after the reset it moves " +
				"back to the launcher it was on, unless someone switched it meanwhile. Coding Agents and spaces are never " +
				"moved; a backup that meets its own limit waits for its reset. Once moved, a conversation keeps the launcher " +
				"and model it was moved to, as after any switch: a later change of the main chat's model setting applies to " +
				"the next new main chat, and the chat's own model menu still changes it",
			Value: "a JSON list of launcher names from this setting's get, at most 8; [] turns it off",
		},
		"assistant.rulebooks": {
			Title: "Managed rulebooks",
			About: "[] (the default): none. A JSON list of managed rulebooks (docs/assistant/rulebooks.md), each {slug, title, " +
				"description, groups, max_lines, max_bytes, snapshot_max_bytes, scope, audience {roles, project, inject_snapshot}, " +
				"writers {roles, app_ui}, header_notice, materialize {enabled, machine_id, target_slug}}: small sets of rules " +
				"kept as type rule entries, curated by an extension granted assistant.entries.write and read by every owner " +
				"conversation with rulebook_read. Roles are main, leader or leader:<slug>; writers.app_ui lets the owner's own " +
				"edits on the extension's screen be stored as theirs. Never a file path",
			Value: "the whole JSON list, at most 16; [] turns them off",
		},
		"assistant.factbooks": {
			Title: "Managed factbooks",
			About: "[] (the default): none. A JSON list of managed factbooks (docs/assistant/factbooks.md), each {slug, title, " +
				"description, scope {executor, machine, project, personal}, extension_self_write, allowed_extensions}: named " +
				"ledger scopes of type fact entries carrying a structured fact part {book, slot, kind, value, qual, vt {f,t,p,b}, " +
				"ch, fp, schema} and the tag factbook:<slug>. An extension granted assistant.entries.write may mirror and withdraw " +
				"a book's facts only when extension_self_write is true and, when allowed_extensions is set, its extension id is " +
				"listed; the hub stamps by with the authenticated extension id and trust agent. The hub stores the mirror only; " +
				"it interprets no fact semantics. Never a file path",
			Value: "the whole JSON list, at most 16; [] turns them off",
		},
		"assistant.machine_fallbacks": {
			Title: "Backup computers when offline",
			About: "[] (the default): automatic cross-machine failover is off; the main chat, direction leaders and default " +
				"scheduled routines stay on their configured computer while it is offline. An ordered list of non-work computer " +
				"IDs, first choice first: when the computer hosting the main chat or an active direction leader stays offline " +
				"longer than assistant.machine_fallback_minutes, Persona moves it to the first listed computer that is online, " +
				"not a work computer, and has a healthy launcher supporting supervision policy, carrying over persisted history " +
				"and summary and draining queued messages. Unbound default scheduled routines also fall back to the first " +
				"eligible online backup computer. Manual conversation changes are never overwritten (epoch fenced)",
			Value: "a JSON list of non-work computer IDs from this setting's get, at most 8; [] turns it off",
		},
		"assistant.machine_fallback_minutes": {
			Title: "Offline minutes before computer failover",
			About: "how many minutes a computer must stay offline before assistant.machine_fallbacks moves the main chat, " +
				"direction leaders or unbound default scheduled routines to a backup computer; 10 minutes by default",
			Value: "a whole number of minutes, 1–1440",
		},
		"model_profiles.bindings": {
			Title: "Model profile purpose and launcher bindings",
			About: "one model profile's purpose bindings and managed-launcher model fields; set atomically patches the named profile at the revision read for its approval card, without applying current settings or changing tiers",
			Value: `{"profile": id from model_profiles_list, "purposes": {purpose id (assistant, agent.new, kb, inbox.triage, agent.delegate, translate): {provider, model, effort, permission_mode} | null}, "launchers": {launcher name: {model field: string | null}}}; a purpose object replaces that whole binding, null or {} inherits on the next switch; omitted launcher fields stay unchanged, null or "" clears to the launcher default on the next switch (model cannot be cleared)`,
		},
		"model_profiles.tiers": {
			Title: "Collaboration roles",
			About: "the live collaboration roles used by agent_start, task_plan, task_spawn, and New Agent presets. " +
				"Read to see live roles and saved profile tiers. Edit the standalone roles when no profile is active, " +
				"or select saved profiles explicitly. Supervision always uses its live role.",
			Value: ModelTiersValue,
		},
		DiscoveredOptInKey: {
			Title: "Discovered external launchers opt-in",
			About: "controls which auto-discovered external launchers (custom shell/PATH wrappers, non-core CLIs, runtime sockets, desktop apps) " +
				"are enabled on each computer for task_plan, a2a_send, and health checks; off by default, every enable/disable requires owner phone confirmation",
			Value: `{"machine": computer ID or name from get, "launcher": discovered launcher name from get, "source": optional source to disambiguate, "enabled": true | false, "reason": optional note}`,
		},
		"assistant.admission": {
			Title: "Execution Agent admission gate",
			About: "the lines an execution Agent's start is checked against on every computer: enabled, load_per_core (hard gate skipped on macOS, where load per core stays a selection tie-breaker), min_memory_bytes (defaults to 4 GiB on macOS, 2.5 GiB on a non-macOS hub, 2 GiB elsewhere; explicit overrides always win), " +
				"session_memory_bytes (unset by default; machines.<id>.session_memory_bytes overrides the global value) estimates one coding session and, when set, makes the hard memory line protect min_memory_bytes plus recent startup reservations; heavy sessions retain their 6 GiB minimum budget. " +
				"max_claude_procs, max_swap_percent (and the hub machine's own hub_* lines, per-machine overrides), and the per-direction cap. " +
				"min_free_disk_bytes (no line by default; nil or 0 disables globally, and 0 on machines.<id> opts that computer out of a global line; windows still require positive values) refuses a computer while any writable disk in its sample has less free space or when no valid writable disk reading is reported. " +
				"machines.<id>.dedicated_capabilities (empty by default) isolates a dedicated computer from automatic placement, scheduler assignments, reroutes, health detours, recommendations, and channel auto-selection unless a task requests at least one matching capability or explicitly targets that computer (directly or via candidate_machines). " +
				"direction_cap_by_direction keys are a supervisor conversation id or a direction's displayed name and win over " +
				"direction_cap_by_project, which wins over direction_cap. The global direction_cap defaults to 0 (unlimited); " +
				"only a positive value limits one direction. launcher_groups (none by default) caps " +
				"running tasks across launchers that share one budget, on every computer: each {name, launchers (exact launcher names), " +
				"cap}, a launcher in one group at most; a task held by a full group stays queued until it has room. " +
				"Get first and send the whole object",
			Value: "the full AdmissionSettings JSON object from get; a nil pointer keeps the code default, direction_cap and min_free_disk_bytes accept 0 (disabled / per-computer opt-out) or a positive value, every other set line and time-window line must be positive",
		},
		"assistant.dashboards": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_dashboards"),
			About: "whether conversations may draft dashboards with the page tool (pages the owner keeps in the sidebar with Keep on a preview card); " +
				"off by default; only the owner changes it, in Settings › Assistant",
			Value: "true or false",
		},
		"assistant.todos_v2_auto_seen": {
			Title: "Auto-clear unseen badge on completed tasks",
			About: "controls whether autonomously completed to-dos auto-clear unseen badges: all_autonomous (default), subtasks (part_of children only), or off",
			Value: "off, subtasks or all_autonomous",
		},
		"assistant.todos_v2_pending_review_sla_hours": {
			Title: "Pending review quiet SLA hours",
			About: "how many hours pending_review tasks stay quiet in Working before escalating to Needs you: 0 (off, immediate Needs you), 12, 24 (default), or 48",
			Value: "0, 12, 24 or 48",
		},
		"assistant.todos_v2_can_wait_sla_hours": {
			Title: "Can-wait decision aging SLA hours",
			About: "how many hours non-critical can_wait decisions wait before aging into Needs you: 0 (off, never auto-escalate), 24, 48 (default), or 72",
			Value: "0, 24, 48 or 72",
		},
		"assistant.todos_v2_fold_children": {
			Title: "Fold child tasks under parent goals",
			About: "on (default): non-urgent child tasks fold under their top-level parent goal on the board; off: show child tasks flat",
			Value: "true or false",
		},
		"assistant.todos_v2_quiet_hours": {
			Title: "Quiet hours for routine notifications",
			About: "optional 24-hour local-time quiet window (HH:MM-HH:MM, e.g. 22:00-08:00 or 13:00-15:00) during which routine non-card, non-P0, non-notify_user pushes downgrade to LevelP2; empty string disables quiet hours (default); P0, cards, approvals, and notify_user are never muted",
			Value: `"" (off) or "HH:MM-HH:MM"`,
		},
		"assistant.todos_v2_digest_window_minutes": {
			Title: "Routine notification digest window in minutes",
			About: "optional burst-coalescing window in minutes: 0 (off, default), 30, 60, or 120; follow-up routine non-card, non-P0, non-notify_user pushes for the same session/direction within the window downgrade to LevelP2; P0, cards, approvals, and notify_user are never muted",
			Value: "0, 30, 60 or 120",
		},
		"assistant.memory_extension_standing_bytes": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_memory_extension_standing_bytes"),
			About: "how many bytes of the memory extension's standing (always-in-context) entries each conversation's standing context carries: " +
				"4096 (4 KB, the default), 8192 (8 KB), 16384 (16 KB) or 32768 (32 KB); no other value is accepted. " +
				"It is the budget when the extension states none, and the most it may state when above 8192 (an extension's own " +
				"stated budget up to 8192 holds as before). Past it the most important entries are kept and the rest left out whole. " +
				"Applies from the next message, no restart; a larger choice adds up to that many bytes to every main-conversation snapshot",
			Value: "4096, 8192, 16384 or 32768 (bytes)",
		},
		"assistant.memory_entity_non_main": {
			Title: "Entity-mentioned memory in all own conversations",
			About: "off (the default): entity-triggered memory (non-sensitive entries whose project, repository, person, machine or " +
				"tool/service names are mentioned in the current message, plus compact communication-style notes) is attached only to the " +
				"main conversation, exactly as before. On: the same bounded (1536 bytes), ranked and sensitivity/scene-filtered entity " +
				"section is also attached to the owner's direction supervisor conversations, registered space/track conversations " +
				"(including the life space) and ordinary owner-owned non-main conversations, sharing the per-turn deduplication with the " +
				"standing section. Guest, meeting-room and non-owner-machine conversations never receive it; sensitive categories and " +
				"visibility rules are unchanged. Applies from the next message; turning it off restores main-only behavior at once.",
			Value: "true or false (default false)",
		},
		"assistant.memory_applicability": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_memory_applicability"),
			About: "off (the default): memory-extension entries are assembled exactly as before, even when they carry the optional " +
				"where/who/when blocks, and no delivery journal is written. On: an entry with a block is checked against the current " +
				"system/space/project/task line, the main/leader/worker/background role and its start/end dates or closed to-do event; " +
				"a proven mismatch is left out while unknown facts fail open. The existing sensitivity, owner-personal, scene, budget " +
				"and per-turn deduplication rules are unchanged. The same switch records the extension-local entry ids actually " +
				"delivered, the conversation, role, space/project, scene and time for 30 days; entry text is never recorded and the " +
				"memory lines shown to the assistant never print ids. An authorized memory extension can query its own ids and date " +
				"range through assistant.memory_deliveries.list. Applies from the next message; off is the one-step rollback.",
			Value: "true or false (default false)",
		},
		"assistant.memory_handoff_standing": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_memory_handoff_standing"),
			About: "off (the default): a dispatched worker's first message selects memory exactly as before, with the two-term " +
				"query match and 1,536-byte hand-off caps. On, and only while assistant.memory_applicability is also on: " +
				"the extension's standing entries that pass the where/who/when check for a worker are carried whole within " +
				"the standing budget instead, without matching the task's words; entries limited to main or leader stay out, " +
				"and provenance tails are appended before budgeting. Non-standing facts and ledger entries keep the old " +
				"query match and 1,536-byte cap, and the channels are deduplicated by entry id. Sensitive entries still need " +
				"the owner-confirmed plan topic, and personal entries still go only to the owner's computer. An explicit task " +
				"project wins; otherwise one unique knowledge-base project whose code directory contains the task's working " +
				"directory supplies the project coordinate, while no or several matches leave it empty. The main chat and " +
				"other conversations are unchanged. Applies from the next dispatched task; off is the one-step rollback.",
			Value: "true or false (default false; requires assistant.memory_applicability)",
		},
	}
})

// directionPromptSettingPrefix exposes the existing direction notes through persona_settings. "prompt" is the
// assistant-facing name; the stored value and its delivery remain direction_notes.go's single source of truth.
const (
	directionPromptSettingPrefix           = "direction."
	directionPromptSettingSuffix           = ".prompt"
	directionAutoReviewPolicySettingSuffix = ".auto_review_policy"
)

// DirectionPromptKey names a direction note in the catalog.
func DirectionPromptKey(id string) string {
	return directionPromptSettingPrefix + id + directionPromptSettingSuffix
}

// DirectionPromptID recognizes the keys owned by direction notes.
func DirectionPromptID(key string) (string, bool) {
	if !strings.HasPrefix(key, directionPromptSettingPrefix) || !strings.HasSuffix(key, directionPromptSettingSuffix) {
		return "", false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(key, directionPromptSettingPrefix), directionPromptSettingSuffix)
	return id, id != ""
}

// DirectionAutoReviewPolicyKey names a direction's automatic code-review policy in the catalog.
func DirectionAutoReviewPolicyKey(id string) string {
	return directionPromptSettingPrefix + id + directionAutoReviewPolicySettingSuffix
}

// DirectionAutoReviewPolicyID recognizes keys owned by direction automatic code-review policies.
func DirectionAutoReviewPolicyID(key string) (string, bool) {
	if !strings.HasPrefix(key, directionPromptSettingPrefix) || !strings.HasSuffix(key, directionAutoReviewPolicySettingSuffix) {
		return "", false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(key, directionPromptSettingPrefix), directionAutoReviewPolicySettingSuffix)
	return id, id != ""
}

// CardTitleKeys maps static persona_settings keys to assistant-settings_tool i18n title keys.
var CardTitleKeys = map[string]string{
	UIPlacementsKey:                                 "title_ui_placements",
	"web.fonts.sans":                                "title_web_sans",
	"web.fonts.mono":                                "title_web_mono",
	AgentNotesDispatchKey:                           "title_agent_notes_dispatch",
	AgentNotesDispatchBytesKey:                      "title_agent_notes_dispatch_bytes",
	ToolStartupBudgetBytesKey:                       "title_tool_startup_budget_bytes",
	ToolDiscoveryBudgetBytesKey:                     "title_tool_discovery_budget_bytes",
	PinnedSkillSummaryBytesKey:                      "title_pinned_skill_summary_bytes",
	PinnedSkillSummaryItemBytesKey:                  "title_pinned_skill_summary_item_bytes",
	AgentBackgroundSearchKey:                        "title_agent_background_search",
	"modules":                                       "title_modules",
	"assistant.standing_authorizations":             "title_standing_authorizations",
	"assistant.notes":                               "title_notes",
	PromptRuntimeSlimKey:                            "title_prompt_runtime_slim",
	ExtensionInstructionsModeKey:                    "title_extension_instructions_mode",
	CompactInstructionsModeKey:                      "title_compact_instructions_mode",
	CompactInstructionsCustomKey:                    "title_compact_instructions_custom",
	CompactSummaryMaxBytesKey:                       "title_compact_summary_max_bytes",
	"assistant.conversation_topics_context":         "title_conversation_topics_context",
	"assistant.conversation_topics_auto":            "title_conversation_topics_auto",
	"assistant.main_tasks_quiet":                    "title_main_tasks_quiet",
	"assistant.daemon_alert_targets":                "title_daemon_alert_targets",
	"assistant.promise_check":                       "title_promise_check",
	"assistant.supervised_tasks_quiet_unread":       "title_supervised_tasks_quiet_unread",
	"assistant.idle_auto_compact":                   "title_idle_auto_compact",
	"assistant.idle_auto_compact_main_leads_only":   "title_idle_auto_compact_main_leads_only",
	"assistant.idle_auto_compact_minutes":           "title_idle_auto_compact_minutes",
	"assistant.idle_auto_compact_tokens":            "title_idle_auto_compact_tokens",
	"assistant.main_auto_compact_tokens":            "title_main_auto_compact_tokens",
	"assistant.main_auto_compact_turn_end":          "title_main_auto_compact_turn_end",
	"assistant.agy_idle_auto_compact":               "title_agy_idle_auto_compact",
	"assistant.agy_idle_auto_compact_minutes":       "title_agy_idle_auto_compact_minutes",
	"assistant.agy_idle_auto_compact_tokens":        "title_agy_idle_auto_compact_tokens",
	"assistant.idle_release_minutes":                "title_idle_release_minutes",
	"assistant.done_close_minutes":                  "title_done_close_minutes",
	"assistant.readonly_mode":                       "title_readonly_mode",
	"assistant.orchestration_policy":                "title_orchestration_policy",
	"assistant.leader_acceptance_prompt":            "title_leader_acceptance_prompt",
	"assistant.auto_review_focus_prompt":            "title_auto_review_focus_prompt",
	"assistant.max_rework_rounds":                   "title_max_rework_rounds",
	"assistant.autopull_idle_directions":            "title_autopull_idle_directions",
	"assistant.autopull_replenish_idle_directions":  "title_autopull_replenish_idle_directions",
	"assistant.prioritize_owner_requests":           "title_prioritize_owner_requests",
	"assistant.task_workspace_preference":           "title_task_workspace_preference",
	modapi.OwnerWordsTriageEnabledKey:               "owner_words_triage_title",
	"assistant.start_requested_tasks":               "title_start_requested_tasks",
	"assistant.launcher":                            "title_launcher",
	"assistant.limit_fallbacks":                     "title_limit_fallbacks",
	"assistant.rulebooks":                           "title_rulebooks",
	"assistant.factbooks":                           "title_factbooks",
	"assistant.machine_fallbacks":                   "title_machine_fallbacks",
	"assistant.machine_fallback_minutes":            "title_machine_fallback_minutes",
	"assistant.recording_days":                      "title_recording_days",
	"assistant.recording_audio_days":                "title_recording_audio_days",
	"assistant.recording_text_days":                 "title_recording_text_days",
	DeliveryGateKey:                                 "title_delivery_gate",
	ExternalDeployVerifiersKey:                      "title_external_deploy_verifiers",
	DoneNeedsDeliveryKey:                            "title_done_needs_delivery",
	"assistant.review_sample_percent":               "title_review_sample_percent",
	"assistant.leaders":                             "title_leaders",
	BriefingWaitsKey:                                "title_briefing_waits",
	"assistant.background_supervisor_keeps_context": "title_background_supervisor_keeps_context",
	"assistant.main_handoff_skips_background":       "title_main_handoff_skips_background",
	"assistant.chat_reply_relay":                    "title_chat_reply_relay",
	"assistant.chat_reply_relay_muted_chats":        "title_chat_reply_relay_muted_chats",
	"assistant.interject_background":                "title_interject_background",
	"assistant.claude_interactive":                  "title_claude_interactive",
	"assistant.tui_submit_confirm":                  "title_tui_submit_confirm",
	"assistant.follow_defaults_across_agents":       "title_follow_defaults_across_agents",
	"assistant.agent_tasks":                         "title_agent_tasks",
	"assistant.wait_until":                          "title_wait_until",
	"assistant.watch_stall_guard":                   "title_watch_stall_guard",
	"assistant.watch_max_wait_minutes":              "title_watch_max_wait_minutes",
	"assistant.watch_stall_after_minutes":           "title_watch_stall_after_minutes",
	"assistant.watch_stall_escalate_minutes":        "title_watch_stall_escalate_minutes",
	"assistant.space_local_review_enabled":          "title_space_local_review",
	"assistant.task_lessons":                        "title_task_lessons",
	"assistant.accept_goal_landing_check":           "title_accept_goal_landing_check",
	"assistant.accept_unlanded_followup_required":   "title_accept_unlanded_followup_required",
	"assistant.handoff_requires_structure":          "title_handoff_requires_structure",
	"assistant.memory_dreaming":                     "title_memory_dreaming",
	"assistant.memory_dreaming_leaders":             "title_memory_dreaming_leaders",
	"assistant.outbound_voice_gate":                 "title_outbound_voice_gate",
	"assistant.outbound_compose_mode":               "title_outbound_compose_mode",
	"assistant.outbound_doc_brief_mode":             "title_outbound_doc_brief_mode",
	"assistant.memory_entity_non_main":              "title_memory_entity_non_main",
	"assistant.memory_applicability":                "title_memory_applicability",
	"assistant.memory_handoff_standing":             "title_memory_handoff_standing",
	"assistant.close_ended_terminals":               "title_close_ended_terminals",
	"assistant.agent_card_supervision":              "title_agent_card_supervision",
	"assistant.agent_cards_to_owner":                "title_agent_cards_to_owner",
	"assistant.inbox_signals":                       "title_inbox_signals",
	"assistant.auto_supervision_messages":           "title_auto_supervision_messages",
	"assistant.auto_supervision_mode":               "title_auto_supervision_mode",
	"inbox.todo_forward.enabled":                    "title_inbox_todo_forward",
	"inbox.triage_cooldown_minutes":                 "title_inbox_triage_cooldown_minutes",
	"inbox.recheck_minutes":                         "title_inbox_recheck_minutes",
	"assistant.pr_events_route_to_agent":            "title_pr_events_route_to_agent",
	"assistant.main_supervises_own_tasks":           "title_main_supervises_own_tasks",
	"assistant.supervision_batch_minutes":           "title_supervision_batch_minutes",
	"assistant.stale_todo_enabled":                  "title_stale_todo_enabled",
	"assistant.stale_todo_after_minutes":            "title_stale_todo_after_minutes",
	"assistant.stale_todo_brief_after_minutes":      "title_stale_todo_brief_after_minutes",
	"assistant.stale_todo_owner_after_minutes":      "title_stale_todo_owner_after_minutes",
	"assistant.question_timeout_minutes":            "title_question_timeout_minutes",
	ParkWatchAutoApproveKey:                         "title_park_watch_auto_approve",
	"assistant.urgent_relay":                        "title_urgent_relay",
	"assistant.relay_no_interrupt_owner_turn":       "title_relay_no_interrupt_owner_turn",
	"assistant.relay_queue_alert_minutes":           "title_relay_queue_alert_minutes",
	"model_profiles.bindings":                       "title_model_bindings",
	"model_profiles.tiers":                          "title_model_tiers",
	DiscoveredOptInKey:                              "title_execution_discovered_opt_in",
	"assistant.supervision_triage":                  "title_supervision_triage",
	PromptContextDedupKey:                           "title_prompt_context_dedup",
	ScheduleConclusionRelayKey:                      "title_schedule_conclusion_relay",
	ScheduleLauncherFallbackKey:                     "title_schedule_launcher_fallback",
	ReworkEscalationKey:                             "title_rework_escalation",
	TerminalCooldownKey:                             "title_terminal_cooldown",
	KBRewritePacingKey:                              "title_kb_rewrite_pacing",
	RecordingDayAudioUploadKey:                      "title_recording_day_audio_upload",
	ReportLinesKey:                                  "title_report_lines",
	QuotaRoutingKey:                                 "title_quota_routing",
	"assistant.approval_plain_explain":              "title_approval_plain_explain",
	"assistant.cross_space_borrow_enabled":          "title_cross_space_borrow",
	PromptWorkerSlimKey:                             "title_prompt_worker_slim",
	PromptDirectKey:                                 "title_prompt_direct",
	"assistant.load_all_tools":                      "title_load_all_tools",
	"assistant.tool_folding":                        "title_tool_folding",
	"assistant.tool_folding_sensitive":              "title_tool_folding_sensitive",
	"assistant.meeting_transcription_default":       "title_meeting_transcription_default",
	"assistant.meeting_attendance_default":          "title_meeting_attendance_default",
	"assistant.minutes_days":                        "title_minutes_days",
	"assistant.kb_topics":                           "title_kb_topics",
	"assistant.main_background_folded":              "title_main_background_folded",
	"assistant.fold_routine_relay_replies":          "title_fold_routine_relay_replies",
	"assistant.main_background_holds_turn":          "title_main_background_holds_turn",
	"assistant.main_background_to_notifications":    "title_main_background_to_notifications",
	"assistant.main_compact_window":                 "title_main_compact_window",
	"assistant.memory_extension_standing_bytes":     "title_memory_extension_standing_bytes",
	"assistant.recent_task_chats":                   "title_recent_task_chats",
	"assistant.sidebar_derived_nav":                 "title_sidebar_derived_nav",
	VisualEvidenceAnyPathKey:                        "title_visual_evidence_any_path",
	"assistant.admission":                           "title_admission",
	"tasks.trust":                                   "title_task_trust",
	"assistant.dashboards":                          "title_dashboards",
	UrgentCallOncallEnabledKey:                      "title_urgent_call_oncall_enabled",
	UrgentCallOncallP0BreakQuietKey:                 "title_urgent_call_oncall_p0_break_quiet",
	UrgentCallOncallPushWindowKey:                   "title_urgent_call_oncall_push_window_minutes",
	UrgentCallOncallMinSeverityKey:                  "title_urgent_call_oncall_min_severity",
	UrgentCallOncallTrustedSendersKey:               "title_urgent_call_oncall_trusted_senders",
	UrgentCallOncallTrustedChatsKey:                 "title_urgent_call_oncall_trusted_chats",
	UrgentCallAutoTighteningsKey:                    "title_urgent_call_auto_tightenings",
}

func LocalizeAgentKnowledgeSetting(entry assistantwire.Setting, lang i18n.Lang) assistantwire.Setting {
	const prefix = "assistant-settings_tool."
	switch entry.Key {
	case AgentNotesDispatchKey:
		entry.Title = i18n.T(lang, prefix+"title_agent_notes_dispatch")
		entry.About = i18n.T(lang, prefix+"about_agent_notes_dispatch")
	case AgentNotesDispatchBytesKey:
		entry.Title = i18n.T(lang, prefix+"title_agent_notes_dispatch_bytes")
		entry.About = i18n.T(lang, prefix+"about_agent_notes_dispatch_bytes")
		entry.Value = i18n.T(lang, prefix+"value_agent_notes_dispatch_bytes")
		return entry
	case ToolStartupBudgetBytesKey, ToolDiscoveryBudgetBytesKey, PinnedSkillSummaryBytesKey, PinnedSkillSummaryItemBytesKey:
		suffix := strings.TrimPrefix(entry.Key, "assistant.")
		entry.Title = i18n.T(lang, prefix+"title_"+suffix)
		entry.About = i18n.T(lang, prefix+"about_"+suffix)
		entry.Value = i18n.T(lang, prefix+"value_"+suffix)
		return entry
	case AgentBackgroundSearchKey:
		entry.Title = i18n.T(lang, prefix+"title_agent_background_search")
		entry.About = i18n.T(lang, prefix+"about_agent_background_search")
	case UrgentCallOncallEnabledKey, UrgentCallOncallP0BreakQuietKey, UrgentCallOncallPushWindowKey,
		UrgentCallOncallMinSeverityKey, UrgentCallOncallTrustedSendersKey, UrgentCallOncallTrustedChatsKey,
		UrgentCallAutoTighteningsKey:
		suffix := strings.ReplaceAll(strings.TrimPrefix(entry.Key, "assistant."), ".", "_")
		entry.Title = i18n.T(lang, prefix+"title_"+suffix)
		entry.About = i18n.T(lang, prefix+"about_"+suffix)
		entry.Value = i18n.T(lang, prefix+"value_"+suffix)
		return entry
	default:
		return entry
	}
	entry.Value = i18n.T(lang, prefix+"agent_knowledge_boolean")
	return entry
}
