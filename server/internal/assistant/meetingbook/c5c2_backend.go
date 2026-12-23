package meetingbook

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// C5c2Base is the existing recording host surface the backend reuses. *assistant.recordingHost satisfies it without
// any new root method; the small wrapper below adds only the model component and the source-todo claim/publish.
type C5c2Base interface {
	MeetingPolicy(ctx context.Context) recordingwire.MeetingPolicy
	Setting(ctx context.Context, key string, out any) (bool, error)
	Start(ctx context.Context, p assistantwire.StartParams) (proto.Session, error)
	StartSignedIn(ctx context.Context, p assistantwire.StartParams) (proto.Session, error)
	SendParams(ctx context.Context, p assistantwire.SendParams) (map[string]any, error)
	SendOnce(ctx context.Context, machine string, params map[string]any) error
	UserSpoke(ctx context.Context, ref assistantwire.SessionRef)
	Session(ctx context.Context, machine, id string) (proto.Session, bool)
	AttendeeMachine(ctx context.Context, machine string) (ours, online bool)
	AttendeeRow(ctx context.Context, machine, id string) (proto.Session, bool, error)
	LastSeq(ctx context.Context, machine, session string) int
	CanonicalMachine(machine string) string
	MainSession(ctx context.Context) (machine, session string)
	SameMachine(a, b string) bool
	InSpaceRecording(ctx context.Context, rawID string) bool
	ConversationOrigins() (map[string]recordinghost.Origin, bool)
	Notify(ctx context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error)
	NoteCard(ctx context.Context, source string, n assistantwire.Notification, res assistantwire.NotifyResult)
	FeishuPushKeyed(ctx context.Context, machine, session, title, body, key string) error
	ChannelPushTo(ctx context.Context, machine, session, title, body, ref string, took func(id string) bool) (map[string]error, error)
}

// C5c2Assistant is the full backend surface: the reused base plus the four capabilities only the root can supply.
type C5c2Assistant interface {
	C5c2Base
	C5c2Models() *models.Component
	SessionJustMeMarkE(machine, session string) (func(), error)
	EnsureRecordingSourceTodo(ctx context.Context, sourceKey, title, notes, dueDate, priorID string) (db.TodoRow, bool, bool, error)
	PublishRecordingSourceTodo(ctx context.Context, row db.TodoRow) error
}

// c5c2Deps supplies the root-only functions to NewC5c2Assistant.
type c5c2Deps struct {
	Models      func() *models.Component
	JustMeMarkE func(machine, session string) (func(), error)
	EnsureTodo  func(ctx context.Context, sourceKey, title, notes, dueDate, priorID string) (db.TodoRow, bool, bool, error)
	PublishTodo func(ctx context.Context, row db.TodoRow) error
	ReadTurn    func(ctx context.Context, run *channel.Run) (channel.Reading, error)
	RoomOf      func(ctx context.Context, machine, session string) (recording string, ok bool, err error)
	GuestOf     func(ctx context.Context, machine, session string) (tools []string, ok bool, err error)
}

// C5c2Deps is the exported alias of the root dependency functions.
type C5c2Deps = c5c2Deps

type c5c2Assistant struct {
	C5c2Base
	deps c5c2Deps
}

// NewC5c2Assistant adapts an existing recording host surface to the private ports. A nil dependency keeps exactly
// that capability at stable 503 rather than panicking.
func NewC5c2Assistant(base C5c2Base, deps c5c2Deps) any {
	if base == nil {
		return nil
	}
	return &c5c2Assistant{C5c2Base: base, deps: deps}
}

func (a *c5c2Assistant) C5c2Models() *models.Component {
	if a.deps.Models == nil {
		return nil
	}
	return a.deps.Models()
}

func (a *c5c2Assistant) SessionJustMeMarkE(machine, session string) (func(), error) {
	if a.deps.JustMeMarkE == nil {
		return func() {}, nil
	}
	return a.deps.JustMeMarkE(machine, session)
}

func (a *c5c2Assistant) EnsureRecordingSourceTodo(ctx context.Context, sourceKey, title, notes, dueDate, priorID string) (db.TodoRow, bool, bool, error) {
	if a.deps.EnsureTodo == nil {
		return db.TodoRow{}, false, false, ErrHostPortUnavailable
	}
	return a.deps.EnsureTodo(ctx, sourceKey, title, notes, dueDate, priorID)
}

func (a *c5c2Assistant) PublishRecordingSourceTodo(ctx context.Context, row db.TodoRow) error {
	if a.deps.PublishTodo == nil {
		return ErrHostPortUnavailable
	}
	return a.deps.PublishTodo(ctx, row)
}

// HostC5c2Port returns the production backend for the seven private UDS methods.
func (p *Ports) HostC5c2Port() any { return &c5c2Backend{ports: p} }

type c5c2Backend struct {
	ports *Ports
}

func (b *c5c2Backend) assistant() (C5c2Assistant, error) {
	if b == nil || b.ports == nil || b.ports.c5c2 == nil {
		return nil, ErrHostPortUnavailable
	}
	a, ok := b.ports.c5c2.(C5c2Assistant)
	if !ok || a == nil {
		return nil, ErrHostPortUnavailable
	}
	return a, nil
}

func (b *c5c2Backend) AssignedModel(ctx context.Context, req AssignedModelRequest) (assistantwire.ModelCompleteResult, error) {
	a, err := b.assistant()
	if err != nil {
		return assistantwire.ModelCompleteResult{}, err
	}
	purpose, ok := AssignedModelPurpose(req.Slot)
	if !ok {
		return assistantwire.ModelCompleteResult{}, fmt.Errorf("invalid model slot")
	}
	call, err := models.CheckModelCall(req.Input)
	if err != nil {
		return assistantwire.ModelCompleteResult{}, err
	}
	component := a.C5c2Models()
	if component == nil {
		return assistantwire.ModelCompleteResult{}, ErrHostPortUnavailable
	}
	return component.RunModelCall(ctx, purpose, "recording "+req.Slot, "recording "+req.Slot, call)
}

func (b *c5c2Backend) PolicySnapshot(ctx context.Context, _ DomainRef) (PolicySnapshot, error) {
	a, err := b.assistant()
	if err != nil {
		return PolicySnapshot{}, err
	}
	policy := a.MeetingPolicy(ctx)
	out := PolicySnapshot{
		Guard: GuardPolicySnapshot{
			QuietSeconds: int(policy.GuardQuiet / time.Second), LimitSeconds: int(policy.GuardLimit / time.Second),
			AutoEnd: policy.GuardAutoEnd,
		},
		DebugSpeakerImport: policy.SpeakerTurnsImport,
		RoomReadPolicy:     policy.RoomWebRead,
		Glossary:           append([]string{}, policy.Glossary...),
		DayStaging:         DayStagingSnapshot{WindowSeconds: 36 * 60 * 60},
	}
	var upload bool
	if _, err := a.Setting(ctx, settings.RecordingDayAudioUploadKey, &upload); err != nil {
		return PolicySnapshot{}, err
	}
	out.DayStaging.UploadEnabled = upload
	if machine, session := a.MainSession(ctx); machine != "" && session != "" {
		out.Main = &SessionRef{MachineID: machine, SessionID: session}
	}
	if out.Glossary == nil {
		out.Glossary = []string{}
	}
	return out, nil
}

const (
	c5c2OriginFollowup = "meeting_followup"
	c5c2OriginMeeting  = "meeting"
)

// c5c2MeetingSessionID is the deterministic id the legacy writer derives for a meeting part. Reusing it keeps a
// retried creation after a lost answer pointed at the same node conversation.
func c5c2MeetingSessionID(seed, part string) string {
	sum := sha256.Sum256([]byte("persona-meeting:" + part + ":" + strings.ToLower(seed)))
	sum[6], sum[8] = sum[6]&0x0f|0x40, sum[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func (b *c5c2Backend) StartBound(ctx context.Context, req StartBoundRequest) (SessionRef, error) {
	a, err := b.assistant()
	if err != nil {
		return SessionRef{}, err
	}
	switch req.Mode {
	case BoundModeAgent:
		proof, ok := ConsumedOwnerActionFrom(ctx)
		if !ok {
			return SessionRef{}, ErrOwnerActionRequired
		}
		if proof.RecordingID != req.DomainRef.RecordingID || proof.Purpose != db.RecordingOwnerActionPurposeHandoff {
			return SessionRef{}, ErrOwnerActionInvalid
		}
		target := SessionRef{MachineID: proof.MachineID, SessionID: proof.SessionID}
		if !b.agentTargetAllowed(ctx, a, target) {
			return SessionRef{}, ErrBoundTargetForbidden
		}
		return b.sendToBound(ctx, a, req, target, false)
	case BoundModeMain:
		return b.startMain(ctx, a, req)
	case BoundModeFollowup:
		machine, _ := a.MainSession(ctx)
		if machine == "" {
			return SessionRef{}, ErrBoundTargetForbidden
		}
		sess, err := a.StartSignedIn(ctx, assistantwire.StartParams{
			Text: req.Text, Images: req.Images, ClientMsgID: req.ClientMessageID, MachineID: machine,
			Origin: c5c2OriginFollowup, OriginRef: req.DomainRef.RecordingID,
			NewSessionID: c5c2MeetingSessionID(req.DomainRef.RecordingID, "followup"),
		})
		if err != nil {
			return SessionRef{}, err
		}
		return SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID}, nil
	case BoundModeRoom:
		if ref, ok := b.roomTarget(ctx, a, req.DomainRef.RecordingID); ok {
			return b.sendToBound(ctx, a, req, ref, false)
		}
		return SessionRef{}, ErrBoundTargetForbidden
	default:
		return SessionRef{}, ErrBoundTargetForbidden
	}
}

func (b *c5c2Backend) startMain(ctx context.Context, a C5c2Assistant, req StartBoundRequest) (SessionRef, error) {
	machine, main := a.MainSession(ctx)
	if machine == "" {
		return SessionRef{}, ErrBoundTargetForbidden
	}
	if main != "" {
		return b.sendToBound(ctx, a, req, SessionRef{MachineID: machine, SessionID: main}, true)
	}
	// No main conversation yet: mark the deterministic id before the start so a very fast first turn is private to
	// the meeting page, and a lost start answer can be retried under the same id.
	want := c5c2MeetingSessionID(req.DomainRef.RecordingID+":"+req.ClientMessageID, "main")
	undo, err := a.SessionJustMeMarkE(machine, want)
	if err != nil {
		return SessionRef{}, err
	}
	sess, err := a.Start(ctx, assistantwire.StartParams{
		Main: true, Text: req.Text, Images: req.Images, ClientMsgID: req.ClientMessageID,
		MachineID: machine, NewSessionID: want,
	})
	if err != nil {
		if c5c2NotDelivered(err) {
			undo()
		}
		return SessionRef{}, err
	}
	if sess.SessionID != want || !a.SameMachine(sess.MachineID, machine) {
		undo()
		// The node picked its own conversation id: mark that actual turn and leave the mark until it ends.
		_, _ = a.SessionJustMeMarkE(sess.MachineID, sess.SessionID)
	}
	return SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID}, nil
}

func c5c2NodeSendParams(sessionID, text, clientMessageID string, images []proto.Image) map[string]any {
	params := map[string]any{"session_id": sessionID, "text": text, "client_msg_id": clientMessageID}
	if len(images) > 0 {
		params["images"] = images
	}
	return params
}

func (b *c5c2Backend) sendToBound(ctx context.Context, a C5c2Assistant, req StartBoundRequest, target SessionRef,
	justMe bool) (SessionRef, error) {
	params, err := a.SendParams(ctx, assistantwire.SendParams{MachineID: target.MachineID, SessionID: target.SessionID,
		Params: c5c2NodeSendParams(target.SessionID, req.Text, req.ClientMessageID, req.Images)})
	if err != nil {
		return SessionRef{}, err
	}
	undo := func() {}
	if justMe {
		rollback, err := a.SessionJustMeMarkE(target.MachineID, target.SessionID)
		if err != nil {
			return SessionRef{}, err
		}
		undo = rollback
	}
	if err := b.sendBoundOnce(ctx, a, req.DomainRef.RecordingID, req.Mode, target, req.ClientMessageID, params, func() {
		a.UserSpoke(ctx, assistantwire.SessionRef{MachineID: target.MachineID, SessionID: target.SessionID})
	}); err != nil {
		if c5c2NotDelivered(err) {
			undo()
		}
		return SessionRef{}, err
	}
	return target, nil
}

func (b *c5c2Backend) SendBound(ctx context.Context, req SendBoundRequest) (BoundSendResult, error) {
	a, err := b.assistant()
	if err != nil {
		return BoundSendResult{}, err
	}
	if req.Mode == BoundModeAgent {
		proof, ok := ConsumedOwnerActionFrom(ctx)
		if !ok {
			return BoundSendResult{}, ErrOwnerActionRequired
		}
		if proof.RecordingID != req.DomainRef.RecordingID || proof.Purpose != db.RecordingOwnerActionPurposeHandoff ||
			proof.MachineID != req.Target.MachineID || proof.SessionID != req.Target.SessionID {
			return BoundSendResult{}, ErrOwnerActionInvalid
		}
		if !b.agentTargetAllowed(ctx, a, req.Target) {
			return BoundSendResult{}, ErrBoundTargetForbidden
		}
	} else if !b.boundTargetAllowed(ctx, a, req.DomainRef.RecordingID, req.Mode, req.Target) {
		return BoundSendResult{}, ErrBoundTargetForbidden
	}
	params, err := a.SendParams(ctx, assistantwire.SendParams{MachineID: req.Target.MachineID,
		SessionID: req.Target.SessionID,
		Params:    c5c2NodeSendParams(req.Target.SessionID, req.Text, req.ClientMessageID, req.Images)})
	if err != nil {
		return BoundSendResult{State: BoundDeliveryNotSent}, nil
	}
	undo := func() {}
	if req.Mode == BoundModeMain {
		rollback, markErr := a.SessionJustMeMarkE(req.Target.MachineID, req.Target.SessionID)
		if markErr != nil {
			return BoundSendResult{State: BoundDeliveryNotSent}, nil
		}
		undo = rollback
	}
	err = b.sendBoundOnce(ctx, a, req.DomainRef.RecordingID, req.Mode, req.Target, req.ClientMessageID, params, func() {
		a.UserSpoke(ctx, assistantwire.SessionRef{MachineID: req.Target.MachineID, SessionID: req.Target.SessionID})
	})
	if errors.Is(err, ErrRoomTurnSendUnknown) {
		return BoundSendResult{State: BoundDeliveryUnknown}, nil
	}
	if err != nil {
		if c5c2NotDelivered(err) {
			undo()
			return BoundSendResult{State: BoundDeliveryNotSent}, nil
		}
		return BoundSendResult{State: BoundDeliveryUnknown}, nil
	}
	return BoundSendResult{State: BoundDeliverySent}, nil
}

// originFor finds one recording-bound conversation in the origin book. readOK=false means the book could not be
// loaded and the caller must answer unknown/forbidden rather than confirmed absence.
func originFor(a C5c2Assistant, origin, recording string) (ref SessionRef, found, readOK bool) {
	origins, ok := a.ConversationOrigins()
	if !ok {
		return SessionRef{}, false, false
	}
	for session, o := range origins {
		if o.Origin == origin && o.Ref == recording {
			return SessionRef{MachineID: o.Machine, SessionID: session}, true, true
		}
	}
	return SessionRef{}, false, true
}

func (b *c5c2Backend) roomTarget(_ context.Context, a C5c2Assistant, recording string) (SessionRef, bool) {
	ref, found, _ := originFor(a, c5c2OriginMeeting, recording)
	return ref, found
}

// agentTargetAllowed repeats the legacy handoff's static target rules: a computer this Manager carries and can reach,
// a listed non-Persona Agent that takes messages, not in bypass-permissions mode and not closed. Busy agents are
// allowed; a normal owner message queues as it does for the old handoff.
func (b *c5c2Backend) agentTargetAllowed(ctx context.Context, a C5c2Assistant, target SessionRef) bool {
	machine := a.CanonicalMachine(target.MachineID)
	ours, online := a.AttendeeMachine(ctx, machine)
	if !ours || !online {
		return false
	}
	sess, found, err := a.AttendeeRow(ctx, machine, target.SessionID)
	if err != nil || !found || sess.Assistant || sess.PermissionMode == proto.ModeBypass {
		return false
	}
	if sess.IsSubagent && (sess.SourceKind == "" || sess.Capabilities == nil || !sess.Capabilities.Send) {
		return false
	}
	return sess.Status != proto.StatusOffline && sess.Status != proto.StatusInterrupted
}

func (b *c5c2Backend) boundTargetAllowed(ctx context.Context, a C5c2Assistant, recording, mode string, target SessionRef) bool {
	machine, main := a.MainSession(ctx)
	switch mode {
	case BoundModeMain:
		return main != "" && target.SessionID == main &&
			(target.MachineID == machine || a.SameMachine(target.MachineID, machine))
	case BoundModeFollowup:
		if target.SessionID == c5c2MeetingSessionID(recording, "followup") {
			if _, ok := a.Session(ctx, target.MachineID, target.SessionID); ok {
				return true
			}
		}
		ref, found, readOK := originFor(a, c5c2OriginFollowup, recording)
		return readOK && found && ref.SessionID == target.SessionID &&
			(ref.MachineID == target.MachineID || a.SameMachine(ref.MachineID, target.MachineID))
	case BoundModeRoom:
		room, ok := b.roomTarget(ctx, a, recording)
		return ok && target.SessionID == room.SessionID &&
			(target.MachineID == room.MachineID || a.SameMachine(target.MachineID, room.MachineID))
	default:
		return false
	}
}

func (b *c5c2Backend) ResolveBound(ctx context.Context, req ResolveBoundRequest) (ResolveBoundResult, error) {
	a, err := b.assistant()
	if err != nil {
		return ResolveBoundResult{}, err
	}
	if req.Expected != nil {
		if _, ok := a.Session(ctx, req.Expected.MachineID, req.Expected.SessionID); ok {
			return ResolveBoundResult{State: BoundResolveFound, Session: req.Expected}, nil
		}
	}
	ref, found, readOK := originFor(a, c5c2OriginFollowup, req.DomainRef.RecordingID)
	switch {
	case !readOK:
		return ResolveBoundResult{State: BoundResolveUnknown}, nil
	case found:
		return ResolveBoundResult{State: BoundResolveFound, Session: &ref}, nil
	default:
		return ResolveBoundResult{State: BoundResolveAbsent}, nil
	}
}

func (b *c5c2Backend) EnsureSourceTodo(ctx context.Context, req EnsureSourceTodoRequest) (EnsureSourceTodoResult, error) {
	a, err := b.assistant()
	if err != nil {
		return EnsureSourceTodoResult{}, err
	}
	if req.PriorTodoID != "" && !c5c2PriorTodoMatches(req) {
		return EnsureSourceTodoResult{}, ErrSourceTodoBindingInvalid
	}
	key := fmt.Sprintf("%s:%d:%s", req.SourceRef, req.Revision, req.ItemKey)
	row, created, deleted, err := a.EnsureRecordingSourceTodo(ctx, key, req.Title, req.Notes, req.DueDate, req.PriorTodoID)
	if err != nil {
		return EnsureSourceTodoResult{}, err
	}
	if deleted {
		id := row.ID
		if id == "" {
			id = req.PriorTodoID
		}
		if id == "" {
			id = recordingwire.MinutesTodoID(req.SourceRef, req.Revision, req.ItemKey)
		}
		return EnsureSourceTodoResult{ID: id, State: SourceTodoDeleted}, nil
	}
	if err := a.PublishRecordingSourceTodo(ctx, row); err != nil {
		return EnsureSourceTodoResult{}, err
	}
	state := SourceTodoExisting
	if created {
		state = SourceTodoCreated
	}
	return EnsureSourceTodoResult{ID: row.ID, State: state, Item: &SourceTodoItem{
		ID: row.ID, Title: row.Title, Notes: row.Notes, Done: row.DoneAt != nil, DoneAt: row.DoneAt,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}}, nil
}

// c5c2PriorTodoMatches permits claiming only the deterministic id derived from this exact recording, document
// version and action; an arbitrary existing todo can never be attached to a recording source.
func c5c2PriorTodoMatches(req EnsureSourceTodoRequest) bool {
	return req.PriorTodoID == recordingwire.MinutesTodoID(req.SourceRef, req.Revision, req.ItemKey) ||
		req.PriorTodoID == recordingwire.DayRecapTodoID(req.SourceRef, req.Revision, req.ItemKey)
}

func (b *c5c2Backend) Deliver(ctx context.Context, req DeliverRequest) (DeliverResult, error) {
	a, err := b.assistant()
	if err != nil {
		return DeliverResult{}, err
	}
	machine, session := a.MainSession(ctx)
	n := assistantwire.Notification{
		ID: "ntf_recording_" + req.OccurrenceKey, Kind: assistantwire.NotifyPush, Title: req.Title, Body: req.Body,
		DeviceID: machine, SessionID: session, RecordingID: req.RecordingID, Link: req.Link, RelatedKey: req.RelatedKey,
	}
	if req.Kind == DeliverGuard {
		n.Link = "/meetings"
		n.Level = assistantwire.LevelP1
		n.RelatedKey = assistantwire.MeetingReminderKeyPrefix + req.DomainRef.RecordingID
	}
	out := DeliverResult{Results: []DestinationResult{}}
	requested := map[string]bool{}
	for _, destination := range req.Destinations {
		requested[destination] = true
	}
	copiesReleased := !requested[DestinationPhone]
	if requested[DestinationPhone] {
		res, phoneState := b.deliverPhone(ctx, a, req, n)
		out.Results = append(out.Results, phoneState)
		out.Unknown = phoneState.State == "unknown"
		copiesReleased = res.ReleasedForCopy()
	}
	if copiesReleased {
		for _, destination := range req.Destinations {
			switch destination {
			case DestinationFeishu:
				if err := a.FeishuPushKeyed(ctx, "", "", req.Title, c5c2DeliveryBody(req), req.OccurrenceKey+"_"); err != nil {
					out.Results = append(out.Results, DestinationResult{Destination: destination, State: "unknown", Detail: err.Error()})
					out.Unknown = true
				} else {
					out.Results = append(out.Results, DestinationResult{Destination: destination, State: "sent"})
				}
			case DestinationChannels:
				per, err := a.ChannelPushTo(ctx, "", "", req.Title, c5c2DeliveryBody(req), req.RelatedKey, func(string) bool { return false })
				if err != nil {
					out.Results = append(out.Results, DestinationResult{Destination: destination, State: "unknown", Detail: err.Error()})
					out.Unknown = true
					continue
				}
				for ch, chErr := range per {
					if chErr != nil {
						out.Results = append(out.Results, DestinationResult{Destination: destination + ":" + ch, State: "unknown"})
						out.Unknown = true
					}
				}
				out.Results = append(out.Results, DestinationResult{Destination: destination, State: "sent"})
			}
		}
	}
	out.Accepted = true
	return out, nil
}

func (b *c5c2Backend) deliverPhone(ctx context.Context, a C5c2Assistant, req DeliverRequest,
	n assistantwire.Notification) (assistantwire.NotifyResult, DestinationResult) {
	res, err := a.Notify(ctx, n)
	switch {
	case err != nil:
		return res, DestinationResult{Destination: DestinationPhone, State: "unknown", Detail: err.Error()}
	case res.Unknown:
		return res, DestinationResult{Destination: DestinationPhone, State: "unknown"}
	case res.Held || res.Queued:
		a.NoteCard(ctx, c5c2CardSource(req.Kind), n, res)
		return res, DestinationResult{Destination: DestinationPhone, State: "held"}
	case res.OK && res.ReleasedForCopy():
		a.NoteCard(ctx, c5c2CardSource(req.Kind), n, res)
		return res, DestinationResult{Destination: DestinationPhone, State: "sent"}
	case res.OK:
		return res, DestinationResult{Destination: DestinationPhone, State: "sent"}
	default:
		return res, DestinationResult{Destination: DestinationPhone, State: "refused", Detail: res.Reason}
	}
}

func c5c2DeliveryBody(req DeliverRequest) string {
	if req.Link == "" {
		return req.Body
	}
	return req.Body + "\n" + req.Link
}

func c5c2CardSource(kind string) string {
	if kind == DeliverDayRecap {
		return "day_recap"
	}
	return "minutes_ready"
}

func c5c2NotDelivered(err error) bool {
	// ErrDropped also matches ErrClosed, but means the write may have reached the peer. Only an explicit pre-write
	// refusal is safe to roll back: a mid-flight disconnect, node_closed or timeout leaves the turn outcome unknown.
	if errors.Is(err, rpc.ErrDropped) {
		return false
	}
	if errors.Is(err, rpc.ErrNotSent) || errors.Is(err, assistantwire.ErrNoDevice) {
		return true
	}
	var re *rpc.Error
	return errors.As(err, &re) && (re.Code == assistantwire.CodeBadRequest ||
		re.Code == assistantwire.CodeMachineOffline)
}
