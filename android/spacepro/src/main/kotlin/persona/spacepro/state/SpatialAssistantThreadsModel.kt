package persona.spacepro.state

import persona.core.contracts.Session
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.CONVERSATION_GROUPS_MAX
import persona.core.contracts.api.ConversationGroup
import persona.core.contracts.api.ConversationGroupColors
import persona.core.contracts.api.ConversationGroupConflictException
import persona.core.contracts.api.ConversationGroupNotFoundException
import persona.core.contracts.api.ConversationGroupUnconfirmedException
import persona.core.contracts.parseTime
import persona.core.domain.ConversationGroupNameProblem
import persona.core.domain.conversationGroupOf
import persona.core.domain.effectiveConversationGroups
import persona.core.domain.moveConversationGroupTo
import persona.core.domain.nextConversationGroupColor
import persona.core.domain.partitionConversationsByGroup
import persona.core.domain.validateConversationGroupName
import persona.core.hub.HubFailure

/** Sub-tabs inside the Wave 40 collapsible Assistant Threads & Groups Settings block. */
enum class SpatialAssistantThreadsTab { Active, Archived, Groups }

/** Positive completion notices for Wave 40 assistant thread & group operations. */
enum class SpatialAssistantThreadsNoticeKind {
    Renamed,
    Pinned,
    Unpinned,
    Archived,
    Unarchived,
    Compacting,
    Deleted,
    StartedNewMain,
    ClearedMain,
    GroupUpdated,
    GroupCreated,
    GroupRenamed,
    GroupReordered,
    GroupRecolored,
    GroupDeleted,
}

/** Classified failure states for Wave 40 assistant thread & group operations. */
enum class SpatialAssistantThreadsErrorKind {
    Busy,
    Compacting,
    MainChanged,
    Gone,
    Unsupported,
    Forbidden,
    Conflict,
    NotFound,
    Unconfirmed,
    GroupLimitReached,
    TagsLimitReached,
    InvalidName,
    Refused,
    Failed,
}

/** Hub-generation-fenced state for Wave 40 native Assistant Thread & Group Management. */
data class SpatialAssistantThreadsState(
    val hubGeneration: Long = 0L,
    val loaded: Boolean = false,
    val loading: Boolean = false,
    val busy: Boolean = false,
    val archivedLoading: Boolean = false,
    val archivedLoaded: Boolean = false,
    val archivedSupported: Boolean = true,
    val loadedManager: String? = null,
    val mainSessionId: String? = null,
    val backgroundSupervisorId: String? = null,
    val leaderIds: List<String> = emptyList(),
    val pinsSupported: Boolean = false,
    val pinsOrthogonal: Boolean = false,
    val pinnedIds: List<String> = emptyList(),
    val groupsSupported: Boolean = false,
    val groupsEditable: Boolean = false,
    val groupsCustomized: Boolean = false,
    val groups: List<ConversationGroup> = emptyList(),
    val expectedGroups: List<ConversationGroup> = emptyList(),
    val archivedSessions: List<Session> = emptyList(),
    val feedbackKind: SpatialAssistantThreadsNoticeKind? = null,
    val feedbackErrorKind: SpatialAssistantThreadsErrorKind? = null,
    val feedbackDetail: String? = null,
    val feedbackNonce: Long = 0L,
) {
    val hasFeedback: Boolean get() = feedbackKind != null || feedbackErrorKind != null
}

/**
 * Pure JVM-testable domain helpers for Wave 40 Assistant Thread & Group Management:
 * - Reuses canonical `persona.core.domain.ConversationGrouping` rules (`effectiveConversationGroups`,
 *   `conversationGroupOf`, `partitionConversationsByGroup`, `moveConversationGroupTo`,
 *   `validateConversationGroupName`, `nextConversationGroupColor`) for exact hub/phone/web parity.
 * - Enforces main-thread and background-supervisor protection (never archive/delete/pin protected threads).
 * - Preserves conditional optimistic-lock snapshots (`expectedGroups`) and exact hub error classification.
 */
object SpatialAssistantThreadsModel {
    const val MAX_THREAD_TITLE_CHARS: Int = 120
    private const val MAX_DETAIL_CHARS: Int = 160

    fun normalizeManager(raw: String?): String? = raw?.trim()?.takeIf(String::isNotEmpty)

    fun effectiveMainId(
        threadsState: SpatialAssistantThreadsState,
        fallbackMainId: String?,
    ): String? = threadsState.mainSessionId?.trim()?.takeIf(String::isNotEmpty)
        ?: fallbackMainId?.trim()?.takeIf(String::isNotEmpty)

    fun applyConfig(
        prev: SpatialAssistantThreadsState,
        config: AssistantConfig,
        manager: String?,
        hubGen: Long,
    ): SpatialAssistantThreadsState {
        val displayGroups = effectiveConversationGroups(
            setting = config.conversationGroups,
            tagFilters = config.conversationTagFilters,
            conditional = false,
        )
        val conditionalGroups = effectiveConversationGroups(
            setting = config.conversationGroups,
            tagFilters = config.conversationTagFilters,
            conditional = config.supportsConversationGroupEdits,
        )
        val pinned = config.conversationPins
            .mapNotNull { it.normalized()?.conversationId }
            .distinct()
        return prev.copy(
            hubGeneration = hubGen,
            loaded = true,
            loading = false,
            loadedManager = normalizeManager(manager),
            mainSessionId = config.main?.trim()?.takeIf(String::isNotEmpty),
            backgroundSupervisorId = config.backgroundSupervisor?.trim()?.takeIf(String::isNotEmpty),
            leaderIds = config.leaders.mapNotNull { it.trim().takeIf(String::isNotEmpty) }.distinct(),
            pinsSupported = config.supportsConversationPins,
            pinsOrthogonal = config.supportsOrthogonalConversationPins,
            pinnedIds = pinned,
            groupsSupported = config.conversationGroups.supported || displayGroups.isNotEmpty(),
            groupsEditable = config.supportsConversationGroupEdits,
            groupsCustomized = config.conversationGroups.customized,
            groups = displayGroups,
            expectedGroups = conditionalGroups,
        )
    }

    fun isMainThread(
        session: Session,
        threadsState: SpatialAssistantThreadsState,
        fallbackMainId: String?,
    ): Boolean {
        val mainId = effectiveMainId(threadsState, fallbackMainId) ?: return false
        return session.sessionId == mainId
    }

    fun isBackgroundSupervisor(
        session: Session,
        threadsState: SpatialAssistantThreadsState,
    ): Boolean {
        val supervisorId = threadsState.backgroundSupervisorId?.takeIf(String::isNotEmpty) ?: return false
        return session.sessionId == supervisorId
    }

    fun isProtectedThread(
        session: Session,
        threadsState: SpatialAssistantThreadsState,
        fallbackMainId: String?,
    ): Boolean = isMainThread(session, threadsState, fallbackMainId) || isBackgroundSupervisor(session, threadsState)

    fun isPinnedThread(
        session: Session,
        threadsState: SpatialAssistantThreadsState,
    ): Boolean = session.sessionId in threadsState.pinnedIds

    fun isLeaderThread(
        session: Session,
        threadsState: SpatialAssistantThreadsState,
    ): Boolean = session.sessionId in threadsState.leaderIds

    fun canPinThread(
        session: Session,
        threadsState: SpatialAssistantThreadsState,
        fallbackMainId: String?,
    ): Boolean {
        if (!threadsState.pinsSupported) return false
        if (session.archived || session.deleted) return false
        if (isProtectedThread(session, threadsState, fallbackMainId)) return false
        if (isPinnedThread(session, threadsState)) return true
        if (!threadsState.pinsOrthogonal && isLeaderThread(session, threadsState)) return false
        return true
    }

    fun canArchiveThread(
        session: Session,
        threadsState: SpatialAssistantThreadsState,
        fallbackMainId: String?,
    ): Boolean = !session.archived && !session.deleted && !isProtectedThread(session, threadsState, fallbackMainId)

    fun canDeleteThread(
        session: Session,
        threadsState: SpatialAssistantThreadsState,
        fallbackMainId: String?,
    ): Boolean = !session.deleted && !isProtectedThread(session, threadsState, fallbackMainId)

    fun canCompactThread(session: Session): Boolean {
        if (session.archived || session.deleted) return false
        if (session.starting) return false
        if (session.compaction?.running == true) return false
        if (session.status.equals("working", ignoreCase = true)) return false
        return true
    }

    /**
     * Active non-health assistant conversations for the currently viewed assistant manager,
     * sorted canonically: Main chat first, then pinned chats in hub pin order, then leaders,
     * then remaining threads newest-first by `updatedAt`.
     */
    fun activeThreads(
        sessions: List<Session>,
        threadsState: SpatialAssistantThreadsState,
        fallbackMainId: String?,
        activeManager: String?,
    ): List<Session> {
        val base = sessions.filter { s ->
            s.assistant && !s.archived && !s.deleted && s.space.isNullOrBlank()
        }
        if (base.isEmpty()) return emptyList()
        val normalizedTarget = normalizeManager(activeManager)
        val scoped = base.filter { normalizeManager(it.manager) == normalizedTarget }
        if (scoped.isEmpty()) return emptyList()
        val mainId = effectiveMainId(threadsState, fallbackMainId)
        val pinRank = threadsState.pinnedIds.withIndex().associate { it.value to it.index }
        val leaderRank = threadsState.leaderIds.withIndex().associate { it.value to it.index }
        return scoped
            .map { s -> s to (parseTime(s.updatedAt)?.toEpochMilli() ?: 0L) }
            .sortedWith(
                compareBy<Pair<Session, Long>>(
                    { if (mainId != null && it.first.sessionId == mainId) 0 else 1 },
                    { pinRank[it.first.sessionId] ?: Int.MAX_VALUE },
                    { leaderRank[it.first.sessionId] ?: Int.MAX_VALUE },
                    { -it.second },
                    { it.first.sessionId },
                ),
            )
            .map { it.first }
    }

    fun groupForSession(
        session: Session,
        groups: List<ConversationGroup>,
    ): ConversationGroup? {
        val tag = conversationGroupOf(session.tags, groups) ?: return null
        return groups.firstOrNull { it.tag == tag }
    }

    fun threadCountsByGroup(
        threads: List<Session>,
        groups: List<ConversationGroup>,
    ): Map<String, Int> {
        if (groups.isEmpty()) return emptyMap()
        val partitioned = partitionConversationsByGroup(threads, groups) { it.tags }
        val counts = LinkedHashMap<String, Int>(partitioned.sections.size)
        for (section in partitioned.sections) {
            counts[section.group.tag] = section.items.size
        }
        return counts
    }

    fun normalizeThreadTitle(raw: String): String? {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return null
        return if (trimmed.length <= MAX_THREAD_TITLE_CHARS) {
            trimmed
        } else {
            SpatialKnowledgeWriteModel.truncateSurrogateSafe(trimmed, MAX_THREAD_TITLE_CHARS).removeSuffix("…")
        }
    }

    fun validateNewGroupName(
        raw: String,
        existingGroups: List<ConversationGroup>,
    ): SpatialAssistantThreadsErrorKind? {
        if (existingGroups.size >= CONVERSATION_GROUPS_MAX) {
            return SpatialAssistantThreadsErrorKind.GroupLimitReached
        }
        val problem = validateConversationGroupName(raw, existingGroups, editingTag = null)
        if (problem != null) {
            return when (problem) {
                ConversationGroupNameProblem.Empty,
                ConversationGroupNameProblem.TooLong -> SpatialAssistantThreadsErrorKind.InvalidName
                ConversationGroupNameProblem.Taken -> SpatialAssistantThreadsErrorKind.Conflict
            }
        }
        val trimmed = raw.trim()
        if (existingGroups.any { it.tag == trimmed }) {
            return SpatialAssistantThreadsErrorKind.Conflict
        }
        return null
    }

    fun validateRenameGroupName(
        raw: String,
        fromTag: String,
        existingGroups: List<ConversationGroup>,
    ): SpatialAssistantThreadsErrorKind? {
        val problem = validateConversationGroupName(raw, existingGroups, editingTag = fromTag)
        return when (problem) {
            null -> null
            ConversationGroupNameProblem.Empty,
            ConversationGroupNameProblem.TooLong -> SpatialAssistantThreadsErrorKind.InvalidName
            ConversationGroupNameProblem.Taken -> SpatialAssistantThreadsErrorKind.Conflict
        }
    }

    fun normalizeGroupColor(
        raw: String?,
        existingGroups: List<ConversationGroup>,
    ): String {
        val candidate = raw?.trim()?.lowercase()
        return if (candidate != null && candidate in ConversationGroupColors) {
            candidate
        } else {
            nextConversationGroupColor(existingGroups)
        }
    }

    fun moveGroupByOffset(
        groups: List<ConversationGroup>,
        tag: String,
        delta: Int,
    ): List<ConversationGroup> {
        val currentIdx = groups.indexOfFirst { it.tag == tag }
        if (currentIdx < 0 || delta == 0) return groups
        val targetIdx = (currentIdx + delta).coerceIn(0, groups.lastIndex)
        return moveConversationGroupTo(groups, tag, targetIdx)
    }

    fun classifyFailure(error: Throwable): Pair<SpatialAssistantThreadsErrorKind, String?> {
        val sanitizedDetail = sanitizeDetail(error.message)
        return when (error) {
            is AssistantRefused -> {
                val kind = when (error.code.trim().lowercase()) {
                    "busy" -> SpatialAssistantThreadsErrorKind.Busy
                    "compacting" -> SpatialAssistantThreadsErrorKind.Compacting
                    "main_changed" -> SpatialAssistantThreadsErrorKind.MainChanged
                    "gone", "not_found", "conversation_not_found", "conversation_deleted" ->
                        SpatialAssistantThreadsErrorKind.Gone
                    "unsupported", "unsupported_feature", "not_supported" ->
                        SpatialAssistantThreadsErrorKind.Unsupported
                    else -> SpatialAssistantThreadsErrorKind.Refused
                }
                kind to sanitizedDetail
            }
            is ConversationGroupConflictException ->
                SpatialAssistantThreadsErrorKind.Conflict to sanitizedDetail
            is ConversationGroupNotFoundException ->
                SpatialAssistantThreadsErrorKind.NotFound to sanitizedDetail
            is ConversationGroupUnconfirmedException ->
                SpatialAssistantThreadsErrorKind.Unconfirmed to sanitizedDetail
            is HubFailure -> {
                val code = error.code?.trim()?.lowercase().orEmpty()
                val kind = when {
                    error.status == 403 -> SpatialAssistantThreadsErrorKind.Forbidden
                    error.status == 409 -> SpatialAssistantThreadsErrorKind.Conflict
                    error.status == 405 || error.status == 501 ||
                        code in setOf("unsupported", "unsupported_feature", "not_supported") ->
                        SpatialAssistantThreadsErrorKind.Unsupported
                    error.status == 404 && code in setOf("not_found", "conversation_not_found") ->
                        SpatialAssistantThreadsErrorKind.NotFound
                    error.status == 404 -> SpatialAssistantThreadsErrorKind.Unsupported
                    else -> SpatialAssistantThreadsErrorKind.Failed
                }
                kind to sanitizeDetail(error.detail ?: error.message)
            }
            is UnsupportedOperationException ->
                SpatialAssistantThreadsErrorKind.Unsupported to null
            else -> SpatialAssistantThreadsErrorKind.Failed to sanitizedDetail
        }
    }

    private fun sanitizeDetail(raw: String?): String? {
        val cleaned = raw?.let(SpatialTranscriptActionsModel::redactForClipboard)
            ?.replace('\n', ' ')
            ?.replace('\r', ' ')
            ?.trim()
            ?.takeIf(String::isNotEmpty)
            ?: return null
        return if (cleaned.length <= MAX_DETAIL_CHARS) {
            cleaned
        } else {
            SpatialKnowledgeWriteModel.truncateSurrogateSafe(cleaned, MAX_DETAIL_CHARS)
        }
    }

    /** Seeds realistic Demo state for Wave 40 Settings › Assistant Threads & Groups. */
    fun seedDemoState(
        hubGen: Long,
        mainSessionId: String?,
        pinnedIds: List<String>,
        workGroupName: String,
        readingGroupName: String,
        archivedSession: Session,
    ): SpatialAssistantThreadsState {
        val demoGroups = listOf(
            ConversationGroup(tag = workGroupName, color = "blue"),
            ConversationGroup(tag = readingGroupName, color = "teal"),
        )
        return SpatialAssistantThreadsState(
            hubGeneration = hubGen,
            loaded = true,
            loading = false,
            archivedLoading = false,
            archivedLoaded = true,
            archivedSupported = true,
            mainSessionId = mainSessionId,
            pinsSupported = true,
            pinsOrthogonal = true,
            pinnedIds = pinnedIds,
            groupsSupported = true,
            groupsEditable = true,
            groupsCustomized = true,
            groups = demoGroups,
            expectedGroups = demoGroups,
            archivedSessions = listOf(archivedSession),
        )
    }
}
