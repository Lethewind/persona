package spacework

import (
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// SpaceOf is the space of an assistant conversation: its own Space when the hub set it, else its
// directory's. It is the state-independent form of the assistant root package's spaceOf.
func SpaceOf(c proto.Session) string {
	if c.Space != "" {
		return c.Space
	}
	return identity.SpaceOf(c.Cwd)
}

// RunSpace is the space a session works in for hiding and confirming: its own Space or its
// directory's, a directory inside a space counting as the space (SpaceAt: this only hides, so a
// subfolder counts).
func RunSpace(c proto.Session) string {
	if sp := SpaceOf(c); sp != "" {
		return sp
	}
	return identity.SpaceAt(c.Cwd)
}

// RunSessionSpace finds sid in a live session listing and returns its run space. A missing sid is not found.
func RunSessionSpace(list []proto.Session, sid string) (string, bool) {
	for _, c := range list {
		if c.SessionID == sid {
			return RunSpace(c), true
		}
	}
	return "", false
}
