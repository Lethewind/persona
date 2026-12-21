package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Unified stop / close / force_close for dispatched agents. Custody ancestors, the space lead, and main execute all
// three without a phone card; callers outside the target's custody chain confirm force_close, and close unless
// custodyReleaseClose lets them through, on the phone with a notice that they did not dispatch the Agent.
// a2a_cancel, agent_interrupt, and agent_archive translate into custodyRelease at their entry points.

type custodyReleaseRequest struct {
	CallerMachine, CallerSession, Tool, Who, A2ATaskID string
	Target                                             Device
	Session                                            proto.Session
	Mode                                               custody.Release
	Args                                               json.RawMessage
	SystemAuto                                         bool
	Refused                                            taskCloseRefused
}

type custodyReleaseResult struct {
	DeclinedText, RetirementToken          string
	Active, BlockedRejected, Over, Settled bool
	CloseResult                            agentArchiveCloseResult
	ArchiveChangedAt, ArchiveExpectGen     time.Time
	ArchiveVetoed                          bool
}

func (s *Service) custodyRelease(ctx context.Context, req custodyReleaseRequest) (custodyReleaseResult, error) {
	am, c := req.Target, req.Session
	authorized := req.SystemAuto || s.custodyAuthorize(ctx, req.CallerMachine, req.CallerSession, am.ID, c.SessionID, runSpace(c), custody.ReleaseAction(req.Mode)).Allows()
	switch req.Mode {
	case custody.ReleaseStop():
		return s.custodyReleaseStop(ctx, req, authorized)
	case custody.ReleaseClose():
		return s.custodyReleaseClose(ctx, req, authorized)
	case custody.ReleaseForceClose():
		return s.custodyReleaseForceClose(ctx, req, authorized)
	default:
		return custodyReleaseResult{}, fmt.Errorf("unknown release mode")
	}
}

// custodyReleaseStop stops the target's active turn while keeping the session open.
func (s *Service) custodyReleaseStop(ctx context.Context, req custodyReleaseRequest, authorized bool) (custodyReleaseResult, error) {
	am, c := req.Target, req.Session
	if !authorized {
		summary := i18n.T(s.lang(ctx), "assistant-tasks.interrupt_summary", i18n.Args{"agent": agentLabel(c), "machine": am.Name})
		ok, outcome, err := s.confirmOutbound(ctx, req.CallerMachine, req.CallerSession, firstNonEmpty(req.Tool, "agent_interrupt"), "", summary, req.Args)
		if err != nil {
			return custodyReleaseResult{}, err
		}
		if !ok {
			return custodyReleaseResult{DeclinedText: outboundNotDone(outcome, "The user declined on the phone: the agent goes on as it was.", "the agent goes on as it was")}, nil
		}
		if c, err = agentNow(ctx, s.sessions, am, c); err != nil {
			return custodyReleaseResult{}, err
		}
	}
	working, blocked := c.Status == proto.StatusWorking, c.Status == proto.StatusBlocked || c.PendingInteractions > 0
	over := (c.Status == proto.StatusIdle || c.Status == proto.StatusDone) && backgroundRunning(c)
	if !working && !blocked && c.Status != proto.StatusUnknown {
		return custodyReleaseResult{Over: over}, nil
	}
	res := custodyReleaseResult{Active: true}
	if blocked {
		res.BlockedRejected = idleclose.CancelPendingConfirmations(s.pendingInteractions(), func(mid string) bool { return s.sameMachine(mid, am.ID) }, c.SessionID, s.resolve, func(id string, err error) {
			if !errors.Is(err, errNotPending) {
				s.logf("custody stop %s: reject pending card %s: %v", short(c.SessionID), id, err)
			}
		})
	}
	var callRes struct {
		Settled    bool `json:"settled"`
		NotRunning bool `json:"not_running"` // node saw no turn running and pressed nothing (#10827)
	}
	err := s.call(ctx, am.ID, "session.interrupt", map[string]any{"session_id": c.SessionID}, &callRes)
	var re *rpc.Error
	res.Over = errors.As(err, &re) && re.Code == proto.CodeTurnOverBackground
	if err != nil && !res.Over {
		if !res.BlockedRejected {
			return custodyReleaseResult{}, fmt.Errorf("stop: %w", err)
		}
		res.Settled = true
	} else if !res.Over {
		if callRes.NotRunning && !res.BlockedRejected {
			res.Active = false
		} else {
			res.Settled = callRes.Settled || res.BlockedRejected || s.interruptLanded(ctx, am.ID, c.SessionID)
		}
	}
	s.logf("custody release stop %s on %s (from %s, tool=%s)", short(c.SessionID), am.ID, short(req.CallerSession), req.Tool)
	if !res.Over && req.CallerSession != "" {
		s.dismissAgentSendReplyTarget(req.CallerSession, SessionRef{MachineID: am.ID, SessionID: c.SessionID}, time.Now())
	}
	return res, nil
}

func (s *Service) persistRetiredArchive(ctx context.Context, machineID string, c proto.Session, label string, changedAt time.Time) (time.Time, error) {
	c.MachineID = machineID
	if changedAt.IsZero() {
		var aerr error
		changedAt, aerr = s.noteAgentArchiveAt(ctx, c, true)
		if aerr != nil {
			s.logf("%s %s/%s: archive: %v", label, machineID, short(c.SessionID), aerr)
			return time.Time{}, aerr
		}
	}
	c.ArchiveChangedAt = archiveread.ChangedAt(changedAt)
	pm, cerr := s.noteAgentArchiveClosed(ctx, c, time.Now().UTC(), false)
	if cerr != nil {
		s.logf("%s %s/%s: archive close reason: %v", label, machineID, short(c.SessionID), cerr)
		s.publishList(machineID)
		return changedAt, cerr
	}
	if pm != 0 {
		s.publishListAtArchiveMark(machineID, pm)
	}
	return changedAt, nil
}

func (s *Service) persistSystemAutoArchive(ctx context.Context, machineID string, c proto.Session, tool string, changedAt time.Time) (time.Time, error) {
	actx := withArchiveSource(ctx, &proto.ArchiveSource{Kind: proto.ArchiveSourceAutoClosed, Action: proto.ArchiveActionAutoClosed, Tool: firstNonEmpty(tool, "auto_close")})
	return s.persistRetiredArchive(actx, machineID, c, "auto-closed agent", changedAt)
}

// custodyReleaseClose archives and closes an idle agent on its computer. Callers on the target's custody chain (or
// system auto-close) proceed without a card; so does a trustedInternalCaller outside it, for an agent in no Space
// on a confirmed computer, after an undoable history record. Any other caller confirms on the phone ("not yours").
func (s *Service) custodyReleaseClose(ctx context.Context, req custodyReleaseRequest, authorized bool) (custodyReleaseResult, error) {
	am, c := req.Target, req.Session
	who := fmt.Sprintf("%s on %s (session %s)", agentLabel(c), am.Name, c.SessionID)
	if archiveread.CloseBusy(c) {
		return custodyReleaseResult{}, archiveToolError(who, archiveBusyRefusal(c, true))
	}
	if req.SystemAuto {
		refused := req.Refused
		if refused == nil {
			refused = taskCloseRefused{}
		}
		expectGen, gerr := s.agentArchiveChangedAt(ctx, am.ID, archiveread.SessionIDOf(c))
		if gerr != nil {
			return custodyReleaseResult{CloseResult: agentArchiveCloseResult{Outcome: archiveCloseRefused}}, nil
		}
		var retireToken string
		rctx, rcancel := s.retirementContext(ctx, am.ID, idleclose.SessionIDs(c)...)
		if (runtimeCanClose(c) && !idleclose.RuntimeCanAutoRetire(c)) || !s.retireAgent(rctx, refused, firstNonEmpty(req.Who, "custody"), am.ID, c, time.Now(), &retireToken) {
			rcancel()
			return custodyReleaseResult{CloseResult: agentArchiveCloseResult{Outcome: archiveCloseRefused}}, nil
		}
		postCtx, postCancel := s.retirementContext(ctx, am.ID, idleclose.SessionIDs(c)...)
		rctxErr := rctx.Err()
		rcancel()
		defer postCancel()
		res := custodyReleaseResult{CloseResult: agentArchiveCloseResult{Closed: true, Outcome: archiveCloseClosed, Session: archiveread.SessionIDOf(c)}, ArchiveExpectGen: expectGen, RetirementToken: retireToken}
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		vetoed := idleclose.WatchVetoed(ctx.Err(), rctxErr) || idleclose.WatchVetoed(ctx.Err(), postCtx.Err()) ||
			s.sessionTodoProtection(am.ID, c).HasActiveOrUnknownTask() ||
			idleclose.AnySessionID(c, func(sid string) bool { return s.sessionActivityReason(postCtx, am.ID, sid, time.Now()) != "" })
		if !vetoed && req.A2ATaskID != "" {
			if st, serr := s.a2aStore(); serr != nil || st == nil {
				return res, cmp.Or(serr, errors.New("a2a store unavailable"))
			} else if t, terr := decodeA2A(st.A2AGet(postCtx, req.A2ATaskID)); terr != nil {
				if !idleclose.WatchVetoed(ctx.Err(), postCtx.Err()) {
					return res, terr
				}
				vetoed = true
			} else if t == nil || !relaypriority.A2ATerminal(t.State) {
				vetoed = true
			}
		}
		if vetoed {
			res.ArchiveVetoed = true
			return res, nil
		}
		changedAt, aerr := s.persistSystemAutoArchive(idleclose.WithAutoArchiveGuard(postCtx, expectGen, retireToken), am.ID, c, firstNonEmpty(req.Tool, "auto_close"), time.Time{})
		res.ArchiveChangedAt, res.ArchiveVetoed = changedAt, idleclose.ArchiveWriteVetoed(aerr, ctx.Err(), postCtx.Err(), changedAt)
		if res.ArchiveVetoed {
			return res, nil
		}
		return res, aerr
	}
	fleetAuto := false
	if !authorized {
		if s.trustedInternalCaller(ctx, req.CallerMachine, req.CallerSession) &&
			s.confirmedFleetMachine(ctx, am.ID) && runSpace(c) == "" {
			fleetAuto = true
		} else {
			declined, err := s.confirmNonChainClose(ctx, req, "assistant-tools.archive_close_not_yours_card")
			if err != nil || declined != "" {
				return custodyReleaseResult{DeclinedText: declined}, err
			}
		}
	}
	src := &proto.ArchiveSource{Kind: proto.ArchiveSourceAssistant, Action: proto.ArchiveActionArchiveClose, Tool: firstNonEmpty(req.Tool, "agent_archive"), SessionID: proto.ArchiveSessionID(req.CallerSession)}
	cctx := withArchiveSource(ctx, src)
	var (
		closeRes agentArchiveCloseResult
		err      error
	)
	if fleetAuto {
		toolName := firstNonEmpty(req.Tool, "agent_archive")
		summary := i18n.T(s.lang(ctx), "assistant-tools.archive_close_not_yours_card", i18n.Args{"agent": agentLabel(c), "machine": am.Name})
		err = s.auditFleetAutonomy(ctx, req.CallerMachine, req.CallerSession, toolName, "agent_archive.close", "agent_archive.close", summary,
			reversibleSettingJSON(map[string]any{"machine": am.ID, "session_id": c.SessionID, "archived": c.Archived, "status": c.Status}),
			reversibleSettingJSON(map[string]any{"machine": am.ID, "session_id": c.SessionID, "archived": true, "closed": true}),
			"agent_unarchive", reversibleSettingJSON(map[string]any{"machine": am.ID, "session_id": c.SessionID}),
			proto.DecisionDirection, func(saveCtx context.Context) error {
				var closeErr error
				closeRes, closeErr = s.archiveAndCloseAgentSession(withArchiveSource(saveCtx, src), am.ID, c.SessionID)
				return closeErr
			})
	} else {
		closeRes, err = s.archiveAndCloseAgentSession(cctx, am.ID, c.SessionID)
	}
	if err != nil {
		return custodyReleaseResult{}, archiveToolError(who, err)
	}
	if req.CallerSession != "" {
		s.dismissAgentSendReplyTarget(req.CallerSession, SessionRef{MachineID: am.ID, SessionID: c.SessionID}, time.Now())
	}
	s.logf("custody release close %s on %s (from %s, tool=%s): %s", short(c.SessionID), am.ID, short(req.CallerSession), req.Tool, closeRes.Outcome)
	return custodyReleaseResult{CloseResult: closeRes}, nil
}

// custodyReleaseForceClose force-closes a confirmation-blocked agent and rejects its pending confirmations. Callers on
// the target's custody chain proceed without a card; callers outside the chain confirm on the phone with a notice that
// this is not an Agent they dispatched.
func (s *Service) custodyReleaseForceClose(ctx context.Context, req custodyReleaseRequest, authorized bool) (custodyReleaseResult, error) {
	am, c := req.Target, req.Session
	// Precheck busy / ordinary-question refusals before asking any confirmation card.
	if _, _, err := s.forceArchivePrecheck(ctx, am.ID, c.SessionID); err != nil {
		return custodyReleaseResult{}, err
	}
	if !authorized {
		declined, err := s.confirmNonChainClose(ctx, req, "assistant-tools.archive_force_close_not_yours_card")
		if err != nil || declined != "" {
			return custodyReleaseResult{DeclinedText: declined}, err
		}
	}
	fctx := withArchiveSource(ctx, &proto.ArchiveSource{
		Kind:      proto.ArchiveSourceAssistant,
		Action:    proto.ArchiveActionForceArchive,
		Tool:      firstNonEmpty(req.Tool, "agent_archive"),
		SessionID: proto.ArchiveSessionID(req.CallerSession),
	})
	if err := s.forceArchiveConfirmation(fctx, am.ID, c.SessionID); err != nil {
		return custodyReleaseResult{}, err
	}
	if req.CallerSession != "" {
		s.dismissAgentSendReplyTarget(req.CallerSession, SessionRef{MachineID: am.ID, SessionID: c.SessionID}, time.Now())
	}
	s.logf("custody release force_close %s on %s (from %s, tool=%s)", short(c.SessionID), am.ID, short(req.CallerSession), req.Tool)
	return custodyReleaseResult{}, nil
}

func (s *Service) confirmNonChainClose(ctx context.Context, req custodyReleaseRequest, summaryKey string) (string, error) {
	am, c := req.Target, req.Session
	cwd := ""
	if conv, ok := s.session(ctx, req.CallerMachine, req.CallerSession); ok {
		cwd = conv.Cwd
	}
	ix := idleclose.NonChainCloseInteraction("ix_"+randomHex(6), req.CallerMachine, req.CallerSession,
		firstNonEmpty(req.Tool, "agent_archive"), i18n.T(s.lang(ctx), summaryKey, i18n.Args{"agent": agentLabel(c), "machine": am.Name}),
		req.Args, cwd, time.Now().UTC())
	r, err := s.ask(ctx, ix)
	if errors.Is(err, errUserSpoke) {
		return "The user wrote in the conversation instead of confirming: nothing changed (not archived, not closed).", nil
	}
	if err != nil {
		return "", err
	}
	if r.Allow == nil || !*r.Allow {
		return outboundNotDone(r.Outcome(), "The user declined on the phone: nothing changed (not archived, not closed).",
			"nothing changed (not archived, not closed)"), nil
	}
	return "", nil
}

// closeDoneA2ASubagents automatically closes terminal A2A-launched subagents that have no to-do once they have stayed
// idle for taskCloseIdle (reusing the same idle duration as completed to-do agents).
func (s *Service) closeDoneA2ASubagents(ctx context.Context, refused taskCloseRefused, seen doneSeen) {
	if err := s.ensureTodosLoaded(ctx); err != nil || !s.todosLoaded() {
		return
	}
	st, err := s.a2aStore()
	if err != nil || st == nil {
		return
	}
	type candidate struct{ machine, session, taskID string }
	var cands []candidate
	s.fleet.subagentsMu.RLock()
	for key, link := range s.fleet.subagents {
		if link.A2ATaskID != "" {
			cands = append(cands, candidate{machine: key[0], session: key[1], taskID: link.A2ATaskID})
		}
	}
	s.fleet.subagentsMu.RUnlock()
	if len(cands) == 0 {
		clear(seen)
		return
	}
	now, reachable, lists, active := time.Now(), s.reachableDeviceMap(ctx), map[string]map[string]proto.Session{}, make(map[[2]string]bool, len(cands))
	type a2aRow struct {
		cand   candidate
		key    [2]string
		dev    Device
		c      proto.Session
		doneAt time.Time
		w      doneSeenAgent
	}
	var ready []a2aRow
	for _, cand := range cands {
		key := [2]string{cand.machine, cand.session}
		_, hasTodo := s.taskOf(ctx, cand.machine, cand.session)
		openTask, _, _ := s.openTaskOf(key)
		if hasTodo || openTask {
			seen.clearPending(key)
			continue
		}
		t, err := decodeA2A(st.A2AGet(ctx, cand.taskID))
		if err != nil {
			if seen[key].archivePending {
				active[key] = true
			}
			continue
		}
		if t == nil || !relaypriority.A2ATerminal(t.State) {
			seen.clearPending(key)
			continue
		}
		if prev := seen[key]; prev.archivePending {
			active[key] = true
			actx := ctx
			var rcancel func()
			if prev.archiveChangedAt.IsZero() {
				if _, okReach := reachable[cand.machine]; !okReach {
					continue
				}
				var snap []proto.Session
				if s.fleetOn() && cand.machine != DeviceAll {
					var known, complete bool
					if snap, known, complete = nodeSessionsSnapshot(s, cand.machine, nil, false); !known || !complete {
						continue
					}
				} else if got, _, complete, serr := s.sessionsMutedWithCompleteness(ctx, cand.machine); serr != nil || !complete {
					continue
				} else {
					snap = got
				}
				rctx, cancel := s.retirementContext(ctx, cand.machine, idleclose.SessionIDs(prev.archiveRow)...)
				rcancel = cancel
				if rctx.Err() != nil || idleclose.AnySessionLive(snap, prev.archiveRow) || s.sessionTodoProtection(cand.machine, prev.archiveRow).HasActiveOrUnknownTask() ||
					idleclose.AnySessionID(prev.archiveRow, func(sid string) bool { return s.sessionActivityReason(rctx, cand.machine, sid, now) != "" }) {
					rcancel()
					seen.clearPending(key)
					continue
				}
				actx = idleclose.WithAutoArchiveGuard(rctx, prev.archiveExpectGen, prev.archiveRetireToken)
			}
			changedAt, aerr := s.persistSystemAutoArchive(actx, cand.machine, prev.archiveRow, "auto_close", prev.archiveChangedAt)
			actxErr := actx.Err()
			if rcancel != nil {
				rcancel()
			}
			prev.archiveChangedAt = changedAt
			if aerr == nil || idleclose.ArchiveWriteVetoed(aerr, ctx.Err(), actxErr, changedAt) {
				delete(refused, [2]string{cand.machine, prev.archiveRow.SessionID})
				delete(refused, key)
				prev.archivePending, prev.archiveExpectGen, prev.archiveRetireToken, prev.archiveRow = false, time.Time{}, "", proto.Session{}
			}
			seen[key] = prev
			continue
		}
		doneAt := t.Created
		if n := len(t.Events); n > 0 && !t.Events[n-1].At.IsZero() {
			doneAt = t.Events[n-1].At
		}
		dev, ok := reachable[cand.machine]
		if doneAt.IsZero() {
			continue
		}
		active[key] = true
		if !ok {
			continue
		}
		c, ok := s.doneTaskAgentRow(ctx, lists, doneTaskAgent{todo: cand.taskID, machine: cand.machine, session: cand.session, doneAt: doneAt})
		if !ok {
			continue
		}
		ready = append(ready, a2aRow{cand: cand, key: key, dev: dev, c: c, doneAt: doneAt, w: seen.see(key, doneAt, c, now, false)})
	}
	for _, item := range ready {
		cand, key, dev, c, doneAt, w := item.cand, item.key, item.dev, item.c, item.doneAt, item.w
		if seen.resumedFor(cand.machine, c, w) || !idleclose.RetirableAfter(c, seen.sinceFor(cand.machine, c, doneAt, ""), now, taskCloseIdle) ||
			s.autoRetireBlocked(ctx, refused, cand.machine, c, now, "") {
			continue
		}
		refKey := [2]string{cand.machine, c.SessionID}
		relRes, err := s.custodyRelease(ctx, custodyReleaseRequest{
			Target: dev, Session: c, Mode: custody.ReleaseClose(), Tool: "auto_close", SystemAuto: true, Who: "a2a " + cand.taskID, A2ATaskID: cand.taskID, Refused: refused,
		})
		if err != nil {
			if relRes.CloseResult.Closed {
				w.stopped, w.running, w.lastStop = true, time.Time{}, now
				if !relRes.ArchiveVetoed {
					w.archivePending, w.archiveChangedAt, w.archiveExpectGen, w.archiveRetireToken, w.archiveRow = true, relRes.ArchiveChangedAt, relRes.ArchiveExpectGen, relRes.RetirementToken, c
				}
				seen[key] = w
			} else {
				s.noteTaskCloseError(refused, "a2a "+cand.taskID, cand.machine, c, now, err)
			}
			continue
		}
		if !relRes.CloseResult.Closed && relRes.CloseResult.Outcome != archiveCloseNotRunning {
			if _, ok := refused[refKey]; !ok {
				refused[refKey] = taskCloseRefusal{updated: c.UpdatedAt, at: now, why: "custody_deferred"}
			}
			continue
		}
		delete(refused, refKey)
		delete(refused, key)
		w.stopped, w.running, w.lastStop = true, time.Time{}, now
		seen[key] = w
	}
	seen.prune(active)
}
