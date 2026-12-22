// Package dispatchcatalog holds the manager catalog descriptors for the
// dispatch-mode, dispatch-samples and usage-task-outcomes settings. These
// descriptors live outside the grandfathered settings package so adding the
// dispatch feature does not grow that package's frozen size (#34788).
//
// The key string constants are defined here so the settings package itself
// stays byte-for-byte at its frozen size; ManagerEntry delegates every other
// key back to the settings catalog.
//
//persona:layer application
package dispatchcatalog

import (
	"maps"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Stable setting keys; these are the same literal values the settings tool
// and dispatch components read and write.
const (
	UsageTaskOutcomesKey = "assistant.usage_task_outcomes"
	DispatchSamplesKey   = "assistant.dispatch_samples"
	DispatchModeKey      = "assistant.dispatch_mode"
)

// entries returns the catalog descriptions keyed by the stable setting key.
func entries() map[string]assistantwire.Setting {
	return map[string]assistantwire.Setting{
		UsageTaskOutcomesKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_usage_task_outcomes"),
			About: "Show task outcomes and linked usage in usage details. Off by default. Does not change routing or token totals.",
			Value: "true or false",
		},
		DispatchSamplesKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_dispatch_samples"),
			About: "Read-only redacted supervisor samples. First stall timestamp is null until a qualifying observation is stored. Samples do not change execution.",
			Value: "first_stall_at, stall_samples, total, latest",
		},
		DispatchModeKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_dispatch_mode"),
			About: "Off by default. Shadow compares read-only advice with launches without changing tasks. Live validates route proposals only for whitelisted projects and returns to the ordinary path on any rejection. Set wait=true in shadow to admit explicit background_task waits for the selected projects. Off stops new admissions only. Registered waits continue to recover and deliver.",
			Value: `{"mode":"off|shadow|live","provider":"dispatch-policy","projects":["project"],"routes":{"review":["primary","next"]},"roles":{"primary":"role","next":"backup"},"route":false,"handoff":false,"wait":false}`,
		},
	}
}

// cardTitles maps each key to its localized approval-card title suffix.
func cardTitles() map[string]string {
	return map[string]string{
		UsageTaskOutcomesKey: "title_usage_task_outcomes",
		DispatchSamplesKey:   "title_dispatch_samples",
		DispatchModeKey:      "title_dispatch_mode",
	}
}

func init() {
	// settings is initialized before this package (we import it), so its title
	// map exists. Merge the dispatch titles once; the root's settingTitles alias
	// observes them without the settings package growing its frozen line count.
	maps.Copy(settings.CardTitleKeys, cardTitles())
}

// ManagerEntry returns the catalog description for a dispatch setting, stamping
// the bound key and supported actions. Any other key delegates to the base
// settings catalog, so callers can use this one entry point for all settings.
func ManagerEntry(key string, actions []string) assistantwire.Setting {
	if e, ok := entries()[key]; ok {
		e.Key, e.Actions = key, actions
		return e
	}
	return settings.ManagerEntry(key, actions)
}
