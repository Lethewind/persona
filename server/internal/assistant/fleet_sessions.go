package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/convattention"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkapply"
	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/spaceorder/spaceorderadapt"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ---- the session lists ----

// setSessions takes a node's session list: the turns it shows starting and ending (the finished push, the assistant's own business), then the list the apps get.
func (s *Service) setSessions(machine string, list []proto.Session) {
	list = s.deletionRows(context.Background(), machine, list, false)
	list = slices.DeleteFunc(list, func(row proto.Session) bool { return row.IsDeleted() })
	before, beforeConn := s.fleetPrevious(machine), s.fleetPreviousConn(machine)
	var connected time.Time
	if s.devs != nil {
		connected = s.devs.ConnectedAt(machine)
	}
	// The first list of a new connection after one with a list: a node that started again (an ssh node whose link dropped) can list a turn still running as stopped. Its transcript says whether such a stop ended the turn.
	reconnected := len(before) > 0 && !connected.Equal(beforeConn)
	var unsure []proto.Session
	var inlineUpdates []SessionRef
	var workingInlineUpdates []views.WorkingInlineUpdate
	var a2aIdleRefs []a2aRef
	fm, hasMachine := s.fleetMachine(machine)
	_, hasInlineStore := s.store().(views.InlineViewStore)
	now := time.Now()
	turnCtx := models.WithFleetTurnInventory(withRequestDeviceMemo(context.Background()))
	triage := s.triageCfg(context.Background())
	for i := range list {
		list[i].MachineID = machine
		// A node from before titles were stripped first sends a clipped injected tag as the title.
		list[i].Title = transcript.Title(list[i].Title)
	}
	for _, sess := range list {
		if sess.Compaction.Running() {
			continue // standalone maintenance has no work edge
		}
		// Any agent (herdr or headless, started by Persona or not) finishing a turn may notify the phone.
		was, key := before[sess.SessionID], machine+"/"+sess.SessionID
		s.noteUpstreamRow(machine, sess, now) // consecutive upstream 5xx / pool-exhaustion turns (fleet_upstream.go)
		s.models().ObserveFleetSessionTurn(turnCtx, machine, sess, was.CapacityTurn, triage, now)
		s.availability().AvailSeen(machine, &sess, was.Status, was.LastText, now) // the owner's wait for a reply (availability/availability.go)
		prev := was.Status
		s.projectReviewSession(s.runCtx(), sess, prev)
		wasWorking := prev == proto.StatusWorking || was.WorkingBeforeUnknown
		if sess.Assistant && sess.Status == proto.StatusWorking && (reconnected || !wasWorking) && (s.a2aInTurn.HasMatching(sess.SessionID, nil) || s.queuedFor(sess.SessionID) > 0) {
			s.signalInTurn(s.runCtx(), machine, sess.SessionID)
		}
		reconnectStop := reconnected || was.ReconnectedBeforeUnknown
		lateRecovery := models.TurnErrorTransient(sess) || models.UpstreamInvalidArgument(sess) || sess.TurnErrorKind == proto.TurnErrorUsageLimit
		if a2aIdle(sess) && (!was.A2AIdle || reconnected) {
			a2aIdleRefs = append(a2aIdleRefs, a2aRef{machine, sess.SessionID})
		}
		// The turn stopped on background work and its report woke it again within one of the node's list ticks: the stop never showed, only the woken flag turning on. It is held work all the same (#4187, #4419). By the background seen during the turn, not only in the last list: the list's background and its woken flag are not always read together.
		if wasWorking && sess.WokeByTask && !was.WokeByTask {
			s.turnsBook().HoldIfBackground(key)
		}
		switch {
		case sess.Status == proto.StatusWorking && prev != proto.StatusWorking:
			// A first list or an offline-to-working transition can be a reconnect to the same turn. Only a known stopped turn proves a new one and resets its persisted loop state.
			newTurn := prev == proto.StatusDone || prev == proto.StatusIdle || prev == proto.StatusInterrupted
			s.deliveryFollowupTurnStarted(sess.SessionID, newTurn)
			s.justMeStarted(machine, sess.SessionID, newTurn, sess.WokeByTask) // meeting_justme.go
			if prev != proto.StatusBlocked && !wasWorking {
				s.autonomyEngine().NoteExternalDataTurnListed(s.canonical(machine), sess.SessionID, newTurn) // a meeting's batch's too (autonomy/taint)
			}
			if s.meetingTurnStarted(machine, sess.SessionID, newTurn) {
				break // a meeting's batch: a side exchange, neither the turn tracker's nor a task's or the Agents' (meeting_turns.go)
			}
			s.takeTaskAnswerRetry(machine, sess.SessionID)
			s.suggestDrop(machine, sess.SessionID) // a new turn: the last one's suggestion goes, a call on its way is cancelled
			s.turnsBook().Working(key, now)
			s.replyWorked(machine, sess.SessionID) // answered: a question it asks next is a new one (agents_reply.go)
			ref, row := SessionRef{MachineID: machine, SessionID: sess.SessionID}, startRow{Rev: sess.Rev, At: sess.UpdatedAt, NativeLoop: sess.Loop != nil || was.NativeLoop, GoalTurn: sess.GoalTurn() || was.GoalTurn}
			// Every non-working -> working edge except unblocking an interactive blocked turn (StatusBlocked) or recovering from a transient Unknown blip during the same turn (wasWorking) starts a new clarification answer turn, including reaped/stopped/reopened StatusOffline sessions.
			approvalStart := prev != proto.StatusBlocked && !wasWorking
			if approvalStart {
				s.autopull.OnTurnWorking(s.autopullCanonMachine(machine), sess.SessionID, sess.WokeByTask)
			}
			s.inOrder(func() {
				if approvalStart {
					s.approvalAnswerTurnStarted(ref)
				}
				s.turnStartedObserved(context.Background(), ref, newTurn, row)
			}) // after the items that came before it
		case wasWorking && (sess.Status == proto.StatusDone || sess.Status == proto.StatusIdle || taskapp.ProvenStoppedRow(sess)) && (reconnectStop || taskapp.ProvenStoppedRow(sess)):
			unsure = append(unsure, sess) // reconnectedTurnEnd, once the list is kept
		case wasWorking && (sess.Status == proto.StatusDone || sess.Status == proto.StatusIdle):
			// After its finished push is decided against the mark; held while its background work runs.
			defer s.justMeEnded(machine, sess.SessionID, backgroundRunning(sess))
			s.clearDeliveryFollowupTurn(sess.SessionID)
			s.turnEndSeen(machine, sess, now)
			s.noteAgentSendReplyObserved(machine, sess, now)
		case (sess.Status == proto.StatusDone || sess.Status == proto.StatusIdle) &&
			(sess.Status != prev || sess.Rev != was.Rev || sess.LastText != was.LastText || !sess.UpdatedAt.Equal(was.UpdatedAt)) &&
			s.takeTaskAnswerRetry(machine, sess.SessionID):
			ref := SessionRef{MachineID: machine, SessionID: sess.SessionID}
			s.inOrder(func() { s.scheduleTaskTurnSettle(context.Background(), ref.MachineID, ref.SessionID) })
		}
		if !wasWorking && prev != "" && (sess.Status == proto.StatusDone || sess.Status == proto.StatusIdle) && !was.LateRecovery && lateRecovery {
			ref := SessionRef{MachineID: machine, SessionID: sess.SessionID}
			s.inOrder(func() { go s.workTurnEnded(context.Background(), ref.MachineID, ref.SessionID) })
		}
		// Register inline persona-view blocks when an assistant session advances without a normal turn-end settle:   - stopped -> stopped (for example an unexported runtime turn flushing final persisted item ids), or   - working -> working / stopped -> working (continuous queued turns or wakes keeping StatusWorking).
		isAsst := sess.Assistant || (hasMachine && fm.isAssistant(sess))
		if hasInlineStore && isAsst {
			if (prev == proto.StatusDone || prev == proto.StatusIdle) &&
				(sess.Status == proto.StatusDone || sess.Status == proto.StatusIdle) &&
				(sess.Rev != was.Rev || sess.LastText != was.LastText) {
				inlineUpdates = append(inlineUpdates, SessionRef{MachineID: machine, SessionID: sess.SessionID})
			} else if sess.Status == proto.StatusWorking &&
				(wasWorking || prev == proto.StatusDone || prev == proto.StatusIdle) &&
				(sess.Rev != was.Rev || sess.LastText != was.LastText || (sess.Rev == 0 && !sess.UpdatedAt.Equal(was.UpdatedAt)) || (sess.WokeByTask && !was.WokeByTask)) {
				workingInlineUpdates = append(workingInlineUpdates, views.WorkingInlineUpdate{
					Ref:          SessionRef{MachineID: machine, SessionID: sess.SessionID},
					Agy:          views.IsAntigravityInlineSession(sess.SessionID, sess),
					TurnBoundary: prev == proto.StatusDone || prev == proto.StatusIdle || (sess.WokeByTask && !was.WokeByTask),
				})
			}
		}
		if sess.Status != prev && sess.Status != proto.StatusWorking && !(wasWorking && (sess.Status == proto.StatusDone || sess.Status == proto.StatusIdle)) {
			// An interruption can stop the node without a done edge.
			if wasWorking && sess.Status == proto.StatusInterrupted {
				s.endSupervisionTurn(context.Background(), sess.SessionID, now, false)
				s.autonomyEngine().ClearExternalDataTurnOnTurnEnded(s.canonical(machine), sess.SessionID) // its turn is over (autonomy/taint)
			}
			// Stopped with no end seen (a restart, an interrupt, a card): a meeting turn there is over (meeting_turns.go).
			s.clearDeliveryFollowupTurn(sess.SessionID)
			s.meetingTurnStopped(machine, sess.SessionID, sess, prev == "")
			if sess.Status == proto.StatusInterrupted || sess.Status == proto.StatusOffline {
				s.clearAutopullQuietTurn(machine, sess.SessionID)
				s.clearAutopullReplenishTurn(machine, sess.SessionID)
			}
			if id := sess.SessionID; prev == proto.StatusWorking { // by id: a closure over sess would put every row on the heap
				s.inOrder(func() { s.availability().AvailStopped(machine, id, now) }) // its round is over (availability/availability.go)
			}
		}
		if sess.Status == proto.StatusWorking && backgroundRunning(sess) && !s.meetingTurnNow(machine, sess.SessionID) {
			s.turnsBook().SawBackground(key, now)
		}
	}
	s.availability().AvailSweep(machine, list, now) // the waits of conversations no longer listed (availability/availability.go)
	s.pruneGoneQuiet(machine)                       // the verdicts and Stops of task Agents no longer listed (silent_turns.go)
	s.pruneGoneUpstream(machine, list)
	s.autopull.PruneGoneTurns(s.autopullCanonMachine(machine), list)
	s.observeIdleSessions(machine, list, connected)
	if !connected.IsZero() {
		s.reconcileAgentSendReplyWaits(machine, list, now)
	}
	s.fleetKeep(machine, list, connected, unsure, before, reconnected)
	cfg := s.settings(context.Background())
	mainSession, mainMachine := cfg.Main, cfg.mainRouteMachine()
	for _, sess := range list {
		s.conversationAttention().Refresh(sess, mainSession, mainMachine)
	}
	if len(list) > 0 && (len(before) == 0 || reconnected) {
		go s.missingReply().Recheck(context.Background(), machine, list, s.relays.timings().maxTurn)
	}
	if len(list) > 0 && reconnected {
		s.invalidateMachineProofs(machine)
		go s.recheckReconnectedTaskTurns(machine, unsure)
	}
	for _, ref := range inlineUpdates {
		s.inOrder(func() { go s.viewsComp().RegisterInlineTurn(context.Background(), ref) })
	}
	for _, u := range workingInlineUpdates {
		s.inOrder(func() { s.viewsComp().ReconcileWorkingInlineTurn(s.runCtx(), u.Ref, u.Agy, u.TurnBoundary) })
	}
	byTask := map[string][]proto.Session{}
	var standalone []proto.Session
	for _, sess := range unsure {
		if t, ok := s.taskOf(context.Background(), machine, sess.SessionID); ok {
			byTask[t.ID] = append(byTask[t.ID], sess)
		} else {
			standalone = append(standalone, sess)
		}
	}
	for _, sess := range standalone {
		go s.reconnectedTurnEnd(machine, sess, now)
	}
	for todo, group := range byTask {
		go s.reconnectedTaskEnd(machine, todo, connected, group, now)
	}
	s.roundsSeen(list)      // whose round each conversation is on (owner_preempt.go)
	s.ownerRoundsSeen(list) // the owner-turn gates end with their rounds (relay_drain.go, #6394)
	for _, ref := range a2aIdleRefs {
		s.inOrder(func() { s.a2aRecipientIdle(context.Background(), ref) })
	}
	s.sessionsChanged(machine)
	s.searchIndex().Wake() // the chat search index reads what changed (searchindex)
	s.historyWake()
	// Messages from other conversations, for those no longer running; the todos' links and herdr marks (newest list only).
	s.fleet.q.lists.Put(machine, DeviceSessions{MachineID: machine, Sessions: list, Connected: connected}, s.inOrder, func(d DeviceSessions) { s.SessionsChanged(context.Background(), d) })
}

// turnEndSeen is what a working → stopped edge of sess starts: its finished push, the next message's suggestion and the turn's end for the conversations and tasks (TurnEnded). The caller ends a "just me" mark after it (justMeEnded).
func (s *Service) turnEndSeen(machine string, sess proto.Session, now time.Time) {
	b := &s.relays
	b.mu.Lock()
	if len(b.st.Queue[sess.SessionID]) != 0 {
		b.drainTurns.Settling(sess.SessionID, b.clock(), relayRetryGap)
	}
	b.mu.Unlock()
	ref := SessionRef{MachineID: machine, SessionID: sess.SessionID}
	s.autonomyEngine().ClearExternalDataTurnOnTurnEnded(s.canonical(ref.MachineID), ref.SessionID)
	if s.meetingTurnEnded(machine, sess.SessionID) { // no finished push, and the other turns' stay as they were
		s.inOrder(func() { go s.turnEnded(context.Background(), ref, true) })
		return
	}
	ctx := context.Background()
	background := backgroundRunning(sess)
	s.autopull.OnTurnEndSeen(s.autopullCanonMachine(machine), sess.SessionID, background)
	end := s.endSupervisionTurn(ctx, sess.SessionID, now, background || limitTakenUp(sess, now))
	s.notifyFinished(machine, sess.SessionID, s.turnsBook().Ended(machine+"/"+sess.SessionID, now, background), end)
	s.suggestTurnEnded(machine, sess) // the next message, when nothing else suggests it (suggest_next.go)
	// A new assistant conversation is named after its first turn; a task from one may be done. After the items of the turn (a channel's answer is read from them). Advance approval clarification turn state synchronously inside inOrder so a delayed TurnEnded goroutine (for example blocked in A2AReady) cannot race out of order against a subsequent turn-start.
	endCtx := context.WithValue(context.WithValue(ctx, supervisionEndKey{}, end), approvalEndHandledKey{}, true)
	s.inOrder(func() {
		tells := s.approvalAnswerTurnEndedSync(ref)
		go func() {
			for _, ix := range tells {
				s.show(ix)
			}
			s.TurnEnded(endCtx, ref)
		}()
	})
}

// reconnectedTurnEnd is sess's stop in the first list of its node's new connection, taken as the end of its turn only once its transcript shows that turn closed (turnEndOf): a node that started again may not know yet that a turn still runs. Not closed or not read: no end. The next working → stopped edge is its end then, or the supervision sweep takes up one that ended unheard (task_turns.go).
func (s *Service) reconnectedTurnEnd(machine string, sess proto.Session, observedAt time.Time) {
	ctx := context.Background()
	gen, conn := s.machineProofEpoch(machine)
	items, read := s.lastTurnItems(ctx, machine, sess.SessionID)
	_, closed := turnEndForSession(sess, items)
	if !read || !closed || taskapp.TurnEndInterrupted(items) {
		s.logf("agent %s/%s listed stopped as its node connected again, with no turn end in its transcript: not taken as one", machine, short(sess.SessionID))
		return
	}
	if taskapp.ProvenStoppedRow(sess) || sess.Status == proto.StatusUnknown {
		s.noteProofRowAt(sess, conn, gen, false, roundbind.RoundEnd(items))
	}
	if p, ok := s.fleetPrevious(machine)[sess.SessionID]; !ok || p.Status == proto.StatusWorking {
		return // no longer listed, or working again: that is its turn now
	}
	s.turnEndSeen(machine, sess, time.Now())
	s.noteAgentSendReplyObserved(machine, sess, observedAt)
	s.justMeEnded(machine, sess.SessionID, backgroundRunning(sess))
}

// reconnectedTaskEnd aggregates all unsure reconnect stops for one open task, todo, on one machine connection batch so
// a closed child cannot trigger settlement while its parent (or sibling) on the same reconnect batch is open,
// unreadable, or interrupted.
func (s *Service) reconnectedTaskEnd(machine, todo string, conn time.Time, group []proto.Session, observedAt time.Time) {
	ctx, now := context.Background(), time.Now()
	for _, sess := range group {
		if taskapp.SessionSettleVeto(sess, now) || taskapp.SessionPendingWorkVeto(sess) {
			return
		}
	}
	rep, _, ok := s.verifyReconnectRows(ctx, machine, todo, conn, group, true)
	if !ok {
		s.logf("agent %s/%s listed stopped as its node connected again, with no turn end in its transcript: not taken as one", machine, short(group[0].SessionID))
		return
	}
	if p, present := s.fleetPrevious(machine)[rep.SessionID]; !present || p.Status == proto.StatusWorking {
		return
	}
	s.turnEndSeen(machine, rep, time.Now())
	for _, sess := range group {
		s.noteAgentSendReplyObserved(machine, sess, observedAt)
		s.justMeEnded(machine, sess.SessionID, backgroundRunning(sess))
	}
}

func (s *Service) recheckReconnectedTaskTurns(machine string, unsure []proto.Session) {
	if !s.todosLoaded() {
		return
	}
	handled := make(map[string]bool, len(unsure))
	for _, u := range unsure {
		handled[u.SessionID] = true
	}
	ctx := context.Background()
	lists := machineSessions{}
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil && t.Supervision != nil }) {
		hasOnMachine, hasHandled := false, false
		for _, a := range t.Agents {
			if a.active() && a.MachineID == machine {
				hasOnMachine = true
				if handled[a.SessionID] {
					hasHandled = true
					break
				}
			}
		}
		if !hasOnMachine || hasHandled {
			continue
		}
		s.watchTurn(ctx, t, s.taskAgentsIn(ctx, t, lists))
	}
}

// turnPrev is what setSessions reads of a session's previous row: the turn's starts and ends are against it. Only these fields, not the whole row: a session is about 1.5 KB, and the manager would keep a copy of every list.
type turnPrev struct {
	NativeLoop   bool
	GoalTurn     bool
	A2AIdle      bool
	Status       string
	WokeByTask   bool
	Rev          int64
	LastText     string
	UpdatedAt    time.Time
	CapacityTurn models.SessionTurnOutcome
	// WorkingBeforeUnknown remembers that the session was working immediately before one or more transient StatusUnknown polls, so working -> unknown -> done|idle still triggers turnEndSeen without losing the turn-end edge. ReconnectedBeforeUnknown carries whether a reconnect occurred before or during that gap.
	WorkingBeforeUnknown     bool
	ReconnectedBeforeUnknown bool
	LateRecovery             bool
	// Launcher is what the session runs on: the admission gate's launcher groups count by it (admission.go).
	Launcher string
	// LastNonPlanMode remembers the session's most recent non-plan PermissionMode so supervisor plan approval
	// restores bypassPermissions/acceptEdits/auto instead of forcing a writable session back to default.
	LastNonPlanMode string
	ReadOnly        bool
}

// fleetPrevious is the machine's list setSessions saw last, by session id (the turns' starts and ends are against it). The map is never written once kept: fleetKeepPrevious replaces it.
func (s *Service) fleetPrevious(machine string) map[string]turnPrev {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	return s.fleet.prev[machine]
}

// fleetPreviousConn is the node connection the machine's previous list came on (zero: none, or no devices).
func (s *Service) fleetPreviousConn(machine string) time.Time {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	return s.fleet.prevConn[machine]
}

// fleetKeepPrevious keeps what setSessions reads of list for the machine's next one. A session id listed twice keeps its later row.
func (s *Service) fleetKeepPrevious(machine string, list []proto.Session) {
	s.fleetKeep(machine, list, time.Time{}, nil, nil, false)
}

// fleetKeep is fleetKeepPrevious for a list that came on the node connection conn. The rows of unsure are kept as unknown without preserving prior working state: a stop not taken as the end of a turn, so neither working again nor a repeated stopped poll fires a spurious turn start or end.
func (s *Service) fleetKeep(machine string, list []proto.Session, conn time.Time, unsure []proto.Session, before map[string]turnPrev, reconnected bool) {
	next := make(map[string]turnPrev, len(list))
	for i := range list { // by index: a range value copies every (large) session it passes
		sess := &list[i]
		if sess.Compaction.Running() {
			next[sess.SessionID] = before[sess.SessionID]
			continue
		}
		lastNonPlan, ro := cardanswer.TrackSessionPlanMode(before[sess.SessionID].LastNonPlanMode, sess.PermissionMode, sess.ReadOnlyReason)
		p := turnPrev{Status: sess.Status, NativeLoop: sess.Loop != nil, GoalTurn: sess.GoalTurn(), WokeByTask: sess.WokeByTask, Rev: sess.Rev, CapacityTurn: models.SessionTurnOutcomeOf(sess),
			LastText: sess.LastText, UpdatedAt: sess.UpdatedAt, Launcher: sess.Launcher, LastNonPlanMode: lastNonPlan, ReadOnly: ro, A2AIdle: a2aIdle(*sess),
			LateRecovery: models.TurnErrorTransient(*sess) || models.UpstreamInvalidArgument(*sess) || sess.TurnErrorKind == proto.TurnErrorUsageLimit}
		if sess.Status == proto.StatusUnknown {
			if was := before[sess.SessionID]; was.Status == proto.StatusWorking || was.WorkingBeforeUnknown {
				p.WorkingBeforeUnknown = true
				p.ReconnectedBeforeUnknown = reconnected || was.ReconnectedBeforeUnknown
			}
		}
		next[sess.SessionID] = p
	}
	for i := range unsure {
		p := next[unsure[i].SessionID]
		p.Status = proto.StatusUnknown
		p.WorkingBeforeUnknown = false
		p.ReconnectedBeforeUnknown = false
		next[unsure[i].SessionID] = p
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if s.fleet.prev == nil {
		s.fleet.prev = map[string]map[string]turnPrev{}
	}
	if s.fleet.prevConn == nil {
		s.fleet.prevConn = map[string]time.Time{}
	}
	s.fleet.prev[machine] = next
	s.fleet.prevConn[machine] = conn
}

func (s *Service) turnsBook() *donealert.Turns {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if s.fleet.turns == nil {
		s.fleet.turns = donealert.NewTurns()
	}
	return s.fleet.turns
}

// sessionsChanged: what the apps get of the machine's sessions may have changed: the hub is told, the screen and plan cards follow.
func (s *Service) sessionsChanged(machine string) {
	if _, ok := s.fleetMachine(machine); !ok {
		return
	}
	// A node (re)connected or republished its sessions: retry revocation stops that could not be delivered before.
	_ = larkxComponent(s).ReconcileWorkspaceStops(context.Background(), machine)
	list, known := s.publishListAtArchiveMark(machine)
	s.syncPendingInteractionsToNode(machine)
	if known {
		s.syncScreenInteractions(machine, list)
	}
	s.syncPlanInteractions(machine)
}

// publishSessions tells the hub the machine's session list as the apps get it now.
func (s *Service) publishSessions(machine string) {
	if _, ok := s.fleetMachineByID(machine, true); !ok {
		return
	}
	s.publishList(machine)
}

// publishList tells the hub the machine's list as the apps get it now, when it is not what it was told last (fleet.sessions); the fleet follows. It returns the list. The list is decorated and told under sentMu: two publishers (FleetUp's lists, a snapshot's changed machines) would otherwise each decorate, then tell in either order, and an older list could land last on the hub and stay there.
func (s *Service) publishList(machine string) []proto.Session {
	list, _ := s.publishListAtArchiveMark(machine)
	s.syncPendingInteractionsToNode(machine)
	return list
}

// publishListAtArchiveMark publishes with a fixed archive read marker when an operation supplies one. Otherwise it takes the current marker under sentMu, as publishList always has. A fixed marker keeps a close completion's publish from treating a newer archive write as activity visible to that close.
func (s *Service) publishListAtArchiveMark(machine string, fixed ...uint64) ([]proto.Session, bool) {
	f := &s.fleet
	f.sentMu.Lock()
	defer f.sentMu.Unlock()
	// A hub that takes the archived rows apart (#6836) gets the rows the apps see here and the archived ones on their own, when they change: they are the most of a machine that has been used for months, and the hub leaves them out of everything it sends the apps.
	hello := s.hello(context.Background())
	apart := hello.ArchivedApart
	mark := s.archiveMark()
	if len(fixed) > 0 {
		mark = fixed[0]
	}
	var list []proto.Session
	var archived archiveread.Part
	var known bool
	if apart {
		list, archived, known = s.decoratedApart(machine, mark, markPublishedStates)
	} else {
		list, known = s.decoratedUnarchived(machine, true, markPublishedStates)
		if known {
			var err error
			list, _, err = s.archiveInventory(context.Background(), machine, list, mark)
			if err != nil {
				s.logf("load agent archives: %v", err)
			}
		}
	}
	if !known {
		return nil, false // keep what the hub was told, without retaining another copy here
	}
	// A deleted conversation's row is the assistant's, never an archived one: it goes with the rows the apps see.
	list = s.deletionRows(context.Background(), machine, list, true)
	// A review's reviewer is no agent of the user's (supervise_autoreview.go): its result is on the task it reviewed. Forked background supervisor round branches and shadowed cross-machine copies are hidden from the published list.
	pubCtx := context.Background()
	pubCfg := s.settings(pubCtx)
	hide := s.reviewerSessions()
	hide = logicalrow.MergeHiddenKeys(hide, s.hiddenBackgroundRoundForks(pubCtx, machine, list))
	hide = logicalrow.MergeHiddenKeys(hide, s.shadowedAssistantKeys(pubCfg, machine, list))
	if apart {
		hide = logicalrow.MergeHiddenKeys(hide, s.hiddenBackgroundRoundForks(pubCtx, machine, archived.Rows))
		hide = logicalrow.MergeHiddenKeys(hide, s.shadowedAssistantKeys(pubCfg, machine, archived.Rows))
	}
	reviewWorktrees := map[string]bool{}
	for _, e := range mustSessionReviews(s) {
		if e.MachineID == machine && e.Worktree != "" {
			reviewWorktrees[e.Worktree] = true
		}
	}
	list = fleetinventory.FilterVisibleSessions(machine, list, hide, reviewWorktrees)
	if apart {
		s.tellArchived(machine, archived, hide)
	}
	settleDue := s.attachViews(machine, list) // Session.view (fleet_views.go)
	s.noteFinishedDue(machine, fleetinventory.EarliestDue(fleetstate.FinishedDue(list, justFinishedFor(s.triageCfg(context.Background()))), settleDue))
	f.shownMu.Lock()
	if f.shown == nil {
		f.shown = map[string][]proto.Session{}
	}
	f.shown[machine] = fleetstate.AwaitingReply(s.withoutHubDeleted(machine, list))
	f.shownMu.Unlock()
	event, payload := f.sent.Prepare(s.toldList(machine, list, &f.spaces), hello.SessionsPatch)
	if event == "" {
		return list, true
	}
	if s.directionTreeMachine(machine) && !s.todoRunsOn(machine) {
		s.directionTreeSoon()
	}
	s.todoRunsChanged(machine, true) // a card, a seen turn: a to-do's view may file it elsewhere (todo_view_push.go)
	if err := s.hub.Tell(event, payload); err != nil && hello.SessionsPatch {
		f.sent.Forget(machine) // the next change may only be sent against a list known to have been written
	}
	s.liveChanged(false)
	s.publishSidebar(context.Background())
	return list, true
}

// toldList is machine's list as fleet.sessions tells it the hub: its rows, those whose pushes are off, and the order of the Agents list's spaces there, read off the rows' views with the hub's pins left out (spaceorder, docs/protocol/agent-states.md "Space order"), which the hub merges with every other computer's by their keys. The rows' views are attached; orders are the arrays the order is worked out in (the fleet's, under sentMu, or new ones).
func (s *Service) toldList(machine string, list []proto.Session, orders *spaceorderadapt.Orders) assistantwire.FleetSessions {
	return assistantwire.FleetSessions{
		MachineID: wireids.MachineID(machine),
		Sessions:  list,
		Muted:     s.mutedSessions(machine, list),
		Spaces:    orders.FleetSpaces(machine, s.withoutHubDeleted(machine, list), s.pinsNow()),
	}
}

// decoratedApart is decorated told apart at mark (archiveApplied.apart): the rows the apps see, folded as the whole list folds them, and the archived rows.
func (s *Service) decoratedApart(machine string, mark uint64, opts ...inventoryOption) ([]proto.Session, archiveread.Part, bool) {
	list, known := s.decoratedUnarchived(machine, true, opts...)
	if !known {
		return nil, archiveread.Part{}, false
	}
	a, _, err := s.applyArchives(context.Background(), machine, list, mark, true)
	if err != nil {
		s.logf("load agent archives: %v", err)
	}
	shown, archived := a.Apart()
	// The archived rows are not listed in a fold (foldSessions): the visible ones fold as in the whole list, while archived stays in the subagent negative-cache retention set.
	s.foldInventoryWithRetained(machine, shown, archived)
	s.foldSubset(machine, archived.Rows)
	s.decorateConversationWork(machine, shown)
	s.decorateConversationWork(machine, archived.Rows)
	return shown, archived, true
}

// archivedSent is what was told of a machine's archived rows last (fleet.archived): the record set and listed keys the archive's own rows came from (archiveTail), the reviewers left out, and the node's archived rows by the length and SHA-256 of their JSON. While it is the same, the archive's rows are not made again, let alone told.
type archivedSent struct {
	of     *map[string]agentArchive
	listed string
	hidden string
	n      int
	sum    [sha256.Size]byte
}

// tellArchived tells the hub machine's archived rows (fleet.archived) when they are not what it was told last, the reviewers in hide left out as from the list. sentMu is held.
func (s *Service) tellArchived(machine string, part archiveread.Part, hide map[[2]string]bool) {
	f := &s.fleet
	var hidden []string
	for k := range hide {
		if k[0] == machine {
			hidden = append(hidden, k[1])
		}
	}
	sort.Strings(hidden)
	rows := make([]proto.Session, 0, len(part.Rows))
	for _, r := range part.Rows {
		if !hide[[2]string{machine, r.SessionID}] {
			rows = append(rows, r)
		}
	}
	b, _ := json.Marshal(rows)
	sent := archivedSent{of: part.Of, listed: part.Listed, hidden: strings.Join(hidden, "\n"), n: len(b), sum: sha256.Sum256(b)}
	if last, ok := f.archived[machine]; ok && last == sent {
		return
	}
	rows = slices.Grow(rows, len(part.Keys))
	release := part.Read()
	for _, key := range part.Keys {
		if r := archiveread.Row(part.Records[key]); !hide[[2]string{machine, r.SessionID}] {
			rows = append(rows, r)
		}
	}
	release()
	if f.archived == nil {
		f.archived = map[string]archivedSent{}
	}
	f.archived[machine] = sent
	s.attachArchivedViews(machine, rows) // Session.view on the archived rows too (fleet_views.go)
	s.hub.Tell(assistantwire.EventFleetArchived, assistantwire.FleetArchived{
		MachineID: wireids.MachineID(machine),
		Sessions:  rows,
	})
}

// decoratedUnarchived returns a machine's sessions with the unified states, the pending interaction counts, what the assistant says of its conversations, the work and todos.
func (s *Service) decoratedUnarchived(machine string, useLastGood bool, opts ...inventoryOption) ([]proto.Session, bool) {
	list, known, _ := s.decoratedUnarchivedSnapshot(machine, useLastGood, opts...)
	return list, known
}

func (s *Service) decoratedUnarchivedSnapshot(machine string, useLastGood bool, opts ...inventoryOption) ([]proto.Session, bool, bool) {
	list, known, listComplete := nodeSessionsSnapshot(s, machine, nil, useLastGood)
	if !known {
		return nil, false, false
	}
	if listComplete {
		opts = append(slices.Clip(opts), completeSessionSnapshot)
	}
	return s.decorateInventory(machine, list, true, opts...), true, listComplete
}

// addHeldRows keeps held messages reachable when their Agent is absent from a complete node list. It only changes the displayed inventory: a real listed row always wins, and the placeholder goes when no message is held for it.
func (s *Service) addHeldRows(machine string, list []proto.Session, held map[string][]proto.UndeliveredMessage) []proto.Session {
	f := &s.fleet
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(held) == 0 {
		delete(f.heldRows, machine)
		return list
	}
	previous := f.heldRows[machine]
	next := make(map[string]proto.Session, len(held))
	listed := make(map[string]bool, len(list))
	for i := range list {
		sid := list[i].SessionID
		listed[sid] = true
		if len(held[sid]) > 0 {
			next[sid] = archiveSnapshot(list[i])
		}
	}
	missing := make([]string, 0, len(held))
	for sid, messages := range held {
		if len(messages) > 0 && !listed[sid] {
			missing = append(missing, sid)
		}
	}
	sort.Strings(missing)
	for _, sid := range missing {
		if row, ok := previous[sid]; ok {
			next[sid] = row
			list = append(list, archiveSnapshot(row)) // a fresh copy: decoration must not change the cache
		} else {
			list = append(list, proto.Session{MachineID: machine, SessionID: sid, Status: proto.StatusOffline})
		}
	}
	if len(next) == 0 {
		delete(f.heldRows, machine)
	} else {
		if f.heldRows == nil {
			f.heldRows = map[string]map[string]proto.Session{}
		}
		f.heldRows[machine] = next
	}
	return list
}

type inventoryOption struct {
	publish, pruneComplete, spacesResolved bool
	round                                  *liveInventory
}

var (
	resolvedAssistantSpaces = inventoryOption{spacesResolved: true} // assistantSessions verified this snapshot
	markPublishedStates     = inventoryOption{publish: true}        // used only by publishListAtArchiveMark
	completeSessionSnapshot = inventoryOption{pruneComplete: true}  // list was read atomically as complete
)

// decorateInventory owns list. Both full and partial reads reuse the publisher's marks.
func (s *Service) decorateInventory(machine string, list []proto.Session, complete bool, opts ...inventoryOption) []proto.Session {
	m, _ := s.fleetMachine(machine)
	r := &s.fleet.rep
	r.mu.RLock()
	profile, shown, via := r.profile, r.sessions, r.marks
	r.mu.RUnlock()
	var mainSession, mainMachine string
	if profile != nil {
		mainSession, mainMachine = profile.Main, cmp.Or(profile.MainMachineID, profile.MachineID)
	} else {
		mainSession, mainMachine = s.conversationAttention().MainRoute()
	}
	cutoffs := s.supersededCutoffs(opts...)
	cutoffMachine := s.canonical(machine)
	s.fleet.mu.Lock()
	counts := map[string]int{}
	freshCounts := map[string]int{} // NeedsAnswer cards created after the supersession cutoff
	waiting := map[string]bool{}
	asking := map[string]proto.Interaction{} // a session's card: its own before the manager's
	for _, p := range s.fleet.interactions {
		if p.ix.MachineID != machine || machine == mainMachine && p.ix.SessionID == mainSession && !cardpolicy.DirectUserInteraction(p.ix) {
			continue
		}
		if !p.displayInteraction().NeedsAnswer() {
			waiting[p.ix.SessionID] = true
			continue
		}
		counts[p.ix.SessionID]++
		cutoff, superseded := cutoffs[[2]string{cutoffMachine, p.ix.SessionID}]
		stale := superseded && fleetstate.StaleWait(cutoff, fleetstate.EffectiveWaitAt(p.ix.CreatedAt, p.receivedAt))
		if superseded && !stale {
			freshCounts[p.ix.SessionID]++
		}
		if stale {
			continue // a settled wait must not drive Work wording or awaits_reply
		}
		if cur, ok := asking[p.ix.SessionID]; !ok || cur.ToolName == assistantwire.WorkCardTool {
			asking[p.ix.SessionID] = p.ix
		}
	}
	seen := make(map[string]time.Time, min(len(list), len(s.fleet.seen)))
	for _, sess := range list {
		if t, ok := s.fleet.seen[[2]string{machine, sess.SessionID}]; ok {
			seen[sess.SessionID] = t
		}
	}
	s.fleet.mu.Unlock()
	lang := s.lang(context.Background())
	// The owner's messages to Agents held while their computer is away (internal/devices held.go, #10661): once for the whole list, worded as the rows are.
	var held map[string][]proto.UndeliveredMessage
	if s.devs != nil {
		held = s.devs.HeldMessages(machine, lang)
	}
	if complete {
		list = s.addHeldRows(machine, list, held)
	}
	// A done turn nobody has seen is Just finished when it ended after this (#9751).
	finishedSince := time.Now().Add(-justFinishedFor(s.triageCfg(context.Background())))
	dir := m.assistantCwd() // once, not a path.Join for each row
	asks := s.fleet.asks.reader(machine, complete)
	defer asks.done()
	suggested := s.hubSuggestions(machine)
	quiet := s.quietMarks(machine)       // turns of task Agents that had no output (silent_turns.go)
	upstream := s.upstreamMarks(machine) // consecutive no-work upstream 5xx turns (fleet_upstream.go)
	bgMatch := s.backgroundMatcher(context.Background(), machine)
	startedMatch := s.startedAssistantMatcher(context.Background(), m)
	if !slices.Contains(opts, resolvedAssistantSpaces) {
		s.logicalHistory().FillPlaceholderSpaces(machine, list, nil)
	}
	for i := range list {
		list[i].MachineID = machine
		list[i].PendingInteractions = counts[list[i].SessionID]
		cutoff, supersededWait := cutoffs[[2]string{cutoffMachine, list[i].SessionID}]
		freshCards := freshCounts[list[i].SessionID]
		if supersededWait {
			// Only waits created at/before the close/release are stale; a card the
			// old session asked after that is live and keeps the full count.
			list[i].PendingInteractions = freshCards
		}
		if !list[i].LogicalPlaceholder {
			list[i].Assistant = isAssistantSession(&list[i], dir, m.manager) || startedMatch.Matches(&list[i])
		}
		if !list[i].Assistant && bgMatch.matches(&list[i]) {
			list[i].Assistant = true
		}
		if list[i].Assistant && list[i].Space == "" && !list[i].LogicalPlaceholder {
			list[i].Space = identity.SpaceOf(list[i].Cwd)
		}
		v := shown[list[i].SessionID] // none (the zero view) clears what an earlier decoration put on the row
		if v.MachineID != "" && !s.sameMachine(machine, v.MachineID) {
			v = SessionView{} // another computer's conversation with the same id: none of its view (#25360)
		}
		if v.Title != "" && list[i].Assistant {
			list[i].Title = v.Title // "MMDD | type | topic", the user's own, "Persona" for the main one (titles.go)
		}
		s.nameAgentRow(machine, &list[i])
		if ch := via[[2]string{machine, list[i].SessionID}]; len(ch) > 0 {
			list[i].Channels = ch // where its messages came from (docs/extensions/channels.md "Source markers")
		}
		list[i].Origin, list[i].OriginRef, list[i].OpenedBy = v.Origin, v.OriginRef, v.OpenedBy // origins.go
		fleetinventory.NormalizeAssistantSubagent(&list[i], dir, m.manager, v.Origin == OriginSubagent)
		if list[i].Assistant {
			list[i].Archived, list[i].Tags = v.Archived, convtags.RowTags(v.Tags)
			fleetinventory.RestoreAsideParent(&list[i])
			list[i].ModelPick = v.ModelPick // what its next messages run on (model_pick.go)
			models.FillRequestedModel(&list[i])
			reconcileFoldedEffort(&list[i])
			// Messages from other conversations wait in the assistant while it runs: shown like typed-ahead input, after the user's own (the node's), and counted so the apps leave them alone: the assistant delivers them when the turn ends, and the queue's actions are claude's (#4342).
			if q := v.Queued; len(q) > 0 {
				list[i].Queued = append(slices.Clip(list[i].Queued), q...) // the node's slice is shared: never write into it
				list[i].QueuedRelayed = uint16(min(len(q), math.MaxUint16))
			}
			if u := v.Undelivered; len(u) > 0 {
				kept := slices.Clone(u) // the owner's messages that could not go in (assistant/undelivered, #10194)
				list[i].Undelivered = &kept
			}
			clearStoppedAgentFromAssistant(&list[i])
			s.logicalHistory().ApplyRewindSwitch(context.Background(), &list[i])
		} else if u := idleclose.HeldForSession(held, list[i]); len(u) > 0 {
			kept := u // an Agent's, fresh from HeldMessages; its own variable, so only a row with some is allocated
			list[i].Undelivered = &kept
		}
		list[i].SeenAt = seen[list[i].SessionID]
		logicalrow.ApplySeenFallback(&list[i])
		fleetview.LocalizeSession(lang, &list[i])
		if list[i].StartErrorCode != "" {
			list[i].StartError = startfailure.Text(lang, cmp.Or(m.Name, machine), list[i])
		}
		launcherFailure := false
		if launcherTurnFailed(list[i]) {
			s.fleet.rep.mu.RLock()
			launcherFailure = s.fleet.rep.links[[2]string{machine, list[i].SessionID}].Supervised
			s.fleet.rep.mu.RUnlock()
		}
		if launcherFailure && list[i].Status == proto.StatusBlocked {
			list[i].Status = proto.StatusDone
		}
		state := agentState(list[i], list[i].SeenAt)
		staleBlockedTerminal := false
		if supersededWait && freshCards == 0 && state == proto.StateNeedsYou {
			// A blocked terminal the node reported after the close/release is new
			// activity on the resumed old session, not the stale confirmation.
			freshBlocked := list[i].Status == proto.StatusBlocked && fleetstate.FreshActivity(cutoff, list[i].UpdatedAt)
			if !freshBlocked {
				state = fleetstate.DowngradeState(list[i], list[i].SeenAt)
				// The raw blocked status still feeds Work/Awaits below; mask it for
				// that projection only so the settled terminal stops saying "wait user".
				staleBlockedTerminal = list[i].Status == proto.StatusBlocked
			}
		}
		list[i].State, list[i].BackgroundWorking = stateWithBackground(state, list[i])
		if waiting[list[i].SessionID] && list[i].PendingInteractions == 0 && list[i].State == proto.StateNeedsYou {
			list[i].State = proto.StateWorking
		}
		list[i].State = logicalhistory.LogicalDeliveryState(list[i]) // never idle while its input has not gone in (logical_undelivered.go)
		list[i].BackgroundWaiting = backgroundWaiting(list[i])
		if !list[i].BackgroundWorking && !stalledAfterTurn(list[i]) || backgroundIsWork(list[i]) {
			list[i].BackgroundStalledSince = 0 // only background commands that are all there is to the work can have stalled
		}
		list[i].UnseenResult = s.pendingUnseenResult(&list[i], quiet)
		list[i].TurnError, list[i].TurnErrorKind = turnError(list[i])
		// A task Agent's turn with no output: interrupted or stopped, not done (silent_turns.go, #10187).
		putQuietTurn(&list[i], quiet, lang)
		decorateLimit(&list[i]) // a subscription's usage limit and when it resets (limitwait)
		list[i].TurnErrorCode = sessionTurnErrorCode(list[i])
		putUpstreamTurn(&list[i], upstream)
		if list[i].TurnError != "" {
			if proto.UnrecoverableTurnErrorCode(list[i].TurnError) != "" {
				list[i].TurnErrorKind = proto.TurnErrorUnrecoverable
			}
			if list[i].TurnErrorCode == proto.TurnErrorModelFallbackUnavailable {
				list[i].TurnErrorKind = proto.TurnErrorUser
			}
			// Not worth a "Continue": the user signs in, fixes the key or the model; agents_work already retries the other transient 5xx.
			if list[i].TurnErrorKind == "" && userTurnError(list[i].TurnErrorCode) && !models.TransientError(list[i].TurnError) {
				list[i].TurnErrorKind = proto.TurnErrorUser
			}
		}
		if staleBlockedTerminal {
			list[i].Status = proto.StatusIdle // mask for workOf/decorateAwaits only; restored below
		}
		s.decorateWork(machine, &list[i], asking, finishedSince)
		if staleBlockedTerminal {
			list[i].Status = proto.StatusBlocked
		}
		if launcherFailure && list[i].Work != nil && list[i].Work.On == proto.WaitUser {
			list[i].Work = nil
		}
		decorateAwaits(&list[i], asks)
		if supersededWait && freshCards == 0 {
			settledAt := time.Time{}
			if e, ok := s.workEntry([2]string{cutoffMachine, list[i].SessionID}); ok {
				settledAt = e.SettledTurnAt
			}
			fleetstate.ApplyStaleTurnSuppression(cutoff, &list[i], settledAt)
		}
		archiveread.Settle(&list[i])
		if list[i].SessionID == mainSession && list[i].MachineID == mainMachine &&
			(list[i].UnseenResult || convattention.Candidate(list[i].Assistant, list[i].Status, list[i].State, list[i].Starting, list[i].PendingInteractions)) {
			s.conversationAttention().Apply(&list[i], mainSession, mainMachine)
		}
		decorateSuggestion(&list[i], suggested)
	}
	s.decorateSubagents(context.Background(), machine, list)
	fleetinventory.BackfillSpawnParents(machine, list, s.sameMachine, s.canonical)
	s.decorateTodos(machine, list)
	if len(list) > 0 && s.supervisedQuietUnreadEnabled() {
		fleetinventory.ApplySupervisedQuietUnread(machine, list, s.supervisedSessionDigested)
	}
	s.schedule().ApplyQuietRunUnread(list) // a scheduled run with nothing to report (schedule_quiet.go)
	for i := range list {
		if list[i].ForegroundStalledSince != 0 && taskprojection.ForegroundStallSince(&list[i], time.Now()).IsZero() {
			list[i].ForegroundStalledSince = 0
		}
		// The todos' alone, stripped before push to client (#762).
		list[i].SpawnFrom, list[i].Chat, list[i].Topic, list[i].Dispatched = "", "", "", nil
	}
	s.fillStateMarks(machine, list, time.Now(), fleetstate.PublishMode(complete && slices.Contains(opts, markPublishedStates), slices.Contains(opts, completeSessionSnapshot)))
	if !complete {
		s.foldSubset(machine, list) // a complete list is folded once its archive is applied (archivedInventory)
		s.decorateConversationWork(machine, list)
	}
	return s.deletionRows(context.Background(), machine, list, false)
}

func reconcileFoldedEffort(row *proto.Session) { models.ReconcileFoldedEffort(row) }

// decoratedSession decorates one row alone: a live row via listedSession, or an archived row from its growing record (archivedRow), rather than rebuilding the machine's whole list for each finished turn.
func (s *Service) decoratedSession(machine, sid string) (proto.Session, bool) {
	if row, ok, err := s.deletedConversation(context.Background(), machine, sid); err == nil && ok {
		return s.deletedRow(context.Background(), row), true
	}
	if row, ok := s.listedSession(machine, sid); ok {
		if s.sessionHiddenByHubDeletion(machine, row) {
			return proto.Session{}, false
		}
		return row, true
	}
	row, ok, err := s.archivedRow(context.Background(), machine, sid)
	if err != nil {
		s.logf("load agent archives: %v", err)
	}
	if !ok {
		return proto.Session{}, false
	}
	if s.sessionHiddenByHubDeletion(machine, row) {
		return proto.Session{}, false
	}
	row.SetHiddenByDirectory(s.hiddenByDirectory(machine, row))
	one := []proto.Session{row}
	s.decorateSubagents(context.Background(), machine, one)
	s.foldSubset(machine, one) // what the last complete list folded it as, as for a row the node lists
	s.decorateConversationWork(machine, one)
	return one[0], true
}

// listedSession is decoratedSession for a row machine's node lists: false for one only the archive keeps.
func (s *Service) listedSession(machine, sid string) (proto.Session, bool) {
	mark := s.archiveMark()
	row, ok := s.nodeSession(machine, sid)
	if !ok {
		return proto.Session{}, false
	}
	row, ok, err := s.listedRowLedger(context.Background(), machine, row, mark)
	if err != nil {
		s.logf("load agent archives: %v", err)
	}
	return row, ok
}

// listedRowLedger applies the deletion and archive ledgers to one row, as listedSession shows it; err is the archive's
// read failure, with the row as the last snapshot marks it (a caller that must not guess refuses it).
func (s *Service) listedRowLedger(ctx context.Context, machine string, row proto.Session, mark uint64) (proto.Session, bool, error) {
	list, err := s.archivedListed(ctx, machine, s.decorateInventory(machine, []proto.Session{row}, false), mark)
	if len(list) == 0 {
		return proto.Session{}, false, err // an unreadable deletion ledger hides assistant rows rather than exposing them
	}
	row = list[0]
	row.SetHiddenByDirectory(s.hiddenByDirectory(machine, row))
	return row, true, err
}

// listedSessions are the sessions machine's node lists, each as the apps get it (listedSession, for the whole list, folded as the last complete list was): sessions without the rows only the archive keeps, for a reader of what runs on a machine. Those rows are offline, and every record of the machine is one (they only grow). Without the fleet in this process it is sessions, archive rows and all.
func (s *Service) listedSessions(ctx context.Context, machine string) ([]proto.Session, error) {
	if !s.fleetOn() || machine == DeviceAll {
		return s.sessions(ctx, machine)
	}
	m, ok := s.fleetMachine(machine)
	if !ok {
		return nil, ErrNoDevice // as sessions.list says
	}
	mark := s.archiveMark()
	list, known := s.decoratedUnarchived(m.ID, false)
	if !known {
		return nil, errUnknownSessionList
	}
	list, err := s.archivedListed(context.Background(), m.ID, list, mark)
	if err != nil {
		s.logf("load agent archives: %v", err)
	}
	for i := range list {
		list[i].SetHiddenByDirectory(s.hiddenByDirectory(m.ID, list[i]))
	}
	s.foldSubset(m.ID, list) // never stored: the fold is the complete list's, archive rows and all (foldInventory)
	s.decorateConversationWork(m.ID, list)
	return list, nil
}

// decorateTodos keeps active/completed ownership separate, with quiet still decided by its own report.
func (s *Service) decorateTodos(mid string, list []proto.Session) {
	r := &s.fleet.rep
	r.mu.RLock()
	fleetinventory.DecorateTodoLinks(mid, list, r.links, r.completed, r.quiet)
	r.mu.RUnlock()
}

// todoWorkSource yields the todo fields the conversation-work projection reads. The caller holds s.todos.mu.
func todoWorkSource(todos map[string]*Todo) convworkapply.TodoSource {
	return func(yield convworkapply.TodoYield) {
		for _, t := range todos {
			if t == nil {
				continue
			}
			supervision := ""
			if t.Supervision != nil {
				supervision = t.Supervision.State
			}
			yield(t.ID, t.Origin, t.DoneAt, t.StartError, t.WaitState, t.DoneBy, t.CancelledAt, t.Phase, supervision)
		}
	}
}

// todoOriginsByID maps todo ids to the conversation that opened them for fold-time child deduplication.
func (s *Service) todoOriginsByID() map[string]string {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	out := map[string]string{}
	for _, t := range s.todos.todos {
		if t != nil && t.Origin != "" {
			out[t.ID] = t.Origin
		}
	}
	return out
}

// decorateConversationWork runs after folding, so Hierarchy.Children and Fold.TodoLinked are the single source for child sessions (cross-machine, multi-level and archive/hide filtered).
func (s *Service) decorateConversationWork(mid string, list []proto.Session) {
	s.fleet.foldMu.Lock()
	fold := s.fleet.folds[mid]
	s.fleet.foldMu.Unlock()
	s.todos.mu.RLock()
	convworkapply.Decorate(list, todoWorkSource(s.todos.todos), fold.TodoLinked())
	s.todos.mu.RUnlock()
}

func (s *Service) supervisedQuietUnreadEnabled() bool {
	r := &s.fleet.rep
	r.mu.RLock()
	p := r.profile
	r.mu.RUnlock()
	if p != nil {
		return p.SupervisedTasksQuietUnread
	}
	return s.supervisedTasksQuietUnread(context.Background())
}

// supervisedSessionDigested reports whether (machine, session) belongs to an assistant/leader-dispatched supervised task under the opt-in supervised_tasks_quiet_unread mode and has not been replied to by the owner.
func (s *Service) supervisedSessionDigested(machine, session string) bool {
	if !s.supervisedQuietUnreadEnabled() || machine == "" || session == "" {
		return false
	}
	key := [2]string{s.canonical(machine), session}
	r := &s.fleet.rep
	r.mu.RLock()
	link, ok := r.links[key]
	if !ok {
		link, ok = r.completed[key]
	}
	r.mu.RUnlock()
	if !ok || !link.Supervised {
		return false
	}
	s.fleet.mu.Lock()
	eng := s.fleet.engagement[key]
	s.fleet.mu.Unlock()
	if !eng.LastUserMsgAt.IsZero() && (link.LinkedAt.IsZero() || !eng.LastUserMsgAt.Before(link.LinkedAt)) {
		return false
	}
	return true
}

func clearStoppedAgentFromAssistant(row *proto.Session) {
	fleetstate.ClearStoppedAgentFromAssistant(row)
}
