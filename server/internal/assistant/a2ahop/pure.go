package a2ahop

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Shared relay limits and windows. The root package keeps its own same-valued
// constants for the relay book it owns; the engine carries the identical rules
// so the move changes no threshold.
const (
	relayMaxHops       = 3
	relayWindow        = 10 * time.Minute
	relayHopMemory     = time.Hour
	relayRoundsMax     = 6
	relayRoundWindow   = time.Hour
	ownerTurnStartWait = time.Minute
	ownerTurnMax       = 30 * time.Minute

	eventA2ABytes = 4 << 10
	eventFYIBytes = 2 << 10
)

// agentStartTimeout bounds how long a launched Agent session is awaited. The
// root var stays mutable for tests; the engine reads the live value through the
// Host port for the list probe timeout, while this fixed bound matches the
// production default for the in-flight delivery windows.
var agentStartTimeout = nodeproto.SessionStartSeconds * time.Second

func relaySentKeep() time.Duration { return max(relayWindow, relayRoundWindow) }

var firstNonEmpty = textfmt.FirstNonEmpty

// standingComputerOffline is the sidebar direction state for an offline machine.
const standingComputerOffline = sidebar.ComputerOffline

// SpaceHealth is the health space's name.
const SpaceHealth = identity.SpaceHealth

// randomHex returns n random bytes encoded as lowercase hex.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// newStartSessionID mints an RFC 4122-shaped v4 session id.
func newStartSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("a2ahop: cannot make a start session id: %v", err))
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// spaceOf is the space a session belongs to.
func spaceOf(c proto.Session) string {
	if c.Space != "" {
		return c.Space
	}
	return identity.SpaceOf(c.Cwd)
}

// runSpace is the space a session works in for hiding/confirmation.
func runSpace(c proto.Session) string {
	if sp := spaceOf(c); sp != "" {
		return sp
	}
	return identity.SpaceAt(c.Cwd)
}

// a2aSessionCaller builds the authenticated caller identity for a ref.
func a2aSessionCaller(ref a2aRef) a2aCaller {
	return a2aCaller{Ref: ref, Owner: "session:" + ref.Machine + "/" + ref.Session}
}
