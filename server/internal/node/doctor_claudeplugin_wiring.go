package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/claudeplugin"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/machineops/doctor"
	"github.com/nwverse/persona/server/internal/proto"
)

// Node-owned Claude plugin status/fix wiring. The state classification and
// report projection live in machineops/doctor.

func doctorClaudePlugin(ctx context.Context, lang i18n.Lang, fix bool) (DoctorCheck, bool, bool) {
	if !fix {
		if st := cachedClaudePluginStatus(); st != nil {
			return doctor.FormatClaudePluginCheck(lang, *st, nil, false)
		}
	}
	return doctor.CheckClaudePlugin(ctx, lang, fix, ClaudePluginManager(nil).Do)
}

func doctorClaudePluginReadOnly(_ context.Context, lang i18n.Lang, _ bool) (DoctorCheck, bool, bool) {
	st := cachedClaudePluginStatus()
	if st == nil {
		return DoctorCheck{}, false, false
	}
	return doctor.FormatClaudePluginCheck(lang, *st, nil, false)
}

func cachedClaudePluginStatus() *proto.ClaudePlugin {
	if k := claudePluginKeeper.Load(); k != nil {
		if st := k.Status(); st != nil {
			return st
		}
	}
	if st, err := claudeplugin.ReadStatus(ClaudePluginManager(nil).DataDir); err == nil && st != nil {
		return st
	}
	return nil
}

// checkClaudePlugin is the white-box entry point the retained node tests use.
func checkClaudePlugin(ctx context.Context, lang i18n.Lang, fix bool,
	do func(context.Context, claudeplugin.Op) (proto.ClaudePlugin, error)) (DoctorCheck, bool, bool) {
	return doctor.CheckClaudePlugin(ctx, lang, fix, do)
}

// formatClaudePluginCheck is the white-box projection entry point.
func formatClaudePluginCheck(lang i18n.Lang, st proto.ClaudePlugin, err error, fixed bool) (DoctorCheck, bool, bool) {
	return doctor.FormatClaudePluginCheck(lang, st, err, fixed)
}

var _ = doctor.DoctorOK
