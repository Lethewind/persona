package assistantwire

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// What comes from the nodes is the manager's (docs/server/machines.md "Who handles computer events"): it creates and answers the
// interactions, works out each Agent's state, decides the pushes and the Live Activity's content, runs the nodes' MCP
// tools and keeps the machines' monitoring. The hub shows and delivers what it reports: the session lists, the
// pending interactions and the fleet (kept while the manager is away), and the pushes (APNs, the relay, the apps'
// notify events).

// Manager → hub, one way.
const (
	// EventFleetSessions is a machine's whole session list as the apps get it (FleetSessions).
	EventFleetSessions = "fleet.sessions"
	// EventFleetSessionsPatch is the change to a machine's last list (FleetSessionsPatch), sent to a hub whose
	// hello says SessionsPatch.
	EventFleetSessionsPatch = "fleet.sessions_patch"
	// EventFleetArchived is a machine's archived rows (FleetArchived), to a hub whose hello says Hello.ArchivedApart:
	// the rows of the machine's list that are archived (proto.Session.Archived, not the assistant's), which the apps
	// never see. EventFleetSessions then leaves them out. Told when they change, and once per machine after each
	// handshake; the hub reads them wherever it read the manager's list, except what the apps get (#6836).
	EventFleetArchived = "fleet.archived"
	// EventFleetArchivedPatch is an incremental add/update/remove patch against a machine's last complete
	// EventFleetArchived baseline (FleetArchivedPatch), sent to a hub whose hello says Hello.ArchivedPatch.
	EventFleetArchivedPatch = "fleet.archived_patch"
	// EventFleetInteraction is a pending interaction that is new or shown again (FleetInteraction).
	EventFleetInteraction = "fleet.interaction"
	// EventFleetResolved is an interaction that is over (FleetResolved).
	EventFleetResolved = "fleet.interaction_resolved"
	// EventFleetInteractions is every pending interaction (FleetInteractions): after each handshake, the hub's list
	// replaced by it.
	EventFleetInteractions = "fleet.interactions"
	// EventFleetLive is the Live Activity's content and the island's numbers (FleetLive), when they change.
	EventFleetLive = "fleet.live"
)

// Hub → manager, one way.
const (
	// EventFleetSessionsResync asks for a fresh whole list after a delivery gap.
	EventFleetSessionsResync = "fleet.sessions_resync"
	// EventFleetArchivedResync asks for a machine's whole archived list after an archived patch did not apply.
	EventFleetArchivedResync = "fleet.archived_resync"
	// EventClients is what the hub's connected apps can take now (Clients), after every change.
	EventClients = "fleet.clients"
	// EventMutes is the muted spaces / agents (FleetMutes), the hub's: once after each handshake (on the manager's
	// first word: they are in the hello's answer too, Hello.Mutes) and whenever the user changes them.
	EventMutes = "fleet.mutes"
	// EventPins is the pinned spaces / agents (FleetPins), the hub's: once after each handshake (on the manager's
	// first word: they are in the hello's answer too, Hello.Pins) and whenever the user changes them (#18806).
	EventPins = "fleet.pins"
	// EventDeletedSessions is the hub's session deletion notes (FleetDeletedSessions, settings sessions.deleted):
	// once after each handshake (on the manager's first word: they are in the hello's answer too, Hello.DeletedSessions)
	// and whenever the owner deletes a session or machine ownership changes (#21216).
	EventDeletedSessions = "fleet.deleted_sessions"
	// EventSeen: an app looked at a session (its WebSocket's seen) (FleetSeen).
	EventSeen = "fleet.seen"
	// EventInteractionSeen: an app displayed a pending interaction card to the user (FleetInteractionSeen).
	EventInteractionSeen = "fleet.interaction_seen"
	// EventPhoneToolsChanged notifies managers that the hub's phone tool catalog changed so their
	// event-invalidated phonetools caches invalidate immediately.
	EventPhoneToolsChanged = "fleet.phone_tools_changed"
	// EventDevicesChanged notifies managers that the hub's device inventory (machines, phone_online,
	// or client apps) changed so their event-invalidated devicelist caches invalidate immediately.
	EventDevicesChanged = "fleet.devices_changed"
)

// The hub's apps the manager calls for what is still the hub's to run (app.call).
const (
	// AppPhone is the phone's own MCP tools: listing them and running one on a connected phone (waking it first).
	AppPhone   = "phone"
	PhoneTools = "phone.tools" // {} → {tools}
	PhoneCall  = "phone.call"  // {name, args, call_id?, machine_id?} → proto.ToolResult
)

// InteractionsOwnerAction has the manager's channels take the owner action they handed over with a channel's press or
// message, for the card the assistant is about to answer with it in channel ({interaction_id, action, channel, kind}
// → {}, kind the card's in the queue; an error: refused).
// Answered in the manager's process (internal/extmgr channels_bus.go).
const InteractionsOwnerAction = "interactions.owner_action"

// MethodFleetSessionLookup reads one public session missing from the hub's index.
const MethodFleetSessionLookup = "fleet.session_lookup"

var FleetSessionLookupMethod = buswire.Method[FleetSessionLookupParams, FleetSessionLookupResult]{Name: MethodFleetSessionLookup}

type FleetSessionLookupParams struct {
	MachineID wireids.MachineID `json:"machine_id"`
	SessionID wireids.SessionID `json:"session_id"`
}

// Archived identifies an Agent row that requires include_archived.
type FleetSessionLookupResult struct {
	Session  *proto.Session `json:"session,omitempty"`
	Found    bool           `json:"found"`
	Archived bool           `json:"archived,omitempty"`
}

// MethodFleetAsk is a card one of the hub's own features asks the user (a mail send, Cua's apps, persona_settings):
// {interaction} → proto.Resolution, when it is answered, expires or the call ends.
const MethodFleetAsk = "fleet.ask"

// FleetAskMethod waits for the owner to answer the hub's interaction.
var FleetAskMethod = buswire.Method[FleetAskParams, proto.Resolution]{Name: MethodFleetAsk}

// FleetAskParams carries the interaction to show to the owner.
type FleetAskParams struct {
	Interaction proto.Interaction `json:"interaction"`
}

// MethodFleetAskPrepared is the hub's retained settings operation:
// {interaction, replacement} → approval.Outcome. The executable handle stays in
// the hub; only its random interaction ID crosses the bus.
const MethodFleetAskPrepared = "fleet.ask_prepared"

// MethodFleetApprovalApply consumes that hub handle once after a fresh owner
// Allow. Resolution.Values travels only on this trusted manager/hub call.
const MethodFleetApprovalApply = "fleet.approval_apply"

// MethodFleetApprovalDiscard releases a handle without applying it.
const MethodFleetApprovalDiscard = "fleet.approval_discard"

var (
	FleetApprovalApplyMethod   = buswire.Method[FleetApprovalApply, FleetApprovalApplyResult]{Name: MethodFleetApprovalApply}
	FleetApprovalDiscardMethod = buswire.Method[FleetApprovalDiscard, FleetApprovalDiscardResult]{Name: MethodFleetApprovalDiscard}
)

// FleetApprovalDiscardStatus is the terminal status of a discarded prepared approval.
// A value this side does not know keeps its raw string and is not Valid.
type FleetApprovalDiscardStatus string

const (
	FleetApprovalDiscardStatusApproved  FleetApprovalDiscardStatus = "approved"
	FleetApprovalDiscardStatusCancelled FleetApprovalDiscardStatus = "cancelled"
	FleetApprovalDiscardStatusCovered   FleetApprovalDiscardStatus = "covered"
	FleetApprovalDiscardStatusDenied    FleetApprovalDiscardStatus = "denied"
	FleetApprovalDiscardStatusDismissed FleetApprovalDiscardStatus = "dismissed"
	FleetApprovalDiscardStatusExpired   FleetApprovalDiscardStatus = "expired"
	FleetApprovalDiscardStatusFailed    FleetApprovalDiscardStatus = "failed"
	FleetApprovalDiscardStatusReplaced  FleetApprovalDiscardStatus = "replaced"
	FleetApprovalDiscardStatusResolved  FleetApprovalDiscardStatus = "resolved"
	FleetApprovalDiscardStatusStale     FleetApprovalDiscardStatus = "stale"
)

// FleetApprovalDiscardStatuses are the values of FleetApprovalDiscardStatus, in order.
var FleetApprovalDiscardStatuses = []FleetApprovalDiscardStatus{
	FleetApprovalDiscardStatusApproved,
	FleetApprovalDiscardStatusCancelled,
	FleetApprovalDiscardStatusCovered,
	FleetApprovalDiscardStatusDenied,
	FleetApprovalDiscardStatusDismissed,
	FleetApprovalDiscardStatusExpired,
	FleetApprovalDiscardStatusFailed,
	FleetApprovalDiscardStatusReplaced,
	FleetApprovalDiscardStatusResolved,
	FleetApprovalDiscardStatusStale,
}

// Valid reports whether s is one of FleetApprovalDiscardStatuses.
func (s FleetApprovalDiscardStatus) Valid() bool {
	switch s {
	case FleetApprovalDiscardStatusApproved,
		FleetApprovalDiscardStatusCancelled,
		FleetApprovalDiscardStatusCovered,
		FleetApprovalDiscardStatusDenied,
		FleetApprovalDiscardStatusDismissed,
		FleetApprovalDiscardStatusExpired,
		FleetApprovalDiscardStatusFailed,
		FleetApprovalDiscardStatusReplaced,
		FleetApprovalDiscardStatusResolved,
		FleetApprovalDiscardStatusStale:
		return true
	}
	return false
}

type FleetApprovalApply struct {
	InteractionID wireids.InteractionID `json:"interaction_id"`
	Resolution    proto.Resolution      `json:"resolution"`
	// Autonomous is set only by a manager whose orchestration_policy is "autonomous"
	// for a trusted internal session chain applying a non-sensitive hub setting without a card.
	Autonomous bool `json:"autonomous,omitempty"`
}

type FleetApprovalApplyResult struct {
	Text  string `json:"text"`
	Stale bool   `json:"stale,omitempty"`
}

type FleetApprovalDiscard struct {
	InteractionID wireids.InteractionID      `json:"interaction_id"`
	Status        FleetApprovalDiscardStatus `json:"status"`
}
type FleetApprovalDiscardResult struct {
	OK bool `json:"ok"`
}

// ElicitationHeader marks an app's request the hub relays to the manager as coming from an app that takes MCP
// elicitations ("1"): the interaction history keeps them out otherwise.
const ElicitationHeader = "X-Persona-Elicitation"

// FleetSessions is EventFleetSessions' params. Muted are the sessions whose pushes are off. Spaces are the spaces of
// the Agents list on the machine in the manager's order (CapabilitySessionsSpaceOrder), none when no Agent there runs;
// an older manager sends none.
type FleetSessions struct {
	MachineID wireids.MachineID `json:"machine_id"`
	Sessions  []proto.Session   `json:"sessions"`
	Muted     []string          `json:"muted,omitempty"`
	Spaces    []FleetSpace      `json:"spaces,omitempty"`
	// Incomplete is true when the machine's physical session list is missing one or more sources (such as an unlisted
	// runtime or unavailable Codex home). Hubs merge listed rows without evicting previously known sessions until a
	// complete snapshot arrives.
	Incomplete bool `json:"incomplete,omitempty"`
	// TodosTold are the to-dos of these rows and of the computer's pending cards that extensions may be told of by name,
	// by id in order. Any other is not named to them, and none is when a manager does not say.
	TodosTold []wireids.TodoID `json:"todos_told,omitempty"`
}

// FleetSessionsEnvelopeBytes is the size of the bus event line around FleetSessions params. A patch must rebuild
// a list that fits in the same bus budget as a whole event.
const FleetSessionsEnvelopeBytes = len("{\"event\":\"" + EventFleetSessions + "\",\"params\":}\n")

// FleetSessionsPage transfers the original FleetSessions JSON, including metadata. An empty data
// field offers a revision (SHA-256 of the JSON). Attempt increases on each offer in a handshake.
type FleetSessionsPage struct {
	MachineID wireids.MachineID `json:"machine_id"`
	Revision  string            `json:"revision"`
	Attempt   uint64            `json:"attempt"`
	Size      int               `json:"size"`
	Offset    int               `json:"offset"`
	Data      []byte            `json:"data"`
}

// FleetSessionsProgress acknowledges contiguous bytes. Next == Size means the list was applied.
type FleetSessionsProgress struct {
	Next int `json:"next"`
}

const MethodFleetSessionsPage = "fleet.sessions_page"

// Bound the one unfinished revision per machine independently of the per-frame bus limit.
const MaxFleetSessionsBytes = 256 << 20

var FleetSessionsPageMethod = buswire.Method[FleetSessionsPage, FleetSessionsProgress]{Name: MethodFleetSessionsPage}

// FleetSessionsPatch counts patches since the last whole list in Base (zero for the first patch). Rows contains
// the original JSON of changed or new rows. Order, when present, replaces the whole order and drops unlisted ids.
// Muted, Spaces and TodosTold replace their whole fields when present, with an empty array clearing the field.
type FleetSessionsPatch struct {
	MachineID wireids.MachineID                     `json:"machine_id"`
	Base      *int                                  `json:"base"`
	Rows      map[wireids.SessionID]FleetSessionRow `json:"rows"`
	Order     *[]wireids.SessionID                  `json:"order,omitempty"`
	Muted     *[]string                             `json:"muted,omitempty"`
	Spaces    *[]FleetSpace                         `json:"spaces,omitempty"`
	TodosTold *[]wireids.TodoID                     `json:"todos_told,omitempty"`
}

// FleetSessionRow is one row of a FleetSessions list (a proto.Session) as the manager encoded it. The hub splices it
// into the list it keeps without decoding it, so its bytes reach the apps unchanged.
type FleetSessionRow json.RawMessage

func (v FleetSessionRow) MarshalJSON() ([]byte, error) { return json.RawMessage(v).MarshalJSON() }
func (v *FleetSessionRow) UnmarshalJSON(raw []byte) error {
	return (*json.RawMessage)(v).UnmarshalJSON(raw)
}

// FleetSessionsResync is EventFleetSessionsResync's params.
type FleetSessionsResync struct {
	MachineID wireids.MachineID `json:"machine_id"`
}

// FleetSpace is one space of a machine's Agents list where the manager ordered it (docs/protocol/agent-states.md
// "Space order"): Group is its rows' group attribute (space_id, else workspace_id; "" for the machine's Agents in no
// space), which the list's space= filter takes with the machine's id. Key is where it goes among every computer's
// spaces, lower first, compared byte by byte: the hub orders the spaces of several computers and managers by it and
// reads nothing else in it.
type FleetSpace struct {
	Group string `json:"group"`
	Key   string `json:"key"`
}

// FleetArchived is EventFleetArchived's params: all of the machine's archived rows, replacing the ones told before
// unless Incomplete is true, in which case the hub merges listed rows without evicting previously known archived rows.
type FleetArchived struct {
	MachineID  wireids.MachineID `json:"machine_id"`
	Sessions   []proto.Session   `json:"sessions"`
	Incomplete bool              `json:"incomplete,omitempty"`
	// Withheld are the sessions of the machine that nobody is given a row of, listed or archived, all of them: the hub lets go of what it
	// has kept or frozen of one. Nil when they are those told before, or from a manager that does not say them.
	Withheld *[]wireids.SessionID `json:"withheld,omitempty"`
}

// FleetArchivedPatch is EventFleetArchivedPatch's params: incremental upserts and removals applied against the
// machine's last complete EventFleetArchived baseline. Base counts patches since that baseline (zero for the first
// patch). Upsert adds new archived rows or replaces existing ones by session_id; Remove drops rows by session_id.
type FleetArchivedPatch struct {
	MachineID wireids.MachineID   `json:"machine_id"`
	Base      *int                `json:"base"`
	Upsert    []proto.Session     `json:"upsert,omitempty"`
	Remove    []wireids.SessionID `json:"remove,omitempty"`
	// Withheld is FleetArchived's.
	Withheld *[]wireids.SessionID `json:"withheld,omitempty"`
}

// FleetArchivedResync is EventFleetArchivedResync's params.
type FleetArchivedResync struct {
	MachineID wireids.MachineID `json:"machine_id"`
}

// FleetInteraction is EventFleetInteraction's params.
type FleetInteraction struct {
	Interaction proto.Interaction `json:"interaction"`
	// Titles says whose its task_title and session_title are, for the hub alone (FleetSessions.TodosTold).
	Titles proto.CardTitles `json:"titles,omitzero"`
}

// InteractionCreatedAtHeader carries the exact displayed occurrence on an
// interaction action. Current clients supply it on the initial request; the hub
// preserves that fence and the manager rechecks it under the answer claim lock.
// It is occurrence metadata, never authorization; older peers omit or ignore it.
const InteractionCreatedAtHeader = "X-Persona-Interaction-Created-At"

// FleetResolvedID identifies an interaction that is over on the fleet wire.
type FleetResolvedID string

// FleetResolved is EventFleetResolved's params; AnsweredBy says the assistant answered it, Reason why and Answers
// with what (docs/assistant/assistant.md "Assistant answers questions first").
type FleetResolved struct {
	ID             FleetResolvedID   `json:"id"`
	CreatedAt      time.Time         `json:"created_at,omitempty"`
	AnsweredBy     string            `json:"answered_by,omitempty"`
	Reason         string            `json:"reason,omitempty"`
	Answers        map[string]string `json:"answers,omitempty"`
	AnswerDelivery string            `json:"answer_delivery,omitempty"`
}

// FleetInteractions is EventFleetInteractions' params, oldest first.
type FleetInteractions struct {
	Interactions []proto.Interaction `json:"interactions"`
	// Titles are the FleetInteraction.Titles of each, by its id.
	Titles map[wireids.InteractionID]proto.CardTitles `json:"titles,omitempty"`
}

// FleetLive is EventFleetLive's params.
type FleetLive struct {
	State FleetState `json:"state"`
	Stats FleetStats `json:"stats"`
}

// Clients is EventClients' params.
type Clients struct {
	// Viewing is the deduplicated set of chat and terminal views from apps with full credentials.
	// An open page remains a view during a quiet turn.
	Viewing []SessionRef `json:"viewing,omitempty"`
	// Elicitation: an app that takes MCP elicitations is connected (without one, or ElicitationPush, an elicitation is
	// handed back to the terminal at once).
	Elicitation bool `json:"elicitation"`
	// ElicitationPush: a phone that shows MCP elicitations registered for them (device feature `elicitation`) and would
	// be pushed a card now (#2433): an elicitation waits for it as other cards do. Only Elicitation keeps meaning a
	// connected app, so a manager from before this field hands such a request back as it did; an older hub sends none.
	ElicitationPush bool `json:"elicitation_push"`
	// AppOnline: at least one full user app (iOS, macOS, Android, web) is connected to the hub.
	AppOnline bool `json:"app_online,omitempty"`
	// DesktopActive: the owner is currently active at a computer (a connected desktop app or active Persona Link presence).
	DesktopActive bool `json:"desktop_active,omitempty"`
}

// FleetSeen is EventSeen's params.
type FleetSeen struct {
	MachineID wireids.MachineID `json:"machine_id"`
	SessionID wireids.SessionID `json:"session_id"`
	// Manual: the user pressed Mark as read, not an app that marks what it opens (#7356); only these count while
	// Manual mark as read is on.
	Manual bool `json:"manual,omitempty"`
	// ObservedAt is the server-issued session updated_at of the turn the client observed (optional; zero when absent).
	ObservedAt time.Time `json:"observed_at,omitzero"`
}

// ObservedAtTime returns p.ObservedAt stripped of monotonic readings, or the zero time when absent.
func (p FleetSeen) ObservedAtTime() time.Time {
	if p.ObservedAt.IsZero() {
		return time.Time{}
	}
	return p.ObservedAt.Round(0)
}

// FleetInteractionSeen is EventInteractionSeen's params.
type FleetInteractionSeen struct {
	InteractionID wireids.InteractionID `json:"interaction_id"`
}

// The kinds of push the manager asks the hub for (Notification.Kind besides NotifyPush).
const (
	// NotifyDone is an agent's finished turn: the devices whose settings take a turn of TookMS (LongMS counts as
	// long) get it.
	NotifyDone = "done"
	// NotifyInput is a pending interaction (Notification.Interaction): the devices that take "needs you" pushes.
	NotifyInput = "input"
	// NotifyReply reminds the user of an agent still waiting on their answer (Session.AwaitsReply, #5096): the devices
	// that take "needs you" pushes; answerable from the notification as a finished turn is.
	NotifyReply = "reply"
	// NotifyDecide is a to-do whose conclusion waits for the owner's decision with a recommended option
	// (Notification.Todo, #2056): the devices that take "needs you" pushes; the notification's OK takes the
	// recommendation through POST /api/v1/todos/{id}/accept with its asked_at.
	NotifyDecide = "decide"
)

// FleetPhase is the Live Activity phase. The empty value means there is nothing to show.
// A value this side does not know keeps its raw string and is not Valid.
type FleetPhase string

const (
	FleetPhaseIdle     FleetPhase = ""
	FleetPhaseNeedsYou FleetPhase = "needsYou"
	FleetPhaseWorking  FleetPhase = "working"
	FleetPhaseDone     FleetPhase = "done"
)

// FleetPhases are the values of FleetPhase, in order.
var FleetPhases = []FleetPhase{FleetPhaseIdle, FleetPhaseNeedsYou, FleetPhaseWorking, FleetPhaseDone}

// Valid reports whether p is one of FleetPhases.
func (p FleetPhase) Valid() bool {
	switch p {
	case FleetPhaseIdle, FleetPhaseNeedsYou, FleetPhaseWorking, FleetPhaseDone:
		return true
	}
	return false
}

// FleetState is the Live Activity's ContentState, field for field (apple/Shared/FleetState.swift). Times
// are Unix seconds: ActivityKit decodes pushed JSON with a default JSONDecoder, which would read a Date as seconds
// since 2001. The manager works out what it shows; the hub fills in each device's part (Details, Left, Right, Stats,
// Look) when it pushes.
type FleetState struct {
	Phase    FleetPhase  `json:"phase"` // needsYou | working | done | "" (nothing to show)
	NeedsYou int         `json:"needsYou"`
	Working  int         `json:"working"`
	Unread   int         `json:"unread"`
	Items    []FleetItem `json:"items"`
	// WorkingSince is when the longest-running working agent started its turn (the phone runs the clock).
	WorkingSince float64 `json:"workingSince,omitempty"`
	// Details: the lock screen may show titles (the device's lock_details setting); otherwise only counts.
	Details bool `json:"details"`
	// Assistant: the assistant ("Chat" tab) is answering. Pushed only to devices that show it.
	Assistant bool `json:"assistant,omitempty"`
	// Left / Right: the compact Dynamic Island's sides (the device's island setting); empty means status counts.
	Left  string `json:"left,omitempty"`
	Right string `json:"right,omitempty"`
	// Stats: the numbers the device shows, rounded so that small changes do not cost a push.
	Stats *FleetStats `json:"stats,omitempty"`
	// Look: the persona the device's activity draws, as the app told the hub (prefs look); nil until it did.
	Look *FleetLook `json:"look,omitempty"`
}

// FleetLook is the persona the activity draws (apple/Shared/FleetState.swift FleetLook): the hub only passes on what
// the device told it.
type FleetLook struct {
	Design  string `json:"design"` // a built-in's drawing ("visor", "circuit"); a package's while its pictures cannot be read
	Light   uint32 `json:"light"`  // the accent, 0xRRGGBB, light and dark
	Dark    uint32 `json:"dark"`
	Package string `json:"package,omitempty"` // a hub package, "<id>/<rev>": its pictures are on the phone
}

// FleetStats are the island's numbers. A push carries only those the device shows; the app's own copy has them all.
type FleetStats struct {
	TPM      int64       `json:"tpm,omitempty"`
	Tokens   int64       `json:"tokens,omitempty"`
	Requests int         `json:"requests,omitempty"`
	Loads    []FleetLoad `json:"loads,omitempty"`
}

// FleetLoadID identifies a machine load row on the fleet wire.
type FleetLoadID string

// FleetLoad is a machine's 1-minute load average over its cores, in percent (rounded to 10: the tenth of a core the
// apps print, so 150 is "1.5 per core").
type FleetLoad struct {
	ID      FleetLoadID `json:"id"`
	Name    string      `json:"name"`
	Percent int         `json:"percent"`
}

// FleetItemID identifies a Live Activity item. It is also the item's deep link.
type FleetItemID string

// FleetItemKind is the closed set of item kinds shown by the Live Activity.
// A value this side does not know keeps its raw string and is not Valid.
type FleetItemKind string

const (
	FleetItemKindPermission FleetItemKind = "permission"
	FleetItemKindPlan       FleetItemKind = "plan"
	FleetItemKindQuestion   FleetItemKind = "question"
	FleetItemKindScreen     FleetItemKind = "screen"
	FleetItemKindWorking    FleetItemKind = "working"
	FleetItemKindUnread     FleetItemKind = "unread"
)

// FleetItemKinds are the values of FleetItemKind, in order.
var FleetItemKinds = []FleetItemKind{
	FleetItemKindPermission,
	FleetItemKindPlan,
	FleetItemKindQuestion,
	FleetItemKindScreen,
	FleetItemKindWorking,
	FleetItemKindUnread,
}

// Valid reports whether k is one of FleetItemKinds.
func (k FleetItemKind) Valid() bool {
	switch k {
	case FleetItemKindPermission, FleetItemKindPlan, FleetItemKindQuestion, FleetItemKindScreen, FleetItemKindWorking, FleetItemKindUnread:
		return true
	}
	return false
}

// FleetItem is one agent the activity lists.
type FleetItem struct {
	ID     FleetItemID   `json:"id"` // machine/session, also the deep link
	Title  string        `json:"title"`
	Place  string        `json:"place"`
	Kind   FleetItemKind `json:"kind"` // permission | plan | question | screen | working | unread
	Detail string        `json:"detail"`
	// Background: a working item whose turn ended while its background work runs (#2935, Session.BackgroundWorking);
	// Detail then says what runs ("parity-audit · Verify · 169/185"). Older apps ignore it and show it working.
	Background bool `json:"background,omitempty"`
	// Progress: the counts of the workflow Detail names, for the expanded island's bar (#3437). Nil when the item is not
	// a background workflow or its workflow has started no agent yet. It moves only when Detail does, so it costs no push.
	Progress             *FleetProgress `json:"progress,omitempty"`
	Interaction          string         `json:"interaction,omitempty"`          // what "Allow" / "Deny" / "Approve" resolve
	InteractionCreatedAt string         `json:"interactionCreatedAt,omitempty"` // exact occurrence those buttons displayed
	// AllowBlocked withholds quick Allow / Approve on the Live Activity because the card needs in-app input or
	// full-card review (apple/Shared/FleetState.swift allowBlocked; Interaction.requiresInput). The interaction id
	// stays for review-gated cards so permission rows keep Deny; omitted when false.
	AllowBlocked bool    `json:"allowBlocked,omitempty"`
	Since        float64 `json:"since,omitempty"`
}

// FleetProgress is a background workflow's agents done of those it started so far, as Detail prints them ("169/185"):
// the total is not known before the workflow ends, since scripts fan out as they go.
type FleetProgress struct {
	Done    int `json:"done"`
	Started int `json:"started"`
}

// UsageSummary is the token usage across the machines (GET /api/v1/usage, the manager's).
type UsageSummary struct {
	TPM      int64 `json:"tpm"`      // output tokens per minute, over the last two to three minutes
	Tokens   int64 `json:"tokens"`   // today: all tokens, cache reads included
	Output   int64 `json:"output"`   // today
	Requests int   `json:"requests"` // today
	// Input (not from the cache), CacheWrite and CacheRead: today, for the cache hit rate
	// (CacheRead / (Input + CacheWrite + CacheRead)) on 机器's card of today's tokens.
	Input      int64          `json:"input"`
	CacheWrite int64          `json:"cache_write"`
	CacheRead  int64          `json:"cache_read"`
	Machines   []MachineUsage `json:"machines"`
	// Hourly: today's tokens (as Tokens, cache included) for each hour from midnight in the user's zone, 24 of them
	// (the hours to come 0): the iPhone's Usage widget draws them as a chart (#5664, #5721).
	Hourly []int64 `json:"hourly,omitempty"`
}

// MachineUsageID identifies a machine's usage row.
type MachineUsageID string

// MachineUsage is one machine's share and load; Load is the 1-minute load average over its cores, 0 when unknown.
type MachineUsage struct {
	ID     MachineUsageID `json:"id"`
	TPM    int64          `json:"tpm"`
	Tokens int64          `json:"tokens"`
	Load   float64        `json:"load"`
}

// FleetMutes is fleet.mutes' params. The hub keeps the mutes (its settings; GET / PUT /api/v1/mutes); the manager
// decides the pushes by them.
type FleetMutes struct {
	// Mutes are the mutes now; nil from a hub before they came with the event (the manager keeps the ones it had).
	Mutes *Mutes `json:"mutes,omitempty"`
}

// Mutes: muted spaces ("machine/space name") and agents ("machine/session id"); Allowed are agents that keep their
// notifications although their space is muted.
type Mutes struct {
	Spaces   []string `json:"spaces"`
	Sessions []string `json:"sessions"`
	Allowed  []string `json:"allowed,omitempty"`
}

// FleetPins is fleet.pins' params. The hub keeps the pins (its settings; GET / PUT /api/v1/pins); the manager reads
// them for Agents Highlights ranking (#18806) and leaves pinned sessions out of the space order (FleetSpace, #19150).
type FleetPins struct {
	// Pins are the pins now; nil from a hub before they came with the event (the manager keeps the ones it had).
	Pins *Pins `json:"pins,omitempty"`
}

// Pins: pinned spaces ("machine/space name") and agents ("machine/session id"), preserving user order.
type Pins struct {
	Spaces   []string `json:"spaces"`
	Sessions []string `json:"sessions"`
}

// FleetDeletedSessions is fleet.deleted_sessions' params. The hub keeps sessions.deleted (its settings;
// DELETE /api/v1/sessions/{mid}/{sid}); the manager reads it to hide deleted sessions from manager-side visibility (#21216).
type FleetDeletedSessions struct {
	// Deleted are the hub's deletion notes now; nil from a hub before they came with the event (the manager keeps the ones it had).
	Deleted *DeletedSessions `json:"deleted,omitempty"`
}

// DeletedSessions is the set of hub session deletion notes for a manager's owned machines (#21216).
type DeletedSessions struct {
	Sessions []DeletedSession `json:"sessions"`
}

// DeletedSession is one hub deletion note: when the owner deleted an offline Agent conversation from the Agents list (#21216).
type DeletedSession struct {
	MachineID wireids.MachineID `json:"machine_id"`
	SessionID wireids.SessionID `json:"session_id"`
	DeletedAt time.Time         `json:"deleted_at"`
}
