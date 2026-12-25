package taint

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type externalDataTurnContextKey struct{}

const (
	// ExternalDataTurnTTL bounds in-memory external-data-turn taint marks when a TurnEnded event is missed.
	ExternalDataTurnTTL = 2 * time.Hour

	maxExternalDataMarks = 512
)

// Tracker keeps which turns run third-party content: a mark per message that brings it into a conversation, and the
// marks tools set in a running turn (the state machine below). Its methods are safe for concurrent use. The zero
// Tracker is ready to use, on the wall clock; a nil Tracker taints nothing.
type Tracker struct {
	mu               sync.Mutex
	extDataTurns     map[externalDataKey]externalDataMark // the marks tools set in the running turn
	extDataShares    map[externalDataKey]externalDataMark // the marks of id-less shared messages in the running turn
	extDataTaken     map[externalDataKey]externalDataMark // the message mark the running turn's start took
	extDataLines     map[string][]externalDataMark        // a conversation's messages' marks, oldest first
	extDataRunning   map[string]time.Time                 // conversations with a turn seen running, since when
	extDataRan       map[ranKey]externalDataMark          // the marks ended turns took, by message, dated by the end
	extDataSeq       uint64                               // orders the tries sent and the turn starts
	extDataNode      map[nodeKey]externalDataMark         // the marks of the messages the node reports its turn runs
	extDataReports   map[string]time.Time                 // when the node last reported a conversation's turn, by reportKey
	extDataFirst     map[externalDataKey]nodeFirst        // a report naming a message not marked yet (node_turns.go)
	extDataQueues    map[externalDataKey]queueSeen        // a conversation's queue, as a list last showed it (queued_inputs.go)
	extDataPending   map[ranKey]pendingSends              // inputs sent while no turn was seen running, for the node's answer
	extDataEarly     map[externalDataKey]externalDataMark // conversations whose line may run a start early (queued_inputs.go)
	handledHumanMsgs map[handledHumanMsgKey]handledHumanMsgEntry
	sessionTaints    map[externalDataKey]sessionTaintEntry
	clearedAt        map[externalDataKey]time.Time
	pivotBreakers    map[externalDataKey]taintPivotRecord
	pivotSnap        atomic.Pointer[taintPivotCache]
	now              atomic.Pointer[func() time.Time] // nil: the wall clock
}

// New makes a Tracker reading the time from now (the wall clock when nil).
func New(now func() time.Time) *Tracker {
	e := &Tracker{}
	e.SetClock(now)
	return e
}

// SetClock makes the tracker read the time from now (the wall clock when nil).
func (e *Tracker) SetClock(now func() time.Time) {
	if e == nil {
		return
	}
	if now == nil {
		e.now.Store(nil)
		return
	}
	e.now.Store(&now)
}

// nowUTC is the tracker's clock in UTC.
func (e *Tracker) nowUTC() time.Time {
	if e != nil {
		if now := e.now.Load(); now != nil {
			return (*now)().UTC()
		}
	}
	return time.Now().UTC()
}

// WithExternalDataTurnContext marks ctx as executing inside an untrusted external-data turn.
func WithExternalDataTurnContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, externalDataTurnContextKey{}, true)
}

// IsExternalDataTurnContext reports whether ctx was tagged as an untrusted external-data turn.
func IsExternalDataTurnContext(ctx context.Context) bool {
	v, _ := ctx.Value(externalDataTurnContextKey{}).(bool)
	return v
}

type externalDataKey struct {
	machine string
	session string
}

func (k externalDataKey) before(o externalDataKey) bool {
	return k.session < o.session || k.session == o.session && k.machine < o.machine
}

// ranKey names a message (its client_msg_id or once_id) in a conversation.
type ranKey struct{ session, id string }

func (k ranKey) before(o ranKey) bool {
	return k.session < o.session || k.session == o.session && k.id < o.id
}

// markKey is a key of a map of marks, ordered to break ties among marks of the same age.
type markKey[K any] interface {
	comparable
	before(K) bool
}

// untrustedQuoteTag opens quoted or forwarded third-party content a channel wrapped with
// prompts.RenderUntrustedQuotedContent; a turn carrying it is tainted as reasonUntrustedQuote.
const (
	untrustedQuoteTag    = "<untrusted_quoted_content>"
	reasonUntrustedQuote = "untrusted_quote"
	reasonMeetingTurn    = "meeting_turn"
	reasonShareVia       = "external_share_via"
)

type handledHumanMsgKey struct {
	machine     string
	session     string
	clientMsgID string
}

type handledHumanMsgEntry struct {
	at    time.Time
	count int
}

// A message that brings third-party text into a conversation gets a mark, and while a conversation holds a mark its
// outward writes ask the owner first. Each conversation keeps its messages' marks in one line, oldest first, whatever
// machine they were sent on, and the whole line taints it: a turn that runs a message is tainted however late its
// start is seen (fail closed). A turn start takes the mark at the head of the line, and the end of that turn ends it.
// Only the node's report of the turn that runs a message gives its mark to another turn: not its line found in the
// transcript, a session.echo, the owner's words or a relay leaving the queue, since none of them says which turn runs
// the message. What a tool brings into a turn taints that turn on its own, apart from the message marks it took. Each
// event does this:
//
//   - Sent (TrackTurnSource, NoteSendTurn, MarkExternalDataTurnForMessage): the message's mark joins the end of the
//     line under its id (its client_msg_id, or a relay's once_id); the same id sent again keeps its place, and a
//     quote with no id always gets a mark of its own. Sent while no turn is seen running and with no mark ahead of
//     it, the mark waits out one turn start: a turn whose start was not seen yet may be running ahead of the message.
//     A new conversation's first message (NoteFirstTurn) has no turn ahead of it and waits out none. A shared
//     message with no id (nothing names it) taints the running turn instead, as tools do, under a mark of its own: a
//     share's mark never takes the place of a tool's, nor of another message's mark under the same id. An input with
//     no third-party content (the owner's message, a wake, an app's message to an Agent) takes a place in the line
//     that marks nothing (queued_inputs.go): sent while a turn is seen running, or answered or reported queued, where
//     it was sent; so a message queued behind it waits for its own turn. The node's answer that it was not queued
//     takes the place out. An answer that it was queued may come after turn starts took the marks of
//     messages sent after it: the last mark they took comes back to the head of the line, from the running turn or
//     from one that ended, since the message of that mark has not run yet or runs now (takenAfterLocked).
//   - Answered (TrackSendAnswer): queued: true, the message waits behind a running turn; queued: false, no turn runs
//     ahead of it, so a wait ends. An answer that does not say (an older node's, or a try the node could not tell)
//     counts as in doubt, as a lost one or one that cannot be read does: the message may wait behind a turn. Queued
//     or in doubt, a mark a turn took comes back to the head of the line, in doubt only when that turn's start was
//     listed after this try went (the turn may be one the message waits behind), and a mark whose turn ended already
//     comes back too, waiting out no start; queued, a mark still in the line waits out one start when no turn is seen
//     running and no mark is ahead of it. A later try of a message whose mark an ended turn took, answered without
//     saying, waits out no start: a node answers a repeat of a message it took before so, and nothing new reaches the
//     conversation (a lost first try makes the later one a new delivery, which a node answers queued or not); so does
//     one the node answers as a duplicate (a repeat replaying its first send's receipt, queued or not). Refused before
//     the node took it, the message's mark goes, unless an earlier try may have delivered the message, and a start it
//     waited out passes to what stood behind it; the turn's tools' taint stays. A mark that goes after a late answer
//     gave it back from a turn's start stays with the turn running then, as a tool's would, to that turn's end: there
//     it may stand for the mark of the message that turn runs, which an earlier turn's start took.
//   - Turn started (NoteExternalDataTurnListed): marks older than ExternalDataTurnTTL leave the head of the line; the
//     head mark then waits out this start or becomes the turn's mark (a queued input's place goes with the start). A turn seen running that may have begun
//     earlier (the session's first list, its node back from offline) takes no mark, and a start seen while a turn is
//     already marked running (the same turn listed again, or one whose end was not seen) moves none. A start that
//     finds nothing in the line to take, or that the head waits out, sets a line that ran a start early in step again.
//   - Turn ended (ClearExternalDataTurnOnTurnEnded, an interrupted turn too): the turn's marks end, its tools', its
//     id-less shares' and the message mark it took, whose message is remembered as run for ExternalDataTurnTTL; the
//     message mark comes back to the head of the line instead while the queue a list last showed holds an input
//     (queued_inputs.go): what a list shows only keeps a mark. While the line may run a turn start early (a send heard
//     of twice, queued_inputs.go), the ended turn's message mark taints the turn after it as well: that turn may be
//     the one that runs the message.
//   - Owner spoke (ClearExternalDataTurnForHumanSend, ClearExternalDataTurnForUserSpoke): non-empty words with no
//     third-party content end the marks of the running turns (the ones their starts took, the node reports running, and
//     tools set) and those of what the owner's own devices shared (via: the share sheet, Siri), but the spoken
//     message's own; the line's other marks, whose messages have not run, stay (clearAllExternalMarksLocked), as does a
//     mark an ended turn left for a turn not seen running yet, and a mark a start took is remembered as an ended turn's
//     is, for a late answer that gives it back. Blank events or words carrying third-party content end only the shared
//     ones (ownerSpokeLocked).
//   - The node reports which message its numbered turn opens with, or takes in, and when the turn ends, and when a
//     message it held goes in (node_turns.go): the message's mark becomes that turn's, wherever it was, until the node
//     reports that turn, or a later one of its process, over.
//   - Restart (RestoreRelayMark): a relay row the node queued, or that went out in doubt, gets its mark back at the
//     end of the line when the queue loads, dated by its last try. A turn then running ahead of it shows in the
//     session's first list, which takes no mark, so it waits out none.
//   - Any mark older than ExternalDataTurnTTL ends.
//
// What failing closed costs: the turn running when a message is sent is tainted (input queued during a turn can join
// it), and at most one turn after the message's own when its mark could not be taken by that turn's start: it waited
// out a start with no turn in fact ahead of it (sent while no turn was seen running, and answered queued or in doubt);
// it came back after the turn that took it, for an answer that came late or said nothing; that turn's start was not
// shown (queued turns that run back to back while the session stays working), or showed as a turn that may have begun
// before; the message ran before a restart that found its row still queued; or a later try of it went after that
// turn ended and the node answered without saying (its repeat). A message that never runs (its send lost in doubt)
// taints the next two turns at most. A tool's mark ends with the next turn end seen in its conversation: when the
// session list never showed its turn running (the turn ran between two lists), or a side chat's tool marked its idle
// parent, the turns until then are tainted too, for ExternalDataTurnTTL at most. Where the node reports which message
// each turn runs, a message's mark ends with its own turn, and one the node never runs (taken out of its queue)
// taints two turns at most. A runtime that takes queued inputs into the running turn, or one turn, leaves a message
// queued after them its mark one turn longer for each of their places (what a list shows takes none out ahead of a
// mark), and a queue the list shows never draining keeps the mark until ExternalDataTurnTTL. A refused message's mark
// that a late answer gave back keeps the turn running at its refusal tainted to that turn's end. While the line may
// run a turn start early, each message mark taints the turn after the one whose start took it too, until a turn start
// finds nothing in the line: a turn more for each such message where no turn in fact ran ahead unseen, or where a late
// answer gives the mark back as well.
type externalDataMark struct {
	// reason is why the message brings third-party content; "": the place of an input with none (the owner's message,
	// a wake: queued_inputs.go), which marks nothing.
	reason string
	// id names a message: its client_msg_id, or the once_id of a relay (internal/assistant relay_once.go); "": a tool's
	// mark, or a message's that has none.
	id string
	// machine is where the message was sent; "" (a mark restored from the relay queue): any.
	machine string
	// wait is how many turn starts a message's mark lets pass before one takes it (0 or 1).
	wait int
	// tried: a send of the message was answered or went out in doubt, so a later try's refusal leaves the mark; for a
	// place, the node answered its input's send (TrackInputQueued).
	tried bool
	// given: a turn's end gave it back to the line once, as no report said that turn ran it, or it is a repeat of a
	// message that ran (node_turns.go): the next turn end ends it. For a turn's own mark (Tracker.extDataTurns): the
	// turn before left it to this one at its end (queued_inputs.go), so the owner's words end it only once this turn is
	// seen running.
	given bool
	// seen: a list showed the queue holding this input's place (NoteExternalDataQueue).
	seen bool
	at   time.Time
	// turn is the turn the node reports running the message (node_turns.go), for a mark of extDataNode.
	turn nodeTurn
	// sent is when the message's latest try went, and taken when a turn's start took its mark (Tracker.extDataSeq).
	sent, taken uint64
	// heard: the place of a message the manager heard of as the owner's words only (session.user_spoke): its send is to
	// come (placeInputLocked).
	heard bool
}

func (m externalDataMark) on(machine string) bool {
	return machine == "" || m.machine == "" || m.machine == machine
}

func (m externalDataMark) expired(now time.Time) bool { return now.Sub(m.at) > ExternalDataTurnTTL }

// markWait is the wait of a mark about to stand at index i of a line while running says whether a turn is seen
// running: one start, when no running turn and no earlier mark can account for the turn its message may wait behind.
func markWait(i int, running bool) int {
	if i == 0 && !running {
		return 1
	}
	return 0
}

// lineIndex is the index in line of the mark of message id sent on machine, or -1. An id-less message's is the newest
// id-less mark (its dispatch's). A queued input's place is no mark.
func lineIndex(line []externalDataMark, machine, id string) int {
	for i := len(line) - 1; i >= 0; i-- {
		if line[i].reason != "" && line[i].id == id && line[i].on(machine) {
			return i
		}
	}
	return -1
}

// TrackTurnSource inspects a dispatched turn payload and gives a third-party message (a meeting's batch too) a message
// mark under its client_msg_id or once_id, and attaches transitive ContentTaint onto p when tainted.
func (e *Tracker) TrackTurnSource(machine string, p map[string]any, source *proto.MessageSource, isMeeting bool, now time.Time) {
	if e == nil || p == nil {
		return
	}
	id, _ := p["session_id"].(string)
	text, _ := p["text"].(string)
	now = e.at(now)
	incoming := contentTaintFromParam(p[proto.ParamContentTaint])
	var detected *proto.ContentTaint
	if reason := DetectExternalDataTurn(text, source, isMeeting); reason != "" {
		if id != "" {
			e.markMessage(machine, id, turnMessageID(p), reason, false, now)
		}
		origin := reason
		if source != nil && strings.TrimSpace(source.Title) != "" {
			origin = strings.TrimSpace(source.Title)
		}
		detected = proto.NewContentTaint(proto.TaintSourceClassFromReason(reason), origin, "", 1, false, now)
	} else {
		e.InputSent(machine, id, handledHumanToken(turnMessageID(p), text), now) // queued_inputs.go
		if originStr, _ := p["origin"].(string); strings.EqualFold(strings.TrimSpace(originStr), "inbox") {
			detected = proto.NewContentTaint(proto.TaintSourceInbox, "inbox", "", 1, false, now)
		}
	}
	if merged := proto.MergeContentTaint(incoming, detected); merged.Active() {
		if id != "" {
			e.SetSessionContentTaint(machine, id, merged, now)
		}
		PutContentTaint(p, merged)
	}
}

// turnMessageID names the message a dispatch p carries: its client_msg_id, else the once_id every try of a relay goes
// under.
func turnMessageID(p map[string]any) string {
	if id, _ := p["client_msg_id"].(string); strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id)
	}
	id, _ := p["once_id"].(string)
	return strings.TrimSpace(id)
}

// TrackSendAnswer records how the node answered the assistant.send p: answered (with res), refused (not taken), or
// neither (in doubt). See the state machine above.
func (e *Tracker) TrackSendAnswer(machine string, p map[string]any, res json.RawMessage, answered, refused bool, now time.Time) {
	if e == nil || p == nil {
		return
	}
	session, _ := p["session_id"].(string)
	session, machine = strings.TrimSpace(session), strings.TrimSpace(machine)
	text, _ := p["text"].(string)
	source, _ := p["message_source"].(*proto.MessageSource)
	reason := DetectExternalDataTurn(text, source, source != nil && source.Kind == proto.SourceMeeting)
	if reason == "" && answered {
		e.TrackInputQueued(machine, p, res, now)
	}
	if session == "" || reason == "" {
		return
	}
	var answer struct {
		Queued    *bool `json:"queued"` // missing: the node did not say
		Duplicate bool  `json:"duplicate"`
	}
	if answered && json.Unmarshal(res, &answer) != nil {
		answer.Queued, answer.Duplicate, answered = nil, false, false // an answer that cannot be read says nothing: in doubt
	}
	queued, atOnce := answer.Queued != nil && *answer.Queued, answer.Queued != nil && !*answer.Queued
	id := turnMessageID(p)
	now = e.at(now)
	e.mu.Lock()
	defer e.mu.Unlock()
	if reason != "" {
		e.mergeSessionTaintLocked(externalDataKey{machine: machine, session: session}, proto.NewContentTaint(proto.TaintSourceClassFromReason(reason), reason, "", 1, false, now), now)
	}
	if _, _, ok := e.nodeMarkLocked(machine, session, id); ok {
		return // the node said which turn runs it (node_turns.go)
	}
	line := e.extDataLines[session]
	i := lineIndex(line, machine, id)
	_, running := e.extDataRunning[session]
	k, taken, held := e.takenMarkLocked(machine, session, id)
	switch {
	case !answered && refused: // a mark only this try could have delivered goes
		if i >= 0 && !line[i].tried {
			if key := (externalDataKey{machine: machine, session: session}); line[i].taken > 0 && running {
				// A late answer gave it back from a turn's start (takenAfterLocked), where it may stand for the mark of
				// the message the running turn runs: that turn keeps it to its end, as it would a tool's (#39247).
				stays := externalDataMark{reason: line[i].reason, machine: machine, at: now}
				e.extDataTurns = putTurnMark(e.extDataTurns, key, stays, now)
			}
			line = dropPlace(line, i) // the turn it waited out may still run ahead of the message behind it
		} else if i < 0 && held && !taken.tried {
			delete(e.extDataTaken, k)
		}
	case answer.Duplicate && i >= 0 && e.ranLocked(session, id, machine, now): // the node's repeat of a message an ended
		line[i].tried, line[i].wait, line[i].given = true, 0, true // turn ran: nothing new reached it, whatever its receipt says
		if key := (externalDataKey{machine: machine, session: session}); running && !e.holdsLocked(key, now) {
			e.extDataSeq++ // the turn running now, which the repeat's mark waited out, is the one turn it taints
			m := line[i]
			m.taken = e.extDataSeq
			e.extDataTaken = putTurnMark(e.extDataTaken, key, m, now)
			line = slices.Delete(line, i, i+1)
		}
	case answer.Duplicate && held && e.ranLocked(session, id, machine, now): // the same, its mark taken by a turn
		taken.tried, taken.given = true, true // started while the repeat went: that turn's end ends it
		e.extDataTaken[k] = taken
	case atOnce: // no turn runs ahead of it
		if i >= 0 {
			line[i].tried = true
			if !answer.Duplicate {
				line[i].wait = 0
			}
		} else if held {
			taken.tried = true
			e.extDataTaken[k] = taken
		}
	case i >= 0: // queued, or in doubt: it may wait behind a turn
		line[i].tried = true
		if queued {
			line[i].wait = markWait(i, running)
		} else if answered && e.ranLocked(session, id, machine, now) { // a repeat of a message an ended turn ran
			line[i].wait = 0
		}
	case held && !queued && taken.taken < taken.sent: // in doubt, and its turn's start was listed before this try went
		taken.tried = true
		e.extDataTaken[k] = taken
	default: // queued or in doubt, and a turn took its mark or ended already: the mark comes back
		m := externalDataMark{reason: reason, id: id, machine: machine, at: now, sent: e.extDataSeq}
		if held {
			m = taken
			delete(e.extDataTaken, k)
		}
		m.tried, m.wait = true, 0 // the turn that took it runs, or ran: no start goes by unseen
		line = slices.Insert(line, 0, m)
	}
	e.setLineLocked(session, line, now)
}

// ranLocked reports whether the start of a turn that ended took the mark of message id sent on machine in session,
// within ExternalDataTurnTTL.
func (e *Tracker) ranLocked(session, id, machine string, now time.Time) bool {
	k := ranKey{session: session, id: id}
	m, ok := e.extDataRan[k]
	if ok && m.expired(now) {
		delete(e.extDataRan, k)
		return false
	}
	return ok && id != "" && m.on(machine)
}

// takenMarkLocked finds the mark of message id (its client_msg_id or once_id, non-empty) that the start of a turn
// running on machine in session took.
func (e *Tracker) takenMarkLocked(machine, session, id string) (externalDataKey, externalDataMark, bool) {
	if id == "" {
		return externalDataKey{}, externalDataMark{}, false
	}
	for k, m := range e.extDataTaken {
		if k.session == session && m.id == id && m.on(machine) {
			return k, m, true
		}
	}
	return externalDataKey{}, externalDataMark{}, false
}

// RestoreRelayMark rebuilds, when the relay queue loads, the mark of relay id to session from its row: queued (the
// node kept it behind a turn) or tried (when its tries went out; any non-zero one means it may have been delivered).
// A row with no third-party content (DetectExternalDataTurn) has none, and a relay already marked keeps its mark. It
// waits out no start: a turn running ahead of it then is one the session's first list shows, which takes no mark.
func (e *Tracker) RestoreRelayMark(session, id, text string, source *proto.MessageSource, queued bool, tried ...time.Time) {
	session, id = strings.TrimSpace(session), strings.TrimSpace(id)
	if e == nil || session == "" || id == "" {
		return
	}
	var at time.Time
	for _, t := range tried {
		if t.After(at) {
			at = t
		}
	}
	reason := DetectExternalDataTurn(text, source, false)
	if reason == "" || at.IsZero() && !queued {
		return
	}
	now := e.nowUTC()
	if at.IsZero() {
		at = now
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.mergeSessionTaintLocked(externalDataKey{session: session}, proto.NewContentTaint(proto.TaintSourceClassFromReason(reason), reason, "", 1, false, at.UTC()), now)
	line := e.extDataLines[session]
	if lineIndex(line, "", id) >= 0 {
		return
	}
	if _, _, ok := e.takenMarkLocked("", session, id); ok {
		return
	}
	if _, _, ok := e.nodeMarkLocked("", session, id); ok {
		return
	}
	e.extDataSeq++
	line = append(line, externalDataMark{reason: reason, id: id, tried: true, at: at.UTC(), sent: e.extDataSeq})
	e.setLineLocked(session, line, now)
}

// setLineLocked stores session's line, making room among the conversations first when session has none.
func (e *Tracker) setLineLocked(session string, line []externalDataMark, now time.Time) {
	if len(line) == 0 {
		delete(e.extDataLines, session)
		return
	}
	if e.extDataLines == nil {
		e.extDataLines = map[string][]externalDataMark{}
	}
	if _, exists := e.extDataLines[session]; !exists && len(e.extDataLines) >= maxExternalDataMarks {
		e.pruneExternalDataLinesLocked(now)
	}
	e.extDataLines[session] = line
}

// at is now in UTC, or the engine's clock when now is zero.
func (e *Tracker) at(now time.Time) time.Time {
	if now.IsZero() {
		return e.nowUTC()
	}
	return now.UTC()
}

// MarkExternalDataTurn taints session on machine: untrusted quoted content as a message's mark (see the state
// machine above), any other reason as the running turn's, until the next turn end seen there or ExternalDataTurnTTL.
// The owner's words end it only for a message the owner's devices shared (reasonShareVia).
func (e *Tracker) MarkExternalDataTurn(machine, session, reason string, now time.Time) {
	if strings.TrimSpace(reason) == reasonUntrustedQuote {
		e.markMessage(machine, session, "", reason, false, now)
		return
	}
	e.markTurn(machine, session, reason, now)
}

// MarkExternalDataTurnForMessage taints session on machine with the mark of message clientMsgID (when non-empty, or
// for untrusted quoted content): it waits in the conversation's line for the turn that runs the message, so neither a
// previous turn's end nor the owner's words end it first. With no id and another reason it is the running turn's.
func (e *Tracker) MarkExternalDataTurnForMessage(machine, session, clientMsgID, reason string, now time.Time) {
	if strings.TrimSpace(clientMsgID) == "" && strings.TrimSpace(reason) != reasonUntrustedQuote {
		e.markTurn(machine, session, reason, now)
		return
	}
	e.markMessage(machine, session, clientMsgID, reason, false, now)
}

// markTurn taints the turn running on (machine, session) as reason, beside any message mark its start took. A shared
// message's mark (reasonShareVia), which the owner's words end, is kept apart from the others, which they do not.
func (e *Tracker) markTurn(machine, session, reason string, now time.Time) {
	session = strings.TrimSpace(session)
	if e == nil || session == "" {
		return
	}
	now = e.at(now)
	reason = strings.TrimSpace(reason)
	key := externalDataKey{machine: strings.TrimSpace(machine), session: session}
	m := externalDataMark{reason: reason, machine: key.machine, at: now}
	e.mu.Lock()
	defer e.mu.Unlock()
	if reason != "" {
		e.mergeSessionTaintLocked(key, proto.NewContentTaint(proto.TaintSourceClassFromReason(reason), reason, "", 1, false, now), now)
	}
	if reason == reasonShareVia {
		e.extDataShares = putTurnMark(e.extDataShares, key, m, now)
		return
	}
	m.given = e.extDataTurns[key].given // a mark the turn before left for the next one stays that (queued_inputs.go)
	e.extDataTurns = putTurnMark(e.extDataTurns, key, m, now)
}

// sentAgain is the reason of a mark whose message is sent again as reason: a share's never takes the place of
// another's, which the owner's words do not end.
func sentAgain(old, reason string) string {
	if reason == reasonShareVia && old != "" {
		return old
	}
	return reason
}

// putTurnMark stores m under key in marks (made when nil), making room first when key is new and marks is full.
func putTurnMark[K markKey[K]](marks map[K]externalDataMark, key K, m externalDataMark, now time.Time) map[K]externalDataMark {
	if marks == nil {
		marks = map[K]externalDataMark{}
	}
	if _, exists := marks[key]; !exists && len(marks) >= maxExternalDataMarks {
		pruneTurnMarks(marks, now)
	}
	marks[key] = m
	return marks
}

// markMessage puts message id's mark in session's line (first: a new conversation's first message, with no turn
// ahead of it).
func (e *Tracker) markMessage(machine, session, id, reason string, first bool, now time.Time) {
	session = strings.TrimSpace(session)
	if e == nil || session == "" {
		return
	}
	now = e.at(now)
	machine, id, reason = strings.TrimSpace(machine), strings.TrimSpace(id), strings.TrimSpace(reason)
	e.mu.Lock()
	defer e.mu.Unlock()
	if reason != "" {
		e.mergeSessionTaintLocked(externalDataKey{machine: machine, session: session}, proto.NewContentTaint(proto.TaintSourceClassFromReason(reason), reason, "", 1, false, now), now)
	}
	line := e.extDataLines[session]
	e.extDataSeq++
	if id != "" {
		if i := lineIndex(line, machine, id); i >= 0 {
			line[i].reason, line[i].at, line[i].sent = sentAgain(line[i].reason, reason), now, e.extDataSeq
			return
		}
		if k, m, ok := e.takenMarkLocked(machine, session, id); ok {
			m.reason, m.at, m.sent = sentAgain(m.reason, reason), now, e.extDataSeq
			e.extDataTaken[k] = m
			return
		}
		if k, m, ok := e.nodeMarkLocked(machine, session, id); ok {
			m.reason, m.at, m.sent = sentAgain(m.reason, reason), now, e.extDataSeq
			e.extDataNode[k] = m
			return
		}
	}
	_, running := e.extDataRunning[session]
	m := externalDataMark{reason: reason, id: id, machine: machine, at: now, sent: e.extDataSeq}
	if first && e.firstReportedLocked(externalDataKey{machine: machine, session: session}, m, now) {
		return // the node reported the turn running it before it was marked (node_turns.go)
	}
	if !first {
		m.wait = markWait(len(line), running)
	}
	e.setLineLocked(session, append(line, m), now)
}

// NoteExternalDataEchoJSON does nothing; it is kept only so existing callers still compile.
func (e *Tracker) NoteExternalDataEchoJSON(string, string, json.RawMessage) {}

// NoteExternalDataTurnStarted records that a turn started on (machine, session) (NoteExternalDataTurnListed, newTurn).
func (e *Tracker) NoteExternalDataTurnStarted(machine, session string) {
	e.NoteExternalDataTurnListed(machine, session, true)
}

// NoteExternalDataTurnListed records that a turn is running on (machine, session); newTurn: the session was seen
// stopped before, so the turn started now, else (its first list, its node back from offline) it may be one that ran
// already. Unless a turn is already marked running there, the head of the conversation's line waits out this start,
// or, if the turn is new, the turn takes it (beside the marks its tools set).
func (e *Tracker) NoteExternalDataTurnListed(machine, session string, newTurn bool) {
	session, machine = strings.TrimSpace(session), strings.TrimSpace(machine)
	if e == nil || session == "" {
		return
	}
	now := e.nowUTC()
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, running := e.extDataRunning[session]; running {
		return
	}
	if e.extDataRunning == nil {
		e.extDataRunning = map[string]time.Time{}
	}
	if len(e.extDataRunning) >= maxExternalDataMarks {
		pruneOldest(e.extDataRunning, now)
	}
	e.extDataRunning[session] = now
	line := slices.DeleteFunc(e.extDataLines[session], func(m externalDataMark) bool { return m.expired(now) })
	if i := slices.IndexFunc(line, func(m externalDataMark) bool { return m.on(machine) }); i >= 0 {
		if line[i].wait > 0 {
			line[i].wait--
			e.onTimeLocked(machine, session) // the start it waited out is one the line gave to no other turn
		} else if key := (externalDataKey{machine: machine, session: session}); newTurn && !e.holdsLocked(key, now) {
			if m := line[i]; m.reason != "" { // a queued input's place marks nothing: the turn runs that input
				e.extDataSeq++
				m.taken = e.extDataSeq
				e.extDataTaken = putTurnMark(e.extDataTaken, key, m, now)
			}
			line = slices.Delete(line, i, i+1)
		}
	} else {
		e.onTimeLocked(machine, session) // nothing waits: what is sent from here on is in step with the turns
	}
	e.setLineLocked(session, line, now)
}

// pruneOldest drops the entries of m older than ExternalDataTurnTTL and, while m is still full, its oldest.
func pruneOldest(m map[string]time.Time, now time.Time) {
	for k, at := range m {
		if now.Sub(at) > ExternalDataTurnTTL {
			delete(m, k)
		}
	}
	for len(m) >= maxExternalDataMarks {
		oldest, first := "", true
		for k, at := range m {
			if first || at.Before(m[oldest]) || at.Equal(m[oldest]) && k < oldest {
				oldest, first = k, false
			}
		}
		delete(m, oldest)
	}
}

// holdsLocked reports whether the turn on key holds an unexpired message mark its start took (one whose end was not
// seen keeps it, failing closed).
func (e *Tracker) holdsLocked(key externalDataKey, now time.Time) bool {
	m, ok := e.extDataTaken[key]
	return ok && !m.expired(now)
}

// ClearExternalDataTurnOnTurnEnded records that the turn running on (machine, session) ended (or was interrupted):
// its marks end, its tools', its id-less shares' and the message mark it took, whose message it remembers as run for
// ExternalDataTurnTTL. The line stays for the turns to come. While the line may run a turn start early
// (queued_inputs.go), the message mark it took taints the next turn as well.
func (e *Tracker) ClearExternalDataTurnOnTurnEnded(machine, session string) {
	session = strings.TrimSpace(session)
	if e == nil || session == "" {
		return
	}
	now := e.nowUTC()
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.extDataRunning, session)
	var next []externalDataMark // the marks this turn leaves for the next one (queued_inputs.go)
	forTurnKeys(e.extDataTaken, machine, session, func(k externalDataKey, m externalDataMark) {
		switch {
		case e.queueHoldsLocked(k, now): // the queue may still hold it (NoteExternalDataQueue)
			m.wait = 0
			e.setLineLocked(session, slices.Insert(e.extDataLines[session], 0, m), now)
		case m.id != "" && !m.given && e.reportsLocked(k, now): // no report said this turn ran it (node_turns.go)
			m.given, m.wait = true, 0
			e.setLineLocked(session, slices.Insert(e.extDataLines[session], 0, m), now)
		default: // its message ran: a later try answered without saying is the node's repeat (TrackSendAnswer)
			e.rememberRanLocked(session, m, now)
			if e.runsEarlyLocked(k.machine, session, now) { // or the next turn runs it: that one is tainted too
				next = append(next, externalDataMark{reason: m.reason, machine: k.machine, given: true, at: now})
			}
		}
	})
	for _, marks := range []map[externalDataKey]externalDataMark{e.extDataTurns, e.extDataShares, e.extDataTaken} {
		forTurnKeys(marks, machine, session, func(k externalDataKey, _ externalDataMark) { delete(marks, k) })
	}
	for _, m := range next {
		e.extDataTurns = putTurnMark(e.extDataTurns, externalDataKey{machine: m.machine, session: session}, m, now)
	}
}

// rememberRanLocked remembers m, a message's mark that the start of a turn in session took and that turn, or the owner's
// words, ended (of those with no id, the last): a late answer to an earlier input's send may show that another input ran
// in that turn (takenAfterLocked).
func (e *Tracker) rememberRanLocked(session string, m externalDataMark, now time.Time) {
	m.at = now
	e.extDataRan = putTurnMark(e.extDataRan, ranKey{session: session, id: m.id}, m, now)
}

// forTurnKeys runs f on the marks of the turn running in session on machine and on the machine-less key (on every key
// of session when machine is "").
func forTurnKeys(marks map[externalDataKey]externalDataMark, machine, session string, f func(externalDataKey, externalDataMark)) {
	machine = strings.TrimSpace(machine)
	for k, m := range marks {
		if k.session == session && (machine == "" || k.machine == "" || k.machine == machine) {
			f(k, m)
		}
	}
}

// ClearExternalDataTurn ends the marks set in the turn running in session on machine (on every machine when ""): its
// tools', and those of the messages with no id that taint it. The message marks in the line, and the one its start
// took, stay. It is an explicit end for a caller that knows the turn is over: the owner's words end only the marks of
// what the owner's devices shared (ownerSpokeLocked).
func (e *Tracker) ClearExternalDataTurn(machine, session string) {
	session = strings.TrimSpace(session)
	if e == nil || session == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, marks := range []map[externalDataKey]externalDataMark{e.extDataTurns, e.extDataShares} {
		forTurnKeys(marks, machine, session, func(k externalDataKey, _ externalDataMark) { delete(marks, k) })
	}
	e.clearSessionContentTaintLocked(machine, session, e.nowUTC())
}

func handledHumanToken(clientMsgID, text string) string {
	if id := strings.TrimSpace(clientMsgID); id != "" {
		return "id:" + id
	}
	if clean := strings.TrimSpace(text); clean != "" {
		sum := sha256.Sum256([]byte(clean))
		return "text:" + hex.EncodeToString(sum[:16])
	}
	return ""
}

// ownerSpokeLocked ends, when the owner spoke in session, the marks of the messages the owner's devices shared
// (reasonShareVia), but not the spoken message's own (keep, when non-empty). The other marks stay: the owner's words
// do not run a message sent before them, nor take third-party text out of the turn running it, which ends with that
// turn. The marks tools set (extDataTurns) stay too, whether or not a turn is seen running: a tool runs in a turn, one
// the session list may not show yet, or a side chat's while its parent conversation is idle.
func (e *Tracker) ownerSpokeLocked(machine, session, keep string) {
	ends := func(m externalDataMark) bool { return m.reason == reasonShareVia && (keep == "" || m.id != keep) }
	for _, marks := range []map[externalDataKey]externalDataMark{e.extDataShares, e.extDataTaken} {
		forTurnKeys(marks, machine, session, func(k externalDataKey, m externalDataMark) {
			if ends(m) {
				delete(marks, k)
			}
		})
	}
	if line := e.extDataLines[session]; len(line) > 0 {
		e.setLineLocked(session, slices.DeleteFunc(line, func(m externalDataMark) bool { return m.on(machine) && ends(m) }), e.nowUTC())
	}
	e.nodeTaintsLocked(machine, session, e.nowUTC(), ends)
}

// ClearExternalDataTurnForHumanSend ends the marks of the messages the owner's devices shared in session
// (ownerSpokeLocked) when a verified owner message is accepted by SendParams, and records clientMsgID (or a text digest
// when no client_msg_id was provided) so a delayed session.user_spoke for that same message cannot end the mark of a
// message shared after it.
// clearAllExternalMarksLocked clears prior session external-data turn marks when the
// authenticated owner starts a clean new turn (preserving queued future third-party relays
// in extDataLines that have not yet started, and preserving keep if non-empty).
func (e *Tracker) clearAllExternalMarksLocked(machine, session, keep string) {
	ends := func(m externalDataMark) bool { return keep == "" || m.id != keep }
	now := e.nowUTC()
	_, running := e.extDataRunning[session]
	for _, marks := range []map[externalDataKey]externalDataMark{e.extDataShares, e.extDataTaken, e.extDataTurns} {
		forTurnKeys(marks, machine, session, func(k externalDataKey, m externalDataMark) {
			// A third-party message's mark a turn's start took that the turn's end gives back (the queue may still
			// hold the message, or no report said the turn runs it) or leaves for the next turn (the line may run a
			// start early), and one an ended turn left for a turn not seen running yet, is a message that may not have
			// run: it stays.
			mayNotHaveRun := m.taken > 0 && (e.queueHoldsLocked(k, now) || m.id != "" && !m.given && e.reportsLocked(k, now) || e.runsEarlyLocked(k.machine, session, now)) ||
				m.taken == 0 && m.given && !running
			mayNotHaveRun = mayNotHaveRun && m.reason != reasonShareVia
			if ends(m) && !mayNotHaveRun {
				if delete(marks, k); m.taken > 0 && m.reason != reasonShareVia {
					e.rememberRanLocked(session, m, now)
				}
			}
		})
	}
	if line := e.extDataLines[session]; len(line) > 0 {
		e.setLineLocked(session, slices.DeleteFunc(line, func(m externalDataMark) bool {
			return m.on(machine) && m.reason == reasonShareVia && ends(m)
		}), now)
	}
	e.nodeTaintsLocked(machine, session, now, ends) // the marks of the turns the node reports running (node_turns.go)
}

func isCleanOwnerText(text string) bool {
	return strings.TrimSpace(text) != "" && DetectExternalDataTurn(text, nil, false) == ""
}

// hasRetainedExternalContentLocked reports whether (machine, session) still holds
// an unexpired external-data mark or a pending third-party relay whose content
// taint must not be cleared by an owner turn.
func (e *Tracker) hasRetainedExternalContentLocked(machine, session string, now time.Time) bool {
	for _, marks := range []map[externalDataKey]externalDataMark{e.extDataTurns, e.extDataShares, e.extDataTaken} {
		retained := false
		forTurnKeys(marks, machine, session, func(k externalDataKey, m externalDataMark) {
			if m.expired(now) {
				delete(marks, k)
			} else if m.reason != "" {
				retained = true
			}
		})
		if retained {
			return true
		}
	}
	if e.nodeTaintsLocked(machine, session, now, nil) {
		return true
	}
	// Preserve content for pending relays, including id-less sends in doubt.
	// Queued clean inputs (reason == "") and an old id-less dispatch without a
	// send may be cleared.
	return slices.ContainsFunc(e.extDataLines[session], func(m externalDataMark) bool {
		return m.reason != "" && m.on(machine) && !m.expired(now) && (m.id != "" || m.tried)
	})
}

func (e *Tracker) applyOwnerClearLocked(machine, session, keep, text string, now time.Time) {
	if isCleanOwnerText(text) {
		e.clearAllExternalMarksLocked(machine, session, keep)
		if !e.hasRetainedExternalContentLocked(machine, session, now) {
			e.clearSessionContentTaintLocked(machine, session, now)
		}
		return
	}
	e.ownerSpokeLocked(machine, session, keep)
}

func (e *Tracker) ClearExternalDataTurnForHumanSend(machine, session, clientMsgID, text string, now time.Time) {
	if e == nil {
		return
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return
	}
	now = e.at(now)
	machine = strings.TrimSpace(machine)
	token := handledHumanToken(clientMsgID, text)
	e.mu.Lock()
	e.applyOwnerClearLocked(machine, session, strings.TrimSpace(clientMsgID), text, now)
	e.placeInputLocked(machine, session, token, false, now) // it may wait behind a turn (queued_inputs.go)
	if token != "" {
		if e.handledHumanMsgs == nil {
			e.handledHumanMsgs = map[handledHumanMsgKey]handledHumanMsgEntry{}
		}
		hk := handledHumanMsgKey{machine: machine, session: session, clientMsgID: token}
		if _, exists := e.handledHumanMsgs[hk]; !exists && len(e.handledHumanMsgs) >= maxExternalDataMarks {
			e.pruneHandledHumanMsgsLocked(now)
		}
		if strings.TrimSpace(clientMsgID) == "" {
			if prev, ok := e.handledHumanMsgs[hk]; ok && now.Sub(prev.at) <= ExternalDataTurnTTL {
				e.handledHumanMsgs[hk] = handledHumanMsgEntry{at: now, count: prev.count + 1}
			} else {
				e.handledHumanMsgs[hk] = handledHumanMsgEntry{at: now, count: 1}
			}
		} else {
			e.handledHumanMsgs[hk] = handledHumanMsgEntry{at: now, count: 1}
		}
	}
	e.mu.Unlock()
}

// MarkIndirectCtx returns ctx tagged as an indirect external-data turn when indirect is true.
func MarkIndirectCtx(ctx context.Context, indirect bool) context.Context {
	if !indirect {
		return ctx
	}
	return WithExternalDataTurnContext(ctx)
}

// ClearExternalDataTurnForMessage ends the marks of the messages the owner's devices shared in session unless ctx marks
// an indirect event or clientMsgID was already handled by SendParams.
func (e *Tracker) ClearExternalDataTurnForMessage(ctx context.Context, machine, session, clientMsgID string) {
	e.ClearExternalDataTurnForUserSpoke(ctx, machine, session, clientMsgID, "")
}

// ClearExternalDataTurnForUserSpoke ends the marks of the messages the owner's devices shared in session but
// clientMsgID's own (ownerSpokeLocked), unless ctx marks an indirect/non-person event or the message (by clientMsgID or
// id-less text digest) was already handled by SendParams. A message that SendParams did not handle (an app's message to
// an Agent, whoever sent it) takes a place in the line (queued_inputs.go).
func (e *Tracker) ClearExternalDataTurnForUserSpoke(ctx context.Context, machine, session, clientMsgID, text string) {
	if e == nil {
		return
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return
	}
	machine = strings.TrimSpace(machine)
	token := handledHumanToken(strings.TrimSpace(clientMsgID), text)
	indirect := IsExternalDataTurnContext(ctx)
	consume := strings.TrimSpace(clientMsgID) == "" && token != "" && !indirect
	now := e.nowUTC()
	e.mu.Lock()
	defer e.mu.Unlock()
	if token != "" && e.isHandledHumanMsgLocked(machine, session, token, consume, now) {
		return
	}
	if DetectExternalDataTurn(text, nil, false) == "" { // an app's message, a picture with no words too: a place (queued_inputs.go)
		e.placeInputLocked(machine, session, token, true, now)
	}
	if indirect {
		return
	}
	e.applyOwnerClearLocked(machine, session, strings.TrimSpace(clientMsgID), text, now)
}

func (e *Tracker) isHandledHumanMsgLocked(machine, session, token string, consume bool, now time.Time) bool {
	if len(e.handledHumanMsgs) == 0 {
		return false
	}
	check := func(k handledHumanMsgKey) bool {
		entry, ok := e.handledHumanMsgs[k]
		if !ok {
			return false
		}
		if now.Sub(entry.at) > ExternalDataTurnTTL {
			delete(e.handledHumanMsgs, k)
			return false
		}
		if consume {
			if entry.count > 1 {
				entry.count--
				e.handledHumanMsgs[k] = entry
			} else {
				delete(e.handledHumanMsgs, k)
			}
		}
		return true
	}
	if machine != "" {
		if check(handledHumanMsgKey{machine: machine, session: session, clientMsgID: token}) {
			return true
		}
		return check(handledHumanMsgKey{machine: "", session: session, clientMsgID: token})
	}
	for k, entry := range e.handledHumanMsgs {
		if k.session != session || k.clientMsgID != token {
			continue
		}
		if now.Sub(entry.at) > ExternalDataTurnTTL {
			delete(e.handledHumanMsgs, k)
			continue
		}
		if consume {
			if entry.count > 1 {
				entry.count--
				e.handledHumanMsgs[k] = entry
			} else {
				delete(e.handledHumanMsgs, k)
			}
		}
		return true
	}
	return false
}

func (e *Tracker) pruneHandledHumanMsgsLocked(now time.Time) {
	for k, entry := range e.handledHumanMsgs {
		if now.Sub(entry.at) > ExternalDataTurnTTL {
			delete(e.handledHumanMsgs, k)
		}
	}
	for len(e.handledHumanMsgs) >= maxExternalDataMarks {
		var oldestKey handledHumanMsgKey
		var oldestAt time.Time
		hasOldest := false
		for k, entry := range e.handledHumanMsgs {
			if !hasOldest || entry.at.Before(oldestAt) ||
				(entry.at.Equal(oldestAt) && (k.session < oldestKey.session || (k.session == oldestKey.session && (k.machine < oldestKey.machine || (k.machine == oldestKey.machine && k.clientMsgID < oldestKey.clientMsgID))))) {
				oldestKey, oldestAt, hasOldest = k, entry.at, true
			}
		}
		if !hasOldest {
			break
		}
		delete(e.handledHumanMsgs, oldestKey)
	}
}

// HasExternalDataTurn reports whether (machine, session) is tainted: a mark of the turn running there (its tools', its
// id-less shares', or the message mark it took), or a message's mark waiting in the conversation's line (sent on
// machine, or restored for any).
func (e *Tracker) HasExternalDataTurn(machine, session string, now time.Time) bool {
	if e == nil {
		return false
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return false
	}
	now = e.at(now)
	machine = strings.TrimSpace(machine)
	e.mu.Lock()
	defer e.mu.Unlock()
	tainted := false
	for _, marks := range []map[externalDataKey]externalDataMark{e.extDataTurns, e.extDataShares, e.extDataTaken} {
		forTurnKeys(marks, machine, session, func(k externalDataKey, m externalDataMark) {
			if m.expired(now) {
				delete(marks, k)
			} else {
				tainted = true
			}
		})
	}
	tainted = e.nodeTaintsLocked(machine, session, now, nil) || tainted
	line := e.extDataLines[session]
	if n := len(line); n > 0 {
		line = slices.DeleteFunc(line, func(m externalDataMark) bool { return m.expired(now) })
		if len(line) != n {
			e.setLineLocked(session, line, now)
		}
	}
	return tainted || slices.ContainsFunc(line, func(m externalDataMark) bool { return m.reason != "" && m.on(machine) })
}

// pruneTurnMarks drops the expired marks and, while marks is still full, the oldest.
func pruneTurnMarks[K markKey[K]](marks map[K]externalDataMark, now time.Time) {
	for k, m := range marks {
		if m.expired(now) {
			delete(marks, k)
		}
	}
	for len(marks) >= maxExternalDataMarks {
		var oldestKey K
		var oldestAt time.Time
		hasOldest := false
		for k, m := range marks {
			if !hasOldest || m.at.Before(oldestAt) || m.at.Equal(oldestAt) && k.before(oldestKey) {
				oldestKey, oldestAt, hasOldest = k, m.at, true
			}
		}
		if !hasOldest {
			break
		}
		delete(marks, oldestKey)
	}
}

// pruneExternalDataLinesLocked drops expired marks from every line and, while the lines are still full, the line
// whose newest mark is oldest.
func (e *Tracker) pruneExternalDataLinesLocked(now time.Time) {
	for session, line := range e.extDataLines {
		if line = slices.DeleteFunc(line, func(m externalDataMark) bool { return m.expired(now) }); len(line) == 0 {
			delete(e.extDataLines, session)
		} else {
			e.extDataLines[session] = line
		}
	}
	for len(e.extDataLines) >= maxExternalDataMarks {
		oldest, oldestAt, first := "", time.Time{}, true
		for session, line := range e.extDataLines {
			at := line[len(line)-1].at
			if first || at.Before(oldestAt) || at.Equal(oldestAt) && session < oldest {
				oldest, oldestAt, first = session, at, false
			}
		}
		delete(e.extDataLines, oldest)
	}
}

// DetectExternalDataTurn inspects a dispatched turn's text, MessageSource, and meeting flag to detect
// untrusted external or stranger-originated content injected into a conversation or Agent session.
func DetectExternalDataTurn(text string, source *proto.MessageSource, isMeeting bool) string {
	if isMeeting {
		return reasonMeetingTurn
	}
	if source != nil {
		if source.Kind == proto.SourceExtension {
			return "extension_event"
		}
		if source.Kind == proto.SourceNotice && strings.EqualFold(strings.TrimSpace(source.Title), "Inbox") {
			return "inbox_notice"
		}
	}
	if strings.Contains(text, "<persona-untrusted-inbox-event>") {
		return "inbox_forward_event"
	}
	if strings.Contains(text, "<persona_inbox_event>") {
		return "external_inbox_event"
	}
	if strings.Contains(text, untrustedQuoteTag) {
		return reasonUntrustedQuote
	}
	if containsFoldASCII(text, untrustedExternalContentTag) {
		return reasonUntrustedExternalContent
	}
	if strings.Contains(text, daemonAlertPromptHeader) {
		return "daemon_alert"
	}
	return ""
}

// NoteSendTurn taints session when a sent message's text or via marker says it carries untrusted content
// (DetectExternalDataSend): MarkExternalDataTurnForMessage under clientMsgID, so the message's own late
// session.user_spoke keeps it.
func (e *Tracker) NoteSendTurn(machine, session, clientMsgID, text string, viaMarked bool, now time.Time) {
	if reason := DetectExternalDataSend(text, viaMarked); reason != "" {
		e.MarkExternalDataTurnForMessage(machine, session, clientMsgID, reason, now)
	} else {
		e.InputSent(machine, session, handledHumanToken(clientMsgID, text), now) // queued_inputs.go
	}
}

// NoteFirstTurn is NoteSendTurn for the first message of a conversation it starts: no turn can run ahead of it, so
// its message mark waits out no start.
func (e *Tracker) NoteFirstTurn(machine, session, clientMsgID, text string, viaMarked bool, now time.Time) {
	switch reason := DetectExternalDataSend(text, viaMarked); {
	case reason == "":
	case strings.TrimSpace(clientMsgID) == "" && reason != reasonUntrustedQuote:
		e.markTurn(machine, session, reason, now)
	default:
		e.markMessage(machine, session, clientMsgID, reason, true, now)
	}
}

// DetectExternalDataSend inspects a SendParams message for untrusted external-share or inbox-event payloads.
func DetectExternalDataSend(text string, viaMarked bool) string {
	if viaMarked {
		return reasonShareVia
	}
	return DetectExternalDataTurn(text, nil, false)
}
