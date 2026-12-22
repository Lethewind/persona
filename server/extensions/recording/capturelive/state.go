package capturelive

import (
	"encoding/json"
	"net/http"
	"time"
)

// recordingState is the package-local live projection for one capture id. It
// holds the in-memory live lines/topics/highlights and the latest snapshot
// fields the HTTP endpoints return. Persisted truth lives in the ports.
type recordingState struct {
	id string

	createdAt time.Time
	updatedAt time.Time

	title             string
	startedAt         time.Time
	endedAt           time.Time
	duration          float64
	complete          bool
	stopped           bool
	hubTranscribed    bool
	transcriptionDone bool
	minutesState      string
	attendance        string
	attendees         []string

	capture       captureWire
	room          *roomViewWire
	cardMessageID string
	cardChatID    string
	owner         string

	live       []liveSegment
	liveNext   int
	topics     []topicWire
	topicsRev  int64
	highlights []highlightWire
	highRev    int64

	artifacts    []artifactWire
	artifactsRev int64

	minutes json.RawMessage

	// audioPos is the next sample offset expected from the audio WS/feed.
	audioPos int64
	final    bool
}

func newRecordingState(id string, now time.Time) *recordingState {
	return &recordingState{
		id:         id,
		createdAt:  now,
		startedAt:  now,
		attendees:  []string{},
		live:       []liveSegment{},
		topics:     []topicWire{},
		highlights: []highlightWire{},
		artifacts:  []artifactWire{},
	}
}

// active reports whether this is still a live capture. It mirrors the Core
// writers.ActiveCaptures contract: stopped, complete, or ended recordings
// remain in recs for snapshots and idempotent stops but must not be projected
// as active during restart recovery.
func (st *recordingState) active() bool {
	return !st.stopped && !st.complete && st.endedAt.IsZero()
}

// get returns the state for id, creating it on first access when create is
// true. Callers must hold s.recMu.Lock or use the locked helpers.
func (s *Service) getLocked(id string, create bool, now time.Time) *recordingState {
	st := s.recs[id]
	if st == nil && create {
		st = newRecordingState(id, now)
		s.recs[id] = st
	}
	return st
}

func encodeJSON(w http.ResponseWriter, v any) error {
	enc := json.NewEncoder(w)
	return enc.Encode(v)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	if maxBytes > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	}
	dec := json.NewDecoder(r.Body)
	return dec.Decode(dst)
}
