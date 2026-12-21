package cardpolicy

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNamesCardSource(t *testing.T) {
	// canonical knows "mac-old" as an older alias of "mac". byName is the computer list: "mac" is called "Mac", and a
	// third computer, "other-box", has the display name "gone-box", which is also the id of a computer no longer listed.
	// "Studio" names two computers.
	canonical := func(m string) string {
		if m == "mac-old" {
			return "mac"
		}
		return m
	}
	byName := func(m string) (string, bool) {
		switch m {
		case "mac", "Mac":
			return "mac", true
		case "server", "Server":
			return "server", true
		case "other-box", "gone-box":
			return "other-box", true
		}
		return "", false // unknown, or "Studio", which names two computers
	}
	ix := proto.Interaction{ID: "ix_1", MachineID: "mac-old", SessionID: "a1b2c3d4-0000-7000-8000-000000000001", Kind: proto.IxPermission}
	gone := proto.Interaction{ID: "ix_2", MachineID: "gone-box", SessionID: ix.SessionID, Kind: proto.IxPermission}
	studio := proto.Interaction{ID: "ix_3", MachineID: "Studio", SessionID: ix.SessionID, Kind: proto.IxPermission}
	for _, tc := range []struct {
		name, machine, session string
		ix                     proto.Interaction
		want                   bool
	}{
		{"machine id and full session", "mac", ix.SessionID, ix, true},
		{"card's own machine id", "mac-old", ix.SessionID, ix, true},
		{"machine name and eight-character prefix", "Mac", "a1b2c3d4", ix, true},
		{"padded arguments", " mac ", " " + ix.SessionID + " ", ix, true},
		{"longer prefix", "mac", "a1b2c3d4-0000", ix, true},
		{"no machine", "", ix.SessionID, ix, false},
		{"prefix shorter than eight characters", "mac", "a1b2c3d", ix, false},
		{"no session", "mac", "", ix, false},
		{"another session", "mac", "a1b2c3d4-0000-7000-8000-000000000002", ix, false},
		{"a prefix that is not the card's", "mac", "a1b2c3d5", ix, false},
		{"the session with a suffix", "mac", ix.SessionID + "0", ix, false},
		{"another computer", "server", ix.SessionID, ix, false},
		{"another computer by name", "Server", "a1b2c3d4", ix, false},
		{"an unknown computer", "laptop", ix.SessionID, ix, false},
		{"unlisted card machine by its own id", "gone-box", ix.SessionID, gone, true},
		{"computer whose name is the card's machine id", "other-box", ix.SessionID, gone, false},
		{"ambiguous name", "Studio", ix.SessionID, ix, false},
		{"ambiguous name that is the card's machine id", "Studio", ix.SessionID, studio, true},
		{"computer of an ambiguous card machine", "mac", ix.SessionID, studio, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NamesCardSource(tc.ix, tc.machine, tc.session, canonical, byName); got != tc.want {
				t.Fatalf("NamesCardSource(%s, %q, %q) = %v, want %v", tc.ix.MachineID, tc.machine, tc.session, got, tc.want)
			}
		})
	}
	for _, card := range []proto.Interaction{{ID: "ix_4", MachineID: "mac"}, {ID: "ix_5", SessionID: ix.SessionID}} {
		if NamesCardSource(card, "mac", ix.SessionID, canonical, byName) || NamesCardSource(card, "", "", canonical, byName) {
			t.Fatalf("the source of %+v, which lacks a session or a machine, was named", card)
		}
	}
}
