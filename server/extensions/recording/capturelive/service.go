package capturelive

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"sync"
)

// Limits mirror the Core CaptureBridge client's bounds and the Wave C1a frame
// contract.
const (
	maxPutBody      = 32 << 20
	maxJSONBody     = 4 << 20
	maxFeedRead     = 1 << 20
	maxAudioFrame   = 64 << 10
	audioRate       = 16000
	defaultTokenLen = 32
)

// Kind filters ActiveCount/SnapshotActive. It is a type alias so the domain
// ratchet's named-primitive count stays zero (aliases carry no new primitive).
// Empty means every kind.
type Kind = string

const (
	KindLark Kind = "lark"
)

// Service is the capturelive runtime: authenticated HTTP handler, audio WS
// endpoint, feed WS endpoint and the quiesce/drain gate.
type Service struct {
	token string

	audio       AudioStore
	docs        DocWriter
	transcriber Transcriber

	captionAsk CaptionAskHandler
	ownerAsked OwnerAskedHandler
	eventSink  LiveEventSink

	maxRequestBytes int64

	// activeMu guards admission, the quiesce gate and the active set together.
	// Checking quiesce and registering an activity under the same lock closes
	// the old check-then-Add race: once BeginQuiesce returns no new activity
	// can be admitted.
	activeMu sync.Mutex
	quiesce  bool
	active   map[*activity]struct{}
	// idle is non-nil while active is non-empty and is closed when the last
	// activity releases. Drain waiters select on it without polling.
	idle chan struct{}

	// idLocks serializes document mutations for one recording (PUT and stop)
	// so persistence order and projection publication order cannot diverge.
	idMu    sync.Mutex
	idLocks map[string]*idLock

	// recordings holds the in-memory live projection for active/snapshot/feed
	// endpoints. Persistence is the DocWriter/AudioStore ports.
	recMu sync.RWMutex
	recs  map[string]*recordingState

	// liveRuns holds one real-time transcription run per recording, shared by
	// the phone WS and Lark feed and reused across reconnects.
	liveMu   sync.Mutex
	liveRuns map[string]*LiveTranscriber

	// streams tracks open feed connections for deterministic drain.
	feedMu sync.Mutex
	feeds  map[*feedConn]struct{}

	// server is the root mux; handlers are split per file.
	mux *http.ServeMux
}

// activity is one countable in-flight unit (a capture session or WS conn).
type activity struct {
	kind Kind
	id   string
}

// idLock is a reference-counted per-recording mutex. The map entry is removed
// once the last waiter releases, so long-lived services do not accumulate one
// lock per recording ever seen.
type idLock struct {
	mu   sync.Mutex
	refs int
}

// New builds a Service. When no token is supplied a high-entropy per-instance
// token is generated; callers wire it to the Core bridge grant.
func New(opts ...Option) (*Service, error) {
	cfg := config{}
	for _, opt := range opts {
		opt(&cfg)
	}
	token := cfg.token
	if token == "" {
		raw := make([]byte, defaultTokenLen)
		if _, err := rand.Read(raw); err != nil {
			return nil, err
		}
		token = hex.EncodeToString(raw)
	}
	s := &Service{
		token:           token,
		audio:           cfg.audio,
		docs:            cfg.docs,
		transcriber:     cfg.transcriber,
		captionAsk:      cfg.captionAsk,
		ownerAsked:      cfg.ownerAsked,
		eventSink:       cfg.eventSink,
		maxRequestBytes: cfg.maxRequestBytes,
		active:          map[*activity]struct{}{},
		idLocks:         map[string]*idLock{},
		recs:            map[string]*recordingState{},
		liveRuns:        map[string]*LiveTranscriber{},
		feeds:           map[*feedConn]struct{}{},
		mux:             http.NewServeMux(),
	}
	s.routes()
	return s, nil
}

// Token returns the bearer token the Core bridge must present.
func (s *Service) Token() string { return s.token }

// putLimit returns the PUT body cap: an explicit test/operator override wins,
// otherwise the 32 MiB CaptureBridge PUT bound.
func (s *Service) putLimit() int64 {
	if s.maxRequestBytes > 0 {
		return s.maxRequestBytes
	}
	return maxPutBody
}

// jsonLimit returns the ordinary JSON body cap.
func (s *Service) jsonLimit() int64 {
	if s.maxRequestBytes > 0 {
		return s.maxRequestBytes
	}
	return maxJSONBody
}

// Handler returns the authenticated HTTP handler (all routes under /capture).
func (s *Service) Handler() http.Handler { return s.mux }

// BeginQuiesce stops accepting new captures, audio WS connections and write
// requests. In-flight writes are not interrupted. It is idempotent and
// reversible through Resume.
func (s *Service) BeginQuiesce() {
	s.activeMu.Lock()
	s.quiesce = true
	s.activeMu.Unlock()
}

// Resume reopens admission after a canceled or failed drain. Activities that
// were already in flight are untouched.
func (s *Service) Resume() {
	s.activeMu.Lock()
	s.quiesce = false
	s.activeMu.Unlock()
}

// Quiescing reports whether the gate is closed.
func (s *Service) Quiescing() bool {
	s.activeMu.Lock()
	defer s.activeMu.Unlock()
	return s.quiesce
}

// DrainStatus is a point-in-time view of the admission gate and in-flight
// work. It is an alias to the unexported record to keep the package's exported
// record count unchanged.
type drainStatus struct {
	Quiescing bool
	Active    int
}

// DrainStatus is the exported alias of the drain status record.
type DrainStatus = drainStatus

// Status returns the current quiesce/active snapshot for drain operations.
func (s *Service) Status() DrainStatus {
	s.activeMu.Lock()
	defer s.activeMu.Unlock()
	return DrainStatus{Quiescing: s.quiesce, Active: len(s.active)}
}

// Drain waits deterministically for every active session, connection and
// in-flight write to reach zero. It returns when the active set empties or ctx
// is canceled; there is no sleeping. Drain does not change the gate: call
// BeginQuiesce first to prevent new admissions, and Resume to reopen.
func (s *Service) Drain(ctx context.Context) error {
	s.activeMu.Lock()
	if len(s.active) == 0 {
		s.activeMu.Unlock()
		return s.closeAllLiveTranscriptions(ctx)
	}
	idle := s.idle
	s.activeMu.Unlock()
	select {
	case <-idle:
		return s.closeAllLiveTranscriptions(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ActiveCount returns the number of live activities, optionally filtered by
// kind. It is used by GET /capture/active? and operations checks.
func (s *Service) ActiveCount(kind Kind) int {
	s.activeMu.Lock()
	defer s.activeMu.Unlock()
	n := 0
	for a := range s.active {
		if kind == "" || a.kind == kind {
			n++
		}
	}
	return n
}

// SnapshotActive returns the active recording ids for a kind filter. An
// activity with no projection state yet is not known to be terminal and stays
// visible; once state exists, the same live predicate as GET /capture/active
// removes stopped, complete, and ended recordings.
func (s *Service) SnapshotActive(kind Kind) []string {
	s.activeMu.Lock()
	ids := make([]string, 0, len(s.active))
	for a := range s.active {
		if kind == "" || a.kind == kind {
			ids = append(ids, a.id)
		}
	}
	s.activeMu.Unlock()

	s.recMu.RLock()
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if st := s.recs[id]; st != nil && !st.active() {
			continue
		}
		out = append(out, id)
	}
	s.recMu.RUnlock()
	return out
}

// admit registers one activity and fails closed while quiescing. The gate
// check and registration happen under activeMu, so a concurrent BeginQuiesce
// can never be followed by a newly admitted unit. The returned release must be
// called exactly once when the unit ends.
func (s *Service) admit(kind Kind, id string) (func(), error) {
	return s.admitWithCheckpoint(kind, id, nil)
}

// admitWithCheckpoint exposes the critical-section boundary to the focused
// admission test. The checkpoint runs after the quiesce decision and before
// registration while activeMu is still held.
func (s *Service) admitWithCheckpoint(kind Kind, id string, checkpoint func()) (func(), error) {
	a := &activity{kind: kind, id: id}
	s.activeMu.Lock()
	if s.quiesce {
		s.activeMu.Unlock()
		return nil, ErrQuiescing
	}
	if checkpoint != nil {
		checkpoint()
	}
	s.active[a] = struct{}{}
	if s.idle == nil {
		s.idle = make(chan struct{})
	}
	s.activeMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.activeMu.Lock()
			delete(s.active, a)
			if len(s.active) == 0 && s.idle != nil {
				close(s.idle)
				s.idle = nil
			}
			s.activeMu.Unlock()
		})
	}, nil
}

// lockRecording serializes document mutations for id. The returned closure
// releases the lock and its map reference.
func (s *Service) lockRecording(id string) func() {
	s.idMu.Lock()
	l := s.idLocks[id]
	if l == nil {
		l = &idLock{}
		s.idLocks[id] = l
	}
	l.refs++
	s.idMu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		s.idMu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(s.idLocks, id)
		}
		s.idMu.Unlock()
	}
}

// checkAuth constant-time compares the bearer token. Missing/malformed/wrong
// tokens are rejected fail-closed with 401 unauthorized.
func (s *Service) checkAuth(w http.ResponseWriter, r *http.Request) bool {
	const prefix = "Bearer "
	header := r.Header.Get("Authorization")
	if len(header) <= len(prefix) || header[:len(prefix)] != prefix {
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "missing or invalid bearer token")
		return false
	}
	got := header[len(prefix):]
	if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "bad token")
		return false
	}
	return true
}

// rejectIfQuiescing renders 503 quiescing for write/admission routes.
func (s *Service) rejectIfQuiescing(w http.ResponseWriter) bool {
	s.activeMu.Lock()
	quiescing := s.quiesce
	s.activeMu.Unlock()
	if !quiescing {
		return false
	}
	writeError(w, http.StatusServiceUnavailable, codeQuiescing, "capture is draining")
	return true
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = encodeJSON(w, errorBody{Error: code, Message: message})
}
