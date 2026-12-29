package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/trackdispatch"
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionorigin"
	"github.com/nwverse/persona/server/internal/transcript"
)

// When a "finished" push is worth sending (docs/server/server.md "Push"), and the pushes of the cards. Borrowed from Ovis
// (github.com/devswha/ovis, server/push.ts, MIT): a push is for someone away from the computer, so
//   - wait a while after the turn ends; if the agent resumes, or the user looks at it (herdr idle, or opened in the
//     app), nothing is sent;
//   - only turns that took a while are worth it ("long"); a quick answer is read where it was asked;
//   - background tasks and subagents still running mean the work is not done: hold, and push once when the turn that
//     follows their reports ends.
// The manager decides; the hub delivers (notify.request): each device picks what it wants (its NotifyPrefs), the
// timings are hub.json "notify" (hello's notify).

// fleetTimings are hello's notify timings with their defaults.
type fleetTimings assistantwire.NotifyTimings

func (s *Service) notifyTimings() fleetTimings {
	return fleetTimings(s.hello(context.Background()).Notify)
}

func msOr(ms int64, def time.Duration) time.Duration {
	if ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return def
}

func (t fleetTimings) doneDelay() time.Duration { return msOr(t.DoneDelayMS, 60*time.Second) }
func (t fleetTimings) longTurn() time.Duration  { return msOr(t.LongTurnMS, 60*time.Second) }
func (t fleetTimings) backgroundHold() time.Duration {
	return msOr(t.BackgroundHoldMS, donealert.DefaultBackgroundHold)
}
func (t fleetTimings) hookTimeout() time.Duration { return msOr(t.HookTimeoutMS, 30*time.Minute) }

func (s *Service) noteStop(machine, sid string, p map[string]any) {
	event, _ := p["event"].(string)
	sig, _ := p["stop_sig"].(string)
	s.fleet.done.NoteHook(machine, sid, event, sig)
}

// notifyFinished decides, after the delay, whether this end of a turn is worth a push and to which devices. The delay
// is a timer: a goroutine asleep through it would hold a stack per pending turn end (#2472).
func (s *Service) notifyFinished(machine, id string, gen int, end supervisionEnd) {
	end.resolved(func(done supervisionEnd) {
		if !done.retained && !done.interrupted && done.hold.receipt != nil {
			go s.remedyFinishedStarts(context.Background(), done)
		}
	})
	t := s.notifyTimings()
	s.fleet.delayer.arm(t.doneDelay(), func() {
		end.resolved(func(done supervisionEnd) { s.notifyFinishedNow(machine, id, gen, t, done) })
	})
}

// notifyFinishedNow is notifyFinished once its delay is over, with the timings it was read with.
func (s *Service) notifyFinishedNow(machine, id string, gen int, t fleetTimings, end supervisionEnd) {
	if s.meetingHooks().JustMeNow(machine, id) {
		// A Just me turn: never on a screen but the meeting page (meeting_justme.go). Over all the same unless its
		// background work goes on (the turn that work's report wakes keeps the mark): its start and its hold are not
		// the next turn's (#4133).
		if sess, ok := s.decoratedSession(machine, id); !ok || sess.Status != proto.StatusWorking && !backgroundRunning(sess) {
			if start, dropped := s.fleet.done.Drop(machine+"/"+id, gen); dropped {
				s.fleet.done.ConsumeReportTurn(id, start)
			}
		}
		return
	}
	sess, ok := s.decoratedSession(machine, id)
	if ok && donealert.ChildrenRunning(sess, func(keep func(*proto.Session) bool) []proto.Session {
		running, _ := s.nodeSessionsWhere(machine, keep)
		return running
	}, backgroundRunning) {
		// Only the completion decision uses this copy; session state and reports stay intact.
		sess.Background = append([]proto.BackgroundTask{{ID: "completion-children", Kind: proto.BackgroundTaskKindAgent}}, sess.Background...)
	}
	if ok && limitTakenUp(sess, time.Now()) {
		// A usage limit stopped it until the reset, and its CLI or the manager goes on with it then (limitwait): the
		// work did not finish, and nothing is the user's to do. The turn stays followed, so the end after the reset is
		// the one pushed, timed from this start. One nothing takes up is pushed below, as a usage limit (doneAlert).
		return
	}
	if ok && !sess.Assistant && sess.Status != proto.StatusWorking && !sess.QuietEnd() { // a turn with nothing to say came to nothing
		s.kbAgentDone(machine, sess)
	}
	start, seen := s.fleet.done.StartOf(machine+"/"+id), sess.QuietEnd() || donealert.TurnSeen(sess, s.seenAt(machine, id))
	if ok && !donealert.CompletionChild(sess) {
		receiptSuppressed := s.muted(machine, id) || seen || s.quietSession(machine, id) || s.meetingHooks().JustMeNow(machine, id) ||
			s.isInboxAgent(id) || s.channelAnsweredPush(id) || s.isAside(context.Background(), id) || chatBridgeFinish(sess) ||
			(sess.IsAgentIntroduced() && s.hideAgentIntroducedUnread(context.Background()))
		s.maybeExternalReceipt(context.Background(), machine, id, start,
			sess.Status == proto.StatusWorking || backgroundRunning(sess), receiptSuppressed)
	}
	if ok && sess.Work != nil && sess.Work.Phase == proto.WorkBlocked && (!sess.Work.WakeAt.IsZero() || sess.Work.InteractionID != "") {
		return // the Agents business goes on with it ("Continue", a wake), or its card already rang
	}
	// An inbox agent's result is the draft in the inbox; a turn asked for through the bot is answered there; a quiet
	// task's is told in the main conversation (taskTurnEnded, #1731).
	// The turn is over all the same: its start and its report mark are not the next turn's (#4133).
	// A side chat's answer is read in the panel it was asked in, beside its conversation: never pushed (assistant/aside).
	if !ok || s.isInboxAgent(id) || s.channelAnsweredPush(id) || s.quietSession(machine, id) || s.isAside(context.Background(), id) {
		// Background work still running: the turn its reports start is this one's end (as settle holds it).
		if !ok || sess.Status != proto.StatusWorking && !backgroundRunning(sess) {
			s.clearAutopullQuietTurn(machine, id)
			s.clearAutopullReplenishTurn(machine, id)
			if start, dropped := s.fleet.done.Drop(machine+"/"+id, gen); dropped {
				s.fleet.done.ConsumeReportTurn(id, start) // used up, as by a turn settle drops
			}
		}
		return
	}
	verdict, took := s.fleet.done.SettleTurn(machine+"/"+id, id, gen, sess, donealert.TurnSeen(sess, s.seenAt(machine, id)), s.muted(machine, id), time.Now(), t.backgroundHold())
	if verdict == donealert.FinishHold {
		s.autopull.HoldQuietTurn(s.autopullCanonMachine(machine), id)
		return // background work still running: its mark waits for how it ends
	}
	released := end.retained && (verdict != donealert.FinishStale || !sess.WokeByTask)
	if released {
		end.retained = false
		var err error
		end.hold, err = s.takeSupervisionHold(context.Background(), end, end.hold.At)
		if err != nil {
			end.resolved(func(done supervisionEnd) { go s.remedyFinishedStarts(context.Background(), done) })
			return
		}
	}
	if verdict == donealert.FinishStale {
		s.autopull.ClearStaleTurns(s.autopullCanonMachine(machine), id)
		return // superseded by a newer turn or state change
	}
	// A supervision turn about a failed start ended: what it left of the start ends too (start_remedy.go, #2570).
	current := s.endedSupervisionMatches(context.Background(), id, end)
	if released || current && end.hold.receipt == nil {
		end.resolved(func(done supervisionEnd) { go s.remedyFinishedStarts(context.Background(), done) })
	}
	if !current {
		end.hold = supervisionHold{}
	}
	// "Only long-running turns" is for turns the user started: a quick answer is read where it was asked. A morning briefing or a task notice
	// has nobody waiting for it; a quick one was never pushed and the user had to go and look (#3438). The mark is
	// used up by this turn whether it is pushed or dropped (notify_user, seen, muted): left over, the user's own next
	// turn took it.
	report := s.fleet.done.ConsumeReportTurn(id, start)
	// A turn woken by internal idle-direction autopull during quiet hours suppresses every non-P0
	// turn-end push and chat copy (normal finish, unconfirmed relay hold, or failed/cut-off turn).
	s.clearAutopullReplenishTurn(machine, id)
	if s.autopull.ConsumeQuietTurn(s.autopullCanonMachine(machine), id) {
		return
	}
	if verdict != donealert.FinishPush {
		if donealert.CompletionChild(sess) {
			s.logf("assistant: completion suppressed for child %s/%s (parent=%s root=%s)", machine, id, sess.ParentSessionID, sess.RootSessionID)
		}
		return
	}
	long := t.longTurn()
	if report || sess.Assistant && strings.TrimSpace(sess.TurnError) != "" {
		long = 0 // a failed assistant turn is pushed however quick it was, as other failures are (#4669)
	}
	// Opt-in quiet mode for Agent-introduced sessions (#19545): silence normal finished pushes while keeping Needs you
	// cards, unanswered questions and failures visible.
	if sess.IsAgentIntroduced() && s.hideAgentIntroducedUnread(context.Background()) {
		if failed, blocked := doneAlertState(sess); !failed && !blocked && !sess.AwaitsReply {
			return
		}
	}
	// The own conversation of a scheduled task that pushes only what its runs send, finished normally (#2396): its
	// news, if any, went out with notify_user. Decided after settle, not as a push: a turn held for its background
	// work stays followed, and the wake that ends it is judged on its own (an error there is pushed).
	if s.quietTaskFinish(sess) || s.schedule().QuietTaskOwnFinish(context.Background(), sess) || s.schedule().QuietScheduledInput(context.Background(), machine, sess) {
		return
	}
	// A scheduled run that ended as nothing to report (schedule_run_quiet, #20495), whatever its task's push.
	if _, quiet := s.schedule().QuietRunTurn(context.Background(), machine, sess); quiet {
		return
	}
	// A session a Lark chat bridge hosts, finished normally (#8592): the bridge posted its answer in the topic it was
	// asked in, so a push and a Lark card would say it a second time, as for a turn asked through the bot
	// (channelAnsweredPush). An error, a cut-off, a stuck turn or a usage limit is pushed as ever. The to-do's own topic
	// still gets its line.
	if chatBridgeFinish(sess) {
		s.threadAgentDone(machine, sess)
		return
	}
	// A turn a follow-up (supervision) message started, finished normally (#3124): what the user needs to know went out with notify_user.
	if assistantwire.SupervisedFinish(sess, !end.hold.At.IsZero()) {
		return
	}
	if s.conversationAttention().SilentReaction(context.Background(), machine, sess) || s.quietBackgroundReply(machine, sess) || !donealert.BotTurnOwnerPrompted(sess, machine, s.call) {
		return
	}
	if s.fleet.done.FinishedDuplicate(machine, sess) {
		return
	}
	// An Agent's turn on a supervised task (#8270): its supervisor follows the stop up (the done judge, supervision
	// signals) and tells the owner what is theirs (notify_user, ask_user and the decision push, the conclusion card), so
	// the turn's own push and Feishu card would only say it again, as a quiet task's would (#1731). A failed or cut-off
	// turn neither: the supervisor hears of it as an interruption. The to-do's own topic still gets its line.
	if s.supervisedTurn(machine, id, start) ||
		(!sess.Assistant && sess.State != proto.StateNeedsYou && !sess.AwaitsReply && s.supervisedSessionDigested(machine, id)) {
		s.threadAgentDone(machine, sess)
		return
	}
	place := s.pushPlace(machine, sess)
	// Decided once on the words the push would carry (exitPolicy), for the push and its Feishu card alike.
	bg, l, space := context.Background(), s.lang(context.Background()), spaceOf(sess)
	head, text := doneAlertIn(l, sess, false)
	// Marked before a redaction rewrites the words: a question, a cut-off (⚠️) or a blocked (⏳) turn is the owner's.
	needsOwner := sess.AwaitsReply || sess.State == proto.StateNeedsYou || strings.HasPrefix(head, "⚠️") || strings.HasPrefix(head, "⏳")
	if report && strings.HasPrefix(head, "⚠️") && s.briefOf(id) != nil && !s.trackPolicy(bg, space).Redacts() {
		return // the scheduled-run watcher sends the one fixed-facts fallback, not this model error
	}
	redact := s.exitPolicy(bg, head+"\n"+text, id, space).Redacts()
	if redact {
		if floor, _ := s.trackFloor(bg, space); slices.Contains(floor, categoryHealth) {
			head, text = doneAlertIn(l, sess, true) // as the health space always said
		} else {
			head, text = s.redactedNotice(bg, l, space)
		}
	}
	if report && strings.HasPrefix(head, "⚠️") && s.briefOf(id) != nil {
		return // the scheduled-run watcher sends the one fixed-facts fallback, not this model error
	}
	briefing := s.retainedBriefingRunner()
	var receipt string
	// A routine with facts says the counts it worked out (briefing.go) when it ended normally and asks nothing: a question
	// is what the owner acts on, and a conversation of a space that redacts says only that there is news.
	if !strings.HasPrefix(head, "⚠️") && !strings.HasPrefix(head, "⏳") && !sess.AwaitsReply && !redact {
		counts, key, suppress := briefing.ClaimPush(id, string(l), report)
		if suppress {
			return
		}
		receipt = key
		if counts != "" {
			text = counts
		}
	}
	notifID := "ntf_" + randomHex(8)
	var recorded func(ctx context.Context, res NotifyResult, err error) // set for a scheduled task's conversation
	if s.taskSessionRep(machine, id) {
		entry := notificationEntry{
			id:         notifID,
			kind:       assistantwire.NotificationKindRoutinePush,
			source:     "routine_done",
			title:      head,
			body:       text,
			machineID:  machine,
			sessionID:  id,
			space:      space,
			spaceKnown: true, // the conversation is listed: its space is told
			at:         time.Now(),
			needsOwner: needsOwner,
		}
		if run, ok := s.notifyLog().RunForSession(bg, machine, id, start, time.Now().UTC()); ok {
			entry.runID = run.ID
			entry.taskID = run.RefID
			entry.taskTitle = run.Title
			if st := assistantwire.NotificationRunStatus(run.Status); st.Valid() && !run.Phase.Unresolved() {
				entry.runStatus = st
			}
		}
		// Recorded when the hub has answered, with its answer: a push the hub refused or never got is no notification
		// the owner was sent, and a quiet hold shows as held (what the recently notified line and the list say).
		recorded = func(ctx context.Context, res NotifyResult, err error) {
			entry.held, entry.heldReason = res.Held, res.Reason
			if err != nil {
				entry.deliveryFailed, entry.deliveryReason = true, err.Error()
			}
			s.recordNotification(ctx, entry)
		}
	}
	s.deliverCardThen("", Notification{ID: notifID, Kind: assistantwire.NotifyDone, DeviceID: machine, Subtitle: place, SessionID: id, Title: head,
		Body: text, TookMS: took.Milliseconds(), LongMS: long.Milliseconds(), ScheduledBriefing: receipt != ""}, briefing.ObservePush(receipt, recorded))
	// The same finished turn's one Feishu card (#4674); the sender re-checks the pushes switch and the conversations
	// with their own Feishu path (main, scheduled task, health).
	go s.feishuAgentDone(machine, sess, head, text, place, redact)
	// And the topic of the todo this agent works on, if it has one (the same decision again, not a second one).
	s.threadAgentDone(machine, sess)
}

func (s *Service) quietBackgroundReply(machine string, sess proto.Session) bool {
	if !scheduledrun.QuietBackgroundReplyEligible(sess) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cfg := s.settings(ctx)
	isMain := sess.SessionID != "" && sess.SessionID == cfg.Main
	strictMain := isMain && cfg.mainBackgroundToNotifications()
	foldRelay := isMain && (settings.RoutineRelayPushQuietEffective(cfg.RoutineRelayPushQuiet, cfg.FoldRoutineRelayReplies, cfg.MainBackgroundFolded) || strictMain)
	// Only the native agents reliably distinguish an empty turn from a service failure. A different runtime
	// can skip an alert only for an opted-in relay with an actual successful answer in its transcript.
	knownFinish := assistantwire.SupervisedFinish(sess, true)
	if !knownFinish && !foldRelay {
		return false
	}
	type quietPage struct {
		Items    []proto.Item `json:"items"`
		HasMore  bool         `json:"has_more"`
		History  string       `json:"history"`
		Partial  bool         `json:"partial"`
		Fallback bool         `json:"fallback"`
	}
	var page quietPage
	if err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": sess.SessionID, "turns": 2, "lazy_images": true}, &page); err != nil || page.Partial || page.Fallback {
		return false
	}
	items, hasMore := scheduledrun.FetchQuietBackgroundItems(page.Items, page.HasMore, page.History, strictMain, func(beforeSeq int) ([]proto.Item, bool, string, bool, error) {
		var earlier quietPage
		err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": sess.SessionID, "turns": 2, "before_seq": beforeSeq, "lazy_images": true}, &earlier)
		return earlier.Items, earlier.HasMore, earlier.History, earlier.Partial || earlier.Fallback, err
	})
	return scheduledrun.QuietReplyBoundToSession(sess, items, strictMain) &&
		transcript.QuietBackgroundReplyWithHistory(items, hasMore, knownFinish, foldRelay, strictMain) &&
		scheduledrun.QuietReplyMatchesSession(sess, strictMain, func() (proto.Session, bool) { return s.session(ctx, machine, sess.SessionID) })
}

// pushPlace is a push's subtitle for sess on machine: "机器 · 空间 › 标签" without the parts it lacks (a tab named by
// its number is left out).
func (s *Service) pushPlace(machine string, sess proto.Session) string {
	place := s.machineName(machine)
	if sess.SpaceName != "" {
		place += " · " + sess.SpaceName
		if sess.SlotName != "" && sess.SlotName != fmt.Sprint(sess.SlotIndex) {
			place += " › " + sess.SlotName
		}
	}
	return place
}

// doneAlert is the title and body of the push for sess's finished turn, in l, a conversation of any space redacted
// (fail closed: no registry here).
func doneAlert(l i18n.Lang, sess proto.Session) (head, text string) {
	return doneAlertIn(l, sess, spaceOf(sess) != "")
}

// doneAlertState classifies a finished turn as failed or blocked in lockstep with doneAlertIn.
func doneAlertState(sess proto.Session) (failed, blocked bool) {
	return donealert.State(sess, replyAsk(sess), turnrecovery.CleanWorkerProcessExit(sess))
}

// doneAlertIn is doneAlert with whether sess's space redacts (redact) decided by the caller.
func doneAlertIn(l i18n.Lang, sess proto.Session, redact bool) (head, text string) {
	return donealert.In(l, sess, redact, replyAsk(sess), interruptedSummary, turnrecovery.CleanWorkerProcessExit(sess))
}

// kbAgentDone tells the knowledge base an agent finished a turn (its projects' timelines get what it came to).
func (s *Service) kbAgentDone(machine string, sess proto.Session) {
	if strings.TrimSpace(sess.LastText) == "" {
		return
	}
	s.knowledge.AgentTurn(context.Background(), assistantwire.KBAgentTurn{MachineID: machine, SessionID: sess.SessionID, Cwd: sess.Cwd,
		Title: sess.Title, Line: workLogLine(sess)})
}

// linkRangWait bounds how long a card waits for Persona Link before pushing to the phone as usual.
const linkRangWait = 2 * time.Second

// notifyInteraction waits for Persona Link confirmation before marking a covered card's push LinkCovered.
func (s *Service) notifyInteraction(ix proto.Interaction, machine string, covered bool) {
	s.notifyInteractionAt(ix, machine, covered, "", "", "")
}

// notifyInteractionAt is notifyInteraction with a push level, related key, and optional escalation why_owner ("": derived).
func (s *Service) notifyInteractionAt(ix proto.Interaction, machine string, covered bool, level, key, whyOwner string) {
	s.notifyInteractionWithEscalation(ix, machine, covered, level != "" || key != "" || whyOwner != "", level, key, whyOwner)
}

// notifyInteractionWithEscalation records the push so reminders retain the occurrence and escalation metadata.
func (s *Service) notifyInteractionWithEscalation(ix proto.Interaction, machine string, covered, escalated bool, level, key, whyOwner string) {
	s.fleet.cards.NotePushed(ix)
	src := s.inputCardSourceWithWhy(ix, escalated, whyOwner) // a level, key, whyOwner or persisted escalation: ask_route rang it (card_layers.go)
	if level == "" {
		level = cardPushLevel(ix)
		if ix.ToolName != cardAskUser {
			// The owner-turn source is Service ask state, not part of proto.Interaction. Keep such six-class cards P0.
			if cat := cardCategoryOf(src); cat >= cardCatDirection && cat <= cardCatInPerson {
				level = assistantwire.LevelP0
			}
		}
	}
	n := Notification{Kind: assistantwire.NotifyInput, DeviceID: ix.MachineID, Subtitle: machine, SessionID: ix.SessionID,
		Interaction: &ix, Level: level, RelatedKey: key}
	s.notifs.pushes.Go(func() {
		if covered && s.devs != nil {
			n.LinkCovered = s.devs.LinkRang(s.runCtx(), ix.ID, linkRangWait)
		}
		s.sendCard(src, n, nil)
	})
}

func (s *Service) deliver(n Notification)                    { s.deliverCard("", n) }
func (s *Service) deliverCard(source string, n Notification) { s.deliverCardThen(source, n, nil) }

// deliverCardThen delivers a push asynchronously and invokes after with the hub's result.
func (s *Service) deliverCardThen(source string, n Notification, after func(ctx context.Context, res NotifyResult, err error)) {
	if !trackdispatch.CardPush(n) && n.CardID == "" && n.Interaction == nil && n.Level != assistantwire.LevelP0 && s.autopullQuietTurnActive(n.DeviceID, n.SessionID) {
		if after != nil {
			after(context.Background(), NotifyResult{Held: true, Reason: autopullQuietHeldReason}, nil)
		}
		return
	}
	s.notifs.pushes.Go(func() { s.sendCard(source, n, after) })
}

// sendCard runs inside the original admission, including when LinkRang outlasts shutdown's cutoff.
func (s *Service) sendCard(source string, n Notification, after func(context.Context, NotifyResult, error)) {
	if n.ID == "" {
		n.ID = "ntf_" + randomHex(8)
	}
	if source == "" && n.Kind == assistantwire.NotifyDone {
		source = cardAgentDone
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s.notifyGate().CapPush(ctx, &n) // a track's push_cap; never a card's
	n.GateClass = cardGateClass(source, n)
	owner := s.supervisingOwner(ctx, n)
	notifyCtx := withCardLedger(ctx, cmp.Or(source, cardUntagged), owner)
	res, err := s.hub.NotifyRequest(notifyCtx, NotifyRequest{Notification: n})
	if n.Interaction != nil && n.Interaction.ToolName == proto.SecretHandoffTool {
		s.noteHandoffPush(n.Interaction.ID, res, err) // what an expired hand-off says (secret_handoff.go)
	}
	if err != nil {
		s.logf("assistant: push: %v", err)
	} else {
		// Off the caller's way, no lock of theirs is held: the owner may be read from the to-dos.
		s.noteCardOwnerResult(notifyCtx, source, owner, n.ID, res)
	}
	if after != nil {
		after(ctx, res, err)
	}
}

// quietTaskConversation: session is the own conversation of a scheduled task that pushes only what its runs send
// (TaskView.Push, #2396), as the last snapshot has the tasks. By the session alone: an assistant conversation's id is
// unique, and a machine id from an older alias would miss it.
func (s *Service) quietTaskConversation(session string) bool {
	r := &s.fleet.rep
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, t := range r.tasks {
		if t.Push == assistantwire.PushAsked && t.RunSessionID != "" && t.RunSessionID == session {
			return true
		}
	}
	return false
}

// mainSessionRep says whether session is the main conversation as the last snapshot's profile has it (the manager's
// copy of the assistant settings).
func (s *Service) mainSessionRep(machine, session string) bool {
	r := &s.fleet.rep
	r.mu.RLock()
	p := r.profile
	r.mu.RUnlock()
	return p != nil && p.Main == session && p.MainRouteMachine() == machine
}

// taskSessionRep says whether session is a scheduled task's own conversation as the last snapshot has it, whatever
// the task's push mode: the pushes mirror owns those turns.
func (s *Service) taskSessionRep(machine, session string) bool {
	r := &s.fleet.rep
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, t := range r.tasks {
		if t.RunSessionID == session && t.RunMachineID == machine {
			return true
		}
	}
	return false
}

// supervisedTurn: the turn agent machine/session started at start was work on a supervised task (#8270): the agent
// works on an open to-do with a supervisor (its ledger: handed out by the main conversation, a leader, a task leader or
// another conversation that supervises what it hands out, followed up by the background supervisor, or taken in with
// agent_supervise; supervise.go), or on one that was closed since the turn started (accepted, cancelled or judged
// while the push waited for its delay). An agent that works on an open to-do nobody supervises is not, whatever it
// worked on before.
func (s *Service) supervisedTurn(machine, session string, start time.Time) bool {
	if s.ensureTodosLoaded(context.Background()) != nil {
		return false // the to-dos cannot be read: pushed as ever
	}
	key := [2]string{s.canonical(machine), session}
	supervised := func(t *Todo) bool { return t.Supervision != nil && t.Supervision.Supervisor != "" }
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	if t := s.todos.todos[s.todos.activeBySession[key]]; t != nil && t.DoneAt == nil {
		return supervised(t)
	}
	for _, t := range s.todos.todos {
		if t.DoneAt == nil || start.IsZero() || t.DoneAt.Before(start) || !supervised(t) {
			continue
		}
		for _, a := range t.Agents {
			if a.MachineID == key[0] && a.SessionID == key[1] && a.ReleasedAt == nil && a.DismissedAt == nil {
				return true
			}
		}
	}
	return false
}

// chatBridgeFinish: sess runs in a Lark chat bridge (sessionorigin.ChatBridge: its own pane, the Agents rows' "Lark
// group", or a pane of the herdr session it runs its agents in, #8845), which answers in the topic the turn was asked
// in, and its turn ended normally (assistantwire.NormalFinish, the host reporting no failure of its own). Only on
// agents whose runtime capabilities report turn failures on the session (assistantwire.SupportsChatBridgeFinish);
// another agent's is pushed as ever.
func chatBridgeFinish(sess proto.Session) bool {
	if !sessionorigin.ChatBridge(sess) {
		return false
	}
	return assistantwire.SupportsChatBridgeFinish(sess.Agent) && assistantwire.NormalFinish(sess)
}

// quietTaskFinish: sess's finished turn is not pushed: a quiet task's own conversation (quietTaskConversation) that
// may go unpushed now (assistantwire.QuietTaskFinish: an agent reporting turn errors, not the main conversation, a normal finish).
func (s *Service) quietTaskFinish(sess proto.Session) bool {
	r := &s.fleet.rep
	r.mu.RLock()
	p := r.profile
	r.mu.RUnlock()
	if p == nil {
		return false // the assistant's settings (its main conversation) not known yet: pushed as ever
	}
	return s.quietTaskConversation(sess.SessionID) && assistantwire.QuietTaskFinish(sess, p.Main)
}

// turnDelayer owns the delayed callbacks of turn ends. It is shared by the finished-push decision and Agents turn
// triage, which each arm their own callback. The timer table and WaitGroup are here so a fixture can stop pending
// timers and drain a running callback; it holds no turn state and is not a general scheduling framework.
type turnDelayer struct {
	mu      sync.Mutex
	stopped bool
	timers  map[*time.Timer]struct{}
	runs    sync.WaitGroup
}

// arm schedules run after delay unless the fixture stopped the delayer. The run deletes its timer and releases the
// WaitGroup itself when it fires.
func (d *turnDelayer) arm(delay time.Duration, run func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped {
		return
	}
	d.runs.Add(1)
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		d.mu.Lock()
		delete(d.timers, timer)
		d.mu.Unlock()
		defer d.runs.Done()
		run()
	})
	if d.timers == nil {
		d.timers = map[*time.Timer]struct{}{}
	}
	d.timers[timer] = struct{}{}
}

func (end supervisionEnd) resolved(use func(supervisionEnd)) {
	if end.waiting != nil {
		end.waiting.Then(func(done supervisionEnd) { done.resolved(use) })
		return
	}
	if commit := end.hold.commit; commit != nil {
		end.hold.commit = nil
		commit.Then(func(bool) { use(end) })
		return
	}
	use(end)
}
