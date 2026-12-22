package extmgr

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Wave C2c runtime-instance-scoped transcription stream seam (Tracking #36339,
// recording-wave-c architecture design section 3/5).
//
// The recording standard extension is the single approved consumer of the
// host's long transcription stream. Rather than expose provider credentials or
// a new public SDK/RPC surface for one domain, the manager runs a local Unix
// socket and grants one high-entropy bearer token per authorized extension run
// (bound to the extension id and that run's generation). The extension speaks
// the frozen wire transcription protocol to the seam; the bridge resolves the
// owner's current choice and its pinned installation, verifies the pin, and
// proxies to the existing Manager.TranscriptionInfo / TranscriptionDial over the
// provider's own socket. The extension never names a provider and never sees an
// upstream key.
//
// This is a controlled single-domain wiring, not a generic capability: a second
// independent production consumer is required before it becomes a public
// contract (docs/extensions/extensions.md).

// Bridge environment variables, kept as literals matching
// server/extensions/recording/transcribeport (production core must not import
// the extension module).
const (
	transcriptionBridgeSocketEnv = "PERSONA_TRANSCRIPTION_BRIDGE_SOCKET"
	transcriptionBridgeTokenEnv  = "PERSONA_TRANSCRIPTION_BRIDGE_TOKEN"
)

// Limits. The frame read limit mirrors transcriptionReadMost. The per-frame
// write timeout bounds a stalled downstream consumer: coder applies the context
// deadline to the write and closes the connection when it fires, so a slow
// reader cannot pile unbounded memory onto the host.
const (
	transcriptionBridgeReadMost      = 1 << 20
	transcriptionBridgeHandshakeWait = 10 * time.Second
	transcriptionBridgeFrameWait     = 10 * time.Second
)

// ErrBridgeTargetUnavailable says the owner's transcription choice cannot be
// resolved (no assistant / no answer). The seam fails closed.
var ErrBridgeTargetUnavailable = errors.New("transcription bridge: no transcription target configured")

// ErrBridgeInstallMismatch says the chosen contribution is not the installation
// the owner's choice is pinned to.
var ErrBridgeInstallMismatch = errors.New("transcription bridge: chosen transcription installation does not match the pinned one")

// transcriptionBridge is the host side of the seam. Its HTTP server listens on a
// 0600 Unix socket; every request presents a live per-run token.
type transcriptionBridge struct {
	h         *Manager
	path      string
	ln        net.Listener
	srv       *http.Server
	consumers bridgeConsumers

	// frameWriteWait bounds one downstream frame; tests shorten it to force the
	// slow-consumer disconnect deterministically.
	frameWriteWait time.Duration

	mu       sync.Mutex
	grants   map[string]*bridgeGrant // token hash -> live grant
	seqByExt map[string]uint64       // latest run sequence per extension id
	active   int                     // live proxy sessions
	change   chan struct{}           // closed and replaced on every active change
	closed   bool
}

// bridgeConsumers is the set of extension ids a local bridge may serve. The
// composition root supplies it at construction; an empty set denies everyone.
type bridgeConsumers map[string]struct{}

func newBridgeConsumers(allowed ...string) bridgeConsumers {
	consumers := make(bridgeConsumers, len(allowed))
	for _, id := range allowed {
		if id = strings.TrimSpace(id); id != "" {
			consumers[id] = struct{}{}
		}
	}
	return consumers
}

func (c bridgeConsumers) allows(extID string) bool {
	_, ok := c[extID]
	return ok
}

// bridgeGrant is one authorized run instance. Revoking it closes every session
// that run opened.
type bridgeGrant struct {
	extID string
	seq   uint64
	hash  string

	mu       sync.Mutex
	revoked  bool
	sessions map[*bridgeSession]struct{}
}

// add registers a live session. It returns false when the grant was revoked
// before registration, closing the revocation window between authentication
// and publication; the caller must tear the fresh session down in that case.
func (g *bridgeGrant) add(s *bridgeSession) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.revoked {
		return false
	}
	if g.sessions == nil {
		g.sessions = map[*bridgeSession]struct{}{}
	}
	g.sessions[s] = struct{}{}
	return true
}

func (g *bridgeGrant) remove(s *bridgeSession) {
	g.mu.Lock()
	delete(g.sessions, s)
	g.mu.Unlock()
}

// revoke marks the grant dead and closes all its streams. It is safe to call
// repeatedly and concurrently.
func (g *bridgeGrant) revoke() {
	g.mu.Lock()
	if g.revoked {
		g.mu.Unlock()
		return
	}
	g.revoked = true
	sessions := make([]*bridgeSession, 0, len(g.sessions))
	for s := range g.sessions {
		sessions = append(sessions, s)
	}
	g.mu.Unlock()
	for _, s := range sessions {
		s.fail()
	}
}

func (g *bridgeGrant) isRevoked() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.revoked
}

// StartTranscriptionBridge starts the seam on path (empty: the manager's data
// directory). It is idempotent: a second call returns the running bridge. The
// composition root assembles it for the controlled wiring; the production
// recording cutover (later Wave C PRs) is what makes the extension use it.
func (h *Manager) StartTranscriptionBridge(path string, allowedConsumers ...string) (*transcriptionBridge, error) {
	if h.transcriptionBridge != nil {
		return h.transcriptionBridge, nil
	}
	if path == "" {
		path = filepath.Join(h.cfg.dir, "transcription-bridge.sock")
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
	b := &transcriptionBridge{
		h:              h,
		path:           path,
		ln:             ln,
		consumers:      newBridgeConsumers(allowedConsumers...),
		frameWriteWait: transcriptionBridgeFrameWait,
		grants:         map[string]*bridgeGrant{},
		seqByExt:       map[string]uint64{},
		change:         make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/transcription/info", b.handleInfo)
	mux.HandleFunc("/transcription/ws", b.handleWS)
	b.srv = &http.Server{Handler: mux}
	go func() {
		if err := b.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			h.logf("transcription bridge: %v", err)
		}
	}()
	h.transcriptionBridge = b
	return b, nil
}

// Close stops the seam and revokes every grant and in-flight session.
func (b *transcriptionBridge) Close() {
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
// extension's previous generation. It returns the socket path and the raw
// token to inject into the child environment.
func (b *transcriptionBridge) issue(extID string) (socketPath, token string) {
	raw := randomBridgeToken()
	hash := hashToken(raw)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return b.path, ""
	}
	seq := b.seqByExt[extID] + 1
	b.seqByExt[extID] = seq
	// A new run replaces the prior generation: its token and streams die now.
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

// revokeExtension revokes every live grant for one extension id (process exit,
// stop, disable, upgrade or uninstall).
func (b *transcriptionBridge) revokeExtension(extID string) {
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
func (b *transcriptionBridge) authenticate(header string) (*bridgeGrant, bool) {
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

// bindTranscriptionBridge injects the grant environment and exit revocation
// into an extension run spec. No-op when the bridge is absent or the extension
// id is not an approved consumer.
func (h *Manager) bindTranscriptionBridge(id string, spec *host.Spec) {
	b := h.transcriptionBridge
	if b == nil {
		return
	}
	if !b.consumers.allows(id) {
		return
	}
	prevStart := spec.StartEnv
	spec.StartEnv = func() []string {
		socketPath, token := b.issue(id)
		env := []string{transcriptionBridgeSocketEnv + "=" + socketPath,
			transcriptionBridgeTokenEnv + "=" + token}
		if prevStart != nil {
			env = append(env, prevStart()...)
		}
		return env
	}
	prevObserve := spec.Observe
	spec.Observe = &bridgeRunObserver{next: prevObserve, bridge: b, id: id}
}

// revokeTranscriptionBridge is the Manager-facing no-op-safe revocation.
func (h *Manager) revokeTranscriptionBridge(id string) {
	if h.transcriptionBridge != nil {
		h.transcriptionBridge.revokeExtension(id)
	}
}

// bridgeRevoker is the per-run grant revocation both the transcription and
// audio bridges implement.
type bridgeRevoker interface {
	revokeExtension(extID string)
}

// bridgeRunObserver revokes the run's grant when its process ends (crash, idle
// stop or restart). Explicit stop/disable is covered by the manager's reconcile
// path calling revokeTranscriptionBridge directly. It implements host.Observer
// explicitly so a nil next observer can never be promoted to a nil-method call.
type bridgeRunObserver struct {
	next   host.Observer
	bridge bridgeRevoker
	id     string
}

func (o *bridgeRunObserver) Run(event, detail string) {
	if event == host.RunExit || event == host.RunStop {
		o.bridge.revokeExtension(o.id)
	}
	if o.next != nil {
		o.next.Run(event, detail)
	}
}

func (o *bridgeRunObserver) Call(method string, took time.Duration, code string) {
	if o.next != nil {
		o.next.Call(method, took, code)
	}
}

func (o *bridgeRunObserver) Log(source, line string) {
	if o.next != nil {
		o.next.Log(source, line)
	}
}

// resolveTarget returns the owner's chosen ref and its pinned install. The
// injected resolver is the production seam to the assistant, which supplies the
// installation identity the owner's choice is stored against. When it is absent
// the bus wire choice carries only the ref, never the persisted pin; resolving
// that pin from the live registry would self-stamp the current installation
// identity and let an uninstall/reinstall of the same id inherit the owner's
// choice without re-selection, violating install isolation (extmgr AGENTS.md).
// A non-empty external ref therefore fails closed and must arrive through the
// authoritative injected target. The empty ref is the built-in/device-default
// choice and stays unpinned.
func (b *transcriptionBridge) resolveTarget(ctx context.Context) (ref, pinnedInstall string, err error) {
	if b.h.opts.TranscriptionBridgeTarget != nil {
		return b.h.opts.TranscriptionBridgeTarget(ctx)
	}
	choice, ok := b.h.meetingChoice(ctx)
	if !ok {
		return "", "", ErrBridgeTargetUnavailable
	}
	if choice.Extension == "" {
		return "", "", nil
	}
	return "", "", fmt.Errorf("%w: external transcription extension %q must be resolved with its persisted installation pin via the authoritative target", ErrBridgeTargetUnavailable, choice.Extension)
}

// checkInstall enforces the pinned installation identity. An empty pin means
// the unpinned (built-in/device-default) choice, accepted as-is; a non-empty
// pin must equal the manager's current installation identity.
func (b *transcriptionBridge) checkInstall(ref, pinned string) error {
	if pinned == "" {
		return nil
	}
	if got := b.h.TranscriptionInstall(ref); got != pinned {
		return fmt.Errorf("%w: ref=%q pinned=%q current=%q", ErrBridgeInstallMismatch, ref, pinned, got)
	}
	return nil
}

func (b *transcriptionBridge) handleInfo(w http.ResponseWriter, r *http.Request) {
	if _, ok := b.authenticate(r.Header.Get("Authorization")); !ok {
		writeBridgeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid instance token")
		return
	}
	ref, pinned, err := b.resolveTarget(r.Context())
	if err != nil {
		writeBridgeError(w, http.StatusServiceUnavailable, "target_unavailable", err.Error())
		return
	}
	if err := b.checkInstall(ref, pinned); err != nil {
		writeBridgeError(w, http.StatusConflict, "install_mismatch", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), transcriptionBridgeHandshakeWait)
	defer cancel()
	info, err := b.h.TranscriptionInfo(ctx, ref)
	if err != nil {
		writeBridgeError(w, http.StatusServiceUnavailable, "transcription_unavailable", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(info)
}

func (b *transcriptionBridge) handleWS(w http.ResponseWriter, r *http.Request) {
	g, ok := b.authenticate(r.Header.Get("Authorization"))
	if !ok {
		writeBridgeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid instance token")
		return
	}
	ref, pinned, err := b.resolveTarget(r.Context())
	if err != nil {
		writeBridgeError(w, http.StatusServiceUnavailable, "target_unavailable", err.Error())
		return
	}
	if err := b.checkInstall(ref, pinned); err != nil {
		writeBridgeError(w, http.StatusConflict, "install_mismatch", err.Error())
		return
	}

	// Dial the provider before upgrading the client, so a refused/disabled
	// provider is an explicit HTTP error the extension handles rather than a
	// post-upgrade close.
	dialCtx, dialCancel := context.WithTimeout(r.Context(), transcriptionBridgeHandshakeWait)
	up, doneUp, err := b.h.TranscriptionDial(dialCtx, ref)
	dialCancel()
	if err != nil {
		writeBridgeError(w, http.StatusServiceUnavailable, "transcription_unavailable", err.Error())
		return
	}

	down, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		// The client upgrade failed, but the upstream job is already dialed: close
		// it immediately so the provider does not hold the transcription session
		// open until its own timeout, then release the dial accounting.
		_ = up.CloseNow()
		doneUp()
		return
	}
	down.SetReadLimit(transcriptionBridgeReadMost)
	up.SetReadLimit(transcriptionBridgeReadMost)

	// Create the cancellable context before publishing the session to its
	// grant: revocation may run the instant the session is registered and must
	// never race the assignment of cancel.
	sessCtx, sessCancel := context.WithCancel(r.Context())
	sess := &bridgeSession{
		bridge: b, grant: g, down: down, up: up, doneUp: doneUp,
		cancel: sessCancel,
	}
	// Revocation can land between authenticate and add. add reports it
	// atomically; tear the fresh session down and release the upstream dial
	// without ever counting it as active or running its pumps.
	if !g.add(sess) {
		sess.fail()
		doneUp()
		return
	}
	b.addActive()
	sess.run(sessCtx)
}

// bridgeSession proxies one extension stream to one upstream job.
type bridgeSession struct {
	bridge *transcriptionBridge
	grant  *bridgeGrant
	down   *websocket.Conn
	up     *websocket.Conn
	doneUp func()

	cancel context.CancelFunc
	once   sync.Once
}

func (b *transcriptionBridge) addActive() {
	b.mu.Lock()
	b.active++
	b.broadcastLocked()
	b.mu.Unlock()
}

func (b *transcriptionBridge) removeActive() {
	b.mu.Lock()
	b.active--
	b.broadcastLocked()
	b.mu.Unlock()
}

// broadcastLocked wakes waitActive; the caller holds b.mu.
func (b *transcriptionBridge) broadcastLocked() {
	close(b.change)
	b.change = make(chan struct{})
}

// waitActive blocks until the live session count equals want or ctx ends. It is
// event-driven (broadcast on every change), so tests need no fixed sleeps.
func (b *transcriptionBridge) waitActive(ctx context.Context, want int) error {
	for {
		b.mu.Lock()
		cur := b.active
		ch := b.change
		b.mu.Unlock()
		if cur == want {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// run pumps both directions until one side ends. The session's cancellable
// context and cancel func are created before publication (see handleWS).
func (s *bridgeSession) run(ctx context.Context) {
	defer s.finish()

	var wg sync.WaitGroup
	wg.Add(2)
	// Extension -> provider: audio and control frames.
	go func() {
		defer wg.Done()
		for {
			typ, data, err := s.down.Read(ctx)
			if err != nil {
				s.fail()
				return
			}
			if err := s.up.Write(ctx, typ, data); err != nil {
				s.fail()
				return
			}
		}
	}()
	// Provider -> extension: results. Each write has a bounded timeout; a
	// stalled reader makes coder close the downstream connection, ending the
	// session and reclaiming the upstream job. The bridge never buffers more
	// than the one frame in flight here, so memory stays bounded.
	go func() {
		defer wg.Done()
		for {
			typ, data, err := s.up.Read(ctx)
			if err != nil {
				s.fail()
				return
			}
			wctx, wc := context.WithTimeout(ctx, s.bridge.frameWriteWait)
			err = s.down.Write(wctx, typ, data)
			wc()
			if err != nil {
				s.fail()
				return
			}
		}
	}()
	wg.Wait()
}

// fail requests teardown once: cancel work and force-close both sockets.
func (s *bridgeSession) fail() {
	s.once.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		_ = s.down.CloseNow()
		_ = s.up.CloseNow()
	})
}

// finish runs after both pumps exit and releases the upstream request exactly
// once, then removes the session from its grant and the active count.
func (s *bridgeSession) finish() {
	s.fail()
	if s.doneUp != nil {
		s.doneUp()
	}
	if s.grant != nil {
		s.grant.remove(s)
	}
	s.bridge.removeActive()
}

func writeBridgeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": msg})
}

func randomBridgeToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return randomHex(32)
	}
	return hex.EncodeToString(b[:])
}
