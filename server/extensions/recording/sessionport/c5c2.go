package sessionport

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Wave C5c2 private session-UDS methods. They mirror the host's typed
// contracts (meetingbook/c5c2_contracts.go and extmgr/session_c5c2.go) with
// the same closed JSON vocabulary. The request structs stay unexported with
// exported aliases so the extension's record ratchet sees no new exported
// domain record.

const (
	pathAssignedModel = "/session/assigned-model"
	pathBoundStart    = "/session/bound/start"
	pathBoundSend     = "/session/bound/send"
	pathBoundResolve  = "/session/bound/resolve"
	pathSourceTodo    = "/session/source-todo/ensure"
	pathDeliver       = "/session/deliver"
)

// Model slot constants fixed by the host.
const (
	ModelSlotMinutes  = "minutes"
	ModelSlotCompress = "compress"
	ModelSlotTitle    = "title"
	ModelSlotAnswer   = "answer"
)

// Bound session modes.
const (
	BoundModeMain     = "main"
	BoundModeRoom     = "room"
	BoundModeFollowup = "followup"
	BoundModeAgent    = "agent"
)

// Resolve states.
const (
	BoundResolveFound   = "found"
	BoundResolveAbsent  = "absent"
	BoundResolveUnknown = "unknown"
)

// Send states.
const (
	BoundDeliverySent    = "sent"
	BoundDeliveryNotSent = "not_sent"
	BoundDeliveryUnknown = "unknown"
)

// Source todo states.
const (
	SourceTodoCreated  = "created"
	SourceTodoExisting = "existing"
	SourceTodoDeleted  = "deleted"
)

// Delivery kinds and destinations.
const (
	DeliverMinutes       = "minutes"
	DeliverMinutesFailed = "minutes_failed"
	DeliverDayRecap      = "day_recap"
	DeliverGuard         = "guard"

	DestinationPhone    = "phone"
	DestinationFeishu   = "feishu"
	DestinationChannels = "channels"
)

type modelContentPart struct {
	Type        string `json:"type"`
	Text        string `json:"text,omitempty"`
	MimeType    string `json:"mime_type,omitempty"`
	ImageBase64 string `json:"image_base64,omitempty"`
}

// ModelContentPart is one structured model content block.
type ModelContentPart = modelContentPart

type modelMessage struct {
	Role    string             `json:"role"`
	Content string             `json:"content,omitempty"`
	Parts   []ModelContentPart `json:"parts,omitempty"`
}

// ModelMessage is one model turn.
type ModelMessage = modelMessage

type modelCandidate struct {
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
}

// ModelCandidate is one candidate model entry.
type ModelCandidate = modelCandidate

// ModelCompleteInput mirrors assistantwire.ModelCompleteParams fields the host
// accepts. Models and Candidates are omitted when empty; the host refuses any
// override, so callers should leave them empty.
type modelCompleteInput struct {
	CacheSystem    bool            `json:"cache_system,omitempty"`
	System         string          `json:"system,omitempty"`
	Messages       []ModelMessage  `json:"messages"`
	MaxTokens      int             `json:"max_tokens,omitempty"`
	Temperature    *float64        `json:"temperature,omitempty"`
	JSONSchema     json.RawMessage `json:"json_schema,omitempty"`
	TimeoutSeconds int             `json:"timeout_seconds,omitempty"`
	Label          string          `json:"label,omitempty"`
}

// ModelCompleteInput is the assigned model completion input.
type ModelCompleteInput = modelCompleteInput

type assignedModelRequest struct {
	Slot  string             `json:"slot"`
	Input ModelCompleteInput `json:"input"`
}

type modelUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	Requests                 int `json:"requests"`
}

type modelCompleteResult struct {
	Text       string          `json:"text"`
	JSON       json.RawMessage `json:"json,omitempty"`
	Model      string          `json:"model"`
	StopReason string          `json:"stop_reason"`
	Usage      modelUsage      `json:"usage"`
}

// ModelCompleteResult is the assigned completion result.
type ModelCompleteResult = modelCompleteResult

type sessionRef struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
}

// SessionRef is one conversation coordinate.
type SessionRef = sessionRef

type startBoundRequest struct {
	DomainRef       domainRef    `json:"domain_ref"`
	Mode            string       `json:"mode"`
	ClientMessageID string       `json:"client_message_id"`
	Text            string       `json:"text"`
	Images          []imageInput `json:"images,omitempty"`
	OwnerActionRef  string       `json:"owner_action_ref,omitempty"`
}

// StartBoundRequest asks the host to start or send into a bound conversation.
type StartBoundRequest = startBoundRequest

// imageInput is the wire image shape accepted by the host session port.
type imageInput struct {
	Mime string `json:"mime"`
	Data string `json:"data"`
}

// Image is one base64 image in a bound send.
type Image = imageInput

type domainRef struct {
	RecordingID string `json:"recording_id"`
}

// DomainRef names a recording.
type DomainRef = domainRef

type sendBoundRequest struct {
	DomainRef       domainRef    `json:"domain_ref"`
	Target          SessionRef   `json:"target"`
	Mode            string       `json:"mode"`
	ClientMessageID string       `json:"client_message_id"`
	Text            string       `json:"text"`
	Images          []imageInput `json:"images,omitempty"`
	OwnerActionRef  string       `json:"owner_action_ref,omitempty"`
}

// SendBoundRequest sends into a bound conversation.
type SendBoundRequest = sendBoundRequest

type boundSendResult struct {
	State string `json:"state"`
}

// BoundSendResult reports a send delivery classification.
type BoundSendResult = boundSendResult

type resolveBoundRequest struct {
	DomainRef DomainRef   `json:"domain_ref"`
	Expected  *SessionRef `json:"expected,omitempty"`
}

// ResolveBoundRequest asks whether a recording's bound conversation exists.
type ResolveBoundRequest = resolveBoundRequest

type resolveBoundResult struct {
	State   string      `json:"state"`
	Session *SessionRef `json:"session,omitempty"`
}

// ResolveBoundResult reports the lookup answer.
type ResolveBoundResult = resolveBoundResult

type ensureSourceTodoRequest struct {
	SourceRef   string `json:"source_ref"`
	Revision    int    `json:"revision"`
	ItemKey     string `json:"item_key"`
	Title       string `json:"title"`
	Notes       string `json:"notes,omitempty"`
	DueDate     string `json:"due_date,omitempty"`
	PriorTodoID string `json:"prior_todo_id,omitempty"`
}

// EnsureSourceTodoRequest asks the host to claim or create a source to-do.
type EnsureSourceTodoRequest = ensureSourceTodoRequest

type sourceTodoItem struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Notes     string     `json:"notes"`
	Done      bool       `json:"done"`
	DoneAt    *time.Time `json:"done_at,omitempty"`
	DueDate   string     `json:"due_date,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// SourceTodoItem is the bounded to-do view.
type SourceTodoItem = sourceTodoItem

type ensureSourceTodoResult struct {
	ID    string          `json:"id"`
	Item  *SourceTodoItem `json:"item,omitempty"`
	State string          `json:"state"`
}

// EnsureSourceTodoResult is the source to-do answer.
type EnsureSourceTodoResult = ensureSourceTodoResult

type deliverRequest struct {
	Kind          string    `json:"kind"`
	OccurrenceKey string    `json:"occurrence_key"`
	Destinations  []string  `json:"destinations"`
	DomainRef     DomainRef `json:"domain_ref"`
	RecordingID   string    `json:"recording_id,omitempty"`
	Link          string    `json:"link,omitempty"`
	RelatedKey    string    `json:"related_key,omitempty"`
	Title         string    `json:"title"`
	Body          string    `json:"body"`
}

// DeliverRequest asks the host to run its existing delivery semantics.
type DeliverRequest = deliverRequest

type destinationResult struct {
	Destination string `json:"destination"`
	State       string `json:"state"`
	Detail      string `json:"detail,omitempty"`
}

// DestinationResult is one destination's settled outcome.
type DestinationResult = destinationResult

type deliverResult struct {
	Accepted bool                `json:"accepted"`
	Unknown  bool                `json:"unknown"`
	Results  []DestinationResult `json:"results"`
}

// DeliverResult is the aggregate delivery receipt.
type DeliverResult = deliverResult

// AssignedModel runs one completion on a host-fixed model slot.
func (c *Client) AssignedModel(ctx context.Context, slot string, input ModelCompleteInput) (ModelCompleteResult, error) {
	var out ModelCompleteResult
	if input.Messages == nil {
		input.Messages = []ModelMessage{}
	}
	err := c.call(ctx, pathAssignedModel, assignedModelRequest{Slot: slot, Input: input}, &out)
	return out, err
}

// StartBound starts or sends into a host-bound conversation.
func (c *Client) StartBound(ctx context.Context, req StartBoundRequest) (SessionRef, error) {
	var out SessionRef
	err := c.call(ctx, pathBoundStart, req, &out)
	return out, err
}

// SendBound sends into an existing bound conversation.
func (c *Client) SendBound(ctx context.Context, req SendBoundRequest) (BoundSendResult, error) {
	var out BoundSendResult
	err := c.call(ctx, pathBoundSend, req, &out)
	return out, err
}

// ResolveBound asks whether a recording's bound follow-up exists.
func (c *Client) ResolveBound(ctx context.Context, req ResolveBoundRequest) (ResolveBoundResult, error) {
	var out ResolveBoundResult
	err := c.call(ctx, pathBoundResolve, req, &out)
	return out, err
}

// EnsureSourceTodo claims or creates one confirmed source to-do.
func (c *Client) EnsureSourceTodo(ctx context.Context, req EnsureSourceTodoRequest) (EnsureSourceTodoResult, error) {
	var out EnsureSourceTodoResult
	err := c.call(ctx, pathSourceTodo, req, &out)
	return out, err
}

// Deliver runs the host's existing notification and channel delivery.
func (c *Client) Deliver(ctx context.Context, req DeliverRequest) (DeliverResult, error) {
	var out DeliverResult
	err := c.call(ctx, pathDeliver, req, &out)
	return out, err
}

// PolicyGuardSnapshot exposes the guard policy snapshot fields.
type PolicyGuardSnapshot = policyGuardSnapshot

// pathRoomTurnResult is the narrow read-only result port for a room turn.
// The Core side (Wave C5d) is the owner of this seam: it returns the room
// conversation's final reply text, its turn error and validated sources for
// one sent client message id. When the current host does not expose the port
// the call fails closed and the extension records no_answer rather than
// fabricating a room reply from meeting material.
const pathRoomTurnResult = "/session/room/turn/result"

type roomTurnRequest struct {
	DomainRef       DomainRef  `json:"domain_ref"`
	Target          SessionRef `json:"target"`
	ClientMessageID string     `json:"client_message_id"`
}

// RoomTurnRequest asks the host for the settled result of one room turn.
type RoomTurnRequest = roomTurnRequest

type roomTurnSource struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
	When string `json:"when,omitempty"`
}

// RoomTurnSource is one answer source returned by the room turn result.
type RoomTurnSource = roomTurnSource

type roomTurnResult struct {
	Text            string           `json:"text"`
	TurnError       string           `json:"turn_error,omitempty"`
	OwnerActionable bool             `json:"owner_actionable,omitempty"`
	Sources         []RoomTurnSource `json:"sources,omitempty"`
}

// RoomTurnResult is the narrow room turn result contract.
type RoomTurnResult = roomTurnResult

// RoomTurnResultReader is the narrow read abstraction for a settled room turn.
// The concrete *Client implements it against the Wave C5d Core port; tests and
// future hosts may provide their own implementation.
type RoomTurnResultReader interface {
	ReadRoomTurn(ctx context.Context, req RoomTurnRequest) (RoomTurnResult, error)
}

var _ RoomTurnResultReader = (*Client)(nil)

// IsRoomTurnPending reports the host's explicit "not settled yet" answer. Other read failures stay failures and
// must not be treated as permission to invent a material answer.
func IsRoomTurnPending(err error) bool {
	var bridge *Error
	return errors.As(err, &bridge) && bridge.status == 409 && bridge.code == "turn_pending"
}

// ReadRoomTurn reads the final reply, turn error and sources of one room
// turn. It is the extension-side abstraction for the Core Wave C5d port.
func (c *Client) ReadRoomTurn(ctx context.Context, req RoomTurnRequest) (RoomTurnResult, error) {
	var out RoomTurnResult
	err := c.call(ctx, pathRoomTurnResult, req, &out)
	return out, err
}
