package assistant

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// heldBy is the card that holds the conversation's turn: not one asked without waiting (ask_later.go), nor a released prepared approval (#29260) or an ended one.
func (s *Service) heldBy(ctx context.Context, machine, session string) *proto.Interaction {
	var res struct {
		Interactions []proto.Interaction `json:"interactions"`
	}
	if err := s.call(ctx, DeviceAll, DeviceInteractionsList, map[string]any{}, &res); err != nil {
		return nil
	}
	for i, ix := range res.Interactions {
		if ix.MachineID == machine && ix.SessionID == session && !ix.AskedWithoutWaiting() && !s.releasedCard(ix) {
			return &res.Interactions[i]
		}
	}
	return nil
}

func (s *Service) releasedCard(ix proto.Interaction) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[ix.ID]
	return ix.Kind == proto.IxPermission && p != nil && p.prepared != nil && (p.prepared.Waiting || p.prepared.Terminal)
}

// pendingIDs maps each waiting card's ID to its occurrence timestamp (nil when the hub could not be asked).
func (s *Service) pendingIDs(ctx context.Context) map[string]time.Time {
	var res struct {
		Interactions []proto.Interaction `json:"interactions"`
	}
	if err := s.call(ctx, DeviceAll, DeviceInteractionsList, map[string]any{}, &res); err != nil {
		return nil
	}
	out := make(map[string]time.Time, len(res.Interactions))
	for _, ix := range res.Interactions {
		out[ix.ID] = ix.CreatedAt
	}
	return out
}

// checkChannelRun answers a run whose turn ended (channel.Run.Check and Decide), reporting when the current turn may need a mirror.
func (s *Service) checkChannelRun(id string) (mayMirror bool) {
	r, prog := s.channelRunByID(id)
	if r == nil || prog == nil {
		return
	}
	if !prog.checking.TryLock() {
		return // another check is on it
	}
	defer prog.checking.Unlock()
	c := &s.chans
	c.mu.Lock()
	recalled := r.Recalled
	c.mu.Unlock()
	if recalled { // its end did not go out when it was recalled (recallChannelRun): tried again
		s.finishChannelRun(r, recalledResult())
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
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
		look.Waiting = sess.Status == proto.StatusBlocked || held != nil
		look.Failed = !look.Waiting && func() bool { e, _ := turnError(sess); return e != "" }()
		if held != nil && prog.heldBy != held.ID { // said once per card, not on every tick
			prog.heldBy = held.ID
			s.logf("channels: %s: held by card %s (%s, raised %s ago)", r.ID, held.ID, held.ToolName, c.clock().Sub(held.CreatedAt).Round(time.Second))
		}
	}
	c.mu.Lock()
	look.Now = c.clock()
	step := r.Check(look)
	snap := *r
	snap.MsgIDs = slices.Clone(r.MsgIDs)
	c.mu.Unlock()
	// Another turn can own the session's busy or blocked state, even at
	// the deadline. Check the original request before closing its watch.
	named := len(snap.MsgIDs) > 0 && !snap.Head && !snap.Asked() && !snap.Held
	if snap.ReceiptPending || named && step.Do == channel.Finish && step.End == channel.EndGaveUp {
		s.checkChannelReceipt(ctx, r, prog, snap, look, step)
		return true
	}
	switch step.Do {
	case channel.Wait:
		c.mu.Lock()
		prog.unsettled = time.Time{} // working or waiting again: a later read of its end settles afresh
		c.mu.Unlock()
		return
	case channel.Finish:
		if step.End == channel.EndGone {
			// The run ends without reading the conversation: its answer never goes out. Said in the log, so a conversation
			// its node does not list can be told from one that was really closed.
			s.logf("channels: %s: %s/%s is not listed while its machine is online, %s after it was asked: ending the run (%d messages) as gone",
				snap.ID, snap.MachineID, snap.SessionID, look.Now.Sub(snap.WaitFrom()).Round(time.Second), max(len(snap.MsgIDs), 1))
		}
		s.finishChannelRun(r, &channel.Result{Note: step.Note, Quiet: step.Note == "", End: step.End})
		return
	}
	// The end was not seen, or the message was not there last time: look now and then, not every second.
	c.mu.Lock()
	if (!snap.Seen || prog.notFound) && look.Now.Sub(prog.checked) < 10*time.Second {
		c.mu.Unlock()
		return
	}
	prog.checked = look.Now
	c.mu.Unlock()
	rd, err := s.readTurn(ctx, &snap)
	if err != nil {
		s.logf("channels: read the answer: %v", err)
		return // next tick
	}
	c.mu.Lock()
	prog.notFound = !rd.Found
	located := prog.from != 0
	c.mu.Unlock()
	if !rd.Found {
		if snap.Queued(look.Now) && !(located && look.Failed) {
			return
		}
		if named {
			// A native worker may still consume an accepted prompt after the live
			// input disappears. Keep its route and original deadline across restarts.
			c.mu.Lock()
			if c.live[id] == prog && !r.Recalled {
				r.ReceiptPending = true
				mayMirror = true
				prog.live, prog.updated = "", time.Time{}
				s.saveChannelStateLocked()
			}
			c.mu.Unlock()
			if mayMirror {
				s.channelsChanged()
			}
			s.logf("channels: %s: result unconfirmed (input seen=%v, session failed=%v); watching original message IDs", id, located, look.Failed)
			return
		}
		s.finishChannelRun(r, &channel.Result{Note: i18n.T(look.Lang, "assistant-channels_runs.not_delivered"), End: channel.EndGaveUp})
		return
	}
	if rd.Stopped == "" && !look.Working {
		rd.Stopped = channel.StopReason(sess.TurnError) // a Codex turn the model service failed writes no line of it
	}
	if rd.InFlight && !look.Working && !prog.inFlightNoted { // the row contradicts the transcript: say which, once (#31323)
		prog.inFlightNoted = true
		s.logf("channels: %s: session %s status=%s starting=%v compacting=%v offline=%v exists=%v (seen working=%v) while its transcript ends in a tool call; waiting", r.ID, r.SessionID, sess.Status, sess.Starting, sess.Compaction.Running(), look.Offline, look.Exists, snap.Seen)
	}
	res := snap.Decide(rd, look)
	if res == nil {
		c.mu.Lock()
		prog.unsettled = time.Time{} // still waiting: a settle mark from before the wait must not end the turn early
		c.mu.Unlock()
		return
	}
	if res.Note != "" && channel.Placeholder(res.Answer) {
		res.Answer = "" // the note (its background work goes on) without the placeholder
	}
	if !res.Quiet && res.Note == "" && res.End == "" {
		empty := strings.TrimSpace(res.Answer) == "" || channel.Placeholder(res.Answer)
		// The node can say the turn is over just before its last words are in: a wordless end is re-read for a few seconds.
		c.mu.Lock()
		unsure := !rd.Words || empty
		if !unsure {
			prog.unsettled = time.Time{}
		} else if prog.unsettled.IsZero() {
			prog.unsettled = look.Now
		}
		if unsure {
			prog.checked = time.Time{}
		}
		settling := unsure && look.Now.Sub(prog.unsettled) < channel.AnswerSettle
		c.mu.Unlock()
		if settling {
			return
		}
		if empty && res.Stopped == "" {
			if !snap.Asked() && s.askAgain(ctx, r, prog, rd.Last, rd.History, rd.Rescanned) {
				return
			}
			s.logf("channels: %s: no answer this turn (placeholder=%v)", r.ID, channel.Placeholder(res.Answer))
			res.MarkNoAnswer(look.Lang)
		}
	}
	return s.finishChannelRun(r, res)
}

// checkChannelReceipt only reads. It cannot ask for another turn, pick up
// unrelated background work, or use the latest session error as this turn's.
func (s *Service) checkChannelReceipt(ctx context.Context, r *channel.Run, prog *chanLive, snap channel.Run, look channel.Look, step channel.Step) {
	c := &s.chans
	c.mu.Lock()
	if step.Do != channel.Finish && look.Now.Sub(prog.checked) < 10*time.Second {
		c.mu.Unlock()
		return
	}
	prog.checked = look.Now
	c.mu.Unlock()

	result, err := channel.ReadReceipt(ctx, busTranscript{s: s, machine: snap.MachineID, session: snap.SessionID}, snap, look, step)
	if err != nil {
		s.logf("channels: %s: read pending receipt: %v", snap.ID, err)
	}
	if result != nil {
		s.finishChannelRun(r, result)
	}
}

// askAgain asks a turn that ended without an answer for one, once; false when not sent (a coding agent's conversation).
func (s *Service) askAgain(ctx context.Context, r *channel.Run, prog *chanLive, last int, history string, renumbered bool) bool {
	if r.TargetKind == channel.TargetAgent {
		return false
	}
	locale := s.hello(ctx).Locale
	name := r.Channel
	if r.Channel == channel.Feishu {
		name = i18n.T(i18n.Lang(locale), "assistant-channels_runs.feishu")
	} else if v, ok := s.pluginChannel(ctx, r.Channel); ok && v.Name != "" {
		name = v.Name
	}
	text := prompts.RenderChannelAnswerAgain(prompts.ChannelAnswerAgain{Name: name, Language: answerLanguage(locale)})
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
	c := &s.chans
	c.mu.Lock()
	r.AskAgainIn(last, history, renumbered, id, channel.Probe(body), c.clock().UTC())
	prog.unsettled, prog.checked, prog.notFound = time.Time{}, time.Time{}, false
	s.saveChannelStateLocked()
	c.mu.Unlock()
	return true
}

// busTranscript is a conversation's transcript as the assistant reads it, over the hub's bus (channel.ReadTurn's source).
type busTranscript struct {
	s                *Service
	machine, session string
}

func (b busTranscript) ItemsAfter(ctx context.Context, after int) ([]proto.Item, bool, int, string, error) {
	var res struct {
		Items     []proto.Item `json:"items"`
		MoreAfter bool         `json:"more_after"`
		ToSeq     int          `json:"to_seq"`
		History   string       `json:"history"`
	}
	err := b.s.call(ctx, b.machine, DeviceSessionItems, map[string]any{"session_id": b.session, "after_seq": after, "lazy_images": true}, &res)
	return res.Items, res.MoreAfter, res.ToSeq, res.History, err
}

func (b busTranscript) Full(ctx context.Context, id string) (proto.Item, error) {
	var full proto.Item
	err := b.s.call(ctx, b.machine, "session.item", map[string]any{"session_id": b.session, "item_id": id}, &full)
	return full, err
}

// readTurn is what the run's conversation answered after its base (channel.ReadTurn, read over the hub's bus).
func (s *Service) readTurn(ctx context.Context, r *channel.Run) (channel.Reading, error) {
	return channel.ReadTurn(ctx, busTranscript{s: s, machine: r.MachineID, session: r.SessionID}, r)
}

// finishChannelRun sends a run's answer and ends it, or — held — keeps it for the turn its background work starts.
// A sink that can't be reached now is tried again on the next look (channelAnswerTries), with the same refs. Giving
// up, an end that sends nothing, and an answer whose run is over or has no live progress are logged.
func (s *Service) finishChannelRun(r *channel.Run, res *channel.Result) (unrelated bool) {
	c := &s.chans
	c.mu.Lock()
	prog := c.live[r.ID]
	if prog != nil {
		// Its answer is about to go out, so a later message must not fold this run in. It is marked before waiting
		// for prog.mu: a progress update may hold that lock for a while; marked after it, a message that came in
		// that time folded this run in and the same answer went out twice.
		if c.answering == nil {
			c.answering = map[string]bool{}
		}
		c.answering[r.ID] = true
	}
	c.mu.Unlock()
	if prog == nil {
		if res != nil && res.Answer != "" { // its progress is gone (a restart, or it ended just now): said, not silent (#31323)
			s.logf("channels: %s: the run has no live progress; its answer (%d bytes) is not sent", r.ID, len(res.Answer))
		}
		return
	}
	defer func() {
		c.mu.Lock()
		delete(c.answering, r.ID)
		c.mu.Unlock()
	}()
	prog.mu.Lock()
	defer prog.mu.Unlock()
	if prog.finished {
		if res != nil && res.Answer != "" {
			s.logf("channels: %s: the run had already ended; its answer (%d bytes) is not sent", r.ID, len(res.Answer))
		}
		return
	}
	c.mu.Lock()
	if r.Recalled {
		res = recalledResult() // an answer read just before the recall does not go out
	}
	now := c.clock()
	took := now.Sub(r.WaitFrom())
	snap := *r
	snap.Ext = cloneExt(r.Ext)
	snap.Folded = slices.Clone(r.Folded)
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sink, err := s.sinkFor(ctx, r.Channel)
	if err == nil && sink == nil {
		err = errNoChannel // not listed now: uninstalled, or between two starts of its extension. Not dropped unsaid.
	}
	if err != nil {
		if s.answerAgain(prog, now) {
			s.logf("channels: %s: where to answer: %v; trying again", r.ID, err)
			return
		}
		s.logf("channels: %s: where to answer: %v; giving up on it: its answer (%d bytes) is not sent", r.ID, err, len(res.Answer))
	}
	if sink != nil {
		quiet := res.Quiet || strings.TrimSpace(res.Answer) == "" && res.Note == "" && snap.Held
		answer := res.Answer
		if strings.TrimSpace(answer) == "" && res.Note == "" && !quiet {
			answer = emptyAnswer(s.botLang(ctx), res.Stopped)
		}
		if err := sink.answer(ctx, &snap, answer, res.Note, took, !res.Held, quiet, res.End); err != nil {
			if s.answerAgain(prog, now) {
				s.logf("channels: %s: the answer did not go out: %v; trying again", r.ID, err)
				return
			}
			s.logf("channels: %s: the answer did not go out: %v; giving up on it", r.ID, err)
		}
	}
	c.mu.Lock()
	prog.failing = time.Time{}
	if res.Held {
		r.HoldIn(res.Last, res.History, res.Rescanned, now.UTC())
		prog.unsettled = time.Time{}
		delete(r.Ext, "card") // the next turn gets its own progress message
		for _, k := range []string{"cot", "cot_msg", "cot_para", "cot_calls", "cot_done", "cot_off", "cot_answer"} {
			delete(r.Ext, k) // the next turn gets its own agent message (and asks for one again)
		}
		prog.steps, prog.live, prog.dirty = nil, "", false
		prog.from, prog.upTo, prog.queued = 0, 0, false
		prog.notes = turnread.Progress{}
		prog.items = nil
		if n, ok := prog.sink.(interface{ NextTurn() }); ok {
			n.NextTurn() // the sink's agent message of the turn goes with it
		}
	} else {
		prog.finished = true
		delete(c.live, r.ID)
		c.st.Runs = slices.DeleteFunc(c.st.Runs, func(o *channel.Run) bool { return o == r })
		if c.answered == nil {
			c.answered = map[[2]string]time.Time{}
		}
		for k, at := range c.answered {
			if now.Sub(at) > time.Hour {
				delete(c.answered, k)
			}
		}
		if r.MarksAnswered(res) {
			c.answered[[2]string{r.MachineID, r.SessionID}] = now
		}
	}
	others := channel.ActiveAnswers(c.st.Runs, r.Channel) > 0
	s.saveChannelStateLocked()
	c.mu.Unlock()
	if res.Held {
		return
	}
	if res.End == channel.EndUnrelated {
		s.logf("channels: %s: an ordinary user turn took over the conversation it waited on: ended with nothing more sent", r.ID)
	}
	close(prog.done)
	if id := r.Ext["clarify"]; id != "" {
		s.clarificationChannelEnded(id, r.ID)
	}
	s.channelsChanged()
	if ts, ok := sink.(channelTyping); ok && !others {
		ts.typing(ctx, false)
	}
	return res.End == channel.EndUnrelated
}

// channelAnswerTries is how long an answer that can't be handed over is tried again before the run gives up on it.
var channelAnswerTries = 2 * time.Minute

// answerAgain: the answer failed now; true while it is worth trying again (the first failure starts the clock).
func (s *Service) answerAgain(prog *chanLive, now time.Time) bool {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	if prog.failing.IsZero() {
		prog.failing = now
	}
	prog.checked = time.Time{} // the next look reads again at once
	return now.Sub(prog.failing) < channelAnswerTries
}

func cloneExt(m map[string]string) map[string]string { return maps.Clone(m) }

// channelAnswered: the conversation's turn is (or just was, within the finished push's delay) answered in a channel, so the sync mirror leaves it alone.
func (s *Service) channelAnswered(ctx context.Context, machine, session string) bool {
	window := 30*time.Second + time.Duration(s.hello(ctx).DoneDelayMS)*time.Millisecond
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	s.loadChannelStateLocked(ctx)
	for _, r := range c.st.Runs {
		if !r.ReceiptPending && r.MachineID == machine && r.SessionID == session {
			return true
		}
	}
	at, ok := c.answered[[2]string{machine, session}]
	return ok && c.clock().Sub(at) < window
}

// transientRetryTurn is a failed turn the mechanical auto-continue loop will retry, suppressing intermediate mirrors.
func (s *Service) transientRetryTurn(ctx context.Context, sess proto.Session) bool {
	return s.triageSwitches(ctx).transientOn() && turnErrorTransient(sess) && !modelretry.LocalNetworkFailure(sess.TurnError)
}

// channelTurnEnded: a conversation finished a turn (session.turn_ended). Its runs are checked at once; a turn nobody asked
// for in a channel is mirrored to those that sync — not a quiet task's finish (quietTaskTurn, #2396).
func (s *Service) channelTurnEnded(ctx context.Context, machine, session string) {
	if s.meetingTurnNow(machine, session) {
		return // a meeting's batch: neither a channel's answer nor mirrored (meeting_turns.go)
	}
	if s.justMeNow(machine, session) {
		return // a Just me turn: mirrored nowhere (meeting_justme.go)
	}
	c := &s.chans
	c.mu.Lock()
	s.loadChannelStateLocked(ctx)
	var ids []string
	active := false
	for _, r := range c.st.Runs {
		if r.MachineID == machine && r.SessionID == session {
			r.Seen = true
			if p := c.live[r.ID]; p != nil {
				p.checked = time.Time{} // a turn ended: look now, whatever the last look found
			}
			ids = append(ids, r.ID)
			active = active || !r.ReceiptPending
		}
	}
	c.mu.Unlock()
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

// emptyAnswer tells a channel of a turn that ended without words, with why it stopped when the conversation says.
func emptyAnswer(l i18n.Lang, stopped string) string {
	if stopped = strings.TrimSpace(stopped); stopped != "" {
		return i18n.T(l, "assistant-channels_runs.no_text_stopped", i18n.Args{"reason": stopped})
	}
	return i18n.T(l, "assistant-channels_runs.no_text")
}
