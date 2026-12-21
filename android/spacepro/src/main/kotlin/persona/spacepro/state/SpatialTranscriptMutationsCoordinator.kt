package persona.spacepro.state

import java.time.Instant
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.RewindReason
import persona.core.contracts.api.RewindRestore
import persona.core.domain.rewind.Rewind
import persona.core.hub.HttpChatActions
import persona.core.hub.OkHttpHubConnection
import persona.core.demo.DemoHub

/**
 * Serialized, hub-generation-fenced coordinator for Wave 39 transcript mutations backed by [ChatActions]:
 * - Queued messages: remove individual own queued items (`editQueue`) & `sendQueuedNow` (never retried)
 * - Undelivered / kept messages: `retryUndelivered`, `stopBackgroundAndSendUndelivered`, `deleteUndelivered`
 * - Branch to new chat: `fork` from eligible assistant replies + open forked session
 * - Rewind & in-place message edit: 2-step `rewind` and 2-phase `rewind(Edit)` -> `sendEditedMessage`
 *   with a safe send-only retry path (`retryPendingEditedSend`) that never re-invokes non-idempotent `rewind`.
 */
internal class SpatialTranscriptMutationsCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val onRefreshSessionsAndItems: (SessionKey, Long) -> Unit,
    private val onOpenForkedSession: (SessionKey, Long) -> Unit,
    private val demoSessionOverrides: MutableMap<SessionKey, Session> = HashMap(),
    private val demoSyntheticItems: MutableMap<SessionKey, MutableList<Item>> = HashMap(),
    private val demoBranchTitleFormatter: (String) -> String = { title -> "$title (branch)" },
    private val legacyClaudeRewindSettleMillis: Long = LEGACY_CLAUDE_REWIND_SETTLE_MILLIS,
    private val clientIdGenerator: () -> String = { UUID.randomUUID().toString() },
) {
    /** Optional test override for deterministic JVM unit tests without live HTTP. */
    @Volatile
    internal var chatActionsOverride: ChatActions? = null

    private val jobsBySession = HashMap<SessionKey, Job>()
    private val seqBySession = HashMap<SessionKey, Long>()
    private var feedbackCounter: Long = 0L

    fun clearLocked() {
        jobsBySession.values.forEach { it.cancel() }
        jobsBySession.clear()
        seqBySession.clear()
    }

    fun dismissFeedback(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val existing = state.value.transcriptMutationsBySession[sessionKey] ?: return
            state.update { cur ->
                val prev = cur.transcriptMutationsBySession[sessionKey] ?: return@update cur
                val next = prev.copy(feedbackKind = null, feedbackErrorKind = null, feedbackDetail = null)
                val updatedMap = if (!next.busy && !next.hasFeedback && next.pendingEditedSend == null) {
                    cur.transcriptMutationsBySession - sessionKey
                } else {
                    cur.transcriptMutationsBySession + (sessionKey to next)
                }
                cur.copy(transcriptMutationsBySession = updatedMap)
            }
            if (!existing.busy && existing.pendingEditedSend == null) {
                seqBySession.remove(sessionKey)
            }
        }
    }

    fun dismissPendingEditedSend(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            if (state.value.transcriptMutationsBySession[sessionKey] == null) return
            // Advance per-session sequence and cancel any in-flight retry so a late failure cannot
            // resurrect the dismissed banner or leave `busy` stranded.
            seqBySession[sessionKey] = (seqBySession[sessionKey] ?: 0L) + 1L
            jobsBySession.remove(sessionKey)?.cancel()
            state.update { cur ->
                val prev = cur.transcriptMutationsBySession[sessionKey] ?: return@update cur
                val next = prev.copy(
                    busy = false,
                    pendingEditedSend = null,
                    feedbackKind = if (prev.feedbackKind == SpatialTranscriptMutationNoticeKind.EditSendPendingRetry) null else prev.feedbackKind,
                )
                val updatedMap = if (!next.busy && !next.hasFeedback && next.pendingEditedSend == null) {
                    cur.transcriptMutationsBySession - sessionKey
                } else {
                    cur.transcriptMutationsBySession + (sessionKey to next)
                }
                cur.copy(transcriptMutationsBySession = updatedMap)
            }
        }
    }

    fun removeQueuedMessage(
        sessionKey: SessionKey,
        removeIndex: Int,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(sessionKey, expectedHubGen) { ctx ->
            val keep = SpatialTranscriptMutationsModel.keepIndicesRemoving(
                ownQueuedCount = ctx.session.queued?.let { q ->
                    q.size - (ctx.session.queuedRelayed ?: 0).coerceIn(0, q.size)
                } ?: 0,
                removeIndex = removeIndex,
            )
            if (keep == null || !SpatialTranscriptMutationsModel.canRemoveQueuedAt(ctx.session, removeIndex)) {
                finishError(ctx, SpatialTranscriptMutationErrorKind.Refused, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                var removed = false
                updateDemoSessionLocked(ctx) { s ->
                    val all = s.queued.orEmpty()
                    val ownCount = all.size - (s.queuedRelayed ?: 0).coerceIn(0, all.size)
                    val liveKeep = SpatialTranscriptMutationsModel.keepIndicesRemoving(ownCount, removeIndex)
                    if (liveKeep == null || !SpatialTranscriptMutationsModel.canRemoveQueuedAt(s, removeIndex)) {
                        s
                    } else {
                        removed = true
                        val remainingOwn = liveKeep.mapNotNull { all.getOrNull(it) }
                        val relayed = all.drop(ownCount)
                        val combined = (remainingOwn + relayed).ifEmpty { null }
                        s.copy(queued = combined)
                    }
                }
                if (removed) {
                    finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.QueueUpdated)
                } else {
                    finishError(ctx, SpatialTranscriptMutationErrorKind.Refused, null)
                }
                return@launchMutation
            }
            val api = ctx.chatActions ?: run {
                finishError(ctx, SpatialTranscriptMutationErrorKind.HubUnsupported, null)
                return@launchMutation
            }
            api.editQueue(ctx.session, keep)
            finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.QueueUpdated)
            onRefreshSessionsAndItems(sessionKey, ctx.hubGen)
        }
    }

    fun sendQueuedNow(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(sessionKey, expectedHubGen) { ctx ->
            if (!SpatialTranscriptMutationsModel.canSendQueuedNow(ctx.session)) {
                finishError(ctx, SpatialTranscriptMutationErrorKind.NothingQueued, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                val ownCount = ctx.session.queued?.let { q ->
                    q.size - (ctx.session.queuedRelayed ?: 0).coerceIn(0, q.size)
                } ?: 0
                val sentTexts = ctx.session.queued.orEmpty().take(ownCount)
                updateDemoSessionLocked(ctx) { s ->
                    val all = s.queued.orEmpty()
                    val relayed = all.drop(ownCount).ifEmpty { null }
                    s.copy(queued = relayed)
                }
                if (sentTexts.isNotEmpty()) {
                    appendDemoItemsLocked(ctx, sentTexts.map { text ->
                        Item(
                            id = "demo-q-${clientIdGenerator().take(8)}#0",
                            seq = nextDemoSeqLocked(sessionKey),
                            ts = Instant.now().toString(),
                            role = "user",
                            kind = "text",
                            text = text,
                        )
                    })
                }
                finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.QueueSentNow)
                return@launchMutation
            }
            val api = ctx.chatActions ?: run {
                finishError(ctx, SpatialTranscriptMutationErrorKind.HubUnsupported, null)
                return@launchMutation
            }
            api.sendQueuedNow(ctx.session)
            finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.QueueSentNow)
            onRefreshSessionsAndItems(sessionKey, ctx.hubGen)
        }
    }

    fun retryUndelivered(
        sessionKey: SessionKey,
        messageId: String,
        expectedHubGen: Long? = null,
    ) {
        if (messageId.isBlank()) return
        launchMutation(sessionKey, expectedHubGen) { ctx ->
            val target = ctx.session.undelivered.orEmpty().firstOrNull { it.id == messageId }
            if (target == null || !target.canRetry) {
                finishError(ctx, SpatialTranscriptMutationErrorKind.Refused, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                updateDemoSessionLocked(ctx) { s ->
                    s.copy(undelivered = s.undelivered.orEmpty().filterNot { it.id == messageId }.ifEmpty { null })
                }
                if (target.text.isNotBlank()) {
                    appendDemoItemsLocked(
                        ctx,
                        listOf(
                            Item(
                                id = "demo-retry-${clientIdGenerator().take(8)}#0",
                                seq = nextDemoSeqLocked(sessionKey),
                                ts = Instant.now().toString(),
                                role = "user",
                                kind = "text",
                                text = target.text,
                            ),
                        ),
                    )
                }
                finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.UndeliveredRetried)
                return@launchMutation
            }
            val api = ctx.chatActions ?: run {
                finishError(ctx, SpatialTranscriptMutationErrorKind.HubUnsupported, null)
                return@launchMutation
            }
            api.retryUndelivered(ctx.session, messageId)
            finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.UndeliveredRetried)
            onRefreshSessionsAndItems(sessionKey, ctx.hubGen)
        }
    }

    fun deleteUndelivered(
        sessionKey: SessionKey,
        messageId: String,
        expectedHubGen: Long? = null,
    ) {
        if (messageId.isBlank()) return
        launchMutation(sessionKey, expectedHubGen) { ctx ->
            val target = ctx.session.undelivered.orEmpty().firstOrNull { it.id == messageId }
            if (target == null || !target.canDelete) {
                finishError(ctx, SpatialTranscriptMutationErrorKind.Refused, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                updateDemoSessionLocked(ctx) { s ->
                    s.copy(undelivered = s.undelivered.orEmpty().filterNot { it.id == messageId }.ifEmpty { null })
                }
                finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.UndeliveredDeleted)
                return@launchMutation
            }
            val api = ctx.chatActions ?: run {
                finishError(ctx, SpatialTranscriptMutationErrorKind.HubUnsupported, null)
                return@launchMutation
            }
            api.deleteUndelivered(ctx.session, messageId)
            finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.UndeliveredDeleted)
            onRefreshSessionsAndItems(sessionKey, ctx.hubGen)
        }
    }

    fun stopBackgroundAndSendUndelivered(
        sessionKey: SessionKey,
        messageId: String,
        expectedHubGen: Long? = null,
    ) {
        if (messageId.isBlank()) return
        launchMutation(sessionKey, expectedHubGen) { ctx ->
            val target = ctx.session.undelivered.orEmpty().firstOrNull { it.id == messageId }
            if (target == null || !target.isBackgroundBlocked) {
                finishError(ctx, SpatialTranscriptMutationErrorKind.Refused, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                updateDemoSessionLocked(ctx) { s ->
                    s.copy(undelivered = s.undelivered.orEmpty().filterNot { it.id == messageId }.ifEmpty { null })
                }
                finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.UndeliveredStoppedAndSent)
                return@launchMutation
            }
            val api = ctx.chatActions ?: run {
                finishError(ctx, SpatialTranscriptMutationErrorKind.HubUnsupported, null)
                return@launchMutation
            }
            api.stopBackgroundAndSendUndelivered(ctx.session, messageId)
            finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.UndeliveredStoppedAndSent)
            onRefreshSessionsAndItems(sessionKey, ctx.hubGen)
        }
    }

    fun forkAtItem(
        sessionKey: SessionKey,
        itemId: String,
        expectedHubGen: Long? = null,
    ) {
        if (itemId.isBlank()) return
        launchMutation(sessionKey, expectedHubGen) { ctx ->
            val targetItem = ctx.rawItems.firstOrNull { it.id == itemId }
            if (targetItem == null || targetItem.role == "user") {
                finishError(ctx, SpatialTranscriptMutationErrorKind.Refused, null)
                return@launchMutation
            }
            if (!ctx.session.canFork || ctx.session.archived || !Rewind.forkable(itemId)) {
                finishError(ctx, SpatialTranscriptMutationErrorKind.HubUnsupported, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                val cutIdx = ctx.rawItems.indexOfFirst { it.id == itemId }
                if (cutIdx < 0) {
                    finishError(ctx, SpatialTranscriptMutationErrorKind.Refused, null)
                    return@launchMutation
                }
                val forkedId = "${ctx.session.sessionId}-branch-${clientIdGenerator().take(6)}"
                val forkedKey = SessionKey(ctx.session.machineId, forkedId)
                val copiedItems = ctx.rawItems.take(cutIdx + 1)
                val forkedSession = ctx.session.copy(
                    sessionId = forkedId,
                    title = demoBranchTitleFormatter(ctx.session.displayTitle),
                    queued = null,
                    undelivered = null,
                )
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != ctx.hubGen) return@launchMutation
                    demoSessionOverrides[forkedKey] = forkedSession
                    demoSyntheticItems[forkedKey] = copiedItems.toMutableList()
                    state.update { cur ->
                        cur.copy(
                            sessions = listOf(forkedSession) + cur.sessions.filterNot { it.key == forkedKey },
                            itemsBySession = cur.itemsBySession + (forkedKey to copiedItems),
                        )
                    }
                }
                finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.ForkedSession, detail = forkedSession.displayTitle)
                onOpenForkedSession(forkedKey, ctx.hubGen)
                return@launchMutation
            }
            val api = ctx.chatActions ?: run {
                finishError(ctx, SpatialTranscriptMutationErrorKind.HubUnsupported, null)
                return@launchMutation
            }
            val newSessionId = api.fork(ctx.session, itemId)
            val newKey = SessionKey(ctx.session.machineId, newSessionId)
            finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.ForkedSession)
            onRefreshSessionsAndItems(sessionKey, ctx.hubGen)
            onOpenForkedSession(newKey, ctx.hubGen)
        }
    }

    fun rewindToMessage(
        sessionKey: SessionKey,
        row: TranscriptRow.MessageRow,
        restore: RewindRestore,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(sessionKey, expectedHubGen) { ctx ->
            val eligibility = SpatialTranscriptMutationsModel.evaluateRowRewindEdit(
                session = ctx.session,
                rawItems = ctx.rawItems,
                row = row,
                localSending = ctx.hasLocalSending,
                localQueued = ctx.hasLocalQueued,
            )
            val target = SpatialTranscriptMutationsModel.buildRewindTarget(
                rawItems = ctx.rawItems,
                row = row,
                reason = RewindReason.Rewind,
                expectedHistory = ctx.expectedHistory,
            )
            if (eligibility == null || !eligibility.canRewind || target == null ||
                !SpatialTranscriptMutationsModel.isRestoreAllowed(ctx.session, restore)
            ) {
                finishError(ctx, SpatialTranscriptMutationErrorKind.Refused, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                val entryPrefix = (row.itemId ?: "").substringBefore('#')
                val cutIdx = ctx.rawItems.indexOfFirst { it.id == row.itemId || it.id.substringBefore('#') == entryPrefix }
                val kept = if (cutIdx >= 0) ctx.rawItems.take(cutIdx) else ctx.rawItems
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != ctx.hubGen) return@launchMutation
                    demoSyntheticItems[sessionKey] = kept.toMutableList()
                    state.update { cur ->
                        cur.copy(itemsBySession = cur.itemsBySession + (sessionKey to kept))
                    }
                }
                val kind = if (restore == RewindRestore.CodeAndConversation) {
                    SpatialTranscriptMutationNoticeKind.RewoundWithCode
                } else {
                    SpatialTranscriptMutationNoticeKind.Rewound
                }
                finishSuccess(ctx, kind)
                return@launchMutation
            }
            val api = ctx.chatActions ?: run {
                finishError(ctx, SpatialTranscriptMutationErrorKind.HubUnsupported, null)
                return@launchMutation
            }
            val result = api.rewind(ctx.session, target, restore)
            val kind = if (result.codeRestored) {
                SpatialTranscriptMutationNoticeKind.RewoundWithCode
            } else {
                SpatialTranscriptMutationNoticeKind.Rewound
            }
            finishSuccess(ctx, kind)
            onRefreshSessionsAndItems(sessionKey, ctx.hubGen)
        }
    }

    fun editMessageInPlace(
        sessionKey: SessionKey,
        row: TranscriptRow.MessageRow,
        newText: String,
        expectedHubGen: Long? = null,
    ) {
        val trimmed = newText.trim()
        if (trimmed.isEmpty()) return
        launchMutation(sessionKey, expectedHubGen, rejectIfPendingEdit = true) { ctx ->
            val eligibility = SpatialTranscriptMutationsModel.evaluateRowRewindEdit(
                session = ctx.session,
                rawItems = ctx.rawItems,
                row = row,
                localSending = ctx.hasLocalSending,
                localQueued = ctx.hasLocalQueued,
            )
            val target = SpatialTranscriptMutationsModel.buildRewindTarget(
                rawItems = ctx.rawItems,
                row = row,
                reason = RewindReason.Edit,
                expectedHistory = ctx.expectedHistory,
            )
            val targetItemId = row.itemId?.takeIf(String::isNotBlank)
            if (eligibility == null || !eligibility.canEditInPlace || target == null || targetItemId == null) {
                finishError(ctx, SpatialTranscriptMutationErrorKind.Refused, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                val entryPrefix = targetItemId.substringBefore('#')
                val cutIdx = ctx.rawItems.indexOfFirst { it.id == targetItemId || it.id.substringBefore('#') == entryPrefix }
                val prefix = if (cutIdx >= 0) ctx.rawItems.take(cutIdx) else ctx.rawItems
                val seqBase = (prefix.maxOfOrNull { it.seq } ?: 0) + 1
                val editedItem = Item(
                    id = "demo-edit-${clientIdGenerator().take(8)}#0",
                    seq = seqBase,
                    ts = Instant.now().toString(),
                    role = "user",
                    kind = "text",
                    text = trimmed,
                )
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != ctx.hubGen) return@launchMutation
                    val updatedItems = prefix + editedItem
                    demoSyntheticItems[sessionKey] = updatedItems.toMutableList()
                    state.update { cur ->
                        cur.copy(itemsBySession = cur.itemsBySession + (sessionKey to updatedItems))
                    }
                }
                finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.EditedMessage)
                return@launchMutation
            }
            val api = ctx.chatActions ?: run {
                finishError(ctx, SpatialTranscriptMutationErrorKind.HubUnsupported, null)
                return@launchMutation
            }
            // Phase 1: non-idempotent rewind(reason = Edit). Any failure here stops cleanly without creating a pending send.
            val rewindResult = api.rewind(ctx.session, target, RewindRestore.Conversation)
            val clientMsgId = clientIdGenerator()
            val reuseImages = targetItemId.takeIf { row.imageCount > 0 || row.imageItemIds.isNotEmpty() }
            // Mirror phone InPlaceEditState: legacy terminal Claude nodes without explicit capabilities.rewind need
            // a brief settle window and clear_draft fallback when the node could not clear Claude's own input box.
            val legacyTerminalClaude = !ctx.session.assistant && ctx.session.capabilities?.rewind != true
            val clearDraft = if (legacyTerminalClaude && !rewindResult.inputCleared) target.prompt else null
            // Phase 2: idempotent replacement send carrying client_msg_id / X-Persona-Op-Id.
            try {
                if (legacyTerminalClaude && legacyClaudeRewindSettleMillis > 0L) {
                    delay(legacyClaudeRewindSettleMillis)
                }
                api.sendEditedMessage(
                    session = ctx.session,
                    text = trimmed,
                    clientMessageId = clientMsgId,
                    editGroupId = rewindResult.branchGroupId,
                    reuseImagesFromItemId = reuseImages,
                    clearDraft = clearDraft,
                )
                finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.EditedMessage, clearPendingEdit = true)
                onRefreshSessionsAndItems(sessionKey, ctx.hubGen)
            } catch (ce: CancellationException) {
                // Phase 1 already rewound the session on the node; persist Phase-2 send state before propagating
                // cancellation (fenced on currentGenLocked() == ctx.hubGen so hub teardown still clears cleanly).
                withContext(NonCancellable) {
                    savePendingEditedSend(
                        ctx = ctx,
                        pending = SpatialPendingEditedSend(
                            targetItemId = targetItemId,
                            text = trimmed,
                            clientMessageId = clientMsgId,
                            editGroupId = rewindResult.branchGroupId,
                            reuseImagesFromItemId = reuseImages,
                            clearDraft = clearDraft,
                            errorKind = SpatialTranscriptMutationErrorKind.Failed,
                            errorDetail = null,
                        ),
                    )
                }
                throw ce
            } catch (error: Throwable) {
                // Phase 1 already rewound the session on the node; persist Phase-2 send state so retry
                // calls ONLY sendEditedMessage and NEVER re-runs non-idempotent rewind!
                val (errKind, detail) = SpatialTranscriptMutationsModel.classifyFailure(error)
                savePendingEditedSend(
                    ctx = ctx,
                    pending = SpatialPendingEditedSend(
                        targetItemId = targetItemId,
                        text = trimmed,
                        clientMessageId = clientMsgId,
                        editGroupId = rewindResult.branchGroupId,
                        reuseImagesFromItemId = reuseImages,
                        clearDraft = clearDraft,
                        errorKind = errKind,
                        errorDetail = detail,
                    ),
                )
                onRefreshSessionsAndItems(sessionKey, ctx.hubGen)
            }
        }
    }

    /**
     * Retries ONLY Phase-2 `sendEditedMessage` for an interrupted in-place edit using the exact persisted
     * `clientMessageId` and `editGroupId` — NEVER re-invokes non-idempotent `rewind`.
     */
    fun retryPendingEditedSend(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(sessionKey, expectedHubGen, requirePendingEdit = true) { ctx ->
            val pending = ctx.pendingEditedSend ?: run {
                clearBusyIfCurrent(ctx)
                return@launchMutation
            }
            val api = ctx.chatActions ?: run {
                finishError(ctx, SpatialTranscriptMutationErrorKind.HubUnsupported, null)
                return@launchMutation
            }
            try {
                api.sendEditedMessage(
                    session = ctx.session,
                    text = pending.text,
                    clientMessageId = pending.clientMessageId,
                    editGroupId = pending.editGroupId,
                    reuseImagesFromItemId = pending.reuseImagesFromItemId,
                    clearDraft = pending.clearDraft,
                )
                finishSuccess(ctx, SpatialTranscriptMutationNoticeKind.EditedMessage, clearPendingEdit = true)
                onRefreshSessionsAndItems(sessionKey, ctx.hubGen)
            } catch (ce: CancellationException) {
                throw ce
            } catch (error: Throwable) {
                val (errKind, detail) = SpatialTranscriptMutationsModel.classifyFailure(error)
                savePendingEditedSend(
                    ctx = ctx,
                    pending = pending.copy(errorKind = errKind, errorDetail = detail),
                )
                onRefreshSessionsAndItems(sessionKey, ctx.hubGen)
            }
        }
    }

    private data class MutationContext(
        val sessionKey: SessionKey,
        val hubGen: Long,
        val seq: Long,
        val session: Session,
        val rawItems: List<Item>,
        val expectedHistory: String?,
        val hasLocalSending: Boolean,
        val hasLocalQueued: Boolean,
        val pendingEditedSend: SpatialPendingEditedSend?,
        val demoMode: Boolean,
        val chatActions: ChatActions?,
    )

    private fun launchMutation(
        sessionKey: SessionKey,
        expectedHubGen: Long?,
        rejectIfPendingEdit: Boolean = false,
        requirePendingEdit: Boolean = false,
        block: suspend (MutationContext) -> Unit,
    ) {
        val ctx: MutationContext
        val runScope: CoroutineScope
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val existingJob = jobsBySession[sessionKey]
            if (existingJob?.isActive == true) return
            val curState = state.value
            val session = curState.sessions.firstOrNull { it.key == sessionKey } ?: return
            val pendingEdit = curState.transcriptMutationsBySession[sessionKey]?.pendingEditedSend
            if (rejectIfPendingEdit && pendingEdit != null) return
            if (requirePendingEdit && pendingEdit == null) return
            val nextSeq = (seqBySession[sessionKey] ?: 0L) + 1L
            seqBySession[sessionKey] = nextSeq
            val rawItems = curState.itemsBySession[sessionKey].orEmpty()
            val expectedHistory = curState.itemsLoadBySession[sessionKey]?.historyToken
            val optimistic = curState.optimisticMessages[sessionKey].orEmpty()
            val hasLocalSending = optimistic.any { it.status == OptimisticStatus.Processing }
            val hasLocalQueued = optimistic.any { it.status == OptimisticStatus.Held }
            val overrideApi = chatActionsOverride
            val demoMode = overrideApi == null && activeDemoHubLocked() != null
            val chatApi = overrideApi ?: activeLiveConnectionLocked()?.let(::HttpChatActions)
            ctx = MutationContext(
                sessionKey = sessionKey,
                hubGen = hubGen,
                seq = nextSeq,
                session = session,
                rawItems = rawItems,
                expectedHistory = expectedHistory,
                hasLocalSending = hasLocalSending,
                hasLocalQueued = hasLocalQueued,
                pendingEditedSend = pendingEdit,
                demoMode = demoMode,
                chatActions = chatApi,
            )
            runScope = activeScopeLocked() ?: defaultScope
            state.update { cur ->
                val prev = cur.transcriptMutationsBySession[sessionKey] ?: SpatialTranscriptMutationState()
                cur.copy(
                    transcriptMutationsBySession = cur.transcriptMutationsBySession + (
                        sessionKey to prev.copy(
                            busy = true,
                            feedbackKind = null,
                            feedbackErrorKind = null,
                            feedbackDetail = null,
                        )
                    ),
                )
            }
            val job = runScope.launch {
                try {
                    block(ctx)
                } catch (ce: CancellationException) {
                    clearBusyIfCurrent(ctx)
                    throw ce
                } catch (error: Throwable) {
                    val (errKind, detail) = SpatialTranscriptMutationsModel.classifyFailure(error)
                    finishError(ctx, errKind, detail)
                    if (errKind == SpatialTranscriptMutationErrorKind.RewindMismatch) {
                        onRefreshSessionsAndItems(ctx.sessionKey, ctx.hubGen)
                    }
                }
            }
            jobsBySession[sessionKey] = job
            job.invokeOnCompletion {
                synchronized(hubStorageLock) {
                    if (jobsBySession[sessionKey] === job) {
                        jobsBySession.remove(sessionKey)
                    }
                }
            }
        }
    }

    private fun clearBusyIfCurrent(ctx: MutationContext) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || seqBySession[ctx.sessionKey] != ctx.seq) return
            state.update { cur ->
                val prev = cur.transcriptMutationsBySession[ctx.sessionKey] ?: return@update cur
                cur.copy(
                    transcriptMutationsBySession = cur.transcriptMutationsBySession + (ctx.sessionKey to prev.copy(busy = false)),
                )
            }
        }
    }

    private fun finishSuccess(
        ctx: MutationContext,
        kind: SpatialTranscriptMutationNoticeKind,
        detail: String? = null,
        clearPendingEdit: Boolean = false,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || seqBySession[ctx.sessionKey] != ctx.seq) return
            val nonce = ++feedbackCounter
            state.update { cur ->
                val prev = cur.transcriptMutationsBySession[ctx.sessionKey] ?: SpatialTranscriptMutationState()
                cur.copy(
                    transcriptMutationsBySession = cur.transcriptMutationsBySession + (
                        ctx.sessionKey to prev.copy(
                            busy = false,
                            feedbackKind = kind,
                            feedbackErrorKind = null,
                            feedbackDetail = detail,
                            feedbackNonce = nonce,
                            pendingEditedSend = if (clearPendingEdit) null else prev.pendingEditedSend,
                        )
                    ),
                )
            }
        }
    }

    private fun finishError(
        ctx: MutationContext,
        errKind: SpatialTranscriptMutationErrorKind,
        detail: String?,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || seqBySession[ctx.sessionKey] != ctx.seq) return
            val nonce = ++feedbackCounter
            state.update { cur ->
                val prev = cur.transcriptMutationsBySession[ctx.sessionKey] ?: SpatialTranscriptMutationState()
                cur.copy(
                    transcriptMutationsBySession = cur.transcriptMutationsBySession + (
                        ctx.sessionKey to prev.copy(
                            busy = false,
                            feedbackKind = null,
                            feedbackErrorKind = errKind,
                            feedbackDetail = detail,
                            feedbackNonce = nonce,
                        )
                    ),
                )
            }
        }
    }

    private fun savePendingEditedSend(
        ctx: MutationContext,
        pending: SpatialPendingEditedSend,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || seqBySession[ctx.sessionKey] != ctx.seq) return
            val nonce = ++feedbackCounter
            state.update { cur ->
                val prev = cur.transcriptMutationsBySession[ctx.sessionKey] ?: SpatialTranscriptMutationState()
                cur.copy(
                    transcriptMutationsBySession = cur.transcriptMutationsBySession + (
                        ctx.sessionKey to prev.copy(
                            busy = false,
                            feedbackKind = SpatialTranscriptMutationNoticeKind.EditSendPendingRetry,
                            feedbackErrorKind = pending.errorKind,
                            feedbackDetail = pending.errorDetail,
                            feedbackNonce = nonce,
                            pendingEditedSend = pending,
                        )
                    ),
                )
            }
        }
    }

    private fun updateDemoSessionLocked(ctx: MutationContext, transform: (Session) -> Session) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen) return
            state.update { cur ->
                var updatedRow: Session? = null
                val nextSessions = cur.sessions.map { s ->
                    if (s.key == ctx.sessionKey) {
                        transform(s).also { updatedRow = it }
                    } else {
                        s
                    }
                }
                updatedRow?.let { demoSessionOverrides[ctx.sessionKey] = it }
                cur.copy(sessions = nextSessions)
            }
        }
    }

    private fun nextDemoSeqLocked(sessionKey: SessionKey): Int {
        synchronized(hubStorageLock) {
            return (state.value.itemsBySession[sessionKey].orEmpty().maxOfOrNull { it.seq } ?: 0) + 1
        }
    }

    private fun appendDemoItemsLocked(ctx: MutationContext, extra: List<Item>) {
        if (extra.isEmpty()) return
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen) return
            state.update { cur ->
                val prev = cur.itemsBySession[ctx.sessionKey].orEmpty()
                val next = prev + extra
                demoSyntheticItems[ctx.sessionKey] = next.toMutableList()
                cur.copy(itemsBySession = cur.itemsBySession + (ctx.sessionKey to next))
            }
        }
    }

    companion object {
        internal const val LEGACY_CLAUDE_REWIND_SETTLE_MILLIS = 1_500L
    }
}
