package profileexport

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

type profile struct {
	about                                 string
	preferences, models, layout, routines map[string]any
	directions, todos                     []map[string]any
	credentials                           map[string]bool
	extensions                            []installation
	skipped                               []string
}

type installation struct {
	slot    string
	ID      string `json:"id"`
	Version string `json:"version"`
	Source  string `json:"source"`
	Enabled bool   `json:"enabled"`
	Config  any    `json:"config"`
}

func newProfile() *profile {
	return &profile{
		preferences: map[string]any{}, models: map[string]any{}, layout: map[string]any{}, routines: map[string]any{},
		credentials: map[string]bool{}, directions: []map[string]any{}, todos: []map[string]any{}, extensions: []installation{},
	}
}

var credentialText = lazyre.New(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----|\bbearer\s+\S+|[a-z]+://[^/\s@]+:[^/\s@]+@|` +
	`\b(?:sk-[a-z0-9_-]{12,}|gh[pousr]_[a-z0-9_]{12,}|github_pat_\w+|xox[baprs]-[a-z0-9-]+|AKIA[A-Z0-9]{16}|eyJ[\w-]+\.eyJ[\w-]+\.[\w-]+)|` +
	`(?:passw(?:or)?d|pwd|secret|token|api[ _-]?key|\bkey|authorization|private[ _-]?key|cookie|signature|sealed)["']?\s*[:=]\s*\S+|` +
	`--(?:password|token|secret|api-key|access-token)\s+\S+`)

func sensitive(name string) bool {
	lower := strings.ToLower(name)
	return proto.SecretKey(name) || strings.Contains(lower, "key") || strings.Contains(lower, "sealed") ||
		strings.Contains(lower, "cipher") || strings.HasSuffix(lower, "_enc") || lower == "env" || credentialText.MatchString(name)
}

func portable(value any) any {
	cleaned, _ := scrub(value)
	return cleaned
}

func scrub(value any) (any, bool) {
	changed := false
	switch item := value.(type) {
	case map[string]any:
		for _, label := range []string{"name", "key", "type"} {
			if name, ok := item[label].(string); ok && sensitive(name) && item["value"] != nil {
				return "[redacted]", true
			}
		}
		for name, nested := range item {
			if sensitive(name) {
				delete(item, name)
				changed = true
			} else {
				cleaned, removed := scrub(nested)
				item[name], changed = cleaned, changed || removed
			}
		}
	case []any:
		for index, nested := range item {
			cleaned, removed := scrub(nested)
			item[index], changed = cleaned, changed || removed
		}
	case string:
		if credentialText.MatchString(item) {
			return "[redacted]", true
		}
	}
	return value, changed
}

func fields(value any, names string) map[string]any {
	source, _ := value.(map[string]any)
	out := make(map[string]any)
	for _, name := range strings.Fields(names) {
		if field := source[name]; field != nil {
			out[name] = portable(field)
		}
	}
	return out
}

func records(value any, names string) []map[string]any {
	list, _ := value.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, entry := range list {
		if record := fields(entry, names); len(record) != 0 {
			out = append(out, record)
		}
	}
	return out
}

var catalogKeys = strings.Fields(`web.fonts.sans web.fonts.mono assistant.memory_dreaming assistant.main_tasks_quiet
assistant.promise_check assistant.approval_mirror_main assistant.approval_plain_explain assistant.idle_auto_compact
assistant.idle_auto_compact_main_leads_only
assistant.idle_auto_compact_minutes assistant.idle_auto_compact_tokens assistant.main_auto_compact_tokens
assistant.idle_release_minutes assistant.orchestration_policy assistant.max_rework_rounds assistant.task_workspace_preference
assistant.recording_audio_days assistant.recording_text_days assistant.minutes_days assistant.kb_topics
assistant.conversation_topics_context assistant.conversation_topics_auto assistant.main_background_folded
assistant.fold_routine_relay_replies assistant.main_background_to_notifications assistant.meeting_attendance_default assistant.meeting_transcription_default
assistant.weekly_review assistant.interject_background assistant.tool_folding assistant.inbox_signals
assistant.review_sample_percent assistant.question_timeout_minutes assistant.todos_v2_quiet_hours assistant.supervision_batch_minutes
assistant.todos_v2_fold_children assistant.todos_v2_digest_window_minutes assistant.memory_applicability`)

var layoutKeys = strings.Fields(`navigation look workspace_board.settings modules agents.prefs agents.grouping agents.sort agents.row_style
agents.sort_by_activity agents.show_filter agents.keep_seen_unread agents.hide_agent_introduced_unread agents.hide_background_unread
agents.hide_routine_task_unread agents.unread_quiet_origins agents.unread_quiet_prefixes agents.unread_settle_hours agents.show_botmux
agents.use_herdr_tab_name agents.persona_started_sessions_only agents.triage`)

var modelKeys = strings.Fields(`assistant.launcher assistant.model model_profiles model_profiles.bindings model_profiles.tiers launchers.managed execution.channels`)

func (profile *profile) setting(key string, value any) {
	if credentialText.MatchString(key) {
		return
	}
	switch {
	case key == "assistant":
		stored, _ := value.(map[string]any)
		for name, field := range stored {
			if field != nil && (name == "notes" || slices.Contains(catalogKeys, "assistant."+name)) {
				profile.setting("assistant."+name, field)
			}
		}
		for name, description := range map[string]string{"timezone": "Time zone for dates and schedules", "owner_aliases": "Other names for the owner", "meeting_glossary": "Preferred spellings in meeting transcripts"} {
			if field := stored[name]; field != nil {
				profile.preference("assistant."+name, description, field)
			}
		}
		defaults, _ := profile.models["defaults"].(map[string]any)
		if defaults == nil {
			defaults = map[string]any{}
		}
		maps.Copy(defaults, fields(value, "launcher model machine_id default_permission_mode start_defaults"))
		profile.models["defaults"] = defaults
	case key == "assistant.notes":
		profile.about, _ = portable(value).(string)
	case key == "user_locale":
		profile.preference(key, "Preferred interface language", value)
	case slices.Contains(catalogKeys, key):
		profile.preference(key, settings.ManagerEntry(key, nil).About, value)
	case key == "agents.prefs":
		profile.layout[key] = fields(value, "view sections")
	case slices.Contains(layoutKeys, key), strings.HasPrefix(key, "ui_placements/"):
		profile.layout[key] = portable(value)
	case key == "launchers.managed", key == "execution.channels":
		providers := records(value, "name display_name kind agent api model small_model subagent_model effort scope_machines via_machine")
		for _, provider := range providers {
			if name, ok := provider["name"].(string); ok {
				profile.credential("Model provider", name, "model access")
			}
		}
		profile.models[key] = providers
	case slices.Contains(modelKeys, key), strings.HasPrefix(key, "model_config."):
		if !sensitive(key) && !strings.HasPrefix(key, "model_config.task.") && !strings.HasPrefix(key, "model_config.overrides.v1.task.") {
			profile.models[key] = portable(value)
		}
	case key == "assistant.tasks", key == "assistant.routines":
		tasks := records(value, `title tags prompt repeat at time weekdays every_minutes cron until enabled
			wake_on run_if fresh_each_run push inbox inbox_source inbox_folder report launcher model effort tier space`)
		for _, task := range tasks {
			if wake := task["wake_on"]; wake != nil {
				task["wake_on"] = fields(wake, "source chat thread from name direct")
			}
		}
		profile.routines[key] = tasks
	case key == "assistant.places":
		profile.routines[key] = records(value, "name address latitude longitude radius_meters")
	case key == "inbox.rules", key == "inbox.agent_rules", strings.HasPrefix(key, "inbox.rules."):
		profile.routines[key] = portable(value)
	case key == settings.DirectionsKey:
		directions, _ := value.(map[string]any)
		for _, id := range slices.Sorted(maps.Keys(directions)) {
			direction, _ := directions[id].(map[string]any)
			if direction["ended_at"] != nil {
				continue
			}
			summary := fields(direction, "name project notes")
			if progress := fields(direction["progress"], "reached doing needs_you"); len(progress) > 0 {
				summary["progress"] = progress
			}
			if len(summary) > 0 {
				profile.directions = append(profile.directions, summary)
			}
		}
	}
}

func (profile *profile) preference(key, description string, value any) {
	profile.preferences[key] = map[string]any{"description": description, "value": portable(value)}
}

func (profile *profile) credential(kind, name, purpose string) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || credentialText.MatchString(name) {
		return
	}
	profile.credentials[fmt.Sprintf("- [ ] %s: `%s` — %s\n", kind, strings.ReplaceAll(name, "`", ""), purpose)] = true
}

func (profile *profile) checklist() string {
	return "# Credentials to set up again\n\nSign in on the destination using Persona settings. Never send credentials in chat.\n\n" + strings.Join(slices.Sorted(maps.Keys(profile.credentials)), "")
}
