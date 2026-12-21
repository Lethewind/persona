package proto

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// HubEventType names a WebSocket message the hub sends the apps from its own state (typed core plan P7, #15397). Each
// constant has its struct, below or (when its payload is the hub's own type) in internal/hub/hub_events.go; the hub's
// hubMessageTypes lists every one (TestBroadcastTypes).
type HubEventType string

const (
	MachinesEventType            HubEventType = "machines"
	SessionsEventType            HubEventType = "sessions"
	SessionsListEventType        HubEventType = "sessions_list"
	InteractionEventType         HubEventType = "interaction"
	InteractionResolvedEventType HubEventType = "interaction_resolved"
	RevsEventType                HubEventType = "revs"
	ConversationDeletedEventType HubEventType = "conversation_deleted"
	HubRestartingEventType       HubEventType = "hub_restarting"
	FleetEventType               HubEventType = "fleet"
	HubUpdateEventType           HubEventType = "hub_update"
	BroadcastResyncEventType     HubEventType = "broadcast_resync"
)

// HubEventTypes lists every HubEventType, in a fixed order.
var HubEventTypes = []HubEventType{
	MachinesEventType, SessionsEventType, SessionsListEventType, InteractionEventType, InteractionResolvedEventType,
	RevsEventType, ConversationDeletedEventType, HubRestartingEventType, FleetEventType, HubUpdateEventType,
	ReadSettingsEventType, BroadcastResyncEventType,
}

// Valid reports whether t is one of HubEventTypes.
func (t HubEventType) Valid() bool {
	for _, known := range HubEventTypes {
		if t == known {
			return true
		}
	}
	return false
}

// HubEvent is a typed message the hub broadcasts or sends one app. The fields of every event below are declared in
// the alphabetical order of their JSON names, so the bytes match what the hub sent as a map[string]any before.
type HubEvent interface {
	HubEventType() HubEventType
}

// MachinesEvent is the whole machine list ({"type":"machines"}).
type MachinesEvent struct {
	Machines []Machine    `json:"machines"`
	Type     HubEventType `json:"type"`
}

// NewMachinesEvent is the machines message for list.
func NewMachinesEvent(list []Machine) MachinesEvent {
	return MachinesEvent{Machines: list, Type: MachinesEventType}
}

func (MachinesEvent) HubEventType() HubEventType { return MachinesEventType }

// SessionsEvent is one machine's whole session list, for an app that takes neither deltas nor pages.
type SessionsEvent struct {
	MachineID wireids.MachineID `json:"machine_id"`
	Sessions  []Session         `json:"sessions"`
	Type      HubEventType      `json:"type"`
}

// NewSessionsEvent is the sessions message for machine's list.
func NewSessionsEvent(machine wireids.MachineID, list []Session) SessionsEvent {
	return SessionsEvent{MachineID: machine, Sessions: list, Type: SessionsEventType}
}

func (SessionsEvent) HubEventType() HubEventType { return SessionsEventType }

// SessionsListEvent tells a paginated subscriber the session list's revision; it carries no rows.
type SessionsListEvent struct {
	Revision string       `json:"revision"`
	Type     HubEventType `json:"type"`
}

// NewSessionsListEvent is the sessions_list notice for revision.
func NewSessionsListEvent(revision string) SessionsListEvent {
	return SessionsListEvent{Revision: revision, Type: SessionsListEventType}
}

func (SessionsListEvent) HubEventType() HubEventType { return SessionsListEventType }

// InteractionEvent is a pending card the apps show.
type InteractionEvent struct {
	Interaction Interaction  `json:"interaction"`
	Type        HubEventType `json:"type"`
}

// NewInteractionEvent is the interaction message for ix.
func NewInteractionEvent(ix Interaction) InteractionEvent {
	return InteractionEvent{Interaction: ix, Type: InteractionEventType}
}

func (InteractionEvent) HubEventType() HubEventType { return InteractionEventType }

// HubEventInteraction is the card the message carries, for the hub's elicitation and approval-mirror fences.
func (e InteractionEvent) HubEventInteraction() Interaction { return e.Interaction }

// InteractionResolvedEvent withdraws a card. It carries the card's created_at whenever the hub knows it, so a client
// can ignore an earlier resolution arriving after a same-ID replacement; a zero time (a legacy withdrawal) is left out.
// A card the assistant answered also says so (answered_by), why (reason) and with what (answers, where "Change answer"
// starts from); answer_delivery says the answer is still on its way.
type InteractionResolvedEvent struct {
	AnswerDelivery string                `json:"answer_delivery,omitempty"`
	AnsweredBy     string                `json:"answered_by,omitempty"`
	Answers        map[string]string     `json:"answers,omitempty"`
	CreatedAt      time.Time             `json:"created_at,omitzero"`
	ID             wireids.InteractionID `json:"id"`
	Reason         string                `json:"reason,omitempty"`
	Type           HubEventType          `json:"type"`
}

// NewInteractionResolvedEvent is the interaction_resolved message for ix.
func NewInteractionResolvedEvent(ix Interaction) InteractionResolvedEvent {
	return InteractionResolvedEvent{CreatedAt: ix.CreatedAt, ID: wireids.InteractionID(ix.ID), Type: InteractionResolvedEventType}
}

func (InteractionResolvedEvent) HubEventType() HubEventType { return InteractionResolvedEventType }

// RevsEvent gives every app one machine's new session revisions, so it can pull a session before it is opened.
type RevsEvent struct {
	MachineID wireids.MachineID `json:"machine_id"`
	Revs      map[string]int64  `json:"revs"`
	Type      HubEventType      `json:"type"`
}

// NewRevsEvent is the revs message for machine.
func NewRevsEvent(machine wireids.MachineID, revs map[string]int64) RevsEvent {
	return RevsEvent{MachineID: machine, Revs: revs, Type: RevsEventType}
}

func (RevsEvent) HubEventType() HubEventType { return RevsEventType }

// ConversationDeletedEvent says a conversation was deleted; it also stands in for that conversation's events the
// event log still holds.
type ConversationDeletedEvent struct {
	MachineID wireids.MachineID `json:"machine_id"`
	SessionID wireids.SessionID `json:"session_id"`
	Type      HubEventType      `json:"type"`
}

// NewConversationDeletedEvent is the conversation_deleted message for machine's session.
func NewConversationDeletedEvent(machine wireids.MachineID, session wireids.SessionID) ConversationDeletedEvent {
	return ConversationDeletedEvent{MachineID: machine, SessionID: session, Type: ConversationDeletedEventType}
}

func (ConversationDeletedEvent) HubEventType() HubEventType { return ConversationDeletedEventType }

// HubRestartingEvent tells the apps the hub is restarting and roughly when it is back.
type HubRestartingEvent struct {
	BackInMS int64        `json:"back_in_ms"`
	Type     HubEventType `json:"type"`
}

// NewHubRestartingEvent is the hub_restarting message for a restart expected to take backIn.
func NewHubRestartingEvent(backIn time.Duration) HubRestartingEvent {
	return HubRestartingEvent{BackInMS: backIn.Milliseconds(), Type: HubRestartingEventType}
}

func (HubRestartingEvent) HubEventType() HubEventType { return HubRestartingEventType }

// BroadcastResyncEvent tells connected apps that a manager's broadcast queue overflowed and the event stream rotated.
type BroadcastResyncEvent struct {
	Dropped int64        `json:"dropped"`
	Manager string       `json:"manager,omitempty"`
	Reason  string       `json:"reason,omitempty"`
	Type    HubEventType `json:"type"`
}

// NewBroadcastResyncEvent is the broadcast_resync message for an overflow from manager.
func NewBroadcastResyncEvent(manager string, dropped int64, reason string) BroadcastResyncEvent {
	return BroadcastResyncEvent{Dropped: dropped, Manager: manager, Reason: reason, Type: BroadcastResyncEventType}
}

func (BroadcastResyncEvent) HubEventType() HubEventType { return BroadcastResyncEventType }
