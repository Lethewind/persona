package meetingbook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Wave C4a-1 Core-side capture seam (Tracking #36339).
//
// The live Capture runtime is scheduled to move into the recording standard
// extension. CaptureBridge is the Core consumer's strongly typed client for
// that runtime's local Unix-socket HTTP and audio-feed WebSocket endpoints.
// It implements recordinghost.Capture and keeps the process-local callbacks
// (minutes, document readers and pre-recording wait stoppers) that cannot be
// represented as ordinary request/response calls. Production wiring is not
// switched here: Manager.RecordingCapture keeps returning the legacy module.

const (
	captureBridgePutMost      = 32 << 20
	captureBridgeRequestMost  = 4 << 20
	captureBridgeResponseMost = 64 << 20
	captureBridgeFeedReadMost = 1 << 20
	captureBridgeAudioMost    = 64 << 10

	captureBridgeDialWait  = 5 * time.Second
	captureBridgeWriteWait = 10 * time.Second
	captureBridgeEndWait   = 30 * time.Second
)

// ErrCaptureBridgeConfig says the bridge was constructed without its local
// socket or per-run token.
var ErrCaptureBridgeConfig = errors.New("capture bridge: socket path and token are required")

// CaptureBridgeError is a classified non-2xx answer from the extension capture
// endpoint. Code is stable and Status is the HTTP status; accessors expose them
// without adding an exported record to the application package's ratchet.
type CaptureBridgeError struct {
	status  int
	code    string
	message string
	cause   error
}

// Status is the extension's HTTP status, or zero for a local transport failure.
func (e *CaptureBridgeError) Status() int { return e.status }

// Code is the stable machine-readable error code.
func (e *CaptureBridgeError) Code() string { return e.code }

func (e *CaptureBridgeError) Error() string {
	if e.code != "" {
		return fmt.Sprintf("capture bridge: %s: %s", e.code, e.message)
	}
	if e.cause != nil {
		return "capture bridge: " + e.cause.Error()
	}
	return "capture bridge: request failed"
}

// Unwrap maps stable wire codes onto the Core sentinels capture callers use.
func (e *CaptureBridgeError) Unwrap() error {
	switch e.code {
	case "no_capture":
		return recordingwire.ErrNoCapture
	case "deleted", "recording_deleted":
		return recordingwire.ErrRecordingDeleted
	case "expired", "transcript_expired":
		return recordingwire.ErrTranscriptExpired
	case "final", "transcription_final":
		return recordingwire.ErrTranscriptionFinal
	case "stopped", "recording_stopped":
		return recordingwire.ErrRecordingStopped
	case "audio_full":
		return recordingwire.ErrAudioFull
	case "bad_audio", "bad_frame", "invalid_request":
		return recordingwire.ErrBadAudio
	case "read_only", "kb_read_only":
		return kbwire.ErrReadOnly
	case "not_found":
		return kbwire.ErrNotFound
	}
	if e.status == http.StatusNotFound {
		return kbwire.ErrNotFound
	}
	if e.cause != nil {
		return e.cause
	}
	return nil
}

// CapturePort is the capture contract the bridge implements. Naming the alias
// here lets extension wiring stay independent of the recording package path.
type CapturePort = recordinghost.Capture

// CaptureBridgePort is the capture contract plus the reverse-dispatch entry
// points the extension calls back into. The concrete optional-capability
// wrappers preserve this interface through their embedded base.
type CaptureBridgePort interface {
	CapturePort
	DispatchMinutes(ctx context.Context, kind recordingwire.CaptureKind, rec recordingwire.Recording, minutes recordingwire.Minutes) bool
	ReadCaptureDoc(ctx context.Context, kind recordingwire.CaptureKind, in recordingwire.CaptureDocRead) (recordingwire.CaptureDoc, bool, error)
}

// CaptureBridgeOption advertises an optional capture capability supported by
// the extension run. Capability wrappers are only returned when enabled, so
// ProjectCapture's type assertions stay truthful.
type CaptureBridgeOption func(*captureBridgeOptions)

type captureBridgeOptions struct {
	askFromCaptions bool
	ownerAsked      bool
	feedEndWait     time.Duration
}

// WithCaptureAskFromCaptions exposes AskFromCaptions on the returned Capture.
func WithCaptureAskFromCaptions() CaptureBridgeOption {
	return func(o *captureBridgeOptions) { o.askFromCaptions = true }
}

// WithCaptureMarkOwnerAsked exposes MarkCaptureOwnerAsked on the returned
// Capture.
func WithCaptureMarkOwnerAsked() CaptureBridgeOption {
	return func(o *captureBridgeOptions) { o.ownerAsked = true }
}

// WithCaptureFeedEndWait bounds how long End waits for the extension to flush
// final lines and close the feed; non-positive keeps the default.
func WithCaptureFeedEndWait(d time.Duration) CaptureBridgeOption {
	return func(o *captureBridgeOptions) {
		if d > 0 {
			o.feedEndWait = d
		}
	}
}

// CaptureBridge is the base recordinghost.Capture implementation. Optional
// caption-ask and owner-asked methods live on capability wrappers below and
// are deliberately absent unless the constructor options enable them.
type CaptureBridge struct {
	socketPath  string
	token       string
	http        *http.Client
	feedEndWait time.Duration

	mu              sync.RWMutex
	minutesHandlers map[recordingwire.CaptureKind]func(context.Context, recordingwire.Recording, recordingwire.Minutes) bool
	docReaders      map[recordingwire.CaptureKind]recordingwire.CaptureDocReader
	waitStoppers    map[recordingwire.CaptureKind]recordingwire.CaptureWaitStopper
	feeds           map[*captureBridgeFeed]struct{}
}

var _ CaptureBridgePort = (*CaptureBridge)(nil)

// captureBridgeAsk adds the optional caption-ask capability.
type captureBridgeAsk struct{ *CaptureBridge }

func (b *captureBridgeAsk) AskFromCaptions(ctx context.Context, id, askID string, at float64) (recordingwire.LiveAsk, error) {
	return b.askFromCaptions(ctx, id, askID, at)
}

// captureBridgeMark adds the optional owner-asked capability.
type captureBridgeMark struct{ *CaptureBridge }

func (b *captureBridgeMark) MarkCaptureOwnerAsked(ctx context.Context, id string, at time.Time) error {
	return b.markCaptureOwnerAsked(ctx, id, at)
}

type captureBridgeAskMark struct {
	*CaptureBridge
	*captureBridgeAsk
	*captureBridgeMark
}

// NewCaptureBridge builds a Capture proxy for one extension run. The token is
// the run-scoped bearer token; missing configuration fails closed. The return
// type exposes the reverse-dispatch surface as well as recordinghost.Capture;
// the optional ask and owner-asked methods still depend on the options.
func NewCaptureBridge(socketPath, token string, opts ...CaptureBridgeOption) (CaptureBridgePort, error) {
	b, cfg, err := newCaptureBridge(socketPath, token, opts...)
	if err != nil {
		return nil, err
	}
	ask := cfg.askFromCaptions
	mark := cfg.ownerAsked
	switch {
	case ask && mark:
		return &captureBridgeAskMark{
			CaptureBridge:     b,
			captureBridgeAsk:  &captureBridgeAsk{CaptureBridge: b},
			captureBridgeMark: &captureBridgeMark{CaptureBridge: b},
		}, nil
	case ask:
		return &captureBridgeAsk{CaptureBridge: b}, nil
	case mark:
		return &captureBridgeMark{CaptureBridge: b}, nil
	default:
		return b, nil
	}
}

func newCaptureBridge(socketPath, token string, opts ...CaptureBridgeOption) (*CaptureBridge, captureBridgeOptions, error) {
	if socketPath == "" || token == "" {
		return nil, captureBridgeOptions{}, ErrCaptureBridgeConfig
	}
	cfg := captureBridgeOptions{feedEndWait: captureBridgeEndWait}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.feedEndWait <= 0 {
		cfg.feedEndWait = captureBridgeEndWait
	}
	dial := (&net.Dialer{Timeout: captureBridgeDialWait}).DialContext
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial(ctx, "unix", socketPath)
		},
	}
	b := &CaptureBridge{
		socketPath:      socketPath,
		token:           token,
		http:            &http.Client{Transport: transport},
		feedEndWait:     cfg.feedEndWait,
		minutesHandlers: map[recordingwire.CaptureKind]func(context.Context, recordingwire.Recording, recordingwire.Minutes) bool{},
		docReaders:      map[recordingwire.CaptureKind]recordingwire.CaptureDocReader{},
		waitStoppers:    map[recordingwire.CaptureKind]recordingwire.CaptureWaitStopper{},
		feeds:           map[*captureBridgeFeed]struct{}{},
	}
	return b, cfg, nil
}

// Close releases idle HTTP connections and detaches every live feed.
func (b *CaptureBridge) Close() error {
	b.http.CloseIdleConnections()
	b.mu.Lock()
	feeds := make([]*captureBridgeFeed, 0, len(b.feeds))
	for f := range b.feeds {
		feeds = append(feeds, f)
	}
	b.mu.Unlock()
	for _, f := range feeds {
		_ = f.Close()
	}
	return nil
}

func (b *CaptureBridge) registerFeed(f *captureBridgeFeed) {
	b.mu.Lock()
	b.feeds[f] = struct{}{}
	b.mu.Unlock()
}

func (b *CaptureBridge) forgetFeed(f *captureBridgeFeed) {
	b.mu.Lock()
	delete(b.feeds, f)
	b.mu.Unlock()
}

func captureRecordingPath(id, suffix string) (string, error) {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\\x00") {
		return "", fmt.Errorf("capture bridge: invalid recording id %q", id)
	}
	return "/capture/recordings/" + url.PathEscape(id) + suffix, nil
}

func (b *CaptureBridge) doJSON(ctx context.Context, method, path string, request, response any) error {
	return b.doJSONMost(ctx, method, path, request, response, captureBridgeRequestMost)
}

func (b *CaptureBridge) doJSONMost(ctx context.Context, method, path string, request, response any, requestMost int) error {
	var body io.Reader
	if request != nil {
		raw, err := json.Marshal(request)
		if err != nil {
			return err
		}
		if len(raw) > requestMost {
			return fmt.Errorf("capture bridge: request exceeds %d bytes", requestMost)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://persona-capture-bridge"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	if request != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := b.http.Do(req)
	if err != nil {
		return &CaptureBridgeError{cause: err}
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return decodeCaptureBridgeError(res)
	}
	if response == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, captureBridgeResponseMost+1))
	if err != nil {
		return &CaptureBridgeError{cause: err}
	}
	if len(raw) > captureBridgeResponseMost {
		return &CaptureBridgeError{code: "response_too_large", message: "capture response exceeds the local bound"}
	}
	if err := json.Unmarshal(raw, response); err != nil {
		return &CaptureBridgeError{cause: fmt.Errorf("decode capture response: %w", err)}
	}
	return nil
}

type captureBridgeErrorWire struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func decodeCaptureBridgeError(res *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var doc captureBridgeErrorWire
	_ = json.Unmarshal(raw, &doc)
	return &CaptureBridgeError{status: res.StatusCode, code: doc.Error, message: doc.Message}
}

// ---- Put ----

type captureRoomWire struct {
	Attendance string `json:"attendance"`
	Bad        bool   `json:"bad,omitempty"`
}

// capturePutExtras restores the upload fields RecordingUpload deliberately
// omits from its HTTP JSON. They travel beside the ordinary upload fields in
// the same PUT body, as they do for an in-process Capture.Put call.
type capturePutExtras struct {
	Capture              *recordingwire.MeetingCapture `json:"capture,omitempty"`
	Room                 *captureRoomWire              `json:"room,omitempty"`
	Transcription        string                        `json:"transcription,omitempty"`
	Timeline             *recordingwire.Timeline       `json:"timeline,omitempty"`
	Next                 int                           `json:"next,omitempty"`
	DayFull              bool                          `json:"day_full,omitempty"`
	RoomProblem          string                        `json:"room_problem,omitempty"`
	TranscriptionProblem string                        `json:"transcription_problem,omitempty"`
}

func capturePutBody(u recordingwire.RecordingUpload) (map[string]json.RawMessage, error) {
	raw, err := json.Marshal(u)
	if err != nil {
		return nil, err
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	extras := capturePutExtras{
		Capture: u.Capture, Transcription: u.Transcription, Timeline: u.Timeline,
		Next: u.Next, DayFull: u.DayFull, RoomProblem: u.RoomProblem,
		TranscriptionProblem: u.TranscriptionProblem,
	}
	if u.Room != nil {
		extras.Room = &captureRoomWire{Attendance: u.Room.Attendance, Bad: u.Room.Bad}
	}
	raw, err = json.Marshal(extras)
	if err != nil {
		return nil, err
	}
	var extraFields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &extraFields); err != nil {
		return nil, err
	}
	for name, value := range extraFields {
		body[name] = value
	}
	return body, nil
}

type capturePutResponse struct {
	Status               recordingwire.RecordingPutStatus `json:"status"`
	Attendance           string                           `json:"attendance"`
	AttendanceProblem    string                           `json:"attendance_problem"`
	Revision             int64                            `json:"revision"`
	Base                 int64                            `json:"base"`
	Next                 int                              `json:"next"`
	Room                 bool                             `json:"room"`
	Meeting              *recordingwire.Meeting           `json:"meeting,omitempty"`
	Name                 string                           `json:"name"`
	NameSource           string                           `json:"name_source"`
	TitleDue             bool                             `json:"title_due"`
	Transcription        string                           `json:"transcription"`
	TranscriptionProblem string                           `json:"transcription_problem"`
	Segments             []kbwire.RecordingSegment        `json:"segments,omitempty"`
	Stopped              bool                             `json:"stopped"`
}

func (w capturePutResponse) value() recordingwire.RecordingPut {
	return recordingwire.RecordingPut{
		Status: w.Status, Attendance: w.Attendance, AttendanceProblem: w.AttendanceProblem,
		Revision: w.Revision, Base: w.Base, Next: w.Next, Room: w.Room, Meeting: w.Meeting,
		Name: w.Name, NameSource: w.NameSource, TitleDue: w.TitleDue,
		Transcription: w.Transcription, TranscriptionProblem: w.TranscriptionProblem,
		Segments: w.Segments, Stopped: w.Stopped,
	}
}

func (b *CaptureBridge) Put(ctx context.Context, id string, u recordingwire.RecordingUpload) (recordingwire.RecordingPut, error) {
	path, err := captureRecordingPath(id, "")
	if err != nil {
		return recordingwire.RecordingPut{}, err
	}
	body, err := capturePutBody(u)
	if err != nil {
		return recordingwire.RecordingPut{}, err
	}
	var out capturePutResponse
	if err := b.doJSONMost(ctx, http.MethodPut, path, body, &out, captureBridgePutMost); err != nil {
		return recordingwire.RecordingPut{}, err
	}
	return out.value(), nil
}

// ---- simple commands ----

type captureStopResponse struct {
	State recordingwire.CaptureStopState `json:"state"`
}

// Stop ends the meeting. A not-found answer is the legacy "join still waiting
// for its meeting" case: registered wait stoppers get one chance to end it.
func (b *CaptureBridge) Stop(ctx context.Context, id string) (recordingwire.CaptureStopState, error) {
	path, err := captureRecordingPath(id, "/stop")
	if err != nil {
		return "", err
	}
	var out captureStopResponse
	if err := b.doJSON(ctx, http.MethodPost, path, nil, &out); err != nil {
		if errors.Is(err, kbwire.ErrNotFound) && b.stopWaiting(ctx, id) {
			return recordingwire.CaptureStopEnded, nil
		}
		return "", err
	}
	return out.State, nil
}

type captureAttendanceRequest struct {
	Attendance string `json:"attendance"`
}

func (b *CaptureBridge) SetAttendance(ctx context.Context, id, attendance string) error {
	path, err := captureRecordingPath(id, "/attendance")
	if err != nil {
		return err
	}
	return b.doJSON(ctx, http.MethodPut, path, captureAttendanceRequest{Attendance: attendance}, nil)
}

type capturePageTokenRequest struct {
	PageToken string `json:"page_token"`
}

func (b *CaptureBridge) UpdateCapturePageToken(ctx context.Context, id, pageToken string) error {
	path, err := captureRecordingPath(id, "/page-token")
	if err != nil {
		return err
	}
	return b.doJSON(ctx, http.MethodPut, path, capturePageTokenRequest{PageToken: pageToken}, nil)
}

type captureCardRequest struct {
	MessageID recordingwire.CaptureCardID `json:"message_id"`
	ChatID    recordingwire.CaptureChatID `json:"chat_id"`
}

func (b *CaptureBridge) UpdateCaptureCard(ctx context.Context, id string, messageID recordingwire.CaptureCardID, chatID recordingwire.CaptureChatID) error {
	path, err := captureRecordingPath(id, "/card")
	if err != nil {
		return err
	}
	return b.doJSON(ctx, http.MethodPut, path, captureCardRequest{MessageID: messageID, ChatID: chatID}, nil)
}

type captureActiveResponse struct {
	Active []recordingwire.ActiveCapture `json:"active"`
}

func (b *CaptureBridge) ActiveCaptures(ctx context.Context, kind recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	path := "/capture/active"
	if kind != "" {
		path += "?kind=" + url.QueryEscape(string(kind))
	}
	var out captureActiveResponse
	if err := b.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Active, nil
}

// ---- live notes ----

type captureAppendLiveRequest struct {
	From int                         `json:"from"`
	Segs []recordingwire.LiveSegment `json:"segments"`
}

type captureAppendLiveResponse struct {
	Next int `json:"next"`
}

func (b *CaptureBridge) AppendLive(ctx context.Context, id string, from int, segs []recordingwire.LiveSegment) (int, error) {
	path, err := captureRecordingPath(id, "/live")
	if err != nil {
		return 0, err
	}
	var out captureAppendLiveResponse
	if err := b.doJSON(ctx, http.MethodPost, path, captureAppendLiveRequest{From: from, Segs: segs}, &out); err != nil {
		return 0, err
	}
	return out.Next, nil
}

type captureSnapshotWire struct {
	Title             string                        `json:"title"`
	StartedAt         time.Time                     `json:"started_at"`
	EndedAt           time.Time                     `json:"ended_at"`
	Duration          float64                       `json:"duration"`
	Complete          bool                          `json:"complete"`
	Stopped           bool                          `json:"stopped"`
	HubTranscribed    bool                          `json:"hub_transcribed"`
	TranscriptionDone bool                          `json:"transcription_done"`
	MinutesState      recordingwire.MinutesState    `json:"minutes_state"`
	Attendees         []string                      `json:"attendees"`
	Topics            []recordingwire.LiveTopic     `json:"topics"`
	TopicsRev         int64                         `json:"topics_rev"`
	Highlights        []recordingwire.LiveHighlight `json:"highlights"`
	HighlightsRev     int64                         `json:"highlights_rev"`
	LiveLinesCount    int                           `json:"live_lines_count"`
	Artifacts         []captureArtifactWire         `json:"artifacts"`
	ArtifactsRev      int64                         `json:"artifacts_rev"`
	CardMessageID     recordingwire.CaptureCardID   `json:"card_message_id"`
	CardChatID        recordingwire.CaptureChatID   `json:"card_chat_id"`
	Owner             recordingwire.CaptureOwnerID  `json:"owner"`
	Room              *recordingwire.RoomView       `json:"room"`
	Minutes           *recordingwire.Minutes        `json:"minutes"`
}

func (w captureSnapshotWire) value() recordingwire.CaptureLiveSnapshot {
	artifacts := make([]recordingwire.Artifact, len(w.Artifacts))
	for i, artifact := range w.Artifacts {
		artifacts[i] = artifact.value()
	}
	return recordingwire.CaptureLiveSnapshot{
		Title: w.Title, StartedAt: w.StartedAt, EndedAt: w.EndedAt, Duration: w.Duration,
		Complete: w.Complete, Stopped: w.Stopped, HubTranscribed: w.HubTranscribed,
		TranscriptionDone: w.TranscriptionDone, MinutesState: w.MinutesState,
		Attendees: w.Attendees, Topics: w.Topics, TopicsRev: w.TopicsRev,
		Highlights: w.Highlights, HighlightsRev: w.HighlightsRev,
		LiveLinesCount: w.LiveLinesCount, Artifacts: artifacts, ArtifactsRev: w.ArtifactsRev,
		CardMessageID: w.CardMessageID, CardChatID: w.CardChatID, Owner: w.Owner,
		Room: w.Room, Minutes: w.Minutes,
	}
}

func (b *CaptureBridge) LiveSnapshot(ctx context.Context, id string) (recordingwire.CaptureLiveSnapshot, error) {
	path, err := captureRecordingPath(id, "/snapshot")
	if err != nil {
		return recordingwire.CaptureLiveSnapshot{}, err
	}
	var out captureSnapshotWire
	if err := b.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return recordingwire.CaptureLiveSnapshot{}, err
	}
	return out.value(), nil
}

// ---- artifacts ----

type captureArtifactUpsertRequest struct {
	ID               recordingwire.ArtifactID          `json:"id"`
	Kind             recordingwire.ArtifactKind        `json:"kind"`
	Source           recordingwire.ArtifactSource      `json:"source"`
	At               float64                           `json:"at"`
	SharedAt         time.Time                         `json:"shared_at"`
	EndedAt          time.Time                         `json:"ended_at"`
	Sharer           string                            `json:"sharer"`
	ShareID          recordingwire.ArtifactShareID     `json:"share_id"`
	MessageID        recordingwire.ArtifactMessageID   `json:"message_id"`
	ResourceKey      recordingwire.ArtifactResourceKey `json:"resource_key"`
	Title            string                            `json:"title"`
	URL              string                            `json:"url"`
	Content          string                            `json:"content"`
	Caption          string                            `json:"caption"`
	Note             string                            `json:"note"`
	UnreadableReason string                            `json:"unreadable_reason"`
	ImageData        []byte                            `json:"image_data,omitempty"`
	Mime             string                            `json:"mime"`
	Width            int                               `json:"width"`
	Height           int                               `json:"height"`
	UsedOwnerToken   bool                              `json:"used_owner_token"`
	OwnerShared      bool                              `json:"owner_shared"`
}

type captureArtifactWire struct {
	recordingwire.Artifact
	// OwnerShared restores the artifact field its ordinary JSON omits and
	// capture providers use for the owner-token sensitivity gate.
	OwnerShared bool `json:"owner_shared,omitempty"`
}

func newCaptureArtifactWire(a recordingwire.Artifact) captureArtifactWire {
	return captureArtifactWire{Artifact: a, OwnerShared: a.OwnerShared}
}

func (w captureArtifactWire) value() recordingwire.Artifact {
	a := w.Artifact
	a.OwnerShared = w.OwnerShared
	return a
}

type captureArtifactUpsertResponse struct {
	Artifact captureArtifactWire `json:"artifact"`
	Material bool                `json:"material"`
}

func (b *CaptureBridge) UpsertArtifact(ctx context.Context, id string, in recordingwire.ArtifactUpsert) (recordingwire.Artifact, bool, error) {
	path, err := captureRecordingPath(id, "/artifacts")
	if err != nil {
		return recordingwire.Artifact{}, false, err
	}
	req := captureArtifactUpsertRequest{
		ID: in.ID, Kind: in.Kind, Source: in.Source, At: in.At,
		SharedAt: in.SharedAt, EndedAt: in.EndedAt, Sharer: in.Sharer, ShareID: in.ShareID,
		MessageID: in.MessageID, ResourceKey: in.ResourceKey, Title: in.Title, URL: in.URL,
		Content: in.Content, Caption: in.Caption, Note: in.Note,
		UnreadableReason: in.UnreadableReason, ImageData: in.ImageData, Mime: in.Mime,
		Width: in.Width, Height: in.Height, UsedOwnerToken: in.UsedOwnerToken,
		OwnerShared: in.OwnerShared,
	}
	var out captureArtifactUpsertResponse
	if err := b.doJSON(ctx, http.MethodPut, path, req, &out); err != nil {
		return recordingwire.Artifact{}, false, err
	}
	return out.Artifact.value(), out.Material, nil
}

type captureArtifactsResponse struct {
	Artifacts []captureArtifactWire `json:"artifacts"`
}

func (b *CaptureBridge) Artifacts(ctx context.Context, id string) ([]recordingwire.Artifact, error) {
	path, err := captureRecordingPath(id, "/artifacts")
	if err != nil {
		return nil, err
	}
	var out captureArtifactsResponse
	if err := b.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	artifacts := make([]recordingwire.Artifact, len(out.Artifacts))
	for i, artifact := range out.Artifacts {
		artifacts[i] = artifact.value()
	}
	return artifacts, nil
}

// ---- optional Lark capabilities ----

type captureAskRequest struct {
	AskID string  `json:"ask_id"`
	At    float64 `json:"at"`
}

func (b *CaptureBridge) askFromCaptions(ctx context.Context, id, askID string, at float64) (recordingwire.LiveAsk, error) {
	path, err := captureRecordingPath(id, "/ask-from-captions")
	if err != nil {
		return recordingwire.LiveAsk{}, err
	}
	var out recordingwire.LiveAsk
	if err := b.doJSON(ctx, http.MethodPost, path, captureAskRequest{AskID: askID, At: at}, &out); err != nil {
		return recordingwire.LiveAsk{}, err
	}
	return out, nil
}

type captureOwnerAskedRequest struct {
	At time.Time `json:"at"`
}

func (b *CaptureBridge) markCaptureOwnerAsked(ctx context.Context, id string, at time.Time) error {
	path, err := captureRecordingPath(id, "/owner-asked")
	if err != nil {
		return err
	}
	return b.doJSON(ctx, http.MethodPost, path, captureOwnerAskedRequest{At: at}, nil)
}

// ---- process-local callback registry ----

func (b *CaptureBridge) RegisterMinutesHandler(kind recordingwire.CaptureKind, fn func(context.Context, recordingwire.Recording, recordingwire.Minutes) bool) {
	if kind == "" {
		return
	}
	b.mu.Lock()
	if fn == nil {
		delete(b.minutesHandlers, kind)
	} else {
		b.minutesHandlers[kind] = fn
	}
	b.mu.Unlock()
}

// RegisterDocReader registers the Core-side cloud document reader the
// extension runtime may invoke through its reverse callback adapter.
func (b *CaptureBridge) RegisterDocReader(kind recordingwire.CaptureKind, fn recordingwire.CaptureDocReader) {
	if kind == "" {
		return
	}
	b.mu.Lock()
	if fn == nil {
		delete(b.docReaders, kind)
	} else {
		b.docReaders[kind] = fn
	}
	b.mu.Unlock()
}

func (b *CaptureBridge) RegisterWaitStopper(kind recordingwire.CaptureKind, fn recordingwire.CaptureWaitStopper) {
	if kind == "" {
		return
	}
	b.mu.Lock()
	if fn == nil {
		delete(b.waitStoppers, kind)
	} else {
		b.waitStoppers[kind] = fn
	}
	b.mu.Unlock()
}

// DispatchMinutes invokes one kind's minutes handler for a reverse callback.
func (b *CaptureBridge) DispatchMinutes(ctx context.Context, kind recordingwire.CaptureKind, rec recordingwire.Recording, minutes recordingwire.Minutes) bool {
	b.mu.RLock()
	fn := b.minutesHandlers[kind]
	b.mu.RUnlock()
	return fn != nil && fn(ctx, rec, minutes)
}

// ReadCaptureDoc invokes one kind's document reader for a reverse callback.
func (b *CaptureBridge) ReadCaptureDoc(ctx context.Context, kind recordingwire.CaptureKind, in recordingwire.CaptureDocRead) (recordingwire.CaptureDoc, bool, error) {
	b.mu.RLock()
	fn := b.docReaders[kind]
	b.mu.RUnlock()
	if fn == nil {
		return recordingwire.CaptureDoc{}, false, nil
	}
	return fn(ctx, in)
}

// stopWaiting asks every registered kind, matching the legacy module's
// fallback order (map order is deliberately irrelevant: the first true wins).
func (b *CaptureBridge) stopWaiting(ctx context.Context, id string) bool {
	b.mu.RLock()
	stoppers := make([]recordingwire.CaptureWaitStopper, 0, len(b.waitStoppers))
	for _, fn := range b.waitStoppers {
		if fn != nil {
			stoppers = append(stoppers, fn)
		}
	}
	b.mu.RUnlock()
	for _, fn := range stoppers {
		if fn(ctx, id) {
			return true
		}
	}
	return false
}

// ---- audio feed WebSocket ----

type captureFeedFrame struct {
	Type       string          `json:"type"`
	Timeline   json.RawMessage `json:"timeline,omitempty"`
	At         *float64        `json:"at,omitempty"`
	Attendance string          `json:"attendance,omitempty"`
	On         *bool           `json:"on,omitempty"`
	Text       string          `json:"text,omitempty"`
	Reason     string          `json:"reason,omitempty"`
}

type captureFeedEventWire struct {
	Type       string          `json:"type"`
	From       float64         `json:"from"`
	Gaps       [][2]float64    `json:"gaps"`
	Next       int             `json:"next"`
	At         float64         `json:"at"`
	N          int             `json:"n"`
	Start      float64         `json:"start"`
	End        float64         `json:"end"`
	Text       string          `json:"text"`
	Code       string          `json:"code"`
	Fatal      bool            `json:"fatal"`
	Reason     string          `json:"reason"`
	Minutes    int             `json:"minutes"`
	Attendance string          `json:"attendance"`
	Raw        json.RawMessage `json:"-"`
}

type captureBridgeFeed struct {
	bridge *CaptureBridge
	id     string
	conn   *websocket.Conn
	cb     recordingwire.CaptureCallbacks
	ctx    context.Context

	mu        sync.Mutex
	started   bool
	closed    bool
	audioSent bool
	pos       int64
	err       error

	writeMu   sync.Mutex
	closeOnce sync.Once
	done      chan struct{}
}

var _ recordingwire.CaptureFeed = (*captureBridgeFeed)(nil)

func (b *CaptureBridge) OpenFeed(ctx context.Context, id string, cb recordingwire.CaptureCallbacks) (recordingwire.CaptureFeed, error) {
	path, err := captureRecordingPath(id, "/feed")
	if err != nil {
		return nil, err
	}
	wsURL := "ws://persona-capture-bridge" + path
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient: b.http,
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + b.token},
		},
	})
	if err != nil {
		return nil, &CaptureBridgeError{code: "feed_unavailable", message: err.Error(), cause: err}
	}
	conn.SetReadLimit(captureBridgeFeedReadMost)
	f := &captureBridgeFeed{
		bridge: b, id: id, conn: conn, cb: cb, ctx: ctx,
		done: make(chan struct{}),
	}
	b.registerFeed(f)
	go f.readLoop()
	return f, nil
}

func (f *captureBridgeFeed) readLoop() {
	defer close(f.done)
	defer f.bridge.forgetFeed(f)
	defer f.closeConn()
	abnormal := false
	for {
		typ, raw, err := f.conn.Read(f.ctx)
		if err != nil {
			f.mu.Lock()
			abnormal = !f.closed && f.ctx.Err() == nil && f.err == nil
			if f.err == nil && abnormal {
				f.err = &recordingwire.CaptureFeedError{Code: "feed_closed", Err: recordingwire.ErrFeedClosed}
			}
			f.closed = true
			f.mu.Unlock()
			if abnormal && f.cb.OnError != nil {
				f.cb.OnError("feed_closed", true)
			}
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		var ev captureFeedEventWire
		if json.Unmarshal(raw, &ev) != nil {
			f.mu.Lock()
			f.err = &recordingwire.CaptureFeedError{Code: "bad_frame", Err: recordingwire.ErrBadAudio}
			f.closed = true
			f.mu.Unlock()
			if f.cb.OnError != nil {
				f.cb.OnError("bad_frame", true)
			}
			return
		}
		if ev.Type == "ready" {
			f.mu.Lock()
			if !f.audioSent {
				f.pos = int64(math.Round(ev.From * float64(recordingwire.AudioRate)))
			}
			f.mu.Unlock()
		}
		f.dispatch(ev)
		if ev.Type == "error" && ev.Fatal {
			f.mu.Lock()
			f.err = &recordingwire.CaptureFeedError{Code: ev.Code, Err: recordingwire.ErrFeedClosed}
			f.closed = true
			f.mu.Unlock()
			return
		}
	}
}

func (f *captureBridgeFeed) dispatch(ev captureFeedEventWire) {
	switch ev.Type {
	case "ready":
		if f.cb.OnReady != nil {
			f.cb.OnReady(recordingwire.CaptureReady{From: ev.From, Gaps: ev.Gaps, Next: ev.Next})
		}
	case "ack":
		if f.cb.OnAck != nil {
			f.cb.OnAck(ev.At)
		}
	case "line":
		if f.cb.OnLine != nil {
			f.cb.OnLine(recordingwire.CaptureLine{N: ev.N, Start: ev.Start, End: ev.End, Text: ev.Text})
		}
	case "interim":
		if f.cb.OnInterim != nil {
			f.cb.OnInterim(ev.Start, ev.Text)
		}
	case "problem":
		if f.cb.OnProblem != nil {
			f.cb.OnProblem(ev.Code)
		}
	case "stop":
		if f.cb.OnStop != nil {
			f.cb.OnStop()
		}
	case "reminder":
		if f.cb.OnReminder != nil {
			f.cb.OnReminder(ev.Reason, ev.Minutes)
		}
	case "attendance":
		if f.cb.OnAttendance != nil {
			f.cb.OnAttendance(ev.Attendance)
		}
	case "error":
		if f.cb.OnError != nil {
			f.cb.OnError(ev.Code, ev.Fatal)
		}
	}
}

func (f *captureBridgeFeed) closeConn() {
	f.closeOnce.Do(func() { _ = f.conn.CloseNow() })
}

func (f *captureBridgeFeed) checkOpen(started bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		if f.err != nil {
			return f.err
		}
		return recordingwire.ErrFeedClosed
	}
	if started && !f.started {
		return &recordingwire.CaptureFeedError{Code: "bad_frame", Err: recordingwire.ErrFeedNotStarted}
	}
	return nil
}

func (f *captureBridgeFeed) writeJSON(frame captureFeedFrame) error {
	raw, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(f.ctx, captureBridgeWriteWait)
	defer cancel()
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	if err := f.conn.Write(ctx, websocket.MessageText, raw); err != nil {
		return &recordingwire.CaptureFeedError{Code: "feed_closed", Err: err}
	}
	return nil
}

func (f *captureBridgeFeed) Start(timeline *recordingwire.Timeline) error {
	f.mu.Lock()
	if f.started {
		f.mu.Unlock()
		return recordingwire.ErrFeedStarted
	}
	if f.closed {
		err := f.err
		f.mu.Unlock()
		if err != nil {
			return err
		}
		return recordingwire.ErrFeedClosed
	}
	f.started = true
	f.mu.Unlock()
	frame := captureFeedFrame{Type: "start"}
	if timeline != nil {
		raw, err := json.Marshal(timeline)
		if err != nil {
			return err
		}
		frame.Timeline = raw
	}
	if err := f.writeJSON(frame); err != nil {
		f.mu.Lock()
		f.closed, f.err = true, err
		f.mu.Unlock()
		f.closeConn()
		return err
	}
	return nil
}

func (f *captureBridgeFeed) Audio(pcm []byte) error {
	if err := f.checkOpen(true); err != nil {
		return err
	}
	if len(pcm)%2 != 0 || len(pcm) > captureBridgeAudioMost {
		return &recordingwire.CaptureFeedError{Code: "bad_audio", Err: recordingwire.ErrBadAudio}
	}
	if len(pcm) == 0 {
		return nil
	}
	f.writeMu.Lock()
	ctx, cancel := context.WithTimeout(f.ctx, captureBridgeWriteWait)
	err := f.conn.Write(ctx, websocket.MessageBinary, pcm)
	cancel()
	f.writeMu.Unlock()
	if err != nil {
		return &recordingwire.CaptureFeedError{Code: "feed_closed", Err: err}
	}
	f.mu.Lock()
	f.pos += int64(len(pcm) / 2)
	f.audioSent = true
	f.mu.Unlock()
	return nil
}

func floatPointer(v float64) *float64 { return &v }

func (f *captureBridgeFeed) Seek(at float64) error {
	if err := f.checkOpen(true); err != nil {
		return err
	}
	if math.IsNaN(at) || math.IsInf(at, 0) || at < 0 {
		return &recordingwire.CaptureFeedError{Code: "bad_frame", Err: recordingwire.ErrBadAudio}
	}
	if err := f.writeJSON(captureFeedFrame{Type: "seek", At: floatPointer(at)}); err != nil {
		return err
	}
	f.mu.Lock()
	f.pos = int64(math.Round(at * float64(recordingwire.AudioRate)))
	f.mu.Unlock()
	return nil
}

func (f *captureBridgeFeed) Role(at float64, attendance string) error {
	if err := f.checkOpen(true); err != nil {
		return err
	}
	if math.IsNaN(at) || math.IsInf(at, 0) || at < 0 {
		return &recordingwire.CaptureFeedError{Code: "bad_frame", Err: recordingwire.ErrBadAudio}
	}
	return f.writeJSON(captureFeedFrame{Type: "role", At: floatPointer(at), Attendance: attendance})
}

func (f *captureBridgeFeed) Speaking(on bool, at float64, text string) error {
	if err := f.checkOpen(true); err != nil {
		return err
	}
	if math.IsNaN(at) || math.IsInf(at, 0) || at < 0 {
		return &recordingwire.CaptureFeedError{Code: "bad_frame", Err: recordingwire.ErrBadAudio}
	}
	return f.writeJSON(captureFeedFrame{Type: "speaking", At: floatPointer(at), On: &on, Text: text})
}

func (f *captureBridgeFeed) SetCanSpeak(canSpeak bool) {
	if f.checkOpen(true) != nil {
		return
	}
	_ = f.writeJSON(captureFeedFrame{Type: "can_speak", On: &canSpeak})
}

func (f *captureBridgeFeed) SetSpeakUnavailable(why recordingwire.SpeakUnavailable) {
	if f.checkOpen(true) != nil {
		return
	}
	_ = f.writeJSON(captureFeedFrame{Type: "speak_unavailable", Reason: string(why)})
}

func (f *captureBridgeFeed) End(at float64) error {
	f.mu.Lock()
	if f.closed {
		err := f.err
		f.mu.Unlock()
		if err != nil {
			return err
		}
		return recordingwire.ErrFeedClosed
	}
	if !f.started {
		f.mu.Unlock()
		return &recordingwire.CaptureFeedError{Code: "bad_frame", Err: recordingwire.ErrFeedNotStarted}
	}
	if at == recordingwire.CaptureEndAtCursor || math.IsNaN(at) || math.IsInf(at, 0) || at < 0 {
		at = float64(f.pos) / float64(recordingwire.AudioRate)
	}
	f.closed = true
	f.mu.Unlock()
	if err := f.writeJSON(captureFeedFrame{Type: "end", At: floatPointer(at)}); err != nil {
		f.closeConn()
		return err
	}
	timer := time.NewTimer(f.bridge.feedEndWait)
	defer timer.Stop()
	select {
	case <-f.done:
	case <-f.ctx.Done():
		_ = f.Close()
		return f.ctx.Err()
	case <-timer.C:
		_ = f.Close()
		return &recordingwire.CaptureFeedError{Code: "feed_timeout", Err: recordingwire.ErrFeedClosed}
	}
	f.mu.Lock()
	err := f.err
	f.mu.Unlock()
	return err
}

func (f *captureBridgeFeed) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	f.closeConn()
	return nil
}

func (f *captureBridgeFeed) Done() <-chan struct{} { return f.done }
