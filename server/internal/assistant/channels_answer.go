package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/suggestnext"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/pushrefuse"
)

func (s *Service) heldBy(ctx context.Context, machine, session string) *proto.Interaction {
	var res struct {
		Interactions []proto.Interaction `json:"interactions"`
	}
	if err := s.call(ctx, DeviceAll, DeviceInteractionsList, map[string]any{}, &res); err != nil {
		return nil
	}
	return channelpace.HeldByInteraction(res.Interactions, machine, session, s.releasedCard)
}

func (s *Service) releasedCard(ix proto.Interaction) bool {
	v, _ := s.fleet.cards.View(ix.ID)
	return ix.Kind == proto.IxPermission && (v.PreparedWaiting() || v.PreparedTerminal())
}

func (s *Service) pendingIDs(ctx context.Context) map[string]time.Time {
	var res struct {
		Interactions []proto.Interaction `json:"interactions"`
	}
	if err := s.call(ctx, DeviceAll, DeviceInteractionsList, map[string]any{}, &res); err != nil {
		return nil
	}
	return channelpace.PendingInteractionTimes(res.Interactions)
}

// checkChannelRun answers a run whose turn ended (channel.Run.Check and Decide), reporting when the current turn may need a mirror.
func (s *Service) checkChannelRun(id string) (mayMirror bool) {
	t, ok := s.channels().Turn(id)
	if !ok {
		return
	}
	release, ok := t.TryCheck()
	if !ok {
		return // another check is on it
	}
	defer release()
	r, now := t.Answering()
	if r.Recalled { // its end did not go out when it was recalled (recallChannelRun): tried again
		s.finishChannelRun(t, recalledResult())
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if len(r.MsgIDs) > 0 && !r.Head {
		waiting, allFailed, failedErr := s.keptMessages().RunMessageStatus(ctx, r.SessionID, r.MsgIDs)
		if handled, res := channelpace.KeptCheckDecision(waiting, allFailed, failedErr, r.Started, now, s.botLang(ctx)); handled {
			if res != nil {
				s.finishChannelRun(t, res)
				return
			}
			t.StillGoing()
			return true
		}
	}
	sess, exists, err := s.sessionNow(ctx, r.MachineID, r.SessionID)
	if err != nil {
		return // the hub could not be asked: next tick
	}
	look := channel.Look{Exists: exists, Working: channel.Working(sess), Offline: sess.Status == proto.StatusOffline, Background: channel.Background(sess),
		Lang: s.botLang(ctx)}
	if !exists {
		d, _, _ := s.deviceKnown(ctx, r.MachineID)
		look.Online = d.Online
	} else if !look.Working {
		held := s.heldBy(ctx, r.MachineID, r.SessionID)
		look.Waiting = sess.Status == proto.StatusBlocked || held != nil || s.transientRetryPending(ctx, r.MachineID, sess)
		look.Failed = !look.Waiting && func() bool { e, _ := fleetstate.TurnError(sess); return e != "" }()
		if held != nil && t.HeldBy(held.ID) { // said once per card, not on every tick
			s.logf("channels: %s: held by card %s (%s, raised %s ago)", r.ID, held.ID, held.ToolName, s.channels().Now().Sub(held.CreatedAt).Round(time.Second))
		}
	}
	look, snap, step, turnWait := t.Check(look)
	// Another turn can own the session's busy or blocked state, even at
	// the deadline. Check the original request before closing its watch.
	named := len(snap.MsgIDs) > 0 && !snap.Head && !snap.Asked() && !snap.Held
	if snap.ReceiptPending || named && step.Do == channel.Finish && step.End == channel.EndGaveUp {
		s.checkChannelReceipt(ctx, t, snap, look, step)
		return true
	}
	switch step.Do {
	case channel.Wait:
		t.StillGoing()
		return
	case channel.Finish:
		if step.End == channel.EndGone {
			// The run ends without reading the conversation: its answer never goes out. Said in the log, so a conversation
			// its node does not list can be told from one that was really closed.
			s.logf("channels: %s: %s/%s is not listed while its machine is online, %s after it was asked: ending the run (%d messages) as gone",
				snap.ID, snap.MachineID, snap.SessionID, look.Now.Sub(snap.WaitFrom()).Round(time.Second), max(len(snap.MsgIDs), 1))
		}
		s.finishChannelRun(t, &channel.Result{Note: step.Note, Quiet: step.Note == "", End: step.End})
		return
	}
	if turnWait {
		return // it asks for its answer once the other run has got its own
	}
	// The end was not seen, or the message was not there last time: look now and then, not every second.
	if !t.ReadDue(snap.Seen, look.Now) {
		return
	}
	rd, err := s.transcript(&snap).ReadTurnOrLive(ctx, &snap, look)
	if err != nil {
		s.logf("channels: read the answer: %v", err)
		return // next tick
	}
	located := t.Found(rd.Found)
	if !rd.Found {
		if snap.Queued(look.Now) && !(located && look.Failed) {
			return
		}
		if named {
			// A native worker may still consume an accepted prompt after the live
			// input disappears. Keep its route and original deadline across restarts.
			if mayMirror = t.AwaitReceipt(); mayMirror {
				s.channelsChanged()
			}
			s.logf("channels: %s: result unconfirmed (input seen=%v, session failed=%v); watching original message IDs", id, located, look.Failed)
			return
		}
		s.finishChannelRun(t, &channel.Result{Note: i18n.T(look.Lang, "assistant-channels_runs.not_delivered"), End: channel.EndGaveUp})
		return
	}
	if rd.Stopped == "" && !look.Working {
		rd.Stopped = channel.StopReason(fleetview.TurnErrorText(look.Lang, sess.TurnError)) // a Codex turn the model service failed writes no line of it
	}
	if rd.InFlight && !look.Working && t.FirstInFlight() { // the row contradicts the transcript: say which, once (#31323)
		s.logf("channels: %s: session %s status=%s starting=%v compacting=%v offline=%v exists=%v (seen working=%v) while its transcript ends in a tool call; waiting", r.ID, r.SessionID, sess.Status, sess.Starting, sess.Compaction.Running(), look.Offline, look.Exists, snap.Seen)
	}
	res := snap.Decide(rd, look)
	if res == nil {
		t.StillGoing() // a settle mark from before the wait must not end the turn early
		return
	}
	if res.Note != "" && channel.Placeholder(res.Answer) {
		res.Answer = "" // the note (its background work goes on) without the placeholder
	}
	if res.Mixed && strings.TrimSpace(res.Answer) != "" && !channel.Placeholder(res.Answer) {
		settle, queued, ask := t.Shared(snap, rd, res, look)
		if settle || queued || ask && s.askAgain(ctx, t, rd) {
			return
		}
		s.logf("channels: %s: the turn's words speak to other destinations too; they are not sent", r.ID)
		return s.finishChannelRun(t, res)
	}
	if !res.Quiet && res.Note == "" && res.End == "" {
		empty := strings.TrimSpace(res.Answer) == "" || channel.Placeholder(res.Answer)
		// The node can say the turn is over just before its last words are in: a wordless end is re-read for a few seconds.
		if t.Settling(!rd.Words || empty, look.Now) {
			return
		}
		if empty && res.Stopped == "" {
			if !t.ClaimAsk(snap.Asked()) || !snap.Asked() && s.askAgain(ctx, t, rd) {
				return
			}
			s.logf("channels: %s: no answer this turn (placeholder=%v)", r.ID, channel.Placeholder(res.Answer))
			res.MarkNoAnswer(look.Lang)
		}
	}
	return s.finishChannelRun(t, res)
}

// checkChannelReceipt only reads. It cannot ask for another turn, pick up
// unrelated background work, or use the latest session error as this turn's.
func (s *Service) checkChannelReceipt(ctx context.Context, t *channelbook.Turn, snap channel.Run, look channel.Look, step channel.Step) {
	if !t.ReceiptDue(step.Do == channel.Finish, look.Now) {
		return
	}

	result, err := s.transcript(&snap).ReadReceiptOrLive(ctx, snap, look, step, func() bool { return t.RetryReceiptDeadline(channelpace.DeadlineReceiptRetries) })
	if err != nil {
		s.logf("channels: %s: read pending receipt: %v", snap.ID, err)
	}
	if result != nil {
		t.Replied(result)
		s.finishChannelRun(t, result)
	}
}

// askAgain asks a turn that ended without an answer, or with one for several destinations (rd.Mixed), for one, once;
// false when not sent (a coding agent's conversation). The caller claimed the ask (ClaimAsk); it is released here.
func (s *Service) askAgain(ctx context.Context, t *channelbook.Turn, rd channel.Reading) bool {
	defer t.ReleaseAsk()
	r := t.Run()
	if r.TargetKind == channel.TargetAgent {
		return false
	}
	locale := s.hello(ctx).Locale
	name := r.Channel
	if v, _ := s.messageChannel(ctx, r.Channel); v.Source == channel.SourceBuiltin {
		name = i18n.T(i18n.Lang(locale), "assistant-channels_runs.feishu")
	} else if v.Source == channel.SourcePlugin && v.Name != "" {
		name = v.Name
	}
	text := prompts.RenderChannelAnswerAgain(prompts.ChannelAnswerAgain{Name: name, Language: answerLanguage(locale), Mixed: rd.Mixed, Requests: rd.Requests})
	_, body, _ := strings.Cut(text, "\n") // the first line is the context tag
	id := channel.ClientMsgID(r.Channel, r.ID+"-again")
	// The manager's own words, not the owner's: they preempt no background round (owner_preempt.go).
	params := map[string]any{"session_id": r.SessionID, "text": text, "client_msg_id": id}
	if r.Ext["public"] == "1" {
		params["public"] = true
	}
	p, err := s.messageParams(ctx, SendParams{MachineID: r.MachineID, SessionID: r.SessionID, Params: params}, false)
	if err == nil {
		err = s.sendOnce(ctx, r.MachineID, p)
	}
	if err != nil {
		s.logf("channels: %s: no answer this turn; asking again failed: %v", r.ID, err)
		return false
	}
	s.logf("channels: %s: no answer this turn; asked the conversation again", r.ID)
	t.AskedAgain(rd, id, channel.Probe(body))
	return true
}

func (s *Service) transcript(r *channel.Run) channelpace.Transcript {
	return channelpace.NewTranscript(s.call, r.MachineID, r.SessionID)
}

func (s *Service) suggestNext() *suggestnext.Component {
	if c := s.nextSug.Load(); c != nil {
		return c
	}
	s.nextSug.CompareAndSwap(nil, assembly.NewSuggestNext(s, assembly.SuggestNextPorts{
		DeliveryCloseout: closeout.DeliveryBlock,
		FullItem: func(ctx context.Context, machine, sid, id string) (proto.Item, error) {
			return channelpace.NewTranscript(s.call, machine, sid).Full(ctx, id)
		},
		LastTurn:          func(items []proto.Item) []proto.Item { _, last := splitLastTurn(items); return last },
		Models:            s.models,
		NextSuggestionsOn: func(ctx context.Context) bool { return s.settings(ctx).NextStep.On() },
		PublishSessions:   s.publishSessions,
		SessionWatched: func(machine, sid string) bool {
			return s.devs != nil && s.devs.Watched(machine, sid)
		},
		TurnFailed: func(sess proto.Session) bool { text, _ := models.LatestTurnError(sess); return text != "" },
	}))
	return s.nextSug.Load()
}

// finishChannelRun sends a run's answer and ends it, or — held — keeps it for the turn its background work starts.
// A sink that can't be reached now is tried again on the next look (channelAnswerTries), with the same refs. Giving
// up, an end that sends nothing, and an answer whose run is over or has no live progress are logged.
func (s *Service) finishChannelRun(t *channelbook.Turn, res *channel.Result) (unrelated bool) {
	if !t.BeginAnswer() {
		if res != nil && res.Answer != "" { // its progress is gone (a restart, or it ended just now): said, not silent (#31323)
			s.logf("channels: %s: the run has no live progress; its answer (%d bytes) is not sent", t.ID(), len(res.Answer))
		}
		return
	}
	defer t.EndAnswer()
	release, open := t.HoldProgress()
	defer release()
	if !open {
		if res != nil && res.Answer != "" {
			s.logf("channels: %s: the run had already ended; its answer (%d bytes) is not sent", t.ID(), len(res.Answer))
		}
		return
	}
	snap, now := t.Answering()
	if snap.Recalled {
		res = recalledResult() // an answer read just before the recall does not go out
	}
	took := now.Sub(snap.WaitFrom())
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sink, err := s.sinkFor(ctx, t.Channel())
	if err == nil && sink == nil {
		err = pushrefuse.ErrNoChannel // not listed now: uninstalled, or between two starts of its extension. Not dropped unsaid.
	}
	if err != nil {
		if t.TryAgain(now, channelAnswerTries) {
			s.logf("channels: %s: where to answer: %v; trying again", t.ID(), err)
			return
		}
		s.logf("channels: %s: where to answer: %v; giving up on it: its answer (%d bytes) is not sent", t.ID(), err, len(res.Answer))
	}
	if sink != nil {
		quiet := res.Quiet || strings.TrimSpace(res.Answer) == "" && res.Note == "" && snap.Held
		answer := res.Answer
		if strings.TrimSpace(answer) == "" && res.Note == "" && !quiet {
			answer = channelpace.EmptyAnswer(s.botLang(ctx), res.Stopped)
		}
		if err := sink.answer(ctx, &snap, answer, res.Note, took, !res.Held, quiet, res.End); err != nil {
			if t.TryAgain(now, channelAnswerTries) {
				s.logf("channels: %s: the answer did not go out: %v; trying again", t.ID(), err)
				return
			}
			s.logf("channels: %s: the answer did not go out: %v; giving up on it", t.ID(), err)
		}
	}
	others := t.Answered(res, now)
	if res.Held {
		return
	}
	if res.End == channel.EndUnrelated {
		s.logf("channels: %s: an ordinary user turn took over the conversation it waited on: ended with nothing more sent", t.ID())
	}
	if id := snap.Ext["clarify"]; id != "" {
		clarifyFlow.ChannelEnded(resolvePortFor(s), id, t.ID())
	}
	s.channelsChanged()
	if ts, ok := sink.(channelTyping); ok && !others {
		ts.typing(ctx, false)
	}
	return res.End == channel.EndUnrelated
}

// channelAnswerTries is how long an answer that can't be handed over is tried again before the run gives up on it.
var channelAnswerTries = 2 * time.Minute

func (s *Service) channelAnswered(ctx context.Context, machine, session string) bool {
	window := 30*time.Second + time.Duration(s.hello(ctx).DoneDelayMS)*time.Millisecond
	return s.channels().AnsweredWithin(ctx, machine, session, window)
}

// transientRetryPending reports whether the mechanical auto-continue loop will still retry sess's failed turn.
// It is the single read-only source of truth shared by checkChannelRun keepalive and mirror suppression.
func (s *Service) transientRetryPending(ctx context.Context, machine string, sess proto.Session) bool {
	if machine == "" {
		machine = sess.MachineID
	}
	if machine == "" || sess.SessionID == "" || !s.triageSwitches(ctx).transientOn() {
		return false
	}
	if sess.Status == proto.StatusWorking || sess.Starting || sess.Status == proto.StatusOffline ||
		sess.Status == proto.StatusBlocked || sess.PendingInteractions > 0 ||
		sess.ReadOnlyReason != "" || sess.HiddenByDirectory() || s.isReviewer(machine, sess.SessionID) {
		return false
	}
	if !models.TurnErrorTransient(sess) && !s.invalidArgumentRecovers(ctx, sess) {
		return false
	}
	k := [2]string{machine, sess.SessionID}
	s.work.mu.Lock()
	s.work.init()
	var (
		entry    db.SessionWork
		hasEntry bool
		tried    triedTurn
		hasTried bool
	)
	if e := s.work.entries[k]; e != nil {
		entry, hasEntry = *e, true
	}
	tried, hasTried = s.work.tried[k]
	sentAt := s.work.sent[k]
	retrying := s.work.retrying[k]
	triaging := s.work.triaging[k]
	s.work.mu.Unlock()

	now := s.channels().Now()
	cfg := s.triageCfg(ctx)

	if hasEntry && sameTurn(sess, entry.TurnAt) {
		if workRetiredForTurn(entry.Work, sess.UpdatedAt) || entry.Work.Deferred {
			return false
		}
		if entry.Work.Phase != proto.WorkBlocked || entry.Work.On != proto.WaitTransient || !entry.Work.ResetsAt.IsZero() {
			return false
		}
		if entry.WakeAt != nil {
			_, _, _, stopped, _, _, _ := s.evalTransientStop(ctx, machine, sess, entry, cfg)
			return !stopped
		}
		// Policy stops keep Max > 0 while a delivered continuation clears Max to 0 (agentdelivery.DeliverWake).
		if entry.Work.Max > 0 {
			return false
		}
		if retrying {
			return true
		}
		if sentAt.IsZero() || sentAt.Before(entry.Work.At) {
			return false
		}
		since := sentAt
		if entry.UpdatedAt.After(since) {
			since = entry.UpdatedAt
		}
		return channelpace.WithinTransientCap(now, since, channelpace.TransientPostSendCap)
	}

	// Pre-triage window: workTurnEnded has not persisted this turn yet (default settleOf = 15s).
	if hasEntry && workRetiredForTurn(entry.Work, sess.UpdatedAt) {
		return false
	}
	if !triaging && hasTried && sameTurn(sess, tried.turn) && !tried.modelFailed {
		return false
	}
	if !channelpace.WithinTransientCap(now, sess.UpdatedAt, channelpace.TransientPreTriageCap) {
		return false
	}
	candidate := db.SessionWork{
		MachineID: machine,
		SessionID: sess.SessionID,
		TurnAt:    sess.UpdatedAt,
		Work:      proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, Wait: clip(oneLine(sess.TurnError), 200)},
	}
	if hasEntry {
		carryCounts(&candidate, entry, sess)
	}
	_, _, _, stopped, _, _, _ := s.evalTransientStop(ctx, machine, sess, candidate, cfg)
	return !stopped
}

// channelTurnEnded: a conversation finished a turn (session.turn_ended). Its runs are checked at once; a turn nobody asked
// for in a channel is mirrored to those that sync — not a quiet task's finish (quietTaskTurn, #2396).
func (s *Service) channelTurnEnded(ctx context.Context, machine, session string) {
	if s.meetingHooks().TurnNow(machine, session) {
		return // a meeting's batch: neither a channel's answer nor mirrored (meeting_turns.go)
	}
	if s.meetingHooks().JustMeNow(machine, session) {
		return // a Just me turn: mirrored nowhere (meeting_justme.go)
	}
	ids, active := s.channels().TurnEnded(ctx, machine, session)
	// Poll passive receipts too. Only live runs and confirmed current answers own this turn.
	mirror := !active
	for _, id := range ids {
		mirror = s.checkChannelRun(id) || mirror
	}
	if mirror && !s.quietTaskTurn(ctx, machine, session) && !s.channelAnswered(ctx, machine, session) {
		s.feishuMirrorChecked(ctx, machine, session, true)
		s.extensionMirrorChecked(ctx, machine, session, true)
	}
}

// recalledResult is the end of a run whose message the owner recalled: no answer, its progress message closed.
func recalledResult() *channel.Result { return &channel.Result{Quiet: true, End: channel.EndRecalled} }

// recallChannelRun takes a message the owner recalled (ref, the chat app's id; msgID its client_msg_id) out of the
// run answering it (#5248). A run that answers only it ends as EndRecalled with no answer, and once the message is in
// the conversation its turn is interrupted, as /stop does (one still queued behind another turn is not: that would
// stop the other). A run that answers others too goes on without it. A run whose answer is going out, or that was
// answered already (held), is left alone; a message not taken yet is held back by the caller.
func (s *Service) recallChannelRun(ch, ref, msgID string) {
	if ref == "" {
		return
	}
	recalled, ok := s.channels().Recall(ch, ref, msgID)
	if !ok {
		return
	}
	t := recalled.Turn()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if gone, others := recalled.Message(); others {
		s.keptMessages().DropWaiting(ctx, t.Session(), msgID)
		s.logf("channels: %s: a message recalled; the others are still answered", t.ID())
		if sink, _ := s.sinkFor(ctx, ch); sink != nil {
			if rs, ok := sink.(channelRecall); ok {
				rs.recalled(ctx, gone)
			}
		}
		s.channelsChanged()
		return
	}
	in, dropped := recalled.Located(), false
	for _, id := range recalled.Messages() {
		dropped = s.keptMessages().DropWaiting(ctx, t.Session(), id) || dropped
	}
	if recalled.Unread() || (dropped && !in) {
		s.finishChannelRun(t, recalledResult())
		return
	}
	if !in {
		r := t.Run()
		in = s.transcript(&r).MessageIn(ctx, r)
	}
	s.logf("channels: %s: its message recalled; the turn is stopped (in the conversation: %v)", t.ID(), in)
	s.finishChannelRun(t, recalledResult()) // not watched yet: its first check ends it
	if !in {
		return
	}
	if err := s.call(ctx, t.Machine(), "session.interrupt", map[string]any{"session_id": t.Session()}, nil); err != nil {
		s.logf("channels: %s: interrupt after the recall: %v", t.ID(), err)
	}
}
