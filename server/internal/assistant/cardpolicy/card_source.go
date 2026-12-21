package cardpolicy

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// cardSessionPrefix is the shortest session prefix that names a card's source: interaction_answer takes a "session id
// or 8-char prefix", and the supervision messages show a card's session by its first eight characters.
const cardSessionPrefix = 8

// NamesCardSource reports whether the machine and session of an interaction_answer call name the source of card ix
// the way the tool names an agent: session is the card's session id or a prefix of it at least eight characters long,
// and machine, which must be given, is the card's computer by its id or its name.
//
// The two lookups have separate roles. canonical only turns a machine id into the id the manager keeps; it is the only
// lookup the card's own machine id goes through. byName resolves the call's machine argument, a name or ssh alias, to
// the id of the one computer it names, and reports false when it names none or several. The card's machine is never
// looked up by name, so an old or offline machine id that is another computer's name cannot stand for that computer.
func NamesCardSource(ix proto.Interaction, machine, session string, canonical func(string) string, byName func(string) (string, bool)) bool {
	session, machine = strings.TrimSpace(session), strings.TrimSpace(machine)
	if ix.SessionID == "" || ix.MachineID == "" || machine == "" {
		return false
	}
	if session != ix.SessionID && (len(session) < cardSessionPrefix || !strings.HasPrefix(ix.SessionID, session)) {
		return false
	}
	card := canonical(ix.MachineID)
	if canonical(machine) == card {
		return true
	}
	id, ok := byName(machine)
	return ok && id != "" && canonical(id) == card
}
