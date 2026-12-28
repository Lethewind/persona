package assistantwire

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// ---- the bus ----

// AssistantID is the bus identity the assistant connects as (a manager's token, hub/bustokens.go).
const AssistantID = "assistant"

// ConversationStartTimeout is the original budget for preparing and dispatching
// a conversation. A hub that waits for a late receipt bounds the caller separately.
const ConversationStartTimeout = 110 * time.Second

// Capabilities a manager names in manager.hello's capabilities (stable names: never renamed or reused).
const (
	// CapabilitySessionHandoff prepares a side conversation from its source on the owning manager.
	CapabilitySessionHandoff = "session_handoff"
	// CapabilityAgentForks: the manager answers agents.forks, which the hub asks before it carries a session's
	// conversation into a new session (a branch, a side chat or its promotion, Continue in new chat).
	CapabilityAgentForks = "agent_forks"
	// CapabilityBusLanes: the manager can switch the bus to RPC lanes after the hub confirms it.
	CapabilityBusLanes = "bus_lanes"
	// CapabilityConfigOwn: the manager reads its own sections of the configuration from its manager.json (owner,
	// notes, Agents, the knowledge base, the models, a card's wait): the hello does not carry them any more, and a
	// manager without it runs on its built-in defaults (docs/assistant/managers.md "Configuration").
	CapabilityConfigOwn = "config.own"
	// CapabilityAgentSessionArchives: the manager owns recoverable Codex/Claude archives.
	CapabilityAgentSessionArchives = "agent_session_archives"
	// CapabilityAgentNaming: ordinary full-user renames record manual intent before node dispatch.
	CapabilityAgentNaming = "agent_naming.v1"
	// CapabilityAgentAutoname: the manager names one Agent session with the model when the user asks
	// (POST /api/v1/sessions/{mid}/{sid}/autoname; docs/protocol/protocol.md "Naming an Agent on request"). The hub
	// lists the agent_autoname feature only while every manager that carries Agents names it.
	CapabilityAgentAutoname = "agent_autoname"
	// CapabilitySessionsSideFold: the manager folds a Claude desktop app's side sessions (parent_agent_id) under the
	// session they were started from, folded_as "side", with folded_side and the children's sides rollup
	// (docs/protocol/protocol.md "Session hierarchy", #7944). The hub lists the sessions_side_fold feature only while
	// every manager that carries Agents names it; until then clients keep drawing side sessions as rows.
	CapabilitySessionsSideFold = "sessions_side_fold"
	// CapabilitySessionsSpaceOrder: the manager orders the Agents list's spaces on its computers (FleetSessions.Spaces,
	// docs/protocol/agent-states.md "Space order"), which the hub answers a page's with_space_order=1 with. The hub
	// lists the sessions_space_order feature only while every manager that carries Agents names it; until then clients
	// keep ordering spaces themselves.
	CapabilitySessionsSpaceOrder = "sessions_space_order"
	// CapabilityAgentSessionArchiveClose: the manager's archive also takes ?close=1, "Archive and close", which closes
	// the agent on its computer (session.retire) once archived (docs/protocol/protocol.md "Agent session archives").
	CapabilityAgentSessionArchiveClose = "agent_session_archive_close"
	// CapabilityMachinesOwn: the manager keeps its own list of computers in its manager.json and takes the hub's edits
	// of it (devicewire MethodMachinesPut / Remove / Get) once the hub hands it MachinesOwn
	// (docs/assistant/managers.md "Each manager's computers").
	CapabilityMachinesOwn = "machines.own"
	// CapabilityMeetingAttendance: the manager attends recorded meetings (the recordings' attendance fields, …/live,
	// …/ask and meeting_attendance_default; docs/assistant/meeting-minutes.md "Attending a meeting"). The hub lists the
	// meeting_attendance feature only while the default manager names it.
	CapabilityMeetingAttendance = "meeting_attendance"
	// CapabilityMeetingConversation: the manager takes the meeting conversation's phase 1 (the upload's room and
	// private, the room conversation, …/ask answered by it, …/just-me, …/private, …/followup, the meeting_live event;
	// docs/assistant/meeting-minutes.md "Meeting conversation (#3862)"). The hub lists meeting_conversation only while
	// the default manager names it. A manager that names it names CapabilityMeetingAttendance too.
	CapabilityMeetingConversation = "meeting_conversation"
	// CapabilityMeetingPhotos: the manager takes the meeting conversation's phase 3, its photos (…/photos, forwarding
	// them to the room, the room's notes, citations in the minutes; docs/assistant/meeting-minutes.md "Phase 3:
	// photos"). The hub lists meeting_photos only while the default manager names it beside
	// CapabilityMeetingConversation.
	CapabilityMeetingPhotos = "meeting_photos"
	// CapabilityMeetingLiveView: the manager takes the meeting conversation's phase 2, its live view (lines and topics
	// on GET …/live, the room's meeting_topics_set, lines and topics in meeting_live; docs/assistant/meeting-minutes.md
	// "Phase 2: live view"). The hub lists meeting_live_view only while the default manager names it beside
	// CapabilityMeetingConversation.
	CapabilityMeetingLiveView = "meeting_live_view"
	// CapabilityMeetingHighlights: the manager takes the meeting conversation's phase 2b, its highlights (highlights and
	// highlights_at on GET …/live, the room's meeting_highlights_set, highlights in meeting_live and in GET …/live's
	// revs and parts; docs/assistant/meeting-minutes.md "Phase 2b: highlights"). The hub lists meeting_highlights only
	// while the default manager names it beside CapabilityMeetingLiveView.
	CapabilityMeetingHighlights = "meeting_highlights"
	// CapabilityMeetingNotes: the manager takes a room meeting's notes role (#8851: room.attendance and the timeline's
	// roles may be notes, a room that keeps the topics and highlights while Persona answers nothing, …/ask refused
	// with not_attending; docs/assistant/meeting-minutes.md "The notes role (#8851)"). The hub lists meeting_notes
	// only while the default manager names it beside CapabilityMeetingLiveView.
	CapabilityMeetingNotes = "meeting_notes"
	// CapabilityMeetingEcho: the manager takes Persona's echo marked on a meeting's upload (#5905: the segments' echo
	// and the spoken spans, its own copy of the rule, echo lines kept but left out of the minutes, the summary and the
	// follow-up; docs/assistant/meeting-minutes.md "Persona's echo"). The hub lists meeting_echo only while the default
	// manager names it beside CapabilityMeetingAttendance; until then a phone leaves echo lines out of the upload.
	CapabilityMeetingEcho = "meeting_echo"
	// CapabilityMeetingTranscription: the manager transcribes meetings on the hub (#3862 phase 5: the upload's
	// transcription and timeline, the audio socket GET …/audio and the gap uploads PUT …/audio, the hub's transcript of
	// record, the meeting_transcription_* settings; docs/assistant/meeting-minutes.md "Phase 5: hub transcription").
	// The hub lists meeting_transcription only while the default manager names it beside CapabilityMeetingConversation
	// and CapabilityMeetingLiveView.
	CapabilityMeetingTranscription = "meeting_transcription"
	// CapabilityRecordingDay: the manager takes all-day recordings and writes their daily recap (the upload's kind
	// day, POST …/segments, detail.recap, recap_state; #4741). The hub lists the recording_day feature only while the
	// default manager names it.
	CapabilityRecordingDay = "recording_day"
	// CapabilityAssistantSearch: the manager answers GET /api/v1/assistant/search from its index of the chats' messages
	// (#6282, docs/protocol/protocol.md "Assistant chat search"). The hub lists the assistant_search feature only while
	// the default manager names it; the apps keep filtering titles and last messages without it.
	CapabilityAssistantSearch = "assistant_search"
	// CapabilityFeedTail advertises bounded conversation tail reads in this manager's roster entry.
	CapabilityFeedTail = "feed_tail"
	// CapabilityAssistantPages: the manager keeps the assistant's pages (Dashboards, #15017,
	// docs/assistant/dashboards.md): the reserved extension -pages in GET /api/v1/extensions/-/ui and its pages, the
	// dashboards switch in GET/PUT /api/v1/assistant and the assistant_pages event. Only the built-in manager names
	// it, the switch on or off; the hub lists the assistant_pages feature only while the default manager names it, and
	// the apps show the switch only then.
	CapabilityAssistantPages = "assistant_pages"
	// CapabilityTaskInput: the manager validates and saves structured scheduled prompts.
	CapabilityTaskInput = "task_input"
	// CapabilityModelRoles advertises the live collaboration roles catalog.
	CapabilityModelRoles = "model_roles"
	// CapabilityAssistantSegments promises persistent logical routing and explicit switches.
	CapabilityAssistantSegments = "assistant_segments"
	// CapabilityAssistantNewSegment lets an owner rotate in place with or without a handoff.
	CapabilityAssistantNewSegment = "assistant_new_segment"
	// CapabilityAssistantDirectionClear promises the direction clear action and history boundary.
	CapabilityAssistantDirectionClear = "assistant_direction_clear"
	// CapabilityAssistantTimelineV1 promises optional, source-authoritative timeline display metadata on negotiated
	// history, feed, segment and mode-change reads. It does not change legacy responses or layout ownership.
	CapabilityAssistantTimelineV1 = "assistant_timeline_v1"
	// CapabilityDirectionSessions: the manager files sessions under a direction and reads one direction
	// (PUT /api/v1/assistant/sessions/{mid}/{sid}/direction, GET /api/v1/assistant/directions/{id}, and the tree's
	// additive sessions; #11391). The hub lists direction_sessions only while the default manager names it.
	CapabilityDirectionSessions = "direction_sessions"
	// CapabilityAssistantStartServiceTier: the manager forwards a new conversation's native service_tier to the node,
	// which acknowledges it before the first turn (#6240). The hub lists the feature only for the default manager and
	// refuses an explicit tier sent to a manager that does not name this capability.
	CapabilityAssistantStartServiceTier = "assistant_start_service_tier"
	// CapabilityAssistantStartOpID: the manager deduplicates POST /api/v1/assistant/conversations by X-Persona-Op-Id
	// across the receipt lifetime, so the hub can release assistant_in_doubt for assistant_start and let retries
	// reconcile to the original started conversation without starting a second one (#23538).
	CapabilityAssistantStartOpID = "assistant_start_op_id"
	// CapabilityHTTPBodyStream: the manager takes MethodHTTPStreamed, a forwarded request whose body comes on a relay
	// stream of its own instead of inside the bus message (#6574). The hub sends a large body that way only to a
	// manager that names it; any other gets MethodHTTP as before.
	CapabilityHTTPBodyStream = "http_body_stream"
	// CapabilityExtensionInfoAccessScoped: the manager includes its own trust verdict with recognized extension tokens.
	CapabilityExtensionInfoAccessScoped = "extension_info_access_scoped"
	// CapabilityQuickActions: the manager accepts typed quick-action discovery and calls (`?quick=1`,
	// prepare/execute/receipt) and binds tickets and occurrences. The hub forwards it only from the live default
	// manager, so an older manager keeps explicitly negotiating the legacy client flow.
	CapabilityQuickActions = "quick_actions"
	// CapabilityMCPWait: the manager accepts enum-only mcp.wait updates through devices.notify for an explicitly
	// opted-in MCP call. The hub sends them only when this capability and the call's opaque id are both present.
	CapabilityMCPWait = "mcp_wait_v1"
	// CapabilityTodoView: the manager works out each to-do's view (#10226, TodoSummary): `view` on every row of
	// GET /api/v1/todos and on GET /api/v1/todos/{id}, and the list's `counts` (docs/protocol/protocol.md, the to-dos
	// rows). The hub lists the todo_view feature only while every manager whose to-dos it merges names it; until then
	// clients keep their own rules, and draw a row without `view` as before.
	CapabilityTodoView = "todo_view"
	// CapabilityTaskKernelReady seeds Snapshot.TasksKernel on a new connection.
	// Managers with a conditional kernel must still wait for their first snapshot.
	CapabilityTaskKernelReady = "tasks_kernel_ready_v1"
	// CapabilityTaskContracts names support for the Core Task wire contract.
	CapabilityTaskContracts = "tasks_contracts_v1"
	// CapabilityTodoRevision: the manager answers GET /api/v1/todos/revision with a cheap validator for the full list's
	// to-do writes and stable view classes (#13804). The hub lists todo_revision only while every manager whose to-dos it
	// merges names it; older and mixed fleets keep reading the complete list after a push.
	CapabilityTodoRevision = "todo_revision"
	// CapabilityTodoListNotes names support for the full-notes projection of GET /api/v1/todos.
	CapabilityTodoListNotes = "todo_list_notes"
	// CapabilityTodoRelatedConversation names support for filtering GET /api/v1/todos by ?related_conversation_id=.
	CapabilityTodoRelatedConversation = "todo_related_conversation"
	// CapabilityTodoDecisionLater names durable deferral of a to-do's current owner request.
	CapabilityTodoDecisionLater = "todo_decision_later"
	// TodoRevisionHeader carries the manager's or merged hub's lightweight to-do validator on GET /api/v1/todos and
	// GET /api/v1/todos/revision. It is separate from the full body's ETag.
	TodoRevisionHeader = "X-Persona-Todos-Revision"
	// TodoWriteSeqHeader carries the manager's monotonic to-do write high-water mark on the list and revision reads.
	TodoWriteSeqHeader = "X-Persona-Todo-Write-Seq"
	// CapabilityTodoPlaces: the manager answers GET /api/v1/todos/places, the To-dos sidebar's places with the list's
	// counts (#10226, TodoPlaces). The hub lists the todo_places feature only while every manager whose to-dos it
	// merges names it.
	CapabilityTodoPlaces = "todo_places"
	// CapabilityTodoAsks: the manager answers POST /api/v1/todos/{id}/asks/{ask}/answer, one route for every answer to a
	// to-do's own asks, named by the ask ids of its view (#10465, TodoAskAnswer). The hub lists the todo_asks feature
	// only while every manager whose to-dos it merges names it; until then clients answer through the accept,
	// decision-dismiss and retry routes. It gates the route alone: the to-do count unit rides on its own payload.
	CapabilityTodoAsks = "todo_asks"
	// CapabilityTodoTimeline: the manager answers GET /api/v1/todos/{id}/timeline, a to-do's conversation grouped into
	// rounds (#10465, TodoTimeline), and GET /api/v1/todos/{id} carries the rounds the paper shows, how many there are,
	// the to-do's results and what changed since the owner looked (TodoItemDetail). The hub lists the todo_timeline
	// feature only while every manager whose to-dos it merges names it; until then clients draw none of them.
	CapabilityTodoTimeline = "todo_timeline"
	// CapabilityTodoImages: the manager creates to-dos with images and serves their private bytes (#11084). The hub
	// lists todo_images only while every manager whose to-dos it merges names it, so an older manager never receives an
	// image create it would silently drop. Existing image metadata and byte reads remain available on capable managers.
	CapabilityTodoImages = "todo_images"
	// CapabilityHandoffImages: the manager accepts images on inbox hand-offs (POST /api/v1/inbox/{id}/handoff and
	// /handoff/queue). The hub lists inbox_handoff_images only while every manager whose inbox it merges names it, and
	// fails closed with 501 if a request carries images for an older manager so they are never silently dropped.
	CapabilityHandoffImages = "inbox_handoff_images"
	// CapabilityAssistantAsideImages: the manager accepts images (with or without text) on assistant side chats
	// (POST /api/v1/assistant/conversations/{id}/aside, #42300). The hub lists assistant_aside_images only while every
	// manager names it, and fails closed with 501 if a request carries images for an older manager so they are never
	// silently dropped.
	CapabilityAssistantAsideImages = "assistant_aside_images"
	// CapabilityDecisionReplyImages: the manager accepts image attachments (alone or with text) on Needs-you decision
	// custom replies (POST /api/v1/todos/{id}/asks/{ask}/answer, /tasks/{id}/asks/{ask}/answer and
	// /assistant/conversations/{id}/route, #45841). The hub lists decision_reply_images only while every connected
	// manager names it, and fails closed with 501 if a request carries images for an older manager.
	CapabilityDecisionReplyImages = "decision_reply_images"
)

// BusLanesHello is the hub's matching opt-in, returned only to a manager that offered lanes.
type BusLanesHello struct {
	BusLanes bool `json:"bus_lanes,omitempty"`
}

// BusEpochHello carries the hub-assigned monotonic bus_epoch for the accepted connection.
type BusEpochHello struct {
	BusEpoch int64 `json:"bus_epoch,omitempty"`
}

// ManagerStatusHello advertises support for live module and capability lists in manager.status.
type ManagerStatusHello struct {
	LiveManagerStatus bool `json:"live_manager_status,omitempty"`
}

// ManagerStatus is EventManagerStatus's params: live runtime status a connected manager reports to the hub's roster.
type ManagerStatus struct {
	// PendingRestart is true while a replaced program binary is waiting for an idle restart.
	PendingRestart bool `json:"pending_restart"`
	// Each supplied list replaces the last one. A nil slice leaves it alone, and an empty list clears it.
	ModuleFeatures []string `json:"module_features,omitzero"`
	Capabilities   []string `json:"capabilities,omitzero"`
	// Switch is the manager's switch object (manager-handover.md §11), nil from an older manager.
	Switch *SwitchStatus `json:"switch,omitempty"`
}

// SwitchState is one of the switch states below: a manager's in its switch object, and an item's in the status layers
// (update_layers.go). A state outside them, from a newer manager, is read as it came; the layers show it as blocked.
type SwitchState string

// The switch states: the closed set of manager-handover.md §11 ("Status layers schema"). A new state is added there first.
const (
	SwitchNotNeeded  SwitchState = "not_needed"
	SwitchPending    SwitchState = "pending"
	SwitchPreparing  SwitchState = "preparing"
	SwitchWaiting    SwitchState = "waiting"
	SwitchDraining   SwitchState = "draining"
	SwitchSwitching  SwitchState = "switching"
	SwitchConfirming SwitchState = "confirming"
	SwitchSwitched   SwitchState = "switched"
	SwitchRolledBack SwitchState = "rolled_back"
	SwitchFailed     SwitchState = "failed"
	SwitchBlocked    SwitchState = "blocked"
)

// SwitchStatus is a manager's switch object: where its replacement stands. Blockers carry the codes and counts of
// its idle report; Refs (with titles) travel to the hub and leave it only through the authorized detail. A zero
// Deadline is none, and is left out.
type SwitchStatus struct {
	State    SwitchState   `json:"state"`
	Epoch    string        `json:"epoch,omitempty"`
	Since    time.Time     `json:"since"`
	Deadline time.Time     `json:"deadline,omitzero"`
	Target   SwitchVersion `json:"target"`
	Blockers []SwitchBlock `json:"blockers,omitempty"`
	Degraded []string      `json:"degraded,omitempty"`
}

// SwitchVersion is a version and build a switch moves to.
type SwitchVersion struct {
	Version string `json:"version,omitempty"`
	Build   int64  `json:"build,omitempty"`
}

// SwitchBlock is one blocker code with its count and example refs (at most 5).
type SwitchBlock struct {
	Code  string      `json:"code"`
	Count int         `json:"count"`
	Refs  []SwitchRef `json:"refs,omitempty"`
}

// SwitchRef points at one thing that holds a manager back.
type SwitchRef struct {
	Kind  SwitchRefKind `json:"kind"`
	ID    SwitchRefID   `json:"id"`
	Title string        `json:"title,omitempty"`
}

// SwitchRefKind says what a SwitchRef points at, and so what its id names. A kind this side does not know is read as
// it came.
type SwitchRefKind string

// SwitchRefConversation is a conversation; its ref's id is the conversation's session id.
const SwitchRefConversation SwitchRefKind = "conversation"

// SwitchRefID is the id of what a SwitchRef points at; its Kind says what the id names (a conversation's session id,
// for "conversation").
type SwitchRefID string

// TodoAnswerDelivery is EventTodoAnswerDelivery's params (#25289): how the way to its Agent ended for an owner's answer
// the manager recorded and answered with delivered "pending", said as the answer to the write would have said it.
// Ref is that answer's delivery_ref. Delivered "yes": its Agent has it. "none" with Handed: no Agent could take it
// and the to-do's supervisor has it (as a 200 that says delivered "none": delivered on the hub). "none" alone: the
// Agent's computer refused it before anything was typed (as a refusal that says delivered "none": failed). The hub
// settles the receipts of the app writes answered with Ref and tells their final todo_send_state; telling it again
// changes nothing. Sent only to a hub whose Hello says TodoAnswerDelivery.
type TodoAnswerDelivery struct {
	Ref       string `json:"ref"`
	Delivered string `json:"delivered"`
	Handed    bool   `json:"handed,omitempty"`
}

// BodyStream is where MethodHTTPStreamed's body comes from: the relay the hub holds with ID (devicewire.RelayPath
// ?id=, only the manager the request is for may take it), which carries exactly Size bytes as a body stream
// (bus.WriteBody) and then closes normally.
type BodyStream struct {
	ID   string `json:"id"`
	Size int64  `json:"size"`
}

// The methods and events, by direction. The assistant's handshake is manager.hello {id, host, machine_uid?, os, arch,
// deploy, version, pending_restart?, capabilities, features?}; its answer is Hello (with the hub's name, role and managers besides).
const (
	// The assistant calls the hub (Hub).
	MethodHello  = "manager.hello"
	MethodDevice = "device.call"
	// MethodDeviceRetire forwards only session.stop_if_idle, with caller cancellation.
	MethodDeviceRetire = "device.retire"
	MethodApp          = "app.call"
	MethodNotify       = "notify.request"
	MethodSnapshot     = "manager.snapshot"
	EventBroadcast     = "ws.broadcast"   // one way
	EventManagerStatus = "manager.status" // one way: ManagerStatus
	// EventTodoAnswerDelivery is one way: TodoAnswerDelivery, a recorded answer's delivery settled.
	EventTodoAnswerDelivery = "todo.answer_delivery"

	// The hub calls the assistant (Handler).
	MethodHTTP = "http.request" // HTTPRequest → HTTPResponse
	// MethodHTTPStreamed is MethodHTTP for a large body: HTTPRequest without Body, with BodyStream saying where the
	// body comes from. The manager reads it whole before the route runs, so the bus carries no message of its size
	// and other calls are not held up behind it (#6574). A body that does not arrive whole is refused with
	// CodeBodyIncomplete before anything runs.
	MethodHTTPStreamed = "http.request_streamed"
	MethodTools        = "assistant.tools"
	MethodTool         = "assistant.tool"
	MethodContext      = "assistant.context"
	MethodAction       = "manager.action"

	// The hub tells the assistant (one way).
	EventUserSpoke           = "session.user_spoke"
	EventUserStopped         = "session.user_stopped" // the user stopped an assistant conversation's turn in an app
	EventTurnStarted         = "session.turn_started"
	EventTurnEnded           = "session.turn_ended"
	EventSessionsChanged     = "sessions.changed"
	EventInteractionResolved = "interaction.resolved"
	EventInteractionRaised   = "interaction.raised"
	EventUpdated             = "manager.updated" // Hello again: hub.json's assistant section or the machines changed
	EventResync              = "manager.resync"  // {}: report the whole snapshot again

	// EventStartEnded carries an app start reply, including a background
	// acknowledgement when the manager advertises CapabilityAgentStartResults.
	EventStartEnded = "session.start_ended"

	// EventConversationSent (ConversationSent): how an app's message to one of the assistant's conversations went, as
	// the hub sent it (the north star's availability, docs/assistant/north-star.md). An older manager ignores it.
	EventConversationSent = "session.assistant_sent"

	// EventInputQueued (InputQueued): a send the hub delivered that the node answered queued, told to the machine's
	// manager (the one session.user_spoke goes to), never to the node.
	EventInputQueued = "session.input_queued"

	// EventPushDeliveryFailed (PushDeliveryFailed): an alert push targeted at least one APNs/relay device, finished
	// with zero devices accepting (every device refused or unknown), and no live WebSocket or Web Push delivery took it.
	// An older manager ignores it.
	EventPushDeliveryFailed = "push.delivery_failed"
)

// DispatchGuardTools are the assistant tools an opt-in dispatch guard may hide and refuse for an explicitly named
// conversation. List filtering and call admission use the same names, so a hidden tool is not left callable.
var DispatchGuardTools = []string{"task_plan", "agent_start", "conversation_new", "conversation_send"}

// Error codes that cross the bus where a Go error would lose its kind (rpc.Error.Code).
const (
	CodeNoDevice         = "no_device"         // ErrNoDevice
	CodeMachineOffline   = "machine_offline"   // the machine's node is not connected (apierr.ErrOffline)
	CodeNodeClosed       = "node_closed"       // the link to the machine's node dropped during the call (rpc.ErrClosed)
	CodeStaleSnapshot    = "stale_snapshot"    // ErrStaleSnapshot
	CodeAssistantOffline = "assistant_offline" // the hub has no connection from the assistant
	// CodeFeishuAPI: Feishu answered the bot's call with an error code (Data: {"code": n}): a refusal or a passing
	// failure the assistant tells apart (the agent messages, internal/modules/lark/cot.go).
	CodeFeishuAPI = "feishu_api"
	// CodeFeishuSave: the image downloaded, but saving its bytes on the selected machine failed.
	CodeFeishuSave = "feishu_save"
	// CodeChatDenied: the hub refused to send into a chat or to reply to a message in one, because the bot may only use
	// the owner's private chat and the group chats the owner opted in. Nothing was sent.
	CodeChatDenied = "chat_denied"
	// CodeMeetingEnded: a message into a meeting's room that ended (docs/assistant/meeting-minutes.md "Messages from
	// elsewhere"): the hub answers 409 meeting_ended, and the apps write in the follow-up instead.
	CodeMeetingEnded = "meeting_ended"
	// CodeLauncherOtherKind: a launcher of another agent kind picked for a message in an existing assistant
	// conversation (Data: conversation_agent, launcher, launcher_agent, delivered "none"): the hub answers 409, nothing
	// was sent, and the conversation keeps its agent (docs/assistant/assistant.md, #4662).
	CodeLauncherOtherKind = "launcher_other_kind"
	// CodeConversationBusy: an assistant conversation is at work (a turn, background tasks) and its task-follow-up role
	// changed, so the message would need a new process with the new role while the old one still works. Nothing was
	// sent. The hub keeps an owner's message with an id (MethodKeepUndelivered); the manager sends it again once the
	// conversation is idle, resolving the role again, so it starts on the new role and the old one never gets it.
	CodeConversationBusy = "busy"
	// CodeConversationCompacting: an assistant conversation is compacting its context and cannot take a new message
	// until compaction ends. Nothing was sent. The hub keeps an owner's message with an id (MethodKeepUndelivered);
	// the manager sends it again once compaction settles (whether it succeeded or failed).
	CodeConversationCompacting = "compacting"
	// CodeAssistantStartFailed means the assistant could not start before its input was sent.
	CodeAssistantStartFailed = "assistant_start_failed"
	// Keep the retryable start code for older managers. The reason distinguishes an unattested resume.
	ReasonOriginUnavailable  = "origin_attestation_unavailable"
	OriginUnavailableMessage = "manager origin attestation unavailable; resume refused"
	// CodeCodexWriterBusy means Codex refused to open a thread that has a writer. No input was delivered.
	CodeCodexWriterBusy = "codex_writer_busy"
	// CodeTaskDirectoryMissing distinguishes a missing directory from permission and validation failures.
	CodeTaskDirectoryMissing = "task_directory_missing"
	// CodeSupervisionModelIncompatible means the dedicated model cannot run in the receiving conversation.
	CodeSupervisionModelIncompatible = "supervision_model_incompatible"
	// CodeSupervisionRuntime means the runtime cannot receive separate supervision instructions. Nothing was sent.
	CodeSupervisionRuntime = "assistant_supervision_runtime"
	// CodeSupervisionAccount means the engine supports the channel but this account has not enabled it.
	CodeSupervisionAccount = "assistant_supervision_account"
	// CodeBodyIncomplete: MethodHTTPStreamed's body did not arrive whole (the relay was not there, broke or carried
	// another size). Nothing ran: the hub sends the request again as MethodHTTP.
	CodeBodyIncomplete = "body_incomplete"
	// CodeDRQuarantined: the hub or manager is in disaster-recovery quarantine safe mode and refuses outbound side effects.
	CodeDRQuarantined = "dr_quarantined"
	// CodeDRSelfFenced: a stale primary detected a newer incarnation of the same hub identity and self-fenced.
	CodeDRSelfFenced = "dr_self_fenced"
)

// HTTPRequest is http.request's params: an app's request on one of Routes, with an escaped URL path (header without
// the hub's credentials and hop-by-hop headers, the asking device's role in RoleHeader; body as base64).
// HandoffApprover is set by the hub on a card's answer from a device that may approve a hand-off card; Human on a new
// conversation a person's own app opens.
type HTTPRequest struct {
	// ModeActor is authenticated display provenance, never supplied by HTTP headers or a request body.
	ModeActor *devicewire.Actor `json:"mode_actor,omitempty"`
	// OwnerAnswer is the hub's verified full-device provenance for a relayed card answer.
	// It never comes from HTTP headers or the resolution body.
	OwnerAnswer bool               `json:"owner_answer,omitempty"`
	Caller      *devicewire.Caller `json:"caller,omitempty"`
	// RouteScopes are the hub-authenticated scopes for a scoped device or extension credential, never client headers.
	// RouteScopesKnown distinguishes an older hub that authorized the route but did not forward its scope inventory.
	RouteScopes             []string                            `json:"route_scopes,omitempty"`
	RouteScopesKnown        bool                                `json:"route_scopes_known,omitempty"`
	ShareAuthority          *devicewire.ShareAuthority          `json:"share_authority,omitempty"`
	AssistantShareAuthority *devicewire.AssistantShareAuthority `json:"assistant_share_authority,omitempty"`
	SessionHandoff          *SessionHandoff                     `json:"session_handoff,omitempty"`
	HandoffApprover         *HandoffApprover                    `json:"handoff_approver,omitempty"`
	// ClarificationProof is the hub-issued opaque, one-time proof for this exact
	// authenticated question. Older managers ignore it and keep unmarked delivery.
	ClarificationProof string `json:"clarification_proof,omitempty"`
	// ShareTurnStartProof is the hub-issued one-time proof for a newly opened
	// user conversation started from an enrolled device on the center hub.
	ShareTurnStartProof string `json:"share_turn_start_proof,omitempty"`
	// SharePlanStartProof is the hub-issued one-time proof for a task-plan
	// Start click from an enrolled device on the center hub.
	SharePlanStartProof string `json:"share_plan_start_proof,omitempty"`
	// Human is the hub's word that a person's own app opens this conversation (POST /api/v1/assistant/conversations
	// with a full device's credential, decided as for SendParams.Human): its first message counts as theirs
	// (WithHumanStart). Set by the hub on that route only, never from the request; an older hub never sends it.
	Human bool `json:"human,omitempty"`
	// ReplyInput marks a legacy authenticated app start for missing-reply recovery, as in SendParams.
	ReplyInput bool `json:"reply_input,omitempty"`
	// WaitForStartReceipt tells the manager the hub owns the caller's deadline
	// and can still record a late answer on this same relay. Older hubs omit it.
	WaitForStartReceipt bool                `json:"wait_for_start_receipt,omitempty"`
	Method              string              `json:"method"`
	Path                string              `json:"path"`
	Query               string              `json:"query,omitempty"`
	Header              map[string][]string `json:"header,omitempty"`
	// AcceptBodyGzip is set by the hub for buffered replies it can pass through to a gzip-capable app.
	AcceptBodyGzip bool `json:"accept_body_gzip,omitempty"`
	// BodyStream is set on MethodHTTPStreamed only, in place of Body: where the body comes from.
	BodyStream *BodyStream `json:"body_stream,omitempty"`
	// Body stays the last field: hub/bus_forward.go httpParams appends it to the rest as written.
	Body []byte `json:"body,omitempty"`
}

// WithContext applies the trusted hub-authenticated fields of p onto ctx.
func (p HTTPRequest) WithContext(ctx context.Context) context.Context {
	ctx = WithHTTPRelayPrincipal(ctx, HTTPRelayPrincipal{Scopes: p.RouteScopes, ScopesKnown: p.RouteScopesKnown})
	if p.WaitForStartReceipt {
		ctx = WithStartReceiptWait(ctx)
	}
	if p.Caller != nil {
		ctx = devicewire.WithCaller(ctx, *p.Caller)
	}
	if p.ShareAuthority != nil {
		ctx = devicewire.WithShareAuthority(ctx, *p.ShareAuthority)
	}
	if p.AssistantShareAuthority != nil {
		ctx = devicewire.WithAssistantShareAuthority(ctx, *p.AssistantShareAuthority)
	}
	if p.ModeActor != nil {
		ctx = devicewire.WithModeActor(ctx, p.ModeActor)
	}
	if p.OwnerAnswer {
		ctx = devicewire.WithOwnerAnswer(ctx)
	}
	if p.ClarificationProof != "" {
		ctx = WithClarificationProof(ctx, p.ClarificationProof)
	}
	if p.HandoffApprover != nil {
		ctx = WithHandoffApprover(ctx, *p.HandoffApprover)
	}
	if p.SessionHandoff != nil {
		return WithSessionHandoff(ctx, p.SessionHandoff)
	}
	if p.Human {
		ctx = WithHumanStart(ctx)
	}
	if p.ReplyInput {
		ctx = WithReplyInput(ctx)
	}
	if p.ShareTurnStartProof != "" {
		ctx = WithShareTurnStartProof(ctx, p.ShareTurnStartProof)
	}
	if p.SharePlanStartProof != "" {
		ctx = WithSharePlanStartProof(ctx, p.SharePlanStartProof)
	}
	return ctx
}

// HTTPResponse is http.request's answer. Body uses the coding declared in Header, if any.
type HTTPResponse struct {
	ShareAuthority          *devicewire.ShareAuthority          `json:"share_authority,omitempty"`
	AssistantShareAuthority *devicewire.AssistantShareAuthority `json:"assistant_share_authority,omitempty"`
	Status                  int                                 `json:"status"`
	Header                  map[string][]string                 `json:"header,omitempty"`
	Body                    []byte                              `json:"body,omitempty"`
}

const (
	StarredImportPath        = "/api/v1/assistant/starred/import"
	StarredImportPreviewPath = StarredImportPath + "/preview"
	StarredImportBodyMax     = 8 << 20
)

// Routes are the routes the assistant answers (net/http patterns): the hub relays the apps' requests on them as
// http.request. The assistant registers exactly these (assistant.TestRoutesAreTheWireOnes).
var Routes = []string{
	"POST /api/v1/skills/import",
	"POST /api/v1/assistant/health/workouts",
	"GET /api/v1/sessions/archived",
	"POST /api/v1/sessions/{mid}/{sid}/archive",
	"POST /api/v1/sessions/{mid}/{sid}/unarchive",
	"POST /api/v1/sessions/{mid}/{sid}/autoname",
	"POST /api/v1/assistant/conversations/{id}/archive",
	"PUT /api/v1/assistant/conversations/{id}/tags",
	"DELETE /api/v1/assistant/conversations/{id}",
	"GET /api/v1/assistant/conversations/{id}/always",
	"GET /api/v1/assistant/standing-authorizations",
	"GET /api/v1/assistant/outbound-messages",
	"POST /api/v1/assistant/outbound-messages",
	"GET /api/v1/assistant/north-star",
	"DELETE /api/v1/assistant/standing-authorizations/{id}",
	"POST /api/v1/assistant/rule-suggestions/{id}/always",
	"POST /api/v1/assistant/rule-suggestions/{id}/not-now",
	"DELETE /api/v1/assistant/conversations/{id}/always/{hash}",
	"POST /api/v1/assistant/conversations/{id}/undelivered/{msg}/retry",
	"DELETE /api/v1/assistant/conversations/{id}/undelivered/{msg}",
	"POST /api/v1/assistant/conversations/{id}/unarchive",
	"POST /api/v1/assistant/conversations/{id}/stop",
	"GET /api/v1/assistant/reporters",
	"GET /api/v1/assistant/leaders",
	"POST /api/v1/assistant/directions",
	"POST /api/v1/assistant/directions/{id}/progress",
	"GET /api/v1/assistant/dispatch-policy",
	"PUT /api/v1/assistant/dispatch-policy",
	"GET /api/v1/assistant/dispatch-guard",
	"PUT /api/v1/assistant/dispatch-guard",
	"GET /api/v1/assistant/worker-presets",
	"GET /api/v1/assistant/start-defaults",
	"PUT /api/v1/assistant/start-defaults",
	"POST /api/v1/assistant/start-defaults/preview",
	"GET /api/v1/assistant/availability",
	"GET /api/v1/assistant/directions/tree",
	"GET /api/v1/assistant/directions/offers",
	"GET /api/v1/assistant/directions/{id}",
	"DELETE /api/v1/assistant/directions/offers/{id}",
	"POST /api/v1/assistant/directions/{id}/start",
	"POST /api/v1/assistant/directions/{id}/make",
	"POST /api/v1/assistant/directions/{id}/end",
	"POST /api/v1/assistant/route/agent",
	"POST /api/v1/assistant/agents/{mid}/{sid}/supervisor",
	"PUT /api/v1/assistant/directions/{id}/name",
	"PUT /api/v1/assistant/directions/{id}/notes",
	"PUT /api/v1/assistant/sessions/{mid}/{sid}/direction",
	"GET /api/v1/assistant/conversations/{id}/feed",
	"POST /api/v1/assistant/feed/{id}/dismiss",
	"POST /api/v1/assistant/feed/{id}/undo-dismiss",
	"POST /api/v1/assistant/conversations/{id}/route",
	"POST /api/v1/assistant/conversations/{id}/today",
	"GET /api/v1/assistant/tasks",
	"GET /api/v1/assistant/tasks/cron",
	"POST /api/v1/assistant/tasks",
	"POST /api/v1/assistant/tasks/input-context",
	"PUT /api/v1/assistant/tasks/{id}",
	"DELETE /api/v1/assistant/tasks/{id}",
	"POST /api/v1/assistant/tasks/{id}/run",
	"POST /api/v1/assistant/tasks/{id}/skip-next",
	"DELETE /api/v1/assistant/tasks/{id}/skip-next",
	"POST /api/v1/assistant/tasks/{id}/fresh",
	"DELETE /api/v1/assistant/tasks/{id}/start-grant",
	"GET /api/v1/assistant/places",
	"GET /api/v1/assistant/repositories",
	"GET /api/v1/assistant/repositories/{id}",
	"GET /api/v1/assistant/repositories/providers",
	"POST /api/v1/assistant/repositories/preview",
	"POST /api/v1/assistant/repositories",
	"PUT /api/v1/assistant/repositories/{id}",
	"DELETE /api/v1/assistant/repositories/{id}",
	"POST /api/v1/assistant/repositories/{id}/restore",
	"POST /api/v1/assistant/places",
	"PUT /api/v1/assistant/places/{id}",
	"DELETE /api/v1/assistant/places/{id}",
	"GET /api/v1/assistant/saved-prompts",
	"POST /api/v1/assistant/saved-prompts",
	"PUT /api/v1/assistant/saved-prompts/order",
	"PUT /api/v1/assistant/saved-prompts/{id}",
	"DELETE /api/v1/assistant/saved-prompts/{id}",
	"GET /api/v1/assistant/starred",
	"POST /api/v1/assistant/starred",
	"DELETE /api/v1/assistant/starred/{id}",
	"GET " + StarredImportPath,
	"POST " + StarredImportPreviewPath,
	"POST " + StarredImportPath,
	"GET /api/v1/assistant/runs",
	"GET /api/v1/assistant/routines",
	"PUT /api/v1/assistant/routines",
	"POST /api/v1/assistant/routines/{id}/run",
	"GET /api/v1/assistant/followups",
	"POST /api/v1/assistant/followups/{id}/run",
	"DELETE /api/v1/assistant/followups/{id}",
	"GET /api/v1/task-plans",
	"GET /api/v1/task-plans/{id}",
	"POST /api/v1/task-plans/{id}/start",
	"POST /api/v1/task-plans/{id}/workspace-preview",
	"POST /api/v1/task-plans/{id}/dismiss",
	"GET /api/v1/task-trust",
	"DELETE /api/v1/task-trust",
	// The todos (the assistant's todos.go, docs/assistant/todos.md).
	"GET /api/v1/todos",
	"GET /api/v1/todos/places",                // the To-dos places and counts (todo_view_routes.go, #10226); the literal wins over {id}
	"GET /api/v1/todos/{id}",                  // one to-do as the list has it, with its view
	"GET /api/v1/todos/{id}/images/{image}",   // one attached picture's exact bytes (todo_images.go, #11084)
	"GET /api/v1/todos/{id}/reports/{report}", // one card report's exact Markdown/text bytes (todo_reports_http.go, #32747)
	"GET /api/v1/todos/{id}/repositories",
	"GET /api/v1/todos/{id}/workspace-rules",
	"PUT /api/v1/todos/{id}/workspace-rules",
	"POST /api/v1/todos/{id}/workspace-naming/preview",
	"POST /api/v1/todos/{id}/workspace-naming/plans",
	"GET /api/v1/todos/{id}/workspace-naming/plans/{operation_id}",
	"POST /api/v1/assistant/workspace-naming/preview",
	"PUT /api/v1/todos/{id}/repositories",
	"PUT /api/v1/todos/{id}/repositories/{repo_id}/links",
	"POST /api/v1/todos",
	"PATCH /api/v1/todos/{id}",
	"DELETE /api/v1/todos/{id}",
	"PUT /api/v1/todos/{id}/spaces/{mid}/{space...}",
	"DELETE /api/v1/todos/{id}/spaces/{mid}/{space...}",
	"PUT /api/v1/todos/{id}/agents/{mid}/{sid}",
	"DELETE /api/v1/todos/{id}/agents/{mid}/{sid}",
	"GET /api/v1/todos/{id}/decisions",
	"GET /api/v1/todos/{id}/handoffs",
	"POST /api/v1/todos/{id}/handoff",
	"POST /api/v1/decisions",
	"GET /api/v1/decisions/{id}",
	"POST /api/v1/decisions/{id}/withdraw",
	"GET /api/v1/todos/{id}/timeline", // its conversation's rounds (todo_timeline.go, #10465)
	"POST /api/v1/todos/{id}/decisions",
	"PATCH /api/v1/todos/{id}/decisions/{did}",
	"PUT /api/v1/todos/{id}/thread",
	"DELETE /api/v1/todos/{id}/thread",
	"PUT /api/v1/todos/{id}/seen", // Got it on a Just finished to-do, and its Undo (todo_seen.go, #5707)
	"DELETE /api/v1/todos/{id}/seen",
	"PUT /api/v1/todos/{id}/restored", // Restore on an inactive to-do, and Someday and back (todo_marks.go, #10226)
	"PUT /api/v1/todos/{id}/someday",
	"DELETE /api/v1/todos/{id}/someday",
	"POST /api/v1/todos/{id}/accept",
	"POST /api/v1/todos/{id}/decision-dismiss",
	"POST /api/v1/todos/{id}/decision-undo-dismiss",
	// Any answer to a to-do's own ask, by the id its view lists (todo_asks_routes.go, #10465).
	"POST /api/v1/todos/{id}/asks/{ask}/answer",
	"POST /api/v1/later/{id}/handled", // a question that can wait, marked handled (later.go)
	"POST /api/v1/todos/{id}/done-check",
	"POST /api/v1/todos/{id}/retry",
	"POST /api/v1/todos/{id}/start/answer", // the startup question a task's start stopped on, answered (start_answer.go, #10365)
	"POST /api/v1/todos/import/reminders",
	// Its settings and its main conversation (profile.go, start.go).
	"GET /api/v1/assistant",
	"PUT /api/v1/assistant",
	"POST /api/v1/assistant/warm",
	"GET /api/v1/assistant/readiness",
	"POST /api/v1/assistant/readiness/dismiss",
	"GET /api/v1/assistant/memory",
	"PUT /api/v1/assistant/memory/{name}",
	"DELETE /api/v1/assistant/memory/{name}",
	"GET /api/v1/assistant/capabilities",
	"GET /api/v1/assistant/skills",
	"POST /api/v1/assistant/conversations",
	"POST /api/v1/assistant/conversations/{id}/compact",
	"PUT /api/v1/assistant/conversations/{id}/model", // the model a conversation's next messages run on (model_pick.go, #5033)
	"DELETE /api/v1/assistant/conversations/{id}/model",
	"POST /api/v1/assistant/main/new",
	"POST /api/v1/assistant/main/clear",
	"POST /api/v1/assistant/origins/backfill",
	// The channels (channels.go there, docs/extensions/channels.md "API").
	"GET /api/v1/channels",
	"GET /api/v1/channels/{id}",
	"PUT /api/v1/channels/{id}",
	"DELETE /api/v1/channels/{id}/binding",
	"POST /api/v1/assistant/conversations/{id}/views/{key}/actions",
	"POST /api/v1/assistant/conversations/{id}/views/{key}/html-actions",
	"POST /api/v1/channels/{id}/test",
	// The Lark bot's workbench: companion bots and their notices (feishu_companions.go there, docs/extensions/bots.md
	// "Companion bots").
	"PUT /api/v1/assistant/feishu/companions",
	"GET /api/v1/assistant/feishu/notices",
	"POST /api/v1/assistant/feishu/notices/action",
	"POST /api/v1/assistant/feishu/workbench",
	// The knowledge base (the assistant's kb_routes.go, docs/assistant/knowledge.md "App API").
	"GET /api/v1/kb/{kind}",
	"GET /api/v1/kb/{kind}/{id}",
	"PUT /api/v1/kb/{kind}/{id}",
	"DELETE /api/v1/kb/projects/{id}",
	"GET /api/v1/kb-trash",
	"POST /api/v1/kb-trash/{id}/restore",
	"GET /api/v1/kb/moments/{id}",
	"GET /api/v1/kb/chats/{id}/context",
	"GET /api/v1/kb/chats/{id}/days/{day}",
	"GET /api/v1/kb-search",
	// A project's lessons from accepted tasks (task_lessons_routes.go there, #12295): the owner's apps only.
	"GET /api/v1/kb/projects/{id}/lessons",
	"PUT /api/v1/kb/projects/{id}/lessons/{lesson}",
	"DELETE /api/v1/kb/projects/{id}/lessons/{lesson}",
	// The assistant's chat search (searchindex there, docs/protocol/protocol.md "Assistant chat search", #6282).
	"GET /api/v1/assistant/search",
	"GET /api/v1/assistant/history",
	"PUT /api/v1/assistant/history",
	"GET /api/v1/assistant/segments",
	"PUT /api/v1/assistant/segments",
	"GET /api/v1/assistant/conversations/{id}/segments",
	"POST /api/v1/assistant/conversations/{id}/switch",
	"GET /api/v1/assistant/conversations/{id}/switch/{operation}",
	// A batch of those switches (internal/assistant/convswitch, docs/assistant/assistant.md, #14222).
	"POST /api/v1/assistant/conversation-switches",
	"GET /api/v1/assistant/conversation-switches/{batch}",
	// The selection: what the knowledge base brings in and keeps (kb_selection.go there).
	"GET /api/v1/kb/selection",
	"PUT /api/v1/kb/selection",
	"GET /api/v1/kb/selection/candidates",
}

// SocketRoutes are the assistant's routes that upgrade to a WebSocket. The hub relays them over a relay stream
// (extwire.MethodAccept) to the default manager, as it relays the extensions' routes, never as http.request; the
// manager's extensions layer hands them to the assistant (extmgr.Options.AssistantSocket). The assistant serves exactly
// these on its socket handler (assistant.Service.ServeSocket).
const (
	DictationSocket = "GET /api/v1/assistant/dictation"
	A2ARPC          = "POST /api/v1/a2a/{mid}/{sid}/rpc"
	A2ACard         = "GET /api/v1/a2a/{mid}/{sid}/.well-known/agent-card.json"
)

var SocketRoutes = []string{RecordingAudioSocketRoute, DictationSocket, A2ARPC, A2ACard}
