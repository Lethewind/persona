package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// ---- screen cards ----

// withdrawScreenCards takes exact occurrences before publishing cancellation. Its predicate only reads cached state.
func (s *Service) withdrawScreenCards(row proto.Session, take func(proto.Interaction) bool) int {
	s.fleet.mu.Lock()
	var cards []*pending
	for id, p := range s.fleet.interactions {
		ix := p.ix
		if ix.Kind == proto.IxScreen && screencard.IsSession(row, ix.SessionID) && s.physicalSameMachine(row.MachineID, ix.MachineID) && (take == nil || take(ix)) {
			delete(s.fleet.interactions, id)
			p.stopReminderLocked()
			cards = append(cards, p)
		}
	}
	s.fleet.mu.Unlock()
	for _, p := range cards {
		s.finishScreen(p)
	}
	return len(cards)
}

func (s *Service) taskScreenStale(ctx context.Context, machine string, row proto.Session, now time.Time) bool {
	if !screencard.IdleTaskWait(row) || idleclose.BlockedAtTaskStartup(row) || !s.todosLoaded() {
		return false // the startup path still requires the node to confirm the stop
	}
	links := s.sessionLinks()
	open, _, _, _, done := links.Row(machine, s.canonical(machine), row, nil)
	var peers []screencard.TaskPeer
	for _, a := range s.doneTaskAgents() {
		peers = append(peers, screencard.NewTaskPeer(a.todo, a.machine, a.session))
	}
	return !open && screencard.StaleTaskWait(row, done, now, taskCloseIdle) &&
		!screencard.ActiveTaskSibling(peers, row, s.physicalSameMachine, s.logicalHistory().NodeSessionNoDB) &&
		s.sessionActivityReason(ctx, machine, row.SessionID, now.Round(0)) == ""
}

// syncScreenAfterHookExpiry checks the session the expired card covered. It can stay blocked without a new status
// event. The screen read and the checks for a newer card or user handback are shared with the session-list path.
func (s *Service) syncScreenAfterHookExpiry(machine, session string) {
	if sess, ok := s.nodeSession(machine, session); ok && screencard.Readable(sess) && !screencard.Ended(sess) && !s.agentArchives.snapshot.Archived(machine, sess) {
		s.fleet.screenProbes.Schedule(machine, sess, s.createScreenInteraction)
	}
}

// A blocked terminal needs a screen card only when no hook covers its dialog.
// Keep the same occurrence through brief Codex history-only observations.
func (s *Service) syncScreenInteractions(machine string, list []proto.Session) {
	rows := screencard.Rows(list)
	s.fleet.mu.Lock()
	s.fleet.screenProbes.Observe(machine, rows)
	now := time.Now()
	for k, a := range s.fleet.screenAnswered {
		if a.machine == machine && a.screen.Gone(rows[a.session], now) || !a.until.IsZero() && now.After(a.until) {
			delete(s.fleet.screenAnswered, k)
		}
	}
	for k, g := range s.fleet.screenHandedBack {
		if g.On(machine) && g.Absent(rows, now) || g.Expired(now, screenHandedBackFor) {
			delete(s.fleet.screenHandedBack, k)
		}
	}
	for id, g := range s.fleet.screenDetached {
		// Too old, or the agent moved on while its node was away (anything but blocked, or unknown while the node is
		// gone): the same dialog asked later is a new question (screenBackLocked).
		if g.Expired(now, resumeGrace) || g.On(machine) && slices.ContainsFunc(list, func(sess proto.Session) bool {
			return sess.SessionID == g.Session() && sess.Status != proto.StatusBlocked && sess.Status != proto.StatusUnknown
		}) {
			delete(s.fleet.screenDetached, id)
		}
	}
	var stale []*pending
	hasHook := map[string]bool{}
	for id, p := range s.fleet.interactions {
		if p.ix.MachineID != machine {
			continue
		}
		if p.ix.Kind == proto.IxScreen {
			sess := rows[p.ix.SessionID]
			if p.screen.Gone(sess, now) || s.agentArchives.snapshot.Archived(machine, sess) {
				delete(s.fleet.interactions, id)
				p.stopReminderLocked()
				stale = append(stale, p)
			} else if sess.Agent != "codex" {
				hasHook[p.ix.SessionID] = true
			}
		} else if screencard.CoversScreen(p.ix, p.codex) && !screencard.NativePermission(p.ix) {
			hasHook[p.ix.SessionID] = true
		}
	}
	s.fleet.mu.Unlock()
	for _, p := range stale {
		s.finishScreen(p)
	}
	for sid, sess := range rows {
		if hasHook[sid] || !screencard.CanProbe(sess) || s.agentArchives.snapshot.Archived(machine, sess) {
			continue
		}
		s.fleet.screenProbes.Schedule(machine, sess, s.createScreenInteraction)
	}
}

func (s *Service) createScreenInteraction(machine string, sess proto.Session) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Give native hooks and the Codex approval reader time to claim the dialog.
	if wait := screencard.ProbeDelay(sess.Agent, s.hasHooks(machine, sess), screenCardCodexWait, screenCardHookWait); wait > 0 {
		time.Sleep(wait)
	}
	cur, ok := s.nodeSession(machine, sess.SessionID)
	if !ok || !screencard.CanProbe(cur) || cur.Agent != sess.Agent || s.agentArchives.snapshot.Archived(machine, cur) {
		return
	}
	connected := s.devs.ConnectedAt(machine)
	if cur.Agent == "codex" && !screencard.SameCapture(sess, cur) {
		s.fleet.screenProbes.Schedule(machine, cur, s.createScreenInteraction)
		return
	}
	s.fleet.mu.Lock()
	var observed *pending
	for _, p := range s.fleet.interactions {
		if p.ix.Kind == proto.IxScreen && p.ix.MachineID == machine && p.ix.SessionID == sess.SessionID {
			observed = p
			break
		}
	}
	s.fleet.mu.Unlock()
	text, d, owned, err := s.screenDialog(ctx, machine, sess.SessionID)
	if err != nil {
		return
	}
	if latest, found := s.nodeSession(machine, cur.SessionID); !found || !screencard.SameCapture(cur, latest) ||
		!screencard.CanProbe(latest) || s.agentArchives.snapshot.Archived(machine, latest) {
		return
	}
	if s.taskScreenStale(ctx, machine, cur, time.Now()) {
		return
	}
	if cur.Agent == "codex" && !owned && screencard.Trim(text) == "" {
		return // An empty capture cannot change an occurrence or consume a hand-back.
	}
	if d == nil && !screencard.Readable(cur) {
		// A pane-less desktop/IDE Claude was probed for its transcript-backed held payload (#25972) and none is
		// present: its ordinary blocked states (end-of-turn question, plugin permission) have their own cards or
		// rows, and must not get an empty screen placeholder here.
		return
	}
	ix := screencard.CleanTitle(screencard.Interaction(machine, cur, text, d, time.Now().UTC()))
	id := ix.ID
	ix.DecisionClass = s.screenDecisionClassFor(ctx, cur, ix)
	var approval *screen.CodexApprovalDialog
	var rows map[string]*proto.Session
	idle := d == nil && screen.LimitAutoContinue(text) // Claude Code waits out its usage limit and goes on by itself
	if cur.Agent == "codex" {
		view := screen.ReadCodex(text)
		idle = idle || view.View == screen.CodexComposer && d == nil
		if view.Approval.Native() && !owned {
			approval = view.Approval
			list, _ := s.nodeSessions(machine, nil, false)
			rows = screencard.SessionIndex(list)
		}
	}
	s.fleet.mu.Lock()
	if latest, found := s.logicalHistory().NodeSessionNoDB(machine, cur.SessionID); !found || !screencard.SameCapture(cur, latest) ||
		!screencard.CanProbe(latest) || !s.devs.ConnectedAt(machine).Equal(connected) || s.agentArchives.snapshot.Archived(machine, latest) {
		s.fleet.mu.Unlock()
		return
	}
	if cur.Agent == "codex" && !s.fleet.screenProbes.Current(machine, cur.SessionID) {
		s.fleet.mu.Unlock()
		return
	}
	for _, p := range s.fleet.interactions {
		if !owned && screencard.NativePermission(p.ix) {
			owned = screencard.CoversApproval(p.ix, ix, approval, rows)
		}
	}
	if observed != nil {
		if s.fleet.interactions[observed.ix.ID] != observed {
			s.fleet.mu.Unlock()
			return
		}
		replaced := d != nil && observed.ix.ID != id && cur.Agent == "codex"
		if owned || idle || replaced {
			delete(s.fleet.interactions, observed.ix.ID)
			defer s.finishScreen(observed)
		}
	}
	if owned || idle {
		if idle && cur.Agent == "codex" {
			s.screenHandedBackLocked(machine, sess.SessionID, "", false)
			s.screenMovedOnLocked(machine, sess.SessionID, "")
		}
		s.fleet.mu.Unlock()
		return
	}
	if s.screenHandedBackLocked(machine, sess.SessionID, id, d != nil) {
		s.fleet.mu.Unlock()
		return
	}
	s.screenMovedOnLocked(machine, sess.SessionID, id)
	if hold, retryIn := s.screenJustAnsweredLocked(id, time.Now()); hold {
		s.fleet.mu.Unlock()
		if retryIn > 0 {
			s.retryScreenAfterQuiet(machine, sess.SessionID, retryIn)
		}
		return
	}
	asking := false
	for _, p := range s.fleet.interactions {
		if p.ix.MachineID == machine && p.ix.SessionID == sess.SessionID {
			if p.ix.Kind == proto.IxScreen || screencard.CoversScreen(p.ix, p.codex) && !screencard.NativePermission(p.ix) {
				s.fleet.mu.Unlock()
				return
			}
			asking = true
		}
	}
	if asking && d == nil && !ix.TerminalOnly { // only a question's input box on screen: its card says it all
		s.fleet.mu.Unlock()
		return
	}
	back, rang, told := s.screenBackLocked(machine, sess.SessionID, id, d != nil, time.Now())
	// Back from a detach: its predecessor's ring is carried (announced), and whether it was the user's (told).
	p := &pending{ix: ix, screen: screencard.Watch(cur), announced: rang || !back && d != nil, told: told, local: func(_ context.Context, r proto.Resolution) error {
		if ix.TerminalOnly {
			return errCodexTerminalReview
		}
		if r.Dismiss {
			return nil
		}
		params, err := screencard.AnswerOn(cur, d, r)
		if err != nil {
			s.forgetScreenAnswer(ix) // nothing pressed: the dialog is the same question still
			return err
		}
		kctx, kcancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer kcancel()
		err = s.nodeCall(kctx, machine, "session.keys", params, nil)
		var re *rpc.Error
		errors.As(err, &re)
		if re != nil && re.Code == screen.PromptChanged {
			// Both revisions and what the node read, from a node that says so (#5538).
			s.logf("[%s] screen card %s: prompt_changed, the node read %s", machine, id, re.Data)
			s.forgetScreenAnswer(ix)                                                // nothing pressed
			s.fleet.screenProbes.Schedule(machine, sess, s.createScreenInteraction) // the card for what is on screen now
			return err
		}
		s.settleScreenAnswer(ix, re != nil && re.Code == "codex_read_only")
		if err == nil {
			go s.recheckScreen(machine, sess.SessionID, ix.ID)
			if d != nil && d.Held != nil && d.Held.FromSession != "" && r.Option == d.Held.Deny { // declined: the sender is told (#25941)
				go s.relayOrQueue(context.Background(), d.Held.FromSession, heldDeclined(s.hello(context.Background()).Locale, sess, d.Held.HeldSend))
			}
		}
		return err
	}}
	s.ixMapLocked()[id] = p
	s.fleet.mu.Unlock()
	s.record(ix)
	s.fleet.mu.Lock()
	current := s.fleet.interactions[id] == p
	s.fleet.mu.Unlock()
	if !current {
		return
	}
	if ix.TerminalOnly {
		s.tellApps(ix)
		return
	}
	if back && !told && supervisedScreen(ix) && s.restoreRoute(ctx, ix) {
		return // Reconnecting a terminal must not lose a question held by its supervisor.
	}
	if back || d == nil {
		s.show(ix) // back: pushed before the node's connection ended (#4252); no dialog: the real card rings later (#4450)
		if back {
			go s.larkModule().AskBack(ix, resumeGrace)
		}
	} else {
		s.announce(ix)
	}
	if d == nil {
		s.fleet.mu.Lock()
		if s.runCtx().Err() == nil {
			s.fleet.upgrades.Add(1)
			go func() {
				defer s.fleet.upgrades.Done()
				s.upgradeScreenCard(machine, sess.SessionID, id, p)
			}()
		}
		s.fleet.mu.Unlock()
	}
}

func (s *Service) finishScreen(p *pending) {
	if err := s.recordEndOccurrenceStrictBy(p.ix, "cancelled", db.EndedByCleared,
		&proto.Resolution{Dismiss: true, Reason: proto.DismissedCleared}); err != nil {
		s.logf("record screen card withdrawal: %v", err)
	}
	s.finishLogicalInteractionRoute(p.ix.ID)
	s.finished(p)
}

// A restored placeholder inherits the earlier ring. Only an exact match
// consumes the detached mark and inherits delivery to the user. Hold the
// mark for a later upgrade when the dialog is still drawing (#4252, #4979).
// screenBackLocked applies the detached-occurrence rule while the caller holds s.fleet.mu.
func (s *Service) screenBackLocked(machine, session, id string, dialog bool, now time.Time) (back, announced, told bool) {
	return screencard.Back(s.fleet.screenDetached, machine, session, id, dialog, now, resumeGrace)
}

// screenUpgradeEvery: how often, and screenUpgradeFor how long, a screen card made without a dialog it could read
// looks at the screen again (upgradeScreenCard; fleetBook.upgradeEvery / upgradeFor override them).
const screenUpgradeEvery, screenUpgradeFor = 500 * time.Millisecond, 30 * time.Second

// Poll an unreadable placeholder until its dialog appears. Only the original
// occurrence may ring at the deadline. Codex upgrades share the list probe so
// a delayed capture cannot end the card across a gap or a change of turn.
func (s *Service) upgradeScreenCard(machine, session, id string, p *pending) {
	every, span := cmp.Or(s.fleet.upgradeEvery, screenUpgradeEvery), cmp.Or(s.fleet.upgradeFor, screenUpgradeFor)
	end := time.Now().Add(span)
	runCtx := s.runCtx()
	for {
		timer := time.NewTimer(every)
		select {
		case <-runCtx.Done():
			timer.Stop()
			if p.screen == nil {
				s.ringScreenUpgradeIfDue(id, p, end)
			}
			return
		case <-timer.C:
		}
		s.fleet.mu.Lock()
		still := s.fleet.interactions[id] == p
		s.fleet.mu.Unlock()
		if !still {
			return
		}
		cur, ok := s.nodeSession(machine, session)
		if ok && (screencard.Ended(cur) || s.agentArchives.snapshot.Archived(machine, cur)) {
			s.withdrawScreenCards(cur, func(ix proto.Interaction) bool { return ix.ID == id && ix.CreatedAt.Equal(p.ix.CreatedAt) })
			return
		}
		if p.screen != nil {
			if !ok || cur.Agent != "codex" || !screencard.Readable(cur) ||
				!s.fleet.screenProbes.Refresh(runCtx, machine, cur, s.createScreenInteraction) {
				continue
			}
			if s.ringScreenUpgradeIfDue(id, p, end) {
				return
			}
			continue
		}
		if !ok || cur.Status != proto.StatusBlocked {
			return
		}
		ctx, cancel := context.WithTimeout(runCtx, 5*time.Second)
		text, d, owned, err := s.screenDialog(ctx, machine, session)
		cancel()
		if err == nil && (d != nil || owned || screen.LimitAutoContinue(text)) { // a usage-limit wait asks nothing
			s.fleet.mu.Lock()
			same := s.fleet.interactions[id] == p
			if same {
				delete(s.fleet.interactions, id)
				if p.orphaned != nil {
					p.orphaned.Stop()
				}
				p.stopReminderLocked()
			}
			s.fleet.mu.Unlock()
			if same {
				s.finishScreen(p)
				if !owned && d != nil {
					s.fleet.screenProbes.Schedule(machine, cur, s.createScreenInteraction)
				}
			}
			return
		}
		if s.ringScreenUpgradeIfDue(id, p, end) {
			return
		}
	}
}

// ringScreenUpgradeIfDue finishes an expired polling window, including when cancellation wins the final timer select.
// It reports whether the window is over; only the still-current card that never rang is announced.
func (s *Service) ringScreenUpgradeIfDue(id string, p *pending, end time.Time) bool {
	if time.Now().Before(end) {
		return false
	}
	if cur, ok := s.logicalHistory().NodeSessionNoDB(p.ix.MachineID, p.ix.SessionID); ok &&
		(screencard.Ended(cur) || s.agentArchives.snapshot.Archived(p.ix.MachineID, cur)) {
		s.withdrawScreenCards(cur, func(ix proto.Interaction) bool { return ix.ID == id && ix.CreatedAt.Equal(p.ix.CreatedAt) })
		return true
	}
	s.fleet.mu.Lock()
	ring := s.fleet.interactions[id] == p && !p.announced
	p.announced = true
	s.fleet.mu.Unlock()
	if ring {
		s.announce(p.ix)
	}
	return true
}

// screenRecheck: how often, and screenRecheckFor how long, the screen is looked at again after a screen card's
// answer (recheckScreen).
var screenRecheck, screenRecheckFor = 250 * time.Millisecond, 2 * time.Second

// screenAnsweredQuiet: how long after a screen card's answer the same dialog read off the screen is taken for the
// answered one (its keys not landed yet, herdr still calling the agent blocked), not a new question (#4391).
var screenAnsweredQuiet = 5 * time.Second

// answeredScreen holds a card while its answer is in flight and while the keys settle.
type answeredScreen struct {
	screen           *screencard.Presence
	machine, session string
	createdAt        time.Time
	until            time.Time // zero while the request is in flight
	retry            bool      // the dialog was observed again and needs a look after the quiet time
}

// screenHandedBackFor: how long a screen card handed back to the computer is remembered at most (its card's own
// lifetime); a session that stays blocked longer, or a machine that never lists again, does not keep it forever.
const screenHandedBackFor = 24 * time.Hour

// handBackScreenLocked preserves a dialog on the computer after dismissal or a permanent control refusal.
// Callers hold s.fleet.mu.
func (s *Service) handBackScreenLocked(ix proto.Interaction, presence *screencard.Presence) {
	delete(s.fleet.screenAnswered, ix.ID)
	if s.fleet.screenHandedBack == nil {
		s.fleet.screenHandedBack = map[string]screencard.Gone{}
	}
	s.fleet.screenHandedBack[ix.ID] = screencard.NewGone(ix.MachineID, ix.SessionID, time.Now(), presence, false, false)
}

// screenHandedBackLocked applies the hand-back rule while the caller holds s.fleet.mu.
func (s *Service) screenHandedBackLocked(machine, session, id string, dialog bool) bool {
	return screencard.HandedBack(s.fleet.screenHandedBack, machine, session, id, dialog, time.Now())
}

// screenMovedOnLocked: machine's session shows something other than screen card keep (another dialog, none, or it
// is no longer blocked): a dialog answered there and read again later is a new question. Callers hold s.fleet.mu.
func (s *Service) screenMovedOnLocked(machine, session, keep string) {
	for k, a := range s.fleet.screenAnswered {
		if a.machine == machine && a.session == session && k != keep {
			delete(s.fleet.screenAnswered, k)
		}
	}
}

// forgetScreenAnswer releases this occurrence's hold when the dialog changed or the answer failed validation.
func (s *Service) forgetScreenAnswer(ix proto.Interaction) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if a, ok := s.fleet.screenAnswered[ix.ID]; ok && a.createdAt.Equal(ix.CreatedAt) {
		delete(s.fleet.screenAnswered, ix.ID)
	}
}

func (s *Service) settleScreenAnswer(ix proto.Interaction, readOnly bool) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	a, ok := s.fleet.screenAnswered[ix.ID]
	if !ok || !a.createdAt.Equal(ix.CreatedAt) {
		return
	}
	if readOnly {
		s.handBackScreenLocked(ix, a.screen)
		return
	}
	a.until = time.Now().Add(screenAnsweredQuiet)
	s.fleet.screenAnswered[ix.ID] = a
	if a.retry {
		s.retryScreenAfterQuiet(ix.MachineID, ix.SessionID, screenAnsweredQuiet)
	}
}

// screenJustAnsweredLocked holds the same dialog until delivery returns and the quiet time elapses.
// Its first repeat schedules a fresh look after that hold. Callers hold s.fleet.mu.
func (s *Service) screenJustAnsweredLocked(id string, now time.Time) (hold bool, retryIn time.Duration) {
	for k, a := range s.fleet.screenAnswered {
		if !a.until.IsZero() && !now.Before(a.until) {
			delete(s.fleet.screenAnswered, k)
		}
	}
	a, ok := s.fleet.screenAnswered[id]
	if !ok {
		return false, 0
	}
	if !a.retry {
		a.retry = true
		s.fleet.screenAnswered[id] = a
		if !a.until.IsZero() {
			return true, a.until.Sub(now)
		}
	}
	return true, 0
}

func (s *Service) retryScreenAfterQuiet(machine, session string, wait time.Duration) {
	time.AfterFunc(wait, func() {
		if cur, ok := s.nodeSession(machine, session); ok && screencard.Readable(cur) && !screencard.Ended(cur) && !s.agentArchives.snapshot.Archived(machine, cur) {
			s.fleet.screenProbes.Schedule(machine, cur, s.createScreenInteraction)
		}
	})
}

// recheckScreen: after a screen card's answer the agent may ask again at once (the next question of an
// AskUserQuestion, the next permission) while herdr keeps calling it blocked, so no status change makes that card.
// Look again until a dialog that is not the answered one shows (its card is made), the agent works again (a new
// question then comes with its own change to blocked), or another card is up (#751).
func (s *Service) recheckScreen(machine, session, answered string) {
	for end := time.Now().Add(screenRecheckFor); time.Now().Before(end); {
		time.Sleep(screenRecheck)
		cur, ok := s.nodeSession(machine, session)
		if !ok || cur.Status != proto.StatusBlocked {
			return
		}
		s.fleet.mu.Lock()
		asked := false
		for _, p := range s.fleet.interactions {
			asked = asked || p.ix.MachineID == machine && p.ix.SessionID == session
		}
		s.fleet.mu.Unlock()
		if asked {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, d, owned, err := s.screenDialog(ctx, machine, session)
		cancel()
		if err != nil || owned {
			return
		}
		// No dialog (the screen between two) or the answered one (the keys not landed yet): look again.
		if d != nil && "scr_"+machine+"_"+session+"_"+d.Rev != answered {
			s.fleet.screenProbes.Schedule(machine, cur, s.createScreenInteraction)
			return
		}
	}
}

// screenDialog asks the node for the full prompt and its answer-checked revision.
func (s *Service) screenDialog(ctx context.Context, machine, session string) (string, *screen.Dialog, bool, error) {
	return screencard.ReadDialog(func(out any) error {
		return s.nodeCall(ctx, machine, "session.screen", map[string]any{"session_id": session, "lines": screen.DialogLines, "dialog": true}, out)
	}, func() i18n.Lang { return s.lang(ctx) })
}

// screenCardCodexWait and screenCardHookWait give runtime approval hooks a head start (TestMain shortens them).
var screenCardCodexWait, screenCardHookWait = 3 * time.Second, 1500 * time.Millisecond

// heldDeclined is the notice for the conversation whose message to Agent sess the owner declined on its card (#25941).
func heldDeclined(locale string, sess proto.Session, h dialogwire.HeldSend) relayMsg {
	text := prompts.RenderRelayRefused(prompts.RelayRefused{Language: answerLanguage(locale), Tool: "agent_send", ID: sess.SessionID,
		Title: agentLabel(sess), Code: "owner_declined", Excerpt: clip(oneLine(h.Text), 120)})
	return relayMsg{From: sess.SessionID, FromTitle: agentLabel(sess), Tool: relayRefusedTool, Text: text, At: time.Now().UTC()}
}
