package modelswitch

import (
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

type RuntimeModeInput = runtimeModeInput

// RuntimeModeInput is the node-kernel facts the runtime launcher compatibility
// decision needs. The root adapter resolves route ownership and records.
type runtimeModeInput struct {
	RuntimeAssistant bool
	RouteKind        proto.SessionRouteKind
	// RouteResolved reports whether the runtime route resolved; TargetID is the
	// session the route points at and RouteLauncher its row launcher.
	RouteResolved  bool
	TargetID       string
	RouteLauncher  string
	RouteKnown     bool
	BelongsKnown   bool
	RecordLauncher string
	OwnLauncher    string
	OwnKnown       bool
}

// RuntimeModeDecision is the pure compatibility classification for a runtime
// session.modes launcher/effort change. It returns handled (the node should
// refuse or own the call) and the refusal error category/message. The root
// builds the localized coded error.
func RuntimeModeDecision(in RuntimeModeInput, launcher, from string) (handled bool, code, message string) {
	own := in.RecordLauncher
	if !in.RuntimeAssistant {
		switch in.RouteKind {
		case proto.SessionRouteAppServer, proto.SessionRouteTerminal:
			return false, "", ""
		case proto.SessionRouteRuntime:
			if !in.RouteResolved {
				return true, "route_unavailable", ""
			}
			if own == "" {
				own = in.RouteLauncher
			}
		default:
			if !in.BelongsKnown {
				return false, "", ""
			}
		}
	}
	if own == "" && in.OwnKnown {
		own = in.OwnLauncher
	}
	launcher, from = strings.TrimSpace(launcher), strings.TrimSpace(from)
	if current := FirstNonEmpty(own, from); current != "" && launcher != current {
		return true, proto.CodeLauncherIncompatible, "runtime_launcher_switch_unsupported"
	}
	if own != "" && from != "" && from != own {
		return true, proto.CodeSwitchStale, fmt.Sprintf("the session runs on launcher %s now, not %s", own, from)
	}
	return true, "", ""
}

// FirstNonEmpty returns the first non-empty string.
func FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

var _ = context.Background
