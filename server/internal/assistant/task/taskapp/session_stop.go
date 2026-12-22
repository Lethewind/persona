package taskapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ParkConnections remembers the first connection used for each list read.
// A slow probe of a second Agent must not let the first one disconnect and
// reconnect unnoticed before the supervisor records the park.
type ParkConnections map[string]struct {
	generation uint64
	connected  time.Time
}

func (p ParkConnections) Observe(machine string, epoch func(string) (uint64, time.Time)) {
	if first, seen := p[machine]; !seen {
		first.generation, first.connected = epoch(machine)
		p[machine] = first
	}
}

func (p ParkConnections) Current(fresh func(string) bool, epoch func(string) (uint64, time.Time)) bool {
	for machine, first := range p {
		if gen, at := epoch(machine); gen != first.generation || !at.Equal(first.connected) || !fresh(machine) {
			return false
		}
	}
	return true
}

// ParkPresence checks every matching alias. An archived label or an offline
// duplicate must never mask a running row. An ordinary listed idle Agent can
// still wait for an external event.
func ParkPresence(list []proto.Session, id string, reportedDone func(proto.Session) (time.Time, bool)) (listed, executing bool) {
	for _, c := range list {
		if !proto.SessionNamesID(c, id) {
			continue
		}
		listed = true
		busy := dispatchguard.Executing(c)
		if busy && reportedDone != nil {
			// A report can settle only leftover shells of a finished turn.
			if at, done := reportedDone(c); done && BackgroundLeftOver(c, true, at) && AgentSettled(c, true, at, false) {
				busy = false
			}
		}
		if busy || c.QueuedRelayed > 0 || c.Compaction.Running() ||
			c.Archived && (c.PaneID != "" || c.Status == proto.StatusBlocked || c.Status == proto.StatusUnknown) {
			return true, true
		}
	}
	return listed, false
}

// ProbeSessionStop asks the current node about execution, only after a list
// miss. Missing sessions can park but cannot supply a turn. Older nodes ignore
// check_stopped. Neither their ordinary success nor no_transcript is proof.
func ProbeSessionStop(ctx context.Context, machine, id string,
	call func(context.Context, string, string, any, any) error,
	fresh func(string) bool, epoch func(string) (uint64, time.Time)) (*proto.Session, bool) {
	if machine == "" || id == "" || ctx.Err() != nil || !fresh(machine) {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	gen, conn := epoch(machine)
	var reply devicewire.SessionStopCheck
	err := call(ctx, machine, "session.info", map[string]any{"session_id": id, "check_stopped": true}, &reply)
	if next, at := epoch(machine); next != gen || !at.Equal(conn) || !fresh(machine) || ctx.Err() != nil {
		return nil, false
	}
	if err != nil {
		return nil, SessionConfirmedMissing(err)
	}
	if string(reply.SessionID) != id || !reply.ConfirmedStopped {
		return nil, false
	}
	row := reply.History
	if row == nil {
		return nil, true
	}
	if row.SessionID != id || row.MachineID != "" && row.MachineID != machine || row.Status != proto.StatusOffline ||
		row.PaneID != "" || row.Capabilities == nil || row.Capabilities.Send || row.Capabilities.Terminal ||
		!row.Capabilities.Read || row.SourceKind != "codex_history" || row.Agent != "codex" ||
		dispatchguard.Executing(*row) || SessionPendingWorkVeto(*row) || SessionSettleVeto(*row, time.Time{}) ||
		row.BackgroundWaiting || row.AwaitsReply || row.Loop != nil {
		return nil, false
	}
	row.MachineID = machine
	if row.Rev <= 0 || row.UpdatedAt.IsZero() || !ProvenStoppedRow(*row) {
		return nil, true // stopped execution alone cannot settle a round
	}
	return row, true
}

// SessionConfirmedMissing reports whether err is a node's authoritative confirmation that a session does not exist.
func SessionConfirmedMissing(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeNotFound || len(re.Data) == 0 ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var data struct {
		Reason           string `json:"reason"`
		ConfirmedMissing *bool  `json:"confirmed_missing"`
		Retryable        bool   `json:"retryable"`
	}
	if json.Unmarshal(re.Data, &data) != nil || data.Retryable || data.Reason == proto.NotFoundNoTranscript {
		return false
	}
	if data.ConfirmedMissing != nil {
		return *data.ConfirmedMissing
	}
	return data.Reason == proto.NotFoundUnknownSession
}

// StopPresenceRow chooses the live terminal over stopped or non-terminal aliases
// for continuation and replacement. Parking checks all aliases independently.
func StopPresenceRow(list []proto.Session, id string, stoppedRow func(proto.Session) bool) (row proto.Session, stopped, listed bool) {
	live := false
	liveHasTerminal := false
	for _, c := range list {
		if !proto.SessionNamesID(c, id) {
			continue
		}
		cLive := !(c.Archived || stoppedRow(c))
		cTerm := c.PaneID != "" || (c.Capabilities != nil && c.Capabilities.Terminal)
		if !listed {
			row = c
			listed = true
		}
		if cLive {
			if !live || (cTerm && !liveHasTerminal) {
				row = c
				liveHasTerminal = cTerm
			}
			live = true
		}
	}
	if !listed {
		return proto.Session{}, false, false
	}
	return row, !live, true
}

// WithStoppedHistory supplements only the settlement view, after supersession
// was computed from real rows. Never publish the candidates as live inventory,
// reuse them for dispatch, or mark their turns closed here.
func WithStoppedHistory(ctx context.Context, rows []proto.Session, gone map[[2]string]bool,
	count int, at func(int) (string, string, bool), probe func(context.Context, string, string) *proto.Session) []proto.Session {
	out := rows
	for i := range count {
		machine, id, active := at(i)
		if !active || gone[[2]string{machine, id}] || ctx.Err() != nil {
			continue
		}
		if slices.ContainsFunc(out, func(row proto.Session) bool {
			return (row.MachineID == "" || row.MachineID == machine) && proto.SessionNamesID(row, id)
		}) {
			continue
		}
		if row := probe(ctx, machine, id); row != nil && ctx.Err() == nil {
			if len(out) == len(rows) {
				out = slices.Clone(rows)
			}
			out = append(out, *row)
		}
	}
	return out
}

// SessionNames collects all the machine-known aliases for a link, including
// the original id even if the session has rolled out of the list.
func SessionNames(list []proto.Session, id string) map[string]struct{} {
	ids := map[string]struct{}{id: {}}
	for _, c := range list {
		if !proto.SessionNamesID(c, id) {
			continue
		}
		ids[c.SessionID] = struct{}{}
		for _, al := range c.Aliases() {
			ids[al] = struct{}{}
		}
	}
	return ids
}

// StopConfirmsGone applies only to session.stop. A pre-code node can prove
// absence by naming the exact legacy pane it refused. The same wording for a
// companion id is ambiguous because several panes can share the conversation.
func StopConfirmsGone(err error, id string, legacyPane func(string) bool) bool {
	var re *rpc.Error
	return errors.As(err, &re) && (re.Code == proto.CodeNotFound ||
		re.Code == "" && re.Message == fmt.Sprintf("invalid session id %q", id) && legacyPane(id))
}
