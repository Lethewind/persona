package node

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/echomatch"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Which transcript line is the message an app sent (docs/protocol/protocol.md "Matching pending messages"). The app sends with a
// client_msg_id and shows a pending bubble until the transcript has the message, but Claude Code, Codex and the
// runtimes give that line ids of their own. After a send that reached the pane (or may have), the node expects its
// copy: in the order sent, the first user line written after the transcript's end at the time it was typed whose words
// fit what was typed. Every item of that line (its words, its pictures; the notice a /compact became) goes out with
// the client_msg_id, in pushes and pages alike. The hub keeps what the node expects and found (sent_messages.echo,
// told with session.echo) and hands it back to a node that started again (session.echoes): the link outlives the node
// process, and a message the node was still waiting for is found after the restart too.
// A session.start input uses the same matching protocol without claiming a send (session_start_echoes).
//
// A session's items can come from somewhere else than when the message was sent (#8358). A runtime's session reads its
// runtime's own items until its row names a Claude transcript here (a new session before its first turn, a takeover
// answered without one, a list that left it out), then the transcript, with ids and seqs of its own. A record counts
// where it was sent or found (In): one still expected, or found among the runtime's items, is looked for again where
// the items come from now, by its words and its time from the start, since its seq counted elsewhere. A line found in
// the transcript stays the record's: the runtime's items stand in for the transcript only until it is named. Before,
// the id stayed on the runtime's line, and the app's bubble stayed pending or the message showed twice.

// echoRecord is one send the node ties to the transcript: expected while Line is "", found after.
type echoRecord struct {
	SessionID   string               `json:"session_id"`
	ClientMsgID string               `json:"client_msg_id"`
	Source      *proto.MessageSource `json:"source,omitempty"`
	Text        string               `json:"text,omitempty"`    // the start of what was typed (echoTextLen runes)
	Literal     string               `json:"literal,omitempty"` // its raw start when clipping a text-only send left Text empty
	Images      int                  `json:"images,omitempty"`
	SentAt      time.Time            `json:"sent_at"`
	AfterSeq    int                  `json:"after_seq"`               // the session's last item before it was typed (counted in In)
	Line        string               `json:"line,omitempty"`          // the line found: its items' id before "#" (one of In's)
	History     string               `json:"history,omitempty"`       // the transcript version AfterSeq counts in
	Accepted    bool                 `json:"accepted,omitempty"`      // acknowledged by the send path, including queued input
	StartInput  bool                 `json:"session_start,omitempty"` // initial input, independent of send claims
	// In is where AfterSeq and Line count: echoInTranscript or echoInRuntime. A record sent after nothing (a start's
	// first message) or handed back by a hub from before #8358 has none: it is looked for and tagged wherever the
	// items come from, as before, and counts where it is found from then on.
	In string `json:"in,omitempty"`
	// Parts are the ids of the items of Line that are this send's when the line holds several sends (Claude Code writes
	// the messages it queued during a turn as one line: echoSpans); none when the whole line is its.
	Parts []string `json:"parts,omitempty"`
	// Withdrawn: when the node saw that Claude Code took this message back before answering it (withdrawn.go, #24231).
	// The hub keeps it in the send's record (sent_messages.echo; the send's state stays delivered, which every hub
	// version reads: docs/protocol/rolling-upgrade-compatibility.md) and hands it back to a node that started again,
	// which marks the message again without another look.
	Withdrawn time.Time `json:"withdrawn,omitzero"`
	// scanned: lines through this seq were looked at for it and did not fit (a line stays as it was parsed).
	scanned     int
	ownerSerial int
	ownerGen    uint64
}

// Where a session's items come from (echoRecord.In).
const (
	echoInTranscript = "transcript" // the transcript the node reads for it
	echoInRuntime    = "runtime"    // the items its runtime pushes itself: no transcript here, or none yet
)

// movesTo: r is looked for again among items from in, which are not where it counts. It is still expected, or its line
// is one of a runtime's own items, which stood in for the transcript before it was named or written. A line found in
// the transcript stays its line (above), and one sent too long ago to be found again keeps what it has.
func (r *echoRecord) movesTo(in string) bool {
	return r.Withdrawn.IsZero() && r.In != "" && r.In != in && (r.Line == "" || r.In == echoInRuntime) && time.Since(r.SentAt) <= echoWithin
}

// foundIn: r's line is one of the items from in (one with no In: wherever it was found).
func (r *echoRecord) foundIn(in string) bool {
	return r.Line != "" && (r.In == in || r.In == "")
}

const (
	// echoTextLen: what a record keeps of the text; all retained words participate in matching.
	echoTextLen = echomatch.TextLen
	// echoPrefix: the minimum shared prefix for a clipped record or page (the page cuts long texts,
	// Claude Code turns pictures into chips). Every available word must agree; shorter sends match in full.
	echoPrefix = echomatch.Prefix
	// echoWithin: a line written later than this after the send is not its copy (Codex writes a message sent mid-turn
	// when the turn ends); the record stops being looked for.
	echoWithin = 2 * time.Hour
	// echoKeep: how long a found line keeps its client_msg_id here. The hub keeps sent_messages for good but hands a
	// restarted node only the last day's echoes (db.Echoes): keep the two in step.
	echoKeep = 24 * time.Hour
	// echoSlack: the transcript's writer runs on this computer; a line stamped a little before the send is still it.
	echoSlack = 5 * time.Second
	// echoPerSession bounds the records of one session.
	echoPerSession = 200
)

type echoLog struct {
	mu     sync.Mutex
	recs   map[string][]*echoRecord // session id (or scoped runtime key) -> records in the order sent
	minGen map[int]uint64
}

func (l *echoLog) purgeConn(serial int, minGen uint64) {
	l.mu.Lock()
	runtimeextras.PurgeOwnedSlices(l.recs, &l.minGen, serial, minGen, func(r *echoRecord, cut uint64) bool {
		return r.In == echoInRuntime && r.ownerSerial == serial && r.ownerGen < cut
	})
	l.mu.Unlock()
}

// clip bounds what a record keeps. A text-only send made entirely of markup that echoClip treats as context keeps
// its literal as well: runtimes that preserve that markup still have an exact user line to match. Outer whitespace is
// immaterial to matching, so it does not spend the literal's bound.
func (r *echoRecord) clip() {
	original := r.Text
	if original == "" {
		original = r.Literal // a record restored from session.echoes has already clipped Text
	}
	r.Text = echoClip(r.Text)
	r.Literal = ""
	if r.Images == 0 && r.Text == "" {
		if original = strings.TrimSpace(original); original != "" {
			r.Literal = echoCap(original)
		}
	}
}

func (r *echoRecord) ownedBy(serial int, gen uint64) bool {
	return serial == 0 || r.ownerSerial == 0 || (r.ownerSerial == serial && r.ownerGen == gen)
}

func (n *Node) runtimeEchoOrigin(id string) (key string, serial int, gen uint64, isRuntime bool) {
	if n.runtimes != nil && n.runtimeTranscript(id) == "" {
		if h, g, ok := n.runtimes.ownerConnGen(id); ok {
			return n.runtimeTrackKey(h, g, id), h.serial, g, true
		}
		if h, g, _, ok := n.runtimes.belongsGen(id); ok && h != nil {
			return n.runtimeTrackKey(h, g, id), h.serial, g, true
		}
	}
	return id, 0, 0, false
}

func (r echoRecord) recordStart(n *Node, id, text string) {
	r.SessionID, r.Text, r.StartInput = id, text, true
	key, serial, gen, ok := n.runtimeEchoOrigin(id)
	if ok {
		r.In, r.AfterSeq, r.ownerSerial, r.ownerGen = echoInRuntime, 0, serial, gen
	}
	if n.echoes.expectKey(key, r) {
		n.notifyEcho(r)
	}
}

// expect records a send to tie; false when it was known already (a record handed back by the hub).
func (l *echoLog) expect(r echoRecord) bool { return l.expectKey(r.SessionID, r) }

func (l *echoLog) expectKey(key string, r echoRecord) bool {
	if key == "" || r.SessionID == "" || r.ClientMsgID == "" {
		return false
	}
	r.clip()
	l.mu.Lock()
	defer l.mu.Unlock()
	if runtimeextras.ScopeStale(key, l.minGen) || (r.ownerSerial > 0 && r.ownerGen < l.minGen[r.ownerSerial]) {
		return false
	}
	if l.recs == nil {
		l.recs = map[string][]*echoRecord{}
	}
	list := l.recs[key]
	for _, o := range list {
		if o.ClientMsgID == r.ClientMsgID && o.ownedBy(r.ownerSerial, r.ownerGen) {
			if o.Line == "" && r.Line != "" {
				o.Line, o.In, o.Parts, o.Withdrawn = r.Line, r.In, r.Parts, r.Withdrawn
			}
			if o.Withdrawn.IsZero() && !r.Withdrawn.IsZero() && (o.Line == "" || r.Line != "") {
				o.Withdrawn = r.Withdrawn
			}
			if o.SentAt.Equal(r.SentAt) {
				o.Accepted = o.Accepted || r.Accepted
			}
			return false
		}
	}
	list = append(list, &r)
	sort.SliceStable(list, func(i, j int) bool { return list[i].SentAt.Before(list[j].SentAt) })
	now := time.Now()
	list = slices.DeleteFunc(list, func(o *echoRecord) bool { return now.Sub(o.SentAt) > echoKeep })
	if len(list) > echoPerSession {
		list = list[len(list)-echoPerSession:]
	}
	l.recs[key] = list
	return true
}

// retry replaces the checked attempt with the new send's baseline. A match made since the check wins over retry.
func (l *echoLog) retry(previous, next echoRecord) proto.SessionEchoState {
	return l.retryKey(previous.SessionID, previous, next)
}

func (l *echoLog) retryKey(key string, previous, next echoRecord) proto.SessionEchoState {
	next.clip()
	l.mu.Lock()
	defer l.mu.Unlock()
	if runtimeextras.ScopeStale(key, l.minGen) || (next.ownerSerial > 0 && next.ownerGen < l.minGen[next.ownerSerial]) {
		return proto.EchoUnknown
	}
	list := l.recs[key]
	for i, r := range list {
		if r.ClientMsgID != previous.ClientMsgID || !r.ownedBy(next.ownerSerial, next.ownerGen) {
			continue
		}
		if r.Line != "" {
			return proto.EchoSeen
		}
		if r.StartInput || r.Accepted || !r.Withdrawn.IsZero() || !r.SentAt.Equal(previous.SentAt) || time.Since(r.SentAt) > echoWithin || next.History != r.History {
			break
		}
		copy(list[i:], list[i+1:])
		list[len(list)-1] = &next
		return proto.EchoKnownUnseen
	}
	return proto.EchoUnknown
}

func (l *echoLog) acceptOwned(id string, serial int, gen uint64, clientMsgID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.recs[id] {
		if r.ClientMsgID == clientMsgID && r.ownedBy(serial, gen) {
			r.Accepted = true
			return
		}
	}
}

// record is the session's record of clientMsgID as it is now.
func (l *echoLog) record(id, clientMsgID string) (echoRecord, bool) {
	return l.recordOwned(id, 0, 0, clientMsgID)
}

func (l *echoLog) recordOwned(id string, serial int, gen uint64, clientMsgID string) (echoRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if runtimeextras.ScopeStale(id, l.minGen) || (serial > 0 && gen < l.minGen[serial]) {
		return echoRecord{}, false
	}
	for _, r := range l.recs[id] {
		if r.ClientMsgID == clientMsgID && r.ownedBy(serial, gen) {
			return *r, true
		}
	}
	return echoRecord{}, false
}

// byLine is the session's record whose message is the transcript line `line` (its items' id before '#').
func (l *echoLog) byLine(id, line string) (echoRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.recs[id] {
		if line != "" && r.Line == line {
			return *r, true
		}
	}
	return echoRecord{}, false
}

// markWithdrawn notes that the message on the transcript line `line` was withdrawn at `at` (kept when noted before),
// and returns its record as it is now; false when no send of an app's is that line (a message typed in the terminal).
func (l *echoLog) markWithdrawn(id, line string, at time.Time) (echoRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.recs[id] {
		if line != "" && r.Line == line {
			if r.Withdrawn.IsZero() {
				r.Withdrawn = at
			}
			return *r, true
		}
	}
	return echoRecord{}, false
}

// markQueuedWithdrawn marks an unmatched queued send as withdrawn before entering the transcript (#32509).
// Returns marked=true if newly withdrawn and matchedLine=true if the send already matched a transcript line.
func (l *echoLog) markQueuedWithdrawn(id, clientMsgID string, at time.Time) (rec echoRecord, marked, matchedLine bool) {
	if id == "" || clientMsgID == "" {
		return echoRecord{}, false, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.recs[id] {
		if r.ClientMsgID != clientMsgID {
			continue
		}
		if r.Line != "" {
			return *r, false, true
		}
		if !r.Withdrawn.IsZero() {
			return *r, false, false
		}
		r.Withdrawn = at
		return *r, true, false
	}
	return echoRecord{}, false, false
}

// hasExpected reports whether clientMsgID is an unmatched, non-withdrawn send Persona still expects.
func (l *echoLog) hasExpected(id, clientMsgID string) bool {
	if id == "" || clientMsgID == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.recs[id] {
		if r.ClientMsgID == clientMsgID {
			return r.Line == "" && r.Withdrawn.IsZero() && time.Since(r.SentAt) <= echoWithin
		}
	}
	return false
}

// withdrawnQueuedMap returns recent unmatched client_msg_ids marked withdrawn for session id.
func (l *echoLog) withdrawnQueuedMap(id string, now time.Time, maxAge time.Duration) map[string]time.Time {
	if id == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out map[string]time.Time
	for _, r := range l.recs[id] {
		if r.Line != "" || r.Withdrawn.IsZero() || (maxAge > 0 && now.Sub(r.Withdrawn) > maxAge) {
			continue
		}
		if out == nil {
			out = map[string]time.Time{}
		}
		out[r.ClientMsgID] = r.Withdrawn
	}
	return out
}

func (l *echoLog) forget(id, clientMsgID string) { l.forgetOwned(id, 0, 0, clientMsgID) }
func (l *echoLog) forgetOwned(id string, serial int, gen uint64, clientMsgID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs[id] = slices.DeleteFunc(l.recs[id], func(r *echoRecord) bool { return r.ClientMsgID == clientMsgID && r.ownedBy(serial, gen) })
}

// waitingFrom is the seq after which the session's records expected among items from in (echoRecord.In) look for
// their lines; false when none is expected.
func (l *echoLog) waitingFrom(id, in string) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	from, waiting := 0, false
	for _, r := range l.recs[id] {
		at := max(r.AfterSeq, r.scanned)
		switch {
		case r.movesTo(in):
			at = 0 // looked for from the start: its seq counted elsewhere
		case r.Line != "" || time.Since(r.SentAt) > echoWithin:
			continue
		}
		if !waiting || at < from {
			from = at
		}
		waiting = true
	}
	return from, waiting
}

// match ties the session's expected records to lines among items (from in, after waitingFrom, in order) and returns
// the ones found now. Records counted elsewhere are looked for here first (movesTo).
func (l *echoLog) match(id, in string, items []proto.Item) []echoRecord {
	return l.matchIfOwned(id, 0, 0, in, items, nil)
}

func (l *echoLog) matchIfOwned(id string, serial int, gen uint64, in string, items []proto.Item, allow func() bool) []echoRecord {
	lines := echoLines(items)
	l.mu.Lock()
	defer l.mu.Unlock()
	if runtimeextras.ScopeStale(id, l.minGen) || (serial > 0 && gen < l.minGen[serial]) || (allow != nil && !allow()) {
		return nil
	}
	rawRecs := l.recs[id]
	var recs []*echoRecord
	if serial == 0 {
		recs = rawRecs
	} else {
		for _, r := range rawRecs {
			if r.ownedBy(serial, gen) {
				recs = append(recs, r)
			}
		}
	}
	if len(recs) == 0 {
		return nil
	}
	taken := map[string]bool{}
	for _, r := range recs {
		if r.movesTo(in) {
			r.In, r.AfterSeq, r.scanned, r.Line, r.Parts = in, 0, 0, "", nil
		}
		if r.foundIn(in) {
			taken[r.Line] = true
		}
	}
	var found []echoRecord
	// A runtime that tied its own line says so on the item: that is the record's line, and no other's.
	for _, ln := range lines {
		for _, it := range ln.Items() {
			if it.ClientMsgID == "" {
				continue
			}
			taken[ln.Key()] = true
			for _, r := range recs {
				if r.ClientMsgID != it.ClientMsgID || r.Line == ln.Key() {
					continue
				}
				if r.Line != "" && (in != echoInRuntime || !r.foundIn(in) ||
					slices.ContainsFunc(lines, func(other echoLine) bool { return other.Key() == r.Line })) {
					continue
				}
				r.Line, r.In, r.Parts, r.Withdrawn = ln.Key(), in, nil, time.Time{}
				found = append(found, *r)
			}
		}
	}
	last := 0
	if len(items) > 0 {
		last = items[len(items)-1].Seq
	}
	// Active sends match first; unmatched withdrawn sends remain eligible as a fallback so a late Codex rollout
	// flush repairs a premature withdrawal instead of leaving the ID projected (#32509).
	for _, withdrawnPass := range []bool{false, true} {
		for i, r := range recs {
			if r.Line != "" || r.Withdrawn.IsZero() == withdrawnPass || time.Since(r.SentAt) > echoWithin {
				continue
			}
			for _, ln := range lines {
				if taken[ln.Key()] || !r.mayBe(ln) {
					continue
				}
				// Claude Code writes the messages it queued while a turn ran as one line when the turn ends: each send
				// takes its own items of it, in the order sent (#14338).
				if !withdrawnPass {
					if spans := echoSpans(ln, r, recs[i+1:]); len(spans) > 1 {
						for _, s := range spans {
							s.rec.Line, s.rec.In, s.rec.Parts = ln.Key(), in, s.ids
							found = append(found, *s.rec)
						}
						taken[ln.Key()] = true
						break
					}
				}
				if echoFits(r, ln.Items()) {
					r.Line, r.In, r.Parts, r.Withdrawn, taken[ln.Key()] = ln.Key(), in, nil, time.Time{}, true
					found = append(found, *r)
					break
				}
			}
			if r.Line == "" {
				// Looked at all of these: only later lines can be its copy. A later record may still take one of them
				// (they are claimed in the order sent), so this only moves its own start.
				r.scanned = max(r.scanned, last)
			}
		}
	}
	return found
}

// tag puts the client_msg_id of records found among items from in on their lines' items (a copy when anything
// changes): on all of a line's items, or on the record's parts of a line several sends share. The user's words of a
// line it ties lose T3 Code's sender note (transcript/t3code.go), once, as the line is tied: the note says only that
// a tool sent the message, and the send's record says which (#31309). The transcript keeps it.
func (l *echoLog) tag(id, in string, items []proto.Item) []proto.Item {
	return l.tagIfOwned(id, 0, 0, in, items, nil)
}

func (l *echoLog) tagIfOwned(id string, serial int, gen uint64, in string, items []proto.Item, allow func() bool) []proto.Item {
	var tags echomatch.Bindings
	l.mu.Lock()
	if runtimeextras.ScopeStale(id, l.minGen) || (serial > 0 && gen < l.minGen[serial]) || (allow != nil && !allow()) {
		l.mu.Unlock()
		return items
	}
	for _, r := range l.recs[id] {
		if r.ownedBy(serial, gen) && r.foundIn(in) {
			tags.Bind(r.Line, r.Parts, r.ClientMsgID, r.Source, r.StartInput)
		}
	}
	l.mu.Unlock()
	return tags.Apply(items)
}

// tagReadOnly applies already-bound echo metadata without mutating Line/scanned or emitting session.echo.
func (l *echoLog) tagReadOnly(id, in string, items []proto.Item) []proto.Item {
	return l.tagReadOnlyOwned(id, 0, 0, in, items)
}

func (l *echoLog) tagReadOnlyOwned(id string, serial int, gen uint64, in string, items []proto.Item) []proto.Item {
	items = l.tagIfOwned(id, serial, gen, in, items, nil)
	if len(items) == 0 {
		return items
	}
	l.mu.Lock()
	if runtimeextras.ScopeStale(id, l.minGen) || (serial > 0 && gen < l.minGen[serial]) {
		l.mu.Unlock()
		return items
	}
	var byClientMsgID map[string]*proto.MessageSource
	for _, r := range l.recs[id] {
		if r.ownedBy(serial, gen) && r.ClientMsgID != "" && r.Source != nil {
			if byClientMsgID == nil {
				byClientMsgID = make(map[string]*proto.MessageSource)
			}
			byClientMsgID[r.ClientMsgID] = r.Source
		}
	}
	l.mu.Unlock()
	return echomatch.ApplyReadOnlySources(items, byClientMsgID)
}

type echoLine = echomatch.Line

func echoLineKey(id string) string            { return echomatch.LineKey(id) }
func echoLines(items []proto.Item) []echoLine { return echomatch.Lines(items, peerSender) }
func echoCap(s string) string                 { return echomatch.Cap(s) }
func echoClip(s string) string                { return echomatch.Clip(s) }
func stripEchoDecorations(s string) string    { return echomatch.StripDecorations(s) }
func echoWords(s string) []rune               { return echomatch.Words(s) }

func (r *echoRecord) matchSend() echomatch.Send {
	return echomatch.NewSend(r.Text, r.Literal, r.Images)
}

func echoFits(r *echoRecord, line []proto.Item) bool {
	return echomatch.Fits(r.matchSend(), line, inertControls)
}

// mayBe: ln was written after r was typed, within the time its copy can come (from echoSlack before the send to
// echoWithin after it).
func (r *echoRecord) mayBe(ln echoLine) bool {
	if ln.Seq() <= r.AfterSeq || ln.Seq() <= r.scanned {
		return false
	}
	return ln.TS().IsZero() || !ln.TS().Before(r.SentAt.Add(-echoSlack)) && !ln.TS().After(r.SentAt.Add(echoWithin))
}

// echoSpan is one send's part of a line it shares with other sends: the ids of its items.
type echoSpan struct {
	rec *echoRecord
	ids []string
}

// echoSpans splits ln into the copies of several sends: first, then the sends after it in the order sent that are still
// expected and can be in ln.
func echoSpans(ln echoLine, first *echoRecord, later []*echoRecord) []echoSpan {
	if len(ln.Items()) < 2 || len(ln.Items()) > echomatch.SpanItems {
		return nil
	}
	recs := []*echoRecord{first}
	for _, r := range later {
		if len(recs) == echomatch.SpanSends {
			break
		}
		if r.Line == "" && r.Withdrawn.IsZero() && time.Since(r.SentAt) <= echoWithin && r.mayBe(ln) {
			recs = append(recs, r)
		}
	}
	if len(recs) < 2 {
		return nil
	}
	sends := make([]echomatch.Send, len(recs))
	for i, r := range recs {
		sends[i] = r.matchSend()
	}
	idRuns := echomatch.SplitSpans(ln.Items(), sends, inertControls)
	if len(idRuns) < 2 {
		return nil
	}
	spans := make([]echoSpan, len(idRuns))
	for i, ids := range idRuns {
		spans[i] = echoSpan{rec: recs[i], ids: ids}
	}
	return spans
}

// echoAfter is where a session's items end before a send: the seq of the last one, and where it counts
// (echoRecord.In). The zero value is after nothing, wherever the items come from.
type echoAfter struct {
	seq     int
	in      string
	history string
}

// echoBase is where the session's transcript ends before a send is typed (what it has so far is read, and pushed to
// a watching hub, first); seq 0 when there is none yet (a session still starting).
func (n *Node) echoBase(id string) echoAfter {
	f, err := n.file(id)
	if err != nil {
		return echoAfter{in: echoInTranscript}
	}
	if err := n.refresh(id, f); err != nil {
		return echoAfter{seq: f.LastSeq(), in: echoInTranscript}
	}
	end := f.End()
	return echoAfter{seq: end.To, in: echoInTranscript, history: end.History}
}

// sendEchoed runs send and records it to tie; once it reached the pane, or may have, the hub is told (it hands the
// record back after a restart), and a send that surely did not is forgotten.
//
// The record is expected before the words are typed: Claude Code writes the line as soon as it takes the message, and
// a watch that pushed it before the send returned sent it without its client_msg_id, never to carry it in a push
// again (the app's bubble then waited for a page).
func (n *Node) sendEchoed(id, clientMsgID, text string, images int, after echoAfter, send func() error) error {
	return n.sendWithEcho(id, clientMsgID, text, images, after, nil, nil, send)
}

func (n *Node) sendWithEcho(id, clientMsgID, text string, images int, after echoAfter, source *proto.MessageSource, retry *echoRecord, send func() error) error {
	return n.sendWithEchoKey(id, id, clientMsgID, text, images, after, source, retry, send)
}

func (n *Node) sendWithEchoKey(storeKey, id, clientMsgID, text string, images int, after echoAfter, source *proto.MessageSource, retry *echoRecord, send func() error) error {
	return n.sendWithEchoKeyOwned(storeKey, 0, 0, id, clientMsgID, text, images, after, source, retry, send)
}

func (n *Node) sendWithEchoKeyOwned(storeKey string, ownerSerial int, ownerGen uint64, id, clientMsgID, text string, images int, after echoAfter, source *proto.MessageSource, retry *echoRecord, send func() error) error {
	if clientMsgID == "" {
		return send()
	}
	if strings.HasPrefix(clientMsgID, "model-retry:") {
		if r, known := n.echoes.recordOwned(storeKey, ownerSerial, ownerGen, clientMsgID); known && r.Line != "" {
			return nil // a restored transcript receipt proves this continuation arrived
		}
	}
	if retry != nil && source == nil {
		source = retry.Source
	}
	r := echoRecord{SessionID: id, ClientMsgID: clientMsgID, Text: text, Source: source, Images: images, SentAt: time.Now(), AfterSeq: after.seq, In: after.in, History: after.history, ownerSerial: ownerSerial, ownerGen: ownerGen}
	fresh := true
	if retry == nil {
		fresh = n.echoes.expectKey(storeKey, r)
	} else {
		switch n.echoes.retryKey(storeKey, *retry, r) {
		case proto.EchoSeen:
			return nil
		case proto.EchoKnownUnseen:
		default:
			return echoUnconfirmed()
		}
	}
	err := send()
	if err == nil {
		n.echoes.acceptOwned(storeKey, ownerSerial, ownerGen, clientMsgID)
	}
	if err == nil || fresh && maybeDelivered(err) {
		if cur, ok := n.echoes.recordOwned(storeKey, ownerSerial, ownerGen, clientMsgID); ok {
			n.notifyEcho(cur) // found already (a push ran meanwhile): the hub hears the line too
		}
	} else if fresh {
		n.echoes.forgetOwned(storeKey, ownerSerial, ownerGen, clientMsgID)
	}
	return err
}

func (n *Node) expectFirstLine(id, clientMsgID, text string, images int, at time.Time) {
	r := echoRecord{SessionID: id, ClientMsgID: clientMsgID, Text: text, Images: images, SentAt: at}
	key, serial, gen, ok := n.runtimeEchoOrigin(id)
	if ok {
		r.In, r.AfterSeq, r.ownerSerial, r.ownerGen = echoInRuntime, 0, serial, gen
	}
	if !n.echoes.expectKey(key, r) {
		return
	}
	if cur, ok := n.echoes.recordOwned(key, r.ownerSerial, r.ownerGen, clientMsgID); ok {
		n.notifyEcho(cur)
	}
}

func (n *Node) notifyEcho(r echoRecord) {
	if n.peer == nil {
		return
	}
	r.clip()
	_ = n.peer.Notify("session.echo", r)
}

type echoCheck struct {
	state    proto.SessionEchoState
	record   echoRecord
	previous *sessionexec.Receipt
	after    echoAfter
}

// checkEcho reads the evidence for a send and checks that its RPC attempt is no longer in flight.
func (n *Node) checkEcho(ctx context.Context, id, clientMsgID string) echoCheck {
	k, s, g, _ := n.runtimeEchoOrigin(id)
	return n.checkEchoOwned(ctx, id, clientMsgID, k, s, g)
}
func (n *Node) checkEchoOwned(ctx context.Context, id, clientMsgID, lookupKey string, serial int, gen uint64) echoCheck {
	check := n.readEchoOwned(ctx, id, clientMsgID, lookupKey, serial, gen)
	if check.state == proto.EchoKnownUnseen {
		previous, canRetry := n.execution().Deliveries().Completed(clientMsgID)
		if !canRetry {
			return echoCheck{state: proto.EchoUnknown}
		}
		check.previous = previous
	}
	return check
}

// readEcho requires a live, idle agent and a complete transcript through a turn that ended after the send before
// reporting absence. A queued prompt can be written only when the turn ends.
func (n *Node) readEcho(ctx context.Context, id, clientMsgID string) echoCheck {
	k, s, g, _ := n.runtimeEchoOrigin(id)
	return n.readEchoOwned(ctx, id, clientMsgID, k, s, g)
}
func (n *Node) readEchoOwned(ctx context.Context, id, clientMsgID, lookupKey string, serial int, gen uint64) echoCheck {
	unknown := echoCheck{state: proto.EchoUnknown}
	r, ok := n.echoes.recordOwned(lookupKey, serial, gen, clientMsgID)
	if !ok || time.Since(r.SentAt) > echoKeep {
		return unknown
	}
	if r.Line != "" {
		return echoCheck{state: proto.EchoSeen}
	}
	if r.In != echoInTranscript || time.Since(r.SentAt) > echoWithin {
		return unknown
	}
	f, err := n.file(id)
	if err != nil || n.refresh(id, f) != nil {
		return unknown
	}
	end := f.End()
	n.echoed(id, f, nil)
	current, ok := n.echoes.recordOwned(lookupKey, serial, gen, clientMsgID)
	if !ok || !current.SentAt.Equal(r.SentAt) {
		return unknown
	}
	if current.Line != "" {
		return echoCheck{state: proto.EchoSeen}
	}
	if current.StartInput || !current.Withdrawn.IsZero() {
		return unknown
	}
	// Runtime and terminal-only sends can take paths that do not write to this transcript. Commands can succeed
	// without a user line, and an unmatchable input cannot prove its own absence.
	if _, _, runtime := n.runtimes.belongs(id); runtime || isCodexWaitID(id) || n.isAssistantSession(id) ||
		strings.HasPrefix(strings.TrimSpace(r.Text), "/") || len(echoWords(r.Text)) == 0 && r.Images == 0 && r.Literal == "" {
		return unknown
	}
	if _, terminalOnly := n.terminalOnly(id); terminalOnly {
		return unknown
	}
	a, live := n.agent(id)
	if !live || a.AgentStatus != proto.StatusIdle || a.Agent == cursorAgent || a.Agent == agyAgent {
		return unknown
	}
	if current.Accepted || ctx.Err() != nil || !f.CoversClosedTurnAfter(end, r.History, r.AfterSeq, r.SentAt) {
		return unknown
	}
	return echoCheck{
		state: proto.EchoKnownUnseen, record: current,
		after: echoAfter{seq: end.To, in: echoInTranscript, history: end.History},
	}
}

// sendUnseen checks the original attempt again after acquiring the input lock. Another send can start a turn while
// this one waits for that lock.
func (n *Node) sendUnseen(ctx context.Context, id, text string, images []proto.Image, opts sendOpts, previous echoRecord) error {
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return echoUnconfirmed()
	}
	defer unlock()
	check := n.readEcho(ctx, id, opts.ClientMsgID)
	if check.state == proto.EchoSeen {
		return nil
	}
	if check.state != proto.EchoKnownUnseen || !check.record.SentAt.Equal(previous.SentAt) {
		return echoUnconfirmed()
	}
	return n.sendWithEcho(id, opts.ClientMsgID, text, len(images), check.after, nil, &check.record, func() error {
		return n.sendLocked(ctx, id, text, images, opts)
	})
}

func echoUnconfirmed() error {
	return &rpc.Error{Code: proto.CodeEchoUnconfirmed, Message: "the node could not confirm that the held message was unseen"}
}

// echoed ties the session's expected sends to its transcript (f; nil when it is not open) and returns items with the
// client_msg_ids of the lines found. A record looked for from the start (movesTo) may have its line past the first
// page of a long transcript: the pages go on to its end, each line looked at once (scanned).
func (n *Node) echoed(id string, f *transcript.File, items []proto.Item) []proto.Item {
	for f != nil {
		from, ok := n.echoes.waitingFrom(id, echoInTranscript)
		if !ok {
			break
		}
		page, more, _ := f.After(from, 2000)
		for _, r := range n.echoes.match(id, echoInTranscript, page) {
			n.notifyEcho(r)
			if n.codexWithdrawals.ClearWithdrawn(id, r.ClientMsgID) {
				n.notifySessionsSoon()
			}
		}
		if !more || len(page) == 0 {
			break
		}
	}
	items = n.echoes.tag(id, echoInTranscript, items)
	items = n.automaticCompactItems(id, f, items)
	if f != nil && n.isAssistantSession(id) {
		items = f.FoldBackgroundPlaceholdersWith(items, func(b []proto.Item) []proto.Item { return n.echoes.tag(id, echoInTranscript, b) })
	}
	markTextLang(items) // the reply's language, for the apps (text_lang.go)
	return items
}

// restoreEchoes takes back the records the hub kept (session.echoes, after the node started).
func (n *Node) restoreEchoes(list []echoRecord) {
	for _, r := range list {
		n.echoes.expect(r)
	}
}

func (l *echoLog) known(id string) bool { return l.knownOwned(id, 0, 0) }
func (l *echoLog) knownOwned(id string, serial int, gen uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if runtimeextras.ScopeStale(id, l.minGen) || (serial > 0 && gen < l.minGen[serial]) {
		return false
	}
	if serial == 0 {
		return len(l.recs[id]) > 0
	}
	for _, r := range l.recs[id] {
		if r.ownedBy(serial, gen) {
			return true
		}
	}
	return false
}
func (n *Node) echoedRuntimeItems(id string, items []proto.Item) ([]proto.Item, bool) {
	return n.echoedRuntimeItemsOwned(id, 0, 0, items, nil)
}
func (n *Node) echoedRuntimeItemsOwned(id string, serial int, gen uint64, items []proto.Item, allow func() bool) ([]proto.Item, bool) {
	if !n.echoes.knownOwned(id, serial, gen) || len(items) == 0 {
		return items, false
	}
	matched := n.echoes.matchIfOwned(id, serial, gen, echoInRuntime, items, allow)
	if allow != nil && !allow() {
		return items, false
	}
	tagged := n.echoes.tagIfOwned(id, serial, gen, echoInRuntime, items, allow)
	if allow != nil && !allow() {
		return items, false
	}
	for _, r := range matched {
		n.notifyEcho(r)
	}
	if &tagged[0] == &items[0] {
		return items, false
	}
	return tagged, true
}
func (n *Node) echoedRaw(id string, raw json.RawMessage, field string) json.RawMessage {
	return n.echoedRawOwned(id, 0, 0, raw, field, nil)
}
func (n *Node) echoedRawOwned(id string, serial int, gen uint64, raw json.RawMessage, field string, allow func() bool) json.RawMessage {
	if !n.echoes.knownOwned(id, serial, gen) {
		return raw
	}
	return runtimeextras.TransformRawItemsBatch(raw, field, func(items []proto.Item) ([]proto.Item, bool) {
		return n.echoedRuntimeItemsOwned(id, serial, gen, items, allow)
	})
}
