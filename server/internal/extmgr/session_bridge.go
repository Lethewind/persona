package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Wave C4a-1 controlled session seam (Tracking #36339).
//
// The recording extension's sessionport client reaches the one resident Core
// meeting-session Service through this 0600 Unix socket. The backend interface
// is the eleven-method surface implemented structurally by
// meetingsessionapp.PortAdapter; this package never imports the extension or
// creates a second session book. Assistant hot paths keep reading the same
// Service in process and never cross this socket.
//
// Grants follow the audio/transcription bridge pattern: one high-entropy
// bearer token per recording run, rotated on a new run and revoked immediately
// on exit, disable or reconcile. The Just-me rollback handles are bound to the
// grant that created them and dropped when that grant dies.

const (
	sessionBridgeSocketEnv = "PERSONA_SESSION_BRIDGE_SOCKET"
	sessionBridgeTokenEnv  = "PERSONA_SESSION_BRIDGE_TOKEN"

	sessionBridgeBodyMost = 64 << 10

	// sessionBridgeMaxMarksPerGrant bounds rollback handles retained for one
	// extension run even when a caller never releases or rolls them back.
	sessionBridgeMaxMarksPerGrant = 64
)

// sessionBridgeBackend is the Core session surface. *meetingsessionapp.PortAdapter
// satisfies it structurally; tests can substitute a recording of the calls.
type sessionBridgeBackend interface {
	SessionTurnSent(ctx context.Context, machine, session, domain string, persona bool) (time.Time, error)
	SessionTurnUnsent(machine, session string, at time.Time)
	SessionTurnStopped(machine, session string, stoppedAt time.Time, stoppedStatus string, restarted bool) bool
	SessionTurnRunning(ctx context.Context, machine, session string) (bool, error)
	SessionTurnAgentRunning(ctx context.Context, machine string) (bool, error)
	SessionJustMeMark(machine, session string) func()
	SessionJustMeMarkE(machine, session string) (func(), error)
	GuestOf(ctx context.Context, machine, session string) ([]string, bool, error)
	RoomOf(ctx context.Context, machine, session string) (string, bool, error)
	GuestSetRoom(ctx context.Context, machine, id, domain string, tools ...string) error
	GuestDrop(ctx context.Context, id string) error
	IsRoom(session string) bool
}

// sessionMark is one outstanding Just-me rollback bound to its issuing grant.
type sessionMark struct {
	grant    *bridgeGrant
	rollback func()
	machine  string
	session  string
	seq      uint64
}

// sessionBridge is the host side of the session seam.
type sessionBridge struct {
	path      string
	ln        net.Listener
	srv       *http.Server
	port      sessionBridgeBackend
	mux       *http.ServeMux
	logf      func(string, ...any)
	consumers bridgeConsumers

	mu       sync.Mutex
	grants   map[string]*bridgeGrant // token hash -> live grant
	seqByExt map[string]uint64
	marks    map[string]sessionMark // mark id -> rollback and owning grant
	markSeq  uint64
	closed   bool
}

// StartSessionBridge starts the session seam on path (empty: the manager's data
// directory), backed by the single resident PortAdapter. It is idempotent: a
// second call returns the running bridge. Production traffic is not switched
// here; later Wave C wiring decides when the extension uses it.
func (h *Manager) StartSessionBridge(path string, port sessionBridgeBackend, allowedConsumers ...string) (*sessionBridge, error) {
	if h.sessionBridge != nil {
		return h.sessionBridge, nil
	}
	if path == "" {
		path = filepath.Join(h.cfg.dir, "session-bridge.sock")
	}
	b, err := startSessionBridge(path, port, h.logf, allowedConsumers...)
	if err != nil {
		return nil, err
	}
	h.sessionBridge = b
	return b, nil
}

// startSessionBridge listens and serves without a Manager; used by tests.
func startSessionBridge(path string, port sessionBridgeBackend, logf func(string, ...any), allowedConsumers ...string) (*sessionBridge, error) {
	if port == nil {
		return nil, errors.New("session bridge: nil session backend")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	_ = os.Remove(path)
	ln, err := osproc.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	b := &sessionBridge{
		path:      path,
		ln:        ln,
		port:      port,
		logf:      logf,
		consumers: newBridgeConsumers(allowedConsumers...),
		grants:    map[string]*bridgeGrant{},
		seqByExt:  map[string]uint64{},
		marks:     map[string]sessionMark{},
	}
	mux := http.NewServeMux()
	b.mux = mux
	// These are the bridge's own Unix-socket endpoints, not Hub HTTP routes.
	// A table keeps the independent listener's surface in one place and keeps
	// the Hub route inventory from listing paths the Hub never serves.
	for path, handle := range map[string]http.HandlerFunc{
		"/session/turn/sent":          b.handleTurnSent,
		"/session/turn/unsent":        b.handleTurnUnsent,
		"/session/turn/stopped":       b.handleTurnStopped,
		"/session/turn/running":       b.handleTurnRunning,
		"/session/turn/agent-running": b.handleTurnAgentRunning,
		"/session/justme/mark":        b.handleJustMeMark,
		"/session/justme/rollback":    b.handleJustMeRollback,
		"/session/justme/release":     b.handleJustMeRelease,
		"/session/guest/of":           b.handleGuestOf,
		"/session/room/of":            b.handleRoomOf,
		"/session/guest/set-room":     b.handleGuestSetRoom,
		"/session/guest/drop":         b.handleGuestDrop,
		"/session/room/is":            b.handleIsRoom,
	} {
		mux.HandleFunc(path, handle)
	}
	b.srv = &http.Server{Handler: mux}
	go func() {
		if err := b.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && b.logf != nil {
			b.logf("session bridge: %v", err)
		}
	}()
	return b, nil
}

// Close stops the seam, revokes every grant and drops all rollback handles.
// A dropped handle is not invoked here: revocation can race with a delivered
// send, and the Service's own Started guard makes a late rollback a no-op.
func (b *sessionBridge) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	grants := make([]*bridgeGrant, 0, len(b.grants))
	for _, g := range b.grants {
		grants = append(grants, g)
	}
	b.grants = map[string]*bridgeGrant{}
	b.marks = map[string]sessionMark{}
	b.mu.Unlock()
	for _, g := range grants {
		g.revoke()
	}
	_ = b.srv.Close()
	_ = b.ln.Close()
	_ = os.Remove(b.path)
}

// issue rotates extID's grant and returns the new token. Marks belonging to
// the previous generation are dropped with it.
func (b *sessionBridge) issue(extID string) (socketPath, token string) {
	raw := randomBridgeToken()
	hash := hashToken(raw)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return b.path, ""
	}
	seq := b.seqByExt[extID] + 1
	b.seqByExt[extID] = seq
	var dead []*bridgeGrant
	for oldHash, g := range b.grants {
		if g.extID == extID {
			delete(b.grants, oldHash)
			dead = append(dead, g)
		}
	}
	b.dropMarksForGrantsLocked(dead)
	g := &bridgeGrant{extID: extID, seq: seq, hash: hash}
	b.grants[hash] = g
	b.mu.Unlock()
	for _, old := range dead {
		old.revoke()
	}
	return b.path, raw
}

// revokeExtension revokes every live grant and drops every mark for extID.
func (b *sessionBridge) revokeExtension(extID string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	var dead []*bridgeGrant
	for hash, g := range b.grants {
		if g.extID == extID {
			delete(b.grants, hash)
			dead = append(dead, g)
		}
	}
	b.dropMarksForGrantsLocked(dead)
	b.mu.Unlock()
	for _, g := range dead {
		g.revoke()
	}
}

// dropMarksForGrantsLocked removes the given grants' rollback handles. The
// caller holds b.mu; the rollback funcs themselves belong to the Service and
// are deliberately not called.
func (b *sessionBridge) dropMarksForGrantsLocked(grants []*bridgeGrant) {
	if len(grants) == 0 || len(b.marks) == 0 {
		return
	}
	dead := make(map[*bridgeGrant]struct{}, len(grants))
	for _, g := range grants {
		dead[g] = struct{}{}
	}
	for id, mark := range b.marks {
		if _, ok := dead[mark.grant]; ok {
			delete(b.marks, id)
		}
	}
}

// authenticate validates a bearer token and returns its live grant.
func (b *sessionBridge) authenticate(header string) (*bridgeGrant, bool) {
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return nil, false
	}
	token := strings.TrimSpace(header[len(prefix):])
	if token == "" {
		return nil, false
	}
	b.mu.Lock()
	g := b.grants[hashToken(token)]
	b.mu.Unlock()
	if g == nil || g.isRevoked() {
		return nil, false
	}
	return g, true
}

func (b *sessionBridge) authorize(w http.ResponseWriter, r *http.Request) (*bridgeGrant, bool) {
	g, ok := b.authenticate(r.Header.Get("Authorization"))
	if !ok {
		writeDomainBridgeError(w, http.StatusUnauthorized, "unauthorized", "missing, invalid or revoked instance token")
		return nil, false
	}
	return g, true
}

// bindSessionBridge injects the grant environment and exit revocation into an
// approved recording run. No-op without a bridge or for any other extension.
func (h *Manager) bindSessionBridge(id string, spec *host.Spec) {
	b := h.sessionBridge
	if b == nil {
		return
	}
	if !b.consumers.allows(id) {
		return
	}
	prevStart := spec.StartEnv
	spec.StartEnv = func() []string {
		socketPath, token := b.issue(id)
		env := []string{sessionBridgeSocketEnv + "=" + socketPath,
			sessionBridgeTokenEnv + "=" + token}
		if prevStart != nil {
			env = append(env, prevStart()...)
		}
		return env
	}
	prevObserve := spec.Observe
	spec.Observe = &bridgeRunObserver{next: prevObserve, bridge: b, id: id}
}

func (h *Manager) revokeSessionBridge(id string) {
	if h.sessionBridge != nil {
		h.sessionBridge.revokeExtension(id)
	}
}

func (h *Manager) closeSessionBridge() {
	if h.sessionBridge != nil {
		h.sessionBridge.Close()
	}
}

// ---- wire documents ----

type sessionMachineRequest struct {
	Machine string `json:"machine"`
	Session string `json:"session"`
}

type sessionTurnSentRequest struct {
	Machine string `json:"machine"`
	Session string `json:"session"`
	Domain  string `json:"domain"`
	Persona bool   `json:"persona"`
}

type sessionTurnUnsentRequest struct {
	Machine string    `json:"machine"`
	Session string    `json:"session"`
	At      time.Time `json:"at"`
}

type sessionTurnStoppedRequest struct {
	Machine       string    `json:"machine"`
	Session       string    `json:"session"`
	StoppedAt     time.Time `json:"stopped_at"`
	StoppedStatus string    `json:"stopped_status"`
	Restarted     bool      `json:"restarted"`
}

type sessionAgentRunningRequest struct {
	Machine string `json:"machine"`
}

type sessionJustMeMarkRequest struct {
	Machine string `json:"machine"`
	Session string `json:"session"`
}

type sessionJustMeRollbackRequest struct {
	MarkID string `json:"mark_id"`
}

type sessionGuestSetRoomRequest struct {
	Machine string   `json:"machine"`
	ID      string   `json:"id"`
	Domain  string   `json:"domain"`
	Tools   []string `json:"tools,omitempty"`
}

type sessionGuestDropRequest struct {
	ID string `json:"id"`
}

type sessionIsRoomRequest struct {
	Session string `json:"session"`
}

type sessionTurnSentResponse struct {
	At time.Time `json:"at"`
}

type sessionStoppedResponse struct {
	Stopped bool `json:"stopped"`
}

type sessionRunningResponse struct {
	Running bool `json:"running"`
}

type sessionGuestOfResponse struct {
	Tools []string `json:"tools"`
	Guest bool     `json:"guest"`
}

type sessionRoomOfResponse struct {
	Room  string `json:"room"`
	Found bool   `json:"found"`
}

type sessionIsRoomResponse struct {
	IsRoom bool `json:"is_room"`
}

type sessionJustMeMarkResponse struct {
	MarkID string `json:"mark_id"`
}

type sessionOKResponse struct {
	OK bool `json:"ok"`
}

func decodeSessionRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, sessionBridgeBodyMost+1)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeDomainBridgeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "session request exceeds 64 KiB")
		} else {
			writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON session request")
		}
		return false
	}
	// A request carrying a second JSON value is ambiguous and refused.
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "one JSON value per request")
		return false
	}
	return true
}

func writeSessionResult(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeSessionBackendError(w http.ResponseWriter, err error) {
	writeDomainBridgeError(w, http.StatusInternalServerError, "session_backend", err.Error())
}

func (b *sessionBridge) handleTurnSent(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req sessionTurnSentRequest
	if !decodeSessionRequest(w, r, &req) {
		return
	}
	at, err := b.port.SessionTurnSent(r.Context(), req.Machine, req.Session, req.Domain, req.Persona)
	if err != nil {
		writeSessionBackendError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, sessionTurnSentResponse{At: at})
}

func (b *sessionBridge) handleTurnUnsent(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req sessionTurnUnsentRequest
	if !decodeSessionRequest(w, r, &req) {
		return
	}
	b.port.SessionTurnUnsent(req.Machine, req.Session, req.At)
	writeSessionResult(w, http.StatusOK, sessionOKResponse{OK: true})
}

func (b *sessionBridge) handleTurnStopped(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req sessionTurnStoppedRequest
	if !decodeSessionRequest(w, r, &req) {
		return
	}
	stopped := b.port.SessionTurnStopped(req.Machine, req.Session, req.StoppedAt, req.StoppedStatus, req.Restarted)
	writeSessionResult(w, http.StatusOK, sessionStoppedResponse{Stopped: stopped})
}

func (b *sessionBridge) handleTurnRunning(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req sessionMachineRequest
	if !decodeSessionRequest(w, r, &req) {
		return
	}
	running, err := b.port.SessionTurnRunning(r.Context(), req.Machine, req.Session)
	if err != nil {
		writeSessionBackendError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, sessionRunningResponse{Running: running})
}

func (b *sessionBridge) handleTurnAgentRunning(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req sessionAgentRunningRequest
	if !decodeSessionRequest(w, r, &req) {
		return
	}
	running, err := b.port.SessionTurnAgentRunning(r.Context(), req.Machine)
	if err != nil {
		writeSessionBackendError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, sessionRunningResponse{Running: running})
}

func (b *sessionBridge) handleJustMeMark(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	g, ok := b.authorize(w, r)
	if !ok {
		return
	}
	var req sessionJustMeMarkRequest
	if !decodeSessionRequest(w, r, &req) {
		return
	}
	rollback, err := b.port.SessionJustMeMarkE(req.Machine, req.Session)
	if err != nil {
		writeSessionBackendError(w, err)
		return
	}
	if rollback == nil {
		rollback = func() {}
	}
	markID := randomBridgeToken()
	b.mu.Lock()
	if b.closed || g.isRevoked() {
		b.mu.Unlock()
		writeDomainBridgeError(w, http.StatusUnauthorized, "unauthorized", "instance grant was revoked")
		return
	}
	b.markSeq++
	// Every mark keeps its own handle. Deduplicating by (grant, machine,
	// session) here races concurrent requests: the backend calls finish before
	// this lock, so an older request can install after a newer one and delete
	// the newer handle. Explicit release/rollback and the per-grant bound
	// converge retained marks instead.
	b.marks[markID] = sessionMark{
		grant:    g,
		rollback: rollback,
		machine:  req.Machine,
		session:  req.Session,
		seq:      b.markSeq,
	}
	b.evictOldestMarksLocked(g)
	b.mu.Unlock()
	writeSessionResult(w, http.StatusOK, sessionJustMeMarkResponse{MarkID: markID})
}

// evictOldestMarksLocked keeps one grant's retained handles bounded. The caller
// holds b.mu. Eviction forgets the handle without running its rollback.
func (b *sessionBridge) evictOldestMarksLocked(g *bridgeGrant) {
	for {
		count := 0
		oldestID := ""
		var oldestSeq uint64
		for id, mark := range b.marks {
			if mark.grant != g {
				continue
			}
			count++
			if oldestID == "" || mark.seq < oldestSeq {
				oldestID = id
				oldestSeq = mark.seq
			}
		}
		if count <= sessionBridgeMaxMarksPerGrant {
			return
		}
		delete(b.marks, oldestID)
	}
}

func (b *sessionBridge) handleJustMeRollback(w http.ResponseWriter, r *http.Request) {
	b.handleJustMeSettle(w, r, true)
}

func (b *sessionBridge) handleJustMeRelease(w http.ResponseWriter, r *http.Request) {
	b.handleJustMeSettle(w, r, false)
}

// handleJustMeSettle consumes a mark for its owning grant. Rollback runs the
// Service undo; release only forgets the handle after a known successful send.
// Missing ids are successful so client retries are idempotent.
func (b *sessionBridge) handleJustMeSettle(w http.ResponseWriter, r *http.Request, rollback bool) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	g, ok := b.authorize(w, r)
	if !ok {
		return
	}
	var req sessionJustMeRollbackRequest
	if !decodeSessionRequest(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.MarkID) == "" {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "mark_id is required")
		return
	}
	b.mu.Lock()
	mark, exists := b.marks[req.MarkID]
	if exists && mark.grant != g {
		b.mu.Unlock()
		writeDomainBridgeError(w, http.StatusNotFound, "not_found", "unknown mark")
		return
	}
	delete(b.marks, req.MarkID)
	b.mu.Unlock()
	if exists && rollback && mark.rollback != nil {
		mark.rollback()
	}
	writeSessionResult(w, http.StatusOK, sessionOKResponse{OK: true})
}

func (b *sessionBridge) handleGuestOf(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req sessionMachineRequest
	if !decodeSessionRequest(w, r, &req) {
		return
	}
	tools, guest, err := b.port.GuestOf(r.Context(), req.Machine, req.Session)
	if err != nil {
		writeSessionBackendError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, sessionGuestOfResponse{Tools: tools, Guest: guest})
}

func (b *sessionBridge) handleRoomOf(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req sessionMachineRequest
	if !decodeSessionRequest(w, r, &req) {
		return
	}
	room, found, err := b.port.RoomOf(r.Context(), req.Machine, req.Session)
	if err != nil {
		writeSessionBackendError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, sessionRoomOfResponse{Room: room, Found: found})
}

func (b *sessionBridge) handleGuestSetRoom(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req sessionGuestSetRoomRequest
	if !decodeSessionRequest(w, r, &req) {
		return
	}
	if err := b.port.GuestSetRoom(r.Context(), req.Machine, req.ID, req.Domain, req.Tools...); err != nil {
		writeSessionBackendError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, sessionOKResponse{OK: true})
}

func (b *sessionBridge) handleGuestDrop(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req sessionGuestDropRequest
	if !decodeSessionRequest(w, r, &req) {
		return
	}
	if err := b.port.GuestDrop(r.Context(), req.ID); err != nil {
		writeSessionBackendError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, sessionOKResponse{OK: true})
}

func (b *sessionBridge) handleIsRoom(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req sessionIsRoomRequest
	if !decodeSessionRequest(w, r, &req) {
		return
	}
	writeSessionResult(w, http.StatusOK, sessionIsRoomResponse{IsRoom: b.port.IsRoom(req.Session)})
}

// bridgeErrorWire is the stable JSON error document shared by the controlled
// local bridges.
type bridgeErrorWire struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeDomainBridgeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(bridgeErrorWire{Error: code, Message: msg})
}
