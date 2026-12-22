package conformance_test

// The plugin protocol's schemas (schema/extension/connector.schema.json, channel.schema.json, kb.schema.json, todos.schema.json, leaders.schema.json, models.schema.json, repository.schema.json, offload.schema.json, cloud.schema.json, code_intelligence.schema.json) describe what the server's
// own code sends and reads: every call and event they list is held to the Go types the hub and connector/serve put on
// the wire, field by field, and every connector method the server knows is in them. The schema is what an extension
// is written from; this keeps it from drifting from the code.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const schemaDir = "../../../../schema/extension"

// goTypes are the Go types each definition a call names is on the wire. Params under the plugin protocol carry the
// contribution besides (extension.Targeted adds it).
var goTypes = map[string]any{
	"SupervisorProjectionTrackSupervisor": assistantwire.TrackSupervisor{},
	"SpaceSupervisorProjection":           wire.SpaceSupervisorProjection{},
	"ScopedSupervisorProjection":          wire.ScopedSupervisorProjection{},
	"Empty":                               struct{}{},

	"UIQueryParams": wire.UIQueryParams{},
	"UIQueryResult": wire.UIQueryResult{},

	"ConnectorParams":                extension.Target{},
	"ConnectorStatus":                connector.Status{},
	"ConnectorManifest":              serve.Manifest{},
	"ConnectorCatalog":               connector.CatalogResult{},
	"ConnectorCatalogCallParams":     connector.CatalogQuery{},
	"ConnectorTools":                 serve.ToolsResult{},
	"ConnectorCallParams":            serve.CallParams{},
	"ConnectorCallResult":            serve.CallResult{},
	"ConnectorDescribeResult":        serve.DescribeResult{},
	"ConnectorDoParams":              serve.DoParams{},
	"ConnectorRecallParams":          serve.RecallParams{},
	"ConnectorRecallResult":          serve.RecallResult{},
	"ConnectorRecallCanParams":       serve.RecallCanParams{},
	"ConnectorRecallCanResult":       serve.RecallCanResult{},
	"ConnectorRecallDoParams":        serve.RecallDoParams{},
	"ConnectorRecallDoResult":        serve.RecallDoResult{},
	"ConnectorOutboundPrepareParams": serve.OutboundPrepareParams{},
	"ConnectorOutboundPrepareResult": serve.OutboundPrepareResult{},
	"ConnectorOutboundSendParams":    serve.OutboundSendParams{},
	"ConnectorOutboundSendResult":    serve.OutboundSendResult{},

	"OutboundPrepareParams":         wire.OutboundPrepareParams{},
	"OutboundPrepareResult":         wire.OutboundPrepareResult{},
	"OutboundObserveParams":         wire.OutboundObserveParams{},
	"ConnectorThreadParams":         serve.ThreadParams{},
	"ConnectorThreadPage":           connector.ThreadPage{},
	"ConnectorMediaParams":          serve.MediaParams{},
	"ConnectorMedia":                connector.Media{},
	"ConnectorCollectResult":        serve.CollectResult{},
	"ConnectorInboxThing":           connector.InboxThing{},
	"ConnectorInboxReply":           serve.ReplyParams{},
	"ConnectorSettleParams":         serve.SettleParams{},
	"ConnectorSettled":              serve.SettleResult{},
	"ConnectorChangesParams":        serve.ChangesParams{},
	"ConnectorChangesResult":        serve.ChangesResult{},
	"ConnectorHistoryChats":         serve.HistoryChatsResult{},
	"ConnectorHistoryParams":        serve.HistoryParams{},
	"ConnectorHistoryPage":          connectorwire.HistoryPage{},
	"ConnectorHistoryAnchorsParams": serve.HistoryAnchorsParams{},
	"ConnectorHistoryAnchors":       connectorwire.HistoryAnchors{},
	"ConnectorItems":                serve.ItemsResult{},
	"ConnectorDocTitleParams":       serve.DocTitleParams{},
	"ConnectorDocTitle":             serve.DocTitleResult{},
	"ConnectorSnapshotParams":       serve.SnapshotParams{},
	"ConnectorSnapshot":             connector.SnapshotData{},
	"ConnectorGroupToolParams":      connector.GroupToolCall{},
	"ConnectorGroupAppendParams":    connector.GroupAppend{},
	"ConnectorGroupFallbackParams":  connector.GroupFallback{},
	"ConnectorGroupFallback":        connector.GroupFallbackResult{},
	"ConnectorLoginParams":          serve.LoginParams{},
	"ConnectorPrompt":               connector.Prompt{},
	"ConnectorOptions":              serve.OptionsResult{},
	"ConnectorOptionsParams":        serve.OptionsParams{},
	"ConnectorMachineParams":        serve.MachineParams{},
	"ConnectorAuthSource":           serve.AuthSource{},
	"ConnectorAuth":                 serve.AuthView{},
	"ConnectorSecret":               serve.SecretData{},
	"ConnectorSecretSaveParams":     serve.SecretData{},
	"ConnectorPostsPutParams":       serve.PostsPutParams{},
	"ConnectorPostsPut":             serve.PostsPutResult{},
	"ConnectorItemsPutParams":       serve.ItemsPutParams{},
	"ConnectorItemsPut":             serve.ItemsPutResult{},
	"ConnectorPostsCommentsParams":  serve.PostsCommentsParams{},
	"ConnectorPostsPendingParams":   serve.PostsPendingParams{},
	"ConnectorPostsPending":         serve.PostsPendingResult{},
	"ConnectorArchiveChatsParams":   serve.ArchiveChatsParams{},
	"ConnectorArchivedChats":        serve.ArchiveChatsResult{},
	"ConnectorGhTokenParams":        serve.GhTokenParams{},
	"ConnectorGhToken":              serve.GhTokenResult{},
	"ConnectorChangedEvent":         serve.ChangedEvent{},
	"ConnectorInitParams":           serve.InitParams{},
	"ConnectorSentRecordParams":     connector.SentRecordParams{},

	"ChannelReceiveParams": channel.ReceiveParams{},
	"ChannelStatusParams":  channel.StatusParams{},
	"ChannelSendParams":    channel.SendParams{},
	"ChannelSendResult":    channel.SendResult{},
	"ChannelTypingParams":  channel.TypingParams{},
	"ChannelEditParams":    channel.EditParams{},

	"KBListParams":               assistantwire.KBListParams{},
	"KBListResult":               assistantwire.KBListResult{},
	"KBGetParams":                assistantwire.KBGetParams{},
	"KBGetResult":                assistantwire.KBGetResult{},
	"KBDayParams":                assistantwire.KBDayParams{},
	"KBDayResult":                assistantwire.KBDayResult{},
	"KBSearchParams":             assistantwire.KBSearchParams{},
	"KBSearchResult":             assistantwire.KBSearchResult{},
	"KBUpdateParams":             assistantwire.KBUpdateParams{},
	"KBUpdateResult":             assistantwire.KBUpdateResult{},
	"KBRecentParams":             assistantwire.KBRecentParams{},
	"KBRecentResult":             assistantwire.KBRecentResult{},
	"KBOwnerParams":              struct{}{},
	"KBPutRecordingParams":       recordingwire.RecordingWrite{},
	"KBPutRecordingResult":       recordingwire.RecordingWriteResult{},
	"KBPutDocParams":             kbwire.DocWrite{},
	"KBPutDocResult":             kbwire.DocWriteResult{},
	"KBPutSpeakerTurnsParams":    assistantwire.KBPutSpeakerTurnsParams{},
	"KBPutSpeakerTurnsResult":    assistantwire.KBPutSpeakerTurnsResult{},
	"KBReadRecordingAudioParams": assistantwire.KBReadRecordingAudioParams{},
	"KBReadRecordingAudioResult": assistantwire.KBReadRecordingAudioResult{},
	"KBAckRecordingAudioParams":  assistantwire.KBAckRecordingAudioParams{},
	"KBRegenerateRecapParams":    assistantwire.KBRegenerateRecapParams{},
	"KBAckRecordingAudioResult":  assistantwire.KBAckRecordingAudioResult{},
	"KBRegenerateRecapResult":    assistantwire.KBRegenerateRecapResult{},
	"KBOwner":                    assistantwire.KBOwner{},
	// The selected import provider's reads (extmgr/extension_kb_provider.go): the manager decodes kb.sent_markers'
	// params into assistantwire.KBImportQuery, takes kb.import_checkpoint's only as an empty object, and the assistant
	// answers both with the generated wire results (assistant/knowledge/kb_provider.go).
	"KBImportCheckpointParams": struct{}{},
	"KBImportCheckpointResult": wire.KBImportCheckpointResult{},
	"KBSentMarkersParams":      assistantwire.KBImportQuery{},
	"KBSentMarkersResult":      wire.KBSentMarkersResult{},
	"KBChangedEvent":           assistantwire.KBChanged{},
	"KBForgottenEvent":         assistantwire.KBForgottenEvent{},

	"AssistantEventParams":            assistantwire.AssistantEventParams{},
	"AssistantEventResult":            assistantwire.AssistantEventResult{},
	"AssistantConversationsParams":    assistantwire.AssistantConversationsParams{},
	"AssistantConversationsResult":    assistantwire.AssistantConversationsResult{},
	"AssistantSessionPlacesParams":    assistantwire.AssistantSessionPlacesParams{},
	"AssistantSessionPlacesResult":    assistantwire.AssistantSessionPlacesResult{},
	"AssistantMessagesParams":         assistantwire.AssistantMessagesParams{},
	"AssistantMessagesResult":         assistantwire.AssistantMessagesResult{},
	"AssistantEntriesParams":          proto.AssistantEntriesParams{},
	"AssistantEntriesResult":          proto.AssistantEntriesResult{},
	"AssistantMemoryDeliveriesParams": proto.AssistantMemoryDeliveriesParams{},
	"AssistantMemoryDelivery":         proto.AssistantMemoryDelivery{},
	"AssistantMemoryDeliveriesResult": proto.AssistantMemoryDeliveriesResult{},
	"AssistantEntriesChangedEvent":    proto.AssistantEntriesChanged{},
	"AssistantEntryRule":              proto.AssistantEntryRule{},
	"AssistantFactEntry":              proto.AssistantFactEntry{},
	"AssistantFactValidTime":          proto.AssistantFactValidTime{},
	"AssistantFactbookConfig":         assistantwire.FactbookConfig{},
	"AssistantRulebookScope":          assistantwire.RulebookScope{},
	"AssistantRulebookAudience":       assistantwire.RulebookAudience{},
	"AssistantRulebookWriters":        assistantwire.RulebookWriters{},
	"AssistantRulebookMaterialize":    assistantwire.RulebookMaterialize{},
	"AssistantRulebookConfig":         assistantwire.RulebookConfig{},
	"AssistantRulebooksListParams":    assistantwire.RulebooksListParams{},
	"AssistantRulebooksListResult":    assistantwire.RulebooksListResult{},
	"AssistantEntriesWriteParams":     assistantwire.EntriesWriteParams{},
	"AssistantEntriesWriteResult":     assistantwire.EntriesWriteResult{},
	"AssistantEntriesWithdrawParams":  assistantwire.EntriesWithdrawParams{},
	"AssistantEntriesWithdrawResult":  assistantwire.EntriesWithdrawResult{},
	"AssistantMemoryParams":           assistantwire.AssistantMemoryParams{},
	"AssistantMemoryResult":           assistantwire.AssistantMemoryResult{},
	"AssistantDataStatusParams":       assistantwire.AssistantDataStatusParams{},
	"AssistantDataStatusResult":       assistantwire.AssistantDataStatusResult{},
	"AssistantGateRulesParams":        wire.AssistantGateRulesParams{},
	"AssistantGateRulesResult":        wire.AssistantGateRulesResult{},

	"ActivityReadParams":      wire.ActivityReadParams{},
	"ActivityReadResult":      wire.ActivityReadResult{},
	"AppointmentQuery":        wire.AppointmentQuery{},
	"AppointmentAvailability": wire.AppointmentAvailability{},
	"AppointmentBookParams":   wire.AppointmentBookParams{},
	"AppointmentBooking":      wire.AppointmentBooking{},
	"AppointmentOccurrence":   wire.AppointmentOccurrence{},

	"AppointmentRingParams":   wire.AppointmentRingParams{},
	"AppointmentRingResult":   wire.AppointmentRingResult{},
	"AppointmentStatusParams": wire.AppointmentStatusParams{},
	"AppointmentCallStatus":   wire.AppointmentCallStatus{},

	"StylePlace":          assistantwire.TonePlace{},
	"StyleResolution":     assistantwire.ToneResolution{},
	"StyleCurrentQuery":   assistantwire.ToneCurrentQuery{},
	"StyleSet":            assistantwire.ToneSet{},
	"StyleProposal":       assistantwire.ToneProposal{},
	"StyleProposalQuery":  assistantwire.ToneProposalQuery{},
	"StyleProposalStatus": assistantwire.ToneProposalStatus{},

	"ModelCompleteParams":        assistantwire.ModelCompleteParams{},
	"ModelCompleteResult":        assistantwire.ModelCompleteResult{},
	"ModelPause":                 assistantwire.ModelPause{},
	"ModelInvalidOutput":         assistantwire.ModelInvalidOutput{},
	"ModelImageInputUnsupported": assistantwire.ModelImageInputUnsupported{},

	"TranscriptionStartParams":  assistantwire.TranscriptionStartParams{},
	"TranscriptionStartResult":  assistantwire.TranscriptionStartResult{},
	"TranscriptionAudioParams":  assistantwire.TranscriptionAudioParams{},
	"TranscriptionJobParams":    assistantwire.TranscriptionJobParams{},
	"TranscriptionFinishResult": assistantwire.TranscriptionFinishResult{},
	"TranscriptionSegment":      assistantwire.TranscriptionSegment{},
	"TranscriptionGap":          assistantwire.TranscriptionGap{},

	"TodoChangedEvent":  assistantwire.TodoChangedEvent{},
	"TodoDecisionEvent": assistantwire.TodoDecisionEvent{},

	"LeaderChangedEvent": assistantwire.LeaderChangedEvent{},
	"LeaderReportEvent":  assistantwire.LeaderReportEvent{},

	// The manager calls a repository provider with the generated wire types and reads its answers into them
	// (extmgr/repository_providers.go), re-checking each answer before it is used.
	"RepoParseParams":    wire.RepoParseParams{},
	"RepoParseResult":    wire.RepoParseResult{},
	"RepoCheckParams":    wire.RepoCheckParams{},
	"RepoLinkParams":     wire.RepoLinkParams{},
	"RepoLinkResult":     wire.RepoLinkResult{},
	"RepoDescribeParams": wire.RepoDescribeParams{},
	"RepoDescribeResult": wire.RepoDescribeResult{},
	"RepoPRStatusParams": wire.RepoPRStatusParams{},
	"RepoPRStatusResult": wire.RepoPRStatusResult{},

	"DeployCheckParams": wire.DeployCheckParams{},
	"DeployCheckResult": wire.DeployCheckResult{},

	"LarkTenantTokenParams": wire.LarkTenantTokenParams{},
	"LarkTenantTokenResult": wire.LarkTenantTokenResult{},
	"LarkUserTokenParams":   wire.LarkUserTokenParams{},
	"LarkUserTokenResult":   wire.LarkUserTokenResult{},
	"LarkEndpointParams":    wire.LarkEndpointParams{},
	"LarkEndpointResult":    wire.LarkEndpointResult{},

	// The manager calls a disk_offload provider with the generated wire types and reads its answers into them
	// (extmgr/extension_offload.go), re-checking each answer before it is used.
	"OffloadInventoryParams": wire.OffloadInventoryParams{},
	"OffloadInventory":       wire.OffloadInventory{},
	"OffloadRunParams":       wire.OffloadRunParams{},
	"OffloadRunResult":       wire.OffloadRunResult{},
	"OffloadJobParams":       wire.OffloadJobParams{},
	"OffloadJob":             wire.OffloadJob{},

	// The manager calls a cloud_hosts provider with the generated wire types and reads its answers into them
	// (extmgr/extension_cloud.go), re-checking each answer before it is used.
	"CloudInstancesParams": wire.CloudInstancesParams{},
	"CloudInstanceList":    wire.CloudInstanceList{},
	"CloudInstanceParams":  wire.CloudInstanceParams{},
	"CloudInstance":        wire.CloudInstance{},
	"CloudActionParams":    wire.CloudActionParams{},
	"CloudActionResult":    wire.CloudActionResult{},
	"CloudSnapshotsParams": wire.CloudSnapshotsParams{},
	"CloudSnapshotList":    wire.CloudSnapshotList{},

	// The manager asks a code_intelligence provider with the generated wire params and reads its answers into the
	// generated results (extmgr/code_intelligence.go), trimming each before the file viewer gets it.
	"CodeIntelStatusParams":    wire.CodeIntelStatusParams{},
	"CodeIntelStatusResult":    wire.CodeIntelStatusResult{},
	"CodeIntelPositionParams":  wire.CodeIntelPositionParams{},
	"CodeIntelFileParams":      wire.CodeIntelFileParams{},
	"CodeIntelLocationsResult": wire.CodeIntelLocationsResult{},
	"CodeIntelHoverResult":     wire.CodeIntelHoverResult{},
	"CodeIntelSymbolsResult":   wire.CodeIntelSymbolsResult{},

	// The manager asks a routine_facts contribution with the generated wire params and reads its answer into the
	// generated result (extmgr/routine_contributions.go), re-checking it before the routine uses it.
	"RoutineFactsParams": wire.RoutineFactsParams{},
	"RoutineFactsResult": wire.RoutineFactsResult{},

	// The extension SDK answers schedule.run from Program.Schedules (sdk/go/ext/schedules.go); the manager-side
	// scheduler that sends the call lands in the later runner slice of #13402.
	"ScheduleRunParams":        wire.ScheduleRunParams{},
	"ScheduleRunResult":        wire.ScheduleRunResult{},
	"InboxScopeListParams":     wire.InboxScopeListParams{},
	"InboxScopeListResult":     wire.InboxScopeListResult{},
	"InboxScopeChannelsParams": wire.InboxScopeChannelsParams{},
	"InboxScopeChannelsResult": wire.InboxScopeChannelsResult{},

	// The mcp_tools protocol's calls (schema/extension/mcp_tools.schema.json, #13401) use the generated wire params and
	// results; the manager's call path that sends them lands in the following #13401 slices.
	"MCPToolCallParams":     wire.MCPToolCallParams{},
	"MCPToolDoParams":       wire.MCPToolDoParams{},
	"MCPToolCallResult":     wire.MCPToolCallResult{},
	"MCPToolDescribeResult": wire.MCPToolDescribeResult{},

	// The manager asks a model_channels contribution with the generated wire params and reads its live spec into
	// the generated result (extmgr/extension_model_channels.go), validating before applying to stored channels.
	"ModelChannelDescribeParams": wire.ModelChannelDescribeParams{},
	"ModelChannelSpec":           wire.ModelChannelSpec{},
	"ModelChannelChangedEvent":   wire.ModelChannelChangedEvent{},

	"MachinesPairLinkParams": wire.MachinesPairLinkParams{},
	"MachinesPairLinkResult": wire.MachinesPairLinkResult{},
	"MachinesStatusParams":   wire.MachinesStatusParams{},
	"MachinesStatusResult":   wire.MachinesStatusResult{},
	"MachineUsageParams":     wire.MachineUsageParams{},
	"MachineUsageSnapshot":   wire.MachineUsageSnapshot{},
	"ReviewRunParams":        wire.ReviewRunParams{},
	"ReviewRunResult":        wire.ReviewRunResult{},
	"SpeechProvider":         wire.SpeechProvider{},
	"SpeechInfo":             wire.SpeechInfo{},
	"SpeechSpeakParams":      wire.SpeechSpeakParams{},
	"MachinesExecParams":     wire.MachinesExecParams{},
	"MachinesExecResult":     wire.MachinesExecResult{},

	// Interactive PTY terminal session calls and events (extmgr/extension_terminal.go, #16741).
	"TerminalOpenParams":   wire.TerminalOpenParams{},
	"TerminalOpenResult":   wire.TerminalOpenResult{},
	"TerminalInputParams":  wire.TerminalInputParams{},
	"TerminalResizeParams": wire.TerminalResizeParams{},
	"TerminalCloseParams":  wire.TerminalCloseParams{},
	"TerminalFrameEvent":   wire.TerminalFrameEvent{},
	"TerminalClosedEvent":  wire.TerminalClosedEvent{},

	// The manager decodes an extension's browser calls into the generated wire types and answers with them
	// (extmgr/extension_browser.go).
	"BrowserMachinesParams": wire.BrowserMachinesParams{},
	"BrowserMachinesResult": wire.BrowserMachinesResult{},
	"BrowserRunParams":      wire.BrowserRunParams{},
	"BrowserRunResult":      wire.BrowserRunResult{},

	// The manager forwards device relay calls to the hub using the generated wire types
	// (extmgr/extension_device_relay.go, hub/device_relay.go).
	"DeviceRelayDevicesParams": wire.DeviceRelayDevicesParams{},
	"DeviceRelayDevicesResult": wire.DeviceRelayDevicesResult{},
	"DeviceRelayCallParams":    wire.DeviceRelayCallParams{},
	"DeviceRelayCallResult":    wire.DeviceRelayCallResult{},
	"DeviceRelayCancelParams":  wire.DeviceRelayCancelParams{},
	"DeviceRelayCancelResult":  wire.DeviceRelayCancelResult{},

	"SecretsKeyParams":    wire.SecretsKeyParams{},
	"SecretsGetResult":    wire.SecretsGetResult{},
	"SecretsPutParams":    wire.SecretsPutParams{},
	"SecretsPutResult":    wire.SecretsPutResult{},
	"SecretsDeleteResult": wire.SecretsDeleteResult{},
	"SecretsListParams":   wire.SecretsListParams{},
	"SecretsListResult":   wire.SecretsListResult{},

	// Storage params are the actual manager-engine decoder types. Dynamic result
	// objects are validated against these wire DTOs before committing/acknowledging.
	"StorageEmptyParams":       struct{}{},
	"StorageRequestResult":     wire.StorageRequestResult{},
	"StorageKeyParams":         storage.KeyParams{},
	"StorageEntry":             storage.Entry{},
	"StorageListParams":        storage.ListParams{},
	"StorageListResult":        wire.StorageListResult{},
	"StorageTransactionParams": storage.Transaction{},
	"StorageTransactionResult": wire.StorageTransactionResult{},
	"StorageQueueListParams":   storage.QueueList{},
	"StorageQueueListResult":   wire.StorageQueueListResult{},
	"StorageEnqueueParams":     storage.Enqueue{},
	"StorageJobResult":         wire.StorageJobResult{},
	"StorageClaimParams":       storage.Claim{},
	"StorageClaimResult":       wire.StorageClaimResult{},
	"StorageRenewParams":       storage.Renew{},
	"StorageSettleParams":      storage.Settle{},
	"StorageDeleteResult":      wire.StorageDeleteResult{},
	"StorageRetryParams":       storage.Retry{},
	"StorageBlobCreateParams":  storage.CreateBlob{},
	"StorageBlobCreateResult":  wire.StorageBlobCreateResult{},
	"StorageBlobWriteParams":   storage.WriteBlob{},
	"StorageBlobWriteResult":   wire.StorageBlobWriteResult{},
	"StorageBlobMutateParams":  storage.MutateBlob{},
	"StorageBlobFinishResult":  wire.StorageBlobFinishResult{},
	"StorageBlobReadParams":    storage.ReadBlob{},
	"StorageBlobReadResult":    wire.StorageBlobReadResult{},
}

// The calls of the server the schemas must list: the connector methods connector/serve answers and calls (the bare
// opening's init aside), the channel methods, the knowledge-base methods the hub forwards for extensions, and its
// events.
var serverCalls = []string{
	serve.MManifest, serve.MStatus, serve.MLoginStep, serve.MLogout, serve.MChanges, serve.MCollect, serve.MReply,
	serve.MCatalog, serve.MCatalogCall, serve.MTools, serve.MCall, serve.MActions, serve.MDescribe, serve.MDo,
	serve.MRecall, serve.MRecallCan, serve.MRecallDo, serve.MOutboundPrepare, serve.MOutboundSend, serve.MThread, serve.MMedia, serve.MItems,
	serve.MDocTitle, serve.MArchiveMedia, serve.MSnapshot, serve.MGroupTool, serve.MGroupAppend, serve.MGroupFallback,
	serve.MOptionsGet, serve.MOptionsSet, serve.MSettle, serve.MMachineOnline, serve.MAuthGet, serve.MAuthSet,
	serve.MSecretsLoad, serve.MSecretsSave, serve.MSecretsDelete, serve.MPostsPut, serve.MItemsPut,
	serve.MPostsComments,
	serve.MPostsPending, serve.MArchiveChats, serve.MGhToken, serve.EChanged, serve.MHistoryChats, serve.MHistory,
	serve.MHistoryAnchors,
}

// sent.record is the hub's own (extmgr answers it for a connector that declares sends_as_user), outside the
// connector protocol's namespace.
var sentCalls = []string{connector.MethodSentRecord}

var channelCalls = []string{channel.MReceive, channel.MStatus, channel.MSend, channel.MTyping, channel.MEdit}

var kbCalls = []string{assistantwire.MethodKBList, assistantwire.MethodKBGet, assistantwire.MethodKBDay,
	assistantwire.MethodKBSearch, assistantwire.MethodKBUpdate, assistantwire.MethodKBOwner, assistantwire.MethodKBRecent,
	assistantwire.MethodKBPutRecording, assistantwire.MethodKBPutDoc,
	assistantwire.MethodKBPutSpeakerTurns, assistantwire.MethodKBReadRecordingAudio, assistantwire.MethodKBAckRecordingAudio, assistantwire.MethodKBRegenerateRecap,
	// The selected import provider's reads; extmgr answers them itself (extmgr/extension_kb_provider.go).
	"kb.import_checkpoint", "kb.sent_markers",
	"event." + assistantwire.EventKBChanged, "event." + assistantwire.EventKBForgotten}

// The model call the hub forwards for extensions granted models (models.schema.json).
var modelCalls = []string{assistantwire.MethodModelComplete}

// The transcription calls the hub forwards for extensions granted transcription (transcription.schema.json).
var transcriptionCalls = []string{assistantwire.MethodTranscriptionStart, assistantwire.MethodTranscriptionAudio,
	assistantwire.MethodTranscriptionFinish, assistantwire.MethodTranscriptionCancel}

// The assistant's conversations the hub forwards for extensions granted assistant.read, its memory for those granted
// assistant.memory.read (assistant.schema.json), what it reads back of an extension's data contributions
// (assistant_data.schema.json), and the events for those granted assistant.events (assistant.schema.json).
var assistantCalls = []string{assistantwire.MethodAssistantConversations, assistantwire.MethodAssistantMessages,
	assistantwire.MethodAssistantSessionPlaces, assistantwire.MethodAssistantMemory, assistantwire.MethodAssistantDataStatus, assistantwire.MethodAssistantEntriesList,
	assistantwire.MethodAssistantMemoryDeliveriesList, "event." + assistantwire.EventAssistantEntriesChanged,
	assistantwire.MethodAssistantRulebooksList, assistantwire.MethodAssistantEntriesWrite, assistantwire.MethodAssistantEntriesWithdraw,
	assistantwire.MethodAssistantEvent, extwire.MethodAssistantGateRules}

// The tone cards' calls for extensions granted style.read or style.write (style.schema.json).
var styleCalls = []string{assistantwire.MethodStyleResolve, assistantwire.MethodStyleCurrent, assistantwire.MethodStylePropose,
	assistantwire.MethodStyleProposal}

var appointmentCalls = []string{assistantwire.MethodAppointmentsAvailability, assistantwire.MethodAppointmentsBook,
	assistantwire.MethodAppointmentsCancel, assistantwire.MethodAppointmentsFinish,
	assistantwire.MethodAppointmentsRing, assistantwire.MethodAppointmentsStatus}

// The to-do events the hub tells the extensions granted todos.read (todos.schema.json).
var todoCalls = []string{"event." + assistantwire.EventTodoChanged, "event." + assistantwire.EventTodoDecision}

// The leader events the hub tells the extensions granted leaders.read (leaders.schema.json).
var leaderCalls = []string{"event." + assistantwire.EventLeaderChanged, "event." + assistantwire.EventLeaderReport}

// The calls the manager makes to a repository_providers contribution's program (repository.schema.json).
var repoCalls = []string{ext.RepositoryNamespace + ".parse", ext.RepositoryNamespace + ".check", ext.RepositoryNamespace + ".link",
	ext.RepositoryNamespace + ".describe", ext.RepositoryNamespace + ".pr_status"}

// The call the manager makes to a deployment_verifiers contribution's program (deployment.schema.json).
var deployCalls = []string{ext.DeployNamespace + ".check"}

// The call the manager makes to a routine_facts contribution's program (routine.schema.json;
// extmgr/routine_contributions.go).
var routineCalls = []string{"routine_facts.collect"}

// The calls and events of a model_channels contribution's program (model_channel.schema.json;
// extmgr/extension_model_channels.go).
var modelChannelCalls = []string{"model_channel.describe", "model_channel.changed"}

// The calls the manager makes to a disk_offload contribution's program (offload.schema.json).
var offloadCalls = []string{ext.OffloadNamespace + ".inventory", ext.OffloadNamespace + ".run", ext.OffloadNamespace + ".job",
	ext.OffloadNamespace + ".cancel"}

// The calls the manager makes to a cloud_hosts contribution's program (cloud.schema.json).
var cloudCalls = []string{ext.CloudNamespace + ".instances", ext.CloudNamespace + ".instance", ext.CloudNamespace + ".action",
	ext.CloudNamespace + ".snapshots"}

// The calls the manager makes to a code_intelligence contribution's program (code_intelligence.schema.json).
var codeIntelCalls = []string{ext.CodeIntelNamespace + ".status", ext.CodeIntelNamespace + ".definition",
	ext.CodeIntelNamespace + ".implementation", ext.CodeIntelNamespace + ".references", ext.CodeIntelNamespace + ".hover",
	ext.CodeIntelNamespace + ".symbols"}

var storageCalls = []string{"storage.request", "storage.get", "storage.list", "storage.transaction",
	"storage.queue.list", "storage.queue.enqueue", "storage.queue.claim", "storage.queue.renew", "storage.queue.ack", "storage.queue.forget", "storage.queue.retry",
	"storage.blob.create", "storage.blob.write", "storage.blob.finish", "storage.blob.delete", "storage.blob.read"}

var deviceRelayCalls = []string{"device.relay.devices", "device.relay.call", "device.relay.cancel"}

func TestPluginSchemasListTheServersCalls(t *testing.T) {
	var want []string
	for _, m := range serverCalls {
		want = append(want, serve.InPlugin(m))
	}
	for _, m := range channelCalls {
		want = append(want, channel.InPlugin(m))
	}
	want = append(want, kbCalls...)
	want = append(want, todoCalls...)
	want = append(want, leaderCalls...)
	want = append(want, modelCalls...)
	want = append(want, transcriptionCalls...)
	want = append(want, assistantCalls...)
	want = append(want, sentCalls...)
	want = append(want, storageCalls...)
	want = append(want, deviceRelayCalls...)
	want = append(want, repoCalls...)
	want = append(want, deployCalls...)
	want = append(want, offloadCalls...)
	want = append(want, cloudCalls...)
	want = append(want, codeIntelCalls...)
	want = append(want, routineCalls...)
	want = append(want, modelChannelCalls...)
	want = append(want, styleCalls...)
	want = append(want, appointmentCalls...)
	for _, name := range want {
		if _, ok := wire.Calls[name]; !ok {
			t.Errorf("%s: the server has it, schema/extension does not list it (x-methods / x-events)", name)
		}
	}
	for name := range wire.Calls {
		if (strings.HasPrefix(name, serve.Namespace+".") || strings.HasPrefix(name, channel.Namespace+".") ||
			strings.HasPrefix(name, "kb.") || strings.HasPrefix(name, "event.kb.") || strings.HasPrefix(name, "event.todo.") || strings.HasPrefix(name, "event.leader.") || strings.HasPrefix(name, "sent.") || strings.HasPrefix(name, "model.") || strings.HasPrefix(name, "model_channel.") || strings.HasPrefix(name, "transcription.") || strings.HasPrefix(name, "assistant.") || strings.HasPrefix(name, "storage.") || strings.HasPrefix(name, "device.relay.") || strings.HasPrefix(name, ext.RepositoryNamespace+".") || strings.HasPrefix(name, ext.DeployNamespace+".") || strings.HasPrefix(name, ext.OffloadNamespace+".") || strings.HasPrefix(name, ext.CloudNamespace+".") || strings.HasPrefix(name, ext.CodeIntelNamespace+".") || strings.HasPrefix(name, "routine_facts.") || strings.HasPrefix(name, "style.") || strings.HasPrefix(name, "appointments.")) &&
			!slices.Contains(want, name) {
			t.Errorf("%s: schema/extension lists it, the server has no such call", name)
		}
	}
	if c := wire.Calls[serve.InPlugin(serve.EChanged)]; !c.Event || c.From != "program" {
		t.Errorf("connector.changed: %+v, want an event from the program", c)
	}
}

// The capabilities the schema lists (what an extension's author declares) are the ones the hub knows, and recall is
// spelled as the hub reads it.
func TestConnectorSchemaCapabilitiesAreTheHubs(t *testing.T) {
	for _, c := range wire.ConnectorCapabilities {
		if !connector.Known(connector.Capability(c)) {
			t.Errorf("the schema lists the capability %q, this hub does not know it", c)
		}
	}
	if wire.ConnectorCapabilityRecall != string(connector.CapRecall) || !slices.Contains(wire.ConnectorCapabilities, string(connector.CapRecall)) {
		t.Errorf("recall: the schema says %q, the hub %q", wire.ConnectorCapabilityRecall, connector.CapRecall)
	}
}

func TestPluginSchemasFollowTheGoTypes(t *testing.T) {
	s := loadSchemas(t)
	defs := map[string]bool{}
	for _, c := range wire.Calls {
		defs[c.Params] = true
		if c.Result != "" {
			defs[c.Result] = true
		}
	}
	defs["ConnectorInitParams"] = true
	defs["SpeechProvider"] = true
	defs["SpaceSupervisorProjection"] = true
	defs["SupervisorProjectionTrackSupervisor"] = true
	defs["ScopedSupervisorProjection"] = true
	defs["SpeechInfo"] = true
	defs["SpeechSpeakParams"] = true
	names := make([]string, 0, len(defs))
	for d := range defs {
		names = append(names, d)
	}
	sort.Strings(names)
	for _, d := range names {
		v, ok := goTypes[d]
		if !ok {
			t.Errorf("%s: no Go type to hold it to (add it to goTypes)", d)
			continue
		}
		s.compare(t, d, s.def(t, d), reflect.TypeOf(v), map[string]bool{})
	}
}

// The mention opt-in is a wire contract, not only a server-side branch: the manifest admits its kind, channel.receive
// carries its origin/context and owner attestation, and the generated SDK exposes those same fields (#11130).
func TestMentionChannelContractInSchemasAndGeneratedSDK(t *testing.T) {
	s := loadSchemas(t)
	kind := s.def(t, "ChannelItem")["properties"].(map[string]any)["kind"].(map[string]any)
	if !slices.Contains(asSlice(kind["enum"]), any("mention")) {
		t.Errorf("ChannelItem.kind enum %v does not admit mention", kind["enum"])
	}
	props := s.def(t, "ChannelMessage")["properties"].(map[string]any)
	typ := reflect.TypeOf(wire.ChannelMessage{})
	for jsonName, goName := range map[string]string{"chat": "Chat", "topic": "Topic", "context": "Context", "owner": "Owner"} {
		if _, ok := props[jsonName]; !ok {
			t.Errorf("ChannelMessage.%s is missing from channel.schema.json", jsonName)
		}
		field, ok := typ.FieldByName(goName)
		if !ok {
			t.Errorf("generated wire.ChannelMessage.%s is missing", goName)
			continue
		}
		if got := strings.Split(field.Tag.Get("json"), ",")[0]; got != jsonName {
			t.Errorf("generated wire.ChannelMessage.%s has JSON name %q, want %q", goName, got, jsonName)
		}
	}
}

// The opt-in and its owner/guest boundary are extension-author facing too: both channel guides name the exact target
// and make clear that a non-owner request does not enter main (#11130).
func TestMentionChannelOptInIsDocumented(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("../../../../docs/extensions", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	channels := read("channels.md")
	for _, want := range []string{`"kind": "mention"`, `target: {kind: "main"}`, "owner", "guest"} {
		if !strings.Contains(channels, want) {
			t.Errorf("channels.md does not document %q", want)
		}
	}
	lark := read("lark-agent.md")
	for _, want := range []string{`target: {kind: "main"}`, "channel.receive", "guest conversation", "non-owner"} {
		if !strings.Contains(lark, want) {
			t.Errorf("lark-agent.md does not document %q", want)
		}
	}
}

// What the program fixtures (connector/testdata/wire/<program>) answer holds to the schemas.
func TestConnectorFixturesHoldToTheSchemas(t *testing.T) {
	byFile := map[string]string{
		"actions.describe": "connector.actions.describe", "actions.do": "connector.actions.do",
		"actions.list": "connector.actions.list", "archive.changes": "connector.archive.changes",
		"inbox.collect": "connector.inbox.collect", "login.step": "connector.login.step",
		"login.step.done": "connector.login.step", "login.step.refused": "connector.login.step",
		"status": "connector.status", "thread.page": "connector.thread.page", "tools.call": "connector.tools.call",
		"catalog.list": "connector.catalog.list", "tools.list": "connector.tools.list", "history.chats": "connector.history.chats",
		"archive.history": "connector.archive.history", "archive.history.start": "connector.archive.history",
		"archive.history.unreadable": "connector.archive.history", "archive.history.paced": "connector.archive.history",
		"history.anchors": "connector.history.anchors",
	}
	dirs, _ := filepath.Glob("../../connector/testdata/wire/*")
	if len(dirs) == 0 {
		t.Fatal("no connector wire fixtures")
	}
	for _, dir := range dirs {
		files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
		for _, f := range files {
			name := strings.TrimSuffix(filepath.Base(f), ".json")
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			var err2 error
			switch name {
			case "persona-plugin":
				err2 = wire.ValidateJSON("Manifest", raw)
			case "initialize":
				err2 = wire.ValidateJSON("InitializeResult", raw)
			case "changed":
				err2 = wire.ValidateParams("connector.changed", raw)
			default:
				call, ok := byFile[name]
				if !ok {
					t.Errorf("%s: which call answers it? (add it to byFile)", f)
					continue
				}
				err2 = wire.ValidateResult(call, raw)
			}
			if err2 != nil {
				t.Errorf("%s: %v", f, err2)
			}
		}
	}
}

type schemas map[string]map[string]any // file → its JSON

func loadSchemas(t *testing.T) schemas {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(schemaDir, "*.schema.json"))
	s := schemas{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		s[filepath.Base(f)] = doc
	}
	return s
}

func (s schemas) def(t *testing.T, name string) map[string]any {
	t.Helper()
	for _, doc := range s {
		if d, ok := doc["$defs"].(map[string]any)[name].(map[string]any); ok {
			return d
		}
	}
	t.Fatalf("no definition %s in schema/extension", name)
	return nil
}

func (s schemas) ref(t *testing.T, ref string) (string, map[string]any) {
	t.Helper()
	_, name, _ := strings.Cut(ref, "#/$defs/")
	return name, s.def(t, name)
}

var (
	timeType = reflect.TypeOf(time.Time{})
	rawType  = reflect.TypeOf(json.RawMessage{})
)

// compare holds the schema node at to the Go type g: the same JSON kind, and for an object the same fields.
var (
	marshalerType   = reflect.TypeFor[json.Marshaler]()
	unmarshalerType = reflect.TypeFor[json.Unmarshaler]()
)

func (s schemas) compare(t *testing.T, at string, node map[string]any, g reflect.Type, seen map[string]bool) {
	t.Helper()
	for g.Kind() == reflect.Pointer {
		g = g.Elem()
	}
	switch asString(node["x-legacy-type"]) {
	case "string":
		if g.Kind() != reflect.String {
			t.Errorf("%s: x-legacy-type says string, Go has %s", at, g)
		}
		return
	case "number":
		if g.Kind() != reflect.Float64 && g.Kind() != reflect.Float32 {
			t.Errorf("%s: x-legacy-type says number, Go has %s", at, g)
		}
		return
	case "map:string":
		if g.Kind() != reflect.Map || g.Elem().Kind() != reflect.String {
			t.Errorf("%s: x-legacy-type says map:string, Go has %s", at, g)
		}
		return
	}
	if ref, ok := node["$ref"].(string); ok {
		name, target := s.ref(t, ref)
		if target["type"] == "string" {
			s.compare(t, at, target, g, seen)
			return
		}
		key := name + "|" + g.String()
		if seen[key] {
			return
		}
		seen[key] = true
		s.compare(t, at+"→"+name, target, g, seen)
		return
	}
	if choices, ok := node["oneOf"].([]any); ok && len(choices) == 2 {
		a, _ := choices[0].(map[string]any)
		b, _ := choices[1].(map[string]any)
		if a["type"] == "null" {
			s.compare(t, at, b, g, seen)
			return
		}
		if b["type"] == "null" {
			s.compare(t, at, a, g, seen)
			return
		}
	}
	if disc := asString(node["x-discriminator"]); disc != "" {
		if choices := asSlice(node["oneOf"]); len(choices) > 0 {
			if g.Kind() != reflect.Struct {
				t.Errorf("%s: the schema says discriminated union (%s), Go has %s", at, disc, g)
				return
			}
			fields := map[string]goField{}
			jsonFields(g, fields)
			df, ok := fields[disc]
			if !ok {
				t.Errorf("%s.%s: discriminator in the schema, not in Go's %s", at, disc, g)
			} else {
				if df.omitempty {
					t.Errorf("%s.%s: discriminator in the schema, Go's %s leaves it out when empty", at, disc, g)
				}
				if df.typ.Kind() != reflect.String {
					t.Errorf("%s.%s: discriminator is string, Go has %s", at, disc, df.typ)
				}
			}
			merged := map[string]map[string]any{}
			for _, choice := range choices {
				cm, _ := choice.(map[string]any)
				ref := asString(cm["$ref"])
				if ref == "" {
					t.Errorf("%s: union branch without $ref", at)
					continue
				}
				vname, variant := s.ref(t, ref)
				vprops, _ := variant["properties"].(map[string]any)
				dnode, _ := vprops[disc].(map[string]any)
				if _, ok := dnode["const"].(string); !ok {
					t.Errorf("%s→%s.%s: variant discriminator lacks string const", at, vname, disc)
				}
				for pname, pv := range vprops {
					if pname == disc {
						continue
					}
					pm, _ := pv.(map[string]any)
					if _, exists := merged[pname]; !exists {
						merged[pname] = pm
					}
				}
			}
			for pname, pm := range merged {
				f, ok := fields[pname]
				if !ok {
					t.Errorf("%s.%s: in the schema, not in Go's %s", at, pname, g)
					continue
				}
				s.compare(t, at+"."+pname, pm, f.typ, seen)
			}
			for fname := range fields {
				if fname == disc {
					continue
				}
				if _, ok := merged[fname]; !ok {
					t.Errorf("%s.%s: Go's %s sends it, the schema does not say it", at, fname, g)
				}
			}
			return
		}
	}
	kind := func(want ...reflect.Kind) {
		t.Helper()
		if !slices.Contains(want, g.Kind()) {
			t.Errorf("%s: the schema says %v, Go has %s", at, node["type"], g)
		}
	}
	switch node["type"] {
	case nil:
		if asString(node["x-opaque"]) != "" && g.Implements(marshalerType) && reflect.PointerTo(g).Implements(unmarshalerType) {
			return
		}
		if g != rawType && g.Kind() != reflect.Interface {
			t.Errorf("%s: the schema says any JSON, Go has %s", at, g)
		}
	case "string":
		switch {
		case node["format"] == "date-time":
			if g != timeType {
				t.Errorf("%s: the schema says a date-time, Go has %s", at, g)
			}
		case g.Kind() == reflect.Slice && g.Elem().Kind() == reflect.Uint8:
			if !strings.Contains(strings.ToLower(asString(node["description"])), "base64") {
				t.Errorf("%s: Go writes bytes as base64, the schema does not say so", at)
			}
		default:
			kind(reflect.String)
		}
	case "integer":
		kind(reflect.Int, reflect.Int32, reflect.Int64)
	case "number":
		kind(reflect.Float64, reflect.Float32)
	case "boolean":
		if asString(node["x-tristate"]) != "" {
			// An optional boolean whose absence means something: a closed type of its own that reads and writes
			// the boolean itself (assistantwire.EventReplace).
			if !g.Implements(marshalerType) || !reflect.PointerTo(g).Implements(unmarshalerType) {
				t.Errorf("%s: the schema says x-tristate, Go's %s does not read and write its own JSON", at, g)
			}
			return
		}
		kind(reflect.Bool)
	case "array":
		if g.Implements(marshalerType) && reflect.PointerTo(g).Implements(unmarshalerType) && node["items"] == nil {
			return
		}
		kind(reflect.Slice, reflect.Array)
		if g.Kind() == reflect.Slice || g.Kind() == reflect.Array {
			items, _ := node["items"].(map[string]any)
			s.compare(t, at+"[]", items, g.Elem(), seen)
		}
	case "object":
		props, _ := node["properties"].(map[string]any)
		if props == nil && node["additionalProperties"] != false {
			if g.Kind() == reflect.Struct && g.Implements(marshalerType) && reflect.PointerTo(g).Implements(unmarshalerType) {
				if f, ok := g.FieldByName("AdditionalProperties"); ok && f.Type.Kind() == reflect.Map {
					return
				}
			}
			kind(reflect.Map)
			if ap, ok := node["additionalProperties"].(map[string]any); ok && g.Kind() == reflect.Map {
				s.compare(t, at+"{}", ap, g.Elem(), seen)
			}
			return
		}
		kind(reflect.Struct)
		if g.Kind() != reflect.Struct {
			return
		}
		fields := map[string]goField{}
		jsonFields(g, fields)
		required := map[string]bool{}
		for _, r := range asSlice(node["required"]) {
			required[r.(string)] = true
		}
		for name, p := range props {
			f, ok := fields[name]
			if !ok {
				// Under the plugin protocol the hub adds the contribution to the params (extension.Targeted).
				if name != "contribution" {
					t.Errorf("%s.%s: in the schema, not in Go's %s", at, name, g)
				}
				continue
			}
			// The contribution is left out only under the bare opening (protocol 2 on its own), which has none.
			if required[name] && f.omitempty && name != "contribution" {
				t.Errorf("%s.%s: required in the schema, Go's %s leaves it out when empty", at, name, g)
			}
			s.compare(t, at+"."+name, p.(map[string]any), f.typ, seen)
		}
		for name := range fields {
			if _, ok := props[name]; !ok {
				t.Errorf("%s.%s: Go's %s sends it, the schema does not say it", at, name, g)
			}
		}
	default:
		t.Errorf("%s: type %v", at, node["type"])
	}
}

type goField struct {
	typ       reflect.Type
	omitempty bool
}

// jsonFields are what encoding/json writes of struct g, by name (embedded structs' fields inline).
func jsonFields(g reflect.Type, out map[string]goField) {
	for i := range g.NumField() {
		f := g.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" || !f.IsExported() && !f.Anonymous {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			jsonFields(f.Type, out)
			continue
		}
		if name == "" {
			name = f.Name
		}
		out[name] = goField{f.Type, strings.Contains(opts, "omitempty") || strings.Contains(opts, "omitzero")}
	}
}

func asString(v any) string { s, _ := v.(string); return s }
func asSlice(v any) []any   { s, _ := v.([]any); return s }

// The hub refuses an empty list for any of its points ("contributes.<point>: empty"): the manifest schema's list for
// each of them holds at least one item, or an empty one passes the SDK's and a catalog's validation, then fails at
// install.
func TestManifestSchemaContributesListsAreNotEmpty(t *testing.T) {
	props := loadSchemas(t).def(t, "Contributes")["properties"].(map[string]any)
	for name := range extension.Points {
		list, ok := props[name].(map[string]any)
		if !ok {
			t.Errorf("contributes.%s: the hub has the point, manifest.schema.json Contributes does not list it", name)
			continue
		}
		if list["minItems"] != float64(1) {
			t.Errorf("contributes.%s: minItems %v, want 1 (the hub refuses an empty list)", name, list["minItems"])
		}
	}
}

// The manifest schema's events.subscribe enum is the events the hub has (extension.EventTopics): an event added to one
// and not the other makes a manifest that the server accepts fail the schema, or the reverse.
func TestManifestSchemaListsEveryEventTopic(t *testing.T) {
	s := loadSchemas(t)
	def := s.def(t, "EventsItem")
	items := def["properties"].(map[string]any)["subscribe"].(map[string]any)["items"].(map[string]any)
	var got []string
	for _, v := range asSlice(items["enum"]) {
		got = append(got, v.(string))
	}
	var want []string
	for topic := range extension.EventTopics {
		want = append(want, topic)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		t.Fatalf("manifest.schema.json EventsItem.subscribe enum %v, extension.EventTopics %v", got, want)
	}
}

// The manifest schema's contributes lists exactly the hub's built-in points (extension.Points), and each point's item
// refuses unknown fields as the hub's strict decode does: an open item lets a typo pass the SDK's and a catalog's
// validation, then fail at install.
func TestManifestSchemaContributesAreTheHubsPoints(t *testing.T) {
	s := loadSchemas(t)
	props := s.def(t, "Contributes")["properties"].(map[string]any)
	for name := range extension.Points {
		if _, ok := props[name]; !ok {
			t.Errorf("%s: the hub has the point, manifest.schema.json Contributes does not list it", name)
		}
	}
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if _, ok := extension.Points[name]; !ok {
			t.Errorf("%s: manifest.schema.json Contributes lists it, the hub has no such point", name)
			continue
		}
		items, _ := props[name].(map[string]any)["items"].(map[string]any)
		ref := asString(items["$ref"])
		if ref == "" {
			t.Errorf("contributes.%s: items is not a $ref to a definition", name)
			continue
		}
		def, item := s.ref(t, ref)
		if item["additionalProperties"] != false {
			t.Errorf("contributes.%s: %s does not refuse unknown fields (additionalProperties: false), the hub does", name, def)
		}
	}
}

// The connector schema's enums for what the knowledge base's selection matches on are the hub's own lists: an item's
// signals are kbwire.Signals (in that order) and a history chat's kinds the connectorwire.HistoryKind* ones, so a
// value added on one side only makes the SDK and the hub's conformance disagree.
func TestConnectorSchemaSelectionEnumsAreTheHubsLists(t *testing.T) {
	s := loadSchemas(t)
	enum := func(def, field string, items bool) []string {
		node := s.def(t, def)["properties"].(map[string]any)[field].(map[string]any)
		if items {
			node = node["items"].(map[string]any)
		}
		var out []string
		for _, v := range asSlice(node["enum"]) {
			out = append(out, v.(string))
		}
		return out
	}
	if got := enum("ConnectorKBItem", "signals", true); !slices.Equal(got, kbwire.Signals) {
		t.Errorf("connector.schema.json ConnectorKBItem.signals enum %v, kbwire.Signals %v", got, kbwire.Signals)
	}
	if got := enum("ConnectorHistoryChat", "kind", false); !slices.Equal(got, connectorwire.HistoryKinds) {
		t.Errorf("connector.schema.json ConnectorHistoryChat.kind enum %v, connectorwire.HistoryKinds %v", got, connectorwire.HistoryKinds)
	}
}

// The repository_providers rules the schema states are the hub's: the hosts no item may claim are
// extension.ReservedRepositoryHosts, the namespace of the calls is the point's, and the link kinds an item relabels are
// the ones the calls answer with.
func TestRepositorySchemaIsTheHubsPoint(t *testing.T) {
	s := loadSchemas(t)
	hosts := s.def(t, "RepositoryProviderItem")["properties"].(map[string]any)["hosts"].(map[string]any)["items"].(map[string]any)
	var reserved []string
	for _, branch := range asSlice(hosts["not"].(map[string]any)["anyOf"]) {
		for _, v := range asSlice(branch.(map[string]any)["enum"]) {
			reserved = append(reserved, v.(string))
		}
	}
	if !slices.Equal(reserved, extension.ReservedRepositoryHosts) {
		t.Errorf("manifest.schema.json RepositoryProviderItem.hosts refuses %v, extension.ReservedRepositoryHosts is %v", reserved,
			extension.ReservedRepositoryHosts)
	}
	if p := extension.Points["repository_providers"]; p.Namespace != ext.RepositoryNamespace || !p.NeedsRPC {
		t.Errorf("repository_providers: %+v, want namespace %q and a program that speaks the protocol", p, ext.RepositoryNamespace)
	}
	var kinds []string
	for _, v := range asSlice(s.def(t, "RepositoryLinkKind")["enum"]) {
		kinds = append(kinds, v.(string))
	}
	if !slices.Equal(kinds, []string{"issue", "pull_request"}) {
		t.Errorf("RepositoryLinkKind %v, want issue and pull_request (the to-do links' kinds)", kinds)
	}
}

// TestConnectorItemsPutContract holds the connector.items.put push contract to the schema, the generated wire
// call and the Go SDK method: the program pushes the same ConnectorKBItem shape items.list returns, at most 200 a
// call, and the hub answers the three non-negative ingestion counts. The field-by-field Go-type comparison runs
// in TestPluginSchemasFollowTheGoTypes (ConnectorItemsPutParams → serve.ItemsPutParams, ConnectorItemsPut →
// serve.ItemsPutResult); this test pins the call direction, the batch bound and the SDK entry point.
func TestConnectorItemsPutContract(t *testing.T) {
	call, ok := wire.Calls["connector.items.put"]
	if !ok {
		t.Fatal("wire.Calls lacks connector.items.put (schema/extension/connector.schema.json)")
	}
	if call.From != "program" || call.Params != "ConnectorItemsPutParams" || call.Result != "ConnectorItemsPut" {
		t.Fatalf("connector.items.put call descriptor = %+v, want program → ConnectorItemsPutParams → ConnectorItemsPut", call)
	}

	s := loadSchemas(t)
	params := s.def(t, "ConnectorItemsPutParams")
	props, _ := params["properties"].(map[string]any)
	items, _ := props["items"].(map[string]any)
	if got := items["maxItems"]; got != float64(connector.ItemsPerPut) {
		t.Errorf("ConnectorItemsPutParams.items.maxItems = %v, want %d", got, connector.ItemsPerPut)
	}
	if ref, _ := items["items"].(map[string]any)["$ref"].(string); ref != "#/$defs/ConnectorKBItem" {
		t.Errorf("ConnectorItemsPutParams.items must reuse ConnectorKBItem (the items.list shape), got %q", ref)
	}
	if required := asSlice(params["required"]); !slices.Contains(required, "contribution") || !slices.Contains(required, "items") {
		t.Errorf("ConnectorItemsPutParams required = %v, want contribution and items", required)
	}
	result := s.def(t, "ConnectorItemsPut")
	rprops, _ := result["properties"].(map[string]any)
	for _, name := range []string{"written", "updated", "skipped"} {
		field, ok := rprops[name].(map[string]any)
		if !ok || field["type"] != "integer" {
			t.Errorf("ConnectorItemsPut.%s must be an integer property", name)
			continue
		}
		if min, _ := field["minimum"].(float64); min != 0 {
			t.Errorf("ConnectorItemsPut.%s minimum = %v, want 0", name, min)
		}
	}
	if required := asSlice(result["required"]); !slices.Contains(required, "written") ||
		!slices.Contains(required, "updated") || !slices.Contains(required, "skipped") {
		t.Errorf("ConnectorItemsPut required = %v, want written/updated/skipped", required)
	}

	// The Go SDK's typed client must expose PutItems with the generated params/result, symmetric to PutPosts.
	method, ok := reflect.TypeFor[*ext.Hub]().MethodByName("PutItems")
	if !ok {
		t.Fatal("sdk/go/ext.Hub has no PutItems method")
	}
	if method.Type.NumIn() != 3 { // receiver, context.Context, wire.ConnectorItemsPutParams
		t.Fatalf("Hub.PutItems signature has %d in-parameters, want 3", method.Type.NumIn())
	}
	if got := method.Type.In(2); got != reflect.TypeFor[wire.ConnectorItemsPutParams]() {
		t.Errorf("Hub.PutItems params = %v, want wire.ConnectorItemsPutParams", got)
	}
	if got := method.Type.Out(0); got != reflect.TypeFor[wire.ConnectorItemsPut]() {
		t.Errorf("Hub.PutItems result = %v, want wire.ConnectorItemsPut", got)
	}
}
