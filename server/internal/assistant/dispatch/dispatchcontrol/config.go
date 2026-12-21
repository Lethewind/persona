package dispatchcontrol

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/settings/dispatchcatalog"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Config binds policy aliases to operator-owned collaboration roles. A plugin
// cannot supply launchers, commands, settings keys or model parameters.
type Config = assistantwire.DispatchPolicyConfig

func Parse(raw json.RawMessage) (Config, error) {
	var c Config
	if !decode(raw, &c) || c.Mode != "off" && c.Mode != "shadow" && c.Mode != "live" {
		return Config{}, ErrRejected
	}
	if c.Mode != "off" && c.Provider != "dispatch-policy" {
		return Config{}, ErrRejected
	}
	if c.Mode == "live" && len(c.Projects) == 0 {
		return Config{}, ErrRejected
	}
	for _, project := range c.Projects {
		if project == "" {
			return Config{}, ErrRejected
		}
	}
	for k, v := range c.Roles {
		if !identifier.MatchString(k) || !identifier.MatchString(v) {
			return Config{}, ErrRejected
		}
	}
	for kind, routes := range c.Routes {
		if !identifier.MatchString(kind) || len(routes) == 0 || len(routes) > 8 {
			return Config{}, ErrRejected
		}
		seen := map[string]bool{}
		for _, r := range routes {
			if !identifier.MatchString(r) || seen[r] || c.Mode == "live" && c.Roles[r] == "" {
				return Config{}, ErrRejected
			}
			seen[r] = true
		}
	}
	return c, nil
}

type SettingStore interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

func ReadMode(ctx context.Context, st SettingStore) (string, error) {
	var raw json.RawMessage
	if st != nil {
		found, err := st.Setting(ctx, dispatchcatalog.DispatchModeKey, &raw)
		if err != nil {
			return "", err
		}
		if found {
			return string(raw), nil
		}
	}
	return `{"mode":"off"}`, nil
}
func PrepareMode(ctx context.Context, st SettingStore, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
	cfg, err := Parse(raw)
	if err != nil {
		return "", "", nil, ErrRejected
	}
	before, err := ReadMode(ctx, st)
	if err != nil {
		return "", "", nil, err
	}
	after, _ := json.Marshal(cfg)
	if before == string(after) {
		return before, before, nil, nil
	}
	return before, string(after), func(ctx context.Context) (string, error) {
		now, err := ReadMode(ctx, st)
		if err != nil || now != before || st == nil {
			return "", errors.New("dispatch settings changed or unavailable")
		}
		if err := st.PutSetting(ctx, dispatchcatalog.DispatchModeKey, json.RawMessage(after)); err != nil {
			return "", err
		}
		return "Dispatch settings saved for future decisions", nil
	}, nil
}

// ModeChangeCard renders the owner-facing dispatch-mode change card text.
func ModeChangeCard(l i18n.Lang, before, after string) string {
	return i18n.T(l, "assistant-settings_tool.change_dispatch_mode", i18n.Args{"before": before, "after": after})
}

// ModeChange is the root settings-change record the mode setter builds.
type ModeChange struct {
	unchanged bool
	before    string
	after     string
	apply     func(context.Context) (string, error)
}

// Unchanged reports whether the mode already equals the requested value.
func (m ModeChange) Unchanged() bool { return m.unchanged }

// Before is the previous mode value.
func (m ModeChange) Before() string { return m.before }

// After is the requested mode value.
func (m ModeChange) After() string { return m.after }

// Apply commits the mode change.
func (m ModeChange) Apply() func(context.Context) (string, error) { return m.apply }

// PrepareModeChange prepares the mode setting and the exact change record
// fields the root ownChange needs (card text is rendered by the root lang).
func PrepareModeChange(ctx context.Context, st SettingStore, raw json.RawMessage) (ModeChange, error) {
	before, after, apply, err := PrepareMode(ctx, st, raw)
	if err != nil {
		return ModeChange{}, err
	}
	if apply == nil {
		return ModeChange{unchanged: true}, nil
	}
	return ModeChange{before: before, after: after, apply: apply}, nil
}
