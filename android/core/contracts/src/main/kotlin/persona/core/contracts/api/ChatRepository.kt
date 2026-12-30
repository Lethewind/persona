package persona.core.contracts.api

import persona.core.contracts.ConversationBranch
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.ModeChange
import persona.core.contracts.SessionKey
import persona.core.contracts.TailBranch
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.StateFlow

/** Classification of a `/items` page-load failure so the chat UI can show accurate localized recovery copy. */
enum class ItemsErrorKind {
    Timeout,
    Failed,
    Unavailable,
}

data class ChatSnapshot(
    val items: List<Item> = emptyList(),
    val loading: Boolean = true,
    val hasOlder: Boolean = false,
    val loadingOlder: Boolean = false,
    val error: String? = null,
    val ended: Boolean = false,
    val replaced: Boolean = false,
    val stopping: Boolean = false,
    val verified: Boolean = true,
    val lastSeenMessageId: String? = null,
    val turnDurationSeconds: Long? = null,
    val streamingItemIds: Set<String> = emptySet(),
    /** Current text for streaming items. Structural observation leaves their row's Item at the last structural event. */
    val liveText: Map<String, StateFlow<String>> = emptyMap(),
    /**
     * Maps stable UI display IDs (such as `realtime-delta:...`) to their settled canonical server transcript IDs.
     * UI rows stay keyed by display ID to avoid list flicker, while server-keyed lookups resolve through this map.
     */
    val canonicalItemIds: Map<String, String> = emptyMap(),
    val history: String? = null,
    val recordedTurnDurations: Map<String, Long> = emptyMap(),
    /** The oldest page boundary can survive in the cache before a fresh subscription verifies the latest items. */
    val olderBoundaryKnown: Boolean = verified,
    /** Detached read-only branches from pure rewinds with no replacement message yet (#18238). */
    val tailBranches: List<TailBranch> = emptyList(),
    /** Non-null when loading the latest `/items` page failed and the tail is still empty or unanchored. */
    val pageError: String? = null,
    /** Classification matching [pageError]; null when [pageError] is null. */
    val pageErrorKind: ItemsErrorKind? = null,
    /** True only after an authoritative (non-fallback) latest page or catch-up committed for the active session. */
    val anchored: Boolean = verified,
    /** True when the displayed items came from a degraded `fallback: true` page. */
    val partial: Boolean = false,
    /** True while an explicit or scheduled `/items` retry is in flight. */
    val retrying: Boolean = false,
    /** True while a bounded short-backoff auto-retry timer is armed for a retryable `/items` failure. */
    val autoRetryPending: Boolean = false,
    /** Incremented each time an authoritative (non-fallback) latest/reload page commits for this chat. */
    val pageEpoch: Long = 0L,
    /** True when live pushes or incremental catch-up items arrived after the last authoritative latest page. */
    val liveUpdatedAfterPage: Boolean = false,
    /** Source-authoritative timeline metadata returned by negotiated `timeline_meta=1` reads (#37328). */
    val timelineEntries: List<persona.core.contracts.generated.TimelineEntryMeta> = emptyList(),
    /** Exclusive transcript lower bound (`clear_floor_seq`) after a direction clear; null when no clear floor is active. */
    val clearFloorSeq: Int? = null,
    /** True once the user has explicitly entered before-clear paging mode (`include_before_clear=1`). */
    val showingBeforeClear: Boolean = false,
    /** Next `before_seq` cursor while paging above [clearFloorSeq] with `include_before_clear=1`; null when exhausted or inactive. */
    val beforeClearNextSeq: Int? = null,
)

/**
 * How latest and `before_seq` `/items` reads ask the hub to fold background activity:
 * - [Legacy]: old `fold_background=1` (when [enabled]) or unfolded (when false).
 * - [Timeline]: adopted `ui_placements_timeline_v2` read policy sending `timeline_meta=1` and typed
 *   [foldClasses] (an empty set means every class is outside: neither `fold_classes` nor `fold_background=1`).
 */
sealed interface BackgroundFoldRequest {
    data class Legacy(val enabled: Boolean) : BackgroundFoldRequest
    data class Timeline(val foldClasses: Set<persona.core.contracts.generated.TimelineEntryClass>) : BackgroundFoldRequest
}

interface ChatRepository {
    /** Complete current text in every snapshot, including each ordinary streaming delta. */
    fun observe(session: SessionKey): Flow<ChatSnapshot>

    suspend fun loadOlder(session: SessionKey)
    /**
     * Explicitly enter before-clear paging mode (`include_before_clear=1&before_seq=<clear_floor_seq + 1>`) to load
     * pre-clear transcript history above the active clear floor. Subsequent [loadOlder] calls preserve this mode until
     * a new clear boundary or history generation replaces the conversation.
     */
    suspend fun loadBeforeClearHistory(session: SessionKey) = Unit
    /**
     * Apply an accepted direction-clear boundary (`history` and `clearFloorSeq`) immediately before reloading,
     * discarding stale pre-clear items/cursors and resetting before-clear paging state.
     */
    suspend fun applyDirectionClear(session: SessionKey, history: String, clearFloorSeq: Int) {
        retryLatest(session)
    }
    /** Explicitly retries loading the latest `/items` page (cancelling any pending auto-retry backoff). */
    suspend fun retryLatest(session: SessionKey) = Unit
    /** Bounded full-page reread to confirm an apparently empty settled turn without flashing retry banners. */
    suspend fun confirmLatest(session: SessionKey) = Unit
    /** One read-only page of an earlier engine's transcript. Null only when the hub explicitly reports it gone. */
    suspend fun earlierEnginePage(session: SessionKey, beforeSeq: Int?): ItemsResponse? =
        throw UnsupportedOperationException("Earlier engine history unavailable")

    /** Read-only mode history, joined at presentation time rather than added to [ChatSnapshot.items]. */
    suspend fun modeChanges(session: SessionKey): List<ModeChange> = emptyList()
    suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int): List<Item>

    /**
     * One `from_seq..through_seq` page for lazily expanding a server-side `scope="background"` fold (#35466), requested
     * with `fold_work=1`. The returned [ItemsResponse.more] drives continuation; the caller keeps the expanded items
     * in session memory only. Defaults to unsupported for repositories without a range read.
     */
    suspend fun loadBackgroundFoldPage(session: SessionKey, fromSeq: Int, throughSeq: Int): ItemsResponse =
        throw UnsupportedOperationException("Background fold expansion unavailable")

    /**
     * Opt this session's latest / `before_seq` list reads into `fold_background=1` (default-folded main and
     * direction conversations, #35466). Best-effort hint: repositories without the switch ignore it. Suspend so
     * multi-hub wrappers can route to the owning stack's repository like [expandFold] / [loadRange].
     */
    suspend fun setBackgroundFoldRequest(session: SessionKey, enabled: Boolean) = Unit

    /**
     * Set this session's latest / `before_seq` background-fold read policy: either legacy `fold_background` or an
     * adopted timeline policy (`timeline_meta=1` + `fold_classes`, #37328). Never applies to `after_seq` or ranges.
     */
    suspend fun setBackgroundFoldPolicy(session: SessionKey, policy: BackgroundFoldRequest) {
        when (policy) {
            is BackgroundFoldRequest.Legacy -> setBackgroundFoldRequest(session, policy.enabled)
            is BackgroundFoldRequest.Timeline -> setBackgroundFoldRequest(session, false)
        }
    }

    /**
     * Items in `[fromSeq, throughSeq]` for search in chat, without opening the fold in the transcript
     * (`GET …/items?from_seq=&through_seq=`, the same pages [expandFold] reads). Empty where a repository
     * cannot read a range on its own.
     */
    suspend fun loadRange(session: SessionKey, fromSeq: Int, throughSeq: Int): List<Item> = emptyList()

    /** One authorized page of the history generation named by a compact handoff. */
    suspend fun handoffRangePage(session: SessionKey, fromSeq: Int, throughSeq: Int, history: String?): ItemsResponse =
        throw UnsupportedOperationException("Handoff source unavailable")

    /** Implementations fetch authenticated bytes; presentation owns decoding and caching. */
    suspend fun loadImage(session: SessionKey, itemId: String): ByteArray =
        throw UnsupportedOperationException("Image unavailable")

    /** The HTML page of a `visualization` item; kept for the session, so a page scrolled back to shows at once. */
    suspend fun loadVisualization(session: SessionKey, itemId: String): String =
        throw UnsupportedOperationException("Visualization unavailable")

    suspend fun fullText(session: SessionKey, itemId: String): String =
        throw UnsupportedOperationException("Full text unavailable")

    /** Lazy read-only fetch of a historical branch (`GET /api/v1/assistant/conversations/{mid}/{sid}/branches/{branch_id}`, #18238). */
    suspend fun branch(session: SessionKey, branchId: String): ConversationBranch =
        throw UnsupportedOperationException("History branch unavailable")

    /** Called only after foreground, visibility and verified-window gates pass. */
    suspend fun markSeen(session: SessionKey, itemId: String) = Unit
}

/** A repository with a separate structural projection and per-item live text holders. */
interface StructuralChatRepository {
    fun observeStructure(session: SessionKey): Flow<ChatSnapshot>
}

/**
 * Chat presentation's structural view. Repositories without the optional capability, including delegating wrappers
 * that override only [ChatRepository.observe], retain their complete-text behavior.
 */
fun ChatRepository.observeStructure(session: SessionKey): Flow<ChatSnapshot> =
    (this as? StructuralChatRepository)?.observeStructure(session) ?: observe(session)
