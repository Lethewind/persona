package daemonalert

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/i18n"
)

// TargetsSetting is the validated content of a persona_settings allowlist edit. The root adapter reads it through
// behavior methods and applies the change only after owner approval; no exported data record is exposed.
type TargetsSetting interface {
	Unchanged() bool
	Summary() string
	Applied() string
	Targets() []string
	CardText(i18n.Lang) string
}

type targetsSetting struct {
	targets    []string
	beforeText string
	afterText  string
	summary    string
	applied    string
	unchanged  bool
}

func (s targetsSetting) Unchanged() bool   { return s.unchanged }
func (s targetsSetting) Summary() string   { return s.summary }
func (s targetsSetting) Applied() string   { return s.applied }
func (s targetsSetting) Targets() []string { return s.targets }
func (s targetsSetting) CardText(l i18n.Lang) string {
	return i18n.T(l, "assistant-settings_tool.change_daemon_alert_targets", i18n.Args{"before": s.beforeText, "after": s.afterText})
}

// PrepareTargetsSetting parses a settings-tool value and builds its localized summary and approval-card text.
func PrepareTargetsSetting(raw json.RawMessage, before []string, lang i18n.Lang) (TargetsSetting, error) {
	targets, err := ParseTargetsValue(raw)
	if err != nil {
		return nil, err
	}
	before = NormalizeTargets(before)
	beforeText, afterText := FormatTargets(before), FormatTargets(targets)
	if beforeText == "" {
		beforeText = "-"
	}
	if afterText == "" {
		afterText = "-"
	}
	s := targetsSetting{
		targets: targets, beforeText: beforeText, afterText: afterText,
		summary:   i18n.T(lang, "assistant-settings_tool.daemon_alert_targets_unchanged"),
		unchanged: slices.Equal(before, targets),
	}
	if !s.unchanged {
		s.summary = ""
		s.applied = i18n.T(lang, "assistant-settings_tool.daemon_alert_targets_saved", i18n.Args{"value": afterText})
	}
	return s, nil
}
