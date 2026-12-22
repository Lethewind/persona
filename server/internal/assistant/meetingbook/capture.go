package meetingbook

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// ProjectCapture wraps a recordinghost.Capture with a one-way projection of its successful lifecycle events into the
// resident meetingsession read model. The embedded interface passes every other method through unchanged, so the
// capture call shape (including the Lark meeting bot and extmgr host) is untouched. Projection is best-effort and
// in-memory only: it runs after the underlying call succeeds, never blocks on IO and never changes the returned
// value or error.
//
// The production capture also carries two optional capabilities the Lark bot asserts (AskFromCaptions and
// MarkCaptureOwnerAsked). A plain embed of the base interface would hide them, so the returned decorator implements
// them only when inner does; see the capability wrappers below.
func ProjectCapture(inner recordinghost.Capture, sessionFn func() *meetingsessionapp.Service) recordinghost.Capture {
	if inner == nil {
		// Keep the no-recording-module contract: a nil capture stays a nil interface.
		return nil
	}
	if sessionFn == nil {
		return inner
	}
	p := &captureProjector{Capture: inner, sessions: sessionFn}
	asker, asks := inner.(captureCaptionAsker)
	marker, marks := inner.(captureOwnerMarker)
	switch {
	case asks && marks:
		return &captureProjectorAskMark{captureProjector: p, captureCaptionAsker: asker, captureOwnerMarker: marker}
	case asks:
		return &captureProjectorAsk{captureProjector: p, captureCaptionAsker: asker}
	case marks:
		return &captureProjectorMark{captureProjector: p, captureOwnerMarker: marker}
	default:
		return p
	}
}

// ProjectCaptureWithBridge composes lifecycle projection with the current-knowledge and resident-session providers
// used by the Manager's recording transports.
func ProjectCaptureWithBridge(inner recordinghost.Capture, sessions func() *meetingsessionapp.Service,
	knowledge Knowledge, runCtx func() context.Context, roomTools func() []string,
	target func(context.Context) (string, string, error), transcribers Transcriptions) recordinghost.Capture {
	ports := newRecordingPorts(knowledge, runCtx, sessions, roomTools, target, transcribers)
	return wrapRecordingCapture(ProjectCapture(inner, sessions), ports)
}

// captureCaptionAsker is the structural signature of the Lark meeting bot's local captionAsker
// (modules/lark/meetingbot/captions_ask.go). meetingbook cannot import the module, so it names the same method set;
// Go's structural typing makes the consumer's assertion succeed for the production capturePort and the wrapper.
type captureCaptionAsker interface {
	AskFromCaptions(ctx context.Context, id, askID string, at float64) (recordingwire.LiveAsk, error)
}

// captureOwnerMarker is the structural signature of the Lark meeting bot's local ownerMarker
// (modules/lark/meetingbot/owner_identity.go).
type captureOwnerMarker interface {
	MarkCaptureOwnerAsked(ctx context.Context, id string, at time.Time) error
}

// captureProjector is the thin decorator. It embeds the capture port so methods not overridden here delegate
// directly.
type captureProjector struct {
	recordinghost.Capture
	sessions func() *meetingsessionapp.Service
}

// The capability wrappers add the optional methods by promoting the embedded port's methods, which forward to the
// inner capture. Each is returned only when inner implements that capability, so a missing capability stays absent
// from the decorator's method set instead of being faked.
type (
	captureProjectorAsk struct {
		*captureProjector
		captureCaptionAsker
	}
	captureProjectorMark struct {
		*captureProjector
		captureOwnerMarker
	}
	captureProjectorAskMark struct {
		*captureProjector
		captureCaptionAsker
		captureOwnerMarker
	}
)

// Put projects a stored upload from the authoritative result put. A stale or expired result stored nothing, so it is
// ignored; a hub-stopped or terminal upload leaves the active set; only a really stored active capture upserts its
// identity. The post-write put.Attendance is the authoritative role and may clear an old participant/listener.
func (p *captureProjector) Put(ctx context.Context, id string, u recordingwire.RecordingUpload) (recordingwire.RecordingPut, error) {
	put, err := p.Capture.Put(ctx, id, u)
	if err != nil {
		return put, err
	}
	svc := p.sessions()
	if svc == nil {
		return put, nil
	}
	domainID := meetingsessionwire.DomainID(id)
	// The authoritative put.Stopped is set from the stored recording before the writer returns a stale/expired
	// result (the stored row may already be hub-stopped). It must end the projection even when the delayed upload is
	// itself stale or expired; only the request-derived terminal fields below are ignored for those statuses.
	if put.Stopped {
		svc.ProjectCaptureEnd(domainID)
		return put, nil
	}
	if put.Status == recordingwire.RecordingStale || put.Status == recordingwire.RecordingExpired {
		// The writer answers these with nil error but did not persist u: projecting the request could delete an
		// active projection (stale terminal) or create/revive one (expired).
		return put, nil
	}
	if u.Complete || u.EndedAt != nil {
		svc.ProjectCaptureEnd(domainID)
		return put, nil
	}
	if u.Capture != nil {
		svc.ProjectCaptureUpsert(captureProjectionFromUpload(id, u))
	} else if _, exists := svc.CaptureOf(domainID); exists {
		// A periodic upload may omit capture metadata while still carrying the title; merge it into the projection
		// the capture-bearing Put created.
		svc.ProjectCaptureUpsert(captureProjectionFromUpload(id, u))
	}
	// put.Attendance is the role in effect after the write: the room role, cleared to off when an upload omits Room,
	// or notes/off. Apply it authoritatively so a cleared role does not linger. This is a no-op without a projection.
	svc.ProjectCaptureAttendanceAuthority(domainID, put.Attendance)
	return put, nil
}

// Stop ends the projection only when the stop state says the meeting is over. "stopping" means the recorder is
// still finishing and its terminal Put/snapshot removes the projection.
func (p *captureProjector) Stop(ctx context.Context, id string) (recordingwire.CaptureStopState, error) {
	state, err := p.Capture.Stop(ctx, id)
	if err != nil {
		return state, err
	}
	if state == recordingwire.CaptureStopEnded {
		if svc := p.sessions(); svc != nil {
			svc.ProjectCaptureEnd(meetingsessionwire.DomainID(id))
		}
	}
	return state, nil
}

// SetAttendance projects the new role after the store accepts it.
func (p *captureProjector) SetAttendance(ctx context.Context, id, attendance string) error {
	if err := p.Capture.SetAttendance(ctx, id, attendance); err != nil {
		return err
	}
	if role, ok := meetingsessionwire.ParseAttendanceRole(attendance); ok {
		if svc := p.sessions(); svc != nil {
			svc.ProjectCaptureAttendance(meetingsessionwire.DomainID(id), role)
		}
	}
	return nil
}

// AppendLive projects the returned next live-line position.
func (p *captureProjector) AppendLive(ctx context.Context, id string, from int, segs []recordingwire.LiveSegment) (int, error) {
	next, err := p.Capture.AppendLive(ctx, id, from, segs)
	if err != nil {
		return next, err
	}
	if svc := p.sessions(); svc != nil {
		svc.ProjectCaptureLive(meetingsessionwire.DomainID(id), next)
	}
	return next, nil
}

// UpsertArtifact counts the artifact by its stable number. The second return is the inner's material-change flag
// (true for an edit of an existing artifact too) and is passed through unchanged; counting deduplicates by art.N so
// repeated material updates of one artifact never inflate ArtifactCount.
func (p *captureProjector) UpsertArtifact(ctx context.Context, id string, in recordingwire.ArtifactUpsert) (recordingwire.Artifact, bool, error) {
	art, material, err := p.Capture.UpsertArtifact(ctx, id, in)
	if err != nil {
		return art, material, err
	}
	if svc := p.sessions(); svc != nil {
		svc.ProjectCaptureArtifact(meetingsessionwire.DomainID(id), art.N)
	}
	return art, material, nil
}

// ActiveCaptures aligns the projection set with the authoritative active list for the requested source scope.
func (p *captureProjector) ActiveCaptures(ctx context.Context, kind recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	active, err := p.Capture.ActiveCaptures(ctx, kind)
	if err != nil {
		return active, err
	}
	if svc := p.sessions(); svc != nil {
		projections := make([]meetingsessionwire.CaptureProjection, 0, len(active))
		for _, ac := range active {
			projections = append(projections, captureProjectionFromActive(ac))
		}
		svc.SyncActiveCaptures(meetingsessionwire.CaptureSource(kind), projections)
	}
	return active, nil
}

// LiveSnapshot refreshes the counted collections and removes the projection when the snapshot is terminal.
func (p *captureProjector) LiveSnapshot(ctx context.Context, id string) (recordingwire.CaptureLiveSnapshot, error) {
	snap, err := p.Capture.LiveSnapshot(ctx, id)
	if err != nil {
		return snap, err
	}
	if svc := p.sessions(); svc != nil {
		ended := snap.Complete || snap.Stopped || !snap.EndedAt.IsZero()
		ns := make([]int, 0, len(snap.Artifacts))
		for _, art := range snap.Artifacts {
			ns = append(ns, art.N)
		}
		svc.ProjectCaptureSnapshot(
			meetingsessionwire.DomainID(id),
			len(snap.Topics),
			len(snap.Highlights),
			ns,
			ended,
		)
	}
	return snap, nil
}

// captureProjectionFromUpload maps a successful stored upload to the neutral identity projection. Attendance is not
// read from the request: Put projects the authoritative put.Attendance separately so a cleared room role can be
// represented.
func captureProjectionFromUpload(id string, u recordingwire.RecordingUpload) meetingsessionwire.CaptureProjection {
	proj := meetingsessionwire.CaptureProjection{
		DomainID: meetingsessionwire.DomainID(id),
		Title:    u.Title,
		State:    meetingsessionwire.CaptureStateActive,
	}
	if u.Capture != nil {
		proj.Source = meetingsessionwire.CaptureSource(u.Capture.Kind)
		proj.ExternalID = meetingsessionwire.CaptureExternalID(u.Capture.MeetingID)
	}
	return proj
}

// captureProjectionFromActive maps one authoritative ActiveCapture row to the neutral projection. An absent or
// non-neutral role leaves Attendance zero and the merge keeps the existing role; the active list carries no
// authoritative clear signal.
func captureProjectionFromActive(ac recordingwire.ActiveCapture) meetingsessionwire.CaptureProjection {
	proj := meetingsessionwire.CaptureProjection{
		DomainID:   meetingsessionwire.DomainID(string(ac.ID)),
		Title:      ac.Title,
		Source:     meetingsessionwire.CaptureSource(ac.Capture.Kind),
		ExternalID: meetingsessionwire.CaptureExternalID(ac.Capture.MeetingID),
		State:      meetingsessionwire.CaptureStateActive,
	}
	if role, ok := meetingsessionwire.ParseAttendanceRole(ac.Attendance); ok {
		proj.Attendance = role
	}
	return proj
}
