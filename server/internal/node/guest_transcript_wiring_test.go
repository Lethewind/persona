//go:build !node_shard || node_assistant

package node

import (
	"path/filepath"
	"testing"

	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// The table-driven classification parity (including the independent legacy
// oracle) moved to sessionexec/assistant as TestGuestTranscriptPathParity and
// TestGuestTranscriptPathAllocations in W10-1d3. This root suite keeps the
// B-class wiring contract: the Node methods still route through the same core
// with the node-built marker carrier and the platform fold mode.
func TestGuestTranscriptPathNodeWiring(t *testing.T) {
	n, home := testNode(t)
	pass := newListRound()
	dataDirs := []string{
		filepath.Join(home, "MixedDisk"),
		filepath.Join(home, ".persona", "guest", "custom"),
	}
	persona := ownPersonaWithHome(home, "", pass.files(), sessionassistant.GuestPathFold(), dataDirs...)
	pass.persona = &persona
	const uuid = "abcdef01-2345-6789-abcd-ef0123456789"
	cases := []struct {
		name string
		src  string
	}{
		{"guest", filepath.Join("projects", projectName(filepath.Join(dataDirs[1], "guest")), "session.jsonl")},
		{"meeting", filepath.Join("projects", projectName(filepath.Join(dataDirs[1], "guest-meeting"))+"-"+uuid, "session.jsonl")},
		{"ordinary", filepath.Join("projects", "Ordinary-MixedCase-Project", "session.jsonl")},
		{"empty", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			guest, meeting := sessionassistant.GuestTranscriptPath(tc.src, sessionassistant.GuestPathFold(), func() sessionassistant.ProjectMarkers {
				return sessionassistant.ProjectMarkers{MeetingProjects: persona.meetingProjects, GuestProjects: persona.guestProjects}
			})
			if got := n.guestPaths(pass).GuestTranscript(tc.src); got != guest {
				t.Errorf("isGuestTranscriptPathIn(%q) = %t, core = %t", tc.src, got, guest)
			}
			if _, got := n.guestPaths(pass).Transcript(tc.src); got != meeting {
				t.Errorf("isMeetingRoomTranscriptPathIn(%q) = %t, core = %t", tc.src, got, meeting)
			}
			// The nil-pass entry points build their own persona from the node.
			want, _ := sessionassistant.GuestTranscriptPath(tc.src, sessionassistant.GuestPathFold(), func() sessionassistant.ProjectMarkers {
				own := (*listRound)(nil).ownPersona(n)
				return sessionassistant.ProjectMarkers{MeetingProjects: own.meetingProjects, GuestProjects: own.guestProjects}
			})
			if got := n.guestPaths(nil).GuestTranscript(tc.src); got != want {
				t.Errorf("isGuestTranscriptPath(%q) diverged from the nil-pass path", tc.src)
			}
		})
	}
}
