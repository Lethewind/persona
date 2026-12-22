package ext

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Typed calls, both ways, for the extension points whose calls the schemas describe (wire.Calls: the connector, the
// channel, the knowledge base and the sent-as-user ledger; schema/extension/connector.schema.json, channel.schema.json
// and kb.schema.json).

// MethodFunc answers one method of a namespace.
type MethodFunc func(ctx context.Context, params json.RawMessage) (any, error)

// Method is a MethodFunc from a function of the method's params and answer types (wire.ConnectorThreadParams →
// wire.ConnectorThreadPage): params that do not decode are refused.
func Method[P, R any](f func(ctx context.Context, p P) (R, error)) MethodFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p P
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, &Error{Message: "params: " + err.Error()}
			}
		}
		return f(ctx, p)
	}
}

// Methods are a namespace's methods by name, without the namespace ("status" for connector.status).
type Methods map[string]MethodFunc

// For is the namespace's Handler, for the contributions given (none: any): a call naming another contribution is
// no_contribution, a method not in m unknown_method. A connector program answers what its capabilities declare:
//
//	Namespaces: map[string]ext.Handler{ext.ConnectorNamespace: ext.Methods{
//		"status": ext.Method(func(ctx context.Context, p wire.ConnectorParams) (wire.ConnectorStatus, error) {
//			return wire.ConnectorStatus{State: wire.ConnectorStateOk}, nil
//		}),
//	}.For("example")}
func (m Methods) For(contributions ...string) Handler {
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if c := Contribution(params); c != "" && len(contributions) > 0 && !slices.Contains(contributions, c) {
			return nil, NoContribution(c)
		}
		f, ok := m[method]
		if !ok {
			return nil, UnknownMethod(method)
		}
		return f(ctx, params)
	}
}

// Empty is the answer of a call that answers nothing ({}: inbox.reply, logout, options.set…).
type Empty = wire.Empty

// ConnectorNamespace is the connectors extension point's: every call of docs/protocol/connector-protocol.md is
// connector.<method>, with the connector's id as the contribution.
const ConnectorNamespace = "connector"

// RepositoryNamespace is the repository_providers extension point's: the manager asks repo.parse, repo.check, repo.link
// and the optional repo.describe and repo.pr_status (schema/extension/repository.schema.json), with the repository_providers item's id as the
// contribution. A provider answers them with ext.Methods under this namespace.
const RepositoryNamespace = "repo"

// DeployNamespace is the deployment_verifiers extension point's: the manager asks deploy.check
// (schema/extension/deployment.schema.json), with the deployment_verifiers item's id as the contribution.
// A verifier answers it with ext.Methods under this namespace.
const DeployNamespace = "deploy"

// OffloadNamespace is the disk_offload extension point's: the manager asks offload.inventory, offload.run, offload.job
// and the optional offload.cancel (schema/extension/offload.schema.json), with the disk_offload item's id as the
// contribution. A provider answers them with ext.Methods under this namespace.
const OffloadNamespace = "offload"

// CloudNamespace is the cloud_hosts extension point's: the manager asks cloud.instances, cloud.instance, cloud.action
// and the optional cloud.snapshots (schema/extension/cloud.schema.json), with the cloud_hosts item's id as the
// contribution. A provider answers them with ext.Methods under this namespace.
const CloudNamespace = "cloud"

// CodeIntelNamespace is the code_intelligence extension point's: the manager asks code_intel.status, definition,
// implementation, references, hover and symbols (schema/extension/code_intelligence.schema.json), with the
// code_intelligence item's id as the contribution. A provider answers them with ext.Methods under this namespace.
const CodeIntelNamespace = "code_intel"

// SentNamespace is the hub's own namespace for the sent-as-user ledger: RecordSent is sent.record.
const SentNamespace = "sent"

// ConnectorChanged tells the hub a connector's chats, items or inbox changed (wire.ConnectorScope*): it reads them
// soon.
func (h *Hub) ConnectorChanged(contribution, scope string) error {
	return h.Notify(ConnectorNamespace+".changed", wire.ConnectorChangedEvent{Contribution: contribution, Scope: scope})
}

// LoadSecret is what the connector keeps in the hub (a session, a token): nil when nothing is.
func (h *Hub) LoadSecret(ctx context.Context, contribution string) ([]byte, error) {
	var s wire.ConnectorSecret
	if err := h.Call(ctx, ConnectorNamespace+".secrets.load", wire.ConnectorParams{Contribution: contribution}, &s); err != nil {
		return nil, err
	}
	if s.Data == "" {
		return nil, nil
	}
	return base64.StdEncoding.DecodeString(s.Data)
}

// SaveSecret replaces what the connector keeps in the hub. Secrets go only here: never into files or logs.
func (h *Hub) SaveSecret(ctx context.Context, contribution string, data []byte) error {
	return h.Call(ctx, ConnectorNamespace+".secrets.save",
		wire.ConnectorSecretSaveParams{Contribution: contribution, Data: base64.StdEncoding.EncodeToString(data)}, nil)
}

// DeleteSecret forgets what the connector keeps in the hub (at logout).
func (h *Hub) DeleteSecret(ctx context.Context, contribution string) error {
	return h.Call(ctx, ConnectorNamespace+".secrets.delete", wire.ConnectorParams{Contribution: contribution}, nil)
}

// PutPosts keeps a feed's public posts in the knowledge base's post archive (a connector that declares archive).
func (h *Hub) PutPosts(ctx context.Context, p wire.ConnectorPostsPutParams) (wire.ConnectorPostsPut, error) {
	return callHub[wire.ConnectorPostsPut](ctx, h, ConnectorNamespace+".posts.put", p)
}

// PutItems keeps a connector's documents, meetings and calendar events in the knowledge base's unified item store
// (a connector that declares items and has the archive feed switched on). The hub binds the source to this
// connector; the answer carries the written/updated/skipped counts of the single ingestion core.
func (h *Hub) PutItems(ctx context.Context, p wire.ConnectorItemsPutParams) (wire.ConnectorItemsPut, error) {
	return callHub[wire.ConnectorItemsPut](ctx, h, ConnectorNamespace+".items.put", p)
}

// PutComments replaces the comments of one of the connector's archived posts.
func (h *Hub) PutComments(ctx context.Context, p wire.ConnectorPostsCommentsParams) error {
	return h.Call(ctx, ConnectorNamespace+".posts.comments", p, nil)
}

// PendingPosts are the archived posts whose comments to read again.
func (h *Hub) PendingPosts(ctx context.Context, p wire.ConnectorPostsPendingParams) (wire.ConnectorPostsPending, error) {
	return callHub[wire.ConnectorPostsPending](ctx, h, ConnectorNamespace+".posts.pending", p)
}

// ArchivedChats are the chats the knowledge base has under one of the connector's sources, with how far each is.
func (h *Hub) ArchivedChats(ctx context.Context, p wire.ConnectorArchiveChatsParams) (wire.ConnectorArchivedChats, error) {
	return callHub[wire.ConnectorArchivedChats](ctx, h, ConnectorNamespace+".archive.chats", p)
}

// RecordSent tells the hub about a message the connector sent in the user's name outside the hub's write gate (a read
// tool that also replies, say), for the hub's sent-as-user ledger. The connector must declare sends_as_user in the
// manifest (connectors[].sends_as_user), else the hub answers permission_denied; the hub itself says it was this
// extension's and that it was let through on its own (auto), so p carries only where it went and what it said (Target
// is a JSON object of short values: a chat, a thread, recipients…). Call it after the send went out: a failure here
// never undoes it, so a send that cannot be recorded is still a send.
func (h *Hub) RecordSent(ctx context.Context, p wire.ConnectorSentRecordParams) error {
	return h.Call(ctx, SentNamespace+".record", p, nil)
}

// GhToken is a computer's gh token, for an extension granted gh_login. Keep it in memory only.
func (h *Hub) GhToken(ctx context.Context, p wire.ConnectorGhTokenParams) (string, error) {
	t, err := callHub[wire.ConnectorGhToken](ctx, h, ConnectorNamespace+".credentials.gh_token", p)
	return t.Token, err
}

// ChannelNamespace is the channel extension point's (docs/extensions/channels.md "4. Contributing a channel"): the hub calls
// channel.send, channel.typing and channel.edit; the program calls ChannelReceive and ChannelStatus.
const ChannelNamespace = "channel"

// ChannelReceive hands the hub one of the owner's messages (only the owner's); it returns once the hub has it, not
// after the turn. The same message id again is taken once.
func (h *Hub) ChannelReceive(ctx context.Context, contribution string, m wire.ChannelMessage) error {
	return h.Call(ctx, ChannelNamespace+".receive", wire.ChannelReceiveParams{Contribution: contribution, Message: m}, nil)
}

// ChannelStatus says how a channel without a connector is doing (wire.ChannelState*).
func (h *Hub) ChannelStatus(ctx context.Context, p wire.ChannelStatusParams) error {
	return h.Call(ctx, ChannelNamespace+".status", p, nil)
}

// CannotSend is channel.send's error while there is nowhere to send to yet (before the owner's first message): the
// hub does not try again.
func CannotSend(why string) error { return &Error{Code: wire.ChannelErrorCodeCannotSend, Message: why} }

// The knowledge base (docs/extensions/extensions.md "Knowledge base RPC"): the permission kb.read (kb.write for KBUpdate,
// KBPutRecording and KBPutDoc) in the manifest's permissions.hub, granted by the user. The recording enhancement calls
// each need their own same-named, explicitly granted scope. Errors carry wire.KBErrorCode* or permission_denied.

// KBList is one kind's entities, a page at a time (next_offset).
func (h *Hub) KBList(ctx context.Context, p wire.KBListParams) (wire.KBListResult, error) {
	return callHub[wire.KBListResult](ctx, h, "kb.list", p)
}

// KBImportCheckpoint reads the selected import's current progress.
func (h *Hub) KBImportCheckpoint(ctx context.Context) (wire.KBImportCheckpointResult, error) {
	return callHub[wire.KBImportCheckpointResult](ctx, h, "kb.import_checkpoint", wire.KBImportCheckpointParams{})
}

// KBSentMarkers reads sent-as-user annotations for the approved import and day.
func (h *Hub) KBSentMarkers(ctx context.Context, p wire.KBSentMarkersParams) (wire.KBSentMarkersResult, error) {
	return callHub[wire.KBSentMarkersResult](ctx, h, "kb.sent_markers", p)
}

// KBRecent is what came in from every source since a time, newest first, a page at a time (next_offset).
func (h *Hub) KBRecent(ctx context.Context, p wire.KBRecentParams) (wire.KBRecentResult, error) {
	return callHub[wire.KBRecentResult](ctx, h, "kb.recent", p)
}

// KBGet is one entity, with its most recent messages.
func (h *Hub) KBGet(ctx context.Context, p wire.KBGetParams) (wire.KBGetResult, error) {
	return callHub[wire.KBGetResult](ctx, h, "kb.get", p)
}

// KBDay is a chat's messages of one day.
func (h *Hub) KBDay(ctx context.Context, p wire.KBDayParams) (wire.KBDayResult, error) {
	return callHub[wire.KBDayResult](ctx, h, "kb.day", p)
}

// KBSearch is the lines that match a query.
func (h *Hub) KBSearch(ctx context.Context, p wire.KBSearchParams) (wire.KBSearchResult, error) {
	return callHub[wire.KBSearchResult](ctx, h, "kb.search", p)
}

// KBUpdate changes an entity's fields (kb.write).
func (h *Hub) KBUpdate(ctx context.Context, p wire.KBUpdateParams) (wire.KBUpdateResult, error) {
	return callHub[wire.KBUpdateResult](ctx, h, "kb.update", p)
}

// KBPutRecording creates or updates the extension's own recording with its minutes and, optionally, its transcript
// (kb.write; docs/extensions/extensions.md "Writing recordings and minutes"). The same params again change nothing.
func (h *Hub) KBPutRecording(ctx context.Context, p wire.KBPutRecordingParams) (wire.KBPutRecordingResult, error) {
	return callHub[wire.KBPutRecordingResult](ctx, h, "kb.put_recording", p)
}

// KBPutDoc creates or idempotently updates the extension's own controlled document (kb.write).
func (h *Hub) KBPutDoc(ctx context.Context, p wire.KBPutDocParams) (wire.KBPutDocResult, error) {
	return callHub[wire.KBPutDocResult](ctx, h, "kb.put_doc", p)
}

// KBPutSpeakerTurns imports a raw speaker timeline into a supported recording. It needs the kb.put_speaker_turns
// scope, granted by name only. Same run and body are idempotent; a reused run with another body returns run_reused.
func (h *Hub) KBPutSpeakerTurns(ctx context.Context, p wire.KBPutSpeakerTurnsParams) (wire.KBPutSpeakerTurnsResult, error) {
	return callHub[wire.KBPutSpeakerTurnsResult](ctx, h, "kb.put_speaker_turns", p)
}

// KBAckRecordingAudio deletes a fully consumed day recording's staged PCM.
// It requires the separately named kb.ack_recording_audio permission.
func (h *Hub) KBAckRecordingAudio(ctx context.Context, p wire.KBAckRecordingAudioParams) (wire.KBAckRecordingAudioResult, error) {
	return callHub[wire.KBAckRecordingAudioResult](ctx, h, "kb.ack_recording_audio", p)
}

// KBReadRecordingAudio reads bounded raw PCM16 16 kHz mono audio and the held spans. It needs the
// kb.read_recording_audio scope, granted by name only. Missing audio returns audio_not_found; a gap at the requested
// position returns no bytes and a next_from_seconds position.
func (h *Hub) KBReadRecordingAudio(ctx context.Context, p wire.KBReadRecordingAudioParams) (wire.KBReadRecordingAudioResult, error) {
	return callHub[wire.KBReadRecordingAudioResult](ctx, h, "kb.read_recording_audio", p)
}

// KBRegenerateRecap asks the existing asynchronous round to regenerate a recording's minutes or day recap. It needs
// the kb.regenerate_recap scope, granted by name only. The result is an acknowledgment, not the new recap.
func (h *Hub) KBRegenerateRecap(ctx context.Context, p wire.KBRegenerateRecapParams) (wire.KBRegenerateRecapResult, error) {
	return callHub[wire.KBRegenerateRecapResult](ctx, h, "kb.regenerate_recap", p)
}

// KBOwner is the user's name, aliases and identities.
func (h *Hub) KBOwner(ctx context.Context) (wire.KBOwner, error) {
	return callHub[wire.KBOwner](ctx, h, "kb.owner", wire.KBOwnerParams{})
}

// ModelComplete asks a model for one answer (permission models): it runs on the extension's own purpose in Settings ›
// Model configuration, which the user chooses; no key and no budget. With JSONSchema the result's JSON has the answer
// decoded. Errors carry wire.ModelErrorCode* or permission_denied; model_paused (wire.ModelPause) is worth trying
// again after its until, model_refused (wire.ModelRefusal) is not: the same input is declined again.
// With wire.HubCapabilityModelCacheSystem, set CacheSystem to request caching of a stable system prompt.
// With wire.HubCapabilityModelCandidateEffort, use Candidates in place of Models to set each model's effort.
// The result and failed attempts report only explicitly requested levels that took effect.
func (h *Hub) ModelComplete(ctx context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	return callHub[wire.ModelCompleteResult](ctx, h, "model.complete", p)
}

func (h *Hub) ActivityRead(ctx context.Context, params wire.ActivityReadParams) (wire.ActivityReadResult, error) {
	return callHub[wire.ActivityReadResult](ctx, h, "activity.read", params)
}

// The user's conversations with the assistant (docs/extensions/extensions.md "Assistant conversations"): the
// permission assistant.read, read-only, only the assistant's own space and only words. Telling the main conversation
// something is a call of its own, AssistantEvent below.

// AssistantConversations lists the conversations last active since a time, newest first, a page at a time.
func (h *Hub) AssistantConversations(ctx context.Context, p wire.AssistantConversationsParams) (wire.AssistantConversationsResult, error) {
	return callHub[wire.AssistantConversationsResult](ctx, h, "assistant.conversations", p)
}

// AssistantMessages is one conversation's messages after a seq, in time order; continue with NextSeq while set.
func (h *Hub) AssistantMessages(ctx context.Context, p wire.AssistantMessagesParams) (wire.AssistantMessagesResult, error) {
	return callHub[wire.AssistantMessagesResult](ctx, h, "assistant.messages", p)
}

// AssistantSessionPlaces resolves up to 200 known conversation or task-session ids to their logical roots and
// authoritative main/space/project coordinates (assistant.read). Unknown ids come back found=false.
func (h *Hub) AssistantSessionPlaces(ctx context.Context, p wire.AssistantSessionPlacesParams) (wire.AssistantSessionPlacesResult, error) {
	return callHub[wire.AssistantSessionPlacesResult](ctx, h, "assistant.session_places", p)
}

// AssistantMemory lists the assistant's memory entries (docs/extensions/extensions.md "Assistant memory"): the
// permission assistant.memory.read, read-only, only the assistant's own space; IncludeContent adds their text.
func (h *Hub) AssistantMemory(ctx context.Context, p wire.AssistantMemoryParams) (wire.AssistantMemoryResult, error) {
	return callHub[wire.AssistantMemoryResult](ctx, h, "assistant.memory", p)
}

// AssistantDataStatus is what the assistant reads now of this extension's data contributions, what waits to be adopted
// and why a file is not used (docs/extensions/extensions.md "Assistant content from the data directory"). No
// permission: only the extension's own.
func (h *Hub) AssistantDataStatus(ctx context.Context) (wire.AssistantDataStatusResult, error) {
	return callHub[wire.AssistantDataStatusResult](ctx, h, "assistant.data_status", wire.AssistantDataStatusParams{})
}

// MachinesPairLink requests a one-time active-mode pairing link (persona://link?...) for a pending link computer
// (permission machines.pair; #12798). Newly added computers still require the owner's confirmation.
func (h *Hub) MachinesPairLink(ctx context.Context, p wire.MachinesPairLinkParams) (wire.MachinesPairLinkResult, error) {
	return callHub[wire.MachinesPairLinkResult](ctx, h, "machines.pair_link", p)
}

// MachinesStatus reads one computer's current connection and confirmation status (permission machines.read or
// machines.pair; #12798).
func (h *Hub) MachinesStatus(ctx context.Context, p wire.MachinesStatusParams) (wire.MachinesStatusResult, error) {
	return callHub[wire.MachinesStatusResult](ctx, h, "machines.status", p)
}

func (h *Hub) MachineUsageSnapshot(ctx context.Context, params wire.MachineUsageParams) (wire.MachineUsageSnapshot, error) {
	return callHub[wire.MachineUsageSnapshot](ctx, h, "machines.usage_snapshot", params)
}

func (h *Hub) RunReview(ctx context.Context, params wire.ReviewRunParams) (wire.ReviewRunResult, error) {
	return callHub[wire.ReviewRunResult](ctx, h, "review.run", params)
}

// MachinesExec executes one bounded command on a confirmed, online computer after the owner approves it on a
// confirmation card (permission machines.exec, granted by name only; #16741).
func (h *Hub) MachinesExec(ctx context.Context, p wire.MachinesExecParams) (wire.MachinesExecResult, error) {
	return callHub[wire.MachinesExecResult](ctx, h, "machines.exec", p)
}

// BrowserMachines lists computers that have a browser backend enabled (permission browser.run; #12866).
func (h *Hub) BrowserMachines(ctx context.Context, p wire.BrowserMachinesParams) (wire.BrowserMachinesResult, error) {
	return callHub[wire.BrowserMachinesResult](ctx, h, "browser.machines", p)
}

// BrowserRun runs a script inside an extension-isolated browser task space on a paired computer (permission
// browser.run; #12866).
func (h *Hub) BrowserRun(ctx context.Context, p wire.BrowserRunParams) (wire.BrowserRunResult, error) {
	return callHub[wire.BrowserRunResult](ctx, h, "browser.run", p)
}

// AssistantEvent tells the assistant's main conversation (or an explicit active owner assistant conversation when
// p.ConversationID is set) what the extension observed (permission assistant.events, docs/extensions/extensions.md
// "Assistant events"). The assistant gets it as an extension's report, never as the user's words, and decides what to
// tell the user. An event with the same Key as one of this extension's still waiting behind a running turn replaces it,
// unless Replace is wire.AssistantEventReplaceFalse. Errors carry wire.AssistantErrorCode* or permission_denied:
// no_main_conversation (when ConversationID is empty and no main conversation exists), not_found (when an explicit
// ConversationID does not match an active owner assistant conversation), rate_limited (data {retry_after}),
// queue_full and invalid_params; assistant_offline and machine_offline are worth trying again.
func (h *Hub) AssistantEvent(ctx context.Context, p wire.AssistantEventParams) (wire.AssistantEventResult, error) {
	return callHub[wire.AssistantEventResult](ctx, h, "assistant.event", p)
}

// DeviceRelayDevices lists online paired full-access devices advertising a named relay channel over /api/v1/ws
// (permission device.relay:<channel>, named grant only).
func (h *Hub) DeviceRelayDevices(ctx context.Context, p wire.DeviceRelayDevicesParams) (wire.DeviceRelayDevicesResult, error) {
	return callHub[wire.DeviceRelayDevicesResult](ctx, h, "device.relay.devices", p)
}

// DeviceRelayCall relays one opaque JSON payload to a specific paired device on a named channel without cross-device
// fallback (permission device.relay:<channel>, named grant only).
func (h *Hub) DeviceRelayCall(ctx context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
	return callHub[wire.DeviceRelayCallResult](ctx, h, "device.relay.call", p)
}

// DeviceRelayCancel cancels an in-flight relay call started by this extension on a named channel
// (permission device.relay:<channel>, named grant only).
func (h *Hub) DeviceRelayCancel(ctx context.Context, p wire.DeviceRelayCancelParams) (wire.DeviceRelayCancelResult, error) {
	return callHub[wire.DeviceRelayCancelResult](ctx, h, "device.relay.cancel", p)
}

// APIBroadcast sends an api.broadcast event notification to online apps (docs/extensions/extensions.md
// "App endpoints"). event is written as the top-level "type" field and must match one of the events declared by the
// extension's api contribution, otherwise the hub drops and logs it. payload may be nil, a map[string]any, or any
// value that marshals to a JSON object; it is never mutated.
func (h *Hub) APIBroadcast(ctx context.Context, event string, payload any) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if h == nil || h.p == nil {
		return ErrClosed
	}
	event = strings.TrimSpace(event)
	if event == "" {
		return errors.New("ext: api broadcast event type is required")
	}
	body, err := apiBroadcastBody(event, payload)
	if err != nil {
		return err
	}
	return h.Notify("api.broadcast", body)
}

func apiBroadcastBody(event string, payload any) (map[string]any, error) {
	if payload == nil {
		return map[string]any{"type": event}, nil
	}
	if m, ok := payload.(map[string]any); ok {
		out := maps.Clone(m)
		if out == nil {
			out = map[string]any{}
		}
		out["type"] = event
		return out, nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return map[string]any{"type": event}, nil
	}
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("ext: api broadcast payload must marshal to a JSON object")
	}
	var out map[string]any
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	out["type"] = event
	return out, nil
}

func callHub[R any](ctx context.Context, h *Hub, method string, params any) (R, error) {
	var r R
	err := h.Call(ctx, method, params, &r)
	return r, err
}
