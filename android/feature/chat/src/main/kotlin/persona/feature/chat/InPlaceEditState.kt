package persona.feature.chat

import android.content.res.Resources
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.runtime.staticCompositionLocalOf
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import persona.core.contracts.ConversationBranch
import persona.core.contracts.FeedItem
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TailBranch
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.RewindFailure
import persona.core.contracts.api.RewindReason
import persona.core.contracts.api.RewindRestore
import persona.core.contracts.api.hubCodedFailure
import persona.core.designsystem.operationFeedback
import persona.core.domain.rewind.BranchNavigationTarget
import persona.core.domain.rewind.BranchView
import persona.core.domain.rewind.BranchViewState
import persona.core.domain.rewind.EditBlockReason
import persona.core.domain.rewind.Rewind
import persona.core.domain.rewind.RewindConfirmNotice
import persona.core.domain.rewind.RewindEligibility
import persona.core.domain.rewind.SelectedBranch

/** Lifecycle phase of an active in-place bubble edit (#18238). */
@Immutable
internal sealed interface InPlaceEditPhase {
    data class Editing(
        val error: String? = null,
        val branchChangedWarning: Boolean = false,
    ) : InPlaceEditPhase

    data object Updating : InPlaceEditPhase

    data class SendFailed(
        val clientMessageId: String,
        val editGroupId: String?,
        val reuseImagesFromItemId: String?,
        val clearDraft: String?,
        val error: String,
        val deliveredNone: Boolean,
    ) : InPlaceEditPhase
}

/** In-place bubble editing state for a single sent user message (#18238). */
@Immutable
internal data class InPlaceEditSession(
    val itemId: String,
    val originalText: String,
    val draftText: String,
    val hasImages: Boolean,
    val startedHistory: String?,
    val laterTurns: Int,
    val hasItemsAfter: Boolean,
    val assistant: Boolean,
    val phase: InPlaceEditPhase = InPlaceEditPhase.Editing(),
) {
    val isDirty: Boolean get() = draftText.trim() != originalText.trim() && draftText.isNotBlank()
}

private data class CompletedEditOverlay(
    val itemId: String,
    val text: String,
    val historyAtSend: String?,
)

/**
 * Owns the two-phase in-place message edit flow (#18238):
 * 1. Cancel restores the original bubble immediately with zero network calls.
 * 2. Submit runs `POST …/rewind` (`restore: "conversation"`, `reason: "edit"`) before `POST …/messages`.
 * 3. Rewind failure keeps the full edited text in the inline editor and never sends a message.
 * 4. Send failure after rewind succeeds keeps the failed bubble with the edited text and offers "Retry send"
 *    without ever retrying `rewind`.
 */
@Stable
internal class InPlaceEditController(
    private val scope: CoroutineScope,
    private val actions: () -> ChatActions?,
    private val currentSession: () -> Session?,
    private val currentItems: () -> List<Item>,
    private val currentHistory: () -> String?,
    private val refreshSessions: suspend () -> Unit,
    private val formatFailure: (Throwable) -> String,
    private val formatRewindFailure: (RewindFailure) -> String,
    private val formatSendFailure: (String) -> String,
    private val noTextError: () -> String,
    private val branchChangedError: () -> String,
    private val legacyClaudeDelayMillis: Long = LEGACY_CLAUDE_REWIND_SETTLE_MILLIS,
    private val newOpId: () -> String = { UUID.randomUUID().toString() },
) {
    var active by mutableStateOf<InPlaceEditSession?>(null)
        private set

    private var completedOverlay by mutableStateOf<CompletedEditOverlay?>(null)

    fun isEditing(itemId: String): Boolean = active?.itemId == itemId && active?.phase is InPlaceEditPhase.Editing
    fun isUpdating(itemId: String): Boolean = active?.itemId == itemId && active?.phase is InPlaceEditPhase.Updating
    fun isSendFailed(itemId: String): Boolean = active?.itemId == itemId && active?.phase is InPlaceEditPhase.SendFailed

    /** True when an active Updating/SendFailed overlay belongs to an item already truncated out of [visibleItems]. */
    fun hasDetachedOverlay(visibleItems: List<Item>): Boolean {
        val current = active ?: return false
        if (current.phase is InPlaceEditPhase.Editing) return false
        return visibleItems.none { it.id == current.itemId }
    }

    /** Opens the inline bubble editor on [target], leaving any unsent bottom-composer draft untouched. */
    fun begin(target: MessageTarget, hasImages: Boolean, assistant: Boolean = currentSession()?.assistant == true) {
        if (active?.phase is InPlaceEditPhase.Updating) return
        val items = currentItems()
        completedOverlay = null
        active = InPlaceEditSession(
            itemId = target.id,
            originalText = target.editText,
            draftText = target.editText,
            hasImages = hasImages || target.hasImages,
            startedHistory = currentHistory(),
            laterTurns = Rewind.laterTurnsAfter(items, target.id),
            hasItemsAfter = Rewind.hasItemsAfter(items, target.id),
            assistant = assistant,
        )
    }

    fun updateDraft(text: String) {
        val current = active ?: return
        val editing = current.phase as? InPlaceEditPhase.Editing ?: return
        active = current.copy(
            draftText = text,
            phase = editing.copy(error = null),
        )
    }

    /** Restores the original bubble immediately with zero network requests. */
    fun cancel() {
        if (active?.phase is InPlaceEditPhase.Updating) return
        active = null
    }

    fun dismissSendFailure() {
        if (active?.phase is InPlaceEditPhase.SendFailed) active = null
    }

    /** Tracks transcript/history updates so branch drift warns before submit and completed optimistic state clears cleanly. */
    fun onTranscriptChanged(history: String?, items: List<Item>) {
        val overlay = completedOverlay
        if (overlay != null) {
            val historyMoved = overlay.historyAtSend != null && history != null && history != overlay.historyAtSend
            val itemGone = items.none { it.id == overlay.itemId }
            val textMatched = items.any { !it.withdrawn && it.role == "user" && it.text?.trim() == overlay.text.trim() && it.id != overlay.itemId }
            if (historyMoved || itemGone || textMatched) {
                completedOverlay = null
            }
        }
        val current = active ?: return
        val editing = current.phase as? InPlaceEditPhase.Editing ?: return
        if (current.startedHistory != null && history != null && history != current.startedHistory && !editing.branchChangedWarning) {
            active = current.copy(
                phase = editing.copy(
                    error = branchChangedError(),
                    branchChangedWarning = true,
                ),
            )
        }
    }

    /**
     * Optimistically collapses superseded turns while Phase 1/2 are in flight (or briefly after send succeeds before the
     * hub pushes the rewritten transcript) so feedback is immediate (Super Rule 5).
     */
    fun projectActiveItems(items: List<Item>): List<Item> {
        val current = active
        if (current != null && current.phase !is InPlaceEditPhase.Editing) {
            val idx = items.indexOfFirst { it.id == current.itemId }
            if (idx >= 0) return items.subList(0, idx + 1)
            return items
        }
        val overlay = completedOverlay ?: return items
        val idx = items.indexOfFirst { it.id == overlay.itemId }
        if (idx < 0) return items
        val updated = items[idx].copy(text = overlay.text)
        return items.subList(0, idx) + updated
    }

    fun submit(confirmAfterBranchChange: Boolean = false) {
        val current = active ?: return
        val editing = current.phase as? InPlaceEditPhase.Editing ?: return
        if (!current.isDirty) return
        val latestHistory = currentHistory()
        val drifted = current.startedHistory != null && latestHistory != null && latestHistory != current.startedHistory
        if ((drifted || editing.branchChangedWarning) && !confirmAfterBranchChange) {
            active = current.copy(
                phase = InPlaceEditPhase.Editing(
                    error = branchChangedError(),
                    branchChangedWarning = true,
                ),
            )
            return
        }
        val actionsService = actions() ?: return
        val session = currentSession() ?: return
        val items = currentItems()
        val target = Rewind.target(
            items = items,
            messageId = current.itemId,
            expectedHistory = latestHistory,
            reason = RewindReason.Edit,
        )
        if (target == null) {
            active = current.copy(phase = InPlaceEditPhase.Editing(error = noTextError()))
            return
        }
        val updatingSession = current.copy(
            startedHistory = latestHistory,
            phase = InPlaceEditPhase.Updating,
        )
        active = updatingSession
        scope.launch {
            val rewindResult = try {
                actionsService.rewind(session, target, RewindRestore.Conversation)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (failure: RewindFailure) {
                active = updatingSession.copy(
                    phase = InPlaceEditPhase.Editing(
                        error = formatRewindFailure(failure),
                        branchChangedWarning = failure.code == "rewind_mismatch",
                    ),
                )
                return@launch
            } catch (error: Exception) {
                active = updatingSession.copy(
                    phase = InPlaceEditPhase.Editing(error = formatFailure(error)),
                )
                return@launch
            }

            // Legacy terminal Claude (without explicit capabilities.rewind) needs a brief settle window and clear_draft
            // fallback when the node could not clear Claude's own input box.
            val legacyTerminalClaude = !updatingSession.assistant && session.capabilities?.rewind != true
            val clearDraft = if (legacyTerminalClaude && !rewindResult.inputCleared) target.prompt else null
            if (legacyTerminalClaude && legacyClaudeDelayMillis > 0L) {
                delay(legacyClaudeDelayMillis)
            }

            val opId = newOpId()
            val reuseImagesId = updatingSession.itemId.takeIf { updatingSession.hasImages }
            val editGroupId = rewindResult.branchGroupId
            runSendPhase(
                actionsService = actionsService,
                session = session,
                edit = updatingSession,
                opId = opId,
                editGroupId = editGroupId,
                reuseImagesFromItemId = reuseImagesId,
                clearDraft = clearDraft,
            )
        }
    }

    /** Retries ONLY Phase 2 (`POST …/messages`) after a send failure — never retries `rewind`. */
    fun retrySend() {
        val current = active ?: return
        val failed = current.phase as? InPlaceEditPhase.SendFailed ?: return
        val actionsService = actions() ?: return
        val session = currentSession() ?: return
        val opId = if (failed.deliveredNone) newOpId() else failed.clientMessageId
        val updating = current.copy(phase = InPlaceEditPhase.Updating)
        active = updating
        scope.launch {
            runSendPhase(
                actionsService = actionsService,
                session = session,
                edit = updating,
                opId = opId,
                editGroupId = failed.editGroupId,
                reuseImagesFromItemId = failed.reuseImagesFromItemId,
                clearDraft = failed.clearDraft,
            )
        }
    }

    private suspend fun runSendPhase(
        actionsService: ChatActions,
        session: Session,
        edit: InPlaceEditSession,
        opId: String,
        editGroupId: String?,
        reuseImagesFromItemId: String?,
        clearDraft: String?,
    ) {
        try {
            actionsService.sendEditedMessage(
                session = session,
                text = edit.draftText,
                clientMessageId = opId,
                editGroupId = editGroupId,
                reuseImagesFromItemId = reuseImagesFromItemId,
                clearDraft = clearDraft,
            )
            completedOverlay = CompletedEditOverlay(
                itemId = edit.itemId,
                text = edit.draftText,
                historyAtSend = currentHistory(),
            )
            active = null
            try { refreshSessions() } catch (cancelled: CancellationException) { throw cancelled } catch (_: Exception) { }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            val coded = hubCodedFailure(error)
            val deliveredNone = coded?.delivered == "none" ||
                (coded?.status in setOf(400, 401, 403, 404, 409, 422) && coded?.delivered != "unknown")
            active = edit.copy(
                phase = InPlaceEditPhase.SendFailed(
                    clientMessageId = opId,
                    editGroupId = editGroupId,
                    reuseImagesFromItemId = reuseImagesFromItemId,
                    clearDraft = clearDraft,
                    error = formatSendFailure(formatFailure(error)),
                    deliveredNone = deliveredNone,
                ),
            )
        }
    }

    companion object {
        const val LEGACY_CLAUDE_REWIND_SETTLE_MILLIS = 1_500L
    }
}

/** Owns lazy on-demand historical branch loading and read-only branch selection (#18238). */
@Stable
internal class BranchHistoryController(
    private val scope: CoroutineScope,
    private val loadBranch: suspend (branchId: String) -> ConversationBranch,
    private val formatFailure: (Throwable) -> String,
    private val currentActiveItems: () -> List<Item> = { emptyList() },
) {
    var selected by mutableStateOf<SelectedBranch?>(null)
        private set

    var payloads by mutableStateOf<Map<String, ConversationBranch>>(emptyMap())
        private set

    var loadingBranchId by mutableStateOf<String?>(null)
        private set

    var error by mutableStateOf<String?>(null)
        private set

    private var failedTarget: SelectedBranch? = null

    fun resolve(
        activeItems: List<Item>,
        activeFeed: List<FeedItem>,
        tailBranches: List<TailBranch>,
    ): BranchViewState = BranchView.resolve(
        activeItems = activeItems,
        activeFeed = activeFeed,
        tailBranches = tailBranches,
        branchPayloads = payloads,
        selectedBranch = selected,
    )

    fun step(groupId: String, currentIndex: Int, delta: Int) {
        step(currentActiveItems(), groupId, currentIndex, delta)
    }

    fun step(activeItems: List<Item>, groupId: String, currentIndex: Int, delta: Int) {
        val group = BranchView.groupFor(activeItems, groupId) ?: return
        when (val target = BranchView.targetForStep(group, currentIndex, delta)) {
            null -> Unit
            BranchNavigationTarget.Current -> returnToCurrent()
            is BranchNavigationTarget.History -> openBranch(SelectedBranch(target.groupId, target.branchId))
        }
    }

    fun openFirstTailBranch(tailBranches: List<TailBranch>) {
        tailBranches.firstOrNull()?.let(::openTailBranch)
    }

    fun openTailBranch(tailBranch: TailBranch) {
        openBranch(SelectedBranch(groupId = tailBranch.groupId, branchId = tailBranch.branchId))
    }

    fun openBranch(target: SelectedBranch) {
        if (target.branchId in payloads) {
            selected = target
            loadingBranchId = null
            error = null
            failedTarget = null
            return
        }
        loadingBranchId = target.branchId
        error = null
        failedTarget = target
        scope.launch {
            try {
                val loaded = loadBranch(target.branchId)
                payloads = payloads + (target.branchId to loaded)
                if (loadingBranchId == target.branchId) {
                    selected = target
                    loadingBranchId = null
                    error = null
                    failedTarget = null
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (failure: Exception) {
                if (loadingBranchId == target.branchId) {
                    loadingBranchId = null
                    error = formatFailure(failure)
                }
            }
        }
    }

    fun retryLoad() {
        failedTarget?.let(::openBranch)
    }

    fun returnToCurrent() {
        selected = null
        loadingBranchId = null
        error = null
        failedTarget = null
    }
}

internal val LocalInPlaceEdit = staticCompositionLocalOf<InPlaceEditController?> { null }
internal val LocalBranchHistory = staticCompositionLocalOf<BranchHistoryController?> { null }
internal val LocalBranchView = compositionLocalOf<BranchViewState?> { null }

/** Resolved localized label for a transient rewind/edit block reason. */
internal fun editBlockLabel(reason: EditBlockReason, res: Resources): String = res.getString(
    when (reason) {
        EditBlockReason.Offline -> R.string.chat_rewind_block_offline
        EditBlockReason.Switching -> R.string.chat_rewind_block_switching
        EditBlockReason.NeedsYou -> R.string.chat_rewind_block_needs_you
        EditBlockReason.Working -> R.string.chat_rewind_block_working
        EditBlockReason.Queued -> R.string.chat_rewind_block_queued
        EditBlockReason.Unsupported,
        EditBlockReason.BeforeCompact,
        EditBlockReason.RetiredSegment,
        EditBlockReason.Guest,
        EditBlockReason.Archived,
        EditBlockReason.ReadOnly,
        EditBlockReason.NonUserItem,
        EditBlockReason.ImageOnly,
        EditBlockReason.ImagesUnsupported,
        -> R.string.chat_rewind_block_unsupported
    },
)

/** Localized error explanation for a [RewindFailure]. */
internal fun rewindFailureMessage(failure: RewindFailure, res: Resources): String = when (failure.reason) {
    RewindFailure.Reason.HubUnsupported -> res.getString(R.string.chat_rewind_hub_unsupported)
    RewindFailure.Reason.NeedsFullDevice -> res.getString(R.string.chat_rewind_needs_full_device)
    RewindFailure.Reason.Refused -> res.getString(
        R.string.chat_rewind_failed,
        failure.hubMessage ?: operationFeedback(failure.cause ?: failure).text.resolve(res),
    )
}

/** Bundle of task feeds, in-place edit, and branch history state wired into ChatPage without growing its budget. */
@Stable
internal class ChatPageRewindEdit(
    val inPlaceEdit: InPlaceEditController,
    val branchHistory: BranchHistoryController,
    val branchView: BranchViewState,
    val displayedSnapshot: persona.core.contracts.api.ChatSnapshot,
    val displayedFeed: List<FeedItem>,
    val taskPlans: Map<String, persona.core.contracts.TaskPlan>,
    val taskCards: Map<String, List<persona.core.contracts.AssistantTaskCard>>,
    val eligibilityOf: (MessageTarget) -> RewindEligibility?,
    val onEditTarget: (MessageTarget) -> Unit,
)

@Composable
internal fun rememberChatPageFeedAndBranches(
    key: SessionKey,
    tasks: persona.core.domain.tasks.TasksStore?,
    repository: ChatRepository,
    actionsService: ChatActions?,
    session: Session?,
    snapshot: persona.core.contracts.api.ChatSnapshot,
    readOnly: Boolean,
    localSending: Boolean,
    localQueued: Boolean,
    assistant: Boolean,
    composer: ChatComposerState,
    res: Resources,
    scope: CoroutineScope,
    refreshSessions: suspend () -> Unit,
): ChatPageRewindEdit {
    val taskFeeds = rememberChatPageTaskFeeds(tasks, key)
    return rememberChatPageRewindEdit(
        key = key,
        repository = repository,
        actionsService = actionsService,
        session = session,
        snapshot = snapshot,
        activeFeed = taskFeeds.feed,
        taskPlans = taskFeeds.plans,
        taskCards = taskFeeds.cards,
        readOnly = readOnly,
        localSending = localSending,
        localQueued = localQueued,
        assistant = assistant,
        composer = composer,
        res = res,
        scope = scope,
        refreshSessions = refreshSessions,
    )
}

@Composable
internal fun rememberChatPageRewindEdit(
    key: SessionKey,
    repository: ChatRepository,
    actionsService: ChatActions?,
    session: Session?,
    snapshot: persona.core.contracts.api.ChatSnapshot,
    activeFeed: List<FeedItem>,
    taskPlans: Map<String, persona.core.contracts.TaskPlan> = emptyMap(),
    taskCards: Map<String, List<persona.core.contracts.AssistantTaskCard>> = emptyMap(),
    readOnly: Boolean,
    localSending: Boolean,
    localQueued: Boolean,
    assistant: Boolean,
    composer: ChatComposerState,
    res: Resources,
    scope: CoroutineScope,
    refreshSessions: suspend () -> Unit,
): ChatPageRewindEdit {
    val currentActions by rememberUpdatedState(actionsService)
    val currentSession by rememberUpdatedState(session)
    val currentSnapshot by rememberUpdatedState(snapshot)
    val inPlaceEdit = remember(key, scope) {
        InPlaceEditController(
            scope = scope,
            actions = { currentActions },
            currentSession = { currentSession },
            currentItems = { currentSnapshot.items },
            currentHistory = { currentSnapshot.history },
            refreshSessions = refreshSessions,
            formatFailure = { operationFeedback(it).text.resolve(res) },
            formatRewindFailure = { rewindFailureMessage(it, res) },
            formatSendFailure = { detail -> res.getString(R.string.chat_edit_send_failed, detail) },
            noTextError = { res.getString(R.string.chat_rewind_no_text) },
            branchChangedError = { res.getString(R.string.chat_edit_branch_changed) },
        )
    }
    val branchHistory = remember(key, repository, scope) {
        BranchHistoryController(
            scope = scope,
            loadBranch = { branchId -> repository.branch(key, branchId) },
            formatFailure = { detail -> res.getString(R.string.chat_branch_load_failed, operationFeedback(detail).text.resolve(res)) },
            currentActiveItems = { currentSnapshot.items },
        )
    }
    LaunchedEffect(snapshot.history, snapshot.items) {
        inPlaceEdit.onTranscriptChanged(snapshot.history, snapshot.items)
    }
    val optimisticItems = remember(snapshot.items, inPlaceEdit.active, inPlaceEdit.active?.phase) {
        inPlaceEdit.projectActiveItems(snapshot.items)
    }
    val branchView = remember(
        optimisticItems,
        activeFeed,
        snapshot.tailBranches,
        branchHistory.payloads,
        branchHistory.selected,
    ) {
        branchHistory.resolve(optimisticItems, activeFeed, snapshot.tailBranches)
    }
    val displayedSnapshot = remember(snapshot, branchView) {
        if (!branchView.viewingHistory && branchView.visibleItems === snapshot.items) snapshot
        else snapshot.copy(
            items = branchView.visibleItems,
            liveText = if (branchView.viewingHistory) emptyMap() else snapshot.liveText,
            streamingItemIds = if (branchView.viewingHistory) emptySet() else snapshot.streamingItemIds,
            canonicalItemIds = if (branchView.viewingHistory) emptyMap() else snapshot.canonicalItemIds,
            hasOlder = if (branchView.viewingHistory) false else snapshot.hasOlder,
            clearFloorSeq = if (branchView.viewingHistory) null else snapshot.clearFloorSeq,
            showingBeforeClear = if (branchView.viewingHistory) false else snapshot.showingBeforeClear,
            beforeClearNextSeq = if (branchView.viewingHistory) null else snapshot.beforeClearNextSeq,
        )
    }
    val eligibilityOf: (MessageTarget) -> RewindEligibility? = remember(
        session,
        snapshot.items,
        readOnly,
        localSending,
        localQueued,
        assistant,
        branchView.viewingHistory,
        actionsService != null,
    ) {
        { target ->
            if (!target.user || target.pending != null) null
            else if (branchView.viewingHistory) {
                RewindEligibility(
                    showEditAction = false,
                    actionLabel = persona.core.domain.rewind.EditActionLabel.None,
                    canEditInPlace = false,
                    canRewind = false,
                    canRewindCode = false,
                    blockReason = EditBlockReason.ReadOnly,
                )
            } else {
                val item = target.starItem ?: snapshot.items.firstOrNull { it.id == target.id }
                    ?: Item(id = target.id, role = "user", kind = if (target.imageOnly) "image" else "text", text = target.text)
                val base = Rewind.eligibility(
                    session = session,
                    item = item,
                    readOnly = readOnly,
                    localSending = localSending,
                    localQueued = localQueued,
                    assistant = assistant,
                    hasImages = target.hasImages,
                    imageOnly = target.imageOnly,
                )
                if (actionsService == null && base.canEditInPlace) {
                    base.copy(
                        actionLabel = persona.core.domain.rewind.EditActionLabel.EditAsNew,
                        canEditInPlace = false,
                        canRewind = false,
                        canRewindCode = false,
                        blockReason = EditBlockReason.Unsupported,
                        confirmNotice = null,
                    )
                } else base
            }
        }
    }
    val onEditTarget: (MessageTarget) -> Unit = remember(eligibilityOf, inPlaceEdit, composer) {
        { target ->
            val eligibility = eligibilityOf(target)
            when {
                eligibility == null -> composer.edit(target.editText)
                eligibility.canEditInPlace -> inPlaceEdit.begin(
                    target, hasImages = target.hasImages, assistant = eligibility.confirmNotice == RewindConfirmNotice.AssistantBaseline,
                )
                eligibility.isEditAsNew -> composer.edit(target.editText)
                else -> Unit
            }
        }
    }
    return remember(
        inPlaceEdit,
        branchHistory,
        branchView,
        displayedSnapshot,
        taskPlans,
        taskCards,
        eligibilityOf,
        onEditTarget,
    ) {
        ChatPageRewindEdit(
            inPlaceEdit = inPlaceEdit,
            branchHistory = branchHistory,
            branchView = branchView,
            displayedSnapshot = displayedSnapshot,
            displayedFeed = branchView.visibleFeed,
            taskPlans = taskPlans,
            taskCards = taskCards,
            eligibilityOf = eligibilityOf,
            onEditTarget = onEditTarget,
        )
    }
}

@Composable
internal fun ProvideChatRewindEdit(
    rewindEdit: ChatPageRewindEdit,
    content: @Composable () -> Unit,
) {
    androidx.compose.runtime.CompositionLocalProvider(
        LocalInPlaceEdit provides rewindEdit.inPlaceEdit,
        LocalBranchHistory provides rewindEdit.branchHistory,
        LocalBranchView provides rewindEdit.branchView,
        content = content,
    )
}
