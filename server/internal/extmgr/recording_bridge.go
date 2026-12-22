package extmgr

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/kb"
)

// The recording-specific document and meeting semantics live in assistant/meetingbook. These interfaces contain only
// generic host capabilities so the Manager remains a process and transport owner rather than a recording-business
// implementation.
type captureHostProvider interface {
	HostAudioStore() (any, error)
	HostSessionPort() any
	HostTranscriptionTarget(ctx context.Context) (ref, pinnedInstall string, err error)
}

type capturePrivateRouteProvider interface {
	HostSessionHandler() (prefix string, handler http.Handler)
}

// startRecordingBridges starts the production host seams before any extension process can receive their environment.
// A missing provider (notably a build without the recording module) keeps the historical behavior. Individual listen
// failures are logged and leave the other Manager functionality untouched; no recording traffic is enabled here.
func (h *Manager) startRecordingBridges() {
	if h == nil || h.opts.RecordingCapture == nil {
		return
	}
	provider, ok := h.opts.RecordingCapture().(captureHostProvider)
	if !ok || provider == nil {
		return
	}
	if h.opts.TranscriptionBridgeTarget == nil {
		h.opts.TranscriptionBridgeTarget = provider.HostTranscriptionTarget
	}
	if _, err := h.StartTranscriptionBridge("", recordingExtensionID); err != nil {
		h.logf("recording transcription bridge: %v", err)
	}
	if _, err := h.StartAudioBridge("", &recordingAudioDispatcher{provider: provider}, recordingExtensionID); err != nil {
		h.logf("recording audio bridge: %v", err)
	}
	rawSession := provider.HostSessionPort()
	port, ok := rawSession.(sessionBridgeBackend)
	if !ok {
		h.logf("recording session bridge: Assistant returned no compatible session port")
		return
	}
	session, err := h.StartSessionBridge("", port, recordingExtensionID)
	if err != nil {
		h.logf("recording session bridge: %v", err)
		return
	}
	if routes, ok := provider.(capturePrivateRouteProvider); ok {
		prefix, handler := routes.HostSessionHandler()
		session.mountAuthenticated(prefix, handler)
	}
}

func (h *Manager) closeAudioBridge() {
	if h.audioBridge != nil {
		h.audioBridge.Close()
		h.audioBridge = nil
	}
}

func (h *Manager) closeTranscriptionBridge() {
	if h.transcriptionBridge != nil {
		h.transcriptionBridge.Close()
		h.transcriptionBridge = nil
	}
}

const recordingCaptureTokenEnv = "PERSONA_RECORDING_CAPTURE_TOKEN"

type trustedRecordingProxyContext struct{}

func withTrustedRecordingProxy(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), trustedRecordingProxyContext{}, true))
}

func trustedRecordingProxyRequest(r *http.Request) bool {
	trusted, _ := r.Context().Value(trustedRecordingProxyContext{}).(bool)
	return trusted
}

// bindRecordingCaptureToken mints a fresh credential each time the child environment is assembled. Only the recording
// extension receives it, and hp retains only the current run's value for the trusted declared-API proxy.
func (h *Manager) bindRecordingCaptureToken(hp *hubExtension, id string, spec *host.Spec) {
	if hp == nil || spec == nil || id != recordingExtensionID {
		return
	}
	previous := spec.StartEnv
	spec.StartEnv = func() []string {
		env := []string{}
		if previous != nil {
			env = append(env, previous()...)
		}
		token := randomBridgeToken()
		hp.recordingCaptureToken.Store(&token)
		return append(env, recordingCaptureTokenEnv+"="+token)
	}
}

// mountAuthenticated adds a private handler to the existing session listener. Every request must present the same
// per-run bearer grant as the built-in session endpoints before it reaches the Assistant-owned route table.
func (b *sessionBridge) mountAuthenticated(prefix string, handler http.Handler) {
	if b == nil || b.mux == nil || prefix == "" || handler == nil {
		return
	}
	b.mux.Handle(prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := b.authorize(w, r); !ok {
			return
		}
		handler.ServeHTTP(w, r)
	}))
}

// recordingAudioDispatcher resolves the current PCM store for each operation instead of retaining the engine that
// happened to be open when the Manager started.
type recordingAudioDispatcher struct {
	provider interface {
		HostAudioStore() (any, error)
	}
}

func (d *recordingAudioDispatcher) backend() (audioRangeBackend, error) {
	raw, err := d.provider.HostAudioStore()
	if err != nil {
		return nil, err
	}
	backend, ok := raw.(audioRangeBackend)
	if !ok || backend == nil {
		return nil, errors.New("current knowledge base does not provide the audio range backend")
	}
	return backend, nil
}

func (d *recordingAudioDispatcher) AudioAppend(id string, from int64, pcm []byte) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioAppend(id, from, pcm)
}

func (d *recordingAudioDispatcher) AudioSync(id string) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioSync(id)
}

func (d *recordingAudioDispatcher) AudioPutRange(id string, from int64, pcm []byte) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioPutRange(id, from, pcm)
}

func (d *recordingAudioDispatcher) AudioReadRange(id string, from, maxBytes int64) (kb.AudioRangeRead, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeRead{}, err
	}
	return backend.AudioReadRange(id, from, maxBytes)
}

func (d *recordingAudioDispatcher) AudioState(id string) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioState(id)
}

func (d *recordingAudioDispatcher) AudioMarkFinal(id string) error {
	backend, err := d.backend()
	if err != nil {
		return err
	}
	return backend.AudioMarkFinal(id)
}

func (d *recordingAudioDispatcher) AudioDelete(id string) error {
	backend, err := d.backend()
	if err != nil {
		return err
	}
	return backend.AudioDelete(id)
}
