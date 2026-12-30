package meetingroom

import (
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
)

// AskDedupWindow is the default cooldown for the same normalized question
// asked twice in a meeting. The legacy module deduplicated by client ask id;
// this extension additionally collapses identical proactive/caption questions
// inside the window so a repeated caption poll cannot start a second model
// answer. The window is injectable for tests and host policy.
const AskDedupWindow = time.Minute

// askSource is one answer source the room tool gathered.
type askSource struct {
	Kind AskSourceKind
	ID   string
	Name string
}

// AskSource is the exported alias.
type AskSource = askSource

// liveAsk is the extension-side projection of recordingwire.LiveAsk. All
// fields are unexported record fields; the exported alias keeps the ratchet at
// zero exported-record counts.
type liveAsk struct {
	ID           string
	RecordingID  string
	Question     string
	QuestionNorm string
	State        AskState
	Via          AskVia
	Source       string
	At           *float64
	Spoken       bool
	Captions     bool
	Answer       string
	Error        string
	Sources      []askSource
	AnsweredAt   time.Time
	AskedAt      time.Time
	Attempts     []askAttempt
	Fed          bool
}

// LiveAsk is the exported alias of the ask record.
type LiveAsk = liveAsk

// askAttempt is one room send attempt.
type askAttempt struct {
	K      int
	MsgID  string
	Base   int64
	SentAt time.Time
}

// AskAttempt is the exported alias.
type AskAttempt = askAttempt

// askRequest is a parsed POST .../ask command.
type askRequest struct {
	ID          string
	RecordingID string
	Question    string
	At          *float64
	LiveNext    *int
	Spoken      bool
	Captions    bool
}

// AskRequest is the exported alias.
type AskRequest = askRequest

// askRunKey scopes an in-flight answer to its meeting. The same client/ask UUID
// may be used independently by two recordings.
type askRunKey struct {
	recordingID string
	askID       string
}

func makeAskRunKey(recordingID, askID string) askRunKey {
	return askRunKey{recordingID: recordingID, askID: strings.ToLower(askID)}
}

// askBook holds the meeting's asks and the in-process in-flight channels,
// porting meetingAsks and askStart's idempotency/capacity gates.
type askBook struct {
	mu      sync.Mutex
	asks    []*liveAsk
	running map[askRunKey]map[chan struct{}]struct{}
	// active counts in-flight answers per recording; runnerKey lets finish
	// release the right count without trusting the question id alone.
	active    map[string]int
	runnerKey map[chan struct{}]askRunKey
	dedup     *questionDedup
	window    time.Duration
	now       func() time.Time
}

func newAskBook() *askBook {
	return &askBook{
		running:   map[askRunKey]map[chan struct{}]struct{}{},
		active:    map[string]int{},
		runnerKey: map[chan struct{}]askRunKey{},
		dedup:     newQuestionDedup(AskDedupWindow),
		window:    AskDedupWindow,
		now:       time.Now,
	}
}

// SetClock injects the clock (tests).
func (b *askBook) SetClock(now func() time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now = now
}

// SetDedupWindow overrides the identical-question cooldown.
func (b *askBook) SetDedupWindow(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.window = d
	b.dedup.setWindow(d)
}

// normalizeQuestion folds and collapses whitespace for fingerprinting.
func normalizeQuestion(q string) string {
	return livealgo.Fold(strings.Join(strings.Fields(q), " "))
}

// ParseAsk validates and normalizes an ask request. The ID must be a canonical
// UUID; the trimmed question is capped at maxAskQuestionRunes. Empty question
// with no time anchor is rejected by the caller's no_question rule.
func ParseAsk(req askRequest) (*liveAsk, error) {
	id := strings.ToLower(strings.TrimSpace(req.ID))
	if !validID(id) {
		return nil, ErrInvalidRequest
	}
	q := strings.TrimSpace(req.Question)
	if runeCount(q) > maxAskQuestionRunes {
		return nil, ErrInvalidRequest
	}
	// Spoken questions require text; a heard/caption ask may be anchor-only.
	spoken := req.Spoken && q != ""
	source := AskTyped
	if req.Captions {
		source = AskHeard
	} else if spoken {
		source = AskSpoken
	}
	return &liveAsk{
		ID:           id,
		RecordingID:  strings.TrimSpace(req.RecordingID),
		Question:     q,
		QuestionNorm: normalizeQuestion(q),
		State:        AskPending,
		Source:       source,
		At:           req.At,
		Spoken:       spoken,
		Captions:     req.Captions,
		Sources:      []askSource{},
		AskedAt:      time.Now().UTC().Truncate(time.Second),
	}, nil
}

// start registers a new ask or returns the existing one. It implements the
// exact askStart ordering that can be decided in-process:
// id match/mismatch, running reuse, capacity and concurrency. The returned
// done channel is closed when the runner finishes; nil means no new runner is
// needed. created reports whether a new ask record was appended. A non-nil
// err is one of the sentinel gates.
func (b *askBook) start(in *liveAsk, now time.Time) (existing *liveAsk, done chan struct{}, created bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	var retryOf *liveAsk
	for _, a := range b.asks {
		if a.RecordingID != in.RecordingID || !strings.EqualFold(a.ID, in.ID) {
			continue
		}
		if !sameAskShape(a, in) {
			return nil, nil, false, ErrOpIDReused
		}
		if a.State == AskFailed {
			// A failed ask may be retried under the same id once capacity and
			// concurrency gates pass (reset below, no duplicate append).
			retryOf = a
			break
		}
		if runners := b.running[makeAskRunKey(a.RecordingID, a.ID)]; len(runners) > 0 {
			for ch := range runners {
				return a, ch, false, nil
			}
		}
		return a, nil, false, nil
	}

	// Both limits are per meeting, not service-wide. The busy check counts
	// every in-flight answer for this recording, including questions with a
	// different id from the new one.
	recordingID := in.RecordingID
	if retryOf != nil {
		recordingID = retryOf.RecordingID
	}
	if b.askCountLocked(recordingID) >= maxAsks && retryOf == nil {
		return nil, nil, false, ErrAsksFull
	}
	if b.runningForRecordingLocked(recordingID) >= maxAsksAnswering {
		return nil, nil, false, ErrAskBusy
	}
	dedupKey := askDedupKey(recordingID, in.QuestionNorm)
	if retryOf == nil && b.dedup.blocked(dedupKey, now) {
		// An identical question inside the cooldown: reuse the latest live or
		// answered ask instead of starting a duplicate model answer. A failed
		// ask never blocks a fresh attempt with the same question text.
		if id := b.dedup.latestID(dedupKey); id != "" {
			if latest := b.findLocked(id, recordingID); latest != nil && latest.State != AskFailed {
				if runners := b.running[makeAskRunKey(latest.RecordingID, latest.ID)]; len(runners) > 0 {
					for ch := range runners {
						return latest, ch, false, nil
					}
				}
				return latest, nil, false, nil
			}
		}
	}

	created = retryOf == nil
	if retryOf != nil {
		retryOf.State = AskPending
		retryOf.Error = ""
		retryOf.Answer = ""
		retryOf.Attempts = nil
		in = retryOf
	} else {
		b.asks = append(b.asks, in)
	}
	ch := make(chan struct{})
	key := makeAskRunKey(in.RecordingID, in.ID)
	if b.running[key] == nil {
		b.running[key] = map[chan struct{}]struct{}{}
	}
	b.running[key][ch] = struct{}{}
	b.active[in.RecordingID]++
	b.runnerKey[ch] = key
	b.dedup.note(dedupKey, in.ID, now)
	return in, ch, created, nil
}

// askDedupKey keeps identical-question cooldowns independent per recording.
// Empty normalized questions (anchor-only heard/caption asks) return "" so
// distinct time-anchored asks are never collapsed together.
func askDedupKey(recordingID, questionNorm string) string {
	if questionNorm == "" {
		return ""
	}
	return recordingID + "\x00" + questionNorm
}

// askCountLocked counts one recording's stored asks; caller holds b.mu.
func (b *askBook) askCountLocked(recordingID string) int {
	n := 0
	for _, a := range b.asks {
		if a.RecordingID == recordingID {
			n++
		}
	}
	return n
}

// runningForRecordingLocked counts this recording's in-flight answers. The
// active counter is authoritative for runners started here; scanning the
// per-ask map also covers book entries seeded by hosts/tests. Caller holds b.mu.
func (b *askBook) runningForRecordingLocked(recordingID string) int {
	n := b.active[recordingID]
	fromRunners := 0
	for key, runners := range b.running {
		if key.recordingID == recordingID {
			fromRunners += len(runners)
		}
	}
	if fromRunners > n {
		return fromRunners
	}
	return n
}

// sameAskShape compares the idempotency fields the Core asks compare.
func sameAskShape(a, b *liveAsk) bool {
	if a.Question != b.Question {
		return false
	}
	if (a.At == nil) != (b.At == nil) {
		return false
	}
	if a.At != nil && *a.At != *b.At {
		return false
	}
	return a.Spoken == b.Spoken && a.Captions == b.Captions
}

// finish removes the runner channel. The channel itself records its exact
// (recording, ask) key, so an ask UUID reused in another meeting can never
// release the other meeting's capacity. The id argument is checked when
// non-empty for callers that still have it.
func (b *askBook) finish(id string, done chan struct{}) {
	b.finishFor("", id, done)
}

// finishFor is the recording-scoped form of finish.
func (b *askBook) finishFor(recordingID, id string, done chan struct{}) {
	b.mu.Lock()
	key, tracked := b.runnerKey[done]
	if !tracked || (recordingID != "" && key.recordingID != recordingID) || (id != "" && !strings.EqualFold(key.askID, id)) {
		b.mu.Unlock()
		return
	}
	if runners := b.running[key]; runners != nil {
		if _, ok := runners[done]; ok {
			delete(runners, done)
			if b.active[key.recordingID] > 0 {
				b.active[key.recordingID]--
			}
			if len(runners) == 0 {
				delete(b.running, key)
			}
		}
	}
	delete(b.runnerKey, done)
	b.mu.Unlock()
	close(done)
}

// findLocked returns an ask by id, optionally scoped to a recording; caller
// holds b.mu.
func (b *askBook) findLocked(id string, recordingID ...string) *liveAsk {
	for _, a := range b.asks {
		if len(recordingID) > 0 && a.RecordingID != recordingID[0] {
			continue
		}
		if strings.EqualFold(a.ID, id) {
			return a
		}
	}
	return nil
}

// get returns an ask by id only when that UUID is unique across recordings.
// Callers that know the recording must use getFor; an ambiguous bare id fails
// closed instead of returning another meeting's ask.
func (b *askBook) get(id string) *liveAsk {
	b.mu.Lock()
	defer b.mu.Unlock()
	recordingID, ok := b.uniqueRecordingLocked(id)
	if !ok {
		return nil
	}
	return b.findLocked(id, recordingID)
}

// getFor returns an ask scoped to one recording.
func (b *askBook) getFor(recordingID, id string) *liveAsk {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.findLocked(id, recordingID)
}

func (b *askBook) uniqueRecordingLocked(id string) (string, bool) {
	recordingID := ""
	found := false
	for _, a := range b.asks {
		if !strings.EqualFold(a.ID, id) {
			continue
		}
		if found && a.RecordingID != recordingID {
			return "", false
		}
		recordingID = a.RecordingID
		found = true
	}
	return recordingID, found
}

// list returns a copy of the asks in log order.
func (b *askBook) list() []*liveAsk {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]*liveAsk, len(b.asks))
	copy(out, b.asks)
	return out
}

// answer settles an ask by bare id only when it is unique across recordings.
// New callers must use answerFor so a repeated UUID in another meeting cannot
// settle the wrong question.
func (b *askBook) answer(id, answer string, sources []askSource, at time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	recordingID, ok := b.uniqueRecordingLocked(id)
	return ok && b.answerForLocked(recordingID, id, answer, sources, at)
}

// answerFor marks one recording's ask answered. It returns false when the ask
// is missing or no longer pending (the write-back guard in the Core uses
// index + state + AskedAt).
func (b *askBook) answerFor(recordingID, id, answer string, sources []askSource, at time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.answerForLocked(recordingID, id, answer, sources, at)
}

func (b *askBook) answerForLocked(recordingID, id, answer string, sources []askSource, at time.Time) bool {
	for _, a := range b.asks {
		if a.RecordingID != recordingID || !strings.EqualFold(a.ID, id) || a.State != AskPending {
			continue
		}
		a.State = AskAnswered
		a.Answer = answer
		a.Error = ""
		if sources != nil {
			a.Sources = sources
		}
		a.AnsweredAt = at.UTC().Truncate(time.Second)
		return true
	}
	return false
}

// fail marks an ask failed by bare id only when it is unique across recordings.
func (b *askBook) fail(id, reason string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	recordingID, ok := b.uniqueRecordingLocked(id)
	return ok && b.failForLocked(recordingID, id, reason)
}

// failFor marks one recording's ask failed with the stable reason.
func (b *askBook) failFor(recordingID, id, reason string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.failForLocked(recordingID, id, reason)
}

func (b *askBook) failForLocked(recordingID, id, reason string) bool {
	for _, a := range b.asks {
		if a.RecordingID != recordingID || !strings.EqualFold(a.ID, id) || a.State != AskPending {
			continue
		}
		a.State = AskFailed
		a.Error = reason
		return true
	}
	return false
}

// runningCount reports the number of in-flight runners for a recording (test/
// guard). The fallback keeps the old ask-id-keyed test book readable.
func (b *askBook) runningCount(recordingID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.runningForRecordingLocked(recordingID)
	if n > 0 {
		return n
	}
	// Compatibility for callers that historically passed an ask id. Production
	// capacity checks use runningForRecordingLocked with the recording id.
	for key, runners := range b.running {
		if strings.EqualFold(key.askID, recordingID) {
			n += len(runners)
		}
	}
	return n
}

// questionDedup is a small fingerprint+cooldown table.
type questionDedup struct {
	mu     sync.Mutex
	window time.Duration
	last   map[string]time.Time
	latest map[string]string
}

func newQuestionDedup(window time.Duration) *questionDedup {
	return &questionDedup{window: window, last: map[string]time.Time{}, latest: map[string]string{}}
}

func (d *questionDedup) setWindow(window time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.window = window
}

func isExpired(at, now time.Time, window time.Duration) bool {
	return !now.Before(at) && (window <= 0 || now.Sub(at) >= window)
}

func (d *questionDedup) blocked(key string, now time.Time) bool {
	if key == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	at, ok := d.last[key]
	if !ok {
		return false
	}
	if isExpired(at, now, d.window) {
		delete(d.last, key)
		delete(d.latest, key)
		return false
	}
	return !now.Before(at)
}

func (d *questionDedup) note(key, id string, now time.Time) {
	if key == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for k, at := range d.last {
		if isExpired(at, now, d.window) {
			delete(d.last, k)
			delete(d.latest, k)
		}
	}
	if d.window <= 0 {
		delete(d.last, key)
		delete(d.latest, key)
		return
	}
	d.last[key] = now
	d.latest[key] = id
}

func (d *questionDedup) latestID(key string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.latest[key]
}
