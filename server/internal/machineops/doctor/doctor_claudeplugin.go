package doctor

import (
	"context"

	"github.com/nwverse/persona/server/internal/claudeplugin"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// CheckClaudePluginImpl asks the injected plugin manager for status and, when fixing
// and the plugin is not current, installs it. The node root supplies the manager
// and the resident keeper snapshot; this function owns the state classification
// and report shape.
func CheckClaudePluginImpl(ctx context.Context, lang i18n.Lang, fix bool,
	do func(context.Context, claudeplugin.Op) (proto.ClaudePlugin, error)) (Check, bool, bool) {
	st, err := do(ctx, claudeplugin.OpStatus)
	if err == nil && st.State == proto.ClaudePluginClaudeMissing {
		return Check{}, false, false
	}
	current := err == nil && st.State == proto.ClaudePluginInstalled && st.Bundled != "" && st.Version == st.Bundled
	fixed := fix && !current
	if fixed {
		st, err = do(ctx, claudeplugin.OpInstall)
	}
	return FormatClaudePluginCheck(lang, st, err, fixed)
}

// FormatClaudePluginCheck projects a plugin status into the doctor line.
func FormatClaudePluginCheck(lang i18n.Lang, st proto.ClaudePlugin, err error, fixed bool) (Check, bool, bool) {
	if err == nil && st.State == proto.ClaudePluginClaudeMissing {
		return Check{}, false, false
	}
	current := err == nil && st.State == proto.ClaudePluginInstalled && st.Bundled != "" && st.Version == st.Bundled
	c := Check{Name: "claude-plugin", Status: DoctorWarn,
		Detail: i18n.T(lang, "node-doctor.claude_plugin_warn"), Hint: i18n.T(lang, "node-doctor.claude_plugin_hint")}
	if current {
		c.Status, c.Hint = DoctorOK, ""
		c.Detail = i18n.T(lang, "node-doctor.claude_plugin_ok", i18n.Args{"version": st.Version})
	} else {
		c.Items = []string{st.State}
		if err != nil {
			c.Items = append(c.Items, err.Error())
		} else if st.Error != "" {
			c.Items = append(c.Items, st.Error)
		}
	}
	return c, true, fixed && current
}
