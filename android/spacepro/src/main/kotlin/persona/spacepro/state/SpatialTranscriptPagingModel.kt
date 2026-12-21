package persona.spacepro.state

import java.util.Locale
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.ItemsResponse
import persona.core.contracts.SessionKey
import persona.core.domain.ShareRedact

internal data class SpatialTailLoadMergeResult(
    val items: List<Item>,
    val loadState: SessionItemsLoadState,
    val historyEpochChanged: Boolean,
)

internal sealed interface SpatialOlderPageMergeResult {
    data class Applied(
        val items: List<Item>,
        val loadState: SessionItemsLoadState,
    ) : SpatialOlderPageMergeResult

    data object EpochChanged : SpatialOlderPageMergeResult
}

/**
 * Pure JVM-testable state transitions for Wave 37 older transcript history paging (`beforeSeq`),
 * `fullItem` truncation expansion, list-index header offset math, error redaction, and unread tail tracking.
 */
object SpatialTranscriptPagingModel {
    private val BEARER_TOKEN_REGEX = Regex("""(?i)\bBearer\s+\S+""")

    /** Maps a zero-based timeline item index into `LazyColumn` coordinates accounting for the optional older-history header. */
    fun listIndexForTimelineRow(timelineIndex: Int, hasOlderHeader: Boolean): Int {
        val safeRow = timelineIndex.coerceAtLeast(0)
        return if (hasOlderHeader) safeRow + 1 else safeRow
    }

    /** Computes the last valid `LazyColumn` index for [timelineSize] timeline items plus optional older-history header. */
    fun lastListIndex(timelineSize: Int, hasOlderHeader: Boolean): Int {
        val headerOffset = if (hasOlderHeader) 1 else 0
        return (headerOffset + timelineSize - 1).coerceAtLeast(0)
    }

    /**
     * Merges a tail `/items` response into existing items and [SessionItemsLoadState] while preserving
     * contiguous older-history progress (`oldestSeq`/`hasOlder`) across reconnects, clearing stale
     * `olderError` on authoritative merges, and resetting cleanly when the server's `history` epoch changes.
     */
    internal fun mergeTailLoadState(
        prev: SessionItemsLoadState?,
        existingItems: List<Item>,
        response: ItemsResponse,
        fallbackRetryArmed: Boolean,
    ): SpatialTailLoadMergeResult {
        val prevHistory = prev?.historyToken?.takeIf(String::isNotBlank)
        val respHistory = response.history?.takeIf(String::isNotBlank)
        val epochChanged = !response.fallback && prevHistory != null && respHistory != null && prevHistory != respHistory

        if (epochChanged) {
            val freshItems = SpatialParityCodecs.mergeSessionItems(emptyList(), response.items)
            val freshOldest = response.fromSeq ?: freshItems.minOfOrNull { it.seq }
            val hasOlder = response.hasMore && (freshOldest == null || freshOldest > 0)
            return SpatialTailLoadMergeResult(
                items = freshItems,
                loadState = SessionItemsLoadState(
                    anchored = true,
                    partial = false,
                    errorKind = null,
                    errorMessage = null,
                    retrying = false,
                    autoRetryPending = false,
                    hasOlder = hasOlder,
                    oldestSeq = freshOldest,
                    historyToken = respHistory,
                ),
                historyEpochChanged = true,
            )
        }

        val mergedItems = SpatialParityCodecs.mergeSessionItems(existingItems, response.items)
        val responseOldest = response.fromSeq ?: response.items.minOfOrNull { it.seq }
        val prevOldest = prev?.oldestSeq
        val nextOldest = listOfNotNull(prevOldest, responseOldest).minOrNull()
            ?: mergedItems.firstOrNull()?.seq
        val alreadyPagedFurtherBack = prevOldest != null && responseOldest != null && prevOldest < responseOldest
        val nextHasOlder = when {
            response.fallback -> prev?.hasOlder == true
            alreadyPagedFurtherBack -> prev.hasOlder
            else -> response.hasMore && (nextOldest == null || nextOldest > 0)
        }
        val cleanedExpandErrors = cleanResolvedExpandErrors(prev?.itemExpandErrorsById.orEmpty(), mergedItems)
        val base = prev ?: SessionItemsLoadState()
        val nextLoad = if (response.fallback) {
            base.copy(
                partial = true,
                retrying = false,
                autoRetryPending = fallbackRetryArmed,
                oldestSeq = nextOldest,
                itemExpandErrorsById = cleanedExpandErrors,
            )
        } else {
            base.copy(
                anchored = true,
                partial = false,
                errorKind = null,
                errorMessage = null,
                retrying = false,
                autoRetryPending = false,
                hasOlder = nextHasOlder,
                oldestSeq = nextOldest,
                historyToken = respHistory ?: prevHistory,
                olderError = null,
                itemExpandErrorsById = cleanedExpandErrors,
            )
        }
        return SpatialTailLoadMergeResult(
            items = mergedItems,
            loadState = nextLoad,
            historyEpochChanged = false,
        )
    }

    /**
     * Merges a `beforeSeq` older-history page into [existingItems] and [prev].
     * Rejects mismatched history epochs cleanly and guards against zero-progress `hasMore = true` loops.
     */
    internal fun mergeOlderPageState(
        prev: SessionItemsLoadState,
        existingItems: List<Item>,
        response: ItemsResponse,
        expectedHistory: String?,
    ): SpatialOlderPageMergeResult {
        val expHist = expectedHistory?.takeIf(String::isNotBlank)
        val respHist = response.history?.takeIf(String::isNotBlank)
        if (expHist != null && respHist != null && expHist != respHist) {
            return SpatialOlderPageMergeResult.EpochChanged
        }
        val mergedItems = SpatialParityCodecs.mergeSessionItems(existingItems, response.items)
        val prevOldest = prev.oldestSeq ?: existingItems.minOfOrNull { it.seq }
        val responseOldest = response.fromSeq ?: response.items.minOfOrNull { it.seq }
        val nextOldest = listOfNotNull(prevOldest, responseOldest).minOrNull()
        val existingIds = existingItems.mapTo(HashSet(existingItems.size)) { it.id }
        val addedAny = response.items.any { it.id !in existingIds }
        val advancedCursor = prevOldest != null && nextOldest != null && nextOldest < prevOldest
        val madeProgress = addedAny || advancedCursor
        val nextHasOlder = response.hasMore && madeProgress && (nextOldest == null || nextOldest > 0)
        val cleanedExpandErrors = cleanResolvedExpandErrors(prev.itemExpandErrorsById, mergedItems)
        return SpatialOlderPageMergeResult.Applied(
            items = mergedItems,
            loadState = prev.copy(
                hasOlder = nextHasOlder,
                oldestSeq = nextOldest,
                historyToken = respHist ?: prev.historyToken,
                loadingOlder = false,
                olderError = null,
                itemExpandErrorsById = cleanedExpandErrors,
            ),
        )
    }

    /**
     * Updates items and [SessionItemsLoadState] when an authoritative WebSocket
     * `ItemsEvent(backlog = true, fallback = false)` arrives:
     * - Detects `history` epoch resets cleanly.
     * - Seeds `hasOlder`, `oldestSeq`, and `historyToken` when the session was anchored purely by backlog.
     * - Preserves existing older-history progress and clears any stale `olderError`.
     */
    internal fun applyLiveBacklogLoadState(
        prev: SessionItemsLoadState?,
        existingItems: List<Item>,
        event: ItemsEvent,
    ): SpatialTailLoadMergeResult {
        val prevHistory = prev?.historyToken?.takeIf(String::isNotBlank)
        val eventHistory = event.history?.takeIf(String::isNotBlank)
        val epochChanged = prevHistory != null && eventHistory != null && prevHistory != eventHistory

        if (epochChanged) {
            val freshItems = SpatialParityCodecs.mergeSessionItems(emptyList(), event.items)
            val freshOldest = event.fromSeq ?: freshItems.minOfOrNull { it.seq }
            val hasOlder = when {
                event.hasMore != null -> event.hasMore == true && (freshOldest == null || freshOldest > 0)
                else -> freshOldest != null && freshOldest > 1
            }
            return SpatialTailLoadMergeResult(
                items = freshItems,
                loadState = SessionItemsLoadState(
                    anchored = true,
                    partial = false,
                    errorKind = null,
                    errorMessage = null,
                    retrying = false,
                    autoRetryPending = false,
                    hasOlder = hasOlder,
                    oldestSeq = freshOldest,
                    historyToken = eventHistory,
                ),
                historyEpochChanged = true,
            )
        }

        val mergedItems = SpatialParityCodecs.mergeSessionItems(existingItems, event.items)
        val eventOldest = event.fromSeq ?: event.items.minOfOrNull { it.seq }
        val prevOldest = prev?.oldestSeq
        val nextOldest = listOfNotNull(prevOldest, eventOldest).minOrNull()
            ?: mergedItems.minOfOrNull { it.seq }
        val alreadyPagedFurtherBack = prevOldest != null && eventOldest != null && prevOldest < eventOldest
        val nextHasOlder = when {
            alreadyPagedFurtherBack -> prev.hasOlder
            event.hasMore != null -> event.hasMore == true && (nextOldest == null || nextOldest > 0)
            prev != null && prev.anchored -> prev.hasOlder
            else -> nextOldest != null && nextOldest > 1
        }
        val base = prev ?: SessionItemsLoadState()
        val cleanedExpandErrors = cleanResolvedExpandErrors(base.itemExpandErrorsById, mergedItems)
        return SpatialTailLoadMergeResult(
            items = mergedItems,
            loadState = base.copy(
                anchored = true,
                partial = false,
                errorKind = null,
                errorMessage = null,
                retrying = false,
                autoRetryPending = false,
                hasOlder = nextHasOlder,
                oldestSeq = nextOldest,
                historyToken = eventHistory ?: prevHistory,
                olderError = null,
                itemExpandErrorsById = cleanedExpandErrors,
            ),
            historyEpochChanged = false,
        )
    }

    /**
     * Validates a `ChatTransport.fullItem` response before clearing truncation metadata.
     * Returns `null` when the server returned a still-truncated payload with no additional text
     * (e.g., degraded fallback), preserving `fullSize` so the user retains an error & retry path.
     */
    internal fun resolveExpandedItem(existing: Item?, fetched: Item): Item? {
        if (fetched.fullSize == null) return fetched
        val fetchedLen = fetched.text.orEmpty().length
        val existingLen = existing?.text.orEmpty().length
        if (existing == null || fetchedLen > existingLen) {
            return fetched.copy(fullSize = null)
        }
        return null
    }

    internal fun fullItemUnavailableMessage(languageTag: String): String = when {
        languageTag.startsWith("zh", ignoreCase = true) -> "暂未能获取完整消息，请重试。"
        languageTag.startsWith("ja", ignoreCase = true) -> "全文を取得できませんでした。もう一度お試しください。"
        else -> "Full message is currently unavailable. Please retry."
    }

    private fun cleanResolvedExpandErrors(
        errors: Map<String, String>,
        mergedItems: List<Item>,
    ): Map<String, String> {
        if (errors.isEmpty()) return errors
        val expandedIds = mergedItems.asSequence()
            .filter { it.fullSize == null }
            .map { it.id }
            .toHashSet()
        return errors.filterKeys { it !in expandedIds }
    }

    /** Returns true when [row] represents a server-truncated transcript item expandable via `fullItem`. */
    fun isRowTruncated(row: TranscriptRow.MessageRow): Boolean =
        row.optimisticStatus == null &&
            !row.itemId.isNullOrBlank() &&
            row.fullSize != null &&
            row.fullSize > 0

    /** Compact human-readable byte size for truncated message expansion controls. */
    fun formatByteSize(bytes: Int): String {
        val safe = bytes.coerceAtLeast(0)
        return when {
            safe < 1024 -> "$safe B"
            safe < 10 * 1024 -> String.format(Locale.US, "%.1f KB", safe / 1024.0)
            safe < 1024 * 1024 -> "${(safe + 512) / 1024} KB"
            else -> String.format(Locale.US, "%.1f MB", safe / (1024.0 * 1024.0))
        }
    }

    fun redactError(err: Throwable, languageTag: String): String {
        val raw = SpatialErrorFormatting.formatUserFacingError(err, languageTag)
        val withoutBearer = BEARER_TOKEN_REGEX.replace(raw, "Bearer [redacted]")
        val redacted = ShareRedact.stripHubCredentialsInText(withoutBearer).trim()
        return SpatialKnowledgeWriteModel.truncateSurrogateSafe(redacted, 240)
    }
}

/**
 * Pure JVM-testable tracker for new incoming assistant/peer tail messages arriving while the reader
 * is scrolled away from the bottom of a conversation. Strictly ignores:
 * - older-history prepends at the top,
 * - in-place streaming updates on already-seen rows,
 * - the local user's own optimistic placeholders and committed user echoes.
 */
internal class SpatialUnreadTailTracker {
    private var trackedSession: SessionKey? = null
    private var lastSeenTailId: String? = null
    private val seenRowIds = HashSet<String>()
    private var emptyProjection: Boolean = false
    var unreadCount: Int = 0
        private set

    fun reset(sessionKey: SessionKey?, rows: List<TranscriptRow>) {
        trackedSession = sessionKey
        unreadCount = 0
        seenRowIds.clear()
        emptyProjection = rows.isEmpty()
        var lastCommittedId: String? = null
        for (row in rows) {
            val isOptimistic = row is TranscriptRow.MessageRow && row.optimisticStatus != null
            if (!isOptimistic) {
                seenRowIds += row.stableId
                lastCommittedId = row.stableId
            }
        }
        lastSeenTailId = lastCommittedId
    }

    fun onUpdate(
        sessionKey: SessionKey,
        rows: List<TranscriptRow>,
        isPinnedToBottom: Boolean,
    ): Int {
        if (trackedSession != sessionKey || rows.isEmpty()) {
            reset(sessionKey, rows)
            return 0
        }
        if (isPinnedToBottom) {
            reset(sessionKey, rows)
            return 0
        }
        // Transitioning from an empty initial projection (before first /items load arrived) into
        // the initial transcript population establishes the baseline anchor without counting the
        // loaded history as unread; sessions that already displayed optimistic rows still count
        // the first arriving assistant reply cleanly.
        if (emptyProjection) {
            reset(sessionKey, rows)
            return 0
        }
        val anchorIdx = lastSeenTailId?.let { anchor ->
            rows.indexOfLast { it.stableId == anchor }
        } ?: -1
        val tailStartIdx = when {
            anchorIdx >= 0 -> anchorIdx + 1
            else -> {
                val lastKnownIdx = rows.indexOfLast { it.stableId in seenRowIds }
                if (lastKnownIdx >= 0) {
                    lastSeenTailId = rows[lastKnownIdx].stableId
                    lastKnownIdx + 1
                } else {
                    0
                }
            }
        }
        // Record any older prepended committed rows before the anchor without counting them as unread.
        for (i in 0 until tailStartIdx.coerceAtMost(rows.size)) {
            val row = rows[i]
            if (row !is TranscriptRow.MessageRow || row.optimisticStatus == null) {
                seenRowIds += row.stableId
            }
        }
        var count = 0
        for (i in tailStartIdx until rows.size) {
            val row = rows[i]
            if (row is TranscriptRow.MessageRow && !row.isUser && row.optimisticStatus == null) {
                count++
            }
        }
        unreadCount = count
        return unreadCount
    }
}
