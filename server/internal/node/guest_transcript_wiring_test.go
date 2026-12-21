//go:build !node_shard || node_assistant

package node

import (
	"path/filepath"
	"testing"
)

// The table-driven classification parity (including the independent legacy
// oracle) moved to sessionexec/assistant as TestGuestTranscriptPathParity and
// TestGuestTranscriptPathAllocations in W10-1d3. This root suite keeps the
// B-class wiring contract: the Node methods still route through the same core
// with the node-built marker carrier and the platform fold mode.
func TestGuestTranscriptPathNodeWiring(t *testing.T) {
	n, home := testNode(t)
	pass := newCodexListPass()
	dataDirs := []string{
		filepath.Join(home, "MixedDisk"),
		filepath.Join(home, ".persona", "guest", "custom"),
	}
	persona := ownPersonaWithHome(home, "", pass, guestPathCaseFold(), dataDirs...)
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
			guest, meeting := guestTranscriptPath(tc.src, guestPathCaseFold(), func() ownPersona {
				return pass.ownPersona(n)
			})
			if got := n.isGuestTranscriptPathIn(tc.src, pass); got != guest {
				t.Errorf("isGuestTranscriptPathIn(%q) = %t, core = %t", tc.src, got, guest)
			}
			if got := n.isMeetingRoomTranscriptPathIn(tc.src, pass); got != meeting {
				t.Errorf("isMeetingRoomTranscriptPathIn(%q) = %t, core = %t", tc.src, got, meeting)
			}
			// The nil-pass entry points build their own persona from the node.
			if got := n.isGuestTranscriptPath(tc.src); got != n.isGuestTranscriptPathIn(tc.src, nil) {
				t.Errorf("isGuestTranscriptPath(%q) diverged from the nil-pass path", tc.src)
			}
		})
	}
}
