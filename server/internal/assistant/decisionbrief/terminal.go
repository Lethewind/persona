package decisionbrief

import "github.com/nwverse/persona/server/internal/proto"

const terminalQuestionsMax = 256

type endedAskQuestion struct{ machine, session, status, reason string }

type Terminal struct {
	terminal map[string]endedAskQuestion
	order    []string
}

func (b *Terminal) Lookup(id string) (bool, string, string, string, string) {
	t, ok := b.terminal[id]
	return ok, t.machine, t.session, t.status, t.reason
}
func (b *Terminal) Record(ix proto.Interaction, status, reason string) {
	if b.terminal == nil {
		b.terminal = map[string]endedAskQuestion{}
	}
	if _, exists := b.terminal[ix.ID]; !exists {
		b.order = append(b.order, ix.ID)
		for len(b.order) > terminalQuestionsMax {
			delete(b.terminal, b.order[0])
			b.order = b.order[1:]
		}
	}
	b.terminal[ix.ID] = endedAskQuestion{ix.MachineID, ix.SessionID, status, reason}
}
