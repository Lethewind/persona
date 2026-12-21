package noderecovery

import (
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// StillAtWork reports whether err is the node's answer to the sweep's freeze (session.interrupt) for an Agent whose
// turn was already over and whose background work (a background command, a subagent, a workflow) still keeps it
// Working: proto.CodeTurnOverBackground (#10828). Nothing was interrupted and nothing failed, so that Agent is still at
// work. The sweep neither counts its freeze as failed nor wakes it or reports it as unresumable (#35533): once its
// background work ends it starts its next turn by itself. The freeze cannot pause that work and does not try to.
func StillAtWork(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == proto.CodeTurnOverBackground
}
