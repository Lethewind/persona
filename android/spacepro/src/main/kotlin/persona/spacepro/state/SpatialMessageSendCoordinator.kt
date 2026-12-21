package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.HubScope
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.hub.HttpAgentCreationService
import persona.core.hub.HttpAgentOperations
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.R
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoMessage
import persona.spacepro.photo.PhotoState
import persona.spacepro.photo.SendGate
import persona.spacepro.voice.VoiceOrbState as RecognitionState
import java.util.UUID

/**
 * Coordinates composer message submission, idempotent retry op-IDs, photo-slot rollback,
 * voice prompt dispatch, quick agent launch, and session interrupt actions.
 *
 * Lock ordering invariant: ALWAYS acquires `runtime.hubStorageLock` before `runtime.terminalGridsLock`.
 */
internal class SpatialMessageSendCoordinator(
    private val runtime: SpatialHubRuntime,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val photoCoordinator: SpatialPhotoCoordinator,
    private val onLoadSessionItemsFor: (
        sessionKey: SessionKey,
        hubGen: Long,
        transport: ChatTransport,
        hubScope: HubScope,
        activeScope: CoroutineScope,
    ) -> Unit,
    private val onOpenAgentInSubwindow: (SessionKey, SubwindowTab, Long?) -> Unit,
    private val onSendTerminalKeys: (SessionKey, List<String>, String, Long?) -> Unit,
    private val onNavigateToAssistantForVoice: (Long?) -> Unit = {},
    private val onRestoredDraftClearedLocked: (SessionKey, String) -> Boolean = { _, _ -> false },
) {
    private data class DeferredUnsentRestore(
        val clientMessageId: String,
        val composedText: String,
        val words: String,
        val photos: List<PendingPhoto>,
        val reusableRetryOpId: Boolean = false,
    )

    private val retryOpIds = mutableMapOf<SessionKey, LinkedHashMap<String, ArrayDeque<String>>>()
    /** Failed or stub-canceled sends deferred while inline dictation or an active draft occupies a session's composer; guarded by `runtime.hubStorageLock`. */
    private val deferredRestores = mutableMapOf<SessionKey, ArrayDeque<DeferredUnsentRestore>>()
    /**
     * Identity of the currently-restored unsent/canceled message sitting untouched in a session's composer,
     * used to reconcile late `delivered`/`kept` receipts and reject stale UI Send callbacks carrying prior text.
     * Guarded by `runtime.hubStorageLock`.
     */
    private val activeRestoredEntryBySession = mutableMapOf<SessionKey, DeferredUnsentRestore>()
    /**
     * Trimmed draft text most recently cleared from a session's composer by an authoritative late
     * `delivered`/`kept` receipt; rejects stale direct Send callbacks carrying that already-delivered text
     * until the user manually enters new content. Guarded by `runtime.hubStorageLock`.
     */
    private val receiptClearedDraftBySession = mutableMapOf<SessionKey, String>()

    private fun Map<SessionKey, Long>.bumped(sessionKey: SessionKey): Map<SessionKey, Long> =
        this + (sessionKey to ((this[sessionKey] ?: 0L) + 1L))

    /** Clears saved retry operation IDs. Caller MUST hold `runtime.terminalGridsLock`. */
    fun clearRetryOpIdsLocked() {
        retryOpIds.clear()
    }

    /** Deletes local files and drops any deferred failed-send restores on workspace teardown. Caller MUST hold `runtime.hubStorageLock`. */
    fun clearDeferredRestoresLocked() {
        deferredRestores.values.flatten().flatMap { it.photos }.forEach(photoCoordinator::deleteLocalPhoto)
        deferredRestores.clear()
        activeRestoredEntryBySession.clear()
        receiptClearedDraftBySession.clear()
    }

    /** Bumps [SpatialUiState.composerGenerations] without discarding an untouched restored draft (e.g. camera open/cancel). Caller MUST hold `runtime.hubStorageLock`. */
    fun bumpComposerGenerationLocked(sessionKey: SessionKey) {
        receiptClearedDraftBySession.remove(sessionKey)
        state.update { current ->
            current.copy(composerGenerations = current.composerGenerations.bumped(sessionKey))
        }
    }

    /** Marks a session's composer as manually edited by the user so late receipts never wipe newer manual edits. Caller MUST hold `runtime.hubStorageLock`. */
    fun onComposerEditedLocked(
        sessionKey: SessionKey,
        editedDraft: String? = null,
        bumpComposerGen: Boolean = true,
    ) {
        if (editedDraft == null || editedDraft.isNotBlank()) {
            receiptClearedDraftBySession.remove(sessionKey)
        }
        if (bumpComposerGen) {
            state.update { current ->
                current.copy(composerGenerations = current.composerGenerations.bumped(sessionKey))
            }
        }
        val active = activeRestoredEntryBySession[sessionKey] ?: return
        if (editedDraft == null || editedDraft.trim() != active.words.trim()) {
            activeRestoredEntryBySession.remove(sessionKey)
            forgetRetryOpId(sessionKey, active.composedText, active.clientMessageId)
        }
    }

    /** Returns photos currently held in deferred failed-send recovery so startup sweep never deletes them. */
    fun deferredRestorePhotosSnapshot(): List<PendingPhoto> = synchronized(runtime.hubStorageLock) {
        deferredRestores.values.flatten().flatMap { it.photos }
    }

    /**
     * Reconciles a late server `delivered` or `kept` receipt for [clientMessageId] so an already-delivered
     * message is never restored into the composer, left sendable if already restored, or retained in `retryOpIds`.
     * Caller MUST hold `runtime.hubStorageLock`.
     */
    fun onMessageDeliveredOrKeptLocked(sessionKey: SessionKey, clientMessageId: String) {
        if (clientMessageId.isBlank()) return
        val queue = deferredRestores[sessionKey]
        if (queue != null) {
            val iter = queue.iterator()
            while (iter.hasNext()) {
                val entry = iter.next()
                if (entry.clientMessageId == clientMessageId) {
                    entry.photos.forEach(photoCoordinator::deleteLocalPhoto)
                    iter.remove()
                }
            }
            if (queue.isEmpty()) {
                deferredRestores.remove(sessionKey)
            }
        }
        val activeRestored = activeRestoredEntryBySession[sessionKey]
        var clearedActiveComposer = false
        if (activeRestored != null && activeRestored.clientMessageId == clientMessageId) {
            activeRestoredEntryBySession.remove(sessionKey)
            val dictationAnchored = onRestoredDraftClearedLocked(sessionKey, activeRestored.words)
            if (activeRestored.words.isNotBlank()) {
                receiptClearedDraftBySession[sessionKey] = activeRestored.words.trim()
            }
            val restoredPhotoIds = activeRestored.photos.mapTo(HashSet()) { it.id }
            activeRestored.photos.forEach(photoCoordinator::deleteLocalPhoto)
            state.update { current ->
                val curDraft = current.drafts[sessionKey].orEmpty()
                val nextDraft = when {
                    dictationAnchored && current.activeDictationSessionKey == sessionKey -> current.voiceState.activeTranscript
                    curDraft.trim() == activeRestored.words.trim() -> ""
                    else -> curDraft
                }
                val nextPhotos = current.pendingPhotos[sessionKey].orEmpty().filterNot { it.id in restoredPhotoIds }
                current.copy(
                    drafts = current.drafts + (sessionKey to nextDraft),
                    pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, nextPhotos),
                    composerGenerations = current.composerGenerations.bumped(sessionKey),
                )
            }
            clearedActiveComposer = true
        }
        synchronized(runtime.terminalGridsLock) {
            val perSession = retryOpIds[sessionKey]
            if (perSession != null) {
                val mapIter = perSession.entries.iterator()
                while (mapIter.hasNext()) {
                    val (_, ids) = mapIter.next()
                    ids.remove(clientMessageId)
                    if (ids.isEmpty()) mapIter.remove()
                }
                if (perSession.isEmpty()) retryOpIds.remove(sessionKey)
            }
        }
        if (clearedActiveComposer) {
            flushDeferredRestoresLocked(sessionKey)
        }
    }

    /**
     * Pops and restores the oldest deferred failed/canceled message into [sessionKey]'s composer once
     * dictation has released ownership AND the composer is empty (preventing both text loss and attaching
     * an unrelated failed photo onto an unrelated active draft). Caller MUST hold `runtime.hubStorageLock`.
     */
    fun flushDeferredRestoresLocked(sessionKey: SessionKey) {
        if (state.value.activeDictationSessionKey == sessionKey) return
        val queue = deferredRestores[sessionKey] ?: return
        if (queue.isEmpty()) {
            deferredRestores.remove(sessionKey)
            return
        }
        val currentUi = state.value
        if (!currentUi.drafts[sessionKey].isNullOrBlank() || !currentUi.pendingPhotos[sessionKey].isNullOrEmpty()) {
            return
        }
        val nextRestore = queue.removeFirst()
        if (queue.isEmpty()) {
            deferredRestores.remove(sessionKey)
        }
        activeRestoredEntryBySession[sessionKey] = nextRestore
        receiptClearedDraftBySession.remove(sessionKey)
        state.update { current ->
            val held = current.pendingPhotos[sessionKey].orEmpty()
            val restoredPhotos = nextRestore.photos.distinctBy { it.id }
                .filterNot { photo -> held.any { it.id == photo.id } } + held
            current.copy(
                drafts = if (nextRestore.words.isNotEmpty()) current.drafts + (sessionKey to nextRestore.words) else current.drafts,
                pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, restoredPhotos),
                composerGenerations = current.composerGenerations.bumped(sessionKey),
            )
        }
    }

    /** Exposes tracked retry op-ID count for coordinator invariant tests. */
    internal fun retryOpIdCountForTest(): Int = synchronized(runtime.terminalGridsLock) {
        retryOpIds.values.sumOf { perText -> perText.values.sumOf { it.size } }
    }

    fun sendMessage(
        sessionKey: SessionKey,
        rawText: String,
        expectedHubGen: Long? = null,
        allowedPhotoIds: Set<String>? = null,
        expectedComposerGen: Long? = null,
    ) {
        val _ = submitMessage(
            sessionKey = sessionKey,
            rawText = rawText,
            expectedHubGen = expectedHubGen,
            allowedPhotoIds = allowedPhotoIds,
            expectedComposerGen = expectedComposerGen,
        )
    }

    fun sendQuickPrompt(sessionKey: SessionKey, prompt: String, expectedHubGen: Long? = null) {
        val _ = submitMessage(sessionKey, prompt, withComposer = false, expectedHubGen = expectedHubGen)
    }

    fun dispatchVoicePrompt(prompt: String, expectedHubGen: Long? = null): Boolean {
        val text = prompt.trim()
        if (text.isEmpty()) return false
        val navAllowed = synchronized(runtime.hubStorageLock) {
            expectedHubGen == null || runtime.lifecycleGen == expectedHubGen
        }
        if (!navAllowed) return false
        onNavigateToAssistantForVoice(expectedHubGen)
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return false
            val target = state.value.activeAssistantSession?.key
            if (target == null || runtime.activeMessageTransport == null || runtime.activeHubScope == null) {
                state.update { current ->
                    val fillKey = target?.takeIf { current.drafts[it].isNullOrBlank() }
                    current.copy(
                        primaryDestination = PrimaryDestination.Assistant,
                        activeWebDestination = null,
                        drafts = if (fillKey == null) current.drafts else current.drafts + (fillKey to text),
                        voiceState = current.voiceState.copy(status = VoiceCaptureStatus.Idle, isListening = false),
                        voiceOrb = RecognitionState.Unavailable(RecognitionState.Reason.NotConnected),
                        bannerNotice = runtime.appContext?.getString(R.string.spacepro_voice_orb_not_connected),
                    )
                }
                return false
            }
            return submitMessage(target, text, withComposer = false, expectedHubGen = expectedHubGen) == SpatialAppController.SubmitResult.Sent
        }
    }

    private fun isAlreadyDeliveredLocked(sessionKey: SessionKey, clientMsgId: String): Boolean {
        if (state.value.optimisticMessages[sessionKey].orEmpty().any {
                it.clientMessageId == clientMsgId && it.status == OptimisticStatus.Delivered
            }
        ) {
            return true
        }
        val items = state.value.itemsBySession[sessionKey].orEmpty()
        if (items.isEmpty()) return false
        val echoedIds = HashSet<String>(items.size * 2)
        for (item in items) {
            collectEchoedClientIds(item, echoedIds)
        }
        return clientMsgId in echoedIds
    }

    fun submitMessage(
        sessionKey: SessionKey,
        rawText: String,
        withComposer: Boolean = true,
        expectedHubGen: Long? = null,
        allowedPhotoIds: Set<String>? = null,
        expectedComposerGen: Long? = null,
    ): SpatialAppController.SubmitResult {
        val words = rawText.trim()
        val hubGen: Long
        val transport: MessageTransport
        val chatTransport: ChatTransport?
        val hubScope: HubScope
        val activeScope: CoroutineScope
        val clientMsgId: String
        val reusedRetryOpId: Boolean
        val text: String
        val sentPhotos: List<PendingPhoto>
        val sentIds: Set<String>
        val stubGen: Long
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) {
                return SpatialAppController.SubmitResult.NoHub
            }
            if (SpatialSwarmBoardModel.isReadOnlySwarmStub(state.value.sessions.firstOrNull { it.key == sessionKey })) {
                return SpatialAppController.SubmitResult.NothingToSend
            }
            transport = runtime.activeMessageTransport ?: return SpatialAppController.SubmitResult.NoHub
            hubScope = runtime.activeHubScope ?: return SpatialAppController.SubmitResult.NoHub
            chatTransport = runtime.activeChatTransport
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            hubGen = runtime.lifecycleGen
            stubGen = runtime.readOnlyStubGenerationLocked(sessionKey)
            // Guard against stale UI Send callbacks captured before send, deferred recovery, photo mutation,
            // manual/dictated draft edits, or late delivery-receipt cleanup transitioned the live composer.
            if (withComposer && expectedComposerGen != null) {
                val liveComposerGen = state.value.composerGenerations[sessionKey] ?: 0L
                val liveDraft = state.value.drafts[sessionKey].orEmpty().trim()
                if (expectedComposerGen != liveComposerGen || words != liveDraft) {
                    return SpatialAppController.SubmitResult.NothingToSend
                }
            }
            val activeRestored = if (withComposer) activeRestoredEntryBySession[sessionKey] else null
            if (withComposer && allowedPhotoIds == null) {
                if (activeRestored != null && activeRestored.words.trim() != words) {
                    return SpatialAppController.SubmitResult.NothingToSend
                }
                val clearedWords = receiptClearedDraftBySession[sessionKey]
                if (clearedWords != null && words.isNotBlank() && words == clearedWords && state.value.drafts[sessionKey].isNullOrBlank()) {
                    return SpatialAppController.SubmitResult.NothingToSend
                }
            }
            val photos = if (withComposer) {
                val staged = state.value.pendingPhotos[sessionKey].orEmpty()
                if (allowedPhotoIds != null) staged.filter { it.id in allowedPhotoIds } else staged
            } else {
                emptyList()
            }
            when (PhotoMessage.canSend(words, photos)) {
                SendGate.Ready -> Unit
                SendGate.Empty -> return SpatialAppController.SubmitResult.NothingToSend
                SendGate.PhotosNotReady -> return SpatialAppController.SubmitResult.PhotosNotReady
            }
            sentPhotos = photos.filter { it.state is PhotoState.Ready }
            sentIds = sentPhotos.map { it.id }.toSet()
            val photoPaths = sentPhotos.mapNotNull { (it.state as? PhotoState.Ready)?.remotePath }
            val matchesUntouchedRestored = withComposer &&
                activeRestored != null &&
                activeRestored.words.trim() == words &&
                sentPhotos.map { it.id } == activeRestored.photos.map { it.id } &&
                photoPaths == activeRestored.photos.mapNotNull { (it.state as? PhotoState.Ready)?.remotePath }
            // Keep untouched idempotent retry wire text verbatim (even if the app language changed
            // photoOnlyWords since the initial photo-only send) so retry keeps both identical payload and opId.
            text = when {
                matchesUntouchedRestored && activeRestored.reusableRetryOpId -> activeRestored.composedText
                photoPaths.isEmpty() -> words
                else -> PhotoMessage.compose(words, photoPaths, photoCoordinator.photoOnlyWords)
            }

            // Bind retry opId strictly to the untouched restored entry's own outcome so neither a
            // HubError-restored message nor a brand-new message after an abandoned draft can ever
            // claim another message's or an abandoned message's retry opId.
            val claimed = if (matchesUntouchedRestored &&
                activeRestored.reusableRetryOpId &&
                activeRestored.composedText == text
            ) {
                forgetRetryOpId(sessionKey, text, activeRestored.clientMessageId)
                activeRestored.clientMessageId
            } else {
                null
            }
            reusedRetryOpId = claimed != null
            clientMsgId = claimed ?: UUID.randomUUID().toString()
            if (withComposer) {
                activeRestoredEntryBySession.remove(sessionKey)
                receiptClearedDraftBySession.remove(sessionKey)
            }
            val optimistic = OptimisticMessage(
                clientMessageId = clientMsgId,
                text = PhotoMessage.shown(text).text,
                status = OptimisticStatus.Processing,
                photoPaths = photoPaths,
            )
            // Super Rule 5: immediate local feedback ("Processing") before network scheduling or model output.
            state.update { current ->
                val prevList = current.optimisticMessages[sessionKey].orEmpty()
                    .filterNot { it.clientMessageId == clientMsgId }
                val leftPhotos = current.pendingPhotos[sessionKey].orEmpty().filterNot { it.id in sentIds }
                current.copy(
                    drafts = if (withComposer) current.drafts + (sessionKey to "") else current.drafts,
                    composerGenerations = if (withComposer) current.composerGenerations.bumped(sessionKey) else current.composerGenerations,
                    optimisticMessages = current.optimisticMessages + (sessionKey to (prevList + optimistic)),
                    pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, leftPhotos),
                    sendingPhotos = current.sendingPhotos.withPhotos(
                        sessionKey,
                        current.sendingPhotos[sessionKey].orEmpty() + sentPhotos,
                    ),
                )
            }
            if (withComposer) {
                flushDeferredRestoresLocked(sessionKey)
            }
        }

        activeScope.launch {
            val blocked = synchronized(runtime.hubStorageLock) {
                val crossHubTeardown = runtime.lifecycleGen != hubGen || runtime.activeHubScope !== hubScope
                val alreadyDeliveredBeforeDispatch = !crossHubTeardown && isAlreadyDeliveredLocked(sessionKey, clientMsgId)
                val stubCanceled = !crossHubTeardown && !alreadyDeliveredBeforeDispatch && (
                    runtime.readOnlyStubGenerationLocked(sessionKey) != stubGen ||
                        SpatialSwarmBoardModel.isReadOnlySwarmStub(state.value.sessions.firstOrNull { it.key == sessionKey })
                    )
                when {
                    crossHubTeardown -> {
                        sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                        true
                    }
                    alreadyDeliveredBeforeDispatch -> {
                        // Authoritative delivery receipt already settled this message before dispatch ran:
                        // preserve the Delivered bubble, never requeue retryOpId, and never restore its draft.
                        forgetRetryOpId(sessionKey, text, clientMsgId)
                        sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                        state.update { current ->
                            val remainingSending = current.sendingPhotos[sessionKey].orEmpty()
                                .filterNot { it.id in sentIds }
                            current.copy(sendingPhotos = current.sendingPhotos.withPhotos(sessionKey, remainingSending))
                        }
                        true
                    }
                    stubCanceled -> {
                        // Re-queue claimed retry opId at the front if this send was canceled before dispatch,
                        // so any prior NoReceipt/NotSent retry key survives for idempotent retry after promotion.
                        if (withComposer && reusedRetryOpId) {
                            synchronized(runtime.terminalGridsLock) {
                                val perSession = retryOpIds.getOrPut(sessionKey) { LinkedHashMap() }
                                val ids = perSession.getOrPut(text) { ArrayDeque() }
                                if (clientMsgId !in ids) ids.addFirst(clientMsgId)
                            }
                        }
                        val currentUi = state.value
                        val composerOccupied = currentUi.activeDictationSessionKey == sessionKey ||
                            !currentUi.drafts[sessionKey].isNullOrBlank() ||
                            !currentUi.pendingPhotos[sessionKey].isNullOrEmpty()
                        val restoredEntry = DeferredUnsentRestore(
                            clientMessageId = clientMsgId,
                            composedText = text,
                            words = if (withComposer) words else "",
                            photos = sentPhotos,
                            reusableRetryOpId = withComposer && reusedRetryOpId,
                        )
                        if (composerOccupied) {
                            if (restoredEntry.words.isNotBlank() || sentPhotos.isNotEmpty()) {
                                deferredRestores.getOrPut(sessionKey) { ArrayDeque() }.addLast(restoredEntry)
                            }
                        } else if (restoredEntry.words.isNotBlank() || sentPhotos.isNotEmpty()) {
                            activeRestoredEntryBySession[sessionKey] = restoredEntry
                            receiptClearedDraftBySession.remove(sessionKey)
                        }
                        state.update { current ->
                            val remainingOptimistic = current.optimisticMessages[sessionKey].orEmpty()
                                .filterNot { it.clientMessageId == clientMsgId }
                            val remainingSending = current.sendingPhotos[sessionKey].orEmpty()
                                .filterNot { it.id in sentIds }
                            if (composerOccupied) {
                                current.copy(
                                    optimisticMessages = if (remainingOptimistic.isEmpty()) {
                                        current.optimisticMessages - sessionKey
                                    } else {
                                        current.optimisticMessages + (sessionKey to remainingOptimistic)
                                    },
                                    sendingPhotos = current.sendingPhotos.withPhotos(sessionKey, remainingSending),
                                )
                            } else {
                                val restoredDraft = if (withComposer) {
                                    current.drafts[sessionKey].orEmpty().ifBlank { words }
                                } else {
                                    current.drafts[sessionKey]
                                }
                                val held = current.pendingPhotos[sessionKey].orEmpty()
                                val restoredPhotos = sentPhotos.filterNot { photo -> held.any { it.id == photo.id } } + held
                                current.copy(
                                    drafts = if (restoredDraft != null) current.drafts + (sessionKey to restoredDraft) else current.drafts,
                                    composerGenerations = current.composerGenerations.bumped(sessionKey),
                                    optimisticMessages = if (remainingOptimistic.isEmpty()) {
                                        current.optimisticMessages - sessionKey
                                    } else {
                                        current.optimisticMessages + (sessionKey to remainingOptimistic)
                                    },
                                    pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, restoredPhotos),
                                    sendingPhotos = current.sendingPhotos.withPhotos(sessionKey, remainingSending),
                                )
                            }
                        }
                        true
                    }
                    else -> false
                }
            }
            if (blocked) return@launch
            val result = runCatching {
                transport.send(
                    MessageRequest(
                        scope = hubScope,
                        session = sessionKey,
                        text = text,
                        clientMessageId = clientMsgId,
                        opId = clientMsgId,
                    ),
                )
            }.getOrElse { err ->
                if (err is CancellationException) throw err
                MessageTransportResult.HubError(
                    error = SpatialErrorFormatting.formatUserFacingError(err, state.value.selectedLanguageTag),
                    retryable = true,
                )
            }
            var shouldReload = false
            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != hubGen || runtime.activeHubScope !== hubScope) {
                    sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                    return@launch
                }
                state.update { current ->
                    val left = current.sendingPhotos[sessionKey].orEmpty().filterNot { it.id in sentIds }
                    current.copy(sendingPhotos = current.sendingPhotos.withPhotos(sessionKey, left))
                }
                val alreadyDelivered = isAlreadyDeliveredLocked(sessionKey, clientMsgId)
                when (result) {
                    MessageTransportResult.Accepted, MessageTransportResult.Kept -> {
                        forgetRetryOpId(sessionKey, text, clientMsgId)
                        sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                        state.update { current ->
                            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Delivered) else it
                            }
                            current.copy(optimisticMessages = current.optimisticMessages + (sessionKey to updated))
                        }
                        shouldReload = true
                    }
                    MessageTransportResult.Held -> {
                        forgetRetryOpId(sessionKey, text, clientMsgId)
                        sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                        if (!alreadyDelivered) {
                            state.update { current ->
                                val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                                    if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Held) else it
                                }
                                current.copy(optimisticMessages = current.optimisticMessages + (sessionKey to updated))
                            }
                        }
                        shouldReload = true
                    }
                    MessageTransportResult.NoReceipt, MessageTransportResult.NotSent -> {
                        if (alreadyDelivered) {
                            forgetRetryOpId(sessionKey, text, clientMsgId)
                            sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                        } else {
                            synchronized(runtime.terminalGridsLock) {
                                val perSession = retryOpIds.getOrPut(sessionKey) { LinkedHashMap() }
                                val ids = perSession.getOrPut(text) { ArrayDeque() }
                                if (clientMsgId !in ids) {
                                    ids.addLast(clientMsgId)
                                    while (ids.size > MAX_RETRY_OP_IDS_PER_SESSION) {
                                        ids.removeFirst()
                                    }
                                }
                                while (perSession.size > MAX_RETRY_OP_IDS_PER_SESSION) {
                                    val oldest = perSession.keys.firstOrNull() ?: break
                                    perSession.remove(oldest)
                                }
                            }
                            val code = if (result == MessageTransportResult.NoReceipt) "no_receipt" else "not_sent"
                            restoreUnsent(sessionKey, clientMsgId, text, code, words, sentPhotos, reusableRetryOpId = true)
                        }
                    }
                    else -> {
                        forgetRetryOpId(sessionKey, text, clientMsgId)
                        if (alreadyDelivered) {
                            sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                        } else {
                            val reason = (result as? MessageTransportResult.HubError)?.error
                            restoreUnsent(sessionKey, clientMsgId, text, reason, words, sentPhotos, reusableRetryOpId = false)
                        }
                    }
                }
            }
            if (shouldReload && chatTransport != null) {
                onLoadSessionItemsFor(sessionKey, hubGen, chatTransport, hubScope, activeScope)
            }
        }
        return SpatialAppController.SubmitResult.Sent
    }

    private fun forgetRetryOpId(
        sessionKey: SessionKey,
        text: String,
        clientMsgId: String,
    ) {
        synchronized(runtime.terminalGridsLock) {
            val perSession = retryOpIds[sessionKey] ?: return
            val ids = perSession[text] ?: return
            ids.remove(clientMsgId)
            if (ids.isEmpty()) {
                perSession.remove(text)
            }
            if (perSession.isEmpty()) {
                retryOpIds.remove(sessionKey)
            }
        }
    }

    private fun restoreUnsent(
        sessionKey: SessionKey,
        clientMsgId: String,
        composedText: String,
        error: String?,
        words: String,
        photos: List<PendingPhoto>,
        reusableRetryOpId: Boolean = false,
    ) {
        val currentUi = state.value
        val composerOccupied = currentUi.activeDictationSessionKey == sessionKey ||
            !currentUi.drafts[sessionKey].isNullOrBlank() ||
            !currentUi.pendingPhotos[sessionKey].isNullOrEmpty()
        val entry = DeferredUnsentRestore(
            clientMessageId = clientMsgId,
            composedText = composedText,
            words = words,
            photos = photos,
            reusableRetryOpId = reusableRetryOpId,
        )
        if (composerOccupied) {
            if (words.isNotBlank() || photos.isNotEmpty()) {
                // Inline dictation or an active/previously-restored draft occupies the composer: preserve failed
                // text & local photos in FIFO deferred recovery so neither text is discarded nor unrelated photos mixed.
                deferredRestores.getOrPut(sessionKey) { ArrayDeque() }.addLast(entry)
            }
        } else if (words.isNotBlank() || photos.isNotEmpty()) {
            activeRestoredEntryBySession[sessionKey] = entry
            receiptClearedDraftBySession.remove(sessionKey)
        }
        state.update { current ->
            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Failed, error = error) else it
            }
            if (composerOccupied) {
                current.copy(
                    optimisticMessages = current.optimisticMessages + (sessionKey to updated),
                )
            } else {
                val restoredDraft = current.drafts[sessionKey].orEmpty().ifBlank { words }
                val held = current.pendingPhotos[sessionKey].orEmpty()
                val restoredPhotos = photos.filterNot { photo -> held.any { it.id == photo.id } } + held
                current.copy(
                    drafts = current.drafts + (sessionKey to restoredDraft),
                    composerGenerations = current.composerGenerations.bumped(sessionKey),
                    optimisticMessages = current.optimisticMessages + (sessionKey to updated),
                    pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, restoredPhotos),
                )
            }
        }
    }

    suspend fun quickAgentLaunchers(machineId: String): List<AgentLauncher> {
        val service = synchronized(runtime.hubStorageLock) {
            val connection = checkNotNull(runtime.activeLiveConnection)
            val generation = runtime.lifecycleGen
            HttpAgentCreationService(
                scope = checkNotNull(runtime.activeHubId),
                baseUrl = checkNotNull(connection.route.value?.endpoint?.url ?: runtime.activeHubUrl),
                token = checkNotNull(runtime.activeToken),
                client = connection.http.client,
                isCurrent = { runtime.isCurrentLiveConnection(generation, connection) },
            )
        }
        return service.launchers(machineId)
    }

    fun startQuickAgentSession(
        machineId: String? = null,
        agent: String = "claude",
        cwd: String? = null,
        launcherName: String? = null,
        expectedHubGen: Long? = null,
        workspaceId: String? = null,
        host: String? = null,
    ) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val hubId: String?
        val token: String?
        val baseUrl: String?
        val activeScope: CoroutineScope
        val targetMachineId: String?
        val existingCwd: String?
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            hubGen = runtime.lifecycleGen
            connection = runtime.activeLiveConnection
            hubId = runtime.activeHubId
            token = runtime.activeToken
            baseUrl = connection?.route?.value?.endpoint?.url ?: runtime.activeHubUrl
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            val current = state.value
            if (current.startingQuickAgent) return
            targetMachineId = machineId?.takeIf(String::isNotBlank)
                ?: current.selectedMachineFilterId
                ?: current.machines.firstOrNull { it.online }?.id
                ?: current.machines.firstOrNull()?.id
            existingCwd = cwd?.takeIf(String::isNotBlank)
                ?: current.agentSessions
                    .firstOrNull { it.machineId == targetMachineId && it.cwd.isNotBlank() }
                    ?.cwd
            if (connection != null && hubId != null && token != null && baseUrl != null && targetMachineId != null) {
                state.update { it.copy(startingQuickAgent = true) }
            }
        }
        if (connection == null || hubId == null || token == null || baseUrl == null || targetMachineId == null) {
            val demoState = state.value.takeIf { it.workspaceMode == WorkspaceMode.Demo }
            val existingDemo = demoState?.agentSessions?.firstOrNull()?.key
            if (existingDemo != null) {
                onOpenAgentInSubwindow(existingDemo, SubwindowTab.Chat, hubGen)
            }
            return
        }

        val normalizedAgent = SpatialParityCodecs.normalizeQuickAgentId(agent)

        activeScope.launch(Dispatchers.IO) {
            try {
                val creator = HttpAgentCreationService(
                    scope = hubId,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { runtime.isCurrentLiveConnection(hubGen, connection) },
                )
                val targetHost = host?.trim()?.takeIf(String::isNotEmpty)
                val targetWorkspaceId = workspaceId?.trim()?.takeIf(String::isNotEmpty)
                val matchedLauncher = launcherName ?: creator.launcherList(targetMachineId, targetHost).launchers.firstOrNull { launcher ->
                    launcher.name.equals(normalizedAgent, ignoreCase = true) ||
                        launcher.agentType.equals(normalizedAgent, ignoreCase = true)
                }?.name ?: normalizedAgent

                val targetCwd = existingCwd ?: runCatching {
                    val dirs = creator.directories(targetMachineId, "")
                    dirs.recent.firstOrNull { it.path.isNotBlank() }?.path
                        ?: dirs.entries.firstOrNull { it.isGit && it.path.isNotBlank() }?.path
                        ?: dirs.path.takeIf(String::isNotBlank)
                }.getOrNull() ?: "~"

                val result = creator.start(
                    request = AgentStartRequest(
                        machineId = targetMachineId,
                        cwd = targetCwd,
                        launcher = matchedLauncher,
                        workspaceId = targetWorkspaceId,
                        agentType = normalizedAgent,
                        async = true,
                        host = targetHost,
                    ),
                    operationId = UUID.randomUUID().toString(),
                )
                var createdKey: SessionKey? = null
                synchronized(runtime.hubStorageLock) {
                    if (!runtime.isCurrentLiveConnection(hubGen, connection)) return@launch
                    when (result) {
                        is AgentStartResult.Created -> {
                            val session = if (result.session.machineId.isBlank()) {
                                result.session.copy(machineId = targetMachineId)
                            } else {
                                result.session
                            }
                            createdKey = session.key
                            state.update { current ->
                                val others = current.sessions.filterNot { it.key == session.key }
                                current.copy(
                                    sessions = listOf(session) + others,
                                    primaryDestination = PrimaryDestination.Agents,
                                    selectedAgentSessionKey = session.key,
                                    startingQuickAgent = false,
                                )
                            }
                        }
                        is AgentStartResult.Rejected -> {
                            state.update {
                                it.copy(
                                    startingQuickAgent = false,
                                    bannerNotice = SpatialErrorFormatting.formatCoreText(result.message, it.selectedLanguageTag),
                                )
                            }
                        }
                        AgentStartResult.Pending, AgentStartResult.Unknown -> {
                            state.update { it.copy(startingQuickAgent = false) }
                        }
                    }
                }
                createdKey?.let { key ->
                    onOpenAgentInSubwindow(key, SubwindowTab.Chat, hubGen)
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (err: Exception) {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.isCurrentLiveConnection(hubGen, connection)) {
                        state.update {
                            it.copy(
                                startingQuickAgent = false,
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, it.selectedLanguageTag),
                            )
                        }
                    }
                }
            }
        }
    }

    fun interruptSession(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val hubId: String?
        val token: String?
        val baseUrl: String?
        val activeScope: CoroutineScope
        val isDemo: Boolean
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            hubGen = runtime.lifecycleGen
            connection = runtime.activeLiveConnection
            hubId = runtime.activeHubId
            token = runtime.activeToken
            baseUrl = connection?.route?.value?.endpoint?.url ?: runtime.activeHubUrl
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            isDemo = runtime.activeDemoHub != null
        }
        if (connection != null && hubId != null && token != null && baseUrl != null) {
            activeScope.launch(Dispatchers.IO) {
                val ops = HttpAgentOperations(
                    scope = hubId,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { runtime.isCurrentLiveConnection(hubGen, connection) },
                )
                runCatching { ops.interruptSession(sessionKey) }.onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(runtime.hubStorageLock) {
                        if (runtime.isCurrentLiveConnection(hubGen, connection)) {
                            state.update {
                                it.copy(bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, it.selectedLanguageTag))
                            }
                        }
                    }
                }
            }
            return
        }
        if (isDemo) {
            onSendTerminalKeys(sessionKey, listOf("ctrl+c"), "", hubGen)
        }
    }

    companion object {
        private const val MAX_RETRY_OP_IDS_PER_SESSION = 16
    }
}
