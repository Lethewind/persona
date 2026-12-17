package persona.feature.chat

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SwarmBoardResponse
import persona.core.contracts.SwarmMember
import persona.core.contracts.SwarmMessage
import persona.core.contracts.SwarmMeta
import persona.core.contracts.SwarmPlan
import persona.core.contracts.SwarmSummary
import persona.core.contracts.api.SwarmBoardApi
import persona.core.contracts.api.SwarmBoardReadResult

internal const val SWARM_BOARD_INITIAL_LIMIT = 100
internal const val SWARM_BOARD_POLL_INTERVAL_MS = 3_000L
internal const val SWARM_PROBE_ACTIVE_POLL_MS = 10_000L
internal const val SWARM_PROBE_WORKING_POLL_MS = 8_000L
internal const val SWARM_LONG_MESSAGE_CHARS = 360
internal const val SWARM_LONG_MESSAGE_LINES = 6
private const val SWARM_PREVIEW_MAX_CHARS = 320
private const val SWARM_MAX_CATCHUP_PAGES = 3

/** Identifies which backend route backs a Swarm Board view. */
sealed interface SwarmBoardTarget {
    data class SessionTarget(val sessionKey: SessionKey) : SwarmBoardTarget

    data class AssistantTarget(
        val conversationId: String,
        val machineId: String? = null,
        val manager: String? = null,
    ) : SwarmBoardTarget
}

/** Lightweight probe result for top-bar / status-strip entry visibility. */
sealed interface SwarmProbeState {
    data object Hidden : SwarmProbeState

    data class Present(
        val summary: SwarmSummary,
        val members: List<SwarmMember> = emptyList(),
        val boardMachineId: String? = null,
    ) : SwarmProbeState
}

/** Active message filter inside the Live Swarm Board sheet. */
sealed interface SwarmBoardFilter {
    data object All : SwarmBoardFilter
    data class Member(val name: String) : SwarmBoardFilter
    data class Thread(val threadId: String) : SwarmBoardFilter
}

/** Immutable UI state of the native Live Swarm Board sheet. */
data class SwarmBoardUiState(
    val loading: Boolean = false,
    val refreshing: Boolean = false,
    val present: Boolean = false,
    val active: Boolean = false,
    val machineId: String? = null,
    val sessionId: String? = null,
    val latestSeq: Long = 0L,
    val baselineSeq: Long = 0L,
    val baselineReady: Boolean = false,
    val hasMore: Boolean = false,
    val truncated: Boolean = false,
    val swarm: SwarmMeta? = null,
    val plan: SwarmPlan? = null,
    val members: List<SwarmMember> = emptyList(),
    val messages: List<SwarmMessage> = emptyList(),
    val filter: SwarmBoardFilter = SwarmBoardFilter.All,
    val error: String? = null,
    val forbidden: Boolean = false,
    val unsupported: Boolean = false,
    val lastUpdatedMillis: Long? = null,
) {
    val workers: List<SwarmMember> get() = members.filter { it.isWorker }
    val workingCount: Int get() = workers.count { it.state == "working" }
    val waitingCount: Int get() = workers.count { it.state == "waiting" }
    val stoppedCount: Int get() = workers.count { it.state == "stopped" }
    val filteredMessages: List<SwarmMessage> get() = filterSwarmMessages(messages, filter, plan)
    val hasLoadedData: Boolean get() = present && (members.isNotEmpty() || messages.isNotEmpty() || plan != null || swarm != null)
    fun isNewMessage(seq: Long): Boolean = baselineReady && seq > baselineSeq
}

/**
 * Decides whether a [Session] should run the lightweight `/swarm?summary=1` probe.
 * Deliberately does NOT hardcode `agent == "agy"` so multi-account runtimes (e.g. `agy2`, custom
 * runtime IDs) and Persona Assistant conversations backed by Antigravity are always covered.
 */
fun shouldProbeSwarm(session: Session?): Boolean {
    if (session == null || session.deleted) return false
    if (session.assistant) return true
    if (session.isCodex) return false
    if (session.agent.equals("claude", ignoreCase = true) && session.sourceKind != "runtime") return false
    return true
}

/** Builds the appropriate [SwarmBoardTarget] for a [Session] (Assistant vs Coding Agent route). */
fun swarmBoardTargetOf(session: Session): SwarmBoardTarget =
    if (session.assistant) {
        SwarmBoardTarget.AssistantTarget(
            conversationId = session.sessionId,
            machineId = session.machineId.takeIf(String::isNotBlank),
            manager = session.manager?.takeIf(String::isNotBlank),
        )
    } else {
        SwarmBoardTarget.SessionTarget(session.key)
    }

/**
 * Resolves an openable child [SessionKey] for [member], returning `null` if no child session is
 * known or if it points back to the currently open [currentSessionKey].
 */
fun resolveSwarmMemberTarget(
    member: SwarmMember,
    boardMachineId: String?,
    fallbackMachineId: String?,
    currentSessionKey: SessionKey? = null,
): SessionKey? {
    val resolved = member.openableSessionKey(boardMachineId, fallbackMachineId) ?: return null
    if (currentSessionKey != null && resolved == currentSessionKey) return null
    return resolved
}

/**
 * Merges incoming board messages into [existing], deduplicating by positive `seq` (latest payload
 * wins) and sorting strictly ascending by `seq`.
 */
fun mergeSwarmMessages(
    existing: List<SwarmMessage>,
    incoming: List<SwarmMessage>,
    incremental: Boolean,
): List<SwarmMessage> {
    val bySeq = LinkedHashMap<Long, SwarmMessage>()
    val unsequenced = LinkedHashMap<String, SwarmMessage>()

    fun record(msg: SwarmMessage) {
        if (msg.seq > 0L) {
            bySeq[msg.seq] = msg
        } else {
            val key = "${msg.agent}|${msg.time.orEmpty()}|${msg.text}"
            unsequenced[key] = msg
        }
    }

    if (incremental) {
        existing.forEach(::record)
    }
    incoming.forEach(::record)

    val sortedSequenced = bySeq.values.sortedBy { it.seq }
    return if (unsequenced.isEmpty()) sortedSequenced else sortedSequenced + unsequenced.values
}

/** Computes the highest known board sequence number across previous state, response, and messages. */
fun computeLatestSwarmSeq(
    existingLatest: Long,
    responseLatest: Long,
    messages: List<SwarmMessage>,
): Long {
    val maxMsgSeq = messages.maxOfOrNull { it.seq } ?: 0L
    return maxOf(existingLatest, responseLatest, maxMsgSeq)
}

/** Filters board messages by active member or thread filter. */
fun filterSwarmMessages(
    messages: List<SwarmMessage>,
    filter: SwarmBoardFilter,
    plan: SwarmPlan?,
): List<SwarmMessage> = when (filter) {
    SwarmBoardFilter.All -> messages
    is SwarmBoardFilter.Member -> messages.filter { it.agent == filter.name }
    is SwarmBoardFilter.Thread -> {
        val thread = plan?.threads?.firstOrNull { it.id == filter.threadId }
        if (thread == null || thread.tasks.isEmpty()) {
            messages
        } else {
            val taskSet = thread.tasks.toSet()
            messages.filter { msg ->
                msg.agent in taskSet || taskSet.any { task -> mentionsMember(msg.text, task) }
            }
        }
    }
}

internal fun mentionsMember(text: String, memberName: String): Boolean {
    if (memberName.isBlank() || text.isBlank()) return false
    val needle = "@$memberName"
    var start = 0
    while (true) {
        val idx = text.indexOf(needle, startIndex = start)
        if (idx < 0) return false
        val after = idx + needle.length
        val validBoundary = after == text.length || !isMemberNameChar(text[after])
        if (validBoundary) return true
        start = after
    }
}

private fun isMemberNameChar(c: Char): Boolean =
    c.isLetterOrDigit() || c == '-' || c == '_'

/**
 * Formats a raw `board.jsonl` timestamp string (such as `"2026-12-17 01:53:16"` or RFC3339
 * `"2026-12-17T06:52:08Z"`) into a compact label (`"12-17 01:53:16"`) without guessing time zones.
 */
fun formatSwarmMessageTime(raw: String?): String? {
    val trimmed = raw?.trim()?.takeIf(String::isNotEmpty) ?: return null
    if (trimmed.length >= 19 &&
        trimmed[4] == '-' &&
        trimmed[7] == '-' &&
        (trimmed[10] == ' ' || trimmed[10] == 'T' || trimmed[10] == 't') &&
        trimmed[13] == ':' &&
        trimmed[16] == ':'
    ) {
        return "${trimmed.substring(5, 10)} ${trimmed.substring(11, 19)}"
    }
    return trimmed
}

/**
 * Formats a raw board timestamp into a concise display label matching the locked UX spec:
 * same-day timestamps (`raw` starts with [todayDatePrefix] `YYYY-MM-DD`) render as `HH:MM:SS`,
 * while cross-day timestamps render as `MM-DD HH:MM`.
 */
fun formatSwarmMessageShortTime(raw: String?, todayDatePrefix: String? = null): String? {
    val trimmed = raw?.trim()?.takeIf(String::isNotEmpty) ?: return null
    if (trimmed.length >= 19 &&
        trimmed[4] == '-' &&
        trimmed[7] == '-' &&
        (trimmed[10] == ' ' || trimmed[10] == 'T' || trimmed[10] == 't') &&
        trimmed[13] == ':' &&
        trimmed[16] == ':'
    ) {
        if (!todayDatePrefix.isNullOrBlank() && trimmed.startsWith(todayDatePrefix)) {
            return trimmed.substring(11, 19)
        }
        return "${trimmed.substring(5, 10)} ${trimmed.substring(11, 16)}"
    }
    return trimmed
}

/** Whether [text] exceeds the compact card preview threshold and should render with expand/collapse. */
fun isLongSwarmMessage(text: String): Boolean {
    if (text.length > SWARM_LONG_MESSAGE_CHARS) return true
    var breaks = 0
    for (c in text) {
        if (c == '\n') {
            breaks++
            if (breaks >= SWARM_LONG_MESSAGE_LINES) return true
        }
    }
    return false
}

/** Builds a clean collapsed preview for long board messages. */
fun swarmMessagePreview(text: String): String {
    val lines = text.lineSequence().take(SWARM_LONG_MESSAGE_LINES).toList()
    val joined = lines.joinToString("\n")
    val truncatedByLines = lines.size == SWARM_LONG_MESSAGE_LINES && text.length > joined.length
    return when {
        joined.length > SWARM_PREVIEW_MAX_CHARS -> joined.take(SWARM_PREVIEW_MAX_CHARS).trimEnd() + "…"
        truncatedByLines -> joined.trimEnd() + "…"
        else -> joined
    }
}

/** Pure state transition applying a [SwarmBoardResponse] to [previous]. */
fun applySwarmBoardResponse(
    previous: SwarmBoardUiState,
    response: SwarmBoardResponse,
    incremental: Boolean,
    nowMillis: Long = System.currentTimeMillis(),
): SwarmBoardUiState {
    if (!response.present) {
        return SwarmBoardUiState(
            loading = false,
            refreshing = false,
            present = false,
            active = false,
            machineId = response.machineId,
            sessionId = response.sessionId,
            latestSeq = 0L,
            baselineSeq = 0L,
            baselineReady = false,
            hasMore = false,
            truncated = false,
            lastUpdatedMillis = nowMillis,
        )
    }

    val mergedMessages = mergeSwarmMessages(previous.messages, response.messages, incremental)
    val latestSeq = computeLatestSwarmSeq(
        existingLatest = if (incremental) previous.latestSeq else 0L,
        responseLatest = response.latestSeq,
        messages = mergedMessages,
    )
    val nextPlan = response.plan ?: previous.plan
    val nextMembers = response.members.ifEmpty { if (incremental) previous.members else emptyList() }
    val nextFilter = when (val current = previous.filter) {
        SwarmBoardFilter.All -> current
        is SwarmBoardFilter.Member ->
            if (nextMembers.isEmpty() || nextMembers.any { it.name == current.name }) current else SwarmBoardFilter.All
        is SwarmBoardFilter.Thread ->
            if (nextPlan?.threads?.any { it.id == current.threadId } == true) current else SwarmBoardFilter.All
    }

    val nextBaselineSeq = if (previous.baselineReady) previous.baselineSeq else latestSeq

    return previous.copy(
        loading = false,
        refreshing = false,
        present = true,
        active = response.active,
        machineId = response.machineId ?: previous.machineId,
        sessionId = response.sessionId ?: previous.sessionId,
        latestSeq = latestSeq,
        baselineSeq = nextBaselineSeq,
        baselineReady = true,
        hasMore = if (incremental) previous.hasMore || response.hasMore else response.hasMore,
        truncated = if (incremental) previous.truncated || response.truncated else response.truncated,
        swarm = response.swarm ?: previous.swarm,
        plan = nextPlan,
        members = nextMembers,
        messages = mergedMessages,
        filter = nextFilter,
        error = null,
        forbidden = false,
        unsupported = false,
        lastUpdatedMillis = nowMillis,
    )
}

/** Coordinates initial tail load, incremental `since_seq` polling, and manual refresh for one target. */
class SwarmBoardController(
    private val target: SwarmBoardTarget,
    private val api: SwarmBoardApi,
    initialFilter: SwarmBoardFilter = SwarmBoardFilter.All,
    private val initialLimit: Int = SWARM_BOARD_INITIAL_LIMIT,
    private val clock: () -> Long = System::currentTimeMillis,
) {
    private val mutex = Mutex()
    private val _state = MutableStateFlow(SwarmBoardUiState(loading = true, filter = initialFilter))
    val state: StateFlow<SwarmBoardUiState> = _state.asStateFlow()

    fun setFilter(filter: SwarmBoardFilter) {
        _state.update { current ->
            if (current.filter == filter) current.copy(filter = SwarmBoardFilter.All)
            else current.copy(filter = filter)
        }
    }

    fun clearFilter() {
        _state.update { it.copy(filter = SwarmBoardFilter.All) }
    }

    suspend fun loadInitial() {
        mutex.withLock {
            val hadContent = _state.value.hasLoadedData
            _state.update {
                it.copy(
                    loading = !hadContent,
                    refreshing = hadContent,
                    error = null,
                    forbidden = false,
                    unsupported = false,
                )
            }
            when (val result = read(sinceSeq = 0L, limit = initialLimit)) {
                is SwarmBoardReadResult.Loaded -> {
                    _state.update { applySwarmBoardResponse(it, result.board, incremental = false, nowMillis = clock()) }
                }
                SwarmBoardReadResult.Unsupported -> {
                    _state.update { it.copy(loading = false, refreshing = false, unsupported = true, error = null) }
                }
                is SwarmBoardReadResult.Forbidden -> {
                    _state.update { it.copy(loading = false, refreshing = false, forbidden = true, error = result.message) }
                }
                is SwarmBoardReadResult.Failed -> {
                    _state.update { it.copy(loading = false, refreshing = false, error = result.message) }
                }
            }
        }
    }

    /**
     * Fetches incremental updates (`since_seq > 0`) when already loaded, or falls back to an initial
     * load when no snapshot has been received yet. Catches up bounded pages if `has_more` is set.
     */
    suspend fun refresh(manual: Boolean = false) {
        mutex.withLock {
            val snapshot = _state.value
            if (!snapshot.present && !snapshot.hasLoadedData) {
                _state.update {
                    it.copy(
                        loading = true,
                        refreshing = false,
                        error = null,
                        forbidden = false,
                        unsupported = false,
                    )
                }
                applyResult(read(sinceSeq = 0L, limit = initialLimit), incremental = false)
                return
            }

            if (manual) {
                _state.update { it.copy(refreshing = true, error = null) }
            }

            var cursor = _state.value.latestSeq
            var pages = 0
            while (pages < SWARM_MAX_CATCHUP_PAGES) {
                pages++
                val incremental = cursor > 0L
                val result = read(sinceSeq = cursor, limit = initialLimit)
                val loaded = applyResult(result, incremental = incremental) ?: break
                val nextCursor = _state.value.latestSeq
                if (!incremental || !loaded.hasMore || nextCursor <= cursor) break
                cursor = nextCursor
            }
            _state.update { it.copy(loading = false, refreshing = false) }
        }
    }

    private fun applyResult(result: SwarmBoardReadResult, incremental: Boolean): SwarmBoardResponse? = when (result) {
        is SwarmBoardReadResult.Loaded -> {
            _state.update { applySwarmBoardResponse(it, result.board, incremental = incremental, nowMillis = clock()) }
            result.board
        }
        SwarmBoardReadResult.Unsupported -> {
            _state.update { it.copy(loading = false, refreshing = false, unsupported = true, active = false) }
            null
        }
        is SwarmBoardReadResult.Forbidden -> {
            _state.update { it.copy(loading = false, refreshing = false, forbidden = true, active = false, error = result.message) }
            null
        }
        is SwarmBoardReadResult.Failed -> {
            _state.update { it.copy(loading = false, refreshing = false, error = result.message) }
            null
        }
    }

    private suspend fun read(sinceSeq: Long, limit: Int): SwarmBoardReadResult = try {
        when (target) {
            is SwarmBoardTarget.SessionTarget ->
                api.sessionSwarm(target.sessionKey, sinceSeq = sinceSeq, limit = limit, summary = false)
            is SwarmBoardTarget.AssistantTarget ->
                api.assistantSwarm(
                    conversationId = target.conversationId,
                    machineId = target.machineId,
                    manager = target.manager,
                    sinceSeq = sinceSeq,
                    limit = limit,
                    summary = false,
                )
        }
    } catch (cancelled: CancellationException) {
        throw cancelled
    }
}

internal sealed interface SwarmProbeOutcome {
    data class Loaded(val state: SwarmProbeState) : SwarmProbeOutcome
    data object Unsupported : SwarmProbeOutcome
    data object Failed : SwarmProbeOutcome
}

internal suspend fun probeSwarmSummaryOutcome(target: SwarmBoardTarget, api: SwarmBoardApi): SwarmProbeOutcome {
    val result = try {
        when (target) {
            is SwarmBoardTarget.SessionTarget -> api.sessionSwarm(target.sessionKey, summary = true)
            is SwarmBoardTarget.AssistantTarget -> api.assistantSwarm(
                conversationId = target.conversationId,
                machineId = target.machineId,
                manager = target.manager,
                summary = true,
            )
        }
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (_: Exception) {
        return SwarmProbeOutcome.Failed
    }
    return when (result) {
        SwarmBoardReadResult.Unsupported -> SwarmProbeOutcome.Unsupported
        is SwarmBoardReadResult.Forbidden, is SwarmBoardReadResult.Failed -> SwarmProbeOutcome.Failed
        is SwarmBoardReadResult.Loaded -> {
            val board = result.board
            if (!board.present) {
                SwarmProbeOutcome.Loaded(SwarmProbeState.Hidden)
            } else {
                val summary = board.toSummary()
                if (summary.present) {
                    SwarmProbeOutcome.Loaded(
                        SwarmProbeState.Present(
                            summary = summary,
                            members = board.members,
                            boardMachineId = board.machineId,
                        ),
                    )
                } else {
                    SwarmProbeOutcome.Loaded(SwarmProbeState.Hidden)
                }
            }
        }
    }
}

/** Runs a lightweight `summary=1` probe against [api] and collapses non-present / unsupported into [SwarmProbeState.Hidden]. */
suspend fun probeSwarmSummary(target: SwarmBoardTarget, api: SwarmBoardApi): SwarmProbeState =
    when (val outcome = probeSwarmSummaryOutcome(target, api)) {
        is SwarmProbeOutcome.Loaded -> outcome.state
        SwarmProbeOutcome.Unsupported, SwarmProbeOutcome.Failed -> SwarmProbeState.Hidden
    }
