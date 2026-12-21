package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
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
	return msOr(t.BackgroundHoldMS, 120*time.Minute)
}
func (t fleetTimings) hookTimeout() time.Duration { return msOr(t.HookTimeoutMS, 30*time.Minute) }

func (s *Service) noteStop(machine, sid string, p map[string]any) {
	event, _ := p["event"].(string)
	sig, _ := p["stop_sig"].(string)
	s.fleet.stopSigs.NoteHook(machine, sid, event, sig)
}

// notifyFinished decides, after the delay, whether this end of a turn is worth a push and to which devices. The delay
// is a timer: a goroutine asleep through it would hold a stack per pending turn end (#2472).
func (s *Service) notifyFinished(machine, id string, gen int, end supervisionEnd) {
	t := s.notifyTimings()
	s.afterTurnCompletion(t.doneDelay(), func() { s.notifyFinishedNow(machine, id, gen, t, end) })
}

// afterTurnCompletion owns a delayed completion so a fixture can stop one still pending and drain one already running
// before its log and store close. fleet.mu closes the Add/Wait teardown window, as it does for screen upgrades.
func (s *Service) afterTurnCompletion(delay time.Duration, run func()) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if s.fleet.completionStopped {
		return
	}
	s.fleet.completionRuns.Add(1)
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		s.fleet.mu.Lock()
		delete(s.fleet.completionTimers, timer)
		s.fleet.mu.Unlock()
		defer s.fleet.completionRuns.Done()
		run()
	})
	if s.fleet.completionTimers == nil {
		s.fleet.completionTimers = map[*time.Timer]struct{}{}
	}
	s.fleet.completionTimers[timer] = struct{}{}
}

// notifyFinishedNow is notifyFinished once its delay is over, with the timings it was read with.
func (s *Service) notifyFinishedNow(machine, id string, gen int, t fleetTimings, end supervisionEnd) {
	if s.justMeNow(machine, id) {
		// A Just me turn: never on a screen but the meeting page (meeting_justme.go). Over all the same unless its
		// background work goes on (the turn that work's report wakes keeps the mark): its start and its hold are not
		// the next turn's (#4133).
		if sess, ok := s.decoratedSession(machine, id); !ok || sess.Status != proto.StatusWorking && !backgroundRunning(sess) {
			if start, dropped := s.turnsBook().Drop(machine+"/"+id, gen); dropped {
				s.reportTurn(id, start)
			}
		}
		return
	}
	sess, ok := s.decoratedSession(machine, id)
	if ok && s.completionChildrenRunning(machine, sess) {
		// Only the completion decision uses this copy; session state and reports stay intact.
		sess.Background = append([]proto.BackgroundTask{{ID: "completion-children", Kind: proto.BackgroundTaskKindAgent}}, sess.Background...)
	}
	if ok && limitTakenUp(sess, time.Now()) {
		// A usage limit stopped it until the reset, and its CLI or the manager goes on with it then (limitwait): the
		// work did not finish, and nothing is the user's to do. The turn stays followed, so the end after the reset is
		// the one pushed, timed from this start. One nothing takes up is pushed below, as a usage limit (doneAlert).
		return
	}
	if ok && !sess.Assistant && sess.Status != proto.StatusWorking {
		s.kbAgentDone(machine, sess)
	}
	start, seen := s.turnsBook().StartOf(machine+"/"+id), sess.Archived || agentState(sess, s.seenAt(machine, id)) == proto.StateIdle
	if ok && !donealert.CompletionChild(sess) {
		receiptSuppressed := s.muted(machine, id) || seen || s.quietSession(machine, id) || s.justMeNow(machine, id) ||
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
			if start, dropped := s.turnsBook().Drop(machine+"/"+id, gen); dropped {
				s.reportTurn(id, start) // used up, as by a turn settle drops
			}
		}
		return
	}
	s.fleet.mu.Lock()
	pushed := time.Since(s.fleet.notified[id]) < 3*time.Minute // the assistant already pushed what matters (notify_user)
	s.fleet.mu.Unlock()
	verdict, took := s.turnsBook().Settle(machine+"/"+id, gen, sess, sess.Archived || agentState(sess, s.seenAt(machine, id)) == proto.StateIdle, s.muted(machine, id), pushed, time.Now(), t.backgroundHold())
	if verdict == donealert.FinishHold {
		s.autopull.HoldQuietTurn(s.autopullCanonMachine(machine), id)
		return // background work still running: its mark waits for how it ends
	}
	if verdict == donealert.FinishStale {
		s.autopull.ClearStaleTurns(s.autopullCanonMachine(machine), id)
		return // superseded by a newer turn or state change
	}
	// A supervision turn about a failed start ended: what it left of the start ends too (start_remedy.go, #2570).
	if end.retained {
		end.hold, _ = s.clearSupervisionHold(context.Background(), end.key, end.hold.At)
	}
	if s.endedSupervisionMatches(context.Background(), id, end) {
		go s.remedyFinishedStarts(context.Background(), end)
	} else {
		end.hold = supervisionHold{}
	}
	// "Only long-running turns" is for turns the user started: a quick answer is read where it was asked. A morning briefing or a task notice
	// has nobody waiting for it; a quick one was never pushed and the user had to go and look (#3438). The mark is
	// used up by this turn whether it is pushed or dropped (notify_user, seen, muted): left over, the user's own next
	// turn took it.
	report := s.reportTurn(id, start)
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
	if s.quietBackgroundReply(machine, sess) {
		return
	}
	if s.finishedDuplicate(machine, sess) {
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
	if report && strings.HasPrefix(head, "⚠️") && s.briefOf(id) != nil && !s.trackPolicy(bg, space).Redact {
		return // the scheduled-run watcher sends the one fixed-facts fallback, not this model error
	}
	redact := s.exitPolicy(bg, head+"\n"+text, id, space).Redact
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
	if links := s.consumeSideSupervisionLinks(id); len(links) > 0 && !redact {
		var missing []string
		for _, link := range links {
			if link != "" && !strings.Contains(text, link) {
				missing = append(missing, link)
			}
		}
		if len(missing) > 0 {
			if text != "" {
				text += "\n"
			}
			text += strings.Join(missing, "\n")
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
	foldRelay := isMain && ((cfg.foldRoutineRelayReplies() && quietOn(cfg.MainBackgroundFolded)) || strictMain)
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

// reportSlack is how long before its turn started a scheduled run or notice may have been sent (the node starts the
// turn after the send is answered, a resumed conversation a little later).
const reportSlack = 2 * time.Minute

// noteReportTurn: a scheduled run or a task notice was just sent into conversation session; the turn it starts is
// pushed whatever its length (the device's "Finished" push off still means no push).
func (s *Service) noteReportTurn(session string) {
	if session == "" {
		return
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if s.fleet.reportSent == nil {
		s.fleet.reportSent = map[string]time.Time{}
	}
	now := time.Now()
	for k, at := range s.fleet.reportSent {
		if now.Sub(at) > time.Hour {
			delete(s.fleet.reportSent, k)
		}
	}
	s.fleet.reportSent[session] = now
}

// reportLead is how long after the turn started its send may still be noted (a new conversation is working before
// startConversation returns).
const reportLead = 30 * time.Second

// reportTurn: the turn of session that started at start is one noteReportTurn marked; the mark is used up. A mark
// made after the turn started is for the next turn (the message waits behind this one, a turn of the user's) and is
// kept; a later turn the user starts goes by the device's setting again.
func (s *Service) reportTurn(session string, start time.Time) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	at, ok := s.fleet.reportSent[session]
	switch {
	case !ok || start.IsZero():
		return false
	case at.After(start.Add(reportLead)):
		return false // sent during this turn: it starts the next one
	case at.Before(start.Add(-reportSlack)):
		delete(s.fleet.reportSent, session) // its turn went by unseen
		return false
	}
	delete(s.fleet.reportSent, session)
	return true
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

// notifyInteraction pushes a new card to the devices that take "needs you" pushes. When covered, it waits briefly
// for Persona Link to confirm that its desktop notification rang before marking the push as LinkCovered.
func (s *Service) notifyInteraction(ix proto.Interaction, machine string, covered bool) {
	s.notifyInteractionAt(ix, machine, covered, "", "", "")
}

// notifyInteractionAt is notifyInteraction with a push level, related key, and optional escalation why_owner ("": derived).
func (s *Service) notifyInteractionAt(ix proto.Interaction, machine string, covered bool, level, key, whyOwner string) {
	s.notifyInteractionWithEscalation(ix, machine, covered, level != "" || key != "" || whyOwner != "", level, key, whyOwner)
}

// notifyInteractionWithEscalation records the push so reminders retain the occurrence and escalation metadata.
func (s *Service) notifyInteractionWithEscalation(ix proto.Interaction, machine string, covered, escalated bool, level, key, whyOwner string) {
	s.fleet.mu.Lock()
	if p := s.fleet.interactions[ix.ID]; p != nil && p.ix.CreatedAt.Equal(ix.CreatedAt) {
		p.pushed = true
	}
	s.fleet.mu.Unlock()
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
	if !covered || s.devs == nil {
		s.deliverCard(src, n)
		return
	}
	go func() {
		n.LinkCovered = s.devs.LinkRang(s.runCtx(), ix.ID, linkRangWait)
		s.deliverCard(src, n)
	}()
}

// deliver has the hub deliver a push the manager decided on (notify.request), off the caller's way.
func (s *Service) deliver(n Notification) { s.deliverCard("", n) }

// deliverCard is deliver of a push made at source (card_layers.go); "" counts a finished turn's push as agent_done
// and any other as untagged.
func (s *Service) deliverCard(source string, n Notification) { s.deliverCardThen(source, n, nil) }

// deliverCardThen is deliverCard that calls after, off the caller's way too, with the hub's answer to the push request
// (or the error that says there was none) once it is in: for a caller that records the push with what became of it.
func (s *Service) deliverCardThen(source string, n Notification, after func(ctx context.Context, res NotifyResult, err error)) {
	if !cardPush(n) && n.CardID == "" && n.Interaction == nil && n.Level != assistantwire.LevelP0 && s.autopullQuietTurnActive(n.DeviceID, n.SessionID) {
		if after != nil {
			after(context.Background(), NotifyResult{Held: true, Reason: autopullQuietHeldReason}, nil)
		}
		return
	}
	if n.ID == "" {
		n.ID = "ntf_" + randomHex(8)
	}
	if source == "" && n.Kind == assistantwire.NotifyDone {
		source = cardAgentDone
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s.capTrackPush(ctx, &n) // a track's push_cap (track_attention.go); never a card's
		n.GateClass = cardGateClass(source, n)
		res, err := s.hub.NotifyRequest(ctx, NotifyRequest{Notification: n})
		if n.Interaction != nil && n.Interaction.ToolName == proto.SecretHandoffTool {
			s.noteHandoffPush(n.Interaction.ID, res, err) // what an expired hand-off says (secret_handoff.go)
		}
		if err != nil {
			s.logf("assistant: push: %v", err)
		} else {
			// Off the caller's way, no lock of theirs is held: the owner may be read from the to-dos.
			s.noteCardOwnerResult(ctx, source, s.supervisingOwner(ctx, n), res)
		}
		if after != nil {
			after(ctx, res, err)
		}
	}()
}

// noteAsked: the conversation pushed what matters itself (notify_user), or a scheduled run in it was failed and
// pushed as such: every finished push of the whole conversation is held back for the next three minutes.
func (s *Service) noteAsked(session string) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if s.fleet.notified == nil {
		s.fleet.notified = map[string]time.Time{}
	}
	s.fleet.notified[session] = time.Now()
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
