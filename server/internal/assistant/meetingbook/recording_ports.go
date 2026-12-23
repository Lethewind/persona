package meetingbook

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/transcribejob"
)

// Knowledge resolves the engine current for one request (assistant/knowledge.Component).
type Knowledge interface {
	Get(ctx context.Context) (*kb.Engine, error)
}

// Transcriptions reports the authoritative installation identity of a transcription contribution.
type Transcriptions interface {
	TranscriptionInstall(ref string) string
}

// Ports is the optional provider carried by the legacy Capture value. Its dependencies are the Assistant's existing
// singletons; every KB resolution is deferred until a bridge call.
type Ports struct {
	knowledge      Knowledge
	runCtx         func() context.Context
	sessions       func() *meetingsessionapp.Service
	roomTools      func() []string
	target         func(ctx context.Context) (ref, choice string, err error)
	transcribers   Transcriptions
	audioAdmission func() (release func(), ok bool)
	// c5c2 is the optional *assistant.Service adapter for the seven private host methods. It is kept as any so the
	// base Ports constructor used by older embedders does not gain a dependency on the root package.
	c5c2 any
	// roomTurns holds only the current processes' exact-turn read evidence and validated tool sources. It is never
	// persisted: a Manager or bridge restart fails closed instead of guessing which room turn produced an answer.
	roomTurns roomTurnEvidenceStore
}

// newRecordingPorts binds the bridge to the Assistant's existing lazy accessors.
func newRecordingPorts(knowledge Knowledge, runCtx func() context.Context, sessions func() *meetingsessionapp.Service,
	roomTools func() []string, target func(context.Context) (string, string, error), transcribers Transcriptions,
	audioAdmission ...func() (func(), bool)) *Ports {
	p := &Ports{knowledge: knowledge, runCtx: runCtx, sessions: sessions, roomTools: roomTools, target: target, transcribers: transcribers}
	if len(audioAdmission) > 0 {
		p.audioAdmission = audioAdmission[0]
	}
	return p
}

// WithC5c2Assistant attaches the production Assistant adapter for the private model/session/todo/policy/delivery
// ports. It returns p for chaining.
func (p *Ports) WithC5c2Assistant(a any) *Ports {
	p.c5c2 = a
	return p
}

// EnterAudioStream applies the Manager's existing writer-lease gate before a candidate audio WebSocket is proxied.
func (p *Ports) EnterAudioStream() (func(), bool) {
	if p.audioAdmission == nil {
		return func() {}, true
	}
	return p.audioAdmission()
}

// RecordingKBDocStore resolves the current engine for every bridge request, so a changed KB directory cannot pin
// the transport to an old engine.
func (p *Ports) RecordingKBDocStore(ctx context.Context) (recordingwire.KBDocStore, error) {
	e, err := p.knowledge.Get(ctx)
	if err != nil {
		return nil, err
	}
	return kbdocadapt.New(e), nil
}

// RecordingCore resolves the current engine's narrow recording-file and day-audio port.
func (p *Ports) RecordingCore(ctx context.Context) (any, error) {
	e, err := p.knowledge.Get(ctx)
	if err != nil {
		return nil, err
	}
	return e.RecordingCore(), nil
}

// HostSessionHandler returns the narrow document and day-audio routes mounted behind the Manager's session-bridge
// authentication. The route table and recording semantics stay in the Assistant meeting package, not extmgr.
func (p *Ports) HostSessionHandler() (string, http.Handler) {
	return RecordingSessionPrefix, NewSessionHandler(p.RecordingKBDocStore, p.RecordingCore)
}

// HostAudioStore resolves the current PCM store. The inherited audio methods carry no context, so this uses the
// Assistant's run context rather than retaining an engine at Manager startup.
func (p *Ports) HostAudioStore() (any, error) {
	ctx := context.Background()
	if p.runCtx != nil {
		ctx = p.runCtx()
	}
	e, err := p.knowledge.Get(ctx)
	if err != nil {
		return nil, err
	}
	if e.Store == nil {
		return nil, errors.New("knowledge base has no audio store")
	}
	return e.Store, nil
}

// HostSessionPort binds the bridge to the one resident meeting-session Service, never a second book.
func (p *Ports) HostSessionPort() any {
	return meetingsessionapp.NewPortAdapter(p.sessions(), p.roomTools)
}

// HostTranscriptionTarget returns the selected contribution and its current installation identity. The
// legacy choice string also contains the reference and must never be used as the installation pin.
func (p *Ports) HostTranscriptionTarget(ctx context.Context) (ref, pinnedInstall string, err error) {
	ref, _, err = p.target(ctx)
	if err != nil || ref == "" {
		return ref, "", err
	}
	if p.transcribers == nil {
		return ref, "", transcribejob.ErrNoTranscribers
	}
	pinnedInstall = p.transcribers.TranscriptionInstall(ref)
	if pinnedInstall == "" {
		return ref, "", errors.New("the selected transcription installation is not available")
	}
	return ref, pinnedInstall, nil
}

type captureWithPorts struct {
	recordinghost.Capture
	*Ports
}

type captureAsk struct {
	*captureWithPorts
	asker captureCaptionAsker
}

func (c *captureAsk) AskFromCaptions(ctx context.Context, id, askID string, at float64) (recordingwire.LiveAsk, error) {
	return c.asker.AskFromCaptions(ctx, id, askID, at)
}

type captureMark struct {
	*captureWithPorts
	marker captureOwnerMarker
}

func (c *captureMark) MarkCaptureOwnerAsked(ctx context.Context, id string, at time.Time) error {
	return c.marker.MarkCaptureOwnerAsked(ctx, id, at)
}

type captureAskMark struct {
	*captureWithPorts
	asker  captureCaptionAsker
	marker captureOwnerMarker
}

func (c *captureAskMark) AskFromCaptions(ctx context.Context, id, askID string, at float64) (recordingwire.LiveAsk, error) {
	return c.asker.AskFromCaptions(ctx, id, askID, at)
}

func (c *captureAskMark) MarkCaptureOwnerAsked(ctx context.Context, id string, at time.Time) error {
	return c.marker.MarkCaptureOwnerAsked(ctx, id, at)
}

// wrapRecordingCapture adds bridge providers without hiding optional Lark capabilities. A capability is exposed only when inner
// implements it, preserving ProjectCapture's truthful method set.
func wrapRecordingCapture(inner recordinghost.Capture, ports *Ports) recordinghost.Capture {
	if inner == nil {
		return nil
	}
	base := &captureWithPorts{Capture: inner, Ports: ports}
	asker, asks := inner.(captureCaptionAsker)
	marker, marks := inner.(captureOwnerMarker)
	switch {
	case asks && marks:
		return &captureAskMark{captureWithPorts: base, asker: asker, marker: marker}
	case asks:
		return &captureAsk{captureWithPorts: base, asker: asker}
	case marks:
		return &captureMark{captureWithPorts: base, marker: marker}
	default:
		return base
	}
}
