package persona.spacepro.state

import persona.core.contracts.HeldAgentMessage
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.api.RewindFailure
import persona.core.contracts.api.RewindReason
import persona.core.contracts.api.RewindRestore
import persona.core.contracts.api.RewindTarget
import persona.core.domain.rewind.Rewind
import persona.core.domain.rewind.RewindEligibility
import persona.core.domain.sort.canEditQueue
import persona.core.domain.sort.ownQueued
import persona.core.domain.sort.steersQueue
import persona.core.hub.HubFailure

enum class SpatialTranscriptMutationNoticeKind {
    QueueUpdated,
    QueueSentNow,
    UndeliveredRetried,
    UndeliveredDeleted,
    UndeliveredStoppedAndSent,
    ForkedSession,
    Rewound,
    RewoundWithCode,
    EditedMessage,
    EditSendPendingRetry,
}

enum class SpatialTranscriptMutationErrorKind {
    HubUnsupported,
    NeedsFullDevice,
    NothingQueued,
    NodeOutdated,
    RewindMismatch,
    Refused,
    Failed,
}

/**
 * Saved Phase-2 send state when an in-place edit's Phase-1 `rewind(Edit)` already succeeded on the node
 * but Phase-2 `sendEditedMessage` failed (Wave 39, #18238). Retrying MUST invoke ONLY `sendEditedMessage`
 * with the same [clientMessageId] and NEVER re-run non-idempotent `rewind`.
 */
data class SpatialPendingEditedSend(
    val targetItemId: String,
    val text: String,
    val clientMessageId: String,
    val editGroupId: String? = null,
    val reuseImagesFromItemId: String? = null,
    val clearDraft: String? = null,
    val errorKind: SpatialTranscriptMutationErrorKind = SpatialTranscriptMutationErrorKind.Failed,
    val errorDetail: String? = null,
)

/** Per-session Wave 39 transcript mutation, queue, undelivered, fork, rewind, and in-place edit state. */
data class SpatialTranscriptMutationState(
    val busy: Boolean = false,
    val feedbackKind: SpatialTranscriptMutationNoticeKind? = null,
    val feedbackErrorKind: SpatialTranscriptMutationErrorKind? = null,
    val feedbackDetail: String? = null,
    val feedbackNonce: Long = 0L,
    val pendingEditedSend: SpatialPendingEditedSend? = null,
) {
    val hasFeedback: Boolean get() = feedbackKind != null || feedbackErrorKind != null
}

/**
 * Pure JVM-testable capability guards, payload builders, and error classifiers for Wave 39
 * transcript mutations backed by `ChatActions` (`HttpChatActions`).
 */
object SpatialTranscriptMutationsModel {
    private const val MAX_ERROR_DETAIL_CHARS = 240

    /**
     * Returns the 0-based indices to keep when removing [removeIndex] from the user's [ownQueuedCount]
     * queued messages, or `null` when [removeIndex] is out of range (e.g. a read-only relayed entry).
     */
    fun keepIndicesRemoving(ownQueuedCount: Int, removeIndex: Int): List<Int>? {
        if (ownQueuedCount <= 0 || removeIndex !in 0 until ownQueuedCount) return null
        return (0 until ownQueuedCount).filter { it != removeIndex }
    }

    /** True when [session] allows removing the user's own queued message at [index]. */
    fun canRemoveQueuedAt(session: Session?, index: Int): Boolean {
        if (session == null || !session.canEditQueue) return false
        return index in 0 until session.ownQueued
    }

    /** True when [session] allows triggering "Send now" on queued messages. */
    fun canSendQueuedNow(session: Session?): Boolean =
        session != null && session.steersQueue && session.ownQueued > 0

    /** True when [row] is a committed assistant reply eligible for "Branch to new chat" (`POST …/fork`). */
    fun canForkRow(session: Session?, row: TranscriptRow.MessageRow): Boolean {
        if (session == null || !session.canFork || session.archived) return false
        if (row.isUser || row.optimisticStatus != null) return false
        val itemId = row.itemId?.takeIf(String::isNotBlank) ?: return false
        return Rewind.forkable(itemId)
    }

    /**
     * Evaluates Core's shared rewind & in-place edit eligibility contract for [row] inside [rawItems].
     * Returns `null` when [row] has no matching committed user [Item] in [rawItems].
     */
    fun evaluateRowRewindEdit(
        session: Session?,
        rawItems: List<Item>,
        row: TranscriptRow.MessageRow,
        localSending: Boolean = false,
        localQueued: Boolean = false,
    ): RewindEligibility? {
        if (session == null || !row.isUser || row.optimisticStatus != null) return null
        val itemId = row.itemId?.takeIf(String::isNotBlank) ?: return null
        val item = rawItems.firstOrNull { it.id == itemId } ?: return null
        val hasImages = row.imageCount > 0 || row.imageItemIds.isNotEmpty()
        val imageOnly = hasImages && row.text.isBlank()
        return Rewind.eligibility(
            session = session,
            item = item,
            localSending = localSending,
            switching = session.switching,
            hasImages = hasImages,
            imageOnly = imageOnly,
            assistant = session.assistant,
            localQueued = localQueued,
        )
    }

    /** Builds a protocol [RewindTarget] with optimistic-lock [expectedHistory] for [row] against [rawItems], or `null` when ineligible. */
    fun buildRewindTarget(
        rawItems: List<Item>,
        row: TranscriptRow.MessageRow,
        reason: RewindReason,
        expectedHistory: String? = null,
    ): RewindTarget? {
        val itemId = row.itemId?.takeIf(String::isNotBlank) ?: return null
        val allowImageOnly = reason == RewindReason.Rewind
        return Rewind.target(
            items = rawItems,
            messageId = itemId,
            expectedHistory = expectedHistory,
            reason = reason,
            allowImageOnly = allowImageOnly,
        )
    }

    /** True when [restore] is permitted for [session] (never `CodeAndConversation` on Assistant or disallowed nodes). */
    fun isRestoreAllowed(session: Session?, restore: RewindRestore): Boolean =
        restore == RewindRestore.Conversation || Rewind.restoresCode(session)

    /** True when any held/undelivered action is actionable on [row]. */
    fun hasActionableUndeliveredControls(row: HeldAgentMessage): Boolean =
        row.canRetry || row.isBackgroundBlocked || row.canDelete

    /** Classifies any [RewindFailure], [HubFailure], or unexpected exception into a redacted, structured error pair. */
    fun classifyFailure(error: Throwable): Pair<SpatialTranscriptMutationErrorKind, String?> {
        if (error is RewindFailure) {
            val kind = when (error.reason) {
                RewindFailure.Reason.HubUnsupported -> SpatialTranscriptMutationErrorKind.HubUnsupported
                RewindFailure.Reason.NeedsFullDevice -> SpatialTranscriptMutationErrorKind.NeedsFullDevice
                RewindFailure.Reason.Refused -> when (error.code?.lowercase()) {
                    "node_outdated" -> SpatialTranscriptMutationErrorKind.NodeOutdated
                    "rewind_mismatch" -> SpatialTranscriptMutationErrorKind.RewindMismatch
                    else -> SpatialTranscriptMutationErrorKind.Refused
                }
            }
            return kind to sanitizeDetail(error.hubMessage)
        }
        val hub = error as? HubFailure
        if (hub != null) {
            val code = hub.code?.lowercase().orEmpty()
            val kind = when {
                hub.status == 403 -> SpatialTranscriptMutationErrorKind.NeedsFullDevice
                hub.status in listOf(404, 405, 501) && code != "gone" -> SpatialTranscriptMutationErrorKind.HubUnsupported
                code == "nothing_queued" -> SpatialTranscriptMutationErrorKind.NothingQueued
                code == "node_outdated" -> SpatialTranscriptMutationErrorKind.NodeOutdated
                code == "rewind_mismatch" -> SpatialTranscriptMutationErrorKind.RewindMismatch
                hub.status == 409 || code == "send_now_unsupported" || code == "send_now_unrecognized" || code == "send_now_in_doubt" ->
                    SpatialTranscriptMutationErrorKind.Refused
                else -> SpatialTranscriptMutationErrorKind.Failed
            }
            val rawDetail = (hub.detail ?: hub.message).takeUnless { it.isBlank() || it.startsWith("HTTP ") }
            return kind to sanitizeDetail(rawDetail)
        }
        if (error is UnsupportedOperationException) {
            return SpatialTranscriptMutationErrorKind.HubUnsupported to null
        }
        return SpatialTranscriptMutationErrorKind.Failed to sanitizeDetail(error.message)
    }

    private fun sanitizeDetail(raw: String?): String? {
        val cleaned = raw?.let(SpatialTranscriptActionsModel::redactForClipboard)
            ?.replace('\r', ' ')
            ?.replace('\n', ' ')
            ?.trim()
            ?.takeIf(String::isNotEmpty)
            ?: return null
        return if (cleaned.length <= MAX_ERROR_DETAIL_CHARS) {
            cleaned
        } else {
            SpatialKnowledgeWriteModel.truncateSurrogateSafe(cleaned, MAX_ERROR_DETAIL_CHARS - 1)
                .removeSuffix("…")
                .trimEnd() + "…"
        }
    }
}
