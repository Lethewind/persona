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
// Nothing else gives a message's mark to a turn: not its line found in the transcript, a session.echo, the owner's
// words or a relay leaving the queue, since none of them says which turn runs the message. What a tool brings into
// a turn taints that turn on its own, apart from the message mark its start took. Each event does this:
//
//   - Sent (TrackTurnSource, NoteSendTurn, MarkExternalDataTurnForMessage): the message's mark joins the end of the
//     line under its id (its client_msg_id, or a relay's once_id); the same id sent again keeps its place, and a
//     quote with no id always gets a mark of its own. Sent while no turn is seen running and with no mark ahead of
//     it, the mark waits out one turn start: a turn whose start was not seen yet may be running ahead of the message.
//     A new conversation's first message (NoteFirstTurn) has no turn ahead of it and waits out none. A shared
//     message with no id (nothing names it) taints the running turn instead, as tools do, under a mark of its own: a
//     share's mark never takes the place of a tool's, nor of another message's mark under the same id.
//   - Answered (TrackSendAnswer): queued: true, the message waits behind a running turn; queued: false, no turn runs
//     ahead of it, so a wait ends. An answer that does not say (an older node's, or a try the node could not tell)
//     counts as in doubt, as a lost one or one that cannot be read does: the message may wait behind a turn. Queued
//     or in doubt, a mark a turn took comes back to the head of the line, in doubt only when that turn's start was
//     listed after this try went (the turn may be one the message waits behind), and a mark whose turn ended already
//     comes back too, waiting out no start; queued, a mark still in the line waits out one start when no turn is seen
//     running and no mark is ahead of it. A later try of a message whose mark an ended turn took, answered without
//     saying, waits out no start: a node answers a repeat of a message it took before so, and nothing new reaches the
//     conversation (a lost first try makes the later one a new delivery, which a node answers queued or not). Refused
//     before the node took it, the message's mark goes, unless an earlier try may have delivered the message; the
//     turn's tools' taint stays.
//   - Turn started (NoteExternalDataTurnListed): marks older than ExternalDataTurnTTL leave the head of the line; the
//     head mark then waits out this start or becomes the turn's mark. A turn seen running that may have begun
//     earlier (the session's first list, its node back from offline) takes no mark, and a start seen while a turn is
//     already marked running (the same turn listed again, or one whose end was not seen) moves none.
//   - Turn ended (ClearExternalDataTurnOnTurnEnded, an interrupted turn too): the turn's marks end, its tools', its
//     id-less shares' and the message mark it took, whose message is remembered as run for ExternalDataTurnTTL.
//   - Owner spoke (ClearExternalDataTurnForHumanSend, ClearExternalDataTurnForUserSpoke): the marks of messages the
//     owner's own devices shared (via: the share sheet, Siri) end, as before. The spoken message's own mark and every
//     other message's stay, the line's and the running turn's alike, and so do the marks tools set, whether or not a
//     turn is seen running: the session list may not show a tool's turn yet, and a side chat's tools mark its parent
//     conversation, which may be idle.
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
// parent, the turns until then are tainted too, for ExternalDataTurnTTL at most.
type externalDataMark struct {
	reason string
	// id names a message: its client_msg_id, or the once_id of a relay (internal/assistant relay_once.go); "": a tool's
	// mark, or a message's that has none.
	id string
	// machine is where the message was sent; "" (a mark restored from the relay queue): any.
	machine string
	// wait is how many turn starts a message's mark lets pass before one takes it (0 or 1).
	wait int
	// tried: a send of the message was answered or went out in doubt, so a later try's refusal leaves the mark.
	tried bool
	at    time.Time
	// sent is when the message's latest try went, and taken when a turn's start took its mark (Tracker.extDataSeq).
	sent, taken uint64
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
// id-less mark (its dispatch's).
func lineIndex(line []externalDataMark, machine, id string) int {
	for i := len(line) - 1; i >= 0; i-- {
		if line[i].id == id && line[i].on(machine) {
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
	} else if originStr, _ := p["origin"].(string); strings.EqualFold(strings.TrimSpace(originStr), "inbox") {
		detected = proto.NewContentTaint(proto.TaintSourceInbox, "inbox", "", 1, false, now)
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
	line := e.extDataLines[session]
	i := lineIndex(line, machine, id)
	_, running := e.extDataRunning[session]
	k, taken, held := e.takenMarkLocked(machine, session, id)
	switch {
	case !answered && refused: // a mark only this try could have delivered goes
		if i >= 0 && !line[i].tried {
			line = slices.Delete(line, i, i+1)
		} else if i < 0 && held && !taken.tried {
			delete(e.extDataTaken, k)
		}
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
	return ok && m.on(machine)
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
	}
	_, running := e.extDataRunning[session]
	m := externalDataMark{reason: reason, id: id, machine: machine, at: now, sent: e.extDataSeq}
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
		} else if key := (externalDataKey{machine: machine, session: session}); newTurn && !e.holdsLocked(key, now) {
			e.extDataSeq++
			m := line[i]
			m.taken = e.extDataSeq
			e.extDataTaken = putTurnMark(e.extDataTaken, key, m, now)
			line = slices.Delete(line, i, i+1)
		}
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
// ExternalDataTurnTTL. The line stays for the turns to come.
func (e *Tracker) ClearExternalDataTurnOnTurnEnded(machine, session string) {
	session = strings.TrimSpace(session)
	if e == nil || session == "" {
		return
	}
	now := e.nowUTC()
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.extDataRunning, session)
	forTurnKeys(e.extDataTaken, machine, session, func(_ externalDataKey, m externalDataMark) {
		if m.id != "" { // its message ran: a later try answered without saying is the node's repeat (TrackSendAnswer)
			m.at = now
			e.extDataRan = putTurnMark(e.extDataRan, ranKey{session: session, id: m.id}, m, now)
		}
	})
	for _, marks := range []map[externalDataKey]externalDataMark{e.extDataTurns, e.extDataShares, e.extDataTaken} {
		forTurnKeys(marks, machine, session, func(k externalDataKey, _ externalDataMark) { delete(marks, k) })
	}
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
	for _, marks := range []map[externalDataKey]externalDataMark{e.extDataShares, e.extDataTaken, e.extDataTurns} {
		forTurnKeys(marks, machine, session, func(k externalDataKey, m externalDataMark) {
			if ends(m) {
				delete(marks, k)
			}
		})
	}
	if line := e.extDataLines[session]; len(line) > 0 {
		e.setLineLocked(session, slices.DeleteFunc(line, func(m externalDataMark) bool {
			return m.on(machine) && m.reason == reasonShareVia && ends(m)
		}), e.nowUTC())
	}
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
	if DetectExternalDataTurn(text, nil, false) == "" {
		e.clearAllExternalMarksLocked(machine, session, "")
		e.clearSessionContentTaintLocked(machine, session, now)
	} else {
		e.ownerSpokeLocked(machine, session, "")
	}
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
// id-less text digest) was already handled by SendParams.
func (e *Tracker) ClearExternalDataTurnForUserSpoke(ctx context.Context, machine, session, clientMsgID, text string) {
	if e == nil || IsExternalDataTurnContext(ctx) {
		return
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return
	}
	machine = strings.TrimSpace(machine)
	token := handledHumanToken(strings.TrimSpace(clientMsgID), text)
	consume := strings.TrimSpace(clientMsgID) == "" && token != ""
	now := e.nowUTC()
	e.mu.Lock()
	defer e.mu.Unlock()
	if token != "" && e.isHandledHumanMsgLocked(machine, session, token, consume, now) {
		return
	}
	if DetectExternalDataTurn(text, nil, false) == "" {
		e.clearAllExternalMarksLocked(machine, session, strings.TrimSpace(clientMsgID))
		e.clearSessionContentTaintLocked(machine, session, now)
	} else {
		e.ownerSpokeLocked(machine, session, strings.TrimSpace(clientMsgID))
	}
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
	line := e.extDataLines[session]
	if n := len(line); n > 0 {
		line = slices.DeleteFunc(line, func(m externalDataMark) bool { return m.expired(now) })
		if len(line) != n {
			e.setLineLocked(session, line, now)
		}
	}
	return tainted || slices.ContainsFunc(line, func(m externalDataMark) bool { return m.on(machine) })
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
	return ""
}

// NoteSendTurn taints session when a sent message's text or via marker says it carries untrusted content
// (DetectExternalDataSend): MarkExternalDataTurnForMessage under clientMsgID, so the message's own late
// session.user_spoke keeps it.
func (e *Tracker) NoteSendTurn(machine, session, clientMsgID, text string, viaMarked bool, now time.Time) {
	if reason := DetectExternalDataSend(text, viaMarked); reason != "" {
		e.MarkExternalDataTurnForMessage(machine, session, clientMsgID, reason, now)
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
