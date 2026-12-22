package fleetinventory

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/proto"
)

// HeldOnlySessions returns canonical session keys whose pending cards are all held by a supervisor or assistant.
// The folded callback resolves the session's current parent and side conversation.
func HeldOnlySessions(snap []proto.Interaction, canonical func(string) string,
	folded func(machine, session string) (underMachine, under, side string)) map[[2]string]bool {
	if len(snap) == 0 {
		return nil
	}
	type flags struct {
		held bool
		user bool
	}
	bySession := map[[2]string]flags{}
	mark := func(m, sid string, delegating bool) {
		if m == "" || sid == "" {
			return
		}
		k := [2]string{m, sid}
		st := bySession[k]
		if delegating {
			st.held = true
		} else {
			st.user = true
		}
		bySession[k] = st
	}
	for _, ix := range snap {
		mid := canonical(ix.MachineID)
		underMid, under, side := folded(mid, ix.SessionID)
		if under == "" && ix.FoldedUnder != "" {
			under, underMid, side = ix.FoldedUnder, ix.FoldedUnderMachineID, ix.FoldedSide
		}
		mark(mid, ix.SessionID, ix.Delegating)
		if under != "" {
			mark(canonical(cmp.Or(underMid, mid)), under, ix.Delegating)
		}
		if side != "" {
			mark(mid, side, ix.Delegating)
		}
	}
	out := map[[2]string]bool{}
	for k, st := range bySession {
		if st.held && !st.user {
			out[k] = true
		}
	}
	return out
}
