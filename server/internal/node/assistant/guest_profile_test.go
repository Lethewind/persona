package assistant

import (
	"testing"

	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// A new room that names no profile signs in as the assistant's conversations did, never in a new profile without a
// login. A profile it names, a resumed room, another guest and a node with one profile alone keep the usual choice.
func TestGuestStartProfile(t *testing.T) {
	const room = execassistant.GuestMeeting
	for _, c := range []struct {
		asked, kind    string
		resume, scoped bool
		want           string
	}{
		{"", room, false, false, "legacy"},
		{"~/.claude-work", room, false, false, "~/.claude-work"},
		{"", room, true, false, ""},
		{"", "", false, false, ""},
		{"", room, false, true, ""},
	} {
		if got := assistantguest.StartProfile(c.asked, c.kind, c.resume, c.scoped); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}
