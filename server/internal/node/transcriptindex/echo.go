// Echo state owns sent-message records and their transcript/runtime line matching.
//
//persona:layer library
package transcriptindex

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/node/echomatch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func parseScopeKey(key string) (int, uint64, string, bool) {
	rest, ok := strings.CutPrefix(key, "\x00rt:")
	if !ok {
		return 0, 0, key, false
	}
	serialText, after, ok := strings.Cut(rest, ":")
	if !ok {
		return 0, 0, key, false
	}
	genText, sessionID, ok := strings.Cut(after, ":")
	if !ok || sessionID == "" {
		return 0, 0, key, false
	}
	serial, err := strconv.Atoi(serialText)
	if err != nil || serial <= 0 {
		return 0, 0, key, false
	}
	generation, err := strconv.ParseUint(genText, 10, 64)
	if err != nil {
		return 0, 0, key, false
	}
	return serial, generation, sessionID, true
}

func scopeStale(key string, minGen map[int]uint64) bool {
	serial, generation, _, ok := parseScopeKey(key)
	return ok && generation < minGen[serial]
}

func inertControls(text string) string {
	if utf8.ValidString(text) && !strings.ContainsFunc(text, pasteControl) {
		return text
	}
	var builder strings.Builder
	for _, r := range text {
		switch {
		case r == 0x1b:
			builder.WriteString("<ESC>")
		case pasteControl(r):
			fmt.Fprintf(&builder, "<U+%04X>", r)
		default:
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

func pasteControl(r rune) bool {
	return unicode.Is(unicode.Cc, r) && r != '\n' && r != '\r' && r != '\t'
}

type EchoRecord struct {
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
	// In is where AfterSeq and Line count: EchoInTranscript or EchoInRuntime. A Record sent after nothing (a start's
	// first message) or handed back by a hub from before #8358 has none: it is looked for and tagged wherever the
	// items come from, as before, and counts where it is found from then on.
	In string `json:"in,omitempty"`
	// Parts are the ids of the items of Line that are this send's when the line holds several sends (Claude Code writes
	// the messages it queued during a turn as one line: EchoSpans); none when the whole line is its.
	Parts []string `json:"parts,omitempty"`
	// Withdrawn: when the node saw that Claude Code took this message back before answering it (withdrawn.go, #24231).
	// The hub keeps it in the send's Record (sent_messages.echo; the send's state stays delivered, which every hub
	// version reads: docs/protocol/rolling-upgrade-compatibility.md) and hands it back to a node that started again,
	// which marks the message again without another look.
	Withdrawn time.Time `json:"withdrawn,omitzero"`
	// Consumed: when Send-now steered a queued message into the active turn before it matched a transcript line.
	// Supersedes any racing unmatched withdrawal durably until the message matches a transcript line.
	Consumed time.Time `json:"consumed,omitzero"`
	// Scanned: lines through this seq were looked at for it and did not fit (a line stays as it was parsed).
	Scanned     int    `json:"-"`
	OwnerSerial int    `json:"-"`
	OwnerGen    uint64 `json:"-"`
}

// Where a session's items come from (EchoRecord.In).
const (
	EchoInTranscript = "transcript" // the transcript the node reads for it
	EchoInRuntime    = "runtime"    // the items its runtime pushes itself: no transcript here, or none yet
)

// movesTo: r is looked for again among items from in, which are not where it counts. It is still expected, or its line
// is one of a runtime's own items, which stood in for the transcript before it was named or written. A line found in
// the transcript stays its line (above), and one sent too long ago to be found again keeps what it has.
func (r *EchoRecord) movesTo(in string) bool {
	return r.Withdrawn.IsZero() && r.In != "" && r.In != in && (r.Line == "" || r.In == EchoInRuntime) && time.Since(r.SentAt) <= EchoWithin
}

// foundIn: r's line is one of the items from in (one with no In: wherever it was found).
func (r *EchoRecord) foundIn(in string) bool {
	return r.Line != "" && (r.In == in || r.In == "")
}

const (
	// EchoWithin: a line written later than this after the send is not its copy (Codex writes a message sent mid-turn
	// when the turn ends); the Record stops being looked for.
	EchoWithin = 2 * time.Hour
	// EchoKeep: how long a found line keeps its client_msg_id here. The hub keeps sent_messages for good but hands a
	// restarted node only the last day's echoes (db.Echoes): keep the two in step.
	EchoKeep = 24 * time.Hour
	// EchoSlack: the transcript's writer runs on this computer; a line stamped a little before the send is still it.
	EchoSlack = 5 * time.Second
	// EchoPerSession bounds the records of one session.
	EchoPerSession = 200
)

type EchoLog struct {
	memories echomatch.TurnMemories
	mu       sync.Mutex
	recs     map[string][]*EchoRecord // session id (or scoped runtime key) -> records in the order sent
	minGen   map[int]uint64
}

func (l *EchoLog) PurgeConn(serial int, generation uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if serial <= 0 {
		return
	}
	if l.minGen == nil {
		l.minGen = map[int]uint64{}
	}
	if generation > l.minGen[serial] {
		l.minGen[serial] = generation
	}
	cut := l.minGen[serial]
	for key, records := range l.recs {
		if scopeSerial, scopeGen, _, ok := parseScopeKey(key); ok && scopeSerial == serial && scopeGen < cut {
			delete(l.recs, key)
			continue
		}
		kept := records[:0]
		for _, record := range records {
			if record.In == EchoInRuntime && record.OwnerSerial == serial && record.OwnerGen < cut {
				continue
			}
			kept = append(kept, record)
		}
		if len(kept) == 0 {
			delete(l.recs, key)
		} else {
			l.recs[key] = kept
		}
	}
}

// Clip bounds what a Record keeps. A text-only send made entirely of markup that echoClip treats as context keeps
// its literal as well: runtimes that preserve that markup still have an exact user line to Match. Outer whitespace is
// immaterial to matching, so it does not spend the literal's bound.
func (r *EchoRecord) Clip() {
	original := r.Text
	if original == "" {
		original = r.Literal // a Record restored from session.echoes has already clipped Text
	}
	r.Text = echomatch.Clip(r.Text)
	r.Literal = ""
	if r.Images == 0 && r.Text == "" {
		if original = strings.TrimSpace(original); original != "" {
			r.Literal = echomatch.Cap(original)
		}
	}
}

func (r *EchoRecord) ownedBy(serial int, gen uint64) bool {
	return serial == 0 || r.OwnerSerial == 0 || (r.OwnerSerial == serial && r.OwnerGen == gen)
}

func (l *EchoLog) Expect(r EchoRecord) bool { return l.ExpectKey(r.SessionID, r) }

func (l *EchoLog) ExpectKey(key string, r EchoRecord) bool {
	if key == "" || r.SessionID == "" || r.ClientMsgID == "" {
		return false
	}
	r.Clip()
	l.mu.Lock()
	defer l.mu.Unlock()
	if scopeStale(key, l.minGen) || (r.OwnerSerial > 0 && r.OwnerGen < l.minGen[r.OwnerSerial]) {
		return false
	}
	if l.recs == nil {
		l.recs = map[string][]*EchoRecord{}
	}
	list := l.recs[key]
	for _, o := range list {
		if o.ClientMsgID == r.ClientMsgID && o.ownedBy(r.OwnerSerial, r.OwnerGen) {
			if o.Line == "" && r.Line != "" {
				o.Line, o.In, o.Parts, o.Withdrawn, o.Consumed = r.Line, r.In, r.Parts, r.Withdrawn, time.Time{}
			}
			o.Withdrawn, o.Consumed = echomatch.MergeQueuedStatus(o.Line, o.Withdrawn, o.Consumed, r.Line, r.Withdrawn, r.Consumed)
			if o.SentAt.Equal(r.SentAt) {
				o.Accepted = o.Accepted || r.Accepted
			}
			return false
		}
	}
	r.Withdrawn = echomatch.NormalizeQueuedWithdrawn(r.Line, r.Withdrawn, r.Consumed)
	list = append(list, &r)
	sort.SliceStable(list, func(i, j int) bool { return list[i].SentAt.Before(list[j].SentAt) })
	now := time.Now()
	list = slices.DeleteFunc(list, func(o *EchoRecord) bool { return now.Sub(o.SentAt) > EchoKeep })
	if len(list) > EchoPerSession {
		list = list[len(list)-EchoPerSession:]
	}
	l.recs[key] = list
	return true
}

// Retry replaces the checked attempt with the new send's baseline. A Match made since the check wins over Retry.
func (l *EchoLog) Retry(previous, next EchoRecord) proto.SessionEchoState {
	return l.RetryKey(previous.SessionID, previous, next)
}

func (l *EchoLog) RetryKey(key string, previous, next EchoRecord) proto.SessionEchoState {
	next.Clip()
	l.mu.Lock()
	defer l.mu.Unlock()
	if scopeStale(key, l.minGen) || (next.OwnerSerial > 0 && next.OwnerGen < l.minGen[next.OwnerSerial]) {
		return proto.EchoUnknown
	}
	list := l.recs[key]
	for i, r := range list {
		if r.ClientMsgID != previous.ClientMsgID || !r.ownedBy(next.OwnerSerial, next.OwnerGen) {
			continue
		}
		if r.Line != "" {
			return proto.EchoSeen
		}
		if r.StartInput || r.Accepted || !r.Withdrawn.IsZero() || !r.Consumed.IsZero() || !r.SentAt.Equal(previous.SentAt) || time.Since(r.SentAt) > EchoWithin || next.History != r.History {
			break
		}
		copy(list[i:], list[i+1:])
		list[len(list)-1] = &next
		return proto.EchoKnownUnseen
	}
	return proto.EchoUnknown
}

func (l *EchoLog) AcceptOwned(id string, serial int, gen uint64, clientMsgID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.recs[id] {
		if r.ClientMsgID == clientMsgID && r.ownedBy(serial, gen) {
			r.Accepted = true
			return
		}
	}
}

// Record is the session's Record of clientMsgID as it is now.
func (l *EchoLog) Record(id, clientMsgID string) (EchoRecord, bool) {
	return l.RecordOwned(id, 0, 0, clientMsgID)
}

func (l *EchoLog) RecordOwned(id string, serial int, gen uint64, clientMsgID string) (EchoRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if scopeStale(id, l.minGen) || (serial > 0 && gen < l.minGen[serial]) {
		return EchoRecord{}, false
	}
	for _, r := range l.recs[id] {
		if r.ClientMsgID == clientMsgID && r.ownedBy(serial, gen) {
			return *r, true
		}
	}
	return EchoRecord{}, false
}

// ByLine is the session's Record whose message is the transcript line `line` (its items' id before '#').
func (l *EchoLog) ByLine(id, line string) (EchoRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.recs[id] {
		if line != "" && r.Line == line {
			return *r, true
		}
	}
	return EchoRecord{}, false
}

// MarkWithdrawn notes that the message on the transcript line `line` was withdrawn at `at` (kept when noted before),
// and returns its Record as it is now; false when no send of an app's is that line (a message typed in the terminal).
func (l *EchoLog) MarkWithdrawn(id, line string, at time.Time) (EchoRecord, bool) {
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
	return EchoRecord{}, false
}

// MarkQueuedStatus transitions an unmatched queued send to withdrawn or Send-now consumed (#32509).
func (l *EchoLog) MarkQueuedStatus(id, clientMsgID string, consumed bool, at time.Time) (rec EchoRecord, changed, MatchedLine bool) {
	if id == "" || clientMsgID == "" {
		return EchoRecord{}, false, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.recs[id] {
		if r.ClientMsgID == clientMsgID {
			r.Withdrawn, r.Consumed, changed, MatchedLine = echomatch.ApplyQueuedStatus(r.Line, r.Withdrawn, r.Consumed, consumed, at)
			return *r, changed, MatchedLine
		}
	}
	return EchoRecord{}, false, false
}

// MatchedLine is whether the transcript has the line of this send.
func (l *EchoLog) MatchedLine(id, clientMsgID string) bool {
	r, ok := l.Record(id, clientMsgID)
	return ok && r.Line != ""
}

// HasExpected reports whether clientMsgID is an unmatched, non-withdrawn, non-consumed send Persona still expects.
func (l *EchoLog) HasExpected(id, clientMsgID string) bool {
	if id == "" || clientMsgID == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.recs[id] {
		if r.ClientMsgID == clientMsgID {
			return r.Line == "" && r.Withdrawn.IsZero() && r.Consumed.IsZero() && time.Since(r.SentAt) <= EchoWithin
		}
	}
	return false
}

// WithdrawnQueuedMap returns recent unmatched client_msg_ids marked withdrawn for session id.
func (l *EchoLog) WithdrawnQueuedMap(id string, now time.Time, maxAge time.Duration) map[string]time.Time {
	if id == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out map[string]time.Time
	for _, r := range l.recs[id] {
		if r.Line != "" || !r.Consumed.IsZero() || r.Withdrawn.IsZero() || (maxAge > 0 && now.Sub(r.Withdrawn) > maxAge) {
			continue
		}
		if out == nil {
			out = map[string]time.Time{}
		}
		out[r.ClientMsgID] = r.Withdrawn
	}
	return out
}

func (l *EchoLog) Forget(id, clientMsgID string) { l.ForgetOwned(id, 0, 0, clientMsgID) }
func (l *EchoLog) ForgetOwned(id string, serial int, gen uint64, clientMsgID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs[id] = slices.DeleteFunc(l.recs[id], func(r *EchoRecord) bool { return r.ClientMsgID == clientMsgID && r.ownedBy(serial, gen) })
}

// WaitingFrom is the seq after which the session's records expected among items from in (EchoRecord.In) look for
// their lines; false when none is expected.
func (l *EchoLog) WaitingFrom(id, in string) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	from, waiting := 0, false
	for _, r := range l.recs[id] {
		at := max(r.AfterSeq, r.Scanned)
		switch {
		case r.movesTo(in):
			at = 0 // looked for from the start: its seq counted elsewhere
		case r.Line != "" || time.Since(r.SentAt) > EchoWithin:
			continue
		}
		if !waiting || at < from {
			from = at
		}
		waiting = true
	}
	return from, waiting
}

// Match ties the session's expected records to lines among items (from in, after WaitingFrom, in order) and returns
// the ones found now. Records counted elsewhere are looked for here first (movesTo).
func (l *EchoLog) Match(id, in string, items []proto.Item) []EchoRecord {
	return l.MatchIfOwned(id, 0, 0, in, items, true)
}

func (l *EchoLog) MatchIfOwned(id string, serial int, gen uint64, in string, items []proto.Item, allowed bool) []EchoRecord {
	lines := echomatch.Lines(items, transcript.PersonaPeer)
	l.mu.Lock()
	defer l.mu.Unlock()
	if scopeStale(id, l.minGen) || (serial > 0 && gen < l.minGen[serial]) || !allowed {
		return nil
	}
	rawRecs := l.recs[id]
	var recs []*EchoRecord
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
			r.In, r.AfterSeq, r.Scanned, r.Line, r.Parts = in, 0, 0, "", nil
		}
		if r.foundIn(in) {
			taken[r.Line] = true
		}
	}
	var found []EchoRecord
	// A runtime that tied its own line says so on the item: that is the Record's line, and no other's.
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
				if r.Line != "" && (in != EchoInRuntime || !r.foundIn(in) ||
					slices.ContainsFunc(lines, func(other echomatch.Line) bool { return other.Key() == r.Line })) {
					continue
				}
				r.Line, r.In, r.Parts, r.Withdrawn, r.Consumed = ln.Key(), in, nil, time.Time{}, time.Time{}
				found = append(found, *r)
			}
		}
	}
	last := 0
	if len(items) > 0 {
		last = items[len(items)-1].Seq
	}
	// Active sends Match first; unmatched withdrawn sends remain eligible as a fallback so a late Codex rollout
	// flush repairs a premature withdrawal instead of leaving the ID projected (#32509).
	for _, withdrawnPass := range []bool{false, true} {
		for i, r := range recs {
			if r.Line != "" || r.Withdrawn.IsZero() == withdrawnPass || time.Since(r.SentAt) > EchoWithin {
				continue
			}
			for _, ln := range lines {
				if taken[ln.Key()] || !r.mayBe(ln) {
					continue
				}
				// Claude Code writes the messages it queued while a turn ran as one line when the turn ends: each send
				// takes its own items of it, in the order sent (#14338).
				if !withdrawnPass {
					if spans := EchoSpans(ln, r, recs[i+1:]); len(spans) > 1 {
						for _, s := range spans {
							s.rec.Line, s.rec.In, s.rec.Parts, s.rec.Consumed = ln.Key(), in, s.ids, time.Time{}
							found = append(found, *s.rec)
						}
						taken[ln.Key()] = true
						break
					}
				}
				if EchoFits(r, ln.Items()) {
					r.Line, r.In, r.Parts, r.Withdrawn, r.Consumed, taken[ln.Key()] = ln.Key(), in, nil, time.Time{}, time.Time{}, true
					found = append(found, *r)
					break
				}
			}
			if r.Line == "" {
				// Looked at all of these: only later lines can be its copy. A later Record may still take one of them
				// (they are claimed in the order sent), so this only moves its own start.
				r.Scanned = max(r.Scanned, last)
			}
		}
	}
	return found
}

// Tag puts the client_msg_id of records found among items from in on their lines' items (a copy when anything
// changes): on all of a line's items, or on the Record's parts of a line several sends share. The user's words of a
// line it ties lose T3 Code's sender note (transcript/t3code.go), once, as the line is tied: the note says only that
// a tool sent the message, and the send's Record says which (#31309). The transcript keeps it.
func (l *EchoLog) Tag(id, in string, items []proto.Item) []proto.Item {
	return l.TagIfOwned(id, 0, 0, in, items, true)
}

func (l *EchoLog) TagIfOwned(id string, serial int, gen uint64, in string, items []proto.Item, allowed bool) []proto.Item {
	var tags echomatch.Bindings
	l.mu.Lock()
	if scopeStale(id, l.minGen) || (serial > 0 && gen < l.minGen[serial]) || !allowed {
		l.mu.Unlock()
		return items
	}
	for _, r := range l.recs[id] {
		if r.ownedBy(serial, gen) && r.foundIn(in) {
			tags.Bind(r.Line, r.Parts, r.ClientMsgID, r.Source, r.StartInput)
		}
	}
	l.mu.Unlock()
	return l.memories.Apply(id, tags.Apply(items), time.Now())
}

// TagReadOnly applies already-bound echo metadata without mutating Line/Scanned or emitting session.echo.
func (l *EchoLog) TagReadOnly(id, in string, items []proto.Item) []proto.Item {
	return l.TagReadOnlyOwned(id, 0, 0, in, items)
}

func (l *EchoLog) TagReadOnlyOwned(id string, serial int, gen uint64, in string, items []proto.Item) []proto.Item {
	items = l.TagIfOwned(id, serial, gen, in, items, true)
	if len(items) == 0 {
		return items
	}
	l.mu.Lock()
	if scopeStale(id, l.minGen) || (serial > 0 && gen < l.minGen[serial]) {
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

func StripEchoDecorations(s string) string { return echomatch.StripDecorations(s) }

func EchoFits(r *EchoRecord, line []proto.Item) bool {
	return echomatch.Fits(echomatch.NewSend(r.Text, r.Literal, r.Images), line, inertControls)
}

// mayBe: ln was written after r was typed, within the time its copy can come (from EchoSlack before the send to
// EchoWithin after it).
func (r *EchoRecord) mayBe(ln echomatch.Line) bool {
	if ln.Seq() <= r.AfterSeq || ln.Seq() <= r.Scanned {
		return false
	}
	return ln.TS().IsZero() || !ln.TS().Before(r.SentAt.Add(-EchoSlack)) && !ln.TS().After(r.SentAt.Add(EchoWithin))
}

// EchoSpan is one send's part of a line it shares with other sends: the ids of its items.
type EchoSpan struct {
	rec *EchoRecord
	ids []string
}

// EchoSpans splits ln into the copies of several sends: first, then the sends after it in the order sent that are still
// expected and can be in ln.
func EchoSpans(ln echomatch.Line, first *EchoRecord, later []*EchoRecord) []EchoSpan {
	if len(ln.Items()) < 2 || len(ln.Items()) > echomatch.SpanItems {
		return nil
	}
	recs := []*EchoRecord{first}
	for _, r := range later {
		if len(recs) == echomatch.SpanSends {
			break
		}
		if r.Line == "" && r.Withdrawn.IsZero() && time.Since(r.SentAt) <= EchoWithin && r.mayBe(ln) {
			recs = append(recs, r)
		}
	}
	if len(recs) < 2 {
		return nil
	}
	sends := make([]echomatch.Send, len(recs))
	for i, r := range recs {
		sends[i] = echomatch.NewSend(r.Text, r.Literal, r.Images)
	}
	idRuns := echomatch.SplitSpans(ln.Items(), sends, inertControls)
	if len(idRuns) < 2 {
		return nil
	}
	spans := make([]EchoSpan, len(idRuns))
	for i, ids := range idRuns {
		spans[i] = EchoSpan{rec: recs[i], ids: ids}
	}
	return spans
}

// AcceptedRecord reports whether a sent record was accepted for id.
func (l *EchoLog) AcceptedRecord(id, clientMsgID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, record := range l.recs[id] {
		if record.ClientMsgID == clientMsgID && record.Accepted {
			return true
		}
	}
	return false
}

// RecordMemory records delivered turn-memory injections without holding the record lock.
func (l *EchoLog) RecordMemory(scope, clientMsgID string, injections proto.TurnMemoryInjections, now time.Time) {
	l.memories.Record(scope, clientMsgID, injections, now)
}

// MutateRecordForTest changes the matching record while the log lock is held.
func (l *EchoLog) MutateRecordForTest(id, clientMsgID string, change func(*EchoRecord)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, record := range l.recs[id] {
		if record.ClientMsgID == clientMsgID {
			change(record)
			return
		}
	}
}

// AppendRecordForTest appends record to id's list while the log lock is held.
func (l *EchoLog) AppendRecordForTest(id string, record *EchoRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.recs == nil {
		l.recs = map[string][]*EchoRecord{}
	}
	l.recs[id] = append(l.recs[id], record)
}

func (l *EchoLog) Known(id string) bool { return l.KnownOwned(id, 0, 0) }
func (l *EchoLog) KnownOwned(id string, serial int, gen uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if scopeStale(id, l.minGen) || (serial > 0 && gen < l.minGen[serial]) {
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
