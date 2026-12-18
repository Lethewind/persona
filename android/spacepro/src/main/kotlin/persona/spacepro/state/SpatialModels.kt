package persona.spacepro.state

import persona.core.contracts.AgentState
import persona.core.contracts.ImagePayload
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.MetricSample
import persona.core.contracts.SecondOpinionResponse
import persona.core.contracts.SecondOpinionStatus
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionReviewStateResponse
import persona.core.contracts.Todo
import persona.core.contracts.api.ComputerOs
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.KnowledgeDetailResponse
import persona.core.contracts.api.KnowledgeEntry
import persona.core.contracts.api.KnowledgeHit
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.SessionGitCommit
import persona.core.contracts.api.SessionGitDiff
import persona.core.contracts.api.SessionGitStatus
import persona.core.contracts.api.SubscriptionSummaryLine
import persona.core.contracts.api.UsageDay
import persona.core.contracts.api.UsageHours
import persona.core.contracts.api.UsageProjects
import persona.core.contracts.parseTime
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.photo.PhotoMessage
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.voice.VoiceOrbState as RecognitionState

/** Super Rule 3: Assistant and Agents are the only primary home destinations. */
enum class PrimaryDestination { Assistant, Agents }

enum class SettingsSection { Connection, Language, SpatialHooks, About }

enum class AgentQuickFilter(val shownByDefault: Boolean = false) {
    All(true), NeedsYou(true), Working(true)
}

enum class SubwindowTab { Terminal, Chat, Approvals, Changes }

/** Curated Hub web UI destinations for 1:1 full-parity embedded views. */
enum class HubWebDestination(val routePath: String) {
    Inbox("/inbox"),
    Todos("/todos"),
    Knowledge("/kb"),
    Machines("/machines"),
    Extensions("/settings?tab=extensions"),
    TokenUsage("/overview"),
    Settings("/settings"),
}

sealed interface SubwindowMode {
    data object None : SubwindowMode
    data class AgentInspector(val sessionKey: SessionKey, val tab: SubwindowTab = SubwindowTab.Terminal) : SubwindowMode
    data class NeedsYouReviewer(val interactionId: String? = null) : SubwindowMode
    data object PicoHooks : SubwindowMode
}

sealed interface WorkspaceMode {
    data object Unpaired : WorkspaceMode
    data object Demo : WorkspaceMode
    data class Live(
        val hubAddress: String,
        val hubId: String,
        val connectionState: ConnectionState,
    ) : WorkspaceMode
}

enum class OptimisticStatus { Processing, Held, Delivered, Failed }

data class OptimisticMessage(
    val clientMessageId: String,
    val text: String,
    val status: OptimisticStatus,
    val error: String? = null,
    val photoPaths: List<String> = emptyList(),
)

data class RemoteScreenTarget(
    val machineId: String,
    val machineName: String,
    val hubUrl: String? = null,
    val bearerToken: String? = null,
    val hubFingerprint: String? = null,
    val systemTrusted: Boolean = false,
    val demoMode: Boolean = false,
    val viewOnly: Boolean = true,
    val phase: ScreenPhase = ScreenPhase.Unknown,
    val os: ComputerOs? = null,
) {
    override fun toString(): String =
        "RemoteScreenTarget(machineId=$machineId, machineName=$machineName, hubUrl=$hubUrl, demoMode=$demoMode, " +
            "viewOnly=$viewOnly, phase=$phase, os=$os, bearerToken=<redacted>)"
}

/** Authenticated Hub web access for full-parity embedded views; token stays redacted in logs. */
data class HubWebAccess(
    val hubUrl: String,
    val bearerToken: String,
    val hubFingerprint: String? = null,
    val systemTrusted: Boolean = false,
    val loopbackPreferred: Boolean = false,
) {
    override fun toString(): String =
        "HubWebAccess(hubUrl=$hubUrl, systemTrusted=$systemTrusted, loopbackPreferred=$loopbackPreferred, token=<redacted>)"
}

/** Result of cold-start loopback probe against `http://127.0.0.1:18660/api/v1/health`. */
data class LocalHubProbeState(
    val probing: Boolean = false,
    val detected: Boolean = false,
    val endpoint: String = "http://127.0.0.1:18660",
    val hubId: String? = null,
    val hubName: String? = null,
    val version: String? = null,
    val tlsPort: Int? = null,
    val fingerprint: String? = null,
    val lastError: String? = null,
)

enum class VoiceCaptureStatus { Idle, PermissionRequired, Listening, Processing, Error }

/** Which speech-to-text backend is currently transcribing microphone audio (provider-agnostic). */
enum class VoiceEngineSource { None, HubDictation, DeviceRecognizer, MicOnly }

/** Hub dictation capability advertised by `GET /api/v1/assistant` (`docs/protocol/protocol.md` #18439). */
data class HubDictationSettings(
    val mode: String = "auto",
    val ready: Boolean = false,
) {
    val shouldUseHub: Boolean get() = mode == "hub" || (mode == "auto" && ready)
    val allowDeviceFallback: Boolean get() = mode != "hub"
}

/**
 * High-frequency (~30 Hz) microphone amplitude & waveform frame published on a dedicated `StateFlow`
 * so live audio meters never force root recomposition across all 5 spatial windows.
 */
data class VoiceMeterFrame(
    val rms: Float = 0f,
    val bands: List<Float> = EMPTY_BANDS,
    val speechDetected: Boolean = false,
    val aecAttached: Boolean = false,
) {
    companion object {
        val EMPTY_BANDS: List<Float> = List(16) { 0f }
        val Silent = VoiceMeterFrame()
    }
}

/** Canonical Persona appearance preference (`DESIGN_SYSTEM.md` §2.1: System / Light / Dark). */
enum class SpatialAppearance(val prefKey: String) {
    System("system"),
    Light("light"),
    Dark("dark");

    companion object {
        fun fromPrefKey(raw: String?): SpatialAppearance = when (raw?.trim()?.lowercase()) {
            "light", "frost", "solid" -> Light
            "dark", "midnight" -> Dark
            else -> System
        }
    }
}

/** Discrete voice capture & dictation state (high-frequency RMS updates live in [VoiceMeterFrame]). */
data class VoiceOrbState(
    val status: VoiceCaptureStatus = VoiceCaptureStatus.Idle,
    val isListening: Boolean = false,
    val rmsAmplitude: Float = 0f,
    val waveformBands: List<Float> = VoiceMeterFrame.EMPTY_BANDS,
    val aecAttached: Boolean = false,
    val isSpeechDetected: Boolean = false,
    val speechRecognizerAvailable: Boolean = true,
    val engineSource: VoiceEngineSource = VoiceEngineSource.None,
    val permissionRequired: Boolean = false,
    val partialTranscript: String = "",
    val finalTranscript: String = "",
    val errorMessage: String? = null,
    val inputRouteLabel: String = "",
) {
    val activeTranscript: String
        get() = listOf(finalTranscript.trim(), partialTranscript.trim())
            .filter(String::isNotEmpty)
            .joinToString(" ")
}

private fun VoiceOrbState.recognitionState(): RecognitionState = when {
    status == VoiceCaptureStatus.PermissionRequired -> RecognitionState.Unavailable(RecognitionState.Reason.Permission)
    !speechRecognizerAvailable && engineSource != VoiceEngineSource.HubDictation -> RecognitionState.Unavailable(RecognitionState.Reason.Recognizer)
    status == VoiceCaptureStatus.Error -> RecognitionState.Error(android.speech.SpeechRecognizer.ERROR_CLIENT)
    isListening -> RecognitionState.Listening(activeTranscript)
    status == VoiceCaptureStatus.Processing -> RecognitionState.Dispatching(activeTranscript)
    else -> RecognitionState.Idle
}

internal fun SpatialUiState.withVoiceCapture(capture: VoiceOrbState): SpatialUiState = copy(
    voiceState = capture,
    voiceOrb = capture.recognitionState(),
    voiceListening = capture.isListening,
)

data class InboxItemSummary(
    val id: String,
    val title: String,
    val preview: String,
    val source: String,
    val sender: String? = null,
    val updatedAt: String? = null,
    val unread: Boolean = false,
    val done: Boolean = false,
    val manager: String? = null,
    val now: String? = null,
    val doneBy: String? = null,
    val threadState: String? = null,
    val linkedStatusLine: String? = null,
    val linkedLeaderName: String? = null,
    val linkedProgressState: String? = null,
    val feedId: String? = null,
    val hubId: String = id,
    val mailReplyTarget: persona.core.contracts.api.MailReplyTarget? = null,
)

data class InboxThreadMessage(
    val id: String,
    val sender: String,
    val text: String,
    val ts: String? = null,
)

data class SpatialInboxThreadState(
    val messages: List<InboxThreadMessage> = emptyList(),
    val loading: Boolean = false,
    val replying: Boolean = false,
    val loadError: String? = null,
    val replyError: String? = null,
    val failedReplyText: String? = null,
    val mailReplyTarget: persona.core.contracts.api.MailReplyTarget? = null,
) {
    val error: String? get() = replyError ?: loadError
}

data class SpatialSecondOpinionState(
    val status: SecondOpinionStatus? = null,
    val loading: Boolean = false,
    val requesting: Boolean = false,
    val response: SecondOpinionResponse? = null,
    val error: String? = null,
)

data class SpatialSavedPromptsState(
    val prompts: List<persona.core.contracts.api.SavedPrompt> = emptyList(),
    val activeManager: String? = null,
    val supported: Boolean = true,
    val loading: Boolean = false,
    val saving: Boolean = false,
    val mutatingId: String? = null,
    val error: String? = null,
    val saveError: String? = null,
    val saveSuccessSeq: Long = 0L,
) {
    val isMutating: Boolean get() = saving || mutatingId != null
}

/** Wave 14 state for native Agent session lifecycle ops (Pin/Mute, Rename, Fork, Archive/Restore, Close, Delete). */
data class SpatialAgentLifecycleState(
    val pins: persona.core.contracts.api.AgentOperationPreferences = persona.core.contracts.api.AgentOperationPreferences(),
    val mutes: persona.core.contracts.api.AgentOperationPreferences = persona.core.contracts.api.AgentOperationPreferences(),
    val prefsLoaded: Boolean = false,
    val prefsLoading: Boolean = false,
    val archivesSupported: Boolean = false,
    val archivedSessions: List<Session> = emptyList(),
    val archivesLoaded: Boolean = false,
    val archivesLoading: Boolean = false,
    val archivesError: String? = null,
    val busySessionKeys: Set<SessionKey> = emptySet(),
    val uncertainOperations: Set<String> = emptySet(),
    val pendingRenames: Map<SessionKey, String> = emptyMap(),
    val pendingRemovals: Set<SessionKey> = emptySet(),
    val errorsBySession: Map<SessionKey, String> = emptyMap(),
    val successSeqBySession: Map<SessionKey, Long> = emptyMap(),
) {
    fun isPinned(session: Session): Boolean = SpatialAgentLifecycleModel.isPinned(session, pins)
    fun isMuted(session: Session): Boolean = SpatialAgentLifecycleModel.isMuted(session, mutes)
    fun isBusy(key: SessionKey): Boolean = key in busySessionKeys
    fun isUncertain(kind: String, key: SessionKey): Boolean =
        SpatialAgentLifecycleModel.operationKey(kind, key) in uncertainOperations
    fun errorFor(key: SessionKey?): String? = if (key == null) null else errorsBySession[key]
    fun successSeqFor(key: SessionKey?): Long = if (key == null) 0L else successSeqBySession[key] ?: 0L
    fun effectiveSession(session: Session): Session =
        pendingRenames[session.key]?.let { renamed -> session.copy(title = renamed) } ?: session
}

data class DirectionSummary(
    val id: String,
    val name: String,
    val secretary: Boolean = false,
    val running: Boolean = false,
    val needsYouCount: Int = 0,
    val workingCount: Int = 0,
    val totalTasks: Int = 0,
)

data class TokenUsageSummary(
    val todayTokens: Long = 0L,
    val last7DaysTokens: Long = 0L,
    val last30DaysTokens: Long = 0L,
    val todayRequests: Int = 0,
    val recentDays: List<UsageDay> = emptyList(),
    val activeWindowsCount: Int = 0,
    val hourlyUsage: UsageHours? = null,
    val projectUsage: UsageProjects? = null,
)

data class HubParitySnapshot(
    val inboxItems: List<InboxItemSummary> = emptyList(),
    val todos: List<Todo> = emptyList(),
    val directions: List<DirectionSummary> = emptyList(),
    val tokenUsage: TokenUsageSummary = TokenUsageSummary(),
    val extensions: List<HubExtension> = emptyList(),
    val subscriptions: List<SubscriptionSummaryLine> = emptyList(),
    val machineLoads: Map<String, MetricSample> = emptyMap(),
    val loading: Boolean = false,
) {
    val openInboxCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) { inboxItems.count { !it.done } }
    val openTodosCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) { todos.count { it.doneAt.isNullOrBlank() } }
    val enabledExtensionsCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) {
        extensions.count { it.enabled == true || (it.enabled == null && it.status == "running") }
    }
}

data class AgentWorktreeGroup(
    val worktreeLabel: String,
    val cwd: String,
    val sessions: List<Session>,
)

data class AgentRepoGroup(
    val repoLabel: String,
    val worktrees: List<AgentWorktreeGroup>,
)

data class MachineAgentTree(
    val machineId: String,
    val machineName: String,
    val online: Boolean,
    val repos: List<AgentRepoGroup>,
    val totalSessions: Int,
    val needsYouCount: Int,
    val workingCount: Int,
)

data class TerminalSnapshot(
    val cols: Int = TerminalGeometry.DEFAULT_COLS,
    val rows: Int = TerminalGeometry.DEFAULT_ROWS,
    val lines: List<String> = emptyList(),
    val isLive: Boolean = false,
    val styledLines: List<TerminalStyledLine> = emptyList(),
    val scrollbackCount: Int = 0,
    val droppedScrollbackCount: Int = 0,
    val cursorRow: Int? = null,
    val cursorCol: Int? = null,
)

sealed interface PairingStatus {
    data object Idle : PairingStatus
    data class Connecting(val stageLabel: String) : PairingStatus
    data class Failed(val message: String) : PairingStatus
}

data class HighlightedMessageTarget(
    val sessionKey: SessionKey,
    val itemId: String,
    val sourceFingerprint: String? = null,
) {
    fun matches(row: TranscriptRow.MessageRow): Boolean =
        row.itemId == itemId && (sourceFingerprint == null || row.sourceFingerprint == sourceFingerprint)
}

data class SpatialStarredMessagesState(
    val activeManager: String? = null,
    val supported: Boolean = false,
    val canWrite: Boolean = false,
    val count: Int = 0,
    val refs: Map<persona.core.contracts.api.StarredSource, String> = emptyMap(),
    val snapshots: List<persona.core.contracts.api.StarredSnapshot> = emptyList(),
    val pendingSources: Set<persona.core.contracts.api.StarredSource> = emptySet(),
    val loadingIndex: Boolean = false,
    val loadingList: Boolean = false,
    val error: String? = null,
    val mutationError: String? = null,
) {
    fun isStarred(source: persona.core.contracts.api.StarredSource): Boolean = source in refs
    fun isPending(source: persona.core.contracts.api.StarredSource): Boolean = source in pendingSources
    fun referenceId(source: persona.core.contracts.api.StarredSource): String? = refs[source]
    val displayError: String? get() = mutationError ?: error
}

/** Transcript projection enforcing Super Rule 2 (collapsed tool steps). */
sealed interface TranscriptRow {
    val stableId: String

    data class MessageRow(
        override val stableId: String,
        val isUser: Boolean,
        val text: String,
        val timestamp: String? = null,
        val optimisticStatus: OptimisticStatus? = null,
        val imageCount: Int = 0,
        val imageItemIds: List<String> = emptyList(),
        val inlineImagePayloads: Map<String, ImagePayload> = emptyMap(),
        val itemId: String? = null,
        val itemRole: String? = null,
        val senderName: String? = null,
        val sourceFingerprint: String? = null,
        val fullSize: Int? = null,
        val starEligible: Boolean = false,
    ) : TranscriptRow

    data class ToolGroupRow(
        override val stableId: String,
        val steps: List<ToolStepSummary>,
    ) : TranscriptRow
}

data class ToolStepSummary(
    val id: String,
    val name: String,
    val detail: String,
    val isError: Boolean = false,
)

/** Per-session `/items` tail-load recovery state (#22336). */
data class SessionItemsLoadState(
    val anchored: Boolean = false,
    val partial: Boolean = false,
    val errorKind: ItemsErrorKind? = null,
    val errorMessage: String? = null,
    val retrying: Boolean = false,
    val autoRetryPending: Boolean = false,
)

/** Per-session state for explicit independent session reviews in SpacePro. */
data class SpatialSessionReviewState(
    val status: SessionReviewStateResponse? = null,
    val loading: Boolean = false,
    val starting: Boolean = false,
    val error: String? = null,
    val pickerOpen: Boolean = false,
)

data class SpatialKnowledgeState(
    val selectedKind: KnowledgeKind = KnowledgeKind.Projects,
    val entries: List<KnowledgeEntry> = emptyList(),
    val searchQuery: String = "",
    val searchHits: List<KnowledgeHit> = emptyList(),
    val searching: Boolean = false,
    val searchError: String? = null,
    val selectedEntryKey: String? = null,
    val selectedDetail: KnowledgeDetailResponse? = null,
    val detailLoading: Boolean = false,
    val loading: Boolean = false,
    val error: String? = null,
)

data class SpatialSessionFilesState(
    val status: SessionGitStatus? = null,
    val commits: List<SessionGitCommit> = emptyList(),
    val selectedDiffPath: String? = null,
    val selectedDiffStaged: Boolean = false,
    val selectedDiff: SessionGitDiff? = null,
    val loading: Boolean = false,
    val diffLoading: Boolean = false,
    val error: String? = null,
)

data class SpatialUiState(
    val workspaceMode: WorkspaceMode = WorkspaceMode.Unpaired,
    val primaryDestination: PrimaryDestination = PrimaryDestination.Assistant,
    val settingsOpen: Boolean = false,
    val settingsSection: SettingsSection = SettingsSection.Connection,
    val machines: List<Machine> = emptyList(),
    val sessions: List<Session> = emptyList(),
    val mainAssistantSessionId: String? = null,
    val selectedAssistantSessionKey: SessionKey? = null,
    val selectedAgentSessionKey: SessionKey? = null,
    val selectedMachineFilterId: String? = null,
    val agentFilter: AgentQuickFilter = AgentQuickFilter.All,
    val itemsBySession: Map<SessionKey, List<Item>> = emptyMap(),
    val itemsLoadBySession: Map<SessionKey, SessionItemsLoadState> = emptyMap(),
    val pendingInteractions: List<Interaction> = emptyList(),
    val resolvingInteractionIds: Set<String> = emptySet(),
    val interactionAckResetGenerations: Map<String, Int> = emptyMap(),
    val reviewedPlanIds: Set<String> = emptySet(),
    val subwindowMode: SubwindowMode = SubwindowMode.None,
    val poppedAgentWindowKey: SessionKey? = null,
    val remoteScreenTargets: Map<String, RemoteScreenTarget> = emptyMap(),
    val remoteScreenCredentials: RemoteScreenCredentials? = null,
    val activeRemoteScreenMachineId: String? = null,
    val hubWebAccess: HubWebAccess? = null,
    val activeWebDestination: HubWebDestination? = null,
    val forceWebParity: Boolean = false,
    val localHubProbe: LocalHubProbeState = LocalHubProbeState(),
    val autoPairingInProgress: Boolean = false,
    val startingQuickAgent: Boolean = false,
    val creatingAssistantChat: Boolean = false,
    val mutatingInboxIds: Set<String> = emptySet(),
    val mutatingTodoIds: Set<String> = emptySet(),
    val creatingTodo: Boolean = false,
    val hubParity: HubParitySnapshot = HubParitySnapshot(),
    val inboxThreads: Map<String, SpatialInboxThreadState> = emptyMap(),
    val inboxDoneHistory: List<InboxItemSummary> = emptyList(),
    val inboxDoneHistoryLoading: Boolean = false,
    val knowledge: SpatialKnowledgeState = SpatialKnowledgeState(),
    val sessionFilesBySession: Map<SessionKey, SpatialSessionFilesState> = emptyMap(),
    val secondOpinions: Map<String, SpatialSecondOpinionState> = emptyMap(),
    val savedPrompts: SpatialSavedPromptsState = SpatialSavedPromptsState(),
    val starredMessages: SpatialStarredMessagesState = SpatialStarredMessagesState(),
    val highlightedMessageTarget: HighlightedMessageTarget? = null,
    val agentLifecycle: SpatialAgentLifecycleState = SpatialAgentLifecycleState(),
    val drafts: Map<SessionKey, String> = emptyMap(),
    val optimisticMessages: Map<SessionKey, List<OptimisticMessage>> = emptyMap(),
    val pendingPhotos: Map<SessionKey, List<PendingPhoto>> = emptyMap(),
    val sendingPhotos: Map<SessionKey, List<PendingPhoto>> = emptyMap(),
    val photoNotice: PhotoFailure? = null,
    val expandedToolGroups: Set<String> = emptySet(),
    val terminalSnapshots: Map<SessionKey, TerminalSnapshot> = emptyMap(),
    val voiceState: VoiceOrbState = VoiceOrbState(),
    val voiceOrb: RecognitionState = voiceState.recognitionState(),
    val voiceListening: Boolean = voiceState.isListening || voiceOrb.isListening,
    /** Session currently dictating inline inside its composer (null when Voice Orb or idle). */
    val activeDictationSessionKey: SessionKey? = null,
    val dictationSettings: HubDictationSettings = HubDictationSettings(),
    val sidebarCollapsed: Boolean = false,
    val spatialAppearance: SpatialAppearance = SpatialAppearance.System,
    val selectedLanguageTag: String = "",
    val pairingLinkInput: String = "",
    val pairingTokenInput: String = "",
    val pairingStatus: PairingStatus = PairingStatus.Idle,
    val pendingPairLinkConfirmation: String? = null,
    val bannerNotice: String? = null,
    val approvalReceipt: SpatialApprovalReceipt? = null,
    val overviewWindowOpen: Boolean = false,
    val quickSwitcherOpen: Boolean = false,
    val savedWorkspace: SpatialWorkspaceSnapshot? = null,
    val hubFeatures: Set<String> = emptySet(),
    val sessionReviews: Map<SessionKey, SpatialSessionReviewState> = emptyMap(),
) {
    /** Clears strictly the top-most visible notice (`bannerNotice`, then `photoNotice`, then `approvalReceipt`). */
    fun withShownNoticeDismissed(): SpatialUiState = when {
        bannerNotice != null -> copy(bannerNotice = null)
        photoNotice != null -> copy(photoNotice = null)
        else -> copy(approvalReceipt = null)
    }

    val quickSwitcherAvailable: Boolean get() = workspaceMode != WorkspaceMode.Unpaired

    val remoteScreenTarget: RemoteScreenTarget?
        get() = RemoteScreenTargets.resolveUnbound(this)

    fun remoteScreenTargetFor(machineId: String): RemoteScreenTarget? = RemoteScreenTargets.resolve(this, machineId)

    /** Memoized per-snapshot index of assistant session keys (O(1) reuse across badge & filter reads). */
    private val assistantSessionKeySet: Set<SessionKey> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        sessions.asSequence().filter { it.assistant }.map { it.key }.toHashSet()
    }

    /** Authoritative pending interactions sorted oldest-first (memoized once per immutable snapshot). */
    val actionableInteractions: List<Interaction> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        pendingInteractions
            .filterNot { it.isDisplayMirror || it.isSupervisorHeld }
            .map { it to (parseTime(it.createdAt)?.toEpochMilli() ?: Long.MAX_VALUE) }
            .sortedBy { it.second }
            .map { it.first }
    }

    /** Actionable count indexed per session key (O(1) lookup for sidebar rows). */
    val actionableCountBySession: Map<SessionKey, Int> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        actionableInteractions.groupingBy { it.sessionKey }.eachCount()
    }

    /** Actionable count indexed per machine id (O(1) lookup for machine sidebar rows). */
    val actionableCountByMachine: Map<String, Int> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        actionableInteractions.groupingBy { it.sessionKey.machineId }.eachCount()
    }

    val assistantNeedsYouCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) {
        val keys = assistantSessionKeySet
        actionableInteractions.count { it.sessionKey in keys }
    }

    val agentNeedsYouCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) {
        val keys = assistantSessionKeySet
        actionableInteractions.count { it.sessionKey !in keys }
    }

    val needsYouCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) {
        pendingInteractions.count { !it.isDisplayMirror && !it.isSupervisorHeld }
    }

    val assistantSessions: List<Session> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        sessions
            .filter { it.assistant }
            .map { it to (parseTime(it.updatedAt)?.toEpochMilli() ?: 0L) }
            .sortedByDescending { it.second }
            .map { it.first }
    }

    val agentSessions: List<Session> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        val pinnedPaths = agentLifecycle.pins.sessions.toHashSet()
        val pendingRemovals = agentLifecycle.pendingRemovals
        sessions
            .asSequence()
            .filter { !it.assistant && !it.archived && it.key !in pendingRemovals }
            .map { agentLifecycle.effectiveSession(it) }
            .map { it to (parseTime(it.updatedAt)?.toEpochMilli() ?: 0L) }
            .sortedWith(
                compareBy<Pair<Session, Long>>(
                    { it.first.foldedState != AgentState.NeedsYou },
                    { it.first.key.path !in pinnedPaths },
                    { it.first.foldedState.priority },
                    { -it.second },
                ),
            )
            .map { it.first }
            .toList()
    }

    val filteredAgentSessions: List<Session> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        agentSessions.filter { session ->
            val machineOk = selectedMachineFilterId == null || session.machineId == selectedMachineFilterId
            val stateOk = when (agentFilter) {
                AgentQuickFilter.All -> true
                AgentQuickFilter.NeedsYou -> session.foldedState == AgentState.NeedsYou
                AgentQuickFilter.Working -> session.foldedState == AgentState.Working
            }
            machineOk && stateOk
        }
    }

    val agentTree: List<MachineAgentTree> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        buildAgentTree(machines, filteredAgentSessions, agentLifecycle.pins.sessions.toHashSet())
    }

    val activeAssistantSession: Session? by lazy(LazyThreadSafetyMode.PUBLICATION) {
        val list = assistantSessions
        selectedAssistantSessionKey?.let { key -> list.firstOrNull { it.key == key } }
            ?: mainAssistantSessionId?.let { id -> list.firstOrNull { it.sessionId == id } }
            ?: list.firstOrNull()
    }

    val activeConversationSession: Session? by lazy(LazyThreadSafetyMode.PUBLICATION) {
        val inspected = (subwindowMode as? SubwindowMode.AgentInspector)?.sessionKey
            ?.let { key -> sessions.firstOrNull { it.key == key } }
        inspected
            ?: activeDictationSessionKey?.let { key -> sessions.firstOrNull { it.key == key } }
            ?: activeAssistantSession
    }
}

private fun pathBasename(path: String?): String {
    val trimmed = path?.trim()?.trimEnd('/', '\\').orEmpty()
    if (trimmed.isEmpty()) return ""
    val slash = maxOf(trimmed.lastIndexOf('/'), trimmed.lastIndexOf('\\'))
    return if (slash >= 0) trimmed.substring(slash + 1) else trimmed
}

internal fun buildAgentTree(
    machines: List<Machine>,
    sessions: List<Session>,
    pinnedSessionPaths: Set<String> = emptySet(),
): List<MachineAgentTree> {
    if (sessions.isEmpty()) return emptyList()
    val machineLookup = machines.associateBy { it.id }
    val updatedMs = sessions.associate { it.key to (parseTime(it.updatedAt)?.toEpochMilli() ?: 0L) }
    return sessions
        .groupBy { it.machineId }
        .entries
        .map { (machineId, machineSessions) ->
            val machine = machineLookup[machineId]
            val repoGroups = machineSessions
                .groupBy { session ->
                    val rootName = pathBasename(session.repoRoot)
                    val worktreeName = pathBasename(session.worktree)
                    val folder = session.folderName.takeIf(String::isNotBlank) ?: pathBasename(session.cwd)
                    rootName.ifEmpty { worktreeName.ifEmpty { folder.ifEmpty { "Workspace" } } }
                }
                .entries
                .map { (repoLabel, repoSessions) ->
                    val worktrees = repoSessions
                        .groupBy { session ->
                            val wt = session.worktree?.takeIf(String::isNotBlank) ?: session.cwd
                            val branch = session.branch?.takeIf(String::isNotBlank)
                            val wtBase = pathBasename(wt).ifEmpty { repoLabel }
                            val label = if (branch != null) "$wtBase ($branch)" else wtBase
                            label to wt
                        }
                        .entries
                        .map { (wtKey, wtSessions) ->
                            AgentWorktreeGroup(
                                worktreeLabel = wtKey.first,
                                cwd = wtKey.second,
                                sessions = wtSessions.sortedWith(
                                    compareBy<Session>(
                                        { it.foldedState != AgentState.NeedsYou },
                                        { it.key.path !in pinnedSessionPaths },
                                        { it.foldedState.priority },
                                        { -(updatedMs[it.key] ?: 0L) },
                                    ),
                                ),
                            )
                        }
                        .sortedWith(
                            compareBy<AgentWorktreeGroup>(
                                { wt -> wt.sessions.none { it.foldedState == AgentState.NeedsYou } },
                                { wt -> wt.sessions.none { it.key.path in pinnedSessionPaths } },
                                { wt -> wt.sessions.minOfOrNull { it.foldedState.priority } ?: Int.MAX_VALUE },
                            ),
                        )
                    AgentRepoGroup(repoLabel = repoLabel, worktrees = worktrees)
                }
                .sortedWith(
                    compareBy<AgentRepoGroup>(
                        { repo -> repo.worktrees.none { wt -> wt.sessions.any { it.foldedState == AgentState.NeedsYou } } },
                        { repo -> repo.worktrees.none { wt -> wt.sessions.any { it.key.path in pinnedSessionPaths } } },
                        { repo -> repo.worktrees.minOfOrNull { wt -> wt.sessions.minOfOrNull { it.foldedState.priority } ?: Int.MAX_VALUE } ?: Int.MAX_VALUE },
                        { it.repoLabel.lowercase() },
                    ),
                )
            MachineAgentTree(
                machineId = machineId,
                machineName = machine?.displayName ?: machineId,
                online = machine?.online ?: machineSessions.any { it.isLive },
                repos = repoGroups,
                totalSessions = machineSessions.size,
                needsYouCount = machineSessions.count { it.foldedState == AgentState.NeedsYou },
                workingCount = machineSessions.count { it.foldedState == AgentState.Working },
            )
        }
        .sortedWith(
            compareByDescending<MachineAgentTree> { it.needsYouCount }
                .thenByDescending { tree -> tree.repos.any { r -> r.worktrees.any { w -> w.sessions.any { it.key.path in pinnedSessionPaths } } } }
                .thenByDescending { it.workingCount }
                .thenByDescending { it.online }
                .thenBy { it.machineName.lowercase() },
        )
}

private fun Item.isRenderableImage(): Boolean {
    val payload = image ?: return false
    return kind == "image" && (payload.data.isNotBlank() || payload.lazy == true)
}

private data class AttachedUserPhotos(
    val count: Int,
    val imageItemIds: List<String>,
    val payloads: Map<String, ImagePayload>,
    val absorbedIndices: List<Int>,
)

private fun collectAttachedUserPhotos(sorted: List<Item>, index: Int, raw: String): AttachedUserPhotos {
    val paths = PhotoMessage.echoedPaths(raw)
    if (paths.isEmpty() && !PhotoMessage.hasImageBlock(raw)) {
        return AttachedUserPhotos(0, emptyList(), emptyMap(), emptyList())
    }
    fun isUserImage(i: Int) = sorted.getOrNull(i)?.let { it.role == "user" && it.kind == "image" } == true
    val indices = mutableListOf<Int>()
    var before = index - 1
    while (isUserImage(before)) { indices += before; before-- }
    indices.reverse()
    var after = index + 1
    while (isUserImage(after)) { indices += after; after++ }

    val renderableItems = indices.mapNotNull { idx -> sorted[idx].takeIf { it.isRenderableImage() } }
    val count = if (paths.isNotEmpty()) paths.size else indices.size
    return AttachedUserPhotos(
        count = count,
        imageItemIds = renderableItems.map { it.id },
        payloads = renderableItems.mapNotNull { item -> item.image?.let { item.id to it } }.toMap(),
        absorbedIndices = indices,
    )
}

private fun isSeqSorted(items: List<Item>): Boolean {
    for (i in 1 until items.size) {
        if (items[i].seq < items[i - 1].seq) return false
    }
    return true
}

/**
 * Projects raw wire items + optimistic local bubbles into UI rows while enforcing Super Rule 2:
 * tool calls, thinking, and folded runs collapse into a single summary row by default.
 */
fun projectTranscriptRows(
    items: List<Item>,
    optimistic: List<OptimisticMessage>,
): List<TranscriptRow> {
    if (items.isEmpty() && optimistic.isEmpty()) return emptyList()
    val rows = ArrayList<TranscriptRow>(items.size + optimistic.size)
    val pendingSteps = mutableListOf<ToolStepSummary>()

    fun flushTools() {
        if (pendingSteps.isEmpty()) return
        rows += TranscriptRow.ToolGroupRow(stableId = "tools-${pendingSteps.first().id}", steps = pendingSteps.toList())
        pendingSteps.clear()
    }

    val sorted = if (isSeqSorted(items)) items else items.sortedBy { it.seq }
    val attachedPhotosByTextIndex = HashMap<Int, AttachedUserPhotos>()
    val absorbedImageIndices = HashSet<Int>()
    for (index in sorted.indices) {
        val item = sorted[index]
        if (item.role == "user" && item.kind == "text") {
            val attached = collectAttachedUserPhotos(sorted, index, item.text.orEmpty())
            if (attached.count > 0 || attached.absorbedIndices.isNotEmpty()) {
                attachedPhotosByTextIndex[index] = attached
                absorbedImageIndices.addAll(attached.absorbedIndices)
            }
        }
    }

    for (index in sorted.indices) {
        val item = sorted[index]
        when (item.kind) {
            "tool_use", "tool_result", "thinking", "fold" -> {
                val count = item.fold?.let { maxOf(1, it.tools + it.thoughts + it.items) } ?: 1
                val stepName = item.toolName?.takeIf(String::isNotBlank) ?: item.kind
                val stepDetail = item.text?.trim()?.take(180).orEmpty()
                if (item.kind == "fold" && count > 1) {
                    repeat(count) { idx ->
                        pendingSteps += ToolStepSummary(
                            id = "${item.id}-$idx",
                            name = stepName,
                            detail = if (idx == 0) stepDetail else "",
                            isError = item.isError == true,
                        )
                    }
                } else {
                    pendingSteps += ToolStepSummary(
                        id = item.id,
                        name = stepName,
                        detail = stepDetail,
                        isError = item.isError == true,
                    )
                }
            }
            "text", "notice", "recap" -> {
                val isUser = item.role == "user"
                val raw = item.text.orEmpty()
                val shown = if (isUser && item.kind == "text") PhotoMessage.shown(raw) else null
                val body = (shown?.text ?: raw).trim()
                val attached = attachedPhotosByTextIndex[index]
                val imageCount = attached?.count ?: 0
                if (body.isEmpty() && imageCount == 0) continue
                flushTools()
                val starEligible = item.kind == "text" &&
                    item.role in setOf("user", "assistant") &&
                    item.injected == null &&
                    item.wake != true &&
                    item.narration != true &&
                    !item.id.startsWith("realtime-")
                rows += TranscriptRow.MessageRow(
                    stableId = item.id,
                    isUser = isUser,
                    text = body,
                    timestamp = item.ts,
                    imageCount = imageCount,
                    imageItemIds = attached?.imageItemIds.orEmpty(),
                    inlineImagePayloads = attached?.payloads.orEmpty(),
                    itemId = item.id,
                    itemRole = item.role,
                    senderName = item.from?.trim()?.takeIf(String::isNotEmpty),
                    sourceFingerprint = item.sourceFingerprint,
                    fullSize = item.fullSize,
                    starEligible = starEligible,
                )
            }
            "image" -> {
                if (index in absorbedImageIndices || !item.isRenderableImage()) continue
                val payload = item.image ?: continue
                flushTools()
                rows += TranscriptRow.MessageRow(
                    stableId = item.id,
                    isUser = item.role == "user",
                    text = "",
                    timestamp = item.ts,
                    imageCount = 1,
                    imageItemIds = listOf(item.id),
                    inlineImagePayloads = mapOf(item.id to payload),
                )
            }
            else -> Unit
        }
    }
    flushTools()

    if (optimistic.isNotEmpty()) {
        val echoedIds = HashSet<String>(items.size)
        for (item in items) {
            echoedIds.add(item.clientMsgId ?: item.id)
        }
        for (msg in optimistic) {
            if (msg.clientMessageId in echoedIds) continue
            rows += TranscriptRow.MessageRow(
                stableId = "opt-${msg.clientMessageId}",
                isUser = true,
                text = msg.text,
                optimisticStatus = msg.status,
                imageCount = msg.photoPaths.size,
            )
        }
    }
    return rows
}

data class SpatialApprovalReceipt(
    val sessionKey: SessionKey,
    val interactionId: String,
    val kind: Kind,
    val edited: Boolean = false,
    val senderLabel: String? = null,
    val denyReason: String? = null,
) {
    enum class Kind { Allowed, AlwaysAllowed, Denied }
}

/** Keep a visible review on its current request, or advance after the hub removes it. */
internal fun SpatialUiState.withPendingInteractions(pending: List<Interaction>): SpatialUiState {
    val prunedResets = if (interactionAckResetGenerations.isEmpty()) {
        interactionAckResetGenerations
    } else {
        val activeKeys = pending.mapTo(HashSet(pending.size)) {
            persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(it)
        }
        interactionAckResetGenerations.filterKeys { it in activeKeys }
    }
    val next = copy(
        pendingInteractions = pending,
        interactionAckResetGenerations = prunedResets,
    )
    val reviewer = subwindowMode as? SubwindowMode.NeedsYouReviewer ?: return next
    val actionable = next.actionableInteractions
    val current = actionable.firstOrNull { it.id == reviewer.interactionId } ?: actionable.firstOrNull()
    return next.copy(
        subwindowMode = SubwindowMode.NeedsYouReviewer(current?.id),
        selectedAgentSessionKey = current?.sessionKey ?: selectedAgentSessionKey,
    )
}
