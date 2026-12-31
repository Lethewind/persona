package taskapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/lazyre"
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
// It deliberately stays conservative for superseded links: park admission is
// not settlement, and any unreleased link that might still execute prevents an
// explicit park. Historical links must be released or dismissed to stop being
// considered here.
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

// StartedRow is the row of session id, which an earlier start opened (zero: list, the machine's sessions, does not name
// it, or is not current: unreadable, or not from the connection the machine has now). A new start may replace the
// session only on proof that it stopped: every row naming id is a stop its node confirmed, with the capabilities it
// left, or no row does and the machine confirms id missing. An offline row alone is no proof, since a node also lists
// the rows of a disconnected runtime offline while their Agents run on, nor is an archived one.
func StartedRow(list []proto.Session, current bool, id string, stoppedAgent func(proto.Session) bool, confirmedMissing func() bool) (row proto.Session, stopped bool) {
	if !current {
		return proto.Session{}, false
	}
	confirmed := func(c proto.Session) bool { return stoppedAgent(c) && c.Capabilities != nil }
	row, _, listed := StopPresenceRow(list, id, confirmed)
	if !listed {
		return row, confirmedMissing()
	}
	return row, !slices.ContainsFunc(list, func(c proto.Session) bool { return proto.SessionNamesID(c, id) && !confirmed(c) })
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

// ProbeStoppedHistoryRow probes an unlisted session on machine and returns its row only when the
// work store is loaded, nothing is queued for id, no open interaction or wake holds it, and the
// row passes ProvenStoppedRow.
func ProbeStoppedHistoryRow(
	ctx context.Context, machine, id string,
	call func(context.Context, string, string, any, any) error,
	fresh func(string) bool,
	epoch func(string) (uint64, time.Time),
	loadWork func(context.Context) bool,
	queued func(string) int,
	workEntry func(string, string) (work proto.WorkState, hasInteraction, hasWake, ok bool),
) *proto.Session {
	row, _ := ProbeSessionStop(ctx, machine, id, call, fresh, epoch)
	if row == nil || !loadWork(ctx) || queued(id) > 0 {
		return nil
	}
	if w, hasInteraction, hasWake, ok := workEntry(machine, id); ok {
		if hasInteraction || hasWake {
			return nil
		}
		row.Work = &w
	}
	if !ProvenStoppedRow(*row) {
		return nil
	}
	return row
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

// AgyCompanionIDRe is the Antigravity companion row id agy-<conversation-uuid> shape the node's
// agyConversationID recognizes. For this id the node's plain "invalid session id" stop answer is not
// proof the conversation is gone: a live pane normally carries it only as an alias, and when two panes
// report one conversation the node leaves that alias off both rows. Pane/worker-derived agy ids (the
// form a task links, e.g. the short agy-<8hex> worker id) are instead checked by the node's agyPaneRow,
// so the same text is an id-specific "no such live pane" answer for them.
var AgyCompanionIDRe = lazyre.New(`^agy-[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Only session.stop can give a legacy, pane-specific absence answer.
func StopErrSaysSessionGone(err error, sessionID string) bool {
	return StopConfirmsGone(err, sessionID, LegacyAgyPaneID)
}

// LegacyAgyPaneID reports whether id is an Antigravity pane/worker-derived row id: agy-prefixed but not
// the companion agy-<conversation-uuid> shape. Only this form may use the node's legacy empty-code
// invalid-id text as an authoritative gone signal.
func LegacyAgyPaneID(id string) bool {
	return strings.HasPrefix(id, "agy-") && !AgyCompanionIDRe.MatchString(id)
}

// StopConfirmsGone applies only to session.stop. A pre-code node can prove
// absence by naming the exact legacy pane it refused. The same wording for a
// companion id is ambiguous because several panes can share the conversation.
func StopConfirmsGone(err error, id string, legacyPane func(string) bool) bool {
	var re *rpc.Error
	return errors.As(err, &re) && (re.Code == proto.CodeNotFound ||
		re.Code == "" && re.Message == fmt.Sprintf("invalid session id %q", id) && legacyPane(id))
}

// RuntimeCanInterruptOnly reports whether c is a non-terminal runtime session without session.close
// whose execution is controlled by session.interrupt.
func RuntimeCanInterruptOnly(c proto.Session) bool {
	return c.SourceKind == proto.SourceRuntime &&
		!c.Assistant &&
		c.PaneID == "" &&
		c.Capabilities != nil &&
		!c.Capabilities.Terminal &&
		(c.Capabilities.Close == nil || !*c.Capabilities.Close) &&
		c.Capabilities.Interrupt
}

// IsNoTerminalStopError reports whether err is a node refusal indicating the session has no terminal.
func IsNoTerminalStopError(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == "no_terminal"
}

// StopContinuedAgent stops one active predecessor Agent during a handoff or Turn-1 failover.
// Terminal-backed sessions use session.stop; non-terminal runtimes use session.close or session.interrupt.
func StopContinuedAgent(
	ctx context.Context,
	machineID, agentSessionID string,
	sess proto.Session,
	listed bool,
	listErr error,
	stopMethod, closeMethod string,
	canClose func(proto.Session) bool,
	call func(context.Context, string, string, any, any) error,
) error {
	targetID := agentSessionID
	if listed && sess.SessionID != "" && (sess.PaneID != "" || canClose(sess) || RuntimeCanInterruptOnly(sess)) {
		targetID = sess.SessionID
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	switch {
	case listErr == nil && canClose(sess):
		return call(cctx, machineID, closeMethod, map[string]any{"session_id": targetID}, nil)
	case listed && RuntimeCanInterruptOnly(sess):
		if !RuntimeSessionBusy(sess) {
			return nil
		}
		return call(cctx, machineID, "session.interrupt", map[string]any{"session_id": targetID}, nil)
	default:
		err := call(cctx, machineID, stopMethod, map[string]any{"session_id": targetID}, nil)
		canFallbackClose := listErr == nil &&
			!sess.Assistant &&
			sess.PaneID == "" &&
			!(listed && UncontrollableIdleSession(sess)) &&
			(sess.Capabilities == nil || (!sess.Capabilities.Terminal && (sess.Capabilities.Close == nil || *sess.Capabilities.Close)))
		if canFallbackClose && IsNoTerminalStopError(err) {
			return call(cctx, machineID, closeMethod, map[string]any{"session_id": targetID}, nil)
		}
		return err
	}
}

// IsTimedOutCodexHistoryRow reports whether liveRow is a finished, view-only Codex history row
// that can settle a timed-out predecessor without process control.
func IsTimedOutCodexHistoryRow(liveRow proto.Session) bool {
	return liveRow.SourceKind == "codex_history" && !liveRow.Assistant && !liveRow.IsSubagent &&
		(liveRow.Status == proto.StatusDone || liveRow.Status == proto.StatusIdle) &&
		!RuntimeSessionBusy(liveRow) && liveRow.PendingInteractions == 0 && liveRow.Loop == nil &&
		liveRow.PaneID == "" && liveRow.Capabilities != nil && liveRow.Capabilities.Read &&
		!liveRow.Capabilities.Send && !liveRow.Capabilities.Terminal && !liveRow.Capabilities.Interrupt &&
		(liveRow.Capabilities.Close == nil || !*liveRow.Capabilities.Close)
}

// AdoptTaskStartSessionUntil polls adopt until until (or adoptWait), doing one final fresh lookup
// when until is nonzero so a late session creation is adopted instead of duplicated.
func AdoptTaskStartSessionUntil(
	ctx context.Context,
	hasSnapshotOrExpect bool,
	adoptWait, adoptPoll, finalTimeout time.Duration,
	until time.Time,
	adopt func(context.Context) (proto.Session, bool),
) (proto.Session, bool) {
	if !hasSnapshotOrExpect && until.IsZero() {
		return proto.Session{}, false
	}
	wait := max(adoptWait, time.Until(until))
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
	defer cancel()
	for {
		if sess, ok := adopt(actx); ok {
			return sess, true
		}
		if actx.Err() == nil {
			select {
			case <-time.After(adoptPoll):
				continue
			case <-actx.Done():
			}
		}
		if until.IsZero() {
			return proto.Session{}, false
		}
		fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), finalTimeout)
		defer fcancel()
		return adopt(fctx)
	}
}

// ProbeDirectoryStatus stats dir on machine and returns "" if it is an existing directory,
// "directory_missing" when confirmed missing or a file, "node_rpc_timeout" on deadline/cancel,
// or "directory_unknown" otherwise.
func ProbeDirectoryStatus(
	ctx context.Context,
	machine, dir string,
	call func(context.Context, string, string, any, any) error,
) (string, error) {
	var res struct {
		Stats []struct {
			Path             string `json:"path"`
			Kind             string `json:"kind"`
			MissingConfirmed bool   `json:"missing_confirmed"`
		} `json:"stats"`
	}
	if err := call(ctx, machine, "fs.stat", map[string]any{"paths": []string{dir}}, &res); err != nil {
		return "", err
	}
	if len(res.Stats) == 1 && res.Stats[0].Path == dir {
		stat := res.Stats[0]
		switch {
		case stat.Kind == "dir":
			return "", nil
		case stat.Kind == "file", stat.Kind == "missing" && stat.MissingConfirmed:
			return "directory_missing", nil
		}
	}
	return "directory_unknown", nil
}

// DirectoryProbeStatus maps a directory probe result and error to a placement diagnostic key.
func DirectoryProbeStatus(status string, err error) string {
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return "node_rpc_timeout"
		}
		return "directory_unknown"
	}
	return status
}

// ContinuedStopState is a point-in-time snapshot of one predecessor session read before and
// after an execution-state stop probe during a continuation handoff.
type ContinuedStopState struct {
	session   proto.Session
	hasSess   bool
	liveRow   proto.Session
	isStopped bool
	listed    bool
	queued    int
	listErr   error
}

// ReadContinuedStopState builds a ContinuedStopState snapshot from the caller's live session,
// presence-list, and queue readers, including any queued work on a live alias row.
func ReadContinuedStopState(
	ctx context.Context,
	machineID, sessionID string,
	decorated func(string, string) (proto.Session, bool),
	session func(context.Context, string, string) (proto.Session, bool),
	presence func(context.Context) (proto.Session, bool, bool, error),
	queuedFor func(string) int,
) ContinuedStopState {
	var st ContinuedStopState
	if decorated != nil {
		if r, ok := decorated(machineID, sessionID); ok {
			st.session, st.hasSess = r, true
		}
	}
	if !st.hasSess && session != nil {
		if r, ok := session(ctx, machineID, sessionID); ok {
			st.session, st.hasSess = r, true
		}
	}
	st.liveRow, st.isStopped, st.listed, st.listErr = presence(ctx)
	if queuedFor != nil {
		st.queued = queuedFor(sessionID)
		if st.listed && st.liveRow.SessionID != "" && st.liveRow.SessionID != sessionID {
			st.queued += queuedFor(st.liveRow.SessionID)
		}
	}
	return st
}

func sessionCleanForStopProof(sess proto.Session, queued int, unresolvedApproval func(proto.Session) bool) bool {
	return queued == 0 &&
		!RuntimeSessionBusy(sess) &&
		!SessionPendingWorkVeto(sess) &&
		!SessionSettleVeto(sess, time.Time{}) &&
		!sess.BackgroundWaiting &&
		!sess.AwaitsReply &&
		!unresolvedApproval(sess) &&
		sess.Loop == nil
}

// StopContinuedTaskAgent checks and stops one active predecessor agent on todoID during a
// continuation handoff. It returns an error when the agent's state is unknown, blocked by an
// unresolved approval, or refused by the node while still live.
func StopContinuedTaskAgent(
	ctx context.Context,
	todoID, machineID, sessionID string,
	isCompanion, timedOut, cancelled bool,
	readState func(context.Context) ContinuedStopState,
	unresolvedApproval func(proto.Session) bool,
	unresolvedErr func() error,
	stateUnknownErr func(error) error,
	call func(context.Context, string, string, any, any) error,
	fresh func(string) bool,
	epoch func(string) (uint64, time.Time),
	probeMissing func(context.Context) bool,
	endCards func(),
	stopAgent func(proto.Session, bool, error) error,
	stopErrGone func(error) bool,
	logf func(string, ...any),
) error {
	var initGen uint64
	var initConn time.Time
	if epoch != nil {
		initGen, initConn = epoch(machineID)
	}
	st := readState(ctx)
	if st.listErr != nil {
		return stateUnknownErr(st.listErr)
	}
	normalize := func(s ContinuedStopState) proto.Session {
		if s.hasSess {
			return s.session
		}
		if s.listed {
			return s.liveRow
		}
		return proto.Session{MachineID: machineID, SessionID: sessionID}
	}
	sess := normalize(st)
	liveRow, isStopped, listed, listErr := st.liveRow, st.isStopped, st.listed, st.listErr
	if unresolvedApproval(sess) || (listed && unresolvedApproval(liveRow)) {
		return unresolvedErr()
	}
	if timedOut && listed && IsTimedOutCodexHistoryRow(liveRow) {
		isStopped = true
	}
	liveListed := listed && !isStopped
	confirmedMissing := false
	skipUnlistedSettle := false
	if !isStopped && !listed {
		canProbeStopped := cancelled && !isCompanion &&
			sessionCleanForStopProof(sess, st.queued, unresolvedApproval)
		if canProbeStopped && fresh != nil && epoch != nil {
			probeGen, probeConn := epoch(machineID)
			if probeGen == initGen && probeConn.Equal(initConn) {
				if _, confirmed := ProbeSessionStop(ctx, machineID, sessionID, call, fresh, epoch); confirmed {
					// ObserveIdle only covers the probe RPC itself. Re-verify publication epoch,
					// freshness, latest session list (including aliases), queue, pending work, and
					// approvals on the current connection before ending cards or releasing.
					afterGen, afterConn := epoch(machineID)
					if !fresh(machineID) {
						return stateUnknownErr(nil)
					}
					re := readState(ctx)
					if re.listErr != nil {
						return stateUnknownErr(re.listErr)
					}
					reSess := normalize(re)
					if unresolvedApproval(reSess) || (re.listed && unresolvedApproval(re.liveRow)) {
						return unresolvedErr()
					}
					finalGen, finalConn := epoch(machineID)
					if !fresh(machineID) {
						return stateUnknownErr(nil)
					}
					sameEpoch := afterGen == probeGen && afterConn.Equal(probeConn) &&
						finalGen == probeGen && finalConn.Equal(probeConn)
					reLive := re.listed && !re.isStopped
					reClean := sessionCleanForStopProof(reSess, re.queued, unresolvedApproval) &&
						(!re.listed || sessionCleanForStopProof(re.liveRow, re.queued, unresolvedApproval))
					if sameEpoch && !reLive && reClean {
						endCards()
						isStopped = true
					} else {
						sess = reSess
						liveRow, listed, listErr = re.liveRow, re.listed, re.listErr
						liveListed = reLive || (re.listed && !reClean)
						skipUnlistedSettle = true
					}
				}
			}
		}
		if !isStopped && !listed && !skipUnlistedSettle {
			var info struct {
				SessionID string          `json:"session_id"`
				StopCause proto.StopCause `json:"stop_cause"`
			}
			cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := call(cctx, machineID, "session.info", map[string]any{"session_id": sessionID}, &info)
			cancel()
			confirmedMissing = SessionConfirmedMissing(err)
			timeoutStopped := err == nil && info.SessionID == sessionID && info.StopCause == proto.StopTimeout &&
				timedOut && !RuntimeSessionBusy(sess) && !unresolvedApproval(sess) && sess.Loop == nil
			if confirmedMissing || timeoutStopped {
				endCards()
				isStopped = true
			} else if !probeMissing(ctx) {
				return stateUnknownErr(nil)
			}
		}
	}
	if (!isStopped || isCompanion) && !confirmedMissing {
		target := sess
		if listed {
			target = liveRow
		}
		err := stopAgent(target, listed, listErr)
		switch {
		case err == nil:
			endCards()
		case listed && IsNoTerminalStopError(err) && UncontrollableIdleSession(target):
			logf("continues: agent %s/%s on to-do %s is read-only, has no terminal or launcher control, and is idle; treating it as stopped and releasing its link",
				machineID, sessionID, todoID)
			endCards()
		case liveListed || !stopErrGone(err):
			return fmt.Errorf("continues: cannot stop agent %s/%s on to-do %s: %w", machineID, sessionID, todoID, err)
		default:
			logf("continues: agent %s/%s on to-do %s is no longer on its computer; letting its stale link go: %v",
				machineID, sessionID, todoID, err)
			endCards()
		}
	}
	return nil
}
