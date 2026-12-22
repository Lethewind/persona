package extmgr

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Wave C2b runtime-instance-scoped in-place audio range seam (Tracking #36339,
// recording-wave-c architecture design section 3/5).
//
// The recording extension writes and reads PCM against the Core-owned
// recordings/<id>/attachments/audio layout through a local 0600 Unix socket.
// Like the C2c transcription bridge, each authorized run gets one high-entropy
// bearer token bound to its extension id and generation; a new run rotates the
// previous grant and run exit/disable/reconcile revokes it immediately. The
// extension names only a logical recording id and sample offset: no host path
// is ever exposed, and every body is bounded and validated.
//
// This is a controlled single-domain wiring, not a generic capability.

// Bridge environment variables, kept as literals matching
// server/extensions/recording/audioport (production core must not import the
// extension module).
const (
	audioBridgeSocketEnv = "PERSONA_AUDIO_BRIDGE_SOCKET"
	audioBridgeTokenEnv  = "PERSONA_AUDIO_BRIDGE_TOKEN"
)

// Bounded frame/body/read sizes, mirroring the kb primitive limits so the
// socket rejects oversized payloads before they reach disk.
const (
	audioBridgeFrameMost = 64 << 10
	audioBridgePutMost   = 10 << 20
	audioBridgeReadMost  = 1 << 20
)

// audioRangeBackend is the Core audio-range surface the bridge calls.
// *kb.Store implements it.
type audioRangeBackend interface {
	AudioAppend(id string, from int64, pcm []byte) (kb.AudioRangeState, error)
	AudioSync(id string) (kb.AudioRangeState, error)
	AudioPutRange(id string, from int64, pcm []byte) (kb.AudioRangeState, error)
	AudioReadRange(id string, from, maxBytes int64) (kb.AudioRangeRead, error)
	AudioState(id string) (kb.AudioRangeState, error)
	AudioMarkFinal(id string) error
	AudioDelete(id string) error
}

// audioBridge is the host side of the binary audio seam.
type audioBridge struct {
	path      string
	ln        net.Listener
	srv       *http.Server
	ranges    audioRangeBackend
	logf      func(string, ...any)
	consumers bridgeConsumers

	mu       sync.Mutex
	grants   map[string]*bridgeGrant // token hash -> live grant
	seqByExt map[string]uint64       // latest run sequence per extension id
	closed   bool
}

// StartAudioBridge starts the seam on path (empty: the manager's data
// directory) backed by ranges. It is idempotent: a second call returns the
// running bridge. Composition wiring for the recording cutover arrives in a
// later Wave C PR; tests and the dual-process harness start it directly.
func (h *Manager) StartAudioBridge(path string, ranges audioRangeBackend, allowedConsumers ...string) (*audioBridge, error) {
	if h.audioBridge != nil {
		return h.audioBridge, nil
	}
	if path == "" {
		path = filepath.Join(h.cfg.dir, "audio-bridge.sock")
	}
	b, err := startAudioBridge(path, ranges, h.logf, allowedConsumers...)
	if err != nil {
		return nil, err
	}
	h.audioBridge = b
	return b, nil
}

// startAudioBridge listens and serves without a Manager; used by tests.
func startAudioBridge(path string, ranges audioRangeBackend, logf func(string, ...any), allowedConsumers ...string) (*audioBridge, error) {
	if ranges == nil {
		return nil, errors.New("audio bridge: nil range backend")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	_ = os.Remove(path)
	// osproc seals accepted connections close-on-exec so a recording run the
	// manager starts cannot inherit a bridge connection (archguard listen rule).
	ln, err := osproc.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	b := &audioBridge{
		path:      path,
		ln:        ln,
		ranges:    ranges,
		logf:      logf,
		consumers: newBridgeConsumers(allowedConsumers...),
		grants:    map[string]*bridgeGrant{},
		seqByExt:  map[string]uint64{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/audio/append", b.handleAppend)
	mux.HandleFunc("/audio/sync", b.handleSync)
	mux.HandleFunc("/audio/put-range", b.handlePutRange)
	mux.HandleFunc("/audio/read", b.handleRead)
	mux.HandleFunc("/audio/state", b.handleState)
	mux.HandleFunc("/audio/final", b.handleFinal)
	mux.HandleFunc("/audio/delete", b.handleDelete)
	b.srv = &http.Server{Handler: mux}
	go func() {
		if err := b.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && b.logf != nil {
			b.logf("audio bridge: %v", err)
		}
	}()
	return b, nil
}

// Close stops the seam and revokes every grant.
func (b *audioBridge) Close() {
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
	b.mu.Unlock()
	for _, g := range grants {
		g.revoke()
	}
	_ = b.srv.Close()
	_ = b.ln.Close()
	_ = os.Remove(b.path)
}

// issue grants a fresh token for one run of extID, rotating (revoking) the
// extension's previous generation.
func (b *audioBridge) issue(extID string) (socketPath, token string) {
	raw := randomBridgeToken()
	hash := hashToken(raw)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return b.path, ""
	}
	seq := b.seqByExt[extID] + 1
	b.seqByExt[extID] = seq
	for oldHash, g := range b.grants {
		if g.extID == extID {
			delete(b.grants, oldHash)
			g.revoke()
		}
	}
	g := &bridgeGrant{extID: extID, seq: seq, hash: hash}
	b.grants[hash] = g
	b.mu.Unlock()
	return b.path, raw
}

// revokeExtension revokes every live grant for one extension id.
func (b *audioBridge) revokeExtension(extID string) {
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
	b.mu.Unlock()
	for _, g := range dead {
		g.revoke()
	}
}

// authenticate validates a bearer token and returns its live grant.
func (b *audioBridge) authenticate(header string) (*bridgeGrant, bool) {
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

// bindAudioBridge injects the grant environment and exit revocation into an
// extension run spec. No-op when the bridge is absent or the extension id is
// not an approved consumer.
func (h *Manager) bindAudioBridge(id string, spec *host.Spec) {
	b := h.audioBridge
	if b == nil {
		return
	}
	if !b.consumers.allows(id) {
		return
	}
	prevStart := spec.StartEnv
	spec.StartEnv = func() []string {
		socketPath, token := b.issue(id)
		env := []string{audioBridgeSocketEnv + "=" + socketPath,
			audioBridgeTokenEnv + "=" + token}
		if prevStart != nil {
			env = append(env, prevStart()...)
		}
		return env
	}
	prevObserve := spec.Observe
	spec.Observe = &bridgeRunObserver{next: prevObserve, bridge: b, id: id}
}

// revokeAudioBridge is the Manager-facing no-op-safe revocation.
func (h *Manager) revokeAudioBridge(id string) {
	if h.audioBridge != nil {
		h.audioBridge.revokeExtension(id)
	}
}

// authorize authenticates the request and writes the standard 401 on failure.
func (b *audioBridge) authorize(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := b.authenticate(r.Header.Get("Authorization")); !ok {
		writeBridgeError(w, http.StatusUnauthorized, "unauthorized", "missing, invalid or revoked instance token")
		return false
	}
	return true
}

// audioRequest parses and validates the logical recording id and sample offset
// from the query string. The UUID validator rejects every path traversal
// shape (slashes, dots, encoded separators) before the id reaches the backend.
func audioRequest(r *http.Request) (id string, from int64, ok bool) {
	rawID := r.URL.Query().Get("id")
	id, valid := kb.RecordingID(rawID)
	if !valid {
		return "", 0, false
	}
	rawFrom := r.URL.Query().Get("from")
	if rawFrom == "" {
		return id, 0, true
	}
	from, err := strconv.ParseInt(rawFrom, 10, 64)
	if err != nil || from < 0 {
		return id, 0, false
	}
	return id, from, true
}

func requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method != method {
		w.Header().Set("Allow", method)
		writeBridgeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use "+method)
		return false
	}
	return true
}

// readAudioBody reads at most most+1 bytes so an oversized body is rejected
// with 413 without buffering it all.
func readAudioBody(w http.ResponseWriter, r *http.Request, most int64) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, most+1)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeBridgeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "PCM body exceeds the bounded frame size")
		} else {
			writeBridgeError(w, http.StatusBadRequest, "bad_request", "could not read request body")
		}
		return nil, false
	}
	if int64(len(body)) > most {
		writeBridgeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "PCM body exceeds the bounded frame size")
		return nil, false
	}
	return body, true
}

func writeAudioState(w http.ResponseWriter, st kb.AudioRangeState) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(st)
}

// writeAudioRangeError maps Core range sentinels to stable wire codes so the
// extension client can classify failures without matching message text.
func writeAudioRangeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, kb.ErrReadOnly):
		// A read-only archive is a stable owner condition, not a transient
		// disk fault: the extension must not retry the write.
		writeBridgeError(w, http.StatusForbidden, "kb_read_only", err.Error())
	case errors.Is(err, kb.ErrAudioRangeFinal):
		writeBridgeError(w, http.StatusConflict, "final", err.Error())
	case errors.Is(err, kb.ErrAudioRangeExpired):
		writeBridgeError(w, http.StatusConflict, "expired", err.Error())
	case errors.Is(err, kb.ErrAudioRangeDeleted):
		writeBridgeError(w, http.StatusGone, "deleted", err.Error())
	case errors.Is(err, kb.ErrNotFound):
		writeBridgeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, kb.ErrAudioRangeFrameLarge), errors.Is(err, kb.ErrAudioRangePutLarge), errors.Is(err, kb.ErrAudioRangeTooFar):
		writeBridgeError(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
	case errors.Is(err, kb.ErrAudioRangeOffset), errors.Is(err, kb.ErrAudioRangeAlignment),
		errors.Is(err, kb.ErrAudioRangeReadLimit):
		writeBridgeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	default:
		// A disk/sync failure is a persistence failure the client may retry
		// after the fault clears; never report it as a confirmation.
		writeBridgeError(w, http.StatusInternalServerError, "persistence", err.Error())
	}
}

func (b *audioBridge) handleAppend(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) || !b.authorize(w, r) {
		return
	}
	id, from, ok := audioRequest(r)
	if !ok {
		writeBridgeError(w, http.StatusBadRequest, "invalid_request", "valid recording id and non-negative from required")
		return
	}
	body, ok := readAudioBody(w, r, audioBridgeFrameMost)
	if !ok {
		return
	}
	st, err := b.ranges.AudioAppend(id, from, body)
	if err != nil {
		writeAudioRangeError(w, err)
		return
	}
	writeAudioState(w, st)
}

func (b *audioBridge) handleSync(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) || !b.authorize(w, r) {
		return
	}
	id, _, ok := audioRequest(r)
	if !ok {
		writeBridgeError(w, http.StatusBadRequest, "invalid_request", "valid recording id required")
		return
	}
	st, err := b.ranges.AudioSync(id)
	if err != nil {
		writeAudioRangeError(w, err)
		return
	}
	writeAudioState(w, st)
}

func (b *audioBridge) handlePutRange(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) || !b.authorize(w, r) {
		return
	}
	id, from, ok := audioRequest(r)
	if !ok {
		writeBridgeError(w, http.StatusBadRequest, "invalid_request", "valid recording id and non-negative from required")
		return
	}
	body, ok := readAudioBody(w, r, audioBridgePutMost)
	if !ok {
		return
	}
	st, err := b.ranges.AudioPutRange(id, from, body)
	if err != nil {
		writeAudioRangeError(w, err)
		return
	}
	writeAudioState(w, st)
}

func (b *audioBridge) handleRead(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) || !b.authorize(w, r) {
		return
	}
	id, from, ok := audioRequest(r)
	if !ok {
		writeBridgeError(w, http.StatusBadRequest, "invalid_request", "valid recording id and non-negative from required")
		return
	}
	maxBytes := int64(audioBridgeReadMost)
	if raw := r.URL.Query().Get("max_bytes"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			writeBridgeError(w, http.StatusBadRequest, "invalid_request", "max_bytes must be a positive integer")
			return
		}
		maxBytes = v
	}
	read, err := b.ranges.AudioReadRange(id, from, maxBytes)
	if err != nil {
		writeAudioRangeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Audio-From", strconv.FormatInt(read.From(), 10))
	w.Header().Set("X-Audio-Next", strconv.FormatInt(read.Next(), 10))
	w.Header().Set("X-Audio-EOF", strconv.FormatBool(read.EOF()))
	w.Header().Set("Content-Length", strconv.Itoa(len(read.PCM())))
	_, _ = w.Write(read.PCM())
}

func (b *audioBridge) handleState(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) || !b.authorize(w, r) {
		return
	}
	id, _, ok := audioRequest(r)
	if !ok {
		writeBridgeError(w, http.StatusBadRequest, "invalid_request", "valid recording id required")
		return
	}
	st, err := b.ranges.AudioState(id)
	if err != nil {
		writeAudioRangeError(w, err)
		return
	}
	writeAudioState(w, st)
}

func (b *audioBridge) handleFinal(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) || !b.authorize(w, r) {
		return
	}
	id, _, ok := audioRequest(r)
	if !ok {
		writeBridgeError(w, http.StatusBadRequest, "invalid_request", "valid recording id required")
		return
	}
	if err := b.ranges.AudioMarkFinal(id); err != nil {
		writeAudioRangeError(w, err)
		return
	}
	writeBridgeOK(w)
}

func (b *audioBridge) handleDelete(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) || !b.authorize(w, r) {
		return
	}
	id, _, ok := audioRequest(r)
	if !ok {
		writeBridgeError(w, http.StatusBadRequest, "invalid_request", "valid recording id required")
		return
	}
	if err := b.ranges.AudioDelete(id); err != nil {
		writeAudioRangeError(w, err)
		return
	}
	writeBridgeOK(w)
}

func writeBridgeOK(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}
