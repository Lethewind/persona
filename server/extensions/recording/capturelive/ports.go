package capturelive

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona/server/extensions/recording/audioport"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/transcribeport"
)

// AudioState is the neutral coverage snapshot the audio port returns. It is
// the package-local mirror of audioport.State so test fakes need no host seam.
type audioState struct {
	spans       [][2]int64
	gaps        [][2]int64
	confirmedTo int64
	final       bool
}

// AudioRange is one contiguous PCM16 read window.
type audioRange struct {
	pcm  []byte
	from int64
	next int64
	eof  bool
}

// AudioStore is the narrow PCM range seam. *audioport.Client satisfies it
// through newAudioStore; tests inject in-memory fakes.
type AudioStore interface {
	Append(ctx context.Context, id string, from int64, pcm []byte) (audioState, error)
	Sync(ctx context.Context, id string) (audioState, error)
	ReadRange(ctx context.Context, id string, from, maxBytes int64) (audioRange, error)
	State(ctx context.Context, id string) (audioState, error)
	MarkFinal(ctx context.Context, id string) error
}

// DocWriter is the document persistence seam. *docwriter.Service satisfies it
// directly; tests inject fakes.
type DocWriter interface {
	PutRecording(ctx context.Context, req docwriter.PutRecordingRequest) (*docwriter.WriteOutcome, error)
	AddArtifact(ctx context.Context, id string, in docwriter.ArtifactInput) (*docwriter.ArtifactOutcome, error)
}

// TranscriptionSession is one duplex transcription job. *transcribeport.Session
// satisfies it.
type TranscriptionSession interface {
	Send(ctx context.Context, frame wire.TranscriptionFrame) error
	SendAudio(ctx context.Context, pcm []byte) error
	Read(ctx context.Context) (wire.TranscriptionFrame, error)
	Close() error
}

// Transcriber opens live or replay transcription sessions.
type Transcriber interface {
	Dial(ctx context.Context) (TranscriptionSession, error)
}

// CaptionAskHandler answers POST .../ask-from-captions. It returns the raw
// LiveAsk JSON document (the host adapter marshals its recordingwire.LiveAsk),
// which keeps the handler seam usable from Core wiring without an exported
// wire record in this library package.
type CaptionAskHandler func(ctx context.Context, id, askID string, at float64) (json.RawMessage, error)

// OwnerAskedHandler persists POST .../owner-asked.
type OwnerAskedHandler func(ctx context.Context, id string, at time.Time) error

// LiveEventSink observes server→feed events for tests and optional projection.
type LiveEventSink func(recordingID string, ev feedEvent)

// Option configures a Service.
type Option func(*config)

type config struct {
	token           string
	audio           AudioStore
	docs            DocWriter
	transcriber     Transcriber
	captionAsk      CaptionAskHandler
	ownerAsked      OwnerAskedHandler
	eventSink       LiveEventSink
	maxRequestBytes int64
}

// WithToken sets the per-instance bearer token. A high-entropy token is
// generated when this is absent; Service.Token exposes it for wiring.
func WithToken(token string) Option {
	return func(c *config) { c.token = token }
}

// WithAudioStore injects the PCM range seam.
func WithAudioStore(store AudioStore) Option {
	return func(c *config) { c.audio = store }
}

// WithAudioClient adapts the real audioport client to the narrow AudioStore
// seam. C5c uses this instead of depending on host internals.
func WithAudioClient(client *audioport.Client) Option {
	return func(c *config) {
		if client != nil {
			c.audio = newAudioStore(client)
		}
	}
}

// WithDocWriter injects the document writer.
func WithDocWriter(w DocWriter) Option {
	return func(c *config) { c.docs = w }
}

// WithTranscriber injects the transcription seam.
func WithTranscriber(t Transcriber) Option {
	return func(c *config) { c.transcriber = t }
}

// WithTranscriptionClient adapts the real transcribeport client to the narrow
// Transcriber seam.
func WithTranscriptionClient(client *transcribeport.Client) Option {
	return func(c *config) {
		if client != nil {
			c.transcriber = newTranscriber(client)
		}
	}
}

// WithCaptionAskHandler enables the optional ask-from-captions capability.
func WithCaptionAskHandler(h CaptionAskHandler) Option {
	return func(c *config) { c.captionAsk = h }
}

// WithOwnerAskedHandler enables the optional owner-asked capability.
func WithOwnerAskedHandler(h OwnerAskedHandler) Option {
	return func(c *config) { c.ownerAsked = h }
}

// WithLiveEventSink subscribes to every outgoing feed event.
func WithLiveEventSink(sink LiveEventSink) Option {
	return func(c *config) { c.eventSink = sink }
}

// WithMaxRequestBytes overrides the request body cap (tests).
func WithMaxRequestBytes(n int64) Option {
	return func(c *config) { c.maxRequestBytes = n }
}

// newAudioStore adapts the real audioport client to the narrow port.
func newAudioStore(client *audioport.Client) AudioStore {
	return &audioStoreAdapter{client: client}
}

type audioStoreAdapter struct {
	client *audioport.Client
}

func (a *audioStoreAdapter) Append(ctx context.Context, id string, from int64, pcm []byte) (audioState, error) {
	st, err := a.client.Append(ctx, id, from, pcm)
	if err != nil {
		return audioState{}, mapAudioError(err)
	}
	return toAudioState(st), nil
}

func (a *audioStoreAdapter) Sync(ctx context.Context, id string) (audioState, error) {
	st, err := a.client.Sync(ctx, id)
	if err != nil {
		return audioState{}, mapAudioError(err)
	}
	return toAudioState(st), nil
}

func (a *audioStoreAdapter) ReadRange(ctx context.Context, id string, from, maxBytes int64) (audioRange, error) {
	r, err := a.client.ReadRange(ctx, id, from, maxBytes)
	if err != nil {
		return audioRange{}, mapAudioError(err)
	}
	return audioRange{pcm: r.PCM(), from: r.From(), next: r.Next(), eof: r.EOF()}, nil
}

func (a *audioStoreAdapter) State(ctx context.Context, id string) (audioState, error) {
	st, err := a.client.State(ctx, id)
	if err != nil {
		return audioState{}, mapAudioError(err)
	}
	return toAudioState(st), nil
}

func (a *audioStoreAdapter) MarkFinal(ctx context.Context, id string) error {
	return mapAudioError(a.client.MarkFinal(ctx, id))
}

func toAudioState(st audioport.State) audioState {
	return audioState{spans: st.Spans(), gaps: st.Gaps(), confirmedTo: st.ConfirmedTo(), final: st.Final()}
}

// mapAudioError converts the audioport classified error into the capturelive
// wire classification. A nil error stays nil.
func mapAudioError(err error) error {
	if err == nil {
		return nil
	}
	ae := audioport.AsError(err)
	if ae == nil {
		return wrapWireError(502, codeUnavailable, err.Error(), err)
	}
	switch {
	case ae.Unauthorized():
		return newWireError(401, codeUnauthorized, "audio seam rejected the token")
	case ae.ReadOnly():
		return newWireError(403, codeReadOnly, "audio store is read-only")
	case ae.Final():
		return newWireError(409, codeFinal, "audio is final")
	case ae.Expired():
		return newWireError(409, codeExpired, "audio transcript expired")
	case ae.Deleted():
		return newWireError(410, codeDeleted, "recording deleted")
	case ae.Code() == codeNotFound || ae.Status() == 404:
		return newWireError(404, codeNotFound, "recording not found")
	case ae.Code() == codeAudioFull || ae.Status() == 413:
		return newWireError(413, codeAudioFull, "audio capacity reached")
	case ae.Code() == codeBadAudio || ae.Status() == 400:
		return newWireError(400, codeBadAudio, "bad audio")
	case ae.Persistence():
		return wrapWireError(500, codeUnavailable, "audio persistence failed", err)
	default:
		return wrapWireError(502, codeUnavailable, err.Error(), err)
	}
}

// newTranscriber adapts the real transcribeport client to the narrow port.
func newTranscriber(client *transcribeport.Client) Transcriber {
	return &transcriberAdapter{client: client}
}

type transcriberAdapter struct {
	client *transcribeport.Client
}

func (a *transcriberAdapter) Dial(ctx context.Context) (TranscriptionSession, error) {
	s, err := a.client.Dial(ctx)
	if err != nil {
		return nil, err
	}
	return s, nil
}
