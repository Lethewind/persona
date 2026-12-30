package channel

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A message from a channel starts a run: the hub follows the conversation until the turn is over, then sends its
// answer (the assistant's last words, after its last tool call) back. The rules (docs/extensions/channels.md "Message flow"):
// the message is found by its client_msg_id (or a piece of its text, from older nodes); a message queued behind a
// running turn waits for its own turn; a turn that leaves background work answers now and again when that work
// reports back. Messages with a shared reply destination can be answered together.

// Run is one turn a channel waits on, kept by the hub so a restart still answers it.
type Run struct {
	ID      string `json:"id"`
	Channel string `json:"channel"`
	// ReplyTo is the chat app's message it answers ("" for a channel that does not reply to one).
	ReplyTo   string `json:"reply_to,omitempty"`
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	// TargetKind is what the conversation is to the channel: conversation, or agent (the Feishu bot's /agents).
	TargetKind string `json:"target_kind,omitempty"`
	Label      string `json:"label,omitempty"`
	// Base is the conversation's last line before the message went in: the answer comes after it.
	Base int `json:"base"`
	// BaseHistory is the transcript history generation Base came from ("" from older persisted runs or nodes
	// without span metadata). When the transcript renumbers or rewrites under a new history, Base may sit past
	// the run's real seq even if the transcript later grows past Base again.
	BaseHistory string `json:"base_history,omitempty"`
	// MsgIDs are the client_msg_ids of the messages it answers; Probe a piece of the first one's text, to find it
	// when the node does not tie items to their send.
	MsgIDs []string `json:"msg_ids,omitempty"`
	Probe  string   `json:"probe,omitempty"`
	// Head: it answers the first message after Base, before any MsgIDs. The message that started the conversation has
	// no client_msg_id because it was sent through assistant.send.
	Head    bool      `json:"head,omitempty"`
	Started time.Time `json:"started"`
	// DeliveredAt is when a message initially queued in assistant.undelivered (for example while the
	// conversation compacted) was actually delivered to the node. WaitFrom starts post-delivery grace
	// windows from it so a long compaction does not exhaust QuietGrace or QueuedMost prematurely.
	DeliveredAt time.Time `json:"delivered_at,omitempty"`
	// Seen: the conversation was seen working since (until then a quiet one may just not have started).
	Seen bool `json:"seen,omitempty"`
	// ReceiptPending keeps the original IDs after a missing reply. Only a matching
	// transcript can resolve it. Never send more input on this run.
	ReceiptPending bool `json:"receipt_pending,omitempty"`
	// Held: answered once; its background work goes on, and the turn that work starts is answered too.
	Held bool `json:"held,omitempty"`
	// HeldAt is when the current background wait began. Started stays at the original message for HeldMost; HeldAt
	// gives each continuation its own read, idle and progress grace. Old persisted runs have only Started, which was
	// also their last hold time, and remain compatible.
	HeldAt time.Time `json:"held_at,omitempty"`
	// Folded are earlier messages to the same conversation this answer covers too (sent while it worked).
	Folded []Folded `json:"folded,omitempty"`
	// Ext is the channel's own: the progress card, the reaction on the message.
	Ext map[string]string `json:"ext,omitempty"`
	// Again: the turn ended without an answer and the conversation was asked for one then (AskAgain); the waits for
	// a turn to start count from it.
	Again time.Time `json:"again,omitempty"`
	// Recalled: the owner recalled the one message it answers (#5248); it ends as EndRecalled, with no answer.
	Recalled bool `json:"recalled,omitempty"`
	// FollowContinuations: the caller knows this run's turn stopped (for example on a transient model error or an
	// external wait) and later untagged continuation or wake inputs in the conversation belong to it rather than
	// starting a separate request.
	FollowContinuations bool `json:"follow_continuations,omitempty"`
	// RelatedIDs are the client_msg_ids of other requests answered in the same place by runs of their own: mid-turn they
	// are follow-ups, not another destination. RelatedProbes find those whose message carries none. Filled in by the
	// caller for a read, never stored.
	RelatedIDs    []string `json:"-"`
	RelatedProbes []string `json:"-"`
	// ToneCard is the tone card the message it answers carried (a public mention's), which its answer is written with
	// and the sent-as-user ledger names (#28985); none for no card. A fold keeps the later message's.
	ToneCard proto.ToneCardRef `json:"tone_card,omitzero"`
}

// WaitFrom is when the turn being waited on was asked for: the message, its post-queue delivery, the latest hold, or the ask for an answer.
func (r *Run) WaitFrom() time.Time {
	if r.Again.After(r.Started) && !r.DeliveredAt.After(r.Again) {
		return r.Again
	}
	if r.Held && !r.HeldAt.IsZero() && !r.DeliveredAt.After(r.HeldAt) {
		return r.HeldAt
	}
	if r.DeliveredAt.After(r.Started) {
		return r.DeliveredAt
	}
	return r.Started
}

// AskAgain makes r wait for the answer to msgID (probe: a piece of its text), a message asking the conversation for
// the answer its turn did not give, after line last.
func (r *Run) AskAgain(last int, msgID, probe string, now time.Time) {
	r.AskAgainIn(last, "", false, msgID, probe, now)
}

// AskAgainIn is AskAgain with the history generation and rescan status from the turn that just ended, so Base can
// move down when a renumbered transcript ended before the previous Base.
func (r *Run) AskAgainIn(last int, history string, renumbered bool, msgID, probe string, now time.Time) {
	r.advanceBase(last, history, renumbered)
	r.MsgIDs, r.Probe, r.Head, r.Seen, r.Again, r.FollowContinuations = []string{msgID}, probe, false, false, now, false
}

func (r *Run) advanceBase(last int, history string, renumbered bool) {
	changed := renumbered || (history != "" && r.BaseHistory != "" && history != r.BaseHistory)
	if changed {
		if last > 0 {
			r.Base = last
		}
		if history != "" {
			r.BaseHistory = history
		}
		return
	}
	if last > r.Base {
		r.Base = last
	}
	if history != "" && r.BaseHistory == "" {
		r.BaseHistory = history
	}
}

// Queued: the run's message is not in the conversation yet, but may still come (it waits behind another turn).
func (r *Run) Queued(now time.Time) bool { return now.Sub(r.WaitFrom()) < QueuedMost }

// Asked: the conversation was asked again for this turn's answer (once is all).
func (r *Run) Asked() bool { return !r.Again.IsZero() }

// Placeholder: text stands in for an answer the turn did not give.
func Placeholder(text string) bool {
	return transcript.ReplyPlaceholder(text)
}

// Folded is an earlier message a run answers too.
type Folded struct {
	ReplyTo string            `json:"reply_to,omitempty"`
	Ext     map[string]string `json:"ext,omitempty"`
}

// PluginRunExt keeps the message's reply routing with the run, including across admission retries and restarts.
func (m Message) PluginRunExt(v View) map[string]string {
	ext := map[string]string{
		"chat": m.Chat, "thread": m.Topic, "chat_kind": string(m.ChatKind.Known()),
		"chat_id": strings.TrimSpace(m.ChatID), "topic_id": strings.TrimSpace(m.TopicID),
	}
	for key, value := range ext {
		if value == "" {
			delete(ext, key)
		}
	}
	if v.Kind == KindMention || m.ChatKind == ChatKindGroup || m.ChatKind == ChatKindTopic {
		ext["public"] = "1"
	}
	if v.Capabilities.Threads {
		thread := strings.TrimSpace(m.Thread)
		chatID := ext["chat_id"]
		topicID := ext["topic_id"]
		kind := m.ChatKind.Known()
		switch {
		case chatID != "" && topicID == "" && (kind == ChatKindGroup || kind == ChatKindDirect) &&
			(thread == "" || m.ID != "" && thread == chatID+":"+m.ID):
			// Top-level messages in a structured group or direct chat share one chat destination even when a
			// thread-capable plugin also sends a per-message legacy thread key (<chat_id>:<msg_id>). Different
			// sessions still never fold because Foldable checks SessionID.
			ext["reply_scope"] = "chat:" + string(kind)
		case thread != "":
			ext["reply_scope"] = "thread:" + thread
		case chatID != "" && topicID != "" && kind != ChatKindDirect:
			ext["reply_scope"] = "topic"
		default:
			ext["reply_scope"] = "message:" + m.ID
		}
	}
	return ext
}

// PrivateReply reports whether a run whose routing is ext (PluginRunExt) answers the owner alone: a direct chat, or a
// message that names no chat kind and no chat, topic or thread either, as a channel of private chats only sends (a
// personal WeChat bot). A mention in someone else's chat, a group, a topic, and a chat of unknown kind that has a name
// or an id are not: what the answer carries is seen by others there (#14462). docs/extensions/channels.md ("Writing a
// channel extension") states this default for extensions: one whose messages can come from a group or a topic names it.
func PrivateReply(ext map[string]string) bool {
	if ext["public"] != "" {
		return false
	}
	switch ChatKind(ext["chat_kind"]) {
	case ChatKindDirect:
		return true
	case ChatKindGroup, ChatKindTopic:
		return false
	}
	return ext["chat"] == "" && ext["chat_id"] == "" && ext["thread"] == "" && ext["topic_id"] == "" &&
		(ext["reply_scope"] == "" || strings.HasPrefix(ext["reply_scope"], "message:"))
}

// TrimAnswer is an answer's text without the blank space around it, as strings.TrimSpace has it, except that a first
// line indented as code (four columns, or a tab) keeps its indent: trimmed, indented code would read as text, and a
// Markdown picture in it as one to send (#14462).
func TrimAnswer(text string) string {
	rest := text
	for {
		line, after, more := strings.Cut(rest, "\n")
		if strings.TrimSpace(line) != "" || !more {
			break
		}
		rest = after
	}
	if strings.HasPrefix(rest, "\t") || strings.HasPrefix(rest, "    ") {
		return strings.TrimRight(rest, " \t\r\n")
	}
	return strings.TrimSpace(text)
}

// SharesReplyDestination reports whether the channel routing metadata allows one reply to cover both runs.
func (r *Run) SharesReplyDestination(o *Run) bool {
	for _, key := range [...]string{"chat", "thread", "chat_id", "topic_id", "reply_scope"} {
		if r.Ext[key] != o.Ext[key] {
			return false
		}
	}
	return true
}

// How long a run waits, and on what.
const (
	RunMost    = 4 * time.Hour
	HeldMost   = 2 * time.Hour
	QuietGrace = 20 * time.Second // not seen working: the turn may not have started
	EmptyGrace = 2 * time.Minute  // no words yet and not seen working
	QueuedMost = 10 * time.Minute // the message is not in the conversation yet: it waits behind another turn
	// AnswerSettle is how long a turn read as over without words at its end is read again before it counts as one
	// without an answer: the node says a turn is over a moment before its last words are in the transcript.
	AnswerSettle = 10 * time.Second
	// InFlightMost bounds how long a run waits out a turn whose transcript ends in a tool call while the conversation
	// says it is not working: new items keep it waiting, and silence past this lets the usual settle rule run.
	InFlightMost  = 3 * time.Minute
	MissingAfter  = 3 * time.Minute // the conversation is not listed (closed, deleted)
	OfflineGrace  = time.Minute
	HeldIdleMost  = 10 * time.Minute // a held run's background work ended without a word
	ProbeLen      = 24
	ProgressAfter = 5 * time.Second
	ProgressEvery = 3 * time.Second
	ProgressIdle  = 12 * time.Second // the elapsed time moves on even without new steps
	TypingEvery   = 5 * time.Second
)

// Fold adds an earlier run on the same conversation to r: one answer covers both messages.
func (r *Run) Fold(o *Run) {
	switch {
	case o.Base < r.Base || r.Base == 0:
		r.Base, r.BaseHistory = o.Base, o.BaseHistory
	case !o.Held && o.BaseHistory != "" && o.BaseHistory != r.BaseHistory:
		// A history rewrite happened between the earlier run and this one: retain the earlier generation so
		// ReadTurn knows to rescan if the earlier message landed at or before Base.
		r.BaseHistory = o.BaseHistory
	}
	if o.Started.Before(r.Started) {
		r.Started = o.Started
	}
	if o.DeliveredAt.After(r.DeliveredAt) {
		r.DeliveredAt = o.DeliveredAt
	}
	r.Folded = append(append(r.Folded, o.Folded...), Folded{ReplyTo: o.ReplyTo, Ext: o.Ext})
	r.MsgIDs = append(slices.Clone(o.MsgIDs), r.MsgIDs...)
	// An earlier run that names no message (it started the conversation, read from its base on) stays one of the
	// messages answered: without this the fold names only the later one and the first answer is lost (#4746). Voice
	// names that one by its probe alone, from base 0 (it is the conversation's first line). A held run names none
	// either, but it was answered already.
	if o.Head || len(o.MsgIDs) == 0 && (o.Probe == "" || o.Base == 0) && !o.Held {
		r.Head = true
	}
	if r.Probe == "" {
		r.Probe = o.Probe
	}
}

// Unfold takes message ref (msgID: its client_msg_id) out of a run that answers others too, as when the owner
// recalled it: the others are still answered. When ref is the run's own message, the latest folded one takes its
// place (the answer replies to it, its reaction is the run's). It returns what ref had (its reply ref and reaction);
// false when the run answers only ref, or does not answer it.
func (r *Run) Unfold(ref, msgID string) (Folded, bool) {
	if len(r.Folded) == 0 || ref == "" {
		return Folded{}, false
	}
	var out Folded
	if r.ReplyTo == ref {
		out = Folded{ReplyTo: ref, Ext: map[string]string{}}
		if rx := r.Ext["reaction"]; rx != "" {
			out.Ext["reaction"] = rx
		}
		last := r.Folded[len(r.Folded)-1]
		r.Folded = slices.Clone(r.Folded[:len(r.Folded)-1])
		r.ReplyTo = last.ReplyTo
		if r.Ext == nil {
			r.Ext = map[string]string{}
		}
		delete(r.Ext, "reaction")
		if rx := last.Ext["reaction"]; rx != "" {
			r.Ext["reaction"] = rx
		}
	} else {
		i := slices.IndexFunc(r.Folded, func(f Folded) bool { return f.ReplyTo == ref })
		if i < 0 {
			return Folded{}, false
		}
		out = r.Folded[i]
		r.Folded = slices.Delete(slices.Clone(r.Folded), i, i+1)
	}
	r.MsgIDs = slices.DeleteFunc(slices.Clone(r.MsgIDs), func(id string) bool { return id == msgID })
	return out, true
}

// Look is the conversation as it is now, for Check.
type Look struct {
	Now time.Time
	// Exists: the conversation is listed; Online: its machine is connected.
	Exists, Online bool
	Working        bool      // working, starting, or running standalone compaction
	Waiting        bool      // blocked on the owner, or a card waits for an answer
	Offline        bool      // the conversation's own status is offline
	Background     int       // background work still running (commands, Monitors, subagents)
	Failed         bool      // its last turn ended in a model API error
	Lang           i18n.Lang // what the notes are written in (the user's language; zh-Hans when unknown)
}

// Action is what Check says to do.
type Action int

const (
	Wait   Action = iota
	Read          // read the answer now (then Decide)
	Finish        // stop waiting: Step.Note says why
)

// End is how a run ended, for a sink that shows it (the Feishu card's last line).
type End string

const (
	EndDone      End = ""
	EndStopped   End = "stopped"   // interrupted (/stop, the app, the terminal)
	EndError     End = "error"     // the turn failed or returned no answer after recovery
	EndGaveUp    End = "gave_up"   // not done in RunMost (HeldMost for a held run)
	EndGone      End = "gone"      // the conversation was closed or deleted
	EndOffline   End = "offline"   // its machine is offline
	EndRecalled  End = "recalled"  // the owner recalled the message it answers
	EndUnrelated End = "unrelated" // an ordinary user turn superseded a held wait; send nothing
)

// Step is Check's verdict.
type Step struct {
	Do   Action
	Note string
	End  End // with Finish
}

// Check looks at a run against the conversation now: wait, read the answer, or give up. It marks the run Seen when
// the conversation works.
func (r *Run) Check(l Look) Step {
	age := l.Now.Sub(r.Started)
	gaveUp := EndGaveUp
	if l.Offline || !l.Exists && !l.Online {
		gaveUp = EndOffline
	}
	// Both limits end with a word. A held run has no progress card left (it gave the card back with its message), so an
	// ending without a note would be a quiet one: nothing would be said anywhere, and the owner would never hear that
	// the wait is over.
	if (r.Held && age > HeldMost) || age > RunMost {
		return Step{Do: Finish, End: gaveUp, Note: i18n.T(l.Lang, "channel-turns.gave_up", i18n.Args{"took": Duration(l.Lang, age)})}
	}
	if !l.Exists {
		if l.Now.Sub(r.WaitFrom()) > MissingAfter && l.Online {
			return Step{Do: Finish, End: EndGone, Note: i18n.T(l.Lang, "channel-turns.gone")}
		}
		return Step{Do: Wait}
	}
	if l.Working {
		r.Seen = true
		return Step{Do: Wait}
	}
	if l.Waiting {
		return Step{Do: Wait} // waiting on the owner: what it asks goes out as an ask
	}
	if !r.Seen && l.Now.Sub(r.WaitFrom()) < QuietGrace {
		return Step{Do: Wait}
	}
	if l.Offline && l.Now.Sub(r.WaitFrom()) < OfflineGrace {
		return Step{Do: Wait}
	}
	return Step{Do: Read}
}

// Reading is what reading the conversation found.
type Reading struct {
	// receiptTail identifies the watched input at the end of this transcript, even if its answer is not yet confirmed.
	receiptTail   bool
	receiptLastID string // guards a continuation-only page against history renumbering
	Answer        string // the turn's answer ("" when it has no words)
	Found         bool   // the run's message is in the conversation
	Last          int    // the last line read
	// History is the transcript history generation observed while reading ("" when the source reports none).
	History string
	// Rescanned reports that ReadTurn recovered the turn by scanning from the start after a history change or seq shrink.
	Rescanned bool
	// Stopped is why a turn without words ended, when the conversation says (Stopped): an API error, an interruption.
	Stopped string
	// Words: the turn's items end in the assistant's words (else its last words may not be written yet).
	Words bool
	// Completed: the last answered turn's items end in the assistant's words and carry a closing turn_duration
	// marker belonging to that turn, proving it finished cleanly before a subsequent restart or offline blip.
	Completed bool
	// InFlight: the turn's items end in a tool call or its result, with no turn_duration after them — the turn is
	// still running, whatever the conversation's status says (#31323).
	InFlight bool
	// LastItemAt is the newest timestamp the turn's items carry (zero when the transcript has none).
	LastItemAt time.Time
	// Mixed: the turn also took in a message from another destination, so Answer speaks to more than this run's.
	Mixed bool
	// Requests are the run's own messages, set with Answer.
	Requests []string
	openSeq  int // the run's first message was absorbed into a turn that began before this seq (OpenedElsewhere)
	// Unrelated: an ordinary user turn followed a held run, rather than the background wake it was waiting for.
	Unrelated bool
}

// Result is what to send when a run is over (or held: answered once, waiting on its background work).
type Result struct {
	// ReceiptOnly closes an earlier watch without claiming the conversation's current turn.
	ReceiptOnly bool
	Answer      string
	Note        string
	Held        bool
	End         End // how a final one ended
	Last        int
	// History is the transcript history generation the read ended in ("" when unknown).
	History string
	// Rescanned reports that the read recovered from a renumbered or shrunk transcript.
	Rescanned bool
	// Quiet: no answer to send (a held run whose background work ended without a word, or one superseded by an
	// unrelated user turn). End tells those cases apart; EndUnrelated suppresses the quiet ending card too.
	Quiet bool
	// Stopped is why the turn ended without words, when known (Reading.Stopped).
	Stopped string
	// Mixed: Answer was written for several destinations and must not be sent (WithholdMixed). Withheld: it was replaced by a neutral line.
	Mixed, Withheld bool
}

// MarkNoAnswer explains a silent or placeholder reply once recovery is exhausted.
// The explanation must not turn that failure into a successful completion.
func (res *Result) MarkNoAnswer(lang i18n.Lang) {
	reason := i18n.T(lang, "assistant-channels_runs.reason_silent")
	if Placeholder(res.Answer) {
		reason = i18n.T(lang, "assistant-channels_runs.reason_placeholder", i18n.Args{"text": strings.TrimSpace(res.Answer)})
	}
	res.Answer = i18n.T(lang, "assistant-channels_runs.no_answer", i18n.Args{"reason": reason})
	res.End = EndError
}

// Decide is, after reading, whether the run is answered: nil to keep waiting.
// The caller handles a missing answer without borrowing another turn's words.
func (r *Run) Decide(rd Reading, l Look) *Result {
	held := l.Background > 0
	if r.Held && rd.Unrelated {
		return &Result{Quiet: true, End: EndUnrelated, Last: rd.Last, History: rd.History, Rescanned: rd.Rescanned}
	}
	if rd.InFlight && rd.Stopped == "" && !l.Failed && !rd.LastItemAt.IsZero() && l.Now.Sub(rd.LastItemAt) < InFlightMost {
		return nil // the turn may still be running or resume after a restart
	}
	if strings.TrimSpace(rd.Answer) == "" {
		switch {
		case held:
			return nil
		case r.Held && l.Now.Sub(r.WaitFrom()) < HeldIdleMost:
			return nil
		case r.Held:
			// Its background work ended without more to say: a quiet end, which still says how that turn ended (it may
			// have been interrupted or failed, or its computer gone offline), so a bad ending is not reported as done
			// (#4228).
			return &Result{Quiet: true, Last: rd.Last, History: rd.History, Rescanned: rd.Rescanned, Stopped: rd.Stopped, End: endOf(rd, l)}
		case !r.Seen && l.Now.Sub(r.WaitFrom()) < EmptyGrace:
			return nil // not started yet (queued behind another message, a slow start)
		}
	}
	res := &Result{Answer: rd.Answer, Mixed: rd.Mixed, Held: held, Last: rd.Last, History: rd.History, Rescanned: rd.Rescanned}
	if strings.TrimSpace(rd.Answer) == "" {
		res.Stopped = rd.Stopped
	}
	if held {
		res.Note = i18n.T(l.Lang, "channel-turns.background", i18n.Args{"count": l.Background})
	} else {
		res.End = endOf(rd, l)
	}
	return res
}

// endOf is how a run ended, from the signals both an end without words and a quiet one have: the turn's last notice
// (an interruption, a model API error), the conversation's failed turn, and its machine going offline.
func endOf(rd Reading, l Look) End {
	switch {
	case rd.Stopped == transcript.InterruptedNotice:
		return EndStopped
	case strings.HasPrefix(rd.Stopped, transcript.APIErrorPrefix) || l.Failed:
		return EndError
	case l.Offline:
		if rd.Completed && strings.TrimSpace(rd.Answer) != "" {
			return EndDone // the turn already completed and wrote its answer before the machine went offline/restarted
		}
		return EndOffline // cut off by its machine going offline, words or not
	}
	return EndDone
}

// Hold makes r wait for the turn its background work starts, from last on: answered once already. Started stays at
// the original message, so later holds cannot renew HeldMost; HeldAt restarts only the per-continuation grace periods.
func (r *Run) Hold(last int, now time.Time) {
	r.HoldIn(last, "", false, now)
}

// HoldIn is Hold with the history generation and rescan status from the turn that just ended, so Base moves to the
// real end seq in the new history instead of staying stuck on an inflated pre-export seq.
func (r *Run) HoldIn(last int, history string, renumbered bool, now time.Time) {
	r.advanceBase(last, history, renumbered)
	if r.Started.IsZero() {
		r.Started = now
	}
	r.HeldAt = now
	r.MsgIDs, r.Probe, r.Head, r.Seen, r.Held, r.Folded, r.Again, r.FollowContinuations = nil, "", false, false, true, nil, time.Time{}, false
}

// Find is where the run's message is in items: by its client_msg_id, else by its probe (holds says whether a user
// item holds it, for one cut for pages); 0, true for a run that has neither (everything after Base is new).
func (r *Run) Find(items []proto.Item, holds func(proto.Item) bool) (int, bool) {
	if r.Head || len(r.MsgIDs) == 0 && r.Probe == "" {
		return 0, true
	}
	for i, it := range items {
		if it.ClientMsgID != "" && slices.Contains(r.MsgIDs, it.ClientMsgID) {
			return i, true
		}
	}
	if r.Probe == "" {
		return 0, false
	}
	if holds == nil {
		holds = func(it proto.Item) bool { return strings.Contains(it.Text, r.Probe) }
	}
	waitFrom := r.WaitFrom()
	// Legacy compatibility for older nodes that do not echo client_msg_id on the first (cached) read:
	// allow Probe matching only when the item carries no client_msg_id at all (or the run has no MsgIDs).
	// Items carrying a different client_msg_id are always rejected; live fallback clears Probe so only
	// exact original client_msg_id matching is permitted.
	for i, it := range items {
		if it.Role == "user" && it.Kind == proto.KindText && (len(r.MsgIDs) == 0 || it.ClientMsgID == "") &&
			(it.TS.IsZero() || !it.TS.Before(waitFrom)) && holds(it) {
			return i, true
		}
	}
	return 0, false
}

// Answer picks a turn's answer out of its items: every text the assistant wrote after the last message it was given
// (a message taken mid-turn) or notice, in order, but the passing lines said right before a tool call
// (transcript.AnswerParts, the rule the push body follows); without any after those, its last text. A report written
// before a tool call is part of the answer, not only the words after the last call. A turn that ended with nothing to say
// (CodexHeartbeatQuiet) has none, whatever it wrote on the way.
func Answer(items []proto.Item) []proto.Item {
	var texts []proto.Item
	var parts []transcript.AnswerPart
	// placeholderMarks indexes texts/parts that are a terminal whole-reply sentinel
	// projected as folded thinking. Indices are per reset segment, so a notice or a
	// new user input clears the segment and the marks together.
	placeholderMarks := map[int]bool{}
	var last *proto.Item
	for i, it := range items {
		switch {
		case it.CodexHeartbeatQuiet:
			last, texts, parts, placeholderMarks = nil, nil, nil, map[int]bool{}
		case it.Role == "assistant" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "":
			last = &items[i]
			texts = append(texts, it)
			parts = append(parts, transcript.AnswerPart{Text: it.Text})
		case it.Role == "assistant" && it.Kind == proto.KindThinking && it.FullSize == 0 &&
			transcript.ReplyPlaceholder(it.Text):
			// The node projects a whole-reply sentinel (foreground work or a background round) as folded
			// thinking. Keep it as the terminal placeholder answer for a bare turn so channel recovery still
			// asks again and names the sentinel. When AnswerParts also retains substantive text, the sentinel
			// is terminal classification only: appending it would join the runtime words onto the report,
			// stop Placeholder matching the whole answer and leak the sentinel into the channel message.
			last = &items[i]
			idx := len(texts)
			texts = append(texts, it)
			parts = append(parts, transcript.AnswerPart{Text: it.Text})
			placeholderMarks[idx] = true
		case it.Kind == proto.KindToolUse:
			if n := len(parts); n > 0 {
				parts[n-1].BeforeTool = true
			}
		case it.Kind == proto.KindNotice || it.Role == "user" && it.Kind == proto.KindText:
			texts, parts, placeholderMarks = nil, nil, map[int]bool{}
		}
	}
	if len(texts) == 0 {
		if last != nil {
			return []proto.Item{*last}
		}
		return nil
	}
	keep := transcript.AnswerParts(parts)
	// Drop the sentinel only when real text survives; a turn whose only retained block is the sentinel
	// keeps it so the placeholder classification and recovery path are unchanged.
	substantive := make([]int, 0, len(keep))
	for _, i := range keep {
		if !placeholderMarks[i] {
			substantive = append(substantive, i)
		}
	}
	if len(substantive) > 0 {
		keep = substantive
	}
	out := make([]proto.Item, 0, len(keep))
	for _, i := range keep {
		out = append(out, texts[i])
	}
	return out
}

// StoppedMost bounds the reason Stopped gives.
const StoppedMost = 300

// Stopped is why a turn ended when its items end on a model API error or "Interrupted" (the notices the transcript parser
// writes for them, transcript.APIErrorPrefix / InterruptedNotice) rather than on words: StopReason of its text.
// Compactions after it (an idle conversation compacted, Persona's /compact) are passed over; any other ending gives
// "", other notices too (goals, a task reporting back, Codex events, command output).
func Stopped(items []proto.Item) string {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == proto.KindThinking, it.TurnDuration != nil, it.Kind == proto.KindText && strings.TrimSpace(it.Text) == "":
			continue
		case it.Kind != proto.KindNotice || it.Task != nil:
			return ""
		case compaction(it):
			continue
		}
		text := strings.TrimSpace(it.Text)
		if text == transcript.InterruptedNotice || strings.HasPrefix(text, transcript.APIErrorPrefix) {
			return StopReason(text)
		}
		return ""
	}
	return ""
}

// compaction: a notice that the context was compacted, which says nothing of how the turn before it ended.
func compaction(it proto.Item) bool {
	if it.Compact != nil {
		return true
	}
	switch strings.TrimSpace(it.Text) {
	case transcript.CompactedNotice, transcript.CompactSummaryNotice, transcript.CompactNotice:
		return true
	}
	return false
}

// StopReason is text as the reason a turn stopped: on one line, cut to StoppedMost runes.
func StopReason(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > StoppedMost {
		text = string(r[:StoppedMost]) + "…"
	}
	return text
}

// Working reports whether the conversation is starting, turning, or running standalone compaction. A done/idle
// status during compaction is not the end of the wait: the substantive answer can follow the compaction.
func Working(s proto.Session) bool {
	return s.Status != proto.StatusOffline && (s.Status == proto.StatusWorking || s.Starting || s.Compaction.Running())
}

// Background is how much background work a conversation still runs (commands, Monitors, subagents).
func Background(s proto.Session) int {
	n := s.BlockingBackgroundCount()
	for _, a := range s.Subagents {
		if a.Running {
			n++
		}
	}
	return n
}

// Probe is a piece of what the owner wrote, to find the message in the transcript: its first line; else something
// only it has (fallbacks, in order).
func Probe(text string, fallbacks ...string) string {
	for _, s := range append([]string{text}, fallbacks...) {
		for _, l := range strings.Split(s, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				r := []rune(l)
				return string(r[:min(len(r), ProbeLen)])
			}
		}
	}
	return ""
}

// Duration is d for people in l: "12 s", "3 min 4 s", "2 h 5 min" (in l's words).
func Duration(l i18n.Lang, d time.Duration) string {
	s := int(d.Round(time.Second).Seconds())
	switch {
	case s < 60:
		return i18n.T(l, "channel-turns.seconds", i18n.Args{"s": s})
	case s < 3600:
		return i18n.T(l, "channel-turns.minutes", i18n.Args{"m": s / 60, "s": s % 60})
	}
	return i18n.T(l, "channel-turns.hours", i18n.Args{"h": s / 3600, "m": s % 3600 / 60})
}
