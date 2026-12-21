// Guest conversation admission and tool bounds. A guest is an assistant
// conversation that answers someone else for the user; every guest runs on
// Claude Code with a stripped tool set. These rules are node-free so the root
// shell and the execution leaves share one source of truth.
//
//persona:layer application
package assistant

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// MaxGuestTools is the hub's bound for ordinary extension/group/handoff
// guests (assistant/guest.go).
const GuestMaxTools = 8

// MaxMeetingGuestTools bounds MCP tools for a meeting room guest (meeting
// tools plus scoped work lookups).
const GuestMaxMeetingTools = 24

// Meeting guest built-in tools: read-only web search by default; WebFetch is
// added only when the hub explicitly grants guest.web_read=true. Local
// filesystem, shell, edit, agent and skill tools remain stripped.
const (
	MeetingGuestDefaultBuiltinTools = "WebSearch"
	MeetingGuestWebReadBuiltinTools = "WebSearch,WebFetch"
)

// GuestMeeting is the kind of a meeting room conversation; GuestDefault is the
// canonical runtime guest_policy.kind for non-room guests.
const (
	GuestMeeting = "meeting"
	GuestDefault = "guest"
)

var GuestToolNamePattern = lazyre.New(`^[a-z][a-z0-9_]{0,63}$`)

// CheckGuestToolsForKind validates tools against kind's tool-count limit
// (GuestMaxMeetingTools for meeting rooms and larkx_dm, GuestMaxTools for all
// other guest kinds) and checks that every entry is a plain identifier (they go
// into --allowedTools).
func CheckGuestToolsForKind(kind string, tools []string) error {
	limit := GuestMaxTools
	if kind == GuestMeeting || kind == "larkx_dm" { // larkx_dm mirrors assistant/larkxdm.GuestKind; same 24 cap
		limit = GuestMaxMeetingTools
	}
	if len(tools) == 0 || len(tools) > limit {
		return fmt.Errorf("a guest conversation takes 1 to %d tools", limit)
	}
	for _, t := range tools {
		if !GuestToolNamePattern.MatchString(t) {
			return fmt.Errorf("bad guest tool %q", t)
		}
	}
	return nil
}

// GuestRuntimeKind returns the non-empty kind sent in guest_policy and
// registered with beginGuestStart. Call CheckGuestToolsForKind before
// defaulting so meeting-room kind mismatches still fail closed.
func GuestRuntimeKind(kind string) string {
	return cmp.Or(strings.TrimSpace(kind), GuestDefault)
}

// MeetingWebReadAllowed reports whether a meeting room's explicit web_read
// grant adds WebFetch to its default WebSearch built-in.
func MeetingWebReadAllowed(kind string, webRead *bool) bool {
	return kind == GuestMeeting && webRead != nil && *webRead
}

// CanonicalTools trims, sorts and de-duplicates guest tool names.
func CanonicalTools(tools []string) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		if s := strings.TrimSpace(tool); s != "" {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
